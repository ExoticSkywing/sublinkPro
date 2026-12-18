package scheduler

import (
	"fmt"
	"sublink/database"
	"sublink/internal/testutil"
	"sublink/models"
	"sublink/utils"
	"sync/atomic"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
)

func newTestSchedulerManager() *SchedulerManager {
	return &SchedulerManager{
		cron: cron.New(cron.WithParser(cron.NewParser(
			cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
		))),
		jobs: make(map[int]cron.EntryID),
	}
}

func setupManagerStaggerTestDB(t *testing.T) {
	t.Helper()

	oldDB := database.DB
	oldDialect := database.Dialect
	oldInitialized := database.IsInitialized

	db := testutil.OpenMemoryDB(t, "manager_stagger_test")
	if err := db.AutoMigrate(&models.Airport{}, &models.NodeCheckProfile{}); err != nil {
		testutil.CloseDB(t, db)
		t.Fatalf("AutoMigrate: %v", err)
	}

	database.DB = db
	database.Dialect = database.DialectSQLite
	database.IsInitialized = false

	if err := models.InitAirportCache(); err != nil {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
		t.Fatalf("InitAirportCache: %v", err)
	}
	if err := models.InitNodeCheckProfileCache(); err != nil {
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
		t.Fatalf("InitNodeCheckProfileCache: %v", err)
	}

	t.Cleanup(func() {
		_ = db.Where("1 = 1").Delete(&models.Airport{}).Error
		_ = db.Where("1 = 1").Delete(&models.NodeCheckProfile{}).Error
		_ = models.InitAirportCache()
		_ = models.InitNodeCheckProfileCache()
		database.DB = oldDB
		database.Dialect = oldDialect
		database.IsInitialized = oldInitialized
		testutil.CloseDB(t, db)
	})
}

func mustParseStandardCron(t *testing.T, expr string) cron.Schedule {
	t.Helper()
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	sched, err := parser.Parse(expr)
	if err != nil {
		t.Fatalf("parse cron %q: %v", expr, err)
	}
	return sched
}

func assertSchedulesMatch(t *testing.T, label string, got, want cron.Schedule, ticks int) {
	t.Helper()
	anchor := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < ticks; i++ {
		g := got.Next(anchor)
		w := want.Next(anchor)
		if !g.Equal(w) {
			t.Fatalf("%s tick %d mismatch: got %v, want %v", label, i, g, w)
		}
		anchor = w
	}
}

func matchesNextInWindow(got *time.Time, sched cron.Schedule, before, after time.Time) bool {
	if got == nil {
		return false
	}
	wantLo := sched.Next(before)
	wantHi := sched.Next(after)
	return got.Equal(wantLo) || got.Equal(wantHi)
}

func waitForAirportCondition(t *testing.T, id int, desc string, pred func(*models.Airport) bool) *models.Airport {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ap, err := models.GetAirportByID(id)
		if err == nil && pred(ap) {
			return ap
		}
		time.Sleep(5 * time.Millisecond)
	}
	ap, err := models.GetAirportByID(id)
	t.Fatalf("timed out waiting for airport id=%d (%s); last=%+v err=%v", id, desc, ap, err)
	return nil
}

func waitForProfileCondition(t *testing.T, id int, desc string, pred func(*models.NodeCheckProfile) bool) *models.NodeCheckProfile {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p, err := models.GetNodeCheckProfileByID(id)
		if err == nil && pred(p) {
			return p
		}
		time.Sleep(5 * time.Millisecond)
	}
	p, err := models.GetNodeCheckProfileByID(id)
	t.Fatalf("timed out waiting for profile id=%d (%s); last=%+v err=%v", id, desc, p, err)
	return nil
}

func TestSchedulerManagerAddJobStaggersLiveAirportsAndPreservesRawCron(t *testing.T) {
	setupManagerStaggerTestDB(t)
	sm := newTestSchedulerManager()

	airports := []struct {
		id       int
		rawCron  string
		manual   bool
		interval time.Duration
	}{
		{5, "0 * * * *", false, time.Hour},
		{15, "0 */12 * * *", false, 12 * time.Hour},
		{18, "0 */6 * * *", false, 6 * time.Hour},
		{29, "0 */12 * * *", false, 12 * time.Hour},
		{101, "0 4 * * *", true, 24 * time.Hour},
		{102, "35 3 * * *", true, 24 * time.Hour},
		{103, "15 */12 * * *", true, 12 * time.Hour},
	}

	windowStart := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(-time.Second)
	windowEnd := time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC)
	prodSeen := make(map[time.Time]int)

	for _, tc := range airports {
		ap := &models.Airport{
			ID:       tc.id,
			Name:     fmt.Sprintf("AP-%d", tc.id),
			URL:      fmt.Sprintf("https://example.com/sub/%d", tc.id),
			CronExpr: tc.rawCron,
			Enabled:  true,
		}
		if err := ap.Add(); err != nil {
			t.Fatalf("add airport %d: %v", tc.id, err)
		}

		wantEffective := utils.StaggerPeriodicCronExpr("airport", tc.id, tc.rawCron)
		if tc.manual && wantEffective != tc.rawCron {
			t.Fatalf("manual schedule %q unexpectedly staggered to %q", tc.rawCron, wantEffective)
		}
		if !tc.manual && wantEffective == tc.rawCron {
			t.Fatalf("periodic preset %q for id=%d was not staggered", tc.rawCron, tc.id)
		}
		wantSched := mustParseStandardCron(t, wantEffective)

		var runs atomic.Int32
		beforeAdd := time.Now()
		if err := sm.AddJob(tc.id, tc.rawCron, func(int, string, string) {
			runs.Add(1)
		}, tc.id, ap.URL, ap.Name); err != nil {
			t.Fatalf("AddJob id=%d: %v", tc.id, err)
		}
		afterAdd := time.Now()

		sm.mutex.RLock()
		entryID, ok := sm.jobs[tc.id]
		sm.mutex.RUnlock()
		if !ok {
			t.Fatalf("airport id=%d missing from sm.jobs", tc.id)
		}
		entry := sm.cron.Entry(entryID)
		assertSchedulesMatch(t, fmt.Sprintf("airport-%d", tc.id), entry.Schedule, wantSched, 10)

		waitForAirportCondition(t, tc.id, "initial staggered NextRunTime", func(got *models.Airport) bool {
			return matchesNextInWindow(got.NextRunTime, wantSched, beforeAdd, afterAdd)
		})

		// Verify DB row still retains clean raw CronExpr and persisted staggered NextRunTime.
		var stored models.Airport
		if err := database.DB.First(&stored, tc.id).Error; err != nil {
			t.Fatalf("query stored airport %d: %v", tc.id, err)
		}
		if stored.CronExpr != tc.rawCron {
			t.Fatalf("airport %d DB CronExpr mutated: got %q, want %q", tc.id, stored.CronExpr, tc.rawCron)
		}
		if !matchesNextInWindow(stored.NextRunTime, wantSched, beforeAdd, afterAdd) {
			t.Fatalf("airport %d DB NextRunTime=%v does not match staggered schedule %q", tc.id, stored.NextRunTime, wantEffective)
		}

		// Execute the registered callback and verify NextRunTime after completion still uses effectiveCronExpr.
		beforeRun := time.Now()
		entry.Job.Run()
		afterRun := time.Now()
		if runs.Load() != 1 {
			t.Fatalf("airport %d jobFunc runs=%d, want 1", tc.id, runs.Load())
		}
		updated := waitForAirportCondition(t, tc.id, "post-callback LastRunTime/NextRunTime", func(got *models.Airport) bool {
			return got.LastRunTime != nil && matchesNextInWindow(got.NextRunTime, wantSched, beforeRun, afterRun)
		})
		if updated.CronExpr != tc.rawCron {
			t.Fatalf("airport %d cached CronExpr mutated after callback: got %q, want %q", tc.id, updated.CronExpr, tc.rawCron)
		}

		if !tc.manual {
			var prev time.Time
			for ts := entry.Schedule.Next(windowStart); ts.Before(windowEnd); ts = entry.Schedule.Next(ts) {
				if ts.Minute() == 0 {
					t.Fatalf("prod airport %d fired at minute 0 (%v)", tc.id, ts)
				}
				if !prev.IsZero() && ts.Sub(prev) != tc.interval {
					t.Fatalf("prod airport %d interval=%v, want %v", tc.id, ts.Sub(prev), tc.interval)
				}
				if other, exists := prodSeen[ts]; exists {
					t.Fatalf("prod airport collision at %v between id=%d and id=%d", ts, other, tc.id)
				}
				prodSeen[ts] = tc.id
				prev = ts
			}
		}
	}
}

func TestSchedulerManagerUpdateJobStaggersAndDisables(t *testing.T) {
	setupManagerStaggerTestDB(t)
	sm := newTestSchedulerManager()

	ap := &models.Airport{
		ID:       15,
		Name:     "AP-15",
		URL:      "https://example.com/sub/15",
		CronExpr: "0 */12 * * *",
		Enabled:  true,
	}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	// Step 1: periodic preset 0 */12 * * *
	sched12 := mustParseStandardCron(t, utils.StaggerPeriodicCronExpr("airport", ap.ID, "0 */12 * * *"))
	b1 := time.Now()
	if err := sm.UpdateJob(ap.ID, "  0   */12 * * * ", true, ap.URL, ap.Name); err != nil {
		t.Fatalf("UpdateJob 12h: %v", err)
	}
	a1 := time.Now()
	assertSchedulesMatch(t, "update-12h", sm.cron.Entry(sm.jobs[ap.ID]).Schedule, sched12, 8)
	waitForAirportCondition(t, ap.ID, "12h staggered NextRunTime", func(got *models.Airport) bool {
		return matchesNextInWindow(got.NextRunTime, sched12, b1, a1)
	})

	// Step 2: switch to explicit manual schedule 0 4 * * * (minute 0, strictly distinct from staggered minute 2..58)
	schedManual := mustParseStandardCron(t, "0 4 * * *")
	b2 := time.Now()
	if err := sm.UpdateJob(ap.ID, "0 4 * * *", true, ap.URL, ap.Name); err != nil {
		t.Fatalf("UpdateJob manual: %v", err)
	}
	a2 := time.Now()
	assertSchedulesMatch(t, "update-manual", sm.cron.Entry(sm.jobs[ap.ID]).Schedule, schedManual, 8)
	waitForAirportCondition(t, ap.ID, "manual NextRunTime", func(got *models.Airport) bool {
		return matchesNextInWindow(got.NextRunTime, schedManual, b2, a2)
	})

	// Step 3: switch to periodic preset 0 */6 * * * (staggered minute 2..58, strictly distinct from minute 0)
	sched6 := mustParseStandardCron(t, utils.StaggerPeriodicCronExpr("airport", ap.ID, "0 */6 * * *"))
	b3 := time.Now()
	if err := sm.UpdateJob(ap.ID, "0 */6 * * *", true, ap.URL, ap.Name); err != nil {
		t.Fatalf("UpdateJob 6h: %v", err)
	}
	a3 := time.Now()
	assertSchedulesMatch(t, "update-6h", sm.cron.Entry(sm.jobs[ap.ID]).Schedule, sched6, 8)
	waitForAirportCondition(t, ap.ID, "6h staggered NextRunTime", func(got *models.Airport) bool {
		return matchesNextInWindow(got.NextRunTime, sched6, b3, a3)
	})

	// Step 4: disable removes job and clears NextRunTime
	if err := sm.UpdateJob(ap.ID, "0 */6 * * *", false, ap.URL, ap.Name); err != nil {
		t.Fatalf("UpdateJob disable: %v", err)
	}
	if _, exists := sm.jobs[ap.ID]; exists {
		t.Fatalf("expected disabled airport job to be removed")
	}
	waitForAirportCondition(t, ap.ID, "cleared NextRunTime", func(got *models.Airport) bool {
		return got.NextRunTime == nil
	})
}

func TestSchedulerManagerNodeCheckProfileJobStaggersWithNamespace(t *testing.T) {
	setupManagerStaggerTestDB(t)
	sm := newTestSchedulerManager()

	profile := &models.NodeCheckProfile{
		ID:       15,
		Name:     "DefaultProfile",
		CronExpr: "0 */12 * * *",
		Enabled:  true,
	}
	if err := profile.Add(); err != nil {
		t.Fatalf("add profile: %v", err)
	}

	airportExpr := utils.StaggerPeriodicCronExpr("airport", profile.ID, "0 */12 * * *")
	profileExpr := utils.StaggerPeriodicCronExpr("node_check_profile", profile.ID, "0 */12 * * *")
	if profileExpr == "0 */12 * * *" {
		t.Fatalf("expected node_check_profile cron to be staggered")
	}
	if profileExpr == airportExpr {
		t.Fatalf("expected node_check_profile and airport namespaces to differ for id=%d, both got %q", profile.ID, profileExpr)
	}

	schedProfile := mustParseStandardCron(t, profileExpr)
	b1 := time.Now()
	if err := sm.AddNodeCheckProfileJob(profile.ID, profile.CronExpr); err != nil {
		t.Fatalf("AddNodeCheckProfileJob: %v", err)
	}
	a1 := time.Now()

	jobID := nodeCheckJobIDOffset + profile.ID
	assertSchedulesMatch(t, "profile-12h", sm.cron.Entry(sm.jobs[jobID]).Schedule, schedProfile, 8)
	gotProfile := waitForProfileCondition(t, profile.ID, "profile staggered NextRunTime", func(got *models.NodeCheckProfile) bool {
		return matchesNextInWindow(got.NextRunTime, schedProfile, b1, a1)
	})
	if gotProfile.CronExpr != "0 */12 * * *" {
		t.Fatalf("profile CronExpr mutated: got %q", gotProfile.CronExpr)
	}

	// UpdateNodeCheckProfileJob delegates to AddNodeCheckProfileJob -> stays staggered on periodic preset.
	schedManual := mustParseStandardCron(t, "0 4 * * *")
	b2 := time.Now()
	if err := sm.UpdateNodeCheckProfileJob(profile.ID, "0 4 * * *", true); err != nil {
		t.Fatalf("UpdateNodeCheckProfileJob manual: %v", err)
	}
	a2 := time.Now()
	assertSchedulesMatch(t, "profile-manual", sm.cron.Entry(sm.jobs[jobID]).Schedule, schedManual, 6)
	waitForProfileCondition(t, profile.ID, "profile manual NextRunTime", func(got *models.NodeCheckProfile) bool {
		return matchesNextInWindow(got.NextRunTime, schedManual, b2, a2)
	})

	schedDaily := mustParseStandardCron(t, utils.StaggerPeriodicCronExpr("node_check_profile", profile.ID, "0 0 * * *"))
	b3 := time.Now()
	if err := sm.UpdateNodeCheckProfileJob(profile.ID, "0 0 * * *", true); err != nil {
		t.Fatalf("UpdateNodeCheckProfileJob daily: %v", err)
	}
	a3 := time.Now()
	assertSchedulesMatch(t, "profile-daily", sm.cron.Entry(sm.jobs[jobID]).Schedule, schedDaily, 6)
	waitForProfileCondition(t, profile.ID, "profile daily staggered NextRunTime", func(got *models.NodeCheckProfile) bool {
		return matchesNextInWindow(got.NextRunTime, schedDaily, b3, a3)
	})

	if err := sm.UpdateNodeCheckProfileJob(profile.ID, "", false); err != nil {
		t.Fatalf("UpdateNodeCheckProfileJob disable: %v", err)
	}
	if _, exists := sm.jobs[jobID]; exists {
		t.Fatalf("expected disabled profile job to be removed")
	}
	waitForProfileCondition(t, profile.ID, "profile cleared NextRunTime", func(got *models.NodeCheckProfile) bool {
		return got.NextRunTime == nil
	})

	// Empty cron returns nil without scheduling.
	if err := sm.AddNodeCheckProfileJob(profile.ID, "   "); err != nil {
		t.Fatalf("AddNodeCheckProfileJob empty cron: %v", err)
	}
	if _, exists := sm.jobs[jobID]; exists {
		t.Fatalf("expected empty cron profile job not to be registered")
	}
}

func TestSchedulerManagerRejectsInvalidCronWithoutRegistering(t *testing.T) {
	sm := newTestSchedulerManager()

	if err := sm.AddJob(7, "0 */6 99 * *", func(int, string, string) {}, 7, "", ""); err == nil {
		t.Fatalf("expected AddJob to fail on invalid cron")
	}
	if err := sm.UpdateJob(7, "0 0 bad * *", true, "", ""); err == nil {
		t.Fatalf("expected UpdateJob to fail on invalid cron")
	}
	if err := sm.AddNodeCheckProfileJob(7, "0 */6 99 * *"); err == nil {
		t.Fatalf("expected AddNodeCheckProfileJob to fail on invalid cron")
	}
	if len(sm.jobs) != 0 {
		t.Fatalf("expected no registered jobs on invalid cron, got %d", len(sm.jobs))
	}
}

func TestFormatCronExprForLog(t *testing.T) {
	if got := formatCronExprForLog("0 4 * * *", "0 4 * * *"); got != "0 4 * * *" {
		t.Fatalf("got %q, want %q", got, "0 4 * * *")
	}
	want := "0 */12 * * * (错峰生效: 40 11-23/12 * * *)"
	if got := formatCronExprForLog("0 */12 * * *", "40 11-23/12 * * *"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSchedulerManagerPreservesLastRunTimeAcrossLifecycle(t *testing.T) {
	setupManagerStaggerTestDB(t)
	sm := newTestSchedulerManager()

	origAirportLast := time.Date(2026, 12, 11, 9, 20, 0, 0, time.UTC)
	origProfileLast := time.Date(2026, 12, 12, 14, 45, 0, 0, time.UTC)

	ap := &models.Airport{
		ID:          41,
		Name:        "PreserveAP",
		URL:         "https://example.com/preserve",
		CronExpr:    "0 */12 * * *",
		Enabled:     true,
		LastRunTime: &origAirportLast,
	}
	if err := ap.Add(); err != nil {
		t.Fatalf("add airport: %v", err)
	}

	profile := &models.NodeCheckProfile{
		ID:          42,
		Name:        "PreserveProfile",
		CronExpr:    "0 */6 * * *",
		Enabled:     true,
		LastRunTime: &origProfileLast,
	}
	if err := profile.Add(); err != nil {
		t.Fatalf("add profile: %v", err)
	}

	assertAirportLast := func(stage string) {
		t.Helper()
		cached, err := models.GetAirportByID(ap.ID)
		if err != nil || cached.LastRunTime == nil || !cached.LastRunTime.Equal(origAirportLast) {
			t.Fatalf("%s: airport cache LastRunTime=%v err=%v, want %v", stage, cached.LastRunTime, err, origAirportLast)
		}
		var stored models.Airport
		if err := database.DB.First(&stored, ap.ID).Error; err != nil || stored.LastRunTime == nil || !stored.LastRunTime.Equal(origAirportLast) {
			t.Fatalf("%s: airport DB LastRunTime=%v err=%v, want %v", stage, stored.LastRunTime, err, origAirportLast)
		}
	}
	assertProfileLast := func(stage string) {
		t.Helper()
		cached, err := models.GetNodeCheckProfileByID(profile.ID)
		if err != nil || cached.LastRunTime == nil || !cached.LastRunTime.Equal(origProfileLast) {
			t.Fatalf("%s: profile cache LastRunTime=%v err=%v, want %v", stage, cached.LastRunTime, err, origProfileLast)
		}
		var stored models.NodeCheckProfile
		if err := database.DB.First(&stored, profile.ID).Error; err != nil || stored.LastRunTime == nil || !stored.LastRunTime.Equal(origProfileLast) {
			t.Fatalf("%s: profile DB LastRunTime=%v err=%v, want %v", stage, stored.LastRunTime, err, origProfileLast)
		}
	}

	// 1. LoadFromDatabase (triggers AddJob & AddNodeCheckProfileJob with nil lastRun)
	apSched12 := mustParseStandardCron(t, utils.StaggerPeriodicCronExpr("airport", ap.ID, "0 */12 * * *"))
	pSched6 := mustParseStandardCron(t, utils.StaggerPeriodicCronExpr("node_check_profile", profile.ID, "0 */6 * * *"))
	b := time.Now()
	if err := sm.LoadFromDatabase(); err != nil {
		t.Fatalf("LoadFromDatabase: %v", err)
	}
	a := time.Now()
	waitForAirportCondition(t, ap.ID, "load NextRunTime", func(got *models.Airport) bool {
		return matchesNextInWindow(got.NextRunTime, apSched12, b, a)
	})
	waitForProfileCondition(t, profile.ID, "load NextRunTime", func(got *models.NodeCheckProfile) bool {
		return matchesNextInWindow(got.NextRunTime, pSched6, b, a)
	})
	assertAirportLast("LoadFromDatabase")
	assertProfileLast("LoadFromDatabase")

	// 2. AddJob with new manual cron
	apSchedManual := mustParseStandardCron(t, "0 4 * * *")
	b = time.Now()
	if err := sm.AddJob(ap.ID, "0 4 * * *", func(int, string, string) {}, ap.ID, ap.URL, ap.Name); err != nil {
		t.Fatalf("AddJob: %v", err)
	}
	a = time.Now()
	waitForAirportCondition(t, ap.ID, "AddJob manual NextRunTime", func(got *models.Airport) bool {
		return matchesNextInWindow(got.NextRunTime, apSchedManual, b, a)
	})
	assertAirportLast("AddJob")

	// 3. UpdateJob enabled & disabled
	apSched6 := mustParseStandardCron(t, utils.StaggerPeriodicCronExpr("airport", ap.ID, "0 */6 * * *"))
	b = time.Now()
	if err := sm.UpdateJob(ap.ID, "0 */6 * * *", true, ap.URL, ap.Name); err != nil {
		t.Fatalf("UpdateJob enable: %v", err)
	}
	a = time.Now()
	waitForAirportCondition(t, ap.ID, "UpdateJob NextRunTime", func(got *models.Airport) bool {
		return matchesNextInWindow(got.NextRunTime, apSched6, b, a)
	})
	assertAirportLast("UpdateJob enable")

	if err := sm.UpdateJob(ap.ID, "0 */6 * * *", false, ap.URL, ap.Name); err != nil {
		t.Fatalf("UpdateJob disable: %v", err)
	}
	waitForAirportCondition(t, ap.ID, "UpdateJob disable clears NextRunTime", func(got *models.Airport) bool {
		return got.NextRunTime == nil
	})
	assertAirportLast("UpdateJob disable")

	// 4. UpdateNodeCheckProfileJob enabled & disabled
	pSchedManual := mustParseStandardCron(t, "0 3 * * *")
	b = time.Now()
	if err := sm.UpdateNodeCheckProfileJob(profile.ID, "0 3 * * *", true); err != nil {
		t.Fatalf("UpdateNodeCheckProfileJob enable: %v", err)
	}
	a = time.Now()
	waitForProfileCondition(t, profile.ID, "UpdateNodeCheckProfileJob NextRunTime", func(got *models.NodeCheckProfile) bool {
		return matchesNextInWindow(got.NextRunTime, pSchedManual, b, a)
	})
	assertProfileLast("UpdateNodeCheckProfileJob enable")

	if err := sm.UpdateNodeCheckProfileJob(profile.ID, "", false); err != nil {
		t.Fatalf("UpdateNodeCheckProfileJob disable: %v", err)
	}
	waitForProfileCondition(t, profile.ID, "UpdateNodeCheckProfileJob disable clears NextRunTime", func(got *models.NodeCheckProfile) bool {
		return got.NextRunTime == nil
	})
	assertProfileLast("UpdateNodeCheckProfileJob disable")

	// 5. Direct NodeCheckProfile.UpdateRunTime(nil, next)
	explicitNext := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	if err := profile.UpdateRunTime(nil, &explicitNext); err != nil {
		t.Fatalf("profile.UpdateRunTime(nil, next): %v", err)
	}
	assertProfileLast("direct UpdateRunTime(nil, next)")
}
