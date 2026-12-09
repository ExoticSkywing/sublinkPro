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
	"sublink/models"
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

	// Red-line regression: Clash/1.0 pulling legacy /paraspace/elextest/ck17dk3zy13x7rkn must stay 100% functional.
	for _, tc := range []struct {
		path string
		ua   string
	}{
		{path: "/paraspace/elextest/ck17dk3zy13x7rkn", ua: "Clash/1.0"},
		{path: "/paraspace/elextest/ck17dk3zy13x7rkn", ua: "clash-verge/v2.5.2"},
		{path: "/paraspace/elextest/ck17dk3zy13x7rkn?clash=1", ua: "Mozilla/5.0"},
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil)
		req.Header.Set("User-Agent", tc.ua)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Legacy Active Node") {
			t.Fatalf("%s (%s) legacy share pull broken: status=%d body=%s", tc.path, tc.ua, rec.Code, rec.Body.String())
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
