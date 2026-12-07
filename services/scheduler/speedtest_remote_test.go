package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http/httptest"
	"sublink/constants"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/services/mihomo"
	"sublink/services/probe"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
	if err := db.AutoMigrate(&models.Node{}, &models.SystemSetting{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}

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
