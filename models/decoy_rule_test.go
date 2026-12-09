package models

import (
	"encoding/json"
	"testing"

	"sublink/database"
	"sublink/internal/testutil"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupDecoyModelTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "decoy_rule_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&DecoyRule{}, &SubLogs{}, &SubscriptionShare{}); err != nil {
		t.Fatalf("auto migrate test tables: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	ResetDecoyRulesCache()
	resetSubLogsCacheForTest()
	resetSubscriptionShareCacheForTest()

	t.Cleanup(func() {
		WaitForPendingDecoyHits()
		WaitForPendingAccessRecords()
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		ResetDecoyRulesCache()
		resetSubLogsCacheForTest()
		resetSubscriptionShareCacheForTest()
		testutil.CloseDB(t, db)
	})

	return db
}

func TestDecoyMigrationZeroDataLossOnLegacySubLogs(t *testing.T) {
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "decoy_migration_test")), &gorm.Config{})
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

	// 模拟老版本生产库：已有 sub_logs 表但尚无 decoy_rule_id / decoy_label 列，且含历史访问数据
	if err := db.Exec(`
		CREATE TABLE sub_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			ip TEXT,
			date TEXT,
			addr TEXT,
			count INTEGER,
			subcription_id INTEGER,
			share_id INTEGER,
			ua TEXT,
			client TEXT
		)
	`).Error; err != nil {
		t.Fatalf("create legacy sub_logs table: %v", err)
	}
	if err := db.Exec(`
		INSERT INTO sub_logs (ip, date, addr, count, subcription_id, share_id, ua, client)
		VALUES ('203.0.113.9', '2026-12-09 08:00:00', '🇺🇸美国', 12, 1, 2, 'clash.meta', 'Clash')
	`).Error; err != nil {
		t.Fatalf("insert legacy sub_logs row: %v", err)
	}

	// 执行与 0041_add_decoy_rules_and_sub_logs_columns 一致的迁移步骤
	if err := db.AutoMigrate(&DecoyRule{}); err != nil {
		t.Fatalf("migrate decoy_rules: %v", err)
	}
	if !db.Migrator().HasColumn(&SubLogs{}, "decoy_rule_id") {
		if err := db.Migrator().AddColumn(&SubLogs{}, "decoy_rule_id"); err != nil {
			t.Fatalf("add decoy_rule_id column: %v", err)
		}
	}
	if !db.Migrator().HasColumn(&SubLogs{}, "decoy_label") {
		if err := db.Migrator().AddColumn(&SubLogs{}, "decoy_label"); err != nil {
			t.Fatalf("add decoy_label column: %v", err)
		}
	}

	if !db.Migrator().HasTable(&DecoyRule{}) {
		t.Fatalf("expected decoy_rules table to exist after migration")
	}

	var stored SubLogs
	if err := db.Where("ip = ?", "203.0.113.9").First(&stored).Error; err != nil {
		t.Fatalf("load migrated legacy sub_logs row: %v", err)
	}
	if stored.Count != 12 || stored.SubcriptionID != 1 || stored.ShareID != 2 || stored.UA != "clash.meta" {
		t.Fatalf("legacy sub_logs row corrupted after migration: %+v", stored)
	}
	if stored.DecoyRuleID != 0 || stored.DecoyLabel != "" {
		t.Fatalf("expected default decoy columns on legacy row, got ruleID=%d label=%q", stored.DecoyRuleID, stored.DecoyLabel)
	}
}

func TestDecoyRuleCRUDCacheZeroValuesAndJSONContract(t *testing.T) {
	setupDecoyModelTestDB(t)

	rule := &DecoyRule{
		Name:                "爬虫精确拦截",
		Enabled:             false, // 显式 false 不应被 GORM 默认值覆盖为 true
		Priority:            0,     // 显式 0 不应被覆盖为 100
		ScopeType:           DecoyScopeAll,
		MatchType:           DecoyMatchIPCIDR,
		IPList:              "::ffff:203.0.113.5, 203.0.113.5, 198.51.100.7/24",
		NonChinaOnly:        false,
		TargetType:          DecoyTargetGroups,
		TargetGroups:        []string{"蜜罐池", " 备用池 ", "蜜罐池"},
		UpdateIntervalHours: 0, // 显式 0 不应被覆盖为 72
		Remark:              "test remark",
	}
	if err := rule.Create(); err != nil {
		t.Fatalf("create rule: %v", err)
	}
	if rule.ID <= 0 {
		t.Fatalf("expected auto-assigned rule ID, got %d", rule.ID)
	}
	if rule.Enabled {
		t.Fatalf("expected Enabled=false to be preserved on Create")
	}
	if rule.Priority != 0 {
		t.Fatalf("expected Priority=0 to be preserved on Create, got %d", rule.Priority)
	}
	if rule.UpdateIntervalHours != 0 {
		t.Fatalf("expected UpdateIntervalHours=0 to be preserved on Create, got %d", rule.UpdateIntervalHours)
	}
	if rule.IPList != "203.0.113.5\n198.51.100.0/24" {
		t.Fatalf("unexpected normalized IPList: %q", rule.IPList)
	}
	if len(rule.TargetGroups) != 2 || rule.TargetGroups[0] != "蜜罐池" || rule.TargetGroups[1] != "备用池" {
		t.Fatalf("unexpected TargetGroups: %v", rule.TargetGroups)
	}

	// 验证 JSON 字段严格符合 camelCase 契约
	rawJSON, err := json.Marshal(rule)
	if err != nil {
		t.Fatalf("marshal rule: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(rawJSON, &obj); err != nil {
		t.Fatalf("unmarshal rule json: %v", err)
	}
	for _, key := range []string{
		"id", "name", "enabled", "priority", "scopeType", "subscriptionId", "shareId",
		"matchType", "ipList", "excludeIpList", "nonChinaOnly", "bareUAs", "minHitCount", "targetType",
		"targetGroups", "targetSubscriptionId", "updateIntervalHours", "hitCount",
		"lastHitAt", "remark", "createdAt", "updatedAt",
	} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("missing expected JSON field %q in %s", key, string(rawJSON))
		}
	}

	// 异步记录命中
	rule.RecordHitAsync()
	rule.RecordHitAsync()
	WaitForPendingDecoyHits()

	got, err := GetDecoyRuleByID(rule.ID)
	if err != nil {
		t.Fatalf("get rule by ID: %v", err)
	}
	if got.HitCount != 2 || got.LastHitAt == nil {
		t.Fatalf("expected HitCount=2 and non-nil LastHitAt, got hitCount=%d lastHitAt=%v", got.HitCount, got.LastHitAt)
	}

	// Update 不应覆盖命中统计，且应正确写入 false/0 零值
	got.Enabled = true
	got.UpdateIntervalHours = 72
	got.Priority = 20
	if err := got.Update(); err != nil {
		t.Fatalf("update rule: %v", err)
	}
	if got.HitCount != 2 {
		t.Fatalf("expected Update to preserve HitCount=2, got %d", got.HitCount)
	}
	got.Enabled = false
	got.UpdateIntervalHours = 0
	if err := got.Update(); err != nil {
		t.Fatalf("update rule back to zero values: %v", err)
	}

	// 重新从 DB 初始化缓存，确认持久化一致
	if err := InitDecoyRulesCache(); err != nil {
		t.Fatalf("init decoy rules cache: %v", err)
	}
	reloaded, err := GetDecoyRuleByID(rule.ID)
	if err != nil {
		t.Fatalf("reload rule from cache: %v", err)
	}
	if reloaded.Enabled || reloaded.UpdateIntervalHours != 0 || reloaded.Priority != 20 || reloaded.HitCount != 2 {
		t.Fatalf("unexpected reloaded rule state: %+v", reloaded)
	}

	// 删除验证
	if err := reloaded.Delete(); err != nil {
		t.Fatalf("delete rule: %v", err)
	}
	if len(ListDecoyRules()) != 0 {
		t.Fatalf("expected 0 rules after delete, got %d", len(ListDecoyRules()))
	}
}

func TestDecoyRuleValidationAndSelfLoopGuard(t *testing.T) {
	setupDecoyModelTestDB(t)

	share := &SubscriptionShare{
		SubscriptionID: 5,
		Token:          "sharetoken123",
		Name:           "share-5",
		ExpireType:     ExpireTypeNever,
		Enabled:        true,
	}
	if err := share.Add(); err != nil {
		t.Fatalf("add share: %v", err)
	}

	cases := []struct {
		name string
		rule DecoyRule
	}{
		{
			name: "empty name",
			rule: DecoyRule{MatchType: DecoyMatchIPCIDR, IPList: "1.2.3.4", TargetType: DecoyTargetGroups, TargetGroups: []string{"pool"}},
		},
		{
			name: "invalid IP in ip_cidr",
			rule: DecoyRule{Name: "bad-ip", MatchType: DecoyMatchIPCIDR, IPList: "not-an-ip", TargetType: DecoyTargetGroups, TargetGroups: []string{"pool"}},
		},
		{
			name: "auto_scraper with neither bareUAs nor minHitCount",
			rule: DecoyRule{Name: "dead-auto", MatchType: DecoyMatchAutoScraper, NonChinaOnly: true, TargetType: DecoyTargetGroups, TargetGroups: []string{"pool"}},
		},
		{
			name: "groups target without any group",
			rule: DecoyRule{Name: "empty-groups", MatchType: DecoyMatchIPCIDR, IPList: "1.2.3.4", TargetType: DecoyTargetGroups},
		},
		{
			name: "subscription scope self-loop",
			rule: DecoyRule{
				Name:                 "self-loop-sub",
				ScopeType:            DecoyScopeSubscription,
				SubscriptionID:       5,
				MatchType:            DecoyMatchIPCIDR,
				IPList:               "1.2.3.4",
				TargetType:           DecoyTargetSubscription,
				TargetSubscriptionID: 5,
			},
		},
		{
			name: "share scope self-loop resolved via share subscriptionId",
			rule: DecoyRule{
				Name:                 "self-loop-share",
				ScopeType:            DecoyScopeShare,
				ShareID:              share.ID,
				MatchType:            DecoyMatchIPCIDR,
				IPList:               "1.2.3.4",
				TargetType:           DecoyTargetSubscription,
				TargetSubscriptionID: 5,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.rule
			if err := r.Create(); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestSubLogsUpdateClearsDecoyFieldsWithoutClobberingSiblingShare(t *testing.T) {
	setupDecoyModelTestDB(t)

	log1 := &SubLogs{
		IP:            "203.0.113.55",
		SubcriptionID: 1,
		ShareID:       10,
		Count:         3,
		UA:            "clash.meta",
		DecoyRuleID:   7,
		DecoyLabel:    "分组: 蜜罐池",
	}
	if err := log1.Add(); err != nil {
		t.Fatalf("add log1: %v", err)
	}

	log2 := &SubLogs{
		IP:            "203.0.113.55",
		SubcriptionID: 1,
		ShareID:       20,
		Count:         5,
		UA:            "clash.meta",
		DecoyRuleID:   9,
		DecoyLabel:    "订阅: 垃圾池",
	}
	if err := log2.Add(); err != nil {
		t.Fatalf("add log2: %v", err)
	}

	// 清零 log1 的诱饵状态并更新
	log1.Count++
	log1.DecoyRuleID = 0
	log1.DecoyLabel = ""
	if err := log1.Update(); err != nil {
		t.Fatalf("update log1: %v", err)
	}

	var stored1, stored2 SubLogs
	if err := database.DB.First(&stored1, log1.ID).Error; err != nil {
		t.Fatalf("reload log1: %v", err)
	}
	if err := database.DB.First(&stored2, log2.ID).Error; err != nil {
		t.Fatalf("reload log2: %v", err)
	}

	if stored1.DecoyRuleID != 0 || stored1.DecoyLabel != "" || stored1.Count != 4 {
		t.Fatalf("expected log1 decoy fields cleared and count=4, got %+v", stored1)
	}
	if stored2.DecoyRuleID != 9 || stored2.DecoyLabel != "订阅: 垃圾池" || stored2.Count != 5 {
		t.Fatalf("expected sibling share log2 untouched, got %+v", stored2)
	}

	// 同时验证 SubLogs JSON 输出含 decoyRuleId / decoyLabel
	b, err := json.Marshal(stored2)
	if err != nil {
		t.Fatalf("marshal stored2: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal stored2: %v", err)
	}
	if int(m["decoyRuleId"].(float64)) != 9 || m["decoyLabel"].(string) != "订阅: 垃圾池" {
		t.Fatalf("unexpected SubLogs JSON decoy fields: %s", string(b))
	}
}

func TestDecoyMigration0042AddsExcludeIPListWithoutDataLoss(t *testing.T) {
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "decoy_migration_0042_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	ResetDecoyRulesCache()
	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		ResetDecoyRulesCache()
		testutil.CloseDB(t, db)
	})

	// 模拟已运行 0041 迁移、尚无 exclude_ip_list 列的旧 decoy_rules 表及已有规则
	if err := db.Exec(`
		CREATE TABLE decoy_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			enabled NUMERIC NOT NULL,
			priority INTEGER NOT NULL,
			scope_type TEXT DEFAULT 'all',
			subscription_id INTEGER DEFAULT 0,
			share_id INTEGER DEFAULT 0,
			match_type TEXT NOT NULL,
			ip_list TEXT,
			non_china_only NUMERIC NOT NULL,
			bare_uas TEXT,
			min_hit_count INTEGER DEFAULT 0,
			target_type TEXT NOT NULL,
			target_groups_json TEXT,
			target_subscription_id INTEGER DEFAULT 0,
			update_interval_hours INTEGER NOT NULL,
			hit_count INTEGER DEFAULT 0,
			last_hit_at DATETIME,
			remark TEXT,
			created_at DATETIME,
			updated_at DATETIME
		)
	`).Error; err != nil {
		t.Fatalf("create legacy decoy_rules table: %v", err)
	}
	if err := db.Exec(`
		INSERT INTO decoy_rules (
			name, enabled, priority, scope_type, match_type, non_china_only, bare_uas,
			min_hit_count, target_type, target_groups_json, update_interval_hours, hit_count
		) VALUES (
			'overseas-auto', 1, 50, 'all', 'auto_scraper', 1, 'clash.meta',
			0, 'groups', '["蜜罐池"]', 72, 15
		)
	`).Error; err != nil {
		t.Fatalf("insert legacy decoy_rule row: %v", err)
	}

	// 执行与 0042_add_decoy_rule_exclude_ip_list 一致的迁移逻辑（并验证幂等）
	for i := 0; i < 2; i++ {
		if !db.Migrator().HasColumn(&DecoyRule{}, "exclude_ip_list") {
			if err := db.Migrator().AddColumn(&DecoyRule{}, "exclude_ip_list"); err != nil {
				t.Fatalf("add exclude_ip_list column (pass %d): %v", i, err)
			}
		}
	}

	if err := InitDecoyRulesCache(); err != nil {
		t.Fatalf("init decoy rules cache after 0042: %v", err)
	}
	rules := ListDecoyRules()
	if len(rules) != 1 {
		t.Fatalf("expected 1 preserved rule after 0042 migration, got %d", len(rules))
	}
	if rules[0].Name != "overseas-auto" || rules[0].HitCount != 15 || rules[0].ExcludeIPList != "" {
		t.Fatalf("unexpected migrated rule state: %+v", rules[0])
	}

	// 确认迁移后可正常写入和清空 exclude_ip_list
	rules[0].ExcludeIPList = "185.200.65.84"
	if err := rules[0].Update(); err != nil {
		t.Fatalf("update exclude_ip_list after migration: %v", err)
	}
	got, err := GetDecoyRuleByID(rules[0].ID)
	if err != nil || got.ExcludeIPList != "185.200.65.84" || got.HitCount != 15 {
		t.Fatalf("unexpected updated rule after migration: %+v err=%v", got, err)
	}
}

func TestDecoyRuleExcludeIPListValidationNormalizationAndClear(t *testing.T) {
	setupDecoyModelTestDB(t)

	// 非法排除白名单应校验失败
	badRule := &DecoyRule{
		Name:          "bad-exclude",
		Enabled:       true,
		ScopeType:     DecoyScopeAll,
		MatchType:     DecoyMatchAutoScraper,
		NonChinaOnly:  true,
		BareUAs:       "clash.meta",
		ExcludeIPList: "185.200.65.84, invalid-cidr",
		TargetType:    DecoyTargetGroups,
		TargetGroups:  []string{"蜜罐池"},
	}
	if err := badRule.Create(); err == nil {
		t.Fatalf("expected validation error for invalid excludeIpList")
	}

	// 合法白名单应规范化、去重并支持 Update 清空
	rule := &DecoyRule{
		Name:          "auto-with-exclude",
		Enabled:       true,
		Priority:      50,
		ScopeType:     DecoyScopeAll,
		MatchType:     DecoyMatchAutoScraper,
		NonChinaOnly:  true,
		BareUAs:       "clash.meta",
		ExcludeIPList: "::ffff:185.200.65.84, 185.200.65.84, 10.20.30.5/24",
		TargetType:    DecoyTargetGroups,
		TargetGroups:  []string{"蜜罐池"},
	}
	if err := rule.Create(); err != nil {
		t.Fatalf("create rule with excludeIpList: %v", err)
	}
	if rule.ExcludeIPList != "185.200.65.84\n10.20.30.0/24" {
		t.Fatalf("unexpected normalized ExcludeIPList: %q", rule.ExcludeIPList)
	}

	// 清空 ExcludeIPList 必须落库并同步缓存
	rule.ExcludeIPList = ""
	if err := rule.Update(); err != nil {
		t.Fatalf("clear excludeIpList: %v", err)
	}
	if err := InitDecoyRulesCache(); err != nil {
		t.Fatalf("reload decoy cache: %v", err)
	}
	reloaded, err := GetDecoyRuleByID(rule.ID)
	if err != nil || reloaded.ExcludeIPList != "" {
		t.Fatalf("expected cleared ExcludeIPList after reload, got %+v err=%v", reloaded, err)
	}
}
