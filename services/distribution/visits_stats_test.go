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

	// Add visits for c1 with HWID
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
		HWID:         "HWID-DEVICE-1",
		Country:      "CN",
		Province:     "湖北",
		City:         "武汉",
		Result:       "region_denied",
	}
	if err := s.RecordVisit(ctx, v2); err != nil {
		t.Fatal(err)
	}

	// Add visits with 2 more distinct HWIDs for c1 to test suspicious share flag (> 2 devices)
	v2_2 := Visit{
		CredentialID: c1.ID,
		IP:           "119.98.224.151",
		UA:           "Shadowrocket/2242 CFNetwork/1498.700.2 Darwin/23.6.0",
		HWID:         "HWID-DEVICE-2",
		Country:      "CN",
		Province:     "湖北",
		City:         "武汉",
		Result:       "allowed",
	}
	if err := s.RecordVisit(ctx, v2_2); err != nil {
		t.Fatal(err)
	}
	v2_3 := Visit{
		CredentialID: c1.ID,
		IP:           "119.98.224.152",
		UA:           "Shadowrocket/2242 CFNetwork/1498.700.2 Darwin/23.6.0",
		HWID:         "HWID-DEVICE-3",
		Country:      "CN",
		Province:     "湖北",
		City:         "武汉",
		Result:       "allowed",
	}
	if err := s.RecordVisit(ctx, v2_3); err != nil {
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
	if allVisits.Total != 5 {
		t.Fatalf("expected 5 visits, got %d", allVisits.Total)
	}
	if allVisits.Items[0].Client == "" {
		t.Fatalf("expected parsed client, got empty")
	}
	if allVisits.Items[0].CredentialName == "" {
		t.Fatalf("expected credential name, got empty")
	}

	// Test keyword filter by HWID
	hwidVisits, err := s.Visits(ctx, ListFilter{Keyword: "HWID-DEVICE-2"})
	if err != nil {
		t.Fatal(err)
	}
	if hwidVisits.Total != 1 {
		t.Fatalf("expected 1 visit matching HWID-DEVICE-2, got %d", hwidVisits.Total)
	}

	// Test global stats (credentialID = 0)
	globalStats, err := s.VisitStats(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if globalStats.TotalVisits != 5 {
		t.Fatalf("expected 5 total visits, got %d", globalStats.TotalVisits)
	}
	if globalStats.UniqueHWIDs != 3 {
		t.Fatalf("expected 3 unique HWIDs, got %d", globalStats.UniqueHWIDs)
	}

	// Test single credential stats (credentialID = c1.ID)
	c1Stats, err := s.VisitStats(ctx, c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c1Stats.TotalVisits != 4 {
		t.Fatalf("expected 4 visits for c1, got %d", c1Stats.TotalVisits)
	}
	if c1Stats.UniqueHWIDs != 3 {
		t.Fatalf("expected 3 unique HWIDs for c1, got %d", c1Stats.UniqueHWIDs)
	}
	if !c1Stats.SuspiciousShare {
		t.Fatalf("expected suspicious share flag to be true when HWIDs > 2")
	}
}
