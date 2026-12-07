package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"sublink/services/distribution"
)

func TestDistributionVisitsAndStatsAPIs(t *testing.T) {
	s, cred := distributionFixture(t)
	ctx := context.Background()

	// Record visits
	_ = s.RecordVisit(ctx, distribution.Visit{
		CredentialID: cred.ID,
		IP:           "119.98.224.149",
		UA:           "clash-verge/v2.5.2",
		Country:      "CN",
		Province:     "湖北",
		City:         "武汉",
		Result:       "allowed",
	})
	_ = s.RecordVisit(ctx, distribution.Visit{
		CredentialID: cred.ID,
		IP:           "119.98.224.150",
		UA:           "Shadowrocket/2242 CFNetwork/1498.700.2",
		Country:      "CN",
		Province:     "湖北",
		City:         "武汉",
		Result:       "region_denied",
	})

	gin.SetMode(gin.TestMode)

	// Test GET /visits
	t.Run("GET /visits", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/v1/distribution/visits?page=1&size=20", nil)
		DistributionVisits(c)

		if w.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp struct {
			Code int `json:"code"`
			Data struct {
				Total int                         `json:"total"`
				Items []distribution.VisitSummary `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Code != 200 {
			t.Fatalf("expected code 200, got %d", resp.Code)
		}
		if resp.Data.Total < 2 {
			t.Fatalf("expected at least 2 visits, got %d", resp.Data.Total)
		}
		foundAllowed := false
		for _, item := range resp.Data.Items {
			if item.Result == "allowed" {
				foundAllowed = true
				if item.Client != "Clash Verge" {
					t.Errorf("expected client Clash Verge, got %q", item.Client)
				}
				if item.CredentialName == "" {
					t.Errorf("expected non-empty credential name")
				}
			}
		}
		if !foundAllowed {
			t.Errorf("expected to find allowed visit")
		}
	})

	// Test GET /visits/stats (global)
	t.Run("GET /visits/stats global", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/v1/distribution/visits/stats", nil)
		DistributionVisitStats(c)

		if w.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp struct {
			Code int                     `json:"code"`
			Data distribution.VisitStats `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Code != 200 {
			t.Fatalf("expected code 200, got %d", resp.Code)
		}
		if resp.Data.TotalVisits < 2 {
			t.Fatalf("expected at least 2 total visits, got %d", resp.Data.TotalVisits)
		}
		if resp.Data.DomesticRegions < 1 {
			t.Fatalf("expected at least 1 domestic region, got %d", resp.Data.DomesticRegions)
		}
	})

	// Test GET /visits/stats with credential_id
	t.Run("GET /visits/stats for single credential", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/v1/distribution/visits/stats?credential_id=999999", nil)
		DistributionVisitStats(c)

		if w.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp struct {
			Code int                     `json:"code"`
			Data distribution.VisitStats `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.TotalVisits != 0 {
			t.Fatalf("expected 0 visits for non-existent credential, got %d", resp.Data.TotalVisits)
		}
	})
}
