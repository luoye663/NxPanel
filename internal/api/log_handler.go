// api 包 — log handler
//
// 处理日志接口：
//   - GET  /api/v1/sites/{site_id}/logs            查看日志尾部
//   - POST /api/v1/sites/{site_id}/logs/truncate    清空日志
package api

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luoye663/nxpanel/internal/api/middleware"
	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/logs"
)

// handleLogGet 查看日志尾部
func (s *Server) handleLogGet(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")
	if siteID == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "site_id 不能为空", nil)
		return
	}

	result, err := s.logsSvc.Get(r.Context(), siteID, queryLogType(r), parseLines(r, 200))
	writeResult(w, r, result, err)
}

// handleLogTruncate 清空日志
func (s *Server) handleLogTruncate(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")
	if siteID == "" {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "site_id 不能为空", nil)
		return
	}

	var req logs.TruncateRequest
	if !DecodeJSON(w, r, &req) {
		return
	}

	result, err := s.logsSvc.Truncate(r.Context(), siteID, &req, middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}

func (s *Server) handleLogDownload(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")
	logType := queryLogType(r)
	rotated := r.URL.Query().Get("rotated")
	resp, filename, err := s.logsSvc.Download(r.Context(), siteID, logType, rotated)
	if err != nil {
		writeAppError(w, r, err)
		return
	}
	defer resp.Body.Close()
	if contentType := resp.Header.Get("Content-Type"); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if contentLength := resp.Header.Get("Content-Length"); contentLength != "" {
		w.Header().Set("Content-Length", contentLength)
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	dst := newRollingDeadlineWriter(w, streamChunkWriteTimeout)
	defer dst.clearDeadline()
	_ = dst.refresh()
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(dst, resp.Body)
}

func (s *Server) handleLogSearch(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "site_id")
	lines := parseLines(r, 200)
	result, err := s.logsSvc.Search(r.Context(), siteID, queryLogType(r), r.URL.Query().Get("q"), r.URL.Query().Get("rotated"), lines)
	writeResult(w, r, result, err)
}

func (s *Server) handleRotatedLogList(w http.ResponseWriter, r *http.Request) {
	result, err := s.logsSvc.RotatedList(r.Context(), chi.URLParam(r, "site_id"), queryLogType(r))
	writeResult(w, r, result, err)
}

func (s *Server) handleRotatedLogTail(w http.ResponseWriter, r *http.Request) {
	result, err := s.logsSvc.RotatedTail(r.Context(), chi.URLParam(r, "site_id"), queryLogType(r), r.URL.Query().Get("name"), parseLines(r, 200))
	writeResult(w, r, result, err)
}

func (s *Server) handleRotatedLogDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.logsSvc.DeleteRotated(r.Context(), chi.URLParam(r, "site_id"), queryLogType(r), r.URL.Query().Get("name"), middleware.GetRequestID(r.Context())); err != nil {
		writeAppError(w, r, err)
		return
	}
	WriteOK(w, r, map[string]any{"ok": true})
}

func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request) {
	siteID, logType := chi.URLParam(r, "site_id"), queryLogType(r)
	s.streamLog(w, r, func() ([]string, error) {
		result, err := s.logsSvc.Get(r.Context(), siteID, logType, 50)
		if err != nil {
			return nil, err
		}
		return result.Lines, nil
	})
}

// 站点和服务日志共用连接配额、心跳和串行写入。首批读取失败时沿用原有的静默重试行为。
func (s *Server) streamLog(w http.ResponseWriter, r *http.Request, tail func() ([]string, error)) {
	resp, ok := s.openSSEResponse(w, r)
	if !ok {
		return
	}
	defer resp.Close()
	last := ""
	send := func(initial bool) error {
		lines, err := tail()
		if err != nil {
			if initial {
				return nil
			}
			return resp.WriteFrame(sseEventFrame("error", err.Error()))
		}
		for _, line := range newLinesAfter(lines, last) {
			if err := resp.WriteFrame(sseEventFrame("line", line)); err != nil {
				return err
			}
			last = line
		}
		return nil
	}
	if r.URL.Query().Get("from") != "end" && send(true) != nil {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	heartbeat := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	defer heartbeat.Stop()
	for {
		select {
		case <-s.Context().Done():
			return
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if resp.WriteFrame(sseHeartbeatFrame) != nil {
				return
			}
		case <-ticker.C:
			if send(false) != nil {
				return
			}
		}
	}
}

func queryLogType(r *http.Request) string {
	if value := r.URL.Query().Get("type"); value != "" {
		return value
	}
	return "access"
}

func parseLines(r *http.Request, fallback int) int {
	if n, err := strconv.Atoi(r.URL.Query().Get("lines")); err == nil && n > 0 {
		return n
	}
	return fallback
}

func newLinesAfter(lines []string, last string) []string {
	if last == "" {
		return lines
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i] == last {
			return lines[i+1:]
		}
	}
	return lines
}
