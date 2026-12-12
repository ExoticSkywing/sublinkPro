package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sublink/constants"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/services/mihomo"
	"sublink/services/probe"
	"sublink/services/purity"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metacubex/mihomo/constant"
)

type fakeTaskManager struct {
	mu          sync.Mutex
	failedCount int
	lastFailMsg string
	completed   int
}

func (f *fakeTaskManager) UpdateTotal(_ string, _ int) error { return nil }
func (f *fakeTaskManager) UpdateProgress(_ string, _ int, _ string, _ any) error {
	return nil
}
func (f *fakeTaskManager) CompleteTask(_ string, _ string, _ any) error {
	f.mu.Lock()
	f.completed++
	f.mu.Unlock()
	return nil
}
func (f *fakeTaskManager) FailTask(_ string, errMsg string) error {
	f.mu.Lock()
	f.failedCount++
	f.lastFailMsg = errMsg
	f.mu.Unlock()
	return nil
}
func (f *fakeTaskManager) CreateTask(taskType models.TaskType, name string, trigger models.TaskTrigger, total int) (*models.Task, context.Context, error) {
	return &models.Task{ID: "test-task-1", Type: taskType, Name: name, Trigger: trigger, Total: total}, context.Background(), nil
}

type noopAdaptiveController struct{}

func (noopAdaptiveController) GetCurrentConcurrency() int { return 4 }
func (noopAdaptiveController) AcquireWithDelay()          {}
func (noopAdaptiveController) ReleaseDynamic()            {}
func (noopAdaptiveController) ReportSuccess(_ int)        {}
func (noopAdaptiveController) ReportFailure()             {}
func (noopAdaptiveController) MaybeAdjust() bool          { return false }

func setupRemoteSpeedTestEnv(t *testing.T) (*fakeTaskManager, *int32) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized
	oldFactory := adaptiveConcurrencyFactory
	oldTM := taskManagerGetter
	oldTagApplier := autoTagRulesApplier

	db := testutil.OpenMemoryDB(t, "remote_speedtest")
	if err := db.AutoMigrate(&models.Node{}, &models.LandingIPPurityCache{}, &models.SystemSetting{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}

	// 默认禁用公网直查回退，保证既有离线单测绝不访问真实外网；专项救援测试可按需覆盖为本地 httptest.Server
	restorePurityClient := purity.SetDefaultClientForTest(purity.NewClient(purity.ClientConfig{
		DisableDirectByIP: true,
	}))

	fakeTM := &fakeTaskManager{}
	var tagTriggerCount int32

	InjectDependencies(
		func(_ int, _ int) AdaptiveConcurrencyController { return noopAdaptiveController{} },
		func() TaskManagerInterface { return fakeTM },
		func(_ []models.Node, _ string) { atomic.AddInt32(&tagTriggerCount, 1) },
		5,
		3,
	)

	t.Cleanup(func() {
		restorePurityClient()
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		adaptiveConcurrencyFactory = oldFactory
		taskManagerGetter = oldTM
		autoTagRulesApplier = oldTagApplier
		testutil.CloseDB(t, db)
	})

	return fakeTM, &tagTriggerCount
}

func TestRemoteProbeFailSafeProtectsExistingNodesAndTags(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	existing := models.Node{
		Name:        "专线存活节点",
		Link:        "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8388",
		LinkHash:    "hash-existing-1",
		DelayTime:   42,
		DelayStatus: constants.StatusSuccess,
		Tags:        "优质节点",
	}
	if err := existing.Add(); err != nil {
		t.Fatalf("add node: %v", err)
	}

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	// 指向不可达回环端口模拟远端探针断联
	RunSpeedTestWithConfig([]models.Node{existing}, models.TaskTriggerManual, "国内探测", &SpeedTestConfig{
		ExecutorType: models.NodeCheckExecutorRemote,
		ProbeURL:     "http://127.0.0.1:1",
		ProbeToken:   token,
		Mode:         "tcp",
		Timeout:      2 * time.Second,
	})

	if fakeTM.failedCount != 1 {
		t.Fatalf("expected FailTask called once, got %d", fakeTM.failedCount)
	}

	var after models.Node
	after.ID = existing.ID
	if err := after.GetByID(); err != nil {
		t.Fatalf("get node after failsafe: %v", err)
	}
	if after.DelayStatus != constants.StatusSuccess || after.DelayTime != 42 {
		t.Fatalf("Fail-Safe violated! node mutated to status=%s delay=%d", after.DelayStatus, after.DelayTime)
	}
	if atomic.LoadInt32(tagCount) != 0 {
		t.Fatalf("expected 0 auto-tag executions on Fail-Safe, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestRemoteProbeSuccessPersistsLatencyQualityAndTriggersTags(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	nodeA := models.Node{
		Name:        "广东入口专线",
		Link:        "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8388",
		LinkHash:    "hash-cn-line-a",
		DelayTime:   1350,
		DelayStatus: constants.StatusTimeout,
	}
	if err := nodeA.Add(); err != nil {
		t.Fatalf("add nodeA: %v", err)
	}

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "CN-Wuhan",
		ProbeFunc: func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     38,
				SpeedStatus: constants.StatusUntested,
				LandingIP:   "8.8.8.8",
				Quality: &mihomo.QualityCheckResult{
					IsBroadcast:   false,
					IsResidential: true,
					FraudScore:    3,
					Status:        models.QualityStatusSuccess,
					Family:        models.QualityFamilyIPv4,
					IP:            "8.8.8.8",
				},
			}
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen 127.0.0.1: %v", err)
	}
	srv := httptest.NewUnstartedServer(runner.Handler())
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	RunSpeedTestWithConfig([]models.Node{nodeA}, models.TaskTriggerManual, "国内探测", &SpeedTestConfig{
		ExecutorType:  models.NodeCheckExecutorRemote,
		ProbeURL:      srv.URL,
		ProbeToken:    token,
		Mode:          "tcp",
		Timeout:       5 * time.Second,
		DetectCountry: true,
		DetectQuality: true,
	})

	if fakeTM.completed != 1 {
		t.Fatalf("expected CompleteTask=1, got %d (failed=%d: %s)", fakeTM.completed, fakeTM.failedCount, fakeTM.lastFailMsg)
	}

	var updated models.Node
	updated.ID = nodeA.ID
	if err := updated.GetByID(); err != nil {
		t.Fatalf("get updated node: %v", err)
	}
	if updated.DelayStatus != constants.StatusSuccess || updated.DelayTime != 38 {
		t.Fatalf("unexpected delay result: status=%s delay=%d", updated.DelayStatus, updated.DelayTime)
	}
	if updated.QualityStatus != models.QualityStatusSuccess || !updated.IsResidential || updated.FraudScore != 3 {
		t.Fatalf("unexpected quality result: status=%s residential=%v score=%d", updated.QualityStatus, updated.IsResidential, updated.FraudScore)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag rules triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestRemoteProbePipelineConcurrencyAndNoRace(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	const total = 65
	nodes := make([]models.Node, 0, total)
	for i := 0; i < total; i++ {
		n := models.Node{
			Name:        fmt.Sprintf("流水线节点-%02d", i+1),
			Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:%d", 10000+i),
			LinkHash:    fmt.Sprintf("hash-pipeline-%02d", i+1),
			DelayTime:   0,
			DelayStatus: constants.StatusUntested,
		}
		if err := n.Add(); err != nil {
			t.Fatalf("add node %d: %v", i, err)
		}
		nodes = append(nodes, n)
	}

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	var inFlight int32
	var maxInFlight int32

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:          token,
		Region:         "CN-Wuhan-Pipeline",
		MaxConcurrency: 64,
		ProbeFunc: func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			cur := atomic.AddInt32(&inFlight, 1)
			for {
				prev := atomic.LoadInt32(&maxInFlight)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxInFlight, prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			atomic.AddInt32(&inFlight, -1)
			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     45,
				SpeedStatus: constants.StatusUntested,
				LandingIP:   "1.1.1.1",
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

	RunSpeedTestWithConfig(nodes, models.TaskTriggerManual, "流水线并发探测", &SpeedTestConfig{
		ExecutorType:  models.NodeCheckExecutorRemote,
		ProbeURL:      srv.URL,
		ProbeToken:    token,
		Mode:          "tcp",
		Timeout:       4 * time.Second,
		DetectCountry: true,
	})

	if fakeTM.completed != 1 {
		t.Fatalf("expected CompleteTask=1, got %d (failed=%d: %s)", fakeTM.completed, fakeTM.failedCount, fakeTM.lastFailMsg)
	}
	if peak := atomic.LoadInt32(&maxInFlight); peak < 25 {
		t.Fatalf("expected multi-batch pipeline concurrency peak >= 25, got %d", peak)
	}

	for _, orig := range nodes {
		var updated models.Node
		updated.ID = orig.ID
		if err := updated.GetByID(); err != nil {
			t.Fatalf("get node %d: %v", orig.ID, err)
		}
		if updated.DelayStatus != constants.StatusSuccess || updated.DelayTime != 45 {
			t.Fatalf("node %d not updated properly: status=%s delay=%d", orig.ID, updated.DelayStatus, updated.DelayTime)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag rules triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestRemoteProbeRescuesFailedL1WithDirectL2AndUpgradesLegacyQualityURL(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	nodeA := models.Node{
		Name:        "雪山-台湾专线",
		Link:        "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8388",
		LinkHash:    "hash-snow-tw-rescue",
		DelayStatus: constants.StatusUntested,
	}
	if err := nodeA.Add(); err != nil {
		t.Fatalf("add nodeA: %v", err)
	}

	var ipPureDirectHits atomic.Int32
	l2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/info":
			ipPureDirectHits.Add(1)
			http.Error(w, "ippure must never be direct", http.StatusForbidden)
		case strings.HasPrefix(r.URL.Path, "/211.20.18.215"):
			_, _ = io.WriteString(w, `{"ip":"211.20.18.215","isp":{"asn":"AS3462","org":"HINET","isp":"Chunghwa Telecom"},"risk":{"risk_score":8,"is_datacenter":false}}`)
		case strings.HasPrefix(r.URL.Path, "/v2/211.20.18.215"):
			_, _ = io.WriteString(w, `{"status":"ok","211.20.18.215":{"proxy":"no","type":"Residential","risk":6,"provider":"Chunghwa Telecom"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(l2Srv.Close)

	t.Cleanup(purity.SetDefaultClientForTest(purity.NewClient(purity.ClientConfig{
		IPPurePrimaryURL:  l2Srv.URL + "/v1/info",
		IPPureFallbackURL: l2Srv.URL + "/v1/info",
		IPQueryBaseURL:    l2Srv.URL,
		ProxyCheckBaseURL: l2Srv.URL,
	})))
	// 模拟国内专线入口拒绝美西宿主机建代理
	t.Cleanup(purity.SetAdapterFactoryForTest(func(n models.Node) (constant.Proxy, error) {
		return nil, errors.New("cn bgp entry unreachable from us-west")
	}))

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	var receivedQualityURL string
	var reqMu sync.Mutex
	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "CN-Wuhan-Pad",
		ProbeFunc: func(_ context.Context, req probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			reqMu.Lock()
			receivedQualityURL = req.QualityCheckURL
			reqMu.Unlock()
			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     72,
				SpeedStatus: constants.StatusUntested,
				LandingIP:   "211.20.18.215",
				Quality: &mihomo.QualityCheckResult{
					Status: models.QualityStatusFailed,
					Reason: "status_429",
				},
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

	// 传入旧备用域名，验证远端下发自动升级为主域名，并且已知 LandingIP 被 L2 目标 IP 直查成功救援
	RunSpeedTestWithConfig([]models.Node{nodeA}, models.TaskTriggerManual, "国内专线救援", &SpeedTestConfig{
		ExecutorType:    models.NodeCheckExecutorRemote,
		ProbeURL:        srv.URL,
		ProbeToken:      token,
		Mode:            "tcp",
		Timeout:         5 * time.Second,
		DetectCountry:   true,
		DetectQuality:   true,
		QualityCheckURL: mihomo.FallbackQualityCheckURL,
	})

	if fakeTM.completed != 1 {
		t.Fatalf("expected CompleteTask=1, got %d (failed=%d: %s)", fakeTM.completed, fakeTM.failedCount, fakeTM.lastFailMsg)
	}
	if receivedQualityURL != mihomo.DefaultQualityCheckURL {
		t.Fatalf("dispatched QualityCheckURL = %q, want %q", receivedQualityURL, mihomo.DefaultQualityCheckURL)
	}
	if ipPureDirectHits.Load() != 0 {
		t.Fatalf("IPPure must never be called without proxy, got %d hits", ipPureDirectHits.Load())
	}

	var updated models.Node
	updated.ID = nodeA.ID
	if err := updated.GetByID(); err != nil {
		t.Fatalf("get updated node: %v", err)
	}
	if updated.QualityStatus != models.QualityStatusSuccess || updated.QualityFamily != models.QualityFamilyIPv4 || !updated.IsResidential || updated.PurityTier != models.PurityTierS || updated.FraudScore < 0 || updated.FraudScore != updated.PurityScore {
		t.Fatalf("node was not rescued as expected: %+v", updated)
	}

	cached, err := models.GetValidLandingIPPurityCache("211.20.18.215", models.DefaultLandingIPPurityCacheTTL)
	if err != nil || cached == nil || !cached.HasL2 || cached.PurityTier != models.PurityTierS {
		t.Fatalf("expected 7-day purity cache written, got %+v err=%v", cached, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag rules triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestRemoteProbePreservesHistoricalQualityWhenL1AndL2BothFail(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	// 节点库内此前已有有效质量与 S 档纯净度
	nodeA := models.Node{
		Name:          "历史S档专线",
		Link:          "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8388",
		LinkHash:      "hash-history-keep-s",
		LandingIP:     "211.20.18.215",
		IsBroadcast:   false,
		IsResidential: true,
		FraudScore:    5,
		QualityStatus: models.QualityStatusSuccess,
		QualityFamily: models.QualityFamilyIPv4,
		PurityScore:   6,
		PurityTier:    models.PurityTierS,
		PurityDetail:  `{"tier":"S","score":6,"sources":["ippure","ipquery"]}`,
	}
	if err := nodeA.Add(); err != nil {
		t.Fatalf("add nodeA: %v", err)
	}

	// L2 代理不可达且直查也禁用（模拟 L1 + L2 瞬时全超时）
	t.Cleanup(purity.SetAdapterFactoryForTest(func(n models.Node) (constant.Proxy, error) {
		return nil, errors.New("l2 proxy timeout")
	}))

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "CN-Wuhan-Pad",
		ProbeFunc: func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     85,
				SpeedStatus: constants.StatusUntested,
				LandingIP:   "211.20.18.215",
				Quality: &mihomo.QualityCheckResult{
					Status: models.QualityStatusFailed,
					Reason: "timeout",
				},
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

	RunSpeedTestWithConfig([]models.Node{nodeA}, models.TaskTriggerManual, "历史保活回归", &SpeedTestConfig{
		ExecutorType:  models.NodeCheckExecutorRemote,
		ProbeURL:      srv.URL,
		ProbeToken:    token,
		Mode:          "tcp",
		Timeout:       5 * time.Second,
		DetectCountry: true,
		DetectQuality: true,
	})

	if fakeTM.completed != 1 {
		t.Fatalf("expected CompleteTask=1, got %d (failed=%d: %s)", fakeTM.completed, fakeTM.failedCount, fakeTM.lastFailMsg)
	}

	var updated models.Node
	updated.ID = nodeA.ID
	if err := updated.GetByID(); err != nil {
		t.Fatalf("get updated node: %v", err)
	}
	if updated.QualityStatus != models.QualityStatusSuccess || updated.FraudScore != 5 || !updated.IsResidential || updated.PurityScore != 6 || updated.PurityTier != models.PurityTierS || updated.PurityDetail != nodeA.PurityDetail {
		t.Fatalf("historical quality should be preserved when L1+L2 transiently fail on same LandingIP, got: %+v", updated)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag rules triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}
