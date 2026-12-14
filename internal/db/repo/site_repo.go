package repo

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type SiteRepo struct {
	db *sql.DB
}

func NewSiteRepo(db *sql.DB) *SiteRepo {
	return &SiteRepo{db: db}
}

const siteColumns = `SELECT id, primary_domain, domains_json, bindings_json, status,
			http_port, https_port, root_path, index_files,
			access_log_enabled, access_log_path, error_log_path,
			config_path, enabled_path, rewrite_path, access_limit_path,
			hotlink_path, autoindex_enabled, autoindex_exact_size, autoindex_localtime, autoindex_format, error_page_404, error_page_403,
			marker_version, last_sync_warning,
			created_at, updated_at, maintenance_enabled, EXISTS(SELECT 1 FROM site_maintenance WHERE site_id=sites.id AND apply_status='pending')`
const siteSelect = siteColumns + " FROM sites"

func scanSite(row scanner) (*Site, error) { return scanSiteFields(row) }
func scanSiteFields(row scanner, extra ...any) (*Site, error) {
	s := &Site{}
	var accessLogInt, autoindexInt, autoindexExactSizeInt, autoindexLocaltimeInt int
	var bindingsJSON, accessLimitPath, hotlinkPath sql.NullString

	fields := []any{
		&s.ID, &s.PrimaryDomain, &s.DomainsJSON, &bindingsJSON, &s.Status,
		&s.HTTPPort, &s.HTTPSPort, &s.RootPath, &s.IndexFiles,
		&accessLogInt, &s.AccessLogPath, &s.ErrorLogPath,
		&s.ConfigPath, &s.EnabledPath, &s.RewritePath, &accessLimitPath,
		&hotlinkPath, &autoindexInt, &autoindexExactSizeInt, &autoindexLocaltimeInt, &s.AutoindexFormat, &s.ErrorPage404, &s.ErrorPage403,
		&s.MarkerVersion, &s.LastSyncWarning,
		&s.CreatedAt, &s.UpdatedAt, &s.MaintenanceEnabled, &s.MaintenancePending,
	}
	err := scanFields(row, append(fields, extra...)...)
	if err != nil {
		return nil, err
	}

	s.AccessLogEnabled = accessLogInt == 1
	s.AutoindexEnabled = autoindexInt == 1
	s.AutoindexExactSize = autoindexExactSizeInt == 1
	s.AutoindexLocaltime = autoindexLocaltimeInt == 1
	s.AutoindexFormat = defaultAutoindexFormat(s.AutoindexFormat)
	s.BindingsJSON = bindingsJSON.String
	s.AccessLimitPath = accessLimitPath.String
	s.HotlinkPath = hotlinkPath.String
	return s, nil
}

func (r *SiteRepo) Create(s *Site) error {
	now := time.Now().UTC().Format(time.RFC3339)
	accessLogInt := boolToInt(s.AccessLogEnabled)
	autoindexInt := boolToInt(s.AutoindexEnabled)
	autoindexExactSizeInt := boolToInt(s.AutoindexExactSize)
	autoindexLocaltimeInt := boolToInt(s.AutoindexLocaltime)
	autoindexFormat := defaultAutoindexFormat(s.AutoindexFormat)
	_, err := r.db.Exec(
		`INSERT INTO sites (
			id, primary_domain, domains_json, bindings_json, status,
			http_port, https_port, root_path, index_files,
			access_log_enabled, access_log_path, error_log_path,
			config_path, enabled_path, rewrite_path, access_limit_path,
			hotlink_path, autoindex_enabled, autoindex_exact_size, autoindex_localtime, autoindex_format, error_page_404, error_page_403,
			marker_version, last_sync_warning,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, s.PrimaryDomain, s.DomainsJSON, nilIfEmpty(s.BindingsJSON),
		s.Status,
		s.HTTPPort, s.HTTPSPort, s.RootPath, s.IndexFiles,
		accessLogInt, s.AccessLogPath, s.ErrorLogPath,
		s.ConfigPath, s.EnabledPath, s.RewritePath, nilIfEmpty(s.AccessLimitPath),
		s.HotlinkPath, autoindexInt, autoindexExactSizeInt, autoindexLocaltimeInt, autoindexFormat, s.ErrorPage404, s.ErrorPage403,
		s.MarkerVersion, s.LastSyncWarning,
		now, now,
	)
	if err != nil {
		return fmt.Errorf("创建站点失败 primary_domain=%s: %w", s.PrimaryDomain, err)
	}
	return nil
}

func (r *SiteRepo) RootPath(ctx context.Context, id string) (string, error) {
	var path string
	err := r.db.QueryRowContext(ctx, "SELECT root_path FROM sites WHERE id = ?", id).Scan(&path)
	return path, err
}

func (r *SiteRepo) GetByID(id string) (*Site, error) {
	return r.GetByIDContext(context.Background(), id)
}

func (r *SiteRepo) GetByIDContext(ctx context.Context, id string) (*Site, error) {
	s, err := scanSite(r.db.QueryRowContext(ctx, siteSelect+` WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询站点失败 id=%s: %w", id, err)
	}
	return s, nil
}

func (r *SiteRepo) GetByPrimaryDomain(domain string) (*Site, error) {
	s, err := scanSite(r.db.QueryRow(siteSelect+` WHERE primary_domain = ?`, domain))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询站点失败 domain=%s: %w", domain, err)
	}
	return s, nil
}

func (r *SiteRepo) List(page, pageSize int, keyword, status string) ([]*Site, int, error) {
	where := "WHERE 1=1"
	args := []any{}

	if keyword != "" {
		where += " AND primary_domain LIKE ?"
		args = append(args, "%"+keyword+"%")
	}
	if status != "" {
		where += " AND status = ?"
		args = append(args, status)
	}

	return queryPage(r.db, "站点", "SELECT COUNT(*) FROM sites "+where,
		siteSelect+" "+where+" ORDER BY created_at DESC", args, page, pageSize, scanSite)
}

func (r *SiteRepo) Update(s *Site) error {
	now := time.Now().UTC().Format(time.RFC3339)
	accessLogInt := boolToInt(s.AccessLogEnabled)
	autoindexInt := boolToInt(s.AutoindexEnabled)
	autoindexExactSizeInt := boolToInt(s.AutoindexExactSize)
	autoindexLocaltimeInt := boolToInt(s.AutoindexLocaltime)
	autoindexFormat := defaultAutoindexFormat(s.AutoindexFormat)
	_, err := r.db.Exec(
		`UPDATE sites SET
			primary_domain = ?, domains_json = ?, bindings_json = ?,
			status = ?,
			http_port = ?, https_port = ?, root_path = ?, index_files = ?,
			access_log_enabled = ?, access_log_path = ?, error_log_path = ?,
			access_limit_path = ?, hotlink_path = ?, autoindex_enabled = ?, autoindex_exact_size = ?, autoindex_localtime = ?, autoindex_format = ?,
			error_page_404 = ?, error_page_403 = ?,
			marker_version = ?, last_sync_warning = ?,
			updated_at = ?
		WHERE id = ?`,
		s.PrimaryDomain, s.DomainsJSON, nilIfEmpty(s.BindingsJSON),
		s.Status,
		s.HTTPPort, s.HTTPSPort, s.RootPath, s.IndexFiles,
		accessLogInt, s.AccessLogPath, s.ErrorLogPath,
		nilIfEmpty(s.AccessLimitPath), s.HotlinkPath, autoindexInt, autoindexExactSizeInt, autoindexLocaltimeInt, autoindexFormat,
		s.ErrorPage404, s.ErrorPage403,
		s.MarkerVersion, s.LastSyncWarning,
		now, s.ID,
	)
	if err != nil {
		return fmt.Errorf("更新站点失败 id=%s: %w", s.ID, err)
	}
	return nil
}

func defaultAutoindexFormat(value string) string {
	if value == "" {
		return "html"
	}
	return value
}

func (r *SiteRepo) UpdateStatus(id, status string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.Exec(
		"UPDATE sites SET status = ?, updated_at = ? WHERE id = ?",
		status, now, id,
	)
	if err != nil {
		return fmt.Errorf("更新站点状态失败 id=%s: %w", id, err)
	}
	return nil
}

func (r *SiteRepo) Delete(id string) error {
	_, err := r.db.Exec("DELETE FROM sites WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("删除站点失败 id=%s: %w", id, err)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (r *SiteRepo) Exists(id string) (bool, error) {
	var exists bool
	err := r.db.QueryRow("SELECT EXISTS(SELECT 1 FROM sites WHERE id=?)", id).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("查询站点失败 id=%s: %w", id, err)
	}
	return exists, nil
}

// 详情保持原 GetBySiteID 的首条反代语义，不能替换为“任意反代已启用”。
func (r *SiteRepo) Detail(ctx context.Context, id string) (*Site, bool, bool, error) {
	var proxy, ssl int
	site, err := scanSiteFields(r.db.QueryRowContext(ctx, siteColumns+`,
 COALESCE((SELECT enabled FROM site_proxy WHERE site_id=sites.id ORDER BY location_path LIMIT 1),0),
 COALESCE((SELECT enabled FROM site_ssl WHERE site_id=sites.id),0)
 FROM sites WHERE id=?`, id), &proxy, &ssl)
	if err == sql.ErrNoRows {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, fmt.Errorf("查询站点失败 id=%s: %w", id, err)
	}
	return site, proxy == 1, ssl == 1, nil
}

// 读取 Agent 文件期间用户可能已经修改站点。只更新仍匹配原配置的日志字段。
func (r *SiteRepo) SyncImportedLogs(ctx context.Context, site *Site, accessLog, errorLog string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE sites SET access_log_path=?,error_log_path=?,updated_at=?
 WHERE id=? AND config_path=? AND enabled_path=config_path AND primary_domain=? AND access_log_path=? AND error_log_path=?`,
		accessLog, errorLog, time.Now().UTC().Format(time.RFC3339), site.ID, site.ConfigPath, site.PrimaryDomain, site.AccessLogPath, site.ErrorLogPath)
	return err
}
