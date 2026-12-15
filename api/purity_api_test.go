package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"sublink/cache"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/services/purity"
	"sublink/services/subcache"
	"sublink/utils"

	regexp2 "github.com/dlclark/regexp2/v2"
	"github.com/gin-gonic/gin"
	mihomoconfig "github.com/metacubex/mihomo/config"
	"github.com/metacubex/mihomo/constant"
	_ "github.com/metacubex/mihomo/hub/executor"
	"gopkg.in/yaml.v3"
)

func setupPurityAPITestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db := testutil.OpenMemoryDB(t, "purity_api_test")
	if err := db.AutoMigrate(
		&models.Node{},
		&models.LandingIPPurityCache{},
		&models.Subcription{},
		&models.SubcriptionNode{},
		&models.SubcriptionGroup{},
		&models.SubcriptionAirport{},
		&models.SubcriptionScript{},
		&models.SubscriptionShare{},
		&models.SubscriptionChainRule{},
		&models.Script{},
		&models.Airport{},
		&models.CountryRule{},
		&models.SystemSetting{},
	); err != nil {
		t.Fatalf("auto migrate purity api tables: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = true

	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("init subcription cache: %v", err)
	}
	if err := models.InitSubscriptionShareCache(); err != nil {
		t.Fatalf("init subscription share cache: %v", err)
	}
	if err := models.InitChainRuleCache(); err != nil {
		t.Fatalf("init chain rule cache: %v", err)
	}
	if err := models.InitScriptCache(); err != nil {
		t.Fatalf("init script cache: %v", err)
	}
	if err := models.InitAirportCache(); err != nil {
		t.Fatalf("init airport cache: %v", err)
	}
	if err := models.InitSettingCache(); err != nil {
		t.Fatalf("init setting cache: %v", err)
	}
	if err := models.InitCountryRuleCache(); err != nil {
		t.Fatalf("init country rule cache: %v", err)
	}
	subcache.ResetForTest()

	t.Cleanup(func() {
		models.WaitForPendingAccessRecords()
		subcache.ResetForTest()
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		if oldDB != nil {
			_ = models.InitNodeCache()
			_ = models.InitSubcriptionCache()
			_ = models.InitSubscriptionShareCache()
			_ = models.InitChainRuleCache()
			_ = models.InitScriptCache()
			_ = models.InitAirportCache()
			_ = models.InitSettingCache()
			_ = models.InitCountryRuleCache()
		}
		testutil.CloseDB(t, db)
	})
}

func performAPIGET(t *testing.T, target string, handler gin.HandlerFunc) apiJSONResponse {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	handler(c)
	return decodeAPIResponse(t, rec)
}

func performAPIJSONPost(t *testing.T, target string, body string, handler gin.HandlerFunc) apiJSONResponse {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, target, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	handler(c)
	return decodeAPIResponse(t, rec)
}

func performAPIFormPost(t *testing.T, target string, form url.Values, handler gin.HandlerFunc) apiJSONResponse {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, target, strings.NewReader(form.Encode()))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler(c)
	return decodeAPIResponse(t, rec)
}

func seedPurityTestNodes(t *testing.T) map[string]models.Node {
	t.Helper()
	specs := []models.Node{
		{
			Name:          "node-s",
			LinkName:      "node-s",
			Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.1.1:8388#node-s",
			Source:        "manual",
			QualityStatus: models.QualityStatusSuccess,
			FraudScore:    5,
			IsResidential: true,
			PurityScore:   5,
			PurityTier:    models.PurityTierS,
		},
		{
			Name:          "node-a",
			LinkName:      "node-a",
			Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.1.2:8388#node-a",
			Source:        "manual",
			QualityStatus: models.QualityStatusSuccess,
			FraudScore:    18,
			PurityScore:   18,
			PurityTier:    models.PurityTierA,
		},
		{
			Name:          "node-b",
			LinkName:      "node-b",
			Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.1.3:8388#node-b",
			Source:        "manual",
			QualityStatus: models.QualityStatusSuccess,
			FraudScore:    38,
			PurityScore:   38,
			PurityTier:    models.PurityTierB,
		},
		{
			Name:          "node-d",
			LinkName:      "node-d",
			Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.1.4:8388#node-d",
			Source:        "manual",
			QualityStatus: models.QualityStatusSuccess,
			FraudScore:    88,
			PurityScore:   88,
			PurityTier:    models.PurityTierD,
		},
		{
			Name:          "node-untested",
			LinkName:      "node-untested",
			Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.1.5:8388#node-untested",
			Source:        "manual",
			QualityStatus: models.QualityStatusUntested,
			FraudScore:    -1,
			PurityScore:   -1,
			PurityTier:    "",
		},
	}
	byName := make(map[string]models.Node, len(specs))
	for i := range specs {
		if err := specs[i].Add(); err != nil {
			t.Fatalf("seed node %s: %v", specs[i].Name, err)
		}
		byName[specs[i].Name] = specs[i]
	}
	return byName
}

func TestNodeGetAndIDsPurityFilterAndSort(t *testing.T) {
	setupPurityAPITestDB(t)
	seeded := seedPurityTestNodes(t)

	// 1. Multi-select purityTiers[] including "untested" across both NodeGet and NodeGetIDs.
	getResp := performAPIGET(t, "/api/v1/nodes/get?purityTiers[]=S&purityTiers[]=untested", NodeGet)
	if getResp.Code != 200 {
		t.Fatalf("NodeGet purityTiers[] failed: %+v", getResp)
	}
	var gotNodes []models.Node
	if err := json.Unmarshal(getResp.Data, &gotNodes); err != nil {
		t.Fatalf("unmarshal NodeGet nodes: %v", err)
	}
	if len(gotNodes) != 2 {
		t.Fatalf("expected 2 nodes for purityTiers[]=[S,untested], got %d (%+v)", len(gotNodes), gotNodes)
	}

	idsResp := performAPIGET(t, "/api/v1/nodes/ids?purityTiers[]=S&purityTiers[]=untested", NodeGetIDs)
	if idsResp.Code != 200 {
		t.Fatalf("NodeGetIDs purityTiers[] failed: %+v", idsResp)
	}
	var gotIDs []int
	if err := json.Unmarshal(idsResp.Data, &gotIDs); err != nil {
		t.Fatalf("unmarshal NodeGetIDs: %v", err)
	}
	wantIDs := map[int]bool{
		seeded["node-s"].ID:        true,
		seeded["node-untested"].ID: true,
	}
	if len(gotIDs) != len(wantIDs) {
		t.Fatalf("NodeGetIDs len = %d, want %d (got=%v)", len(gotIDs), len(wantIDs), gotIDs)
	}
	for _, id := range gotIDs {
		if !wantIDs[id] {
			t.Fatalf("unexpected node ID %d in purityTiers[]=[S,untested] result %v", id, gotIDs)
		}
	}

	// 2. Comma-separated purityTiers=a,d (case-insensitive) + paginated NodeGet.
	paginatedResp := performAPIGET(t, "/api/v1/nodes/get?purityTiers=a,d&page=1&pageSize=10&sortBy=purity&sortOrder=desc", NodeGet)
	if paginatedResp.Code != 200 {
		t.Fatalf("paginated NodeGet purityTiers=a,d failed: %+v", paginatedResp)
	}
	var pagePayload struct {
		Items []models.Node `json:"items"`
		Total int64         `json:"total"`
	}
	if err := json.Unmarshal(paginatedResp.Data, &pagePayload); err != nil {
		t.Fatalf("unmarshal paginated NodeGet: %v", err)
	}
	if pagePayload.Total != 2 || len(pagePayload.Items) != 2 {
		t.Fatalf("expected total=2 items=2 for purityTiers=a,d, got total=%d len=%d", pagePayload.Total, len(pagePayload.Items))
	}
	if pagePayload.Items[0].ID != seeded["node-d"].ID || pagePayload.Items[1].ID != seeded["node-a"].ID {
		t.Fatalf("expected desc purity order [node-d, node-a], got [%s, %s]", pagePayload.Items[0].Name, pagePayload.Items[1].Name)
	}

	idsCommaResp := performAPIGET(t, "/api/v1/nodes/ids?purityTiers=a,d", NodeGetIDs)
	var commaIDs []int
	if err := json.Unmarshal(idsCommaResp.Data, &commaIDs); err != nil {
		t.Fatalf("unmarshal comma NodeGetIDs: %v", err)
	}
	if len(commaIDs) != 2 {
		t.Fatalf("expected 2 IDs for purityTiers=a,d, got %v", commaIDs)
	}

	// 3. Backwards-compatible singular purityTier=b.
	singleResp := performAPIGET(t, "/api/v1/nodes/ids?purityTier=b", NodeGetIDs)
	var singleIDs []int
	if err := json.Unmarshal(singleResp.Data, &singleIDs); err != nil {
		t.Fatalf("unmarshal singular purityTier IDs: %v", err)
	}
	if len(singleIDs) != 1 || singleIDs[0] != seeded["node-b"].ID {
		t.Fatalf("purityTier=b IDs = %v, want [%d]", singleIDs, seeded["node-b"].ID)
	}

	// 4. sortBy=purity asc & desc always keep untested node at the very end.
	ascResp := performAPIGET(t, "/api/v1/nodes/get?sortBy=purity&sortOrder=asc", NodeGet)
	var ascNodes []models.Node
	if err := json.Unmarshal(ascResp.Data, &ascNodes); err != nil {
		t.Fatalf("unmarshal asc purity nodes: %v", err)
	}
	wantAsc := []string{"node-s", "node-a", "node-b", "node-d", "node-untested"}
	if len(ascNodes) != len(wantAsc) {
		t.Fatalf("asc nodes count = %d, want %d", len(ascNodes), len(wantAsc))
	}
	for i, want := range wantAsc {
		if ascNodes[i].Name != want {
			t.Fatalf("asc[%d] = %q, want %q", i, ascNodes[i].Name, want)
		}
	}

	descResp := performAPIGET(t, "/api/v1/nodes/get?sortBy=purity&sortOrder=desc", NodeGet)
	var descNodes []models.Node
	if err := json.Unmarshal(descResp.Data, &descNodes); err != nil {
		t.Fatalf("unmarshal desc purity nodes: %v", err)
	}
	wantDesc := []string{"node-d", "node-b", "node-a", "node-s", "node-untested"}
	if len(descNodes) != len(wantDesc) {
		t.Fatalf("desc nodes count = %d, want %d", len(descNodes), len(wantDesc))
	}
	for i, want := range wantDesc {
		if descNodes[i].Name != want {
			t.Fatalf("desc[%d] = %q, want %q", i, descNodes[i].Name, want)
		}
	}
}

func TestNodePurityCheckEndpoint(t *testing.T) {
	setupPurityAPITestDB(t)
	proxy := testutil.NewTrackingProxy(t, "")

	n1 := &models.Node{
		Name:          "hk-res-1",
		LinkName:      "hk-res-1",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@203.0.113.10:8388#hk-res-1",
		LandingIP:     "203.0.113.88",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    5,
		IsResidential: true,
	}
	n2 := &models.Node{
		Name:          "hk-res-2",
		LinkName:      "hk-res-2",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@203.0.113.11:8388#hk-res-2",
		LandingIP:     "203.0.113.88",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    5,
		IsResidential: true,
	}
	nOther := &models.Node{
		Name:          "jp-other",
		LinkName:      "jp-other",
		Link:          "ss://YWVzLTEyOC1nY206cGFzcw==@198.51.100.12:8388#jp-other",
		LandingIP:     "198.51.100.77",
		QualityStatus: models.QualityStatusSuccess,
		FraudScore:    45,
	}
	for _, n := range []*models.Node{n1, n2, nOther} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	var calls atomic.Int32
	var scamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case r.URL.Path == "/v1/info":
			_, _ = io.WriteString(w, `{"ip":"203.0.113.88","isBroadcast":false,"isResidential":true,"fraudScore":5}`)
		case strings.HasPrefix(r.URL.Path, "/203.0.113.88"):
			_, _ = io.WriteString(w, `{"ip":"203.0.113.88","isp":{"asn":"AS4760","org":"HKT","isp":"HKT"},"risk":{"risk_score":4,"is_datacenter":false}}`)
		case strings.HasPrefix(r.URL.Path, "/v2/203.0.113.88"):
			_, _ = io.WriteString(w, `{"status":"ok","203.0.113.88":{"proxy":"no","type":"Residential","risk":6,"provider":"HKT"}}`)
		case r.URL.Path == "/ip/203.0.113.88":
			scamCalls.Add(1)
			_, _ = io.WriteString(w, `<html><pre>{"score":"3"}</pre><table><tr><th>Firehol</th><td>No</td></tr><tr><th>Spamhaus</th><td>No</td></tr></table></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Cleanup(purity.SetDefaultClientForTest(purity.NewClient(purity.ClientConfig{
		IPPurePrimaryURL:   srv.URL + "/v1/info",
		IPPureFallbackURL:  srv.URL + "/v1/info",
		IPQueryBaseURL:     srv.URL,
		ProxyCheckBaseURL:  srv.URL,
		ScamalyticsBaseURL: srv.URL,
	})))
	t.Cleanup(purity.SetAdapterFactoryForTest(func(node models.Node) (constant.Proxy, error) {
		return proxy, nil
	}))

	// 1. Invalid requests must fail without touching upstream.
	for _, bad := range []struct {
		name string
		body string
	}{
		{"malformed json", `{bad`},
		{"zero id", `{"id":0}`},
		{"negative id", `{"id":-5}`},
		{"nonexistent node", `{"id":999999}`},
	} {
		t.Run(bad.name, func(t *testing.T) {
			resp := performAPIJSONPost(t, "/api/v1/nodes/purity-check", bad.body, NodePurityCheck)
			if resp.Code == 200 {
				t.Fatalf("expected error response for %s, got %+v", bad.name, resp)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid requests should trigger 0 upstream calls, got %d", calls.Load())
	}

	// 2. Valid request with includeScamalytics omitted (defaults to true) & force=true.
	reqBody := `{"id":` + strconv.Itoa(n1.ID) + `,"force":true}`
	resp1 := performAPIJSONPost(t, "/api/v1/nodes/purity-check", reqBody, NodePurityCheck)
	if resp1.Code != 200 || resp1.Msg != "纯净度检测完成" {
		t.Fatalf("unexpected purity-check response: %+v", resp1)
	}
	var payload1 purity.PurityCheckResponse
	if err := json.Unmarshal(resp1.Data, &payload1); err != nil {
		t.Fatalf("unmarshal PurityCheckResponse: %v data=%s", err, string(resp1.Data))
	}
	if payload1.Node.ID != n1.ID || payload1.Node.PurityTier != models.PurityTierS || payload1.Node.PurityScore < 0 {
		t.Fatalf("unexpected updated node: %+v", payload1.Node)
	}
	if payload1.Report.Tier != models.PurityTierS || payload1.Report.FromCache || len(payload1.Report.Sources) != 4 {
		t.Fatalf("unexpected 4-source report: %+v", payload1.Report)
	}
	if payload1.SiblingUpdatedCount != 2 {
		t.Fatalf("SiblingUpdatedCount = %d, want 2", payload1.SiblingUpdatedCount)
	}
	if calls.Load() != 4 || scamCalls.Load() != 1 {
		t.Fatalf("expected 4 total / 1 scamalytics call, got %d / %d", calls.Load(), scamCalls.Load())
	}

	// Sibling sharing the same landing IP should be updated; unrelated node must stay untouched.
	sib, ok := models.GetNodeByID(n2.ID)
	if !ok || sib.PurityTier != models.PurityTierS || sib.PurityScore != payload1.Report.Score {
		t.Fatalf("sibling n2 not updated: %+v", sib)
	}
	other, ok := models.GetNodeByID(nOther.ID)
	if !ok || other.PurityTier == models.PurityTierS {
		t.Fatalf("unrelated node should not receive S tier: %+v", other)
	}

	// 3. Second call on sibling with force=false reuses 7-day cache (0 new HTTP calls).
	resp2 := performAPIJSONPost(t, "/api/v1/nodes/purity-check", `{"id":`+strconv.Itoa(n2.ID)+`,"force":false}`, NodePurityCheck)
	if resp2.Code != 200 {
		t.Fatalf("cached purity-check failed: %+v", resp2)
	}
	var payload2 purity.PurityCheckResponse
	if err := json.Unmarshal(resp2.Data, &payload2); err != nil {
		t.Fatalf("unmarshal cached PurityCheckResponse: %v", err)
	}
	if !payload2.Report.FromCache || payload2.Report.Tier != models.PurityTierS {
		t.Fatalf("expected cached S report, got %+v", payload2.Report)
	}
	if calls.Load() != 4 {
		t.Fatalf("cache hit should trigger 0 extra calls, got %d", calls.Load())
	}

	// 4. Explicit includeScamalytics=false & force=true skips Scamalytics (3 calls).
	resp3 := performAPIJSONPost(t, "/api/v1/nodes/purity-check", `{"id":`+strconv.Itoa(n1.ID)+`,"includeScamalytics":false,"force":true}`, NodePurityCheck)
	if resp3.Code != 200 {
		t.Fatalf("3-source purity-check failed: %+v", resp3)
	}
	var payload3 purity.PurityCheckResponse
	if err := json.Unmarshal(resp3.Data, &payload3); err != nil {
		t.Fatalf("unmarshal 3-source PurityCheckResponse: %v", err)
	}
	if len(payload3.Report.Sources) != 3 || scamCalls.Load() != 1 {
		t.Fatalf("expected 3 sources without scamalytics call, got sources=%v scamCalls=%d", payload3.Report.Sources, scamCalls.Load())
	}
}

func TestSubscriptionAndPreviewPurityTiers(t *testing.T) {
	setupPurityAPITestDB(t)
	seeded := seedPurityTestNodes(t)
	allNodeIDs := []int{
		seeded["node-s"].ID,
		seeded["node-a"].ID,
		seeded["node-b"].ID,
		seeded["node-d"].ID,
		seeded["node-untested"].ID,
	}
	nodeIDStrings := make([]string, 0, len(allNodeIDs))
	for _, id := range allNodeIDs {
		nodeIDStrings = append(nodeIDStrings, strconv.Itoa(id))
	}
	nodeIDsCSV := strings.Join(nodeIDStrings, ",")

	// 1. SubAdd persists normalized PurityTiers and bumps subscription render version.
	verBeforeAdd := cache.GetSubscriptionRenderVersion()
	addResp := performAPIFormPost(t, "/api/v1/subcription/add", url.Values{
		"name":         {"purity-sub"},
		"nodeIds":      {nodeIDsCSV},
		"PurityTiers":  {"a, s, invalid, A"},
		"NodeNameRule": {"$Name [$PurityTier-$PurityScore]"},
	}, SubAdd)
	if addResp.Code != 200 {
		t.Fatalf("SubAdd failed: %+v", addResp)
	}
	if cache.GetSubscriptionRenderVersion() <= verBeforeAdd {
		t.Fatalf("expected SubAdd to bump subscription render version")
	}

	var storedSub models.Subcription
	storedSub.Name = "purity-sub"
	if err := storedSub.Find(); err != nil {
		t.Fatalf("find created subscription: %v", err)
	}
	if storedSub.PurityTiers != "S,A" {
		t.Fatalf("stored PurityTiers = %q, want %q", storedSub.PurityTiers, "S,A")
	}

	// Saved subscription preview respects PurityTiers and renders $PurityTier / $PurityScore.
	savedPrevResp := performAPIJSONPost(t, "/api/v1/subcription/preview", `{"SubscriptionID":`+strconv.Itoa(storedSub.ID)+`}`, PreviewSubscriptionNodes)
	if savedPrevResp.Code != 200 {
		t.Fatalf("saved PreviewSubscriptionNodes failed: %+v", savedPrevResp)
	}
	var savedPreview models.PreviewResult
	if err := json.Unmarshal(savedPrevResp.Data, &savedPreview); err != nil {
		t.Fatalf("unmarshal saved preview: %v", err)
	}
	if len(savedPreview.Nodes) != 2 {
		t.Fatalf("saved preview node count = %d, want 2 (S,A)", len(savedPreview.Nodes))
	}
	if savedPreview.Nodes[0].PreviewName != "node-s [S-5]" || savedPreview.Nodes[1].PreviewName != "node-a [A-18]" {
		t.Fatalf("unexpected saved preview names: %q, %q", savedPreview.Nodes[0].PreviewName, savedPreview.Nodes[1].PreviewName)
	}

	// 2. Draft form preview with PurityTiers & $PurityTier/$PurityScore rule.
	formPreviewReq, err := json.Marshal(PreviewRequest{
		NodeIDs:      allNodeIDs,
		PurityTiers:  "s, untested",
		NodeNameRule: "$Name|$PurityTier|$PurityScore",
	})
	if err != nil {
		t.Fatalf("marshal PreviewRequest: %v", err)
	}
	formPrevResp := performAPIJSONPost(t, "/api/v1/subcription/preview", string(formPreviewReq), PreviewSubscriptionNodes)
	if formPrevResp.Code != 200 {
		t.Fatalf("form PreviewSubscriptionNodes failed: %+v", formPrevResp)
	}
	var formPreview models.PreviewResult
	if err := json.Unmarshal(formPrevResp.Data, &formPreview); err != nil {
		t.Fatalf("unmarshal form preview: %v", err)
	}
	if formPreview.TotalCount != 5 || formPreview.FilteredCount != 2 || len(formPreview.Nodes) != 2 {
		t.Fatalf("unexpected form preview counts: total=%d filtered=%d len=%d", formPreview.TotalCount, formPreview.FilteredCount, len(formPreview.Nodes))
	}
	if formPreview.Nodes[0].PreviewName != "node-s|S|5" || formPreview.Nodes[1].PreviewName != "node-untested||" {
		t.Fatalf("unexpected form preview names: %q, %q", formPreview.Nodes[0].PreviewName, formPreview.Nodes[1].PreviewName)
	}

	// 3. SubUpdate supports lowercase purityTiers fallback and bumps render version.
	verBeforeUpdate := cache.GetSubscriptionRenderVersion()
	updResp := performAPIFormPost(t, "/api/v1/subcription/update", url.Values{
		"oldname":      {"purity-sub"},
		"name":         {"purity-sub"},
		"nodeIds":      {nodeIDsCSV},
		"purityTiers":  {"b, untested"},
		"NodeNameRule": {"$Name-$PurityTier"},
	}, SubUpdate)
	if updResp.Code != 200 {
		t.Fatalf("SubUpdate failed: %+v", updResp)
	}
	if cache.GetSubscriptionRenderVersion() <= verBeforeUpdate {
		t.Fatalf("expected SubUpdate to bump subscription render version")
	}

	var updatedSub models.Subcription
	updatedSub.ID = storedSub.ID
	if err := updatedSub.Find(); err != nil {
		t.Fatalf("reload updated subscription: %v", err)
	}
	if updatedSub.PurityTiers != "B,untested" {
		t.Fatalf("updated PurityTiers = %q, want %q", updatedSub.PurityTiers, "B,untested")
	}

	// Verify saved subscription reflects updated filter B + untested.
	updatedPrevResp := performAPIJSONPost(t, "/api/v1/subcription/preview", `{"SubscriptionID":`+strconv.Itoa(storedSub.ID)+`}`, PreviewSubscriptionNodes)
	var updatedPreview models.PreviewResult
	if err := json.Unmarshal(updatedPrevResp.Data, &updatedPreview); err != nil {
		t.Fatalf("unmarshal updated preview: %v", err)
	}
	if len(updatedPreview.Nodes) != 2 || updatedPreview.Nodes[0].PreviewName != "node-b-B" || updatedPreview.Nodes[1].PreviewName != "node-untested-" {
		t.Fatalf("unexpected updated preview nodes: %+v", updatedPreview.Nodes)
	}

	// 4. SubUpdate clearing PurityTiers resets filter to unlimited.
	clearResp := performAPIFormPost(t, "/api/v1/subcription/update", url.Values{
		"oldname":     {"purity-sub"},
		"name":        {"purity-sub"},
		"nodeIds":     {nodeIDsCSV},
		"PurityTiers": {""},
	}, SubUpdate)
	if clearResp.Code != 200 {
		t.Fatalf("SubUpdate clear failed: %+v", clearResp)
	}
	var clearedSub models.Subcription
	clearedSub.ID = storedSub.ID
	if err := clearedSub.Find(); err != nil {
		t.Fatalf("reload cleared subscription: %v", err)
	}
	if clearedSub.PurityTiers != "" {
		t.Fatalf("cleared PurityTiers = %q, want empty", clearedSub.PurityTiers)
	}
}

func TestClashSubscriptionPurityPlaceholderEndToEnd(t *testing.T) {
	setupPurityAPITestDB(t)
	for _, rule := range []models.CountryRule{
		{CountryCode: "HK", CountryName: "香港", Pattern: "HK|香港", Enabled: true},
		{CountryCode: "TW", CountryName: "台湾", Pattern: "TW|台湾", Enabled: true},
		{CountryCode: "US", CountryName: "美国", Pattern: "US|美国", Enabled: true},
		{CountryCode: "JP", CountryName: "日本", Pattern: "JP|日本", Enabled: true},
	} {
		r := rule
		if err := r.Add(); err != nil {
			t.Fatalf("seed country rule %s: %v", r.CountryCode, err)
		}
	}
	utils.SetProtocolLinkFuncs(protocol.GetProtocolLabelFromLink, protocol.RenameNodeLink)
	t.Cleanup(func() {
		utils.SetProtocolLinkFuncs(nil, nil)
	})

	dir, err := os.MkdirTemp(".", "clash-purity-api-test-*")
	if err != nil {
		t.Fatalf("create local temp dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})

	aclContent := strings.Join([]string{
		"[custom]",
		"custom_proxy_group=🚩 节点选择`select`[]👋 手动切换`[]🇭🇰 香港手动 🕹`[]🇹🇼 台湾手动 🕹`[]🇺🇸 美国手动 🕹",
		"custom_proxy_group=👋 手动切换`select`.*",
		"custom_proxy_group=💬 AI&谷歌 (建议手动固定)`select`" + protocol.PuritySANonHKPlaceholder,
		"custom_proxy_group=TikTok`select`" + protocol.PuritySANonHKPlaceholder,
		"custom_proxy_group=🇭🇰 香港手动 🕹`select`(^(?=.*(?:🇭🇰|香港|[Hh][Kk])).*$)",
		"custom_proxy_group=🇹🇼 台湾手动 🕹`select`(^(?=.*(?:🇹🇼|台湾|[Tt][Ww])).*$)",
		"custom_proxy_group=🇺🇸 美国手动 🕹`select`(^(?=.*(?:🇺🇸|美国|[Uu][Ss])).*$)",
	}, "\n")

	_, aclGroups := parseACLConfig(aclContent)
	proxyGroupsYAML := generateClashProxyGroups(aclGroups, true)
	clashTemplate := "port: 7890\nmode: rule\nproxies: []\n" + proxyGroupsYAML + "\nrules:\n  - MATCH,🚩 节点选择\n"
	templatePath := filepath.ToSlash(filepath.Join(dir, "paraspace_clash_template.yaml"))
	if err := os.WriteFile(templatePath, []byte(clashTemplate), 0o600); err != nil {
		t.Fatalf("write clash template: %v", err)
	}

	pullClashSub := func(t *testing.T, subName string, token string, nodes []models.Node) []byte {
		t.Helper()
		cfgJSON, err := json.Marshal(map[string]any{"clash": templatePath})
		if err != nil {
			t.Fatalf("marshal clash config: %v", err)
		}
		sub := models.Subcription{
			Name:                  subName,
			Config:                string(cfgJSON),
			RefreshUsageOnRequest: false,
			NodeNameRule:          "$Flag$LinkCountryName $PurityLabel $DuplicateIndex",
			Nodes:                 nodes,
		}
		if err := sub.Add(); err != nil {
			t.Fatalf("add sub %s: %v", subName, err)
		}
		if err := sub.AddNode(); err != nil {
			t.Fatalf("add sub nodes %s: %v", subName, err)
		}
		share := models.SubscriptionShare{
			SubscriptionID: sub.ID,
			Token:          token,
			Name:           subName + "-share",
			ExpireType:     models.ExpireTypeNever,
			Enabled:        true,
		}
		if err := share.Add(); err != nil {
			t.Fatalf("add share %s: %v", subName, err)
		}

		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token="+token, nil)
		c.Request.Header.Set("User-Agent", "Clash/1.0")
		GetClient(c)

		if rec.Code != http.StatusOK {
			t.Fatalf("GetClient(%s) status = %d, body = %s", subName, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}

	parseClashYAML := func(t *testing.T, body []byte) (proxyNames []string, proxyMaps []map[string]any, groupsByName map[string]map[string]any) {
		t.Helper()
		var parsed struct {
			Proxies     []map[string]any `yaml:"proxies"`
			ProxyGroups []map[string]any `yaml:"proxy-groups"`
		}
		if err := yaml.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("yaml.Unmarshal failed: %v\n%s", err, string(body))
		}
		proxyMaps = parsed.Proxies
		proxyNames = make([]string, 0, len(parsed.Proxies))
		for _, p := range parsed.Proxies {
			if name, ok := p["name"].(string); ok {
				proxyNames = append(proxyNames, name)
			}
		}
		groupsByName = make(map[string]map[string]any, len(parsed.ProxyGroups))
		for _, g := range parsed.ProxyGroups {
			if name, ok := g["name"].(string); ok {
				groupsByName[name] = g
			}
		}
		return proxyNames, proxyMaps, groupsByName
	}

	groupProxyStrings := func(t *testing.T, groupsByName map[string]map[string]any, groupName string) []string {
		t.Helper()
		g, ok := groupsByName[groupName]
		if !ok {
			t.Fatalf("missing proxy-group %q", groupName)
		}
		raw, ok := g["proxies"].([]any)
		if !ok {
			t.Fatalf("group %q has no string list proxies: %#v", groupName, g["proxies"])
		}
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			s, ok := item.(string)
			if !ok {
				t.Fatalf("group %q has non-string proxy entry: %#v", groupName, item)
			}
			out = append(out, s)
		}
		return out
	}

	t.Run("non-HK S->A pure nodes injected with readable labels and HK preserved in HK manual group", func(t *testing.T) {
		hkS := models.Node{
			Name:          "香港家宽01",
			LinkName:      "香港家宽01",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.1:8388#hk-s",
			Source:        "manual",
			LinkCountry:   "HK",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: true,
			FraudScore:    4,
			PurityScore:   4,
			PurityTier:    models.PurityTierS,
		}
		usMisnamedA := models.Node{
			Name:          "香港专线",
			LinkName:      "香港专线",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.2:8388#hk-line-actually-us",
			Source:        "manual",
			LinkCountry:   "US",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: false,
			FraudScore:    14,
			PurityScore:   14,
			PurityTier:    models.PurityTierA,
		}
		twS := models.Node{
			Name:          "台湾家宽01",
			LinkName:      "台湾家宽01",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.3:8388#tw-s",
			Source:        "manual",
			LinkCountry:   "TW",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: true,
			FraudScore:    6,
			PurityScore:   6,
			PurityTier:    models.PurityTierS,
		}
		usB := models.Node{
			Name:          "美国普通01",
			LinkName:      "美国普通01",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.4:8388#us-b",
			Source:        "manual",
			LinkCountry:   "US",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: false,
			FraudScore:    36,
			PurityScore:   36,
			PurityTier:    models.PurityTierB,
		}
		for _, n := range []*models.Node{&hkS, &usMisnamedA, &twS, &usB} {
			if err := n.Add(); err != nil {
				t.Fatalf("add node %s: %v", n.Name, err)
			}
		}

		// Intentionally put US A before TW S to verify S is always sorted ahead of A.
		body := pullClashSub(t, "clash-purity-populated", "token-purity-populated", []models.Node{hkS, usMisnamedA, twS, usB})

		if _, err := mihomoconfig.Parse(body); err != nil {
			t.Fatalf("mihomo rejected generated Clash YAML: %v\n%s", err, string(body))
		}

		proxyNames, proxyMaps, groupsByName := parseClashYAML(t, body)
		wantAllNames := []string{"🇭🇰香港 家宽", "🇺🇸美国 原生", "🇨🇳台湾 家宽", "🇺🇸美国"}
		if len(proxyNames) != len(wantAllNames) {
			t.Fatalf("proxies = %#v, want %#v", proxyNames, wantAllNames)
		}
		for i, want := range wantAllNames {
			if proxyNames[i] != want {
				t.Fatalf("proxies[%d] = %q, want %q (all=%#v)", i, proxyNames[i], want, proxyNames)
			}
		}
		for _, p := range proxyMaps {
			for _, forbidden := range []string{"puritytier", "purityscore", "linkcountry", "qualitystatus", "PurityTier", "PurityScore", "LinkCountry", "QualityStatus"} {
				if _, leaked := p[forbidden]; leaked {
					t.Fatalf("internal purity field %q leaked into Clash proxy YAML: %#v", forbidden, p)
				}
			}
		}

		wantPureNonHK := []string{"🇨🇳台湾 家宽", "🇺🇸美国 原生"}
		for _, groupName := range []string{"💬 AI&谷歌 (建议手动固定)", "TikTok"} {
			got := groupProxyStrings(t, groupsByName, groupName)
			if len(got) != len(wantPureNonHK) || got[0] != wantPureNonHK[0] || got[1] != wantPureNonHK[1] {
				t.Fatalf("group %q proxies = %#v, want %#v", groupName, got, wantPureNonHK)
			}
		}

		// Verify HK S node still exists in top-level proxies and matches the 🇭🇰 香港手动 🕹 group filter.
		hkGroup, ok := groupsByName["🇭🇰 香港手动 🕹"]
		if !ok {
			t.Fatalf("missing 🇭🇰 香港手动 🕹 group")
		}
		hkFilter, _ := hkGroup["filter"].(string)
		if hkFilter == "" {
			t.Fatalf("expected regex filter on 🇭🇰 香港手动 🕹, got %#v", hkGroup)
		}
		re, err := regexp2.Compile(hkFilter, regexp2.None)
		if err != nil {
			t.Fatalf("compile HK group filter: %v", err)
		}
		matchedHK, err := re.MatchString("🇭🇰香港 家宽")
		if err != nil || !matchedHK {
			t.Fatalf("expected 🇭🇰 香港手动 🕹 filter to match %q (matched=%v err=%v)", "🇭🇰香港 家宽", matchedHK, err)
		}
		for _, nonHK := range []string{"🇨🇳台湾 家宽", "🇺🇸美国 原生", "🇺🇸美国"} {
			matched, matchErr := re.MatchString(nonHK)
			if matchErr != nil || matched {
				t.Fatalf("expected 🇭🇰 香港手动 🕹 filter NOT to match %q (matched=%v err=%v)", nonHK, matched, matchErr)
			}
		}
	})

	t.Run("fallback to 🚩 节点选择 when no non-HK S/A nodes exist", func(t *testing.T) {
		usOnlyB := models.Node{
			Name:          "us-b-only",
			LinkName:      "us-b-only",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.10:8388#us-b-only",
			Source:        "manual",
			LinkCountry:   "US",
			QualityStatus: models.QualityStatusSuccess,
			PurityScore:   40,
			PurityTier:    models.PurityTierB,
		}
		jpUntested := models.Node{
			Name:          "jp-untested",
			LinkName:      "jp-untested",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.11:8388#jp-untested",
			Source:        "manual",
			LinkCountry:   "JP",
			QualityStatus: models.QualityStatusUntested,
			FraudScore:    -1,
			PurityScore:   -1,
			PurityTier:    "",
		}
		for _, n := range []*models.Node{&usOnlyB, &jpUntested} {
			if err := n.Add(); err != nil {
				t.Fatalf("add fallback node %s: %v", n.Name, err)
			}
		}

		body := pullClashSub(t, "clash-purity-fallback", "token-purity-fallback", []models.Node{usOnlyB, jpUntested})

		if _, err := mihomoconfig.Parse(body); err != nil {
			t.Fatalf("mihomo rejected fallback Clash YAML: %v\n%s", err, string(body))
		}

		_, _, groupsByName := parseClashYAML(t, body)
		for _, groupName := range []string{"💬 AI&谷歌 (建议手动固定)", "TikTok"} {
			got := groupProxyStrings(t, groupsByName, groupName)
			if len(got) != 1 || got[0] != "🚩 节点选择" {
				t.Fatalf("fallback group %q proxies = %#v, want [\"🚩 节点选择\"]", groupName, got)
			}
		}
	})
}

func TestClashSubscriptionUnder30NonHKEndToEnd(t *testing.T) {
	setupPurityAPITestDB(t)
	utils.SetProtocolLinkFuncs(protocol.GetProtocolLabelFromLink, protocol.RenameNodeLink)
	t.Cleanup(func() {
		utils.SetProtocolLinkFuncs(nil, nil)
	})

	tplDir := filepath.Join("..", ".agents", ".tmp", "clash-under30-e2e")
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatalf("mkdir temp template dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tplDir) })

	aclContent := strings.Join([]string{
		"[custom]",
		"custom_proxy_group=🚩 节点选择`select`[]👋 手动切换",
		"custom_proxy_group=⚡ 非港自动`url-test`^(?!.*(?:🇭🇰|香港)).*$`http://www.gstatic.com/generate_204`300,,50",
		"custom_proxy_group=💬 AI&谷歌 (务必固定节点)`select`[]⚡ 非港自动`" + protocol.PurityUnder30NonHKPlaceholder + "`[]🇹🇼 台湾手动 🕹`[]👋 手动切换`[]🚩 节点选择",
		"custom_proxy_group=🇹🇼 台湾手动 🕹`select`(^(?=.*(?:🇹🇼|台湾|TW)).*$)",
		"custom_proxy_group=👋 手动切换`select`.*",
	}, "\n")
	_, parsedGroups := parseACLConfig(aclContent)
	proxyGroupsYAML := generateClashProxyGroups(parsedGroups, true)
	tplContent := "mode: rule\nproxies: []\n" + proxyGroupsYAML + "\nrules:\n  - MATCH,🚩 节点选择\n"
	tplPath := filepath.Join(tplDir, "under30_e2e.yaml")
	if err := os.WriteFile(tplPath, []byte(tplContent), 0o600); err != nil {
		t.Fatalf("write template: %v", err)
	}

	nodes := []*models.Node{
		{
			Name:          "直连-香港",
			LinkName:      "直连-香港",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.201:8388#hk-whois-gb",
			Source:        "manual",
			LinkCountry:   "GB",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: true,
			PurityScore:   4,
			PurityTier:    models.PurityTierS,
		},
		{
			Name:          "pro-家庭宽带-美国Wave-10X",
			LinkName:      "pro-家庭宽带-美国Wave-10X",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.202:8388#us-res",
			Source:        "manual",
			LinkCountry:   "US",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: true,
			IsBroadcast:   false,
			PurityScore:   8,
			PurityTier:    models.PurityTierS,
		},
		{
			Name:          "lite-新加坡02",
			LinkName:      "lite-新加坡02",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.203:8388#sg-res",
			Source:        "manual",
			LinkCountry:   "SG",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: true,
			IsBroadcast:   false,
			PurityScore:   12,
			PurityTier:    models.PurityTierS,
		},
		{
			Name:          "pro-台湾01",
			LinkName:      "pro-台湾01",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.204:8388#tw-native",
			Source:        "manual",
			LinkCountry:   "TW",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: false,
			IsBroadcast:   false,
			PurityScore:   15,
			PurityTier:    models.PurityTierA,
		},
		{
			Name:          "pro-日本02",
			LinkName:      "pro-日本02",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.205:8388#jp-broadcast-clean",
			Source:        "manual",
			LinkCountry:   "JP",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: false,
			IsBroadcast:   true,
			PurityScore:   24,
			PurityTier:    models.PurityTierB,
		},
		{
			Name:          "pro-德国35",
			LinkName:      "pro-德国35",
			Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.206:8388#de-35",
			Source:        "manual",
			LinkCountry:   "DE",
			QualityStatus: models.QualityStatusSuccess,
			IsResidential: false,
			IsBroadcast:   false,
			PurityScore:   35,
			PurityTier:    models.PurityTierB,
		},
	}
	subNodes := make([]models.Node, 0, len(nodes))
	for _, n := range nodes {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
		subNodes = append(subNodes, *n)
	}

	subCfg, err := json.Marshal(map[string]any{"clash": tplPath, "udp": true, "cert": true})
	if err != nil {
		t.Fatalf("marshal sub config: %v", err)
	}
	sub := &models.Subcription{
		Name:                  "clash-under30-e2e",
		Config:                string(subCfg),
		RefreshUsageOnRequest: false,
		NodeNameRule:          "$Name $PurityLabel $DuplicateIndex",
		Nodes:                 subNodes,
	}
	if err := sub.Add(); err != nil {
		t.Fatalf("sub.Add: %v", err)
	}
	if err := sub.AddNode(); err != nil {
		t.Fatalf("sub.AddNode: %v", err)
	}

	share := &models.SubscriptionShare{
		SubscriptionID: sub.ID,
		Token:          "token-under30-e2e",
		Name:           "e2e",
		Enabled:        true,
		ExpireType:     models.ExpireTypeNever,
	}
	if err := share.Add(); err != nil {
		t.Fatalf("share.Add: %v", err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/c/", GetClient)
	req := httptest.NewRequest(http.MethodGet, "/c/?token=token-under30-e2e", nil)
	req.Header.Set("User-Agent", "Clash/1.0")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /c/ status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.Bytes()
	if _, err := mihomoconfig.Parse(body); err != nil {
		t.Fatalf("mihomo rejected under30 Clash YAML: %v\n%s", err, string(body))
	}

	var parsed struct {
		Proxies     []map[string]any `yaml:"proxies"`
		ProxyGroups []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal YAML: %v", err)
	}
	for _, p := range parsed.Proxies {
		for _, forbidden := range []string{"is_residential", "is_broadcast", "purity_score", "purity_tier", "quality_status", "link_country"} {
			if _, leaked := p[forbidden]; leaked {
				t.Fatalf("proxy %v leaked internal field %q", p["name"], forbidden)
			}
		}
	}
	var gotAI []string
	for _, g := range parsed.ProxyGroups {
		if g.Name == "💬 AI&谷歌 (务必固定节点)" {
			gotAI = g.Proxies
			break
		}
	}
	wantAI := []string{
		"⚡ 非港自动",
		"pro-家庭宽带-美国Wave-10X", // 原名已含“家庭宽带”智能去重，Bucket 0 (8分)
		"lite-新加坡02 家宽",       // Bucket 0 (12分)
		"pro-台湾01 原生",         // Bucket 1 (15分)
		"pro-日本02",            // Bucket 2 (24分广播机房无后缀)
		"🇹🇼 台湾手动 🕹",
		"👋 手动切换",
		"🚩 节点选择",
	}
	if strings.Join(gotAI, ",") != strings.Join(wantAI, ",") {
		t.Fatalf("AI&谷歌 (务必固定节点) proxies =\n  %#v\nwant:\n  %#v", gotAI, wantAI)
	}

	// Zero-match case: only HK (<30, blocked by name) + TW (score=35 >= 30) -> placeholder removed, escape hatches intact.
	tw35 := &models.Node{
		Name:          "pro-台湾35",
		LinkName:      "pro-台湾35",
		Link:          "ss://YWVzLTI1Ni1nY206dGVzdC1wYXNzd29yZA@203.0.113.207:8388#tw-35",
		Source:        "manual",
		LinkCountry:   "TW",
		QualityStatus: models.QualityStatusSuccess,
		IsResidential: false,
		IsBroadcast:   false,
		PurityScore:   35,
		PurityTier:    models.PurityTierB,
	}
	if err := tw35.Add(); err != nil {
		t.Fatalf("add tw35: %v", err)
	}
	subEmpty := &models.Subcription{
		Name:                  "clash-under30-empty",
		Config:                string(subCfg),
		RefreshUsageOnRequest: false,
		NodeNameRule:          "$Name $PurityLabel $DuplicateIndex",
		Nodes:                 []models.Node{subNodes[0], *tw35},
	}
	if err := subEmpty.Add(); err != nil {
		t.Fatalf("subEmpty.Add: %v", err)
	}
	if err := subEmpty.AddNode(); err != nil {
		t.Fatalf("subEmpty.AddNode: %v", err)
	}
	shareEmpty := &models.SubscriptionShare{
		SubscriptionID: subEmpty.ID,
		Token:          "token-under30-empty",
		Name:           "e2e-empty",
		Enabled:        true,
		ExpireType:     models.ExpireTypeNever,
	}
	if err := shareEmpty.Add(); err != nil {
		t.Fatalf("shareEmpty.Add: %v", err)
	}
	reqEmpty := httptest.NewRequest(http.MethodGet, "/c/?token=token-under30-empty", nil)
	reqEmpty.Header.Set("User-Agent", "Clash/1.0")
	wEmpty := httptest.NewRecorder()
	r.ServeHTTP(wEmpty, reqEmpty)
	if wEmpty.Code != http.StatusOK {
		t.Fatalf("GET /c/ empty status=%d body=%s", wEmpty.Code, wEmpty.Body.String())
	}
	bodyEmpty := wEmpty.Body.Bytes()
	if _, err := mihomoconfig.Parse(bodyEmpty); err != nil {
		t.Fatalf("mihomo rejected empty under30 Clash YAML: %v\n%s", err, string(bodyEmpty))
	}
	var parsedEmpty struct {
		ProxyGroups []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(bodyEmpty, &parsedEmpty); err != nil {
		t.Fatalf("unmarshal empty YAML: %v", err)
	}
	var gotEmptyAI []string
	for _, g := range parsedEmpty.ProxyGroups {
		if g.Name == "💬 AI&谷歌 (务必固定节点)" {
			gotEmptyAI = g.Proxies
			break
		}
	}
	wantEmptyAI := []string{"⚡ 非港自动", "🇹🇼 台湾手动 🕹", "👋 手动切换", "🚩 节点选择"}
	if strings.Join(gotEmptyAI, ",") != strings.Join(wantEmptyAI, ",") {
		t.Fatalf("zero-match AI&谷歌 proxies = %#v, want %#v", gotEmptyAI, wantEmptyAI)
	}
}

type apiMockRoundTripper func(*http.Request) (*http.Response, error)

func (f apiMockRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestPurityObservatoryAndSettingsEndpoints(t *testing.T) {
	setupPurityAPITestDB(t)
	purity.ResetASNCacheForTest()
	purity.ResetV2SourceCacheForTest()

	radar := purity.NewCIDRRadar(t.TempDir(), nil)
	radar.LoadListFromText("x4bdc", "167.114.0.0/16\n")
	radar.LoadListFromText("blocklistde", "167.114.21.10\n167.114.21.11\n")
	radar.LoadListFromText("greensnow", "167.114.21.12\n")
	radar.LoadListFromText("cybercrime", "167.114.22.10\n")
	radar.LoadListFromText("ciarmy", "167.114.22.11\n")
	t.Cleanup(purity.SetDefaultRadarForTest(radar))

	var upstreamHits atomic.Int32
	mockRT := apiMockRoundTripper(func(r *http.Request) (*http.Response, error) {
		upstreamHits.Add(1)
		host := strings.ToLower(r.URL.Host)
		makeResp := func(status int, body string) *http.Response {
			return &http.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}
		}
		switch {
		case strings.Contains(host, "ipquery.io"):
			return makeResp(http.StatusOK, `{"ip":"167.114.20.81","location":{"country_code":"CA"},"isp":{"asn":"AS16276","org":"OVH SAS"},"risk":{"is_datacenter":true,"risk_score":0}}`), nil
		case strings.Contains(host, "proxycheck.io"):
			return makeResp(http.StatusOK, `{"status":"ok","167.114.20.81":{"proxy":"no","type":"Hosting","risk":33,"provider":"OVH SAS","isocode":"CA","asn":"AS16276"}}`), nil
		case strings.Contains(host, "ip.guide"):
			return makeResp(http.StatusOK, `{"organization":"OVH SAS","routes":{"v4":["167.114.20.0/22"]}}`), nil
		case strings.Contains(host, "abuseipdb.com"):
			return makeResp(http.StatusOK, `{"data":{"countryCode":"US","usageType":"Data Center/Web Hosting/Transit","isp":"Google LLC","abuseConfidenceScore":0,"totalReports":0,"isTor":false}}`), nil
		case strings.Contains(host, "cloudflare-dns.com") || strings.Contains(host, "dns.google"):
			return makeResp(http.StatusOK, `{"Status":3}`), nil
		default:
			return makeResp(http.StatusNotFound, `{}`), nil
		}
	})
	t.Cleanup(purity.SetDefaultClientForTest(purity.NewClient(purity.ClientConfig{
		DirectTransport: mockRT,
		V2Transport:     mockRT,
	})))

	// 1. SSRF 严防单测：拒绝私网/回环/链路本地/非法 IP，且触发 0 次上游请求
	ssrfTargets := []string{"127.0.0.1", "192.168.1.1", "10.0.0.1", "fe80::1", "::1", "169.254.169.254", "not-an-ip", ""}
	for _, target := range ssrfTargets {
		resp := performAPIJSONPost(t, "/api/v1/nodes/ip-observatory", `{"ip":"`+target+`","deep":true}`, IPObservatoryInspect)
		if resp.Code == 200 {
			t.Fatalf("SSRF IP %q must be rejected, got 200: %+v", target, resp)
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("SSRF rejected requests must trigger 0 upstream calls, got %d", upstreamHits.Load())
	}

	// 2. 插入两个共享 167.114.20.81 的旧污染节点 + 1 个其他节点，观测台探测后应自动同步全部兄弟节点
	for _, n := range []*models.Node{
		{Name: "ovh-1", LinkName: "ovh-1", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@167.114.20.81:8388#ovh1", LandingIP: "167.114.20.81", QualityStatus: models.QualityStatusSuccess, FraudScore: 15, PurityScore: 15, PurityTier: models.PurityTierA},
		{Name: "ovh-2", LinkName: "ovh-2", Link: "ss://YWVzLTEyOC1nY206cGFzcw==@167.114.20.81:8389#ovh2", LandingIP: "167.114.20.81", QualityStatus: models.QualityStatusFailed, FraudScore: -1},
	} {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	obsResp := performAPIJSONPost(t, "/api/v1/nodes/ip-observatory", `{"ip":"167.114.20.81","deep":true,"force":true}`, IPObservatoryInspect)
	if obsResp.Code != 200 {
		t.Fatalf("IPObservatoryInspect failed: %+v", obsResp)
	}
	var obsPayload purity.TargetIPInspectResponse
	if err := json.Unmarshal(obsResp.Data, &obsPayload); err != nil {
		t.Fatalf("unmarshal TargetIPInspectResponse: %v", err)
	}
	if obsPayload.IP != "167.114.20.81" || obsPayload.MatchedNodeCount != 2 {
		t.Fatalf("unexpected observatory response: ip=%q matched=%d", obsPayload.IP, obsPayload.MatchedNodeCount)
	}
	if obsPayload.Report.Version != 2 || obsPayload.Report.Score < 34 || obsPayload.Report.Tier == models.PurityTierA || obsPayload.Report.Tier == models.PurityTierS {
		t.Fatalf("unexpected OVH observatory report: score=%d tier=%q version=%d", obsPayload.Report.Score, obsPayload.Report.Tier, obsPayload.Report.Version)
	}

	// 3. GET & POST /api/v1/nodes/purity-settings 与 test-key / refresh-radar / recheck-poisoned
	getResp := performAPIGET(t, "/api/v1/nodes/purity-settings", GetPurityEngineSettings)
	if getResp.Code != 200 {
		t.Fatalf("GetPurityEngineSettings failed: %+v", getResp)
	}
	var settings0 purity.PuritySettingsStatus
	if err := json.Unmarshal(getResp.Data, &settings0); err != nil || settings0.EngineVersion != 2 || len(settings0.Providers) != 6 {
		t.Fatalf("unexpected settings0: %+v err=%v", settings0, err)
	}

	saveResp := performAPIJSONPost(t, "/api/v1/nodes/purity-settings", `{"keys":{"abuseipdb":"test-abuse-key-999"}}`, SavePurityEngineSettings)
	if saveResp.Code != 200 {
		t.Fatalf("SavePurityEngineSettings failed: %+v", saveResp)
	}
	var settings1 purity.PuritySettingsStatus
	if err := json.Unmarshal(saveResp.Data, &settings1); err != nil || settings1.ActiveKeyCount != 1 {
		t.Fatalf("unexpected settings1: %+v err=%v", settings1, err)
	}

	testKeyResp := performAPIJSONPost(t, "/api/v1/nodes/purity-settings/test-key", `{"provider":"abuseipdb","apiKey":"__KEEP__"}`, TestPurityProviderKeyAPI)
	if testKeyResp.Code != 200 {
		t.Fatalf("TestPurityProviderKeyAPI failed: %+v", testKeyResp)
	}
	var keyRes purity.PurityKeyTestResult
	if err := json.Unmarshal(testKeyResp.Data, &keyRes); err != nil || !keyRes.Valid {
		t.Fatalf("unexpected test-key result: %+v err=%v", keyRes, err)
	}

	recheckResp := performAPIJSONPost(t, "/api/v1/nodes/purity-recheck-poisoned", `{}`, RecheckPoisonedPurityNodes)
	if recheckResp.Code != 200 {
		t.Fatalf("RecheckPoisonedPurityNodes failed: %+v", recheckResp)
	}
	var recheckData struct {
		QueuedUniqueIPs int `json:"queuedUniqueIps"`
	}
	if err := json.Unmarshal(recheckResp.Data, &recheckData); err != nil || recheckData.QueuedUniqueIPs != 0 {
		t.Fatalf("expected 0 queued after ovh nodes updated to v2, got %+v err=%v", recheckData, err)
	}
}
