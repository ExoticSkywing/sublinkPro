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
	"sync/atomic"
	"time"

	"github.com/metacubex/mihomo/constant"
)

const (
	// BatchL2MaxConcurrency 批量测速后按唯一落地 IP 并发富化 L2/v2 源的最大并发度。
	BatchL2MaxConcurrency = 12
	// BatchL2ProxySourceTimeout 批量测速 L2 富化经代表节点代理回退/IPPure 补测的单源超时。
	BatchL2ProxySourceTimeout = 3500 * time.Millisecond
	// BatchL2DirectSourceTimeout 批量测速 L2 富化按目标落地 IP 直查的单源超时。
	BatchL2DirectSourceTimeout = 3500 * time.Millisecond
	// BatchL2PerIPTimeout 单个唯一落地 IP 的 L2/v2 整体超时。
	BatchL2PerIPTimeout = 10 * time.Second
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

// TargetIPInspectResponse 是独立 IP 观测台接口的返回结构。
type TargetIPInspectResponse struct {
	IP               string       `json:"ip"`
	Report           PurityReport `json:"report"`
	MatchedNodeCount int          `json:"matchedNodeCount"`
}

type adapterFactoryFunc func(node models.Node) (constant.Proxy, error)

var (
	adapterFactoryMu sync.RWMutex
	adapterFactory   adapterFactoryFunc = buildNodeProxyAdapter

	recheckPoisonedRunning atomic.Bool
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

// hasGenuineIPPureInResult 判断测速结果中的 FraudScore 是否确属真实 IPPure 探测结果（严禁把旧 L2 合成回填分当作真 IPPure！）。
func hasGenuineIPPureInResult(r *models.SpeedTestResult) bool {
	if r == nil || r.QualityStatus != models.QualityStatusSuccess || r.FraudScore < 0 {
		return false
	}
	detail := strings.TrimSpace(r.PurityDetail)
	if detail == "" {
		// 刚结束 L1 IPPure 探测、尚未写 PurityDetail 时属于真实 L1 结果
		return true
	}
	return strings.Contains(detail, `"ippure"`)
}

func extractPrimaryASNHints(in PurityInput) (asnRaw string, orgName string, asnHintType string) {
	if in.HasIPQuery {
		if strings.TrimSpace(in.IPQuery.ASN) != "" {
			asnRaw = strings.TrimSpace(in.IPQuery.ASN)
		}
		if strings.TrimSpace(in.IPQuery.Org) != "" {
			orgName = strings.TrimSpace(in.IPQuery.Org)
		} else if strings.TrimSpace(in.IPQuery.ISP) != "" {
			orgName = strings.TrimSpace(in.IPQuery.ISP)
		}
	}
	if in.HasProxyCheck {
		if asnRaw == "" && strings.TrimSpace(in.ProxyCheck.ASN) != "" {
			asnRaw = strings.TrimSpace(in.ProxyCheck.ASN)
		}
		if orgName == "" && strings.TrimSpace(in.ProxyCheck.Provider) != "" {
			orgName = strings.TrimSpace(in.ProxyCheck.Provider)
		}
	}
	for _, obs := range in.Observations {
		if obs.Status != "ok" {
			continue
		}
		if asnRaw == "" && strings.TrimSpace(obs.ASN) != "" {
			asnRaw = strings.TrimSpace(obs.ASN)
		}
		if orgName == "" && strings.TrimSpace(obs.Org) != "" {
			orgName = strings.TrimSpace(obs.Org)
		}
		if asnHintType == "" && strings.TrimSpace(obs.ASNType) != "" {
			asnHintType = strings.TrimSpace(obs.ASNType)
		}
	}
	return asnRaw, orgName, asnHintType
}

func hasSuspiciousPuritySignals(in PurityInput) bool {
	if in.HasIPQuery && (in.IPQuery.IsDatacenter || in.IPQuery.IsProxy || in.IPQuery.IsVPN || in.IPQuery.IsTor || in.IPQuery.RiskScore >= 25) {
		return true
	}
	if in.HasProxyCheck && (in.ProxyCheck.IsProxy || in.ProxyCheck.Risk >= 25 || strings.EqualFold(in.ProxyCheck.Type, "Hosting")) {
		return true
	}
	if in.CIDR != nil && (in.CIDR.ThreatListHits > 0 || in.CIDR.PublicProxyHit || in.CIDR.TorExitHit || in.CIDR.Whole24Listed || in.CIDR.NeighborsIn24 > 0 || (in.CIDR.X4BDatacenter != nil && *in.CIDR.X4BDatacenter)) {
		return true
	}
	if in.ASN != nil && (in.ASN.KnownHosting || in.ASN.AbuseMultiplier >= 2.0) {
		return true
	}
	for _, obs := range in.Observations {
		if obs.Status != "ok" {
			continue
		}
		if (obs.IsDatacenter != nil && *obs.IsDatacenter) ||
			(obs.IsProxy != nil && *obs.IsProxy) ||
			(obs.IsVPN != nil && *obs.IsVPN) ||
			(obs.IsTor != nil && *obs.IsTor) ||
			(obs.IsAbuser != nil && *obs.IsAbuser) ||
			(obs.RiskScore != nil && *obs.RiskScore >= 25) {
			return true
		}
	}
	return false
}

type lazyNodeProxy struct {
	node   models.Node
	hasRep bool
	mu     sync.Mutex
	tried  bool
	proxy  constant.Proxy
	err    error
}

func (l *lazyNodeProxy) get() (constant.Proxy, error) {
	if l == nil || !l.hasRep {
		return nil, ErrProxyAdapterRequired
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.tried {
		l.tried = true
		l.proxy, l.err = createNodeProxyAdapter(l.node)
	}
	return l.proxy, l.err
}

func (l *lazyNodeProxy) close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	p := l.proxy
	l.proxy = nil
	l.mu.Unlock()
	if p != nil {
		_ = p.Close()
	}
}

// enrichInputWithV2Signals 向 PurityInput 注入 v2 免 Key/可选 Key 多源观测、17 份 CIDR 内存雷达、ASN 画像与按需 DoH DNSBL。
func enrichInputWithV2Signals(ctx context.Context, client *Client, radar *CIDRRadar, ip string, deep bool, force bool, in *PurityInput, proxyAdapters ...constant.Proxy) {
	var resolver proxyAdapterResolver
	if len(proxyAdapters) > 0 && proxyAdapters[0] != nil {
		adapter := proxyAdapters[0]
		resolver = func() (constant.Proxy, bool) {
			return adapter, true
		}
	}
	enrichInputWithV2SignalsWithResolver(ctx, client, radar, ip, deep, force, in, resolver)
}

func enrichInputWithV2SignalsWithResolver(ctx context.Context, client *Client, radar *CIDRRadar, ip string, deep bool, force bool, in *PurityInput, proxyResolver proxyAdapterResolver) {
	if in == nil || strings.TrimSpace(ip) == "" {
		return
	}
	in.IP = strings.TrimSpace(ip)

	// 1. 本地 17 份 CIDR 内存雷达（微秒级，0 网络开销）
	if radar != nil {
		in.CIDR = radar.LookupIP(ip)
	}

	// 2. 并发拉取 v2 多源（免 Key 公开源 + 已配置的可选 API Key 源；ipapi.is 直连被拒/429 时按需经 proxyResolver 回退）
	if client != nil && client.allowV2External() {
		obs := client.fetchV2ObservationsWithProxyResolver(ctx, ip, force, proxyResolver)
		if len(obs) > 0 {
			in.Observations = append(in.Observations, obs...)
		}
	}

	// 3. 构建 ASN 画像（90+ 机房名单 + ip.guide 路由前缀 + CIDR 雷达滥用密度）
	if client != nil {
		asnRaw, orgName, asnHintType := extractPrimaryASNHints(*in)
		in.ASN = client.BuildASNProfile(ctx, radar, asnRaw, orgName, asnHintType, true)
	}

	// 4. DoH DNSBL：深度体检 / 观测台，或批量检测到可疑信号时并发查询
	if client != nil && client.allowV2External() && (deep || hasSuspiciousPuritySignals(*in)) {
		in.DNSBL = client.QueryDNSBL(ctx, ip)
	}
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

	// v2 共识始终同步 IsResidential / IsBroadcast，确保伪家宽/机房与 RIR 广播判定不被旧脏值锁定
	r.IsResidential = fused.IsResidential
	r.IsBroadcast = fused.IsBroadcast

	if !wasSuccess {
		r.QualityStatus = models.QualityStatusSuccess
		if fused.IPPure != nil {
			r.FraudScore = fused.IPPure.FraudScore
		} else {
			r.FraudScore = fused.Score
		}
	}
}

func buildRescuedNodeQualityUpdates(node models.Node, landingIP string, report PurityReport, detailJSON string, checkedAt time.Time) map[string]any {
	updates := map[string]any{
		"purity_score":   report.Score,
		"purity_tier":    report.Tier,
		"purity_detail":  detailJSON,
		"is_residential": report.IsResidential,
		"is_broadcast":   report.IsBroadcast,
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
		} else {
			updates["fraud_score"] = report.Score
		}
	} else {
		if report.IPPure != nil {
			updates["fraud_score"] = report.IPPure.FraudScore
		} else {
			updates["fraud_score"] = report.Score
		}
		if strings.TrimSpace(node.QualityFamily) == "" {
			if fam := detectIPQualityFamily(landingIP); fam != "" {
				updates["quality_family"] = fam
			}
		}
	}
	return updates
}

// InspectTargetIP 独立 IP 纯净度观测台核心入口：
// 校验公网单播 IP（防 SSRF）→ 按需命中 7 天 v2 缓存或并发全源直查（含 CIDR 雷达、ASN 滥用密度、DoH DNSBL）→ 写缓存并联动刷新库内所有共享该 LandingIP 的节点。
func InspectTargetIP(ctx context.Context, targetIP string, deep bool, force bool) (*TargetIPInspectResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed := net.ParseIP(strings.TrimSpace(targetIP))
	if parsed == nil || !models.IsPublicUnicastIP(parsed) {
		return nil, errors.New("仅支持合法公网单播 IPv4 / IPv6 地址")
	}
	ip := parsed.String()

	client := getDefaultClient()
	radar := getDefaultRadar()

	// 1. 允许复用缓存时优先命中有效 7 天 v2 缓存
	if !force {
		cachedEntry, cacheErr := models.GetValidLandingIPPurityCache(ip, models.DefaultLandingIPPurityCacheTTL)
		if cacheErr == nil && cachedEntry != nil && cachedEntry.HasL2 {
			if cachedReport, ok := parseCachedReport(cachedEntry.ReportJSON); ok && cachedReport.Version >= 2 {
				if !deep || cachedReport.DNSBL != nil || !client.allowV2External() {
					cachedReport.IP = ip
					cachedReport.FromCache = true
					detailJSON := models.MarshalPurityReport(cachedReport)
					matched, propErr := models.PropagateLandingIPPurityReport(ip, cachedReport, detailJSON)
					if propErr != nil {
						utils.Warn("IP观测台缓存命中同步节点(%s)失败: %v", ip, propErr)
					}
					return &TargetIPInspectResponse{
						IP:               ip,
						Report:           cachedReport,
						MatchedNodeCount: matched,
					}, nil
				}
			}
		}
	}

	// 2. 并发执行直连多源采集（IPQuery + ProxyCheck + 可选 Scamalytics + v2 免 Key/可选 Key 源 + CIDR 雷达 + ASN + DoH DNSBL）
	var (
		ipQueryDetail     *IPQueryDetail
		proxyCheckDetail  *ProxyCheckDetail
		scamalyticsDetail *ScamalyticsDetail
		scamSkipped       bool
		scamReason        string
		v2Obs             []models.PurityProviderObservation
	)

	var wg sync.WaitGroup
	if client.canDirectByIP() {
		wg.Add(2)
		go func() {
			defer wg.Done()
			detail, err := client.FetchIPQueryDirect(ctx, ip, v2PerSourceTimeout)
			if err != nil {
				utils.Debug("IP观测台直查 ipquery 失败(%s): %v", ip, err)
				return
			}
			ipQueryDetail = detail
		}()
		go func() {
			defer wg.Done()
			detail, err := client.FetchProxyCheckDirect(ctx, ip, v2PerSourceTimeout)
			if err != nil {
				utils.Debug("IP观测台直查 proxycheck 失败(%s): %v", ip, err)
				return
			}
			proxyCheckDetail = detail
		}()
		if deep {
			wg.Add(1)
			go func() {
				defer wg.Done()
				detail, skipped, reason, err := client.FetchScamalyticsDirect(ctx, ip, 6*time.Second)
				if err != nil {
					utils.Debug("IP观测台直查 scamalytics 失败(%s): %v", ip, err)
				}
				scamalyticsDetail = detail
				scamSkipped = skipped
				scamReason = reason
			}()
		}
	}
	if client.allowV2External() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v2Obs = client.FetchV2Observations(ctx, ip, force)
		}()
	}
	wg.Wait()

	now := time.Now().UTC()
	input := PurityInput{
		IP:                 ip,
		Observations:       v2Obs,
		ScamalyticsSkipped: scamSkipped,
		ScamalyticsReason:  scamReason,
		FromCache:          false,
		CheckedAt:          now,
	}
	// 直连按目标 IP 观测/重刷无法直调 IPPure；若既有 v2 缓存或同落地 IP 兄弟节点已存有经真实代理采集的 L1 IPPure，予以无损继承避免冲掉
	if preservedL1 := lookupGenuineV2IPPure(ip); preservedL1 != nil {
		input.HasIPPure = true
		input.IPPure = *preservedL1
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
	if radar != nil {
		input.CIDR = radar.LookupIP(ip)
	}
	asnRaw, orgName, asnHintType := extractPrimaryASNHints(input)
	input.ASN = client.BuildASNProfile(ctx, radar, asnRaw, orgName, asnHintType, true)
	if client.allowV2External() && (deep || hasSuspiciousPuritySignals(input)) {
		input.DNSBL = client.QueryDNSBL(ctx, ip)
	}

	report := FusePurityReport(input)
	if report.Tier == "" {
		return nil, errors.New("所有纯净度数据源均不可用，请稍后重试")
	}

	detailJSON := models.MarshalPurityReport(report)
	if err := models.UpsertLandingIPPurityCache(&models.LandingIPPurityCache{
		LandingIP:      ip,
		HasL2:          true,
		HasScamalytics: input.HasScamalytics,
		PurityScore:    report.Score,
		PurityTier:     report.Tier,
		BlacklistHits:  report.BlacklistHits,
		ReportJSON:     detailJSON,
		CheckedAt:      now,
	}); err != nil {
		utils.Warn("IP观测台写入落地 IP(%s) 缓存失败: %v", ip, err)
	}

	matched, propErr := models.PropagateLandingIPPurityReport(ip, report, detailJSON)
	if propErr != nil {
		utils.Warn("IP观测台同步兄弟节点(%s)失败: %v", ip, propErr)
	}

	return &TargetIPInspectResponse{
		IP:               ip,
		Report:           report,
		MatchedNodeCount: matched,
	}, nil
}

// lookupGenuineV2IPPure 从既有 v2 缓存或同落地 IP 节点报告中提取经真实代理采集过的 L1 IPPure 明细（仅限 Version>=2，杜绝旧版自中毒数据）。
func lookupGenuineV2IPPure(ip string) *IPPureDetail {
	ip = strings.TrimSpace(ip)
	if ip == "" || database.DB == nil {
		return nil
	}
	if cachedEntry, err := models.GetValidLandingIPPurityCache(ip, 30*24*time.Hour); err == nil && cachedEntry != nil {
		if rep, ok := parseCachedReport(cachedEntry.ReportJSON); ok && rep.Version >= 2 && rep.IPPure != nil {
			cp := *rep.IPPure
			return &cp
		}
	}
	var details []string
	if err := database.DB.Model(&models.Node{}).
		Where("landing_ip = ? AND COALESCE(purity_detail, '') != ''", ip).
		Limit(5).
		Pluck("purity_detail", &details).Error; err == nil {
		for _, raw := range details {
			if rep, ok := parseCachedReport(raw); ok && rep.Version >= 2 && rep.IPPure != nil {
				cp := *rep.IPPure
				return &cp
			}
		}
	}
	return nil
}

// RecheckPoisonedNodes 查找库内所有无 v2 报告或 quality_check_at 为空的唯一公网落地 IP，
// 并在后台以 3 并发批量执行 InspectTargetIP 重算与同步回写（非阻塞返回入队唯一 IP 数）。
func RecheckPoisonedNodes(_ context.Context) (int, error) {
	ips, err := models.ListLandingIPsNeedingV2Recheck()
	if err != nil {
		return 0, err
	}
	if len(ips) == 0 {
		return 0, nil
	}
	if !recheckPoisonedRunning.CompareAndSwap(false, true) {
		return len(ips), nil
	}

	go func(targets []string) {
		defer recheckPoisonedRunning.Store(false)
		const workers = 3
		jobs := make(chan string, len(targets))
		for _, ip := range targets {
			jobs <- ip
		}
		close(jobs)

		var wg sync.WaitGroup
		wCount := workers
		if len(targets) < wCount {
			wCount = len(targets)
		}
		wg.Add(wCount)
		for i := 0; i < wCount; i++ {
			go func() {
				defer wg.Done()
				for ip := range jobs {
					ipCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					if _, inspectErr := InspectTargetIP(ipCtx, ip, false, true); inspectErr != nil {
						utils.Debug("后台重测受污染 IP(%s) 失败: %v", ip, inspectErr)
					}
					cancel()
				}
			}()
		}
		wg.Wait()
		utils.Info("Purity v2 后台批量重测完成，共处理 %d 个唯一落地 IP", len(targets))
	}(ips)

	return len(ips), nil
}

// InspectNodePurity 对单个节点执行按需深度多源纯净度体检（支持 7 天同落地 IP v2 缓存复用与兄弟节点联动刷新）。
// 优先经目标节点自身的 proxyAdapter 发出请求；IPPure 永远只走节点代理，严禁无代理直连，且绝不反向用 node.FraudScore 伪造 IPPure。
func InspectNodePurity(ctx context.Context, nodeID int, includeScamalytics bool, forceRefresh bool) (*PurityCheckResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	node, err := loadNodeByID(nodeID)
	if err != nil {
		return nil, fmt.Errorf("查找节点失败: %w", err)
	}

	client := getDefaultClient()
	radar := getDefaultRadar()
	knownLandingIP := strings.TrimSpace(node.LandingIP)

	// 1. 允许复用 7 天缓存且缓存本身已是完整 v2 报告时直接复用（严禁从 node.FraudScore 伪造 IPPure！）
	if !forceRefresh && knownLandingIP != "" {
		cachedEntry, cacheErr := models.GetValidLandingIPPurityCache(knownLandingIP, models.DefaultLandingIPPurityCacheTTL)
		if cacheErr == nil && cachedEntry != nil && cachedEntry.HasL2 && (!includeScamalytics || cachedEntry.HasScamalytics) {
			if cachedReport, ok := parseCachedReport(cachedEntry.ReportJSON); ok && cachedReport.Version >= 2 {
				cachedReport.IP = knownLandingIP
				cachedReport.FromCache = true
				detailJSON := models.MarshalPurityReport(cachedReport)
				checkNow := time.Now()
				siblingCount, propErr := models.PropagateLandingIPPurityReport(knownLandingIP, cachedReport, detailJSON)
				if propErr != nil {
					utils.Warn("缓存命中回写同落地 IP(%s) 节点失败: %v", knownLandingIP, propErr)
				}
				if siblingCount == 0 {
					_ = models.UpdateNodeFields(node.ID, buildRescuedNodeQualityUpdates(node, knownLandingIP, cachedReport, detailJSON, checkNow))
					siblingCount = 1
				}
				updatedNode, _ := loadNodeByID(node.ID)
				return &PurityCheckResponse{
					Node:                updatedNode,
					Report:              cachedReport,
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
		utils.Debug("单节点深度体检构建代理失败(node=%d, ip=%s)，将回退按已知落地 IP 直查 L2/L3/v2: %v", node.ID, knownLandingIP, adapterErr)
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
		IP:                 landingIP,
		ScamalyticsSkipped: scamSkipped,
		ScamalyticsReason:  scamReason,
		FromCache:          false,
		CheckedAt:          now,
	}

	// 斩断 A·15 自中毒第 1 环：仅当真实本次 IPPure 探测成功时写入 IPPure，严禁从 node.FraudScore 反向伪造！
	if ipPureRes != nil && ipPureRes.Status == models.QualityStatusSuccess {
		input.HasIPPure = true
		input.IPPure = IPPureDetail{
			FraudScore:    ipPureRes.FraudScore,
			IsResidential: ipPureRes.IsResidential,
			IsBroadcast:   ipPureRes.IsBroadcast,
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

	// 注入 v2 多源 + CIDR 内存雷达 + ASN 滥用密度 + DoH DNSBL（保留 proxyAdapter 供 ipapi.is 遇直连被拒时回退）
	enrichInputWithV2Signals(ctx, client, radar, landingIP, true, forceRefresh, &input, proxyAdapter)

	report := FusePurityReport(input)
	if report.Tier == "" {
		if ipPureErr != nil {
			return nil, fmt.Errorf("所有纯净度数据源请求失败: %w", ipPureErr)
		}
		if adapterErr != nil {
			return nil, fmt.Errorf("所有纯净度数据源请求失败: %w", adapterErr)
		}
		return nil, errors.New("所有纯净度数据源请求失败")
	}

	detailJSON := models.MarshalPurityReport(report)

	// 5. 更新目标节点的质量与纯净度字段（以 v2 共识为准）
	checkedAtStr := models.FormatQualityCheckTime(now)
	nodeUpdates := map[string]any{
		"landing_ip":       landingIP,
		"purity_score":     report.Score,
		"purity_tier":      report.Tier,
		"purity_detail":    detailJSON,
		"quality_check_at": checkedAtStr,
		"quality_status":   models.QualityStatusSuccess,
		"is_residential":   report.IsResidential,
		"is_broadcast":     report.IsBroadcast,
	}
	if countryCode, geoErr := geoip.GetCountryISOCode(landingIP); geoErr == nil && strings.TrimSpace(countryCode) != "" {
		nodeUpdates["link_country"] = strings.ToUpper(strings.TrimSpace(countryCode))
	}
	if ipPureRes != nil && ipPureRes.Status == models.QualityStatusSuccess {
		nodeUpdates["fraud_score"] = ipPureRes.FraudScore
		if ipPureRes.Family != "" {
			nodeUpdates["quality_family"] = ipPureRes.Family
		} else if fam := detectIPQualityFamily(landingIP); fam != "" {
			nodeUpdates["quality_family"] = fam
		}
	} else {
		nodeUpdates["fraud_score"] = report.Score
		if fam := detectIPQualityFamily(landingIP); fam != "" {
			nodeUpdates["quality_family"] = fam
		}
	}

	if err := models.UpdateNodeFields(node.ID, nodeUpdates); err != nil {
		return nil, fmt.Errorf("保存节点纯净度结果失败: %w", err)
	}

	// 6. 写入 7 天 landing_ip 持久化缓存
	hasL2 := input.HasIPQuery || input.HasProxyCheck || len(input.Observations) > 0 || input.CIDR != nil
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
	siblingCount, err := models.PropagateLandingIPPurityReport(landingIP, report, detailJSON)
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
		updatedNode.IsResidential = report.IsResidential
		updatedNode.IsBroadcast = report.IsBroadcast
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
	ForceRefresh  bool                                  // 强制重测穿透：忽略 7 天 landing_ip 缓存，强制拉取最新 L2/v2 源
	OnProgress    func(completed, total int, ip string) // 可选进度回调（仅对未命中缓存的唯一落地 IP 触发：启动前 0/N，随后每完成一个触发 1/N..N/N）
}

// EnrichSpeedTestBatchPurity 对批量测速结果按唯一 LandingIP 去重执行 7 天缓存复用与 L2/v2 并发富化（兼容旧签名）。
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

// EnrichSpeedTestBatchPurityWithOptions 对批量测速结果按唯一 LandingIP 去重执行 7 天 v2 缓存复用与双路径多源并发富化。
// 严禁在批量测速路径中调用 Scamalytics；IPPure 永远只走代表节点代理且绝不反向伪造。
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
		isL1Success := hasGenuineIPPureInResult(r)
		canRescueKnownIP := opts.DetectQuality && r.DelayStatus == constants.StatusSuccess && ip != ""
		if !isL1Success && !canRescueKnownIP {
			continue
		}
		// 兜底确保真实 L1 初始分、档位与检测时间戳存在
		if isL1Success {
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
		} else if g.groupL1 == nil {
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
	radar := getDefaultRadar()
	enrichedByIP := make(map[string]EnrichedIPSummary)
	var missGroups []*ipGroup

	// 1. 先检查 7 天 landing_ip 持久化 v2 缓存（0 网络请求；ForceRefresh && AllowNetwork 时穿透缓存强制拉新）
	cacheNow := time.Now()
	for _, ip := range groupOrder {
		g := groups[ip]
		if !(opts.ForceRefresh && opts.AllowNetwork) {
			cachedEntry, err := models.GetValidLandingIPPurityCache(ip, models.DefaultLandingIPPurityCacheTTL)
			if err == nil && cachedEntry != nil && cachedEntry.HasL2 {
				if cachedReport, ok := parseCachedReport(cachedEntry.ReportJSON); ok && cachedReport.Version >= 2 {
					cachedReport.IP = ip
					cachedReport.FromCache = true
					detailJSON := models.MarshalPurityReport(cachedReport)
					for _, idx := range g.indices {
						r := &results[idx]
						applyEnrichedPurityToResult(r, ip, cachedReport, detailJSON, cacheNow)
					}
					enrichedByIP[ip] = EnrichedIPSummary{
						Score:      cachedReport.Score,
						Tier:       cachedReport.Tier,
						DetailJSON: detailJSON,
					}
					continue
				}
			}
		}
		if opts.AllowNetwork && ctx.Err() == nil && (g.hasRep || client.transport != nil || (client.canDirectByIP() && net.ParseIP(ip) != nil)) {
			missGroups = append(missGroups, g)
		}
	}

	if len(missGroups) == 0 {
		return enrichedByIP
	}

	// 2. 缓存未命中的唯一落地 IP：限制并发 <= 12，优先按目标 IP 直查 L2（失败或需补测 IPPure 时按需回退代表节点代理），
	//    再注入 v2 多源 + CIDR 雷达 + ASN 画像 + 可疑时 DoH DNSBL
	var (
		mu            sync.Mutex
		progressMu    sync.Mutex
		completedMiss atomic.Int32
		wg            sync.WaitGroup
	)

	totalMiss := len(missGroups)
	if opts.OnProgress != nil {
		progressMu.Lock()
		if ctx.Err() == nil {
			opts.OnProgress(0, totalMiss, missGroups[0].ip)
		}
		progressMu.Unlock()
	}

	workerCount := BatchL2MaxConcurrency
	if totalMiss < workerCount {
		workerCount = totalMiss
	}
	jobs := make(chan *ipGroup, totalMiss)
	for _, g := range missGroups {
		jobs <- g
	}
	close(jobs)

	processGroup := func(g *ipGroup) {
		ipCtx, cancel := context.WithTimeout(ctx, BatchL2PerIPTimeout)
		defer cancel()

		lazyProxy := &lazyNodeProxy{node: g.repNode, hasRep: g.hasRep}
		defer lazyProxy.close()

		needsIPPureRetry := g.needsL1Rescue && g.groupL1 == nil
		iq, pc, repIPPure := fetchL2ViaRepresentativeWithAdapter(ipCtx, client, g.repNode, g.hasRep, g.ip, needsIPPureRetry, lazyProxy)

		var repL1 *IPPureDetail
		if repIPPure != nil && repIPPure.Status == models.QualityStatusSuccess {
			repL1 = &IPPureDetail{
				FraudScore:    repIPPure.FraudScore,
				IsResidential: repIPPure.IsResidential,
				IsBroadcast:   repIPPure.IsBroadcast,
			}
		}

		// 构造共享 v2 补充信号（同一落地 IP 仅采集一次，避免重复调用外部源；ipapi.is 遇直连被拒/429 时惰性按需建代理回退）
		sharedInput := PurityInput{IP: g.ip}
		if iq != nil {
			sharedInput.HasIPQuery = true
			sharedInput.IPQuery = *iq
		}
		if pc != nil {
			sharedInput.HasProxyCheck = true
			sharedInput.ProxyCheck = *pc
		}
		var v2ProxyResolver proxyAdapterResolver
		if g.hasRep || client.transport != nil {
			v2ProxyResolver = func() (constant.Proxy, bool) {
				if g.hasRep {
					p, pErr := lazyProxy.get()
					if p != nil {
						return p, true
					}
					if pErr != nil && client.transport != nil {
						return nil, true
					}
					return nil, false
				}
				return nil, client.transport != nil
			}
		}
		enrichInputWithV2SignalsWithResolver(ipCtx, client, radar, g.ip, false, opts.ForceRefresh, &sharedInput, v2ProxyResolver)

		hasL2 := iq != nil || pc != nil || len(sharedInput.Observations) > 0 || sharedInput.CIDR != nil
		if !hasL2 && repL1 == nil {
			// 双路径 L2/v2 与代理 L1 均未产出新数据时：完整保留既有 L1 结果或历史保活结果，绝不覆盖！
			return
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
				IP:            g.ip,
				HasIPQuery:    sharedInput.HasIPQuery,
				IPQuery:       sharedInput.IPQuery,
				HasProxyCheck: sharedInput.HasProxyCheck,
				ProxyCheck:    sharedInput.ProxyCheck,
				Observations:  sharedInput.Observations,
				CIDR:          sharedInput.CIDR,
				ASN:           sharedInput.ASN,
				DNSBL:         sharedInput.DNSBL,
				FromCache:     false,
				CheckedAt:     now,
			}
			// 仅接受真实 IPPure 结果，绝不从历史合成 FraudScore 反向伪造！
			if hasGenuineIPPureInResult(r) {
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

	wg.Add(workerCount)
	for w := 0; w < workerCount; w++ {
		go func() {
			defer wg.Done()
			for g := range jobs {
				if ctx.Err() != nil {
					return
				}
				processGroup(g)
				if opts.OnProgress != nil {
					progressMu.Lock()
					if ctx.Err() == nil {
						done := int(completedMiss.Add(1))
						opts.OnProgress(done, totalMiss, g.ip)
					}
					progressMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()

	return enrichedByIP
}

func fetchL2ViaRepresentativeWithAdapter(
	ctx context.Context,
	client *Client,
	repNode models.Node,
	hasRep bool,
	landingIP string,
	retryIPPure bool,
	lazyProxy *lazyNodeProxy,
) (*IPQueryDetail, *ProxyCheckDetail, *mihomo.QualityCheckResult) {
	var (
		iq        *IPQueryDetail
		pc        *ProxyCheckDetail
		ipPureRes *mihomo.QualityCheckResult
	)

	// 1. Direct-First：ipquery.io/{landingIP} 与 ProxyCheck.io/v2/{landingIP} URL 已显式指定目标 IP，
	//    优先并发直查，彻底消除国内 BGP 节点在海外宿主机拨号超时的 3.5s/波空转；严禁直查 IPPure！
	if ctx.Err() == nil && client.canDirectByIP() && net.ParseIP(landingIP) != nil {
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

	// 2. 自动代理回退 + IPPure 专走代理：
	//    仅当需要补测 IPPure (retryIPPure=true) 或直查未能拿到 ipquery / proxycheck（如 429 限流、直连失败或测试仅注入代理 Transport）时，
	//    才按需构建代表节点 proxyAdapter，并仅对缺失源与 IPPure 发起代理请求。
	needIQ := iq == nil
	needPC := pc == nil
	needIPPure := retryIPPure
	if (needIQ || needPC || needIPPure) && ctx.Err() == nil && (hasRep || client.transport != nil) {
		var (
			proxyAdapter constant.Proxy
			err          error
		)
		if hasRep {
			if lazyProxy != nil {
				proxyAdapter, err = lazyProxy.get()
			} else {
				proxyAdapter, err = createNodeProxyAdapter(repNode)
				if proxyAdapter != nil {
					defer func() { _ = proxyAdapter.Close() }()
				}
			}
		}
		if err != nil && client.transport == nil {
			utils.Debug("批量 L2 富化构建代表节点代理失败(node=%d, ip=%s): %v", repNode.ID, landingIP, err)
		} else if proxyAdapter != nil || client.transport != nil {
			proxyTimeout := BatchL2ProxySourceTimeout
			proxyCtx, cancel := context.WithTimeout(ctx, proxyTimeout)
			var wg sync.WaitGroup
			if needIQ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					detail, fetchErr := client.FetchIPQuery(proxyCtx, proxyAdapter, landingIP, proxyTimeout)
					if fetchErr != nil {
						utils.Debug("批量 L2 富化代理回退 ipquery 失败(ip=%s): %v", landingIP, fetchErr)
						return
					}
					iq = detail
				}()
			}
			if needPC {
				wg.Add(1)
				go func() {
					defer wg.Done()
					detail, fetchErr := client.FetchProxyCheck(proxyCtx, proxyAdapter, landingIP, proxyTimeout)
					if fetchErr != nil {
						utils.Debug("批量 L2 富化代理回退 proxycheck 失败(ip=%s): %v", landingIP, fetchErr)
						return
					}
					pc = detail
				}()
			}
			if needIPPure {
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

	return iq, pc, ipPureRes
}
