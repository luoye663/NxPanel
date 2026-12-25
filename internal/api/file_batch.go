package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/luoye663/nxpanel/internal/agentproto"
	"github.com/luoye663/nxpanel/internal/app"
)

func (s *Server) handleFilesMoveBatch(w http.ResponseWriter, r *http.Request) {
	var body agentproto.FilesMoveBatchRequest
	if !DecodeJSON(w, r, &body) {
		return
	}
	if err := body.Validate(agentproto.MaxMoveBatch); err != nil {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, err.Error(), nil)
		return
	}
	result, err := s.agentClient.FilesMoveBatch(r.Context(), body)
	if err != nil {
		writeFileAgentError(w, r, "批量移动", body.DestDir, err)
		return
	}
	s.writeFileBatch(w, r, "file.move", body.DestDir, body.Overwrite, result)
}

func (s *Server) handleFilesExtractBatch(w http.ResponseWriter, r *http.Request) {
	var body agentproto.FilesBatchRequest
	if !DecodeJSON(w, r, &body) {
		return
	}
	if err := body.Validate(agentproto.MaxExtractBatch); err != nil {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, err.Error(), nil)
		return
	}
	// 仅调整该请求的响应期限，给 Agent 的五分钟批次预算留出结果回传时间。
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(320 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		WriteError(w, r, http.StatusInternalServerError, app.ErrInternalError, "无法设置批量解压响应超时", nil)
		return
	}
	defer controller.SetWriteDeadline(time.Time{})
	ctx, cancel := context.WithTimeout(r.Context(), 310*time.Second)
	defer cancel()
	result, err := s.agentClient.FilesExtractBatch(ctx, body)
	if err != nil {
		writeFileAgentError(w, r, "批量解压", body.DestDir, err)
		return
	}
	s.writeFileBatch(w, r, "file.extract", body.DestDir, false, result)
}

func (s *Server) writeFileBatch(w http.ResponseWriter, r *http.Request, action, dest string, overwrite bool, result *agentproto.FilesBatchResponse) {
	// 同一目录的项目合并为一条审计，保留实际结果，避免每移动一个文件都提交一次 SQLite 写入。
	var detail strings.Builder
	fmt.Fprintf(&detail, "%s -> %s", filepath.Dir(result.Results[0].Path), dest)
	if overwrite {
		detail.WriteString("（覆盖并合并）")
	}
	status := "success"
	for _, item := range result.Results {
		if item.Status != agentproto.FileSuccess {
			status = "failed"
		}
		fmt.Fprintf(&detail, "\n%s [%s]", filepath.Base(item.Path), item.Status)
		if action == "file.extract" && item.Destination != "" {
			fmt.Fprintf(&detail, " -> %s", filepath.Base(item.Destination))
		}
	}
	s.recordFileResult(r, action, detail.String(), status)
	WriteOK(w, r, result)
}
