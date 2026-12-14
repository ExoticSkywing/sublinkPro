package purity

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sublink/models"
	"sublink/utils"
	"sync"
	"time"
)

const (
	defaultIPGuideBaseURL = "https://ip.guide"
	asnRouteFetchTimeout  = 4 * time.Second
	asnRouteCacheTTL      = 7 * 24 * time.Hour
	asnRouteCacheMaxSize  = 1024
)

// 知名大厂云 / IDC / 机房 ASN 名单（覆盖 100+ 常见代理/VPS/云主机 ASN，含 OVH AS16276、AWS AS16509 等）
var knownHostingASNs = map[int]string{
	// 超大规模公有云
	16509: "hosting", 14618: "hosting", 8987: "hosting", 396982: "hosting", 19527: "hosting",
	8075: "hosting", 8068: "hosting", 8069: "hosting", 12076: "hosting",
	31898: "hosting", 36351: "hosting",
	45102: "hosting", 37963: "hosting", 132203: "hosting", 45090: "hosting",
	136907: "hosting", 55990: "hosting", 135377: "hosting", 59019: "hosting",
	// 欧美及全球主流 VPS / 机房 / 独服商
	14061: "hosting", 63949: "hosting", 20473: "hosting", 16276: "hosting", // DO, Akamai/Linode, Choopa/Vultr, OVH
	24940: "hosting", 213230: "hosting", 51167: "hosting", 40021: "hosting", // Hetzner, Contabo
	12876: "hosting", 60781: "hosting", 28753: "hosting", 16265: "hosting", 30633: "hosting", // Scaleway, Leaseweb
	59253: "hosting", 7203: "hosting", 395954: "hosting", 9009: "hosting", 60068: "hosting", // Leaseweb Asia, M247, Datacamp/CDN77
	212238: "hosting", 40676: "hosting", 8100: "hosting", 36352: "hosting", 53667: "hosting", // Datacamp, Psychz, QuadraNet, ColoCrossing/RackNerd, FranTech/BuyVM
	25820: "hosting", 906: "hosting", 54574: "hosting", 36947: "hosting", // IT7, DMIT
	199524: "hosting", 202422: "hosting", 36007: "hosting", 63473: "hosting", // G-Core, HostHatch
	35916: "hosting", 62240: "hosting", 21859: "hosting", 54600: "hosting", // Multacom, Clouvider, Zenlayer, PEG Tech
	35908: "hosting", 46844: "hosting", 54290: "hosting", 47583: "hosting", // Krypt, Sharktech, Hostwinds, Hostinger
	8560: "hosting", 6724: "hosting", 31034: "hosting", 202053: "hosting", // IONOS, Strato, Aruba, UpCloud
	54825: "hosting", 3258: "hosting", 9312: "hosting", 35913: "hosting", 397423: "hosting", // Packet/Equinix, xTom, DediPath, Tier.Net
	62904: "hosting", 46606: "hosting", 26496: "hosting", 32244: "hosting", // Eonix, UnifiedLayer, GoDaddy, LiquidWeb
	22612: "hosting", 19318: "hosting", 32613: "hosting", 13213: "hosting", // Namecheap, InterServer, iWeb, UK2
	29802: "hosting", 33387: "hosting", 138997: "hosting", 141995: "hosting", // HVC, Nocix, CloudRadium, Contabo SG
	55933: "hosting", 20278: "hosting", 397373: "hosting", 49505: "hosting", // Cloudie, Nexeon, Selectel
	207990: "hosting", 44477: "hosting", 203020: "hosting", 210644: "hosting", // Stark, HostRoyale, Aeza
	50673: "hosting", 48282: "hosting", 58061: "hosting", 211252: "hosting", // Serverius, Scalaxy
	31173: "hosting", 39351: "hosting", 9370: "hosting", 2635: "hosting", // 31173, Sakura, GMO
	7506: "hosting", 38001: "hosting", 49981: "hosting", 209588: "hosting", // GMO, NewMedia, WorldStream, Fly.io
	197540: "hosting", 398101: "hosting", 133752: "hosting", 140096: "hosting", // netcup, GoDaddy, Leaseweb HK, Cloud
	// CDN / 边缘云（机房倾向）
	13335: "cdn", 209242: "cdn", 20940: "cdn", 16625: "cdn", 54113: "cdn",
	22822: "cdn", 33438: "cdn", 15169: "cdn", 32934: "cdn", 2906: "cdn", 16550: "cdn", 60626: "cdn",
	// 强机房化骨干网（常见于代理/VPS 落地）
	174: "hosting", 6939: "hosting",
}

// 知名正规居民运营商 / 移动运营商 ASN 名单
var knownISPASNs = map[int]string{
	// 移动运营商
	9605: "mobile", 21928: "mobile", 22394: "mobile", 6167: "mobile", 20057: "mobile",
	55836: "mobile", 31133: "mobile", 16135: "mobile", 45609: "mobile", 24445: "mobile",
	// 固网宽带运营商（台/港/日/韩/新/美/欧/澳/加等）
	3462: "isp", 4780: "isp", 9924: "isp", // HiNet, Seednet, TFN
	4760: "isp", 9269: "isp", 9304: "isp", 10103: "isp", // HKT, HKBN, HGC
	2516: "isp", 4713: "isp", 17676: "isp", 2527: "isp", // KDDI, NTT OCN, SoftBank, So-net
	4766: "isp", 9318: "isp", 3786: "isp", // KT, SKB, LG U+
	3758: "isp", 4657: "isp", 9506: "isp", 17547: "isp", // Singtel, StarHub, MyRepublic
	7922: "isp", 7018: "isp", 701: "isp", 209: "isp", 20115: "isp", 22773: "isp", 5650: "isp", 11427: "isp", 20001: "isp", // Comcast, AT&T, Verizon, Cox, Frontier, Charter
	3209: "isp", 3320: "isp", 5089: "isp", 2856: "isp", 3215: "isp", 12322: "isp", 5410: "isp", 3352: "isp", 3269: "isp", 1136: "isp", // Vodafone, DT, Virgin, BT, Orange, Free, Telefonica, TIM, KPN
	1221: "isp", 4804: "isp", 7545: "isp", 812: "isp", 577: "isp", 6327: "isp", 852: "isp", // Telstra, Optus, TPG, Rogers, Bell, Shaw, Telus
	4134: "isp", 4837: "isp", 9808: "isp", 45899: "isp", 7552: "isp", 9829: "isp", 24560: "isp", 7713: "isp",
}

var (
	asnOrgHostingRe = regexp.MustCompile(`(?i)(hosting|\bhost\b|server|datacent(er|re)|data cent(er|re)|\bidc\b|cloud|\bvps\b|colo(cation)?|dedicated|compute|virtual|\bovh|hetzner|leaseweb|contabo|digitalocean|linode|vultr|choopa|amazon|\baws\b|azure|alibaba|aliyun|tencent|oracle|softlayer|rackspace|\bm247|datacamp|cdn77|psychz|quadranet|colocrossing|frantech|buyvm|krypt|sharktech|hostwinds|ionos|scaleway|upcloud|kamatera|g-?core|zenlayer|clouvider|dmit|xtom|racknerd|hostinger|netcup|\bvpn\b|proxy)`)
	asnOrgCDNRe     = regexp.MustCompile(`(?i)\b(cdn|akamai|cloudflare|fastly|edgecast|limelight|stackpath|bunnycdn|bunnyway|content delivery)\b`)
	asnOrgMobileRe  = regexp.MustCompile(`(?i)(mobile|wireless|cellular|\blte\b|\b5g\b|\bgsm\b|t-mobile|docomo)`)
	asnOrgISPRe     = regexp.MustCompile(`(?i)(telecom|telekom|telecommunication|broadband|\bcable|comcast|charter|verizon|at&t|\bisp\b|internet service|\bdsl\b|fib(er|re)|ftth|telefonica|vodafone|orange|kddi|\bntt\b|softbank|telstra|optus|rogers|\bbell\b|shaw|telus|hinet|chunghwa|pccw|hkbn|singtel|starhub|kt corp|sk broadband|lg ?u\+)`)
	asnDigitsRe     = regexp.MustCompile(`\d+`)
)

type asnRouteCacheEntry struct {
	name      string
	prefixes  []string
	fetchedAt time.Time
}

type asnProfileCache struct {
	mu      sync.RWMutex
	entries map[int]asnRouteCacheEntry
}

var defaultASNCache = &asnProfileCache{
	entries: make(map[int]asnRouteCacheEntry, 128),
}

// ResetASNCacheForTest 清空全局 ASN 路由缓存（仅用于单测隔离）。
func ResetASNCacheForTest() {
	defaultASNCache.mu.Lock()
	defaultASNCache.entries = make(map[int]asnRouteCacheEntry, 64)
	defaultASNCache.mu.Unlock()
}

// ParseASNNumber 从 "AS16276" / "AS16276 OVH SAS" / "16276" 中提取整数 ASN 号；解析失败返回 0。
func ParseASNNumber(raw string) int {
	match := asnDigitsRe.FindString(strings.TrimSpace(raw))
	if match == "" {
		return 0
	}
	n, err := strconv.Atoi(match)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// ClassifyASNInfo 根据已知 ASN 名单与组织名称关键词推断 ASN 类型与是否属于机房/ISP。
func ClassifyASNInfo(asnNum int, orgName string, hintType string) (asnType string, knownHosting bool, knownISP bool) {
	if cls, ok := knownHostingASNs[asnNum]; ok {
		return cls, true, false
	}
	if cls, ok := knownISPASNs[asnNum]; ok {
		return cls, false, true
	}
	normalizedHint := strings.ToLower(strings.TrimSpace(hintType))
	if normalizedHint == "hosting" || normalizedHint == "cdn" {
		return normalizedHint, true, false
	}
	if asnOrgCDNRe.MatchString(orgName) {
		return "cdn", true, false
	}
	if asnOrgHostingRe.MatchString(orgName) {
		return "hosting", true, false
	}
	if normalizedHint == "isp" || normalizedHint == "mobile" || normalizedHint == "business" || normalizedHint == "education" || normalizedHint == "government" {
		return normalizedHint, false, normalizedHint == "isp" || normalizedHint == "mobile"
	}
	if asnOrgMobileRe.MatchString(orgName) {
		return "mobile", false, true
	}
	if asnOrgISPRe.MatchString(orgName) {
		return "isp", false, true
	}
	return "", false, false
}

// BuildASNProfile 组合本地 ASN 分类器 + 7 天 LRU 路由前缀缓存（ip.guide）+ CIDR 内存雷达滥用密度计算。
func (c *Client) BuildASNProfile(ctx context.Context, radar *CIDRRadar, asnRaw string, orgName string, hintType string, allowFetch bool) *models.PurityASNInput {
	asnNum := ParseASNNumber(asnRaw)
	asnType, knownHosting, knownISP := ClassifyASNInfo(asnNum, orgName, hintType)
	if asnNum <= 0 && strings.TrimSpace(orgName) == "" {
		return nil
	}

	out := &models.PurityASNInput{
		Name:         strings.TrimSpace(orgName),
		Type:         asnType,
		KnownHosting: knownHosting,
		KnownISP:     knownISP,
	}
	if asnNum > 0 {
		out.ASN = fmt.Sprintf("AS%d", asnNum)
	}

	if asnNum <= 0 || radar == nil || !radar.Status().Ready {
		return out
	}

	prefixes, remoteName := c.getASNIPv4Prefixes(ctx, asnNum, allowFetch)
	if out.Name == "" && remoteName != "" {
		out.Name = remoteName
		// 拿到远程组织名后再复判一次分类（补全缺失的 org）
		if out.Type == "" {
			out.Type, out.KnownHosting, out.KnownISP = ClassifyASNInfo(asnNum, out.Name, hintType)
		}
	}
	if len(prefixes) > 0 {
		per10k, mult, totalSpace := radar.ComputePrefixesAbuseDensity(prefixes)
		out.AbusePer10k = per10k
		out.AbuseMultiplier = mult
		out.PrefixCount = len(prefixes)
		out.TotalIPv4 = totalSpace
	}
	return out
}

func (c *Client) getASNIPv4Prefixes(ctx context.Context, asnNum int, allowFetch bool) ([]string, string) {
	now := time.Now()
	defaultASNCache.mu.RLock()
	entry, ok := defaultASNCache.entries[asnNum]
	defaultASNCache.mu.RUnlock()
	if ok && now.Sub(entry.fetchedAt) < asnRouteCacheTTL {
		return entry.prefixes, entry.name
	}
	if !allowFetch || !c.allowV2External() {
		return nil, ""
	}
	if ctx == nil {
		ctx = context.Background()
	}

	httpClient, cleanup := c.newV2HTTPClient(asnRouteFetchTimeout)
	defer cleanup()

	reqCtx, cancel := context.WithTimeout(ctx, asnRouteFetchTimeout)
	defer cancel()

	base := strings.TrimRight(c.ipGuideBaseURL, "/")
	if base == "" {
		base = defaultIPGuideBaseURL
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("%s/AS%d", base, asnNum), nil)
	if err != nil {
		return nil, ""
	}
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		utils.Debug("拉取 AS%d 路由前缀失败（跳过滥用密度）: %v", asnNum, err)
		return nil, ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, ""
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, ""
	}
	var parsed struct {
		Name         string `json:"name"`
		Organization string `json:"organization"`
		Routes       struct {
			V4 []string `json:"v4"`
		} `json:"routes"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, ""
	}
	org := strings.TrimSpace(parsed.Organization)
	if org == "" {
		org = strings.TrimSpace(parsed.Name)
	}
	prefixes := make([]string, 0, len(parsed.Routes.V4))
	for _, p := range parsed.Routes.V4 {
		p = strings.TrimSpace(p)
		if p != "" && !strings.Contains(p, ":") {
			prefixes = append(prefixes, p)
		}
	}

	defaultASNCache.mu.Lock()
	if len(defaultASNCache.entries) >= asnRouteCacheMaxSize {
		// 淘汰最早一条，防止内存无限增长
		var oldestKey int
		var oldestTime time.Time
		for k, v := range defaultASNCache.entries {
			if oldestTime.IsZero() || v.fetchedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.fetchedAt
			}
		}
		delete(defaultASNCache.entries, oldestKey)
	}
	defaultASNCache.entries[asnNum] = asnRouteCacheEntry{
		name:      org,
		prefixes:  prefixes,
		fetchedAt: now,
	}
	defaultASNCache.mu.Unlock()

	return prefixes, org
}
