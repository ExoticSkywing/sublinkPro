package models

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	"sublink/cache"
	"sublink/database"
	"sublink/internal/testutil"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestMigration0045BackfillsTestedNodesAndIsIdempotent(t *testing.T) {
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "migration_0045_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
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

	// 模拟无 purity_* 列的旧版 nodes 与 subcriptions 表
	if err := db.Exec(`
		CREATE TABLE nodes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			link TEXT,
			link_hash TEXT,
			name TEXT,
			link_name TEXT,
			is_broadcast BOOLEAN DEFAULT 0,
			is_residential BOOLEAN DEFAULT 0,
			fraud_score INTEGER DEFAULT -1,
			quality_status TEXT DEFAULT 'untested'
		)
	`).Error; err != nil {
		t.Fatalf("create legacy nodes: %v", err)
	}
	if err := db.Exec(`
		CREATE TABLE subcriptions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT,
			config TEXT
		)
	`).Error; err != nil {
		t.Fatalf("create legacy subcriptions: %v", err)
	}

	// 插入 4 个存量已测节点 + 1 个未测节点
	seedRows := []struct {
		name          string
		isBroadcast   bool
		isResidential bool
		fraudScore    int
		qualityStatus string
	}{
		{"legacy-S", false, true, 6, QualityStatusSuccess},
		{"legacy-A", false, false, 12, QualityStatusSuccess},
		{"legacy-B", true, false, 10, QualityStatusSuccess},
		{"legacy-D", false, false, 88, QualityStatusSuccess},
		{"legacy-untested", false, false, -1, QualityStatusUntested},
	}
	for i, r := range seedRows {
		if err := db.Exec(`
			INSERT INTO nodes (link, link_hash, name, link_name, is_broadcast, is_residential, fraud_score, quality_status)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, "ss://test", "hash-"+r.name, r.name, r.name, r.isBroadcast, r.isResidential, r.fraudScore, r.qualityStatus).Error; err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}

	// 连续运行两次验证幂等性
	if err := migrateNodePurityTiersAndIPCache(db); err != nil {
		t.Fatalf("first 0045 migration failed: %v", err)
	}
	if err := migrateNodePurityTiersAndIPCache(db); err != nil {
		t.Fatalf("second (idempotent) 0045 migration failed: %v", err)
	}

	if !db.Migrator().HasTable(&LandingIPPurityCache{}) {
		t.Fatalf("expected landing_ip_purity_caches table")
	}
	for _, col := range []string{"purity_score", "purity_tier", "purity_detail"} {
		if !db.Migrator().HasColumn(&Node{}, col) {
			t.Fatalf("expected nodes.%s column", col)
		}
	}
	if !db.Migrator().HasColumn(&Subcription{}, "purity_tiers") {
		t.Fatalf("expected subcriptions.purity_tiers column")
	}

	var migrated []Node
	if err := db.Order("id ASC").Find(&migrated).Error; err != nil {
		t.Fatalf("query migrated nodes: %v", err)
	}
	wantTiers := []string{PurityTierS, PurityTierA, PurityTierB, PurityTierD, ""}
	for i, want := range wantTiers {
		got := migrated[i]
		if got.PurityTier != want {
			t.Fatalf("node %s tier = %q, want %q (score=%d)", got.Name, got.PurityTier, want, got.PurityScore)
		}
		if want != "" {
			if got.PurityScore < 0 {
				t.Fatalf("node %s score = %d, want >= 0", got.Name, got.PurityScore)
			}
			var rep PurityReport
			if err := json.Unmarshal([]byte(got.PurityDetail), &rep); err != nil || rep.Tier != want {
				t.Fatalf("node %s invalid PurityDetail: %q err=%v", got.Name, got.PurityDetail, err)
			}
		} else if got.PurityScore != -1 {
			t.Fatalf("untested node score = %d, want -1", got.PurityScore)
		}
	}
}

func TestNodePurityFilterSortSubscriptionAndConditions(t *testing.T) {
	db := setupScriptAndVersionTestDB(t)
	if err := db.AutoMigrate(&LandingIPPurityCache{}); err != nil {
		t.Fatalf("migrate landing_ip_purity_caches: %v", err)
	}

	seedNodes := []*Node{
		{Name: "node-S", LinkName: "node-S", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@1.1.1.1:8388#node-S", LandingIP: "1.1.1.1", QualityStatus: QualityStatusSuccess, FraudScore: 6, PurityScore: 6, PurityTier: PurityTierS},
		{Name: "node-A", LinkName: "node-A", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@1.1.1.2:8388#node-A", LandingIP: "1.1.1.2", QualityStatus: QualityStatusSuccess, FraudScore: 14, PurityScore: 14, PurityTier: PurityTierA},
		{Name: "node-B", LinkName: "node-B", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@1.1.1.3:8388#node-B", LandingIP: "1.1.1.3", QualityStatus: QualityStatusSuccess, FraudScore: 30, PurityScore: 38, PurityTier: PurityTierB},
		{Name: "node-D", LinkName: "node-D", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@1.1.1.4:8388#node-D", LandingIP: "1.1.1.4", QualityStatus: QualityStatusSuccess, FraudScore: 90, PurityScore: 90, PurityTier: PurityTierD},
		{Name: "node-U", LinkName: "node-U", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@1.1.1.5:8388#node-U", LandingIP: "1.1.1.5", QualityStatus: QualityStatusUntested, FraudScore: -1, PurityScore: -1, PurityTier: ""},
	}
	for _, n := range seedNodes {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	var q Node
	// 1. NodeFilter multi-select + case-insensitive
	sa, err := q.ListWithFilters(NodeFilter{PurityTiers: []string{"s", "A"}})
	if err != nil || len(sa) != 2 {
		t.Fatalf("PurityTiers [s,A] got %d nodes (err=%v), want 2", len(sa), err)
	}
	untested, err := q.ListWithFilters(NodeFilter{PurityTier: "untested"})
	if err != nil || len(untested) != 1 || untested[0].Name != "node-U" {
		t.Fatalf("PurityTier untested got %+v err=%v", untested, err)
	}

	// 2. SortBy "purity" asc & desc (untested ALWAYS last)
	asc, err := q.ListWithFilters(NodeFilter{SortBy: "purity", SortOrder: "asc"})
	if err != nil || len(asc) != 5 {
		t.Fatalf("sort purity asc failed: len=%d err=%v", len(asc), err)
	}
	if asc[0].Name != "node-S" || asc[3].Name != "node-D" || asc[4].Name != "node-U" {
		t.Fatalf("unexpected asc purity order: %s, %s, %s, %s, %s", asc[0].Name, asc[1].Name, asc[2].Name, asc[3].Name, asc[4].Name)
	}
	desc, err := q.ListWithFilters(NodeFilter{SortBy: "purity", SortOrder: "desc"})
	if err != nil || len(desc) != 5 {
		t.Fatalf("sort purity desc failed: len=%d err=%v", len(desc), err)
	}
	if desc[0].Name != "node-D" || desc[3].Name != "node-S" || desc[4].Name != "node-U" {
		t.Fatalf("unexpected desc purity order: %s, %s, %s, %s, %s", desc[0].Name, desc[1].Name, desc[2].Name, desc[3].Name, desc[4].Name)
	}

	// 3. Subscription PurityTiers filter + Copy + Update clear
	sub := &Subcription{Name: "purity-sub", Config: `{}`, PurityTiers: "S,A,B"}
	if err := sub.Add(); err != nil {
		t.Fatalf("sub.Add: %v", err)
	}
	allVal := make([]Node, len(seedNodes))
	for i, n := range seedNodes {
		allVal[i] = *n
	}
	filtered := sub.ApplyFilters(allVal)
	if len(filtered) != 3 {
		t.Fatalf("Subcription.ApplyFilters(S,A,B) got %d nodes, want 3", len(filtered))
	}
	copied, err := sub.Copy()
	if err != nil {
		t.Fatalf("sub.Copy: %v", err)
	}
	if copied.PurityTiers != "S,A,B" {
		t.Fatalf("copied.PurityTiers = %q, want S,A,B", copied.PurityTiers)
	}
	sub.PurityTiers = ""
	if err := sub.Update(); err != nil {
		t.Fatalf("sub.Update clear PurityTiers: %v", err)
	}
	reloaded, err := GetSubcriptionByID(sub.ID)
	if err != nil || reloaded.PurityTiers != "" {
		t.Fatalf("expected cleared PurityTiers, got %q err=%v", reloaded.PurityTiers, err)
	}

	// 4. Condition fields metadata + TagConditions evaluation (including untested exclusion on purity_score)
	fields := GetNodeConditionFields()
	foundTier, foundScore := false, false
	for _, f := range fields {
		if f.Value == "purity_tier" {
			foundTier = true
		}
		if f.Value == "purity_score" {
			foundScore = true
		}
	}
	if !foundTier || !foundScore {
		t.Fatalf("missing condition fields: tier=%v score=%v", foundTier, foundScore)
	}

	tierCond := TagConditions{Logic: "and", Conditions: []TagCondition{{Field: "purity_tier", Operator: "equals", Value: "s"}}}
	if !tierCond.EvaluateNode(*seedNodes[0]) || tierCond.EvaluateNode(*seedNodes[1]) || tierCond.EvaluateNode(*seedNodes[4]) {
		t.Fatalf("purity_tier equals s evaluation mismatch")
	}
	untestedTierCond := TagConditions{Logic: "and", Conditions: []TagCondition{{Field: "purity_tier", Operator: "equals", Value: "untested"}}}
	if !untestedTierCond.EvaluateNode(*seedNodes[4]) || untestedTierCond.EvaluateNode(*seedNodes[0]) {
		t.Fatalf("purity_tier equals untested evaluation mismatch")
	}

	scoreLe20 := TagConditions{Logic: "and", Conditions: []TagCondition{{Field: "purity_score", Operator: "less_or_equal", Value: "20"}}}
	if !scoreLe20.EvaluateNode(*seedNodes[0]) || !scoreLe20.EvaluateNode(*seedNodes[1]) || scoreLe20.EvaluateNode(*seedNodes[2]) {
		t.Fatalf("purity_score <= 20 mismatch for tested nodes")
	}
	if scoreLe20.EvaluateNode(*seedNodes[4]) {
		t.Fatalf("untested node (PurityScore=-1) must NEVER match purity_score <= 20")
	}
	scoreNe100 := TagConditions{Logic: "and", Conditions: []TagCondition{{Field: "purity_score", Operator: "not_equals", Value: "100"}}}
	if scoreNe100.EvaluateNode(*seedNodes[4]) {
		t.Fatalf("untested node must NEVER match purity_score != 100")
	}

	// 5. PropagateLandingIPPurity bumps render version and updates only matching success nodes
	vBefore := cache.GetSubscriptionRenderVersion()
	updatedCount, err := PropagateLandingIPPurity("1.1.1.1", 9, PurityTierS, `{"tier":"S","score":9}`)
	if err != nil || updatedCount != 1 {
		t.Fatalf("PropagateLandingIPPurity = (%d, %v), want (1, nil)", updatedCount, err)
	}
	if cache.GetSubscriptionRenderVersion() <= vBefore {
		t.Fatalf("PropagateLandingIPPurity should bump render version")
	}

	// 6. 7-day LandingIPPurityCache TTL check
	if err := UpsertLandingIPPurityCache(&LandingIPPurityCache{
		LandingIP:   "1.1.1.1",
		HasL2:       true,
		PurityScore: 9,
		PurityTier:  PurityTierS,
		ReportJSON:  `{"tier":"S","score":9}`,
		CheckedAt:   time.Now().UTC().Add(-8 * 24 * time.Hour),
	}); err != nil {
		t.Fatalf("UpsertLandingIPPurityCache expired: %v", err)
	}
	if expired, err := GetValidLandingIPPurityCache("1.1.1.1", DefaultLandingIPPurityCacheTTL); err != nil || expired != nil {
		t.Fatalf("expected expired cache (>7d) to miss, got (%+v, %v)", expired, err)
	}
}

func TestShouldSkipNodeQualityCheckAndTimeParsing(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
	ttl := 7 * 24 * time.Hour

	validNode := Node{
		LandingIP:      "203.0.113.10",
		QualityStatus:  QualityStatusSuccess,
		FraudScore:     5,
		PurityScore:    6,
		PurityTier:     PurityTierS,
		QualityCheckAt: FormatQualityCheckTime(now.Add(-2 * 24 * time.Hour)),
	}

	if !ShouldSkipNodeQualityCheck(validNode, ttl, now) {
		t.Fatalf("expected valid S-tier node within 7d TTL to skip quality check")
	}

	// 新节点 untested / failed / partial 均不跳过
	for _, status := range []string{QualityStatusUntested, QualityStatusFailed, QualityStatusPartial, ""} {
		n := validNode
		n.QualityStatus = status
		if ShouldSkipNodeQualityCheck(n, ttl, now) {
			t.Fatalf("status=%q should NOT skip quality check", status)
		}
	}

	// 缺少 LandingIP 或分数/档位缺失均不跳过
	noIP := validNode
	noIP.LandingIP = ""
	if ShouldSkipNodeQualityCheck(noIP, ttl, now) {
		t.Fatalf("node without LandingIP should NOT skip")
	}
	noTier := validNode
	noTier.PurityTier = ""
	if ShouldSkipNodeQualityCheck(noTier, ttl, now) {
		t.Fatalf("node without PurityTier should NOT skip")
	}
	negFraud := validNode
	negFraud.FraudScore = -1
	if ShouldSkipNodeQualityCheck(negFraud, ttl, now) {
		t.Fatalf("node with FraudScore=-1 should NOT skip")
	}

	// 超过 7 天或正好到期均自动重测
	expiredNode := validNode
	expiredNode.QualityCheckAt = FormatQualityCheckTime(now.Add(-7*24*time.Hour - time.Second))
	if ShouldSkipNodeQualityCheck(expiredNode, ttl, now) {
		t.Fatalf("expired node (>7d) should NOT skip")
	}
	exactBoundary := validNode
	exactBoundary.QualityCheckAt = FormatQualityCheckTime(now.Add(-7 * 24 * time.Hour))
	if ShouldSkipNodeQualityCheck(exactBoundary, ttl, now) {
		t.Fatalf("node exactly at TTL boundary should NOT skip")
	}

	// 略微在未来的时间戳也视为有效未过期
	futureNode := validNode
	futureNode.QualityCheckAt = FormatQualityCheckTime(now.Add(5 * time.Minute))
	if !ShouldSkipNodeQualityCheck(futureNode, ttl, now) {
		t.Fatalf("slightly future QualityCheckAt should be treated as valid/not expired")
	}

	// QualityCheckAt 为空时回退解析 purityDetail JSON 中的 checkedAt
	fallbackDetail := validNode
	fallbackDetail.QualityCheckAt = ""
	fallbackDetail.PurityDetail = `{"tier":"S","checkedAt":"` + now.Add(-3*24*time.Hour).UTC().Format(time.RFC3339) + `"}`
	if !ShouldSkipNodeQualityCheck(fallbackDetail, ttl, now) {
		t.Fatalf("expected fallback to purityDetail.checkedAt within TTL to skip")
	}

	// ttl <= 0 时永不跳过
	if ShouldSkipNodeQualityCheck(validNode, 0, now) {
		t.Fatalf("ttl=0 should NOT skip")
	}
}

func TestNodeCheckProfileIncrementalQualityPersistence(t *testing.T) {
	if got := NormalizeQualityCacheDays(0); got != DefaultQualityCacheDays {
		t.Fatalf("NormalizeQualityCacheDays(0)=%d, want %d", got, DefaultQualityCacheDays)
	}
	if got := NormalizeQualityCacheDays(-3); got != DefaultQualityCacheDays {
		t.Fatalf("NormalizeQualityCacheDays(-3)=%d, want %d", got, DefaultQualityCacheDays)
	}
	if got := NormalizeQualityCacheDays(14); got != 14 {
		t.Fatalf("NormalizeQualityCacheDays(14)=%d, want 14", got)
	}
	if got := NormalizeQualityCacheDays(120); got != MaxQualityCacheDays {
		t.Fatalf("NormalizeQualityCacheDays(120)=%d, want %d", got, MaxQualityCacheDays)
	}

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "profile_incremental_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&NodeCheckProfile{}, &Node{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := InitNodeCheckProfileCache(); err != nil {
		t.Fatalf("InitNodeCheckProfileCache: %v", err)
	}
	if err := InitNodeCache(); err != nil {
		t.Fatalf("InitNodeCache: %v", err)
	}
	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
	})

	p := &NodeCheckProfile{
		Name:              "增量免测策略",
		DetectQuality:     true,
		SkipTestedQuality: true,
		QualityCacheDays:  14,
	}
	if err := p.Add(); err != nil {
		t.Fatalf("profile.Add: %v", err)
	}

	// Update 将 SkipTestedQuality 显式关闭为 false（验证 Select 列表支持零值落库）
	p.SkipTestedQuality = false
	p.QualityCacheDays = 30
	if err := p.Update(); err != nil {
		t.Fatalf("profile.Update(false): %v", err)
	}
	var dbRow NodeCheckProfile
	if err := db.First(&dbRow, p.ID).Error; err != nil {
		t.Fatalf("query db profile: %v", err)
	}
	if dbRow.SkipTestedQuality || dbRow.QualityCacheDays != 30 {
		t.Fatalf("expected DB SkipTestedQuality=false QualityCacheDays=30, got %+v", dbRow)
	}
	cached, err := GetNodeCheckProfileByID(p.ID)
	if err != nil || cached.SkipTestedQuality || cached.QualityCacheDays != 30 {
		t.Fatalf("expected cached SkipTestedQuality=false QualityCacheDays=30, got %+v err=%v", cached, err)
	}

	// 新建显式关闭 skipTestedQuality=false 的策略也必须持久化 false（不能被 default:true 悄悄改回 true）
	pFalse := &NodeCheckProfile{
		Name:              "关闭免测策略",
		DetectQuality:     true,
		SkipTestedQuality: false,
		QualityCacheDays:  0, // 自动规范化为 7
	}
	if err := pFalse.Add(); err != nil {
		t.Fatalf("pFalse.Add: %v", err)
	}
	var dbFalse NodeCheckProfile
	if err := db.First(&dbFalse, pFalse.ID).Error; err != nil {
		t.Fatalf("query db pFalse: %v", err)
	}
	if dbFalse.SkipTestedQuality || dbFalse.QualityCacheDays != DefaultQualityCacheDays {
		t.Fatalf("expected pFalse DB SkipTestedQuality=false QualityCacheDays=7, got %+v", dbFalse)
	}

	// 验证 Node.QualityCheckAt 在 BatchUpdateSpeedResults / UpdateNodeFields / PropagateLandingIPPurity 同步落库与缓存
	n := &Node{
		Name:          "qc-node",
		LinkName:      "qc-node",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@1.2.3.4:8388#qc-node",
		LandingIP:     "198.51.100.11",
		QualityStatus: QualityStatusSuccess,
		FraudScore:    5,
	}
	if err := n.Add(); err != nil {
		t.Fatalf("n.Add: %v", err)
	}
	wantTS := "2026-12-13 08:30:00"
	if err := BatchUpdateSpeedResults([]SpeedTestResult{{
		NodeID:         n.ID,
		LandingIP:      "198.51.100.11",
		QualityStatus:  QualityStatusSuccess,
		QualityFamily:  QualityFamilyIPv4,
		QualityCheckAt: wantTS,
		FraudScore:     5,
		PurityScore:    6,
		PurityTier:     PurityTierS,
	}}); err != nil {
		t.Fatalf("BatchUpdateSpeedResults: %v", err)
	}
	gotCached, ok := GetNodeByID(n.ID)
	if !ok || gotCached.QualityCheckAt != wantTS {
		t.Fatalf("expected cached QualityCheckAt=%q, got %+v", wantTS, gotCached)
	}
	var gotDB Node
	if err := db.First(&gotDB, n.ID).Error; err != nil || gotDB.QualityCheckAt != wantTS {
		t.Fatalf("expected DB QualityCheckAt=%q, got %+v err=%v", wantTS, gotDB, err)
	}
}

func TestMigration0048IncrementalQualityCheckFieldsIdempotent(t *testing.T) {
	if err := migrateIncrementalQualityCheckFields(nil); err != nil {
		t.Fatalf("migrateIncrementalQualityCheckFields(nil) should be no-op, got %v", err)
	}

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "migration_0048_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { testutil.CloseDB(t, db) })

	// 模拟老版本 nodes 与 node_check_profiles 表（均不含 0048 新增列）
	if err := db.Exec(`
		CREATE TABLE nodes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT,
			quality_status VARCHAR(32) DEFAULT 'untested',
			purity_detail TEXT DEFAULT ''
		)
	`).Error; err != nil {
		t.Fatalf("create legacy nodes: %v", err)
	}
	if err := db.Exec(`
		CREATE TABLE node_check_profiles (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name VARCHAR(191) UNIQUE,
			detect_quality NUMERIC DEFAULT false,
			quality_check_url TEXT DEFAULT ''
		)
	`).Error; err != nil {
		t.Fatalf("create legacy profiles: %v", err)
	}

	detailTS := "2026-12-10T06:00:00Z"
	if err := db.Exec(`
		INSERT INTO nodes (name, quality_status, purity_detail) VALUES
			('tested-with-detail', 'success', '{"tier":"S","checkedAt":"` + detailTS + `"}'),
			('tested-no-detail', 'success', ''),
			('untested-node', 'untested', ''),
			('failed-node', 'failed', '')
	`).Error; err != nil {
		t.Fatalf("insert legacy nodes: %v", err)
	}
	if err := db.Exec(`
		INSERT INTO node_check_profiles (name, detect_quality, quality_check_url) VALUES
			('默认策略', 1, 'https://my.ippure.com/v1/info')
	`).Error; err != nil {
		t.Fatalf("insert legacy profile: %v", err)
	}

	// 首次迁移 0048
	if err := migrateIncrementalQualityCheckFields(db); err != nil {
		t.Fatalf("first 0048 migration failed: %v", err)
	}
	if !db.Migrator().HasColumn(&Node{}, "quality_check_at") {
		t.Fatalf("nodes.quality_check_at column missing after 0048")
	}
	if !db.Migrator().HasColumn(&NodeCheckProfile{}, "skip_tested_quality") || !db.Migrator().HasColumn(&NodeCheckProfile{}, "quality_cache_days") {
		t.Fatalf("node_check_profiles 0048 columns missing")
	}

	type nodeCheckRow struct {
		Name           string
		QualityCheckAt string
	}
	var nodeRows []nodeCheckRow
	if err := db.Table("nodes").Select("name, quality_check_at").Find(&nodeRows).Error; err != nil {
		t.Fatalf("query nodes: %v", err)
	}
	byName := make(map[string]string, len(nodeRows))
	for _, r := range nodeRows {
		byName[r.Name] = r.QualityCheckAt
	}

	parsedWant, _ := time.Parse(time.RFC3339, detailTS)
	if byName["tested-with-detail"] != FormatQualityCheckTime(parsedWant) {
		t.Fatalf("tested-with-detail quality_check_at = %q, want %q", byName["tested-with-detail"], FormatQualityCheckTime(parsedWant))
	}
	if byName["tested-no-detail"] == "" {
		t.Fatalf("tested-no-detail should be backfilled with non-empty timestamp")
	}
	if byName["untested-node"] != "" || byName["failed-node"] != "" {
		t.Fatalf("untested/failed nodes should keep empty quality_check_at, got %q / %q", byName["untested-node"], byName["failed-node"])
	}

	var prof struct {
		SkipTestedQuality bool
		QualityCacheDays  int
	}
	if err := db.Table("node_check_profiles").Select("skip_tested_quality, quality_cache_days").Where("name = ?", "默认策略").Take(&prof).Error; err != nil {
		t.Fatalf("query profile: %v", err)
	}
	if !prof.SkipTestedQuality || prof.QualityCacheDays != 7 {
		t.Fatalf("expected legacy profile backfilled to skip=true days=7, got %+v", prof)
	}

	// 用户显式将策略改为 skip_tested_quality=false, quality_cache_days=14 后再次运行 0048（幂等验证不覆盖用户设置）
	if err := db.Table("node_check_profiles").Where("name = ?", "默认策略").UpdateColumns(map[string]any{
		"skip_tested_quality": false,
		"quality_cache_days":  14,
	}).Error; err != nil {
		t.Fatalf("update user preference: %v", err)
	}
	if err := migrateIncrementalQualityCheckFields(db); err != nil {
		t.Fatalf("second (idempotent) 0048 migration failed: %v", err)
	}
	if err := db.Table("node_check_profiles").Select("skip_tested_quality, quality_cache_days").Where("name = ?", "默认策略").Take(&prof).Error; err != nil {
		t.Fatalf("re-query profile: %v", err)
	}
	if prof.SkipTestedQuality || prof.QualityCacheDays != 14 {
		t.Fatalf("idempotent 0048 must NOT clobber user preference (false, 14), got %+v", prof)
	}
}

func TestMigration0049PurgesPoisonedA15AndNonIPPureLegacyCaches(t *testing.T) {
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "migration_0049_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&Node{}, &LandingIPPurityCache{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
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

	now := time.Now().UTC()
	seedCaches := []LandingIPPurityCache{
		{LandingIP: "167.114.20.81", HasL2: true, PurityScore: 15, PurityTier: "A", ReportJSON: `{"version":1,"score":15,"tier":"A","ippure":{"fraudScore":15}}`, CheckedAt: now},
		{LandingIP: "13.214.195.95", HasL2: true, PurityScore: 33, PurityTier: "B", ReportJSON: `{"version":1,"score":33,"tier":"B","sources":["ipquery","proxycheck"]}`, CheckedAt: now},
		{LandingIP: "211.20.18.215", HasL2: true, PurityScore: 6, PurityTier: "S", ReportJSON: `{"version":1,"score":6,"tier":"S","ippure":{"fraudScore":6}}`, CheckedAt: now},
		{LandingIP: "51.195.241.196", HasL2: true, PurityScore: 58, PurityTier: "C", ReportJSON: `{"version":2,"score":58,"cleanScore":42,"tier":"C"}`, CheckedAt: now},
	}
	for _, c := range seedCaches {
		if err := db.Create(&c).Error; err != nil {
			t.Fatalf("seed cache %s: %v", c.LandingIP, err)
		}
	}

	seedNodes := []Node{
		{Name: "poisoned-a15", LinkHash: "h1", Link: "ss://a", LandingIP: "167.114.20.81", PurityScore: 15, PurityTier: "A", PurityDetail: `{"version":1,"score":15,"tier":"A","ippure":{"fraudScore":15}}`, QualityCheckAt: "2026-12-14 08:00:00"},
		{Name: "poisoned-no-ippure", LinkHash: "h2", Link: "ss://b", LandingIP: "13.214.195.95", PurityScore: 33, PurityTier: "B", PurityDetail: `{"version":1,"score":33,"tier":"B"}`, QualityCheckAt: "2026-12-14 08:00:00"},
		{Name: "clean-v1-s", LinkHash: "h3", Link: "ss://c", LandingIP: "211.20.18.215", PurityScore: 6, PurityTier: "S", PurityDetail: `{"version":1,"score":6,"tier":"S","ippure":{"fraudScore":6}}`, QualityCheckAt: "2026-12-14 08:00:00"},
		{Name: "fresh-v2", LinkHash: "h4", Link: "ss://d", LandingIP: "51.195.241.196", PurityScore: 58, PurityTier: "C", PurityDetail: `{"version":2,"score":58,"cleanScore":42,"tier":"C"}`, QualityCheckAt: "2026-12-14 08:00:00"},
	}
	for _, n := range seedNodes {
		if err := db.Create(&n).Error; err != nil {
			t.Fatalf("seed node %s: %v", n.Name, err)
		}
	}

	if err := migratePurgePoisonedA15PurityCache(db); err != nil {
		t.Fatalf("migration 0049 failed: %v", err)
	}
	if err := migratePurgePoisonedA15PurityCache(db); err != nil {
		t.Fatalf("idempotent migration 0049 failed: %v", err)
	}

	var remCaches []LandingIPPurityCache
	if err := db.Order("landing_ip ASC").Find(&remCaches).Error; err != nil {
		t.Fatalf("query caches: %v", err)
	}
	if len(remCaches) != 2 || remCaches[0].LandingIP != "211.20.18.215" || remCaches[1].LandingIP != "51.195.241.196" {
		t.Fatalf("unexpected remaining caches after 0049: %+v", remCaches)
	}

	var nodesAfter []Node
	if err := db.Find(&nodesAfter).Error; err != nil {
		t.Fatalf("query nodes: %v", err)
	}
	tsByName := make(map[string]string, len(nodesAfter))
	for _, n := range nodesAfter {
		tsByName[n.Name] = n.QualityCheckAt
	}
	if tsByName["poisoned-a15"] != "" || tsByName["poisoned-no-ippure"] != "" {
		t.Fatalf("poisoned nodes must have quality_check_at cleared, got %+v", tsByName)
	}
	if tsByName["clean-v1-s"] == "" || tsByName["fresh-v2"] == "" {
		t.Fatalf("clean v1 S and v2 nodes must keep quality_check_at, got %+v", tsByName)
	}
}

func TestIsPublicUnicastIPSSRFGuards(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1",
		"::1", "fe80::1", "fc00::1", "fd12:3456::1", "2001:db8::1",
	}
	for _, raw := range blocked {
		if IsPublicUnicastIP(net.ParseIP(raw)) {
			t.Fatalf("expected SSRF/non-public IP %q to be blocked", raw)
		}
	}
	allowed := []string{"167.114.20.81", "8.8.8.8", "1.1.1.1", "2406:da14:1a2b::1"}
	for _, raw := range allowed {
		if !IsPublicUnicastIP(net.ParseIP(raw)) {
			t.Fatalf("expected public IP %q to be allowed", raw)
		}
	}
}

func TestMigration0051RecalibratePurityV22DeParanoia(t *testing.T) {
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "migration_0051_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&Node{}, &LandingIPPurityCache{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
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

	now := time.Now().UTC()
	seedCaches := []LandingIPPurityCache{
		{LandingIP: "211.20.18.215", HasL2: true, PurityScore: -1, PurityTier: "S", ReportJSON: `{"version":1,"score":0,"tier":"S"}`, CheckedAt: now},
		{LandingIP: "163.61.74.156", HasL2: true, PurityScore: 75, PurityTier: "D", ReportJSON: `{"version":2,"score":75,"tier":"D","dnsbl":{"checked":14,"hits":["S5H"]}}`, CheckedAt: now},
		{LandingIP: "13.214.195.95", HasL2: true, PurityScore: 34, PurityTier: "B", ReportJSON: `{"version":2,"score":34,"tier":"B","isBroadcast":true}`, CheckedAt: now},
		{LandingIP: "138.68.29.103", HasL2: true, PurityScore: 36, PurityTier: "B", ReportJSON: `{"version":2,"score":36,"tier":"B","geoConsistency":{"primaryCountry":"US","regCountry":""},"asnProfile":{"cidrHitsIn24":1}}`, CheckedAt: now},
		{LandingIP: "138.68.16.149", HasL2: true, PurityScore: 24, PurityTier: "A", ReportJSON: `{"version":2,"score":24,"tier":"A","geoConsistency":{"primaryCountry":"US","regCountry":"US"},"asnProfile":{"cidrHitsIn24":0}}`, CheckedAt: now},
		{LandingIP: "167.114.20.81", HasL2: true, PurityScore: 75, PurityTier: "D", ReportJSON: `{"version":2,"score":75,"tier":"D","dnsbl":{"checked":14,"hits":["DroneBL"]}}`, CheckedAt: now},
	}
	for _, c := range seedCaches {
		if err := db.Create(&c).Error; err != nil {
			t.Fatalf("seed cache %s: %v", c.LandingIP, err)
		}
	}

	seedNodes := []Node{
		{Name: "neg-s", LinkHash: "m1", Link: "ss://1", LandingIP: "211.20.18.215", PurityScore: -1, PurityTier: "S", QualityCheckAt: "2026-12-15 00:00:00"},
		{Name: "s5h-d", LinkHash: "m2", Link: "ss://2", LandingIP: "163.61.74.156", PurityScore: 75, PurityTier: "D", QualityCheckAt: "2026-12-15 00:00:00"},
		{Name: "b34", LinkHash: "m3", Link: "ss://3", LandingIP: "13.214.195.95", PurityScore: 34, PurityTier: "B", QualityCheckAt: "2026-12-15 00:00:00"},
		{Name: "do29", LinkHash: "m4", Link: "ss://4", LandingIP: "138.68.29.103", PurityScore: 36, PurityTier: "B", QualityCheckAt: "2026-12-15 00:00:00"},
		{Name: "do16-clean", LinkHash: "m5", Link: "ss://5", LandingIP: "138.68.16.149", PurityScore: 24, PurityTier: "A", QualityCheckAt: "2026-12-15 00:00:00"},
		{Name: "ovh-dronebl", LinkHash: "m6", Link: "ss://6", LandingIP: "167.114.20.81", PurityScore: 75, PurityTier: "D", QualityCheckAt: "2026-12-15 00:00:00"},
	}
	for _, n := range seedNodes {
		if err := db.Create(&n).Error; err != nil {
			t.Fatalf("seed node %s: %v", n.Name, err)
		}
	}

	if err := migrateRecalibratePurityV22DeParanoia(db); err != nil {
		t.Fatalf("migration 0051 failed: %v", err)
	}
	if err := migrateRecalibratePurityV22DeParanoia(db); err != nil {
		t.Fatalf("idempotent migration 0051 failed: %v", err)
	}

	var remCaches []LandingIPPurityCache
	if err := db.Order("landing_ip ASC").Find(&remCaches).Error; err != nil {
		t.Fatalf("query caches: %v", err)
	}
	if len(remCaches) != 3 {
		t.Fatalf("expected 3 untouched caches (138.68.16.149, 167.114.20.81, 211.20.18.215), got %+v", remCaches)
	}
	for _, c := range remCaches {
		if c.LandingIP == "211.20.18.215" && c.PurityScore != 0 {
			t.Fatalf("expected legacy S·-1 cache fixed to 0, got %d", c.PurityScore)
		}
	}

	var nodesAfter []Node
	if err := db.Find(&nodesAfter).Error; err != nil {
		t.Fatalf("query nodes: %v", err)
	}
	nodeByName := make(map[string]Node, len(nodesAfter))
	for _, n := range nodesAfter {
		nodeByName[n.Name] = n
	}
	if nodeByName["neg-s"].PurityScore != 0 || nodeByName["neg-s"].QualityCheckAt == "" {
		t.Fatalf("expected neg-s score fixed to 0 and timestamp preserved, got %+v", nodeByName["neg-s"])
	}
	for _, resetName := range []string{"s5h-d", "b34", "do29"} {
		if nodeByName[resetName].QualityCheckAt != "" {
			t.Fatalf("expected %s quality_check_at cleared for v2.2 recheck, got %q", resetName, nodeByName[resetName].QualityCheckAt)
		}
	}
	for _, keptName := range []string{"do16-clean", "ovh-dronebl"} {
		if nodeByName[keptName].QualityCheckAt == "" {
			t.Fatalf("expected %s quality_check_at preserved, got empty", keptName)
		}
	}
}

func TestBatchPropagateLandingIPPuritySkipsExcludedAndUpdatesExternalSiblings(t *testing.T) {
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "batch_propagate_purity_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&Node{}, &LandingIPPurityCache{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}
	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
	})

	batchNode1 := &Node{
		Name: "batch-1", LinkName: "batch-1", Link: "ss://b1",
		LandingIP: "203.0.113.10", QualityStatus: QualityStatusSuccess,
		PurityScore: 8, PurityTier: PurityTierS, PurityDetail: `{"score":8,"tier":"S"}`,
		QualityCheckAt: "2026-12-26 00:00:01",
	}
	extSib1A := &Node{
		Name: "ext-sib-1a", LinkName: "ext-sib-1a", Link: "ss://s1a",
		LandingIP: "203.0.113.10", QualityStatus: QualityStatusSuccess,
		PurityScore: 55, PurityTier: PurityTierC, PurityDetail: `{"score":55,"tier":"C"}`,
		QualityCheckAt: "2026-12-01 00:00:00",
	}
	extSib1B := &Node{
		Name: "ext-sib-1b", LinkName: "ext-sib-1b", Link: "ss://s1b",
		LandingIP: "203.0.113.10", QualityStatus: QualityStatusSuccess,
		PurityScore: 60, PurityTier: PurityTierC, PurityDetail: `{"score":60,"tier":"C"}`,
		QualityCheckAt: "2026-12-01 00:00:00",
	}
	extFailedSib := &Node{
		Name: "ext-failed", LinkName: "ext-failed", Link: "ss://sf",
		LandingIP: "203.0.113.10", QualityStatus: QualityStatusFailed,
		PurityScore: -1, PurityTier: "",
	}
	batchNode2 := &Node{
		Name: "batch-2", LinkName: "batch-2", Link: "ss://b2",
		LandingIP: "203.0.113.20", QualityStatus: QualityStatusSuccess,
		PurityScore: 38, PurityTier: PurityTierB, PurityDetail: `{"score":38,"tier":"B"}`,
		QualityCheckAt: "2026-12-26 00:00:02",
	}
	extSib2 := &Node{
		Name: "ext-sib-2", LinkName: "ext-sib-2", Link: "ss://s2",
		LandingIP: "203.0.113.20", QualityStatus: QualityStatusSuccess,
		PurityScore: 70, PurityTier: PurityTierC, PurityDetail: `{"score":70,"tier":"C"}`,
		QualityCheckAt: "2026-12-01 00:00:00",
	}
	batchOnlyNode := &Node{
		Name: "batch-only", LinkName: "batch-only", Link: "ss://bo",
		LandingIP: "203.0.113.30", QualityStatus: QualityStatusSuccess,
		PurityScore: 10, PurityTier: PurityTierS, PurityDetail: `{"score":10,"tier":"S"}`,
		QualityCheckAt: "2026-12-26 00:00:03",
	}
	unrelated := &Node{
		Name: "unrelated", LinkName: "unrelated", Link: "ss://u1",
		LandingIP: "198.51.100.99", QualityStatus: QualityStatusSuccess,
		PurityScore: 14, PurityTier: PurityTierA, PurityDetail: `{"score":14,"tier":"A"}`,
		QualityCheckAt: "2026-12-05 00:00:00",
	}

	for _, n := range []*Node{batchNode1, extSib1A, extSib1B, extFailedSib, batchNode2, extSib2, batchOnlyNode, unrelated} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	// 1. 仅存在已被排除的批次内节点时：返回 (0, nil) 且零写事务、零订阅渲染版本递增
	vBeforeZero := cache.GetSubscriptionRenderVersion()
	updatedZero, err := BatchPropagateLandingIPPurity(
		map[string]LandingIPPuritySummary{
			"203.0.113.30": {Score: 10, Tier: PurityTierS, DetailJSON: `{"score":10,"tier":"S","v":2}`},
		},
		map[int]struct{}{batchOnlyNode.ID: {}},
	)
	if err != nil {
		t.Fatalf("BatchPropagateLandingIPPurity zero-external failed: %v", err)
	}
	if updatedZero != 0 {
		t.Fatalf("expected 0 external siblings updated, got %d", updatedZero)
	}
	if cache.GetSubscriptionRenderVersion() != vBeforeZero {
		t.Fatalf("expected no SubscriptionRenderVersion bump when 0 external siblings updated")
	}
	if cachedBatchOnly, ok := GetNodeByID(batchOnlyNode.ID); !ok || cachedBatchOnly.QualityCheckAt != "2026-12-26 00:00:03" || cachedBatchOnly.PurityDetail != `{"score":10,"tier":"S"}` {
		t.Fatalf("excluded batchOnlyNode must stay untouched, got %+v", cachedBatchOnly)
	}

	// 2. 跨多个落地 IP 批量更新真实外部兄弟节点（跳过批次内节点、失败状态节点与无关 IP 节点）
	vBefore := cache.GetSubscriptionRenderVersion()
	updatedCount, err := BatchPropagateLandingIPPurity(
		map[string]LandingIPPuritySummary{
			"203.0.113.10": {Score: 8, Tier: PurityTierS, DetailJSON: `{"score":8,"tier":"S","v":2}`},
			"203.0.113.20": {Score: 38, Tier: PurityTierB, DetailJSON: `{"score":38,"tier":"B","v":2}`},
		},
		map[int]struct{}{
			batchNode1.ID: {},
			batchNode2.ID: {},
		},
	)
	if err != nil {
		t.Fatalf("BatchPropagateLandingIPPurity failed: %v", err)
	}
	if updatedCount != 3 {
		t.Fatalf("updatedCount = %d, want 3 (extSib1A, extSib1B, extSib2)", updatedCount)
	}
	if cache.GetSubscriptionRenderVersion() <= vBefore {
		t.Fatalf("expected SubscriptionRenderVersion bumped after updating external siblings")
	}

	// 验证外部兄弟节点在缓存与 SQLite 数据库中均已同步更新
	for _, tc := range []struct {
		id     int
		score  int
		tier   string
		detail string
	}{
		{extSib1A.ID, 8, PurityTierS, `{"score":8,"tier":"S","v":2}`},
		{extSib1B.ID, 8, PurityTierS, `{"score":8,"tier":"S","v":2}`},
		{extSib2.ID, 38, PurityTierB, `{"score":38,"tier":"B","v":2}`},
	} {
		cached, ok := GetNodeByID(tc.id)
		if !ok || cached.PurityScore != tc.score || cached.PurityTier != tc.tier || cached.PurityDetail != tc.detail || cached.QualityCheckAt == "2026-12-01 00:00:00" {
			t.Fatalf("cache mismatch for external sibling %d: %+v", tc.id, cached)
		}
		var dbNode Node
		if err := db.First(&dbNode, tc.id).Error; err != nil {
			t.Fatalf("db query sibling %d: %v", tc.id, err)
		}
		if dbNode.PurityScore != tc.score || dbNode.PurityTier != tc.tier || dbNode.PurityDetail != tc.detail || dbNode.QualityCheckAt == "2026-12-01 00:00:00" {
			t.Fatalf("DB mismatch for external sibling %d: %+v", tc.id, dbNode)
		}
	}

	// 验证批次内节点、failed 节点与无关节点未被改写
	if b1, ok := GetNodeByID(batchNode1.ID); !ok || b1.QualityCheckAt != "2026-12-26 00:00:01" || b1.PurityDetail != `{"score":8,"tier":"S"}` {
		t.Fatalf("excluded batchNode1 should NOT be rewritten, got %+v", b1)
	}
	if b2, ok := GetNodeByID(batchNode2.ID); !ok || b2.QualityCheckAt != "2026-12-26 00:00:02" || b2.PurityDetail != `{"score":38,"tier":"B"}` {
		t.Fatalf("excluded batchNode2 should NOT be rewritten, got %+v", b2)
	}
	if fSib, ok := GetNodeByID(extFailedSib.ID); !ok || fSib.PurityTier != "" || fSib.PurityScore != -1 {
		t.Fatalf("failed sibling should NOT be updated, got %+v", fSib)
	}
	if uNode, ok := GetNodeByID(unrelated.ID); !ok || uNode.PurityTier != PurityTierA || uNode.PurityScore != 14 || uNode.QualityCheckAt != "2026-12-05 00:00:00" {
		t.Fatalf("unrelated node should NOT be touched, got %+v", uNode)
	}
}
