package accessanalysis

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestCustomPatternFailureRateUsesMatchedCount(t *testing.T) {
	pattern := `^(?P<ip>\S+) \[(?P<time>[^\]]+)\] (?P<method>\S+) (?P<path>\S+) (?P<status>\d+) (?P<bytes>\d+)$`
	line := "192.0.2.1 [2026-07-26T01:02:03Z] GET /ok 200 42"
	sample := strings.Repeat(line+"\n", 20)

	resp := TestCustomPattern(pattern, sample)
	if !resp.Parseable {
		t.Fatalf("expected Parseable=true, got %+v", resp)
	}
	if resp.FailureRate != 0 {
		t.Fatalf("20/20 matching lines should have FailureRate=0, got %v", resp.FailureRate)
	}
	if len(resp.Samples) != 5 {
		t.Fatalf("expected 5 sample entries, got %d", len(resp.Samples))
	}
}

func TestTakeQuotedHandlesEscapedTrailingBackslash(t *testing.T) {
	q, rest, err := takeQuoted(`"GET /path\\"" 200 12`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if q != `GET /path\\` || rest != `" 200 12` {
		t.Fatalf("got q=%q rest=%q", q, rest)
	}

	parser, err := NewParser("combined", "", false)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := parser.ParseLine(`192.0.2.1 - - [26/Jul/2026:03:00:00 +0000] "GET /ok HTTP/1.1" 200 99 "https://ref.example/\\" "TestUA"`)
	if err != nil {
		t.Fatalf("ParseLine failed on trailing escaped backslash in referer: %v", err)
	}
	if entry.UserAgent != "TestUA" {
		t.Fatalf("UserAgent = %q, want TestUA", entry.UserAgent)
	}
}

func TestSaveDailyUsesDeduplicatedDailyUniqueIPs(t *testing.T) {
	database, analysisRepo := newAtomicTestRepo(t)
	from := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	agg := NewAggregator(from, from.Add(24*time.Hour))
	// 同一 IP 跨 3 个不同小时访问，日独立 IP 应为 1 而非 3。
	for h := 0; h < 3; h++ {
		agg.Add(Entry{
			TS:     from.Add(time.Duration(h) * time.Hour).Format(time.RFC3339),
			IP:     "192.0.2.9",
			Method: "GET",
			Path:   "/a",
			Status: 200,
			Bytes:  10,
		})
	}
	res := agg.Result()
	if res.DailyUniqueIPs["2026-07-26"] != 1 {
		t.Fatalf("DailyUniqueIPs = %+v, want 1", res.DailyUniqueIPs)
	}
	settings := atomicTestSettings()
	settings.SaveEntries = true
	if err := analysisRepo.SaveScanResult(context.Background(), "site_1", "/tmp/access.log", "job_1", Cursor{Inode: 2, Offset: 100, FileSize: 100}, &res, settings, 5); err != nil {
		t.Fatalf("SaveScanResult failed: %v", err)
	}
	var uniqueIPs, requests int64
	if err := database.QueryRow(`SELECT requests, unique_ips FROM access_analysis_daily WHERE site_id = 'site_1' AND date = '2026-07-26'`).Scan(&requests, &uniqueIPs); err != nil {
		t.Fatal(err)
	}
	if requests != 3 || uniqueIPs != 1 {
		t.Fatalf("daily requests=%d unique_ips=%d, want 3 and 1", requests, uniqueIPs)
	}

	// 验证流式 CSV 导出结果完整
	var buf bytes.Buffer
	svc := &Service{repo: analysisRepo}
	if err := svc.repo.StreamPaths(context.Background(), "site_1", Query{From: "2026-07-26", To: "2026-07-26"}, 100, func(p PathStat) error {
		buf.WriteString(p.Path)
		return nil
	}); err != nil || buf.String() != "/a" {
		t.Fatalf("StreamPaths got %q err=%v", buf.String(), err)
	}
}
