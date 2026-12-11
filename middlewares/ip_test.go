package middlewares

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupIPMiddlewareTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "middleware_ip_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&models.Subcription{}, &models.SubLogs{}); err != nil {
		t.Fatalf("auto migrate test tables: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("init subcription cache: %v", err)
	}
	if err := models.InitSubLogsCache(); err != nil {
		t.Fatalf("init sublogs cache: %v", err)
	}

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
	})

	return db
}

func TestGetIpSkipsWhenSubnameMissingEmptyOrAborted(t *testing.T) {
	db := setupIPMiddlewareTestDB(t)
	gin.SetMode(gin.TestMode)

	sub := models.Subcription{Name: "real-sub"}
	if err := db.Create(&sub).Error; err != nil {
		t.Fatalf("create sub: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("reload sub cache: %v", err)
	}

	r := gin.New()
	r.GET("/silent-404", GetIp, func(c *gin.Context) {
		c.Status(http.StatusNotFound)
	})
	r.GET("/empty-subname", GetIp, func(c *gin.Context) {
		c.Set("subname", "   ")
		c.Status(http.StatusFound)
	})
	r.GET("/aborted-with-subname", GetIp, func(c *gin.Context) {
		c.Set("subname", "real-sub")
		c.Set("shareID", 5)
		c.AbortWithStatus(http.StatusForbidden)
	})
	r.GET("/valid", GetIp, func(c *gin.Context) {
		c.Set("subname", "real-sub")
		c.Set("shareID", 5)
		c.String(http.StatusOK, "ok")
	})

	for _, path := range []string{"/silent-404", "/empty-subname", "/aborted-with-subname"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "198.51.100.10:12345"
		req.Header.Set("User-Agent", "curl/8.9.1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
	}

	var count int64
	if err := db.Model(&models.SubLogs{}).Count(&count).Error; err != nil {
		t.Fatalf("count sub_logs: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 sub_logs for missing/empty subname or aborted requests, got %d", count)
	}

	// 正常请求应正常落库
	req := httptest.NewRequest(http.MethodGet, "/valid", nil)
	req.RemoteAddr = "198.51.100.11:12345"
	req.Header.Set("User-Agent", "FlClash/0.8.76")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if err := db.Model(&models.SubLogs{}).Count(&count).Error; err != nil {
		t.Fatalf("count sub_logs after valid request: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 sub_logs row after valid request, got %d", count)
	}
	logRow, ok := models.FindSubLog(sub.ID, 5, "198.51.100.11")
	if !ok || logRow.Count != 1 || logRow.UA != "FlClash/0.8.76" {
		t.Fatalf("unexpected valid sub_log row: ok=%v row=%+v", ok, logRow)
	}
}
