package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luoye663/nxpanel/internal/georuntime"
)

func TestProbeMissingSharedLibDetection(t *testing.T) {
	cases := []struct {
		stderr string
		lib    string
		want   bool
	}{
		{"nginx: [emerg] dlopen() \"/tmp/a.so\" failed (libmaxminddb.so.0: cannot open shared object file: No such file or directory)", "libmaxminddb.so", true},
		{"nginx: [emerg] dlopen() \"/tmp/a.so\" failed (Error loading shared library libmaxminddb.so.0: No such file or directory)", "libmaxminddb.so", true},
		{"nginx: [emerg] dlopen() \"/tmp/a.so\" failed (libbrotlienc.so.1: No such file or directory)", "libmaxminddb.so", false},
		{"nginx: [emerg] module \"/tmp/a.so\" is not binary compatible", "libmaxminddb.so", false},
		{"libmaxminddb.so.0: cannot open shared object file: No such file or directory", "../bad.so", false},
	}
	for _, tc := range cases {
		if got := probeMissingSharedLib(tc.stderr, tc.lib); got != tc.want {
			t.Errorf("probeMissingSharedLib(%q, %q) = %v, want %v", tc.stderr, tc.lib, got, tc.want)
		}
	}
}

func TestInstallRuntimePackagesRejectsUnsafeNames(t *testing.T) {
	if err := installRuntimePackages(context.Background(), "debian", []string{"-oAcquire::evil=1"}); err == nil {
		t.Fatal("accepted flag-like package name")
	}
	if err := installRuntimePackages(context.Background(), "debian", []string{"pkg;touch /tmp/pwn"}); err == nil {
		t.Fatal("accepted shell metacharacter in package name")
	}
	if err := installRuntimePackages(context.Background(), "unknownos", []string{"libmaxminddb0"}); err == nil {
		t.Fatal("accepted unsupported OS")
	}
}

func TestPrepareGeoIP2SharedReset(t *testing.T) {
	panelDir := t.TempDir()
	confDir := filepath.Join(panelDir, "conf.d")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatal(err)
	}
	target := georuntime.ConfigPath(panelDir)
	// Missing file -> no-op
	if gotPath, _, _, err := prepareGeoIP2SharedReset(panelDir); err != nil || gotPath != "" {
		t.Fatalf("missing file should be no-op: %q %v", gotPath, err)
	}
	// Valid generated GeoIP2 config -> resets to disabled stub
	generated, err := georuntime.Config("/var/lib/nxpanel/geoip/Country.mmdb")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(generated), 0644); err != nil {
		t.Fatal(err)
	}
	gotPath, orig, cand, err := prepareGeoIP2SharedReset(panelDir)
	if err != nil || gotPath != target || string(orig) != generated || string(cand) != moduleGeoDisabled {
		t.Fatalf("expected valid reset: path=%q err=%v", gotPath, err)
	}
	// Already disabled -> no-op
	if err := os.WriteFile(target, []byte(moduleGeoDisabled), 0644); err != nil {
		t.Fatal(err)
	}
	if gotPath, _, _, err := prepareGeoIP2SharedReset(panelDir); err != nil || gotPath != "" {
		t.Fatalf("already disabled should be no-op: %q %v", gotPath, err)
	}
	// User hand-modified -> reject
	if err := os.WriteFile(target, []byte(generated+"\n# custom user rule\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := prepareGeoIP2SharedReset(panelDir); err == nil {
		t.Fatal("accepted hand-modified GeoIP2 shared config")
	}
}

func TestInstallPrivateFileAndReplaceFileChecked(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "active.conf")
	initial := []byte("load_module \"/a.so\";\n")
	if err := installPrivateFile(dest, initial); err != nil {
		t.Fatal(err)
	}
	if err := installPrivateFile(dest, initial); err == nil {
		t.Fatal("overwrote existing private file")
	}
	updated := []byte("load_module \"/b.so\";\n")
	if err := replaceFileChecked(dest, []byte("wrong"), updated); err == nil {
		t.Fatal("replaced file despite content mismatch")
	}
	if err := replaceFileChecked(dest, initial, updated); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, updated) {
		t.Fatalf("unexpected file content: %q %v", got, err)
	}
}

func TestRunBoundedCommandTimeoutAndCap(t *testing.T) {
	res, err := runBoundedCommand(context.Background(), t.TempDir(), []string{"PATH=/usr/bin:/bin"}, 100*time.Millisecond, "/bin/sleep", "10")
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("expected timeout error, got res=%+v err=%v", res, err)
	}
}

func TestStripModuleIncludeBlock(t *testing.T) {
	body := []byte("user www-data;\nevents {}\n")
	official := moduleSource{}
	testSource := moduleSource{test: true}

	withOfficial := append([]byte(official.includeBlock()), body...)
	if stripped, ok := stripModuleIncludeBlock(withOfficial, official); !ok || !bytes.Equal(stripped, body) {
		t.Fatalf("failed to strip official include block: ok=%v got=%q", ok, stripped)
	}
	if _, ok := stripModuleIncludeBlock(withOfficial, testSource); ok {
		t.Fatal("stripped official include block with test source")
	}

	withTest := append([]byte(testSource.includeBlock()), body...)
	if stripped, ok := stripModuleIncludeBlock(withTest, testSource); !ok || !bytes.Equal(stripped, body) {
		t.Fatalf("failed to strip test include block: ok=%v got=%q", ok, stripped)
	}
	if _, ok := stripModuleIncludeBlock(withTest, official); ok {
		t.Fatal("stripped test include block with official source")
	}

	moved := append([]byte("# header\n"), withOfficial...)
	if _, ok := stripModuleIncludeBlock(moved, official); ok {
		t.Fatal("stripped non-prefix include block")
	}
	if _, ok := stripModuleIncludeBlock(body, official); ok {
		t.Fatal("stripped absent include block")
	}
}
