package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sublink/cache"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/services/decoy"
	"sublink/services/distribution"
	"sublink/services/geoip"
	"sublink/services/subcache"

	"github.com/gin-gonic/gin"
)

func gunzipBody(t *testing.T, raw []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer func() { _ = zr.Close() }()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	return string(out)
}

func TestSubscriptionCacheHitGzipAndInvalidation(t *testing.T) {
	setupClientsAPITestDB(t)
	clashTpl := writeTestClashTemplate(t)
	surgeTpl := writeTestSurgeTemplate(t)
	createClientSubscriptionFixture(t, clashTpl, surgeTpl, "cache-sub", "cache-token", "🇭🇰 HK-Cache-Node")

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/c/", GetClient)
	r.HEAD("/c/", GetClient)

	// 1. First GET with Accept-Encoding: gzip populates subcache and returns pre-compressed gzip body with readable flag.
	req1 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=cache-token&client=clash", nil)
	req1.Header.Set("User-Agent", "Clash/1.0")
	req1.Header.Set("Accept-Encoding", "gzip, deflate")
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)

	if rec1.Code != http.StatusOK {
		t.Fatalf("first GET status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	if rec1.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip, got %q", rec1.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(rec1.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", rec1.Header().Get("Vary"))
	}
	plain1 := gunzipBody(t, rec1.Body.Bytes())
	if !strings.Contains(plain1, "🇭🇰 HK-Cache-Node") || strings.Contains(plain1, `\U0001F`) {
		t.Fatalf("expected readable flag in gunzipped Clash YAML:\n%s", plain1)
	}
	if stats := subcache.Stats(); stats.Entries < 1 {
		t.Fatalf("expected cached entry in subcache, got %+v", stats)
	}

	// 2. Second GET without Accept-Encoding hits same cache entry and serves uncompressed RawBody.
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=cache-token&client=clash", nil)
	req2.Header.Set("User-Agent", "Clash/1.0")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Header().Get("Content-Encoding") != "" {
		t.Fatalf("plain GET unexpected: status=%d ce=%q", rec2.Code, rec2.Header().Get("Content-Encoding"))
	}
	if rec2.Body.String() != plain1 {
		t.Fatalf("plain cache hit diverged from gunzipped body")
	}

	// 3. HEAD request must never emit a body even with Accept-Encoding: gzip.
	headReq := httptest.NewRequestWithContext(context.Background(), http.MethodHead, "/c/?token=cache-token&client=clash", nil)
	headReq.Header.Set("User-Agent", "Clash/1.0")
	headReq.Header.Set("Accept-Encoding", "gzip")
	headRec := httptest.NewRecorder()
	r.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD emitted body: status=%d len=%d", headRec.Code, headRec.Body.Len())
	}

	// 4. Updating a node immediately invalidates subcache and returns updated node name.
	var node models.Node
	if err := database.DB.Where("name = ?", "cache-sub-node").First(&node).Error; err != nil {
		t.Fatalf("load node: %v", err)
	}
	node.LinkName = "🇯🇵 JP-Updated-Node"
	node.Link = "ss://YWVzLTEyOC1nY206cGFzc0BleGFtcGxlLmNvbTo0NDM=#" + node.LinkName
	if err := node.Update(); err != nil {
		t.Fatalf("update node: %v", err)
	}

	req3 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=cache-token&client=clash", nil)
	req3.Header.Set("User-Agent", "Clash/1.0")
	req3.Header.Set("Accept-Encoding", "gzip")
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, req3)
	plain3 := gunzipBody(t, rec3.Body.Bytes())
	if !strings.Contains(plain3, "🇯🇵 JP-Updated-Node") || strings.Contains(plain3, "HK-Cache-Node") {
		t.Fatalf("node update did not invalidate subcache:\n%s", plain3)
	}

	// 5. Template invalidation bumps render version and clears cache.
	verBefore := cache.GetSubscriptionRenderVersion()
	cache.InvalidateTemplateContent("demo.yaml")
	if cache.GetSubscriptionRenderVersion() <= verBefore {
		t.Fatal("InvalidateTemplateContent did not bump render version")
	}
}

func TestSubscriptionCacheNamespaceIsolationNormalDecoyAndDistribution(t *testing.T) {
	resetDistributionRateLimitsForTest()
	defer resetDistributionRateLimitsForTest()
	t.Cleanup(distribution.ResetAllowedUACacheForTest)

	_, mainSub, _, _ := setupDecoyAPITestEnv(t)
	restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
		if ip == "114.114.114.114" {
			return "🇨🇳 中国 江苏 南京", nil
		}
		return "🇺🇸 美国", nil
	})
	defer restoreGeo()

	decoyRule := models.DecoyRule{
		Name:                "cache-iso-decoy",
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
		t.Fatalf("init decoy cache: %v", err)
	}

	s := distribution.New(database.DB, "test-key")
	if err := s.Migrate(); err != nil {
		t.Fatalf("migrate distribution: %v", err)
	}
	cfg, err := s.Settings(context.Background())
	if err != nil {
		t.Fatalf("load dist settings: %v", err)
	}
	cfg.Domain = "sub.dist.example"
	cfg.PortalURL = "https://portal.dist.example/"
	cfg.ExposeExpiry = true
	if err := s.SaveSettings(context.Background(), cfg); err != nil {
		t.Fatalf("save dist settings: %v", err)
	}

	// Issue two credentials with different plans/names sharing the SAME mainSub.ID.
	paidList, err := s.Issue(context.Background(), distribution.IssueInput{Name: "PaidUser", SubscriptionID: mainSub.ID, Count: 1})
	if err != nil {
		t.Fatalf("issue paid cred: %v", err)
	}
	freeList, err := s.Issue(context.Background(), distribution.IssueInput{Name: "FreeUser", Plan: "free", SubscriptionID: mainSub.ID, Count: 1})
	if err != nil {
		t.Fatalf("issue free cred: %v", err)
	}
	paidCred, freeCred := paidList[0], freeList[0]
	expPaid := time.Now().Add(30 * 24 * time.Hour)
	expFree := time.Now().Add(24 * time.Hour)
	if _, err := s.UpdateCredential(context.Background(), paidCred.ID, distribution.CredentialPatch{ExpiresAt: &expPaid}); err != nil {
		t.Fatalf("update paid expiry: %v", err)
	}
	if _, err := s.UpdateCredential(context.Background(), freeCred.ID, distribution.CredentialPatch{ExpiresAt: &expFree}); err != nil {
		t.Fatalf("update free expiry: %v", err)
	}

	cnCity := geoip.CityLocation{Key: "CN:1", Country: "CN", Province: "江苏", City: "南京"}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/paraspace/*action", GetLegacyParaspaceClient)
	r.GET("/d/:token", func(c *gin.Context) {
		distributionClient(c, s, func(string) (geoip.CityLocation, error) { return cnCity, nil })
	})

	doGzip := func(path, ip, ua string) (*httptest.ResponseRecorder, string) {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		req.RemoteAddr = ip + ":54321"
		req.Host = "sub.dist.example"
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s (%s): status=%d body=%s", path, ua, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s (%s): expected gzip response", path, ua)
		}
		return rec, gunzipBody(t, rec.Body.Bytes())
	}

	// 1. Normal legacy pull (mainland) gets Real-HK-Pro, NO sub.dist.example direct rule.
	_, normalBody := doGzip("/paraspace/elextest/ck17dk3zy13x7rkn", "114.114.114.114", "clash.meta")
	if !strings.Contains(normalBody, "Real-HK-Pro") || strings.Contains(normalBody, "Decoy-Group-Node") || strings.Contains(normalBody, "DOMAIN,sub.dist.example,DIRECT") {
		t.Fatalf("normal namespace contaminated:\n%s", normalBody)
	}

	// 2. Decoy pull (overseas bare clash.meta) gets Decoy-Group-Node and interval=72, never leaks Real-HK-Pro.
	decoyRec, decoyBody := doGzip("/paraspace/elextest/ck17dk3zy13x7rkn", "8.8.4.4", "clash.meta")
	if !strings.Contains(decoyBody, "Decoy-Group-Node") || strings.Contains(decoyBody, "Real-HK-Pro") || decoyRec.Header().Get("profile-update-interval") != "72" {
		t.Fatalf("decoy namespace contaminated: interval=%q body=\n%s", decoyRec.Header().Get("profile-update-interval"), decoyBody)
	}

	// 3. Distribution PaidUser and FreeUser share dist:<subID> cached body (with DOMAIN,sub.dist.example,DIRECT)
	//    while each receives its OWN dynamic headers (profile-web-page-url, profile-update-interval, subscription-userinfo, Content-Disposition)!
	paidRec, paidBody := doGzip("/d/"+paidCred.Token+"?client=clash", "114.114.114.114", "Clash/1.0")
	freeRec, freeBody := doGzip("/d/"+freeCred.Token+"?client=clash", "114.114.114.114", "Clash/1.0")
	if !strings.Contains(paidBody, "Real-HK-Pro") || !strings.Contains(paidBody, "DOMAIN,sub.dist.example,DIRECT") {
		t.Fatalf("paid dist body missing expected nodes/direct rule:\n%s", paidBody)
	}
	if freeBody != paidBody {
		t.Fatalf("expected shared cached dist body for same resource sub")
	}
	if paidRec.Header().Get("profile-update-interval") != "12" || freeRec.Header().Get("profile-update-interval") != "6" {
		t.Fatalf("per-user intervals leaked: paid=%q free=%q", paidRec.Header().Get("profile-update-interval"), freeRec.Header().Get("profile-update-interval"))
	}
	if !strings.HasSuffix(paidRec.Header().Get("profile-web-page-url"), "#token="+paidCred.Token) ||
		!strings.HasSuffix(freeRec.Header().Get("profile-web-page-url"), "#token="+freeCred.Token) {
		t.Fatalf("per-user profile-web-page-url leaked: paid=%q free=%q", paidRec.Header().Get("profile-web-page-url"), freeRec.Header().Get("profile-web-page-url"))
	}
	if paidRec.Header().Get("subscription-userinfo") == freeRec.Header().Get("subscription-userinfo") {
		t.Fatalf("per-user subscription-userinfo leaked: %q", paidRec.Header().Get("subscription-userinfo"))
	}
	if !strings.Contains(paidRec.Header().Get("Content-Disposition"), "PaidUser.yaml") ||
		!strings.Contains(freeRec.Header().Get("Content-Disposition"), "FreeUser.yaml") {
		t.Fatalf("per-user Content-Disposition leaked: paid=%q free=%q", paidRec.Header().Get("Content-Disposition"), freeRec.Header().Get("Content-Disposition"))
	}
}

func TestSubscriptionCacheSingleflightConcurrency(t *testing.T) {
	setupClientsAPITestDB(t)
	clashTpl := writeTestClashTemplate(t)
	surgeTpl := writeTestSurgeTemplate(t)
	createClientSubscriptionFixture(t, clashTpl, surgeTpl, "sf-sub", "sf-token", "🇯🇵 SF-Node")

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/c/", GetClient)

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		useGzip := i%2 == 0
		go func(gz bool) {
			defer wg.Done()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=sf-token&client=clash", nil)
			req.Header.Set("User-Agent", "Clash/1.0")
			if gz {
				req.Header.Set("Accept-Encoding", "gzip")
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errs <- "unexpected status"
				return
			}
			body := rec.Body.String()
			if gz {
				if rec.Header().Get("Content-Encoding") != "gzip" {
					errs <- "missing gzip encoding"
					return
				}
				zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
				if err != nil {
					errs <- err.Error()
					return
				}
				raw, err := io.ReadAll(zr)
				_ = zr.Close()
				if err != nil {
					errs <- err.Error()
					return
				}
				body = string(raw)
			}
			if !strings.Contains(body, "🇯🇵 SF-Node") {
				errs <- "missing expected node"
			}
		}(useGzip)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatalf("concurrent pull failed: %s", msg)
	}
}

func BenchmarkGetClientClashCachedVsUncached(b *testing.B) {
	gin.SetMode(gin.ReleaseMode)

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized
	db := testutil.OpenMemoryDB(b, "bench_clients")
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = true
	b.Cleanup(func() {
		models.WaitForPendingAccessRecords()
		subcache.ResetForTest()
		resetSubscriptionAirportIDsCacheForTest()
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(b, db)
	})

	if err := db.AutoMigrate(
		&models.Subcription{},
		&models.Node{},
		&models.SubcriptionNode{},
		&models.SubcriptionGroup{},
		&models.SubcriptionAirport{},
		&models.SubcriptionScript{},
		&models.SubscriptionShare{},
		&models.SubscriptionChainRule{},
		&models.Script{},
		&models.SystemSetting{},
	); err != nil {
		b.Fatal(err)
	}
	_ = models.InitNodeCache()
	_ = models.InitSubcriptionCache()
	_ = models.InitSubscriptionShareCache()
	_ = models.InitChainRuleCache()
	_ = models.InitScriptCache()
	_ = models.InitSettingCache()
	subcache.ResetForTest()
	resetSubscriptionAirportIDsCacheForTest()

	tplPath := b.TempDir() + "/bench-clash.yaml"
	if err := os.WriteFile(tplPath, []byte(testClashTemplate), 0o600); err != nil {
		b.Fatal(err)
	}
	sub := models.Subcription{
		Name:                  "bench-sub",
		Config:                `{"clash":"` + tplPath + `"}`,
		RefreshUsageOnRequest: false,
	}
	if err := sub.Add(); err != nil {
		b.Fatal(err)
	}
	sub.RefreshUsageOnRequest = false
	_ = sub.Update()
	nodes := make([]models.Node, 0, 100)
	for i := 0; i < 100; i++ {
		idx := strconv.Itoa(i)
		n := models.Node{
			Name:     "bench-node-" + idx,
			LinkName: "🇭🇰 HK-Bench-" + idx,
			Link:     "ss://YWVzLTEyOC1nY206cGFzc0BleGFtcGxlLmNvbTo0NDM=#HK-Bench-" + idx,
			LinkHash: "bench-hash-" + idx,
			Protocol: "ss",
			Source:   "manual",
		}
		if err := n.Add(); err != nil {
			b.Fatal(err)
		}
		nodes = append(nodes, n)
	}
	sub.Nodes = nodes
	if err := sub.AddNode(); err != nil {
		b.Fatal(err)
	}
	share := models.SubscriptionShare{
		SubscriptionID: sub.ID,
		Token:          "bench-token",
		Name:           "bench share",
		ExpireType:     models.ExpireTypeNever,
		Enabled:        true,
	}
	if err := share.Add(); err != nil {
		b.Fatal(err)
	}

	r := gin.New()
	r.GET("/c/", GetClient)

	b.Run("Uncached", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			subcache.Invalidate()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=bench-token&client=clash", nil)
			req.Header.Set("User-Agent", "Clash/1.0")
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status=%d", rec.Code)
			}
		}
	})

	// Warm cache once
	warmReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=bench-token&client=clash", nil)
	warmReq.Header.Set("User-Agent", "Clash/1.0")
	warmReq.Header.Set("Accept-Encoding", "gzip")
	warmRec := httptest.NewRecorder()
	r.ServeHTTP(warmRec, warmReq)
	if warmRec.Code != http.StatusOK || warmRec.Header().Get("Content-Encoding") != "gzip" {
		b.Fatalf("warmup failed: status=%d ce=%q", warmRec.Code, warmRec.Header().Get("Content-Encoding"))
	}

	b.Run("CachedGzip", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=bench-token&client=clash", nil)
			req.Header.Set("User-Agent", "Clash/1.0")
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
				b.Fatalf("cached pull failed: status=%d ce=%q", rec.Code, rec.Header().Get("Content-Encoding"))
			}
		}
	})
}
