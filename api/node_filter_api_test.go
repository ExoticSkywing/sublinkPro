package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"sublink/models"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestBuildNodeFilterFromQueryTagsAndExcludeTags(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("parses array params tags[] and excludeTags[] with trim and dedup", func(t *testing.T) {
		q := url.Values{}
		q.Add("tags[]", " 优质节点 ")
		q.Add("tags[]", models.UntaggedNodeFilterValue)
		q.Add("tags[]", "")
		q.Add("tags[]", "优质节点")
		q.Add("excludeTags[]", " 延迟不达标 ")
		q.Add("excludeTags[]", "淘汰")
		q.Set("delayStatus", " not_failed ")
		q.Set("speedStatus", " failed_or_timeout ")

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/nodes/get?"+q.Encode(), nil)

		filter := buildNodeFilterFromQuery(c)
		if !reflect.DeepEqual(filter.Tags, []string{"优质节点", models.UntaggedNodeFilterValue}) {
			t.Fatalf("filter.Tags = %v, want [优质节点 __untagged__]", filter.Tags)
		}
		if !reflect.DeepEqual(filter.ExcludeTags, []string{"延迟不达标", "淘汰"}) {
			t.Fatalf("filter.ExcludeTags = %v, want [延迟不达标 淘汰]", filter.ExcludeTags)
		}
		if filter.DelayStatus != "not_failed" || filter.SpeedStatus != "failed_or_timeout" {
			t.Fatalf("statuses = (%q, %q), want (not_failed, failed_or_timeout)", filter.DelayStatus, filter.SpeedStatus)
		}
	})

	t.Run("falls back to CSV tags and excludeTags when array params omitted", func(t *testing.T) {
		q := url.Values{}
		q.Set("tags", " __untagged__ , 台湾家宽 , ")
		q.Set("excludeTags", " 延迟不达标 , 异常 ")

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/nodes/get?"+q.Encode(), nil)

		filter := buildNodeFilterFromQuery(c)
		if !reflect.DeepEqual(filter.Tags, []string{models.UntaggedNodeFilterValue, "台湾家宽"}) {
			t.Fatalf("CSV filter.Tags = %v, want [__untagged__ 台湾家宽]", filter.Tags)
		}
		if !reflect.DeepEqual(filter.ExcludeTags, []string{"延迟不达标", "异常"}) {
			t.Fatalf("CSV filter.ExcludeTags = %v, want [延迟不达标 异常]", filter.ExcludeTags)
		}
	})
}

func TestNodeGetAndNodeGetIDsShareExcludeTagsAndCompoundStatusFilter(t *testing.T) {
	setupPurityAPITestDB(t)

	seed := []*models.Node{
		{
			Name:        "ok-fast",
			LinkName:    "ok-fast",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.9.0.1:8388#ok-fast",
			DelayStatus: "success",
			DelayTime:   88,
			Tags:        "",
		},
		{
			Name:        "ok-tagged",
			LinkName:    "ok-tagged",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.9.0.2:8388#ok-tagged",
			DelayStatus: "success",
			DelayTime:   120,
			Tags:        "优质",
		},
		{
			Name:        "bad-slow-tagged",
			LinkName:    "bad-slow-tagged",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.9.0.3:8388#bad-slow-tagged",
			DelayStatus: "success",
			DelayTime:   1150,
			Tags:        "延迟不达标",
		},
		{
			Name:        "bad-timeout-tagged",
			LinkName:    "bad-timeout-tagged",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.9.0.4:8388#bad-timeout-tagged",
			DelayStatus: "timeout",
			DelayTime:   -1,
			Tags:        "延迟不达标",
		},
	}
	for _, n := range seed {
		if err := n.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	q := url.Values{}
	q.Add("excludeTags[]", "延迟不达标")
	q.Set("delayStatus", "success")
	q.Set("maxDelay", "999")
	queryStr := q.Encode()

	// 1. NodeGet
	getResp := performAPIGET(t, "/api/v1/nodes/get?"+queryStr, NodeGet)
	if getResp.Code != 200 {
		t.Fatalf("NodeGet code = %d, msg = %q", getResp.Code, getResp.Msg)
	}
	var gotNodes []models.Node
	if err := json.Unmarshal(getResp.Data, &gotNodes); err != nil {
		t.Fatalf("unmarshal NodeGet data: %v", err)
	}
	gotNames := make([]string, 0, len(gotNodes))
	gotIDsFromList := make([]int, 0, len(gotNodes))
	for _, n := range gotNodes {
		gotNames = append(gotNames, n.Name)
		gotIDsFromList = append(gotIDsFromList, n.ID)
	}
	sort.Strings(gotNames)
	sort.Ints(gotIDsFromList)
	if !reflect.DeepEqual(gotNames, []string{"ok-fast", "ok-tagged"}) {
		t.Fatalf("NodeGet names = %v, want [ok-fast ok-tagged]", gotNames)
	}

	// 2. NodeGetIDs（全选操作必须返回完全一致的 ID 集合）
	idsResp := performAPIGET(t, "/api/v1/nodes/ids?"+queryStr, NodeGetIDs)
	if idsResp.Code != 200 {
		t.Fatalf("NodeGetIDs code = %d, msg = %q", idsResp.Code, idsResp.Msg)
	}
	var gotIDs []int
	if err := json.Unmarshal(idsResp.Data, &gotIDs); err != nil {
		t.Fatalf("unmarshal NodeGetIDs data: %v", err)
	}
	sort.Ints(gotIDs)
	if !reflect.DeepEqual(gotIDs, gotIDsFromList) {
		t.Fatalf("NodeGetIDs = %v, want %v (must match NodeGet)", gotIDs, gotIDsFromList)
	}

	// 3. NodeSelector 同步共享同一过滤逻辑
	selResp := performAPIGET(t, "/api/v1/nodes/selector?"+queryStr, NodeSelector)
	if selResp.Code != 200 {
		t.Fatalf("NodeSelector code = %d, msg = %q", selResp.Code, selResp.Msg)
	}
	var selPayload struct {
		Items []models.NodeSelectorItem `json:"items"`
		Total int64                     `json:"total"`
	}
	if err := json.Unmarshal(selResp.Data, &selPayload); err != nil {
		t.Fatalf("unmarshal NodeSelector data: %v", err)
	}
	if selPayload.Total != 2 || len(selPayload.Items) != 2 {
		t.Fatalf("NodeSelector total=%d items=%d, want 2/2", selPayload.Total, len(selPayload.Items))
	}
}
