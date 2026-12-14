package purity

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sublink/database"
	"sublink/models"
	"sublink/services/mihomo"
	"sublink/utils"
	"sync"
	"time"

	"github.com/metacubex/mihomo/constant"
)

const (
	DefaultIPPurePrimaryURL  = mihomo.DefaultQualityCheckURL
	DefaultIPPureFallbackURL = mihomo.FallbackQualityCheckURL
	DefaultIPQueryBaseURL    = "https://api.ipquery.io"
	DefaultProxyCheckBaseURL = "https://proxycheck.io"
	DefaultScamalyticsURL    = "https://scamalytics.com"

	defaultSourceTimeout = 6 * time.Second
)

// ErrProxyAdapterRequired 表示外部 IP 纯净度请求必须走目标节点代理，禁止宿主机直连泄露真实公网 IP。
var ErrProxyAdapterRequired = errors.New("proxy adapter is required for external purity requests")

// ErrDirectByIPDisabled 表示显式禁用了按目标 IP 参数直查回退能力。
var ErrDirectByIPDisabled = errors.New("direct lookup by target IP is disabled")

// Re-export 融合核心类型（与 models 包保持单一真相源，零循环依赖）。
type (
	IPPureDetail      = models.IPPureDetail
	IPQueryDetail     = models.IPQueryDetail
	ProxyCheckDetail  = models.ProxyCheckDetail
	ScamalyticsDetail = models.ScamalyticsDetail
	PurityInput       = models.PurityInput
	PurityReport      = models.PurityReport
)

// FusePurityReport 执行五档 (S/A/B/C/D) 多源 IP 纯净度融合与风险校准。
func FusePurityReport(input PurityInput) PurityReport {
	return models.FusePurityReport(input)
}

// ComputeL1Purity 使用 L1 IPPure 数据计算基础五档纯净度。
func ComputeL1Purity(fraudScore int, isResidential, isBroadcast bool) (int, string, string) {
	return models.ComputeL1Purity(fraudScore, isResidential, isBroadcast, time.Now().UTC())
}

// ClientConfig 配置多源 IP 纯净度探测器；Transport / DirectTransport / V2Transport 仅用于离线单测或定制连接池注入。
type ClientConfig struct {
	IPPurePrimaryURL   string
	IPPureFallbackURL  string
	IPQueryBaseURL     string
	ProxyCheckBaseURL  string
	ScamalyticsBaseURL string
	IPGuideBaseURL     string
	DoHPrimaryURL      string
	DoHFallbackURL     string
	ProxyCheckAPIKey   string
	Transport          http.RoundTripper
	DirectTransport    http.RoundTripper
	V2Transport        http.RoundTripper
	DisableDirectByIP  bool
	DisableV2External  bool
}

// Client 封装 L1/L2/L3 与 v2 多源 IP 纯净度查询客户端。
type Client struct {
	ipPurePrimaryURL   string
	ipPureFallbackURL  string
	ipQueryBaseURL     string
	proxyCheckBaseURL  string
	scamalyticsBaseURL string
	ipGuideBaseURL     string
	dohPrimaryURL      string
	dohFallbackURL     string
	proxyCheckAPIKey   string
	transport          http.RoundTripper
	directTransport    http.RoundTripper
	v2Transport        http.RoundTripper
	disableDirectByIP  bool
	disableV2External  bool
}

// NewClient 创建多源纯净度探测客户端。
func NewClient(cfg ClientConfig) *Client {
	c := &Client{
		ipPurePrimaryURL:   strings.TrimSpace(cfg.IPPurePrimaryURL),
		ipPureFallbackURL:  strings.TrimSpace(cfg.IPPureFallbackURL),
		ipQueryBaseURL:     strings.TrimRight(strings.TrimSpace(cfg.IPQueryBaseURL), "/"),
		proxyCheckBaseURL:  strings.TrimRight(strings.TrimSpace(cfg.ProxyCheckBaseURL), "/"),
		scamalyticsBaseURL: strings.TrimRight(strings.TrimSpace(cfg.ScamalyticsBaseURL), "/"),
		ipGuideBaseURL:     strings.TrimRight(strings.TrimSpace(cfg.IPGuideBaseURL), "/"),
		dohPrimaryURL:      strings.TrimSpace(cfg.DoHPrimaryURL),
		dohFallbackURL:     strings.TrimSpace(cfg.DoHFallbackURL),
		proxyCheckAPIKey:   strings.TrimSpace(cfg.ProxyCheckAPIKey),
		transport:          cfg.Transport,
		directTransport:    cfg.DirectTransport,
		v2Transport:        cfg.V2Transport,
		disableDirectByIP:  cfg.DisableDirectByIP,
		disableV2External:  cfg.DisableV2External,
	}
	if c.ipPurePrimaryURL == "" {
		c.ipPurePrimaryURL = DefaultIPPurePrimaryURL
	}
	if c.ipPureFallbackURL == "" {
		c.ipPureFallbackURL = DefaultIPPureFallbackURL
	}
	if c.ipQueryBaseURL == "" {
		c.ipQueryBaseURL = DefaultIPQueryBaseURL
	}
	if c.proxyCheckBaseURL == "" {
		c.proxyCheckBaseURL = DefaultProxyCheckBaseURL
	}
	if c.scamalyticsBaseURL == "" {
		c.scamalyticsBaseURL = DefaultScamalyticsURL
	}
	if c.ipGuideBaseURL == "" {
		c.ipGuideBaseURL = defaultIPGuideBaseURL
	}
	if c.dohPrimaryURL == "" {
		c.dohPrimaryURL = defaultCloudflareDoHURL
	}
	if c.dohFallbackURL == "" {
		c.dohFallbackURL = defaultGoogleDoHURL
	}
	return c
}

var (
	defaultClientMu sync.RWMutex
	defaultClient   = NewClient(ClientConfig{})
)

func getDefaultClient() *Client {
	defaultClientMu.RLock()
	c := defaultClient
	defaultClientMu.RUnlock()
	return c
}

// SetDefaultClientForTest 覆盖全局默认纯净度探测客户端（仅用于离线测试），返回恢复函数。
func SetDefaultClientForTest(c *Client) func() {
	defaultClientMu.Lock()
	old := defaultClient
	if c != nil {
		defaultClient = c
	}
	defaultClientMu.Unlock()
	return func() {
		defaultClientMu.Lock()
		defaultClient = old
		defaultClientMu.Unlock()
	}
}

func (c *Client) newHTTPClient(proxyAdapter constant.Proxy, timeout time.Duration) (*http.Client, func(), error) {
	if timeout <= 0 {
		timeout = defaultSourceTimeout
	}
	if c.transport != nil {
		return &http.Client{
			Transport: c.transport,
			Timeout:   timeout,
		}, func() {}, nil
	}
	if proxyAdapter == nil {
		return nil, func() {}, ErrProxyAdapterRequired
	}
	httpClient := utils.NewHTTPClientWithAdapter(proxyAdapter, timeout, &tls.Config{InsecureSkipVerify: true}) // #nosec G402 -- 代理链路兼容自签/中间证书
	return httpClient, func() { utils.CloseHTTPClient(httpClient) }, nil
}

// canDirectByIP 判断当前客户端是否允许对带 {ip} 路径参数的接口执行按目标 IP 直查回退。
// 注意：IPPure 永远不允许走直查，此处仅适用于 ipquery / ProxyCheck / Scamalytics。
func (c *Client) canDirectByIP() bool {
	if c.disableDirectByIP {
		return false
	}
	// 当测试仅注入了代理 mock Transport 而未注入 DirectTransport 时，不主动直连公网避免离线单测逃逸。
	if c.transport != nil && c.directTransport == nil {
		return false
	}
	return true
}

func (c *Client) newDirectHTTPClient(timeout time.Duration) (*http.Client, func(), error) {
	if !c.canDirectByIP() {
		return nil, func() {}, ErrDirectByIPDisabled
	}
	if timeout <= 0 {
		timeout = defaultSourceTimeout
	}
	if c.directTransport != nil {
		return &http.Client{
			Transport: c.directTransport,
			Timeout:   timeout,
		}, func() {}, nil
	}
	httpClient := utils.NewHTTPClientWithAdapter(nil, timeout, nil)
	return httpClient, func() { utils.CloseHTTPClient(httpClient) }, nil
}

// FetchIPPure 使用默认客户端经指定节点 proxyAdapter 拉取 L1 IPPure 质量数据（双域名主备回退）。
func FetchIPPure(ctx context.Context, proxyAdapter constant.Proxy, timeout time.Duration) (*mihomo.QualityCheckResult, error) {
	return getDefaultClient().FetchIPPure(ctx, proxyAdapter, timeout)
}

// FetchIPPure 经指定节点 proxyAdapter 拉取 L1 IPPure 质量数据（优先主域名，网络错误或 5xx 自动回退备用域名）。
func (c *Client) FetchIPPure(ctx context.Context, proxyAdapter constant.Proxy, timeout time.Duration) (*mihomo.QualityCheckResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = defaultSourceTimeout
	}

	candidates := []string{c.ipPurePrimaryURL}
	if c.ipPureFallbackURL != "" && c.ipPureFallbackURL != c.ipPurePrimaryURL {
		candidates = append(candidates, c.ipPureFallbackURL)
	}

	var lastResult *mihomo.QualityCheckResult
	var lastErr error

	for idx, targetURL := range candidates {
		res, shouldFallback, err := c.fetchIPPureOnce(ctx, proxyAdapter, targetURL, timeout)
		lastResult = res
		lastErr = err
		if !shouldFallback || idx == len(candidates)-1 || ctx.Err() != nil {
			return res, err
		}
		utils.Debug("IPPure 主域名 %s 请求失败(%v)，回退备用域名 %s", targetURL, err, candidates[idx+1])
	}

	return lastResult, lastErr
}

func (c *Client) fetchIPPureOnce(ctx context.Context, proxyAdapter constant.Proxy, targetURL string, timeout time.Duration) (*mihomo.QualityCheckResult, bool, error) {
	client, cleanup, err := c.newHTTPClient(proxyAdapter, timeout)
	if err != nil {
		return &mihomo.QualityCheckResult{Status: models.QualityStatusFailed, Reason: err.Error()}, false, err
	}
	defer cleanup()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return &mihomo.QualityCheckResult{Status: models.QualityStatusFailed, Reason: err.Error()}, false, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return &mihomo.QualityCheckResult{Status: models.QualityStatusFailed, Reason: err.Error()}, true, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		reason := fmt.Sprintf("status_%d", resp.StatusCode)
		return &mihomo.QualityCheckResult{Status: models.QualityStatusFailed, Reason: reason}, resp.StatusCode >= http.StatusInternalServerError, fmt.Errorf("ippure %s", reason)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return &mihomo.QualityCheckResult{Status: models.QualityStatusFailed, Reason: err.Error()}, true, err
	}

	var apiResp struct {
		IP            string `json:"ip"`
		IsBroadcast   *bool  `json:"isBroadcast"`
		IsResidential *bool  `json:"isResidential"`
		FraudScore    *int   `json:"fraudScore"`
	}
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return &mihomo.QualityCheckResult{Status: models.QualityStatusFailed, Reason: "invalid_json"}, false, fmt.Errorf("ippure invalid_json: %w", err)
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
		reason := "missing_quality_fields"
		if qualityFamily == models.QualityFamilyIPv6 {
			reason = "incomplete_ipv6_info"
		}
		return &mihomo.QualityCheckResult{
			Status: models.QualityStatusPartial,
			Family: qualityFamily,
			IP:     resultIP,
			Reason: reason,
		}, false, nil
	}

	return &mihomo.QualityCheckResult{
		IsBroadcast:   *apiResp.IsBroadcast,
		IsResidential: *apiResp.IsResidential,
		FraudScore:    *apiResp.FraudScore,
		Status:        models.QualityStatusSuccess,
		Family:        qualityFamily,
		IP:            resultIP,
	}, false, nil
}

// FetchIPQuery 使用默认客户端经节点 proxyAdapter 查询 ipquery.io L2-A 数据源。
func FetchIPQuery(ctx context.Context, proxyAdapter constant.Proxy, ip string, timeout time.Duration) (*IPQueryDetail, error) {
	return getDefaultClient().FetchIPQuery(ctx, proxyAdapter, ip, timeout)
}

// FetchIPQuery 经节点 proxyAdapter 查询 ipquery.io JSON 风险与运营商信息。
func (c *Client) FetchIPQuery(ctx context.Context, proxyAdapter constant.Proxy, ip string, timeout time.Duration) (*IPQueryDetail, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil, errors.New("ip is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = defaultSourceTimeout
	}

	client, cleanup, err := c.newHTTPClient(proxyAdapter, timeout)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	return c.fetchIPQueryWithClient(ctx, client, ip, timeout)
}

// FetchIPQueryDirect 直接按目标落地 IP 查询 ipquery.io（仅在目标节点代理不可达时作为回退使用；URL 显式携带目标 {ip}，不依赖调用方 IP）。
func (c *Client) FetchIPQueryDirect(ctx context.Context, ip string, timeout time.Duration) (*IPQueryDetail, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil, errors.New("ip is empty")
	}
	if net.ParseIP(ip) == nil {
		return nil, fmt.Errorf("invalid target ip: %q", ip)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = defaultSourceTimeout
	}

	client, cleanup, err := c.newDirectHTTPClient(timeout)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	return c.fetchIPQueryWithClient(ctx, client, ip, timeout)
}

func (c *Client) fetchIPQueryWithClient(ctx context.Context, client *http.Client, ip string, timeout time.Duration) (*IPQueryDetail, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/%s?format=json", c.ipQueryBaseURL, url.PathEscape(ip))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ipquery status_%d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}

	var parsed struct {
		IP       string `json:"ip"`
		Location struct {
			CountryCode string `json:"country_code"`
		} `json:"location"`
		ISP struct {
			ASN string `json:"asn"`
			Org string `json:"org"`
			ISP string `json:"isp"`
		} `json:"isp"`
		Risk *struct {
			IsMobile     bool `json:"is_mobile"`
			IsVPN        bool `json:"is_vpn"`
			IsTor        bool `json:"is_tor"`
			IsProxy      bool `json:"is_proxy"`
			IsDatacenter bool `json:"is_datacenter"`
			RiskScore    int  `json:"risk_score"`
		} `json:"risk"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("ipquery invalid_json: %w", err)
	}
	if parsed.Risk == nil {
		return nil, errors.New("ipquery missing risk object")
	}

	return &IPQueryDetail{
		RiskScore:    parsed.Risk.RiskScore,
		IsDatacenter: parsed.Risk.IsDatacenter,
		IsVPN:        parsed.Risk.IsVPN,
		IsTor:        parsed.Risk.IsTor,
		IsProxy:      parsed.Risk.IsProxy,
		IsMobile:     parsed.Risk.IsMobile,
		Country:      strings.ToUpper(strings.TrimSpace(parsed.Location.CountryCode)),
		ASN:          strings.TrimSpace(parsed.ISP.ASN),
		Org:          strings.TrimSpace(parsed.ISP.Org),
		ISP:          strings.TrimSpace(parsed.ISP.ISP),
	}, nil
}

// FetchProxyCheck 使用默认客户端经节点 proxyAdapter 查询 ProxyCheck.io v2 L2-B 数据源。
func FetchProxyCheck(ctx context.Context, proxyAdapter constant.Proxy, ip string, timeout time.Duration) (*ProxyCheckDetail, error) {
	return getDefaultClient().FetchProxyCheck(ctx, proxyAdapter, ip, timeout)
}

func (c *Client) resolveProxyCheckAPIKey() string {
	if c.proxyCheckAPIKey != "" {
		return c.proxyCheckAPIKey
	}
	if database.DB != nil {
		if key, err := models.GetSetting("purity_key_proxycheck"); err == nil && strings.TrimSpace(key) != "" {
			return strings.TrimSpace(key)
		}
		if key, err := models.GetSetting("proxycheck_api_key"); err == nil {
			return strings.TrimSpace(key)
		}
	}
	return ""
}

// FetchProxyCheck 经节点 proxyAdapter 查询 ProxyCheck.io v2 JSON；denied/限流/超时返回错误由调用方优雅降级。
func (c *Client) FetchProxyCheck(ctx context.Context, proxyAdapter constant.Proxy, ip string, timeout time.Duration) (*ProxyCheckDetail, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil, errors.New("ip is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = defaultSourceTimeout
	}

	client, cleanup, err := c.newHTTPClient(proxyAdapter, timeout)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	return c.fetchProxyCheckWithClient(ctx, client, ip, timeout)
}

// FetchProxyCheckDirect 直接按目标落地 IP 查询 ProxyCheck.io v2（仅在目标节点代理不可达时作为回退使用；URL 显式携带目标 {ip}）。
func (c *Client) FetchProxyCheckDirect(ctx context.Context, ip string, timeout time.Duration) (*ProxyCheckDetail, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil, errors.New("ip is empty")
	}
	if net.ParseIP(ip) == nil {
		return nil, fmt.Errorf("invalid target ip: %q", ip)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = defaultSourceTimeout
	}

	client, cleanup, err := c.newDirectHTTPClient(timeout)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	return c.fetchProxyCheckWithClient(ctx, client, ip, timeout)
}

func (c *Client) fetchProxyCheckWithClient(ctx context.Context, client *http.Client, ip string, timeout time.Duration) (*ProxyCheckDetail, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/v2/%s?vpn=1&asn=1&risk=1", c.proxyCheckBaseURL, url.PathEscape(ip))
	if apiKey := c.resolveProxyCheckAPIKey(); apiKey != "" {
		endpoint += "&key=" + url.QueryEscape(apiKey)
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("proxycheck status_%d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, fmt.Errorf("proxycheck invalid_json: %w", err)
	}

	var status string
	if rawStatus, ok := top["status"]; ok {
		_ = json.Unmarshal(rawStatus, &status)
	}
	statusLower := strings.ToLower(strings.TrimSpace(status))
	if statusLower == "denied" || statusLower == "error" {
		var message string
		if rawMsg, ok := top["message"]; ok {
			_ = json.Unmarshal(rawMsg, &message)
		}
		return nil, fmt.Errorf("proxycheck %s: %s", statusLower, strings.TrimSpace(message))
	}

	ipRaw, ok := top[ip]
	if !ok {
		// 兼容 IPv6 缩写形式差异：查找第一个非元数据的 JSON 对象键
		for k, v := range top {
			switch strings.ToLower(k) {
			case "status", "message", "node", "query time", "block", "block_reason":
				continue
			}
			trimmed := strings.TrimSpace(string(v))
			if strings.HasPrefix(trimmed, "{") {
				ipRaw = v
				ok = true
				break
			}
		}
	}
	if !ok {
		return nil, errors.New("proxycheck missing ip entry")
	}

	var entry struct {
		Proxy    string          `json:"proxy"`
		Type     string          `json:"type"`
		Risk     json.RawMessage `json:"risk"`
		Provider string          `json:"provider"`
		ISOCode  string          `json:"isocode"`
		ASN      string          `json:"asn"`
		Operator *struct {
			Name string `json:"name"`
		} `json:"operator"`
		Devices *struct {
			Address json.RawMessage `json:"address"`
			Subnet  json.RawMessage `json:"subnet"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(ipRaw, &entry); err != nil {
		return nil, fmt.Errorf("proxycheck invalid ip object: %w", err)
	}

	riskVal := parseFlexibleInt(entry.Risk)
	provider := strings.TrimSpace(entry.Provider)
	if provider == "" && entry.Operator != nil {
		provider = strings.TrimSpace(entry.Operator.Name)
	}

	detail := &ProxyCheckDetail{
		Risk:     riskVal,
		IsProxy:  strings.EqualFold(strings.TrimSpace(entry.Proxy), "yes"),
		Type:     strings.TrimSpace(entry.Type),
		Provider: provider,
		Country:  strings.ToUpper(strings.TrimSpace(entry.ISOCode)),
		ASN:      strings.TrimSpace(entry.ASN),
	}
	if entry.Devices != nil {
		if addr, ok := parseOptionalInt(entry.Devices.Address); ok {
			detail.DevicesAddress = &addr
		}
		if sub, ok := parseOptionalInt(entry.Devices.Subnet); ok {
			detail.DevicesSubnet = &sub
		}
	}
	return detail, nil
}

func parseOptionalInt(raw json.RawMessage) (int, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false
	}
	var i int
	if err := json.Unmarshal(raw, &i); err == nil {
		return i, true
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int(f), true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func parseFlexibleInt(raw json.RawMessage) int {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0
	}
	var i int
	if err := json.Unmarshal(raw, &i); err == nil {
		return i
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int(f)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n
		}
	}
	return 0
}

var (
	scamJSONScoreRe          = regexp.MustCompile(`(?i)"score"\s*:\s*"?(\d{1,3})"?`)
	scamHeadingScoreRe       = regexp.MustCompile(`(?i)Fraud\s+Score\s*[:：]?\s*(?:<[^>]+>\s*)*(\d{1,3})`)
	scamTableRowRe           = regexp.MustCompile(`(?is)<tr[^>]*>\s*<th[^>]*>(.*?)</th>\s*<td([^>]*)>(.*?)</td>\s*</tr>`)
	scamHTMLTagRe            = regexp.MustCompile(`(?s)<[^>]+>`)
	scamNumberRe             = regexp.MustCompile(`\d{1,3}`)
	scamResProxyScoreInline  = regexp.MustCompile(`(?i)Residential\s+Proxy\s+Score[^0-9]{0,60}(\d{1,3})`)
	scamBlacklistCanonical   = []string{"Firehol", "IP2ProxyLite", "IPsum", "Spamhaus", "X4Bnet Spambot"}
	scamProxyFlagCanonical   = []string{"Anonymizing VPN", "Tor Exit Node", "Server", "Public Proxy", "Web Proxy", "Search Engine Robot"}
	scamChallengeBodyMarkers = []string{
		"cf-turnstile",
		"/cdn-cgi/challenge-platform",
		"challenge-platform",
		"just a moment...",
		"attention required! | cloudflare",
		"verify you are human",
		"g-recaptcha",
		"hcaptcha",
	}
)

// FetchScamalytics 使用默认客户端按需经节点 proxyAdapter 只读获取 Scamalytics HTML 报告。
// 遇到反爬挑战或非 200 状态码立即优雅跳过，绝不尝试绕过或求解。
func FetchScamalytics(ctx context.Context, proxyAdapter constant.Proxy, ip string, timeout time.Duration) (*ScamalyticsDetail, bool, string, error) {
	return getDefaultClient().FetchScamalytics(ctx, proxyAdapter, ip, timeout)
}

// FetchScamalytics 按需只读请求 Scamalytics HTML 页面并解析 Fraud Score、住宅代理分、5大黑名单与6类代理标记。
func (c *Client) FetchScamalytics(ctx context.Context, proxyAdapter constant.Proxy, ip string, timeout time.Duration) (*ScamalyticsDetail, bool, string, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil, true, "empty_ip", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}

	client, cleanup, err := c.newHTTPClient(proxyAdapter, timeout)
	if err != nil {
		return nil, true, "proxy_unavailable", err
	}
	defer cleanup()

	return c.fetchScamalyticsWithClient(ctx, client, ip, timeout)
}

// FetchScamalyticsDirect 仅用于单节点按需体检在目标节点代理不可达时按目标落地 IP 只读回退查询 Scamalytics。
// 遇到反爬挑战或非 200 状态码同样立即优雅跳过，绝不尝试绕过或求解。
func (c *Client) FetchScamalyticsDirect(ctx context.Context, ip string, timeout time.Duration) (*ScamalyticsDetail, bool, string, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil, true, "empty_ip", nil
	}
	if net.ParseIP(ip) == nil {
		return nil, true, "invalid_ip", fmt.Errorf("invalid target ip: %q", ip)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}

	client, cleanup, err := c.newDirectHTTPClient(timeout)
	if err != nil {
		return nil, true, "direct_disabled", err
	}
	defer cleanup()

	return c.fetchScamalyticsWithClient(ctx, client, ip, timeout)
}

func (c *Client) fetchScamalyticsWithClient(ctx context.Context, client *http.Client, ip string, timeout time.Duration) (*ScamalyticsDetail, bool, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/ip/%s", c.scamalyticsBaseURL, url.PathEscape(ip))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, true, "request_error", err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := client.Do(req)
	if err != nil {
		return nil, true, "network_error", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, true, fmt.Sprintf("challenge_or_status_%d", resp.StatusCode), nil
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, true, "read_error", err
	}
	body := string(bodyBytes)

	if isAntiBotChallengeHTML(body) {
		return nil, true, "challenge_or_status_blocked", nil
	}

	detail, ok := ParseScamalyticsHTML(body)
	if !ok {
		return nil, true, "unparseable_html", nil
	}
	return detail, false, "", nil
}

func isAntiBotChallengeHTML(body string) bool {
	lower := strings.ToLower(body)
	for _, marker := range scamChallengeBodyMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func stripHTMLText(raw string) string {
	clean := scamHTMLTagRe.ReplaceAllString(raw, " ")
	clean = html.UnescapeString(clean)
	return strings.TrimSpace(strings.Join(strings.Fields(clean), " "))
}

// ParseScamalyticsHTML 从 Scamalytics IP 详情页 HTML 中提取欺诈分、可选住宅代理分、5 大黑名单与 6 类代理特征。
func ParseScamalyticsHTML(body string) (*ScamalyticsDetail, bool) {
	score := -1
	if m := scamJSONScoreRe.FindStringSubmatch(body); len(m) >= 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 && n <= 100 {
			score = n
		}
	}
	if score < 0 {
		if m := scamHeadingScoreRe.FindStringSubmatch(body); len(m) >= 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 && n <= 100 {
				score = n
			}
		}
	}

	blacklists := make(map[string]bool, len(scamBlacklistCanonical))
	for _, name := range scamBlacklistCanonical {
		blacklists[name] = false
	}
	proxies := make(map[string]bool, len(scamProxyFlagCanonical))
	for _, name := range scamProxyFlagCanonical {
		proxies[name] = false
	}

	var (
		resProxyScore     *int
		lastProxyProvider string
	)

	rows := scamTableRowRe.FindAllStringSubmatch(body, -1)
	for _, row := range rows {
		if len(row) < 4 {
			continue
		}
		headerText := stripHTMLText(row[1])
		headerLower := strings.ToLower(headerText)
		tdAttrsLower := strings.ToLower(row[2])
		cellText := stripHTMLText(row[3])
		cellLower := strings.ToLower(cellText)

		if score < 0 && strings.Contains(headerLower, "fraud score") {
			if numStr := scamNumberRe.FindString(cellText); numStr != "" {
				if n, err := strconv.Atoi(numStr); err == nil && n >= 0 && n <= 100 {
					score = n
				}
			}
			continue
		}

		if strings.Contains(headerLower, "residential proxy score") {
			if numStr := scamNumberRe.FindString(cellText); numStr != "" {
				if n, err := strconv.Atoi(numStr); err == nil && n >= 0 && n <= 100 {
					v := n
					resProxyScore = &v
				}
			}
			continue
		}

		if strings.Contains(headerLower, "last proxy provider") {
			if cellText != "" && !strings.EqualFold(cellText, "n/a") && !strings.EqualFold(cellText, "none") && cellText != "-" {
				lastProxyProvider = cellText
			}
			continue
		}

		for _, blName := range scamBlacklistCanonical {
			if strings.Contains(headerLower, strings.ToLower(blName)) {
				blacklists[blName] = parseScamalyticsYesCell(cellLower, tdAttrsLower)
			}
		}

		for _, flagName := range scamProxyFlagCanonical {
			if strings.Contains(headerLower, strings.ToLower(flagName)) {
				proxies[flagName] = parseScamalyticsYesCell(cellLower, tdAttrsLower)
			}
		}
	}

	if resProxyScore == nil {
		if m := scamResProxyScoreInline.FindStringSubmatch(body); len(m) >= 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 && n <= 100 {
				v := n
				resProxyScore = &v
			}
		}
	}

	if score < 0 {
		return nil, false
	}

	return &ScamalyticsDetail{
		Score:                 score,
		ResidentialProxyScore: resProxyScore,
		LastProxyProvider:     lastProxyProvider,
		Blacklists:            blacklists,
		Proxies:               proxies,
	}, true
}

func parseScamalyticsYesCell(cellLower string, tdAttrsLower string) bool {
	if cellLower == "yes" || strings.HasPrefix(cellLower, "yes ") || strings.HasPrefix(cellLower, "yes,") || strings.Contains(cellLower, "listed") {
		return true
	}
	if cellLower == "no" || strings.HasPrefix(cellLower, "no ") || strings.Contains(cellLower, "clean") || cellLower == "n/a" || cellLower == "-" {
		return false
	}
	return strings.Contains(tdAttrsLower, "risk high") || strings.Contains(tdAttrsLower, "risk_high")
}
