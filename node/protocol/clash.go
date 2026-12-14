package protocol

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sublink/cache"
	"sublink/utils"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// FlexPort 是一个可以从 int 或 string 类型解析的端口类型
// 用于处理订阅源返回的 port 字段可能是 int 或 string 的情况
type FlexPort int

// UnmarshalYAML 实现 yaml.Unmarshaler 接口，支持从 int 或 string 解析
func (fp *FlexPort) UnmarshalYAML(value *yaml.Node) error {
	var intVal int
	if err := value.Decode(&intVal); err == nil {
		*fp = FlexPort(intVal)
		return nil
	}

	var strVal string
	if err := value.Decode(&strVal); err == nil {
		if strVal == "" {
			*fp = 0
			return nil
		}
		intVal, err := strconv.Atoi(strVal)
		if err != nil {
			return fmt.Errorf("无法将端口 '%s' 转换为整数: %w", strVal, err)
		}
		*fp = FlexPort(intVal)
		return nil
	}

	return fmt.Errorf("无法解析端口值")
}

// MarshalYAML 实现 yaml.Marshaler 接口，始终输出为 int
func (fp FlexPort) MarshalYAML() (any, error) {
	return int(fp), nil
}

// Int 返回端口的 int 值
func (fp FlexPort) Int() int {
	return int(fp)
}

// IsZero lets YAML omitempty suppress absent ports for protocols that use
// alternative port fields such as Mieru port-range.
func (fp FlexPort) IsZero() bool {
	return fp == 0
}

// Mbps 是 Clash 兼容的带宽数值类型。
// 兼容 provider 里把 up/down 之类字段写成 "11 Mbps" 这种字符串的情况，但序列化时仍输出整数。
type Mbps int

var bandwidthRatePattern = regexp.MustCompile(`^(\d+)\s*([KMGTkmgt]?)([Bb])ps$`)

// UnmarshalYAML 支持把带宽字段解析为整数、裸数字字符串或标准速率字符串。
// 这里保留对 Hysteria/Hysteria2 兼容格式的支持，但拒绝非标准后缀，避免把非法带宽静默降级。
func (m *Mbps) UnmarshalYAML(value *yaml.Node) error {
	var intVal int
	if err := value.Decode(&intVal); err == nil {
		*m = Mbps(intVal)
		return nil
	}

	var strVal string
	if err := value.Decode(&strVal); err != nil {
		return fmt.Errorf("无法解析带宽值")
	}
	strVal = strings.TrimSpace(strVal)
	if strVal == "" {
		*m = 0
		return nil
	}
	if directVal, err := strconv.Atoi(strVal); err == nil {
		*m = Mbps(directVal)
		return nil
	}
	matches := bandwidthRatePattern.FindStringSubmatch(strVal)
	if matches == nil {
		return fmt.Errorf("无法解析带宽值 %q", strVal)
	}
	base, err := strconv.Atoi(matches[1])
	if err != nil {
		return fmt.Errorf("无法将带宽值 %q 转换为整数: %w", strVal, err)
	}
	switch strings.ToUpper(matches[2]) {
	case "", "M":
		*m = Mbps(base)
		return nil
	case "G":
		*m = Mbps(base * 1000)
		return nil
	case "T":
		*m = Mbps(base * 1000 * 1000)
		return nil
	case "K":
		return fmt.Errorf("带宽值 %q 使用了 Kbps 单位，无法无损转换为 Mbps", strVal)
	default:
		return fmt.Errorf("无法解析带宽值 %q", strVal)
	}
}

// MarshalYAML 始终把带宽写成整数，避免把内部类型泄漏成字符串。
func (m Mbps) MarshalYAML() (any, error) {
	return int(m), nil
}

type Proxy struct {
	Name                  string         `yaml:"name,omitempty"`                        // 节点名称
	Type                  string         `yaml:"type,omitempty"`                        // 代理类型 (ss, vmess, trojan, etc.)
	Server                string         `yaml:"server,omitempty"`                      // 服务器地址
	Port                  FlexPort       `yaml:"port,omitempty"`                        // 服务器端口
	PortRange             string         `yaml:"port-range,omitempty"`                  // 端口范围 (Mieru)
	Ports                 string         `yaml:"ports,omitempty"`                       // hysteria2端口跳跃
	HopInterval           int            `yaml:"hop-interval,omitempty"`                // hysteria2端口跳跃间隔 (秒)
	Transport             string         `yaml:"transport,omitempty"`                   // 传输协议 (Mieru TCP/UDP)
	Cipher                string         `yaml:"cipher,omitempty"`                      // 加密方式
	Username              string         `yaml:"username,omitempty"`                    // 用户名 (socks5 等)
	Password              string         `yaml:"password,omitempty"`                    // 密码
	Multiplexing          string         `yaml:"multiplexing,omitempty"`                // Mieru 多路复用级别
	TrafficPattern        string         `yaml:"traffic-pattern,omitempty"`             // Mieru 流量模式
	Client_fingerprint    string         `yaml:"client-fingerprint,omitempty"`          // 客户端指纹 (uTLS)
	Fingerprint           string         `yaml:"fingerprint,omitempty"`                 // 服务端证书 SHA-256 指纹
	Tfo                   bool           `yaml:"tfo,omitempty"`                         // TCP Fast Open
	Udp                   bool           `yaml:"udp,omitempty"`                         // 是否启用 UDP
	Skip_cert_verify      bool           `yaml:"skip-cert-verify,omitempty"`            // 跳过证书验证
	Tls                   bool           `yaml:"tls,omitempty"`                         // 是否启用 TLS
	Servername            string         `yaml:"servername,omitempty"`                  // TLS SNI
	Flow                  string         `yaml:"flow,omitempty"`                        // 流控 (xtls-rprx-vision 等)
	AlterId               string         `yaml:"alterId,omitempty"`                     // VMess AlterId
	Network               string         `yaml:"network,omitempty"`                     // 传输协议 (ws, grpc, etc.)
	Reality_opts          map[string]any `yaml:"reality-opts,omitempty"`                // Reality 选项
	Ws_opts               map[string]any `yaml:"ws-opts,omitempty"`                     // WebSocket 选项
	Grpc_opts             map[string]any `yaml:"grpc-opts,omitempty"`                   // gRPC 选项
	Auth_str              string         `yaml:"auth-str,omitempty"`                    // Hysteria 认证字符串
	Auth                  string         `yaml:"auth,omitempty"`                        // 认证信息
	Up                    Mbps           `yaml:"up,omitempty"`                          // 上行带宽限制
	Down                  Mbps           `yaml:"down,omitempty"`                        // 下行带宽限制
	AnyTLSIdleCheck       int            `yaml:"idle-session-check-interval,omitempty"` // AnyTLS 空闲会话检查间隔
	AnyTLSIdleTimeout     int            `yaml:"idle-session-timeout,omitempty"`        // AnyTLS 空闲会话超时时间
	AnyTLSMinIdle         int            `yaml:"min-idle-session,omitempty"`            // AnyTLS 最小空闲会话数
	Up_Speed              Mbps           `yaml:"up-speed,omitempty"`                    // 上行带宽限制兼容stash
	Down_Speed            Mbps           `yaml:"down-speed,omitempty"`                  // 下行带宽限制兼容stash
	Alpn                  []string       `yaml:"alpn,omitempty"`                        // ALPN
	Sni                   string         `yaml:"sni,omitempty"`                         // SNI
	Obfs                  string         `yaml:"obfs,omitempty"`                        // 混淆模式 (SSR/Hysteria2)
	Obfs_password         string         `yaml:"obfs-password,omitempty"`               // 混淆密码
	Psk                   string         `yaml:"psk,omitempty"`                         // Snell 预共享密钥
	Obfs_opts             map[string]any `yaml:"obfs-opts,omitempty"`                   // Snell 混淆选项 (mode/host)
	Protocol              string         `yaml:"protocol,omitempty"`                    // SSR 协议
	ProtocolParam         string         `yaml:"protocol-param,omitempty"`              // SSR 协议参数
	ObfsParam             string         `yaml:"obfs-param,omitempty"`                  // SSR 混淆参数
	Uuid                  string         `yaml:"uuid,omitempty"`                        // UUID (VMess/VLESS)
	Peer                  string         `yaml:"peer,omitempty"`                        // Peer (Hysteria)
	Congestion_controller string         `yaml:"congestion-controller,omitempty"`       // 拥塞控制 (Tuic)
	Udp_relay_mode        string         `yaml:"udp-relay-mode,omitempty"`              // UDP 转发模式 (Tuic)
	Disable_sni           bool           `yaml:"disable-sni,omitempty"`                 // 禁用 SNI (Tuic)
	Dialer_proxy          string         `yaml:"dialer-proxy,omitempty"`                // 前置代理
	// 通用 BasicOption 字段（mihomo 所有出站共用的连接层选项）
	Mptcp          bool   `yaml:"mptcp,omitempty"`          // 是否启用 MPTCP
	Interface_name string `yaml:"interface-name,omitempty"` // 绑定的本地网卡名称
	Routing_mark   int    `yaml:"routing-mark,omitempty"`   // Linux fwmark 路由标记
	Ip_version     string `yaml:"ip-version,omitempty"`     // IP 版本偏好 (dual/ipv4/ipv6/ipv4-prefer/ipv6-prefer)
	// SS 插件字段
	Plugin      string         `yaml:"plugin,omitempty"`      // SS 插件名称
	Plugin_opts map[string]any `yaml:"plugin-opts,omitempty"` // SS 插件选项
	// WireGuard 特有字段
	Private_key    string   `yaml:"private-key,omitempty"`    // WireGuard 私钥
	Public_key     string   `yaml:"public-key,omitempty"`     // WireGuard 公钥
	Pre_shared_key string   `yaml:"pre-shared-key,omitempty"` // WireGuard 预共享密钥（可选）
	Ip             string   `yaml:"ip,omitempty"`             // WireGuard 客户端 IPv4
	Ipv6           string   `yaml:"ipv6,omitempty"`           // WireGuard 客户端 IPv6
	Mtu            int      `yaml:"mtu,omitempty"`            // MTU 值
	Reserved       []int    `yaml:"reserved,omitempty"`       // 保留字段
	Allowed_ips    []string `yaml:"allowed-ips,omitempty"`    // 允许的 IP 段
	Version        int      `yaml:"version,omitempty"`        // 版本
	Token          string   `yaml:"token,omitempty"`          // Tuic 令牌v4
	// VLESS 特有字段
	Encryption      string         `yaml:"encryption,omitempty"`
	Packet_encoding string         `yaml:"packet-encoding,omitempty"` // VLESS packet-encoding (xudp/packetaddr)
	H2_opts         map[string]any `yaml:"h2-opts,omitempty"`         // HTTP/2 传输层选项
	Http_opts       map[string]any `yaml:"http-opts,omitempty"`       // HTTP 传输层选项
	XHTTP_opts      map[string]any `yaml:"xhttp-opts,omitempty"`
	ECH_opts        map[string]any `yaml:"ech-opts,omitempty"`
	ClashExtra      yaml.Node      `yaml:"-"`          // 导入时未被模型识别的 Clash 顶层属性
	PurityTier      string         `yaml:"-" json:"-"` // 运行时纯净度档位（仅服务端策略组展开，不输出到 YAML）
	PurityScore     int            `yaml:"-" json:"-"` // 运行时综合纯净度分（仅服务端策略组展开，不输出到 YAML）
	LinkCountry     string         `yaml:"-" json:"-"` // 运行时落地国家代码（仅服务端策略组展开，不输出到 YAML）
	QualityStatus   string         `yaml:"-" json:"-"` // 运行时质量检测状态（仅服务端策略组展开，不输出到 YAML）
	IsResidential   bool           `yaml:"-" json:"-"` // 运行时住宅属性（仅服务端策略组展开，不输出到 YAML）
	IsBroadcast     bool           `yaml:"-" json:"-"` // 运行时广播属性（仅服务端策略组展开，不输出到 YAML）
}

func sanitizeCertificateFingerprint(fingerprint string) string {
	fingerprint = strings.ReplaceAll(fingerprint, ":", "")
	fingerprint = strings.ReplaceAll(fingerprint, "-", "")
	if len(fingerprint) != 64 {
		return ""
	}
	for _, c := range fingerprint {
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return ""
	}
	fingerprint = strings.ToLower(fingerprint)
	return fingerprint
}

type ProxyGroup struct {
	Proxies []string `yaml:"proxies"`
}
type Config struct {
	Proxies      []Proxy      `yaml:"proxies"`
	Proxy_groups []ProxyGroup `yaml:"proxy-groups"`
}

const (
	// PuritySANonHKPlaceholder 服务端策略组占位符：展开为非锁区（排除 HK/MO/CN/RU）的 S -> A 档纯节点列表。
	PuritySANonHKPlaceholder = "__PURITY_SA_NON_HK__"
	// PuritySAPlaceholder 服务端策略组占位符：展开为不限地区的 S -> A 档纯节点列表。
	PuritySAPlaceholder = "__PURITY_SA__"
	// PurityUnder30NonHKPlaceholder 服务端策略组占位符：展开为非锁区（排除 HK/MO/CN/RU）的 <30 分高纯节点（家宽 -> 原生 -> 其余<30分 升序）。
	PurityUnder30NonHKPlaceholder = "__PURITY_UNDER30_NON_HK__"
	// PurityUnder30Placeholder 服务端策略组占位符：展开为不限地区的 <30 分高纯节点（家宽 -> 原生 -> 其余<30分 升序）。
	PurityUnder30Placeholder = "__PURITY_UNDER30__"

	defaultPurityFallbackSelectGroup = "🚩 节点选择"
)

var (
	geoBlockedWordPattern   = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:hk|hkg|hkt|hkbn|hgc|cmhk|mo|mac|ru|rus)(?:[^a-z]|$)`)
	geoBlockedNameFragments = []string{
		"香港", "🇭🇰",
		"深港", "广港", "廣港", "沪港", "滬港", "莞港", "京港", "穗港", "粤港", "粵港", "中港",
		"澳门", "澳門", "🇲🇴",
		"中国大陆", "中國大陸", "中国内地", "中國內地",
		"俄罗斯", "俄羅斯", "🇷🇺",
	}
)

// 代理链接的结构体
type Urls struct {
	Url             string
	DialerProxyName string
	ClashExtra      string
	PurityTier      string
	PurityScore     int
	LinkCountry     string
	QualityStatus   string
	IsResidential   bool
	IsBroadcast     bool
}

// 删除opts中的空值
func DeleteOpts(opts map[string]any) {
	for k, v := range opts {
		switch v := v.(type) {
		case string:
			if v == "" {
				delete(opts, k)
			}
		case map[string]any:
			DeleteOpts(v)
			if len(v) == 0 {
				delete(opts, k)
			}
		}
	}
}
func convertToInt(value any) (int, error) {
	switch v := value.(type) {
	case int:
		return v, nil
	case float64:
		return int(v), nil
	case string:
		return strconv.Atoi(v)
	default:
		return 0, fmt.Errorf("unexpected type %T", v)
	}
}

func isTruthyConfigValue(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		}
	}

	return false
}

// shouldPreserveProxyGroup 判断代理组是否应保留模板原始语义，而不是在服务端展开成固定节点列表。
func shouldPreserveProxyGroup(proxyGroup map[string]any) bool {
	for _, field := range []string{"include-all", "include-all-proxies", "include-all-providers"} {
		if isTruthyConfigValue(proxyGroup[field]) {
			return true
		}
	}

	// Provider 组和自动匹配组由客户端在运行时解析，不能在服务端展开为固定节点列表。
	for _, field := range []string{"use", "filter", "exclude-filter", "exclude-type", "expected-status"} {
		if _, exists := proxyGroup[field]; exists {
			return true
		}
	}

	return false
}

// convertSSPluginOpts 将 SsPlugin 转换为 Clash 格式的 plugin-opts
// 根据不同插件类型生成对应的配置
func convertSSPluginOpts(plugin SsPlugin) map[string]any {
	if plugin.Name == "" {
		return nil
	}

	opts := make(map[string]any)

	// 从结构体字段读取值
	if plugin.Mode != "" {
		opts["mode"] = plugin.Mode
	}
	if plugin.Host != "" {
		opts["host"] = plugin.Host
	}
	if plugin.Path != "" {
		opts["path"] = plugin.Path
	}
	if plugin.Tls {
		opts["tls"] = true
	}
	if plugin.Mux {
		opts["mux"] = true
	}
	if plugin.Password != "" {
		opts["password"] = plugin.Password
	}
	if plugin.Version > 0 {
		opts["version"] = plugin.Version
	}

	if len(opts) == 0 {
		return nil
	}
	return opts
}

// LinkToProxy 将单个节点链接转换为 Proxy 结构体
// 支持 ss, ssr, trojan, vmess, vless, hysteria, hysteria2, tuic, anytls, socks5, http, https 等协议
func LinkToProxy(link Urls, config OutputConfig) (Proxy, error) {
	protocol := detectProtocol(link.Url)
	if protocol == nil {
		return Proxy{}, fmt.Errorf("unsupported scheme: %s", strings.ToLower(strings.Split(link.Url, "://")[0]))
	}
	proxyCapable, ok := protocol.(ProxyCapable)
	if !ok {
		return Proxy{}, fmt.Errorf("protocol %s does not support proxy export", protocol.Name())
	}
	proxy, err := proxyCapable.ToProxy(link, config)
	if err != nil {
		return Proxy{}, err
	}
	if err := ApplyClashExtra(&proxy, link.ClashExtra); err != nil {
		return Proxy{}, err
	}
	proxy.PurityTier = link.PurityTier
	proxy.PurityScore = link.PurityScore
	proxy.LinkCountry = link.LinkCountry
	proxy.QualityStatus = link.QualityStatus
	proxy.IsResidential = link.IsResidential
	proxy.IsBroadcast = link.IsBroadcast
	return proxy, nil
}

// isValidClashTLSServerName 检查 Clash/mihomo 导出时的 TLS SNI/Servername 是否合法。
// 空字符串表示未显式设置，允许通过；拒绝非法 UTF-8、控制字符、不可打印字符、空白字符以及带协议头的 URL。
func isValidClashTLSServerName(s string) bool {
	if s == "" {
		return true
	}
	if !utf8.ValidString(s) || strings.Contains(s, "://") {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// EncodeClash 用于生成 Clash 配置文件
// 输入: 节点链接列表, SQL配置
// 输出: Clash 配置文件的 YAML 字节流
func EncodeClash(urls []Urls, config OutputConfig) ([]byte, error) {
	// 传入urls，解析urls，生成proxys
	// yamlfile 为模板文件
	var proxys []Proxy
	// skipped 记录因 SNI/Servername 非法而被移除的节点名，交给 decodeClash 统一清理代理组和 dialer-proxy 引用
	skipped := make(map[string]bool)

	for _, link := range urls {
		proxy, err := LinkToProxy(link, config)
		if err != nil {
			utils.Error("链接转换失败: %s", err.Error())
			continue
		}
		if !isValidClashTLSServerName(proxy.Sni) {
			utils.Warn("跳过包含非法 SNI 的节点: %s (sni=%q)", proxy.Name, proxy.Sni)
			skipped[proxy.Name] = true
			continue
		}
		if !isValidClashTLSServerName(proxy.Servername) {
			utils.Warn("跳过包含非法 Servername 的节点: %s (servername=%q)", proxy.Name, proxy.Servername)
			skipped[proxy.Name] = true
			continue
		}
		proxys = append(proxys, proxy)
	}

	// 根据配置执行 Host 替换
	if config.ReplaceServerWithHost && len(config.HostMap) > 0 {
		for i := range proxys {
			if ip, exists := config.HostMap[proxys[i].Server]; exists {
				proxys[i].Server = ip
			}
		}
	}

	// 生成Clash配置文件
	return decodeClash(proxys, config.Clash, skipped, config.CustomProxyGroups)
}

// DecodeClash 用于解析 Clash 配置文件并合并新节点
// proxys: 新增的节点列表
// yamlfile: 模板文件路径或 URL
// customGroups: 自定义代理组列表（可选，由链式代理规则生成）
func DecodeClash(proxys []Proxy, yamlfile string, customGroups ...[]CustomProxyGroup) ([]byte, error) {
	return decodeClash(proxys, yamlfile, nil, customGroups...)
}

// decodeClash 是 DecodeClash 的实现。
// removed: 调用方已移除的节点名（例如 SNI 非法），从代理组和 dialer-proxy 引用中统一清理。
func decodeClash(proxys []Proxy, yamlfile string, removed map[string]bool, customGroups ...[]CustomProxyGroup) ([]byte, error) {
	// 读取 YAML 文件
	var data []byte
	var err error
	if strings.Contains(yamlfile, "://") {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, yamlfile, nil)
		if err != nil {
			utils.Error("http.Get error: %v", err)
			return nil, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			utils.Error("http.Get error: %v", err)
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		data, err = io.ReadAll(resp.Body)
		if err != nil {
			utils.Error("error: %v", err)
			return nil, err
		}
	} else {
		// 优先从缓存读取模板内容（本地文件使用缓存）
		filename := filepath.Base(yamlfile)
		if cached, ok := cache.GetTemplateContent(filename); ok {
			data = []byte(cached)
		} else {
			data, err = os.ReadFile(yamlfile)
			if err != nil {
				utils.Error("error: %v", err)
				return nil, err
			}
			// 写入缓存
			cache.SetTemplateContent(filename, string(data))
		}
	}
	// yaml.v3 解析 CRLF 注释会多出空行；只处理 UTF-8，避免误改 UTF-16 字符。
	if bytes.Contains(data, []byte("\r\n")) && utf8.Valid(data) {
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	// 空模板没有文档节点，按原来的 map 解码逻辑作为空配置处理。
	if document.Kind == 0 {
		document.Kind, document.Tag = yaml.MappingNode, "!!map"
	}
	// config 沿用原来的合并逻辑，document 保留注释和顺序；修改时同步更新两者。
	config := make(map[string]any)
	err = document.Decode(&config)
	if err != nil {
		utils.Error("error: %v", err)
		return nil, err
	}

	root := &document
	if document.Kind == yaml.DocumentNode {
		root = document.Content[0]
	}
	root.Kind, root.Tag, root.Value = yaml.MappingNode, "!!map", ""
	proxyNodes, err := clashSequence(root, "proxies", config["proxies"])
	if err != nil {
		return nil, err
	}
	groupNodes, err := clashSequence(root, "proxy-groups", config["proxy-groups"])
	if err != nil {
		return nil, err
	}

	// 检查 "proxies" 键是否存在于 config 中
	proxies, ok := config["proxies"].([]any)
	if !ok {
		// 如果 "proxies" 键不存在，创建一个新的切片
		proxies = []any{}
	}
	// 定义一个代理列表名字
	ProxiesNameList := []string{}
	// 添加新代理
	skipped := make(map[string]bool, len(removed))
	for name := range removed {
		skipped[name] = true
	}
	outbounds := make([]Proxy, 0, len(proxys))
	outbounds = append(outbounds, proxys...)
	// 通过 dialer-proxy 依赖已移除节点的节点也必须移除，否则 mihomo 会拒绝整个配置；依赖可能是多级的，循环直到不再变化
	for changed := len(skipped) > 0; changed; {
		changed = false
		outbounds = slices.DeleteFunc(outbounds, func(p Proxy) bool {
			if p.Dialer_proxy == "" || !skipped[p.Dialer_proxy] {
				return false
			}
			utils.Warn("跳过依赖已移除前置代理的节点: %s (dialer-proxy=%q)", p.Name, p.Dialer_proxy)
			skipped[p.Name] = true
			changed = true
			return true
		})
	}
	for _, outbound := range outbounds {
		ProxiesNameList = append(ProxiesNameList, outbound.Name)
		proxies = append(proxies, outbound)
		if err := appendClashItem(proxyNodes, outbound); err != nil {
			return nil, err
		}
	}
	puritySANames, puritySANonHKNames := buildPurityProxyLists(outbounds)
	purityUnder30Names, purityUnder30NonHKNames := buildUnder30PurityProxyLists(outbounds)
	// proxies = append(proxies, newProxy)
	config["proxies"] = proxies
	// 往ProxyGroup中插入代理列表
	proxyGroups, ok := config["proxy-groups"].([]any)
	if !ok {
		proxyGroups = []any{}
	}

	// 插入自定义代理组（在模板组之后）
	// 使用 _custom_group 标记来标识自定义代理组，后续循环时跳过节点追加
	if len(customGroups) > 0 && len(customGroups[0]) > 0 {
		for _, cg := range customGroups[0] {
			// 构建代理组 map
			members := cg.Proxies
			if len(skipped) > 0 {
				members = slices.DeleteFunc(slices.Clone(members), func(name string) bool { return skipped[name] })
				if len(cg.Proxies) > 0 && len(members) == 0 {
					members = []string{"REJECT"}
				}
			}
			groupMap := map[string]any{
				"name":          cg.Name,
				"type":          cg.Type,
				"proxies":       members,
				"_custom_group": true, // 标记为自定义代理组，不追加所有节点
			}

			// 根据组类型添加相应配置
			switch cg.Type {
			case "url-test", "fallback":
				// url-test 和 fallback 类型需要 url、interval、tolerance
				if cg.URL != "" {
					groupMap["url"] = cg.URL
				} else {
					groupMap["url"] = "http://www.gstatic.com/generate_204"
				}
				if cg.Interval > 0 {
					groupMap["interval"] = cg.Interval
				} else {
					groupMap["interval"] = 300 // 默认 300 秒
				}
				if cg.Tolerance > 0 {
					groupMap["tolerance"] = cg.Tolerance
				} else {
					groupMap["tolerance"] = 50 // 默认 50 毫秒
				}

			case "load-balance":
				// load-balance 类型需要 url、interval、strategy
				if cg.URL != "" {
					groupMap["url"] = cg.URL
				} else {
					groupMap["url"] = "http://www.gstatic.com/generate_204"
				}
				if cg.Interval > 0 {
					groupMap["interval"] = cg.Interval
				} else {
					groupMap["interval"] = 300 // 默认 300 秒
				}
				if cg.Strategy != "" {
					groupMap["strategy"] = cg.Strategy
				} else {
					groupMap["strategy"] = "consistent-hashing" // 默认一致性哈希
				}
			}

			proxyGroups = append(proxyGroups, groupMap)
		}
	}

	for i, pg := range proxyGroups {
		proxyGroup, ok := pg.(map[string]any)
		if !ok {
			continue
		}

		// 新组直接编码；模板组只更新成员列表，保留其余字段的注释和顺序。
		var membersNode *yaml.Node
		members, _ := proxyGroup["proxies"].([]any)
		// 过滤在下方几个 continue 之前：即使不追加节点，也可能需要同步删除成员。
		needsMembers := len(skipped) > 0 && len(members) > 0 || proxyGroup["type"] != "relay" && proxyGroup["_custom_group"] != true && !shouldPreserveProxyGroup(proxyGroup)
		if i < len(groupNodes.Content) && needsMembers {
			groupNode := groupNodes.Content[i]
			if groupNode.Kind == yaml.AliasNode {
				if err := replaceClashNode(groupNode, proxyGroup); err != nil {
					return nil, err
				}
			}
			membersNode, err = clashSequence(groupNode, "proxies", proxyGroup["proxies"])
			if err != nil {
				return nil, err
			}
		}

		if len(skipped) > 0 && len(members) > 0 {
			if membersNode != nil {
				index := 0
				membersNode.Content = slices.DeleteFunc(membersNode.Content, func(entry *yaml.Node) bool {
					name, _ := members[index].(string)
					index++
					if !skipped[name] {
						return false
					}
					keepClashComment(membersNode, entry)
					return true
				})
			}
			filtered := slices.DeleteFunc(members, func(entry any) bool {
				name, _ := entry.(string)
				return skipped[name]
			})
			if len(members) > 0 && len(filtered) == 0 && !shouldPreserveProxyGroup(proxyGroup) {
				filtered = []any{"REJECT"}
				if membersNode != nil {
					membersNode.Content = clashMemberNodes([]string{"REJECT"})
				}
			}
			proxyGroup["proxies"] = filtered
		}

		// 链式代理不处理
		if proxyGroup["type"] == "relay" {
			continue
		}

		// 自定义代理组（由链式代理规则生成）已有自己的节点列表，跳过节点追加
		if isCustom, ok := proxyGroup["_custom_group"].(bool); ok && isCustom {
			// 删除内部标记，避免输出到配置文件
			delete(proxyGroup, "_custom_group")
			proxyGroups[i] = proxyGroup
			continue
		}

		// include-all、use/filter 等自动匹配组应保持模板原意，不能强行展开为固定节点列表。
		if shouldPreserveProxyGroup(proxyGroup) {
			continue
		}

		// 获取现有的 proxies 列表
		var existingProxies []any
		if proxyGroup["proxies"] != nil {
			existingProxies, _ = proxyGroup["proxies"].([]any)
		}

		// 检查是否包含占位符（__ALL_PROXIES__ / __PURITY_SA_* / __PURITY_UNDER30_*）
		hasAllPlaceholder := false
		hasPurityPlaceholder := false
		for _, proxy := range existingProxies {
			proxyStr, ok := proxy.(string)
			if !ok {
				continue
			}
			switch proxyStr {
			case "__ALL_PROXIES__":
				hasAllPlaceholder = true
			case PuritySANonHKPlaceholder, PuritySAPlaceholder, PurityUnder30NonHKPlaceholder, PurityUnder30Placeholder:
				hasPurityPlaceholder = true
			}
		}

		if hasAllPlaceholder || hasPurityPlaceholder {
			var newProxies []any
			var newNodes []*yaml.Node
			seenInGroup := make(map[string]bool, len(existingProxies))

			for idx, entry := range existingProxies {
				var srcNode *yaml.Node
				if membersNode != nil && idx < len(membersNode.Content) {
					srcNode = membersNode.Content[idx]
				}

				entryStr, isStr := entry.(string)
				var expandList []string
				isPlaceholder := false
				if isStr {
					switch entryStr {
					case "__ALL_PROXIES__":
						expandList = ProxiesNameList
						isPlaceholder = true
					case PuritySANonHKPlaceholder:
						expandList = puritySANonHKNames
						isPlaceholder = true
					case PuritySAPlaceholder:
						expandList = puritySANames
						isPlaceholder = true
					case PurityUnder30NonHKPlaceholder:
						expandList = purityUnder30NonHKNames
						isPlaceholder = true
					case PurityUnder30Placeholder:
						expandList = purityUnder30Names
						isPlaceholder = true
					}
				}

				if !isPlaceholder {
					if isStr {
						seenInGroup[entryStr] = true
					}
					newProxies = append(newProxies, entry)
					if srcNode != nil {
						newNodes = append(newNodes, srcNode)
					}
					continue
				}

				deduped := make([]string, 0, len(expandList))
				for _, name := range expandList {
					if name == "" || seenInGroup[name] {
						continue
					}
					seenInGroup[name] = true
					deduped = append(deduped, name)
					newProxies = append(newProxies, name)
				}
				if membersNode != nil {
					inserted := clashMemberNodes(deduped)
					if len(inserted) > 0 {
						if srcNode != nil {
							inserted[0].HeadComment, inserted[0].LineComment = srcNode.HeadComment, srcNode.LineComment
							inserted[len(inserted)-1].FootComment = srcNode.FootComment
						}
						newNodes = append(newNodes, inserted...)
					} else if srcNode != nil {
						keepClashComment(membersNode, srcNode)
					}
				}
			}

			if membersNode != nil {
				membersNode.Content = newNodes
			}

			// 防空组崩溃兜底：mihomo 不接受空 proxies 列表
			if len(newProxies) == 0 {
				fallback := "REJECT"
				if hasPurityPlaceholder {
					currentName, _ := proxyGroup["name"].(string)
					switch {
					case hasNamedProxyGroup(proxyGroups, defaultPurityFallbackSelectGroup, currentName):
						fallback = defaultPurityFallbackSelectGroup
					case len(ProxiesNameList) == 0 && len(skipped) > 0:
						fallback = "REJECT"
					default:
						fallback = "DIRECT"
					}
				}
				newProxies = []any{fallback}
				if membersNode != nil {
					membersNode.Content = clashMemberNodes([]string{fallback})
				}
			}
			proxyGroup["proxies"] = newProxies
			proxyGroups[i] = proxyGroup
			continue
		}

		// 原有逻辑：只有当 proxies 列表为空时才追加所有节点
		// 如果已有 proxies（组引用如 🚀 节点选择、DIRECT 等），保持不变
		if len(existingProxies) == 0 {
			// 没有任何 proxies，追加所有节点
			var validProxies []any
			for _, newProxy := range ProxiesNameList {
				validProxies = append(validProxies, newProxy)
			}
			// 如果仍然为空，插入后备：节点全部被过滤时使用 REJECT，避免流量绕过代理直连；否则保持原有的 DIRECT
			if len(validProxies) == 0 {
				if len(skipped) > 0 {
					validProxies = append(validProxies, "REJECT")
				} else {
					validProxies = append(validProxies, "DIRECT")
				}
			}
			if membersNode != nil {
				for _, member := range validProxies {
					if err := appendClashItem(membersNode, member); err != nil {
						return nil, err
					}
				}
			}
			proxyGroup["proxies"] = validProxies
			proxyGroups[i] = proxyGroup
		}
		// 已有 proxies 的组保持不变
	}

	config["proxy-groups"] = proxyGroups

	// 模板组与节点树按下标对应；自定义组追加在末尾，只需编码新增的组。
	for _, group := range proxyGroups[len(groupNodes.Content):] {
		if err := appendClashItem(groupNodes, group); err != nil {
			return nil, err
		}
	}

	// 将修改后的内容写回文件
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&document); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func appendClashItem(list *yaml.Node, value any) error {
	var item yaml.Node
	if err := item.Encode(value); err != nil {
		return err
	}
	list.Content = append(list.Content, &item)
	return nil
}

// 只在字段不存在或不是本地列表（如 YAML 别名）时，用解析后的值初始化列表。
func clashSequence(mapping *yaml.Node, key string, value any) (*yaml.Node, error) {
	var field *yaml.Node
	for i := 0; i < len(mapping.Content); i += 2 {
		k, v := mapping.Content[i], mapping.Content[i+1]
		if k.Value != key {
			continue
		}
		// []/null 后的行注释挂在值节点上；转为块式列表前挪到键上，避免落到下一个字段。
		if (v.Kind == yaml.ScalarNode || v.Kind == yaml.SequenceNode && len(v.Content) == 0) && k.LineComment == "" {
			k.LineComment, v.LineComment = v.LineComment, ""
		}
		if v.Kind == yaml.SequenceNode {
			if len(v.Content) == 0 {
				v.Style &^= yaml.FlowStyle
			}
			return v, nil
		}
		field = v
		break
	}
	if field == nil {
		field = new(yaml.Node)
		mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, field)
	}
	items, _ := value.([]any)
	if err := replaceClashNode(field, items); err != nil {
		return nil, err
	}
	field.Style = 0 // 新建的列表用块样式，已有行内列表保持原样。
	return field, nil
}

func replaceClashNode(node *yaml.Node, value any) error {
	var next yaml.Node
	if err := next.Encode(value); err != nil {
		return err
	}
	next.HeadComment, next.LineComment, next.FootComment = node.HeadComment, node.LineComment, node.FootComment
	next.Anchor = node.Anchor
	*node = next
	return nil
}

func keepClashComment(list, entry *yaml.Node) {
	for _, note := range []string{entry.HeadComment, entry.LineComment, entry.FootComment} {
		if note != "" {
			// 列表尾注释可能被 yaml.v3 移到后续空列表前，导致无效 YAML；移除成员的注释放在列表开头。
			list.HeadComment = strings.TrimSpace(list.HeadComment + "\n" + note)
		}
	}
}

func clashMemberNodes(names []string) []*yaml.Node {
	nodes := make([]*yaml.Node, 0, len(names))
	for _, name := range names {
		nodes = append(nodes, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name})
	}
	return nodes
}

// isGeoBlockedForPurity 判断节点是否属于 AI/TikTok 锁区（HK/MO/CN/RU）：
// 国家代码命中 HK/MO/CN/RU 或 节点名称命中港澳中俄关键词，任一命中即排除（防止 WHOIS 归属 GB/US 的香港节点混入）；
// 注意不把裸 "CN" / "🇨🇳" 列入名称黑名单，避免误杀 CN2 / 🇨🇳TW / 深台 / 沪日 / 广新 等非港节点。
func isGeoBlockedForPurity(country, name string) bool {
	switch strings.ToUpper(strings.TrimSpace(country)) {
	case "HK", "MO", "CN", "RU":
		return true
	}
	for _, fragment := range geoBlockedNameFragments {
		if strings.Contains(name, fragment) {
			return true
		}
	}
	return geoBlockedWordPattern.MatchString(name)
}

func buildUnder30PurityProxyLists(outbounds []Proxy) (under30Names []string, under30NonHKNames []string) {
	type under30Candidate struct {
		name        string
		bucket      int // 0=家宽, 1=纯原生, 2=其余<30分
		score       int
		isBroadcast bool
		nonBlocked  bool
	}

	candidates := make([]under30Candidate, 0, len(outbounds))
	for _, p := range outbounds {
		if p.Name == "" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(p.QualityStatus), "success") {
			continue
		}
		if p.PurityScore < 0 || p.PurityScore >= 30 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(p.PurityTier), "D") {
			continue
		}
		bucket := 2
		if p.IsResidential {
			bucket = 0
		} else if !p.IsBroadcast {
			bucket = 1
		}
		candidates = append(candidates, under30Candidate{
			name:        p.Name,
			bucket:      bucket,
			score:       p.PurityScore,
			isBroadcast: p.IsBroadcast,
			nonBlocked:  !isGeoBlockedForPurity(p.LinkCountry, p.Name),
		})
	}

	slices.SortStableFunc(candidates, func(a, b under30Candidate) int {
		if a.bucket != b.bucket {
			if a.bucket < b.bucket {
				return -1
			}
			return 1
		}
		if a.score != b.score {
			if a.score < b.score {
				return -1
			}
			return 1
		}
		if a.isBroadcast != b.isBroadcast {
			if !a.isBroadcast {
				return -1
			}
			return 1
		}
		return 0
	})

	seenAll := make(map[string]bool, len(candidates))
	seenNonHK := make(map[string]bool, len(candidates))
	for _, cand := range candidates {
		if !seenAll[cand.name] {
			seenAll[cand.name] = true
			under30Names = append(under30Names, cand.name)
		}
		if cand.nonBlocked && !seenNonHK[cand.name] {
			seenNonHK[cand.name] = true
			under30NonHKNames = append(under30NonHKNames, cand.name)
		}
	}
	return under30Names, under30NonHKNames
}

func buildPurityProxyLists(outbounds []Proxy) (puritySANames []string, puritySANonHKNames []string) {
	type purityCandidate struct {
		name       string
		tierRank   int // S=0, A=1
		score      int
		hasScore   bool
		nonBlocked bool
	}

	candidates := make([]purityCandidate, 0, len(outbounds))
	for _, p := range outbounds {
		if p.Name == "" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(p.QualityStatus), "success") && p.PurityScore < 0 {
			continue
		}
		tierRank := -1
		switch strings.ToUpper(strings.TrimSpace(p.PurityTier)) {
		case "S":
			tierRank = 0
		case "A":
			tierRank = 1
		default:
			continue
		}
		candidates = append(candidates, purityCandidate{
			name:       p.Name,
			tierRank:   tierRank,
			score:      p.PurityScore,
			hasScore:   p.PurityScore >= 0,
			nonBlocked: !isGeoBlockedForPurity(p.LinkCountry, p.Name),
		})
	}

	slices.SortStableFunc(candidates, func(a, b purityCandidate) int {
		if a.tierRank != b.tierRank {
			if a.tierRank < b.tierRank {
				return -1
			}
			return 1
		}
		if a.hasScore != b.hasScore {
			if a.hasScore {
				return -1
			}
			return 1
		}
		if a.hasScore && a.score != b.score {
			if a.score < b.score {
				return -1
			}
			return 1
		}
		return 0
	})

	seenSA := make(map[string]bool, len(candidates))
	seenNonHK := make(map[string]bool, len(candidates))
	for _, cand := range candidates {
		if !seenSA[cand.name] {
			seenSA[cand.name] = true
			puritySANames = append(puritySANames, cand.name)
		}
		if cand.nonBlocked && !seenNonHK[cand.name] {
			seenNonHK[cand.name] = true
			puritySANonHKNames = append(puritySANonHKNames, cand.name)
		}
	}
	return puritySANames, puritySANonHKNames
}

func hasNamedProxyGroup(proxyGroups []any, targetName, excludeName string) bool {
	if targetName == "" || targetName == excludeName {
		return false
	}
	for _, pg := range proxyGroups {
		m, ok := pg.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := m["name"].(string); name == targetName {
			return true
		}
	}
	return false
}
