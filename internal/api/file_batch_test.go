package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luoye663/nxpanel/internal/agent"
	"github.com/luoye663/nxpanel/internal/agentclient"
	"github.com/luoye663/nxpanel/internal/agentproto"
	"github.com/luoye663/nxpanel/internal/app"
)

func newBatchFileServer(t testing.TB, root string) *Server {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "a.sock")
	cfg := &app.Config{DataDir: root, Agent: app.AgentConfig{Token: "test-batch", SocketPath: socket}}
	a, err := agent.NewTrialServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.SetPolicyForTest(agent.NewPathPolicy([]string{root}))
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: a.Handler()}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	s := newFileTestServer(t, socket)
	s.agentClient = agentclient.NewWithDefaults(socket, cfg.Agent.Token)
	return s
}

func TestFileBatchRoutesAndAudit(t *testing.T) {
	root := t.TempDir()
	s := newBatchFileServer(t, root)
	setupTestAdmin(t, s)
	csrf, cookie := parseLoginResponse(t, doLogin(s, "admin", "Test-password-123"))
	post := func(route, body, token string, status int) string {
		t.Helper()
		r := httptest.NewRequest("POST", apiTestPath(s, route), strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "openrest_session", Value: cookie})
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d %s", route, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	for _, tc := range []struct{ prefix, target, id string }{{"/files", "file_global", "global"}, {"/sites/example/files", "site", "example"}} {
		dir := filepath.Join(root, tc.id)
		dest := dir + "/dest"
		if err := os.MkdirAll(dest, 0700); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{dir + "/a", dir + "/b", dest + "/b"} {
			if err := os.WriteFile(p, []byte(p), 0600); err != nil {
				t.Fatal(err)
			}
		}
		move := tc.prefix + "/move-batch"
		body := fmt.Sprintf(`{"paths":[%q,%q],"dest_dir":%q}`, dir+"/a", dir+"/b", dest)
		post(move, body, "", 403)
		post(move, body+"{}", csrf, 400)
		post(move, strings.Replace(body, "paths", "unknown", 1), csrf, 400)
		result := post(move, body, csrf, 200)
		if !strings.Contains(result, `"status":"success"`) || !strings.Contains(result, `"status":"conflict"`) {
			t.Fatal(result)
		}
		var count int
		if err := s.db.QueryRow("SELECT count(*) FROM operations WHERE action = 'file.move' AND target_type = ? AND target_id = ?", tc.target, tc.id).Scan(&count); err != nil || count != 1 {
			t.Fatal(err, count)
		}
		op, err := s.opRepo.LatestByActions(t.Context(), tc.target, "file.move")
		if err != nil || op == nil || op.RequestID == "" || !strings.Contains(op.Message, "b [conflict]") {
			t.Fatalf("op=%+v err=%v", op, err)
		}
		overwrite := fmt.Sprintf(`{"paths":[%q],"dest_dir":%q,"overwrite":true}`, dir+"/b", dest)
		post(move, overwrite, csrf, 200)
		if content, err := os.ReadFile(dest + "/b"); err != nil || string(content) != dir+"/b" {
			t.Fatal(err, string(content))
		}
		if err := s.agentClient.FilesCompress(t.Context(), []string{dest + "/a"}, dir+"/a.zip", "zip"); err != nil {
			t.Fatal(err)
		}
		result = post(tc.prefix+"/extract-batch", fmt.Sprintf(`{"paths":[%q,%q],"dest_dir":%q}`, dir+"/missing.zip", dir+"/a.zip", dest), csrf, 200)
		if !strings.Contains(result, `"status":"failed"`) || !strings.Contains(result, dest+"/a (2)") {
			t.Fatal(result)
		}
		if content, err := os.ReadFile(dest + "/a (2)/a"); err != nil || string(content) != dir+"/a" {
			t.Fatal(err, string(content))
		}
	}
}

// 对照同一组 32 MiB、512 个文件，计时包含 API handler、Unix Socket、Agent 和 SQLite 审计。
func BenchmarkFilePaste(b *testing.B) {
	for _, n := range []int{4, 512} {
		for _, size := range []int{1, agentproto.MaxMoveBatch} {
			b.Run(fmt.Sprintf("dirs%d/batch%d", n, size), func(b *testing.B) {
				root := b.TempDir()
				s := newBatchFileServer(b, root)
				src, dst := root+"/src", root+"/dst"
				if err := os.Mkdir(dst, 0700); err != nil {
					b.Fatal(err)
				}
				data := make([]byte, 64<<10)
				names := make([]string, n)
				for i := range names {
					names[i] = fmt.Sprint(i)
					dir := filepath.Join(src, names[i])
					if err := os.MkdirAll(dir, 0700); err != nil {
						b.Fatal(err)
					}
					for j := 0; j < 512/n; j++ {
						if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(j)), data, 0600); err != nil {
							b.Fatal(err)
						}
					}
				}
				requests := 0
				for b.Loop() {
					for offset := 0; offset < n; offset += size {
						handler := s.handleFilesMove
						var req any = map[string]string{"source": filepath.Join(src, names[offset]), "destination": filepath.Join(dst, names[offset])}
						if size > 1 {
							handler = s.handleFilesMoveBatch
							paths := make([]string, 0, size)
							for _, name := range names[offset:min(offset+size, n)] {
								paths = append(paths, filepath.Join(src, name))
							}
							req = agentproto.FilesBatchRequest{Paths: paths, DestDir: dst}
						}
						body, err := json.Marshal(req)
						if err != nil {
							b.Fatal(err)
						}
						w := httptest.NewRecorder()
						handler(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
						if w.Code != 200 || size > 1 && bytes.Count(w.Body.Bytes(), []byte(`"status":"success"`)) != min(n-offset, size) {
							b.Fatal(w.Body.String())
						}
						requests++
					}
					src, dst = dst, src
				}
				var audits int
				if err := s.db.QueryRow("SELECT count(*) FROM operations WHERE action = 'file.move'").Scan(&audits); err != nil || audits != requests {
					b.Fatal(err, audits, requests)
				}
				b.ReportMetric(float64(requests)/float64(b.N), "requests/op")
				b.ReportMetric(float64(audits)/float64(b.N), "audits/op")
			})
		}
	}
}
