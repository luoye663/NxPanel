package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/luoye663/nxpanel/internal/db/repo"
)

func listFixture(t testing.TB, n int) *Server {
	t.Helper()
	s := newTestServerAtSocket(t, "/tmp/test.sock")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sites, certs := repo.NewSiteRepo(s.db), repo.NewCertificateRepo(s.db)
	proxies, rules := repo.NewProxyRepo(s.db), repo.NewAuthRuleRepo(s.db)
	check(repo.NewAuthAccountRepo(s.db).Create(&repo.AuthAccount{ID: "shared", Scope: "global", Username: "shared", Enabled: true}))
	for i := 0; i < n; i++ {
		id := fmt.Sprint(i)
		check(sites.Create(&repo.Site{ID: id, PrimaryDomain: id + ".test", DomainsJSON: "[]", Status: "enabled", RewritePath: "/rewrite" + id, ConfigPath: "/" + id, EnabledPath: "/" + id}))
		check(certs.Create(&repo.Certificate{ID: id, Name: id, DomainsJSON: "[]", CertSHA256: id, CertPath: "/cert/" + id, KeyPath: "/key/" + id}))
		check(repo.NewSSLRepo(s.db).Upsert(&repo.SiteSSL{SiteID: id, Mode: "from_store", CertPath: "/cert/" + id, KeyPath: "/key/" + id, CertSHA256: id, CertStoreID: &id}))
		check(proxies.Create(&repo.SiteProxy{ID: id, SiteID: "0", Name: id, LocationPath: "/" + id, UpstreamURL: "http://localhost", CacheType: "nginx", AuthEnabled: true}))
		check(rules.Create(&repo.SiteAuthRule{ID: id, SiteID: "0", Name: id, Path: "/" + id}))
		check(proxies.SetAccountIDs(id, []string{"shared"}))
		check(rules.SetAccountIDs(id, []string{"shared"}))
	}
	return s
}

func BenchmarkRelatedLists(b *testing.B) {
	for _, n := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := listFixture(b, n)
			b.Run("cert", func(b *testing.B) {
				for b.Loop() {
					v, err := s.sslSvc.ListStoreCertificates()
					if err != nil || len(v) != n {
						b.Fatal(err)
					}
				}
			})
			b.Run("proxy", func(b *testing.B) {
				for b.Loop() {
					v, err := s.proxySvc.List("0")
					if err != nil || len(v) != n {
						b.Fatal(err)
					}
				}
			})
			b.Run("rule", func(b *testing.B) {
				for b.Loop() {
					v, err := s.accessLimitSvc.ListAuthRules("0")
					if err != nil || len(v) != n {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

func TestRelatedLists(t *testing.T) {
	s := listFixture(t, 3)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// 同时命中多个关联条件只显示一次，单独命中路径或指纹也要保留。
	must(repo.NewSSLRepo(s.db).Upsert(&repo.SiteSSL{SiteID: "1", Mode: "existing_files", CertPath: "/cert/0", KeyPath: "/key/2", CertSHA256: "0"}))
	certs, err := s.sslSvc.ListStoreCertificates()
	must(err)
	if len(certs) != 3 {
		t.Fatal(len(certs))
	}
	for _, c := range certs {
		want, err := repo.NewCertificateRepo(s.db).AssociatedSites(c.ID)
		must(err)
		if c.AssociatedSites == nil || !slices.Equal(c.AssociatedSites, want) {
			t.Fatalf("%s: %+v want %+v", c.ID, c.AssociatedSites, want)
		}
	}
	must(repo.NewAuthAccountRepo(s.db).Create(&repo.AuthAccount{ID: "z", Username: "admin", SiteID: "0", Scope: "site"}))
	for _, set := range []func(string, []string) error{repo.NewProxyRepo(s.db).SetAccountIDs, repo.NewAuthRuleRepo(s.db).SetAccountIDs} {
		must(set("0", []string{"shared", "z"}))
		must(set("1", nil))
	}
	proxies, err := s.proxySvc.List("0")
	must(err)
	rules, err := s.accessLimitSvc.ListAuthRules("0")
	must(err)
	want := map[string][]string{"0": {"z", "shared"}, "1": {}, "2": {"shared"}}
	if len(proxies) != 3 || len(rules) != 3 {
		t.Fatal("关联查询丢失记录")
	}
	for _, p := range proxies {
		if p.AuthAccountIDs == nil || !slices.Equal(p.AuthAccountIDs, want[p.ID]) {
			t.Fatalf("proxy %s: %v", p.ID, p.AuthAccountIDs)
		}
	}
	for _, r := range rules {
		if r.AccountIDs == nil || !slices.Equal(r.AccountIDs, want[r.ID]) {
			t.Fatalf("rule %s: %v", r.ID, r.AccountIDs)
		}
	}
}
