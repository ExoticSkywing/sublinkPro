package distribution

import (
	"context"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
)

func TestClashMetaAndroidDefaultAllowlist(t *testing.T) {
	t.Cleanup(ResetAllowedUACacheForTest)
	s, _ := testStore(t)
	cfg, err := s.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AllowedUA != DefaultAllowedUA {
		t.Fatalf("AllowedUA = %q, want DefaultAllowedUA", cfg.AllowedUA)
	}
	matcher, err := regexp.Compile(cfg.AllowedUA)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ua   string
		want bool
	}{
		// 实测主流与小众真代理客户端（100% 放行）
		{"Surfboard Profile Fetcher/1.0", true},
		{"LemonVPN/0.1", true},
		{"Karing/1.2.26.1234", true},
		{"V2Box 10.1.9/iOS 15.8.3", true},
		{"sing-box 1.13.19", true},
		{"singbox/1.10.0", true},
		{"SFA/1.10", true},
		{"SFI/1.10", true},
		{"SFM/1.10", true},
		{"meta/nextin/1.4.2(242)", true},
		{"boxproxy", true},
		{"FlClash/ClashMetaForAndroid/2.11.33.Bettbox", true},
		{"Bettbox/1.0.0", true},
		{"clash.meta", true},
		{"clash-verge/v2.5.10", true},
		{"ClashMetaForAndroid/2.11.25.Meta", true},
		{"clashmetaforandroid/2.11.25.meta", true},
		{"ClashMetaForAndroid", true},
		{"Clash/1.0", true},
		{"mihomo/1.19", true},
		{"Shadowrocket/2.2", true},
		{"Loon/3.2", true},
		{"Surge/5.0", true},
		{"Stash/2.6", true},
		{"Quantumult X/1.4", true},
		{"Quantumult%20X/1.5.2", true},
		{"Quantumult%20X/1.5.2 (iPhone15,2; iOS 17.5)", true},
		{"v2rayNG/1.8.5", true},
		{"v2rayN/7.0", true},
		{"v2rayTun/2.0", true},
		{"v2ray/5.0", true},
		{"Hiddify/2.0", true},
		{"NekoBox/1.3", true},
		{"NekoRay/3.26", true},
		{"Egern/1.0", true},
		{"Streisand/1.6", true},
		{"FoXray/1.0", true},
		{"Happ/2.0", true},
		{"Potatso/2.0", true},
		{"OneClick/1.0", true},
		{"Matsuri/1.0", true},
		{"Exclave/0.14", true},
		// 扫描器、脚本、机器人、普通浏览器、伪造前缀与空串（100% 拒绝）
		{"curl/8.9.1", false},
		{"curl/8.0", false},
		{"GuzzleHttp/7", false},
		{"Dalvik/2.1.0 (Linux; U; Android 14; Pixel 8) baiduboxapp/13.52", false},
		{"Go-http-client/2.0", false},
		{"Lightpanda/1.0", false},
		{"DingTalkBot-LinkService/1.0", false},
		{"Python-urllib/3.11", false},
		{"okhttp/4.12.0", false},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36", false},
		{"Mozilla/5.0 ClashMetaForAndroid/2.11.25.Meta", false},
		{"ClashMetaForAndroidOther/1", false},
		{"OtherClashMetaForAndroid/1", false},
		{"Dart/3.0", false},
		{"", false},
	} {
		if got := matcher.MatchString(tc.ua); got != tc.want {
			t.Errorf("regexp UA %q: got %v, want %v", tc.ua, got, tc.want)
		}
		if got := MatchAllowedClientUA(tc.ua); got != tc.want {
			t.Errorf("MatchAllowedClientUA(%q): got %v, want %v", tc.ua, got, tc.want)
		}
	}

	// 超过 512 字节一律拒绝（即便前缀命中客户端名）
	longUA := "Clash/" + strings.Repeat("a", 507)
	if len(longUA) <= 512 {
		t.Fatalf("expected longUA > 512, got %d", len(longUA))
	}
	if MatchAllowedClientUA(longUA) {
		t.Fatalf("expected MatchAllowedClientUA to reject UA longer than 512 bytes")
	}
	// 恰好 512 字节且命中白名单允许通过
	exact512 := "Clash/" + strings.Repeat("a", 506)
	if !MatchAllowedClientUA(exact512) {
		t.Fatalf("expected MatchAllowedClientUA to allow valid 512-byte UA")
	}
}

func TestClashMetaAndroidMigrationPreservesCustomSettings(t *testing.T) {
	t.Cleanup(ResetAllowedUACacheForTest)
	for _, tc := range []struct {
		name      string
		original  string
		shouldUpg bool
	}{
		{"legacy-default", legacyDefaultAllowedUA, true},
		{"previous-default", previousDefaultAllowedUA, true},
		{"previous-v3-default", previousV3DefaultAllowedUA, true},
		{"previous-v4-default", previousV4DefaultAllowedUA, true},
		{"current-default", DefaultAllowedUA, false},
		{"custom", `(?i)^clash/`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := testStore(t)
			ctx := context.Background()
			cfg, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cfg.AllowedUA = tc.original
			cfg.TrialDays = 23
			cfg.Domain = "custom.example"
			cfg.ExpiredMessages = []string{"Custom notice"}
			if err := s.SaveSettings(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			want, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.shouldUpg {
				want.AllowedUA = DefaultAllowedUA
			}
			for i := 0; i < 2; i++ {
				ResetAllowedUACacheForTest()
				if err := s.Migrate(); err != nil {
					t.Fatal(err)
				}
				got, err := s.Settings(ctx)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("migration changed unrelated settings or failed to upgrade/preserve allowlist: got=%+v want=%+v err=%v", got, want, err)
				}
				if tc.name == "custom" {
					if MatchAllowedClientUA("Surfboard Profile Fetcher/1.0") {
						t.Fatalf("expected custom allowlist to remain active in cache after Migrate")
					}
					if !MatchAllowedClientUA("Clash/1.0") {
						t.Fatalf("expected custom allowlist to match Clash/1.0 after Migrate")
					}
				} else if !MatchAllowedClientUA("Surfboard Profile Fetcher/1.0") || !MatchAllowedClientUA("Quantumult%20X/1.5.2") {
					t.Fatalf("expected upgraded DefaultAllowedUA to match Surfboard and Quantumult%%20X after Migrate")
				}
			}
		})
	}
}

func TestMatchAllowedClientUACacheFallbackAndHotReload(t *testing.T) {
	t.Cleanup(ResetAllowedUACacheForTest)

	// 1. 未初始化缓存时兜底 DefaultAllowedUA
	ResetAllowedUACacheForTest()
	if !MatchAllowedClientUA("Surfboard Profile Fetcher/1.0") {
		t.Fatal("expected uninitialized fallback to allow Surfboard")
	}
	if !MatchAllowedClientUA("meta/nextin/1.4.2(242)") {
		t.Fatal("expected uninitialized fallback to allow meta/nextin")
	}
	if MatchAllowedClientUA("curl/8.9.1") || MatchAllowedClientUA("") {
		t.Fatal("expected uninitialized fallback to reject curl and empty UA")
	}

	// 2. SaveSettings 热更新内存缓存
	s, _ := testStore(t)
	ctx := context.Background()
	cfg, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowedUA = `(?i)^customproxy/`
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if !MatchAllowedClientUA("CustomProxy/2.0") {
		t.Fatal("expected hot-reloaded allowlist to match CustomProxy/2.0")
	}
	if MatchAllowedClientUA("Clash/1.0") {
		t.Fatal("expected hot-reloaded allowlist to reject Clash/1.0")
	}

	// 3. 非法配置保存失败不应污染已生效的缓存
	bad := cfg
	bad.AllowedUA = `[invalid`
	if err := s.SaveSettings(ctx, bad); err != Invalid {
		t.Fatalf("expected Invalid for malformed regex, got %v", err)
	}
	badDays := cfg
	badDays.TrialDays = 0
	badDays.AllowedUA = `(?i)^shouldnotapply/`
	if err := s.SaveSettings(ctx, badDays); err != Invalid {
		t.Fatalf("expected Invalid for bad TrialDays, got %v", err)
	}
	if !MatchAllowedClientUA("CustomProxy/2.0") || MatchAllowedClientUA("ShouldNotApply/1.0") {
		t.Fatal("failed SaveSettings polluted active UA cache")
	}

	// 4. 并发读/热更新数据竞争检查（配合 -race）
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = MatchAllowedClientUA("CustomProxy/2.0")
				_ = MatchAllowedClientUA("curl/8.9.1")
				if idx == 0 && j%5 == 0 {
					_, _ = s.Settings(ctx)
				}
			}
		}(i)
	}
	wg.Wait()
}
