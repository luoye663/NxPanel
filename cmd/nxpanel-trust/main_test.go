package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

func TestRunSignCatalogPipeAndOfflineDigestMatch(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "signing.key")
	if err := os.WriteFile(keyPath, []byte("catalog-1:"+base64.StdEncoding.EncodeToString(priv.Seed())+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	srcSHA := strings.Repeat("a", 64)
	catalog := nginxmodule.Catalog{
		Version:   1,
		Sequence:  3,
		IssuedAt:  now.Add(-time.Minute),
		ExpiresAt: now.Add(time.Hour),
		Modules: []nginxmodule.CatalogModule{
			{
				ID:          nginxmodule.GeoIP2,
				Name:        "GeoIP2（HTTP）",
				Description: "MaxMind MMDB",
				Repository:  "luoye663/NxPanel-NginxModel-GeoIP2",
				Symbol:      nginxmodule.Symbol,
				RuntimeDeps: &nginxmodule.RuntimeDeps{
					SharedLib: "libmaxminddb.so",
					Packages:  map[string][]string{"debian": {"libmaxminddb0"}},
				},
				Releases: []nginxmodule.CatalogRelease{
					{
						Tag:         "v3.4.1",
						PublishedAt: now,
						Source:      &nginxmodule.SourceArchive{Name: nginxmodule.SourceName(nginxmodule.GeoIP2, srcSHA), Size: 512, SHA256: srcSHA},
					},
				},
			},
		},
	}
	raw, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	sig, summary, err := runSignCatalog(keyPath, "", bytes.NewReader(raw), 0, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sig, "catalog-1:") || !strings.Contains(summary, "libmaxminddb0") || !strings.Contains(summary, "v3.4.1") {
		t.Fatalf("unexpected sign output: sig=%q summary=%q", sig, summary)
	}
	offlineSig, _, err := runSignCatalog(keyPath, "", nil, catalog.Sequence, fmt.Sprintf("%x", sha256.Sum256(raw)), false)
	if err != nil || offlineSig != sig {
		t.Fatalf("offline digest sig mismatch: %q vs %q (%v)", offlineSig, sig, err)
	}
	if _, _, err := nginxmodule.VerifyCatalog(raw, []byte(sig), map[string]ed25519.PublicKey{"catalog-1": pub}, nginxmodule.Floor{}, now, false); err != nil {
		t.Fatalf("signature did not verify: %v", err)
	}
}
