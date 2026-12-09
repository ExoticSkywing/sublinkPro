package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sublink/api"

	"github.com/gin-gonic/gin"
)

func TestInjectConfigToHTMLUsesAppConfig(t *testing.T) {
	raw := "<!doctype html><html><head><title>ParaSpace</title></head><body></body></html>"
	got := injectConfigToHTML(raw, "/panel")
	if !strings.Contains(got, `<script>window.__APP_CONFIG__={basePath:"/panel"}</script>`) {
		t.Fatalf("expected window.__APP_CONFIG__ script, got %s", got)
	}
	if strings.Contains(got, "__SUBLINK_CONFIG__") {
		t.Fatalf("unexpected legacy __SUBLINK_CONFIG__ in HTML: %s", got)
	}
}

func TestRobotsTxtRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerRobotsRoute(r)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/robots.txt", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("robots.txt status=%d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("robots.txt Content-Type=%q, want text/plain; charset=utf-8", got)
	}
	if rec.Body.String() != "User-agent: *\nDisallow: /\n" {
		t.Fatalf("robots.txt body=%q, want Disallow all", rec.Body.String())
	}
	if got := rec.Header().Get("X-Robots-Tag"); got != api.RobotsNoIndexHeader {
		t.Fatalf("robots.txt X-Robots-Tag=%q, want %q", got, api.RobotsNoIndexHeader)
	}
}

func TestServePublicHTMLBlocksPreviewCrawlersAndSetsRobotsHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	sampleHTML := []byte("<!doctype html><html><head><title>ParaSpace</title></head><body>ok</body></html>")
	r.GET("/", func(c *gin.Context) {
		servePublicHTML(c, sampleHTML, "text/html; charset=utf-8", "")
	})

	for _, ua := range []string{
		"Discourse Forum Onebox v3.3.0",
		"Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)",
		"TelegramBot (like TwitterBot)",
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
		req.Header.Set("User-Agent", ua)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
			t.Fatalf("crawler %q on /: status=%d body=%q, want empty 404", ua, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-Robots-Tag"); got != api.RobotsNoIndexHeader {
			t.Fatalf("crawler %q X-Robots-Tag=%q, want %q", ua, got, api.RobotsNoIndexHeader)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("crawler %q Cache-Control=%q, want no-store", ua, got)
		}
	}

	// Normal browser receives HTML with X-Robots-Tag and window.__APP_CONFIG__.
	browserReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	browserReq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36")
	browserRec := httptest.NewRecorder()
	r.ServeHTTP(browserRec, browserReq)
	if browserRec.Code != http.StatusOK {
		t.Fatalf("browser on /: status=%d, want 200", browserRec.Code)
	}
	if got := browserRec.Header().Get("X-Robots-Tag"); got != api.RobotsNoIndexHeader {
		t.Fatalf("browser X-Robots-Tag=%q, want %q", got, api.RobotsNoIndexHeader)
	}
	if !strings.Contains(browserRec.Body.String(), `window.__APP_CONFIG__={basePath:""}`) || strings.Contains(browserRec.Body.String(), "__SUBLINK_CONFIG__") {
		t.Fatalf("unexpected injected HTML body: %s", browserRec.Body.String())
	}
}
