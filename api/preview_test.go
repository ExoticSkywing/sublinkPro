package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/utils"

	"github.com/gin-gonic/gin"
)

func setupPreviewAPITestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db := testutil.OpenMemoryDB(t, "preview_api_test")
	if err := db.AutoMigrate(&models.Airport{}, &models.Node{}); err != nil {
		t.Fatalf("auto migrate preview api tables: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = true
	if err := models.InitAirportCache(); err != nil {
		t.Fatalf("init airport cache: %v", err)
	}
	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		if oldDB != nil {
			_ = models.InitAirportCache()
			_ = models.InitNodeCache()
		}
		testutil.CloseDB(t, db)
	})
}

func TestSubscriptionServiceMarksRejectInvalidRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const invalid = `$Name$ServiceMarks({"services":[]})`
	for _, tt := range []struct {
		name, body, contentType string
		handler                 gin.HandlerFunc
	}{
		{"add", url.Values{"NodeNameRule": {invalid}}.Encode(), "application/x-www-form-urlencoded", SubAdd},
		{"update", url.Values{"NodeNameRule": {invalid}}.Encode(), "application/x-www-form-urlencoded", SubUpdate},
		{"preview", `{"NodeNameRule":` + strconv.Quote(invalid) + `}`, "application/json", PreviewSubscriptionNodes},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(response)
			ctx.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", strings.NewReader(tt.body))
			ctx.Request.Header.Set("Content-Type", tt.contentType)
			tt.handler(ctx)
			var payload utils.Response
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Code != 400 || payload.I18nKey != "subscriptions.rename.serviceMarks.errors.services" || payload.I18nParams["block"] != float64(1) {
				t.Fatalf("unexpected response: %s", response.Body.String())
			}
		})
	}
}

func TestPreviewSubscriptionResponsesIncludeRenderedNames(t *testing.T) {
	setupClientsAPITestDB(t)
	gin.SetMode(gin.TestMode)
	const rule = `$Name$ServiceMarks({"prefix":" · ","services":[{"provider":"openai","label":"GPT","acceptedStatuses":["partial"],"region":true}]})`
	node := models.Node{
		Name: "preview-mark", LinkName: "preview-mark", Link: "ss://preview-mark", Source: "manual",
		UnlockSummary: `{"providers":[{"provider":"openai","status":"partial","region":"JP"}]}`,
	}
	if err := node.Add(); err != nil {
		t.Fatal(err)
	}
	sub := models.Subcription{Name: "preview-service-marks", NodeNameRule: rule, Nodes: []models.Node{node}}
	if err := sub.Add(); err != nil {
		t.Fatal(err)
	}
	if err := sub.AddNode(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		request PreviewRequest
	}{
		{"form", PreviewRequest{NodeIDs: []int{node.ID}, NodeNameRule: rule}},
		{"saved", PreviewRequest{SubscriptionID: sub.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(tc.request)
			if err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(string(body)))
			ctx.Request.Header.Set("Content-Type", "application/json")
			PreviewSubscriptionNodes(ctx)
			var response struct {
				Code int
				Data struct{ Nodes []map[string]json.RawMessage }
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || response.Code != http.StatusOK || len(response.Data.Nodes) != 1 {
				t.Fatalf("unexpected preview response: %s (%v)", recorder.Body.String(), err)
			}
			fields := response.Data.Nodes[0]
			if string(fields["PreviewName"]) != `"preview-mark · GPT-JP"` || string(fields["EffectiveName"]) != `"preview-mark"` || string(fields["OriginalName"]) != `"preview-mark"` {
				t.Fatalf("unexpected preview names: %s", recorder.Body.String())
			}
			for _, field := range []string{"PreviewLink", "CountryFlag", "Protocol"} {
				if _, exists := fields[field]; !exists {
					t.Errorf("response is missing %s", field)
				}
			}
		})
	}
}

func TestPreviewFormSubscriptionIncludesAirportIDs(t *testing.T) {
	setupPreviewAPITestDB(t)

	airport := models.Airport{
		Name:     "preview-airport",
		URL:      "https://example.com/preview-airport",
		CronExpr: "0 0 * * *",
		Enabled:  true,
	}
	if err := airport.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	first := models.Node{Name: "preview-airport-b", LinkName: "preview-airport-b", Link: "ss://preview-airport-b", Protocol: "ss", Source: airport.Name, SourceID: airport.ID, SourceSort: 2}
	second := models.Node{Name: "preview-airport-a", LinkName: "preview-airport-a", Link: "ss://preview-airport-a", Protocol: "ss", Source: airport.Name, SourceID: airport.ID, SourceSort: 1}
	if err := first.Add(); err != nil {
		t.Fatalf("add first airport node: %v", err)
	}
	if err := second.Add(); err != nil {
		t.Fatalf("add second airport node: %v", err)
	}

	result, err := previewFormSubscription(PreviewRequest{AirportIDs: []int{airport.ID}})
	if err != nil {
		t.Fatalf("preview form subscription: %v", err)
	}

	if got, want := len(result.Nodes), 2; got != want {
		t.Fatalf("preview node count = %d, want %d", got, want)
	}
	if got, want := result.Nodes[0].PreviewName, "preview-airport-a"; got != want {
		t.Fatalf("first preview node = %q, want %q", got, want)
	}
	if got, want := result.Nodes[1].PreviewName, "preview-airport-b"; got != want {
		t.Fatalf("second preview node = %q, want %q", got, want)
	}
}

func TestPreviewFormSubscriptionMatchesProductionOrderPreservesClashExtraAndWarnings(t *testing.T) {
	setupClientsAPITestDB(t)

	usNode := models.Node{
		Name:        "US-Fast",
		LinkName:    "US-Fast",
		Link:        "ss://YWVzLTEyOC1nY206cGFzc0B1cy5leGFtcGxlLmNvbTo0NDM=#US-Fast",
		LinkHash:    "us-fast-hash",
		Protocol:    "ss",
		LinkCountry: "US",
		Source:      "manual",
		ClashExtra:  "smux:\n  enabled: true\n",
	}
	hkNode := models.Node{
		Name:        "HK-Blocked",
		LinkName:    "HK-Blocked",
		Link:        "ss://YWVzLTEyOC1nY206cGFzc0Boay5leGFtcGxlLmNvbTo0NDM=#HK-Blocked",
		LinkHash:    "hk-blocked-hash",
		Protocol:    "ss",
		LinkCountry: "HK",
		Source:      "manual",
	}
	if err := usNode.Add(); err != nil {
		t.Fatalf("add usNode: %v", err)
	}
	if err := hkNode.Add(); err != nil {
		t.Fatalf("add hkNode: %v", err)
	}

	// Script checks that HK-Blocked was ALREADY removed by ApplyFilters before filterNode runs.
	orderScript := models.Script{
		Name:    "order-and-rename",
		Version: "1.0.0",
		Content: `function filterNode(nodes, clientType) {
			if (nodes.length !== 1 || nodes[0].LinkCountry !== "US") {
				throw new Error("unexpected pre-filter nodes: " + nodes.length);
			}
			nodes[0].Name = nodes[0].Name + "-AfterScript";
			return nodes;
		}`,
	}
	if err := orderScript.Add(); err != nil {
		t.Fatalf("add orderScript: %v", err)
	}

	failingScript := models.Script{
		Name:    "warn-script",
		Version: "1.0.0",
		Content: `function filterNode(nodes) { throw new Error("preview-warning-boom"); }`,
	}
	if err := failingScript.Add(); err != nil {
		t.Fatalf("add failingScript: %v", err)
	}

	result, err := previewFormSubscription(PreviewRequest{
		NodeIDs:          []int{usNode.ID, hkNode.ID},
		CountryBlacklist: "HK",
		Scripts:          []int{orderScript.ID, failingScript.ID},
	})
	if err != nil {
		t.Fatalf("previewFormSubscription: %v", err)
	}
	if result.TotalCount != 2 || result.FilteredCount != 1 || len(result.Nodes) != 1 {
		t.Fatalf("unexpected counts: total=%d filtered=%d len=%d", result.TotalCount, result.FilteredCount, len(result.Nodes))
	}
	gotNode := result.Nodes[0]
	if gotNode.PreviewName != "US-Fast-AfterScript" {
		t.Fatalf("PreviewName = %q, want US-Fast-AfterScript", gotNode.PreviewName)
	}
	if gotNode.ClashExtra != "smux:\n  enabled: true\n" {
		t.Fatalf("ClashExtra lost in previewFormSubscription: %q", gotNode.ClashExtra)
	}
	if gotNode.LinkHash != usNode.LinkHash || gotNode.LinkHash == "" {
		t.Fatalf("LinkHash lost in previewFormSubscription: got %q want %q", gotNode.LinkHash, usNode.LinkHash)
	}
	if len(result.ScriptWarnings) != 1 || !strings.Contains(result.ScriptWarnings[0], "preview-warning-boom") {
		t.Fatalf("expected ScriptWarnings from failingScript, got %v", result.ScriptWarnings)
	}

	// Saved subscription preview must match draft preview behavior & surface ScriptWarnings.
	sub := models.Subcription{
		Name:             "saved-order-sub",
		CountryBlacklist: "HK",
		Nodes:            []models.Node{usNode, hkNode},
	}
	if err := sub.Add(); err != nil {
		t.Fatalf("add sub: %v", err)
	}
	if err := sub.AddNode(); err != nil {
		t.Fatalf("add sub nodes: %v", err)
	}
	if err := sub.AddScripts([]int{orderScript.ID, failingScript.ID}); err != nil {
		t.Fatalf("add sub scripts: %v", err)
	}
	savedResult, err := previewSavedSubscription(sub.ID)
	if err != nil {
		t.Fatalf("previewSavedSubscription: %v", err)
	}
	if len(savedResult.Nodes) != 1 || savedResult.Nodes[0].PreviewName != "US-Fast-AfterScript" || savedResult.Nodes[0].ClashExtra != "smux:\n  enabled: true\n" {
		t.Fatalf("saved preview mismatch: %+v", savedResult.Nodes)
	}
	if len(savedResult.ScriptWarnings) != 1 || !strings.Contains(savedResult.ScriptWarnings[0], "preview-warning-boom") {
		t.Fatalf("saved preview missing ScriptWarnings: %v", savedResult.ScriptWarnings)
	}
}
