package agent

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkDirectoryListing(b *testing.B) {
	for _, n := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			dir := b.TempDir()
			for i := 0; i < n; i++ {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0600); err != nil {
					b.Fatal(err)
				}
			}
			server := &Server{policy: NewPathPolicy([]string{dir})}
			data, err := json.Marshal(FilesListRequest{Path: dir})
			if err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				w := httptest.NewRecorder()
				server.handleFilesList(w, httptest.NewRequest("POST", "/", strings.NewReader(string(data))))
				if w.Code != 200 {
					b.Fatal(w.Body.String())
				}
			}
		})
	}
}
