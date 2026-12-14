package utils

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPreprocessNodeNameCachedAndPCRE(t *testing.T) {
	ResetNodeRenamerCacheForTest()
	t.Cleanup(ResetNodeRenamerCacheForTest)

	rulesJSON := `[
		{"matchMode":"text","pattern":"[VIP]","replacement":"PRO","enabled":true},
		{"matchMode":"regex","pattern":"(?<=PRO-)([A-Z]{2})\\s+(\\d+)","replacement":"$1#$2","enabled":true},
		{"matchMode":"regex","pattern":"[invalid(","replacement":"X","enabled":true},
		{"matchMode":"text","pattern":"PRO","replacement":"DISABLED","enabled":false}
	]`

	got1 := PreprocessNodeName(rulesJSON, "[VIP]-HK 01")
	if got1 != "PRO-HK#01" {
		t.Fatalf("PreprocessNodeName = %q, want %q", got1, "PRO-HK#01")
	}

	// Second call hits cache
	if _, ok := preprocessRuleCache.get(rulesJSON); !ok {
		t.Fatalf("expected rulesJSON to be cached in preprocessRuleCache")
	}
	got2 := PreprocessNodeName(rulesJSON, "[VIP]-SG 08")
	if got2 != "PRO-SG#08" {
		t.Fatalf("PreprocessNodeName cached = %q, want %q", got2, "PRO-SG#08")
	}

	// Invalid JSON falls back to original name
	if got := PreprocessNodeName("not-json", "NodeA"); got != "NodeA" {
		t.Fatalf("invalid JSON returned %q, want NodeA", got)
	}
}

func TestMatchesNodeNameFilterCachedAndPCRE(t *testing.T) {
	ResetNodeRenamerCacheForTest()
	t.Cleanup(ResetNodeRenamerCacheForTest)

	rulesJSON := `[
		{"matchMode":"regex","pattern":"(?<![A-Za-z])HK(?![A-Za-z])","enabled":true},
		{"matchMode":"text","pattern":"专线","enabled":true},
		{"matchMode":"regex","pattern":"[broken","enabled":true},
		{"matchMode":"text","pattern":"US","enabled":false}
	]`

	if !HasActiveNodeNameFilter(rulesJSON) {
		t.Fatalf("expected HasActiveNodeNameFilter = true")
	}
	if _, ok := nodeNameFilterRuleCache.get(rulesJSON); !ok {
		t.Fatalf("expected rulesJSON to be warmed in nodeNameFilterRuleCache")
	}

	if !MatchesNodeNameFilter(rulesJSON, "香港-HK-01") {
		t.Fatalf("expected PCRE lookaround match for HK")
	}
	if MatchesNodeNameFilter(rulesJSON, "CHK-01") {
		t.Fatalf("expected PCRE negative lookbehind to reject CHK")
	}
	if !MatchesNodeNameFilter(rulesJSON, "日本专线02") {
		t.Fatalf("expected text match for 专线")
	}
	if MatchesNodeNameFilter(rulesJSON, "US-01") {
		t.Fatalf("disabled rule should not match US-01")
	}
	if HasActiveNodeNameFilter(`[{"matchMode":"text","pattern":"US","enabled":false}]`) {
		t.Fatalf("all-disabled rules should report HasActiveNodeNameFilter = false")
	}
}

func TestNodeRenamerReDoSTimeoutProtection(t *testing.T) {
	ResetNodeRenamerCacheForTest()
	t.Cleanup(ResetNodeRenamerCacheForTest)

	origTimeout := NodeRenamerMatchTimeout
	NodeRenamerMatchTimeout = 30 * time.Millisecond
	t.Cleanup(func() {
		NodeRenamerMatchTimeout = origTimeout
		ResetNodeRenamerCacheForTest()
	})

	evilInput := strings.Repeat("a", 30) + "!"
	preprocessRules := `[{"matchMode":"regex","pattern":"(a+)+$","replacement":"X","enabled":true}]`
	filterRules := `[{"matchMode":"regex","pattern":"(a+)+$","enabled":true}]`

	start := time.Now()
	got := PreprocessNodeName(preprocessRules, evilInput)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("PreprocessNodeName ReDoS protection took too long: %v", elapsed)
	}
	if got != evilInput {
		t.Fatalf("timed-out PreprocessNodeName = %q, want original input preserved", got)
	}

	start = time.Now()
	matched := MatchesNodeNameFilter(filterRules, evilInput)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("MatchesNodeNameFilter ReDoS protection took too long: %v", elapsed)
	}
	if matched {
		t.Fatalf("expected false on timed-out ReDoS filter")
	}
}

func TestNodeRenamerCacheBoundedAndConcurrent(t *testing.T) {
	ResetNodeRenamerCacheForTest()
	t.Cleanup(ResetNodeRenamerCacheForTest)

	for i := 0; i < nodeRenamerRuleCacheMax+35; i++ {
		pRule := fmt.Sprintf(`[{"matchMode":"text","pattern":"k%d","replacement":"v%d","enabled":true}]`, i, i)
		fRule := fmt.Sprintf(`[{"matchMode":"text","pattern":"k%d","enabled":true}]`, i)
		_ = PreprocessNodeName(pRule, fmt.Sprintf("node-k%d", i))
		_ = MatchesNodeNameFilter(fRule, fmt.Sprintf("node-k%d", i))
	}

	preprocessRuleCache.mu.RLock()
	pLen := len(preprocessRuleCache.entries)
	preprocessRuleCache.mu.RUnlock()
	if pLen > nodeRenamerRuleCacheMax {
		t.Fatalf("preprocessRuleCache size = %d, exceeds %d", pLen, nodeRenamerRuleCacheMax)
	}

	nodeNameFilterRuleCache.mu.RLock()
	fLen := len(nodeNameFilterRuleCache.entries)
	nodeNameFilterRuleCache.mu.RUnlock()
	if fLen > nodeRenamerRuleCacheMax {
		t.Fatalf("nodeNameFilterRuleCache size = %d, exceeds %d", fLen, nodeRenamerRuleCacheMax)
	}

	pShared := `[{"matchMode":"regex","pattern":"^([A-Z]+)-(\\d+)$","replacement":"$1_$2","enabled":true}]`
	fShared := `[{"matchMode":"regex","pattern":"(?<![A-Z])JP(?![A-Z])","enabled":true}]`

	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if got := PreprocessNodeName(pShared, "JP-09"); got != "JP_09" {
					errCh <- fmt.Errorf("goroutine %d preprocess got %q", id, got)
					return
				}
				if !MatchesNodeNameFilter(fShared, "JP-09") || MatchesNodeNameFilter(fShared, "AJP-09") {
					errCh <- fmt.Errorf("goroutine %d filter mismatch", id)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestRenameNodePurityVariables(t *testing.T) {
	tested := NodeInfo{
		Name:          "HK-01",
		QualityStatus: "success",
		PurityTier:    "s",
		PurityScore:   6,
		FraudScore:    4,
	}
	if got := RenameNode("[$PurityTier-$PurityScore] $Name", tested); got != "[S-6] HK-01" {
		t.Fatalf("tested purity rename = %q, want %q", got, "[S-6] HK-01")
	}

	untested := NodeInfo{
		Name:          "HK-02",
		QualityStatus: "untested",
		PurityTier:    "",
		PurityScore:   -1,
	}
	if got := RenameNode("$PurityTier $PurityScore $Name", untested); got != "HK-02" {
		t.Fatalf("untested purity rename = %q, want %q", got, "HK-02")
	}
}

func TestFormatPurityLabelAndSpaceCollapse(t *testing.T) {
	cases := []struct {
		name          string
		tier          string
		isResidential bool
		status        string
		want          string
	}{
		{"S residential", "S", true, "success", "家宽"},
		{"S lowercase", "s", false, "success", "家宽"},
		{"A residential", "A", true, "success", "家宽"},
		{"A datacenter", "A", false, "success", "原生"},
		{"B residential", "B", true, "success", ""},
		{"C datacenter", "C", false, "success", ""},
		{"D dirty", "D", false, "success", ""},
		{"empty tier", "", true, "success", ""},
		{"untested S", "S", true, "untested", ""},
		{"failed A", "A", false, "failed", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatPurityLabel(tc.tier, tc.isResidential, tc.status); got != tc.want {
				t.Fatalf("FormatPurityLabel(%q, %v, %q) = %q, want %q", tc.tier, tc.isResidential, tc.status, got, tc.want)
			}
		})
	}

	const rule = "$Flag$LinkCountryName $PurityLabel $DuplicateIndex"
	if got := RenameNode(rule, NodeInfo{
		Name:            "us-b",
		LinkCountry:     "US",
		LinkCountryName: "美国",
		QualityStatus:   "success",
		PurityTier:      "B",
		PurityScore:     36,
		DuplicateIndex:  1,
	}); got != "🇺🇸美国 1" {
		t.Fatalf("B-tier duplicate collapsed rename = %q, want %q", got, "🇺🇸美国 1")
	}

	if got := RenameNode(rule, NodeInfo{
		Name:            "us-a",
		LinkCountry:     "US",
		LinkCountryName: "美国",
		QualityStatus:   "success",
		PurityTier:      "A",
		PurityScore:     14,
		IsResidential:   false,
		IsBroadcast:     false,
		DuplicateIndex:  0,
	}); got != "🇺🇸美国 原生" {
		t.Fatalf("A-tier native rename = %q, want %q", got, "🇺🇸美国 原生")
	}
}

func TestResolvePurityLabelUnder30AndSmartNameDedup(t *testing.T) {
	labelCases := []struct {
		name          string
		score         int
		tier          string
		isResidential bool
		isBroadcast   bool
		status        string
		want          string
	}{
		{"tier1 native residential <30 -> only 家宽", 8, "S", true, false, "success", "家宽"},
		{"tier1 broadcast residential <30 -> 家宽", 24, "B", true, true, "success", "家宽"},
		{"tier2 pure native datacenter <30 -> 原生", 14, "A", false, false, "success", "原生"},
		{"tier2 pure native B <30 -> 原生", 29, "B", false, false, "success", "原生"},
		{"tier3 broadcast datacenter <30 -> empty", 22, "B", false, true, "success", ""},
		{"score == 30 residential -> empty", 30, "A", true, false, "success", ""},
		{"score > 30 native -> empty", 45, "B", false, false, "success", ""},
		{"tier D even if score <30 -> empty", 15, "D", true, false, "success", ""},
		{"negative score -> empty", -1, "S", true, false, "success", ""},
		{"untested status -> empty", 5, "S", true, false, "untested", ""},
		{"failed status -> empty", 5, "S", true, false, "failed", ""},
	}
	for _, tc := range labelCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolvePurityLabel(tc.score, tc.tier, tc.isResidential, tc.isBroadcast, tc.status); got != tc.want {
				t.Fatalf("ResolvePurityLabel(%d, %q, res=%v, bc=%v, %q) = %q, want %q",
					tc.score, tc.tier, tc.isResidential, tc.isBroadcast, tc.status, got, tc.want)
			}
		})
	}

	const nameRule = "$Name $PurityLabel $DuplicateIndex"
	renameCases := []struct {
		name string
		info NodeInfo
		want string
	}{
		{
			name: "upstream 家庭宽带 skips duplicate 家宽",
			info: NodeInfo{Name: "pro-家庭宽带-美国Wave-10X", QualityStatus: "success", PurityScore: 8, PurityTier: "S", IsResidential: true},
			want: "pro-家庭宽带-美国Wave-10X",
		},
		{
			name: "upstream 家宽 skips duplicate 家宽",
			info: NodeInfo{Name: "pxsn-🇹🇼台湾动态三网|家宽3", QualityStatus: "success", PurityScore: 5, PurityTier: "S", IsResidential: true},
			want: "pxsn-🇹🇼台湾动态三网|家宽3",
		},
		{
			name: "upstream Residential skips duplicate 家宽",
			info: NodeInfo{Name: "US-Residential-01", QualityStatus: "success", PurityScore: 10, PurityTier: "S", IsResidential: true},
			want: "US-Residential-01",
		},
		{
			name: "plain name appends 家宽",
			info: NodeInfo{Name: "lite-新加坡02", QualityStatus: "success", PurityScore: 12, PurityTier: "S", IsResidential: true},
			want: "lite-新加坡02 家宽",
		},
		{
			name: "upstream 家庭宽带 skips conflicting 原生",
			info: NodeInfo{Name: "pro-家庭宽带-日本Rakuten-2x", QualityStatus: "success", PurityScore: 18, PurityTier: "A", IsResidential: false, IsBroadcast: false},
			want: "pro-家庭宽带-日本Rakuten-2x",
		},
		{
			name: "upstream 原生 skips duplicate 原生",
			info: NodeInfo{Name: "pxsn-🇺🇸美国|原生-1", QualityStatus: "success", PurityScore: 14, PurityTier: "A", IsResidential: false, IsBroadcast: false},
			want: "pxsn-🇺🇸美国|原生-1",
		},
		{
			name: "upstream Native skips duplicate 原生",
			info: NodeInfo{Name: "JP-Native-01", QualityStatus: "success", PurityScore: 16, PurityTier: "A", IsResidential: false, IsBroadcast: false},
			want: "JP-Native-01",
		},
		{
			name: "plain name appends 原生",
			info: NodeInfo{Name: "pro-台湾01", QualityStatus: "success", PurityScore: 15, PurityTier: "A", IsResidential: false, IsBroadcast: false},
			want: "pro-台湾01 原生",
		},
		{
			name: "clean broadcast <30 stays clean without suffix",
			info: NodeInfo{Name: "pro-日本02", QualityStatus: "success", PurityScore: 25, PurityTier: "B", IsResidential: false, IsBroadcast: true, DuplicateIndex: 1},
			want: "pro-日本02 1",
		},
		{
			name: "score >=30 gets no suffix",
			info: NodeInfo{Name: "pro-美国03", QualityStatus: "success", PurityScore: 30, PurityTier: "A", IsResidential: true},
			want: "pro-美国03",
		},
	}
	for _, tc := range renameCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RenameNode(nameRule, tc.info); got != tc.want {
				t.Fatalf("RenameNode(%q, %q) = %q, want %q", nameRule, tc.info.Name, got, tc.want)
			}
		})
	}

	// 验证 $LinkName 规则按 info.LinkName 去重，且不含 $Name/$LinkName 的国家规则不做抑制
	if got := RenameNode("$LinkName $PurityLabel", NodeInfo{
		Name:          "custom-alias",
		LinkName:      "台湾住宅专线",
		QualityStatus: "success",
		PurityScore:   6,
		PurityTier:    "S",
		IsResidential: true,
	}); got != "台湾住宅专线" {
		t.Fatalf("$LinkName dedup = %q, want %q", got, "台湾住宅专线")
	}
	if got := RenameNode("$Flag$LinkCountryName $PurityLabel", NodeInfo{
		Name:            "pro-家庭宽带-美国Wave-10X",
		LinkName:        "pro-家庭宽带-美国Wave-10X",
		LinkCountry:     "US",
		LinkCountryName: "美国",
		QualityStatus:   "success",
		PurityScore:     6,
		PurityTier:      "S",
		IsResidential:   true,
	}); got != "🇺🇸美国 家宽" {
		t.Fatalf("non-$Name rule should NOT suppress $PurityLabel, got %q", got)
	}
}
