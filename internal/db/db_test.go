// db 包的数据库初始化和迁移测试
package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestOpenMemory 测试内存数据库打开和 PRAGMA 配置
func TestOpenMemory(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存数据库失败: %v", err)
	}
	defer db.Close()

	// 注意：:memory: 数据库不支持 WAL，journal_mode 会是 "memory"
	// 这是 SQLite 的限制，生产环境使用文件数据库时 WAL 才会生效
	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("查询 journal_mode 失败: %v", err)
	}
	// :memory: 模式下 journal_mode 为 "memory"，文件模式才为 "wal"
	t.Logf("journal_mode = %s（:memory: 模式下预期为 memory）", journalMode)

	// 验证 foreign_keys 已开启
	var fkEnabled int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fkEnabled); err != nil {
		t.Fatalf("查询 foreign_keys 失败: %v", err)
	}
	if fkEnabled != 1 {
		t.Errorf("foreign_keys 期望 1，实际 %d", fkEnabled)
	}

	// 验证 busy_timeout
	var busyTimeout int
	if err := db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("查询 busy_timeout 失败: %v", err)
	}
	if busyTimeout != 5000 {
		t.Errorf("busy_timeout 期望 5000，实际 %d", busyTimeout)
	}
}

// TestOpenFile 测试文件数据库打开
func TestOpenFile(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("打开文件数据库失败: %v", err)
	}
	defer db.Close()

	// 验证文件已创建
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		t.Error("数据库文件应已创建")
	}
}

// TestRunMigrations 测试迁移执行
func TestRunMigrations(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("加载迁移失败: %v", err)
	}
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存数据库失败: %v", err)
	}
	defer db.Close()

	// 执行迁移
	if err := RunMigrations(db); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}

	// 验证 schema_migrations 表中有记录
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatalf("查询迁移记录失败: %v", err)
	}
	if count == 0 {
		t.Error("迁移执行后 schema_migrations 应有记录")
	}

	// 验证最新迁移版本
	var version int
	if err := db.QueryRow("SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1").Scan(&version); err != nil {
		t.Fatalf("查询迁移版本失败: %v", err)
	}
	wantVersion := migrations[len(migrations)-1].Version
	if version != wantVersion {
		t.Errorf("迁移版本期望 %d，实际 %d", wantVersion, version)
	}
}

// TestRunMigrations_Idempotent 测试迁移幂等性（重复执行不应报错）
func TestRunMigrations_Idempotent(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("加载迁移失败: %v", err)
	}
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存数据库失败: %v", err)
	}
	defer db.Close()

	// 执行两次
	if err := RunMigrations(db); err != nil {
		t.Fatalf("第一次执行迁移失败: %v", err)
	}
	if err := RunMigrations(db); err != nil {
		t.Fatalf("第二次执行迁移（幂等）失败: %v", err)
	}

	// 验证只有一条迁移记录
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatalf("查询迁移记录失败: %v", err)
	}
	if count != len(migrations) {
		t.Errorf("幂等迁移后应有 %d 条记录，实际 %d", len(migrations), count)
	}
}

func TestGeoUnmatchedResponseMigrationPreservesLegacyActions(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	database, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, migration := range migrations {
		if migration.Version > 7 {
			break
		}
		if _, err := database.Exec(migration.SQL); err != nil {
			t.Fatalf("apply migration %d: %v", migration.Version, err)
		}
		if _, err := database.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, migration.Version); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct{ id, action string }{
		{"geo_allow", "allow"}, {"geo_403", "deny_403"}, {"geo_444", "deny_444"},
	} {
		if _, err := database.Exec(`INSERT INTO sites
			(id, primary_domain, domains_json, status, root_path, access_log_path, error_log_path,
			config_path, enabled_path, rewrite_path)
			VALUES (?, ?, '[]', 'disabled', '/tmp', '/tmp/access.log', '/tmp/error.log',
			?, ?, ?)`, item.id, item.id+".example.com", "/tmp/"+item.id+".conf",
			"/tmp/"+item.id+".enabled", "/tmp/"+item.id+".rewrite"); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(`INSERT INTO site_geo_settings (site_id, default_action) VALUES (?, ?)`, item.id, item.action); err != nil {
			t.Fatal(err)
		}
	}
	if err := RunMigrations(database); err != nil {
		t.Fatal(err)
	}
	wants := map[string]struct {
		action string
		status int
	}{
		"geo_allow": {"allow", 403},
		"geo_403":   {"respond", 403},
		"geo_444":   {"respond", 444},
	}
	for id, want := range wants {
		var action, responseType, body string
		var status int
		if err := database.QueryRow(`SELECT default_action, default_status_code, default_response_type,
			default_response_body FROM site_geo_settings WHERE site_id=?`, id).
			Scan(&action, &status, &responseType, &body); err != nil {
			t.Fatal(err)
		}
		if action != want.action || status != want.status || responseType != "text" || body != "" {
			t.Fatalf("unexpected migrated row %s: %q %d %q %q", id, action, status, responseType, body)
		}
	}
}

// TestMigrationCreatesAllTables 验证迁移创建了所有预期的表
func TestMigrationCreatesAllTables(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存数据库失败: %v", err)
	}
	defer db.Close()

	if err := RunMigrations(db); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}

	expectedTables := []string{
		"schema_migrations",
		"settings",
		"admin_account",
		"sessions",
		"sites",
		"site_proxy",
		"site_ssl",
		"site_rewrite",
		"operations",
		"backups",
		"site_backups",
		"site_backup_schedules",
		"scheduled_tasks",
		"scheduled_task_runs",
		"certificates",
		"access_analysis_settings",
		"access_analysis_jobs",
		"access_analysis_daily",
		"access_analysis_hourly",
		"access_analysis_paths",
		"access_analysis_ips",
		"access_analysis_entries",
		"access_analysis_anomalies",
		"site_hotlink_rules",
		"auth_accounts",
		"site_auth_rule_accounts",
		"site_proxy_auth_accounts",
		"rewrite_templates",
		"nginx_upstreams",
		"nginx_upstream_servers",
		"nginx_upstream_applied_state",
	}

	for _, table := range expectedTables {
		var name string
		err := db.QueryRow(
			"SELECT name FROM sqlite_master WHERE type='table' AND name=?",
			table,
		).Scan(&name)
		if err == sql.ErrNoRows {
			t.Errorf("表 %s 未创建", table)
		} else if err != nil {
			t.Fatalf("查询表 %s 失败: %v", table, err)
		}
	}
}

// TestMigrationCreatesIndexes 验证迁移创建了所有预期的索引
func TestMigrationCreatesIndexes(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存数据库失败: %v", err)
	}
	defer db.Close()

	if err := RunMigrations(db); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}

	expectedIndexes := []string{
		"idx_sessions_expires_at",
		"idx_sites_status",
		"idx_sites_primary_domain",
		"idx_site_ssl_enabled",
		"idx_operations_created_at",
		"idx_operations_target",
		"idx_backups_operation_id",
		"idx_site_hotlink_rules_site_id",
		"idx_site_backups_site_id_created",
		"idx_site_backup_schedules_enabled",
		"idx_scheduled_tasks_enabled_next",
		"idx_scheduled_task_runs_task_created",
		"idx_login_audit_retention",
		"idx_scheduled_task_runs_terminal_finished",
		"idx_scheduled_task_runs_terminal_task_created",
		"idx_rewrite_templates_enabled_sort",
		"idx_nginx_upstream_servers_order",
		"idx_site_proxy_upstream_id",
	}

	for _, idx := range expectedIndexes {
		var name string
		err := db.QueryRow(
			"SELECT name FROM sqlite_master WHERE type='index' AND name=?",
			idx,
		).Scan(&name)
		if err == sql.ErrNoRows {
			t.Errorf("索引 %s 未创建", idx)
		} else if err != nil {
			t.Fatalf("查询索引 %s 失败: %v", idx, err)
		}
	}
}

func TestProxyUpstreamMigrationPreservesOldRowsAndRestrictsDelete(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	database, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, migration := range migrations {
		if migration.Version >= 6 {
			break
		}
		if _, err := database.Exec(migration.SQL); err != nil {
			t.Fatalf("apply migration %d: %v", migration.Version, err)
		}
	}
	if _, err := database.Exec(`INSERT INTO sites
		(id, primary_domain, domains_json, status, root_path, access_log_path, error_log_path,
		 config_path, enabled_path, rewrite_path)
		VALUES ('site_old', 'old.example.com', '["old.example.com"]', 'enabled', '/www/old',
		'/logs/old.access.log', '/logs/old.error.log', '/nginx/old.conf', '/nginx/enabled/old.conf', '/nginx/rewrite/old.conf')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO site_proxy (id, site_id, name, upstream_url)
		VALUES ('proxy_old', 'site_old', 'old', 'https://old.example.com:8443')`); err != nil {
		t.Fatal(err)
	}
	var migration6 Migration
	for _, migration := range migrations {
		if migration.Version == 6 {
			migration6 = migration
		}
	}
	if migration6.SQL == "" {
		t.Fatal("migration 6 not found")
	}
	if _, err := database.Exec(migration6.SQL); err != nil {
		t.Fatal(err)
	}
	var upstreamID sql.NullString
	var url, scheme, serverName, ca string
	var verify, depth int
	if err := database.QueryRow(`SELECT upstream_id, upstream_url, upstream_scheme,
		proxy_ssl_server_name, proxy_ssl_verify, proxy_ssl_trusted_certificate, proxy_ssl_verify_depth
		FROM site_proxy WHERE id = 'proxy_old'`).Scan(&upstreamID, &url, &scheme, &serverName, &verify, &ca, &depth); err != nil {
		t.Fatal(err)
	}
	if upstreamID.Valid || url != "https://old.example.com:8443" || scheme != "http" || serverName != "" || verify != 0 || ca != "" || depth != 0 {
		t.Fatalf("old row changed: id=%v url=%q scheme=%q sni=%q verify=%d ca=%q depth=%d", upstreamID, url, scheme, serverName, verify, ca, depth)
	}
	if _, err := database.Exec(`INSERT INTO nginx_upstreams (id, name, algorithm) VALUES ('up_ref', 'managed_backend', 'round_robin')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE site_proxy SET upstream_id='up_ref', upstream_scheme='https',
		proxy_ssl_server_name='backend.example.com', proxy_ssl_verify=1,
		proxy_ssl_trusted_certificate='/etc/ssl/certs/ca.pem', proxy_ssl_verify_depth=3
		WHERE id='proxy_old'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`DELETE FROM nginx_upstreams WHERE id='up_ref'`); err == nil {
		t.Fatal("referenced upstream delete should be restricted")
	}
	invalidUpdates := []string{
		`UPDATE site_proxy SET upstream_scheme='ftp' WHERE id='proxy_old'`,
		`UPDATE site_proxy SET proxy_ssl_verify=2 WHERE id='proxy_old'`,
		`UPDATE site_proxy SET proxy_ssl_verify_depth=101 WHERE id='proxy_old'`,
	}
	for _, statement := range invalidUpdates {
		if _, err := database.Exec(statement); err == nil {
			t.Fatalf("expected CHECK failure for %s", statement)
		}
	}
}

func TestProxyUpstreamMigrationV5ToV6SurvivesDiskReopen(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "panel.db")
	database, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.Version >= 6 {
			break
		}
		if _, err := database.Exec(migration.SQL); err != nil {
			database.Close()
			t.Fatalf("apply migration %d: %v", migration.Version, err)
		}
		if _, err := database.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, migration.Version); err != nil {
			database.Close()
			t.Fatal(err)
		}
	}
	if _, err := database.Exec(`INSERT INTO sites
		(id, primary_domain, domains_json, status, root_path, access_log_path, error_log_path, config_path, enabled_path, rewrite_path)
		VALUES ('site_disk', 'disk.example.com', '["disk.example.com"]', 'enabled', '/www/disk', '/logs/disk.access', '/logs/disk.error', '/nginx/disk.conf', '/nginx/enabled/disk.conf', '/nginx/rewrite/disk.conf')`); err != nil {
		database.Close()
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO site_proxy (id, site_id, name, upstream_url)
		VALUES ('proxy_disk', 'site_disk', 'disk', 'https://service_api:8443')`); err != nil {
		database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunMigrations(database); err != nil {
		database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var version int
	var upstreamID sql.NullString
	var url, scheme string
	if err := database.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT upstream_id, upstream_url, upstream_scheme FROM site_proxy WHERE id='proxy_disk'`).Scan(&upstreamID, &url, &scheme); err != nil {
		t.Fatal(err)
	}
	latestVersion := migrations[len(migrations)-1].Version
	if version != latestVersion || upstreamID.Valid || url != "https://service_api:8443" || scheme != "http" {
		t.Fatalf("reopened migration state: version=%d id=%v url=%q scheme=%q", version, upstreamID, url, scheme)
	}
}

func TestMigrationAddsScheduledRunClaimColumns(t *testing.T) {
	database, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := RunMigrations(database); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Query(`PRAGMA table_info(scheduled_task_runs)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			t.Fatal(err)
		}
		found[name] = true
	}
	if !found["task_version"] || !found["runner_id"] {
		t.Fatalf("scheduled run claim columns missing: %v", found)
	}
}

// TestDSNFromPath 测试 DSN 生成
func TestDSNFromPath(t *testing.T) {
	dsn := DSNFromPath("/opt/nxpanel/data/panel.db", 5000)
	if dsn == "" {
		t.Error("DSNFromPath 不应返回空字符串")
	}
	if dsn[:5] != "file:" {
		t.Errorf("DSN 应以 file: 开头，实际: %s", dsn)
	}
	if !strings.Contains(dsn, "_txlock=immediate") {
		t.Errorf("DSN 应包含 _txlock=immediate，实际: %s", dsn)
	}
	if !strings.Contains(dsn, "temp_store") {
		t.Errorf("DSN 应包含 temp_store PRAGMA，实际: %s", dsn)
	}
}

func TestOpenFileAppliesPragmasToAllPooledConnectionsAndSerializesImmediateTx(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pool#1?test.db")
	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("打开文件数据库失败: %v", err)
	}
	defer database.Close()

	if err := RunMigrations(database); err != nil {
		t.Fatalf("运行迁移失败: %v", err)
	}

	// 同时持有多个连接，验证连接池中每条连接都生效了外键、busy_timeout、WAL 与 MEMORY temp_store。
	conns := make([]*sql.Conn, 0, 3)
	for i := 0; i < 3; i++ {
		c, err := database.Conn(context.Background())
		if err != nil {
			t.Fatalf("获取第 %d 条连接失败: %v", i, err)
		}
		conns = append(conns, c)
	}
	for i, c := range conns {
		var fk, busy, tempStore int
		var journal string
		if err := c.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatalf("conn[%d] foreign_keys: %v", i, err)
		}
		if err := c.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&busy); err != nil {
			t.Fatalf("conn[%d] busy_timeout: %v", i, err)
		}
		if err := c.QueryRowContext(context.Background(), "PRAGMA temp_store").Scan(&tempStore); err != nil {
			t.Fatalf("conn[%d] temp_store: %v", i, err)
		}
		if err := c.QueryRowContext(context.Background(), "PRAGMA journal_mode").Scan(&journal); err != nil {
			t.Fatalf("conn[%d] journal_mode: %v", i, err)
		}
		if fk != 1 || busy != defaultBusyTimeoutMS || tempStore != 2 || strings.ToLower(journal) != "wal" {
			t.Errorf("conn[%d] pragma 异常: fk=%d busy=%d temp_store=%d journal=%s", i, fk, busy, tempStore, journal)
		}
		_ = c.Close()
	}

	// 并发执行先读后写事务，验证 _txlock=immediate 不会触发锁升级 SQLITE_BUSY。
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				tx, err := database.BeginTx(context.Background(), nil)
				if err != nil {
					errs <- err
					return
				}
				var n int
				if err := tx.QueryRow("SELECT COUNT(*) FROM settings").Scan(&n); err != nil {
					_ = tx.Rollback()
					errs <- err
					return
				}
				if _, err := tx.Exec("INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
					"k", string(rune('a'+idx))); err != nil {
					_ = tx.Rollback()
					errs <- err
					return
				}
				if err := tx.Commit(); err != nil {
					errs <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发先读后写事务失败（疑似未生效 _txlock=immediate）: %v", err)
	}
}
