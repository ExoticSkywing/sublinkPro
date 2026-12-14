package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/services/mihomo"
	"sublink/services/purity"
	"sync/atomic"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/metacubex/mihomo/constant"
	"gorm.io/gorm"
)

func TestApplyNodeQualityInfoFillsLandingIPAndComputesL1Purity(t *testing.T) {
	node := &models.Node{Name: "res-1"}
	applyNodeQualityInfo(node, &mihomo.QualityCheckResult{
		Status:        models.QualityStatusSuccess,
		Family:        models.QualityFamilyIPv4,
		IP:            "203.0.113.5",
		IsResidential: true,
		IsBroadcast:   false,
		FraudScore:    8,
	})
	if node.LandingIP != "203.0.113.5" {
		t.Fatalf("expected LandingIP backfilled from quality.IP, got %q", node.LandingIP)
	}
	if node.PurityTier != models.PurityTierS || node.PurityScore != 8 || node.PurityDetail == "" {
		t.Fatalf("unexpected L1 purity: tier=%q score=%d detail=%q", node.PurityTier, node.PurityScore, node.PurityDetail)
	}

	resetNodeQualityInfo(node)
	if node.PurityTier != "" || node.PurityScore != -1 || node.PurityDetail != "" {
		t.Fatalf("resetNodeQualityInfo did not clear purity fields: %+v", node)
	}
}

func TestSchedulerBatchEnrichAndSiblingPropagation(t *testing.T) {
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "scheduler_purity_test")), &gorm.Config{})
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

	// n1 is in the speedtest batch; nSibling is NOT in the batch but shares the same LandingIP
	n1 := &models.Node{
		Name:          "batch-node",
		LinkName:      "batch-node",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.1.1:8388#batch-node",
		LandingIP:     "198.51.100.42",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    10,
	}
	nSibling := &models.Node{
		Name:          "sibling-node",
		LinkName:      "sibling-node",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.1.2:8388#sibling-node",
		LandingIP:     "198.51.100.42",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    10,
	}
	if err := n1.Add(); err != nil {
		t.Fatalf("add n1: %v", err)
	}
	if err := nSibling.Add(); err != nil {
		t.Fatalf("add nSibling: %v", err)
	}

	var l2Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l2Hits.Add(1)
		if strings.HasPrefix(r.URL.Path, "/v2/") {
			_, _ = fmt.Fprintf(w, `{"status":"ok","198.51.100.42":{"proxy":"no","type":"Hosting","risk":14,"provider":"DMIT"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ip":"198.51.100.42","isp":{"asn":"AS36947","org":"DMIT","isp":"DMIT"},"risk":{"risk_score":12,"is_datacenter":true}}`)
	}))
	defer srv.Close()

	proxy := testutil.NewTrackingProxy(t, "")
	t.Cleanup(purity.SetDefaultClientForTest(purity.NewClient(purity.ClientConfig{
		IPQueryBaseURL:    srv.URL,
		ProxyCheckBaseURL: srv.URL,
	})))
	t.Cleanup(purity.SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
		return proxy, nil
	}))

	results := []models.SpeedTestResult{
		{
			NodeID:        n1.ID,
			LandingIP:     "198.51.100.42",
			QualityStatus: models.QualityStatusSuccess,
			FraudScore:    10,
			IsResidential: false,
			IsBroadcast:   false,
		},
	}

	enriched := enrichSpeedTestResultsPurity(context.Background(), []models.Node{*n1}, results, true, true)
	if err := models.BatchUpdateSpeedResults(results); err != nil {
		t.Fatalf("BatchUpdateSpeedResults: %v", err)
	}
	propagateEnrichedLandingIPs(enriched)

	if l2Hits.Load() != 2 {
		t.Fatalf("expected 2 L2 calls (ipquery+proxycheck), got %d", l2Hits.Load())
	}
	if results[0].PurityTier != models.PurityTierB || results[0].PurityScore < 34 {
		t.Fatalf("expected B tier (>=34) for clean datacenter under Purity v2, got %q (score=%d)", results[0].PurityTier, results[0].PurityScore)
	}
	var rep purity.PurityReport
	if err := json.Unmarshal([]byte(results[0].PurityDetail), &rep); err != nil || len(rep.Sources) != 3 {
		t.Fatalf("expected 3 fused sources in PurityDetail, got %+v err=%v", rep, err)
	}

	// Non-batch sibling with same LandingIP must also be updated in cache & DB
	sibUpdated, ok := models.GetNodeByID(nSibling.ID)
	if !ok || sibUpdated.PurityTier != models.PurityTierB || sibUpdated.PurityScore != results[0].PurityScore {
		t.Fatalf("sibling node not propagated: %+v", sibUpdated)
	}
}

func TestApplyNodeQualityResultPreservesHistoricalQualityOnTransientFailure(t *testing.T) {
	baseNode := func() *models.Node {
		return &models.Node{
			Name:           "tw-res",
			LandingIP:      "211.20.18.215",
			IsBroadcast:    false,
			IsResidential:  true,
			FraudScore:     5,
			QualityStatus:  models.QualityStatusSuccess,
			QualityFamily:  models.QualityFamilyIPv4,
			QualityCheckAt: "2026-12-12 08:00:00",
			PurityScore:    6,
			PurityTier:     models.PurityTierS,
			PurityDetail:   `{"tier":"S","score":6}`,
		}
	}

	t.Run("same landing IP transient L1 failure preserves historical quality", func(t *testing.T) {
		n := baseNode()
		applyNodeQualityResult(n, &mihomo.QualityCheckResult{Status: models.QualityStatusFailed, Reason: "status_429"}, true, "211.20.18.215", "211.20.18.215")
		if n.QualityStatus != models.QualityStatusSuccess || n.FraudScore != 5 || !n.IsResidential || n.PurityTier != models.PurityTierS || n.PurityScore != 6 || n.PurityDetail != `{"tier":"S","score":6}` || n.QualityCheckAt != "2026-12-12 08:00:00" {
			t.Fatalf("historical quality was overwritten: %+v", n)
		}
	})

	t.Run("empty landing IP transient nil quality preserves historical quality", func(t *testing.T) {
		n := baseNode()
		applyNodeQualityResult(n, nil, true, "211.20.18.215", "")
		if n.QualityStatus != models.QualityStatusSuccess || n.FraudScore != 5 || n.PurityTier != models.PurityTierS || n.PurityScore != 6 || n.QualityCheckAt != "2026-12-12 08:00:00" {
			t.Fatalf("historical quality was overwritten on empty IP: %+v", n)
		}
	})

	t.Run("changed landing IP does not preserve stale quality", func(t *testing.T) {
		n := baseNode()
		n.LandingIP = "198.51.100.99"
		applyNodeQualityResult(n, &mihomo.QualityCheckResult{Status: models.QualityStatusFailed, Reason: "timeout"}, true, "211.20.18.215", "198.51.100.99")
		if n.QualityStatus != models.QualityStatusFailed || n.FraudScore != -1 || n.PurityTier != "" || n.PurityScore != -1 || n.QualityCheckAt != "" {
			t.Fatalf("changed IP should not retain stale IP quality: %+v", n)
		}
	})

	t.Run("disconnected node preserves existing valid historical quality", func(t *testing.T) {
		n := baseNode()
		applyNodeQualityResult(n, nil, false, "211.20.18.215", "")
		if n.QualityStatus != models.QualityStatusSuccess || n.FraudScore != 5 || n.PurityTier != models.PurityTierS || n.PurityScore != 6 || n.QualityCheckAt != "2026-12-12 08:00:00" {
			t.Fatalf("disconnected node with valid S quality should preserve historical quality: %+v", n)
		}
	})

	t.Run("disconnected node without valid historical quality resets", func(t *testing.T) {
		n := &models.Node{Name: "untested-node", QualityStatus: models.QualityStatusFailed, FraudScore: -1}
		applyNodeQualityResult(n, nil, false, "", "")
		if n.QualityStatus != models.QualityStatusUntested || n.FraudScore != -1 || n.PurityTier != "" || n.PurityScore != -1 {
			t.Fatalf("disconnected untested/failed node should reset quality: %+v", n)
		}
	})
}
