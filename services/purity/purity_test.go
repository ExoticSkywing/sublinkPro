package purity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sublink/constants"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/metacubex/mihomo/constant"
	"gorm.io/gorm"
)

func intPtr(v int) *int { return &v }

func TestProxyAdapterStrictlyRequired(t *testing.T) {
	c := NewClient(ClientConfig{})

	if _, err := c.FetchIPPure(context.Background(), nil, time.Second); !errors.Is(err, ErrProxyAdapterRequired) {
		t.Fatalf("FetchIPPure without proxyAdapter err = %v, want ErrProxyAdapterRequired", err)
	}
	if _, err := c.FetchIPQuery(context.Background(), nil, "1.1.1.1", time.Second); !errors.Is(err, ErrProxyAdapterRequired) {
		t.Fatalf("FetchIPQuery without proxyAdapter err = %v, want ErrProxyAdapterRequired", err)
	}
	if _, err := c.FetchProxyCheck(context.Background(), nil, "1.1.1.1", time.Second); !errors.Is(err, ErrProxyAdapterRequired) {
		t.Fatalf("FetchProxyCheck without proxyAdapter err = %v, want ErrProxyAdapterRequired", err)
	}
	if _, skipped, _, err := c.FetchScamalytics(context.Background(), nil, "1.1.1.1", time.Second); !skipped || !errors.Is(err, ErrProxyAdapterRequired) {
		t.Fatalf("FetchScamalytics without proxyAdapter = (skipped=%v, err=%v), want skipped & ErrProxyAdapterRequired", skipped, err)
	}
	// 按目标 IP 直查方法必须拒绝非法 IP 字符（防路径注入）
	if _, err := c.FetchIPQueryDirect(context.Background(), "../etc/passwd", time.Second); err == nil {
		t.Fatalf("FetchIPQueryDirect should reject invalid IP")
	}
	if _, err := c.FetchProxyCheckDirect(context.Background(), "not-an-ip", time.Second); err == nil {
		t.Fatalf("FetchProxyCheckDirect should reject invalid IP")
	}
	if _, skipped, reason, err := c.FetchScamalyticsDirect(context.Background(), "not-an-ip", time.Second); !skipped || reason != "invalid_ip" || err == nil {
		t.Fatalf("FetchScamalyticsDirect should reject invalid IP, got skipped=%v reason=%q err=%v", skipped, reason, err)
	}
}

func TestIPPureDualDomainFailover(t *testing.T) {
	proxy := testutil.NewTrackingProxy(t, "")

	t.Run("primary 500 falls back to secondary", func(t *testing.T) {
		var primaryHits, fallbackHits atomic.Int32
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryHits.Add(1)
			http.Error(w, "upstream down", http.StatusBadGateway)
		}))
		defer primarySrv.Close()

		fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fallbackHits.Add(1)
			_, _ = io.WriteString(w, `{"ip":"203.0.113.10","isBroadcast":false,"isResidential":true,"fraudScore":6}`)
		}))
		defer fallbackSrv.Close()

		c := NewClient(ClientConfig{
			IPPurePrimaryURL:  primarySrv.URL + "/v1/info",
			IPPureFallbackURL: fallbackSrv.URL + "/v1/info",
		})
		res, err := c.FetchIPPure(context.Background(), proxy, 3*time.Second)
		if err != nil {
			t.Fatalf("FetchIPPure fallback failed: %v", err)
		}
		if primaryHits.Load() != 1 || fallbackHits.Load() != 1 {
			t.Fatalf("hits primary=%d fallback=%d, want 1/1", primaryHits.Load(), fallbackHits.Load())
		}
		if res.Status != models.QualityStatusSuccess || res.IP != "203.0.113.10" || !res.IsResidential || res.FraudScore != 6 {
			t.Fatalf("unexpected IPPure result: %+v", res)
		}
	})

	t.Run("primary network error falls back to secondary", func(t *testing.T) {
		deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := deadSrv.URL + "/v1/info"
		deadSrv.Close()

		fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"ip":"198.51.100.8","isBroadcast":false,"isResidential":false,"fraudScore":12}`)
		}))
		defer fallbackSrv.Close()

		c := NewClient(ClientConfig{
			IPPurePrimaryURL:  deadURL,
			IPPureFallbackURL: fallbackSrv.URL + "/v1/info",
		})
		res, err := c.FetchIPPure(context.Background(), proxy, 3*time.Second)
		if err != nil {
			t.Fatalf("FetchIPPure network fallback failed: %v", err)
		}
		if res.Status != models.QualityStatusSuccess || res.IP != "198.51.100.8" || res.FraudScore != 12 {
			t.Fatalf("unexpected IPPure result: %+v", res)
		}
	})
}

func TestIPQueryAndProxyCheckParsingAndDegradation(t *testing.T) {
	proxy := testutil.NewTrackingProxy(t, "")

	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/198.51.100.1"):
			_, _ = io.WriteString(w, `{
				"ip":"198.51.100.1",
				"isp":{"asn":"AS36947","org":"DMIT Cloud","isp":"DMIT Inc."},
				"risk":{"is_mobile":false,"is_vpn":true,"is_tor":false,"is_proxy":false,"is_datacenter":true,"risk_score":15}
			}`)
		case strings.HasPrefix(r.URL.Path, "/v2/198.51.100.1"):
			gotKey = r.URL.Query().Get("key")
			_, _ = io.WriteString(w, `{
				"status":"ok",
				"198.51.100.1":{"proxy":"no","type":"Hosting","risk":18,"operator":{"name":"DMIT"}}
			}`)
		case strings.HasPrefix(r.URL.Path, "/v2/198.51.100.99"):
			_, _ = io.WriteString(w, `{"status":"denied","message":"Query limit reached"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(ClientConfig{
		IPQueryBaseURL:    srv.URL,
		ProxyCheckBaseURL: srv.URL,
		ProxyCheckAPIKey:  "secret-pc-key",
	})

	iq, err := c.FetchIPQuery(context.Background(), proxy, "198.51.100.1", 3*time.Second)
	if err != nil {
		t.Fatalf("FetchIPQuery failed: %v", err)
	}
	if iq.ASN != "AS36947" || iq.ISP != "DMIT Inc." || !iq.IsDatacenter || !iq.IsVPN || iq.RiskScore != 15 {
		t.Fatalf("unexpected ipquery detail: %+v", iq)
	}

	pc, err := c.FetchProxyCheck(context.Background(), proxy, "198.51.100.1", 3*time.Second)
	if err != nil {
		t.Fatalf("FetchProxyCheck failed: %v", err)
	}
	if gotKey != "secret-pc-key" {
		t.Fatalf("proxycheck key = %q, want secret-pc-key", gotKey)
	}
	if pc.IsProxy || pc.Type != "Hosting" || pc.Risk != 18 || pc.Provider != "DMIT" {
		t.Fatalf("unexpected proxycheck detail: %+v", pc)
	}

	if _, err := c.FetchProxyCheck(context.Background(), proxy, "198.51.100.99", 3*time.Second); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected graceful denied error, got %v", err)
	}
}

func TestScamalyticsHTMLParsingAndChallengeGracefulSkip(t *testing.T) {
	proxy := testutil.NewTrackingProxy(t, "")

	const validHTML = `
	<html><body>
	<pre>{"ip":"203.0.113.55","score":"14","risk":"low"}</pre>
	<div class="score">Fraud Score: 14</div>
	<table>
	  <tr><th>Residential Proxy Score</th><td>30</td></tr>
	  <tr><th>Last Proxy Provider</th><td>BrightData</td></tr>
	  <tr><th>Firehol</th><td>No</td></tr>
	  <tr><th>IP2ProxyLite</th><td>No</td></tr>
	  <tr><th>IPsum</th><td>Yes</td></tr>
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

	var challenge403Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ip/203.0.113.55":
			_, _ = io.WriteString(w, validHTML)
		case "/ip/203.0.113.403":
			challenge403Hits.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<html><title>Just a moment...</title><div class="cf-turnstile"></div></html>`)
		case "/ip/203.0.113.200":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `<html><head><title>Just a moment...</title></head><body><script src="/cdn-cgi/challenge-platform/h/b"></script></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(ClientConfig{ScamalyticsBaseURL: srv.URL})

	detail, skipped, reason, err := c.FetchScamalytics(context.Background(), proxy, "203.0.113.55", 3*time.Second)
	if err != nil || skipped || detail == nil {
		t.Fatalf("FetchScamalytics valid failed: detail=%+v skipped=%v reason=%q err=%v", detail, skipped, reason, err)
	}
	if detail.Score != 14 || detail.ResidentialProxyScore == nil || *detail.ResidentialProxyScore != 30 || detail.LastProxyProvider != "BrightData" {
		t.Fatalf("unexpected scamalytics scores/provider: %+v", detail)
	}
	if !detail.Blacklists["IPsum"] || detail.Blacklists["Firehol"] || detail.Blacklists["Spamhaus"] || detail.Blacklists["IP2ProxyLite"] || detail.Blacklists["X4Bnet Spambot"] {
		t.Fatalf("unexpected blacklists: %+v", detail.Blacklists)
	}
	if !detail.Proxies["Server"] || detail.Proxies["Tor Exit Node"] || detail.Proxies["Public Proxy"] {
		t.Fatalf("unexpected proxies: %+v", detail.Proxies)
	}

	// 403 Cloudflare challenge must be gracefully skipped with 0 retries
	detail, skipped, reason, err = c.FetchScamalytics(context.Background(), proxy, "203.0.113.403", 3*time.Second)
	if err != nil || !skipped || detail != nil || reason != "challenge_or_status_403" {
		t.Fatalf("403 skip mismatch: detail=%+v skipped=%v reason=%q err=%v", detail, skipped, reason, err)
	}
	if challenge403Hits.Load() != 1 {
		t.Fatalf("expected strictly 1 GET without bypass/retry, got %d", challenge403Hits.Load())
	}

	// 200 Turnstile challenge page must be gracefully skipped
	detail, skipped, reason, err = c.FetchScamalytics(context.Background(), proxy, "203.0.113.200", 3*time.Second)
	if err != nil || !skipped || detail != nil || !strings.HasPrefix(reason, "challenge_or_status") {
		t.Fatalf("200 challenge skip mismatch: detail=%+v skipped=%v reason=%q err=%v", detail, skipped, reason, err)
	}
}

func TestFusePurityReportFiveTierBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)

	t.Run("S tier clean native residential with over-aggressive L2 calibration", func(t *testing.T) {
		r := FusePurityReport(PurityInput{
			HasIPPure:     true,
			IPPure:        IPPureDetail{FraudScore: 6, IsResidential: true, IsBroadcast: false},
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 48, IsDatacenter: false},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 33, IsProxy: false, Type: "Residential"},
			CheckedAt:     now,
		})
		if r.Tier != models.PurityTierS || r.Score > 15 {
			t.Fatalf("expected S tier (<=15) for clean residential, got tier=%s score=%d raw=%d", r.Tier, r.Score, r.RawScore)
		}
	})

	t.Run("A tier zero-hosting-vote clean native business line while datacenter cannot enter A", func(t *testing.T) {
		biz := FusePurityReport(PurityInput{
			HasIPPure:     true,
			IPPure:        IPPureDetail{FraudScore: 10, IsResidential: false, IsBroadcast: false},
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 12, IsDatacenter: false},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 10, IsProxy: false, Type: "Business", Provider: "Enterprise ISP"},
			CheckedAt:     now,
		})
		if biz.Tier != models.PurityTierA || biz.Score >= 30 {
			t.Fatalf("expected A tier (<30) for zero-hosting-vote clean business line, got tier=%s score=%d raw=%d", biz.Tier, biz.Score, biz.RawScore)
		}

		dc := FusePurityReport(PurityInput{
			HasIPPure:     true,
			IPPure:        IPPureDetail{FraudScore: 10, IsResidential: false, IsBroadcast: false},
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 18, IsDatacenter: true, IsVPN: true},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 22, IsProxy: true, Type: "VPN", Provider: "DMIT"},
			CheckedAt:     now,
		})
		if dc.Tier == models.PurityTierS || dc.Tier == models.PurityTierA || dc.Score < 34 {
			t.Fatalf("datacenter with hosting vote must NEVER enter S/A tier or <34 score, got tier=%s score=%d", dc.Tier, dc.Score)
		}
	})

	t.Run("B tier clean broadcast node gets broadcast floor", func(t *testing.T) {
		r := FusePurityReport(PurityInput{
			HasIPPure:  true,
			IPPure:     IPPureDetail{FraudScore: 10, IsResidential: false, IsBroadcast: true},
			HasIPQuery: true,
			IPQuery:    IPQueryDetail{RiskScore: 12, IsDatacenter: true},
			CheckedAt:  now,
		})
		if r.Tier != models.PurityTierB || r.Score < 22 || r.Score > 50 {
			t.Fatalf("expected B tier (22..50) for clean broadcast node, got tier=%s score=%d raw=%d", r.Tier, r.Score, r.RawScore)
		}
	})

	t.Run("C tier common datacenter and confirmed public proxy floor >= 60", func(t *testing.T) {
		dc := FusePurityReport(PurityInput{
			HasIPPure:     true,
			IPPure:        IPPureDetail{FraudScore: 72, IsResidential: false, IsBroadcast: false},
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 68, IsDatacenter: true, IsVPN: true},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 66, IsProxy: true, Type: "Hosting"},
			CheckedAt:     now,
		})
		if dc.Tier != models.PurityTierC || dc.Score < 49 || dc.Score > 74 {
			t.Fatalf("expected C tier (49..74) for noisy proxy datacenter, got tier=%s score=%d", dc.Tier, dc.Score)
		}

		pub := FusePurityReport(PurityInput{
			HasIPPure:     true,
			IPPure:        IPPureDetail{FraudScore: 20, IsResidential: false, IsBroadcast: false},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 25, IsProxy: true, Type: "Public Proxy"},
			CheckedAt:     now,
		})
		if pub.Tier != models.PurityTierC || pub.Score < 60 {
			t.Fatalf("expected Public Proxy clamped >=60 in C tier, got tier=%s score=%d", pub.Tier, pub.Score)
		}
	})

	t.Run("D tier blacklist hits and Tor exit node", func(t *testing.T) {
		bl := FusePurityReport(PurityInput{
			HasIPPure:      true,
			IPPure:         IPPureDetail{FraudScore: 5, IsResidential: true, IsBroadcast: false},
			HasScamalytics: true,
			Scamalytics: ScamalyticsDetail{
				Score: 10,
				Blacklists: map[string]bool{
					"Firehol":  true,
					"Spamhaus": true,
				},
			},
			CheckedAt: now,
		})
		if bl.Tier != models.PurityTierD || bl.Score < 82 || bl.BlacklistHits != 2 {
			t.Fatalf("expected D tier (>=82 for 2 blacklist hits), got tier=%s score=%d hits=%d", bl.Tier, bl.Score, bl.BlacklistHits)
		}

		tor := FusePurityReport(PurityInput{
			HasIPPure:  true,
			IPPure:     IPPureDetail{FraudScore: 10, IsResidential: false, IsBroadcast: false},
			HasIPQuery: true,
			IPQuery:    IPQueryDetail{RiskScore: 20, IsTor: true},
			CheckedAt:  now,
		})
		if tor.Tier != models.PurityTierD || tor.Score < 85 {
			t.Fatalf("expected D tier (>=85 for Tor), got tier=%s score=%d", tor.Tier, tor.Score)
		}
	})

	t.Run("Scamalytics ResidentialProxyScore mild vs strict calibration", func(t *testing.T) {
		mild := FusePurityReport(PurityInput{
			HasIPPure:      true,
			IPPure:         IPPureDetail{FraudScore: 4, IsResidential: true, IsBroadcast: false},
			HasScamalytics: true,
			Scamalytics: ScamalyticsDetail{
				Score:                 2,
				ResidentialProxyScore: intPtr(80), // 80*0.42=34 capped at 25; weighted with IPPure 4 -> ~10 -> S!
			},
			CheckedAt: now,
		})
		if mild.Tier != models.PurityTierS {
			t.Fatalf("expected mild residential proxy calibration to stay S, got tier=%s score=%d raw=%d", mild.Tier, mild.Score, mild.RawScore)
		}

		strict := FusePurityReport(PurityInput{
			HasIPPure:      true,
			IPPure:         IPPureDetail{FraudScore: 45, IsResidential: false, IsBroadcast: false},
			HasScamalytics: true,
			Scamalytics: ScamalyticsDetail{
				Score:                 40,
				ResidentialProxyScore: intPtr(90), // 90*0.68=61 -> pulls into C!
			},
			CheckedAt: now,
		})
		if strict.Tier != models.PurityTierC {
			t.Fatalf("expected strict residential proxy calibration in C, got tier=%s score=%d raw=%d", strict.Tier, strict.Score, strict.RawScore)
		}
	})
}

func setupPurityServiceTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "purity_service_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&models.Node{}, &models.LandingIPPurityCache{}, &models.SystemSetting{}); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
	})
	return db
}

func TestInspectNodePurityCacheAndSiblingPropagation(t *testing.T) {
	setupPurityServiceTestDB(t)
	proxy := testutil.NewTrackingProxy(t, "")

	n1 := &models.Node{
		Name:          "hk-res-1",
		LinkName:      "hk-res-1",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@1.2.3.4:8388#hk-res-1",
		LandingIP:     "203.0.113.88",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    5,
		IsResidential: true,
	}
	n2 := &models.Node{
		Name:          "hk-res-2",
		LinkName:      "hk-res-2",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@1.2.3.5:8388#hk-res-2",
		LandingIP:     "203.0.113.88",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    5,
		IsResidential: true,
	}
	nOther := &models.Node{
		Name:          "jp-other",
		LinkName:      "jp-other",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@5.6.7.8:8388#jp-other",
		LandingIP:     "198.51.100.77",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    50,
	}
	for _, n := range []*models.Node{n1, n2, nOther} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case r.URL.Path == "/v1/info":
			_, _ = io.WriteString(w, `{"ip":"203.0.113.88","isBroadcast":false,"isResidential":true,"fraudScore":5}`)
		case strings.HasPrefix(r.URL.Path, "/203.0.113.88"):
			_, _ = io.WriteString(w, `{"ip":"203.0.113.88","isp":{"asn":"AS4760","org":"HKT","isp":"HKT"},"risk":{"risk_score":4,"is_datacenter":false}}`)
		case strings.HasPrefix(r.URL.Path, "/v2/203.0.113.88"):
			_, _ = io.WriteString(w, `{"status":"ok","203.0.113.88":{"proxy":"no","type":"Residential","risk":6,"provider":"HKT"}}`)
		case r.URL.Path == "/ip/203.0.113.88":
			_, _ = io.WriteString(w, `<html><pre>{"score":"3"}</pre><table><tr><th>Firehol</th><td>No</td></tr><tr><th>Spamhaus</th><td>No</td></tr></table></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
		IPPurePrimaryURL:   srv.URL + "/v1/info",
		IPPureFallbackURL:  srv.URL + "/v1/info",
		IPQueryBaseURL:     srv.URL,
		ProxyCheckBaseURL:  srv.URL,
		ScamalyticsBaseURL: srv.URL,
	})))
	t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
		return proxy, nil
	}))

	// 1. Force deep inspection -> 4 source calls, updates both n1 & sibling n2
	resp1, err := InspectNodePurity(context.Background(), n1.ID, true, true)
	if err != nil {
		t.Fatalf("InspectNodePurity failed: %v", err)
	}
	if resp1.Report.Tier != models.PurityTierS || resp1.Report.FromCache {
		t.Fatalf("unexpected first inspect report: %+v", resp1.Report)
	}
	if resp1.SiblingUpdatedCount != 2 {
		t.Fatalf("SiblingUpdatedCount = %d, want 2", resp1.SiblingUpdatedCount)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected 4 source HTTP calls, got %d", calls.Load())
	}

	// Verify sibling n2 got propagated in DB and cache, while nOther stayed untouched
	sib, ok := models.GetNodeByID(n2.ID)
	if !ok || sib.PurityTier != models.PurityTierS || sib.PurityScore != resp1.Report.Score {
		t.Fatalf("sibling n2 not updated: %+v", sib)
	}
	other, ok := models.GetNodeByID(nOther.ID)
	if !ok || other.PurityTier != "" {
		t.Fatalf("unrelated node nOther should not be updated: %+v", other)
	}

	// 2. Second call with forceRefresh=false hits 7-day cache with 0 HTTP calls
	resp2, err := InspectNodePurity(context.Background(), n2.ID, true, false)
	if err != nil {
		t.Fatalf("second InspectNodePurity failed: %v", err)
	}
	if !resp2.Report.FromCache || resp2.Report.Tier != models.PurityTierS {
		t.Fatalf("expected cached S report, got %+v", resp2.Report)
	}
	if calls.Load() != 4 {
		t.Fatalf("cache hit should trigger 0 extra HTTP calls, got total %d", calls.Load())
	}
}

func TestEnrichSpeedTestBatchPurityDeduplicatesByLandingIP(t *testing.T) {
	setupPurityServiceTestDB(t)
	proxy := testutil.NewTrackingProxy(t, "")

	var ipQueryCalls, proxyCheckCalls, scamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/"):
			proxyCheckCalls.Add(1)
			ip := strings.TrimPrefix(r.URL.Path, "/v2/")
			_, _ = fmt.Fprintf(w, `{"status":"ok","%s":{"proxy":"no","type":"Residential","risk":8,"provider":"ISP"}}`, ip)
		case strings.HasPrefix(r.URL.Path, "/ip/"):
			scamCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
		default:
			ipQueryCalls.Add(1)
			ip := strings.TrimPrefix(r.URL.Path, "/")
			_, _ = fmt.Fprintf(w, `{"ip":"%s","isp":{"asn":"AS1","org":"Org","isp":"ISP"},"risk":{"risk_score":10,"is_datacenter":false}}`, ip)
		}
	}))
	defer srv.Close()

	t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
		IPQueryBaseURL:     srv.URL,
		ProxyCheckBaseURL:  srv.URL,
		ScamalyticsBaseURL: srv.URL,
	})))
	t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
		return proxy, nil
	}))

	// 6 nodes sharing only 2 unique landing IPs
	nodes := make([]models.Node, 6)
	results := make([]models.SpeedTestResult, 6)
	ips := []string{"203.0.113.1", "203.0.113.2"}
	for i := 0; i < 6; i++ {
		nodes[i] = models.Node{
			ID:   i + 1,
			Name: fmt.Sprintf("node-%d", i+1),
			Link: fmt.Sprintf("ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.%d:8388#n%d", i+1, i+1),
		}
		results[i] = models.SpeedTestResult{
			NodeID:        i + 1,
			LandingIP:     ips[i%2],
			QualityStatus: models.QualityStatusSuccess,
			FraudScore:    6,
			IsResidential: true,
			IsBroadcast:   false,
		}
	}

	enriched := EnrichSpeedTestBatchPurity(context.Background(), nodes, results, true)
	if len(enriched) != 2 {
		t.Fatalf("expected 2 enriched unique IPs, got %d", len(enriched))
	}
	if ipQueryCalls.Load() != 2 || proxyCheckCalls.Load() != 2 {
		t.Fatalf("dedup failed: ipquery=%d proxycheck=%d, want 2/2", ipQueryCalls.Load(), proxyCheckCalls.Load())
	}
	if scamCalls.Load() != 0 {
		t.Fatalf("batch speedtest must NEVER call Scamalytics, got %d calls", scamCalls.Load())
	}
	for i, r := range results {
		if r.PurityTier != models.PurityTierS || r.PurityScore < 0 {
			t.Fatalf("result[%d] not enriched: tier=%q score=%d", i, r.PurityTier, r.PurityScore)
		}
		var rep PurityReport
		if err := json.Unmarshal([]byte(r.PurityDetail), &rep); err != nil {
			t.Fatalf("invalid PurityDetail JSON: %v", err)
		}
		if len(rep.Sources) != 3 {
			t.Fatalf("expected 3 sources (ippure+ipquery+proxycheck), got %v", rep.Sources)
		}
	}

	// Second batch must hit 7-day cache with 0 network calls (even with allowNetwork=false!)
	results2 := make([]models.SpeedTestResult, 2)
	results2[0] = models.SpeedTestResult{NodeID: 1, LandingIP: "203.0.113.1", QualityStatus: models.QualityStatusSuccess, FraudScore: 6, IsResidential: true}
	results2[1] = models.SpeedTestResult{NodeID: 2, LandingIP: "203.0.113.2", QualityStatus: models.QualityStatusSuccess, FraudScore: 6, IsResidential: true}
	_ = EnrichSpeedTestBatchPurity(context.Background(), nodes, results2, false)
	if ipQueryCalls.Load() != 2 || proxyCheckCalls.Load() != 2 {
		t.Fatalf("second batch should use 7-day cache (0 new calls), got %d/%d", ipQueryCalls.Load(), proxyCheckCalls.Load())
	}
	var cachedRep PurityReport
	if err := json.Unmarshal([]byte(results2[0].PurityDetail), &cachedRep); err != nil || !cachedRep.FromCache {
		t.Fatalf("expected FromCache=true on second batch, got %+v err=%v", cachedRep, err)
	}
}

func TestBatchRescueKnownLandingIPViaDirectFallbackAndCache(t *testing.T) {
	setupPurityServiceTestDB(t)

	var ipPureCalls, ipQueryCalls, proxyCheckCalls, scamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/info":
			ipPureCalls.Add(1)
			http.Error(w, "must never be called directly", http.StatusForbidden)
		case strings.HasPrefix(r.URL.Path, "/v2/211.20.18.215"):
			proxyCheckCalls.Add(1)
			_, _ = io.WriteString(w, `{"status":"ok","211.20.18.215":{"proxy":"no","type":"Residential","risk":6,"provider":"Chunghwa Telecom"}}`)
		case strings.HasPrefix(r.URL.Path, "/211.20.18.215"):
			ipQueryCalls.Add(1)
			_, _ = io.WriteString(w, `{"ip":"211.20.18.215","isp":{"asn":"AS3462","org":"HINET","isp":"Chunghwa Telecom"},"risk":{"risk_score":8,"is_datacenter":false,"is_mobile":false}}`)
		case strings.HasPrefix(r.URL.Path, "/ip/"):
			scamCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
		IPPurePrimaryURL:   srv.URL + "/v1/info",
		IPPureFallbackURL:  srv.URL + "/v1/info",
		IPQueryBaseURL:     srv.URL,
		ProxyCheckBaseURL:  srv.URL,
		ScamalyticsBaseURL: srv.URL,
	})))
	// 模拟国内专线入口拒绝美西宿主机拨号：无法建立 proxyAdapter
	t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
		return nil, errors.New("domestic BGP entry unreachable from host")
	}))

	nodes := []models.Node{
		{ID: 1, Name: "cn-line-1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.1:8388#n1"},
		{ID: 2, Name: "cn-line-2", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.2:8388#n2"},
		{ID: 3, Name: "cn-line-3", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.3:8388#n3"},
	}
	results := []models.SpeedTestResult{
		{NodeID: 1, DelayStatus: constants.StatusSuccess, LandingIP: "211.20.18.215", QualityStatus: models.QualityStatusFailed, FraudScore: -1},
		{NodeID: 2, DelayStatus: constants.StatusSuccess, LandingIP: "211.20.18.215", QualityStatus: models.QualityStatusPartial, FraudScore: -1},
		{NodeID: 3, DelayStatus: constants.StatusSuccess, LandingIP: "211.20.18.215", QualityStatus: models.QualityStatusUntested, FraudScore: -1},
	}

	// detectQuality=false 时不主动救援 L1 失败节点
	skippedEnriched := EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, results, BatchEnrichOptions{
		AllowNetwork:  true,
		DetectQuality: false,
	})
	if len(skippedEnriched) != 0 || ipQueryCalls.Load() != 0 || proxyCheckCalls.Load() != 0 {
		t.Fatalf("detectQuality=false should skip failed L1 nodes, got enriched=%d iq=%d pc=%d", len(skippedEnriched), ipQueryCalls.Load(), proxyCheckCalls.Load())
	}

	// detectQuality=true 时应通过目标 IP 直查 L2 完成去重救援并写入 7 天缓存
	enriched := EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, results, BatchEnrichOptions{
		AllowNetwork:  true,
		DetectQuality: true,
	})
	if len(enriched) != 1 {
		t.Fatalf("expected 1 unique IP rescued, got %d", len(enriched))
	}
	if ipPureCalls.Load() != 0 {
		t.Fatalf("FetchIPPure must NEVER run without proxyAdapter, got %d calls", ipPureCalls.Load())
	}
	if ipQueryCalls.Load() != 1 || proxyCheckCalls.Load() != 1 || scamCalls.Load() != 0 {
		t.Fatalf("expected 1/1/0 (ipquery/proxycheck/scam) calls, got %d/%d/%d", ipQueryCalls.Load(), proxyCheckCalls.Load(), scamCalls.Load())
	}

	for i, r := range results {
		if r.QualityStatus != models.QualityStatusSuccess {
			t.Fatalf("result[%d] QualityStatus = %q, want success", i, r.QualityStatus)
		}
		if r.QualityFamily != models.QualityFamilyIPv4 {
			t.Fatalf("result[%d] QualityFamily = %q, want ipv4", i, r.QualityFamily)
		}
		if !r.IsResidential {
			t.Fatalf("result[%d] expected IsResidential=true derived from L2", i)
		}
		if r.PurityTier != models.PurityTierS || r.PurityScore < 0 || r.FraudScore != r.PurityScore {
			t.Fatalf("result[%d] unexpected rescued purity: tier=%q score=%d fraud=%d", i, r.PurityTier, r.PurityScore, r.FraudScore)
		}
	}

	cachedEntry, err := models.GetValidLandingIPPurityCache("211.20.18.215", models.DefaultLandingIPPurityCacheTTL)
	if err != nil || cachedEntry == nil || !cachedEntry.HasL2 || cachedEntry.PurityTier != models.PurityTierS {
		t.Fatalf("expected 7-day cache populated with S tier, got %+v err=%v", cachedEntry, err)
	}

	// 二次离线救援（allowNetwork=false）直接命中 7 天缓存，0 网络请求
	results2 := []models.SpeedTestResult{
		{NodeID: 1, DelayStatus: constants.StatusSuccess, LandingIP: "211.20.18.215", QualityStatus: models.QualityStatusFailed, FraudScore: -1},
	}
	_ = EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, results2, BatchEnrichOptions{
		AllowNetwork:  false,
		DetectQuality: true,
	})
	if ipQueryCalls.Load() != 1 || proxyCheckCalls.Load() != 1 {
		t.Fatalf("second batch should hit 7-day cache with 0 network calls, got %d/%d", ipQueryCalls.Load(), proxyCheckCalls.Load())
	}
	if results2[0].QualityStatus != models.QualityStatusSuccess || results2[0].PurityTier != models.PurityTierS || !results2[0].IsResidential {
		t.Fatalf("cache rescue failed: %+v", results2[0])
	}
}

func TestInspectNodePurityDirectFallbackWhenProxyUnreachable(t *testing.T) {
	setupPurityServiceTestDB(t)

	node := &models.Node{
		Name:          "cn-bgp-tw-res",
		LinkName:      "cn-bgp-tw-res",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@10.2.2.1:8388#cn-bgp-tw-res",
		LandingIP:     "211.20.18.215",
		QualityStatus: models.QualityStatusFailed,
		FraudScore:    -1,
	}
	if err := node.Add(); err != nil {
		t.Fatalf("add node: %v", err)
	}

	var ipPureCalls, scamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/info":
			ipPureCalls.Add(1)
			http.Error(w, "ippure must never run without proxy", http.StatusForbidden)
		case strings.HasPrefix(r.URL.Path, "/211.20.18.215"):
			_, _ = io.WriteString(w, `{"ip":"211.20.18.215","isp":{"asn":"AS3462","org":"HINET","isp":"Chunghwa Telecom"},"risk":{"risk_score":6,"is_datacenter":false}}`)
		case strings.HasPrefix(r.URL.Path, "/v2/211.20.18.215"):
			_, _ = io.WriteString(w, `{"status":"ok","211.20.18.215":{"proxy":"no","type":"Residential","risk":8,"provider":"Chunghwa Telecom"}}`)
		case r.URL.Path == "/ip/211.20.18.215":
			scamCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<html><title>Just a moment...</title><div class="cf-turnstile"></div></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
		IPPurePrimaryURL:   srv.URL + "/v1/info",
		IPPureFallbackURL:  srv.URL + "/v1/info",
		IPQueryBaseURL:     srv.URL,
		ProxyCheckBaseURL:  srv.URL,
		ScamalyticsBaseURL: srv.URL,
	})))
	t.Cleanup(SetAdapterFactoryForTest(func(n models.Node) (constant.Proxy, error) {
		return nil, errors.New("proxy adapter dial refused")
	}))

	resp, err := InspectNodePurity(context.Background(), node.ID, true, true)
	if err != nil {
		t.Fatalf("InspectNodePurity direct fallback failed: %v", err)
	}
	if ipPureCalls.Load() != 0 {
		t.Fatalf("FetchIPPure must NEVER run without proxyAdapter, got %d calls", ipPureCalls.Load())
	}
	if scamCalls.Load() != 1 || !resp.Report.ScamalyticsSkipped || resp.Report.ScamalyticsReason != "challenge_or_status_403" {
		t.Fatalf("expected Scamalytics 403 gracefully skipped once, got calls=%d skipped=%v reason=%q", scamCalls.Load(), resp.Report.ScamalyticsSkipped, resp.Report.ScamalyticsReason)
	}
	if resp.Report.Tier != models.PurityTierS || resp.Node.QualityStatus != models.QualityStatusSuccess || resp.Node.QualityFamily != models.QualityFamilyIPv4 || !resp.Node.IsResidential || resp.Node.FraudScore != resp.Report.Score {
		t.Fatalf("unexpected rescued inspect result: node=%+v report=%+v", resp.Node, resp.Report)
	}
	if resp.Node.QualityCheckAt == "" {
		t.Fatalf("expected InspectNodePurity to write QualityCheckAt")
	}
}

func TestEnrichBatchRespectsQualitySkippedAndForceRefresh(t *testing.T) {
	setupPurityServiceTestDB(t)
	proxy := testutil.NewTrackingProxy(t, "")

	var ipQueryCalls, proxyCheckCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/"):
			proxyCheckCalls.Add(1)
			ip := strings.TrimPrefix(r.URL.Path, "/v2/")
			_, _ = fmt.Fprintf(w, `{"status":"ok","%s":{"proxy":"no","type":"Residential","risk":8,"provider":"ISP"}}`, ip)
		default:
			ipQueryCalls.Add(1)
			ip := strings.TrimPrefix(r.URL.Path, "/")
			_, _ = fmt.Fprintf(w, `{"ip":"%s","isp":{"asn":"AS1","org":"Org","isp":"ISP"},"risk":{"risk_score":10,"is_datacenter":false}}`, ip)
		}
	}))
	defer srv.Close()

	t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
		IPQueryBaseURL:    srv.URL,
		ProxyCheckBaseURL: srv.URL,
	})))
	t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
		return proxy, nil
	}))

	nodes := []models.Node{
		{ID: 1, Name: "old-skip", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.1:8388#n1"},
		{ID: 2, Name: "fresh-node", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.2:8388#n2"},
	}

	// 1. QualitySkipped=true 的老节点必须 0 次 L2 请求、保留原时间戳；非跳过节点正常拉 L2 并写入 7 天缓存与 QualityCheckAt
	results := []models.SpeedTestResult{
		{
			NodeID:         1,
			DelayStatus:    constants.StatusSuccess,
			LandingIP:      "203.0.113.10",
			QualityStatus:  models.QualityStatusSuccess,
			QualityCheckAt: "2026-12-10 09:00:00",
			QualitySkipped: true,
			FraudScore:     4,
			PurityScore:    5,
			PurityTier:     models.PurityTierS,
		},
		{
			NodeID:        2,
			DelayStatus:   constants.StatusSuccess,
			LandingIP:     "203.0.113.20",
			QualityStatus: models.QualityStatusSuccess,
			FraudScore:    6,
			IsResidential: true,
		},
	}

	_ = EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, results, BatchEnrichOptions{
		AllowNetwork:  true,
		DetectQuality: true,
	})
	if ipQueryCalls.Load() != 1 || proxyCheckCalls.Load() != 1 {
		t.Fatalf("expected only non-skipped IP to query L2 (1/1), got %d/%d", ipQueryCalls.Load(), proxyCheckCalls.Load())
	}
	if results[0].QualityCheckAt != "2026-12-10 09:00:00" || results[0].PurityTier != models.PurityTierS {
		t.Fatalf("skipped node should stay untouched, got %+v", results[0])
	}
	if results[1].QualityCheckAt == "" || results[1].PurityTier != models.PurityTierS {
		t.Fatalf("fresh node should be enriched with QualityCheckAt, got %+v", results[1])
	}

	// 2. ForceRefresh=true 穿透 7 天缓存重新发起 L2 请求
	resultsForce := []models.SpeedTestResult{
		{
			NodeID:        2,
			DelayStatus:   constants.StatusSuccess,
			LandingIP:     "203.0.113.20",
			QualityStatus: models.QualityStatusSuccess,
			FraudScore:    6,
			IsResidential: true,
		},
	}
	_ = EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, resultsForce, BatchEnrichOptions{
		AllowNetwork:  true,
		DetectQuality: true,
		ForceRefresh:  true,
	})
	if ipQueryCalls.Load() != 2 || proxyCheckCalls.Load() != 2 {
		t.Fatalf("ForceRefresh=true should bypass 7-day cache and re-query L2 (2/2), got %d/%d", ipQueryCalls.Load(), proxyCheckCalls.Load())
	}
}

func TestBatchL2DirectFirstSkipsProxyAndFallsBackAndKeepsIPPureProxyOnly(t *testing.T) {
	if BatchL2MaxConcurrency != 12 {
		t.Fatalf("BatchL2MaxConcurrency = %d, want 12", BatchL2MaxConcurrency)
	}

	t.Run("direct success skips proxy adapter and proxy transport completely when retryIPPure is false", func(t *testing.T) {
		setupPurityServiceTestDB(t)
		ResetV2SourceCacheForTest()

		var directIQ, directPC, directIPPure, proxyHits, adapterBuilds atomic.Int32
		directRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			switch {
			case strings.Contains(host, "ippure.com"):
				directIPPure.Add(1)
				return jsonResponse(http.StatusForbidden, `{"error":"must never query IPPure directly"}`), nil
			case strings.Contains(host, "ipquery.io"):
				directIQ.Add(1)
				return jsonResponse(http.StatusOK, `{"ip":"203.0.113.101","isp":{"asn":"AS4760","org":"HKT","isp":"HKT"},"risk":{"risk_score":5,"is_datacenter":false}}`), nil
			case strings.Contains(host, "proxycheck.io"):
				directPC.Add(1)
				return jsonResponse(http.StatusOK, `{"status":"ok","203.0.113.101":{"proxy":"no","type":"Residential","risk":6,"provider":"HKT","isocode":"HK"}}`), nil
			case strings.Contains(host, "api.ipapi.is"):
				return jsonResponse(http.StatusOK, `{"ip":"203.0.113.101","is_datacenter":false,"is_proxy":false,"company":{"name":"HKT","type":"isp"},"asn":{"asn":4760,"org":"HKT","type":"isp"},"location":{"country_code":"HK"}}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		})
		proxyRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			proxyHits.Add(1)
			return jsonResponse(http.StatusInternalServerError, `{"error":"proxy should not be dialed"}`), nil
		})

		proxy := testutil.NewTrackingProxy(t, "")
		t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
			Transport:       proxyRT,
			DirectTransport: directRT,
			V2Transport:     directRT,
		})))
		t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
			adapterBuilds.Add(1)
			return proxy, nil
		}))

		nodes := []models.Node{
			{ID: 1, Name: "cn-bgp-1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.1:8388#n1"},
		}
		results := []models.SpeedTestResult{
			{
				NodeID:        1,
				DelayStatus:   constants.StatusSuccess,
				LandingIP:     "203.0.113.101",
				QualityStatus: models.QualityStatusSuccess,
				FraudScore:    6,
				IsResidential: true,
			},
		}

		enriched := EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, results, BatchEnrichOptions{
			AllowNetwork:  true,
			DetectQuality: true,
		})
		if len(enriched) != 1 {
			t.Fatalf("expected 1 enriched IP, got %d", len(enriched))
		}
		if adapterBuilds.Load() != 0 {
			t.Fatalf("direct success with retryIPPure=false must NOT build proxyAdapter, got %d calls", adapterBuilds.Load())
		}
		if proxyHits.Load() != 0 {
			t.Fatalf("direct success must NOT hit proxy transport, got %d hits", proxyHits.Load())
		}
		if directIPPure.Load() != 0 {
			t.Fatalf("IPPure must NEVER be queried directly, got %d hits", directIPPure.Load())
		}
		if directIQ.Load() != 1 || directPC.Load() != 1 {
			t.Fatalf("expected direct ipquery=1 proxycheck=1, got %d/%d", directIQ.Load(), directPC.Load())
		}
		if results[0].PurityTier != models.PurityTierS {
			t.Fatalf("expected S tier, got %q (score=%d)", results[0].PurityTier, results[0].PurityScore)
		}
	})

	t.Run("direct 429 falls back to proxy only for missing source", func(t *testing.T) {
		setupPurityServiceTestDB(t)
		ResetV2SourceCacheForTest()

		var directIQ, directPC, proxyIQ, proxyPC, proxyIPPure, adapterBuilds atomic.Int32
		directRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			switch {
			case strings.Contains(host, "ipquery.io"):
				directIQ.Add(1)
				return jsonResponse(http.StatusOK, `{"ip":"203.0.113.102","isp":{"asn":"AS4760","org":"HKT","isp":"HKT"},"risk":{"risk_score":7,"is_datacenter":false}}`), nil
			case strings.Contains(host, "proxycheck.io"):
				directPC.Add(1)
				return jsonResponse(http.StatusTooManyRequests, `{"status":"denied","message":"rate limited"}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		})
		proxyRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			switch {
			case strings.Contains(host, "ippure.com"):
				proxyIPPure.Add(1)
				return jsonResponse(http.StatusForbidden, `{}`), nil
			case strings.Contains(host, "ipquery.io"):
				proxyIQ.Add(1)
				return jsonResponse(http.StatusOK, `{}`), nil
			case strings.Contains(host, "proxycheck.io"):
				proxyPC.Add(1)
				return jsonResponse(http.StatusOK, `{"status":"ok","203.0.113.102":{"proxy":"no","type":"Residential","risk":8,"provider":"HKT","isocode":"HK"}}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		})

		proxy := testutil.NewTrackingProxy(t, "")
		t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
			Transport:         proxyRT,
			DirectTransport:   directRT,
			DisableV2External: true,
		})))
		t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
			adapterBuilds.Add(1)
			return proxy, nil
		}))

		nodes := []models.Node{
			{ID: 1, Name: "fallback-1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.2:8388#n2"},
		}
		results := []models.SpeedTestResult{
			{
				NodeID:        1,
				DelayStatus:   constants.StatusSuccess,
				LandingIP:     "203.0.113.102",
				QualityStatus: models.QualityStatusSuccess,
				FraudScore:    6,
				IsResidential: true,
			},
		}

		enriched := EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, results, BatchEnrichOptions{
			AllowNetwork:  true,
			DetectQuality: true,
		})
		if len(enriched) != 1 {
			t.Fatalf("expected 1 enriched IP, got %d", len(enriched))
		}
		if directIQ.Load() != 1 || directPC.Load() != 1 {
			t.Fatalf("expected direct iq=1 pc=1, got %d/%d", directIQ.Load(), directPC.Load())
		}
		if adapterBuilds.Load() != 1 || proxyPC.Load() != 1 || proxyIQ.Load() != 0 || proxyIPPure.Load() != 0 {
			t.Fatalf("expected proxy fallback ONLY for proxycheck: builds=%d proxyPC=%d proxyIQ=%d proxyIPPure=%d",
				adapterBuilds.Load(), proxyPC.Load(), proxyIQ.Load(), proxyIPPure.Load())
		}
		var rep PurityReport
		if err := json.Unmarshal([]byte(results[0].PurityDetail), &rep); err != nil {
			t.Fatalf("unmarshal PurityDetail: %v", err)
		}
		if len(rep.Sources) != 3 {
			t.Fatalf("expected 3 fused sources (ippure+ipquery+proxycheck), got %v", rep.Sources)
		}
	})

	t.Run("retryIPPure true dials proxy strictly for IPPure while keeping direct L2", func(t *testing.T) {
		setupPurityServiceTestDB(t)
		ResetV2SourceCacheForTest()

		var directIQ, directPC, directIPPure, proxyIQ, proxyPC, proxyIPPure, adapterBuilds atomic.Int32
		directRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			switch {
			case strings.Contains(host, "ippure.com"):
				directIPPure.Add(1)
				return jsonResponse(http.StatusForbidden, `{"error":"IPPure must never go direct"}`), nil
			case strings.Contains(host, "ipquery.io"):
				directIQ.Add(1)
				return jsonResponse(http.StatusOK, `{"ip":"203.0.113.103","isp":{"asn":"AS3462","org":"HINET","isp":"HINET"},"risk":{"risk_score":6,"is_datacenter":false}}`), nil
			case strings.Contains(host, "proxycheck.io"):
				directPC.Add(1)
				return jsonResponse(http.StatusOK, `{"status":"ok","203.0.113.103":{"proxy":"no","type":"Residential","risk":5,"provider":"HINET","isocode":"TW"}}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		})
		proxyRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			switch {
			case strings.Contains(host, "ippure.com"):
				proxyIPPure.Add(1)
				return jsonResponse(http.StatusOK, `{"ip":"203.0.113.103","isBroadcast":false,"isResidential":true,"fraudScore":5}`), nil
			case strings.Contains(host, "ipquery.io"):
				proxyIQ.Add(1)
				return jsonResponse(http.StatusOK, `{}`), nil
			case strings.Contains(host, "proxycheck.io"):
				proxyPC.Add(1)
				return jsonResponse(http.StatusOK, `{}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		})

		proxy := testutil.NewTrackingProxy(t, "")
		t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
			Transport:         proxyRT,
			DirectTransport:   directRT,
			DisableV2External: true,
		})))
		t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
			adapterBuilds.Add(1)
			return proxy, nil
		}))

		nodes := []models.Node{
			{ID: 1, Name: "retry-ippure", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.3:8388#n3"},
		}
		results := []models.SpeedTestResult{
			{
				NodeID:        1,
				DelayStatus:   constants.StatusSuccess,
				LandingIP:     "203.0.113.103",
				QualityStatus: models.QualityStatusFailed,
				FraudScore:    -1,
			},
		}

		enriched := EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, results, BatchEnrichOptions{
			AllowNetwork:  true,
			DetectQuality: true,
		})
		if len(enriched) != 1 {
			t.Fatalf("expected 1 enriched IP, got %d", len(enriched))
		}
		if directIPPure.Load() != 0 {
			t.Fatalf("IPPure must NEVER run via direct transport, got %d hits", directIPPure.Load())
		}
		if directIQ.Load() != 1 || directPC.Load() != 1 {
			t.Fatalf("expected direct L2 iq=1 pc=1, got %d/%d", directIQ.Load(), directPC.Load())
		}
		if adapterBuilds.Load() != 1 || proxyIPPure.Load() != 1 || proxyIQ.Load() != 0 || proxyPC.Load() != 0 {
			t.Fatalf("expected proxy dialed strictly for IPPure: builds=%d proxyIPPure=%d proxyIQ=%d proxyPC=%d",
				adapterBuilds.Load(), proxyIPPure.Load(), proxyIQ.Load(), proxyPC.Load())
		}
		var rep PurityReport
		if err := json.Unmarshal([]byte(results[0].PurityDetail), &rep); err != nil {
			t.Fatalf("unmarshal PurityDetail: %v", err)
		}
		if rep.IPPure == nil || rep.IPPure.FraudScore != 5 || results[0].FraudScore != 5 {
			t.Fatalf("expected proxy IPPure merged into result, got rep.IPPure=%+v fraud=%d", rep.IPPure, results[0].FraudScore)
		}
	})

	t.Run("ipapi.is 429 triggers lazy proxyAdapter fallback on demand", func(t *testing.T) {
		setupPurityServiceTestDB(t)
		ResetV2SourceCacheForTest()

		var adapterBuilds, proxyIPApiIs, proxyL2 atomic.Int32
		directRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			switch {
			case strings.Contains(host, "ipquery.io"):
				return jsonResponse(http.StatusOK, `{"ip":"203.0.113.104","isp":{"asn":"AS4760","org":"HKT","isp":"HKT"},"risk":{"risk_score":5,"is_datacenter":false}}`), nil
			case strings.Contains(host, "proxycheck.io"):
				return jsonResponse(http.StatusOK, `{"status":"ok","203.0.113.104":{"proxy":"no","type":"Residential","risk":5,"provider":"HKT","isocode":"HK"}}`), nil
			case strings.Contains(host, "api.ipapi.is"):
				return jsonResponse(http.StatusTooManyRequests, `{"error":"rate limit exceeded"}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		})
		proxyRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := strings.ToLower(r.URL.Host)
			if strings.Contains(host, "api.ipapi.is") {
				proxyIPApiIs.Add(1)
				return jsonResponse(http.StatusOK, `{"ip":"203.0.113.104","is_datacenter":false,"is_proxy":false,"company":{"name":"HKT","type":"isp"},"asn":{"asn":4760,"org":"HKT","type":"isp"},"location":{"country_code":"HK"}}`), nil
			}
			proxyL2.Add(1)
			return jsonResponse(http.StatusNotFound, `{}`), nil
		})

		proxy := testutil.NewTrackingProxy(t, "")
		t.Cleanup(SetDefaultClientForTest(NewClient(ClientConfig{
			Transport:       proxyRT,
			DirectTransport: directRT,
			V2Transport:     directRT,
		})))
		t.Cleanup(SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
			adapterBuilds.Add(1)
			return proxy, nil
		}))

		nodes := []models.Node{
			{ID: 1, Name: "ipapi-429", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.4:8388#n4"},
		}
		results := []models.SpeedTestResult{
			{
				NodeID:        1,
				DelayStatus:   constants.StatusSuccess,
				LandingIP:     "203.0.113.104",
				QualityStatus: models.QualityStatusSuccess,
				FraudScore:    5,
				IsResidential: true,
			},
		}

		var progressSteps []int
		enriched := EnrichSpeedTestBatchPurityWithOptions(context.Background(), nodes, results, BatchEnrichOptions{
			AllowNetwork:  true,
			DetectQuality: true,
			OnProgress: func(completed, total int, ip string) {
				if total != 1 || ip != "203.0.113.104" {
					t.Errorf("unexpected OnProgress(%d, %d, %q)", completed, total, ip)
				}
				progressSteps = append(progressSteps, completed)
			},
		})
		if len(enriched) != 1 {
			t.Fatalf("expected 1 enriched IP, got %d", len(enriched))
		}
		if adapterBuilds.Load() != 1 || proxyIPApiIs.Load() != 1 || proxyL2.Load() != 0 {
			t.Fatalf("expected lazy adapter build solely for ipapi.is 429: builds=%d proxyIPApiIs=%d proxyL2=%d",
				adapterBuilds.Load(), proxyIPApiIs.Load(), proxyL2.Load())
		}
		if len(progressSteps) != 2 || progressSteps[0] != 0 || progressSteps[1] != 1 {
			t.Fatalf("expected OnProgress steps [0 1], got %v", progressSteps)
		}
		var rep PurityReport
		if err := json.Unmarshal([]byte(results[0].PurityDetail), &rep); err != nil {
			t.Fatalf("unmarshal PurityDetail: %v", err)
		}
		foundIPApiIs := false
		for _, p := range rep.ProviderItems {
			if p.ID == "ipapiis" && p.Status == "ok" {
				foundIPApiIs = true
			}
		}
		if !foundIPApiIs {
			t.Fatalf("expected ipapiis ok observation via lazy proxy fallback, got providerItems=%+v", rep.ProviderItems)
		}
	})
}
