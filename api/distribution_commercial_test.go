package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sublink/config"
	"sublink/database"
	"sublink/models"
	"sublink/services/distribution"
	"sublink/services/geoip"

	"github.com/gin-gonic/gin"
)

func signIntegrationRequest(secret, timestamp, nonce string, body []byte, withPrefix bool) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write([]byte(nonce))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))
	if withPrefix {
		return "sha256=" + sig
	}
	return sig
}

func TestDistributionPublicHeadersIPRateLimitAndPublicSettings(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	s, _ := distributionFixture(t)
	_ = s
	r := gin.New()
	r.GET("/d/:token", DistributionPublicHeaders, func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})
	r.GET("/api/public/distribution/settings", DistributionPublicHeaders, DistributionPublicSettings)

	// /d/:token should enforce 30 req/min/IP (tightened from 120).
	for i := 1; i <= 31; i++ {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/d/testtoken", nil)
		req.RemoteAddr = "203.0.113.10:12345"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if i <= 30 && rec.Code != http.StatusOK {
			t.Fatalf("pull request %d: got status %d, want 200", i, rec.Code)
		}
		if i == 31 {
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
				t.Fatalf("pull request 31: got status %d retry-after=%q, want 429", rec.Code, rec.Header().Get("Retry-After"))
			}
		}
	}

	// Portal public settings should stay at 30 req/min/IP and expose free cap & window fields.
	for i := 1; i <= 31; i++ {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/public/distribution/settings", nil)
		req.RemoteAddr = "203.0.113.11:12345"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if i == 1 {
			if rec.Code != http.StatusOK {
				t.Fatalf("public settings status=%d body=%s", rec.Code, rec.Body.String())
			}
			var payload struct {
				Code int `json:"code"`
				Data struct {
					FreeMaxCapDays      int `json:"free_max_cap_days"`
					FreeRenewWindowDays int `json:"free_renew_window_days"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Data.FreeMaxCapDays != 10 || payload.Data.FreeRenewWindowDays != 3 {
				t.Fatalf("unexpected public settings: %+v", payload.Data)
			}
		}
		if i <= 30 && rec.Code != http.StatusOK {
			t.Fatalf("portal request %d: got status %d, want 200", i, rec.Code)
		}
		if i == 31 && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("portal request 31: got status %d, want 429", rec.Code)
		}
	}
}

func TestDistributionPerCredentialRateLimitsAnd5xxRollback(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	s, cred := distributionFixture(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	city := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}

	// HEAD probes must never consume per-credential quota.
	for i := 0; i < 10; i++ {
		rec := pullDistribution(s, cred.Token, http.MethodHead, "Clash/1.0", "clash", city)
		if rec.Code != http.StatusOK {
			t.Fatalf("HEAD %d: status=%d", i, rec.Code)
		}
	}

	// 5xx server render failures must roll back and not consume quota.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"par_res":"[Proxy]\nDIRECT = direct\n"}}`))
	}))
	defer server.Close()
	saveSubStoreSettings(t, server.URL, []string{"loon"})
	for i := 0; i < 8; i++ {
		rec := pullDistribution(s, cred.Token, http.MethodGet, "Loon/1.0", "loon", city)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on empty conversion %d, got %d", i, rec.Code)
		}
	}

	// 6 pulls within 1 minute should all succeed; 7th must return 429 with Retry-After and NOT 200 placeholder nodes.
	for i := 1; i <= 6; i++ {
		rec := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
		if rec.Code != http.StatusOK {
			t.Fatalf("1m pull %d failed: status=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	blocked1m := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if blocked1m.Code != http.StatusTooManyRequests {
		t.Fatalf("7th pull in 1m: status=%d, want 429", blocked1m.Code)
	}
	if blocked1m.Header().Get("Retry-After") == "" || strings.Contains(blocked1m.Body.String(), "placeholder.invalid") {
		t.Fatalf("429 response missing Retry-After or returned placeholder nodes: headers=%v body=%s", blocked1m.Header(), blocked1m.Body.String())
	}

	// Advance past 1 minute: 6 more pulls succeed (total 12 in 10m), then 10m window blocks.
	now = now.Add(61 * time.Second)
	for i := 1; i <= 6; i++ {
		rec := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
		if rec.Code != http.StatusOK {
			t.Fatalf("second 1m batch pull %d failed: status=%d", i, rec.Code)
		}
	}
	// Advance another 61s so 1m window is clear, but 10m window still has 12 pulls.
	now = now.Add(61 * time.Second)
	blocked10m := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if blocked10m.Code != http.StatusTooManyRequests || blocked10m.Header().Get("Retry-After") == "" {
		t.Fatalf("13th pull in 10m: status=%d retry=%q, want 429", blocked10m.Code, blocked10m.Header().Get("Retry-After"))
	}

	// Advance past 10m window in three batches to reach 30 pulls in 24h (already have 12 -> need 18 more).
	for batch := 0; batch < 3; batch++ {
		now = now.Add(11 * time.Minute)
		for i := 1; i <= 6; i++ {
			rec := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
			if rec.Code != http.StatusOK {
				t.Fatalf("24h batch %d pull %d failed: status=%d", batch, i, rec.Code)
			}
		}
	}

	// Advance 15m so both 1m and 10m windows are completely empty, but 24h window has 30 pulls.
	now = now.Add(15 * time.Minute)
	blocked24h := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if blocked24h.Code != http.StatusTooManyRequests || blocked24h.Header().Get("Retry-After") == "" {
		t.Fatalf("31st pull in 24h: status=%d retry=%q, want 429", blocked24h.Code, blocked24h.Header().Get("Retry-After"))
	}

	// Advance past 24h from the first batch: pulls should recover cleanly.
	now = time.Date(2026, 6, 2, 12, 0, 1, 0, time.UTC)
	recovered := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if recovered.Code != http.StatusOK {
		t.Fatalf("post-24h pull failed: status=%d", recovered.Code)
	}
}

func TestDistributionTieredUpdateIntervalAndSurgeManagedConfig(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	s, cred := distributionFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	city := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}

	cfg, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Domain = "sub.example"
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	checkInterval := func(label string, token string, loc geoip.CityLocation, wantHours int) {
		t.Helper()
		resetDistributionRateLimitsForTest()
		clashRec := pullDistribution(s, token, http.MethodGet, "Clash/1.0", "clash", loc)
		if clashRec.Code != http.StatusOK {
			t.Fatalf("%s clash status=%d", label, clashRec.Code)
		}
		if got := clashRec.Header().Get("profile-update-interval"); got != strconv.Itoa(wantHours) {
			t.Fatalf("%s clash profile-update-interval=%q, want %d", label, got, wantHours)
		}
		surgeRec := pullDistribution(s, token, http.MethodGet, "Surge/5.0", "surge", loc)
		if surgeRec.Code != http.StatusOK {
			t.Fatalf("%s surge status=%d", label, surgeRec.Code)
		}
		if got := surgeRec.Header().Get("profile-update-interval"); got != strconv.Itoa(wantHours) {
			t.Fatalf("%s surge profile-update-interval=%q, want %d", label, got, wantHours)
		}
		wantManaged := fmt.Sprintf("interval=%d strict=false", wantHours*3600)
		if !strings.Contains(surgeRec.Body.String(), wantManaged) {
			t.Fatalf("%s surge body missing %q: %s", label, wantManaged, surgeRec.Body.String())
		}
	}

	// 1. Normal active trial (>48h remaining: 15d) -> 12h / 43200
	checkInterval("trial>48h", cred.Token, city, 12)

	// 2. Trial near expiry (remaining 36h <= 48h) -> 6h / 21600
	active, err := s.ByID(ctx, cred.ID)
	if err != nil || active.ExpiresAt == nil {
		t.Fatal("missing activated credential", err)
	}
	now = active.ExpiresAt.Add(-36 * time.Hour)
	checkInterval("trial<=48h", cred.Token, city, 6)

	// 3. Notice state (expired) -> 2h / 7200
	now = active.ExpiresAt.Add(time.Hour)
	checkInterval("expired-notice", cred.Token, city, 2)

	// 4. Paid month (>48h remaining) -> 12h / 43200
	monthCards, err := s.CreateCards(ctx, distribution.CardInput{Name: "month", Kind: "month", Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, cred.Token, monthCards[0].Code, "api"); err != nil {
		t.Fatal(err)
	}
	checkInterval("paid-month>48h", cred.Token, city, 12)

	// 5. Paid month near expiry (remaining exactly 48h) -> 6h / 21600
	paidCred, err := s.ByID(ctx, cred.ID)
	if err != nil || paidCred.ExpiresAt == nil {
		t.Fatal(err)
	}
	now = paidCred.ExpiresAt.Add(-48 * time.Hour)
	checkInterval("paid-month==48h", cred.Token, city, 6)

	// 6. Notice state (country denied) -> 2h / 7200
	checkInterval("country-denied-notice", cred.Token, geoip.CityLocation{Country: "US"}, 2)

	// 7. Permanent -> 12h / 43200
	perm := true
	if _, err := s.UpdateCredential(ctx, cred.ID, distribution.CredentialPatch{Permanent: &perm}); err != nil {
		t.Fatal(err)
	}
	checkInterval("permanent", cred.Token, city, 12)

	// 8. Active free plan (even with 7 days > 48h remaining) -> 6h / 21600
	freeRows, err := s.Issue(ctx, distribution.IssueInput{Name: "FreeUser", SubscriptionID: cred.SubscriptionID, Count: 1, Plan: "free"})
	if err != nil {
		t.Fatal(err)
	}
	freeCards, err := s.CreateCards(ctx, distribution.CardInput{Name: "free-fixed", Kind: "free", Days: 7, Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, freeRows[0].Token, freeCards[0].Code, "api"); err != nil {
		t.Fatal(err)
	}
	checkInterval("active-free-7d", freeRows[0].Token, city, 6)
}

func TestDistributionProfileWebPageURLHeader(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	s, cred := distributionFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	city := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}

	cfg, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.PortalURL = "https://portal.example/renew"
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	wantURL := "https://portal.example/renew#token=" + strings.ToLower(cred.Token)

	// Uppercase token in URL should still emit lowercase 64-hex fragment and never ?token=.
	allowed := pullDistribution(s, strings.ToUpper(cred.Token), http.MethodGet, "Clash/1.0", "clash", city)
	if allowed.Code != http.StatusOK || allowed.Header().Get("profile-web-page-url") != wantURL {
		t.Fatalf("allowed profile-web-page-url=%q, want %q", allowed.Header().Get("profile-web-page-url"), wantURL)
	}
	if strings.Contains(allowed.Header().Get("profile-web-page-url"), "?token=") {
		t.Fatalf("profile-web-page-url leaked query parameter")
	}

	// Region denied (notice) should still include profile-web-page-url.
	_ = pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", geoip.CityLocation{Key: "CN:2", Country: "CN", City: "苏州"})
	denied := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", geoip.CityLocation{Key: "CN:3", Country: "CN", City: "杭州"})
	if denied.Code != http.StatusOK || denied.Header().Get("profile-web-page-url") != wantURL {
		t.Fatalf("region_denied profile-web-page-url=%q, want %q", denied.Header().Get("profile-web-page-url"), wantURL)
	}

	// Expired notice should include profile-web-page-url.
	active, _ := s.ByID(ctx, cred.ID)
	now = active.ExpiresAt.Add(time.Hour)
	expired := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if expired.Code != http.StatusOK || expired.Header().Get("profile-web-page-url") != wantURL {
		t.Fatalf("expired profile-web-page-url=%q, want %q", expired.Header().Get("profile-web-page-url"), wantURL)
	}

	// Disabled (inactive) notice should include profile-web-page-url.
	disabled := "disabled"
	if _, err := s.UpdateCredential(ctx, cred.ID, distribution.CredentialPatch{Status: &disabled}); err != nil {
		t.Fatal(err)
	}
	inactive := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if inactive.Code != http.StatusOK || inactive.Header().Get("profile-web-page-url") != wantURL {
		t.Fatalf("inactive profile-web-page-url=%q, want %q", inactive.Header().Get("profile-web-page-url"), wantURL)
	}

	// Revoked credential must NOT emit profile-web-page-url.
	revokedStatus := "revoked"
	if _, err := s.UpdateCredential(ctx, cred.ID, distribution.CredentialPatch{Status: &revokedStatus}); err != nil {
		t.Fatal(err)
	}
	revoked := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if revoked.Code != http.StatusOK || revoked.Header().Get("profile-web-page-url") != "" {
		t.Fatalf("revoked emitted profile-web-page-url=%q, want empty", revoked.Header().Get("profile-web-page-url"))
	}

	// Unknown token must NOT emit profile-web-page-url.
	unknown := pullDistribution(s, strings.Repeat("f", 64), http.MethodGet, "Clash/1.0", "clash", city)
	if unknown.Code != http.StatusOK || unknown.Header().Get("profile-web-page-url") != "" {
		t.Fatalf("unknown token emitted profile-web-page-url=%q, want empty", unknown.Header().Get("profile-web-page-url"))
	}

	// When PortalURL is empty, fallback resolves full https://<host>/#token=<hex>.
	rows, err := s.Issue(ctx, distribution.IssueInput{Name: "RelativePortal", SubscriptionID: cred.SubscriptionID, Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	cfg.PortalURL = ""
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	relResp := pullDistribution(s, rows[0].Token, http.MethodGet, "Clash/1.0", "clash", city)
	wantRel := "https://distribution.test/#token=" + strings.ToLower(rows[0].Token)
	if relResp.Header().Get("profile-web-page-url") != wantRel {
		t.Fatalf("relative portal fallback=%q, want %q", relResp.Header().Get("profile-web-page-url"), wantRel)
	}
}

func TestDistributionExposeExpiryHeader(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	s, cred := distributionFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("subscription-userinfo", "upload=111; download=222; total=99999; expire=1999999999")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	if err := s.DB.AutoMigrate(&models.Airport{}); err != nil {
		t.Fatal(err)
	}
	airport := models.Airport{Name: "ExposeExpiryAirport", URL: upstream.URL, Enabled: true, FetchUsageInfo: true, UsageUpload: 11, UsageDownload: 22, UsageTotal: 33}
	if err := s.DB.Create(&airport).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.InitAirportCache(); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&models.Node{}).Where("name = ?", "distribution-node").Updates(map[string]any{"source": airport.Name, "source_id": airport.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.InitNodeCache(); err != nil {
		t.Fatal(err)
	}
	sub := models.Subcription{ID: cred.SubscriptionID}
	if err := sub.Find(); err != nil {
		t.Fatal(err)
	}
	sub.RefreshUsageOnRequest = true
	if err := sub.Update(); err != nil {
		t.Fatal(err)
	}

	cfg, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ExposeExpiry = true
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	city := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}

	// Normal allowed delivery: hides upstream airport quota and emits credential expiry.
	resp := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if resp.Code != http.StatusOK {
		t.Fatalf("allowed status=%d", resp.Code)
	}
	active, err := s.ByID(ctx, cred.ID)
	if err != nil || active.ExpiresAt == nil {
		t.Fatal("missing expiry", err)
	}
	wantHeader := fmt.Sprintf("upload=0; download=0; total=0; expire=%d", active.ExpiresAt.Unix())
	if got := resp.Header().Get("subscription-userinfo"); got != wantHeader {
		t.Fatalf("allowed subscription-userinfo=%q, want %q", got, wantHeader)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("ExposeExpiry should shield upstream usage fetch, got %d requests", upstreamHits.Load())
	}

	// HEAD, Mozilla, and country_denied must NOT emit subscription-userinfo even with ExposeExpiry=true.
	for _, tc := range []struct {
		method, ua string
		loc        geoip.CityLocation
	}{
		{http.MethodHead, "Clash/1.0", city},
		{http.MethodGet, "Mozilla/5.0", city},
		{http.MethodGet, "Clash/1.0", geoip.CityLocation{Country: "US"}},
	} {
		r := pullDistribution(s, cred.Token, tc.method, tc.ua, "clash", tc.loc)
		if got := r.Header().Get("subscription-userinfo"); got != "" {
			t.Fatalf("%s %s %s emitted subscription-userinfo=%q, want empty", tc.method, tc.ua, tc.loc.Country, got)
		}
	}

	// Expired notice with ExposeExpiry=true MUST emit credential expiry.
	now = active.ExpiresAt.Add(time.Hour)
	expired := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if expired.Code != http.StatusOK || expired.Header().Get("subscription-userinfo") != wantHeader {
		t.Fatalf("expired subscription-userinfo=%q, want %q", expired.Header().Get("subscription-userinfo"), wantHeader)
	}

	// Permanent credential with ExposeExpiry=true emits zero usage with no expire.
	perm := true
	if _, err := s.UpdateCredential(ctx, cred.ID, distribution.CredentialPatch{Permanent: &perm}); err != nil {
		t.Fatal(err)
	}
	resetDistributionRateLimitsForTest()
	permResp := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "clash", city)
	if permResp.Code != http.StatusOK || permResp.Header().Get("subscription-userinfo") != "upload=0; download=0; total=0" {
		t.Fatalf("permanent subscription-userinfo=%q, want zero usage without expire", permResp.Header().Get("subscription-userinfo"))
	}
}

func TestDistributionSingBoxDirectRuleInjection(t *testing.T) {
	input := []byte(`{
		"outbounds": [
			{"type": "shadowsocks", "tag": "proxy", "server": "example.com", "server_port": 443},
			{"type": "direct", "tag": "direct"}
		],
		"route": {
			"rules": [
				{"geosite": "cn", "outbound": "direct"}
			]
		}
	}`)
	for _, client := range []string{"singbox", "sing-box"} {
		out, err := distributionDirectRule(input, client, "sub.example")
		if err != nil {
			t.Fatalf("%s failed: %v", client, err)
		}
		var parsed struct {
			Route struct {
				Rules []map[string]any `json:"rules"`
			} `json:"route"`
		}
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("%s invalid JSON output: %v", client, err)
		}
		if len(parsed.Route.Rules) != 2 {
			t.Fatalf("%s expected 2 rules, got %+v", client, parsed.Route.Rules)
		}
		first := parsed.Route.Rules[0]
		domains, _ := first["domain"].([]any)
		if first["outbound"] != "direct" || len(domains) != 1 || domains[0] != "sub.example" {
			t.Fatalf("%s unexpected injected rule: %+v", client, first)
		}
	}

	// Custom direct tag without existing route object should create route.rules.
	noRoute := []byte(`{"outbounds":[{"type":"direct","tag":"DIRECT-CN"}]}`)
	out, err := distributionDirectRule(noRoute, "sing-box", "sub.example")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"DIRECT-CN"`) || !strings.Contains(string(out), `"sub.example"`) {
		t.Fatalf("unexpected custom tag output: %s", string(out))
	}

	// Missing direct outbound should leave body untouched.
	noDirect := []byte(`{"outbounds":[{"type":"shadowsocks","tag":"proxy"}]}`)
	out, err = distributionDirectRule(noDirect, "sing-box", "sub.example")
	if err != nil || string(out) != string(noDirect) {
		t.Fatalf("without direct outbound: err=%v out=%s", err, string(out))
	}
}

func TestDistributionIntegrationHMACAndGachaFlow(t *testing.T) {
	t.Setenv("SUBLINK_API_ENCRYPTION_KEY", "test-key")
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	setupClientsAPITestDB(t)
	createClientSubscriptionFixture(t, writeTestClashTemplate(t), writeTestSurgeTemplate(t), "free-pool", "free-share", "FreeNode")
	var freeSub models.Subcription
	if err := database.DB.Where("name = ?", "free-pool").First(&freeSub).Error; err != nil {
		t.Fatal(err)
	}

	store := distribution.New(database.DB, config.GetAPIEncryptionKey())
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return now }
	store.RollFree = func(drawCount, pityCount int, nextMinFour bool) (int, int, []int) {
		return 5, 3, []int{2, 0, 3}
	}

	ctx := context.Background()
	cfg, err := store.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.FreeSubscriptionID = freeSub.ID
	if err := store.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	creds, err := store.Issue(ctx, distribution.IssueInput{Name: "GachaUser", SubscriptionID: freeSub.ID, Count: 1, Plan: "free"})
	if err != nil {
		t.Fatal(err)
	}
	cards, err := store.CreateCards(ctx, distribution.CardInput{Name: "GachaCoin", Kind: "free", Days: 0, Count: 2})
	if err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.POST("/api/v1/distribution/settings/integration-secret", DistributionRotateIntegrationSecret)
	r.DELETE("/api/v1/distribution/settings/integration-secret", DistributionDisableIntegrationSecret)
	integration := r.Group("/api/v1/integration/distribution", DistributionPrivateHeaders, func(c *gin.Context) {
		distributionIntegrationAuth(c, store)
	})
	integration.POST("/eligibility", func(c *gin.Context) {
		distributionIntegrationEligibility(c, store)
	})
	integration.POST("/redeem", func(c *gin.Context) {
		distributionIntegrationRedeem(c, store)
	})

	doSigned := func(path, secret, ts, nonce, ip string, body []byte, withPrefix bool) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
		req.RemoteAddr = ip + ":12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Timestamp", ts)
		req.Header.Set("X-Nonce", nonce)
		if secret != "" {
			req.Header.Set("X-Signature", signIntegrationRequest(secret, ts, nonce, body, withPrefix))
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	eligBody, _ := json.Marshal(distribution.EligibilityInput{Link: creds[0].Token, Code: cards[0].Code})
	ts := strconv.FormatInt(now.Unix(), 10)

	// 1. Disabled integration secret must return 401.
	unauth := doSigned("/api/v1/integration/distribution/eligibility", "unused-secret", ts, "nonce-disabled-1", "198.51.100.1", eligBody, false)
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("disabled secret status=%d, want 401", unauth.Code)
	}

	// 2. Rotate secret via admin endpoint.
	rotReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/distribution/settings/integration-secret", nil)
	rotRec := httptest.NewRecorder()
	r.ServeHTTP(rotRec, rotReq)
	if rotRec.Code != http.StatusOK {
		t.Fatalf("rotate secret status=%d body=%s", rotRec.Code, rotRec.Body.String())
	}
	var rotResp struct {
		Data struct {
			Secret             string `json:"secret"`
			IntegrationEnabled bool   `json:"integration_enabled"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rotRec.Body.Bytes(), &rotResp); err != nil {
		t.Fatal(err)
	}
	secret := rotResp.Data.Secret
	if len(secret) != 64 || !rotResp.Data.IntegrationEnabled {
		t.Fatalf("unexpected rotate response: %+v", rotResp.Data)
	}

	// 3. Invalid signature must return 401 and NOT burn the nonce.
	badSig := doSigned("/api/v1/integration/distribution/eligibility", "wrong-secret", ts, "nonce-reuse-check", "198.51.100.1", eligBody, false)
	if badSig.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status=%d, want 401", badSig.Code)
	}

	// 4. Valid pure hex signature with same nonce succeeds.
	okElig := doSigned("/api/v1/integration/distribution/eligibility", secret, ts, "nonce-reuse-check", "198.51.100.1", eligBody, false)
	if okElig.Code != http.StatusOK {
		t.Fatalf("valid eligibility status=%d body=%s", okElig.Code, okElig.Body.String())
	}
	var eligResp struct {
		Data distribution.EligibilityResult `json:"data"`
	}
	if err := json.Unmarshal(okElig.Body.Bytes(), &eligResp); err != nil {
		t.Fatal(err)
	}
	if !eligResp.Data.Eligible || eligResp.Data.Reason != "ok" || eligResp.Data.CardKind != "free" {
		t.Fatalf("unexpected eligibility: %+v", eligResp.Data)
	}

	// 5. Replaying the same nonce within 10 minutes must be rejected with 401.
	replay := doSigned("/api/v1/integration/distribution/eligibility", secret, ts, "nonce-reuse-check", "198.51.100.1", eligBody, false)
	if replay.Code != http.StatusUnauthorized {
		t.Fatalf("replay status=%d, want 401", replay.Code)
	}

	// 6. Expired (>300s) and future (>300s) timestamps must be rejected with 401.
	expiredTS := strconv.FormatInt(now.Unix()-301, 10)
	futureTS := strconv.FormatInt(now.Unix()+301, 10)
	if rec := doSigned("/api/v1/integration/distribution/eligibility", secret, expiredTS, "nonce-expired-ts", "198.51.100.1", eligBody, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired timestamp status=%d, want 401", rec.Code)
	}
	if rec := doSigned("/api/v1/integration/distribution/eligibility", secret, futureTS, "nonce-future-ts", "198.51.100.1", eligBody, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("future timestamp status=%d, want 401", rec.Code)
	}

	// 7. Short nonce (<8 chars) rejected with 401; oversized body (>16KB) rejected.
	if rec := doSigned("/api/v1/integration/distribution/eligibility", secret, ts, "short", "198.51.100.1", eligBody, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("short nonce status=%d, want 401", rec.Code)
	}
	bigBody := bytes.Repeat([]byte("a"), 16385)
	if rec := doSigned("/api/v1/integration/distribution/eligibility", secret, ts, "nonce-oversized-body", "198.51.100.1", bigBody, false); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status=%d, want 413", rec.Code)
	}

	// 8. Redeem gacha card using sha256= prefixed signature.
	redeemBody, _ := json.Marshal(map[string]string{"link": creds[0].Token, "code": cards[0].Code})
	redeemRec := doSigned("/api/v1/integration/distribution/redeem", secret, ts, "nonce-redeem-gacha-1", "198.51.100.1", redeemBody, true)
	if redeemRec.Code != http.StatusOK {
		t.Fatalf("redeem status=%d body=%s", redeemRec.Code, redeemRec.Body.String())
	}
	var redeemResp struct {
		Data distribution.Redemption `json:"data"`
	}
	if err := json.Unmarshal(redeemRec.Body.Bytes(), &redeemResp); err != nil {
		t.Fatal(err)
	}
	if redeemResp.Data.Source != "integration" || redeemResp.Data.GrantedDays != 5 || redeemResp.Data.GachaTier != 3 || len(redeemResp.Data.GachaShots) != 3 {
		t.Fatalf("unexpected gacha redeem output: %+v", redeemResp.Data)
	}

	// 9. With 5 days remaining (>3d window), second gacha card should report free_window_not_open and not burn card.
	eligBody2, _ := json.Marshal(distribution.EligibilityInput{Link: creds[0].Token, Code: cards[1].Code})
	eligRec2 := doSigned("/api/v1/integration/distribution/eligibility", secret, ts, "nonce-elig-window-2", "198.51.100.1", eligBody2, true)
	if eligRec2.Code != http.StatusOK {
		t.Fatalf("eligibility 2 status=%d", eligRec2.Code)
	}
	var eligResp2 struct {
		Data distribution.EligibilityResult `json:"data"`
	}
	if err := json.Unmarshal(eligRec2.Body.Bytes(), &eligResp2); err != nil {
		t.Fatal(err)
	}
	if eligResp2.Data.Eligible || eligResp2.Data.Reason != string(distribution.FreeWindowNotOpen) {
		t.Fatalf("expected free_window_not_open, got %+v", eligResp2.Data)
	}

	// 10. Advance 11 minutes: previous nonce expired from replay cache and can be accepted if signed with fresh timestamp.
	now = now.Add(11 * time.Minute)
	tsLater := strconv.FormatInt(now.Unix(), 10)
	afterTTL := doSigned("/api/v1/integration/distribution/eligibility", secret, tsLater, "nonce-reuse-check", "198.51.100.2", eligBody2, false)
	if afterTTL.Code != http.StatusOK {
		t.Fatalf("nonce after TTL should succeed, status=%d", afterTTL.Code)
	}

	// 11. Integration IP rate limit: 60/min allowed, 61st returns 429.
	for i := 1; i <= 61; i++ {
		rec := doSigned("/api/v1/integration/distribution/eligibility", secret, tsLater, fmt.Sprintf("nonce-rate-%03d", i), "198.51.100.99", eligBody2, false)
		if i <= 60 && rec.Code != http.StatusOK {
			t.Fatalf("integration rate req %d: status=%d, want 200", i, rec.Code)
		}
		if i == 61 && (rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "") {
			t.Fatalf("integration rate req 61: status=%d retry=%q, want 429", rec.Code, rec.Header().Get("Retry-After"))
		}
	}

	// 12. Disable integration secret via admin endpoint -> subsequent signed request returns 401.
	delReq := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/distribution/settings/integration-secret", nil)
	delRec := httptest.NewRecorder()
	r.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("disable secret status=%d", delRec.Code)
	}
	afterDisable := doSigned("/api/v1/integration/distribution/eligibility", secret, tsLater, "nonce-after-disable", "198.51.100.3", eligBody2, false)
	if afterDisable.Code != http.StatusUnauthorized {
		t.Fatalf("after disable status=%d, want 401", afterDisable.Code)
	}
}

func TestDistributionAxisNowRealIPPriority(t *testing.T) {
	r := gin.New()
	r.RemoteIPHeaders = []string{"X-Real-IP", "X-Forwarded-For"}
	if err := r.SetTrustedProxies([]string{"127.0.0.1", "10.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	r.GET("/ip", func(c *gin.Context) {
		c.String(http.StatusOK, c.ClientIP())
	})

	// Trusted proxy with both X-Real-IP and X-Forwarded-For must prefer X-Real-IP.
	req1 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/ip", nil)
	req1.RemoteAddr = "127.0.0.1:43210"
	req1.Header.Set("X-Real-IP", "114.114.114.114")
	req1.Header.Set("X-Forwarded-For", "8.8.8.8, 1.1.1.1")
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)
	if rec1.Body.String() != "114.114.114.114" {
		t.Fatalf("X-Real-IP priority failed: got %q, want 114.114.114.114", rec1.Body.String())
	}

	// Trusted proxy without X-Real-IP must smoothly fall back to X-Forwarded-For.
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/ip", nil)
	req2.RemoteAddr = "127.0.0.1:43210"
	req2.Header.Set("X-Forwarded-For", "223.5.5.5, 10.0.0.1")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Body.String() != "223.5.5.5" {
		t.Fatalf("X-Forwarded-For fallback failed: got %q, want 223.5.5.5", rec2.Body.String())
	}

	// Untrusted peer must ignore spoofed X-Real-IP / X-Forwarded-For headers.
	req3 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/ip", nil)
	req3.RemoteAddr = "198.51.100.9:54321"
	req3.Header.Set("X-Real-IP", "114.114.114.114")
	req3.Header.Set("X-Forwarded-For", "223.5.5.5")
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, req3)
	if rec3.Body.String() != "198.51.100.9" {
		t.Fatalf("untrusted peer header was trusted: got %q, want 198.51.100.9", rec3.Body.String())
	}
}
