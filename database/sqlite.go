package database

import (
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sublink/config"
	"sublink/utils"
	"time"

	"github.com/glebarez/sqlite"
	mysqlcfg "github.com/go-sql-driver/mysql"
	gmysql "gorm.io/driver/mysql"
	gpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	DialectSQLite   = "sqlite"
	DialectMySQL    = "mysql"
	DialectPostgres = "postgres"

	defaultSQLiteFilename = "sublink.db"
)

var DB *gorm.DB

// Dialect 表示当前已初始化的数据库方言
var Dialect = DialectSQLite

// IsInitialized 标记数据库是否已初始化迁移
var IsInitialized bool

type dbConnectionInfo struct {
	Dialect            string
	Dialector          gorm.Dialector
	BootstrapDialector gorm.Dialector
	DBName             string
	RedactedDSN        string
	IsMemory           bool
}

// isDemoMode 判断是否为演示模式（避免循环导入）
func isDemoMode() bool {
	val := os.Getenv("SUBLINK_DEMO_MODE")
	return strings.EqualFold(val, "true") || val == "1"
}

// Init 初始化数据库连接，支持 sqlite/mysql/postgres。
func Init() error {
	// 演示模式使用内存数据库
	if isDemoMode() {
		return initMemorySqlite()
	}

	rawDSN := strings.TrimSpace(config.GetDSN())
	if rawDSN == "" {
		rawDSN = defaultSQLiteDSN(config.GetDBPath())
	}

	db, info, err := openDatabase(rawDSN, newGormConfig())
	if err != nil {
		DB = nil
		utils.Error("连接数据库失败: %v", err)
		return err
	}

	configureConnectionPool(db, info.Dialect, info.IsMemory)

	if err := EnsurePerformanceIndexes(db); err != nil {
		utils.Warn("初始化数据库性能索引失败: %v", err)
	}

	DB = db
	Dialect = info.Dialect
	utils.Info("数据库已初始化: driver=%s, dsn=%s", info.Dialect, info.RedactedDSN)
	return nil
}

// InitSqlite 为旧调用方保留兼容入口。
func InitSqlite() error {
	return Init()
}

func IsSQLite() bool {
	return Dialect == DialectSQLite
}

func IsMySQL() bool {
	return Dialect == DialectMySQL
}

func IsPostgres() bool {
	return Dialect == DialectPostgres
}

func defaultSQLiteDSN(dbPath string) string {
	dbFile := filepath.Join(dbPath, defaultSQLiteFilename)
	return "sqlite://" + dbFile
}

// OpenMigrationSourceSQLite 打开上传的源 SQLite 数据库，供跨库迁移读取旧数据使用。
func OpenMigrationSourceSQLite(dbPath string) (*gorm.DB, error) {
	return gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
}

func openDatabase(rawDSN string, gormConfig *gorm.Config) (*gorm.DB, *dbConnectionInfo, error) {
	info, err := buildConnectionInfo(rawDSN)
	if err != nil {
		return nil, nil, err
	}

	db, err := gorm.Open(info.Dialector, gormConfig)
	if err != nil {
		if info.BootstrapDialector != nil && isMissingDatabaseError(info.Dialect, err) {
			if createErr := createDatabase(info, gormConfig); createErr != nil {
				return nil, nil, fmt.Errorf("%w; 自动建库失败: %v", err, createErr)
			}
			db, err = gorm.Open(info.Dialector, gormConfig)
			if err == nil {
				return db, info, nil
			}
		}
		return nil, nil, err
	}

	if info.Dialect == DialectSQLite {
		if err := applySQLitePragmas(db, info.IsMemory); err != nil {
			return nil, nil, err
		}
	}

	return db, info, nil
}

func buildConnectionInfo(rawDSN string) (*dbConnectionInfo, error) {
	rawDSN = strings.TrimSpace(rawDSN)
	if rawDSN == "" {
		return nil, fmt.Errorf("数据库 DSN 不能为空")
	}

	switch {
	case isMySQLDSN(rawDSN):
		return buildMySQLConnectionInfo(rawDSN)
	case isPostgresDSN(rawDSN):
		return buildPostgresConnectionInfo(rawDSN)
	case isSQLiteDSN(rawDSN):
		return buildSQLiteConnectionInfo(rawDSN)
	default:
		return nil, fmt.Errorf("不支持的数据库 DSN: %s", rawDSN)
	}
}

func isMySQLDSN(rawDSN string) bool {
	return strings.HasPrefix(strings.ToLower(rawDSN), "mysql://")
}

func isPostgresDSN(rawDSN string) bool {
	lower := strings.ToLower(rawDSN)
	return strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://")
}

func isSQLiteDSN(rawDSN string) bool {
	lower := strings.ToLower(rawDSN)
	return strings.HasPrefix(lower, "sqlite://") ||
		strings.HasPrefix(lower, "file:") ||
		strings.HasPrefix(rawDSN, "/") ||
		strings.HasPrefix(rawDSN, "./") ||
		strings.HasPrefix(rawDSN, "../")
}

type sqlitePragma struct {
	name  string
	value string
}

var defaultSQLitePragmas = []sqlitePragma{
	{name: "journal_mode", value: "WAL"},
	{name: "synchronous", value: "NORMAL"},
	{name: "busy_timeout", value: "5000"},
	{name: "cache_size", value: "-64000"},
	{name: "foreign_keys", value: "ON"},
}

func isMemorySQLiteDSN(driverDSN string) bool {
	base := driverDSN
	if idx := strings.Index(base, "?"); idx >= 0 {
		base = base[:idx]
	}
	return base == ":memory:" || strings.HasPrefix(base, "file::memory:") || strings.Contains(strings.ToLower(driverDSN), "mode=memory")
}

func buildSQLiteConnectionInfo(rawDSN string) (*dbConnectionInfo, error) {
	driverDSN := strings.TrimSpace(rawDSN)
	if strings.HasPrefix(strings.ToLower(driverDSN), "sqlite://") {
		driverDSN = driverDSN[len("sqlite://"):]
	}
	isMem := isMemorySQLiteDSN(driverDSN)
	driverDSN = mergeSQLitePragmas(driverDSN, defaultSQLitePragmas)

	if err := ensureSQLiteDir(driverDSN); err != nil {
		return nil, err
	}

	return &dbConnectionInfo{
		Dialect:     DialectSQLite,
		Dialector:   sqlite.Open(driverDSN),
		DBName:      baseSQLiteName(driverDSN),
		RedactedDSN: driverDSN,
		IsMemory:    isMem,
	}, nil
}

func applySQLitePragmas(db *gorm.DB, isMemory bool) error {
	pragmas := []string{
		"PRAGMA synchronous=NORMAL",
		"PRAGMA busy_timeout=5000",
		"PRAGMA cache_size=-64000",
		"PRAGMA foreign_keys=ON",
	}
	if !isMemory {
		pragmas = append([]string{"PRAGMA journal_mode=WAL"}, pragmas...)
	}
	for _, stmt := range pragmas {
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("执行 SQLite %s 失败: %w", stmt, err)
		}
	}
	return nil
}

type performanceIndexSpec struct {
	table     string
	column    string
	name      string
	sqliteSQL string
	mysqlSQL  string
}

var performanceIndexes = []performanceIndexSpec{
	{
		table:     "nodes",
		column:    "source_id",
		name:      "idx_nodes_source_id",
		sqliteSQL: `CREATE INDEX IF NOT EXISTS idx_nodes_source_id ON nodes(source_id)`,
		mysqlSQL:  "CREATE INDEX idx_nodes_source_id ON `nodes`(`source_id`)",
	},
	{
		table:     "nodes",
		column:    "group",
		name:      "idx_nodes_group",
		sqliteSQL: `CREATE INDEX IF NOT EXISTS idx_nodes_group ON nodes("group")`,
		mysqlSQL:  "CREATE INDEX idx_nodes_group ON `nodes`(`group`(191))",
	},
	{
		table:     "nodes",
		column:    "landing_ip",
		name:      "idx_nodes_landing_ip",
		sqliteSQL: `CREATE INDEX IF NOT EXISTS idx_nodes_landing_ip ON nodes(landing_ip)`,
		mysqlSQL:  "CREATE INDEX idx_nodes_landing_ip ON `nodes`(`landing_ip`(191))",
	},
	{
		table:     "tasks",
		column:    "created_at",
		name:      "idx_tasks_created_at",
		sqliteSQL: `CREATE INDEX IF NOT EXISTS idx_tasks_created_at ON tasks(created_at DESC)`,
		mysqlSQL:  "CREATE INDEX idx_tasks_created_at ON `tasks`(`created_at` DESC)",
	},
	{
		table:     "sub_logs",
		column:    "subcription_id",
		name:      "idx_sub_logs_subcription_id",
		sqliteSQL: `CREATE INDEX IF NOT EXISTS idx_sub_logs_subcription_id ON sub_logs(subcription_id)`,
		mysqlSQL:  "CREATE INDEX idx_sub_logs_subcription_id ON `sub_logs`(`subcription_id`)",
	},
	{
		table:     "sub_logs",
		column:    "share_id",
		name:      "idx_sub_logs_share_id",
		sqliteSQL: `CREATE INDEX IF NOT EXISTS idx_sub_logs_share_id ON sub_logs(share_id)`,
		mysqlSQL:  "CREATE INDEX idx_sub_logs_share_id ON `sub_logs`(`share_id`)",
	},
}

// EnsurePerformanceIndexes idempotently creates missing high-frequency indexes
// whenever the target tables and columns exist. Safe to call both during
// database.Init() (existing DBs) and immediately after schema migrations (fresh DBs).
func EnsurePerformanceIndexes(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	migrator := db.Migrator()
	dialectName := ""
	if db.Dialector != nil {
		dialectName = db.Dialector.Name()
	}

	for _, spec := range performanceIndexes {
		if !migrator.HasTable(spec.table) || !migrator.HasColumn(spec.table, spec.column) {
			continue
		}
		switch dialectName {
		case "mysql":
			if migrator.HasIndex(spec.table, spec.name) {
				continue
			}
			if err := db.Exec(spec.mysqlSQL).Error; err != nil {
				utils.Warn("创建 MySQL 索引 %s 失败: %v", spec.name, err)
			}
		default:
			if err := db.Exec(spec.sqliteSQL).Error; err != nil {
				return fmt.Errorf("创建索引 %s 失败: %w", spec.name, err)
			}
		}
	}
	return nil
}

func baseSQLiteName(driverDSN string) string {
	base := driverDSN
	if idx := strings.Index(base, "?"); idx >= 0 {
		base = base[:idx]
	}
	return filepath.Base(base)
}

func ensureSQLiteDir(driverDSN string) error {
	base := driverDSN
	if idx := strings.Index(base, "?"); idx >= 0 {
		base = base[:idx]
	}

	if base == "" || strings.HasPrefix(base, "file::memory:") || strings.HasPrefix(base, ":memory:") {
		return nil
	}

	if strings.HasPrefix(base, "file:") {
		return nil
	}

	dir := filepath.Dir(base)
	if dir == "." || dir == "" {
		return nil
	}

	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建 SQLite 目录失败: %w", err)
	}
	return nil
}

func buildMySQLConnectionInfo(rawDSN string) (*dbConnectionInfo, error) {
	stripped := strings.TrimSpace(rawDSN[len("mysql://"):])
	if stripped == "" {
		return nil, fmt.Errorf("MySQL DSN 不能为空")
	}

	var (
		cfg *mysqlcfg.Config
		err error
	)

	if !strings.Contains(stripped, "@tcp(") && !strings.Contains(stripped, "@unix(") {
		parsed, err := url.Parse(rawDSN)
		if err != nil {
			return nil, fmt.Errorf("解析 MySQL DSN 失败: %w", err)
		}

		if parsed.Host == "" {
			return nil, fmt.Errorf("MySQL DSN 缺少主机地址")
		}

		dbName := strings.TrimPrefix(parsed.Path, "/")
		if dbName == "" {
			return nil, fmt.Errorf("MySQL DSN 缺少数据库名")
		}

		cfg = mysqlcfg.NewConfig()
		cfg.User = parsed.User.Username()
		password, _ := parsed.User.Password()
		cfg.Passwd = password
		cfg.Net = "tcp"
		cfg.Addr = parsed.Host
		cfg.DBName = dbName

		params := parsed.Query()
		if parseTimeValue := params.Get("parseTime"); parseTimeValue != "" {
			parseTime, err := strconv.ParseBool(parseTimeValue)
			if err != nil {
				return nil, fmt.Errorf("解析 MySQL DSN 参数 parseTime 失败: %w", err)
			}
			cfg.ParseTime = parseTime
			params.Del("parseTime")
		} else {
			cfg.ParseTime = true
		}

		if locValue := params.Get("loc"); locValue != "" {
			location, err := time.LoadLocation(locValue)
			if err != nil {
				return nil, fmt.Errorf("解析 MySQL DSN 参数 loc 失败: %w", err)
			}
			cfg.Loc = location
			params.Del("loc")
		} else {
			cfg.Loc = time.Local
		}

		if params.Get("charset") == "" {
			params.Set("charset", "utf8mb4")
		}

		cfg.Params = make(map[string]string, len(params))
		for key, values := range params {
			if len(values) == 0 {
				continue
			}
			cfg.Params[key] = values[len(values)-1]
		}

	} else {
		cfg, err = mysqlcfg.ParseDSN(stripped)
		if err != nil {
			return nil, fmt.Errorf("解析 MySQL DSN 失败: %w", err)
		}
		if cfg.DBName == "" {
			return nil, fmt.Errorf("MySQL DSN 缺少数据库名")
		}
		if !strings.Contains(stripped, "parseTime=") {
			cfg.ParseTime = true
		}
		if !strings.Contains(stripped, "loc=") {
			cfg.Loc = time.Local
		}
		if !strings.Contains(stripped, "charset=") {
			if cfg.Params == nil {
				cfg.Params = make(map[string]string)
			}
			cfg.Params["charset"] = "utf8mb4"
		}
	}

	driverDSN := cfg.FormatDSN()
	adminCfg := *cfg
	adminCfg.DBName = ""

	return &dbConnectionInfo{
		Dialect:            DialectMySQL,
		Dialector:          gmysql.Open(driverDSN),
		BootstrapDialector: gmysql.Open(adminCfg.FormatDSN()),
		DBName:             cfg.DBName,
		RedactedDSN:        "mysql://" + redactMySQLDriverDSN(driverDSN),
	}, nil
}

func buildPostgresConnectionInfo(rawDSN string) (*dbConnectionInfo, error) {
	parsed, err := url.Parse(rawDSN)
	if err != nil {
		return nil, fmt.Errorf("解析 PostgreSQL DSN 失败: %w", err)
	}

	dbName := strings.TrimPrefix(parsed.Path, "/")
	if dbName == "" {
		return nil, fmt.Errorf("PostgreSQL DSN 缺少数据库名")
	}

	bootstrapURL := *parsed
	bootstrapURL.Path = "/postgres"
	if bootstrapURL.RawPath != "" {
		bootstrapURL.RawPath = "/postgres"
	} else {
		bootstrapURL.RawPath = ""
	}

	return &dbConnectionInfo{
		Dialect:            DialectPostgres,
		Dialector:          gpostgres.Open(rawDSN),
		BootstrapDialector: gpostgres.Open(bootstrapURL.String()),
		DBName:             dbName,
		RedactedDSN:        redactURLDSN(rawDSN),
	}, nil
}

func isMissingDatabaseError(dialect string, err error) bool {
	if err == nil {
		return false
	}

	switch dialect {
	case DialectMySQL:
		if mysqlErr, ok := errors.AsType[*mysqlcfg.MySQLError](err); ok {
			return mysqlErr.Number == 1049
		}
		return strings.Contains(err.Error(), "Unknown database")
	case DialectPostgres:
		errText := strings.ToLower(err.Error())
		return strings.Contains(errText, "database") && strings.Contains(errText, "does not exist")
	default:
		return false
	}
}

func createDatabase(info *dbConnectionInfo, gormConfig *gorm.Config) error {
	if info.BootstrapDialector == nil || info.DBName == "" {
		return fmt.Errorf("缺少自动建库所需的连接信息")
	}

	adminDB, err := gorm.Open(info.BootstrapDialector, gormConfig)
	if err != nil {
		return err
	}

	sqlText := createDatabaseSQL(info.Dialect, info.DBName)
	if err := adminDB.Exec(sqlText).Error; err != nil {
		if info.Dialect == DialectPostgres && strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return nil
		}
		return err
	}

	utils.Info("数据库不存在，已自动创建: %s", info.DBName)
	return nil
}

func createDatabaseSQL(dialect, dbName string) string {
	switch dialect {
	case DialectMySQL:
		return fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci", quoteIdentifier(dialect, dbName))
	case DialectPostgres:
		return fmt.Sprintf("CREATE DATABASE %s", quoteIdentifier(dialect, dbName))
	default:
		return ""
	}
}

func quoteIdentifier(dialect, value string) string {
	switch dialect {
	case DialectMySQL:
		return "`" + strings.ReplaceAll(value, "`", "``") + "`"
	case DialectPostgres:
		return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
	default:
		return value
	}
}

// mergeSQLitePragmas appends missing glebarez/sqlite (modernc.org/sqlite) _pragma=name(value)
// query parameters without duplicating pragmas already specified in the DSN.
func mergeSQLitePragmas(rawValue string, defaults []sqlitePragma) string {
	base := rawValue
	rawQuery := ""
	if idx := strings.Index(rawValue, "?"); idx >= 0 {
		base = rawValue[:idx]
		rawQuery = rawValue[idx+1:]
	}

	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rawValue
	}

	existingPragmas := make(map[string]struct{}, len(values["_pragma"]))
	for _, p := range values["_pragma"] {
		name := p
		if i := strings.IndexAny(name, "(="); i >= 0 {
			name = name[:i]
		}
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "" {
			existingPragmas[name] = struct{}{}
		}
	}

	var extra []string
	for _, def := range defaults {
		key := strings.ToLower(strings.TrimSpace(def.name))
		if _, exists := existingPragmas[key]; exists {
			continue
		}
		extra = append(extra, fmt.Sprintf("_pragma=%s(%s)", def.name, def.value))
		existingPragmas[key] = struct{}{}
	}

	if len(extra) == 0 {
		return rawValue
	}
	if rawQuery == "" {
		return base + "?" + strings.Join(extra, "&")
	}
	return base + "?" + rawQuery + "&" + strings.Join(extra, "&")
}

func redactURLDSN(rawDSN string) string {
	parsed, err := url.Parse(rawDSN)
	if err != nil {
		return rawDSN
	}

	if parsed.User == nil {
		return rawDSN
	}

	username := parsed.User.Username()
	if _, hasPassword := parsed.User.Password(); hasPassword {
		parsed.User = url.UserPassword(username, "***")
	}
	return parsed.String()
}

func redactMySQLDriverDSN(rawDSN string) string {
	re := regexp.MustCompile(`^([^:]+):([^@]*)@`)
	return re.ReplaceAllString(rawDSN, `$1:***@`)
}

func newGormConfig() *gorm.Config {
	return &gorm.Config{
		Logger: logger.New(
			log.New(os.Stdout, "\r\n", log.LstdFlags),
			logger.Config{
				SlowThreshold:             time.Second,
				LogLevel:                  logger.Warn,
				IgnoreRecordNotFoundError: true,
				Colorful:                  true,
			},
		),
	}
}

func configureConnectionPool(db *gorm.DB, dialect string, isMemory bool) {
	sqlDB, err := db.DB()
	if err != nil {
		utils.Error("获取底层数据库连接失败: %v", err)
		return
	}

	switch dialect {
	case DialectSQLite:
		if isMemory {
			sqlDB.SetMaxIdleConns(1)
			sqlDB.SetMaxOpenConns(1)
			sqlDB.SetConnMaxLifetime(0)
			utils.Info("SQLite 内存数据库连接池配置完成: MaxIdle=1, MaxOpen=1")
			return
		}
		// WAL 模式下允许多个并发读连接与单写连接协同工作；将 MaxOpen 限制在合理上限，
		// 既保证并发读流畅，又避免大量并发写争抢触发 SQLITE_BUSY 及每连接 cache_size(-64000) 过度膨胀。
		sqlDB.SetMaxIdleConns(4)
		sqlDB.SetMaxOpenConns(8)
		sqlDB.SetConnMaxLifetime(time.Hour)
		sqlDB.SetConnMaxIdleTime(15 * time.Minute)
		utils.Info("SQLite 连接池配置完成: MaxIdle=4, MaxOpen=8, MaxLifetime=1h, MaxIdleTime=15m")
	default:
		sqlDB.SetMaxIdleConns(10)
		sqlDB.SetMaxOpenConns(100)
		sqlDB.SetConnMaxLifetime(time.Hour)
		utils.Info("数据库连接池配置完成: MaxIdle=10, MaxOpen=100, MaxLifetime=1h")
	}
}

// initMemorySqlite 初始化内存数据库（演示模式专用）
func initMemorySqlite() error {
	// 使用 file::memory:?cache=shared 确保多个连接共享同一内存数据库
	dsn := "file::memory:?cache=shared&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=cache_size(-64000)"

	// 连接数据库
	db, err := gorm.Open(sqlite.Open(dsn), newGormConfig())
	if err != nil {
		utils.Error("连接内存数据库失败: %v", err)
		return err
	}

	// 配置连接池 - 内存数据库需要保持连接活跃
	sqlDB, err := db.DB()
	if err != nil {
		utils.Error("获取底层数据库连接失败: %v", err)
	} else {
		sqlDB.SetMaxIdleConns(1)
		sqlDB.SetMaxOpenConns(1)
		sqlDB.SetConnMaxLifetime(0) // 不过期
	}

	DB = db
	Dialect = DialectSQLite
	utils.Info("演示模式：使用内存数据库")
	return nil
}
