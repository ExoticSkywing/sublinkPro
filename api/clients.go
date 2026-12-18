package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sublink/models"
	"sublink/node"
	"sublink/node/protocol"
	"sublink/services/decoy"
	"sublink/services/distribution"
	"sublink/services/substore"
	"sublink/utils"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
)

const subscriptionNameContextKey = "resolvedSubscriptionName"

const (
	defaultSubscriptionUpdateIntervalHours = 24
	maxSubscriptionUpdateIntervalHours     = 8760
)

type clientResponseMode int

const (
	clientResponseNormal clientResponseMode = iota
	clientResponseSyntheticFallback
)

type fallbackIdentityPolicy int

const (
	fallbackIdentityOriginalEnvelope fallbackIdentityPolicy = iota
	fallbackIdentitySyntheticEnvelope
)

type preparedClientResponse struct {
	ClientType               string
	Mode                     clientResponseMode
	Subscription             models.Subcription
	SubName                  string
	ShareID                  int
	FallbackName             string
	FallbackIdentity         fallbackIdentityPolicy
	DecoyUpdateIntervalHours int
}

type resolvedPreparedResponse struct {
	Subscription models.Subcription
	SubName      string
}

type mihomoBridgeOutput struct {
	Body     []byte
	Resolved resolvedPreparedResponse
}

const syntheticClashTemplate = `port: 7890
proxies: []
proxy-groups:
  - name: 节点选择
    type: select
    proxies: []
`

const syntheticSurgeTemplate = `[General]

[Proxy]

[Proxy Group]
节点选择 = select
`

var testGetClientAfterResolveSubscriptionNameHook func(*gin.Context)

var (
	syntheticTemplateOnce sync.Once
	syntheticClashPath    string
	syntheticSurgePath    string
	syntheticTemplateErr  error
)

func getRemoteSubscription(ctx context.Context, link string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

func setResolvedSubscriptionName(c *gin.Context, subName string) {
	c.Set(subscriptionNameContextKey, subName)
}

func getResolvedSubscriptionName(c *gin.Context) (string, bool) {
	value, ok := c.Get(subscriptionNameContextKey)
	if !ok {
		return "", false
	}

	subName, ok := value.(string)
	if !ok || subName == "" {
		return "", false
	}

	return subName, true
}

func resolvedSubscriptionNameOrWriteError(c *gin.Context) (string, bool) {
	subName, ok := getResolvedSubscriptionName(c)
	if !ok {
		_, _ = c.Writer.WriteString("订阅名为空")
		return "", false
	}

	return subName, true
}

// guardLegacySubscriptionClient 在传统订阅入口（/c/、/paraspace/*）执行统一三步守卫：
// 1. 已知预览/社交爬虫 → 静默空 404；
// 2. 普通人类浏览器（Mozilla/ 且无显式客户端参数）→ 302 跳转至 /；
// 3. 严格代理客户端 UA 白名单校验 → 未命中一律静默空 404（禁止通过 ?clash=1 等参数绕过）。
func guardLegacySubscriptionClient(c *gin.Context) bool {
	if RejectPreviewCrawler(c) {
		return true
	}
	ua := c.GetHeader("User-Agent")
	if strings.HasPrefix(strings.ToLower(ua), "mozilla/") &&
		c.Query("client") == "" && c.Query("clash") == "" && c.Query("flag") == "" && c.Query("target") == "" {
		c.Redirect(http.StatusFound, "/")
		c.Abort()
		return true
	}
	if !distribution.MatchAllowedClientUA(ua) {
		RejectSilentNotFound(c)
		return true
	}
	return false
}

func GetClient(c *gin.Context) {
	if guardLegacySubscriptionClient(c) {
		return
	}
	// 获取协议头
	token := c.Query("token")
	if token == "" {
		utils.Warn("token为空")
		_, _ = c.Writer.WriteString("Not Found")
		return
	}

	clientType := resolveSubscriptionClient(c)
	serveClientByToken(c, clientType, strings.ToLower(token), false)
}

// GetLegacyParaspaceClient 处理旧服务订阅路径: /paraspace/*action (兼容 /paraspace/:group/:token 等任意层级)
func GetLegacyParaspaceClient(c *gin.Context) {
	if guardLegacySubscriptionClient(c) {
		return
	}
	action := strings.Trim(c.Param("action"), "/")
	var token string
	if action != "" {
		parts := strings.Split(action, "/")
		token = parts[len(parts)-1]
	}
	if token == "" {
		token = c.Query("token")
	}
	if token == "" {
		utils.Warn("老系统兼容订阅: token为空")
		_, _ = c.Writer.WriteString("Not Found")
		return
	}

	clientType := resolveSubscriptionClient(c)
	// 兼容老客户端常见参数 (如 ?clash=1)
	if c.Query("clash") != "" {
		clientType = "clash"
	}

	// 禁用 CDN/浏览器缓存，防止多客户端拉取或节点变动时读取到错误缓存
	c.Header("Cache-Control", "no-store, no-cache, must-revalidate")
	c.Header("Pragma", "no-cache")

	serveClientByToken(c, clientType, strings.ToLower(token), true)
}

func evaluateDecoyDecision(c *gin.Context, originalSub models.Subcription, shareID int) *decoy.Decision {
	ip := c.ClientIP()
	ua := c.GetHeader("User-Agent")
	currentLogCount := models.GetSubLogCount(originalSub.ID, shareID, ip)
	decision, matched := decoy.Evaluate(decoy.EvalInput{
		IP:              ip,
		UA:              ua,
		SubscriptionID:  originalSub.ID,
		ShareID:         shareID,
		CurrentLogCount: currentLogCount,
	})
	if !matched || decision == nil {
		return nil
	}
	return decision
}

func serveClientByToken(c *gin.Context, clientType, tokenLower string, allowLegacyParaspaceFallback bool) {
	share, err := models.GetSubscriptionShareByToken(tokenLower)
	if err != nil {
		// 关键容灾兜底：针对老系统公开过渡 Token (ck17dk3zy13x7rkn)，即便数据库记录不存在也兜底映射到 elexfree (ID: 1)
		if allowLegacyParaspaceFallback && strings.EqualFold(tokenLower, "ck17dk3zy13x7rkn") {
			var fallbackSub models.Subcription
			fallbackSub.ID = 1
			if findErr := fallbackSub.Find(); findErr == nil {
				decision := evaluateDecoyDecision(c, fallbackSub, 0)
				serveCachedSubscriptionResponse(c, fallbackSub, clientType, 0, decision)
				return
			}
		}
		utils.Warn("无效的分享token: %s", tokenLower)
		prepared := buildSyntheticFallbackResponse(clientType, "无效的分享链接")
		setResolvedSubscriptionName(c, prepared.SubName)
		if testGetClientAfterResolveSubscriptionNameHook != nil {
			testGetClientAfterResolveSubscriptionNameHook(c)
		}
		c.Set("shareID", prepared.ShareID)
		dispatchPreparedClientResponse(c, prepared)
		return
	}

	if share.IsExpired() {
		utils.Warn("分享链接已过期: %s", tokenLower)
		var expiredSub models.Subcription
		expiredSub.ID = share.SubscriptionID
		if err := expiredSub.Find(); err != nil {
			utils.Warn("过期分享关联订阅不存在: %d", share.SubscriptionID)
			prepared := buildSyntheticFallbackResponse(clientType, "订阅不存在")
			setResolvedSubscriptionName(c, prepared.SubName)
			c.Set("shareID", prepared.ShareID)
			dispatchPreparedClientResponse(c, prepared)
			return
		}
		prepared, ok := buildPreparedExpiredShareResponse(expiredSub, clientType, "订阅已过期", share.ID)
		if !ok {
			return
		}
		setResolvedSubscriptionName(c, prepared.SubName)
		c.Set("shareID", prepared.ShareID)
		dispatchPreparedClientResponse(c, prepared)
		return
	}

	var sub models.Subcription
	sub.ID = share.SubscriptionID
	if err := sub.Find(); err != nil {
		utils.Warn("订阅不存在: %d", share.SubscriptionID)
		prepared := buildSyntheticFallbackResponse(clientType, "订阅不存在")
		setResolvedSubscriptionName(c, prepared.SubName)
		c.Set("shareID", prepared.ShareID)
		dispatchPreparedClientResponse(c, prepared)
		return
	}

	// IP 黑白名单检查
	if sub.IPBlacklist != "" && utils.IsIpInCidr(c.ClientIP(), sub.IPBlacklist) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"msg": "IP受限(IP已被加入黑名单)",
		})
		return
	}
	if sub.IPWhitelist != "" && !utils.IsIpInCidr(c.ClientIP(), sub.IPWhitelist) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"msg": "IP受限(您的IP不在允许访问列表)",
		})
		return
	}

	// 异步更新访问统计，避免订阅生成热路径等待数据库写入。
	share.RecordAccessAsync()
	decision := evaluateDecoyDecision(c, sub, share.ID)
	serveCachedSubscriptionResponse(c, sub, clientType, share.ID, decision)
}

func prepareClientResponse(c *gin.Context, clientType, token string) (preparedClientResponse, bool) {
	share, err := models.GetSubscriptionShareByToken(token)
	if err != nil {
		utils.Warn("无效的分享token: %s", token)
		return buildSyntheticFallbackResponse(clientType, "无效的分享链接"), true
	}

	if share.IsExpired() {
		utils.Warn("分享链接已过期: %s", token)
		var expiredSub models.Subcription
		expiredSub.ID = share.SubscriptionID
		if err := expiredSub.Find(); err != nil {
			utils.Warn("过期分享关联订阅不存在: %d", share.SubscriptionID)
			return buildSyntheticFallbackResponse(clientType, "订阅不存在"), true
		}
		return buildPreparedExpiredShareResponse(expiredSub, clientType, "订阅已过期", share.ID)
	}

	var sub models.Subcription
	sub.ID = share.SubscriptionID
	if err := sub.Find(); err != nil {
		utils.Warn("订阅不存在: %d", share.SubscriptionID)
		return buildSyntheticFallbackResponse(clientType, "订阅不存在"), true
	}

	// IP 黑白名单检查
	if sub.IPBlacklist != "" && utils.IsIpInCidr(c.ClientIP(), sub.IPBlacklist) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"msg": "IP受限(IP已被加入黑名单)",
		})
		return preparedClientResponse{}, false
	}
	if sub.IPWhitelist != "" && !utils.IsIpInCidr(c.ClientIP(), sub.IPWhitelist) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"msg": "IP受限(您的IP不在允许访问列表)",
		})
		return preparedClientResponse{}, false
	}

	// 异步更新访问统计，避免订阅生成热路径等待数据库写入。
	share.RecordAccessAsync()
	if prepared, matched := maybeBuildDecoyResponse(c, sub, clientType, share.ID); matched {
		return prepared, true
	}
	prepared, ok := buildPreparedResponseFromSubscription(sub, clientType, share.ID)
	if !ok {
		return preparedClientResponse{}, false
	}
	return prepared, true
}

// maybeBuildDecoyResponse 仅针对传统分享订阅（/c/、/paraspace/*）评估定向诱饵分流规则。
// 命中时直接构造诱饵响应（不重载原订阅节点），并向 gin.Context 写入日志打标键。
func maybeBuildDecoyResponse(c *gin.Context, originalSub models.Subcription, clientType string, shareID int) (preparedClientResponse, bool) {
	ip := c.ClientIP()
	ua := c.GetHeader("User-Agent")
	currentLogCount := models.GetSubLogCount(originalSub.ID, shareID, ip)
	decision, matched := decoy.Evaluate(decoy.EvalInput{
		IP:              ip,
		UA:              ua,
		SubscriptionID:  originalSub.ID,
		ShareID:         shareID,
		CurrentLogCount: currentLogCount,
	})
	if !matched || decision == nil {
		return preparedClientResponse{}, false
	}
	c.Set(decoy.ContextKeyRuleID, decision.RuleID)
	c.Set(decoy.ContextKeyLabel, decision.Label)
	decoySub := decoy.ResolveTarget(decision, originalSub, clientType)
	return buildPreparedDecoyResponse(decoySub, originalSub.Name, clientType, shareID, decision.UpdateIntervalHours), true
}

// buildPreparedDecoyResponse 直接使用诱饵解析后的节点与模板构造响应，严禁调用 GetSub() 重载原订阅节点。
func buildPreparedDecoyResponse(decoySub models.Subcription, originalSubName, clientType string, shareID, updateIntervalHours int) preparedClientResponse {
	decoySub.Name = originalSubName
	decoySub.RefreshUsageOnRequest = false
	if updateIntervalHours > 0 {
		decoySub.UpdateInterval = updateIntervalHours
	}
	if strings.TrimSpace(decoySub.Config) == "" || !json.Valid([]byte(decoySub.Config)) {
		if fallbackCfg, err := buildSyntheticFallbackConfig(); err == nil {
			decoySub.Config = fallbackCfg
		}
	}
	return preparedClientResponse{
		ClientType:               clientType,
		Mode:                     clientResponseNormal,
		Subscription:             decoySub,
		SubName:                  originalSubName,
		ShareID:                  shareID,
		FallbackIdentity:         fallbackIdentityOriginalEnvelope,
		DecoyUpdateIntervalHours: updateIntervalHours,
	}
}

func resolveExplicitSubscriptionClient(c *gin.Context) string {
	for _, param := range []string{"client", "target", "flag"} {
		candidate := strings.ToLower(strings.TrimSpace(c.Query(param)))
		if candidate == "" {
			continue
		}
		switch candidate {
		case "clash", "mihomo", "surge", "v2ray", "uri", "v2ray-uri":
			return candidate
		}
		if substore.IsSupportedTarget(candidate) {
			return candidate
		}
	}
	return ""
}

func resolveAutoSubStoreClient(target, fallback string) string {
	subStoreCfg, _ := substore.EffectiveConfig()
	if subStoreCfg.AllowsTarget(target) {
		return target
	}
	return fallback
}

func resolveSubscriptionClient(c *gin.Context) string {
	if explicit := resolveExplicitSubscriptionClient(c); explicit != "" {
		return explicit
	}

	userAgent := c.GetHeader("User-Agent")
	if userAgent == "" {
		fmt.Println("User-Agent为空")
	}
	lowerUA := strings.ToLower(userAgent)
	for _, client := range []string{"stash", "egern"} {
		if strings.Contains(lowerUA, client) {
			return resolveAutoSubStoreClient(client, "clash")
		}
	}
	for _, client := range []string{"clash", "mihomo", "flclash", "bettbox"} {
		if strings.Contains(lowerUA, client) {
			return "clash"
		}
	}
	if strings.Contains(lowerUA, "surge") {
		return "surge"
	}
	if strings.Contains(lowerUA, "loon") {
		return "loon"
	}

	return "v2ray"
}

func dispatchPreparedClientResponse(c *gin.Context, prepared preparedClientResponse) {
	switch prepared.ClientType {
	case "clash", "mihomo":
		renderPreparedClash(c, prepared)
	case "surge":
		renderPreparedSurge(c, prepared)
	case "uri", "v2ray-uri":
		renderPreparedConvertedClient(c, prepared)
	default:
		if substore.IsSupportedTarget(prepared.ClientType) {
			renderPreparedConvertedClient(c, prepared)
			return
		}
		renderPreparedV2ray(c, prepared)
	}
}

func buildSyntheticFallbackResponse(clientType, message string) preparedClientResponse {
	config, err := buildSyntheticFallbackConfig()
	if err != nil {
		utils.Warn("构造 synthetic fallback 配置失败: %v", err)
	}
	sub := models.Subcription{
		Name:                  message,
		Config:                config,
		Nodes:                 buildSyntheticErrorNodes(message),
		RefreshUsageOnRequest: false,
	}
	return preparedClientResponse{
		ClientType:       clientType,
		Mode:             clientResponseSyntheticFallback,
		Subscription:     sub,
		SubName:          sub.Name,
		FallbackName:     message,
		FallbackIdentity: fallbackIdentitySyntheticEnvelope,
	}
}

func buildSyntheticErrorNodes(message string) []models.Node {
	link := buildSyntheticErrorLink(message)
	return []models.Node{{
		ID:       -1,
		Name:     message,
		LinkName: message,
		Link:     link,
		Protocol: "ss",
		Source:   "manual",
		SourceID: 0,
	}}
}

func buildSyntheticErrorLink(message string) string {
	link := protocol.EncodeSSURL(protocol.Ss{
		Name:   message,
		Server: "placeholder.invalid",
		Port:   80,
		Param: protocol.Param{
			Cipher:   "aes-128-gcm",
			Password: "placeholder",
		},
	})
	return strings.Replace(link, "#"+url.QueryEscape(message), "#"+message, 1)
}

func buildSyntheticFallbackConfig() (string, error) {
	clashPath, surgePath, err := getSyntheticTemplatePaths()
	if err != nil {
		return "", err
	}

	config := map[string]string{
		"clash": clashPath,
		"surge": surgePath,
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return "", err
	}

	return string(encoded), nil
}

func getSyntheticTemplatePaths() (string, string, error) {
	syntheticTemplateOnce.Do(func() {
		syntheticClashPath, syntheticTemplateErr = writeSyntheticTemplateFile("synthetic-clash-*.yaml", syntheticClashTemplate)
		if syntheticTemplateErr != nil {
			return
		}
		syntheticSurgePath, syntheticTemplateErr = writeSyntheticTemplateFile("synthetic-surge-*.conf", syntheticSurgeTemplate)
	})

	return syntheticClashPath, syntheticSurgePath, syntheticTemplateErr
}

func writeSyntheticTemplateFile(pattern, content string) (string, error) {
	file, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	if _, err := file.WriteString(content); err != nil {
		return "", err
	}

	return file.Name(), nil
}

func buildPreparedResponseFromSubscription(sub models.Subcription, clientType string, shareID int) (preparedClientResponse, bool) {
	preparedSub := sub
	materializeClientType := clientType
	if substore.IsSupportedTarget(clientType) || clientType == "uri" || clientType == "v2ray-uri" || clientType == "mihomo" {
		materializeClientType = "clash"
	}
	if err := preparedSub.GetSub(materializeClientType); err != nil {
		return preparedClientResponse{}, false
	}
	return preparedClientResponse{
		ClientType:       clientType,
		Mode:             clientResponseNormal,
		Subscription:     preparedSub,
		SubName:          preparedSub.Name,
		ShareID:          shareID,
		FallbackIdentity: fallbackIdentityOriginalEnvelope,
	}, true
}

func buildPreparedExpiredShareResponse(sub models.Subcription, clientType, message string, shareID int) (preparedClientResponse, bool) {
	prepared, ok := buildPreparedResponseFromSubscription(sub, clientType, shareID)
	if !ok {
		return preparedClientResponse{}, false
	}
	prepared.Mode = clientResponseSyntheticFallback
	prepared.FallbackName = message
	prepared.FallbackIdentity = fallbackIdentityOriginalEnvelope
	return prepared, true
}

func applyPreparedResponseMode(prepared preparedClientResponse) resolvedPreparedResponse {
	sub := prepared.Subscription
	subName := prepared.SubName

	switch prepared.Mode {
	case clientResponseSyntheticFallback:
		sub.Nodes = buildSyntheticErrorNodes(prepared.FallbackName)
		sub.RefreshUsageOnRequest = false
		if prepared.FallbackIdentity == fallbackIdentitySyntheticEnvelope {
			sub.Name = prepared.FallbackName
			subName = prepared.FallbackName
		}
	}

	return resolvedPreparedResponse{
		Subscription: sub,
		SubName:      subName,
	}
}

// buildNodeExportName 计算节点导出到客户端时使用的最终名称。
// 原来在 buildRenamedNodeLink 内部直接计算并写回链接；现在先拆出名称计算，
// 让导出阶段可以先规划最终名称，再用同一个结果重写链接和代理组引用。
// 这里只保留现有命名规则语义：无模板时使用节点有效名，有模板时按模板渲染。
func buildNodeExportName(node models.Node, processedLinkName, nodeNameRule, link string, index int) string {
	return models.BuildNodeExportName(node, processedLinkName, nodeNameRule, protocol.GetProtocolFromLink(link), index, 0)
}

func buildRenamedNodeLink(node models.Node, processedLinkName, nodeNameRule, link string, index int) string {
	newName := buildNodeExportName(node, processedLinkName, nodeNameRule, link, index)
	return utils.RenameNodeLink(link, newName)
}

func buildClientNodeNamePlan(sub models.Subcription) models.NodeNamePlan {
	return models.BuildNodeNamePlan(sub.Nodes, sub.NodeNamePreprocess, sub.NodeNameRule, protocol.GetProtocolFromLink)
}

// buildClashNodeNameMap 预先计算每个节点最终可引用的代理名称。
// 后续节点链接重命名、代理组和 dialer-proxy 都复用这张表，保证引用名称一致。
func buildClashNodeNameMap(sub models.Subcription) map[int]string {
	return buildClientNodeNamePlan(sub).NodeNameMap
}

func addDialerProxyNameAlias(aliasToFinal map[string]string, conflicts map[string]bool, alias, finalName string) {
	alias = strings.TrimSpace(alias)
	finalName = strings.TrimSpace(finalName)
	if alias == "" || finalName == "" || conflicts[alias] {
		return
	}
	if existing, exists := aliasToFinal[alias]; exists && existing != finalName {
		delete(aliasToFinal, alias)
		conflicts[alias] = true
		return
	}
	aliasToFinal[alias] = finalName
}

func buildDialerProxyNameMap(nodes []models.Node, nodeNameMap map[int]string) map[string]string {
	aliasToFinal := make(map[string]string)
	conflicts := make(map[string]bool)
	for _, n := range nodes {
		finalName := nodeNameMap[n.ID]
		addDialerProxyNameAlias(aliasToFinal, conflicts, finalName, finalName)
		addDialerProxyNameAlias(aliasToFinal, conflicts, n.EffectiveName(), finalName)
		addDialerProxyNameAlias(aliasToFinal, conflicts, n.Name, finalName)
		addDialerProxyNameAlias(aliasToFinal, conflicts, n.LinkName, finalName)
	}
	return aliasToFinal
}

func normalizeDialerProxyName(name string, dialerProxyNameMap map[string]string) string {
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return ""
	}
	if finalName, ok := dialerProxyNameMap[trimmedName]; ok {
		return finalName
	}
	return trimmedName
}

func resolveClashDialerProxy(node models.Node, finalNodeName string, chainNodeDialerMap map[string]string, targetNodeDialerMap map[int]string, dialerProxyNameMap map[string]string) string {
	dialerProxy := strings.TrimSpace(node.DialerProxyName)
	if chainDialer, exists := chainNodeDialerMap[finalNodeName]; exists {
		dialerProxy = chainDialer
	} else if targetDialer, exists := targetNodeDialerMap[node.ID]; exists {
		dialerProxy = targetDialer
	}
	return normalizeDialerProxyName(dialerProxy, dialerProxyNameMap)
}

func prepareRendererResponse(c *gin.Context, prepared preparedClientResponse) (resolvedPreparedResponse, bool) {
	resolved := applyPreparedResponseMode(prepared)
	sub := resolved.Subscription
	if prepared.Mode == clientResponseSyntheticFallback {
		c.Writer.Header().Set("subscription-userinfo", getSubscriptionUsage(sub.Nodes))
	} else if sub.RefreshUsageOnRequest {
		node.RefreshUsageForSubscriptionNodes(sub.Nodes)
		c.Writer.Header().Set("subscription-userinfo", getSubscriptionUsage(sub.Nodes))
	} else {
		c.Writer.Header().Del("subscription-userinfo")
	}
	if prepared.ClientType == "clash" {
		c.Writer.Header().Set("profile-update-interval", strconv.Itoa(resolveSubscriptionUpdateIntervalHours(sub.UpdateInterval)))
		c.Writer.Header().Set("profile-title", url.QueryEscape(resolved.SubName))
	}
	if prepared.DecoyUpdateIntervalHours > 0 {
		c.Writer.Header().Set("profile-update-interval", strconv.Itoa(resolveSubscriptionUpdateIntervalHours(prepared.DecoyUpdateIntervalHours)))
	}
	c.Set("subname", resolved.SubName)
	if c.Request.Method == "HEAD" {
		return resolved, false
	}
	return resolved, true
}

func resolveSubscriptionUpdateIntervalHours(interval int) int {
	if interval > maxSubscriptionUpdateIntervalHours {
		return maxSubscriptionUpdateIntervalHours
	}
	if interval > 0 {
		return interval
	}
	return defaultSubscriptionUpdateIntervalHours
}

func resolveSubscriptionUpdateIntervalSeconds(interval int) int {
	return resolveSubscriptionUpdateIntervalHours(interval) * 60 * 60
}

func withSurgeManagedConfigInterval(config string, seconds int) string {
	lines := strings.Split(config, "\n")
	for i, line := range lines {
		if !strings.Contains(line, "#!MANAGED-CONFIG") {
			continue
		}

		fields := strings.Fields(line)
		intervalField := fmt.Sprintf("interval=%d", seconds)
		for j, field := range fields {
			if strings.HasPrefix(field, "interval=") {
				fields[j] = intervalField
				lines[i] = strings.Join(fields, " ")
				return strings.Join(lines, "\n")
			}
		}
		fields = append(fields, intervalField)
		lines[i] = strings.Join(fields, " ")
		return strings.Join(lines, "\n")
	}
	return config
}

func GetV2ray(c *gin.Context) {
	subName, ok := resolvedSubscriptionNameOrWriteError(c)
	if !ok {
		return
	}
	var sub models.Subcription
	sub.Name = subName
	if err := sub.Find(); err != nil {
		_, _ = c.Writer.WriteString("找不到这个订阅:" + subName)
		return
	}
	prepared, ok := buildPreparedResponseFromSubscription(sub, "v2ray", 0)
	if !ok {
		_, _ = c.Writer.WriteString("读取错误")
		return
	}
	renderPreparedV2ray(c, prepared)
}

func renderPreparedV2ray(c *gin.Context, prepared preparedClientResponse) {
	resolved, shouldWriteBody := prepareRendererResponse(c, prepared)
	subName := resolved.SubName
	filename := fmt.Sprintf("%s.txt", subName)
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	if !shouldWriteBody {
		return
	}
	sub := resolved.Subscription
	baselist := ""
	nodeNamePlan := buildClientNodeNamePlan(sub)

	for idx, v := range sub.Nodes {
		finalNodeName := nodeNamePlan.NodeNameAt(idx, v.ID)
		nodeLink := utils.RenameNodeLink(v.Link, finalNodeName)
		switch {
		// 如果包含多条节点
		case strings.Contains(v.Link, ","):
			links := strings.Split(v.Link, ",")
			splitNames := nodeNamePlan.SplitNamesAt(idx)
			// 对每个链接应用节点名称模式和重命名规则。
			for i, link := range links {
				linkName := finalNodeName
				if i < len(splitNames) && splitNames[i] != "" {
					linkName = splitNames[i]
				}
				links[i] = utils.RenameNodeLink(link, linkName)
			}
			compatibleLinks := filterV2rayCompatibleLinks(links)
			if len(compatibleLinks) > 0 {
				baselist += strings.Join(compatibleLinks, "\n") + "\n"
			}
			continue
		//如果是订阅转换（以 http:// 或 https:// 开头，但不是HTTP/HTTPS代理节点）
		case (strings.HasPrefix(v.Link, "http://") || strings.HasPrefix(v.Link, "https://")) && !protocol.IsHTTPLink(v.Link):
			resp, err := getRemoteSubscription(c.Request.Context(), v.Link)
			if err != nil {
				utils.Error("Error getting link: %v", err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			nodes := utils.Base64Decode(string(body))
			compatibleLinks := filterV2rayCompatibleLinks(strings.Split(nodes, "\n"))
			if len(compatibleLinks) > 0 {
				baselist += strings.Join(compatibleLinks, "\n") + "\n"
			}
		// 默认
		default:
			if shouldSkipV2rayLink(nodeLink) {
				continue
			}
			baselist += nodeLink + "\n"
		}
	}
	// 执行脚本
	for _, script := range sub.ScriptsWithSort {
		res, err := utils.RunScript(script.Content, baselist, "v2ray")
		if err != nil {
			utils.Error("Script execution failed: %v", err)
			continue
		}
		baselist = res
	}
	_, _ = c.Writer.WriteString(utils.Base64Encode(baselist))
}

func filterV2rayCompatibleLinks(links []string) []string {
	filtered := make([]string, 0, len(links))
	for _, link := range links {
		link = strings.TrimSpace(link)
		if link == "" || shouldSkipV2rayLink(link) {
			continue
		}
		filtered = append(filtered, link)
	}
	return filtered
}

func shouldSkipV2rayLink(link string) bool {
	return !protocol.SupportsClientForLink(link, protocol.ClientV2ray)
}

func GetClash(c *gin.Context) {
	subName, ok := resolvedSubscriptionNameOrWriteError(c)
	if !ok {
		return
	}
	var sub models.Subcription
	sub.Name = subName
	if err := sub.Find(); err != nil {
		_, _ = c.Writer.WriteString("找不到这个订阅:" + subName)
		return
	}
	prepared, ok := buildPreparedResponseFromSubscription(sub, "clash", 0)
	if !ok {
		_, _ = c.Writer.WriteString("读取错误")
		return
	}
	renderPreparedClash(c, prepared)
}

func renderPreparedClash(c *gin.Context, prepared preparedClientResponse) {
	bridge, shouldWriteBody, ok := buildPreparedMihomoYAML(c, prepared)
	if !ok {
		return
	}
	resolved := bridge.Resolved
	subName := resolved.SubName
	filename := fmt.Sprintf("%s.yaml", subName)
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !shouldWriteBody {
		return
	}
	// 脚本和 Sub-Store 共用原始中间 YAML，只在原生订阅写响应时还原国旗。
	_, _ = c.Writer.WriteString(readableClashYAML(bridge.Body))
}

// 匹配双引号标量前的 YAML 属性；分隔处可有换行和行注释。
const yamlBreaks = `\r\n\x{85}\x{2028}\x{2029}`

var clashQuotedProperties = regexp.MustCompile(`^(?:[!&][^ \t` + yamlBreaks + `]*(?:[ \t` + yamlBreaks + `]+|#[^` + yamlBreaks + `]*[` + yamlBreaks + `])+)+"`)

// yaml.v3 会把国旗等字符写成 \UXXXXXXXX。只还原双引号标量里的可打印字符，
// 保留引号和其他转义，避免改写正则、注释或块文本中的字面反斜杠。
func readableClashYAML(data []byte) string {
	if !bytes.Contains(data, []byte(`\U`)) {
		return string(data)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return string(data)
	}

	// yaml.Node 的列按字符计数。按节点顺序推进游标，直接在编码结果上取字节区间。
	pos, line, column := len(data)-len(bytes.TrimPrefix(data, []byte("\uFEFF"))), 1, 1
	offset := func(n *yaml.Node) int {
		for pos < len(data) && (line < n.Line || column < n.Column) {
			r, size := utf8.DecodeRune(data[pos:])
			pos += size
			switch r {
			case '\r':
				if pos < len(data) && data[pos] == '\n' {
					pos++
				}
				fallthrough
			case '\n', '\u0085', '\u2028', '\u2029':
				line, column = line+1, 1
			default:
				column++
			}
		}
		return pos
	}
	var out strings.Builder
	last := 0
	var visit func(*yaml.Node)
	visit = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && n.Style&yaml.DoubleQuotedStyle != 0 {
			i := offset(n)
			if i >= len(data) {
				return
			}
			if data[i] != '"' {
				// 节点可能从锚点或显式标签起始，不要误把脚本注释里的引号当成值。
				prefix := clashQuotedProperties.Find(data[i:])
				if prefix == nil {
					return
				}
				i += len(prefix) - 1
			}
			for i++; i < len(data) && data[i] != '"'; i++ {
				if data[i] != '\\' {
					continue
				}
				i++ // 已转义的反斜杠不会开始新的 Unicode 转义。
				if i+9 > len(data) || data[i] != 'U' {
					continue
				}
				value, err := strconv.ParseUint(string(data[i+1:i+9]), 16, 32)
				if r := rune(value); err == nil && r > 0xffff && unicode.IsPrint(r) {
					if last == 0 {
						out.Grow(len(data))
					}
					out.Write(data[last : i-1])
					out.WriteRune(r)
					last = i + 9
				}
				i += 8
			}
		}
		for _, child := range n.Content {
			visit(child)
		}
	}
	visit(&doc)
	if last == 0 {
		return string(data)
	}
	out.Write(data[last:])
	return out.String()
}

func buildPreparedMihomoYAML(c *gin.Context, prepared preparedClientResponse) (mihomoBridgeOutput, bool, bool) {
	clashPrepared := prepared
	clashPrepared.ClientType = "clash"
	resolved, shouldWriteBody := prepareRendererResponse(c, clashPrepared)
	if !shouldWriteBody {
		return mihomoBridgeOutput{Resolved: resolved}, false, true
	}
	sub := resolved.Subscription
	var urls []protocol.Urls

	// 获取链式代理规则
	chainRules := models.GetEnabledChainRulesBySubscriptionID(sub.ID)

	// 构建节点ID到最终名称的映射（用于链式代理规则解析）
	nodeNamePlan := buildClientNodeNamePlan(sub)
	nodeNameMap := nodeNamePlan.NodeNameMap
	dialerProxyNameMap := buildDialerProxyNameMap(sub.Nodes, nodeNameMap)

	// 收集自定义代理组
	customGroups := models.CollectCustomProxyGroups(chainRules, sub.Nodes, nodeNameMap)

	// ========== 第一阶段：预先收集所有链路的中间节点 dialer-proxy 映射 ==========
	// key: 节点名称, value: 该节点应设置的 dialer-proxy
	chainNodeDialerMap := make(map[string]string)
	// 同时记录每个目标节点应使用的 FinalDialer
	targetNodeDialerMap := make(map[int]string)

	if len(chainRules) > 0 {
		for _, v := range sub.Nodes {
			// 检查该节点是否匹配任何链式规则
			chainResult := models.ApplyChainRulesToNodeV2(v, chainRules, sub.Nodes, nodeNameMap)
			if chainResult != nil && chainResult.FinalDialer != "" {
				// 记录目标节点的 dialer-proxy
				targetNodeDialerMap[v.ID] = chainResult.FinalDialer
				// 收集链路中间节点的 dialer-proxy 映射
				for _, link := range chainResult.Links {
					// 只处理非代理组类型的中间节点（代理组类型的 dialer-proxy 由组本身处理）
					if !link.IsGroup && link.DialerProxy != "" {
						// 如果同一节点在多个规则中作为中间节点，使用最先匹配的
						if _, exists := chainNodeDialerMap[link.ProxyName]; !exists {
							chainNodeDialerMap[link.ProxyName] = link.DialerProxy
						}
					}
				}
				// 收集中间节点自定义代理组内节点的 dialer-proxy 映射
				for memberName, dialerProxy := range chainResult.GroupMemberDialerMap {
					if _, exists := chainNodeDialerMap[memberName]; !exists {
						chainNodeDialerMap[memberName] = dialerProxy
					}
				}
			}
		}
		utils.Debug("[ChainProxy] 收集完成: 目标节点=%d, 中间节点=%d", len(targetNodeDialerMap), len(chainNodeDialerMap))
	}

	// ========== 第二阶段：遍历节点生成配置 ==========
	preserveClashExtra := prepared.ClientType == "clash" || prepared.ClientType == "mihomo"
	for idx, v := range sub.Nodes {
		// 计算 dialer-proxy（链式代理规则）
		// 优先级：中间节点映射 > 目标节点映射 > 节点自身设置
		finalNodeName := nodeNamePlan.NodeNameAt(idx, v.ID)
		// 使用最终名称重写链接，确保 proxy.name 与代理组、dialer-proxy 引用一致。
		nodeLink := utils.RenameNodeLink(v.Link, finalNodeName)
		dialerProxy := resolveClashDialerProxy(v, finalNodeName, chainNodeDialerMap, targetNodeDialerMap, dialerProxyNameMap)

		switch {
		// 如果包含多条节点
		case strings.Contains(v.Link, ","):
			links := strings.Split(v.Link, ",")
			splitNames := nodeNamePlan.SplitNamesAt(idx)
			for i, link := range links {
				linkName := finalNodeName
				if i < len(splitNames) && splitNames[i] != "" {
					linkName = splitNames[i]
				}
				renamedLink := utils.RenameNodeLink(link, linkName)
				links[i] = renamedLink
				urls = append(urls, protocol.Urls{
					Url:             renamedLink,
					DialerProxyName: dialerProxy,
					PurityTier:      v.PurityTier,
					PurityScore:     v.PurityScore,
					LinkCountry:     v.LinkCountry,
					QualityStatus:   v.QualityStatus,
					IsResidential:   v.IsResidential,
					IsBroadcast:     v.IsBroadcast,
				})
			}
			continue
		//如果是订阅转换（以 http:// 或 https:// 开头，但不是HTTP/HTTPS代理节点）
		case (strings.HasPrefix(v.Link, "http://") || strings.HasPrefix(v.Link, "https://")) && !protocol.IsHTTPLink(v.Link):
			resp, err := getRemoteSubscription(c.Request.Context(), v.Link)
			if err != nil {
				utils.Error("获取包含链接失败: %v", err)
				continue
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			nodes := utils.Base64Decode(string(body))
			links := strings.Split(nodes, "\n")
			for _, link := range links {
				urls = append(urls, protocol.Urls{
					Url:             link,
					DialerProxyName: dialerProxy,
					PurityScore:     -1,
				})
			}
		// 默认
		default:
			clashExtra := ""
			if preserveClashExtra {
				clashExtra = v.ClashExtra
			}
			urls = append(urls, protocol.Urls{
				Url:             nodeLink,
				DialerProxyName: dialerProxy,
				ClashExtra:      clashExtra,
				PurityTier:      v.PurityTier,
				PurityScore:     v.PurityScore,
				LinkCountry:     v.LinkCountry,
				QualityStatus:   v.QualityStatus,
				IsResidential:   v.IsResidential,
				IsBroadcast:     v.IsBroadcast,
			})
		}
	}

	var configs protocol.OutputConfig
	isLoonClient := strings.EqualFold(strings.TrimSpace(prepared.ClientType), "loon")
	if strings.TrimSpace(sub.Config) != "" {
		if err := json.Unmarshal([]byte(sub.Config), &configs); err != nil {
			_, _ = c.Writer.WriteString("配置读取错误")
			return mihomoBridgeOutput{}, false, false
		}
	} else if !isLoonClient {
		_, _ = c.Writer.WriteString("配置读取错误")
		return mihomoBridgeOutput{}, false, false
	}
	if isLoonClient && strings.TrimSpace(configs.Clash) == "" {
		if clashPath, _, pathErr := getSyntheticTemplatePaths(); pathErr == nil {
			configs.Clash = clashPath
		}
	}

	// 如果启用 Host 替换，填充 HostMap
	if configs.ReplaceServerWithHost {
		configs.HostMap = models.GetHostMap()
	}

	// 添加自定义代理组到配置
	if len(customGroups) > 0 {
		configs.CustomProxyGroups = make([]protocol.CustomProxyGroup, 0, len(customGroups))
		for _, g := range customGroups {
			cpg := protocol.CustomProxyGroup{
				Name:    g.Name,
				Type:    g.Type,
				Proxies: g.Proxies,
			}
			if g.URLTestConfig != nil {
				cpg.URL = g.URLTestConfig.URL
				cpg.Interval = g.URLTestConfig.Interval
				cpg.Tolerance = g.URLTestConfig.Tolerance
				cpg.Strategy = g.URLTestConfig.Strategy
			}
			configs.CustomProxyGroups = append(configs.CustomProxyGroups, cpg)
		}
	}

	DecodeClash, err := protocol.EncodeClash(urls, configs)
	if err != nil {
		_, _ = c.Writer.WriteString(err.Error())
		return mihomoBridgeOutput{}, false, false
	}
	// 执行脚本
	for _, script := range sub.ScriptsWithSort {
		res, err := utils.RunScript(script.Content, string(DecodeClash), "clash")
		if err != nil {
			utils.Error("Script execution failed: %v", err)
			continue
		}
		DecodeClash = []byte(res)
	}
	return mihomoBridgeOutput{Body: DecodeClash, Resolved: resolved}, true, true
}

func renderPreparedConvertedClient(c *gin.Context, prepared preparedClientResponse) {
	bridge, shouldWriteBody, ok := buildPreparedMihomoYAML(c, prepared)
	if !ok {
		return
	}
	filename := fmt.Sprintf("%s.%s", bridge.Resolved.SubName, extensionForConvertedClient(prepared.ClientType))
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+url.QueryEscape(filename))
	if !shouldWriteBody {
		return
	}
	subStoreConfig, _ := substore.EffectiveConfig()
	if strings.EqualFold(strings.TrimSpace(prepared.ClientType), "loon") && !subStoreConfig.AllowsTarget("loon") {
		converted, err := protocol.EncodeLoonFromClashYAML(bridge.Body)
		if err != nil {
			c.String(http.StatusInternalServerError, "Loon conversion failed: %s", err.Error())
			return
		}
		c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = c.Writer.WriteString(converted)
		return
	}
	client, err := substore.NewClient(subStoreConfig)
	if err != nil {
		c.String(http.StatusServiceUnavailable, "Sub-Store sidecar is not configured")
		return
	}
	converted, err := client.Convert(c.Request.Context(), string(bridge.Body), prepared.ClientType)
	if err != nil {
		c.String(http.StatusBadGateway, "Sub-Store conversion failed: %s", err.Error())
		return
	}
	c.Writer.Header().Set("Content-Type", converted.ContentType)
	_, _ = c.Writer.WriteString(converted.Body)
}

func extensionForConvertedClient(clientType string) string {
	switch strings.ToLower(strings.TrimSpace(clientType)) {
	case "json", "singbox", "sing-box":
		return "json"
	case "uri", "v2ray-uri":
		return "txt"
	case "stash", "mihomo", "clashmeta", "clash-meta", "egern":
		return "yaml"
	default:
		return "conf"
	}
}

func GetSurge(c *gin.Context) {
	subName, ok := resolvedSubscriptionNameOrWriteError(c)
	if !ok {
		return
	}
	var sub models.Subcription
	sub.Name = subName
	if err := sub.Find(); err != nil {
		_, _ = c.Writer.WriteString("找不到这个订阅:" + subName)
		return
	}
	prepared, ok := buildPreparedResponseFromSubscription(sub, "surge", 0)
	if !ok {
		_, _ = c.Writer.WriteString("读取错误")
		return
	}
	renderPreparedSurge(c, prepared)
}

func renderPreparedSurge(c *gin.Context, prepared preparedClientResponse) {
	resolved, shouldWriteBody := prepareRendererResponse(c, prepared)
	subName := resolved.SubName
	filename := fmt.Sprintf("%s.conf", subName)
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !shouldWriteBody {
		return
	}
	sub := resolved.Subscription
	urls := []string{}

	nodeNamePlan := buildClientNodeNamePlan(sub)

	for idx, v := range sub.Nodes {
		finalNodeName := nodeNamePlan.NodeNameAt(idx, v.ID)
		// Surge 的 [Proxy] 左侧名称来自链接名称，也要复用最终名称。
		nodeLink := utils.RenameNodeLink(v.Link, finalNodeName)
		switch {
		// 如果包含多条节点
		case strings.Contains(v.Link, ","):
			links := strings.Split(v.Link, ",")
			splitNames := nodeNamePlan.SplitNamesAt(idx)
			for i, link := range links {
				linkName := finalNodeName
				if i < len(splitNames) && splitNames[i] != "" {
					linkName = splitNames[i]
				}
				links[i] = utils.RenameNodeLink(link, linkName)
			}
			urls = append(urls, links...)
			continue
		//如果是订阅转换（以 http:// 或 https:// 开头，但不是HTTP/HTTPS代理节点）
		case (strings.HasPrefix(v.Link, "http://") || strings.HasPrefix(v.Link, "https://")) && !protocol.IsHTTPLink(v.Link):
			resp, err := getRemoteSubscription(c.Request.Context(), v.Link)
			if err != nil {
				utils.Error("Error getting link: %v", err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			nodes := utils.Base64Decode(string(body))
			links := strings.Split(nodes, "\n")
			urls = append(urls, links...)
		// 默认
		default:
			urls = append(urls, nodeLink)
		}
	}

	var configs protocol.OutputConfig
	err := json.Unmarshal([]byte(sub.Config), &configs)
	if err != nil {
		_, _ = c.Writer.WriteString("配置读取错误")
		return
	}

	// 如果启用 Host 替换，填充 HostMap
	if configs.ReplaceServerWithHost {
		configs.HostMap = models.GetHostMap()
	}

	// log.Println("surge路径:", configs)
	DecodeClash, err := protocol.EncodeSurge(urls, configs)
	if err != nil {
		_, _ = c.Writer.WriteString(err.Error())
		return
	}
	host := c.Request.Host
	url := c.Request.URL.String()
	// 如果包含头部更新信息
	if strings.Contains(DecodeClash, "#!MANAGED-CONFIG") {
		DecodeClash = withSurgeManagedConfigInterval(DecodeClash, resolveSubscriptionUpdateIntervalSeconds(sub.UpdateInterval))
		_, _ = c.Writer.WriteString(DecodeClash)
		return
	}
	var domain string
	if c.Request.TLS != nil {
		domain = "https://" + host
	} else {
		domain = "http://" + host
	}
	proto := c.Request.Header.Get("X-Forwarded-Proto")
	if proto != "" {
		domain = proto + "://" + host
	}

	systemDomain, _ := models.GetSetting("system_domain")
	if systemDomain != "" {
		domain = systemDomain
	}
	// 否则就插入头部更新信息
	interval := fmt.Sprintf("#!MANAGED-CONFIG %s interval=%d strict=false", domain+url, resolveSubscriptionUpdateIntervalSeconds(sub.UpdateInterval))
	// 执行脚本
	for _, script := range sub.ScriptsWithSort {
		res, err := utils.RunScript(script.Content, DecodeClash, "surge")
		if err != nil {
			utils.Error("Script execution failed: %v", err)
			continue
		}
		DecodeClash = res
	}
	_, _ = c.Writer.WriteString(interval + "\n" + DecodeClash)
}

// getSubscriptionUsage 计算订阅的流量使用情况
func getSubscriptionUsage(nodes []models.Node) string {
	airportIDs := make(map[int]bool)
	for _, node := range nodes {
		if node.Source != "manual" && node.SourceID > 0 {
			airportIDs[node.SourceID] = true
		}
	}

	var upload, download, total int64
	var expire int64 = 0
	now := time.Now().Unix()

	utils.Debug("找到机场订阅数量: %d", len(airportIDs))

	for id := range airportIDs {
		airport, err := models.GetAirportByID(id)
		if err != nil {
			utils.Warn("获取机场信息失败 %d: %v", id, err)
			continue
		}
		if airport == nil {
			utils.Warn("机场 %d 数据为空", id)
			continue
		}
		if !airport.FetchUsageInfo {
			utils.Debug("机场 %d 未开启获取流量信息", id)
			continue
		}
		// 跳过已过期的机场
		if airport.UsageExpire > 0 && airport.UsageExpire < now {
			utils.Debug("机场 %d 已过期，跳过统计", id)
			continue
		}

		utils.Debug("机场数据 %d usage: U=%d, D=%d, T=%d, E=%d", id, airport.UsageUpload, airport.UsageDownload, airport.UsageTotal, airport.UsageExpire)

		// 累加流量（忽略负数）
		if airport.UsageUpload > 0 {
			upload += airport.UsageUpload
		}
		if airport.UsageDownload > 0 {
			download += airport.UsageDownload
		}
		if airport.UsageTotal > 0 {
			total += airport.UsageTotal
		}

		// 获取最近的过期时间
		if airport.UsageExpire > 0 {
			if expire == 0 || airport.UsageExpire < expire {
				expire = airport.UsageExpire
			}
		}
	}

	result := fmt.Sprintf("upload=%d; download=%d; total=%d; expire=%d", upload, download, total, expire)
	utils.Debug("完成机场用量信息 subscription-userinfo构造: %s", result)
	return result
}
