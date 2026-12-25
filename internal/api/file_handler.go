// 站点与全局文件管理共用 Agent 的 PathPolicy。站点 ID 只用于默认目录、错误提示和审计。
package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luoye663/nxpanel/internal/api/middleware"
	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/db/repo"
)

func writeFileAgentError(w http.ResponseWriter, r *http.Request, action, pathValue string, err error) {
	// 全局接口沿用普通 Agent 错误响应，站点接口额外返回白名单配置指引。
	if chi.URLParam(r, "site_id") != "" && app.IsPathDeniedError(err) {
		appErr := app.NewPathDeniedError(action, "根目录", pathValue)
		WriteError(w, r, http.StatusForbidden, appErr.Code, appErr.Message, appErr.Details)
		return
	}
	WriteError(w, r, http.StatusInternalServerError, app.ErrInternalError, err.Error(), nil)
}

// handleGlobalFilesRoots 获取所有白名单根目录
//
// GET /api/v1/files/roots
func (s *Server) handleGlobalFilesRoots(w http.ResponseWriter, r *http.Request) {
	result, err := s.agentClient.FilesRoots(r.Context())
	if err != nil {
		WriteError(w, r, http.StatusInternalServerError, app.ErrInternalError, err.Error(), nil)
		return
	}
	WriteOK(w, r, map[string]any{"roots": result.Roots})
}

func (s *Server) handleFilesList(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")

	path := r.URL.Query().Get("path")
	if path == "" {
		if siteID == "" {
			WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "path 不能为空", nil)
			return
		}
		path = s.siteSvc.RootPath(r.Context(), siteID)
		if path == "" {
			WriteError(w, r, http.StatusNotFound, app.ErrNotFound, "站点不存在", nil)
			return
		}
	}

	result, err := s.agentClient.FilesList(r.Context(), path)
	if err != nil {
		writeFileAgentError(w, r, "加载文件列表", path, err)
		return
	}

	WriteOK(w, r, map[string]any{
		"path":    path,
		"entries": result.Entries,
	})
}

// handleFilesRead 读取文件内容，返回 base64 编码
func (s *Server) handleFilesRead(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "path 不能为空", nil)
		return
	}

	result, err := s.agentClient.FilesRead(r.Context(), path)
	if err != nil {
		writeFileAgentError(w, r, "读取文件", path, err)
		return
	}

	WriteOK(w, r, map[string]any{
		"path":           path,
		"content_base64": result.ContentBase64,
		"size":           result.Size,
	})
}

// handleFilesWrite 写入文件内容，接收 base64 编码
//
// Body: {"path":"...", "content_base64":"..."}
func (s *Server) handleFilesWrite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path          string `json:"path"`
		ContentBase64 string `json:"content_base64"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}

	if body.Path == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "path 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesWrite(r.Context(), body.Path, body.ContentBase64); err != nil {
		writeFileAgentError(w, r, "写入文件", body.Path, err)
		return
	}

	s.recordFileOperation(r, "file.write", body.Path)

	WriteOK(w, r, map[string]any{"success": true})
}

// handleFilesRemove 批量删除文件/目录
//
// Body: {"paths":["...","..."]}
func (s *Server) handleFilesRemove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths []string `json:"paths"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}

	if len(body.Paths) == 0 {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "paths 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesRemove(r.Context(), body.Paths); err != nil {
		writeFileAgentError(w, r, "删除文件", strings.Join(body.Paths, ", "), err)
		return
	}

	for _, p := range body.Paths {
		s.recordFileOperation(r, "file.remove", p)
	}

	WriteOK(w, r, map[string]any{"success": true})
}

// handleFilesMkdir 创建目录
//
// Body: {"path":"..."}
func (s *Server) handleFilesMkdir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}

	if body.Path == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "path 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesMkdir(r.Context(), body.Path); err != nil {
		writeFileAgentError(w, r, "创建目录", body.Path, err)
		return
	}

	s.recordFileOperation(r, "file.mkdir", body.Path)

	WriteOK(w, r, map[string]any{"success": true})
}

// handleFilesMove 移动或重命名文件/目录
//
// Body: {"source":"...", "destination":"..."}
func (s *Server) handleFilesMove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source      string `json:"source"`
		Destination string `json:"destination"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}

	if body.Source == "" || body.Destination == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "source 和 destination 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesMove(r.Context(), body.Source, body.Destination); err != nil {
		writeFileAgentError(w, r, "移动文件", fmt.Sprintf("%s -> %s", body.Source, body.Destination), err)
		return
	}

	s.recordFileOperation(r, "file.move",
		fmt.Sprintf("%s -> %s", body.Source, body.Destination))

	WriteOK(w, r, map[string]any{"success": true})
}

// handleFilesCopy 批量复制文件/目录到目标目录
//
// Body: {"paths":["...","..."], "dest_dir":"..."}
func (s *Server) handleFilesCopy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths   []string `json:"paths"`
		DestDir string   `json:"dest_dir"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}

	if len(body.Paths) == 0 || body.DestDir == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "paths 和 dest_dir 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesCopy(r.Context(), body.Paths, body.DestDir); err != nil {
		writeFileAgentError(w, r, "复制文件", fmt.Sprintf("%v -> %s", body.Paths, body.DestDir), err)
		return
	}

	detail := fmt.Sprintf("copy %v -> %s", body.Paths, body.DestDir)
	s.recordFileOperation(r, "file.copy", detail)

	WriteOK(w, r, map[string]any{"success": true})
}

// handleFilesDownload 下载文件，流式代理 agent 响应
func (s *Server) handleFilesDownload(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "path 不能为空", nil)
		return
	}

	agentResp, err := s.agentClient.FilesDownload(r.Context(), path)
	if err != nil {
		writeFileAgentError(w, r, "下载文件", path, err)
		return
	}
	streamFileResponse(w, agentResp)
}

// handleFilesArchive 打包下载 ZIP，流式代理 agent 响应
func (s *Server) handleFilesArchive(w http.ResponseWriter, r *http.Request) {
	rawPaths := r.URL.Query().Get("paths")
	if rawPaths == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "paths 不能为空", nil)
		return
	}

	paths := strings.Split(rawPaths, ",")

	agentResp, err := s.agentClient.FilesArchive(r.Context(), paths)
	if err != nil {
		writeFileAgentError(w, r, "打包文件", strings.Join(paths, ", "), err)
		return
	}
	streamFileResponse(w, agentResp)
}

// handleFilesUpload 上传文件（支持 multipart 和 JSON）
//
// 使用 api.upload_timeout 配置覆盖默认超时，支持大文件上传
func (s *Server) handleFilesUpload(w http.ResponseWriter, r *http.Request) {
	file, targetPath, ok := s.receiveUpload(w, r)
	if !ok {
		return
	}
	defer file.Close()
	if err := s.streamUploadToAgent(r, targetPath, file); err != nil {
		if !writeUploadAgentError(w, r, err) {
			writeFileAgentError(w, r, "上传文件", targetPath, err)
		}
		return
	}
	s.recordFileOperation(r, "file.upload", targetPath)
	WriteOK(w, r, map[string]any{"success": true, "path": targetPath, "size": file.Size})
}

// handleFilesChmod 修改文件/目录权限
func (s *Server) handleFilesChmod(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")

	var body struct {
		Path      string `json:"path"`
		Mode      string `json:"mode"`
		Recursive bool   `json:"recursive"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}
	if body.Path == "" || body.Mode == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "path 和 mode 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesChmod(r.Context(), body.Path, body.Mode, body.Recursive); err != nil {
		writeFileAgentError(w, r, "修改权限", body.Path, err)
		return
	}

	detail := fmt.Sprintf("%s %s %s (recursive=%v)", body.Path, fileAuditArrow(siteID), body.Mode, body.Recursive)
	s.recordFileOperation(r, "file.chmod", detail)

	WriteOK(w, r, map[string]any{"success": true})
}

// handleFilesChown 修改文件/目录所有者
func (s *Server) handleFilesChown(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")

	var body struct {
		Path      string `json:"path"`
		Owner     string `json:"owner"`
		Group     string `json:"group"`
		Recursive bool   `json:"recursive"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}
	if body.Path == "" || body.Owner == "" || body.Group == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "path、owner、group 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesChown(r.Context(), body.Path, body.Owner, body.Group, body.Recursive); err != nil {
		writeFileAgentError(w, r, "修改所有者", body.Path, err)
		return
	}

	detail := fmt.Sprintf("%s %s %s:%s (recursive=%v)", body.Path, fileAuditArrow(siteID), body.Owner, body.Group, body.Recursive)
	s.recordFileOperation(r, "file.chown", detail)

	WriteOK(w, r, map[string]any{"success": true})
}

// handleFilesCompress 压缩文件/目录到存档
func (s *Server) handleFilesCompress(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")

	var body struct {
		Paths      []string `json:"paths"`
		OutputPath string   `json:"output_path"`
		Format     string   `json:"format"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}
	if len(body.Paths) == 0 || body.OutputPath == "" || body.Format == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "paths、output_path、format 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesCompress(r.Context(), body.Paths, body.OutputPath, body.Format); err != nil {
		writeFileAgentError(w, r, "压缩文件", body.OutputPath, err)
		return
	}

	detail := fmt.Sprintf("compress %v %s %s (%s)", body.Paths, fileAuditArrow(siteID), body.OutputPath, body.Format)
	s.recordFileOperation(r, "file.compress", detail)

	WriteOK(w, r, map[string]any{"success": true, "output_path": body.OutputPath})
}

// handleFilesExtract 解压存档到目录
func (s *Server) handleFilesExtract(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")

	var body struct {
		ArchivePath string `json:"archive_path"`
		DestDir     string `json:"dest_dir"`
	}
	if !DecodeJSON(w, r, &body) {
		return
	}
	if body.ArchivePath == "" || body.DestDir == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "archive_path 和 dest_dir 不能为空", nil)
		return
	}

	if err := s.agentClient.FilesExtract(r.Context(), body.ArchivePath, body.DestDir); err != nil {
		writeFileAgentError(w, r, "解压文件", body.DestDir, err)
		return
	}

	detail := fmt.Sprintf("extract %s %s %s", body.ArchivePath, fileAuditArrow(siteID), body.DestDir)
	s.recordFileOperation(r, "file.extract", detail)

	WriteOK(w, r, map[string]any{"success": true, "dest_dir": body.DestDir})
}

// 保留两类接口原有的审计文本格式。
func fileAuditArrow(siteID string) string {
	if siteID == "" {
		return "->"
	}
	return "→"
}

// 只记录路径、权限等元信息，避免将文件内容写入审计。
func (s *Server) recordFileOperation(r *http.Request, action, detail string) {
	s.recordFileResult(r, action, detail, "success")
}

func (s *Server) recordFileResult(r *http.Request, action, detail, status string) {
	if s.opRepo == nil {
		return
	}

	targetType, targetID := "site", chi.URLParam(r, "site_id")
	if targetID == "" {
		targetType, targetID = "file_global", "global"
	}
	op := &repo.Operation{
		ID:         app.NewOperationID(),
		Action:     action,
		TargetType: targetType,
		TargetID:   targetID,
		Status:     status,
		RequestID:  middleware.GetRequestID(r.Context()),
		Message:    detail,
	}
	// 审计失败无法回滚已经成功的文件操作。
	_ = s.opRepo.Create(op)
}

const streamChunkWriteTimeout = 30 * time.Second

type rollingDeadlineWriter struct {
	w          http.ResponseWriter
	controller *http.ResponseController
	timeout    time.Duration
}

func newRollingDeadlineWriter(w http.ResponseWriter, timeout time.Duration) *rollingDeadlineWriter {
	if timeout <= 0 {
		timeout = streamChunkWriteTimeout
	}
	return &rollingDeadlineWriter{
		w:          w,
		controller: http.NewResponseController(w),
		timeout:    timeout,
	}
}

func (rw *rollingDeadlineWriter) refresh() error {
	if err := rw.controller.SetWriteDeadline(time.Now().Add(rw.timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func (rw *rollingDeadlineWriter) Write(p []byte) (int, error) {
	if err := rw.refresh(); err != nil {
		return 0, err
	}
	return rw.w.Write(p)
}

func (rw *rollingDeadlineWriter) clearDeadline() {
	_ = rw.controller.SetWriteDeadline(time.Time{})
}

func streamFileResponse(w http.ResponseWriter, resp *http.Response) {
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Disposition", "Content-Length"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	dst := newRollingDeadlineWriter(w, streamChunkWriteTimeout)
	defer dst.clearDeadline()
	_ = dst.refresh()
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(dst, resp.Body)
}
