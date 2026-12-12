package models

import (
	"errors"
	"sort"
	"sublink/cache"
	"sublink/database"
	"sublink/utils"
	"time"
)

type Script struct {
	ID             int        `json:"id" gorm:"primaryKey"`
	Name           string     `json:"name" gorm:"not null"`
	Version        string     `json:"version" gorm:"default:0.0.0"`
	Content        string     `json:"content" gorm:"not null"`
	SourceURL      string     `json:"source_url" gorm:"type:text;default:''"`
	UseProxy       bool       `json:"use_proxy" gorm:"not null;default:false"`
	ProxyLink      string     `json:"proxy_link" gorm:"type:text;default:''"`
	LastSyncAt     *time.Time `json:"last_sync_at"`
	LastSyncStatus string     `json:"last_sync_status" gorm:"size:32;default:''"`
	LastSyncError  string     `json:"last_sync_error" gorm:"type:text;default:''"`
	CreatedAt      time.Time  `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt      time.Time  `json:"updated_at" gorm:"autoUpdateTime"`
}

// scriptCache 使用新的泛型缓存
var scriptCache *cache.MapCache[int, Script]

func init() {
	scriptCache = cache.NewMapCache(func(s Script) int { return s.ID })
	scriptCache.AddIndex("name", func(s Script) string { return s.Name })
}

// InitScriptCache 初始化脚本缓存
func InitScriptCache() error {
	utils.Info("开始加载脚本到缓存")
	var scripts []Script
	if err := database.DB.Find(&scripts).Error; err != nil {
		return err
	}

	scriptCache.LoadAll(scripts)
	utils.Info("脚本缓存初始化完成，共加载 %d 个脚本", scriptCache.Count())

	cache.Manager.Register("script", scriptCache)
	return nil
}

// Add 添加脚本 (Write-Through)
func (s *Script) Add() error {
	if s.LastSyncAt != nil && s.LastSyncAt.IsZero() {
		s.LastSyncAt = nil
	}
	err := database.DB.Create(s).Error
	if err != nil {
		return err
	}
	scriptCache.Set(s.ID, *s)
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// Update 更新脚本 (Write-Through，显式写入远程同步字段以支持清空)
func (s *Script) Update() error {
	if s == nil || s.ID <= 0 {
		return errors.New("无效的脚本 ID")
	}
	if s.LastSyncAt != nil && s.LastSyncAt.IsZero() {
		s.LastSyncAt = nil
	}
	updates := map[string]any{
		"name":             s.Name,
		"version":          s.Version,
		"content":          s.Content,
		"source_url":       s.SourceURL,
		"use_proxy":        s.UseProxy,
		"proxy_link":       s.ProxyLink,
		"last_sync_at":     s.LastSyncAt,
		"last_sync_status": s.LastSyncStatus,
		"last_sync_error":  s.LastSyncError,
		"updated_at":       time.Now(),
	}
	err := database.DB.Model(&Script{}).Where("id = ?", s.ID).Updates(updates).Error
	if err != nil {
		return err
	}
	// 从DB读取完整数据后更新缓存
	var updated Script
	if err := database.DB.First(&updated, s.ID).Error; err == nil {
		scriptCache.Set(s.ID, updated)
		*s = updated
	}
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// UpdateSyncResult 更新脚本远程同步状态（成功时同时覆盖 content 并失效渲染缓存；失败时保留旧 content）。
func (s *Script) UpdateSyncResult(content string, updateContent bool, syncAt time.Time, status string, syncErr string) error {
	if s == nil || s.ID <= 0 {
		return errors.New("无效的脚本 ID")
	}
	syncTime := syncAt
	updates := map[string]any{
		"last_sync_at":     &syncTime,
		"last_sync_status": status,
		"last_sync_error":  syncErr,
		"updated_at":       time.Now(),
	}
	if updateContent {
		updates["content"] = content
	}
	if err := database.DB.Model(&Script{}).Where("id = ?", s.ID).Updates(updates).Error; err != nil {
		return err
	}
	var updated Script
	if err := database.DB.First(&updated, s.ID).Error; err == nil {
		scriptCache.Set(s.ID, updated)
		*s = updated
	}
	if updateContent {
		cache.BumpSubscriptionRenderVersion()
	}
	return nil
}

// Del 删除脚本 (Write-Through)
func (s *Script) Del() error {
	err := database.DB.Delete(s).Error
	if err != nil {
		return err
	}
	scriptCache.Delete(s.ID)
	cache.BumpSubscriptionRenderVersion()
	return nil
}

// List 获取脚本列表
func (s *Script) List() ([]Script, error) {
	scripts := scriptCache.GetAllSorted(func(a, b Script) bool {
		return a.ID < b.ID
	})
	return scripts, nil
}

// ListPaginated 分页获取脚本列表
func (s *Script) ListPaginated(page, pageSize int) ([]Script, int64, error) {
	allScripts := scriptCache.GetAllSorted(func(a, b Script) bool {
		return a.ID < b.ID
	})
	total := int64(len(allScripts))

	if page <= 0 || pageSize <= 0 {
		return allScripts, total, nil
	}

	offset := (page - 1) * pageSize
	if offset >= len(allScripts) {
		return []Script{}, total, nil
	}

	end := offset + pageSize
	if end > len(allScripts) {
		end = len(allScripts)
	}

	return allScripts[offset:end], total, nil
}

// CheckNameVersion 检查名称和版本是否重复
func (s *Script) CheckNameVersion() bool {
	// 使用缓存查询
	scripts := scriptCache.GetByIndex("name", s.Name)
	for _, script := range scripts {
		if script.Version == s.Version && script.ID != s.ID {
			return true
		}
	}
	return false
}

// GetScriptByID 根据ID获取脚本
func GetScriptByID(id int) (*Script, error) {
	if script, ok := scriptCache.Get(id); ok {
		return &script, nil
	}
	var script Script
	if err := database.DB.First(&script, id).Error; err != nil {
		return nil, err
	}
	scriptCache.Set(script.ID, script)
	return &script, nil
}

// Ensure sort is used
var _ = sort.Slice
