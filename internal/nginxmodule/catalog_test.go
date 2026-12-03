package nginxmodule

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func keypair(t *testing.T) (map[string]ed25519.PublicKey, map[string]ed25519.PrivateKey, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]ed25519.PublicKey{"test": public}, map[string]ed25519.PrivateKey{"test": private}, "test:" + base64.StdEncoding.EncodeToString(public)
}

func jsonBytes(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestIndexTrustAndRollback(t *testing.T) {
	roots, signers, rootKey := keypair(t)
	_, _, moduleKey := keypair(t)
	updateKeys, _, updateKey := keypair(t)
	entry := IndexEntry{ID: GeoIP2, Name: "GeoIP2", Description: "Country lookup", Repository: "org/geoip2", Symbol: Symbol, Keys: moduleKey}
	now := time.Now().UTC().Truncate(time.Second)
	sign := func(raw []byte, sequence uint64, test bool) IndexSignature {
		signed := IndexSignature{Sequence: sequence, IssuedAt: now, ExpiresAt: now.Add(IndexLifetime)}
		signed.Signatures = Sign(signed.Payload(raw), signers, IndexPurpose, test)
		return signed
	}
	verify := func(raw []byte, sequence uint64, floor Floor, test bool) ([]IndexEntry, Floor, error) {
		signed := sign(raw, sequence, test)
		return VerifyIndex(raw, jsonBytes(t, signed), roots, updateKeys, floor, false)
	}
	raw := jsonBytes(t, []IndexEntry{entry})
	entries, floor, err := verify(raw, 11, Floor{}, false)
	if err != nil || floor.Sequence != 11 || len(entries) != 1 || entries[0] != entry {
		t.Fatalf("unexpected index: %+v %+v %v", entries, floor, err)
	}
	if _, _, err := verify(raw, 11, floor, false); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		name     string
		raw      []byte
		sequence uint64
		test     bool
	}{
		{"rollback", raw, 10, false},
		{"same sequence changed", append(append([]byte{}, raw...), '\n'), 11, false},
		{"test domain", raw, 12, true},
		{"missing array", []byte("null"), 12, false},
	} {
		t.Run(check.name, func(t *testing.T) {
			if _, _, err := verify(check.raw, check.sequence, floor, check.test); err == nil {
				t.Fatal("accepted invalid index")
			}
		})
	}
	signed := sign(raw, 12, false)
	signed.Sequence++
	if _, _, err := VerifyIndex(raw, jsonBytes(t, signed), roots, updateKeys, floor, false); err == nil {
		t.Fatal("signature did not bind the index sequence")
	}
	signed = sign(raw, 12, false)
	signed.ExpiresAt = signed.ExpiresAt.Add(-time.Second)
	if _, _, err := VerifyIndex(raw, jsonBytes(t, signed), roots, updateKeys, floor, false); err == nil {
		t.Fatal("signature did not bind the expiration")
	}
	_, _, otherKey := keypair(t)
	other := IndexEntry{ID: "other", Name: "Other", Description: "Other module", Repository: "org/other", Symbol: "ngx_http_other_module", Keys: otherKey}
	for _, changed := range []IndexEntry{
		{ID: entry.ID, Name: other.Name, Description: other.Description, Repository: other.Repository, Symbol: other.Symbol, Keys: other.Keys},
		{ID: other.ID, Name: other.Name, Description: other.Description, Repository: "Org/GeoIP2", Symbol: other.Symbol, Keys: other.Keys},
		{ID: other.ID, Name: other.Name, Description: other.Description, Repository: other.Repository, Symbol: other.Symbol, Keys: moduleKey},
		{ID: other.ID, Name: other.Name, Description: other.Description, Repository: other.Repository, Symbol: other.Symbol, Keys: rootKey},
		{ID: other.ID, Name: other.Name, Description: other.Description, Repository: other.Repository, Symbol: other.Symbol, Keys: updateKey},
	} {
		if _, _, err := verify(jsonBytes(t, []IndexEntry{entry, changed}), 12, floor, false); err == nil {
			t.Fatalf("accepted invalid authority: %+v", changed)
		}
	}
	if entries, next, err := verify([]byte("[]"), 12, floor, false); err != nil || len(entries) != 0 || next.Sequence != 12 {
		t.Fatalf("could not revoke all modules: %+v %+v %v", entries, next, err)
	}
}

func TestReleaseTrustAndCompatibility(t *testing.T) {
	_, signers, publicKey := keypair(t)
	_, foreign, foreignKey := keypair(t)
	entry := IndexEntry{ID: GeoIP2, Name: "GeoIP2", Description: "Country lookup", Repository: "org/geoip2", Symbol: Symbol, Keys: publicKey}
	release := Release{Repository: entry.Repository, Tag: "v2.0.0"}
	digest := strings.Repeat("a", 64)
	target := Target{OS: "debian:12", Arch: "amd64", Runtime: "nginx", RuntimeVersion: "1.28.0", BinarySHA256: strings.Repeat("b", 64)}
	recipe := Recipe{Target: target, ConfigureSHA256: digest, Tools: []string{"cc", "make"}}
	alpine := recipe
	alpine.Target.OS = "alpine:3.21"
	alpine.Target.BinarySHA256 = strings.Repeat("c", 64)
	original := SourceManifest{Protocol: SourceProtocol, ID: entry.ID, Symbol: entry.Symbol, Release: release,
		Commit: strings.Repeat("a", 40), Source: SourceAsset{Size: 1024, SHA256: digest}, Recipes: []Recipe{recipe, alpine}}
	verify := func(manifest SourceManifest, accepted IndexEntry, tag string, keys map[string]ed25519.PrivateKey, purpose string, test bool) (SourceManifest, error) {
		raw := jsonBytes(t, manifest)
		return VerifySource(raw, jsonBytes(t, Sign(raw, keys, purpose, test)), accepted, tag, false)
	}
	verified, err := verify(original, entry, release.Tag, signers, SourcePurpose, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range original.Recipes {
		if matched, ok := verified.Match(expected.Target, digest); !ok || matched.Target != expected.Target {
			t.Fatalf("unexpected matching recipe for %s: %+v", expected.Target.OS, matched)
		}
	}
	wrongAlpineBinary := alpine.Target
	wrongAlpineBinary.BinarySHA256 = target.BinarySHA256
	if _, ok := verified.Match(wrongAlpineBinary, digest); ok {
		t.Fatal("accepted the other distribution's binary fingerprint")
	}
	if _, ok := verified.Match(target, strings.Repeat("d", 64)); ok {
		t.Fatal("accepted a different configure fingerprint")
	}
	for _, change := range []func(*Target){
		func(target *Target) { target.Arch = "arm64" }, func(target *Target) { target.OS = "ubuntu:24.04" },
		func(target *Target) { target.BinarySHA256 = digest }, func(target *Target) { target.RuntimeVersion += ".1" },
		func(target *Target) { target.Runtime = "openresty" },
	} {
		probe := target
		change(&probe)
		if _, ok := verified.Match(probe, digest); ok {
			t.Fatalf("accepted an incompatible build: %+v", probe)
		}
	}
	for _, change := range []func(*SourceManifest){
		func(value *SourceManifest) { value.Release.Repository = "org/other" },
		func(value *SourceManifest) { value.Release.Tag = "v1.0.0" },
		func(value *SourceManifest) { value.Commit = "main" },
		func(value *SourceManifest) { value.Recipes = append(value.Recipes, value.Recipes[0]) },
		func(value *SourceManifest) { value.Recipes[0].Tools = []string{"../cc", "make"} },
		func(value *SourceManifest) { value.Source.Size = MaxSource + 1 },
	} {
		probe := original
		probe.Recipes = []Recipe{recipe}
		change(&probe)
		if _, err := verify(probe, entry, release.Tag, signers, SourcePurpose, false); err == nil {
			t.Fatalf("accepted invalid manifest: %+v", probe)
		}
	}
	for _, signatures := range []map[string]string{
		Sign(jsonBytes(t, original), foreign, SourcePurpose, false),
		Sign(jsonBytes(t, original), signers, IndexPurpose, false),
		Sign(jsonBytes(t, original), signers, SourcePurpose, true),
	} {
		if _, err := VerifySource(jsonBytes(t, original), jsonBytes(t, signatures), entry, release.Tag, false); err == nil {
			t.Fatal("accepted untrusted release signature")
		}
	}
	history := original
	history.Release.Tag = "v1.0.0"
	if _, err := verify(history, entry, history.Release.Tag, signers, SourcePurpose, false); err != nil {
		t.Fatalf("verified new release prevents explicit historical choice: %v", err)
	}
	entry.Keys = foreignKey
	if _, err := verify(history, entry, history.Release.Tag, signers, SourcePurpose, false); err == nil {
		t.Fatal("historical release still verifies after the key was removed")
	}
}
