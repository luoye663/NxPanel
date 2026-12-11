package nginxmodule

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func keypair(t *testing.T, id string) (map[string]ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]ed25519.PublicKey{id: public}, private, id + ":" + base64.StdEncoding.EncodeToString(public)
}

func jsonBytes(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestCatalogTrustRollbackAndValidation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	pubKeys, priv, _ := keypair(t, "catalog-1")
	_, foreignPriv, _ := keypair(t, "catalog-1")
	digest := strings.Repeat("a", 64)
	catalog := Catalog{
		Version:   1,
		Sequence:  11,
		IssuedAt:  now.Add(-time.Hour),
		ExpiresAt: now.Add(time.Hour),
		Modules: []CatalogModule{
			{
				ID:          GeoIP2,
				Name:        "GeoIP2（HTTP）",
				Description: "使用 MaxMind MMDB 查询客户端国家或地区。",
				Repository:  "luoye663/NxPanel-NginxModel-GeoIP2",
				Symbol:      Symbol,
				RuntimeDeps: &RuntimeDeps{
					SharedLib: "libmaxminddb.so",
					Packages: map[string][]string{
						"debian": {"libmaxminddb0"},
						"ubuntu": {"libmaxminddb0"},
						"rocky":  {"libmaxminddb"},
						"alpine": {"libmaxminddb"},
					},
				},
				Releases: []CatalogRelease{
					{
						Tag:         "v3.4.1",
						PublishedAt: now.Add(-time.Minute),
						Source:      &SourceArchive{Name: SourceName(GeoIP2, digest), Size: 2048, SHA256: digest},
					},
				},
			},
		},
	}

	raw := jsonBytes(t, catalog)
	sig, err := SignCatalog(raw, "catalog-1", priv, false)
	if err != nil {
		t.Fatal(err)
	}
	// Verify digest-only signing produces identical single-line signature.
	digestSig, err := SignCatalogDigest(catalog.Sequence, fmt.Sprintf("%x", sha256.Sum256(raw)), "catalog-1", priv, false)
	if err != nil || digestSig != sig {
		t.Fatalf("digest signature mismatch: %q vs %q (%v)", digestSig, sig, err)
	}

	verified, floor, err := VerifyCatalog(raw, []byte(sig), pubKeys, Floor{}, now, false)
	if err != nil || floor.Sequence != 11 || len(verified.Modules) != 1 || verified.Modules[0].ID != GeoIP2 {
		t.Fatalf("unexpected catalog: %+v %+v %v", verified, floor, err)
	}
	if _, _, err := VerifyCatalog(raw, []byte(sig), pubKeys, floor, now, false); err != nil {
		t.Fatalf("same catalog failed idempotent verify: %v", err)
	}
	// Rollback & tampering checks
	catalog.Sequence = 10
	rbRaw := jsonBytes(t, catalog)
	rbSig, _ := SignCatalog(rbRaw, "catalog-1", priv, false)
	if _, _, err := VerifyCatalog(rbRaw, []byte(rbSig), pubKeys, floor, now, false); err == nil {
		t.Fatal("accepted catalog rollback")
	}
	// Same sequence with modified bytes
	modifiedRaw := append(append([]byte{}, raw...), '\n')
	modSig, _ := SignCatalog(modifiedRaw, "catalog-1", priv, false)
	if _, _, err := VerifyCatalog(modifiedRaw, []byte(modSig), pubKeys, floor, now, false); err == nil {
		t.Fatal("accepted modified catalog with same sequence")
	}
	// Test domain signature must not pass production verify
	testSig, _ := SignCatalog(raw, "catalog-1", priv, true)
	if _, _, err := VerifyCatalog(raw, []byte(testSig), pubKeys, Floor{}, now, false); err == nil {
		t.Fatal("accepted test domain catalog signature in production")
	}
	// Foreign key must not pass
	foreignSig, _ := SignCatalog(raw, "catalog-1", foreignPriv, false)
	if _, _, err := VerifyCatalog(raw, []byte(foreignSig), pubKeys, Floor{}, now, false); err == nil {
		t.Fatal("accepted foreign catalog signature")
	}
	// Production catalog must reject prebuilt assets
	catalog.Sequence = 12
	catalog.Modules[0].Releases[0].Assets = []Asset{{
		Module: GeoIP2, Version: "v3.4.1",
		Target: Target{OS: "debian:12", Arch: "amd64", Runtime: "nginx", RuntimeVersion: "1.28.0", BinarySHA256: digest},
		Name:   AssetName(GeoIP2, digest), Size: 1024, SHA256: digest,
	}}
	assetRaw := jsonBytes(t, catalog)
	if _, err := SignCatalog(assetRaw, "catalog-1", priv, false); err == nil {
		t.Fatal("production catalog accepted prebuilt asset")
	}
	if _, err := SignCatalog(assetRaw, "catalog-1", priv, true); err != nil {
		t.Fatalf("test catalog rejected prebuilt asset: %v", err)
	}
}

func TestRuntimeDepsValidation(t *testing.T) {
	valid := &RuntimeDeps{
		SharedLib: "libmaxminddb.so",
		Packages:  map[string][]string{"debian": {"libmaxminddb0"}, "alpine": {"libmaxminddb"}},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid deps rejected: %v", err)
	}
	invalidCases := []*RuntimeDeps{
		{SharedLib: "../evil.so", Packages: map[string][]string{"debian": {"libmaxminddb0"}}},
		{SharedLib: "libmaxminddb", Packages: map[string][]string{"debian": {"libmaxminddb0"}}},
		{SharedLib: "libmaxminddb.so", Packages: map[string][]string{}},
		{SharedLib: "libmaxminddb.so", Packages: map[string][]string{"debian": {"-oAcquire::evil=1"}}},
		{SharedLib: "libmaxminddb.so", Packages: map[string][]string{"debian": {"pkg;rm -rf /"}}},
		{SharedLib: "libmaxminddb.so", Packages: map[string][]string{"debian": {"a", "b", "c", "d", "e"}}},
		{SharedLib: "libmaxminddb.so", Packages: map[string][]string{"debian": {"libfoo", "libfoo"}}},
	}
	for _, tc := range invalidCases {
		if err := tc.Validate(); err == nil {
			t.Errorf("accepted invalid runtime deps: %+v", tc)
		}
	}
}

func TestFlexibleReleaseTagsValidation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	pubKeys, priv, _ := keypair(t, "catalog-1")
	digest := strings.Repeat("b", 64)
	validTags := []string{"v3.4", "3.4", "v3.4.0", "v1.0.0-r1", "1.2.3a", "release_2026.12"}
	for i, tag := range validTags {
		if !ValidTag(tag) {
			t.Errorf("ValidTag(%q) = false, want true", tag)
		}
		cat := Catalog{
			Version:   1,
			Sequence:  uint64(i + 1),
			IssuedAt:  now.Add(-time.Minute),
			ExpiresAt: now.Add(time.Hour),
			Modules: []CatalogModule{{
				ID: GeoIP2, Name: "GeoIP2", Description: "MMDB", Symbol: Symbol,
				Releases: []CatalogRelease{{
					Tag:         tag,
					PublishedAt: now,
					Source:      &SourceArchive{Name: SourceName(GeoIP2, digest), Size: 2048, SHA256: digest},
				}},
			}},
		}
		raw := jsonBytes(t, cat)
		sig, err := SignCatalog(raw, "catalog-1", priv, false)
		if err != nil {
			t.Fatalf("SignCatalog rejected valid tag %q: %v", tag, err)
		}
		if _, _, err := VerifyCatalog(raw, []byte(sig), pubKeys, Floor{}, now, false); err != nil {
			t.Fatalf("VerifyCatalog rejected valid tag %q: %v", tag, err)
		}
		cat.Modules[0].Releases[0].Assets = []Asset{{
			Module: GeoIP2, Version: tag,
			Target: Target{OS: "debian:12", Arch: "amd64", Runtime: "nginx", RuntimeVersion: "1.28.0", BinarySHA256: digest},
			Name:   AssetName(GeoIP2, digest), Size: 1024, SHA256: digest,
		}}
		testRaw := jsonBytes(t, cat)
		if _, err := SignCatalog(testRaw, "catalog-1", priv, true); err != nil {
			t.Fatalf("test SignCatalog rejected valid tag %q: %v", tag, err)
		}
	}
	invalidTags := []string{"", ".v1", "-v1", "v1..2", "foo/bar", "v1 0", "v1+build"}
	for _, tag := range invalidTags {
		if ValidTag(tag) {
			t.Errorf("ValidTag(%q) = true, want false", tag)
		}
		cat := Catalog{
			Version:   1,
			Sequence:  1,
			IssuedAt:  now.Add(-time.Minute),
			ExpiresAt: now.Add(time.Hour),
			Modules: []CatalogModule{{
				ID: GeoIP2, Name: "GeoIP2", Description: "MMDB", Symbol: Symbol,
				Releases: []CatalogRelease{{
					Tag:         tag,
					PublishedAt: now,
					Source:      &SourceArchive{Name: SourceName(GeoIP2, digest), Size: 2048, SHA256: digest},
				}},
			}},
		}
		if err := cat.Validate(false); err == nil {
			t.Errorf("Catalog.Validate accepted invalid tag %q", tag)
		}
	}
}
