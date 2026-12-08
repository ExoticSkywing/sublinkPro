package distribution

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sublink/models"
)

func setupDualPoolStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	s, now := testStore(t)
	if err := s.DB.Create(&models.Subcription{ID: 2, Name: "free-pool"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&models.Subcription{ID: 3, Name: "paid-pool"}).Error; err != nil {
		t.Fatal(err)
	}
	return s, now
}

func TestSettingsDualPoolFreePolicyAndIntegrationSecrets(t *testing.T) {
	s, _ := setupDualPoolStore(t)
	ctx := context.Background()

	cfg, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FreeMaxCapDays != 10 || cfg.FreeRenewWindowDays != 3 || cfg.ExposeExpiry || cfg.IntegrationEnabled {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	// Simulate existing row with 0 values before backfill migration.
	if err := s.DB.Model(&Settings{}).Where("id = ?", 1).Updates(map[string]any{
		"free_max_cap_days":      0,
		"free_renew_window_days": 0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	cfg, err = s.Settings(ctx)
	if err != nil || cfg.FreeMaxCapDays != 10 || cfg.FreeRenewWindowDays != 3 {
		t.Fatalf("migrate backfill failed: %+v %v", cfg, err)
	}

	// Rotate integration secret, verify encrypted at rest and never leaked in JSON.
	if _, err := s.OpenIntegrationSecret(ctx); err != Inactive {
		t.Fatalf("disabled secret returned %v, want Inactive", err)
	}
	plain1, err := s.RotateIntegrationSecret(ctx)
	if err != nil || len(plain1) != 64 {
		t.Fatalf("rotate secret failed: len=%d err=%v", len(plain1), err)
	}
	opened, err := s.OpenIntegrationSecret(ctx)
	if err != nil || opened != plain1 {
		t.Fatalf("open secret mismatch: got=%q want=%q err=%v", opened, plain1, err)
	}
	cfg, err = s.Settings(ctx)
	if err != nil || !cfg.IntegrationEnabled || cfg.IntegrationSecret == "" || cfg.IntegrationSecret == plain1 {
		t.Fatalf("secret storage/flag broken: enabled=%v sameAsPlain=%v err=%v", cfg.IntegrationEnabled, cfg.IntegrationSecret == plain1, err)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), plain1) || strings.Contains(string(encoded), cfg.IntegrationSecret) {
		t.Fatal("settings JSON leaked integration secret")
	}

	// Save valid settings; verify integration secret is preserved.
	cfg.FreeSubscriptionID = 2
	cfg.PaidSubscriptionID = 3
	cfg.FreeMaxCapDays = 14
	cfg.FreeRenewWindowDays = 5
	cfg.ExposeExpiry = true
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stored.FreeSubscriptionID != 2 || stored.PaidSubscriptionID != 3 || stored.FreeMaxCapDays != 14 || stored.FreeRenewWindowDays != 5 || !stored.ExposeExpiry || !stored.IntegrationEnabled {
		t.Fatalf("saved settings mismatch: %+v", stored)
	}
	openedAfterSave, err := s.OpenIntegrationSecret(ctx)
	if err != nil || openedAfterSave != plain1 {
		t.Fatalf("SaveSettings overwrote integration secret: %v", err)
	}

	// Omitting FreeMaxCapDays / FreeRenewWindowDays (0) preserves existing values.
	omit := stored
	omit.FreeMaxCapDays = 0
	omit.FreeRenewWindowDays = 0
	if err := s.SaveSettings(ctx, omit); err != nil {
		t.Fatal(err)
	}
	stored, _ = s.Settings(ctx)
	if stored.FreeMaxCapDays != 14 || stored.FreeRenewWindowDays != 5 {
		t.Fatalf("omitted fields overwrote cap/window: %+v", stored)
	}

	// Invalid bounds & nonexistent subscription IDs must be rejected.
	invalidCases := []func(*Settings){
		func(c *Settings) { c.FreeMaxCapDays = -1 },
		func(c *Settings) { c.FreeMaxCapDays = 31 },
		func(c *Settings) { c.FreeRenewWindowDays = -1 },
		func(c *Settings) { c.FreeRenewWindowDays = 31 },
		func(c *Settings) { c.FreeSubscriptionID = -1 },
		func(c *Settings) { c.FreeSubscriptionID = 999 },
		func(c *Settings) { c.PaidSubscriptionID = -1 },
		func(c *Settings) { c.PaidSubscriptionID = 999 },
	}
	for i, mutate := range invalidCases {
		bad := stored
		mutate(&bad)
		if err := s.SaveSettings(ctx, bad); err != Invalid {
			t.Fatalf("case %d: expected Invalid, got %v", i, err)
		}
	}

	// Rotate again produces a different secret; disable clears it.
	plain2, err := s.RotateIntegrationSecret(ctx)
	if err != nil || plain2 == plain1 || len(plain2) != 64 {
		t.Fatalf("second rotate failed: err=%v", err)
	}
	if err := s.DisableIntegrationSecret(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenIntegrationSecret(ctx); err != Inactive {
		t.Fatalf("expected Inactive after disable, got %v", err)
	}
	stored, _ = s.Settings(ctx)
	if stored.IntegrationEnabled {
		t.Fatal("integration_enabled remained true after disable")
	}
}

func TestIssuePlansAndUnactivatedRedeemAndManualEdit(t *testing.T) {
	s, now := setupDualPoolStore(t)
	ctx := context.Background()

	cfg, _ := s.Settings(ctx)
	cfg.FreeSubscriptionID = 2
	cfg.PaidSubscriptionID = 3
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	// Invalid plan rejected.
	if _, err := s.Issue(ctx, IssueInput{Name: "bad", Count: 1, SubscriptionID: 1, Plan: "month"}); err != Invalid {
		t.Fatalf("invalid plan accepted: %v", err)
	}

	// Issue free plan with SubscriptionID=0 auto-selects FreeSubscriptionID.
	freeCreds, err := s.Issue(ctx, IssueInput{Name: "free-user", Count: 1, Plan: "free"})
	if err != nil {
		t.Fatal(err)
	}
	fc := freeCreds[0]
	if fc.Plan != "free" || fc.TrialDays != 0 || fc.SubscriptionID != 2 || fc.ActivatedAt != nil {
		t.Fatalf("unexpected free credential: %+v", fc)
	}

	// Unactivated 0-day free credential must not deliver real nodes before redemption.
	d, err := s.Check(ctx, fc.Token, testCity(1))
	if err != nil || d.Result != "expired" {
		t.Fatalf("unactivated 0-day free credential check = %+v %v, want expired", d, err)
	}
	d, err = s.CommitDelivery(ctx, fc.Token, testCity(1), fc.SubscriptionID)
	if err != nil || d.Result != "expired" {
		t.Fatalf("unactivated 0-day free credential delivery = %+v %v, want expired", d, err)
	}

	// Direct redeem on unactivated credential activates it immediately.
	fixedCards, err := s.CreateCards(ctx, CardInput{Name: "free-5d", Count: 1, Kind: "free", Days: 5})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Redeem(ctx, fc.Token, fixedCards[0].Code, "web")
	if err != nil {
		t.Fatal(err)
	}
	if r.GrantedDays != 5 || r.Capped || r.GachaTier != 0 || r.After == nil || r.After.Sub(*now) != 5*24*time.Hour {
		t.Fatalf("unexpected fixed free redemption: %+v", r)
	}
	updated, err := s.ByID(ctx, fc.ID)
	if err != nil || updated.ActivatedAt == nil || !updated.ActivatedAt.Equal(*now) || updated.Plan != "free" || updated.SubscriptionID != 2 {
		t.Fatalf("unactivated redeem did not activate properly: %+v %v", updated, err)
	}
	d, err = s.CommitDelivery(ctx, fc.Token, testCity(1), updated.SubscriptionID)
	if err != nil || d.Result != "allowed" {
		t.Fatalf("delivery after free redemption failed: %+v %v", d, err)
	}

	// UpdateCredential setting ExpiresAt/Permanent on unactivated credential auto-activates it.
	unactTrial := issueOne(t, s)
	targetExp := now.Add(20 * 24 * time.Hour)
	edited, err := s.UpdateCredential(ctx, unactTrial.ID, CredentialPatch{ExpiresAt: &targetExp})
	if err != nil {
		t.Fatal(err)
	}
	if edited.ActivatedAt == nil || !edited.ActivatedAt.Equal(*now) || edited.ExpiresAt == nil || !edited.ExpiresAt.Equal(targetExp) || edited.Plan != "manual" {
		t.Fatalf("manual edit did not auto-activate: %+v", edited)
	}

	// Unactivated credential directly redeeming a permanent card.
	unactPerm := issueOne(t, s)
	perm := true
	editedPerm, err := s.UpdateCredential(ctx, unactPerm.ID, CredentialPatch{Permanent: &perm})
	if err != nil || editedPerm.ActivatedAt == nil || !editedPerm.Permanent || editedPerm.ExpiresAt != nil {
		t.Fatalf("manual permanent edit failed: %+v %v", editedPerm, err)
	}

	// ApplyRegion still requires activation.
	stillUnact := issueOne(t, s)
	if _, err := s.ApplyRegion(ctx, ApplyInput{Link: stillUnact.Token, VisitID: 1, Reason: "travel reason"}); err != NotActivated {
		t.Fatalf("ApplyRegion on unactivated credential = %v, want NotActivated", err)
	}
}

func TestFourTierCardsCreationUpdateAndDualPoolSwitching(t *testing.T) {
	s, now := setupDualPoolStore(t)
	ctx := context.Background()

	cfg, _ := s.Settings(ctx)
	cfg.FreeSubscriptionID = 2
	cfg.PaidSubscriptionID = 3
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	// Validate Days bounds on CreateCards.
	for _, bad := range []CardInput{
		{Name: "neg", Count: 1, Kind: "free", Days: -1},
		{Name: "over", Count: 1, Kind: "free", Days: 11},
		{Name: "paid-days", Count: 1, Kind: "month", Days: 5},
		{Name: "year-days", Count: 1, Kind: "year", Days: 1},
		{Name: "bad-kind", Count: 1, Kind: "weekly", Days: 0},
	} {
		if _, err := s.CreateCards(ctx, bad); err != Invalid {
			t.Fatalf("CreateCards(%+v) = %v, want Invalid", bad, err)
		}
	}

	// Single-use free card with fixed days can switch kind and clears Days=0.
	freeFixed, err := s.CreateCards(ctx, CardInput{Name: "single-free", Count: 1, Kind: "free", Days: 6})
	if err != nil {
		t.Fatal(err)
	}
	if freeFixed[0].Cycle != "" || freeFixed[0].Days != 6 {
		t.Fatalf("unexpected single free card: %+v", freeFixed[0])
	}
	monthKind := "month"
	futureEnd, _ := json.Marshal(now.Add(48 * time.Hour))
	if err := s.UpdateCard(ctx, freeFixed[0].ID, CardPatch{Kind: &monthKind, EndsAt: futureEnd}); err != nil {
		t.Fatalf("update unredeemed single free card failed: %v", err)
	}
	detail, err := s.CardByID(ctx, freeFixed[0].ID)
	if err != nil || detail.Kind != "month" || detail.Days != 0 {
		t.Fatalf("kind switch did not clear days: %+v %v", detail, err)
	}
	// Switching back to free keeps Days=0 (blind box).
	freeKind := "free"
	if err := s.UpdateCard(ctx, freeFixed[0].ID, CardPatch{Kind: &freeKind}); err != nil {
		t.Fatalf("switch single card to free failed: %v", err)
	}

	// Issue free user -> redeem fixed 2d free card -> upgrade to month (keeps 2d bonus + switches to paid pool 3)
	// -> stack year -> expire -> drop back to free pool 2 on free card -> upgrade to permanent (switches to paid pool 3).
	creds, err := s.Issue(ctx, IssueInput{Name: "lifecycle", Count: 1, Plan: "free"})
	if err != nil {
		t.Fatal(err)
	}
	c := creds[0]

	free2d, err := s.CreateCards(ctx, CardInput{Name: "f2", Count: 1, Kind: "free", Days: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, c.Token, free2d[0].Code, "web"); err != nil {
		t.Fatal(err)
	}
	// Redeemed single-use free card is locked from kind edits and cannot be used by another user.
	if err := s.UpdateCard(ctx, free2d[0].ID, CardPatch{Kind: &monthKind}); err != CardLocked {
		t.Fatalf("redeemed single free card editable: %v", err)
	}
	other := issueOne(t, s)
	if _, err := s.Redeem(ctx, other.Token, free2d[0].Code, "web"); err != CardUsed {
		t.Fatalf("single free card reused by other: %v", err)
	}

	monthCards, err := s.CreateCards(ctx, CardInput{Name: "m1", Count: 1, Kind: "month"})
	if err != nil {
		t.Fatal(err)
	}
	rMonth, err := s.Redeem(ctx, c.Token, monthCards[0].Code, "api")
	if err != nil {
		t.Fatal(err)
	}
	wantMonthExp := addMonths(now.Add(2*24*time.Hour), 1)
	if rMonth.After == nil || !rMonth.After.Equal(wantMonthExp) {
		t.Fatalf("month upgrade expiry=%v, want %v (must keep 2d bonus)", rMonth.After, wantMonthExp)
	}
	stored, _ := s.ByID(ctx, c.ID)
	if stored.Plan != "month" || stored.SubscriptionID != 3 {
		t.Fatalf("upgrade did not switch to paid pool: plan=%s sub=%d", stored.Plan, stored.SubscriptionID)
	}

	// Active paid user cannot consume free card (must return Covered without burning card).
	freeGuard, err := s.CreateCards(ctx, CardInput{Name: "guard", Count: 1, Kind: "free", Days: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, c.Token, freeGuard[0].Code, "integration"); err != Covered {
		t.Fatalf("active paid redeemed free card: %v", err)
	}
	guardDetail, _ := s.CardByID(ctx, freeGuard[0].ID)
	if guardDetail.BoundCredentialID != nil || guardDetail.RedemptionCount != 0 {
		t.Fatal("Covered free card was burned")
	}

	// Advance past month expiry -> redeem free card -> automatically drops back to free pool 2!
	*now = wantMonthExp.Add(24 * time.Hour)
	rBack, err := s.Redeem(ctx, c.Token, freeGuard[0].Code, "integration")
	if err != nil {
		t.Fatal(err)
	}
	if rBack.Source != "integration" || rBack.GrantedDays != 5 {
		t.Fatalf("unexpected drop-back redemption: %+v", rBack)
	}
	stored, _ = s.ByID(ctx, c.ID)
	if stored.Plan != "free" || stored.SubscriptionID != 2 {
		t.Fatalf("expired paid -> free did not switch to free pool: plan=%s sub=%d", stored.Plan, stored.SubscriptionID)
	}

	// Upgrade to permanent -> switches back to paid pool 3; subsequent paid card returns Covered without burning.
	permCards, err := s.CreateCards(ctx, CardInput{Name: "perm", Count: 1, Kind: "permanent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, c.Token, permCards[0].Code, "web"); err != nil {
		t.Fatal(err)
	}
	stored, _ = s.ByID(ctx, c.ID)
	if !stored.Permanent || stored.ExpiresAt != nil || stored.Plan != "permanent" || stored.SubscriptionID != 3 {
		t.Fatalf("permanent upgrade failed: %+v", stored)
	}
	extraYear, _ := s.CreateCards(ctx, CardInput{Name: "y1", Count: 1, Kind: "year"})
	if _, err := s.Redeem(ctx, c.Token, extraYear[0].Code, "web"); err != Covered {
		t.Fatalf("permanent user redeemed year card: %v", err)
	}
	yearDetail, _ := s.CardByID(ctx, extraYear[0].ID)
	if yearDetail.BoundCredentialID != nil || yearDetail.RedemptionCount != 0 {
		t.Fatal("year card burned on permanent user")
	}
}

func TestFreeWindowNotOpenNoBurnAndTenDayCap(t *testing.T) {
	s, now := setupDualPoolStore(t)
	ctx := context.Background()

	creds, err := s.Issue(ctx, IssueInput{Name: "cap-user", Count: 1, SubscriptionID: 2, Plan: "free"})
	if err != nil {
		t.Fatal(err)
	}
	c := creds[0]

	// First grant 5 days -> remaining = 5d (> 3d window).
	c5, err := s.CreateCards(ctx, CardInput{Name: "f5", Count: 1, Kind: "free", Days: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, c.Token, c5[0].Code, "web"); err != nil {
		t.Fatal(err)
	}

	// Try redeeming another free card while 5d remain -> FreeWindowNotOpen, card NOT burned!
	c10, err := s.CreateCards(ctx, CardInput{Name: "f10", Count: 1, Kind: "free", Days: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, c.Token, c10[0].Code, "web"); err != FreeWindowNotOpen {
		t.Fatalf("expected FreeWindowNotOpen at 5d remaining, got %v", err)
	}
	cardDetail, _ := s.CardByID(ctx, c10[0].ID)
	if cardDetail.BoundCredentialID != nil || cardDetail.RedemptionCount != 0 {
		t.Fatal("rejected card was burned during FreeWindowNotOpen")
	}

	// Advance 2 days -> remaining is exactly 3 days (<= 3d window -> allowed!).
	// 3d remaining + 10d card = 13d -> capped at 10d!
	*now = now.Add(2 * 24 * time.Hour)
	r, err := s.Redeem(ctx, c.Token, c10[0].Code, "web")
	if err != nil {
		t.Fatalf("redemption at exact 3d boundary failed: %v", err)
	}
	if !r.Capped || r.GrantedDays != 10 || r.After == nil || r.After.Sub(*now) != 10*24*time.Hour {
		t.Fatalf("10d cap failed: %+v", r)
	}
	// Idempotent retry preserves Capped and GrantedDays.
	retry, err := s.Redeem(ctx, c.Token, c10[0].Code, "web")
	if err != nil || !retry.AlreadyRedeemed || !retry.Capped || retry.GrantedDays != 10 || !retry.After.Equal(*r.After) {
		t.Fatalf("idempotent retry lost fields: %+v %v", retry, err)
	}
}

func TestGachaPityBadLuckProtectionAndShots(t *testing.T) {
	// 1. Validate statistical & invariant guarantees of default crypto/rand rollFreeGacha.
	for i := 0; i < 400; i++ {
		days, tier, shots := rollFreeGacha(0, 0, false)
		if days < 4 || days > 10 || tier != gachaTierForDays(days) {
			t.Fatalf("first draw out of bounds: days=%d tier=%d", days, tier)
		}
		assertValidShots(t, days, shots)
	}
	for i := 0; i < 400; i++ {
		days, tier, shots := rollFreeGacha(8, 7, false)
		if days < 7 || days > 10 || tier < 4 || tier != gachaTierForDays(days) {
			t.Fatalf("hard pity out of bounds: days=%d tier=%d", days, tier)
		}
		assertValidShots(t, days, shots)
	}
	for i := 0; i < 400; i++ {
		days, tier, shots := rollFreeGacha(3, 2, true)
		if days < 4 || days > 10 || tier < 3 || tier != gachaTierForDays(days) {
			t.Fatalf("bad-luck protection out of bounds: days=%d tier=%d", days, tier)
		}
		assertValidShots(t, days, shots)
	}
	seenZero := false
	for i := 0; i < 1000; i++ {
		days, tier, shots := rollFreeGacha(2, 1, false)
		if days < 0 || days > 10 || tier != gachaTierForDays(days) {
			t.Fatalf("standard draw out of bounds: days=%d tier=%d", days, tier)
		}
		assertValidShots(t, days, shots)
		if days == 0 {
			seenZero = true
		}
	}
	if !seenZero {
		t.Fatal("standard pool never rolled 0 days in 1000 trials")
	}

	// 2. Test full Store.Redeem gacha state machine with deterministic RollFree hook.
	s, now := setupDualPoolStore(t)
	ctx := context.Background()
	creds, err := s.Issue(ctx, IssueInput{Name: "gacha-user", Count: 1, SubscriptionID: 2, Plan: "free"})
	if err != nil {
		t.Fatal(err)
	}
	c := creds[0]

	type rollCall struct {
		drawCount   int
		pityCount   int
		nextMinFour bool
	}
	var calls []rollCall
	script := []struct {
		days  int
		tier  int
		shots []int
	}{
		{4, 3, []int{1, 0, 3}},  // draw 1 (first draw): pity -> 1
		{0, 1, []int{0, 0, 0}},  // draw 2 (0d troll): pity -> 2, nextMinFour -> true
		{5, 3, []int{2, 0, 3}},  // draw 3 (sees nextMinFour=true): pity -> 3, nextMinFour -> false
		{3, 2, []int{1, 0, 2}},  // draw 4: pity -> 4
		{2, 2, []int{1, 0, 1}},  // draw 5: pity -> 5
		{4, 3, []int{2, 0, 2}},  // draw 6: pity -> 6
		{5, 3, []int{2, 0, 3}},  // draw 7: pity -> 7
		{10, 5, []int{2, 0, 8}}, // draw 8 (sees pity=7!): pity resets to 0
	}
	s.RollFree = func(drawCount, pityCount int, nextMinFour bool) (int, int, []int) {
		idx := len(calls)
		calls = append(calls, rollCall{drawCount, pityCount, nextMinFour})
		step := script[idx]
		return step.days, step.tier, step.shots
	}

	cards, err := s.CreateCards(ctx, CardInput{Name: "blindbox", Count: len(script), Kind: "free", Days: 0})
	if err != nil {
		t.Fatal(err)
	}
	for i, card := range cards {
		// Advance time so credential is always expired before each draw.
		*now = now.Add(15 * 24 * time.Hour)
		r, err := s.Redeem(ctx, c.Token, card.Code, "integration")
		if err != nil {
			t.Fatalf("draw %d failed: %v", i+1, err)
		}
		if r.GrantedDays != script[i].days || r.GachaTier != script[i].tier || len(r.GachaShots) != 3 {
			t.Fatalf("draw %d redemption mismatch: %+v", i+1, r)
		}
		for j := 0; j < 3; j++ {
			if r.GachaShots[j] != script[i].shots[j] {
				t.Fatalf("draw %d shots=%v, want %v", i+1, r.GachaShots, script[i].shots)
			}
		}
		// Idempotent retry must return identical persisted shots and not trigger RollFree again.
		again, err := s.Redeem(ctx, c.Token, card.Code, "integration")
		if err != nil || !again.AlreadyRedeemed || again.GachaTier != script[i].tier || len(again.GachaShots) != 3 || again.GachaShots[2] != script[i].shots[2] {
			t.Fatalf("draw %d retry mismatch: %+v %v", i+1, again, err)
		}
	}

	if len(calls) != len(script) {
		t.Fatalf("RollFree called %d times, want %d", len(calls), len(script))
	}
	if calls[0] != (rollCall{0, 0, false}) {
		t.Fatalf("draw 1 input=%+v", calls[0])
	}
	if calls[2] != (rollCall{2, 2, true}) {
		t.Fatalf("draw 3 did not receive nextMinFour=true: %+v", calls[2])
	}
	if calls[3].nextMinFour {
		t.Fatalf("draw 4 did not clear nextMinFour: %+v", calls[3])
	}
	if calls[7] != (rollCall{7, 7, false}) {
		t.Fatalf("draw 8 did not receive pityCount=7: %+v", calls[7])
	}

	finalCred, err := s.ByID(ctx, c.ID)
	if err != nil || finalCred.FreeDrawCount != 8 || finalCred.FreePityCount != 0 || finalCred.FreeNextMinFour {
		t.Fatalf("final gacha counters wrong: %+v %v", finalCred, err)
	}

	// Verify Redemptions list joins and deserializes gacha fields properly.
	history, err := s.Redemptions(ctx, ListFilter{CredentialID: c.ID, Size: 20})
	if err != nil || history.Total != 8 || history.Items[0].GachaTier != 5 || history.Items[0].GrantedDays != 10 || len(history.Items[0].GachaShots) != 3 {
		t.Fatalf("redemption history gacha fields broken: %+v %v", history, err)
	}
}

func assertValidShots(t *testing.T, days int, shots []int) {
	t.Helper()
	if len(shots) != 3 {
		t.Fatalf("shots len=%d, want 3 (days=%d)", len(shots), days)
	}
	sum := 0
	for _, s := range shots {
		if s < 0 {
			t.Fatalf("negative shot in %v (days=%d)", shots, days)
		}
		sum += s
	}
	if sum != days {
		t.Fatalf("shots %v sum=%d, want %d", shots, sum, days)
	}
	if days >= 2 && shots[1] != 0 {
		t.Fatalf("expected suspenseful zero middle shot for days=%d, got %v", days, shots)
	}
}

func TestCheckEligibilityReadOnlyAndPublicStatusPolicyFields(t *testing.T) {
	s, now := setupDualPoolStore(t)
	ctx := context.Background()

	cfg, _ := s.Settings(ctx)
	cfg.FreeMaxCapDays = 12
	cfg.FreeRenewWindowDays = 4
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	// Unknown token -> not_found.
	res, err := s.CheckEligibility(ctx, EligibilityInput{Link: strings.Repeat("a", 64)})
	if err != nil || res.Eligible || res.Reason != string(NotFound) || res.FreeMaxCapDays != 12 || res.FreeRenewWindowDays != 4 {
		t.Fatalf("unknown token eligibility: %+v %v", res, err)
	}

	// Unactivated free user -> eligible with no code.
	creds, _ := s.Issue(ctx, IssueInput{Name: "elig", Count: 1, SubscriptionID: 2, Plan: "free"})
	c := creds[0]
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token})
	if err != nil || !res.Eligible || res.Reason != "ok" || res.RemainingSeconds != 0 {
		t.Fatalf("unactivated free eligibility: %+v %v", res, err)
	}

	// PublicStatus exposes free_max_cap_days and free_renew_window_days.
	ps, err := s.PublicStatus(ctx, c.Token)
	if err != nil || ps.FreeMaxCapDays != 12 || ps.FreeRenewWindowDays != 4 {
		t.Fatalf("PublicStatus free policy fields: %+v %v", ps, err)
	}

	// Grant 6 days -> > 4d window -> free_window_not_open (both without code and with free card),
	// while a paid month card IS eligible!
	c6, _ := s.CreateCards(ctx, CardInput{Name: "f6", Count: 1, Kind: "free", Days: 6})
	cBlind, _ := s.CreateCards(ctx, CardInput{Name: "blind", Count: 1, Kind: "free", Days: 0})
	cMonth, _ := s.CreateCards(ctx, CardInput{Name: "month", Count: 1, Kind: "month"})
	if _, err := s.Redeem(ctx, c.Token, c6[0].Code, "web"); err != nil {
		t.Fatal(err)
	}

	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token})
	if err != nil || res.Eligible || res.Reason != string(FreeWindowNotOpen) || res.RemainingSeconds != 6*86400 {
		t.Fatalf("window closed eligibility (no code): %+v %v", res, err)
	}
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token, Code: cBlind[0].Code})
	if err != nil || res.Eligible || res.Reason != string(FreeWindowNotOpen) || res.CardKind != "free" {
		t.Fatalf("window closed eligibility (free card): %+v %v", res, err)
	}
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token, Code: cMonth[0].Code})
	if err != nil || !res.Eligible || res.Reason != "ok" || res.CardKind != "month" {
		t.Fatalf("paid upgrade eligibility while free window closed: %+v %v", res, err)
	}

	// Already used card -> card_used; nonexistent card -> card_unavailable.
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token, Code: c6[0].Code})
	if err != nil || res.Eligible || res.Reason != string(CardUsed) {
		t.Fatalf("used card eligibility: %+v %v", res, err)
	}
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token, Code: "AAAA-BBBB-CCCC-DDDD"})
	if err != nil || res.Eligible || res.Reason != string(CardUnavailable) {
		t.Fatalf("unknown card eligibility: %+v %v", res, err)
	}

	// Verify blind box card was NOT mutated by CheckEligibility.
	blindDetail, _ := s.CardByID(ctx, cBlind[0].ID)
	if blindDetail.BoundCredentialID != nil || blindDetail.RedemptionCount != 0 {
		t.Fatal("CheckEligibility mutated card")
	}

	// Advance 3 days (3d remaining <= 4d window) -> eligible!
	*now = now.Add(3 * 24 * time.Hour)
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token, Code: cBlind[0].Code})
	if err != nil || !res.Eligible || res.Reason != "ok" {
		t.Fatalf("window open eligibility: %+v %v", res, err)
	}

	// Upgrade to month -> free card returns already_covered.
	if _, err := s.Redeem(ctx, c.Token, cMonth[0].Code, "web"); err != nil {
		t.Fatal(err)
	}
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token, Code: cBlind[0].Code})
	if err != nil || res.Eligible || res.Reason != string(Covered) {
		t.Fatalf("active paid eligibility for free card: %+v %v", res, err)
	}

	// Disabled credential -> inactive.
	disabled := "disabled"
	if _, err := s.UpdateCredential(ctx, c.ID, CredentialPatch{Status: &disabled}); err != nil {
		t.Fatal(err)
	}
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: c.Token})
	if err != nil || res.Eligible || res.Reason != string(Inactive) {
		t.Fatalf("disabled credential eligibility: %+v %v", res, err)
	}

	// Permanent credential -> already_covered with or without card.
	permCreds, _ := s.Issue(ctx, IssueInput{Name: "perm-elig", Count: 1, SubscriptionID: 3})
	permFlag := true
	if _, err := s.UpdateCredential(ctx, permCreds[0].ID, CredentialPatch{Permanent: &permFlag}); err != nil {
		t.Fatal(err)
	}
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: permCreds[0].Token})
	if err != nil || res.Eligible || res.Reason != string(Covered) || !res.Permanent {
		t.Fatalf("permanent eligibility (no code): %+v %v", res, err)
	}
	res, err = s.CheckEligibility(ctx, EligibilityInput{Link: permCreds[0].Token, Code: cBlind[0].Code})
	if err != nil || res.Eligible || res.Reason != string(Covered) {
		t.Fatalf("permanent eligibility (with card): %+v %v", res, err)
	}
}

func TestCycleFreeCardWindowCapAndZeroDayActiveFreePreserve(t *testing.T) {
	s, now := setupDualPoolStore(t)
	ctx := context.Background()

	// Configure FreeDays=7, FreeMaxCapDays=6, FreeRenewWindowDays=3 to verify cycle cap & window.
	cfg, _ := s.Settings(ctx)
	cfg.FreeDays = 7
	cfg.FreeMaxCapDays = 6
	cfg.FreeRenewWindowDays = 3
	cfg.FreeSubscriptionID = 2
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	creds, _ := s.Issue(ctx, IssueInput{Name: "cycle-user", Count: 1, Plan: "free"})
	c := creds[0]

	// Grant 5 days first (remaining = 5d > 3d window, < 7d cycle card).
	f5, _ := s.CreateCards(ctx, CardInput{Name: "f5", Count: 1, Kind: "free", Days: 5})
	if _, err := s.Redeem(ctx, c.Token, f5[0].Code, "web"); err != nil {
		t.Fatal(err)
	}
	cycleCard, err := s.CurrentFreeCard(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Remaining 5d > 3d window and cycle card (7d) > 5d -> FreeWindowNotOpen.
	if _, err := s.Redeem(ctx, c.Token, cycleCard.Code, "web"); err != FreeWindowNotOpen {
		t.Fatalf("cycle card at 5d remaining = %v, want FreeWindowNotOpen", err)
	}
	elig, err := s.CheckEligibility(ctx, EligibilityInput{Link: c.Token, Code: cycleCard.Code})
	if err != nil || elig.Eligible || elig.Reason != string(FreeWindowNotOpen) {
		t.Fatalf("cycle card eligibility = %+v %v", elig, err)
	}

	// Advance 3 days -> 2d remaining <= 3d window -> allowed, capped to FreeMaxCapDays=6.
	*now = now.Add(3 * 24 * time.Hour)
	r, err := s.Redeem(ctx, c.Token, cycleCard.Code, "web")
	if err != nil {
		t.Fatalf("cycle card at 2d remaining failed: %v", err)
	}
	if r.GrantedDays != 6 || !r.Capped || r.After == nil || r.After.Sub(*now) != 6*24*time.Hour {
		t.Fatalf("cycle card cap failed: %+v", r)
	}

	// Advance 4 days -> 2d remaining <= 3d window -> blind-box 0-day roll must preserve existing 2d and set FreeNextMinFour.
	*now = now.Add(4 * 24 * time.Hour)
	beforeZero := now.Add(2 * 24 * time.Hour)
	s.RollFree = func(drawCount, pityCount int, nextMinFour bool) (int, int, []int) {
		return 0, 1, []int{0, 0, 0}
	}
	blind, _ := s.CreateCards(ctx, CardInput{Name: "zero-test", Count: 1, Kind: "free", Days: 0})
	rz, err := s.Redeem(ctx, c.Token, blind[0].Code, "web")
	if err != nil {
		t.Fatalf("0-day blind box on active 2d free user failed: %v", err)
	}
	if rz.GrantedDays != 0 || rz.GachaTier != 1 || rz.After == nil || !rz.After.Equal(beforeZero) {
		t.Fatalf("0-day roll altered existing expiry: %+v", rz)
	}
	afterCred, _ := s.ByID(ctx, c.ID)
	if !afterCred.FreeNextMinFour || afterCred.FreeDrawCount != 1 || afterCred.FreePityCount != 1 {
		t.Fatalf("0-day roll did not set bad-luck flag: %+v", afterCred)
	}

	// Invalid redeem source rejected.
	if _, err := s.Redeem(ctx, c.Token, blind[0].Code, "invalid_source"); err != Invalid {
		t.Fatalf("invalid source accepted: %v", err)
	}
}

func TestVisitStatsMultiDimensionalSuspiciousShare(t *testing.T) {
	t.Run("five_ua_families_in_24h", func(t *testing.T) {
		s, now := testStore(t)
		ctx := context.Background()
		c := issueOne(t, s)

		// 4 families in 24h + 1 family older than 24h -> NOT suspicious.
		*now = now.Add(-25 * time.Hour)
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Loon/3.0", Country: "CN", Result: "allowed"})
		*now = now.Add(25 * time.Hour)
		for _, ua := range []string{"Clash/1.0", "Shadowrocket/2.0", "Surge/5.0", "FlClash/0.8"} {
			_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: ua, Country: "CN", Result: "allowed"})
		}
		stats, err := s.VisitStats(ctx, c.ID)
		if err != nil || stats.SuspiciousShare {
			t.Fatalf("expected false for 4 UA families in 24h, got %+v %v", stats, err)
		}

		// 5th distinct UA family in 24h -> suspicious!
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "sing-box/1.10", Country: "CN", Result: "allowed"})
		stats, err = s.VisitStats(ctx, c.ID)
		if err != nil || !stats.SuspiciousShare {
			t.Fatalf("expected true for 5 UA families in 24h, got %+v %v", stats, err)
		}
	})

	t.Run("twenty_allowed_pulls_in_24h", func(t *testing.T) {
		s, now := testStore(t)
		ctx := context.Background()
		c := issueOne(t, s)

		// 19 allowed/emergency_allowed pulls in 24h + 2 denied + 1 older than 24h -> NOT suspicious.
		*now = now.Add(-25 * time.Hour)
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "CN", Result: "allowed"})
		*now = now.Add(25 * time.Hour)
		for i := 0; i < 18; i++ {
			_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "CN", Result: "allowed"})
		}
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "CN", Result: "emergency_allowed"})
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "US", Result: "country_denied"})
		stats, err := s.VisitStats(ctx, c.ID)
		if err != nil || stats.SuspiciousShare {
			t.Fatalf("expected false for 19 allowed pulls in 24h, got %+v %v", stats, err)
		}

		// 20th allowed pull in 24h -> suspicious!
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "CN", Result: "allowed"})
		stats, err = s.VisitStats(ctx, c.ID)
		if err != nil || !stats.SuspiciousShare {
			t.Fatalf("expected true for 20 allowed pulls in 24h, got %+v %v", stats, err)
		}
	})

	t.Run("cn_city_teleport_within_1h", func(t *testing.T) {
		s, now := testStore(t)
		ctx := context.Background()
		c := issueOne(t, s)

		// Two different CN cities 2 hours apart -> NOT suspicious.
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "CN", CityKey: "CN:BJ", Province: "北京", City: "北京", Result: "allowed"})
		*now = now.Add(2 * time.Hour)
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "CN", CityKey: "CN:SH", Province: "上海", City: "上海", Result: "allowed"})
		// Denied visit in another city 10 min later must NOT trigger teleport.
		*now = now.Add(10 * time.Minute)
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "CN", CityKey: "CN:GZ", Province: "广东", City: "广州", Result: "region_denied"})
		stats, err := s.VisitStats(ctx, c.ID)
		if err != nil || stats.SuspiciousShare {
			t.Fatalf("expected false before 1h teleport, got %+v %v", stats, err)
		}

		// Allowed visit in another CN city 45 min after CN:SH -> suspicious!
		*now = now.Add(35 * time.Minute)
		_ = s.RecordVisit(ctx, Visit{CredentialID: c.ID, UA: "Clash/1.0", Country: "CN", CityKey: "CN:SZ", Province: "广东", City: "深圳", Result: "allowed"})
		stats, err = s.VisitStats(ctx, c.ID)
		if err != nil || !stats.SuspiciousShare {
			t.Fatalf("expected true for CN city teleport <= 1h, got %+v %v", stats, err)
		}
		// Global stats (credentialID == 0) must stay false.
		globalStats, err := s.VisitStats(ctx, 0)
		if err != nil || globalStats.SuspiciousShare {
			t.Fatalf("global stats should not set suspicious_share: %+v %v", globalStats, err)
		}
	})
}
