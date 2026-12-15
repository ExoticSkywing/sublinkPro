package purity

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sublink/models"
	"sublink/utils"
	"sync"
	"time"
)

const (
	defaultCIDRCacheDir               = "./db/cidr_cache"
	cidrFetchPerSourceTimeout         = 10 * time.Second
	cidrRefreshInterval               = 24 * time.Hour
	cidrMaxResponseBytes              = 8 * 1024 * 1024 // 单表上限 8MB，防止异常大文件撑爆内存
	routedIPv4Baseline        float64 = 1.45e9
)

type cidrListKind string

const (
	cidrKindAttack     cidrListKind = "attack"
	cidrKindSpam       cidrListKind = "spam"
	cidrKindProxy      cidrListKind = "proxy"
	cidrKindTor        cidrListKind = "tor"
	cidrKindDatacenter cidrListKind = "datacenter"
	cidrKindVPN        cidrListKind = "vpn"
)

type cidrListDef struct {
	ID      string
	Name    string
	Kind    cidrListKind
	Pts     float64
	Density bool // 地址级威胁表：参与 /24 邻居检测与全 ASN 滥用密度计算
	URL     string
}

var defaultCIDRLists = []cidrListDef{
	{ID: "firehol1", Name: "FireHOL Level 1", Kind: cidrKindAttack, Pts: 15, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset"},
	{ID: "firehol2", Name: "FireHOL Level 2", Kind: cidrKindAttack, Pts: 10, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level2.netset"},
	{ID: "firehol3", Name: "FireHOL Level 3", Kind: cidrKindAttack, Pts: 6, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level3.netset"},
	{ID: "blocklistde", Name: "blocklist.de", Kind: cidrKindAttack, Pts: 10, Density: true, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/blocklist_de.ipset"},
	{ID: "greensnow", Name: "GreenSnow", Kind: cidrKindAttack, Pts: 8, Density: true, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/greensnow.ipset"},
	{ID: "cybercrime", Name: "CyberCrime C&C", Kind: cidrKindAttack, Pts: 15, Density: true, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/cybercrime.ipset"},
	{ID: "sfs7d", Name: "StopForumSpam 7d", Kind: cidrKindSpam, Pts: 0, Density: true, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/stopforumspam_7d.ipset"},
	{ID: "dshield", Name: "DShield 7d", Kind: cidrKindAttack, Pts: 0, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/dshield_7d.netset"},
	{ID: "ipsum3", Name: "IPsum >=3", Kind: cidrKindAttack, Pts: 8, URL: "https://raw.githubusercontent.com/stamparm/ipsum/master/levels/3.txt"},
	{ID: "etcompromised", Name: "ET Compromised", Kind: cidrKindAttack, Pts: 10, Density: true, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/et_compromised.ipset"},
	{ID: "ciarmy", Name: "CINS Army", Kind: cidrKindAttack, Pts: 8, Density: true, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/ciarmy.ipset"},
	{ID: "botscout", Name: "BotScout 7d", Kind: cidrKindSpam, Pts: 6, Density: true, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/botscout_7d.ipset"},
	{ID: "socksproxy", Name: "Open SOCKS Proxy", Kind: cidrKindProxy, Pts: 0, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/socks_proxy_7d.ipset"},
	{ID: "sslproxy", Name: "Open HTTPS Proxy", Kind: cidrKindProxy, Pts: 0, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/sslproxies_7d.ipset"},
	{ID: "torexits", Name: "FireHOL Tor Exits", Kind: cidrKindTor, Pts: 0, URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/tor_exits.ipset"},
	{ID: "x4bdc", Name: "X4BNet Datacenter", Kind: cidrKindDatacenter, Pts: 0, URL: "https://raw.githubusercontent.com/X4BNet/lists_vpn/main/output/datacenter/ipv4.txt"},
	{ID: "x4bvpn", Name: "X4BNet VPN", Kind: cidrKindVPN, Pts: 0, URL: "https://raw.githubusercontent.com/X4BNet/lists_vpn/main/output/vpn/ipv4.txt"},
}

type ipRange struct {
	start uint32
	end   uint32
}

type loadedCIDRList struct {
	def     cidrListDef
	ranges  []ipRange
	ipCount uint64
}

// CIDRRadarStatus 对外暴露 CIDR 内存雷达的实时加载与同步状态。
type CIDRRadarStatus struct {
	Ready       bool   `json:"ready"`
	ListCount   int    `json:"listCount"`
	TotalRanges int    `json:"totalRanges"`
	LastSyncAt  string `json:"lastSyncAt"`
}

// CIDRRadar 持有 17 份开源 IPv4 CIDR/IPSet 排序合并区间数组，支持微秒级 IP/邻居/ASN 滥用密度查询。
type CIDRRadar struct {
	mu         sync.RWMutex
	cacheDir   string
	lists      map[string]*loadedCIDRList
	lastSyncAt time.Time
	transport  http.RoundTripper
	defs       []cidrListDef
	refreshMu  sync.Mutex
}

var (
	defaultRadarMu sync.RWMutex
	defaultRadar   = NewCIDRRadar(defaultCIDRCacheDir, nil)
	engineInitOnce sync.Once
)

// NewCIDRRadar 创建一个新的 CIDR 内存雷达实例。
func NewCIDRRadar(cacheDir string, transport http.RoundTripper) *CIDRRadar {
	if strings.TrimSpace(cacheDir) == "" {
		cacheDir = defaultCIDRCacheDir
	}
	defsCopy := make([]cidrListDef, len(defaultCIDRLists))
	copy(defsCopy, defaultCIDRLists)
	return &CIDRRadar{
		cacheDir:  cacheDir,
		lists:     make(map[string]*loadedCIDRList, len(defsCopy)),
		transport: transport,
		defs:      defsCopy,
	}
}

func getDefaultRadar() *CIDRRadar {
	defaultRadarMu.RLock()
	r := defaultRadar
	defaultRadarMu.RUnlock()
	return r
}

// SetDefaultRadarForTest 替换全局默认 CIDR 雷达实例（仅用于离线单测），返回恢复函数。
func SetDefaultRadarForTest(r *CIDRRadar) func() {
	defaultRadarMu.Lock()
	old := defaultRadar
	if r != nil {
		defaultRadar = r
	}
	defaultRadarMu.Unlock()
	return func() {
		defaultRadarMu.Lock()
		defaultRadar = old
		defaultRadarMu.Unlock()
	}
}

// InitPurityEngine 非阻塞初始化 Purity v2 引擎：秒读本地 CIDR 快照，并在后台启动 24 小时定时刷新协程。
func InitPurityEngine() {
	engineInitOnce.Do(func() {
		radar := getDefaultRadar()
		loaded := radar.LoadFromDisk()
		utils.Info("Purity v2 引擎初始化完成：本地已加载 %d 份 CIDR 雷达快照", loaded)
		go func() {
			// 启动后异步补拉/刷新一次（不阻塞主服务启动），随后每 24 小时增量更新
			refreshCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			_ = radar.RefreshAll(refreshCtx)
			cancel()

			ticker := time.NewTicker(cidrRefreshInterval)
			defer ticker.Stop()
			for range ticker.C {
				ctx, c := context.WithTimeout(context.Background(), 45*time.Second)
				_ = radar.RefreshAll(ctx)
				c()
			}
		}()
	})
}

// RefreshDefaultCIDRRadar 立即触发默认 CIDR 雷达的全量刷新并返回最新状态。
func RefreshDefaultCIDRRadar(ctx context.Context) CIDRRadarStatus {
	radar := getDefaultRadar()
	_ = radar.RefreshAll(ctx)
	return radar.Status()
}

// GetCIDRRadarStatus 返回默认 CIDR 雷达当前状态。
func GetCIDRRadarStatus() CIDRRadarStatus {
	return getDefaultRadar().Status()
}

// Status 返回当前内存雷达的加载情况与最近同步时间。
func (r *CIDRRadar) Status() CIDRRadarStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()
	totalRanges := 0
	for _, l := range r.lists {
		totalRanges += len(l.ranges)
	}
	lastSync := ""
	if !r.lastSyncAt.IsZero() {
		lastSync = r.lastSyncAt.UTC().Format(time.RFC3339)
	}
	return CIDRRadarStatus{
		Ready:       len(r.lists) > 0,
		ListCount:   len(r.lists),
		TotalRanges: totalRanges,
		LastSyncAt:  lastSync,
	}
}

// LoadFromDisk 从本地快照目录秒级加载已持久化的 CIDR 列表（离线无网络依赖）。
func (r *CIDRRadar) LoadFromDisk() int {
	if r == nil || strings.TrimSpace(r.cacheDir) == "" {
		return 0
	}
	loadedCount := 0
	var newestMod time.Time
	for _, def := range r.defs {
		filePath := filepath.Join(r.cacheDir, def.ID+".txt")
		info, err := os.Stat(filePath)
		if err != nil || info.IsDir() {
			continue
		}
		f, err := os.Open(filePath)
		if err != nil {
			continue
		}
		ranges, ipCount := parseIPv4Ranges(io.LimitReader(f, cidrMaxResponseBytes))
		_ = f.Close()
		if len(ranges) == 0 {
			continue
		}
		r.mu.Lock()
		r.lists[def.ID] = &loadedCIDRList{
			def:     def,
			ranges:  ranges,
			ipCount: ipCount,
		}
		if info.ModTime().After(newestMod) {
			newestMod = info.ModTime()
		}
		r.mu.Unlock()
		loadedCount++
	}
	if !newestMod.IsZero() {
		r.mu.Lock()
		if r.lastSyncAt.IsZero() || newestMod.After(r.lastSyncAt) {
			r.lastSyncAt = newestMod.UTC()
		}
		r.mu.Unlock()
	}
	return loadedCount
}

// LoadListFromText 直接从内存文本加载指定 ID 的列表（供离线单测与自定义注入使用）。
func (r *CIDRRadar) LoadListFromText(listID string, body string) bool {
	var matched *cidrListDef
	for i := range r.defs {
		if r.defs[i].ID == listID {
			matched = &r.defs[i]
			break
		}
	}
	if matched == nil {
		return false
	}
	ranges, ipCount := parseIPv4Ranges(strings.NewReader(body))
	r.mu.Lock()
	r.lists[matched.ID] = &loadedCIDRList{
		def:     *matched,
		ranges:  ranges,
		ipCount: ipCount,
	}
	r.lastSyncAt = time.Now().UTC()
	r.mu.Unlock()
	return true
}

// RefreshAll 并发拉取 17 份开源 CIDR/IPSet 表；单源 10s 超时，失败时保留本地快照零报错。
func (r *CIDRRadar) RefreshAll(ctx context.Context) int {
	if r == nil {
		return 0
	}
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	_ = os.MkdirAll(r.cacheDir, 0o755)

	var httpClient *http.Client
	if r.transport != nil {
		httpClient = &http.Client{Transport: r.transport, Timeout: cidrFetchPerSourceTimeout}
	} else {
		httpClient = utils.NewHTTPClientWithAdapter(nil, cidrFetchPerSourceTimeout, nil)
		defer utils.CloseHTTPClient(httpClient)
	}

	sem := make(chan struct{}, 4)
	var (
		wg        sync.WaitGroup
		updatedMu sync.Mutex
		updated   int
	)
	for _, def := range r.defs {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(d cidrListDef) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			reqCtx, cancel := context.WithTimeout(ctx, cidrFetchPerSourceTimeout)
			defer cancel()

			req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, d.URL, nil)
			if err != nil {
				return
			}
			req.Header.Set("User-Agent", "SublinkPro-PurityRadar/2.0")
			resp, err := httpClient.Do(req)
			if err != nil {
				utils.Debug("CIDR 雷达拉取 %s 失败（保留本地快照）: %v", d.ID, err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				utils.Debug("CIDR 雷达拉取 %s 返回 HTTP %d（保留本地快照）", d.ID, resp.StatusCode)
				return
			}
			data, err := io.ReadAll(io.LimitReader(resp.Body, cidrMaxResponseBytes))
			if err != nil || len(data) == 0 {
				return
			}
			ranges, ipCount := parseIPv4Ranges(strings.NewReader(string(data)))
			if len(ranges) == 0 {
				return
			}

			// 原子写盘（临时文件替换）
			tmpPath := filepath.Join(r.cacheDir, d.ID+".txt.tmp")
			dstPath := filepath.Join(r.cacheDir, d.ID+".txt")
			if writeErr := os.WriteFile(tmpPath, data, 0o600); writeErr == nil {
				_ = os.Rename(tmpPath, dstPath)
			}

			r.mu.Lock()
			r.lists[d.ID] = &loadedCIDRList{
				def:     d,
				ranges:  ranges,
				ipCount: ipCount,
			}
			r.lastSyncAt = time.Now().UTC()
			r.mu.Unlock()

			updatedMu.Lock()
			updated++
			updatedMu.Unlock()
		}(def)
	}
	wg.Wait()
	if updated > 0 {
		utils.Info("CIDR 内存雷达同步完成：本次更新 %d/%d 份列表", updated, len(r.defs))
	}
	return updated
}

// LookupIP 对单个 IPv4 执行微秒级内存二分查询：返回命中列表、X4BNet 机房/VPN 判定及同 /24 邻居上榜数。
func (r *CIDRRadar) LookupIP(ipStr string) *models.PurityCIDRInput {
	if r == nil {
		return nil
	}
	val, ok := parseIPv4Uint32(ipStr)
	if !ok {
		return nil
	}

	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.lists) == 0 {
		return nil
	}

	out := &models.PurityCIDRInput{
		LoadedLists: len(r.lists),
		Hits:        make([]string, 0),
	}
	blockStart := val & 0xFFFFFF00
	blockEnd := blockStart | 0xFF
	neighborSet := make(map[uint32]struct{})

	for _, list := range r.lists {
		hit := containsIPv4(list.ranges, val)
		// report.CIDRHits 仅记录真正的威胁/代理/Tor/VPN 列表，严禁将 X4BNet Datacenter 机房网段分类表塞入黑名单命中！
		if hit && list.def.Kind != cidrKindDatacenter {
			out.Hits = append(out.Hits, list.def.Name)
		}
		switch list.def.Kind {
		case cidrKindDatacenter:
			v := hit
			out.X4BDatacenter = &v
		case cidrKindVPN:
			v := hit
			out.X4BVPN = &v
		case cidrKindProxy:
			if hit {
				out.PublicProxyHit = true
			}
		case cidrKindTor:
			if hit {
				out.TorExitHit = true
			}
		case cidrKindAttack, cidrKindSpam:
			if hit && list.def.Pts > 0 {
				out.ThreatListHits++
				if list.def.Pts > out.WorstThreatPenalty {
					out.WorstThreatPenalty = list.def.Pts
				}
			}
		}

		// 地址级威胁表同步统计同 /24 邻居与整段上榜
		if list.def.Kind == cidrKindAttack || list.def.Kind == cidrKindSpam || list.def.Kind == cidrKindProxy {
			if list.def.Density {
				out.LoadedAddressLists++
			}
			collectBlockNeighbors(list.ranges, blockStart, blockEnd, val, &out.Whole24Listed, neighborSet)
		}
	}
	out.NeighborsIn24 = len(neighborSet)
	sort.Strings(out.Hits)
	return out
}

// ComputePrefixesAbuseDensity 双指针计算给定 IPv4 宣告前缀列表在 7 份地址级威胁表中的相对全网滥用密度。
func (r *CIDRRadar) ComputePrefixesAbuseDensity(prefixes []string) (per10k float64, multiplier float64, totalSpace uint64) {
	if r == nil || len(prefixes) == 0 {
		return 0, 0, 0
	}
	space := parseAndMergePrefixList(prefixes)
	if len(space) == 0 {
		return 0, 0, 0
	}
	for _, seg := range space {
		totalSpace += uint64(seg.end) - uint64(seg.start) + 1
	}
	if totalSpace == 0 {
		return 0, 0, 0
	}

	r.mu.RLock()
	defer r.mu.RUnlock()

	var (
		listed uint64
		global uint64
	)
	for _, list := range r.lists {
		if !list.def.Density || len(list.ranges) == 0 {
			continue
		}
		listed += overlapIPv4Count(list.ranges, space)
		global += list.ipCount
	}
	if global == 0 {
		return 0, 0, totalSpace
	}

	per10k = float64(listed) / float64(totalSpace) * 10000.0
	baseline := float64(global) / routedIPv4Baseline * 10000.0
	if baseline <= 0 {
		return per10k, 0, totalSpace
	}
	multiplier = per10k / baseline
	return per10k, multiplier, totalSpace
}

// ---------- IPv4 CIDR 解析、合并与双指针区间算法 ----------

func parseIPv4Uint32(raw string) (uint32, bool) {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return 0, false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return 0, false
	}
	return binary.BigEndian.Uint32(ip4), true
}

func parseIPv4CIDR(entry string) (ipRange, bool) {
	entry = strings.TrimSpace(entry)
	if entry == "" || strings.HasPrefix(entry, "#") || strings.HasPrefix(entry, ";") {
		return ipRange{}, false
	}
	// 兼容 IPsum 格式 "1.2.3.4\t5" 或带行尾注释
	if fields := strings.Fields(entry); len(fields) > 0 {
		entry = fields[0]
	}
	addrStr := entry
	maskLen := 32
	if idx := strings.IndexByte(entry, '/'); idx >= 0 {
		addrStr = entry[:idx]
		n, err := strconv.Atoi(entry[idx+1:])
		if err != nil || n < 0 || n > 32 {
			return ipRange{}, false
		}
		maskLen = n
	}
	val, ok := parseIPv4Uint32(addrStr)
	if !ok {
		return ipRange{}, false
	}
	if maskLen == 0 {
		return ipRange{start: 0, end: 0xFFFFFFFF}, true
	}
	mask := uint32(0xFFFFFFFF) << uint(32-maskLen)
	start := val & mask
	end := start | ^mask
	return ipRange{start: start, end: end}, true
}

func parseIPv4Ranges(reader io.Reader) ([]ipRange, uint64) {
	raw := make([]ipRange, 0, 1024)
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		if rng, ok := parseIPv4CIDR(scanner.Text()); ok {
			raw = append(raw, rng)
		}
	}
	merged := mergeIPv4Ranges(raw)
	var total uint64
	for _, seg := range merged {
		total += uint64(seg.end) - uint64(seg.start) + 1
	}
	return merged, total
}

func parseAndMergePrefixList(prefixes []string) []ipRange {
	raw := make([]ipRange, 0, len(prefixes))
	for _, p := range prefixes {
		if rng, ok := parseIPv4CIDR(p); ok {
			raw = append(raw, rng)
		}
	}
	return mergeIPv4Ranges(raw)
}

func mergeIPv4Ranges(raw []ipRange) []ipRange {
	if len(raw) == 0 {
		return nil
	}
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].start != raw[j].start {
			return raw[i].start < raw[j].start
		}
		return raw[i].end < raw[j].end
	})
	merged := make([]ipRange, 0, len(raw))
	cur := raw[0]
	for i := 1; i < len(raw); i++ {
		next := raw[i]
		// 注意 uint32 溢出保护：cur.end == 0xFFFFFFFF 时直接覆盖
		if cur.end == 0xFFFFFFFF || next.start <= cur.end+1 {
			if next.end > cur.end {
				cur.end = next.end
			}
		} else {
			merged = append(merged, cur)
			cur = next
		}
	}
	merged = append(merged, cur)
	return merged
}

func containsIPv4(merged []ipRange, target uint32) bool {
	if len(merged) == 0 {
		return false
	}
	idx := sort.Search(len(merged), func(i int) bool {
		return merged[i].start > target
	}) - 1
	return idx >= 0 && target <= merged[idx].end
}

func collectBlockNeighbors(merged []ipRange, blockStart, blockEnd, self uint32, whole *bool, out map[uint32]struct{}) {
	if len(merged) == 0 {
		return
	}
	idx := sort.Search(len(merged), func(i int) bool {
		return merged[i].end >= blockStart
	})
	for i := idx; i < len(merged) && merged[i].start <= blockEnd; i++ {
		seg := merged[i]
		if seg.start <= blockStart && seg.end >= blockEnd {
			*whole = true
			continue
		}
		lo := seg.start
		if lo < blockStart {
			lo = blockStart
		}
		hi := seg.end
		if hi > blockEnd {
			hi = blockEnd
		}
		for addr := lo; ; addr++ {
			if addr != self {
				out[addr] = struct{}{}
			}
			if addr == hi {
				break
			}
		}
	}
}

func overlapIPv4Count(a, b []ipRange) uint64 {
	var total uint64
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i].end < b[j].start {
			i++
			continue
		}
		if b[j].end < a[i].start {
			j++
			continue
		}
		lo := a[i].start
		if b[j].start > lo {
			lo = b[j].start
		}
		hi := a[i].end
		if b[j].end < hi {
			hi = b[j].end
		}
		if hi >= lo {
			total += uint64(hi) - uint64(lo) + 1
		}
		if a[i].end < b[j].end {
			i++
		} else {
			j++
		}
	}
	return total
}

func formatCIDRRange(r ipRange) string {
	var a, b [4]byte
	binary.BigEndian.PutUint32(a[:], r.start)
	binary.BigEndian.PutUint32(b[:], r.end)
	return fmt.Sprintf("%s-%s", net.IP(a[:]).String(), net.IP(b[:]).String())
}
