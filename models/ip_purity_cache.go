package models

import (
	"encoding/json"
	"math"
	"strings"
	"sublink/database"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// PurityTierS 极净原生家宽
	PurityTierS = "S"
	// PurityTierA 优质家宽 / 极净原生机房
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

	purityReportVersion = 1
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

// IPPureDetail 记录 L1 IPPure 数据源的原始判定。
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
	ASN          string `json:"asn,omitempty"`
	Org          string `json:"org,omitempty"`
	ISP          string `json:"isp,omitempty"`
}

// ProxyCheckDetail 记录 L2-B ProxyCheck.io v2 数据源的解析结果。
type ProxyCheckDetail struct {
	Risk     int    `json:"risk"`
	IsProxy  bool   `json:"isProxy"`
	Type     string `json:"type,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// ScamalyticsDetail 记录 L3 Scamalytics 按需深度体检的解析结果。
type ScamalyticsDetail struct {
	Score                 int             `json:"score"`
	ResidentialProxyScore *int            `json:"residentialProxyScore,omitempty"`
	LastProxyProvider     string          `json:"lastProxyProvider,omitempty"`
	Blacklists            map[string]bool `json:"blacklists,omitempty"`
	Proxies               map[string]bool `json:"proxies,omitempty"`
}

// PurityInput 是五档多源纯净度融合算法的输入结构。
type PurityInput struct {
	HasIPPure      bool
	IPPure         IPPureDetail
	HasIPQuery     bool
	IPQuery        IPQueryDetail
	HasProxyCheck  bool
	ProxyCheck     ProxyCheckDetail
	HasScamalytics bool
	Scamalytics    ScamalyticsDetail

	ScamalyticsSkipped bool
	ScamalyticsReason  string
	FromCache          bool
	CheckedAt          time.Time
}

// PurityReport 是结构化多源纯净度报告（同时用于 Node.PurityDetail JSON 与体检接口响应）。
type PurityReport struct {
	Version            int                `json:"version"`
	Score              int                `json:"score"`
	RawScore           int                `json:"rawScore"`
	Tier               string             `json:"tier"`
	Sources            []string           `json:"sources"`
	BlacklistHits      int                `json:"blacklistHits"`
	CheckedAt          string             `json:"checkedAt"`
	FromCache          bool               `json:"fromCache"`
	ScamalyticsSkipped bool               `json:"scamalyticsSkipped,omitempty"`
	ScamalyticsReason  string             `json:"scamalyticsReason,omitempty"`
	IPPure             *IPPureDetail      `json:"ippure,omitempty"`
	IPQuery            *IPQueryDetail     `json:"ipquery,omitempty"`
	ProxyCheck         *ProxyCheckDetail  `json:"proxycheck,omitempty"`
	Scamalytics        *ScamalyticsDetail `json:"scamalytics,omitempty"`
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

// FusePurityReport 执行五档 (S/A/B/C/D) 多源 IP 纯净度融合与风险校准。
func FusePurityReport(input PurityInput) PurityReport {
	checkedAt := input.CheckedAt
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}

	report := PurityReport{
		Version:            purityReportVersion,
		Score:              -1,
		RawScore:           -1,
		Tier:               "",
		Sources:            make([]string, 0, 4),
		CheckedAt:          checkedAt.UTC().Format(time.RFC3339),
		FromCache:          input.FromCache,
		ScamalyticsSkipped: input.ScamalyticsSkipped,
		ScamalyticsReason:  strings.TrimSpace(input.ScamalyticsReason),
	}

	if !input.HasIPPure && !input.HasIPQuery && !input.HasProxyCheck && !input.HasScamalytics {
		return report
	}

	var (
		isBroadcast         bool
		effectiveRes        bool
		blacklistHits       int
		compromisedServer   bool
		isTor               bool
		isAnonOrPublicProxy bool
	)

	if input.HasIPPure {
		ipPure := IPPureDetail{
			FraudScore:    clampPurityScore(input.IPPure.FraudScore),
			IsResidential: input.IPPure.IsResidential,
			IsBroadcast:   input.IPPure.IsBroadcast,
		}
		report.IPPure = &ipPure
		report.Sources = append(report.Sources, "ippure")
		isBroadcast = ipPure.IsBroadcast
		effectiveRes = ipPure.IsResidential
	}

	if input.HasIPQuery {
		iq := input.IPQuery
		iq.RiskScore = clampPurityScore(iq.RiskScore)
		report.IPQuery = &iq
		report.Sources = append(report.Sources, "ipquery")
		if !input.HasIPPure {
			effectiveRes = !iq.IsDatacenter || iq.IsMobile
		}
		if iq.IsTor {
			isTor = true
		}
	}

	var pcType string
	if input.HasProxyCheck {
		pc := input.ProxyCheck
		pc.Risk = clampPurityScore(pc.Risk)
		pc.Type = strings.TrimSpace(pc.Type)
		pc.Provider = strings.TrimSpace(pc.Provider)
		pcType = pc.Type
		report.ProxyCheck = &pc
		report.Sources = append(report.Sources, "proxycheck")
		if !input.HasIPPure && !input.HasIPQuery {
			effectiveRes = strings.EqualFold(pcType, "Residential") || strings.EqualFold(pcType, "Wireless")
		}
		if strings.EqualFold(pcType, "Compromised Server") {
			compromisedServer = true
		}
		if strings.EqualFold(pcType, "TOR") {
			isTor = true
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
		report.Sources = append(report.Sources, "scamalytics")
		for _, hit := range scam.Blacklists {
			if hit {
				blacklistHits++
			}
		}
		if scam.Proxies["Tor Exit Node"] {
			isTor = true
		}
	}

	// 实锤公开/高危匿名代理判定（避免 ASN 级 is_vpn 误伤极净原生机房如 DMIT/Misaka/HGC DIA）
	if report.Scamalytics != nil {
		if report.Scamalytics.Proxies["Public Proxy"] || report.Scamalytics.Proxies["Web Proxy"] {
			isAnonOrPublicProxy = true
		}
		if report.Scamalytics.Proxies["Anonymizing VPN"] && report.Scamalytics.Score >= 50 {
			isAnonOrPublicProxy = true
		}
	}
	if report.ProxyCheck != nil {
		if strings.EqualFold(pcType, "Public Proxy") || strings.EqualFold(pcType, "Web Proxy") {
			isAnonOrPublicProxy = true
		}
		if report.ProxyCheck.IsProxy && strings.EqualFold(pcType, "VPN") && report.ProxyCheck.Risk >= 60 {
			isAnonOrPublicProxy = true
		}
	}
	if report.IPQuery != nil {
		if (report.IPQuery.IsProxy || report.IPQuery.IsVPN) &&
			report.IPQuery.RiskScore >= 65 &&
			(report.IPPure == nil || report.IPPure.FraudScore >= 40) {
			isAnonOrPublicProxy = true
		}
	}

	// 纯净家宽校准标志：IPPure <= 15 且家宽且无黑名单/Tor/公开代理实锤时，对偏激 L2 源降权避免误伤干净家宽
	cleanResidentialCalib := report.IPPure != nil &&
		report.IPPure.FraudScore <= 15 &&
		report.IPPure.IsResidential &&
		blacklistHits == 0 &&
		!compromisedServer &&
		!isTor &&
		!isAnonOrPublicProxy

	var weightedSum float64
	var totalWeight float64

	if report.IPPure != nil {
		w := 0.40
		weightedSum += float64(report.IPPure.FraudScore) * w
		totalWeight += w
	}

	if report.IPQuery != nil {
		w := 0.25
		if cleanResidentialCalib && report.IPQuery.RiskScore > report.IPPure.FraudScore+25 {
			w = 0.05
		}
		weightedSum += float64(report.IPQuery.RiskScore) * w
		totalWeight += w
	}

	if report.ProxyCheck != nil {
		w := 0.20
		if cleanResidentialCalib && report.ProxyCheck.Risk > report.IPPure.FraudScore+25 {
			w = 0.04
		}
		weightedSum += float64(report.ProxyCheck.Risk) * w
		totalWeight += w
	}

	if report.Scamalytics != nil {
		scamEffective := report.Scamalytics.Score
		w := 0.15
		if report.Scamalytics.ResidentialProxyScore != nil && *report.Scamalytics.ResidentialProxyScore > 0 {
			rps := *report.Scamalytics.ResidentialProxyScore
			if blacklistHits == 0 && report.Scamalytics.Score <= 5 && effectiveRes {
				contrib := int(math.Round(float64(rps) * 0.42))
				if contrib > 25 {
					contrib = 25
				}
				if contrib > scamEffective {
					scamEffective = contrib
				}
			} else {
				contrib := int(math.Round(float64(rps) * 0.68))
				if contrib < 30 {
					contrib = 30
				}
				if contrib > 75 {
					contrib = 75
				}
				if contrib > scamEffective {
					scamEffective = contrib
				}
				w = 0.25
			}
		}
		weightedSum += float64(scamEffective) * w
		totalWeight += w
	}

	rawScore := 0
	if totalWeight > 0 {
		rawScore = clampPurityScore(int(math.Round(weightedSum / totalWeight)))
	}

	// 风险下限托底（Floor Clamping）
	score := rawScore
	if isBroadcast {
		broadcastScore := score + 8
		if broadcastScore < 22 {
			broadcastScore = 22
		}
		if broadcastScore > 95 {
			broadcastScore = 95
		}
		score = broadcastScore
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

	// 互斥五档判定
	tier := PurityTierD
	switch {
	case score >= 75 || blacklistHits >= 1 || compromisedServer || isTor:
		tier = PurityTierD
	case effectiveRes && !isBroadcast && blacklistHits == 0 && !isTor && !isAnonOrPublicProxy && score <= 15:
		tier = PurityTierS
	case blacklistHits == 0 && !isTor && !isAnonOrPublicProxy &&
		((effectiveRes && score <= 35) || (!effectiveRes && !isBroadcast && rawScore <= 20 && score <= 35)):
		tier = PurityTierA
	case blacklistHits == 0 && !isTor && !isAnonOrPublicProxy && score <= 50:
		tier = PurityTierB
	case blacklistHits == 0 && !isTor && score <= 74:
		tier = PurityTierC
	default:
		tier = PurityTierD
	}

	report.RawScore = rawScore
	report.Score = score
	report.Tier = tier
	report.BlacklistHits = blacklistHits
	return report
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
