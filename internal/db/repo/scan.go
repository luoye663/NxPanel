package repo

import (
	"database/sql"
	"fmt"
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
