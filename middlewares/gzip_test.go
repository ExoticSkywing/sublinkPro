package middlewares

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
)

func gunzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip.NewReader failed: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip read failed: %v", err)
	}
	return out
}

func gzipBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(plain); err != nil {
		t.Fatalf("gzip write failed: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close failed: %v", err)
	}
	return buf.Bytes()
}

func TestGzipMiddlewareCompressesJSONAPI(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(GzipMiddleware())

	payload := map[string]any{
		"code": 200,
		"msg":  "ok",
		"data": strings.Repeat("sublink-node-item-", 64),
	}
	r.GET("/api/v1/nodes/get", func(c *gin.Context) {
		c.JSON(http.StatusOK, payload)
	})

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/nodes/get", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding=%q, want gzip", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("Vary=%q, want Accept-Encoding", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Fatalf("Content-Length=%q, want empty when streaming gzip", got)
	}

	plain := gunzipBytes(t, rec.Body.Bytes())
	var decoded map[string]any
	if err := json.Unmarshal(plain, &decoded); err != nil {
		t.Fatalf("unmarshal gunzipped JSON failed: %v", err)
	}
	if decoded["data"] != payload["data"] {
		t.Fatalf("decoded data mismatch: got %v", decoded["data"])
	}
}

func TestGzipMiddlewareCompressesStaticJSAndSkipsBinaryAssets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(GzipMiddleware())

	jsBody := strings.Repeat(`export const app = "sublinkPro";`+"\n", 80)
	pngBody := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}
	woff2Body := []byte("wOF2fakefontpayloaddata1234567890")
	assets := fstest.MapFS{
		"index-Dn6G4aix.js": &fstest.MapFile{Data: []byte(jsBody)},
		"logo.png":          &fstest.MapFile{Data: pngBody},
		"font.woff2":        &fstest.MapFile{Data: woff2Body},
	}
	r.StaticFS("/assets", http.FS(assets))

	// JS bundle must be gzipped and Content-Length deleted so http.FileServer's raw length isn't sent.
	jsReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/assets/index-Dn6G4aix.js", nil)
	jsReq.Header.Set("Accept-Encoding", "gzip")
	jsRec := httptest.NewRecorder()
	r.ServeHTTP(jsRec, jsReq)

	if jsRec.Code != http.StatusOK {
		t.Fatalf("JS status=%d, want 200", jsRec.Code)
	}
	if got := jsRec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("JS Content-Encoding=%q, want gzip", got)
	}
	if got := jsRec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("JS Vary=%q, want Accept-Encoding", got)
	}
	if got := jsRec.Header().Get("Content-Length"); got != "" {
		t.Fatalf("JS Content-Length=%q, want empty", got)
	}
	if got := string(gunzipBytes(t, jsRec.Body.Bytes())); got != jsBody {
		t.Fatalf("JS gunzipped body mismatch: len=%d want=%d", len(got), len(jsBody))
	}
	if jsRec.Body.Len() >= len(jsBody) {
		t.Fatalf("expected compressed JS (%d) to be smaller than raw (%d)", jsRec.Body.Len(), len(jsBody))
	}

	// PNG and WOFF2 must NOT be gzipped.
	for _, tc := range []struct {
		path string
		want []byte
	}{
		{path: "/assets/logo.png", want: pngBody},
		{path: "/assets/font.woff2", want: woff2Body},
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d, want 200", tc.path, rec.Code)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("%s Content-Encoding=%q, want empty", tc.path, got)
		}
		if !bytes.Equal(rec.Body.Bytes(), tc.want) {
			t.Fatalf("%s body mismatch", tc.path)
		}
	}
}

func TestGzipMiddlewareSkipsSSEAndPreservesFlusher(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(GzipMiddleware())

	var sseFlushed, dynamicSSEFlushed bool
	r.GET("/api/sse", func(c *gin.Context) {
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		flusher, ok := c.Writer.(http.Flusher)
		if !ok {
			t.Errorf("/api/sse c.Writer does not implement http.Flusher")
			return
		}
		flusher.Flush()
		_, _ = c.Writer.WriteString("event: ping\ndata: {\"ok\":true}\n\n")
		flusher.Flush()
		sseFlushed = true
	})

	// Non-/api/sse path that emits text/event-stream (e.g. AI streaming endpoint).
	r.POST("/api/v1/template/stream", func(c *gin.Context) {
		c.Writer.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		flusher, ok := c.Writer.(http.Flusher)
		if !ok {
			t.Errorf("dynamic SSE c.Writer does not implement http.Flusher")
			return
		}
		_, _ = c.Writer.WriteString("event: chunk\ndata: hello\n\n")
		flusher.Flush()
		dynamicSSEFlushed = true
	})

	req1 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/sse", nil)
	req1.Header.Set("Accept-Encoding", "gzip")
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)

	if !sseFlushed || !rec1.Flushed {
		t.Fatalf("/api/sse expected Flusher flush: handler=%v rec=%v", sseFlushed, rec1.Flushed)
	}
	if got := rec1.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("/api/sse Content-Encoding=%q, want empty", got)
	}
	if !strings.Contains(rec1.Body.String(), "event: ping") {
		t.Fatalf("/api/sse body=%q, want raw SSE event", rec1.Body.String())
	}

	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/template/stream", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)

	if !dynamicSSEFlushed || !rec2.Flushed {
		t.Fatalf("dynamic SSE expected Flusher flush: handler=%v rec=%v", dynamicSSEFlushed, rec2.Flushed)
	}
	if got := rec2.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("dynamic SSE Content-Encoding=%q, want empty", got)
	}
	if !strings.Contains(rec2.Body.String(), "event: chunk") {
		t.Fatalf("dynamic SSE body=%q, want raw SSE event", rec2.Body.String())
	}
}

func TestGzipMiddlewareNeverDoubleCompressesPreEncodedOrSubscriptionEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(GzipMiddleware())

	original := []byte(strings.Repeat("proxies:\n  - name: hk-01\n", 40))
	preCompressed := gzipBytes(t, original)

	// Generic endpoint that sets Content-Encoding: gzip itself.
	r.GET("/api/v1/precompressed", func(c *gin.Context) {
		c.Header("Content-Encoding", "gzip")
		c.Header("Vary", "Accept-Encoding")
		c.Data(http.StatusOK, "text/yaml; charset=utf-8", preCompressed)
	})

	// Subscription endpoints that manage their own gzip cache.
	servePrecompressed := func(c *gin.Context) {
		c.Header("Content-Encoding", "gzip")
		c.Header("Vary", "Accept-Encoding")
		c.Data(http.StatusOK, "text/yaml; charset=utf-8", preCompressed)
	}
	r.GET("/c/", servePrecompressed)
	r.GET("/d/:token", servePrecompressed)
	r.GET("/paraspace/*action", servePrecompressed)

	for _, path := range []string{
		"/api/v1/precompressed",
		"/c/?token=abc",
		"/d/tok123",
		"/paraspace/group/tok123",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d, want 200", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("%s Content-Encoding=%q, want gzip", path, got)
		}
		if !bytes.Equal(rec.Body.Bytes(), preCompressed) {
			t.Fatalf("%s response bytes altered (possible double compression)", path)
		}
		// A single gunzip must recover the exact original plaintext.
		if plain := gunzipBytes(t, rec.Body.Bytes()); !bytes.Equal(plain, original) {
			t.Fatalf("%s single gunzip mismatch", path)
		}
	}
}

func TestGzipMiddlewareSkipsWithoutAcceptEncodingAndSpecialCases(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(GzipMiddleware())

	r.GET("/api/v1/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"pong": true})
	})
	r.HEAD("/api/v1/ping", func(c *gin.Context) {
		c.Header("Content-Type", "application/json; charset=utf-8")
		c.Status(http.StatusOK)
	})
	r.GET("/api/v1/binary", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/octet-stream", []byte{1, 2, 3, 4, 5})
	})
	r.GET("/api/v1/nocontent", func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	// No Accept-Encoding header -> left uncompressed.
	reqNoAE := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/ping", nil)
	recNoAE := httptest.NewRecorder()
	r.ServeHTTP(recNoAE, reqNoAE)
	if got := recNoAE.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("no Accept-Encoding: Content-Encoding=%q, want empty", got)
	}
	if !strings.Contains(recNoAE.Body.String(), `"pong":true`) {
		t.Fatalf("no Accept-Encoding: body=%q", recNoAE.Body.String())
	}

	// gzip;q=0 -> explicitly rejected.
	reqQZero := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/ping", nil)
	reqQZero.Header.Set("Accept-Encoding", "gzip;q=0, identity")
	recQZero := httptest.NewRecorder()
	r.ServeHTTP(recQZero, reqQZero)
	if got := recQZero.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("gzip;q=0: Content-Encoding=%q, want empty", got)
	}

	// HEAD request -> never compressed, empty body.
	reqHead := httptest.NewRequestWithContext(context.Background(), http.MethodHead, "/api/v1/ping", nil)
	reqHead.Header.Set("Accept-Encoding", "gzip")
	recHead := httptest.NewRecorder()
	r.ServeHTTP(recHead, reqHead)
	if got := recHead.Header().Get("Content-Encoding"); got != "" || recHead.Body.Len() != 0 {
		t.Fatalf("HEAD: ce=%q len=%d, want empty", got, recHead.Body.Len())
	}

	// WebSocket upgrade -> skipped.
	reqWS := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/ping", nil)
	reqWS.Header.Set("Accept-Encoding", "gzip")
	reqWS.Header.Set("Upgrade", "websocket")
	recWS := httptest.NewRecorder()
	r.ServeHTTP(recWS, reqWS)
	if got := recWS.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Upgrade: Content-Encoding=%q, want empty", got)
	}

	// application/octet-stream -> skipped.
	reqBin := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/binary", nil)
	reqBin.Header.Set("Accept-Encoding", "gzip")
	recBin := httptest.NewRecorder()
	r.ServeHTTP(recBin, reqBin)
	if got := recBin.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("octet-stream: Content-Encoding=%q, want empty", got)
	}

	// 204 No Content -> skipped, zero body.
	req204 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/nocontent", nil)
	req204.Header.Set("Accept-Encoding", "gzip")
	rec204 := httptest.NewRecorder()
	r.ServeHTTP(rec204, req204)
	if rec204.Code != http.StatusNoContent || rec204.Header().Get("Content-Encoding") != "" || rec204.Body.Len() != 0 {
		t.Fatalf("204: code=%d ce=%q len=%d", rec204.Code, rec204.Header().Get("Content-Encoding"), rec204.Body.Len())
	}
}

func TestGzipMiddlewareConcurrentPoolSafety(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(GzipMiddleware())
	r.GET("/api/v1/concurrent", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"id": c.Query("id"), "payload": strings.Repeat("abc123", 100)})
	})

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/concurrent?id=worker", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
				t.Errorf("worker %d unexpected response: code=%d ce=%q", idx, rec.Code, rec.Header().Get("Content-Encoding"))
				return
			}
			plain := gunzipBytes(t, rec.Body.Bytes())
			if !strings.Contains(string(plain), `"id":"worker"`) {
				t.Errorf("worker %d unexpected gunzipped body: %s", idx, string(plain))
			}
		}(i)
	}
	wg.Wait()
}
