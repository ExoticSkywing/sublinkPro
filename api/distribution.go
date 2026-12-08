package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"sublink/config"
	"sublink/database"
	"sublink/services/distribution"
	"sublink/utils"

	"github.com/gin-gonic/gin"
)

func distributionStore() *distribution.Store {
	return distribution.New(database.DB, config.GetAPIEncryptionKey())
}
func distributionResponse(c *gin.Context, data any, err error) {
	if err != nil {
		var p distribution.Problem
		status := http.StatusBadRequest
		code := "server_error"
		if errors.As(err, &p) {
			code = string(p)
		} else {
			status = http.StatusInternalServerError
			utils.Error("分发业务操作失败: %v", err)
		}
		c.JSON(status, gin.H{"code": status, "msg": code, "i18nKey": "distribution.errors." + code})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 200, "data": data})
}
func distributionBody(c *gin.Context, in any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16384)
	if err := c.ShouldBindJSON(in); err != nil {
		distributionResponse(c, nil, distribution.Invalid)
		return false
	}
	return true
}
func distributionID(c *gin.Context) uint {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil || id == 0 {
		distributionResponse(c, nil, distribution.Invalid)
		return 0
	}
	return uint(id)
}
func distributionFilter(c *gin.Context) distribution.ListFilter {
	page, _ := strconv.Atoi(c.Query("page"))
	size, _ := strconv.Atoi(c.Query("size"))
	id, _ := strconv.ParseUint(c.Query("credential_id"), 10, 32)
	keyword := c.Query("keyword")
	if len(keyword) > 100 {
		keyword = keyword[:100]
	}
	return distribution.ListFilter{Page: page, Size: size, Keyword: keyword, Status: c.Query("status"), CredentialID: uint(id)}
}

type distributionRateEntry struct {
	Until time.Time
	Count int
}

var distributionRate = struct {
	sync.Mutex
	Entries map[string]distributionRateEntry
	CleanAt time.Time
}{Entries: make(map[string]distributionRateEntry)}

var distributionIntegrationRate = struct {
	sync.Mutex
	Entries map[string]distributionRateEntry
	CleanAt time.Time
}{Entries: make(map[string]distributionRateEntry)}

var distributionIntegrationNonces = struct {
	sync.Mutex
	Entries map[string]time.Time
	CleanAt time.Time
}{Entries: make(map[string]time.Time)}

const (
	distributionIntegrationRateLimit = 60
	distributionIntegrationMaxBody   = 16384
	distributionIntegrationSkewSec   = 300
	distributionIntegrationNonceTTL  = 10 * time.Minute
	distributionIntegrationMaxNonces = 20000
)

func resetDistributionRateLimitsForTest() {
	distributionRate.Lock()
	distributionRate.Entries = make(map[string]distributionRateEntry)
	distributionRate.CleanAt = time.Time{}
	distributionRate.Unlock()

	distributionIntegrationRate.Lock()
	distributionIntegrationRate.Entries = make(map[string]distributionRateEntry)
	distributionIntegrationRate.CleanAt = time.Time{}
	distributionIntegrationRate.Unlock()

	distributionIntegrationNonces.Lock()
	distributionIntegrationNonces.Entries = make(map[string]time.Time)
	distributionIntegrationNonces.CleanAt = time.Time{}
	distributionIntegrationNonces.Unlock()

	distributionCredentialRate.Reset()
}

// DistributionPublicHeaders also bounds anonymous request cost. Keys expire and
// the map is capped; URLs, card codes and subscription tokens are never logged.
func DistributionPrivateHeaders(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Next()
}

func DistributionPublicHeaders(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	limit := 30
	prefix := "portal:"
	if strings.HasPrefix(c.Request.URL.Path, "/d/") {
		limit = 30
		prefix = "pull:"
	}
	key := prefix + c.ClientIP()
	now := time.Now()
	distributionRate.Lock()
	if now.After(distributionRate.CleanAt) {
		for k, v := range distributionRate.Entries {
			if now.After(v.Until) {
				delete(distributionRate.Entries, k)
			}
		}
		distributionRate.CleanAt = now.Add(time.Minute)
	}
	entry, exists := distributionRate.Entries[key]
	blocked := !exists && len(distributionRate.Entries) >= 10000
	if now.After(entry.Until) {
		entry = distributionRateEntry{Until: now.Add(time.Minute)}
	}
	entry.Count++
	if !blocked {
		distributionRate.Entries[key] = entry
	}
	distributionRate.Unlock()
	if blocked || entry.Count > limit {
		c.Header("Retry-After", "60")
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"code": 429, "i18nKey": "distribution.errors.too_frequent", "msg": "too_frequent"})
		return
	}
	c.Next()
}
func DistributionSettings(c *gin.Context) {
	out, err := distributionStore().Settings(c.Request.Context())
	distributionResponse(c, out, err)
}
func DistributionSaveSettings(c *gin.Context) {
	var in distribution.Settings
	if !distributionBody(c, &in) {
		return
	}
	distributionResponse(c, nil, distributionStore().SaveSettings(c.Request.Context(), in))
}
func DistributionPublicSettings(c *gin.Context) {
	cfg, err := distributionStore().Settings(c.Request.Context())
	distributionResponse(c, gin.H{
		"portal_url":             cfg.PortalURL,
		"trial_days":             cfg.TrialDays,
		"free_days":              cfg.FreeDays,
		"region_limit":           cfg.RegionLimit,
		"free_max_cap_days":      cfg.FreeMaxCapDays,
		"free_renew_window_days": cfg.FreeRenewWindowDays,
	}, err)
}

func DistributionRotateIntegrationSecret(c *gin.Context) {
	secret, err := distributionStore().RotateIntegrationSecret(c.Request.Context())
	if err != nil {
		distributionResponse(c, nil, err)
		return
	}
	distributionResponse(c, gin.H{"secret": secret, "integration_enabled": true}, nil)
}

func DistributionDisableIntegrationSecret(c *gin.Context) {
	distributionResponse(c, gin.H{"integration_enabled": false}, distributionStore().DisableIntegrationSecret(c.Request.Context()))
}

func abortIntegrationUnauthorized(c *gin.Context) {
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "unauthorized"})
}

func validIntegrationNonce(nonce string) bool {
	if len(nonce) < 8 || len(nonce) > 128 {
		return false
	}
	for _, r := range nonce {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func parseIntegrationSignature(header string) ([]byte, bool) {
	sig := strings.TrimSpace(header)
	if len(sig) >= 7 && strings.EqualFold(sig[:7], "sha256=") {
		sig = sig[7:]
	}
	if len(sig) != sha256.Size*2 {
		return nil, false
	}
	decoded, err := hex.DecodeString(sig)
	if err != nil || len(decoded) != sha256.Size {
		return nil, false
	}
	return decoded, true
}

func allowIntegrationIP(ip string, now time.Time) bool {
	key := "integration:" + ip
	distributionIntegrationRate.Lock()
	defer distributionIntegrationRate.Unlock()
	if now.After(distributionIntegrationRate.CleanAt) {
		for k, v := range distributionIntegrationRate.Entries {
			if now.After(v.Until) {
				delete(distributionIntegrationRate.Entries, k)
			}
		}
		distributionIntegrationRate.CleanAt = now.Add(time.Minute)
	}
	entry, exists := distributionIntegrationRate.Entries[key]
	if !exists && len(distributionIntegrationRate.Entries) >= 10000 {
		return false
	}
	if now.After(entry.Until) {
		entry = distributionRateEntry{Until: now.Add(time.Minute)}
	}
	entry.Count++
	distributionIntegrationRate.Entries[key] = entry
	return entry.Count <= distributionIntegrationRateLimit
}

func consumeIntegrationNonce(nonce string, now time.Time) bool {
	distributionIntegrationNonces.Lock()
	defer distributionIntegrationNonces.Unlock()
	if now.After(distributionIntegrationNonces.CleanAt) || len(distributionIntegrationNonces.Entries) >= distributionIntegrationMaxNonces {
		for k, exp := range distributionIntegrationNonces.Entries {
			if now.After(exp) {
				delete(distributionIntegrationNonces.Entries, k)
			}
		}
		distributionIntegrationNonces.CleanAt = now.Add(time.Minute)
	}
	if exp, exists := distributionIntegrationNonces.Entries[nonce]; exists && !now.After(exp) {
		return false
	}
	if len(distributionIntegrationNonces.Entries) >= distributionIntegrationMaxNonces {
		return false
	}
	distributionIntegrationNonces.Entries[nonce] = now.Add(distributionIntegrationNonceTTL)
	return true
}

// DistributionIntegrationAuth enforces IP rate limiting, HMAC-SHA256 signature
// verification and nonce replay protection for external gacha portal callbacks.
func DistributionIntegrationAuth(c *gin.Context) {
	distributionIntegrationAuth(c, distributionStore())
}

func distributionIntegrationAuth(c *gin.Context, store *distribution.Store) {
	now := time.Now()
	if store != nil && store.Now != nil {
		now = store.Now()
	}
	if !allowIntegrationIP(c.ClientIP(), now) {
		c.Header("Retry-After", "60")
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"code": 429, "i18nKey": "distribution.errors.too_frequent", "msg": "too_frequent"})
		return
	}
	tsHeader := strings.TrimSpace(c.GetHeader("X-Timestamp"))
	ts, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		abortIntegrationUnauthorized(c)
		return
	}
	diff := now.Unix() - ts
	if diff < -distributionIntegrationSkewSec || diff > distributionIntegrationSkewSec {
		abortIntegrationUnauthorized(c)
		return
	}
	nonce := strings.TrimSpace(c.GetHeader("X-Nonce"))
	if !validIntegrationNonce(nonce) {
		abortIntegrationUnauthorized(c)
		return
	}
	sigBytes, ok := parseIntegrationSignature(c.GetHeader("X-Signature"))
	if !ok {
		abortIntegrationUnauthorized(c)
		return
	}
	var rawBody []byte
	if c.Request.Body != nil {
		rawBody, err = io.ReadAll(io.LimitReader(c.Request.Body, distributionIntegrationMaxBody+1))
		_ = c.Request.Body.Close()
		if err != nil {
			abortIntegrationUnauthorized(c)
			return
		}
		if len(rawBody) > distributionIntegrationMaxBody {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"code": http.StatusRequestEntityTooLarge, "msg": "invalid_input", "i18nKey": "distribution.errors.invalid_input"})
			return
		}
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
	if store == nil {
		abortIntegrationUnauthorized(c)
		return
	}
	secret, err := store.OpenIntegrationSecret(c.Request.Context())
	if err != nil || secret == "" {
		abortIntegrationUnauthorized(c)
		return
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(tsHeader))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write([]byte(nonce))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(rawBody)
	if !hmac.Equal(sigBytes, mac.Sum(nil)) {
		abortIntegrationUnauthorized(c)
		return
	}
	if !consumeIntegrationNonce(nonce, now) {
		abortIntegrationUnauthorized(c)
		return
	}
	c.Next()
}

func DistributionIntegrationEligibility(c *gin.Context) {
	distributionIntegrationEligibility(c, distributionStore())
}

func distributionIntegrationEligibility(c *gin.Context, store *distribution.Store) {
	var in distribution.EligibilityInput
	if !distributionBody(c, &in) {
		return
	}
	out, err := store.CheckEligibility(c.Request.Context(), in)
	distributionResponse(c, out, err)
}

func DistributionIntegrationRedeem(c *gin.Context) {
	distributionIntegrationRedeem(c, distributionStore())
}

func distributionIntegrationRedeem(c *gin.Context, store *distribution.Store) {
	var in struct {
		Link string `json:"link"`
		Code string `json:"code"`
	}
	if !distributionBody(c, &in) {
		return
	}
	out, err := store.Redeem(c.Request.Context(), in.Link, in.Code, "integration")
	distributionResponse(c, out, err)
}
func DistributionCredentials(c *gin.Context) {
	out, err := distributionStore().Credentials(c.Request.Context(), distributionFilter(c))
	distributionResponse(c, out, err)
}

// Keep recipient links out of request URLs/access logs during admin searches.
func DistributionSearchCredentials(c *gin.Context) {
	var in distribution.ListFilter
	if !distributionBody(c, &in) {
		return
	}
	out, err := distributionStore().Credentials(c.Request.Context(), in)
	distributionResponse(c, out, err)
}

func DistributionCredential(c *gin.Context) {
	id := distributionID(c)
	if id == 0 {
		return
	}
	out, err := distributionStore().ByID(c.Request.Context(), id)
	distributionResponse(c, out, err)
}

func DistributionIssue(c *gin.Context) {
	var in distribution.IssueInput
	if !distributionBody(c, &in) {
		return
	}
	out, err := distributionStore().Issue(c.Request.Context(), in)
	distributionResponse(c, out, err)
}
func DistributionUpdateCredential(c *gin.Context) {
	id := distributionID(c)
	if id == 0 {
		return
	}
	var in distribution.CredentialPatch
	if !distributionBody(c, &in) {
		return
	}
	out, err := distributionStore().UpdateCredential(c.Request.Context(), id, in)
	distributionResponse(c, out, err)
}
func DistributionCards(c *gin.Context) {
	out, err := distributionStore().Cards(c.Request.Context(), distributionFilter(c))
	distributionResponse(c, out, err)
}

// Card codes belong in the authenticated request body, not access-log URLs.
func DistributionSearchCards(c *gin.Context) {
	var in distribution.ListFilter
	if !distributionBody(c, &in) {
		return
	}
	out, err := distributionStore().Cards(c.Request.Context(), in)
	distributionResponse(c, out, err)
}
func DistributionDeleteCredential(c *gin.Context) {
	if id := distributionID(c); id != 0 {
		distributionResponse(c, nil, distributionStore().DeleteCredentials(c.Request.Context(), []uint{id}))
	}
}
func DistributionDeleteCredentials(c *gin.Context) {
	var in struct {
		IDs []uint `json:"ids"`
	}
	if distributionBody(c, &in) {
		distributionResponse(c, nil, distributionStore().DeleteCredentials(c.Request.Context(), in.IDs))
	}
}
func DistributionCard(c *gin.Context) {
	if id := distributionID(c); id != 0 {
		out, err := distributionStore().CardByID(c.Request.Context(), id)
		distributionResponse(c, out, err)
	}
}
func DistributionCreateCards(c *gin.Context) {
	var in distribution.CardInput
	if !distributionBody(c, &in) {
		return
	}
	out, err := distributionStore().CreateCards(c.Request.Context(), in)
	distributionResponse(c, out, err)
}
func DistributionFreeCard(c *gin.Context) {
	out, err := distributionStore().CurrentFreeCard(c.Request.Context())
	distributionResponse(c, out, err)
}
func DistributionReissueFreeCard(c *gin.Context) {
	out, err := distributionStore().ReissueFreeCard(c.Request.Context())
	distributionResponse(c, out, err)
}
func DistributionUpdateCard(c *gin.Context) {
	id := distributionID(c)
	if id == 0 {
		return
	}
	var in distribution.CardPatch
	if !distributionBody(c, &in) {
		return
	}
	distributionResponse(c, nil, distributionStore().UpdateCard(c.Request.Context(), id, in))
}
func DistributionDeleteCard(c *gin.Context) {
	if id := distributionID(c); id != 0 {
		distributionResponse(c, nil, distributionStore().DeleteCards(c.Request.Context(), []uint{id}))
	}
}
func DistributionDeleteCards(c *gin.Context) {
	var in struct {
		IDs []uint `json:"ids"`
	}
	if distributionBody(c, &in) {
		distributionResponse(c, nil, distributionStore().DeleteCards(c.Request.Context(), in.IDs))
	}
}
func DistributionRedeem(c *gin.Context) {
	var in struct {
		Link string `json:"link"`
		Code string `json:"code"`
	}
	if !distributionBody(c, &in) {
		return
	}
	source := "web"
	if strings.HasPrefix(c.Request.URL.Path, "/api/v1/") {
		source = "api"
	}
	out, err := distributionStore().Redeem(c.Request.Context(), in.Link, in.Code, source)
	distributionResponse(c, out, err)
}
func DistributionStatus(c *gin.Context) {
	var in struct {
		Link string `json:"link"`
	}
	if !distributionBody(c, &in) {
		return
	}
	out, err := distributionStore().PublicStatus(c.Request.Context(), in.Link)
	distributionResponse(c, out, err)
}
func DistributionApply(c *gin.Context) {
	var in distribution.ApplyInput
	if !distributionBody(c, &in) {
		return
	}
	out, err := distributionStore().ApplyRegion(c.Request.Context(), in)
	distributionResponse(c, out, err)
}
func DistributionRequests(c *gin.Context) {
	out, err := distributionStore().Requests(c.Request.Context(), distributionFilter(c))
	distributionResponse(c, out, err)
}
func DistributionReview(c *gin.Context) {
	id := distributionID(c)
	if id == 0 {
		return
	}
	var in distribution.ReviewInput
	if !distributionBody(c, &in) {
		return
	}
	distributionResponse(c, nil, distributionStore().ReviewRegion(c.Request.Context(), id, in, c.GetString("username")))
}
func DistributionRedemptions(c *gin.Context) {
	out, err := distributionStore().Redemptions(c.Request.Context(), distributionFilter(c))
	distributionResponse(c, out, err)
}
func DistributionVisits(c *gin.Context) {
	out, err := distributionStore().Visits(c.Request.Context(), distributionFilter(c))
	distributionResponse(c, out, err)
}

func DistributionVisitStats(c *gin.Context) {
	var credentialID uint
	if cid := c.Query("credential_id"); cid != "" {
		if id, err := strconv.ParseUint(cid, 10, 32); err == nil {
			credentialID = uint(id)
		}
	}
	out, err := distributionStore().VisitStats(c.Request.Context(), credentialID)
	distributionResponse(c, out, err)
}

func distributionGrantID(c *gin.Context) uint {
	id, err := strconv.ParseUint(c.Param("grantId"), 10, 32)
	if err != nil || id == 0 {
		distributionResponse(c, nil, distribution.Invalid)
		return 0
	}
	return uint(id)
}

func DistributionAccessGrants(c *gin.Context) {
	id := distributionID(c)
	if id == 0 {
		return
	}
	out, err := distributionStore().ListAccessGrants(c.Request.Context(), id)
	distributionResponse(c, gin.H{"items": out, "total": len(out)}, err)
}

func DistributionCreateAccessGrant(c *gin.Context) {
	id := distributionID(c)
	if id == 0 {
		return
	}
	var in distribution.AccessGrantInput
	if !distributionBody(c, &in) {
		return
	}
	out, err := distributionStore().CreateAccessGrant(c.Request.Context(), id, in)
	distributionResponse(c, out, err)
}

func DistributionRevokeAccessGrant(c *gin.Context) {
	id := distributionID(c)
	if id == 0 {
		return
	}
	grantID := distributionGrantID(c)
	if grantID == 0 {
		return
	}
	distributionResponse(c, nil, distributionStore().RevokeAccessGrant(c.Request.Context(), id, grantID))
}
