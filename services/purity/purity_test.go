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

	t.Run("A tier ultra-clean native datacenter DMIT with benign ASN is_vpn", func(t *testing.T) {
		r := FusePurityReport(PurityInput{
			HasIPPure:     true,
			IPPure:        IPPureDetail{FraudScore: 10, IsResidential: false, IsBroadcast: false},
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 18, IsDatacenter: true, IsVPN: true},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 22, IsProxy: true, Type: "VPN", Provider: "DMIT"},
			CheckedAt:     now,
		})
		if r.Tier != models.PurityTierA || r.Score > 35 || r.RawScore > 20 {
			t.Fatalf("expected A tier for ultra-clean native datacenter, got tier=%s score=%d raw=%d", r.Tier, r.Score, r.RawScore)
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
			IPPure:        IPPureDetail{FraudScore: 55, IsResidential: false, IsBroadcast: false},
			HasIPQuery:    true,
			IPQuery:       IPQueryDetail{RiskScore: 58, IsDatacenter: true},
			HasProxyCheck: true,
			ProxyCheck:    ProxyCheckDetail{Risk: 52, IsProxy: false, Type: "Hosting"},
			CheckedAt:     now,
		})
		if dc.Tier != models.PurityTierC || dc.Score < 51 || dc.Score > 74 {
			t.Fatalf("expected C tier (51..74) for common datacenter, got tier=%s score=%d", dc.Tier, dc.Score)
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
