package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/node/protocol"

	"github.com/gin-gonic/gin"
)

// setupNodeUpdateAPITestDB prepares an isolated database and caches for node update handler tests.
func setupNodeUpdateAPITestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized
	db := testutil.OpenMemoryDB(t, "node_update_api_test")
	if err := db.AutoMigrate(&models.Node{}, &models.SystemSetting{}); err != nil {
		t.Fatalf("auto migrate node update tables: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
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
			_ = models.InitSettingCache()
		}
		testutil.CloseDB(t, db)
	})
}

// TestNodeUpdatePreservesClashExtraWhenLinkUnchanged verifies that metadata-only
// edits keep retained Clash fields, while replacing the link clears stale fields.
func TestNodeUpdatePreservesClashExtraWhenLinkUnchanged(t *testing.T) {
	for _, tt := range []struct {
		name        string
		updatedLink func(original string) string
		wantExtra   string
	}{
		{
			name:        "metadata-only edit",
			updatedLink: func(original string) string { return original },
			wantExtra:   "smux:\n  enabled: true\n",
		},
		{
			name: "link replacement",
			updatedLink: func(string) string {
				return protocol.EncodeSSURL(protocol.Ss{
					Name:   "replacement-node",
					Server: "replacement.example.com",
					Port:   8443,
					Param: protocol.Param{
						Cipher:   "aes-256-gcm",
						Password: "password",
					},
				})
			},
			wantExtra: "",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupNodeUpdateAPITestDB(t)
			originalLink := protocol.EncodeSSURL(protocol.Ss{
				Name:   "source-node",
				Server: "edge.example.com",
				Port:   443,
				Param: protocol.Param{
					Cipher:   "aes-256-gcm",
					Password: "password",
				},
			})
			node := models.Node{
				Name:       "source-node",
				LinkName:   "source-node",
				NameMode:   models.NodeNameModeLink,
				Link:       originalLink,
				ClashExtra: "smux:\n  enabled: true\n",
				Protocol:   "ss",
			}
			if err := node.Add(); err != nil {
				t.Fatalf("add test node: %v", err)
			}

			updatedLink := tt.updatedLink(originalLink)
			form := url.Values{
				"oldname":         {node.Name},
				"oldlink":         {originalLink},
				"link":            {updatedLink},
				"name":            {"renamed-node"},
				"nameMode":        {models.NodeNameModeRemark},
				"dialerProxyName": {""},
				"group":           {"updated-group"},
			}
			recorder := httptest.NewRecorder()
			ginContext, _ := gin.CreateTestContext(recorder)
			ginContext.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/nodes/update", strings.NewReader(form.Encode()))
			ginContext.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			NodeUpdadte(ginContext)
			if recorder.Code != http.StatusOK {
				t.Fatalf("update status = %d, body = %s", recorder.Code, recorder.Body.String())
			}

			var stored models.Node
			if err := database.DB.First(&stored, node.ID).Error; err != nil {
				t.Fatalf("reload updated node: %v", err)
			}
			if stored.ClashExtra != tt.wantExtra {
				t.Fatalf("ClashExtra = %q, want %q", stored.ClashExtra, tt.wantExtra)
			}
		})
	}
}

func performNodeAddForm(t *testing.T, form url.Values) apiJSONResponse {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/nodes/add", strings.NewReader(form.Encode()))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	NodeAdd(c)
	return decodeAPIResponse(t, rec)
}

func TestNodeAddClashYAMLBindsTagsAndReportsCounts(t *testing.T) {
	setupNodeUpdateAPITestDB(t)

	yamlPayload := `proxies:
  - name: "HK-YAML-1"
    type: ss
    server: hk1.example.com
    port: 443
    cipher: aes-128-gcm
    password: pass1
  - name: "JP-YAML-2"
    type: trojan
    server: jp2.example.com
    port: 8443
    password: pass2
  - name: "Bad-Unsupported"
    type: nonexistent-proto
    server: bad.example.com
    port: 80
`

	resp1 := performNodeAddForm(t, url.Values{
		"link":            {yamlPayload},
		"group":           {"yaml-group"},
		"dialerProxyName": {"relay-entry"},
		"tags":            {"vip, hk , ,vip"},
	})
	if resp1.Code != 200 || !strings.Contains(resp1.Msg, "成功添加 2 个节点") {
		t.Fatalf("unexpected first Clash YAML response: %+v", resp1)
	}
	var counts1 struct {
		AddedCount   int `json:"addedCount"`
		SkippedCount int `json:"skippedCount"`
		FailedCount  int `json:"failedCount"`
	}
	if err := json.Unmarshal(resp1.Data, &counts1); err != nil {
		t.Fatalf("decode counts1: %v data=%s", err, string(resp1.Data))
	}
	if counts1.AddedCount != 2 || counts1.SkippedCount != 0 || counts1.FailedCount != 1 {
		t.Fatalf("counts1 = %+v, want added=2 skipped=0 failed=1", counts1)
	}

	var stored []models.Node
	if err := database.DB.Order("id ASC").Find(&stored).Error; err != nil {
		t.Fatalf("query stored nodes: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("expected 2 stored nodes, got %d", len(stored))
	}
	for _, n := range stored {
		if n.Group != "yaml-group" || n.DialerProxyName != "relay-entry" || n.Tags != "vip,hk" {
			t.Fatalf("node metadata/tags mismatch: %+v", n)
		}
	}

	// Re-import with 1 duplicate + 1 new node: skippedCount and addedCount must be separated accurately.
	yamlPayload2 := `proxies:
  - name: "HK-YAML-1-Dup"
    type: ss
    server: hk1.example.com
    port: 443
    cipher: aes-128-gcm
    password: pass1
  - name: "SG-YAML-3"
    type: ss
    server: sg3.example.com
    port: 443
    cipher: aes-128-gcm
    password: pass3
`
	resp2 := performNodeAddForm(t, url.Values{
		"link":  {yamlPayload2},
		"group": {"yaml-group"},
		"tags":  {"fresh"},
	})
	if resp2.Code != 200 {
		t.Fatalf("unexpected second Clash YAML response: %+v", resp2)
	}
	var counts2 struct {
		AddedCount   int `json:"addedCount"`
		SkippedCount int `json:"skippedCount"`
		FailedCount  int `json:"failedCount"`
	}
	if err := json.Unmarshal(resp2.Data, &counts2); err != nil {
		t.Fatalf("decode counts2: %v", err)
	}
	if counts2.AddedCount != 1 || counts2.SkippedCount != 1 || counts2.FailedCount != 0 {
		t.Fatalf("counts2 = %+v, want added=1 skipped=1 failed=0", counts2)
	}
	var sgNode models.Node
	if err := database.DB.Where("link_host = ?", "sg3.example.com").First(&sgNode).Error; err != nil {
		t.Fatalf("load sg3 node: %v", err)
	}
	if sgNode.Tags != "fresh" {
		t.Fatalf("expected sg3 node tags=fresh, got %q", sgNode.Tags)
	}
}

func TestNodeAddBase64LinksAndBase64ClashYAML(t *testing.T) {
	setupNodeUpdateAPITestDB(t)

	link1 := protocol.EncodeSSURL(protocol.Ss{
		Name:   "B64-HK",
		Server: "b64-hk.example.com",
		Port:   443,
		Param:  protocol.Param{Cipher: "aes-128-gcm", Password: "p1"},
	})
	link2 := protocol.EncodeSSURL(protocol.Ss{
		Name:   "B64-JP",
		Server: "b64-jp.example.com",
		Port:   8443,
		Param:  protocol.Param{Cipher: "aes-128-gcm", Password: "p2"},
	})
	rawSub := strings.Join([]string{
		"# comment line",
		link1,
		link2,
		"not-a-valid-line",
	}, "\n")

	// Test raw unpadded URL-safe Base64 with embedded newline wrapping.
	encoded := base64.RawURLEncoding.EncodeToString([]byte(rawSub))
	wrapped := encoded[:16] + "\n" + encoded[16:]

	resp1 := performNodeAddForm(t, url.Values{
		"link":            {wrapped},
		"group":           {"b64-group"},
		"dialerProxyName": {"b64-relay"},
		"tags":            {"b64,fast"},
	})
	if resp1.Code != 200 || !strings.Contains(resp1.Msg, "成功添加 2 个节点") {
		t.Fatalf("unexpected Base64 links response: %+v", resp1)
	}
	var counts1 struct {
		AddedCount   int `json:"addedCount"`
		SkippedCount int `json:"skippedCount"`
		FailedCount  int `json:"failedCount"`
	}
	if err := json.Unmarshal(resp1.Data, &counts1); err != nil {
		t.Fatalf("decode Base64 counts1: %v", err)
	}
	if counts1.AddedCount != 2 || counts1.SkippedCount != 0 || counts1.FailedCount != 1 {
		t.Fatalf("counts1 = %+v, want added=2 skipped=0 failed=1", counts1)
	}
	var nodes []models.Node
	if err := database.DB.Where("\"group\" = ?", "b64-group").Find(&nodes).Error; err != nil {
		t.Fatalf("query b64 nodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 b64 nodes, got %d", len(nodes))
	}
	for _, n := range nodes {
		if n.Tags != "b64,fast" || n.DialerProxyName != "b64-relay" {
			t.Fatalf("unexpected b64 node fields: %+v", n)
		}
	}

	// Re-submit same Base64 payload + 1 new link: duplicates must be counted in skippedCount.
	link3 := protocol.EncodeSSURL(protocol.Ss{
		Name:   "B64-US",
		Server: "b64-us.example.com",
		Port:   443,
		Param:  protocol.Param{Cipher: "aes-128-gcm", Password: "p3"},
	})
	encoded2 := base64.StdEncoding.EncodeToString([]byte(rawSub + "\n" + link3))
	resp2 := performNodeAddForm(t, url.Values{
		"link":  {encoded2},
		"group": {"b64-group"},
		"tags":  {"b64new"},
	})
	if resp2.Code != 200 {
		t.Fatalf("unexpected Base64 dedup response: %+v", resp2)
	}
	var counts2 struct {
		AddedCount   int `json:"addedCount"`
		SkippedCount int `json:"skippedCount"`
		FailedCount  int `json:"failedCount"`
	}
	if err := json.Unmarshal(resp2.Data, &counts2); err != nil {
		t.Fatalf("decode Base64 counts2: %v", err)
	}
	if counts2.AddedCount != 1 || counts2.SkippedCount != 2 || counts2.FailedCount != 1 {
		t.Fatalf("counts2 = %+v, want added=1 skipped=2 failed=1", counts2)
	}

	// Base64-wrapped Clash YAML must also be decoded and imported with tags.
	b64YAML := base64.StdEncoding.EncodeToString([]byte(`proxies:
  - name: "B64-YAML-Node"
    type: ss
    server: b64-yaml.example.com
    port: 443
    cipher: aes-128-gcm
    password: pyaml
`))
	resp3 := performNodeAddForm(t, url.Values{
		"link":  {b64YAML},
		"group": {"b64-yaml-group"},
		"tags":  {"b64yaml"},
	})
	if resp3.Code != 200 {
		t.Fatalf("unexpected Base64 YAML response: %+v", resp3)
	}
	var counts3 struct {
		AddedCount   int `json:"addedCount"`
		SkippedCount int `json:"skippedCount"`
		FailedCount  int `json:"failedCount"`
	}
	if err := json.Unmarshal(resp3.Data, &counts3); err != nil {
		t.Fatalf("decode Base64 YAML counts3: %v", err)
	}
	if counts3.AddedCount != 1 || counts3.SkippedCount != 0 || counts3.FailedCount != 0 {
		t.Fatalf("counts3 = %+v, want added=1 skipped=0 failed=0", counts3)
	}
	var yamlNode models.Node
	if err := database.DB.Where("link_host = ?", "b64-yaml.example.com").First(&yamlNode).Error; err != nil {
		t.Fatalf("load b64-yaml node: %v", err)
	}
	if yamlNode.Tags != "b64yaml" || yamlNode.Group != "b64-yaml-group" {
		t.Fatalf("unexpected b64-yaml node: %+v", yamlNode)
	}

	// Non-Base64 garbage without :// must still be rejected cleanly.
	badResp := performNodeAddForm(t, url.Values{
		"link": {"definitely-not-a-node-link-or-base64!!!"},
	})
	if badResp.Code == 200 {
		t.Fatalf("expected invalid payload rejection, got %+v", badResp)
	}
}
