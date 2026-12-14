package api

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/luoye663/nxpanel/internal/api/middleware"
	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/geoaccess"
)

func (s *Server) requireGeoAccess(w http.ResponseWriter, r *http.Request) bool {
	if s.geoAccessSvc == nil {
		WriteError(w, r, http.StatusServiceUnavailable, app.ErrAgentUnavailable, "地域访问服务不可用", nil)
		return false
	}
	return true
}

func (s *Server) handleGeoIPSettingsGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	result, err := s.geoAccessSvc.GetSettings()
	writeResult(w, r, result, err)
}
func (s *Server) handleGeoIPSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	var req geoaccess.UpdateGeoIPSettingsRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	result, err := s.geoAccessSvc.UpdateSettings(r.Context(), req, middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}
func (s *Server) handleGeoIPStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	result, err := s.geoAccessSvc.GetStatus()
	if err != nil {
		writeAppError(w, r, err)
		return
	}
	if s.agentClient != nil {
		module, err := s.agentClient.GeoIP2ModuleStatus(r.Context())
		switch {
		case err != nil || module.State == "busy" || module.State == "drifted" || module.State == "needs_attention":
			result.Runtime.Module = "unchecked"
		case module.Loaded:
			result.Runtime.Module = "available"
		case module.Configured || module.Present:
			result.Runtime.Module = "unloaded"
		default:
			result.Runtime.Module = "unavailable"
		}
	}
	WriteOK(w, r, result)
}
func (s *Server) handleGeoIPUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	result, err := s.geoAccessSvc.UpdateDatabase(r.Context(), middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}
func (s *Server) handleGeoIPMigrate(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	if err := s.geoAccessSvc.Migrate(r.Context(), middleware.GetRequestID(r.Context())); err != nil {
		writeAppError(w, r, app.ErrValidationFailedMsg(err.Error(), nil))
		return
	}
	result, err := s.geoAccessSvc.GetStatus()
	writeResult(w, r, result, err)
}

const (
	maxGeoIPUploadBytes  = int64(64 * 1024 * 1024)
	maxGeoIPRequestBytes = maxGeoIPUploadBytes + 1024*1024
)

func (s *Server) handleGeoIPDatabaseUpload(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxGeoIPRequestBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "上传内容无效", nil)
		return
	}

	var tmp *os.File
	cleanup := func() {
		if tmp != nil {
			name := tmp.Name()
			_ = tmp.Close()
			_ = os.Remove(name)
			tmp = nil
		}
	}
	defer cleanup()

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				WriteError(w, r, http.StatusRequestEntityTooLarge, app.ErrValidationFailed, "GeoIP 数据库超过 64 MiB", nil)
				return
			}
			WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "上传内容无效", nil)
			return
		}
		if part.FormName() != "database" || tmp != nil {
			_ = part.Close()
			WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "上传内容无效", nil)
			return
		}
		file, err := os.CreateTemp("", "nxpanel-geoip-upload-*")
		if err != nil {
			_ = part.Close()
			WriteError(w, r, http.StatusInternalServerError, app.ErrInternalError, "创建上传临时文件失败", nil)
			return
		}
		tmp = file
		written, copyErr := io.Copy(tmp, io.LimitReader(part, maxGeoIPUploadBytes+1))
		_ = part.Close()
		if copyErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(copyErr, &maxBytesErr) {
				WriteError(w, r, http.StatusRequestEntityTooLarge, app.ErrValidationFailed, "GeoIP 数据库超过 64 MiB", nil)
				return
			}
			WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "上传内容无效", nil)
			return
		}
		if written > maxGeoIPUploadBytes {
			WriteError(w, r, http.StatusRequestEntityTooLarge, app.ErrValidationFailed, "GeoIP 数据库超过 64 MiB", nil)
			return
		}
	}
	if tmp == nil {
		WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "请选择 MMDB 文件", nil)
		return
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		WriteError(w, r, http.StatusInternalServerError, app.ErrInternalError, "读取上传临时文件失败", nil)
		return
	}
	result, err := s.geoAccessSvc.InstallDatabase(r.Context(), io.LimitReader(tmp, maxGeoIPUploadBytes), middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}
func geoSiteID(r *http.Request) string { return strings.TrimSpace(chi.URLParam(r, "site_id")) }
func (s *Server) handleSiteGeoAccessGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	result, err := s.geoAccessSvc.GetSiteAccess(geoSiteID(r))
	writeResult(w, r, result, err)
}
func (s *Server) handleSiteGeoAccessUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	var req geoaccess.UpdateSiteAccessRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	result, err := s.geoAccessSvc.UpdateSiteAccess(r.Context(), geoSiteID(r), req, middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}
func (s *Server) handleSiteGeoAccessEnable(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	result, err := s.geoAccessSvc.EnableSite(r.Context(), geoSiteID(r), middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}
func (s *Server) handleSiteGeoAccessDisable(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	result, err := s.geoAccessSvc.DisableSite(r.Context(), geoSiteID(r), middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}
func (s *Server) handleSiteGeoRuleList(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	result, err := s.geoAccessSvc.ListRules(geoSiteID(r))
	writeResult(w, r, result, err)
}
func (s *Server) handleSiteGeoRuleCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	var req geoaccess.CreateRuleRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	result, err := s.geoAccessSvc.CreateRule(r.Context(), geoSiteID(r), req, middleware.GetRequestID(r.Context()))
	if err != nil {
		writeAppError(w, r, err)
		return
	}
	WriteCreated(w, r, result)
}
func (s *Server) handleSiteGeoRuleUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	var req geoaccess.UpdateRuleRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	result, err := s.geoAccessSvc.UpdateRule(r.Context(), geoSiteID(r), chi.URLParam(r, "rule_id"), req, middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}
func (s *Server) handleSiteGeoRuleDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	err := s.geoAccessSvc.DeleteRule(r.Context(), geoSiteID(r), chi.URLParam(r, "rule_id"), middleware.GetRequestID(r.Context()))
	if err != nil {
		writeAppError(w, r, err)
		return
	}
	WriteOK(w, r, map[string]bool{"deleted": true})
}
func (s *Server) handleSiteGeoRuleReorder(w http.ResponseWriter, r *http.Request) {
	if !s.requireGeoAccess(w, r) {
		return
	}
	var req geoaccess.ReorderRulesRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	result, err := s.geoAccessSvc.ReorderRules(r.Context(), geoSiteID(r), req.RuleIDs, middleware.GetRequestID(r.Context()))
	writeResult(w, r, result, err)
}
