package models

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sublink/database"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// PurityTierS 极净原生家宽
	PurityTierS = "S"
	// PurityTierA 优质家宽 / 零机房票极净专线
	PurityTierA = "A"
	// PurityTierB 干净常规主力
	PurityTierB = "B"
	// PurityTierC 普通大众机房
	PurityTierC = "C"
	// PurityTierD 高危脏 IP / 黑名单
	PurityTierD = "D"
	// PurityTierUntested 未检测
	PurityTierUntested = "untested"

	// DefaultLandingIPPurityCacheTTL 同落地 IP 纯净度持久化缓存有效期（7 天）。
	DefaultLandingIPPurityCacheTTL = 7 * 24 * time.Hour

	// QualityCheckTimeLayout 节点质量检测时间戳统一格式（与 LatencyCheckAt 一致）。
	QualityCheckTimeLayout = "2006-01-02 15:04:05"

	purityReportVersion = 2
)

// LandingIPPurityCache 按落地 IP 持久化的 7 天多源纯净度缓存表。
type LandingIPPurityCache struct {
	ID             int       `gorm:"primaryKey;autoIncrement" json:"id"`
	LandingIP      string    `gorm:"size:64;uniqueIndex;not null" json:"landingIp"`
	HasL2          bool      `gorm:"not null;default:false" json:"hasL2"`
	HasScamalytics bool      `gorm:"not null;default:false" json:"hasScamalytics"`
	PurityScore    int       `gorm:"not null;default:-1" json:"purityScore"`
	PurityTier     string    `gorm:"size:8;not null;default:''" json:"purityTier"`
	BlacklistHits  int       `gorm:"not null;default:0" json:"blacklistHits"`
	ReportJSON     string    `gorm:"type:text;not null;default:''" json:"reportJson"`
	CheckedAt      time.Time `gorm:"index" json:"checkedAt"`
	UpdatedAt      time.Time `gorm:"autoUpdateTime" json:"updatedAt"`
}

func (LandingIPPurityCache) TableName() string {
	return "landing_ip_purity_caches"
}

// IPPureDetail 记录 L1 IPPure 数据源的原始判定（仅真实来自 IPPure 探测时写入，严禁反向伪造）。
type IPPureDetail struct {
	FraudScore    int  `json:"fraudScore"`
	IsResidential bool `json:"isResidential"`
	IsBroadcast   bool `json:"isBroadcast"`
}

// IPQueryDetail 记录 L2-A ipquery.io 数据源的解析结果。
type IPQueryDetail struct {
	RiskScore    int    `json:"riskScore"`
	IsDatacenter bool   `json:"isDatacenter"`
	IsVPN        bool   `json:"isVpn"`
	IsTor        bool   `json:"isTor"`
	IsProxy      bool   `json:"isProxy"`
	IsMobile     bool   `json:"isMobile"`
	Country      string `json:"country,omitempty"`
	ASN          string `json:"asn,omitempty"`
	Org          string `json:"org,omitempty"`
	ISP          string `json:"isp,omitempty"`
}

// ProxyCheckDetail 记录 L2-B ProxyCheck.io v2 数据源的解析结果。
type ProxyCheckDetail struct {
	Risk           int    `json:"risk"`
	IsProxy        bool   `json:"isProxy"`
	Type           string `json:"type,omitempty"`
	Provider       string `json:"provider,omitempty"`
	Country        string `json:"country,omitempty"`
	ASN            string `json:"asn,omitempty"`
	DevicesAddress *int   `json:"devicesAddress,omitempty"`
	DevicesSubnet  *int   `json:"devicesSubnet,omitempty"`
}

// ScamalyticsDetail 记录 L3 Scamalytics 按需深度体检的解析结果。
type ScamalyticsDetail struct {
	Score                 int             `json:"score"`
	ResidentialProxyScore *int            `json:"residentialProxyScore,omitempty"`
	LastProxyProvider     string          `json:"lastProxyProvider,omitempty"`
	Blacklists            map[string]bool `json:"blacklists,omitempty"`
	Proxies               map[string]bool `json:"proxies,omitempty"`
}

// PurityVoteSummary 表示某类布尔特征的多源投票统计（命中数 / 明确表态总数）。
type PurityVoteSummary struct {
	Hit   int `json:"hit"`
	Total int `json:"total"`
}

// PurityGeoCountryCount 表示定位一致性分布中的单一国家票数。
type PurityGeoCountryCount struct {
	Country string `json:"country"`
	Count   int    `json:"count"`
}

// PurityGeoConsistency 表示多家族去重后的地理定位一致性与 RIR 注册国对照。
type PurityGeoConsistency struct {
	PrimaryCountry string                  `json:"primaryCountry"`
	RegCountry     string                  `json:"regCountry"`
	SupportRatio   float64                 `json:"supportRatio"`
	FamilyCount    int                     `json:"familyCount"`
	Breakdown      []PurityGeoCountryCount `json:"breakdown"`
}

// PurityASNProfile 表示所属 ASN 画像与全网相对滥用密度。
type PurityASNProfile struct {
	ASN             string  `json:"asn"`
	Name            string  `json:"name"`
	Type            string  `json:"type"`
	AbusePer10k     float64 `json:"abusePer10k"`
	AbuseMultiplier float64 `json:"abuseMultiplier"`
	CIDRHitsIn24    int     `json:"cidrHitsIn24"`
}

// PurityFactor 表示一条可解释的加分或扣分明细项。
type PurityFactor struct {
	Key    string  `json:"key"`
	Delta  float64 `json:"delta"`
	Kind   string  `json:"kind"` // "penalty" | "bonus"
	Detail string  `json:"detail"`
}

// PurityProviderItem 表示报告中展示的单个情报源状态与字段摘要。
type PurityProviderItem struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Status    string `json:"status"` // "ok" | "skipped"
	NetType   string `json:"netType"`
	RiskScore *int   `json:"riskScore"`
	Country   string `json:"country"`
	IsProxy   bool   `json:"isProxy"`
	IsVPN     bool   `json:"isVpn"`
	IsTor     bool   `json:"isTor"`
	ASN       string `json:"asn"`
	Org       string `json:"org"`
	Note      string `json:"note"`
}

// PurityDNSBLSummary 表示并发 DoH DNSBL 反查结果摘要。
type PurityDNSBLSummary struct {
	Checked int      `json:"checked"`
	Hits    []string `json:"hits"`
}

// PurityProviderObservation 表示 v2 引擎单个数据源的原始结构化观测结果（缺失字段保持 nil 绝不投阴性票）。
type PurityProviderObservation struct {
	ID         string
	Label      string
	Status     string // "ok" | "skipped"
	Weight     float64
	RiskWeight float64
	GeoFamily  string
	GeoWeight  float64
	GeoVote    bool

	NetType      string // "residential" | "mobile" | "datacenter" | "business" | ""
	IsDatacenter *bool
	IsMobile     *bool
	IsProxy      *bool
	IsVPN        *bool
	IsTor        *bool
	IsAbuser     *bool
	IsCrawler    *bool
	ResProxy     bool
	RiskScore    *int
	Country      string
	RegCountry   string
	RegWeight    float64
	ASN          string
	Org          string
	ASNType      string
	Hostname     string
	DevicesAddr  *int
	DevicesSub   *int
	Note         string
}

// PurityCIDRInput 表示 17 份 CIDR 内存雷达的查询输入。
type PurityCIDRInput struct {
	LoadedLists        int
	LoadedAddressLists int
	Hits               []string
	ThreatListHits     int
	WorstThreatPenalty float64
	Whole24Listed      bool
	X4BDatacenter      *bool
	X4BVPN             *bool
	PublicProxyHit     bool
	TorExitHit         bool
	NeighborsIn24      int
}

// PurityASNInput 表示 ASN 名单与路由前缀滥用密度查询输入。
type PurityASNInput struct {
	ASN             string
	Name            string
	Type            string // "hosting" | "cdn" | "transit" | "isp" | "mobile" | "business" | "education" | "government" | ""
	KnownHosting    bool
	KnownISP        bool
	AbusePer10k     float64
	AbuseMultiplier float64
	PrefixCount     int
	TotalIPv4       uint64
}

// PurityDNSBLInput 表示并发 DoH DNSBL 查询输入。
type PurityDNSBLInput struct {
	Checked      int
	Hits         []string
	MailHits     int
	AbuseHits    int
	TorHit       bool
	ProxyCodeHit bool
}

// PurityInput 是多源纯净度融合算法（v2 内核，向后兼容 v1 输入）的统一输入结构。
type PurityInput struct {
	IP string

	HasIPPure      bool
	IPPure         IPPureDetail
	HasIPQuery     bool
	IPQuery        IPQueryDetail
	HasProxyCheck  bool
	ProxyCheck     ProxyCheckDetail
	HasScamalytics bool
	Scamalytics    ScamalyticsDetail

	Observations []PurityProviderObservation
	CIDR         *PurityCIDRInput
	ASN          *PurityASNInput
	DNSBL        *PurityDNSBLInput

	ScamalyticsSkipped bool
	ScamalyticsReason  string
	FromCache          bool
	CheckedAt          time.Time
}

// PurityReport 是结构化多源纯净度报告 v2（同时用于 Node.PurityDetail JSON 与观测台接口响应）。
type PurityReport struct {
	Version            int                   `json:"version"`
	IP                 string                `json:"ip,omitempty"`
	Score              int                   `json:"score"`
	CleanScore         int                   `json:"cleanScore"`
	RawScore           int                   `json:"rawScore"`
	Tier               string                `json:"tier"`
	EgressGrade        string                `json:"egressGrade"`
	Verdict            string                `json:"verdict"`
	Confidence         string                `json:"confidence"`
	SourceCount        int                   `json:"sourceCount"`
	Sources            []string              `json:"sources"`
	IsResidential      bool                  `json:"isResidential"`
	IsBroadcast        bool                  `json:"isBroadcast"`
	IsNative           bool                  `json:"isNative"`
	NetworkType        string                `json:"networkType"`
	HostingVotes       PurityVoteSummary     `json:"hostingVotes"`
	ProxyVotes         PurityVoteSummary     `json:"proxyVotes"`
	GeoConsistency     *PurityGeoConsistency `json:"geoConsistency,omitempty"`
	ASNProfile         *PurityASNProfile     `json:"asnProfile,omitempty"`
	Factors            []PurityFactor        `json:"factors"`
	ProviderItems      []PurityProviderItem  `json:"providerItems"`
	CIDRHits           []string              `json:"cidrHits"`
	DNSBL              *PurityDNSBLSummary   `json:"dnsbl,omitempty"`
	BlacklistHits      int                   `json:"blacklistHits"`
	CheckedAt          string                `json:"checkedAt"`
	FromCache          bool                  `json:"fromCache"`
	ScamalyticsSkipped bool                  `json:"scamalyticsSkipped,omitempty"`
	ScamalyticsReason  string                `json:"scamalyticsReason,omitempty"`
	IPPure             *IPPureDetail         `json:"ippure,omitempty"`
	IPQuery            *IPQueryDetail        `json:"ipquery,omitempty"`
	ProxyCheck         *ProxyCheckDetail     `json:"proxycheck,omitempty"`
	Scamalytics        *ScamalyticsDetail    `json:"scamalytics,omitempty"`
}

// NormalizePurityTier 将档位字符串规范化为 "S"|"A"|"B"|"C"|"D"|"untested"；未知返回空串。
func NormalizePurityTier(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	upper := strings.ToUpper(trimmed)
	switch upper {
	case PurityTierS, PurityTierA, PurityTierB, PurityTierC, PurityTierD:
		return upper
	}
	if strings.EqualFold(trimmed, PurityTierUntested) {
		return PurityTierUntested
	}
	return ""
}

// ParsePurityTierSet 解析逗号分隔的档位列表（如 "S,A,B"）为去重集合；忽略 "all" 与非法值。
func ParsePurityTierSet(raw string) map[string]bool {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return BuildPurityTierSet(strings.Split(raw, ","))
}

// BuildPurityTierSet 从档位切片构建规范化集合；每个元素亦支持逗号分隔。
func BuildPurityTierSet(items []string) map[string]bool {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]bool, len(items))
	for _, item := range items {
		for _, part := range strings.Split(item, ",") {
			part = strings.TrimSpace(part)
			if part == "" || strings.EqualFold(part, "all") {
				continue
			}
			if norm := NormalizePurityTier(part); norm != "" {
				out[norm] = true
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func clampPurityScore(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func clampFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func boolPtr(v bool) *bool { return &v }
func intPtrVal(v int) *int { return &v }

func cloneBoolMap(src map[string]bool) map[string]bool {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]bool, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// interpKnots 在按 x 递增排序的折线节点上做分段线性插值。
func interpKnots(knots [][2]float64, x float64) float64 {
	if len(knots) == 0 {
		return 0
	}
	if x <= knots[0][0] {
		return knots[0][1]
	}
	for i := 1; i < len(knots); i++ {
		if x <= knots[i][0] {
			x0, y0 := knots[i-1][0], knots[i-1][1]
			x1, y1 := knots[i][0], knots[i][1]
			if x1 == x0 {
				return y1
			}
			return y0 + (y1-y0)*(x-x0)/(x1-x0)
		}
	}
	return knots[len(knots)-1][1]
}

// isScamalyticsServerOnlyClean 判断 Scamalytics 是否仅为纯机房基线分（5 项黑名单全 false、除 Server 外其余匿名/代理/VPN/Tor/Bot 全 false、无住宅代理分且原始分 <= 50）。
func isScamalyticsServerOnlyClean(scam *ScamalyticsDetail) bool {
	if scam == nil || scam.Score > 50 {
		return false
	}
	if scam.ResidentialProxyScore != nil && *scam.ResidentialProxyScore > 0 {
		return false
	}
	for _, hit := range scam.Blacklists {
		if hit {
			return false
		}
	}
	for k, hit := range scam.Proxies {
		if !hit {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(k), "Server") {
			return false
		}
	}
	return true
}

func isNonThreatCIDRLabel(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(lower, "datacenter") || strings.Contains(name, "机房")
}

// calibrateProviderRisk 将各厂商原始风险分折算到统一处置刻度（0-25放行 / 25-50人机验证 / 50-75加强验证 / 75-100拒绝）。
func calibrateProviderRisk(id string, raw int) float64 {
	v := clampFloat(float64(raw), 0, 100)
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "scamalytics":
		return math.Round(interpKnots([][2]float64{{0, 0}, {20, 25}, {60, 50}, {90, 75}, {100, 100}}, v))
	case "ipqs":
		return math.Round(interpKnots([][2]float64{{0, 0}, {75, 25}, {90, 75}, {100, 100}}, v))
	default:
		return v
	}
}

// riskCostCurve 将折算后的综合风险分映射为 0..1 扣分系数。
func riskCostCurve(calibrated float64) float64 {
	return interpKnots([][2]float64{{0, 0}, {25, 0.20}, {50, 0.50}, {75, 0.82}, {100, 1.0}}, clampFloat(calibrated, 0, 100))
}

func egressGradeAndVerdict(cleanScore int) (string, string) {
	switch {
	case cleanScore >= 95:
		return "S", "ultra_clean"
	case cleanScore >= 85:
		return "A", "clean"
	case cleanScore >= 70:
		return "B", "good"
	case cleanScore >= 55:
		return "C", "moderate"
	case cleanScore >= 40:
		return "D", "suspicious"
	default:
		return "F", "risky"
	}
}

func defaultProviderWeight(id string) float64 {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "ipinfo":
		return 1.3
	case "proxycheck", "abuseipdb", "ipqs":
		return 1.0
	case "ipapiis", "iplocate", "ipregistry":
		return 0.9
	case "ipapi", "ipquery", "vpnapi", "scamalytics":
		return 0.8
	case "blackbox", "shodan":
		return 0.5
	default:
		return 0.6
	}
}

func defaultProviderRiskWeight(id string) float64 {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "abuseipdb":
		return 1.2
	case "scamalytics":
		return 1.1
	case "proxycheck":
		return 1.0
	case "ipapiis":
		return 0.8
	case "ipqs":
		return 0.7
	case "ipquery":
		return 0.5
	default:
		return 0.5
	}
}

func defaultGeoFamily(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "ipsb", "geojs", "ipleak", "maxmind":
		return "maxmind"
	case "dbip", "freeipapi", "netatlas":
		return "dbip"
	case "ipapi", "ipapimirror":
		return "ipapi"
	case "ipinfo", "abuseipdb":
		return "ipinfo"
	default:
		return strings.ToLower(strings.TrimSpace(id))
	}
}

func normalizeProviderNetType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "residential", "isp", "fixed line isp", "cable/dsl/isp":
		return "residential"
	case "mobile", "wireless", "cellular":
		return "mobile"
	case "hosting", "datacenter", "server", "cloud", "cdn", "dch":
		return "datacenter"
	case "business", "commercial", "corporate", "education", "government", "enterprise":
		return "business"
	default:
		return ""
	}
}

// FusePurityReport 执行 Purity Engine v2（Egress Observatory 内核移植）多源融合与可解释加减分账单计算。
// 完全向后兼容旧版仅传 IPPure / IPQuery / ProxyCheck / Scamalytics 的调用方。
func FusePurityReport(input PurityInput) PurityReport {
	checkedAt := input.CheckedAt
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}

	report := PurityReport{
		Version:            purityReportVersion,
		IP:                 strings.TrimSpace(input.IP),
		Score:              -1,
		CleanScore:         -1,
		RawScore:           -1,
		Tier:               "",
		EgressGrade:        "",
		Verdict:            "",
		Confidence:         "low",
		Sources:            make([]string, 0, 8),
		NetworkType:        "unknown",
		Factors:            make([]PurityFactor, 0, 8),
		ProviderItems:      make([]PurityProviderItem, 0, 12),
		CIDRHits:           make([]string, 0),
		CheckedAt:          checkedAt.UTC().Format(time.RFC3339),
		FromCache:          input.FromCache,
		ScamalyticsSkipped: input.ScamalyticsSkipped,
		ScamalyticsReason:  strings.TrimSpace(input.ScamalyticsReason),
	}

	hasAnyObs := false
	for _, obs := range input.Observations {
		if obs.Status == "ok" {
			hasAnyObs = true
			break
		}
	}
	hasCIDR := input.CIDR != nil && (input.CIDR.LoadedLists > 0 || len(input.CIDR.Hits) > 0 || input.CIDR.X4BDatacenter != nil || input.CIDR.X4BVPN != nil)
	hasASN := input.ASN != nil && (strings.TrimSpace(input.ASN.ASN) != "" || input.ASN.KnownHosting || input.ASN.KnownISP || input.ASN.AbuseMultiplier > 0)
	hasDNSBL := input.DNSBL != nil && input.DNSBL.Checked > 0

	if !input.HasIPPure && !input.HasIPQuery && !input.HasProxyCheck && !input.HasScamalytics && !hasAnyObs && !hasCIDR && !hasASN && !hasDNSBL {
		return report
	}

	var (
		blacklistHits       int
		compromisedServer   bool
		isTor               bool
		isAnonOrPublicProxy bool
		hasResProxySignal   bool
		devicesAddr         *int
		devicesSub          *int
	)

	obsSeen := make(map[string]bool, len(input.Observations)+4)
	observations := make([]PurityProviderObservation, 0, len(input.Observations)+4)
	for _, obs := range input.Observations {
		id := strings.ToLower(strings.TrimSpace(obs.ID))
		if id == "" {
			continue
		}
		obs.ID = id
		obsSeen[id] = true
		observations = append(observations, obs)
	}

	sourceSet := make(map[string]bool)
	addSource := func(id string) {
		id = strings.ToLower(strings.TrimSpace(id))
		if id == "" || sourceSet[id] {
			return
		}
		sourceSet[id] = true
		report.Sources = append(report.Sources, id)
	}

	if input.HasIPPure {
		ipPure := IPPureDetail{
			FraudScore:    clampPurityScore(input.IPPure.FraudScore),
			IsResidential: input.IPPure.IsResidential,
			IsBroadcast:   input.IPPure.IsBroadcast,
		}
		report.IPPure = &ipPure
		addSource("ippure")
		nt := "datacenter"
		if ipPure.IsResidential {
			nt = "residential"
		}
		note := "L1 代理出口旁证"
		if ipPure.IsBroadcast {
			note += " · 广播"
		} else {
			note += " · 原生"
		}
		report.ProviderItems = append(report.ProviderItems, PurityProviderItem{
			ID:        "ippure",
			Label:     "IPPure (L1)",
			Status:    "ok",
			NetType:   nt,
			RiskScore: intPtrVal(ipPure.FraudScore),
			Note:      note,
		})
	}

	if input.HasIPQuery {
		iq := input.IPQuery
		iq.RiskScore = clampPurityScore(iq.RiskScore)
		iq.ASN = strings.TrimSpace(iq.ASN)
		iq.Org = strings.TrimSpace(iq.Org)
		iq.ISP = strings.TrimSpace(iq.ISP)
		iq.Country = strings.ToUpper(strings.TrimSpace(iq.Country))
		report.IPQuery = &iq
		addSource("ipquery")
		if iq.IsTor {
			isTor = true
		}
		if !obsSeen["ipquery"] {
			nt := ""
			if iq.IsDatacenter {
				nt = "datacenter"
			} else if iq.IsMobile {
				nt = "mobile"
			}
			org := iq.Org
			if org == "" {
				org = iq.ISP
			}
			observations = append(observations, PurityProviderObservation{
				ID:           "ipquery",
				Label:        "IPQuery",
				Status:       "ok",
				Weight:       0.8,
				RiskWeight:   0.5,
				GeoFamily:    "ipquery",
				GeoWeight:    1.0,
				GeoVote:      iq.Country != "",
				NetType:      nt,
				IsDatacenter: boolPtr(iq.IsDatacenter),
				IsMobile:     boolPtr(iq.IsMobile),
				IsProxy:      boolPtr(iq.IsProxy),
				IsVPN:        boolPtr(iq.IsVPN),
				IsTor:        boolPtr(iq.IsTor),
				RiskScore:    intPtrVal(iq.RiskScore),
				Country:      iq.Country,
				ASN:          iq.ASN,
				Org:          org,
			})
			obsSeen["ipquery"] = true
		}
	}

	var pcType string
	if input.HasProxyCheck {
		pc := input.ProxyCheck
		pc.Risk = clampPurityScore(pc.Risk)
		pc.Type = strings.TrimSpace(pc.Type)
		pc.Provider = strings.TrimSpace(pc.Provider)
		pc.Country = strings.ToUpper(strings.TrimSpace(pc.Country))
		pc.ASN = strings.TrimSpace(pc.ASN)
		pcType = pc.Type
		report.ProxyCheck = &pc
		addSource("proxycheck")
		if strings.EqualFold(pcType, "Compromised Server") {
			compromisedServer = true
		}
		if strings.EqualFold(pcType, "TOR") {
			isTor = true
		}
		if strings.EqualFold(pcType, "Public Proxy") || strings.EqualFold(pcType, "Web Proxy") {
			isAnonOrPublicProxy = true
		}
		if pc.IsProxy && strings.EqualFold(pcType, "VPN") && pc.Risk >= 60 {
			isAnonOrPublicProxy = true
		}
		if pc.DevicesAddress != nil {
			v := *pc.DevicesAddress
			devicesAddr = &v
		}
		if pc.DevicesSubnet != nil {
			v := *pc.DevicesSubnet
			devicesSub = &v
		}
		if !obsSeen["proxycheck"] {
			nt := normalizeProviderNetType(pcType)
			var isDC *bool
			if strings.EqualFold(pcType, "Hosting") || strings.EqualFold(pcType, "Datacenter") || strings.EqualFold(pcType, "Server") || strings.EqualFold(pcType, "Cloud") {
				isDC = boolPtr(true)
				nt = "datacenter"
			} else if nt == "residential" || nt == "mobile" || nt == "business" {
				isDC = boolPtr(false)
			}
			var isVPN *bool
			if strings.EqualFold(pcType, "VPN") {
				isVPN = boolPtr(true)
			}
			var isTorFlag *bool
			if strings.EqualFold(pcType, "TOR") {
				isTorFlag = boolPtr(true)
			} else {
				isTorFlag = boolPtr(false)
			}
			observations = append(observations, PurityProviderObservation{
				ID:           "proxycheck",
				Label:        "ProxyCheck.io",
				Status:       "ok",
				Weight:       1.0,
				RiskWeight:   1.0,
				GeoFamily:    "proxycheck",
				GeoWeight:    1.0,
				GeoVote:      pc.Country != "",
				NetType:      nt,
				IsDatacenter: isDC,
				IsProxy:      boolPtr(pc.IsProxy),
				IsVPN:        isVPN,
				IsTor:        isTorFlag,
				RiskScore:    intPtrVal(pc.Risk),
				Country:      pc.Country,
				ASN:          pc.ASN,
				Org:          pc.Provider,
				DevicesAddr:  pc.DevicesAddress,
				DevicesSub:   pc.DevicesSubnet,
				Note:         pcType,
			})
			obsSeen["proxycheck"] = true
		}
	}

	if input.HasScamalytics {
		scam := ScamalyticsDetail{
			Score:             clampPurityScore(input.Scamalytics.Score),
			LastProxyProvider: strings.TrimSpace(input.Scamalytics.LastProxyProvider),
			Blacklists:        cloneBoolMap(input.Scamalytics.Blacklists),
			Proxies:           cloneBoolMap(input.Scamalytics.Proxies),
		}
		if input.Scamalytics.ResidentialProxyScore != nil {
			rps := clampPurityScore(*input.Scamalytics.ResidentialProxyScore)
			scam.ResidentialProxyScore = &rps
		}
		report.Scamalytics = &scam
		addSource("scamalytics")
		for _, hit := range scam.Blacklists {
			if hit {
				blacklistHits++
			}
		}
		if scam.Proxies["Tor Exit Node"] {
			isTor = true
		}
		if scam.Proxies["Public Proxy"] || scam.Proxies["Web Proxy"] {
			isAnonOrPublicProxy = true
		}
		if scam.Proxies["Anonymizing VPN"] && scam.Score >= 50 {
			isAnonOrPublicProxy = true
		}
		if !obsSeen["scamalytics"] {
			var isDC *bool
			if v, exists := scam.Proxies["Server"]; exists {
				isDC = boolPtr(v)
			}
			var isProxy *bool
			if scam.Proxies["Public Proxy"] || scam.Proxies["Web Proxy"] {
				isProxy = boolPtr(true)
			} else if _, exists := scam.Proxies["Public Proxy"]; exists {
				isProxy = boolPtr(false)
			}
			var isVPN *bool
			if v, exists := scam.Proxies["Anonymizing VPN"]; exists {
				isVPN = boolPtr(v)
			}
			var isTorFlag *bool
			if v, exists := scam.Proxies["Tor Exit Node"]; exists {
				isTorFlag = boolPtr(v)
			}
			nt := ""
			if isDC != nil && *isDC {
				nt = "datacenter"
			}
			note := ""
			if scam.ResidentialProxyScore != nil && *scam.ResidentialProxyScore > 0 {
				note = fmt.Sprintf("ResProxy %d", *scam.ResidentialProxyScore)
				if *scam.ResidentialProxyScore >= 50 {
					hasResProxySignal = true
				}
			}
			observations = append(observations, PurityProviderObservation{
				ID:           "scamalytics",
				Label:        "Scamalytics",
				Status:       "ok",
				Weight:       0.8,
				RiskWeight:   1.1,
				GeoVote:      false,
				NetType:      nt,
				IsDatacenter: isDC,
				IsProxy:      isProxy,
				IsVPN:        isVPN,
				IsTor:        isTorFlag,
				RiskScore:    intPtrVal(scam.Score),
				Note:         note,
			})
			obsSeen["scamalytics"] = true
		}
	}

	// ---------- 1. 聚合多源投票、定位家族、注册国、ASN 与风险分 ----------
	type voteBucket struct {
		hitW   float64
		clearW float64
		hit    int
		total  int
		by     []string
	}
	var (
		hostingVote voteBucket
		proxyVote   voteBucket
		vpnVote     voteBucket
		torVote     voteBucket
		abuserVote  voteBucket
		mobileHits  int
		resHits     int
		bizHits     int
	)
	recordVote := func(b *voteBucket, val *bool, w float64, obsDirect bool, name string) {
		if val == nil {
			return
		}
		if w <= 0 {
			w = 0.6
		}
		b.total++
		if *val {
			b.hit++
			if obsDirect {
				cw := clampFloat(w, 0.05, 0.95)
				b.hitW += cw / (1.0 - cw)
			} else {
				b.hitW += w
			}
			if name != "" {
				b.by = append(b.by, name)
			}
		} else {
			b.clearW += w
		}
	}
	voteRatio := func(b voteBucket) float64 {
		if b.hitW <= 0 {
			return 0
		}
		return b.hitW / (b.hitW + b.clearW)
	}

	type geoFamilyVote struct {
		country string
		weight  float64
		label   string
	}
	geoFamilies := make(map[string]geoFamilyVote)
	regVotes := make(map[string]float64)

	type riskEntry struct {
		id  string
		by  string
		raw int
		cal float64
		w   float64
	}
	riskEntries := make([]riskEntry, 0, len(observations)+2)

	var (
		inferredASN     string
		inferredASNName string
		inferredASNType string
	)

	okObsCount := 0
	for _, obs := range observations {
		label := strings.TrimSpace(obs.Label)
		if label == "" {
			label = obs.ID
		}
		if obs.Status != "ok" {
			report.ProviderItems = append(report.ProviderItems, PurityProviderItem{
				ID:     obs.ID,
				Label:  label,
				Status: "skipped",
				Note:   obs.Note,
			})
			continue
		}

		okObsCount++
		addSource(obs.ID)
		w := obs.Weight
		if w <= 0 {
			w = defaultProviderWeight(obs.ID)
		}
		rw := obs.RiskWeight
		if rw <= 0 {
			rw = defaultProviderRiskWeight(obs.ID)
		}
		nt := normalizeProviderNetType(obs.NetType)
		if nt == "" && obs.IsDatacenter != nil && *obs.IsDatacenter {
			nt = "datacenter"
		} else if nt == "" && obs.IsMobile != nil && *obs.IsMobile {
			nt = "mobile"
		}

		// 明确缺失字段保持 nil 绝不投阴性票
		dcFlag := obs.IsDatacenter
		if dcFlag == nil && nt != "" {
			if nt == "datacenter" {
				dcFlag = boolPtr(true)
			} else if nt == "residential" || nt == "mobile" || nt == "business" {
				dcFlag = boolPtr(false)
			}
		}
		recordVote(&hostingVote, dcFlag, w, false, label)
		recordVote(&proxyVote, obs.IsProxy, w, false, label)
		recordVote(&vpnVote, obs.IsVPN, w, false, label)
		recordVote(&torVote, obs.IsTor, w, false, label)
		recordVote(&abuserVote, obs.IsAbuser, w, false, label)

		if obs.IsTor != nil && *obs.IsTor {
			isTor = true
		}
		if obs.ResProxy {
			hasResProxySignal = true
		}
		switch nt {
		case "residential":
			resHits++
		case "mobile":
			mobileHits++
		case "business":
			bizHits++
		}

		if obs.DevicesAddr != nil && devicesAddr == nil {
			v := *obs.DevicesAddr
			devicesAddr = &v
		}
		if obs.DevicesSub != nil && devicesSub == nil {
			v := *obs.DevicesSub
			devicesSub = &v
		}

		if obs.RiskScore != nil {
			raw := clampPurityScore(*obs.RiskScore)
			cal := calibrateProviderRisk(obs.ID, raw)
			// 消除纯机房静态身份基线分在 fraud_risk 中的重复扣分
			if obs.ID == "proxycheck" && report.ProxyCheck != nil &&
				!report.ProxyCheck.IsProxy &&
				strings.EqualFold(report.ProxyCheck.Type, "Hosting") &&
				report.ProxyCheck.Risk <= 35 {
				if cal > 14.0 {
					cal = 14.0
				}
			}
			if obs.ID == "scamalytics" && isScamalyticsServerOnlyClean(report.Scamalytics) {
				cal = round1(float64(report.Scamalytics.Score) * 0.45)
			}
			riskEntries = append(riskEntries, riskEntry{
				id:  obs.ID,
				by:  label,
				raw: raw,
				cal: cal,
				w:   rw,
			})
		}

		cc := strings.ToUpper(strings.TrimSpace(obs.Country))
		if len(cc) == 2 && obs.GeoVote {
			fam := obs.GeoFamily
			if fam == "" {
				fam = defaultGeoFamily(obs.ID)
			}
			gw := obs.GeoWeight
			if gw <= 0 {
				gw = 1.0
			}
			if prev, exists := geoFamilies[fam]; !exists || gw > prev.weight {
				geoFamilies[fam] = geoFamilyVote{country: cc, weight: gw, label: label}
			}
		}
		if rc := strings.ToUpper(strings.TrimSpace(obs.RegCountry)); len(rc) == 2 {
			regW := obs.RegWeight
			if regW <= 0 {
				regW = 0.8
			}
			regVotes[rc] += regW
		}
		if inferredASN == "" && strings.TrimSpace(obs.ASN) != "" {
			inferredASN = normalizeASNString(obs.ASN)
		}
		if inferredASNName == "" && strings.TrimSpace(obs.Org) != "" {
			inferredASNName = strings.TrimSpace(obs.Org)
		}
		if inferredASNType == "" && strings.TrimSpace(obs.ASNType) != "" {
			inferredASNType = strings.ToLower(strings.TrimSpace(obs.ASNType))
		}

		var itemRisk *int
		if obs.RiskScore != nil {
			v := clampPurityScore(*obs.RiskScore)
			itemRisk = &v
		}
		report.ProviderItems = append(report.ProviderItems, PurityProviderItem{
			ID:        obs.ID,
			Label:     label,
			Status:    "ok",
			NetType:   nt,
			RiskScore: itemRisk,
			Country:   cc,
			IsProxy:   obs.IsProxy != nil && *obs.IsProxy,
			IsVPN:     obs.IsVPN != nil && *obs.IsVPN,
			IsTor:     obs.IsTor != nil && *obs.IsTor,
			ASN:       normalizeASNString(obs.ASN),
			Org:       strings.TrimSpace(obs.Org),
			Note:      strings.TrimSpace(obs.Note),
		})
	}

	// CIDR 内存雷达票与命中聚合
	var (
		cidrThreatHits    int
		cidrWorstPenalty  float64
		cidrNeighborsIn24 int
		cidrCleanNeigh    bool
		cidrWhole24Listed bool
		x4bDatacenterHit  bool
	)
	if input.CIDR != nil {
		if len(input.CIDR.Hits) > 0 {
			for _, h := range input.CIDR.Hits {
				if isNonThreatCIDRLabel(h) {
					continue
				}
				report.CIDRHits = append(report.CIDRHits, h)
			}
			sort.Strings(report.CIDRHits)
		}
		cidrThreatHits = input.CIDR.ThreatListHits
		cidrWorstPenalty = input.CIDR.WorstThreatPenalty
		cidrNeighborsIn24 = input.CIDR.NeighborsIn24
		cidrWhole24Listed = input.CIDR.Whole24Listed
		if input.CIDR.LoadedAddressLists >= 4 && cidrNeighborsIn24 == 0 && !cidrWhole24Listed {
			cidrCleanNeigh = true
		}
		if input.CIDR.X4BDatacenter != nil {
			if *input.CIDR.X4BDatacenter {
				x4bDatacenterHit = true
				recordVote(&hostingVote, boolPtr(true), 0.7, false, "X4BNet Datacenter")
			} else {
				recordVote(&hostingVote, boolPtr(false), 0.25, false, "X4BNet Datacenter")
			}
		}
		if input.CIDR.X4BVPN != nil {
			if *input.CIDR.X4BVPN {
				recordVote(&vpnVote, boolPtr(true), 0.7, false, "X4BNet VPN")
			} else {
				recordVote(&vpnVote, boolPtr(false), 0.2, false, "X4BNet VPN")
			}
		}
		if input.CIDR.PublicProxyHit {
			recordVote(&proxyVote, boolPtr(true), 0.85, true, "公开代理 CIDR")
			isAnonOrPublicProxy = true
		}
		if input.CIDR.TorExitHit {
			recordVote(&torVote, boolPtr(true), 0.95, true, "Tor Exit CIDR")
			isTor = true
		}
		if cidrThreatHits > 0 {
			blacklistHits += cidrThreatHits
		}
	}

	// DNSBL 聚合
	var (
		dnsblMailHits  int
		dnsblAbuseHits int
	)
	if input.DNSBL != nil && input.DNSBL.Checked > 0 {
		hits := make([]string, len(input.DNSBL.Hits))
		copy(hits, input.DNSBL.Hits)
		sort.Strings(hits)
		report.DNSBL = &PurityDNSBLSummary{
			Checked: input.DNSBL.Checked,
			Hits:    hits,
		}
		dnsblMailHits = input.DNSBL.MailHits
		dnsblAbuseHits = input.DNSBL.AbuseHits
		if input.DNSBL.TorHit {
			recordVote(&torVote, boolPtr(true), 0.95, true, "dan.me.uk Tor")
			isTor = true
		}
		if input.DNSBL.ProxyCodeHit {
			recordVote(&proxyVote, boolPtr(true), 0.9, true, "DroneBL Proxy")
		}
		if dnsblAbuseHits > 0 {
			blacklistHits += dnsblAbuseHits
		}
	}

	// ASN 画像整合
	var (
		asnKnownHosting bool
		asnKnownISP     bool
		asnAbusePer10k  float64
		asnAbuseMult    float64
		asnType         = inferredASNType
		asnCode         = inferredASN
		asnName         = inferredASNName
	)
	if input.ASN != nil {
		if strings.TrimSpace(input.ASN.ASN) != "" {
			asnCode = normalizeASNString(input.ASN.ASN)
		}
		if strings.TrimSpace(input.ASN.Name) != "" {
			asnName = strings.TrimSpace(input.ASN.Name)
		}
		if strings.TrimSpace(input.ASN.Type) != "" {
			asnType = strings.ToLower(strings.TrimSpace(input.ASN.Type))
		}
		asnKnownHosting = input.ASN.KnownHosting
		asnKnownISP = input.ASN.KnownISP
		asnAbusePer10k = round1(input.ASN.AbusePer10k)
		asnAbuseMult = round1(input.ASN.AbuseMultiplier)
	}
	if asnCode != "" || asnName != "" || asnAbuseMult > 0 || cidrNeighborsIn24 > 0 {
		report.ASNProfile = &PurityASNProfile{
			ASN:             asnCode,
			Name:            asnName,
			Type:            asnType,
			AbusePer10k:     asnAbusePer10k,
			AbuseMultiplier: asnAbuseMult,
			CIDRHitsIn24:    cidrNeighborsIn24,
		}
	}

	// 定位一致性与 RIR 注册国统计
	var (
		primaryCountry string
		regCountry     string
		geoSupport     float64
		geoBreakdown   []PurityGeoCountryCount
	)
	if len(geoFamilies) > 0 {
		countryW := make(map[string]float64)
		countryCnt := make(map[string]int)
		totalGeoW := 0.0
		for _, fv := range geoFamilies {
			countryW[fv.country] += fv.weight
			countryCnt[fv.country]++
			totalGeoW += fv.weight
		}
		type countryRankItem struct {
			cc    string
			w     float64
			count int
		}
		ranked := make([]countryRankItem, 0, len(countryW))
		for cc, w := range countryW {
			ranked = append(ranked, countryRankItem{cc: cc, w: w, count: countryCnt[cc]})
		}
		sort.Slice(ranked, func(i, j int) bool {
			if ranked[i].w != ranked[j].w {
				return ranked[i].w > ranked[j].w
			}
			if ranked[i].count != ranked[j].count {
				return ranked[i].count > ranked[j].count
			}
			return ranked[i].cc < ranked[j].cc
		})
		primaryCountry = ranked[0].cc
		if totalGeoW > 0 {
			geoSupport = math.Round((ranked[0].w/totalGeoW)*1000) / 1000
		}
		geoBreakdown = make([]PurityGeoCountryCount, 0, len(ranked))
		for _, r := range ranked {
			geoBreakdown = append(geoBreakdown, PurityGeoCountryCount{
				Country: r.cc,
				Count:   r.count,
			})
		}
	}
	if len(regVotes) > 0 {
		bestW := -1.0
		for rc, w := range regVotes {
			if w > bestW || (w == bestW && rc < regCountry) {
				bestW = w
				regCountry = rc
			}
		}
	}
	if len(geoBreakdown) > 0 || regCountry != "" {
		report.GeoConsistency = &PurityGeoConsistency{
			PrimaryCountry: primaryCountry,
			RegCountry:     regCountry,
			SupportRatio:   geoSupport,
			FamilyCount:    len(geoFamilies),
			Breakdown:      geoBreakdown,
		}
	}

	// 汇总代理/VPN 综合投票展示
	combinedProxyHit := proxyVote.hit
	combinedProxyTotal := proxyVote.total
	if vpnVote.hit > combinedProxyHit || (vpnVote.hit == combinedProxyHit && vpnVote.total > combinedProxyTotal) {
		combinedProxyHit = vpnVote.hit
		combinedProxyTotal = vpnVote.total
	}
	report.HostingVotes = PurityVoteSummary{Hit: hostingVote.hit, Total: hostingVote.total}
	report.ProxyVotes = PurityVoteSummary{Hit: combinedProxyHit, Total: combinedProxyTotal}

	// 判定网络类型（家宽 / 移动 / 机房 / 商业）与是否机房
	hostingE := voteRatio(hostingVote)
	proxyE := voteRatio(proxyVote)
	vpnE := voteRatio(vpnVote)
	torE := voteRatio(torVote)
	abuserE := voteRatio(abuserVote)
	anonE := math.Max(proxyE, vpnE)

	isHostingASN := asnKnownHosting || asnType == "hosting" || asnType == "cdn"
	isResidentialVote := resHits > 0 || mobileHits > 0 || (input.HasIPPure && input.IPPure.IsResidential) || asnKnownISP || asnType == "isp" || asnType == "mobile"
	// 仅共识机房（机房 ASN / X4BNet 机房段 / 加权占比>=45% / >=2 源机房且无家宽票 / 非住宅且命中机房票）触发机房硬封顶与禁入 S/A，
	// 避免真实家宽 ISP（如 HiNet AS3462）因单个弱源的少数派 1 票误报被错误压到 B 档！
	isDatacenter := isHostingASN || x4bDatacenterHit || hostingE >= 0.45 || (hostingVote.hit >= 2 && resHits == 0 && mobileHits == 0) || (!isResidentialVote && hostingVote.hit > 0)

	var (
		isResidential bool
		networkType   = "unknown"
	)
	switch {
	case isDatacenter:
		networkType = "datacenter"
		isResidential = false
	case mobileHits > 0 && mobileHits >= resHits:
		networkType = "mobile"
		isResidential = true
	case resHits > 0 || (input.HasIPPure && input.IPPure.IsResidential):
		networkType = "residential"
		isResidential = true
	case bizHits > 0 || asnType == "business" || asnType == "education" || asnType == "government":
		networkType = "business"
		isResidential = false
	case asnKnownISP || asnType == "isp":
		networkType = "residential"
		isResidential = true
	case asnType == "mobile":
		networkType = "mobile"
		isResidential = true
	case input.HasIPPure && !input.IPPure.IsResidential && okObsCount == 0:
		// 纯 L1 回退（无多源机房投票）：视为非住宅普通/商业线路而非实锤机房
		networkType = "business"
		isResidential = false
	}

	// 判定原生 vs 广播（绝不将“未知”默判为原生机房！）
	var (
		isBroadcast bool
		isNative    bool
		rirNative   bool
	)
	if regCountry != "" && primaryCountry != "" {
		if regCountry == primaryCountry {
			isBroadcast = false
			isNative = true
			rirNative = true
		} else {
			isBroadcast = true
			isNative = false
		}
	} else if input.HasIPPure {
		isBroadcast = input.IPPure.IsBroadcast
		if !isBroadcast && (!isDatacenter || geoSupport >= 0.90) {
			isNative = true
		}
	} else {
		isBroadcast = false
		isNative = false
	}

	// 检查 IPQuery / ProxyCheck / 多源强匿名代理实锤
	if report.IPQuery != nil {
		if (report.IPQuery.IsProxy || report.IPQuery.IsVPN) &&
			report.IPQuery.RiskScore >= 65 &&
			(report.IPPure == nil || report.IPPure.FraudScore >= 40) {
			isAnonOrPublicProxy = true
		}
	}
	if proxyE >= 0.65 && proxyVote.hit >= 2 {
		isAnonOrPublicProxy = true
	}

	// 纯净家宽校准：真实 IPPure <= 15 且家宽且零机房票/零黑名单/零代理实锤时，对偏激 L2 风险分降权避免误伤干净家宽
	cleanResidentialCalib := report.IPPure != nil &&
		report.IPPure.FraudScore <= 15 &&
		report.IPPure.IsResidential &&
		!isDatacenter &&
		blacklistHits == 0 &&
		!compromisedServer &&
		!isTor &&
		!isAnonOrPublicProxy

	// 将 Scamalytics 住宅代理分并入风险分条目（保持既有 mild/strict 校准）
	if report.Scamalytics != nil && report.Scamalytics.ResidentialProxyScore != nil && *report.Scamalytics.ResidentialProxyScore > 0 {
		rps := *report.Scamalytics.ResidentialProxyScore
		if rps >= 50 && !cleanResidentialCalib && !isResidential {
			// 非纯净家宽且 Scamalytics 住宅代理分 >= 50，计入明确住宅代理信号票
			recordVote(&proxyVote, boolPtr(true), 0.85, false, "Scamalytics ResProxy")
			hasResProxySignal = true
			if rps >= 75 {
				isAnonOrPublicProxy = true
			}
		}
		for i := range riskEntries {
			if riskEntries[i].id != "scamalytics" {
				continue
			}
			scamEff := riskEntries[i].raw
			if blacklistHits == 0 && report.Scamalytics.Score <= 5 && isResidential {
				contrib := int(math.Round(float64(rps) * 0.42))
				if contrib > 25 {
					contrib = 25
				}
				if contrib > scamEff {
					scamEff = contrib
				}
			} else {
				contrib := int(math.Round(float64(rps) * 0.68))
				if contrib < 30 {
					contrib = 30
				}
				if contrib > 75 {
					contrib = 75
				}
				if contrib > scamEff {
					scamEff = contrib
				}
				riskEntries[i].w = 1.4
			}
			riskEntries[i].raw = scamEff
			riskEntries[i].cal = calibrateProviderRisk("scamalytics", scamEff)
		}
		// 同步刷新可能被住宅代理票更新后的综合代理比例与展示统计
		proxyE = voteRatio(proxyVote)
		anonE = math.Max(proxyE, vpnE)
		if proxyVote.hit > report.ProxyVotes.Hit || (proxyVote.hit == report.ProxyVotes.Hit && proxyVote.total > report.ProxyVotes.Total) {
			report.ProxyVotes = PurityVoteSummary{Hit: proxyVote.hit, Total: proxyVote.total}
		}
	}
	// 当仅 L1 IPPure 存在、处于纯净家宽校准或分数 >= 25 时，将真实 IPPure 分数加入风险融合
	if report.IPPure != nil && (len(riskEntries) == 0 || cleanResidentialCalib || report.IPPure.FraudScore >= 25) {
		w := 0.8
		if cleanResidentialCalib {
			for i := range riskEntries {
				if (riskEntries[i].id == "ipquery" || riskEntries[i].id == "proxycheck") &&
					riskEntries[i].raw > report.IPPure.FraudScore+25 {
					riskEntries[i].w = 0.08
				}
				if riskEntries[i].id == "scamalytics" && report.Scamalytics != nil && report.Scamalytics.Score <= 5 {
					riskEntries[i].w = 0.35
				}
			}
			w = 1.2
		}
		ipPureCal := float64(report.IPPure.FraudScore)
		if !isBroadcast && report.ProxyVotes.Hit == 0 && report.IPPure.FraudScore <= 40 {
			ipPureCal = round1(float64(report.IPPure.FraudScore) * 0.65)
		}
		riskEntries = append(riskEntries, riskEntry{
			id:  "ippure",
			by:  "IPPure",
			raw: report.IPPure.FraudScore,
			cal: ipPureCal,
			w:   w,
		})
	}

	// 计算综合风险分（(1-m)*weightedMean + m*max，防止 0 分把高风险拉平）
	var (
		hasRisk      bool
		blendedRisk  float64
		rawRiskScore int
	)
	if len(riskEntries) > 0 {
		hasRisk = true
		sumW := 0.0
		sumWV := 0.0
		maxWeighted := 0.0
		for _, e := range riskEntries {
			sumW += e.w
			sumWV += e.cal * e.w
			cappedW := math.Min(1.0, e.w)
			if e.cal*cappedW > maxWeighted {
				maxWeighted = e.cal * cappedW
			}
		}
		mean := sumWV / sumW
		m := 0.4 * math.Min(1.0, math.Sqrt(3.0/float64(len(riskEntries))))
		blendedRisk = (1.0-m)*mean + m*maxWeighted
		rawRiskScore = clampPurityScore(int(math.Round(blendedRisk)))
	}

	// ---------- 2. 分类加减分账单（Egress Observatory 内核：基准 92 + 加分(<=10) - 各类封顶扣分） ----------
	const (
		baseCleanScore = 92.0
		bonusCap       = 10.0
	)
	var (
		penAnon       float64
		penAbuse      float64
		penNeighbours float64
		penNetwork    float64
		penGeo        float64
		totalBonus    float64
	)
	addPenalty := func(cat *float64, key string, pts float64, detail string) {
		pts = round1(pts)
		if pts <= 0.1 {
			return
		}
		*cat += pts
		report.Factors = append(report.Factors, PurityFactor{
			Key:    key,
			Delta:  -pts,
			Kind:   "penalty",
			Detail: detail,
		})
	}
	addBonus := func(key string, pts float64, detail string) {
		pts = round1(pts)
		if pts <= 0.1 {
			return
		}
		totalBonus += pts
		report.Factors = append(report.Factors, PurityFactor{
			Key:    key,
			Delta:  pts,
			Kind:   "bonus",
			Detail: detail,
		})
	}

	// 2.1 网络类型与机房画像（对齐 egress-observatory 真实机房权重，封顶 15）
	if isDatacenter {
		dcPts := 0.0
		detailParts := make([]string, 0, 3)
		if hostingVote.hit > 0 {
			dcPts = 14.0 * hostingE
			detailParts = append(detailParts, fmt.Sprintf("%d/%d 源判机房", hostingVote.hit, hostingVote.total))
		} else {
			dcPts = 12.0
		}
		if isHostingASN {
			if hostingE < 0.8 {
				dcPts += 2.0
			}
			if asnCode != "" {
				detailParts = append(detailParts, fmt.Sprintf("已知机房 ASN %s", asnCode))
			} else {
				detailParts = append(detailParts, "已知机房 ASN")
			}
		}
		if x4bDatacenterHit {
			detailParts = append(detailParts, "X4BNet 机房段")
		}
		addPenalty(&penNetwork, "hosting", math.Min(15.0, dcPts), strings.Join(detailParts, " · "))
	} else if hostingVote.hit > 0 {
		// 少数派机房误报（如真家宽 ISP 仅 1 弱源标记）：按比例轻扣且由知名运营商 ASN 缓冲 20%，不触发机房硬封顶
		pts := 12.0 * hostingE
		if asnKnownISP {
			pts *= 0.8
		}
		addPenalty(&penNetwork, "hosting", pts, fmt.Sprintf("%d/%d 源少数标记机房（运营商共识缓冲）", hostingVote.hit, hostingVote.total))
	}
	// 伪家宽冲突（自称或部分源判家宽，但所属 ASN 为机房/CDN）
	if isHostingASN && ((input.HasIPPure && input.IPPure.IsResidential) || resHits > 0) {
		detail := "存在家宽标记，但宣告方为机房/CDN ASN"
		if asnCode != "" {
			detail = fmt.Sprintf("存在家宽标记，但 %s 为机房/CDN 网络", asnCode)
		}
		addPenalty(&penNetwork, "hosting_res_conflict", 5.0, detail)
	}

	// 2.2 匿名化（Tor / Proxy / VPN，上限 50）
	if isTor || torE > 0 {
		effTorE := torE
		if isTor && effTorE < 1.0 {
			effTorE = 1.0
		}
		addPenalty(&penAnon, "tor_exit", 40.0*effTorE, "命中 Tor 出口节点特征")
	}
	vpnPts := 24.0 * vpnE
	proxyPts := 26.0 * proxyE
	if vpnPts > 0 || proxyPts > 0 {
		combined := math.Max(vpnPts, proxyPts) + 0.5*math.Min(vpnPts, proxyPts)
		detailParts := make([]string, 0, 2)
		if proxyVote.hit > 0 {
			detailParts = append(detailParts, fmt.Sprintf("代理 %d/%d", proxyVote.hit, proxyVote.total))
		}
		if vpnVote.hit > 0 {
			detailParts = append(detailParts, fmt.Sprintf("VPN %d/%d", vpnVote.hit, vpnVote.total))
		}
		if hasResProxySignal {
			detailParts = append(detailParts, "含住宅代理特征")
		}
		addPenalty(&penAnon, "proxy_vpn", combined, strings.Join(detailParts, " · "))
	}

	// 2.3 滥用、欺诈分与黑名单（上限 55）
	if hasRisk && blendedRisk > 0 {
		overlap := math.Max(anonE, math.Max(torE, 0.5*hostingE))
		riskK := 1.0 - 0.40*overlap
		riskPts := 30.0 * riskCostCurve(blendedRisk) * riskK
		detail := fmt.Sprintf("综合折算分 %d（%d 源融合）", rawRiskScore, len(riskEntries))
		addPenalty(&penAbuse, "fraud_risk", riskPts, detail)
	}
	if abuserE > 0 {
		addPenalty(&penAbuse, "blacklist_hit", 10.0*abuserE, fmt.Sprintf("滥用标记 %d/%d", abuserVote.hit, abuserVote.total))
	}
	if blacklistHits > 0 || compromisedServer || dnsblMailHits > 0 {
		blPts := 0.0
		blParts := make([]string, 0, 3)
		if cidrThreatHits > 0 {
			worst := cidrWorstPenalty
			if worst <= 0 {
				worst = 8.0
			}
			blPts += worst + 2.0*float64(cidrThreatHits-1)
			blParts = append(blParts, fmt.Sprintf("威胁列表 %d 项", cidrThreatHits))
		}
		if dnsblAbuseHits > 0 || dnsblMailHits > 0 {
			dnsblPts := 0.0
			if dnsblAbuseHits > 0 {
				dnsblPts += float64(dnsblAbuseHits * 8)
			}
			if dnsblMailHits > 0 {
				if isDatacenter {
					// 机房 IP 命中反滥用/垃圾邮件策略表（如 S5H / Barracuda）代表前任租户存在历史滥用共振，软扣分加重但不触发 D·75 一票死刑
					dnsblPts += 10.0 + 5.0*float64(dnsblMailHits-1)
				} else {
					// 住宅 / 运营商宽带命中单一历史邮件表（如动态拨号残留记录）作温和软扣分
					dnsblPts += 8.0 + 4.0*float64(dnsblMailHits-1)
				}
			}
			blPts += math.Min(22.0, dnsblPts)
			if dnsblAbuseHits > 0 && dnsblMailHits == 0 {
				blParts = append(blParts, fmt.Sprintf("高危 DNSBL %d 项", dnsblAbuseHits))
			} else if dnsblAbuseHits == 0 {
				blParts = append(blParts, fmt.Sprintf("历史信誉 DNSBL %d 项", dnsblMailHits))
			} else {
				blParts = append(blParts, fmt.Sprintf("DNSBL %d 项", dnsblAbuseHits+dnsblMailHits))
			}
		}
		if report.Scamalytics != nil {
			scamHits := 0
			for _, hit := range report.Scamalytics.Blacklists {
				if hit {
					scamHits++
				}
			}
			if scamHits > 0 {
				blPts += 15.0 + 4.0*float64(scamHits-1)
				blParts = append(blParts, fmt.Sprintf("Scamalytics 黑名单 %d 项", scamHits))
			}
		}
		if compromisedServer {
			blPts += 15.0
			blParts = append(blParts, "Compromised Server")
		}
		if blPts > 0 {
			addPenalty(&penAbuse, "blacklist_hit", math.Min(30.0, blPts), strings.Join(blParts, " · "))
		}
	}

	// 2.4 邻居与 ASN 滥用密度（上限 25；对 0 邻居与 1~2 极低邻居干净子网启用阶梯缓冲，消除单邻居 10.8 分断层）
	if asnAbuseMult >= 2.0 {
		pts := 3.0
		switch {
		case asnAbuseMult >= 50:
			pts = 12.0
		case asnAbuseMult >= 15:
			pts = 9.0
		case asnAbuseMult >= 5:
			pts = 6.0
		}
		bufferNote := ""
		if blacklistHits == 0 && dnsblMailHits == 0 && anonE == 0 && abuserE == 0 {
			if cidrCleanNeigh {
				pts = math.Min(4.0, pts*0.35)
				bufferNote = " · 干净 /24 缓冲"
			} else if hasCIDR && !cidrWhole24Listed && cidrNeighborsIn24 > 0 && cidrNeighborsIn24 <= 2 {
				pts = math.Min(5.5, pts*0.50)
				bufferNote = " · 低噪 /24 阶梯缓冲"
			}
		}
		detail := fmt.Sprintf("全网平均 %.1fx（%.1f / 万 IP）%s", asnAbuseMult, asnAbusePer10k, bufferNote)
		if asnCode != "" {
			detail = fmt.Sprintf("%s · %s", asnCode, detail)
		}
		addPenalty(&penNeighbours, "asn_abuse", pts, detail)
	}
	if cidrWhole24Listed {
		addPenalty(&penNeighbours, "blacklist_hit", 15.0, "所属 /24 整段列入威胁黑名单")
	} else if cidrNeighborsIn24 > 0 {
		nbPts := 1.5
		switch {
		case cidrNeighborsIn24 >= 30:
			nbPts = 14.0
		case cidrNeighborsIn24 >= 10:
			nbPts = 10.0
		case cidrNeighborsIn24 >= 3:
			nbPts = 6.0
		case cidrNeighborsIn24 == 2:
			nbPts = 3.0
		}
		addPenalty(&penNeighbours, "asn_abuse", nbPts, fmt.Sprintf("同 /24 邻居 %d 个地址近期上榜", cidrNeighborsIn24))
	}

	// 2.5 原生与定位一致性（上限 10）
	if isBroadcast {
		detail := "广播 / 跨区宣告 IP"
		if regCountry != "" && primaryCountry != "" {
			detail = fmt.Sprintf("RIR 注册国 %s 与多库定位 %s 不一致", regCountry, primaryCountry)
		}
		bcPts := 6.0
		if isDatacenter {
			bcPts = 9.0
		}
		addPenalty(&penGeo, "geo_mismatch", bcPts, detail)
	} else if len(geoBreakdown) > 1 && geoSupport > 0 && geoSupport < 0.85 {
		pts := clampFloat(6.0*(0.85-geoSupport)/0.35, 0.5, 5.0)
		parts := make([]string, 0, len(geoBreakdown))
		for _, item := range geoBreakdown {
			parts = append(parts, fmt.Sprintf("%s×%d", item.Country, item.Count))
		}
		addPenalty(&penGeo, "geo_mismatch", pts, "多库定位分歧："+strings.Join(parts, " · "))
	}

	// 2.6 正面加分项（总上限 10）
	if cidrCleanNeigh {
		addBonus("clean_neighbors", 2.0, fmt.Sprintf("/24 同段在 %d 份威胁表中 0 邻居上榜", input.CIDR.LoadedAddressLists))
	}
	if devicesAddr != nil && *devicesAddr >= 1 && *devicesAddr <= 3 &&
		devicesSub != nil && *devicesSub < 100 &&
		anonE < 0.5 && !isTor && networkType != "mobile" {
		detail := fmt.Sprintf("地址设备估计 %d · 同段 %d", *devicesAddr, *devicesSub)
		addBonus("exclusive_ip", 2.0, detail)
	}
	if !isDatacenter && blacklistHits == 0 && dnsblMailHits == 0 && !isTor && anonE < 0.15 {
		if asnAbuseMult > 0 && asnAbuseMult < 0.5 {
			pts := round1(2.0 + 1.0*clampFloat((0.5-asnAbuseMult)/0.4, 0, 1))
			addBonus("clean_asn", pts, fmt.Sprintf("低滥用运营商网络（全网 %.1fx）", asnAbuseMult))
		} else if asnKnownISP {
			addBonus("clean_asn", 2.0, "知名正规运营商接入网络")
		}
	}
	if rirNative && geoSupport >= 0.90 {
		addBonus("native_rir", 2.0, fmt.Sprintf("RIR 注册国与多库定位一致 (%s)", primaryCountry))
	}

	// 置信度有效源计数（同步参与原生高纯机房精细门禁判定）
	totalActiveSources := len(report.Sources)
	if hasCIDR {
		totalActiveSources++
	}
	if hasDNSBL {
		totalActiveSources++
	}

	// ---------- 3. 合成 cleanScore 与 risk score（去一刀切 66 硬封顶 + 风险信号渐进压缩 + 高危托底） ----------
	totalPenalty := math.Min(50.0, penAnon) +
		math.Min(55.0, penAbuse) +
		math.Min(25.0, penNeighbours) +
		math.Min(28.0, penNetwork) +
		math.Min(10.0, penGeo)
	cappedBonus := math.Min(bonusCap, totalBonus)

	cleanScore := clampPurityScore(int(math.Round(baseCleanScore + cappedBonus - totalPenalty)))
	// 极净高置信原生机房准入：原生非广播 + 定位一致 >= 90% + 0 代理票 + 0 一级黑名单 + 0 历史 DNSBL + 0 滥用标记 + >= 6 源验证
	cleanNativeDatacenter := isDatacenter &&
		isNative &&
		!isBroadcast &&
		geoSupport >= 0.90 &&
		report.ProxyVotes.Hit == 0 &&
		blacklistHits == 0 &&
		dnsblMailHits == 0 &&
		abuserE == 0 &&
		!isTor &&
		!isAnonOrPublicProxy &&
		totalActiveSources >= 6
	// 彻底移除旧版所有非原生机房全部硬拍平在 cleanScore=66（93 个节点同分 B·34 扎堆）的一刀切常数封顶：
	// - 信源不足（<6 源，未跑完 CIDR/DNSBL/RIR 多源验证）的低置信机房维持 <=66（score >= 34）防漏入高纯池；
	// - 多源高置信（>=6 源）的非原生/广播/有瑕疵机房在 >56 区间按 0.50 斜率单调平滑映射至 56..69（score 自然分布在 31..44 梯度），既完整保留优劣区分度，又严防跨区广播或瑕疵机房混入 <30 AI/TikTok 精选池。
	if isDatacenter && !cleanNativeDatacenter {
		if totalActiveSources < 6 {
			if cleanScore > 66 {
				cleanScore = 66
			}
		} else if cleanScore > 56 {
			compressed := 56 + int(math.Round(0.50*float64(cleanScore-56)))
			if compressed > 69 {
				compressed = 69
			}
			cleanScore = compressed
		}
	}
	// 当仅有一个 L1 IPPure 源时（如初测或迁移回填），避免 92 基准把低分/中分拉偏，与 L1 分数平滑对齐
	if input.HasIPPure && okObsCount == 0 && !hasCIDR && !hasASN && !hasDNSBL {
		expectedClean := clampPurityScore(100 - input.IPPure.FraudScore)
		if isBroadcast {
			bRisk := input.IPPure.FraudScore + 8
			if bRisk < 22 {
				bRisk = 22
			}
			expectedClean = clampPurityScore(100 - bRisk)
		}
		cleanScore = expectedClean
	}

	score := clampPurityScore(100 - cleanScore)

	// 风险下限托底（同步更新 cleanScore 保持 score + cleanScore == 100 恒等）
	if isBroadcast && score < 22 {
		score = 22
	}
	if isAnonOrPublicProxy && score < 60 {
		score = 60
	}
	if blacklistHits >= 1 || compromisedServer {
		effectiveHits := blacklistHits
		if effectiveHits < 1 {
			effectiveHits = 1
		}
		floor := 75 + (effectiveHits-1)*7
		if floor > 95 {
			floor = 95
		}
		if score < floor {
			score = floor
		}
	}
	if isTor && score < 85 {
		score = 85
	}
	score = clampPurityScore(score)
	cleanScore = clampPurityScore(100 - score)

	// 互斥五档判定（机房严禁入 S 档；存在历史 DNSBL 记录不入 S 档；仅极净高置信原生机房且 score < 30 允许入 A 档）
	tier := PurityTierD
	switch {
	case score >= 75 || blacklistHits >= 1 || compromisedServer || isTor:
		tier = PurityTierD
	case !isDatacenter && isResidential && !isBroadcast && blacklistHits == 0 && dnsblMailHits == 0 && !isTor && !isAnonOrPublicProxy && score <= 15:
		tier = PurityTierS
	case blacklistHits == 0 && !isTor && !isAnonOrPublicProxy &&
		((!isDatacenter && ((isResidential && score <= 30) || (!isResidential && !isBroadcast && score < 30))) ||
			(cleanNativeDatacenter && score < 30)):
		tier = PurityTierA
	case blacklistHits == 0 && !isTor && !isAnonOrPublicProxy && score <= 48:
		tier = PurityTierB
	case blacklistHits == 0 && !isTor && score <= 74:
		tier = PurityTierC
	default:
		tier = PurityTierD
	}

	egressGrade, verdict := egressGradeAndVerdict(cleanScore)

	// 置信度计算
	anonVotes := combinedProxyTotal
	if hostingVote.total > anonVotes {
		anonVotes = hostingVote.total
	}
	confidence := "low"
	switch {
	case totalActiveSources >= 6 && anonVotes >= 3:
		confidence = "high"
	case totalActiveSources >= 3 && anonVotes >= 2:
		confidence = "medium"
	}

	// 账单排序：扣分按绝对值降序在前，加分按值降序在后
	sort.SliceStable(report.Factors, func(i, j int) bool {
		if report.Factors[i].Kind != report.Factors[j].Kind {
			return report.Factors[i].Kind == "penalty"
		}
		return math.Abs(report.Factors[i].Delta) > math.Abs(report.Factors[j].Delta)
	})

	report.RawScore = rawRiskScore
	if !hasRisk {
		report.RawScore = score
	}
	report.Score = score
	report.CleanScore = cleanScore
	report.Tier = tier
	report.EgressGrade = egressGrade
	report.Verdict = verdict
	report.Confidence = confidence
	report.SourceCount = totalActiveSources
	report.IsResidential = isResidential
	report.IsBroadcast = isBroadcast
	report.IsNative = isNative
	report.NetworkType = networkType
	report.BlacklistHits = blacklistHits
	return report
}

func normalizeASNString(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "AS") {
		fields := strings.Fields(upper)
		if len(fields) > 0 {
			return fields[0]
		}
		return upper
	}
	// 纯数字 ASN 补齐 AS 前缀
	allDigits := true
	for _, ch := range trimmed {
		if ch < '0' || ch > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return "AS" + trimmed
	}
	return trimmed
}

// MarshalPurityReport 将纯净度报告序列化为紧凑 JSON。
func MarshalPurityReport(report PurityReport) string {
	b, err := json.Marshal(report)
	if err != nil {
		return ""
	}
	return string(b)
}

// ComputeL1Purity 使用 L1 IPPure 指标计算基础五档纯净度，供测速初始化与迁移 0045 存量回填共用。
func ComputeL1Purity(fraudScore int, isResidential, isBroadcast bool, checkedAt time.Time) (int, string, string) {
	report := FusePurityReport(PurityInput{
		HasIPPure: true,
		IPPure: IPPureDetail{
			FraudScore:    fraudScore,
			IsResidential: isResidential,
			IsBroadcast:   isBroadcast,
		},
		CheckedAt: checkedAt,
	})
	return report.Score, report.Tier, MarshalPurityReport(report)
}

// FormatQualityCheckTime 将时间格式化为节点质量检测时间字符串（与 LatencyCheckAt 一致的本地时间格式）。
func FormatQualityCheckTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(time.Local).Format(QualityCheckTimeLayout)
}

func parseQualityTimestampString(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	if parsed, err := time.ParseInLocation(QualityCheckTimeLayout, trimmed, time.Local); err == nil {
		return parsed, true
	}
	if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return parsed, true
	}
	if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return parsed, true
	}
	return time.Time{}, false
}

// ParseQualityCheckTime 优先解析节点 QualityCheckAt，缺失时回退解析 purityDetail JSON 中的 checkedAt。
func ParseQualityCheckTime(qualityCheckAt string, purityDetail string) (time.Time, bool) {
	if parsed, ok := parseQualityTimestampString(qualityCheckAt); ok {
		return parsed, true
	}
	trimmedDetail := strings.TrimSpace(purityDetail)
	if trimmedDetail == "" {
		return time.Time{}, false
	}
	var detail struct {
		CheckedAt string `json:"checkedAt"`
	}
	if err := json.Unmarshal([]byte(trimmedDetail), &detail); err != nil {
		return time.Time{}, false
	}
	return parseQualityTimestampString(detail.CheckedAt)
}

// ShouldSkipNodeQualityCheck 判断节点是否在质量免测有效期内，可跳过重复质量检测（仅核对延迟与落地 IP）。
func ShouldSkipNodeQualityCheck(node Node, ttl time.Duration, now time.Time) bool {
	if ttl <= 0 {
		return false
	}
	if node.QualityStatus != QualityStatusSuccess {
		return false
	}
	if node.FraudScore < 0 || node.PurityScore < 0 || strings.TrimSpace(node.PurityTier) == "" {
		return false
	}
	if strings.TrimSpace(node.LandingIP) == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	checkedAt, ok := ParseQualityCheckTime(node.QualityCheckAt, node.PurityDetail)
	if !ok {
		return false
	}
	return now.Sub(checkedAt) < ttl
}

// GetValidLandingIPPurityCache 查询在 maxAge 内有效的落地 IP 纯净度持久化缓存；未命中或过期返回 (nil, nil)。
func GetValidLandingIPPurityCache(landingIP string, maxAge time.Duration) (*LandingIPPurityCache, error) {
	ip := strings.TrimSpace(landingIP)
	if ip == "" || database.DB == nil {
		return nil, nil
	}
	if maxAge <= 0 {
		maxAge = DefaultLandingIPPurityCacheTTL
	}
	var entry LandingIPPurityCache
	err := database.DB.Where("landing_ip = ?", ip).First(&entry).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	if entry.CheckedAt.IsZero() || time.Since(entry.CheckedAt) > maxAge {
		return nil, nil
	}
	return &entry, nil
}

// UpsertLandingIPPurityCache 写入或刷新指定落地 IP 的 7 天纯净度缓存。
func UpsertLandingIPPurityCache(entry *LandingIPPurityCache) error {
	if entry == nil || database.DB == nil {
		return nil
	}
	entry.LandingIP = strings.TrimSpace(entry.LandingIP)
	if entry.LandingIP == "" {
		return nil
	}
	if entry.CheckedAt.IsZero() {
		entry.CheckedAt = time.Now().UTC()
	}
	entry.UpdatedAt = time.Now().UTC()
	return database.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "landing_ip"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"has_l2",
			"has_scamalytics",
			"purity_score",
			"purity_tier",
			"blacklist_hits",
			"report_json",
			"checked_at",
			"updated_at",
		}),
	}).Create(entry).Error
}
