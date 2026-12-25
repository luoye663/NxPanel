package agentproto

import (
	"fmt"
	"path/filepath"
)

const (
	MaxMoveBatch    = 64
	MaxExtractBatch = 8

	FileSuccess  = "success"
	FileConflict = "conflict"
	FileFailed   = "failed"
	FilePartial  = "partial"
)

type FilesBatchRequest struct {
	Paths   []string `json:"paths"`
	DestDir string   `json:"dest_dir"`
}

type FilesMoveBatchRequest struct {
	FilesBatchRequest
	Overwrite bool `json:"overwrite"`
}

// 同一批次来自同一个目录，避免父子项或同名来源在执行途中互相改变含义。
func (r FilesBatchRequest) Validate(limit int) error {
	if len(r.Paths) == 0 || len(r.Paths) > limit {
		return fmt.Errorf("每次操作需选择 1 到 %d 项", limit)
	}
	if !filepath.IsAbs(r.DestDir) || len(r.DestDir) > 4096 {
		return fmt.Errorf("目标目录无效")
	}
	parent := filepath.Dir(r.Paths[0])
	seen := make(map[string]bool, len(r.Paths))
	for _, path := range r.Paths {
		if !filepath.IsAbs(path) || len(path) > 4096 || filepath.Clean(path) != path ||
			path == "/" || filepath.Dir(path) != parent || seen[path] {
			return fmt.Errorf("请选择同一目录内不同的文件或目录")
		}
		seen[path] = true
	}
	return nil
}

type FileBatchItem struct {
	Path        string `json:"path"`
	Status      string `json:"status"`
	Destination string `json:"destination,omitempty"`
	Error       string `json:"error,omitempty"`
}

type FilesBatchResponse struct {
	Results []FileBatchItem `json:"results"`
}
