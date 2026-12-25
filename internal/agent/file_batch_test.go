package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luoye663/nxpanel/internal/agentproto"
)

func batchTestFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertBatchFile(t testing.TB, path, content string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != content {
		t.Fatalf("%s = %q, err=%v", path, data, err)
	}
}

func runTestBatch(t testing.TB, ctx context.Context, handler http.HandlerFunc, req any, statuses ...string) []agentproto.FileBatchItem {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", bytes.NewReader(data)))
	var resp struct{ Data agentproto.FilesBatchResponse }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resp) != nil || len(resp.Data.Results) != len(statuses) {
		t.Fatal(w.Code, w.Body.String())
	}
	for i, status := range statuses {
		if resp.Data.Results[i].Status != status {
			t.Fatalf("item %d expected %s: %s", i, status, w.Body.String())
		}
	}
	return resp.Data.Results
}

func TestFileBatchMoveAndMerge(t *testing.T) {
	root := t.TempDir()
	s := &Server{policy: NewPathPolicy([]string{root})}
	src, dst := filepath.Join(root, "source"), filepath.Join(root, "target")
	for _, path := range []string{"file", "dir/shared/x", "dir/new/y", "single/z", "bad"} {
		batchTestFile(t, filepath.Join(src, path), "new")
	}
	for _, path := range []string{"file", "dir/shared/x", "dir/keep", "bad/x"} {
		batchTestFile(t, filepath.Join(dst, path), "old")
	}
	req := agentproto.FilesMoveBatchRequest{FilesBatchRequest: agentproto.FilesBatchRequest{DestDir: dst, Paths: []string{src + "/file", src + "/dir", src + "/single", src + "/bad", src + "/missing"}}}
	before, err := os.Stat(src + "/single")
	if err != nil {
		t.Fatal(err)
	}
	runTestBatch(t, t.Context(), s.handleFilesMoveBatch, req, "conflict", "conflict", "success", "failed", "failed")
	after, err := os.Stat(dst + "/single")
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("目录应整体移动")
	}
	assertBatchFile(t, dst+"/file", "old")
	assertBatchFile(t, dst+"/dir/shared/x", "old")
	assertBatchFile(t, src+"/dir/new/y", "new")
	req.Paths = req.Paths[:2]
	req.Overwrite = true
	runTestBatch(t, t.Context(), s.handleFilesMoveBatch, req, "success", "success")
	for _, path := range []string{"file", "dir/shared/x", "dir/new/y", "single/z"} {
		assertBatchFile(t, filepath.Join(dst, path), "new")
	}
	for _, path := range []string{"file", "dir", "single"} {
		if _, err := os.Stat(filepath.Join(src, path)); !os.IsNotExist(err) {
			t.Fatalf("source still present: %s", path)
		}
	}
	assertBatchFile(t, dst+"/dir/keep", "old")
	assertBatchFile(t, dst+"/bad/x", "old")
	assertBatchFile(t, src+"/bad", "new")
}

func TestFileBatchMoveBoundariesAndPartial(t *testing.T) {
	root := t.TempDir()
	s := &Server{policy: NewPathPolicy([]string{root})}
	src, dst := root+"/src", root+"/dst"
	batchTestFile(t, src+"/dir/a", "new")
	batchTestFile(t, src+"/dir/b", "new")
	batchTestFile(t, dst+"/dir/b/keep", "old")
	batchTestFile(t, src+"/file", "original")
	outside := filepath.Join(t.TempDir(), "secret")
	batchTestFile(t, outside, "outside")
	if err := os.Symlink(outside, dst+"/file"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src+"/file", src+"/link"); err != nil {
		t.Fatal(err)
	}
	req := agentproto.FilesMoveBatchRequest{FilesBatchRequest: agentproto.FilesBatchRequest{DestDir: dst, Paths: []string{src + "/dir", src + "/file", src + "/link"}}, Overwrite: true}
	runTestBatch(t, t.Context(), s.handleFilesMoveBatch, req, "partial", "failed", "failed")
	assertBatchFile(t, src+"/dir/b", "new")
	assertBatchFile(t, dst+"/dir/a", "new")
	assertBatchFile(t, dst+"/dir/b/keep", "old")
	assertBatchFile(t, outside, "outside")
	req.Paths = req.Paths[:1]
	if err := os.Symlink(src+"/dir", root+"/alias"); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{src, src + "/dir", root + "/alias"} {
		req.DestDir = dest
		runTestBatch(t, t.Context(), s.handleFilesMoveBatch, req, "failed")
	}
	req.DestDir = dst
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runTestBatch(t, ctx, s.handleFilesMoveBatch, req, "failed")
	m := batchMover{policy: s.policy, overwrite: true}
	from, err := openMoveParent(s.policy, src)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := openMoveParent(s.policy, dst)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	if err := m.moveEntry(t.Context(), from, to, "dir", 0); err == nil || !strings.Contains(err.Error(), "条目数") {
		t.Fatalf("limit error: %v", err)
	}
	assertBatchFile(t, src+"/dir/b", "new")
}

func TestFileBatchExtractConcurrentPublication(t *testing.T) {
	root := t.TempDir()
	s := &Server{policy: NewPathPolicy([]string{root})}
	archive := filepath.Join(root, "shared.zip")
	writeTestZip(t, archive, map[string]string{"data": "ok"})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.extractUnique(t.Context(), s.policy, archive, root, defaultArchiveLimits())
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	assertBatchFile(t, root+"/shared/data", "ok")
	assertBatchFile(t, root+"/shared (2)/data", "ok")
}

func TestFileBatchExtractIndependentNamesAndCleanup(t *testing.T) {
	root := t.TempDir()
	s := &Server{policy: NewPathPolicy([]string{root})}
	batchTestFile(t, root+"/a/keep", "old")
	writeTestTar(t, root+"/a.TAR.GZ", true, map[string]string{"file": "tar"})
	writeTestZip(t, root+"/a.zip", map[string]string{"file": "zip"})
	writeTestZip(t, root+"/bad.zip", map[string]string{"../escape": "bad"})
	batchTestFile(t, root+"/broken.tar", "broken")
	req := agentproto.FilesBatchRequest{DestDir: root, Paths: []string{root + "/a.TAR.GZ", root + "/bad.zip", root + "/broken.tar", root + "/a.zip"}}
	items := runTestBatch(t, t.Context(), s.handleFilesExtractBatch, req, "success", "failed", "failed", "success")
	if items[0].Destination != root+"/a (2)" || items[3].Destination != root+"/a (3)" {
		t.Fatalf("%+v", items)
	}
	assertBatchFile(t, root+"/a/keep", "old")
	assertBatchFile(t, items[0].Destination+"/file", "tar")
	assertBatchFile(t, items[3].Destination+"/file", "zip")
	for _, name := range []string{"escape", "bad", "broken", ".nxpanel-extract-*"} {
		if matches, _ := filepath.Glob(root + "/" + name); len(matches) > 0 {
			t.Fatalf("unexpected output %v", matches)
		}
	}
}

func TestFileBatchRejectInvalidRequests(t *testing.T) {
	root := t.TempDir()
	s := &Server{policy: NewPathPolicy([]string{root})}
	for _, body := range []string{
		`{"paths":["/a","/a"],"dest_dir":"/tmp"}`,
		`{"paths":["/a","/b/c"],"dest_dir":"/tmp"}`,
		`{"paths":["/a"],"dest_dir":"/tmp","overwrite":true}`,
		`{"paths":["/a"],"dest_dir":"/tmp"}{}`,
		`{"paths":["/a","/b","/c","/d","/e","/f","/g","/h","/i"],"dest_dir":"/tmp"}`,
	} {
		w := httptest.NewRecorder()
		s.handleFilesExtractBatch(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != 400 {
			t.Fatalf("%d: %s", w.Code, body)
		}
	}
}
