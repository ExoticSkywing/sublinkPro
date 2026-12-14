package api

import (
	"context"
	"net"
	"strings"
	"sublink/models"
	"sublink/services/purity"
	"sublink/utils"
	"time"

	"github.com/gin-gonic/gin"
)

// IPObservatoryInspect 独立 IP 纯净度观测台：按任意公网单播 IP 执行 v2 多源深度探测并同步兄弟节点。
// POST /api/v1/nodes/ip-observatory
func IPObservatoryInspect(c *gin.Context) {
	var req struct {
		IP    string `json:"ip"`
		Deep  *bool  `json:"deep"`
		Force bool   `json:"force"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		utils.FailWithMsg(c, "请求参数解析失败: "+err.Error())
		return
	}
	rawIP := strings.TrimSpace(req.IP)
	parsed := net.ParseIP(rawIP)
	if parsed == nil || !models.IsPublicUnicastIP(parsed) {
		utils.FailWithMsg(c, "请输入有效的公网单播 IPv4 或 IPv6 地址（禁止内网、回环或保留地址）")
		return
	}

	deep := true
	if req.Deep != nil {
		deep = *req.Deep
	}

	baseCtx := context.Background()
	if c.Request != nil {
		baseCtx = c.Request.Context()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
	defer cancel()

	resp, err := purity.InspectTargetIP(ctx, parsed.String(), deep, req.Force)
	if err != nil {
		utils.FailWithMsg(c, "IP 观测失败: "+err.Error())
		return
	}
	utils.OkDetailed(c, "IP 观测完成", resp)
}

// GetPurityEngineSettings 获取 Purity Engine v2 状态、CIDR 内存雷达状态与 6 个可选 API Key 插槽脱敏配置。
// GET /api/v1/nodes/purity-settings
func GetPurityEngineSettings(c *gin.Context) {
	status := purity.GetPuritySettingsStatus()
	utils.OkDetailed(c, "获取纯净度引擎配置成功", status)
}

// SavePurityEngineSettings 热更新可选 API Key 插槽配置（空串清空禁用，__KEEP__ 或未传 key 保持原值）。
// POST /api/v1/nodes/purity-settings
func SavePurityEngineSettings(c *gin.Context) {
	var req struct {
		Keys map[string]string `json:"keys"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		utils.FailWithMsg(c, "请求参数解析失败: "+err.Error())
		return
	}
	status, err := purity.SavePuritySettings(req.Keys)
	if err != nil {
		utils.FailWithMsg(c, "保存纯净度引擎配置失败: "+err.Error())
		return
	}
	utils.OkDetailed(c, "保存纯净度引擎配置成功", status)
}

// TestPurityProviderKeyAPI 对 8.8.8.8 实测指定可选数据源 API Key 连通性与延迟。
// POST /api/v1/nodes/purity-settings/test-key
func TestPurityProviderKeyAPI(c *gin.Context) {
	var req struct {
		Provider string `json:"provider"`
		APIKey   string `json:"apiKey"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		utils.FailWithMsg(c, "请求参数解析失败: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Provider) == "" {
		utils.FailWithMsg(c, "请指定要测试的数据源")
		return
	}

	baseCtx := context.Background()
	if c.Request != nil {
		baseCtx = c.Request.Context()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 10*time.Second)
	defer cancel()

	res := purity.TestPurityProviderKey(ctx, req.Provider, req.APIKey)
	utils.OkDetailed(c, "密钥测试完成", res)
}

// RefreshPurityCIDRRadar 立即触发 17 份开源 CIDR 内存雷达表同步刷新。
// POST /api/v1/nodes/purity-settings/refresh-radar
func RefreshPurityCIDRRadar(c *gin.Context) {
	baseCtx := context.Background()
	if c.Request != nil {
		baseCtx = c.Request.Context()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 35*time.Second)
	defer cancel()

	radarStatus := purity.RefreshDefaultCIDRRadar(ctx)
	utils.OkDetailed(c, "CIDR 雷达同步完成", radarStatus)
}

// RecheckPoisonedPurityNodes 在后台可控并发（3 并发）批量重测库内缺失 v2 报告或待刷新的唯一公网落地 IP。
// POST /api/v1/nodes/purity-recheck-poisoned
func RecheckPoisonedPurityNodes(c *gin.Context) {
	baseCtx := context.Background()
	if c.Request != nil {
		baseCtx = c.Request.Context()
	}
	queued, err := purity.RecheckPoisonedNodes(baseCtx)
	if err != nil {
		utils.FailWithMsg(c, "启动受污染节点重测失败: "+err.Error())
		return
	}
	utils.OkDetailed(c, "已启动后台重测任务", gin.H{
		"queuedUniqueIps": queued,
	})
}
