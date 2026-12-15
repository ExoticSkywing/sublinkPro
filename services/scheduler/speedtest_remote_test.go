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
	mu              sync.Mutex
	failedCount     int
	lastFailMsg     string
	completed       int
	lastCompleteMsg string
	lastResultData  map[string]any
}

func (f *fakeTaskManager) UpdateTotal(_ string, _ int) error { return nil }
func (f *fakeTaskManager) UpdateProgress(_ string, _ int, _ string, _ any) error {
	return nil
}
func (f *fakeTaskManager) CompleteTask(_ string, msg string, result any) error {
	f.mu.Lock()
	f.completed++
	f.lastCompleteMsg = msg
	if m, ok := result.(map[string]any); ok {
		f.lastResultData = m
	}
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

func TestRemoteProbeIncrementalSkipAndDynamicIPChangeRecheck(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	oldCheckedAt := models.FormatQualityCheckTime(time.Now().Add(-24 * time.Hour))

	// 1. 老节点（有效期内 + IP 未变）：应免测质量（DetectQuality=false, 0 次 L1/L2 请求）
	nodeOldSameIP := models.Node{
		Name:           "老节点-同IP免测",
		Link:           "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8381",
		LinkHash:       "hash-inc-old-same",
		LandingIP:      "203.0.113.11",
		IsResidential:  true,
		FraudScore:     4,
		QualityStatus:  models.QualityStatusSuccess,
		QualityFamily:  models.QualityFamilyIPv4,
		QualityCheckAt: oldCheckedAt,
		PurityScore:    4,
		PurityTier:     models.PurityTierS,
		PurityDetail:   `{"tier":"S","score":4}`,
	}
	// 2. 老节点（有效期内但动态换 IP：203.0.113.12 -> 198.51.100.22）：应自动触发新 IP 多源补测并刷新档位与 QualityCheckAt
	nodeOldChangedIP := models.Node{
		Name:           "老节点-动态换IP",
		Link:           "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8382",
		LinkHash:       "hash-inc-old-changed",
		LandingIP:      "203.0.113.12",
		IsResidential:  true,
		FraudScore:     5,
		QualityStatus:  models.QualityStatusSuccess,
		QualityFamily:  models.QualityFamilyIPv4,
		QualityCheckAt: oldCheckedAt,
		PurityScore:    5,
		PurityTier:     models.PurityTierS,
		PurityDetail:   `{"tier":"S","score":5}`,
	}
	// 3. 老节点（本轮偶发延迟超时）：DelayStatus=timeout，但原 S 档质量与 QualityCheckAt 不得被抹零
	nodeOldTimeout := models.Node{
		Name:           "老节点-偶发超时保活",
		Link:           "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8383",
		LinkHash:       "hash-inc-old-timeout",
		LandingIP:      "203.0.113.13",
		IsResidential:  true,
		FraudScore:     6,
		QualityStatus:  models.QualityStatusSuccess,
		QualityFamily:  models.QualityFamilyIPv4,
		QualityCheckAt: oldCheckedAt,
		PurityScore:    6,
		PurityTier:     models.PurityTierS,
		PurityDetail:   `{"tier":"S","score":6}`,
	}
	// 4. 新节点（未测质量）：应正常下发 DetectQuality=true 并完成评级与写入 QualityCheckAt
	nodeNew := models.Node{
		Name:          "新节点-需测质量",
		Link:          "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8384",
		LinkHash:      "hash-inc-new",
		QualityStatus: models.QualityStatusUntested,
		FraudScore:    -1,
		PurityScore:   -1,
	}

	for _, n := range []*models.Node{&nodeOldSameIP, &nodeOldChangedIP, &nodeOldTimeout, &nodeNew} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	var l2QueriedMu sync.Mutex
	l2QueriedIPs := map[string]int{}
	l2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/"):
			ip := strings.TrimPrefix(r.URL.Path, "/v2/")
			l2QueriedMu.Lock()
			l2QueriedIPs[ip]++
			l2QueriedMu.Unlock()
			if ip == "198.51.100.22" {
				_, _ = fmt.Fprintf(w, `{"status":"ok","%s":{"proxy":"yes","type":"VPN","risk":62,"provider":"CheapDC"}}`, ip)
			} else {
				_, _ = fmt.Fprintf(w, `{"status":"ok","%s":{"proxy":"no","type":"Hosting","risk":12,"provider":"DMIT"}}`, ip)
			}
		default:
			ip := strings.TrimPrefix(r.URL.Path, "/")
			l2QueriedMu.Lock()
			l2QueriedIPs[ip]++
			l2QueriedMu.Unlock()
			if ip == "198.51.100.22" {
				_, _ = fmt.Fprintf(w, `{"ip":"%s","isp":{"asn":"AS999","org":"CheapDC","isp":"CheapDC"},"risk":{"risk_score":65,"is_datacenter":true,"is_vpn":true}}`, ip)
			} else {
				_, _ = fmt.Fprintf(w, `{"ip":"%s","isp":{"asn":"AS36947","org":"DMIT","isp":"DMIT"},"risk":{"risk_score":14,"is_datacenter":true}}`, ip)
			}
		}
	}))
	t.Cleanup(l2Srv.Close)

	t.Cleanup(purity.SetDefaultClientForTest(purity.NewClient(purity.ClientConfig{
		IPQueryBaseURL:    l2Srv.URL,
		ProxyCheckBaseURL: l2Srv.URL,
	})))
	t.Cleanup(purity.SetAdapterFactoryForTest(func(n models.Node) (constant.Proxy, error) {
		return nil, errors.New("domestic entry unreachable from host")
	}))

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	var probeMu sync.Mutex
	probeFlags := map[int]struct {
		detectQuality bool
		detectCountry bool
	}{}

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "CN-Wuhan-Pad",
		ProbeFunc: func(_ context.Context, req probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			probeMu.Lock()
			probeFlags[item.NodeID] = struct {
				detectQuality bool
				detectCountry bool
			}{detectQuality: req.DetectQuality, detectCountry: req.DetectCountry}
			probeMu.Unlock()

			switch item.NodeID {
			case nodeOldSameIP.ID:
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusSuccess,
					DelayMs:     41,
					LandingIP:   "203.0.113.11",
				}
			case nodeOldChangedIP.ID:
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusSuccess,
					DelayMs:     48,
					LandingIP:   "198.51.100.22", // 落地 IP 发生变更！
				}
			case nodeOldTimeout.ID:
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusTimeout,
					DelayMs:     -1,
				}
			default:
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusSuccess,
					DelayMs:     55,
					LandingIP:   "198.51.100.33",
					Quality: &mihomo.QualityCheckResult{
						Status:        models.QualityStatusSuccess,
						Family:        models.QualityFamilyIPv4,
						IP:            "198.51.100.33",
						IsResidential: false,
						IsBroadcast:   false,
						FraudScore:    10,
					},
				}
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

	RunSpeedTestWithConfig(
		[]models.Node{nodeOldSameIP, nodeOldChangedIP, nodeOldTimeout, nodeNew},
		models.TaskTriggerManual,
		"增量质量免测混合批次",
		&SpeedTestConfig{
			ExecutorType:      models.NodeCheckExecutorRemote,
			ProbeURL:          srv.URL,
			ProbeToken:        token,
			Mode:              "tcp",
			Timeout:           5 * time.Second,
			DetectCountry:     false, // 即使未勾选 DetectCountry，免测批次也必须强制开启 DetectCountry=true 核对 IP
			DetectQuality:     true,
			SkipTestedQuality: true,
			QualityCacheDays:  7,
		},
	)

	if fakeTM.completed != 1 {
		t.Fatalf("expected CompleteTask=1, got %d (failed=%d: %s)", fakeTM.completed, fakeTM.failedCount, fakeTM.lastFailMsg)
	}
	if skippedVal, ok := fakeTM.lastResultData["qualitySkipped"].(int32); !ok || skippedVal != 1 {
		t.Fatalf("expected resultData[qualitySkipped]=1, got %#v", fakeTM.lastResultData["qualitySkipped"])
	}
	if !strings.Contains(fakeTM.lastCompleteMsg, "质量免测跳过: 1") {
		t.Fatalf("expected complete message to report 质量免测跳过: 1, got %q", fakeTM.lastCompleteMsg)
	}

	// 验证下发给远端探针的标记：3 个有效期内老节点均 DetectQuality=false 且 DetectCountry=true；新节点 DetectQuality=true
	for _, id := range []int{nodeOldSameIP.ID, nodeOldChangedIP.ID, nodeOldTimeout.ID} {
		f := probeFlags[id]
		if f.detectQuality || !f.detectCountry {
			t.Fatalf("old node %d dispatched flags = %+v, want detectQuality=false detectCountry=true", id, f)
		}
	}
	if !probeFlags[nodeNew.ID].detectQuality {
		t.Fatalf("new node %d should dispatch detectQuality=true", nodeNew.ID)
	}

	// 验证 L2 查询集合：同 IP 老节点与超时老节点 0 次 L2；换 IP 老节点的新 IP 与新节点正常查 L2
	l2QueriedMu.Lock()
	sameIPHits := l2QueriedIPs["203.0.113.11"]
	timeoutIPHits := l2QueriedIPs["203.0.113.13"]
	changedNewIPHits := l2QueriedIPs["198.51.100.22"]
	newNodeIPHits := l2QueriedIPs["198.51.100.33"]
	l2QueriedMu.Unlock()
	if sameIPHits != 0 || timeoutIPHits != 0 {
		t.Fatalf("skipped/timeout old nodes must trigger 0 L2 requests, got sameIP=%d timeoutIP=%d", sameIPHits, timeoutIPHits)
	}
	if changedNewIPHits == 0 || newNodeIPHits == 0 {
		t.Fatalf("expected L2 requests for changed new IP (%d) and new node IP (%d)", changedNewIPHits, newNodeIPHits)
	}

	// 核验 4 个节点的最终数据库状态
	var gotSame, gotChanged, gotTimeout, gotNew models.Node
	gotSame.ID = nodeOldSameIP.ID
	gotChanged.ID = nodeOldChangedIP.ID
	gotTimeout.ID = nodeOldTimeout.ID
	gotNew.ID = nodeNew.ID
	for _, p := range []*models.Node{&gotSame, &gotChanged, &gotTimeout, &gotNew} {
		if err := p.GetByID(); err != nil {
			t.Fatalf("GetByID(%d): %v", p.ID, err)
		}
	}

	if gotSame.PurityTier != models.PurityTierS || gotSame.FraudScore != 4 || gotSame.QualityCheckAt != oldCheckedAt {
		t.Fatalf("old same-IP node mutated unexpectedly: %+v", gotSame)
	}
	if gotChanged.LandingIP != "198.51.100.22" || gotChanged.QualityStatus != models.QualityStatusSuccess || gotChanged.PurityTier != models.PurityTierC || gotChanged.QualityCheckAt == "" || gotChanged.QualityCheckAt == oldCheckedAt {
		t.Fatalf("old changed-IP node should re-evaluate new IP to C tier with fresh QualityCheckAt: %+v", gotChanged)
	}
	if gotTimeout.DelayStatus != constants.StatusTimeout || gotTimeout.QualityStatus != models.QualityStatusSuccess || gotTimeout.PurityTier != models.PurityTierS || gotTimeout.FraudScore != 6 || gotTimeout.QualityCheckAt != oldCheckedAt {
		t.Fatalf("timeout old node must keep DelayStatus=timeout AND preserve S quality: %+v", gotTimeout)
	}
	if gotNew.QualityStatus != models.QualityStatusSuccess || gotNew.PurityTier != models.PurityTierB || gotNew.PurityScore < 34 || gotNew.QualityCheckAt == "" {
		t.Fatalf("new datacenter node should be rated B tier (>=34) with QualityCheckAt under Purity v2: %+v", gotNew)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag rules triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestRemoteProbeForceQualityRecheckBypassesTTLSkip(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	recentCheckedAt := models.FormatQualityCheckTime(time.Now().Add(-1 * time.Hour))
	nodeA := models.Node{
		Name:           "强制重测节点",
		Link:           "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8389",
		LinkHash:       "hash-force-recheck",
		LandingIP:      "203.0.113.50",
		IsResidential:  true,
		FraudScore:     3,
		QualityStatus:  models.QualityStatusSuccess,
		QualityFamily:  models.QualityFamilyIPv4,
		QualityCheckAt: recentCheckedAt,
		PurityScore:    3,
		PurityTier:     models.PurityTierS,
		PurityDetail:   `{"tier":"S","score":3}`,
	}
	if err := nodeA.Add(); err != nil {
		t.Fatalf("add nodeA: %v", err)
	}

	// 写入一份旧的 7 天缓存，验证 ForceQualityRecheck=true 同时穿透节点 TTL 与 7 天 IP 缓存
	if err := models.UpsertLandingIPPurityCache(&models.LandingIPPurityCache{
		LandingIP:   "203.0.113.50",
		HasL2:       true,
		PurityScore: 3,
		PurityTier:  models.PurityTierS,
		ReportJSON:  `{"tier":"S","score":3,"ipquery":{"riskScore":3,"isDatacenter":false}}`,
		CheckedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	var l2Hits atomic.Int32
	l2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l2Hits.Add(1)
		if strings.HasPrefix(r.URL.Path, "/v2/") {
			_, _ = io.WriteString(w, `{"status":"ok","203.0.113.50":{"proxy":"yes","type":"VPN","risk":65,"provider":"NewDC"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ip":"203.0.113.50","isp":{"asn":"AS999","org":"NewDC","isp":"NewDC"},"risk":{"risk_score":68,"is_datacenter":true,"is_vpn":true}}`)
	}))
	t.Cleanup(l2Srv.Close)

	t.Cleanup(purity.SetDefaultClientForTest(purity.NewClient(purity.ClientConfig{
		IPQueryBaseURL:    l2Srv.URL,
		ProxyCheckBaseURL: l2Srv.URL,
	})))
	t.Cleanup(purity.SetAdapterFactoryForTest(func(n models.Node) (constant.Proxy, error) {
		return nil, errors.New("proxy unavailable")
	}))

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	var dispatchedDetectQuality atomic.Bool
	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "CN-Wuhan-Pad",
		ProbeFunc: func(_ context.Context, req probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			dispatchedDetectQuality.Store(req.DetectQuality)
			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     30,
				LandingIP:   "203.0.113.50",
				Quality: &mihomo.QualityCheckResult{
					Status:        models.QualityStatusSuccess,
					Family:        models.QualityFamilyIPv4,
					IP:            "203.0.113.50",
					IsResidential: false,
					IsBroadcast:   false,
					FraudScore:    60,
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

	RunSpeedTestWithConfig([]models.Node{nodeA}, models.TaskTriggerManual, "强制重测", &SpeedTestConfig{
		ExecutorType:        models.NodeCheckExecutorRemote,
		ProbeURL:            srv.URL,
		ProbeToken:          token,
		Mode:                "tcp",
		Timeout:             5 * time.Second,
		DetectCountry:       true,
		DetectQuality:       true,
		SkipTestedQuality:   true,
		QualityCacheDays:    7,
		ForceQualityRecheck: true,
	})

	if fakeTM.completed != 1 {
		t.Fatalf("expected CompleteTask=1, got %d", fakeTM.completed)
	}
	if !dispatchedDetectQuality.Load() {
		t.Fatalf("ForceQualityRecheck=true must dispatch DetectQuality=true")
	}
	if l2Hits.Load() < 2 {
		t.Fatalf("ForceQualityRecheck=true should bypass 7-day cache and hit L2, got %d hits", l2Hits.Load())
	}

	var updated models.Node
	updated.ID = nodeA.ID
	if err := updated.GetByID(); err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if updated.PurityTier != models.PurityTierC || updated.FraudScore != 60 || updated.QualityCheckAt == recentCheckedAt {
		t.Fatalf("ForceQualityRecheck should update tier to C and refresh QualityCheckAt, got %+v", updated)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag rules triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}
