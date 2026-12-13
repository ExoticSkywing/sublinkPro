package scheduler

import (
	"sublink/models"
	"time"
)

// SpeedTestConfig 测速任务配置（隔离各任务参数，避免并发覆盖）
// 每个检测任务拥有独立的配置实例，完全避免共享状态
type SpeedTestConfig struct {
	// 执行器配置（local=本机直连，remote=远端探针）
	ExecutorType  string
	ProbeURL      string
	ProbeToken    string
	ProbeProxyURL string

	// 测速URL配置
	SpeedTestURL   string        // 速度测试URL
	LatencyTestURL string        // 延迟测试URL
	Timeout        time.Duration // 超时时间

	// 模式配置
	Mode          string // 检测模式：tcp / mihomo
	DetectCountry bool   // 是否检测落地IP国家
	LandingIPURL  string // 落地IP查询接口URL

	// 并发配置
	LatencyConcurrency int // 延迟测试并发数(0=自动)
	SpeedConcurrency   int // 速度测试并发数

	// 高级选项
	IncludeHandshake    bool   // 延迟是否包含握手时间
	SpeedRecordMode     string // 速度记录模式：average/peak
	PeakSampleInterval  int    // 峰值采样间隔(ms)
	PersistHost         bool   // 是否持久化Host映射
	PreserveSpeedResult bool   // TCP模式保留速度测试结果

	// 流量统计开关
	TrafficByGroup  bool // 按分组统计流量
	TrafficBySource bool // 按来源统计流量
	TrafficByNode   bool // 按节点统计流量

	// 节点质量检测
	DetectQuality       bool   // 是否检测节点质量
	QualityCheckURL     string // 质量检测API URL
	SkipTestedQuality   bool   // 是否智能跳过有效期内已测质量节点（仅核对延迟与落地 IP）
	QualityCacheDays    int    // 节点质量免测有效期天数（默认 7 天）
	ForceQualityRecheck bool   // 本次强制重测所有节点质量（忽略有效期内免测缓存）

	DetectUnlock    bool
	UnlockProviders []string
}

// SpeedTestConfigFromProfile 从策略构建配置（并发安全）
// 每次调用返回独立的配置实例，完全避免全局状态共享
func SpeedTestConfigFromProfile(profile *models.NodeCheckProfile) *SpeedTestConfig {
	timeout := time.Duration(profile.Timeout) * time.Second
	if timeout == 0 {
		timeout = 5 * time.Second
	}

	latencyURL := profile.LatencyURL
	if latencyURL == "" {
		latencyURL = profile.TestURL
	}

	landingIPURL := profile.LandingIPURL
	if landingIPURL == "" {
		landingIPURL = "https://api.ipify.org"
	}

	speedRecordMode := profile.SpeedRecordMode
	if speedRecordMode == "" {
		speedRecordMode = "average"
	}

	peakSampleInterval := profile.PeakSampleInterval
	if peakSampleInterval == 0 {
		peakSampleInterval = 100
	}

	persistHostStr, _ := models.GetSetting("speed_test_persist_host")
	persistHost := persistHostStr == "true"

	return &SpeedTestConfig{
		ExecutorType:        models.NormalizeNodeCheckExecutorType(profile.ExecutorType),
		ProbeURL:            profile.ProbeURL,
		ProbeToken:          profile.ProbeToken,
		ProbeProxyURL:       profile.ProbeProxyURL,
		SpeedTestURL:        profile.TestURL,
		LatencyTestURL:      latencyURL,
		Timeout:             timeout,
		Mode:                profile.Mode,
		DetectCountry:       profile.DetectCountry,
		LandingIPURL:        landingIPURL,
		LatencyConcurrency:  profile.LatencyConcurrency,
		SpeedConcurrency:    profile.SpeedConcurrency,
		IncludeHandshake:    profile.IncludeHandshake,
		SpeedRecordMode:     speedRecordMode,
		PeakSampleInterval:  peakSampleInterval,
		PersistHost:         persistHost,
		PreserveSpeedResult: profile.PreserveSpeedResult,
		TrafficByGroup:      profile.TrafficByGroup,
		TrafficBySource:     profile.TrafficBySource,
		TrafficByNode:       profile.TrafficByNode,
		DetectQuality:       profile.DetectQuality,
		QualityCheckURL:     profile.QualityCheckURL,
		SkipTestedQuality:   profile.SkipTestedQuality,
		QualityCacheDays:    models.NormalizeQualityCacheDays(profile.QualityCacheDays),
		ForceQualityRecheck: false,
		DetectUnlock:        profile.DetectUnlock,
		UnlockProviders:     models.NormalizeUnlockProviders(profile.GetUnlockProviders()),
	}
}
