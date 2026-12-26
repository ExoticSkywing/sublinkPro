package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"

	"github.com/gin-gonic/gin"
)

func setupPerfSlimAPITestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db := testutil.OpenMemoryDB(t, "perf_slim_api_test")
	if err := db.AutoMigrate(
		&models.Node{},
		&models.Airport{},
		&models.Subcription{},
		&models.SubLogs{},
		&models.SubcriptionNode{},
		&models.SubcriptionGroup{},
		&models.SubcriptionAirport{},
		&models.SubcriptionScript{},
		&models.Script{},
		&models.SubscriptionShare{},
		&models.SystemSetting{},
	); err != nil {
		t.Fatalf("auto migrate perf slim tables: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = true

	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}
	if err := models.InitAirportCache(); err != nil {
		t.Fatalf("init airport cache: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("init subcription cache: %v", err)
	}
	if err := models.InitSubLogsCache(); err != nil {
		t.Fatalf("init sub logs cache: %v", err)
	}
	if err := models.InitSubscriptionShareCache(); err != nil {
		t.Fatalf("init share cache: %v", err)
	}
	if err := models.InitSettingCache(); err != nil {
		t.Fatalf("init setting cache: %v", err)
	}

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		if oldDB != nil {
			_ = models.InitNodeCache()
			_ = models.InitAirportCache()
			_ = models.InitSubcriptionCache()
			_ = models.InitSubLogsCache()
			_ = models.InitSubscriptionShareCache()
			_ = models.InitSettingCache()
		}
		testutil.CloseDB(t, db)
	})
}

func TestNodeGetPaginatedStripsPurityDetailAndDetailReturnsFull(t *testing.T) {
	setupPerfSlimAPITestDB(t)

	bigDetail := `{"version":2,"score":9,"tier":"S","providers":{"ippure":{"fraudScore":9},"padding":"` + strings.Repeat("a", 5000) + `"}}`
	node := &models.Node{
		Name:           "hk-residential-1",
		LinkName:       "origin-hk-1",
		NameMode:       models.NodeNameModeRemark,
		Link:           "vless://uuid@203.0.113.1:443#origin-hk-1",
		Protocol:       "vless",
		LinkCountry:    "HK",
		LandingIP:      "203.0.113.99",
		Group:          "VIP",
		Source:         "airport-1",
		Tags:           "residential,hk",
		IsResidential:  true,
		IsBroadcast:    false,
		FraudScore:     9,
		PurityScore:    9,
		PurityTier:     models.PurityTierS,
		PurityDetail:   bigDetail,
		QualityStatus:  models.QualityStatusSuccess,
		QualityCheckAt: "2026-12-26 10:15:00",
		UnlockSummary:  `{"providers":[{"provider":"netflix","status":"available"}]}`,
	}
	if err := node.Add(); err != nil {
		t.Fatalf("add node: %v", err)
	}

	// 1. 分页 NodeGet 默认剔除 PurityDetail，但保留所有其他核心字段
	pagedResp := performAPIGET(t, "/api/v1/nodes/get?page=1&pageSize=10", NodeGet)
	if pagedResp.Code != 200 {
		t.Fatalf("paginated NodeGet failed: %+v", pagedResp)
	}
	var pagedPayload struct {
		Items      []models.Node `json:"items"`
		Total      int64         `json:"total"`
		Page       int           `json:"page"`
		PageSize   int           `json:"pageSize"`
		TotalPages int           `json:"totalPages"`
	}
	if err := json.Unmarshal(pagedResp.Data, &pagedPayload); err != nil {
		t.Fatalf("unmarshal paginated NodeGet: %v", err)
	}
	if pagedPayload.Total != 1 || len(pagedPayload.Items) != 1 {
		t.Fatalf("unexpected paginated count: total=%d items=%d", pagedPayload.Total, len(pagedPayload.Items))
	}
	got := pagedPayload.Items[0]
	if got.PurityDetail != "" {
		t.Fatalf("expected paginated NodeGet to omit PurityDetail, got len=%d", len(got.PurityDetail))
	}
	if got.PurityScore != 9 || got.PurityTier != models.PurityTierS || got.FraudScore != 9 ||
		!got.IsResidential || got.IsBroadcast || got.QualityStatus != models.QualityStatusSuccess ||
		got.QualityCheckAt != "2026-12-26 10:15:00" || got.LandingIP != "203.0.113.99" ||
		got.Link != node.Link || got.Tags != "residential,hk" || got.UnlockSummary == "" {
		t.Fatalf("paginated NodeGet lost non-PurityDetail fields: %+v", got)
	}
	// 确认缓存原始结构体绝对未被修改
	if cached, ok := models.GetNodeByID(node.ID); !ok || cached.PurityDetail != bigDetail {
		t.Fatalf("nodeCache mutated after paginated NodeGet: ok=%v len=%d", ok, len(cached.PurityDetail))
	}

	// 2. includePurityDetail=true 时返回完整 PurityDetail
	fullPagedResp := performAPIGET(t, "/api/v1/nodes/get?page=1&pageSize=10&includePurityDetail=true", NodeGet)
	if fullPagedResp.Code != 200 {
		t.Fatalf("includePurityDetail=true NodeGet failed: %+v", fullPagedResp)
	}
	var fullPagedPayload struct {
		Items []models.Node `json:"items"`
	}
	if err := json.Unmarshal(fullPagedResp.Data, &fullPagedPayload); err != nil {
		t.Fatalf("unmarshal includePurityDetail response: %v", err)
	}
	if len(fullPagedPayload.Items) != 1 || fullPagedPayload.Items[0].PurityDetail != bigDetail {
		t.Fatalf("includePurityDetail=true did not preserve full PurityDetail")
	}

	// 3. GET /api/v1/nodes/detail?id=<id> 返回完整节点（含完整 PurityDetail）
	detailResp := performAPIGET(t, fmt.Sprintf("/api/v1/nodes/detail?id=%d", node.ID), NodeGetDetail)
	if detailResp.Code != 200 || detailResp.Msg != "node detail get" {
		t.Fatalf("NodeGetDetail unexpected response: code=%d msg=%q", detailResp.Code, detailResp.Msg)
	}
	var detailNode models.Node
	if err := json.Unmarshal(detailResp.Data, &detailNode); err != nil {
		t.Fatalf("unmarshal NodeGetDetail data: %v", err)
	}
	if detailNode.ID != node.ID || detailNode.PurityDetail != bigDetail {
		t.Fatalf("NodeGetDetail missing full PurityDetail: id=%d len=%d", detailNode.ID, len(detailNode.PurityDetail))
	}

	// 4. 非法或不存在 ID 返回错误
	if badResp := performAPIGET(t, "/api/v1/nodes/detail?id=0", NodeGetDetail); badResp.Code == 200 {
		t.Fatalf("expected invalid id error, got %+v", badResp)
	}
	if missingResp := performAPIGET(t, "/api/v1/nodes/detail?id=999999", NodeGetDetail); missingResp.Code == 200 {
		t.Fatalf("expected not-found error, got %+v", missingResp)
	}
}

func TestSubGetSlimsLogsAndSubGetLogsReturnsFull(t *testing.T) {
	setupPerfSlimAPITestDB(t)

	bigDetail := `{"version":2,"score":15,"tier":"A","blob":"` + strings.Repeat("b", 5000) + `"}`
	node := &models.Node{
		Name:          "sub-node-1",
		LinkName:      "sub-node-1",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@203.0.113.5:8388#sub-node-1",
		Protocol:      "ss",
		PurityScore:   15,
		PurityTier:    models.PurityTierA,
		PurityDetail:  bigDetail,
		QualityStatus: models.QualityStatusSuccess,
	}
	if err := node.Add(); err != nil {
		t.Fatalf("add node: %v", err)
	}

	sub := &models.Subcription{Name: "perf-sub", RefreshUsageOnRequest: true}
	if err := sub.Add(); err != nil {
		t.Fatalf("add sub: %v", err)
	}
	sub.Nodes = []models.Node{*node}
	if err := sub.AddNode(); err != nil {
		t.Fatalf("add sub node: %v", err)
	}

	for i := 1; i <= 5; i++ {
		logEntry := &models.SubLogs{
			IP:            fmt.Sprintf("198.51.100.%d", i),
			Date:          fmt.Sprintf("2026-12-26 10:0%d:00", i),
			Addr:          "HK",
			Count:         i,
			SubcriptionID: sub.ID,
			Client:        "Clash",
		}
		if err := logEntry.Add(); err != nil {
			t.Fatalf("add sub log %d: %v", i, err)
		}
	}

	// 1. SubGet 分页响应只返回 SubLogCount，不塞入 SubLogs 数组，且剥离节点 PurityDetail
	subResp := performAPIGET(t, "/api/v1/subcription/get?page=1&pageSize=10", SubGet)
	if subResp.Code != 200 {
		t.Fatalf("SubGet failed: %+v", subResp)
	}
	var subPaged struct {
		Items []struct {
			ID          int              `json:"ID"`
			Name        string           `json:"Name"`
			SubLogCount int              `json:"SubLogCount"`
			SubLogs     []models.SubLogs `json:"SubLogs"`
			Nodes       []models.Node    `json:"Nodes"`
		} `json:"items"`
		Total int64 `json:"total"`
	}
	if err := json.Unmarshal(subResp.Data, &subPaged); err != nil {
		t.Fatalf("unmarshal SubGet: %v", err)
	}
	if subPaged.Total != 1 || len(subPaged.Items) != 1 {
		t.Fatalf("unexpected SubGet items: total=%d len=%d", subPaged.Total, len(subPaged.Items))
	}
	item := subPaged.Items[0]
	if item.SubLogCount != 5 {
		t.Fatalf("SubLogCount = %d, want 5", item.SubLogCount)
	}
	if item.SubLogs == nil || len(item.SubLogs) != 0 {
		t.Fatalf("expected empty SubLogs array in SubGet, got %#v", item.SubLogs)
	}
	if len(item.Nodes) != 1 || item.Nodes[0].PurityDetail != "" {
		t.Fatalf("expected embedded node PurityDetail stripped in SubGet, got nodes=%+v", item.Nodes)
	}

	// 2. GET /api/v1/subcription/logs?subId=<id> 返回完整日志数组
	logsResp := performAPIGET(t, fmt.Sprintf("/api/v1/subcription/logs?subId=%d", sub.ID), SubGetLogs)
	if logsResp.Code != 200 || logsResp.Msg != "sub logs get" {
		t.Fatalf("SubGetLogs failed: code=%d msg=%q", logsResp.Code, logsResp.Msg)
	}
	var gotLogs []models.SubLogs
	if err := json.Unmarshal(logsResp.Data, &gotLogs); err != nil {
		t.Fatalf("unmarshal SubGetLogs: %v", err)
	}
	if len(gotLogs) != 5 {
		t.Fatalf("SubGetLogs len = %d, want 5", len(gotLogs))
	}

	// 3. 无日志的订阅返回空数组 [] 而非 null
	emptyLogsResp := performAPIGET(t, "/api/v1/subcription/logs?subId=99999", SubGetLogs)
	if emptyLogsResp.Code != 200 || strings.TrimSpace(string(emptyLogsResp.Data)) != "[]" {
		t.Fatalf("expected empty array for unknown subId, got code=%d data=%s", emptyLogsResp.Code, string(emptyLogsResp.Data))
	}

	// 4. 非法 subId 返回错误
	if badResp := performAPIGET(t, "/api/v1/subcription/logs?subId=invalid", SubGetLogs); badResp.Code == 200 {
		t.Fatalf("expected error for invalid subId, got %+v", badResp)
	}
}

func TestShareLogsDefaultArrayAndOptionalPagination(t *testing.T) {
	setupPerfSlimAPITestDB(t)

	shareID := 42
	for i := 1; i <= 5; i++ {
		logEntry := &models.SubLogs{
			IP:            fmt.Sprintf("203.0.113.%d", i),
			Date:          fmt.Sprintf("2026-12-26 11:0%d:00", i),
			Addr:          "JP",
			Count:         i,
			SubcriptionID: 1,
			ShareID:       shareID,
		}
		if err := logEntry.Add(); err != nil {
			t.Fatalf("add share log %d: %v", i, err)
		}
	}

	performShareLogs := func(rawURL string) *httptest.ResponseRecorder {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, rawURL, nil)
		ShareLogs(c)
		return rec
	}

	// 1. 默认不带分页参数 -> 返回完整数组
	recFull := performShareLogs(fmt.Sprintf("/api/v1/shares/logs?shareId=%d", shareID))
	if recFull.Code != http.StatusOK {
		t.Fatalf("ShareLogs full status = %d", recFull.Code)
	}
	var fullResp struct {
		Code int              `json:"code"`
		Data []models.SubLogs `json:"data"`
	}
	if err := json.Unmarshal(recFull.Body.Bytes(), &fullResp); err != nil {
		t.Fatalf("unmarshal full ShareLogs: %v body=%s", err, recFull.Body.String())
	}
	if fullResp.Code != 200 || len(fullResp.Data) != 5 {
		t.Fatalf("full ShareLogs = (code=%d len=%d), want (200, 5)", fullResp.Code, len(fullResp.Data))
	}

	// 2. 携带 page & pageSize -> 返回分页对象并按日期倒序排列
	recPage1 := performShareLogs(fmt.Sprintf("/api/v1/shares/logs?shareId=%d&page=1&pageSize=2", shareID))
	var page1Resp struct {
		Code int `json:"code"`
		Data struct {
			Items      []models.SubLogs `json:"items"`
			Total      int              `json:"total"`
			Page       int              `json:"page"`
			PageSize   int              `json:"pageSize"`
			TotalPages int              `json:"totalPages"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recPage1.Body.Bytes(), &page1Resp); err != nil {
		t.Fatalf("unmarshal paged ShareLogs: %v", err)
	}
	if page1Resp.Code != 200 || page1Resp.Data.Total != 5 || page1Resp.Data.Page != 1 ||
		page1Resp.Data.PageSize != 2 || page1Resp.Data.TotalPages != 3 || len(page1Resp.Data.Items) != 2 {
		t.Fatalf("unexpected page1 ShareLogs: %+v", page1Resp)
	}
	if page1Resp.Data.Items[0].Date != "2026-12-26 11:05:00" || page1Resp.Data.Items[1].Date != "2026-12-26 11:04:00" {
		t.Fatalf("unexpected page1 ordering: %+v", page1Resp.Data.Items)
	}

	// 3. 超出页码返回空数组 []
	recPage4 := performShareLogs(fmt.Sprintf("/api/v1/shares/logs?shareId=%d&page=4&pageSize=2", shareID))
	var page4Resp struct {
		Code int `json:"code"`
		Data struct {
			Items      []models.SubLogs `json:"items"`
			Total      int              `json:"total"`
			TotalPages int              `json:"totalPages"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recPage4.Body.Bytes(), &page4Resp); err != nil {
		t.Fatalf("unmarshal page4 ShareLogs: %v", err)
	}
	if page4Resp.Data.Items == nil || len(page4Resp.Data.Items) != 0 || page4Resp.Data.Total != 5 || page4Resp.Data.TotalPages != 3 {
		t.Fatalf("unexpected page4 ShareLogs: %+v", page4Resp)
	}
}
