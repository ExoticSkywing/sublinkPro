package api

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sublink/database"
	"sublink/models"
	"sublink/utils"
	"time"

	"github.com/gin-gonic/gin"
)

func validateScriptSourceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || strings.TrimSpace(parsed.Host) == "" {
		return "", errors.New("远程同步地址必须为有效的 http:// 或 https:// URL")
	}
	return trimmed, nil
}

// ScriptAdd 添加脚本
func ScriptAdd(c *gin.Context) {
	var data models.Script
	if err := c.ShouldBindJSON(&data); err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	data.Name = strings.TrimSpace(data.Name)
	sourceURL, err := validateScriptSourceURL(data.SourceURL)
	if err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	data.SourceURL = sourceURL

	if data.Name == "" {
		utils.FailWithMsg(c, "名称和内容不能为空")
		return
	}
	if data.SourceURL != "" && strings.TrimSpace(data.Content) == "" {
		fetched, fetchErr := fetchRemoteContent(data.SourceURL, data.UseProxy, data.ProxyLink)
		if fetchErr != nil {
			utils.FailWithMsg(c, "拉取远程脚本失败: "+fetchErr.Error())
			return
		}
		if strings.TrimSpace(fetched) == "" {
			utils.FailWithMsg(c, "远程脚本内容为空")
			return
		}
		if synErr := utils.ValidateScriptSyntax(fetched); synErr != nil {
			utils.FailWithMsg(c, "远程脚本语法错误: "+synErr.Error())
			return
		}
		now := time.Now()
		data.Content = fetched
		data.LastSyncAt = &now
		data.LastSyncStatus = "success"
		data.LastSyncError = ""
	} else {
		if strings.TrimSpace(data.Content) == "" {
			utils.FailWithMsg(c, "名称和内容不能为空")
			return
		}
		if synErr := utils.ValidateScriptSyntax(data.Content); synErr != nil {
			utils.FailWithMsg(c, "脚本语法错误: "+synErr.Error())
			return
		}
	}
	if data.Version == "" {
		data.Version = "0.0.0"
	}

	if data.CheckNameVersion() {
		utils.FailWithMsg(c, "该名称和版本的脚本已存在")
		return
	}

	if err := data.Add(); err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	utils.OkDetailed(c, "添加成功", data)
}

// ScriptDel 删除脚本
func ScriptDel(c *gin.Context) {
	var data models.Script
	if err := c.ShouldBindJSON(&data); err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	if err := data.Del(); err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	utils.OkWithMsg(c, "删除成功")
}

func GetScriptUsage(c *gin.Context) {
	scriptIDStr := c.Query("id")
	if scriptIDStr == "" {
		utils.FailWithMsg(c, "脚本ID不能为空")
		return
	}

	scriptID, err := strconv.Atoi(scriptIDStr)
	if err != nil || scriptID <= 0 {
		utils.FailWithMsg(c, "脚本ID非法")
		return
	}

	var subScripts []models.SubcriptionScript
	if err := database.DB.Where("script_id = ?", scriptID).Find(&subScripts).Error; err != nil {
		utils.FailWithMsg(c, "获取脚本使用情况失败")
		return
	}

	if len(subScripts) == 0 {
		utils.OkWithData(c, gin.H{
			"subscriptions": []string{},
			"count":         0,
		})
		return
	}

	subIDs := make([]int, 0, len(subScripts))
	for _, subScript := range subScripts {
		subIDs = append(subIDs, subScript.SubcriptionID)
	}

	var subs []models.Subcription
	if err := database.DB.Where("id IN ?", subIDs).Find(&subs).Error; err != nil {
		utils.FailWithMsg(c, "获取脚本使用情况失败")
		return
	}

	usedBy := make([]string, 0, len(subs))
	for _, sub := range subs {
		usedBy = append(usedBy, sub.Name)
	}

	utils.OkWithData(c, gin.H{
		"subscriptions": usedBy,
		"count":         len(usedBy),
	})
}

// ScriptUpdate 更新脚本
func ScriptUpdate(c *gin.Context) {
	var data models.Script
	if err := c.ShouldBindJSON(&data); err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	if data.ID <= 0 {
		utils.FailWithMsg(c, "无效的脚本 ID")
		return
	}
	existing, err := models.GetScriptByID(data.ID)
	if err != nil {
		utils.FailWithMsg(c, "脚本不存在")
		return
	}

	data.Name = strings.TrimSpace(data.Name)
	if data.Name == "" {
		data.Name = existing.Name
	}
	if strings.TrimSpace(data.Version) == "" {
		data.Version = existing.Version
	}
	sourceURL, err := validateScriptSourceURL(data.SourceURL)
	if err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	data.SourceURL = sourceURL

	if strings.TrimSpace(data.Content) != "" {
		if synErr := utils.ValidateScriptSyntax(data.Content); synErr != nil {
			utils.FailWithMsg(c, "脚本语法错误: "+synErr.Error())
			return
		}
	} else {
		data.Content = existing.Content
	}

	if data.SourceURL == "" {
		data.LastSyncAt = nil
		data.LastSyncStatus = ""
		data.LastSyncError = ""
	} else {
		data.LastSyncAt = existing.LastSyncAt
		data.LastSyncStatus = existing.LastSyncStatus
		data.LastSyncError = existing.LastSyncError
	}

	if data.CheckNameVersion() {
		utils.FailWithMsg(c, "该名称和版本的脚本已存在")
		return
	}
	if err := data.Update(); err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	utils.OkDetailed(c, "更新成功", data)
}

// ScriptSync 手动从脚本配置的 SourceURL 拉取远程脚本内容并完成语法校验后入库。
// 拉取或校验失败时仅记录失败状态与错误信息，绝不覆盖旧脚本内容。
func ScriptSync(c *gin.Context) {
	var req struct {
		ID int `json:"id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		utils.FailWithMsg(c, "参数错误: "+err.Error())
		return
	}
	if req.ID <= 0 {
		utils.FailWithMsg(c, "无效的脚本 ID")
		return
	}

	script, err := models.GetScriptByID(req.ID)
	if err != nil {
		utils.FailWithMsg(c, "脚本不存在")
		return
	}

	sourceURL, err := validateScriptSourceURL(script.SourceURL)
	if err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	if sourceURL == "" {
		utils.FailWithMsg(c, "该脚本未配置远程同步地址")
		return
	}

	now := time.Now()
	fetched, err := fetchRemoteContent(sourceURL, script.UseProxy, script.ProxyLink)
	if err != nil {
		errMsg := "拉取远程脚本失败: " + err.Error()
		_ = script.UpdateSyncResult("", false, now, "failed", errMsg)
		utils.FailWithMsg(c, errMsg)
		return
	}
	if strings.TrimSpace(fetched) == "" {
		errMsg := "远程脚本内容为空"
		_ = script.UpdateSyncResult("", false, now, "failed", errMsg)
		utils.FailWithMsg(c, errMsg)
		return
	}
	if synErr := utils.ValidateScriptSyntax(fetched); synErr != nil {
		errMsg := "远程脚本语法错误: " + synErr.Error()
		_ = script.UpdateSyncResult("", false, now, "failed", errMsg)
		utils.FailWithMsg(c, errMsg)
		return
	}

	if err := script.UpdateSyncResult(fetched, true, now, "success", ""); err != nil {
		utils.FailWithMsg(c, "保存同步结果失败: "+err.Error())
		return
	}
	utils.OkDetailed(c, "同步成功", script)
}

// ScriptList 获取脚本列表
func ScriptList(c *gin.Context) {
	var data models.Script

	// 解析分页参数
	page := 0
	pageSize := 0
	if pageStr := c.Query("page"); pageStr != "" {
		if p, err := strconv.Atoi(pageStr); err == nil && p > 0 {
			page = p
		}
	}
	if pageSizeStr := c.Query("pageSize"); pageSizeStr != "" {
		if ps, err := strconv.Atoi(pageSizeStr); err == nil && ps > 0 {
			pageSize = ps
		}
	}

	// 如果提供了分页参数，返回分页响应
	if page > 0 && pageSize > 0 {
		list, total, err := data.ListPaginated(page, pageSize)
		if err != nil {
			utils.FailWithMsg(c, err.Error())
			return
		}
		totalPages := 0
		if pageSize > 0 {
			totalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
		}
		utils.OkDetailed(c, "获取成功", gin.H{
			"items":      list,
			"total":      total,
			"page":       page,
			"pageSize":   pageSize,
			"totalPages": totalPages,
		})
		return
	}

	// 不带分页参数，返回全部（向后兼容）
	list, err := data.List()
	if err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	utils.OkDetailed(c, "获取成功", list)
}
