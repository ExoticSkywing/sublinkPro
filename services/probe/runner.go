package probe

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sublink/constants"
	"sublink/models"
	"sublink/services/mihomo"
	"sublink/services/unlock"
	"sync"
	"time"

	"github.com/metacubex/mihomo/constant"
)

// ServerConfig 远端探针 HTTP 服务配置
type ServerConfig struct {
	Token          string
	Region         string
	InterfaceName  string
	MaxConcurrency int
	ProbeFunc      func(ctx context.Context, req BatchProbeRequest, item ProbeNodeInput) ProbeNodeResult
}

// Runner 远端探针执行器与 HTTP 路由处理器
type Runner struct {
	token          string
	region         string
	interfaceName  string
	maxConcurrency int
	globalSem      chan struct{}
	probeFunc      func(ctx context.Context, req BatchProbeRequest, item ProbeNodeInput) ProbeNodeResult
}

// NewRunner 创建远端探针执行器实例
func NewRunner(cfg ServerConfig) (*Runner, error) {
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil, fmt.Errorf("探针认证密钥不能为空")
	}
	maxConc := cfg.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 32
	}
	if maxConc > 128 {
		maxConc = 128
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "CN-Probe"
	}
	r := &Runner{
		token:          token,
		region:         region,
		interfaceName:  strings.TrimSpace(cfg.InterfaceName),
		maxConcurrency: maxConc,
		globalSem:      make(chan struct{}, maxConc),
		probeFunc:      cfg.ProbeFunc,
	}
	if r.probeFunc == nil {
		r.probeFunc = ProbeSingleNode
	}
	return r, nil
}

// Handler 返回带鉴权与安全响应头的标准库 HTTP Handler
func (r *Runner) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/health", r.withAuth(r.handleHealth))
	mux.HandleFunc("/api/v1/probe/batch", r.withAuth(r.handleBatchProbe))
	return mux
}

func (r *Runner) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		setSecurityHeaders(w)

		authHeader := strings.TrimSpace(req.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(authHeader, prefix) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		provided := strings.TrimSpace(strings.TrimPrefix(authHeader, prefix))
		if len(provided) != len(r.token) || subtle.ConstantTimeCompare([]byte(provided), []byte(r.token)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid token")
			return
		}

		next(w, req)
	}
}

func (r *Runner) handleHealth(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, HealthResponse{
		Status:         "ok",
		Region:         r.region,
		Version:        ProbeVersion,
		MihomoVersion:  MihomoCoreVersion,
		MaxConcurrency: r.maxConcurrency,
		Interface:      r.interfaceName,
		Timestamp:      time.Now().Unix(),
	})
}

func (r *Runner) handleBatchProbe(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	req.Body = http.MaxBytesReader(w, req.Body, 8<<20)
	defer func() { _ = req.Body.Close() }()

	var batchReq BatchProbeRequest
	if err := json.NewDecoder(req.Body).Decode(&batchReq); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	if len(batchReq.Nodes) == 0 {
		writeJSON(w, http.StatusOK, BatchProbeResponse{
			Region:  r.region,
			Results: []ProbeNodeResult{},
		})
		return
	}
	if len(batchReq.Nodes) > MaxBatchNodes {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("batch size exceeds limit (%d)", MaxBatchNodes))
		return
	}

	results := r.ExecuteBatch(req.Context(), batchReq)
	writeJSON(w, http.StatusOK, BatchProbeResponse{
		Region:  r.region,
		Results: results,
	})
}

// ExecuteBatch 按受控并发度执行单批次节点探测并支持实时取消
func (r *Runner) ExecuteBatch(ctx context.Context, batchReq BatchProbeRequest) []ProbeNodeResult {
	results := make([]ProbeNodeResult, len(batchReq.Nodes))
	batchConc := batchReq.Concurrency
	if batchConc <= 0 || batchConc > r.maxConcurrency {
		batchConc = r.maxConcurrency
	}
	if batchConc > len(batchReq.Nodes) {
		batchConc = len(batchReq.Nodes)
	}

	batchSem := make(chan struct{}, batchConc)
	var wg sync.WaitGroup

	for i, item := range batchReq.Nodes {
		select {
		case <-ctx.Done():
			results[i] = ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusUntested,
				DelayMs:     -1,
				SpeedStatus: constants.StatusUntested,
				Error:       "cancelled",
			}
			continue
		default:
		}

		wg.Add(1)
		go func(idx int, nodeInput ProbeNodeInput) {
			defer wg.Done()

			select {
			case batchSem <- struct{}{}:
				defer func() { <-batchSem }()
			case <-ctx.Done():
				results[idx] = ProbeNodeResult{
					NodeID:      nodeInput.NodeID,
					DelayStatus: constants.StatusUntested,
					DelayMs:     -1,
					SpeedStatus: constants.StatusUntested,
					Error:       "cancelled",
				}
				return
			}

			select {
			case r.globalSem <- struct{}{}:
				defer func() { <-r.globalSem }()
			case <-ctx.Done():
				results[idx] = ProbeNodeResult{
					NodeID:      nodeInput.NodeID,
					DelayStatus: constants.StatusUntested,
					DelayMs:     -1,
					SpeedStatus: constants.StatusUntested,
					Error:       "cancelled",
				}
				return
			}

			results[idx] = r.probeFunc(ctx, batchReq, nodeInput)
		}(i, item)
	}

	wg.Wait()
	return results
}

// getProbeProxyAdapter 构造单节点 Mihomo 代理适配器（单测可覆写以验证 Close 释放）
var getProbeProxyAdapter = mihomo.GetMihomoAdapterWithDialerAndExtra

// ProbeSingleNode 复用同一个 Mihomo proxyAdapter 原地串行完成延迟、(可选速度)、落地IP、质量与可选解锁检测
func ProbeSingleNode(ctx context.Context, req BatchProbeRequest, item ProbeNodeInput) ProbeNodeResult {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "tcp"
	}

	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 8 * time.Second
	}

	latencyURL := strings.TrimSpace(req.LatencyURL)
	if latencyURL == "" {
		latencyURL = strings.TrimSpace(req.TestURL)
	}
	if latencyURL == "" {
		latencyURL = "https://captive.apple.com/generate_204"
	}

	res := ProbeNodeResult{
		NodeID:      item.NodeID,
		DelayStatus: constants.StatusTimeout,
		DelayMs:     -1,
		SpeedStatus: constants.StatusUntested,
		SpeedMBps:   0,
	}

	proxyAdapter, err := getProbeProxyAdapter(
		item.Link,
		item.ClashExtra,
		item.DialerName,
		item.DialerLink,
		item.DialerClashExtra,
	)
	if err != nil {
		res.DelayStatus = constants.StatusError
		if mode == "mihomo" {
			res.SpeedStatus = constants.StatusError
			res.SpeedMBps = -1
		}
		res.Error = err.Error()
		return res
	}
	defer func() { _ = proxyAdapter.Close() }()

	latency, err := mihomo.MihomoDelayWithAdapterContext(ctx, proxyAdapter, latencyURL, timeout, req.IncludeHandshake)
	if err != nil {
		res.DelayStatus = constants.StatusTimeout
		res.DelayMs = -1
		if mode == "mihomo" {
			res.SpeedStatus = constants.StatusError
			res.SpeedMBps = -1
		}
		res.Error = err.Error()
		return res
	}

	res.DelayStatus = constants.StatusSuccess
	res.DelayMs = latency

	// 落地 IP 与 IP 质量检测分别封顶 4s / 5s，避免被大 timeout 拉长拖慢整批
	landingTimeout := 4 * time.Second
	if timeout < landingTimeout {
		landingTimeout = timeout
	}
	qualityTimeout := 5 * time.Second
	if timeout < qualityTimeout {
		qualityTimeout = timeout
	}

	if mode == "mihomo" {
		speed, _, bytesRead, speedErr := mihomo.MihomoSpeedWithAdapterContext(
			ctx,
			proxyAdapter,
			req.TestURL,
			timeout,
			req.SpeedRecordMode,
			req.PeakSampleInterval,
		)
		res.BytesDownloaded = bytesRead
		if speedErr != nil {
			res.SpeedStatus = constants.StatusError
			res.SpeedMBps = -1
			res.Error = speedErr.Error()
		} else {
			res.SpeedStatus = constants.StatusSuccess
			res.SpeedMBps = speed
			res.LandingIP, res.Quality = detectLandingAndQualityConcurrent(proxyAdapter, req, landingTimeout, qualityTimeout)
		}
	} else {
		res.LandingIP, res.Quality = detectLandingAndQualityConcurrent(proxyAdapter, req, landingTimeout, qualityTimeout)
	}

	if req.DetectUnlock {
		summary := unlock.CheckUnlockWithAdapter(proxyAdapter, timeout, "", models.NormalizeUnlockProviders(req.UnlockProviders))
		res.UnlockSummary = &summary
	}

	return res
}

// detectLandingAndQualityConcurrent 在同一 Mihomo 代理适配器上并发执行落地 IP 与 IP 质量检测，大幅缩短单节点耗时
func detectLandingAndQualityConcurrent(
	proxyAdapter constant.Proxy,
	req BatchProbeRequest,
	landingTimeout time.Duration,
	qualityTimeout time.Duration,
) (string, *mihomo.QualityCheckResult) {
	if !req.DetectCountry && !req.DetectQuality {
		return "", nil
	}
	if req.DetectCountry && !req.DetectQuality {
		return mihomo.FetchLandingIPWithAdapter(proxyAdapter, req.LandingIPURL, landingTimeout), nil
	}
	if !req.DetectCountry && req.DetectQuality {
		return "", mihomo.FetchQualityWithTimeout(proxyAdapter, req.QualityCheckURL, qualityTimeout)
	}

	var (
		landingIP string
		quality   *mihomo.QualityCheckResult
		wg        sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		landingIP = mihomo.FetchLandingIPWithAdapter(proxyAdapter, req.LandingIPURL, landingTimeout)
	}()
	go func() {
		defer wg.Done()
		quality = mihomo.FetchQualityWithTimeout(proxyAdapter, req.QualityCheckURL, qualityTimeout)
	}()
	wg.Wait()
	return landingIP, quality
}

func setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
}

func writeJSON(w http.ResponseWriter, statusCode int, payload any) {
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, statusCode int, message string) {
	writeJSON(w, statusCode, map[string]string{
		"status": "error",
		"error":  message,
	})
}
