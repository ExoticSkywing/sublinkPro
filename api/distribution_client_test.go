package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sublink/database"
	"sublink/models"
	"sublink/services/distribution"
	"sublink/services/geoip"
	"sublink/services/subcache"

	"github.com/gin-gonic/gin"
)

const loonTestUA = "Loon/975 CFNetwork/1402.0.4 Darwin/22.2.0"

func TestDistributionOneCityLimitAcrossClients(t *testing.T) {
	for _, client := range []struct{ ua, format string }{
		{loonTestUA, "loon"}, {"Clash/1.0", "clash"}, {"Shadowrocket/1.0", "v2ray"},
	} {
		t.Run(client.ua, func(t *testing.T) {
			s, cred := distributionFixture(t)
			ctx := context.Background()
			cfg, _ := s.Settings(ctx)
			cfg.RegionLimit = 1
			if err := s.SaveSettings(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			first := geoip.CityLocation{Key: "CN:1", Country: "CN", City: "南京"}
			second := geoip.CityLocation{Key: "CN:2", Country: "CN", City: "苏州"}
			for _, tc := range []struct {
				city    geoip.CityLocation
				allowed bool
			}{{first, true}, {second, false}, {first, true}} {
				nodes := distributionTestNodes(t, pullDistribution(s, cred.Token, "GET", client.ua, "", tc.city), client.format)
				if len(nodes) == 0 {
					t.Fatal("response has no parsable nodes")
				}
				for _, node := range nodes {
					if tc.allowed && node.Name != "Private node" {
						t.Fatal("registered city lost resources")
					}
					if !tc.allowed && node.Server != "placeholder.invalid" {
						t.Fatal("second city received real resources")
					}
				}
			}
			state, err := s.PublicStatus(ctx, cred.Token)
			if err != nil || state.RegionLimit != 1 || len(state.Regions) != 1 || len(state.Candidates) != 1 {
				t.Fatal("denied city was bound or missing from application candidates", err)
			}
		})
	}
}

func TestDistributionLoonAutoMatchesLegacyAndExplicitConversion(t *testing.T) {
	s, cred := distributionFixture(t)
	ctx := context.Background()
	city := geoip.CityLocation{Key: "CN:1", Country: "CN", City: "南京"}
	// An explicitly requested external-only target still requires Sub-Store; failure
	// must not activate a trial or reserve a city.
	response := pullDistribution(s, cred.Token, "GET", loonTestUA, "quanx", city)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("explicit QuanX unexpectedly skipped Sub-Store conversion: %d", response.Code)
	}
	stored, err := s.ByID(ctx, cred.ID)
	if err != nil || stored.ActivatedAt != nil || len(stored.Regions) != 0 {
		t.Fatal("failed conversion activated or reserved a city", err)
	}

	r := gin.New()
	r.GET("/c/", GetClient)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/c/?token=legacy-test-token", nil)
	req.Header.Set("User-Agent", loonTestUA)
	legacy := httptest.NewRecorder()
	r.ServeHTTP(legacy, req)
	oldNodes := distributionTestNodes(t, legacy, "loon")
	autoNodes := distributionTestNodes(t, pullDistribution(s, cred.Token, "GET", loonTestUA, "", city), "loon")
	explicitNodes := distributionTestNodes(t, pullDistribution(s, cred.Token, "GET", loonTestUA, "loon", city), "loon")
	if len(oldNodes) != 1 || len(autoNodes) != 1 || len(explicitNodes) != 1 ||
		autoNodes[0].Name != oldNodes[0].Name || autoNodes[0].Server != oldNodes[0].Server ||
		explicitNodes[0].Name != oldNodes[0].Name || explicitNodes[0].Server != oldNodes[0].Server {
		t.Fatalf("Loon auto/explicit mismatch: legacy=%+v auto=%+v explicit=%+v", oldNodes, autoNodes, explicitNodes)
	}
}

func TestDistributionLoonAutoAndNativeOverridesEnforcePolicy(t *testing.T) {
	for _, client := range []string{"", "loon", "clash", "mihomo", "surge", "v2ray"} {
		t.Run("client="+client, func(t *testing.T) {
			s, cred := distributionFixture(t)
			ctx := context.Background()
			city := geoip.CityLocation{Key: "CN:1", Country: "CN", City: "南京"}
			output := client
			if output == "" {
				output = "loon"
			}
			assertNodes := func(location geoip.CityLocation, allowed bool) {
				t.Helper()
				nodes := distributionTestNodes(t, pullDistribution(s, cred.Token, "GET", loonTestUA, client, location), output)
				if len(nodes) == 0 {
					t.Fatal("no parsable nodes")
				}
				for _, node := range nodes {
					if allowed && node.Name != "Private node" {
						t.Fatal("valid refresh did not receive resource nodes")
					}
					if !allowed && node.Server != "placeholder.invalid" {
						t.Fatal("restricted refresh leaked real resources")
					}
				}
			}
			for _, ua := range []string{"Mozilla/5.0", "curl/8"} {
				want := http.StatusNotFound
				if ua == "Mozilla/5.0" {
					want = http.StatusFound
				}
				res := pullDistribution(s, cred.Token, "GET", ua, client, city)
				if res.Code != want {
					t.Fatalf("format override bypassed UA check: got %d want %d", res.Code, want)
				}
				if want == http.StatusNotFound && (res.Body.Len() != 0 || res.Header().Get("X-Robots-Tag") != RobotsNoIndexHeader || res.Header().Get("Cache-Control") != "no-store") {
					t.Fatalf("UA denial did not return silent 404: body=%q robots=%q cc=%q", res.Body.String(), res.Header().Get("X-Robots-Tag"), res.Header().Get("Cache-Control"))
				}
			}
			if res := pullDistribution(s, cred.Token, "HEAD", loonTestUA, client, city); res.Code != http.StatusOK || res.Body.Len() != 0 {
				t.Fatal("HEAD did not remain a non-delivery")
			}
			assertNodes(geoip.CityLocation{Country: "US"}, false)
			assertNodes(geoip.CityLocation{Country: "CN"}, false)
			stored, err := s.ByID(ctx, cred.ID)
			if err != nil || stored.ActivatedAt != nil || len(stored.Regions) != 0 {
				t.Fatal("non-delivery activated or reserved a city", err)
			}
			assertNodes(city, true)
			stored, err = s.ByID(ctx, cred.ID)
			if err != nil || stored.ActivatedAt == nil || stored.ExpiresAt == nil || len(stored.Regions) != 1 {
				t.Fatal("valid Loon refresh did not activate", err)
			}
			assertNodes(geoip.CityLocation{Key: "CN:2", Country: "CN", City: "苏州"}, true)
			assertNodes(geoip.CityLocation{Key: "CN:3", Country: "CN", City: "杭州"}, false)
			s.Now = func() time.Time { return stored.ExpiresAt.Add(time.Hour) }
			assertNodes(city, false)
			s.Now = time.Now
			status := "disabled"
			if _, err := s.UpdateCredential(ctx, cred.ID, distribution.CredentialPatch{Status: &status}); err != nil {
				t.Fatal(err)
			}
			assertNodes(city, false)
			status = "revoked"
			if _, err := s.UpdateCredential(ctx, cred.ID, distribution.CredentialPatch{Status: &status}); err != nil {
				t.Fatal(err)
			}
			assertNodes(city, false)
		})
	}
}

func disableSubStoreOnCleanup(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if database.DB != nil {
			_ = models.SetSetting("substore_enabled", "false")
			_ = models.SetSetting("substore_base_url", "")
			_ = models.SetSetting("substore_allowed_targets", "")
		}
	})
}

func TestDistributionResourcesUnavailableVsGenerationFailed(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	city := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}

	latestVisitResult := func(t *testing.T, credID uint) string {
		t.Helper()
		var visit distribution.Visit
		if err := database.DB.Where("credential_id = ?", credID).Order("id DESC").First(&visit).Error; err != nil {
			t.Fatalf("query latest visit for cred %d: %v", credID, err)
		}
		return visit.Result
	}

	assertUnactivated := func(t *testing.T, s *distribution.Store, credID uint) {
		t.Helper()
		stored, err := s.ByID(context.Background(), credID)
		if err != nil || stored.ActivatedAt != nil || len(stored.Regions) != 0 {
			t.Fatalf("failed delivery activated or bound city: %+v err=%v", stored, err)
		}
	}

	t.Run("empty subscription records resources_unavailable without activating or burning quota", func(t *testing.T) {
		resetDistributionRateLimitsForTest()
		s, _ := distributionFixture(t)
		ctx := context.Background()

		emptySub := models.Subcription{
			Name:                  "empty-pool",
			Config:                `{"clash":"` + writeTestClashTemplate(t) + `","surge":"` + writeTestSurgeTemplate(t) + `"}`,
			RefreshUsageOnRequest: false,
		}
		if err := emptySub.Add(); err != nil {
			t.Fatalf("add empty sub: %v", err)
		}
		creds, err := s.Issue(ctx, distribution.IssueInput{Name: "EmptyUser", SubscriptionID: emptySub.ID, Count: 1})
		if err != nil {
			t.Fatalf("issue cred: %v", err)
		}
		cred := creds[0]

		for i := 0; i < 7; i++ {
			res := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "", city)
			if res.Code != http.StatusServiceUnavailable {
				t.Fatalf("attempt %d: status=%d want 503 body=%q", i, res.Code, res.Body.String())
			}
			if !strings.Contains(res.Body.String(), "Subscription resources unavailable") {
				t.Fatalf("attempt %d: unexpected body=%q", i, res.Body.String())
			}
		}
		assertUnactivated(t, s, cred.ID)
		if got := latestVisitResult(t, cred.ID); got != "resources_unavailable" {
			t.Fatalf("latest visit result = %q, want resources_unavailable", got)
		}
		var genFailedCount int64
		if err := database.DB.Model(&distribution.Visit{}).Where("credential_id = ? AND result = ?", cred.ID, "generation_failed").Count(&genFailedCount).Error; err != nil || genFailedCount != 0 {
			t.Fatalf("expected 0 generation_failed visits, got %d err=%v", genFailedCount, err)
		}
		page, err := s.Visits(ctx, distribution.ListFilter{CredentialID: cred.ID, Status: "resources_unavailable", Page: 1, Size: 20})
		if err != nil || page.Total != 7 {
			t.Fatalf("Visits(status=resources_unavailable) = total %d err=%v, want 7", page.Total, err)
		}
	})

	t.Run("missing subscription and IP blacklist record resources_unavailable", func(t *testing.T) {
		resetDistributionRateLimitsForTest()
		s, cred := distributionFixture(t)

		var sub models.Subcription
		if err := database.DB.First(&sub, cred.SubscriptionID).Error; err != nil {
			t.Fatal(err)
		}
		sub.IPBlacklist = "192.0.2.0/24"
		if err := sub.Update(); err != nil {
			t.Fatal(err)
		}
		subcache.ResetForTest()

		res := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "", city)
		if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), "Subscription resources unavailable") {
			t.Fatalf("blacklisted IP: status=%d body=%q", res.Code, res.Body.String())
		}
		assertUnactivated(t, s, cred.ID)
		if got := latestVisitResult(t, cred.ID); got != "resources_unavailable" {
			t.Fatalf("blacklisted IP visit result = %q, want resources_unavailable", got)
		}

		// Delete backing subscription so sub.Find() fails on the first guard branch.
		if err := database.DB.Delete(&models.Subcription{}, sub.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := models.InitSubcriptionCache(); err != nil {
			t.Fatal(err)
		}
		resMissing := pullDistribution(s, cred.Token, http.MethodGet, "Clash/1.0", "", city)
		if resMissing.Code != http.StatusServiceUnavailable || !strings.Contains(resMissing.Body.String(), "Subscription resources unavailable") {
			t.Fatalf("missing sub: status=%d body=%q", resMissing.Code, resMissing.Body.String())
		}
		assertUnactivated(t, s, cred.ID)
		if got := latestVisitResult(t, cred.ID); got != "resources_unavailable" {
			t.Fatalf("missing sub visit result = %q, want resources_unavailable", got)
		}
		var unavailCount int64
		if err := database.DB.Model(&distribution.Visit{}).Where("credential_id = ? AND result = ?", cred.ID, "resources_unavailable").Count(&unavailCount).Error; err != nil || unavailCount != 2 {
			t.Fatalf("expected 2 resources_unavailable visits, got %d err=%v", unavailCount, err)
		}
	})

	t.Run("explicit Sub-Store conversion failure still records generation_failed", func(t *testing.T) {
		resetDistributionRateLimitsForTest()
		s, cred := distributionFixture(t)

		for _, tc := range []struct {
			ua     string
			client string
		}{
			{loonTestUA, "quanx"},
			{"Quantumult%20X/1.5.2", "quanx"},
			{"sing-box/1.15.0", "sing-box"},
			{"Stash/3.1.0", "stash"},
		} {
			res := pullDistribution(s, cred.Token, http.MethodGet, tc.ua, tc.client, city)
			if res.Code != http.StatusServiceUnavailable {
				t.Fatalf("ua=%q client=%q: status=%d want 503 body=%q", tc.ua, tc.client, res.Code, res.Body.String())
			}
			assertUnactivated(t, s, cred.ID)
			if got := latestVisitResult(t, cred.ID); got != "generation_failed" {
				t.Fatalf("ua=%q client=%q: visit result = %q, want generation_failed", tc.ua, tc.client, got)
			}
		}
	})
}

func TestDistributionAutoUAFallbackAndSubStoreDelegation(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()

	city := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}
	s, cred := distributionFixture(t)
	disableSubStoreOnCleanup(t)

	latestVisitResult := func(t *testing.T) string {
		t.Helper()
		var visit distribution.Visit
		if err := database.DB.Where("credential_id = ?", cred.ID).Order("id DESC").First(&visit).Error; err != nil {
			t.Fatalf("query latest visit: %v", err)
		}
		return visit.Result
	}

	t.Run("without Sub-Store auto-UA falls back cleanly to clash or v2ray", func(t *testing.T) {
		for _, ua := range []string{"Stash/3.1.0", "Stash/3.0.0 Clash/1.18.0", "Egern/1.8.0"} {
			resetDistributionRateLimitsForTest()
			res := pullDistribution(s, cred.Token, http.MethodGet, ua, "", city)
			if res.Code != http.StatusOK {
				t.Fatalf("ua=%q: status=%d body=%q", ua, res.Code, res.Body.String())
			}
			if !strings.Contains(res.Body.String(), "proxies:") || !strings.Contains(res.Body.String(), "Private node") {
				t.Fatalf("ua=%q: expected Clash YAML, got:\n%s", ua, res.Body.String())
			}
			if got := latestVisitResult(t); got != "allowed" {
				t.Fatalf("ua=%q: visit result=%q want allowed", ua, got)
			}
		}

		for _, ua := range []string{"sing-box/1.15.0", "Quantumult%20X/1.5.2", "Surfboard/2.25.0", "Surfboard Profile Fetcher/2.26.0"} {
			resetDistributionRateLimitsForTest()
			res := pullDistribution(s, cred.Token, http.MethodGet, ua, "", city)
			if res.Code != http.StatusOK {
				t.Fatalf("ua=%q: status=%d body=%q", ua, res.Code, res.Body.String())
			}
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(res.Body.String()))
			if err != nil || !strings.Contains(string(decoded), "Private") {
				t.Fatalf("ua=%q: expected base64 URI list, err=%v body=%q", ua, err, res.Body.String())
			}
			if got := latestVisitResult(t); got != "allowed" {
				t.Fatalf("ua=%q: visit result=%q want allowed", ua, got)
			}
		}
	})

	t.Run("with Sub-Store enabled auto-UA delegates only allowed targets", func(t *testing.T) {
		var requestedClients []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				Client string `json:"client"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode substore request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			requestedClients = append(requestedClients, payload.Client)
			var parRes string
			switch payload.Client {
			case "sing-box":
				parRes = `{"outbounds":[{"type":"shadowsocks","tag":"mock-sb","server":"198.51.100.1","server_port":443}]}`
			case "Stash":
				parRes = "proxies:\n  - name: mock-stash\n    type: ss\n    server: 198.51.100.1\n    port: 443\n"
			case "Egern":
				parRes = "proxies:\n  - name: mock-egern\n    type: ss\n    server: 198.51.100.1\n    port: 443\n"
			case "QX":
				parRes = "shadowsocks=198.51.100.1:443, method=aes-128-gcm, password=test, tag=mock-qx\n"
			case "Surfboard":
				parRes = "mock-surf = ss, 198.51.100.1, 443, encrypt-method=aes-128-gcm, password=test\n"
			default:
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]string{"par_res": parRes},
			})
		}))
		defer server.Close()

		saveSubStoreSettings(t, server.URL, []string{"sing-box", "stash", "quanx"})

		delegated := []struct {
			ua         string
			wantClient string
			wantMarker string
		}{
			{"sing-box/1.15.0", "sing-box", "mock-sb"},
			{"Stash/3.1.0", "Stash", "mock-stash"},
			{"Quantumult%20X/1.5.2", "QX", "mock-qx"},
		}
		for _, tc := range delegated {
			resetDistributionRateLimitsForTest()
			before := len(requestedClients)
			res := pullDistribution(s, cred.Token, http.MethodGet, tc.ua, "", city)
			if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), tc.wantMarker) {
				t.Fatalf("ua=%q: status=%d body=%q want marker %q", tc.ua, res.Code, res.Body.String(), tc.wantMarker)
			}
			if len(requestedClients) != before+1 || requestedClients[before] != tc.wantClient {
				t.Fatalf("ua=%q: substore calls=%v want appended %q", tc.ua, requestedClients, tc.wantClient)
			}
			if got := latestVisitResult(t); got != "allowed" {
				t.Fatalf("ua=%q: visit result=%q want allowed", tc.ua, got)
			}
		}

		// Targets NOT in Sub-Store allowlist still fall back natively without calling Sub-Store.
		before := len(requestedClients)
		resetDistributionRateLimitsForTest()
		egernRes := pullDistribution(s, cred.Token, http.MethodGet, "Egern/1.8.0", "", city)
		if egernRes.Code != http.StatusOK || !strings.Contains(egernRes.Body.String(), "Private node") {
			t.Fatalf("Egern fallback with partial allowlist failed: status=%d body=%q", egernRes.Code, egernRes.Body.String())
		}
		resetDistributionRateLimitsForTest()
		surfRes := pullDistribution(s, cred.Token, http.MethodGet, "Surfboard/2.25.0", "", city)
		if surfRes.Code != http.StatusOK {
			t.Fatalf("Surfboard fallback with partial allowlist failed: status=%d body=%q", surfRes.Code, surfRes.Body.String())
		}
		if _, err := base64.StdEncoding.DecodeString(strings.TrimSpace(surfRes.Body.String())); err != nil {
			t.Fatalf("Surfboard fallback not base64: %v body=%q", err, surfRes.Body.String())
		}
		if len(requestedClients) != before {
			t.Fatalf("disallowed targets unexpectedly called Sub-Store: %v", requestedClients[before:])
		}

		saveSubStoreSettings(t, server.URL, []string{"surfboard"})
		resetDistributionRateLimitsForTest()
		surfDelegated := pullDistribution(s, cred.Token, http.MethodGet, "Surfboard/2.25.0", "", city)
		if surfDelegated.Code != http.StatusOK || !strings.Contains(surfDelegated.Body.String(), "mock-surf") {
			t.Fatalf("Surfboard delegation failed: status=%d body=%q", surfDelegated.Code, surfDelegated.Body.String())
		}
	})
}
