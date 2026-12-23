package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sublink/services/sse"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

var startTestSSEBrokerOnce sync.Once

func TestStreamSSEHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	broker := sse.GetSSEBroker()
	startTestSSEBrokerOnce.Do(func() {
		go broker.Listen()
	})

	router := gin.New()
	router.GET("/api/sse", StreamSSE)

	server := httptest.NewServer(router)
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/sse", nil)
	if err != nil {
		t.Fatalf("create SSE request: %v", err)
	}

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("connect SSE stream: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected status 200, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("expected Content-Type text/event-stream, got %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("expected Cache-Control no-cache, got %q", got)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("expected X-Accel-Buffering no, got %q", got)
	}

	// Verify live event frame flushes immediately and disconnect exits cleanly.
	broker.Broadcast("event: ping\ndata: ok\n\n")

	reader := bufio.NewReader(resp.Body)
	eventLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE event line: %v", err)
	}
	if strings.TrimSpace(eventLine) != "event: ping" {
		t.Fatalf("expected event: ping, got %q", eventLine)
	}

	cancel()
}
