package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sublink/models"
	"testing"
	"time"
)

func TestBuildSubscriptionHTTPClientFailClosedOnBrokenProxy(t *testing.T) {
	// 1. Direct download (downloadWithProxy=false) succeeds
	client, label, cleanup, err := BuildSubscriptionHTTPClient(false, "", 5*time.Second, false)
	if err != nil || client == nil || label != "direct" {
		t.Fatalf("expected direct client ok, got client=%v label=%q err=%v", client, label, err)
	}
	cleanup()

	// 2. Broken explicit proxy link MUST fail-closed and NEVER touch target upstream URL directly
	upstreamHit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHit = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxies: []"))
	}))
	defer srv.Close()

	_, _, err = LoadClashConfigFromURLWithReporter(
		context.Background(),
		1,
		srv.URL,
		"strict-cn-airport",
		true,
		"invalid-scheme://bad-proxy",
		"clash-verge/v2.2.3",
		nil,
		nil,
		false,
		false,
	)
	if err == nil || !strings.Contains(err.Error(), "已阻止本机直连") {
		t.Fatalf("expected fail-closed proxy error, got: %v", err)
	}
	if upstreamHit {
		t.Fatalf("CRITICAL: upstream server was hit directly when downloadWithProxy=true failed!")
	}

	// 3. FetchAirportUsageInfo MUST also fail-closed and NEVER hit upstream directly
	_, err = FetchAirportUsageInfo(&models.Airport{
		Name:              "strict-cn-airport",
		URL:               srv.URL,
		FetchUsageInfo:    true,
		DownloadWithProxy: true,
		ProxyLink:         "invalid-scheme://bad-proxy",
	})
	if err == nil || !strings.Contains(err.Error(), "已阻止本机直连") {
		t.Fatalf("expected usage fetch fail-closed proxy error, got: %v", err)
	}
	if upstreamHit {
		t.Fatalf("CRITICAL: usage fetch hit upstream directly when downloadWithProxy=true failed!")
	}
}
