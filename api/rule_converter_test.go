package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sublink/node/protocol"

	"github.com/gin-gonic/gin"
	C "github.com/metacubex/mihomo/constant"
	mihomoRules "github.com/metacubex/mihomo/rules"
	RC "github.com/metacubex/mihomo/rules/common"
	"github.com/metacubex/mihomo/rules/logic"
	"gopkg.in/yaml.v3"
)

func TestRuleConverterBug1ExplicitBracketsAndRegexDetection(t *testing.T) {
	pg := parseProxyGroup("选择`select`[]香港(HK|港)`[]DIRECT`^(?!.*(港|HK)).*`(?i)日本")
	if len(pg.Proxies) != 2 || pg.Proxies[0] != "香港(HK|港)" || pg.Proxies[1] != "DIRECT" {
		t.Fatalf("explicit [] group refs misclassified: %#v", pg.Proxies)
	}
	if !pg.IncludeAll || pg.Filter == "" {
		t.Fatalf("expected regex filters to enable include-all + filter, got %+v", pg)
	}
	if !strings.Contains(pg.Filter, "^(?!.*(港|HK)).*") || !strings.Contains(pg.Filter, "(?i)日本") {
		t.Fatalf("unexpected merged filter: %q", pg.Filter)
	}
}

func TestRuleConverterBug2WildcardAllNotOverriddenByRegex(t *testing.T) {
	pg := parseProxyGroup("全量`select`.*`(港|HK)`[]DIRECT")
	if !pg.HasWildcardAll || !pg.IncludeAll {
		t.Fatalf("expected HasWildcardAll and IncludeAll true, got %+v", pg)
	}
	if pg.Filter != "" {
		t.Fatalf("expected empty filter when .* is present alongside regex, got %q", pg.Filter)
	}
	if len(pg.Proxies) != 1 || pg.Proxies[0] != "DIRECT" {
		t.Fatalf("unexpected proxies: %#v", pg.Proxies)
	}
}

func TestRuleConverterBug3TimingParamsAndGroupTypes(t *testing.T) {
	urlTestTwoPart := parseProxyGroup("测速2段`url-test`.*`http://www.gstatic.com/generate_204`300,5")
	if urlTestTwoPart.Interval != 300 || urlTestTwoPart.Timeout != 5 || urlTestTwoPart.Tolerance != 0 {
		t.Fatalf("2-part timing parsed wrong: %+v", urlTestTwoPart)
	}

	urlTestThreePart := parseProxyGroup("测速3段`url-test`.*`http://www.gstatic.com/generate_204`300,,70")
	if urlTestThreePart.Interval != 300 || urlTestThreePart.Timeout != 0 || urlTestThreePart.Tolerance != 70 {
		t.Fatalf("3-part timing parsed wrong: %+v", urlTestThreePart)
	}

	fallbackGroup := parseProxyGroup("故障转移`fallback`.*`http://www.gstatic.com/generate_204`300,6,99")
	lbGroup := parseProxyGroup("负载均衡`load-balance`.*`http://www.gstatic.com/generate_204`600,4`strategy=round-robin`lazy=true`hidden=false`icon=https://example.com/icon.png")

	yamlText := generateClashProxyGroups([]ACLProxyGroup{urlTestTwoPart, urlTestThreePart, fallbackGroup, lbGroup}, true)

	var parsed struct {
		ProxyGroups []map[string]any `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal([]byte(yamlText), &parsed); err != nil {
		t.Fatalf("invalid generated YAML: %v\n%s", err, yamlText)
	}
	if len(parsed.ProxyGroups) != 4 {
		t.Fatalf("expected 4 proxy groups, got %d", len(parsed.ProxyGroups))
	}

	// url-test 2-part: timeout=5, tolerance falls back to default 150 (NOT 5!)
	if parsed.ProxyGroups[0]["timeout"] != 5 || parsed.ProxyGroups[0]["tolerance"] != 150 {
		t.Fatalf("url-test 2-part unexpected: %#v", parsed.ProxyGroups[0])
	}
	// url-test 3-part: tolerance=70
	if parsed.ProxyGroups[1]["tolerance"] != 70 {
		t.Fatalf("url-test 3-part unexpected: %#v", parsed.ProxyGroups[1])
	}
	// fallback MUST NOT emit tolerance
	if _, hasTol := parsed.ProxyGroups[2]["tolerance"]; hasTol {
		t.Fatalf("fallback must not emit tolerance: %#v", parsed.ProxyGroups[2])
	}
	if parsed.ProxyGroups[2]["timeout"] != 6 {
		t.Fatalf("fallback timeout mismatch: %#v", parsed.ProxyGroups[2])
	}
	// load-balance MUST emit url, interval, strategy, lazy, hidden, icon
	lb := parsed.ProxyGroups[3]
	if lb["url"] != "http://www.gstatic.com/generate_204" || lb["interval"] != 600 || lb["timeout"] != 4 ||
		lb["strategy"] != "round-robin" || lb["lazy"] != true || lb["hidden"] != false || lb["icon"] != "https://example.com/icon.png" {
		t.Fatalf("load-balance fields mismatch: %#v", lb)
	}
}

func TestRuleConverterBug4YAMLSafeQuotingAndOmitEmptyProxies(t *testing.T) {
	groups := []ACLProxyGroup{
		{
			Name:       `🚀 节点: 选择 #1`,
			Type:       "select",
			IncludeAll: true,
			Filter:     `^(?!.*("test"|#foo|: bar)).*`,
		},
		{
			Name:    "特殊引用",
			Type:    "select",
			Proxies: []string{`🚀 节点: 选择 #1`, "DIRECT"},
		},
	}

	yamlText := generateClashProxyGroups(groups, true)
	if strings.Contains(yamlText, `\U0001F`) {
		t.Fatalf("expected readable emoji without \\U escape:\n%s", yamlText)
	}

	var parsed struct {
		ProxyGroups []map[string]any `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal([]byte(yamlText), &parsed); err != nil {
		t.Fatalf("YAML unmarshal failed: %v\n%s", err, yamlText)
	}
	if len(parsed.ProxyGroups) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(parsed.ProxyGroups))
	}
	if _, hasProxies := parsed.ProxyGroups[0]["proxies"]; hasProxies {
		t.Fatalf("empty proxies key must be omitted when include-all+filter has no explicit proxies: %#v\n%s", parsed.ProxyGroups[0], yamlText)
	}
	if parsed.ProxyGroups[0]["name"] != `🚀 节点: 选择 #1` {
		t.Fatalf("special group name corrupted: %#v", parsed.ProxyGroups[0]["name"])
	}
	if parsed.ProxyGroups[0]["filter"] != `^(?!.*("test"|#foo|: bar)).*` {
		t.Fatalf("special filter corrupted: %#v", parsed.ProxyGroups[0]["filter"])
	}
}

func TestRuleConverterBug5SameBasenameProviderCollision(t *testing.T) {
	urlA := "https://rules-a.example/list/Direct.list"
	urlB := "https://rules-b.example/list/Direct.list"
	urlUnique := "https://rules-a.example/list/Proxy.list"

	rulesets := []ACLRuleset{
		{Group: "DIRECT", RuleURL: urlA},
		{Group: "DIRECT", RuleURL: urlB},
		{Group: "PROXY", RuleURL: urlUnique},
	}

	yamlText, err := generateClashRules(rulesets, false, false, "")
	if err != nil {
		t.Fatalf("generateClashRules: %v", err)
	}

	sumA := sha256.Sum256([]byte(urlA))
	nameA := "Direct_" + hex.EncodeToString(sumA[:])[:6]
	sumB := sha256.Sum256([]byte(urlB))
	nameB := "Direct_" + hex.EncodeToString(sumB[:])[:6]

	var parsed struct {
		Rules         []string                  `yaml:"rules"`
		RuleProviders map[string]map[string]any `yaml:"rule-providers"`
	}
	if err := yaml.Unmarshal([]byte(yamlText), &parsed); err != nil {
		t.Fatalf("invalid generated rules YAML: %v\n%s", err, yamlText)
	}
	if len(parsed.RuleProviders) != 3 {
		t.Fatalf("expected 3 non-colliding providers, got %d: %#v", len(parsed.RuleProviders), parsed.RuleProviders)
	}
	if parsed.RuleProviders[nameA]["url"] != urlA {
		t.Fatalf("missing provider %s for %s: %#v", nameA, urlA, parsed.RuleProviders)
	}
	if parsed.RuleProviders[nameB]["url"] != urlB {
		t.Fatalf("missing provider %s for %s: %#v", nameB, urlB, parsed.RuleProviders)
	}
	if parsed.RuleProviders["Proxy"]["url"] != urlUnique {
		t.Fatalf("non-colliding provider should keep clean name Proxy: %#v", parsed.RuleProviders)
	}
}

func TestConvertRulesSyncRuleBase(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base.yaml":
			_, _ = w.Write([]byte("mixed-port: 7893\nallow-lan: true\nmode: rule\n# base comment\nproxies: []\nproxy-groups: []\nrules:\n  - MATCH,DIRECT\n"))
		case "/acl.ini":
			_, _ = w.Write([]byte("[custom]\nclash_rule_base=" + srv.URL + "/base.yaml\nruleset=DIRECT,[]GEOIP,CN\nruleset=选择,[]FINAL\ncustom_proxy_group=选择`select`.*`[]DIRECT\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	runConvert := func(syncBase bool) string {
		gin.SetMode(gin.TestMode)
		body, _ := json.Marshal(ConvertRulesRequest{
			RuleSource:       srv.URL + "/acl.ini",
			Category:         "clash",
			Expand:           false,
			Template:         "port: 7890\nmode: rule\nproxies: []\n",
			EnableIncludeAll: true,
			SyncRuleBase:     syncBase,
		})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/template/convert", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		ConvertRules(c)
		resp := decodeAPIResponse(t, rec)
		if resp.Code != 200 {
			t.Fatalf("ConvertRules(syncBase=%v) failed: %+v", syncBase, resp)
		}
		var out ConvertRulesResponse
		if err := json.Unmarshal(resp.Data, &out); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		return out.Content
	}

	withoutSync := runConvert(false)
	if !strings.Contains(withoutSync, "port: 7890") || strings.Contains(withoutSync, "mixed-port: 7893") {
		t.Fatalf("syncRuleBase=false should keep caller template header:\n%s", withoutSync)
	}

	withSync := runConvert(true)
	if !strings.Contains(withSync, "mixed-port: 7893") || strings.Contains(withSync, "port: 7890") {
		t.Fatalf("syncRuleBase=true should replace header from clash_rule_base:\n%s", withSync)
	}
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(withSync), &parsed); err != nil {
		t.Fatalf("merged YAML with syncRuleBase=true is invalid: %v\n%s", err, withSync)
	}
	if parsed["mixed-port"] != 7893 {
		t.Fatalf("expected mixed-port=7893, got %#v", parsed["mixed-port"])
	}
}

func TestRuleConverterPreservesPurityPlaceholders(t *testing.T) {
	assertGroupsYAML := func(t *testing.T, aclContent string, enableIncludeAll bool, wantGroups map[string][]string) {
		t.Helper()
		_, groups := parseACLConfig(aclContent)
		yamlText := generateClashProxyGroups(groups, enableIncludeAll)

		var parsed struct {
			ProxyGroups []map[string]any `yaml:"proxy-groups"`
		}
		if err := yaml.Unmarshal([]byte(yamlText), &parsed); err != nil {
			t.Fatalf("invalid generated YAML (enableIncludeAll=%v): %v\n%s", enableIncludeAll, err, yamlText)
		}

		byName := make(map[string]map[string]any, len(parsed.ProxyGroups))
		for _, g := range parsed.ProxyGroups {
			if name, ok := g["name"].(string); ok {
				byName[name] = g
			}
		}

		for groupName, wantProxies := range wantGroups {
			g, ok := byName[groupName]
			if !ok {
				t.Fatalf("missing group %q in generated YAML (enableIncludeAll=%v)", groupName, enableIncludeAll)
			}
			if _, hasIncludeAll := g["include-all"]; hasIncludeAll {
				t.Fatalf("group %q must not emit include-all (enableIncludeAll=%v): %#v", groupName, enableIncludeAll, g)
			}
			if _, hasFilter := g["filter"]; hasFilter {
				t.Fatalf("group %q must not emit filter (enableIncludeAll=%v): %#v", groupName, enableIncludeAll, g)
			}
			rawProxies, ok := g["proxies"].([]any)
			if !ok || len(rawProxies) != len(wantProxies) {
				t.Fatalf("group %q proxies = %#v, want %#v (enableIncludeAll=%v)", groupName, g["proxies"], wantProxies, enableIncludeAll)
			}
			for i, want := range wantProxies {
				if got, ok := rawProxies[i].(string); !ok || got != want {
					t.Fatalf("group %q proxies[%d] = %#v, want %q (enableIncludeAll=%v)", groupName, i, rawProxies[i], want, enableIncludeAll)
				}
			}
		}
	}

	inlineACL := strings.Join([]string{
		"[custom]",
		"custom_proxy_group=🚩 节点选择`select`[]👋 手动切换",
		"custom_proxy_group=⚡ 非港自动`url-test`^(?!.*(?:🇭🇰|香港)).*$``http://www.gstatic.com/generate_204`300,,50",
		"custom_proxy_group=👋 手动切换`select`.*",
		"custom_proxy_group=💬 AI&谷歌 (建议手动固定)`select`" + protocol.PuritySANonHKPlaceholder,
		"custom_proxy_group=💬 AI&谷歌 (务必固定节点)`select`[]⚡ 非港自动`" + protocol.PurityUnder30NonHKPlaceholder + "`[]🇹🇼 台湾手动 🕹`[]🚩 节点选择",
		"custom_proxy_group=TikTok`select`" + protocol.PuritySANonHKPlaceholder,
		"custom_proxy_group=全区纯净`select`" + protocol.PuritySAPlaceholder,
		"custom_proxy_group=全区30分高纯`select`" + protocol.PurityUnder30Placeholder,
		"custom_proxy_group=显式纯净`select`[]" + protocol.PuritySANonHKPlaceholder,
		"custom_proxy_group=🇭🇰 香港手动 🕹`select`(^(?=.*(?:🇭🇰|香港)).*$)",
	}, "\n")

	wantInline := map[string][]string{
		"💬 AI&谷歌 (建议手动固定)": {protocol.PuritySANonHKPlaceholder},
		"💬 AI&谷歌 (务必固定节点)": {"⚡ 非港自动", protocol.PurityUnder30NonHKPlaceholder, "🇹🇼 台湾手动 🕹", "🚩 节点选择"},
		"TikTok":           {protocol.PuritySANonHKPlaceholder},
		"全区纯净":             {protocol.PuritySAPlaceholder},
		"全区30分高纯":          {protocol.PurityUnder30Placeholder},
		"显式纯净":             {protocol.PuritySANonHKPlaceholder},
	}

	for _, enableIncludeAll := range []bool{false, true} {
		assertGroupsYAML(t, inlineACL, enableIncludeAll, wantInline)
	}
}

type stubGeoRule struct {
	RC.Base
	ruleType C.RuleType
	payload  string
	adapter  string
}

func (s *stubGeoRule) RuleType() C.RuleType                                { return s.ruleType }
func (s *stubGeoRule) Match(*C.Metadata, C.RuleMatchHelper) (bool, string) { return false, s.adapter }
func (s *stubGeoRule) Adapter() string                                     { return s.adapter }
func (s *stubGeoRule) Payload() string                                     { return s.payload }

func TestRuleConverterBuildInlineRuleCommaBearingPayloads(t *testing.T) {
	tests := []struct {
		name  string
		rule  string
		group string
		want  string
	}{
		{
			name:  "AND QUIC rule with nested NOT and GEOIP no-resolve",
			rule:  "AND,((NETWORK,UDP),(DST-PORT,443),(NOT,((GEOSITE,cn))),(NOT,((GEOIP,CN,no-resolve))))",
			group: "REJECT",
			want:  "AND,((NETWORK,UDP),(DST-PORT,443),(NOT,((GEOSITE,cn))),(NOT,((GEOIP,CN,no-resolve)))),REJECT",
		},
		{
			name:  "OR rule",
			rule:  "OR,((DOMAIN-SUFFIX,youtube.com),(DOMAIN-SUFFIX,googlevideo.com))",
			group: "YouTube",
			want:  "OR,((DOMAIN-SUFFIX,youtube.com),(DOMAIN-SUFFIX,googlevideo.com)),YouTube",
		},
		{
			name:  "NOT rule",
			rule:  "NOT,((DOMAIN-SUFFIX,cn))",
			group: "PROXY",
			want:  "NOT,((DOMAIN-SUFFIX,cn)),PROXY",
		},
		{
			name:  "SUB-RULE",
			rule:  "SUB-RULE,(AND,((NETWORK,UDP),(DST-PORT,443)))",
			group: "udp-block",
			want:  "SUB-RULE,(AND,((NETWORK,UDP),(DST-PORT,443))),udp-block",
		},
		{
			name:  "DOMAIN-REGEX with comma quantifier",
			rule:  `DOMAIN-REGEX,^ad[0-9]{1,3}\.example\.com$`,
			group: "REJECT",
			want:  `DOMAIN-REGEX,^ad[0-9]{1,3}\.example\.com$,REJECT`,
		},
		{
			name:  "PROCESS-NAME-REGEX with comma quantifier",
			rule:  `PROCESS-NAME-REGEX,^worker-[a-z]{1,4}\.exe$`,
			group: "DIRECT",
			want:  `PROCESS-NAME-REGEX,^worker-[a-z]{1,4}\.exe$,DIRECT`,
		},
		{
			name:  "PROCESS-PATH-REGEX with comma quantifier",
			rule:  `PROCESS-PATH-REGEX,^/opt/app-[0-9]{1,2}/bin$`,
			group: "DIRECT",
			want:  `PROCESS-PATH-REGEX,^/opt/app-[0-9]{1,2}/bin$,DIRECT`,
		},
		{
			name:  "lowercase logical rule still handled",
			rule:  "and,((NETWORK,UDP),(DST-PORT,443))",
			group: "REJECT",
			want:  "and,((NETWORK,UDP),(DST-PORT,443)),REJECT",
		},
		{
			name:  "standard GEOIP no-resolve preserves option after group",
			rule:  "GEOIP,private,no-resolve",
			group: "DIRECT",
			want:  "GEOIP,private,DIRECT,no-resolve",
		},
		{
			name:  "standard IP-CIDR no-resolve preserves option after group",
			rule:  "IP-CIDR,10.0.0.0/8,no-resolve",
			group: "DIRECT",
			want:  "IP-CIDR,10.0.0.0/8,DIRECT,no-resolve",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := buildInlineRule(tt.rule, tt.group); got != tt.want {
				t.Fatalf("buildInlineRule(%q, %q) = %q, want %q", tt.rule, tt.group, got, tt.want)
			}
		})
	}

	// Ensure classical remote entries / rule lists also keep comma-bearing rule types intact
	// even if a regex payload happens to end with ",no-resolve".
	regexEntry := `DOMAIN-REGEX,foo{1,3},no-resolve`
	if got := appendGroupToRuleEntries([]string{regexEntry, "IP-CIDR,10.0.0.0/8,no-resolve"}, "REJECT"); len(got) != 2 || got[0] != regexEntry+",REJECT" || got[1] != "IP-CIDR,10.0.0.0/8,REJECT,no-resolve" {
		t.Fatalf("appendGroupToRuleEntries unexpected: %#v", got)
	}
	if got := parseRuleList(regexEntry+"\nIP-CIDR,10.0.0.0/8,no-resolve\n", "REJECT"); len(got) != 2 || got[0] != regexEntry+",REJECT" || got[1] != "IP-CIDR,10.0.0.0/8,REJECT,no-resolve" {
		t.Fatalf("parseRuleList unexpected: %#v", got)
	}
}

func TestRuleConverterACLLogicalAndRegexRulesWithMihomo(t *testing.T) {
	const (
		quicInline = "AND,((NETWORK,UDP),(DST-PORT,443),(NOT,((GEOSITE,cn))),(NOT,((GEOIP,CN,no-resolve))))"
		quicWant   = quicInline + ",REJECT"
		andNoGeo   = "AND,((NETWORK,UDP),(DST-PORT,443),(NOT,((DOMAIN-SUFFIX,cn))))"
		orRule     = "OR,((DOMAIN-SUFFIX,youtube.com),(DOMAIN-SUFFIX,googlevideo.com))"
		notRule    = "NOT,((DOMAIN-SUFFIX,internal.example))"
		regexRule  = `DOMAIN-REGEX,^ad[0-9]{1,3}\.example\.com$`
	)

	aclContent := strings.Join([]string{
		"[custom]",
		"ruleset=DIRECT,[]GEOSITE,private",
		"ruleset=DIRECT,[]GEOIP,private,no-resolve",
		"ruleset=REJECT,[]" + quicInline,
		"ruleset=REJECT,[]" + andNoGeo,
		"ruleset=YouTube,[]" + orRule,
		"ruleset=PROXY,[]" + notRule,
		"ruleset=REJECT,[]" + regexRule,
		"ruleset=REJECT,[]GEOSITE,category-ads-all",
		"ruleset=PROXY,[]FINAL",
	}, "\n")

	wantRules := []string{
		"GEOSITE,private,DIRECT",
		"GEOIP,private,DIRECT,no-resolve",
		quicWant,
		andNoGeo + ",REJECT",
		orRule + ",YouTube",
		notRule + ",PROXY",
		regexRule + ",REJECT",
		"GEOSITE,category-ads-all,REJECT",
		"MATCH,PROXY",
	}

	rulesets, _ := parseACLConfig(aclContent)

	for _, expand := range []bool{false, true} {
		yamlText, err := generateClashRules(rulesets, expand, false, "")
		if err != nil {
			t.Fatalf("generateClashRules(expand=%v): %v", expand, err)
		}
		if !strings.Contains(yamlText, "  - "+quicWant) {
			t.Fatalf("generateClashRules(expand=%v) missing exact unquoted QUIC rule:\n%s", expand, yamlText)
		}

		var parsed struct {
			Rules []string `yaml:"rules"`
		}
		if err := yaml.Unmarshal([]byte(yamlText), &parsed); err != nil {
			t.Fatalf("yaml.Unmarshal(expand=%v): %v\n%s", expand, err, yamlText)
		}
		if len(parsed.Rules) != len(wantRules) {
			t.Fatalf("rules len (expand=%v) = %d, want %d:\n%#v", expand, len(parsed.Rules), len(wantRules), parsed.Rules)
		}
		for i, want := range wantRules {
			if parsed.Rules[i] != want {
				t.Fatalf("rules[%d] (expand=%v) = %q, want %q", i, expand, parsed.Rules[i], want)
			}
		}

		// 1. Verify Mihomo ParseRulePayload on the exact QUIC rule emitted in YAML.
		tp, payload, target, params := RC.ParseRulePayload(parsed.Rules[2], true)
		if tp != "AND" || payload != strings.TrimPrefix(quicInline, "AND,") || target != "REJECT" || len(params) != 0 {
			t.Fatalf("ParseRulePayload(QUIC) = (%q, %q, %q, %#v)", tp, payload, target, params)
		}

		// 2. Verify Mihomo logic.NewAND parses the exact QUIC AST (stubbing only GEOSITE/GEOIP which load geodata files eagerly).
		var sawGeoSite, sawGeoIP bool
		var geoIPNoResolve bool
		var parseWithGeoStub RC.ParseRuleFunc
		parseWithGeoStub = func(rtp, rpayload, rtarget string, rparams []string, subRules map[string][]C.Rule) (C.Rule, error) {
			switch rtp {
			case "GEOSITE":
				sawGeoSite = rpayload == "cn"
				return &stubGeoRule{ruleType: C.GEOSITE, payload: rpayload, adapter: rtarget}, nil
			case "GEOIP":
				_, noRes := RC.ParseParams(rparams)
				sawGeoIP = rpayload == "CN"
				geoIPNoResolve = noRes
				return &stubGeoRule{ruleType: C.GEOIP, payload: rpayload, adapter: rtarget}, nil
			case "AND":
				return logic.NewAND(rpayload, rtarget, parseWithGeoStub)
			case "OR":
				return logic.NewOR(rpayload, rtarget, parseWithGeoStub)
			case "NOT":
				return logic.NewNOT(rpayload, rtarget, parseWithGeoStub)
			default:
				return mihomoRules.ParseRule(rtp, rpayload, rtarget, rparams, subRules)
			}
		}
		if _, err := logic.NewAND(payload, target, parseWithGeoStub); err != nil {
			t.Fatalf("logic.NewAND(QUIC) failed: %v", err)
		}
		if !sawGeoSite || !sawGeoIP || !geoIPNoResolve {
			t.Fatalf("QUIC AST missing expected geo sub-rules: sawGeoSite=%v sawGeoIP=%v geoIPNoResolve=%v", sawGeoSite, sawGeoIP, geoIPNoResolve)
		}

		// 3. Verify Mihomo parses and evaluates AND (no-geo), OR, NOT, and DOMAIN-REGEX directly with zero stubs.
		for _, idx := range []int{3, 4, 5, 6} {
			rtp, rpayload, rtarget, rparams := RC.ParseRulePayload(parsed.Rules[idx], true)
			compiled, err := mihomoRules.ParseRule(rtp, rpayload, rtarget, rparams, nil)
			if err != nil {
				t.Fatalf("mihomo ParseRule(%q) failed: %v", parsed.Rules[idx], err)
			}
			if idx == 3 {
				if m, a := compiled.Match(&C.Metadata{NetWork: C.UDP, DstPort: 443, Host: "www.youtube.com"}, C.RuleMatchHelper{}); !m || a != "REJECT" {
					t.Fatalf("expected UDP 443 youtube.com to match REJECT, got (%v, %q)", m, a)
				}
				if m, _ := compiled.Match(&C.Metadata{NetWork: C.TCP, DstPort: 443, Host: "www.youtube.com"}, C.RuleMatchHelper{}); m {
					t.Fatalf("expected TCP 443 youtube.com not to match UDP QUIC rule")
				}
				if m, _ := compiled.Match(&C.Metadata{NetWork: C.UDP, DstPort: 443, Host: "example.cn"}, C.RuleMatchHelper{}); m {
					t.Fatalf("expected UDP 443 example.cn not to match non-CN rule")
				}
			}
			if idx == 6 {
				if m, a := compiled.Match(&C.Metadata{Host: "ad12.example.com"}, C.RuleMatchHelper{}); !m || a != "REJECT" {
					t.Fatalf("expected ad12.example.com to match DOMAIN-REGEX REJECT, got (%v, %q)", m, a)
				}
				if m, _ := compiled.Match(&C.Metadata{Host: "ad1234.example.com"}, C.RuleMatchHelper{}); m {
					t.Fatalf("expected ad1234.example.com not to match {1,3} quantifier")
				}
			}
		}
	}

	// Verify Surge rule generation keeps logical inline rules intact in both modes.
	surgeACL := "ruleset=REJECT,[]AND,((PROTOCOL,UDP),(DEST-PORT,443))\nruleset=PROXY,[]FINAL\n"
	surgeSets, _ := parseACLConfig(surgeACL)
	for _, expand := range []bool{false, true} {
		out, err := generateSurgeRules(surgeSets, expand, false, "")
		if err != nil {
			t.Fatalf("generateSurgeRules(expand=%v): %v", expand, err)
		}
		want := "[Rule]\nAND,((PROTOCOL,UDP),(DEST-PORT,443)),REJECT\nFINAL,PROXY"
		if out != want {
			t.Fatalf("generateSurgeRules(expand=%v) = %q, want %q", expand, out, want)
		}
	}
}
