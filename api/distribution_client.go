package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"sublink/config"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/services/distribution"
	"sublink/services/geoip"
	"sublink/services/subcache"
	"sublink/utils"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
)

const (
	distributionCredRateMaxEntries  = 20000
	distributionCredWindow1m        = time.Minute
	distributionCredLimit1m         = 6
	distributionCredWindow10m       = 10 * time.Minute
	distributionCredLimit10m        = 12
	distributionCredWindow24h       = 24 * time.Hour
	distributionCredLimit24h        = 30
	distributionIntervalPaidHours   = 12
	distributionIntervalFreeHours   = 6
	distributionIntervalNoticeHours = 2
)

var (
	errDistributionResourcesUnavailable = errors.New("distribution resources unavailable")
	errDistributionGenerationFailed     = errors.New("distribution generation failed")
)

type distributionCredRateEvent struct {
	at  time.Time
	seq uint64
}

type distributionCredRateBucket struct {
	events []distributionCredRateEvent
}

type distributionCredLimiter struct {
	mu      sync.Mutex
	entries map[string]*distributionCredRateBucket
	cleanAt time.Time
	nextSeq uint64
}

var distributionCredentialRate = &distributionCredLimiter{
	entries: make(map[string]*distributionCredRateBucket),
}

func (l *distributionCredLimiter) Acquire(key string, now time.Time) (uint64, int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.After(l.cleanAt) || len(l.entries) >= distributionCredRateMaxEntries {
		for k, bucket := range l.entries {
			kept := bucket.events[:0]
			for _, ev := range bucket.events {
				if now.Sub(ev.at) < distributionCredWindow24h {
					kept = append(kept, ev)
				}
			}
			if len(kept) == 0 {
				delete(l.entries, k)
			} else {
				bucket.events = kept
			}
		}
		l.cleanAt = now.Add(time.Minute)
	}

	bucket, exists := l.entries[key]
	if !exists && len(l.entries) >= distributionCredRateMaxEntries {
		return 0, 60, false
	}

	if exists {
		kept := bucket.events[:0]
		for _, ev := range bucket.events {
			if now.Sub(ev.at) < distributionCredWindow24h {
				kept = append(kept, ev)
			}
		}
		bucket.events = kept

		windows := []struct {
			dur   time.Duration
			limit int
		}{
			{distributionCredWindow1m, distributionCredLimit1m},
			{distributionCredWindow10m, distributionCredLimit10m},
			{distributionCredWindow24h, distributionCredLimit24h},
		}
		maxRetry := 0
		for _, w := range windows {
			var inWindow []time.Time
			for _, ev := range bucket.events {
				if now.Sub(ev.at) < w.dur {
					inWindow = append(inWindow, ev.at)
				}
			}
			if len(inWindow) >= w.limit {
				sort.Slice(inWindow, func(i, j int) bool { return inWindow[i].Before(inWindow[j]) })
				oldest := inWindow[len(inWindow)-w.limit]
				wait := oldest.Add(w.dur).Sub(now)
				sec := int(math.Ceil(wait.Seconds()))
				if sec < 1 {
					sec = 1
				}
				if sec > maxRetry {
					maxRetry = sec
				}
			}
		}
		if maxRetry > 0 {
			return 0, maxRetry, false
		}
	}

	l.nextSeq++
	seq := l.nextSeq
	if !exists {
		bucket = &distributionCredRateBucket{}
		l.entries[key] = bucket
	}
	bucket.events = append(bucket.events, distributionCredRateEvent{at: now, seq: seq})
	return seq, 0, true
}

func (l *distributionCredLimiter) Release(key string, seq uint64) {
	if seq == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, exists := l.entries[key]
	if !exists {
		return
	}
	for i := len(bucket.events) - 1; i >= 0; i-- {
		if bucket.events[i].seq == seq {
			bucket.events = append(bucket.events[:i], bucket.events[i+1:]...)
			break
		}
	}
	if len(bucket.events) == 0 {
		delete(l.entries, key)
	}
}

func (l *distributionCredLimiter) Reset() {
	l.mu.Lock()
	l.entries = make(map[string]*distributionCredRateBucket)
	l.cleanAt = time.Time{}
	l.nextSeq = 0
	l.mu.Unlock()
}

// Buffer before activation and perform a final authorization check before any
// resource bytes leave the process. An error, empty conversion or oversized
// output cannot activate a trial or reserve a city.
type distributionBuffer struct {
	gin.ResponseWriter
	headers http.Header
	body    bytes.Buffer
	status  int
	written bool
	failed  bool
}

func (w *distributionBuffer) Header() http.Header { return w.headers }
func (w *distributionBuffer) WriteHeader(code int) {
	if !w.written {
		w.status = code
	}
}
func (w *distributionBuffer) WriteHeaderNow() { w.written = true }
func (w *distributionBuffer) Write(b []byte) (int, error) {
	w.written = true
	if w.body.Len()+len(b) > 16<<20 {
		w.failed = true
		return 0, errors.New("subscription exceeds size limit")
	}
	return w.body.Write(b)
}
func (w *distributionBuffer) WriteString(v string) (int, error) { return w.Write([]byte(v)) }
func (w *distributionBuffer) Status() int                       { return w.status }
func (w *distributionBuffer) Size() int {
	if !w.written {
		return -1
	}
	return w.body.Len()
}
func (w *distributionBuffer) Written() bool { return w.written }
func (w *distributionBuffer) Flush()        { w.written = true }

func distributionPortal(cfg distribution.Settings) string {
	if cfg.PortalURL != "" {
		return cfg.PortalURL
	}
	return strings.TrimRight(config.GetWebBasePath(), "/") + "/"
}

func distributionPortalFullURL(c *gin.Context, cfg distribution.Settings) string {
	portal := distributionPortal(cfg)
	if strings.HasPrefix(portal, "/") {
		scheme := "https"
		if c.Request != nil && c.Request.TLS == nil && strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "http") {
			scheme = "http"
		}
		host := ""
		if c.Request != nil {
			host = c.Request.Host
		}
		if host == "" && cfg.Domain != "" {
			host = cfg.Domain
		}
		if host == "" {
			return ""
		}
		portal = scheme + "://" + host + portal
	}
	if !strings.HasPrefix(portal, "http://") && !strings.HasPrefix(portal, "https://") {
		return ""
	}
	if idx := strings.IndexByte(portal, '#'); idx >= 0 {
		portal = portal[:idx]
	}
	return portal
}

func setDistributionWebPageURL(c *gin.Context, cfg distribution.Settings, cred *distribution.Credential, token string) {
	if cred == nil || cred.Status == "revoked" || token == "" {
		return
	}
	portal := distributionPortalFullURL(c, cfg)
	if portal == "" {
		return
	}
	c.Header("profile-web-page-url", portal+"#token="+token)
}

func distributionUpdateIntervalHours(cred distribution.Credential, now time.Time) int {
	if cred.Permanent {
		return distributionIntervalPaidHours
	}
	if cred.Plan == "free" {
		return distributionIntervalFreeHours
	}
	if cred.ExpiresAt != nil {
		if cred.ExpiresAt.Sub(now) <= 48*time.Hour {
			return distributionIntervalFreeHours
		}
		return distributionIntervalPaidHours
	}
	if cred.ActivatedAt == nil && cred.TrialDays > 0 && time.Duration(cred.TrialDays)*24*time.Hour <= 48*time.Hour {
		return distributionIntervalFreeHours
	}
	return distributionIntervalPaidHours
}

func distributionExpiryUserinfo(cred distribution.Credential) string {
	if cred.Permanent {
		return "upload=0; download=0; total=0"
	}
	if cred.ExpiresAt != nil {
		return "upload=0; download=0; total=0; expire=" + strconv.FormatInt(cred.ExpiresAt.Unix(), 10)
	}
	return ""
}
func distributionClientType(c *gin.Context) string {
	if explicit := resolveExplicitSubscriptionClient(c); explicit != "" {
		return normalizeDistributionClient(explicit)
	}
	ua := strings.ToLower(c.GetHeader("User-Agent"))
	for _, name := range []string{"clash", "mihomo", "flclash", "bettbox", "stash", "egern", "surge", "shadowrocket", "loon", "quantumult", "sing-box", "surfboard"} {
		if strings.HasPrefix(ua, name) {
			switch name {
			case "shadowrocket":
				// Shadowrocket accepts the native URI list with full parameters.
				return "v2ray"
			case "stash", "egern":
				// Stash and Egern natively consume Clash/Mihomo YAML when Sub-Store is not enabled for them.
				return resolveAutoSubStoreClient(name, "clash")
			case "quantumult":
				return resolveAutoSubStoreClient("quanx", "v2ray")
			case "sing-box", "surfboard":
				return resolveAutoSubStoreClient(name, "v2ray")
			case "flclash", "bettbox":
				return "clash"
			default:
				return name
			}
		}
	}
	for _, name := range []string{"stash", "egern"} {
		if strings.Contains(ua, name) {
			return resolveAutoSubStoreClient(name, "clash")
		}
	}
	for _, client := range []string{"clash", "mihomo", "flclash", "bettbox"} {
		if strings.Contains(ua, client) {
			return "clash"
		}
	}
	if strings.Contains(ua, "surge") {
		return "surge"
	}
	if strings.Contains(ua, "loon") {
		return "loon"
	}
	return "v2ray"
}
func normalizeDistributionClient(client string) string {
	switch strings.ToLower(strings.TrimSpace(client)) {
	case "clashmeta", "clash-meta", "flclash", "bettbox":
		return "mihomo"
	case "singbox":
		return "sing-box"
	case "qx", "quantumultx", "quantumult-x":
		return "quanx"
	case "v2ray-uri", "v2rayuri":
		return "uri"
	default:
		return strings.ToLower(strings.TrimSpace(client))
	}
}
func distributionPrepared(c *gin.Context, client string, subscriptionID int) (preparedClientResponse, bool) {
	sub := models.Subcription{ID: subscriptionID}
	if err := sub.Find(); err != nil {
		return preparedClientResponse{}, false
	}
	if (sub.IPBlacklist != "" && utils.IsIpInCidr(c.ClientIP(), sub.IPBlacklist)) || (sub.IPWhitelist != "" && !utils.IsIpInCidr(c.ClientIP(), sub.IPWhitelist)) {
		return preparedClientResponse{}, false
	}
	prepared, ok := buildPreparedResponseFromSubscription(sub, client, 0)
	if !ok || len(prepared.Subscription.Nodes) == 0 {
		return preparedClientResponse{}, false
	}
	prepared.Subscription.UpdateInterval = 24
	return prepared, true
}
func distributionNotice(c *gin.Context, cfg distribution.Settings, client, name, message string, expired bool, cred *distribution.Credential, token string) bool {
	portal := distributionPortalFullURL(c, cfg)
	if portal == "" {
		portal = distributionPortal(cfg)
		if strings.HasPrefix(portal, "/") {
			portal = "https://" + c.Request.Host + portal
		}
	}
	// Each built-in sentence and the portal occupy their own notice node, so
	// narrow client cards do not hide the recovery action behind a long label.
	messages := append(strings.Split(message, "，"), portal)
	if expired {
		messages = cfg.ExpiredMessages
		if len(messages) == 0 {
			// Preserve legacy copy while separating its formerly appended URL.
			messages = []string{cfg.ExpiredMessage, "{portal}"}
		}
	}
	prepared := buildSyntheticFallbackResponse(client, messages[0])
	// Keep the synthetic template, but prevent the shared renderer from
	// replacing the list with its single-node fallback.
	prepared.Mode = clientResponseNormal
	prepared.Subscription.Nodes = nil
	usedNames := make(map[string]bool, len(messages))
	for i, text := range messages {
		if expired {
			text = strings.ReplaceAll(text, "{portal}", portal)
		}
		base := text
		for suffix := 2; usedNames[text]; suffix++ {
			text = fmt.Sprintf("%s (%d)", base, suffix)
		}
		usedNames[text] = true
		prepared.Subscription.Nodes = append(prepared.Subscription.Nodes, models.Node{
			ID: -(i + 1), Name: text, LinkName: text, Protocol: "ss", Source: "manual",
			// Shared renderers treat literal commas as multi-link separators.
			Link: strings.ReplaceAll(protocol.EncodeSSURL(protocol.Ss{Name: text, Server: "placeholder.invalid", Port: 80,
				Param: protocol.Param{Cipher: "aes-128-gcm", Password: "placeholder"}}), ",", "%2C"),
		})
	}
	setDistributionName(&prepared, name)
	if expired && cfg.FallbackSubscriptionID > 0 {
		if fallback, ok := distributionPrepared(c, client, cfg.FallbackSubscriptionID); ok {
			// Only the selected fallback nodes enter a fresh synthetic envelope;
			// templates, scripts and remote includes cannot reintroduce full nodes.
			for _, n := range fallback.Subscription.Nodes {
				if n.Protocol != "" && n.Protocol != "http" && n.Protocol != "https" {
					prepared.Subscription.Nodes = append(prepared.Subscription.Nodes, n)
				}
			}
		}
	}
	prepared.Subscription.UpdateInterval = distributionIntervalNoticeHours
	buffer := renderDistribution(c, prepared)
	body, err := distributionBodyPolicyWithInterval(c, buffer.body.Bytes(), client, cfg, distributionIntervalNoticeHours)
	if err != nil || buffer.failed || buffer.status != http.StatusOK {
		c.String(http.StatusServiceUnavailable, "Subscription notice generation failed; please retry")
		return false
	}
	for key, values := range buffer.headers {
		for _, value := range values {
			c.Writer.Header().Add(key, value)
		}
	}
	c.Header("Cache-Control", "no-store, private")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("profile-update-interval", strconv.Itoa(distributionIntervalNoticeHours))
	setDistributionWebPageURL(c, cfg, cred, token)
	if cfg.ExposeExpiry && expired && cred != nil {
		if userinfo := distributionExpiryUserinfo(*cred); userinfo != "" {
			c.Header("subscription-userinfo", userinfo)
		}
	}
	_, _ = c.Writer.Write(body)
	return true
}

// Errors belong in notice nodes, never in the profile's persistent identity.
func setDistributionName(prepared *preparedClientResponse, name string) {
	if strings.TrimSpace(name) == "" {
		name = "订阅"
	}
	prepared.SubName = name
	prepared.Subscription.Name = name
	prepared.FallbackIdentity = fallbackIdentityOriginalEnvelope
}

func renderDistribution(c *gin.Context, prepared preparedClientResponse) *distributionBuffer {
	original := c.Writer
	buffer := &distributionBuffer{ResponseWriter: original, headers: make(http.Header), status: http.StatusOK}
	c.Writer = buffer
	defer func() { c.Writer = original }()
	setResolvedSubscriptionName(c, prepared.SubName)
	dispatchPreparedClientResponse(c, prepared)
	// Follow the resource subscription's usage switch. The shared renderer also
	// sends cached/zero usage when disabled, so remove it at this boundary only.
	// Synthetic notices have the switch off and never expose resource usage.
	if !prepared.Subscription.RefreshUsageOnRequest {
		buffer.headers.Del("subscription-userinfo")
	}
	buffer.headers.Set("profile-title", "base64:"+base64.StdEncoding.EncodeToString([]byte(prepared.SubName)))
	if _, params, err := mime.ParseMediaType(buffer.headers.Get("Content-Disposition")); err == nil {
		// RFC 5987 encoding preserves spaces and literal plus signs in client names.
		filename := prepared.SubName + path.Ext(params["filename"])
		buffer.headers.Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": filename}))
	}
	return buffer
}

func distributionBodyPolicy(c *gin.Context, body []byte, client string, cfg distribution.Settings) ([]byte, error) {
	return distributionBodyPolicyWithInterval(c, body, client, cfg, 24)
}

func distributionBodyPolicyWithInterval(c *gin.Context, body []byte, client string, cfg distribution.Settings, intervalHours int) ([]byte, error) {
	if intervalHours <= 0 {
		intervalHours = 24
	}
	body, err := distributionDirectRule(body, client, cfg.Domain)
	if err != nil {
		return nil, err
	}
	if client == "surge" || client == "surfboard" {
		// Renewal URLs can point off-site; never send subscription secrets there.
		origin := "https://" + c.Request.Host
		if cfg.Domain != "" {
			origin = "https://" + cfg.Domain
		}
		managed := fmt.Sprintf("#!MANAGED-CONFIG %s%s interval=%d strict=false", origin, c.Request.URL.RequestURI(), intervalHours*3600)
		body = []byte(managed + "\n" + regexp.MustCompile(`(?im)^#!MANAGED-CONFIG[^\r\n]*[\r\n]*`).ReplaceAllString(string(body), ""))
	}
	return body, nil
}

func distributionDecisionMessage(result string, city distribution.City, cfg distribution.Settings) string {
	switch result {
	case "expired":
		return cfg.ExpiredMessage
	case "inactive":
		return "订阅已停用，请联系管理员恢复"
	case "revoked":
		return "订阅链接已失效，请联系管理员"
	case "country_denied":
		return "仅允许中国大陆 IP 拉取，请将订阅更新设为直连"
	case "region_denied":
		return "当前地区「" + city.Province + "·" + city.Name + "」未授权，请到首页申请调整"
	case "location_unavailable":
		return "暂时无法识别所在城市，请稍后重试或联系管理员"
	default:
		return "无效的订阅链接"
	}
}

func DistributionClient(c *gin.Context) {
	distributionClient(c, distributionStore(), func(ip string) (geoip.CityLocation, error) {
		return geoip.GetCityLocationContext(c.Request.Context(), ip)
	})
}

// Dependencies are arguments so HTTP tests can use isolated data and locations.
// Production uses the trusted client IP and the bounded city fallback chain.
func distributionClient(c *gin.Context, store *distribution.Store, locate func(string) (geoip.CityLocation, error)) {
	if RejectPreviewCrawler(c) {
		return
	}
	cfg, err := store.Settings(c.Request.Context())
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	ua := c.GetHeader("User-Agent")
	hwid := strings.TrimSpace(c.GetHeader("X-HWID"))
	if strings.HasPrefix(strings.ToLower(ua), "mozilla/") {
		c.Redirect(http.StatusFound, distributionPortal(cfg))
		return
	}
	matcher, err := regexp.Compile(cfg.AllowedUA)
	if err != nil || len(ua) > 512 || ua == "" || !matcher.MatchString(ua) {
		if cred, e := store.Credential(c.Request.Context(), c.Param("token")); e == nil {
			_ = store.RecordVisit(c.Request.Context(), distribution.Visit{CredentialID: cred.ID, IP: c.ClientIP(), UA: ua, HWID: hwid, Result: "ua_denied"})
		}
		RejectSilentNotFound(c)
		return
	}
	client := distributionClientType(c)
	// Invalid links and HEAD probes must not spend third-party API quota.
	cred, credentialErr := store.Credential(c.Request.Context(), c.Param("token"))
	if c.Request.Method == http.MethodHead {
		if credentialErr != nil {
			c.Status(http.StatusNotFound)
		} else {
			c.Status(http.StatusOK)
		}
		return
	}
	if credentialErr != nil {
		_ = distributionNotice(c, cfg, client, "订阅", "无效的订阅链接", false, nil, "")
		return
	}
	parsedToken, _ := distribution.ParseToken(c.Param("token"))
	now := time.Now()
	if store.Now != nil {
		now = store.Now()
	}
	rateKey := cred.TokenHash
	if rateKey == "" {
		rateKey = strconv.FormatUint(uint64(cred.ID), 10)
	}
	rateSeq, retryAfter, allowed := distributionCredentialRate.Acquire(rateKey, now)
	if !allowed {
		c.Header("Retry-After", strconv.Itoa(retryAfter))
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"code": 429, "i18nKey": "distribution.errors.too_frequent", "msg": "too_frequent"})
		return
	}
	keepQuota := false
	defer func() {
		if !keepQuota {
			distributionCredentialRate.Release(rateKey, rateSeq)
		}
	}()
	var location geoip.CityLocation
	var geoErr error
	if cred.Status == "enabled" {
		location, geoErr = locate(c.ClientIP())
	}
	city := distribution.City{Key: location.Key, Country: location.Country, Province: location.Province, Name: location.City}
	if geoErr != nil {
		city.Key = "" // Keep known country/province for diagnostics, never authorize.
	}
	result := "generation_failed"
	var credentialID uint
	defer func() {
		if credentialID > 0 {
			if err := store.RecordVisit(c.Request.Context(), distribution.Visit{CredentialID: credentialID, IP: c.ClientIP(), UA: ua, HWID: hwid, Country: city.Country, CityKey: city.Key, Province: city.Province, City: city.Name, Result: result}); err != nil {
				utils.Warn("记录分发访问失败: %v", err)
			}
		}
	}()
	decision, err := store.Check(c.Request.Context(), c.Param("token"), city, c.ClientIP())
	if err != nil {
		keepQuota = distributionNotice(c, cfg, client, "订阅", "无效的订阅链接", false, nil, "")
		return
	}
	credentialID = decision.Credential.ID
	if geoErr != nil && decision.Credential.Status == "enabled" && !decision.Emergency {
		decision.Result = "location_unavailable"
	}
	if decision.Result != "allowed" {
		result = decision.Result
		noticeCred := decision.Credential
		keepQuota = distributionNotice(c, cfg, client, decision.Credential.Name, distributionDecisionMessage(result, city, cfg), result == "expired", &noticeCred, parsedToken)
		return
	}
	sub := models.Subcription{ID: decision.Credential.SubscriptionID}
	if err := sub.Find(); err != nil ||
		(sub.IPBlacklist != "" && utils.IsIpInCidr(c.ClientIP(), sub.IPBlacklist)) ||
		(sub.IPWhitelist != "" && !utils.IsIpInCidr(c.ClientIP(), sub.IPWhitelist)) {
		result = "resources_unavailable"
		c.String(http.StatusServiceUnavailable, "Subscription resources unavailable")
		return
	}
	intervalHours := distributionUpdateIntervalHours(decision.Credential, now)
	entry, renderErr := renderDistributionCached(c.Request.Context(), c, sub, client, cfg, intervalHours)
	if renderErr != nil {
		if errors.Is(renderErr, errDistributionResourcesUnavailable) {
			result = "resources_unavailable"
			c.String(http.StatusServiceUnavailable, "Subscription resources unavailable")
			return
		}
		c.String(http.StatusServiceUnavailable, "Subscription generation failed; please retry")
		return
	}
	decision, err = store.CommitDelivery(c.Request.Context(), c.Param("token"), city, decision.Credential.SubscriptionID, c.ClientIP())
	if err != nil {
		c.String(http.StatusServiceUnavailable, "Subscription authorization failed; please retry")
		return
	}
	if decision.Result != "allowed" {
		result = decision.Result
		noticeCred := decision.Credential
		keepQuota = distributionNotice(c, cfg, client, decision.Credential.Name, distributionDecisionMessage(result, city, cfg), result == "expired", &noticeCred, parsedToken)
		return
	}
	if finalInterval := distributionUpdateIntervalHours(decision.Credential, now); finalInterval != intervalHours {
		intervalHours = finalInterval
		if client == "surge" || client == "surfboard" {
			if updatedEntry, updateErr := renderDistributionCached(c.Request.Context(), c, sub, client, cfg, finalInterval); updateErr == nil {
				entry = updatedEntry
			}
		}
	}
	contentType := entry.ContentType
	if contentType == "" {
		contentType = subscriptionDefaultContentType(client)
	}
	c.Header("Content-Type", contentType)
	profileName := strings.TrimSpace(decision.Credential.Name)
	if profileName == "" {
		profileName = "订阅"
	}
	c.Header("profile-title", "base64:"+base64.StdEncoding.EncodeToString([]byte(profileName)))
	c.Header("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": profileName + subscriptionFilenameExt(client)}))
	c.Header("Cache-Control", "no-store, private")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("profile-update-interval", strconv.Itoa(intervalHours))
	setDistributionWebPageURL(c, cfg, &decision.Credential, parsedToken)
	if cfg.ExposeExpiry {
		c.Writer.Header().Del("subscription-userinfo")
		if userinfo := distributionExpiryUserinfo(decision.Credential); userinfo != "" {
			c.Header("subscription-userinfo", userinfo)
		}
	} else if sub.RefreshUsageOnRequest {
		// Traffic follows the resource pool; expiry belongs to this recipient,
		// not the airport. Never recreate a header when usage display is off.
		liveUsage := computeLiveSubscriptionUsageHeader(sub, client)
		usage := regexp.MustCompile(`(?:^|;\s*)expire=\d+`).ReplaceAllString(liveUsage, "")
		if !decision.Credential.Permanent && decision.Credential.ExpiresAt != nil {
			usage += "; expire=" + strconv.FormatInt(decision.Credential.ExpiresAt.Unix(), 10)
		}
		c.Header("subscription-userinfo", strings.Trim(usage, "; "))
	} else {
		c.Writer.Header().Del("subscription-userinfo")
	}
	if decision.Emergency {
		result = "emergency_allowed"
	} else {
		result = "allowed"
	}
	_, _ = subcache.WriteBytes(c.Writer, c.Request, entry)
	keepQuota = true
}

func distributionSurgeOrigin(c *gin.Context, cfg distribution.Settings) string {
	if cfg.Domain != "" {
		return "https://" + cfg.Domain
	}
	if c != nil && c.Request != nil {
		return "https://" + c.Request.Host
	}
	return ""
}

func buildDistributionCacheKey(c *gin.Context, sub models.Subcription, client string, cfg distribution.Settings, intervalHours int) subcache.Key {
	extraParts := []string{
		"domain=" + cfg.Domain,
		"portal=" + cfg.PortalURL,
	}
	if (client == "surge" || client == "surfboard") && c != nil && c.Request != nil {
		extraParts = append(extraParts,
			"surge="+distributionSurgeOrigin(c, cfg)+c.Request.URL.RequestURI(),
			"iv="+strconv.Itoa(intervalHours),
		)
	}
	if isConvertedClientType(client) {
		extraParts = append(extraParts, "substore="+subStoreCacheSig())
	}
	return subcache.Key{
		Namespace:   fmt.Sprintf("dist:%d", sub.ID),
		SubID:       sub.ID,
		ClientType:  client,
		TemplateSig: templateSigForConfig(sub.Config, client),
		Extra:       strings.Join(extraParts, "|"),
	}
}

func renderDistributionCached(ctx context.Context, c *gin.Context, sub models.Subcription, client string, cfg distribution.Settings, intervalHours int) (*subcache.Entry, error) {
	key := buildDistributionCacheKey(c, sub, client, cfg, intervalHours)
	entry, _, err := subcache.GetOrRender(ctx, key, func(renderCtx context.Context) (subcache.RenderResult, error) {
		prepared, ok := distributionPrepared(c, client, sub.ID)
		if !ok {
			return subcache.RenderResult{}, errDistributionResourcesUnavailable
		}
		recordSubscriptionAirportIDs(sub.ID, prepared.Subscription.Nodes)
		prepared.Subscription.UpdateInterval = intervalHours
		prepared.Subscription.RefreshUsageOnRequest = false
		setDistributionName(&prepared, sub.Name)

		renderRes, err := renderPreparedToCacheResult(renderCtx, c, prepared)
		if err != nil || !validDistributionOutput(renderRes.Body, client) {
			return subcache.RenderResult{}, errDistributionGenerationFailed
		}
		body, policyErr := distributionBodyPolicyWithInterval(c, renderRes.Body, client, cfg, intervalHours)
		if policyErr != nil {
			return subcache.RenderResult{}, errDistributionGenerationFailed
		}
		if (client == "clash" || client == "mihomo") && cfg.Domain != "" {
			body = []byte(readableClashYAML(body))
		}
		return subcache.RenderResult{
			ContentType: renderRes.ContentType,
			Body:        body,
		}, nil
	})
	return entry, err
}

func validDistributionOutput(body []byte, client string) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		return false
	}
	switch client {
	case "clash", "mihomo", "stash", "egern":
		var cfg struct {
			Proxies []map[string]any `yaml:"proxies"`
		}
		if yaml.Unmarshal(body, &cfg) != nil {
			return false
		}
		return distributionHasProxy(cfg.Proxies)
	case "v2ray", "shadowrocket":
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(body)))
		return err == nil && distributionHasLink(decoded)
	case "uri", "v2ray-uri":
		return distributionHasLink(body)
	case "surge", "surfboard":
		return regexp.MustCompile(`(?im)^[^\r\n=]+?=\s*(?:ss|shadowsocks|vmess|vless|trojan|socks5|http|snell|hysteria2|tuic)\s*,\s*[^,\s]+\s*,\s*\d+`).Match(body)
	case "loon":
		return regexp.MustCompile(`(?im)^[^\r\n=]+?=\s*(?:(?:ss|shadowsocks|shadowsocksr|vmess|vless|trojan|socks5(?:-tls)?|https?|snell|hysteria2|tuic|anytls)\s*,\s*[^,\s]+\s*,\s*\d+|wireguard\s*,)`).Match(body)
	case "quanx":
		return regexp.MustCompile(`(?im)^(?:shadowsocks|vmess|vless|trojan|socks5|http)\s*=\s*[^,\s]+:\d+\s*,`).Match(body)
	case "sing-box":
		var cfg struct {
			Outbounds []map[string]any `json:"outbounds"`
		}
		return json.Unmarshal(body, &cfg) == nil && distributionHasProxy(cfg.Outbounds)
	case "json":
		var proxies []map[string]any
		return json.Unmarshal(body, &proxies) == nil && distributionHasProxy(proxies)
	default:
		return false
	}
}

func distributionHasProxy(proxies []map[string]any) bool {
	for _, p := range proxies {
		kind, _ := p["type"].(string)
		server, _ := p["server"].(string)
		if server != "" && kind != "" && kind != "direct" && kind != "reject" && kind != "block" && kind != "selector" && kind != "urltest" {
			return true
		}
	}
	return false
}
func distributionHasLink(body []byte) bool {
	for _, line := range strings.Split(string(body), "\n") {
		p, err := protocol.LinkToProxy(protocol.Urls{Url: strings.TrimSpace(line)}, protocol.OutputConfig{})
		if err == nil && p.Server != "" {
			return true
		}
	}
	return false
}
func distributionDirectRule(body []byte, client, domain string) ([]byte, error) {
	if domain == "" {
		return body, nil
	}
	switch client {
	case "clash", "mihomo":
		var cfg map[string]any
		if err := yaml.Unmarshal(body, &cfg); err != nil {
			return nil, err
		}
		rules, _ := cfg["rules"].([]any)
		cfg["rules"] = append([]any{"DOMAIN," + domain + ",DIRECT"}, rules...)
		return yaml.Marshal(cfg)
	case "surge":
		text := string(body)
		rule := "DOMAIN," + domain + ",DIRECT\n"
		if strings.Contains(text, "[Rule]") {
			text = strings.Replace(text, "[Rule]", "[Rule]\n"+rule, 1)
		} else {
			text += "\n[Rule]\n" + rule
		}
		return []byte(text), nil
	case "sing-box", "singbox":
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var cfg map[string]any
		if err := dec.Decode(&cfg); err != nil {
			return nil, err
		}
		if cfg == nil {
			return body, nil
		}
		outbounds, _ := cfg["outbounds"].([]any)
		directTag := ""
		for _, item := range outbounds {
			outbound, ok := item.(map[string]any)
			if !ok {
				continue
			}
			kind, _ := outbound["type"].(string)
			tag, _ := outbound["tag"].(string)
			if kind == "direct" && strings.TrimSpace(tag) != "" {
				directTag = tag
				break
			}
		}
		if directTag == "" {
			return body, nil
		}
		var route map[string]any
		if existing, exists := cfg["route"]; exists && existing != nil {
			var ok bool
			route, ok = existing.(map[string]any)
			if !ok {
				return body, nil
			}
		} else {
			route = make(map[string]any)
		}
		rules, _ := route["rules"].([]any)
		rule := map[string]any{
			"domain":   []string{domain},
			"outbound": directTag,
		}
		route["rules"] = append([]any{rule}, rules...)
		cfg["route"] = route
		return json.Marshal(cfg)
	default:
		return body, nil // node-only formats cannot express routing policy
	}
}

var _ gin.ResponseWriter = (*distributionBuffer)(nil)
