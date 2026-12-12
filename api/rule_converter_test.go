package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"sublink/node/protocol"

	"github.com/gin-gonic/gin"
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
		"custom_proxy_group=👋 手动切换`select`.*",
		"custom_proxy_group=💬 AI&谷歌 (建议手动固定)`select`" + protocol.PuritySANonHKPlaceholder,
		"custom_proxy_group=TikTok`select`" + protocol.PuritySANonHKPlaceholder,
		"custom_proxy_group=全区纯净`select`" + protocol.PuritySAPlaceholder,
		"custom_proxy_group=显式纯净`select`[]" + protocol.PuritySANonHKPlaceholder,
		"custom_proxy_group=🇭🇰 香港手动 🕹`select`(^(?=.*(?:🇭🇰|香港)).*$)",
	}, "\n")

	wantInline := map[string][]string{
		"💬 AI&谷歌 (建议手动固定)": {protocol.PuritySANonHKPlaceholder},
		"TikTok":           {protocol.PuritySANonHKPlaceholder},
		"全区纯净":             {protocol.PuritySAPlaceholder},
		"显式纯净":             {protocol.PuritySANonHKPlaceholder},
	}

	for _, enableIncludeAll := range []bool{false, true} {
		assertGroupsYAML(t, inlineACL, enableIncludeAll, wantInline)
	}

	t.Run("actual paraspace_clash.ini when present", func(t *testing.T) {
		raw, err := os.ReadFile("/root/repo/ApexApple_AE1/config/paraspace_clash.ini")
		if err != nil {
			t.Skipf("paraspace_clash.ini not present in this environment: %v", err)
		}
		wantActual := map[string][]string{
			"💬 AI&谷歌 (建议手动固定)": {protocol.PuritySANonHKPlaceholder},
			"TikTok":           {protocol.PuritySANonHKPlaceholder},
		}
		for _, enableIncludeAll := range []bool{false, true} {
			assertGroupsYAML(t, string(raw), enableIncludeAll, wantActual)
		}
	})
}
