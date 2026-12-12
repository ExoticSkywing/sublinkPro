package models

import (
	"encoding/json"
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
