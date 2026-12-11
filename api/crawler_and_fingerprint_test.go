package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sublink/database"
	"sublink/middlewares"
	"sublink/models"
	"sublink/services/decoy"
	"sublink/services/distribution"
	"sublink/services/geoip"

	"github.com/gin-gonic/gin"
)

func TestIsPreviewCrawlerUA(t *testing.T) {
	crawlers := []string{
		"Discourse Forum Onebox v3.3.0",
		"Mozilla/5.0 (compatible; Discourse/3.2; +https://discourse.org)",
		"TelegramBot (like TwitterBot)",
		"Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)",
		"Twitterbot/1.0",
		"Slackbot-LinkExpanding 1.0 (+https://api.slack.com/robots)",
		"facebookexternalhit/1.1 (+http://www.facebook.com/externalhit_uatext.php)",
		"WhatsApp/2.23.20.0",
		"Mozilla/5.0 (Linux; Android 13) AppleWebKit/537.36 MicroMessenger/8.0.40",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) QQ/8.9.70",
		"Mozilla/5.0 (compatible; Baiduspider/2.0; +http://www.baidu.com/search/spider.html)",
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
		"Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)",
		"Mozilla/5.0 (Linux; Android 5.0) Bytespider; spider-feedback@bytedance.com",
		"Mozilla/5.0 (compatible; PetalBot; +https://webmaster.petalsearch.com/site/petalbot)",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_5) Applebot/0.1",
		"Mozilla/5.0 (compatible; Embedly/0.2)",
		"Mozilla/5.0 (Windows NT 6.1; WOW64) SkypeUriPreview Preview/0.5",
		"LinkedInBot/1.0 (compatible; Mozilla/5.0)",
		"vkShare",
		"Pinterest/0.2",
		"Mozilla/5.0 (compatible; Redditbot/1.0)",
		"Iframely/1.3.1",
		"meta-externalagent/1.1",
		"Outbrain",
		"Quora Link Preview/1.0",
		"bitlybot/3.0",
		"DingTalkBot-LinkService/1.0",
		"Mozilla/5.0 (compatible; FeishuBot/1.0)",
		"Mozilla/5.0 Lark/7.0",
		"Mozilla/5.0 WeCom/4.1",
		"Mozilla/5.0 wxwork/4.1",
	}
	for _, ua := range crawlers {
		if !IsPreviewCrawlerUA(ua) {
			t.Errorf("expected preview crawler UA to match: %q", ua)
		}
	}

	allowed := []string{
		"",
		"Clash/1.0",
		"clash-verge/v2.5.2",
		"ClashMetaForAndroid/2.11.25.Meta",
		"Mozilla/5.0 ClashMetaForAndroid/2.11.25.Meta",
		"Mihomo/1.18.0",
		"FlClash/0.8.76",
		"Bettbox/1.0.0",
		"Loon/3.2.0",
		"Shadowrocket/2.2.50",
		"Surge/5.0",
		"Stash/2.5.0",
		"Quantumult%20X/1.4.2",
		"sing-box 1.10.0",
		"v2rayNG/1.8.20",
		"Karing/1.0.29",
		"Hiddify/2.0.5",
		"NekoBox/1.0",
		"Egern/1.0",
		"Surfboard Profile Fetcher/2.26.0",
		"LemonVPN/0.1",
		"V2Box 10.1.9/iOS 15.8.3",
		"SFA/1.10",
		"SFI/1.10",
		"SFM/1.10",
		"meta/nextin/1.4.2(242)",
		"boxproxy/1.0",
		"Streisand/1.6.0",
		"FoXray/1.0",
		"Happ/2.0",
		"Potatso/2.0",
		"OneClick/1.0",
		"Matsuri/1.0",
		"Exclave/1.0",
		"Mozilla/5.0",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15",
	}
	for _, ua := range allowed {
		if IsPreviewCrawlerUA(ua) {
			t.Errorf("expected non-crawler UA NOT to match: %q", ua)
		}
	}
}

func TestPreviewCrawlerBlockedAcrossSubscriptionRoutes(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	s, cred := distributionFixture(t)
	// Also seed the legacy fallback subscription (ID=1 already exists as "distribution" in distributionFixture)
	// and legacy token share ck17dk3zy13x7rkn.
	createClientSubscriptionFixture(t, writeTestClashTemplate(t), writeTestSurgeTemplate(t), "elexfree", "ck17dk3zy13x7rkn", "Legacy Active Node")

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/d/:token", func(c *gin.Context) {
		distributionClient(c, s, func(string) (geoip.CityLocation, error) {
			t.Error("preview crawler must not trigger geoip lookup")
			return geoip.CityLocation{}, nil
		})
	})
	r.GET("/c/", GetClient)
	r.GET("/paraspace/*action", GetLegacyParaspaceClient)

	crawlerUAs := []string{
		"Discourse Forum Onebox v3.3.0",
		"Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)",
		"TelegramBot (like TwitterBot)",
		"Twitterbot/1.0",
		"Mozilla/5.0 (Linux; Android 13) MicroMessenger/8.0.40",
	}
	routes := []string{
		"/d/" + cred.Token,
		"/c/?token=legacy-test-token",
		"/c/",
		"/paraspace/elextest/ck17dk3zy13x7rkn",
	}

	for _, route := range routes {
		for _, ua := range crawlerUAs {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, route, nil)
			req.Header.Set("User-Agent", ua)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("route %s ua %q: got status %d, want 404", route, ua, rec.Code)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("route %s ua %q: expected empty body, got %q", route, ua, rec.Body.String())
			}
			if got := rec.Header().Get("X-Robots-Tag"); got != RobotsNoIndexHeader {
				t.Fatalf("route %s ua %q: X-Robots-Tag=%q, want %q", route, ua, got, RobotsNoIndexHeader)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("route %s ua %q: Cache-Control=%q, want no-store", route, ua, got)
			}
		}
	}

	// Ensure crawler hits never activated the distribution credential.
	stored, err := s.ByID(context.Background(), cred.ID)
	if err != nil || stored.ActivatedAt != nil {
		t.Fatalf("crawler hit activated credential: %+v %v", stored, err)
	}

	// Normal browser Mozilla/5.0 still redirects 302 on /d/:token and /paraspace/*
	for _, route := range []string{"/d/" + cred.Token, "/paraspace/elextest/ck17dk3zy13x7rkn"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, route, nil)
		req.Header.Set("User-Agent", "Mozilla/5.0")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("route %s browser Mozilla/5.0: got status %d, want 302", route, rec.Code)
		}
	}

	// Red-line regression: allowed proxy clients pulling legacy /paraspace/elextest/ck17dk3zy13x7rkn stay 100% functional.
	for _, tc := range []struct {
		path string
		ua   string
	}{
		{path: "/paraspace/elextest/ck17dk3zy13x7rkn", ua: "Clash/1.0"},
		{path: "/paraspace/elextest/ck17dk3zy13x7rkn", ua: "clash-verge/v2.5.2"},
		{path: "/paraspace/elextest/ck17dk3zy13x7rkn?clash=1", ua: "v2rayN/7.24.9"},
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil)
		req.Header.Set("User-Agent", tc.ua)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Legacy Active Node") {
			t.Fatalf("%s (%s) legacy share pull broken: status=%d body=%s", tc.path, tc.ua, rec.Code, rec.Body.String())
		}
	}

	// Browser UA with ?clash=1 must NOT bypass the strict client UA allowlist.
	bypassReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/paraspace/elextest/ck17dk3zy13x7rkn?clash=1", nil)
	bypassReq.Header.Set("User-Agent", "Mozilla/5.0")
	bypassRec := httptest.NewRecorder()
	r.ServeHTTP(bypassRec, bypassReq)
	if bypassRec.Code != http.StatusNotFound || bypassRec.Body.Len() != 0 || bypassRec.Header().Get("X-Robots-Tag") != RobotsNoIndexHeader {
		t.Fatalf("Mozilla/5.0 ?clash=1 bypassed allowlist: status=%d body=%q", bypassRec.Code, bypassRec.Body.String())
	}
}

func TestStrictClientUAWhitelistAndSilentNotFoundAcrossAllRoutes(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()
	t.Cleanup(distribution.ResetAllowedUACacheForTest)

	// Setup legacy subscription (elexfree + ck17dk3zy13x7rkn), decoy rules, SubLogs, and distribution store.
	_, mainSub, _, _ := setupDecoyAPITestEnv(t)
	restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
		if ip == "114.114.114.114" {
			return "🇨🇳 中国 江苏 南京", nil
		}
		return "🇺🇸 美国", nil
	})
	defer restoreGeo()

	// Seed an overseas bare clash.meta auto_scraper decoy rule so we verify it still triggers after UA allowlist passes.
	decoyRule := models.DecoyRule{
		Name:                "overseas-bare-clash-meta",
		Enabled:             true,
		Priority:            10,
		ScopeType:           models.DecoyScopeAll,
		MatchType:           models.DecoyMatchAutoScraper,
		NonChinaOnly:        true,
		BareUAs:             "clash.meta",
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"蜜罐池"},
		UpdateIntervalHours: 72,
	}
	if err := database.DB.Create(&decoyRule).Error; err != nil {
		t.Fatalf("create decoy rule: %v", err)
	}
	if err := models.InitDecoyRulesCache(); err != nil {
		t.Fatalf("reload decoy cache: %v", err)
	}

	s := distribution.New(database.DB, "test-key")
	if err := s.Migrate(); err != nil {
		t.Fatalf("migrate distribution: %v", err)
	}
	issued, err := s.Issue(context.Background(), distribution.IssueInput{Name: "StrictUA", SubscriptionID: mainSub.ID, Count: 1})
	if err != nil {
		t.Fatalf("issue credential: %v", err)
	}
	cred := issued[0]
	cnCity := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/c/", middlewares.GetIp, GetClient)
	r.GET("/paraspace/*action", middlewares.GetIp, GetLegacyParaspaceClient)
	r.GET("/d/:token", func(c *gin.Context) {
		distributionClient(c, s, func(string) (geoip.CityLocation, error) { return cnCity, nil })
	})

	doReq := func(path, ip, ua string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		req.RemoteAddr = ip + ":54321"
		req.Host = "sub.example.com"
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. Scanners, empty UA, quoted Mozilla, and query-param bypass attempts must get silent blank 404 everywhere
	//    and NEVER create any sub_logs entries on /c/ or /paraspace/*.
	blockedCases := []struct {
		name              string
		ua                string
		expectDistUADeny  bool
		extraLegacyParams []string
	}{
		{name: "curl", ua: "curl/8.9.1", expectDistUADeny: true, extraLegacyParams: []string{"&clash=1", "&client=clash", "&target=clash"}},
		{name: "guzzle", ua: "GuzzleHttp/7", expectDistUADeny: true},
		{name: "lightpanda", ua: "Lightpanda/1.0", expectDistUADeny: true},
		{name: "baiduboxapp", ua: "Dalvik/2.1.0 (Linux; U; Android 13) baiduboxapp/13.0", expectDistUADeny: true},
		{name: "dingtalkbot", ua: "DingTalkBot-LinkService/1.0", expectDistUADeny: false}, // intercepted by preview crawler before ua_denied
		{name: "go-http", ua: "Go-http-client/2.0", expectDistUADeny: true},
		{name: "python-urllib", ua: "Python-urllib/3.11", expectDistUADeny: true},
		{name: "okhttp", ua: "okhttp/4.12.0", expectDistUADeny: true},
		{name: "quoted-mozilla", ua: "'Mozilla/5.0 (Windows NT 10.0; Win64; x64)'", expectDistUADeny: true},
		{name: "empty-ua", ua: "", expectDistUADeny: true, extraLegacyParams: []string{"&clash=1"}},
	}

	expectedDistUADenies := int64(0)
	for _, tc := range blockedCases {
		paths := []string{
			"/c/?token=ck17dk3zy13x7rkn",
			"/paraspace/elextest/ck17dk3zy13x7rkn",
			"/d/" + cred.Token,
		}
		for _, extra := range tc.extraLegacyParams {
			paths = append(paths, "/c/?token=ck17dk3zy13x7rkn"+extra)
			paths = append(paths, "/paraspace/elextest/ck17dk3zy13x7rkn?"+strings.TrimPrefix(extra, "&"))
		}
		for _, p := range paths {
			rec := doReq(p, "114.114.114.114", tc.ua)
			if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
				t.Fatalf("%s on %s: got status=%d body=%q, want blank 404", tc.name, p, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("X-Robots-Tag"); got != RobotsNoIndexHeader {
				t.Fatalf("%s on %s: X-Robots-Tag=%q, want %q", tc.name, p, got, RobotsNoIndexHeader)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("%s on %s: Cache-Control=%q, want no-store", tc.name, p, got)
			}
		}
		if tc.expectDistUADeny {
			expectedDistUADenies++
		}
	}

	// Browser UA with explicit format override on /c/ and /paraspace/* must also return blank 404 (no bypass).
	for _, p := range []string{
		"/c/?token=ck17dk3zy13x7rkn&clash=1",
		"/c/?token=ck17dk3zy13x7rkn&client=clash",
		"/c/?token=ck17dk3zy13x7rkn&target=clash",
		"/paraspace/elextest/ck17dk3zy13x7rkn?clash=1",
		"/paraspace/elextest/ck17dk3zy13x7rkn?client=clash",
		"/paraspace/elextest/ck17dk3zy13x7rkn?target=clash",
	} {
		rec := doReq(p, "114.114.114.114", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
		if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 || rec.Header().Get("X-Robots-Tag") != RobotsNoIndexHeader {
			t.Fatalf("browser param bypass on %s: got status=%d body=%q", p, rec.Code, rec.Body.String())
		}
	}

	// Verify 0 sub_logs were written for all blocked requests.
	var subLogCount int64
	if err := database.DB.Model(&models.SubLogs{}).Count(&subLogCount).Error; err != nil || subLogCount != 0 {
		t.Fatalf("blocked requests polluted sub_logs: count=%d err=%v", subLogCount, err)
	}
	// Verify /d/:token recorded ua_denied visits and did not activate the credential.
	var uaDeniedCount int64
	if err := database.DB.Model(&distribution.Visit{}).Where("credential_id = ? AND result = ?", cred.ID, "ua_denied").Count(&uaDeniedCount).Error; err != nil || uaDeniedCount != expectedDistUADenies {
		t.Fatalf("expected %d ua_denied visits on /d/:token, got %d err=%v", expectedDistUADenies, uaDeniedCount, err)
	}
	storedCred, err := s.ByID(context.Background(), cred.ID)
	if err != nil || storedCred.ActivatedAt != nil {
		t.Fatalf("blocked requests activated distribution credential: %+v %v", storedCred, err)
	}

	// 2. Real proxy clients must all pass across /c/, /paraspace/*, and /d/:token.
	allowedUAs := []string{
		"Clash/1.0",
		"clash-verge/v2.5.10",
		"FlClash/v0.9.3",
		"ClashMetaForAndroid/2.11.16",
		"Shadowrocket/2400",
		"Loon/832",
		"Surfboard Profile Fetcher/2.26.0",
		"LemonVPN/0.1",
		"Karing/1.2.26",
		"V2Box 10.1.9",
		"sing-box 1.13.19",
		"SFA/1.10",
		"meta/nextin/1.4.2",
		"clash.meta",
	}
	for _, ua := range allowedUAs {
		for _, p := range []string{"/c/?token=ck17dk3zy13x7rkn&client=clash", "/paraspace/elextest/ck17dk3zy13x7rkn?clash=1"} {
			rec := doReq(p, "114.114.114.114", ua)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Real-HK-Pro") {
				t.Fatalf("allowed UA %q failed on %s: status=%d body=%s", ua, p, rec.Code, rec.Body.String())
			}
		}
		resetDistributionRateLimitsForTest()
		distRec := doReq("/d/"+cred.Token+"?client=clash", "114.114.114.114", ua)
		if distRec.Code != http.StatusOK || !strings.Contains(distRec.Body.String(), "Real-HK-Pro") {
			t.Fatalf("allowed UA %q failed on /d/:token: status=%d body=%s", ua, distRec.Code, distRec.Body.String())
		}
	}

	// 3. Overseas bare clash.meta passes UA allowlist and still hits Shadow Feed decoy rule.
	decoyRec := doReq("/paraspace/elextest/ck17dk3zy13x7rkn", "8.8.4.4", "clash.meta")
	if decoyRec.Code != http.StatusOK || !strings.Contains(decoyRec.Body.String(), "Decoy-Group-Node") || strings.Contains(decoyRec.Body.String(), "Real-HK-Pro") {
		t.Fatalf("overseas bare clash.meta did not hit decoy rule: status=%d body=%s", decoyRec.Code, decoyRec.Body.String())
	}

	// 4. Hot-reloading distribution_settings.allowed_ua immediately takes effect on /c/ and /paraspace/*.
	cfg, err := s.Settings(context.Background())
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	cfg.AllowedUA = `(?i)^customclient/`
	if err := s.SaveSettings(context.Background(), cfg); err != nil {
		t.Fatalf("save custom allowed_ua: %v", err)
	}
	for _, p := range []string{"/c/?token=ck17dk3zy13x7rkn&client=clash", "/paraspace/elextest/ck17dk3zy13x7rkn?clash=1"} {
		oldClientRec := doReq(p, "114.114.114.114", "Clash/1.0")
		if oldClientRec.Code != http.StatusNotFound || oldClientRec.Body.Len() != 0 {
			t.Fatalf("Clash/1.0 should be blocked after hot-reloading allowed_ua on %s: status=%d body=%q", p, oldClientRec.Code, oldClientRec.Body.String())
		}
		newClientRec := doReq(p, "114.114.114.114", "CustomClient/1.0")
		if newClientRec.Code != http.StatusOK || !strings.Contains(newClientRec.Body.String(), "Real-HK-Pro") {
			t.Fatalf("CustomClient/1.0 should be allowed after hot-reloading allowed_ua on %s: status=%d body=%s", p, newClientRec.Code, newClientRec.Body.String())
		}
	}
}

func TestGeoIPDownloadUsesNeutralUserAgent(t *testing.T) {
	tmpDir := filepath.Join("..", ".agents", ".tmp", "geoip-ua-test")
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
	t.Setenv("SUBLINK_DB_PATH", tmpDir)

	var mu sync.Mutex
	var capturedUAs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		capturedUAs = append(capturedUAs, r.Header.Get("User-Agent"))
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	_ = downloadGeoIPFile(srv.URL, false, "")
	_ = downloadGeoIPFileWithProgress(srv.URL, false, "", false)

	mu.Lock()
	defer mu.Unlock()
	if len(capturedUAs) != 2 {
		t.Fatalf("expected 2 download requests, got %d", len(capturedUAs))
	}
	for i, ua := range capturedUAs {
		if strings.Contains(strings.ToLower(ua), "sublink") {
			t.Fatalf("request %d leaked panel identity in User-Agent: %q", i, ua)
		}
		if ua != defaultGeoIPUserAgent {
			t.Fatalf("request %d unexpected User-Agent=%q, want %q", i, ua, defaultGeoIPUserAgent)
		}
	}
}

func TestVersionEndpointAccessControl(t *testing.T) {
	t.Setenv("SUBLINK_JWT_SECRET", "version-endpoint-test-secret")
	setupClientsAPITestDB(t)
	if err := database.DB.AutoMigrate(&models.User{}); err != nil {
		t.Fatal(err)
	}
	admin := &models.User{Username: "admin", Password: "hashed-password-value"}
	if err := database.DB.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.InitUserCache(); err != nil {
		t.Fatal(err)
	}
	validJWT, err := GetToken(admin)
	if err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/version", GetVersion("v9.9.9-test"))

	// 1. Direct IPv4 and IPv6 loopback (container healthcheck) must succeed.
	for _, remoteAddr := range []string{"127.0.0.1:54321", "[::1]:54321"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/version", nil)
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("loopback %s: got status %d, want 200", remoteAddr, rec.Code)
		}
		var payload struct {
			Code int `json:"code"`
			Data struct {
				Version string `json:"version"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Data.Version != "v9.9.9-test" {
			t.Fatalf("loopback %s: unexpected version %q", remoteAddr, payload.Data.Version)
		}
	}

	// 2. Unauthenticated external requests, spoofed X-Real-IP=127.0.0.1, proxied loopback requests, and invalid JWT must return 404.
	blockedCases := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
	}{
		{name: "external-unauth", remoteAddr: "203.0.113.5:12345"},
		{name: "spoofed-x-real-ip", remoteAddr: "172.18.0.1:12345", headers: map[string]string{"X-Real-IP": "127.0.0.1"}},
		{name: "spoofed-xff", remoteAddr: "172.18.0.1:12345", headers: map[string]string{"X-Forwarded-For": "127.0.0.1"}},
		{name: "proxied-via-loopback-x-real-ip", remoteAddr: "127.0.0.1:12345", headers: map[string]string{"X-Real-IP": "203.0.113.5"}},
		{name: "proxied-via-loopback-xff", remoteAddr: "127.0.0.1:12345", headers: map[string]string{"X-Forwarded-For": "203.0.113.5"}},
		{name: "invalid-jwt", remoteAddr: "203.0.113.5:12345", headers: map[string]string{"Authorization": "Bearer not.a.validjwt"}},
	}
	for _, tc := range blockedCases {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/version", nil)
		req.RemoteAddr = tc.remoteAddr
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
			t.Fatalf("%s: got status %d body=%q, want empty 404", tc.name, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-Robots-Tag"); got != RobotsNoIndexHeader {
			t.Fatalf("%s: X-Robots-Tag=%q, want %q", tc.name, got, RobotsNoIndexHeader)
		}
	}

	// 3. External request with valid admin JWT must succeed.
	authReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/version", nil)
	authReq.RemoteAddr = "203.0.113.5:54321"
	authReq.Header.Set("Authorization", "Bearer "+validJWT)
	authRec := httptest.NewRecorder()
	r.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK || !strings.Contains(authRec.Body.String(), "v9.9.9-test") {
		t.Fatalf("authenticated admin request failed: status=%d body=%s", authRec.Code, authRec.Body.String())
	}
}
