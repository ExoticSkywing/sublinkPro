package utils

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestStaggerPeriodicCronExprDeterministicAndIdempotent(t *testing.T) {
	presets := []string{
		"*/30 * * * *",
		"*/15 * * * *",
		"*/3 * * * *",
		"*/2 * * * *",
		"0 * * * *",
		"0 */5 * * *",
		"0 */6 * * *",
		"0 */12 * * *",
		"0 0 * * *",
		"0 0 * * 1",
		"0 */6 * * 1-5",
	}

	for _, preset := range presets {
		first := StaggerPeriodicCronExpr("airport", 42, preset)
		second := StaggerPeriodicCronExpr("airport", 42, preset)
		if first != second {
			t.Fatalf("preset %q not deterministic: %q vs %q", preset, first, second)
		}
		if first == preset {
			t.Fatalf("preset %q was not staggered", preset)
		}
		again := StaggerPeriodicCronExpr("airport", 42, first)
		if again != first {
			t.Fatalf("preset %q not idempotent: %q -> %q", preset, first, again)
		}
	}

	// Whitespace normalization
	if got, want := StaggerPeriodicCronExpr("airport", 15, "  0   */12\t* * *  "), StaggerPeriodicCronExpr("airport", 15, "0 */12 * * *"); got != want {
		t.Fatalf("whitespace-normalized cron mismatch: got %q, want %q", got, want)
	}

	// Namespace isolation
	diffs := 0
	for id := 1; id <= 20; id++ {
		if StaggerPeriodicCronExpr("airport", id, "0 */12 * * *") != StaggerPeriodicCronExpr("node_check_profile", id, "0 */12 * * *") {
			diffs++
		}
	}
	if diffs == 0 {
		t.Fatalf("expected namespace to isolate staggered expressions")
	}
}

func TestStaggerPeriodicCronExprIntervalsAndBounds(t *testing.T) {
	anchor := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	exactCases := []struct {
		expr     string
		interval time.Duration
		samples  int
		minLo    int
		minHi    int
	}{
		{"*/2 * * * *", 2 * time.Minute, 40, 0, 59},
		{"*/3 * * * *", 3 * time.Minute, 30, 0, 59},
		{"*/4 * * * *", 4 * time.Minute, 25, 1, 59},
		{"*/15 * * * *", 15 * time.Minute, 12, 1, 59},
		{"*/30 * * * *", 30 * time.Minute, 12, 1, 59},
		{"0 * * * *", time.Hour, 30, 2, 58},
		{"0 */2 * * *", 2 * time.Hour, 24, 2, 58},
		{"0 */3 * * *", 3 * time.Hour, 20, 2, 58},
		{"0 */4 * * *", 4 * time.Hour, 18, 2, 58},
		{"0 */6 * * *", 6 * time.Hour, 16, 2, 58},
		{"0 */8 * * *", 8 * time.Hour, 12, 2, 58},
		{"0 */12 * * *", 12 * time.Hour, 10, 2, 58},
		{"0 0 * * *", 24 * time.Hour, 10, 2, 58},
		{"0 0 * * 1", 7 * 24 * time.Hour, 6, 2, 58},
	}

	for _, tc := range exactCases {
		for id := 1; id <= 30; id++ {
			got := StaggerPeriodicCronExpr("airport", id, tc.expr)
			sched, err := standardCronParser.Parse(got)
			if err != nil {
				t.Fatalf("expr=%q id=%d produced invalid cron %q: %v", tc.expr, id, got, err)
			}
			prev := sched.Next(anchor)
			if prev.Minute() < tc.minLo || prev.Minute() > tc.minHi {
				t.Fatalf("expr=%q id=%d got=%q first minute=%d outside [%d,%d]", tc.expr, id, got, prev.Minute(), tc.minLo, tc.minHi)
			}
			for i := 1; i < tc.samples; i++ {
				next := sched.Next(prev)
				if diff := next.Sub(prev); diff != tc.interval {
					t.Fatalf("expr=%q id=%d got=%q step %d interval=%v, want %v (prev=%v next=%v)",
						tc.expr, id, got, i, diff, tc.interval, prev, next)
				}
				if next.Minute() < tc.minLo || next.Minute() > tc.minHi {
					t.Fatalf("expr=%q id=%d got=%q minute=%d outside [%d,%d]", tc.expr, id, got, next.Minute(), tc.minLo, tc.minHi)
				}
				prev = next
			}
		}
	}

	// Verify M >= 4 avoids offset 0 even when hashMin % M == 0 (including full check on M=4 across 100 IDs).
	for id := 1; id <= 100; id++ {
		for _, m := range []int{4, 5, 10, 30, 59} {
			got := StaggerPeriodicCronExpr("airport", id, fmt.Sprintf("*/%d * * * *", m))
			minField := strings.Fields(got)[0]
			prefix, rest, ok := strings.Cut(minField, "-")
			if !ok || rest != fmt.Sprintf("59/%d", m) {
				t.Fatalf("M=%d id=%d unexpected minute field %q (full=%q)", m, id, minField, got)
			}
			offset, err := strconv.Atoi(prefix)
			if err != nil || offset < 1 || offset >= m {
				t.Fatalf("M=%d id=%d offset=%q outside [1,%d)", m, id, prefix, m)
			}
		}
	}

	// Verify non-divisor hour step (24 % H != 0) keeps */H and only staggers minute + preserves dom/mon/dow.
	for _, h := range []int{5, 7, 10, 23} {
		for id := 1; id <= 20; id++ {
			in := fmt.Sprintf("0 */%d 15 * 1-5", h)
			got := StaggerPeriodicCronExpr("airport", id, in)
			parts := strings.Fields(got)
			if len(parts) != 5 {
				t.Fatalf("unexpected parts for %q: %q", in, got)
			}
			if parts[1] != fmt.Sprintf("*/%d", h) || parts[2] != "15" || parts[3] != "*" || parts[4] != "1-5" {
				t.Fatalf("in=%q got=%q expected hour=*/%d and dom/mon/dow preserved", in, got, h)
			}
			minVal, err := strconv.Atoi(parts[0])
			if err != nil || minVal < 2 || minVal > 58 {
				t.Fatalf("in=%q got=%q minute %q outside [2,58]", in, got, parts[0])
			}
		}
	}

	// Verify divisor hour step (24 % H == 0) preserves dom/mon/dow and uses <hourOffset>-23/<H>.
	got := StaggerPeriodicCronExpr("airport", 9, "0 */6 * * 1-5")
	parts := strings.Fields(got)
	if parts[2] != "*" || parts[3] != "*" || parts[4] != "1-5" || !strings.HasSuffix(parts[1], "-23/6") {
		t.Fatalf("unexpected rewrite for 0 */6 * * 1-5: %q", got)
	}

	// Verify daily/weekly midnight preserves dom/mon/dow.
	gotMonthly := StaggerPeriodicCronExpr("airport", 9, "0 0 1 * *")
	mParts := strings.Fields(gotMonthly)
	if mParts[2] != "1" || mParts[3] != "*" || mParts[4] != "*" {
		t.Fatalf("unexpected rewrite for 0 0 1 * *: %q", gotMonthly)
	}
	hr, err := strconv.Atoi(mParts[1])
	if err != nil || hr < 0 || hr > 23 {
		t.Fatalf("unexpected hour in %q", gotMonthly)
	}
}

func TestStaggerPeriodicCronExprLeavesExplicitAndInvalidUntouched(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"35 3 * * *", "35 3 * * *"},
		{"15 */6 * * *", "15 */6 * * *"},
		{"15 */12 * * *", "15 */12 * * *"},
		{"0 4 * * *", "0 4 * * *"},
		{"0 23 * * *", "0 23 * * *"},
		{"0 8,20 * * *", "0 8,20 * * *"},
		{"0 8-18 * * *", "0 8-18 * * *"},
		{"0 0-23/6 * * *", "0 0-23/6 * * *"},
		{"*/1 * * * *", "*/1 * * * *"},
		{"*/60 * * * *", "*/60 * * * *"},
		{"*/05 * * * *", "*/05 * * * *"},
		{"*/+5 * * * *", "*/+5 * * * *"},
		{"0 */1 * * *", "0 */1 * * *"},
		{"0 */24 * * *", "0 */24 * * *"},
		{"0 */06 * * *", "0 */06 * * *"},
		{"* * * * *", "* * * * *"},
		{"0 * * * 1", "0 * * * 1"},
		{"*/30 * * * 1", "*/30 * * * 1"},
		{"@daily", "@daily"},
		{"0 0 1 * * *", "0 0 1 * * *"},
		{"0 */6 99 * *", "0 */6 99 * *"},
		{"0 0 bad * *", "0 0 bad * *"},
		{"  0   4 * * *  ", "0 4 * * *"},
		{"   ", ""},
		{"", ""},
	}

	for _, tc := range cases {
		if got := StaggerPeriodicCronExpr("airport", 15, tc.in); got != tc.want {
			t.Fatalf("in=%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStaggerPeriodicCronExprDistribution(t *testing.T) {
	minutes := make(map[string]struct{})
	hourPhases := make(map[string]struct{})
	for id := 1; id <= 200; id++ {
		got := StaggerPeriodicCronExpr("airport", id, "0 */12 * * *")
		parts := strings.Fields(got)
		minutes[parts[0]] = struct{}{}
		hourPhases[parts[1]] = struct{}{}
	}
	if len(hourPhases) < 10 {
		t.Fatalf("expected broad hour-phase spread for 0 */12 * * *, got %d phases: %v", len(hourPhases), hourPhases)
	}
	if len(minutes) < 45 {
		t.Fatalf("expected broad minute spread for 0 */12 * * *, got %d distinct minutes", len(minutes))
	}
}

func TestStaggerPeriodicCronExprLiveProdAirportsNoCollision(t *testing.T) {
	airports := []struct {
		id       int
		raw      string
		interval time.Duration
	}{
		{5, "0 * * * *", time.Hour},
		{15, "0 */12 * * *", 12 * time.Hour},
		{18, "0 */6 * * *", 6 * time.Hour},
		{29, "0 */12 * * *", 12 * time.Hour},
	}

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(-time.Second)
	end := time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC)
	seen := make(map[time.Time]int)

	for _, ap := range airports {
		effective := StaggerPeriodicCronExpr("airport", ap.id, ap.raw)
		t.Logf("airport id=%d raw=%q -> effective=%q", ap.id, ap.raw, effective)
		if effective == ap.raw {
			t.Fatalf("airport id=%d raw=%q was not staggered", ap.id, ap.raw)
		}
		sched, err := standardCronParser.Parse(effective)
		if err != nil {
			t.Fatalf("airport id=%d invalid effective cron %q: %v", ap.id, effective, err)
		}

		var prev time.Time
		count := 0
		for ts := sched.Next(start); ts.Before(end); ts = sched.Next(ts) {
			count++
			if ts.Hour() == 0 && ts.Minute() == 0 {
				t.Fatalf("airport id=%d effective=%q fired at 00:00 (%v)", ap.id, effective, ts)
			}
			if ts.Minute() == 0 {
				t.Fatalf("airport id=%d effective=%q fired on exact hour (%v)", ap.id, effective, ts)
			}
			if !prev.IsZero() && ts.Sub(prev) != ap.interval {
				t.Fatalf("airport id=%d effective=%q interval=%v, want %v", ap.id, effective, ts.Sub(prev), ap.interval)
			}
			if otherID, exists := seen[ts]; exists {
				t.Fatalf("collision at %v between airport id=%d and airport id=%d (effective=%q)", ts, otherID, ap.id, effective)
			}
			seen[ts] = ap.id
			prev = ts
		}
		if count == 0 {
			t.Fatalf("airport id=%d produced no runs in window", ap.id)
		}
	}
}
