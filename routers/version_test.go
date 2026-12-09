package routers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestVersionRouteLoopbackVsExternal(t *testing.T) {
	t.Cleanup(func() { _ = os.Remove("template") })
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Version(r, "router-test-v1")

	localReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/version", nil)
	localReq.RemoteAddr = "127.0.0.1:41234"
	localRec := httptest.NewRecorder()
	r.ServeHTTP(localRec, localReq)
	if localRec.Code != http.StatusOK || !strings.Contains(localRec.Body.String(), "router-test-v1") {
		t.Fatalf("loopback version route failed: status=%d body=%s", localRec.Code, localRec.Body.String())
	}

	extReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/version", nil)
	extReq.RemoteAddr = "198.51.100.20:41234"
	extRec := httptest.NewRecorder()
	r.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusNotFound || extRec.Body.Len() != 0 {
		t.Fatalf("external unauth version route: got status=%d body=%q, want empty 404", extRec.Code, extRec.Body.String())
	}
}
