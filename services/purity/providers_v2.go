package purity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sublink/database"
	"sublink/models"
	"sublink/utils"
	"sync"
	"syscall"
	"time"

	"github.com/metacubex/mihomo/constant"
)

const (
	v2PerSourceTimeout = 3500 * time.Millisecond
	v2SourceCacheTTL   = 6 * time.Hour
	v2SourceCacheLimit = 4096

	// PuritySettingsKeepSentinel 前端未修改密码框时回传此哨兵，表示保留已有密钥不覆盖。
	PuritySettingsKeepSentinel = "__KEEP__"

	// 默认开箱即用免费数据源数（免 Key 情报/定位/注册/威胁源 + 17 份 CIDR 雷达 + 15 路 DoH DNSBL + ASN 画像）。
	defaultFreeSourceCount = 26
)

// OptionalProviderDef 描述一个即插即用的可选 API Key 情报源配置元数据。
type OptionalProviderDef struct {
	ID         string
	Name       string
	SettingKey string
	LegacyKey  string
	QuotaHint  string
	ApplyURL   string
}

var optionalProviderDefs = []OptionalProviderDef{
	{
		ID:         "abuseipdb",
		Name:       "AbuseIPDB",
		SettingKey: "purity_key_abuseipdb",
		QuotaHint:  "免费 1,000 次/天（权威滥用举报分 + IPinfo 使用类型）",
		ApplyURL:   "https://www.abuseipdb.com/account/api",
	},
	{
		ID:         "ipinfo",
		Name:       "IPinfo",
		SettingKey: "purity_key_ipinfo",
		QuotaHint:  "免费 50,000 次/月（最高权重定位 + 公司/ASN 类型）",
		ApplyURL:   "https://ipinfo.io/signup",
	},
	{
		ID:         "ipqs",
		Name:       "IPQualityScore",
		SettingKey: "purity_key_ipqs",
		QuotaHint:  "免费 5,000 次/月（欺诈分 + 活跃 VPN/代理/爬虫检测）",
		ApplyURL:   "https://www.ipqualityscore.com/create-account",
	},
	{
		ID:         "vpnapi",
		Name:       "vpnapi.io",
		SettingKey: "purity_key_vpnapi",
		QuotaHint:  "免费 1,000 次/天（VPN / Proxy / Tor / Relay 精准标记）",
		ApplyURL:   "https://vpnapi.io/signup",
	},
	{
		ID:         "ipregistry",
		Name:       "IPRegistry",
		SettingKey: "purity_key_ipregistry",
		QuotaHint:  "注册赠 100,000 次（云机房 / 代理 / 威胁与连接类型）",
		ApplyURL:   "https://ipregistry.co/",
	},
	{
		ID:         "proxycheck",
		Name:       "ProxyCheck.io",
		SettingKey: "purity_key_proxycheck",
		LegacyKey:  "proxycheck_api_key",
		QuotaHint:  "免费 1,000 次/天（免 Key 100 次/天；解锁共享设备数估算）",
		ApplyURL:   "https://proxycheck.io/dashboard/",
	},
}

// PurityProviderKeyStatus 表示单个可选 API Key 插槽对前端暴露的脱敏状态。
type PurityProviderKeyStatus struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Configured bool   `json:"configured"`
	MaskedKey  string `json:"maskedKey"`
	QuotaHint  string `json:"quotaHint"`
	ApplyURL   string `json:"applyUrl"`
}

// PuritySettingsStatus 表示 GET/POST /api/v1/nodes/purity-settings 的锁定返回结构。
type PuritySettingsStatus struct {
	EngineVersion   int                       `json:"engineVersion"`
	CIDRRadar       CIDRRadarStatus           `json:"cidrRadar"`
	FreeSourceCount int                       `json:"freeSourceCount"`
	ActiveKeyCount  int                       `json:"activeKeyCount"`
	Providers       []PurityProviderKeyStatus `json:"providers"`
}

// PurityKeyTestResult 表示 POST /api/v1/nodes/purity-settings/test-key 的返回结构。
type PurityKeyTestResult struct {
	Provider  string `json:"provider"`
	Valid     bool   `json:"valid"`
	LatencyMs int64  `json:"latencyMs"`
	Summary   string `json:"summary"`
}

func maskAPIKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return strings.Repeat("*", len(s))
	}
	return s[:4] + "****" + s[len(s)-4:]
}

func findOptionalProviderDef(id string) (OptionalProviderDef, bool) {
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, def := range optionalProviderDefs {
		if def.ID == norm {
			return def, true
		}
	}
	return OptionalProviderDef{}, false
}

// getOptionalProviderKey 从系统设置读取可选 API Key（proxycheck 双向兼容旧键 proxycheck_api_key）。
func getOptionalProviderKey(id string) string {
	if database.DB == nil {
		return ""
	}
	def, ok := findOptionalProviderDef(id)
	if !ok {
		return ""
	}
	if val, err := models.GetSetting(def.SettingKey); err == nil && strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val)
	}
	if def.LegacyKey != "" {
		if val, err := models.GetSetting(def.LegacyKey); err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

// GetPuritySettingsStatus 返回 Purity v2 引擎实时状态、CIDR 雷达状态及 6 个可选 API Key 插槽脱敏状态。
func GetPuritySettingsStatus() PuritySettingsStatus {
	providers := make([]PurityProviderKeyStatus, 0, len(optionalProviderDefs))
	activeCount := 0
	for _, def := range optionalProviderDefs {
		key := getOptionalProviderKey(def.ID)
		configured := key != ""
		if configured {
			activeCount++
		}
		providers = append(providers, PurityProviderKeyStatus{
			ID:         def.ID,
			Name:       def.Name,
			Configured: configured,
			MaskedKey:  maskAPIKey(key),
			QuotaHint:  def.QuotaHint,
			ApplyURL:   def.ApplyURL,
		})
	}
	return PuritySettingsStatus{
		EngineVersion:   2,
		CIDRRadar:       GetCIDRRadarStatus(),
		FreeSourceCount: defaultFreeSourceCount,
		ActiveKeyCount:  activeCount,
		Providers:       providers,
	}
}

// SavePuritySettings 热保存可选 API Key 配置：空串清空禁用，__KEEP__ 或未传 key 保持原值；双向同步 proxycheck_api_key。
func SavePuritySettings(keys map[string]string) (PuritySettingsStatus, error) {
	if database.DB == nil {
		return GetPuritySettingsStatus(), errors.New("数据库未初始化")
	}
	for rawID, rawVal := range keys {
		def, ok := findOptionalProviderDef(rawID)
		if !ok {
			continue
		}
		val := strings.TrimSpace(rawVal)
		if val == PuritySettingsKeepSentinel {
			continue
		}
		if err := models.SetSetting(def.SettingKey, val); err != nil {
			return GetPuritySettingsStatus(), fmt.Errorf("保存 %s 密钥失败: %w", def.Name, err)
		}
		if def.LegacyKey != "" {
			if err := models.SetSetting(def.LegacyKey, val); err != nil {
				return GetPuritySettingsStatus(), fmt.Errorf("同步 %s 兼容密钥失败: %w", def.Name, err)
			}
		}
		// 密钥变更后清除该源单源内存缓存，确保新密钥立即热生效
		evictV2SourceCacheByProvider(def.ID)
	}
	return GetPuritySettingsStatus(), nil
}

// ---------- 6 小时单源 LRU 内存缓存 & ip-api.com 令牌桶限流器 ----------

type v2SourceCacheEntry struct {
	obs       models.PurityProviderObservation
	fetchedAt time.Time
}

type v2SourceCacheStore struct {
	mu      sync.RWMutex
	entries map[string]v2SourceCacheEntry
}

var defaultV2SourceCache = &v2SourceCacheStore{
	entries: make(map[string]v2SourceCacheEntry, 256),
}

type rirPrefixEntry struct {
	prefix    netip.Prefix
	country   string
	resource  string
	fetchedAt time.Time
}

var (
	rirPrefixCacheMu sync.RWMutex
	rirPrefixCache   = make([]rirPrefixEntry, 0, 128)
)

func lookupCachedRIRCountry(ipStr string) (country string, resource string, ok bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(ipStr))
	if err != nil {
		return "", "", false
	}
	now := time.Now()
	rirPrefixCacheMu.RLock()
	defer rirPrefixCacheMu.RUnlock()
	bestBits := -1
	for _, entry := range rirPrefixCache {
		if now.Sub(entry.fetchedAt) >= 24*time.Hour {
			continue
		}
		if entry.prefix.Contains(addr) && entry.prefix.Bits() > bestBits {
			bestBits = entry.prefix.Bits()
			country = entry.country
			resource = entry.resource
			ok = true
		}
	}
	return country, resource, ok
}

func storeCachedRIRCountry(resourceRaw, country string) {
	country = strings.ToUpper(strings.TrimSpace(country))
	if len(country) != 2 {
		return
	}
	res := strings.TrimSpace(resourceRaw)
	var pfx netip.Prefix
	if parsed, err := netip.ParsePrefix(res); err == nil {
		pfx = parsed.Masked()
	} else if parsedIP := net.ParseIP(res); parsedIP != nil {
		if addr, ok := netip.AddrFromSlice(parsedIP); ok {
			addr = addr.Unmap()
			pfx = netip.PrefixFrom(addr, addr.BitLen())
		}
	}
	if !pfx.IsValid() {
		return
	}
	now := time.Now()
	rirPrefixCacheMu.Lock()
	defer rirPrefixCacheMu.Unlock()
	for i := range rirPrefixCache {
		if rirPrefixCache[i].prefix == pfx {
			rirPrefixCache[i].country = country
			rirPrefixCache[i].resource = res
			rirPrefixCache[i].fetchedAt = now
			return
		}
	}
	if len(rirPrefixCache) >= 2048 {
		rirPrefixCache = rirPrefixCache[512:]
	}
	rirPrefixCache = append(rirPrefixCache, rirPrefixEntry{
		prefix:    pfx,
		country:   country,
		resource:  res,
		fetchedAt: now,
	})
}

// ResetV2SourceCacheForTest 清空单源内存缓存（仅用于单测隔离）。
func ResetV2SourceCacheForTest() {
	defaultV2SourceCache.mu.Lock()
	defaultV2SourceCache.entries = make(map[string]v2SourceCacheEntry, 64)
	defaultV2SourceCache.mu.Unlock()

	rirPrefixCacheMu.Lock()
	rirPrefixCache = make([]rirPrefixEntry, 0, 64)
	rirPrefixCacheMu.Unlock()
}

func evictV2SourceCacheByProvider(providerID string) {
	prefix := strings.ToLower(strings.TrimSpace(providerID)) + ":"
	defaultV2SourceCache.mu.Lock()
	for k := range defaultV2SourceCache.entries {
		if strings.HasPrefix(k, prefix) {
			delete(defaultV2SourceCache.entries, k)
		}
	}
	defaultV2SourceCache.mu.Unlock()
}

func getCachedV2Source(providerID, ip string) (models.PurityProviderObservation, bool) {
	key := providerID + ":" + ip
	defaultV2SourceCache.mu.RLock()
	entry, ok := defaultV2SourceCache.entries[key]
	defaultV2SourceCache.mu.RUnlock()
	if !ok || time.Since(entry.fetchedAt) >= v2SourceCacheTTL {
		return models.PurityProviderObservation{}, false
	}
	return entry.obs, true
}

func putCachedV2Source(providerID, ip string, obs models.PurityProviderObservation) {
	if obs.Status != "ok" {
		return
	}
	key := providerID + ":" + ip
	defaultV2SourceCache.mu.Lock()
	if len(defaultV2SourceCache.entries) >= v2SourceCacheLimit {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range defaultV2SourceCache.entries {
			if oldestTime.IsZero() || v.fetchedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(defaultV2SourceCache.entries, oldestKey)
		}
	}
	defaultV2SourceCache.entries[key] = v2SourceCacheEntry{
		obs:       obs,
		fetchedAt: time.Now(),
	}
	defaultV2SourceCache.mu.Unlock()
}

// ipAPIRateLimiter 对 ip-api.com（免费限 45/min）实施滑动窗口令牌桶保护（每分钟最多 40 次）。
type slidingWindowLimiter struct {
	mu     sync.Mutex
	window time.Duration
	limit  int
	hits   []time.Time
}

var ipAPILimiter = &slidingWindowLimiter{
	window: time.Minute,
	limit:  40,
}

func (l *slidingWindowLimiter) Allow() bool {
	now := time.Now()
	cutoff := now.Add(-l.window)
	l.mu.Lock()
	defer l.mu.Unlock()
	keep := l.hits[:0]
	for _, ts := range l.hits {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	l.hits = keep
	if len(l.hits) >= l.limit {
		return false
	}
	l.hits = append(l.hits, now)
	return true
}

// ---------- PTR 主机名分类器 ----------

var (
	ptrHostingRe     = regexp.MustCompile(`(?i)(^|[.-])(vps|server|srv|host|hosting|cloud|dedi(cated)?|colo|static\.\d|compute|ec2|googleusercontent|linode|vultr|contabo|hetzner|ovh|leaseweb|your-server|kimsufi|ip-\d+-\d+-\d+\.(eu|net))([.-]|\d|$)`)
	ptrResidentialRe = regexp.MustCompile(`(?i)(^|[.-])(dyn|dynamic|dhcp|pool|ppp|pppoe|adsl|dsl|vdsl|cable|cpe|fttx|ftth|fiber|fibre|home|broadband|res|customer|client|subscriber|flets|ocn|kddi|softbank|hinet|dynamicip)([.-]|\d|$)`)
	ptrMobileRe      = regexp.MustCompile(`(?i)(^|[.-])(mobile|wireless|lte|4g|5g|cellular)([.-]|\d|$)`)
)

func classifyPTRHostname(hostname string) (netType string, isHosting *bool) {
	h := strings.TrimSpace(strings.ToLower(hostname))
	if h == "" {
		return "", nil
	}
	if ptrHostingRe.MatchString(h) {
		v := true
		return "datacenter", &v
	}
	if ptrMobileRe.MatchString(h) {
		v := false
		return "mobile", &v
	}
	if ptrResidentialRe.MatchString(h) {
		v := false
		return "residential", &v
	}
	return "", nil
}

// ---------- V2 多源并发采集器 ----------

func (c *Client) allowV2External() bool {
	if c.disableV2External || c.disableDirectByIP {
		return false
	}
	if c.v2Transport != nil {
		return true
	}
	// 当单测只替换了旧版 Transport/IPQueryBaseURL/ProxyCheckBaseURL 而未注入 V2Transport 时，绝不逃逸请求公网
	if c.transport != nil && c.directTransport == nil {
		return false
	}
	if c.ipQueryBaseURL != DefaultIPQueryBaseURL || c.proxyCheckBaseURL != DefaultProxyCheckBaseURL {
		return false
	}
	return true
}

func (c *Client) newV2HTTPClient(timeout time.Duration) (*http.Client, func()) {
	if timeout <= 0 {
		timeout = v2PerSourceTimeout
	}
	if c.v2Transport != nil {
		return &http.Client{Transport: c.v2Transport, Timeout: timeout}, func() {}
	}
	if c.directTransport != nil {
		return &http.Client{Transport: c.directTransport, Timeout: timeout}, func() {}
	}
	httpClient := utils.NewHTTPClientWithAdapter(nil, timeout, nil)
	return httpClient, func() { utils.CloseHTTPClient(httpClient) }
}

func (c *Client) doV2JSONWithTimeout(ctx context.Context, client *http.Client, endpoint string, headers map[string]string, timeout time.Duration) ([]byte, int, error) {
	if timeout <= 0 {
		timeout = v2PerSourceTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "SublinkPro-PurityEngine/2.2")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return body, resp.StatusCode, fmt.Errorf("http_%d", resp.StatusCode)
	}
	return body, resp.StatusCode, nil
}

func (c *Client) doV2JSON(ctx context.Context, client *http.Client, endpoint string, headers map[string]string) ([]byte, int, error) {
	return c.doV2JSONWithTimeout(ctx, client, endpoint, headers, v2PerSourceTimeout)
}

type proxyAdapterResolver func() (constant.Proxy, bool)

// FetchV2Observations 并发拉取所有免 Key 公开源 + 已配置的可选 API Key 源。
// 每个源独立 3.5s 超时，失败/未配置 Key 标记为 skipped 绝不投阴性票。
func (c *Client) FetchV2Observations(ctx context.Context, ip string, force bool) []models.PurityProviderObservation {
	return c.FetchV2ObservationsWithProxy(ctx, ip, force, nil)
}

// FetchV2ObservationsWithProxy 并发拉取所有免 Key 公开源 + 已配置的可选 API Key 源，并在支持代理回退的源（如 ipapi.is）遇直连拒绝时经 proxyAdapter 回退。
func (c *Client) FetchV2ObservationsWithProxy(ctx context.Context, ip string, force bool, proxyAdapter constant.Proxy) []models.PurityProviderObservation {
	var resolver proxyAdapterResolver
	if proxyAdapter != nil {
		resolver = func() (constant.Proxy, bool) {
			return proxyAdapter, true
		}
	}
	return c.fetchV2ObservationsWithProxyResolver(ctx, ip, force, resolver)
}

func (c *Client) fetchV2ObservationsWithProxyResolver(ctx context.Context, ip string, force bool, proxyResolver proxyAdapterResolver) []models.PurityProviderObservation {
	if !c.allowV2External() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil
	}

	httpClient, cleanup := c.newV2HTTPClient(v2PerSourceTimeout)
	defer cleanup()

	type fetcher struct {
		id    string
		label string
		run   func() (models.PurityProviderObservation, error)
	}

	fetchers := []fetcher{
		{id: "ipapiis", label: "ipapi.is", run: func() (models.PurityProviderObservation, error) {
			return c.fetchIPApiIsWithResolver(ctx, httpClient, ip, proxyResolver)
		}},
		{id: "blackbox", label: "Blackbox v3", run: func() (models.PurityProviderObservation, error) { return c.fetchBlackboxV3(ctx, httpClient, ip) }},
		{id: "iplocate", label: "IPLocate", run: func() (models.PurityProviderObservation, error) { return c.fetchIPLocate(ctx, httpClient, ip) }},
		{id: "ipapi", label: "ip-api.com", run: func() (models.PurityProviderObservation, error) { return c.fetchIPAPI(ctx, httpClient, ip) }},
		{id: "riperir", label: "RIPEstat RIR", run: func() (models.PurityProviderObservation, error) { return c.fetchRIPERIR(ctx, httpClient, ip) }},
		{id: "rdap", label: "RDAP (RIR)", run: func() (models.PurityProviderObservation, error) { return c.fetchRDAP(ctx, httpClient, ip) }},
		{id: "ipwhois", label: "ipwho.is", run: func() (models.PurityProviderObservation, error) { return c.fetchIPWhois(ctx, httpClient, ip) }},
		{id: "ipsb", label: "IP.SB", run: func() (models.PurityProviderObservation, error) { return c.fetchIPSB(ctx, httpClient, ip) }},
		{id: "geojs", label: "GeoJS", run: func() (models.PurityProviderObservation, error) { return c.fetchGeoJS(ctx, httpClient, ip) }},
		{id: "shodan", label: "Shodan InternetDB", run: func() (models.PurityProviderObservation, error) { return c.fetchShodanInternetDB(ctx, httpClient, ip) }},
	}

	// 可选 API Key 源：未填 Key 直接跳过不发任何请求（标记 skipped），已填 Key 并发参与投票增权！
	optionalSkips := make([]models.PurityProviderObservation, 0, 5)
	addOptional := func(id, label string, fn func(key string) (models.PurityProviderObservation, error)) {
		key := getOptionalProviderKey(id)
		if key == "" {
			optionalSkips = append(optionalSkips, models.PurityProviderObservation{
				ID:     id,
				Label:  label,
				Status: "skipped",
				Note:   "未配置 API Key",
			})
			return
		}
		fetchers = append(fetchers, fetcher{
			id:    id,
			label: label,
			run:   func() (models.PurityProviderObservation, error) { return fn(key) },
		})
	}
	addOptional("abuseipdb", "AbuseIPDB", func(key string) (models.PurityProviderObservation, error) {
		return c.fetchAbuseIPDB(ctx, httpClient, ip, key)
	})
	addOptional("ipinfo", "IPinfo", func(key string) (models.PurityProviderObservation, error) {
		return c.fetchIPInfoWithKey(ctx, httpClient, ip, key)
	})
	addOptional("ipqs", "IPQualityScore", func(key string) (models.PurityProviderObservation, error) {
		return c.fetchIPQS(ctx, httpClient, ip, key)
	})
	addOptional("vpnapi", "vpnapi.io", func(key string) (models.PurityProviderObservation, error) {
		return c.fetchVPNAPI(ctx, httpClient, ip, key)
	})
	addOptional("ipregistry", "IPRegistry", func(key string) (models.PurityProviderObservation, error) {
		return c.fetchIPRegistry(ctx, httpClient, ip, key)
	})

	results := make([]models.PurityProviderObservation, len(fetchers))
	var wg sync.WaitGroup
	for idx, f := range fetchers {
		wg.Add(1)
		go func(i int, item fetcher) {
			defer wg.Done()
			if !force {
				if cached, ok := getCachedV2Source(item.id, ip); ok {
					results[i] = cached
					return
				}
			}
			obs, err := item.run()
			if err != nil {
				results[i] = models.PurityProviderObservation{
					ID:     item.id,
					Label:  item.label,
					Status: "skipped",
					Note:   err.Error(),
				}
				return
			}
			obs.ID = item.id
			if obs.Label == "" {
				obs.Label = item.label
			}
			if obs.Status == "" {
				obs.Status = "ok"
			}
			putCachedV2Source(item.id, ip, obs)
			results[i] = obs
		}(idx, f)
	}
	wg.Wait()

	return append(results, optionalSkips...)
}

// TestPurityProviderKey 对 8.8.8.8 实测指定可选数据源 API Key 的连通性与有效性。
func TestPurityProviderKey(ctx context.Context, providerID string, rawKey string) PurityKeyTestResult {
	providerID = strings.ToLower(strings.TrimSpace(providerID))
	def, ok := findOptionalProviderDef(providerID)
	if !ok {
		return PurityKeyTestResult{
			Provider: providerID,
			Valid:    false,
			Summary:  "不支持的数据源标识",
		}
	}
	key := strings.TrimSpace(rawKey)
	if key == "" || key == PuritySettingsKeepSentinel {
		key = getOptionalProviderKey(providerID)
	}
	if key == "" {
		return PurityKeyTestResult{
			Provider: def.ID,
			Valid:    false,
			Summary:  "请先填写 API Key",
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	client := getDefaultClient()
	httpClient, cleanup := client.newV2HTTPClient(5 * time.Second)
	defer cleanup()

	const probeIP = "8.8.8.8"
	start := time.Now()
	var (
		obs models.PurityProviderObservation
		err error
	)
	switch def.ID {
	case "abuseipdb":
		obs, err = client.fetchAbuseIPDB(ctx, httpClient, probeIP, key)
	case "ipinfo":
		obs, err = client.fetchIPInfoWithKey(ctx, httpClient, probeIP, key)
	case "ipqs":
		obs, err = client.fetchIPQS(ctx, httpClient, probeIP, key)
	case "vpnapi":
		obs, err = client.fetchVPNAPI(ctx, httpClient, probeIP, key)
	case "ipregistry":
		obs, err = client.fetchIPRegistry(ctx, httpClient, probeIP, key)
	case "proxycheck":
		// 使用传入的 key 临时探测 ProxyCheck.io
		tmpClient := &Client{
			proxyCheckBaseURL: client.proxyCheckBaseURL,
			proxyCheckAPIKey:  key,
			directTransport:   client.directTransport,
			v2Transport:       client.v2Transport,
		}
		var pc *ProxyCheckDetail
		pc, err = tmpClient.fetchProxyCheckWithClient(ctx, httpClient, probeIP, 5*time.Second)
		if err == nil && pc != nil {
			obs = models.PurityProviderObservation{
				ID:      "proxycheck",
				Label:   "ProxyCheck.io",
				Status:  "ok",
				Country: strings.ToUpper(strings.TrimSpace(pc.Country)),
				Org:     pc.Provider,
				Note:    fmt.Sprintf("type=%s risk=%d", pc.Type, pc.Risk),
			}
		}
	}
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		return PurityKeyTestResult{
			Provider:  def.ID,
			Valid:     false,
			LatencyMs: latencyMs,
			Summary:   "测试失败: " + err.Error(),
		}
	}
	parts := []string{"连通正常 (8.8.8.8)"}
	if obs.Country != "" {
		parts = append(parts, obs.Country)
	}
	if obs.ASN != "" {
		parts = append(parts, obs.ASN)
	}
	if obs.Org != "" {
		parts = append(parts, obs.Org)
	}
	if obs.Note != "" {
		parts = append(parts, obs.Note)
	}
	return PurityKeyTestResult{
		Provider:  def.ID,
		Valid:     true,
		LatencyMs: latencyMs,
		Summary:   strings.Join(parts, " · "),
	}
}

// ---------- 各免费零 Key 源适配器 ----------

func isConnectionRefusedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "connection refused")
}

func (c *Client) fetchIPApiIs(ctx context.Context, client *http.Client, ip string, proxyAdapters ...constant.Proxy) (models.PurityProviderObservation, error) {
	var resolver proxyAdapterResolver
	if len(proxyAdapters) > 0 && proxyAdapters[0] != nil {
		adapter := proxyAdapters[0]
		resolver = func() (constant.Proxy, bool) {
			return adapter, true
		}
	}
	return c.fetchIPApiIsWithResolver(ctx, client, ip, resolver)
}

func (c *Client) fetchIPApiIsWithResolver(ctx context.Context, client *http.Client, ip string, proxyResolver proxyAdapterResolver) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://api.ipapi.is/?q=%s", url.QueryEscape(ip))
	body, statusCode, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil && (isConnectionRefusedError(err) || statusCode == http.StatusTooManyRequests || statusCode == http.StatusForbidden) {
		if proxyResolver != nil {
			if proxyAdapter, ok := proxyResolver(); ok && (proxyAdapter != nil || c.transport != nil) {
				if proxyClient, cleanup, pErr := c.newHTTPClient(proxyAdapter, v2PerSourceTimeout); pErr == nil {
					defer cleanup()
					body, _, err = c.doV2JSON(ctx, proxyClient, endpoint, nil)
				}
			}
		}
	}
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		IP           string          `json:"ip"`
		Error        string          `json:"error"`
		IsBogon      *bool           `json:"is_bogon"`
		IsMobile     *bool           `json:"is_mobile"`
		IsCrawler    *bool           `json:"is_crawler"`
		IsDatacenter *bool           `json:"is_datacenter"`
		IsTor        *bool           `json:"is_tor"`
		IsProxy      *bool           `json:"is_proxy"`
		IsVPN        *bool           `json:"is_vpn"`
		IsAbuser     *bool           `json:"is_abuser"`
		Company      json.RawMessage `json:"company"`
		ASN          json.RawMessage `json:"asn"`
		Location     *struct {
			CountryCode string `json:"country_code"`
		} `json:"location"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if data.Error != "" {
		return models.PurityProviderObservation{}, errors.New(data.Error)
	}
	obs := models.PurityProviderObservation{
		ID:           "ipapiis",
		Label:        "ipapi.is",
		Status:       "ok",
		Weight:       0.9,
		RiskWeight:   0.8,
		GeoFamily:    "ipapiis",
		GeoWeight:    1.0,
		IsDatacenter: data.IsDatacenter,
		IsMobile:     data.IsMobile,
		IsProxy:      data.IsProxy,
		IsVPN:        data.IsVPN,
		IsTor:        data.IsTor,
		IsAbuser:     data.IsAbuser,
		IsCrawler:    data.IsCrawler,
	}
	if data.Location != nil {
		obs.Country = strings.ToUpper(strings.TrimSpace(data.Location.CountryCode))
		obs.GeoVote = len(obs.Country) == 2
	}
	// 兼容 ipapi.is 的 asn 字段既可能是对象也可能是字符串/数字
	if len(data.ASN) > 0 {
		var asnObj struct {
			ASN  json.RawMessage `json:"asn"`
			Org  string          `json:"org"`
			Type string          `json:"type"`
		}
		if err := json.Unmarshal(data.ASN, &asnObj); err == nil {
			if n := parseFlexibleInt(asnObj.ASN); n > 0 {
				obs.ASN = fmt.Sprintf("AS%d", n)
			}
			obs.Org = strings.TrimSpace(asnObj.Org)
			obs.ASNType = strings.ToLower(strings.TrimSpace(asnObj.Type))
		} else {
			var asnStr string
			if err := json.Unmarshal(data.ASN, &asnStr); err == nil && strings.TrimSpace(asnStr) != "" {
				if n := ParseASNNumber(asnStr); n > 0 {
					obs.ASN = fmt.Sprintf("AS%d", n)
				}
			} else if n := parseFlexibleInt(data.ASN); n > 0 {
				obs.ASN = fmt.Sprintf("AS%d", n)
			}
		}
	}
	// 兼容 ipapi.is 的 company 字段既可能是对象也可能是纯字符串（真实线网如 HiNet 返回字符串！）
	if len(data.Company) > 0 {
		var compObj struct {
			Name        string `json:"name"`
			Type        string `json:"type"`
			AbuserScore string `json:"abuser_score"`
		}
		if err := json.Unmarshal(data.Company, &compObj); err == nil {
			if strings.TrimSpace(compObj.Name) != "" {
				obs.Org = strings.TrimSpace(compObj.Name)
			}
			obs.NetType = normalizeNetTypeString(compObj.Type)
			if score, ok := parseIPApiIsAbuserScore(compObj.AbuserScore); ok {
				obs.RiskScore = &score
			}
		} else {
			var compStr string
			if err := json.Unmarshal(data.Company, &compStr); err == nil && strings.TrimSpace(compStr) != "" {
				obs.Org = strings.TrimSpace(compStr)
			}
		}
	}
	if data.IsDatacenter != nil && *data.IsDatacenter {
		obs.NetType = "datacenter"
	} else if data.IsMobile != nil && *data.IsMobile {
		obs.NetType = "mobile"
	}
	return obs, nil
}

func parseIPApiIsAbuserScore(raw string) (int, bool) {
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "very high"):
		return 90, true
	case strings.Contains(lower, "high"):
		return 70, true
	case strings.Contains(lower, "elevated"):
		return 40, true
	case strings.Contains(lower, "very low"):
		return 3, true
	case strings.Contains(lower, "low"):
		return 10, true
	default:
		return 0, false
	}
}

func (c *Client) fetchBlackboxV3(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://blackbox.ipinfo.app/api/v3beta/%s", url.PathEscape(ip))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		IP             string `json:"ip"`
		Error          string `json:"error"`
		Classification string `json:"classification"`
		ASN            *struct {
			Number int    `json:"number"`
			Name   string `json:"name"`
		} `json:"asn"`
		Signals *struct {
			Proxy     *bool `json:"proxy"`
			Tor       *bool `json:"tor"`
			Hosting   *bool `json:"hosting"`
			Cloud     *bool `json:"cloud"`
			VPNASN    *bool `json:"vpnasn"`
			MobileASN *bool `json:"mobileasn"`
		} `json:"signals"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if data.Error != "" || data.Signals == nil {
		return models.PurityProviderObservation{}, errors.New("blackbox missing signals")
	}
	cls := strings.ToLower(strings.TrimSpace(data.Classification))
	knownCls := cls == "residential" || cls == "mobile" || cls == "business" || cls == "hosting" || cls == "vpn" || cls == "tor" || cls == "privacy_relay"
	resolveFlag := func(b *bool) *bool {
		if b != nil && *b {
			v := true
			return &v
		}
		if knownCls && b != nil {
			v := *b
			return &v
		}
		return nil
	}

	var hostingFlag *bool
	if (data.Signals.Hosting != nil && *data.Signals.Hosting) || (data.Signals.Cloud != nil && *data.Signals.Cloud) || cls == "hosting" {
		v := true
		hostingFlag = &v
	} else if knownCls && data.Signals.Hosting != nil && data.Signals.Cloud != nil && !*data.Signals.Hosting && !*data.Signals.Cloud {
		v := false
		hostingFlag = &v
	}
	vpnFlag := resolveFlag(data.Signals.VPNASN)
	if cls == "vpn" {
		v := true
		vpnFlag = &v
	}
	obs := models.PurityProviderObservation{
		ID:           "blackbox",
		Label:        "Blackbox v3",
		Status:       "ok",
		Weight:       0.5,
		GeoVote:      false,
		NetType:      normalizeNetTypeString(cls),
		IsDatacenter: hostingFlag,
		IsProxy:      resolveFlag(data.Signals.Proxy),
		IsVPN:        vpnFlag,
		IsTor:        resolveFlag(data.Signals.Tor),
		IsMobile:     resolveFlag(data.Signals.MobileASN),
		Note:         cls,
	}
	if data.ASN != nil {
		if data.ASN.Number > 0 {
			obs.ASN = fmt.Sprintf("AS%d", data.ASN.Number)
		}
		obs.Org = strings.TrimSpace(data.ASN.Name)
	}
	return obs, nil
}

func (c *Client) fetchIPLocate(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://www.iplocate.io/api/lookup/%s", url.PathEscape(ip))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		IP          string `json:"ip"`
		Error       string `json:"error"`
		CountryCode string `json:"country_code"`
		ASN         *struct {
			ASN  string `json:"asn"`
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"asn"`
		Company *struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"company"`
		Privacy *struct {
			IsVPN     *bool `json:"is_vpn"`
			IsProxy   *bool `json:"is_proxy"`
			IsTor     *bool `json:"is_tor"`
			IsHosting *bool `json:"is_hosting"`
			IsAbuser  *bool `json:"is_abuser"`
		} `json:"privacy"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if data.Error != "" {
		return models.PurityProviderObservation{}, errors.New(data.Error)
	}
	obs := models.PurityProviderObservation{
		ID:        "iplocate",
		Label:     "IPLocate",
		Status:    "ok",
		Weight:    0.9,
		GeoFamily: "iplocate",
		GeoWeight: 1.0,
		Country:   strings.ToUpper(strings.TrimSpace(data.CountryCode)),
	}
	obs.GeoVote = len(obs.Country) == 2
	if data.ASN != nil {
		obs.ASN = strings.TrimSpace(data.ASN.ASN)
		obs.Org = strings.TrimSpace(data.ASN.Name)
		obs.ASNType = strings.ToLower(strings.TrimSpace(data.ASN.Type))
	}
	if data.Company != nil {
		if strings.TrimSpace(data.Company.Name) != "" {
			obs.Org = strings.TrimSpace(data.Company.Name)
		}
		obs.NetType = normalizeNetTypeString(data.Company.Type)
	}
	if data.Privacy != nil {
		obs.IsVPN = data.Privacy.IsVPN
		obs.IsProxy = data.Privacy.IsProxy
		obs.IsTor = data.Privacy.IsTor
		obs.IsDatacenter = data.Privacy.IsHosting
		obs.IsAbuser = data.Privacy.IsAbuser
		if data.Privacy.IsHosting != nil && *data.Privacy.IsHosting {
			obs.NetType = "datacenter"
		}
	}
	return obs, nil
}

func (c *Client) fetchIPAPI(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	if c.v2Transport == nil && !ipAPILimiter.Allow() {
		return models.PurityProviderObservation{}, errors.New("rate_limited_local")
	}
	endpoint := fmt.Sprintf("http://ip-api.com/json/%s?fields=status,message,query,countryCode,as,org,isp,reverse,mobile,proxy,hosting", url.PathEscape(ip))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		Status      string `json:"status"`
		Message     string `json:"message"`
		CountryCode string `json:"countryCode"`
		AS          string `json:"as"`
		Org         string `json:"org"`
		ISP         string `json:"isp"`
		Reverse     string `json:"reverse"`
		Mobile      *bool  `json:"mobile"`
		Proxy       *bool  `json:"proxy"`
		Hosting     *bool  `json:"hosting"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if data.Status != "success" {
		return models.PurityProviderObservation{}, errors.New(strings.TrimSpace(data.Message))
	}
	nt := ""
	hostingFlag := data.Hosting
	if data.Hosting != nil && *data.Hosting {
		nt = "datacenter"
	} else if data.Mobile != nil && *data.Mobile {
		nt = "mobile"
	}
	// 利用 PTR 主机名辅助识别机房/家宽
	if ptrType, ptrDC := classifyPTRHostname(data.Reverse); ptrType != "" {
		if nt == "" {
			nt = ptrType
		}
		if hostingFlag == nil && ptrDC != nil {
			hostingFlag = ptrDC
		}
	}
	org := strings.TrimSpace(data.Org)
	if org == "" {
		org = strings.TrimSpace(data.ISP)
	}
	obs := models.PurityProviderObservation{
		ID:           "ipapi",
		Label:        "ip-api.com",
		Status:       "ok",
		Weight:       0.8,
		GeoFamily:    "ipapi",
		GeoWeight:    1.0,
		Country:      strings.ToUpper(strings.TrimSpace(data.CountryCode)),
		NetType:      nt,
		IsDatacenter: hostingFlag,
		IsMobile:     data.Mobile,
		IsProxy:      data.Proxy,
		ASN:          strings.TrimSpace(data.AS),
		Org:          org,
		Hostname:     strings.TrimSpace(data.Reverse),
		Note:         strings.TrimSpace(data.Reverse),
	}
	obs.GeoVote = len(obs.Country) == 2
	return obs, nil
}

func (c *Client) fetchRIPERIR(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	if c.v2Transport == nil {
		if cachedCC, cachedRes, ok := lookupCachedRIRCountry(ip); ok {
			note := "RIR 注册国: " + cachedCC
			if cachedRes != "" {
				note += " (" + cachedRes + ")"
			}
			return models.PurityProviderObservation{
				ID:         "riperir",
				Label:      "RIPEstat RIR",
				Status:     "ok",
				GeoVote:    false,
				RegCountry: cachedCC,
				RegWeight:  0.9,
				Note:       note,
			}, nil
		}
	}

	rirClient := client
	if c.v2Transport == nil && c.directTransport == nil {
		rc, cleanup := c.newV2HTTPClient(5500 * time.Millisecond)
		defer cleanup()
		rirClient = rc
	}

	endpoint := fmt.Sprintf("https://stat.ripe.net/data/rir-stats-country/data.json?resource=%s&sourceapp=sublinkpro", url.QueryEscape(ip))
	body, status, err := c.doV2JSONWithTimeout(ctx, rirClient, endpoint, nil, 5500*time.Millisecond)
	if err != nil && ctx.Err() == nil && (status == 0 || status == http.StatusTooManyRequests || status >= 500) {
		select {
		case <-ctx.Done():
			return models.PurityProviderObservation{}, ctx.Err()
		case <-time.After(180 * time.Millisecond):
		}
		body, _, err = c.doV2JSONWithTimeout(ctx, rirClient, endpoint, nil, 5500*time.Millisecond)
	}
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		Data struct {
			LocatedResources []struct {
				Location string `json:"location"`
				Resource string `json:"resource"`
			} `json:"located_resources"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if len(data.Data.LocatedResources) == 0 {
		return models.PurityProviderObservation{}, errors.New("no_rir_record")
	}
	rc := strings.ToUpper(strings.TrimSpace(data.Data.LocatedResources[0].Location))
	resPrefix := strings.TrimSpace(data.Data.LocatedResources[0].Resource)
	if len(rc) != 2 {
		return models.PurityProviderObservation{}, errors.New("invalid_rir_country")
	}
	if c.v2Transport == nil && resPrefix != "" {
		storeCachedRIRCountry(resPrefix, rc)
	}
	note := "RIR 注册国: " + rc
	if resPrefix != "" {
		note += " (" + resPrefix + ")"
	}
	return models.PurityProviderObservation{
		ID:         "riperir",
		Label:      "RIPEstat RIR",
		Status:     "ok",
		GeoVote:    false,
		RegCountry: rc,
		RegWeight:  0.9,
		Note:       note,
	}, nil
}

func (c *Client) fetchRDAP(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	rdapHeaders := map[string]string{"Accept": "application/rdap+json"}
	endpoint := fmt.Sprintf("https://rdap.org/ip/%s", url.PathEscape(ip))
	body, status, err := c.doV2JSON(ctx, client, endpoint, rdapHeaders)
	// rdap.org 公共聚合跳转在高并发批量重刷时易返回 429，自动回退 ARIN IANA 官方 RDAP 引导节点（自动 302 跳转全球 5 大 RIR）
	if err != nil && c.v2Transport == nil && ctx.Err() == nil && (status == http.StatusTooManyRequests || status >= 500 || status == 0) {
		fallbackURL := fmt.Sprintf("https://rdap.arin.net/registry/ip/%s", url.PathEscape(ip))
		body, _, err = c.doV2JSONWithTimeout(ctx, client, fallbackURL, rdapHeaders, 5*time.Second)
	}
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		Country string `json:"country"`
		Name    string `json:"name"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	rc := strings.ToUpper(strings.TrimSpace(data.Country))
	if len(rc) != 2 && strings.TrimSpace(data.Name) == "" {
		return models.PurityProviderObservation{}, errors.New("empty_rdap")
	}
	return models.PurityProviderObservation{
		ID:         "rdap",
		Label:      "RDAP (RIR)",
		Status:     "ok",
		GeoVote:    false,
		RegCountry: rc,
		RegWeight:  0.7,
		Org:        strings.TrimSpace(data.Name),
		Note:       "RDAP: " + strings.TrimSpace(data.Name),
	}, nil
}

func (c *Client) fetchIPWhois(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://ipwho.is/%s", url.PathEscape(ip))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		Success     bool   `json:"success"`
		Message     string `json:"message"`
		CountryCode string `json:"country_code"`
		Connection  struct {
			ASN int    `json:"asn"`
			Org string `json:"org"`
			ISP string `json:"isp"`
		} `json:"connection"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if !data.Success {
		return models.PurityProviderObservation{}, errors.New(strings.TrimSpace(data.Message))
	}
	org := strings.TrimSpace(data.Connection.Org)
	if org == "" {
		org = strings.TrimSpace(data.Connection.ISP)
	}
	asn := ""
	if data.Connection.ASN > 0 {
		asn = fmt.Sprintf("AS%d", data.Connection.ASN)
	}
	cc := strings.ToUpper(strings.TrimSpace(data.CountryCode))
	return models.PurityProviderObservation{
		ID:        "ipwhois",
		Label:     "ipwho.is",
		Status:    "ok",
		GeoFamily: "ipwhois",
		GeoWeight: 1.0,
		GeoVote:   len(cc) == 2,
		Country:   cc,
		ASN:       asn,
		Org:       org,
	}, nil
}

func (c *Client) fetchIPSB(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://api.ip.sb/geoip/%s", url.PathEscape(ip))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		CountryCode  string `json:"country_code"`
		ASN          int    `json:"asn"`
		ISP          string `json:"isp"`
		Organization string `json:"organization"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	cc := strings.ToUpper(strings.TrimSpace(data.CountryCode))
	if len(cc) != 2 {
		return models.PurityProviderObservation{}, errors.New("ipsb_no_country")
	}
	org := strings.TrimSpace(data.ISP)
	if org == "" {
		org = strings.TrimSpace(data.Organization)
	}
	asn := ""
	if data.ASN > 0 {
		asn = fmt.Sprintf("AS%d", data.ASN)
	}
	return models.PurityProviderObservation{
		ID:        "ipsb",
		Label:     "IP.SB",
		Status:    "ok",
		GeoFamily: "maxmind",
		GeoWeight: 1.0,
		GeoVote:   true,
		Country:   cc,
		ASN:       asn,
		Org:       org,
	}, nil
}

func (c *Client) fetchGeoJS(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://get.geojs.io/v1/ip/geo/%s.json", url.PathEscape(ip))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		CountryCode      string `json:"country_code"`
		ASN              int    `json:"asn"`
		OrganizationName string `json:"organization_name"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	cc := strings.ToUpper(strings.TrimSpace(data.CountryCode))
	if len(cc) != 2 {
		return models.PurityProviderObservation{}, errors.New("geojs_no_country")
	}
	asn := ""
	if data.ASN > 0 {
		asn = fmt.Sprintf("AS%d", data.ASN)
	}
	return models.PurityProviderObservation{
		ID:        "geojs",
		Label:     "GeoJS",
		Status:    "ok",
		GeoFamily: "maxmind",
		GeoWeight: 0.9,
		GeoVote:   true,
		Country:   cc,
		ASN:       asn,
		Org:       strings.TrimSpace(data.OrganizationName),
	}, nil
}

func (c *Client) fetchShodanInternetDB(ctx context.Context, client *http.Client, ip string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://internetdb.shodan.io/%s", url.PathEscape(ip))
	body, status, err := c.doV2JSON(ctx, client, endpoint, nil)
	if status == http.StatusNotFound {
		// 404 代表 Shodan 未观测到开放端口，属正常无记录而非报错
		return models.PurityProviderObservation{
			ID:      "shodan",
			Label:   "Shodan InternetDB",
			Status:  "ok",
			GeoVote: false,
			Note:    "未观测到开放端口",
		}, nil
	}
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		Ports []int    `json:"ports"`
		Tags  []string `json:"tags"`
		Vulns []string `json:"vulns"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	obs := models.PurityProviderObservation{
		ID:      "shodan",
		Label:   "Shodan InternetDB",
		Status:  "ok",
		Weight:  0.5,
		GeoVote: false,
	}
	for _, t := range data.Tags {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "proxy":
			v := true
			obs.IsProxy = &v
		case "vpn":
			v := true
			obs.IsVPN = &v
		case "tor":
			v := true
			obs.IsTor = &v
		case "cloud":
			v := true
			obs.IsDatacenter = &v
		case "compromised", "malware":
			v := true
			obs.IsAbuser = &v
		}
	}
	noteParts := make([]string, 0, 3)
	if len(data.Ports) > 0 {
		noteParts = append(noteParts, fmt.Sprintf("开放 %d 端口", len(data.Ports)))
	}
	if len(data.Tags) > 0 {
		noteParts = append(noteParts, strings.Join(data.Tags, ","))
	}
	if len(data.Vulns) > 0 {
		noteParts = append(noteParts, fmt.Sprintf("%d CVE", len(data.Vulns)))
	}
	obs.Note = strings.Join(noteParts, " · ")
	return obs, nil
}

// ---------- 5 个可选 API Key 源适配器（第 6 个 ProxyCheck 已在 purity.go 双向接入） ----------

func (c *Client) fetchAbuseIPDB(ctx context.Context, client *http.Client, ip string, apiKey string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://api.abuseipdb.com/api/v2/check?ipAddress=%s&maxAgeInDays=90", url.QueryEscape(ip))
	body, _, err := c.doV2JSON(ctx, client, endpoint, map[string]string{"Key": apiKey})
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var resp struct {
		Data struct {
			CountryCode          string `json:"countryCode"`
			UsageType            string `json:"usageType"`
			ISP                  string `json:"isp"`
			AbuseConfidenceScore int    `json:"abuseConfidenceScore"`
			TotalReports         int    `json:"totalReports"`
			IsTor                bool   `json:"isTor"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return models.PurityProviderObservation{}, err
	}
	score := resp.Data.AbuseConfidenceScore
	nt := normalizeNetTypeString(resp.Data.UsageType)
	var isDC *bool
	if nt == "datacenter" {
		v := true
		isDC = &v
	} else if nt == "residential" || nt == "mobile" || nt == "business" {
		v := false
		isDC = &v
	}
	abuser := score >= 25 || resp.Data.TotalReports >= 3
	tor := resp.Data.IsTor
	cc := strings.ToUpper(strings.TrimSpace(resp.Data.CountryCode))
	return models.PurityProviderObservation{
		ID:           "abuseipdb",
		Label:        "AbuseIPDB",
		Status:       "ok",
		Weight:       1.0,
		RiskWeight:   1.2,
		GeoFamily:    "ipinfo",
		GeoWeight:    1.0,
		GeoVote:      len(cc) == 2,
		Country:      cc,
		NetType:      nt,
		IsDatacenter: isDC,
		IsAbuser:     &abuser,
		IsTor:        &tor,
		RiskScore:    &score,
		Org:          strings.TrimSpace(resp.Data.ISP),
		Note:         fmt.Sprintf("90天举报 %d 次", resp.Data.TotalReports),
	}, nil
}

func (c *Client) fetchIPInfoWithKey(ctx context.Context, client *http.Client, ip string, apiKey string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://ipinfo.io/%s/json?token=%s", url.PathEscape(ip), url.QueryEscape(apiKey))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		IP      string `json:"ip"`
		Country string `json:"country"`
		Org     string `json:"org"`
		Company *struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"company"`
		ASN *struct {
			ASN  string `json:"asn"`
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"asn"`
		Privacy *struct {
			VPN     *bool  `json:"vpn"`
			Proxy   *bool  `json:"proxy"`
			Tor     *bool  `json:"tor"`
			Hosting *bool  `json:"hosting"`
			Service string `json:"service"`
		} `json:"privacy"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	cc := strings.ToUpper(strings.TrimSpace(data.Country))
	obs := models.PurityProviderObservation{
		ID:        "ipinfo",
		Label:     "IPinfo",
		Status:    "ok",
		Weight:    1.3,
		GeoFamily: "ipinfo",
		GeoWeight: 1.6,
		GeoVote:   len(cc) == 2,
		Country:   cc,
	}
	if data.ASN != nil {
		obs.ASN = strings.TrimSpace(data.ASN.ASN)
		obs.Org = strings.TrimSpace(data.ASN.Name)
		obs.ASNType = strings.ToLower(strings.TrimSpace(data.ASN.Type))
	} else if fields := strings.Fields(data.Org); len(fields) > 0 && strings.HasPrefix(strings.ToUpper(fields[0]), "AS") {
		obs.ASN = strings.ToUpper(fields[0])
		obs.Org = strings.TrimSpace(strings.TrimPrefix(data.Org, fields[0]))
	}
	if data.Company != nil {
		if strings.TrimSpace(data.Company.Name) != "" {
			obs.Org = strings.TrimSpace(data.Company.Name)
		}
		obs.NetType = normalizeNetTypeString(data.Company.Type)
	}
	if data.Privacy != nil {
		obs.IsVPN = data.Privacy.VPN
		obs.IsProxy = data.Privacy.Proxy
		obs.IsTor = data.Privacy.Tor
		obs.IsDatacenter = data.Privacy.Hosting
		if data.Privacy.Hosting != nil && *data.Privacy.Hosting {
			obs.NetType = "datacenter"
		}
		obs.Note = strings.TrimSpace(data.Privacy.Service)
	}
	return obs, nil
}

func (c *Client) fetchIPQS(ctx context.Context, client *http.Client, ip string, apiKey string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://ipqualityscore.com/api/json/ip/%s/%s?strictness=0&allow_public_access_points=true", url.PathEscape(apiKey), url.PathEscape(ip))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		Success        bool   `json:"success"`
		Message        string `json:"message"`
		FraudScore     int    `json:"fraud_score"`
		CountryCode    string `json:"country_code"`
		ASN            int    `json:"ASN"`
		Organization   string `json:"organization"`
		ISP            string `json:"ISP"`
		Proxy          *bool  `json:"proxy"`
		VPN            *bool  `json:"vpn"`
		Tor            *bool  `json:"tor"`
		Mobile         *bool  `json:"mobile"`
		BotStatus      *bool  `json:"bot_status"`
		RecentAbuse    *bool  `json:"recent_abuse"`
		ConnectionType string `json:"connection_type"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if !data.Success {
		return models.PurityProviderObservation{}, errors.New(strings.TrimSpace(data.Message))
	}
	score := data.FraudScore
	nt := normalizeNetTypeString(data.ConnectionType)
	var isDC *bool
	if nt == "datacenter" {
		v := true
		isDC = &v
	} else if nt == "residential" || nt == "mobile" {
		v := false
		isDC = &v
	}
	cc := strings.ToUpper(strings.TrimSpace(data.CountryCode))
	asn := ""
	if data.ASN > 0 {
		asn = fmt.Sprintf("AS%d", data.ASN)
	}
	org := strings.TrimSpace(data.Organization)
	if org == "" {
		org = strings.TrimSpace(data.ISP)
	}
	return models.PurityProviderObservation{
		ID:           "ipqs",
		Label:        "IPQualityScore",
		Status:       "ok",
		Weight:       1.0,
		RiskWeight:   0.7,
		GeoFamily:    "ipqs",
		GeoWeight:    1.0,
		GeoVote:      len(cc) == 2,
		Country:      cc,
		NetType:      nt,
		IsDatacenter: isDC,
		IsProxy:      data.Proxy,
		IsVPN:        data.VPN,
		IsTor:        data.Tor,
		IsMobile:     data.Mobile,
		IsAbuser:     data.RecentAbuse,
		IsCrawler:    data.BotStatus,
		RiskScore:    &score,
		ASN:          asn,
		Org:          org,
		Note:         strings.TrimSpace(data.ConnectionType),
	}, nil
}

func (c *Client) fetchVPNAPI(ctx context.Context, client *http.Client, ip string, apiKey string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://vpnapi.io/api/%s?key=%s", url.PathEscape(ip), url.QueryEscape(apiKey))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		Message  string `json:"message"`
		Security *struct {
			VPN   *bool `json:"vpn"`
			Proxy *bool `json:"proxy"`
			Tor   *bool `json:"tor"`
			Relay *bool `json:"relay"`
		} `json:"security"`
		Location *struct {
			CountryCode string `json:"country_code"`
		} `json:"location"`
		Network *struct {
			ASN string `json:"autonomous_system_number"`
			Org string `json:"autonomous_system_organization"`
		} `json:"network"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if data.Message != "" && data.Security == nil {
		return models.PurityProviderObservation{}, errors.New(strings.TrimSpace(data.Message))
	}
	obs := models.PurityProviderObservation{
		ID:        "vpnapi",
		Label:     "vpnapi.io",
		Status:    "ok",
		Weight:    0.8,
		GeoFamily: "vpnapi",
		GeoWeight: 1.0,
	}
	if data.Security != nil {
		obs.IsVPN = data.Security.VPN
		obs.IsProxy = data.Security.Proxy
		obs.IsTor = data.Security.Tor
	}
	if data.Location != nil {
		obs.Country = strings.ToUpper(strings.TrimSpace(data.Location.CountryCode))
		obs.GeoVote = len(obs.Country) == 2
	}
	if data.Network != nil {
		obs.ASN = strings.TrimSpace(data.Network.ASN)
		obs.Org = strings.TrimSpace(data.Network.Org)
	}
	return obs, nil
}

func (c *Client) fetchIPRegistry(ctx context.Context, client *http.Client, ip string, apiKey string) (models.PurityProviderObservation, error) {
	endpoint := fmt.Sprintf("https://api.ipregistry.co/%s?key=%s", url.PathEscape(ip), url.QueryEscape(apiKey))
	body, _, err := c.doV2JSON(ctx, client, endpoint, nil)
	if err != nil {
		return models.PurityProviderObservation{}, err
	}
	var data struct {
		Message    string `json:"message"`
		Connection *struct {
			ASN          int    `json:"asn"`
			Organization string `json:"organization"`
			Type         string `json:"type"`
		} `json:"connection"`
		Company *struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"company"`
		Location *struct {
			Country *struct {
				Code string `json:"code"`
			} `json:"country"`
		} `json:"location"`
		Security *struct {
			IsVPN           *bool `json:"is_vpn"`
			IsProxy         *bool `json:"is_proxy"`
			IsTor           *bool `json:"is_tor"`
			IsTorExit       *bool `json:"is_tor_exit"`
			IsCloudProvider *bool `json:"is_cloud_provider"`
			IsAbuser        *bool `json:"is_abuser"`
			IsAttacker      *bool `json:"is_attacker"`
		} `json:"security"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return models.PurityProviderObservation{}, err
	}
	if data.Message != "" && data.Security == nil {
		return models.PurityProviderObservation{}, errors.New(strings.TrimSpace(data.Message))
	}
	obs := models.PurityProviderObservation{
		ID:        "ipregistry",
		Label:     "IPRegistry",
		Status:    "ok",
		Weight:    0.9,
		GeoFamily: "ipregistry",
		GeoWeight: 1.0,
	}
	if data.Location != nil && data.Location.Country != nil {
		obs.Country = strings.ToUpper(strings.TrimSpace(data.Location.Country.Code))
		obs.GeoVote = len(obs.Country) == 2
	}
	if data.Connection != nil {
		if data.Connection.ASN > 0 {
			obs.ASN = fmt.Sprintf("AS%d", data.Connection.ASN)
		}
		obs.Org = strings.TrimSpace(data.Connection.Organization)
		obs.NetType = normalizeNetTypeString(data.Connection.Type)
	}
	if data.Company != nil {
		if obs.Org == "" {
			obs.Org = strings.TrimSpace(data.Company.Name)
		}
		if obs.NetType == "" {
			obs.NetType = normalizeNetTypeString(data.Company.Type)
		}
	}
	if data.Security != nil {
		obs.IsVPN = data.Security.IsVPN
		obs.IsProxy = data.Security.IsProxy
		if (data.Security.IsTor != nil && *data.Security.IsTor) || (data.Security.IsTorExit != nil && *data.Security.IsTorExit) {
			v := true
			obs.IsTor = &v
		} else {
			obs.IsTor = data.Security.IsTor
		}
		obs.IsDatacenter = data.Security.IsCloudProvider
		if data.Security.IsCloudProvider != nil && *data.Security.IsCloudProvider {
			obs.NetType = "datacenter"
		}
		if (data.Security.IsAbuser != nil && *data.Security.IsAbuser) || (data.Security.IsAttacker != nil && *data.Security.IsAttacker) {
			v := true
			obs.IsAbuser = &v
		} else {
			obs.IsAbuser = data.Security.IsAbuser
		}
	}
	return obs, nil
}

func normalizeNetTypeString(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case lower == "":
		return ""
	case strings.Contains(lower, "data center") || strings.Contains(lower, "datacenter") || strings.Contains(lower, "hosting") || strings.Contains(lower, "cloud") || strings.Contains(lower, "server") || lower == "dch" || lower == "cdn":
		return "datacenter"
	case strings.Contains(lower, "mobile") || strings.Contains(lower, "cellular") || strings.Contains(lower, "wireless"):
		return "mobile"
	case strings.Contains(lower, "residential") || strings.Contains(lower, "fixed line isp") || lower == "isp" || strings.Contains(lower, "cable/dsl"):
		return "residential"
	case strings.Contains(lower, "business") || strings.Contains(lower, "commercial") || strings.Contains(lower, "corporate") || strings.Contains(lower, "education") || strings.Contains(lower, "government") || strings.Contains(lower, "enterprise"):
		return "business"
	default:
		return ""
	}
}
