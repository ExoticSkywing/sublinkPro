package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sublink/internal/yamlutil"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/services/mihomo"
	"sublink/services/notifications"
	"sublink/utils"
	"time"

	mihomoage "github.com/metacubex/mihomo/component/age"
	"gopkg.in/yaml.v3"
)

// TaskReporter 任务报告接口，用于解耦任务管理
// 由 scheduler 传入实现，避免 node 包导入 services 包导致的循环依赖
type TaskReporter interface {
	// UpdateTotal 更新任务总数（在解析完订阅后调用）
	UpdateTotal(total int)
	// ReportProgress 报告任务进度
	ReportProgress(current int, currentItem string, result any)
	// ReportComplete 报告任务完成
	ReportComplete(message string, result any)
	// ReportFail 报告任务失败
	ReportFail(errMsg string)
}

// NoOpTaskReporter 空实现，当没有传入reporter时使用
type NoOpTaskReporter struct{}

func (n *NoOpTaskReporter) UpdateTotal(total int)                                      {}
func (n *NoOpTaskReporter) ReportProgress(current int, currentItem string, result any) {}
func (n *NoOpTaskReporter) ReportComplete(message string, result any)                  {}
func (n *NoOpTaskReporter) ReportFail(errMsg string)                                   {}

// NodeFilterReportItem describes one node removed by a global or airport-level
// filtering rule during subscription import.
type NodeFilterReportItem struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol,omitempty"`
	Stage    string `json:"stage"`
	Reason   string `json:"reason"`
}

// NodeFilterSummary contains the source node count and the filtering result
// for one subscription update. It is included in the task result and persisted
// on the airport record so the latest successful report remains reviewable.
type NodeFilterSummary struct {
	Total           int                    `json:"total"`
	Retained        int                    `json:"retained"`
	Filtered        int                    `json:"filtered"`
	GlobalFiltered  int                    `json:"globalFiltered"`
	AirportFiltered int                    `json:"airportFiltered"`
	GeneratedAt     time.Time              `json:"generatedAt"`
	Nodes           []NodeFilterReportItem `json:"nodes"`
}

const (
	// providerResponseSizeLimit 限制单个 provider 响应体大小，兼顾大型机场节点列表与内存上界。
	providerResponseSizeLimit int64 = 16 << 20
	// selectedProviderCountLimit 限制单次订阅展开的 provider 数量，避免异常配置触发无界外部请求。
	selectedProviderCountLimit = 64
)

// UsageInfo 订阅用量信息（从 subscription-userinfo header 解析）
type UsageInfo struct {
	Upload   int64 // 已上传流量（字节）
	Download int64 // 已下载流量（字节）
	Total    int64 // 总流量配额（字节）
	Expire   int64 // 订阅过期时间（Unix时间戳）
}

// ParseSubscriptionUserInfo 解析 subscription-userinfo header
// 格式: upload=189594657; download=39476274625; total=108447924224; expire=1768890123
func ParseSubscriptionUserInfo(headerValue string) *UsageInfo {
	if headerValue == "" {
		return nil
	}

	info := &UsageInfo{}
	// 按分号分割各个字段
	parts := strings.Split(headerValue, ";")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		// 按等号分割键值对
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.TrimSpace(kv[0])
		value := strings.TrimSpace(kv[1])

		switch key {
		case "upload":
			if v, err := strconv.ParseInt(value, 10, 64); err == nil {
				info.Upload = v
			}
		case "download":
			if v, err := strconv.ParseInt(value, 10, 64); err == nil {
				info.Download = v
			}
		case "total":
			if v, err := strconv.ParseInt(value, 10, 64); err == nil {
				info.Total = v
			}
		case "expire":
			if v, err := strconv.ParseInt(value, 10, 64); err == nil {
				info.Expire = v
			}
		}
	}

	// 如果所有字段都为0，则认为解析失败
	if info.Upload == 0 && info.Download == 0 && info.Total == 0 && info.Expire == 0 {
		return nil
	}

	return info
}

// FailedUsageInfo 返回表示用量信息获取失败的特殊值
// 使用 -1 作为 Total 字段的标记，表示开启了获取但机场不支持
func FailedUsageInfo() *UsageInfo {
	return &UsageInfo{
		Upload:   0,
		Download: 0,
		Total:    -1, // -1 表示获取失败
		Expire:   0,
	}
}

type ClashConfig struct {
	Proxies            []protocol.Proxy              `yaml:"proxies"`
	ProxyProviders     map[string]ClashProxyProvider `yaml:"proxy-providers"`
	ProxyProviderOrder []string                      `yaml:"-"`
	ProxyGroups        []ClashProxyGroup             `yaml:"proxy-groups"`
	incompleteLinks    bool
}

type ClashProxyProvider struct {
	Type         string              `yaml:"type"`
	URL          string              `yaml:"url"`
	Proxies      []protocol.Proxy    `yaml:"proxies"`
	AgeSecretKey string              `yaml:"age-secret-key"`
	Header       map[string][]string `yaml:"header"`
}

type ClashProxyGroup struct {
	Use                 []string `yaml:"use"`
	IncludeAll          bool     `yaml:"include-all"`
	IncludeAllProviders bool     `yaml:"include-all-providers"`
}

func (g *ClashProxyGroup) UnmarshalYAML(value *yaml.Node) error {
	type groupAlias ClashProxyGroup
	var decoded groupAlias
	if err := yamlutil.DecodeWithStringBools(value, &decoded); err != nil {
		return err
	}
	*g = ClashProxyGroup(decoded)
	return nil
}

type namedClashProxyProvider struct {
	Name     string
	Provider ClashProxyProvider
}

func (c *ClashConfig) UnmarshalYAML(value *yaml.Node) error {
	type rawClashConfig struct {
		Proxies        []protocol.Proxy              `yaml:"proxies"`
		ProxyProviders map[string]ClashProxyProvider `yaml:"proxy-providers"`
		ProxyGroups    []ClashProxyGroup             `yaml:"proxy-groups"`
	}

	var raw rawClashConfig
	if err := value.Decode(&raw); err != nil {
		return err
	}

	c.Proxies = filterBuiltinPseudoProxies(raw.Proxies)
	if len(raw.ProxyProviders) > 0 {
		cleanedProviders := make(map[string]ClashProxyProvider, len(raw.ProxyProviders))
		for name, provider := range raw.ProxyProviders {
			provider.Proxies = filterBuiltinPseudoProxies(provider.Proxies)
			cleanedProviders[name] = provider
		}
		c.ProxyProviders = cleanedProviders
	} else {
		c.ProxyProviders = nil
	}
	c.ProxyGroups = raw.ProxyGroups
	c.ProxyProviderOrder = orderedClashProxyProviderNames(value)
	return nil
}

// isBuiltinPseudoProxyType 判断是否为 Clash / Mihomo 内置伪出站类型（如 direct / reject / dns / pass 等非远端服务器节点）。
func isBuiltinPseudoProxyType(proxyType string) bool {
	switch strings.ToLower(strings.TrimSpace(proxyType)) {
	case "direct", "dns", "reject", "reject-drop", "pass", "compatible", "rematch":
		return true
	default:
		return false
	}
}

func filterBuiltinPseudoProxies(proxies []protocol.Proxy) []protocol.Proxy {
	if len(proxies) == 0 {
		return nil
	}
	filtered := make([]protocol.Proxy, 0, len(proxies))
	for _, proxy := range proxies {
		if isBuiltinPseudoProxyType(proxy.Type) {
			continue
		}
		filtered = append(filtered, proxy)
	}
	return filtered
}

func isLocalAgeSecretHeaderKey(key string) bool {
	return strings.EqualFold(strings.TrimSpace(key), "X-Age-Secret-Key") ||
		strings.EqualFold(strings.TrimSpace(key), "Age-Secret-Key")
}

func splitAgeSecretKeys(rawKeys ...string) []string {
	seen := make(map[string]bool)
	result := make([]string, 0)
	for _, raw := range rawKeys {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == ';' || r == '\r' || r == '\n'
		}) {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || seen[trimmed] {
				continue
			}
			seen[trimmed] = true
			result = append(result, trimmed)
		}
	}
	return result
}

// collectLocalAgeSecretKeys 收集用于本地解密 age 订阅的私钥（URL #fragment、本地专用请求头 X-Age-Secret-Key、环境变量），这些私钥绝不随 HTTP 请求外发。
func collectLocalAgeSecretKeys(rawURL string, requestHeaders models.AirportRequestHeaders) []string {
	candidates := make([]string, 0, len(requestHeaders)+3)
	if parsed, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && parsed.Fragment != "" {
		frag := strings.TrimSpace(parsed.Fragment)
		if decodedFrag, errUnescape := url.QueryUnescape(frag); errUnescape == nil {
			frag = strings.TrimSpace(decodedFrag)
		}
		lowerFrag := strings.ToLower(frag)
		upperFrag := strings.ToUpper(frag)
		switch {
		case strings.HasPrefix(lowerFrag, "age-secret-key="):
			candidates = append(candidates, frag[len("age-secret-key="):])
		case strings.HasPrefix(upperFrag, "AGE-SECRET-KEY-1") || strings.HasPrefix(upperFrag, "AGE-SECRET-KEY-PQ-1"):
			candidates = append(candidates, frag)
		}
	}
	for _, header := range requestHeaders {
		if isLocalAgeSecretHeaderKey(header.Key) && strings.TrimSpace(header.Value) != "" {
			candidates = append(candidates, header.Value)
		}
	}
	if envKey := strings.TrimSpace(os.Getenv("SUBLINK_AGE_SECRET_KEY")); envKey != "" {
		candidates = append(candidates, envKey)
	}
	if envKey := strings.TrimSpace(os.Getenv("CLASH_AGE_SECRET_KEY")); envKey != "" {
		candidates = append(candidates, envKey)
	}
	return splitAgeSecretKeys(candidates...)
}

// decryptAgePayloadIfNeeded 检测并解密 Mihomo 兼容的 age armor 加密订阅负载；若非 age 密文则原样返回。
func decryptAgePayloadIfNeeded(data []byte, secretKeys ...string) ([]byte, error) {
	keys := splitAgeSecretKeys(secretKeys...)
	if len(keys) > 0 {
		if err := mihomoage.VeritySecretKeys(keys...); err != nil {
			return nil, fmt.Errorf("无效的 age-secret-key: %w", err)
		}
	}

	trimmed := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	trimmed = bytes.TrimLeft(trimmed, " \t\r\n")
	if !bytes.HasPrefix(trimmed, []byte(mihomoage.FileHeader)) {
		return data, nil
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("检测到 age 加密订阅内容，但未提供 age-secret-key（可在机场自定义请求头配置 X-Age-Secret-Key，或由 proxy-providers 声明 age-secret-key）")
	}

	decrypted, err := mihomoage.DecryptBytes(trimmed, keys...)
	if err != nil {
		return nil, fmt.Errorf("age 订阅解密失败: %w", err)
	}
	return decrypted, nil
}

func orderedClashProxyProviderNames(value *yaml.Node) []string {
	if value.Kind == yaml.DocumentNode && len(value.Content) > 0 {
		value = value.Content[0]
	}
	if value.Kind != yaml.MappingNode {
		return nil
	}

	for i := 0; i+1 < len(value.Content); i += 2 {
		if value.Content[i].Value != "proxy-providers" {
			continue
		}
		providersNode := value.Content[i+1]
		if providersNode.Kind != yaml.MappingNode {
			return nil
		}

		providerNames := make([]string, 0, len(providersNode.Content)/2)
		for j := 0; j+1 < len(providersNode.Content); j += 2 {
			providerNames = append(providerNames, strings.TrimSpace(providersNode.Content[j].Value))
		}
		return providerNames
	}

	return nil
}

// isTLSError 检测是否为 TLS 证书相关错误
func isTLSError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "x509:") ||
		strings.Contains(errStr, "certificate") ||
		strings.Contains(errStr, "tls:") ||
		strings.Contains(errStr, "TLS")
}

// LoadClashConfigFromURL 从指定 URL 加载 Clash 配置
// 支持 YAML 格式和 Base64 编码的订阅链接
// id: 订阅ID
// url: 订阅链接
// subName: 订阅名称
// downloadWithProxy: 是否使用代理下载
// proxyLink: 代理链接 (可选)
// userAgent: 请求的 User-Agent (可选，默认 Clash)
func LoadClashConfigFromURL(id int, urlStr string, subName string, downloadWithProxy bool, proxyLink string, userAgent string) (*UsageInfo, error) {
	_, usageInfo, err := LoadClashConfigFromURLWithReporter(context.TODO(), id, urlStr, subName, downloadWithProxy, proxyLink, userAgent, nil, nil, false, true)
	return usageInfo, err
}

func applyRequestHeaders(req *http.Request, userAgent string, requestHeaders models.AirportRequestHeaders) {
	resolvedUserAgent := strings.TrimSpace(userAgent)
	if resolvedUserAgent == "" {
		resolvedUserAgent = "clash.meta"
	}
	req.Header.Set("User-Agent", resolvedUserAgent)

	for _, header := range requestHeaders {
		if header.Key == "" || strings.EqualFold(header.Key, "User-Agent") || isLocalAgeSecretHeaderKey(header.Key) {
			continue
		}
		req.Header.Add(header.Key, header.Value)
	}
}

func applyProviderYAMLHeaders(req *http.Request, explicitUserAgent string, providerHeaders map[string][]string) {
	if len(providerHeaders) == 0 {
		return
	}
	for key, values := range providerHeaders {
		trimmedKey := strings.TrimSpace(key)
		if trimmedKey == "" || isLocalAgeSecretHeaderKey(trimmedKey) || len(values) == 0 {
			continue
		}
		if strings.EqualFold(trimmedKey, "User-Agent") {
			// 若用户在机场配置里显式指定了 UA，则优先尊重用户配置；否则采用 provider 声明的首个非空 UA。
			if strings.TrimSpace(explicitUserAgent) != "" {
				continue
			}
			for _, v := range values {
				if ua := strings.TrimSpace(v); ua != "" {
					req.Header.Set("User-Agent", ua)
					break
				}
			}
			continue
		}
		if req.Header.Get(trimmedKey) != "" {
			continue
		}
		for _, v := range values {
			if val := strings.TrimSpace(v); val != "" {
				req.Header.Add(trimmedKey, val)
			}
		}
	}
}

func canonicalSubscriptionURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	parsed.Fragment = ""
	return parsed.String()
}

func expandClashProxyProviders(ctx context.Context, client *http.Client, rootSubscriptionURL string, config *ClashConfig, userAgent string, requestHeaders models.AirportRequestHeaders) error {
	providers := selectClashProxyProviders(config, rootSubscriptionURL)
	if len(providers) == 0 {
		return nil
	}
	if len(providers) > selectedProviderCountLimit {
		return fmt.Errorf("proxy-providers 数量过多: %d，最多允许 %d 个", len(providers), selectedProviderCountLimit)
	}

	rootHost := normalizedURLHost(rootSubscriptionURL)
	extraAgeKeys := collectLocalAgeSecretKeys(rootSubscriptionURL, requestHeaders)
	providerErrors := make([]string, 0)
	for _, item := range providers {
		if len(item.Provider.Proxies) > 0 {
			config.Proxies = append(config.Proxies, filterBuiltinPseudoProxies(item.Provider.Proxies)...)
			continue
		}

		// 机场订阅导入只展开远端 http provider，不实现本地 file、缓存或 health-check 等 mihomo 运行时语义。
		if !strings.EqualFold(strings.TrimSpace(item.Provider.Type), "http") {
			continue
		}

		providerURL := strings.TrimSpace(item.Provider.URL)
		if providerURL == "" {
			providerErrors = append(providerErrors, fmt.Sprintf("%s: 缺少 URL", item.Name))
			continue
		}

		providerAgeKeys := make([]string, 0, 1+len(extraAgeKeys))
		if strings.TrimSpace(item.Provider.AgeSecretKey) != "" {
			providerAgeKeys = append(providerAgeKeys, item.Provider.AgeSecretKey)
		}
		providerAgeKeys = append(providerAgeKeys, extraAgeKeys...)

		providerProxies, err := fetchClashProxyProviderWithOptions(ctx, client, item.Name, providerURL, rootHost, userAgent, requestHeaders, item.Provider.Header, providerAgeKeys...)
		config.Proxies = append(config.Proxies, providerProxies...)
		if err != nil {
			utils.Warn("proxy-provider【%s】获取或解析失败: %v", item.Name, err)
			providerErrors = append(providerErrors, fmt.Sprintf("%s: %v", item.Name, err))
		}
	}

	if len(providerErrors) > 0 {
		return fmt.Errorf("proxy-providers 解析失败: %s", strings.Join(providerErrors, "; "))
	}
	return nil
}

func selectClashProxyProviders(config *ClashConfig, rootSubscriptionURL ...string) []namedClashProxyProvider {
	if config == nil || len(config.ProxyProviders) == 0 {
		return nil
	}

	includeAllProviders := false
	referencedNames := make([]string, 0)
	for _, group := range config.ProxyGroups {
		if group.IncludeAll || group.IncludeAllProviders {
			includeAllProviders = true
		}
		for _, providerName := range group.Use {
			providerName = strings.TrimSpace(providerName)
			if providerName != "" {
				referencedNames = append(referencedNames, providerName)
			}
		}
	}

	if includeAllProviders || len(referencedNames) == 0 {
		referencedNames = orderedClashProviderNames(config)
	}

	providers := make([]namedClashProxyProvider, 0, len(referencedNames))
	seenNames := make(map[string]bool, len(referencedNames))
	seenURLs := make(map[string]bool, len(referencedNames)+1)
	if len(rootSubscriptionURL) > 0 {
		if rootCanonical := canonicalSubscriptionURL(rootSubscriptionURL[0]); rootCanonical != "" {
			seenURLs[rootCanonical] = true
		}
	}
	for _, providerName := range referencedNames {
		provider, ok := config.ProxyProviders[providerName]
		if !ok {
			continue
		}

		providerCanonicalURL := canonicalSubscriptionURL(provider.URL)
		// 同一 URL 的 provider（或自引用根订阅 URL）只拉取一次，保留首次声明，避免递归/重复外呼和重复节点。
		if seenNames[providerName] || (providerCanonicalURL != "" && seenURLs[providerCanonicalURL]) {
			continue
		}
		seenNames[providerName] = true
		if providerCanonicalURL != "" {
			seenURLs[providerCanonicalURL] = true
		}

		providers = append(providers, namedClashProxyProvider{Name: providerName, Provider: provider})
	}

	return providers
}

func orderedClashProviderNames(config *ClashConfig) []string {
	providerNames := make([]string, 0, len(config.ProxyProviders))
	seen := make(map[string]bool, len(config.ProxyProviders))
	for _, providerName := range config.ProxyProviderOrder {
		if _, ok := config.ProxyProviders[providerName]; ok && !seen[providerName] {
			providerNames = append(providerNames, providerName)
			seen[providerName] = true
		}
	}

	remainingNames := make([]string, 0)
	for providerName := range config.ProxyProviders {
		if !seen[providerName] {
			remainingNames = append(remainingNames, providerName)
		}
	}
	sort.Strings(remainingNames)
	providerNames = append(providerNames, remainingNames...)
	return providerNames
}

func fetchClashProxyProvider(ctx context.Context, client *http.Client, providerName string, providerURL string, rootSubscriptionHost string, userAgent string, requestHeaders models.AirportRequestHeaders, ageSecretKeys ...string) ([]protocol.Proxy, error) {
	return fetchClashProxyProviderWithOptions(ctx, client, providerName, providerURL, rootSubscriptionHost, userAgent, requestHeaders, nil, ageSecretKeys...)
}

func fetchClashProxyProviderWithOptions(ctx context.Context, client *http.Client, providerName string, providerURL string, rootSubscriptionHost string, userAgent string, requestHeaders models.AirportRequestHeaders, providerHeaders map[string][]string, ageSecretKeys ...string) ([]protocol.Proxy, error) {
	parsedProviderURL, err := validateClashProviderURL(providerURL)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, providerURL, nil)
	if err != nil {
		return nil, err
	}
	if rootSubscriptionHost != "" && strings.EqualFold(parsedProviderURL.Host, rootSubscriptionHost) {
		applyRequestHeaders(req, userAgent, requestHeaders)
	} else {
		applyRequestHeaders(req, userAgent, nil)
	}
	applyProviderYAMLHeaders(req, userAgent, providerHeaders)

	providerClient := newClashProviderHTTPClient(client, rootSubscriptionHost, userAgent, requestHeaders)
	resp, err := providerClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("HTTP 状态码 %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, providerResponseSizeLimit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > providerResponseSizeLimit {
		return nil, fmt.Errorf("provider 响应超过大小限制 %d bytes", providerResponseSizeLimit)
	}

	proxies, err := parseClashProviderPayload(data, ageSecretKeys...)
	if err != nil && len(proxies) == 0 {
		return nil, err
	}
	if len(proxies) == 0 {
		return nil, fmt.Errorf("未找到节点")
	}

	utils.Info("proxy-provider【%s】导入节点数量：%d", providerName, len(proxies))
	return proxies, err
}

func validateClashProviderURL(providerURL string) (*url.URL, error) {
	parsedProviderURL, err := url.Parse(providerURL)
	if err != nil {
		return nil, err
	}
	if parsedProviderURL.Host == "" {
		return nil, fmt.Errorf("provider URL 缺少 host")
	}
	if parsedProviderURL.Scheme != "http" && parsedProviderURL.Scheme != "https" {
		return nil, fmt.Errorf("provider URL scheme %q 不受支持", parsedProviderURL.Scheme)
	}
	return parsedProviderURL, nil
}

func normalizedURLHost(rawURL string) string {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsedURL.Host)
}

func newClashProviderHTTPClient(client *http.Client, rootSubscriptionHost string, userAgent string, requestHeaders models.AirportRequestHeaders) *http.Client {
	providerClient := *client
	providerClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("provider URL scheme %q 不受支持", req.URL.Scheme)
		}
		applyRequestHeaders(req, userAgent, nil)
		if rootSubscriptionHost == "" || !strings.EqualFold(req.URL.Host, rootSubscriptionHost) {
			removeCustomAirportHeaders(req, requestHeaders)
		}
		return nil
	}
	return &providerClient
}

func removeCustomAirportHeaders(req *http.Request, requestHeaders models.AirportRequestHeaders) {
	for _, header := range requestHeaders {
		if header.Key == "" || strings.EqualFold(header.Key, "User-Agent") {
			continue
		}
		req.Header.Del(header.Key)
	}
}

func parseClashProviderPayload(data []byte, ageSecretKeys ...string) ([]protocol.Proxy, error) {
	decrypted, ageErr := decryptAgePayloadIfNeeded(data, ageSecretKeys...)
	if ageErr != nil {
		return nil, ageErr
	}
	data = decrypted

	var config ClashConfig
	errYaml := yaml.Unmarshal(data, &config)
	if errYaml == nil && len(config.Proxies) > 0 {
		return config.Proxies, nil
	}

	proxies, incomplete := parseSubscriptionLinkProxies(data)
	if len(proxies) > 0 {
		if incomplete {
			return proxies, fmt.Errorf("部分节点链接无法解析")
		}
		return proxies, nil
	}

	if errYaml != nil {
		return nil, fmt.Errorf("YAML 解析失败且链接 fallback 未找到节点: %w", errYaml)
	}
	return nil, fmt.Errorf("未找到节点")
}

func parseSubscriptionLinkProxies(data []byte) ([]protocol.Proxy, bool) {
	decodedBytes, errB64 := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if errB64 != nil {
		decodedBytes, errB64 = base64.RawStdEncoding.DecodeString(strings.TrimSpace(string(data)))
	}
	if errB64 == nil {
		if proxies, incomplete := parsePlainSubscriptionLinkProxies(decodedBytes); len(proxies) > 0 {
			return proxies, incomplete
		}
	}
	return parsePlainSubscriptionLinkProxies(data)
}

func parsePlainSubscriptionLinkProxies(data []byte) ([]protocol.Proxy, bool) {
	proxies := make([]protocol.Proxy, 0)
	incomplete := false
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		proxy, errP := protocol.LinkToProxy(protocol.Urls{Url: line}, protocol.OutputConfig{})
		if errP == nil {
			proxies = append(proxies, proxy)
		} else {
			incomplete = true
		}
	}
	return proxies, incomplete
}

func parseClashConfigData(ctx context.Context, client *http.Client, rootSubscriptionURL string, data []byte, userAgent string, requestHeaders models.AirportRequestHeaders) (ClashConfig, error, error) {
	extraAgeKeys := collectLocalAgeSecretKeys(rootSubscriptionURL, requestHeaders)
	decrypted, ageErr := decryptAgePayloadIfNeeded(data, extraAgeKeys...)
	if ageErr != nil {
		return ClashConfig{}, ageErr, ageErr
	}
	data = decrypted

	var config ClashConfig
	// 尝试解析 YAML
	errYaml := yaml.Unmarshal(data, &config)
	var providerErr error
	if errYaml == nil && len(config.ProxyProviders) > 0 {
		providerErr = expandClashProxyProviders(ctx, client, rootSubscriptionURL, &config, userAgent, requestHeaders)
	}

	// 如果 YAML 解析失败，或 YAML 中未解析出任何代理节点且未发生明确的 provider 错误，尝试 Base64/明文链接解析，兼容 V2Ray 订阅。
	if errYaml != nil || (len(config.Proxies) == 0 && providerErr == nil) {
		proxies, incomplete := parseSubscriptionLinkProxies(data)
		config.Proxies = append(config.Proxies, proxies...)
		config.incompleteLinks = incomplete
	}

	return config, errYaml, providerErr
}

// ProxyEgressTestResult 描述订阅拉取代理通道的实时出口 IP 核验结果。
type ProxyEgressTestResult struct {
	IP         string `json:"ip"`
	Country    string `json:"country"`
	Location   string `json:"location"`
	ISP        string `json:"isp"`
	IsDomestic bool   `json:"isDomestic"`
	LatencyMs  int64  `json:"latencyMs"`
	ProxyLabel string `json:"proxyLabel"`
	ProbeUsed  string `json:"probeUsed"`
}

// BuildSubscriptionHTTPClient 构建订阅拉取与用量刷新专用的 HTTP 客户端。
// 当 downloadWithProxy=true 时严格 Fail-Closed：若未找到优选节点或代理初始化失败，直接返回错误，绝不静默回退本机直连导致宿主机 IP 暴露给严苛上游机场。
func BuildSubscriptionHTTPClient(downloadWithProxy bool, proxyLink string, timeout time.Duration, skipTLSVerify bool) (*http.Client, string, func(), error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	tlsCfg := &tls.Config{InsecureSkipVerify: skipTLSVerify} // #nosec G402 -- 机场订阅按需兼容自签证书
	if !downloadWithProxy {
		client := utils.NewHTTPClientWithAdapter(nil, timeout, tlsCfg)
		return client, "direct", func() { utils.CloseHTTPClient(client) }, nil
	}

	resolvedLink := strings.TrimSpace(proxyLink)
	proxyLabel := resolvedLink
	if resolvedLink == "" {
		bestNode, err := models.GetBestProxyNode()
		if err != nil || bestNode == nil || strings.TrimSpace(bestNode.Link) == "" {
			return nil, "", func() {}, fmt.Errorf("已开启代理下载但当前没有可用的测速通过节点（已阻止本机直连以防泄露服务器 IP）")
		}
		utils.Info("自动选择最佳代理节点: %s 节点延迟：%dms 节点速度：%.2fMB/s", bestNode.Name, bestNode.DelayTime, bestNode.Speed)
		resolvedLink = strings.TrimSpace(bestNode.Link)
		proxyLabel = bestNode.Name
	} else {
		utils.Info("使用指定代理通道下载订阅")
	}

	proxyAdapter, err := mihomo.GetMihomoAdapter(resolvedLink)
	if err != nil {
		return nil, "", func() {}, fmt.Errorf("创建下载代理适配器失败（已阻止本机直连以防泄露服务器 IP）: %w", err)
	}
	client := utils.NewHTTPClientWithAdapter(proxyAdapter, timeout, tlsCfg)
	cleanup := func() {
		utils.CloseHTTPClient(client)
		_ = proxyAdapter.Close()
	}
	return client, proxyLabel, cleanup, nil
}

// TestSubscriptionProxyEgress 实测指定代理链接（或留空自动优选节点）的真实出口 IP、国家地区与往返耗时。
// 仅访问固定受信任的公网 IP 回显端点，杜绝任意 URL SSRF。
func TestSubscriptionProxyEgress(ctx context.Context, proxyLink string) (*ProxyEgressTestResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	client, proxyLabel, cleanup, err := BuildSubscriptionHTTPClient(true, proxyLink, 8*time.Second, false)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	// 1. 首选国内/海外双通极速端点 myip.ipip.net（中国大陆电信/联通/移动直连毫秒级返回 IP + 省市运营商）
	if res, ok := probeEgressViaIPIP(ctx, client, proxyLabel); ok {
		return res, nil
	}
	// 2. 次选 Cloudflare speed meta（返回 JSON clientIp / country / region / city / asOrganization）
	if res, ok := probeEgressViaCloudflareMeta(ctx, client, proxyLabel); ok {
		return res, nil
	}
	// 3. 兜底 Cloudflare 1.1.1.1 cdn-cgi/trace
	if res, ok := probeEgressViaCFTrace(ctx, client, proxyLabel); ok {
		return res, nil
	}
	return nil, fmt.Errorf("无法经所选代理连通出口检测服务，请检查代理节点或国内网关隧道是否在线")
}

func probeEgressViaIPIP(ctx context.Context, client *http.Client, proxyLabel string) (*ProxyEgressTestResult, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://myip.ipip.net", nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("User-Agent", "curl/8.5.0")
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if err != nil {
		return nil, false
	}
	// 示例格式: "当前 IP：58.48.204.240  来自于：中国 湖北 武汉  电信\n"
	text := strings.TrimSpace(string(body))
	var foundIP string
	for _, token := range strings.FieldsFunc(text, func(r rune) bool {
		return r == '：' || r == ':' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if parsed := net.ParseIP(strings.TrimSpace(token)); parsed != nil {
			foundIP = parsed.String()
			break
		}
	}
	if foundIP == "" {
		return nil, false
	}
	loc := ""
	isp := ""
	if idx := strings.Index(text, "来自于："); idx >= 0 {
		tail := strings.TrimSpace(text[idx+len("来自于："):])
		parts := strings.Split(tail, "  ")
		loc = strings.TrimSpace(parts[0])
		if len(parts) > 1 {
			isp = strings.TrimSpace(parts[len(parts)-1])
		}
	}
	isCN := strings.HasPrefix(loc, "中国") &&
		!strings.Contains(loc, "香港") &&
		!strings.Contains(loc, "台湾") &&
		!strings.Contains(loc, "澳门")
	cc := ""
	if isCN {
		cc = "CN"
	} else if strings.Contains(loc, "香港") {
		cc = "HK"
	} else if strings.Contains(loc, "台湾") {
		cc = "TW"
	} else if strings.Contains(loc, "澳门") {
		cc = "MO"
	}
	return &ProxyEgressTestResult{
		IP:         foundIP,
		Country:    cc,
		Location:   loc,
		ISP:        isp,
		IsDomestic: isCN,
		LatencyMs:  time.Since(start).Milliseconds(),
		ProxyLabel: proxyLabel,
		ProbeUsed:  "ipip.net",
	}, true
}

func probeEgressViaCloudflareMeta(ctx context.Context, client *http.Client, proxyLabel string) (*ProxyEgressTestResult, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://speed.cloudflare.com/meta", nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Accept", "application/json")
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if err != nil {
		return nil, false
	}
	var meta struct {
		ClientIP       string `json:"clientIp"`
		Country        string `json:"country"`
		Region         string `json:"region"`
		City           string `json:"city"`
		ASOrganization string `json:"asOrganization"`
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return nil, false
	}
	parsed := net.ParseIP(strings.TrimSpace(meta.ClientIP))
	if parsed == nil {
		return nil, false
	}
	cc := strings.ToUpper(strings.TrimSpace(meta.Country))
	locParts := make([]string, 0, 3)
	if cc != "" {
		locParts = append(locParts, cc)
	}
	if strings.TrimSpace(meta.Region) != "" {
		locParts = append(locParts, strings.TrimSpace(meta.Region))
	}
	if strings.TrimSpace(meta.City) != "" && !strings.EqualFold(strings.TrimSpace(meta.City), strings.TrimSpace(meta.Region)) {
		locParts = append(locParts, strings.TrimSpace(meta.City))
	}
	return &ProxyEgressTestResult{
		IP:         parsed.String(),
		Country:    cc,
		Location:   strings.Join(locParts, " · "),
		ISP:        strings.TrimSpace(meta.ASOrganization),
		IsDomestic: cc == "CN",
		LatencyMs:  time.Since(start).Milliseconds(),
		ProxyLabel: proxyLabel,
		ProbeUsed:  "cloudflare-meta",
	}, true
}

func probeEgressViaCFTrace(ctx context.Context, client *http.Client, proxyLabel string) (*ProxyEgressTestResult, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://1.1.1.1/cdn-cgi/trace", nil)
	if err != nil {
		return nil, false
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return nil, false
	}
	var ipStr, cc string
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ip=") {
			ipStr = strings.TrimSpace(strings.TrimPrefix(line, "ip="))
		} else if strings.HasPrefix(line, "loc=") {
			cc = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "loc=")))
		}
	}
	if net.ParseIP(ipStr) == nil {
		return nil, false
	}
	return &ProxyEgressTestResult{
		IP:         ipStr,
		Country:    cc,
		Location:   cc,
		IsDomestic: cc == "CN",
		LatencyMs:  time.Since(start).Milliseconds(),
		ProxyLabel: proxyLabel,
		ProbeUsed:  "cloudflare-trace",
	}, true
}

// LoadClashConfigFromURLWithReporter 从指定 URL 加载 Clash 配置（带任务报告器）
// reporter: 任务进度报告器，用于TaskManager集成
// fetchUsageInfo: 是否获取用量信息
// skipTLSVerify: 是否跳过TLS证书验证
func LoadClashConfigFromURLWithReporter(ctx context.Context, id int, urlStr string, subName string, downloadWithProxy bool, proxyLink string, userAgent string, requestHeaders models.AirportRequestHeaders, reporter TaskReporter, fetchUsageInfo bool, skipTLSVerify bool) ([]int, *UsageInfo, error) {
	// 检查任务是否已被取消
	select {
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("任务已取消")
	default:
	}

	client, _, cleanupClient, proxyErr := BuildSubscriptionHTTPClient(downloadWithProxy, proxyLink, 30*time.Second, skipTLSVerify)
	if proxyErr != nil {
		utils.Error("订阅【%s】下载代理不可用: %v", subName, proxyErr)
		notifications.Publish("subscription.sync_failed", notifications.Payload{
			Title:   "订阅更新失败 - 下载代理不可用",
			Message: fmt.Sprintf("❌订阅【%s】%v", subName, proxyErr),
			Data: map[string]any{
				"id":     id,
				"name":   subName,
				"status": "error",
				"error":  proxyErr.Error(),
			},
		})
		return nil, nil, proxyErr
	}
	defer cleanupClient()

	// 创建请求并设置 User-Agent（使用传入的 context）
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		utils.Error("URL %s，创建请求失败:  %v", urlStr, err)
		return nil, nil, err
	}

	applyRequestHeaders(req, userAgent, requestHeaders)

	resp, err := client.Do(req)
	if err != nil {
		utils.Error("URL %s，获取Clash配置失败:  %v", urlStr, err)
		// 检测是否为 TLS 证书相关错误，给出更明确的提示
		var title, message string
		if isTLSError(err) {
			title = "订阅更新失败 - TLS证书验证错误"
			if skipTLSVerify {
				message = fmt.Sprintf("❌订阅【%s】TLS错误: %v", subName, err)
			} else {
				message = fmt.Sprintf("❌订阅【%s】证书验证失败: %v\n\n💡 提示：请在机场设置中开启\"忽略证书验证\"选项后重试", subName, err)
			}
		} else {
			title = "订阅更新失败"
			message = fmt.Sprintf("❌订阅【%s】请求失败: %v", subName, err)
		}
		// 发送请求失败通知
		notifications.Publish("subscription.sync_failed", notifications.Payload{
			Title:   title,
			Message: message,
			Data: map[string]any{
				"id":       id,
				"name":     subName,
				"status":   "error",
				"error":    err.Error(),
				"tlsError": isTLSError(err),
			},
		})
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, nil, fmt.Errorf("订阅请求返回 HTTP %d", resp.StatusCode)
	}

	// 解析用量信息（仅当开启获取用量信息时）
	var usageInfo *UsageInfo
	if fetchUsageInfo {
		subUserInfo := resp.Header.Get("subscription-userinfo")
		if subUserInfo != "" {
			usageInfo = ParseSubscriptionUserInfo(subUserInfo)
			if usageInfo != nil {
				utils.Info("订阅【%s】获取用量信息成功: 上传=%d, 下载=%d, 总量=%d, 过期=%d",
					subName, usageInfo.Upload, usageInfo.Download, usageInfo.Total, usageInfo.Expire)
			} else {
				// header 存在但解析失败
				utils.Warn("订阅【%s】用量信息 header 解析失败", subName)
				usageInfo = FailedUsageInfo()
			}
		} else {
			// 开启了获取但机场未返回 header
			utils.Warn("订阅【%s】未返回用量信息 header，机场可能不支持", subName)
			usageInfo = FailedUsageInfo()
		}
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		utils.Error("URL %s，读取Clash配置失败:  %v", urlStr, err)
		// 发送读取失败通知
		notifications.Publish("subscription.sync_failed", notifications.Payload{
			Title:   "订阅更新失败",
			Message: fmt.Sprintf("❌订阅【%s】读取响应失败: %v", subName, err),
			Data: map[string]any{
				"id":     id,
				"name":   subName,
				"status": "error",
				"error":  err.Error(),
			},
		})
		return nil, nil, err
	}

	// 检查任务是否在解析前被取消
	select {
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("任务已取消")
	default:
	}

	config, errYaml, providerErr := parseClashConfigData(ctx, client, urlStr, data, userAgent, requestHeaders)

	if len(config.Proxies) == 0 {
		parseErr := fmt.Errorf("解析失败 or 未找到节点")
		errorMessage := "解析失败或未找到节点"
		if providerErr != nil {
			parseErr = providerErr
			errorMessage = providerErr.Error()
		}

		utils.Error("URL %s，解析失败或未找到节点 (YAML error: %v, provider error: %v)", urlStr, errYaml, providerErr)
		// 发送解析失败通知
		notifications.Publish("subscription.sync_failed", notifications.Payload{
			Title:   "订阅更新失败",
			Message: fmt.Sprintf("❌订阅【%s】%s", subName, errorMessage),
			Data: map[string]any{
				"id":     id,
				"name":   subName,
				"status": "error",
				"error":  errorMessage,
			},
		})
		return nil, nil, parseErr
	}

	changedNodeIDs, err := scheduleClashToNodeLinks(ctx, id, config.Proxies, subName, reporter, usageInfo, providerErr != nil || config.incompleteLinks)
	return changedNodeIDs, usageInfo, err
}

// scheduleClashToNodeLinks 将 Clash 代理配置转换为节点链接并保存到数据库
// ctx: context 用于任务取消和超时控制
// id: 订阅ID
// proxys: 代理节点列表
// subName: 订阅名称
// usageInfo: 订阅用量信息 (可选)
func scheduleClashToNodeLinks(ctx context.Context, id int, proxys []protocol.Proxy, subName string, reporter TaskReporter, usageInfo *UsageInfo, incomplete bool) (_ []int, runErr error) {
	if reporter == nil {
		reporter = &NoOpTaskReporter{}
	}

	filterSummary := NodeFilterSummary{
		Total: len(proxys),
		Nodes: make([]NodeFilterReportItem, 0),
	}

	startTime := time.Now() // 记录开始时间用于计算耗时

	// 确保任务结束时处理异常
	defer func() {
		if r := recover(); r != nil {
			runErr = fmt.Errorf("订阅更新任务异常: %v", r)
		}
	}()

	// 获取机场的Group信息
	airport, err := models.GetAirportByID(id)
	if err != nil {
		return nil, err
	}

	// 1. 读取全局节点处理配置
	globalWhitelist, _ := models.GetSetting("global_node_name_whitelist")
	globalBlacklist, _ := models.GetSetting("global_node_name_blacklist")
	globalProtocolWhitelist, _ := models.GetSetting("global_protocol_whitelist")
	globalProtocolBlacklist, _ := models.GetSetting("global_protocol_blacklist")
	globalPreprocess, _ := models.GetSetting("global_node_name_preprocess")

	// 2. 构造全局配置的虚拟 Airport 对象
	globalAirport := &models.Airport{
		NodeNameWhitelist:  globalWhitelist,
		NodeNameBlacklist:  globalBlacklist,
		ProtocolWhitelist:  globalProtocolWhitelist,
		ProtocolBlacklist:  globalProtocolBlacklist,
		NodeNamePreprocess: globalPreprocess,
	}

	// 3. 先应用全局过滤规则
	if globalWhitelist != "" || globalBlacklist != "" ||
		globalProtocolWhitelist != "" || globalProtocolBlacklist != "" {
		originalCount := len(proxys)
		var filteredNodes []NodeFilterReportItem
		proxys, filteredNodes = applyAirportNodeFilterWithReport(globalAirport, proxys, "global")
		filterSummary.GlobalFiltered += len(filteredNodes)
		filterSummary.Nodes = append(filterSummary.Nodes, filteredNodes...)
		if len(proxys) < originalCount {
			utils.Info("🌐全局过滤后节点数量：%d（原始：%d，过滤掉：%d）",
				len(proxys), originalCount, originalCount-len(proxys))
		}
	}

	// 4. 再应用机场特定过滤规则
	if airport != nil {
		originalCount := len(proxys)
		var filteredNodes []NodeFilterReportItem
		proxys, filteredNodes = applyAirportNodeFilterWithReport(airport, proxys, "airport")
		filterSummary.AirportFiltered += len(filteredNodes)
		filterSummary.Nodes = append(filterSummary.Nodes, filteredNodes...)
		if len(proxys) < originalCount {
			utils.Info("📦机场【%s】过滤后节点数量：%d（原始：%d，过滤掉：%d）", subName, len(proxys), originalCount, originalCount-len(proxys))
		}
	}

	// 过滤摘要只统计全局/机场过滤规则，不将后续去重算作“被过滤”。
	filterSummary.Filtered = len(filterSummary.Nodes)
	filterSummary.Retained = filterSummary.Total - filterSummary.Filtered

	if airport != nil {
		// 应用高级去重规则
		beforeDedup := len(proxys)
		proxys = applyAirportDeduplication(airport, proxys)
		if len(proxys) < beforeDedup {
			utils.Info("🔄机场【%s】去重后节点数量：%d（去重前：%d，去重掉：%d）", subName, len(proxys), beforeDedup, beforeDedup-len(proxys))
		}
	}

	// 5. 先应用全局重命名规则
	if globalPreprocess != "" {
		proxys = applyAirportNodeRename(globalAirport, proxys)
		utils.Info("🌐应用全局节点名称预处理规则")
	}

	// 6. 再应用机场特定重命名规则
	if airport != nil {
		proxys = applyAirportNodeRename(airport, proxys)
		// 节点名称唯一化（先添加机场标识前缀，机场内编号在后续去重判断完成后再应用）
		proxys = applyAirportNodeNamePrefix(airport, proxys)
	}

	filterSummary.GeneratedAt = time.Now()
	// 仅在订阅成功后保存最近一次过滤报告；拉取失败时保留上一次成功结果。
	filterSummaryJSON, err := json.Marshal(filterSummary)
	if err != nil {
		return nil, fmt.Errorf("序列化节点过滤报告失败: %w", err)
	}

	result, err := syncAirportNodes(ctx, airport, subName, proxys, reporter, incomplete, string(filterSummaryJSON))
	if err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("原始: %d, 过滤: %d, 保留: %d, 新增: %d, 更新: %d, 已存在或跳过: %d, 删除: %d",
		filterSummary.Total, filterSummary.Filtered, filterSummary.Retained,
		result.added, result.updated, result.skipped, result.deleted)
	if result.incomplete {
		summary += "。本次获取或转换不完整，已保留未匹配的旧节点"
	}
	utils.Info("✅订阅【%s】节点同步完成，成功处理 %d 个节点，%s", subName, result.successCount, summary)
	reporter.ReportComplete("订阅更新完成 ("+summary+")", map[string]any{
		"added":         result.added,
		"updated":       result.updated,
		"skipped":       result.skipped,
		"deleted":       result.deleted,
		"filterSummary": filterSummary,
	})

	// 触发webhook的完成事件
	duration := time.Since(startTime)
	durationStr := formatDurationSub(duration)

	// 构建用量信息文本
	var usageText string
	usageData := make(map[string]any)
	if usageInfo != nil {
		if usageInfo.Total != -1 {
			usageText = fmt.Sprintf("\n📊 用量信息\n⬆️ 上传: %s\n⬇️ 下载: %s\n📦 总量: %s\n⏳ 过期: %s",
				utils.FormatBytes(usageInfo.Upload),
				utils.FormatBytes(usageInfo.Download),
				utils.FormatBytes(usageInfo.Total),
				time.Unix(usageInfo.Expire, 0).Format("2006-01-02 15:04:05"))
			usageData["upload"] = usageInfo.Upload
			usageData["download"] = usageInfo.Download
			usageData["total"] = usageInfo.Total
			usageData["expire"] = usageInfo.Expire
		}
	}

	nData := map[string]any{
		"id":       id,
		"name":     subName,
		"status":   "success",
		"success":  result.successCount,
		"duration": duration.Milliseconds(),
	}
	if len(usageData) > 0 {
		nData["usage"] = usageData
	}
	nData["filterSummary"] = filterSummary

	notifications.Publish("subscription.sync_succeeded", notifications.Payload{
		Title:   "订阅更新完成",
		Message: fmt.Sprintf("✅订阅【%s】节点同步完成，耗时 %s，总节点【%d】个，成功处理【%d】个，%s%s", subName, durationStr, len(proxys), result.successCount, summary, usageText),
		Data:    nData,
	})
	return result.changedIDs, nil

}

// formatDurationSub 格式化时长为人类可读字符串
func formatDurationSub(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.0f秒", d.Seconds())
	}
	if d < time.Hour {
		return fmt.Sprintf("%.0f分%.0f秒", d.Minutes(), math.Mod(d.Seconds(), 60))
	}
	return fmt.Sprintf("%.0f时%.0f分", d.Hours(), math.Mod(d.Minutes(), 60))
}

// applyAirportNodeFilter 应用机场节点过滤规则
// 根据机场配置的白名单/黑名单规则过滤代理节点
func applyAirportNodeFilter(airport *models.Airport, proxys []protocol.Proxy) []protocol.Proxy {
	filtered, _ := applyAirportNodeFilterWithReport(airport, proxys, "")
	return filtered
}

// applyAirportNodeFilterWithReport applies the same filtering semantics as
// applyAirportNodeFilter while returning details for every removed node.
// stage is either "global" or "airport" when the caller wants to expose the
// source of the filtering decision in the subscription task result.
func applyAirportNodeFilterWithReport(airport *models.Airport, proxys []protocol.Proxy, stage string) ([]protocol.Proxy, []NodeFilterReportItem) {
	if airport == nil {
		return proxys, nil
	}

	hasNameWhitelist := utils.HasActiveNodeNameFilter(airport.NodeNameWhitelist)
	hasNameBlacklist := utils.HasActiveNodeNameFilter(airport.NodeNameBlacklist)
	hasProtocolWhitelist := airport.ProtocolWhitelist != ""
	hasProtocolBlacklist := airport.ProtocolBlacklist != ""

	// 如果没有任何过滤规则，直接返回
	if !hasNameWhitelist && !hasNameBlacklist && !hasProtocolWhitelist && !hasProtocolBlacklist {
		return proxys, nil
	}

	// 解析协议白名单和黑名单
	protocolWhitelistMap := make(map[string]bool)
	protocolBlacklistMap := make(map[string]bool)

	if hasProtocolWhitelist {
		for _, p := range strings.Split(airport.ProtocolWhitelist, ",") {
			p = strings.TrimSpace(strings.ToLower(p))
			if p != "" {
				protocolWhitelistMap[p] = true
			}
		}
	}

	if hasProtocolBlacklist {
		for _, p := range strings.Split(airport.ProtocolBlacklist, ",") {
			p = strings.TrimSpace(strings.ToLower(p))
			if p != "" {
				protocolBlacklistMap[p] = true
			}
		}
	}

	// 过滤节点
	result := make([]protocol.Proxy, 0, len(proxys))
	filteredNodes := make([]NodeFilterReportItem, 0)
	for _, proxy := range proxys {
		nodeName := strings.TrimSpace(proxy.Name)
		nodeProto := proxyProtocolName(proxy)
		reason := ""

		// 1. 名称黑名单检查（优先级最高）
		if hasNameBlacklist && utils.MatchesNodeNameFilter(airport.NodeNameBlacklist, nodeName) {
			reason = "name_blacklist"
		}

		// 2. 名称白名单检查
		if reason == "" && hasNameWhitelist && !utils.MatchesNodeNameFilter(airport.NodeNameWhitelist, nodeName) {
			reason = "name_whitelist"
		}

		// 3. 协议黑名单检查
		if reason == "" && len(protocolBlacklistMap) > 0 && protocolBlacklistMap[nodeProto] {
			reason = "protocol_blacklist"
		}

		// 4. 协议白名单检查
		if reason == "" && len(protocolWhitelistMap) > 0 && !protocolWhitelistMap[nodeProto] {
			reason = "protocol_whitelist"
		}

		if reason != "" {
			filteredNodes = append(filteredNodes, NodeFilterReportItem{
				Name:     nodeName,
				Protocol: nodeProto,
				Stage:    stage,
				Reason:   reason,
			})
			continue
		}

		result = append(result, proxy)
	}

	return result, filteredNodes
}

func proxyProtocolName(proxy protocol.Proxy) string {
	proxyType := strings.ToLower(strings.TrimSpace(proxy.Type))
	if proxyType == "http" && proxy.Tls {
		return "https"
	}
	return proxyType
}

// applyAirportNodeRename 应用机场节点重命名规则
// 根据机场配置的预处理规则对节点名称进行替换
func applyAirportNodeRename(airport *models.Airport, proxys []protocol.Proxy) []protocol.Proxy {
	if airport == nil || airport.NodeNamePreprocess == "" {
		return proxys
	}

	// 应用预处理规则到每个节点
	for i := range proxys {
		originalName := proxys[i].Name
		processedName := utils.PreprocessNodeName(airport.NodeNamePreprocess, originalName)
		if processedName != originalName {
			proxys[i].Name = processedName
		}
	}

	return proxys
}

// applyAirportDeduplication 应用机场高级去重规则
// 根据机场配置的去重规则对代理节点进行去重
func applyAirportDeduplication(airport *models.Airport, proxys []protocol.Proxy) []protocol.Proxy {
	if airport == nil || airport.DeduplicationRule == "" {
		return proxys
	}

	// 解析去重配置
	var config models.DeduplicationConfig
	if err := json.Unmarshal([]byte(airport.DeduplicationRule), &config); err != nil {
		utils.Warn("解析机场去重规则失败: %v", err)
		return proxys
	}

	// 只有 protocol 模式才进行高级去重
	if config.Mode != "protocol" || len(config.ProtocolRules) == 0 {
		return proxys
	}

	// 按协议字段去重
	seen := make(map[string]bool)
	var result []protocol.Proxy

	for _, proxy := range proxys {
		protoType := proxyProtocolName(proxy)
		fields, exists := config.ProtocolRules[protoType]
		if !exists || len(fields) == 0 {
			// 该协议未配置去重规则，保留节点
			result = append(result, proxy)
			continue
		}

		// 生成去重Key（需传入协议类型用于解析）
		key := generateProxyDeduplicationKey(proxy, protoType, fields)
		if key == "" {
			result = append(result, proxy)
			continue
		}

		// 加上协议类型前缀，避免不同协议间Key冲突
		fullKey := protoType + ":" + key
		if !seen[fullKey] {
			seen[fullKey] = true
			result = append(result, proxy)
		}
	}

	return result
}

// generateProxyDeduplicationKey 根据指定字段生成代理的去重Key
// 需要先生成节点链接，再解析获取完整协议结构体，才能正确提取嵌套字段
func generateProxyDeduplicationKey(proxy protocol.Proxy, protoType string, fields []string) string {
	// 生成节点链接
	link := GenerateProxyLink(proxy)
	if link == "" {
		return ""
	}

	// 解析链接获取完整协议结构体
	protoObj, err := parseProtoFromLink(link, protoType)
	if err != nil || protoObj == nil {
		return ""
	}

	// 使用反射获取嵌套字段值
	var parts []string
	for _, field := range fields {
		value := protocol.GetProtocolFieldValue(protoObj, field)
		parts = append(parts, field+":"+value)
	}
	return strings.Join(parts, "|")
}

const defaultImportedECHResolver = "https://dns.alidns.com/dns-query"

// GenerateProxyLink 从 Proxy 结构体生成节点链接
func GenerateProxyLink(proxy protocol.Proxy) string {
	if strings.EqualFold(proxy.Type, "vless") {
		vless := protocol.ConvertProxyToVless(proxy)
		if strings.TrimSpace(vless.Query.Ech) == "" {
			enabled := true
			if rawEnabled, ok := proxy.ECH_opts["enable"].(bool); ok {
				enabled = rawEnabled
			}
			if enabled {
				if queryServerName, ok := proxy.ECH_opts["query-server-name"].(string); ok {
					queryServerName = strings.TrimSpace(queryServerName)
					if queryServerName != "" {
						vless.Query.Ech = queryServerName + "+" + defaultImportedECHResolver
					}
				}
			}
		}

		if strings.TrimSpace(vless.Query.Ech) != "" {
			vless.Name = strings.TrimSpace(vless.Name)
			vless.Server = utils.WrapIPv6Host(vless.Server)
			return protocol.EncodeVLESSURL(vless)
		}
	}

	proxy.Name = strings.TrimSpace(proxy.Name)
	proxy.Server = utils.WrapIPv6Host(proxy.Server)
	link, err := protocol.EncodeProxyLink(proxy)
	if err != nil {
		return ""
	}
	return link
}

// applyAirportNodeNamePrefix 应用机场节点名称前缀唯一化
// 在节点名称前添加机场标识前缀，防止多机场间节点名称重复
// 同一机场同一节点每次生成的名字保持一致（使用机场ID生成稳定前缀）
func applyAirportNodeNamePrefix(airport *models.Airport, proxys []protocol.Proxy) []protocol.Proxy {
	if airport == nil || !airport.NodeNameUniquify {
		return proxys
	}

	// 生成前缀: 使用用户自定义前缀 或 默认的 [A{id}] 格式
	prefix := strings.TrimSpace(airport.NodeNamePrefix)
	if prefix == "" {
		prefix = fmt.Sprintf("[A%d]", airport.ID)
	}

	// 为每个节点名称添加前缀
	for i := range proxys {
		proxys[i].Name = prefix + proxys[i].Name
	}

	return proxys
}

// applyAirportIntraNodeUniquify 应用机场内节点名称唯一化
// 对同一机场拉取结果中重复的节点名称追加顺序编号，避免同机场内出现重名节点
func applyAirportIntraNodeUniquify(airport *models.Airport, proxys []protocol.Proxy) []protocol.Proxy {
	if airport == nil || !airport.NodeNameIntraUniquify {
		return proxys
	}

	nameTotals := make(map[string]int, len(proxys))
	for _, proxy := range proxys {
		nameTotals[proxy.Name]++
	}

	nameIndexes := make(map[string]int, len(nameTotals))
	for i := range proxys {
		name := proxys[i].Name
		if nameTotals[name] <= 1 {
			continue
		}

		nameIndexes[name]++
		proxys[i].Name = fmt.Sprintf("%s-%d", name, nameIndexes[name])
	}

	return proxys
}

// parseProtoFromLink 根据协议类型解析链接获取结构体
func parseProtoFromLink(link string, protoType string) (any, error) {
	protoObj, detectedProto, err := protocol.DecodeProtocolObject(link)
	if err != nil {
		return nil, err
	}
	if detectedProto != protoType {
		return nil, fmt.Errorf("unsupported protocol: %s", protoType)
	}
	return protoObj, nil
}
