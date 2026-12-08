package nginxmodule

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSignedBuildBindsSourceReleaseAndTarget(t *testing.T) {
	_, buildPriv, buildKey := keypair(t, "build-1")
	_, _, otherKey := keypair(t, "other-1")
	digest := strings.Repeat("a", 64)
	module := CatalogModule{
		ID:          GeoIP2,
		Name:        "GeoIP2（HTTP）",
		Description: "GeoIP2",
		Repository:  "example/geoip2",
		Symbol:      Symbol,
	}
	release := CatalogRelease{
		Tag:         "v3.4.0",
		PublishedAt: time.Now().UTC(),
		Source:      &SourceArchive{Name: SourceName(module.ID, digest), Size: 5, SHA256: digest},
	}
	request := BuildRequest{
		ID:             module.ID,
		Tag:            release.Tag,
		SourceSHA256:   digest,
		Target:         Target{OS: "ubuntu:24.04", Arch: "amd64", Runtime: "nginx", RuntimeVersion: "1.30.7", BinarySHA256: digest},
		PackageVersion: "1.30.7-1~noble",
	}
	result := BuildResult{
		Request: request,
		Asset:   Asset{Module: module.ID, Version: request.Tag, Target: request.Target, Name: AssetName(module.ID, digest), SHA256: digest, Size: 1024},
	}
	body := jsonBytes(t, result)
	signed := SignedBuild{
		Result:    body,
		Signature: jsonBytes(t, Sign(body, map[string]ed25519.PrivateKey{"build-1": buildPriv}, BuildPurpose, false)),
	}
	if got, err := signed.Verify(module, release, buildKey); err != nil || got.Request != request {
		t.Fatalf("verify: %+v %v", got, err)
	}
	if _, err := signed.Verify(module, release, otherKey); err == nil {
		t.Fatal("unrelated key verified a build")
	}
	otherRelease := release
	otherRelease.Source = &SourceArchive{Name: SourceName(module.ID, strings.Repeat("b", 64)), Size: 5, SHA256: strings.Repeat("b", 64)}
	if _, err := signed.Verify(module, otherRelease, buildKey); err == nil {
		t.Fatal("signature not bound to source archive digest")
	}
	result.Asset.Target.RuntimeVersion = "1.30.8"
	modified, _ := json.Marshal(result)
	signed.Result = modified
	if _, err := signed.Verify(module, release, buildKey); err == nil {
		t.Fatal("tampered target was accepted")
	}
}
