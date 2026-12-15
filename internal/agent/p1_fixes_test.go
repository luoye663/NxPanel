package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luoye663/nxpanel/internal/accessanalysis"
	"github.com/luoye663/nxpanel/internal/app"
)

func TestAccessScanFreezesCursorBeforeFutureWindowLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	yesterday := `127.0.0.1 - - [25/Jul/2026:23:00:00 +0000] "GET /y HTTP/1.1" 200 10 "-" "test"` + "\n"
	today := `127.0.0.1 - - [26/Jul/2026:01:00:00 +0000] "GET /t HTTP/1.1" 200 20 "-" "test"` + "\n"
	if err := os.WriteFile(path, []byte(yesterday+today), 0644); err != nil {
		t.Fatal(err)
	}
	parser, err := accessanalysis.NewParser("combined", "", false)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 7, 25, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	agg := accessanalysis.NewAggregator(from, to)
	budget := &accessScanBudget{bytesRemaining: 1 << 20, linesRemaining: 100}

	cursor, scanned, skipped, truncated, errs := scanAccessLogFile(context.Background(), path, parser, agg, accessanalysis.Cursor{}, budget, 32*1024)
	if scanned != 1 || skipped != 0 || truncated || len(errs) != 0 {
		t.Fatalf("yesterday scan: scanned=%d skipped=%d truncated=%v errs=%v", scanned, skipped, truncated, errs)
	}
	if cursor.Offset != int64(len(yesterday)) {
		t.Fatalf("cursor advanced past today's uncounted line: got %d, want %d", cursor.Offset, len(yesterday))
	}

	// 今日扫描应从昨日冻结的游标位置继续，精准统计今日行。
	todayAgg := accessanalysis.NewAggregator(to, to.Add(24*time.Hour))
	todayBudget := &accessScanBudget{bytesRemaining: 1 << 20, linesRemaining: 100}
	_, scanned2, _, _, _ := scanAccessLogFile(context.Background(), path, parser, todayAgg, cursor, todayBudget, 32*1024)
	if scanned2 != 1 {
		t.Fatalf("today scan missed lines after historical scan: scanned=%d want 1", scanned2)
	}
}

func TestAccessScanCompressedRotatedLogAndDeduplicates(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "access.log")
	if err := os.WriteFile(basePath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	gzPath := filepath.Join(dir, "access.log.20260725_000000.gz")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	line := `192.0.2.5 - - [25/Jul/2026:12:00:00 +0000] "GET /gz HTTP/1.1" 200 50 "-" "test"` + "\n"
	_, _ = zw.Write([]byte(line + line))
	_ = zw.Close()
	if err := os.WriteFile(gzPath, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	// 同前缀无关文件不应被 rotatedLogCandidates 匹配
	if err := os.WriteFile(filepath.Join(dir, "access.log.unrelated"), []byte(line), 0644); err != nil {
		t.Fatal(err)
	}

	candidates := rotatedLogCandidates(basePath, 10)
	if len(candidates) != 1 || candidates[0] != gzPath {
		t.Fatalf("rotatedLogCandidates = %v, want [%s]", candidates, gzPath)
	}

	parser, _ := accessanalysis.NewParser("combined", "", false)
	from := time.Date(2026, 7, 25, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	agg1 := accessanalysis.NewAggregator(from, to)
	cur, scanned, skipped, truncated, errs := scanCompressedAccessLogFile(context.Background(), gzPath, parser, agg1, accessanalysis.Cursor{}, &accessScanBudget{bytesRemaining: 1 << 20, linesRemaining: 100}, 32*1024)
	if scanned != 2 || skipped != 0 || truncated || len(errs) != 0 || cur.Offset == 0 {
		t.Fatalf("first gz scan failed: cur=%+v scanned=%d skipped=%d truncated=%v errs=%v", cur, scanned, skipped, truncated, errs)
	}

	// 二次扫描携带已持久化游标应直接跳过，不重复累加。
	agg2 := accessanalysis.NewAggregator(from, to)
	_, scanned2, _, _, _ := scanCompressedAccessLogFile(context.Background(), gzPath, parser, agg2, cur, &accessScanBudget{bytesRemaining: 1 << 20, linesRemaining: 100}, 32*1024)
	if scanned2 != 0 {
		t.Fatalf("second gz scan double-counted: scanned=%d want 0", scanned2)
	}
}

func TestRotatedLogTailAndSearchRejectGzip(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "access.log")
	gzName := "access.log.20260725_000000.gz"
	gzPath := filepath.Join(dir, gzName)
	_ = os.WriteFile(basePath, []byte("ok\n"), 0644)
	_ = os.WriteFile(gzPath, []byte("gzip-bytes"), 0644)

	s := &Server{cfg: &app.Config{}, policy: NewPathPolicy([]string{dir})}

	tailBody, _ := json.Marshal(rotatedLogTailRequest{BasePath: basePath, Name: gzName, MaxLines: 10})
	rec := httptest.NewRecorder()
	s.handleRotatedLogTail(rec, httptest.NewRequest(http.MethodPost, "/internal/v1/logs/rotated/tail", bytes.NewReader(tailBody)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), ".gz") {
		t.Fatalf("handleRotatedLogTail on .gz = %d %s", rec.Code, rec.Body.String())
	}

	searchBody, _ := json.Marshal(logSearchRequest{Path: gzPath, Keyword: "ok", MaxLines: 10})
	rec2 := httptest.NewRecorder()
	s.handleLogSearch(rec2, httptest.NewRequest(http.MethodPost, "/internal/v1/logs/search", bytes.NewReader(searchBody)))
	if rec2.Code != http.StatusBadRequest || !strings.Contains(rec2.Body.String(), ".gz") {
		t.Fatalf("handleLogSearch on .gz = %d %s", rec2.Code, rec2.Body.String())
	}
}

func TestParseLogRotateSizeRejectsInt64Overflow(t *testing.T) {
	if _, err := parseLogRotateSize("9999999999G"); err == nil {
		t.Fatal("expected overflow error for 9999999999G")
	}
	if size, err := parseLogRotateSize("10G"); err != nil || size != 10*1024*1024*1024 {
		t.Fatalf("10G got size=%d err=%v", size, err)
	}
}

func TestReloadBarrierFallsBackToPPIDWhenProcChildrenMissing(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "nginx")
	if err := os.WriteFile(exe, []byte("test executable"), 0755); err != nil {
		t.Fatal(err)
	}
	writeProcWithPPID := func(pid, ppid, start, cmd string) {
		dir := filepath.Join(root, pid)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		fields := make([]string, 20)
		for i := range fields {
			fields[i] = "0"
		}
		fields[0] = "S"
		fields[1] = ppid
		fields[19] = start
		if err := writeFileAtomic(filepath.Join(dir, "stat"), []byte(fmt.Sprintf("%s (nginx) %s", pid, strings.Join(fields, " "))), 0644); err != nil {
			t.Fatal(err)
		}
		if err := writeFileAtomic(filepath.Join(dir, "cmdline"), []byte(cmd), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(exe, filepath.Join(dir, "exe")); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
	}
	// 不创建 task/10/children（模拟未启用 CONFIG_PROC_CHILDREN 内核）
	writeProcWithPPID("10", "1", "100", "nginx: master process nginx -c /etc/nginx/nginx.conf")
	writeProcWithPPID("11", "10", "101", "nginx: worker process")

	wait, err := newGenerationProbe(root, exe, "/etc/nginx/nginx.conf", "/etc/nginx/nginx.conf")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- wait(ctx) }()

	// 新 worker 启动，旧 worker 退出
	writeProcWithPPID("12", "10", "102", "nginx: worker process")
	if err := writeFileAtomic(filepath.Join(root, "11/cmdline"), []byte("nginx: worker process is shutting down"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("ppid fallback failed to observe worker generation switch: %v", err)
	}
}

func TestTransactionRollbackRestoresSymlinkInsteadOfRegularFile(t *testing.T) {
	dir := t.TempDir()
	available := filepath.Join(dir, "sites-available", "a.conf")
	enabled := filepath.Join(dir, "sites-enabled", "a.conf")
	if err := os.MkdirAll(filepath.Dir(available), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(enabled), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(available, []byte("server {}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(available, enabled); err != nil {
		t.Fatal(err)
	}

	tx, err := NewTransaction("op_symlink_rb", filepath.Join(dir, "backups"), NewPathPolicy([]string{dir}), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Apply(context.Background(), []FileChange{{Type: "remove", Path: enabled}}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if _, err := os.Lstat(enabled); !os.IsNotExist(err) {
		t.Fatalf("expected symlink removed, got err=%v", err)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	info, err := os.Lstat(enabled)
	if err != nil {
		t.Fatalf("Lstat after rollback failed: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("rollback corrupted symlink into regular file: mode=%v", info.Mode())
	}
	target, err := os.Readlink(enabled)
	if err != nil || target != available {
		t.Fatalf("symlink target = %q err=%v, want %q", target, err, available)
	}
}
