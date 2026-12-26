package database

import (
	"context"
	"path/filepath"
	"strings"
	"sublink/config"
	"sync"
	"testing"
)

func TestSQLitePragmasAppliedOnEveryPooledConnection(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "pragma_test.db")
	rawDSN := "sqlite://" + dbFile

	db, info, err := openDatabase(rawDSN, newGormConfig())
	if err != nil {
		t.Fatalf("openDatabase(%q) failed: %v", rawDSN, err)
	}
	configureConnectionPool(db, info.Dialect, info.IsMemory)

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB() failed: %v", err)
	}
	defer sqlDB.Close()

	// Verify DSN uses glebarez/sqlite _pragma= syntax rather than ignored mattn params.
	for _, wantParam := range []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=synchronous(NORMAL)",
		"_pragma=busy_timeout(5000)",
		"_pragma=cache_size(-64000)",
		"_pragma=foreign_keys(ON)",
	} {
		if !strings.Contains(info.RedactedDSN, wantParam) {
			t.Fatalf("DSN %q missing %q", info.RedactedDSN, wantParam)
		}
	}

	// Open multiple simultaneous pooled connections so we prove _pragma DSN applies to EVERY
	// new connection created by the pool, not only the first connection.
	const numConns = 4
	conns := make([]interface {
		Close() error
	}, 0, numConns)
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()

	ctx := context.Background()
	for i := 0; i < numConns; i++ {
		conn, err := sqlDB.Conn(ctx)
		if err != nil {
			t.Fatalf("sqlDB.Conn #%d failed: %v", i, err)
		}
		conns = append(conns, conn)

		var journalMode string
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
			t.Fatalf("conn #%d PRAGMA journal_mode: %v", i, err)
		}
		if strings.ToLower(journalMode) != "wal" {
			t.Fatalf("conn #%d journal_mode=%q, want wal", i, journalMode)
		}

		var synchronous int
		if err := conn.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous); err != nil {
			t.Fatalf("conn #%d PRAGMA synchronous: %v", i, err)
		}
		if synchronous != 1 {
			t.Fatalf("conn #%d synchronous=%d, want 1 (NORMAL)", i, synchronous)
		}

		var busyTimeout int
		if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
			t.Fatalf("conn #%d PRAGMA busy_timeout: %v", i, err)
		}
		if busyTimeout != 5000 {
			t.Fatalf("conn #%d busy_timeout=%d, want 5000", i, busyTimeout)
		}

		var cacheSize int
		if err := conn.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cacheSize); err != nil {
			t.Fatalf("conn #%d PRAGMA cache_size: %v", i, err)
		}
		if cacheSize != -64000 {
			t.Fatalf("conn #%d cache_size=%d, want -64000", i, cacheSize)
		}

		var foreignKeys int
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
			t.Fatalf("conn #%d PRAGMA foreign_keys: %v", i, err)
		}
		if foreignKeys != 1 {
			t.Fatalf("conn #%d foreign_keys=%d, want 1 (ON)", i, foreignKeys)
		}
	}
}

func TestMergeSQLitePragmasPreservesExistingOverrides(t *testing.T) {
	got := mergeSQLitePragmas("/data/sublink.db?cache=shared&_pragma=busy_timeout(9000)", defaultSQLitePragmas)
	if !strings.Contains(got, "cache=shared") {
		t.Fatalf("lost existing query param: %q", got)
	}
	if !strings.Contains(got, "_pragma=busy_timeout(9000)") {
		t.Fatalf("lost user override pragma: %q", got)
	}
	if strings.Contains(got, "_pragma=busy_timeout(5000)") {
		t.Fatalf("duplicated busy_timeout pragma: %q", got)
	}
	for _, want := range []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=synchronous(NORMAL)",
		"_pragma=cache_size(-64000)",
		"_pragma=foreign_keys(ON)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing default pragma %q in %q", want, got)
		}
	}
}

func TestEnsurePerformanceIndexesIdempotentAndUsedByPlanner(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "indexes_test.db")
	db, info, err := openDatabase("sqlite://"+dbFile, newGormConfig())
	if err != nil {
		t.Fatalf("openDatabase failed: %v", err)
	}
	configureConnectionPool(db, info.Dialect, info.IsMemory)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB() failed: %v", err)
	}
	defer sqlDB.Close()

	// Fresh DB without tables yet: EnsurePerformanceIndexes must succeed gracefully without error.
	if err := EnsurePerformanceIndexes(db); err != nil {
		t.Fatalf("EnsurePerformanceIndexes on empty DB failed: %v", err)
	}

	// Create schema matching models/node.go, models/task.go, models/iplogs.go.
	ddl := []string{
		`CREATE TABLE nodes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			source_id INTEGER,
			"group" TEXT,
			landing_ip TEXT
		)`,
		`CREATE TABLE tasks (
			id TEXT PRIMARY KEY,
			created_at DATETIME
		)`,
		`CREATE TABLE sub_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			subcription_id INTEGER,
			share_id INTEGER
		)`,
	}
	for _, stmt := range ddl {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("create table failed (%s): %v", stmt, err)
		}
	}

	// Run twice to verify full idempotency.
	if err := EnsurePerformanceIndexes(db); err != nil {
		t.Fatalf("first EnsurePerformanceIndexes failed: %v", err)
	}
	if err := EnsurePerformanceIndexes(db); err != nil {
		t.Fatalf("second EnsurePerformanceIndexes failed: %v", err)
	}

	expectedIndexes := []string{
		"idx_nodes_source_id",
		"idx_nodes_group",
		"idx_nodes_landing_ip",
		"idx_tasks_created_at",
		"idx_sub_logs_subcription_id",
		"idx_sub_logs_share_id",
	}

	var rows []struct {
		Name string
	}
	if err := db.Raw("SELECT name FROM sqlite_master WHERE type = 'index'").Scan(&rows).Error; err != nil {
		t.Fatalf("query sqlite_master failed: %v", err)
	}
	found := make(map[string]bool, len(rows))
	for _, r := range rows {
		found[r.Name] = true
	}
	for _, idxName := range expectedIndexes {
		if !found[idxName] {
			t.Fatalf("expected index %q to exist in sqlite_master; found=%v", idxName, found)
		}
	}

	// Verify SQLite query planner actually picks up each index.
	planChecks := []struct {
		query     string
		wantIndex string
	}{
		{query: `SELECT id FROM nodes WHERE source_id = 1`, wantIndex: "idx_nodes_source_id"},
		{query: `SELECT id FROM nodes WHERE "group" = 'hk'`, wantIndex: "idx_nodes_group"},
		{query: `SELECT id FROM nodes WHERE landing_ip = '1.1.1.1'`, wantIndex: "idx_nodes_landing_ip"},
		{query: `SELECT id FROM tasks ORDER BY created_at DESC LIMIT 10`, wantIndex: "idx_tasks_created_at"},
		{query: `SELECT id FROM sub_logs WHERE subcription_id = 1`, wantIndex: "idx_sub_logs_subcription_id"},
		{query: `SELECT id FROM sub_logs WHERE share_id = 1`, wantIndex: "idx_sub_logs_share_id"},
	}
	for _, tc := range planChecks {
		var plans []struct {
			Detail string
		}
		if err := db.Raw("EXPLAIN QUERY PLAN " + tc.query).Scan(&plans).Error; err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN (%s) failed: %v", tc.query, err)
		}
		var joined strings.Builder
		for _, p := range plans {
			joined.WriteString(p.Detail)
			joined.WriteByte('\n')
		}
		if !strings.Contains(joined.String(), tc.wantIndex) {
			t.Fatalf("query %q plan did not reference %q:\n%s", tc.query, tc.wantIndex, joined.String())
		}
	}
}

func TestSQLiteWALConcurrentReadsAndWritesWithoutBusyErrors(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "concurrent_wal_test.db")
	db, info, err := openDatabase("sqlite://"+dbFile, newGormConfig())
	if err != nil {
		t.Fatalf("openDatabase failed: %v", err)
	}
	configureConnectionPool(db, info.Dialect, info.IsMemory)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB() failed: %v", err)
	}
	defer sqlDB.Close()

	if err := db.Exec(`CREATE TABLE kv (id INTEGER PRIMARY KEY AUTOINCREMENT, k TEXT, v TEXT)`).Error; err != nil {
		t.Fatalf("create table kv failed: %v", err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 32)

	// 4 concurrent writers + 8 concurrent readers under WAL + busy_timeout=5000.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if err := db.Exec(`INSERT INTO kv (k, v) VALUES (?, ?)`, "writer", "val").Error; err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}
	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				var cnt int64
				if err := db.Raw(`SELECT COUNT(*) FROM kv`).Scan(&cnt).Error; err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("unexpected concurrent SQLite WAL error: %v", err)
	}
}

func TestInitSQLiteEndToEndAppliesPragmasAndIndexes(t *testing.T) {
	oldDB := DB
	oldDialect := Dialect
	t.Cleanup(func() {
		if DB != nil && DB != oldDB {
			if sqlDB, err := DB.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
		DB = oldDB
		Dialect = oldDialect
		config.SetCommandLineConfig(nil)
	})

	dbDir := t.TempDir()
	dbFile := filepath.Join(dbDir, defaultSQLiteFilename)

	// Pre-populate an existing DB with the target tables (no indexes yet),
	// then call database.Init() to verify Init() configures PRAGMAs AND creates all 6 indexes.
	seedDB, _, err := openDatabase("sqlite://"+dbFile, newGormConfig())
	if err != nil {
		t.Fatalf("seed openDatabase failed: %v", err)
	}
	for _, stmt := range []string{
		`CREATE TABLE nodes (id INTEGER PRIMARY KEY AUTOINCREMENT, source_id INTEGER, "group" TEXT, landing_ip TEXT)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, created_at DATETIME)`,
		`CREATE TABLE sub_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, subcription_id INTEGER, share_id INTEGER)`,
	} {
		if err := seedDB.Exec(stmt).Error; err != nil {
			t.Fatalf("seed DDL (%s) failed: %v", stmt, err)
		}
	}
	if seedSQL, err := seedDB.DB(); err == nil {
		_ = seedSQL.Close()
	}

	config.SetCommandLineConfig(&config.CommandLineConfig{
		DBPath: dbDir,
	})
	if err := Init(); err != nil {
		t.Fatalf("database.Init() failed: %v", err)
	}
	if DB == nil || !IsSQLite() {
		t.Fatalf("expected SQLite DB to be initialized, DB=%v Dialect=%q", DB, Dialect)
	}

	var journalMode string
	if err := DB.Raw("PRAGMA journal_mode").Scan(&journalMode).Error; err != nil || strings.ToLower(journalMode) != "wal" {
		t.Fatalf("PRAGMA journal_mode=%q err=%v, want wal", journalMode, err)
	}
	var synchronous int
	if err := DB.Raw("PRAGMA synchronous").Scan(&synchronous).Error; err != nil || synchronous != 1 {
		t.Fatalf("PRAGMA synchronous=%d err=%v, want 1", synchronous, err)
	}
	var busyTimeout int
	if err := DB.Raw("PRAGMA busy_timeout").Scan(&busyTimeout).Error; err != nil || busyTimeout != 5000 {
		t.Fatalf("PRAGMA busy_timeout=%d err=%v, want 5000", busyTimeout, err)
	}
	var cacheSize int
	if err := DB.Raw("PRAGMA cache_size").Scan(&cacheSize).Error; err != nil || cacheSize != -64000 {
		t.Fatalf("PRAGMA cache_size=%d err=%v, want -64000", cacheSize, err)
	}

	var indexNames []string
	if err := DB.Raw("SELECT name FROM sqlite_master WHERE type = 'index'").Scan(&indexNames).Error; err != nil {
		t.Fatalf("query sqlite_master failed: %v", err)
	}
	present := make(map[string]bool, len(indexNames))
	for _, n := range indexNames {
		present[n] = true
	}
	for _, wantIdx := range []string{
		"idx_nodes_source_id",
		"idx_nodes_group",
		"idx_nodes_landing_ip",
		"idx_tasks_created_at",
		"idx_sub_logs_subcription_id",
		"idx_sub_logs_share_id",
	} {
		if !present[wantIdx] {
			t.Fatalf("Init() missing index %q; found=%v", wantIdx, indexNames)
		}
	}
}
