package decoy

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/services/geoip"
	"sublink/utils"
	"sync"
)

const (
	// ContextKeyRuleID 与 ContextKeyLabel 是写入 gin.Context 供 middlewares/ip.go 记录访问日志的键名。
	ContextKeyRuleID = "decoyRuleID"
	ContextKeyLabel  = "decoyLabel"

	QuickAssignModeAppendRule = "append_rule"
	QuickAssignModeNewRule    = "new_rule"

	BlackholeNodeName   = "HK-Edge-01"
	BlackholeNodeServer = "198.51.100.1"
	BlackholeNodePort   = 443
	BlackholeNodeCipher = "aes-128-gcm"
	blackholeNodePass   = "k9mP4xQ7vN2rT8wL"
)

// DefaultBareUAs 默认裸程序/爬虫 User-Agent 匹配规则：
// 不带 "/" 后缀执行大小写不敏感精确匹配；带 "/" 后缀执行前缀匹配。
var DefaultBareUAs = []string{
	"clash.meta",
	"go-http-client/",
	"python-requests/",
	"curl/",
	"wget/",
}

var (
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

	geoLookupMu       sync.RWMutex
	geoLocationLookup = geoip.GetLocation
)

// SetGeoLocationLookupForTest 允许测试注入离线 GeoIP 查询实现，返回还原函数。
func SetGeoLocationLookupForTest(fn func(string) (string, error)) func() {
	geoLookupMu.Lock()
	prev := geoLocationLookup
	if fn == nil {
		geoLocationLookup = geoip.GetLocation
	} else {
		geoLocationLookup = fn
	}
	geoLookupMu.Unlock()
	return func() {
		geoLookupMu.Lock()
		geoLocationLookup = prev
		geoLookupMu.Unlock()
	}
}

func lookupGeoLocation(ip string) (string, error) {
	geoLookupMu.RLock()
	fn := geoLocationLookup
	geoLookupMu.RUnlock()
	return fn(ip)
}

// EvalInput 诱饵分流规则评估输入。
type EvalInput struct {
	IP              string
	UA              string
	SubscriptionID  int
	ShareID         int
	CurrentLogCount int
}

// Decision 命中诱饵分流规则后的决策结果。
type Decision struct {
	Rule                 models.DecoyRule
	RuleID               int
	RuleName             string
	MatchReason          string // "ip_cidr" | "auto_scraper:ua" | "auto_scraper:hit_count"
	Label                string // e.g. "分组: 蜜罐池" / "订阅: 垃圾池"
	TargetType           string
	TargetGroups         []string
	TargetSubscriptionID int
	UpdateIntervalHours  int
}

// GroupOption 可选节点分组投喂项。
type GroupOption struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// SubscriptionOption 可选订阅投喂项。
type SubscriptionOption struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	NodeCount int    `json:"nodeCount"`
}

// TargetOptions 前端规则配置下拉项汇总。
type TargetOptions struct {
	Groups         []GroupOption        `json:"groups"`
	Subscriptions  []SubscriptionOption `json:"subscriptions"`
	DefaultBareUAs []string             `json:"defaultBareUAs"`
}

// QuickAssignInput 访问日志一键投喂请求参数。
type QuickAssignInput struct {
	IP                   string   `json:"ip"`
	Mode                 string   `json:"mode"` // "append_rule" | "new_rule"
	RuleID               int      `json:"ruleId"`
	ScopeType            string   `json:"scopeType"`
	SubscriptionID       int      `json:"subscriptionId"`
	ShareID              int      `json:"shareId"`
	TargetType           string   `json:"targetType"`
	TargetGroups         []string `json:"targetGroups"`
	TargetSubscriptionID int      `json:"targetSubscriptionId"`
	UpdateIntervalHours  int      `json:"updateIntervalHours"`
	Name                 string   `json:"name"`
}

// QuickRemoveInput 访问日志一键恢复正常请求参数。
type QuickRemoveInput struct {
	IP             string `json:"ip"`
	SubscriptionID int    `json:"subscriptionId"`
	ShareID        int    `json:"shareId"`
	UA             string `json:"ua,omitempty"`
}

// QuickRemoveResult 访问日志一键恢复正常响应结果。
type QuickRemoveResult struct {
	RemovedCount         int   `json:"removedCount"`
	AffectedRuleIDs      []int `json:"affectedRuleIds"`
	StillMatchedAutoRule bool  `json:"stillMatchedAutoRule"`
}

// QuickExcludeInput 访问日志一键放行（加入排除白名单）请求参数。
type QuickExcludeInput struct {
	IP             string `json:"ip"`
	SubscriptionID int    `json:"subscriptionId"`
	ShareID        int    `json:"shareId"`
	UA             string `json:"ua,omitempty"`
	RuleIDs        []int  `json:"ruleIds,omitempty"`
}

// QuickExcludeResult 访问日志一键放行响应结果。
type QuickExcludeResult struct {
	ExcludedRuleIDs []int `json:"excludedRuleIds"`
	AffectedCount   int   `json:"affectedCount"`
}

// QuickUnexcludeInput 访问日志一键取消放行（移出排除白名单）请求参数。
type QuickUnexcludeInput struct {
	IP             string `json:"ip"`
	SubscriptionID int    `json:"subscriptionId"`
	ShareID        int    `json:"shareId"`
}

// QuickUnexcludeResult 访问日志一键取消放行响应结果。
type QuickUnexcludeResult struct {
	AffectedRuleIDs []int `json:"affectedRuleIds"`
	RemovedCount    int   `json:"removedCount"`
}

// Evaluate 按 priority ASC, id ASC 评估启用的诱饵规则；命中时异步记录命中统计并返回决策。
func Evaluate(in EvalInput) (*Decision, bool) {
	return evaluate(in, true)
}

// EvaluateDryRun 与 Evaluate 逻辑一致，但不递增规则命中计数（供预检或恢复正常提示使用）。
func EvaluateDryRun(in EvalInput) (*Decision, bool) {
	return evaluate(in, false)
}

func evaluate(in EvalInput, recordHit bool) (*Decision, bool) {
	ip := normalizeIPAddr(in.IP)
	rules := models.ListDecoyRules()
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if !ruleMatchesScope(rule, in.SubscriptionID, in.ShareID) {
			continue
		}
		reason, matched := matchRule(rule, ip, in.UA, in.CurrentLogCount)
		if !matched {
			continue
		}
		if recordHit {
			rule.RecordHitAsync()
		}
		groups := make([]string, len(rule.TargetGroups))
		copy(groups, rule.TargetGroups)
		decision := &Decision{
			Rule:                 rule,
			RuleID:               rule.ID,
			RuleName:             rule.Name,
			MatchReason:          reason,
			Label:                FormatDecoyLabel(&rule),
			TargetType:           rule.TargetType,
			TargetGroups:         groups,
			TargetSubscriptionID: rule.TargetSubscriptionID,
			UpdateIntervalHours:  rule.UpdateIntervalHours,
		}
		return decision, true
	}
	return nil, false
}

func ruleMatchesScope(rule models.DecoyRule, subscriptionID, shareID int) bool {
	switch rule.ScopeType {
	case "", models.DecoyScopeAll:
		return true
	case models.DecoyScopeSubscription:
		return subscriptionID > 0 && rule.SubscriptionID == subscriptionID
	case models.DecoyScopeShare:
		return shareID > 0 && rule.ShareID == shareID
	default:
		return false
	}
}

func matchRule(rule models.DecoyRule, normalizedIP, ua string, currentLogCount int) (string, bool) {
	// 排除白名单最高优先级：命中 excludeIpList 时当前规则直接跳过放行。
	if normalizedIP != "" && strings.TrimSpace(rule.ExcludeIPList) != "" && utils.IsIpInCidr(normalizedIP, rule.ExcludeIPList) {
		return "", false
	}
	switch rule.MatchType {
	case models.DecoyMatchIPCIDR:
		if normalizedIP == "" || strings.TrimSpace(rule.IPList) == "" {
			return "", false
		}
		if utils.IsIpInCidr(normalizedIP, rule.IPList) {
			return models.DecoyMatchIPCIDR, true
		}
		return "", false
	case models.DecoyMatchAutoScraper:
		if rule.NonChinaOnly && !isNonChinaPublicIP(normalizedIP) {
			return "", false
		}
		if matchBareUA(ua, rule.BareUAs) {
			return "auto_scraper:ua", true
		}
		if rule.MinHitCount > 0 && currentLogCount >= rule.MinHitCount {
			return "auto_scraper:hit_count", true
		}
		return "", false
	default:
		return "", false
	}
}

func normalizeIPAddr(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if addr, err := netip.ParseAddr(trimmed); err == nil {
		return addr.Unmap().String()
	}
	return trimmed
}

func isNonChinaPublicIP(ipStr string) bool {
	if ipStr == "" {
		return false
	}
	addr, err := netip.ParseAddr(ipStr)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		!addr.IsGlobalUnicast() ||
		cgnatPrefix.Contains(addr) {
		return false
	}

	loc, err := lookupGeoLocation(addr.String())
	if err != nil {
		return false
	}
	return isNonMainlandChinaLocation(loc)
}

func isNonMainlandChinaLocation(loc string) bool {
	trimmed := strings.TrimSpace(loc)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if lower == "unknown" || trimmed == "未知位置" ||
		strings.Contains(trimmed, "内网") || strings.Contains(trimmed, "私有") {
		return false
	}

	// 中国大陆（CN）跳过：匹配 🇨🇳 国旗、(CN) 标记或纯 "CN" / "中国..."（排除港澳台非大陆地区）
	if strings.Contains(trimmed, "🇨🇳") || strings.Contains(strings.ToUpper(trimmed), "(CN)") {
		return false
	}
	upper := strings.ToUpper(trimmed)
	if upper == "CN" || strings.HasPrefix(upper, "CN ") || strings.HasPrefix(upper, "CN|") {
		return false
	}
	// 港澳台（🇭🇰/🇲🇴/🇹🇼 或显式 "中国香港/中国澳门/中国台湾"）属于非大陆地区，允许触发
	if strings.HasPrefix(trimmed, "🇭🇰") || strings.HasPrefix(trimmed, "🇲🇴") || strings.HasPrefix(trimmed, "🇹🇼") {
		return true
	}
	if strings.HasPrefix(trimmed, "中国") {
		if strings.HasPrefix(trimmed, "中国香港") || strings.HasPrefix(trimmed, "中国澳门") || strings.HasPrefix(trimmed, "中国台湾") {
			return true
		}
		return false
	}
	return true
}

// matchBareUA 按规则匹配裸程序/爬虫 UA：
// 规则项以 "/" 结尾时执行大小写不敏感前缀匹配，否则执行大小写不敏感精确匹配。
func matchBareUA(ua, bareUAs string) bool {
	uaLower := strings.ToLower(strings.TrimSpace(ua))
	if uaLower == "" || strings.TrimSpace(bareUAs) == "" {
		return false
	}
	tokens := strings.FieldsFunc(bareUAs, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '\n' || r == '\r'
	})
	for _, token := range tokens {
		tok := strings.ToLower(strings.TrimSpace(token))
		if tok == "" {
			continue
		}
		if strings.HasSuffix(tok, "/") {
			if strings.HasPrefix(uaLower, tok) {
				return true
			}
		} else {
			if uaLower == tok {
				return true
			}
		}
	}
	return false
}

// FormatDecoyLabel 生成用于访问日志展示的诱饵目标标签，例如 "分组: 蜜罐池" 或 "订阅: 垃圾池"。
func FormatDecoyLabel(rule *models.DecoyRule) string {
	if rule == nil {
		return ""
	}
	switch rule.TargetType {
	case models.DecoyTargetGroups:
		groups := make([]string, 0, len(rule.TargetGroups))
		for _, g := range rule.TargetGroups {
			if trimmed := strings.TrimSpace(g); trimmed != "" {
				groups = append(groups, trimmed)
			}
		}
		if len(groups) == 0 {
			return "分组: 黑洞兜底"
		}
		return "分组: " + strings.Join(groups, ", ")
	case models.DecoyTargetSubscription:
		if rule.TargetSubscriptionID > 0 {
			if sub, err := models.GetSubcriptionByID(rule.TargetSubscriptionID); err == nil && sub != nil && strings.TrimSpace(sub.Name) != "" {
				return "订阅: " + strings.TrimSpace(sub.Name)
			}
			return fmt.Sprintf("订阅: #%d", rule.TargetSubscriptionID)
		}
		return "订阅: 黑洞兜底"
	default:
		return strings.TrimSpace(rule.Name)
	}
}

// BuildBlackholeNodeLink 构造伪装真实的黑洞 SS 节点链接（RFC 5737 TEST-NET-2，绝不暴露 placeholder.invalid 或中文报错）。
func BuildBlackholeNodeLink() string {
	return protocol.EncodeSSURL(protocol.Ss{
		Name:   BlackholeNodeName,
		Server: BlackholeNodeServer,
		Port:   BlackholeNodePort,
		Param: protocol.Param{
			Cipher:   BlackholeNodeCipher,
			Password: blackholeNodePass,
		},
	})
}

// BuildBlackholeNodes 构造 1 个伪装真实的黑洞节点列表，用于空目标安全兜底。
func BuildBlackholeNodes() []models.Node {
	link := BuildBlackholeNodeLink()
	return []models.Node{
		{
			ID:          -1,
			Name:        BlackholeNodeName,
			LinkName:    BlackholeNodeName,
			Link:        link,
			Protocol:    "ss",
			LinkAddress: fmt.Sprintf("%s:%d", BlackholeNodeServer, BlackholeNodePort),
			LinkHost:    BlackholeNodeServer,
			LinkPort:    fmt.Sprintf("%d", BlackholeNodePort),
			LinkCountry: "HK",
			Source:      "manual",
			SourceID:    0,
		},
	}
}

func normalizeMaterializeClientType(clientType []string) string {
	if len(clientType) == 0 {
		return "clash"
	}
	ct := strings.ToLower(strings.TrimSpace(clientType[0]))
	switch ct {
	case "surge", "v2ray", "clash":
		return ct
	default:
		return "clash"
	}
}

// ResolveTarget 根据诱饵决策解析要投喂的订阅对象（保持原订阅名称与同构模板、关闭实时用量刷新；若目标为空则自动兜底黑洞节点，绝不泄露真实节点）。
func ResolveTarget(decision *Decision, originalSub models.Subcription, clientType ...string) models.Subcription {
	materializeClientType := normalizeMaterializeClientType(clientType)

	resolved := models.Subcription{
		Name:                  originalSub.Name,
		Config:                originalSub.Config,
		RefreshUsageOnRequest: false,
		UpdateInterval:        originalSub.UpdateInterval,
	}

	if decision != nil {
		if decision.UpdateIntervalHours > 0 {
			resolved.UpdateInterval = decision.UpdateIntervalHours
		}

		switch decision.TargetType {
		case models.DecoyTargetGroups:
			nodes, err := models.ListNodesByGroups(decision.TargetGroups)
			if err != nil {
				utils.Warn("诱饵分组投喂节点查询失败(rule=%d): %v", decision.RuleID, err)
			} else if len(nodes) > 0 {
				resolved.Nodes = nodes
			}
		case models.DecoyTargetSubscription:
			if decision.TargetSubscriptionID <= 0 {
				utils.Warn("诱饵订阅投喂目标 ID 无效(rule=%d)", decision.RuleID)
			} else if originalSub.ID > 0 && decision.TargetSubscriptionID == originalSub.ID {
				utils.Warn("检测到诱饵订阅自循环(rule=%d, sub=%d)，自动降级为黑洞兜底", decision.RuleID, originalSub.ID)
			} else if targetSub, err := models.GetSubcriptionByID(decision.TargetSubscriptionID); err != nil || targetSub == nil {
				utils.Warn("诱饵目标订阅不存在(rule=%d, targetSub=%d): %v", decision.RuleID, decision.TargetSubscriptionID, err)
			} else {
				candidate := *targetSub
				if err := candidate.GetSub(materializeClientType); err != nil {
					utils.Warn("加载诱饵目标订阅节点失败(rule=%d, targetSub=%d): %v", decision.RuleID, decision.TargetSubscriptionID, err)
				} else if len(candidate.Nodes) > 0 {
					resolved = candidate
					resolved.Name = originalSub.Name
					if strings.TrimSpace(resolved.Config) == "" {
						resolved.Config = originalSub.Config
					}
					resolved.RefreshUsageOnRequest = false
					if decision.UpdateIntervalHours > 0 {
						resolved.UpdateInterval = decision.UpdateIntervalHours
					}
				}
			}
		}
	}

	// 空目标安全兜底：绝不回落返回 originalSub.Nodes，固定合成 1 个真实感黑洞 SS 节点。
	if len(resolved.Nodes) == 0 {
		resolved.ID = 0
		resolved.Name = originalSub.Name
		if strings.TrimSpace(resolved.Config) == "" {
			resolved.Config = originalSub.Config
		}
		resolved.Nodes = BuildBlackholeNodes()
		resolved.ScriptsWithSort = nil
		resolved.NodeNameRule = ""
		resolved.NodeNamePreprocess = ""
		resolved.RefreshUsageOnRequest = false
	}

	return resolved
}

// ListTargetOptions 汇总所有非空节点分组及数量、所有订阅及可用节点数、以及默认裸程序 UA 列表。
func ListTargetOptions() TargetOptions {
	opts := TargetOptions{
		Groups:         []GroupOption{},
		Subscriptions:  []SubscriptionOption{},
		DefaultBareUAs: append([]string(nil), DefaultBareUAs...),
	}

	groupStats := models.GetNonEmptyNodeGroupStats()
	for name, count := range groupStats {
		if strings.TrimSpace(name) == "" || count <= 0 {
			continue
		}
		opts.Groups = append(opts.Groups, GroupOption{
			Name:  name,
			Count: count,
		})
	}
	sort.Slice(opts.Groups, func(i, j int) bool {
		return opts.Groups[i].Name < opts.Groups[j].Name
	})

	subs, err := models.ListAllSubcriptionsBasic()
	if err == nil {
		for _, sub := range subs {
			nodeCount := 0
			candidate := sub
			if err := candidate.GetSub("clash"); err == nil {
				nodeCount = len(candidate.Nodes)
			}
			opts.Subscriptions = append(opts.Subscriptions, SubscriptionOption{
				ID:        sub.ID,
				Name:      sub.Name,
				NodeCount: nodeCount,
			})
		}
	}

	return opts
}

// QuickAssignIP 将指定 IP 快速加入已有 ip_cidr 诱饵规则或创建新的定向诱饵规则。
func QuickAssignIP(in QuickAssignInput) (*models.DecoyRule, error) {
	rawIP := strings.TrimSpace(in.IP)
	if rawIP == "" {
		return nil, errors.New("IP 地址不能为空")
	}
	if strings.ContainsAny(rawIP, ",;\n\r，") {
		return nil, errors.New("快速投喂仅支持单个 IP 或 CIDR")
	}
	normIP, err := models.NormalizeDecoyIPEntry(rawIP)
	if err != nil {
		return nil, err
	}

	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode == "" {
		if in.RuleID > 0 {
			mode = QuickAssignModeAppendRule
		} else {
			mode = QuickAssignModeNewRule
		}
	}

	switch mode {
	case QuickAssignModeAppendRule:
		if in.RuleID <= 0 {
			return nil, errors.New("append_rule 模式必须指定有效的 ruleId")
		}
		rule, err := models.GetDecoyRuleByID(in.RuleID)
		if err != nil {
			return nil, fmt.Errorf("未找到目标规则(id=%d): %w", in.RuleID, err)
		}
		if rule.MatchType != models.DecoyMatchIPCIDR {
			return nil, errors.New("仅支持追加到 ip_cidr 类型的诱饵规则")
		}
		existing, err := models.SplitAndNormalizeDecoyIPList(rule.IPList)
		if err != nil {
			return nil, err
		}
		alreadyPresent := false
		for _, entry := range existing {
			if entry == normIP {
				alreadyPresent = true
				break
			}
		}
		if !alreadyPresent {
			existing = append(existing, normIP)
		}
		rule.IPList = strings.Join(existing, "\n")
		if err := rule.Update(); err != nil {
			return nil, err
		}
		return rule, nil

	case QuickAssignModeNewRule:
		scopeType := strings.ToLower(strings.TrimSpace(in.ScopeType))
		if scopeType == "" {
			switch {
			case in.ShareID > 0:
				scopeType = models.DecoyScopeShare
			case in.SubscriptionID > 0:
				scopeType = models.DecoyScopeSubscription
			default:
				scopeType = models.DecoyScopeAll
			}
		}
		updateInterval := in.UpdateIntervalHours
		if updateInterval <= 0 {
			updateInterval = models.DefaultDecoyUpdateIntervalHours
		}
		name := strings.TrimSpace(in.Name)
		if name == "" {
			name = fmt.Sprintf("定向投喂 %s", normIP)
		}
		rule := &models.DecoyRule{
			Name:                 name,
			Enabled:              true,
			Priority:             50,
			ScopeType:            scopeType,
			SubscriptionID:       in.SubscriptionID,
			ShareID:              in.ShareID,
			MatchType:            models.DecoyMatchIPCIDR,
			IPList:               normIP,
			NonChinaOnly:         false,
			TargetType:           in.TargetType,
			TargetGroups:         in.TargetGroups,
			TargetSubscriptionID: in.TargetSubscriptionID,
			UpdateIntervalHours:  updateInterval,
		}
		if err := rule.Create(); err != nil {
			return nil, err
		}
		return rule, nil

	default:
		return nil, fmt.Errorf("不支持的快速投喂模式: %s", mode)
	}
}

// ipEntryMatchesRemoval 判断 ip_cidr 条目是否精准对应要移除的目标 IP（含 /32、/128 主机掩码，不误删更宽网段）。
func ipEntryMatchesRemoval(entry, target string) bool {
	if entry == target {
		return true
	}
	targetAddr, err := netip.ParseAddr(target)
	if err != nil {
		return false
	}
	targetAddr = targetAddr.Unmap()
	if prefix, err := netip.ParsePrefix(entry); err == nil {
		addr := prefix.Addr().Unmap()
		if addr == targetAddr && ((addr.Is4() && prefix.Bits() == 32) || (addr.Is6() && prefix.Bits() == 128)) {
			return true
		}
	}
	return false
}

// QuickRemoveIP 从命中的 ip_cidr 诱饵规则移除指定 IP（若规则 IP 列表清空则自动删除该规则），并检查是否仍会命中自动爬虫规则。
func QuickRemoveIP(in QuickRemoveInput) (*QuickRemoveResult, error) {
	rawIP := strings.TrimSpace(in.IP)
	if rawIP == "" {
		return nil, errors.New("IP 地址不能为空")
	}
	normIP, err := models.NormalizeDecoyIPEntry(rawIP)
	if err != nil {
		return nil, err
	}

	resolvedSubID := in.SubscriptionID
	if in.ShareID > 0 && resolvedSubID <= 0 {
		if share, err := models.GetSubscriptionShareByID(in.ShareID); err == nil && share != nil {
			resolvedSubID = share.SubscriptionID
		}
	}

	result := &QuickRemoveResult{
		AffectedRuleIDs: []int{},
	}

	rules := models.ListDecoyRules()
	for _, rule := range rules {
		if rule.MatchType != models.DecoyMatchIPCIDR {
			continue
		}
		if !ruleAppliesToRemoveScope(rule, resolvedSubID, in.ShareID) {
			continue
		}
		entries, err := models.SplitAndNormalizeDecoyIPList(rule.IPList)
		if err != nil || len(entries) == 0 {
			continue
		}

		remaining := make([]string, 0, len(entries))
		removed := false
		for _, entry := range entries {
			if ipEntryMatchesRemoval(entry, normIP) {
				removed = true
				continue
			}
			remaining = append(remaining, entry)
		}
		if !removed {
			continue
		}

		if len(remaining) == 0 {
			if err := rule.Delete(); err != nil {
				return nil, err
			}
		} else {
			rule.IPList = strings.Join(remaining, "\n")
			if err := rule.Update(); err != nil {
				return nil, err
			}
		}
		result.RemovedCount++
		result.AffectedRuleIDs = append(result.AffectedRuleIDs, rule.ID)
	}

	if result.RemovedCount > 0 {
		if err := models.ClearSubLogsDecoy(normIP, resolvedSubID, in.ShareID, result.AffectedRuleIDs); err != nil {
			utils.Warn("清理访问日志诱饵标记失败(ip=%s): %v", normIP, err)
		}
	}

	// 检查移除精确 IP 规则后，该 IP 是否仍会被启用的 auto_scraper 规则命中
	ua := strings.TrimSpace(in.UA)
	logCount := 0
	if subLog, ok := models.FindSubLog(resolvedSubID, in.ShareID, normIP); ok && subLog != nil {
		if ua == "" {
			ua = subLog.UA
		}
		logCount = subLog.Count
	}
	result.StillMatchedAutoRule = matchesAnyAutoScraperRule(normIP, ua, resolvedSubID, in.ShareID, logCount)

	return result, nil
}

func ruleAppliesToRemoveScope(rule models.DecoyRule, subscriptionID, shareID int) bool {
	if subscriptionID <= 0 && shareID <= 0 {
		return true
	}
	switch rule.ScopeType {
	case "", models.DecoyScopeAll:
		return true
	case models.DecoyScopeSubscription:
		return subscriptionID > 0 && rule.SubscriptionID == subscriptionID
	case models.DecoyScopeShare:
		if shareID > 0 {
			return rule.ShareID == shareID
		}
		return subscriptionID > 0 && rule.SubscriptionID == subscriptionID
	default:
		return false
	}
}

func matchesAnyAutoScraperRule(normalizedIP, ua string, subscriptionID, shareID, currentLogCount int) bool {
	rules := models.ListDecoyRules()
	for _, rule := range rules {
		if !rule.Enabled || rule.MatchType != models.DecoyMatchAutoScraper {
			continue
		}
		if subscriptionID > 0 || shareID > 0 {
			if !ruleMatchesScope(rule, subscriptionID, shareID) {
				continue
			}
		}
		if _, matched := matchRule(rule, normalizedIP, ua, currentLogCount); matched {
			return true
		}
	}
	return false
}

func matchesAnyEnabledRuleInScope(normalizedIP, ua string, subscriptionID, shareID, currentLogCount int) bool {
	rules := models.ListDecoyRules()
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if subscriptionID > 0 || shareID > 0 {
			if !ruleMatchesScope(rule, subscriptionID, shareID) {
				continue
			}
		}
		if _, matched := matchRule(rule, normalizedIP, ua, currentLogCount); matched {
			return true
		}
	}
	return false
}

// QuickExcludeIP 将指定 IP 加入命中的诱饵规则（或指定 ruleIds / 当前作用域已启用的 auto_scraper 规则）的排除白名单，并清除访问日志诱饵标记。
func QuickExcludeIP(in QuickExcludeInput) (*QuickExcludeResult, error) {
	rawIP := strings.TrimSpace(in.IP)
	if rawIP == "" {
		return nil, errors.New("IP 地址不能为空")
	}
	if strings.ContainsAny(rawIP, ",;\n\r，") {
		return nil, errors.New("一键放行仅支持单个 IP 或 CIDR")
	}
	normIP, err := models.NormalizeDecoyIPEntry(rawIP)
	if err != nil {
		return nil, err
	}

	resolvedSubID := in.SubscriptionID
	if in.ShareID > 0 && resolvedSubID <= 0 {
		if share, err := models.GetSubscriptionShareByID(in.ShareID); err == nil && share != nil {
			resolvedSubID = share.SubscriptionID
		}
	}

	ua := strings.TrimSpace(in.UA)
	logCount := 0
	var subLog *models.SubLogs
	if found, ok := models.FindSubLog(resolvedSubID, in.ShareID, normIP); ok && found != nil {
		subLog = found
		if ua == "" {
			ua = found.UA
		}
		logCount = found.Count
	}

	var targetRules []models.DecoyRule
	if len(in.RuleIDs) > 0 {
		seenID := make(map[int]struct{}, len(in.RuleIDs))
		for _, id := range in.RuleIDs {
			if id <= 0 {
				continue
			}
			if _, exists := seenID[id]; exists {
				continue
			}
			seenID[id] = struct{}{}
			rule, err := models.GetDecoyRuleByID(id)
			if err != nil {
				return nil, fmt.Errorf("未找到目标规则(id=%d): %w", id, err)
			}
			targetRules = append(targetRules, *rule)
		}
	} else {
		allRules := models.ListDecoyRules()
		enabledInScope := make([]models.DecoyRule, 0, len(allRules))
		for _, rule := range allRules {
			if !rule.Enabled {
				continue
			}
			if !ruleAppliesToRemoveScope(rule, resolvedSubID, in.ShareID) {
				continue
			}
			enabledInScope = append(enabledInScope, rule)
		}

		// 第一轮：收集当前会命中该 IP/UA（或日志上仍标记着该规则）的启用规则
		for _, rule := range enabledInScope {
			_, matched := matchRule(rule, normIP, ua, logCount)
			taggedInLog := subLog != nil && subLog.DecoyRuleID == rule.ID &&
				!(strings.TrimSpace(rule.ExcludeIPList) != "" && utils.IsIpInCidr(normIP, rule.ExcludeIPList))
			if matched || taggedInLog {
				targetRules = append(targetRules, rule)
			}
		}

		// 第二轮兜底：若当前未命中任何规则，则默认加入当前作用域内所有已启用的 auto_scraper 规则的排除白名单，方便提前放行可信海外机器
		if len(targetRules) == 0 {
			for _, rule := range enabledInScope {
				if rule.MatchType == models.DecoyMatchAutoScraper {
					targetRules = append(targetRules, rule)
				}
			}
		}
	}

	result := &QuickExcludeResult{
		ExcludedRuleIDs: []int{},
	}

	for _, rule := range targetRules {
		existing, err := models.SplitAndNormalizeDecoyIPList(rule.ExcludeIPList)
		if err != nil {
			return nil, err
		}
		alreadyPresent := false
		for _, entry := range existing {
			if entry == normIP {
				alreadyPresent = true
				break
			}
		}
		if alreadyPresent {
			continue
		}
		existing = append(existing, normIP)
		rule.ExcludeIPList = strings.Join(existing, "\n")
		if err := rule.Update(); err != nil {
			return nil, err
		}
		result.ExcludedRuleIDs = append(result.ExcludedRuleIDs, rule.ID)
		result.AffectedCount++
	}

	// 同步清理访问日志上的诱饵标记：若该 IP 在本作用域内已不再命中任何启用规则则全量清理，否则清理本次放行的规则标记
	if !matchesAnyEnabledRuleInScope(normIP, ua, resolvedSubID, in.ShareID, logCount) {
		if err := models.ClearSubLogsDecoy(normIP, resolvedSubID, in.ShareID, nil); err != nil {
			utils.Warn("清理访问日志诱饵标记失败(ip=%s): %v", normIP, err)
		}
	} else if len(result.ExcludedRuleIDs) > 0 {
		if err := models.ClearSubLogsDecoy(normIP, resolvedSubID, in.ShareID, result.ExcludedRuleIDs); err != nil {
			utils.Warn("清理访问日志诱饵标记失败(ip=%s): %v", normIP, err)
		}
	}

	return result, nil
}

// QuickUnexcludeIP 从当前作用域内包含指定精确 IP 的规则的排除白名单中移除它。
func QuickUnexcludeIP(in QuickUnexcludeInput) (*QuickUnexcludeResult, error) {
	rawIP := strings.TrimSpace(in.IP)
	if rawIP == "" {
		return nil, errors.New("IP 地址不能为空")
	}
	normIP, err := models.NormalizeDecoyIPEntry(rawIP)
	if err != nil {
		return nil, err
	}

	resolvedSubID := in.SubscriptionID
	if in.ShareID > 0 && resolvedSubID <= 0 {
		if share, err := models.GetSubscriptionShareByID(in.ShareID); err == nil && share != nil {
			resolvedSubID = share.SubscriptionID
		}
	}

	result := &QuickUnexcludeResult{
		AffectedRuleIDs: []int{},
	}

	rules := models.ListDecoyRules()
	for _, rule := range rules {
		if !ruleAppliesToRemoveScope(rule, resolvedSubID, in.ShareID) {
			continue
		}
		entries, err := models.SplitAndNormalizeDecoyIPList(rule.ExcludeIPList)
		if err != nil || len(entries) == 0 {
			continue
		}

		remaining := make([]string, 0, len(entries))
		removed := false
		for _, entry := range entries {
			if ipEntryMatchesRemoval(entry, normIP) {
				removed = true
				continue
			}
			remaining = append(remaining, entry)
		}
		if !removed {
			continue
		}

		rule.ExcludeIPList = strings.Join(remaining, "\n")
		if err := rule.Update(); err != nil {
			return nil, err
		}
		result.RemovedCount++
		result.AffectedRuleIDs = append(result.AffectedRuleIDs, rule.ID)
	}

	return result, nil
}
