package utils

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"sublink/constants"

	regexp2 "github.com/dlclark/regexp2/v2"
)

// TagGroupTagsFn 标签组标签查询函数类型
// 参数：标签组名称
// 返回：该标签组下所有标签名称列表
type TagGroupTagsFn func(groupName string) []string

// tagGroupTagsFunc 标签组标签查询回调（由外部设置，避免循环依赖）
var tagGroupTagsFunc TagGroupTagsFn

// SetTagGroupTagsFunc 设置标签组标签查询函数（应在应用初始化时调用）
func SetTagGroupTagsFunc(fn TagGroupTagsFn) {
	tagGroupTagsFunc = fn
}

// tagGroupRegex 匹配 $TagGroup(xxx) 格式的正则
var tagGroupRegex = regexp.MustCompile(`\$TagGroup\(([^)]+)\)`)
var unlockRegex = regexp.MustCompile(`\$Unlock\(([^)]+)\)`)

var protocolLabelFromLinkFunc func(string) string
var renameNodeLinkFunc func(string, string) string

func SetProtocolLinkFuncs(labelFunc func(string) string, renameFunc func(string, string) string) {
	protocolLabelFromLinkFunc = labelFunc
	renameNodeLinkFunc = renameFunc
}

// RenameUnlockLookup finds a service result in the node's saved unlock summary.
type RenameUnlockLookup func(provider string) (status, region string, found bool)

// replaceTagGroupVariables 替换规则中的 $TagGroup(xxx) 变量
// rule: 包含 $TagGroup(xxx) 变量的规则字符串
// nodeTags: 节点的标签列表（逗号分隔）
// 返回替换后的字符串
func replaceTagGroupVariables(rule string, nodeTags string) string {
	if tagGroupTagsFunc == nil {
		// 回调未设置，移除所有 $TagGroup(xxx) 变量
		return tagGroupRegex.ReplaceAllString(rule, "")
	}

	// 将节点标签转为集合便于快速查找
	nodeTagSet := make(map[string]bool)
	if nodeTags != "" {
		for _, t := range strings.Split(nodeTags, ",") {
			nodeTagSet[strings.TrimSpace(t)] = true
		}
	}

	return tagGroupRegex.ReplaceAllStringFunc(rule, func(match string) string {
		// 提取标签组名称
		submatches := tagGroupRegex.FindStringSubmatch(match)
		if len(submatches) < 2 {
			return ""
		}
		groupName := submatches[1]

		// 获取该标签组下的所有标签
		groupTags := tagGroupTagsFunc(groupName)
		if len(groupTags) == 0 {
			return ""
		}

		// 查找节点拥有的该组中的标签（由于互斥，最多一个）
		for _, tag := range groupTags {
			if nodeTagSet[tag] {
				return tag
			}
		}
		return ""
	})
}

// NodeInfo 节点信息结构体，用于重命名
type NodeInfo struct {
	Name               string  // 系统节点备注名称
	LinkName           string  // 节点原始名称（来自订阅源）
	LinkCountry        string  // 落地IP国家代码
	LinkCountryName    string  // 落地IP国家名称（从国家规则匹配，如果未匹配则为空）
	Speed              float64 // 速度 (MB/s)
	SpeedStatus        string  // 速度状态: untested/success/timeout/error
	DelayTime          int     // 延迟 (ms)
	DelayStatus        string  // 延迟状态: untested/success/timeout/error
	Group              string  // 分组
	Source             string  // 来源（手动添加/订阅名称）
	Index              int     // 序号 (从1开始)
	DuplicateIndex     int     // 同名序号索引（0=首个同名，1=第二个同名）
	Protocol           string  // 协议类型
	Tags               string  // 节点标签（逗号分隔）
	IsBroadcast        bool    // IP来源：true=广播 false=原生
	IsResidential      bool    // 是否住宅IP
	FraudScore         int     // 欺诈评分（0-100，-1=未检测）
	PurityTier         string  // 纯净度档位（S/A/B/C/D，空=未检测）
	PurityScore        int     // 综合纯净度评分（0-100，-1=未检测）
	QualityStatus      string
	QualityFamily      string
	LookupUnlockResult RenameUnlockLookup
	UnlockSummary      string
	UnlockStatus       string
	UnlockLabel        string
	UnlockRegion       string
}

const (
	qualityStatusUntested = "untested"
	qualityStatusSuccess  = "success"
	qualityStatusPartial  = "partial"
	qualityStatusFailed   = "failed"
	qualityStatusDisabled = "disabled"
	qualityFamilyIPv6     = "ipv6"
)

// FormatFraudScoreIcon 根据欺诈评分返回对应图标
// fraudScore: 欺诈评分（0-100，-1=未检测）
func FormatFraudScoreIcon(fraudScore int, qualityStatus string) string {
	if qualityStatus == qualityStatusPartial {
		return "ℹ️"
	}
	if qualityStatus != "" && qualityStatus != qualityStatusSuccess {
		return "⛔️"
	}
	if fraudScore < 0 {
		return "⛔️"
	}
	switch {
	case fraudScore <= 10:
		return "⚪"
	case fraudScore <= 30:
		return "🟢"
	case fraudScore <= 50:
		return "🟡"
	case fraudScore <= 70:
		return "🟠"
	case fraudScore <= 89:
		return "🔴"
	default:
		return "⚫"
	}
}

// FormatSpeedIcon 根据速度和测速状态返回对应图标
func FormatSpeedIcon(speed float64, speedStatus string) string {
	switch speedStatus {
	case constants.StatusTimeout:
		return "⏱️"
	case constants.StatusError:
		return "❌"
	case constants.StatusSuccess:
		if speed >= 5 {
			return "🟢"
		}
		if speed >= 1 {
			return "🟡"
		}
		return "🔴"
	case constants.StatusUntested:
		return "⛔️"
	}

	// 兼容历史数据：状态缺失时根据数值兜底判断
	if speed == -1 {
		return "❌"
	}
	if speed > 0 {
		if speed >= 5 {
			return "🟢"
		}
		if speed >= 1 {
			return "🟡"
		}
		return "🔴"
	}
	return "⛔️"
}

// FormatDelayIcon 根据延迟和测速状态返回对应图标
func FormatDelayIcon(delay int, delayStatus string) string {
	switch delayStatus {
	case constants.StatusTimeout:
		return "⏱️"
	case constants.StatusError:
		return "❌"
	case constants.StatusSuccess:
		if delay < 200 {
			return "🟢"
		}
		if delay < 500 {
			return "🟡"
		}
		return "🔴"
	case constants.StatusUntested:
		return "⛔️"
	}

	// 兼容历史数据：状态缺失时根据数值兜底判断
	if delay == -1 {
		return "⏱️"
	}
	if delay > 0 {
		if delay < 200 {
			return "🟢"
		}
		if delay < 500 {
			return "🟡"
		}
		return "🔴"
	}
	return "⛔️"
}

const (
	nodeRenamerRuleCacheMax  = 256
	nodeRenamerMaxCacheBytes = 64 * 1024
)

// NodeRenamerMatchTimeout 控制节点预处理与名称过滤正则的 ReDoS 防护匹配超时（默认 200ms）。
var NodeRenamerMatchTimeout = 200 * time.Millisecond

type compiledPreprocessRule struct {
	isRegex     bool
	pattern     string
	replacement string
	re          *regexp2.Regexp
}

type compiledNodeNameFilterRule struct {
	isRegex bool
	pattern string
	re      *regexp2.Regexp
}

type compiledNodeNameFilterSet struct {
	hasActive bool
	rules     []compiledNodeNameFilterRule
}

type boundedRuleCache[V any] struct {
	mu      sync.RWMutex
	entries map[string]V
	order   []string
}

func newBoundedRuleCache[V any]() *boundedRuleCache[V] {
	return &boundedRuleCache[V]{
		entries: make(map[string]V, 32),
	}
}

func (c *boundedRuleCache[V]) get(key string) (V, bool) {
	c.mu.RLock()
	val, ok := c.entries[key]
	c.mu.RUnlock()
	return val, ok
}

func (c *boundedRuleCache[V]) put(key string, val V) {
	if len(key) > nodeRenamerMaxCacheBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; exists {
		c.entries[key] = val
		return
	}
	if len(c.entries) >= nodeRenamerRuleCacheMax && len(c.order) > 0 {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
	c.entries[key] = val
	c.order = append(c.order, key)
}

func (c *boundedRuleCache[V]) reset() {
	c.mu.Lock()
	c.entries = make(map[string]V, 32)
	c.order = nil
	c.mu.Unlock()
}

var (
	preprocessRuleCache     = newBoundedRuleCache[[]compiledPreprocessRule]()
	nodeNameFilterRuleCache = newBoundedRuleCache[compiledNodeNameFilterSet]()
)

// ResetNodeRenamerCacheForTest 清空节点预处理与名称过滤预编译规则缓存（仅用于测试隔离）。
func ResetNodeRenamerCacheForTest() {
	preprocessRuleCache.reset()
	nodeNameFilterRuleCache.reset()
}

func compileNodeRenamerRegex(pattern string) (*regexp2.Regexp, error) {
	re, err := regexp2.Compile(pattern)
	if err != nil {
		return nil, err
	}
	timeout := NodeRenamerMatchTimeout
	if timeout <= 0 {
		timeout = 200 * time.Millisecond
	}
	re.MatchTimeout = timeout
	return re, nil
}

func getCompiledPreprocessRules(rulesJSON string) []compiledPreprocessRule {
	if cached, ok := preprocessRuleCache.get(rulesJSON); ok {
		return cached
	}

	var rawRules []PreprocessRule
	if err := json.Unmarshal([]byte(rulesJSON), &rawRules); err != nil {
		preprocessRuleCache.put(rulesJSON, nil)
		return nil
	}

	compiled := make([]compiledPreprocessRule, 0, len(rawRules))
	for _, rule := range rawRules {
		if !rule.Enabled || rule.Pattern == "" {
			continue
		}
		if rule.MatchMode == "regex" {
			re, err := compileNodeRenamerRegex(rule.Pattern)
			if err != nil {
				continue // 跳过无效的正则表达式
			}
			compiled = append(compiled, compiledPreprocessRule{
				isRegex:     true,
				pattern:     rule.Pattern,
				replacement: rule.Replacement,
				re:          re,
			})
		} else {
			compiled = append(compiled, compiledPreprocessRule{
				isRegex:     false,
				pattern:     rule.Pattern,
				replacement: rule.Replacement,
			})
		}
	}

	preprocessRuleCache.put(rulesJSON, compiled)
	return compiled
}

func getCompiledNodeNameFilterRules(rulesJSON string) compiledNodeNameFilterSet {
	if cached, ok := nodeNameFilterRuleCache.get(rulesJSON); ok {
		return cached
	}

	var rawRules []NodeNameFilterRule
	if err := json.Unmarshal([]byte(rulesJSON), &rawRules); err != nil {
		empty := compiledNodeNameFilterSet{}
		nodeNameFilterRuleCache.put(rulesJSON, empty)
		return empty
	}

	set := compiledNodeNameFilterSet{
		rules: make([]compiledNodeNameFilterRule, 0, len(rawRules)),
	}
	for _, rule := range rawRules {
		if !rule.Enabled || rule.Pattern == "" {
			continue
		}
		set.hasActive = true
		if rule.MatchMode == "regex" {
			re, err := compileNodeRenamerRegex(rule.Pattern)
			if err != nil {
				continue // 跳过无效的正则表达式
			}
			set.rules = append(set.rules, compiledNodeNameFilterRule{
				isRegex: true,
				pattern: rule.Pattern,
				re:      re,
			})
		} else {
			set.rules = append(set.rules, compiledNodeNameFilterRule{
				isRegex: false,
				pattern: rule.Pattern,
			})
		}
	}

	nodeNameFilterRuleCache.put(rulesJSON, set)
	return set
}

// PreprocessRule 原名预处理规则结构体
type PreprocessRule struct {
	MatchMode   string `json:"matchMode"`   // 匹配模式: "text" 或 "regex"
	Pattern     string `json:"pattern"`     // 匹配模式字符串
	Replacement string `json:"replacement"` // 替换内容
	Enabled     bool   `json:"enabled"`     // 是否启用
}

// PreprocessNodeName 应用预处理规则处理节点原名
// rulesJSON: JSON格式的预处理规则数组
// linkName: 原始节点名称
// 返回处理后的名称
func PreprocessNodeName(rulesJSON string, linkName string) string {
	if rulesJSON == "" || linkName == "" {
		return linkName
	}

	rules := getCompiledPreprocessRules(rulesJSON)
	if len(rules) == 0 {
		return linkName
	}

	result := linkName
	for _, rule := range rules {
		if rule.isRegex {
			replaced, err := rule.re.Replace(result, rule.replacement, -1, -1)
			if err != nil {
				Warn("节点原名正则预处理超时或失败 pattern=%q: %v", rule.pattern, err)
				continue
			}
			result = replaced
		} else {
			result = strings.ReplaceAll(result, rule.pattern, rule.replacement)
		}
	}

	return result
}

// NodeNameFilterRule 节点名称过滤规则结构体
type NodeNameFilterRule struct {
	MatchMode string `json:"matchMode"` // 匹配模式: "text" 或 "regex"
	Pattern   string `json:"pattern"`   // 匹配模式字符串
	Enabled   bool   `json:"enabled"`   // 是否启用
}

// MatchesNodeNameFilter 检查节点名称是否匹配任意过滤规则
// rulesJSON: JSON格式的过滤规则数组
// nodeName: 节点名称
// 返回 true 如果匹配任意一条启用的规则
func MatchesNodeNameFilter(rulesJSON string, nodeName string) bool {
	if rulesJSON == "" || nodeName == "" {
		return false
	}

	set := getCompiledNodeNameFilterRules(rulesJSON)
	for _, rule := range set.rules {
		if rule.isRegex {
			matched, err := rule.re.MatchString(nodeName)
			if err != nil {
				Warn("节点名称正则过滤超时或失败 pattern=%q: %v", rule.pattern, err)
				continue
			}
			if matched {
				return true
			}
		} else if strings.Contains(nodeName, rule.pattern) {
			return true
		}
	}

	return false
}

// HasActiveNodeNameFilter 检查规则JSON是否包含至少一条有效的启用规则
// rulesJSON: JSON格式的过滤规则数组
// 返回 true 如果存在至少一条启用且有pattern的规则
func HasActiveNodeNameFilter(rulesJSON string) bool {
	if rulesJSON == "" || rulesJSON == "[]" {
		return false
	}

	return getCompiledNodeNameFilterRules(rulesJSON).hasActive
}

// ISOToFlag 将国家ISO代码转换为国旗emoji
// isoCode: 两位ISO国家代码 (如 "CN", "US", "HK")
// TW会转换为中国国旗，未知/无效代码返回白旗 🏳️
func ISOToFlag(isoCode string) string {
	if isoCode == "" || len(isoCode) != 2 {
		return "🏳️" // 未知国旗使用白旗
	}

	code := strings.ToUpper(isoCode)

	// TW使用中国国旗
	if code == "TW" {
		code = "CN"
	}

	// 检查是否为有效的字母代码
	for _, c := range code {
		if c < 'A' || c > 'Z' {
			return "🏳️"
		}
	}

	// 将字母转换为区域指示符号 (Regional Indicator Symbol)
	// 'A' 对应 U+1F1E6
	flag := ""
	for _, c := range code {
		flag += string(rune(0x1F1E6 + int(c) - 'A'))
	}

	return flag
}

var (
	residentialNameKeywords = []string{"家宽", "家寬", "家庭宽带", "家庭寬帶", "住宅"}
	nativeNameKeywords      = []string{"原生"}
)

func hasResidentialNameKeyword(name string) bool {
	if name == "" {
		return false
	}
	for _, kw := range residentialNameKeywords {
		if strings.Contains(name, kw) {
			return true
		}
	}
	return strings.Contains(strings.ToLower(name), "residential")
}

func hasNativeNameKeyword(name string) bool {
	if name == "" {
		return false
	}
	for _, kw := range nativeNameKeywords {
		if strings.Contains(name, kw) {
			return true
		}
	}
	return strings.Contains(strings.ToLower(name), "native")
}

// ResolvePurityLabel 根据 <30 分三层互斥规则返回可读优质属性标签：
// 准入门槛：qualityStatus=="success" && 0<=purityScore<30 && purityTier!="D"；
// 第1层（家宽优先）：isResidential -> "家宽"（即使同时原生也仅输出"家宽"）；
// 第2层（纯原生）：!isBroadcast -> "原生"；
// 第3层（其余 <30 分广播机房）：返回 ""。
func ResolvePurityLabel(purityScore int, purityTier string, isResidential, isBroadcast bool, qualityStatus string) string {
	if !strings.EqualFold(strings.TrimSpace(qualityStatus), qualityStatusSuccess) {
		return ""
	}
	if purityScore < 0 || purityScore >= 30 {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(purityTier), "D") {
		return ""
	}
	if isResidential {
		return "家宽"
	}
	if !isBroadcast {
		return "原生"
	}
	return ""
}

// ResolvePurityLabelForName 在 ResolvePurityLabel 基础上结合上游节点原名做智能复用去重：
// - label=="家宽" 且原名已含 家宽/家寬/家庭宽带/家庭寬帶/住宅/residential 时返回 ""；
// - label=="原生" 且原名已含 原生/native 或任何家宽/住宅关键词时返回 ""（避免向“家庭宽带”节点冲突追加“原生”）。
func ResolvePurityLabelForName(baseName string, purityScore int, purityTier string, isResidential, isBroadcast bool, qualityStatus string) string {
	label := ResolvePurityLabel(purityScore, purityTier, isResidential, isBroadcast, qualityStatus)
	if label == "" || strings.TrimSpace(baseName) == "" {
		return label
	}
	switch label {
	case "家宽":
		if hasResidentialNameKeyword(baseName) {
			return ""
		}
	case "原生":
		if hasNativeNameKeyword(baseName) || hasResidentialNameKeyword(baseName) {
			return ""
		}
	}
	return label
}

// ResolvePurityBaseNameForRule 根据命名规则是否包含 $Name / $LinkName，确定用于 $PurityLabel 去重的基准原名。
func ResolvePurityBaseNameForRule(rule string, info NodeInfo) string {
	if strings.Contains(rule, "$Name") {
		return info.Name
	}
	if strings.Contains(rule, "$LinkName") {
		return info.LinkName
	}
	return ""
}

// FormatPurityLabel 保留向后兼容签名（基于档位与住宅属性委托至 ResolvePurityLabel）。
func FormatPurityLabel(purityTier string, isResidential bool, qualityStatus string) string {
	switch strings.ToUpper(strings.TrimSpace(purityTier)) {
	case "S":
		return ResolvePurityLabel(0, "S", true, false, qualityStatus)
	case "A":
		return ResolvePurityLabel(15, "A", isResidential, false, qualityStatus)
	default:
		return ""
	}
}

// CollapseSpaces 将连续 2 个及以上半角空格折叠为单个半角空格并去除首尾空白。
func CollapseSpaces(s string) string {
	if !strings.Contains(s, "  ") {
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			if prevSpace {
				continue
			}
			prevSpace = true
			b.WriteByte(' ')
			continue
		}
		prevSpace = false
		b.WriteByte(s[i])
	}
	return strings.TrimSpace(b.String())
}

// RenameNode 根据规则重命名节点
// rule: 命名规则，如 "$LinkCountry - $Name ($Speed)"
// info: 节点信息
// 返回重命名后的名称，如果rule为空则返回原始名称
func RenameNode(rule string, info NodeInfo) string {
	if rule == "" {
		return info.Name
	}
	result := CollapseSpaces(NewNodeNameReplacerForRule(rule, info)(rule))
	if result == "" {
		return info.Name
	}
	return result
}

// NewNodeNameReplacer prepares variable values that can be applied to each plain-text part of a rule.
func NewNodeNameReplacer(info NodeInfo) func(string) string {
	return newNodeNameReplacer(info, "")
}

// NewNodeNameReplacerForRule 按给定规则感知 $Name / $LinkName 以支持 $PurityLabel 原名智能去重。
func NewNodeNameReplacerForRule(rule string, info NodeInfo) func(string) string {
	return newNodeNameReplacer(info, ResolvePurityBaseNameForRule(rule, info))
}

func newNodeNameReplacer(info NodeInfo, purityBaseName string) func(string) string {
	// 如果国家代码为空，使用"未知"
	linkCountry := info.LinkCountry
	if linkCountry == "" {
		linkCountry = "未知"
	}

	// 国家名称：如果有则使用，否则回退到国家代码
	linkCountryName := info.LinkCountryName
	if linkCountryName == "" {
		linkCountryName = linkCountry
	}

	// 如果来源为manual则替换为手动
	linkSource := info.Source
	if linkSource == "manual" {
		linkSource = "手动"
	}

	// 如果分组为空 则返回未分组
	linkGroup := info.Group
	if linkGroup == "" {
		linkGroup = "未分组"
	}

	// 处理标签
	tags := info.Tags
	if tags != "" {
		// 将逗号分隔转换为竖线分隔
		tags = strings.ReplaceAll(tags, ",", "|")
	}

	// 替换所有支持的变量
	// 使用有序切片代替 map，确保长变量名优先替换
	// 这避免了如 $Tag 先于 $Tags 替换导致的问题
	type replacement struct {
		variable string
		value    string
	}
	// 按变量名长度降序排列，长的变量名优先替换
	replacements := []replacement{
		{"$LinkCountryName", linkCountryName}, // 国家名称优先（比 $LinkCountry 更长）
		{"$LinkCountry", linkCountry},
		{"$Residential", func() string {
			if info.QualityStatus != qualityStatusSuccess {
				return formatQualityText(info)
			}
			if info.IsResidential {
				return "住宅IP"
			}
			return "机房IP"
		}()},
		{"$SpeedIcon", FormatSpeedIcon(info.Speed, info.SpeedStatus)},
		{"$DelayIcon", FormatDelayIcon(info.DelayTime, info.DelayStatus)},
		{"$FraudScoreIcon", FormatFraudScoreIcon(info.FraudScore, info.QualityStatus)},
		{"$PurityLabel", ResolvePurityLabelForName(purityBaseName, info.PurityScore, info.PurityTier, info.IsResidential, info.IsBroadcast, info.QualityStatus)},
		{"$PurityScore", func() string {
			if info.QualityStatus == qualityStatusSuccess && info.PurityScore >= 0 {
				return fmt.Sprintf("%d", info.PurityScore)
			}
			return ""
		}()},
		{"$PurityTier", func() string {
			if info.QualityStatus == qualityStatusSuccess && strings.TrimSpace(info.PurityTier) != "" {
				return strings.ToUpper(strings.TrimSpace(info.PurityTier))
			}
			return ""
		}()},
		{"$FraudScore", func() string {
			if info.QualityStatus != qualityStatusSuccess {
				return formatQualityText(info)
			}
			return fmt.Sprintf("%d", info.FraudScore)
		}()},
		{"$LinkName", info.LinkName},
		{"$DuplicateIndex", FormatDuplicateIndex(info.DuplicateIndex)},
		{"$Protocol", info.Protocol},
		{"$UnlockStatus", info.UnlockStatus},
		{"$UnlockLabel", info.UnlockLabel},
		{"$UnlockRegion", info.UnlockRegion},
		{"$Unlock", info.UnlockSummary},
		{"$IpType", func() string {
			if info.QualityStatus != qualityStatusSuccess {
				return formatQualityText(info)
			}
			if info.IsBroadcast {
				return "广播IP"
			}
			return "原生IP"
		}()},
		{"$Source", linkSource},
		{"$Speed", FormatSpeed(info.Speed)},
		{"$Delay", FormatDelay(info.DelayTime)},
		{"$Group", linkGroup},
		{"$Index", fmt.Sprintf("%d", info.Index)},
		{"$Name", info.Name},
		{"$Flag", ISOToFlag(info.LinkCountry)},
		{"$Tags", tags}, // 所有标签（竖线｜分隔）
	}

	return func(result string) string {
		result = unlockRegex.ReplaceAllStringFunc(result, func(match string) string {
			provider := strings.TrimSpace(match[len("$Unlock(") : len(match)-1])
			if provider == "" {
				return ""
			}
			return buildProviderUnlockValue(info.LookupUnlockResult, provider)
		})
		for _, r := range replacements {
			result = strings.ReplaceAll(result, r.variable, r.value)
		}
		return replaceTagGroupVariables(result, info.Tags)
	}
}

// FormatDuplicateIndex 格式化同名编号变量。
func FormatDuplicateIndex(index int) string {
	if index <= 0 {
		return ""
	}
	return fmt.Sprintf("%d", index)
}

func buildProviderUnlockValue(lookup RenameUnlockLookup, provider string) string {
	if lookup == nil {
		return "未检测"
	}
	status, region, ok := lookup(provider)
	if !ok {
		return "未检测"
	}
	label := formatUnlockStatusLabel(status)
	if region != "" {
		return label + "-" + region
	}
	return label
}

func formatUnlockStatusLabel(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "available":
		return "解锁"
	case "partial":
		return "部分"
	case "reachable":
		return "直连"
	case "restricted":
		return "受限"
	case "unsupported":
		return "不支持"
	case "error":
		return "异常"
	case "unknown":
		return "未知"
	default:
		return "未测"
	}
}

// FormatSpeed 格式化速度显示
// speed: 速度值 (MB/s)
// 返回格式化字符串，如 "1.50MB/s" 或 "N/A"
func FormatSpeed(speed float64) string {
	if speed <= 0 {
		return "N/A"
	}
	return fmt.Sprintf("%.2fMB/s", speed)
}

// FormatDelay 格式化延迟显示
// delay: 延迟值 (ms)
// 返回格式化字符串，如 "100ms" 或 "N/A"
func FormatDelay(delay int) string {
	if delay <= 0 {
		return "N/A"
	}
	return fmt.Sprintf("%dms", delay)
}

// GetProtocolFromLink 从节点链接解析协议类型（废弃：请使用 protocol.GetProtocolFromLink）
// 此函数保留用于向后兼容，返回显示名称格式（如 "VMess", "VLESS"）
// 新代码应直接使用 protocol.GetProtocolFromLink() 或 protocol.GetProtocolLabel()
// Deprecated: Use protocol.GetProtocolFromLink instead
func GetProtocolFromLink(link string) string {
	if link == "" {
		return "未知"
	}
	if protocolLabelFromLinkFunc != nil {
		label := protocolLabelFromLinkFunc(link)
		if label != "" {
			return label
		}
	}

	return "其他"
}

// RenameNodeLink 重命名节点链接
// link: 原始节点链接
// newName: 新名称
// 返回重命名后的链接
func RenameNodeLink(link string, newName string) string {
	if link == "" || newName == "" {
		return link
	}
	if renameNodeLinkFunc != nil {
		renamed := renameNodeLinkFunc(link, newName)
		if renamed != "" {
			return renamed
		}
	}
	return link
}

func formatQualityText(info NodeInfo) string {
	switch info.QualityStatus {
	case qualityStatusPartial:
		if info.QualityFamily == qualityFamilyIPv6 {
			return "IPv6部分结果"
		}
		return "部分结果"
	case qualityStatusFailed:
		return "检测失败"
	case qualityStatusDisabled:
		return "未启用"
	case qualityStatusUntested, "":
		return "未检测"
	default:
		return "未检测"
	}
}
