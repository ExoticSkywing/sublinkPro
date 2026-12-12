package models

import (
	"testing"
	"time"
	"unsafe"

	"sublink/cache"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/utils"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupScriptAndVersionTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "script_sync_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(
		&Script{},
		&Node{},
		&Subcription{},
		&SubcriptionNode{},
		&SubcriptionGroup{},
		&SubcriptionAirport{},
		&SubcriptionScript{},
		&SubLogs{},
		&SubscriptionShare{},
		&SubscriptionChainRule{},
		&Airport{},
		&GroupAirportSort{},
		&DecoyRule{},
		&Template{},
		&Host{},
		&CountryRule{},
	); err != nil {
		t.Fatalf("auto migrate test tables: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	scriptCache.LoadAll(nil)
	nodeCache.LoadAll(nil)
	subcriptionCache.LoadAll(nil)
	airportCache.LoadAll(nil)
	templateCache.LoadAll(nil)
	hostCache.LoadAll(nil)
	countryRuleCache.LoadAll(nil)
	ResetDecoyRulesCache()

	t.Cleanup(func() {
		WaitForPendingDecoyHits()
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		scriptCache.LoadAll(nil)
		nodeCache.LoadAll(nil)
		subcriptionCache.LoadAll(nil)
		airportCache.LoadAll(nil)
		templateCache.LoadAll(nil)
		hostCache.LoadAll(nil)
		countryRuleCache.LoadAll(nil)
		ResetDecoyRulesCache()
		testutil.CloseDB(t, db)
	})

	return db
}

func TestScriptMigration0044PreservesExistingScriptsAndIsIdempotent(t *testing.T) {
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "script_migration_0044_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	scriptCache.LoadAll(nil)
	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		scriptCache.LoadAll(nil)
		testutil.CloseDB(t, db)
	})

	// 模拟老版本 scripts 表（不含 0044 新增的 6 个远程同步字段）
	if err := db.Exec(`
		CREATE TABLE scripts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			version TEXT DEFAULT '0.0.0',
			content TEXT NOT NULL,
			created_at DATETIME,
			updated_at DATETIME
		)
	`).Error; err != nil {
		t.Fatalf("create legacy scripts table: %v", err)
	}
	legacyContent := "function subMod(input, clientType) { return input; }"
	if err := db.Exec(`
		INSERT INTO scripts (name, version, content, created_at, updated_at)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, "legacy-script", "1.2.3", legacyContent).Error; err != nil {
		t.Fatalf("seed legacy script: %v", err)
	}

	// 连续运行两次验证幂等性
	if err := migrateScriptRemoteSyncFields(db); err != nil {
		t.Fatalf("first 0044 migration failed: %v", err)
	}
	if err := migrateScriptRemoteSyncFields(db); err != nil {
		t.Fatalf("second (idempotent) 0044 migration failed: %v", err)
	}

	for _, col := range []string{"source_url", "use_proxy", "proxy_link", "last_sync_at", "last_sync_status", "last_sync_error"} {
		if !db.Migrator().HasColumn(&Script{}, col) {
			t.Fatalf("expected column scripts.%s after 0044 migration", col)
		}
	}

	var rows []Script
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("query migrated scripts: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 preserved script, got %d", len(rows))
	}
	got := rows[0]
	if got.Name != "legacy-script" || got.Version != "1.2.3" || got.Content != legacyContent {
		t.Fatalf("legacy script content altered: %+v", got)
	}
	if got.SourceURL != "" || got.UseProxy || got.ProxyLink != "" || got.LastSyncAt != nil || got.LastSyncStatus != "" || got.LastSyncError != "" {
		t.Fatalf("unexpected default sync fields on legacy script: %+v", got)
	}
}

func TestScriptCRUDAndRemoteSyncFieldsClearable(t *testing.T) {
	setupScriptAndVersionTestDB(t)

	syncTime := time.Now().UTC().Truncate(time.Second)
	s := &Script{
		Name:           "remote-submod",
		Version:        "1.0.0",
		Content:        "function subMod(i) { return i; }",
		SourceURL:      "https://example.com/script.js",
		UseProxy:       true,
		ProxyLink:      "ss://proxy@example.com:8388#p",
		LastSyncAt:     &syncTime,
		LastSyncStatus: "success",
		LastSyncError:  "",
	}

	v0 := cache.GetSubscriptionRenderVersion()
	if err := s.Add(); err != nil {
		t.Fatalf("Script.Add failed: %v", err)
	}
	v1 := cache.GetSubscriptionRenderVersion()
	if v1 <= v0 {
		t.Fatalf("Script.Add did not bump render version")
	}

	// 同步失败时必须保留旧 Content 且不触发渲染版本递增
	errTime := syncTime.Add(time.Minute)
	if err := s.UpdateSyncResult("", false, errTime, "error", "timeout"); err != nil {
		t.Fatalf("UpdateSyncResult(error) failed: %v", err)
	}
	if cache.GetSubscriptionRenderVersion() != v1 {
		t.Fatalf("failed sync without content change should not bump render version")
	}
	loaded, err := GetScriptByID(s.ID)
	if err != nil {
		t.Fatalf("GetScriptByID failed: %v", err)
	}
	if loaded.Content != "function subMod(i) { return i; }" || loaded.LastSyncStatus != "error" || loaded.LastSyncError != "timeout" {
		t.Fatalf("failed sync altered content or status unexpectedly: %+v", loaded)
	}

	// 同步成功时更新 Content 并清空 LastSyncError、递增渲染版本
	okTime := errTime.Add(time.Minute)
	newContent := "function subMod(i) { return i + '\\n#synced'; }"
	if err := s.UpdateSyncResult(newContent, true, okTime, "success", ""); err != nil {
		t.Fatalf("UpdateSyncResult(success) failed: %v", err)
	}
	v2 := cache.GetSubscriptionRenderVersion()
	if v2 <= v1 {
		t.Fatalf("UpdateSyncResult(success) did not bump render version")
	}
	if s.Content != newContent || s.LastSyncStatus != "success" || s.LastSyncError != "" {
		t.Fatalf("unexpected script after success sync: %+v", s)
	}

	// 显式清空全部远程同步字段（测试 Update 支持写回零值/nil）
	s.SourceURL = ""
	s.UseProxy = false
	s.ProxyLink = ""
	s.LastSyncAt = nil
	s.LastSyncStatus = ""
	s.LastSyncError = ""
	if err := s.Update(); err != nil {
		t.Fatalf("Script.Update(clear) failed: %v", err)
	}
	v3 := cache.GetSubscriptionRenderVersion()
	if v3 <= v2 {
		t.Fatalf("Script.Update did not bump render version")
	}

	var fromDB Script
	if err := database.DB.First(&fromDB, s.ID).Error; err != nil {
		t.Fatalf("reload from DB: %v", err)
	}
	if fromDB.SourceURL != "" || fromDB.UseProxy || fromDB.ProxyLink != "" || fromDB.LastSyncAt != nil || fromDB.LastSyncStatus != "" || fromDB.LastSyncError != "" {
		t.Fatalf("zero-value clear did not persist to DB: %+v", fromDB)
	}

	if err := s.Del(); err != nil {
		t.Fatalf("Script.Del failed: %v", err)
	}
	if cache.GetSubscriptionRenderVersion() <= v3 {
		t.Fatalf("Script.Del did not bump render version")
	}
}

func TestApplyNodeFilterScriptsZeroMarshalFastPathAndWarnings(t *testing.T) {
	t.Cleanup(utils.ResetScriptCompileCacheForTest)

	nodes := []Node{
		{
			ID:         11,
			Name:       "hk-node",
			LinkName:   "hk-node",
			NameMode:   NodeNameModeLink,
			Link:       "ss://YWVzLTEyOC1nY206cGFzcw==@example.com:8388#hk-node",
			ClashExtra: "{udp: true}\n",
			LinkHash:   "h11",
		},
		{
			ID:       12,
			Name:     "jp-node",
			LinkName: "jp-node",
			NameMode: NodeNameModeLink,
			Link:     "ss://YWVzLTEyOC1nY206cGFzcw==@jp.example.com:8388#jp-node",
			LinkHash: "h12",
		},
	}
	sub := &Subcription{Name: "fastpath-sub"}

	t.Run("subMod only skips json.Marshal and returns original slice", func(t *testing.T) {
		scripts := []ScriptWithSort{
			{Script: Script{ID: 1, Name: "only-submod", Content: "// note: filterNode is optional\nfunction subMod(input) { return input; }"}},
		}
		got, warnings := sub.ApplyNodeFilterScriptsWithWarnings(nodes, scripts, "clash")
		if len(warnings) != 0 {
			t.Fatalf("expected 0 warnings, got %v", warnings)
		}
		if len(got) != len(nodes) || unsafe.SliceData(got) != unsafe.SliceData(nodes) {
			t.Fatalf("expected zero-copy fast path returning original slice backing array")
		}
	})

	t.Run("syntax error reports warning and skips VM", func(t *testing.T) {
		scripts := []ScriptWithSort{
			{Script: Script{ID: 2, Name: "broken-js", Content: "function filterNode( {"}},
		}
		got, warnings := sub.ApplyNodeFilterScriptsWithWarnings(nodes, scripts, "preview")
		if len(warnings) != 1 {
			t.Fatalf("expected 1 syntax warning, got %v", warnings)
		}
		if len(got) != len(nodes) || unsafe.SliceData(got) != unsafe.SliceData(nodes) {
			t.Fatalf("expected original nodes preserved on syntax error")
		}
	})

	t.Run("undefined return preserves nodes and reports warning", func(t *testing.T) {
		scripts := []ScriptWithSort{
			{Script: Script{ID: 3, Name: "bad-return", Content: "function filterNode(nodes) { /* forgot return */ }"}},
		}
		got, warnings := sub.ApplyNodeFilterScriptsWithWarnings(nodes, scripts, "preview")
		if len(warnings) != 1 {
			t.Fatalf("expected 1 execution warning, got %v", warnings)
		}
		if len(got) != 2 || got[0].ClashExtra != "{udp: true}\n" {
			t.Fatalf("expected original nodes preserved, got %+v", got)
		}
	})
}

func TestModelWritesBumpSubscriptionRenderVersion(t *testing.T) {
	setupScriptAndVersionTestDB(t)

	assertBumps := func(label string, fn func() error) {
		t.Helper()
		before := cache.GetSubscriptionRenderVersion()
		if err := fn(); err != nil {
			t.Fatalf("%s failed: %v", label, err)
		}
		if after := cache.GetSubscriptionRenderVersion(); after <= before {
			t.Fatalf("%s did not bump render version (before=%d after=%d)", label, before, after)
		}
	}

	node := &Node{Name: "n1", LinkName: "n1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@1.2.3.4:8388#n1", Group: "g1", Source: "manual"}
	assertBumps("Node.Add", node.Add)
	node.Group = "g2"
	assertBumps("Node.Update", node.Update)

	sub := &Subcription{Name: "sub1", Config: `{}`}
	assertBumps("Subcription.Add", sub.Add)
	sub.DelayTime = 300
	assertBumps("Subcription.Update", sub.Update)
	assertBumps("Subcription.UpdateGroups", func() error { return sub.UpdateGroups([]string{"g2"}) })

	airport := &Airport{Name: "ap1", URL: "https://ap.example.com/sub", Enabled: true}
	assertBumps("Airport.Add", airport.Add)
	airport.Remark = "updated"
	assertBumps("Airport.Update", func() error { return airport.Update() })
	assertBumps("Airport.UpdateUsageInfo", func() error { return airport.UpdateUsageInfo(10, 20, 100, 0) })

	decoy := &DecoyRule{
		Name:         "decoy1",
		Enabled:      true,
		Priority:     10,
		ScopeType:    DecoyScopeAll,
		MatchType:    DecoyMatchIPCIDR,
		IPList:       "203.0.113.10",
		TargetType:   DecoyTargetGroups,
		TargetGroups: []string{"g2"},
	}
	assertBumps("DecoyRule.Create", decoy.Create)
	vBeforeHit := cache.GetSubscriptionRenderVersion()
	decoy.RecordHit()
	if cache.GetSubscriptionRenderVersion() != vBeforeHit {
		t.Fatalf("DecoyRule.RecordHit should NOT bump render version on hot request path")
	}
	decoy.Remark = "changed"
	assertBumps("DecoyRule.Update", decoy.Update)
	assertBumps("DecoyRule.Delete", decoy.Delete)

	tmpl := &Template{Name: "clash-test.yaml", Category: "clash"}
	assertBumps("Template.Add", tmpl.Add)
	tmpl.EnableIncludeAll = true
	assertBumps("Template.Update", tmpl.Update)
	assertBumps("Template.Delete", tmpl.Delete)

	host := &Host{Hostname: "api.example.com", IP: "1.1.1.1"}
	assertBumps("Host.Add", host.Add)
	host.IP = "1.0.0.1"
	assertBumps("Host.Update", host.Update)
	assertBumps("Host.Delete", host.Delete)

	cr := &CountryRule{CountryCode: "ZZ", CountryName: "测试国", Pattern: "(?i)ZZ", Enabled: true, Priority: 1}
	assertBumps("CountryRule.Add", cr.Add)
	cr.CountryName = "测试国2"
	assertBumps("CountryRule.Update", cr.Update)
	assertBumps("CountryRule.Delete", cr.Delete)

	assertBumps("Airport.Del", airport.Del)
	assertBumps("Subcription.Del", sub.Del)
	assertBumps("Node.Del", node.Del)
}
