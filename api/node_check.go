package api

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sublink/models"
	"sublink/services/probe"
	"sublink/services/scheduler"
	"sublink/services/unlock"
	"sublink/utils"
	"time"

	"github.com/gin-gonic/gin"
)

var executeNodeCheckWithProfileOptions = scheduler.ExecuteNodeCheckWithProfileOptions

func GetNodeCheckMeta(c *gin.Context) {
	providerValues := unlock.ListRegisteredUnlockProviders()
	providerOptions := make([]models.UnlockProviderMeta, 0, len(providerValues))
	for _, provider := range providerValues {
		providerOptions = append(providerOptions, models.GetUnlockProviderMeta(provider))
	}

	utils.OkDetailed(c, "获取成功", gin.H{
		"unlockProviders":       providerOptions,
		"unlockStatuses":        models.GetUnlockStatusMetas(),
		"unlockRenameVariables": models.BuildUnlockRenameVariables(providerValues),
		"conditionFields":       models.GetNodeConditionFields(),
	})
}

// ListNodeCheckProfiles 获取节点检测策略列表（脱敏探针密钥）
// GET /api/v1/node-check/profiles
func ListNodeCheckProfiles(c *gin.Context) {
	var profile models.NodeCheckProfile
	profiles, err := profile.List()
	if err != nil {
		utils.FailWithMsg(c, "获取策略列表失败")
		return
	}
	sanitized := make([]models.NodeCheckProfile, len(profiles))
	for i := range profiles {
		sanitized[i] = profiles[i].Sanitize()
	}
	utils.OkDetailed(c, "获取成功", sanitized)
}

// GetNodeCheckProfile 获取单个策略（脱敏探针密钥）
// GET /api/v1/node-check/profiles/:id
func GetNodeCheckProfile(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		utils.FailWithMsg(c, "无效的策略ID")
		return
	}

	profile, err := models.GetNodeCheckProfileByID(id)
	if err != nil {
		utils.FailWithMsg(c, "策略不存在")
		return
	}
	utils.OkDetailed(c, "获取成功", profile.Sanitize())
}

// CreateNodeCheckProfile 创建策略
// POST /api/v1/node-check/profiles
func CreateNodeCheckProfile(c *gin.Context) {
	var req struct {
		Name                string   `json:"name" binding:"required"`
		Enabled             bool     `json:"enabled"`
		CronExpr            string   `json:"cronExpr"`
		ExecutorType        string   `json:"executorType"`
		ProbeURL            string   `json:"probeUrl"`
		ProbeToken          string   `json:"probeToken"`
		ProbeProxyURL       string   `json:"probeProxyUrl"`
		Mode                string   `json:"mode"`
		TestURL             string   `json:"testUrl"`
		LatencyURL          string   `json:"latencyUrl"`
		Timeout             int      `json:"timeout"`
		Groups              []string `json:"groups"`
		Tags                []string `json:"tags"`
		LatencyConcurrency  int      `json:"latencyConcurrency"`
		SpeedConcurrency    int      `json:"speedConcurrency"`
		DetectCountry       bool     `json:"detectCountry"`
		LandingIPURL        string   `json:"landingIpUrl"`
		IncludeHandshake    *bool    `json:"includeHandshake"`
		SpeedRecordMode     string   `json:"speedRecordMode"`
		PeakSampleInterval  int      `json:"peakSampleInterval"`
		TrafficByGroup      *bool    `json:"trafficByGroup"`
		TrafficBySource     *bool    `json:"trafficBySource"`
		TrafficByNode       *bool    `json:"trafficByNode"`
		PreserveSpeedResult bool     `json:"preserveSpeedResult"`
		DetectQuality       bool     `json:"detectQuality"`
		QualityCheckURL     string   `json:"qualityCheckUrl"`
		SkipTestedQuality   *bool    `json:"skipTestedQuality"`
		QualityCacheDays    int      `json:"qualityCacheDays"`
		DetectUnlock        bool     `json:"detectUnlock"`
		UnlockProviders     []string `json:"unlockProviders"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		utils.FailWithMsg(c, "参数错误: "+err.Error())
		return
	}

	if existing, _ := models.FindNodeCheckProfileByName(req.Name); existing != nil {
		utils.FailWithMsg(c, "策略名称已存在")
		return
	}

	executorType := models.NormalizeNodeCheckExecutorType(req.ExecutorType)
	probeURL := strings.TrimSpace(req.ProbeURL)
	probeToken := strings.TrimSpace(req.ProbeToken)
	probeProxyURL := strings.TrimSpace(req.ProbeProxyURL)
	if executorType == models.NodeCheckExecutorRemote {
		if len(models.ParseProbeURLList(probeURL)) == 0 {
			utils.FailWithMsg(c, "远端探针模式下必须填写探针地址")
			return
		}
		if probeToken == "" {
			utils.FailWithMsg(c, "远端探针模式下必须填写认证密钥")
			return
		}
	}

	mode := req.Mode
	if mode == "" {
		mode = "tcp"
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 5
	}
	speedConcurrency := req.SpeedConcurrency
	if speedConcurrency < 0 {
		speedConcurrency = 0
	}
	speedRecordMode := req.SpeedRecordMode
	if speedRecordMode == "" {
		speedRecordMode = "average"
	}
	peakSampleInterval := req.PeakSampleInterval
	if peakSampleInterval < 50 || peakSampleInterval > 200 {
		peakSampleInterval = 100
	}
	includeHandshake := true
	if req.IncludeHandshake != nil {
		includeHandshake = *req.IncludeHandshake
	}
	trafficByGroup := true
	if req.TrafficByGroup != nil {
		trafficByGroup = *req.TrafficByGroup
	}
	trafficBySource := true
	if req.TrafficBySource != nil {
		trafficBySource = *req.TrafficBySource
	}
	trafficByNode := false
	if req.TrafficByNode != nil {
		trafficByNode = *req.TrafficByNode
	}
	skipTestedQuality := true
	if req.SkipTestedQuality != nil {
		skipTestedQuality = *req.SkipTestedQuality
	}
	qualityCacheDays := models.NormalizeQualityCacheDays(req.QualityCacheDays)

	profile := models.NodeCheckProfile{
		Name:                req.Name,
		Enabled:             req.Enabled,
		CronExpr:            req.CronExpr,
		ExecutorType:        executorType,
		ProbeURL:            probeURL,
		ProbeToken:          probeToken,
		ProbeProxyURL:       probeProxyURL,
		Mode:                mode,
		TestURL:             req.TestURL,
		LatencyURL:          req.LatencyURL,
		Timeout:             timeout,
		LatencyConcurrency:  req.LatencyConcurrency,
		SpeedConcurrency:    speedConcurrency,
		DetectCountry:       req.DetectCountry,
		LandingIPURL:        req.LandingIPURL,
		IncludeHandshake:    includeHandshake,
		SpeedRecordMode:     speedRecordMode,
		PeakSampleInterval:  peakSampleInterval,
		TrafficByGroup:      trafficByGroup,
		TrafficBySource:     trafficBySource,
		TrafficByNode:       trafficByNode,
		PreserveSpeedResult: req.PreserveSpeedResult,
		DetectQuality:       req.DetectQuality,
		QualityCheckURL:     req.QualityCheckURL,
		SkipTestedQuality:   skipTestedQuality,
		QualityCacheDays:    qualityCacheDays,
		DetectUnlock:        req.DetectUnlock,
	}
	profile.SetGroups(req.Groups)
	profile.SetTags(req.Tags)
	profile.SetUnlockProviders(models.NormalizeUnlockProviders(req.UnlockProviders))

	if err := profile.Add(); err != nil {
		utils.FailWithMsg(c, "创建策略失败")
		return
	}

	if profile.Enabled && profile.CronExpr != "" {
		sch := scheduler.GetSchedulerManager()
		if err := sch.AddNodeCheckProfileJob(profile.ID, profile.CronExpr); err != nil {
			utils.Warn("注册节点检测定时任务失败: %v", err)
		}
	}

	utils.OkDetailed(c, "创建成功", profile.Sanitize())
}

// UpdateNodeCheckProfile 更新策略（支持探针密钥留空保活与显式清空）
// PUT /api/v1/node-check/profiles/:id
func UpdateNodeCheckProfile(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		utils.FailWithMsg(c, "无效的策略ID")
		return
	}

	var req struct {
		Name                string   `json:"name"`
		Enabled             bool     `json:"enabled"`
		CronExpr            string   `json:"cronExpr"`
		ExecutorType        *string  `json:"executorType"`
		ProbeURL            *string  `json:"probeUrl"`
		ProbeToken          string   `json:"probeToken"`
		ClearProbeToken     bool     `json:"clearProbeToken"`
		ProbeProxyURL       *string  `json:"probeProxyUrl"`
		Mode                string   `json:"mode"`
		TestURL             string   `json:"testUrl"`
		LatencyURL          string   `json:"latencyUrl"`
		Timeout             int      `json:"timeout"`
		Groups              []string `json:"groups"`
		Tags                []string `json:"tags"`
		LatencyConcurrency  int      `json:"latencyConcurrency"`
		SpeedConcurrency    int      `json:"speedConcurrency"`
		DetectCountry       bool     `json:"detectCountry"`
		LandingIPURL        string   `json:"landingIpUrl"`
		IncludeHandshake    *bool    `json:"includeHandshake"`
		SpeedRecordMode     string   `json:"speedRecordMode"`
		PeakSampleInterval  int      `json:"peakSampleInterval"`
		TrafficByGroup      *bool    `json:"trafficByGroup"`
		TrafficBySource     *bool    `json:"trafficBySource"`
		TrafficByNode       *bool    `json:"trafficByNode"`
		PreserveSpeedResult *bool    `json:"preserveSpeedResult"`
		DetectQuality       bool     `json:"detectQuality"`
		QualityCheckURL     string   `json:"qualityCheckUrl"`
		SkipTestedQuality   *bool    `json:"skipTestedQuality"`
		QualityCacheDays    *int     `json:"qualityCacheDays"`
		DetectUnlock        bool     `json:"detectUnlock"`
		UnlockProviders     []string `json:"unlockProviders"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		utils.FailWithMsg(c, "参数错误")
		return
	}

	profile, err := models.GetNodeCheckProfileByID(id)
	if err != nil {
		utils.FailWithMsg(c, "策略不存在")
		return
	}

	if req.Name != "" && req.Name != profile.Name {
		if existing, _ := models.FindNodeCheckProfileByName(req.Name); existing != nil && existing.ID != id {
			utils.FailWithMsg(c, "策略名称已存在")
			return
		}
		profile.Name = req.Name
	}

	profile.Enabled = req.Enabled
	profile.CronExpr = req.CronExpr

	if req.ExecutorType != nil {
		profile.ExecutorType = models.NormalizeNodeCheckExecutorType(*req.ExecutorType)
	} else {
		profile.ExecutorType = models.NormalizeNodeCheckExecutorType(profile.ExecutorType)
	}
	if req.ProbeURL != nil {
		profile.ProbeURL = strings.TrimSpace(*req.ProbeURL)
	}
	if req.ProbeProxyURL != nil {
		profile.ProbeProxyURL = strings.TrimSpace(*req.ProbeProxyURL)
	}
	if req.ClearProbeToken {
		profile.ProbeToken = ""
	} else if trimmedToken := strings.TrimSpace(req.ProbeToken); trimmedToken != "" {
		profile.ProbeToken = trimmedToken
	}

	if profile.ExecutorType == models.NodeCheckExecutorRemote {
		if len(profile.GetProbeURLs()) == 0 {
			utils.FailWithMsg(c, "远端探针模式下必须填写探针地址")
			return
		}
		if strings.TrimSpace(profile.ProbeToken) == "" {
			utils.FailWithMsg(c, "远端探针模式下必须配置认证密钥")
			return
		}
	}

	if req.Mode != "" {
		profile.Mode = req.Mode
	}
	profile.TestURL = req.TestURL
	profile.LatencyURL = req.LatencyURL
	if req.Timeout > 0 {
		profile.Timeout = req.Timeout
	}
	profile.SetGroups(req.Groups)
	profile.SetTags(req.Tags)
	profile.LatencyConcurrency = req.LatencyConcurrency
	if req.SpeedConcurrency >= 0 {
		profile.SpeedConcurrency = req.SpeedConcurrency
	}
	profile.DetectCountry = req.DetectCountry
	profile.LandingIPURL = req.LandingIPURL
	if req.IncludeHandshake != nil {
		profile.IncludeHandshake = *req.IncludeHandshake
	}
	if req.SpeedRecordMode != "" {
		profile.SpeedRecordMode = req.SpeedRecordMode
	}
	if req.PeakSampleInterval >= 50 && req.PeakSampleInterval <= 200 {
		profile.PeakSampleInterval = req.PeakSampleInterval
	}
	if req.TrafficByGroup != nil {
		profile.TrafficByGroup = *req.TrafficByGroup
	}
	if req.TrafficBySource != nil {
		profile.TrafficBySource = *req.TrafficBySource
	}
	if req.TrafficByNode != nil {
		profile.TrafficByNode = *req.TrafficByNode
	}
	if req.PreserveSpeedResult != nil {
		profile.PreserveSpeedResult = *req.PreserveSpeedResult
	}
	profile.DetectQuality = req.DetectQuality
	profile.QualityCheckURL = req.QualityCheckURL
	if req.SkipTestedQuality != nil {
		profile.SkipTestedQuality = *req.SkipTestedQuality
	}
	if req.QualityCacheDays != nil {
		profile.QualityCacheDays = models.NormalizeQualityCacheDays(*req.QualityCacheDays)
	} else if profile.QualityCacheDays <= 0 {
		profile.QualityCacheDays = models.NormalizeQualityCacheDays(profile.QualityCacheDays)
	}
	profile.DetectUnlock = req.DetectUnlock
	profile.SetUnlockProviders(models.NormalizeUnlockProviders(req.UnlockProviders))

	if err := profile.Update(); err != nil {
		utils.FailWithMsg(c, "更新策略失败")
		return
	}

	sch := scheduler.GetSchedulerManager()
	if err := sch.UpdateNodeCheckProfileJob(profile.ID, profile.CronExpr, profile.Enabled); err != nil {
		utils.Warn("更新节点检测定时任务失败: %v", err)
	}

	utils.OkDetailed(c, "更新成功", profile.Sanitize())
}

// TestNodeCheckProbe 测试远端探针连通性与鉴权
// POST /api/v1/node-check/profiles/test-probe
func TestNodeCheckProbe(c *gin.Context) {
	var req struct {
		ProfileID     int    `json:"profileId"`
		ProbeURL      string `json:"probeUrl"`
		ProbeToken    string `json:"probeToken"`
		ProbeProxyURL string `json:"probeProxyUrl"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		utils.FailWithMsg(c, "参数错误")
		return
	}

	probeURL := strings.TrimSpace(req.ProbeURL)
	probeToken := strings.TrimSpace(req.ProbeToken)
	probeProxyURL := strings.TrimSpace(req.ProbeProxyURL)

	if probeToken == "" && req.ProfileID > 0 {
		if saved, err := models.GetNodeCheckProfileByID(req.ProfileID); err == nil && saved != nil {
			probeToken = saved.ProbeToken
			if probeURL == "" {
				probeURL = saved.ProbeURL
			}
			if probeProxyURL == "" {
				probeProxyURL = saved.ProbeProxyURL
			}
		}
	}

	client, err := probe.NewClient(probe.ClientConfig{
		ProbeURLs:     models.ParseProbeURLList(probeURL),
		Token:         probeToken,
		ProxyURL:      probeProxyURL,
		HealthTimeout: 5 * time.Second,
	})
	if err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}
	defer client.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	res, err := client.SelectHealthyProbe(ctx)
	if err != nil {
		utils.FailWithMsg(c, err.Error())
		return
	}

	utils.OkDetailed(c, "探针连接成功", gin.H{
		"reachable":      true,
		"targetUrl":      res.TargetURL,
		"rttMs":          res.RTTMs,
		"region":         res.Health.Region,
		"version":        res.Health.Version,
		"mihomoVersion":  res.Health.MihomoVersion,
		"maxConcurrency": res.Health.MaxConcurrency,
		"interface":      res.Health.Interface,
	})
}

// DeleteNodeCheckProfile 删除策略
// DELETE /api/v1/node-check/profiles/:id
func DeleteNodeCheckProfile(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		utils.FailWithMsg(c, "无效的策略ID")
		return
	}

	profile, err := models.GetNodeCheckProfileByID(id)
	if err != nil {
		utils.FailWithMsg(c, "策略不存在")
		return
	}

	sch := scheduler.GetSchedulerManager()
	sch.RemoveNodeCheckProfileJob(profile.ID)

	if err := profile.Del(); err != nil {
		utils.FailWithMsg(c, "删除策略失败")
		return
	}

	utils.OkWithMsg(c, "删除成功")
}

// RunNodeCheck 执行节点检测
// POST /api/v1/node-check/run
func RunNodeCheck(c *gin.Context) {
	var req struct {
		ProfileID           int   `json:"profileId" binding:"required"`
		NodeIDs             []int `json:"nodeIds"`
		ForceQualityRecheck bool  `json:"forceQualityRecheck"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		utils.FailWithMsg(c, "参数错误：必须指定检测策略")
		return
	}

	if req.ProfileID <= 0 {
		utils.FailWithMsg(c, "参数错误：必须指定有效的检测策略ID")
		return
	}

	if _, err := models.GetNodeCheckProfileByID(req.ProfileID); err != nil {
		utils.FailWithMsg(c, "策略不存在")
		return
	}

	go executeNodeCheckWithProfileOptions(req.ProfileID, req.NodeIDs, models.TaskTriggerManual, req.ForceQualityRecheck)
	utils.OkWithMsg(c, "节点检测任务已启动")
}

// RunNodeCheckWithProfile 使用指定策略执行节点检测
// POST /api/v1/node-check/profiles/:id/run
func RunNodeCheckWithProfile(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		utils.FailWithMsg(c, "无效的策略ID")
		return
	}

	var req struct {
		ForceQualityRecheck bool `json:"forceQualityRecheck"`
	}
	if c.Request != nil && c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			utils.FailWithMsg(c, "参数错误: "+err.Error())
			return
		}
	}

	if _, err := models.GetNodeCheckProfileByID(id); err != nil {
		utils.FailWithMsg(c, "策略不存在")
		return
	}

	go executeNodeCheckWithProfileOptions(id, nil, models.TaskTriggerManual, req.ForceQualityRecheck)
	utils.OkWithMsg(c, "节点检测任务已启动")
}
