package distribution

import (
	"context"
	"testing"
)

func TestVisitSummariesAndStats(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()

	c1 := issueOne(t, s)
	c2 := issueOne(t, s)

	// Add visits for c1
	v1 := Visit{
		CredentialID: c1.ID,
		IP:           "119.98.224.149",
		UA:           "clash-verge/v2.5.2",
		Country:      "CN",
		Province:     "湖北",
		City:         "武汉",
		Result:       "allowed",
	}
	if err := s.RecordVisit(ctx, v1); err != nil {
		t.Fatal(err)
	}

	v2 := Visit{
		CredentialID: c1.ID,
		IP:           "119.98.224.150",
		UA:           "Shadowrocket/2242 CFNetwork/1498.700.2 Darwin/23.6.0",
		Country:      "CN",
		Province:     "湖北",
		City:         "武汉",
		Result:       "region_denied",
	}
	if err := s.RecordVisit(ctx, v2); err != nil {
		t.Fatal(err)
	}

	// Add visit for c2
	v3 := Visit{
		CredentialID: c2.ID,
		IP:           "183.14.30.20",
		UA:           "Mihomo/1.18.0",
		Country:      "CN",
		Province:     "广东",
		City:         "深圳",
		Result:       "expired",
	}
	if err := s.RecordVisit(ctx, v3); err != nil {
		t.Fatal(err)
	}

	// Test Store.Visits list
	allVisits, err := s.Visits(ctx, ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if allVisits.Total != 3 {
		t.Fatalf("expected 3 visits, got %d", allVisits.Total)
	}
	if allVisits.Items[0].Client == "" {
		t.Fatalf("expected parsed client, got empty")
	}
	if allVisits.Items[0].CredentialName == "" {
		t.Fatalf("expected credential name, got empty")
	}

	// Test keyword filter
	kwVisits, err := s.Visits(ctx, ListFilter{Keyword: "武汉"})
	if err != nil {
		t.Fatal(err)
	}
	if kwVisits.Total != 2 {
		t.Fatalf("expected 2 visits for 武汉, got %d", kwVisits.Total)
	}

	// Test status filter
	statusVisits, err := s.Visits(ctx, ListFilter{Status: "allowed"})
	if err != nil {
		t.Fatal(err)
	}
	if statusVisits.Total != 1 {
		t.Fatalf("expected 1 allowed visit, got %d", statusVisits.Total)
	}

	// Test global stats (credentialID = 0)
	globalStats, err := s.VisitStats(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if globalStats.TotalVisits != 3 {
		t.Fatalf("expected 3 total visits, got %d", globalStats.TotalVisits)
	}
	if globalStats.AllowedVisits != 1 {
		t.Fatalf("expected 1 allowed visit, got %d", globalStats.AllowedVisits)
	}
	if globalStats.DeniedVisits != 2 {
		t.Fatalf("expected 2 denied visits, got %d", globalStats.DeniedVisits)
	}
	if globalStats.DomesticVisits != 3 {
		t.Fatalf("expected 3 domestic visits, got %d", globalStats.DomesticVisits)
	}
	if globalStats.DomesticIPs != 3 {
		t.Fatalf("expected 3 domestic IPs, got %d", globalStats.DomesticIPs)
	}
	if globalStats.DomesticRegions != 2 {
		t.Fatalf("expected 2 domestic regions, got %d", globalStats.DomesticRegions)
	}
	if len(globalStats.Clients) == 0 {
		t.Fatalf("expected client stats, got 0")
	}

	// Test single credential stats (credentialID = c1.ID)
	c1Stats, err := s.VisitStats(ctx, c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c1Stats.TotalVisits != 2 {
		t.Fatalf("expected 2 visits for c1, got %d", c1Stats.TotalVisits)
	}
	if c1Stats.AllowedVisits != 1 {
		t.Fatalf("expected 1 allowed visit for c1, got %d", c1Stats.AllowedVisits)
	}
	if c1Stats.DeniedVisits != 1 {
		t.Fatalf("expected 1 denied visit for c1, got %d", c1Stats.DeniedVisits)
	}
	if c1Stats.DomesticRegions != 1 {
		t.Fatalf("expected 1 domestic region for c1, got %d", c1Stats.DomesticRegions)
	}
}
