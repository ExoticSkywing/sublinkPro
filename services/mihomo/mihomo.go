package mihomo

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/utils"
	"sync"
	"sync/atomic"
	"time"

	"github.com/metacubex/mihomo/adapter"
	"github.com/metacubex/mihomo/component/resolver"
	"github.com/metacubex/mihomo/constant"
	"gopkg.in/yaml.v3"
)

// init 初始化 mihomo 配置
// 启用 IPv6 支持，等同于 config.yaml 中的 ipv6: true
func init() {
	resolver.DisableIPv6 = false
}

// SetIPv6 动态设置是否支持 IPv6 （todo：备用，防止以后可以单独设置机场或者节点是否支持ipv6）
// enable: true 启用 IPv6，false 禁用 IPv6
func SetIPv6(enable bool) {
	resolver.DisableIPv6 = !enable
}

// unifiedDelayModeGate 协调全局 adapter.UnifiedDelay：
// 相同握手模式的并发测速直接并行执行，仅当存在相反模式活跃请求时等待排空，消除并发竞态。
type unifiedDelayModeGate struct {
	mu      sync.Mutex
	cond    *sync.Cond
	active  int
	unified bool
}

var delayModeGate = func() *unifiedDelayModeGate {
	g := &unifiedDelayModeGate{}
	g.cond = sync.NewCond(&g.mu)
	return g
}()

func (g *unifiedDelayModeGate) acquire(wantUnified bool) func() {
	g.mu.Lock()
	for g.active > 0 && g.unified != wantUnified {
		g.cond.Wait()
	}
	if g.active == 0 {
		g.unified = wantUnified
		adapter.UnifiedDelay.Store(wantUnified)
	}
	g.active++
	g.mu.Unlock()

	return func() {
		g.mu.Lock()
		g.active--
		if g.active == 0 {
			g.cond.Broadcast()
		}
		g.mu.Unlock()
	}
}

// mockTunnel implements constant.Tunnel and proxydialer.Tunnel for dialer support in speed tests
// It provides a minimal tunnel context for proxydialer.NewByName to look up dialer proxies
type mockTunnel struct {
	proxies map[string]constant.Proxy
}

// HandleTCPConn implements constant.Tunnel
func (t *mockTunnel) HandleTCPConn(conn net.Conn, metadata *constant.Metadata) {
	_ = conn.Close()
}

// HandleUDPPacket implements constant.Tunnel
func (t *mockTunnel) HandleUDPPacket(packet constant.UDPPacket, metadata *constant.Metadata) {
	packet.Drop()
}

// NatTable implements constant.Tunnel
func (t *mockTunnel) NatTable() constant.NatTable {
	return nil
}

// Proxies implements proxydialer.Tunnel - required for proxydialer.NewByName
func (t *mockTunnel) Proxies() map[string]constant.Proxy {
	return t.proxies
}

// dialerProxy 统一拥有临时代理链中的两个 adapter，关闭时一并释放。
type dialerProxy struct {
	constant.Proxy
	dialer   constant.Proxy
	once     sync.Once
	closeErr error
}

func (p *dialerProxy) Close() error {
	p.once.Do(func() { p.closeErr = errors.Join(p.Proxy.Close(), p.dialer.Close()) })
	return p.closeErr
}

// GetMihomoAdapter creates a Mihomo Proxy Adapter from a node link
func GetMihomoAdapter(nodeLink string) (constant.Proxy, error) {
	return getMihomoAdapterWithContext(nodeLink, "", nil, "")
}

// GetMihomoAdapterWithExtra 从节点链接和附加 ClashExtra 创建 Mihomo 代理适配器
func GetMihomoAdapterWithExtra(nodeLink, nodeClashExtra string) (constant.Proxy, error) {
	return getMihomoAdapterWithContext(nodeLink, nodeClashExtra, nil, "")
}

// GetMihomoAdapterWithDialer creates a Mihomo Proxy Adapter with dialer proxy support
// dialerName: name of the dialer proxy to use (matches node.EffectiveName())
// dialerLink: link of the dialer proxy node
func GetMihomoAdapterWithDialer(nodeLink, dialerName, dialerLink string) (constant.Proxy, error) {
	return getMihomoAdapterWithContext(nodeLink, "", &dialerInfo{Name: dialerName, Link: dialerLink}, dialerName)
}

// GetMihomoAdapterWithDialerAndExtra 创建带前置代理与 ClashExtra 透传的 Mihomo 代理适配器
func GetMihomoAdapterWithDialerAndExtra(nodeLink, nodeClashExtra, dialerName, dialerLink, dialerClashExtra string) (constant.Proxy, error) {
	if dialerName != "" && dialerLink != "" {
		return getMihomoAdapterWithContext(
			nodeLink,
			nodeClashExtra,
			&dialerInfo{Name: dialerName, Link: dialerLink, ClashExtra: dialerClashExtra},
			dialerName,
		)
	}
	return getMihomoAdapterWithContext(nodeLink, nodeClashExtra, nil, "")
}

// dialerInfo holds dialer proxy information
type dialerInfo struct {
	Name       string
	Link       string
	ClashExtra string
}

// getMihomoAdapterWithContext creates a Mihomo Proxy Adapter with optional dialer context and ClashExtra
func getMihomoAdapterWithContext(nodeLink, nodeClashExtra string, dialer *dialerInfo, dialerProxyName string) (constant.Proxy, error) {
	outputConfig := protocol.OutputConfig{
		Udp:  true,
		Cert: true,
	}

	_, err := url.Parse(nodeLink)
	if err != nil {
		return nil, fmt.Errorf("parse link error: %v", err)
	}

	// 完整透传 ClashExtra，修复依赖额外 Clash 配置字段的节点解析缺失
	proxyStruct, err := protocol.LinkToProxy(protocol.Urls{
		Url:        nodeLink,
		ClashExtra: nodeClashExtra,
	}, outputConfig)
	if err != nil {
		return nil, fmt.Errorf("convert link to proxy error: %v", err)
	}

	yamlBytes, err := yaml.Marshal(proxyStruct)
	if err != nil {
		return nil, fmt.Errorf("marshal proxy error: %v", err)
	}

	var proxyMap map[string]any
	err = yaml.Unmarshal(yamlBytes, &proxyMap)
	if err != nil {
		return nil, fmt.Errorf("unmarshal proxy map error: %v", err)
	}

	var proxyAdapter constant.Proxy
	if dialer != nil && dialer.Name != "" && dialer.Link != "" {
		dialerProxyStruct, err := protocol.LinkToProxy(protocol.Urls{
			Url:        dialer.Link,
			ClashExtra: dialer.ClashExtra,
		}, outputConfig)
		if err != nil {
			return nil, fmt.Errorf("parse dialer link error: %v", err)
		}

		dialerYamlBytes, err := yaml.Marshal(dialerProxyStruct)
		if err != nil {
			return nil, fmt.Errorf("marshal dialer proxy error: %v", err)
		}

		var dialerProxyMap map[string]any
		err = yaml.Unmarshal(dialerYamlBytes, &dialerProxyMap)
		if err != nil {
			return nil, fmt.Errorf("unmarshal dialer proxy map error: %v", err)
		}

		if name, ok := dialerProxyMap["name"].(string); !ok || name == "" {
			dialerProxyMap["name"] = dialer.Name
		}

		proxies := make(map[string]constant.Proxy)
		dialerAdapter, err := adapter.ParseProxy(dialerProxyMap)
		if err != nil {
			return nil, fmt.Errorf("create dialer adapter error: %v", err)
		}
		proxies[dialer.Name] = adapter.NewProxy(dialerAdapter)

		mockTunnel := &mockTunnel{proxies: proxies}
		if dialerProxyName != "" {
			proxyMap["dialer-proxy"] = dialerProxyName
		}

		proxyAdapter, err = adapter.ParseProxy(proxyMap, adapter.WithTunnelForAPI(mockTunnel))
		if err != nil {
			_ = dialerAdapter.Close()
			return nil, fmt.Errorf("create proxy adapter with dialer error: %v", err)
		}
		proxyAdapter = &dialerProxy{Proxy: proxyAdapter, dialer: dialerAdapter}
	} else {
		proxyAdapter, err = adapter.ParseProxy(proxyMap)
		if err != nil {
			return nil, fmt.Errorf("create mihomo adapter error: %v", err)
		}
	}
	return proxyAdapter, nil
}

// MihomoDelayWithAdapter 使用 Mihomo 内置 URLTest 进行延迟测试
func MihomoDelayWithAdapter(proxyAdapter constant.Proxy, testUrl string, timeout time.Duration, includeHandshake bool) (latency int, err error) {
	return MihomoDelayWithAdapterContext(context.Background(), proxyAdapter, testUrl, timeout, includeHandshake)
}

// MihomoDelayWithAdapterContext 支持父级 Context 取消的 Mihomo URLTest 延迟测试
func MihomoDelayWithAdapterContext(parentCtx context.Context, proxyAdapter constant.Proxy, testUrl string, timeout time.Duration, includeHandshake bool) (latency int, err error) {
	defer func() {
		if r := recover(); r != nil {
			latency = 0
			err = fmt.Errorf("panic in MihomoDelayWithAdapter: %v", r)
		}
	}()

	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if testUrl == "" {
		testUrl = "https://cp.cloudflare.com/generate_204"
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	releaseGate := delayModeGate.acquire(!includeHandshake)
	defer releaseGate()

	delay, err := proxyAdapter.URLTest(ctx, testUrl, nil)
	if err != nil {
		return 0, err
	}

	return int(delay), nil
}

// MihomoDelayTest 执行延迟测试，可选检测落地IP和 IP 质量（向后兼容旧签名）
func MihomoDelayTest(
	nodeLink string,
	testUrl string,
	timeout time.Duration,
	includeHandshake bool,
	detectLandingIP bool,
	landingIPUrl string,
	detectQuality bool,
	qualityURL string,
	dialerName string,
	dialerLink string,
) (latency int, landingIP string, quality *QualityCheckResult, err error) {
	return MihomoDelayTestWithExtra(
		nodeLink,
		"",
		testUrl,
		timeout,
		includeHandshake,
		detectLandingIP,
		landingIPUrl,
		detectQuality,
		qualityURL,
		dialerName,
		dialerLink,
		"",
	)
}

// MihomoDelayTestWithExtra 执行支持 ClashExtra 透传的延迟测试及可选落地IP/质量检测
func MihomoDelayTestWithExtra(
	nodeLink string,
	nodeClashExtra string,
	testUrl string,
	timeout time.Duration,
	includeHandshake bool,
	detectLandingIP bool,
	landingIPUrl string,
	detectQuality bool,
	qualityURL string,
	dialerName string,
	dialerLink string,
	dialerClashExtra string,
) (latency int, landingIP string, quality *QualityCheckResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			latency = 0
			landingIP = ""
			quality = nil
			err = fmt.Errorf("panic in MihomoDelayTest: %v", r)
		}
	}()

	if testUrl == "" {
		testUrl = "http://cp.cloudflare.com/generate_204"
	}

	proxyAdapter, err := GetMihomoAdapterWithDialerAndExtra(nodeLink, nodeClashExtra, dialerName, dialerLink, dialerClashExtra)
	if err != nil {
		return 0, "", nil, err
	}
	defer func() { _ = proxyAdapter.Close() }()

	latency, err = MihomoDelayWithAdapter(proxyAdapter, testUrl, timeout, includeHandshake)
	if err != nil {
		return 0, "", nil, err
	}

	if detectLandingIP {
		landingIP = FetchLandingIPWithAdapter(proxyAdapter, landingIPUrl, 0)
	}

	if detectQuality {
		quality = FetchQualityWithTimeout(proxyAdapter, qualityURL, 0)
	}

	return latency, landingIP, quality, nil
}

// MihomoSpeedWithAdapterContext 复用已有 proxyAdapter 执行下载测速并支持父级取消
func MihomoSpeedWithAdapterContext(
	parentCtx context.Context,
	proxyAdapter constant.Proxy,
	testUrl string,
	timeout time.Duration,
	speedRecordMode string,
	peakSampleInterval int,
) (speed float64, latency int, bytesDownloaded int64, err error) {
	defer func() {
		if r := recover(); r != nil {
			speed = 0
			latency = 0
			bytesDownloaded = 0
			err = fmt.Errorf("panic in MihomoSpeedWithAdapterContext: %v", r)
		}
	}()

	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if speedRecordMode == "" {
		speedRecordMode = "average"
	}
	if peakSampleInterval < 50 {
		peakSampleInterval = 50
	} else if peakSampleInterval > 200 {
		peakSampleInterval = 200
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if testUrl == "" {
		testUrl = "https://speed.cloudflare.com/__down?bytes=10000000"
	}

	parsedUrl, err := url.Parse(testUrl)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse test url error: %v", err)
	}

	portStr := parsedUrl.Port()
	if portStr == "" {
		if parsedUrl.Scheme == "https" {
			portStr = "443"
		} else {
			portStr = "80"
		}
	}

	portUint, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("invalid port: %v", err)
	}
	port := uint16(portUint)

	metadata := &constant.Metadata{
		Host:    parsedUrl.Hostname(),
		DstPort: port,
		Type:    constant.HTTP,
	}

	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	start := time.Now()
	conn, err := proxyAdapter.DialContext(ctx, metadata)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("dial error: %v", err)
	}
	defer func() { _ = conn.Close() }()

	latency = int(time.Since(start).Milliseconds())

	client := utils.NewHTTPClientWithAdapter(proxyAdapter, timeout, &tls.Config{InsecureSkipVerify: true}) // #nosec G402 -- 代理环境下需要兼容自签或中间证书链
	defer utils.CloseHTTPClient(client)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, testUrl, nil)
	if err != nil {
		return 0, latency, 0, fmt.Errorf("create request error: %v", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, latency, 0, fmt.Errorf("http get error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	buf := make([]byte, 32*1024)
	var totalRead int64
	readStart := time.Now()

	var peakMu sync.Mutex
	var peakSpeed float64
	var sampleTicker *time.Ticker
	var sampleDone chan struct{}

	if speedRecordMode == "peak" {
		lastSampleTime := readStart
		var lastSampleBytes int64
		sampleTicker = time.NewTicker(time.Duration(peakSampleInterval) * time.Millisecond)
		sampleDone = make(chan struct{})

		go func() {
			defer sampleTicker.Stop()
			for {
				select {
				case <-sampleTicker.C:
					now := time.Now()
					currentBytes := atomic.LoadInt64(&totalRead)
					elapsed := now.Sub(lastSampleTime).Seconds()
					if elapsed > 0 {
						instantSpeed := float64(currentBytes-lastSampleBytes) / 1024 / 1024 / elapsed
						peakMu.Lock()
						if instantSpeed > peakSpeed {
							peakSpeed = instantSpeed
						}
						peakMu.Unlock()
					}
					lastSampleBytes = currentBytes
					lastSampleTime = now
				case <-sampleDone:
					return
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			atomic.AddInt64(&totalRead, int64(n))
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			if ctx.Err() == context.DeadlineExceeded || readErr == context.DeadlineExceeded || strings.Contains(readErr.Error(), "context deadline exceeded") {
				break
			}
			if netErr, ok := readErr.(net.Error); ok && netErr.Timeout() {
				break
			}
			if sampleDone != nil {
				close(sampleDone)
			}
			return 0, latency, atomic.LoadInt64(&totalRead), fmt.Errorf("read body error: %v", readErr)
		}
		select {
		case <-ctx.Done():
			goto CalculateSpeed
		default:
		}
	}

CalculateSpeed:
	if sampleDone != nil {
		close(sampleDone)
	}

	finalTotalRead := atomic.LoadInt64(&totalRead)
	duration := time.Since(readStart)
	if duration.Seconds() == 0 {
		return 0, latency, finalTotalRead, nil
	}

	const minValidBytes int64 = 10 * 1024
	if finalTotalRead < minValidBytes {
		return 0, latency, finalTotalRead, fmt.Errorf("下载量过小 (%d 字节 < %d 字节)，结果不可靠", finalTotalRead, minValidBytes)
	}

	peakMu.Lock()
	recordedPeak := peakSpeed
	peakMu.Unlock()

	if speedRecordMode == "peak" && recordedPeak > 0 {
		speed = recordedPeak
	} else {
		speed = float64(finalTotalRead) / 1024 / 1024 / duration.Seconds()
	}

	return speed, latency, finalTotalRead, nil
}

// MihomoSpeedTest 执行速度测试，可选检测落地IP和 IP 质量（向后兼容旧签名）
func MihomoSpeedTest(
	nodeLink string,
	testUrl string,
	timeout time.Duration,
	detectLandingIP bool,
	landingIPUrl string,
	detectQuality bool,
	qualityURL string,
	speedRecordMode string,
	peakSampleInterval int,
	dialerName string,
	dialerLink string,
) (speed float64, latency int, bytesDownloaded int64, landingIP string, quality *QualityCheckResult, err error) {
	return MihomoSpeedTestWithExtra(
		nodeLink,
		"",
		testUrl,
		timeout,
		detectLandingIP,
		landingIPUrl,
		detectQuality,
		qualityURL,
		speedRecordMode,
		peakSampleInterval,
		dialerName,
		dialerLink,
		"",
	)
}

// MihomoSpeedTestWithExtra 执行支持 ClashExtra 透传的速度测试与可选落地IP/质量检测
func MihomoSpeedTestWithExtra(
	nodeLink string,
	nodeClashExtra string,
	testUrl string,
	timeout time.Duration,
	detectLandingIP bool,
	landingIPUrl string,
	detectQuality bool,
	qualityURL string,
	speedRecordMode string,
	peakSampleInterval int,
	dialerName string,
	dialerLink string,
	dialerClashExtra string,
) (speed float64, latency int, bytesDownloaded int64, landingIP string, quality *QualityCheckResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			speed = 0
			latency = 0
			bytesDownloaded = 0
			landingIP = ""
			quality = nil
			err = fmt.Errorf("panic in MihomoSpeedTest: %v", r)
		}
	}()

	proxyAdapter, err := GetMihomoAdapterWithDialerAndExtra(nodeLink, nodeClashExtra, dialerName, dialerLink, dialerClashExtra)
	if err != nil {
		return 0, 0, 0, "", nil, err
	}
	defer func() { _ = proxyAdapter.Close() }()

	speed, latency, bytesDownloaded, err = MihomoSpeedWithAdapterContext(
		context.Background(),
		proxyAdapter,
		testUrl,
		timeout,
		speedRecordMode,
		peakSampleInterval,
	)
	if err != nil {
		return 0, latency, bytesDownloaded, "", nil, err
	}

	if detectLandingIP && speed > 0 {
		landingIP = FetchLandingIPWithAdapter(proxyAdapter, landingIPUrl, 0)
	}

	if detectQuality && speed > 0 {
		quality = FetchQualityWithTimeout(proxyAdapter, qualityURL, 0)
	}

	return speed, latency, bytesDownloaded, landingIP, quality, nil
}

// fetchLandingIPWithAdapter 保留包内兼容调用（默认4秒超时）
func fetchLandingIPWithAdapter(proxyAdapter constant.Proxy, ipUrl string) string {
	return FetchLandingIPWithAdapter(proxyAdapter, ipUrl, 4*time.Second)
}

// FetchLandingIPWithAdapter 使用已有 adapter 获取落地 IP，支持自定义超时（<=0 时默认 4 秒）
func FetchLandingIPWithAdapter(proxyAdapter constant.Proxy, ipUrl string, timeout time.Duration) string {
	defer func() {
		if r := recover(); r != nil {
			_ = r
		}
	}()

	if ipUrl == "" {
		ipUrl = "https://api.ipify.org"
	}
	if timeout <= 0 {
		timeout = 4 * time.Second
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	client := utils.NewHTTPClientWithAdapter(proxyAdapter, timeout, &tls.Config{InsecureSkipVerify: true}) // #nosec G402 -- 代理环境下需要兼容自签或中间证书链
	defer utils.CloseHTTPClient(client)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ipUrl, nil)
	if err != nil {
		utils.Error("落地IP检测: 创建请求失败: %v", err)
		return ""
	}

	resp, err := client.Do(req)
	if err != nil {
		utils.Error("落地IP检测: 请求失败: %v (URL: %s)", err, ipUrl)
		return ""
	}
	defer func() { _ = resp.Body.Close() }()

	body := make([]byte, 64)
	n, _ := resp.Body.Read(body)

	return strings.TrimSpace(string(body[:n]))
}

// QualityCheckResult 节点质量检测结果
type QualityCheckResult struct {
	IsBroadcast   bool   `json:"isBroadcast"`
	IsResidential bool   `json:"isResidential"`
	FraudScore    int    `json:"fraudScore"`
	Status        string `json:"status"`
	Family        string `json:"family"`
	IP            string `json:"ip,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

const (
	// DefaultQualityCheckURL L1 IPPure 默认主域名。
	DefaultQualityCheckURL = "https://my.ippure.com/v1/info"
	// FallbackQualityCheckURL L1 IPPure 默认备用域名（主域名网络错误或 5xx 时自动回退）。
	FallbackQualityCheckURL = "https://my.123169.xyz/v1/info"
)

var (
	qualityDefaultURLMu       sync.RWMutex
	defaultQualityPrimaryURL  = DefaultQualityCheckURL
	defaultQualityFallbackURL = FallbackQualityCheckURL
)

// SetDefaultQualityURLsForTest 覆盖 L1 IPPure 主备默认地址（仅用于离线测试），返回恢复函数。
func SetDefaultQualityURLsForTest(primary, fallback string) func() {
	qualityDefaultURLMu.Lock()
	oldPrimary, oldFallback := defaultQualityPrimaryURL, defaultQualityFallbackURL
	if primary != "" {
		defaultQualityPrimaryURL = primary
	}
	if fallback != "" {
		defaultQualityFallbackURL = fallback
	}
	qualityDefaultURLMu.Unlock()
	return func() {
		qualityDefaultURLMu.Lock()
		defaultQualityPrimaryURL = oldPrimary
		defaultQualityFallbackURL = oldFallback
		qualityDefaultURLMu.Unlock()
	}
}

func resolveQualityURLCandidates(qualityURL string) []string {
	trimmed := strings.TrimSpace(qualityURL)
	if trimmed == "" ||
		strings.EqualFold(trimmed, DefaultQualityCheckURL) ||
		strings.EqualFold(trimmed, FallbackQualityCheckURL) {
		qualityDefaultURLMu.RLock()
		primary, fallback := defaultQualityPrimaryURL, defaultQualityFallbackURL
		qualityDefaultURLMu.RUnlock()
		if fallback != "" && fallback != primary {
			return []string{primary, fallback}
		}
		return []string{primary}
	}
	return []string{trimmed}
}

func fetchQualityAttempt(ctx context.Context, proxyAdapter constant.Proxy, qualityURL string, timeout time.Duration) (*QualityCheckResult, bool) {
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := utils.NewHTTPClientWithAdapter(proxyAdapter, timeout, &tls.Config{InsecureSkipVerify: true}) // #nosec G402 -- 代理环境下需要兼容自签或中间证书链
	defer utils.CloseHTTPClient(client)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, qualityURL, nil)
	if err != nil {
		utils.Debug("节点质量检测: 创建请求失败: %v", err)
		return &QualityCheckResult{Status: models.QualityStatusFailed, Reason: err.Error()}, false
	}

	resp, err := client.Do(req)
	if err != nil {
		utils.Debug("节点质量检测: 请求失败(%s): %v", qualityURL, err)
		return &QualityCheckResult{Status: models.QualityStatusFailed, Reason: err.Error()}, true
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		utils.Debug("节点质量检测: 响应状态异常(%s): %d", qualityURL, resp.StatusCode)
		return &QualityCheckResult{Status: models.QualityStatusFailed, Reason: fmt.Sprintf("status_%d", resp.StatusCode)}, resp.StatusCode >= http.StatusInternalServerError
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		utils.Debug("节点质量检测: 读取响应失败(%s): %v", qualityURL, err)
		return &QualityCheckResult{Status: models.QualityStatusFailed, Reason: err.Error()}, true
	}

	utils.Debug("节点质量检测: 响应(%s): %s", qualityURL, string(body))

	var apiResp struct {
		IP            string `json:"ip"`
		IsBroadcast   *bool  `json:"isBroadcast"`
		IsResidential *bool  `json:"isResidential"`
		FraudScore    *int   `json:"fraudScore"`
	}
	if err := json.Unmarshal(body, &apiResp); err != nil {
		utils.Debug("节点质量检测: 解析响应失败(%s): %v", qualityURL, err)
		return &QualityCheckResult{Status: models.QualityStatusFailed, Reason: "invalid_json"}, false
	}

	resultIP := strings.TrimSpace(apiResp.IP)
	qualityFamily := ""
	if parsedIP := net.ParseIP(resultIP); parsedIP != nil {
		if parsedIP.To4() != nil {
			qualityFamily = models.QualityFamilyIPv4
		} else {
			qualityFamily = models.QualityFamilyIPv6
		}
	}

	if apiResp.IsBroadcast == nil || apiResp.IsResidential == nil || apiResp.FraudScore == nil {
		utils.Debug("节点质量检测: 响应字段缺失")
		reason := "missing_quality_fields"
		if qualityFamily == models.QualityFamilyIPv6 {
			reason = "incomplete_ipv6_info"
		}
		return &QualityCheckResult{
			Status: models.QualityStatusPartial,
			Family: qualityFamily,
			IP:     resultIP,
			Reason: reason,
		}, false
	}

	return &QualityCheckResult{
		IsBroadcast:   *apiResp.IsBroadcast,
		IsResidential: *apiResp.IsResidential,
		FraudScore:    *apiResp.FraudScore,
		Status:        models.QualityStatusSuccess,
		Family:        qualityFamily,
		IP:            resultIP,
	}, false
}

// FetchQualityWithContext 支持上下文取消与双域名主备自动回退的代理质量检测。
func FetchQualityWithContext(ctx context.Context, proxyAdapter constant.Proxy, qualityURL string, timeout time.Duration) *QualityCheckResult {
	defer func() {
		if r := recover(); r != nil {
			_ = r
		}
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	candidates := resolveQualityURLCandidates(qualityURL)
	var lastResult *QualityCheckResult
	for idx, candidate := range candidates {
		res, shouldFallback := fetchQualityAttempt(ctx, proxyAdapter, candidate, timeout)
		lastResult = res
		if !shouldFallback || idx == len(candidates)-1 || ctx.Err() != nil {
			return res
		}
		utils.Debug("节点质量检测: 主域名 %s 异常(%s)，回退至备用域名 %s", candidate, res.Reason, candidates[idx+1])
	}
	if lastResult == nil {
		return &QualityCheckResult{Status: models.QualityStatusFailed, Reason: "no_quality_url"}
	}
	return lastResult
}

// FetchQualityWithAdapter 通过代理通道检测节点质量（默认6秒超时）
func FetchQualityWithAdapter(proxyAdapter constant.Proxy, qualityURL string) *QualityCheckResult {
	return FetchQualityWithTimeout(proxyAdapter, qualityURL, 6*time.Second)
}

// FetchQualityWithTimeout 通过代理通道检测节点质量，支持自定义超时
func FetchQualityWithTimeout(proxyAdapter constant.Proxy, qualityURL string, timeout time.Duration) *QualityCheckResult {
	return FetchQualityWithContext(context.Background(), proxyAdapter, qualityURL, timeout)
}
