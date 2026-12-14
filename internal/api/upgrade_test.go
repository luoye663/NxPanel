// api 包集成测试 — 升级检查触发端点
package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luoye663/nxpanel/internal/update"
	"github.com/luoye663/nxpanel/internal/upgrade"
)

// TestUpgradeCheckTriggerRequiresAuth 未认证调用 POST /system/upgrade/check 应返回 401。
func TestUpgradeCheckTriggerRequiresAuth(t *testing.T) {
	server := newTestServer(t)
	setupTestAdmin(t, server)

	req := httptest.NewRequest("POST", apiTestPath(server, "/system/upgrade/check"), nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("未认证应返回 401，实际 %d", rec.Code)
	}
}

func TestUpgradeMutationRoutesAndChannel(t *testing.T) {
	server := newTestServer(t)
	setupTestAdmin(t, server)
	csrf, session := parseLoginResponse(t, doLogin(server, "admin", "Test-password-123"))
	for _, endpoint := range []struct{ path, method, body string }{
		{"channel", http.MethodPut, `{"channel":"preview"}`},
		{"prepare", http.MethodPost, `{"version":"v2.0.0"}`},
		{"activate", http.MethodPost, `{"id":"id"}`},
		{"cancel", http.MethodPost, `{"id":"id"}`},
	} {
		request := func(authenticated, token bool) *httptest.ResponseRecorder {
			req := httptest.NewRequest(endpoint.method, apiTestPath(server, "/system/upgrade/"+endpoint.path), strings.NewReader(endpoint.body))
			if authenticated {
				req.AddCookie(&http.Cookie{Name: "openrest_session", Value: session})
			}
			if token {
				req.Header.Set("X-CSRF-Token", csrf)
			}
			res := httptest.NewRecorder()
			server.Handler().ServeHTTP(res, req)
			return res
		}
		if got := request(false, false).Code; got != http.StatusUnauthorized {
			t.Errorf("%s without a session: %d", endpoint.path, got)
		}
		if got := request(true, false).Code; got != http.StatusForbidden {
			t.Errorf("%s without CSRF: %d", endpoint.path, got)
		}
		if endpoint.path == "channel" {
			if got := request(true, true); got.Code != http.StatusOK {
				t.Errorf("channel change: %d %s", got.Code, got.Body)
			}
			if value, err := server.settingsRepo.Get(upgradeChannelKey); err != nil || value != "preview" {
				t.Errorf("channel not persisted: %q %v", value, err)
			}
		}
	}
}

// TestUpgradeCheckTriggerRequiresCSRF 缺少 CSRF token 的 POST 应被拦截。
func TestUpgradeCheckTriggerRequiresCSRF(t *testing.T) {
	server := newTestServer(t)
	setupTestAdmin(t, server)

	loginRec := doLogin(server, "admin", "Test-password-123")
	if loginRec.Code != http.StatusOK {
		t.Fatalf("登录应返回 200，实际 %d", loginRec.Code)
	}
	_, sessionCookie := parseLoginResponse(t, loginRec)

	req := httptest.NewRequest("POST", apiTestPath(server, "/system/upgrade/check"), nil)
	req.AddCookie(&http.Cookie{Name: "openrest_session", Value: sessionCookie})
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("缺少 CSRF token 的写操作应返回 403，实际 %d", rec.Code)
	}
}

// TestUpgradeCheckTriggerSuccess 带 CSRF 的认证请求应返回 200 与 UpgradeStatus 结构。
//
// 测试服务器 Upgrade 配置为零值（enabled=false），upgradeSvc 仍非 nil，
// CheckNow 走 disabled 分支直接返回缓存状态。
func TestUpgradeCheckTriggerSuccess(t *testing.T) {
	server := newTestServer(t)
	setupTestAdmin(t, server)

	loginRec := doLogin(server, "admin", "Test-password-123")
	if loginRec.Code != http.StatusOK {
		t.Fatalf("登录应返回 200，实际 %d", loginRec.Code)
	}
	csrfToken, sessionCookie := parseLoginResponse(t, loginRec)

	req := httptest.NewRequest("POST", apiTestPath(server, "/system/upgrade/check"), nil)
	req.AddCookie(&http.Cookie{Name: "openrest_session", Value: sessionCookie})
	req.Header.Set("X-CSRF-Token", csrfToken)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("带 CSRF 的认证请求应返回 200，实际 %d, body: %s", rec.Code, rec.Body.String())
	}

	var resp Response
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("解析响应失败：%v", err)
	}
	data, ok := resp.Data.(map[string]any)
	if !ok {
		t.Fatalf("响应 data 应为对象：%#v", resp.Data)
	}
	if _, ok := data["current_version"].(string); !ok {
		t.Errorf("响应应包含 current_version 字符串字段：%#v", data)
	}
	if data["has_upgrade"] != false {
		t.Errorf("测试服务器未配置升级检测，has_upgrade 应为 false：%#v", data)
	}
}

// TestUpgradeCheckGetAndPostBothMounted GET 与 POST 路由都应被挂载到受保护组。
func TestUpgradeCheckGetAndPostBothMounted(t *testing.T) {
	server := newTestServer(t)
	setupTestAdmin(t, server)

	loginRec := doLogin(server, "admin", "Test-password-123")
	if loginRec.Code != http.StatusOK {
		t.Fatalf("登录应返回 200，实际 %d", loginRec.Code)
	}
	csrfToken, sessionCookie := parseLoginResponse(t, loginRec)

	cases := []struct {
		method string
		path   string
	}{
		{"GET", "/system/upgrade"},
		{"POST", "/system/upgrade/check"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, apiTestPath(server, c.path), nil)
		req.AddCookie(&http.Cookie{Name: "openrest_session", Value: sessionCookie})
		if c.method == "POST" {
			req.Header.Set("X-CSRF-Token", csrfToken)
		}
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s %s 应返回 200，实际 %d, body: %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
}

func TestEnrichUpdateStatus_BlockReasons(t *testing.T) {
	server := newTestServer(t)

	// 1. 原本可安装，但运行期未配置更新目录 → 补充 updater_disabled 原因
	t.Setenv("NXPANEL_UPDATE_HOME", "")
	status := server.enrichUpdateStatus(context.Background(), &upgrade.UpgradeStatus{
		HasUpgrade: true,
		Available:  true,
	})
	if status.Available || status.InstallBlockCode != upgrade.BlockUpdaterDisabled || status.InstallBlockReason == "" {
		t.Fatalf("expected updater_disabled block reason, got %+v", status)
	}

	// 2. 更新器恢复连接后，原有的 updater_unavailable 应转为提示重新检查
	home, err := os.MkdirTemp("", "nxu-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	controlDir := filepath.Join(home, "update-control")
	if err := os.MkdirAll(controlDir, 0755); err != nil {
		t.Fatalf("mkdir update-control: %v", err)
	}
	listener, err := net.Listen("unix", filepath.Join(controlDir, "updater.sock"))
	if err != nil {
		t.Fatalf("listen updater.sock: %v", err)
	}
	mock := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(update.State{Phase: update.Idle})
	})}
	go func() { _ = mock.Serve(listener) }()
	t.Cleanup(func() {
		_ = mock.Close()
		_ = listener.Close()
	})
	t.Setenv("NXPANEL_UPDATE_HOME", home)

	recovered := server.enrichUpdateStatus(context.Background(), &upgrade.UpgradeStatus{
		HasUpgrade:         true,
		Available:          false,
		InstallBlockCode:   upgrade.BlockUpdaterUnavailable,
		InstallBlockReason: "old",
	})
	if !recovered.Managed || recovered.Available || recovered.InstallBlockCode != upgrade.BlockUpdaterRecheckRequired || recovered.InstallBlockReason == "" {
		t.Fatalf("expected updater_recheck_required after updater recovery, got %+v", recovered)
	}
}

func TestUpgradeDownloadStream(t *testing.T) {
	server := newTestServer(t)
	setupTestAdmin(t, server)
	_, session := parseLoginResponse(t, doLogin(server, "admin", "Test-password-123"))
	get := func(id string, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, apiTestPath(server, "/system/upgrade/downloads/"+id+"/stream"), nil)
		if auth {
			req.AddCookie(&http.Cookie{Name: "openrest_session", Value: session})
		}
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req)
		return w
	}
	stream := server.sseHub.CreateSnapshotStream("upgrade:attempt")
	stream.PublishData("old")
	stream.PublishDone("prepared")
	if w := get("attempt", false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", w.Code)
	}
	server.sseHub.CreateStream("another").PublishDone("private")
	if w := get("another", true); w.Code != http.StatusNotFound {
		t.Fatalf("unrelated stream: %d", w.Code)
	}
	w := get("attempt", true)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" || w.Body.String() != "data: prepared\n\ndata: [DONE]\n\n" || len(server.sseSlots) != 0 {
		t.Fatalf("replay: %d %q slots=%d", w.Code, w.Body.String(), len(server.sseSlots))
	}
}
