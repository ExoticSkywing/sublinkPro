package probe

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sublink/constants"
	"sublink/models"
	"sublink/services/mihomo"
	"sync/atomic"
	"testing"
	"time"

	mihomoUtils "github.com/metacubex/mihomo/common/utils"
	"github.com/metacubex/mihomo/constant"
)

func generateTestToken(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("generate test token: %v", err)
	}
	return hex.EncodeToString(buf)
}

func newLoopbackHTTPServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen 127.0.0.1: %v", err)
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func TestProbeRunnerAuthAndFailoverAndBatch(t *testing.T) {
	token := generateTestToken(t)

	runner, err := NewRunner(ServerConfig{
		Token:          token,
		Region:         "CN-Wuhan",
		MaxConcurrency: 8,
		ProbeFunc: func(_ context.Context, _ BatchProbeRequest, item ProbeNodeInput) ProbeNodeResult {
			return ProbeNodeResult{
				NodeID:      item.NodeID,
				DelayStatus: constants.StatusSuccess,
				DelayMs:     36,
				SpeedStatus: constants.StatusUntested,
				LandingIP:   "1.1.1.1",
				Quality: &mihomo.QualityCheckResult{
					IsBroadcast:   false,
					IsResidential: true,
					FraudScore:    5,
					Status:        models.QualityStatusSuccess,
					Family:        models.QualityFamilyIPv4,
					IP:            "1.1.1.1",
				},
			}
		},
	})
	if err != nil {
		t.Fatalf("NewRunner error: %v", err)
	}

	healthySrv := newLoopbackHTTPServer(t, runner.Handler())

	// 1. 错误密钥必须被拒绝并触发 ErrNoHealthyProbe
	badClient, err := NewClient(ClientConfig{
		ProbeURLs:     []string{healthySrv.URL},
		Token:         token + "-wrong",
		HealthTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient bad token error: %v", err)
	}
	if _, err := badClient.SelectHealthyProbe(context.Background()); !errors.Is(err, ErrNoHealthyProbe) {
		t.Fatalf("expected ErrNoHealthyProbe on wrong token, got: %v", err)
	}

	// 2. 主探针不可达时自动故障转移到备用健康探针
	failoverClient, err := NewClient(ClientConfig{
		ProbeURLs:        []string{"http://127.0.0.1:1, " + healthySrv.URL},
		Token:            token,
		HealthTimeout:    1 * time.Second,
		HealthRetryDelay: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient failover error: %v", err)
	}
	healthRes, err := failoverClient.SelectHealthyProbe(context.Background())
	if err != nil {
		t.Fatalf("SelectHealthyProbe failover failed: %v", err)
	}
	if healthRes.Health.Region != "CN-Wuhan" {
		t.Fatalf("region = %q, want CN-Wuhan", healthRes.Health.Region)
	}

	// 3. 批量探测往返验证
	batchResp, err := failoverClient.ProbeBatch(context.Background(), healthRes.TargetURL, BatchProbeRequest{
		Mode:           "tcp",
		TimeoutSeconds: 5,
		DetectCountry:  true,
		DetectQuality:  true,
		Nodes: []ProbeNodeInput{
			{NodeID: 101, Name: "专线A", Link: "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8388"},
			{NodeID: 102, Name: "专线B", Link: "ss://YWVzLTI1Ni1nY206cGFzcw@127.0.0.1:8389", ClashExtra: `{"udp":true}`},
		},
	})
	if err != nil {
		t.Fatalf("ProbeBatch error: %v", err)
	}
	if len(batchResp.Results) != 2 {
		t.Fatalf("results len = %d, want 2", len(batchResp.Results))
	}
	if batchResp.Results[0].DelayMs != 36 || batchResp.Results[0].Quality == nil || !batchResp.Results[0].Quality.IsResidential {
		t.Fatalf("unexpected probe result: %+v", batchResp.Results[0])
	}
}

func TestProbeClientSOCKS5TunnelProxy(t *testing.T) {
	token := generateTestToken(t)
	runner, err := NewRunner(ServerConfig{
		Token:  token,
		Region: "CN-Tailnet",
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	probeSrv := newLoopbackHTTPServer(t, runner.Handler())

	// 启动仅监听 127.0.0.1 的最小 SOCKS5 转发器模拟 tailscale-probe
	socksLn, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5: %v", err)
	}
	t.Cleanup(func() { _ = socksLn.Close() })

	go func() {
		for {
			conn, acceptErr := socksLn.Accept()
			if acceptErr != nil {
				return
			}
			go handleMinimalSOCKS5(conn)
		}
	}()

	client, err := NewClient(ClientConfig{
		ProbeURLs:     []string{probeSrv.URL},
		Token:         token,
		ProxyURL:      "socks5://" + socksLn.Addr().String(),
		HealthTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient with socks5: %v", err)
	}

	res, err := client.SelectHealthyProbe(context.Background())
	if err != nil {
		t.Fatalf("SelectHealthyProbe over socks5 failed: %v", err)
	}
	if res.Health.Region != "CN-Tailnet" {
		t.Fatalf("region = %q, want CN-Tailnet", res.Health.Region)
	}
}

func handleMinimalSOCKS5(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	head := make([]byte, 2)
	if _, err := io.ReadFull(conn, head); err != nil {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	reqHead := make([]byte, 4)
	if _, err := io.ReadFull(conn, reqHead); err != nil || reqHead[1] != 0x01 {
		return
	}
	var host string
	switch reqHead[3] {
	case 0x01:
		ip := make([]byte, 4)
		if _, err := io.ReadFull(conn, ip); err != nil {
			return
		}
		host = net.IP(ip).String()
	case 0x03:
		l := make([]byte, 1)
		if _, err := io.ReadFull(conn, l); err != nil {
			return
		}
		d := make([]byte, int(l[0]))
		if _, err := io.ReadFull(conn, d); err != nil {
			return
		}
		host = string(d)
	default:
		return
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(conn, portBuf); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf)

	upstream, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(context.Background(), "tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer func() { _ = upstream.Close() }()

	if _, err := conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(upstream, conn)
		close(done)
	}()
	_, _ = io.Copy(conn, upstream)
	<-done
}

func TestMihomoAdapterPreservesClashExtra(t *testing.T) {
	// 验证带 ClashExtra JSON 扩展的节点链接能成功构造 Mihomo 适配器
	link := "vmess://eyJhZGQiOiIxMjcuMC4wLjEiLCJwb3J0IjoiNDQzIiwiaWQiOiI1NTBlODQwMC1lMjliLTQxZDQtYTcxNi00NDY2NTU0NDAwMDAiLCJhaWQiOiIwIiwibmV0Ijoid3MiLCJwcyI6InRlc3Qtdm1lc3MiLCJ0bHMiOiJ0bHMifQ=="
	extra := `{"servername":"cdn.example.com","skip-cert-verify":true}`
	adapterInstance, err := mihomo.GetMihomoAdapterWithExtra(link, extra)
	if err != nil {
		t.Fatalf("GetMihomoAdapterWithExtra failed: %v", err)
	}
	if adapterInstance == nil {
		t.Fatal("expected non-nil proxy adapter")
	}
	_ = adapterInstance.Close()
}

type stubCloseTrackingProxy struct {
	constant.Proxy
	delay  uint16
	err    error
	closed atomic.Int32
}

func (p *stubCloseTrackingProxy) URLTest(_ context.Context, _ string, _ mihomoUtils.IntRanges[uint16]) (uint16, error) {
	return p.delay, p.err
}

func (p *stubCloseTrackingProxy) Close() error {
	p.closed.Add(1)
	return nil
}

func TestProbeSingleNodeClosesProxyAdapter(t *testing.T) {
	origFactory := getProbeProxyAdapter
	t.Cleanup(func() {
		getProbeProxyAdapter = origFactory
	})

	cases := []struct {
		name       string
		delay      uint16
		err        error
		wantStatus string
		wantDelay  int
	}{
		{name: "success", delay: 28, wantStatus: constants.StatusSuccess, wantDelay: 28},
		{name: "timeout", err: errors.New("i/o timeout"), wantStatus: constants.StatusTimeout, wantDelay: -1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubCloseTrackingProxy{delay: tc.delay, err: tc.err}
			getProbeProxyAdapter = func(_, _, _, _, _ string) (constant.Proxy, error) {
				return stub, nil
			}

			res := ProbeSingleNode(context.Background(), BatchProbeRequest{
				Mode:           "tcp",
				TimeoutSeconds: 2,
			}, ProbeNodeInput{NodeID: 7, Link: "ss://dummy@127.0.0.1:8388"})

			if res.DelayStatus != tc.wantStatus || res.DelayMs != tc.wantDelay {
				t.Fatalf("got status=%s delay=%d, want status=%s delay=%d", res.DelayStatus, res.DelayMs, tc.wantStatus, tc.wantDelay)
			}
			if got := stub.closed.Load(); got != 1 {
				t.Fatalf("expected proxyAdapter.Close() called once, got %d", got)
			}
		})
	}
}

func TestProbeClientHealthColdStartRetryAndFastFail(t *testing.T) {
	token := generateTestToken(t)

	defaultClient, err := NewClient(ClientConfig{
		ProbeURLs: []string{"http://127.0.0.1:18080"},
		Token:     token,
	})
	if err != nil {
		t.Fatalf("NewClient default: %v", err)
	}
	if defaultClient.healthTimeout != 4*time.Second || defaultClient.healthMaxAttempts != 3 || defaultClient.healthRetryDelay != 1500*time.Millisecond {
		t.Fatalf("unexpected defaults: timeout=%v attempts=%d delay=%v", defaultClient.healthTimeout, defaultClient.healthMaxAttempts, defaultClient.healthRetryDelay)
	}

	okJSON := `{"status":"ok","region":"CN-Wakeup","maxConcurrency":16}`

	t.Run("recovers on attempt 2 after HTTP 502", func(t *testing.T) {
		var attempts atomic.Int32
		srv := newLoopbackHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := attempts.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, okJSON)
		}))
		c, err := NewClient(ClientConfig{
			ProbeURLs:        []string{srv.URL},
			Token:            token,
			HealthTimeout:    200 * time.Millisecond,
			HealthRetryDelay: 5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res, err := c.SelectHealthyProbe(context.Background())
		if err != nil {
			t.Fatalf("expected recovery on attempt 2, got err=%v", err)
		}
		if res.Health.Region != "CN-Wakeup" || attempts.Load() != 2 {
			t.Fatalf("res=%+v attempts=%d, want CN-Wakeup and 2", res, attempts.Load())
		}
	})

	t.Run("recovers on attempt 3 after timeout and HTTP 503", func(t *testing.T) {
		var attempts atomic.Int32
		srv := newLoopbackHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch attempts.Add(1) {
			case 1:
				select {
				case <-time.After(300 * time.Millisecond):
				case <-r.Context().Done():
				}
				return
			case 2:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, okJSON)
			}
		}))
		c, err := NewClient(ClientConfig{
			ProbeURLs:         []string{srv.URL},
			Token:             token,
			HealthTimeout:     40 * time.Millisecond,
			HealthMaxAttempts: 3,
			HealthRetryDelay:  5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res, err := c.CheckHealth(context.Background(), srv.URL)
		if err != nil {
			t.Fatalf("expected recovery on attempt 3, got err=%v", err)
		}
		if res.Health.Region != "CN-Wakeup" || attempts.Load() != 3 {
			t.Fatalf("res=%+v attempts=%d, want CN-Wakeup and 3", res, attempts.Load())
		}
	})

	t.Run("exhausts all attempts on persistent 502", func(t *testing.T) {
		var attempts atomic.Int32
		srv := newLoopbackHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		c, err := NewClient(ClientConfig{
			ProbeURLs:         []string{srv.URL},
			Token:             token,
			HealthTimeout:     200 * time.Millisecond,
			HealthMaxAttempts: 3,
			HealthRetryDelay:  5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if _, err := c.CheckHealth(context.Background(), srv.URL); err == nil {
			t.Fatal("expected error after exhausting retries")
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts=%d, want 3", attempts.Load())
		}
	})

	t.Run("does not retry HTTP 401 or 403", func(t *testing.T) {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			var attempts atomic.Int32
			srv := newLoopbackHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.WriteHeader(status)
			}))
			c, err := NewClient(ClientConfig{
				ProbeURLs:         []string{srv.URL},
				Token:             token,
				HealthTimeout:     200 * time.Millisecond,
				HealthMaxAttempts: 3,
				HealthRetryDelay:  2 * time.Second,
			})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			start := time.Now()
			_, err = c.CheckHealth(context.Background(), srv.URL)
			elapsed := time.Since(start)
			if err == nil {
				t.Fatalf("status %d: expected error", status)
			}
			if status == http.StatusUnauthorized && !strings.Contains(err.Error(), "探针认证失败 (HTTP 401)") {
				t.Fatalf("unexpected 401 error: %v", err)
			}
			if attempts.Load() != 1 {
				t.Fatalf("status %d: attempts=%d, want 1 (no retry)", status, attempts.Load())
			}
			if elapsed > 500*time.Millisecond {
				t.Fatalf("status %d: expected fast fail without sleeping, elapsed=%v", status, elapsed)
			}
		}
	})

	t.Run("does not retry when parent context is already cancelled", func(t *testing.T) {
		var attempts atomic.Int32
		srv := newLoopbackHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		c, err := NewClient(ClientConfig{
			ProbeURLs:         []string{srv.URL},
			Token:             token,
			HealthTimeout:     200 * time.Millisecond,
			HealthMaxAttempts: 3,
			HealthRetryDelay:  5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.CheckHealth(ctx, srv.URL); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if attempts.Load() != 0 {
			t.Fatalf("attempts=%d, want 0", attempts.Load())
		}
	})

	t.Run("aborts retry delay immediately on parent context cancel", func(t *testing.T) {
		var primaryAttempts, backupAttempts atomic.Int32
		primary := newLoopbackHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryAttempts.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		backup := newLoopbackHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			backupAttempts.Add(1)
			_, _ = io.WriteString(w, okJSON)
		}))
		c, err := NewClient(ClientConfig{
			ProbeURLs:         []string{primary.URL, backup.URL},
			Token:             token,
			HealthTimeout:     200 * time.Millisecond,
			HealthMaxAttempts: 3,
			HealthRetryDelay:  5 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(25 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		_, err = c.SelectHealthyProbe(ctx)
		elapsed := time.Since(start)
		if !errors.Is(err, ErrNoHealthyProbe) || !strings.Contains(err.Error(), "context canceled") {
			t.Fatalf("expected ErrNoHealthyProbe wrapping context canceled, got %v", err)
		}
		if primaryAttempts.Load() != 1 || backupAttempts.Load() != 0 {
			t.Fatalf("primary=%d backup=%d, want 1 and 0", primaryAttempts.Load(), backupAttempts.Load())
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("expected immediate abort on cancel, elapsed=%v", elapsed)
		}
	})
}
