package distribution

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"gorm.io/gorm"
)

type CardInput struct {
	Name   string     `json:"name"`
	Batch  string     `json:"batch"`
	Count  int        `json:"count"`
	Kind   string     `json:"kind"`
	Days   int        `json:"days"`
	EndsAt *time.Time `json:"ends_at"`
}

func isValidCardKind(kind string) bool {
	switch kind {
	case "free", "month", "quarter", "year", "permanent":
		return true
	default:
		return false
	}
}

// 80 random bits, displayed as four groups. Link tokens keep their separate,
// longer generator. Exclude I/O to make manual transcription less ambiguous.
func randomCardCode() (string, error) {
	var data [10]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	code := base32.NewEncoding("23456789ABCDEFGHJKLMNPQRSTUVWXYZ").WithPadding(base32.NoPadding).EncodeToString(data[:])
	return code[:4] + "-" + code[4:8] + "-" + code[8:12] + "-" + code[12:], nil
}

func normalizeCardCode(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	compact := strings.NewReplacer("-", "", " ", "", "\t", "", "\r", "", "\n", "").Replace(code)
	if len(compact) == 16 {
		return compact
	}
	// Existing 64-character codes retain their original lookup semantics.
	return code
}

func (s *Store) CreateCards(ctx context.Context, in CardInput) ([]Card, error) {
	if in.Count < 1 || in.Count > 100 || len(in.Name) > 80 || strings.TrimSpace(in.Name) == "" || len(in.Batch) > 100 {
		return nil, Invalid
	}
	if !isValidCardKind(in.Kind) {
		return nil, Invalid
	}
	if in.Kind == "free" {
		if in.Days < 0 || in.Days > 10 {
			return nil, Invalid
		}
	} else if in.Days != 0 {
		return nil, Invalid
	}
	if in.EndsAt != nil && !in.EndsAt.After(s.Now()) {
		return nil, Invalid
	}
	var rows []Card
	err := s.transaction(ctx, func(tx *gorm.DB) error {
		rows = nil
		if in.Batch != "" {
			if err := tx.Unscoped().Where("batch = ?", in.Batch).Order("id").Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) > 0 {
				for _, row := range rows {
					if row.DeletedAt.Valid || row.Kind != in.Kind || row.Days != in.Days {
						return Conflict
					}
				}
				if len(rows) != in.Count || rows[0].Kind != in.Kind {
					return Conflict
				}
				return nil
			}
		}
		if in.Batch == "" {
			v, err := randomSecret()
			if err != nil {
				return err
			}
			in.Batch = v[:16]
		}
		for i := 0; i < in.Count; i++ {
			code, err := randomCardCode()
			if err != nil {
				return err
			}
			secret, err := s.seal(code)
			if err != nil {
				return err
			}
			name := in.Name
			if in.Count > 1 {
				name = fmt.Sprintf("%s-%03d", in.Name, i+1)
			}
			row := Card{Name: name, Batch: in.Batch, Kind: in.Kind, Cycle: "", Days: in.Days, Secret: secret, CodeHash: digest(normalizeCardCode(code)), Enabled: true, StartsAt: s.Now(), EndsAt: in.EndsAt, CreatedAt: s.Now()}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].Code, err = s.open(rows[i].Secret)
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// CurrentFreeCard is an idempotent, on-demand rotation API for both the admin UI
// and external delivery systems. A disabled code is not silently replaced.
func (s *Store) CurrentFreeCard(ctx context.Context) (Card, error) {
	return s.currentFreeCard(ctx, false)
}

// ReissueFreeCard explicitly replaces a deleted current-cycle code. Repeated
// calls return the live code; disabled codes are never replaced or re-enabled.
func (s *Store) ReissueFreeCard(ctx context.Context) (Card, error) {
	return s.currentFreeCard(ctx, true)
}

func (s *Store) currentFreeCard(ctx context.Context, reissue bool) (Card, error) {
	var card Card
	err := s.transaction(ctx, func(tx *gorm.DB) error {
		card = Card{}
		var cfg Settings
		if err := tx.First(&cfg, 1).Error; err != nil {
			return err
		}
		now := s.Now().UTC()
		if now.Before(cfg.CycleAnchor) {
			return Invalid
		}
		period := time.Duration(cfg.CycleDays) * 24 * time.Hour
		start := cfg.CycleAnchor.Add((now.Sub(cfg.CycleAnchor) / period) * period)
		end := start.Add(period)
		cycle := fmt.Sprintf("free:%d", start.Unix())
		err := tx.Unscoped().Where("cycle = ?", cycle).Order("id DESC").First(&card).Error
		if err == nil {
			if !card.DeletedAt.Valid {
				return nil
			}
			if !reissue {
				return CardDeleted
			}
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		code, err := randomCardCode()
		if err != nil {
			return err
		}
		secret, err := s.seal(code)
		if err != nil {
			return err
		}
		card = Card{Name: start.Format("2006-01-02") + " 免费续期", Batch: cycle, Kind: "free", Cycle: cycle, Days: cfg.FreeDays, Secret: secret, CodeHash: digest(normalizeCardCode(code)), Enabled: true, StartsAt: start, EndsAt: &end, CreatedAt: now}
		return tx.Create(&card).Error
	})
	if err == nil {
		card.Code, err = s.open(card.Secret)
	}
	return card, err
}
func (s *Store) SetCardEnabled(ctx context.Context, id uint, enabled bool) error {
	return s.UpdateCard(ctx, id, CardPatch{Enabled: &enabled})
}

// RawMessage distinguishes omitted deadline (unchanged) from null (clear).
type CardPatch struct {
	Name    *string         `json:"name"`
	Kind    *string         `json:"kind"`
	EndsAt  json.RawMessage `json:"ends_at"`
	Enabled *bool           `json:"enabled"`
}

func (s *Store) UpdateCard(ctx context.Context, id uint, in CardPatch) error {
	if id == 0 || (in.Name == nil && in.Kind == nil && len(in.EndsAt) == 0 && in.Enabled == nil) {
		return Invalid
	}
	return s.transaction(ctx, func(tx *gorm.DB) error {
		var card Card
		if err := tx.First(&card, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return NotFound
			}
			return err
		}
		if in.Name != nil {
			name := strings.TrimSpace(*in.Name)
			if name == "" || len(name) > 100 {
				return Invalid
			}
			card.Name = name
		}
		if in.Kind != nil && *in.Kind != card.Kind {
			if card.Cycle != "" || card.RedemptionCount > 0 || card.BoundCredentialID != nil {
				return CardLocked
			}
			if !isValidCardKind(*in.Kind) {
				return Invalid
			}
			if card.Kind == "free" && *in.Kind != "free" {
				card.Days = 0
			}
			card.Kind = *in.Kind
		}
		if len(in.EndsAt) > 0 {
			var end *time.Time
			if err := json.Unmarshal(in.EndsAt, &end); err != nil {
				return Invalid
			}
			same := (end == nil && card.EndsAt == nil) || (end != nil && card.EndsAt != nil && end.Equal(*card.EndsAt))
			if !same {
				if card.Cycle != "" {
					return CardLocked
				}
				if end != nil && !end.After(s.Now()) {
					return Invalid
				}
				card.EndsAt = end
			}
		}
		if in.Enabled != nil {
			card.Enabled = *in.Enabled
		}
		return tx.Save(&card).Error
	})
}

// Keep tombstones and redemption history, and invalidate the code immediately.
// The transaction serializes deletion with redemption and supports atomic batches.
func (s *Store) DeleteCards(ctx context.Context, ids []uint) error {
	if len(ids) < 1 || len(ids) > 100 {
		return Invalid
	}
	seen := make(map[uint]bool, len(ids))
	for _, id := range ids {
		if id == 0 || seen[id] {
			return Invalid
		}
		seen[id] = true
	}
	return s.transaction(ctx, func(tx *gorm.DB) error {
		var count int64
		if err := tx.Unscoped().Model(&Card{}).Where("id IN ?", ids).Count(&count).Error; err != nil {
			return err
		}
		if count != int64(len(ids)) {
			return NotFound
		}
		// Explicit timestamp uses the store clock and makes retries harmless.
		return tx.Model(&Card{}).Where("id IN ?", ids).Updates(map[string]any{"enabled": false, "deleted_at": s.Now()}).Error
	})
}

// Calendar months clamp month-end dates instead of overflowing into the next
// month (e.g. Jan 31 + 3 months is Apr 30, not May 1).
func addMonths(t time.Time, months int) time.Time {
	base := time.Date(t.Year(), t.Month()+time.Month(months), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	last := base.AddDate(0, 1, -1).Day()
	day := t.Day()
	if day > last {
		day = last
	}
	return base.AddDate(0, 0, day-1)
}

type gachaOutcome struct {
	days   int
	weight int
}

var (
	gachaFirstDrawPool = []gachaOutcome{
		{4, 30}, {5, 30}, {6, 20}, {7, 10}, {8, 3}, {9, 2}, {10, 5},
	}
	gachaHardPityPool = []gachaOutcome{
		{7, 45}, {8, 25}, {9, 20}, {10, 10},
	}
	gachaBadLuckPool = []gachaOutcome{
		{4, 28}, {5, 27}, {6, 19}, {7, 10}, {8, 6}, {9, 5}, {10, 5},
	}
	gachaStandardPool = []gachaOutcome{
		{0, 5},
		{1, 6}, {2, 11}, {3, 15},
		{4, 18}, {5, 17}, {6, 12},
		{7, 6}, {8, 4}, {9, 3},
		{10, 3},
	}
)

func cryptoRandInt(max int) int {
	if max <= 1 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return 0
	}
	return int(n.Int64())
}

func gachaTierForDays(days int) int {
	switch {
	case days <= 0:
		return 1
	case days <= 3:
		return 2
	case days <= 6:
		return 3
	case days <= 9:
		return 4
	default:
		return 5
	}
}

func buildGachaShots(days int) []int {
	if days <= 0 {
		return []int{0, 0, 0}
	}
	if days == 1 {
		return []int{0, 0, 1}
	}
	maxFirst := days / 2
	if maxFirst > 3 {
		maxFirst = 3
	}
	first := 1 + cryptoRandInt(maxFirst)
	return []int{first, 0, days - first}
}

func selectGachaPool(drawCount, pityCount int, nextMinFour bool) []gachaOutcome {
	switch {
	case drawCount == 0:
		return gachaFirstDrawPool
	case pityCount >= 7:
		return gachaHardPityPool
	case nextMinFour:
		return gachaBadLuckPool
	default:
		return gachaStandardPool
	}
}

func rollFreeGacha(drawCount, pityCount int, nextMinFour bool) (days, tier int, shots []int) {
	pool := selectGachaPool(drawCount, pityCount, nextMinFour)
	roll := cryptoRandInt(100)
	acc := 0
	days = pool[len(pool)-1].days
	for _, item := range pool {
		acc += item.weight
		if roll < acc {
			days = item.days
			break
		}
	}
	return days, gachaTierForDays(days), buildGachaShots(days)
}

func freePolicyBounds(cfg Settings) (capDays, winDays int) {
	capDays = cfg.FreeMaxCapDays
	if capDays <= 0 {
		capDays = 10
	}
	winDays = cfg.FreeRenewWindowDays
	if winDays <= 0 {
		winDays = 3
	}
	return capDays, winDays
}

func (s *Store) Redeem(ctx context.Context, token, code, source string) (Redemption, error) {
	var out Redemption
	if len(code) > 128 {
		return out, CardUnavailable
	}
	code = normalizeCardCode(code)
	if source != "web" && source != "api" && source != "integration" {
		return out, Invalid
	}
	err := s.transaction(ctx, func(tx *gorm.DB) error {
		out = Redemption{}
		c, err := credentialByToken(tx, token)
		if err != nil {
			return err
		}
		if c.Status != "enabled" {
			return Inactive
		}
		wasUnactivated := c.ActivatedAt == nil
		var card Card
		if err := tx.Where("code_hash = ?", digest(code)).First(&card).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return CardUnavailable
			}
			return err
		}
		benefit := fmt.Sprintf("card:%d", card.ID)
		if card.Kind == "free" && card.Cycle != "" {
			benefit = card.Cycle
		}
		err = tx.Where("credential_id = ? AND benefit_key = ?", c.ID, benefit).First(&out).Error
		if err == nil {
			out.AlreadyRedeemed = true
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		now := s.Now().UTC()
		if !card.Enabled || now.Before(card.StartsAt) || (card.EndsAt != nil && !now.Before(*card.EndsAt)) {
			return CardUnavailable
		}
		if card.BoundCredentialID != nil && *card.BoundCredentialID != c.ID {
			return CardUsed
		}
		if c.Permanent {
			return Covered
		}
		var cfg Settings
		if err := tx.First(&cfg, 1).Error; err != nil {
			return err
		}
		capDays, winDays := freePolicyBounds(cfg)
		before := c.ExpiresAt
		var after time.Time
		var grantedDays int
		var gachaTier int
		var gachaShots []int
		var capped bool
		switch card.Kind {
		case "free":
			if !wasUnactivated && c.Plan != "free" && before != nil && before.After(now) {
				return Covered
			}
			if card.Cycle != "" {
				if !wasUnactivated && before != nil && before.After(now) && before.Sub(now) > time.Duration(winDays)*24*time.Hour {
					if !now.Add(time.Duration(card.Days) * 24 * time.Hour).After(*before) {
						return Covered
					}
					return FreeWindowNotOpen
				}
				days := card.Days
				if days > capDays {
					days = capDays
					capped = true
				}
				after = now.Add(time.Duration(days) * 24 * time.Hour)
				if !wasUnactivated && before != nil && !after.After(*before) {
					return Covered
				}
				grantedDays = days
			} else {
				if !wasUnactivated && before != nil && before.After(now) && before.Sub(now) > time.Duration(winDays)*24*time.Hour {
					return FreeWindowNotOpen
				}
				if card.Days > 0 {
					grantedDays = card.Days
				} else {
					roll := s.RollFree
					if roll == nil {
						roll = rollFreeGacha
					}
					grantedDays, gachaTier, gachaShots = roll(c.FreeDrawCount, c.FreePityCount, c.FreeNextMinFour)
					if grantedDays < 0 {
						grantedDays = 0
					}
					if gachaTier == 0 {
						gachaTier = gachaTierForDays(grantedDays)
					}
					c.FreeDrawCount++
					if grantedDays >= 7 {
						c.FreePityCount = 0
					} else {
						c.FreePityCount++
					}
					c.FreeNextMinFour = grantedDays == 0
				}
				base := now
				if !wasUnactivated && before != nil && before.After(now) {
					base = *before
				}
				capTime := now.Add(time.Duration(capDays) * 24 * time.Hour)
				after = base.Add(time.Duration(grantedDays) * 24 * time.Hour)
				if after.After(capTime) {
					after = capTime
					capped = true
				}
				card.BoundCredentialID = &c.ID
			}
			c.Plan = "free"
			c.Permanent = false
			c.ExpiresAt = &after
			if cfg.FreeSubscriptionID > 0 {
				c.SubscriptionID = cfg.FreeSubscriptionID
			}
		case "month", "quarter", "year", "permanent":
			base := now
			if !wasUnactivated && before != nil && before.After(now) {
				base = *before
			}
			switch card.Kind {
			case "month":
				after = addMonths(base, 1)
			case "quarter":
				after = addMonths(base, 3)
			case "year":
				after = addMonths(base, 12)
			case "permanent":
				c.Permanent = true
			}
			if c.Permanent {
				c.ExpiresAt = nil
			} else {
				c.ExpiresAt = &after
			}
			c.Plan = card.Kind
			if cfg.PaidSubscriptionID > 0 {
				c.SubscriptionID = cfg.PaidSubscriptionID
			}
			card.BoundCredentialID = &c.ID
		default:
			return CardUnavailable
		}
		if c.ActivatedAt == nil {
			c.ActivatedAt = &now
		}
		if err := tx.Save(&c).Error; err != nil {
			return err
		}
		card.RedemptionCount++
		if err := tx.Save(&card).Error; err != nil {
			return err
		}
		out = Redemption{
			CredentialID: c.ID,
			BenefitKey:   benefit,
			CardID:       card.ID,
			Kind:         card.Kind,
			Before:       before,
			After:        c.ExpiresAt,
			Permanent:    c.Permanent,
			GrantedDays:  grantedDays,
			GachaTier:    gachaTier,
			GachaShots:   gachaShots,
			Capped:       capped,
			Source:       source,
			CreatedAt:    now,
		}
		return tx.Create(&out).Error
	})
	return out, err
}

type EligibilityInput struct {
	Link string `json:"link"`
	Code string `json:"code"`
}

type EligibilityResult struct {
	Eligible            bool       `json:"eligible"`
	Reason              string     `json:"reason"`
	Plan                string     `json:"plan,omitempty"`
	Status              string     `json:"status,omitempty"`
	Permanent           bool       `json:"permanent"`
	ActivatedAt         *time.Time `json:"activated_at,omitempty"`
	ExpiresAt           *time.Time `json:"expires_at,omitempty"`
	RemainingSeconds    int64      `json:"remaining_seconds"`
	FreeMaxCapDays      int        `json:"free_max_cap_days"`
	FreeRenewWindowDays int        `json:"free_renew_window_days"`
	CardKind            string     `json:"card_kind,omitempty"`
}

// CheckEligibility performs a strictly read-only preflight check before drawing
// or redeeming so external gacha portals and UI flows never burn cards.
func (s *Store) CheckEligibility(ctx context.Context, in EligibilityInput) (EligibilityResult, error) {
	tx := s.DB.WithContext(ctx)
	var cfg Settings
	if err := tx.First(&cfg, 1).Error; err != nil {
		return EligibilityResult{}, err
	}
	capDays, winDays := freePolicyBounds(cfg)
	res := EligibilityResult{
		FreeMaxCapDays:      capDays,
		FreeRenewWindowDays: winDays,
	}
	c, err := credentialByToken(tx, in.Link)
	if err != nil {
		if errors.Is(err, NotFound) {
			res.Reason = string(NotFound)
			return res, nil
		}
		return EligibilityResult{}, err
	}
	now := s.Now().UTC()
	res.Plan = c.Plan
	res.Status = c.Status
	res.Permanent = c.Permanent
	res.ActivatedAt = c.ActivatedAt
	res.ExpiresAt = c.ExpiresAt
	wasUnactivated := c.ActivatedAt == nil
	if !wasUnactivated && c.ExpiresAt != nil && c.ExpiresAt.After(now) {
		res.RemainingSeconds = int64(c.ExpiresAt.Sub(now) / time.Second)
	}
	if c.Status != "enabled" {
		res.Reason = string(Inactive)
		return res, nil
	}
	rawCode := strings.TrimSpace(in.Code)
	if rawCode == "" {
		if c.Permanent {
			res.Reason = string(Covered)
			return res, nil
		}
		if !wasUnactivated && c.Plan != "free" && c.ExpiresAt != nil && c.ExpiresAt.After(now) {
			res.Reason = string(Covered)
			return res, nil
		}
		if !wasUnactivated && c.ExpiresAt != nil && c.ExpiresAt.After(now) && c.ExpiresAt.Sub(now) > time.Duration(winDays)*24*time.Hour {
			res.Reason = string(FreeWindowNotOpen)
			return res, nil
		}
		res.Eligible = true
		res.Reason = "ok"
		return res, nil
	}
	if len(in.Code) > 128 {
		res.Reason = string(CardUnavailable)
		return res, nil
	}
	code := normalizeCardCode(in.Code)
	var card Card
	if err := tx.Where("code_hash = ?", digest(code)).First(&card).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			res.Reason = string(CardUnavailable)
			return res, nil
		}
		return EligibilityResult{}, err
	}
	res.CardKind = card.Kind
	if !card.Enabled || now.Before(card.StartsAt) || (card.EndsAt != nil && !now.Before(*card.EndsAt)) {
		res.Reason = string(CardUnavailable)
		return res, nil
	}
	if card.BoundCredentialID != nil && *card.BoundCredentialID != c.ID {
		res.Reason = string(CardUsed)
		return res, nil
	}
	benefit := fmt.Sprintf("card:%d", card.ID)
	if card.Kind == "free" && card.Cycle != "" {
		benefit = card.Cycle
	}
	var existing Redemption
	if err := tx.Where("credential_id = ? AND benefit_key = ?", c.ID, benefit).First(&existing).Error; err == nil {
		res.Reason = string(CardUsed)
		return res, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return EligibilityResult{}, err
	}
	if c.Permanent {
		res.Reason = string(Covered)
		return res, nil
	}
	switch card.Kind {
	case "free":
		if !wasUnactivated && c.Plan != "free" && c.ExpiresAt != nil && c.ExpiresAt.After(now) {
			res.Reason = string(Covered)
			return res, nil
		}
		if card.Cycle != "" {
			if !wasUnactivated && c.ExpiresAt != nil && c.ExpiresAt.After(now) && c.ExpiresAt.Sub(now) > time.Duration(winDays)*24*time.Hour {
				if !now.Add(time.Duration(card.Days) * 24 * time.Hour).After(*c.ExpiresAt) {
					res.Reason = string(Covered)
					return res, nil
				}
				res.Reason = string(FreeWindowNotOpen)
				return res, nil
			}
			days := card.Days
			if days > capDays {
				days = capDays
			}
			after := now.Add(time.Duration(days) * 24 * time.Hour)
			if !wasUnactivated && c.ExpiresAt != nil && !after.After(*c.ExpiresAt) {
				res.Reason = string(Covered)
				return res, nil
			}
		} else {
			if !wasUnactivated && c.ExpiresAt != nil && c.ExpiresAt.After(now) && c.ExpiresAt.Sub(now) > time.Duration(winDays)*24*time.Hour {
				res.Reason = string(FreeWindowNotOpen)
				return res, nil
			}
		}
	case "month", "quarter", "year", "permanent":
		// Eligible for active, expired, or unactivated non-permanent credentials.
	default:
		res.Reason = string(CardUnavailable)
		return res, nil
	}
	res.Eligible = true
	res.Reason = "ok"
	return res, nil
}
