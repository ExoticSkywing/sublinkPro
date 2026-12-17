package protocol

import (
	"encoding/base64"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sublink/utils"
	"unicode"

	"gopkg.in/yaml.v3"
)

var (
	loonIPVersions = map[string]string{
		"dual":        "dual",
		"ipv4":        "v4-only",
		"ipv6":        "v6-only",
		"ipv4-prefer": "prefer-v4",
		"ipv6-prefer": "prefer-v6",
	}

	loonSSCiphers = map[string]struct{}{
		"rc4":                     {},
		"rc4-md5":                 {},
		"aes-128-cfb":             {},
		"aes-192-cfb":             {},
		"aes-256-cfb":             {},
		"aes-128-ctr":             {},
		"aes-192-ctr":             {},
		"aes-256-ctr":             {},
		"bf-cfb":                  {},
		"camellia-128-cfb":        {},
		"camellia-192-cfb":        {},
		"camellia-256-cfb":        {},
		"salsa20":                 {},
		"chacha20":                {},
		"chacha20-ietf":           {},
		"aes-128-gcm":             {},
		"aes-192-gcm":             {},
		"aes-256-gcm":             {},
		"chacha20-ietf-poly1305":  {},
		"xchacha20-ietf-poly1305": {},
		"2022-blake3-aes-128-gcm": {},
		"2022-blake3-aes-256-gcm": {},
	}

	loonTLSProfiles = map[string]struct{}{
		"global":        {},
		"default":       {},
		"safari-ios18":  {},
		"safari-ios-26": {},
		"chrome":        {},
		"chrome147":     {},
	}

	loonPseudoOutbounds = map[string]struct{}{
		"":             {},
		"direct":       {},
		"reject":       {},
		"reject-drop":  {},
		"pass":         {},
		"compatible":   {},
		"dns":          {},
		"selector":     {},
		"select":       {},
		"urltest":      {},
		"url-test":     {},
		"fallback":     {},
		"load-balance": {},
		"relay":        {},
	}

	loonUnsupportedTypes = map[string]struct{}{
		"tuic":     {},
		"hysteria": {},
		"mieru":    {},
	}

	loonVlessPaddingGroupPattern = regexp.MustCompile(`^(-?\d+)-(-?\d+)-(-?\d+)$`)
)

// EncodeLoonFromClashYAML 解析 Clash/Mihomo 桥接 YAML 中的 proxies 段，
// 并输出 Loon [Remote Proxy] 可直接消费的原生节点行列表（以 \n 分隔）。
// 会自动跳过内置伪出站（DIRECT/REJECT 等）以及 Loon 原生不支持的协议（如 tuic、hysteria v1、mieru）。
func EncodeLoonFromClashYAML(clashYAML []byte) (string, error) {
	if len(strings.TrimSpace(string(clashYAML))) == 0 {
		return "", nil
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(clashYAML, &doc); err != nil {
		return "", fmt.Errorf("parse clash YAML for Loon: %w", err)
	}
	root := yamlMappingNode(&doc)
	if root == nil {
		return "", nil
	}

	var proxiesNode *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "proxies" {
			proxiesNode = root.Content[i+1]
			break
		}
	}
	if proxiesNode == nil || proxiesNode.Kind != yaml.SequenceNode || len(proxiesNode.Content) == 0 {
		return "", nil
	}

	lines := make([]string, 0, len(proxiesNode.Content))
	for _, item := range proxiesNode.Content {
		if item == nil || item.Kind != yaml.MappingNode {
			continue
		}
		var raw map[string]any
		if err := item.Decode(&raw); err != nil || len(raw) == 0 {
			continue
		}
		var proxy Proxy
		if err := item.Decode(&proxy); err != nil {
			continue
		}
		line, ok := formatLoonProxyLine(proxy, raw)
		if !ok {
			continue
		}
		lines = append(lines, line)
	}

	return strings.Join(lines, "\n"), nil
}

// EncodeLoon 直接将节点链接列表转换为 Loon [Remote Proxy] 原生节点行列表。
func EncodeLoon(urls []Urls, config OutputConfig) (string, error) {
	lines := make([]string, 0, len(urls))
	for _, link := range urls {
		proxy, err := LinkToProxy(link, config)
		if err != nil {
			utils.Error("Loon 链接转换失败: %s", err.Error())
			continue
		}
		if !isValidClashTLSServerName(proxy.Sni) || !isValidClashTLSServerName(proxy.Servername) {
			utils.Warn("Loon 跳过包含非法 SNI 的节点: %s", proxy.Name)
			continue
		}
		if config.ReplaceServerWithHost && len(config.HostMap) > 0 {
			if ip, exists := config.HostMap[proxy.Server]; exists {
				proxy.Server = ip
			}
		}
		raw := proxyClashExtraToMap(proxy)
		line, ok := formatLoonProxyLine(proxy, raw)
		if !ok {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), nil
}

func proxyClashExtraToMap(proxy Proxy) map[string]any {
	mapping := yamlMappingNode(&proxy.ClashExtra)
	if mapping == nil || len(mapping.Content) == 0 {
		return nil
	}
	var raw map[string]any
	if err := mapping.Decode(&raw); err != nil {
		return nil
	}
	return raw
}

func formatLoonProxyLine(proxy Proxy, raw map[string]any) (string, bool) {
	proxyType := strings.ToLower(strings.TrimSpace(proxy.Type))
	if _, pseudo := loonPseudoOutbounds[proxyType]; pseudo {
		return "", false
	}
	if _, unsupported := loonUnsupportedTypes[proxyType]; unsupported {
		return "", false
	}

	// Loon 不支持 WebSocket + v2ray-http-upgrade
	if strings.EqualFold(strings.TrimSpace(proxy.Network), "ws") && proxy.Ws_opts != nil {
		if isTruthyConfigValue(proxy.Ws_opts["v2ray-http-upgrade"]) {
			return "", false
		}
	}

	var (
		line string
		err  error
	)
	switch proxyType {
	case "hysteria2":
		line, err = formatLoonHysteria2(proxy, raw)
	case "vless":
		line, err = formatLoonVLESS(proxy, raw)
	case "vmess":
		line, err = formatLoonVMess(proxy, raw)
	case "trojan":
		line, err = formatLoonTrojan(proxy, raw)
	case "anytls":
		line, err = formatLoonAnyTLS(proxy, raw)
	case "ss", "shadowsocks":
		line, err = formatLoonSS(proxy, raw)
	case "ssr", "shadowsocksr":
		line, err = formatLoonSSR(proxy, raw)
	case "snell":
		line, err = formatLoonSnell(proxy, raw)
	case "http", "https":
		line, err = formatLoonHTTP(proxy, raw)
	case "socks5":
		line, err = formatLoonSOCKS5(proxy, raw)
	case "wireguard":
		line, err = formatLoonWireGuard(proxy, raw)
	default:
		return "", false
	}
	if err != nil || line == "" {
		return "", false
	}

	line, err = appendLoonCommonSuffix(line, proxy, raw)
	if err != nil {
		return "", false
	}
	return line, true
}

func appendLoonCommonSuffix(line string, proxy Proxy, raw map[string]any) (string, error) {
	var b strings.Builder
	b.WriteString(line)

	interfaceName := strings.TrimSpace(firstNonEmpty(rawString(raw, "interface"), proxy.Interface_name))
	if interfaceName != "" {
		formatted, err := formatLoonValue(interfaceName, false)
		if err != nil {
			return "", err
		}
		b.WriteString(",interface=")
		b.WriteString(formatted)
	}

	if allowOther, ok := rawBool(raw, "allow-other-interface"); ok {
		b.WriteString(",allow-other-interface=")
		b.WriteString(strconv.FormatBool(allowOther))
	}

	if serverDNS := rawStringSlice(raw, "server-dns"); len(serverDNS) > 0 {
		joined := strings.Join(serverDNS, ",")
		formatted, err := formatLoonQuoted(joined)
		if err != nil {
			return "", err
		}
		b.WriteString(",server-dns=")
		b.WriteString(formatted)
	}

	return b.String(), nil
}

func formatLoonHysteria2(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}

	serverPorts := loonServerPorts(proxy.Ports)
	port := resolveHY2MainPort(int(proxy.Port), proxy.Ports)
	if _, err := validateLoonPort(port); err != nil {
		return "", err
	}

	obfs := strings.ToLower(strings.TrimSpace(proxy.Obfs))
	obfsPassword := proxy.Obfs_password
	if obfs == "gecko" && obfsPassword == "" {
		return "", fmt.Errorf("gecko obfs requires obfs-password")
	}
	if obfsPassword != "" && obfs != "salamander" && obfs != "gecko" {
		return "", fmt.Errorf("unsupported hysteria2 obfs: %s", obfs)
	}
	if obfs != "" && obfs != "none" && obfs != "salamander" && obfs != "gecko" {
		return "", fmt.Errorf("unsupported hysteria2 obfs: %s", obfs)
	}

	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = Hysteria2,%s,%d", name, server, port)

	password := firstNonEmpty(proxy.Password, proxy.Auth, proxy.Auth_str)
	if password != "" {
		quoted, err := formatLoonQuoted(password)
		if err != nil {
			return "", err
		}
		b.WriteString(",")
		b.WriteString(quoted)
	}

	if sni := firstNonEmpty(proxy.Sni, proxy.Servername, proxy.Peer); sni != "" {
		tok, err := formatLoonToken(sni)
		if err != nil {
			return "", err
		}
		b.WriteString(",sni=")
		b.WriteString(tok)
	}

	if err := appendLoonSkipCertVerify(&b, proxy, raw); err != nil {
		return "", err
	}

	if serverPorts != "" {
		fmt.Fprintf(&b, `,server-ports="%s"`, serverPorts)
	}

	hopInterval := proxy.HopInterval
	if hopInterval <= 0 {
		if v, ok := rawInt(raw, "hop_interval"); ok && v > 0 {
			hopInterval = v
		}
	}
	if serverPorts != "" && hopInterval > 0 {
		fmt.Fprintf(&b, ",hop-interval=%d", hopInterval)
	}

	if err := appendLoonCertFingerprints(&b, proxy, raw); err != nil {
		return "", err
	}
	appendLoonTLSProfile(&b, proxy, raw)
	if err := appendLoonALPN(&b, proxy.Alpn, raw); err != nil {
		return "", err
	}

	if obfsPassword != "" {
		if obfs == "gecko" && hasLoonGeckoBase64Trigger(obfsPassword) {
			b.WriteString(",gecko-password-base64=")
			b.WriteString(base64.StdEncoding.EncodeToString([]byte(obfsPassword)))
		} else {
			formatted, err := formatLoonValue(obfsPassword, obfs == "gecko")
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, ",%s-password=%s", obfs, formatted)
		}
	}

	appendLoonFastOpen(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	if proxy.Udp {
		b.WriteString(",udp=true")
	}

	down := int(proxy.Down)
	if down <= 0 {
		down = int(proxy.Down_Speed)
	}
	if down > 0 {
		fmt.Fprintf(&b, ",download-bandwidth=%d", down)
	}

	if ecn, ok := rawOnOffBool(raw, "ecn"); ok {
		fmt.Fprintf(&b, ",ecn=%t", ecn)
	}
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonVLESS(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(proxy.Uuid) == "" {
		return "", fmt.Errorf("missing vless uuid")
	}
	uuidQuoted, err := formatLoonQuoted(proxy.Uuid)
	if err != nil {
		return "", err
	}

	reality := proxy.Reality_opts
	publicKey := strings.TrimSpace(mapString(reality, "public-key"))
	isReality := publicKey != ""
	if len(reality) > 0 && !isReality {
		return "", fmt.Errorf("vless reality requires non-blank public-key")
	}

	network := strings.ToLower(strings.TrimSpace(proxy.Network))
	if network == "tcp" {
		network = ""
	}
	isGrpc := network == "grpc"
	isXhttp := network == "xhttp"
	isTcp := network == ""
	isSecure := isReality || proxy.Tls
	flow := strings.TrimSpace(proxy.Flow)
	encryption := strings.TrimSpace(proxy.Encryption)
	encryptionEnabled := encryption != "" && !strings.EqualFold(encryption, "none")

	if flow != "" {
		if flow != "xtls-rprx-vision" && flow != "xtls-rprx-vision-udp443" {
			return "", fmt.Errorf("unsupported vless flow: %s", flow)
		}
		if !encryptionEnabled && (!isTcp || !isSecure) {
			return "", fmt.Errorf("vless vision without encryption requires tcp with tls or reality")
		}
	}

	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = vless,%s,%d,%s", name, server, port, uuidQuoted)

	switch network {
	case "":
		b.WriteString(",transport=tcp")
	case "ws":
		if err := appendLoonWS(&b, proxy.Ws_opts); err != nil {
			return "", err
		}
	case "http":
		if err := appendLoonHTTPTransport(&b, proxy.Http_opts); err != nil {
			return "", err
		}
	case "grpc":
		if err := appendLoonGRPC(&b, proxy, raw); err != nil {
			return "", err
		}
	case "xhttp":
		if err := appendLoonXHTTP(&b, proxy, raw); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported vless network: %s", network)
	}

	if !isGrpc {
		if isReality && !proxy.Tls {
			if _, explicit := rawBool(raw, "tls"); !explicit {
				b.WriteString(",over-tls=true")
			} else {
				appendLoonOverTLS(&b, proxy.Tls, raw)
			}
		} else {
			appendLoonOverTLS(&b, proxy.Tls, raw)
		}
	}
	if err := appendLoonSkipCertVerify(&b, proxy, raw); err != nil {
		return "", err
	}
	if proxy.Tls || isReality || flow != "" {
		appendLoonTLSProfile(&b, proxy, raw)
	}
	if !isGrpc && !isXhttp && (proxy.Tls || isReality || flow != "") {
		if err := appendLoonALPN(&b, proxy.Alpn, raw); err != nil {
			return "", err
		}
	}

	if err := appendLoonVlessEncryption(&b, encryption); err != nil {
		return "", err
	}
	if flow != "" {
		b.WriteString(",flow=")
		b.WriteString(flow)
	}

	sni := firstNonEmpty(proxy.Sni, proxy.Servername)
	if isReality {
		if err := appendLoonReality(&b, sni, reality); err != nil {
			return "", err
		}
	} else {
		if sni != "" {
			tok, err := formatLoonToken(sni)
			if err != nil {
				return "", err
			}
			if isGrpc || isXhttp {
				b.WriteString(",sni=")
			} else {
				b.WriteString(",tls-name=")
			}
			b.WriteString(tok)
		}
		if err := appendLoonCertFingerprints(&b, proxy, raw); err != nil {
			return "", err
		}
	}

	appendLoonFastOpen(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	if proxy.Udp {
		b.WriteString(",udp=true")
	}
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonVMess(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(proxy.Uuid) == "" {
		return "", fmt.Errorf("missing vmess uuid")
	}
	uuidQuoted, err := formatLoonQuoted(proxy.Uuid)
	if err != nil {
		return "", err
	}

	security := formatLoonVMessSecurity(proxy.Cipher)
	network := strings.ToLower(strings.TrimSpace(proxy.Network))
	if network == "tcp" {
		network = ""
	}
	isGrpc := network == "grpc"
	isXhttp := network == "xhttp"
	reality := proxy.Reality_opts
	isReality := len(reality) > 0 && strings.TrimSpace(mapString(reality, "public-key")) != ""

	alterID := 0
	if strings.TrimSpace(proxy.AlterId) != "" {
		if parsed, convErr := strconv.Atoi(strings.TrimSpace(proxy.AlterId)); convErr == nil {
			alterID = parsed
		}
	}
	if aead, ok := rawBool(raw, "aead"); ok {
		if aead {
			alterID = 0
		} else {
			alterID = 1
		}
	}
	if (isGrpc || isXhttp) && alterID != 0 {
		return "", fmt.Errorf("vmess %s requires aead (alterId=0)", network)
	}

	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = vmess,%s,%d,%s,%s", name, server, port, security, uuidQuoted)

	switch network {
	case "":
		b.WriteString(",transport=tcp")
	case "ws":
		if err := appendLoonWS(&b, proxy.Ws_opts); err != nil {
			return "", err
		}
	case "http":
		if err := appendLoonHTTPTransport(&b, proxy.Http_opts); err != nil {
			return "", err
		}
	case "grpc":
		if err := appendLoonGRPC(&b, proxy, raw); err != nil {
			return "", err
		}
	case "xhttp":
		if err := appendLoonXHTTP(&b, proxy, raw); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported vmess network: %s", network)
	}

	if !isGrpc {
		if isReality && !proxy.Tls {
			if _, explicit := rawBool(raw, "tls"); !explicit {
				b.WriteString(",over-tls=true")
			} else {
				appendLoonOverTLS(&b, proxy.Tls, raw)
			}
		} else {
			appendLoonOverTLS(&b, proxy.Tls, raw)
		}
	}
	if err := appendLoonSkipCertVerify(&b, proxy, raw); err != nil {
		return "", err
	}
	if proxy.Tls || isReality {
		appendLoonTLSProfile(&b, proxy, raw)
	}
	if !isGrpc && !isXhttp && (proxy.Tls || isReality) {
		if err := appendLoonALPN(&b, proxy.Alpn, raw); err != nil {
			return "", err
		}
	}

	sni := firstNonEmpty(proxy.Sni, proxy.Servername)
	if isReality {
		if err := appendLoonReality(&b, sni, reality); err != nil {
			return "", err
		}
	} else {
		if sni != "" {
			tok, err := formatLoonToken(sni)
			if err != nil {
				return "", err
			}
			if isGrpc || isXhttp {
				b.WriteString(",sni=")
			} else {
				b.WriteString(",tls-name=")
			}
			b.WriteString(tok)
		}
		if err := appendLoonCertFingerprints(&b, proxy, raw); err != nil {
			return "", err
		}
	}

	fmt.Fprintf(&b, ",alterId=%d", alterID)
	appendLoonFastOpen(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	if proxy.Udp {
		b.WriteString(",udp=true")
	}
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonTrojan(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	if proxy.Password == "" {
		return "", fmt.Errorf("missing trojan password")
	}
	passwordQuoted, err := formatLoonQuoted(proxy.Password)
	if err != nil {
		return "", err
	}

	network := strings.ToLower(strings.TrimSpace(proxy.Network))
	if network == "tcp" {
		network = ""
	}
	isGrpc := network == "grpc"
	isXhttp := network == "xhttp"
	reality := proxy.Reality_opts
	isReality := len(reality) > 0 && strings.TrimSpace(mapString(reality, "public-key")) != ""

	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = trojan,%s,%d,%s", name, server, port, passwordQuoted)

	switch network {
	case "":
		// Trojan over TCP omits transport in Loon
	case "ws":
		if err := appendLoonWS(&b, proxy.Ws_opts); err != nil {
			return "", err
		}
	case "grpc":
		if err := appendLoonGRPC(&b, proxy, raw); err != nil {
			return "", err
		}
	case "xhttp":
		if err := appendLoonXHTTP(&b, proxy, raw); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported trojan network: %s", network)
	}

	if err := appendLoonSkipCertVerify(&b, proxy, raw); err != nil {
		return "", err
	}
	appendLoonTLSProfile(&b, proxy, raw)
	if !isGrpc && !isXhttp {
		if err := appendLoonALPN(&b, proxy.Alpn, raw); err != nil {
			return "", err
		}
	}

	sni := firstNonEmpty(proxy.Sni, proxy.Servername)
	if isReality {
		if err := appendLoonReality(&b, sni, reality); err != nil {
			return "", err
		}
	} else {
		if sni != "" {
			tok, err := formatLoonToken(sni)
			if err != nil {
				return "", err
			}
			if isGrpc || isXhttp {
				b.WriteString(",sni=")
			} else {
				b.WriteString(",tls-name=")
			}
			b.WriteString(tok)
		}
		if err := appendLoonCertFingerprints(&b, proxy, raw); err != nil {
			return "", err
		}
	}

	appendLoonFastOpen(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	if proxy.Udp {
		b.WriteString(",udp=true")
	}
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonAnyTLS(proxy Proxy, raw map[string]any) (string, error) {
	network := strings.ToLower(strings.TrimSpace(proxy.Network))
	if network != "" && network != "tcp" {
		return "", fmt.Errorf("unsupported anytls network: %s", network)
	}
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	if proxy.Password == "" {
		return "", fmt.Errorf("missing anytls password")
	}
	passwordQuoted, err := formatLoonQuoted(proxy.Password)
	if err != nil {
		return "", err
	}

	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = anytls,%s,%d,%s", name, server, port, passwordQuoted)

	if proxy.AnyTLSIdleTimeout > 0 {
		fmt.Fprintf(&b, ",idle-session-timeout=%d", proxy.AnyTLSIdleTimeout)
	}
	if maxStreams, ok := rawInt(raw, "max-stream-count"); ok && maxStreams > 0 {
		fmt.Fprintf(&b, ",max-stream-count=%d", maxStreams)
	}

	if err := appendLoonSkipCertVerify(&b, proxy, raw); err != nil {
		return "", err
	}
	appendLoonTLSProfile(&b, proxy, raw)
	if err := appendLoonALPN(&b, proxy.Alpn, raw); err != nil {
		return "", err
	}

	reality := proxy.Reality_opts
	sni := firstNonEmpty(proxy.Sni, proxy.Servername)
	if len(reality) > 0 && strings.TrimSpace(mapString(reality, "public-key")) != "" {
		if err := appendLoonReality(&b, sni, reality); err != nil {
			return "", err
		}
	} else {
		if sni != "" {
			tok, err := formatLoonToken(sni)
			if err != nil {
				return "", err
			}
			b.WriteString(",tls-name=")
			b.WriteString(tok)
		}
		if err := appendLoonCertFingerprints(&b, proxy, raw); err != nil {
			return "", err
		}
	}

	appendLoonFastOpen(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	if proxy.Udp {
		b.WriteString(",udp=true")
	}
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonSS(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	cipher := strings.ToLower(strings.TrimSpace(proxy.Cipher))
	if _, ok := loonSSCiphers[cipher]; !ok {
		return "", fmt.Errorf("unsupported ss cipher for Loon: %s", proxy.Cipher)
	}
	passwordQuoted, err := formatLoonQuoted(proxy.Password)
	if err != nil {
		return "", err
	}

	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = shadowsocks,%s,%d,%s,%s", name, server, port, cipher, passwordQuoted)

	plugin := strings.ToLower(strings.TrimSpace(proxy.Plugin))
	if plugin == "simple-obfs" || plugin == "obfs-local" {
		plugin = "obfs"
	}
	if plugin != "" {
		switch plugin {
		case "obfs":
			mode := strings.TrimSpace(mapString(proxy.Plugin_opts, "mode"))
			if mode == "" {
				mode = "http"
			}
			modeTok, err := formatLoonToken(mode)
			if err != nil {
				return "", err
			}
			b.WriteString(",obfs-name=")
			b.WriteString(modeTok)
			if host := strings.TrimSpace(mapString(proxy.Plugin_opts, "host")); host != "" {
				hostVal, err := formatLoonValue(host, false)
				if err != nil {
					return "", err
				}
				b.WriteString(",obfs-host=")
				b.WriteString(hostVal)
			}
			if path := strings.TrimSpace(mapString(proxy.Plugin_opts, "path")); path != "" {
				pathVal, err := formatLoonValue(path, false)
				if err != nil {
					return "", err
				}
				b.WriteString(",obfs-uri=")
				b.WriteString(pathVal)
			}
		case "shadow-tls":
			if err := appendLoonShadowTLS(&b, proxy, raw); err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("unsupported ss plugin for Loon: %s", proxy.Plugin)
		}
	}

	if uot, ok := rawBool(raw, "udp-over-tcp"); ok && uot {
		if ver, okVer := rawInt(raw, "udp-over-tcp-version"); okVer && ver == 2 && plugin != "obfs" {
			b.WriteString(",udp-over-tcp=true")
		}
	}

	appendLoonFastOpen(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	if proxy.Udp {
		b.WriteString(",udp=true")
	}
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonSSR(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	cipher, err := formatLoonToken(proxy.Cipher)
	if err != nil || cipher == "" {
		return "", fmt.Errorf("invalid ssr cipher")
	}
	passwordQuoted, err := formatLoonQuoted(proxy.Password)
	if err != nil {
		return "", err
	}
	proto, err := formatLoonToken(proxy.Protocol)
	if err != nil || proto == "" {
		return "", fmt.Errorf("invalid ssr protocol")
	}

	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = shadowsocksr,%s,%d,%s,%s,protocol=%s", name, server, port, cipher, passwordQuoted, proto)

	if proxy.ProtocolParam != "" {
		val, err := formatLoonValue(proxy.ProtocolParam, false)
		if err != nil {
			return "", err
		}
		b.WriteString(",protocol-param=")
		b.WriteString(val)
	}
	if proxy.Obfs != "" {
		tok, err := formatLoonToken(proxy.Obfs)
		if err != nil {
			return "", err
		}
		b.WriteString(",obfs=")
		b.WriteString(tok)
	}
	if proxy.ObfsParam != "" {
		val, err := formatLoonValue(proxy.ObfsParam, false)
		if err != nil {
			return "", err
		}
		b.WriteString(",obfs-param=")
		b.WriteString(val)
	}
	if strings.EqualFold(strings.TrimSpace(proxy.Plugin), "shadow-tls") {
		if err := appendLoonShadowTLS(&b, proxy, raw); err != nil {
			return "", err
		}
	}

	appendLoonFastOpen(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	if proxy.Udp {
		b.WriteString(",udp=true")
	}
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonSnell(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	if proxy.Version != 4 && proxy.Version != 5 {
		return "", fmt.Errorf("Loon only supports Snell v4/v5, got %d", proxy.Version)
	}
	if proxy.Psk == "" {
		return "", fmt.Errorf("missing snell psk")
	}
	if proxy.Plugin != "" {
		return "", fmt.Errorf("Loon snell does not support plugin %s", proxy.Plugin)
	}
	obfsMode := strings.ToLower(strings.TrimSpace(mapString(proxy.Obfs_opts, "mode")))
	if obfsMode != "" && obfsMode != "none" && obfsMode != "http" {
		return "", fmt.Errorf("Loon snell only supports http obfs, got %s", obfsMode)
	}

	pskQuoted, err := formatLoonValue(proxy.Psk, true)
	if err != nil {
		return "", err
	}
	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = snell,%s,%d,%s,version=%d", name, server, port, pskQuoted, proxy.Version)

	if obfsMode == "http" {
		b.WriteString(",obfs=http")
		if host := mapString(proxy.Obfs_opts, "host"); host != "" {
			val, err := formatLoonValue(host, false)
			if err != nil {
				return "", err
			}
			b.WriteString(",obfs-host=")
			b.WriteString(val)
		}
		if path := mapString(proxy.Obfs_opts, "path"); path != "" {
			val, err := formatLoonValue(path, false)
			if err != nil {
				return "", err
			}
			b.WriteString(",obfs-uri=")
			b.WriteString(val)
		}
	}
	if proxy.Udp {
		b.WriteString(",udp=true")
	} else if v, ok := rawBool(raw, "udp"); ok {
		fmt.Fprintf(&b, ",udp=%t", v)
	}
	appendLoonBlockQuic(&b, raw)
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonHTTP(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	isTLS := proxy.Tls || strings.EqualFold(strings.TrimSpace(proxy.Type), "https")
	scheme := "http"
	if isTLS {
		scheme = "https"
	}
	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = %s,%s,%d", name, scheme, server, port)

	if proxy.Username != "" {
		userVal, err := formatLoonValue(proxy.Username, false)
		if err != nil {
			return "", err
		}
		b.WriteString(",")
		b.WriteString(userVal)
	}
	if proxy.Password != "" {
		passQuoted, err := formatLoonQuoted(proxy.Password)
		if err != nil {
			return "", err
		}
		b.WriteString(",")
		b.WriteString(passQuoted)
	}

	if sni := firstNonEmpty(proxy.Sni, proxy.Servername); sni != "" {
		tok, err := formatLoonToken(sni)
		if err != nil {
			return "", err
		}
		b.WriteString(",sni=")
		b.WriteString(tok)
	}
	if err := appendLoonSkipCertVerify(&b, proxy, raw); err != nil {
		return "", err
	}
	if isTLS {
		appendLoonTLSProfile(&b, proxy, raw)
		if err := appendLoonALPN(&b, proxy.Alpn, raw); err != nil {
			return "", err
		}
	}
	appendLoonTFO(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonSOCKS5(proxy Proxy, raw map[string]any) (string, error) {
	server, err := validateLoonServer(proxy.Server)
	if err != nil {
		return "", err
	}
	port, err := validateLoonPort(int(proxy.Port))
	if err != nil {
		return "", err
	}
	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = socks5,%s,%d", name, server, port)

	if proxy.Username != "" {
		userVal, err := formatLoonValue(proxy.Username, false)
		if err != nil {
			return "", err
		}
		b.WriteString(",")
		b.WriteString(userVal)
	}
	if proxy.Password != "" {
		passQuoted, err := formatLoonQuoted(proxy.Password)
		if err != nil {
			return "", err
		}
		b.WriteString(",")
		b.WriteString(passQuoted)
	}

	appendLoonOverTLS(&b, proxy.Tls, raw)
	if sni := firstNonEmpty(proxy.Sni, proxy.Servername); sni != "" {
		tok, err := formatLoonToken(sni)
		if err != nil {
			return "", err
		}
		b.WriteString(",sni=")
		b.WriteString(tok)
	}
	if err := appendLoonSkipCertVerify(&b, proxy, raw); err != nil {
		return "", err
	}
	if proxy.Tls {
		appendLoonTLSProfile(&b, proxy, raw)
		if err := appendLoonALPN(&b, proxy.Alpn, raw); err != nil {
			return "", err
		}
	}
	appendLoonTFO(&b, proxy, raw)
	appendLoonBlockQuic(&b, raw)
	if proxy.Udp {
		b.WriteString(",udp=true")
	}
	appendLoonIPMode(&b, proxy.Ip_version)

	return b.String(), nil
}

func formatLoonWireGuard(proxy Proxy, raw map[string]any) (string, error) {
	server := proxy.Server
	port := int(proxy.Port)
	ip := proxy.Ip
	ipv6 := proxy.Ipv6
	publicKey := proxy.Public_key
	presharedKey := firstNonEmpty(rawString(raw, "preshared-key"), proxy.Pre_shared_key)
	allowedIPs := proxy.Allowed_ips
	reserved := proxy.Reserved

	if peers, ok := raw["peers"].([]any); ok && len(peers) > 0 {
		if peer0, ok := peers[0].(map[string]any); ok {
			if s := mapString(peer0, "server"); s != "" {
				server = s
			}
			if p, okP := rawInt(peer0, "port"); okP && p > 0 {
				port = p
			}
			if v := mapString(peer0, "ip"); v != "" {
				ip = v
			}
			if v := mapString(peer0, "ipv6"); v != "" {
				ipv6 = v
			}
			if v := mapString(peer0, "public-key"); v != "" {
				publicKey = v
			}
			if v := firstNonEmpty(mapString(peer0, "pre-shared-key"), mapString(peer0, "preshared-key")); v != "" {
				presharedKey = v
			}
			if list := rawStringSlice(peer0, "allowed-ips"); len(list) > 0 {
				allowedIPs = list
			}
			if res := rawIntSlice(peer0, "reserved"); len(res) > 0 {
				reserved = res
			}
		}
	}

	server, err := validateLoonServer(server)
	if err != nil {
		return "", err
	}
	port, err = validateLoonPort(port)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(proxy.Private_key) == "" || strings.TrimSpace(publicKey) == "" {
		return "", fmt.Errorf("wireguard requires private-key and public-key")
	}
	privQuoted, err := formatLoonQuoted(proxy.Private_key)
	if err != nil {
		return "", err
	}
	pubQuoted, err := formatLoonQuoted(publicKey)
	if err != nil {
		return "", err
	}

	name := sanitizeLoonName(proxy.Name, fmt.Sprintf("%s:%d", server, port))
	var b strings.Builder
	fmt.Fprintf(&b, "%s = wireguard", name)

	if ip != "" {
		tok, err := formatLoonToken(ip)
		if err != nil {
			return "", err
		}
		b.WriteString(",interface-ip=")
		b.WriteString(tok)
	}
	if ipv6 != "" {
		tok, err := formatLoonToken(ipv6)
		if err != nil {
			return "", err
		}
		b.WriteString(",interface-ipv6=")
		b.WriteString(tok)
	}
	b.WriteString(",private-key=")
	b.WriteString(privQuoted)
	if proxy.Mtu > 0 {
		fmt.Fprintf(&b, ",mtu=%d", proxy.Mtu)
	}

	dnsList := rawStringSlice(raw, "dns")
	if len(dnsList) > 0 {
		var dns4, dns6 string
		for _, entry := range dnsList {
			parsed := net.ParseIP(entry)
			if parsed != nil && parsed.To4() == nil {
				if dns6 == "" {
					dns6 = entry
				}
			} else if parsed != nil && parsed.To4() != nil {
				if dns4 == "" {
					dns4 = entry
				}
			}
		}
		if dns4 == "" {
			for _, entry := range dnsList {
				if net.ParseIP(entry) == nil {
					dns4 = entry
					break
				}
			}
		}
		if dns4 != "" {
			if tok, err := formatLoonToken(dns4); err == nil {
				b.WriteString(",dns=")
				b.WriteString(tok)
			}
		}
		if dns6 != "" {
			if tok, err := formatLoonToken(dns6); err == nil {
				b.WriteString(",dnsv6=")
				b.WriteString(tok)
			}
		}
	}
	if keepalive, ok := rawInt(raw, "persistent-keepalive"); ok && keepalive > 0 {
		fmt.Fprintf(&b, ",keepalive=%d", keepalive)
	} else if keepalive, ok := rawInt(raw, "keepalive"); ok && keepalive > 0 {
		fmt.Fprintf(&b, ",keepalive=%d", keepalive)
	}

	allowedStr := "0.0.0.0/0,::/0"
	if len(allowedIPs) > 0 {
		allowedStr = strings.Join(allowedIPs, ",")
	}
	allowedQuoted, err := formatLoonQuoted(allowedStr)
	if err != nil {
		return "", err
	}

	endpointHost := strings.TrimSuffix(strings.TrimPrefix(server, "["), "]")
	endpoint := net.JoinHostPort(endpointHost, strconv.Itoa(port))
	fmt.Fprintf(&b, ",peers=[{public-key=%s,allowed-ips=%s,endpoint=%s", pubQuoted, allowedQuoted, endpoint)
	if len(reserved) > 0 {
		parts := make([]string, len(reserved))
		for i, n := range reserved {
			parts[i] = strconv.Itoa(n)
		}
		fmt.Fprintf(&b, ",reserved=[%s]", strings.Join(parts, ","))
	}
	if presharedKey != "" {
		pskQuoted, err := formatLoonQuoted(presharedKey)
		if err != nil {
			return "", err
		}
		b.WriteString(",preshared-key=")
		b.WriteString(pskQuoted)
	}
	b.WriteString("}]")

	appendLoonIPMode(&b, proxy.Ip_version)
	appendLoonBlockQuic(&b, raw)

	return b.String(), nil
}

// --- Transport & Option Helpers ---

func appendLoonWS(b *strings.Builder, wsOpts map[string]any) error {
	b.WriteString(",transport=ws")
	if wsOpts == nil {
		return nil
	}
	if path := mapString(wsOpts, "path"); path != "" {
		val, err := formatLoonValue(path, false)
		if err != nil {
			return err
		}
		b.WriteString(",path=")
		b.WriteString(val)
	}
	if headers := mapAny(wsOpts, "headers"); headers != nil {
		if host := lookupHeaderCaseInsensitive(headers, "host"); host != "" {
			val, err := formatLoonValue(host, false)
			if err != nil {
				return err
			}
			b.WriteString(",host=")
			b.WriteString(val)
		}
	}
	return nil
}

func appendLoonHTTPTransport(b *strings.Builder, httpOpts map[string]any) error {
	b.WriteString(",transport=http")
	if httpOpts == nil {
		return nil
	}
	if path := firstStringFromAny(httpOpts["path"]); path != "" {
		val, err := formatLoonValue(path, false)
		if err != nil {
			return err
		}
		b.WriteString(",path=")
		b.WriteString(val)
	}
	if headers := mapAny(httpOpts, "headers"); headers != nil {
		if host := lookupHeaderCaseInsensitive(headers, "host"); host != "" {
			val, err := formatLoonValue(host, false)
			if err != nil {
				return err
			}
			b.WriteString(",host=")
			b.WriteString(val)
		}
	}
	return nil
}

func appendLoonGRPC(b *strings.Builder, proxy Proxy, raw map[string]any) error {
	alpn := loonALPN(proxy.Alpn, raw)
	if alpn != "" && alpn != "h2" {
		return fmt.Errorf("Loon gRPC alpn must be h2, got %s", alpn)
	}

	grpcOpts := proxy.Grpc_opts
	mode := firstNonEmpty(mapString(grpcOpts, "_grpc-type"), mapString(grpcOpts, "grpc-mode"))
	if mode != "" && mode != "gun" && mode != "multi" {
		return fmt.Errorf("Loon grpc-mode must be gun or multi, got %s", mode)
	}

	reality := proxy.Reality_opts
	isReality := len(reality) > 0 && strings.TrimSpace(mapString(reality, "public-key")) != ""
	tlsEnabled := proxy.Tls
	if _, explicitTLS := rawBool(raw, "tls"); !explicitTLS && !tlsEnabled {
		if isReality || strings.EqualFold(proxy.Type, "trojan") {
			tlsEnabled = true
		}
	}
	sni := firstNonEmpty(proxy.Sni, proxy.Servername)
	if isReality && (sni == "" || !tlsEnabled) {
		return fmt.Errorf("Loon gRPC REALITY requires public-key, sni, and TLS")
	}

	b.WriteString(",transport=grpc")
	if serviceName := mapString(grpcOpts, "grpc-service-name"); serviceName != "" {
		val, err := formatLoonValue(serviceName, false)
		if err != nil {
			return err
		}
		b.WriteString(",grpc-service-name=")
		b.WriteString(val)
	}
	if mode != "" {
		b.WriteString(",grpc-mode=")
		b.WriteString(mode)
	}
	if maxStreams, ok := rawInt(raw, "_loon_grpc_mux_max_streams"); ok && maxStreams >= 1 && maxStreams <= 16 {
		fmt.Fprintf(b, ",grpc-mux-max-streams=%d", maxStreams)
	}
	if authority := mapString(grpcOpts, "_grpc-authority"); authority != "" {
		val, err := formatLoonValue(authority, false)
		if err != nil {
			return err
		}
		b.WriteString(",host=")
		b.WriteString(val)
	}
	fmt.Fprintf(b, ",over-tls=%t", tlsEnabled)
	if alpn != "" {
		fmt.Fprintf(b, `,alpn="%s"`, alpn)
	}
	return nil
}

func appendLoonXHTTP(b *strings.Builder, proxy Proxy, raw map[string]any) error {
	xhttp := proxy.XHTTP_opts
	if xhttp == nil {
		b.WriteString(",transport=xhttp")
		return nil
	}

	b.WriteString(",transport=xhttp")
	if path := mapString(xhttp, "path"); path != "" {
		val, err := formatLoonValue(path, false)
		if err != nil {
			return err
		}
		b.WriteString(",path=")
		b.WriteString(val)
	}
	host := mapString(xhttp, "host")
	if host == "" {
		if headers := mapAny(xhttp, "headers"); headers != nil {
			host = lookupHeaderCaseInsensitive(headers, "host")
		}
	}
	if host != "" {
		val, err := formatLoonValue(host, false)
		if err != nil {
			return err
		}
		b.WriteString(",host=")
		b.WriteString(val)
	}

	if alpn := loonXHTTPALPN(proxy.Alpn, raw); alpn != "" {
		fmt.Fprintf(b, `,alpn="%s"`, alpn)
	}

	// 按固定顺序输出常见 XHTTP 选项，确保输出确定性
	xhttpSimpleFields := []struct {
		loonKey  string
		clashKey string
	}{
		{"mode", "mode"},
		{"uplink-method", "uplink-http-method"},
		{"min-post-interval-ms", "sc-min-posts-interval-ms"},
		{"max-post-bytes", "sc-max-each-post-bytes"},
		{"uplink-data-placement", "uplink-data-placement"},
		{"uplink-data-key", "uplink-data-key"},
		{"uplink-chunk-size", "uplink-chunk-size"},
		{"padding-bytes", "x-padding-bytes"},
		{"padding-obfs-mode", "x-padding-obfs-mode"},
		{"padding-placement", "x-padding-placement"},
		{"padding-key", "x-padding-key"},
		{"padding-header", "x-padding-header"},
		{"padding-method", "x-padding-method"},
		{"no-grpc-header", "no-grpc-header"},
		{"session-id-placement", "session-placement"},
		{"session-id-key", "session-key"},
		{"session-id-table", "session-table"},
		{"session-id-length", "session-length"},
		{"seq-placement", "seq-placement"},
		{"seq-key", "seq-key"},
	}
	for _, f := range xhttpSimpleFields {
		if v, exists := xhttp[f.clashKey]; exists && v != nil {
			text := anyToString(v)
			if text == "" {
				continue
			}
			formatted, err := formatLoonValue(text, false)
			if err != nil {
				return err
			}
			fmt.Fprintf(b, ",xhttp-%s=%s", f.loonKey, formatted)
		}
	}

	if reuse := mapAny(xhttp, "reuse-settings"); reuse != nil {
		xmuxFields := []struct {
			loonKey  string
			clashKey string
		}{
			{"xmux-max-concurrency", "max-concurrency"},
			{"xmux-max-connections", "max-connections"},
			{"xmux-max-reuse-times", "c-max-reuse-times"},
			{"xmux-http-max-requests", "h-max-request-times"},
			{"xmux-http-max-reusable-secs", "h-max-reusable-secs"},
			{"xmux-http-keepalive-secs", "h-keep-alive-period"},
		}
		for _, f := range xmuxFields {
			if v, exists := reuse[f.clashKey]; exists && v != nil {
				text := anyToString(v)
				if text == "" {
					continue
				}
				formatted, err := formatLoonValue(text, false)
				if err != nil {
					return err
				}
				fmt.Fprintf(b, ",xhttp-%s=%s", f.loonKey, formatted)
			}
		}
	}

	if headers := mapAny(xhttp, "headers"); headers != nil {
		keys := make([]string, 0, len(headers))
		for k := range headers {
			if strings.EqualFold(k, "host") {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			valStr := anyToString(headers[k])
			if valStr == "" {
				continue
			}
			formatted, err := formatLoonValue(fmt.Sprintf("%s: %s", k, valStr), true)
			if err != nil {
				return err
			}
			b.WriteString(",xhttp-header=")
			b.WriteString(formatted)
		}
	}
	return nil
}

func appendLoonShadowTLS(b *strings.Builder, proxy Proxy, raw map[string]any) error {
	if proxy.Plugin_opts == nil {
		return nil
	}
	password := mapString(proxy.Plugin_opts, "password")
	if password == "" {
		return nil
	}
	pwVal, err := formatLoonValue(password, false)
	if err != nil {
		return err
	}
	b.WriteString(",shadow-tls-password=")
	b.WriteString(pwVal)

	if host := mapString(proxy.Plugin_opts, "host"); host != "" {
		hostTok, err := formatLoonToken(host)
		if err != nil {
			return err
		}
		b.WriteString(",shadow-tls-sni=")
		b.WriteString(hostTok)
	}
	if ver, ok := rawInt(proxy.Plugin_opts, "version"); ok && ver > 0 {
		if ver < 2 {
			return fmt.Errorf("shadow-tls version %d is not supported by Loon", ver)
		}
		fmt.Fprintf(b, ",shadow-tls-version=%d", ver)
	}
	appendLoonTLSProfile(b, proxy, raw)

	alpnList := rawStringSlice(proxy.Plugin_opts, "alpn")
	if len(alpnList) == 0 {
		alpnList = proxy.Alpn
	}
	if err := appendLoonALPN(b, alpnList, nil); err != nil {
		return err
	}
	if udpPort, ok := rawInt(raw, "udp-port"); ok && udpPort > 0 {
		fmt.Fprintf(b, ",udp-port=%d", udpPort)
	}
	return nil
}

func appendLoonReality(b *strings.Builder, sni string, reality map[string]any) error {
	if sni != "" {
		tok, err := formatLoonToken(sni)
		if err != nil {
			return err
		}
		b.WriteString(",sni=")
		b.WriteString(tok)
	}
	if pbk := strings.TrimSpace(mapString(reality, "public-key")); pbk != "" {
		quoted, err := formatLoonQuoted(pbk)
		if err != nil {
			return err
		}
		b.WriteString(",public-key=")
		b.WriteString(quoted)
	}
	if sid := strings.TrimSpace(mapString(reality, "short-id")); sid != "" {
		tok, err := formatLoonToken(sid)
		if err != nil {
			return err
		}
		b.WriteString(",short-id=")
		b.WriteString(tok)
	}
	return nil
}

func appendLoonVlessEncryption(b *strings.Builder, encryption string) error {
	if encryption == "" || strings.EqualFold(encryption, "none") {
		return nil
	}
	parts := strings.Split(encryption, ".")
	if len(parts) < 4 {
		return fmt.Errorf("unsupported vless encryption format")
	}
	method, mode, rtt := parts[0], parts[1], parts[2]
	settings := parts[3:]
	if method != "mlkem768x25519plus" ||
		(mode != "native" && mode != "xorpub" && mode != "random") ||
		(rtt != "0rtt" && rtt != "1rtt") {
		return fmt.Errorf("unsupported vless encryption format")
	}
	keyIndex := -1
	for i, part := range settings {
		if !loonVlessPaddingGroupPattern.MatchString(part) {
			keyIndex = i
			break
		}
	}
	if keyIndex < 0 || settings[keyIndex] == "" {
		return fmt.Errorf("vless encryption missing public key")
	}
	padding := settings[:keyIndex]
	for i, group := range padding {
		m := loonVlessPaddingGroupPattern.FindStringSubmatch(group)
		prob, _ := strconv.Atoi(m[1])
		minLen, _ := strconv.Atoi(m[2])
		maxLen, _ := strconv.Atoi(m[3])
		if i == 0 && (prob != 100 || minLen < 35 || maxLen < 35) {
			return fmt.Errorf("invalid first vless encryption padding group")
		}
		if prob < 0 || prob > 100 || minLen < 0 || minLen > maxLen {
			return fmt.Errorf("invalid vless encryption padding group")
		}
	}
	pubKeys, err := formatLoonValue(strings.Join(settings[keyIndex:], "."), false)
	if err != nil {
		return err
	}
	fmt.Fprintf(b, ",encryption-mode=%s,encryption-rtt=%s,encryption-public-keys=%s", mode, rtt, pubKeys)
	if len(padding) > 0 {
		padVal, err := formatLoonValue(strings.Join(padding, "."), false)
		if err != nil {
			return err
		}
		b.WriteString(",encryption-padding=")
		b.WriteString(padVal)
	}
	return nil
}

func appendLoonOverTLS(b *strings.Builder, tls bool, raw map[string]any) {
	if tls {
		b.WriteString(",over-tls=true")
		return
	}
	if v, ok := rawBool(raw, "tls"); ok {
		fmt.Fprintf(b, ",over-tls=%t", v)
	}
}

func appendLoonSkipCertVerify(b *strings.Builder, proxy Proxy, raw map[string]any) error {
	if proxy.Skip_cert_verify {
		b.WriteString(",skip-cert-verify=true")
		return nil
	}
	if v, ok := rawBool(raw, "skip-cert-verify"); ok {
		fmt.Fprintf(b, ",skip-cert-verify=%t", v)
	}
	return nil
}

func appendLoonCertFingerprints(b *strings.Builder, proxy Proxy, raw map[string]any) error {
	fp := firstNonEmpty(proxy.Fingerprint, rawString(raw, "tls-fingerprint"), rawString(raw, "server-cert-fingerprint"))
	if fp != "" {
		tok, err := formatLoonToken(fp)
		if err != nil {
			return err
		}
		b.WriteString(",tls-cert-sha256=")
		b.WriteString(tok)
	}
	if pub := rawString(raw, "tls-pubkey-sha256"); pub != "" {
		tok, err := formatLoonToken(pub)
		if err != nil {
			return err
		}
		b.WriteString(",tls-pubkey-sha256=")
		b.WriteString(tok)
	}
	return nil
}

func appendLoonTLSProfile(b *strings.Builder, proxy Proxy, raw map[string]any) {
	if profile := loonTLSProfile(proxy, raw); profile != "" {
		b.WriteString(",tls-profile=")
		b.WriteString(profile)
	}
}

func loonTLSProfile(proxy Proxy, raw map[string]any) string {
	explicit := strings.TrimSpace(rawString(raw, "_loon_tls_profile"))
	if _, ok := loonTLSProfiles[explicit]; ok {
		return explicit
	}
	fp := strings.ToLower(strings.TrimSpace(proxy.Client_fingerprint))
	if proxy.Reality_opts != nil && isTruthyConfigValue(proxy.Reality_opts["support-x25519mlkem768"]) {
		if fp == "safari" || fp == "ios" {
			return "safari-ios-26"
		}
		return "chrome147"
	}
	switch fp {
	case "chrome":
		return "chrome"
	case "safari", "ios":
		return "safari-ios18"
	default:
		return ""
	}
}

func appendLoonALPN(b *strings.Builder, alpn []string, raw map[string]any) error {
	joined := loonALPN(alpn, raw)
	if joined == "" {
		return nil
	}
	quoted, err := formatLoonQuoted(joined)
	if err != nil {
		return err
	}
	b.WriteString(",alpn=")
	b.WriteString(quoted)
	return nil
}

func loonALPN(alpn []string, raw map[string]any) string {
	values := alpn
	if len(values) == 0 && raw != nil {
		values = rawStringSlice(raw, "alpn")
	}
	cleaned := make([]string, 0, len(values))
	for _, item := range values {
		for _, part := range strings.Split(item, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				cleaned = append(cleaned, trimmed)
			}
		}
	}
	return strings.Join(cleaned, ",")
}

func loonXHTTPALPN(alpn []string, raw map[string]any) string {
	joined := loonALPN(alpn, raw)
	if joined == "" {
		return ""
	}
	valid := make([]string, 0, 3)
	for _, item := range strings.Split(joined, ",") {
		switch item {
		case "http/1.1", "h2", "h3":
			valid = append(valid, item)
		}
	}
	return strings.Join(valid, ",")
}

func appendLoonFastOpen(b *strings.Builder, proxy Proxy, raw map[string]any) {
	if proxy.Tfo {
		b.WriteString(",fast-open=true")
		return
	}
	if v, ok := rawBool(raw, "tfo"); ok {
		fmt.Fprintf(b, ",fast-open=%t", v)
	}
}

func appendLoonTFO(b *strings.Builder, proxy Proxy, raw map[string]any) {
	if proxy.Tfo {
		b.WriteString(",tfo=true")
		return
	}
	if v, ok := rawBool(raw, "tfo"); ok {
		fmt.Fprintf(b, ",tfo=%t", v)
	}
}

func appendLoonBlockQuic(b *strings.Builder, raw map[string]any) {
	if v, ok := rawOnOffBool(raw, "block-quic"); ok {
		fmt.Fprintf(b, ",block-quic=%t", v)
	}
}

func appendLoonIPMode(b *strings.Builder, ipVersion string) {
	v := strings.TrimSpace(ipVersion)
	if v == "" {
		return
	}
	if mapped, ok := loonIPVersions[strings.ToLower(v)]; ok {
		b.WriteString(",ip-mode=")
		b.WriteString(mapped)
		return
	}
	if tok, err := formatLoonToken(v); err == nil && tok != "" {
		b.WriteString(",ip-mode=")
		b.WriteString(tok)
	}
}

func formatLoonVMessSecurity(cipher string) string {
	switch strings.ToLower(strings.TrimSpace(cipher)) {
	case "", "auto":
		return "auto"
	case "aes-128-gcm":
		return "aes-128-gcm"
	case "none":
		return "none"
	case "chacha20-poly1305", "chacha20-ietf-poly1305":
		return "chacha20-ietf-poly1305"
	default:
		return "auto"
	}
}

// loonServerPorts 将 mihomo/hy2 的 ports 字符串规范化为 Loon server-ports 语法。
// mihomo 允许逗号或斜杠分隔多段端口范围；Loon server-ports 要求逗号分隔的合法端口/范围。
// 遇到非法字符、分号、降序或越界端口时整体丢弃，避免破坏 Loon 配置解析。
func loonServerPorts(ports string) string {
	ports = strings.TrimSpace(ports)
	if ports == "" || strings.Contains(ports, ";") {
		return ""
	}
	ports = strings.ReplaceAll(ports, "/", ",")
	segments := strings.Split(ports, ",")
	normalized := make([]string, 0, len(segments))
	for _, seg := range segments {
		value, ok := normalizePortRange(seg)
		if !ok {
			return ""
		}
		normalized = append(normalized, value)
	}
	return strings.Join(normalized, ",")
}

func sanitizeLoonName(name, fallback string) string {
	cleaned := strings.NewReplacer("\r", " ", "\n", " ", "=", "-").Replace(name)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		cleaned = strings.TrimSpace(fallback)
	}
	return cleaned
}

func validateLoonServer(server string) (string, error) {
	server = strings.TrimSpace(server)
	if server == "" || strings.ContainsAny(server, ",\"\r\n \t") {
		return "", fmt.Errorf("invalid Loon server: %q", server)
	}
	return server, nil
}

func validateLoonPort(port int) (int, error) {
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid Loon port: %d", port)
	}
	return port, nil
}

func formatLoonValue(value string, quoted bool) (string, error) {
	if strings.ContainsAny(value, "\"\r\n") {
		return "", fmt.Errorf("unsupported characters in Loon option")
	}
	if quoted || value == "" || strings.ContainsAny(value, ", \t") {
		return `"` + value + `"`, nil
	}
	return value, nil
}

func formatLoonQuoted(value string) (string, error) {
	if strings.ContainsAny(value, "\"\r\n") {
		return "", fmt.Errorf("unsupported characters in Loon quoted value")
	}
	return `"` + value + `"`, nil
}

func formatLoonToken(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, ",\"\r\n \t") {
		return "", fmt.Errorf("invalid Loon token value: %q", value)
	}
	return value, nil
}

func hasLoonGeckoBase64Trigger(s string) bool {
	for _, r := range s {
		if r == '"' || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return true
		}
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func anyToString(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case bool:
		return strconv.FormatBool(val)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case uint64:
		return strconv.FormatUint(val, 10)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return fmt.Sprint(val)
	}
}

func firstStringFromAny(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []string:
		if len(val) > 0 {
			return val[0]
		}
	case []any:
		if len(val) > 0 {
			return anyToString(val[0])
		}
	}
	return ""
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return anyToString(v)
}

func mapAny(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	switch v := m[key].(type) {
	case map[string]any:
		return v
	case map[string]string:
		out := make(map[string]any, len(v))
		for k, s := range v {
			out[k] = s
		}
		return out
	default:
		return nil
	}
}

func lookupHeaderCaseInsensitive(headers map[string]any, target string) string {
	for k, v := range headers {
		if strings.EqualFold(k, target) {
			if s := firstStringFromAny(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func rawString(raw map[string]any, key string) string {
	if raw == nil {
		return ""
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(anyToString(v))
}

func rawBool(raw map[string]any, key string) (bool, bool) {
	if raw == nil {
		return false, false
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return false, false
	}
	switch val := v.(type) {
	case bool:
		return val, true
	case string:
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		}
	}
	return false, false
}

func rawOnOffBool(raw map[string]any, key string) (bool, bool) {
	if raw == nil {
		return false, false
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return false, false
	}
	switch val := v.(type) {
	case bool:
		return val, true
	case string:
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "on", "true":
			return true, true
		case "off", "false":
			return false, true
		}
	}
	return false, false
}

func rawInt(raw map[string]any, key string) (int, bool) {
	if raw == nil {
		return 0, false
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return 0, false
	}
	switch val := v.(type) {
	case int:
		return val, true
	case int64:
		return int(val), true
	case uint64:
		return int(val), true
	case float64:
		if val == float64(int(val)) {
			return int(val), true
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func rawStringSlice(raw map[string]any, key string) []string {
	if raw == nil {
		return nil
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	switch val := v.(type) {
	case []string:
		out := make([]string, 0, len(val))
		for _, s := range val {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if t := strings.TrimSpace(anyToString(item)); t != "" {
				out = append(out, t)
			}
		}
		return out
	case string:
		parts := strings.Split(val, ",")
		out := make([]string, 0, len(parts))
		for _, s := range parts {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
		return out
	default:
		return nil
	}
}

func rawIntSlice(raw map[string]any, key string) []int {
	if raw == nil {
		return nil
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	switch val := v.(type) {
	case []int:
		return append([]int(nil), val...)
	case []any:
		out := make([]int, 0, len(val))
		for _, item := range val {
			if n, err := strconv.Atoi(strings.TrimSpace(anyToString(item))); err == nil {
				out = append(out, n)
			}
		}
		return out
	default:
		return nil
	}
}
