package repo

import (
	"database/sql"
	"fmt"
	"strings"
)

// scanner 兼容 *sql.Row 和 *sql.Rows 的 Scan 接口
type scanner interface {
	Scan(dest ...any) error
}

// 对高频列表直接调用 database/sql 的具体 Scan 方法，避免每行的可变参数切片逃逸到堆。
func scanFields(row scanner, fields ...any) error {
	switch r := row.(type) {
	case *sql.Row:
		return r.Scan(fields...)
	case *sql.Rows:
		return r.Scan(fields...)
	default:
		return fmt.Errorf("不支持的数据库行类型 %T", row)
	}
}

// 查询成功后由 collectRows 持有并关闭结果集。保留空列表为 nil 的原有约定。
func collectRows[T any](rows *sql.Rows, scan func(scanner) (*T, error)) ([]*T, error) {
	defer rows.Close()
	var items []*T
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// 过滤条件和排序来自仓储内的固定 SQL，外部参数统一绑定。
func queryPage[T any](db *sql.DB, label, countSQL, listSQL string, args []any, page, size int, scan func(scanner) (*T, error)) ([]*T, int, error) {
	var total int
	if err := db.QueryRow(countSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("查询%s总数失败: %w", label, err)
	}
	rows, err := db.Query(listSQL+" LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...)
	if err != nil {
		return nil, 0, fmt.Errorf("查询%s列表失败: %w", label, err)
	}
	items, err := collectRows(rows, scan)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func idParams(ids []string) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(ids)), ","), args
}

func enabledSites(db *sql.DB, query, label string, ids []string) (map[string]bool, error) {
	result := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	placeholders, args := idParams(ids)
	rows, err := db.Query(query+" WHERE enabled = 1 AND site_id IN ("+placeholders+")", args...)
	if err != nil {
		return nil, fmt.Errorf("批量查询%s启用状态失败: %w", label, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("扫描%s启用状态失败: %w", label, err)
		}
		result[id] = true
	}
	return result, rows.Err()
}
