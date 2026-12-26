package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sublink/cache"
	"sublink/constants"
	"sublink/database"
	"sublink/node/protocol"
	"sublink/utils"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Node struct {
	ID                 int    `gorm:"primaryKey"`
	Link               string //出站代理原始连接
	ClashExtra         string `gorm:"type:text" json:"-"` // 仅供 Clash/Mihomo 导出恢复的未知节点属性
	LinkHash           string `gorm:"size:64;uniqueIndex" json:"-"`
	Name               string //系统内节点备注名称
	LinkName           string //节点原始名称
	NameMode           string `gorm:"size:16;default:'link'"` // 节点出站名称模式：link=使用原始名称，remark=使用备注名称
	EffectiveNameValue string `gorm:"-" json:"-"`             // 节点实际出站名称，仅用于运行时响应/脚本上下文
	Protocol           string `gorm:"size:32;index"`          //协议类型 (vmess, vless, trojan, ss 等)
	LinkAddress        string //节点原始地址
	LinkHost           string //节点原始Host
	LinkPort           string //节点原始端口
	LinkCountry        string //节点所属国家、落地IP国家
	LandingIP          string //落地IP地址
	DialerProxyName    string
	Source             string `gorm:"default:'manual'"`
	SourceID           int
	SourceSort         int `gorm:"default:0"` // 上游订阅中的顺序（从1开始；0表示未初始化）
	Group              string
	Speed              float64   `gorm:"default:0"`          // 测速结果(MB/s)
	DelayTime          int       `gorm:"default:0"`          // 延迟时间(ms)
	SpeedStatus        string    `gorm:"default:'untested'"` // 速度测试状态: untested, success, timeout, error
	DelayStatus        string    `gorm:"default:'untested'"` // 延迟测试状态: untested, success, timeout, error
	LatencyCheckAt     string    // 延迟测试时间
	SpeedCheckAt       string    // 测速时间
	CreatedAt          time.Time `gorm:"autoCreateTime" json:"CreatedAt"` // 创建时间
	UpdatedAt          time.Time `gorm:"autoUpdateTime" json:"UpdatedAt"` // 更新时间
	Tags               string    // 标签ID，逗号分隔，如 "1,3,5"
	ContentHash        string    `gorm:"index;size:64"` // 节点内容哈希（SHA256），用于全库去重
	IsBroadcast        bool      `gorm:"default:false"` // IP来源：true=广播IP false=原生IP
	IsResidential      bool      `gorm:"default:false"` // 是否住宅IP
	FraudScore         int       `gorm:"default:-1"`    // 欺诈评分（0-100，-1表示未检测）
	PurityScore        int       `gorm:"default:-1" json:"PurityScore"`
	PurityTier         string    `gorm:"size:8;default:'';index:idx_nodes_purity_tier" json:"PurityTier"`
	PurityDetail       string    `gorm:"type:text" json:"PurityDetail"`
	QualityStatus      string    `gorm:"size:32;default:'untested'"`
	QualityFamily      string    `gorm:"size:16;default:''"`
	QualityCheckAt     string    `gorm:"size:32;default:''" json:"QualityCheckAt"`
	UnlockSummary      string    `gorm:"type:text"`
	UnlockCheckAt      string
}

type NodeSelectorItem struct {
	ID            int
	Name          string
	LinkName      string
	NameMode      string
	EffectiveName string
	Group         string
	Source        string
	LinkCountry   string
	UnlockSummary string
	UnlockCheckAt string
}

func BuildNodeSelectorItem(node Node) NodeSelectorItem {
	effectiveName := node.EffectiveName()
	return NodeSelectorItem{
		ID:            node.ID,
		Name:          effectiveName,
		LinkName:      node.LinkName,
		NameMode:      NormalizeNodeNameMode(node.NameMode),
		EffectiveName: effectiveName,
		Group:         node.Group,
		Source:        node.Source,
		LinkCountry:   node.LinkCountry,
		UnlockSummary: node.UnlockSummary,
		UnlockCheckAt: node.UnlockCheckAt,
	}
}

func ToNodeSelectorItems(nodes []Node) []NodeSelectorItem {
	items := make([]NodeSelectorItem, 0, len(nodes))
	for _, node := range nodes {
		items = append(items, BuildNodeSelectorItem(node))
	}
	return items
}

const (
	// NodeNameModeLink 表示出站/订阅渲染时使用上游原始名称。
	NodeNameModeLink = "link"
	// NodeNameModeRemark 表示出站/订阅渲染时优先使用用户备注名称。
	NodeNameModeRemark = "remark"
	// NodeNameModeCustom 兼容“自定义名称”语义，落库仍统一为 remark。
	NodeNameModeCustom = NodeNameModeRemark

	QualityStatusUntested = "untested"
	QualityStatusSuccess  = "success"
	QualityStatusPartial  = "partial"
	QualityStatusFailed   = "failed"
	QualityStatusDisabled = "disabled"

	QualityFamilyIPv4 = "ipv4"
	QualityFamilyIPv6 = "ipv6"
)

// nodeCache 使用新的泛型缓存，支持二级索引
var nodeCache *cache.MapCache[int, Node]

// nodeCacheInitialized / nodeCacheInitializedDB 记录已完成全量加载的缓存与对应 DB 实例，
// 既可防止空来源（0节点机场）回退查库穿透，又能在测试切换 database.DB 且未重新 InitNodeCache 时安全回退查库。
var (
	nodeCacheInitialized   atomic.Pointer[cache.MapCache[int, Node]]
	nodeCacheInitializedDB atomic.Pointer[gorm.DB]
)

func isNodeCacheInitialized(currentCache *cache.MapCache[int, Node]) bool {
	if currentCache == nil || nodeCacheInitialized.Load() != currentCache {
		return false
	}
	initDB := nodeCacheInitializedDB.Load()
	return initDB != nil && initDB == database.DB
}

// ErrNodeNameExists 表示节点备注名称已被其他节点占用。
var ErrNodeNameExists = errors.New("node name already exists")

func init() {
	// 初始化节点缓存，主键为 ID
	nodeCache = cache.NewMapCache(func(n Node) int { return n.ID })
	// 添加二级索引
	nodeCache.AddIndex("group", func(n Node) string { return n.Group })
	nodeCache.AddIndex("source", func(n Node) string { return n.Source })
	nodeCache.AddIndex("country", func(n Node) string { return n.LinkCountry })
	nodeCache.AddIndex("protocol", func(n Node) string { return n.Protocol })
	nodeCache.AddIndex("sourceID", func(n Node) string { return fmt.Sprintf("%d", n.SourceID) })
	nodeCache.AddIndex("name", func(n Node) string { return n.Name })
	nodeCache.AddIndex("contentHash", func(n Node) string { return n.ContentHash })
	nodeCache.SetOnMutate(func() { cache.BumpSubscriptionRenderVersion() })
}

func hashNodeLink(link string) string {
	sum := sha256.Sum256([]byte(link))
	return hex.EncodeToString(sum[:])
}

func normalizeNodeRemarkName(name string) string {
	return strings.TrimSpace(name)
}

// FindNodeNameConflict 查询除当前节点外是否存在相同备注名称的节点。
func FindNodeNameConflict(name string, excludeID int) (Node, bool, error) {
	trimmedName := normalizeNodeRemarkName(name)
	if trimmedName == "" {
		return Node{}, false, nil
	}

	if nodeCache != nil {
		results := nodeCache.Filter(func(n Node) bool {
			return n.ID != excludeID && normalizeNodeRemarkName(n.Name) == trimmedName
		})
		if len(results) > 0 {
			return results[0], true, nil
		}
	}

	if database.DB == nil {
		return Node{}, false, nil
	}
	var node Node
	err := database.DB.Where("TRIM(name) = ? AND id <> ?", trimmedName, excludeID).First(&node).Error
	if err == nil {
		return node, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Node{}, false, nil
	}
	return Node{}, false, err
}

// EnsureNodeNameAvailable 校验备注名称在全局节点中唯一。
func EnsureNodeNameAvailable(name string, excludeID int) error {
	if _, exists, err := FindNodeNameConflict(name, excludeID); err != nil {
		return err
	} else if exists {
		return ErrNodeNameExists
	}
	return nil
}

func nodeNameReserved(name string, excludeID int, reserved map[string]bool) bool {
	trimmedName := normalizeNodeRemarkName(name)
	if trimmedName == "" {
		return false
	}
	if reserved != nil && reserved[trimmedName] {
		return true
	}
	_, exists, err := FindNodeNameConflict(trimmedName, excludeID)
	return err == nil && exists
}

func reserveNodeName(name string, reserved map[string]bool) string {
	if reserved != nil {
		reserved[name] = true
	}
	return name
}

func uniqueNodeNameWithBase(baseName string, excludeID int, reserved map[string]bool) string {
	baseName = normalizeNodeRemarkName(baseName)
	if baseName == "" {
		baseName = "未命名节点"
	}
	if !nodeNameReserved(baseName, excludeID, reserved) {
		return reserveNodeName(baseName, reserved)
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", baseName, suffix)
		if !nodeNameReserved(candidate, excludeID, reserved) {
			return reserveNodeName(candidate, reserved)
		}
	}
}

// GenerateUniqueNodeName 为自动导入节点生成全局唯一备注名称。
func GenerateUniqueNodeName(baseName string, excludeID int, reserved map[string]bool) string {
	return uniqueNodeNameWithBase(baseName, excludeID, reserved)
}

// GenerateUniqueNodeNameWithSource 在备注撞名时优先使用“原始名@来源”格式生成唯一备注。
func GenerateUniqueNodeNameWithSource(baseName string, sourceName string, excludeID int, reserved map[string]bool) string {
	baseName = normalizeNodeRemarkName(baseName)
	if baseName == "" {
		baseName = "未命名节点"
	}
	if !nodeNameReserved(baseName, excludeID, reserved) {
		return reserveNodeName(baseName, reserved)
	}
	sourceName = normalizeNodeRemarkName(sourceName)
	if sourceName != "" && sourceName != "manual" {
		return uniqueNodeNameWithBase(baseName+"@"+sourceName, excludeID, reserved)
	}
	return uniqueNodeNameWithBase(baseName, excludeID, reserved)
}

// NormalizeNodeNameMode 规范化节点名称模式，未知值统一回退到原始名称模式。
func NormalizeNodeNameMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case NodeNameModeRemark, "custom":
		return NodeNameModeRemark
	default:
		return NodeNameModeLink
	}
}

func effectiveNameFrom(name, linkName, mode string) string {
	trimmedName := strings.TrimSpace(name)
	trimmedLinkName := strings.TrimSpace(linkName)
	if NormalizeNodeNameMode(mode) == NodeNameModeRemark && trimmedName != "" {
		return name
	}
	if trimmedLinkName != "" {
		return linkName
	}
	return name
}

// EffectiveName 返回当前节点实际用于出站、订阅渲染和链式代理匹配的名称。
func (node Node) EffectiveName() string {
	return effectiveNameFrom(node.Name, node.LinkName, node.NameMode)
}

// UseRemarkName 判断当前节点是否应优先使用用户备注名称。
func (node Node) UseRemarkName() bool {
	return NormalizeNodeNameMode(node.NameMode) == NodeNameModeRemark && strings.TrimSpace(node.Name) != ""
}

// ShouldSyncNameFromLink 判断上游原始名称变化时是否应同步覆盖备注名称。
func (node Node) ShouldSyncNameFromLink() bool {
	return NormalizeNodeNameMode(node.NameMode) == NodeNameModeLink || strings.TrimSpace(node.LinkName) == strings.TrimSpace(node.Name)
}

// NameAfterLinkNameUpdate 返回原始名称刷新后应保存的备注名称。
func (node Node) NameAfterLinkNameUpdate(newLinkName string) string {
	if node.ShouldSyncNameFromLink() {
		return newLinkName
	}
	return node.Name
}

// NormalizeNameModeDefaults 补齐节点名称模式与历史名称兜底值。
func (node *Node) NormalizeNameModeDefaults() {
	if node == nil {
		return
	}
	node.NameMode = NormalizeNodeNameMode(node.NameMode)
	if strings.TrimSpace(node.Name) == "" {
		node.Name = node.LinkName
	}
	node.EffectiveNameValue = node.EffectiveName()
}

type nodeJSON Node

// NodeJSONResponse 是单节点 JSON 响应结构（不含自定义 MarshalJSON，供批量列表单趟编码并补充 EffectiveName）。
// Embedding Node itself would promote MarshalJSON and omit extra fields.
type NodeJSONResponse struct {
	nodeJSON
	EffectiveName string `json:"EffectiveName"`
}

// nodeJSONResponse 保留包内兼容别名供 NodeWithSort/PreviewNode 复用。
type nodeJSONResponse = NodeJSONResponse

func (node Node) jsonResponse() NodeJSONResponse {
	alias := nodeJSON(node)
	alias.NameMode = NormalizeNodeNameMode(node.NameMode)
	return NodeJSONResponse{
		nodeJSON:      alias,
		EffectiveName: node.EffectiveName(),
	}
}

// ToNodeResponse 构造节点 JSON 响应副本（不会修改 nodeCache 中的结构体，且绕过逐元素 MarshalJSON 双重编码）。
func (node Node) ToNodeResponse(includePurityDetail bool) NodeJSONResponse {
	resp := node.jsonResponse()
	if !includePurityDetail {
		resp.PurityDetail = ""
	}
	return resp
}

// ToNodeResponses 批量构造节点 JSON 响应切片（不修改缓存，避免 encoding/json 逐元素 MarshalJSON + Compact 二次编码）。
func ToNodeResponses(nodes []Node, includePurityDetail bool) []NodeJSONResponse {
	if len(nodes) == 0 {
		return []NodeJSONResponse{}
	}
	res := make([]NodeJSONResponse, len(nodes))
	for i := range nodes {
		res[i] = nodes[i].ToNodeResponse(includePurityDetail)
	}
	return res
}

// MarshalJSON 在所有节点 JSON 响应中补充 EffectiveName，同时保留原始 Name/LinkName。
func (node Node) MarshalJSON() ([]byte, error) {
	return json.Marshal(node.jsonResponse())
}

func (node *Node) syncLinkHash() {
	node.LinkHash = hashNodeLink(node.Link)
}

// NormalizeNodeForImport 补齐跨版本迁移时可能缺失的派生字段。
func NormalizeNodeForImport(node *Node) {
	if node == nil {
		return
	}
	node.NormalizeNameModeDefaults()

	if node.Link != "" {
		node.syncLinkHash()
		if node.Protocol == "" {
			node.Protocol = protocol.GetProtocolFromLink(node.Link)
		}
		if node.ContentHash == "" {
			if proxy, err := protocol.LinkToProxy(protocol.Urls{Url: node.Link}, protocol.OutputConfig{}); err == nil {
				node.ContentHash = protocol.GenerateProxyContentHash(proxy)
			}
		}
	}

	if node.SpeedStatus == "" {
		switch {
		case node.Speed > 0:
			node.SpeedStatus = "success"
		case node.Speed == -1:
			node.SpeedStatus = "error"
		default:
			node.SpeedStatus = "untested"
		}
	}

	if node.DelayStatus == "" {
		switch {
		case node.DelayTime > 0:
			node.DelayStatus = "success"
		case node.DelayTime == -1:
			node.DelayStatus = "timeout"
		default:
			node.DelayStatus = "untested"
		}
	}

	if node.CreatedAt.IsZero() {
		node.CreatedAt = time.Now()
	}
	if node.UpdatedAt.IsZero() {
		node.UpdatedAt = node.CreatedAt
	}

	if node.QualityStatus == "" {
		switch {
		case node.FraudScore >= 0:
			node.QualityStatus = QualityStatusSuccess
		case node.FraudScore < 0:
			node.QualityStatus = QualityStatusUntested
		}
	}

	if node.QualityStatus == QualityStatusSuccess {
		if node.FraudScore >= 0 && (strings.TrimSpace(node.PurityTier) == "" || node.PurityScore < 0) {
			score, tier, detail := ComputeL1Purity(node.FraudScore, node.IsResidential, node.IsBroadcast, time.Now().UTC())
			node.PurityScore = score
			node.PurityTier = tier
			if strings.TrimSpace(node.PurityDetail) == "" {
				node.PurityDetail = detail
			}
		}
		if strings.TrimSpace(node.QualityCheckAt) == "" {
			if parsed, ok := ParseQualityCheckTime("", node.PurityDetail); ok {
				node.QualityCheckAt = FormatQualityCheckTime(parsed)
			}
		}
	} else if strings.TrimSpace(node.PurityTier) == "" && node.PurityScore == 0 {
		node.PurityScore = -1
	}

	if node.QualityFamily == "" && node.LandingIP != "" {
		if strings.Contains(node.LandingIP, ":") {
			node.QualityFamily = QualityFamilyIPv6
		} else {
			node.QualityFamily = QualityFamilyIPv4
		}
	}

	if node.UnlockSummary == "" && node.UnlockCheckAt == "" {
		node.UnlockSummary = ""
	}
}

// InitNodeCache 初始化节点缓存
func InitNodeCache() error {
	utils.Info("加载节点列表到缓存")
	var nodes []Node
	if err := database.DB.Find(&nodes).Error; err != nil {
		return err
	}

	// 使用批量加载方式初始化缓存
	nodeCache.LoadAll(nodes)
	nodeCacheInitializedDB.Store(database.DB)
	nodeCacheInitialized.Store(nodeCache)
	utils.Info("节点缓存初始化完成，共加载 %d 个节点", nodeCache.Count())

	// 注册到缓存管理器
	cache.Manager.Register("node", nodeCache)
	return nil
}

// UpdateNodeCache 更新节点缓存（供外部包使用）
func UpdateNodeCache(id int, node Node) {
	node.NormalizeNameModeDefaults()
	if node.Link != "" {
		node.syncLinkHash()
	}
	nodeCache.Set(id, node)
}

// FindNodeLinkConflict 查询除当前节点外是否存在相同原始链接的节点。
func FindNodeLinkConflict(link string, excludeID int) (Node, bool, error) {
	var existingNode Node
	err := database.DB.Where("link = ? AND id != ?", link, excludeID).First(&existingNode).Error
	if err == nil {
		return existingNode, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Node{}, false, nil
	}
	return Node{}, false, err
}

// UpdateNodeFields 按字段更新节点并同步缓存。
func UpdateNodeFields(id int, updates map[string]any) error {
	if mode, ok := updates["NameMode"].(string); ok {
		updates["name_mode"] = NormalizeNodeNameMode(mode)
		delete(updates, "NameMode")
	}
	if mode, ok := updates["name_mode"].(string); ok {
		updates["name_mode"] = NormalizeNodeNameMode(mode)
	}
	if link, ok := updates["link"].(string); ok {
		updates["link_hash"] = hashNodeLink(link)
	}
	if name, ok := updates["name"].(string); ok {
		if err := EnsureNodeNameAvailable(name, id); err != nil {
			return err
		}
	}
	if err := database.DB.Model(&Node{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return err
	}
	if cachedNode, ok := nodeCache.Get(id); ok {
		if link, ok := updates["link"].(string); ok {
			cachedNode.Link = link
			cachedNode.LinkHash = hashNodeLink(link)
		}
		if clashExtra, ok := updates["clash_extra"].(string); ok {
			cachedNode.ClashExtra = clashExtra
		}
		if linkName, ok := updates["link_name"].(string); ok {
			cachedNode.LinkName = linkName
		}
		if name, ok := updates["name"].(string); ok {
			cachedNode.Name = name
		}
		if nameMode, ok := updates["name_mode"].(string); ok {
			cachedNode.NameMode = NormalizeNodeNameMode(nameMode)
		}
		if linkCountry, ok := updates["link_country"].(string); ok {
			cachedNode.LinkCountry = linkCountry
		}
		if landingIP, ok := updates["landing_ip"].(string); ok {
			cachedNode.LandingIP = landingIP
		}
		if isBroadcast, ok := updates["is_broadcast"].(bool); ok {
			cachedNode.IsBroadcast = isBroadcast
		}
		if isResidential, ok := updates["is_residential"].(bool); ok {
			cachedNode.IsResidential = isResidential
		}
		if fraudScore, ok := updates["fraud_score"].(int); ok {
			cachedNode.FraudScore = fraudScore
		}
		if qualityStatus, ok := updates["quality_status"].(string); ok {
			cachedNode.QualityStatus = qualityStatus
		}
		if qualityFamily, ok := updates["quality_family"].(string); ok {
			cachedNode.QualityFamily = qualityFamily
		}
		if qualityCheckAt, ok := updates["quality_check_at"].(string); ok {
			cachedNode.QualityCheckAt = qualityCheckAt
		}
		if purityScore, ok := updates["purity_score"].(int); ok {
			cachedNode.PurityScore = purityScore
		}
		if purityTier, ok := updates["purity_tier"].(string); ok {
			cachedNode.PurityTier = purityTier
		}
		if purityDetail, ok := updates["purity_detail"].(string); ok {
			cachedNode.PurityDetail = purityDetail
		}
		cachedNode.EffectiveNameValue = cachedNode.EffectiveName()
		nodeCache.Set(id, cachedNode)
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// Add 添加节点
func (node *Node) Add() error {
	node.NormalizeNameModeDefaults()
	if err := EnsureNodeNameAvailable(node.Name, node.ID); err != nil {
		return err
	}
	node.syncLinkHash()
	// Write-Through: 先写数据库
	err := database.DB.Create(node).Error
	if err != nil {
		return err
	}
	// 再更新缓存
	nodeCache.Set(node.ID, *node)
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// Update 更新节点
func (node *Node) Update() error {
	node.NormalizeNameModeDefaults()
	if err := EnsureNodeNameAvailable(node.Name, node.ID); err != nil {
		return err
	}
	node.syncLinkHash()
	node.UpdatedAt = time.Now()
	// Write-Through: 先写数据库
	err := database.DB.Model(node).Select("Name", "NameMode", "Link", "ClashExtra", "LinkHash", "DialerProxyName", "Group", "LinkName", "LinkAddress", "LinkHost", "LinkPort", "LinkCountry", "Protocol", "ContentHash", "UpdatedAt").Updates(node).Error
	if err != nil {
		return err
	}
	// 更新缓存：获取完整节点后更新
	if cachedNode, ok := nodeCache.Get(node.ID); ok {
		cachedNode.Name = node.Name
		cachedNode.NameMode = node.NameMode
		cachedNode.Link = node.Link
		cachedNode.ClashExtra = node.ClashExtra
		cachedNode.LinkHash = node.LinkHash
		cachedNode.DialerProxyName = node.DialerProxyName
		cachedNode.Group = node.Group
		cachedNode.LinkName = node.LinkName
		cachedNode.LinkAddress = node.LinkAddress
		cachedNode.LinkHost = node.LinkHost
		cachedNode.LinkPort = node.LinkPort
		cachedNode.LinkCountry = node.LinkCountry
		cachedNode.Protocol = node.Protocol
		cachedNode.ContentHash = node.ContentHash
		cachedNode.UpdatedAt = node.UpdatedAt
		cachedNode.EffectiveNameValue = cachedNode.EffectiveName()
		nodeCache.Set(node.ID, cachedNode)
	} else {
		// 缓存未命中，从 DB 读取完整数据
		var fullNode Node
		if err := database.DB.First(&fullNode, node.ID).Error; err == nil {
			nodeCache.Set(node.ID, fullNode)
		}
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// UpdateSpeed 更新节点测速结果
func (node *Node) UpdateSpeed() error {
	err := database.DB.Model(node).Select("Speed", "SpeedStatus", "LinkCountry", "LandingIP", "DelayTime", "DelayStatus", "LatencyCheckAt", "SpeedCheckAt", "IsBroadcast", "IsResidential", "FraudScore", "PurityScore", "PurityTier", "PurityDetail", "QualityStatus", "QualityFamily", "QualityCheckAt", "UnlockSummary", "UnlockCheckAt").Updates(node).Error
	if err != nil {
		return err
	}

	if cachedNode, ok := nodeCache.Get(node.ID); ok {
		cachedNode.Speed = node.Speed
		cachedNode.SpeedStatus = node.SpeedStatus
		cachedNode.DelayTime = node.DelayTime
		cachedNode.DelayStatus = node.DelayStatus
		cachedNode.LatencyCheckAt = node.LatencyCheckAt
		cachedNode.SpeedCheckAt = node.SpeedCheckAt
		cachedNode.LinkCountry = node.LinkCountry
		cachedNode.LandingIP = node.LandingIP
		cachedNode.IsBroadcast = node.IsBroadcast
		cachedNode.IsResidential = node.IsResidential
		cachedNode.FraudScore = node.FraudScore
		cachedNode.PurityScore = node.PurityScore
		cachedNode.PurityTier = node.PurityTier
		cachedNode.PurityDetail = node.PurityDetail
		cachedNode.QualityStatus = node.QualityStatus
		cachedNode.QualityFamily = node.QualityFamily
		cachedNode.QualityCheckAt = node.QualityCheckAt
		cachedNode.UnlockSummary = node.UnlockSummary
		cachedNode.UnlockCheckAt = node.UnlockCheckAt
		nodeCache.Set(node.ID, cachedNode)
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// SpeedTestResult 测速结果结构（用于批量更新）
type SpeedTestResult struct {
	NodeID          int
	Speed           float64
	SpeedStatus     string
	DelayTime       int
	DelayStatus     string
	LatencyCheckAt  string
	SpeedCheckAt    string
	LinkCountry     string
	LandingIP       string
	SkipSpeedFields bool // 是否跳过速度相关字段更新（用于TCP模式保留速度结果）
	IsBroadcast     bool // IP来源：true=广播IP
	IsResidential   bool // 是否住宅IP
	FraudScore      int  // 欺诈评分（0-100，-1=未检测）
	PurityScore     int  // 综合纯净度评分（0-100，-1=未检测）
	PurityTier      string
	PurityDetail    string
	QualityStatus   string
	QualityFamily   string
	QualityCheckAt  string
	QualitySkipped  bool // 运行时标记：命中有效期内质量免测缓存，不落库、仅用于跳过后续 L2 富化
	UnlockSummary   string
	UnlockCheckAt   string
}

// BatchUpdateSpeedResults 批量更新测速结果（高效 + 容错）
// 优化策略：
// 1. 分块处理避免 SQLite 变量限制和长时间锁定
// 2. 每块使用 CASE WHEN 批量更新（一条 SQL 更新多条记录）
// 3. 批量更新失败时，降级到逐条更新以保证容错性
// 4. 单条失败只记录日志，不影响其他记录
// 5. 支持 SkipSpeedFields 标记，跳过速度相关字段更新
func BatchUpdateSpeedResults(results []SpeedTestResult) error {
	if len(results) == 0 {
		return nil
	}

	// 分离需要更新速度字段和不需要的结果
	var normalResults []SpeedTestResult
	var skipSpeedResults []SpeedTestResult
	for _, r := range results {
		if r.SkipSpeedFields {
			skipSpeedResults = append(skipSpeedResults, r)
		} else {
			normalResults = append(normalResults, r)
		}
	}

	successCount := 0
	totalAttempts := len(results)

	// 处理需要更新速度字段的结果
	if len(normalResults) > 0 {
		chunks := chunkSpeedResults(normalResults, database.BatchSize)
		for chunkIdx, chunk := range chunks {
			batchSuccess, batchErr := tryBatchUpdateWithCaseWhen(chunk, false)
			if batchErr == nil {
				successCount += batchSuccess
				batchUpdateNodeCache(chunk, false)
			} else {
				utils.Warn("分块 %d 批量更新失败，降级到逐条更新: %v", chunkIdx, batchErr)
				individualSuccess := fallbackToIndividualSpeedUpdate(chunk, false)
				successCount += individualSuccess
			}
		}
	}

	// 处理跳过速度字段的结果
	if len(skipSpeedResults) > 0 {
		chunks := chunkSpeedResults(skipSpeedResults, database.BatchSize)
		for chunkIdx, chunk := range chunks {
			batchSuccess, batchErr := tryBatchUpdateWithCaseWhen(chunk, true)
			if batchErr == nil {
				successCount += batchSuccess
				batchUpdateNodeCache(chunk, true)
			} else {
				utils.Warn("分块 %d (跳过速度) 批量更新失败，降级到逐条更新: %v", chunkIdx, batchErr)
				individualSuccess := fallbackToIndividualSpeedUpdate(chunk, true)
				successCount += individualSuccess
			}
		}
	}

	if successCount > 0 {
		cache.BumpSubscriptionRenderVersion()
	}
	utils.Info("批量更新测速结果完成: 尝试 %d 个，成功 %d 个 (其中 %d 个跳过速度更新)", totalAttempts, successCount, len(skipSpeedResults))
	return nil
}

// speedResultField 定义测速结果字段的映射关系
type speedResultField struct {
	column    string                         // 数据库列名
	valueFunc func(r SpeedTestResult) string // 获取值的函数
}

// speedResultFields 测速结果字段映射表（新增字段只需在此处添加）
var speedResultFields = []speedResultField{
	{"speed", func(r SpeedTestResult) string { return fmt.Sprintf("%f", r.Speed) }},
	{"speed_status", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.SpeedStatus)) }},
	{"delay_time", func(r SpeedTestResult) string { return fmt.Sprintf("%d", r.DelayTime) }},
	{"delay_status", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.DelayStatus)) }},
	{"latency_check_at", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.LatencyCheckAt)) }},
	{"speed_check_at", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.SpeedCheckAt)) }},
	{"link_country", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.LinkCountry)) }},
	{"landing_ip", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.LandingIP)) }},
	{"is_broadcast", func(r SpeedTestResult) string {
		if r.IsBroadcast {
			return "TRUE"
		}
		return "FALSE"
	}},
	{"is_residential", func(r SpeedTestResult) string {
		if r.IsResidential {
			return "TRUE"
		}
		return "FALSE"
	}},
	{"fraud_score", func(r SpeedTestResult) string { return fmt.Sprintf("%d", r.FraudScore) }},
	{"purity_score", func(r SpeedTestResult) string { return fmt.Sprintf("%d", r.PurityScore) }},
	{"purity_tier", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.PurityTier)) }},
	{"purity_detail", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.PurityDetail)) }},
	{"quality_status", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.QualityStatus)) }},
	{"quality_family", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.QualityFamily)) }},
	{"quality_check_at", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.QualityCheckAt)) }},
	{"unlock_summary", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.UnlockSummary)) }},
	{"unlock_check_at", func(r SpeedTestResult) string { return fmt.Sprintf("'%s'", escapeSQL(r.UnlockCheckAt)) }},
}

// tryBatchUpdateWithCaseWhen 使用 CASE WHEN 批量更新（高效）
// 生成形如: UPDATE nodes SET speed = CASE id WHEN 1 THEN 100.5 WHEN 2 THEN 200.3 END, ... WHERE id IN (1,2)
// skipSpeed 为 true 时跳过 speed 和 speed_status 字段
func tryBatchUpdateWithCaseWhen(chunk []SpeedTestResult, skipSpeed bool) (int, error) {
	if len(chunk) == 0 {
		return 0, nil
	}

	var sb strings.Builder
	sb.WriteString("UPDATE nodes SET ")

	// 遍历字段映射表，生成 CASE WHEN 语句
	first := true
	for _, field := range speedResultFields {
		// 跳过速度相关字段
		if skipSpeed && (field.column == "speed" || field.column == "speed_status" || field.column == "speed_check_at") {
			continue
		}
		if !first {
			sb.WriteString(", ")
		}
		first = false
		sb.WriteString(field.column)
		sb.WriteString(" = CASE id ")
		for _, r := range chunk {
			fmt.Fprintf(&sb, "WHEN %d THEN %s ", r.NodeID, field.valueFunc(r))
		}
		sb.WriteString("END")
	}

	// WHERE 子句
	sb.WriteString(" WHERE id IN (")
	for i, r := range chunk {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, "%d", r.NodeID)
	}
	sb.WriteString(")")

	// 执行 SQL
	result := database.DB.Exec(sb.String())

	if result.Error != nil {
		return 0, result.Error
	}

	return int(result.RowsAffected), nil
}

// escapeSQL 转义 SQL 字符串中的特殊字符，防止 SQL 注入
func escapeSQL(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

// batchUpdateNodeCache 批量更新节点缓存
// skipSpeed 为 true 时跳过速度相关字段
func batchUpdateNodeCache(chunk []SpeedTestResult, skipSpeed bool) {
	for _, r := range chunk {
		if cachedNode, ok := nodeCache.Get(r.NodeID); ok {
			if !skipSpeed {
				cachedNode.Speed = r.Speed
				cachedNode.SpeedStatus = r.SpeedStatus
				cachedNode.SpeedCheckAt = r.SpeedCheckAt
			}
			cachedNode.DelayTime = r.DelayTime
			cachedNode.DelayStatus = r.DelayStatus
			cachedNode.LatencyCheckAt = r.LatencyCheckAt
			cachedNode.LinkCountry = r.LinkCountry
			cachedNode.LandingIP = r.LandingIP
			cachedNode.IsBroadcast = r.IsBroadcast
			cachedNode.IsResidential = r.IsResidential
			cachedNode.FraudScore = r.FraudScore
			cachedNode.PurityScore = r.PurityScore
			cachedNode.PurityTier = r.PurityTier
			cachedNode.PurityDetail = r.PurityDetail
			cachedNode.QualityStatus = r.QualityStatus
			cachedNode.QualityFamily = r.QualityFamily
			cachedNode.QualityCheckAt = r.QualityCheckAt
			cachedNode.UnlockSummary = r.UnlockSummary
			cachedNode.UnlockCheckAt = r.UnlockCheckAt
			nodeCache.Set(r.NodeID, cachedNode)
		}
	}
}

// fallbackToIndividualSpeedUpdate 降级到逐条更新（容错）
// skipSpeed 为 true 时跳过速度相关字段
func fallbackToIndividualSpeedUpdate(chunk []SpeedTestResult, skipSpeed bool) int {
	successCount := 0
	for _, r := range chunk {
		updates := map[string]any{
			"delay_time":       r.DelayTime,
			"delay_status":     r.DelayStatus,
			"latency_check_at": r.LatencyCheckAt,
			"link_country":     r.LinkCountry,
			"landing_ip":       r.LandingIP,
			"is_broadcast":     r.IsBroadcast,
			"is_residential":   r.IsResidential,
			"fraud_score":      r.FraudScore,
			"purity_score":     r.PurityScore,
			"purity_tier":      r.PurityTier,
			"purity_detail":    r.PurityDetail,
			"quality_status":   r.QualityStatus,
			"quality_family":   r.QualityFamily,
			"quality_check_at": r.QualityCheckAt,
			"unlock_summary":   r.UnlockSummary,
			"unlock_check_at":  r.UnlockCheckAt,
		}
		if !skipSpeed {
			updates["speed"] = r.Speed
			updates["speed_status"] = r.SpeedStatus
			updates["speed_check_at"] = r.SpeedCheckAt
		}

		err := database.DB.Model(&Node{}).Where("id = ?", r.NodeID).Updates(updates).Error

		if err != nil {
			utils.Error("节点 ID=%d 更新失败: %v", r.NodeID, err)
			continue
		}
		successCount++

		// 逐条更新缓存
		if cachedNode, ok := nodeCache.Get(r.NodeID); ok {
			if !skipSpeed {
				cachedNode.Speed = r.Speed
				cachedNode.SpeedStatus = r.SpeedStatus
				cachedNode.SpeedCheckAt = r.SpeedCheckAt
			}
			cachedNode.DelayTime = r.DelayTime
			cachedNode.DelayStatus = r.DelayStatus
			cachedNode.LatencyCheckAt = r.LatencyCheckAt
			cachedNode.LinkCountry = r.LinkCountry
			cachedNode.LandingIP = r.LandingIP
			cachedNode.IsBroadcast = r.IsBroadcast
			cachedNode.IsResidential = r.IsResidential
			cachedNode.FraudScore = r.FraudScore
			cachedNode.PurityScore = r.PurityScore
			cachedNode.PurityTier = r.PurityTier
			cachedNode.PurityDetail = r.PurityDetail
			cachedNode.QualityStatus = r.QualityStatus
			cachedNode.QualityFamily = r.QualityFamily
			cachedNode.QualityCheckAt = r.QualityCheckAt
			cachedNode.UnlockSummary = r.UnlockSummary
			cachedNode.UnlockCheckAt = r.UnlockCheckAt
			nodeCache.Set(r.NodeID, cachedNode)
		}
	}
	return successCount
}

// chunkSpeedResults 将测速结果切片分块
func chunkSpeedResults(results []SpeedTestResult, chunkSize int) [][]SpeedTestResult {
	if chunkSize <= 0 {
		chunkSize = database.BatchSize
	}

	var chunks [][]SpeedTestResult
	for i := 0; i < len(results); i += chunkSize {
		end := i + chunkSize
		if end > len(results) {
			end = len(results)
		}
		chunks = append(chunks, results[i:end])
	}
	return chunks
}

// chunkNodes 将节点切片分块
func chunkNodes(nodes []Node, chunkSize int) [][]Node {
	if chunkSize <= 0 {
		chunkSize = database.BatchSize
	}

	var chunks [][]Node
	for i := 0; i < len(nodes); i += chunkSize {
		end := i + chunkSize
		if end > len(nodes) {
			end = len(nodes)
		}
		chunks = append(chunks, nodes[i:end])
	}
	return chunks
}

// Find 查找节点是否重复
func (node *Node) Find() error {
	// 优先用 link 精确查找（link 全局唯一）
	if node.Link != "" {
		node.syncLinkHash()
		results := nodeCache.Filter(func(n Node) bool {
			return n.Link == node.Link
		})
		if len(results) > 0 {
			*node = results[0]
			return nil
		}

		// 缓存未命中，查 DB
		err := database.DB.Where("link_hash = ?", node.LinkHash).First(node).Error
		if err != nil {
			return err
		}

		// 更新缓存
		nodeCache.Set(node.ID, *node)
		return nil
	}

	// 否则用 name 查找（可能不唯一，适合历史兼容；更推荐使用 FindByName）
	if node.Name == "" {
		return fmt.Errorf("node link or name is required")
	}
	results := nodeCache.GetByIndex("name", node.Name)
	if len(results) > 0 {
		*node = results[0]
		return nil
	}

	// 缓存未命中，查 DB
	err := database.DB.Where("name = ?", node.Name).First(node).Error
	if err != nil {
		return err
	}

	// 更新缓存
	nodeCache.Set(node.ID, *node)
	return nil
}

// FindByName 仅通过名称查找节点（精确匹配）
// 用于订阅节点关联场景，避免 Find() 中 link="" 条件导致的错误匹配
func (node *Node) FindByName() error {
	if node.Name == "" {
		return fmt.Errorf("node name is required")
	}

	// 使用缓存二级索引精确查找
	results := nodeCache.GetByIndex("name", node.Name)
	if len(results) > 0 {
		*node = results[0]
		return nil
	}

	// 缓存未命中，查 DB
	err := database.DB.Where("name = ?", node.Name).First(node).Error
	if err != nil {
		return err
	}

	// 更新缓存
	nodeCache.Set(node.ID, *node)
	return nil
}

// GetByID 根据ID查找节点
func (node *Node) GetByID() error {
	if cachedNode, ok := nodeCache.Get(node.ID); ok {
		*node = cachedNode
		return nil
	}

	// 缓存未命中，查 DB
	err := database.DB.First(node, node.ID).Error
	if err != nil {
		return err
	}

	// 更新缓存
	nodeCache.Set(node.ID, *node)
	return nil
}

// GetNodesByIDs 根据ID列表批量获取节点
func GetNodesByIDs(ids []int) ([]Node, error) {
	if len(ids) == 0 {
		return []Node{}, nil
	}

	nodes := make([]Node, 0, len(ids))

	// 优先从缓存获取
	for _, id := range ids {
		if n, found := nodeCache.Get(id); found {
			nodes = append(nodes, n)
		}
	}

	// 如果缓存命中率100%，直接返回
	if len(nodes) == len(ids) {
		return nodes, nil
	}

	// 否则从数据库获取全部（确保数据一致性）
	nodes = make([]Node, 0, len(ids))
	if err := database.DB.Where("id IN ?", ids).Find(&nodes).Error; err != nil {
		return nil, err
	}
	return nodes, nil
}

// List 节点列表
func (node *Node) List() ([]Node, error) {
	// 使用 GetAllSorted 获取排序的节点列表
	nodes := nodeCache.GetAllSorted(func(a, b Node) bool {
		return a.ID < b.ID
	})
	return nodes, nil
}

// UntaggedNodeFilterValue 无标签虚拟过滤值，可用于 NodeFilter.Tags（仅看无标签）与 NodeFilter.ExcludeTags（排除无标签）。
const UntaggedNodeFilterValue = "__untagged__"

type NodeFilter struct {
	Search          string   // 搜索关键词（匹配节点名称、链接或落地IP）
	Group           string   // 分组过滤
	Source          string   // 来源过滤
	Protocol        string   // 协议类型过滤（如 vmess, vless, trojan 等）
	MaxDelay        int      // 最大延迟(ms)，只显示延迟在此值以下的节点
	MinSpeed        float64  // 最低速度(MB/s)，只显示速度在此值以上的节点
	SpeedStatus     string   // 速度状态过滤: untested, success, timeout, error, not_failed, failed_or_timeout
	DelayStatus     string   // 延迟状态过滤: untested, success, timeout, error, not_failed, failed_or_timeout
	Countries       []string // 国家代码过滤
	Tags            []string // 包含标签过滤（OR：匹配任一标签，支持 "__untagged__" 表示无标签）
	ExcludeTags     []string // 排除标签过滤（NOR：命中任一标签即排除，支持 "__untagged__" 表示排除无标签）
	SortBy          string   // 排序字段: "delay"、"speed" 或 "purity"
	SortOrder       string   // 排序顺序: "asc" 或 "desc"
	MaxFraudScore   int      // 最大欺诈评分（0=不限制）
	PurityTier      string   // 单档位纯净度过滤（向后兼容）
	PurityTiers     []string // 多档位纯净度过滤（S/A/B/C/D/untested）
	ResidentialType string   // 住宅属性过滤: residential/datacenter/untested
	IPType          string   // IP类型过滤: native/broadcast/untested
	QualityStatus   string
	UnlockProvider  string
	UnlockStatus    string
	UnlockKeyword   string
	UnlockRules     []UnlockFilterRule
	UnlockRuleMode  string
	ExcludeIDs      []int
}

func hasNodeQualityData(n Node) bool {
	return n.QualityStatus == QualityStatusSuccess
}

func getNodeQualityStatusValue(n Node) string {
	if n.QualityStatus != "" {
		return n.QualityStatus
	}
	if n.FraudScore >= 0 {
		return QualityStatusSuccess
	}
	return QualityStatusUntested
}

func getNodeResidentialTypeValue(n Node) string {
	if !hasNodeQualityData(n) {
		return "untested"
	}
	if n.IsResidential {
		return "residential"
	}
	return "datacenter"
}

func getNodeIPTypeValue(n Node) string {
	if !hasNodeQualityData(n) {
		return "untested"
	}
	if n.IsBroadcast {
		return "broadcast"
	}
	return "native"
}

func getNodePurityTierValue(n Node) string {
	if getNodeQualityStatusValue(n) != QualityStatusSuccess {
		return PurityTierUntested
	}
	tier := NormalizePurityTier(n.PurityTier)
	if tier == "" || tier == PurityTierUntested {
		return PurityTierUntested
	}
	return tier
}

func getNodePurityScoreValue(n Node) int {
	if getNodeQualityStatusValue(n) != QualityStatusSuccess || n.PurityScore < 0 {
		return -1
	}
	return n.PurityScore
}

func matchNodePurityTiers(n Node, allowed map[string]bool) bool {
	if len(allowed) == 0 {
		return true
	}
	return allowed[getNodePurityTierValue(n)]
}

// PropagateLandingIPPurity 批量更新数据库与节点缓存中所有共享同一 landing_ip 且质量状态为 success 的节点，并刷新订阅渲染版本。
func PropagateLandingIPPurity(landingIP string, score int, tier string, detailJSON string) (int, error) {
	ip := strings.TrimSpace(landingIP)
	if ip == "" || database.DB == nil {
		return 0, nil
	}
	normTier := NormalizePurityTier(tier)
	if normTier == PurityTierUntested {
		normTier = ""
	}

	var matchedIDs []int
	if err := database.DB.Model(&Node{}).
		Where("landing_ip = ? AND quality_status = ?", ip, QualityStatusSuccess).
		Pluck("id", &matchedIDs).Error; err != nil {
		return 0, err
	}
	if len(matchedIDs) == 0 {
		return 0, nil
	}

	checkedAtStr := FormatQualityCheckTime(time.Now())
	updates := map[string]any{
		"purity_score":     score,
		"purity_tier":      normTier,
		"purity_detail":    detailJSON,
		"quality_check_at": checkedAtStr,
	}
	res := database.DB.Model(&Node{}).
		Where("id IN ?", matchedIDs).
		Updates(updates)
	if res.Error != nil {
		return 0, res.Error
	}

	for _, id := range matchedIDs {
		if cachedNode, ok := nodeCache.Get(id); ok {
			cachedNode.PurityScore = score
			cachedNode.PurityTier = normTier
			cachedNode.PurityDetail = detailJSON
			cachedNode.QualityCheckAt = checkedAtStr
			nodeCache.Set(id, cachedNode)
		}
	}
	cache.BumpSubscriptionRenderVersion()
	return len(matchedIDs), nil
}

// LandingIPPuritySummary 表示批量测速后某个唯一落地 IP 的融合纯净度摘要，用于兄弟节点批量联动更新。
type LandingIPPuritySummary struct {
	Score      int
	Tier       string
	DetailJSON string
}

// BatchPropagateLandingIPPurity 批量将多个落地 IP 的融合纯净度联动更新至库内同落地 IP 的外部兄弟节点（跳过 excludeNodeIDs）。
// 仅执行单次查询（超过 500 个唯一 IP 时分块）定位外部兄弟节点；若无外部兄弟节点则 0 写事务立即返回；
// 否则在单个事务内按落地 IP 分组更新、同步 nodeCache，并仅调用一次 cache.BumpSubscriptionRenderVersion()。
func BatchPropagateLandingIPPurity(summaries map[string]LandingIPPuritySummary, excludeNodeIDs map[int]struct{}) (int, error) {
	if len(summaries) == 0 || database.DB == nil {
		return 0, nil
	}

	normalizedSummaries := make(map[string]LandingIPPuritySummary, len(summaries))
	ips := make([]string, 0, len(summaries))
	for rawIP, summary := range summaries {
		ip := strings.TrimSpace(rawIP)
		if ip == "" {
			continue
		}
		normTier := NormalizePurityTier(summary.Tier)
		if normTier == PurityTierUntested {
			normTier = ""
		}
		if _, exists := normalizedSummaries[ip]; !exists {
			ips = append(ips, ip)
		}
		normalizedSummaries[ip] = LandingIPPuritySummary{
			Score:      summary.Score,
			Tier:       normTier,
			DetailJSON: summary.DetailJSON,
		}
	}
	if len(ips) == 0 {
		return 0, nil
	}
	sort.Strings(ips)

	type siblingRow struct {
		ID        int    `gorm:"column:id"`
		LandingIP string `gorm:"column:landing_ip"`
	}

	const queryChunkSize = 500
	siblingsByIP := make(map[string][]int)
	totalSiblings := 0
	for start := 0; start < len(ips); start += queryChunkSize {
		end := start + queryChunkSize
		if end > len(ips) {
			end = len(ips)
		}
		var rows []siblingRow
		if err := database.DB.Model(&Node{}).
			Select("id, landing_ip").
			Where("landing_ip IN ? AND quality_status = ?", ips[start:end], QualityStatusSuccess).
			Find(&rows).Error; err != nil {
			return 0, err
		}
		for _, row := range rows {
			if _, excluded := excludeNodeIDs[row.ID]; excluded {
				continue
			}
			ip := strings.TrimSpace(row.LandingIP)
			if _, ok := normalizedSummaries[ip]; !ok {
				continue
			}
			siblingsByIP[ip] = append(siblingsByIP[ip], row.ID)
			totalSiblings++
		}
	}

	if totalSiblings == 0 {
		return 0, nil
	}

	checkedAtStr := FormatQualityCheckTime(time.Now())
	orderedSiblingIPs := make([]string, 0, len(siblingsByIP))
	for ip := range siblingsByIP {
		orderedSiblingIPs = append(orderedSiblingIPs, ip)
	}
	sort.Strings(orderedSiblingIPs)

	if err := database.WithRetry(3, 50*time.Millisecond, func() error {
		return database.WithTransaction(func(tx *gorm.DB) error {
			for _, ip := range orderedSiblingIPs {
				summary := normalizedSummaries[ip]
				updates := map[string]any{
					"purity_score":     summary.Score,
					"purity_tier":      summary.Tier,
					"purity_detail":    summary.DetailJSON,
					"quality_check_at": checkedAtStr,
				}
				for _, chunk := range database.ChunkIntSlice(siblingsByIP[ip], queryChunkSize) {
					if err := tx.Model(&Node{}).Where("id IN ?", chunk).Updates(updates).Error; err != nil {
						return err
					}
				}
			}
			return nil
		})
	}); err != nil {
		return 0, err
	}

	for _, ip := range orderedSiblingIPs {
		summary := normalizedSummaries[ip]
		for _, id := range siblingsByIP[ip] {
			if cachedNode, ok := nodeCache.Get(id); ok {
				cachedNode.PurityScore = summary.Score
				cachedNode.PurityTier = summary.Tier
				cachedNode.PurityDetail = summary.DetailJSON
				cachedNode.QualityCheckAt = checkedAtStr
				nodeCache.Set(id, cachedNode)
			}
		}
	}
	cache.BumpSubscriptionRenderVersion()
	return totalSiblings, nil
}

// PropagateLandingIPPurityReport 将完整 v2 PurityReport 同步回写至所有共享同一 landing_ip 的节点（含 is_residential / is_broadcast / fraud_score 与缓存刷新）。
func PropagateLandingIPPurityReport(landingIP string, report PurityReport, detailJSON string) (int, error) {
	ip := strings.TrimSpace(landingIP)
	if ip == "" || database.DB == nil {
		return 0, nil
	}
	normTier := NormalizePurityTier(report.Tier)
	if normTier == PurityTierUntested {
		normTier = ""
	}
	if normTier == "" {
		return 0, nil
	}

	var matchedNodes []Node
	if err := database.DB.Where("landing_ip = ?", ip).Find(&matchedNodes).Error; err != nil {
		return 0, err
	}
	if len(matchedNodes) == 0 {
		return 0, nil
	}

	fam := ""
	if parsed := net.ParseIP(ip); parsed != nil {
		if parsed.To4() != nil {
			fam = QualityFamilyIPv4
		} else {
			fam = QualityFamilyIPv6
		}
	}

	checkedAtStr := FormatQualityCheckTime(time.Now())
	if parsedTime, ok := parseQualityTimestampString(report.CheckedAt); ok {
		checkedAtStr = FormatQualityCheckTime(parsedTime)
	}

	fraudVal := report.Score
	if report.IPPure != nil {
		fraudVal = report.IPPure.FraudScore
	}

	matchedIDs := make([]int, 0, len(matchedNodes))
	for _, n := range matchedNodes {
		matchedIDs = append(matchedIDs, n.ID)
	}

	updates := map[string]any{
		"purity_score":     report.Score,
		"purity_tier":      normTier,
		"purity_detail":    detailJSON,
		"quality_status":   QualityStatusSuccess,
		"quality_check_at": checkedAtStr,
		"is_residential":   report.IsResidential,
		"is_broadcast":     report.IsBroadcast,
		"fraud_score":      fraudVal,
	}
	if fam != "" {
		updates["quality_family"] = fam
	}
	if err := database.DB.Model(&Node{}).Where("id IN ?", matchedIDs).Updates(updates).Error; err != nil {
		return 0, err
	}

	for _, id := range matchedIDs {
		if cachedNode, ok := nodeCache.Get(id); ok {
			cachedNode.PurityScore = report.Score
			cachedNode.PurityTier = normTier
			cachedNode.PurityDetail = detailJSON
			cachedNode.QualityStatus = QualityStatusSuccess
			cachedNode.QualityCheckAt = checkedAtStr
			cachedNode.IsResidential = report.IsResidential
			cachedNode.IsBroadcast = report.IsBroadcast
			cachedNode.FraudScore = fraudVal
			if fam != "" {
				cachedNode.QualityFamily = fam
			}
			nodeCache.Set(id, cachedNode)
		}
	}
	cache.BumpSubscriptionRenderVersion()
	return len(matchedIDs), nil
}

// ListLandingIPsNeedingV2Recheck 返回所有拥有非空公网 landing_ip 但尚未生成 v2 报告或 quality_check_at 为空的去重落地 IP 列表。
// 优先级：quality_check_at 为空（即刚被 0049 清洗的假 A·15 脏 IP）排在最前，再排其余旧版非 v2 IP。
func ListLandingIPsNeedingV2Recheck() ([]string, error) {
	if database.DB == nil {
		return nil, nil
	}
	type row struct {
		LandingIP      string
		QualityCheckAt string
	}
	var rows []row
	err := database.DB.Model(&Node{}).
		Select("landing_ip, quality_check_at").
		Where(`COALESCE(landing_ip, '') != '' AND (COALESCE(quality_check_at, '') = '' OR COALESCE(purity_detail, '') NOT LIKE '%"version":2%')`).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	prioritySet := make(map[string]bool)
	restSet := make(map[string]bool)
	for _, r := range rows {
		ip := strings.TrimSpace(r.LandingIP)
		if ip == "" {
			continue
		}
		parsed := net.ParseIP(ip)
		if parsed == nil || !IsPublicUnicastIP(parsed) {
			continue
		}
		canon := parsed.String()
		if strings.TrimSpace(r.QualityCheckAt) == "" {
			prioritySet[canon] = true
			delete(restSet, canon)
		} else if !prioritySet[canon] {
			restSet[canon] = true
		}
	}
	priority := make([]string, 0, len(prioritySet))
	for ip := range prioritySet {
		priority = append(priority, ip)
	}
	sort.Strings(priority)
	rest := make([]string, 0, len(restSet))
	for ip := range restSet {
		rest = append(rest, ip)
	}
	sort.Strings(rest)
	return append(priority, rest...), nil
}

// IsPublicUnicastIP 判断 IP 是否为合法公网单播地址（严格拦截回环/私网/链路本地/CGNAT/保留地址，防 SSRF）。
func IsPublicUnicastIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		a, b, c := ip4[0], ip4[1], ip4[2]
		if a == 0 || a == 10 || a == 127 || a >= 224 {
			return false
		}
		// 100.64.0.0/10 CGNAT, 169.254.0.0/16 Link-Local, 172.16.0.0/12, 192.168.0.0/16
		if (a == 100 && b >= 64 && b <= 127) ||
			(a == 169 && b == 254) ||
			(a == 172 && b >= 16 && b <= 31) ||
			(a == 192 && b == 168) {
			return false
		}
		// 192.0.0.0/24, 198.18.0.0/15 benchmark
		if (a == 192 && b == 0 && c == 0) || (a == 198 && (b == 18 || b == 19)) {
			return false
		}
		return true
	}
	// IPv6: 仅允许全球单播 2000::/3，排除 2001:db8::/32 文档与 2002::/16 6to4
	if (ip[0] & 0xe0) != 0x20 {
		return false
	}
	if ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	if ip[0] == 0x20 && ip[1] == 0x02 {
		return false
	}
	return true
}

func matchNodeResidentialType(n Node, residentialType string) bool {
	switch residentialType {
	case "", "all":
		return true
	case "residential":
		return getNodeResidentialTypeValue(n) == "residential"
	case "datacenter":
		return getNodeResidentialTypeValue(n) == "datacenter"
	case "untested":
		return getNodeResidentialTypeValue(n) == "untested"
	default:
		return true
	}
}

func matchNodeIPType(n Node, ipType string) bool {
	switch ipType {
	case "", "all":
		return true
	case "native":
		return getNodeIPTypeValue(n) == "native"
	case "broadcast":
		return getNodeIPTypeValue(n) == "broadcast"
	case "untested":
		return getNodeIPTypeValue(n) == "untested"
	default:
		return true
	}
}

func matchNodeQualityStatus(n Node, qualityStatus string) bool {
	switch qualityStatus {
	case "", "all":
		return true
	case QualityStatusUntested, QualityStatusSuccess, QualityStatusPartial, QualityStatusFailed, QualityStatusDisabled:
		return getNodeQualityStatusValue(n) == qualityStatus
	default:
		return true
	}
}

func parseNodeTagSet(raw string) map[string]bool {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	tagSet := make(map[string]bool, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			tagSet[trimmed] = true
		}
	}
	if len(tagSet) == 0 {
		return nil
	}
	return tagSet
}

func getNodeDelayStatusValue(n Node) string {
	if status := strings.TrimSpace(n.DelayStatus); status != "" {
		return status
	}
	if n.DelayTime == -1 {
		return "timeout"
	}
	if n.DelayTime > 0 {
		return "success"
	}
	return "untested"
}

func getNodeSpeedStatusValue(n Node) string {
	if status := strings.TrimSpace(n.SpeedStatus); status != "" {
		return status
	}
	if n.Speed == -1 {
		return "error"
	}
	if n.Speed > 0 {
		return "success"
	}
	return "untested"
}

func matchNodeDelayStatus(n Node, delayStatus string) bool {
	filterStatus := strings.TrimSpace(delayStatus)
	if filterStatus == "" || filterStatus == "all" {
		return true
	}
	status := getNodeDelayStatusValue(n)
	switch filterStatus {
	case "success":
		return status == "success" && n.DelayTime > 0
	case "not_failed":
		return status != "timeout" && status != "error"
	case "failed_or_timeout":
		return status == "timeout" || status == "error"
	default:
		return status == filterStatus
	}
}

func matchNodeSpeedStatus(n Node, speedStatus string) bool {
	filterStatus := strings.TrimSpace(speedStatus)
	if filterStatus == "" || filterStatus == "all" {
		return true
	}
	status := getNodeSpeedStatusValue(n)
	switch filterStatus {
	case "success":
		return status == "success"
	case "not_failed":
		return status != "timeout" && status != "error"
	case "failed_or_timeout":
		return status == "timeout" || status == "error"
	default:
		return status == filterStatus
	}
}

func collectByIndexFold(field, target string) []Node {
	if !nodeCache.HasIndex(field) {
		return nil
	}
	values := nodeCache.GetDistinctIndexValues(field)
	var out []Node
	for _, val := range values {
		if strings.EqualFold(val, target) {
			out = append(out, nodeCache.GetByIndex(field, val)...)
		}
	}
	return out
}

// collectIndexedNodeCandidates 在存在可索引条件（source / group / country / protocol）时，
// 优先利用 nodeCache 已注册的二级索引缩小候选节点集，避免全量扫描所有节点。
func collectIndexedNodeCandidates(filter NodeFilter, countryMap map[string]bool) ([]Node, bool) {
	if filter.Source != "" && nodeCache.HasIndex("source") {
		if filter.Source == "手动添加" {
			emptyNodes := nodeCache.GetByIndex("source", "")
			manualNodes := nodeCache.GetByIndex("source", "manual")
			candidates := make([]Node, 0, len(emptyNodes)+len(manualNodes))
			candidates = append(candidates, emptyNodes...)
			candidates = append(candidates, manualNodes...)
			return candidates, true
		}
		return collectByIndexFold("source", filter.Source), true
	}

	if filter.Group != "" && nodeCache.HasIndex("group") {
		if filter.Group == "未分组" {
			return nodeCache.GetByIndex("group", ""), true
		}
		return collectByIndexFold("group", filter.Group), true
	}

	if len(countryMap) > 0 && len(countryMap) <= 5 && nodeCache.HasIndex("country") {
		var candidates []Node
		for c := range countryMap {
			if c == "" {
				continue
			}
			candidates = append(candidates, nodeCache.GetByIndex("country", c)...)
		}
		return candidates, true
	}

	if filter.Protocol != "" && nodeCache.HasIndex("protocol") {
		return collectByIndexFold("protocol", filter.Protocol), true
	}

	if len(countryMap) > 5 && nodeCache.HasIndex("country") {
		var candidates []Node
		for c := range countryMap {
			if c == "" {
				continue
			}
			candidates = append(candidates, nodeCache.GetByIndex("country", c)...)
		}
		return candidates, true
	}

	return nil, false
}

// ListWithFilters 根据过滤条件获取节点列表
func (node *Node) ListWithFilters(filter NodeFilter) ([]Node, error) {
	// 预处理搜索关键词
	searchLower := strings.ToLower(filter.Search)

	// 创建国家代码映射，加速查找
	countryMap := make(map[string]bool)
	for _, c := range filter.Countries {
		countryMap[c] = true
	}

	// 创建包含/排除标签映射，加速查找
	tagMap := make(map[string]bool, len(filter.Tags))
	for _, t := range filter.Tags {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			tagMap[trimmed] = true
		}
	}
	excludeTagMap := make(map[string]bool, len(filter.ExcludeTags))
	for _, t := range filter.ExcludeTags {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			excludeTagMap[trimmed] = true
		}
	}
	excludeMap := make(map[int]bool)
	for _, id := range filter.ExcludeIDs {
		if id > 0 {
			excludeMap[id] = true
		}
	}

	unlockRules := filter.UnlockRules
	if len(unlockRules) == 0 && (filter.UnlockProvider != "" || filter.UnlockStatus != "" || filter.UnlockKeyword != "") {
		unlockRules = []UnlockFilterRule{{Provider: filter.UnlockProvider, Status: filter.UnlockStatus, Keyword: filter.UnlockKeyword}}
	}
	unlockRuleMode := NormalizeUnlockRuleMode(filter.UnlockRuleMode)
	needsUnlockSummary := searchLower != "" || len(unlockRules) > 0

	purityFilterItems := make([]string, 0, len(filter.PurityTiers)+1)
	if strings.TrimSpace(filter.PurityTier) != "" {
		purityFilterItems = append(purityFilterItems, filter.PurityTier)
	}
	purityFilterItems = append(purityFilterItems, filter.PurityTiers...)
	purityTierSet := BuildPurityTierSet(purityFilterItems)

	matchNode := func(n Node) bool {
		if excludeMap[n.ID] {
			return false
		}
		var unlockSummary UnlockSummary
		if needsUnlockSummary {
			unlockSummary = ParseUnlockSummary(n.UnlockSummary)
		}

		// 搜索过滤
		if searchLower != "" {
			nameLower := strings.ToLower(n.EffectiveName())
			remarkLower := strings.ToLower(n.Name)
			linkNameLower := strings.ToLower(n.LinkName)
			linkLower := strings.ToLower(n.Link)
			landingIPLower := strings.ToLower(n.LandingIP)
			if !strings.Contains(nameLower, searchLower) &&
				!strings.Contains(remarkLower, searchLower) &&
				!strings.Contains(linkNameLower, searchLower) &&
				!strings.Contains(linkLower, searchLower) &&
				!strings.Contains(landingIPLower, searchLower) &&
				!MatchUnlockSummary(unlockSummary, "", "", searchLower) {
				return false
			}
		}

		// 分组过滤
		if filter.Group != "" {
			if filter.Group == "未分组" {
				if n.Group != "" {
					return false
				}
			} else {
				// 精确匹配分组（不区分大小写）
				if !strings.EqualFold(n.Group, filter.Group) {
					return false
				}
			}
		}

		// 来源过滤
		if filter.Source != "" {
			if filter.Source == "手动添加" {
				if n.Source != "" && n.Source != "manual" {
					return false
				}
			} else {
				// 精确匹配来源（不区分大小写）
				if !strings.EqualFold(n.Source, filter.Source) {
					return false
				}
			}
		}

		// 最大延迟过滤
		if filter.MaxDelay > 0 {
			if n.DelayTime <= 0 || n.DelayTime > filter.MaxDelay {
				return false
			}
		}

		// 最低速度过滤
		if filter.MinSpeed > 0 {
			if n.Speed <= filter.MinSpeed {
				return false
			}
		}

		// 国家代码过滤
		if len(countryMap) > 0 {
			if n.LinkCountry == "" || !countryMap[n.LinkCountry] {
				return false
			}
		}

		// 标签过滤：包含标签（OR，支持 __untagged__）与排除标签（NOR，支持 __untagged__）
		if len(tagMap) > 0 || len(excludeTagMap) > 0 {
			nodeTagSet := parseNodeTagSet(n.Tags)
			hasAnyTag := len(nodeTagSet) > 0

			if len(tagMap) > 0 {
				hasMatchingTag := tagMap[UntaggedNodeFilterValue] && !hasAnyTag
				if !hasMatchingTag {
					for tag := range nodeTagSet {
						if tagMap[tag] {
							hasMatchingTag = true
							break
						}
					}
				}
				if !hasMatchingTag {
					return false
				}
			}

			if len(excludeTagMap) > 0 {
				if excludeTagMap[UntaggedNodeFilterValue] && !hasAnyTag {
					return false
				}
				for tag := range nodeTagSet {
					if excludeTagMap[tag] {
						return false
					}
				}
			}
		}

		// 速度状态过滤（支持基础状态与 not_failed / failed_or_timeout 复合状态）
		if !matchNodeSpeedStatus(n, filter.SpeedStatus) {
			return false
		}

		// 延迟状态过滤（支持基础状态与 not_failed / failed_or_timeout 复合状态）
		if !matchNodeDelayStatus(n, filter.DelayStatus) {
			return false
		}

		// 协议类型过滤
		if filter.Protocol != "" {
			if !strings.EqualFold(n.Protocol, filter.Protocol) {
				return false
			}
		}

		// 最大欺诈评分过滤
		if filter.MaxFraudScore > 0 {
			if getNodeQualityStatusValue(n) != QualityStatusSuccess || n.FraudScore < 0 || n.FraudScore > filter.MaxFraudScore {
				return false
			}
		}

		if !matchNodeQualityStatus(n, filter.QualityStatus) {
			return false
		}

		if len(unlockRules) > 0 {
			if !MatchUnlockSummaryRulesWithMode(unlockSummary, unlockRules, unlockRuleMode) {
				return false
			}
		}

		// 住宅属性过滤
		if !matchNodeResidentialType(n, filter.ResidentialType) {
			return false
		}

		// IP类型过滤
		if !matchNodeIPType(n, filter.IPType) {
			return false
		}

		// 纯净度档位过滤
		if !matchNodePurityTiers(n, purityTierSet) {
			return false
		}

		return true
	}

	// 优先利用已注册的二级索引（source / group / country / protocol）缩小候选集，避免全量扫描所有节点
	var nodes []Node
	if candidates, indexed := collectIndexedNodeCandidates(filter, countryMap); indexed {
		nodes = make([]Node, 0, len(candidates))
		for _, n := range candidates {
			if matchNode(n) {
				nodes = append(nodes, n)
			}
		}
	} else {
		nodes = nodeCache.Filter(matchNode)
	}

	// 排序
	if filter.SortBy != "" {
		sort.Slice(nodes, func(i, j int) bool {
			switch filter.SortBy {
			case "delay":
				aValid := nodes[i].DelayTime > 0
				bValid := nodes[j].DelayTime > 0
				if !aValid && !bValid {
					return nodes[i].ID < nodes[j].ID
				}
				if !aValid {
					return false
				}
				if !bValid {
					return true
				}
				if filter.SortOrder == "desc" {
					return nodes[i].DelayTime > nodes[j].DelayTime
				}
				return nodes[i].DelayTime < nodes[j].DelayTime
			case "speed":
				aValid := nodes[i].Speed > 0
				bValid := nodes[j].Speed > 0
				if !aValid && !bValid {
					return nodes[i].ID < nodes[j].ID
				}
				if !aValid {
					return false
				}
				if !bValid {
					return true
				}
				if filter.SortOrder == "desc" {
					return nodes[i].Speed > nodes[j].Speed
				}
				return nodes[i].Speed < nodes[j].Speed
			case "purity":
				aScore := getNodePurityScoreValue(nodes[i])
				bScore := getNodePurityScoreValue(nodes[j])
				aValid := aScore >= 0
				bValid := bScore >= 0
				if !aValid && !bValid {
					return nodes[i].ID < nodes[j].ID
				}
				if !aValid {
					return false
				}
				if !bValid {
					return true
				}
				if aScore == bScore {
					return nodes[i].ID < nodes[j].ID
				}
				if filter.SortOrder == "desc" {
					return aScore > bScore
				}
				return aScore < bScore
			case "name":
				aName := nodes[i].EffectiveName()
				bName := nodes[j].EffectiveName()
				if filter.SortOrder == "desc" {
					return aName > bName
				}
				return aName < bName
			case "protocol":
				aProtocol := nodes[i].Protocol
				bProtocol := nodes[j].Protocol
				if aProtocol == bProtocol {
					return nodes[i].ID < nodes[j].ID
				}
				if filter.SortOrder == "desc" {
					return aProtocol > bProtocol
				}
				return aProtocol < bProtocol
			case "group":
				aEmpty := nodes[i].Group == ""
				bEmpty := nodes[j].Group == ""
				if aEmpty && bEmpty {
					return nodes[i].ID < nodes[j].ID
				}
				// 空值根据排序方向决定位置
				if aEmpty {
					return filter.SortOrder != "desc"
				}
				if bEmpty {
					return filter.SortOrder == "desc"
				}
				if filter.SortOrder == "desc" {
					return nodes[i].Group > nodes[j].Group
				}
				return nodes[i].Group < nodes[j].Group
			case "source":
				aSource := nodes[i].Source
				bSource := nodes[j].Source
				if aSource == "" {
					aSource = "manual"
				}
				if bSource == "" {
					bSource = "manual"
				}
				if aSource == bSource {
					return nodes[i].ID < nodes[j].ID
				}
				if filter.SortOrder == "desc" {
					return aSource > bSource
				}
				return aSource < bSource
			case "country":
				aCountry := nodes[i].LinkCountry
				bCountry := nodes[j].LinkCountry
				if aCountry == bCountry {
					return nodes[i].ID < nodes[j].ID
				}
				if filter.SortOrder == "desc" {
					return aCountry > bCountry
				}
				return aCountry < bCountry
			default:
				return nodes[i].ID < nodes[j].ID
			}
		})
	} else {
		sort.Slice(nodes, func(i, j int) bool {
			return nodes[i].ID < nodes[j].ID
		})
	}

	return nodes, nil
}

// ListWithFiltersPaginated 根据过滤条件获取分页节点列表
func (node *Node) ListWithFiltersPaginated(filter NodeFilter, page, pageSize int) ([]Node, int64, error) {
	// 先获取全部过滤结果
	allNodes, err := node.ListWithFilters(filter)
	if err != nil {
		return nil, 0, err
	}

	total := int64(len(allNodes))

	// 如果不需要分页，返回全部
	if page <= 0 || pageSize <= 0 {
		return allNodes, total, nil
	}

	// 计算分页
	offset := (page - 1) * pageSize
	if offset >= len(allNodes) {
		return []Node{}, total, nil
	}

	end := offset + pageSize
	if end > len(allNodes) {
		end = len(allNodes)
	}

	return allNodes[offset:end], total, nil
}

// GetFilteredNodeIDs 获取符合过滤条件的所有节点ID（用于全选操作）
func (node *Node) GetFilteredNodeIDs(filter NodeFilter) ([]int, error) {
	allNodes, err := node.ListWithFilters(filter)
	if err != nil {
		return nil, err
	}

	ids := make([]int, len(allNodes))
	for i, n := range allNodes {
		ids[i] = n.ID
	}
	return ids, nil
}

// ListByGroups 根据分组获取节点列表
// 返回按节点 ID 排序的结果，确保顺序稳定（用于去重等顺序敏感操作）
func (node *Node) ListByGroups(groups []string) ([]Node, error) {
	groupMap := make(map[string]bool)
	for _, g := range groups {
		groupMap[g] = true
	}

	// 使用 FilterSorted 确保返回顺序稳定
	nodes := nodeCache.FilterSorted(
		func(n Node) bool {
			return groupMap[n.Group]
		},
		func(a, b Node) bool {
			return a.ID < b.ID
		},
	)
	return nodes, nil
}

// ListByTags 根据标签获取节点列表（匹配任意标签）
// 返回按节点 ID 排序的结果，确保顺序稳定
func (node *Node) ListByTags(tags []string) ([]Node, error) {
	tagMap := make(map[string]bool)
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t != "" {
			tagMap[t] = true
		}
	}

	if len(tagMap) == 0 {
		return []Node{}, nil
	}

	// 使用 FilterSorted 确保返回顺序稳定
	nodes := nodeCache.FilterSorted(
		func(n Node) bool {
			nodeTags := n.GetTagNames()
			for _, nt := range nodeTags {
				if tagMap[nt] {
					return true
				}
			}
			return false
		},
		func(a, b Node) bool {
			return a.ID < b.ID
		},
	)
	return nodes, nil
}

// FilterNodesByTags 从已有节点列表中按标签过滤（用于分组+标签组合过滤）
func FilterNodesByTags(nodes []Node, tags []string) []Node {
	tagMap := make(map[string]bool)
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t != "" {
			tagMap[t] = true
		}
	}

	if len(tagMap) == 0 {
		return nodes
	}

	var filtered []Node
	for _, n := range nodes {
		nodeTags := n.GetTagNames()
		for _, nt := range nodeTags {
			if tagMap[nt] {
				filtered = append(filtered, n)
				break
			}
		}
	}
	return filtered
}

// Del 删除节点
func (node *Node) Del() error {
	sourceID := node.SourceID
	if sourceID <= 0 {
		if cached, ok := nodeCache.Get(node.ID); ok {
			sourceID = cached.SourceID
		} else if database.DB != nil {
			var existing Node
			if err := database.DB.Select("source_id").Where("id = ?", node.ID).First(&existing).Error; err == nil {
				sourceID = existing.SourceID
			}
		}
	}
	// 先清除节点与订阅的关联关系
	if err := database.DB.Exec("DELETE FROM subcription_nodes WHERE node_id = ?", node.ID).Error; err != nil {
		return err
	}
	// Write-Through: 先删除数据库
	err := database.DB.Delete(node).Error
	if err != nil {
		return err
	}
	// 再更新缓存
	nodeCache.Delete(node.ID)
	cache.BumpSubscriptionRenderVersion()
	if sourceID > 0 {
		_ = EvaluateAirportsCircuitHealth([]int{sourceID})
	}
	return nil
}

// UpsertNode 插入或更新节点
func (node *Node) UpsertNode() error {
	node.NormalizeNameModeDefaults()
	if err := EnsureNodeNameAvailable(node.Name, node.ID); err != nil {
		return err
	}
	node.syncLinkHash()
	// Write-Through: 先写数据库
	err := database.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "link_hash"}},
		DoUpdates: clause.AssignmentColumns([]string{"link", "link_hash", "name", "name_mode", "link_name", "link_address", "link_host", "link_port", "link_country", "source", "source_id", "group"}),
	}).Create(node).Error
	if err != nil {
		return err
	}

	// 查询更新后的节点并更新缓存
	var updatedNode Node
	if err := database.DB.Where("link_hash = ?", node.LinkHash).First(&updatedNode).Error; err == nil {
		nodeCache.Set(updatedNode.ID, updatedNode)
		*node = updatedNode
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// DeleteAutoSubscriptionNodes 删除订阅节点
func DeleteAutoSubscriptionNodes(sourceId int) error {
	// 使用二级索引获取要删除的节点
	nodesToDelete := nodeCache.GetByIndex("sourceID", strconv.Itoa(sourceId))
	nodeIDs := make([]int, 0, len(nodesToDelete))
	for _, n := range nodesToDelete {
		nodeIDs = append(nodeIDs, n.ID)
	}

	// 清除节点与订阅的关联关系
	if len(nodeIDs) > 0 {
		if err := database.DB.Exec("DELETE FROM subcription_nodes WHERE node_id IN ?", nodeIDs).Error; err != nil {
			return err
		}
	}

	// Write-Through: 先删除数据库
	err := database.DB.Where("source_id = ?", sourceId).Delete(&Node{}).Error
	if err != nil {
		return err
	}

	// 再更新缓存
	for _, n := range nodesToDelete {
		nodeCache.Delete(n.ID)
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// BatchDel 批量删除节点 - 使用事务保证原子性
func BatchDel(ids []int) error {
	if len(ids) == 0 {
		return nil
	}

	sourceIDSet := make(map[int]struct{})
	missingIDs := make([]int, 0)
	for _, id := range ids {
		if cached, ok := nodeCache.Get(id); ok {
			if cached.SourceID > 0 {
				sourceIDSet[cached.SourceID] = struct{}{}
			}
		} else {
			missingIDs = append(missingIDs, id)
		}
	}
	if len(missingIDs) > 0 && database.DB != nil {
		var rows []struct {
			SourceID int
		}
		if err := database.DB.Model(&Node{}).Select("source_id").Where("id IN ? AND source_id > 0", missingIDs).Find(&rows).Error; err == nil {
			for _, r := range rows {
				if r.SourceID > 0 {
					sourceIDSet[r.SourceID] = struct{}{}
				}
			}
		}
	}

	// 使用事务原子删除
	err := database.WithTransaction(func(tx *gorm.DB) error {
		_, err := deleteNodeRows(tx, ids)
		return err
	})

	if err != nil {
		return err
	}

	// 事务成功后更新缓存
	for _, id := range ids {
		nodeCache.Delete(id)
	}
	cache.BumpSubscriptionRenderVersion()
	if len(sourceIDSet) > 0 {
		airportIDs := make([]int, 0, len(sourceIDSet))
		for sid := range sourceIDSet {
			airportIDs = append(airportIDs, sid)
		}
		_ = EvaluateAirportsCircuitHealth(airportIDs)
	}
	return nil
}

func deleteNodeRows(tx *gorm.DB, ids []int) (int64, error) {
	if err := tx.Where("node_id IN ?", ids).Delete(&SubcriptionNode{}).Error; err != nil {
		return 0, err
	}
	result := tx.Where("id IN ?", ids).Delete(&Node{})
	return result.RowsAffected, result.Error
}

// BatchUpdateGroup 批量更新节点分组 - 使用事务保证原子性
func BatchUpdateGroup(ids []int, group string) error {
	if len(ids) == 0 {
		return nil
	}

	// 使用事务更新
	err := database.WithTransaction(func(tx *gorm.DB) error {
		return tx.Model(&Node{}).Where("id IN ?", ids).Update("group", group).Error
	})

	if err != nil {
		return err
	}

	// 事务成功后更新缓存
	for _, id := range ids {
		if n, ok := nodeCache.Get(id); ok {
			n.Group = group
			nodeCache.Set(id, n)
		}
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// BatchUpdateDialerProxy 批量更新节点前置代理 - 使用事务保证原子性
func BatchUpdateDialerProxy(ids []int, dialerProxyName string) error {
	if len(ids) == 0 {
		return nil
	}

	// 使用事务更新
	err := database.WithTransaction(func(tx *gorm.DB) error {
		return tx.Model(&Node{}).Where("id IN ?", ids).Update("dialer_proxy_name", dialerProxyName).Error
	})

	if err != nil {
		return err
	}

	// 事务成功后更新缓存
	for _, id := range ids {
		if n, ok := nodeCache.Get(id); ok {
			n.DialerProxyName = dialerProxyName
			nodeCache.Set(id, n)
		}
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// BatchUpdateSource 批量更新节点来源 - 使用事务保证原子性
func BatchUpdateSource(ids []int, source string) error {
	if len(ids) == 0 {
		return nil
	}

	// 使用事务更新
	err := database.WithTransaction(func(tx *gorm.DB) error {
		return tx.Model(&Node{}).Where("id IN ?", ids).Update("source", source).Error
	})

	if err != nil {
		return err
	}

	// 事务成功后更新缓存
	for _, id := range ids {
		if n, ok := nodeCache.Get(id); ok {
			n.Source = source
			nodeCache.Set(id, n)
		}
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// BatchUpdateCountry 批量更新节点国家代码 - 使用事务保证原子性
func BatchUpdateCountry(ids []int, country string) error {
	if len(ids) == 0 {
		return nil
	}

	// 使用事务更新
	err := database.WithTransaction(func(tx *gorm.DB) error {
		return tx.Model(&Node{}).Where("id IN ?", ids).Update("link_country", country).Error
	})

	if err != nil {
		return err
	}

	// 事务成功后更新缓存
	for _, id := range ids {
		if n, ok := nodeCache.Get(id); ok {
			n.LinkCountry = country
			nodeCache.Set(id, n)
		}
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// GetAllGroups 获取所有分组
func (node *Node) GetAllGroups() ([]string, error) {
	// 使用二级索引获取所有不同的分组值
	return nodeCache.GetDistinctIndexValues("group"), nil
}

// GetAllSources 获取所有来源
func (node *Node) GetAllSources() ([]string, error) {
	// 使用二级索引获取所有不同的来源值
	return nodeCache.GetDistinctIndexValues("source"), nil
}

// GetBestProxyNode 获取最佳代理节点（延迟最低且速度大于0）
func GetBestProxyNode() (*Node, error) {
	// 使用缓存的 Filter 方法
	nodes := nodeCache.Filter(func(n Node) bool {
		return n.DelayTime > 0 && n.Speed > 0
	})

	var bestNode *Node
	for _, n := range nodes {
		if bestNode == nil || n.DelayTime < bestNode.DelayTime {
			bestNode = new(n)
		}
	}

	if bestNode != nil {
		return bestNode, nil
	}

	// 缓存中没有符合条件的节点，从数据库查询
	var dbNodes []Node
	if err := database.DB.Where("delay_time > 0 AND speed > 0").Order("delay_time ASC").Limit(1).Find(&dbNodes).Error; err != nil {
		return nil, err
	}

	if len(dbNodes) == 0 {
		return nil, nil
	}

	return &dbNodes[0], nil
}

// ListBySourceID 根据订阅ID查询节点列表
func ListBySourceID(sourceID int) ([]Node, error) {
	currentCache := nodeCache
	// 使用二级索引查询
	nodes := currentCache.GetByIndex("sourceID", strconv.Itoa(sourceID))

	// 如果缓存中有数据，直接返回
	if len(nodes) > 0 {
		return nodes, nil
	}

	// 缓存已基于当前 DB 全量初始化时，0 节点机场直接返回空列表，避免穿透回退 SQLite 全表扫描
	if isNodeCacheInitialized(currentCache) {
		return []Node{}, nil
	}

	// 缓存未初始化时，回退从数据库查询
	if database.DB == nil {
		return []Node{}, nil
	}
	if err := database.DB.Where("source_id = ?", sourceID).Find(&nodes).Error; err != nil {
		return nil, err
	}
	return nodes, nil
}

// UpdateNodesBySourceID 根据订阅ID批量更新节点的来源名称和分组
func UpdateNodesBySourceID(sourceID int, sourceName string, group string) error {
	// Write-Through: 先更新数据库
	updateFields := map[string]any{
		"source": sourceName,
		"group":  group,
	}
	if err := database.DB.Model(&Node{}).Where("source_id = ?", sourceID).Updates(updateFields).Error; err != nil {
		return err
	}

	// 再更新缓存
	nodesToUpdate := nodeCache.GetByIndex("sourceID", strconv.Itoa(sourceID))
	for _, n := range nodesToUpdate {
		n.Source = sourceName
		n.Group = group
		nodeCache.Set(n.ID, n)
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// NodeInfoUpdate 节点信息更新项（用于订阅拉取时批量更新原始名称/链接）。
type NodeInfoUpdate struct {
	ID              int
	Name            string
	LinkName        string
	Link            string
	ClashExtra      string
	ContentHash     string
	BackfillCountry string
	PreserveName    bool
	SourceSort      int
	Source          string
	CurrentName     string
	CurrentLinkName string
	NameMode        string
}

// BuildNodeInfoUpdate 根据现有节点生成订阅刷新更新项，保留名称同步所需上下文。
func BuildNodeInfoUpdate(existing Node, linkName string, link string, sourceSort int) NodeInfoUpdate {
	return NodeInfoUpdate{
		ID:              existing.ID,
		Name:            linkName,
		LinkName:        linkName,
		Link:            link,
		ContentHash:     existing.ContentHash,
		SourceSort:      sourceSort,
		Source:          existing.Source,
		CurrentName:     existing.Name,
		CurrentLinkName: existing.LinkName,
		NameMode:        NormalizeNodeNameMode(existing.NameMode),
	}
}

// BatchUpdateNodeInfo 批量更新节点的原始名称和链接信息。
// 用于订阅拉取时，节点配置未变但原始名称/链接发生变化的场景；用户备注仅在 link 模式或历史等值同步状态下随原始名称刷新。
func BatchUpdateNodeInfo(updates []NodeInfoUpdate) (int, error) {
	if len(updates) == 0 {
		return 0, nil
	}

	successCount := 0
	chunks := chunkNodeInfoUpdates(updates, database.BatchSize)
	for chunkIdx, chunk := range chunks {
		plans := prepareNodeInfoUpdatePlans(chunk)
		batchSuccess, batchErr := tryBatchUpdateNodeInfoWithCaseWhen(database.DB, plans)
		if batchErr == nil {
			successCount += batchSuccess
			batchUpdateNodeInfoCache(plans)
			continue
		}

		utils.Warn("分块 %d 节点信息批量更新失败，降级到逐条更新: %v", chunkIdx, batchErr)
		successCount += fallbackToIndividualNodeInfoUpdate(chunk)
	}

	if successCount > 0 {
		cache.BumpSubscriptionRenderVersion()
	}
	return successCount, nil
}

type nodeInfoUpdatePlan struct {
	ID              int
	Name            string
	SyncName        bool
	LinkName        string
	Link            string
	ClashExtra      string
	ContentHash     string
	BackfillCountry string
	LinkHash        string
	SourceSort      int
	UpdatedAt       time.Time
}

type nodeInfoNameState struct {
	namesByID  map[int]string
	nameCounts map[string]int
	reserved   map[string]bool
}

func newNodeInfoNameState() *nodeInfoNameState {
	state := &nodeInfoNameState{
		namesByID:  make(map[int]string),
		nameCounts: make(map[string]int),
		reserved:   make(map[string]bool),
	}
	for _, node := range nodeCache.GetAll() {
		state.setNodeName(node.ID, node.Name)
	}
	return state
}

func (state *nodeInfoNameState) nameReserved(name string, excludeID int) bool {
	trimmedName := normalizeNodeRemarkName(name)
	if trimmedName == "" {
		return false
	}
	if state.reserved[trimmedName] {
		return true
	}
	count := state.nameCounts[trimmedName]
	if state.namesByID[excludeID] == trimmedName {
		count--
	}
	return count > 0
}

func (state *nodeInfoNameState) reserveNodeName(id int, name string) string {
	if id != 0 {
		state.setNodeName(id, name)
	}
	state.reserved[name] = true
	return name
}

func (state *nodeInfoNameState) uniqueNodeNameWithBase(baseName string, excludeID int) string {
	baseName = normalizeNodeRemarkName(baseName)
	if baseName == "" {
		baseName = "未命名节点"
	}
	if !state.nameReserved(baseName, excludeID) {
		return state.reserveNodeName(excludeID, baseName)
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", baseName, suffix)
		if !state.nameReserved(candidate, excludeID) {
			return state.reserveNodeName(excludeID, candidate)
		}
	}
}

func (state *nodeInfoNameState) uniqueNodeNameWithSource(baseName string, sourceName string, excludeID int) string {
	baseName = normalizeNodeRemarkName(baseName)
	if baseName == "" {
		baseName = "未命名节点"
	}
	if !state.nameReserved(baseName, excludeID) {
		return state.reserveNodeName(excludeID, baseName)
	}
	sourceName = normalizeNodeRemarkName(sourceName)
	if sourceName != "" && sourceName != "manual" {
		return state.uniqueNodeNameWithBase(baseName+"@"+sourceName, excludeID)
	}
	return state.uniqueNodeNameWithBase(baseName, excludeID)
}

func (state *nodeInfoNameState) setNodeName(id int, name string) {
	if previous, ok := state.namesByID[id]; ok {
		state.nameCounts[previous]--
	}
	trimmedName := normalizeNodeRemarkName(name)
	state.namesByID[id] = trimmedName
	state.nameCounts[trimmedName]++
}

func prepareNodeInfoUpdatePlans(updates []NodeInfoUpdate) []nodeInfoUpdatePlan {
	updatedAt := currentDBTime()
	nameState := newNodeInfoNameState()
	plans := make([]nodeInfoUpdatePlan, 0, len(updates))
	for _, update := range updates {
		plans = append(plans, prepareNodeInfoUpdatePlan(update, nameState, updatedAt))
	}
	return plans
}

func prepareNodeInfoUpdatePlan(update NodeInfoUpdate, nameState *nodeInfoNameState, updatedAt time.Time) nodeInfoUpdatePlan {
	existing := Node{Name: update.CurrentName, LinkName: update.CurrentLinkName, NameMode: update.NameMode}
	if cachedNode, ok := nodeCache.Get(update.ID); ok {
		if existing.Name == "" {
			existing.Name = cachedNode.Name
		}
		if existing.LinkName == "" {
			existing.LinkName = cachedNode.LinkName
		}
		if existing.NameMode == "" {
			existing.NameMode = cachedNode.NameMode
		}
	}

	syncName := existing.ShouldSyncNameFromLink() && !update.PreserveName
	newName := existing.NameAfterLinkNameUpdate(update.LinkName)
	if syncName {
		if nameState != nil {
			newName = nameState.uniqueNodeNameWithSource(newName, update.Source, update.ID)
		} else {
			newName = GenerateUniqueNodeNameWithSource(newName, update.Source, update.ID, nil)
		}
	} else if nameState != nil {
		nameState.setNodeName(update.ID, existing.Name)
	}

	return nodeInfoUpdatePlan{
		ID:              update.ID,
		Name:            newName,
		SyncName:        syncName,
		LinkName:        update.LinkName,
		Link:            update.Link,
		ClashExtra:      update.ClashExtra,
		ContentHash:     update.ContentHash,
		BackfillCountry: update.BackfillCountry,
		LinkHash:        hashNodeLink(update.Link),
		SourceSort:      update.SourceSort,
		UpdatedAt:       updatedAt,
	}
}

func currentDBTime() time.Time {
	if database.DB != nil && database.DB.NowFunc != nil {
		return database.DB.NowFunc()
	}
	return time.Now()
}

func tryBatchUpdateNodeInfoWithCaseWhen(db *gorm.DB, plans []nodeInfoUpdatePlan) (int, error) {
	if len(plans) == 0 {
		return 0, nil
	}
	if hasDuplicateNodeInfoUpdateID(plans) {
		return 0, errors.New("duplicate node IDs in node info update chunk")
	}

	var sb strings.Builder
	args := make([]any, 0, len(plans)*5+1)
	sb.WriteString("UPDATE nodes SET ")

	first := true
	appendCaseColumn := func(column string, value func(nodeInfoUpdatePlan) any) {
		if !first {
			sb.WriteString(", ")
		}
		first = false
		sb.WriteString(column)
		sb.WriteString(" = CASE id ")
		for _, plan := range plans {
			fmt.Fprintf(&sb, "WHEN %d THEN ? ", plan.ID)
			args = append(args, value(plan))
		}
		sb.WriteString("ELSE ")
		sb.WriteString(column)
		sb.WriteString(" END")
	}

	appendCaseColumn("link_name", func(plan nodeInfoUpdatePlan) any { return plan.LinkName })
	appendCaseColumn("link", func(plan nodeInfoUpdatePlan) any { return plan.Link })
	appendCaseColumn("clash_extra", func(plan nodeInfoUpdatePlan) any { return plan.ClashExtra })
	appendCaseColumn("content_hash", func(plan nodeInfoUpdatePlan) any { return plan.ContentHash })
	appendCaseColumn("link_country", func(plan nodeInfoUpdatePlan) any {
		if plan.BackfillCountry == "" {
			return gorm.Expr("link_country")
		}
		return gorm.Expr("COALESCE(NULLIF(link_country, ''), ?)", plan.BackfillCountry)
	})
	appendCaseColumn("link_hash", func(plan nodeInfoUpdatePlan) any { return plan.LinkHash })
	appendCaseColumn("source_sort", func(plan nodeInfoUpdatePlan) any { return plan.SourceSort })
	if hasSyncedNodeInfoName(plans) {
		if !first {
			sb.WriteString(", ")
		}
		first = false
		sb.WriteString("name = CASE id ")
		for _, plan := range plans {
			if !plan.SyncName {
				continue
			}
			fmt.Fprintf(&sb, "WHEN %d THEN ? ", plan.ID)
			args = append(args, plan.Name)
		}
		sb.WriteString("ELSE name END")
	}
	sb.WriteString(", updated_at = ?")
	args = append(args, plans[0].UpdatedAt)

	sb.WriteString(" WHERE id IN (")
	for i, plan := range plans {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, "%d", plan.ID)
	}
	sb.WriteString(")")

	result := db.Exec(sb.String(), args...)
	if result.Error != nil {
		return 0, result.Error
	}
	if int(result.RowsAffected) != len(plans) {
		return 0, fmt.Errorf("节点信息批量更新影响行数不匹配: got %d, want %d", result.RowsAffected, len(plans))
	}
	return int(result.RowsAffected), nil
}

func hasSyncedNodeInfoName(plans []nodeInfoUpdatePlan) bool {
	for _, plan := range plans {
		if plan.SyncName {
			return true
		}
	}
	return false
}

func hasDuplicateNodeInfoUpdateID(plans []nodeInfoUpdatePlan) bool {
	seen := make(map[int]bool, len(plans))
	for _, plan := range plans {
		if seen[plan.ID] {
			return true
		}
		seen[plan.ID] = true
	}
	return false
}

func batchUpdateNodeInfoCache(plans []nodeInfoUpdatePlan) {
	for _, plan := range plans {
		updateNodeInfoCache(plan)
	}
}

func updateNodeInfoCache(plan nodeInfoUpdatePlan) {
	if cachedNode, ok := nodeCache.Get(plan.ID); ok {
		if plan.SyncName {
			cachedNode.Name = plan.Name
		}
		cachedNode.LinkName = plan.LinkName
		cachedNode.Link = plan.Link
		cachedNode.ClashExtra = plan.ClashExtra
		cachedNode.ContentHash = plan.ContentHash
		if cachedNode.LinkCountry == "" {
			cachedNode.LinkCountry = plan.BackfillCountry
		}
		cachedNode.LinkHash = plan.LinkHash
		cachedNode.SourceSort = plan.SourceSort
		cachedNode.UpdatedAt = plan.UpdatedAt
		cachedNode.NameMode = NormalizeNodeNameMode(cachedNode.NameMode)
		cachedNode.EffectiveNameValue = cachedNode.EffectiveName()
		nodeCache.Set(plan.ID, cachedNode)
	}
}

func fallbackToIndividualNodeInfoUpdate(updates []NodeInfoUpdate) int {
	successCount := 0
	for _, update := range updates {
		plan := prepareNodeInfoUpdatePlan(update, nil, currentDBTime())
		fields := map[string]any{
			"link_name":    plan.LinkName,
			"link":         plan.Link,
			"clash_extra":  plan.ClashExtra,
			"content_hash": plan.ContentHash,
			"link_hash":    plan.LinkHash,
			"source_sort":  plan.SourceSort,
			"updated_at":   plan.UpdatedAt,
		}
		if plan.SyncName {
			fields["name"] = plan.Name
		}
		if plan.BackfillCountry != "" {
			fields["link_country"] = gorm.Expr("COALESCE(NULLIF(link_country, ''), ?)", plan.BackfillCountry)
		}

		result := database.DB.Model(&Node{}).Where("id = ?", plan.ID).Updates(fields)
		if result.Error != nil {
			utils.Warn("更新节点信息失败 ID=%d: %v", plan.ID, result.Error)
			continue
		}
		if result.RowsAffected == 0 {
			utils.Warn("更新节点信息失败 ID=%d: 未找到对应节点", plan.ID)
			continue
		}
		successCount++
		updateNodeInfoCache(plan)
	}
	return successCount
}

func chunkNodeInfoUpdates(updates []NodeInfoUpdate, chunkSize int) [][]NodeInfoUpdate {
	if chunkSize <= 0 {
		chunkSize = database.BatchSize
	}

	var chunks [][]NodeInfoUpdate
	for i := 0; i < len(updates); i += chunkSize {
		end := i + chunkSize
		if end > len(updates) {
			end = len(updates)
		}
		chunks = append(chunks, updates[i:end])
	}
	return chunks
}

// GetFastestSpeedNode 获取最快速度节点
func GetFastestSpeedNode() *Node {
	nodes := nodeCache.Filter(func(n Node) bool {
		return n.Speed > 0
	})

	var fastest *Node
	for _, n := range nodes {
		if fastest == nil || n.Speed > fastest.Speed {
			fastest = new(n)
		}
	}
	return fastest
}

// GetLowestDelayNode 获取最低延迟节点
func GetLowestDelayNode() *Node {
	nodes := nodeCache.Filter(func(n Node) bool {
		return n.DelayTime > 0
	})

	var lowest *Node
	for _, n := range nodes {
		if lowest == nil || n.DelayTime < lowest.DelayTime {
			lowest = new(n)
		}
	}
	return lowest
}

// GetAllCountries 获取所有唯一的国家代码
func GetAllCountries() []string {
	// 使用二级索引获取所有不同的国家值
	return nodeCache.GetDistinctIndexValues("country")
}

// GetNodeCountryStats 获取按国家统计的节点数量
func GetNodeCountryStats() map[string]int {
	stats := make(map[string]int)
	allNodes := nodeCache.GetAll()
	for _, n := range allNodes {
		country := n.LinkCountry
		if country == "" {
			country = "未知"
		}
		stats[country]++
	}
	return stats
}

func GetDashboardCountryStats() []CountryDashboardStat {
	allNodes := nodeCache.GetAll()
	type countryAccumulator struct {
		nodeCount int
		ipSet     map[string]struct{}
	}

	statsMap := make(map[string]*countryAccumulator)
	for _, n := range allNodes {
		country := n.LinkCountry
		if country == "" {
			country = "未知"
		}

		if _, exists := statsMap[country]; !exists {
			statsMap[country] = &countryAccumulator{ipSet: make(map[string]struct{})}
		}

		statsMap[country].nodeCount++
		landingIP := strings.TrimSpace(n.LandingIP)
		if landingIP != "" {
			statsMap[country].ipSet[landingIP] = struct{}{}
		}
	}

	result := make([]CountryDashboardStat, 0, len(statsMap))
	for country, stat := range statsMap {
		result = append(result, CountryDashboardStat{
			Country:       country,
			NodeCount:     stat.nodeCount,
			UniqueIPCount: len(stat.ipSet),
		})
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].NodeCount == result[j].NodeCount {
			return result[i].Country < result[j].Country
		}
		return result[i].NodeCount > result[j].NodeCount
	})

	return result
}

// GetNodeProtocolStats 获取按协议统计的节点数量
func GetNodeProtocolStats() map[string]int {
	stats := make(map[string]int)
	allNodes := nodeCache.GetAll()
	for _, n := range allNodes {
		// 使用节点存储的协议类型，如果为空则从链接解析
		protoName := n.Protocol
		if protoName == "" {
			protoName = protocol.GetProtocolFromLink(n.Link)
		}
		// 转换为显示名称
		protoLabel := protocol.GetProtocolLabel(protoName)
		stats[protoLabel]++
	}
	return stats
}

// GetAllProtocols 获取所有使用中的协议类型列表（用于过滤器选项）
// 返回标准化的小写协议名称列表
func GetAllProtocols() []string {
	protoSet := make(map[string]bool)
	allNodes := nodeCache.GetAll()
	for _, n := range allNodes {
		protoName := n.Protocol
		if protoName == "" {
			protoName = protocol.GetProtocolFromLink(n.Link)
		}
		if protoName != "" && protoName != "unknown" && protoName != "other" {
			protoSet[protoName] = true
		}
	}

	protocols := make([]string, 0, len(protoSet))
	for p := range protoSet {
		protocols = append(protocols, p)
	}
	return protocols
}

// GetNodeByName 根据节点名称获取节点
func GetNodeByName(name string) (*Node, bool) {
	nodes := nodeCache.GetByIndex("name", name)
	if len(nodes) > 0 {
		return &nodes[0], true
	}
	for _, node := range nodeCache.GetAll() {
		if node.EffectiveName() == name || node.LinkName == name {
			return &node, true
		}
	}
	return nil, false
}

// GetNodeByID 根据节点ID获取节点
func GetNodeByID(id int) (*Node, bool) {
	if n, ok := nodeCache.Get(id); ok {
		return &n, true
	}
	return nil, false
}

// TagStat 标签统计结构
type TagStat struct {
	Name           string `json:"name"`
	Color          string `json:"color"`
	Count          int    `json:"count"`
	DelayPassCount int    `json:"delayPassCount,omitempty"`
	SpeedPassCount int    `json:"speedPassCount,omitempty"`
}

type CountryDashboardStat struct {
	Country       string `json:"country"`
	NodeCount     int    `json:"nodeCount"`
	UniqueIPCount int    `json:"uniqueIpCount"`
}

type DashboardCountStat struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

type DashboardGroupedBucketStat struct {
	Label          string `json:"label"`
	Count          int    `json:"count"`
	DelayPassCount int    `json:"delayPassCount"`
	SpeedPassCount int    `json:"speedPassCount"`
}

type DashboardGroupedStats struct {
	ProtocolStats map[string]DashboardGroupedBucketStat `json:"protocolStats"`
	TagStats      []TagStat                             `json:"tagStats"`
	GroupStats    map[string]DashboardGroupedBucketStat `json:"groupStats"`
	SourceStats   map[string]DashboardGroupedBucketStat `json:"sourceStats"`
}

type DashboardFraudRangeStat struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Min   int    `json:"min"`
	Max   int    `json:"max"`
	Count int    `json:"count"`
}

type DashboardQualityStats struct {
	Total           int                       `json:"total"`
	SuccessTotal    int                       `json:"successTotal"`
	OtherTotal      int                       `json:"otherTotal"`
	IPStats         []DashboardCountStat      `json:"ipStats"`
	FraudScoreStats []DashboardFraudRangeStat `json:"fraudScoreStats"`
	QualityStatus   []DashboardCountStat      `json:"qualityStatus"`
}

// GetNodeTagStats 获取按标签统计的节点数量
func GetNodeTagStats() []TagStat {
	allNodes := nodeCache.GetAll()
	tagCounts := make(map[string]int)
	noTagCount := 0

	for _, n := range allNodes {
		tagNames := n.GetTagNames()
		if len(tagNames) == 0 {
			noTagCount++
		} else {
			for _, tagName := range tagNames {
				tagCounts[tagName]++
			}
		}
	}

	// 构建结果，包含标签颜色
	result := make([]TagStat, 0, len(tagCounts)+1)

	// 先添加"无标签"统计
	if noTagCount > 0 {
		result = append(result, TagStat{
			Name:  "无标签",
			Color: "#9e9e9e",
			Count: noTagCount,
		})
	}

	// 添加各标签统计
	for tagName, count := range tagCounts {
		color := "#1976d2" // 默认颜色
		if tag, ok := tagCache.Get(tagName); ok {
			color = tag.Color
		}
		result = append(result, TagStat{
			Name:  tagName,
			Color: color,
			Count: count,
		})
	}

	return result
}

func getProtocolStatLabel(node Node) string {
	protoName := node.Protocol
	if protoName == "" {
		protoName = protocol.GetProtocolFromLink(node.Link)
	}
	return protocol.GetProtocolLabel(protoName)
}

func getGroupStatLabel(node Node) string {
	if node.Group == "" {
		return "未分组"
	}
	return node.Group
}

func getSourceStatLabel(node Node) string {
	if node.Source == "" || node.Source == "manual" {
		return "手动添加"
	}
	return node.Source
}

func isNodeDelayPass(node Node) bool {
	return node.DelayStatus == constants.StatusSuccess && node.DelayTime > 0
}

func isNodeSpeedPass(node Node) bool {
	return node.SpeedStatus == constants.StatusSuccess && node.Speed > 0
}

func addDashboardGroupedBucket(stats map[string]DashboardGroupedBucketStat, key string, delayPass bool, speedPass bool) {
	bucket := stats[key]
	if bucket.Label == "" {
		bucket.Label = key
	}
	bucket.Count++
	if delayPass {
		bucket.DelayPassCount++
	}
	if speedPass {
		bucket.SpeedPassCount++
	}
	stats[key] = bucket
}

func GetDashboardGroupedStats() DashboardGroupedStats {
	allNodes := nodeCache.GetAll()
	protocolStats := make(map[string]DashboardGroupedBucketStat)
	groupStats := make(map[string]DashboardGroupedBucketStat)
	sourceStats := make(map[string]DashboardGroupedBucketStat)
	tagStatsMap := make(map[string]*TagStat)
	noTagStat := &TagStat{Name: "无标签", Color: "#9e9e9e"}

	for _, node := range allNodes {
		delayPass := isNodeDelayPass(node)
		speedPass := isNodeSpeedPass(node)

		addDashboardGroupedBucket(protocolStats, getProtocolStatLabel(node), delayPass, speedPass)
		addDashboardGroupedBucket(groupStats, getGroupStatLabel(node), delayPass, speedPass)
		addDashboardGroupedBucket(sourceStats, getSourceStatLabel(node), delayPass, speedPass)

		tagNames := node.GetTagNames()
		if len(tagNames) == 0 {
			noTagStat.Count++
			if delayPass {
				noTagStat.DelayPassCount++
			}
			if speedPass {
				noTagStat.SpeedPassCount++
			}
			continue
		}

		for _, tagName := range tagNames {
			tagStat, ok := tagStatsMap[tagName]
			if !ok {
				color := "#1976d2"
				if tag, exists := tagCache.Get(tagName); exists {
					color = tag.Color
				}
				tagStat = &TagStat{Name: tagName, Color: color}
				tagStatsMap[tagName] = tagStat
			}

			tagStat.Count++
			if delayPass {
				tagStat.DelayPassCount++
			}
			if speedPass {
				tagStat.SpeedPassCount++
			}
		}
	}

	tagStats := make([]TagStat, 0, len(tagStatsMap)+1)
	if noTagStat.Count > 0 {
		tagStats = append(tagStats, *noTagStat)
	}
	for _, stat := range tagStatsMap {
		tagStats = append(tagStats, *stat)
	}

	sort.Slice(tagStats, func(i, j int) bool {
		if tagStats[i].Count == tagStats[j].Count {
			return tagStats[i].Name < tagStats[j].Name
		}
		return tagStats[i].Count > tagStats[j].Count
	})

	return DashboardGroupedStats{
		ProtocolStats: protocolStats,
		TagStats:      tagStats,
		GroupStats:    groupStats,
		SourceStats:   sourceStats,
	}
}

func GetDashboardQualityStats() DashboardQualityStats {
	allNodes := nodeCache.GetAll()

	ipStats := []DashboardCountStat{
		{Key: "housing", Label: "住房IP", Count: 0},
		{Key: "datacenter", Label: "机房IP", Count: 0},
		{Key: "native", Label: "原生IP", Count: 0},
		{Key: "broadcast", Label: "广播IP", Count: 0},
		{Key: "other", Label: "其他", Count: 0},
	}

	fraudStats := []DashboardFraudRangeStat{
		{Key: "excellent-plus", Label: "极佳 (0-10)", Min: 0, Max: 10, Count: 0},
		{Key: "excellent", Label: "优秀 (11-30)", Min: 11, Max: 30, Count: 0},
		{Key: "good", Label: "良好 (31-50)", Min: 31, Max: 50, Count: 0},
		{Key: "medium", Label: "中等 (51-70)", Min: 51, Max: 70, Count: 0},
		{Key: "poor", Label: "差 (71-89)", Min: 71, Max: 89, Count: 0},
		{Key: "very-poor", Label: "极差 (90+)", Min: 90, Max: 100, Count: 0},
	}

	qualityStatus := []DashboardCountStat{
		{Key: QualityStatusSuccess, Label: "完整结果", Count: 0},
		{Key: QualityStatusPartial, Label: "信息不全", Count: 0},
		{Key: QualityStatusFailed, Label: "检测失败", Count: 0},
		{Key: QualityStatusDisabled, Label: "未启用", Count: 0},
		{Key: QualityStatusUntested, Label: "未检测", Count: 0},
	}

	findFraudBucketIndex := func(score int) int {
		for index, bucket := range fraudStats {
			if score >= bucket.Min && score <= bucket.Max {
				return index
			}
		}
		if score >= 90 {
			return len(fraudStats) - 1
		}
		return -1
	}

	findQualityStatusIndex := func(status string) int {
		for index, item := range qualityStatus {
			if item.Key == status {
				return index
			}
		}
		return len(qualityStatus) - 1
	}

	stats := DashboardQualityStats{
		Total:           len(allNodes),
		SuccessTotal:    0,
		OtherTotal:      0,
		IPStats:         ipStats,
		FraudScoreStats: fraudStats,
		QualityStatus:   qualityStatus,
	}

	for _, n := range allNodes {
		status := getNodeQualityStatusValue(n)
		statusIndex := findQualityStatusIndex(status)
		stats.QualityStatus[statusIndex].Count++

		if status != QualityStatusSuccess {
			stats.IPStats[4].Count++
			stats.OtherTotal++
			continue
		}

		stats.SuccessTotal++

		if getNodeResidentialTypeValue(n) == "residential" {
			stats.IPStats[0].Count++
		} else {
			stats.IPStats[1].Count++
		}

		if getNodeIPTypeValue(n) == "broadcast" {
			stats.IPStats[3].Count++
		} else {
			stats.IPStats[2].Count++
		}

		if n.FraudScore >= 0 {
			bucketIndex := findFraudBucketIndex(n.FraudScore)
			if bucketIndex >= 0 {
				stats.FraudScoreStats[bucketIndex].Count++
			}
		}
	}

	return stats
}

// GetNodeGroupStats 获取按分组统计的节点数量
func GetNodeGroupStats() map[string]int {
	stats := make(map[string]int)
	allNodes := nodeCache.GetAll()
	for _, n := range allNodes {
		group := n.Group
		if group == "" {
			group = "未分组"
		}
		stats[group]++
	}
	return stats
}

// GetNonEmptyNodeGroupStats 获取所有非空节点分组及其节点数量（优先从数据库读取以确保准确，DB 未初始化时回退缓存）。
func GetNonEmptyNodeGroupStats() map[string]int {
	stats := make(map[string]int)
	if database.DB != nil {
		var nodes []Node
		if err := database.DB.Table("nodes").
			Where(clause.Neq{Column: clause.Column{Table: "nodes", Name: "group"}, Value: ""}).
			Find(&nodes).Error; err == nil {
			for _, n := range nodes {
				group := strings.TrimSpace(n.Group)
				if group != "" {
					stats[group]++
				}
			}
			return stats
		}
	}
	for _, n := range nodeCache.GetAll() {
		group := strings.TrimSpace(n.Group)
		if group != "" {
			stats[group]++
		}
	}
	return stats
}

// ListNodesByGroups 按给定分组列表拉取节点（按分组顺序、同组按机场排序并按有效名去重）。
func ListNodesByGroups(groups []string) ([]Node, error) {
	if len(groups) == 0 {
		return []Node{}, nil
	}
	cleanGroups := make([]string, 0, len(groups))
	seenGroup := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		trimmed := strings.TrimSpace(g)
		if trimmed == "" {
			continue
		}
		if _, exists := seenGroup[trimmed]; exists {
			continue
		}
		seenGroup[trimmed] = struct{}{}
		cleanGroups = append(cleanGroups, trimmed)
	}
	if len(cleanGroups) == 0 {
		return []Node{}, nil
	}

	result := make([]Node, 0)
	seenName := make(map[string]struct{})
	seenID := make(map[int]struct{})

	for _, group := range cleanGroups {
		var groupNodes []Node
		if database.DB != nil {
			if err := database.DB.Table("nodes").
				Where(clause.Eq{Column: clause.Column{Table: "nodes", Name: "group"}, Value: group}).
				Order("nodes.id ASC").
				Find(&groupNodes).Error; err != nil {
				return nil, err
			}
		} else {
			groupNodes = nodeCache.GetByIndex("group", group)
			sort.Slice(groupNodes, func(i, j int) bool {
				return groupNodes[i].ID < groupNodes[j].ID
			})
		}

		airportSortMap := GetGroupAirportSortMap(group)
		groupNodes = SortNodesByAirport(groupNodes, airportSortMap)

		for _, n := range groupNodes {
			if n.ID > 0 {
				if _, ok := seenID[n.ID]; ok {
					continue
				}
			}
			nameKey := n.EffectiveName()
			if nameKey != "" {
				if _, ok := seenName[nameKey]; ok {
					continue
				}
				seenName[nameKey] = struct{}{}
			}
			if n.ID > 0 {
				seenID[n.ID] = struct{}{}
			}
			result = append(result, n)
		}
	}

	return result, nil
}

// GetNodeSourceStats 获取按来源统计的节点数量
func GetNodeSourceStats() map[string]int {
	stats := make(map[string]int)
	allNodes := nodeCache.GetAll()
	for _, n := range allNodes {
		source := n.Source
		if source == "" || source == "manual" {
			source = "手动添加"
		}
		stats[source]++
	}
	return stats
}

// ========== 节点字段元数据反射 ==========

// NodeFieldMeta 节点字段元数据
type NodeFieldMeta struct {
	Name  string `json:"name"`  // 字段名称
	Label string `json:"label"` // 显示标签
	Type  string `json:"type"`  // 字段类型
}

// 全局缓存
var nodeFieldsMetaCache []NodeFieldMeta

// InitNodeFieldsMeta 系统启动时调用，通过反射扫描Node结构体
func InitNodeFieldsMeta() {
	// 跳过不适合去重的字段
	skipFields := map[string]bool{
		"ID": true, "Link": true, "CreatedAt": true, "UpdatedAt": true,
		"Tags": true, "SpeedCheckAt": true, "LatencyCheckAt": true, "QualityCheckAt": true,
		"Speed": true, "DelayTime": true, "SpeedStatus": true, "DelayStatus": true,
		"EffectiveNameValue": true, "PurityDetail": true,
	}

	// 字段中文标签映射
	labelMap := map[string]string{
		"Name":            "备注",
		"LinkName":        "原始名称",
		"LinkAddress":     "完整地址",
		"LinkHost":        "服务器地址",
		"LinkPort":        "端口",
		"LinkCountry":     "国家代码",
		"LandingIP":       "落地IP",
		"DialerProxyName": "前置代理",
		"Source":          "来源",
		"SourceID":        "来源ID",
		"Group":           "分组",
		"FraudScore":      "欺诈评分",
		"PurityScore":     "纯净度评分",
		"PurityTier":      "纯净度档位",
	}

	t := reflect.TypeOf(Node{})
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}

		// 跳过不适合去重的字段
		if skipFields[field.Name] {
			continue
		}

		kind := field.Type.Kind()
		// 只提取string和int类型字段用于去重
		if kind != reflect.String && kind != reflect.Int {
			continue
		}

		// 获取中文标签
		label := labelMap[field.Name]
		if label == "" {
			label = field.Name
		}

		fieldType := "string"
		if kind == reflect.Int {
			fieldType = "int"
		}

		nodeFieldsMetaCache = append(nodeFieldsMetaCache, NodeFieldMeta{
			Name:  field.Name,
			Label: label,
			Type:  fieldType,
		})
	}

	utils.Info("节点字段元数据初始化完成，共 %d 个字段可用于去重", len(nodeFieldsMetaCache))
}

// GetNodeFieldsMeta 获取缓存的节点字段元数据
func GetNodeFieldsMeta() []NodeFieldMeta {
	return nodeFieldsMetaCache
}

// GetFieldValue 根据字段名获取节点字段值（使用反射）
func (node *Node) GetFieldValue(fieldName string) string {
	switch fieldName {
	case "Name", "name", "EffectiveName", "effective_name":
		return node.EffectiveName()
	}
	v := reflect.ValueOf(*node)
	f := v.FieldByName(fieldName)
	if !f.IsValid() {
		return ""
	}
	switch f.Kind() {
	case reflect.String:
		return f.String()
	case reflect.Int, reflect.Int64:
		return fmt.Sprintf("%d", f.Int())
	default:
		return ""
	}
}

// ========== ContentHash 相关查询方法 ==========

// GetAllNodeContentHashes 获取全库节点的 ContentHash 集合
// 用于全库去重判断
func GetAllNodeContentHashes() map[string]bool {
	hashes := make(map[string]bool)
	nodes := nodeCache.GetAll()
	for _, n := range nodes {
		if n.ContentHash != "" {
			hashes[n.ContentHash] = true
		}
	}
	return hashes
}

// GetNodeContentHashesBySourceID 获取指定来源的节点 ContentHash 集合
func GetNodeContentHashesBySourceID(sourceID int) map[string]bool {
	hashes := make(map[string]bool)
	nodes := nodeCache.GetByIndex("sourceID", fmt.Sprintf("%d", sourceID))
	for _, n := range nodes {
		if n.ContentHash != "" {
			hashes[n.ContentHash] = true
		}
	}
	return hashes
}

// NodeExistsByContentHash 检查指定 ContentHash 的节点是否存在
func NodeExistsByContentHash(contentHash string) bool {
	if contentHash == "" {
		return false
	}
	nodes := nodeCache.GetByIndex("contentHash", contentHash)
	return len(nodes) > 0
}

// GetNodeByContentHash 根据 ContentHash 获取节点（如果存在）
func GetNodeByContentHash(contentHash string) (*Node, bool) {
	if contentHash == "" {
		return nil, false
	}
	nodes := nodeCache.GetByIndex("contentHash", contentHash)
	if len(nodes) > 0 {
		return &nodes[0], true
	}
	return nil, false
}

// GetNodeByContentHashAndSourceID 根据 ContentHash + SourceID 获取节点（如果存在）
// 用于在允许跨机场重复时，仍能准确定位“同机场”的节点，避免因 hash 多条记录导致误判。
func GetNodeByContentHashAndSourceID(contentHash string, sourceID int) (*Node, bool) {
	if contentHash == "" {
		return nil, false
	}
	nodes := nodeCache.GetByIndex("contentHash", contentHash)
	for i := range nodes {
		if nodes[i].SourceID == sourceID {
			return &nodes[i], true
		}
	}
	return nil, false
}

// GetOtherNodeByContentHash 根据 ContentHash 查找任意“非自身”的节点
// excludeID: 排除的节点ID（通常为自身ID）
func GetOtherNodeByContentHash(contentHash string, excludeID int) (*Node, bool) {
	if contentHash == "" {
		return nil, false
	}
	nodes := nodeCache.GetByIndex("contentHash", contentHash)
	for i := range nodes {
		if nodes[i].ID != excludeID {
			return &nodes[i], true
		}
	}
	return nil, false
}

// GetOtherNodeByContentHashAndSourceID 根据 ContentHash + SourceID 查找任意“非自身”的节点
// 用于跨机场去重关闭时的“同机场去重”校验。
func GetOtherNodeByContentHashAndSourceID(contentHash string, sourceID int, excludeID int) (*Node, bool) {
	if contentHash == "" {
		return nil, false
	}
	nodes := nodeCache.GetByIndex("contentHash", contentHash)
	for i := range nodes {
		if nodes[i].ID == excludeID {
			continue
		}
		if nodes[i].SourceID == sourceID {
			return &nodes[i], true
		}
	}
	return nil, false
}
