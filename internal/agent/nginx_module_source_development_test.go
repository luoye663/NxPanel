//go:build module_dev

package agent

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

func TestDevelopmentModuleSourceConstraints(t *testing.T) {
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key := "fixture:" + base64.StdEncoding.EncodeToString(public)
	local := "http://127.0.0.1:18081/sub/" + nginxmodule.CatalogName
	alias := "http://module-feed/" + nginxmodule.CatalogName
	for _, test := range []struct {
		feed, key string
		container bool
		wantErr   bool
	}{
		{local, key, false, false}, {alias, key, true, false}, {"http://[::1]/" + nginxmodule.CatalogName, key, false, false},
		{alias, key, false, true}, {local, "", false, true}, {"", key, false, true}, {local, "wrong", false, true},
		{"http://host.invalid/" + nginxmodule.CatalogName, key, true, true},
		{"http://user@127.0.0.1/" + nginxmodule.CatalogName, key, false, true},
		{"http://127.0.0.1/../" + nginxmodule.CatalogName, key, false, true},
		{local + "?test", key, false, true}, {local + "#test", key, false, true},
	} {
		source := parseModuleSource(test.feed, test.key, test.container)
		if !source.test || !source.fixture || (source.err != nil) != test.wantErr || source.stateDir() != moduleTestStateDir {
			t.Errorf("unexpected settings for %q: %v", test.feed, source.err)
		}
	}
	if source := parseModuleSource("", "", false); source.test || source.stateDir() != moduleStateDir || source.err != nil {
		t.Fatal("test mode is not opt-in")
	}
	if source := parseModuleSource(local, key, false); source.base != "http://127.0.0.1:18081/sub/" {
		t.Fatalf("test assets not fetched beside catalog: %q", source.base)
	}

	// Local builder store test mode
	store := parseTestStoreSource("http://127.0.0.1:8080", key, false)
	if !store.test || store.fixture || store.err != nil || store.base != "http://127.0.0.1:8080/v1/" || store.rootKey != key {
		t.Fatalf("unexpected test store source: %+v", store)
	}
	if bad := parseTestStoreSource("http://example.com:8080", key, false); bad.err == nil {
		t.Fatal("accepted non-loopback test store")
	}
}

func TestDevelopmentModuleFetchDoesNotFollowRedirects(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/"+nginxmodule.CatalogName {
			http.Redirect(w, r, "/target", http.StatusFound)
			return
		}
		t.Errorf("unexpected HTTP request: %s", r.URL.Path)
		_, _ = fmt.Fprint(w, "not a directory")
	}))
	defer fixture.Close()
	source := moduleSource{test: true, fixture: true, base: fixture.URL + "/"}
	if _, err := source.fetch(t.Context(), nginxmodule.CatalogName, nginxmodule.MaxCatalog); err == nil {
		t.Fatal("accepted a redirected module catalog")
	}
}

func TestDevelopmentFallbackUninstallConstraints(t *testing.T) {
	digest := strings.Repeat("a", 64)
	otherDigest := strings.Repeat("b", 64)
	target := nginxmodule.Target{OS: "ubuntu:24.04", Arch: "amd64", Runtime: "nginx", RuntimeVersion: "1.28.0", BinarySHA256: otherDigest}
	sentinel := errors.New("已安装模块的卸载凭据无法读取")

	testStore := moduleSource{test: true}
	official := moduleSource{}
	fixture := moduleSource{test: true, fixture: true}

	// Official and fixture sources must never bypass receipt verification.
	for _, tc := range []struct {
		name   string
		source moduleSource
	}{
		{"official", official},
		{"fixture", fixture},
	} {
		offer := moduleOffer{
			module:  nginxmodule.GeoIP2Module(),
			managed: managedModule{path: tc.source.assetPath(nginxmodule.GeoIP2, digest), symbol: nginxmodule.Symbol, fragment: []byte("frag")},
		}
		if _, err := buildDevFallbackUninstallOffer(tc.source, &offer, target, digest, sentinel); !errors.Is(err, sentinel) {
			t.Fatalf("%s source unexpectedly allowed dev fallback uninstall: %v", tc.name, err)
		}
	}

	// Mismatched digest or unmanaged path must be rejected even for test store.
	badOffer := moduleOffer{
		module:  nginxmodule.GeoIP2Module(),
		managed: managedModule{path: testStore.assetPath(nginxmodule.GeoIP2, digest), symbol: nginxmodule.Symbol, fragment: []byte("frag")},
	}
	if _, err := buildDevFallbackUninstallOffer(testStore, &badOffer, target, otherDigest, sentinel); !errors.Is(err, sentinel) {
		t.Fatalf("accepted mismatched digest in dev fallback uninstall: %v", err)
	}

	// Valid non-fixture test store fragment succeeds and builds deterministic uninstall identity.
	validOffer := moduleOffer{
		module:  nginxmodule.GeoIP2Module(),
		managed: managedModule{path: testStore.assetPath(nginxmodule.GeoIP2, digest), symbol: nginxmodule.Symbol, fragment: []byte("frag")},
	}
	reason, err := buildDevFallbackUninstallOffer(testStore, &validOffer, target, digest, sentinel)
	if err != nil {
		t.Fatalf("expected dev fallback uninstall to succeed: %v", err)
	}
	if !strings.Contains(reason, "非生产模式") || validOffer.asset.SHA256 != digest || validOffer.path != validOffer.managed.path || validOffer.target != target || !strings.HasPrefix(validOffer.identity, "dev-uninstall geoip2 "+digest+" ") {
		t.Fatalf("unexpected fallback uninstall offer: reason=%q offer=%+v", reason, validOffer)
	}

	// Cross-source detection never runs in reverse (test -> official) or with modified markers.
	if _, _, ok := devCrossSourceManaged(testStore, moduleRuntime{conf: []byte(official.includeBlock() + "events {}\n")}); ok {
		t.Fatal("allowed reverse cross-source lookup from test to official")
	}
	if _, _, ok := devCrossSourceManaged(official, moduleRuntime{conf: []byte(testStore.includeBlock() + testStore.includeBlock() + "events {}\n")}); ok {
		t.Fatal("allowed duplicate marker in cross-source lookup")
	}
}
