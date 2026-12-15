package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sublink/constants"
	"sublink/database"
	"sublink/models"
	"sublink/services/probe"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchedulerSubscriptionPullTriggerTripsAndAutoHealsAirportCircuit(t *testing.T) {
	_, tagCount := setupRemoteSpeedTestEnv(t)
	if err := database.DB.AutoMigrate(&models.Airport{}, &models.SubcriptionNode{}, &models.CountryRule{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if err := models.InitAirportCache(); err != nil {
		t.Fatalf("InitAirportCache: %v", err)
	}

	var failUpstream atomic.Bool
	failUpstream.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failUpstream.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "bad gateway")
			return
		}
		_, _ = io.WriteString(w, `proxies:
  - name: US-Recovered-01
    type: ss
    server: 203.0.113.88
    port: 8388
    cipher: aes-128-gcm
    password: secret
`)
	}))
	t.Cleanup(upstream.Close)

	ap := &models.Airport{
		Name:     "UpstreamTriggerAP",
		URL:      upstream.URL,
		CronExpr: "0 */6 * * *",
		Enabled:  true,
		Group:    "AutoGroup",
	}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	// 1. 拉取报错 (HTTP 502) → 触发器 A 立即熔断且保持 Enabled=true
	ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerScheduled)

	tripped, err := models.GetAirportByID(ap.ID)
	if err != nil {
		t.Fatalf("GetAirportByID after pull failure: %v", err)
	}
	if !tripped.Enabled || !tripped.CircuitBroken || tripped.LastPullStatus != "error" || !strings.Contains(tripped.CircuitReason, "上游订阅拉取失败") {
		t.Fatalf("expected pull error to trip circuit with Enabled=true, got %+v", tripped)
	}
	if models.IsAirportDistributable(ap.ID) {
		t.Fatalf("broken airport must NOT be distributable")
	}

	// 2. 上游恢复返回有效 Clash 订阅（未开 UpdateAfterDetect 且有未测节点）→ 拉取成功自动解除熔断！
	failUpstream.Store(false)
	ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerScheduled)

	healed, err := models.GetAirportByID(ap.ID)
	if err != nil {
		t.Fatalf("GetAirportByID after recovery: %v", err)
	}
	if !healed.Enabled || healed.CircuitBroken || healed.LastPullStatus != "success" || healed.LastPullError != "" || healed.CircuitReason != "" {
		t.Fatalf("expected successful pull to auto-heal circuit, got %+v", healed)
	}
	if !models.IsAirportDistributable(ap.ID) {
		t.Fatalf("healed airport must be distributable again")
	}

	// 等待拉取成功后异步触发的自动标签 goroutine 结束，避免与 t.Cleanup 恢复全局依赖产生竞态
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSchedulerSpeedTestTriggerTripsOnAllTimeoutAndAutoHealsOnRecovery(t *testing.T) {
	_, tagCount := setupRemoteSpeedTestEnv(t)
	if err := database.DB.AutoMigrate(&models.Airport{}, &models.SubcriptionNode{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if err := models.InitAirportCache(); err != nil {
		t.Fatalf("InitAirportCache: %v", err)
	}

	ap := &models.Airport{
		Name:     "SpeedTestTriggerAP",
		URL:      "https://example.com/speedtest-ap",
		CronExpr: "0 */6 * * *",
		Enabled:  true,
		Group:    "STGroup",
	}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	n1 := &models.Node{Name: "st-n1", LinkName: "st-n1", Link: "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8401", Source: ap.Name, SourceID: ap.ID, Group: "STGroup"}
	n2 := &models.Node{Name: "st-n2", LinkName: "st-n2", Link: "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8402", Source: ap.Name, SourceID: ap.ID, Group: "STGroup"}
	for _, n := range []*models.Node{n1, n2} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	var firstAlive atomic.Bool
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "LocalMock",
		ProbeFunc: func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			if firstAlive.Load() && item.NodeID == n1.ID {
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusSuccess,
					DelayMs:     42,
				}
			}
			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusTimeout,
				DelayMs:     -1,
			}
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httptest.NewUnstartedServer(runner.Handler())
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	cfg := &SpeedTestConfig{
		ExecutorType: models.NodeCheckExecutorRemote,
		ProbeURL:     srv.URL,
		ProbeToken:   token,
		Mode:         "tcp",
	}

	// 1. 第一轮测速：2/2 节点全部 timeout → 触发器 B 自动熔断（且 Enabled 仍保持 true）
	RunSpeedTestWithConfig([]models.Node{*n1, *n2}, models.TaskTriggerScheduled, "全挂测试", cfg)

	tripped, err := models.GetAirportByID(ap.ID)
	if err != nil {
		t.Fatalf("GetAirportByID after all timeout: %v", err)
	}
	if !tripped.Enabled || !tripped.CircuitBroken || tripped.CircuitReason != "全节点不可用 (0/2 连通)" {
		t.Fatalf("expected speedtest all-timeout to trip circuit with Enabled=true, got %+v", tripped)
	}

	// 2. 第二轮测速：n1 恢复连通 (42ms) → 触发器 B 自动自愈解除熔断！
	firstAlive.Store(true)
	RunSpeedTestWithConfig([]models.Node{*n1, *n2}, models.TaskTriggerScheduled, "自愈测试", cfg)

	healed, err := models.GetAirportByID(ap.ID)
	if err != nil {
		t.Fatalf("GetAirportByID after recovery speedtest: %v", err)
	}
	if !healed.Enabled || healed.CircuitBroken || healed.CircuitReason != "" || healed.CircuitBrokenAt != nil {
		t.Fatalf("expected speedtest recovery (>=1 alive) to auto-heal circuit, got %+v", healed)
	}

	// 等待两轮测速完成后的异步自动标签 goroutine 结束，避免与 t.Cleanup 产生数据竞态
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}
