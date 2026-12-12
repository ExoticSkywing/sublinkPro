package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"sublink/cache"
	"sublink/database"
	"sublink/internal/testutil"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func resetTemplateCacheForTest() {
	templateCache = cache.NewMapCache(func(t Template) int { return t.ID })
	templateCache.AddIndex("name", func(t Template) string { return t.Name })
}

func setupTemplateTestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "template_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&Template{}); err != nil {
		t.Fatalf("auto migrate templates: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	resetTemplateCacheForTest()

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		resetTemplateCacheForTest()
		testutil.CloseDB(t, db)
	})
}

func TestInferTemplateCategory(t *testing.T) {
	tests := map[string]string{
		"clash.yaml": "clash",
		"surge.conf": "surge",
		"SURGE.CONF": "surge",
		"rules.txt":  "clash",
	}

	for fileName, want := range tests {
		if got := InferTemplateCategory(fileName); got != want {
			t.Fatalf("InferTemplateCategory(%q)=%q, want %q", fileName, got, want)
		}
	}
}

func TestMigrateTemplatesFromFilesCreatesExpectedCategories(t *testing.T) {
	setupTemplateTestDB(t)

	templateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(templateDir, "clash.yaml"), []byte("proxies: []\n"), 0600); err != nil {
		t.Fatalf("write clash template: %v", err)
	}
	if err := os.WriteFile(filepath.Join(templateDir, "surge.conf"), []byte("[General]\n"), 0600); err != nil {
		t.Fatalf("write surge template: %v", err)
	}

	if err := MigrateTemplatesFromFiles(templateDir); err != nil {
		t.Fatalf("migrate templates: %v", err)
	}

	var templates []Template
	if err := database.DB.Order("name asc").Find(&templates).Error; err != nil {
		t.Fatalf("query templates: %v", err)
	}
	if len(templates) != 2 {
		t.Fatalf("expected 2 templates, got %d", len(templates))
	}

	got := map[string]string{}
	for _, tmpl := range templates {
		got[tmpl.Name] = tmpl.Category
	}
	if got["clash.yaml"] != "clash" {
		t.Fatalf("expected clash.yaml category clash, got %q", got["clash.yaml"])
	}
	if got["surge.conf"] != "surge" {
		t.Fatalf("expected surge.conf category surge, got %q", got["surge.conf"])
	}
}

func TestMigrateTemplatesFromFilesRepairsInvalidCategory(t *testing.T) {
	setupTemplateTestDB(t)

	templateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(templateDir, "surge.conf"), []byte("[General]\n"), 0600); err != nil {
		t.Fatalf("write surge template: %v", err)
	}

	existing := Template{
		Name:     "surge.conf",
		Category: "unknown",
	}
	if err := database.DB.Create(&existing).Error; err != nil {
		t.Fatalf("create existing template: %v", err)
	}

	if err := MigrateTemplatesFromFiles(templateDir); err != nil {
		t.Fatalf("migrate templates: %v", err)
	}

	var repaired Template
	if err := database.DB.Where("name = ?", "surge.conf").First(&repaired).Error; err != nil {
		t.Fatalf("query repaired template: %v", err)
	}
	if repaired.Category != "surge" {
		t.Fatalf("expected repaired category surge, got %q", repaired.Category)
	}
}

func TestTemplateSyncRuleBasePersistenceAndCache(t *testing.T) {
	setupTemplateTestDB(t)

	tmpl := Template{
		Name:             "paraspace.yaml",
		Category:         "clash",
		RuleSource:       "https://example.com/clash.ini",
		EnableIncludeAll: true,
		SyncRuleBase:     true,
	}
	if err := tmpl.Add(); err != nil {
		t.Fatalf("add template: %v", err)
	}

	rawJSON, err := json.Marshal(tmpl)
	if err != nil {
		t.Fatalf("marshal template: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		t.Fatalf("unmarshal template json: %v", err)
	}
	if got, ok := payload["syncRuleBase"].(bool); !ok || !got {
		t.Fatalf("expected json syncRuleBase=true, got %#v (ok=%v)", payload["syncRuleBase"], ok)
	}

	var byID Template
	if err := byID.FindByID(tmpl.ID); err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if !byID.SyncRuleBase {
		t.Fatalf("expected cached FindByID SyncRuleBase=true")
	}

	var byName Template
	if err := byName.FindByName(tmpl.Name); err != nil {
		t.Fatalf("FindByName: %v", err)
	}
	if !byName.SyncRuleBase {
		t.Fatalf("expected cached FindByName SyncRuleBase=true")
	}

	list, err := (&Template{}).List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || !list[0].SyncRuleBase {
		t.Fatalf("expected List to preserve SyncRuleBase=true, got %+v", list)
	}

	// 验证重载缓存（模拟容器重启）后依然保持 true
	resetTemplateCacheForTest()
	if err := InitTemplateCache(); err != nil {
		t.Fatalf("InitTemplateCache: %v", err)
	}
	var afterReload Template
	if err := afterReload.FindByName(tmpl.Name); err != nil {
		t.Fatalf("FindByName after reload: %v", err)
	}
	if !afterReload.SyncRuleBase {
		t.Fatalf("expected SyncRuleBase=true after cache reload")
	}

	// 验证关闭开关（true -> false 零值回写）同时落库并刷新缓存
	afterReload.SyncRuleBase = false
	if err := afterReload.Update(); err != nil {
		t.Fatalf("Update to false: %v", err)
	}

	var cachedFalse Template
	if err := cachedFalse.FindByID(tmpl.ID); err != nil {
		t.Fatalf("FindByID after false update: %v", err)
	}
	if cachedFalse.SyncRuleBase {
		t.Fatalf("expected cached SyncRuleBase=false after update")
	}

	var dbFalse Template
	if err := database.DB.First(&dbFalse, tmpl.ID).Error; err != nil {
		t.Fatalf("db query after false update: %v", err)
	}
	if dbFalse.SyncRuleBase {
		t.Fatalf("expected db SyncRuleBase=false after update")
	}

	// 再次开启开关（false -> true）
	dbFalse.SyncRuleBase = true
	if err := dbFalse.Update(); err != nil {
		t.Fatalf("Update back to true: %v", err)
	}
	resetTemplateCacheForTest()
	var afterToggleBack Template
	if err := afterToggleBack.FindByName(tmpl.Name); err != nil {
		t.Fatalf("FindByName cache-miss after toggle back: %v", err)
	}
	if !afterToggleBack.SyncRuleBase {
		t.Fatalf("expected SyncRuleBase=true after toggling back")
	}
}

func TestMigration0046AddTemplateSyncRuleBaseIdempotent(t *testing.T) {
	if err := migrateTemplateSyncRuleBase(nil); err != nil {
		t.Fatalf("migrateTemplateSyncRuleBase(nil) should be no-op, got %v", err)
	}

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "migration_0046_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { testutil.CloseDB(t, db) })

	// 模拟老版本 templates 表结构（不含 sync_rule_base 列）
	if err := db.Exec(`
		CREATE TABLE templates (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name VARCHAR(191) UNIQUE,
			category TEXT DEFAULT 'clash',
			rule_source TEXT,
			use_proxy NUMERIC DEFAULT false,
			proxy_link TEXT,
			enable_include_all NUMERIC DEFAULT false,
			created_at DATETIME,
			updated_at DATETIME
		)
	`).Error; err != nil {
		t.Fatalf("create legacy templates table: %v", err)
	}
	if err := db.Exec(`
		INSERT INTO templates (name, category, rule_source, use_proxy, proxy_link, enable_include_all)
		VALUES
			('legacy_a.yaml', 'clash', 'https://example.com/a.ini', 0, '', 1),
			('legacy_b.yaml', 'clash', '', 0, '', 0)
	`).Error; err != nil {
		t.Fatalf("insert legacy templates: %v", err)
	}

	if db.Migrator().HasColumn(&Template{}, "sync_rule_base") {
		t.Fatalf("legacy schema should not have sync_rule_base before migration")
	}

	// 首次迁移：补列并回填 NULL -> false
	if err := migrateTemplateSyncRuleBase(db); err != nil {
		t.Fatalf("first 0046 migration failed: %v", err)
	}
	if !db.Migrator().HasColumn(&Template{}, "sync_rule_base") {
		t.Fatalf("expected sync_rule_base column after 0046 migration")
	}

	var nullCount int64
	if err := db.Table("templates").Where("sync_rule_base IS NULL").Count(&nullCount).Error; err != nil {
		t.Fatalf("count null sync_rule_base: %v", err)
	}
	if nullCount != 0 {
		t.Fatalf("expected 0 NULL sync_rule_base rows after first migration, got %d", nullCount)
	}

	// 模拟已持久化开启行 + 一条异常 NULL 行，验证二次幂等迁移不覆盖 true 且回填 NULL
	if err := db.Table("templates").Where("name = ?", "legacy_a.yaml").UpdateColumn("sync_rule_base", true).Error; err != nil {
		t.Fatalf("set legacy_a sync_rule_base=true: %v", err)
	}
	if err := db.Exec(`UPDATE templates SET sync_rule_base = NULL WHERE name = 'legacy_b.yaml'`).Error; err != nil {
		t.Fatalf("set legacy_b sync_rule_base=NULL: %v", err)
	}

	if err := migrateTemplateSyncRuleBase(db); err != nil {
		t.Fatalf("second (idempotent) 0046 migration failed: %v", err)
	}

	if err := db.Table("templates").Where("sync_rule_base IS NULL").Count(&nullCount).Error; err != nil {
		t.Fatalf("recount null sync_rule_base: %v", err)
	}
	if nullCount != 0 {
		t.Fatalf("expected 0 NULL sync_rule_base rows after second migration, got %d", nullCount)
	}

	var rows []Template
	if err := db.Order("name asc").Find(&rows).Error; err != nil {
		t.Fatalf("query migrated templates: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 templates, got %d", len(rows))
	}
	if !rows[0].SyncRuleBase {
		t.Fatalf("expected legacy_a.yaml SyncRuleBase to remain true, got false")
	}
	if rows[1].SyncRuleBase {
		t.Fatalf("expected legacy_b.yaml SyncRuleBase to be backfilled false, got true")
	}
}

func TestMigration0047UpgradeDefaultQualityCheckURLIdempotent(t *testing.T) {
	if err := migrateDefaultQualityCheckURL(nil); err != nil {
		t.Fatalf("migrateDefaultQualityCheckURL(nil) should be no-op, got %v", err)
	}

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "migration_0047_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { testutil.CloseDB(t, db) })

	if err := db.AutoMigrate(&NodeCheckProfile{}); err != nil {
		t.Fatalf("auto migrate NodeCheckProfile: %v", err)
	}

	profiles := []NodeCheckProfile{
		{Name: "legacy-fallback", QualityCheckURL: "https://my.123169.xyz/v1/info"},
		{Name: "legacy-trimmed-case", QualityCheckURL: " HTTPS://MY.123169.XYZ/v1/info "},
		{Name: "custom-url", QualityCheckURL: "https://custom.example.com/v1/info"},
		{Name: "empty-url", QualityCheckURL: ""},
	}
	for i := range profiles {
		if err := db.Create(&profiles[i]).Error; err != nil {
			t.Fatalf("create profile %s: %v", profiles[i].Name, err)
		}
	}

	if err := migrateDefaultQualityCheckURL(db); err != nil {
		t.Fatalf("first 0047 migration failed: %v", err)
	}
	if err := migrateDefaultQualityCheckURL(db); err != nil {
		t.Fatalf("second (idempotent) 0047 migration failed: %v", err)
	}

	got := make(map[string]string)
	var rows []NodeCheckProfile
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("query profiles: %v", err)
	}
	for _, p := range rows {
		got[p.Name] = p.QualityCheckURL
	}

	const wantPrimary = "https://my.ippure.com/v1/info"
	if got["legacy-fallback"] != wantPrimary {
		t.Fatalf("legacy-fallback URL = %q, want %q", got["legacy-fallback"], wantPrimary)
	}
	if got["legacy-trimmed-case"] != wantPrimary {
		t.Fatalf("legacy-trimmed-case URL = %q, want %q", got["legacy-trimmed-case"], wantPrimary)
	}
	if got["custom-url"] != "https://custom.example.com/v1/info" {
		t.Fatalf("custom-url should stay untouched, got %q", got["custom-url"])
	}
	if got["empty-url"] != "" {
		t.Fatalf("empty-url should stay untouched, got %q", got["empty-url"])
	}
}
