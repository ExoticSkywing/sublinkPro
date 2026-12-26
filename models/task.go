package models

import (
	"encoding/json"
	"fmt"
	"sort"
	"sublink/cache"
	"sublink/database"
	"sublink/utils"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TaskStatus 任务状态
type TaskStatus string

const (
	TaskStatusPending   TaskStatus = "pending"   // 等待执行
	TaskStatusRunning   TaskStatus = "running"   // 正在执行
	TaskStatusCompleted TaskStatus = "completed" // 已完成
	TaskStatusCancelled TaskStatus = "cancelled" // 已取消
	TaskStatusError     TaskStatus = "error"     // 执行错误
)

// TaskType 任务类型
type TaskType string

const (
	TaskTypeSpeedTest         TaskType = "speed_test"   // 节点测速
	TaskTypeSubUpdate         TaskType = "sub_update"   // 订阅更新
	TaskTypeTagRule           TaskType = "tag_rule"     // 标签规则
	TaskTypeDatabaseMigration TaskType = "db_migration" // 数据库迁移
)

// TaskTrigger 任务触发方式
type TaskTrigger string

const (
	TaskTriggerManual        TaskTrigger = "manual"         // 手动触发
	TaskTriggerScheduled     TaskTrigger = "scheduled"      // 定时触发
	TaskTriggerAirportUpdate TaskTrigger = "airport_update" // 机场更新后触发
)

// Task 任务模型
type Task struct {
	ID          string      `gorm:"primaryKey;size:64" json:"id"`
	Type        TaskType    `gorm:"size:32;index" json:"type"`
	Name        string      `gorm:"size:128" json:"name"`
	Status      TaskStatus  `gorm:"size:20;index" json:"status"`
	Trigger     TaskTrigger `gorm:"size:20;index" json:"trigger"`
	Progress    int         `json:"progress"`                    // 当前进度
	Total       int         `json:"total"`                       // 总数
	CurrentItem string      `gorm:"size:256" json:"currentItem"` // 当前处理项
	Message     string      `gorm:"size:512" json:"message"`     // 状态消息
	Result      string      `gorm:"type:text" json:"result"`     // JSON 格式的结果数据
	StartedAt   *time.Time  `json:"startedAt"`
	CompletedAt *time.Time  `json:"completedAt"`
	CreatedAt   time.Time   `gorm:"autoCreateTime;index" json:"createdAt"`
	UpdatedAt   time.Time   `gorm:"autoUpdateTime" json:"updatedAt"`
}

// TaskFilter 任务过滤条件
type TaskFilter struct {
	Status  string // 状态过滤
	Type    string // 类型过滤
	Trigger string // 触发方式过滤
}

// taskCache 全量缓存数据库任务及运行期间写入的任务，随数据库删除同步移除。
var taskCache *cache.MapCache[string, Task]

// taskCacheInitialized / taskCacheInitializedDB 记录已完成全量加载的任务缓存与对应 DB 实例，
// 在当前 DB 一致时直接走内存查询避免 SQLite 临时 B-tree 排序；切换 DB 且未重新 InitTaskCache 时安全回退查库。
var (
	taskCacheInitialized   atomic.Pointer[cache.MapCache[string, Task]]
	taskCacheInitializedDB atomic.Pointer[gorm.DB]
)

func isTaskCacheInitialized(currentCache *cache.MapCache[string, Task]) bool {
	if currentCache == nil || taskCacheInitialized.Load() != currentCache {
		return false
	}
	initDB := taskCacheInitializedDB.Load()
	return initDB != nil && initDB == database.DB
}

// 串行化持久化与缓存修改，避免清理后并发更新将已删除任务重新写回缓存。
var taskCacheMu sync.Mutex

func init() {
	taskCache = cache.NewMapCache(func(t Task) string { return t.ID })
	taskCache.AddIndex("status", func(t Task) string { return string(t.Status) })
	taskCache.AddIndex("type", func(t Task) string { return string(t.Type) })
	taskCache.AddIndex("trigger", func(t Task) string { return string(t.Trigger) })
}

// InitTaskCache 初始化任务缓存
func InitTaskCache() error {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	utils.Info("开始加载任务到缓存")
	var tasks []Task
	if err := database.DB.Find(&tasks).Error; err != nil {
		return err
	}

	taskCache.LoadAll(tasks)
	taskCacheInitializedDB.Store(database.DB)
	taskCacheInitialized.Store(taskCache)
	utils.Info("任务缓存初始化完成，共加载 %d 个任务", taskCache.Count())

	cache.Manager.Register("task", taskCache)
	return nil
}

// GenerateTaskID 生成任务ID
// 格式: {type}_{timestamp}_{random}
func GenerateTaskID(taskType TaskType) string {
	timestamp := time.Now().UnixNano()
	random := fmt.Sprintf("%06d", time.Now().Nanosecond()%1000000)
	return fmt.Sprintf("%s_%d_%s", taskType, timestamp, random)
}

// Create 创建任务 (Write-Through)
func (t *Task) Create() error {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	if t.ID == "" {
		t.ID = GenerateTaskID(t.Type)
	}
	if t.Status == "" {
		t.Status = TaskStatusPending
	}
	err := database.DB.Create(t).Error
	if err != nil {
		return err
	}
	taskCache.Set(t.ID, *t)
	return nil
}

// Update 更新任务 (Write-Through)
// 明确指定需要更新的字段以确保 Status 等字段能正确更新
func (t *Task) Update() error {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	result := database.DB.Model(t).Select(
		"Status", "Progress", "Total", "CurrentItem", "Message", "Result", "CompletedAt", "UpdatedAt",
	).Updates(t)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return nil
	}
	if cached, ok := taskCache.Get(t.ID); ok {
		cached.Status = t.Status
		cached.Progress = t.Progress
		cached.Total = t.Total
		cached.CurrentItem = t.CurrentItem
		cached.Message = t.Message
		cached.Result = t.Result
		cached.CompletedAt = t.CompletedAt
		cached.UpdatedAt = t.UpdatedAt
		taskCache.Set(t.ID, cached)
	} else {
		taskCache.Set(t.ID, *t)
	}
	return nil
}

// SyncFinalStatus 同步任务最终状态到数据库
// 仅在任务结束时调用（完成/失败/取消），一次性同步所有终态字段
// 包括：Status, Progress, Total, CurrentItem, Message, Result, CompletedAt
func (t *Task) SyncFinalStatus() error {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	result := database.DB.Model(t).Select(
		"Status", "Progress", "Total", "CurrentItem", "Message", "Result", "CompletedAt", "UpdatedAt",
	).Updates(t)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return nil
	}
	if cached, ok := taskCache.Get(t.ID); ok {
		cached.Status = t.Status
		cached.Progress = t.Progress
		cached.Total = t.Total
		cached.CurrentItem = t.CurrentItem
		cached.Message = t.Message
		cached.Result = t.Result
		cached.CompletedAt = t.CompletedAt
		cached.UpdatedAt = t.UpdatedAt
		taskCache.Set(t.ID, cached)
	} else {
		taskCache.Set(t.ID, *t)
	}
	return nil
}

// UpdateStatus 更新任务状态
func (t *Task) UpdateStatus(status TaskStatus, message string) error {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	t.Status = status
	t.Message = message
	if status == TaskStatusCompleted || status == TaskStatusCancelled || status == TaskStatusError {
		t.CompletedAt = new(time.Now())
	}
	result := database.DB.Model(t).Select("Status", "Message", "CompletedAt", "UpdatedAt").Updates(t)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return nil
	}
	if cached, ok := taskCache.Get(t.ID); ok {
		cached.Status = t.Status
		cached.Message = t.Message
		cached.CompletedAt = t.CompletedAt
		cached.UpdatedAt = t.UpdatedAt
		taskCache.Set(t.ID, cached)
	} else {
		taskCache.Set(t.ID, *t)
	}
	return nil
}

// SetResult 设置任务结果
func (t *Task) SetResult(result any) error {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return err
	}
	t.Result = string(resultJSON)
	res := database.DB.Model(t).Select("Result", "UpdatedAt").Updates(t)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		if cached, ok := taskCache.Get(t.ID); ok {
			cached.Result = t.Result
			cached.UpdatedAt = t.UpdatedAt
			taskCache.Set(t.ID, cached)
		}
	}
	return nil
}

// GetByID 根据ID获取任务
func (t *Task) GetByID(id string) error {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	if cached, ok := taskCache.Get(id); ok {
		*t = cached
		return nil
	}
	return database.DB.Where("id = ?", id).First(t).Error
}

// ListTasks 获取任务列表（缓存已初始化时直接走内存索引过滤与排序，避免 SQLite 临时 B-tree 扫描）
func ListTasks(filter TaskFilter, page, pageSize int) ([]Task, int64, error) {
	currentCache := taskCache
	if isTaskCacheInitialized(currentCache) {
		var candidates []Task
		switch {
		case filter.Status != "" && currentCache.HasIndex("status"):
			candidates = currentCache.GetByIndex("status", filter.Status)
		case filter.Type != "" && currentCache.HasIndex("type"):
			candidates = currentCache.GetByIndex("type", filter.Type)
		case filter.Trigger != "" && currentCache.HasIndex("trigger"):
			candidates = currentCache.GetByIndex("trigger", filter.Trigger)
		default:
			candidates = currentCache.GetAll()
		}

		matched := make([]Task, 0, len(candidates))
		for _, task := range candidates {
			if filter.Status != "" && string(task.Status) != filter.Status {
				continue
			}
			if filter.Type != "" && string(task.Type) != filter.Type {
				continue
			}
			if filter.Trigger != "" && string(task.Trigger) != filter.Trigger {
				continue
			}
			matched = append(matched, task)
		}

		total := int64(len(matched))
		if len(matched) > 1 {
			sort.Slice(matched, func(i, j int) bool {
				if !matched[i].CreatedAt.Equal(matched[j].CreatedAt) {
					return matched[i].CreatedAt.After(matched[j].CreatedAt)
				}
				return matched[i].ID > matched[j].ID
			})
		}

		if pageSize <= 0 {
			return []Task{}, total, nil
		}
		if page < 1 {
			page = 1
		}
		offset := (page - 1) * pageSize
		if offset >= len(matched) {
			return []Task{}, total, nil
		}
		end := offset + pageSize
		if end > len(matched) {
			end = len(matched)
		}
		return matched[offset:end], total, nil
	}

	var tasks []Task
	var total int64

	query := database.DB.Model(&Task{})

	// 应用过滤条件
	if filter.Status != "" {
		query = query.Where(clause.Eq{Column: clause.Column{Name: "status"}, Value: filter.Status})
	}
	if filter.Type != "" {
		query = query.Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: filter.Type})
	}
	if filter.Trigger != "" {
		query = query.Where(clause.Eq{Column: clause.Column{Name: "trigger"}, Value: filter.Trigger})
	}

	// 获取总数
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	// 分页查询，按创建时间倒序
	offset := (page - 1) * pageSize
	if err := query.Order("created_at DESC").Offset(offset).Limit(pageSize).Find(&tasks).Error; err != nil {
		return nil, 0, err
	}

	return tasks, total, nil
}

// GetRunningTasks 获取运行中的任务
func GetRunningTasks() ([]Task, error) {
	currentCache := taskCache
	tasks := currentCache.GetByIndex("status", string(TaskStatusRunning))
	if len(tasks) > 0 {
		return tasks, nil
	}
	if isTaskCacheInitialized(currentCache) {
		return []Task{}, nil
	}
	// 缓存未初始化时，从数据库查询
	var dbTasks []Task
	if err := database.DB.Where("status = ?", TaskStatusRunning).Find(&dbTasks).Error; err != nil {
		return nil, err
	}
	return dbTasks, nil
}

// GetPendingTasks 获取等待中的任务
func GetPendingTasks() ([]Task, error) {
	currentCache := taskCache
	tasks := currentCache.GetByIndex("status", string(TaskStatusPending))
	if len(tasks) > 0 {
		return tasks, nil
	}
	if isTaskCacheInitialized(currentCache) {
		return []Task{}, nil
	}
	var dbTasks []Task
	if err := database.DB.Where("status = ?", TaskStatusPending).Find(&dbTasks).Error; err != nil {
		return nil, err
	}
	return dbTasks, nil
}

// CleanupOldTasks 清理旧任务
func CleanupOldTasks(before time.Time) (int64, error) {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	var ids []string
	var affected int64
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		query := tx.Model(&Task{}).Where("created_at < ? AND status IN ?", before, []TaskStatus{TaskStatusCompleted, TaskStatusCancelled, TaskStatusError})
		if err := query.Pluck("id", &ids).Error; err != nil {
			return err
		}
		result := query.Delete(&Task{})
		affected = result.RowsAffected
		return result.Error
	})
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		taskCache.Delete(id)
	}
	return affected, nil
}

// GetTaskStats 获取任务统计
func GetTaskStats() map[string]int64 {
	stats := make(map[string]int64, 5)
	for _, status := range []TaskStatus{TaskStatusPending, TaskStatusRunning, TaskStatusCompleted, TaskStatusCancelled, TaskStatusError} {
		stats[string(status)] = 0
	}

	currentCache := taskCache
	if isTaskCacheInitialized(currentCache) {
		for _, task := range currentCache.GetAll() {
			stats[string(task.Status)]++
		}
		return stats
	}

	// 缓存未初始化时从数据库获取统计
	var results []struct {
		Status TaskStatus
		Count  int64
	}
	database.DB.Model(&Task{}).Select("status, count(*) as count").Group("status").Scan(&results)

	for _, r := range results {
		stats[string(r.Status)] = r.Count
	}

	return stats
}

// MarkRunningTasksAsError 将所有运行中的任务标记为错误（用于服务重启时）
func MarkRunningTasksAsError() error {
	taskCacheMu.Lock()
	defer taskCacheMu.Unlock()
	if err := database.DB.Model(&Task{}).
		Where("status = ?", TaskStatusRunning).
		Updates(map[string]any{
			"status":  TaskStatusError,
			"message": "服务重启，任务被中断",
		}).Error; err != nil {
		return err
	}
	for _, task := range taskCache.GetByIndex("status", string(TaskStatusRunning)) {
		task.Status = TaskStatusError
		task.Message = "服务重启，任务被中断"
		taskCache.Set(task.ID, task)
	}
	return nil
}
