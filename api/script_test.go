package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"sublink/cache"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"

	"github.com/gin-gonic/gin"
)

func setupScriptAPITestDB(t *testing.T) {
	t.Helper()
	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db := testutil.OpenMemoryDB(t, "script_api_test")
	if err := db.AutoMigrate(&models.Script{}, &models.Subcription{}, &models.SubcriptionScript{}); err != nil {
		t.Fatalf("auto migrate scripts: %v", err)
	}
	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = true
	if err := models.InitScriptCache(); err != nil {
		t.Fatalf("init script cache: %v", err)
	}

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		if oldDB != nil {
			_ = models.InitScriptCache()
		}
		testutil.CloseDB(t, db)
	})
}

func performScriptJSON(t *testing.T, handler gin.HandlerFunc, method string, payload any) apiJSONResponse {
	t.Helper()
	gin.SetMode(gin.TestMode)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(context.Background(), method, "/", bytes.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	handler(c)
	return decodeAPIResponse(t, rec)
}

func TestScriptAddAndUpdateSyntaxAndURLValidation(t *testing.T) {
	setupScriptAPITestDB(t)

	// 1. Invalid JS syntax on ScriptAdd must be rejected.
	badSyntax := performScriptJSON(t, ScriptAdd, http.MethodPost, map[string]any{
		"name":    "broken-js",
		"version": "1.0.0",
		"content": "function filterNode(nodes { return nodes; }",
	})
	if badSyntax.Code == 200 || !strings.Contains(badSyntax.Msg, "语法") {
		t.Fatalf("expected syntax rejection, got %+v", badSyntax)
	}

	// 2. Invalid SourceURL scheme must be rejected.
	badURL := performScriptJSON(t, ScriptAdd, http.MethodPost, map[string]any{
		"name":       "bad-url",
		"version":    "1.0.0",
		"content":    "function filterNode(nodes) { return nodes; }",
		"source_url": "ftp://example.com/script.js",
	})
	if badURL.Code == 200 || !strings.Contains(badURL.Msg, "http") {
		t.Fatalf("expected source_url rejection, got %+v", badURL)
	}

	// 3. Valid script succeeds.
	okAdd := performScriptJSON(t, ScriptAdd, http.MethodPost, map[string]any{
		"name":       "valid-script",
		"version":    "1.0.0",
		"content":    "function filterNode(nodes) { return nodes; }",
		"source_url": "https://example.com/valid.js",
	})
	if okAdd.Code != 200 {
		t.Fatalf("expected add success, got %+v", okAdd)
	}
	var added models.Script
	if err := json.Unmarshal(okAdd.Data, &added); err != nil || added.ID <= 0 {
		t.Fatalf("decode added script: err=%v data=%s", err, string(okAdd.Data))
	}

	// 4. ScriptUpdate with broken syntax must be rejected and preserve previous valid content.
	badUpdate := performScriptJSON(t, ScriptUpdate, http.MethodPost, map[string]any{
		"id":         added.ID,
		"name":       added.Name,
		"version":    added.Version,
		"content":    "function broken( {",
		"source_url": added.SourceURL,
	})
	if badUpdate.Code == 200 {
		t.Fatalf("expected broken syntax update to fail, got %+v", badUpdate)
	}
	stored, err := models.GetScriptByID(added.ID)
	if err != nil || !strings.Contains(stored.Content, "filterNode") {
		t.Fatalf("old script content corrupted: %+v %v", stored, err)
	}

	// 5. ScriptUpdate clearing source_url persists empty source_url.
	clearUpdate := performScriptJSON(t, ScriptUpdate, http.MethodPost, map[string]any{
		"id":         added.ID,
		"name":       added.Name,
		"version":    added.Version,
		"content":    "function subMod(input) { return input; }",
		"source_url": "",
		"use_proxy":  false,
		"proxy_link": "",
	})
	if clearUpdate.Code != 200 {
		t.Fatalf("expected clear source_url update to succeed, got %+v", clearUpdate)
	}
	stored, err = models.GetScriptByID(added.ID)
	if err != nil || stored.SourceURL != "" || !strings.Contains(stored.Content, "subMod") {
		t.Fatalf("expected updated content and cleared source_url, got %+v %v", stored, err)
	}
}

func TestScriptAddAutoFetchAndSyncPreservesOldContentOnFailure(t *testing.T) {
	setupScriptAPITestDB(t)

	var mode atomic.Int32 // 0=valid v1, 1=valid v2, 2=broken syntax, 3=http 500, 4=empty
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			_, _ = w.Write([]byte("function filterNode(nodes) { return nodes; } // v1"))
		case 1:
			_, _ = w.Write([]byte("function filterNode(nodes) { return nodes.slice(0, 1); } // v2"))
		case 2:
			_, _ = w.Write([]byte("function brokenSyntax( {"))
		case 3:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream error"))
		case 4:
			_, _ = w.Write([]byte("   \n  "))
		}
	}))
	defer srv.Close()

	// 1. Add with SourceURL + empty content auto-fetches and validates v1.
	addResp := performScriptJSON(t, ScriptAdd, http.MethodPost, map[string]any{
		"name":       "remote-script",
		"version":    "1.0.0",
		"content":    "",
		"source_url": srv.URL + "/filter.js",
	})
	if addResp.Code != 200 {
		t.Fatalf("expected auto-fetch add success, got %+v", addResp)
	}
	var created models.Script
	if err := json.Unmarshal(addResp.Data, &created); err != nil {
		t.Fatalf("unmarshal created script: %v", err)
	}
	if !strings.Contains(created.Content, "// v1") || created.LastSyncStatus != "success" || created.LastSyncAt == nil {
		t.Fatalf("unexpected auto-fetched script: %+v", created)
	}

	// 2. Sync valid v2 updates content and bumps render version.
	mode.Store(1)
	verBeforeSuccess := cache.GetSubscriptionRenderVersion()
	syncOK := performScriptJSON(t, ScriptSync, http.MethodPost, map[string]any{"id": created.ID})
	if syncOK.Code != 200 {
		t.Fatalf("expected v2 sync success, got %+v", syncOK)
	}
	var synced models.Script
	if err := json.Unmarshal(syncOK.Data, &synced); err != nil {
		t.Fatalf("unmarshal synced script: %v", err)
	}
	if !strings.Contains(synced.Content, "// v2") || synced.LastSyncStatus != "success" || synced.LastSyncError != "" {
		t.Fatalf("unexpected synced script: %+v", synced)
	}
	if cache.GetSubscriptionRenderVersion() <= verBeforeSuccess {
		t.Fatal("successful script sync must bump subscription render version")
	}

	// 3. Broken syntax, HTTP 500, and empty remote body MUST NOT overwrite v2 or bump render version.
	for _, tc := range []struct {
		name string
		mode int32
	}{
		{name: "syntax-error", mode: 2},
		{name: "http-500", mode: 3},
		{name: "empty-body", mode: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode.Store(tc.mode)
			verBefore := cache.GetSubscriptionRenderVersion()
			failResp := performScriptJSON(t, ScriptSync, http.MethodPost, map[string]any{"id": created.ID})
			if failResp.Code == 200 {
				t.Fatalf("%s: expected sync failure, got %+v", tc.name, failResp)
			}
			stored, err := models.GetScriptByID(created.ID)
			if err != nil {
				t.Fatalf("reload script: %v", err)
			}
			if !strings.Contains(stored.Content, "// v2") {
				t.Fatalf("%s: failed sync overwrote old content: %q", tc.name, stored.Content)
			}
			if stored.LastSyncStatus != "failed" || stored.LastSyncError == "" {
				t.Fatalf("%s: expected failed sync metadata, got status=%q err=%q", tc.name, stored.LastSyncStatus, stored.LastSyncError)
			}
			if cache.GetSubscriptionRenderVersion() != verBefore {
				t.Fatalf("%s: failed sync must not bump render version", tc.name)
			}
		})
	}
}
