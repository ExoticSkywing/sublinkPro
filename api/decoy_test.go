package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sublink/database"
	"sublink/middlewares"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/services/decoy"

	"github.com/gin-gonic/gin"
)

func setupDecoyAPITestEnv(t *testing.T) (adminJWT string, mainSub models.Subcription, decoySub models.Subcription, mainShare models.SubscriptionShare) {
	t.Helper()
	t.Setenv("SUBLINK_JWT_SECRET", "decoy-api-test-jwt-secret")
	setupClientsAPITestDB(t)

	if err := database.DB.AutoMigrate(
		&models.User{},
		&models.SubLogs{},
		&models.DecoyRule{},
		&models.Airport{},
	); err != nil {
		t.Fatalf("migrate decoy test tables: %v", err)
	}

	admin := &models.User{Username: "admin", Password: "hashed-admin-password"}
	if err := database.DB.Create(admin).Error; err != nil {
		t.Fatalf("create admin user: %v", err)
	}
	if err := models.InitUserCache(); err != nil {
		t.Fatalf("init user cache: %v", err)
	}
	var err error
	adminJWT, err = GetToken(admin)
	if err != nil {
		t.Fatalf("issue admin jwt: %v", err)
	}

	clashTpl := writeTestClashTemplate(t)
	surgeTpl := writeTestSurgeTemplate(t)

	// Main subscription (ID=1: elexfree) with real node and ck17dk3zy13x7rkn share.
	createClientSubscriptionFixture(t, clashTpl, surgeTpl, "elexfree", "ck17dk3zy13x7rkn", "Real-HK-Pro")
	if err := database.DB.Where("name = ?", "elexfree").First(&mainSub).Error; err != nil {
		t.Fatalf("load elexfree sub: %v", err)
	}
	if err := database.DB.Where("token = ?", "ck17dk3zy13x7rkn").First(&mainShare).Error; err != nil {
		t.Fatalf("load main share: %v", err)
	}

	// Attach an airport with usage stats to mainSub's real node so we verify decoy omits usage header and avoids upstream refresh.
	usageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("subscription-userinfo", "upload=1000; download=2000; total=99999; expire=1999999999")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(usageSrv.Close)
	airport := models.Airport{Name: "MainAirport", URL: usageSrv.URL, Enabled: true, FetchUsageInfo: true, UsageUpload: 1000, UsageDownload: 2000, UsageTotal: 99999}
	if err := database.DB.Create(&airport).Error; err != nil {
		t.Fatalf("create airport: %v", err)
	}
	if err := models.InitAirportCache(); err != nil {
		t.Fatalf("init airport cache: %v", err)
	}
	if err := database.DB.Model(&models.Node{}).Where("name = ?", "elexfree-node").Updates(map[string]any{
		"source":    airport.Name,
		"source_id": airport.ID,
	}).Error; err != nil {
		t.Fatalf("attach airport to real node: %v", err)
	}
	mainSub.RefreshUsageOnRequest = true
	if err := mainSub.Update(); err != nil {
		t.Fatalf("enable usage refresh on main sub: %v", err)
	}

	// Secondary decoy subscription (trash-pool) with its own distinct node.
	decoySubNodeLink := protocol.EncodeSSURL(protocol.Ss{
		Name:   "Decoy-Sub-Node",
		Server: "decoy-sub.example.com",
		Port:   8443,
		Param:  protocol.Param{Cipher: "aes-128-gcm", Password: "decoy-sub-pass"},
	})
	decoySubNode := models.Node{
		Name:        "Decoy-Sub-Node",
		LinkName:    "Decoy-Sub-Node",
		Link:        decoySubNodeLink,
		LinkHash:    "decoy-sub-node-hash",
		Protocol:    "ss",
		LinkAddress: "decoy-sub.example.com:8443",
		LinkHost:    "decoy-sub.example.com",
		LinkPort:    "8443",
		Group:       "垃圾订阅组",
		Source:      "manual",
	}
	if err := database.DB.Create(&decoySubNode).Error; err != nil {
		t.Fatalf("create decoy sub node: %v", err)
	}
	cfgJSON, _ := json.Marshal(map[string]string{"clash": clashTpl, "surge": surgeTpl})
	decoySub = models.Subcription{
		Name:   "trash-pool",
		Config: string(cfgJSON),
	}
	if err := database.DB.Create(&decoySub).Error; err != nil {
		t.Fatalf("create decoy sub: %v", err)
	}
	if err := database.DB.Create(&models.SubcriptionNode{SubcriptionID: decoySub.ID, NodeID: decoySubNode.ID, Sort: 0}).Error; err != nil {
		t.Fatalf("link decoy sub node: %v", err)
	}

	// Standalone decoy group "蜜罐池".
	decoyGrpNodeLink := protocol.EncodeSSURL(protocol.Ss{
		Name:   "Decoy-Group-Node",
		Server: "decoy-grp.example.com",
		Port:   9443,
		Param:  protocol.Param{Cipher: "aes-128-gcm", Password: "decoy-grp-pass"},
	})
	decoyGrpNode := models.Node{
		Name:        "Decoy-Group-Node",
		LinkName:    "Decoy-Group-Node",
		Link:        decoyGrpNodeLink,
		LinkHash:    "decoy-group-node-hash",
		Protocol:    "ss",
		LinkAddress: "decoy-grp.example.com:9443",
		LinkHost:    "decoy-grp.example.com",
		LinkPort:    "9443",
		Group:       "蜜罐池",
		Source:      "manual",
	}
	if err := database.DB.Create(&decoyGrpNode).Error; err != nil {
		t.Fatalf("create decoy group node: %v", err)
	}

	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("reload node cache: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("reload sub cache: %v", err)
	}
	if err := models.InitSubscriptionShareCache(); err != nil {
		t.Fatalf("reload share cache: %v", err)
	}
	if err := models.InitSubLogsCache(); err != nil {
		t.Fatalf("init sub logs cache: %v", err)
	}
	if err := models.InitDecoyRulesCache(); err != nil {
		t.Fatalf("init decoy rules cache: %v", err)
	}

	t.Cleanup(func() {
		models.WaitForPendingDecoyHits()
		models.ResetDecoyRulesCache()
	})
	return adminJWT, mainSub, decoySub, mainShare
}

func newDecoyTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	decoyGroup := r.Group("/api/v1/decoy")
	decoyGroup.Use(middlewares.AuthToken)
	{
		decoyGroup.GET("/rules", DecoyRuleList)
		decoyGroup.POST("/rules", DecoyRuleCreate)
		decoyGroup.PUT("/rules/:id", DecoyRuleUpdate)
		decoyGroup.DELETE("/rules/:id", DecoyRuleDelete)
		decoyGroup.GET("/options", DecoyOptions)
		decoyGroup.POST("/quick-assign", DecoyQuickAssign)
		decoyGroup.POST("/quick-remove", DecoyQuickRemove)
		decoyGroup.POST("/quick-exclude", DecoyQuickExclude)
		decoyGroup.POST("/quick-unexclude", DecoyQuickUnexclude)
	}
	cGroup := r.Group("/c")
	cGroup.Use(middlewares.GetIp)
	{
		cGroup.GET("/", GetClient)
		cGroup.HEAD("/", GetClient)
	}
	r.GET("/paraspace/*action", middlewares.GetIp, GetLegacyParaspaceClient)
	r.HEAD("/paraspace/*action", middlewares.GetIp, GetLegacyParaspaceClient)
	return r
}

func TestDecoyAdminEndpointsAuthCRUDOptionsAndValidation(t *testing.T) {
	adminJWT, mainSub, decoySub, mainShare := setupDecoyAPITestEnv(t)
	r := newDecoyTestRouter()

	doReq := func(method, path, jwt string, payload any) *httptest.ResponseRecorder {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if jwt != "" {
			req.Header.Set("Authorization", "Bearer "+jwt)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. All /api/v1/decoy/* endpoints must require admin JWT.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/decoy/rules"},
		{http.MethodPost, "/api/v1/decoy/rules"},
		{http.MethodPut, "/api/v1/decoy/rules/1"},
		{http.MethodDelete, "/api/v1/decoy/rules/1"},
		{http.MethodGet, "/api/v1/decoy/options"},
		{http.MethodPost, "/api/v1/decoy/quick-assign"},
		{http.MethodPost, "/api/v1/decoy/quick-remove"},
		{http.MethodPost, "/api/v1/decoy/quick-exclude"},
		{http.MethodPost, "/api/v1/decoy/quick-unexclude"},
	} {
		rec := doReq(tc.method, tc.path, "", map[string]any{})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s unauthenticated: got HTTP %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// 2. GET /api/v1/decoy/options returns groups, subscriptions, and defaultBareUAs.
	optRec := doReq(http.MethodGet, "/api/v1/decoy/options", adminJWT, nil)
	var optResp struct {
		Code int                 `json:"code"`
		Data decoy.TargetOptions `json:"data"`
	}
	if err := json.Unmarshal(optRec.Body.Bytes(), &optResp); err != nil || optResp.Code != 200 {
		t.Fatalf("options failed: err=%v body=%s", err, optRec.Body.String())
	}
	foundGroup := false
	for _, g := range optResp.Data.Groups {
		if g.Name == "蜜罐池" && g.Count == 1 {
			foundGroup = true
		}
	}
	if !foundGroup || len(optResp.Data.Subscriptions) < 2 || len(optResp.Data.DefaultBareUAs) == 0 {
		t.Fatalf("unexpected options: %+v", optResp.Data)
	}

	// 3. Validation errors: bad CIDR, empty targetGroups, self-target loop, missing target subscription.
	invalidPayloads := []map[string]any{
		{
			"name":         "bad-cidr",
			"matchType":    "ip_cidr",
			"ipList":       "999.999.999.999/99",
			"targetType":   "groups",
			"targetGroups": []string{"蜜罐池"},
		},
		{
			"name":         "empty-groups",
			"matchType":    "ip_cidr",
			"ipList":       "1.2.3.4",
			"targetType":   "groups",
			"targetGroups": []string{},
		},
		{
			"name":                 "self-loop-sub",
			"scopeType":            "subscription",
			"subscriptionId":       mainSub.ID,
			"matchType":            "ip_cidr",
			"ipList":               "1.2.3.4",
			"targetType":           "subscription",
			"targetSubscriptionId": mainSub.ID,
		},
		{
			"name":                 "self-loop-share",
			"scopeType":            "share",
			"shareId":              mainShare.ID,
			"matchType":            "ip_cidr",
			"ipList":               "1.2.3.4",
			"targetType":           "subscription",
			"targetSubscriptionId": mainSub.ID,
		},
		{
			"name":                 "missing-target-sub",
			"matchType":            "ip_cidr",
			"ipList":               "1.2.3.4",
			"targetType":           "subscription",
			"targetSubscriptionId": 99999,
		},
	}
	for _, p := range invalidPayloads {
		rec := doReq(http.MethodPost, "/api/v1/decoy/rules", adminJWT, p)
		var resp struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp.Code == 200 || resp.Msg == "" {
			t.Fatalf("expected validation failure for %v, got %s", p["name"], rec.Body.String())
		}
	}

	// 4. Create two rules, list sorted by priority, partial toggle PUT, full PUT, and DELETE.
	createRec1 := doReq(http.MethodPost, "/api/v1/decoy/rules", adminJWT, map[string]any{
		"name":                 "rule-sub",
		"enabled":              true,
		"priority":             20,
		"scopeType":            "subscription",
		"subscriptionId":       mainSub.ID,
		"matchType":            "ip_cidr",
		"ipList":               "5.6.7.8/32",
		"targetType":           "subscription",
		"targetSubscriptionId": decoySub.ID,
		"updateIntervalHours":  72,
	})
	var created1 struct {
		Code int              `json:"code"`
		Data models.DecoyRule `json:"data"`
	}
	if err := json.Unmarshal(createRec1.Body.Bytes(), &created1); err != nil || created1.Code != 200 || created1.Data.ID <= 0 {
		t.Fatalf("create rule 1 failed: %s", createRec1.Body.String())
	}

	createRec2 := doReq(http.MethodPost, "/api/v1/decoy/rules", adminJWT, map[string]any{
		"name":                "rule-auto",
		"enabled":             true,
		"priority":            10,
		"scopeType":           "all",
		"matchType":           "auto_scraper",
		"nonChinaOnly":        true,
		"bareUAs":             "clash.meta,go-http-client/",
		"targetType":          "groups",
		"targetGroups":        []string{"蜜罐池"},
		"updateIntervalHours": 72,
	})
	var created2 struct {
		Code int              `json:"code"`
		Data models.DecoyRule `json:"data"`
	}
	if err := json.Unmarshal(createRec2.Body.Bytes(), &created2); err != nil || created2.Code != 200 {
		t.Fatalf("create rule 2 failed: %s", createRec2.Body.String())
	}

	listRec := doReq(http.MethodGet, "/api/v1/decoy/rules", adminJWT, nil)
	var listResp struct {
		Code int                `json:"code"`
		Data []models.DecoyRule `json:"data"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || listResp.Code != 200 || len(listResp.Data) != 2 {
		t.Fatalf("list rules failed: %s", listRec.Body.String())
	}
	if listResp.Data[0].ID != created2.Data.ID || listResp.Data[1].ID != created1.Data.ID {
		t.Fatalf("expected priority ASC order [10, 20], got [%d, %d]", listResp.Data[0].Priority, listResp.Data[1].Priority)
	}

	// Partial toggle: only send {"enabled": false} and verify all other fields remain intact.
	toggleRec := doReq(http.MethodPut, fmt.Sprintf("/api/v1/decoy/rules/%d", created1.Data.ID), adminJWT, map[string]any{
		"enabled": false,
	})
	var toggled struct {
		Code int              `json:"code"`
		Data models.DecoyRule `json:"data"`
	}
	if err := json.Unmarshal(toggleRec.Body.Bytes(), &toggled); err != nil || toggled.Code != 200 {
		t.Fatalf("partial toggle failed: %s", toggleRec.Body.String())
	}
	if toggled.Data.Enabled || toggled.Data.Name != "rule-sub" || toggled.Data.TargetSubscriptionID != decoySub.ID {
		t.Fatalf("partial toggle corrupted rule: %+v", toggled.Data)
	}

	// Delete rule and verify second delete returns 404 code.
	delRec := doReq(http.MethodDelete, fmt.Sprintf("/api/v1/decoy/rules/%d", created1.Data.ID), adminJWT, nil)
	var delResp struct {
		Code int `json:"code"`
	}
	_ = json.Unmarshal(delRec.Body.Bytes(), &delResp)
	if delResp.Code != 200 {
		t.Fatalf("delete rule failed: %s", delRec.Body.String())
	}
	delAgain := doReq(http.MethodDelete, fmt.Sprintf("/api/v1/decoy/rules/%d", created1.Data.ID), adminJWT, nil)
	_ = json.Unmarshal(delAgain.Body.Bytes(), &delResp)
	if delResp.Code != http.StatusNotFound {
		t.Fatalf("second delete expected code 404, got %s", delAgain.Body.String())
	}
}

func TestDecoyShadowFeedDeliveryAndQuickAssignRemove(t *testing.T) {
	adminJWT, mainSub, decoySub, mainShare := setupDecoyAPITestEnv(t)
	restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
		switch ip {
		case "114.114.114.114":
			return "🇨🇳 中国 江苏 南京", nil
		case "1.2.3.4", "8.8.4.4":
			return "🇺🇸 美国", nil
		case "5.6.7.8", "9.9.9.9":
			return "🇸🇬 新加坡", nil
		default:
			return "🇺🇸 美国", nil
		}
	})
	defer restoreGeo()

	r := newDecoyTestRouter()

	pull := func(path, ip, ua string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		req.RemoteAddr = ip + ":54321"
		req.Host = "sub.example.com"
		req.Header.Set("User-Agent", ua)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	adminPost := func(path string, payload any) *httptest.ResponseRecorder {
		body, _ := json.Marshal(payload)
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+adminJWT)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. Baseline: normal mainland user pulling /paraspace/elextest/ck17dk3zy13x7rkn gets real node & clean SubLogs.
	baseRec := pull("/paraspace/elextest/ck17dk3zy13x7rkn", "114.114.114.114", "Clash/1.0")
	if baseRec.Code != http.StatusOK || !strings.Contains(baseRec.Body.String(), "Real-HK-Pro") {
		t.Fatalf("normal user baseline broken: status=%d body=%s", baseRec.Code, baseRec.Body.String())
	}
	if log, ok := models.FindSubLog(mainSub.ID, mainShare.ID, "114.114.114.114"); !ok || log.DecoyRuleID != 0 || log.DecoyLabel != "" {
		t.Fatalf("unexpected normal user SubLog: ok=%v log=%+v", ok, log)
	}

	// 2. Quick-assign IP 1.2.3.4 -> group "蜜罐池" (updateIntervalHours: 72) and verify Clash/Surge/V2Ray shadow feed.
	qaRec := adminPost("/api/v1/decoy/quick-assign", map[string]any{
		"ip":                  "1.2.3.4",
		"mode":                "new_rule",
		"scopeType":           "share",
		"subscriptionId":      mainSub.ID,
		"shareId":             mainShare.ID,
		"targetType":          "groups",
		"targetGroups":        []string{"蜜罐池"},
		"updateIntervalHours": 72,
	})
	var qaResp struct {
		Code int              `json:"code"`
		Data models.DecoyRule `json:"data"`
	}
	if err := json.Unmarshal(qaRec.Body.Bytes(), &qaResp); err != nil || qaResp.Code != 200 {
		t.Fatalf("quick-assign failed: %s", qaRec.Body.String())
	}

	// Clash
	clashDecoy := pull("/paraspace/elextest/ck17dk3zy13x7rkn", "1.2.3.4", "Clash/1.0")
	if clashDecoy.Code != http.StatusOK || !strings.Contains(clashDecoy.Body.String(), "Decoy-Group-Node") || strings.Contains(clashDecoy.Body.String(), "Real-HK-Pro") || strings.Contains(clashDecoy.Body.String(), "placeholder.invalid") {
		t.Fatalf("clash group decoy failed: status=%d body=%s", clashDecoy.Code, clashDecoy.Body.String())
	}
	if clashDecoy.Header().Get("profile-update-interval") != "72" || clashDecoy.Header().Get("subscription-userinfo") != "" {
		t.Fatalf("clash decoy headers wrong: interval=%q userinfo=%q", clashDecoy.Header().Get("profile-update-interval"), clashDecoy.Header().Get("subscription-userinfo"))
	}

	// Surge
	surgeDecoy := pull("/paraspace/elextest/ck17dk3zy13x7rkn?client=surge", "1.2.3.4", "Surge/5.0")
	if surgeDecoy.Code != http.StatusOK || !strings.Contains(surgeDecoy.Body.String(), "Decoy-Group-Node") || strings.Contains(surgeDecoy.Body.String(), "Real-HK-Pro") || !strings.Contains(surgeDecoy.Body.String(), "interval=259200") {
		t.Fatalf("surge group decoy failed: status=%d body=%s", surgeDecoy.Code, surgeDecoy.Body.String())
	}
	if surgeDecoy.Header().Get("profile-update-interval") != "72" || surgeDecoy.Header().Get("subscription-userinfo") != "" {
		t.Fatalf("surge decoy headers wrong: interval=%q userinfo=%q", surgeDecoy.Header().Get("profile-update-interval"), surgeDecoy.Header().Get("subscription-userinfo"))
	}

	// V2Ray (base64 decoded)
	v2rayDecoy := pull("/paraspace/elextest/ck17dk3zy13x7rkn?client=v2ray", "1.2.3.4", "v2rayNG/1.8")
	decodedV2, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v2rayDecoy.Body.String()))
	if v2rayDecoy.Code != http.StatusOK || err != nil || !strings.Contains(string(decodedV2), "decoy-grp.example.com") || strings.Contains(string(decodedV2), "example.com:443") || strings.Contains(string(decodedV2), "Real-HK-Pro") {
		t.Fatalf("v2ray group decoy failed: status=%d err=%v decoded=%s", v2rayDecoy.Code, err, string(decodedV2))
	}
	if v2rayDecoy.Header().Get("profile-update-interval") != "72" || v2rayDecoy.Header().Get("subscription-userinfo") != "" {
		t.Fatalf("v2ray decoy headers wrong: interval=%q userinfo=%q", v2rayDecoy.Header().Get("profile-update-interval"), v2rayDecoy.Header().Get("subscription-userinfo"))
	}

	// Converted client (sing-box via Sub-Store mock) verifies converted payload receives only decoy YAML, HTTP 200, and interval 72.
	var convertedInputYAML string
	subStoreMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		convertedInputYAML = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"par_res":"{\"outbounds\":[{\"type\":\"shadowsocks\",\"tag\":\"Decoy-Group-Node\",\"server\":\"decoy-grp.example.com\",\"server_port\":9443}]}"}}`))
	}))
	defer subStoreMock.Close()
	saveSubStoreSettings(t, subStoreMock.URL, []string{"sing-box"})
	singboxDecoy := pull("/paraspace/elextest/ck17dk3zy13x7rkn?client=sing-box", "1.2.3.4", "sing-box/1.10")
	if singboxDecoy.Code != http.StatusOK || !strings.Contains(singboxDecoy.Body.String(), "Decoy-Group-Node") || strings.Contains(convertedInputYAML, "Real-HK-Pro") || !strings.Contains(convertedInputYAML, "Decoy-Group-Node") {
		t.Fatalf("singbox group decoy failed: status=%d body=%s yaml=%s", singboxDecoy.Code, singboxDecoy.Body.String(), convertedInputYAML)
	}
	if singboxDecoy.Header().Get("profile-update-interval") != "72" || singboxDecoy.Header().Get("subscription-userinfo") != "" {
		t.Fatalf("singbox decoy headers wrong: interval=%q userinfo=%q", singboxDecoy.Header().Get("profile-update-interval"), singboxDecoy.Header().Get("subscription-userinfo"))
	}

	// SubLogs must record decoyRuleId & decoyLabel for 1.2.3.4
	if log, ok := models.FindSubLog(mainSub.ID, mainShare.ID, "1.2.3.4"); !ok || log.DecoyRuleID != qaResp.Data.ID || log.DecoyLabel != "分组: 蜜罐池" {
		t.Fatalf("SubLog decoy metadata missing: ok=%v log=%+v", ok, log)
	}

	// 3. Target subscription shadow feed on /c/?token=ck17dk3zy13x7rkn for IP 5.6.7.8.
	subRuleRec := adminPost("/api/v1/decoy/rules", map[string]any{
		"name":                 "feed-trash-sub",
		"enabled":              true,
		"priority":             30,
		"scopeType":            "subscription",
		"subscriptionId":       mainSub.ID,
		"matchType":            "ip_cidr",
		"ipList":               "5.6.7.8",
		"targetType":           "subscription",
		"targetSubscriptionId": decoySub.ID,
		"updateIntervalHours":  72,
	})
	if !strings.Contains(subRuleRec.Body.String(), `"code":200`) {
		t.Fatalf("create sub target rule failed: %s", subRuleRec.Body.String())
	}
	subDecoy := pull("/c/?token=ck17dk3zy13x7rkn", "5.6.7.8", "Clash/1.0")
	if subDecoy.Code != http.StatusOK || !strings.Contains(subDecoy.Body.String(), "Decoy-Sub-Node") || strings.Contains(subDecoy.Body.String(), "Real-HK-Pro") {
		t.Fatalf("/c/ subscription decoy failed: status=%d body=%s", subDecoy.Code, subDecoy.Body.String())
	}
	if subDecoy.Header().Get("profile-update-interval") != "72" || !strings.Contains(subDecoy.Header().Get("Content-Disposition"), "elexfree.yaml") {
		t.Fatalf("subscription decoy headers wrong: interval=%q cd=%q", subDecoy.Header().Get("profile-update-interval"), subDecoy.Header().Get("Content-Disposition"))
	}
	if log, ok := models.FindSubLog(mainSub.ID, mainShare.ID, "5.6.7.8"); !ok || log.DecoyLabel != "订阅: trash-pool" {
		t.Fatalf("SubLog subscription decoy label missing: ok=%v log=%+v", ok, log)
	}

	// 4. Empty target group MUST fall back to realistic blackhole node HK-Edge-01 @ 198.51.100.1:443 (never real nodes, never placeholder.invalid).
	emptyRuleRec := adminPost("/api/v1/decoy/rules", map[string]any{
		"name":                "empty-group-blackhole",
		"enabled":             true,
		"priority":            40,
		"scopeType":           "all",
		"matchType":           "ip_cidr",
		"ipList":              "9.9.9.9",
		"targetType":          "groups",
		"targetGroups":        []string{"不存在的空分组"},
		"updateIntervalHours": 72,
	})
	if !strings.Contains(emptyRuleRec.Body.String(), `"code":200`) {
		t.Fatalf("create empty target rule failed: %s", emptyRuleRec.Body.String())
	}
	bhRec := pull("/paraspace/elextest/ck17dk3zy13x7rkn", "9.9.9.9", "Clash/1.0")
	if bhRec.Code != http.StatusOK ||
		!strings.Contains(bhRec.Body.String(), decoy.BlackholeNodeName) ||
		!strings.Contains(bhRec.Body.String(), decoy.BlackholeNodeServer) ||
		strings.Contains(bhRec.Body.String(), "Real-HK-Pro") ||
		strings.Contains(bhRec.Body.String(), "placeholder.invalid") ||
		bhRec.Header().Get("profile-update-interval") != "72" {
		t.Fatalf("empty target blackhole fallback failed: status=%d interval=%q body=%s", bhRec.Code, bhRec.Header().Get("profile-update-interval"), bhRec.Body.String())
	}

	// 5. Auto-scraper rule: hits non-China + bare "clash.meta", does NOT hit "clash-verge/v2.5.10" or mainland China IP.
	autoRuleRec := adminPost("/api/v1/decoy/rules", map[string]any{
		"name":                "auto-scraper-bare",
		"enabled":             true,
		"priority":            50,
		"scopeType":           "all",
		"matchType":           "auto_scraper",
		"nonChinaOnly":        true,
		"bareUAs":             "clash.meta,go-http-client/",
		"targetType":          "groups",
		"targetGroups":        []string{"蜜罐池"},
		"updateIntervalHours": 72,
	})
	if !strings.Contains(autoRuleRec.Body.String(), `"code":200`) {
		t.Fatalf("create auto_scraper rule failed: %s", autoRuleRec.Body.String())
	}

	bareHit := pull("/paraspace/elextest/ck17dk3zy13x7rkn", "8.8.4.4", "clash.meta")
	if bareHit.Code != http.StatusOK || !strings.Contains(bareHit.Body.String(), "Decoy-Group-Node") || strings.Contains(bareHit.Body.String(), "Real-HK-Pro") {
		t.Fatalf("auto_scraper missed bare clash.meta: status=%d body=%s", bareHit.Code, bareHit.Body.String())
	}
	vergeSafe := pull("/paraspace/elextest/ck17dk3zy13x7rkn", "8.8.4.4", "clash-verge/v2.5.10")
	if vergeSafe.Code != http.StatusOK || !strings.Contains(vergeSafe.Body.String(), "Real-HK-Pro") || strings.Contains(vergeSafe.Body.String(), "Decoy-Group-Node") {
		t.Fatalf("auto_scraper falsely matched clash-verge/v2.5.10: status=%d body=%s", vergeSafe.Code, vergeSafe.Body.String())
	}
	cnSafe := pull("/paraspace/elextest/ck17dk3zy13x7rkn", "114.114.114.114", "clash.meta")
	if cnSafe.Code != http.StatusOK || !strings.Contains(cnSafe.Body.String(), "Real-HK-Pro") {
		t.Fatalf("auto_scraper falsely matched mainland China IP: status=%d body=%s", cnSafe.Code, cnSafe.Body.String())
	}

	// 6. Quick-remove 1.2.3.4 restores real nodes immediately and clears SubLogs decoy metadata.
	qrRec := adminPost("/api/v1/decoy/quick-remove", map[string]any{
		"ip":             "1.2.3.4",
		"subscriptionId": mainSub.ID,
		"shareId":        mainShare.ID,
		"ua":             "Clash/1.0",
	})
	var qrResp struct {
		Code int                     `json:"code"`
		Data decoy.QuickRemoveResult `json:"data"`
	}
	if err := json.Unmarshal(qrRec.Body.Bytes(), &qrResp); err != nil || qrResp.Code != 200 {
		t.Fatalf("quick-remove failed: %s", qrRec.Body.String())
	}
	if qrResp.Data.RemovedCount != 1 || qrResp.Data.StillMatchedAutoRule {
		t.Fatalf("unexpected quick-remove result: %+v", qrResp.Data)
	}
	if log, ok := models.FindSubLog(mainSub.ID, mainShare.ID, "1.2.3.4"); !ok || log.DecoyRuleID != 0 || log.DecoyLabel != "" {
		t.Fatalf("quick-remove did not clear SubLog decoy fields: ok=%v log=%+v", ok, log)
	}

	restoredRec := pull("/paraspace/elextest/ck17dk3zy13x7rkn", "1.2.3.4", "Clash/1.0")
	if restoredRec.Code != http.StatusOK || !strings.Contains(restoredRec.Body.String(), "Real-HK-Pro") || strings.Contains(restoredRec.Body.String(), "Decoy-Group-Node") {
		t.Fatalf("1.2.3.4 did not recover real nodes after quick-remove: status=%d body=%s", restoredRec.Code, restoredRec.Body.String())
	}
	if log, ok := models.FindSubLog(mainSub.ID, mainShare.ID, "1.2.3.4"); !ok || log.DecoyRuleID != 0 || log.DecoyLabel != "" {
		t.Fatalf("restored pull did not keep SubLog decoy fields clear: ok=%v log=%+v", ok, log)
	}

	// Quick-remove passing bare UA on non-China IP should accurately report stillMatchedAutoRule=true.
	qrAutoRec := adminPost("/api/v1/decoy/quick-remove", map[string]any{
		"ip":             "5.6.7.8",
		"subscriptionId": mainSub.ID,
		"shareId":        mainShare.ID,
		"ua":             "clash.meta",
	})
	var qrAutoResp struct {
		Code int                     `json:"code"`
		Data decoy.QuickRemoveResult `json:"data"`
	}
	if err := json.Unmarshal(qrAutoRec.Body.Bytes(), &qrAutoResp); err != nil || qrAutoResp.Code != 200 {
		t.Fatalf("quick-remove with bare UA failed: %s", qrAutoRec.Body.String())
	}
	if qrAutoResp.Data.RemovedCount != 1 || !qrAutoResp.Data.StillMatchedAutoRule {
		t.Fatalf("expected stillMatchedAutoRule=true, got %+v", qrAutoResp.Data)
	}

	models.WaitForPendingDecoyHits()
}

func TestDecoyExcludeIPWhitelistEndToEnd(t *testing.T) {
	adminJWT, mainSub, _, mainShare := setupDecoyAPITestEnv(t)
	restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
		switch ip {
		case "185.200.65.84":
			return "🇯🇵 日本 东京", nil
		case "45.205.27.248":
			return "🇸🇬 新加坡", nil
		default:
			return "🇺🇸 美国", nil
		}
	})
	defer restoreGeo()

	r := newDecoyTestRouter()

	adminReq := func(method, path string, payload any) *httptest.ResponseRecorder {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+adminJWT)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	pull := func(ip, ua string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/paraspace/elextest/ck17dk3zy13x7rkn", nil)
		req.RemoteAddr = ip + ":54321"
		req.Host = "sub.example.com"
		req.Header.Set("User-Agent", ua)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. Invalid excludeIpList CIDR must be rejected cleanly.
	badRec := adminReq(http.MethodPost, "/api/v1/decoy/rules", map[string]any{
		"name":          "bad-exclude",
		"matchType":     "auto_scraper",
		"nonChinaOnly":  true,
		"bareUAs":       "clash.meta",
		"excludeIpList": "not-an-ip/99",
		"targetType":    "groups",
		"targetGroups":  []string{"蜜罐池"},
	})
	var badResp struct {
		Code int `json:"code"`
	}
	_ = json.Unmarshal(badRec.Body.Bytes(), &badResp)
	if badResp.Code == 200 {
		t.Fatalf("expected invalid excludeIpList rejection, got %s", badRec.Body.String())
	}

	// 2. Create auto_scraper rule with an initial excludeIpList entry, verify partial PUT preserves it, and explicit "" clears it.
	createRec := adminReq(http.MethodPost, "/api/v1/decoy/rules", map[string]any{
		"name":                "auto-scraper-tokyo-test",
		"enabled":             true,
		"priority":            10,
		"scopeType":           "all",
		"matchType":           "auto_scraper",
		"nonChinaOnly":        true,
		"bareUAs":             "clash.meta,go-http-client/",
		"excludeIpList":       "203.0.113.7",
		"targetType":          "groups",
		"targetGroups":        []string{"蜜罐池"},
		"updateIntervalHours": 72,
	})
	var created struct {
		Code int              `json:"code"`
		Data models.DecoyRule `json:"data"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil || created.Code != 200 || created.Data.ExcludeIPList != "203.0.113.7" {
		t.Fatalf("create rule with excludeIpList failed: %s", createRec.Body.String())
	}

	// Partial toggle enabled=false must preserve excludeIpList.
	toggleOff := adminReq(http.MethodPut, fmt.Sprintf("/api/v1/decoy/rules/%d", created.Data.ID), map[string]any{"enabled": false})
	var toggled struct {
		Code int              `json:"code"`
		Data models.DecoyRule `json:"data"`
	}
	if err := json.Unmarshal(toggleOff.Body.Bytes(), &toggled); err != nil || toggled.Code != 200 || toggled.Data.Enabled || toggled.Data.ExcludeIPList != "203.0.113.7" {
		t.Fatalf("partial PUT lost excludeIpList: %s", toggleOff.Body.String())
	}

	// Explicit excludeIpList="" must clear it while re-enabling the rule.
	clearExclude := adminReq(http.MethodPut, fmt.Sprintf("/api/v1/decoy/rules/%d", created.Data.ID), map[string]any{
		"enabled":       true,
		"excludeIpList": "",
	})
	if err := json.Unmarshal(clearExclude.Body.Bytes(), &toggled); err != nil || toggled.Code != 200 || !toggled.Data.Enabled || toggled.Data.ExcludeIPList != "" {
		t.Fatalf("explicit empty excludeIpList failed to clear: %s", clearExclude.Body.String())
	}

	// 3. Before whitelisting: both 185.200.65.84 (Tokyo) and 45.205.27.248 (SG) with bare clash.meta hit decoy.
	tokyoHit := pull("185.200.65.84", "clash.meta")
	if tokyoHit.Code != http.StatusOK || !strings.Contains(tokyoHit.Body.String(), "Decoy-Group-Node") || strings.Contains(tokyoHit.Body.String(), "Real-HK-Pro") {
		t.Fatalf("expected 185.200.65.84 to hit decoy before exclude: status=%d body=%s", tokyoHit.Code, tokyoHit.Body.String())
	}
	if log, ok := models.FindSubLog(mainSub.ID, mainShare.ID, "185.200.65.84"); !ok || log.DecoyRuleID != created.Data.ID || log.DecoyLabel != "分组: 蜜罐池" {
		t.Fatalf("expected SubLog decoy metadata before exclude: ok=%v log=%+v", ok, log)
	}
	sgHit := pull("45.205.27.248", "clash.meta")
	if sgHit.Code != http.StatusOK || !strings.Contains(sgHit.Body.String(), "Decoy-Group-Node") || strings.Contains(sgHit.Body.String(), "Real-HK-Pro") {
		t.Fatalf("expected 45.205.27.248 to hit decoy: status=%d body=%s", sgHit.Code, sgHit.Body.String())
	}

	// 4. POST /api/v1/decoy/quick-exclude for 185.200.65.84 adds to excludeIpList and clears SubLogs decoy tag.
	exRec := adminReq(http.MethodPost, "/api/v1/decoy/quick-exclude", map[string]any{
		"ip":             "185.200.65.84",
		"subscriptionId": mainSub.ID,
		"shareId":        mainShare.ID,
		"ua":             "clash.meta",
	})
	var exResp struct {
		Code int                      `json:"code"`
		Data decoy.QuickExcludeResult `json:"data"`
	}
	if err := json.Unmarshal(exRec.Body.Bytes(), &exResp); err != nil || exResp.Code != 200 || exResp.Data.AffectedCount != 1 || len(exResp.Data.ExcludedRuleIDs) != 1 || exResp.Data.ExcludedRuleIDs[0] != created.Data.ID {
		t.Fatalf("quick-exclude failed: %s", exRec.Body.String())
	}
	if log, ok := models.FindSubLog(mainSub.ID, mainShare.ID, "185.200.65.84"); !ok || log.DecoyRuleID != 0 || log.DecoyLabel != "" {
		t.Fatalf("quick-exclude did not clear SubLog decoy fields: ok=%v log=%+v", ok, log)
	}

	// 5. After quick-exclude: 185.200.65.84 gets REAL nodes while 45.205.27.248 STILL hits decoy!
	tokyoAllowed := pull("185.200.65.84", "clash.meta")
	if tokyoAllowed.Code != http.StatusOK || !strings.Contains(tokyoAllowed.Body.String(), "Real-HK-Pro") || strings.Contains(tokyoAllowed.Body.String(), "Decoy-Group-Node") {
		t.Fatalf("whitelisted 185.200.65.84 did not receive real nodes: status=%d body=%s", tokyoAllowed.Code, tokyoAllowed.Body.String())
	}
	if log, ok := models.FindSubLog(mainSub.ID, mainShare.ID, "185.200.65.84"); !ok || log.DecoyRuleID != 0 || log.DecoyLabel != "" {
		t.Fatalf("whitelisted pull should keep SubLog decoy fields clear: ok=%v log=%+v", ok, log)
	}
	sgStillDecoy := pull("45.205.27.248", "clash.meta")
	if sgStillDecoy.Code != http.StatusOK || !strings.Contains(sgStillDecoy.Body.String(), "Decoy-Group-Node") || strings.Contains(sgStillDecoy.Body.String(), "Real-HK-Pro") {
		t.Fatalf("non-whitelisted 45.205.27.248 should still hit decoy: status=%d body=%s", sgStillDecoy.Code, sgStillDecoy.Body.String())
	}

	// 6. POST /api/v1/decoy/quick-unexclude removes 185.200.65.84 -> it hits decoy again!
	unexRec := adminReq(http.MethodPost, "/api/v1/decoy/quick-unexclude", map[string]any{
		"ip":             "185.200.65.84",
		"subscriptionId": mainSub.ID,
		"shareId":        mainShare.ID,
	})
	var unexResp struct {
		Code int                        `json:"code"`
		Data decoy.QuickUnexcludeResult `json:"data"`
	}
	if err := json.Unmarshal(unexRec.Body.Bytes(), &unexResp); err != nil || unexResp.Code != 200 || unexResp.Data.RemovedCount != 1 || len(unexResp.Data.AffectedRuleIDs) != 1 || unexResp.Data.AffectedRuleIDs[0] != created.Data.ID {
		t.Fatalf("quick-unexclude failed: %s", unexRec.Body.String())
	}

	tokyoDecoyAgain := pull("185.200.65.84", "clash.meta")
	if tokyoDecoyAgain.Code != http.StatusOK || !strings.Contains(tokyoDecoyAgain.Body.String(), "Decoy-Group-Node") || strings.Contains(tokyoDecoyAgain.Body.String(), "Real-HK-Pro") {
		t.Fatalf("185.200.65.84 should hit decoy again after quick-unexclude: status=%d body=%s", tokyoDecoyAgain.Code, tokyoDecoyAgain.Body.String())
	}

	models.WaitForPendingDecoyHits()
}
