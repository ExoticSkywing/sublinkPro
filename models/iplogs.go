package models

import (
	"strconv"
	"strings"
	"sublink/cache"
	"sublink/database"
	"sublink/utils"

	"gorm.io/gorm"
)

type SubLogs struct {
	ID            int
	IP            string
	Date          string
	Addr          string
	Count         int
	SubcriptionID int
	ShareID       int // 关联的分享ID，用于区分不同分享入口
	UA            string
	Client        string
	DecoyRuleID   int    `gorm:"column:decoy_rule_id;default:0" json:"decoyRuleId"`
	DecoyLabel    string `gorm:"column:decoy_label;size:255;default:''" json:"decoyLabel"`
}

// subLogsCache 使用新的泛型缓存
var subLogsCache *cache.MapCache[int, SubLogs]

func init() {
	subLogsCache = cache.NewMapCache(func(sl SubLogs) int { return sl.ID })
	subLogsCache.AddIndex("subcriptionID", func(sl SubLogs) string { return strconv.Itoa(sl.SubcriptionID) })
	subLogsCache.AddIndex("shareID", func(sl SubLogs) string { return strconv.Itoa(sl.ShareID) })
}

// InitSubLogsCache 初始化订阅日志缓存
func InitSubLogsCache() error {
	utils.Info("开始加载订阅日志到缓存")
	var sublogs []SubLogs
	if err := database.DB.Find(&sublogs).Error; err != nil {
		return err
	}

	subLogsCache.LoadAll(sublogs)
	utils.Info("订阅日志缓存初始化完成，共加载 %d 条记录", subLogsCache.Count())

	cache.Manager.Register("sublogs", subLogsCache)
	return nil
}

// Add 添加IP (Write-Through)
func (iplog *SubLogs) Add() error {
	err := database.DB.Create(iplog).Error
	if err != nil {
		return err
	}
	subLogsCache.Set(iplog.ID, *iplog)
	return nil
}

// Find 查找IP
func (iplog *SubLogs) Find(id int) error {
	// 先从缓存查找
	logs := subLogsCache.GetByIndex("subcriptionID", strconv.Itoa(id))
	for _, l := range logs {
		if l.IP == iplog.IP {
			*iplog = l
			return nil
		}
	}
	return database.DB.Where("ip = ? and subcription_id  = ?", iplog.IP, id).First(iplog).Error
}

// FindByShare 根据IP、订阅ID和分享ID精确查找
func (iplog *SubLogs) FindByShare(subcriptionID, shareID int) error {
	// 先从缓存查找
	if shareID > 0 {
		logs := subLogsCache.GetByIndex("shareID", strconv.Itoa(shareID))
		for _, l := range logs {
			if l.IP == iplog.IP && l.SubcriptionID == subcriptionID {
				*iplog = l
				return nil
			}
		}
		return database.DB.Where("ip = ? and subcription_id = ? and share_id = ?", iplog.IP, subcriptionID, shareID).First(iplog).Error
	}
	// 如果没有shareID，回退到订阅级别
	return iplog.Find(subcriptionID)
}

// Update 更新IP (Write-Through，使用显式 map 以确保 decoy_rule_id=0 / decoy_label="" 等零值能正确落库)
func (iplog *SubLogs) Update() error {
	updates := map[string]any{
		"ip":             iplog.IP,
		"date":           iplog.Date,
		"addr":           iplog.Addr,
		"count":          iplog.Count,
		"subcription_id": iplog.SubcriptionID,
		"share_id":       iplog.ShareID,
		"ua":             iplog.UA,
		"client":         iplog.Client,
		"decoy_rule_id":  iplog.DecoyRuleID,
		"decoy_label":    iplog.DecoyLabel,
	}

	var query *gorm.DB
	if iplog.ID > 0 {
		query = database.DB.Model(&SubLogs{}).Where("id = ?", iplog.ID)
	} else {
		query = database.DB.Model(&SubLogs{}).Where("ip = ? AND subcription_id = ? AND share_id = ?", iplog.IP, iplog.SubcriptionID, iplog.ShareID)
	}
	if err := query.Updates(updates).Error; err != nil {
		return err
	}

	// 从DB读取更新后的数据同步缓存
	var updated SubLogs
	if iplog.ID > 0 {
		if err := database.DB.First(&updated, iplog.ID).Error; err == nil {
			*iplog = updated
			subLogsCache.Set(updated.ID, updated)
		}
	} else {
		if err := database.DB.Where("ip = ? AND subcription_id = ? AND share_id = ?", iplog.IP, iplog.SubcriptionID, iplog.ShareID).First(&updated).Error; err == nil {
			*iplog = updated
			subLogsCache.Set(updated.ID, updated)
		}
	}
	return nil
}

// FindSubLog 查找指定订阅/分享与 IP 对应的访问日志（不修改原对象）。
func FindSubLog(subcriptionID, shareID int, ip string) (*SubLogs, bool) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil, false
	}
	if shareID > 0 {
		logs := subLogsCache.GetByIndex("shareID", strconv.Itoa(shareID))
		for _, l := range logs {
			if l.IP == ip && (subcriptionID <= 0 || l.SubcriptionID == subcriptionID) {
				found := l
				return &found, true
			}
		}
		if database.DB != nil {
			var found SubLogs
			q := database.DB.Where("ip = ? AND share_id = ?", ip, shareID)
			if subcriptionID > 0 {
				q = q.Where("subcription_id = ?", subcriptionID)
			}
			if err := q.First(&found).Error; err == nil {
				return &found, true
			}
		}
		return nil, false
	}
	if subcriptionID > 0 {
		logs := subLogsCache.GetByIndex("subcriptionID", strconv.Itoa(subcriptionID))
		for _, l := range logs {
			if l.IP == ip {
				found := l
				return &found, true
			}
		}
		if database.DB != nil {
			var found SubLogs
			if err := database.DB.Where("ip = ? AND subcription_id = ?", ip, subcriptionID).Order("id DESC").First(&found).Error; err == nil {
				return &found, true
			}
		}
		return nil, false
	}
	for _, l := range subLogsCache.GetAll() {
		if l.IP == ip {
			found := l
			return &found, true
		}
	}
	if database.DB != nil {
		var found SubLogs
		if err := database.DB.Where("ip = ?", ip).Order("id DESC").First(&found).Error; err == nil {
			return &found, true
		}
	}
	return nil, false
}

// GetSubLogCount 获取指定订阅/分享下某 IP 的历史累计拉取次数（无记录返回 0）。
func GetSubLogCount(subcriptionID, shareID int, ip string) int {
	if log, ok := FindSubLog(subcriptionID, shareID, ip); ok {
		return log.Count
	}
	return 0
}

// ClearSubLogsDecoy 清理指定 IP（及作用域/规则集合）对应访问日志上的诱饵标记并同步缓存。
func ClearSubLogsDecoy(ip string, subscriptionID, shareID int, ruleIDs []int) error {
	ip = strings.TrimSpace(ip)
	if ip == "" || database.DB == nil {
		return nil
	}
	query := database.DB.Model(&SubLogs{}).Where("ip = ?", ip)
	if shareID > 0 {
		query = query.Where("share_id = ?", shareID)
	} else if subscriptionID > 0 {
		query = query.Where("subcription_id = ?", subscriptionID)
	}
	if len(ruleIDs) > 0 {
		query = query.Where("decoy_rule_id IN ?", ruleIDs)
	}

	var matched []SubLogs
	if err := query.Find(&matched).Error; err != nil {
		return err
	}
	if len(matched) == 0 {
		return nil
	}
	ids := make([]int, 0, len(matched))
	for _, m := range matched {
		ids = append(ids, m.ID)
	}
	if err := database.DB.Model(&SubLogs{}).Where("id IN ?", ids).Updates(map[string]any{
		"decoy_rule_id": 0,
		"decoy_label":   "",
	}).Error; err != nil {
		return err
	}
	for _, m := range matched {
		m.DecoyRuleID = 0
		m.DecoyLabel = ""
		subLogsCache.Set(m.ID, m)
	}
	return nil
}

// List 获取IP列表
func (iplog *SubLogs) List() ([]SubLogs, error) {
	return subLogsCache.GetAll(), nil
}

// GetBySubcriptionID 根据订阅ID获取日志列表
func GetSubLogsBySubcriptionID(subcriptionID int) []SubLogs {
	return subLogsCache.GetByIndex("subcriptionID", strconv.Itoa(subcriptionID))
}

// GetSubLogsByShareID 根据分享ID获取日志列表
func GetSubLogsByShareID(shareID int) []SubLogs {
	return subLogsCache.GetByIndex("shareID", strconv.Itoa(shareID))
}

// Del 删除IP (Write-Through)
func (iplog *SubLogs) Del() error {
	err := database.DB.Delete(iplog).Error
	if err != nil {
		return err
	}
	subLogsCache.Delete(iplog.ID)
	return nil
}
