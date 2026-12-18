package models

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sublink/cache"
	"sublink/database"
	"sublink/utils"
	"time"

	"gorm.io/gorm"
)

type AirportRequestHeader struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type AirportRequestHeaders []AirportRequestHeader

func (h AirportRequestHeaders) Value() (driver.Value, error) {
	if len(h) == 0 {
		return "[]", nil
	}
	data, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	return string(data), nil
}

func (h *AirportRequestHeaders) Scan(value any) error {
	if value == nil {
		*h = AirportRequestHeaders{}
		return nil
	}

	var raw []byte
	switch v := value.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return fmt.Errorf("unsupported request headers type: %T", value)
	}

	if len(raw) == 0 {
		*h = AirportRequestHeaders{}
		return nil
	}

	var parsed AirportRequestHeaders
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	*h = parsed
	return nil

}

// Airport 机场模型
// 用于管理外部订阅源，支持定时拉取更新
type Airport struct {
	ID                int                   `gorm:"primaryKey;autoIncrement" json:"id"`
	Name              string                `json:"name"`                                   // 机场名称（唯一）
	Priority          int32                 `gorm:"not null;default:0" json:"priority"`     // 列表排序值，越大越靠前
	URL               string                `json:"url"`                                    // 订阅地址
	CronExpr          string                `json:"cronExpr"`                               // 定时更新Cron表达式
	Enabled           bool                  `json:"enabled"`                                // 是否启用
	SuccessCount      int                   `gorm:"default:0" json:"successCount"`          // 成功拉取次数
	LastRunTime       *time.Time            `json:"lastRunTime"`                            // 上次运行时间
	NextRunTime       *time.Time            `json:"nextRunTime"`                            // 下次运行时间
	CreatedAt         time.Time             `gorm:"autoCreateTime" json:"createdAt"`        // 创建时间
	UpdatedAt         time.Time             `gorm:"autoUpdateTime" json:"updatedAt"`        // 更新时间
	Group             string                `json:"group"`                                  // 导入节点的默认分组
	DownloadWithProxy bool                  `gorm:"default:false" json:"downloadWithProxy"` // 是否使用代理下载
	ProxyLink         string                `gorm:"type:text" json:"proxyLink"`             // 代理节点链接
	UserAgent         string                `json:"userAgent"`                              // 自定义User-Agent
	RequestHeaders    AirportRequestHeaders `gorm:"type:text" json:"requestHeaders"`        // 自定义请求头
	NodeCount         int                   `gorm:"-" json:"nodeCount"`                     // 节点数量（非数据库字段）
	// 用量信息相关字段
	FetchUsageInfo               bool   `gorm:"default:false" json:"fetchUsageInfo"`               // 是否获取用量信息
	UsageUpload                  int64  `gorm:"default:0" json:"usageUpload"`                      // 已上传流量（字节）
	UsageDownload                int64  `gorm:"default:0" json:"usageDownload"`                    // 已下载流量（字节）
	UsageTotal                   int64  `gorm:"default:0" json:"usageTotal"`                       // 总流量配额（字节）
	UsageExpire                  int64  `gorm:"default:0" json:"usageExpire"`                      // 订阅过期时间（Unix时间戳）
	SkipTLSVerify                bool   `gorm:"default:false" json:"skipTLSVerify"`                // 是否跳过TLS证书验证
	UpdateAfterDetect            bool   `gorm:"default:false" json:"updateAfterDetect"`            // 更新后是否自动执行节点检测
	UpdateAfterDetectProfileID   int    `gorm:"default:0" json:"updateAfterDetectProfileId"`       // 更新后检测使用的节点检测策略ID
	UpdateAfterDetectChangedOnly bool   `gorm:"default:false" json:"updateAfterDetectChangedOnly"` // 更新后检测仅检测变化/新增节点
	Remark                       string `json:"remark"`                                            // 备注信息
	Logo                         string `json:"logo"`                                              // Logo：URL、icon:图标名、或emoji字符
	// 节点过滤规则（拉取时生效）
	NodeNameWhitelist string `json:"nodeNameWhitelist"` // 节点名称白名单 (JSON数组)
	NodeNameBlacklist string `json:"nodeNameBlacklist"` // 节点名称黑名单 (JSON数组)
	ProtocolWhitelist string `json:"protocolWhitelist"` // 协议白名单（逗号分隔）
	ProtocolBlacklist string `json:"protocolBlacklist"` // 协议黑名单（逗号分隔）
	// 节点重命名规则（拉取时生效）
	NodeNamePreprocess string `json:"nodeNamePreprocess"` // 原名预处理规则 (JSON数组)
	// 节点去重规则（拉取时生效）
	DeduplicationRule string `json:"deduplicationRule"` // 去重规则配置(JSON)
	// 节点名称唯一化（拉取时生效）
	NodeNameUniquify      bool   `gorm:"default:false" json:"nodeNameUniquify"`      // 是否开启节点名称唯一化
	NodeNamePrefix        string `json:"nodeNamePrefix"`                             // 自定义名称前缀（可选）
	NodeNameIntraUniquify bool   `gorm:"default:false" json:"nodeNameIntraUniquify"` // 是否开启机场内节点名称唯一化
	// 国家自动填充（拉取时生效）
	AutoFillCountry         bool `gorm:"default:false" json:"autoFillCountry"`         // 新节点自动填充国家
	BackfillExistingCountry bool `gorm:"default:false" json:"backfillExistingCountry"` // 回填现存节点国家
	// 最近一次成功订阅拉取的节点过滤报告（JSON 字符串，避免 models 与 node 包循环依赖）
	NodeFilterSummary string `gorm:"type:text" json:"nodeFilterSummary,omitempty"`
	// 自动熔断与最近拉取状态（运行时字段，普通编辑表单 Update() 不覆盖）
	CircuitBroken   bool       `gorm:"not null;default:false" json:"circuitBroken"`
	CircuitReason   string     `gorm:"type:text" json:"circuitReason"`
	CircuitBrokenAt *time.Time `json:"circuitBrokenAt"`
	LastPullStatus  string     `gorm:"size:16;default:''" json:"lastPullStatus"` // "success" | "error" | ""
	LastPullError   string     `gorm:"type:text" json:"lastPullError"`
}

// TableName 指定表名
func (Airport) TableName() string {
	return "airports"
}

// airportCache 使用泛型缓存
var airportCache *cache.MapCache[int, Airport]

func init() {
	airportCache = cache.NewMapCache(func(a Airport) int { return a.ID })
	airportCache.AddIndex("enabled", func(a Airport) string { return strconv.FormatBool(a.Enabled) })
	airportCache.AddIndex("name", func(a Airport) string { return a.Name })
}

// InitAirportCache 初始化机场缓存
func InitAirportCache() error {
	utils.Info("开始加载机场数据到缓存")
	var airports []Airport
	if err := database.DB.Find(&airports).Error; err != nil {
		return err
	}

	airportCache.LoadAll(airports)
	utils.Info("机场缓存初始化完成，共加载 %d 个机场", airportCache.Count())

	cache.Manager.Register("airport", airportCache)
	return nil
}

// Add 添加机场 (Write-Through)
func (a *Airport) Add() error {
	a.normalizeCountryFillSettings()
	err := database.DB.Create(a).Error
	if err != nil {
		return err
	}
	airportCache.Set(a.ID, *a)
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// Update 更新机场 (Write-Through)
func (a *Airport) Update(priority ...*int32) error {
	a.normalizeCountryFillSettings()
	fields := []string{
		"Name", "URL", "CronExpr", "Enabled", "LastRunTime", "NextRunTime",
		"SuccessCount", "Group", "DownloadWithProxy", "ProxyLink", "UserAgent",
		"RequestHeaders",
		"FetchUsageInfo", "SkipTLSVerify", "UpdateAfterDetect", "UpdateAfterDetectProfileID", "UpdateAfterDetectChangedOnly", "Remark", "Logo",
		"NodeNameWhitelist", "NodeNameBlacklist", "ProtocolWhitelist", "ProtocolBlacklist", "NodeNamePreprocess",
		"DeduplicationRule", "NodeNameUniquify", "NodeNamePrefix", "NodeNameIntraUniquify",
		"AutoFillCountry", "BackfillExistingCountry", "NodeFilterSummary",
	}
	if len(priority) > 0 && priority[0] != nil {
		a.Priority = *priority[0]
		fields = append(fields, "Priority")
	}
	err := database.DB.Model(a).Select(fields).Updates(a).Error
	if err != nil {
		return err
	}
	// 从DB读取完整数据后更新缓存
	var updated Airport
	if err := database.DB.First(&updated, a.ID).Error; err == nil {
		airportCache.Set(a.ID, updated)
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

func (a *Airport) normalizeCountryFillSettings() {
	if a.BackfillExistingCountry {
		a.AutoFillCountry = true
	}
}

// Find 查找机场是否重复（按URL或名称）
func (a *Airport) Find() error {
	// 先查缓存
	results := airportCache.Filter(func(ap Airport) bool {
		return ap.URL == a.URL || ap.Name == a.Name
	})
	if len(results) > 0 {
		*a = results[0]
		return nil
	}
	return database.DB.Where("url = ? or name = ?", a.URL, a.Name).First(a).Error
}

// HasAirportIdentityConflict 检查指定名称或 URL 是否已被其他机场使用。
func HasAirportIdentityConflict(excludeID int, name, url string) (bool, error) {
	checkAirport := Airport{Name: name, URL: url}
	if err := checkAirport.Find(); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	return checkAirport.ID != excludeID, nil
}

func airportListLess(a, b Airport) bool {
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	return a.ID < b.ID
}

// List 获取所有机场
func (a *Airport) List() ([]Airport, error) {
	return airportCache.GetAllSorted(airportListLess), nil
}

// ListPaginated 分页获取机场列表
func (a *Airport) ListPaginated(page, pageSize int) ([]Airport, int64, error) {
	allAirports := airportCache.GetAllSorted(airportListLess)
	total := int64(len(allAirports))

	if page <= 0 || pageSize <= 0 {
		return allAirports, total, nil
	}

	offset := (page - 1) * pageSize
	if offset >= len(allAirports) {
		return []Airport{}, total, nil
	}

	end := offset + pageSize
	if end > len(allAirports) {
		end = len(allAirports)
	}

	return allAirports[offset:end], total, nil
}

// AirportFilter 机场筛选条件
type AirportFilter struct {
	Keyword       string // 关键字搜索（匹配名称或备注）
	Group         string // 分组筛选
	Enabled       *bool  // 启用状态筛选
	CircuitBroken *bool  // 熔断状态筛选
}

// ListWithFilter 带筛选条件的分页获取机场列表
func (a *Airport) ListWithFilter(page, pageSize int, filter AirportFilter) ([]Airport, int64, error) {
	// 从缓存获取所有数据
	allAirports := airportCache.GetAllSorted(airportListLess)

	// 应用筛选条件
	var filteredAirports []Airport
	for _, ap := range allAirports {
		// 关键字模糊匹配（名称或备注）
		if filter.Keyword != "" && !containsIgnoreCase(ap.Name, filter.Keyword) && !containsIgnoreCase(ap.Remark, filter.Keyword) {
			continue
		}
		// 分组精确匹配
		if filter.Group != "" && ap.Group != filter.Group {
			continue
		}
		// 启用状态匹配
		if filter.Enabled != nil && ap.Enabled != *filter.Enabled {
			continue
		}
		// 熔断状态匹配
		if filter.CircuitBroken != nil && ap.CircuitBroken != *filter.CircuitBroken {
			continue
		}
		filteredAirports = append(filteredAirports, ap)
	}

	total := int64(len(filteredAirports))

	if page <= 0 || pageSize <= 0 {
		return filteredAirports, total, nil
	}

	offset := (page - 1) * pageSize
	if offset >= len(filteredAirports) {
		return []Airport{}, total, nil
	}

	end := offset + pageSize
	if end > len(filteredAirports) {
		end = len(filteredAirports)
	}

	return filteredAirports[offset:end], total, nil
}

// ListEnabled 获取所有启用的机场
func ListEnabledAirports() ([]Airport, error) {
	return airportCache.GetByIndex("enabled", "true"), nil
}

// Del 删除机场 (Write-Through)
func (a *Airport) Del() error {
	err := database.DB.Delete(a).Error
	if err != nil {
		return err
	}
	if err := database.DB.Where("airport_id = ?", a.ID).Delete(&SubcriptionAirport{}).Error; err != nil {
		return err
	}
	airportCache.Delete(a.ID)
	// 级联清理该机场在分组排序表中的记录
	CleanupAirportSortRecords(a.ID)
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// UpdateRunTime 更新运行时间 (Write-Through)
// 当 lastRun 为 nil 时仅更新 NextRunTime，保留数据库与缓存中已有的 LastRunTime。
func (a *Airport) UpdateRunTime(lastRun, nextRun *time.Time) error {
	var err error
	if lastRun == nil {
		err = database.DB.Model(a).Select("NextRunTime").Updates(map[string]any{
			"NextRunTime": nextRun,
		}).Error
	} else {
		err = database.DB.Model(a).Select("LastRunTime", "NextRunTime").Updates(map[string]any{
			"LastRunTime": lastRun,
			"NextRunTime": nextRun,
		}).Error
	}
	if err != nil {
		return err
	}
	// 更新缓存
	if cached, ok := airportCache.Get(a.ID); ok {
		if lastRun != nil {
			cached.LastRunTime = lastRun
		}
		cached.NextRunTime = nextRun
		airportCache.Set(a.ID, cached)
	}
	return nil
}

// GetByID 根据ID获取机场
func (a *Airport) GetByID(id int) error {
	if cached, ok := airportCache.Get(id); ok {
		*a = cached
		return nil
	}
	return database.DB.Where("id = ?", id).First(a).Error
}

// GetAirportByID 根据ID获取机场（便捷函数）
func GetAirportByID(id int) (*Airport, error) {
	if cached, ok := airportCache.Get(id); ok {
		return &cached, nil
	}
	var airport Airport
	if err := database.DB.Where("id = ?", id).First(&airport).Error; err != nil {
		return nil, err
	}
	airportCache.Set(airport.ID, airport)
	return &airport, nil
}

// IncrementSuccessCount 增加成功次数
func (a *Airport) IncrementSuccessCount() error {
	err := database.DB.Model(a).Update("success_count", a.SuccessCount+1).Error
	if err != nil {
		return err
	}
	if cached, ok := airportCache.Get(a.ID); ok {
		cached.SuccessCount++
		airportCache.Set(a.ID, cached)
	}
	return nil
}

// DeleteAirportNodes 删除机场关联的所有节点
func DeleteAirportNodes(airportID int) error {
	return DeleteAutoSubscriptionNodes(airportID)
}

// ListNodesByAirportID 获取机场关联的所有节点
func ListNodesByAirportID(airportID int) ([]Node, error) {
	return ListBySourceID(airportID)
}

// UpdateNodesByAirportID 更新机场关联节点的来源名称和分组
func UpdateNodesByAirportID(airportID int, name string, group string) error {
	return UpdateNodesBySourceID(airportID, name, group)
}

// AirportBatchUpdateParams 机场批量更新参数
type AirportBatchUpdateParams struct {
	ApplyGroup        bool
	Group             string
	ApplySchedule     bool
	CronExpr          string
	ApplyUserAgent    bool
	UserAgent         string
	ApplyProxy        bool
	DownloadWithProxy bool
	ProxyLink         string
}

// BatchUpdateAirports 批量更新机场的分组和调度配置
func BatchUpdateAirports(ids []int, params AirportBatchUpdateParams) ([]Airport, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	uniqueIDs := make([]int, 0, len(ids))
	seen := make(map[int]struct{}, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return nil, nil
	}

	var airports []Airport
	err := database.WithTransaction(func(tx *gorm.DB) error {
		if err := tx.Where("id IN ?", uniqueIDs).Order("id ASC").Find(&airports).Error; err != nil {
			return err
		}
		if len(airports) != len(uniqueIDs) {
			return fmt.Errorf("部分机场不存在或已被删除")
		}

		for _, airport := range airports {
			updates := make(map[string]any)
			if params.ApplyGroup {
				updates["group"] = params.Group
			}
			if params.ApplySchedule {
				updates["cron_expr"] = params.CronExpr
			}
			if params.ApplyUserAgent {
				updates["user_agent"] = strings.TrimSpace(params.UserAgent)
			}
			if params.ApplyProxy {
				updates["download_with_proxy"] = params.DownloadWithProxy
				if params.DownloadWithProxy {
					updates["proxy_link"] = strings.TrimSpace(params.ProxyLink)
				} else {
					updates["proxy_link"] = ""
				}
			}
			if len(updates) > 0 {
				if err := tx.Model(&Airport{}).Where("id = ?", airport.ID).Updates(updates).Error; err != nil {
					return err
				}
			}

			if params.ApplyGroup {
				if err := tx.Model(&Node{}).Where("source_id = ?", airport.ID).Update("group", params.Group).Error; err != nil {
					return err
				}
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	updatedAirports := make([]Airport, 0, len(uniqueIDs))
	for _, id := range uniqueIDs {
		var refreshed Airport
		if err := database.DB.Where("id = ?", id).First(&refreshed).Error; err != nil {
			return nil, err
		}
		airportCache.Set(refreshed.ID, refreshed)

		if params.ApplyGroup {
			nodesToUpdate := nodeCache.GetByIndex("sourceID", strconv.Itoa(refreshed.ID))
			for _, n := range nodesToUpdate {
				n.Group = refreshed.Group
				nodeCache.Set(n.ID, n)
			}
		}

		updatedAirports = append(updatedAirports, refreshed)
	}

	cache.BumpSubscriptionRenderVersion()
	return updatedAirports, nil
}

// UpdateUsageInfo 更新用量信息 (Write-Through)
func (a *Airport) UpdateUsageInfo(upload, download, total, expire int64) error {
	err := database.DB.Model(a).Select("UsageUpload", "UsageDownload", "UsageTotal", "UsageExpire").Updates(map[string]any{
		"UsageUpload":   upload,
		"UsageDownload": download,
		"UsageTotal":    total,
		"UsageExpire":   expire,
	}).Error
	if err != nil {
		return err
	}
	// 更新缓存
	if cached, ok := airportCache.Get(a.ID); ok {
		cached.UsageUpload = upload
		cached.UsageDownload = download
		cached.UsageTotal = total
		cached.UsageExpire = expire
		airportCache.Set(a.ID, cached)
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// containsIgnoreCase 忽略大小写的字符串包含检查
func containsIgnoreCase(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}

// AirportNodeStats 机场节点测速统计
type AirportNodeStats struct {
	HasTestedNodes    bool    `json:"hasTestedNodes"`    // 当前节点中是否存在延迟或速度检测记录（含失败）
	DelayPassCount    int     `json:"delayPassCount"`    // 延迟测试通过数量
	SpeedPassCount    int     `json:"speedPassCount"`    // 速度测试通过数量
	LowestDelayNode   string  `json:"lowestDelayNode"`   // 延迟最低节点名称
	LowestDelayTime   int     `json:"lowestDelayTime"`   // 最低延迟时间(ms)
	LowestDelaySpeed  float64 `json:"lowestDelaySpeed"`  // 最低延迟节点速度
	HighestSpeedNode  string  `json:"highestSpeedNode"`  // 速度最高节点名称
	HighestSpeed      float64 `json:"highestSpeed"`      // 最高速度(MB/s)
	HighestSpeedDelay int     `json:"highestSpeedDelay"` // 最高速度节点延迟
}

// GetAirportNodeStats 获取机场节点测速统计
func GetAirportNodeStats(airportID int) AirportNodeStats {
	nodes, err := ListBySourceID(airportID)
	if err != nil || len(nodes) == 0 {
		return AirportNodeStats{}
	}

	stats := AirportNodeStats{}
	var lowestDelayNode *Node
	var highestSpeedNode *Node

	for i := range nodes {
		node := &nodes[i]
		// A failed check is still a check. Do not infer test history from pass counts.
		// Terminal statuses also preserve evidence from records without timestamps.
		if node.LatencyCheckAt != "" || node.SpeedCheckAt != "" ||
			node.DelayStatus == "success" || node.DelayStatus == "timeout" || node.DelayStatus == "error" ||
			node.SpeedStatus == "success" || node.SpeedStatus == "timeout" || node.SpeedStatus == "error" {
			stats.HasTestedNodes = true
		}

		// 延迟测试通过：DelayStatus 为 success 且 DelayTime > 0
		if node.DelayStatus == "success" && node.DelayTime > 0 {
			stats.DelayPassCount++

			// 寻找延迟最低且速度有效的节点
			if node.Speed > 0 {
				if lowestDelayNode == nil || node.DelayTime < lowestDelayNode.DelayTime {
					lowestDelayNode = node
				}
			}
		}

		// 速度测试通过：SpeedStatus 为 success 且 Speed > 0
		if node.SpeedStatus == "success" && node.Speed > 0 {
			stats.SpeedPassCount++

			// 寻找速度最高的节点
			if highestSpeedNode == nil || node.Speed > highestSpeedNode.Speed {
				highestSpeedNode = node
			}
		}
	}

	// 填充最低延迟节点信息
	if lowestDelayNode != nil {
		stats.LowestDelayNode = lowestDelayNode.Name
		stats.LowestDelayTime = lowestDelayNode.DelayTime
		stats.LowestDelaySpeed = lowestDelayNode.Speed
	}

	// 填充最高速度节点信息
	if highestSpeedNode != nil {
		stats.HighestSpeedNode = highestSpeedNode.Name
		stats.HighestSpeed = highestSpeedNode.Speed
		stats.HighestSpeedDelay = highestSpeedNode.DelayTime
	}

	return stats
}

// ---------- 机场自动熔断与自愈恢复 ----------

func formatShortCircuitError(errMsg string) string {
	trimmed := strings.TrimSpace(errMsg)
	trimmed = strings.ReplaceAll(trimmed, "\r\n", " ")
	trimmed = strings.ReplaceAll(trimmed, "\n", " ")
	trimmed = strings.ReplaceAll(trimmed, "\r", " ")
	trimmed = strings.Join(strings.Fields(trimmed), " ")
	runes := []rune(trimmed)
	const maxRunes = 240
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return trimmed
}

func countAirportNodesHealthFromDB(db *gorm.DB, airportID int) (total, alive, untested int, err error) {
	if db == nil || airportID <= 0 {
		return 0, 0, 0, nil
	}
	type nodeHealthRow struct {
		DelayStatus string
		DelayTime   int
	}
	var rows []nodeHealthRow
	if err := db.Model(&Node{}).
		Select("delay_status", "delay_time").
		Where("source_id = ?", airportID).
		Find(&rows).Error; err != nil {
		return 0, 0, 0, err
	}
	total = len(rows)
	for _, r := range rows {
		status := strings.TrimSpace(r.DelayStatus)
		if status == "success" && r.DelayTime > 0 {
			alive++
		} else if status == "" || status == "untested" {
			untested++
		}
	}
	return total, alive, untested, nil
}

// GetAirportNodesHealthCounts 从数据库统计指定机场当前节点总数、存活数与未测数。
func GetAirportNodesHealthCounts(airportID int) (total, alive, untested int, err error) {
	return countAirportNodesHealthFromDB(database.DB, airportID)
}

func isExplicitSubscriptionAuthOrGoneError(errMsg string) bool {
	upper := strings.ToUpper(strings.TrimSpace(errMsg))
	if upper == "" {
		return false
	}
	for _, token := range []string{"HTTP 401", "HTTP 403", "HTTP 404", "HTTP 410"} {
		for offset := 0; offset < len(upper); {
			idx := strings.Index(upper[offset:], token)
			if idx < 0 {
				break
			}
			end := offset + idx + len(token)
			if end == len(upper) || upper[end] < '0' || upper[end] > '9' {
				return true
			}
			offset = end
		}
	}
	return false
}

// IsAirportDistributable 判断指定机场是否允许参与订阅下发。
// 手动节点（airportID <= 0）始终允许；已禁用或处于熔断保护中的机场返回 false。
func IsAirportDistributable(airportID int) bool {
	if airportID <= 0 {
		return true
	}
	if cached, ok := airportCache.Get(airportID); ok {
		return cached.Enabled && !cached.CircuitBroken
	}
	if database.DB == nil {
		return true
	}
	var airport Airport
	if err := database.DB.Where("id = ?", airportID).First(&airport).Error; err != nil {
		return true
	}
	airportCache.Set(airport.ID, airport)
	return airport.Enabled && !airport.CircuitBroken
}

// TripAirportCircuitOnPullError 上游订阅拉取失败时立即触发机场熔断（不修改 Enabled，保留后台自动重拉探测）。
func TripAirportCircuitOnPullError(airportID int, errMsg string) error {
	if airportID <= 0 || database.DB == nil {
		return nil
	}
	var existing Airport
	if err := database.DB.Where("id = ?", airportID).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}

	shortErr := formatShortCircuitError(errMsg)
	reason := "上游订阅拉取失败"
	if shortErr != "" {
		reason = "上游订阅拉取失败: " + shortErr
	}
	now := time.Now()
	updates := map[string]any{
		"last_pull_status":  "error",
		"last_pull_error":   shortErr,
		"circuit_broken":    true,
		"circuit_reason":    reason,
		"circuit_broken_at": &now,
	}
	if err := database.DB.Model(&Airport{}).Where("id = ?", airportID).Updates(updates).Error; err != nil {
		return err
	}

	var refreshed Airport
	if err := database.DB.Where("id = ?", airportID).First(&refreshed).Error; err == nil {
		airportCache.Set(refreshed.ID, refreshed)
	}
	cache.BumpSubscriptionRenderVersion()
	utils.Warn("机场 [%s](ID=%d) 触发自动熔断：%s", existing.Name, airportID, reason)
	return nil
}

// RecordAirportPullErrorAndEvaluate 上游订阅拉取失败时记录错误并评估是否需要执行节点连通性复核：
// - 若库内无节点 (total == 0) 或全部节点均已测失败 (alive == 0 && untested == 0)，立即触发熔断并返回 needConnectivityCheck=false；
// - 若存在存活或未测节点，仅写入 last_pull_status="error" 与 last_pull_error，保留既有 circuit_broken 状态，返回 needConnectivityCheck=true。
func RecordAirportPullErrorAndEvaluate(airportID int, errMsg string) (needConnectivityCheck bool, err error) {
	if airportID <= 0 || database.DB == nil {
		return false, nil
	}
	var existing Airport
	if err := database.DB.Where("id = ?", airportID).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}

	total, alive, untested, err := countAirportNodesHealthFromDB(database.DB, airportID)
	if err != nil {
		return false, err
	}
	if total == 0 || (total > 0 && alive == 0 && untested == 0) {
		return false, TripAirportCircuitOnPullError(airportID, errMsg)
	}

	shortErr := formatShortCircuitError(errMsg)
	updates := map[string]any{
		"last_pull_status": "error",
		"last_pull_error":  shortErr,
	}
	if err := database.DB.Model(&Airport{}).Where("id = ?", airportID).Updates(updates).Error; err != nil {
		return false, err
	}

	var refreshed Airport
	if err := database.DB.Where("id = ?", airportID).First(&refreshed).Error; err == nil {
		airportCache.Set(refreshed.ID, refreshed)
	}
	utils.Warn("机场 [%s](ID=%d) 上游订阅拉取失败（节点 total=%d, alive=%d, untested=%d），暂保留当前熔断状态并待连通性复核：%s",
		existing.Name, airportID, total, alive, untested, shortErr)
	return true, nil
}

// FinalizeAirportPullErrorWithoutProbe 当拉取失败后的节点连通性复核未能完成（如远端探针 Fail-Safe 或中止）时执行兜底判定：
// 仅当错误为明确的鉴权/失效响应 (HTTP 401/403/404/410) 或库内已无存活节点 (alive == 0) 时触发熔断；
// 否则（仍有存活节点且为超时/5xx/网络/代理等错误）保持当前熔断状态不变，避免误杀健康节点。
func FinalizeAirportPullErrorWithoutProbe(airportID int, errMsg string) error {
	if airportID <= 0 || database.DB == nil {
		return nil
	}
	if isExplicitSubscriptionAuthOrGoneError(errMsg) {
		return TripAirportCircuitOnPullError(airportID, errMsg)
	}
	_, alive, _, err := countAirportNodesHealthFromDB(database.DB, airportID)
	if err != nil {
		return err
	}
	if alive == 0 {
		return TripAirportCircuitOnPullError(airportID, errMsg)
	}

	var existing Airport
	if err := database.DB.Where("id = ?", airportID).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	shortErr := formatShortCircuitError(errMsg)
	if existing.LastPullStatus != "error" || existing.LastPullError != shortErr {
		updates := map[string]any{
			"last_pull_status": "error",
			"last_pull_error":  shortErr,
		}
		if err := database.DB.Model(&Airport{}).Where("id = ?", airportID).Updates(updates).Error; err != nil {
			return err
		}
		var refreshed Airport
		if err := database.DB.Where("id = ?", airportID).First(&refreshed).Error; err == nil {
			airportCache.Set(refreshed.ID, refreshed)
		}
	}
	utils.Warn("机场 [%s](ID=%d) 连通性复核未完成，库内仍有 %d 个存活节点且非 401/403/404/410 错误，保持未熔断：%s",
		existing.Name, airportID, alive, shortErr)
	return nil
}

// RecordAirportPullSuccessAndEvaluate 上游订阅拉取成功后记录成功状态并评估节点健康以决定保持/触发/解除熔断。
// waitForPostDetect 表示紧随其后将执行“更新后检测”，此时若 alive==0 则暂保持熔断交由检测结果决定，避免未测死节点漏发。
func RecordAirportPullSuccessAndEvaluate(airportID int, waitForPostDetect bool) error {
	if airportID <= 0 || database.DB == nil {
		return nil
	}
	var existing Airport
	if err := database.DB.Where("id = ?", airportID).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}

	total, alive, untested, err := countAirportNodesHealthFromDB(database.DB, airportID)
	if err != nil {
		return err
	}

	now := time.Now()
	nextBroken := existing.CircuitBroken
	nextReason := existing.CircuitReason
	nextBrokenAt := existing.CircuitBrokenAt

	switch {
	case total == 0:
		nextBroken = true
		nextReason = "上游订阅无可用节点 (0 节点)"
		if !existing.CircuitBroken || existing.CircuitBrokenAt == nil {
			nextBrokenAt = &now
		}
	case total > 0 && alive == 0 && untested == 0:
		nextBroken = true
		nextReason = fmt.Sprintf("全节点不可用 (0/%d 连通)", total)
		if !existing.CircuitBroken || existing.CircuitBrokenAt == nil {
			nextBrokenAt = &now
		}
	case existing.CircuitBroken:
		if alive > 0 || (!waitForPostDetect && untested > 0) {
			nextBroken = false
			nextReason = ""
			nextBrokenAt = nil
		}
	}

	updates := map[string]any{
		"last_pull_status":  "success",
		"last_pull_error":   "",
		"circuit_broken":    nextBroken,
		"circuit_reason":    nextReason,
		"circuit_broken_at": nextBrokenAt,
	}
	if err := database.DB.Model(&Airport{}).Where("id = ?", airportID).Updates(updates).Error; err != nil {
		return err
	}

	var refreshed Airport
	if err := database.DB.Where("id = ?", airportID).First(&refreshed).Error; err == nil {
		airportCache.Set(refreshed.ID, refreshed)
	}
	if existing.CircuitBroken != nextBroken {
		cache.BumpSubscriptionRenderVersion()
		if nextBroken {
			utils.Warn("机场 [%s](ID=%d) 拉取后触发自动熔断：%s", existing.Name, airportID, nextReason)
		} else {
			utils.Info("机场 [%s](ID=%d) 拉取恢复正常，已自动解除熔断", existing.Name, airportID)
		}
	}
	return nil
}

// EvaluateAirportsCircuitHealth 按最新节点连通结果评估一批机场的熔断/自愈状态（绝不修改 Enabled）。
func EvaluateAirportsCircuitHealth(airportIDs []int) error {
	if database.DB == nil || len(airportIDs) == 0 {
		return nil
	}
	seen := make(map[int]struct{}, len(airportIDs))
	anyChanged := false
	for _, airportID := range airportIDs {
		if airportID <= 0 {
			continue
		}
		if _, ok := seen[airportID]; ok {
			continue
		}
		seen[airportID] = struct{}{}

		var existing Airport
		if err := database.DB.Where("id = ?", airportID).First(&existing).Error; err != nil {
			continue
		}
		total, alive, untested, err := countAirportNodesHealthFromDB(database.DB, airportID)
		if err != nil {
			continue
		}

		now := time.Now()
		if total > 0 && alive == 0 && untested == 0 {
			reason := fmt.Sprintf("全节点不可用 (0/%d 连通)", total)
			if existing.LastPullStatus == "error" && existing.LastPullError != "" {
				reason = fmt.Sprintf("上游订阅拉取失败且全节点不可用 (0/%d 连通): %s", total, existing.LastPullError)
			}
			brokenAt := existing.CircuitBrokenAt
			if !existing.CircuitBroken || brokenAt == nil {
				brokenAt = &now
			}
			if !existing.CircuitBroken || existing.CircuitReason != reason {
				updates := map[string]any{
					"circuit_broken":    true,
					"circuit_reason":    reason,
					"circuit_broken_at": brokenAt,
				}
				if err := database.DB.Model(&Airport{}).Where("id = ?", airportID).Updates(updates).Error; err != nil {
					return err
				}
				var refreshed Airport
				if err := database.DB.Where("id = ?", airportID).First(&refreshed).Error; err == nil {
					airportCache.Set(refreshed.ID, refreshed)
				}
				if !existing.CircuitBroken {
					utils.Warn("机场 [%s](ID=%d) 节点全部不可用，触发自动熔断：%s", existing.Name, airportID, reason)
				}
				anyChanged = true
			}
			continue
		}

		if existing.CircuitBroken && existing.LastPullStatus != "error" && alive > 0 {
			updates := map[string]any{
				"circuit_broken":    false,
				"circuit_reason":    "",
				"circuit_broken_at": nil,
			}
			if err := database.DB.Model(&Airport{}).Where("id = ?", airportID).Updates(updates).Error; err != nil {
				return err
			}
			var refreshed Airport
			if err := database.DB.Where("id = ?", airportID).First(&refreshed).Error; err == nil {
				airportCache.Set(refreshed.ID, refreshed)
			}
			utils.Info("机场 [%s](ID=%d) 检测到 %d/%d 节点恢复连通，已自动解除熔断", existing.Name, airportID, alive, total)
			anyChanged = true
		}
	}
	if anyChanged {
		cache.BumpSubscriptionRenderVersion()
	}
	return nil
}

// ResetAirportCircuit 管理员手动解除指定机场的熔断保护状态，返回最新机场记录。
func ResetAirportCircuit(airportID int) (*Airport, error) {
	if airportID <= 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if database.DB == nil {
		return nil, errors.New("database not initialized")
	}
	var existing Airport
	if err := database.DB.Where("id = ?", airportID).First(&existing).Error; err != nil {
		return nil, err
	}
	updates := map[string]any{
		"circuit_broken":    false,
		"circuit_reason":    "",
		"circuit_broken_at": nil,
	}
	if err := database.DB.Model(&Airport{}).Where("id = ?", airportID).Updates(updates).Error; err != nil {
		return nil, err
	}
	var refreshed Airport
	if err := database.DB.Where("id = ?", airportID).First(&refreshed).Error; err != nil {
		return nil, err
	}
	airportCache.Set(refreshed.ID, refreshed)
	cache.BumpSubscriptionRenderVersion()
	utils.Info("管理员手动解除机场 [%s](ID=%d) 熔断状态", refreshed.Name, airportID)
	return &refreshed, nil
}
