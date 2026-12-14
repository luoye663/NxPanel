package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/luoye663/nxpanel/internal/accesslimit"
	"github.com/luoye663/nxpanel/internal/api/middleware"
	"github.com/luoye663/nxpanel/internal/app"
)

func (s *Server) registerAccessResources(r chi.Router) {
	a, h := s.accessLimitSvc, s.hotlinkSvc
	// 账户由两种模式共用，只有旧规则的写操作需要在站点租约内检查策略归属。
	registerSiteResource(r, "auth-accounts", "account_id", nil, a.ListAuthAccounts, a.CreateAuthAccount, a.UpdateAuthAccount, a.DeleteAuthAccount)
	registerSiteResource(r, "auth-rules", "rule_id", s.guardLegacyAccess, a.ListAuthRules, a.CreateAuthRule, a.UpdateAuthRule, a.DeleteAuthRule)
	registerSiteResource(r, "deny-rules", "rule_id", s.guardLegacyAccess, a.ListDenyRules, a.CreateDenyRule, a.UpdateDenyRule, a.DeleteDenyRule)
	registerSiteResource(r, "hotlink-rules", "rule_id", s.guardLegacyAccess, h.List, h.Create, h.Update, h.Delete)
	registerSiteResource(r, "ip-limit-rules", "rule_id", s.guardLegacyAccess, a.ListIPLimitRules, s.createIPRule, s.updateIPRule, a.DeleteIPLimitRule)
}

func registerSiteResource[C, U, T any](r chi.Router, resource, idParam string, guard func(http.HandlerFunc) http.HandlerFunc,
	list func(string) ([]*T, error),
	create func(context.Context, string, *C, string) (*T, error),
	update func(context.Context, string, string, *U, string) (*T, error),
	remove func(context.Context, string, string, string) error,
) {
	base := "/sites/{site_id}/" + resource
	item := base + "/{" + idParam + "}"
	if guard == nil {
		guard = func(h http.HandlerFunc) http.HandlerFunc { return h }
	}
	r.Get(base, func(w http.ResponseWriter, r *http.Request) {
		siteID := chi.URLParam(r, "site_id")
		if siteID == "" {
			WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "site_id 不能为空", nil)
			return
		}
		result, err := list(siteID)
		writeResult(w, r, result, err)
	})
	r.Post(base, guard(func(w http.ResponseWriter, r *http.Request) {
		siteID := chi.URLParam(r, "site_id")
		if siteID == "" {
			WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "site_id 不能为空", nil)
			return
		}
		var req C
		if !DecodeJSON(w, r, &req) {
			return
		}
		result, err := create(r.Context(), siteID, &req, middleware.GetRequestID(r.Context()))
		if err != nil {
			writeAppError(w, r, err)
			return
		}
		WriteCreated(w, r, result)
	}))
	r.Put(item, guard(func(w http.ResponseWriter, r *http.Request) {
		siteID, id := chi.URLParam(r, "site_id"), chi.URLParam(r, idParam)
		if siteID == "" || id == "" {
			WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "参数不能为空", nil)
			return
		}
		var req U
		if !DecodeJSON(w, r, &req) {
			return
		}
		result, err := update(r.Context(), siteID, id, &req, middleware.GetRequestID(r.Context()))
		writeResult(w, r, result, err)
	}))
	r.Delete(item, guard(func(w http.ResponseWriter, r *http.Request) {
		siteID, id := chi.URLParam(r, "site_id"), chi.URLParam(r, idParam)
		if siteID == "" || id == "" {
			WriteError(w, r, http.StatusBadRequest, app.ErrBadRequest, "参数不能为空", nil)
			return
		}
		err := remove(r.Context(), siteID, id, middleware.GetRequestID(r.Context()))
		writeResult(w, r, map[string]bool{"deleted": true}, err)
	}))
}

type ipRuleInput struct {
	Name     string `json:"name"`
	RuleType string `json:"rule_type"`
	IPsText  string `json:"ips_text"`
	Enabled  *bool  `json:"enabled"`
}

func (in *ipRuleInput) request() *accesslimit.CreateIPLimitRuleRequest {
	return &accesslimit.CreateIPLimitRuleRequest{
		Name: strings.TrimSpace(in.Name), RuleType: strings.TrimSpace(in.RuleType),
		IPs: splitIPsText(in.IPsText), Enabled: in.Enabled,
	}
}

func (s *Server) createIPRule(ctx context.Context, siteID string, in *ipRuleInput, requestID string) (*accesslimit.IPLimitRuleResponse, error) {
	return s.accessLimitSvc.CreateIPLimitRule(ctx, siteID, in.request(), requestID)
}

func (s *Server) updateIPRule(ctx context.Context, siteID, id string, in *ipRuleInput, requestID string) (*accesslimit.IPLimitRuleResponse, error) {
	return s.accessLimitSvc.UpdateIPLimitRule(ctx, siteID, id, (*accesslimit.UpdateIPLimitRuleRequest)(in.request()), requestID)
}

func splitIPsText(text string) []string {
	parts := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == ',' || r == ';' })
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}
