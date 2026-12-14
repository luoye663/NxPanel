package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

func TestWriteDeclarativeTestFixture(t *testing.T) {
	input, output := t.TempDir(), t.TempDir()
	target := buildTarget{
		Target: nginxmodule.Target{OS: "alpine:3.21", Arch: "amd64", Runtime: "nginx", RuntimeVersion: "1.28.0", BinarySHA256: strings.Repeat("a", 64)},
	}
	targetRaw, _ := json.Marshal(target)
	if err := writeFiles(input, map[string][]byte{
		"geoip2/docker/target.json":                          targetRaw,
		"geoip2/docker/" + nginxmodule.Filename:              []byte("geoip2-so"),
		"legacy/fixture-http/docker/target.json":             targetRaw,
		"legacy/fixture-http/docker/ngx_http_test_module.so": []byte("legacy-fixture-so"),
		"fixture-http/docker/target.json":                    targetRaw,
		"fixture-http/docker/ngx_http_test_module.so":        []byte("fixture-so"),
	}); err != nil {
		t.Fatal(err)
	}
	defs := []moduleDefinition{
		{
			ID: nginxmodule.GeoIP2, Name: "GeoIP2", Description: "GeoIP2", Symbol: nginxmodule.Symbol, Version: "v3.4.0",
			RuntimeDeps: &nginxmodule.RuntimeDeps{SharedLib: "libmaxminddb.so", Packages: map[string][]string{"alpine": {"libmaxminddb"}}},
		},
		{
			ID: "fixture-http", Name: "Fixture", Description: "Fixture", Symbol: "ngx_http_test_module", Version: "v1.0.0",
		},
	}
	metaPath := filepath.Join(t.TempDir(), "catalog.json")
	metaRaw, _ := json.Marshal(defs)
	if err := os.WriteFile(metaPath, metaRaw, 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeTestFixture(input, output, metaPath, 9); err != nil {
		t.Fatal(err)
	}
	pubRaw, err := os.ReadFile(filepath.Join(output, "trust.pub"))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := nginxmodule.Keys(strings.TrimSpace(string(pubRaw)), "")
	if err != nil {
		t.Fatal(err)
	}
	catRaw, err := os.ReadFile(filepath.Join(output, "feed", nginxmodule.CatalogName))
	if err != nil {
		t.Fatal(err)
	}
	sigRaw, err := os.ReadFile(filepath.Join(output, "feed", nginxmodule.CatalogSigName))
	if err != nil {
		t.Fatal(err)
	}
	catalog, floor, err := nginxmodule.VerifyCatalog(catRaw, sigRaw, keys, nginxmodule.Floor{}, time.Now(), true)
	if err != nil || floor.Sequence != 9 || len(catalog.Modules) != 2 {
		t.Fatalf("unexpected fixture catalog: %+v %+v %v", catalog, floor, err)
	}
	if versions := catalog.Modules[1].Releases; len(versions) != 2 || versions[0].Assets[0].SHA256 == versions[1].Assets[0].SHA256 {
		t.Fatalf("expected 2 releases for fixture-http, got %d", len(catalog.Modules[1].Releases))
	}
}
