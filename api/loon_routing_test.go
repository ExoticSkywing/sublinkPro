package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sublink/database"
	"sublink/models"
	"sublink/services/decoy"
	"sublink/services/distribution"
	"sublink/services/geoip"
	"sublink/services/subcache"

	"github.com/gin-gonic/gin"
)

const (
	testLoonHY2Link   = "hysteria2://test-hy2-pass@198.51.100.220:443/?sni=www.bing.com&alpn=h3&mport=20000-40000&hop-interval=30&upmbps=50&downmbps=150&insecure=1#ycy-us-hy2%20%E5%8E%9F%E7%94%9F"
	testLoonVLESSLink = "vless://11111111-2222-3333-4444-555555555555@vless.example.com:443?encryption=none&flow=xtls-rprx-vision&fp=chrome&pbk=test-reality-pubkey-placeholder&security=reality&sid=abcdef01&sni=www.example.com&type=tcp#pstar-jp-vless"
	testLoonMieruLink = "mieru://user:pass@198.51.100.10:2999?transport=TCP#unsupported-mieru"
)

func TestResolveSubscriptionClientAndDistributionClientTypeMatrix(t *testing.T) {
	setupClientsAPITestDB(t)
	disableSubStoreOnCleanup(t)
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name           string
		url            string
		ua             string
		wantLegacy     string
		wantDistClient string
	}{
		{
			name:           "Loon macOS prod UA",
			url:            "/c/?token=abc",
			ua:             "Loon/1030 CFNetwork/3896.100.1.1.1 Darwin/27.0.0 Platform/macOS",
			wantLegacy:     "loon",
			wantDistClient: "loon",
		},
		{
			name:           "Loon iOS prod UA",
			url:            "/c/?token=abc",
			ua:             "Loon/1014 CFNetwork/3896.300.71.2.4 Darwin/27.3.0",
			wantLegacy:     "loon",
			wantDistClient: "loon",
		},
		{
			name:           "Loon iOS 869 UA",
			url:            "/c/?token=abc",
			ua:             "Loon/869 CFNetwork/1568.200.51 Darwin/24.1.0",
			wantLegacy:     "loon",
			wantDistClient: "loon",
		},
		{
			name:           "Shadowrocket stays v2ray",
			url:            "/c/?token=abc",
			ua:             "Shadowrocket/2556 CFNetwork/1568.200.51 Darwin/24.1.0",
			wantLegacy:     "v2ray",
			wantDistClient: "v2ray",
		},
		{
			name:           "Clash Verge stays clash",
			url:            "/c/?token=abc",
			ua:             "clash-verge/v2.2.3",
			wantLegacy:     "clash",
			wantDistClient: "clash",
		},
		{
			name:           "Mihomo stays clash/mihomo",
			url:            "/c/?token=abc",
			ua:             "Mihomo/1.19.30",
			wantLegacy:     "clash",
			wantDistClient: "mihomo",
		},
		{
			name:           "FlClash stays clash",
			url:            "/c/?token=abc",
			ua:             "FlClash/0.8.0",
			wantLegacy:     "clash",
			wantDistClient: "clash",
		},
		{
			name:           "Surge stays surge",
			url:            "/c/?token=abc",
			ua:             "Surge iOS/3379",
			wantLegacy:     "surge",
			wantDistClient: "surge",
		},
		{
			name:           "Stash with Clash falls back to clash when Sub-Store is unconfigured",
			url:            "/c/?token=abc",
			ua:             "Stash/3.0.0 Clash/1.18.0",
			wantLegacy:     "clash",
			wantDistClient: "clash",
		},
		{
			name:           "bare Stash falls back to clash when Sub-Store is unconfigured",
			url:            "/c/?token=abc",
			ua:             "Stash/3.1.0",
			wantLegacy:     "clash",
			wantDistClient: "clash",
		},
		{
			name:           "Egern falls back to clash when Sub-Store is unconfigured",
			url:            "/c/?token=abc",
			ua:             "Egern/1.8.0",
			wantLegacy:     "clash",
			wantDistClient: "clash",
		},
		{
			name:           "sing-box falls back to v2ray when Sub-Store is unconfigured",
			url:            "/c/?token=abc",
			ua:             "sing-box/1.15.0",
			wantLegacy:     "v2ray",
			wantDistClient: "v2ray",
		},
		{
			name:           "Quantumult X falls back to v2ray when Sub-Store is unconfigured",
			url:            "/c/?token=abc",
			ua:             "Quantumult%20X/1.5.2",
			wantLegacy:     "v2ray",
			wantDistClient: "v2ray",
		},
		{
			name:           "Surfboard falls back to v2ray when Sub-Store is unconfigured",
			url:            "/c/?token=abc",
			ua:             "Surfboard/2.25.0",
			wantLegacy:     "v2ray",
			wantDistClient: "v2ray",
		},
		{
			name:           "explicit client=quanx bypasses auto fallback",
			url:            "/c/?token=abc&client=quanx",
			ua:             "Quantumult%20X/1.5.2",
			wantLegacy:     "quanx",
			wantDistClient: "quanx",
		},
		{
			name:           "explicit client=sing-box bypasses auto fallback",
			url:            "/c/?token=abc&client=sing-box",
			ua:             "sing-box/1.15.0",
			wantLegacy:     "sing-box",
			wantDistClient: "sing-box",
		},
		{
			name:           "explicit target=stash bypasses auto fallback",
			url:            "/c/?token=abc&target=stash",
			ua:             "Stash/3.1.0",
			wantLegacy:     "stash",
			wantDistClient: "stash",
		},
		{
			name:           "Clash takes precedence over Loon in UA",
			url:            "/c/?token=abc",
			ua:             "Clash/1.0 Loon/1030",
			wantLegacy:     "clash",
			wantDistClient: "clash",
		},
		{
			name:           "Surge takes precedence over Loon in UA",
			url:            "/c/?token=abc",
			ua:             "Surge/5.0 Loon/1030",
			wantLegacy:     "surge",
			wantDistClient: "surge",
		},
		{
			name:           "explicit client=v2ray overrides Loon UA",
			url:            "/c/?token=abc&client=v2ray",
			ua:             "Loon/1030 CFNetwork/3896.100.1.1.1 Darwin/27.0.0",
			wantLegacy:     "v2ray",
			wantDistClient: "v2ray",
		},
		{
			name:           "explicit target=loon works",
			url:            "/c/?token=abc&target=loon",
			ua:             "v2rayN/7.24.9",
			wantLegacy:     "loon",
			wantDistClient: "loon",
		},
		{
			name:           "explicit flag=loon works",
			url:            "/c/?token=abc&flag=loon",
			ua:             "Shadowrocket/2556 CFNetwork/1568.200.51 Darwin/24.1.0",
			wantLegacy:     "loon",
			wantDistClient: "loon",
		},
		{
			name:           "explicit target=clash overrides Loon UA",
			url:            "/c/?token=abc&target=clash",
			ua:             "Loon/1030 CFNetwork/3896.100.1.1.1 Darwin/27.0.0",
			wantLegacy:     "clash",
			wantDistClient: "clash",
		},
		{
			name:           "explicit flag=surge overrides Loon UA",
			url:            "/c/?token=abc&flag=surge",
			ua:             "Loon/1030 CFNetwork/3896.100.1.1.1 Darwin/27.0.0",
			wantLegacy:     "surge",
			wantDistClient: "surge",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tt.url, nil)
			req.Header.Set("User-Agent", tt.ua)
			c.Request = req

			if got := resolveSubscriptionClient(c); got != tt.wantLegacy {
				t.Errorf("resolveSubscriptionClient(%q, ua=%q) = %q, want %q", tt.url, tt.ua, got, tt.wantLegacy)
			}
			if got := distributionClientType(c); got != tt.wantDistClient {
				t.Errorf("distributionClientType(%q, ua=%q) = %q, want %q", tt.url, tt.ua, got, tt.wantDistClient)
			}
		})
	}

	t.Run("with Sub-Store enabled and targets allowed", func(t *testing.T) {
		saveSubStoreSettings(t, "http://127.0.0.1:18181", []string{"stash", "egern", "sing-box", "quanx", "surfboard"})
		enabledTests := []struct {
			ua             string
			wantLegacy     string
			wantDistClient string
		}{
			{"Stash/3.1.0", "stash", "stash"},
			{"Stash/3.0.0 Clash/1.18.0", "stash", "stash"},
			{"Egern/1.8.0", "egern", "egern"},
			{"sing-box/1.15.0", "v2ray", "sing-box"},
			{"Quantumult%20X/1.5.2", "v2ray", "quanx"},
			{"Surfboard/2.25.0", "v2ray", "surfboard"},
		}
		for _, tt := range enabledTests {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=abc", nil)
			req.Header.Set("User-Agent", tt.ua)
			c.Request = req
			if got := resolveSubscriptionClient(c); got != tt.wantLegacy {
				t.Errorf("enabled resolveSubscriptionClient(ua=%q) = %q, want %q", tt.ua, got, tt.wantLegacy)
			}
			if got := distributionClientType(c); got != tt.wantDistClient {
				t.Errorf("enabled distributionClientType(ua=%q) = %q, want %q", tt.ua, got, tt.wantDistClient)
			}
		}
	})
}

func setupLoonHY2SubscriptionFixture(t *testing.T, subName, token string) models.Subcription {
	t.Helper()
	clashTpl := writeTestClashTemplate(t)
	surgeTpl := writeTestSurgeTemplate(t)

	sub := models.Subcription{
		Name:                  subName,
		Config:                `{"clash":"` + clashTpl + `","surge":"` + surgeTpl + `","udp":true}`,
		RefreshUsageOnRequest: false,
	}
	if err := sub.Add(); err != nil {
		t.Fatalf("add subscription: %v", err)
	}
	sub.RefreshUsageOnRequest = false
	if err := sub.Update(); err != nil {
		t.Fatalf("update subscription: %v", err)
	}

	nodes := []models.Node{
		{
			Name:     "ycy-us-hy2 原生",
			LinkName: "ycy-us-hy2 原生",
			Link:     testLoonHY2Link,
			LinkHash: subName + "-hy2-hash",
			Protocol: "hysteria2",
			Source:   "manual",
		},
		{
			Name:     "pstar-jp-vless",
			LinkName: "pstar-jp-vless",
			Link:     testLoonVLESSLink,
			LinkHash: subName + "-vless-hash",
			Protocol: "vless",
			Source:   "manual",
		},
		{
			Name:     "unsupported-mieru",
			LinkName: "unsupported-mieru",
			Link:     testLoonMieruLink,
			LinkHash: subName + "-mieru-hash",
			Protocol: "mieru",
			Source:   "manual",
		},
	}
	for i := range nodes {
		if err := nodes[i].Add(); err != nil {
			t.Fatalf("add node %s: %v", nodes[i].Name, err)
		}
	}
	sub.Nodes = nodes
	if err := sub.AddNode(); err != nil {
		t.Fatalf("bind nodes: %v", err)
	}

	share := models.SubscriptionShare{
		SubscriptionID: sub.ID,
		Token:          token,
		Name:           subName + " share",
		ExpireType:     models.ExpireTypeNever,
		Enabled:        true,
	}
	if err := share.Add(); err != nil {
		t.Fatalf("add share: %v", err)
	}
	return sub
}

func assertValidLoonHY2Body(t *testing.T, body string) {
	t.Helper()
	var hy2Line string
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "ycy-us-hy2") {
			hy2Line = strings.TrimSpace(line)
			break
		}
	}
	if hy2Line == "" {
		t.Fatalf("missing ycy-us-hy2 line in Loon output:\n%s", body)
	}
	for _, want := range []string{
		`Hysteria2,198.51.100.220,443,"test-hy2-pass"`,
		`sni=www.bing.com`,
		`skip-cert-verify=true`,
		`server-ports="20000-40000"`,
		`hop-interval=30`,
		`alpn="h3"`,
		`download-bandwidth=150`,
		`udp=true`,
	} {
		if !strings.Contains(hy2Line, want) {
			t.Errorf("Loon Hysteria2 line missing %q:\nline: %s", want, hy2Line)
		}
	}
	if !strings.Contains(body, "pstar-jp-vless") {
		t.Errorf("expected VLESS node in Loon output:\n%s", body)
	}
	if strings.Contains(body, "unsupported-mieru") {
		t.Errorf("expected unsupported mieru node to be excluded from Loon output:\n%s", body)
	}
}

func TestLoonAutoDetectionAndHysteria2RenderingAcrossAllEntrypoints(t *testing.T) {
	setupClientsAPITestDB(t)
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()
	t.Cleanup(distribution.ResetAllowedUACacheForTest)

	sub := setupLoonHY2SubscriptionFixture(t, "elexfree", "loon-hy2-token")

	// Also attach a subMod script to verify Clash bridge scripts run before native Loon encoding.
	script := models.Script{
		Name:    "rename-vless-for-loon",
		Content: `function subMod(text) { return text.replace("pstar-jp-vless", "pstar-jp-vless-mod"); }`,
	}
	if err := script.Add(); err != nil {
		t.Fatalf("add script: %v", err)
	}
	if err := sub.AddScripts([]int{script.ID}); err != nil {
		t.Fatalf("bind script: %v", err)
	}

	s := distribution.New(database.DB, "loon-dist-key")
	if err := s.Migrate(); err != nil {
		t.Fatalf("migrate distribution: %v", err)
	}
	creds, err := s.Issue(context.Background(), distribution.IssueInput{
		Name:           "LoonUser",
		SubscriptionID: sub.ID,
		Count:          1,
	})
	if err != nil {
		t.Fatalf("issue credential: %v", err)
	}
	city := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/c/", GetClient)
	r.GET("/paraspace/*action", GetLegacyParaspaceClient)
	r.GET("/d/:token", func(c *gin.Context) {
		distributionClient(c, s, func(string) (geoip.CityLocation, error) { return city, nil })
	})

	cases := []struct {
		name       string
		path       string
		ua         string
		wantExt    string
		expectYAML bool
	}{
		{
			name:    "/c/ auto-detects Loon macOS UA",
			path:    "/c/?token=loon-hy2-token",
			ua:      "Loon/1030 CFNetwork/3896.100.1.1.1 Darwin/27.0.0 Platform/macOS",
			wantExt: ".conf",
		},
		{
			name:    "/paraspace/* auto-detects Loon iOS UA",
			path:    "/paraspace/elextest/loon-hy2-token",
			ua:      "Loon/1014 CFNetwork/3896.300.71.2.4 Darwin/27.3.0",
			wantExt: ".conf",
		},
		{
			name:    "/paraspace/* honors ?target=loon",
			path:    "/paraspace/elextest/loon-hy2-token?target=loon",
			ua:      "v2rayN/7.24.9",
			wantExt: ".conf",
		},
		{
			name:    "/paraspace/* honors ?flag=loon",
			path:    "/paraspace/elextest/loon-hy2-token?flag=loon",
			ua:      "Shadowrocket/2556 CFNetwork/1568.200.51 Darwin/24.1.0",
			wantExt: ".conf",
		},
		{
			name:       "/paraspace/* ?clash=1 still overrides Loon UA",
			path:       "/paraspace/elextest/loon-hy2-token?clash=1",
			ua:         "Loon/1014 CFNetwork/3896.300.71.2.4 Darwin/27.3.0",
			wantExt:    ".yaml",
			expectYAML: true,
		},
		{
			name:    "/d/:token auto-detects Loon UA",
			path:    "/d/" + creds[0].Token,
			ua:      "Loon/869 CFNetwork/1568.200.51 Darwin/24.1.0",
			wantExt: ".conf",
		},
		{
			name:    "/d/:token honors ?target=loon",
			path:    "/d/" + creds[0].Token + "?target=loon",
			ua:      "Shadowrocket/2556 CFNetwork/1568.200.51 Darwin/24.1.0",
			wantExt: ".conf",
		},
		{
			name:    "/d/:token honors ?flag=loon",
			path:    "/d/" + creds[0].Token + "?flag=loon",
			ua:      "Shadowrocket/2556 CFNetwork/1568.200.51 Darwin/24.1.0",
			wantExt: ".conf",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil)
			req.Header.Set("User-Agent", tc.ua)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Header().Get("Content-Disposition"), tc.wantExt) {
				t.Errorf("Content-Disposition=%q want extension %q", rec.Header().Get("Content-Disposition"), tc.wantExt)
			}
			if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
				t.Errorf("Content-Type=%q want text/plain; charset=utf-8", got)
			}
			body := rec.Body.String()
			if tc.expectYAML {
				if !strings.Contains(body, "proxies:") || !strings.Contains(body, "ports: 20000-40000") {
					t.Fatalf("expected Clash YAML with ports, got:\n%s", body)
				}
				return
			}
			assertValidLoonHY2Body(t, body)
			if !strings.Contains(body, "pstar-jp-vless-mod") {
				t.Errorf("expected subMod script modification to flow into native Loon output:\n%s", body)
			}
		})
	}
}

func TestLoonSubcacheIsolationAcrossClients(t *testing.T) {
	setupClientsAPITestDB(t)
	setupLoonHY2SubscriptionFixture(t, "multi-client-sub", "shared-url-token")

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/c/", GetClient)
	r.GET("/paraspace/*action", GetLegacyParaspaceClient)

	for _, endpoint := range []string{"/c/?token=shared-url-token", "/paraspace/elextest/shared-url-token"} {
		t.Run(endpoint, func(t *testing.T) {
			subcache.ResetForTest()

			pull := func(ua string, gzipEnc bool) (*httptest.ResponseRecorder, string) {
				req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, nil)
				req.Header.Set("User-Agent", ua)
				if gzipEnc {
					req.Header.Set("Accept-Encoding", "gzip")
				}
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("ua=%q status=%d body=%q", ua, rec.Code, rec.Body.String())
				}
				if gzipEnc {
					if rec.Header().Get("Content-Encoding") != "gzip" {
						t.Fatalf("ua=%q expected gzip encoding", ua)
					}
					return rec, gunzipBody(t, rec.Body.Bytes())
				}
				return rec, rec.Body.String()
			}

			// 1. Loon gets native Loon lines (populate subcache with gzip).
			loonRec, loonBody := pull("Loon/869 CFNetwork/1568.200.51 Darwin/24.1.0", true)
			if !strings.Contains(loonRec.Header().Get("Content-Disposition"), ".conf") {
				t.Fatalf("Loon disposition=%q", loonRec.Header().Get("Content-Disposition"))
			}
			assertValidLoonHY2Body(t, loonBody)

			// 2. Clash Verge pulling the exact same URL gets Clash YAML (no Loon pollution).
			clashRec, clashBody := pull("clash-verge/v2.2.3", false)
			if !strings.Contains(clashRec.Header().Get("Content-Disposition"), ".yaml") || !strings.Contains(clashBody, "proxies:") || !strings.Contains(clashBody, "ports: 20000-40000") {
				t.Fatalf("Clash Verge got polluted output: disp=%q body=\n%s", clashRec.Header().Get("Content-Disposition"), clashBody)
			}

			// 3. Shadowrocket pulling the exact same URL gets Base64 URI list with mport & downmbps.
			srRec, srBody := pull("Shadowrocket/2556 CFNetwork/1568.200.51 Darwin/24.1.0", false)
			decodedSR, err := base64.StdEncoding.DecodeString(strings.TrimSpace(srBody))
			if err != nil {
				t.Fatalf("Shadowrocket did not get base64 v2ray payload: %v body=%q", err, srBody)
			}
			if !strings.Contains(srRec.Header().Get("Content-Disposition"), ".txt") || !strings.Contains(string(decodedSR), "mport=20000-40000") || !strings.Contains(string(decodedSR), "downmbps=150") {
				t.Fatalf("Shadowrocket payload mismatch: disp=%q decoded=\n%s", srRec.Header().Get("Content-Disposition"), string(decodedSR))
			}

			// 4. Surge pulling the exact same URL gets Surge .conf with MANAGED-CONFIG.
			surgeRec, surgeBody := pull("Surge iOS/3379", false)
			if !strings.Contains(surgeRec.Header().Get("Content-Disposition"), ".conf") || !strings.Contains(surgeBody, "#!MANAGED-CONFIG") || !strings.Contains(surgeBody, "port-hopping=20000-40000") {
				t.Fatalf("Surge payload mismatch: disp=%q body=\n%s", surgeRec.Header().Get("Content-Disposition"), surgeBody)
			}

			// 5. Stash/Clash pulling the exact same URL gets Clash YAML.
			stashRec, stashBody := pull("Stash/3.0.0 Clash/1.18.0", false)
			if !strings.Contains(stashRec.Header().Get("Content-Disposition"), ".yaml") || !strings.Contains(stashBody, "proxies:") {
				t.Fatalf("Stash payload mismatch: disp=%q body=\n%s", stashRec.Header().Get("Content-Disposition"), stashBody)
			}

			// 6. Second Loon pull hits subcache and still returns exact native Loon output.
			_, loonBody2 := pull("Loon/1030 CFNetwork/3896.100.1.1.1 Darwin/27.0.0 Platform/macOS", false)
			if loonBody2 != loonBody {
				t.Fatalf("Loon cache hit diverged:\ngot:\n%s\nwant:\n%s", loonBody2, loonBody)
			}
		})
	}
}

func TestLoonFallbackExpiredDecoyEmptyConfigAndSubStoreDelegation(t *testing.T) {
	t.Run("invalid and expired shares render native Loon fallback without Sub-Store", func(t *testing.T) {
		setupClientsAPITestDB(t)
		setupLoonHY2SubscriptionFixture(t, "expiring-loon-sub", "expiring-loon-token")
		expireClientSubscriptionShare(t, "expiring-loon-token")

		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.GET("/c/", GetClient)

		// Invalid token -> native Loon fallback node.
		reqInvalid := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=no-such-token", nil)
		reqInvalid.Header.Set("User-Agent", loonTestUA)
		recInvalid := httptest.NewRecorder()
		r.ServeHTTP(recInvalid, reqInvalid)
		if recInvalid.Code != http.StatusOK || !strings.Contains(recInvalid.Body.String(), "无效的分享链接") || !strings.Contains(recInvalid.Body.String(), "placeholder.invalid") {
			t.Fatalf("invalid share Loon fallback failed: status=%d body=%q", recInvalid.Code, recInvalid.Body.String())
		}

		// Expired token -> native Loon fallback node keeping original subscription filename.
		reqExpired := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=expiring-loon-token", nil)
		reqExpired.Header.Set("User-Agent", loonTestUA)
		recExpired := httptest.NewRecorder()
		r.ServeHTTP(recExpired, reqExpired)
		if recExpired.Code != http.StatusOK || !strings.Contains(recExpired.Body.String(), "订阅已过期") || !strings.Contains(recExpired.Body.String(), "placeholder.invalid") {
			t.Fatalf("expired share Loon fallback failed: status=%d body=%q", recExpired.Code, recExpired.Body.String())
		}
		if !strings.Contains(recExpired.Header().Get("Content-Disposition"), "expiring-loon-sub.conf") {
			t.Fatalf("expired share Loon Content-Disposition=%q", recExpired.Header().Get("Content-Disposition"))
		}
	})

	t.Run("empty subscription config still renders native Loon", func(t *testing.T) {
		setupClientsAPITestDB(t)
		sub := models.Subcription{
			Name:                  "no-clash-tpl-sub",
			Config:                "",
			RefreshUsageOnRequest: false,
		}
		if err := sub.Add(); err != nil {
			t.Fatalf("add sub: %v", err)
		}
		node := models.Node{
			Name:     "ycy-us-hy2 原生",
			LinkName: "ycy-us-hy2 原生",
			Link:     testLoonHY2Link,
			LinkHash: "empty-cfg-hy2",
			Protocol: "hysteria2",
			Source:   "manual",
		}
		if err := node.Add(); err != nil {
			t.Fatalf("add node: %v", err)
		}
		sub.Nodes = []models.Node{node}
		if err := sub.AddNode(); err != nil {
			t.Fatalf("bind node: %v", err)
		}
		share := models.SubscriptionShare{
			SubscriptionID: sub.ID,
			Token:          "empty-cfg-token",
			Name:           "empty cfg share",
			ExpireType:     models.ExpireTypeNever,
			Enabled:        true,
		}
		if err := share.Add(); err != nil {
			t.Fatalf("add share: %v", err)
		}

		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.GET("/c/", GetClient)
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=empty-cfg-token", nil)
		req.Header.Set("User-Agent", loonTestUA)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `Hysteria2,198.51.100.220,443,"test-hy2-pass"`) {
			t.Fatalf("empty config Loon failed: status=%d body=%q", rec.Code, rec.Body.String())
		}
	})

	t.Run("decoy rule renders native Loon decoy nodes", func(t *testing.T) {
		_, _, _, _ = setupDecoyAPITestEnv(t)
		restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
			return "🇺🇸 美国", nil
		})
		defer restoreGeo()

		rule := models.DecoyRule{
			Name:                "loon-ip-decoy",
			Enabled:             true,
			Priority:            1,
			ScopeType:           models.DecoyScopeAll,
			MatchType:           models.DecoyMatchIPCIDR,
			IPList:              "203.0.113.55",
			TargetType:          models.DecoyTargetGroups,
			TargetGroups:        []string{"蜜罐池"},
			UpdateIntervalHours: 48,
		}
		if err := database.DB.Create(&rule).Error; err != nil {
			t.Fatalf("create decoy rule: %v", err)
		}
		if err := models.InitDecoyRulesCache(); err != nil {
			t.Fatalf("init decoy cache: %v", err)
		}

		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.GET("/paraspace/*action", GetLegacyParaspaceClient)

		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/paraspace/elextest/ck17dk3zy13x7rkn", nil)
		req.RemoteAddr = "203.0.113.55:44444"
		req.Header.Set("User-Agent", loonTestUA)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("decoy Loon status=%d body=%q", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, "Decoy-Group-Node") || strings.Contains(body, "Real-HK-Pro") {
			t.Fatalf("decoy Loon leaked real nodes or missed decoy node:\n%s", body)
		}
		if rec.Header().Get("profile-update-interval") != "48" {
			t.Fatalf("decoy Loon interval=%q want 48", rec.Header().Get("profile-update-interval"))
		}
	})

	t.Run("Sub-Store delegation only when enabled and allowing loon", func(t *testing.T) {
		setupClientsAPITestDB(t)
		setupLoonHY2SubscriptionFixture(t, "substore-toggle-sub", "substore-toggle-token")

		subStoreCalls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			subStoreCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":{"par_res":"from-substore-sidecar"}}`))
		}))
		defer server.Close()

		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.GET("/c/", GetClient)

		// Sub-Store configured for quanx only -> Loon still uses native Go encoder without calling Sub-Store.
		saveSubStoreSettings(t, server.URL, []string{"quanx"})
		reqNative := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=substore-toggle-token", nil)
		reqNative.Header.Set("User-Agent", loonTestUA)
		recNative := httptest.NewRecorder()
		r.ServeHTTP(recNative, reqNative)
		if recNative.Code != http.StatusOK || subStoreCalls != 0 {
			t.Fatalf("expected native Loon when Sub-Store excludes loon: status=%d calls=%d body=%q", recNative.Code, subStoreCalls, recNative.Body.String())
		}
		assertValidLoonHY2Body(t, recNative.Body.String())

		// Sub-Store configured with loon allowed -> Loon delegates to Sub-Store and subcache does not serve stale native entry.
		saveSubStoreSettings(t, server.URL, []string{"loon"})
		reqSidecar := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=substore-toggle-token", nil)
		reqSidecar.Header.Set("User-Agent", loonTestUA)
		recSidecar := httptest.NewRecorder()
		r.ServeHTTP(recSidecar, reqSidecar)
		if recSidecar.Code != http.StatusOK || subStoreCalls != 1 || recSidecar.Body.String() != "from-substore-sidecar" {
			t.Fatalf("expected Sub-Store delegation when loon is allowed: status=%d calls=%d body=%q", recSidecar.Code, subStoreCalls, recSidecar.Body.String())
		}
	})
}

func TestAutoUAFallbackAcrossAllEntrypoints(t *testing.T) {
	setupClientsAPITestDB(t)
	disableSubStoreOnCleanup(t)
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()
	t.Cleanup(distribution.ResetAllowedUACacheForTest)

	sub := setupLoonHY2SubscriptionFixture(t, "fallback-matrix-sub", "fallback-matrix-token")
	s := distribution.New(database.DB, "fallback-dist-key")
	if err := s.Migrate(); err != nil {
		t.Fatalf("migrate distribution: %v", err)
	}
	creds, err := s.Issue(context.Background(), distribution.IssueInput{
		Name:           "FallbackUser",
		SubscriptionID: sub.ID,
		Count:          1,
	})
	if err != nil {
		t.Fatalf("issue credential: %v", err)
	}
	city := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/c/", GetClient)
	r.GET("/paraspace/*action", GetLegacyParaspaceClient)
	r.GET("/d/:token", func(c *gin.Context) {
		distributionClient(c, s, func(string) (geoip.CityLocation, error) { return city, nil })
	})

	endpoints := []string{
		"/d/" + creds[0].Token,
		"/c/?token=fallback-matrix-token",
		"/paraspace/elextest/fallback-matrix-token",
	}

	for _, ep := range endpoints {
		for _, ua := range []string{"Stash/3.1.0", "Stash/3.0.0 Clash/1.18.0", "Egern/1.8.0"} {
			resetDistributionRateLimitsForTest()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, ep, nil)
			req.Header.Set("User-Agent", ua)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "proxies:") {
				t.Fatalf("ep=%s ua=%q: status=%d want 200 Clash YAML, body=%q", ep, ua, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Header().Get("Content-Disposition"), ".yaml") {
				t.Fatalf("ep=%s ua=%q: Content-Disposition=%q want .yaml", ep, ua, rec.Header().Get("Content-Disposition"))
			}
		}

		for _, ua := range []string{"sing-box/1.15.0", "Quantumult%20X/1.5.2", "Surfboard/2.25.0"} {
			resetDistributionRateLimitsForTest()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, ep, nil)
			req.Header.Set("User-Agent", ua)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("ep=%s ua=%q: status=%d want 200, body=%q", ep, ua, rec.Code, rec.Body.String())
			}
			decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(rec.Body.String()))
			if decErr != nil || !strings.Contains(string(decoded), "hysteria2://") {
				t.Fatalf("ep=%s ua=%q: expected base64 URI list, err=%v body=%q", ep, ua, decErr, rec.Body.String())
			}
		}
	}

	// Verify /d/:token recorded "allowed" for all 6 auto-UA pulls above.
	var allowedCount int64
	if err := database.DB.Model(&distribution.Visit{}).Where("credential_id = ? AND result = ?", creds[0].ID, "allowed").Count(&allowedCount).Error; err != nil || allowedCount != 6 {
		t.Fatalf("expected 6 allowed visits on /d/:token, got %d err=%v", allowedCount, err)
	}

	// With Sub-Store enabled for stash and egern, all 3 entrypoints delegate Stash/Egern to Sub-Store.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var payload struct {
			Client string `json:"client"`
		}
		_ = json.NewDecoder(req.Body).Decode(&payload)
		parRes := "proxies:\n  - name: sidecar-" + strings.ToLower(payload.Client) + "\n    type: ss\n    server: 198.51.100.2\n    port: 443\n"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]string{"par_res": parRes},
		})
	}))
	defer server.Close()
	saveSubStoreSettings(t, server.URL, []string{"stash", "egern"})

	for _, ep := range endpoints {
		for _, tc := range []struct {
			ua         string
			wantMarker string
		}{
			{"Stash/3.1.0", "sidecar-stash"},
			{"Stash/3.0.0 Clash/1.18.0", "sidecar-stash"},
			{"Egern/1.8.0", "sidecar-egern"},
		} {
			resetDistributionRateLimitsForTest()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, ep, nil)
			req.Header.Set("User-Agent", tc.ua)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.wantMarker) {
				t.Fatalf("substore enabled ep=%s ua=%q: status=%d body=%q want %q", ep, tc.ua, rec.Code, rec.Body.String(), tc.wantMarker)
			}
		}
	}
}
