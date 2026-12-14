// db 包 — SQLite 数据库初始化与迁移
//
// 职责：
//   - 打开 SQLite 连接（modernc.org/sqlite，纯 Go，无 CGO）
//   - 执行 PRAGMA 配置（WAL、busy_timeout、foreign_keys、synchronous）
//   - 运行迁移文件（embed 的 SQL 文件）
//   - 提供 *sql.DB 给各 repository 使用
package db

import (
	"database/sql"
	"embed"
	"fmt"
	"log/slog"
	"net/url"
	"runtime"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

const (
	defaultBusyTimeoutMS = 5000
	defaultCacheSizeKB   = -8000
	minFilePoolConns     = 4
	maxFilePoolConns     = 8
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// ============================================================
// 数据库初始化
// ============================================================

// Open 打开 SQLite 数据库连接并执行初始化配置
//
// 参数：
//   - dsn: SQLite 数据源名称，如 "file:/path/to/panel.db"、原始文件路径或 ":memory:"
//
// 初始化流程：
//  1. 规范化 DSN，确保连接池内每条连接都应用一致的 PRAGMA 与 _txlock=immediate
//  2. 配置有界且常驻的连接池，避免纯 Go SQLite 驱动反复建连与释放页缓存
//  3. 测试连接是否可用
func Open(dsn string) (*sql.DB, error) {
	normalizedDSN, isMemory, sharedMemory := normalizeDSN(dsn)
	slog.Info("打开 SQLite 数据库", "dsn", dsn)

	db, err := sql.Open("sqlite", normalizedDSN)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 失败: %w", err)
	}

	if isMemory && !sharedMemory {
		// 非共享内存库每条连接都是独立空库，必须固定为单连接。
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		maxConns := filePoolConns()
		db.SetMaxOpenConns(maxConns)
		db.SetMaxIdleConns(maxConns)
	}
	db.SetConnMaxLifetime(0)

	// 测试连接并触发首条连接的 PRAGMA 校验
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("数据库连接测试失败: %w", err)
	}

	return db, nil
}

func filePoolConns() int {
	n := runtime.NumCPU()
	if n < minFilePoolConns {
		return minFilePoolConns
	}
	if n > maxFilePoolConns {
		return maxFilePoolConns
	}
	return n
}

func normalizeDSN(raw string) (dsn string, isMemory bool, sharedMemory bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == ":memory:" {
		return buildMemoryDSN(url.Values{}), true, false
	}

	if !strings.HasPrefix(trimmed, "file:") {
		return DSNFromPath(trimmed, defaultBusyTimeoutMS), false, false
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed, strings.Contains(trimmed, ":memory:"), strings.Contains(trimmed, "cache=shared")
	}

	q := parsed.Query()
	isMem := parsed.Opaque == ":memory:" || parsed.Path == ":memory:" || strings.EqualFold(q.Get("mode"), "memory")
	shared := strings.EqualFold(q.Get("cache"), "shared")
	applyDefaultQueryParams(q, defaultBusyTimeoutMS, !isMem)
	parsed.RawQuery = q.Encode()
	return parsed.String(), isMem, shared
}

func buildMemoryDSN(q url.Values) string {
	applyDefaultQueryParams(q, defaultBusyTimeoutMS, false)
	return "file::memory:?" + q.Encode()
}

func applyDefaultQueryParams(q url.Values, busyTimeout int, isFile bool) {
	if busyTimeout <= 0 {
		busyTimeout = defaultBusyTimeoutMS
	}
	existing := make(map[string]bool, len(q["_pragma"]))
	for _, p := range q["_pragma"] {
		if name := pragmaName(p); name != "" {
			existing[name] = true
		}
	}
	addPragma := func(name, expr string) {
		if !existing[name] {
			q.Add("_pragma", expr)
			existing[name] = true
		}
	}

	if isFile {
		addPragma("journal_mode", "journal_mode(WAL)")
		addPragma("synchronous", "synchronous(NORMAL)")
		addPragma("cache_size", "cache_size("+strconv.Itoa(defaultCacheSizeKB)+")")
	}
	addPragma("busy_timeout", "busy_timeout("+strconv.Itoa(busyTimeout)+")")
	addPragma("foreign_keys", "foreign_keys(1)")
	addPragma("temp_store", "temp_store(MEMORY)")

	if q.Get("_txlock") == "" {
		q.Set("_txlock", "immediate")
	}
}

func pragmaName(expr string) string {
	s := strings.TrimSpace(expr)
	if idx := strings.IndexAny(s, "(="); idx > 0 {
		s = s[:idx]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// ============================================================
// 迁移运行器
// ============================================================

// Migration 表示一个待执行的数据库迁移
type Migration struct {
	Version int    // 迁移版本号，从文件名解析（如 0001 → 1）
	SQL     string // 迁移 SQL 内容
}

// RunMigrations 执行所有未应用的迁移
//
// 工作方式：
//  1. 从 embed.FS 读取 migrations/*.sql 文件
//  2. 查询 schema_migrations 表获取已应用的版本
//  3. 按版本号顺序执行未应用的迁移
//  4. 每个迁移在一个事务内执行，成功后记录版本号
//
// 迁移文件命名规则：{version}_{description}.sql（如 0001_init.sql）
func RunMigrations(db *sql.DB) error {
	// 读取所有嵌入的迁移文件
	migrations, err := loadMigrations()
	if err != nil {
		return fmt.Errorf("加载迁移文件失败: %w", err)
	}

	if len(migrations) == 0 {
		slog.Info("没有发现迁移文件")
		return nil
	}

	// 获取已应用的版本
	applied, err := getAppliedVersions(db)
	if err != nil {
		return fmt.Errorf("查询已应用迁移版本失败: %w", err)
	}
	known := make(map[int]bool, len(migrations))
	for _, migration := range migrations {
		known[migration.Version] = true
	}
	for version := range applied {
		if !known[version] {
			return fmt.Errorf("数据库已使用本程序不支持的迁移 %d；请启动兼容的较新版本或 Docker 镜像", version)
		}
	}

	// 按版本号排序，依次执行
	for _, m := range migrations {
		if applied[m.Version] {
			slog.Debug("迁移已应用，跳过", "version", m.Version)
			continue
		}

		slog.Info("执行数据库迁移", "version", m.Version)

		// 在事务内执行迁移
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("开启迁移事务失败 (version=%d): %w", m.Version, err)
		}

		if _, err := tx.Exec(m.SQL); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("执行迁移 SQL 失败 (version=%d): %w", m.Version, err)
		}

		// 记录已应用的版本
		if _, err := tx.Exec(
			"INSERT INTO schema_migrations (version) VALUES (?)",
			m.Version,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("记录迁移版本失败 (version=%d): %w", m.Version, err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("提交迁移事务失败 (version=%d): %w", m.Version, err)
		}

		slog.Info("数据库迁移完成", "version", m.Version)
	}

	return nil
}

// loadMigrations 从 embed.FS 加载所有迁移文件并按版本号排序
func loadMigrations() ([]Migration, error) {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return nil, err
	}

	var migrations []Migration
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}

		// 从文件名解析版本号：0001_init.sql → 1
		versionStr := strings.SplitN(entry.Name(), "_", 2)[0]
		version, err := strconv.Atoi(versionStr)
		if err != nil {
			return nil, fmt.Errorf("解析迁移文件版本号失败 %q: %w", entry.Name(), err)
		}

		content, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("读取迁移文件失败 %q: %w", entry.Name(), err)
		}

		migrations = append(migrations, Migration{
			Version: version,
			SQL:     string(content),
		})
	}

	// 按版本号升序排列
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].Version < migrations[j].Version
	})

	return migrations, nil
}

// getAppliedVersions 查询已应用的迁移版本
func getAppliedVersions(db *sql.DB) (map[int]bool, error) {
	var exists bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations')").Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return make(map[int]bool), nil
	}
	rows, err := db.Query("SELECT version FROM schema_migrations")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	applied := make(map[int]bool)
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		applied[v] = true
	}
	return applied, rows.Err()
}

// ============================================================
// 辅助函数
// ============================================================

// DSNFromPath 根据文件路径生成 SQLite 数据源名称
func DSNFromPath(dbPath string, busyTimeout int) string {
	q := url.Values{}
	applyDefaultQueryParams(q, busyTimeout, true)
	uri := url.URL{
		Scheme:   "file",
		Path:     dbPath,
		RawQuery: q.Encode(),
	}
	return uri.String()
}
