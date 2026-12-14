package models

import (
	"reflect"
	"sort"
	"sublink/database"
	"sublink/internal/testutil"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupNodeFilterTestDB(t *testing.T, seed []Node) []Node {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db, err := gorm.Open(sqlite.Open(testutil.UniqueMemoryDSN(t, "node_filter_test")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&Node{}); err != nil {
		t.Fatalf("auto migrate nodes: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false
	if err := InitNodeCache(); err != nil {
		t.Fatalf("init node cache: %v", err)
	}

	t.Cleanup(func() {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
	})

	created := make([]Node, 0, len(seed))
	for i := range seed {
		n := seed[i]
		if err := n.Add(); err != nil {
			t.Fatalf("add seed node %q: %v", n.Name, err)
		}
		created = append(created, n)
	}
	return created
}

func nodeNamesSorted(nodes []Node) []string {
	names := make([]string, 0, len(nodes))
	for _, n := range nodes {
		names = append(names, n.Name)
	}
	sort.Strings(names)
	return names
}

func TestNodeFilterExcludeTagsAndUntagged(t *testing.T) {
	setupNodeFilterTestDB(t, []Node{
		{
			Name:        "fast-untagged",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.1:8388#fast-untagged",
			DelayStatus: "success",
			DelayTime:   82,
			Tags:        "",
		},
		{
			Name:        "fast-good-tag",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.2:8388#fast-good-tag",
			DelayStatus: "success",
			DelayTime:   97,
			Tags:        "优质节点, 台湾家宽",
		},
		{
			Name:        "slow-bad-tag",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.3:8388#slow-bad-tag",
			DelayStatus: "success",
			DelayTime:   1280,
			Tags:        "优质节点, 延迟不达标",
		},
		{
			Name:        "timeout-bad-tag",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.4:8388#timeout-bad-tag",
			DelayStatus: "timeout",
			DelayTime:   -1,
			Tags:        "延迟不达标",
		},
		{
			Name:        "untested-blank-tags",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.0.0.5:8388#untested-blank-tags",
			DelayStatus: "untested",
			DelayTime:   0,
			Tags:        " , ",
		},
	})

	var q Node

	t.Run("ExcludeTags removes timeout and slow tagged nodes while keeping untagged and other tags", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{ExcludeTags: []string{"延迟不达标"}})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"fast-good-tag", "fast-untagged", "untested-blank-tags"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("Tags __untagged__ returns only untagged nodes", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{Tags: []string{UntaggedNodeFilterValue}})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"fast-untagged", "untested-blank-tags"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("ExcludeTags __untagged__ returns only tagged nodes", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{ExcludeTags: []string{UntaggedNodeFilterValue}})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"fast-good-tag", "slow-bad-tag", "timeout-bad-tag"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("Tags OR combined with ExcludeTags NOR", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{
			Tags:        []string{"优质节点", UntaggedNodeFilterValue},
			ExcludeTags: []string{"延迟不达标"},
		})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"fast-good-tag", "fast-untagged", "untested-blank-tags"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})
}

func TestNodeFilterCompoundDelayAndSpeedStatusWithMaxDelay(t *testing.T) {
	created := setupNodeFilterTestDB(t, []Node{
		{
			Name:        "delay-fast",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.0.1:8388#delay-fast",
			DelayStatus: "success",
			DelayTime:   85,
			SpeedStatus: "success",
			Speed:       12.5,
		},
		{
			Name:        "delay-slow-success",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.0.2:8388#delay-slow-success",
			DelayStatus: "success",
			DelayTime:   1200,
			SpeedStatus: "untested",
			Speed:       0,
		},
		{
			Name:        "delay-zero-bogus-success",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.0.3:8388#delay-zero-bogus-success",
			DelayStatus: "success",
			DelayTime:   0,
			SpeedStatus: "error",
			Speed:       -1,
		},
		{
			Name:        "delay-timeout",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.0.4:8388#delay-timeout",
			DelayStatus: "timeout",
			DelayTime:   -1,
			SpeedStatus: "timeout",
			Speed:       -1,
		},
		{
			Name:        "delay-error",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.0.5:8388#delay-error",
			DelayStatus: "error",
			DelayTime:   -1,
			SpeedStatus: "error",
			Speed:       -1,
		},
		{
			Name:        "delay-untested",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.0.6:8388#delay-untested",
			DelayStatus: "untested",
			DelayTime:   0,
			SpeedStatus: "untested",
			Speed:       0,
		},
		{
			// 存量空状态字段归一化验证：DelayTime>0 -> success，Speed>0 -> success
			Name:        "legacy-inferred-success",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.0.7:8388#legacy-inferred-success",
			DelayStatus: "",
			DelayTime:   220,
			SpeedStatus: "",
			Speed:       5.2,
		},
		{
			// 存量空状态字段归一化验证：DelayTime==-1 -> timeout，Speed==-1 -> error
			Name:        "legacy-inferred-failed",
			Link:        "ss://YWVzLTEyOC1nY206cGFzcw==@10.1.0.8:8388#legacy-inferred-failed",
			DelayStatus: "",
			DelayTime:   -1,
			SpeedStatus: "",
			Speed:       -1,
		},
	})

	// 绕过 GORM default:'untested'，真实模拟存量空 delay_status / speed_status 记录
	for _, legacy := range created[6:] {
		legacy.DelayStatus = ""
		legacy.SpeedStatus = ""
		if err := database.DB.Model(&Node{}).Where("id = ?", legacy.ID).UpdateColumns(map[string]any{
			"delay_status": "",
			"speed_status": "",
		}).Error; err != nil {
			t.Fatalf("clear legacy status for %s: %v", legacy.Name, err)
		}
		UpdateNodeCache(legacy.ID, legacy)
	}

	var q Node

	t.Run("DelayStatus success requires DelayTime > 0", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{DelayStatus: "success"})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"delay-fast", "delay-slow-success", "legacy-inferred-success"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("DelayStatus success + MaxDelay 999", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{DelayStatus: "success", MaxDelay: 999})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"delay-fast", "legacy-inferred-success"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("DelayStatus not_failed keeps success and untested and drops timeout/error", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{DelayStatus: "not_failed"})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"delay-fast", "delay-slow-success", "delay-untested", "delay-zero-bogus-success", "legacy-inferred-success"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("DelayStatus failed_or_timeout returns timeout and error including legacy", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{DelayStatus: "failed_or_timeout"})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"delay-error", "delay-timeout", "legacy-inferred-failed"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("SpeedStatus not_failed and failed_or_timeout", func(t *testing.T) {
		notFailed, err := q.ListWithFilters(NodeFilter{SpeedStatus: "not_failed"})
		if err != nil {
			t.Fatalf("ListWithFilters not_failed: %v", err)
		}
		wantNotFailed := []string{"delay-fast", "delay-slow-success", "delay-untested", "legacy-inferred-success"}
		if names := nodeNamesSorted(notFailed); !reflect.DeepEqual(names, wantNotFailed) {
			t.Fatalf("speed not_failed got %v, want %v", names, wantNotFailed)
		}

		failedOrTimeout, err := q.ListWithFilters(NodeFilter{SpeedStatus: "failed_or_timeout"})
		if err != nil {
			t.Fatalf("ListWithFilters failed_or_timeout: %v", err)
		}
		wantFailed := []string{"delay-error", "delay-timeout", "delay-zero-bogus-success", "legacy-inferred-failed"}
		if names := nodeNamesSorted(failedOrTimeout); !reflect.DeepEqual(names, wantFailed) {
			t.Fatalf("speed failed_or_timeout got %v, want %v", names, wantFailed)
		}
	})
}

func TestNodeFilterSearchMatchesLandingIP(t *testing.T) {
	setupNodeFilterTestDB(t, []Node{
		{
			Name:      "ca-shared-a",
			Link:      "ss://YWVzLTEyOC1nY206cGFzcw==@10.2.0.1:8388#ca-shared-a",
			LandingIP: "167.114.20.81",
		},
		{
			Name:      "ca-shared-b",
			Link:      "ss://YWVzLTEyOC1nY206cGFzcw==@10.2.0.2:8388#ca-shared-b",
			LandingIP: "167.114.20.81",
		},
		{
			Name:      "ca-subnet-sibling",
			Link:      "ss://YWVzLTEyOC1nY206cGFzcw==@10.2.0.3:8388#ca-subnet-sibling",
			LandingIP: "167.114.20.99",
		},
		{
			Name:      "jp-ipv6-node",
			Link:      "ss://YWVzLTEyOC1nY206cGFzcw==@10.2.0.4:8388#jp-ipv6-node",
			LandingIP: "2406:DA14:1A2B::CAFE",
		},
		{
			Name:      "no-landing-ip",
			Link:      "ss://YWVzLTEyOC1nY206cGFzcw==@10.2.0.5:8388#no-landing-ip",
			LandingIP: "",
		},
	})

	var q Node

	t.Run("exact IPv4 LandingIP finds all nodes sharing that exit IP", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{Search: "167.114.20.81"})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"ca-shared-a", "ca-shared-b"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("IPv4 prefix substring matches sibling exit IPs", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{Search: "167.114.20."})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		want := []string{"ca-shared-a", "ca-shared-b", "ca-subnet-sibling"}
		if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
			t.Fatalf("got %v, want %v", names, want)
		}
	})

	t.Run("IPv6 exact and substring match case-insensitively", func(t *testing.T) {
		for _, keyword := range []string{"2406:da14:1a2b::cafe", "2406:DA14:1a2b", "cafe"} {
			got, err := q.ListWithFilters(NodeFilter{Search: keyword})
			if err != nil {
				t.Fatalf("ListWithFilters(%q): %v", keyword, err)
			}
			want := []string{"jp-ipv6-node"}
			if names := nodeNamesSorted(got); !reflect.DeepEqual(names, want) {
				t.Fatalf("keyword %q got %v, want %v", keyword, names, want)
			}
		}
	})

	t.Run("non-matching IP returns empty", func(t *testing.T) {
		got, err := q.ListWithFilters(NodeFilter{Search: "198.51.100.77"})
		if err != nil {
			t.Fatalf("ListWithFilters: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("got %v, want empty", nodeNamesSorted(got))
		}
	})
}
