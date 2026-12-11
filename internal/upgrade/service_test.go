package upgrade

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/trust"
	"github.com/luoye663/nxpanel/internal/update"
)

// newTestService 构造一个指向 mock GitHub API 的 Service。
func newTestService(t *testing.T, srv *httptest.Server, currentVersion string) *Service {
	t.Helper()
	s := NewService(app.UpgradeConfig{
		Enabled:       true,
		CheckInterval: "6h",
		GitHubRepo:    "owner/repo",
	})
	s.baseURL = srv.URL
	// 覆盖当前版本用于断言
	app.Version = currentVersion
	t.Cleanup(func() { app.Version = "0.1.0-dev" })
	return s
}

func newMockGitHubServer(t *testing.T, status int, payload string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/releases/latest") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const releasePayload = `{
	"tag_name": "v9.9.9",
	"html_url": "https://github.com/owner/repo/releases/tag/v9.9.9",
	"published_at": "2026-06-01T00:00:00Z",
	"body": "release notes"
}`

// TestCheckNow_FetchesAndDetectsUpgrade 首次手动触发应向 mock 发起请求并标记有升级。
func TestCheckNow_FetchesAndDetectsUpgrade(t *testing.T) {
	srv := newMockGitHubServer(t, http.StatusOK, releasePayload)
	s := newTestService(t, srv, "v1.0.0")

	status := s.CheckNow(context.Background())

	if !status.HasUpgrade {
		t.Fatalf("应检测到升级，got status=%+v", status)
	}
	if status.LatestVersion != "v9.9.9" {
		t.Errorf("LatestVersion 期望 v9.9.9，实际 %q", status.LatestVersion)
	}
	if status.ReleaseURL != "https://github.com/owner/repo/releases/tag/v9.9.9" {
		t.Errorf("ReleaseURL 不匹配：%q", status.ReleaseURL)
	}
	if status.CheckedAt == "" || status.CheckedAt == "0001-01-01T00:00:00Z" {
		t.Errorf("CheckedAt 应被刷新，实际 %q", status.CheckedAt)
	}
}

// TestCheckNow_CooldownSkipsFetch 60 秒冷却内的重复调用不应再次发起请求。
func TestCheckNow_CooldownSkipsFetch(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(releasePayload))
	}))
	t.Cleanup(srv.Close)
	s := newTestService(t, srv, "v1.0.0")
	s.baseURL = srv.URL

	first := s.CheckNow(context.Background())
	if hits != 1 {
		t.Fatalf("首次检查应命中 mock 一次，实际 %d", hits)
	}
	firstCheckedAt := first.CheckedAt

	// 立即第二次：冷却内，不应再次请求
	time.Sleep(50 * time.Millisecond)
	second := s.CheckNow(context.Background())
	if hits != 1 {
		t.Fatalf("冷却内不应再次请求 mock，实际命中 %d", hits)
	}
	if second.CheckedAt != firstCheckedAt {
		t.Errorf("冷却内 CheckedAt 不应变：first=%q second=%q", firstCheckedAt, second.CheckedAt)
	}
}

// TestCheckNow_CooldownExpiry 冷却过期后应允许再次发起请求。
func TestCheckNow_CooldownExpiry(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(releasePayload))
	}))
	t.Cleanup(srv.Close)
	s := newTestService(t, srv, "v1.0.0")
	s.baseURL = srv.URL

	s.CheckNow(context.Background())
	if hits != 1 {
		t.Fatalf("首次检查应命中一次，实际 %d", hits)
	}

	// 手动把 lastManualCheck 回拨到冷却窗口之外
	s.mu.Lock()
	s.lastManualCheck = time.Now().Add(-manualCooldown - time.Second)
	s.mu.Unlock()

	s.CheckNow(context.Background())
	if hits != 2 {
		t.Fatalf("冷却过期后应再次请求 mock，期望命中 2 次，实际 %d", hits)
	}
}

// TestCheckNow_DisabledReturnsCached enabled=false 时直接返回缓存，不发起请求。
func TestCheckNow_DisabledReturnsCached(t *testing.T) {
	srv := newMockGitHubServer(t, http.StatusOK, releasePayload)
	s := NewService(app.UpgradeConfig{Enabled: false, GitHubRepo: "owner/repo"})
	s.baseURL = srv.URL

	status := s.CheckNow(context.Background())
	if status.HasUpgrade {
		t.Errorf("禁用状态下不应检测到升级")
	}
	if status.CurrentVersion == "" {
		t.Errorf("禁用状态下仍应返回 current_version")
	}
}

// TestCheckNow_Non200SetsError 非 200 响应应写入带状态码的错误且不更新版本字段。
func TestCheckNow_Non200SetsError(t *testing.T) {
	srv := newMockGitHubServer(t, http.StatusNotFound, `{"message":"Not Found","documentation_url":"https://docs.github.com"}`)
	s := newTestService(t, srv, "v1.0.0")

	status := s.CheckNow(context.Background())
	if status.HasUpgrade {
		t.Errorf("失败时不应标记有升级")
	}
	if status.Error == "" {
		t.Errorf("失败时应写入错误信息")
	}
	if !strings.Contains(status.Error, "404") {
		t.Errorf("错误信息应包含 HTTP 状态码 404，实际 %q", status.Error)
	}
	if !strings.Contains(status.Error, "Not Found") {
		t.Errorf("错误信息应包含 GitHub message，实际 %q", status.Error)
	}
	if !strings.Contains(status.Error, "Release") {
		t.Errorf("404 应附带 Tag≠Release 提示，实际 %q", status.Error)
	}
	if status.LatestVersion != "" {
		t.Errorf("失败时 LatestVersion 应为空，实际 %q", status.LatestVersion)
	}
}

// TestCheckNow_ForbiddenSetsRateLimitHint 403 应附带速率限制提示。
func TestCheckNow_ForbiddenSetsRateLimitHint(t *testing.T) {
	srv := newMockGitHubServer(t, http.StatusForbidden, `{"message":"API rate limit exceeded"}`)
	s := newTestService(t, srv, "v1.0.0")

	status := s.CheckNow(context.Background())
	if !strings.Contains(status.Error, "403") {
		t.Errorf("应包含 403，实际 %q", status.Error)
	}
	if !strings.Contains(status.Error, "速率限制") {
		t.Errorf("403 应附带速率限制提示，实际 %q", status.Error)
	}
}

// TestGetStatus_InitiallyZero 新建 Service 的初始状态应包含当前版本与零时刻。
func TestGetStatus_InitiallyZero(t *testing.T) {
	app.Version = "v1.2.3"
	t.Cleanup(func() { app.Version = "0.1.0-dev" })
	s := NewService(app.UpgradeConfig{Enabled: true, GitHubRepo: "owner/repo"})

	status := s.GetStatus()
	if status.CurrentVersion != "v1.2.3" {
		t.Errorf("初始 CurrentVersion 期望 v1.2.3，实际 %q", status.CurrentVersion)
	}
	if status.HasUpgrade {
		t.Errorf("初始状态不应有升级")
	}
}

// TestNormalizeVersion 确保版本归一化符合预期。
func TestNormalizeVersion(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"1.2.3", "v1.2.3"},
		{"v1.2.3", "v1.2.3"},
		{"v1.2.3-rc1", "v1.2.3-rc1"},
		{"not-a-version", ""},
		{"v2", ""},
	}
	for _, c := range cases {
		if got := normalizeVersion(c.in); got != c.want {
			t.Errorf("normalizeVersion(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// 防止 githubRelease 字段被意外修改导致 JSON 解析失败。
func TestGithubReleaseParsing(t *testing.T) {
	var r githubRelease
	if err := json.Unmarshal([]byte(releasePayload), &r); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if r.TagName != "v9.9.9" || r.HTMLURL == "" || r.Body == "" {
		t.Errorf("解析结果不完整：%+v", r)
	}
}

func TestPreviewFeedUsesFullSemVer(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[
			{"tag_name":"v2.0.0-rc.1","prerelease":true},
			{"tag_name":"v2.0.0-rc.11","prerelease":true},
			{"tag_name":"v2.0.0-rc.3","prerelease":true},
			{"tag_name":"v2.0.0"},
			{"tag_name":"v3.0.0-rc.1","prerelease":true,"draft":true},
			{"tag_name":"v3.0.0-rc.2"},
			{"tag_name":"v3.0.0","prerelease":true}
		]`))
	}))
	defer fixture.Close()
	service := NewService(app.UpgradeConfig{Enabled: true})
	service.feed = fixture.URL + "/index.json"
	for channel, want := range map[string]string{"stable": "v2.0.0", "preview": "v2.0.0-rc.11"} {
		release, err := service.fetchCandidate(context.Background(), channel)
		if err != nil || release == nil || release.TagName != want {
			t.Errorf("%s: got %v, %v; want %s", channel, release, err, want)
		}
	}
}

func TestCheckNow_PreviewDoesNotFallBackToStable(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`[{"tag_name":"v2.0.0","body":"stable notes"},{"tag_name":"v2.0.0-rc.1","prerelease":true,"body":"preview notes"}]`))
		case "/stable.json":
			_, _ = w.Write([]byte(`[{"tag_name":"v2.0.0","body":"stable notes"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer fixture.Close()
	service := newTestService(t, fixture, "v2.0.0")
	service.feed = fixture.URL + "/index.json"

	if status := service.CheckNow(context.Background()); status.LatestVersion != "v2.0.0" || status.Body != "stable notes" || status.NoUpgradeReason != "当前已是该通道最新版本。" {
		t.Fatalf("expected stable release and up-to-date note, got %+v", status)
	}
	service.SetChannel("preview")
	if status := service.CheckNow(context.Background()); status.Channel != "preview" || status.LatestVersion != "v2.0.0-rc.1" || status.Body != "preview notes" || status.HasUpgrade || status.Available || status.NoUpgradeReason != "通道版本低于当前正式版（同号预发布版不支持降级）。" {
		t.Fatalf("expected older preview release without an upgrade, got %+v", status)
	}

	service.feed = fixture.URL + "/stable.json"
	service.check(context.Background(), false)
	status := service.GetStatus()
	if status.Channel != "preview" || status.CurrentVersion != "v2.0.0" || status.CheckedAt == "" || status.Error != "" ||
		status.LatestVersion != "" || status.Body != "" || status.ReleaseURL != "" || status.PublishedAt != "" || status.HasUpgrade || status.Available || status.NoUpgradeReason != "" {
		t.Fatalf("expected successful check without a preview release, got %+v", status)
	}
	service.SetChannel("stable")
	if status := service.GetStatus(); status.LatestVersion != "v2.0.0" || status.Body != "stable notes" || status.NoUpgradeReason != "当前已是该通道最新版本。" {
		t.Fatalf("expected unchanged stable channel, got %+v", status)
	}
}

func TestCheckNow_NoUpgradeReasonWhenAheadOfChannel(t *testing.T) {
	srv := newMockGitHubServer(t, http.StatusOK, `{"tag_name":"v0.0.5","body":"stable"}`)
	s := newTestService(t, srv, "v0.0.6")
	status := s.CheckNow(context.Background())
	if status.HasUpgrade || status.Available || status.InstallBlockReason != "" || status.NoUpgradeReason != "通道版本低于当前版本，不支持降级。" {
		t.Fatalf("expected downgrade-not-supported note, got %+v", status)
	}
}

func startMockUpdater(t *testing.T, onTrust func() (int, string)) string {
	t.Helper()
	home, err := os.MkdirTemp("", "nxu-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	controlDir := filepath.Join(home, "update-control")
	if err := os.MkdirAll(controlDir, 0755); err != nil {
		t.Fatalf("mkdir update-control: %v", err)
	}
	sockPath := filepath.Join(controlDir, "updater.sock")
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen updater.sock: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/status":
			_ = json.NewEncoder(w).Encode(update.State{Phase: update.Idle})
		case "/trust":
			if onTrust != nil {
				if code, msg := onTrust(); code != http.StatusOK {
					w.WriteHeader(code)
					_ = json.NewEncoder(w).Encode(update.State{Phase: update.Idle, Error: msg})
					return
				}
			}
			_ = json.NewEncoder(w).Encode(update.State{Phase: update.Idle})
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = listener.Close()
	})
	return home
}

func generateTestKey(t *testing.T, id string) (string, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return id + ":" + base64.StdEncoding.EncodeToString(pub), priv
}

func signTestManifest(t *testing.T, manifest update.Manifest, keyID string, priv ed25519.PrivateKey) ([]byte, []byte) {
	t.Helper()
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	sig := ed25519.Sign(priv, update.SignatureMessage(update.Purpose, raw))
	sigRaw, err := json.Marshal(map[string]string{keyID: base64.StdEncoding.EncodeToString(sig)})
	if err != nil {
		t.Fatalf("marshal manifest sig: %v", err)
	}
	return raw, sigRaw
}

func TestVerifyCandidate_InstallBlockReasons(t *testing.T) {
	rootPub, rootPriv := generateTestKey(t, "root-1")
	otherRootPub, _ := generateTestKey(t, "root-2")
	updatePub, updatePriv := generateTestKey(t, "rel-1")
	_, untrustedPriv := generateTestKey(t, "rel-bad")

	now := time.Now().UTC().Truncate(time.Second)
	validPolicyRaw, err := json.Marshal(trust.Policy{
		Version:   1,
		Sequence:  1,
		IssuedAt:  now.Add(-time.Hour),
		ExpiresAt: now.Add(24 * time.Hour),
		Update:    updatePub,
	})
	if err != nil {
		t.Fatalf("marshal valid policy: %v", err)
	}
	validSigned, err := trust.Sign(validPolicyRaw, rootPriv)
	if err != nil {
		t.Fatalf("sign valid policy: %v", err)
	}

	expiredPolicyRaw, err := json.Marshal(trust.Policy{
		Version:   1,
		Sequence:  2,
		IssuedAt:  now.Add(-48 * time.Hour),
		ExpiresAt: now.Add(-time.Hour),
		Update:    updatePub,
	})
	if err != nil {
		t.Fatalf("marshal expired policy: %v", err)
	}
	expiredSigned, err := trust.Sign(expiredPolicyRaw, rootPriv)
	if err != nil {
		t.Fatalf("sign expired policy: %v", err)
	}

	currentPlatform := runtime.GOOS + "/" + runtime.GOARCH
	otherPlatform := "linux/arm64"
	if currentPlatform == otherPlatform {
		otherPlatform = "linux/amd64"
	}
	dummyDigest := strings.Repeat("a", 64)

	validManifest, validManifestSig := signTestManifest(t, update.Manifest{
		Product:  "nxpanel",
		Protocol: update.Protocol,
		Version:  "v9.9.9",
		Channel:  "stable",
		Assets: []update.Asset{{
			Platform: currentPlatform,
			Name:     update.AssetName(currentPlatform),
			Size:     1024,
			SHA256:   dummyDigest,
		}},
	}, "rel-1", updatePriv)

	untrustedManifest, untrustedManifestSig := signTestManifest(t, update.Manifest{
		Product:  "nxpanel",
		Protocol: update.Protocol,
		Version:  "v9.9.9",
		Channel:  "stable",
		Assets: []update.Asset{{
			Platform: currentPlatform,
			Name:     update.AssetName(currentPlatform),
			Size:     1024,
			SHA256:   dummyDigest,
		}},
	}, "rel-bad", untrustedPriv)

	otherPlatformManifest, otherPlatformSig := signTestManifest(t, update.Manifest{
		Product:  "nxpanel",
		Protocol: update.Protocol,
		Version:  "v9.9.9",
		Channel:  "stable",
		Assets: []update.Asset{{
			Platform: otherPlatform,
			Name:     update.AssetName(otherPlatform),
			Size:     1024,
			SHA256:   dummyDigest,
		}},
	}, "rel-1", updatePriv)

	newFeed := func(policy trust.Signed, manifest, sig []byte) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/index.json":
				_, _ = w.Write([]byte(`[{"tag_name":"v9.9.9","body":"notes"}]`))
			case "/trust.json":
				_, _ = w.Write(policy.Policy)
			case "/trust.sig":
				_, _ = w.Write(policy.Signature)
			case "/v9.9.9/" + update.ManifestName:
				_, _ = w.Write(manifest)
			case "/v9.9.9/" + update.SignatureName:
				_, _ = w.Write(sig)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	origRoot := trust.RootPublicKey
	t.Cleanup(func() { trust.RootPublicKey = origRoot })

	cases := []struct {
		name           string
		version        string
		home           func(t *testing.T) string
		rootKey        string
		policy         trust.Signed
		manifest       []byte
		manifestSig    []byte
		wantHasUpgrade bool
		wantAvailable  bool
		wantCode       string
	}{
		{
			name:           "invalid_version_missing_v_prefix",
			version:        "1.0.0",
			home:           func(t *testing.T) string { return "" },
			rootKey:        rootPub,
			policy:         validSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockInvalidCurrentVersion,
		},
		{
			name:           "invalid_version_commit_hash",
			version:        "a1b2c3d",
			home:           func(t *testing.T) string { return "" },
			rootKey:        rootPub,
			policy:         validSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: false,
			wantAvailable:  false,
			wantCode:       BlockInvalidCurrentVersion,
		},
		{
			name:           "updater_disabled_empty_home",
			version:        "v1.0.0",
			home:           func(t *testing.T) string { return "" },
			rootKey:        rootPub,
			policy:         validSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockUpdaterDisabled,
		},
		{
			name:    "updater_unavailable_missing_socket",
			version: "v1.0.0",
			home: func(t *testing.T) string {
				dir, err := os.MkdirTemp("", "nxu-*")
				if err != nil {
					t.Fatalf("mkdirtemp: %v", err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(dir) })
				return dir
			},
			rootKey:        rootPub,
			policy:         validSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockUpdaterUnavailable,
		},
		{
			name:           "missing_root_public_key",
			version:        "v1.0.0",
			home:           func(t *testing.T) string { return startMockUpdater(t, nil) },
			rootKey:        "",
			policy:         validSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockMissingRootKey,
		},
		{
			name:           "trust_verify_failed_wrong_root_key",
			version:        "v1.0.0",
			home:           func(t *testing.T) string { return startMockUpdater(t, nil) },
			rootKey:        otherRootPub,
			policy:         validSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockTrustVerifyFailed,
		},
		{
			name:           "trust_policy_expired",
			version:        "v1.0.0",
			home:           func(t *testing.T) string { return startMockUpdater(t, nil) },
			rootKey:        rootPub,
			policy:         expiredSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockTrustPolicyExpired,
		},
		{
			name:    "updater_missing_root_key",
			version: "v1.0.0",
			home: func(t *testing.T) string {
				return startMockUpdater(t, func() (int, string) {
					return http.StatusConflict, "exactly one NxPanel root public key is required"
				})
			},
			rootKey:        rootPub,
			policy:         validSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockUpdaterMissingRootKey,
		},
		{
			name:           "manifest_signature_untrusted",
			version:        "v1.0.0",
			home:           func(t *testing.T) string { return startMockUpdater(t, nil) },
			rootKey:        rootPub,
			policy:         validSigned,
			manifest:       untrustedManifest,
			manifestSig:    untrustedManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockManifestSignatureInvalid,
		},
		{
			name:           "unsupported_platform",
			version:        "v1.0.0",
			home:           func(t *testing.T) string { return startMockUpdater(t, nil) },
			rootKey:        rootPub,
			policy:         validSigned,
			manifest:       otherPlatformManifest,
			manifestSig:    otherPlatformSig,
			wantHasUpgrade: true,
			wantAvailable:  false,
			wantCode:       BlockUnsupportedPlatform,
		},
		{
			name:           "valid_installable_candidate",
			version:        "v1.0.0",
			home:           func(t *testing.T) string { return startMockUpdater(t, nil) },
			rootKey:        rootPub,
			policy:         validSigned,
			manifest:       validManifest,
			manifestSig:    validManifestSig,
			wantHasUpgrade: true,
			wantAvailable:  true,
			wantCode:       "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NXPANEL_UPDATE_HOME", tc.home(t))
			trust.RootPublicKey = tc.rootKey
			feed := newFeed(tc.policy, tc.manifest, tc.manifestSig)
			svc := newTestService(t, feed, tc.version)
			svc.feed = feed.URL + "/index.json"

			status := svc.CheckNow(context.Background())
			if status.HasUpgrade != tc.wantHasUpgrade {
				t.Errorf("HasUpgrade = %v, want %v (status=%+v)", status.HasUpgrade, tc.wantHasUpgrade, status)
			}
			if status.Available != tc.wantAvailable {
				t.Errorf("Available = %v, want %v (status=%+v)", status.Available, tc.wantAvailable, status)
			}
			if status.InstallBlockCode != tc.wantCode {
				t.Errorf("InstallBlockCode = %q, want %q (reason=%q)", status.InstallBlockCode, tc.wantCode, status.InstallBlockReason)
			}
			if tc.wantCode != "" && status.InstallBlockReason == "" {
				t.Errorf("expected non-empty InstallBlockReason for code %q", tc.wantCode)
			}
			if tc.wantCode == "" && status.InstallBlockReason != "" {
				t.Errorf("expected empty InstallBlockReason, got %q", status.InstallBlockReason)
			}
			if status.Trust == nil {
				t.Fatalf("expected non-nil Trust info")
			}
			if tc.rootKey == "" && status.Trust.RootKeyConfigured {
				t.Errorf("expected RootKeyConfigured=false when rootKey empty")
			}
			if tc.rootKey != "" && (!status.Trust.RootKeyConfigured || !status.Trust.RootKeyValid || status.Trust.RootKey == nil) {
				t.Errorf("expected valid RootKey info, got %+v", status.Trust)
			}
			if tc.wantAvailable {
				if !status.Trust.TrustVerified || status.Trust.PolicySequence != 1 || len(status.Trust.UpdateKeys) != 1 || status.Trust.UpdateKeys[0].ID != "rel-1" {
					t.Errorf("expected verified trust policy & update keys, got %+v", status.Trust)
				}
				if status.Trust.VerifiedVersion != "v9.9.9" || status.Trust.VerifiedKeyID != "rel-1" || status.Trust.VerifiedPlatform != currentPlatform {
					t.Errorf("expected verified version/key/platform, got %+v", status.Trust)
				}
			} else if status.Trust.VerifiedVersion != "" {
				t.Errorf("expected empty VerifiedVersion when not installable, got %+v", status.Trust)
			}
		})
	}

	t.Run("up_to_date_still_inspects_trust_keys", func(t *testing.T) {
		t.Setenv("NXPANEL_UPDATE_HOME", "")
		trust.RootPublicKey = rootPub
		feed := newFeed(validSigned, validManifest, validManifestSig)
		svc := newTestService(t, feed, "v9.9.9")
		svc.feed = feed.URL + "/index.json"

		status := svc.CheckNow(context.Background())
		if status.HasUpgrade || status.Available || status.NoUpgradeReason == "" {
			t.Fatalf("expected up-to-date status, got %+v", status)
		}
		if status.Trust == nil || !status.Trust.RootKeyValid || !status.Trust.TrustVerified || len(status.Trust.UpdateKeys) != 1 || status.Trust.UpdateKeys[0].ID != "rel-1" || status.Trust.VerifiedVersion != "" {
			t.Fatalf("expected root & update keys populated when up to date, got %+v", status.Trust)
		}
	})
}
