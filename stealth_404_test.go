package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"sublink/api"

	"github.com/gin-gonic/gin"
)

func newStealthTestEngine(staticRoot fstest.MapFS, webBasePath string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerRobotsRoute(r)
	if staticRoot != nil {
		registerFrontendStaticRoutes(r, staticRoot, webBasePath)
		registerWebNoRoute(r, staticRoot, webBasePath)
	} else {
		registerFrontendStaticRoutes(r, nil, webBasePath)
		registerWebNoRoute(r, nil, webBasePath)
	}
	return r
}

func testEmbeddedStaticFS() fstest.MapFS {
	return fstest.MapFS{
		"static/index.html": &fstest.MapFile{
			Data: []byte(`<!doctype html><html><head><title>ParaSpace</title><script type="module" src="/assets/index.js"></script></head><body><div id="root">SublinkPro</div></body></html>`),
		},
		"static/assets/index.js": &fstest.MapFile{
			Data: []byte(`console.log("app");`),
		},
		"static/images/favicon.ico": &fstest.MapFile{
			Data: []byte{0x00, 0x00, 0x01, 0x00},
		},
		"static/sw.js": &fstest.MapFile{
			Data: []byte(`self.addEventListener("install", () => {});`),
		},
		"static/manifest.webmanifest": &fstest.MapFile{
			Data: []byte(`{"name":"App","start_url":"/admin"}`),
		},
	}
}

func assertStealth404Headers(t *testing.T, rec *httptest.ResponseRecorder, label string) {
	t.Helper()
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%s: status=%d, want 404", label, rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("%s: Content-Type=%q, want text/html; charset=utf-8", label, got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store, no-cache, must-revalidate" {
		t.Fatalf("%s: Cache-Control=%q, want no-store, no-cache, must-revalidate", label, got)
	}
	if got := rec.Header().Get("Pragma"); got != "no-cache" {
		t.Fatalf("%s: Pragma=%q, want no-cache", label, got)
	}
	if got := rec.Header().Get("X-Robots-Tag"); got != api.RobotsNoIndexHeader {
		t.Fatalf("%s: X-Robots-Tag=%q, want %q", label, got, api.RobotsNoIndexHeader)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("%s: X-Content-Type-Options=%q, want nosniff", label, got)
	}
}

func assertStealth404Body(t *testing.T, body string, label string) {
	t.Helper()
	if len(body) >= 16*1024 {
		t.Fatalf("%s: body length=%d, want < 16384 bytes", label, len(body))
	}
	for _, want := range []string{
		"<title>404</title>",
		`<meta name="robots" content="noindex, nofollow, noarchive">`,
		`<link rel="icon" href="data:,">`,
		"#040507",
		`feTurbulence type="fractalNoise" baseFrequency="0.82" numOctaves="3" stitchTiles="stitch"`,
		"M 64 12 L 12 92 L 12 102 L 62 102 L 62 130 L 73 130 L 73 102 L 90 102 L 90 92 L 73 92 L 73 12 Z M 62 31 L 62 92 L 23 92 Z",
		`id="n4L"`,
		`id="n4R"`,
		`stroke-width="1.15"`,
		`stop-opacity="0.62"`,
		`stop-opacity="0.068"`,
		"REP=175",
		"N=240",
		"rgba(222,230,245,0.44)",
		`<canvas id="eclipse"`,
		"404 // NULL",
		"0x0194",
		`<span class="status">NOT FOUND</span>`,
		"<script>",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("%s: expected body to contain %q", label, want)
		}
	}
	for _, forbidden := range []string{
		"/assets/",
		"ParaSpace",
		"SublinkPro",
		"__APP_CONFIG__",
		"<script src",
		"http://",
		"https://",
		"<button",
		"<a ",
		"flare-waist",
		"drop-shadow",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("%s: body leaked forbidden token %q", label, forbidden)
		}
	}
}

func TestStealth404RoutesAndPayloads(t *testing.T) {
	r := newStealthTestEngine(testEmbeddedStaticFS(), "")

	// GET stealth 404 paths
	for _, path := range []string{
		"/",
		"/index.html",
		"//index.html",
		"/portal",
		"/random-probe",
		"/wp-admin",
		"/administer",
		"/login2",
		"/admin/../portal",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		assertStealth404Headers(t, rec, "GET "+path)
		assertStealth404Body(t, rec.Body.String(), "GET "+path)
	}

	// HEAD / returns 404 with Content-Type and empty body
	headReq := httptest.NewRequestWithContext(context.Background(), http.MethodHead, "/", nil)
	headRec := httptest.NewRecorder()
	r.ServeHTTP(headRec, headReq)
	assertStealth404Headers(t, headRec, "HEAD /")
	if headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /: expected empty body, got %d bytes", headRec.Body.Len())
	}

	// Allowed admin SPA routes still serve index.html with __APP_CONFIG__
	for _, path := range []string{
		"/admin",
		"/admin/login",
		"/admin/dashboard/default",
		"/login",
		"/dashboard/default",
		"/subscription/nodes",
		"/script",
		"/accesskey",
		"/settings",
		"/system/settings",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d, want 200", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `window.__APP_CONFIG__={basePath:""}`) {
			t.Fatalf("GET %s: missing __APP_CONFIG__ injection", path)
		}
	}

	// Static files needed by SPA remain accessible
	for _, tc := range []struct {
		path       string
		wantSubstr string
	}{
		{path: "/assets/index.js", wantSubstr: `console.log("app")`},
		{path: "/images/favicon.ico", wantSubstr: ""},
		{path: "/sw.js", wantSubstr: "install"},
		{path: "/manifest.webmanifest", wantSubstr: `"start_url":"/admin"`},
		{path: "/robots.txt", wantSubstr: "Disallow: /"},
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d, want 200", tc.path, rec.Code)
		}
		if tc.wantSubstr != "" && !strings.Contains(rec.Body.String(), tc.wantSubstr) {
			t.Fatalf("GET %s: body=%q does not contain %q", tc.path, rec.Body.String(), tc.wantSubstr)
		}
	}

	// API and subscription 404s remain JSON 404
	for _, tc := range []struct {
		path     string
		wantJSON string
	}{
		{path: "/api/v1/does-not-exist", wantJSON: "API route not found"},
		{path: "/c/invalid", wantJSON: "Subscription not found"},
		{path: "/d/invalid", wantJSON: "Subscription not found"},
		{path: "/paraspace/invalid", wantJSON: "Subscription not found"},
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: status=%d, want 404", tc.path, rec.Code)
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("GET %s: Content-Type=%q, want application/json", tc.path, rec.Header().Get("Content-Type"))
		}
		if !strings.Contains(rec.Body.String(), tc.wantJSON) {
			t.Fatalf("GET %s: body=%q, want %q", tc.path, rec.Body.String(), tc.wantJSON)
		}
	}
}

func TestStealth404CustomWebBasePathRoutes(t *testing.T) {
	r := newStealthTestEngine(testEmbeddedStaticFS(), "/panel")

	// Root and paths outside /panel return Stealth 404
	for _, path := range []string{
		"/",
		"/index.html",
		"/portal",
		"/admin/login",
		"/login",
		"/panel2",
		"/panel/index.html",
		"/panel/portal",
		"/panel/random-probe",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		assertStealth404Headers(t, rec, "custom basePath GET "+path)
		assertStealth404Body(t, rec.Body.String(), "custom basePath GET "+path)
	}

	// HEAD / returns empty 404
	headReq := httptest.NewRequestWithContext(context.Background(), http.MethodHead, "/", nil)
	headRec := httptest.NewRecorder()
	r.ServeHTTP(headRec, headReq)
	assertStealth404Headers(t, headRec, "custom basePath HEAD /")
	if headRec.Body.Len() != 0 {
		t.Fatalf("custom basePath HEAD /: expected empty body, got %d bytes", headRec.Body.Len())
	}

	// Custom basePath entry and admin subpaths serve SPA with basePath="/panel"
	for _, path := range []string{
		"/panel",
		"/panel/",
		"/panel/admin",
		"/panel/admin/login",
		"/panel/admin/dashboard/default",
		"/panel/login",
		"/panel/dashboard/default",
		"/panel/settings",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("custom basePath GET %s: status=%d, want 200", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `window.__APP_CONFIG__={basePath:"/panel"}`) {
			t.Fatalf("custom basePath GET %s: missing basePath config injection, body=%s", path, rec.Body.String())
		}
	}

	// Root PWA manifest still serves with rewritten start_url under custom basePath
	manifestReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/manifest.webmanifest", nil)
	manifestRec := httptest.NewRecorder()
	r.ServeHTTP(manifestRec, manifestReq)
	if manifestRec.Code != http.StatusOK || !strings.Contains(manifestRec.Body.String(), `"start_url":"/panel/admin"`) {
		t.Fatalf("custom basePath GET /manifest.webmanifest: status=%d body=%q", manifestRec.Code, manifestRec.Body.String())
	}
}

func TestStealth404InjectBasePathToManifest(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		basePath string
		want     string
	}{
		{
			name:     "empty basePath keeps admin start_url",
			manifest: `{"name":"App","start_url":"/admin"}`,
			basePath: "",
			want:     `{"name":"App","start_url":"/admin"}`,
		},
		{
			name:     "custom basePath rewrites compact admin start_url",
			manifest: `{"name":"App","start_url":"/admin"}`,
			basePath: "/panel",
			want:     `{"name":"App","start_url":"/panel/admin"}`,
		},
		{
			name:     "custom basePath rewrites spaced admin start_url",
			manifest: `{"name":"App","start_url": "/admin"}`,
			basePath: "/panel",
			want:     `{"name":"App","start_url":"/panel/admin"}`,
		},
		{
			name:     "custom basePath preserves root start_url fallback",
			manifest: `{"name":"App","start_url":"/"}`,
			basePath: "/panel",
			want:     `{"name":"App","start_url":"/panel/"}`,
		},
		{
			name:     "custom basePath preserves spaced root start_url fallback",
			manifest: `{"name":"App","start_url": "/"}`,
			basePath: "/panel",
			want:     `{"name":"App","start_url":"/panel/"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := injectBasePathToManifest(tc.manifest, tc.basePath); got != tc.want {
				t.Fatalf("injectBasePathToManifest(%q, %q) = %q, want %q", tc.manifest, tc.basePath, got, tc.want)
			}
		})
	}
}

func TestStealth404DevFallbackBlocksNonAdminPaths(t *testing.T) {
	r := newStealthTestEngine(nil, "")

	for _, path := range []string{"/", "/index.html", "/portal", "/random-probe"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		assertStealth404Headers(t, rec, "dev GET "+path)
		assertStealth404Body(t, rec.Body.String(), "dev GET "+path)
	}
}

func TestStealth404IsAllowedAdminSPAPath(t *testing.T) {
	cases := []struct {
		name        string
		reqPath     string
		webBasePath string
		want        bool
	}{
		// Default webBasePath == ""
		{name: "root blocked", reqPath: "/", webBasePath: "", want: false},
		{name: "index.html blocked", reqPath: "/index.html", webBasePath: "", want: false},
		{name: "portal blocked", reqPath: "/portal", webBasePath: "", want: false},
		{name: "wp-admin blocked", reqPath: "/wp-admin", webBasePath: "", want: false},
		{name: "random blocked", reqPath: "/foo", webBasePath: "", want: false},
		{name: "administer blocked", reqPath: "/administer", webBasePath: "", want: false},
		{name: "login2 blocked", reqPath: "/login2", webBasePath: "", want: false},
		{name: "login-hack blocked", reqPath: "/login-hack", webBasePath: "", want: false},
		{name: "login subpath blocked", reqPath: "/login/extra", webBasePath: "", want: false},
		{name: "dashboard2 blocked", reqPath: "/dashboard2", webBasePath: "", want: false},
		{name: "subscriptions blocked", reqPath: "/subscriptions", webBasePath: "", want: false},
		{name: "scripts blocked", reqPath: "/scripts", webBasePath: "", want: false},
		{name: "accesskeys blocked", reqPath: "/accesskeys", webBasePath: "", want: false},
		{name: "settings2 blocked", reqPath: "/settings2", webBasePath: "", want: false},
		{name: "system2 blocked", reqPath: "/system2", webBasePath: "", want: false},
		{name: "traversal blocked", reqPath: "/admin/../portal", webBasePath: "", want: false},
		{name: "traversal to root blocked", reqPath: "/admin/..", webBasePath: "", want: false},
		{name: "empty path blocked", reqPath: "", webBasePath: "", want: false},
		{name: "bare slash basePath still blocks root", reqPath: "/", webBasePath: "/", want: false},

		// Allowed default routes
		{name: "admin exact", reqPath: "/admin", webBasePath: "", want: true},
		{name: "admin trailing slash", reqPath: "/admin/", webBasePath: "", want: true},
		{name: "admin login", reqPath: "/admin/login", webBasePath: "", want: true},
		{name: "admin dashboard default", reqPath: "/admin/dashboard/default", webBasePath: "", want: true},
		{name: "admin distribution", reqPath: "/admin/distribution", webBasePath: "", want: true},
		{name: "legacy login", reqPath: "/login", webBasePath: "", want: true},
		{name: "legacy dashboard", reqPath: "/dashboard", webBasePath: "", want: true},
		{name: "legacy dashboard default", reqPath: "/dashboard/default", webBasePath: "", want: true},
		{name: "legacy subscription nodes", reqPath: "/subscription/nodes", webBasePath: "", want: true},
		{name: "legacy script", reqPath: "/script", webBasePath: "", want: true},
		{name: "legacy accesskey", reqPath: "/accesskey", webBasePath: "", want: true},
		{name: "legacy settings", reqPath: "/settings", webBasePath: "", want: true},
		{name: "legacy system settings", reqPath: "/system/settings", webBasePath: "", want: true},

		// Custom webBasePath == "/panel"
		{name: "panel root blocked", reqPath: "/", webBasePath: "/panel", want: false},
		{name: "panel bare admin blocked", reqPath: "/admin/login", webBasePath: "/panel", want: false},
		{name: "panel bare login blocked", reqPath: "/login", webBasePath: "/panel", want: false},
		{name: "panel prefix mismatch blocked", reqPath: "/panel2", webBasePath: "/panel", want: false},
		{name: "panel index.html blocked", reqPath: "/panel/index.html", webBasePath: "/panel", want: false},
		{name: "panel portal blocked", reqPath: "/panel/portal", webBasePath: "/panel", want: false},
		{name: "panel random blocked", reqPath: "/panel/foo", webBasePath: "/panel", want: false},
		{name: "panel administer blocked", reqPath: "/panel/administer", webBasePath: "/panel", want: false},
		{name: "panel traversal blocked", reqPath: "/panel/../admin", webBasePath: "/panel", want: false},
		{name: "panel exact", reqPath: "/panel", webBasePath: "/panel", want: true},
		{name: "panel trailing slash", reqPath: "/panel/", webBasePath: "/panel", want: true},
		{name: "panel admin", reqPath: "/panel/admin", webBasePath: "/panel", want: true},
		{name: "panel admin login", reqPath: "/panel/admin/login", webBasePath: "/panel", want: true},
		{name: "panel admin dashboard", reqPath: "/panel/admin/dashboard/default", webBasePath: "/panel", want: true},
		{name: "panel legacy login", reqPath: "/panel/login", webBasePath: "/panel", want: true},
		{name: "panel legacy dashboard", reqPath: "/panel/dashboard/default", webBasePath: "/panel", want: true},
		{name: "panel legacy settings", reqPath: "/panel/settings", webBasePath: "/panel", want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAllowedAdminSPAPath(tc.reqPath, tc.webBasePath); got != tc.want {
				t.Fatalf("isAllowedAdminSPAPath(%q, %q) = %v, want %v", tc.reqPath, tc.webBasePath, got, tc.want)
			}
		})
	}
}
