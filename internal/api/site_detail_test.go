package api

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/luoye663/nxpanel/internal/db/repo"
)

func TestSiteDetailUsesOneConfigSnapshot(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "detail.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	const conf = "server { server_name detail.test; access_log /logs/new; error_log /logs/err; }\n"
	agent := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/files/read" {
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		fmt.Fprintf(w, `{"ok":true,"data":{"encoding":"base64","content_base64":%q}}`, base64.StdEncoding.EncodeToString([]byte(conf)))
	})}
	go agent.Serve(listener)
	t.Cleanup(func() { agent.Close() })
	s := newTestServerAtSocket(t, socket)
	sites := repo.NewSiteRepo(s.db)
	if err := sites.Create(&repo.Site{ID: "detail", PrimaryDomain: "detail.test", DomainsJSON: "[]", Status: "enabled", RootPath: "/srv", ConfigPath: "/detail", EnabledPath: "/detail", RewritePath: "/rewrite"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/a", "/z"} {
		if err := repo.NewProxyRepo(s.db).Create(&repo.SiteProxy{ID: path, SiteID: "detail", Name: path, LocationPath: path, Enabled: path == "/z", UpstreamURL: "http://localhost", CacheType: "nginx"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.NewSSLRepo(s.db).Upsert(&repo.SiteSSL{SiteID: "detail", Enabled: true, Mode: "existing_files", CertPath: "/a.crt", KeyPath: "/a.key"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.siteSvc.Get(t.Context(), "detail")
	if err != nil {
		t.Fatal(err)
	}
	if reads.Load() != 1 || got.ProxyEnabled || !got.SSLEnabled || len(got.MarkerStatus.Missing) == 0 || got.AccessLogPath != "/logs/new" {
		t.Fatalf("读取 %d 次，详情 %+v", reads.Load(), got)
	}
	saved, err := sites.GetByID("detail")
	if err != nil || saved.ErrorLogPath != "/logs/err" {
		t.Fatalf("日志路径未同步: %v %v", saved, err)
	}
}
