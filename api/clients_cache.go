package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sublink/cache"
	"sublink/models"
	"sublink/node"
	"sublink/node/protocol"
	"sublink/services/decoy"
	"sublink/services/subcache"
	"sublink/services/substore"
	"sync"

	"github.com/gin-gonic/gin"
)

type subAirportIDsEntry struct {
	version    uint64
	airportIDs []int
}

var (
	subAirportIDsMu    sync.RWMutex
	subAirportIDsCache = make(map[int]subAirportIDsEntry)
)

func resetSubscriptionAirportIDsCacheForTest() {
	subAirportIDsMu.Lock()
	subAirportIDsCache = make(map[int]subAirportIDsEntry)
	subAirportIDsMu.Unlock()
}

func extractNodeAirportIDs(nodes []models.Node) []int {
	seen := make(map[int]struct{})
	for _, n := range nodes {
		if n.Source != "manual" && n.SourceID > 0 {
			seen[n.SourceID] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	ids := make([]int, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

func recordSubscriptionAirportIDs(subID int, nodes []models.Node) []int {
	ids := extractNodeAirportIDs(nodes)
	if subID <= 0 {
		return ids
	}
	ver := cache.GetSubscriptionRenderVersion()
	subAirportIDsMu.Lock()
	subAirportIDsCache[subID] = subAirportIDsEntry{
		version:    ver,
		airportIDs: ids,
	}
	subAirportIDsMu.Unlock()
	return ids
}

func lookupSubscriptionAirportIDs(subID int) ([]int, bool) {
	if subID <= 0 {
		return nil, false
	}
	ver := cache.GetSubscriptionRenderVersion()
	subAirportIDsMu.RLock()
	entry, ok := subAirportIDsCache[subID]
	subAirportIDsMu.RUnlock()
	if !ok || entry.version != ver {
		return nil, false
	}
	return entry.airportIDs, true
}

func syntheticUsageNodesFromAirportIDs(airportIDs []int) []models.Node {
	if len(airportIDs) == 0 {
		return nil
	}
	nodes := make([]models.Node, 0, len(airportIDs))
	for _, id := range airportIDs {
		nodes = append(nodes, models.Node{
			Source:   "airport",
			SourceID: id,
		})
	}
	return nodes
}

// computeLiveSubscriptionUsageHeader 在缓存命中时无需重新执行 sub.GetSub，直接按缓存的机场 ID 列表刷新并计算流量头。
func computeLiveSubscriptionUsageHeader(sub models.Subcription, clientType string) string {
	airportIDs, ok := lookupSubscriptionAirportIDs(sub.ID)
	if !ok {
		prepared, okSub := buildPreparedResponseFromSubscription(sub, clientType, 0)
		if okSub {
			airportIDs = recordSubscriptionAirportIDs(sub.ID, prepared.Subscription.Nodes)
		}
	}
	usageNodes := syntheticUsageNodesFromAirportIDs(airportIDs)
	node.RefreshUsageForSubscriptionNodes(usageNodes)
	return getSubscriptionUsage(usageNodes)
}

func subscriptionFilenameExt(clientType string) string {
	switch strings.ToLower(strings.TrimSpace(clientType)) {
	case "clash", "mihomo", "stash", "clashmeta", "clash-meta", "egern":
		return ".yaml"
	case "surge", "surfboard", "loon", "quanx", "qx":
		return ".conf"
	case "sing-box", "singbox", "json":
		return ".json"
	case "v2ray", "uri", "v2ray-uri":
		return ".txt"
	default:
		if substore.IsSupportedTarget(clientType) {
			return "." + extensionForConvertedClient(clientType)
		}
		return ".txt"
	}
}

func subscriptionDefaultContentType(clientType string) string {
	switch strings.ToLower(strings.TrimSpace(clientType)) {
	case "v2ray":
		return "text/html; charset=utf-8"
	case "sing-box", "singbox", "json":
		return "application/json; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

func isConvertedClientType(clientType string) bool {
	switch strings.ToLower(strings.TrimSpace(clientType)) {
	case "clash", "mihomo", "surge", "v2ray":
		return false
	case "uri", "v2ray-uri":
		return true
	default:
		return substore.IsSupportedTarget(clientType)
	}
}

func templateSigForConfig(configJSON string, clientType string) string {
	lower := strings.ToLower(strings.TrimSpace(clientType))
	if lower == "v2ray" {
		return ""
	}
	var cfg protocol.OutputConfig
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return ""
	}
	if lower == "surge" {
		return subcache.TemplateFileSig(cfg.Surge)
	}
	return subcache.TemplateFileSig(cfg.Clash)
}

func subStoreCacheSig() string {
	cfg, _ := substore.EffectiveConfig()
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return "off"
	}
	targets := make([]string, len(cfg.AllowedTargets))
	copy(targets, cfg.AllowedTargets)
	sort.Strings(targets)
	return fmt.Sprintf("on|%s|%s", cfg.BaseURL, strings.Join(targets, ","))
}

func resolveSurgeManagedOrigin(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	host := c.Request.Host
	domain := "http://" + host
	if c.Request.TLS != nil {
		domain = "https://" + host
	}
	if proto := c.Request.Header.Get("X-Forwarded-Proto"); proto != "" {
		domain = proto + "://" + host
	}
	if systemDomain, _ := models.GetSetting("system_domain"); systemDomain != "" {
		domain = systemDomain
	}
	return domain
}

func buildNormalCacheKey(c *gin.Context, sub models.Subcription, clientType string) subcache.Key {
	var extraParts []string
	if clientType == "surge" && c != nil && c.Request != nil {
		extraParts = append(extraParts,
			"surge="+resolveSurgeManagedOrigin(c)+c.Request.URL.String(),
			"iv="+strconv.Itoa(resolveSubscriptionUpdateIntervalHours(sub.UpdateInterval)),
		)
	}
	if isConvertedClientType(clientType) {
		extraParts = append(extraParts, "substore="+subStoreCacheSig())
	}
	return subcache.Key{
		Namespace:   "normal",
		SubID:       sub.ID,
		ClientType:  clientType,
		TemplateSig: templateSigForConfig(sub.Config, clientType),
		Extra:       strings.Join(extraParts, "|"),
	}
}

func buildDecoyCacheKey(c *gin.Context, originalSub models.Subcription, clientType string, decision *decoy.Decision) subcache.Key {
	tplConfig := originalSub.Config
	if decision.TargetType == models.DecoyTargetSubscription && decision.TargetSubscriptionID > 0 {
		targetSub := models.Subcription{ID: decision.TargetSubscriptionID}
		if err := targetSub.Find(); err == nil && strings.TrimSpace(targetSub.Config) != "" {
			tplConfig = targetSub.Config
		}
	}
	extraParts := []string{
		"name=" + originalSub.Name,
		"iv=" + strconv.Itoa(decision.UpdateIntervalHours),
		"tt=" + decision.TargetType,
		"tid=" + strconv.Itoa(decision.TargetSubscriptionID),
	}
	if clientType == "surge" && c != nil && c.Request != nil {
		extraParts = append(extraParts, "surge="+resolveSurgeManagedOrigin(c)+c.Request.URL.String())
	}
	if isConvertedClientType(clientType) {
		extraParts = append(extraParts, "substore="+subStoreCacheSig())
	}
	return subcache.Key{
		Namespace:   fmt.Sprintf("decoy:%d", decision.RuleID),
		SubID:       originalSub.ID,
		ClientType:  clientType,
		TemplateSig: templateSigForConfig(tplConfig, clientType),
		Extra:       strings.Join(extraParts, "|"),
	}
}

type cachedRenderError struct {
	Status      int
	ContentType string
	Body        []byte
}

func (e *cachedRenderError) Error() string {
	return fmt.Sprintf("subscription render failed with status %d", e.Status)
}

type renderCaptureWriter struct {
	gin.ResponseWriter
	headers http.Header
	body    bytes.Buffer
	status  int
	written bool
}

func (w *renderCaptureWriter) Header() http.Header { return w.headers }
func (w *renderCaptureWriter) WriteHeader(code int) {
	if !w.written {
		w.status = code
		w.written = true
	}
}
func (w *renderCaptureWriter) WriteHeaderNow() { w.written = true }
func (w *renderCaptureWriter) Write(b []byte) (int, error) {
	if !w.written {
		w.status = http.StatusOK
		w.written = true
	}
	return w.body.Write(b)
}
func (w *renderCaptureWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func (w *renderCaptureWriter) Status() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}
func (w *renderCaptureWriter) Size() int {
	if !w.written {
		return -1
	}
	return w.body.Len()
}
func (w *renderCaptureWriter) Written() bool { return w.written }
func (w *renderCaptureWriter) Flush()        { w.written = true }

// renderPreparedToCacheResult 在隔离的 gin.Context 中执行渲染（始终以 GET 产出未压缩原文），
// 供 subcache 统一缓存与预压缩 Gzip；非 200 状态返回 *cachedRenderError 避免错误响应进入缓存。
func renderPreparedToCacheResult(ctx context.Context, src *gin.Context, prepared preparedClientResponse) (subcache.RenderResult, error) {
	capture := &renderCaptureWriter{
		headers: make(http.Header),
		status:  http.StatusOK,
	}
	simCtx, _ := gin.CreateTestContext(capture)
	if src != nil && src.Request != nil {
		cloned := src.Request.Clone(ctx)
		cloned.Method = http.MethodGet
		cloned.Header.Del("Accept-Encoding")
		simCtx.Request = cloned
	} else {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
		simCtx.Request = req
	}
	// 用量头在缓存层外按每次请求实时计算，避免缓存渲染期间重复触发机场流量刷新。
	prepared.Subscription.RefreshUsageOnRequest = false
	dispatchPreparedClientResponse(simCtx, prepared)

	status := capture.Status()
	contentType := capture.headers.Get("Content-Type")
	if contentType == "" {
		contentType = subscriptionDefaultContentType(prepared.ClientType)
	}
	if status != http.StatusOK {
		return subcache.RenderResult{}, &cachedRenderError{
			Status:      status,
			ContentType: contentType,
			Body:        append([]byte(nil), capture.body.Bytes()...),
		}
	}
	return subcache.RenderResult{
		ContentType: contentType,
		Body:        capture.body.Bytes(),
	}, nil
}

// serveCachedSubscriptionResponse 在 /c/ 与 /paraspace/* 热路径上接入 subcache + 预压缩 Gzip：
// 缓存命中时直接跳过 sub.GetSub()、节点编排、Goja 与 YAML/Gzip 序列化；同时保持全部实时动态头与诱饵隔离。
func serveCachedSubscriptionResponse(c *gin.Context, sub models.Subcription, clientType string, shareID int, decision *decoy.Decision) {
	subName := sub.Name
	setResolvedSubscriptionName(c, subName)
	if testGetClientAfterResolveSubscriptionNameHook != nil {
		testGetClientAfterResolveSubscriptionNameHook(c)
	}
	c.Set("shareID", shareID)
	c.Set("subname", subName)

	isDecoy := decision != nil
	if isDecoy {
		c.Set(decoy.ContextKeyRuleID, decision.RuleID)
		c.Set(decoy.ContextKeyLabel, decision.Label)
	}

	filename := subName + subscriptionFilenameExt(clientType)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+url.QueryEscape(filename))

	if clientType == "clash" || clientType == "mihomo" {
		intervalHours := resolveSubscriptionUpdateIntervalHours(sub.UpdateInterval)
		if isDecoy && decision.UpdateIntervalHours > 0 {
			intervalHours = resolveSubscriptionUpdateIntervalHours(decision.UpdateIntervalHours)
		}
		c.Writer.Header().Set("profile-update-interval", strconv.Itoa(intervalHours))
		c.Writer.Header().Set("profile-title", url.QueryEscape(subName))
	} else if isDecoy && decision.UpdateIntervalHours > 0 {
		c.Writer.Header().Set("profile-update-interval", strconv.Itoa(resolveSubscriptionUpdateIntervalHours(decision.UpdateIntervalHours)))
	}

	// HEAD 请求仅计算响应头，不渲染或下发响应体
	if c.Request.Method == http.MethodHead {
		if !isDecoy && sub.RefreshUsageOnRequest {
			c.Writer.Header().Set("subscription-userinfo", computeLiveSubscriptionUsageHeader(sub, clientType))
		} else {
			c.Writer.Header().Del("subscription-userinfo")
		}
		c.Writer.Header().Set("Content-Type", subscriptionDefaultContentType(clientType))
		return
	}

	var cacheKey subcache.Key
	if isDecoy {
		cacheKey = buildDecoyCacheKey(c, sub, clientType, decision)
	} else {
		cacheKey = buildNormalCacheKey(c, sub, clientType)
	}

	entry, _, err := subcache.GetOrRender(c.Request.Context(), cacheKey, func(renderCtx context.Context) (subcache.RenderResult, error) {
		var prepared preparedClientResponse
		if isDecoy {
			decoySub := decoy.ResolveTarget(decision, sub, clientType)
			prepared = buildPreparedDecoyResponse(decoySub, subName, clientType, shareID, decision.UpdateIntervalHours)
		} else {
			var ok bool
			prepared, ok = buildPreparedResponseFromSubscription(sub, clientType, shareID)
			if !ok {
				return subcache.RenderResult{}, &cachedRenderError{
					Status:      http.StatusInternalServerError,
					ContentType: "text/plain; charset=utf-8",
					Body:        []byte("读取错误"),
				}
			}
			recordSubscriptionAirportIDs(sub.ID, prepared.Subscription.Nodes)
		}
		return renderPreparedToCacheResult(renderCtx, c, prepared)
	})
	if err != nil {
		var renderErr *cachedRenderError
		if errors.As(err, &renderErr) {
			if renderErr.ContentType != "" {
				c.Writer.Header().Set("Content-Type", renderErr.ContentType)
			}
			c.Data(renderErr.Status, renderErr.ContentType, renderErr.Body)
			return
		}
		c.String(http.StatusInternalServerError, err.Error())
		return
	}

	if !isDecoy && sub.RefreshUsageOnRequest {
		c.Writer.Header().Set("subscription-userinfo", computeLiveSubscriptionUsageHeader(sub, clientType))
	} else {
		c.Writer.Header().Del("subscription-userinfo")
	}

	_, _ = subcache.WriteBytes(c.Writer, c.Request, entry)
}
