package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sublink/cache"
	"sublink/database"
	"sublink/utils"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
)

const (
	DecoyScopeAll          = "all"
	DecoyScopeSubscription = "subscription"
	DecoyScopeShare        = "share"

	DecoyMatchIPCIDR      = "ip_cidr"
	DecoyMatchAutoScraper = "auto_scraper"

	DecoyTargetGroups       = "groups"
	DecoyTargetSubscription = "subscription"

	DefaultDecoyUpdateIntervalHours = 72
)

// DecoyRule 传统分享订阅的定向诱饵分流 / 影子投喂规则
type DecoyRule struct {
	ID                   int        `gorm:"primaryKey" json:"id"`
	Name                 string     `gorm:"size:120;not null" json:"name"`
	Enabled              bool       `gorm:"not null;index" json:"enabled"`
	Priority             int        `gorm:"not null;index" json:"priority"`
	ScopeType            string     `gorm:"size:32;default:'all';index" json:"scopeType"` // all | subscription | share
	SubscriptionID       int        `gorm:"default:0;index" json:"subscriptionId"`
	ShareID              int        `gorm:"default:0;index" json:"shareId"`
	MatchType            string     `gorm:"size:32;not null;index" json:"matchType"` // ip_cidr | auto_scraper
	IPList               string     `gorm:"column:ip_list;type:text" json:"ipList"`
	ExcludeIPList        string     `gorm:"column:exclude_ip_list;type:text" json:"excludeIpList"`
	NonChinaOnly         bool       `gorm:"not null" json:"nonChinaOnly"`
	BareUAs              string     `gorm:"column:bare_uas;type:text" json:"bareUAs"`
	MinHitCount          int        `gorm:"default:0" json:"minHitCount"`
	TargetType           string     `gorm:"size:32;not null" json:"targetType"` // groups | subscription
	TargetGroupsJSON     string     `gorm:"column:target_groups_json;type:text" json:"-"`
	TargetGroups         []string   `gorm:"-" json:"targetGroups"`
	TargetSubscriptionID int        `gorm:"default:0" json:"targetSubscriptionId"`
	UpdateIntervalHours  int        `gorm:"not null" json:"updateIntervalHours"`
	HitCount             int64      `gorm:"default:0" json:"hitCount"`
	LastHitAt            *time.Time `json:"lastHitAt"`
	Remark               string     `gorm:"size:500" json:"remark"`
	CreatedAt            time.Time  `json:"createdAt"`
	UpdatedAt            time.Time  `json:"updatedAt"`
}

func (DecoyRule) TableName() string {
	return "decoy_rules"
}

var (
	decoyRuleCache       *cache.MapCache[int, DecoyRule]
	decoyRuleCacheLoaded atomic.Bool
	decoyHitWG           sync.WaitGroup
)

func init() {
	decoyRuleCache = newDecoyRuleCache()
}

func newDecoyRuleCache() *cache.MapCache[int, DecoyRule] {
	return cache.NewMapCache(func(r DecoyRule) int { return r.ID })
}

// cloneDecoyRule 复制规则及其切片字段，避免并发读写缓存中的 TargetGroups 切片发生数据竞争。
func cloneDecoyRule(r DecoyRule) DecoyRule {
	if len(r.TargetGroups) > 0 {
		groups := make([]string, len(r.TargetGroups))
		copy(groups, r.TargetGroups)
		r.TargetGroups = groups
	} else {
		r.TargetGroups = []string{}
	}
	if r.LastHitAt != nil {
		t := *r.LastHitAt
		r.LastHitAt = &t
	}
	return r
}

func (r *DecoyRule) hydrateTargetGroups() {
	if strings.TrimSpace(r.TargetGroupsJSON) == "" {
		r.TargetGroups = []string{}
		return
	}
	var groups []string
	if err := json.Unmarshal([]byte(r.TargetGroupsJSON), &groups); err != nil {
		r.TargetGroups = []string{}
		return
	}
	r.TargetGroups = sanitizeDecoyTargetGroups(groups)
}

func (r *DecoyRule) syncTargetGroupsJSON() error {
	clean := sanitizeDecoyTargetGroups(r.TargetGroups)
	r.TargetGroups = clean
	encoded, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	r.TargetGroupsJSON = string(encoded)
	return nil
}

func sanitizeDecoyTargetGroups(groups []string) []string {
	if len(groups) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(groups))
	out := make([]string, 0, len(groups))
	for _, g := range groups {
		trimmed := strings.TrimSpace(g)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

// NormalizeDecoyIPEntry 规范化单个 IP 或 CIDR 条目（IPv4-mapped IPv6 自动还原为标准 IPv4）。
func NormalizeDecoyIPEntry(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("IP/CIDR 不能为空")
	}
	if strings.Contains(trimmed, "/") {
		prefix, err := netip.ParsePrefix(trimmed)
		if err != nil {
			return "", fmt.Errorf("无效的 CIDR 格式: %s", trimmed)
		}
		if prefix.Addr().Is4In6() {
			bits := prefix.Bits() - 96
			if bits < 0 {
				bits = 0
			}
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), bits)
		}
		return prefix.Masked().String(), nil
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return "", fmt.Errorf("无效的 IP 格式: %s", trimmed)
	}
	return addr.Unmap().String(), nil
}

// SplitAndNormalizeDecoyIPList 拆分并去重规范化 IP/CIDR 列表。
func SplitAndNormalizeDecoyIPList(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return []string{}, nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == ';' || r == '，'
	})
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		norm, err := NormalizeDecoyIPEntry(trimmed)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[norm]; exists {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out, nil
}

// AfterFind 在 GORM 查询后自动还原 TargetGroups 切片。
func (r *DecoyRule) AfterFind(_ *gorm.DB) error {
	r.hydrateTargetGroups()
	return nil
}

// BeforeSave 在 GORM 写入前同步 TargetGroupsJSON 并规范化零值时间戳。
func (r *DecoyRule) BeforeSave(_ *gorm.DB) error {
	if err := r.syncTargetGroupsJSON(); err != nil {
		return err
	}
	if r.LastHitAt != nil && r.LastHitAt.IsZero() {
		r.LastHitAt = nil
	}
	return nil
}

// NormalizeAndValidate 规范化并校验规则字段。
func (r *DecoyRule) NormalizeAndValidate() error {
	if r == nil {
		return errors.New("规则不能为空")
	}

	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		return errors.New("规则名称不能为空")
	}

	r.ScopeType = strings.ToLower(strings.TrimSpace(r.ScopeType))
	if r.ScopeType == "" {
		r.ScopeType = DecoyScopeAll
	}
	switch r.ScopeType {
	case DecoyScopeAll:
		r.SubscriptionID = 0
		r.ShareID = 0
	case DecoyScopeSubscription:
		if r.SubscriptionID <= 0 {
			return errors.New("订阅级作用域必须指定有效的 subscriptionId")
		}
		r.ShareID = 0
	case DecoyScopeShare:
		if r.ShareID <= 0 {
			return errors.New("分享级作用域必须指定有效的 shareId")
		}
		if r.SubscriptionID <= 0 && database.DB != nil {
			if share, err := GetSubscriptionShareByID(r.ShareID); err == nil && share != nil {
				r.SubscriptionID = share.SubscriptionID
			}
		}
	default:
		return fmt.Errorf("不支持的作用域类型: %s", r.ScopeType)
	}

	r.MatchType = strings.ToLower(strings.TrimSpace(r.MatchType))
	switch r.MatchType {
	case DecoyMatchIPCIDR:
		entries, err := SplitAndNormalizeDecoyIPList(r.IPList)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return errors.New("IP/CIDR 规则至少需要配置一个有效的 IP 或网段")
		}
		joined := strings.Join(entries, "\n")
		if !utils.IpFormatValidation(joined) {
			return errors.New("IP/CIDR 列表格式校验失败")
		}
		r.IPList = joined
	case DecoyMatchAutoScraper:
		if r.MinHitCount < 0 {
			return errors.New("minHitCount 不能为负数")
		}
		r.BareUAs = strings.TrimSpace(r.BareUAs)
		if r.BareUAs == "" && r.MinHitCount == 0 {
			return errors.New("自动爬虫规则至少需配置裸程序 UA 列表或累计访问次数阈值")
		}
	default:
		return fmt.Errorf("不支持的匹配方式: %s", r.MatchType)
	}

	if strings.TrimSpace(r.ExcludeIPList) != "" {
		excludeEntries, err := SplitAndNormalizeDecoyIPList(r.ExcludeIPList)
		if err != nil {
			return fmt.Errorf("排除白名单 IP/CIDR 格式无效: %w", err)
		}
		if len(excludeEntries) > 0 {
			joinedExclude := strings.Join(excludeEntries, "\n")
			if !utils.IpFormatValidation(joinedExclude) {
				return errors.New("排除白名单 IP/CIDR 列表格式校验失败")
			}
			r.ExcludeIPList = joinedExclude
		} else {
			r.ExcludeIPList = ""
		}
	} else {
		r.ExcludeIPList = ""
	}

	r.TargetType = strings.ToLower(strings.TrimSpace(r.TargetType))
	switch r.TargetType {
	case DecoyTargetGroups:
		r.TargetGroups = sanitizeDecoyTargetGroups(r.TargetGroups)
		if len(r.TargetGroups) == 0 {
			return errors.New("节点分组投喂目标至少需要选择一个分组")
		}
		r.TargetSubscriptionID = 0
	case DecoyTargetSubscription:
		if r.TargetSubscriptionID <= 0 {
			return errors.New("订阅投喂目标必须指定有效的 targetSubscriptionId")
		}
		if (r.ScopeType == DecoyScopeSubscription || r.ScopeType == DecoyScopeShare) &&
			r.SubscriptionID > 0 && r.TargetSubscriptionID == r.SubscriptionID {
			return errors.New("目标订阅不能与当前作用域订阅相同，禁止自循环投喂")
		}
		r.TargetGroups = []string{}
	default:
		return fmt.Errorf("不支持的投喂目标类型: %s", r.TargetType)
	}

	if r.UpdateIntervalHours < 0 {
		return errors.New("updateIntervalHours 不能为负数")
	}

	r.Remark = strings.TrimSpace(r.Remark)
	return r.syncTargetGroupsJSON()
}

// InitDecoyRulesCache 初始化诱饵规则缓存并注册到缓存管理器。
func InitDecoyRulesCache() error {
	utils.Info("开始加载诱饵分流规则到缓存")
	var rules []DecoyRule
	if database.DB != nil {
		if err := database.DB.Order("priority ASC, id ASC").Find(&rules).Error; err != nil {
			return err
		}
	}
	cloned := make([]DecoyRule, len(rules))
	for i := range rules {
		rules[i].hydrateTargetGroups()
		cloned[i] = cloneDecoyRule(rules[i])
	}
	decoyRuleCache.LoadAll(cloned)
	decoyRuleCacheLoaded.Store(true)
	utils.Info("诱饵分流规则缓存初始化完成，共加载 %d 条记录", decoyRuleCache.Count())

	cache.Manager.Register("decoy_rules", decoyRuleCache)
	return nil
}

// ResetDecoyRulesCache 重置内存缓存（供测试隔离使用）。
func ResetDecoyRulesCache() {
	decoyRuleCache = newDecoyRuleCache()
	decoyRuleCacheLoaded.Store(false)
}

func sortDecoyRules(rules []DecoyRule) []DecoyRule {
	out := make([]DecoyRule, len(rules))
	for i := range rules {
		out[i] = cloneDecoyRule(rules[i])
	}
	// 按 priority ASC, id ASC 排序
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].Priority < out[i].Priority || (out[j].Priority == out[i].Priority && out[j].ID < out[i].ID) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// ListDecoyRules 获取所有诱饵规则（按 priority ASC, id ASC 排序）。
func ListDecoyRules() []DecoyRule {
	if !decoyRuleCacheLoaded.Load() && database.DB != nil {
		var rules []DecoyRule
		if err := database.DB.Order("priority ASC, id ASC").Find(&rules).Error; err == nil {
			cloned := make([]DecoyRule, len(rules))
			for i := range rules {
				rules[i].hydrateTargetGroups()
				cloned[i] = cloneDecoyRule(rules[i])
			}
			decoyRuleCache.LoadAll(cloned)
			decoyRuleCacheLoaded.Store(true)
			return sortDecoyRules(cloned)
		}
	}
	return sortDecoyRules(decoyRuleCache.GetAll())
}

// GetDecoyRuleByID 按 ID 获取诱饵规则（优先从缓存读取）。
func GetDecoyRuleByID(id int) (*DecoyRule, error) {
	if id <= 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if cached, ok := decoyRuleCache.Get(id); ok {
		cloned := cloneDecoyRule(cached)
		return &cloned, nil
	}
	if database.DB == nil {
		return nil, gorm.ErrRecordNotFound
	}
	var rule DecoyRule
	if err := database.DB.First(&rule, id).Error; err != nil {
		return nil, err
	}
	rule.hydrateTargetGroups()
	decoyRuleCache.Set(rule.ID, cloneDecoyRule(rule))
	cloned := cloneDecoyRule(rule)
	return &cloned, nil
}

// Create 创建诱饵规则（Write-Through）。
func (r *DecoyRule) Create() error {
	if err := r.NormalizeAndValidate(); err != nil {
		return err
	}
	if database.DB == nil {
		return errors.New("database not initialized")
	}
	if err := database.DB.Create(r).Error; err != nil {
		return err
	}
	r.hydrateTargetGroups()
	decoyRuleCache.Set(r.ID, cloneDecoyRule(*r))
	decoyRuleCacheLoaded.Store(true)
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// Update 更新诱饵规则（Write-Through，使用 map 显式更新以正确保存零值字段，不覆盖命中统计）。
func (r *DecoyRule) Update() error {
	if r == nil || r.ID <= 0 {
		return errors.New("无效的规则 ID")
	}
	if err := r.NormalizeAndValidate(); err != nil {
		return err
	}
	if database.DB == nil {
		return errors.New("database not initialized")
	}

	updates := map[string]any{
		"name":                   r.Name,
		"enabled":                r.Enabled,
		"priority":               r.Priority,
		"scope_type":             r.ScopeType,
		"subscription_id":        r.SubscriptionID,
		"share_id":               r.ShareID,
		"match_type":             r.MatchType,
		"ip_list":                r.IPList,
		"exclude_ip_list":        r.ExcludeIPList,
		"non_china_only":         r.NonChinaOnly,
		"bare_uas":               r.BareUAs,
		"min_hit_count":          r.MinHitCount,
		"target_type":            r.TargetType,
		"target_groups_json":     r.TargetGroupsJSON,
		"target_subscription_id": r.TargetSubscriptionID,
		"update_interval_hours":  r.UpdateIntervalHours,
		"remark":                 r.Remark,
		"updated_at":             time.Now(),
	}

	res := database.DB.Model(&DecoyRule{}).Where("id = ?", r.ID).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}

	var updated DecoyRule
	if err := database.DB.First(&updated, r.ID).Error; err != nil {
		return err
	}
	updated.hydrateTargetGroups()
	*r = cloneDecoyRule(updated)
	decoyRuleCache.Set(updated.ID, cloneDecoyRule(updated))
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// Delete 删除诱饵规则（Write-Through）。
func (r *DecoyRule) Delete() error {
	if r == nil || r.ID <= 0 {
		return errors.New("无效的规则 ID")
	}
	if database.DB == nil {
		return errors.New("database not initialized")
	}
	res := database.DB.Delete(&DecoyRule{}, r.ID)
	if res.Error != nil {
		return res.Error
	}
	decoyRuleCache.Delete(r.ID)
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// WaitForPendingDecoyHits 等待所有异步命中统计写入完成（用于测试清理与优雅退出）。
func WaitForPendingDecoyHits() {
	decoyHitWG.Wait()
}

// RecordHit 原子递增规则命中次数并更新最近命中时间。
func (r *DecoyRule) RecordHit() {
	if r == nil || r.ID <= 0 {
		return
	}
	db := database.DB
	if db == nil {
		return
	}
	now := time.Now()
	res := db.Model(&DecoyRule{}).
		Where("id = ?", r.ID).
		Updates(map[string]any{
			"hit_count":   gorm.Expr("hit_count + ?", 1),
			"last_hit_at": &now,
		})
	if res.Error != nil {
		utils.Warn("记录诱饵规则命中失败: %v", res.Error)
		return
	}
	if res.RowsAffected == 0 {
		return
	}

	var updated DecoyRule
	if err := db.First(&updated, r.ID).Error; err != nil {
		utils.Warn("刷新诱饵规则命中缓存失败: %v", err)
		return
	}
	updated.hydrateTargetGroups()
	*r = cloneDecoyRule(updated)
	decoyRuleCache.Set(updated.ID, cloneDecoyRule(updated))
}

// RecordHitAsync 异步记录一次诱饵规则命中，避免阻塞订阅下发热路径。
func (r *DecoyRule) RecordHitAsync() {
	if r == nil || r.ID <= 0 {
		return
	}
	ruleID := r.ID
	decoyHitWG.Add(1)
	go func() {
		defer decoyHitWG.Done()
		rule := DecoyRule{ID: ruleID}
		rule.RecordHit()
	}()
}
