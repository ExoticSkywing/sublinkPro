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
		IsResidential:   false,
		DuplicateIndex:  0,
	}); got != "🇺🇸美国 原生" {
		t.Fatalf("A-tier native rename = %q, want %q", got, "🇺🇸美国 原生")
	}
}
