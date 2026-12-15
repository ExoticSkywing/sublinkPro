package purity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sublink/internal/testutil"
	"sublink/models"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/metacubex/mihomo/constant"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func factorKeys(factors []models.PurityFactor) map[string]models.PurityFactor {
	out := make(map[string]models.PurityFactor, len(factors))
	for _, f := range factors {
		out[f.Key] = f
	}
	return out
}

func TestOVH1671142081NoA15SelfPoisoningAndV2Scoring(t *testing.T) {
	setupPurityServiceTestDB(t)
	ResetASNCacheForTest()
	ResetV2SourceCacheForTest()

	// 构造离线内存 CIDR 雷达（命中 X4BNet Datacenter + 高密度威胁表使 AS16276 触发 >15x ASN 滥用密度）
	radar := NewCIDRRadar(t.TempDir(), nil)
	radar.LoadListFromText("x4bdc", "167.114.0.0/16\n")
	radar.LoadListFromText("x4bvpn", "198.51.100.0/24\n")
	// 4 份地址级威胁表：在 167.114.20.0/24 内无邻居（测试 +2 邻居干净），但在 AS16276 的 /22 空间内命中 2 个地址，
	// 使得每万 IP 上榜数远超全网平均 15x！
	radar.LoadListFromText("blocklistde", "167.114.21.10\n167.114.21.11\n")
	radar.LoadListFromText("greensnow", "167.114.21.12\n")
	radar.LoadListFromText("cybercrime", "167.114.22.10\n")
	radar.LoadListFromText("ciarmy", "167.114.22.11\n")
	t.Cleanup(SetDefaultRadarForTest(radar))

	mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		host := strings.ToLower(r.URL.Host)
		path := r.URL.Path
		switch {
		case strings.Contains(host, "ipquery.io"):
			return jsonResponse(http.StatusOK, `{
				"ip":"167.114.20.81",
				"location":{"country_code":"CA"},
				"isp":{"asn":"AS16276","org":"OVH SAS","isp":"OVH Hosting"},
				"risk":{"is_mobile":false,"is_vpn":false,"is_tor":false,"is_proxy":false,"is_datacenter":true,"risk_score":0}
			}`), nil
		case strings.Contains(host, "proxycheck.io"):
			return jsonResponse(http.StatusOK, `{
				"status":"ok",
				"167.114.20.81":{"proxy":"no","type":"Hosting","risk":33,"provider":"OVH SAS","isocode":"CA","asn":"AS16276","devices":{"address":1,"subnet":12}}
			}`), nil
		case strings.Contains(host, "api.ipapi.is"):
			return jsonResponse(http.StatusOK, `{
				"ip":"167.114.20.81",
				"is_datacenter":true,"is_proxy":false,"is_vpn":false,"is_tor":false,"is_abuser":false,
				"company":{"name":"OVH SAS","type":"hosting","abuser_score":"0.0061 (Elevated)"},
				"asn":{"asn":16276,"org":"OVH SAS","type":"hosting"},
				"location":{"country_code":"CA"}
			}`), nil
		case strings.Contains(host, "blackbox.ipinfo.app"):
			return jsonResponse(http.StatusOK, `{
				"ip":"167.114.20.81","classification":"hosting",
				"asn":{"number":16276,"name":"OVH SAS"},
				"signals":{"hosting":true,"cloud":true,"proxy":false,"tor":false,"vpnasn":false,"mobileasn":false}
			}`), nil
		case strings.Contains(host, "iplocate.io"):
			return jsonResponse(http.StatusOK, `{
				"ip":"167.114.20.81","country_code":"CA",
				"asn":{"asn":"AS16276","name":"OVH SAS","type":"hosting"},
				"company":{"name":"OVH SAS","type":"hosting"},
				"privacy":{"is_vpn":false,"is_proxy":true,"is_tor":false,"is_hosting":true,"is_abuser":false}
			}`), nil
		case strings.Contains(host, "ip-api.com"):
			return jsonResponse(http.StatusOK, `{
				"status":"success","query":"167.114.20.81","countryCode":"CA",
				"as":"AS16276 OVH SAS","org":"OVH Hosting","isp":"OVH SAS",
				"reverse":"vps-167-114-20-81.ovh.net","mobile":false,"proxy":false,"hosting":true
			}`), nil
		case strings.Contains(host, "stat.ripe.net"):
			return jsonResponse(http.StatusOK, `{"data":{"located_resources":[{"location":"CA","resource":"167.114.0.0/16"}]}}`), nil
		case strings.Contains(host, "rdap.org"):
			return jsonResponse(http.StatusOK, `{"country":"CA","name":"OVH-NET"}`), nil
		case strings.Contains(host, "ipwho.is"):
			return jsonResponse(http.StatusOK, `{"success":true,"country_code":"SG","connection":{"asn":16276,"org":"OVH SAS"}}`), nil
		case strings.Contains(host, "api.ip.sb"):
			return jsonResponse(http.StatusOK, `{"country_code":"CA","asn":16276,"isp":"OVH SAS"}`), nil
		case strings.Contains(host, "get.geojs.io"):
			return jsonResponse(http.StatusOK, `{"country_code":"CA","asn":16276,"organization_name":"OVH SAS"}`), nil
		case strings.Contains(host, "internetdb.shodan.io"):
			return jsonResponse(http.StatusNotFound, `{"detail":"No information available"}`), nil
		case strings.Contains(host, "ip.guide") && strings.Contains(path, "/AS16276"):
			return jsonResponse(http.StatusOK, `{"name":"OVH","organization":"OVH SAS","routes":{"v4":["167.114.20.0/22"]}}`), nil
		case strings.Contains(host, "cloudflare-dns.com") || strings.Contains(host, "dns.google"):
			return jsonResponse(http.StatusOK, `{"Status":3}`), nil
		default:
			return jsonResponse(http.StatusNotFound, `{}`), nil
		}
	})

	t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
		DirectTransport: mockTransport,
		V2Transport:     mockTransport,
	})))
	// 模拟无代理可达（IPPure 彻底缺失，复现线上魔戒节点场景！）
	t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
		return nil, errors.New("proxy unavailable")
	}))

	// 1. 插入被旧算法污染过的 A·15 节点（FraudScore=15, IsBroadcast=false）
	node := &models.Node{
		Name:          "魔戒-加拿大01",
		LinkName:      "魔戒-加拿大01",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@167.114.20.81:8388#ovh",
		LandingIP:     "167.114.20.81",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    15,
		PurityScore:   15,
		PurityTier:    models.PurityTierA,
		IsResidential: false,
		IsBroadcast:   false,
	}
	if err := node.Add(); err != nil {
		t.Fatalf("add node: %v", err)
	}

	// 2. 强制按节点体检（缺 IPPure，绝不能用 node.FraudScore=15 反向伪造 IPPure！）
	resp1, err := InspectNodePurity(context.Background(), node.ID, false, true)
	if err != nil {
		t.Fatalf("InspectNodePurity failed: %v", err)
	}
	rep := resp1.Report
	if rep.Version != 2 {
		t.Fatalf("report.Version = %d, want 2", rep.Version)
	}
	if rep.IPPure != nil {
		t.Fatalf("must NEVER fabricate IPPure from node.FraudScore, got %+v", rep.IPPure)
	}
	if rep.Score < 38 || rep.Score+rep.CleanScore != 100 {
		t.Fatalf("OVH 167.114.20.81 score=%d cleanScore=%d, want score >= 38 and score+cleanScore==100", rep.Score, rep.CleanScore)
	}
	if rep.Tier != models.PurityTierB && rep.Tier != models.PurityTierC {
		t.Fatalf("OVH 167.114.20.81 tier=%q (score=%d), must be B or C (NEVER A/S!)", rep.Tier, rep.Score)
	}
	if rep.IsResidential || rep.NetworkType != "datacenter" {
		t.Fatalf("expected datacenter non-residential, got res=%v netType=%q", rep.IsResidential, rep.NetworkType)
	}
	if rep.HostingVotes.Hit < 5 || rep.HostingVotes.Total < 5 {
		t.Fatalf("expected strong multi-source hosting votes, got %+v", rep.HostingVotes)
	}
	fk := factorKeys(rep.Factors)
	for _, wantKey := range []string{"hosting", "asn_abuse", "fraud_risk"} {
		if _, ok := fk[wantKey]; !ok {
			t.Fatalf("missing required factor %q in %+v", wantKey, rep.Factors)
		}
	}
	if _, ok := fk["clean_neighbors"]; !ok {
		t.Fatalf("expected +2 clean_neighbors bonus factor, got %+v", rep.Factors)
	}
	if rep.GeoConsistency == nil || rep.GeoConsistency.PrimaryCountry != "CA" || rep.GeoConsistency.RegCountry != "CA" || len(rep.GeoConsistency.Breakdown) < 2 {
		t.Fatalf("unexpected geoConsistency: %+v", rep.GeoConsistency)
	}
	if rep.ASNProfile == nil || rep.ASNProfile.ASN != "AS16276" || rep.ASNProfile.AbuseMultiplier < 15 {
		t.Fatalf("unexpected asnProfile: %+v", rep.ASNProfile)
	}

	// 3. 二次缓存复用（force=false）与强制重测（force=true）：绝不反向伪造 ippure，分数稳定不漂移回 A·15！
	resp2, err := InspectNodePurity(context.Background(), node.ID, false, false)
	if err != nil {
		t.Fatalf("cached InspectNodePurity failed: %v", err)
	}
	if !resp2.Report.FromCache || resp2.Report.IPPure != nil || resp2.Report.Score != rep.Score || resp2.Report.Tier != rep.Tier {
		t.Fatalf("cached re-read drifted or fabricated IPPure: %+v", resp2.Report)
	}

	// 核实持久化缓存 JSON 内无 "ippure" 伪造字段
	cachedRow, err := models.GetValidLandingIPPurityCache("167.114.20.81", models.DefaultLandingIPPurityCacheTTL)
	if err != nil || cachedRow == nil {
		t.Fatalf("expected cached row, got %+v err=%v", cachedRow, err)
	}
	if strings.Contains(cachedRow.ReportJSON, `"ippure"`) {
		t.Fatalf("cached ReportJSON must NOT contain fabricated ippure: %s", cachedRow.ReportJSON)
	}

	// 4. 最小双源场景专项回归（仅 ipquery=0 + ProxyCheck=33 Hosting + AS16276 高滥用密度，无 IPPure）
	minimal := FusePurityReport(PurityInput{
		IP:            "167.114.20.81",
		HasIPQuery:    true,
		IPQuery:       IPQueryDetail{RiskScore: 0, IsDatacenter: true, ASN: "AS16276", Org: "OVH SAS"},
		HasProxyCheck: true,
		ProxyCheck:    ProxyCheckDetail{Risk: 33, IsProxy: false, Type: "Hosting", Provider: "OVH SAS"},
		ASN: &models.PurityASNInput{
			ASN:             "AS16276",
			Name:            "OVH SAS",
			Type:            "hosting",
			KnownHosting:    true,
			AbusePer10k:     45.0,
			AbuseMultiplier: 16.5,
		},
		CheckedAt: time.Now().UTC(),
	})
	if minimal.Score < 34 || minimal.Tier == models.PurityTierA || minimal.Tier == models.PurityTierS {
		t.Fatalf("minimal OVH 167.114.20.81 regression failed: score=%d tier=%q factors=%+v", minimal.Score, minimal.Tier, minimal.Factors)
	}
	minFK := factorKeys(minimal.Factors)
	for _, wantKey := range []string{"hosting", "asn_abuse", "fraud_risk"} {
		if _, ok := minFK[wantKey]; !ok {
			t.Fatalf("minimal OVH missing factor %q in %+v", wantKey, minimal.Factors)
		}
	}
}

func TestCIDRRadarLookupNeighborsAndAbuseDensity(t *testing.T) {
	cacheDir := t.TempDir()
	radar := NewCIDRRadar(cacheDir, nil)

	radar.LoadListFromText("firehol1", "# comment\n198.51.100.0/24\n")
	radar.LoadListFromText("blocklistde", "203.0.113.10\n203.0.113.11\n203.0.113.12\n")
	radar.LoadListFromText("greensnow", "203.0.113.12\n203.0.113.99\n")
	radar.LoadListFromText("cybercrime", "192.0.2.5\n")
	radar.LoadListFromText("ciarmy", "192.0.2.6\n")
	radar.LoadListFromText("x4bdc", "203.0.113.0/24\n")
	radar.LoadListFromText("x4bvpn", "198.51.100.55\n")
	radar.LoadListFromText("torexits", "198.51.100.77\n")

	status := radar.Status()
	if !status.Ready || status.ListCount != 8 || status.TotalRanges < 8 {
		t.Fatalf("unexpected radar status: %+v", status)
	}

	// 同 /24 邻居去重统计（203.0.113.20 自身不在威胁表，但同 /24 有 .10 .11 .12 .99 共 4 个唯一邻居）；
	// 同时验证 X4BNet Datacenter 绝不混入 res.Hits 黑名单列表！
	res := radar.LookupIP("203.0.113.20")
	if res == nil || res.NeighborsIn24 != 4 || res.ThreatListHits != 0 || res.X4BDatacenter == nil || !*res.X4BDatacenter || len(res.Hits) != 0 {
		t.Fatalf("unexpected LookupIP(203.0.113.20): %+v", res)
	}

	// 整段 /24 上榜 + Tor 出口命中
	torRes := radar.LookupIP("198.51.100.77")
	if torRes == nil || !torRes.Whole24Listed || !torRes.TorExitHit || torRes.ThreatListHits != 1 || torRes.WorstThreatPenalty != 15 {
		t.Fatalf("unexpected LookupIP(198.51.100.77): %+v", torRes)
	}

	// 干净网段（4 张地址级表均已加载，0 邻居）
	cleanRes := radar.LookupIP("8.8.8.8")
	if cleanRes == nil || cleanRes.LoadedAddressLists != 4 || cleanRes.NeighborsIn24 != 0 || cleanRes.Whole24Listed {
		t.Fatalf("unexpected LookupIP(8.8.8.8): %+v", cleanRes)
	}

	// ASN 滥用密度双指针计算：203.0.113.0/24（256 IP）在 4 张密度表中累计交集 3+2=5（blocklistde 3 + greensnow 2）
	per10k, mult, space := radar.ComputePrefixesAbuseDensity([]string{"203.0.113.0/24"})
	if space != 256 || per10k <= 100 || mult <= 100 {
		t.Fatalf("unexpected ComputePrefixesAbuseDensity: per10k=%.2f mult=%.2f space=%d", per10k, mult, space)
	}

	// 测试 RefreshAll 离线快照落盘 + LoadFromDisk 恢复
	mockGitHub := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "datacenter/ipv4.txt") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("167.114.0.0/16\n")),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	r2 := NewCIDRRadar(cacheDir, mockGitHub)
	if updated := r2.RefreshAll(context.Background()); updated != 1 {
		t.Fatalf("RefreshAll updated = %d, want 1", updated)
	}
	r3 := NewCIDRRadar(cacheDir, nil)
	if loaded := r3.LoadFromDisk(); loaded != 1 {
		t.Fatalf("LoadFromDisk = %d, want 1", loaded)
	}
	if hit := r3.LookupIP("167.114.20.81"); hit == nil || hit.X4BDatacenter == nil || !*hit.X4BDatacenter {
		t.Fatalf("reloaded snapshot should hit X4BNet Datacenter, got %+v", hit)
	}
}

func TestQueryDNSBLConcurrentOverMockDoH(t *testing.T) {
	var spfblQueried atomic.Int32
	mockDoH := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		qname := strings.ToLower(r.URL.Query().Get("name"))
		switch {
		case strings.HasSuffix(qname, ".dnsbl.spfbl.net"):
			spfblQueried.Add(1)
			return jsonResponse(http.StatusOK, `{"Status":0,"Answer":[{"type":1,"data":"127.0.0.3"}]}`), nil
		case strings.HasSuffix(qname, ".bl.blocklist.de"):
			return jsonResponse(http.StatusOK, `{"Status":0,"Answer":[{"type":1,"data":"127.0.0.2"}]}`), nil
		case strings.HasSuffix(qname, ".dnsbl.dronebl.org"):
			return jsonResponse(http.StatusOK, `{"Status":0,"Answer":[{"type":1,"data":"127.0.0.14"}]}`), nil
		case strings.HasSuffix(qname, ".bl.spamcop.net"):
			// 127.255.255.254 拒绝标记，绝不计为命中
			return jsonResponse(http.StatusOK, `{"Status":0,"Answer":[{"type":1,"data":"127.255.255.254"}]}`), nil
		case strings.HasSuffix(qname, ".b.barracudacentral.org"):
			// 127.0.0.255 公共解析器拒绝码，严禁计为命中
			return jsonResponse(http.StatusOK, `{"Status":0,"Answer":[{"type":1,"data":"127.0.0.255"}]}`), nil
		case strings.HasSuffix(qname, ".dnsbl.sorbs.net"):
			// 127.0.0.254 越界拒绝码，严禁计为命中
			return jsonResponse(http.StatusOK, `{"Status":0,"Answer":[{"type":1,"data":"127.0.0.254"}]}`), nil
		case strings.HasSuffix(qname, ".tor.dan.me.uk"):
			return jsonResponse(http.StatusOK, `{"Status":0,"Answer":[{"type":1,"data":"127.0.0.100"}]}`), nil
		default:
			return jsonResponse(http.StatusOK, `{"Status":3}`), nil
		}
	})

	c := NewClient(ClientConfig{V2Transport: mockDoH})
	res := c.QueryDNSBL(context.Background(), "203.0.113.55")
	if spfblQueried.Load() != 0 {
		t.Fatalf("dnsbl.spfbl.net must be removed from defaultDNSBLZones, got %d queries", spfblQueried.Load())
	}
	if res == nil || res.Checked != len(defaultDNSBLZones) {
		t.Fatalf("QueryDNSBL checked=%+v, want %d", res, len(defaultDNSBLZones))
	}
	if res.AbuseHits != 2 || res.MailHits != 0 || !res.ProxyCodeHit || !res.TorHit || len(res.Hits) != 3 {
		t.Fatalf("unexpected DNSBL hits: %+v", res)
	}
}

func TestPuritySettingsAndOptionalKeyHotPlug(t *testing.T) {
	setupPurityServiceTestDB(t)
	ResetV2SourceCacheForTest()

	var paidCalls atomic.Int32
	mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		host := strings.ToLower(r.URL.Host)
		switch {
		case strings.Contains(host, "abuseipdb.com"):
			paidCalls.Add(1)
			if r.Header.Get("Key") != "ab-key-123456" {
				return jsonResponse(http.StatusUnauthorized, `{"errors":[{"detail":"invalid"}]}`), nil
			}
			return jsonResponse(http.StatusOK, `{"data":{"countryCode":"US","usageType":"Data Center/Web Hosting/Transit","isp":"Google LLC","abuseConfidenceScore":0,"totalReports":0,"isTor":false}}`), nil
		case strings.Contains(host, "ipinfo.io"):
			paidCalls.Add(1)
			return jsonResponse(http.StatusOK, `{"ip":"8.8.8.8","country":"US","org":"AS15169 Google LLC","company":{"name":"Google LLC","type":"hosting"}}`), nil
		case strings.Contains(host, "proxycheck.io"):
			return jsonResponse(http.StatusOK, `{"status":"ok","8.8.8.8":{"proxy":"no","type":"Business","risk":0,"provider":"Google","isocode":"US"}}`), nil
		default:
			return jsonResponse(http.StatusNotFound, `{}`), nil
		}
	})
	t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
		DirectTransport: mockTransport,
		V2Transport:     mockTransport,
	})))

	// 1. 默认全部未配置：activeKeyCount == 0，FetchV2Observations 绝不请求需要 Key 的源
	st0 := GetPuritySettingsStatus()
	if st0.EngineVersion != 2 || st0.ActiveKeyCount != 0 || len(st0.Providers) != 6 {
		t.Fatalf("unexpected initial settings status: %+v", st0)
	}
	obs0 := getDefaultClient().FetchV2Observations(context.Background(), "8.8.8.8", true)
	if paidCalls.Load() != 0 {
		t.Fatalf("unconfigured optional providers must trigger 0 HTTP calls, got %d", paidCalls.Load())
	}
	skippedOptional := 0
	for _, o := range obs0 {
		if o.ID == "abuseipdb" && o.Status == "skipped" {
			skippedOptional++
		}
	}
	if skippedOptional != 1 {
		t.Fatalf("expected unconfigured abuseipdb to appear as skipped, got %+v", obs0)
	}

	// 2. 热保存 AbuseIPDB + ProxyCheck 密钥（双向兼容 proxycheck_api_key）
	st1, err := SavePuritySettings(map[string]string{
		"abuseipdb":  "ab-key-123456",
		"proxycheck": "pc-key-abcdef",
	})
	if err != nil || st1.ActiveKeyCount != 2 {
		t.Fatalf("SavePuritySettings failed: st=%+v err=%v", st1, err)
	}
	legacyVal, err := models.GetSetting("proxycheck_api_key")
	if err != nil || legacyVal != "pc-key-abcdef" {
		t.Fatalf("proxycheck_api_key bidirectional sync failed: %q err=%v", legacyVal, err)
	}

	// 3. __KEEP__ 保留已有密钥、空串清空禁用
	st2, err := SavePuritySettings(map[string]string{
		"abuseipdb":  PuritySettingsKeepSentinel,
		"proxycheck": "",
	})
	if err != nil || st2.ActiveKeyCount != 1 {
		t.Fatalf("SavePuritySettings keep/clear failed: st=%+v err=%v", st2, err)
	}
	if legacyAfter, _ := models.GetSetting("proxycheck_api_key"); legacyAfter != "" {
		t.Fatalf("clearing proxycheck should also clear proxycheck_api_key, got %q", legacyAfter)
	}

	// 4. TestPurityProviderKey 实测 8.8.8.8（支持传入 __KEEP__ 使用已存密钥）
	testRes := TestPurityProviderKey(context.Background(), "abuseipdb", PuritySettingsKeepSentinel)
	if !testRes.Valid || testRes.Provider != "abuseipdb" || !strings.Contains(testRes.Summary, "8.8.8.8") {
		t.Fatalf("TestPurityProviderKey failed: %+v", testRes)
	}

	// 5. 配置后 FetchV2Observations 立即热生效调用 AbuseIPDB
	beforeCalls := paidCalls.Load()
	obs1 := getDefaultClient().FetchV2Observations(context.Background(), "8.8.8.8", true)
	if paidCalls.Load() <= beforeCalls {
		t.Fatalf("expected configured abuseipdb to be queried")
	}
	foundAbuseOK := false
	for _, o := range obs1 {
		if o.ID == "abuseipdb" && o.Status == "ok" && o.Country == "US" {
			foundAbuseOK = true
		}
	}
	if !foundAbuseOK {
		t.Fatalf("expected abuseipdb ok observation, got %+v", obs1)
	}
	// 确认序列化后的 PurityReport JSON 字段完整
	b, _ := json.Marshal(FusePurityReport(PurityInput{IP: "8.8.8.8", Observations: obs1}))
	if !strings.Contains(string(b), `"version":2`) || !strings.Contains(string(b), `"cleanScore"`) {
		t.Fatalf("unexpected v2 report json: %s", string(b))
	}
}

func TestHiNetResidentialMinorityHostingNoiseAndIPApiIsStringFields(t *testing.T) {
	// 1. ipapi.is 真实线网返回字符串型 company 与 asn 时必须正常解析而非 unmarshal 失败跳过
	mockRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(strings.ToLower(r.URL.Host), "api.ipapi.is") {
			return jsonResponse(http.StatusOK, `{
				"ip":"211.20.18.215",
				"is_datacenter":false,"is_proxy":false,"is_vpn":false,"is_tor":false,"is_abuser":false,
				"company":"Chunghwa Telecom Co., Ltd.",
				"asn":"AS3462",
				"location":{"country_code":"TW"}
			}`), nil
		}
		return jsonResponse(http.StatusNotFound, `{}`), nil
	})
	c := NewClient(ClientConfig{V2Transport: mockRT})
	httpClient, cleanup := c.newV2HTTPClient(2 * time.Second)
	defer cleanup()
	obs, err := c.fetchIPApiIs(context.Background(), httpClient, "211.20.18.215")
	if err != nil || obs.Status != "ok" || obs.ASN != "AS3462" || obs.Org != "Chunghwa Telecom Co., Ltd." || obs.Country != "TW" {
		t.Fatalf("fetchIPApiIs string company/asn failed: obs=%+v err=%v", obs, err)
	}

	// 2. 真实台湾 HiNet 家宽 211.20.18.215（AS3462 ISP + IPPure=5 家宽 + TW×4 + RIR=TW）即使被 1 个弱源误报 hosting（1/3），
	// 也绝不能被硬封顶压到 B·34 误杀出 S/A 档！
	bTrue := true
	bFalse := false
	rep := FusePurityReport(PurityInput{
		IP:            "211.20.18.215",
		HasIPPure:     true,
		IPPure:        IPPureDetail{FraudScore: 5, IsResidential: true, IsBroadcast: false},
		HasIPQuery:    true,
		IPQuery:       IPQueryDetail{RiskScore: 6, IsDatacenter: false, Country: "TW", ASN: "AS3462", Org: "HINET"},
		HasProxyCheck: true,
		ProxyCheck:    ProxyCheckDetail{Risk: 4, IsProxy: false, Type: "Residential", Provider: "Chunghwa Telecom", Country: "TW", ASN: "AS3462"},
		Observations: []models.PurityProviderObservation{
			{ID: "blackbox", Label: "Blackbox v3", Status: "ok", Weight: 0.5, IsDatacenter: &bTrue, NetType: "datacenter"},
			{ID: "riperir", Label: "RIPEstat RIR", Status: "ok", RegCountry: "TW", RegWeight: 0.9},
			{ID: "ipsb", Label: "IP.SB", Status: "ok", GeoFamily: "maxmind", GeoVote: true, Country: "TW"},
			{ID: "ipwhois", Label: "ipwho.is", Status: "ok", GeoFamily: "ipwhois", GeoVote: true, Country: "TW"},
			{ID: "ipapiis", Label: "ipapi.is", Status: "ok", Weight: 0.9, IsDatacenter: &bFalse, GeoFamily: "ipapiis", GeoVote: true, Country: "TW"},
		},
		ASN: &models.PurityASNInput{
			ASN:      "AS3462",
			Name:     "Data Communication Business Group (HiNet)",
			Type:     "isp",
			KnownISP: true,
		},
		CheckedAt: time.Now().UTC(),
	})
	if !rep.IsResidential || !rep.IsNative || rep.Tier != models.PurityTierS || rep.Score > 15 {
		t.Fatalf("real HiNet residential with 1/4 minority hosting noise should stay S (<=15), got res=%v native=%v tier=%q score=%d factors=%+v",
			rep.IsResidential, rep.IsNative, rep.Tier, rep.Score, rep.Factors)
	}
}

func TestPurityV21BenchmarksDO1386816149AndOVH1671142081(t *testing.T) {
	t.Run("138.68.16.149 clean native DigitalOcean AS14061 gets B good 72..82 cleanScore and proxy fallback for ipapi.is", func(t *testing.T) {
		setupPurityServiceTestDB(t)
		ResetASNCacheForTest()
		ResetV2SourceCacheForTest()

		radar := NewCIDRRadar(t.TempDir(), nil)
		radar.LoadListFromText("x4bdc", "138.68.0.0/16\n")
		radar.LoadListFromText("x4bvpn", "198.51.100.0/24\n")
		// 同 /24 (138.68.16.0/24) 0 邻居，但同 ASN 其他子网有多条攻击记录（高 ASN 滥用密度触发干净 /24 缓冲）
		radar.LoadListFromText("blocklistde", "138.68.17.10\n138.68.17.11\n")
		radar.LoadListFromText("greensnow", "138.68.17.12\n")
		radar.LoadListFromText("cybercrime", "138.68.18.10\n")
		radar.LoadListFromText("ciarmy", "138.68.18.11\n")
		t.Cleanup(SetDefaultRadarForTest(radar))

		const scamHTML = `<html><body>
			<pre>{"ip":"138.68.16.149","score":"46","risk":"medium"}</pre>
			<div class="score">Fraud Score: 46</div>
			<table>
				<tr><th>Firehol</th><td>No</td></tr>
				<tr><th>IP2ProxyLite</th><td>No</td></tr>
				<tr><th>IPsum</th><td>No</td></tr>
				<tr><th>Spamhaus</th><td>No</td></tr>
				<tr><th>X4Bnet Spambot</th><td>No</td></tr>
				<tr><th>Anonymizing VPN</th><td>No</td></tr>
				<tr><th>Tor Exit Node</th><td>No</td></tr>
				<tr><th>Server</th><td>Yes</td></tr>
				<tr><th>Public Proxy</th><td>No</td></tr>
				<tr><th>Web Proxy</th><td>No</td></tr>
				<tr><th>Search Engine Robot</th><td>No</td></tr>
			</table>
		</body></html>`

		var ipApiIsProxyFallbackHits atomic.Int32
		proxyTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			switch {
			case strings.Contains(host, "ippure.com"):
				return jsonResponse(http.StatusOK, `{"ip":"138.68.16.149","isBroadcast":false,"isResidential":false,"fraudScore":36}`), nil
			case strings.Contains(host, "ipquery.io"):
				return jsonResponse(http.StatusOK, `{
					"ip":"138.68.16.149",
					"location":{"country_code":"us"},
					"isp":{"asn":"AS14061","org":"DigitalOcean, LLC","isp":"DigitalOcean"},
					"risk":{"is_mobile":false,"is_vpn":false,"is_tor":false,"is_proxy":false,"is_datacenter":true,"risk_score":0}
				}`), nil
			case strings.Contains(host, "proxycheck.io"):
				return jsonResponse(http.StatusOK, `{
					"status":"ok",
					"138.68.16.149":{"proxy":"no","type":"Hosting","risk":33,"provider":"DigitalOcean, LLC","isocode":"us","asn":"AS14061"}
				}`), nil
			case strings.Contains(host, "scamalytics.com"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/html"}},
					Body:       io.NopCloser(strings.NewReader(scamHTML)),
				}, nil
			case strings.Contains(host, "api.ipapi.is"):
				ipApiIsProxyFallbackHits.Add(1)
				return jsonResponse(http.StatusOK, `{
					"ip":"138.68.16.149",
					"is_datacenter":true,"is_proxy":false,"is_vpn":false,"is_tor":false,"is_abuser":false,
					"company":{"name":"DigitalOcean, LLC","type":"hosting","abuser_score":"0.0012 (Low)"},
					"asn":{"asn":14061,"org":"DigitalOcean, LLC","type":"hosting"},
					"location":{"country_code":"us"}
				}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		})

		v2DirectTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			path := r.URL.Path
			switch {
			case strings.Contains(host, "api.ipapi.is"):
				// 模拟宿主机直连 api.ipapi.is 遭遇 connection refused，验证自动走 proxyAdapter 回退！
				return nil, syscall.ECONNREFUSED
			case strings.Contains(host, "blackbox.ipinfo.app"):
				return jsonResponse(http.StatusOK, `{
					"ip":"138.68.16.149","classification":"hosting",
					"asn":{"number":14061,"name":"DigitalOcean, LLC"},
					"signals":{"hosting":true,"cloud":true,"proxy":false,"tor":false,"vpnasn":false,"mobileasn":false}
				}`), nil
			case strings.Contains(host, "iplocate.io"):
				return jsonResponse(http.StatusOK, `{
					"ip":"138.68.16.149","country_code":"us",
					"asn":{"asn":"AS14061","name":"DigitalOcean, LLC","type":"hosting"},
					"company":{"name":"DigitalOcean, LLC","type":"hosting"},
					"privacy":{"is_vpn":false,"is_proxy":false,"is_tor":false,"is_hosting":true,"is_abuser":false}
				}`), nil
			case strings.Contains(host, "ip-api.com"):
				return jsonResponse(http.StatusOK, `{
					"status":"success","query":"138.68.16.149","countryCode":"us",
					"as":"AS14061 DigitalOcean, LLC","org":"DigitalOcean, LLC","isp":"DigitalOcean, LLC",
					"reverse":"","mobile":false,"proxy":false,"hosting":true
				}`), nil
			case strings.Contains(host, "stat.ripe.net"):
				return jsonResponse(http.StatusOK, `{"data":{"located_resources":[{"location":"us","resource":"138.68.0.0/16"}]}}`), nil
			case strings.Contains(host, "rdap.org"):
				return jsonResponse(http.StatusOK, `{"country":"us","name":"DIGITALOCEAN-138-68-0-0"}`), nil
			case strings.Contains(host, "ipwho.is"):
				return jsonResponse(http.StatusOK, `{"success":true,"country_code":"us","connection":{"asn":14061,"org":"DigitalOcean, LLC"}}`), nil
			case strings.Contains(host, "api.ip.sb"):
				return jsonResponse(http.StatusOK, `{"country_code":"us","asn":14061,"isp":"DigitalOcean, LLC"}`), nil
			case strings.Contains(host, "get.geojs.io"):
				return jsonResponse(http.StatusOK, `{"country_code":"us","asn":14061,"organization_name":"DigitalOcean, LLC"}`), nil
			case strings.Contains(host, "internetdb.shodan.io"):
				return jsonResponse(http.StatusNotFound, `{"detail":"No information available"}`), nil
			case strings.Contains(host, "ip.guide") && strings.Contains(path, "/AS14061"):
				return jsonResponse(http.StatusOK, `{"name":"DIGITALOCEAN-ASN","organization":"DigitalOcean, LLC","routes":{"v4":["138.68.16.0/22"]}}`), nil
			case strings.Contains(host, "cloudflare-dns.com") || strings.Contains(host, "dns.google"):
				// 模拟公共 DoH 返回 127.0.0.255 拒绝码，严禁误报黑名单！
				return jsonResponse(http.StatusOK, `{"Status":0,"Answer":[{"type":1,"data":"127.0.0.255"}]}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		})

		proxy := testutil.NewTrackingProxy(t, "")
		t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
			Transport:       proxyTransport,
			DirectTransport: v2DirectTransport,
			V2Transport:     v2DirectTransport,
		})))
		t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
			return proxy, nil
		}))

		node := &models.Node{
			Name:      "美国-HY2-28",
			LinkName:  "美国-HY2-28",
			Link:      "ss://YWVzLTEyOC1nY206cGFzcw==@138.68.16.149:8388#do-us",
			LandingIP: "138.68.16.149",
		}
		if err := node.Add(); err != nil {
			t.Fatalf("add node: %v", err)
		}

		resp, err := InspectNodePurity(context.Background(), node.ID, true, true)
		if err != nil {
			t.Fatalf("InspectNodePurity(138.68.16.149) failed: %v", err)
		}
		rep := resp.Report
		if ipApiIsProxyFallbackHits.Load() != 1 {
			t.Fatalf("expected ipapi.is ECONNREFUSED to fall back via proxyAdapter once, got %d", ipApiIsProxyFallbackHits.Load())
		}
		if rep.CleanScore < 72 || rep.CleanScore > 82 {
			t.Fatalf("138.68.16.149 cleanScore=%d (score=%d), want 72..82, factors=%+v", rep.CleanScore, rep.Score, rep.Factors)
		}
		if rep.EgressGrade != "B" {
			t.Fatalf("138.68.16.149 egressGrade=%q, want B (cleanScore=%d)", rep.EgressGrade, rep.CleanScore)
		}
		if rep.Score < 18 || rep.Score > 28 {
			t.Fatalf("138.68.16.149 score=%d, want 18..28", rep.Score)
		}
		if rep.Tier != models.PurityTierA {
			t.Fatalf("138.68.16.149 tier=%q, want A (clean native DC <30)", rep.Tier)
		}
		if rep.BlacklistHits != 0 || len(rep.CIDRHits) != 0 {
			t.Fatalf("138.68.16.149 must have 0 blacklistHits and 0 cidrHits (no X4BNet Datacenter!), got bl=%d cidr=%+v dnsbl=%+v",
				rep.BlacklistHits, rep.CIDRHits, rep.DNSBL)
		}
		if rep.GeoConsistency == nil || rep.GeoConsistency.PrimaryCountry != "US" || rep.GeoConsistency.RegCountry != "US" {
			t.Fatalf("expected uppercase US/US geoConsistency, got %+v", rep.GeoConsistency)
		}
		fk := factorKeys(rep.Factors)
		if f, ok := fk["hosting"]; !ok || f.Delta < -15.0 || f.Delta > -13.0 || !strings.Contains(f.Detail, "X4BNet") {
			t.Fatalf("expected hosting penalty around -14..-15 with X4BNet detail, got %+v", f)
		}
		if f, ok := fk["asn_abuse"]; !ok || f.Delta < -4.0 {
			t.Fatalf("expected clean /24 ASN abuse buffer capping penalty <= 4.0, got %+v", f)
		}
		if f, ok := fk["native_rir"]; !ok || f.Delta != 2.0 {
			t.Fatalf("expected +2.0 native_rir bonus for 100%% native DC, got %+v", f)
		}
	})

	t.Run("167.114.20.81 suspicious OVH AS16276 with 1/6 proxy and DroneBL stays <= 54 cleanScore and C/D tier", func(t *testing.T) {
		bTrue, bFalse := true, false
		rep := FusePurityReport(PurityInput{
			IP:            "167.114.20.81",
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 0, IsDatacenter: true, IsProxy: false, Country: "CA", ASN: "AS16276", Org: "OVH SAS"},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 33, IsProxy: false, Type: "Hosting", Provider: "OVH SAS", Country: "CA", ASN: "AS16276"},
			Observations: []models.PurityProviderObservation{
				{ID: "ipapiis", Label: "ipapi.is", Status: "ok", Weight: 0.9, RiskWeight: 0.8, GeoFamily: "ipapiis", GeoVote: true, Country: "CA", IsDatacenter: &bTrue, IsProxy: &bFalse, RiskScore: intPtr(40), ASN: "AS16276", ASNType: "hosting"},
				{ID: "blackbox", Label: "Blackbox v3", Status: "ok", Weight: 0.5, IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "iplocate", Label: "IPLocate", Status: "ok", Weight: 0.9, GeoFamily: "iplocate", GeoVote: true, Country: "CA", IsDatacenter: &bTrue, IsProxy: &bTrue},
				{ID: "ipapi", Label: "ip-api.com", Status: "ok", Weight: 0.8, GeoFamily: "ipapi", GeoVote: true, Country: "CA", IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "riperir", Label: "RIPEstat RIR", Status: "ok", RegCountry: "CA", RegWeight: 0.9},
				{ID: "ipwhois", Label: "ipwho.is", Status: "ok", GeoFamily: "ipwhois", GeoVote: true, Country: "SG"},
				{ID: "ipsb", Label: "IP.SB", Status: "ok", GeoFamily: "maxmind", GeoVote: true, Country: "CA"},
			},
			CIDR: &models.PurityCIDRInput{
				LoadedLists:        17,
				LoadedAddressLists: 7,
				X4BDatacenter:      &bTrue,
				X4BVPN:             &bFalse,
				NeighborsIn24:      0,
			},
			ASN: &models.PurityASNInput{
				ASN:             "AS16276",
				Name:            "OVH SAS",
				Type:            "hosting",
				KnownHosting:    true,
				AbusePer10k:     45.0,
				AbuseMultiplier: 22.0,
			},
			DNSBL: &models.PurityDNSBLInput{
				Checked:      14,
				Hits:         []string{"DroneBL"},
				AbuseHits:    1,
				ProxyCodeHit: true,
			},
			CheckedAt: time.Now().UTC(),
		})
		if rep.CleanScore > 54 || rep.Score < 46 {
			t.Fatalf("167.114.20.81 cleanScore=%d score=%d, want cleanScore<=54 and score>=46, factors=%+v", rep.CleanScore, rep.Score, rep.Factors)
		}
		if rep.Tier != models.PurityTierC && rep.Tier != models.PurityTierD {
			t.Fatalf("167.114.20.81 tier=%q, want C or D (NEVER A/B/S!)", rep.Tier)
		}
		if rep.Score < 30 {
			t.Fatalf("167.114.20.81 must NEVER score < 30, got %d", rep.Score)
		}
		fk := factorKeys(rep.Factors)
		if f, ok := fk["asn_abuse"]; !ok || f.Delta > -9.0 {
			t.Fatalf("167.114.20.81 with proxy+DroneBL must NOT get clean /24 ASN buffer, got %+v", f)
		}
	})

	t.Run("v2.2 de-paranoia: 163.61.74.156 residential/ISP with S5H historical DNSBL is ~77 good (not D·75) while 165.227.0.116 DO + S5H lands ~53 B/C", func(t *testing.T) {
		bFalse, bTrue := false, true

		// 1. 163.61.74.156 (VNPT AS45899 residential/ISP + S5H mail/policy DNSBL + Scamalytics 50)
		vnpt := FusePurityReport(PurityInput{
			IP:             "163.61.74.156",
			HasIPQuery:     true,
			IPQuery:        IPQueryDetail{RiskScore: 0, IsDatacenter: false, IsProxy: false, Country: "VN", ASN: "AS45899", Org: "VNPT Corp"},
			HasProxyCheck:  true,
			ProxyCheck:     ProxyCheckDetail{Risk: 0, IsProxy: false, Type: "Business", Provider: "VNPT Corp", Country: "VN", ASN: "AS45899"},
			HasScamalytics: true,
			Scamalytics:    ScamalyticsDetail{Score: 50},
			Observations: []models.PurityProviderObservation{
				{ID: "ipapiis", Label: "ipapi.is", Status: "ok", Weight: 0.9, RiskWeight: 0.8, GeoFamily: "ipapiis", GeoVote: true, Country: "VN", IsDatacenter: &bFalse, IsMobile: &bTrue, IsProxy: &bFalse, RiskScore: intPtr(40), ASN: "AS45899", ASNType: "isp"},
				{ID: "iplocate", Label: "IPLocate", Status: "ok", Weight: 0.9, GeoFamily: "iplocate", GeoVote: true, Country: "VN", IsDatacenter: &bFalse, IsProxy: &bFalse},
				{ID: "ipapi", Label: "ip-api.com", Status: "ok", Weight: 0.8, GeoFamily: "ipapi", GeoVote: true, Country: "VN", IsDatacenter: &bFalse, IsMobile: &bTrue, IsProxy: &bFalse},
				{ID: "riperir", Label: "RIPEstat RIR", Status: "ok", RegCountry: "VN", RegWeight: 0.9},
			},
			CIDR: &models.PurityCIDRInput{
				LoadedLists:        17,
				LoadedAddressLists: 7,
				X4BDatacenter:      &bFalse,
				X4BVPN:             &bFalse,
				NeighborsIn24:      0,
			},
			ASN: &models.PurityASNInput{
				ASN:             "AS45899",
				Name:            "VNPT Corp",
				Type:            "isp",
				KnownISP:        true,
				AbusePer10k:     0.2,
				AbuseMultiplier: 1.2,
			},
			DNSBL: &models.PurityDNSBLInput{
				Checked:  14,
				Hits:     []string{"S5H"},
				MailHits: 1, // S5H in v2.2 is classified as mail/policy, NOT Tier-1 abuse
			},
			CheckedAt: time.Now().UTC(),
		})
		if vnpt.BlacklistHits != 0 || vnpt.Tier == models.PurityTierD || vnpt.Tier == models.PurityTierS {
			t.Fatalf("163.61.74.156 should have 0 hard blacklistHits and land in A/B (neither S nor D), got tier=%s score=%d clean=%d bl=%d",
				vnpt.Tier, vnpt.Score, vnpt.CleanScore, vnpt.BlacklistHits)
		}
		if vnpt.CleanScore < 72 || vnpt.CleanScore > 83 {
			t.Fatalf("163.61.74.156 cleanScore=%d (want ~77 matching IPPure), factors=%+v", vnpt.CleanScore, vnpt.Factors)
		}

		// 2. 165.227.0.116 (DigitalOcean AS14061 + S5H): datacenter + S5H resonance keeps it out of A/<30 (~48..60 cleanScore, matching IPPure 53), without D·75 clamp
		doS5H := FusePurityReport(PurityInput{
			IP:            "165.227.0.116",
			HasIPPure:     true,
			IPPure:        IPPureDetail{FraudScore: 47, IsResidential: false, IsBroadcast: false},
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 0, IsDatacenter: true, IsProxy: false, Country: "US", ASN: "AS14061"},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 33, IsProxy: false, Type: "Hosting", Country: "US", ASN: "AS14061"},
			Observations: []models.PurityProviderObservation{
				{ID: "blackbox", Label: "Blackbox v3", Status: "ok", Weight: 0.5, IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "iplocate", Label: "IPLocate", Status: "ok", Weight: 0.9, GeoFamily: "iplocate", GeoVote: true, Country: "US", IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "riperir", Label: "RIPEstat RIR", Status: "ok", RegCountry: "US", RegWeight: 0.9},
				{ID: "ipwhois", Label: "ipwho.is", Status: "ok", GeoFamily: "ipwhois", GeoVote: true, Country: "US"},
			},
			CIDR: &models.PurityCIDRInput{
				LoadedLists:        17,
				LoadedAddressLists: 7,
				X4BDatacenter:      &bTrue,
				NeighborsIn24:      0,
			},
			ASN: &models.PurityASNInput{
				ASN:             "AS14061",
				Name:            "DigitalOcean, LLC",
				Type:            "hosting",
				KnownHosting:    true,
				AbusePer10k:     9.7,
				AbuseMultiplier: 25.1,
			},
			DNSBL: &models.PurityDNSBLInput{
				Checked:  14,
				Hits:     []string{"S5H"},
				MailHits: 1,
			},
			CheckedAt: time.Now().UTC(),
		})
		if doS5H.Tier == models.PurityTierA || doS5H.Tier == models.PurityTierS || doS5H.Tier == models.PurityTierD {
			t.Fatalf("165.227.0.116 should land in B/C (barred from A/<30, not D·75), got tier=%s score=%d clean=%d",
				doS5H.Tier, doS5H.Score, doS5H.CleanScore)
		}
		if doS5H.CleanScore < 45 || doS5H.CleanScore > 60 || doS5H.Score < 40 {
			t.Fatalf("165.227.0.116 cleanScore=%d score=%d, want cleanScore 45..60 (~53 IPPure), factors=%+v",
				doS5H.CleanScore, doS5H.Score, doS5H.Factors)
		}
	})

	t.Run("v2.2 de-paranoia: 138.68.29.103 clean native DO with 1 neighbor in /24 gets graduated buffer into A (<30) and broadcast DCs spread naturally", func(t *testing.T) {
		bTrue, bFalse := true, false
		do29 := FusePurityReport(PurityInput{
			IP:            "138.68.29.103",
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 0, IsDatacenter: true, IsProxy: false, Country: "US", ASN: "AS14061"},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 33, IsProxy: false, Type: "Hosting", Country: "US", ASN: "AS14061"},
			Observations: []models.PurityProviderObservation{
				{ID: "blackbox", Label: "Blackbox v3", Status: "ok", Weight: 0.5, IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "iplocate", Label: "IPLocate", Status: "ok", Weight: 0.9, GeoFamily: "iplocate", GeoVote: true, Country: "US", IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "ipapi", Label: "ip-api.com", Status: "ok", Weight: 0.8, GeoFamily: "ipapi", GeoVote: true, Country: "US", IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "riperir", Label: "RIPEstat RIR", Status: "ok", RegCountry: "US", RegWeight: 0.9},
				{ID: "ipwhois", Label: "ipwho.is", Status: "ok", GeoFamily: "ipwhois", GeoVote: true, Country: "US"},
			},
			CIDR: &models.PurityCIDRInput{
				LoadedLists:        17,
				LoadedAddressLists: 7,
				X4BDatacenter:      &bTrue,
				NeighborsIn24:      1,
			},
			ASN: &models.PurityASNInput{
				ASN:             "AS14061",
				Name:            "DigitalOcean, LLC",
				Type:            "hosting",
				KnownHosting:    true,
				AbusePer10k:     9.7,
				AbuseMultiplier: 25.1,
			},
			DNSBL:     &models.PurityDNSBLInput{Checked: 14},
			CheckedAt: time.Now().UTC(),
		})
		if do29.Tier != models.PurityTierA || do29.Score >= 30 {
			t.Fatalf("138.68.29.103 with 1 /24 neighbor should enter Tier A (<30), got tier=%s score=%d clean=%d factors=%+v",
				do29.Tier, do29.Score, do29.CleanScore, do29.Factors)
		}

		// Broadcast datacenter differentiation: ultra-clean AWS broadcast vs noisy broadcast must NOT pile onto identical B·34
		cleanBC := FusePurityReport(PurityInput{
			IP:            "13.214.195.95",
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 0, IsDatacenter: true, IsProxy: false, Country: "SG", ASN: "AS16509"},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 15, IsProxy: false, Type: "Hosting", Country: "SG", ASN: "AS16509"},
			Observations: []models.PurityProviderObservation{
				{ID: "iplocate", Label: "IPLocate", Status: "ok", Weight: 0.9, GeoFamily: "iplocate", GeoVote: true, Country: "SG", IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "ipapi", Label: "ip-api.com", Status: "ok", Weight: 0.8, GeoFamily: "ipapi", GeoVote: true, Country: "SG", IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "ipwhois", Label: "ipwho.is", Status: "ok", GeoFamily: "ipwhois", GeoVote: true, Country: "SG"},
				{ID: "riperir", Label: "RIPEstat RIR", Status: "ok", RegCountry: "US", RegWeight: 0.9},
			},
			CIDR:      &models.PurityCIDRInput{LoadedLists: 17, LoadedAddressLists: 7, X4BDatacenter: &bTrue, NeighborsIn24: 0},
			ASN:       &models.PurityASNInput{ASN: "AS16509", Name: "Amazon.com", Type: "hosting", KnownHosting: true, AbuseMultiplier: 1.4},
			DNSBL:     &models.PurityDNSBLInput{Checked: 14},
			CheckedAt: time.Now().UTC(),
		})
		noisyBC := FusePurityReport(PurityInput{
			IP:            "139.162.114.13",
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 0, IsDatacenter: true, IsProxy: false, Country: "JP", ASN: "AS63949"},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 33, IsProxy: false, Type: "Hosting", Country: "JP", ASN: "AS63949"},
			Observations: []models.PurityProviderObservation{
				{ID: "iplocate", Label: "IPLocate", Status: "ok", Weight: 0.9, GeoFamily: "iplocate", GeoVote: true, Country: "JP", IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "ipapi", Label: "ip-api.com", Status: "ok", Weight: 0.8, GeoFamily: "ipapi", GeoVote: true, Country: "JP", IsDatacenter: &bTrue, IsProxy: &bFalse},
				{ID: "ipwhois", Label: "ipwho.is", Status: "ok", GeoFamily: "ipwhois", GeoVote: true, Country: "JP"},
				{ID: "riperir", Label: "RIPEstat RIR", Status: "ok", RegCountry: "NL", RegWeight: 0.9},
			},
			CIDR:      &models.PurityCIDRInput{LoadedLists: 17, LoadedAddressLists: 7, X4BDatacenter: &bTrue, NeighborsIn24: 5},
			ASN:       &models.PurityASNInput{ASN: "AS63949", Name: "Akamai Connected Cloud", Type: "hosting", KnownHosting: true, AbuseMultiplier: 12.0},
			DNSBL:     &models.PurityDNSBLInput{Checked: 14},
			CheckedAt: time.Now().UTC(),
		})
		if cleanBC.Tier != models.PurityTierB || noisyBC.Tier != models.PurityTierB {
			t.Fatalf("expected both broadcast DCs in Tier B, got clean=%s(%d) noisy=%s(%d)",
				cleanBC.Tier, cleanBC.Score, noisyBC.Tier, noisyBC.Score)
		}
		if noisyBC.Score-cleanBC.Score < 5 {
			t.Fatalf("expected clear gradient between clean broadcast (%d) and noisy broadcast (%d)", cleanBC.Score, noisyBC.Score)
		}

		// RIR CIDR prefix cache verification
		ResetV2SourceCacheForTest()
		storeCachedRIRCountry("138.68.0.0/16", "us")
		cc, res, ok := lookupCachedRIRCountry("138.68.29.103")
		if !ok || cc != "US" || res != "138.68.0.0/16" {
			t.Fatalf("expected RIR prefix cache hit US for 138.68.29.103, got ok=%v cc=%q res=%q", ok, cc, res)
		}
		ResetV2SourceCacheForTest()
	})
}
