package accessanalysis

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

type Repo struct {
	db                *sql.DB
	afterPersistStage func(string)
}

func NewRepo(db *sql.DB) *Repo { return &Repo{db: db} }

func defaultSettings(siteID string) *Settings {
	return &Settings{SiteID: siteID, ScanTime: "03:00", RetentionDays: 30, LogFormat: "combined", EntriesRetentionDays: 3, MaxEntries: 50000, PathTopN: 1000, IPTopN: 1000}
}

func (r *Repo) GetSettings(ctx context.Context, siteID string) (*Settings, error) {
	settings := defaultSettings(siteID)
	var enabled, includeRotated, normalizeQuery, saveEntries int
	err := r.db.QueryRowContext(ctx, `SELECT site_id, enabled, scan_time, retention_days, include_rotated, log_format, COALESCE(custom_pattern, ''), normalize_query, save_entries, entries_retention_days, max_entries, path_top_n, ip_top_n, created_at, updated_at FROM access_analysis_settings WHERE site_id = ?`, siteID).Scan(&settings.SiteID, &enabled, &settings.ScanTime, &settings.RetentionDays, &includeRotated, &settings.LogFormat, &settings.CustomPattern, &normalizeQuery, &saveEntries, &settings.EntriesRetentionDays, &settings.MaxEntries, &settings.PathTopN, &settings.IPTopN, &settings.CreatedAt, &settings.UpdatedAt)
	if err == sql.ErrNoRows {
		return settings, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询访问分析设置失败: %w", err)
	}
	settings.Enabled, settings.IncludeRotated, settings.NormalizeQuery, settings.SaveEntries = enabled == 1, includeRotated == 1, normalizeQuery == 1, saveEntries == 1
	return settings, nil
}

func (r *Repo) SaveSettings(ctx context.Context, settings *Settings) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(ctx, `INSERT INTO access_analysis_settings (site_id, enabled, scan_time, retention_days, include_rotated, log_format, custom_pattern, normalize_query, save_entries, entries_retention_days, max_entries, path_top_n, ip_top_n, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(site_id) DO UPDATE SET enabled = excluded.enabled, scan_time = excluded.scan_time, retention_days = excluded.retention_days, include_rotated = excluded.include_rotated, log_format = excluded.log_format, custom_pattern = excluded.custom_pattern, normalize_query = excluded.normalize_query, save_entries = excluded.save_entries, entries_retention_days = excluded.entries_retention_days, max_entries = excluded.max_entries, path_top_n = excluded.path_top_n, ip_top_n = excluded.ip_top_n, updated_at = excluded.updated_at`, settings.SiteID, boolToInt(settings.Enabled), settings.ScanTime, settings.RetentionDays, boolToInt(settings.IncludeRotated), settings.LogFormat, nilIfEmpty(settings.CustomPattern), boolToInt(settings.NormalizeQuery), boolToInt(settings.SaveEntries), settings.EntriesRetentionDays, settings.MaxEntries, settings.PathTopN, settings.IPTopN, now, now)
	return err
}

func (r *Repo) GetCursor(ctx context.Context, siteID, logPath string) (Cursor, error) {
	var cursor Cursor
	err := r.db.QueryRowContext(ctx, `SELECT inode, offset, file_size FROM access_analysis_cursors WHERE site_id = ? AND log_path = ?`, siteID, logPath).Scan(&cursor.Inode, &cursor.Offset, &cursor.FileSize)
	if err == sql.ErrNoRows {
		return cursor, nil
	}
	return cursor, err
}

func (r *Repo) ListCursors(ctx context.Context, siteID string) (map[string]Cursor, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT log_path, inode, offset, file_size FROM access_analysis_cursors WHERE site_id = ?`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cursors := make(map[string]Cursor)
	for rows.Next() {
		var logPath string
		var cursor Cursor
		if err := rows.Scan(&logPath, &cursor.Inode, &cursor.Offset, &cursor.FileSize); err != nil {
			return nil, err
		}
		cursors[logPath] = cursor
	}
	return cursors, rows.Err()
}

func (r *Repo) CreateJob(ctx context.Context, job *Job) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO access_analysis_jobs (id, site_id, trigger, range_start, range_end, status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, job.ID, job.SiteID, job.Trigger, job.RangeStart, job.RangeEnd, job.Status, job.CreatedAt)
	return err
}

func (r *Repo) GetRunningJob(ctx context.Context, siteID string) (*Job, error) {
	return scanJob(r.db.QueryRowContext(ctx, `SELECT id, site_id, trigger, range_start, range_end, status, scanned_lines, skipped_lines, duration_ms, COALESCE(error_message, ''), created_at, COALESCE(finished_at, '') FROM access_analysis_jobs WHERE site_id = ? AND status = 'running' ORDER BY created_at DESC LIMIT 1`, siteID))
}

func (r *Repo) RecoverStaleJobs(ctx context.Context, siteID string, cutoff, finishedAt time.Time, protectedSiteIDs []string) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	query := `UPDATE access_analysis_jobs SET status = 'failed', error_message = ?, finished_at = ? WHERE status = 'running' AND created_at < ?`
	args := []any{staleJobError, finishedAt.UTC().Format(time.RFC3339), cutoff.UTC().Format(time.RFC3339)}
	if siteID != "" {
		query += ` AND site_id = ?`
		args = append(args, siteID)
	}
	if len(protectedSiteIDs) > 0 {
		query += ` AND site_id NOT IN (` + strings.TrimSuffix(strings.Repeat("?,", len(protectedSiteIDs)), ",") + `)`
		for _, protected := range protectedSiteIDs {
			args = append(args, protected)
		}
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

func (r *Repo) FinishJobFailed(ctx context.Context, jobID, message string, durationMS int64) error {
	message = truncateUTF8(message, MaxAnomalyReasonBytes)
	_, err := r.db.ExecContext(ctx, `UPDATE access_analysis_jobs SET status = 'failed', error_message = ?, duration_ms = ?, finished_at = ? WHERE id = ? AND status = 'running'`, message, durationMS, time.Now().UTC().Format(time.RFC3339), jobID)
	return err
}

func (r *Repo) SaveScanResult(ctx context.Context, siteID, logPath, jobID string, cursor Cursor, result *AgentScanResponse, settings *Settings, durationMS int64) error {
	if err := validateScanResultBounds(result, settings); err != nil {
		return err
	}
	if err := validateScanResultMetadata(result); err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	if err := saveHourly(ctx, tx, siteID, result.Hourly); err != nil {
		return err
	}
	r.afterStage("hourly")
	if err := saveDaily(ctx, tx, siteID, result.Hourly, result.DailyUniqueIPs); err != nil {
		return err
	}
	r.afterStage("daily")
	if err := savePaths(ctx, tx, siteID, limitPaths(result.Paths, settings.PathTopN)); err != nil {
		return err
	}
	r.afterStage("paths")
	if err := saveIPs(ctx, tx, siteID, limitIPs(result.IPs, settings.IPTopN)); err != nil {
		return err
	}
	r.afterStage("ips")
	if settings.SaveEntries {
		if err := saveEntries(ctx, tx, siteID, result.EntriesSample); err != nil {
			return err
		}
	}
	if err := cleanupEntriesLimit(ctx, tx, siteID, settings.MaxEntries); err != nil {
		return err
	}
	if err := saveAnomalies(ctx, tx, siteID, result.Anomalies); err != nil {
		return err
	}
	r.afterStage("anomalies")
	updated, err := tx.ExecContext(ctx, `UPDATE access_analysis_jobs SET status = 'success', scanned_lines = ?, skipped_lines = ?, duration_ms = ?, error_message = NULL, finished_at = ? WHERE id = ? AND status = 'running'`, result.ScannedLines, result.SkippedLines, durationMS, now, jobID)
	if err != nil {
		return err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return err
		}
		return fmt.Errorf("访问分析任务 %s 不再处于 running 状态", jobID)
	}
	// Cursor advancement is deliberately the final statement in the atomic scan commit.
	cursorStmt, err := tx.PrepareContext(ctx, `INSERT INTO access_analysis_cursors (site_id, log_path, inode, offset, file_size, last_scan_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(site_id, log_path) DO UPDATE SET inode = excluded.inode, offset = excluded.offset, file_size = excluded.file_size, last_scan_at = excluded.last_scan_at, updated_at = excluded.updated_at`)
	if err != nil {
		return err
	}
	defer cursorStmt.Close()
	if _, err := cursorStmt.ExecContext(ctx, siteID, logPath, cursor.Inode, cursor.Offset, cursor.FileSize, now, now); err != nil {
		return err
	}
	for rotPath, rotCursor := range result.RotatedCursors {
		if rotPath == "" || rotPath == logPath {
			continue
		}
		if _, err := cursorStmt.ExecContext(ctx, siteID, rotPath, rotCursor.Inode, rotCursor.Offset, rotCursor.FileSize, now, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *Repo) afterStage(stage string) {
	if r.afterPersistStage != nil {
		r.afterPersistStage(stage)
	}
}

func (r *Repo) Summary(ctx context.Context, siteID, today string) (*Summary, error) {
	s := &Summary{}
	if err := r.db.QueryRowContext(ctx, `SELECT requests, unique_ips, status_4xx, status_5xx, bytes FROM access_analysis_daily WHERE site_id = ? AND date = ?`, siteID, today).Scan(&s.TodayRequests, &s.UniqueIPs, &s.Status4xx, &s.Status5xx, &s.Bytes); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("查询访问分析当日汇总失败: %w", err)
	}
	if err := r.db.QueryRowContext(ctx, `SELECT path FROM access_analysis_paths WHERE site_id = ? AND date = ? ORDER BY requests DESC LIMIT 1`, siteID, today).Scan(&s.TopPath); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("查询访问分析热门路径失败: %w", err)
	}
	if err := r.db.QueryRowContext(ctx, `SELECT COALESCE(finished_at, ''), status, COALESCE(error_message, '') FROM access_analysis_jobs WHERE site_id = ? ORDER BY created_at DESC LIMIT 1`, siteID).Scan(&s.LastScanAt, &s.LastJobStatus, &s.LastError); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("查询访问分析最近任务失败: %w", err)
	}
	return s, nil
}

func (r *Repo) Hourly(ctx context.Context, siteID, from, to string) ([]HourlyPoint, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT hour, requests, unique_ips, status_4xx, status_5xx, bytes FROM access_analysis_hourly WHERE site_id = ? AND hour >= ? AND hour < ? ORDER BY hour ASC`, siteID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []HourlyPoint
	for rows.Next() {
		var item HourlyPoint
		if err := rows.Scan(&item.Hour, &item.Requests, &item.UniqueIPs, &item.Status4xx, &item.Status5xx, &item.Bytes); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *Repo) Paths(ctx context.Context, siteID string, q Query) (*Page[PathStat], error) {
	where, args := dateWhere(siteID, q)
	total, err := r.count(ctx, "access_analysis_paths", where, args)
	if err != nil {
		return nil, err
	}
	args = append(args, q.PageSize, offset(q))
	rows, err := r.db.QueryContext(ctx, `SELECT date, path, requests, unique_ips, status_2xx, status_3xx, status_4xx, status_5xx, bytes, last_seen_at FROM access_analysis_paths `+where+` ORDER BY `+sortSQL(q.Sort, map[string]string{"requests": "requests", "bytes": "bytes", "last_seen_at": "last_seen_at"}, "requests")+` DESC, date ASC, path ASC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PathStat{}
	for rows.Next() {
		var item PathStat
		if err := rows.Scan(&item.Date, &item.Path, &item.Requests, &item.UniqueIPs, &item.Status2xx, &item.Status3xx, &item.Status4xx, &item.Status5xx, &item.Bytes, &item.LastSeenAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return &Page[PathStat]{Items: items, Page: q.Page, PageSize: q.PageSize, Total: total}, rows.Err()
}

func (r *Repo) IPs(ctx context.Context, siteID string, q Query) (*Page[IPStat], error) {
	where, args := dateWhere(siteID, q)
	total, err := r.count(ctx, "access_analysis_ips", where, args)
	if err != nil {
		return nil, err
	}
	args = append(args, q.PageSize, offset(q))
	rows, err := r.db.QueryContext(ctx, `SELECT date, ip, requests, unique_paths, error_requests, bytes, first_seen_at, last_seen_at, COALESCE(sample_user_agent, '') FROM access_analysis_ips `+where+` ORDER BY `+sortSQL(q.Sort, map[string]string{"requests": "requests", "bytes": "bytes", "error_requests": "error_requests", "last_seen_at": "last_seen_at"}, "requests")+` DESC, date ASC, ip ASC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []IPStat{}
	for rows.Next() {
		var item IPStat
		if err := rows.Scan(&item.Date, &item.IP, &item.Requests, &item.UniquePaths, &item.ErrorRequests, &item.Bytes, &item.FirstSeenAt, &item.LastSeenAt, &item.SampleUserAgent); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return &Page[IPStat]{Items: items, Page: q.Page, PageSize: q.PageSize, Total: total}, rows.Err()
}

func (r *Repo) Entries(ctx context.Context, siteID string, q Query) (*Page[Entry], error) {
	where, args := entryWhere(siteID, q)
	total, err := r.count(ctx, "access_analysis_entries", where, args)
	if err != nil {
		return nil, err
	}
	args = append(args, q.PageSize, offset(q))
	rows, err := r.db.QueryContext(ctx, `SELECT id, ts, ip, COALESCE(method, ''), path, COALESCE(raw_path, ''), status, bytes, COALESCE(referer, ''), COALESCE(user_agent, ''), is_anomaly, COALESCE(anomaly_reason, '') FROM access_analysis_entries `+where+` ORDER BY `+sortSQL(q.Sort, map[string]string{"ts": "ts", "status": "status", "bytes": "bytes"}, "ts")+` DESC, id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Entry{}
	for rows.Next() {
		var item Entry
		var isAnomaly int
		if err := rows.Scan(&item.ID, &item.TS, &item.IP, &item.Method, &item.Path, &item.RawPath, &item.Status, &item.Bytes, &item.Referer, &item.UserAgent, &isAnomaly, &item.AnomalyReason); err != nil {
			return nil, err
		}
		item.IsAnomaly = isAnomaly == 1
		items = append(items, item)
	}
	return &Page[Entry]{Items: items, Page: q.Page, PageSize: q.PageSize, Total: total}, rows.Err()
}

// StreamPaths 使用单游标顺序流式读取路径聚合，避免导出场景重复 COUNT(*) 与二次方 OFFSET 扫描。
func (r *Repo) StreamPaths(ctx context.Context, siteID string, q Query, limit int, fn func(PathStat) error) error {
	where, args := dateWhere(siteID, q)
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, `SELECT date, path, requests, unique_ips, status_2xx, status_3xx, status_4xx, status_5xx, bytes, last_seen_at FROM access_analysis_paths `+where+` ORDER BY `+sortSQL(q.Sort, map[string]string{"requests": "requests", "bytes": "bytes", "last_seen_at": "last_seen_at"}, "requests")+` DESC, date ASC, path ASC LIMIT ?`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var item PathStat
		if err := rows.Scan(&item.Date, &item.Path, &item.Requests, &item.UniqueIPs, &item.Status2xx, &item.Status3xx, &item.Status4xx, &item.Status5xx, &item.Bytes, &item.LastSeenAt); err != nil {
			return err
		}
		if err := fn(item); err != nil {
			return err
		}
	}
	return rows.Err()
}

// StreamIPs 使用单游标顺序流式读取 IP 聚合。
func (r *Repo) StreamIPs(ctx context.Context, siteID string, q Query, limit int, fn func(IPStat) error) error {
	where, args := dateWhere(siteID, q)
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, `SELECT date, ip, requests, unique_paths, error_requests, bytes, first_seen_at, last_seen_at, COALESCE(sample_user_agent, '') FROM access_analysis_ips `+where+` ORDER BY `+sortSQL(q.Sort, map[string]string{"requests": "requests", "bytes": "bytes", "error_requests": "error_requests", "last_seen_at": "last_seen_at"}, "requests")+` DESC, date ASC, ip ASC LIMIT ?`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var item IPStat
		if err := rows.Scan(&item.Date, &item.IP, &item.Requests, &item.UniquePaths, &item.ErrorRequests, &item.Bytes, &item.FirstSeenAt, &item.LastSeenAt, &item.SampleUserAgent); err != nil {
			return err
		}
		if err := fn(item); err != nil {
			return err
		}
	}
	return rows.Err()
}

// StreamEntries 使用单游标顺序流式读取访问明细。
func (r *Repo) StreamEntries(ctx context.Context, siteID string, q Query, limit int, fn func(Entry) error) error {
	where, args := entryWhere(siteID, q)
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, `SELECT id, ts, ip, COALESCE(method, ''), path, COALESCE(raw_path, ''), status, bytes, COALESCE(referer, ''), COALESCE(user_agent, ''), is_anomaly, COALESCE(anomaly_reason, '') FROM access_analysis_entries `+where+` ORDER BY `+sortSQL(q.Sort, map[string]string{"ts": "ts", "status": "status", "bytes": "bytes"}, "ts")+` DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var item Entry
		var isAnomaly int
		if err := rows.Scan(&item.ID, &item.TS, &item.IP, &item.Method, &item.Path, &item.RawPath, &item.Status, &item.Bytes, &item.Referer, &item.UserAgent, &isAnomaly, &item.AnomalyReason); err != nil {
			return err
		}
		item.IsAnomaly = isAnomaly == 1
		if err := fn(item); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (r *Repo) Anomalies(ctx context.Context, siteID string, q Query) ([]Anomaly, error) {
	where, args := dateWhere(siteID, q)
	rows, err := r.db.QueryContext(ctx, `SELECT id, date, kind, target, requests, severity, reason, first_seen_at, last_seen_at FROM access_analysis_anomalies `+where+` ORDER BY requests DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Anomaly{}
	for rows.Next() {
		var item Anomaly
		if err := rows.Scan(&item.ID, &item.Date, &item.Kind, &item.Target, &item.Requests, &item.Severity, &item.Reason, &item.FirstSeenAt, &item.LastSeenAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *Repo) Jobs(ctx context.Context, siteID string, page, pageSize int) (*Page[Job], error) {
	q := Query{Page: page, PageSize: pageSize}
	total, err := r.count(ctx, "access_analysis_jobs", "WHERE site_id = ?", []any{siteID})
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id, site_id, trigger, range_start, range_end, status, scanned_lines, skipped_lines, duration_ms, COALESCE(error_message, ''), created_at, COALESCE(finished_at, '') FROM access_analysis_jobs WHERE site_id = ? ORDER BY created_at DESC LIMIT ? OFFSET ?`, siteID, q.PageSize, offset(q))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *job)
	}
	return &Page[Job]{Items: items, Page: page, PageSize: pageSize, Total: total}, rows.Err()
}

func (r *Repo) EnabledSettings(ctx context.Context) ([]Settings, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT site_id, enabled, scan_time, retention_days, include_rotated, log_format, COALESCE(custom_pattern, ''), normalize_query, save_entries, entries_retention_days, max_entries, path_top_n, ip_top_n, created_at, updated_at FROM access_analysis_settings WHERE enabled = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Settings{}
	for rows.Next() {
		item := *defaultSettings("")
		var enabled, includeRotated, normalizeQuery, saveEntries int
		if err := rows.Scan(&item.SiteID, &enabled, &item.ScanTime, &item.RetentionDays, &includeRotated, &item.LogFormat, &item.CustomPattern, &normalizeQuery, &saveEntries, &item.EntriesRetentionDays, &item.MaxEntries, &item.PathTopN, &item.IPTopN, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		item.Enabled, item.IncludeRotated, item.NormalizeQuery, item.SaveEntries = enabled == 1, includeRotated == 1, normalizeQuery == 1, saveEntries == 1
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *Repo) CleanupSite(ctx context.Context, siteID string, settings *Settings) error {
	retentionDays := settings.RetentionDays
	cutoffDate := time.Now().UTC().AddDate(0, 0, -retentionDays).Format("2006-01-02")
	for _, stmt := range []string{`DELETE FROM access_analysis_daily WHERE site_id = ? AND date < ?`, `DELETE FROM access_analysis_paths WHERE site_id = ? AND date < ?`, `DELETE FROM access_analysis_ips WHERE site_id = ? AND date < ?`, `DELETE FROM access_analysis_anomalies WHERE site_id = ? AND date < ?`} {
		if _, err := r.db.ExecContext(ctx, stmt, siteID, cutoffDate); err != nil {
			return err
		}
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM access_analysis_hourly WHERE site_id = ? AND hour < ?`, siteID, cutoffDate+"T00:00:00Z"); err != nil {
		return err
	}
	entriesCutoffTS := time.Now().UTC().AddDate(0, 0, -settings.EntriesRetentionDays).Format(time.RFC3339)
	if _, err := r.db.ExecContext(ctx, `DELETE FROM access_analysis_entries WHERE site_id = ? AND ts < ?`, siteID, entriesCutoffTS); err != nil {
		return err
	}
	return cleanupEntriesLimit(ctx, r.db, siteID, settings.MaxEntries)
}

func cleanupEntriesLimit(ctx context.Context, tx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, siteID string, maxEntries int) error {
	if maxEntries <= 0 {
		_, err := tx.ExecContext(ctx, `DELETE FROM access_analysis_entries WHERE site_id = ?`, siteID)
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM access_analysis_entries WHERE site_id = ? AND id NOT IN (SELECT id FROM access_analysis_entries WHERE site_id = ? ORDER BY ts DESC, id DESC LIMIT ?)`, siteID, siteID, maxEntries)
	return err
}

func limitPaths(items []PathStat, topN int) []PathStat {
	return dailyTop(items, topN, func(p *PathStat) (string, int64) { return p.Date, p.Requests })
}

func limitIPs(items []IPStat, topN int) []IPStat {
	return dailyTop(items, topN, func(p *IPStat) (string, int64) { return p.Date, p.Requests })
}

// Agent 通常已按请求数降序返回。仅在乱序时复制并稳定排序，保留同频记录的原始次序。
// 每个日期独立计数，不能直接截取整个时间范围的前 N 条。
func dailyTop[T any](items []T, topN int, key func(*T) (string, int64)) []T {
	if topN <= 0 || len(items) == 0 {
		return nil
	}
	less := func(i, j int) bool {
		_, a := key(&items[i])
		_, b := key(&items[j])
		return a > b
	}
	if !sort.SliceIsSorted(items, less) {
		items = slices.Clone(items)
		sort.SliceStable(items, less)
	}
	if len(items) <= topN {
		return items
	}
	counts := map[string]int{}
	limited := make([]T, 0, topN)
	for i := range items {
		date, _ := key(&items[i])
		if counts[date] < topN {
			counts[date]++
			limited = append(limited, items[i])
		}
	}
	return limited
}

func saveHourly(ctx context.Context, tx *sql.Tx, siteID string, items []HourlyPoint) error {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO access_analysis_hourly (site_id, hour, requests, unique_ips, status_4xx, status_5xx, bytes) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(site_id, hour) DO UPDATE SET requests = requests + excluded.requests, unique_ips = MAX(unique_ips, excluded.unique_ips), status_4xx = status_4xx + excluded.status_4xx, status_5xx = status_5xx + excluded.status_5xx, bytes = bytes + excluded.bytes`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, item := range items {
		if _, err := stmt.ExecContext(ctx, siteID, item.Hour, item.Requests, item.UniqueIPs, item.Status4xx, item.Status5xx, item.Bytes); err != nil {
			return err
		}
	}
	return nil
}
func saveDaily(ctx context.Context, tx *sql.Tx, siteID string, items []HourlyPoint, dailyUniqueIPs map[string]int64) error {
	daily := map[string]Summary{}
	for _, item := range items {
		if err := validateHour(item.Hour); err != nil {
			return fmt.Errorf("无效的小时聚合时间 %q: %w", item.Hour, err)
		}
		date := item.Hour[:10]
		s := daily[date]
		s.TodayRequests += item.Requests
		if dailyUniqueIPs == nil {
			// 兼容旧版未返回 daily_unique_ips 的 Agent，取小时最大值作为保守下界而非重复相加。
			if item.UniqueIPs > s.UniqueIPs {
				s.UniqueIPs = item.UniqueIPs
			}
		}
		s.Status4xx += item.Status4xx
		s.Status5xx += item.Status5xx
		s.Bytes += item.Bytes
		daily[date] = s
	}
	for date, uniqueIPs := range dailyUniqueIPs {
		if s, ok := daily[date]; ok {
			s.UniqueIPs = uniqueIPs
			daily[date] = s
		}
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO access_analysis_daily (site_id, date, requests, unique_ips, status_4xx, status_5xx, bytes) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(site_id, date) DO UPDATE SET requests = requests + excluded.requests, unique_ips = MAX(unique_ips, excluded.unique_ips), status_4xx = status_4xx + excluded.status_4xx, status_5xx = status_5xx + excluded.status_5xx, bytes = bytes + excluded.bytes`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for date, item := range daily {
		if _, err := stmt.ExecContext(ctx, siteID, date, item.TodayRequests, item.UniqueIPs, item.Status4xx, item.Status5xx, item.Bytes); err != nil {
			return err
		}
	}
	return nil
}
func savePaths(ctx context.Context, tx *sql.Tx, siteID string, items []PathStat) error {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO access_analysis_paths (site_id, date, path, requests, unique_ips, status_2xx, status_3xx, status_4xx, status_5xx, bytes, last_seen_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(site_id, date, path) DO UPDATE SET requests = requests + excluded.requests, unique_ips = MAX(unique_ips, excluded.unique_ips), status_2xx = status_2xx + excluded.status_2xx, status_3xx = status_3xx + excluded.status_3xx, status_4xx = status_4xx + excluded.status_4xx, status_5xx = status_5xx + excluded.status_5xx, bytes = bytes + excluded.bytes, last_seen_at = MAX(last_seen_at, excluded.last_seen_at)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, item := range items {
		item = normalizePathStat(item)
		if _, err := stmt.ExecContext(ctx, siteID, item.Date, item.Path, item.Requests, item.UniqueIPs, item.Status2xx, item.Status3xx, item.Status4xx, item.Status5xx, item.Bytes, item.LastSeenAt); err != nil {
			return err
		}
	}
	return nil
}
func saveIPs(ctx context.Context, tx *sql.Tx, siteID string, items []IPStat) error {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO access_analysis_ips (site_id, date, ip, requests, unique_paths, error_requests, bytes, first_seen_at, last_seen_at, sample_user_agent) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(site_id, date, ip) DO UPDATE SET requests = requests + excluded.requests, unique_paths = MAX(unique_paths, excluded.unique_paths), error_requests = error_requests + excluded.error_requests, bytes = bytes + excluded.bytes, first_seen_at = MIN(first_seen_at, excluded.first_seen_at), last_seen_at = MAX(last_seen_at, excluded.last_seen_at), sample_user_agent = COALESCE(NULLIF(sample_user_agent, ''), excluded.sample_user_agent)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, item := range items {
		item = normalizeIPStat(item)
		if _, err := stmt.ExecContext(ctx, siteID, item.Date, item.IP, item.Requests, item.UniquePaths, item.ErrorRequests, item.Bytes, item.FirstSeenAt, item.LastSeenAt, item.SampleUserAgent); err != nil {
			return err
		}
	}
	return nil
}
func saveEntries(ctx context.Context, tx *sql.Tx, siteID string, items []Entry) error {
	if len(items) == 0 {
		return nil
	}
	const batchSize = 200
	const prefix = `INSERT INTO access_analysis_entries (site_id, ts, ip, method, path, raw_path, status, bytes, referer, user_agent, is_anomaly, anomaly_reason) VALUES `
	const rowPlaceholder = `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	args := make([]any, 0, min(len(items), batchSize)*12)
	var b strings.Builder
	for start := 0; start < len(items); start += batchSize {
		end := min(start+batchSize, len(items))
		chunk := items[start:end]
		b.Reset()
		b.WriteString(prefix)
		args = args[:0]
		for i, item := range chunk {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(rowPlaceholder)
			item = NormalizeEntryStrings(item)
			args = append(args, siteID, item.TS, item.IP, item.Method, item.Path, item.RawPath, item.Status, item.Bytes, item.Referer, item.UserAgent, boolToInt(item.IsAnomaly), item.AnomalyReason)
		}
		if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
			return err
		}
	}
	return nil
}
func saveAnomalies(ctx context.Context, tx *sql.Tx, siteID string, items []Anomaly) error {
	if len(items) == 0 {
		return nil
	}
	const batchSize = 250
	const prefix = `INSERT INTO access_analysis_anomalies (site_id, date, kind, target, requests, severity, reason, first_seen_at, last_seen_at) VALUES `
	const rowPlaceholder = `(?, ?, ?, ?, ?, ?, ?, ?, ?)`
	args := make([]any, 0, min(len(items), batchSize)*9)
	var b strings.Builder
	for start := 0; start < len(items); start += batchSize {
		end := min(start+batchSize, len(items))
		chunk := items[start:end]
		b.Reset()
		b.WriteString(prefix)
		args = args[:0]
		for i, item := range chunk {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(rowPlaceholder)
			item = normalizeAnomaly(item)
			args = append(args, siteID, item.Date, item.Kind, item.Target, item.Requests, item.Severity, item.Reason, item.FirstSeenAt, item.LastSeenAt)
		}
		if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) count(ctx context.Context, table, where string, args []any) (int64, error) {
	var total int64
	err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" "+where, args...).Scan(&total)
	return total, err
}
func scanJob(row interface{ Scan(...any) error }) (*Job, error) {
	job := &Job{}
	err := row.Scan(&job.ID, &job.SiteID, &job.Trigger, &job.RangeStart, &job.RangeEnd, &job.Status, &job.ScannedLines, &job.SkippedLines, &job.DurationMS, &job.ErrorMessage, &job.CreatedAt, &job.FinishedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return job, err
}

func dateWhere(siteID string, q Query) (string, []any) {
	where := "WHERE site_id = ?"
	args := []any{siteID}
	if q.From != "" {
		fromDate := q.From
		if len(fromDate) > 10 {
			fromDate = fromDate[:10]
		}
		where += " AND date >= ?"
		args = append(args, fromDate)
	}
	if q.To != "" {
		toDate := q.To
		if len(toDate) > 10 {
			toDate = toDate[:10]
		}
		where += " AND date <= ?"
		args = append(args, toDate)
	}
	return where, args
}
func entryWhere(siteID string, q Query) (string, []any) {
	where := "WHERE site_id = ?"
	args := []any{siteID}
	if q.From != "" {
		where += " AND ts >= ?"
		args = append(args, q.From)
	}
	if q.To != "" {
		where += " AND ts < ?"
		args = append(args, q.To)
	}
	if q.IP != "" {
		where += " AND ip = ?"
		args = append(args, q.IP)
	}
	if q.Path != "" {
		where += " AND path LIKE ?"
		args = append(args, "%"+q.Path+"%")
	}
	if q.Method != "" {
		where += " AND method = ?"
		args = append(args, strings.ToUpper(q.Method))
	}
	if q.Status > 0 {
		where += " AND status = ?"
		args = append(args, q.Status)
	}
	return where, args
}
func sortSQL(input string, allowed map[string]string, fallback string) string {
	if v, ok := allowed[input]; ok {
		return v
	}
	return allowed[fallback]
}
func offset(q Query) int {
	if q.Page <= 0 {
		q.Page = 1
	}
	if q.PageSize <= 0 {
		q.PageSize = 20
	}
	return (q.Page - 1) * q.PageSize
}
func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}
