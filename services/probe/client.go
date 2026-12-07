package probe

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sublink/models"
	"time"
)

// ClientConfig 远端探针客户端配置
type ClientConfig struct {
	ProbeURLs     []string
	Token         string
	ProxyURL      string
	HealthTimeout time.Duration
}

// Client 远端探针 HTTP 客户端
type Client struct {
	probeURLs     []string
	token         string
	healthTimeout time.Duration
	transport     *http.Transport
}

// NewClient 创建独立 Transport（不读取全局环境变量代理）的远端探针客户端
func NewClient(cfg ClientConfig) (*Client, error) {
	cleanedURLs := make([]string, 0, len(cfg.ProbeURLs))
	for _, raw := range cfg.ProbeURLs {
		for _, item := range models.ParseProbeURLList(raw) {
			parsed, err := url.Parse(item)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return nil, fmt.Errorf("无效的远端探针地址: %s", item)
			}
			cleanedURLs = append(cleanedURLs, strings.TrimRight(item, "/"))
		}
	}
	if len(cleanedURLs) == 0 {
		return nil, fmt.Errorf("%w: 未配置探针地址", ErrNoHealthyProbe)
	}

	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil, fmt.Errorf("%w: 未配置探针密钥", ErrNoHealthyProbe)
	}

	transport, err := buildProbeTransport(strings.TrimSpace(cfg.ProxyURL))
	if err != nil {
		return nil, err
	}

	healthTimeout := cfg.HealthTimeout
	if healthTimeout <= 0 {
		healthTimeout = 4 * time.Second
	}

	return &Client{
		probeURLs:     cleanedURLs,
		token:         token,
		healthTimeout: healthTimeout,
		transport:     transport,
	}, nil
}

// CloseIdleConnections 主动释放客户端持有的空闲连接池
func (c *Client) CloseIdleConnections() {
	if c != nil && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

// SelectHealthyProbe 按主备顺序探测首个健康可用的探针节点，全部不可用时返回包裹 ErrNoHealthyProbe 的错误
func (c *Client) SelectHealthyProbe(ctx context.Context) (*HealthCheckResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	errs := make([]string, 0, len(c.probeURLs))
	for _, targetURL := range c.probeURLs {
		result, err := c.CheckHealth(ctx, targetURL)
		if err == nil {
			return result, nil
		}
		errs = append(errs, fmt.Sprintf("%s (%v)", targetURL, err))
	}
	return nil, fmt.Errorf("%w: %s", ErrNoHealthyProbe, strings.Join(errs, "; "))
}

// CheckHealth 请求指定探针节点的健康检查接口并测量往返延迟
func (c *Client) CheckHealth(parentCtx context.Context, baseURL string) (*HealthCheckResult, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, c.healthTimeout)
	defer cancel()

	endpoint := strings.TrimRight(baseURL, "/") + "/api/v1/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpClient := &http.Client{
		Transport: c.transport,
		Timeout:   c.healthTimeout,
	}

	start := time.Now()
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	rttMs := time.Since(start).Milliseconds()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("探针认证失败 (HTTP 401)")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("探针状态异常 (HTTP %d)", resp.StatusCode)
	}

	var health HealthResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&health); err != nil {
		return nil, fmt.Errorf("解析探针健康响应失败: %v", err)
	}
	if !strings.EqualFold(health.Status, "ok") {
		return nil, fmt.Errorf("探针返回非就绪状态: %s", health.Status)
	}

	return &HealthCheckResult{
		TargetURL: strings.TrimRight(baseURL, "/"),
		RTTMs:     rttMs,
		Health:    health,
	}, nil
}

// ProbeBatch 提交单批次节点至指定探针执行检测
func (c *Client) ProbeBatch(parentCtx context.Context, baseURL string, batchReq BatchProbeRequest) (*BatchProbeResponse, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	bodyBytes, err := json.Marshal(batchReq)
	if err != nil {
		return nil, fmt.Errorf("序列化探测批次失败: %v", err)
	}

	perNodeBudget := time.Duration(batchReq.TimeoutSeconds) * time.Second
	if perNodeBudget <= 0 {
		perNodeBudget = 8 * time.Second
	}
	if batchReq.DetectCountry {
		perNodeBudget += 4 * time.Second
	}
	if batchReq.DetectQuality {
		perNodeBudget += 6 * time.Second
	}
	if batchReq.DetectUnlock {
		perNodeBudget += 8 * time.Second
	}

	conc := batchReq.Concurrency
	if conc <= 0 {
		conc = 16
	}
	rounds := (len(batchReq.Nodes) + conc - 1) / conc
	if rounds < 1 {
		rounds = 1
	}
	batchTimeout := time.Duration(rounds)*perNodeBudget + 20*time.Second
	if batchTimeout < 45*time.Second {
		batchTimeout = 45 * time.Second
	}

	ctx, cancel := context.WithTimeout(parentCtx, batchTimeout)
	defer cancel()

	endpoint := strings.TrimRight(baseURL, "/") + "/api/v1/probe/batch"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpClient := &http.Client{
		Transport: c.transport,
		Timeout:   batchTimeout,
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		rawMsg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("探针批次执行失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(rawMsg)))
	}

	var batchResp BatchProbeResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&batchResp); err != nil {
		return nil, fmt.Errorf("解析探针批次响应失败: %v", err)
	}
	return &batchResp, nil
}

func buildProbeTransport(rawProxyURL string) (*http.Transport, error) {
	baseDialer := &net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 nil, // 显式禁用环境变量代理，防止误走宿主机其他代理
		DialContext:           baseDialer.DialContext,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   8 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	if rawProxyURL == "" {
		return transport, nil
	}

	parsedProxy, err := url.Parse(rawProxyURL)
	if err != nil || parsedProxy.Host == "" {
		return nil, fmt.Errorf("无效的隧道代理地址: %s", rawProxyURL)
	}

	switch strings.ToLower(parsedProxy.Scheme) {
	case "http", "https":
		transport.Proxy = http.ProxyURL(parsedProxy)
		return transport, nil
	case "socks5", "socks5h":
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialSOCKS5Context(ctx, baseDialer, parsedProxy, network, addr)
		}
		return transport, nil
	default:
		return nil, fmt.Errorf("不支持的隧道代理协议: %s（支持 http/https/socks5/socks5h）", parsedProxy.Scheme)
	}
}

// dialSOCKS5Context 使用纯标准库建立 RFC 1928 SOCKS5 连接（支持免密与账号密码认证及远端域名解析）
func dialSOCKS5Context(ctx context.Context, baseDialer *net.Dialer, proxyURL *url.URL, network, targetAddr string) (net.Conn, error) {
	if !strings.HasPrefix(network, "tcp") {
		return nil, fmt.Errorf("SOCKS5 仅支持 TCP 连接: %s", network)
	}

	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return nil, err
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum <= 0 || portNum > 65535 {
		return nil, fmt.Errorf("无效的目标端口: %s", portStr)
	}

	proxyHost := proxyURL.Host
	if _, _, splitErr := net.SplitHostPort(proxyHost); splitErr != nil {
		proxyHost = net.JoinHostPort(proxyHost, "1080")
	}

	conn, err := baseDialer.DialContext(ctx, "tcp", proxyHost)
	if err != nil {
		return nil, err
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	var username, password string
	hasAuth := false
	if proxyURL.User != nil {
		username = proxyURL.User.Username()
		password, _ = proxyURL.User.Password()
		hasAuth = username != "" || password != ""
	}

	var greeting []byte
	if hasAuth {
		greeting = []byte{0x05, 0x02, 0x00, 0x02}
	} else {
		greeting = []byte{0x05, 0x01, 0x00}
	}
	if _, err := conn.Write(greeting); err != nil {
		_ = conn.Close()
		return nil, err
	}

	methodResp := make([]byte, 2)
	if _, err := io.ReadFull(conn, methodResp); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if methodResp[0] != 0x05 {
		_ = conn.Close()
		return nil, fmt.Errorf("无效的 SOCKS5 版本响应: %d", methodResp[0])
	}

	switch methodResp[1] {
	case 0x00:
		// 无需认证
	case 0x02:
		if !hasAuth || len(username) > 255 || len(password) > 255 {
			_ = conn.Close()
			return nil, fmt.Errorf("SOCKS5 代理要求有效账号密码认证")
		}
		authReq := make([]byte, 0, 3+len(username)+len(password))
		authReq = append(authReq, 0x01, byte(len(username)))
		authReq = append(authReq, []byte(username)...)
		authReq = append(authReq, byte(len(password)))
		authReq = append(authReq, []byte(password)...)
		if _, err := conn.Write(authReq); err != nil {
			_ = conn.Close()
			return nil, err
		}
		authResp := make([]byte, 2)
		if _, err := io.ReadFull(conn, authResp); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if authResp[1] != 0x00 {
			_ = conn.Close()
			return nil, fmt.Errorf("SOCKS5 账号密码认证失败")
		}
	default:
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 代理不支持请求的认证方式: %d", methodResp[1])
	}

	connectReq := []byte{0x05, 0x01, 0x00}
	if parsedIP := net.ParseIP(host); parsedIP != nil {
		if ip4 := parsedIP.To4(); ip4 != nil {
			connectReq = append(connectReq, 0x01)
			connectReq = append(connectReq, ip4...)
		} else {
			connectReq = append(connectReq, 0x04)
			connectReq = append(connectReq, parsedIP.To16()...)
		}
	} else {
		if len(host) > 255 {
			_ = conn.Close()
			return nil, fmt.Errorf("目标域名过长")
		}
		connectReq = append(connectReq, 0x03, byte(len(host)))
		connectReq = append(connectReq, []byte(host)...)
	}
	portBytes := make([]byte, 2)
	binary.BigEndian.PutUint16(portBytes, uint16(portNum))
	connectReq = append(connectReq, portBytes...)

	if _, err := conn.Write(connectReq); err != nil {
		_ = conn.Close()
		return nil, err
	}

	replyHead := make([]byte, 4)
	if _, err := io.ReadFull(conn, replyHead); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if replyHead[1] != 0x00 {
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 连接目标失败 (code=%d)", replyHead[1])
	}

	var discardLen int
	switch replyHead[3] {
	case 0x01:
		discardLen = 4 + 2
	case 0x04:
		discardLen = 16 + 2
	case 0x03:
		domLen := make([]byte, 1)
		if _, err := io.ReadFull(conn, domLen); err != nil {
			_ = conn.Close()
			return nil, err
		}
		discardLen = int(domLen[0]) + 2
	default:
		_ = conn.Close()
		return nil, fmt.Errorf("未知的 SOCKS5 地址类型: %d", replyHead[3])
	}
	if _, err := io.CopyN(io.Discard, conn, int64(discardLen)); err != nil {
		_ = conn.Close()
		return nil, err
	}

	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}
