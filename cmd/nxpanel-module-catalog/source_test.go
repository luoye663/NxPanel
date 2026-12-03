package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

func TestSourceReleaseRequiresAuthorizedRepositoryKey(t *testing.T) {
	rootPublic, rootPrivate, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	modulePublic, modulePrivate, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NXPANEL_ROOT_PUBLIC_KEY", publicText("root", rootPublic))
	t.Setenv("NXPANEL_ROOT_SIGNING_KEY", "root:"+base64.StdEncoding.EncodeToString(rootPrivate.Seed()))
	t.Setenv("NXPANEL_MODULE_RELEASE_SIGNING_KEYS", "module:"+base64.StdEncoding.EncodeToString(modulePrivate.Seed()))
	entry := nginxmodule.IndexEntry{ID: nginxmodule.GeoIP2, Name: "GeoIP2", Description: "Country", Repository: "org/geoip", Symbol: nginxmodule.Symbol, Keys: publicText("module", modulePublic)}
	input, output := t.TempDir(), t.TempDir()
	digest := strings.Repeat("a", 64)
	manifest := nginxmodule.SourceManifest{Protocol: nginxmodule.SourceProtocol, ID: entry.ID, Symbol: entry.Symbol,
		Release: nginxmodule.Release{Repository: entry.Repository, Tag: "v1.0.0"}, Commit: strings.Repeat("a", 40),
		Recipes: []nginxmodule.Recipe{{Target: nginxmodule.Target{OS: "ubuntu:24.04", Arch: "amd64", Runtime: "nginx", RuntimeVersion: "1.27.5", BinarySHA256: digest},
			ConfigureSHA256: digest, Tools: []string{"cc", "make"}}}}
	writeJSON := func(name string, value any) string {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeFiles(input, map[string][]byte{name: body}); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(input, name)
	}
	archive := filepath.Join(input, "source.tar.gz")
	if err := os.WriteFile(archive, []byte("verified by CI build jobs"), 0600); err != nil {
		t.Fatal(err)
	}
	index := t.TempDir()
	if err := signIndex(writeJSON("modules.json", []nginxmodule.IndexEntry{entry}), index, "", 1); err != nil {
		t.Fatal(err)
	}
	if err := publishRelease(writeJSON("candidate.json", manifest), archive, index, output, false); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(output, nginxmodule.ManifestName))
	signature, _ := os.ReadFile(filepath.Join(output, nginxmodule.ManifestSig))
	if _, err := nginxmodule.VerifySource(raw, signature, entry, manifest.Release.Tag, false); err != nil {
		t.Fatal(err)
	}
	manifest.Release.Repository = "org/other"
	if err := publishRelease(writeJSON("candidate.json", manifest), archive, index, t.TempDir(), false); err == nil {
		t.Fatal("signed a release for a different repository")
	}
}
