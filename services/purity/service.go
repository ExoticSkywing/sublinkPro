package purity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
	// BatchL2PerIPTimeout 单个唯一落地 IP 的 L2 并发查询整体超时。
	BatchL2PerIPTimeout = 6 * time.Second
	// InspectPerSourceTimeout 单节点按需深度体检单源请求超时。
	InspectPerSourceTimeout = 10 * time.Second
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

// InspectNodePurity 对单个节点执行按需深度多源纯净度体检（支持 7 天同落地 IP 缓存复用与兄弟节点联动刷新）。
// 所有外部请求强制经目标节点自身的 proxyAdapter 发出，绝不直连宿主机公网 IP。
func InspectNodePurity(ctx context.Context, nodeID int, includeScamalytics bool, forceRefresh bool) (*PurityCheckResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	node, err := loadNodeByID(nodeID)
	if err != nil {
		return nil, fmt.Errorf("查找节点失败: %w", err)
	}

	client := getDefaultClient()

	// 1. 若允许复用 7 天缓存且节点已具备有效落地 IP 与质量状态
	if !forceRefresh && strings.TrimSpace(node.LandingIP) != "" && node.QualityStatus == models.QualityStatusSuccess {
		cachedEntry, cacheErr := models.GetValidLandingIPPurityCache(node.LandingIP, models.DefaultLandingIPPurityCacheTTL)
		if cacheErr == nil && cachedEntry != nil && cachedEntry.HasL2 && (!includeScamalytics || cachedEntry.HasScamalytics) {
			if cachedReport, ok := parseCachedReport(cachedEntry.ReportJSON); ok {
				var l1 *IPPureDetail
				if node.FraudScore >= 0 {
					l1 = &IPPureDetail{
						FraudScore:    node.FraudScore,
						IsResidential: node.IsResidential,
						IsBroadcast:   node.IsBroadcast,
					}
				}
				report := FusePurityReport(buildPurityInputFromCachedReport(cachedReport, l1, true, cachedEntry.CheckedAt))
				detailJSON := models.MarshalPurityReport(report)
				siblingCount, propErr := models.PropagateLandingIPPurity(node.LandingIP, report.Score, report.Tier, detailJSON)
				if propErr != nil {
					utils.Warn("缓存命中回写同落地 IP(%s) 节点失败: %v", node.LandingIP, propErr)
				}
				if siblingCount == 0 {
					_ = models.UpdateNodeFields(node.ID, map[string]any{
						"purity_score":  report.Score,
						"purity_tier":   report.Tier,
						"purity_detail": detailJSON,
					})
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
	proxyAdapter, err := createNodeProxyAdapter(node)
	if err != nil && client.transport == nil {
		return nil, fmt.Errorf("创建节点代理失败: %w", err)
	}
	if proxyAdapter != nil {
		defer func() { _ = proxyAdapter.Close() }()
	}

	// 3. 先经节点代理拉取 L1 IPPure（双域名主备），获取实时落地 IP 与家宽/广播属性
	ipPureRes, ipPureErr := client.FetchIPPure(ctx, proxyAdapter, InspectPerSourceTimeout)
	landingIP := ""
	if ipPureRes != nil && strings.TrimSpace(ipPureRes.IP) != "" {
		landingIP = strings.TrimSpace(ipPureRes.IP)
	}
	if landingIP == "" {
		landingIP = strings.TrimSpace(node.LandingIP)
	}
	if landingIP == "" && proxyAdapter != nil {
		landingIP = strings.TrimSpace(mihomo.FetchLandingIPWithAdapter(proxyAdapter, "https://api.ipify.org", 6*time.Second))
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
		wg                sync.WaitGroup
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		detail, fetchErr := client.FetchIPQuery(ctx, proxyAdapter, landingIP, InspectPerSourceTimeout)
		if fetchErr != nil {
			utils.Debug("单节点深度体检 ipquery 失败(node=%d, ip=%s): %v", node.ID, landingIP, fetchErr)
			return
		}
		ipQueryDetail = detail
	}()
	go func() {
		defer wg.Done()
		detail, fetchErr := client.FetchProxyCheck(ctx, proxyAdapter, landingIP, InspectPerSourceTimeout)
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
			detail, skipped, reason, fetchErr := client.FetchScamalytics(ctx, proxyAdapter, landingIP, InspectPerSourceTimeout)
			if fetchErr != nil {
				utils.Debug("单节点深度体检 scamalytics 失败(node=%d, ip=%s): %v", node.ID, landingIP, fetchErr)
			}
			scamalyticsDetail = detail
			scamSkipped = skipped
			scamReason = reason
		}()
	}
	wg.Wait()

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
		return nil, errors.New("所有纯净度数据源请求失败")
	}

	report := FusePurityReport(input)
	detailJSON := models.MarshalPurityReport(report)

	// 5. 更新目标节点的质量与纯净度字段
	nodeUpdates := map[string]any{
		"landing_ip":    landingIP,
		"purity_score":  report.Score,
		"purity_tier":   report.Tier,
		"purity_detail": detailJSON,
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
		}
	} else if report.Tier != "" {
		nodeUpdates["quality_status"] = models.QualityStatusSuccess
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

// EnrichSpeedTestBatchPurity 对批量测速结果按唯一 LandingIP 去重执行 7 天缓存复用与 L2 (ipquery + ProxyCheck) 并发富化。
// 严禁在批量测速路径中调用 Scamalytics；所有 L2 外部请求强制走该落地 IP 代表节点自身的 proxyAdapter。
// allowNetwork 为 false（例如任务被取消后的部分落库）时仅走 7 天缓存复用，不发起新网络请求。
func EnrichSpeedTestBatchPurity(
	ctx context.Context,
	nodes []models.Node,
	results []models.SpeedTestResult,
	allowNetwork bool,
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
		ip        string
		indices   []int
		repNode   models.Node
		hasRep    bool
		cachedRep *PurityReport
		cachedAt  time.Time
	}

	groupOrder := make([]string, 0)
	groups := make(map[string]*ipGroup)

	for i := range results {
		r := &results[i]
		if r.QualityStatus != models.QualityStatusSuccess {
			continue
		}
		// 兜底确保 L1 初始分与档位存在
		if r.FraudScore >= 0 && (r.PurityTier == "" || r.PurityScore < 0) {
			score, tier, detail := ComputeL1Purity(r.FraudScore, r.IsResidential, r.IsBroadcast)
			r.PurityScore = score
			r.PurityTier = tier
			r.PurityDetail = detail
		}
		ip := strings.TrimSpace(r.LandingIP)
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

	// 1. 先检查 7 天 landing_ip 持久化缓存（0 网络请求）
	for _, ip := range groupOrder {
		g := groups[ip]
		cachedEntry, err := models.GetValidLandingIPPurityCache(ip, models.DefaultLandingIPPurityCacheTTL)
		if err == nil && cachedEntry != nil && cachedEntry.HasL2 {
			if cachedReport, ok := parseCachedReport(cachedEntry.ReportJSON); ok {
				g.cachedRep = &cachedReport
				g.cachedAt = cachedEntry.CheckedAt
				for _, idx := range g.indices {
					r := &results[idx]
					var l1 *IPPureDetail
					if r.FraudScore >= 0 {
						l1 = &IPPureDetail{
							FraudScore:    r.FraudScore,
							IsResidential: r.IsResidential,
							IsBroadcast:   r.IsBroadcast,
						}
					}
					fused := FusePurityReport(buildPurityInputFromCachedReport(cachedReport, l1, true, cachedEntry.CheckedAt))
					detailJSON := models.MarshalPurityReport(fused)
					r.PurityScore = fused.Score
					r.PurityTier = fused.Tier
					r.PurityDetail = detailJSON
					enrichedByIP[ip] = EnrichedIPSummary{
						Score:      fused.Score,
						Tier:       fused.Tier,
						DetailJSON: detailJSON,
					}
				}
				continue
			}
		}
		if allowNetwork && ctx.Err() == nil && g.hasRep {
			missGroups = append(missGroups, g)
		}
	}

	if len(missGroups) == 0 {
		return enrichedByIP
	}

	// 2. 缓存未命中的唯一落地 IP：限制并发 <= 8，每个 IP 仅用 1 个代表节点代理并发查询 ipquery + ProxyCheck（6s 超时）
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
				iq, pc := fetchL2ViaRepresentative(ipCtx, client, g.repNode, g.ip, BatchL2PerIPTimeout)
				cancel()

				if iq == nil && pc == nil {
					// L2 超时或均失败：优雅保留 L1 融合结果
					continue
				}

				now := time.Now().UTC()
				// 使用代表节点的结果写入 7 天缓存，同时逐条融合回填本 IP 下所有测速结果
				var cacheReport PurityReport
				var cacheDetailJSON string
				var summary EnrichedIPSummary

				mu.Lock()
				for pos, idx := range g.indices {
					r := &results[idx]
					in := PurityInput{
						FromCache: false,
						CheckedAt: now,
					}
					if r.FraudScore >= 0 {
						in.HasIPPure = true
						in.IPPure = IPPureDetail{
							FraudScore:    r.FraudScore,
							IsResidential: r.IsResidential,
							IsBroadcast:   r.IsBroadcast,
						}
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
					detailJSON := models.MarshalPurityReport(fused)
					r.PurityScore = fused.Score
					r.PurityTier = fused.Tier
					r.PurityDetail = detailJSON
					if pos == 0 {
						cacheReport = fused
						cacheDetailJSON = detailJSON
						summary = EnrichedIPSummary{
							Score:      fused.Score,
							Tier:       fused.Tier,
							DetailJSON: detailJSON,
						}
					}
				}
				enrichedByIP[g.ip] = summary
				mu.Unlock()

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
		}()
	}
	wg.Wait()

	return enrichedByIP
}

func fetchL2ViaRepresentative(
	ctx context.Context,
	client *Client,
	repNode models.Node,
	landingIP string,
	timeout time.Duration,
) (*IPQueryDetail, *ProxyCheckDetail) {
	proxyAdapter, err := createNodeProxyAdapter(repNode)
	if err != nil && client.transport == nil {
		utils.Debug("批量 L2 富化构建代表节点代理失败(node=%d, ip=%s): %v", repNode.ID, landingIP, err)
		return nil, nil
	}
	if proxyAdapter != nil {
		defer func() { _ = proxyAdapter.Close() }()
	}

	var (
		iq *IPQueryDetail
		pc *ProxyCheckDetail
		wg sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		detail, fetchErr := client.FetchIPQuery(ctx, proxyAdapter, landingIP, timeout)
		if fetchErr != nil {
			utils.Debug("批量 L2 富化 ipquery 失败(ip=%s): %v", landingIP, fetchErr)
			return
		}
		iq = detail
	}()
	go func() {
		defer wg.Done()
		detail, fetchErr := client.FetchProxyCheck(ctx, proxyAdapter, landingIP, timeout)
		if fetchErr != nil {
			utils.Debug("批量 L2 富化 proxycheck 失败(ip=%s): %v", landingIP, fetchErr)
			return
		}
		pc = detail
	}()
	wg.Wait()
	return iq, pc
}
