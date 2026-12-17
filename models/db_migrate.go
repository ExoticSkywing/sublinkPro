package models

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sublink/database"
	"sublink/node/protocol"
	"sublink/utils"
	"time"

	"gorm.io/gorm"
)

// md5Hash 生成MD5哈希值（用于迁移老链接）
func md5Hash(src string) string {
	m := md5.New()
	m.Write([]byte(src))
	return hex.EncodeToString(m.Sum(nil))
}

func legacyUserAISettingsShouldMigrate() bool {
	enabled, _ := GetSetting(systemAIEnabledKey)
	baseURL, _ := GetSetting(systemAIBaseURLKey)
	model, _ := GetSetting(systemAIModelKey)
	apiKey, _ := GetSetting(systemAIAPIKeyKey)

	return strings.TrimSpace(enabled) == "" &&
		strings.TrimSpace(baseURL) == "" &&
		strings.TrimSpace(model) == "" &&
		strings.TrimSpace(apiKey) == ""
}

func normalizeHostnamesAndDeduplicate(db *gorm.DB) error {
	if db == nil || !db.Migrator().HasTable(&Host{}) {
		return nil
	}

	return db.Transaction(func(tx *gorm.DB) error {
		var hosts []Host
		if err := tx.Order("id ASC").Find(&hosts).Error; err != nil {
			return fmt.Errorf("查询 Host 失败: %w", err)
		}

		seen := make(map[string]struct{}, len(hosts))
		duplicateIDs := make([]int, 0)
		hostsToUpdate := make([]Host, 0, len(hosts))
		for _, host := range hosts {
			originalHostname := host.Hostname
			normalizedHostname := normalizeHostHostname(host.Hostname)
			if normalizedHostname == "" {
				duplicateIDs = append(duplicateIDs, host.ID)
				continue
			}
			if _, exists := seen[normalizedHostname]; exists {
				duplicateIDs = append(duplicateIDs, host.ID)
				continue
			}
			seen[normalizedHostname] = struct{}{}
			host.Hostname = normalizedHostname
			if originalHostname != normalizedHostname {
				hostsToUpdate = append(hostsToUpdate, host)
			}
		}

		if len(duplicateIDs) > 0 {
			if err := tx.Where("id IN ?", duplicateIDs).Delete(&Host{}).Error; err != nil {
				return fmt.Errorf("删除重复 Host 失败: %w", err)
			}
		}

		for _, host := range hostsToUpdate {
			if err := tx.Model(&Host{}).Where("id = ?", host.ID).Update("hostname", host.Hostname).Error; err != nil {
				return fmt.Errorf("更新 Host hostname 失败(id=%d): %w", host.ID, err)
			}
		}

		return nil
	})
}

func migrateLegacyUserAISettingsToSystemSettings() error {
	if database.DB == nil || !legacyUserAISettingsShouldMigrate() {
		return nil
	}

	var user User
	if err := database.DB.Where("ai_enabled = ? OR ai_base_url <> '' OR ai_model <> '' OR ai_api_key_encrypted <> ''", true).
		Order("ai_enabled DESC, id ASC").
		First(&user).Error; err != nil {
		return nil
	}
	if err := SetSetting(systemAIEnabledKey, strconv.FormatBool(user.AIEnabled)); err != nil {
		return err
	}
	if err := SetSetting(systemAIBaseURLKey, strings.TrimSpace(user.AIBaseURL)); err != nil {
		return err
	}
	if err := SetSetting(systemAIModelKey, strings.TrimSpace(user.AIModel)); err != nil {
		return err
	}
	if err := SetSetting(systemAIAPIKeyKey, strings.TrimSpace(user.AIAPIKeyEncrypted)); err != nil {
		return err
	}
	if err := SetSetting(systemAITemperatureKey, strconv.FormatFloat(user.AITemperature, 'f', -1, 64)); err != nil {
		return err
	}
	if err := SetSetting(systemAIMaxTokensKey, strconv.Itoa(user.AIMaxTokens)); err != nil {
		return err
	}
	if err := SetSetting(systemAIExtraHeadersKey, strings.TrimSpace(user.AIExtraHeaders)); err != nil {
		return err
	}
	return nil
}

func repairHTTPHTTPSNodeProtocolFromLink(db *gorm.DB) error {
	type nodeProtocolRow struct {
		ID       int
		Link     string
		Protocol string
	}

	return db.Transaction(func(tx *gorm.DB) error {
		var nodes []nodeProtocolRow
		if err := tx.Model(&Node{}).
			Select("id", "link", "protocol").
			Where("link LIKE ? OR link LIKE ?", "http://%", "https://%").
			Find(&nodes).Error; err != nil {
			return fmt.Errorf("查询 HTTP/HTTPS 节点失败: %w", err)
		}

		protoGroups := make(map[string][]int)
		for _, node := range nodes {
			wantProtocol := protocol.GetProtocolFromLink(node.Link)
			if wantProtocol != "http" && wantProtocol != "https" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(node.Protocol), wantProtocol) {
				continue
			}
			protoGroups[wantProtocol] = append(protoGroups[wantProtocol], node.ID)
		}

		updatedCount := 0
		for protoType, ids := range protoGroups {
			if err := tx.Model(&Node{}).Where("id IN ?", ids).Update("protocol", protoType).Error; err != nil {
				return fmt.Errorf("批量修复协议类型 %s 失败: %w", protoType, err)
			}
			updatedCount += len(ids)
		}

		if updatedCount > 0 {
			utils.Info("已修复 %d 个 HTTP/HTTPS 节点协议字段", updatedCount)
		}
		return nil
	})
}

// RunMigrations 执行所有数据库迁移
// 此函数必须在 database.Init() 之后调用
func RunMigrations() error {
	db := database.DB
	if db == nil {
		return fmt.Errorf("数据库未初始化，无法执行迁移")
	}

	// 检查是否已经初始化
	if database.IsInitialized {
		utils.Info("数据库已经初始化，无需重复初始化")
		return nil
	}

	baseTables := []struct {
		name  string
		model any
	}{
		{name: "User", model: &User{}},
		{name: "MFALoginChallenge", model: &MFALoginChallenge{}},
		{name: "Subcription", model: &Subcription{}},
		{name: "Node", model: &Node{}},
		{name: "SubLogs", model: &SubLogs{}},
		{name: "AccessKey", model: &AccessKey{}},
		{name: "SystemSetting", model: &SystemSetting{}},
		{name: "Webhook", model: &Webhook{}},
		{name: "Script", model: &Script{}},
		{name: "SubcriptionGroup", model: &SubcriptionGroup{}},
		{name: "SubcriptionAirport", model: &SubcriptionAirport{}},
		{name: "SubcriptionScript", model: &SubcriptionScript{}},
		{name: "Template", model: &Template{}},
		{name: "Tag", model: &Tag{}},
		{name: "TagRule", model: &TagRule{}},
		{name: "Task", model: &Task{}},
		{name: "IPInfo", model: &IPInfo{}},
		{name: "Host", model: &Host{}},
		{name: "SubscriptionShare", model: &SubscriptionShare{}},
		{name: "SubscriptionChainRule", model: &SubscriptionChainRule{}},
		{name: "Airport", model: &Airport{}},
		{name: "GroupAirportSort", model: &GroupAirportSort{}},
		{name: "NodeCheckProfile", model: &NodeCheckProfile{}},
		{name: "CountryRule", model: &CountryRule{}},
		{name: "DecoyRule", model: &DecoyRule{}},
		{name: "LandingIPPurityCache", model: &LandingIPPurityCache{}},
	}

	for _, table := range baseTables {
		if err := db.AutoMigrate(table.model); err != nil {
			utils.Error("基础数据表%s迁移失败: %v", table.name, err)
			return fmt.Errorf("基础数据表%s迁移失败: %w", table.name, err)
		}
		utils.Info("数据表%s创建成功", table.name)
	}

	if err := database.RunCustomMigration("0027_add_user_pending_mfa_columns", func() error {
		if !db.Migrator().HasColumn(&User{}, "totp_pending_recovery_codes") {
			if err := db.Migrator().AddColumn(&User{}, "TOTPPendingRecoveryCodes"); err != nil {
				return err
			}
		}
		if result := db.Exec("UPDATE users SET totp_pending_recovery_codes = '[]' WHERE totp_pending_recovery_codes IS NULL OR totp_pending_recovery_codes = ''"); result.Error != nil {
			return result.Error
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0027_add_user_pending_mfa_columns 失败: %v", err)
	}

	if err := database.RunCustomMigration("0028_backfill_node_quality_status", func() error {
		if !db.Migrator().HasColumn(&Node{}, "QualityStatus") {
			if err := db.Migrator().AddColumn(&Node{}, "QualityStatus"); err != nil {
				return err
			}
		}
		if !db.Migrator().HasColumn(&Node{}, "QualityFamily") {
			if err := db.Migrator().AddColumn(&Node{}, "QualityFamily"); err != nil {
				return err
			}
		}

		if err := db.Model(&Node{}).Where("quality_status IS NULL OR quality_status = ''").Updates(map[string]any{
			"quality_status": gorm.Expr("CASE WHEN fraud_score >= 0 THEN 'success' ELSE 'untested' END"),
			"quality_family": gorm.Expr("CASE WHEN landing_ip LIKE '%:%' THEN 'ipv6' WHEN landing_ip IS NOT NULL AND landing_ip != '' THEN 'ipv4' ELSE '' END"),
		}).Error; err != nil {
			return err
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0028_backfill_node_quality_status 失败: %v", err)
	}

	if err := database.RunCustomMigration("0029_add_user_ai_settings_columns", func() error {
		return db.AutoMigrate(&User{})
	}); err != nil {
		utils.Error("执行迁移 0029_add_user_ai_settings_columns 失败: %v", err)
	}

	if err := database.RunCustomMigration("0031_migrate_user_ai_settings_to_system_settings", func() error {
		return migrateLegacyUserAISettingsToSystemSettings()
	}); err != nil {
		utils.Error("执行迁移 0031_migrate_user_ai_settings_to_system_settings 失败: %v", err)
	}

	if err := database.RunCustomMigration("0030_add_unlock_check_columns", func() error {
		if err := db.AutoMigrate(&Node{}, &NodeCheckProfile{}); err != nil {
			return err
		}
		if err := db.Model(&Node{}).Where("unlock_summary IS NULL").Update("unlock_summary", "").Error; err != nil {
			return err
		}
		if err := db.Model(&NodeCheckProfile{}).Where("unlock_providers IS NULL").Update("unlock_providers", "").Error; err != nil {
			return err
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0030_add_unlock_check_columns 失败: %v", err)
	}

	if err := database.RunCustomMigration("0032_backfill_node_name_mode", func() error {
		if !db.Migrator().HasColumn(&Node{}, "NameMode") {
			if err := db.Migrator().AddColumn(&Node{}, "NameMode"); err != nil {
				return err
			}
		}

		result := db.Model(&Node{}).Where("1 = 1").Update("name_mode", gorm.Expr(
			"CASE WHEN TRIM(COALESCE(name, '')) <> '' AND TRIM(COALESCE(link_name, '')) <> '' AND TRIM(name) <> TRIM(link_name) THEN ? ELSE ? END",
			NodeNameModeRemark,
			NodeNameModeLink,
		))
		if result.Error != nil {
			return result.Error
		}
		utils.Info("已回填 %d 个节点的名称模式", result.RowsAffected)
		return nil
	}); err != nil {
		utils.Error("执行迁移 0032_backfill_node_name_mode 失败: %v", err)
	}

	if err := database.RunCustomMigration("0033_make_node_names_unique", func() error {
		var nodes []Node
		if err := db.Order("id ASC").Find(&nodes).Error; err != nil {
			return err
		}
		reservedNames := make(map[string]bool, len(nodes))
		updatedCount := 0
		for _, node := range nodes {
			currentName := strings.TrimSpace(node.Name)
			if currentName == "" {
				currentName = strings.TrimSpace(node.LinkName)
			}
			uniqueName := GenerateUniqueNodeNameWithSource(currentName, node.Source, node.ID, reservedNames)
			if uniqueName == node.Name {
				continue
			}
			if err := db.Model(&Node{}).Where("id = ?", node.ID).Update("name", uniqueName).Error; err != nil {
				return err
			}
			updatedCount++
		}
		if updatedCount > 0 {
			utils.Info("已为 %d 个重复节点备注追加编号", updatedCount)
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0033_make_node_names_unique 失败: %v", err)
	}

	// 0034_add_airport_country_fill_columns - 添加机场国家自动填充字段
	if err := database.RunCustomMigration("0034_add_airport_country_fill_columns", func() error {
		if !db.Migrator().HasColumn(&Airport{}, "AutoFillCountry") {
			if err := db.Migrator().AddColumn(&Airport{}, "AutoFillCountry"); err != nil {
				return err
			}
		}
		if !db.Migrator().HasColumn(&Airport{}, "BackfillExistingCountry") {
			if err := db.Migrator().AddColumn(&Airport{}, "BackfillExistingCountry"); err != nil {
				return err
			}
		}
		utils.Info("已添加机场国家自动填充字段")
		return nil
	}); err != nil {
		utils.Error("执行迁移 0034_add_airport_country_fill_columns 失败: %v", err)
	}

	// 0035_seed_default_country_rules - 添加默认国家规则
	if err := database.RunCustomMigration("0035_seed_default_country_rules", func() error {
		return seedDefaultCountryRules(db)
	}); err != nil {
		utils.Error("执行迁移 0035_seed_default_country_rules 失败: %v", err)
	}

	if err := database.RunCustomMigration("0036_repair_http_https_node_protocol", func() error {
		return repairHTTPHTTPSNodeProtocolFromLink(db)
	}); err != nil {
		utils.Error("执行迁移 0036_repair_http_https_node_protocol 失败: %v", err)
	}

	if err := database.RunCustomMigration("0037_normalize_host_hostnames", func() error {
		return normalizeHostnamesAndDeduplicate(db)
	}); err != nil {
		utils.Error("执行迁移 0037_normalize_host_hostnames 失败: %v", err)
	}

	// 0038_add_airport_node_filter_summary - 保存机场最近一次成功拉取的过滤报告
	if err := database.RunCustomMigration("0038_add_airport_node_filter_summary", func() error {
		if !db.Migrator().HasColumn(&Airport{}, "NodeFilterSummary") {
			if err := db.Migrator().AddColumn(&Airport{}, "NodeFilterSummary"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0038_add_airport_node_filter_summary 失败: %v", err)
	}

	// 0039_add_sub_logs_ua_and_client - 为访问日志增加 UA 与解析后的客户端字段
	if err := database.RunCustomMigration("0039_add_sub_logs_ua_and_client", func() error {
		if !db.Migrator().HasColumn(&SubLogs{}, "ua") {
			if err := db.Migrator().AddColumn(&SubLogs{}, "ua"); err != nil {
				return err
			}
		}
		if !db.Migrator().HasColumn(&SubLogs{}, "client") {
			if err := db.Migrator().AddColumn(&SubLogs{}, "client"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0039_add_sub_logs_ua_and_client 失败: %v", err)
	}

	// 0040_add_remote_probe_executor - 为节点检测策略增加远端探针执行器字段并回填默认值
	if err := database.RunCustomMigration("0040_add_remote_probe_executor", func() error {
		if err := db.AutoMigrate(&NodeCheckProfile{}); err != nil {
			return err
		}
		if err := db.Model(&NodeCheckProfile{}).Where("executor_type IS NULL OR executor_type = ''").Update("executor_type", NodeCheckExecutorLocal).Error; err != nil {
			return err
		}
		if err := db.Model(&NodeCheckProfile{}).Where("probe_url IS NULL").Update("probe_url", "").Error; err != nil {
			return err
		}
		if err := db.Model(&NodeCheckProfile{}).Where("probe_token IS NULL").Update("probe_token", "").Error; err != nil {
			return err
		}
		if err := db.Model(&NodeCheckProfile{}).Where("probe_proxy_url IS NULL").Update("probe_proxy_url", "").Error; err != nil {
			return err
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0040_add_remote_probe_executor 失败: %v", err)
	}

	// 0041_add_decoy_rules_and_sub_logs_columns - 新增诱饵分流规则表并为订阅访问日志补充诱饵追踪字段
	if err := database.RunCustomMigration("0041_add_decoy_rules_and_sub_logs_columns", func() error {
		if err := db.AutoMigrate(&DecoyRule{}); err != nil {
			return err
		}
		if !db.Migrator().HasColumn(&SubLogs{}, "decoy_rule_id") {
			if err := db.Migrator().AddColumn(&SubLogs{}, "decoy_rule_id"); err != nil {
				return err
			}
		}
		if !db.Migrator().HasColumn(&SubLogs{}, "decoy_label") {
			if err := db.Migrator().AddColumn(&SubLogs{}, "decoy_label"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0041_add_decoy_rules_and_sub_logs_columns 失败: %v", err)
	}

	// 0042_add_decoy_rule_exclude_ip_list - 为诱饵分流规则表补充排除白名单 IP/CIDR 字段
	if err := database.RunCustomMigration("0042_add_decoy_rule_exclude_ip_list", func() error {
		if !db.Migrator().HasColumn(&DecoyRule{}, "exclude_ip_list") {
			if err := db.Migrator().AddColumn(&DecoyRule{}, "exclude_ip_list"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0042_add_decoy_rule_exclude_ip_list 失败: %v", err)
	}

	// 0043_add_airport_priority - 为机场表补充列表排序值列并保证已有记录默认值为 0
	if err := database.RunCustomMigration("0043_add_airport_priority", func() error {
		if !db.Migrator().HasColumn(&Airport{}, "priority") {
			if err := db.Migrator().AddColumn(&Airport{}, "priority"); err != nil {
				return err
			}
		}
		if err := db.Model(&Airport{}).Where("priority IS NULL").Update("priority", 0).Error; err != nil {
			return err
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0043_add_airport_priority 失败: %v", err)
	}

	// 0044_add_script_remote_sync_fields - 为脚本表补充远程同步来源及状态字段（老库幂等升级零丢失）
	if err := database.RunCustomMigration("0044_add_script_remote_sync_fields", func() error {
		return migrateScriptRemoteSyncFields(db)
	}); err != nil {
		utils.Error("执行迁移 0044_add_script_remote_sync_fields 失败: %v", err)
	}

	// 0045_add_node_purity_tiers_and_ip_cache - 新增落地IP纯净度7天缓存表、节点五档纯净度列、订阅档位过滤列及存量已测节点L1回填
	if err := database.RunCustomMigration("0045_add_node_purity_tiers_and_ip_cache", func() error {
		return migrateNodePurityTiersAndIPCache(db)
	}); err != nil {
		utils.Error("执行迁移 0045_add_node_purity_tiers_and_ip_cache 失败: %v", err)
	}

	// 0046_add_template_sync_rule_base - 为模板表补充持久化同步远程基础模板开关列并将 NULL 回填为 false
	if err := database.RunCustomMigration("0046_add_template_sync_rule_base", func() error {
		return migrateTemplateSyncRuleBase(db)
	}); err != nil {
		utils.Error("执行迁移 0046_add_template_sync_rule_base 失败: %v", err)
	}

	// 0047_upgrade_default_quality_check_url - 将存量节点检测策略中的旧备用质量检测域名幂等升级为官方主域名
	if err := database.RunCustomMigration("0047_upgrade_default_quality_check_url", func() error {
		return migrateDefaultQualityCheckURL(db)
	}); err != nil {
		utils.Error("执行迁移 0047_upgrade_default_quality_check_url 失败: %v", err)
	}

	// 0048_add_incremental_quality_check_fields - 节点新增 quality_check_at 并回填存量已测节点，检测策略新增增量免测开关与有效期
	if err := database.RunCustomMigration("0048_add_incremental_quality_check_fields", func() error {
		return migrateIncrementalQualityCheckFields(db)
	}); err != nil {
		utils.Error("执行迁移 0048_add_incremental_quality_check_fields 失败: %v", err)
	}

	// 0049_purge_poisoned_a15_purity_cache - 清理旧版 A·15 自中毒缓存与缺真实 IPPure 的非 v2 节点免测时间戳
	if err := database.RunCustomMigration("0049_purge_poisoned_a15_purity_cache", func() error {
		return migratePurgePoisonedA15PurityCache(db)
	}); err != nil {
		utils.Error("执行迁移 0049_purge_poisoned_a15_purity_cache 失败: %v", err)
	}

	// 0050_add_airport_circuit_breaker_and_recalibrate_v21 - 机场自动熔断列/存量健康评估 + Purity v2.1 机房缓存重算清洗 + 小写国家码归一化
	if err := database.RunCustomMigration("0050_add_airport_circuit_breaker_and_recalibrate_v21", func() error {
		return migrateAirportCircuitBreakerAndRecalibrateV21(db)
	}); err != nil {
		utils.Error("执行迁移 0050_add_airport_circuit_breaker_and_recalibrate_v21 失败: %v", err)
	}

	// 0051_recalibrate_purity_v22_de_paranoia - 修复旧版负分缓存占位、清洗 S5H 单表误杀 D·75 / B·34 硬天花板扎堆 / RIR 空注册国与 1~2 邻居断层缓存
	if err := database.RunCustomMigration("0051_recalibrate_purity_v22_de_paranoia", func() error {
		return migrateRecalibratePurityV22DeParanoia(db)
	}); err != nil {
		utils.Error("执行迁移 0051_recalibrate_purity_v22_de_paranoia 失败: %v", err)
	}

	// 0052_reclassify_flclash_platform_sub_logs - 将含 "clash-verge Platform/" 的 Concord FlClash 历史订阅日志重分类为 FlClash
	if err := database.RunCustomMigration("0052_reclassify_flclash_platform_sub_logs", func() error {
		return migrateReclassifyFlClashPlatformSubLogs(db)
	}); err != nil {
		utils.Error("执行迁移 0052_reclassify_flclash_platform_sub_logs 失败: %v", err)
	}

	if err := database.RunCustomMigration("0024_migrate_legacy_webhook_settings", func() error {
		legacyURL, _ := GetSetting("webhook_url")
		legacyMethod, _ := GetSetting("webhook_method")
		legacyContentType, _ := GetSetting("webhook_content_type")
		legacyHeaders, _ := GetSetting("webhook_headers")
		legacyBody, _ := GetSetting("webhook_body")
		legacyEnabled, _ := GetSetting("webhook_enabled")
		legacyEventKeys, _ := GetSetting("webhook_event_keys")

		if strings.TrimSpace(legacyURL) == "" && strings.TrimSpace(legacyHeaders) == "" && strings.TrimSpace(legacyBody) == "" {
			return nil
		}

		var count int64
		if err := db.Model(&Webhook{}).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return nil
		}

		method := strings.ToUpper(strings.TrimSpace(legacyMethod))
		if method == "" {
			method = "POST"
		}
		contentType := strings.TrimSpace(legacyContentType)
		if contentType == "" {
			contentType = "application/json"
		}

		config := Webhook{
			Name:        "默认 Webhook",
			URL:         strings.TrimSpace(legacyURL),
			Method:      method,
			ContentType: contentType,
			Headers:     legacyHeaders,
			Body:        legacyBody,
			Enabled:     legacyEnabled == "true",
			EventKeys:   legacyEventKeys,
		}
		return db.Create(&config).Error
	}); err != nil {
		utils.Error("执行迁移 0024_migrate_legacy_webhook_settings 失败: %v", err)
	}

	if err := database.RunCustomMigration("0025_drop_remember_tokens_table", func() error {
		if !db.Migrator().HasTable("remember_tokens") {
			return nil
		}
		return db.Migrator().DropTable("remember_tokens")
	}); err != nil {
		utils.Error("执行迁移 0025_drop_remember_tokens_table 失败: %v", err)
	}

	if err := database.RunCustomMigration("0026_add_user_totp_columns", func() error {
		return db.AutoMigrate(&User{})
	}); err != nil {
		utils.Error("执行迁移 0026_add_user_totp_columns 失败: %v", err)
	}

	// 检查并删除 idx_name_id 索引
	// 0000_drop_idx_name_id
	if err := database.RunCustomMigration("0000_drop_idx_name_id", func() error {
		if db.Migrator().HasIndex(&Node{}, "idx_name_id") {
			if err := db.Migrator().DropIndex(&Node{}, "idx_name_id"); err != nil {
				utils.Error("删除索引 idx_name_id 失败: %v", err)
				return err
			} else {
				utils.Info("成功删除索引 idx_name_id")
			}
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0000_drop_idx_name_id 失败: %v", err)
	}

	// 0008_node_created_at_fill - 补全空的 CreatedAt 字段
	if err := database.RunCustomMigration("0008_node_created_at_fill", func() error {
		// 兼容不同数据库方言，避免 timestamp 字段与空字符串比较时报错
		query := db.Model(&Node{}).
			Where("created_at IS NULL").
			Or("created_at = ?", time.Time{}).
			Or("created_at = ?", "0001-01-01 00:00:00+00:00")
		if database.IsSQLite() {
			query = query.Or("created_at = ?", "")
		}

		result := query.Update("created_at", gorm.Expr("CURRENT_TIMESTAMP"))
		if result.Error != nil {
			return result.Error
		}
		utils.Info("已补全 %d 个节点的创建时间", result.RowsAffected)
		return nil
	}); err != nil {
		utils.Error("执行迁移 0008_node_created_at_fill 失败: %v", err)
	}

	// 0005_hash_passwords
	if err := database.RunCustomMigration("0005_hash_passwords", func() error {
		var users []User
		if err := db.Find(&users).Error; err != nil {
			return err
		}
		for _, user := range users {
			hashedPassword, err := HashPassword(user.Password)
			if err != nil {
				utils.Error("Failed to hash password for user %s: %v", user.Username, err)
				continue
			}
			user.Password = hashedPassword
			if err := db.Save(&user).Error; err != nil {
				utils.Error("Failed to save hashed password for user %s: %v", user.Username, err)
			} else {
				utils.Info("Upgraded password for user %s", user.Username)
			}
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0005_hash_passwords 失败: %v", err)
	}

	// 添加脚本demo
	// 0007_add_script_demo
	if err := database.RunCustomMigration("0007_add_script_demo", func() error {
		script := &Script{}
		script.Name = "[系统DEMO]按测速结果筛选节点"
		script.Content = "" +
			"//修改节点列表\n/**\n * @param {Node[]} nodes\n * @param {string} clientType\n */\nfunction filterNode(nodes, clientType) {\n    let maxDelayTime = 250;//最大延迟 单位ms \n    let minSpeed = 1.5;//最小速度 单位MB/s\n    // nodes: 节点列表\n    // 数据结构如下\n    // [\n    //     {\n    //         \"ID\": 1,\n    //         \"Link\": \"vmess://4564564646\",\n    //         \"Name\": \"xx订阅_US-CDN-SSL\",\n    //         \"LinkName\": \"US-CDN-SSL\",\n    //         \"LinkAddress\": \"xxxxxxxxx.net:443\",\n    //         \"LinkHost\": \"xxxxxxxxx.net\",\n    //         \"LinkPort\": \"443\",\n    //         \"DialerProxyName\": \"\",\n    //         \"CreateDate\": \"\",\n    //         \"Source\": \"manual\",\n    //         \"SourceID\": 0,\n    //         \"Group\": \"自用\",\n    //         \"DelayTime\": 110,\n    //         \"Speed\": 10,\n    //         \"LastCheck\": \"2025-11-26 23:49:58\"\n    //     }\n    // ]\n    // clientType: 客户端类型\n    // 返回值: 修改后节点列表\n    let newNodes = [];\n    nodes.forEach(node => {\n        if(!node.Link.includes(\"://_\")){\n            //如果分组是机场或者自用的自建节点则忽略测速直接加入列表\n            if(node.Group.includes(\"机场\")||node.Group.includes(\"自建\")){\n                newNodes.push(rename(node));\n            }else{\n                //速度高或者延迟低都保留\n                if(node.DelayTime>0&&(node.DelayTime<maxDelayTime||node.Speed>=minSpeed)){\n                    newNodes.push(rename(node));\n                    console.log(\"✅节点：\"+node.Name +\"符合测速要求\");\n                }else{\n                    console.log(\"❌节点：\"+node.Name +\"不符合测速要求\");\n                }\n            }\n        }\n    });\n    return newNodes;\n}\n//修改订阅文件\n/**\n * @param {string} input\n * @param {string} clientType\n */\nfunction subMod( input, clientType) {\n    // input: 原始输入内容,不同客户端订阅文件也不一样\n    // clientType: 客户端类型\n    // 返回值: 修改后的内容字符串\n    return input; // 注意：此处示例仅为示意，实际应返回处理后的字符串\n}\n\n// 节点改名\nfunction rename(node){\n    if(node.Link.indexOf('#')!=-1&&node.Source!=='manual'){\n        var linkArr = node.Link.split('#')\n        node.Link = linkArr[0]+'#'+node.Source+\"_\"+linkArr[1]\n        return node\n    }\n\n    return node\n}"
		script.Version = "1.0.0"
		if script.CheckNameVersion() {
			return nil
		}
		err := db.First(&Script{}).Error
		if err == gorm.ErrRecordNotFound {
			err := script.Add()
			if err != nil {
				utils.Error("增加脚本demo失败: %v", err)
			}
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0007_add_script_demo 失败: %v", err)
	}

	// 0009_migrate_template_files - 迁移现有模板文件到数据库
	if err := database.RunCustomMigration("0009_migrate_template_files", func() error {
		return MigrateTemplatesFromFiles("./template")
	}); err != nil {
		utils.Error("执行迁移 0009_migrate_template_files 失败: %v", err)
	}

	// 0010_add_default_base_templates - 添加默认基础模板到系统设置
	if err := database.RunCustomMigration("0010_add_default_base_templates", func() error {
		// 默认 Clash 模板
		clashTemplate := `port: 7890
socks-port: 7891
allow-lan: true
mode: Rule
log-level: info
external-controller: :9090
dns:
  enable: true
  nameserver:
    - 119.29.29.29
    - 223.5.5.5
  fallback:
    - 8.8.8.8
    - 8.8.4.4
    - tls://1.0.0.1:853
    - tls://dns.google:853
proxies: ~

`
		// 默认 Surge 模板
		surgeTemplate := `[General]
loglevel = notify
bypass-system = true
skip-proxy = 127.0.0.1,192.168.0.0/16,10.0.0.0/8,172.16.0.0/12,100.64.0.0/10,localhost,*.local,e.crashlytics.com,captive.apple.com,::ffff:0:0:0:0/1,::ffff:128:0:0:0/1
bypass-tun = 192.168.0.0/16,10.0.0.0/8,172.16.0.0/12
dns-server = 119.29.29.29,223.5.5.5,218.30.19.40,61.134.1.4
external-controller-access = password@0.0.0.0:6170
http-api = password@0.0.0.0:6171
test-timeout = 5
http-api-web-dashboard = true
exclude-simple-hostnames = true
allow-wifi-access = true
http-listen = 0.0.0.0:6152
socks5-listen = 0.0.0.0:6153
wifi-access-http-port = 6152
wifi-access-socks5-port = 6153

[Proxy]
DIRECT = direct

`
		// 插入 Clash 模板
		if err := SetSetting("base_template_clash", clashTemplate); err != nil {
			utils.Error("插入 Clash 基础模板失败: %v", err)
			return err
		}
		// 插入 Surge 模板
		if err := SetSetting("base_template_surge", surgeTemplate); err != nil {
			utils.Error("插入 Surge 基础模板失败: %v", err)
			return err
		}
		utils.Info("已添加默认 Clash 和 Surge 基础模板")
		return nil
	}); err != nil {
		utils.Error("执行迁移 0010_add_default_base_templates 失败: %v", err)
	}

	// 0011_migrate_speed_test_concurrency - 迁移旧的并发数配置到新的分离配置
	if err := database.RunCustomMigration("0011_migrate_speed_test_concurrency", func() error {
		// 读取旧的 speed_test_concurrency 配置
		oldConcurrency, _ := GetSetting("speed_test_concurrency")
		if oldConcurrency != "" {
			// 将旧配置迁移到 latency_concurrency
			if err := SetSetting("speed_test_latency_concurrency", oldConcurrency); err != nil {
				utils.Error("迁移 latency_concurrency 失败: %v", err)
				return err
			}
			utils.Info("已将 speed_test_concurrency=%s 迁移到 speed_test_latency_concurrency", oldConcurrency)
		}

		// 设置默认的 speed_concurrency 为 1（如果不存在）
		existingSpeedConcurrency, _ := GetSetting("speed_test_speed_concurrency")
		if existingSpeedConcurrency == "" {
			if err := SetSetting("speed_test_speed_concurrency", "1"); err != nil {
				utils.Error("设置默认 speed_concurrency 失败: %v", err)
				return err
			}
			utils.Info("已设置默认 speed_test_speed_concurrency=1")
		}

		// 设置默认的 latency_samples 为 3（如果不存在）
		existingLatencySamples, _ := GetSetting("speed_test_latency_samples")
		if existingLatencySamples == "" {
			if err := SetSetting("speed_test_latency_samples", "3"); err != nil {
				utils.Error("设置默认 latency_samples 失败: %v", err)
				return err
			}
			utils.Info("已设置默认 speed_test_latency_samples=3")
		}

		return nil
	}); err != nil {
		utils.Error("执行迁移 0011_migrate_speed_test_concurrency 失败: %v", err)
	}

	// 0012_migrate_last_check_to_separate_fields - 将 LastCheck 字段迁移到 LatencyCheckAt 和 SpeedCheckAt
	if err := database.RunCustomMigration("0012_migrate_last_check_to_separate_fields", func() error {
		// 检查 last_check 列是否存在
		if db.Migrator().HasColumn(&Node{}, "last_check") {
			// 将 last_check 数据复制到 latency_check_at 和 speed_check_at
			condition := "last_check IS NOT NULL"
			if database.IsSQLite() {
				condition += " AND last_check != ''"
			}
			result := db.Exec("UPDATE nodes SET latency_check_at = last_check, speed_check_at = last_check WHERE " + condition)
			if result.Error != nil {
				utils.Error("迁移 last_check 数据失败: %v", result.Error)
				return result.Error
			}
			utils.Info("已将 %d 条 last_check 数据迁移到新字段", result.RowsAffected)

			// 删除 last_check 列
			if err := db.Migrator().DropColumn("nodes", "last_check"); err != nil {
				utils.Error("删除 last_check 列失败: %v", err)
				// 不返回错误，因为某些数据库可能不支持 DROP COLUMN
			} else {
				utils.Info("成功删除 last_check 列")
			}
		}
		return nil
	}); err != nil {
		utils.Error("执行迁移 0012_migrate_last_check_to_separate_fields 失败: %v", err)
	}

	// 0013_migrate_node_status_fields - 根据已有数据设置 SpeedStatus 和 DelayStatus 字段
	if err := database.RunCustomMigration("0013_migrate_node_status_fields", func() error {
		// DelayTime > 0 且有记录 => DelayStatus = 'success'
		if result := db.Exec("UPDATE nodes SET delay_status = 'success' WHERE delay_time > 0 AND (delay_status IS NULL OR delay_status = '' OR delay_status = 'untested')"); result.Error != nil {
			utils.Error("迁移 DelayStatus (success) 失败: %v", result.Error)
		} else {
			utils.Info("已设置 %d 个节点 DelayStatus 为 success", result.RowsAffected)
		}

		// DelayTime = -1 => DelayStatus = 'timeout'
		if result := db.Exec("UPDATE nodes SET delay_status = 'timeout' WHERE delay_time = -1 AND (delay_status IS NULL OR delay_status = '' OR delay_status = 'untested')"); result.Error != nil {
			utils.Error("迁移 DelayStatus (timeout) 失败: %v", result.Error)
		} else {
			utils.Info("已设置 %d 个节点 DelayStatus 为 timeout", result.RowsAffected)
		}

		// Speed > 0 => SpeedStatus = 'success'
		if result := db.Exec("UPDATE nodes SET speed_status = 'success' WHERE speed > 0 AND (speed_status IS NULL OR speed_status = '' OR speed_status = 'untested')"); result.Error != nil {
			utils.Error("迁移 SpeedStatus (success) 失败: %v", result.Error)
		} else {
			utils.Info("已设置 %d 个节点 SpeedStatus 为 success", result.RowsAffected)
		}

		// Speed = -1 => SpeedStatus = 'error'
		if result := db.Exec("UPDATE nodes SET speed_status = 'error' WHERE speed = -1 AND (speed_status IS NULL OR speed_status = '' OR speed_status = 'untested')"); result.Error != nil {
			utils.Error("迁移 SpeedStatus (error) 失败: %v", result.Error)
		} else {
			utils.Info("已设置 %d 个节点 SpeedStatus 为 error", result.RowsAffected)
		}

		// 所有其他情况 => 'untested'
		if result := db.Exec("UPDATE nodes SET speed_status = 'untested' WHERE speed_status IS NULL OR speed_status = ''"); result.Error != nil {
			utils.Error("迁移 SpeedStatus (untested) 失败: %v", result.Error)
		}
		if result := db.Exec("UPDATE nodes SET delay_status = 'untested' WHERE delay_status IS NULL OR delay_status = ''"); result.Error != nil {
			utils.Error("迁移 DelayStatus (untested) 失败: %v", result.Error)
		}

		utils.Info("节点状态字段迁移完成")
		return nil
	}); err != nil {
		utils.Error("执行迁移 0013_migrate_node_status_fields 失败: %v", err)
	}

	// 0014_migrate_subcription_node_to_id_v2 - 将 SubcriptionNode 表从 NodeName 关联改为 NodeID 关联 (v2 强制重试)
	if err := database.RunCustomMigration("0014_migrate_subcription_node_to_id_v2", func() error {
		// 0. 如果表不存在，直接创建新表
		if !db.Migrator().HasTable(&SubcriptionNode{}) {
			if err := db.AutoMigrate(&SubcriptionNode{}); err != nil {
				return fmt.Errorf("创建新表失败: %w", err)
			}
			utils.Info("创建了新的 SubcriptionNode 表")
			return nil
		}

		// 检查 node_name 列是否存在（判断是否需要迁移）
		// 注意：不能使用 &SubcriptionNode{} 检查，因为结构体已修改
		if !db.Migrator().HasColumn("subcription_nodes", "node_name") {
			utils.Info("SubcriptionNode 表已是 NodeID 关联，无需迁移")
			// 确保 node_id 列存在（针对某些异常情况）
			if !db.Migrator().HasColumn("subcription_nodes", "node_id") {
				return db.AutoMigrate(&SubcriptionNode{})
			}
			return nil
		}

		utils.Info("开始迁移 SubcriptionNode 表从 NodeName 到 NodeID...")

		type legacySubcriptionNode struct {
			SubcriptionID int
			NodeName      string
			NodeID        int
			Sort          int
		}

		var legacyRecords []legacySubcriptionNode
		if err := db.Table("subcription_nodes").Find(&legacyRecords).Error; err != nil {
			return fmt.Errorf("读取旧版 SubcriptionNode 数据失败: %w", err)
		}

		var nodes []struct {
			ID   int
			Name string
		}
		if err := db.Model(&Node{}).Select("id", "name").Find(&nodes).Error; err != nil {
			return fmt.Errorf("读取节点名称映射失败: %w", err)
		}

		nodeNameToID := make(map[string]int, len(nodes))
		for _, node := range nodes {
			if node.Name == "" {
				continue
			}
			if _, exists := nodeNameToID[node.Name]; !exists {
				nodeNameToID[node.Name] = node.ID
			}
		}

		convertedRecords := make([]SubcriptionNode, 0, len(legacyRecords))
		seen := make(map[string]struct{}, len(legacyRecords))
		skippedCount := 0
		for _, legacy := range legacyRecords {
			nodeID := legacy.NodeID
			if nodeID <= 0 {
				nodeID = nodeNameToID[legacy.NodeName]
			}
			if nodeID <= 0 {
				skippedCount++
				continue
			}

			key := fmt.Sprintf("%d:%d", legacy.SubcriptionID, nodeID)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}

			convertedRecords = append(convertedRecords, SubcriptionNode{
				SubcriptionID: legacy.SubcriptionID,
				NodeID:        nodeID,
				Sort:          legacy.Sort,
			})
		}

		if db.Migrator().HasTable("subcription_nodes_backup") {
			if err := db.Migrator().DropTable("subcription_nodes_backup"); err != nil {
				return fmt.Errorf("删除旧备份表失败: %w", err)
			}
		}

		if err := db.Migrator().RenameTable("subcription_nodes", "subcription_nodes_backup"); err != nil {
			return fmt.Errorf("备份旧表失败: %w", err)
		}
		utils.Info("已创建备份表 subcription_nodes_backup")

		if err := db.AutoMigrate(&SubcriptionNode{}); err != nil {
			return fmt.Errorf("创建新版 SubcriptionNode 表失败: %w", err)
		}

		if len(convertedRecords) > 0 {
			if err := db.Create(&convertedRecords).Error; err != nil {
				return fmt.Errorf("迁移 SubcriptionNode 数据失败: %w", err)
			}
		}

		if skippedCount > 0 {
			utils.Warn("有 %d 条旧版订阅节点关联因找不到对应节点而被跳过", skippedCount)
		}
		utils.Info("SubcriptionNode 表迁移完成，共迁移 %d 条记录", len(convertedRecords))
		return nil
	}); err != nil {
		utils.Error("执行迁移 0014_migrate_subcription_node_to_id_v2 失败: %v", err)
	}

	// 0015_migrate_subscription_shares - 将老订阅的MD5分享链接迁移到新的分享表
	if err := database.RunCustomMigration("0015_migrate_subscription_shares", func() error {
		// 获取所有订阅
		var subs []Subcription
		if err := db.Find(&subs).Error; err != nil {
			return fmt.Errorf("获取订阅列表失败: %w", err)
		}

		migratedCount := 0
		logsUpdatedCount := 0
		for _, sub := range subs {
			// 检查该订阅是否已有分享记录
			var existingCount int64
			db.Model(&SubscriptionShare{}).Where("subscription_id = ? AND is_legacy = ?", sub.ID, true).Count(&existingCount)
			if existingCount > 0 {
				continue // 已迁移过，跳过
			}

			// 生成老的 MD5 token
			token := md5Hash(sub.Name)

			// 创建分享记录
			share := SubscriptionShare{
				SubscriptionID: sub.ID,
				Token:          token,
				Name:           "默认分享链接",
				ExpireType:     ExpireTypeNever, // 永不过期
				IsLegacy:       true,
				Enabled:        true,
			}

			if err := db.Create(&share).Error; err != nil {
				utils.Warn("迁移订阅 %s 的分享链接失败: %v", sub.Name, err)
				continue
			}
			migratedCount++

			// 将该订阅下 ShareID=0 的老访问日志关联到新创建的默认分享链接
			result := db.Model(&SubLogs{}).
				Where("subcription_id = ? AND (share_id = 0 OR share_id IS NULL)", sub.ID).
				Update("share_id", share.ID)
			if result.Error != nil {
				utils.Warn("更新订阅 %s 的访问日志失败: %v", sub.Name, result.Error)
			} else if result.RowsAffected > 0 {
				logsUpdatedCount += int(result.RowsAffected)
			}
		}

		utils.Info("已为 %d 个订阅创建默认分享链接，更新了 %d 条访问日志", migratedCount, logsUpdatedCount)
		return nil
	}); err != nil {
		utils.Error("执行迁移 0015_migrate_subscription_shares 失败: %v", err)
	}

	// 0016_add_node_protocol_field - 为现有节点填充协议类型字段
	if err := database.RunCustomMigration("0016_add_node_protocol_field", func() error {
		// 获取所有节点的 ID 和 Link
		var nodes []struct {
			ID   int
			Link string
		}
		if err := db.Model(&Node{}).Select("id", "link").Find(&nodes).Error; err != nil {
			return fmt.Errorf("获取节点列表失败: %w", err)
		}

		if len(nodes) == 0 {
			utils.Info("没有需要迁移的节点")
			return nil
		}

		// 按协议类型分组，减少 SQL 执行次数
		protoGroups := make(map[string][]int)
		for _, node := range nodes {
			protoType := protocol.GetProtocolFromLink(node.Link)
			protoGroups[protoType] = append(protoGroups[protoType], node.ID)
		}

		// 批量更新每组
		for protoType, ids := range protoGroups {
			if err := db.Model(&Node{}).Where("id IN ?", ids).Update("protocol", protoType).Error; err != nil {
				utils.Warn("批量更新协议类型 %s 失败: %v", protoType, err)
			}
		}

		utils.Info("已为 %d 个节点填充协议类型字段，共 %d 种协议", len(nodes), len(protoGroups))
		return nil
	}); err != nil {
		utils.Error("执行迁移 0016_add_node_protocol_field 失败: %v", err)
	}

	// 0017_migrate_subscheduler_to_airport - 将SubScheduler数据迁移到Airport表
	if err := database.RunCustomMigration("0017_migrate_subscheduler_to_airport", func() error {
		// 检查旧表是否存在
		if !db.Migrator().HasTable("sub_schedulers") {
			utils.Info("SubScheduler表不存在，无需迁移")
			return nil
		}

		// 检查新表是否为空（仅空表时才迁移，避免重复迁移）
		var airportCount int64
		db.Model(&Airport{}).Count(&airportCount)
		if airportCount > 0 {
			utils.Info("Airport表已有数据，跳过迁移")
			return nil
		}

		// 获取所有SubScheduler数据
		var schedulers []SubScheduler
		if err := db.Find(&schedulers).Error; err != nil {
			return fmt.Errorf("获取SubScheduler数据失败: %w", err)
		}

		if len(schedulers) == 0 {
			utils.Info("SubScheduler表为空，无需迁移")
			return nil
		}

		// 迁移数据到Airport表
		for _, s := range schedulers {
			airport := Airport{
				ID:                s.ID,
				Name:              s.Name,
				URL:               s.URL,
				CronExpr:          s.CronExpr,
				Enabled:           s.Enabled,
				SuccessCount:      s.SuccessCount,
				LastRunTime:       s.LastRunTime,
				NextRunTime:       s.NextRunTime,
				CreatedAt:         s.CreatedAt,
				UpdatedAt:         s.UpdatedAt,
				Group:             s.Group,
				DownloadWithProxy: s.DownloadWithProxy,
				ProxyLink:         s.ProxyLink,
				UserAgent:         s.UserAgent,
			}
			if err := db.Create(&airport).Error; err != nil {
				utils.Warn("迁移机场 %s 失败: %v", s.Name, err)
				continue
			}
		}

		utils.Info("已将 %d 个SubScheduler记录迁移到Airport表", len(schedulers))
		return nil
	}); err != nil {
		utils.Error("执行迁移 0017_migrate_subscheduler_to_airport 失败: %v", err)
	}

	// 0018_migrate_speed_test_to_node_check_profile - 迁移测速配置到节点检测策略表
	if err := database.RunCustomMigration("0018_migrate_speed_test_to_node_check_profile", func() error {
		// 检查是否已有策略记录
		var count int64
		db.Model(&NodeCheckProfile{}).Count(&count)
		if count > 0 {
			utils.Info("节点检测策略表已有数据，跳过迁移")
			return nil
		}

		// 从 system_settings 读取现有测速配置
		cron, _ := GetSetting("speed_test_cron")
		enabledStr, _ := GetSetting("speed_test_enabled")
		enabled := enabledStr == "true"
		mode, _ := GetSetting("speed_test_mode")
		if mode == "" {
			mode = "tcp"
		}
		testURL, _ := GetSetting("speed_test_url")
		latencyURL, _ := GetSetting("speed_test_latency_url")
		timeoutStr, _ := GetSetting("speed_test_timeout")
		timeout := 5
		if timeoutStr != "" {
			if t, err := strconv.Atoi(timeoutStr); err == nil && t > 0 {
				timeout = t
			}
		}
		groups, _ := GetSetting("speed_test_groups")
		tags, _ := GetSetting("speed_test_tags")
		latencyConcurrencyStr, _ := GetSetting("speed_test_latency_concurrency")
		latencyConcurrency := 0
		if latencyConcurrencyStr != "" {
			latencyConcurrency, _ = strconv.Atoi(latencyConcurrencyStr)
		}
		speedConcurrencyStr, _ := GetSetting("speed_test_speed_concurrency")
		speedConcurrency := 1
		if speedConcurrencyStr != "" {
			if c, err := strconv.Atoi(speedConcurrencyStr); err == nil && c > 0 {
				speedConcurrency = c
			}
		}
		detectCountryStr, _ := GetSetting("speed_test_detect_country")
		detectCountry := detectCountryStr == "true"
		landingIPURL, _ := GetSetting("speed_test_landing_ip_url")
		includeHandshakeStr, _ := GetSetting("speed_test_include_handshake")
		includeHandshake := includeHandshakeStr != "false"
		speedRecordMode, _ := GetSetting("speed_test_speed_record_mode")
		if speedRecordMode == "" {
			speedRecordMode = "average"
		}
		peakSampleIntervalStr, _ := GetSetting("speed_test_peak_sample_interval")
		peakSampleInterval := 100
		if peakSampleIntervalStr != "" {
			if v, err := strconv.Atoi(peakSampleIntervalStr); err == nil && v >= 50 && v <= 200 {
				peakSampleInterval = v
			}
		}
		trafficByGroupStr, _ := GetSetting("speed_test_traffic_by_group")
		trafficByGroup := trafficByGroupStr != "false"
		trafficBySourceStr, _ := GetSetting("speed_test_traffic_by_source")
		trafficBySource := trafficBySourceStr != "false"
		trafficByNodeStr, _ := GetSetting("speed_test_traffic_by_node")
		trafficByNode := trafficByNodeStr == "true"

		// 创建默认策略
		defaultProfile := NodeCheckProfile{
			Name:               "默认策略",
			Enabled:            enabled,
			CronExpr:           cron,
			Mode:               mode,
			TestURL:            testURL,
			LatencyURL:         latencyURL,
			Timeout:            timeout,
			Groups:             groups,
			Tags:               tags,
			LatencyConcurrency: latencyConcurrency,
			SpeedConcurrency:   speedConcurrency,
			DetectCountry:      detectCountry,
			LandingIPURL:       landingIPURL,
			IncludeHandshake:   includeHandshake,
			SpeedRecordMode:    speedRecordMode,
			PeakSampleInterval: peakSampleInterval,
			TrafficByGroup:     trafficByGroup,
			TrafficBySource:    trafficBySource,
			TrafficByNode:      trafficByNode,
		}

		if err := db.Create(&defaultProfile).Error; err != nil {
			return fmt.Errorf("创建默认节点检测策略失败: %w", err)
		}

		utils.Info("已将现有测速配置迁移到默认节点检测策略")
		return nil
	}); err != nil {
		utils.Error("执行迁移 0018_migrate_speed_test_to_node_check_profile 失败: %v", err)
	}

	// 0019_fill_empty_node_protocol - 为 protocol 为空的节点补充协议类型
	if err := database.RunCustomMigration("0019_fill_empty_node_protocol", func() error {
		// 查找所有 protocol 为空的节点
		var nodes []struct {
			ID   int
			Link string
		}
		if err := db.Model(&Node{}).
			Select("id", "link").
			Where("protocol IS NULL OR protocol = ''").
			Find(&nodes).Error; err != nil {
			return fmt.Errorf("查询 protocol 为空的节点失败: %w", err)
		}

		if len(nodes) == 0 {
			utils.Info("没有 protocol 为空的节点需要处理")
			return nil
		}

		// 按协议类型分组，减少 SQL 执行次数
		protoGroups := make(map[string][]int)
		for _, node := range nodes {
			protoType := protocol.GetProtocolFromLink(node.Link)
			protoGroups[protoType] = append(protoGroups[protoType], node.ID)
		}

		// 批量更新每组
		updateCount := 0
		for protoType, ids := range protoGroups {
			if err := db.Model(&Node{}).Where("id IN ?", ids).Update("protocol", protoType).Error; err != nil {
				utils.Warn("批量更新协议类型 %s 失败: %v", protoType, err)
			} else {
				updateCount += len(ids)
			}
		}

		utils.Info("已为 %d 个 protocol 为空的节点补充协议类型，共 %d 种协议", updateCount, len(protoGroups))
		return nil
	}); err != nil {
		utils.Error("执行迁移 0019_fill_empty_node_protocol 失败: %v", err)
	}

	// 0021_recalculate_node_content_hash - 重新计算所有节点的 ContentHash（修复之前版本的计算问题）
	if err := database.RunCustomMigration("0021_recalculate_node_content_hash", func() error {
		// 获取所有节点
		var nodes []struct {
			ID   int
			Link string
		}
		if err := db.Model(&Node{}).
			Select("id", "link").
			Find(&nodes).Error; err != nil {
			return fmt.Errorf("查询节点失败: %w", err)
		}

		if len(nodes) == 0 {
			utils.Info("没有需要重新计算 ContentHash 的节点")
			return nil
		}

		utils.Info("开始重新计算 %d 个节点的 ContentHash...", len(nodes))

		updateCount := 0
		errorCount := 0

		for _, node := range nodes {
			// 解析链接获取 Proxy
			proxy, err := protocol.LinkToProxy(protocol.Urls{Url: node.Link}, protocol.OutputConfig{})
			if err != nil {
				errorCount++
				continue
			}

			// 生成 ContentHash
			contentHash := protocol.GenerateProxyContentHash(proxy)
			if contentHash == "" {
				errorCount++
				continue
			}

			// 更新数据库
			if err := db.Model(&Node{}).Where("id = ?", node.ID).Update("content_hash", contentHash).Error; err != nil {
				utils.Warn("更新节点 ID=%d 的 ContentHash 失败: %v", node.ID, err)
				errorCount++
				continue
			}
			updateCount++
		}

		utils.Info("ContentHash 重新计算完成：成功更新 %d 个，%d 个错误", updateCount, errorCount)
		return nil
	}); err != nil {
		utils.Error("执行迁移 0021_recalculate_node_content_hash 失败: %v", err)
	}

	// 0022_fill_node_link_hash - 为历史数据回填 LinkHash，供跨数据库唯一约束使用
	if err := database.RunCustomMigration("0022_fill_node_link_hash", func() error {
		if !db.Migrator().HasTable(&Node{}) || !db.Migrator().HasColumn(&Node{}, "link_hash") {
			return nil
		}

		var rows []struct {
			ID       int
			Link     string
			LinkHash string
		}
		if err := db.Model(&Node{}).Select("id", "link", "link_hash").Find(&rows).Error; err != nil {
			return fmt.Errorf("读取节点 LinkHash 失败: %w", err)
		}

		updated := 0
		for _, row := range rows {
			if row.Link == "" || row.LinkHash != "" {
				continue
			}
			if err := db.Model(&Node{}).Where("id = ?", row.ID).Update("link_hash", hashNodeLink(row.Link)).Error; err != nil {
				return fmt.Errorf("回填节点 LinkHash 失败(id=%d): %w", row.ID, err)
			}
			updated++
		}

		utils.Info("节点 LinkHash 回填完成，共更新 %d 条记录", updated)
		return nil
	}); err != nil {
		utils.Error("执行迁移 0022_fill_node_link_hash 失败: %v", err)
	}

	// 0023_normalize_subscription_share_timestamps - 清理分享表中的零时间/无效时间占位
	if err := database.RunCustomMigration("0023_normalize_subscription_share_timestamps", func() error {
		if !db.Migrator().HasTable(&SubscriptionShare{}) {
			return nil
		}

		if err := db.Model(&SubscriptionShare{}).
			Where("expire_type <> ?", ExpireTypeDateTime).
			Update("expire_at", nil).Error; err != nil {
			return fmt.Errorf("清理非日期分享 expire_at 失败: %w", err)
		}

		if err := db.Model(&SubscriptionShare{}).
			Where("access_count <= ?", 0).
			Update("last_access_at", nil).Error; err != nil {
			return fmt.Errorf("清理未访问分享 last_access_at 失败: %w", err)
		}

		return nil
	}); err != nil {
		utils.Error("执行迁移 0023_normalize_subscription_share_timestamps 失败: %v", err)
	}

	// 初始化用户数据
	err := db.First(&User{}).Error
	if err == gorm.ErrRecordNotFound {
		adminPassword := "123456"
		if envPass := os.Getenv("SUBLINK_ADMIN_PASSWORD"); envPass != "" {
			adminPassword = envPass
		}
		admin := &User{
			Username: "admin",
			Password: adminPassword,
			Role:     "admin",
			Nickname: "管理员",
		}
		err = admin.Create()
		if err != nil {
			utils.Error("初始化添加用户数据失败")
		}
	} else {
		// Check if we need to update admin password from env
		if envPass := os.Getenv("SUBLINK_ADMIN_PASSWORD_REST"); envPass != "" {
			var admin User
			if err := db.First(&admin).Error; err == nil {
				// Update admin password
				updateUser := &User{Password: envPass}
				if err := admin.Set(updateUser); err != nil {
					utils.Error("Failed to update admin password from env: %v", err)
				} else {
					utils.Info("Admin password updated from environment variable")
				}
			}
		}
	}

	// 设置初始化标志为 true
	database.IsInitialized = true
	utils.Info("数据库初始化成功")
	return nil
}

func migrateScriptRemoteSyncFields(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	if !db.Migrator().HasTable(&Script{}) {
		return db.AutoMigrate(&Script{})
	}
	columns := []string{
		"source_url",
		"use_proxy",
		"proxy_link",
		"last_sync_at",
		"last_sync_status",
		"last_sync_error",
	}
	for _, col := range columns {
		if !db.Migrator().HasColumn(&Script{}, col) {
			if err := db.Migrator().AddColumn(&Script{}, col); err != nil {
				return fmt.Errorf("添加 scripts.%s 列失败: %w", col, err)
			}
		}
	}
	if err := db.Model(&Script{}).Where("source_url IS NULL").Update("source_url", "").Error; err != nil {
		return err
	}
	if err := db.Model(&Script{}).Where("use_proxy IS NULL").Update("use_proxy", false).Error; err != nil {
		return err
	}
	if err := db.Model(&Script{}).Where("proxy_link IS NULL").Update("proxy_link", "").Error; err != nil {
		return err
	}
	if err := db.Model(&Script{}).Where("last_sync_status IS NULL").Update("last_sync_status", "").Error; err != nil {
		return err
	}
	if err := db.Model(&Script{}).Where("last_sync_error IS NULL").Update("last_sync_error", "").Error; err != nil {
		return err
	}
	return nil
}

func migrateNodePurityTiersAndIPCache(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	if err := db.AutoMigrate(&LandingIPPurityCache{}); err != nil {
		return fmt.Errorf("迁移 landing_ip_purity_caches 表失败: %w", err)
	}
	if db.Migrator().HasTable(&Node{}) {
		nodeColumns := []string{"purity_score", "purity_tier", "purity_detail"}
		for _, col := range nodeColumns {
			if !db.Migrator().HasColumn(&Node{}, col) {
				if err := db.Migrator().AddColumn(&Node{}, col); err != nil {
					return fmt.Errorf("添加 nodes.%s 列失败: %w", col, err)
				}
			}
		}
		if !db.Migrator().HasIndex(&Node{}, "idx_nodes_purity_tier") {
			if err := db.Migrator().CreateIndex(&Node{}, "idx_nodes_purity_tier"); err != nil {
				return fmt.Errorf("创建索引 idx_nodes_purity_tier 失败: %w", err)
			}
		}
		if err := db.Model(&Node{}).Where("purity_score IS NULL").UpdateColumn("purity_score", -1).Error; err != nil {
			return err
		}
		if err := db.Model(&Node{}).Where("purity_tier IS NULL").UpdateColumn("purity_tier", "").Error; err != nil {
			return err
		}
		if err := db.Model(&Node{}).Where("purity_detail IS NULL").UpdateColumn("purity_detail", "").Error; err != nil {
			return err
		}
	}
	if db.Migrator().HasTable(&Subcription{}) {
		if !db.Migrator().HasColumn(&Subcription{}, "purity_tiers") {
			if err := db.Migrator().AddColumn(&Subcription{}, "purity_tiers"); err != nil {
				return fmt.Errorf("添加 subcriptions.purity_tiers 列失败: %w", err)
			}
		}
		if err := db.Table("subcriptions").Where("purity_tiers IS NULL").UpdateColumn("purity_tiers", "").Error; err != nil {
			return err
		}
	}

	if !db.Migrator().HasTable(&Node{}) {
		return nil
	}

	type backfillRow struct {
		ID            int
		FraudScore    int
		IsResidential bool
		IsBroadcast   bool
	}
	var rows []backfillRow
	if err := db.Model(&Node{}).
		Select("id", "fraud_score", "is_residential", "is_broadcast").
		Where("quality_status = ? AND fraud_score >= 0 AND (purity_tier = '' OR purity_tier IS NULL OR purity_score < 0)", QualityStatusSuccess).
		Find(&rows).Error; err != nil {
		return fmt.Errorf("查询存量已测质量节点失败: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}

	now := time.Now().UTC()
	if err := db.Transaction(func(tx *gorm.DB) error {
		for _, row := range rows {
			score, tier, detail := ComputeL1Purity(row.FraudScore, row.IsResidential, row.IsBroadcast, now)
			if err := tx.Model(&Node{}).Where("id = ?", row.ID).UpdateColumns(map[string]any{
				"purity_score":  score,
				"purity_tier":   tier,
				"purity_detail": detail,
			}).Error; err != nil {
				return fmt.Errorf("回填节点纯净度失败(id=%d): %w", row.ID, err)
			}
		}
		return nil
	}); err != nil {
		return err
	}

	utils.Info("迁移 0045 存量节点 L1 纯净度回填完成，共更新 %d 条已测节点", len(rows))
	return nil
}

func migrateTemplateSyncRuleBase(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	if !db.Migrator().HasTable(&Template{}) {
		return db.AutoMigrate(&Template{})
	}
	if !db.Migrator().HasColumn(&Template{}, "sync_rule_base") {
		if err := db.Migrator().AddColumn(&Template{}, "sync_rule_base"); err != nil {
			return fmt.Errorf("添加 templates.sync_rule_base 列失败: %w", err)
		}
	}
	if err := db.Table("templates").Where("sync_rule_base IS NULL").UpdateColumn("sync_rule_base", false).Error; err != nil {
		return fmt.Errorf("回填 templates.sync_rule_base 失败: %w", err)
	}
	return nil
}

func migrateDefaultQualityCheckURL(db *gorm.DB) error {
	if db == nil || !db.Migrator().HasTable(&NodeCheckProfile{}) || !db.Migrator().HasColumn(&NodeCheckProfile{}, "quality_check_url") {
		return nil
	}
	const (
		legacyFallbackQualityURL = "https://my.123169.xyz/v1/info"
		primaryQualityURL        = "https://my.ippure.com/v1/info"
	)
	res := db.Table("node_check_profiles").
		Where("LOWER(TRIM(quality_check_url)) = ?", legacyFallbackQualityURL).
		UpdateColumn("quality_check_url", primaryQualityURL)
	if res.Error != nil {
		return fmt.Errorf("升级 node_check_profiles.quality_check_url 失败: %w", res.Error)
	}
	if res.RowsAffected > 0 {
		utils.Info("迁移 0047 已将 %d 条节点检测策略的默认质量检测地址升级为 %s", res.RowsAffected, primaryQualityURL)
	}
	return nil
}

func migrateIncrementalQualityCheckFields(db *gorm.DB) error {
	if db == nil {
		return nil
	}

	// 1. nodes 表幂等新增 quality_check_at 列并回填存量已测成功节点
	if db.Migrator().HasTable(&Node{}) {
		if !db.Migrator().HasColumn(&Node{}, "quality_check_at") {
			if err := db.Migrator().AddColumn(&Node{}, "quality_check_at"); err != nil {
				return fmt.Errorf("添加 nodes.quality_check_at 列失败: %w", err)
			}
		}
		if err := db.Table("nodes").Where("quality_check_at IS NULL").UpdateColumn("quality_check_at", "").Error; err != nil {
			return fmt.Errorf("归一化 nodes.quality_check_at NULL 失败: %w", err)
		}

		type backfillRow struct {
			ID           int
			PurityDetail string
		}
		var rows []backfillRow
		if err := db.Table("nodes").
			Select("id", "purity_detail").
			Where("quality_status = ? AND (quality_check_at IS NULL OR quality_check_at = '')", QualityStatusSuccess).
			Find(&rows).Error; err != nil {
			return fmt.Errorf("查询存量已测质量节点失败: %w", err)
		}
		if len(rows) > 0 {
			fallbackNow := time.Now()
			if err := db.Transaction(func(tx *gorm.DB) error {
				for _, row := range rows {
					checkedTime := fallbackNow
					if parsed, ok := ParseQualityCheckTime("", row.PurityDetail); ok {
						checkedTime = parsed
					}
					formatted := FormatQualityCheckTime(checkedTime)
					if err := tx.Table("nodes").Where("id = ?", row.ID).UpdateColumn("quality_check_at", formatted).Error; err != nil {
						return fmt.Errorf("回填节点 quality_check_at 失败(id=%d): %w", row.ID, err)
					}
				}
				return nil
			}); err != nil {
				return err
			}
			utils.Info("迁移 0048 已回填 %d 条存量已测节点的 quality_check_at", len(rows))
		}
	}

	// 2. node_check_profiles 表幂等新增 skip_tested_quality 与 quality_cache_days 列并回填默认值
	if db.Migrator().HasTable(&NodeCheckProfile{}) {
		addedSkipCol := false
		if !db.Migrator().HasColumn(&NodeCheckProfile{}, "skip_tested_quality") {
			if err := db.Migrator().AddColumn(&NodeCheckProfile{}, "skip_tested_quality"); err != nil {
				return fmt.Errorf("添加 node_check_profiles.skip_tested_quality 列失败: %w", err)
			}
			addedSkipCol = true
		}
		if !db.Migrator().HasColumn(&NodeCheckProfile{}, "quality_cache_days") {
			if err := db.Migrator().AddColumn(&NodeCheckProfile{}, "quality_cache_days"); err != nil {
				return fmt.Errorf("添加 node_check_profiles.quality_cache_days 列失败: %w", err)
			}
		}

		if addedSkipCol {
			if err := db.Table("node_check_profiles").Where("skip_tested_quality IS NULL OR skip_tested_quality = ?", false).UpdateColumn("skip_tested_quality", true).Error; err != nil {
				return fmt.Errorf("回填 node_check_profiles.skip_tested_quality 失败: %w", err)
			}
		} else {
			if err := db.Table("node_check_profiles").Where("skip_tested_quality IS NULL").UpdateColumn("skip_tested_quality", true).Error; err != nil {
				return fmt.Errorf("回填 node_check_profiles.skip_tested_quality NULL 失败: %w", err)
			}
		}
		if err := db.Table("node_check_profiles").Where("quality_cache_days IS NULL OR quality_cache_days <= 0").UpdateColumn("quality_cache_days", DefaultQualityCacheDays).Error; err != nil {
			return fmt.Errorf("回填 node_check_profiles.quality_cache_days 失败: %w", err)
		}
	}

	return nil
}

// seedDefaultCountryRules 添加默认国家规则
func seedDefaultCountryRules(db *gorm.DB) error {
	utils.Info("开始添加默认国家规则")

	defaultRules := []CountryRule{
		// 常见地区 - 使用正则表达式
		{CountryCode: "HK", CountryName: "香港", Pattern: "(?i)香港|Hong Kong|🇭🇰|(?:^|[^a-zA-Z])(?-i:HK)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "TW", CountryName: "台湾", Pattern: "(?i)台湾|Taiwan|臺灣|🇹🇼|(?:^|[^a-zA-Z])(?-i:TW)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "JP", CountryName: "日本", Pattern: "(?i)日本|Japan|东京|Tokyo|大阪|Osaka|京都|Kyoto|名古屋|Nagoya|横滨|Yokohama|福冈|Fukuoka|札幌|Sapporo|神户|Kobe|🇯🇵|(?:^|[^a-zA-Z])(?-i:JP)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "SG", CountryName: "新加坡", Pattern: "(?i)新加坡|Singapore|狮城|🇸🇬|(?:^|[^a-zA-Z])(?-i:SG)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "US", CountryName: "美国", Pattern: "(?i)美国|United States|洛杉矶|Los Angeles|纽约|New York|旧金山|San Francisco|硅谷|Silicon Valley|西雅图|Seattle|芝加哥|Chicago|达拉斯|Dallas|迈阿密|Miami|华盛顿|Washington DC|波士顿|Boston|丹佛|Denver|亚特兰大|Atlanta|🇺🇸|(?:^|[^a-zA-Z])(?-i:US|USA|LA|NYC)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "KR", CountryName: "韩国", Pattern: "(?i)韩国|Korea|首尔|Seoul|🇰🇷|(?:^|[^a-zA-Z])(?-i:KR)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},

		// 其他亚洲地区
		{CountryCode: "MY", CountryName: "马来西亚", Pattern: "(?i)马来西亚|Malaysia|🇲🇾|(?:^|[^a-zA-Z])(?-i:MY)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "TH", CountryName: "泰国", Pattern: "(?i)泰国|Thailand|曼谷|Bangkok|🇹🇭|(?:^|[^a-zA-Z])(?-i:TH)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "PH", CountryName: "菲律宾", Pattern: "(?i)菲律宾|Philippines|🇵🇭|(?:^|[^a-zA-Z])(?-i:PH)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "VN", CountryName: "越南", Pattern: "(?i)越南|Vietnam|🇻🇳|(?:^|[^a-zA-Z])(?-i:VN)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "IN", CountryName: "印度", Pattern: "(?i)印度|India|孟买|Mumbai|🇮🇳|(?:^|[^a-zA-Z])(?-i:IN)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "ID", CountryName: "印度尼西亚", Pattern: "(?i)印度尼西亚|Indonesia|印尼|雅加达|Jakarta|🇮🇩|(?:^|[^a-zA-Z])(?-i:ID)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "BD", CountryName: "孟加拉国", Pattern: "(?i)孟加拉国|Bangladesh|孟加拉|达卡|Dhaka|🇧🇩|(?:^|[^a-zA-Z])(?-i:BD)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "PK", CountryName: "巴基斯坦", Pattern: "(?i)巴基斯坦|Pakistan|巴铁|卡拉奇|Karachi|伊斯兰堡|Islamabad|🇵🇰|(?:^|[^a-zA-Z])(?-i:PK)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "MO", CountryName: "澳门", Pattern: "(?i)澳门|Macao|Macau|🇲🇴|(?:^|[^a-zA-Z])(?-i:MO)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "KZ", CountryName: "哈萨克斯坦", Pattern: "(?i)哈萨克斯坦|Kazakhstan|哈萨克|阿拉木图|Almaty|🇰🇿|(?:^|[^a-zA-Z])(?-i:KZ)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},

		// 欧洲地区
		{CountryCode: "GB", CountryName: "英国", Pattern: "(?i)英国|United Kingdom|伦敦|London|🇬🇧|(?:^|[^a-zA-Z])(?-i:GB|UK)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "DE", CountryName: "德国", Pattern: "(?i)德国|Germany|法兰克福|Frankfurt|🇩🇪|(?:^|[^a-zA-Z])(?-i:DE)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "FR", CountryName: "法国", Pattern: "(?i)法国|France|巴黎|Paris|🇫🇷|(?:^|[^a-zA-Z])(?-i:FR)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "NL", CountryName: "荷兰", Pattern: "(?i)荷兰|Netherlands|阿姆斯特丹|Amsterdam|🇳🇱|(?:^|[^a-zA-Z])(?-i:NL)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "RU", CountryName: "俄罗斯", Pattern: "(?i)俄罗斯|Russia|莫斯科|Moscow|🇷🇺|(?:^|[^a-zA-Z])(?-i:RU)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},

		// 美洲其他地区
		{CountryCode: "CA", CountryName: "加拿大", Pattern: "(?i)加拿大|Canada|🇨🇦|(?:^|[^a-zA-Z])(?-i:CA)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "BR", CountryName: "巴西", Pattern: "(?i)巴西|Brazil|🇧🇷|(?:^|[^a-zA-Z])(?-i:BR)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "AR", CountryName: "阿根廷", Pattern: "(?i)阿根廷|Argentina|🇦🇷|(?:^|[^a-zA-Z])(?-i:AR)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "MX", CountryName: "墨西哥", Pattern: "(?i)墨西哥|Mexico|墨城|Mexico City|🇲🇽|(?:^|[^a-zA-Z])(?-i:MX)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "CL", CountryName: "智利", Pattern: "(?i)智利|Chile|圣地亚哥|Santiago|🇨🇱|(?:^|[^a-zA-Z])(?-i:CL)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "CO", CountryName: "哥伦比亚", Pattern: "(?i)哥伦比亚|Colombia|波哥大|Bogota|🇨🇴|(?:^|[^a-zA-Z])(?-i:CO)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},

		// 大洋洲
		{CountryCode: "AU", CountryName: "澳大利亚", Pattern: "(?i)澳大利亚|澳洲|Australia|悉尼|墨尔本|Sydney|Melbourne|🇦🇺|(?:^|[^a-zA-Z])(?-i:AU)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "NZ", CountryName: "新西兰", Pattern: "(?i)新西兰|New Zealand|🇳🇿|(?:^|[^a-zA-Z])(?-i:NZ)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},

		// 中东
		{CountryCode: "TR", CountryName: "土耳其", Pattern: "(?i)土耳其|Turkey|🇹🇷|(?:^|[^a-zA-Z])(?-i:TR)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "AE", CountryName: "阿联酋", Pattern: "(?i)阿联酋|迪拜|Dubai|🇦🇪|(?:^|[^a-zA-Z])(?-i:UAE)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "IL", CountryName: "以色列", Pattern: "(?i)以色列|Israel|特拉维夫|Tel Aviv|耶路撒冷|Jerusalem|🇮🇱|(?:^|[^a-zA-Z])(?-i:IL)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "SA", CountryName: "沙特阿拉伯", Pattern: "(?i)沙特阿拉伯|沙特|Saudi Arabia|Saudi|利雅得|Riyadh|🇸🇦|(?:^|[^a-zA-Z])(?-i:SA)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "QA", CountryName: "卡塔尔", Pattern: "(?i)卡塔尔|Qatar|多哈|Doha|🇶🇦|(?:^|[^a-zA-Z])(?-i:QA)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "KW", CountryName: "科威特", Pattern: "(?i)科威特|Kuwait|🇰🇼|(?:^|[^a-zA-Z])(?-i:KW)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},

		// 中国大陆
		{CountryCode: "CN", CountryName: "中国", Pattern: "(?i)中国|China|大陆|Mainland|(?:^|[^a-zA-Z])(?-i:CN)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},

		// 非洲地区
		{CountryCode: "ZA", CountryName: "南非", Pattern: "(?i)南非|South Africa|约翰内斯堡|Johannesburg|开普敦|Cape Town|🇿🇦|(?:^|[^a-zA-Z])(?-i:ZA)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "EG", CountryName: "埃及", Pattern: "(?i)埃及|Egypt|开罗|Cairo|🇪🇬|(?:^|[^a-zA-Z])(?-i:EG)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "NG", CountryName: "尼日利亚", Pattern: "(?i)尼日利亚|Nigeria|拉各斯|Lagos|🇳🇬|(?:^|[^a-zA-Z])(?-i:NG)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "KE", CountryName: "肯尼亚", Pattern: "(?i)肯尼亚|Kenya|内罗毕|Nairobi|🇰🇪|(?:^|[^a-zA-Z])(?-i:KE)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},

		// 其他欧洲国家
		{CountryCode: "IT", CountryName: "意大利", Pattern: "(?i)意大利|Italy|🇮🇹|(?:^|[^a-zA-Z])(?-i:IT)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "ES", CountryName: "西班牙", Pattern: "(?i)西班牙|Spain|🇪🇸|(?:^|[^a-zA-Z])(?-i:ES)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "SE", CountryName: "瑞典", Pattern: "(?i)瑞典|Sweden|🇸🇪|(?:^|[^a-zA-Z])(?-i:SE)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "CH", CountryName: "瑞士", Pattern: "(?i)瑞士|Switzerland|🇨🇭|(?:^|[^a-zA-Z])(?-i:CH)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "PL", CountryName: "波兰", Pattern: "(?i)波兰|Poland|🇵🇱|(?:^|[^a-zA-Z])(?-i:PL)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "PT", CountryName: "葡萄牙", Pattern: "(?i)葡萄牙|Portugal|里斯本|Lisbon|🇵🇹|(?:^|[^a-zA-Z])(?-i:PT)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "IE", CountryName: "爱尔兰", Pattern: "(?i)爱尔兰|Ireland|都柏林|Dublin|🇮🇪|(?:^|[^a-zA-Z])(?-i:IE)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "NO", CountryName: "挪威", Pattern: "(?i)挪威|Norway|奥斯陆|Oslo|🇳🇴|(?:^|[^a-zA-Z])(?-i:NO)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "FI", CountryName: "芬兰", Pattern: "(?i)芬兰|Finland|赫尔辛基|Helsinki|🇫🇮|(?:^|[^a-zA-Z])(?-i:FI)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "DK", CountryName: "丹麦", Pattern: "(?i)丹麦|Denmark|哥本哈根|Copenhagen|🇩🇰|(?:^|[^a-zA-Z])(?-i:DK)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "AT", CountryName: "奥地利", Pattern: "(?i)奥地利|Austria|维也纳|Vienna|🇦🇹|(?:^|[^a-zA-Z])(?-i:AT)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "BE", CountryName: "比利时", Pattern: "(?i)比利时|Belgium|布鲁塞尔|Brussels|🇧🇪|(?:^|[^a-zA-Z])(?-i:BE)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "GR", CountryName: "希腊", Pattern: "(?i)希腊|Greece|雅典|Athens|🇬🇷|(?:^|[^a-zA-Z])(?-i:GR)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "CZ", CountryName: "捷克", Pattern: "(?i)捷克|Czech|Czechia|布拉格|Prague|🇨🇿|(?:^|[^a-zA-Z])(?-i:CZ)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "RO", CountryName: "罗马尼亚", Pattern: "(?i)罗马尼亚|Romania|布加勒斯特|Bucharest|🇷🇴|(?:^|[^a-zA-Z])(?-i:RO)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "UA", CountryName: "乌克兰", Pattern: "(?i)乌克兰|Ukraine|基辅|Kiev|Kyiv|🇺🇦|(?:^|[^a-zA-Z])(?-i:UA)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "HU", CountryName: "匈牙利", Pattern: "(?i)匈牙利|Hungary|布达佩斯|Budapest|🇭🇺|(?:^|[^a-zA-Z])(?-i:HU)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "HR", CountryName: "克罗地亚", Pattern: "(?i)克罗地亚|Croatia|萨格勒布|Zagreb|🇭🇷|(?:^|[^a-zA-Z])(?-i:HR)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "RS", CountryName: "塞尔维亚", Pattern: "(?i)塞尔维亚|Serbia|贝尔格莱德|Belgrade|🇷🇸|(?:^|[^a-zA-Z])(?-i:RS)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "BG", CountryName: "保加利亚", Pattern: "(?i)保加利亚|Bulgaria|索非亚|Sofia|🇧🇬|(?:^|[^a-zA-Z])(?-i:BG)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "SK", CountryName: "斯洛伐克", Pattern: "(?i)斯洛伐克|Slovakia|布拉迪斯拉发|Bratislava|🇸🇰|(?:^|[^a-zA-Z])(?-i:SK)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "SI", CountryName: "斯洛文尼亚", Pattern: "(?i)斯洛文尼亚|Slovenia|卢布尔雅那|Ljubljana|🇸🇮|(?:^|[^a-zA-Z])(?-i:SI)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "LU", CountryName: "卢森堡", Pattern: "(?i)卢森堡|Luxembourg|🇱🇺|(?:^|[^a-zA-Z])(?-i:LU)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		// IS 代码段用大写边界限定，避免误匹配 Paris/Bristol/Island 等含 "is" 的名称
		{CountryCode: "IS", CountryName: "冰岛", Pattern: `(?i)冰岛|Iceland|雷克雅未克|Reykjavik|🇮🇸|(?:^|[^a-zA-Z])(?-i:IS)(?:[^a-zA-Z]|$)`, Priority: 0, Enabled: true},

		// 波罗的海地区
		{CountryCode: "EE", CountryName: "爱沙尼亚", Pattern: "(?i)爱沙尼亚|Estonia|塔林|Tallinn|🇪🇪|(?:^|[^a-zA-Z])(?-i:EE)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "LV", CountryName: "拉脱维亚", Pattern: "(?i)拉脱维亚|Latvia|里加|Riga|🇱🇻|(?:^|[^a-zA-Z])(?-i:LV)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
		{CountryCode: "LT", CountryName: "立陶宛", Pattern: "(?i)立陶宛|Lithuania|维尔纽斯|Vilnius|🇱🇹|(?:^|[^a-zA-Z])(?-i:LT)(?:[^a-zA-Z]|$)", Priority: 0, Enabled: true},
	}

	addedCount := 0
	for _, rule := range defaultRules {
		// 检查是否已存在相同的规则（基于国家代码和匹配模式）
		var exists CountryRule
		err := db.Where("country_code = ? AND pattern = ?",
			rule.CountryCode, rule.Pattern).First(&exists).Error

		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				// 规则不存在，创建新规则
				if err := db.Create(&rule).Error; err != nil {
					utils.Warn("添加默认国家规则失败 [%s - %s]: %v", rule.CountryCode, rule.CountryName, err)
					continue
				}
				addedCount++
			} else {
				// 其他数据库错误
				utils.Warn("查询国家规则失败 [%s]: %v", rule.CountryCode, err)
			}
		}
		// 规则已存在，跳过
	}

	if addedCount > 0 {
		utils.Info("成功添加 %d 条默认国家规则", addedCount)
	} else {
		utils.Info("默认国家规则已存在，无需添加")
	}

	return nil
}

// migratePurgePoisonedA15PurityCache 清理旧版算法污染的 A·15 及无真实 IPPure 的缓存记录，并重置对应节点免测时间戳以触发 v2 重测。
func migratePurgePoisonedA15PurityCache(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	var deletedCaches int64
	if db.Migrator().HasTable(&LandingIPPurityCache{}) {
		res := db.Table("landing_ip_purity_caches").
			Where(`COALESCE(report_json, '') NOT LIKE '%"version":2%' AND ((purity_tier = 'A' AND purity_score = 15) OR COALESCE(report_json, '') NOT LIKE '%"ippure":%')`).
			Delete(&LandingIPPurityCache{})
		if res.Error != nil {
			return fmt.Errorf("清理被污染的 landing_ip_purity_caches 失败: %w", res.Error)
		}
		deletedCaches = res.RowsAffected
	}

	var resetNodes int64
	if db.Migrator().HasTable(&Node{}) && db.Migrator().HasColumn(&Node{}, "quality_check_at") {
		res := db.Table("nodes").
			Where(`(purity_tier = 'A' AND purity_score = 15 AND COALESCE(purity_detail, '') NOT LIKE '%"version":2%') OR (COALESCE(purity_detail, '') != '' AND COALESCE(purity_detail, '') NOT LIKE '%"version":2%' AND COALESCE(purity_detail, '') NOT LIKE '%"ippure":%')`).
			UpdateColumn("quality_check_at", "")
		if res.Error != nil {
			return fmt.Errorf("重置受污染节点 quality_check_at 失败: %w", res.Error)
		}
		resetNodes = res.RowsAffected
	}

	utils.Info("迁移 0049 完成：清理受污染纯净度缓存 %d 条，重置待 v2 重测节点 %d 个", deletedCaches, resetNodes)
	return nil
}

// migrateAirportCircuitBreakerAndRecalibrateV21 补齐机场熔断列并对存量全挂机场初始熔断，同时清理机房旧缓存触发 Purity v2.1 重算并归一化小写国家码。
func migrateAirportCircuitBreakerAndRecalibrateV21(db *gorm.DB) error {
	if db == nil {
		return nil
	}

	// 1. 幂等补齐 airports 熔断与拉取状态列，并对存量已启用机场做初始健康评估
	if db.Migrator().HasTable(&Airport{}) {
		airportCols := []struct {
			col   string
			field string
		}{
			{"circuit_broken", "CircuitBroken"},
			{"circuit_reason", "CircuitReason"},
			{"circuit_broken_at", "CircuitBrokenAt"},
			{"last_pull_status", "LastPullStatus"},
			{"last_pull_error", "LastPullError"},
		}
		for _, c := range airportCols {
			if !db.Migrator().HasColumn(&Airport{}, c.col) {
				if err := db.Migrator().AddColumn(&Airport{}, c.field); err != nil {
					return fmt.Errorf("添加 airports.%s 列失败: %w", c.col, err)
				}
			}
		}

		if db.Migrator().HasTable(&Node{}) {
			var enabledAirports []Airport
			if err := db.Where("enabled = ?", true).Find(&enabledAirports).Error; err != nil {
				return fmt.Errorf("查询存量已启用机场失败: %w", err)
			}
			now := time.Now()
			tripped := 0
			for _, ap := range enabledAirports {
				if ap.CircuitBroken {
					continue
				}
				total, alive, untested, err := countAirportNodesHealthFromDB(db, ap.ID)
				if err != nil {
					return fmt.Errorf("评估机场(id=%d)节点健康失败: %w", ap.ID, err)
				}
				if total > 0 && alive == 0 && untested == 0 {
					reason := fmt.Sprintf("全节点不可用 (0/%d 连通)", total)
					if err := db.Table("airports").Where("id = ?", ap.ID).UpdateColumns(map[string]any{
						"circuit_broken":    true,
						"circuit_reason":    reason,
						"circuit_broken_at": &now,
					}).Error; err != nil {
						return fmt.Errorf("初始化熔断机场(id=%d)失败: %w", ap.ID, err)
					}
					tripped++
				}
			}
			if tripped > 0 {
				utils.Info("迁移 0050：已对 %d 个全节点不可用的存量机场自动启用熔断保护", tripped)
			}
		}
	}

	// 2. 清理非家宽（机房）落地 IP 纯净度缓存并重置对应节点免测时间戳，方便上线后立即以 Purity v2.1 重刷
	var deletedCaches int64
	dcIPSet := make(map[string]struct{})
	if db.Migrator().HasTable(&Node{}) && db.Migrator().HasColumn(&Node{}, "is_residential") && db.Migrator().HasColumn(&Node{}, "landing_ip") {
		var dcIPs []string
		if err := db.Model(&Node{}).
			Distinct("landing_ip").
			Where("is_residential = ? AND COALESCE(landing_ip, '') != ''", false).
			Pluck("landing_ip", &dcIPs).Error; err != nil {
			return fmt.Errorf("查询机房落地 IP 失败: %w", err)
		}
		for _, ip := range dcIPs {
			trimmed := strings.TrimSpace(ip)
			if trimmed != "" {
				dcIPSet[trimmed] = struct{}{}
			}
		}
	}
	if db.Migrator().HasTable(&LandingIPPurityCache{}) {
		q := db.Table("landing_ip_purity_caches").
			Where(`COALESCE(report_json, '') LIKE '%"isResidential":false%' OR COALESCE(report_json, '') LIKE '%"networkType":"datacenter"%'`)
		if len(dcIPSet) > 0 {
			ips := make([]string, 0, len(dcIPSet))
			for ip := range dcIPSet {
				ips = append(ips, ip)
			}
			q = q.Or("landing_ip IN ?", ips)
		}
		res := q.Delete(&LandingIPPurityCache{})
		if res.Error != nil {
			return fmt.Errorf("清理机房 landing_ip_purity_caches 失败: %w", res.Error)
		}
		deletedCaches = res.RowsAffected
	}

	var resetNodes int64
	if db.Migrator().HasTable(&Node{}) && db.Migrator().HasColumn(&Node{}, "is_residential") && db.Migrator().HasColumn(&Node{}, "quality_check_at") {
		res := db.Table("nodes").
			Where("is_residential = ? AND COALESCE(landing_ip, '') != '' AND COALESCE(quality_check_at, '') != ''", false).
			UpdateColumn("quality_check_at", "")
		if res.Error != nil {
			return fmt.Errorf("重置机房节点 quality_check_at 失败: %w", res.Error)
		}
		resetNodes = res.RowsAffected
	}

	// 3. 归一化存量 2 位小写国家码（如 "us" -> "US"）
	var normalizedCountry int
	if db.Migrator().HasTable(&Node{}) && db.Migrator().HasColumn(&Node{}, "link_country") {
		var countryRows []struct {
			ID          int
			LinkCountry string
		}
		if err := db.Model(&Node{}).Select("id", "link_country").Where("COALESCE(link_country, '') != ''").Find(&countryRows).Error; err == nil {
			for _, r := range countryRows {
				trimmed := strings.TrimSpace(r.LinkCountry)
				if len(trimmed) == 2 {
					upper := strings.ToUpper(trimmed)
					if upper != r.LinkCountry {
						if err := db.Model(&Node{}).Where("id = ?", r.ID).UpdateColumn("link_country", upper).Error; err == nil {
							normalizedCountry++
						}
					}
				}
			}
		}
	}

	utils.Info("迁移 0050 完成：清理机房纯净度缓存 %d 条，重置待 v2.1 重算机房节点 %d 个，归一化国家码 %d 个", deletedCaches, resetNodes, normalizedCountry)
	return nil
}

// migrateRecalibratePurityV22DeParanoia 执行 Purity v2.2 去玄学化迁移：
// 1. 修正早期 v1 缓存外层遗留的 purity_score < 0（如 S · -1）为 0；
// 2. 定向清除受 S5H/InterServer/Barracuda 邮件表一票死刑、B·34 硬封顶扎堆、RIR 429 空注册国及 /24 1~2 邻居断层影响的缓存，并重置对应节点免测时间戳以触发 v2.2 重刷。
func migrateRecalibratePurityV22DeParanoia(db *gorm.DB) error {
	if db == nil {
		return nil
	}

	var fixedNegCache, fixedNegNodes int64
	if db.Migrator().HasTable(&LandingIPPurityCache{}) {
		res := db.Table("landing_ip_purity_caches").
			Where("purity_score < 0 AND COALESCE(purity_tier, '') != ''").
			UpdateColumn("purity_score", 0)
		if res.Error != nil {
			return fmt.Errorf("迁移 0051 修复负分缓存失败: %w", res.Error)
		}
		fixedNegCache = res.RowsAffected
	}
	if db.Migrator().HasTable(&Node{}) && db.Migrator().HasColumn(&Node{}, "purity_score") && db.Migrator().HasColumn(&Node{}, "purity_tier") {
		res := db.Table("nodes").
			Where("purity_score < 0 AND COALESCE(purity_tier, '') != ''").
			UpdateColumn("purity_score", 0)
		if res.Error != nil {
			return fmt.Errorf("迁移 0051 修复节点负分失败: %w", res.Error)
		}
		fixedNegNodes = res.RowsAffected
	}

	affectedIPs := make([]string, 0, 128)
	if db.Migrator().HasTable(&LandingIPPurityCache{}) {
		const cond = `(purity_tier = 'B' AND purity_score = 34)
			OR COALESCE(report_json, '') LIKE '%"S5H"%'
			OR COALESCE(report_json, '') LIKE '%"InterServer"%'
			OR COALESCE(report_json, '') LIKE '%"Barracuda"%'
			OR COALESCE(report_json, '') LIKE '%"regCountry":""%'
			OR COALESCE(report_json, '') LIKE '%"cidrHitsIn24":1%'
			OR COALESCE(report_json, '') LIKE '%"cidrHitsIn24":2%'`

		if err := db.Table("landing_ip_purity_caches").
			Where(cond).
			Pluck("landing_ip", &affectedIPs).Error; err != nil {
			return fmt.Errorf("迁移 0051 查询受影响缓存 IP 失败: %w", err)
		}

		if len(affectedIPs) > 0 {
			if err := db.Table("landing_ip_purity_caches").
				Where("landing_ip IN ?", affectedIPs).
				Delete(&LandingIPPurityCache{}).Error; err != nil {
				return fmt.Errorf("迁移 0051 删除受影响缓存失败: %w", err)
			}
		}
	}

	var resetNodes int64
	if len(affectedIPs) > 0 && db.Migrator().HasTable(&Node{}) && db.Migrator().HasColumn(&Node{}, "landing_ip") && db.Migrator().HasColumn(&Node{}, "quality_check_at") {
		res := db.Table("nodes").
			Where("landing_ip IN ? AND COALESCE(quality_check_at, '') != ''", affectedIPs).
			UpdateColumn("quality_check_at", "")
		if res.Error != nil {
			return fmt.Errorf("迁移 0051 重置受影响节点免测时间失败: %w", res.Error)
		}
		resetNodes = res.RowsAffected
	}

	utils.Info("迁移 0051 完成：修复负分缓存 %d 条/节点 %d 个，定向清洗待 v2.2 重算缓存 %d 条，重置对应节点 %d 个",
		fixedNegCache, fixedNegNodes, len(affectedIPs), resetNodes)
	return nil
}

// migrateReclassifyFlClashPlatformSubLogs 将历史 sub_logs 中由 Concord FlClash 桌面端
// （如 "clash/v0.9.6 clash-verge Platform/windows"）产生且尚未标记为 FlClash 的记录
// 重分类为 FlClash；保留 Bettbox 优先级并在缓存已加载时同步更新。
func migrateReclassifyFlClashPlatformSubLogs(db *gorm.DB) error {
	if db == nil || !db.Migrator().HasTable(&SubLogs{}) || !db.Migrator().HasColumn(&SubLogs{}, "ua") || !db.Migrator().HasColumn(&SubLogs{}, "client") {
		return nil
	}
	res := db.Table("sub_logs").
		Where("LOWER(ua) LIKE ? AND LOWER(ua) NOT LIKE ? AND COALESCE(client, '') <> ?", "%clash-verge platform/%", "%bettbox%", "FlClash").
		UpdateColumn("client", "FlClash")
	if res.Error != nil {
		return fmt.Errorf("重分类 sub_logs.client 为 FlClash 失败: %w", res.Error)
	}
	if res.RowsAffected > 0 {
		if db == database.DB && subLogsCache != nil && subLogsCache.Count() > 0 {
			for _, entry := range subLogsCache.GetAll() {
				lowerUA := strings.ToLower(entry.UA)
				if strings.Contains(lowerUA, "clash-verge platform/") && !strings.Contains(lowerUA, "bettbox") && entry.Client != "FlClash" {
					entry.Client = "FlClash"
					subLogsCache.Set(entry.ID, entry)
				}
			}
		}
		utils.Info("迁移 0052 已将 %d 条含 clash-verge Platform/ 的历史订阅日志重分类为 FlClash", res.RowsAffected)
	}
	return nil
}
