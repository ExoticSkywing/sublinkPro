package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/services/probe"
	"testing"

	"github.com/gin-gonic/gin"
)

func setupNodeCheckProfileTestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db := testutil.OpenMemoryDB(t, "node_check_profile_api")
	if err := db.AutoMigrate(&models.NodeCheckProfile{}); err != nil {
		t.Fatalf("auto migrate node_check_profiles: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := models.InitNodeCheckProfileCache(); err != nil {
		t.Fatalf("init profile cache: %v", err)
	}

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		if oldDB != nil {
			_ = models.InitNodeCheckProfileCache()
		}
		testutil.CloseDB(t, db)
	})
}

func TestNodeCheckProfileTokenRedactionPreservationAndProbeTest(t *testing.T) {
	setupNodeCheckProfileTestDB(t)

	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	secretToken := hex.EncodeToString(buf)

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:  secretToken,
		Region: "CN-Pad",
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen 127.0.0.1: %v", err)
	}
	probeSrv := httptest.NewUnstartedServer(runner.Handler())
	probeSrv.Listener = ln
	probeSrv.Start()
	t.Cleanup(probeSrv.Close)

	// 1. 创建远端策略，响应必须隐藏明文 probeToken 并返回 hasProbeToken=true
	createRec := performJSONRequest(t, CreateNodeCheckProfile, http.MethodPost, map[string]any{
		"name":         "国内探针策略",
		"executorType": "remote",
		"probeUrl":     probeSrv.URL,
		"probeToken":   secretToken,
		"mode":         "tcp",
		"timeout":      8,
	})
	createResp := decodeAPIResponse(t, createRec)
	if createResp.Code != 200 {
		t.Fatalf("create failed: code=%d msg=%s", createResp.Code, createResp.Msg)
	}

	var created models.NodeCheckProfile
	if err := json.Unmarshal(createResp.Data, &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	if created.ProbeToken != "" {
		t.Fatalf("security leak: probeToken was returned in API response!")
	}
	if !created.HasProbeToken {
		t.Fatal("expected hasProbeToken=true")
	}

	// 2. 模拟前端列表切换定时开关（probeToken 传空串，clearProbeToken=false），原密钥必须保留不丢
	gin.SetMode(gin.TestMode)
	updatePayload, _ := json.Marshal(map[string]any{
		"name":            "国内探针策略",
		"enabled":         false,
		"executorType":    "remote",
		"probeUrl":        probeSrv.URL,
		"probeToken":      "",
		"clearProbeToken": false,
		"mode":            "tcp",
		"timeout":         8,
	})
	updRec := httptest.NewRecorder()
	updCtx, _ := gin.CreateTestContext(updRec)
	updCtx.Params = gin.Params{{Key: "id", Value: strconv.Itoa(created.ID)}}
	updCtx.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/", bytes.NewReader(updatePayload))
	updCtx.Request.Header.Set("Content-Type", "application/json")
	UpdateNodeCheckProfile(updCtx)

	updResp := decodeAPIResponse(t, updRec)
	if updResp.Code != 200 {
		t.Fatalf("toggle update failed: code=%d msg=%s", updResp.Code, updResp.Msg)
	}

	inDB, err := models.GetNodeCheckProfileByID(created.ID)
	if err != nil {
		t.Fatalf("get profile from db: %v", err)
	}
	if inDB.ProbeToken != secretToken {
		t.Fatal("expected stored ProbeToken to be preserved when probeToken is empty")
	}

	// 3. 测试连通接口：编辑态不重填密钥（传 profileId + 空 probeToken）必须能复用库中密钥连通探针
	testRec := performJSONRequest(t, TestNodeCheckProbe, http.MethodPost, map[string]any{
		"profileId":  created.ID,
		"probeUrl":   probeSrv.URL,
		"probeToken": "",
	})
	testResp := decodeAPIResponse(t, testRec)
	if testResp.Code != 200 {
		t.Fatalf("TestNodeCheckProbe failed: code=%d msg=%s", testResp.Code, testResp.Msg)
	}
}
