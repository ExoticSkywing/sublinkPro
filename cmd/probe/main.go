package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sublink/services/probe"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/metacubex/mihomo/component/dialer"
)

func main() {
	listenAddr := strings.TrimSpace(os.Getenv("PROBE_LISTEN"))
	if listenAddr == "" {
		listenAddr = "127.0.0.1:18660"
	}

	token := strings.TrimSpace(os.Getenv("PROBE_TOKEN"))
	if token == "" {
		log.Fatal("启动失败: 必须设置环境变量 PROBE_TOKEN")
	}

	region := strings.TrimSpace(os.Getenv("PROBE_REGION"))
	if region == "" {
		region = "CN-Probe"
	}

	maxConc := 32
	if rawConc := strings.TrimSpace(os.Getenv("PROBE_MAX_CONCURRENCY")); rawConc != "" {
		if parsed, err := strconv.Atoi(rawConc); err == nil && parsed > 0 {
			maxConc = parsed
		}
	}

	ifaceName := strings.TrimSpace(os.Getenv("PROBE_INTERFACE"))
	if ifaceName != "" {
		// 绑定物理出站网卡（如 Android Root 环境下的 wlan0），使 TCP/UDP 测速流量直走物理网卡绕过本地 VPN TUN
		dialer.DefaultInterface.Store(ifaceName)
		log.Printf("[sublink-probe] 已启用物理出站网卡硬绑定: %s", ifaceName)
	}

	configureCustomDNS(strings.TrimSpace(os.Getenv("PROBE_DNS")), ifaceName)

	runner, err := probe.NewRunner(probe.ServerConfig{
		Token:          token,
		Region:         region,
		InterfaceName:  ifaceName,
		MaxConcurrency: maxConc,
	})
	if err != nil {
		log.Fatalf("初始化探针服务失败: %v", err)
	}

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           runner.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigCh
		log.Println("[sublink-probe] 收到退出信号，正在平滑关闭...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Printf("[sublink-probe] 启动就绪 listen=%s region=%s maxConcurrency=%d mihomo=%s",
		listenAddr, region, maxConc, probe.MihomoCoreVersion)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("[sublink-probe] 服务异常退出: %v", err)
	}
}

// configureCustomDNS 配置国内本地 DNS 解析器；当运行在无 /etc/resolv.conf 的 Android 原生环境时自动启用国内公共 DNS
func configureCustomDNS(rawServers string, ifaceName string) {
	if rawServers == "" {
		if _, err := os.Stat("/etc/resolv.conf"); errors.Is(err, os.ErrNotExist) {
			rawServers = "223.5.5.5:53,119.29.29.29:53"
			log.Printf("[sublink-probe] 检测到缺少 /etc/resolv.conf，自动启用国内公共 DNS: %s", rawServers)
		} else {
			return
		}
	}

	parts := strings.Split(rawServers, ",")
	servers := make([]string, 0, len(parts))
	for _, part := range parts {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(s); err != nil {
			s = net.JoinHostPort(s, "53")
		}
		servers = append(servers, s)
	}
	if len(servers) == 0 {
		return
	}

	var rrCounter uint64
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			idx := int(atomic.AddUint64(&rrCounter, 1)-1) % len(servers)
			target := servers[idx]
			if ifaceName != "" {
				return dialer.DialContext(ctx, network, target, dialer.WithInterface(ifaceName))
			}
			d := net.Dialer{Timeout: 3 * time.Second}
			return d.DialContext(ctx, network, target)
		},
	}
	log.Printf("[sublink-probe] 已配置自定义本地 DNS 解析器: %v", servers)
}
