package protocol

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncodeLoonFromClashYAML_ProdHysteria2RoundTrip(t *testing.T) {
	// 复现生产节点 ycy-us-hy2 原生 完整链路：hysteria2:// -> EncodeClash -> EncodeLoonFromClashYAML
	rawLink := "hysteria2://secret-pass@186.241.107.220:443/?sni=www.bing.com&alpn=h3&mport=20000-40000&upmbps=50&downmbps=150&insecure=1#ycy-us-hy2%20%E5%8E%9F%E7%94%9F"

	tplPath := filepath.Join(t.TempDir(), "template.yaml")
	if err := os.WriteFile(tplPath, []byte("port: 7890\nproxies: []\nproxy-groups:\n  - name: Proxy\n    type: select\n    proxies: []\n"), 0o600); err != nil {
		t.Fatalf("write template: %v", err)
	}

	clashYAML, err := EncodeClash([]Urls{{Url: rawLink}}, OutputConfig{Clash: tplPath, Udp: true})
	if err != nil {
		t.Fatalf("EncodeClash failed: %v", err)
	}
	clashText := string(clashYAML)
	// 验证 Mihomo/Clash YAML 同时保留主端口 443 与端口跳跃参数
	assertContains(t, "ClashPort443", clashText, "port: 443")
	assertContains(t, "ClashPorts", clashText, "ports: 20000-40000")
	assertContains(t, "ClashHopInterval", clashText, "hop-interval: 30")
	assertContains(t, "ClashDown", clashText, "down: 150")

	loonOut, err := EncodeLoonFromClashYAML(clashYAML)
	if err != nil {
		t.Fatalf("EncodeLoonFromClashYAML failed: %v", err)
	}

	want := `ycy-us-hy2 原生 = Hysteria2,186.241.107.220,443,"secret-pass",sni=www.bing.com,skip-cert-verify=true,server-ports="20000-40000",hop-interval=30,alpn="h3",udp=true,download-bandwidth=150`
	if loonOut != want {
		t.Fatalf("Loon Hysteria2 line mismatch:\n got: %s\nwant: %s", loonOut, want)
	}
}

func TestEncodeLoonFromClashYAML_Hysteria2EdgeCases(t *testing.T) {
	yamlDoc := `
proxies:
  - name: hy2-ports-only-fallback
    type: hysteria2
    server: 186.241.107.220
    ports: 20000-30000/40000
    hop-interval: 25
    password: pass-only-ports
    udp: true
    skip-cert-verify: true
    down-speed: 150 Mbps
    alpn:
      - h3
    sni: www.bing.com
  - name: hy2-salamander-and-fp
    type: hysteria2
    server: hy2.example.com
    port: 8443
    password: auth-secret
    obfs: salamander
    obfs-password: obfs-pass
    fingerprint: 16dac3717024eb319093d1c95290c14adc850e2814b2208d11c7b7a436923859
    skip-cert-verify: false
    tfo: true
    udp: true
    block-quic: on
    ecn: true
    ip-version: ipv4-prefer
    interface-name: en0
    allow-other-interface: true
    server-dns:
      - 223.5.5.5
      - 119.29.29.29
  - name: hy2-gecko-special-chars
    type: hysteria2
    server: gecko.example.com
    port: 443
    password: pw
    obfs: gecko
    obfs-password: "a\"b"
  - name: hy2-invalid-mport-sanitized
    type: hysteria2
    server: safe.example.com
    port: 443
    ports: "5000-4000"
    hop-interval: 30
    password: pw
    down: 0
  - name: hy2-unsupported-obfs
    type: hysteria2
    server: bad.example.com
    port: 443
    password: pw
    obfs: unknown-obfs
    obfs-password: secret
`

	got, err := EncodeLoonFromClashYAML([]byte(yamlDoc))
	if err != nil {
		t.Fatalf("EncodeLoonFromClashYAML failed: %v", err)
	}
	lines := strings.Split(got, "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 Loon lines (unsupported obfs skipped), got %d:\n%s", len(lines), got)
	}

	// 1. 缺省 port 仅给 ports 时，主端口取首段起始端口 20000，斜杠规范为逗号，down-speed 回退解析为 150
	want0 := `hy2-ports-only-fallback = Hysteria2,186.241.107.220,20000,"pass-only-ports",sni=www.bing.com,skip-cert-verify=true,server-ports="20000-30000,40000",hop-interval=25,alpn="h3",udp=true,download-bandwidth=150`
	if lines[0] != want0 {
		t.Fatalf("line 0 mismatch:\n got: %s\nwant: %s", lines[0], want0)
	}

	// 2. Salamander 混淆 + 证书指纹 + 显式 false skip-cert-verify + tfo/block-quic/ecn/ip-mode/interface/server-dns
	want1 := `hy2-salamander-and-fp = Hysteria2,hy2.example.com,8443,"auth-secret",skip-cert-verify=false,tls-cert-sha256=16dac3717024eb319093d1c95290c14adc850e2814b2208d11c7b7a436923859,salamander-password=obfs-pass,fast-open=true,block-quic=true,udp=true,ecn=true,ip-mode=prefer-v4,interface=en0,allow-other-interface=true,server-dns="223.5.5.5,119.29.29.29"`
	if lines[1] != want1 {
		t.Fatalf("line 1 mismatch:\n got: %s\nwant: %s", lines[1], want1)
	}

	// 3. Gecko 含双引号使用 base64 参数
	assertContains(t, "GeckoBase64", lines[2], `,gecko-password-base64=YSJi`)

	// 4. 非法降序 ports 被丢弃，hop-interval 与 down=0 不输出
	want3 := `hy2-invalid-mport-sanitized = Hysteria2,safe.example.com,443,"pw"`
	if lines[3] != want3 {
		t.Fatalf("line 3 mismatch:\n got: %s\nwant: %s", lines[3], want3)
	}
}

func TestEncodeLoonFromClashYAML_AllSupportedProtocolsAndFiltering(t *testing.T) {
	yamlDoc := `
proxies:
  - name: vless-reality-vision
    type: vless
    server: 198.51.100.10
    port: 443
    uuid: 11111111-2222-3333-4444-555555555555
    network: tcp
    tls: true
    udp: true
    flow: xtls-rprx-vision
    servername: cloud.microsoft
    client-fingerprint: chrome
    reality-opts:
      public-key: test-reality-public-key-placeholder
      short-id: a1b2c3d4e5f6
  - name: vless-reality-mlkem
    type: vless
    server: 198.51.100.20
    port: 443
    uuid: 22222222-2222-3333-4444-555555555555
    network: tcp
    tls: true
    flow: xtls-rprx-vision
    servername: icloud.com
    client-fingerprint: chrome
    reality-opts:
      public-key: pubkey-mlkem
      short-id: 123456
      support-x25519mlkem768: true
  - name: vless-ws-tls
    type: vless
    server: ws.example.com
    port: 443
    uuid: 33333333-2222-3333-4444-555555555555
    network: ws
    tls: true
    servername: cdn.example.com
    skip-cert-verify: true
    ws-opts:
      path: /vless-ws
      headers:
        Host: cdn.example.com
  - name: vless-grpc-tls
    type: vless
    server: grpc.example.com
    port: 443
    uuid: 44444444-2222-3333-4444-555555555555
    network: grpc
    tls: true
    servername: grpc.example.com
    alpn:
      - h2
    grpc-opts:
      grpc-service-name: tun
      grpc-mode: multi
  - name: vless-xhttp
    type: vless
    server: xhttp.example.com
    port: 443
    uuid: 55555555-2222-3333-4444-555555555555
    network: xhttp
    tls: true
    servername: xhttp.example.com
    xhttp-opts:
      path: /xh
      host: xhttp.example.com
      mode: packet-up
      reuse-settings:
        max-concurrency: 8
  - name: vless-ws-httpupgrade-skip
    type: vless
    server: upgrade.example.com
    port: 443
    uuid: 66666666-2222-3333-4444-555555555555
    network: ws
    ws-opts:
      path: /up
      v2ray-http-upgrade: true
  - name: vmess-ws
    type: vmess
    server: vmess.example.com
    port: 16617
    uuid: 88888888-2222-3333-4444-555555555555
    alterId: 0
    cipher: chacha20-poly1305
    network: ws
    udp: true
    ws-opts:
      path: /
      headers:
        Host: ws-host.example.com
  - name: trojan-tcp
    type: trojan
    server: trojan.example.com
    port: 443
    password: tj-pw
    sni: trojan.example.com
    skip-cert-verify: true
    alpn:
      - h2
      - http/1.1
    udp: true
  - name: anytls-node
    type: anytls
    server: anytls.example.com
    port: 50031
    password: any-pw
    sni: admin.blob.core.windows.net
    skip-cert-verify: true
    client-fingerprint: chrome
    alpn:
      - h2
      - http/1.1
    idle-session-timeout: 60
    udp: true
  - name: ss-obfs
    type: ss
    server: ss.example.com
    port: 14202
    cipher: aes-128-gcm
    password: ss-pw
    udp: true
    plugin: obfs
    plugin-opts:
      mode: http
      host: bing.com
  - name: ssr-node
    type: ssr
    server: ssr.example.com
    port: 8388
    cipher: aes-256-cfb
    password: ssr-pw
    protocol: auth_aes128_md5
    protocol-param: pp
    obfs: tls1.2_ticket_auth
    obfs-param: op
  - name: snell-v4
    type: snell
    server: snell.example.com
    port: 44046
    psk: snell-psk
    version: 4
    obfs-opts:
      mode: http
      host: obfs.example.com
    udp: true
  - name: snell-v3-skip
    type: snell
    server: snell.example.com
    port: 44046
    psk: snell-psk
    version: 3
  - name: https-node
    type: http
    server: proxy.example.com
    port: 8443
    username: alice
    password: secret
    tls: true
    sni: proxy.example.com
    skip-cert-verify: true
    tfo: true
  - name: socks5-node
    type: socks5
    server: socks.example.com
    port: 1080
    username: bob
    password: pw
    udp: true
  - name: wg-ipv6
    type: wireguard
    server: 2001:db8::1
    port: 51820
    ip: 172.16.0.2
    ipv6: fd00::2
    private-key: priv-key
    public-key: pub-key
    pre-shared-key: psk-key
    mtu: 1280
    reserved: [1, 2, 3]
    allowed-ips:
      - 0.0.0.0/0
      - ::/0
  - name: mieru-skip
    type: mieru
    server: mieru.example.com
    port: 80
    username: u
    password: p
    transport: TCP
  - name: tuic-skip
    type: tuic
    server: tuic.example.com
    port: 443
    uuid: 77777777-2222-3333-4444-555555555555
    password: pw
  - name: hy1-skip
    type: hysteria
    server: hy1.example.com
    port: 443
    auth-str: pw
  - name: direct-skip
    type: direct
`

	got, err := EncodeLoonFromClashYAML([]byte(yamlDoc))
	if err != nil {
		t.Fatalf("EncodeLoonFromClashYAML failed: %v", err)
	}

	expectedLines := []string{
		`vless-reality-vision = vless,198.51.100.10,443,"11111111-2222-3333-4444-555555555555",transport=tcp,over-tls=true,tls-profile=chrome,flow=xtls-rprx-vision,sni=cloud.microsoft,public-key="test-reality-public-key-placeholder",short-id=a1b2c3d4e5f6,udp=true`,
		`vless-reality-mlkem = vless,198.51.100.20,443,"22222222-2222-3333-4444-555555555555",transport=tcp,over-tls=true,tls-profile=chrome147,flow=xtls-rprx-vision,sni=icloud.com,public-key="pubkey-mlkem",short-id=123456`,
		`vless-ws-tls = vless,ws.example.com,443,"33333333-2222-3333-4444-555555555555",transport=ws,path=/vless-ws,host=cdn.example.com,over-tls=true,skip-cert-verify=true,tls-name=cdn.example.com`,
		`vless-grpc-tls = vless,grpc.example.com,443,"44444444-2222-3333-4444-555555555555",transport=grpc,grpc-service-name=tun,grpc-mode=multi,over-tls=true,alpn="h2",sni=grpc.example.com`,
		`vless-xhttp = vless,xhttp.example.com,443,"55555555-2222-3333-4444-555555555555",transport=xhttp,path=/xh,host=xhttp.example.com,xhttp-mode=packet-up,xhttp-xmux-max-concurrency=8,over-tls=true,sni=xhttp.example.com`,
		`vmess-ws = vmess,vmess.example.com,16617,chacha20-ietf-poly1305,"88888888-2222-3333-4444-555555555555",transport=ws,path=/,host=ws-host.example.com,alterId=0,udp=true`,
		`trojan-tcp = trojan,trojan.example.com,443,"tj-pw",skip-cert-verify=true,alpn="h2,http/1.1",tls-name=trojan.example.com,udp=true`,
		`anytls-node = anytls,anytls.example.com,50031,"any-pw",idle-session-timeout=60,skip-cert-verify=true,tls-profile=chrome,alpn="h2,http/1.1",tls-name=admin.blob.core.windows.net,udp=true`,
		`ss-obfs = shadowsocks,ss.example.com,14202,aes-128-gcm,"ss-pw",obfs-name=http,obfs-host=bing.com,udp=true`,
		`ssr-node = shadowsocksr,ssr.example.com,8388,aes-256-cfb,"ssr-pw",protocol=auth_aes128_md5,protocol-param=pp,obfs=tls1.2_ticket_auth,obfs-param=op`,
		`snell-v4 = snell,snell.example.com,44046,"snell-psk",version=4,obfs=http,obfs-host=obfs.example.com,udp=true`,
		`https-node = https,proxy.example.com,8443,alice,"secret",sni=proxy.example.com,skip-cert-verify=true,tfo=true`,
		`socks5-node = socks5,socks.example.com,1080,bob,"pw",udp=true`,
		`wg-ipv6 = wireguard,interface-ip=172.16.0.2,interface-ipv6=fd00::2,private-key="priv-key",mtu=1280,peers=[{public-key="pub-key",allowed-ips="0.0.0.0/0,::/0",endpoint=[2001:db8::1]:51820,reserved=[1,2,3],preshared-key="psk-key"}]`,
	}

	gotLines := strings.Split(got, "\n")
	if len(gotLines) != len(expectedLines) {
		t.Fatalf("line count mismatch: got %d, want %d\nactual:\n%s", len(gotLines), len(expectedLines), got)
	}
	for i, want := range expectedLines {
		if gotLines[i] != want {
			t.Errorf("line %d mismatch:\n got: %s\nwant: %s", i, gotLines[i], want)
		}
	}

	for _, skipped := range []string{"vless-ws-httpupgrade-skip", "snell-v3-skip", "mieru-skip", "tuic-skip", "hy1-skip", "direct-skip"} {
		if strings.Contains(got, skipped) {
			t.Errorf("expected %q to be skipped, got:\n%s", skipped, got)
		}
	}
}

func TestEncodeLoonDirectAndHostReplacement(t *testing.T) {
	hy2Link := "hysteria2://pw@origin.example.com:443/?sni=www.bing.com&alpn=h3&mport=20000-40000&downmbps=150&hop-interval=20&insecure=1#Direct-HY2"
	ssLink := EncodeSSURL(Ss{
		Name:   "Notice=Line",
		Server: "placeholder.invalid",
		Port:   80,
		Param:  Param{Cipher: "aes-128-gcm", Password: "placeholder"},
	})
	mieruLink := "mieru://user:password@mieru.example.com:2999?transport=TCP#Mieru-Skip"

	out, err := EncodeLoon(
		[]Urls{{Url: hy2Link}, {Url: ssLink}, {Url: mieruLink}},
		OutputConfig{
			ReplaceServerWithHost: true,
			HostMap:               map[string]string{"origin.example.com": "186.241.107.220"},
		},
	)
	if err != nil {
		t.Fatalf("EncodeLoon failed: %v", err)
	}

	lines := strings.Split(out, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d:\n%s", len(lines), out)
	}
	wantHY2 := `Direct-HY2 = Hysteria2,186.241.107.220,443,"pw",sni=www.bing.com,skip-cert-verify=true,server-ports="20000-40000",hop-interval=20,alpn="h3",udp=true,download-bandwidth=150`
	if lines[0] != wantHY2 {
		t.Fatalf("HY2 direct output mismatch:\n got: %s\nwant: %s", lines[0], wantHY2)
	}
	wantSS := `Notice-Line = shadowsocks,placeholder.invalid,80,aes-128-gcm,"placeholder"`
	if lines[1] != wantSS {
		t.Fatalf("SS sanitized name mismatch:\n got: %s\nwant: %s", lines[1], wantSS)
	}
}

func TestEncodeLoonFromClashYAML_InvalidAndEmpty(t *testing.T) {
	if _, err := EncodeLoonFromClashYAML([]byte(":::invalid: [yaml")); err == nil {
		t.Fatal("expected error for invalid YAML")
	}

	emptyOut, err := EncodeLoonFromClashYAML([]byte("port: 7890\nproxies: []\n"))
	if err != nil {
		t.Fatalf("unexpected error for empty proxies: %v", err)
	}
	if emptyOut != "" {
		t.Fatalf("expected empty output, got %q", emptyOut)
	}
}

func TestClientLoonSupportRegistry(t *testing.T) {
	for _, supported := range []string{"hysteria2", "vless", "vmess", "trojan", "ss", "ssr", "anytls", "wireguard", "http", "https", "socks5", "snell"} {
		if !ProtocolSupportsClient(supported, ClientLoon) {
			t.Errorf("protocol %q should support %s", supported, ClientLoon)
		}
	}
	for _, unsupported := range []string{"mieru", "tuic", "hysteria"} {
		if ProtocolSupportsClient(unsupported, ClientLoon) {
			t.Errorf("protocol %q should not support %s", unsupported, ClientLoon)
		}
	}
}

func TestEncodeLoonFromClashYAML_XHTTPHeadersHostAndReuseSettingsOnce(t *testing.T) {
	yamlDoc := `
proxies:
  - name: vless-xhttp-headers-host
    type: vless
    server: xhttp.example.com
    port: 443
    uuid: 55555555-2222-3333-4444-555555555555
    network: xhttp
    tls: true
    servername: xhttp.example.com
    xhttp-opts:
      path: /xh
      mode: packet-up
      headers:
        Host: header-host.example.com
        X-Test: val
      reuse-settings:
        max-concurrency: 8
        h-keep-alive-period: 30
`
	got, err := EncodeLoonFromClashYAML([]byte(yamlDoc))
	if err != nil {
		t.Fatalf("EncodeLoonFromClashYAML failed: %v", err)
	}
	want := `vless-xhttp-headers-host = vless,xhttp.example.com,443,"55555555-2222-3333-4444-555555555555",transport=xhttp,path=/xh,host=header-host.example.com,xhttp-mode=packet-up,xhttp-xmux-max-concurrency=8,xhttp-xmux-http-keepalive-secs=30,xhttp-header="X-Test: val",over-tls=true,sni=xhttp.example.com`
	if got != want {
		t.Fatalf("XHTTP Loon line mismatch:\n got: %s\nwant: %s", got, want)
	}
	if count := strings.Count(got, "xhttp-xmux-max-concurrency=8"); count != 1 {
		t.Fatalf("expected xhttp-xmux-max-concurrency=8 once, got %d in %s", count, got)
	}
	if count := strings.Count(got, "xhttp-xmux-http-keepalive-secs=30"); count != 1 {
		t.Fatalf("expected xhttp-xmux-http-keepalive-secs=30 once, got %d in %s", count, got)
	}
}
