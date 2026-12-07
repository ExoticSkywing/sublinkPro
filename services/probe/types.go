package probe

import (
	"errors"
	"sublink/models"
	"sublink/services/mihomo"
)

const (
	// ProbeVersion 探针协议与服务版本号
	ProbeVersion = "1.0.0"
	// MihomoCoreVersion 内嵌 Mihomo 核心版本标识
	MihomoCoreVersion = "v1.19.30"
	// DefaultBatchSize 默认每批下发探测的节点数量
	DefaultBatchSize = 20
	// MaxBatchNodes 单批允许的最大节点数上限
	MaxBatchNodes = 256
)

// ErrNoHealthyProbe 当配置的所有远端探针均不可达或未通过鉴权时返回，用于触发调度层 Fail-Safe 熔断
var ErrNoHealthyProbe = errors.New("未找到可用的远端探针节点")

// HealthResponse 探针健康检查响应
type HealthResponse struct {
	Status         string `json:"status"`
	Region         string `json:"region"`
	Version        string `json:"version"`
	MihomoVersion  string `json:"mihomoVersion"`
	MaxConcurrency int    `json:"maxConcurrency"`
	Interface      string `json:"interface,omitempty"`
	Timestamp      int64  `json:"timestamp"`
}

// HealthCheckResult 远端探针客户端探测健康状态的结果（含往返耗时）
type HealthCheckResult struct {
	TargetURL string         `json:"targetUrl"`
	RTTMs     int64          `json:"rttMs"`
	Health    HealthResponse `json:"health"`
}

// ProbeNodeInput 下发至远端探针的单个待测节点描述
type ProbeNodeInput struct {
	NodeID           int    `json:"nodeId"`
	Name             string `json:"name,omitempty"`
	Link             string `json:"link"`
	ClashExtra       string `json:"clashExtra,omitempty"`
	DialerName       string `json:"dialerName,omitempty"`
	DialerLink       string `json:"dialerLink,omitempty"`
	DialerClashExtra string `json:"dialerClashExtra,omitempty"`
}

// BatchProbeRequest 批量远端探测请求载荷
type BatchProbeRequest struct {
	Mode               string           `json:"mode"`
	TestURL            string           `json:"testUrl"`
	LatencyURL         string           `json:"latencyUrl"`
	TimeoutSeconds     int              `json:"timeoutSeconds"`
	IncludeHandshake   bool             `json:"includeHandshake"`
	DetectCountry      bool             `json:"detectCountry"`
	LandingIPURL       string           `json:"landingIpUrl"`
	DetectQuality      bool             `json:"detectQuality"`
	QualityCheckURL    string           `json:"qualityCheckUrl"`
	DetectUnlock       bool             `json:"detectUnlock"`
	UnlockProviders    []string         `json:"unlockProviders,omitempty"`
	SpeedRecordMode    string           `json:"speedRecordMode,omitempty"`
	PeakSampleInterval int              `json:"peakSampleInterval,omitempty"`
	Concurrency        int              `json:"concurrency,omitempty"`
	Nodes              []ProbeNodeInput `json:"nodes"`
}

// ProbeNodeResult 单个节点的远端探测结果
type ProbeNodeResult struct {
	NodeID          int                        `json:"nodeId"`
	DelayStatus     string                     `json:"delayStatus"`
	DelayMs         int                        `json:"delayMs"`
	SpeedStatus     string                     `json:"speedStatus"`
	SpeedMBps       float64                    `json:"speedMBps"`
	BytesDownloaded int64                      `json:"bytesDownloaded"`
	LandingIP       string                     `json:"landingIp,omitempty"`
	Quality         *mihomo.QualityCheckResult `json:"quality,omitempty"`
	UnlockSummary   *models.UnlockSummary      `json:"unlockSummary,omitempty"`
	Error           string                     `json:"error,omitempty"`
}

// BatchProbeResponse 批量远端探测响应载荷
type BatchProbeResponse struct {
	Region  string            `json:"region"`
	Results []ProbeNodeResult `json:"results"`
}
