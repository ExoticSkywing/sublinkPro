package purity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sublink/constants"
	"sublink/database"
	"sublink/models"
	"sublink/services/geoip"
	"sublink/services/mihomo"
	"sublink/utils"
	"sync"
	"time"

	"github.com/metacubex/mihomo/constant"
)

const (
	// BatchL2MaxConcurrency 批量测速后按唯一落地 IP 并发富化 L2 源的最大并发度。
	BatchL2MaxConcurrency = 8
	// BatchL2ProxySourceTimeout 批量测速 L2 富化经代表节点代理查询单源超时（国内专线入口不通时快速回退按目标 IP 直查）。
	BatchL2ProxySourceTimeout = 3500 * time.Millisecond
	// BatchL2DirectSourceTimeout 批量测速 L2 富化按目标落地 IP 直查回退的单源超时。
	BatchL2DirectSourceTimeout = 4 * time.Second
	// BatchL2PerIPTimeout 单个唯一落地 IP 的 L2 双路径（代理 -> 目标 IP 直查）整体超时。
	BatchL2PerIPTimeout = 8 * time.Second
	// InspectPerSourceTimeout 单节点按需深度体检单源请求超时。
	InspectPerSourceTimeout = 10 * time.Second
	// inspectFallbackProxyTimeout 已有已知 LandingIP 时，单节点体检在代理路径上的保守超时，避免国内专线阻塞耗尽接口超时预算。
	inspectFallbackProxyTimeout = 5 * time.Second
)

// PurityCheckResponse 是单节点按需深度纯净度体检接口的返回结构。
type PurityCheckResponse struct {
	Node                models.Node  `json:"node"`
	Report              PurityReport `json:"report"`
	SiblingUpdatedCount int          `json:"siblingUpdatedCount"`
}

type adapterFactoryFunc func(node models.Node) (constant.Proxy, error)

var (
	adapterFactoryMu sync.RWMutex
	adapterFactory   adapterFactoryFunc = buildNodeProxyAdapter
)

// SetAdapterFactoryForTest 替换节点代理适配器工厂（仅用于离线单测），返回恢复函数。
func SetAdapterFactoryForTest(fn func(node models.Node) (constant.Proxy, error)) func() {
	adapterFactoryMu.Lock()
	old := adapterFactory
	if fn != nil {
		adapterFactory = fn
	}
	adapterFactoryMu.Unlock()
	return func() {
		adapterFactoryMu.Lock()
		adapterFactory = old
		adapterFactoryMu.Unlock()
	}
}

func createNodeProxyAdapter(node models.Node) (constant.Proxy, error) {
	adapterFactoryMu.RLock()
	fn := adapterFactory
	adapterFactoryMu.RUnlock()
	return fn(node)
}

func buildNodeProxyAdapter(node models.Node) (constant.Proxy, error) {
	dialerName := ""
	dialerLink := ""
	dialerClashExtra := ""
	if node.DialerProxyName != "" {
		if dialerNode, found := models.GetNodeByName(node.DialerProxyName); found && dialerNode != nil {
			dialerName = dialerNode.EffectiveName()
			dialerLink = dialerNode.Link
			dialerClashExtra = dialerNode.ClashExtra
		}
	}
	return mihomo.GetMihomoAdapterWithDialerAndExtra(node.Link, node.ClashExtra, dialerName, dialerLink, dialerClashExtra)
}

func loadNodeByID(nodeID int) (models.Node, error) {
	if nodeID <= 0 {
		return models.Node{}, errors.New("无效的节点 ID")
	}
	if cached, ok := models.GetNodeByID(nodeID); ok && cached != nil {
		return *cached, nil
	}
	if database.DB == nil {
		return models.Node{}, errors.New("database not initialized")
	}
	var node models.Node
	if err := database.DB.First(&node, nodeID).Error; err != nil {
		return models.Node{}, err
	}
	return node, nil
}

func parseCachedReport(reportJSON string) (PurityReport, bool) {
	if strings.TrimSpace(reportJSON) == "" {
		return PurityReport{}, false
	}
	var report PurityReport
	if err := json.Unmarshal([]byte(reportJSON), &report); err != nil {
		return PurityReport{}, false
	}
	return report, true
}

func buildPurityInputFromCachedReport(cached PurityReport, l1Override *IPPureDetail, fromCache bool, checkedAt time.Time) PurityInput {
	in := PurityInput{
		ScamalyticsSkipped: cached.ScamalyticsSkipped,
		ScamalyticsReason:  cached.ScamalyticsReason,
		FromCache:          fromCache,
		CheckedAt:          checkedAt,
	}
	if l1Override != nil {
		in.HasIPPure = true
		in.IPPure = *l1Override
	} else if cached.IPPure != nil {
		in.HasIPPure = true
		in.IPPure = *cached.IPPure
	}
	if cached.IPQuery != nil {
		in.HasIPQuery = true
		in.IPQuery = *cached.IPQuery
	}
	if cached.ProxyCheck != nil {
		in.HasProxyCheck = true
		in.ProxyCheck = *cached.ProxyCheck
	}
	if cached.Scamalytics != nil {
		in.HasScamalytics = true
		in.Scamalytics = *cached.Scamalytics
	}
	return in
}

func detectIPQualityFamily(ip string) string {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return ""
	}
	if parsed.To4() != nil {
		return models.QualityFamilyIPv4
	}
	return models.QualityFamilyIPv6
}

func inferResidentialFromReport(rep PurityReport) bool {
	if rep.IPPure != nil {
		return rep.IPPure.IsResidential
	}
	if rep.IPQuery != nil {
		return !rep.IPQuery.IsDatacenter || rep.IPQuery.IsMobile
	}
	if rep.ProxyCheck != nil {
		return strings.EqualFold(rep.ProxyCheck.Type, "Residential") || strings.EqualFold(rep.ProxyCheck.Type, "Wireless")
	}
	return false
}

func applyEnrichedPurityToResult(r *models.SpeedTestResult, landingIP string, fused PurityReport, detailJSON string, checkedAt time.Time) {
	if r == nil || fused.Tier == "" {
		return
	}
	wasSuccess := r.QualityStatus == models.QualityStatusSuccess
	r.PurityScore = fused.Score
	r.PurityTier = fused.Tier
	r.PurityDetail = detailJSON
	if !checkedAt.IsZero() {
		r.QualityCheckAt = models.FormatQualityCheckTime(checkedAt)
	}

	if strings.TrimSpace(r.QualityFamily) == "" {
		if fam := detectIPQualityFamily(landingIP); fam != "" {
			r.QualityFamily = fam
		}
	}

	if !wasSuccess {
		r.QualityStatus = models.QualityStatusSuccess
		if fused.IPPure != nil {
			r.FraudScore = fused.IPPure.FraudScore
			r.IsResidential = fused.IPPure.IsResidential
			r.IsBroadcast = fused.IPPure.IsBroadcast
		} else {
			r.FraudScore = fused.Score
			r.IsResidential = inferResidentialFromReport(fused)
			r.IsBroadcast = false
		}
	}
}

func buildRescuedNodeQualityUpdates(node models.Node, landingIP string, report PurityReport, detailJSON string, checkedAt time.Time) map[string]any {
	updates := map[string]any{
		"purity_score":  report.Score,
		"purity_tier":   report.Tier,
		"purity_detail": detailJSON,
	}
	if !checkedAt.IsZero() {
		updates["quality_check_at"] = models.FormatQualityCheckTime(checkedAt)
	}
	if report.Tier == "" {
		return updates
	}
	if node.QualityStatus != models.QualityStatusSuccess || node.FraudScore < 0 {
		updates["quality_status"] = models.QualityStatusSuccess
		if fam := detectIPQualityFamily(landingIP); fam != "" {
			updates["quality_family"] = fam
		}
		if report.IPPure != nil {
			updates["fraud_score"] = report.IPPure.FraudScore
			updates["is_residential"] = report.IPPure.IsResidential
			updates["is_broadcast"] = report.IPPure.IsBroadcast
		} else {
			updates["fraud_score"] = report.Score
			updates["is_residential"] = inferResidentialFromReport(report)
		}
	} else if strings.TrimSpace(node.QualityFamily) == "" {
		if fam := detectIPQualityFamily(landingIP); fam != "" {
			updates["quality_family"] = fam
		}
	}
	return updates
}

// InspectNodePurity 对单个节点执行按需深度多源纯净度体检（支持 7 天同落地 IP 缓存复用与兄弟节点联动刷新）。
// 优先经目标节点自身的 proxyAdapter 发出请求；IPPure 永远只走节点代理，严禁无代理直连。
// 当目标节点代理无法建立或经代理所有源均失败、但节点已存在已知 LandingIP（例如国内专线由远端探针测出）时，
// 仅对 URL 显式携带 {landingIP} 的数据源（ipquery / ProxyCheck / 可选 Scamalytics）自动回退按目标 IP 查询。
func InspectNodePurity(ctx context.Context, nodeID int, includeScamalytics bool, forceRefresh bool) (*PurityCheckResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	node, err := loadNodeByID(nodeID)
	if err != nil {
		return nil, fmt.Errorf("查找节点失败: %w", err)
	}

	client := getDefaultClient()
	knownLandingIP := strings.TrimSpace(node.LandingIP)

	// 1. 若允许复用 7 天缓存且节点已具备有效落地 IP（即使原 L1 失败也可由缓存救援）
	if !forceRefresh && knownLandingIP != "" {
		cachedEntry, cacheErr := models.GetValidLandingIPPurityCache(knownLandingIP, models.DefaultLandingIPPurityCacheTTL)
		if cacheErr == nil && cachedEntry != nil && cachedEntry.HasL2 && (!includeScamalytics || cachedEntry.HasScamalytics) {
			if cachedReport, ok := parseCachedReport(cachedEntry.ReportJSON); ok {
				var l1 *IPPureDetail
				if node.QualityStatus == models.QualityStatusSuccess && node.FraudScore >= 0 {
					l1 = &IPPureDetail{
						FraudScore:    node.FraudScore,
						IsResidential: node.IsResidential,
						IsBroadcast:   node.IsBroadcast,
					}
				}
				report := FusePurityReport(buildPurityInputFromCachedReport(cachedReport, l1, true, cachedEntry.CheckedAt))
				detailJSON := models.MarshalPurityReport(report)
				checkNow := time.Now()
				if node.QualityStatus != models.QualityStatusSuccess || node.FraudScore < 0 {
					_ = models.UpdateNodeFields(node.ID, buildRescuedNodeQualityUpdates(node, knownLandingIP, report, detailJSON, checkNow))
				}
				siblingCount, propErr := models.PropagateLandingIPPurity(knownLandingIP, report.Score, report.Tier, detailJSON)
				if propErr != nil {
					utils.Warn("缓存命中回写同落地 IP(%s) 节点失败: %v", knownLandingIP, propErr)
				}
				if siblingCount == 0 {
					_ = models.UpdateNodeFields(node.ID, buildRescuedNodeQualityUpdates(node, knownLandingIP, report, detailJSON, checkNow))
					siblingCount = 1
				}
				updatedNode, _ := loadNodeByID(node.ID)
				return &PurityCheckResponse{
					Node:                updatedNode,
					Report:              report,
					SiblingUpdatedCount: siblingCount,
				}, nil
			}
		}
	}

	// 2. 构建目标节点专属代理适配器（兼容 DialerProxyName 链式前置代理）
	proxyAdapter, adapterErr := createNodeProxyAdapter(node)
	hasProxyPath := proxyAdapter != nil || client.transport != nil
	if !hasProxyPath {
		if knownLandingIP == "" || !client.canDirectByIP() || net.ParseIP(knownLandingIP) == nil {
			return nil, fmt.Errorf("创建节点代理失败: %w", adapterErr)
		}
		utils.Debug("单节点深度体检构建代理失败(node=%d, ip=%s)，将回退按已知落地 IP 直查 L2/L3: %v", node.ID, knownLandingIP, adapterErr)
	}
	if proxyAdapter != nil {
		defer func() { _ = proxyAdapter.Close() }()
	}

	// 3. 若代理链路可用，先经节点代理拉取 L1 IPPure（双域名主备），严禁无代理直连 IPPure
	var (
		ipPureRes *mihomo.QualityCheckResult
		ipPureErr error
	)
	landingIP := knownLandingIP
	if hasProxyPath {
		ipPureTimeout := InspectPerSourceTimeout
		ipPureCtx := ctx
		var ipPureCancel context.CancelFunc
		if knownLandingIP != "" && client.canDirectByIP() {
			ipPureTimeout = inspectFallbackProxyTimeout
			ipPureCtx, ipPureCancel = context.WithTimeout(ctx, inspectFallbackProxyTimeout+time.Second)
		}
		ipPureRes, ipPureErr = client.FetchIPPure(ipPureCtx, proxyAdapter, ipPureTimeout)
		if ipPureCancel != nil {
			ipPureCancel()
		}
		if ipPureRes != nil && strings.TrimSpace(ipPureRes.IP) != "" {
			landingIP = strings.TrimSpace(ipPureRes.IP)
		}
		if landingIP == "" && proxyAdapter != nil {
			landingIP = strings.TrimSpace(mihomo.FetchLandingIPWithAdapter(proxyAdapter, "https://api.ipify.org", 6*time.Second))
		}
	}
	if landingIP == "" {
		if ipPureErr != nil {
			return nil, fmt.Errorf("无法获取节点落地 IP: %w", ipPureErr)
		}
		return nil, errors.New("无法获取节点落地 IP")
	}

	// 4. 经同一节点 proxyAdapter 并发查询 L2-A (ipquery.io) + L2-B (ProxyCheck.io) + 可选 L3 (Scamalytics)
	var (
		ipQueryDetail     *IPQueryDetail
		proxyCheckDetail  *ProxyCheckDetail
		scamalyticsDetail *ScamalyticsDetail
		scamSkipped       bool
		scamReason        string
	)

	if hasProxyPath {
		proxyTimeout := InspectPerSourceTimeout
		if client.canDirectByIP() && (ipPureRes == nil || ipPureRes.Status != models.QualityStatusSuccess) {
			proxyTimeout = inspectFallbackProxyTimeout
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			detail, fetchErr := client.FetchIPQuery(ctx, proxyAdapter, landingIP, proxyTimeout)
			if fetchErr != nil {
				utils.Debug("单节点深度体检 ipquery 失败(node=%d, ip=%s): %v", node.ID, landingIP, fetchErr)
				return
			}
			ipQueryDetail = detail
		}()
		go func() {
			defer wg.Done()
			detail, fetchErr := client.FetchProxyCheck(ctx, proxyAdapter, landingIP, proxyTimeout)
			if fetchErr != nil {
				utils.Debug("单节点深度体检 proxycheck 失败(node=%d, ip=%s): %v", node.ID, landingIP, fetchErr)
				return
			}
			proxyCheckDetail = detail
		}()

		if includeScamalytics {
			wg.Add(1)
			go func() {
				defer wg.Done()
				detail, skipped, reason, fetchErr := client.FetchScamalytics(ctx, proxyAdapter, landingIP, proxyTimeout)
				if fetchErr != nil {
					utils.Debug("单节点深度体检 scamalytics 失败(node=%d, ip=%s): %v", node.ID, landingIP, fetchErr)
				}
				scamalyticsDetail = detail
				scamSkipped = skipped
				scamReason = reason
			}()
		}
		wg.Wait()
	}

	// 4.5 双路径回退：当节点代理无法建立或经代理所有源均失败时，按已知目标 landingIP 直查带 {ip} 参数的 L2/L3 源
	proxyAllFailed := (ipPureRes == nil || ipPureRes.Status != models.QualityStatusSuccess) &&
		ipQueryDetail == nil && proxyCheckDetail == nil && scamalyticsDetail == nil
	if (!hasProxyPath || proxyAllFailed) && ctx.Err() == nil && client.canDirectByIP() && net.ParseIP(landingIP) != nil {
		utils.Debug("单节点深度体检代理链路全部失败(node=%d, ip=%s)，回退按目标 IP 直查 L2/L3", node.ID, landingIP)
		scamSkipped = false
		scamReason = ""

		var directWg sync.WaitGroup
		directWg.Add(2)
		go func() {
			defer directWg.Done()
			detail, fetchErr := client.FetchIPQueryDirect(ctx, landingIP, InspectPerSourceTimeout)
			if fetchErr != nil {
				utils.Debug("单节点深度体检直查 ipquery 失败(node=%d, ip=%s): %v", node.ID, landingIP, fetchErr)
				return
			}
			ipQueryDetail = detail
		}()
		go func() {
			defer directWg.Done()
			detail, fetchErr := client.FetchProxyCheckDirect(ctx, landingIP, InspectPerSourceTimeout)
			if fetchErr != nil {
				utils.Debug("单节点深度体检直查 proxycheck 失败(node=%d, ip=%s): %v", node.ID, landingIP, fetchErr)
				return
			}
			proxyCheckDetail = detail
		}()
		if includeScamalytics {
			directWg.Add(1)
			go func() {
				defer directWg.Done()
				detail, skipped, reason, fetchErr := client.FetchScamalyticsDirect(ctx, landingIP, InspectPerSourceTimeout)
				if fetchErr != nil {
					utils.Debug("单节点深度体检直查 scamalytics 失败(node=%d, ip=%s): %v", node.ID, landingIP, fetchErr)
				}
				scamalyticsDetail = detail
				scamSkipped = skipped
				scamReason = reason
			}()
		}
		directWg.Wait()
	}

	now := time.Now().UTC()
	input := PurityInput{
		ScamalyticsSkipped: scamSkipped,
		ScamalyticsReason:  scamReason,
		FromCache:          false,
		CheckedAt:          now,
	}

	if ipPureRes != nil && ipPureRes.Status == models.QualityStatusSuccess {
		input.HasIPPure = true
		input.IPPure = IPPureDetail{
			FraudScore:    ipPureRes.FraudScore,
			IsResidential: ipPureRes.IsResidential,
			IsBroadcast:   ipPureRes.IsBroadcast,
		}
	} else if node.QualityStatus == models.QualityStatusSuccess && node.FraudScore >= 0 {
		input.HasIPPure = true
		input.IPPure = IPPureDetail{
			FraudScore:    node.FraudScore,
			IsResidential: node.IsResidential,
			IsBroadcast:   node.IsBroadcast,
		}
	}

	if ipQueryDetail != nil {
		input.HasIPQuery = true
		input.IPQuery = *ipQueryDetail
	}
	if proxyCheckDetail != nil {
		input.HasProxyCheck = true
		input.ProxyCheck = *proxyCheckDetail
	}
	if scamalyticsDetail != nil {
		input.HasScamalytics = true
		input.Scamalytics = *scamalyticsDetail
	}

	if !input.HasIPPure && !input.HasIPQuery && !input.HasProxyCheck && !input.HasScamalytics {
		if ipPureErr != nil {
			return nil, fmt.Errorf("所有纯净度数据源请求失败: %w", ipPureErr)
		}
		if adapterErr != nil {
			return nil, fmt.Errorf("所有纯净度数据源请求失败: %w", adapterErr)
		}
		return nil, errors.New("所有纯净度数据源请求失败")
	}

	report := FusePurityReport(input)
	detailJSON := models.MarshalPurityReport(report)

	// 5. 更新目标节点的质量与纯净度字段
	checkedAtStr := models.FormatQualityCheckTime(now)
	nodeUpdates := map[string]any{
		"landing_ip":       landingIP,
		"purity_score":     report.Score,
		"purity_tier":      report.Tier,
		"purity_detail":    detailJSON,
		"quality_check_at": checkedAtStr,
	}
	if countryCode, geoErr := geoip.GetCountryISOCode(landingIP); geoErr == nil && countryCode != "" {
		nodeUpdates["link_country"] = countryCode
	}
	if ipPureRes != nil && ipPureRes.Status == models.QualityStatusSuccess {
		nodeUpdates["is_residential"] = ipPureRes.IsResidential
		nodeUpdates["is_broadcast"] = ipPureRes.IsBroadcast
		nodeUpdates["fraud_score"] = ipPureRes.FraudScore
		nodeUpdates["quality_status"] = models.QualityStatusSuccess
		if ipPureRes.Family != "" {
			nodeUpdates["quality_family"] = ipPureRes.Family
		} else if fam := detectIPQualityFamily(landingIP); fam != "" {
			nodeUpdates["quality_family"] = fam
		}
	} else if report.Tier != "" {
		for k, v := range buildRescuedNodeQualityUpdates(node, landingIP, report, detailJSON, now) {
			nodeUpdates[k] = v
		}
	}

	if err := models.UpdateNodeFields(node.ID, nodeUpdates); err != nil {
		return nil, fmt.Errorf("保存节点纯净度结果失败: %w", err)
	}

	// 6. 写入 7 天 landing_ip 持久化缓存（至少有一个 L2/L3 源成功）
	hasL2 := input.HasIPQuery || input.HasProxyCheck
	if hasL2 || input.HasScamalytics {
		if err := models.UpsertLandingIPPurityCache(&models.LandingIPPurityCache{
			LandingIP:      landingIP,
			HasL2:          hasL2,
			HasScamalytics: input.HasScamalytics,
			PurityScore:    report.Score,
			PurityTier:     report.Tier,
			BlacklistHits:  report.BlacklistHits,
			ReportJSON:     detailJSON,
			CheckedAt:      now,
		}); err != nil {
			utils.Warn("写入落地 IP(%s) 纯净度缓存失败: %v", landingIP, err)
		}
	}

	// 7. 联动传播到库内所有共享同一 landing_ip 的兄弟节点
	siblingCount, err := models.PropagateLandingIPPurity(landingIP, report.Score, report.Tier, detailJSON)
	if err != nil {
		utils.Warn("同落地 IP(%s) 兄弟节点纯净度联动更新失败: %v", landingIP, err)
	}
	if siblingCount <= 0 {
		siblingCount = 1
	}

	updatedNode, err := loadNodeByID(node.ID)
	if err != nil {
		updatedNode = node
		updatedNode.LandingIP = landingIP
		updatedNode.PurityScore = report.Score
		updatedNode.PurityTier = report.Tier
		updatedNode.PurityDetail = detailJSON
		updatedNode.QualityCheckAt = checkedAtStr
	}

	return &PurityCheckResponse{
		Node:                updatedNode,
		Report:              report,
		SiblingUpdatedCount: siblingCount,
	}, nil
}

// EnrichedIPSummary 表示批量去重富化后某个唯一落地 IP 产出的融合摘要，用于后续兄弟节点联动传播。
type EnrichedIPSummary struct {
	Score      int
	Tier       string
	DetailJSON string
}

// BatchEnrichOptions 控制批量测速后多源纯净度富化与已知 LandingIP 救援行为。
type BatchEnrichOptions struct {
	AllowNetwork  bool
	DetectQuality bool
	ForceRefresh  bool // 强制重测穿透：忽略 7 天 landing_ip 缓存，强制拉取最新 L2 源
}

// EnrichSpeedTestBatchPurity 对批量测速结果按唯一 LandingIP 去重执行 7 天缓存复用与 L2 (ipquery + ProxyCheck) 并发富化（兼容旧签名）。
func EnrichSpeedTestBatchPurity(
	ctx context.Context,
	nodes []models.Node,
	results []models.SpeedTestResult,
	allowNetwork bool,
) map[string]EnrichedIPSummary {
	return EnrichSpeedTestBatchPurityWithOptions(ctx, nodes, results, BatchEnrichOptions{
		AllowNetwork:  allowNetwork,
		DetectQuality: false,
	})
}

// EnrichSpeedTestBatchPurityWithOptions 对批量测速结果按唯一 LandingIP 去重执行 7 天缓存复用与双路径 L2 (ipquery + ProxyCheck) 并发富化。
// 严禁在批量测速路径中调用 Scamalytics；IPPure 永远只走代表节点代理。
// 当 opts.DetectQuality 为 true 且节点连通成功且已知 LandingIP 时，即使 L1 质量失败/缺失也会纳入分组完成缓存与 L2 救援。
func EnrichSpeedTestBatchPurityWithOptions(
	ctx context.Context,
	nodes []models.Node,
	results []models.SpeedTestResult,
	opts BatchEnrichOptions,
) map[string]EnrichedIPSummary {
	if len(results) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	nodeByID := make(map[int]models.Node, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	type ipGroup struct {
		ip            string
		indices       []int
		repNode       models.Node
		hasRep        bool
		needsL1Rescue bool
		groupL1       *IPPureDetail
		cachedRep     *PurityReport
		cachedAt      time.Time
	}

	groupOrder := make([]string, 0)
	groups := make(map[string]*ipGroup)

	for i := range results {
		r := &results[i]
		// 有效期内质量免测的老节点直接跳过，绝不发起任何 L2/缓存改写请求
		if r.QualitySkipped {
			continue
		}
		ip := strings.TrimSpace(r.LandingIP)
		isL1Success := r.QualityStatus == models.QualityStatusSuccess
		canRescueKnownIP := opts.DetectQuality && r.DelayStatus == constants.StatusSuccess && ip != ""
		if !isL1Success && !canRescueKnownIP {
			continue
		}
		// 兜底确保 L1 初始分、档位与检测时间戳存在
		if isL1Success && r.FraudScore >= 0 {
			if r.PurityTier == "" || r.PurityScore < 0 {
				score, tier, detail := ComputeL1Purity(r.FraudScore, r.IsResidential, r.IsBroadcast)
				r.PurityScore = score
				r.PurityTier = tier
				r.PurityDetail = detail
			}
			if strings.TrimSpace(r.QualityCheckAt) == "" {
				r.QualityCheckAt = models.FormatQualityCheckTime(time.Now())
			}
		}
		if ip == "" {
			continue
		}
		g, ok := groups[ip]
		if !ok {
			g = &ipGroup{ip: ip}
			groups[ip] = g
			groupOrder = append(groupOrder, ip)
		}
		g.indices = append(g.indices, i)
		if !isL1Success {
			g.needsL1Rescue = true
		} else if g.groupL1 == nil && r.FraudScore >= 0 {
			l1Copy := IPPureDetail{
				FraudScore:    r.FraudScore,
				IsResidential: r.IsResidential,
				IsBroadcast:   r.IsBroadcast,
			}
			g.groupL1 = &l1Copy
		}
		if !g.hasRep {
			if n, exists := nodeByID[r.NodeID]; exists && strings.TrimSpace(n.Link) != "" {
				g.repNode = n
				g.hasRep = true
			}
		}
	}

	if len(groupOrder) == 0 {
		return nil
	}

	client := getDefaultClient()
	enrichedByIP := make(map[string]EnrichedIPSummary)
	var missGroups []*ipGroup

	// 1. 先检查 7 天 landing_ip 持久化缓存（0 网络请求；当 ForceRefresh && AllowNetwork 时穿透缓存强制拉新）
	cacheNow := time.Now()
	for _, ip := range groupOrder {
		g := groups[ip]
		if !(opts.ForceRefresh && opts.AllowNetwork) {
			cachedEntry, err := models.GetValidLandingIPPurityCache(ip, models.DefaultLandingIPPurityCacheTTL)
			if err == nil && cachedEntry != nil && cachedEntry.HasL2 {
				if cachedReport, ok := parseCachedReport(cachedEntry.ReportJSON); ok {
					g.cachedRep = &cachedReport
					g.cachedAt = cachedEntry.CheckedAt
					for _, idx := range g.indices {
						r := &results[idx]
						var l1 *IPPureDetail
						if r.QualityStatus == models.QualityStatusSuccess && r.FraudScore >= 0 {
							l1 = &IPPureDetail{
								FraudScore:    r.FraudScore,
								IsResidential: r.IsResidential,
								IsBroadcast:   r.IsBroadcast,
							}
						} else if g.groupL1 != nil {
							l1 = g.groupL1
						}
						fused := FusePurityReport(buildPurityInputFromCachedReport(cachedReport, l1, true, cachedEntry.CheckedAt))
						if fused.Tier == "" {
							continue
						}
						detailJSON := models.MarshalPurityReport(fused)
						applyEnrichedPurityToResult(r, ip, fused, detailJSON, cacheNow)
						enrichedByIP[ip] = EnrichedIPSummary{
							Score:      fused.Score,
							Tier:       fused.Tier,
							DetailJSON: detailJSON,
						}
					}
					continue
				}
			}
		}
		if opts.AllowNetwork && ctx.Err() == nil && (g.hasRep || (client.canDirectByIP() && net.ParseIP(ip) != nil)) {
			missGroups = append(missGroups, g)
		}
	}

	if len(missGroups) == 0 {
		return enrichedByIP
	}

	// 2. 缓存未命中的唯一落地 IP：限制并发 <= 8，每个 IP 优先代表节点代理，失败时自动回退按目标 IP 直查 ipquery + ProxyCheck
	workerCount := BatchL2MaxConcurrency
	if len(missGroups) < workerCount {
		workerCount = len(missGroups)
	}
	jobs := make(chan *ipGroup, len(missGroups))
	for _, g := range missGroups {
		jobs <- g
	}
	close(jobs)

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)

	wg.Add(workerCount)
	for w := 0; w < workerCount; w++ {
		go func() {
			defer wg.Done()
			for g := range jobs {
				if ctx.Err() != nil {
					return
				}
				ipCtx, cancel := context.WithTimeout(ctx, BatchL2PerIPTimeout)
				needsIPPureRetry := g.needsL1Rescue && g.groupL1 == nil
				iq, pc, repIPPure := fetchL2ViaRepresentative(ipCtx, client, g.repNode, g.hasRep, g.ip, needsIPPureRetry)
				cancel()

				hasL2 := iq != nil || pc != nil
				var repL1 *IPPureDetail
				if repIPPure != nil && repIPPure.Status == models.QualityStatusSuccess {
					repL1 = &IPPureDetail{
						FraudScore:    repIPPure.FraudScore,
						IsResidential: repIPPure.IsResidential,
						IsBroadcast:   repIPPure.IsBroadcast,
					}
				}

				if !hasL2 && repL1 == nil {
					// 双路径 L2 与代理 L1 均失败：优雅保留既有 L1 结果或历史保活结果
					continue
				}

				now := time.Now().UTC()
				var (
					cacheReport     PurityReport
					cacheDetailJSON string
					hasCacheReport  bool
					summary         EnrichedIPSummary
				)

				mu.Lock()
				for _, idx := range g.indices {
					r := &results[idx]
					in := PurityInput{
						FromCache: false,
						CheckedAt: now,
					}
					if r.QualityStatus == models.QualityStatusSuccess && r.FraudScore >= 0 {
						in.HasIPPure = true
						in.IPPure = IPPureDetail{
							FraudScore:    r.FraudScore,
							IsResidential: r.IsResidential,
							IsBroadcast:   r.IsBroadcast,
						}
					} else if repL1 != nil {
						in.HasIPPure = true
						in.IPPure = *repL1
					} else if g.groupL1 != nil {
						in.HasIPPure = true
						in.IPPure = *g.groupL1
					}
					if iq != nil {
						in.HasIPQuery = true
						in.IPQuery = *iq
					}
					if pc != nil {
						in.HasProxyCheck = true
						in.ProxyCheck = *pc
					}
					fused := FusePurityReport(in)
					if fused.Tier == "" {
						continue
					}
					detailJSON := models.MarshalPurityReport(fused)
					applyEnrichedPurityToResult(r, g.ip, fused, detailJSON, now)
					if !hasCacheReport || (cacheReport.IPPure == nil && fused.IPPure != nil) {
						cacheReport = fused
						cacheDetailJSON = detailJSON
						hasCacheReport = true
						summary = EnrichedIPSummary{
							Score:      fused.Score,
							Tier:       fused.Tier,
							DetailJSON: detailJSON,
						}
					}
				}
				if hasCacheReport {
					enrichedByIP[g.ip] = summary
				}
				mu.Unlock()

				if hasL2 && hasCacheReport {
					if err := models.UpsertLandingIPPurityCache(&models.LandingIPPurityCache{
						LandingIP:      g.ip,
						HasL2:          true,
						HasScamalytics: false,
						PurityScore:    cacheReport.Score,
						PurityTier:     cacheReport.Tier,
						BlacklistHits:  cacheReport.BlacklistHits,
						ReportJSON:     cacheDetailJSON,
						CheckedAt:      now,
					}); err != nil {
						utils.Warn("批量富化写入落地 IP(%s) 缓存失败: %v", g.ip, err)
					}
				}
			}
		}()
	}
	wg.Wait()

	return enrichedByIP
}

func fetchL2ViaRepresentative(
	ctx context.Context,
	client *Client,
	repNode models.Node,
	hasRep bool,
	landingIP string,
	retryIPPure bool,
) (*IPQueryDetail, *ProxyCheckDetail, *mihomo.QualityCheckResult) {
	var (
		iq        *IPQueryDetail
		pc        *ProxyCheckDetail
		ipPureRes *mihomo.QualityCheckResult
	)

	// 1. 优先尝试通过代表节点代理（单源 3.5s 超时）查询 ipquery + ProxyCheck（按需顺带补试双域名 IPPure）
	if hasRep || client.transport != nil {
		var (
			proxyAdapter constant.Proxy
			err          error
		)
		if hasRep {
			proxyAdapter, err = createNodeProxyAdapter(repNode)
		}
		if err != nil && client.transport == nil {
			utils.Debug("批量 L2 富化构建代表节点代理失败(node=%d, ip=%s): %v", repNode.ID, landingIP, err)
		} else {
			if proxyAdapter != nil {
				defer func() { _ = proxyAdapter.Close() }()
			}

			proxyTimeout := BatchL2ProxySourceTimeout
			proxyCtx, cancel := context.WithTimeout(ctx, proxyTimeout)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				detail, fetchErr := client.FetchIPQuery(proxyCtx, proxyAdapter, landingIP, proxyTimeout)
				if fetchErr != nil {
					utils.Debug("批量 L2 富化代理 ipquery 失败(ip=%s): %v", landingIP, fetchErr)
					return
				}
				iq = detail
			}()
			go func() {
				defer wg.Done()
				detail, fetchErr := client.FetchProxyCheck(proxyCtx, proxyAdapter, landingIP, proxyTimeout)
				if fetchErr != nil {
					utils.Debug("批量 L2 富化代理 proxycheck 失败(ip=%s): %v", landingIP, fetchErr)
					return
				}
				pc = detail
			}()
			if retryIPPure {
				wg.Add(1)
				go func() {
					defer wg.Done()
					res, fetchErr := client.FetchIPPure(proxyCtx, proxyAdapter, proxyTimeout)
					if fetchErr != nil || res == nil || res.Status != models.QualityStatusSuccess {
						return
					}
					// 防动态出口串 IP：仅当代理回显 IP 与目标分组 IP 一致（或为空）时采纳为该组 L1
					resIP := strings.TrimSpace(res.IP)
					if resIP == "" || resIP == landingIP {
						ipPureRes = res
					}
				}()
			}
			wg.Wait()
			cancel()
		}
	}

	// 2. 双路径回退：代理创建失败或经代理查询 ipquery 与 ProxyCheck 全部失败时（例如国内 BGP 入口拒绝美西握手），
	// 自动改用按目标 IP 参数直查 ipquery.io/{ip} + ProxyCheck.io/v2/{ip}（绝不直查 IPPure！）
	if iq == nil && pc == nil && ctx.Err() == nil && client.canDirectByIP() && net.ParseIP(landingIP) != nil {
		utils.Debug("批量 L2 富化代理路径失败，回退按目标 IP(%s) 直查 ipquery + proxycheck", landingIP)
		directTimeout := BatchL2DirectSourceTimeout
		directCtx, cancel := context.WithTimeout(ctx, directTimeout)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			detail, fetchErr := client.FetchIPQueryDirect(directCtx, landingIP, directTimeout)
			if fetchErr != nil {
				utils.Debug("批量 L2 富化直查 ipquery 失败(ip=%s): %v", landingIP, fetchErr)
				return
			}
			iq = detail
		}()
		go func() {
			defer wg.Done()
			detail, fetchErr := client.FetchProxyCheckDirect(directCtx, landingIP, directTimeout)
			if fetchErr != nil {
				utils.Debug("批量 L2 富化直查 proxycheck 失败(ip=%s): %v", landingIP, fetchErr)
				return
			}
			pc = detail
		}()
		wg.Wait()
		cancel()
	}

	return iq, pc, ipPureRes
}
