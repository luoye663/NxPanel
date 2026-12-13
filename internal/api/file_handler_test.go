package api

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luoye663/nxpanel/internal/db/repo"
)

func newFileTestServer(t testing.TB, socket string) *Server {
	t.Helper()
	s := newTestServerAtSocket(t, socket)
	if err := repo.NewSiteRepo(s.db).Create(&repo.Site{ID: "example", PrimaryDomain: "example.com", DomainsJSON: "[]", Status: "enabled", RootPath: "/www/example"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func BenchmarkFileSiteRoot(b *testing.B) {
	s := newFileTestServer(b, "/tmp/test.sock")
	b.ReportAllocs()
	for b.Loop() {
		if path := s.siteSvc.RootPath(b.Context(), "example"); path != "/www/example" {
			b.Fatal(path)
		}
	}
}

func TestFileRouteScopes(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "agent.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	agent := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/files/list", "/internal/v1/files/write":
			fmt.Fprint(w, `{"ok":true,"data":{"entries":[]}}`)
		case "/internal/v1/files/read":
			fmt.Fprint(w, `{"ok":false,"error":"路径不在白名单"}`)
		default:
			http.NotFound(w, r)
		}
	})}
	t.Cleanup(func() { agent.Close() })
	go agent.Serve(listener)
	s := newFileTestServer(t, socket)
	setupTestAdmin(t, s)
	csrf, cookie := parseLoginResponse(t, doLogin(s, "admin", "Test-password-123"))

	request := func(method, path, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, apiTestPath(s, path), strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "openrest_session", Value: cookie})
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	request("GET", "/files/list", "", 400)
	request("GET", "/sites/missing/files", "", 404)
	if body := request("GET", "/sites/example/files", "", 200); !strings.Contains(body, `"path":"/www/example"`) {
		t.Fatal(body)
	}
	request("GET", "/files/read?path=/outside", "", 500)
	if body := request("GET", "/sites/example/files/read?path=/outside", "", 403); !strings.Contains(body, "allowed_config") {
		t.Fatal(body)
	}
	for _, tc := range []struct{ prefix, target, id string }{{"/files", "file_global", "global"}, {"/sites/example/files", "site", "example"}} {
		request("POST", tc.prefix+"/write", `{"path":"/www/file","content_base64":"YQ=="}`, 200)
		op, err := s.opRepo.LatestByActions(t.Context(), tc.target, "file.write")
		if err != nil || op == nil || op.TargetID != tc.id || op.Message != "/www/file" || op.RequestID == "" {
			t.Fatalf("%s: %+v %v", tc.prefix, op, err)
		}
	}
}
