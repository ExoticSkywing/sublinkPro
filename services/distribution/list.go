package distribution

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"sublink/services/geoip"
	"sublink/utils"

	"gorm.io/gorm"
)

type CardDetail struct {
	Card
	Deleted bool `json:"deleted"`
}

var searchableCardCode = regexp.MustCompile(`^(?:[23456789abcdefghjklmnpqrstuvwxyz]{16}|[0-9a-f]{64})$`)

// Authenticated audit lookup includes deleted cards, but never returns their code.
func (s *Store) CardByID(ctx context.Context, id uint) (CardDetail, error) {
	var out CardDetail
	if id == 0 {
		return out, Invalid
	}
	if err := s.DB.WithContext(ctx).Unscoped().First(&out.Card, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return out, NotFound
		}
		return out, err
	}
	out.Deleted = out.DeletedAt.Valid
	if !out.Deleted {
		var err error
		out.Code, err = s.open(out.Secret)
		return out, err
	}
	return out, nil
}

func (s *Store) ByID(ctx context.Context, id uint) (Credential, error) {
	var c Credential
	if err := s.DB.WithContext(ctx).First(&c, id).Error; err != nil {
		return c, NotFound
	}
	var err error
	if c.Status != "revoked" {
		c.Token, err = s.open(c.Secret)
		if err != nil {
			return c, err
		}
	}
	err = s.DB.WithContext(ctx).Where("credential_id = ?", id).Order("id").Find(&c.Regions).Error
	return c, err
}

type ListFilter struct {
	Page         int    `json:"page"`
	Size         int    `json:"size"`
	Keyword      string `json:"keyword"`
	Status       string `json:"status"`
	CredentialID uint   `json:"credential_id"`
}
type Page[T any] struct {
	Items []T   `json:"items"`
	Total int64 `json:"total"`
}

func (f ListFilter) bounds() (int, int) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.Size < 1 {
		f.Size = 20
	}
	if f.Size > 100 {
		f.Size = 100
	}
	return (f.Page - 1) * f.Size, f.Size
}
func (s *Store) Credentials(ctx context.Context, f ListFilter) (Page[Credential], error) {
	out := Page[Credential]{Items: []Credential{}}
	q := s.DB.WithContext(ctx).Model(&Credential{})
	keyword := strings.TrimSpace(f.Keyword)
	if len(keyword) > 2048 {
		return out, Invalid
	}
	if keyword != "" {
		if token, err := ParseToken(keyword); err == nil {
			// Use the indexed digest, never decrypt/scan tokens or mix an exact
			// credential lookup with fuzzy names that could match another user.
			q = q.Where("token_hash = ?", digest(token))
		} else if strings.Contains(keyword, "://") || strings.HasPrefix(keyword, "/d/") {
			// Incomplete/invalid links must not match similarly named records.
			q = q.Where("1 = 0")
		} else {
			q = q.Where("name LIKE ? OR batch LIKE ?", "%"+keyword+"%", "%"+keyword+"%")
		}
	}
	switch f.Status {
	case "":
		q = q.Where("status <> ?", "revoked")
	case "enabled", "disabled", "revoked":
		q = q.Where("status = ?", f.Status)
	default:
		return out, Invalid
	}
	if err := q.Count(&out.Total).Error; err != nil {
		return out, err
	}
	offset, size := f.bounds()
	if err := q.Order("id DESC").Offset(offset).Limit(size).Find(&out.Items).Error; err != nil {
		return out, err
	}
	for i := range out.Items {
		var err error
		if out.Items[i].Status != "revoked" {
			out.Items[i].Token, err = s.open(out.Items[i].Secret)
			if err != nil {
				return out, err
			}
		}
		if err := s.DB.WithContext(ctx).Where("credential_id = ?", out.Items[i].ID).Order("id").Find(&out.Items[i].Regions).Error; err != nil {
			return out, err
		}
	}
	return out, nil
}
func (s *Store) Cards(ctx context.Context, f ListFilter) (Page[Card], error) {
	out := Page[Card]{Items: []Card{}}
	q := s.DB.WithContext(ctx).Model(&Card{})
	if f.Status == "enabled" || f.Status == "disabled" {
		q = q.Where("enabled = ?", f.Status == "enabled")
	} else if f.Status != "" {
		return out, Invalid
	}
	keyword := strings.TrimSpace(f.Keyword)
	if len(keyword) > 2048 {
		return out, Invalid
	}
	if keyword != "" {
		code := normalizeCardCode(keyword)
		if searchableCardCode.MatchString(code) {
			// Reuse redemption normalization and the indexed hash. Never decrypt
			// all cards or mix a precise code lookup with fuzzy name matches.
			q = q.Where("code_hash = ?", digest(code))
		} else {
			q = q.Where("name LIKE ? OR batch LIKE ?", "%"+keyword+"%", "%"+keyword+"%")
		}
	}
	if err := q.Count(&out.Total).Error; err != nil {
		return out, err
	}
	offset, size := f.bounds()
	if err := q.Order("id DESC").Offset(offset).Limit(size).Find(&out.Items).Error; err != nil {
		return out, err
	}
	for i := range out.Items {
		var err error
		out.Items[i].Code, err = s.open(out.Items[i].Secret)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

type RedemptionSummary struct {
	Redemption
	CredentialName    string `json:"credential_name"`
	CredentialDeleted bool   `json:"credential_deleted"`
	CardName          string `json:"card_name"`
	CardDeleted       bool   `json:"card_deleted"`
}

func (s *Store) Redemptions(ctx context.Context, f ListFilter) (Page[RedemptionSummary], error) {
	out := Page[RedemptionSummary]{Items: []RedemptionSummary{}}
	q := s.DB.WithContext(ctx).Model(&Redemption{})
	if f.CredentialID > 0 {
		q = q.Where("credential_id = ?", f.CredentialID)
	}
	if err := q.Count(&out.Total).Error; err != nil {
		return out, err
	}
	offset, size := f.bounds()
	// Only names are joined, never credentials or codes. Keep deleted card names
	// for history; LEFT JOIN also retains records whose related row is missing.
	err := q.Select("distribution_redemptions.*, COALESCE(dc.name, '') AS credential_name, (dc.status = 'revoked') AS credential_deleted, COALESCE(card.name, '') AS card_name, (card.deleted_at IS NOT NULL) AS card_deleted").
		Joins("LEFT JOIN distribution_credentials dc ON dc.id = distribution_redemptions.credential_id").
		Joins("LEFT JOIN distribution_cards card ON card.id = distribution_redemptions.card_id").
		Order("distribution_redemptions.id DESC").Offset(offset).Limit(size).Find(&out.Items).Error
	return out, err
}
func (s *Store) Requests(ctx context.Context, f ListFilter) (Page[RegionRequest], error) {
	out := Page[RegionRequest]{Items: []RegionRequest{}}
	q := s.DB.WithContext(ctx).Model(&RegionRequest{})
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.CredentialID > 0 {
		q = q.Where("credential_id = ?", f.CredentialID)
	}
	if err := q.Count(&out.Total).Error; err != nil {
		return out, err
	}
	offset, size := f.bounds()
	err := q.Order("id DESC").Offset(offset).Limit(size).Find(&out.Items).Error
	return out, err
}

type VisitSummary struct {
	Visit
	CredentialName    string `json:"credential_name"`
	CredentialDeleted bool   `json:"credential_deleted"`
	Client            string `json:"client"`
	ISP               string `json:"isp"`
	Location          string `json:"location"`
}

type StatItem struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

type VisitStats struct {
	TotalVisits     int64            `json:"total_visits"`
	AllowedVisits   int64            `json:"allowed_visits"`
	DeniedVisits    int64            `json:"denied_visits"`
	DomesticVisits  int64            `json:"domestic_visits"`
	DomesticIPs     int64            `json:"domestic_ips"`
	DomesticRegions int64            `json:"domestic_regions"`
	UniqueHWIDs     int64            `json:"unique_hwids"`
	SuspiciousShare bool             `json:"suspicious_share"`
	Regions         []StatItem       `json:"regions"`
	Isps            map[string]int64 `json:"isps"`
	Results         map[string]int64 `json:"results"`
	Clients         []StatItem       `json:"clients"`
	HWIDs           []StatItem       `json:"hwids"`
}

func (s *Store) Visits(ctx context.Context, f ListFilter) (Page[VisitSummary], error) {
	out := Page[VisitSummary]{Items: []VisitSummary{}}
	q := s.DB.WithContext(ctx).Model(&Visit{}).
		Joins("LEFT JOIN distribution_credentials dc ON dc.id = distribution_visits.credential_id")
	if f.CredentialID > 0 {
		q = q.Where("distribution_visits.credential_id = ?", f.CredentialID)
	}
	if f.Status != "" {
		q = q.Where("distribution_visits.result = ?", f.Status)
	}
	keyword := strings.TrimSpace(f.Keyword)
	if keyword != "" {
		like := "%" + keyword + "%"
		q = q.Where("distribution_visits.ip LIKE ? OR distribution_visits.ua LIKE ? OR distribution_visits.province LIKE ? OR distribution_visits.city LIKE ? OR distribution_visits.hwid LIKE ? OR dc.name LIKE ?", like, like, like, like, like, like)
	}
	if err := q.Count(&out.Total).Error; err != nil {
		return out, err
	}
	offset, size := f.bounds()
	err := q.Select("distribution_visits.*, COALESCE(dc.name, '') AS credential_name, (dc.status = 'revoked') AS credential_deleted").
		Order("distribution_visits.id DESC").Offset(offset).Limit(size).Find(&out.Items).Error
	if err != nil {
		return out, err
	}
	for i := range out.Items {
		out.Items[i].Client = utils.ParseClientFromUA(out.Items[i].UA)
		loc, _ := geoip.GetLocation(out.Items[i].IP)
		out.Items[i].Location = loc
		if strings.Contains(loc, "电信") {
			out.Items[i].ISP = "telecom"
		} else if strings.Contains(loc, "移动") {
			out.Items[i].ISP = "mobile"
		} else if strings.Contains(loc, "联通") {
			out.Items[i].ISP = "unicom"
		}
	}
	return out, nil
}

func (s *Store) VisitStats(ctx context.Context, credentialID uint) (VisitStats, error) {
	stats := VisitStats{
		Isps:    make(map[string]int64),
		Results: make(map[string]int64),
		Regions: []StatItem{},
		Clients: []StatItem{},
		HWIDs:   []StatItem{},
	}
	q := s.DB.WithContext(ctx).Model(&Visit{})
	if credentialID > 0 {
		q = q.Where("credential_id = ?", credentialID)
	}
	var visits []Visit
	if err := q.Order("id DESC").Limit(2000).Find(&visits).Error; err != nil {
		return stats, err
	}

	stats.TotalVisits = int64(len(visits))
	regionIPs := make(map[string]map[string]struct{})
	clientCounts := make(map[string]int64)
	domesticIPs := make(map[string]struct{})
	ipISPMap := make(map[string]string)

	hwidCounts := make(map[string]int64)
	since24h := s.Now().UTC().Add(-24 * time.Hour)
	recentClients := make(map[string]struct{})
	var recentAllowedCount int
	var recentAllowedCN []Visit
	for _, v := range visits {
		stats.Results[v.Result]++
		if v.HWID != "" {
			hwidCounts[v.HWID]++
		}
		isAllowed := v.Result == "allowed" || v.Result == "emergency_allowed"
		if isAllowed {
			stats.AllowedVisits++
		} else {
			stats.DeniedVisits++
		}

		client := utils.ParseClientFromUA(v.UA)
		clientCounts[client]++

		if !v.CreatedAt.Before(since24h) {
			if strings.TrimSpace(v.UA) != "" {
				recentClients[client] = struct{}{}
			}
			if isAllowed {
				recentAllowedCount++
			}
			if v.Result == "allowed" && v.Country == "CN" && v.CityKey != "" {
				recentAllowedCN = append(recentAllowedCN, v)
			}
		}

		if v.Country == "CN" {
			stats.DomesticVisits++
			domesticIPs[v.IP] = struct{}{}

			cleanProv := strings.TrimRight(v.Province, "特别行政区壮族回族维吾尔自治区省市")
			cleanCity := strings.TrimRight(v.City, "市")
			reg := cleanProv
			if cleanCity != "" && cleanCity != cleanProv {
				reg = cleanProv + cleanCity
			} else if cleanCity != "" {
				reg = cleanCity
			}
			if reg == "" {
				reg = "其他"
			}

			if _, ok := regionIPs[reg]; !ok {
				regionIPs[reg] = make(map[string]struct{})
			}
			regionIPs[reg][v.IP] = struct{}{}

			if _, resolved := ipISPMap[v.IP]; !resolved {
				loc, _ := geoip.GetLocation(v.IP)
				isp := "other"
				if strings.Contains(loc, "电信") {
					isp = "telecom"
				} else if strings.Contains(loc, "移动") {
					isp = "mobile"
				} else if strings.Contains(loc, "联通") {
					isp = "unicom"
				}
				ipISPMap[v.IP] = isp
			}
		}
	}

	stats.DomesticIPs = int64(len(domesticIPs))

	for ip := range domesticIPs {
		isp := ipISPMap[ip]
		stats.Isps[isp]++
	}

	for reg, ips := range regionIPs {
		stats.Regions = append(stats.Regions, StatItem{Name: reg, Count: int64(len(ips))})
	}
	sort.Slice(stats.Regions, func(i, j int) bool {
		return stats.Regions[i].Count > stats.Regions[j].Count
	})
	stats.DomesticRegions = int64(len(stats.Regions))

	for cl, cnt := range clientCounts {
		stats.Clients = append(stats.Clients, StatItem{Name: cl, Count: cnt})
	}
	sort.Slice(stats.Clients, func(i, j int) bool {
		return stats.Clients[i].Count > stats.Clients[j].Count
	})

	stats.UniqueHWIDs = int64(len(hwidCounts))
	for h, cnt := range hwidCounts {
		stats.HWIDs = append(stats.HWIDs, StatItem{Name: h, Count: cnt})
	}
	sort.Slice(stats.HWIDs, func(i, j int) bool {
		return stats.HWIDs[i].Count > stats.HWIDs[j].Count
	})
	if credentialID > 0 {
		if stats.UniqueHWIDs > 2 || len(recentClients) >= 5 || recentAllowedCount >= 20 {
			stats.SuspiciousShare = true
		} else if len(recentAllowedCN) >= 2 {
			sort.Slice(recentAllowedCN, func(i, j int) bool {
				return recentAllowedCN[i].CreatedAt.Before(recentAllowedCN[j].CreatedAt)
			})
			for i := 1; i < len(recentAllowedCN); i++ {
				if recentAllowedCN[i].CityKey != recentAllowedCN[i-1].CityKey &&
					recentAllowedCN[i].CreatedAt.Sub(recentAllowedCN[i-1].CreatedAt) <= time.Hour {
					stats.SuspiciousShare = true
					break
				}
			}
		}
	}

	return stats, nil
}
