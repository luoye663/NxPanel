// agent 包 — 日志 RPC handler
//
// 处理 agent 端的日志操作：
//   - POST /internal/v1/logs/tail      读取日志尾部
//   - POST /internal/v1/logs/truncate  清空日志文件
//
// 日志文件路径由 API 层从 DB 中获取，agent 不接受用户自定义路径。
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/luoye663/nxpanel/internal/agentproto"
)

// logTailRequest 日志 tail 请求
type logTailRequest = agentproto.LogTailRequest

// logTailResponse 日志 tail 响应
type logTailResponse struct {
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
}

// logTruncateRequest 日志 truncate 请求
type logTruncateRequest = agentproto.LogTruncateRequest

type logSearchRequest = agentproto.LogSearchRequest

type logSearchResponse = agentproto.LogSearchResponse

type rotatedLogListRequest = agentproto.RotatedLogListRequest

type rotatedLogTailRequest = agentproto.RotatedLogTailRequest

type rotatedLogRemoveRequest = agentproto.RotatedLogRemoveRequest

type rotatedLogItem = agentproto.RotatedLogItem

// handleLogTail 读取日志文件尾部
//
// 从文件末尾按块倒读，最大读取 maxBytes 字节、maxLines 行。
// 文件不存在时返回空数组。
func (s *Server) handleLogTail(w http.ResponseWriter, r *http.Request) {
	var req logTailRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "请求体格式错误: "+err.Error())
		return
	}

	if req.Path == "" {
		writeAgentError(w, http.StatusBadRequest, "path 不能为空")
		return
	}

	// 默认值
	if req.MaxLines <= 0 {
		req.MaxLines = 200
	}
	if req.MaxLines > 1000 {
		req.MaxLines = 1000
	}
	// max_bytes 来自 API/前端请求，Agent 再做一次配置化硬钳制，避免被人为调大后分配超大内存。
	req.MaxBytes = s.clampReadBytes(req.MaxBytes, 4*1024*1024)

	// 安全校验：路径必须在允许范围内
	path, err := s.getPolicy().Validate(req.Path)
	if err != nil {
		writeAgentError(w, http.StatusForbidden, "路径不允许: "+err.Error())
		return
	}

	lines, truncated, err := tailFileWithLineLimit(path, req.MaxLines, req.MaxBytes, s.logLineMaxBytes())
	if err != nil {
		writeAgentError(w, http.StatusInternalServerError, "读取日志失败: "+err.Error())
		return
	}

	writeAgentOK(w, logTailResponse{
		Lines:     lines,
		Truncated: truncated,
	})
}

// handleLogTruncate 清空日志文件
//
// 使用 os.Truncate(path, 0) 清空文件内容，不删除文件。
func (s *Server) handleLogTruncate(w http.ResponseWriter, r *http.Request) {
	var req logTruncateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "请求体格式错误: "+err.Error())
		return
	}

	if req.Path == "" {
		writeAgentError(w, http.StatusBadRequest, "path 不能为空")
		return
	}

	// 安全校验
	if _, err := s.getPolicy().Validate(req.Path); err != nil {
		writeAgentError(w, http.StatusForbidden, "路径不允许: "+err.Error())
		return
	}

	// 检查文件是否存在
	info, err := os.Stat(req.Path)
	if err != nil {
		if os.IsNotExist(err) {
			// 文件不存在视为成功
			writeAgentOK(w, map[string]any{"ok": true})
			return
		}
		writeAgentError(w, http.StatusInternalServerError, "检查文件失败: "+err.Error())
		return
	}

	// 不清空过大文件（超过 100MB 拒绝，防止异常）
	if info.Size() > 100*1024*1024 {
		writeAgentError(w, http.StatusBadRequest, "文件过大，拒绝清空")
		return
	}

	if err := os.Truncate(req.Path, 0); err != nil {
		writeAgentError(w, http.StatusInternalServerError, "清空文件失败: "+err.Error())
		return
	}

	slog.Info("日志文件已清空", "path", req.Path)
	writeAgentOK(w, map[string]any{"ok": true})
}

// handleLogDownload 流式下载日志文件，避免 API 或 agent 把大日志一次性读入内存。
func (s *Server) handleLogDownload(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeAgentError(w, http.StatusBadRequest, "path 不能为空")
		return
	}
	path, err := s.getPolicy().Validate(path)
	if err != nil {
		writeAgentError(w, http.StatusForbidden, "路径不允许: "+err.Error())
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			writeAgentError(w, http.StatusNotFound, "日志文件不存在")
			return
		}
		writeAgentError(w, http.StatusInternalServerError, "检查日志失败: "+err.Error())
		return
	}
	if info.IsDir() {
		writeAgentError(w, http.StatusBadRequest, "不能下载目录")
		return
	}
	maxDownloadBytes := s.maxDownloadBytes()
	if info.Size() > maxDownloadBytes {
		writeAgentError(w, http.StatusBadRequest, fmt.Sprintf("日志文件过大，最多允许下载 %d MB", maxDownloadBytes/(1024*1024)))
		return
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			writeAgentError(w, http.StatusNotFound, "日志文件不存在")
			return
		}
		writeAgentError(w, http.StatusInternalServerError, "打开日志失败: "+err.Error())
		return
	}
	defer f.Close()

	filename := filepath.Base(path)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
	ctx, cancel := context.WithTimeout(r.Context(), s.downloadTimeout())
	defer cancel()
	if _, err := copyWithContext(ctx, w, io.LimitReader(f, info.Size())); err != nil {
		slog.Warn("日志下载中断", "path", path, "error", err)
	}
}

func (s *Server) handleLogSearch(w http.ResponseWriter, r *http.Request) {
	var req logSearchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "请求体格式错误: "+err.Error())
		return
	}
	if req.Path == "" {
		writeAgentError(w, http.StatusBadRequest, "path 不能为空")
		return
	}
	if _, err := s.getPolicy().Validate(req.Path); err != nil {
		writeAgentError(w, http.StatusForbidden, "路径不允许: "+err.Error())
		return
	}
	if isGzipLogPath(req.Path) {
		writeAgentError(w, http.StatusBadRequest, "压缩日志文件（.gz）暂不支持在线搜索，请下载后查看")
		return
	}
	req.MaxBytes = s.clampReadBytes(req.MaxBytes, 8*1024*1024)
	lines, matched, truncated, maxBytes, err := searchLogFileWithContext(r.Context(), req.Path, req.Keyword, req.MaxLines, req.MaxBytes, req.CaseSensitive, s.logLineMaxBytes())
	if err != nil {
		writeAgentError(w, http.StatusInternalServerError, "搜索日志失败: "+err.Error())
		return
	}
	writeAgentOK(w, logSearchResponse{Lines: lines, Matched: matched, Truncated: truncated, MaxBytes: maxBytes})
}

func (s *Server) handleRotatedLogList(w http.ResponseWriter, r *http.Request) {
	var req rotatedLogListRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "请求体格式错误: "+err.Error())
		return
	}
	items, err := listRotatedLogs(req.BasePath, s.getPolicy())
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAgentOK(w, map[string]any{"items": items})
}

func (s *Server) handleRotatedLogTail(w http.ResponseWriter, r *http.Request) {
	var req rotatedLogTailRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "请求体格式错误: "+err.Error())
		return
	}
	path, err := resolveRotatedLogPath(req.BasePath, req.Name, s.getPolicy())
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, err.Error())
		return
	}
	if isGzipLogPath(path) {
		writeAgentError(w, http.StatusBadRequest, "压缩日志文件（.gz）暂不支持在线预览，请下载后查看")
		return
	}
	req.MaxBytes = s.clampReadBytes(req.MaxBytes, 4*1024*1024)
	lines, truncated, err := tailFileWithLineLimit(path, req.MaxLines, req.MaxBytes, s.logLineMaxBytes())
	if err != nil {
		writeAgentError(w, http.StatusInternalServerError, "读取历史日志失败: "+err.Error())
		return
	}
	writeAgentOK(w, logTailResponse{Lines: lines, Truncated: truncated})
}

func (s *Server) handleRotatedLogRemove(w http.ResponseWriter, r *http.Request) {
	var req rotatedLogRemoveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "请求体格式错误: "+err.Error())
		return
	}
	path, err := resolveRotatedLogPath(req.BasePath, req.Name, s.getPolicy())
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		writeAgentError(w, http.StatusInternalServerError, "删除历史日志失败: "+err.Error())
		return
	}
	writeAgentOK(w, map[string]any{"ok": true})
}

// tailFile 从文件末尾倒读指定行数。
func tailFile(path string, maxLines int, maxBytes int64) ([]string, bool, error) {
	return tailFileWithLineLimit(path, maxLines, maxBytes, defaultLogLineBytes)
}

func logLineCount(n int) int {
	if n <= 0 {
		return 200
	}
	return min(n, 1000)
}

// 两种读法固定在打开时的文件尾部窗口，追加的数据留给下一次请求。
func logWindow(path string, limit int64) (*os.File, *io.SectionReader, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, false, err
	}
	size := info.Size()
	length := min(size, limit)
	return f, io.NewSectionReader(f, size-length, length), size >= limit, nil
}

func logLine(raw []byte, limit int) string {
	if len(raw) > limit {
		return string(raw[:limit]) + " ... [truncated]"
	}
	return string(raw)
}

const logBlockSize = 32 << 10

func tailFileWithLineLimit(path string, maxLines int, maxBytes int64, maxLineBytes int) ([]string, bool, error) {
	maxLines = logLineCount(maxLines)
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	f, window, truncated, err := logWindow(path, min(maxBytes, maxAgentLimitBytes))
	if os.IsNotExist(err) {
		return []string{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	lines := make([]string, 0, maxLines)
	buf := make([]byte, min(window.Size(), logBlockSize))
	var pending []byte
	for end := window.Size(); end > 0 && len(lines) < maxLines; {
		start := max(0, end-logBlockSize)
		n, err := window.ReadAt(buf[:end-start], start)
		if err != nil && err != io.EOF {
			return nil, false, fmt.Errorf("读取文件失败: %w", err)
		}
		buf = append(buf[:n], pending...)
		block := buf
		for len(block) > 0 && len(lines) < maxLines {
			i := bytes.LastIndexByte(block, '\n')
			if i < 0 && start > 0 {
				break
			}
			raw := block[i+1:]
			if len(raw) > 0 {
				truncated = truncated || len(raw) > maxLineBytes
				lines = append(lines, logLine(raw, maxLineBytes))
			}
			block = block[:max(i, 0)]
		}
		// 跨块行只保存最靠近行首的前缀，多留一个字节用于区分刚好达到上限和超长。
		if start > 0 && len(lines) < maxLines {
			pending = append(pending[:0], block[:min(len(block), maxLineBytes+1)]...)
		}
		end = start
	}
	slices.Reverse(lines)
	return lines, truncated, nil
}

func searchLogFileWithLineLimit(path, keyword string, maxLines int, maxBytes int64, caseSensitive bool, maxLineBytes int) ([]string, int, bool, int64, error) {
	return searchLogFileWithContext(context.Background(), path, keyword, maxLines, maxBytes, caseSensitive, maxLineBytes)
}

func searchLogFileWithContext(ctx context.Context, path, keyword string, maxLines int, maxBytes int64, caseSensitive bool, maxLineBytes int) ([]string, int, bool, int64, error) {
	maxLines = logLineCount(maxLines)
	if maxBytes <= 0 {
		maxBytes = 8 << 20
	}
	maxBytes = min(maxBytes, 64<<20)
	if keyword == "" {
		lines, truncated, err := tailFileWithLineLimit(path, maxLines, maxBytes, maxLineBytes)
		return lines, len(lines), truncated, maxBytes, err
	}
	f, window, truncated, err := logWindow(path, maxBytes)
	if os.IsNotExist(err) {
		return []string{}, 0, false, maxBytes, nil
	}
	if err != nil {
		return nil, 0, false, maxBytes, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(window, int(min(window.Size(), logBlockSize)))
	needle := []byte(keyword)
	if !caseSensitive {
		needle = bytes.ToLower(needle)
	}
	result := make([]string, 0, maxLines)
	var lower []byte
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, 0, false, maxBytes, ctxErr
		}
		// 额外读取一个字节容纳换行符，超长行只在原有可见前缀中匹配。
		line, _, _, err := readBoundedLine(reader, maxLineBytes+1)
		if err != nil && err != io.EOF {
			return nil, 0, false, maxBytes, err
		}
		raw := bytes.TrimSuffix(line, []byte("\n"))
		truncated = truncated || len(raw) > maxLineBytes
		match := raw[:min(len(raw), maxLineBytes)]
		if !caseSensitive {
			// 常见 ASCII 日志复用搜索缓冲区，非 ASCII 使用独立转换避免覆写复用切片容量。
			lower = lower[:0]
			nonASCII := false
			for i, ch := range match {
				if ch >= 128 {
					nonASCII = true
					break
				}
				if ch >= 'A' && ch <= 'Z' {
					if len(lower) == 0 {
						lower = append(lower, match...)
					}
					lower[i] = ch + 'a' - 'A'
				}
			}
			if nonASCII {
				match = bytes.ToLower(match)
			} else if len(lower) > 0 {
				match = lower
			}
		}
		if bytes.Contains(match, needle) {
			result = append(result, logLine(raw, maxLineBytes))
			if len(result) >= maxLines {
				truncated = true
				break
			}
		}
		if err == io.EOF {
			break
		}
	}
	return result, len(result), truncated, maxBytes, nil
}

type pathPolicyValidator interface {
	Validate(path string) (string, error)
}

func listRotatedLogs(basePath string, policy pathPolicyValidator) ([]rotatedLogItem, error) {
	if basePath == "" {
		return nil, fmt.Errorf("base_path 不能为空")
	}
	if _, err := policy.Validate(basePath); err != nil {
		return nil, fmt.Errorf("路径不允许: %w", err)
	}
	pattern := filepath.Base(basePath) + ".*"
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(basePath), pattern))
	if err != nil {
		return nil, err
	}
	items := make([]rotatedLogItem, 0, len(matches))
	for _, path := range matches {
		name := filepath.Base(path)
		if path == basePath || !isRotatedLogName(basePath, name) {
			continue
		}
		if _, err := policy.Validate(path); err != nil {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		items = append(items, rotatedLogItem{Name: name, Path: path, Size: info.Size(), ModTime: info.ModTime().UTC().Format(time.RFC3339), Compressed: strings.HasSuffix(name, ".gz")})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ModTime > items[j].ModTime })
	return items, nil
}

func resolveRotatedLogPath(basePath, name string, policy pathPolicyValidator) (string, error) {
	if basePath == "" || name == "" {
		return "", fmt.Errorf("base_path 和 name 不能为空")
	}
	if name != filepath.Base(name) || strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		return "", fmt.Errorf("历史日志名称非法")
	}
	if !isRotatedLogName(basePath, name) {
		return "", fmt.Errorf("历史日志名称不匹配当前日志")
	}
	path := filepath.Join(filepath.Dir(basePath), name)
	if !strings.HasPrefix(path, basePath+".") {
		return "", fmt.Errorf("历史日志路径越界")
	}
	if _, err := policy.Validate(path); err != nil {
		return "", fmt.Errorf("路径不允许: %w", err)
	}
	return path, nil
}

func isRotatedLogName(basePath, name string) bool {
	baseName := filepath.Base(basePath)
	if !strings.HasPrefix(name, baseName+".") {
		return false
	}
	suffix := strings.TrimPrefix(name, baseName+".")
	suffix = strings.TrimSuffix(suffix, ".gz")
	if len(suffix) != len("20060102_150405") {
		return false
	}
	_, err := time.Parse("20060102_150405", suffix)
	return err == nil
}
