package agent

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
	"github.com/luoye663/nxpanel/internal/trust"
)

type moduleTestTransport func(*http.Request) (*http.Response, error)

func (transport moduleTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestRootPolicyAndCatalogVerificationAndBuildTrust(t *testing.T) {
	keyPair := func(id string) (string, ed25519.PrivateKey) {
		t.Helper()
		public, private, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		return id + ":" + base64.StdEncoding.EncodeToString(public), private
	}
	root, rootPrivate := keyPair("root")
	catalogKey, catalogPrivate := keyPair("catalog-1")
	buildKey, buildPrivate := keyPair("build-1")
	oldRoot, oldClient := trust.RootPublicKey, moduleCatalogClient
	trust.RootPublicKey = root
	t.Cleanup(func() { trust.RootPublicKey, moduleCatalogClient = oldRoot, oldClient })

	now := time.Now().UTC().Truncate(time.Second)
	policy := trust.Policy{
		Version:   1,
		Sequence:  1,
		IssuedAt:  now.Add(-time.Hour),
		ExpiresAt: now.Add(time.Hour),
		Catalog:   catalogKey,
		Build:     buildKey,
	}
	sourceDigest := strings.Repeat("a", 64)
	catalog := nginxmodule.Catalog{
		Version:   1,
		Sequence:  1,
		IssuedAt:  now.Add(-time.Hour),
		ExpiresAt: now.Add(time.Hour),
		Modules: []nginxmodule.CatalogModule{
			{
				ID:          nginxmodule.GeoIP2,
				Name:        "GeoIP2",
				Description: "GeoIP2 module",
				Repository:  "official/geoip2",
				Symbol:      nginxmodule.Symbol,
				RuntimeDeps: &nginxmodule.RuntimeDeps{
					SharedLib: "libmaxminddb.so",
					Packages:  map[string][]string{"debian": {"libmaxminddb0"}},
				},
				Releases: []nginxmodule.CatalogRelease{
					{
						Tag:         "v3.4.0",
						PublishedAt: now.Add(-time.Minute),
						Source:      &nginxmodule.SourceArchive{Name: nginxmodule.SourceName(nginxmodule.GeoIP2, sourceDigest), Size: 1024, SHA256: sourceDigest},
					},
				},
			},
		},
	}

	encode := func(value any) []byte {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	makeSnapshot := func() moduleFeedSnapshot {
		t.Helper()
		signedTrust, err := trust.Sign(encode(policy), rootPrivate)
		if err != nil {
			t.Fatal(err)
		}
		catRaw := encode(catalog)
		catSig, err := nginxmodule.SignCatalog(catRaw, "catalog-1", catalogPrivate, false)
		if err != nil {
			t.Fatal(err)
		}
		return moduleFeedSnapshot{
			Trust:      signedTrust.Policy,
			TrustSig:   signedTrust.Signature,
			Catalog:    catRaw,
			CatalogSig: []byte(catSig),
		}
	}

	const host = "modules.example.test"
	source := moduleSource{base: "https://" + host + "/v1/"}
	original := makeSnapshot()
	feed, err := source.verifySnapshot(original, trust.Floor{}, nginxmodule.Floor{}, now)
	if err != nil {
		t.Fatal(err)
	}
	registered, ok := feed.module(nginxmodule.GeoIP2)
	if !ok {
		t.Fatal("catalog module missing")
	}
	release, ok := registered.Release("v3.4.0")
	if !ok {
		t.Fatal("catalog release missing")
	}

	assetBody := []byte("fixture module binary")
	target := nginxmodule.Target{OS: "debian:13", Arch: "amd64", Runtime: "nginx", RuntimeVersion: "1.30.7", BinarySHA256: sourceDigest}
	request := nginxmodule.BuildRequest{ID: registered.ID, Tag: release.Tag, SourceSHA256: release.Source.SHA256, Target: target}
	asset := nginxmodule.Asset{Module: registered.ID, Version: request.Tag, Target: target, Name: nginxmodule.AssetName(registered.ID, sha256Text(assetBody)), Size: int64(len(assetBody)), SHA256: sha256Text(assetBody)}
	buildResult := encode(nginxmodule.BuildResult{Request: request, Asset: asset})
	files := map[string][]byte{
		"/v1/builds/" + request.Key() + "/result": encode(nginxmodule.SignedBuild{
			Result:    buildResult,
			Signature: encode(nginxmodule.Sign(buildResult, map[string]ed25519.PrivateKey{"build-1": buildPrivate}, nginxmodule.BuildPurpose, false)),
		}),
		"/v1/builds/" + request.Key() + "/asset": assetBody,
	}
	moduleCatalogClient = &http.Client{Transport: moduleTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Scheme != "https" || request.URL.Host != host {
			t.Fatalf("module Agent left the store origin: %s", request.URL)
		}
		status, body := http.StatusOK, files[request.URL.Path]
		if body == nil {
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}

	result, build, err := source.getBuild(t.Context(), request, registered, release, feed.policy.Build)
	if err != nil || result.Asset.SHA256 != asset.SHA256 {
		t.Fatalf("expected trusted build result: %+v %v", result, err)
	}
	if _, _, err := source.getBuild(t.Context(), request, registered, release, catalogKey); err == nil {
		t.Fatal("catalog key authorized a build result")
	}
	otherTarget := request
	otherTarget.Target.RuntimeVersion = "1.30.8"
	files["/v1/builds/"+otherTarget.Key()+"/result"] = files["/v1/builds/"+request.Key()+"/result"]
	if _, _, err := source.getBuild(t.Context(), otherTarget, registered, release, feed.policy.Build); err == nil {
		t.Fatal("accepted build signed for a different runtime")
	}

	offer := moduleOffer{module: registered.DisplayModule(), asset: result.Asset, target: target, receipt: moduleReceipt{Tag: release.Tag}, buildRequest: &request}
	if _, err := source.fetchInstallAsset(t.Context(), offer); err == nil {
		t.Fatal("downloaded an official module without a signed build")
	}
	offer.receipt.Build = &build
	if body, err := source.fetchInstallAsset(t.Context(), offer); err != nil || !moduleAssetMatches(body, asset) {
		t.Fatalf("could not download the exact signed build asset: %v", err)
	}

	// Expired policy & catalog still verify as offline proof, but fail RequireCurrent
	policy.Sequence++
	policy.IssuedAt, policy.ExpiresAt = now.Add(-2*time.Hour), now.Add(-time.Hour)
	catalog.Sequence++
	catalog.IssuedAt, catalog.ExpiresAt = now.Add(-2*time.Hour), now.Add(-time.Hour)
	expired, err := source.verifySnapshot(makeSnapshot(), feed.trustFloor, feed.catalogFloor, now)
	if err != nil || expired.policy.RequireCurrent(now) == nil || expired.catalog.RequireCurrent(now) == nil {
		t.Fatalf("expired snapshot must remain usable only as offline proof: %v", err)
	}

	// Revoking catalog key blocks catalog verification; replaying older policy is rejected
	policy.Sequence++
	policy.ExpiresAt = now.Add(time.Hour)
	policy.Catalog = ""
	if _, err := source.verifySnapshot(makeSnapshot(), expired.trustFloor, expired.catalogFloor, now); err == nil {
		t.Fatal("revoked catalog key still verified catalog")
	}
	if _, err := source.verifySnapshot(original, expired.trustFloor, expired.catalogFloor, now); err == nil {
		t.Fatal("replayed older policy restored revoked authorization")
	}
}

func TestModuleReleasePaginationFromCatalog(t *testing.T) {
	now := time.Now().UTC()
	digest := strings.Repeat("a", 64)
	var releases []nginxmodule.CatalogRelease
	for i := nginxmodule.ReleasePageSize + 2; i >= 1; i-- {
		releases = append(releases, nginxmodule.CatalogRelease{
			Tag:         fmt.Sprintf("v1.%d.0", i),
			PublishedAt: now,
			Source:      &nginxmodule.SourceArchive{Name: nginxmodule.SourceName(nginxmodule.GeoIP2, digest), Size: 10, SHA256: digest},
		})
	}
	entry := nginxmodule.CatalogModule{ID: nginxmodule.GeoIP2, Releases: releases}
	page1 := moduleReleasePage(entry, 1)
	if page1.Latest != releases[0].Tag || len(page1.Tags) != nginxmodule.ReleasePageSize || page1.NextPage != 2 {
		t.Fatalf("unexpected page 1: %+v", page1)
	}
	page2 := moduleReleasePage(entry, 2)
	if page2.Latest != "" || len(page2.Tags) != 2 || page2.NextPage != 0 || page2.Tags[1] != "v1.1.0" {
		t.Fatalf("unexpected page 2: %+v", page2)
	}
}

func TestModuleBuildStatusTokenlessAndPendingApproval(t *testing.T) {
	oldClient := moduleCatalogClient
	t.Cleanup(func() { moduleCatalogClient = oldClient })
	states := []struct {
		state     string
		canSubmit bool
	}{
		{"missing", true},
		{"failed", true},
		{"unsupported", true},
		{"pending_approval", false},
		{"queued", false},
		{"building", false},
		{"ready", false},
	}
	req := nginxmodule.BuildRequest{
		ID:           nginxmodule.GeoIP2,
		Tag:          "v3.4.1",
		SourceSHA256: strings.Repeat("a", 64),
		Target: nginxmodule.Target{
			OS: "ubuntu:24.04", Arch: "amd64", Runtime: "nginx",
			RuntimeVersion: "1.30.7", BinarySHA256: strings.Repeat("b", 64),
		},
	}
	source := moduleSource{base: "https://modules.example/v1/"}
	for _, tc := range states {
		var gotAuth string
		moduleCatalogClient = &http.Client{Transport: moduleTestTransport(func(r *http.Request) (*http.Response, error) {
			gotAuth = r.Header.Get("Authorization")
			body := fmt.Sprintf(`{"state":%q,"message":"ok"}`, tc.state)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		})}
		status, err := source.buildStatus(t.Context(), req, "build-1:dummy", false)
		if err != nil {
			t.Fatalf("state=%s lookup err=%v", tc.state, err)
		}
		if gotAuth != "" {
			t.Fatalf("state=%s unexpected Authorization header %q", tc.state, gotAuth)
		}
		if status.State != tc.state || status.CanSubmit != tc.canSubmit {
			t.Fatalf("state=%s got %+v, want CanSubmit=%v", tc.state, status, tc.canSubmit)
		}
	}
}

func TestPreflightRuntimeDepsAndSharedLibraryProbe(t *testing.T) {
	dir := t.TempDir()
	if hasSharedLibrary("libmaxminddb.so", []string{dir}) {
		t.Fatal("detected missing shared library")
	}
	if err := os.WriteFile(filepath.Join(dir, "libmaxminddb.so.0.0.7"), []byte("elf"), 0644); err != nil {
		t.Fatal(err)
	}
	if !hasSharedLibrary("libmaxminddb.so", []string{dir}) {
		t.Fatal("did not detect versioned shared library")
	}
	deps := &nginxmodule.RuntimeDeps{
		SharedLib: "libmaxminddb.so",
		Packages: map[string][]string{
			"ubuntu": {"libmaxminddb0"},
			"rocky":  {"libmaxminddb"},
			"alpine": {"libmaxminddb"},
		},
	}
	ubuntu := preflightRuntimeDeps(nginxmodule.Target{OS: "ubuntu:24.04"}, deps)
	if ubuntu == nil || ubuntu.SharedLib != "libmaxminddb.so" || ubuntu.Manager != "apt-get" || len(ubuntu.Packages) != 1 || ubuntu.Packages[0] != "libmaxminddb0" {
		t.Fatalf("unexpected ubuntu preflight deps: %+v", ubuntu)
	}
	rocky := preflightRuntimeDeps(nginxmodule.Target{OS: "rocky:9"}, deps)
	if rocky == nil || rocky.Manager != "dnf" || len(rocky.Packages) != 1 || rocky.Packages[0] != "libmaxminddb" {
		t.Fatalf("unexpected rocky preflight deps: %+v", rocky)
	}
	alpine := preflightRuntimeDeps(nginxmodule.Target{OS: "alpine:3.21"}, deps)
	if alpine == nil || alpine.Manager != "apk" || len(alpine.Packages) != 1 || alpine.Packages[0] != "libmaxminddb" {
		t.Fatalf("unexpected alpine preflight deps: %+v", alpine)
	}
	if preflightRuntimeDeps(nginxmodule.Target{OS: "ubuntu:24.04"}, nil) != nil {
		t.Fatal("expected nil preflight deps when module declares none")
	}
}
