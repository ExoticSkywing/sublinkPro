package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"sublink/models"

	"github.com/gin-gonic/gin"
)

func performUpdateNodeCheckProfile(t *testing.T, id int, payload map[string]any) apiJSONResponse {
	t.Helper()
	gin.SetMode(gin.TestMode)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal update payload: %v", err)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: strconv.Itoa(id)}}
	c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/api/v1/node-check/profiles/"+strconv.Itoa(id), bytes.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	UpdateNodeCheckProfile(c)
	return decodeAPIResponse(t, rec)
}

func TestNodeCheckProfileIncrementalQualityCRUD(t *testing.T) {
	setupNodeCheckProfileTestDB(t)

	// 1. CreateNodeCheckProfile defaults: skipTestedQuality=true, qualityCacheDays=7 when omitted.
	recDefault := performJSONRequest(t, CreateNodeCheckProfile, http.MethodPost, map[string]any{
		"name":          "默认增量策略",
		"mode":          "tcp",
		"detectQuality": true,
	})
	respDefault := decodeAPIResponse(t, recDefault)
	if respDefault.Code != 200 {
		t.Fatalf("create default profile failed: %+v", respDefault)
	}
	var pDefault models.NodeCheckProfile
	if err := json.Unmarshal(respDefault.Data, &pDefault); err != nil {
		t.Fatalf("unmarshal default profile: %v", err)
	}
	if !pDefault.SkipTestedQuality || pDefault.QualityCacheDays != models.DefaultQualityCacheDays {
		t.Fatalf("default profile = (skip=%v, days=%d), want (true, %d)", pDefault.SkipTestedQuality, pDefault.QualityCacheDays, models.DefaultQualityCacheDays)
	}

	// 2. CreateNodeCheckProfile explicit skipTestedQuality=false + custom days=14.
	recExplicit := performJSONRequest(t, CreateNodeCheckProfile, http.MethodPost, map[string]any{
		"name":              "关闭免测策略",
		"mode":              "tcp",
		"detectQuality":     true,
		"skipTestedQuality": false,
		"qualityCacheDays":  14,
	})
	respExplicit := decodeAPIResponse(t, recExplicit)
	if respExplicit.Code != 200 {
		t.Fatalf("create explicit profile failed: %+v", respExplicit)
	}
	var pExplicit models.NodeCheckProfile
	if err := json.Unmarshal(respExplicit.Data, &pExplicit); err != nil {
		t.Fatalf("unmarshal explicit profile: %v", err)
	}
	if pExplicit.SkipTestedQuality || pExplicit.QualityCacheDays != 14 {
		t.Fatalf("explicit profile = (skip=%v, days=%d), want (false, 14)", pExplicit.SkipTestedQuality, pExplicit.QualityCacheDays)
	}
	// Reload cache from DB to prove explicit false survived GORM default:true.
	if err := models.InitNodeCheckProfileCache(); err != nil {
		t.Fatalf("reload profile cache: %v", err)
	}
	inDBExplicit, err := models.GetNodeCheckProfileByID(pExplicit.ID)
	if err != nil {
		t.Fatalf("load explicit profile after reload: %v", err)
	}
	if inDBExplicit.SkipTestedQuality || inDBExplicit.QualityCacheDays != 14 {
		t.Fatalf("reloaded explicit profile = (skip=%v, days=%d), want (false, 14)", inDBExplicit.SkipTestedQuality, inDBExplicit.QualityCacheDays)
	}

	// 3. CreateNodeCheckProfile clamps qualityCacheDays > 90 down to 90.
	recCapped := performJSONRequest(t, CreateNodeCheckProfile, http.MethodPost, map[string]any{
		"name":             "上限封顶策略",
		"mode":             "tcp",
		"detectQuality":    true,
		"qualityCacheDays": 120,
	})
	respCapped := decodeAPIResponse(t, recCapped)
	if respCapped.Code != 200 {
		t.Fatalf("create capped profile failed: %+v", respCapped)
	}
	var pCapped models.NodeCheckProfile
	if err := json.Unmarshal(respCapped.Data, &pCapped); err != nil {
		t.Fatalf("unmarshal capped profile: %v", err)
	}
	if !pCapped.SkipTestedQuality || pCapped.QualityCacheDays != models.MaxQualityCacheDays {
		t.Fatalf("capped profile = (skip=%v, days=%d), want (true, %d)", pCapped.SkipTestedQuality, pCapped.QualityCacheDays, models.MaxQualityCacheDays)
	}

	// 4. UpdateNodeCheckProfile: true -> false explicit disable + days update persists across DB reload.
	updOff := performUpdateNodeCheckProfile(t, pDefault.ID, map[string]any{
		"name":              pDefault.Name,
		"mode":              "tcp",
		"detectQuality":     true,
		"skipTestedQuality": false,
		"qualityCacheDays":  21,
	})
	if updOff.Code != 200 {
		t.Fatalf("update true->false failed: %+v", updOff)
	}
	if err := models.InitNodeCheckProfileCache(); err != nil {
		t.Fatalf("reload profile cache after true->false: %v", err)
	}
	gotOff, err := models.GetNodeCheckProfileByID(pDefault.ID)
	if err != nil {
		t.Fatalf("get profile after true->false: %v", err)
	}
	if gotOff.SkipTestedQuality || gotOff.QualityCacheDays != 21 {
		t.Fatalf("after true->false: (skip=%v, days=%d), want (false, 21)", gotOff.SkipTestedQuality, gotOff.QualityCacheDays)
	}

	// 5. Partial update omitting skipTestedQuality and qualityCacheDays preserves existing values.
	updPartial := performUpdateNodeCheckProfile(t, pDefault.ID, map[string]any{
		"name":          pDefault.Name,
		"mode":          "tcp",
		"detectQuality": true,
		"timeout":       12,
	})
	if updPartial.Code != 200 {
		t.Fatalf("partial update failed: %+v", updPartial)
	}
	gotPartial, err := models.GetNodeCheckProfileByID(pDefault.ID)
	if err != nil {
		t.Fatalf("get profile after partial update: %v", err)
	}
	if gotPartial.SkipTestedQuality || gotPartial.QualityCacheDays != 21 || gotPartial.Timeout != 12 {
		t.Fatalf("partial update lost fields: skip=%v days=%d timeout=%d", gotPartial.SkipTestedQuality, gotPartial.QualityCacheDays, gotPartial.Timeout)
	}

	// 6. UpdateNodeCheckProfile: false -> true re-enable + cap overflow (200 -> 90).
	updOn := performUpdateNodeCheckProfile(t, pDefault.ID, map[string]any{
		"name":              pDefault.Name,
		"mode":              "tcp",
		"detectQuality":     true,
		"skipTestedQuality": true,
		"qualityCacheDays":  200,
	})
	if updOn.Code != 200 {
		t.Fatalf("update false->true failed: %+v", updOn)
	}
	if err := models.InitNodeCheckProfileCache(); err != nil {
		t.Fatalf("reload profile cache after false->true: %v", err)
	}
	gotOn, err := models.GetNodeCheckProfileByID(pDefault.ID)
	if err != nil {
		t.Fatalf("get profile after false->true: %v", err)
	}
	if !gotOn.SkipTestedQuality || gotOn.QualityCacheDays != models.MaxQualityCacheDays {
		t.Fatalf("after false->true: (skip=%v, days=%d), want (true, %d)", gotOn.SkipTestedQuality, gotOn.QualityCacheDays, models.MaxQualityCacheDays)
	}
}

func TestRunNodeCheckPassesForceQualityRecheck(t *testing.T) {
	setupNodeCheckProfileTestDB(t)

	profile := models.NodeCheckProfile{
		Name:              "手动触发测试策略",
		Mode:              "tcp",
		DetectQuality:     true,
		SkipTestedQuality: true,
		QualityCacheDays:  7,
	}
	if err := profile.Add(); err != nil {
		t.Fatalf("seed profile: %v", err)
	}

	type runCall struct {
		profileID int
		nodeIDs   []int
		trigger   models.TaskTrigger
		force     bool
	}
	calls := make(chan runCall, 8)
	oldExec := executeNodeCheckWithProfileOptions
	executeNodeCheckWithProfileOptions = func(profileID int, nodeIDs []int, trigger models.TaskTrigger, forceQualityRecheck bool) {
		idsCopy := append([]int(nil), nodeIDs...)
		calls <- runCall{
			profileID: profileID,
			nodeIDs:   idsCopy,
			trigger:   trigger,
			force:     forceQualityRecheck,
		}
	}
	t.Cleanup(func() {
		executeNodeCheckWithProfileOptions = oldExec
	})

	waitCall := func(t *testing.T) runCall {
		t.Helper()
		select {
		case got := <-calls:
			return got
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for executeNodeCheckWithProfileOptions call")
			return runCall{}
		}
	}

	// 1. RunNodeCheck with forceQualityRecheck omitted (defaults to false).
	rec1 := performJSONRequest(t, RunNodeCheck, http.MethodPost, map[string]any{
		"profileId": profile.ID,
		"nodeIds":   []int{10, 20},
	})
	if resp := decodeAPIResponse(t, rec1); resp.Code != 200 {
		t.Fatalf("RunNodeCheck default failed: %+v", resp)
	}
	c1 := waitCall(t)
	if c1.profileID != profile.ID || !reflect.DeepEqual(c1.nodeIDs, []int{10, 20}) || c1.trigger != models.TaskTriggerManual || c1.force {
		t.Fatalf("RunNodeCheck default call = %+v", c1)
	}

	// 2. RunNodeCheck with forceQualityRecheck=true.
	rec2 := performJSONRequest(t, RunNodeCheck, http.MethodPost, map[string]any{
		"profileId":           profile.ID,
		"nodeIds":             []int{30},
		"forceQualityRecheck": true,
	})
	if resp := decodeAPIResponse(t, rec2); resp.Code != 200 {
		t.Fatalf("RunNodeCheck force=true failed: %+v", resp)
	}
	c2 := waitCall(t)
	if c2.profileID != profile.ID || !reflect.DeepEqual(c2.nodeIDs, []int{30}) || c2.trigger != models.TaskTriggerManual || !c2.force {
		t.Fatalf("RunNodeCheck force=true call = %+v", c2)
	}

	// 3. RunNodeCheckWithProfile with nil/empty body (no JSON body).
	gin.SetMode(gin.TestMode)
	rec3 := httptest.NewRecorder()
	ctx3, _ := gin.CreateTestContext(rec3)
	ctx3.Params = gin.Params{{Key: "id", Value: strconv.Itoa(profile.ID)}}
	ctx3.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/node-check/profiles/"+strconv.Itoa(profile.ID)+"/run", nil)
	RunNodeCheckWithProfile(ctx3)
	if resp := decodeAPIResponse(t, rec3); resp.Code != 200 {
		t.Fatalf("RunNodeCheckWithProfile empty body failed: %+v", resp)
	}
	c3 := waitCall(t)
	if c3.profileID != profile.ID || len(c3.nodeIDs) != 0 || c3.trigger != models.TaskTriggerManual || c3.force {
		t.Fatalf("RunNodeCheckWithProfile empty body call = %+v", c3)
	}

	// 4. RunNodeCheckWithProfile with empty JSON object {}.
	rec4 := httptest.NewRecorder()
	ctx4, _ := gin.CreateTestContext(rec4)
	ctx4.Params = gin.Params{{Key: "id", Value: strconv.Itoa(profile.ID)}}
	ctx4.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/node-check/profiles/"+strconv.Itoa(profile.ID)+"/run", strings.NewReader("{}"))
	ctx4.Request.Header.Set("Content-Type", "application/json")
	RunNodeCheckWithProfile(ctx4)
	if resp := decodeAPIResponse(t, rec4); resp.Code != 200 {
		t.Fatalf("RunNodeCheckWithProfile {} failed: %+v", resp)
	}
	c4 := waitCall(t)
	if c4.profileID != profile.ID || c4.force {
		t.Fatalf("RunNodeCheckWithProfile {} call = %+v", c4)
	}

	// 5. RunNodeCheckWithProfile with {"forceQualityRecheck": true}.
	rec5 := httptest.NewRecorder()
	ctx5, _ := gin.CreateTestContext(rec5)
	ctx5.Params = gin.Params{{Key: "id", Value: strconv.Itoa(profile.ID)}}
	ctx5.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/node-check/profiles/"+strconv.Itoa(profile.ID)+"/run", strings.NewReader(`{"forceQualityRecheck":true}`))
	ctx5.Request.Header.Set("Content-Type", "application/json")
	RunNodeCheckWithProfile(ctx5)
	if resp := decodeAPIResponse(t, rec5); resp.Code != 200 {
		t.Fatalf("RunNodeCheckWithProfile force=true failed: %+v", resp)
	}
	c5 := waitCall(t)
	if c5.profileID != profile.ID || c5.trigger != models.TaskTriggerManual || !c5.force {
		t.Fatalf("RunNodeCheckWithProfile force=true call = %+v", c5)
	}

	// 6. RunNodeCheckWithProfile rejects malformed JSON body cleanly without launching task.
	rec6 := httptest.NewRecorder()
	ctx6, _ := gin.CreateTestContext(rec6)
	ctx6.Params = gin.Params{{Key: "id", Value: strconv.Itoa(profile.ID)}}
	ctx6.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/node-check/profiles/"+strconv.Itoa(profile.ID)+"/run", strings.NewReader(`{invalid`))
	ctx6.Request.Header.Set("Content-Type", "application/json")
	RunNodeCheckWithProfile(ctx6)
	if resp := decodeAPIResponse(t, rec6); resp.Code == 200 {
		t.Fatalf("expected malformed JSON to fail, got %+v", resp)
	}
	if len(calls) != 0 {
		t.Fatalf("malformed JSON should not trigger execution, got %d pending calls", len(calls))
	}
}
