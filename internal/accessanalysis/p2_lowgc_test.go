package accessanalysis

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestParseLineBytesAndAggregatorAddParsed(t *testing.T) {
	p, err := NewParser(string(FormatCombined), "", true)
	if err != nil {
		t.Fatalf("NewParser failed: %v", err)
	}

	raw := []byte(`203.0.113.42 - - [15/Dec/2026:10:20:30 +0800] "GET /api/items?page=2&sort=asc HTTP/1.1" 200 1234 "https://example.com/ref" "Mozilla/5.0"`)
	entry, ts, err := p.ParseLineBytes(raw)
	if err != nil {
		t.Fatalf("ParseLineBytes failed: %v", err)
	}
	if entry.TS != "2026-12-15T02:20:30Z" {
		t.Fatalf("TS = %q, want 2026-12-15T02:20:30Z", entry.TS)
	}
	if !ts.Equal(time.Date(2026, 12, 15, 2, 20, 30, 0, time.UTC)) {
		t.Fatalf("ts = %v, want 2026-12-15T02:20:30Z", ts)
	}
	if entry.IP != "203.0.113.42" || entry.Method != "GET" || entry.Path != "/api/items" || entry.RawPath != "/api/items?page=2&sort=asc" {
		t.Fatalf("unexpected entry fields: %+v", entry)
	}
	if entry.Status != 200 || entry.Bytes != 1234 || entry.Referer != "https://example.com/ref" || entry.UserAgent != "Mozilla/5.0" {
		t.Fatalf("unexpected status/meta: %+v", entry)
	}

	// Verify percent-encoded path still uses url.ParseRequestURI fallback identically.
	encEntry, _, err := p.ParseLineBytes([]byte(`198.51.100.7 - - [15/Dec/2026:10:21:00 +0800] "POST /a%20b/c?x=1 HTTP/1.1" 201 99 "-" "-"`))
	if err != nil {
		t.Fatalf("ParseLineBytes encoded failed: %v", err)
	}
	if encEntry.Path != "/a b/c" || encEntry.Method != "POST" {
		t.Fatalf("encoded path = %q method = %q, want '/a b/c' POST", encEntry.Path, encEntry.Method)
	}

	// Verify Aggregator.AddParsed populates hourly, paths, ips, and daily unique IPs.
	from := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	agg := NewAggregator(from, to)
	if !agg.AddParsed(entry, ts) {
		t.Fatal("AddParsed returned false for in-window entry")
	}
	if !agg.AddParsed(encEntry, ts.Add(30*time.Second)) {
		t.Fatal("AddParsed returned false for second in-window entry")
	}
	res := agg.Result()
	if len(res.Hourly) != 1 || res.Hourly[0].Requests != 2 || res.Hourly[0].UniqueIPs != 2 {
		t.Fatalf("unexpected hourly result: %+v", res.Hourly)
	}
	if res.DailyUniqueIPs["2026-12-15"] != 2 {
		t.Fatalf("daily unique ips = %d, want 2", res.DailyUniqueIPs["2026-12-15"])
	}
}

func TestParseCustomBytesPreindexedGroups(t *testing.T) {
	pattern := `^(?P<ip>\S+) (?P<time>\S+) (?P<method>\S+) (?P<path>\S+) (?P<status>\d+) (?P<bytes>\d+) (?P<referer>\S+) (?P<user_agent>\S+)$`
	p, err := NewParser(string(FormatCustom), pattern, true)
	if err != nil {
		t.Fatalf("NewParser custom failed: %v", err)
	}
	entry, ts, err := p.ParseLineBytes([]byte(`10.0.0.5 2026-12-15T03:04:05Z DELETE /v1/res?id=9 502 0 - sqlmap/1.7`))
	if err != nil {
		t.Fatalf("ParseLineBytes custom failed: %v", err)
	}
	if entry.Method != "DELETE" || entry.Path != "/v1/res" || entry.Status != 502 || !entry.IsAnomaly {
		t.Fatalf("unexpected custom entry: %+v", entry)
	}
	if !ts.Equal(time.Date(2026, 12, 15, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("unexpected custom ts: %v", ts)
	}
}

func TestSaveEntriesAndAnomaliesMultiRowBatch(t *testing.T) {
	database, r := newAtomicTestRepo(t)
	ctx := context.Background()

	const entryCount = 450
	const anomalyCount = 310
	entries := make([]Entry, entryCount)
	base := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	for i := 0; i < entryCount; i++ {
		entries[i] = Entry{
			TS:      base.Add(time.Duration(i) * time.Second).Format(time.RFC3339),
			IP:      fmt.Sprintf("198.51.100.%d", i%250+1),
			Method:  "GET",
			Path:    fmt.Sprintf("/item/%d", i),
			RawPath: fmt.Sprintf("/item/%d", i),
			Status:  200,
			Bytes:   128,
		}
	}
	anomalies := make([]Anomaly, anomalyCount)
	for i := 0; i < anomalyCount; i++ {
		anomalies[i] = Anomaly{
			Date:        "2026-12-15",
			Kind:        "high_404_path",
			Target:      fmt.Sprintf("/missing/%d", i),
			Requests:    3,
			Severity:    "medium",
			Reason:      "404 高频路径",
			FirstSeenAt: base.Format(time.RFC3339),
			LastSeenAt:  base.Format(time.RFC3339),
		}
	}

	settings := atomicTestSettings()
	settings.SaveEntries = true
	settings.MaxEntries = 1000
	result := &AgentScanResponse{
		Hourly:        []HourlyPoint{{Hour: "2026-12-15T01:00:00Z", Requests: entryCount, UniqueIPs: 250, Bytes: entryCount * 128}},
		EntriesSample: entries,
		Anomalies:     anomalies,
	}
	if err := r.SaveScanResult(ctx, "site_1", "/var/log/nginx/batch.log", "job_1", Cursor{Inode: 1, Offset: 100, FileSize: 100}, result, settings, 10); err != nil {
		t.Fatalf("SaveScanResult batch failed: %v", err)
	}

	var gotEntries, gotAnomalies int
	if err := database.QueryRow(`SELECT COUNT(*) FROM access_analysis_entries WHERE site_id = 'site_1'`).Scan(&gotEntries); err != nil {
		t.Fatalf("count entries: %v", err)
	}
	if err := database.QueryRow(`SELECT COUNT(*) FROM access_analysis_anomalies WHERE site_id = 'site_1'`).Scan(&gotAnomalies); err != nil {
		t.Fatalf("count anomalies: %v", err)
	}
	if gotEntries != entryCount {
		t.Fatalf("saved entries = %d, want %d", gotEntries, entryCount)
	}
	if gotAnomalies != anomalyCount {
		t.Fatalf("saved anomalies = %d, want %d", gotAnomalies, anomalyCount)
	}
}
