package models

import (
	"strings"
	"testing"
	"time"

	"sublink/cache"
	"sublink/database"
	"sublink/internal/testutil"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupAirportCircuitTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "airport_circuit_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(
		&Airport{},
		&Node{},
		&Subcription{},
		&SubcriptionNode{},
		&SubcriptionGroup{},
		&SubcriptionAirport{},
		&SubcriptionScript{},
		&Script{},
		&GroupAirportSort{},
		&LandingIPPurityCache{},
	); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := InitAirportCache(); err != nil {
		t.Fatalf("InitAirportCache: %v", err)
	}
	if err := InitNodeCache(); err != nil {
		t.Fatalf("InitNodeCache: %v", err)
	}
	if err := InitSubcriptionCache(); err != nil {
		t.Fatalf("InitSubcriptionCache: %v", err)
	}
	if err := InitGroupAirportSortCache(); err != nil {
		t.Fatalf("InitGroupAirportSortCache: %v", err)
	}

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		if oldDB != nil {
			_ = InitAirportCache()
			_ = InitNodeCache()
			_ = InitSubcriptionCache()
		}
		testutil.CloseDB(t, db)
	})
	return db
}

func TestAirportCircuitBreakerLifecycleAndFullPipelineBlocking(t *testing.T) {
	setupAirportCircuitTestDB(t)

	apBroken := &Airport{Name: "GanBei", URL: "https://example.com/ganbei", CronExpr: "0 */6 * * *", Enabled: true, Group: "G1"}
	apHealthy := &Airport{Name: "HealthyAP", URL: "https://example.com/healthy", CronExpr: "0 */6 * * *", Enabled: true, Group: "G1"}
	apDisabled := &Airport{Name: "DisabledAP", URL: "https://example.com/disabled", CronExpr: "0 */6 * * *", Enabled: false, Group: "G1"}
	for _, ap := range []*Airport{apBroken, apHealthy, apDisabled} {
		if err := ap.Add(); err != nil {
			t.Fatalf("add airport %s: %v", ap.Name, err)
		}
	}

	nBroken1 := &Node{Name: "broken-1", LinkName: "broken-1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@1.1.1.1:8388#broken-1", Protocol: "ss", Source: apBroken.Name, SourceID: apBroken.ID, Group: "G1", DelayStatus: "success", DelayTime: 60}
	nBroken2 := &Node{Name: "broken-2", LinkName: "broken-2", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@1.1.1.2:8388#broken-2", Protocol: "ss", Source: apBroken.Name, SourceID: apBroken.ID, Group: "G1", DelayStatus: "timeout", DelayTime: -1}
	nHealthy := &Node{Name: "healthy-1", LinkName: "healthy-1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@2.2.2.2:8388#healthy-1", Protocol: "ss", Source: apHealthy.Name, SourceID: apHealthy.ID, Group: "G1", DelayStatus: "success", DelayTime: 45}
	nDisabled := &Node{Name: "disabled-1", LinkName: "disabled-1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@3.3.3.3:8388#disabled-1", Protocol: "ss", Source: apDisabled.Name, SourceID: apDisabled.ID, Group: "G1", DelayStatus: "success", DelayTime: 50}
	nManual := &Node{Name: "manual-1", LinkName: "manual-1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@4.4.4.4:8388#manual-1", Protocol: "ss", Source: "manual", SourceID: 0, Group: "G1", DelayStatus: "success", DelayTime: 30}
	for _, n := range []*Node{nBroken1, nBroken2, nHealthy, nDisabled, nManual} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	// 构造 3 个订阅，分别通过：分组、机场、直选节点引用 apBroken 的节点
	subByGroup := &Subcription{Name: "sub-group", Config: `{}`}
	subByAirport := &Subcription{Name: "sub-airport", Config: `{}`}
	subByDirect := &Subcription{Name: "sub-direct", Config: `{}`}
	for _, s := range []*Subcription{subByGroup, subByAirport, subByDirect} {
		if err := s.Add(); err != nil {
			t.Fatalf("add sub %s: %v", s.Name, err)
		}
	}
	if err := subByGroup.AddGroups([]string{"G1"}); err != nil {
		t.Fatalf("AddGroups: %v", err)
	}
	if err := subByAirport.AddAirports([]int{apBroken.ID, apHealthy.ID}); err != nil {
		t.Fatalf("AddAirports: %v", err)
	}
	subByDirect.Nodes = []Node{*nBroken1, *nHealthy, *nDisabled, *nManual}
	if err := subByDirect.AddNode(); err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	// 1. 拉取报错触发熔断：Enabled 必须保持 true，渲染版本号必须递增
	v0 := cache.GetSubscriptionRenderVersion()
	if err := TripAirportCircuitOnPullError(apBroken.ID, "HTTP 502 Bad Gateway"); err != nil {
		t.Fatalf("TripAirportCircuitOnPullError: %v", err)
	}
	if cache.GetSubscriptionRenderVersion() <= v0 {
		t.Fatalf("TripAirportCircuitOnPullError must bump subscription render version")
	}
	reloaded, err := GetAirportByID(apBroken.ID)
	if err != nil || !reloaded.Enabled || !reloaded.CircuitBroken || reloaded.LastPullStatus != "error" || !strings.Contains(reloaded.CircuitReason, "HTTP 502") || reloaded.CircuitBrokenAt == nil {
		t.Fatalf("unexpected airport state after pull error trip: %+v err=%v", reloaded, err)
	}

	// 普通编辑表单 Update() 严禁误覆盖熔断运行时字段！
	editCopy := *reloaded
	editCopy.Remark = "edited-remark"
	editCopy.CircuitBroken = false
	editCopy.CircuitReason = ""
	editCopy.LastPullStatus = ""
	if err := editCopy.Update(); err != nil {
		t.Fatalf("Airport.Update: %v", err)
	}
	afterEdit, err := GetAirportByID(apBroken.ID)
	if err != nil || afterEdit.Remark != "edited-remark" || !afterEdit.CircuitBroken || afterEdit.LastPullStatus != "error" {
		t.Fatalf("Airport.Update must NOT clobber runtime circuit fields, got %+v err=%v", afterEdit, err)
	}

	// 2. 验证全链路 3 种引用方式（分组 / 机场 / 直选）全部 100% 拦下熔断机场与禁用机场节点，保留健康机场与手动节点！
	nodeNames := func(nodes []Node) map[string]bool {
		m := make(map[string]bool, len(nodes))
		for _, n := range nodes {
			m[n.Name] = true
		}
		return m
	}
	for _, tc := range []struct {
		name string
		sub  *Subcription
		want []string
	}{
		{"group", subByGroup, []string{"healthy-1", "manual-1"}},
		{"airport", subByAirport, []string{"healthy-1"}},
		{"direct", subByDirect, []string{"healthy-1", "manual-1"}},
	} {
		if err := tc.sub.GetSub("clash"); err != nil {
			t.Fatalf("GetSub(%s): %v", tc.name, err)
		}
		got := nodeNames(tc.sub.Nodes)
		if got["broken-1"] || got["broken-2"] || got["disabled-1"] {
			t.Fatalf("%s subscription leaked broken/disabled airport nodes: %+v", tc.name, got)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s subscription nodes = %+v, want %v", tc.name, got, tc.want)
		}
		for _, w := range tc.want {
			if !got[w] {
				t.Fatalf("%s subscription missing expected node %q in %+v", tc.name, w, got)
			}
		}
	}

	// 3. 当仍处于 LastPullStatus=="error" 时，测速有存活节点也不能跳过拉取错误自动解除熔断
	if err := EvaluateAirportsCircuitHealth([]int{apBroken.ID}); err != nil {
		t.Fatalf("EvaluateAirportsCircuitHealth: %v", err)
	}
	if ap, _ := GetAirportByID(apBroken.ID); !ap.CircuitBroken {
		t.Fatalf("airport with LastPullStatus=error must stay broken until pull succeeds")
	}

	// 4. 拉取成功（且 alive > 0）→ 自动解除熔断并恢复分发！
	if err := RecordAirportPullSuccessAndEvaluate(apBroken.ID, false); err != nil {
		t.Fatalf("RecordAirportPullSuccessAndEvaluate: %v", err)
	}
	if ap, _ := GetAirportByID(apBroken.ID); ap.CircuitBroken || ap.LastPullStatus != "success" || ap.CircuitReason != "" {
		t.Fatalf("expected auto-heal after pull success with alive nodes, got %+v", ap)
	}
	if !IsAirportDistributable(apBroken.ID) {
		t.Fatalf("expected apBroken distributable after auto-heal")
	}

	// 5. 全节点 timeout → 触发器 B 自动熔断（且 Enabled 仍保持 true）
	if err := BatchUpdateSpeedResults([]SpeedTestResult{
		{NodeID: nBroken1.ID, DelayStatus: "timeout", DelayTime: -1},
		{NodeID: nBroken2.ID, DelayStatus: "timeout", DelayTime: -1},
	}); err != nil {
		t.Fatalf("BatchUpdateSpeedResults timeout: %v", err)
	}
	if err := EvaluateAirportsCircuitHealth([]int{apBroken.ID}); err != nil {
		t.Fatalf("EvaluateAirportsCircuitHealth all-timeout: %v", err)
	}
	tripped, _ := GetAirportByID(apBroken.ID)
	if !tripped.Enabled || !tripped.CircuitBroken || tripped.CircuitReason != "全节点不可用 (0/2 连通)" {
		t.Fatalf("expected all-timeout circuit break with Enabled=true, got %+v", tripped)
	}
	if IsAirportDistributable(apBroken.ID) {
		t.Fatalf("all-timeout broken airport must NOT be distributable")
	}

	// 6. 测速恢复 >=1 个存活节点 → 自动自愈闭合解除熔断并恢复分发！
	if err := BatchUpdateSpeedResults([]SpeedTestResult{
		{NodeID: nBroken1.ID, DelayStatus: "success", DelayTime: 88},
	}); err != nil {
		t.Fatalf("BatchUpdateSpeedResults recover: %v", err)
	}
	if err := EvaluateAirportsCircuitHealth([]int{apBroken.ID}); err != nil {
		t.Fatalf("EvaluateAirportsCircuitHealth heal: %v", err)
	}
	healed, _ := GetAirportByID(apBroken.ID)
	if healed.CircuitBroken || healed.CircuitReason != "" || healed.CircuitBrokenAt != nil {
		t.Fatalf("expected auto-heal when >=1 node recovered, got %+v", healed)
	}
	if err := subByAirport.GetSub("clash"); err != nil {
		t.Fatalf("GetSub after heal: %v", err)
	}
	if got := nodeNames(subByAirport.Nodes); !got["broken-1"] || !got["healthy-1"] {
		t.Fatalf("expected healed airport nodes back in subscription, got %+v", got)
	}

	// 7. 删除唯一存活节点 nBroken1（仅剩 timeout 节点 nBroken2）→ Node.Del 自动触发熔断！
	if err := nBroken1.Del(); err != nil {
		t.Fatalf("nBroken1.Del: %v", err)
	}
	if ap, _ := GetAirportByID(apBroken.ID); !ap.CircuitBroken || ap.CircuitReason != "全节点不可用 (0/1 连通)" {
		t.Fatalf("deleting last alive node should auto-trip circuit, got %+v", ap)
	}

	// 8. 开启 waitForPostDetect 时若仅剩未测节点且 alive==0，拉取成功暂保持熔断等待后置测速，防止漏发死节点
	if err := BatchUpdateSpeedResults([]SpeedTestResult{
		{NodeID: nBroken2.ID, DelayStatus: "untested", DelayTime: 0},
	}); err != nil {
		t.Fatalf("reset nBroken2 untested: %v", err)
	}
	if err := RecordAirportPullSuccessAndEvaluate(apBroken.ID, true); err != nil {
		t.Fatalf("RecordAirportPullSuccessAndEvaluate(wait=true): %v", err)
	}
	if ap, _ := GetAirportByID(apBroken.ID); !ap.CircuitBroken {
		t.Fatalf("waitForPostDetect=true with alive==0 must hold circuit broken until post-detect completes, got %+v", ap)
	}
	// 手动解除熔断恢复
	if _, err := ResetAirportCircuit(apBroken.ID); err != nil {
		t.Fatalf("ResetAirportCircuit: %v", err)
	}
	if ap, _ := GetAirportByID(apBroken.ID); ap.CircuitBroken {
		t.Fatalf("ResetAirportCircuit should clear CircuitBroken")
	}
}

func TestMigration0050AirportCircuitAndPurityV21RecalibrationIdempotent(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "migration_0050_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { testutil.CloseDB(t, db) })

	// 模拟迁移 0050 前不含熔断列的旧 airports 表
	if err := db.Exec(`
		CREATE TABLE airports (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT,
			url TEXT,
			enabled BOOLEAN DEFAULT 1
		)
	`).Error; err != nil {
		t.Fatalf("create legacy airports: %v", err)
	}
	if err := db.AutoMigrate(&Node{}, &LandingIPPurityCache{}); err != nil {
		t.Fatalf("migrate nodes & cache: %v", err)
	}

	// 1) 已启用且 9/9 全 timeout 的机场（模拟线上干杯🍻）
	// 2) 已启用但有 1 个连通节点的健康机场
	// 3) 已启用但含未测节点的机场
	// 4) 已禁用且全 timeout 的机场（不改动）
	if err := db.Exec(`
		INSERT INTO airports (id, name, url, enabled) VALUES
			(5, '干杯', 'https://example.com/5', 1),
			(6, '健康机场', 'https://example.com/6', 1),
			(7, '未测机场', 'https://example.com/7', 1),
			(8, '禁用机场', 'https://example.com/8', 0)
	`).Error; err != nil {
		t.Fatalf("seed airports: %v", err)
	}

	for i := 0; i < 9; i++ {
		if err := db.Create(&Node{
			Name: "gb-" + string(rune('a'+i)), LinkHash: "gb-h-" + string(rune('a'+i)), Link: "ss://gb",
			SourceID: 5, DelayStatus: "timeout", DelayTime: -1,
		}).Error; err != nil {
			t.Fatalf("seed gb node: %v", err)
		}
	}
	if err := db.Create(&Node{
		Name: "ok-1", LinkHash: "ok-h-1", Link: "ss://ok",
		SourceID: 6, DelayStatus: "success", DelayTime: 50,
		LandingIP: "138.68.16.149", LinkCountry: "us", IsResidential: false, QualityCheckAt: "2026-12-14 10:00:00",
	}).Error; err != nil {
		t.Fatalf("seed ok-1: %v", err)
	}
	if err := db.Create(&Node{
		Name: "res-1", LinkHash: "res-h-1", Link: "ss://res",
		SourceID: 6, DelayStatus: "success", DelayTime: 35,
		LandingIP: "211.20.18.215", LinkCountry: "TW", IsResidential: true, QualityCheckAt: "2026-12-14 10:00:00",
	}).Error; err != nil {
		t.Fatalf("seed res-1: %v", err)
	}
	if err := db.Create(&Node{
		Name: "untested-1", LinkHash: "un-h-1", Link: "ss://un",
		SourceID: 7, DelayStatus: "untested", DelayTime: 0,
	}).Error; err != nil {
		t.Fatalf("seed untested-1: %v", err)
	}
	if err := db.Create(&Node{
		Name: "dis-1", LinkHash: "dis-h-1", Link: "ss://dis",
		SourceID: 8, DelayStatus: "timeout", DelayTime: -1,
	}).Error; err != nil {
		t.Fatalf("seed dis-1: %v", err)
	}

	now := time.Now().UTC()
	for _, c := range []LandingIPPurityCache{
		{LandingIP: "138.68.16.149", HasL2: true, PurityScore: 64, PurityTier: "C", ReportJSON: `{"version":2,"isResidential":false,"networkType":"datacenter"}`, CheckedAt: now},
		{LandingIP: "167.114.20.81", HasL2: true, PurityScore: 75, PurityTier: "D", ReportJSON: `{"version":2,"isResidential":false,"networkType":"datacenter"}`, CheckedAt: now},
		{LandingIP: "211.20.18.215", HasL2: true, PurityScore: 5, PurityTier: "S", ReportJSON: `{"version":2,"isResidential":true,"networkType":"residential"}`, CheckedAt: now},
	} {
		if err := db.Create(&c).Error; err != nil {
			t.Fatalf("seed cache %s: %v", c.LandingIP, err)
		}
	}

	// 连续运行两次验证幂等性
	if err := migrateAirportCircuitBreakerAndRecalibrateV21(db); err != nil {
		t.Fatalf("first 0050 migration failed: %v", err)
	}
	if err := migrateAirportCircuitBreakerAndRecalibrateV21(db); err != nil {
		t.Fatalf("second (idempotent) 0050 migration failed: %v", err)
	}

	// 校验机场初始健康评估
	var ap5, ap6, ap7, ap8 Airport
	_ = db.First(&ap5, 5)
	_ = db.First(&ap6, 6)
	_ = db.First(&ap7, 7)
	_ = db.First(&ap8, 8)
	if !ap5.CircuitBroken || ap5.CircuitReason != "全节点不可用 (0/9 连通)" || ap5.CircuitBrokenAt == nil || !ap5.Enabled {
		t.Fatalf("airport 5 (0/9 timeout) should auto-trip with Enabled=true, got %+v", ap5)
	}
	if ap6.CircuitBroken || ap7.CircuitBroken || ap8.CircuitBroken {
		t.Fatalf("airports 6/7/8 should NOT trip: ap6=%v ap7=%v ap8=%v", ap6.CircuitBroken, ap7.CircuitBroken, ap8.CircuitBroken)
	}

	// 校验机房缓存已清除，家宽缓存完整保留
	var remCaches []LandingIPPurityCache
	if err := db.Order("landing_ip ASC").Find(&remCaches).Error; err != nil {
		t.Fatalf("query caches: %v", err)
	}
	if len(remCaches) != 1 || remCaches[0].LandingIP != "211.20.18.215" {
		t.Fatalf("expected only residential 211.20.18.215 cache retained after 0050, got %+v", remCaches)
	}

	// 校验机房节点 quality_check_at 清空 + 小写国家码 "us" 归一化为 "US"，家宽节点保持不动
	var dcNode, resNode Node
	_ = db.Where("name = ?", "ok-1").First(&dcNode)
	_ = db.Where("name = ?", "res-1").First(&resNode)
	if dcNode.QualityCheckAt != "" || dcNode.LinkCountry != "US" {
		t.Fatalf("dcNode should have empty quality_check_at and uppercase US, got %+v", dcNode)
	}
	if resNode.QualityCheckAt == "" || resNode.LinkCountry != "TW" {
		t.Fatalf("resNode should preserve quality_check_at and TW, got %+v", resNode)
	}
}

func TestBatchUpdateAirportsUserAgent(t *testing.T) {
	setupAirportCircuitTestDB(t)

	a1 := Airport{Name: "ua-ap-1", URL: "https://example.com/1", CronExpr: "0 */12 * * *", Enabled: true, Group: "G1"}
	a2 := Airport{Name: "ua-ap-2", URL: "https://example.com/2", CronExpr: "0 */6 * * *", Enabled: true, Group: "G2", UserAgent: "clash"}
	if err := a1.Add(); err != nil {
		t.Fatalf("add a1: %v", err)
	}
	if err := a2.Add(); err != nil {
		t.Fatalf("add a2: %v", err)
	}

	updated, err := BatchUpdateAirports([]int{a1.ID, a2.ID}, AirportBatchUpdateParams{
		ApplyUserAgent: true,
		UserAgent:      "  clash-verge/v2.2.3  ",
	})
	if err != nil {
		t.Fatalf("BatchUpdateAirports ApplyUserAgent failed: %v", err)
	}
	if len(updated) != 2 {
		t.Fatalf("expected 2 updated airports, got %d", len(updated))
	}
	for _, ap := range updated {
		if ap.UserAgent != "clash-verge/v2.2.3" {
			t.Fatalf("expected trimmed clash-verge/v2.2.3, got %q", ap.UserAgent)
		}
		cached, err := GetAirportByID(ap.ID)
		if err != nil || cached.UserAgent != "clash-verge/v2.2.3" {
			t.Fatalf("expected airportCache synced to clash-verge/v2.2.3, got %+v err=%v", cached, err)
		}
	}
	// Group & CronExpr must stay untouched when only ApplyUserAgent=true
	got1, _ := GetAirportByID(a1.ID)
	if got1.Group != "G1" || got1.CronExpr != "0 */12 * * *" {
		t.Fatalf("expected group/cron untouched, got %+v", got1)
	}

	// Batch enable domestic proxy download
	updatedProxy, err := BatchUpdateAirports([]int{a1.ID, a2.ID}, AirportBatchUpdateParams{
		ApplyProxy:        true,
		DownloadWithProxy: true,
		ProxyLink:         "  socks5://cn-exit-proxy:18661  ",
	})
	if err != nil || len(updatedProxy) != 2 {
		t.Fatalf("BatchUpdateAirports ApplyProxy enable failed: %v", err)
	}
	for _, ap := range updatedProxy {
		if !ap.DownloadWithProxy || ap.ProxyLink != "socks5://cn-exit-proxy:18661" {
			t.Fatalf("expected domestic proxy enabled, got %+v", ap)
		}
	}

	// Batch disable proxy download clears proxy_link
	disabledProxy, err := BatchUpdateAirports([]int{a1.ID}, AirportBatchUpdateParams{
		ApplyProxy:        true,
		DownloadWithProxy: false,
		ProxyLink:         "socks5://cn-exit-proxy:18661",
	})
	if err != nil || len(disabledProxy) != 1 || disabledProxy[0].DownloadWithProxy || disabledProxy[0].ProxyLink != "" {
		t.Fatalf("expected proxy disabled and proxy_link cleared, got %+v err=%v", disabledProxy, err)
	}
}

func TestUpdateRunTimePreservesLastRunTimeWhenNil(t *testing.T) {
	db := setupAirportCircuitTestDB(t)
	if err := db.AutoMigrate(&NodeCheckProfile{}, &SubScheduler{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	if err := InitNodeCheckProfileCache(); err != nil {
		t.Fatalf("InitNodeCheckProfileCache: %v", err)
	}
	if err := InitSubSchedulerCache(); err != nil {
		t.Fatalf("InitSubSchedulerCache: %v", err)
	}

	origLast := time.Date(2026, 12, 10, 6, 15, 0, 0, time.UTC)
	next1 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	last2 := time.Date(2026, 12, 18, 12, 1, 0, 0, time.UTC)
	next2 := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)

	ap := &Airport{Name: "KeepLastAP", URL: "https://example.com/keep-last", CronExpr: "0 */6 * * *", Enabled: true, LastRunTime: &origLast}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}
	if err := ap.UpdateRunTime(nil, &next1); err != nil {
		t.Fatalf("airport UpdateRunTime(nil, next1): %v", err)
	}
	var apDB Airport
	if err := db.First(&apDB, ap.ID).Error; err != nil {
		t.Fatalf("load airport db: %v", err)
	}
	apCached, _ := GetAirportByID(ap.ID)
	for label, got := range map[string]*Airport{"db": &apDB, "cache": apCached} {
		if got.LastRunTime == nil || !got.LastRunTime.Equal(origLast) {
			t.Fatalf("airport %s LastRunTime=%v, want %v", label, got.LastRunTime, origLast)
		}
		if got.NextRunTime == nil || !got.NextRunTime.Equal(next1) {
			t.Fatalf("airport %s NextRunTime=%v, want %v", label, got.NextRunTime, next1)
		}
	}
	if err := ap.UpdateRunTime(nil, nil); err != nil {
		t.Fatalf("airport UpdateRunTime(nil, nil): %v", err)
	}
	apDB = Airport{}
	_ = db.First(&apDB, ap.ID).Error
	apCached, _ = GetAirportByID(ap.ID)
	for label, got := range map[string]*Airport{"db": &apDB, "cache": apCached} {
		if got.LastRunTime == nil || !got.LastRunTime.Equal(origLast) {
			t.Fatalf("airport %s LastRunTime cleared on nil nextRun: %v", label, got.LastRunTime)
		}
		if got.NextRunTime != nil {
			t.Fatalf("airport %s NextRunTime=%v, want nil", label, got.NextRunTime)
		}
	}
	if err := ap.UpdateRunTime(&last2, &next2); err != nil {
		t.Fatalf("airport UpdateRunTime(last2, next2): %v", err)
	}
	apDB = Airport{}
	_ = db.First(&apDB, ap.ID).Error
	apCached, _ = GetAirportByID(ap.ID)
	for label, got := range map[string]*Airport{"db": &apDB, "cache": apCached} {
		if got.LastRunTime == nil || !got.LastRunTime.Equal(last2) || got.NextRunTime == nil || !got.NextRunTime.Equal(next2) {
			t.Fatalf("airport %s unexpected timestamps: last=%v next=%v", label, got.LastRunTime, got.NextRunTime)
		}
	}

	profile := &NodeCheckProfile{Name: "KeepLastProfile", CronExpr: "0 */6 * * *", Enabled: true, LastRunTime: &origLast}
	if err := profile.Add(); err != nil {
		t.Fatalf("add profile: %v", err)
	}
	if err := profile.UpdateRunTime(nil, &next1); err != nil {
		t.Fatalf("profile UpdateRunTime(nil, next1): %v", err)
	}
	var pDB NodeCheckProfile
	_ = db.First(&pDB, profile.ID).Error
	pCached, _ := GetNodeCheckProfileByID(profile.ID)
	for label, got := range map[string]*NodeCheckProfile{"db": &pDB, "cache": pCached} {
		if got.LastRunTime == nil || !got.LastRunTime.Equal(origLast) || got.NextRunTime == nil || !got.NextRunTime.Equal(next1) {
			t.Fatalf("profile %s unexpected timestamps: last=%v next=%v", label, got.LastRunTime, got.NextRunTime)
		}
	}
	if err := profile.UpdateRunTime(&last2, nil); err != nil {
		t.Fatalf("profile UpdateRunTime(last2, nil): %v", err)
	}
	pDB = NodeCheckProfile{}
	_ = db.First(&pDB, profile.ID).Error
	pCached, _ = GetNodeCheckProfileByID(profile.ID)
	for label, got := range map[string]*NodeCheckProfile{"db": &pDB, "cache": pCached} {
		if got.LastRunTime == nil || !got.LastRunTime.Equal(last2) || got.NextRunTime != nil {
			t.Fatalf("profile %s unexpected timestamps after non-nil update: last=%v next=%v", label, got.LastRunTime, got.NextRunTime)
		}
	}

	ss := &SubScheduler{Name: "KeepLastSS", URL: "https://example.com/ss", CronExpr: "0 */6 * * *", Enabled: true, LastRunTime: &origLast}
	if err := ss.Add(); err != nil {
		t.Fatalf("add subscheduler: %v", err)
	}
	if err := ss.UpdateRunTime(nil, &next1); err != nil {
		t.Fatalf("subscheduler UpdateRunTime(nil, next1): %v", err)
	}
	var ssDB, ssCached SubScheduler
	_ = db.First(&ssDB, ss.ID).Error
	_ = ssCached.GetByID(ss.ID)
	for label, got := range map[string]*SubScheduler{"db": &ssDB, "cache": &ssCached} {
		if got.LastRunTime == nil || !got.LastRunTime.Equal(origLast) || got.NextRunTime == nil || !got.NextRunTime.Equal(next1) {
			t.Fatalf("subscheduler %s unexpected timestamps: last=%v next=%v", label, got.LastRunTime, got.NextRunTime)
		}
	}
	if err := ss.UpdateRunTime(&last2, &next2); err != nil {
		t.Fatalf("subscheduler UpdateRunTime(last2, next2): %v", err)
	}
	ssDB, ssCached = SubScheduler{}, SubScheduler{}
	_ = db.First(&ssDB, ss.ID).Error
	_ = ssCached.GetByID(ss.ID)
	for label, got := range map[string]*SubScheduler{"db": &ssDB, "cache": &ssCached} {
		if got.LastRunTime == nil || !got.LastRunTime.Equal(last2) || got.NextRunTime == nil || !got.NextRunTime.Equal(next2) {
			t.Fatalf("subscheduler %s unexpected timestamps after non-nil update: last=%v next=%v", label, got.LastRunTime, got.NextRunTime)
		}
	}
}

func TestSmartCircuitBreakerPullErrorEvaluationAndFallback(t *testing.T) {
	setupAirportCircuitTestDB(t)

	apEmpty := &Airport{Name: "EmptyAP", URL: "https://example.com/empty", Enabled: true}
	apDead := &Airport{Name: "DeadAP", URL: "https://example.com/dead", Enabled: true}
	apAlive := &Airport{Name: "AliveAP", URL: "https://example.com/alive", Enabled: true}
	apUntested := &Airport{Name: "UntestedAP", URL: "https://example.com/untested", Enabled: true}
	for _, ap := range []*Airport{apEmpty, apDead, apAlive, apUntested} {
		if err := ap.Add(); err != nil {
			t.Fatalf("add airport %s: %v", ap.Name, err)
		}
	}

	for _, n := range []*Node{
		{Name: "dead-1", Link: "ss://dead1", LinkHash: "h-dead-1", SourceID: apDead.ID, DelayStatus: "timeout", DelayTime: -1},
		{Name: "alive-1", Link: "ss://alive1", LinkHash: "h-alive-1", SourceID: apAlive.ID, DelayStatus: "success", DelayTime: 35},
		{Name: "untested-1", Link: "ss://untested1", LinkHash: "h-untested-1", SourceID: apUntested.ID, DelayStatus: "untested", DelayTime: 0},
	} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	// 1. total == 0 -> immediate trip
	needVerify, err := RecordAirportPullErrorAndEvaluate(apEmpty.ID, "订阅请求返回 HTTP 502")
	if err != nil || needVerify {
		t.Fatalf("empty airport: needVerify=%v err=%v, want false nil", needVerify, err)
	}
	if got, _ := GetAirportByID(apEmpty.ID); !got.CircuitBroken || got.LastPullStatus != "error" {
		t.Fatalf("empty airport must trip immediately: %+v", got)
	}

	// 2. all timeout (alive==0, untested==0) -> immediate trip
	needVerify, err = RecordAirportPullErrorAndEvaluate(apDead.ID, "订阅请求返回 HTTP 502")
	if err != nil || needVerify {
		t.Fatalf("dead airport: needVerify=%v err=%v, want false nil", needVerify, err)
	}
	if got, _ := GetAirportByID(apDead.ID); !got.CircuitBroken {
		t.Fatalf("all-dead airport must trip immediately: %+v", got)
	}

	// 3. alive > 0 -> defer trip, record error, needVerify=true
	needVerify, err = RecordAirportPullErrorAndEvaluate(apAlive.ID, "订阅请求返回 HTTP 504")
	if err != nil || !needVerify {
		t.Fatalf("alive airport: needVerify=%v err=%v, want true nil", needVerify, err)
	}
	if got, _ := GetAirportByID(apAlive.ID); got.CircuitBroken || got.LastPullStatus != "error" || got.LastPullError != "订阅请求返回 HTTP 504" {
		t.Fatalf("alive airport must stay unbroken pending probe: %+v", got)
	}

	// 4. FinalizeAirportPullErrorWithoutProbe: 504/4010/timeout with alive > 0 stays unbroken
	for _, msg := range []string{"订阅请求返回 HTTP 504", "context deadline exceeded", "HTTP 4010 custom"} {
		if err := FinalizeAirportPullErrorWithoutProbe(apAlive.ID, msg); err != nil {
			t.Fatalf("finalize (%s): %v", msg, err)
		}
		if got, _ := GetAirportByID(apAlive.ID); got.CircuitBroken {
			t.Fatalf("finalize (%s) must keep alive airport unbroken: %+v", msg, got)
		}
	}

	// 5. FinalizeAirportPullErrorWithoutProbe: 401/403/404/410 with alive > 0 trips circuit
	for _, code := range []string{"HTTP 401", "HTTP 403", "HTTP 404", "HTTP 410"} {
		if _, err := ResetAirportCircuit(apAlive.ID); err != nil {
			t.Fatalf("reset: %v", err)
		}
		if err := FinalizeAirportPullErrorWithoutProbe(apAlive.ID, "订阅请求返回 "+code); err != nil {
			t.Fatalf("finalize %s: %v", code, err)
		}
		if got, _ := GetAirportByID(apAlive.ID); !got.CircuitBroken || !strings.Contains(got.CircuitReason, code) {
			t.Fatalf("finalize %s must trip circuit: %+v", code, got)
		}
	}

	// 6. FinalizeAirportPullErrorWithoutProbe: untested-only (alive == 0) with 504 trips circuit
	needVerify, err = RecordAirportPullErrorAndEvaluate(apUntested.ID, "订阅请求返回 HTTP 504")
	if err != nil || !needVerify {
		t.Fatalf("untested airport: needVerify=%v err=%v", needVerify, err)
	}
	if err := FinalizeAirportPullErrorWithoutProbe(apUntested.ID, "订阅请求返回 HTTP 504"); err != nil {
		t.Fatalf("finalize untested: %v", err)
	}
	if got, _ := GetAirportByID(apUntested.ID); !got.CircuitBroken {
		t.Fatalf("untested airport (alive==0) must trip when probe cannot verify: %+v", got)
	}

	// 7. EvaluateAirportsCircuitHealth with LastPullStatus=="error" formats combined reason
	if _, err := ResetAirportCircuit(apAlive.ID); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if _, err := RecordAirportPullErrorAndEvaluate(apAlive.ID, "订阅请求返回 HTTP 403"); err != nil {
		t.Fatalf("record error: %v", err)
	}
	var aliveNode Node
	if err := database.DB.Where("source_id = ?", apAlive.ID).First(&aliveNode).Error; err != nil {
		t.Fatalf("load alive node: %v", err)
	}
	if err := BatchUpdateSpeedResults([]SpeedTestResult{{NodeID: aliveNode.ID, DelayStatus: "timeout", DelayTime: -1}}); err != nil {
		t.Fatalf("mark timeout: %v", err)
	}
	if err := EvaluateAirportsCircuitHealth([]int{apAlive.ID}); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	got, _ := GetAirportByID(apAlive.ID)
	wantReason := "上游订阅拉取失败且全节点不可用 (0/1 连通): 订阅请求返回 HTTP 403"
	if !got.CircuitBroken || got.CircuitReason != wantReason {
		t.Fatalf("CircuitBroken=%v CircuitReason=%q, want true %q", got.CircuitBroken, got.CircuitReason, wantReason)
	}
}
