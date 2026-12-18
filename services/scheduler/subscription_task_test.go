package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sublink/constants"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/node"
	"sublink/services/probe"
	"sublink/services/purity"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupSubscriptionTaskNodeTestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "subscription_task_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&models.Node{}); err != nil {
		t.Fatalf("auto migrate nodes: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
	})
}

func TestResolveUpdateAfterDetectNodeIDsSkipsWhenChangedOnlyHasNoChanges(t *testing.T) {
	nodeIDs, shouldRun, err := resolveUpdateAfterDetectNodeIDs(1, nil, true)
	if err != nil {
		t.Fatalf("resolve node IDs: %v", err)
	}
	if shouldRun {
		t.Fatalf("expected changed-only update with no changed nodes to skip, got node IDs %v", nodeIDs)
	}
	if len(nodeIDs) != 0 {
		t.Fatalf("expected no node IDs for skipped changed-only update, got %v", nodeIDs)
	}
}

func TestResolveUpdateAfterDetectNodeIDsUsesChangedNodesWhenChangedOnlyHasChanges(t *testing.T) {
	changedNodeIDs := []int{11, 12}
	nodeIDs, shouldRun, err := resolveUpdateAfterDetectNodeIDs(1, changedNodeIDs, true)
	if err != nil {
		t.Fatalf("resolve node IDs: %v", err)
	}
	if !shouldRun {
		t.Fatal("expected changed-only update with changed nodes to run")
	}
	if len(nodeIDs) != len(changedNodeIDs) {
		t.Fatalf("expected %d node IDs, got %d", len(changedNodeIDs), len(nodeIDs))
	}
	for i, want := range changedNodeIDs {
		if nodeIDs[i] != want {
			t.Fatalf("node ID %d = %d, want %d", i, nodeIDs[i], want)
		}
	}
}

func TestResolveUpdateAfterDetectNodeIDsUsesAirportNodesWhenChangedOnlyDisabled(t *testing.T) {
	setupSubscriptionTaskNodeTestDB(t)

	nodes := []models.Node{
		{Name: "节点A", Link: "ss://node-a", LinkHash: "hash-node-a", SourceID: 3},
		{Name: "节点B", Link: "ss://node-b", LinkHash: "hash-node-b", SourceID: 3},
		{Name: "其它机场节点", Link: "ss://other", LinkHash: "hash-other", SourceID: 4},
	}
	for i := range nodes {
		if err := database.DB.Create(&nodes[i]).Error; err != nil {
			t.Fatalf("create node %q: %v", nodes[i].Name, err)
		}
	}

	nodeIDs, shouldRun, err := resolveUpdateAfterDetectNodeIDs(3, nil, false)
	if err != nil {
		t.Fatalf("resolve node IDs: %v", err)
	}
	if !shouldRun {
		t.Fatal("expected full-airport post-update check to run when airport has nodes")
	}

	wantIDs := []int{nodes[0].ID, nodes[1].ID}
	if len(nodeIDs) != len(wantIDs) {
		t.Fatalf("expected %d airport node IDs, got %d: %v", len(wantIDs), len(nodeIDs), nodeIDs)
	}
	for i, want := range wantIDs {
		if nodeIDs[i] != want {
			t.Fatalf("node ID %d = %d, want %d", i, nodeIDs[i], want)
		}
	}
}

func setupSmartCircuitSubscriptionTestEnv(t *testing.T) (*fakeTaskManager, *int32) {
	t.Helper()
	fakeTM, tagCount := setupRemoteSpeedTestEnv(t)
	if err := database.DB.AutoMigrate(
		&models.Airport{},
		&models.NodeCheckProfile{},
		&models.Subcription{},
		&models.SubcriptionNode{},
		&models.SubcriptionGroup{},
		&models.SubcriptionAirport{},
		&models.SubcriptionScript{},
		&models.Script{},
		&models.GroupAirportSort{},
		&models.CountryRule{},
	); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if err := models.InitAirportCache(); err != nil {
		t.Fatalf("InitAirportCache: %v", err)
	}
	if err := models.InitNodeCheckProfileCache(); err != nil {
		t.Fatalf("InitNodeCheckProfileCache: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("InitSubcriptionCache: %v", err)
	}
	if err := models.InitGroupAirportSortCache(); err != nil {
		t.Fatalf("InitGroupAirportSortCache: %v", err)
	}

	origLoader := loadClashConfigFromURLWithReporter
	t.Cleanup(func() {
		loadClashConfigFromURLWithReporter = origLoader
		if database.DB != nil {
			_ = database.DB.Where("1 = 1").Delete(&models.Airport{}).Error
			_ = database.DB.Where("1 = 1").Delete(&models.NodeCheckProfile{}).Error
			_ = database.DB.Where("1 = 1").Delete(&models.Subcription{}).Error
			_ = database.DB.Where("1 = 1").Delete(&models.Node{}).Error
			_ = models.InitAirportCache()
			_ = models.InitNodeCheckProfileCache()
			_ = models.InitSubcriptionCache()
			_ = models.InitNodeCache()
		}
	})
	return fakeTM, tagCount
}

func newTestRemoteProbeServer(t *testing.T, probeFn func(context.Context, probe.BatchProbeRequest, probe.ProbeNodeInput) probe.ProbeNodeResult) (string, string) {
	t.Helper()
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("rand: %v", err)
	}
	token := hex.EncodeToString(buf)
	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:     token,
		Region:    "MockProbe",
		ProbeFunc: probeFn,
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
	return srv.URL, token
}

func waitForTagCount(tagCount *int32, want int32) {
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(tagCount) < want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

type cancelableTaskManager struct {
	fakeTaskManager
	ctx context.Context
}

func (c *cancelableTaskManager) CreateTask(taskType models.TaskType, name string, trigger models.TaskTrigger, total int) (*models.Task, context.Context, error) {
	return &models.Task{ID: "cancel-task-1", Type: taskType, Name: name, Trigger: trigger, Total: total}, c.ctx, nil
}

func TestExecuteSubscriptionTaskRetriesOnceAndSucceeds(t *testing.T) {
	_, tagCount := setupSmartCircuitSubscriptionTestEnv(t)

	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "temporary 502")
			return
		}
		_, _ = io.WriteString(w, `proxies:
  - name: Retry-OK-01
    type: ss
    server: 203.0.113.10
    port: 8388
    cipher: aes-128-gcm
    password: secret
`)
	}))
	t.Cleanup(upstream.Close)

	ap := &models.Airport{Name: "RetrySuccessAP", URL: upstream.URL, CronExpr: "0 */6 * * *", Enabled: true, Group: "G1"}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerScheduled)

	if calls.Load() != 2 {
		t.Fatalf("expected 2 pull attempts, got %d", calls.Load())
	}
	got, err := models.GetAirportByID(ap.ID)
	if err != nil {
		t.Fatalf("GetAirportByID: %v", err)
	}
	if got.LastPullStatus != "success" || got.CircuitBroken || got.LastPullError != "" {
		t.Fatalf("expected success and unbroken after retry, got %+v", got)
	}
	waitForTagCount(tagCount, 1)
}

func TestExecuteSubscriptionTaskDoesNotRetryWhenContextCancelled(t *testing.T) {
	setupSmartCircuitSubscriptionTestEnv(t)

	ap := &models.Airport{Name: "CancelAP", URL: "https://example.com/cancel", CronExpr: "0 */6 * * *", Enabled: true}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	t.Run("cancelled during initial pull", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		ctm := &cancelableTaskManager{ctx: ctx}
		oldTM := taskManagerGetter
		taskManagerGetter = func() TaskManagerInterface { return ctm }
		t.Cleanup(func() { taskManagerGetter = oldTM })

		var calls atomic.Int32
		loadClashConfigFromURLWithReporter = func(context.Context, int, string, string, bool, string, string, models.AirportRequestHeaders, node.TaskReporter, bool, bool) ([]int, *node.UsageInfo, error) {
			calls.Add(1)
			cancel()
			return nil, nil, errors.New("canceled")
		}

		ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerManual)
		if calls.Load() != 1 {
			t.Fatalf("expected 1 pull call when cancelled, got %d", calls.Load())
		}
		if got, _ := models.GetAirportByID(ap.ID); got.CircuitBroken {
			t.Fatalf("cancelled task must not trip circuit breaker: %+v", got)
		}
	})

	t.Run("cancelled during retry wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		ctm := &cancelableTaskManager{ctx: ctx}
		oldTM := taskManagerGetter
		taskManagerGetter = func() TaskManagerInterface { return ctm }
		t.Cleanup(func() { taskManagerGetter = oldTM })

		oldDelay := pullRetryDelay
		pullRetryDelay = 5 * time.Second
		t.Cleanup(func() { pullRetryDelay = oldDelay })

		var calls atomic.Int32
		loadClashConfigFromURLWithReporter = func(context.Context, int, string, string, bool, string, string, models.AirportRequestHeaders, node.TaskReporter, bool, bool) ([]int, *node.UsageInfo, error) {
			calls.Add(1)
			go func() {
				time.Sleep(20 * time.Millisecond)
				cancel()
			}()
			return nil, nil, errors.New("temporary error")
		}

		start := time.Now()
		ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerManual)
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("expected abort during retry wait, elapsed=%v", elapsed)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 pull call, got %d", calls.Load())
		}
	})
}

func TestExecuteSubscriptionTaskPullFailScenario1AliveNodesPreserved(t *testing.T) {
	_, tagCount := setupSmartCircuitSubscriptionTestEnv(t)

	var l2Hits atomic.Int32
	l2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l2Hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(l2Srv.Close)
	t.Cleanup(purity.SetDefaultClientForTest(purity.NewClient(purity.ClientConfig{
		IPQueryBaseURL:    l2Srv.URL,
		ProxyCheckBaseURL: l2Srv.URL,
	})))

	var reqMu sync.Mutex
	var capturedReqs []probe.BatchProbeRequest
	var aliveNodeID int
	probeURL, token := newTestRemoteProbeServer(t, func(_ context.Context, req probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
		reqMu.Lock()
		capturedReqs = append(capturedReqs, req)
		reqMu.Unlock()
		if item.NodeID == aliveNodeID {
			return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusSuccess, DelayMs: 42}
		}
		return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusTimeout, DelayMs: -1}
	})

	profile := &models.NodeCheckProfile{
		Name:                "FullProfile",
		Enabled:             true,
		ExecutorType:        models.NodeCheckExecutorRemote,
		ProbeURL:            probeURL,
		ProbeToken:          token,
		Mode:                "mihomo",
		Timeout:             5,
		DetectQuality:       true,
		DetectUnlock:        true,
		DetectCountry:       true,
		PreserveSpeedResult: false,
	}
	if err := profile.Add(); err != nil {
		t.Fatalf("add profile: %v", err)
	}

	ap := &models.Airport{
		Name:                       "Scenario1AP",
		URL:                        "https://example.com/s1",
		CronExpr:                   "0 */6 * * *",
		Enabled:                    true,
		Group:                      "S1",
		UpdateAfterDetectProfileID: profile.ID,
	}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	nAlive := &models.Node{
		Name:           "s1-alive",
		LinkName:       "s1-alive",
		Link:           "ss://YWVzLTEyOC1nY206cGFzcw==@198.51.100.1:8388#s1-alive",
		Protocol:       "ss",
		Source:         ap.Name,
		SourceID:       ap.ID,
		Group:          "S1",
		DelayStatus:    constants.StatusSuccess,
		DelayTime:      30,
		Speed:          88.5,
		SpeedStatus:    constants.StatusSuccess,
		LandingIP:      "198.51.100.1",
		QualityStatus:  models.QualityStatusSuccess,
		FraudScore:     4,
		PurityScore:    4,
		PurityTier:     models.PurityTierS,
		QualityCheckAt: "2026-12-01 00:00:00",
	}
	nDead := &models.Node{
		Name:        "s1-dead",
		LinkName:    "s1-dead",
		Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@198.51.100.2:8388#s1-dead",
		Protocol:    "ss",
		Source:      ap.Name,
		SourceID:    ap.ID,
		Group:       "S1",
		DelayStatus: constants.StatusSuccess,
		DelayTime:   50,
	}
	if err := nAlive.Add(); err != nil {
		t.Fatalf("add nAlive: %v", err)
	}
	if err := nDead.Add(); err != nil {
		t.Fatalf("add nDead: %v", err)
	}
	aliveNodeID = nAlive.ID

	sub := &models.Subcription{Name: "sub-s1", Config: `{}`}
	if err := sub.Add(); err != nil {
		t.Fatalf("add sub: %v", err)
	}
	if err := sub.AddAirports([]int{ap.ID}); err != nil {
		t.Fatalf("AddAirports: %v", err)
	}

	var pullCalls atomic.Int32
	loadClashConfigFromURLWithReporter = func(context.Context, int, string, string, bool, string, string, models.AirportRequestHeaders, node.TaskReporter, bool, bool) ([]int, *node.UsageInfo, error) {
		pullCalls.Add(1)
		return nil, nil, errors.New("订阅请求返回 HTTP 504")
	}

	ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerScheduled)

	if pullCalls.Load() != 2 {
		t.Fatalf("expected 2 pull calls (1 + 1 retry), got %d", pullCalls.Load())
	}
	got, err := models.GetAirportByID(ap.ID)
	if err != nil {
		t.Fatalf("GetAirportByID: %v", err)
	}
	if got.LastPullStatus != "error" || got.CircuitBroken || !models.IsAirportDistributable(ap.ID) {
		t.Fatalf("Scenario 1: expected last_pull_status=error and circuit_broken=false, got %+v", got)
	}
	if err := sub.GetSub("clash"); err != nil {
		t.Fatalf("GetSub: %v", err)
	}
	if len(sub.Nodes) == 0 {
		t.Fatalf("Scenario 1: expected airport nodes to remain distributable in GetSub")
	}

	reqMu.Lock()
	reqs := append([]probe.BatchProbeRequest(nil), capturedReqs...)
	reqMu.Unlock()
	if len(reqs) == 0 {
		t.Fatal("expected probe requests to be dispatched")
	}
	for _, r := range reqs {
		if r.Mode != "tcp" || r.DetectQuality || r.DetectUnlock || r.DetectCountry {
			t.Fatalf("expected fast connectivity-only request, got mode=%s quality=%v unlock=%v country=%v", r.Mode, r.DetectQuality, r.DetectUnlock, r.DetectCountry)
		}
	}
	if l2Hits.Load() != 0 {
		t.Fatalf("expected 0 L2 purity requests during connectivity-only verdict, got %d", l2Hits.Load())
	}

	updatedAlive, ok := models.GetNodeByID(nAlive.ID)
	if !ok {
		t.Fatal("missing nAlive")
	}
	if updatedAlive.Speed != 88.5 || updatedAlive.SpeedStatus != constants.StatusSuccess || updatedAlive.PurityTier != models.PurityTierS || updatedAlive.QualityCheckAt != "2026-12-01 00:00:00" {
		t.Fatalf("expected historical speed and quality preserved, got %+v", updatedAlive)
	}
	waitForTagCount(tagCount, 1)
}

func TestExecuteSubscriptionTaskPullFailScenario2AllNodesTimeoutTripsCircuit(t *testing.T) {
	_, tagCount := setupSmartCircuitSubscriptionTestEnv(t)

	probeURL, token := newTestRemoteProbeServer(t, func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
		return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusTimeout, DelayMs: -1}
	})

	// Test fallback to first enabled profile when airport.UpdateAfterDetectProfileID == 0
	profile := &models.NodeCheckProfile{
		Name:         "EnabledProbeProfile",
		Enabled:      true,
		ExecutorType: models.NodeCheckExecutorRemote,
		ProbeURL:     probeURL,
		ProbeToken:   token,
		Mode:         "tcp",
		Timeout:      3,
	}
	if err := profile.Add(); err != nil {
		t.Fatalf("add profile: %v", err)
	}

	ap := &models.Airport{Name: "Scenario2AP", URL: "https://example.com/s2", CronExpr: "0 */6 * * *", Enabled: true, Group: "S2"}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}
	for _, n := range []*models.Node{
		{Name: "s2-n1", LinkName: "s2-n1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@198.51.100.11:8388#s2-n1", Protocol: "ss", Source: ap.Name, SourceID: ap.ID, Group: "S2", DelayStatus: constants.StatusSuccess, DelayTime: 40},
		{Name: "s2-n2", LinkName: "s2-n2", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@198.51.100.12:8388#s2-n2", Protocol: "ss", Source: ap.Name, SourceID: ap.ID, Group: "S2", DelayStatus: constants.StatusSuccess, DelayTime: 45},
	} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	sub := &models.Subcription{Name: "sub-s2", Config: `{}`}
	if err := sub.Add(); err != nil {
		t.Fatalf("add sub: %v", err)
	}
	if err := sub.AddAirports([]int{ap.ID}); err != nil {
		t.Fatalf("AddAirports: %v", err)
	}

	loadClashConfigFromURLWithReporter = func(context.Context, int, string, string, bool, string, string, models.AirportRequestHeaders, node.TaskReporter, bool, bool) ([]int, *node.UsageInfo, error) {
		return nil, nil, errors.New("订阅请求返回 HTTP 502")
	}

	ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerScheduled)

	got, err := models.GetAirportByID(ap.ID)
	if err != nil {
		t.Fatalf("GetAirportByID: %v", err)
	}
	wantReason := "上游订阅拉取失败且全节点不可用 (0/2 连通): 订阅请求返回 HTTP 502"
	if !got.CircuitBroken || got.LastPullStatus != "error" || got.CircuitReason != wantReason || models.IsAirportDistributable(ap.ID) {
		t.Fatalf("Scenario 2: expected circuit_broken=true with reason %q, got %+v", wantReason, got)
	}
	if err := sub.GetSub("clash"); err != nil {
		t.Fatalf("GetSub: %v", err)
	}
	if len(sub.Nodes) != 0 {
		t.Fatalf("Scenario 2: expected 0 nodes distributed from GetSub after circuit break, got %+v", sub.Nodes)
	}
	waitForTagCount(tagCount, 1)
}

func TestExecuteSubscriptionTaskPullFailZeroNodesTripsImmediately(t *testing.T) {
	setupSmartCircuitSubscriptionTestEnv(t)

	var probeHits atomic.Int32
	probeURL, token := newTestRemoteProbeServer(t, func(_ context.Context, _ probe.BatchProbeRequest, item probe.ProbeNodeInput) probe.ProbeNodeResult {
		probeHits.Add(1)
		return probe.ProbeNodeResult{NodeID: item.NodeID, DelayStatus: constants.StatusSuccess, DelayMs: 20}
	})
	profile := &models.NodeCheckProfile{
		Name:         "ZeroNodeProfile",
		Enabled:      true,
		ExecutorType: models.NodeCheckExecutorRemote,
		ProbeURL:     probeURL,
		ProbeToken:   token,
	}
	if err := profile.Add(); err != nil {
		t.Fatalf("add profile: %v", err)
	}

	ap := &models.Airport{Name: "ZeroAP", URL: "https://example.com/zero", Enabled: true}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	var pullCalls atomic.Int32
	loadClashConfigFromURLWithReporter = func(context.Context, int, string, string, bool, string, string, models.AirportRequestHeaders, node.TaskReporter, bool, bool) ([]int, *node.UsageInfo, error) {
		pullCalls.Add(1)
		return nil, nil, errors.New("订阅请求返回 HTTP 504")
	}

	ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerScheduled)

	if pullCalls.Load() != 2 || probeHits.Load() != 0 {
		t.Fatalf("pullCalls=%d probeHits=%d, want 2 and 0", pullCalls.Load(), probeHits.Load())
	}
	if got, _ := models.GetAirportByID(ap.ID); !got.CircuitBroken || got.LastPullStatus != "error" {
		t.Fatalf("expected immediate trip for 0-node airport, got %+v", got)
	}
}

func TestExecuteSubscriptionTaskPullFailProbeOfflineFallback(t *testing.T) {
	cases := []struct {
		name        string
		delayStatus string
		delayTime   int
		pullErr     string
		wantBroken  bool
	}{
		{name: "504 with alive node keeps unbroken", delayStatus: constants.StatusSuccess, delayTime: 35, pullErr: "订阅请求返回 HTTP 504", wantBroken: false},
		{name: "403 with alive node trips circuit", delayStatus: constants.StatusSuccess, delayTime: 35, pullErr: "订阅请求返回 HTTP 403", wantBroken: true},
		{name: "404 with alive node trips circuit", delayStatus: constants.StatusSuccess, delayTime: 35, pullErr: "订阅请求返回 HTTP 404", wantBroken: true},
		{name: "504 with untested-only node trips circuit", delayStatus: constants.StatusUntested, delayTime: 0, pullErr: "订阅请求返回 HTTP 504", wantBroken: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupSmartCircuitSubscriptionTestEnv(t)

			profile := &models.NodeCheckProfile{
				Name:         "OfflineProbe",
				Enabled:      true,
				ExecutorType: models.NodeCheckExecutorRemote,
				ProbeURL:     "http://127.0.0.1:1",
				ProbeToken:   "test-token-offline",
				Mode:         "tcp",
				Timeout:      2,
			}
			if err := profile.Add(); err != nil {
				t.Fatalf("add profile: %v", err)
			}

			ap := &models.Airport{Name: "OfflineAP", URL: "https://example.com/offline", Enabled: true}
			if err := ap.Add(); err != nil {
				t.Fatalf("add airport: %v", err)
			}
			n := &models.Node{
				Name:        "off-1",
				Link:        "ss://off1",
				LinkHash:    "hash-off-1",
				Source:      ap.Name,
				SourceID:    ap.ID,
				DelayStatus: tc.delayStatus,
				DelayTime:   tc.delayTime,
			}
			if err := n.Add(); err != nil {
				t.Fatalf("add node: %v", err)
			}

			loadClashConfigFromURLWithReporter = func(context.Context, int, string, string, bool, string, string, models.AirportRequestHeaders, node.TaskReporter, bool, bool) ([]int, *node.UsageInfo, error) {
				return nil, nil, errors.New(tc.pullErr)
			}

			ExecuteSubscriptionTaskWithTrigger(ap.ID, ap.URL, ap.Name, models.TaskTriggerScheduled)

			got, err := models.GetAirportByID(ap.ID)
			if err != nil {
				t.Fatalf("GetAirportByID: %v", err)
			}
			if got.CircuitBroken != tc.wantBroken || got.LastPullStatus != "error" {
				t.Fatalf("CircuitBroken=%v LastPullStatus=%q, want broken=%v error", got.CircuitBroken, got.LastPullStatus, tc.wantBroken)
			}
		})
	}
}

func TestResolvePullErrorConnectivityCheckConfig(t *testing.T) {
	setupSmartCircuitSubscriptionTestEnv(t)

	// 1. No profiles -> fallback default config with forced fast flags
	cfg := resolvePullErrorConnectivityCheckConfig(nil)
	if cfg.ExecutorType != models.NodeCheckExecutorLocal || cfg.Mode != "tcp" || cfg.DetectQuality || cfg.DetectUnlock || cfg.DetectCountry || !cfg.PreserveSpeedResult {
		t.Fatalf("unexpected default connectivity config: %+v", cfg)
	}

	// 2. Picks smallest-ID enabled profile
	pDisabled := &models.NodeCheckProfile{ID: 1, Name: "DisabledRemote", Enabled: false, ExecutorType: models.NodeCheckExecutorRemote, ProbeURL: "http://127.0.0.1:1001", ProbeToken: "tok1", Mode: "mihomo", DetectQuality: true, DetectUnlock: true, DetectCountry: true}
	pEnabled2 := &models.NodeCheckProfile{ID: 2, Name: "EnabledRemote2", Enabled: true, ExecutorType: models.NodeCheckExecutorRemote, ProbeURL: "http://127.0.0.1:1002", ProbeToken: "tok2", Mode: "mihomo", DetectQuality: true}
	pEnabled5 := &models.NodeCheckProfile{ID: 5, Name: "EnabledRemote5", Enabled: true, ExecutorType: models.NodeCheckExecutorRemote, ProbeURL: "http://127.0.0.1:1005", ProbeToken: "tok5"}
	for _, p := range []*models.NodeCheckProfile{pDisabled, pEnabled2, pEnabled5} {
		if err := p.Add(); err != nil {
			t.Fatalf("add profile %s: %v", p.Name, err)
		}
	}

	cfg = resolvePullErrorConnectivityCheckConfig(&models.Airport{})
	if cfg.ProbeURL != "http://127.0.0.1:1002" || cfg.Mode != "tcp" || cfg.DetectQuality || !cfg.PreserveSpeedResult {
		t.Fatalf("expected smallest enabled profile id=2 with forced flags, got %+v", cfg)
	}

	// 3. Explicit UpdateAfterDetectProfileID takes precedence (even if disabled)
	cfg = resolvePullErrorConnectivityCheckConfig(&models.Airport{UpdateAfterDetectProfileID: pDisabled.ID})
	if cfg.ProbeURL != "http://127.0.0.1:1001" || cfg.Mode != "tcp" || cfg.DetectQuality || cfg.DetectUnlock || cfg.DetectCountry || !cfg.PreserveSpeedResult {
		t.Fatalf("expected explicit profile id=1 with forced flags, got %+v", cfg)
	}
}
