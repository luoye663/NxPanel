package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/luoye663/nxpanel/internal/agentproto"
)

func decodeFileBatch(w http.ResponseWriter, r *http.Request, body any, req *agentproto.FilesBatchRequest, limit int) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(body); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		writeAgentError(w, http.StatusBadRequest, "批量操作请求体格式错误")
		return false
	}
	if err := req.Validate(limit); err != nil {
		writeAgentError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return true
}

func (s *Server) handleFilesMoveBatch(w http.ResponseWriter, r *http.Request) {
	var req agentproto.FilesMoveBatchRequest
	if !decodeFileBatch(w, r, &req, &req.FilesBatchRequest, agentproto.MaxMoveBatch) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	// 输入已限定为同一目录下的直接子项，锁和父目录描述符可在整个批次内复用。
	sourceDir := filepath.Dir(req.Paths[0])
	defer s.lockNginxFileMutation(sourceDir, req.DestDir)()
	policy := s.getPolicy()
	from, err := openMoveParent(policy, sourceDir)
	if err != nil {
		writeAgentError(w, http.StatusForbidden, "无法打开源目录: "+err.Error())
		return
	}
	defer from.Close()
	to, err := openMoveParent(policy, req.DestDir)
	if err != nil {
		writeAgentError(w, http.StatusForbidden, "无法打开目标目录: "+err.Error())
		return
	}
	defer to.Close()
	mover := batchMover{policy: policy, remaining: 100000, overwrite: req.Overwrite}
	runFileBatch(w, ctx, req.Paths, func(path string) (string, error) {
		name := filepath.Base(path)
		target := filepath.Join(req.DestDir, name)
		return mover.move(ctx, from, to, name, target)
	})
}

func (s *Server) handleFilesExtractBatch(w http.ResponseWriter, r *http.Request) {
	var req agentproto.FilesBatchRequest
	if !decodeFileBatch(w, r, &req, &req, agentproto.MaxExtractBatch) {
		return
	}
	limits := s.archiveLimits()
	ctx, cancel := context.WithTimeout(r.Context(), min(limits.timeout, 5*time.Minute))
	defer cancel()
	defer s.lockNginxFileMutation(req.DestDir)()
	policy := s.getPolicy()
	dest, err := policy.Validate(req.DestDir)
	if err != nil {
		writeAgentError(w, http.StatusForbidden, "目标路径不在白名单内: "+err.Error())
		return
	}
	runFileBatch(w, ctx, req.Paths, func(path string) (string, error) {
		return s.extractUnique(ctx, policy, path, dest, limits)
	})
}

// 按输入顺序返回每一项的确定结果。失败后保留已经完成的项，避免前端整批重试。
func runFileBatch(w http.ResponseWriter, ctx context.Context, paths []string, execute func(string) (string, error)) {
	resp := agentproto.FilesBatchResponse{Results: make([]agentproto.FileBatchItem, 0, len(paths))}
	for _, path := range paths {
		item := agentproto.FileBatchItem{Path: path}
		err := ctx.Err()
		if err == nil {
			item.Destination, err = execute(path)
		}
		switch {
		case err == nil:
			item.Status = agentproto.FileSuccess
		case errors.Is(err, errMoveConflict):
			item.Status = agentproto.FileConflict
		default:
			item.Status = agentproto.FileFailed
			if errors.Is(err, errPartialMove) {
				item.Status = agentproto.FilePartial
			}
			item.Error = err.Error()
			if errors.Is(err, context.DeadlineExceeded) {
				item.Error = "操作超时，请核实剩余项目"
			}
			if errors.Is(err, os.ErrNotExist) {
				item.Error = "文件或目录不存在: " + err.Error()
			}
			if len(item.Error) > 1024 {
				item.Error = item.Error[:1024] + "…"
			}
		}
		resp.Results = append(resp.Results, item)
	}
	writeAgentOK(w, resp)
}
