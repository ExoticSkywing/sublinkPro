package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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

type fakeProgressEvent struct {
	progress    int
	currentItem string
	result      map[string]any
}

type fakeTotalUpdate struct {
	total           int
	currentProgress int
}

type fakeTaskManager struct {
	mu                     sync.Mutex
	failedCount            int
	lastFailMsg            string
	completed              int
	lastCompleteMsg        string
	lastResultData         map[string]any
	currentProgress        int
	totalUpdates           []int
	totalUpdateDetails     []fakeTotalUpdate
	totalUpdatesAtComplete []int
	totalOverflowErrors    []string
	progressEvents         []fakeProgressEvent
}

func (f *fakeTaskManager) UpdateTotal(_ string, total int) error {
	f.mu.Lock()
	f.totalUpdates = append(f.totalUpdates, total)
	f.totalUpdateDetails = append(f.totalUpdateDetails, fakeTotalUpdate{
		total:           total,
		currentProgress: f.currentProgress,
	})
	if f.currentProgress > total {
		f.totalOverflowErrors = append(f.totalOverflowErrors, fmt.Sprintf("UpdateTotal(%d) while currentProgress=%d", total, f.currentProgress))
	}
	f.mu.Unlock()
	return nil
}
func (f *fakeTaskManager) UpdateProgress(_ string, progress int, currentItem string, result any) error {
	f.mu.Lock()
	f.currentProgress = progress
	var copied map[string]any
	if m, ok := result.(map[string]any); ok {
		copied = make(map[string]any, len(m))
		for k, v := range m {
			copied[k] = v
		}
	}
	f.progressEvents = append(f.progressEvents, fakeProgressEvent{
		progress:    progress,
		currentItem: currentItem,
		result:      copied,
	})
	f.mu.Unlock()
	return nil
}
func (f *fakeTaskManager) CompleteTask(_ string, msg string, result any) error {
	f.mu.Lock()
	f.completed++
	f.lastCompleteMsg = msg
	f.totalUpdatesAtComplete = append([]int(nil), f.totalUpdates...)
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
	oldRetryCooldown := remoteRetryCooldown
	oldHealthTimeout := remoteHealthTimeout
	oldHealthMaxAttempts := remoteHealthMaxAttempts
	oldHealthRetryDelay := remoteHealthRetryDelay
	oldPullRetryDelay := pullRetryDelay
	remoteRetryCooldown = 10 * time.Millisecond
	remoteHealthRetryDelay = 5 * time.Millisecond
	pullRetryDelay = 1 * time.Millisecond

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
		fakeTM.mu.Lock()
		overflows := append([]string(nil), fakeTM.totalOverflowErrors...)
		fakeTM.mu.Unlock()
		if len(overflows) > 0 {
			t.Errorf("progress exceeded total during UpdateTotal: %v", overflows)
		}
		restorePurityClient()
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		adaptiveConcurrencyFactory = oldFactory
		taskManagerGetter = oldTM
		autoTagRulesApplier = oldTagApplier
		remoteRetryCooldown = oldRetryCooldown
		remoteHealthTimeout = oldHealthTimeout
		remoteHealthMaxAttempts = oldHealthMaxAttempts
		remoteHealthRetryDelay = oldHealthRetryDelay
		pullRetryDelay = oldPullRetryDelay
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

func TestInterleaveNodesByEntryHostRoundRobin(t *testing.T) {
	// 基础 Round-Robin 与桶内保序验证
	basic := []models.Node{
		{ID: 1, LinkHost: "a.example.com"},
		{ID: 2, LinkHost: "A.EXAMPLE.COM."},
		{ID: 3, LinkHost: "b.example.com"},
		{ID: 4, LinkHost: "b.example.com:443"},
		{ID: 5, LinkHost: "c.example.com"},
		{ID: 6, LinkHost: "c.example.com"},
	}
	gotBasic := interleaveNodesByEntryHost(basic)
	gotIDs := make([]int, 0, len(gotBasic))
	for _, n := range gotBasic {
		gotIDs = append(gotIDs, n.ID)
	}
	wantIDs := []int{1, 3, 5, 2, 4, 6}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("basic interleave IDs = %v, want %v", gotIDs, wantIDs)
	}
	if basic[1].ID != 2 || basic[2].ID != 3 {
		t.Fatalf("input slice was mutated: %+v", basic)
	}

	if len(interleaveNodesByEntryHost(nil)) != 0 {
		t.Fatalf("expected empty result for nil input")
	}
	if single := interleaveNodesByEntryHost(basic[:1]); len(single) != 1 || single[0].ID != 1 {
		t.Fatalf("unexpected single-node result: %+v", single)
	}

	// 模拟 4 个共享中转入口连续排列（含 LinkHost、ss 链接、base64 vmess 链接及 URL 回退）
	vmessPayload := base64.StdEncoding.EncodeToString([]byte(`{"add":"entry-d.example.com","port":"443","id":"550e8400-e29b-41d4-a716-446655440000","aid":"0","net":"ws","ps":"qu"}`))
	var input []models.Node
	expectedByHost := map[string][]int{}
	nextID := 1
	addNode := func(canonicalHost string, n models.Node) {
		n.ID = nextID
		nextID++
		input = append(input, n)
		expectedByHost[canonicalHost] = append(expectedByHost[canonicalHost], n.ID)
	}
	for i := 0; i < 10; i++ {
		host := "entry-a.example.com"
		if i%2 == 1 {
			host = "ENTRY-A.EXAMPLE.COM."
		}
		addNode("entry-a.example.com", models.Node{LinkHost: host, Link: fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@entry-a.example.com:%d", 10000+i)})
	}
	for i := 0; i < 9; i++ {
		addNode("entry-b.example.com", models.Node{Link: fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@entry-b.example.com:%d", 11000+i)})
	}
	for i := 0; i < 9; i++ {
		addNode("entry-c.example.com", models.Node{LinkHost: "entry-c.example.com"})
	}
	for i := 0; i < 8; i++ {
		addNode("entry-d.example.com", models.Node{Link: "vmess://" + vmessPayload})
	}
	addNode("fallback.example.com", models.Node{Link: "custom://user@FALLBACK.EXAMPLE.COM:8443"})

	interleaved := interleaveNodesByEntryHost(input)
	if len(interleaved) != len(input) {
		t.Fatalf("len = %d, want %d", len(interleaved), len(input))
	}

	seenByHost := map[string][]int{}
	seenIDs := map[int]bool{}
	for _, n := range interleaved {
		if seenIDs[n.ID] {
			t.Fatalf("duplicate node ID %d after interleave", n.ID)
		}
		seenIDs[n.ID] = true
		h := resolveNodeEntryHost(n)
		seenByHost[h] = append(seenByHost[h], n.ID)
	}
	for host, want := range expectedByHost {
		if !slices.Equal(seenByHost[host], want) {
			t.Fatalf("host %s relative order = %v, want %v", host, seenByHost[host], want)
		}
	}

	jobs := appendRemoteBatchJobs(nil, interleaved, false, probe.DefaultBatchSize)
	for batchIdx, job := range jobs {
		counts := map[string]int{}
		for _, n := range job.chunk {
			counts[resolveNodeEntryHost(n)]++
		}
		for host, cnt := range counts {
			if cnt > 6 {
				t.Fatalf("batch %d still clusters host %s with %d nodes (counts=%v)", batchIdx, host, cnt, counts)
			}
		}
	}
}

func TestRemoteProbeSerialQueueByPrimaryURL(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	task2IDs := map[int]bool{}
	var task1Nodes, task2Nodes, taskBNodes []models.Node
	for i := 0; i < 6; i++ {
		n1 := models.Node{
			Name:     fmt.Sprintf("serial-t1-%d", i),
			Link:     fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:%d", 12000+i),
			LinkHash: fmt.Sprintf("hash-serial-t1-%d", i),
		}
		if err := n1.Add(); err != nil {
			t.Fatalf("add n1: %v", err)
		}
		task1Nodes = append(task1Nodes, n1)

		n2 := models.Node{
			Name:     fmt.Sprintf("serial-t2-%d", i),
			Link:     fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:%d", 13000+i),
			LinkHash: fmt.Sprintf("hash-serial-t2-%d", i),
		}
		if err := n2.Add(); err != nil {
			t.Fatalf("add n2: %v", err)
		}
		task2Nodes = append(task2Nodes, n2)
		task2IDs[n2.ID] = true
	}
	nb := models.Node{
		Name:     "serial-tb-0",
		Link:     "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:14000",
		LinkHash: "hash-serial-tb-0",
	}
	if err := nb.Add(); err != nil {
		t.Fatalf("add nb: %v", err)
	}
	taskBNodes = append(taskBNodes, nb)

	var (
		muA                       sync.Mutex
		activeByTaskA             = map[int]int{}
		maxConcurrentTasksOnProbe int
		taskOrderSeq              int
		firstSeqByTask            = map[int]int{}
		lastSeqByTask             = map[int]int{}
		task1Entered              = make(chan struct{})
		task1EnteredOnce          sync.Once
		releaseTask1Gate          = make(chan struct{})
		task2Started              atomic.Bool
		probeBEntered             = make(chan struct{})
		probeBEnteredOnce         sync.Once
	)

	runnerA, err := probe.NewRunner(probe.ServerConfig{
		Token:          token,
		Region:         "CN-A",
		MaxConcurrency: 16,
		ProbeFunc: func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			taskNum := 1
			if task2IDs[item.NodeID] {
				taskNum = 2
				task2Started.Store(true)
			}

			muA.Lock()
			taskOrderSeq++
			if firstSeqByTask[taskNum] == 0 {
				firstSeqByTask[taskNum] = taskOrderSeq
			}
			activeByTaskA[taskNum]++
			activeDistinct := 0
			for _, cnt := range activeByTaskA {
				if cnt > 0 {
					activeDistinct++
				}
			}
			if activeDistinct > maxConcurrentTasksOnProbe {
				maxConcurrentTasksOnProbe = activeDistinct
			}
			muA.Unlock()

			if taskNum == 1 {
				task1EnteredOnce.Do(func() { close(task1Entered) })
				select {
				case <-releaseTask1Gate:
				case <-time.After(5 * time.Second):
				}
			}

			muA.Lock()
			taskOrderSeq++
			lastSeqByTask[taskNum] = taskOrderSeq
			activeByTaskA[taskNum]--
			muA.Unlock()

			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     25,
			}
		},
	})
	if err != nil {
		t.Fatalf("NewRunner A: %v", err)
	}
	lnA, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen A: %v", err)
	}
	srvA := httptest.NewUnstartedServer(runnerA.Handler())
	srvA.Listener = lnA
	srvA.Start()
	t.Cleanup(srvA.Close)

	runnerB, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "CN-B",
		ProbeFunc: func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			probeBEnteredOnce.Do(func() { close(probeBEntered) })
			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     18,
			}
		},
	})
	if err != nil {
		t.Fatalf("NewRunner B: %v", err)
	}
	lnB, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen B: %v", err)
	}
	srvB := httptest.NewUnstartedServer(runnerB.Handler())
	srvB.Listener = lnB
	srvB.Start()
	t.Cleanup(srvB.Close)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		RunSpeedTestWithConfig(task1Nodes, models.TaskTriggerManual, "串行任务1", &SpeedTestConfig{
			ExecutorType: models.NodeCheckExecutorRemote,
			ProbeURL:     srvA.URL,
			ProbeToken:   token,
			Mode:         "tcp",
			Timeout:      3 * time.Second,
		})
	}()

	select {
	case <-task1Entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for task 1 to enter probe A")
	}

	// 使用大小写与尾部斜杠变体 + 备用地址，验证按规范化主探针地址命中同一串行锁
	wg.Add(1)
	go func() {
		defer wg.Done()
		RunSpeedTestWithConfig(task2Nodes, models.TaskTriggerScheduled, "串行任务2", &SpeedTestConfig{
			ExecutorType: models.NodeCheckExecutorRemote,
			ProbeURL:     strings.ToUpper(srvA.URL) + "/ , " + srvB.URL,
			ProbeToken:   token,
			Mode:         "tcp",
			Timeout:      3 * time.Second,
		})
	}()

	// 不同探针 B 在探针 A 持有锁期间必须能立即并行执行
	wg.Add(1)
	go func() {
		defer wg.Done()
		RunSpeedTestWithConfig(taskBNodes, models.TaskTriggerManual, "独立探针B任务", &SpeedTestConfig{
			ExecutorType: models.NodeCheckExecutorRemote,
			ProbeURL:     srvB.URL,
			ProbeToken:   token,
			Mode:         "tcp",
			Timeout:      3 * time.Second,
		})
	}()

	select {
	case <-probeBEntered:
	case <-time.After(3 * time.Second):
		close(releaseTask1Gate)
		t.Fatal("probe B was blocked while probe A held its serial lock")
	}

	// 等待探针 A 锁期间 ctx 取消应立即返回 cancelled=true
	cancelCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	var (
		cancelledResults []models.SpeedTestResult
		cSucc, cFail     int32
		cSkip, cDone     int32
		wasCancelled     bool
	)
	abort := executeRemoteSpeedTestStage(
		cancelCtx, "cancel-wait", fakeTM, taskBNodes,
		&SpeedTestConfig{
			ExecutorType: models.NodeCheckExecutorRemote,
			ProbeURL:     srvA.URL + "/",
			ProbeToken:   token,
			Mode:         "tcp",
			Timeout:      3 * time.Second,
		},
		&cancelledResults, &cSucc, &cFail, &cSkip, &cDone, &wasCancelled, nil,
	)
	if abort || !wasCancelled {
		close(releaseTask1Gate)
		t.Fatalf("expected cancelled while waiting for probe A lock (abort=%v cancelled=%v)", abort, wasCancelled)
	}

	if task2Started.Load() {
		close(releaseTask1Gate)
		t.Fatal("task 2 started executing on probe A while task 1 was still active")
	}

	close(releaseTask1Gate)
	wg.Wait()

	fakeTM.mu.Lock()
	completed := fakeTM.completed
	failed := fakeTM.failedCount
	fakeTM.mu.Unlock()
	if completed != 3 || failed != 0 {
		t.Fatalf("expected 3 completed tasks and 0 failed, got completed=%d failed=%d", completed, failed)
	}

	muA.Lock()
	peakTasks := maxConcurrentTasksOnProbe
	t1First, t1Last := firstSeqByTask[1], lastSeqByTask[1]
	t2First, t2Last := firstSeqByTask[2], lastSeqByTask[2]
	muA.Unlock()
	if peakTasks != 1 {
		t.Fatalf("expected maxConcurrentTasksOnSameProbe == 1, got %d", peakTasks)
	}
	if t1First == 0 || t2First == 0 || !(t1Last < t2First) {
		t.Fatalf("expected strict non-overlapping execution t1 before t2 on probe A, got t1=[%d,%d] t2=[%d,%d]", t1First, t1Last, t2First, t2Last)
	}

	remoteProbeLocksMu.Lock()
	remainingLocks := len(remoteProbeLocks)
	remoteProbeLocksMu.Unlock()
	if remainingLocks != 0 {
		t.Fatalf("expected remoteProbeLocks cleaned up, got %d entries", remainingLocks)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 3 {
		t.Fatalf("expected 3 auto-tag triggers, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestRemoteProbeSecondChanceLowConcurrencyRetry(t *testing.T) {
	if remoteRetryCooldown != 800*time.Millisecond {
		t.Fatalf("default remoteRetryCooldown = %v, want 800ms", remoteRetryCooldown)
	}

	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	oldCheckedAt := models.FormatQualityCheckTime(time.Now().Add(-12 * time.Hour))
	hosts := []string{"entry-a.example.com", "entry-b.example.com", "entry-c.example.com", "entry-d.example.com"}

	var (
		allNodes          []models.Node
		healthyIDs        = map[int]bool{}
		flakyIDs          = map[int]bool{}
		flakyErrID        int
		flakySkipSameID   int
		flakySkipChangeID int
		deadIDs           = map[int]bool{}
		permErrID         int
	)

	addNode := func(n models.Node) models.Node {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
		allNodes = append(allNodes, n)
		return n
	}

	// 6 个首轮健康节点
	for i := 0; i < 6; i++ {
		n := addNode(models.Node{
			Name:        fmt.Sprintf("healthy-%d", i),
			LinkHost:    hosts[i%len(hosts)],
			Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@%s:%d", hosts[i%len(hosts)], 15000+i),
			LinkHash:    fmt.Sprintf("hash-retry-healthy-%d", i),
			DelayStatus: constants.StatusUntested,
		})
		healthyIDs[n.ID] = true
	}

	// 11 个普通限流超时节点（>4 并发超时，<=4 并发恢复），按宿主连续插入验证重试也交错分批（>12 拆分）
	for i := 0; i < 11; i++ {
		host := hosts[i/3]
		n := addNode(models.Node{
			Name:        fmt.Sprintf("flaky-timeout-%d", i),
			LinkHost:    host,
			Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@%s:%d", host, 16000+i),
			LinkHash:    fmt.Sprintf("hash-retry-flaky-%d", i),
			DelayStatus: constants.StatusUntested,
		})
		flakyIDs[n.ID] = true
	}

	// 1 个瞬时 StatusError 节点（非永久解析错误，应被复测捞回）
	nFlakyErr := addNode(models.Node{
		Name:        "flaky-transient-err",
		LinkHost:    hosts[3],
		Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@%s:16099", hosts[3]),
		LinkHash:    "hash-retry-flaky-err",
		DelayStatus: constants.StatusUntested,
	})
	flakyErrID = nFlakyErr.ID
	flakyIDs[nFlakyErr.ID] = true

	// 1 个有效期内老节点（同 IP 捞回后应计入 qualitySkippedCount 并保留 S 档质量）
	nSkipSame := addNode(models.Node{
		Name:           "flaky-skip-same-ip",
		LinkHost:       hosts[0],
		Link:           fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@%s:16100", hosts[0]),
		LinkHash:       "hash-retry-skip-same",
		LandingIP:      "203.0.113.71",
		IsResidential:  true,
		FraudScore:     4,
		QualityStatus:  models.QualityStatusSuccess,
		QualityFamily:  models.QualityFamilyIPv4,
		QualityCheckAt: oldCheckedAt,
		PurityScore:    4,
		PurityTier:     models.PurityTierS,
		PurityDetail:   `{"tier":"S","score":4}`,
	})
	flakySkipSameID = nSkipSame.ID
	flakyIDs[nSkipSame.ID] = true

	// 1 个有效期内老节点（捞回时落地 IP 变更，应清空旧质量且不计入 qualitySkippedCount）
	nSkipChange := addNode(models.Node{
		Name:           "flaky-skip-changed-ip",
		LinkHost:       hosts[1],
		Link:           fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@%s:16101", hosts[1]),
		LinkHash:       "hash-retry-skip-change",
		LandingIP:      "203.0.113.72",
		IsResidential:  true,
		FraudScore:     5,
		QualityStatus:  models.QualityStatusSuccess,
		QualityFamily:  models.QualityFamilyIPv4,
		QualityCheckAt: oldCheckedAt,
		PurityScore:    5,
		PurityTier:     models.PurityTierS,
		PurityDetail:   `{"tier":"S","score":5}`,
	})
	flakySkipChangeID = nSkipChange.ID
	flakyIDs[nSkipChange.ID] = true

	// 3 个真正不可用节点（即使 <=4 并发依然 timeout）
	for i := 0; i < 3; i++ {
		n := addNode(models.Node{
			Name:        fmt.Sprintf("dead-%d", i),
			LinkHost:    hosts[i%len(hosts)],
			Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@%s:%d", hosts[i%len(hosts)], 17000+i),
			LinkHash:    fmt.Sprintf("hash-retry-dead-%d", i),
			DelayStatus: constants.StatusUntested,
		})
		deadIDs[n.ID] = true
	}

	// 1 个永久解析错误节点（不应触发二次复测）
	nPermErr := addNode(models.Node{
		Name:        "perm-parse-err",
		LinkHost:    hosts[2],
		Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@%s:18000", hosts[2]),
		LinkHash:    "hash-retry-perm-err",
		DelayStatus: constants.StatusUntested,
	})
	permErrID = nPermErr.ID

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	var (
		mu                 sync.Mutex
		attemptsByNode     = map[int]int{}
		primaryConcSeen    []int
		retryConcSeen      []int
		retryTimeoutSeen   []int
		retryBatchSizes    []int
		retryDetectQuality = map[int]bool{}
		retryActiveBatches int
		retryMaxBatches    int
		retryHTTPBatches   int
		retryInFlight      int
		retryMaxInFlight   int
	)

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:          token,
		Region:         "CN-SharedEntry-Sim",
		MaxConcurrency: 64,
		ProbeFunc: func(_ context.Context, req probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			mu.Lock()
			attemptsByNode[item.NodeID]++
			if req.Concurrency > 5 {
				primaryConcSeen = append(primaryConcSeen, req.Concurrency)
			} else {
				retryConcSeen = append(retryConcSeen, req.Concurrency)
				retryTimeoutSeen = append(retryTimeoutSeen, req.TimeoutSeconds)
				retryBatchSizes = append(retryBatchSizes, len(req.Nodes))
				retryDetectQuality[item.NodeID] = req.DetectQuality
				retryInFlight++
				if retryInFlight > retryMaxInFlight {
					retryMaxInFlight = retryInFlight
				}
			}
			mu.Unlock()

			if req.Concurrency <= 5 {
				time.Sleep(5 * time.Millisecond)
				mu.Lock()
				retryInFlight--
				mu.Unlock()
			}

			switch {
			case healthyIDs[item.NodeID]:
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusSuccess,
					DelayMs:     40,
					LandingIP:   "198.51.100.1",
				}
			case item.NodeID == permErrID:
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusError,
					DelayMs:     -1,
					Error:       "convert link to proxy error: 不支持的协议类型",
				}
			case deadIDs[item.NodeID]:
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusTimeout,
					DelayMs:     -1,
					Error:       "context deadline exceeded",
				}
			case flakyIDs[item.NodeID]:
				if req.Concurrency > 5 {
					if item.NodeID == flakyErrID {
						return probe.ProbeNodeResult{
							NodeID:      item.NodeID,
							DelayStatus: constants.StatusError,
							DelayMs:     -1,
							Error:       "dial tcp: i/o timeout",
						}
					}
					return probe.ProbeNodeResult{
						NodeID:      item.NodeID,
						DelayStatus: constants.StatusTimeout,
						DelayMs:     -1,
						Error:       "rate limited burst timeout",
					}
				}
				landingIP := "198.51.100.88"
				if item.NodeID == flakySkipSameID {
					landingIP = "203.0.113.71"
				} else if item.NodeID == flakySkipChangeID {
					landingIP = "198.51.100.99"
				}
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusSuccess,
					DelayMs:     66,
					LandingIP:   landingIP,
				}
			default:
				return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusTimeout, DelayMs: -1}
			}
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	baseHandler := runner.Handler()
	wrappedHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/probe/batch" {
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if strings.Contains(string(body), `"concurrency":5`) {
				mu.Lock()
				retryHTTPBatches++
				retryActiveBatches++
				if retryActiveBatches > retryMaxBatches {
					retryMaxBatches = retryActiveBatches
				}
				mu.Unlock()
				defer func() {
					mu.Lock()
					retryActiveBatches--
					mu.Unlock()
				}()
			}
			r.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		baseHandler.ServeHTTP(w, r)
	})

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httptest.NewUnstartedServer(wrappedHandler)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	t.Cleanup(purity.SetAdapterFactoryForTest(func(_ models.Node) (constant.Proxy, error) {
		return nil, errors.New("offline test")
	}))

	RunSpeedTestWithConfig(allNodes, models.TaskTriggerScheduled, "共享入口复测捞回", &SpeedTestConfig{
		ExecutorType:      models.NodeCheckExecutorRemote,
		ProbeURL:          srv.URL,
		ProbeToken:        token,
		Mode:              "tcp",
		Timeout:           4 * time.Second, // retry timeout = min(max(4, 4), 15) = 4
		DetectCountry:     true,
		DetectQuality:     true,
		SkipTestedQuality: true,
		QualityCacheDays:  7,
	})

	fakeTM.mu.Lock()
	completed := fakeTM.completed
	failed := fakeTM.failedCount
	resData := fakeTM.lastResultData
	totalUpdatesAtComplete := append([]int(nil), fakeTM.totalUpdatesAtComplete...)
	fakeTM.mu.Unlock()
	if completed != 1 || failed != 0 {
		t.Fatalf("expected CompleteTask=1 failed=0, got completed=%d failed=%d", completed, failed)
	}
	// 24 节点先进入二次复测扩展 (24+17=41 -> 24)，随后进入 purity_enrich 为 3 个未命中缓存的唯一落地 IP 扩展 (24+3=27 -> 24)
	if !slices.Equal(totalUpdatesAtComplete, []int{41, 24, 27, 24}) {
		t.Fatalf("totalUpdatesAtComplete = %v, want [41 24 27 24]", totalUpdatesAtComplete)
	}
	if gotSucc, _ := resData["success"].(int32); gotSucc != 20 {
		t.Fatalf("resultData[success] = %#v, want 20", resData["success"])
	}
	if gotFail, _ := resData["fail"].(int32); gotFail != 4 {
		t.Fatalf("resultData[fail] = %#v, want 4", resData["fail"])
	}
	if gotSkipped, _ := resData["qualitySkipped"].(int32); gotSkipped != 1 {
		t.Fatalf("resultData[qualitySkipped] = %#v, want 1", resData["qualitySkipped"])
	}

	mu.Lock()
	if len(primaryConcSeen) != 24 {
		mu.Unlock()
		t.Fatalf("expected 24 primary probes, got %d", len(primaryConcSeen))
	}
	// 3 个主批次（2 skipQuality + 20 needQuality + 2 needQuality），默认总并发封顶 36，每批并发 12
	for _, c := range primaryConcSeen {
		if c != 12 {
			mu.Unlock()
			t.Fatalf("primary per-worker concurrency = %d, want 12 (capped from 64 to 36 across 3 workers)", c)
		}
	}
	if len(retryConcSeen) != 17 {
		mu.Unlock()
		t.Fatalf("expected 17 retry probes (14 flaky + 3 dead, excluding permErr), got %d", len(retryConcSeen))
	}
	// 17 个待复测节点落入中批量区间 (13..36)：2 路流水线 × 每批并发 5 = 10（仍显著低于首轮 36）
	for _, c := range retryConcSeen {
		if c != 5 {
			mu.Unlock()
			t.Fatalf("retry concurrency = %d, want 5", c)
		}
	}
	for _, ts := range retryTimeoutSeen {
		if ts != 4 {
			mu.Unlock()
			t.Fatalf("retry timeoutSeconds = %d, want 4", ts)
		}
	}
	for _, sz := range retryBatchSizes {
		if sz > 12 {
			mu.Unlock()
			t.Fatalf("retry batch size = %d, want <= 12", sz)
		}
	}
	// 2 skipQuality (1 批) + 15 needQuality (12 + 3 = 2 批) = 3 个重试批次，最多 2 路流水线并发、总在途 <= 10
	if retryHTTPBatches != 3 || retryMaxBatches > 2 || retryMaxInFlight > 10 {
		mu.Unlock()
		t.Fatalf("unexpected retry execution shape: batches=%d maxConcurrentBatches=%d maxInFlight=%d", retryHTTPBatches, retryMaxBatches, retryMaxInFlight)
	}
	if attemptsByNode[permErrID] != 1 {
		mu.Unlock()
		t.Fatalf("permanent parse error node should not be retried, got %d attempts", attemptsByNode[permErrID])
	}
	if retryDetectQuality[flakySkipSameID] || retryDetectQuality[flakySkipChangeID] {
		mu.Unlock()
		t.Fatalf("skipQuality retry nodes must keep DetectQuality=false")
	}
	mu.Unlock()

	for _, orig := range allNodes {
		var got models.Node
		got.ID = orig.ID
		if err := got.GetByID(); err != nil {
			t.Fatalf("GetByID(%d): %v", orig.ID, err)
		}
		switch {
		case healthyIDs[orig.ID]:
			if got.DelayStatus != constants.StatusSuccess || got.DelayTime != 40 {
				t.Fatalf("healthy node %d unexpected: status=%s delay=%d", orig.ID, got.DelayStatus, got.DelayTime)
			}
		case flakyIDs[orig.ID]:
			if got.DelayStatus != constants.StatusSuccess || got.DelayTime != 66 {
				t.Fatalf("flaky node %d (%s) was not rescued: status=%s delay=%d", orig.ID, orig.Name, got.DelayStatus, got.DelayTime)
			}
			if orig.ID == flakySkipSameID && (got.PurityTier != models.PurityTierS || got.QualityCheckAt != oldCheckedAt) {
				t.Fatalf("rescued same-IP skipQuality node lost cached quality: %+v", got)
			}
			if orig.ID == flakySkipChangeID && (got.LandingIP != "198.51.100.99" || got.QualityStatus == models.QualityStatusSuccess) {
				t.Fatalf("rescued changed-IP skipQuality node should reset stale quality and update LandingIP: %+v", got)
			}
		case deadIDs[orig.ID]:
			if got.DelayStatus != constants.StatusTimeout {
				t.Fatalf("dead node %d expected StatusTimeout, got %s", orig.ID, got.DelayStatus)
			}
		case orig.ID == permErrID:
			if got.DelayStatus != constants.StatusError {
				t.Fatalf("perm error node %d expected StatusError, got %s", orig.ID, got.DelayStatus)
			}
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestRemoteProbeRetryBatchFailureKeepsPrimaryResults(t *testing.T) {
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	nOK := models.Node{Name: "retry-err-ok", Link: "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:19001", LinkHash: "hash-rerr-ok"}
	nTimeout := models.Node{Name: "retry-err-to", Link: "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:19002", LinkHash: "hash-rerr-to"}
	if err := nOK.Add(); err != nil {
		t.Fatalf("add nOK: %v", err)
	}
	if err := nTimeout.Add(); err != nil {
		t.Fatalf("add nTimeout: %v", err)
	}

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	var retryCalls atomic.Int32
	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "CN-Flaky-Disconnect",
		ProbeFunc: func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			if item.NodeID == nOK.ID {
				return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusSuccess, DelayMs: 33}
			}
			return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusTimeout, DelayMs: -1}
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	baseHandler := runner.Handler()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/probe/batch" {
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if strings.Contains(string(body), `"concurrency":4`) {
				retryCalls.Add(1)
				http.Error(w, "probe disconnected", http.StatusBadGateway)
				return
			}
			r.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		baseHandler.ServeHTTP(w, r)
	}))
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	RunSpeedTestWithConfig([]models.Node{nOK, nTimeout}, models.TaskTriggerManual, "复测断联保底", &SpeedTestConfig{
		ExecutorType: models.NodeCheckExecutorRemote,
		ProbeURL:     srv.URL,
		ProbeToken:   token,
		Mode:         "tcp",
		Timeout:      3 * time.Second,
	})

	if retryCalls.Load() != 1 {
		t.Fatalf("expected 1 retry batch attempt, got %d", retryCalls.Load())
	}
	fakeTM.mu.Lock()
	completed := fakeTM.completed
	failed := fakeTM.failedCount
	fakeTM.mu.Unlock()
	if completed != 1 || failed != 0 {
		t.Fatalf("retry HTTP failure must keep primary results without failing task: completed=%d failed=%d", completed, failed)
	}

	var gotOK, gotTO models.Node
	gotOK.ID = nOK.ID
	gotTO.ID = nTimeout.ID
	if err := gotOK.GetByID(); err != nil {
		t.Fatalf("get nOK: %v", err)
	}
	if err := gotTO.GetByID(); err != nil {
		t.Fatalf("get nTimeout: %v", err)
	}
	if gotOK.DelayStatus != constants.StatusSuccess || gotTO.DelayStatus != constants.StatusTimeout {
		t.Fatalf("unexpected persisted states: ok=%s to=%s", gotOK.DelayStatus, gotTO.DelayStatus)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestRemoteProbeHealthDefaultsAndColdStartWakeup(t *testing.T) {
	if remoteHealthTimeout != 8*time.Second || remoteHealthMaxAttempts != 3 || remoteHealthRetryDelay != 1500*time.Millisecond {
		t.Fatalf("unexpected remote health defaults: timeout=%v attempts=%d delay=%v", remoteHealthTimeout, remoteHealthMaxAttempts, remoteHealthRetryDelay)
	}

	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

	n := models.Node{
		Name:        "冷启动节点",
		Link:        "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:19101",
		LinkHash:    "hash-coldstart-1",
		DelayStatus: constants.StatusUntested,
	}
	if err := n.Add(); err != nil {
		t.Fatalf("add node: %v", err)
	}

	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  token,
		Region: "CN-ColdStart",
		ProbeFunc: func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
			return probe.ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     51,
			}
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	var healthCalls atomic.Int32
	baseHandler := runner.Handler()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			c := healthCalls.Add(1)
			if c == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if c == 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	RunSpeedTestWithConfig([]models.Node{n}, models.TaskTriggerScheduled, "冷启动唤醒", &SpeedTestConfig{
		ExecutorType: models.NodeCheckExecutorRemote,
		ProbeURL:     srv.URL,
		ProbeToken:   token,
		Mode:         "tcp",
		Timeout:      2 * time.Second,
	})

	if healthCalls.Load() != 3 {
		t.Fatalf("expected 3 health calls for cold-start wakeup, got %d", healthCalls.Load())
	}
	fakeTM.mu.Lock()
	completed := fakeTM.completed
	failed := fakeTM.failedCount
	fakeTM.mu.Unlock()
	if completed != 1 || failed != 0 {
		t.Fatalf("expected wakeup to complete without fail-safe: completed=%d failed=%d", completed, failed)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(tagCount) != 1 {
		t.Fatalf("expected auto-tag triggered once, got %d", atomic.LoadInt32(tagCount))
	}
}

func TestNormalizeRemoteProbeLink(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantSNI string
	}{
		{
			name:    "trojan peer only with special password and fragment",
			input:   "trojan://p@ss+w%21rd:123@relay.example.com:10094?allowInsecure=1&peer=sni.example.com#Node%201%20[IEPL]/测试",
			want:    "trojan://p@ss+w%21rd:123@relay.example.com:10094?allowInsecure=1&peer=sni.example.com&sni=sni.example.com#Node%201%20[IEPL]/测试",
			wantSNI: "sni.example.com",
		},
		{
			name:    "trojan uppercase scheme without fragment",
			input:   "TROJAN://pw@relay.example.com:10094?peer=sni.example.com",
			want:    "TROJAN://pw@relay.example.com:10094?peer=sni.example.com&sni=sni.example.com",
			wantSNI: "sni.example.com",
		},
		{
			name:    "trojan explicit sni preserved unchanged",
			input:   "trojan://pw@relay.example.com:10094?allowInsecure=1&sni=explicit.example.com&peer=fallback.example.com#Node1",
			want:    "trojan://pw@relay.example.com:10094?allowInsecure=1&sni=explicit.example.com&peer=fallback.example.com#Node1",
			wantSNI: "explicit.example.com",
		},
		{
			name:    "trojan empty sni replaced in place so url.Query().Get(sni) succeeds",
			input:   "trojan://pw@relay.example.com:10094?sni=&allowInsecure=1&peer=sni.example.com#Node1",
			want:    "trojan://pw@relay.example.com:10094?sni=sni.example.com&allowInsecure=1&peer=sni.example.com#Node1",
			wantSNI: "sni.example.com",
		},
		{
			name:    "trojan trailing ampersand avoids double separator",
			input:   "trojan://pw@relay.example.com:10094?peer=sni.example.com&#Node1",
			want:    "trojan://pw@relay.example.com:10094?peer=sni.example.com&sni=sni.example.com#Node1",
			wantSNI: "sni.example.com",
		},
		{
			name:    "vless peer only",
			input:   "vless://12345678-1234-1234-1234-123456789abc@relay.example.com:443?security=tls&type=tcp&peer=sni.example.com#VLESS1",
			want:    "vless://12345678-1234-1234-1234-123456789abc@relay.example.com:443?security=tls&type=tcp&peer=sni.example.com&sni=sni.example.com#VLESS1",
			wantSNI: "sni.example.com",
		},
		{
			name:    "hy2 peer only",
			input:   "hy2://pw@relay.example.com:443?peer=sni.example.com&insecure=1#HY2",
			want:    "hy2://pw@relay.example.com:443?peer=sni.example.com&insecure=1&sni=sni.example.com#HY2",
			wantSNI: "sni.example.com",
		},
		{
			name:    "hysteria2 peer only",
			input:   "hysteria2://pw@relay.example.com:443/?peer=sni.example.com&insecure=1#HY2Full",
			want:    "hysteria2://pw@relay.example.com:443/?peer=sni.example.com&insecure=1&sni=sni.example.com#HY2Full",
			wantSNI: "sni.example.com",
		},
		{
			name:    "tuic peer only",
			input:   "tuic://12345678-1234-1234-1234-123456789abc:pw@relay.example.com:443?peer=sni.example.com#TUIC1",
			want:    "tuic://12345678-1234-1234-1234-123456789abc:pw@relay.example.com:443?peer=sni.example.com&sni=sni.example.com#TUIC1",
			wantSNI: "sni.example.com",
		},
		{
			name:    "anytls peer only",
			input:   "anytls://pw@relay.example.com:443?peer=sni.example.com#AnyTLS1",
			want:    "anytls://pw@relay.example.com:443?peer=sni.example.com&sni=sni.example.com#AnyTLS1",
			wantSNI: "sni.example.com",
		},
		{
			name:    "https peer only",
			input:   "https://user:pw@relay.example.com:8443?peer=sni.example.com#HTTPS1",
			want:    "https://user:pw@relay.example.com:8443?peer=sni.example.com&sni=sni.example.com#HTTPS1",
			wantSNI: "sni.example.com",
		},
		{
			name:  "peer only inside fragment ignored",
			input: "trojan://pw@relay.example.com:443#Node?peer=sni.example.com",
			want:  "trojan://pw@relay.example.com:443#Node?peer=sni.example.com",
		},
		{
			name:  "whitespace only peer unchanged",
			input: "trojan://pw@relay.example.com:443?peer=%20%20#Node",
			want:  "trojan://pw@relay.example.com:443?peer=%20%20#Node",
		},
		{
			name:  "unsupported scheme unchanged",
			input: "ss://YWVzLTI1Ni1nY206cGFzcw@relay.example.com:8388?peer=sni.example.com#SS1",
			want:  "ss://YWVzLTI1Ni1nY206cGFzcw@relay.example.com:8388?peer=sni.example.com#SS1",
		},
		{
			name:  "plain http scheme unchanged",
			input: "http://user:pw@relay.example.com:8080?peer=sni.example.com#HTTP1",
			want:  "http://user:pw@relay.example.com:8080?peer=sni.example.com#HTTP1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRemoteProbeLink(tc.input)
			if got != tc.want {
				t.Fatalf("normalizeRemoteProbeLink(%q)\n got: %q\nwant: %q", tc.input, got, tc.want)
			}
			if tc.wantSNI != "" {
				parsed, err := url.Parse(got)
				if err != nil {
					t.Fatalf("url.Parse(%q) failed: %v", got, err)
				}
				if gotSNI := parsed.Query().Get("sni"); gotSNI != tc.wantSNI {
					t.Fatalf("parsed sni = %q, want %q (link=%q)", gotSNI, tc.wantSNI, got)
				}
			}
		})
	}
}

func TestBuildRemoteBatchRequestNormalizesLinkAndDialerLinkWithoutMutatingDB(t *testing.T) {
	setupRemoteSpeedTestEnv(t)

	origDialerLink := "trojan://dialer+pw%21@dialer.example.com:10443?allowInsecure=1&peer=dialer-sni.example.com#Dialer%201"
	dialerNode := models.Node{
		Name:     "前置节点-Trojan",
		Link:     origDialerLink,
		LinkHash: "hash-dialer-peer-sni",
	}
	if err := dialerNode.Add(); err != nil {
		t.Fatalf("add dialer node: %v", err)
	}

	origTargetLink := "trojan://target+pw%21@relay.example.com:10094?allowInsecure=1&peer=target-sni.example.com#Target%201"
	targetNode := models.Node{
		Name:            "目标节点-Trojan",
		Link:            origTargetLink,
		LinkHash:        "hash-target-peer-sni",
		DialerProxyName: dialerNode.Name,
	}
	if err := targetNode.Add(); err != nil {
		t.Fatalf("add target node: %v", err)
	}

	req, _ := buildRemoteBatchRequest(
		[]models.Node{targetNode},
		false,
		&SpeedTestConfig{Mode: "tcp"},
		"tcp",
		5,
		4,
		nil,
	)

	if len(req.Nodes) != 1 {
		t.Fatalf("expected 1 node input, got %d", len(req.Nodes))
	}
	wantTargetLink := "trojan://target+pw%21@relay.example.com:10094?allowInsecure=1&peer=target-sni.example.com&sni=target-sni.example.com#Target%201"
	wantDialerLink := "trojan://dialer+pw%21@dialer.example.com:10443?allowInsecure=1&peer=dialer-sni.example.com&sni=dialer-sni.example.com#Dialer%201"
	if req.Nodes[0].Link != wantTargetLink {
		t.Fatalf("request Link mismatch:\n got: %q\nwant: %q", req.Nodes[0].Link, wantTargetLink)
	}
	if req.Nodes[0].DialerLink != wantDialerLink {
		t.Fatalf("request DialerLink mismatch:\n got: %q\nwant: %q", req.Nodes[0].DialerLink, wantDialerLink)
	}

	// Ensure original in-memory struct and DB records were never mutated.
	if targetNode.Link != origTargetLink {
		t.Fatalf("in-memory targetNode.Link mutated: %q", targetNode.Link)
	}
	var dbTarget, dbDialer models.Node
	dbTarget.ID = targetNode.ID
	dbDialer.ID = dialerNode.ID
	if err := dbTarget.GetByID(); err != nil {
		t.Fatalf("get dbTarget: %v", err)
	}
	if err := dbDialer.GetByID(); err != nil {
		t.Fatalf("get dbDialer: %v", err)
	}
	if dbTarget.Link != origTargetLink {
		t.Fatalf("DB target Link mutated: %q", dbTarget.Link)
	}
	if dbDialer.Link != origDialerLink {
		t.Fatalf("DB dialer Link mutated: %q", dbDialer.Link)
	}
}

func TestResolveRemoteRetrySchedule(t *testing.T) {
	tests := []struct {
		name            string
		totalCandidates int
		speedTestMode   string
		primaryReqConc  int
		wantWorkers     int
		wantBatchSize   int
		wantPerBatch    int
	}{
		{
			name:            "tcp small batch (1 candidate)",
			totalCandidates: 1,
			speedTestMode:   "tcp",
			primaryReqConc:  36,
			wantWorkers:     1,
			wantBatchSize:   12,
			wantPerBatch:    4,
		},
		{
			name:            "tcp small batch boundary (12 candidates)",
			totalCandidates: 12,
			speedTestMode:   "tcp",
			primaryReqConc:  36,
			wantWorkers:     1,
			wantBatchSize:   12,
			wantPerBatch:    4,
		},
		{
			name:            "tcp medium batch lower bound (13 candidates)",
			totalCandidates: 13,
			speedTestMode:   "tcp",
			primaryReqConc:  36,
			wantWorkers:     2,
			wantBatchSize:   12,
			wantPerBatch:    5,
		},
		{
			name:            "tcp medium batch upper bound (36 candidates)",
			totalCandidates: 36,
			speedTestMode:   "tcp",
			primaryReqConc:  36,
			wantWorkers:     2,
			wantBatchSize:   12,
			wantPerBatch:    5,
		},
		{
			name:            "tcp large batch (37 candidates)",
			totalCandidates: 37,
			speedTestMode:   "tcp",
			primaryReqConc:  36,
			wantWorkers:     2,
			wantBatchSize:   16,
			wantPerBatch:    8,
		},
		{
			name:            "tcp large batch (72 candidates)",
			totalCandidates: 72,
			speedTestMode:   "tcp",
			primaryReqConc:  36,
			wantWorkers:     2,
			wantBatchSize:   16,
			wantPerBatch:    8,
		},
		{
			name:            "tcp small explicit primary concurrency caps large retry",
			totalCandidates: 50,
			speedTestMode:   "tcp",
			primaryReqConc:  6,
			wantWorkers:     2,
			wantBatchSize:   16,
			wantPerBatch:    3,
		},
		{
			name:            "tcp tiny explicit primary concurrency floors capped total at 4",
			totalCandidates: 20,
			speedTestMode:   "tcp",
			primaryReqConc:  2,
			wantWorkers:     2,
			wantBatchSize:   12,
			wantPerBatch:    2,
		},
		{
			name:            "mihomo bandwidth mode stays single worker concurrency 1",
			totalCandidates: 60,
			speedTestMode:   "mihomo",
			primaryReqConc:  8,
			wantWorkers:     1,
			wantBatchSize:   12,
			wantPerBatch:    1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotWorkers, gotBatchSize, gotPerBatch := resolveRemoteRetrySchedule(tc.totalCandidates, tc.speedTestMode, tc.primaryReqConc)
			if gotWorkers != tc.wantWorkers || gotBatchSize != tc.wantBatchSize || gotPerBatch != tc.wantPerBatch {
				t.Fatalf("resolveRemoteRetrySchedule(%d, %q, %d) = (%d, %d, %d), want (%d, %d, %d)",
					tc.totalCandidates, tc.speedTestMode, tc.primaryReqConc,
					gotWorkers, gotBatchSize, gotPerBatch,
					tc.wantWorkers, tc.wantBatchSize, tc.wantPerBatch)
			}
		})
	}
}

func TestRemoteProbeLargeRetryAllNodesRetriedAndLiveProgress(t *testing.T) {
	t.Run("large shared-host batch retries 100% of failed nodes with 2x8 schedule and live progress", func(t *testing.T) {
		fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

		const (
			healthyCount = 4
			rescueCount  = 15
			deadCount    = 35
			totalNodes   = healthyCount + rescueCount + deadCount
			failedCount  = rescueCount + deadCount // 50 (>36 large tier)
		)

		var (
			allNodes   []models.Node
			healthyIDs = map[int]bool{}
			rescueIDs  = map[int]bool{}
			deadIDs    = map[int]bool{}
		)
		const sharedHost = "shared-relay.example.com"
		for i := 0; i < totalNodes; i++ {
			n := models.Node{
				Name:        fmt.Sprintf("shared-node-%02d", i+1),
				LinkHost:    sharedHost,
				Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@%s:%d", sharedHost, 20000+i),
				LinkHash:    fmt.Sprintf("hash-large-retry-%02d", i+1),
				DelayStatus: constants.StatusUntested,
			}
			if err := n.Add(); err != nil {
				t.Fatalf("add node %d: %v", i, err)
			}
			allNodes = append(allNodes, n)
			switch {
			case i < healthyCount:
				healthyIDs[n.ID] = true
			case i < healthyCount+rescueCount:
				rescueIDs[n.ID] = true
			default:
				deadIDs[n.ID] = true
			}
		}

		buf := make([]byte, 12)
		_, _ = rand.Read(buf)
		token := hex.EncodeToString(buf)

		var (
			mu                 sync.Mutex
			attemptsByNode     = map[int]int{}
			retryConcSeen      []int
			retryTimeoutSeen   []int
			retryBatchSizes    []int
			retryHTTPBatches   int
			retryActiveBatches int
			retryMaxBatches    int
		)

		runner, err := probe.NewRunner(probe.ServerConfig{
			Token:          token,
			Region:         "CN-Large-Retry",
			MaxConcurrency: 64,
			ProbeFunc: func(_ context.Context, req probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
				mu.Lock()
				attemptsByNode[item.NodeID]++
				attempt := attemptsByNode[item.NodeID]
				if attempt == 2 {
					retryConcSeen = append(retryConcSeen, req.Concurrency)
					retryTimeoutSeen = append(retryTimeoutSeen, req.TimeoutSeconds)
					retryBatchSizes = append(retryBatchSizes, len(req.Nodes))
				}
				mu.Unlock()

				if attempt == 2 {
					time.Sleep(5 * time.Millisecond)
				}

				switch {
				case healthyIDs[item.NodeID]:
					return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusSuccess, DelayMs: 35}
				case rescueIDs[item.NodeID] && attempt >= 2:
					return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusSuccess, DelayMs: 62}
				default:
					return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusTimeout, DelayMs: -1}
				}
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}

		baseHandler := runner.Handler()
		wrappedHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/probe/batch" {
				body, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				if strings.Contains(string(body), `"concurrency":8`) {
					mu.Lock()
					retryHTTPBatches++
					retryActiveBatches++
					if retryActiveBatches > retryMaxBatches {
						retryMaxBatches = retryActiveBatches
					}
					mu.Unlock()
					defer func() {
						mu.Lock()
						retryActiveBatches--
						mu.Unlock()
					}()
				}
				r.Body = io.NopCloser(strings.NewReader(string(body)))
			}
			baseHandler.ServeHTTP(w, r)
		})

		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		srv := httptest.NewUnstartedServer(wrappedHandler)
		srv.Listener = ln
		srv.Start()
		t.Cleanup(srv.Close)

		RunSpeedTestWithConfig(allNodes, models.TaskTriggerManual, "大批量共享入口复测", &SpeedTestConfig{
			ExecutorType: models.NodeCheckExecutorRemote,
			ProbeURL:     srv.URL,
			ProbeToken:   token,
			Mode:         "tcp",
			Timeout:      5 * time.Second,
		})

		mu.Lock()
		for _, n := range allNodes {
			wantAttempts := 2
			if healthyIDs[n.ID] {
				wantAttempts = 1
			}
			if attemptsByNode[n.ID] != wantAttempts {
				mu.Unlock()
				t.Fatalf("node %d (%s) attempts = %d, want %d (must never skip any failed node)", n.ID, n.Name, attemptsByNode[n.ID], wantAttempts)
			}
		}
		if len(retryConcSeen) != failedCount {
			mu.Unlock()
			t.Fatalf("retry probe count = %d, want %d", len(retryConcSeen), failedCount)
		}
		for _, c := range retryConcSeen {
			if c != 8 {
				mu.Unlock()
				t.Fatalf("large retry concurrency = %d, want 8", c)
			}
		}
		for _, ts := range retryTimeoutSeen {
			if ts != 5 {
				mu.Unlock()
				t.Fatalf("large retry timeout = %d, want 5", ts)
			}
		}
		for _, sz := range retryBatchSizes {
			if sz > 16 {
				mu.Unlock()
				t.Fatalf("large retry batch size = %d, want <= 16", sz)
			}
		}
		// 50 个异常节点按 batchSize=16 分为 16+16+16+2 = 4 批，2 路流水线并发
		if retryHTTPBatches != 4 || retryMaxBatches > 2 {
			mu.Unlock()
			t.Fatalf("large retry batches=%d maxConcurrentBatches=%d, want batches=4 maxConcurrent<=2", retryHTTPBatches, retryMaxBatches)
		}
		mu.Unlock()

		fakeTM.mu.Lock()
		completed := fakeTM.completed
		totalUpdatesAtComplete := append([]int(nil), fakeTM.totalUpdatesAtComplete...)
		totalDetails := append([]fakeTotalUpdate(nil), fakeTM.totalUpdateDetails...)
		overflows := append([]string(nil), fakeTM.totalOverflowErrors...)
		events := append([]fakeProgressEvent(nil), fakeTM.progressEvents...)
		fakeTM.mu.Unlock()

		if completed != 1 {
			t.Fatalf("expected CompleteTask=1, got %d", completed)
		}
		if len(overflows) > 0 {
			t.Fatalf("UpdateTotal progress overflow detected: %v", overflows)
		}
		if !slices.Equal(totalUpdatesAtComplete, []int{totalNodes + failedCount, totalNodes}) {
			t.Fatalf("totalUpdatesAtComplete = %v, want [%d %d]", totalUpdatesAtComplete, totalNodes+failedCount, totalNodes)
		}
		if len(totalDetails) != 2 || totalDetails[0].currentProgress > totalDetails[0].total || totalDetails[1].currentProgress != totalNodes || totalDetails[1].total != totalNodes {
			t.Fatalf("unexpected totalUpdateDetails: %+v", totalDetails)
		}

		primaryCount := 0
		retryEvents := make([]fakeProgressEvent, 0, failedCount+2)
		for _, ev := range events {
			phase, _ := ev.result["phase"].(string)
			mode, _ := ev.result["mode"].(string)
			if phase == "remote_probe" {
				primaryCount++
				if mode != "tcp" {
					t.Fatalf("primary progress mode = %q, want tcp", mode)
				}
			} else if phase == "remote_probe_retry" {
				if mode != "tcp" {
					t.Fatalf("retry progress mode = %q, want tcp", mode)
				}
				retryEvents = append(retryEvents, ev)
			}
		}
		if primaryCount != totalNodes {
			t.Fatalf("primary progress events = %d, want %d", primaryCount, totalNodes)
		}
		if len(retryEvents) != failedCount+2 {
			t.Fatalf("retry progress events = %d, want %d (0/M through M/M + final reset)", len(retryEvents), failedCount+2)
		}
		for i := 0; i <= failedCount; i++ {
			ev := retryEvents[i]
			if ev.progress != totalNodes+i {
				t.Fatalf("retry event %d progress = %d, want %d", i, ev.progress, totalNodes+i)
			}
			if rc, _ := ev.result["retryCurrent"].(int); rc != i {
				t.Fatalf("retry event %d retryCurrent = %#v, want %d", i, ev.result["retryCurrent"], i)
			}
			if rt, _ := ev.result["retryTotal"].(int); rt != failedCount {
				t.Fatalf("retry event %d retryTotal = %#v, want %d", i, ev.result["retryTotal"], failedCount)
			}
		}
		finalReset := retryEvents[failedCount+1]
		if finalReset.progress != totalNodes || finalReset.currentItem != fmt.Sprintf("二次复核完成 (%d/%d)", failedCount, failedCount) {
			t.Fatalf("unexpected final retry reset event: %+v", finalReset)
		}

		for _, orig := range allNodes {
			var got models.Node
			got.ID = orig.ID
			if err := got.GetByID(); err != nil {
				t.Fatalf("GetByID(%d): %v", orig.ID, err)
			}
			if deadIDs[orig.ID] {
				if got.DelayStatus != constants.StatusTimeout {
					t.Fatalf("dead node %d status = %s, want timeout", orig.ID, got.DelayStatus)
				}
			} else if got.DelayStatus != constants.StatusSuccess {
				t.Fatalf("healthy/rescued node %d status = %s, want success", orig.ID, got.DelayStatus)
			}
		}

		deadline := time.Now().Add(2 * time.Second)
		for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if atomic.LoadInt32(tagCount) != 1 {
			t.Fatalf("expected auto-tag triggered once, got %d", atomic.LoadInt32(tagCount))
		}
	})

	t.Run("zero-rescued retry still emits 0/M..M/M live progress and restores total before complete", func(t *testing.T) {
		fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

		const totalNodes = 10
		nodes := make([]models.Node, 0, totalNodes)
		for i := 0; i < totalNodes; i++ {
			n := models.Node{
				Name:        fmt.Sprintf("all-dead-%02d", i+1),
				LinkHost:    "dead-relay.example.com",
				Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@dead-relay.example.com:%d", 21000+i),
				LinkHash:    fmt.Sprintf("hash-zero-rescue-%02d", i+1),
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

		var retryConc []int
		var concMu sync.Mutex
		runner, err := probe.NewRunner(probe.ServerConfig{
			Token:  token,
			Region: "CN-AllDead",
			ProbeFunc: func(_ context.Context, req probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
				if req.Concurrency <= 4 {
					concMu.Lock()
					retryConc = append(retryConc, req.Concurrency)
					concMu.Unlock()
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

		RunSpeedTestWithConfig(nodes, models.TaskTriggerManual, "全超时复测进度透明", &SpeedTestConfig{
			ExecutorType: models.NodeCheckExecutorRemote,
			ProbeURL:     srv.URL,
			ProbeToken:   token,
			Mode:         "tcp",
			Timeout:      5 * time.Second,
		})

		concMu.Lock()
		if len(retryConc) != totalNodes {
			concMu.Unlock()
			t.Fatalf("expected all %d dead nodes retried, got %d", totalNodes, len(retryConc))
		}
		for _, c := range retryConc {
			if c != 4 {
				concMu.Unlock()
				t.Fatalf("small retry concurrency = %d, want 4", c)
			}
		}
		concMu.Unlock()

		fakeTM.mu.Lock()
		completed := fakeTM.completed
		totalUpdatesAtComplete := append([]int(nil), fakeTM.totalUpdatesAtComplete...)
		totalDetails := append([]fakeTotalUpdate(nil), fakeTM.totalUpdateDetails...)
		overflows := append([]string(nil), fakeTM.totalOverflowErrors...)
		events := append([]fakeProgressEvent(nil), fakeTM.progressEvents...)
		fakeTM.mu.Unlock()

		if completed != 1 {
			t.Fatalf("expected CompleteTask=1, got %d", completed)
		}
		if len(overflows) > 0 {
			t.Fatalf("UpdateTotal progress overflow detected: %v", overflows)
		}
		if !slices.Equal(totalUpdatesAtComplete, []int{20, 10}) {
			t.Fatalf("totalUpdatesAtComplete = %v, want [20 10]", totalUpdatesAtComplete)
		}
		if len(totalDetails) != 2 || totalDetails[0].currentProgress > totalDetails[0].total || totalDetails[1].currentProgress != totalNodes || totalDetails[1].total != totalNodes {
			t.Fatalf("unexpected totalUpdateDetails: %+v", totalDetails)
		}

		retryEvents := make([]fakeProgressEvent, 0, totalNodes+2)
		for _, ev := range events {
			if phase, _ := ev.result["phase"].(string); phase == "remote_probe_retry" {
				retryEvents = append(retryEvents, ev)
			}
		}
		if len(retryEvents) != totalNodes+2 {
			t.Fatalf("expected %d live retry events (0/M..M/M + final reset) even when 0 nodes rescued, got %d", totalNodes+2, len(retryEvents))
		}
		for i := 0; i <= totalNodes; i++ {
			ev := retryEvents[i]
			wantStatus := "failed"
			if i == 0 {
				wantStatus = "progress"
			}
			if gotStatus, _ := ev.result["status"].(string); gotStatus != wantStatus {
				t.Fatalf("retry event %d status = %q, want %q", i, gotStatus, wantStatus)
			}
			if ev.progress != totalNodes+i {
				t.Fatalf("retry event %d progress = %d, want %d", i, ev.progress, totalNodes+i)
			}
			wantPrefix := fmt.Sprintf("二次复核 (%d/%d) · ", i, totalNodes)
			if !strings.HasPrefix(ev.currentItem, wantPrefix) {
				t.Fatalf("retry event %d currentItem = %q, want prefix %q", i, ev.currentItem, wantPrefix)
			}
		}
		finalReset := retryEvents[totalNodes+1]
		if finalReset.progress != totalNodes || finalReset.currentItem != fmt.Sprintf("二次复核完成 (%d/%d)", totalNodes, totalNodes) {
			t.Fatalf("unexpected final retry reset event: %+v", finalReset)
		}

		deadline := time.Now().Add(2 * time.Second)
		for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if atomic.LoadInt32(tagCount) != 1 {
			t.Fatalf("expected auto-tag triggered once, got %d", atomic.LoadInt32(tagCount))
		}
	})

	t.Run("mihomo mode propagates mode metadata and keeps single-worker retry", func(t *testing.T) {
		fakeTM, tagCount := setupRemoteSpeedTestEnv(t)

		nodes := make([]models.Node, 0, 2)
		for i := 0; i < 2; i++ {
			n := models.Node{
				Name:        fmt.Sprintf("bw-node-%d", i+1),
				Link:        fmt.Sprintf("ss://YWVzLTI1Ni1nY206cGFzcw@bw.example.com:%d", 22000+i),
				LinkHash:    fmt.Sprintf("hash-bw-retry-%d", i+1),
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

		var (
			mu        sync.Mutex
			attempts  = map[int]int{}
			retryConc []int
		)
		runner, err := probe.NewRunner(probe.ServerConfig{
			Token:  token,
			Region: "CN-Mihomo",
			ProbeFunc: func(_ context.Context, req probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
				mu.Lock()
				attempts[item.NodeID]++
				att := attempts[item.NodeID]
				if att == 2 {
					retryConc = append(retryConc, req.Concurrency)
				}
				mu.Unlock()
				if att == 1 {
					return probe.ProbeNodeResult{
						NodeID:      item.NodeID,
						DelayStatus: constants.StatusTimeout,
						DelayMs:     -1,
						SpeedStatus: constants.StatusError,
					}
				}
				return probe.ProbeNodeResult{
					NodeID:      item.NodeID,
					DelayStatus: constants.StatusSuccess,
					DelayMs:     45,
					SpeedStatus: constants.StatusSuccess,
					SpeedMBps:   12.5,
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

		RunSpeedTestWithConfig(nodes, models.TaskTriggerManual, "带宽模式复测", &SpeedTestConfig{
			ExecutorType:     models.NodeCheckExecutorRemote,
			ProbeURL:         srv.URL,
			ProbeToken:       token,
			Mode:             "mihomo",
			SpeedConcurrency: 4,
			Timeout:          5 * time.Second,
		})

		mu.Lock()
		if len(retryConc) != 2 || retryConc[0] != 1 || retryConc[1] != 1 {
			mu.Unlock()
			t.Fatalf("mihomo retry concurrency = %v, want [1 1]", retryConc)
		}
		mu.Unlock()

		fakeTM.mu.Lock()
		events := append([]fakeProgressEvent(nil), fakeTM.progressEvents...)
		fakeTM.mu.Unlock()

		seenPrimaryMihomo := 0
		seenRetryMihomo := 0
		for _, ev := range events {
			phase, _ := ev.result["phase"].(string)
			mode, _ := ev.result["mode"].(string)
			if phase == "remote_probe" && mode == "mihomo" {
				seenPrimaryMihomo++
			}
			if phase == "remote_probe_retry" && mode == "mihomo" {
				seenRetryMihomo++
			}
		}
		if seenPrimaryMihomo != 2 || seenRetryMihomo != 4 {
			t.Fatalf("mihomo mode events: primary=%d (want 2), retry=%d (want 4)", seenPrimaryMihomo, seenRetryMihomo)
		}

		deadline := time.Now().Add(2 * time.Second)
		for atomic.LoadInt32(tagCount) == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if atomic.LoadInt32(tagCount) != 1 {
			t.Fatalf("expected auto-tag triggered once, got %d", atomic.LoadInt32(tagCount))
		}
	})
}
