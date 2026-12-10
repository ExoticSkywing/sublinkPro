package models

import (
	"strconv"
	"testing"

	"sublink/cache"
	"sublink/database"
	"sublink/internal/testutil"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func resetAirportCacheForTest() {
	airportCache = cache.NewMapCache(func(a Airport) int { return a.ID })
	airportCache.AddIndex("enabled", func(a Airport) string { return strconv.FormatBool(a.Enabled) })
	airportCache.AddIndex("name", func(a Airport) string { return a.Name })
}

func setupAirportTestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "airport_model_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&Airport{}, &SubcriptionAirport{}, &GroupAirportSort{}); err != nil {
		t.Fatalf("auto migrate airports: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	resetAirportCacheForTest()

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		resetAirportCacheForTest()
		testutil.CloseDB(t, db)
	})
}

func TestAirportDeleteCleansSubscriptionAirportRelations(t *testing.T) {
	setupAirportTestDB(t)

	airport := &Airport{
		Name:     "relation-cleanup-airport",
		URL:      "https://example.com/subscription",
		CronExpr: "0 */12 * * *",
		Enabled:  true,
	}
	if err := airport.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}
	if err := database.DB.Create(&SubcriptionAirport{SubcriptionID: 9, AirportID: airport.ID, Sort: 3}).Error; err != nil {
		t.Fatalf("add subscription airport relation: %v", err)
	}

	if err := airport.Del(); err != nil {
		t.Fatalf("delete airport: %v", err)
	}

	var count int64
	if err := database.DB.Model(&SubcriptionAirport{}).Where("airport_id = ?", airport.ID).Count(&count).Error; err != nil {
		t.Fatalf("count subscription airport relations: %v", err)
	}
	if count != 0 {
		t.Fatalf("subscription airport relation count = %d, want 0", count)
	}
}

func TestAirportUpdatePersistsUpdateAfterDetectSettings(t *testing.T) {
	setupAirportTestDB(t)

	airport := &Airport{
		Name:                         "机场A",
		URL:                          "https://example.com/subscription",
		CronExpr:                     "0 */12 * * *",
		Enabled:                      false,
		Group:                        "默认组",
		RequestHeaders:               AirportRequestHeaders{},
		UpdateAfterDetect:            true,
		UpdateAfterDetectProfileID:   7,
		UpdateAfterDetectChangedOnly: true,
	}

	if err := airport.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	airport.Name = "机场A-更新"
	airport.URL = "https://example.com/subscription-updated"
	airport.CronExpr = "0 */6 * * *"
	airport.Group = "更新组"
	airport.UpdateAfterDetect = false
	airport.UpdateAfterDetectProfileID = 0
	airport.UpdateAfterDetectChangedOnly = false

	if err := airport.Update(); err != nil {
		t.Fatalf("update airport: %v", err)
	}

	var stored Airport
	if err := database.DB.First(&stored, airport.ID).Error; err != nil {
		t.Fatalf("reload airport: %v", err)
	}

	if stored.UpdateAfterDetect {
		t.Fatal("expected update_after_detect to persist false after update")
	}
	if stored.UpdateAfterDetectProfileID != 0 {
		t.Fatalf("expected update_after_detect_profile_id = 0 after update, got %d", stored.UpdateAfterDetectProfileID)
	}
	if stored.UpdateAfterDetectChangedOnly {
		t.Fatal("expected update_after_detect_changed_only to persist false after update")
	}
}

func TestAirportBackfillCountryImpliesAutoFillCountryOnSave(t *testing.T) {
	setupAirportTestDB(t)

	airport := &Airport{
		Name:                    "回填机场",
		URL:                     "https://example.com/subscription",
		CronExpr:                "0 */12 * * *",
		BackfillExistingCountry: true,
		AutoFillCountry:         false,
	}
	if err := airport.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	var stored Airport
	if err := database.DB.First(&stored, airport.ID).Error; err != nil {
		t.Fatalf("reload airport after add: %v", err)
	}
	if !stored.AutoFillCountry {
		t.Fatal("expected auto_fill_country to be true when backfill_existing_country is true after add")
	}

	stored.AutoFillCountry = false
	stored.BackfillExistingCountry = true
	if err := stored.Update(); err != nil {
		t.Fatalf("update airport: %v", err)
	}

	var updated Airport
	if err := database.DB.First(&updated, airport.ID).Error; err != nil {
		t.Fatalf("reload airport after update: %v", err)
	}
	if !updated.AutoFillCountry {
		t.Fatal("expected auto_fill_country to be true when backfill_existing_country is true after update")
	}
}

func TestAirportUpdatePersistsNodeFilterSummary(t *testing.T) {
	setupAirportTestDB(t)

	airport := &Airport{
		Name:     "过滤报告机场",
		URL:      "https://example.com/filter-report",
		CronExpr: "0 */12 * * *",
	}
	if err := airport.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	airport.NodeFilterSummary = `{"total":12,"retained":8,"filtered":4,"globalFiltered":3,"airportFiltered":1,"nodes":[{"name":"节点A","stage":"global","reason":"name_blacklist"}]}`
	if err := airport.Update(); err != nil {
		t.Fatalf("update airport with filter summary: %v", err)
	}

	var stored Airport
	if err := database.DB.First(&stored, airport.ID).Error; err != nil {
		t.Fatalf("reload airport: %v", err)
	}
	if stored.NodeFilterSummary != airport.NodeFilterSummary {
		t.Fatalf("node filter summary was not persisted: got %q, want %q", stored.NodeFilterSummary, airport.NodeFilterSummary)
	}
}

func TestAirportPriorityMigrationDefaultsExistingRowsToZero(t *testing.T) {
	db := testutil.OpenMemoryDB(t, "airport_priority_migration")
	t.Cleanup(func() { testutil.CloseDB(t, db) })
	if err := db.Exec("CREATE TABLE airports (id integer PRIMARY KEY AUTOINCREMENT, name text)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO airports (name) VALUES (?), (?)", "First", "Second").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&Airport{}); err != nil {
		t.Fatal(err)
	}

	var count int64
	if err := db.Model(&Airport{}).Where("priority = ?", 0).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("existing airports with priority 0 = %d, want 2", count)
	}
}

func TestAirportPrioritySortAndOptionalUpdate(t *testing.T) {
	setupAirportTestDB(t)

	low := &Airport{Name: "low", URL: "https://example.com/low", CronExpr: "0 */12 * * *", Priority: 1}
	high := &Airport{Name: "high", URL: "https://example.com/high", CronExpr: "0 */12 * * *", Priority: 20}
	mid := &Airport{Name: "mid", URL: "https://example.com/mid", CronExpr: "0 */12 * * *", Priority: 1}
	for _, ap := range []*Airport{low, high, mid} {
		if err := ap.Add(); err != nil {
			t.Fatalf("add %s: %v", ap.Name, err)
		}
	}

	list, err := (&Airport{}).List()
	if err != nil {
		t.Fatalf("list airports: %v", err)
	}
	if len(list) != 3 || list[0].ID != high.ID || list[1].ID != low.ID || list[2].ID != mid.ID {
		t.Fatalf("unexpected priority sort order: %+v", list)
	}

	// 未传 priority (nil) 时保留原排序值
	high.Name = "high-renamed"
	if err := high.Update(nil); err != nil {
		t.Fatalf("update without priority: %v", err)
	}
	reloaded, err := GetAirportByID(high.ID)
	if err != nil || reloaded.Priority != 20 {
		t.Fatalf("expected priority 20 preserved, got %+v err=%v", reloaded, err)
	}

	// 显式传 0 可重置排序值
	zero := int32(0)
	if err := high.Update(&zero); err != nil {
		t.Fatalf("update priority to 0: %v", err)
	}
	reloadedZero, err := GetAirportByID(high.ID)
	if err != nil || reloadedZero.Priority != 0 {
		t.Fatalf("expected priority reset to 0, got %+v err=%v", reloadedZero, err)
	}
}
