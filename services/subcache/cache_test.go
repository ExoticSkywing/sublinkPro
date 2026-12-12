package subcache

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sublink/cache"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func gunzipBytes(t *testing.T, gz []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatalf("gzip.NewReader failed: %v", err)
	}
	defer func() { _ = r.Close() }()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("gzip read failed: %v", err)
	}
	return out
}

func TestSubcacheHitMissAndVersionInvalidation(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)

	key := Key{
		Namespace:   "normal",
		SubID:       7,
		ClientType:  "clash",
		TemplateSig: "clash.yaml:100:200",
		Extra:       "readable=1",
	}

	var renders atomic.Int32
	renderFn := func(ctx context.Context) (RenderResult, error) {
		n := renders.Add(1)
		return RenderResult{
			ContentType: "text/yaml; charset=utf-8",
			Body:        []byte(fmt.Sprintf("proxies:\n  - name: node-%d\n", n)),
		}, nil
	}

	e1, hit1, err := GetOrRender(context.Background(), key, renderFn)
	if err != nil {
		t.Fatalf("first GetOrRender failed: %v", err)
	}
	if hit1 || renders.Load() != 1 {
		t.Fatalf("first call expected miss & 1 render, got hit=%v renders=%d", hit1, renders.Load())
	}
	if len(e1.GzipBody) == 0 {
		t.Fatalf("expected pre-compressed GzipBody")
	}
	if !bytes.Equal(gunzipBytes(t, e1.GzipBody), e1.RawBody) {
		t.Fatalf("gunzip(GzipBody) != RawBody")
	}

	// Second call hits cache
	e2, hit2, err := GetOrRender(context.Background(), key, renderFn)
	if err != nil {
		t.Fatalf("second GetOrRender failed: %v", err)
	}
	if !hit2 || renders.Load() != 1 {
		t.Fatalf("second call expected hit & 1 render, got hit=%v renders=%d", hit2, renders.Load())
	}
	if !bytes.Equal(e2.RawBody, e1.RawBody) {
		t.Fatalf("cached body mismatch")
	}

	// Different namespace (decoy:1) is isolated
	decoyKey := key
	decoyKey.Namespace = "decoy:1"
	eDecoy, hitDecoy, err := GetOrRender(context.Background(), decoyKey, renderFn)
	if err != nil || hitDecoy || renders.Load() != 2 {
		t.Fatalf("decoy namespace should miss independently: hit=%v renders=%d err=%v", hitDecoy, renders.Load(), err)
	}
	if bytes.Equal(eDecoy.RawBody, e1.RawBody) {
		t.Fatalf("expected distinct decoy rendered content")
	}

	// Global renderVersion bump invalidates immediately and purges old entries
	cache.BumpSubscriptionRenderVersion()
	e3, hit3, err := GetOrRender(context.Background(), key, renderFn)
	if err != nil || hit3 || renders.Load() != 3 {
		t.Fatalf("expected miss after renderVersion bump: hit=%v renders=%d err=%v", hit3, renders.Load(), err)
	}
	if !strings.Contains(string(e3.RawBody), "node-3") {
		t.Fatalf("expected fresh render node-3, got %q", string(e3.RawBody))
	}
	if st := Stats(); st.Entries != 1 {
		t.Fatalf("expected stale previous-version entries purged, got %d entries", st.Entries)
	}

	// Explicit Invalidate clears immediately
	Invalidate()
	if st := Stats(); st.Entries != 0 {
		t.Fatalf("expected 0 entries after Invalidate, got %d", st.Entries)
	}
}

func TestSubcacheTTLExpirationAndLRUBound(t *testing.T) {
	c := New(3, 30*time.Second)
	now := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	c.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	var renders atomic.Int32
	render := func(label string) RenderFunc {
		return func(ctx context.Context) (RenderResult, error) {
			renders.Add(1)
			return RenderResult{Body: []byte(label)}, nil
		}
	}

	k1 := Key{SubID: 1, ClientType: "clash"}
	k2 := Key{SubID: 2, ClientType: "clash"}
	k3 := Key{SubID: 3, ClientType: "clash"}
	k4 := Key{SubID: 4, ClientType: "clash"}

	_, _, _ = c.GetOrRender(context.Background(), k1, render("1"))
	_, _, _ = c.GetOrRender(context.Background(), k2, render("2"))
	_, _, _ = c.GetOrRender(context.Background(), k3, render("3"))

	// Touch k1 so k2 becomes least-recently-used
	if _, hit, err := c.GetOrRender(context.Background(), k1, render("1")); err != nil || !hit {
		t.Fatalf("expected k1 hit, got hit=%v err=%v", hit, err)
	}

	// Insert k4 -> evicts k2, keeps k1/k3/k4
	_, _, _ = c.GetOrRender(context.Background(), k4, render("4"))
	if c.Len() != 3 {
		t.Fatalf("cache len = %d, want 3", c.Len())
	}
	if _, hit, _ := c.GetOrRender(context.Background(), k1, render("1")); !hit {
		t.Fatalf("expected hot k1 to remain cached")
	}
	if _, hit, _ := c.GetOrRender(context.Background(), k2, render("2")); hit {
		t.Fatalf("expected LRU k2 to have been evicted")
	}

	// Advance clock past TTL -> expires k1
	mu.Lock()
	now = now.Add(31 * time.Second)
	mu.Unlock()
	if _, hit, _ := c.GetOrRender(context.Background(), k1, render("1-expired")); hit {
		t.Fatalf("expected TTL expiration miss for k1")
	}
}

func TestSubcacheSingleflightCoalescingAndVersionRace(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)

	key := Key{Namespace: "normal", SubID: 99, ClientType: "clash"}
	var renders atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	const workers = 32
	var wg sync.WaitGroup
	results := make([][]byte, workers)
	errs := make([]error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			entry, _, err := GetOrRender(context.Background(), key, func(ctx context.Context) (RenderResult, error) {
				if renders.Add(1) == 1 {
					close(started)
					<-release
				}
				return RenderResult{
					ContentType: "text/yaml; charset=utf-8",
					Body:        []byte("shared-yaml-payload"),
				}, nil
			})
			errs[idx] = err
			if entry != nil {
				results[idx] = entry.RawBody
			}
		}(i)
	}

	<-started
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := renders.Load(); got != 1 {
		t.Fatalf("singleflight executed render %d times, want exactly 1", got)
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d error: %v", i, errs[i])
		}
		if string(results[i]) != "shared-yaml-payload" {
			t.Fatalf("worker %d body = %q", i, string(results[i]))
		}
	}

	// Errors are never cached
	errKey := Key{Namespace: "normal", SubID: 100, ClientType: "clash"}
	boom := errors.New("render boom")
	var errAttempts atomic.Int32
	for i := 0; i < 2; i++ {
		_, _, err := GetOrRender(context.Background(), errKey, func(ctx context.Context) (RenderResult, error) {
			errAttempts.Add(1)
			return RenderResult{}, boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("expected boom error, got %v", err)
		}
	}
	if errAttempts.Load() != 2 {
		t.Fatalf("errors must not be cached; attempts = %d, want 2", errAttempts.Load())
	}

	// In-flight render whose version became stale must not poison cache for new version
	raceKey := Key{Namespace: "normal", SubID: 101, ClientType: "clash"}
	staleEntry, _, err := GetOrRender(context.Background(), raceKey, func(ctx context.Context) (RenderResult, error) {
		cache.BumpSubscriptionRenderVersion()
		return RenderResult{Body: []byte("stale-body")}, nil
	})
	if err != nil || string(staleEntry.RawBody) != "stale-body" {
		t.Fatalf("expected stale-body returned to in-flight caller, got (%v, %v)", staleEntry, err)
	}
	freshEntry, hit, err := GetOrRender(context.Background(), raceKey, func(ctx context.Context) (RenderResult, error) {
		return RenderResult{Body: []byte("fresh-body")}, nil
	})
	if err != nil || hit || string(freshEntry.RawBody) != "fresh-body" {
		t.Fatalf("stale render poisoned cache: hit=%v body=%q err=%v", hit, string(freshEntry.RawBody), err)
	}
}

func TestWriteBytesGzipNegotiationAndMethods(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)

	payload := strings.Repeat("proxies:\n  - name: 🇭🇰 HK-01\n    type: ss\n", 40)
	entry, _, err := GetOrRender(context.Background(), Key{SubID: 5, ClientType: "clash"}, func(ctx context.Context) (RenderResult, error) {
		return RenderResult{
			ContentType: "text/yaml; charset=utf-8",
			Body:        []byte(payload),
		}, nil
	})
	if err != nil {
		t.Fatalf("GetOrRender failed: %v", err)
	}

	t.Run("GET with Accept-Encoding gzip sends precompressed gzip body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/c/test", nil)
		req.Header.Set("Accept-Encoding", "br, gzip, deflate")
		rec := httptest.NewRecorder()

		if _, err := WriteBytes(rec, req, entry); err != nil {
			t.Fatalf("WriteBytes failed: %v", err)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("Content-Encoding = %q, want gzip", got)
		}
		if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
			t.Fatalf("Vary = %q, want Accept-Encoding", got)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/yaml; charset=utf-8" {
			t.Fatalf("Content-Type = %q", got)
		}
		if !bytes.Equal(rec.Body.Bytes(), entry.GzipBody) {
			t.Fatalf("response bytes did not reuse pre-compressed GzipBody")
		}
		if decoded := string(gunzipBytes(t, rec.Body.Bytes())); decoded != payload {
			t.Fatalf("gunzipped response mismatch")
		}
	})

	t.Run("GET with gzip;q=0 sends plain body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/c/test", nil)
		req.Header.Set("Accept-Encoding", "gzip;q=0, identity")
		rec := httptest.NewRecorder()

		if _, err := WriteBytes(rec, req, entry); err != nil {
			t.Fatalf("WriteBytes failed: %v", err)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want empty", got)
		}
		if rec.Body.String() != payload {
			t.Fatalf("plain body mismatch")
		}
	})

	t.Run("GET without Accept-Encoding sends plain body with Vary", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/c/test", nil)
		rec := httptest.NewRecorder()

		if _, err := WriteBytes(rec, req, entry); err != nil {
			t.Fatalf("WriteBytes failed: %v", err)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want empty", got)
		}
		if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
			t.Fatalf("Vary = %q, want Accept-Encoding", got)
		}
		if rec.Body.String() != payload {
			t.Fatalf("plain body mismatch")
		}
	})

	t.Run("HEAD with Accept-Encoding gzip does not set Content-Encoding or write body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodHead, "/c/test", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()

		n, err := WriteBytes(rec, req, entry)
		if err != nil {
			t.Fatalf("WriteBytes HEAD failed: %v", err)
		}
		if n != 0 || rec.Body.Len() != 0 {
			t.Fatalf("HEAD wrote %d bytes (len=%d), want 0", n, rec.Body.Len())
		}
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("HEAD Content-Encoding = %q, want empty", got)
		}
	})

	t.Run("POST with Accept-Encoding gzip writes uncompressed body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/c/test", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()

		if _, err := WriteBytes(rec, req, entry); err != nil {
			t.Fatalf("WriteBytes POST failed: %v", err)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("POST Content-Encoding = %q, want empty", got)
		}
		if rec.Body.String() != payload {
			t.Fatalf("POST body mismatch")
		}
	})
}

func TestTemplateFileSig(t *testing.T) {
	if got := TemplateFileSig("https://example.com/base.yaml"); got != "url:https://example.com/base.yaml" {
		t.Fatalf("remote TemplateFileSig = %q", got)
	}
	if got := TemplateFileSig(""); got != "" {
		t.Fatalf("empty TemplateFileSig = %q", got)
	}

	dir, err := os.MkdirTemp(".", "subcache-sig-*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	path := filepath.Join(dir, "clash.yaml")
	if err := os.WriteFile(path, []byte("port: 7890\n"), 0o600); err != nil {
		t.Fatalf("write temp template: %v", err)
	}
	sig1 := TemplateFileSig(path)
	if !strings.HasPrefix(sig1, path+":") || strings.HasSuffix(sig1, ":missing") {
		t.Fatalf("unexpected sig1: %q", sig1)
	}

	if err := os.WriteFile(path, []byte("port: 7890\nmixed-port: 7891\n"), 0o600); err != nil {
		t.Fatalf("rewrite temp template: %v", err)
	}
	sig2 := TemplateFileSig(path)
	if sig2 == sig1 {
		t.Fatalf("expected TemplateFileSig to change after file modification: sig1=%q sig2=%q", sig1, sig2)
	}
}
