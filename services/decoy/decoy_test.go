package decoy_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	"sublink/database"
	"sublink/internal/testutil"
	"sublink/middlewares"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/services/decoy"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupDecoyServiceTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "decoy_service_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(
		&models.DecoyRule{},
		&models.SubLogs{},
		&models.Subcription{},
		&models.SubcriptionNode{},
		&models.SubcriptionGroup{},
		&models.SubcriptionAirport{},
		&models.SubcriptionScript{},
		&models.SubscriptionShare{},
		&models.Node{},
		&models.Script{},
		&models.GroupAirportSort{},
	); err != nil {
		t.Fatalf("auto migrate test tables: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	models.ResetDecoyRulesCache()
	if err := models.InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("init subcription cache: %v", err)
	}
	if err := models.InitSubLogsCache(); err != nil {
		t.Fatalf("init sublogs cache: %v", err)
	}
	if err := models.InitSubscriptionShareCache(); err != nil {
		t.Fatalf("init share cache: %v", err)
	}
	if err := models.InitDecoyRulesCache(); err != nil {
		t.Fatalf("init decoy rules cache: %v", err)
	}

	t.Cleanup(func() {
		models.WaitForPendingDecoyHits()
		models.WaitForPendingAccessRecords()
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		models.ResetDecoyRulesCache()
		testutil.CloseDB(t, db)
	})

	return db
}

func makeTestSSLink(name, server string, port int) string {
	return protocol.EncodeSSURL(protocol.Ss{
		Name:   name,
		Server: server,
		Port:   port,
		Param: protocol.Param{
			Cipher:   "aes-128-gcm",
			Password: "testpass1234",
		},
	})
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestEvaluateIPCIDRPriorityAndScope(t *testing.T) {
	setupDecoyServiceTestDB(t)

	// 禁用规则不应命中
	disabled := &models.DecoyRule{
		Name:         "disabled-high-prio",
		Enabled:      false,
		Priority:     1,
		ScopeType:    models.DecoyScopeAll,
		MatchType:    models.DecoyMatchIPCIDR,
		IPList:       "203.0.113.10",
		TargetType:   models.DecoyTargetGroups,
		TargetGroups: []string{"禁用池"},
	}
	if err := disabled.Create(); err != nil {
		t.Fatalf("create disabled rule: %v", err)
	}

	// 低优先级全局规则（支持 CIDR 与 IPv6）
	globalRule := &models.DecoyRule{
		Name:                "global-cidr",
		Enabled:             true,
		Priority:            100,
		ScopeType:           models.DecoyScopeAll,
		MatchType:           models.DecoyMatchIPCIDR,
		IPList:              "203.0.113.0/24\n2001:db8:abcd::/48",
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"蜜罐池"},
		UpdateIntervalHours: 72,
	}
	if err := globalRule.Create(); err != nil {
		t.Fatalf("create global rule: %v", err)
	}

	// 高优先级分享级规则
	shareRule := &models.DecoyRule{
		Name:                "share-exact",
		Enabled:             true,
		Priority:            10,
		ScopeType:           models.DecoyScopeShare,
		ShareID:             42,
		MatchType:           models.DecoyMatchIPCIDR,
		IPList:              "203.0.113.10",
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"精准诱饵"},
		UpdateIntervalHours: 96,
	}
	if err := shareRule.Create(); err != nil {
		t.Fatalf("create share rule: %v", err)
	}

	// ShareID=42 时应优先命中 priority=10 的 shareRule（支持 IPv4-mapped IPv6 归一化）
	dec, hit := decoy.Evaluate(decoy.EvalInput{
		IP:             "::ffff:203.0.113.10",
		UA:             "FlClash/0.8.76",
		SubscriptionID: 1,
		ShareID:        42,
	})
	if !hit || dec == nil {
		t.Fatalf("expected share rule hit")
	}
	if dec.RuleID != shareRule.ID || dec.Label != "分组: 精准诱饵" || dec.UpdateIntervalHours != 96 {
		t.Fatalf("unexpected share decision: %+v", dec)
	}

	// ShareID=99 时 shareRule 不适用，应回落命中 globalRule CIDR
	dec2, hit2 := decoy.Evaluate(decoy.EvalInput{
		IP:             "203.0.113.10",
		SubscriptionID: 1,
		ShareID:        99,
	})
	if !hit2 || dec2 == nil || dec2.RuleID != globalRule.ID || dec2.Label != "分组: 蜜罐池" {
		t.Fatalf("expected global CIDR fallback hit, got hit=%v dec=%+v", hit2, dec2)
	}

	// IPv6 CIDR 命中测试
	dec3, hit3 := decoy.Evaluate(decoy.EvalInput{
		IP:             "2001:db8:abcd::99",
		SubscriptionID: 1,
		ShareID:        99,
	})
	if !hit3 || dec3 == nil || dec3.RuleID != globalRule.ID {
		t.Fatalf("expected IPv6 CIDR hit, got hit=%v dec=%+v", hit3, dec3)
	}

	// 未在列表内的 IP 不应命中
	if dec4, hit4 := decoy.Evaluate(decoy.EvalInput{IP: "198.51.100.88", SubscriptionID: 1, ShareID: 42}); hit4 || dec4 != nil {
		t.Fatalf("expected non-matching IP to miss, got %+v", dec4)
	}

	models.WaitForPendingDecoyHits()
	reloadedShare, err := models.GetDecoyRuleByID(shareRule.ID)
	if err != nil || reloadedShare.HitCount != 1 {
		t.Fatalf("expected shareRule HitCount=1, got %+v err=%v", reloadedShare, err)
	}
	reloadedGlobal, err := models.GetDecoyRuleByID(globalRule.ID)
	if err != nil || reloadedGlobal.HitCount != 2 {
		t.Fatalf("expected globalRule HitCount=2, got %+v err=%v", reloadedGlobal, err)
	}
}

func TestEvaluateAutoScraperNonChinaBareUAAndNoFalsePositives(t *testing.T) {
	setupDecoyServiceTestDB(t)

	restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
		switch ip {
		case "45.76.10.20":
			return "🇺🇸美国洛杉矶", nil
		case "43.132.10.20":
			return "🇭🇰中国香港", nil
		case "114.114.114.114":
			return "🇨🇳中国江苏南京 (电信)", nil
		case "119.29.29.29":
			return "中国北京", nil
		case "8.8.4.4":
			return "", errors.New("geoip unavailable")
		default:
			return "未知位置", nil
		}
	})
	defer restoreGeo()

	autoRule := &models.DecoyRule{
		Name:                "auto-overseas-scraper",
		Enabled:             true,
		Priority:            50,
		ScopeType:           models.DecoyScopeAll,
		MatchType:           models.DecoyMatchAutoScraper,
		NonChinaOnly:        true,
		BareUAs:             strings.Join(decoy.DefaultBareUAs, "\n"),
		MinHitCount:         50,
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"蜜罐池"},
		UpdateIntervalHours: 72,
	}
	if err := autoRule.Create(); err != nil {
		t.Fatalf("create auto_scraper rule: %v", err)
	}

	// 应命中的爬虫样本
	shouldHit := []struct {
		name  string
		input decoy.EvalInput
		want  string
	}{
		{
			name:  "US bare clash.meta lowercase",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "clash.meta"},
			want:  "auto_scraper:ua",
		},
		{
			name:  "US bare Clash.Meta mixed case",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "  Clash.Meta  "},
			want:  "auto_scraper:ua",
		},
		{
			name:  "HK Go-http-client prefix",
			input: decoy.EvalInput{IP: "43.132.10.20", UA: "Go-http-client/1.1"},
			want:  "auto_scraper:ua",
		},
		{
			name:  "US python-requests prefix",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "python-requests/2.31.0"},
			want:  "auto_scraper:ua",
		},
		{
			name:  "US curl prefix",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "curl/8.5.0"},
			want:  "auto_scraper:ua",
		},
		{
			name:  "US wget prefix",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "Wget/1.21.4"},
			want:  "auto_scraper:ua",
		},
		{
			name:  "US high hit count threshold",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "FlClash/0.8.76", CurrentLogCount: 50},
			want:  "auto_scraper:hit_count",
		},
	}

	for _, tc := range shouldHit {
		t.Run("hit/"+tc.name, func(t *testing.T) {
			dec, hit := decoy.EvaluateDryRun(tc.input)
			if !hit || dec == nil {
				t.Fatalf("expected hit for %s, got miss", tc.name)
			}
			if dec.MatchReason != tc.want {
				t.Fatalf("expected reason %q, got %q", tc.want, dec.MatchReason)
			}
		})
	}

	// 绝对不能误伤的真实客户端 / 大陆 IP / 私网 IP / GeoIP 不可用样本
	shouldMiss := []struct {
		name  string
		input decoy.EvalInput
	}{
		{
			name:  "US clash-verge client",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "clash-verge/v2.5.10", CurrentLogCount: 5},
		},
		{
			name:  "US FlClash client",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "FlClash/0.8.76", CurrentLogCount: 5},
		},
		{
			name:  "US ClashMetaForAndroid client",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "ClashMetaForAndroid/2.11", CurrentLogCount: 5},
		},
		{
			name:  "US versioned clash.meta/v1.18 does not exact-match clash.meta",
			input: decoy.EvalInput{IP: "45.76.10.20", UA: "clash.meta/v1.18.0", CurrentLogCount: 5},
		},
		{
			name:  "Mainland CN IP with bare clash.meta",
			input: decoy.EvalInput{IP: "114.114.114.114", UA: "clash.meta", CurrentLogCount: 100},
		},
		{
			name:  "Mainland CN IP without flag emoji",
			input: decoy.EvalInput{IP: "119.29.29.29", UA: "curl/8.5.0", CurrentLogCount: 100},
		},
		{
			name:  "Private RFC1918 IP",
			input: decoy.EvalInput{IP: "192.168.1.25", UA: "clash.meta", CurrentLogCount: 100},
		},
		{
			name:  "Loopback IP",
			input: decoy.EvalInput{IP: "127.0.0.1", UA: "curl/8.5.0", CurrentLogCount: 100},
		},
		{
			name:  "CGNAT IP",
			input: decoy.EvalInput{IP: "100.64.10.10", UA: "clash.meta", CurrentLogCount: 100},
		},
		{
			name:  "GeoIP error fails safe",
			input: decoy.EvalInput{IP: "8.8.4.4", UA: "clash.meta", CurrentLogCount: 100},
		},
	}

	for _, tc := range shouldMiss {
		t.Run("miss/"+tc.name, func(t *testing.T) {
			if dec, hit := decoy.EvaluateDryRun(tc.input); hit || dec != nil {
				t.Fatalf("expected NO hit for %s, but matched %+v", tc.name, dec)
			}
		})
	}
}

func TestResolveTargetGroupsSubscriptionSelfLoopAndBlackholeFallback(t *testing.T) {
	db := setupDecoyServiceTestDB(t)

	// 准备真实节点分组与诱饵节点分组
	realNode := models.Node{
		Name:     "REAL-VIP-01",
		LinkName: "REAL-VIP-01",
		Link:     makeTestSSLink("REAL-VIP-01", "203.0.113.200", 8388),
		Protocol: "ss",
		Group:    "付费高速池",
		Source:   "manual",
	}
	if err := realNode.Add(); err != nil {
		t.Fatalf("add realNode: %v", err)
	}

	decoyNode1 := models.Node{
		Name:     "DECOY-01",
		LinkName: "DECOY-01",
		Link:     makeTestSSLink("DECOY-01", "198.51.100.11", 443),
		Protocol: "ss",
		Group:    "蜜罐池",
		Source:   "manual",
	}
	if err := decoyNode1.Add(); err != nil {
		t.Fatalf("add decoyNode1: %v", err)
	}

	decoyNode2 := models.Node{
		Name:     "TRASH-01",
		LinkName: "TRASH-01",
		Link:     makeTestSSLink("TRASH-01", "198.51.100.22", 443),
		Protocol: "ss",
		Group:    "垃圾池",
		Source:   "manual",
	}
	if err := decoyNode2.Add(); err != nil {
		t.Fatalf("add decoyNode2: %v", err)
	}

	// 原订阅（含真实节点与模板配置）
	origSub := models.Subcription{
		Name:                  "elexfree",
		Config:                `{"clash":"template/clash.yaml","surge":"template/surge.conf"}`,
		RefreshUsageOnRequest: true,
		UpdateInterval:        12,
	}
	if err := db.Create(&origSub).Error; err != nil {
		t.Fatalf("create origSub: %v", err)
	}
	if err := db.Create(&models.SubcriptionNode{SubcriptionID: origSub.ID, NodeID: realNode.ID, Sort: 0}).Error; err != nil {
		t.Fatalf("attach real node to origSub: %v", err)
	}
	origSub.Nodes = []models.Node{realNode}

	// 诱饵目标订阅（无独立 Config，验证回落沿用 origSub.Config）
	trashSub := models.Subcription{
		Name:                  "垃圾池订阅",
		Config:                "",
		RefreshUsageOnRequest: true,
		UpdateInterval:        6,
	}
	if err := db.Create(&trashSub).Error; err != nil {
		t.Fatalf("create trashSub: %v", err)
	}
	if err := db.Create(&models.SubcriptionGroup{SubcriptionID: trashSub.ID, GroupName: "垃圾池", Sort: 0}).Error; err != nil {
		t.Fatalf("attach group to trashSub: %v", err)
	}

	// 空目标订阅
	emptySub := models.Subcription{
		Name: "空订阅",
	}
	if err := db.Create(&emptySub).Error; err != nil {
		t.Fatalf("create emptySub: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("reload subcription cache: %v", err)
	}

	// 1. 分组投喂模式
	groupDec := &decoy.Decision{
		RuleID:              1,
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"蜜罐池"},
		UpdateIntervalHours: 72,
	}
	resGroup := decoy.ResolveTarget(groupDec, origSub)
	if resGroup.Name != origSub.Name {
		t.Fatalf("expected original sub name preserved, got %q", resGroup.Name)
	}
	if resGroup.Config != origSub.Config {
		t.Fatalf("expected original sub config inherited, got %q", resGroup.Config)
	}
	if resGroup.RefreshUsageOnRequest {
		t.Fatalf("expected RefreshUsageOnRequest=false on decoy response")
	}
	if resGroup.UpdateInterval != 72 {
		t.Fatalf("expected UpdateInterval=72, got %d", resGroup.UpdateInterval)
	}
	if len(resGroup.Nodes) != 1 || resGroup.Nodes[0].Name != "DECOY-01" {
		t.Fatalf("expected only DECOY-01 node, got %+v", resGroup.Nodes)
	}

	// 2. 订阅投喂模式
	subDec := &decoy.Decision{
		RuleID:               2,
		TargetType:           models.DecoyTargetSubscription,
		TargetSubscriptionID: trashSub.ID,
		UpdateIntervalHours:  48,
	}
	resSub := decoy.ResolveTarget(subDec, origSub, "clash")
	if resSub.Name != origSub.Name {
		t.Fatalf("expected original sub name preserved for stealth, got %q", resSub.Name)
	}
	if resSub.Config != origSub.Config {
		t.Fatalf("expected fallback to originalSub.Config when targetSub.Config is empty, got %q", resSub.Config)
	}
	if resSub.RefreshUsageOnRequest {
		t.Fatalf("expected RefreshUsageOnRequest=false")
	}
	if resSub.UpdateInterval != 48 {
		t.Fatalf("expected UpdateInterval=48, got %d", resSub.UpdateInterval)
	}
	if len(resSub.Nodes) != 1 || resSub.Nodes[0].Name != "TRASH-01" {
		t.Fatalf("expected TRASH-01 node from trashSub, got %+v", resSub.Nodes)
	}

	// 3. 空目标安全兜底（空分组、空订阅、自循环订阅）：绝不泄露真实节点且必须构造伪装黑洞 SS 节点
	fallbackCases := []struct {
		name     string
		decision *decoy.Decision
	}{
		{
			name: "empty group target",
			decision: &decoy.Decision{
				RuleID:       3,
				TargetType:   models.DecoyTargetGroups,
				TargetGroups: []string{"不存在的空分组"},
			},
		},
		{
			name: "empty subscription target",
			decision: &decoy.Decision{
				RuleID:               4,
				TargetType:           models.DecoyTargetSubscription,
				TargetSubscriptionID: emptySub.ID,
			},
		},
		{
			name: "self-loop target subscription",
			decision: &decoy.Decision{
				RuleID:               5,
				TargetType:           models.DecoyTargetSubscription,
				TargetSubscriptionID: origSub.ID,
			},
		},
	}

	for _, tc := range fallbackCases {
		t.Run(tc.name, func(t *testing.T) {
			res := decoy.ResolveTarget(tc.decision, origSub)
			if res.RefreshUsageOnRequest {
				t.Fatalf("expected RefreshUsageOnRequest=false")
			}
			if res.Config != origSub.Config {
				t.Fatalf("expected originalSub.Config preserved")
			}
			if len(res.Nodes) != 1 {
				t.Fatalf("expected 1 blackhole fallback node, got %d", len(res.Nodes))
			}
			n := res.Nodes[0]
			if n.Name == "REAL-VIP-01" || strings.Contains(n.Link, "203.0.113.200") {
				t.Fatalf("LEAKED real node in fallback: %+v", n)
			}
			if n.Name != decoy.BlackholeNodeName || n.Protocol != "ss" {
				t.Fatalf("unexpected blackhole node metadata: %+v", n)
			}
			if strings.Contains(strings.ToLower(n.Link), "placeholder.invalid") || containsHan(n.Name) || containsHan(n.Link) {
				t.Fatalf("blackhole node exposes placeholder or Chinese text: name=%q link=%q", n.Name, n.Link)
			}
			decoded, err := protocol.DecodeSSURL(n.Link)
			if err != nil {
				t.Fatalf("decode blackhole SS link failed: %v", err)
			}
			if decoded.Server != "198.51.100.1" || decoded.Param.Cipher != "aes-128-gcm" || decoded.Name != "HK-Edge-01" {
				t.Fatalf("unexpected decoded blackhole SS node: %+v", decoded)
			}
		})
	}
}

func TestListTargetOptions(t *testing.T) {
	db := setupDecoyServiceTestDB(t)

	// 2 个 "蜜罐池" 节点，1 个 "垃圾池" 节点，1 个空分组节点（应被排除）
	for _, n := range []models.Node{
		{Name: "h1", LinkName: "h1", Link: makeTestSSLink("h1", "198.51.100.1", 443), Protocol: "ss", Group: "蜜罐池", Source: "manual"},
		{Name: "h2", LinkName: "h2", Link: makeTestSSLink("h2", "198.51.100.2", 443), Protocol: "ss", Group: "蜜罐池", Source: "manual"},
		{Name: "t1", LinkName: "t1", Link: makeTestSSLink("t1", "198.51.100.3", 443), Protocol: "ss", Group: "垃圾池", Source: "manual"},
		{Name: "u1", LinkName: "u1", Link: makeTestSSLink("u1", "198.51.100.4", 443), Protocol: "ss", Group: "", Source: "manual"},
	} {
		nodeCopy := n
		if err := nodeCopy.Add(); err != nil {
			t.Fatalf("add node %s: %v", n.Name, err)
		}
	}

	sub := models.Subcription{Name: "honey-sub"}
	if err := db.Create(&sub).Error; err != nil {
		t.Fatalf("create sub: %v", err)
	}
	if err := db.Create(&models.SubcriptionGroup{SubcriptionID: sub.ID, GroupName: "蜜罐池", Sort: 0}).Error; err != nil {
		t.Fatalf("attach group: %v", err)
	}

	opts := decoy.ListTargetOptions()
	if len(opts.Groups) != 2 {
		t.Fatalf("expected 2 non-empty groups, got %+v", opts.Groups)
	}
	groupMap := map[string]int{}
	for _, g := range opts.Groups {
		groupMap[g.Name] = g.Count
	}
	if groupMap["蜜罐池"] != 2 || groupMap["垃圾池"] != 1 {
		t.Fatalf("unexpected group counts: %+v", opts.Groups)
	}

	if len(opts.Subscriptions) != 1 || opts.Subscriptions[0].ID != sub.ID || opts.Subscriptions[0].NodeCount != 2 {
		t.Fatalf("unexpected subscription options: %+v", opts.Subscriptions)
	}
	if len(opts.DefaultBareUAs) != len(decoy.DefaultBareUAs) {
		t.Fatalf("unexpected DefaultBareUAs: %+v", opts.DefaultBareUAs)
	}
}

func TestQuickAssignAndQuickRemoveIP(t *testing.T) {
	setupDecoyServiceTestDB(t)

	restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
		return "🇺🇸美国洛杉矶", nil
	})
	defer restoreGeo()

	// 1. 新建单 IP 规则
	rule1, err := decoy.QuickAssignIP(decoy.QuickAssignInput{
		IP:             "45.76.10.20",
		Mode:           decoy.QuickAssignModeNewRule,
		ScopeType:      models.DecoyScopeShare,
		SubscriptionID: 1,
		ShareID:        7,
		TargetType:     models.DecoyTargetGroups,
		TargetGroups:   []string{"蜜罐池"},
	})
	if err != nil {
		t.Fatalf("quick assign new_rule: %v", err)
	}
	if rule1.UpdateIntervalHours != models.DefaultDecoyUpdateIntervalHours || rule1.IPList != "45.76.10.20" {
		t.Fatalf("unexpected new rule: %+v", rule1)
	}

	// 2. 追加 IP 到已有规则（去重验证）
	rule1Updated, err := decoy.QuickAssignIP(decoy.QuickAssignInput{
		IP:     "45.76.10.21",
		Mode:   decoy.QuickAssignModeAppendRule,
		RuleID: rule1.ID,
	})
	if err != nil {
		t.Fatalf("quick assign append_rule: %v", err)
	}
	if rule1Updated.IPList != "45.76.10.20\n45.76.10.21" {
		t.Fatalf("unexpected appended IPList: %q", rule1Updated.IPList)
	}
	// 重复追加同一 IP 不应产生重复项
	rule1Dedup, err := decoy.QuickAssignIP(decoy.QuickAssignInput{
		IP:     "45.76.10.21",
		Mode:   decoy.QuickAssignModeAppendRule,
		RuleID: rule1.ID,
	})
	if err != nil || rule1Dedup.IPList != "45.76.10.20\n45.76.10.21" {
		t.Fatalf("expected deduplicated IPList, got %q err=%v", rule1Dedup.IPList, err)
	}

	// 再建一条全局单 IP 规则 + 一条自动爬虫规则 + 一条宽网段规则（不应被单 IP 移除误删）
	singleRule, err := decoy.QuickAssignIP(decoy.QuickAssignInput{
		IP:           "45.76.10.20",
		Mode:         decoy.QuickAssignModeNewRule,
		ScopeType:    models.DecoyScopeAll,
		TargetType:   models.DecoyTargetGroups,
		TargetGroups: []string{"蜜罐池"},
	})
	if err != nil {
		t.Fatalf("create single global rule: %v", err)
	}
	cidrRule := &models.DecoyRule{
		Name:         "wide-cidr",
		Enabled:      true,
		Priority:     90,
		ScopeType:    models.DecoyScopeAll,
		MatchType:    models.DecoyMatchIPCIDR,
		IPList:       "45.76.10.0/24",
		TargetType:   models.DecoyTargetGroups,
		TargetGroups: []string{"蜜罐池"},
	}
	if err := cidrRule.Create(); err != nil {
		t.Fatalf("create wide cidr rule: %v", err)
	}
	autoRule := &models.DecoyRule{
		Name:         "auto-ua",
		Enabled:      true,
		Priority:     100,
		ScopeType:    models.DecoyScopeAll,
		MatchType:    models.DecoyMatchAutoScraper,
		NonChinaOnly: true,
		BareUAs:      "clash.meta",
		TargetType:   models.DecoyTargetGroups,
		TargetGroups: []string{"蜜罐池"},
	}
	if err := autoRule.Create(); err != nil {
		t.Fatalf("create auto rule: %v", err)
	}

	// 记录对应访问日志，验证 QuickRemoveIP 会清理日志上的诱饵标记并检测 stillMatchedAutoRule
	subLog := &models.SubLogs{
		IP:            "45.76.10.20",
		SubcriptionID: 1,
		ShareID:       7,
		Count:         3,
		UA:            "clash.meta",
		DecoyRuleID:   rule1.ID,
		DecoyLabel:    "分组: 蜜罐池",
	}
	if err := subLog.Add(); err != nil {
		t.Fatalf("add subLog: %v", err)
	}

	// 3. 移除 45.76.10.20：
	// - rule1 剩下 45.76.10.21（保留并更新）
	// - singleRule IP 清空（自动删除）
	// - cidrRule (/24) 保持原样不误删
	// - stillMatchedAutoRule 为 true（因为日志 UA 为 clash.meta 且非大陆 IP）
	remRes, err := decoy.QuickRemoveIP(decoy.QuickRemoveInput{
		IP:             "45.76.10.20",
		SubscriptionID: 1,
		ShareID:        7,
	})
	if err != nil {
		t.Fatalf("quick remove ip: %v", err)
	}
	if remRes.RemovedCount != 2 || len(remRes.AffectedRuleIDs) != 2 {
		t.Fatalf("expected 2 affected rules (rule1 + singleRule), got %+v", remRes)
	}
	if !remRes.StillMatchedAutoRule {
		t.Fatalf("expected StillMatchedAutoRule=true for non-CN clash.meta IP")
	}

	afterRule1, err := models.GetDecoyRuleByID(rule1.ID)
	if err != nil || afterRule1.IPList != "45.76.10.21" {
		t.Fatalf("expected rule1 to retain 45.76.10.21, got %+v err=%v", afterRule1, err)
	}
	if _, err := models.GetDecoyRuleByID(singleRule.ID); err == nil {
		t.Fatalf("expected empty singleRule to be auto-deleted")
	}
	afterCidr, err := models.GetDecoyRuleByID(cidrRule.ID)
	if err != nil || afterCidr.IPList != "45.76.10.0/24" {
		t.Fatalf("expected wide /24 cidr rule untouched, got %+v err=%v", afterCidr, err)
	}

	reloadedLog, ok := models.FindSubLog(1, 7, "45.76.10.20")
	if !ok || reloadedLog.DecoyRuleID != 0 || reloadedLog.DecoyLabel != "" {
		t.Fatalf("expected SubLogs decoy fields cleared after quick-remove, got ok=%v log=%+v", ok, reloadedLog)
	}
}

func TestMiddlewareGetIpRecordsAndClearsDecoyFields(t *testing.T) {
	db := setupDecoyServiceTestDB(t)
	gin.SetMode(gin.TestMode)

	sub := models.Subcription{Name: "elexfree"}
	if err := db.Create(&sub).Error; err != nil {
		t.Fatalf("create sub: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		t.Fatalf("reload sub cache: %v", err)
	}

	hitDecoy := true
	r := gin.New()
	r.GET("/c", middlewares.GetIp, func(c *gin.Context) {
		c.Set("subname", "elexfree")
		c.Set("shareID", 11)
		if hitDecoy {
			c.Set(decoy.ContextKeyRuleID, 77)
			c.Set(decoy.ContextKeyLabel, "分组: 蜜罐池")
		}
		c.String(http.StatusOK, "ok")
	})

	// 第 1 次请求命中诱饵
	req1 := httptest.NewRequest(http.MethodGet, "/c", nil)
	req1.RemoteAddr = "198.51.100.42:12345"
	req1.Header.Set("User-Agent", "clash.meta")
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, req1)

	logAfterHit, ok := models.FindSubLog(sub.ID, 11, "198.51.100.42")
	if !ok || logAfterHit.DecoyRuleID != 77 || logAfterHit.DecoyLabel != "分组: 蜜罐池" || logAfterHit.Count != 1 {
		t.Fatalf("expected decoy log recorded on first hit, got ok=%v log=%+v", ok, logAfterHit)
	}

	// 第 2 次请求恢复正常（未设置 decoyRuleID / decoyLabel），应显式清零 DB 与缓存中的诱饵状态
	hitDecoy = false
	req2 := httptest.NewRequest(http.MethodGet, "/c", nil)
	req2.RemoteAddr = "198.51.100.42:12346"
	req2.Header.Set("User-Agent", "FlClash/0.8.76")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)

	logAfterNormal, ok := models.FindSubLog(sub.ID, 11, "198.51.100.42")
	if !ok || logAfterNormal.DecoyRuleID != 0 || logAfterNormal.DecoyLabel != "" || logAfterNormal.Count != 2 {
		t.Fatalf("expected decoy fields cleared on normal request, got ok=%v log=%+v", ok, logAfterNormal)
	}
	var dbLog models.SubLogs
	if err := db.First(&dbLog, logAfterNormal.ID).Error; err != nil {
		t.Fatalf("reload dbLog: %v", err)
	}
	if dbLog.DecoyRuleID != 0 || dbLog.DecoyLabel != "" {
		t.Fatalf("expected DB decoy fields cleared, got %+v", dbLog)
	}
}

func TestEvaluateExcludeIPListBypassesAutoScraperAndCIDR(t *testing.T) {
	setupDecoyServiceTestDB(t)

	restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
		return "🇯🇵日本东京", nil
	})
	defer restoreGeo()

	// 1. auto_scraper 规则排除用户自建东京机器 185.200.65.84
	autoRule := &models.DecoyRule{
		Name:                "auto-scraper-tokyo-exclude",
		Enabled:             true,
		Priority:            50,
		ScopeType:           models.DecoyScopeAll,
		MatchType:           models.DecoyMatchAutoScraper,
		NonChinaOnly:        true,
		BareUAs:             "clash.meta\ncurl/",
		ExcludeIPList:       "185.200.65.84",
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"蜜罐池"},
		UpdateIntervalHours: 72,
	}
	if err := autoRule.Create(); err != nil {
		t.Fatalf("create auto rule: %v", err)
	}

	// 185.200.65.84 即使使用裸 clash.meta UA 也必须直接放行
	if dec, hit := decoy.EvaluateDryRun(decoy.EvalInput{
		IP:             "185.200.65.84",
		UA:             "clash.meta",
		SubscriptionID: 1,
		ShareID:        4,
	}); hit || dec != nil {
		t.Fatalf("expected excluded IP 185.200.65.84 to bypass auto_scraper, got %+v", dec)
	}
	// IPv4-mapped IPv6 形式也应同样被排除放行
	if dec, hit := decoy.EvaluateDryRun(decoy.EvalInput{
		IP:             "::ffff:185.200.65.84",
		UA:             "curl/8.5.0",
		SubscriptionID: 1,
		ShareID:        4,
	}); hit || dec != nil {
		t.Fatalf("expected mapped excluded IP to bypass auto_scraper, got %+v", dec)
	}
	// 同机房其他未在白名单的 IP 仍正常命中 auto_scraper
	if dec, hit := decoy.EvaluateDryRun(decoy.EvalInput{
		IP:             "185.200.65.99",
		UA:             "clash.meta",
		SubscriptionID: 1,
		ShareID:        4,
	}); !hit || dec == nil || dec.RuleID != autoRule.ID {
		t.Fatalf("expected non-excluded Tokyo IP to still hit auto_scraper, got hit=%v dec=%+v", hit, dec)
	}

	// 2. CIDR 排除白名单测试：ip_cidr 规则覆盖 /16，excludeIpList 放行 /24
	cidrRule := &models.DecoyRule{
		Name:                "cidr-with-subnet-exclude",
		Enabled:             true,
		Priority:            10,
		ScopeType:           models.DecoyScopeAll,
		MatchType:           models.DecoyMatchIPCIDR,
		IPList:              "185.200.0.0/16",
		ExcludeIPList:       "185.200.65.0/24",
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"垃圾池"},
		UpdateIntervalHours: 72,
	}
	if err := cidrRule.Create(); err != nil {
		t.Fatalf("create cidr rule: %v", err)
	}

	// 185.200.65.84 同时被两条规则排除，最终完全放行
	if dec, hit := decoy.EvaluateDryRun(decoy.EvalInput{
		IP:             "185.200.65.84",
		UA:             "clash.meta",
		SubscriptionID: 1,
		ShareID:        4,
	}); hit || dec != nil {
		t.Fatalf("expected 185.200.65.84 to bypass both cidr and auto rules, got %+v", dec)
	}
	// 185.200.65.99 被高优先级 cidrRule (/24 白名单) 跳过，但仍落入低优先级 autoRule
	if dec, hit := decoy.EvaluateDryRun(decoy.EvalInput{
		IP:             "185.200.65.99",
		UA:             "clash.meta",
		SubscriptionID: 1,
		ShareID:        4,
	}); !hit || dec == nil || dec.RuleID != autoRule.ID {
		t.Fatalf("expected 185.200.65.99 to skip cidrRule and match autoRule, got hit=%v dec=%+v", hit, dec)
	}
	// 185.200.66.10 不在 /24 排除网段中，优先命中高优先级 cidrRule
	if dec, hit := decoy.EvaluateDryRun(decoy.EvalInput{
		IP:             "185.200.66.10",
		UA:             "FlClash/0.8.76",
		SubscriptionID: 1,
		ShareID:        4,
	}); !hit || dec == nil || dec.RuleID != cidrRule.ID {
		t.Fatalf("expected 185.200.66.10 to hit cidrRule, got hit=%v dec=%+v", hit, dec)
	}
}

func TestQuickExcludeAndQuickUnexcludeIP(t *testing.T) {
	setupDecoyServiceTestDB(t)

	restoreGeo := decoy.SetGeoLocationLookupForTest(func(ip string) (string, error) {
		return "🇯🇵日本东京", nil
	})
	defer restoreGeo()

	autoRule := &models.DecoyRule{
		Name:                "auto-scraper-global",
		Enabled:             true,
		Priority:            100,
		ScopeType:           models.DecoyScopeAll,
		MatchType:           models.DecoyMatchAutoScraper,
		NonChinaOnly:        true,
		BareUAs:             "clash.meta",
		ExcludeIPList:       "198.51.100.0/24", // 已有宽网段白名单，后续取消单个 IP 放行时不应误删
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"蜜罐池"},
		UpdateIntervalHours: 72,
	}
	if err := autoRule.Create(); err != nil {
		t.Fatalf("create autoRule: %v", err)
	}

	cidrRule := &models.DecoyRule{
		Name:                "cidr-sub1",
		Enabled:             true,
		Priority:            50,
		ScopeType:           models.DecoyScopeSubscription,
		SubscriptionID:      1,
		MatchType:           models.DecoyMatchIPCIDR,
		IPList:              "185.200.65.0/24",
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"垃圾池"},
		UpdateIntervalHours: 72,
	}
	if err := cidrRule.Create(); err != nil {
		t.Fatalf("create cidrRule: %v", err)
	}

	otherSubAuto := &models.DecoyRule{
		Name:                "auto-sub2",
		Enabled:             true,
		Priority:            80,
		ScopeType:           models.DecoyScopeSubscription,
		SubscriptionID:      2,
		MatchType:           models.DecoyMatchAutoScraper,
		NonChinaOnly:        true,
		BareUAs:             "clash.meta",
		TargetType:          models.DecoyTargetGroups,
		TargetGroups:        []string{"蜜罐池"},
		UpdateIntervalHours: 72,
	}
	if err := otherSubAuto.Create(); err != nil {
		t.Fatalf("create otherSubAuto: %v", err)
	}

	// 记录访问日志（模拟 185.200.65.84 刚被诱饵规则命中打标）
	subLog := &models.SubLogs{
		IP:            "185.200.65.84",
		SubcriptionID: 1,
		ShareID:       4,
		Count:         2,
		UA:            "clash.meta",
		DecoyRuleID:   autoRule.ID,
		DecoyLabel:    "分组: 蜜罐池",
	}
	if err := subLog.Add(); err != nil {
		t.Fatalf("add subLog: %v", err)
	}

	// 1. 一键放行（未指定 ruleIds）：自动命中作用域内的 cidrRule + autoRule，不影响 otherSubAuto，且清零 SubLogs 诱饵标签
	exRes, err := decoy.QuickExcludeIP(decoy.QuickExcludeInput{
		IP:             "185.200.65.84",
		SubscriptionID: 1,
		ShareID:        4,
		UA:             "clash.meta",
	})
	if err != nil {
		t.Fatalf("quick exclude ip: %v", err)
	}
	if exRes.AffectedCount != 2 || len(exRes.ExcludedRuleIDs) != 2 {
		t.Fatalf("expected 2 excluded rules (cidrRule + autoRule), got %+v", exRes)
	}

	// 验证放行后立即绕过所有规则且 SubLogs 诱饵标签已清空
	if dec, hit := decoy.EvaluateDryRun(decoy.EvalInput{
		IP:             "185.200.65.84",
		UA:             "clash.meta",
		SubscriptionID: 1,
		ShareID:        4,
	}); hit || dec != nil {
		t.Fatalf("expected 185.200.65.84 bypassed after QuickExcludeIP, got %+v", dec)
	}
	reloadedLog, ok := models.FindSubLog(1, 4, "185.200.65.84")
	if !ok || reloadedLog.DecoyRuleID != 0 || reloadedLog.DecoyLabel != "" {
		t.Fatalf("expected SubLogs decoy markers cleared after QuickExcludeIP, got ok=%v log=%+v", ok, reloadedLog)
	}
	// otherSubAuto 不在订阅 1 作用域内，不应被修改
	reloadedOther, err := models.GetDecoyRuleByID(otherSubAuto.ID)
	if err != nil || reloadedOther.ExcludeIPList != "" {
		t.Fatalf("expected otherSubAuto untouched, got %+v err=%v", reloadedOther, err)
	}

	// 2. 提前一键放行未命中的可信海外机器（UA 为正常 FlClash，且不在 cidrRule 网段）：默认加入作用域内已启用的 auto_scraper 规则
	proactiveRes, err := decoy.QuickExcludeIP(decoy.QuickExcludeInput{
		IP:             "45.76.88.99",
		SubscriptionID: 1,
		ShareID:        4,
		UA:             "FlClash/0.8.76",
	})
	if err != nil {
		t.Fatalf("proactive quick exclude: %v", err)
	}
	if proactiveRes.AffectedCount != 1 || len(proactiveRes.ExcludedRuleIDs) != 1 || proactiveRes.ExcludedRuleIDs[0] != autoRule.ID {
		t.Fatalf("expected proactive exclude to add to autoRule only, got %+v", proactiveRes)
	}

	// 3. 重复点击幂等去重
	dupRes, err := decoy.QuickExcludeIP(decoy.QuickExcludeInput{
		IP:             "45.76.88.99",
		SubscriptionID: 1,
		ShareID:        4,
		RuleIDs:        []int{autoRule.ID},
	})
	if err != nil {
		t.Fatalf("duplicate quick exclude: %v", err)
	}
	if dupRes.AffectedCount != 0 || len(dupRes.ExcludedRuleIDs) != 0 {
		t.Fatalf("expected idempotent duplicate exclude affectedCount=0, got %+v", dupRes)
	}

	// 4. 验证 QuickRemoveIP 联动：当 185.200.65.84 已在 autoRule.ExcludeIPList 中时，StillMatchedAutoRule 必须为 false
	singleIPRule, err := decoy.QuickAssignIP(decoy.QuickAssignInput{
		IP:             "185.200.65.84",
		Mode:           decoy.QuickAssignModeNewRule,
		ScopeType:      models.DecoyScopeShare,
		SubscriptionID: 1,
		ShareID:        4,
		TargetType:     models.DecoyTargetGroups,
		TargetGroups:   []string{"蜜罐池"},
	})
	if err != nil {
		t.Fatalf("quick assign single rule: %v", err)
	}
	remRes, err := decoy.QuickRemoveIP(decoy.QuickRemoveInput{
		IP:             "185.200.65.84",
		SubscriptionID: 1,
		ShareID:        4,
		UA:             "clash.meta",
	})
	if err != nil {
		t.Fatalf("quick remove ip: %v", err)
	}
	if remRes.RemovedCount != 1 || len(remRes.AffectedRuleIDs) != 1 || remRes.AffectedRuleIDs[0] != singleIPRule.ID {
		t.Fatalf("expected singleIPRule removed, got %+v", remRes)
	}
	if remRes.StillMatchedAutoRule {
		t.Fatalf("expected StillMatchedAutoRule=false when IP is in autoRule.ExcludeIPList")
	}

	// 5. 取消放行 QuickUnexcludeIP：仅移除 185.200.65.84，保留 45.76.88.99 与宽网段 198.51.100.0/24，绝不删除规则本身
	unexRes, err := decoy.QuickUnexcludeIP(decoy.QuickUnexcludeInput{
		IP:             "185.200.65.84",
		SubscriptionID: 1,
		ShareID:        4,
	})
	if err != nil {
		t.Fatalf("quick unexclude ip: %v", err)
	}
	if unexRes.RemovedCount != 2 || len(unexRes.AffectedRuleIDs) != 2 {
		t.Fatalf("expected 2 rules updated on QuickUnexcludeIP, got %+v", unexRes)
	}

	afterAuto, err := models.GetDecoyRuleByID(autoRule.ID)
	if err != nil {
		t.Fatalf("reload autoRule: %v", err)
	}
	if afterAuto.ExcludeIPList != "198.51.100.0/24\n45.76.88.99" {
		t.Fatalf("unexpected autoRule ExcludeIPList after unexclude: %q", afterAuto.ExcludeIPList)
	}
	afterCidr, err := models.GetDecoyRuleByID(cidrRule.ID)
	if err != nil {
		t.Fatalf("reload cidrRule: %v", err)
	}
	if afterCidr.ExcludeIPList != "" {
		t.Fatalf("expected cidrRule ExcludeIPList cleared without deleting rule, got %q", afterCidr.ExcludeIPList)
	}

	// 取消放行后 185.200.65.84 恢复命中规则
	if dec, hit := decoy.EvaluateDryRun(decoy.EvalInput{
		IP:             "185.200.65.84",
		UA:             "clash.meta",
		SubscriptionID: 1,
		ShareID:        4,
	}); !hit || dec == nil {
		t.Fatalf("expected 185.200.65.84 to match again after QuickUnexcludeIP")
	}
}
