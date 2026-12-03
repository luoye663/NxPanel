package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"testing"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

func TestUnpackModuleSourceRejectsUnsafeEntries(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		entries []tar.Header
		ok      bool
	}{
		{"valid", []tar.Header{{Name: "src/config", Typeflag: tar.TypeReg}}, true},
		{"traversal", []tar.Header{{Name: "../outside", Typeflag: tar.TypeReg}}, false},
		{"symlink", []tar.Header{{Name: "src", Typeflag: tar.TypeSymlink, Linkname: "outside"}}, false},
		{"hardlink", []tar.Header{{Name: "src", Typeflag: tar.TypeLink, Linkname: "build.sh"}}, false},
		{"duplicate", []tar.Header{{Name: "build.sh", Typeflag: tar.TypeReg}}, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var data bytes.Buffer
			compressed := gzip.NewWriter(&data)
			writer := tar.NewWriter(compressed)
			for _, header := range append([]tar.Header{{Name: "build.sh", Mode: 0755, Typeflag: tar.TypeReg}}, scenario.entries...) {
				if err := writer.WriteHeader(&header); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := compressed.Close(); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := unpackModuleSource(t.Context(), root, data.Bytes()); scenario.ok != (err == nil) {
				t.Fatalf("unpack = %v", err)
			}
		})
	}
}

func TestModuleBuildOutputRejectsUntrustedFileTypes(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Symlink("/etc/passwd", moduleOutputName); err != nil {
		t.Fatal(err)
	}
	if _, err := readModuleBuildOutput(root, nginxmodule.Recipe{}, "ngx_http_example_module"); err == nil {
		t.Fatal("accepted symlink output")
	}
}
