package models

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sublink/database"
	"sublink/internal/testutil"

	"gorm.io/gorm"
)

func TestNodeToResponseMatchesMarshalJSONAndPreservesCache(t *testing.T) {
	bigPurityDetail := `{"version":2,"score":12,"tier":"S","payload":"` + strings.Repeat("x", 4096) + `"}`
	seed := setupNodeFilterTestDB(t, []Node{
		{
			Name:           "remark-hk",
			LinkName:       "origin-hk",
			NameMode:       NodeNameModeRemark,
			Link:           "vless://uuid@1.2.3.4:443#origin-hk",
			Protocol:       "vless",
			LinkCountry:    "HK",
			LandingIP:      "203.0.113.10",
			Group:          "VIP",
			Source:         "airport-a",
			Tags:           "tag1,tag2",
			IsResidential:  true,
			IsBroadcast:    false,
			FraudScore:     8,
			PurityScore:    12,
			PurityTier:     PurityTierS,
			PurityDetail:   bigPurityDetail,
			QualityStatus:  QualityStatusSuccess,
			QualityCheckAt: "2026-12-26 10:00:00",
			UnlockSummary:  `{"providers":[{"provider":"netflix","status":"available"}]}`,
		},
	})

	node := seed[0]

	// 1. Node.MarshalJSON 与 ToNodeResponse(true) 必须输出完全一致的 JSON Schema 和字节序列
	legacyBytes, err := json.Marshal(node)
	if err != nil {
		t.Fatalf("marshal node: %v", err)
	}
	fastBytes, err := json.Marshal(node.ToNodeResponse(true))
	if err != nil {
		t.Fatalf("marshal ToNodeResponse(true): %v", err)
	}
	if !bytes.Equal(legacyBytes, fastBytes) {
		t.Fatalf("JSON mismatch:\nlegacy=%s\nfast  =%s", legacyBytes, fastBytes)
	}

	// 2. ToNodeResponses(false) 只剥离 PurityDetail，其余字段完好且不污染 nodeCache
	slimmed := ToNodeResponses([]Node{node}, false)
	if len(slimmed) != 1 {
		t.Fatalf("len(slimmed) = %d, want 1", len(slimmed))
	}
	if slimmed[0].PurityDetail != "" {
		t.Fatalf("expected stripped PurityDetail, got len=%d", len(slimmed[0].PurityDetail))
	}
	if slimmed[0].PurityScore != 12 || slimmed[0].PurityTier != PurityTierS || slimmed[0].FraudScore != 8 ||
		!slimmed[0].IsResidential || slimmed[0].IsBroadcast || slimmed[0].QualityStatus != QualityStatusSuccess ||
		slimmed[0].QualityCheckAt != "2026-12-26 10:00:00" || slimmed[0].LandingIP != "203.0.113.10" ||
		slimmed[0].EffectiveName != "remark-hk" || slimmed[0].Tags != "tag1,tag2" ||
		slimmed[0].UnlockSummary == "" || slimmed[0].Link != node.Link {
		t.Fatalf("slimmed node lost non-PurityDetail fields: %+v", slimmed[0])
	}

	cached, ok := GetNodeByID(node.ID)
	if !ok || cached.PurityDetail != bigPurityDetail {
		t.Fatalf("nodeCache was mutated or missing PurityDetail: ok=%v len=%d", ok, len(cached.PurityDetail))
	}
}

func TestListBySourceIDNoDBPenetrationWhenCacheInitialized(t *testing.T) {
	setupNodeFilterTestDB(t, []Node{
		{
			Name:     "ap10-node-1",
			Link:     "ss://YWVzLTEyOC1nY206cGFzcw==@10.20.0.1:8388#ap10-node-1",
			Source:   "airport-10",
			SourceID: 10,
		},
		{
			Name:     "ap10-node-2",
			Link:     "ss://YWVzLTEyOC1nY206cGFzcw==@10.20.0.2:8388#ap10-node-2",
			Source:   "airport-10",
			SourceID: 10,
		},
	})

	var nodeQueries atomic.Int64
	if err := database.DB.Callback().Query().Before("gorm:query").Register("test:count_node_queries", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "nodes" {
			nodeQueries.Add(1)
		}
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}

	// 空机场（如 0 节点的 ikuuu）在缓存已初始化后必须直接命中空缓存，0 次 SQLite 查询
	emptyNodes, err := ListBySourceID(999)
	if err != nil {
		t.Fatalf("ListBySourceID(999): %v", err)
	}
	if len(emptyNodes) != 0 {
		t.Fatalf("expected 0 nodes for empty airport, got %d", len(emptyNodes))
	}
	if got := nodeQueries.Load(); got != 0 {
		t.Fatalf("empty airport penetrated cache and hit DB %d times", got)
	}

	// 有节点的机场同样 0 次 DB 查询
	ap10Nodes, err := ListBySourceID(10)
	if err != nil {
		t.Fatalf("ListBySourceID(10): %v", err)
	}
	if len(ap10Nodes) != 2 {
		t.Fatalf("expected 2 nodes for airport 10, got %d", len(ap10Nodes))
	}
	if got := nodeQueries.Load(); got != 0 {
		t.Fatalf("cached airport hit DB %d times", got)
	}

	// 切换 database.DB 且未重新 InitNodeCache 时，必须安全回退查新库而非误判空缓存
	swappedDB := testutil.OpenMemoryDB(t, "node_swapped_db_test")
	t.Cleanup(func() { testutil.CloseDB(t, swappedDB) })
	if err := swappedDB.AutoMigrate(&Node{}); err != nil {
		t.Fatalf("migrate swapped node db: %v", err)
	}
	if err := swappedDB.Create(&Node{
		Name:     "swapped-ap-node",
		Link:     "ss://YWVzLTEyOC1nY206cGFzcw==@10.20.9.1:8388#swapped-ap-node",
		LinkHash: hashNodeLink("ss://YWVzLTEyOC1nY206cGFzcw==@10.20.9.1:8388#swapped-ap-node"),
		Source:   "swapped-airport",
		SourceID: 777,
	}).Error; err != nil {
		t.Fatalf("seed swapped node db: %v", err)
	}
	prevDB := database.DB
	database.DB = swappedDB
	swappedNodes, err := ListBySourceID(777)
	database.DB = prevDB
	if err != nil {
		t.Fatalf("ListBySourceID(777) on swapped DB: %v", err)
	}
	if len(swappedNodes) != 1 || swappedNodes[0].Name != "swapped-ap-node" {
		t.Fatalf("expected swapped DB fallback node, got %+v", swappedNodes)
	}

	// 未初始化的全新缓存实例仍应回退 DB 以保持兼容
	resetNodeCacheForTest()
	fallbackNodes, err := ListBySourceID(10)
	if err != nil {
		t.Fatalf("ListBySourceID(10) fallback: %v", err)
	}
	if len(fallbackNodes) != 2 {
		t.Fatalf("expected 2 nodes from DB fallback, got %d", len(fallbackNodes))
	}
	if got := nodeQueries.Load(); got == 0 {
		t.Fatalf("expected DB fallback query when cache is uninitialized")
	}
}

func TestListWithFiltersUsesSecondaryIndexesAccurately(t *testing.T) {
	setupNodeFilterTestDB(t, []Node{
		{
			Name:        "manual-empty-src",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.30.0.1:8388#manual-empty-src",
			Source:      "",
			Group:       "",
			LinkCountry: "HK",
			Protocol:    "ss",
		},
		{
			Name:        "manual-explicit-src",
			Link:        "vless://u@10.30.0.2:443#manual-explicit-src",
			Source:      "manual",
			Group:       "VIP-Group",
			LinkCountry: "JP",
			Protocol:    "vless",
		},
		{
			Name:        "airport-a-us",
			Link:        "vmess://a@10.30.0.3:443#airport-a-us",
			Source:      "AirportA",
			Group:       "VIP-Group",
			LinkCountry: "US",
			Protocol:    "VMess",
		},
		{
			Name:        "airport-b-sg",
			Link:        "trojan://p@10.30.0.4:443#airport-b-sg",
			Source:      "AirportB",
			Group:       "Normal",
			LinkCountry: "SG",
			Protocol:    "trojan",
		},
	})

	// 绕过 GORM default:'manual' 让第 1 条节点在缓存中真实具备 Source == ""
	emptySrcNodes := nodeCache.GetByIndex("name", "manual-empty-src")
	if len(emptySrcNodes) == 1 {
		n := emptySrcNodes[0]
		n.Source = ""
		nodeCache.Set(n.ID, n)
	}

	var q Node
	cases := []struct {
		name   string
		filter NodeFilter
		want   []string
	}{
		{
			name:   "source 手动添加 matches empty and manual",
			filter: NodeFilter{Source: "手动添加"},
			want:   []string{"manual-empty-src", "manual-explicit-src"},
		},
		{
			name:   "source case-insensitive",
			filter: NodeFilter{Source: "airporta"},
			want:   []string{"airport-a-us"},
		},
		{
			name:   "group 未分组",
			filter: NodeFilter{Group: "未分组"},
			want:   []string{"manual-empty-src"},
		},
		{
			name:   "group case-insensitive",
			filter: NodeFilter{Group: "vip-group"},
			want:   []string{"airport-a-us", "manual-explicit-src"},
		},
		{
			name:   "country multi filter",
			filter: NodeFilter{Countries: []string{"US", "SG"}},
			want:   []string{"airport-a-us", "airport-b-sg"},
		},
		{
			name:   "protocol case-insensitive",
			filter: NodeFilter{Protocol: "vmess"},
			want:   []string{"airport-a-us"},
		},
		{
			name:   "combined group + country + protocol",
			filter: NodeFilter{Group: "VIP-Group", Countries: []string{"JP", "US"}, Protocol: "vless"},
			want:   []string{"manual-explicit-src"},
		},
		{
			name:   "non-existent source returns empty non-nil slice",
			filter: NodeFilter{Source: "does-not-exist"},
			want:   []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := q.ListWithFilters(tc.filter)
			if err != nil {
				t.Fatalf("ListWithFilters: %v", err)
			}
			if got == nil {
				t.Fatalf("expected non-nil slice")
			}
			if names := nodeNamesSorted(got); !reflect.DeepEqual(names, tc.want) {
				t.Fatalf("got %v, want %v", names, tc.want)
			}
		})
	}
}

func TestSubcriptionListSlimsSubLogsAndPurityDetail(t *testing.T) {
	setupSubcriptionCopyTestDB(t)

	bigPurity := `{"version":2,"score":18,"tier":"A","blob":"` + strings.Repeat("z", 5000) + `"}`
	n := createSubcriptionTestNode(t, Node{
		Name:          "sub-slim-node",
		LinkName:      "sub-slim-node",
		PurityScore:   18,
		PurityTier:    PurityTierA,
		PurityDetail:  bigPurity,
		QualityStatus: QualityStatusSuccess,
	})

	sub := &Subcription{Name: "slim-sub", RefreshUsageOnRequest: true}
	if err := sub.Add(); err != nil {
		t.Fatalf("add sub: %v", err)
	}
	sub.Nodes = []Node{n}
	if err := sub.AddNode(); err != nil {
		t.Fatalf("add sub node: %v", err)
	}

	for _, ip := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		if err := (&SubLogs{IP: ip, SubcriptionID: sub.ID, Date: "2026-12-26 10:00:00", Count: 2}).Add(); err != nil {
			t.Fatalf("add sub log %s: %v", ip, err)
		}
	}

	subs, total, err := sub.ListPaginated(1, 10)
	if err != nil {
		t.Fatalf("ListPaginated: %v", err)
	}
	if total != 1 || len(subs) != 1 {
		t.Fatalf("total=%d len=%d, want 1/1", total, len(subs))
	}
	got := subs[0]
	if got.SubLogCount != 3 {
		t.Fatalf("SubLogCount = %d, want 3", got.SubLogCount)
	}
	if got.SubLogs == nil || len(got.SubLogs) != 0 {
		t.Fatalf("expected empty non-nil SubLogs slice, got %#v", got.SubLogs)
	}
	if len(got.NodesWithSort) != 1 {
		t.Fatalf("NodesWithSort len = %d, want 1", len(got.NodesWithSort))
	}
	if got.NodesWithSort[0].PurityDetail != "" {
		t.Fatalf("expected NodesWithSort PurityDetail stripped, got len=%d", len(got.NodesWithSort[0].PurityDetail))
	}
	if got.NodesWithSort[0].PurityScore != 18 || got.NodesWithSort[0].PurityTier != PurityTierA {
		t.Fatalf("NodesWithSort lost purity summary fields: %+v", got.NodesWithSort[0])
	}

	// 验证 JSON 体积不包含大体积 PurityDetail 且含 SubLogCount
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal sub: %v", err)
	}
	if strings.Contains(string(encoded), strings.Repeat("z", 100)) {
		t.Fatalf("serialized subscription leaked PurityDetail blob")
	}
	if !strings.Contains(string(encoded), `"SubLogCount":3`) {
		t.Fatalf("serialized subscription missing SubLogCount=3: %s", encoded)
	}

	// nodeCache 中的原始节点 PurityDetail 必须毫发无损
	cachedNode, ok := GetNodeByID(n.ID)
	if !ok || cachedNode.PurityDetail != bigPurity {
		t.Fatalf("nodeCache PurityDetail mutated: ok=%v len=%d", ok, len(cachedNode.PurityDetail))
	}

	// GetSub 渲染路径保持完整不受影响
	if err := sub.GetSub("clash"); err != nil {
		t.Fatalf("GetSub: %v", err)
	}
	if len(sub.Nodes) != 1 || sub.Nodes[0].ID != n.ID {
		t.Fatalf("GetSub nodes mismatch: %+v", sub.Nodes)
	}
}

func TestListTasksUsesCacheWhenInitializedAndStaysConsistent(t *testing.T) {
	setupTaskTestDB(t)
	if err := InitTaskCache(); err != nil {
		t.Fatalf("InitTaskCache: %v", err)
	}

	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	seed := []Task{
		{ID: "t1", Type: TaskTypeSpeedTest, Status: TaskStatusCompleted, Trigger: TaskTriggerManual, CreatedAt: base.Add(1 * time.Minute)},
		{ID: "t2", Type: TaskTypeSubUpdate, Status: TaskStatusRunning, Trigger: TaskTriggerScheduled, CreatedAt: base.Add(3 * time.Minute)},
		{ID: "t3", Type: TaskTypeSpeedTest, Status: TaskStatusError, Trigger: TaskTriggerManual, CreatedAt: base.Add(2 * time.Minute)},
		{ID: "t4", Type: TaskTypeSpeedTest, Status: TaskStatusCompleted, Trigger: TaskTriggerAirportUpdate, CreatedAt: base.Add(4 * time.Minute)},
	}
	for i := range seed {
		if err := seed[i].Create(); err != nil {
			t.Fatalf("create task %s: %v", seed[i].ID, err)
		}
	}

	var taskSelects atomic.Int64
	if err := database.DB.Callback().Query().Before("gorm:query").Register("test:count_task_queries", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "tasks" {
			taskSelects.Add(1)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	// 1. 全部任务按 created_at DESC 分页（0 SQL 查询）
	page1, total, err := ListTasks(TaskFilter{}, 1, 2)
	if err != nil {
		t.Fatalf("ListTasks page 1: %v", err)
	}
	if total != 4 || len(page1) != 2 || page1[0].ID != "t4" || page1[1].ID != "t2" {
		t.Fatalf("page1 = (%v, total=%d), want [t4, t2] total=4", []string{page1[0].ID, page1[1].ID}, total)
	}
	page2, total2, err := ListTasks(TaskFilter{}, 2, 2)
	if err != nil {
		t.Fatalf("ListTasks page 2: %v", err)
	}
	if total2 != 4 || len(page2) != 2 || page2[0].ID != "t3" || page2[1].ID != "t1" {
		t.Fatalf("page2 = (%v, total=%d), want [t3, t1] total=4", []string{page2[0].ID, page2[1].ID}, total2)
	}

	// 2. 组合过滤（status + type + trigger）
	filtered, fTotal, err := ListTasks(TaskFilter{
		Status:  string(TaskStatusCompleted),
		Type:    string(TaskTypeSpeedTest),
		Trigger: string(TaskTriggerManual),
	}, 1, 10)
	if err != nil {
		t.Fatalf("ListTasks filtered: %v", err)
	}
	if fTotal != 1 || len(filtered) != 1 || filtered[0].ID != "t1" {
		t.Fatalf("filtered = (%+v, total=%d), want [t1]", filtered, fTotal)
	}

	// 3. GetTaskStats 同样走缓存，0 SQL
	stats := GetTaskStats()
	if stats["completed"] != 2 || stats["running"] != 1 || stats["error"] != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if got := taskSelects.Load(); got != 0 {
		t.Fatalf("ListTasks/GetTaskStats hit SQLite %d times when taskCache was initialized", got)
	}

	// 4. MarkRunningTasksAsError 同步更新 taskCache
	if err := MarkRunningTasksAsError(); err != nil {
		t.Fatalf("MarkRunningTasksAsError: %v", err)
	}
	runningAfter, rTotal, err := ListTasks(TaskFilter{Status: string(TaskStatusRunning)}, 1, 10)
	if err != nil {
		t.Fatalf("ListTasks running after MarkRunningTasksAsError: %v", err)
	}
	if rTotal != 0 || len(runningAfter) != 0 {
		t.Fatalf("expected 0 running tasks after MarkRunningTasksAsError, got %d", rTotal)
	}
	errAfter, eTotal, err := ListTasks(TaskFilter{Status: string(TaskStatusError)}, 1, 10)
	if err != nil {
		t.Fatalf("ListTasks error after MarkRunningTasksAsError: %v", err)
	}
	if eTotal != 2 || len(errAfter) != 2 {
		t.Fatalf("expected 2 error tasks, got %d", eTotal)
	}

	// 5. 切换 database.DB 且未重新 InitTaskCache 时，ListTasks 与 GetTaskStats 应安全回退新库
	swappedTaskDB := testutil.OpenMemoryDB(t, "task_swapped_db_test")
	t.Cleanup(func() { testutil.CloseDB(t, swappedTaskDB) })
	if err := swappedTaskDB.AutoMigrate(&Task{}); err != nil {
		t.Fatalf("migrate swapped task db: %v", err)
	}
	if err := swappedTaskDB.Create(&Task{
		ID:        "swapped-task-1",
		Type:      TaskTypeSubUpdate,
		Status:    TaskStatusPending,
		Trigger:   TaskTriggerManual,
		CreatedAt: base.Add(10 * time.Minute),
	}).Error; err != nil {
		t.Fatalf("seed swapped task db: %v", err)
	}
	prevTaskDB := database.DB
	database.DB = swappedTaskDB
	swappedTasks, swappedTotal, err := ListTasks(TaskFilter{}, 1, 10)
	swappedStats := GetTaskStats()
	database.DB = prevTaskDB
	if err != nil {
		t.Fatalf("ListTasks on swapped DB: %v", err)
	}
	if swappedTotal != 1 || len(swappedTasks) != 1 || swappedTasks[0].ID != "swapped-task-1" {
		t.Fatalf("expected swapped DB task, got total=%d tasks=%+v", swappedTotal, swappedTasks)
	}
	if swappedStats["pending"] != 1 || swappedStats["completed"] != 0 {
		t.Fatalf("expected swapped DB stats pending=1 completed=0, got %+v", swappedStats)
	}
}
