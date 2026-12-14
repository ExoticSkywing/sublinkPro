package models

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestNodeWithSortSerializesSortAndNodeNames(t *testing.T) {
	node := NodeWithSort{Node: Node{Name: "Remark", LinkName: "Original"}, Sort: 7}
	body, err := json.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		Name, LinkName, NameMode, EffectiveName string
		Sort                                    int
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if fields.Sort != 7 || fields.Name != "Remark" || fields.LinkName != "Original" || fields.NameMode != NodeNameModeLink || fields.EffectiveName != "Original" {
		t.Fatalf("unexpected sorted node JSON: %s", body)
	}
}

func TestNodeNamePlanLegacyRules(t *testing.T) {
	node := Node{
		ID: 1, Name: "Effective", LinkName: "Original", NameMode: NodeNameModeRemark,
		Link: "ss://first,ss://second", UnlockSummary: `{"providers":[{"provider":"OpenAI","status":"available","region":"US"},{"provider":"netflix","status":"partial"}]}`,
	}
	for _, tt := range []struct {
		rule string
		want []string
	}{
		{"", []string{"Effective", "Effective"}},
		{"$Name/$LinkName/$Unlock(openai)/$Unlock(netflix)/$Unlock(youtube_premium)/$UnlockStatus/$UnlockRegion", []string{
			"Effective/Original/解锁-US/部分/未检测/available/US", "Effective/Original/解锁-US/部分/未检测/available/US",
		}},
		{"$Name $DuplicateIndex", []string{"Effective", "Effective 1"}},
	} {
		plan := BuildNodeNamePlan([]Node{node}, "", tt.rule, nil)
		if got := plan.SplitNamesAt(0); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("rule %q: got %v, want %v", tt.rule, got, tt.want)
		}
	}
}

func TestLegacyNodeNameRuleKeepsLiteralServiceMarkTextAndArguments(t *testing.T) {
	for _, rule := range []string{
		`$Name/$ServiceMarks(v1)`,
		`$Name/$TagGroup(team$ServiceMarks({sample)`,
		`$Name/$Unlock(provider$ServiceMarks({sample)`,
		`$Name/$TagGroup(team$ServiceMarks({"services":[{"provider":"openai","label":"GPT","acceptedStatuses":["available"]}]})`,
	} {
		compiled, invalid := compileNodeNameRule(rule)
		if invalid != nil || compiled.legacy != rule {
			t.Errorf("legacy rule %q was reinterpreted: %+v, %+v", rule, compiled, invalid)
		}
	}
}

func TestLegacyUnlockVariableIgnoresUnrelatedSummaryFields(t *testing.T) {
	node := Node{
		LinkName:      "Original",
		UnlockSummary: `{"providers":[{"provider":"openai","status":"available","region":"US","detail":{"legacy":true}}],"updatedAt":1730000000}`,
	}
	const rule = `$Unlock(openai)/$Unlock/$UnlockStatus`
	if got := BuildNodeExportName(node, node.LinkName, rule, "", 1, 0); got != "解锁-US/未检测/未检测" {
		t.Fatalf("legacy values = %q", got)
	}
}

const testServiceMarksRule = `$Name$ServiceMarks({"prefix":" · ","services":[{"provider":"youtube_premium","label":"YT","acceptedStatuses":["available"]},{"provider":"openai","label":"GPT","acceptedStatuses":["available","partial"],"region":true}]})`

func TestNodeNameServiceMarks(t *testing.T) {
	for _, tt := range []struct {
		name    string
		summary string
		want    string
	}{
		{"all", `{"providers":[{"provider":" OpenAI ","status":"partial","region":"US"},{"provider":"YouTube-Premium","status":"available","region":"JP"}]}`, "香港 01 · YT · GPT-US"},
		{"some", `{"providers":[{"provider":"openai","status":" AVAILABLE "},{"provider":"youtube_premium","status":"restricted"}]}`, "香港 01 · GPT"},
		{"none", `{"providers":[{"provider":"openai","status":"reachable"}]}`, "香港 01"},
		{"missing", "", "香港 01"},
		{"damaged data", `{"providers":[`, "香港 01"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			node := Node{ID: 1, LinkName: "香港 01", Link: "ss://x", UnlockSummary: tt.summary}
			plan := BuildNodeNamePlan([]Node{node}, "", testServiceMarksRule, nil)
			if got := plan.NodeNameAt(0, node.ID); got != tt.want {
				t.Fatalf("planned name = %q, want %q", got, tt.want)
			}
			if got := BuildNodeExportName(node, node.LinkName, testServiceMarksRule, "ss", 1, 0); got != tt.want {
				t.Fatalf("single name = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNodeNameServiceMarksPreserveLiteralTextAndDuplicateIndexes(t *testing.T) {
	node := Node{ID: 1, LinkName: "Original", Link: "ss://x,ss://y", UnlockSummary: `{"providers":[{"provider":"openai","status":"available"}]}`}
	rule := `$ServiceMarks({"suffix":" / ","services":[{"provider":"openai","label":"A/\"未送中(字面量)\" $DuplicateIndex $Name","acceptedStatuses":["available"]}]})$Name`
	want := `A/"未送中(字面量)" $DuplicateIndex $Name / Original`
	plan := BuildNodeNamePlan([]Node{node}, "", rule, nil)
	if got := plan.SplitNamesAt(0); !reflect.DeepEqual(got, []string{want, want}) {
		t.Fatalf("literal mark names = %v", got)
	}
	plan = BuildNodeNamePlan([]Node{node}, "", rule+` $DuplicateIndex`, nil)
	if got := plan.SplitNamesAt(0); !reflect.DeepEqual(got, []string{want, want + " 1"}) {
		t.Fatalf("numbered mark names = %v", got)
	}
	if got := plan.NodeNameMap[node.ID]; got != want {
		t.Fatalf("node name reference = %q, want %q", got, want)
	}
}

func TestValidateNodeNameServiceMarks(t *testing.T) {
	for _, tt := range []struct {
		rule   string
		reason string
	}{
		{`$ServiceMarks({"services":[]})`, "services"},
		{`$ServiceMarks({"services":[{"label":"GPT","acceptedStatuses":["available"]}]})`, "provider"},
		{`$ServiceMarks({"services":[{"provider":"openai","label":" ","acceptedStatuses":["available"]}]})`, "label"},
		{`$ServiceMarks({"services":[{"provider":"openai","label":"GPT","acceptedStatuses":["all"]}]})`, "statuses"},
		{`$ServiceMarks({"services":[{"provider":"openai","label":"bad\nname","acceptedStatuses":["available"]}]})`, "text"},
		{`$ServiceMarks({"services":[{"provider":"openai","label":"GPT","acceptedStatuses":["available"]}],"separator":","})`, "text"},
		{`$ServiceMarks({"services":[{"provider":"openai","label":"A","acceptedStatuses":["available"]},{"provider":" OpenAI ","label":"B","acceptedStatuses":["partial"]}]})`, "duplicate"},
		{`$ServiceMarks({"services":[]}`, "syntax"},
	} {
		rule := testServiceMarksRule + tt.rule
		if got := ValidateNodeNameRule(rule); got == nil || got.Block != 2 || got.Reason != tt.reason {
			t.Errorf("validate %q = %+v, want block 2 with reason %q", tt.rule, got, tt.reason)
		}
		if got := BuildNodeExportName(Node{LinkName: "Original"}, "Original", rule, "", 1, 0); got != "Original" {
			t.Errorf("damaged template rendered %q, want effective name", got)
		}
	}
}

func TestNodeNamePlanPurityLabelAndDuplicateIndexSpaceCollapse(t *testing.T) {
	countryRuleCacheMu.Lock()
	prevRules := countryRuleCache.GetAll()
	countryRuleCache.LoadAll([]CountryRule{
		{ID: 1, CountryCode: "TW", CountryName: "台湾", Enabled: true},
		{ID: 2, CountryCode: "US", CountryName: "美国", Enabled: true},
	})
	countryRuleCacheMu.Unlock()
	t.Cleanup(func() {
		countryRuleCacheMu.Lock()
		countryRuleCache.LoadAll(prevRules)
		countryRuleCacheMu.Unlock()
	})

	nodes := []Node{
		{ID: 1, LinkName: "tw-s", Link: "ss://1", LinkCountry: "TW", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierS, PurityScore: 6, IsResidential: true},
		{ID: 2, LinkName: "tw-a-res", Link: "ss://2", LinkCountry: "TW", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierA, PurityScore: 18, IsResidential: true},
		{ID: 3, LinkName: "us-a-dc", Link: "ss://3", LinkCountry: "US", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierA, PurityScore: 14, IsResidential: false, IsBroadcast: false},
		{ID: 4, LinkName: "us-b", Link: "ss://4", LinkCountry: "US", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierB, PurityScore: 36, IsResidential: false},
		{ID: 5, LinkName: "us-c", Link: "ss://5", LinkCountry: "US", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierC, PurityScore: 55, IsResidential: false},
		{ID: 6, LinkName: "us-u", Link: "ss://6", LinkCountry: "US", QualityStatus: QualityStatusUntested, PurityTier: "", PurityScore: -1},
	}

	const rule = "$Flag$LinkCountryName $PurityLabel $DuplicateIndex"
	plan := BuildNodeNamePlan(nodes, "", rule, nil)
	want := []string{
		"🇨🇳台湾 家宽",
		"🇨🇳台湾 家宽 1",
		"🇺🇸美国 原生",
		"🇺🇸美国",
		"🇺🇸美国 1",
		"🇺🇸美国 2",
	}
	if !reflect.DeepEqual(plan.NodeNames, want) {
		t.Fatalf("planned purity names = %#v, want %#v", plan.NodeNames, want)
	}

	// 验证含 $ServiceMarks 的复合规则同样折叠多余双空格，并支持 $Name 原名智能去重
	marksRule := `$Flag$LinkCountryName $PurityLabel $DuplicateIndex$ServiceMarks({"prefix":" · ","services":[{"provider":"openai","label":"GPT","acceptedStatuses":["available"]}]})`
	marksNodes := []Node{
		{ID: 10, LinkName: "us-b1", Link: "ss://10", LinkCountry: "US", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierB, PurityScore: 36, UnlockSummary: `{"providers":[{"provider":"openai","status":"available"}]}`},
		{ID: 11, LinkName: "us-b2", Link: "ss://11", LinkCountry: "US", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierB, PurityScore: 42, UnlockSummary: `{"providers":[{"provider":"openai","status":"available"}]}`},
	}
	marksPlan := BuildNodeNamePlan(marksNodes, "", marksRule, nil)
	wantMarks := []string{
		"🇺🇸美国 · GPT",
		"🇺🇸美国 1 · GPT",
	}
	if !reflect.DeepEqual(marksPlan.NodeNames, wantMarks) {
		t.Fatalf("marks+purity names = %#v, want %#v", marksPlan.NodeNames, wantMarks)
	}

	dedupMarksRule := `$Name $PurityLabel $DuplicateIndex$ServiceMarks({"prefix":" · ","services":[{"provider":"openai","label":"GPT","acceptedStatuses":["available"]}]})`
	dedupNodes := []Node{
		{ID: 20, Name: "pro-家庭宽带-美国Wave-10X", LinkName: "pro-家庭宽带-美国Wave-10X", Link: "ss://20", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierS, PurityScore: 8, IsResidential: true, UnlockSummary: `{"providers":[{"provider":"openai","status":"available"}]}`},
		{ID: 21, Name: "pro-家庭宽带-日本Rakuten-2x", LinkName: "pro-家庭宽带-日本Rakuten-2x", Link: "ss://21", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierA, PurityScore: 16, IsResidential: false, IsBroadcast: false},
		{ID: 22, Name: "lite-新加坡02", LinkName: "lite-新加坡02", Link: "ss://22", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierS, PurityScore: 10, IsResidential: true},
		{ID: 23, Name: "pro-台湾01", LinkName: "pro-台湾01", Link: "ss://23", QualityStatus: QualityStatusSuccess, PurityTier: PurityTierA, PurityScore: 14, IsResidential: false, IsBroadcast: false},
	}
	dedupPlan := BuildNodeNamePlan(dedupNodes, "", dedupMarksRule, nil)
	wantDedup := []string{
		"pro-家庭宽带-美国Wave-10X · GPT",
		"pro-家庭宽带-日本Rakuten-2x",
		"lite-新加坡02 家宽",
		"pro-台湾01 原生",
	}
	if !reflect.DeepEqual(dedupPlan.NodeNames, wantDedup) {
		t.Fatalf("dedup marks+purity names = %#v, want %#v", dedupPlan.NodeNames, wantDedup)
	}
}

func BenchmarkNodeNamePlan(b *testing.B) {
	nodes := make([]Node, 1000)
	for i := range nodes {
		nodes[i] = Node{
			ID: i + 1, LinkName: fmt.Sprintf("Node %d", i), Link: "ss://x,ss://y",
			UnlockSummary: `{"providers":[{"provider":"youtube_premium","status":"available"},{"provider":"openai","status":"partial","region":"US"}]}`,
		}
	}
	for _, tt := range []struct{ name, rule string }{
		{"legacy", `$Name $Unlock(openai) $DuplicateIndex`},
		{"marks", testServiceMarksRule + ` $DuplicateIndex`},
	} {
		b.Run(tt.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				BuildNodeNamePlan(nodes, "", tt.rule, nil)
			}
		})
	}
}
