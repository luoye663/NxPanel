// agent 包测试 — 日志 handler 和 tailFile 函数
package agent

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/luoye663/nxpanel/internal/app"
)

func TestTailFile_NotExist(t *testing.T) {
	lines, truncated, err := tailFile("/tmp/nonexistent_log_file_test.log", 200, 4*1024*1024)
	if err != nil {
		t.Fatalf("文件不存在不应报错: %v", err)
	}
	if len(lines) != 0 {
		t.Errorf("文件不存在应返回空数组，实际 %d 行", len(lines))
	}
	if truncated {
		t.Error("文件不存在时 truncated 应为 false")
	}
}

func TestTailFile_EmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.log")
	_ = os.WriteFile(path, []byte(""), 0644)

	lines, truncated, err := tailFile(path, 200, 4*1024*1024)
	if err != nil {
		t.Fatalf("不期望错误: %v", err)
	}
	if len(lines) != 0 {
		t.Errorf("空文件应返回空数组，实际 %d 行", len(lines))
	}
	if truncated {
		t.Error("空文件时 truncated 应为 false")
	}
}

func TestTailFile_SmallFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "small.log")
	content := "line1\nline2\nline3\n"
	_ = os.WriteFile(path, []byte(content), 0644)

	lines, truncated, err := tailFile(path, 200, 4*1024*1024)
	if err != nil {
		t.Fatalf("不期望错误: %v", err)
	}
	if len(lines) != 3 {
		t.Fatalf("期望 3 行，实际 %d 行", len(lines))
	}
	if lines[0] != "line1" {
		t.Errorf("第一行期望 line1，实际 %s", lines[0])
	}
	if lines[2] != "line3" {
		t.Errorf("第三行期望 line3，实际 %s", lines[2])
	}
	if truncated {
		t.Error("小文件不应 truncated")
	}
}

func TestTailFile_LimitLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limit.log")
	var sb strings.Builder
	for i := 0; i < 100; i++ {
		sb.WriteString("line content here\n")
	}
	_ = os.WriteFile(path, []byte(sb.String()), 0644)

	result, _, err := tailFile(path, 10, 4*1024*1024)
	if err != nil {
		t.Fatalf("不期望错误: %v", err)
	}
	if len(result) != 10 {
		t.Errorf("限制 10 行，实际 %d 行", len(result))
	}
}

func TestTailFile_LargeFile_Truncated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.log")

	// 创建一个超过 maxBytes 的文件
	var sb strings.Builder
	for i := 0; i < 10000; i++ {
		sb.WriteString("this is a log line with some content to make it larger\n")
	}
	_ = os.WriteFile(path, []byte(sb.String()), 0644)

	maxBytes := int64(1024) // 限制 1KB 来触发截断
	result, truncated, err := tailFile(path, 100, maxBytes)
	if err != nil {
		t.Fatalf("不期望错误: %v", err)
	}
	if !truncated {
		t.Error("大文件应 truncated=true")
	}
	if len(result) == 0 {
		t.Error("应返回至少 1 行")
	}
}

func TestServerClampReadBytesUsesConfig(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.Agent.MaxReadSize = "2M"
	server := &Server{cfg: cfg}

	got := server.clampReadBytes(8*1024*1024, 4*1024*1024)
	if got != 2*1024*1024 {
		t.Fatalf("期望按配置钳制到 2M，实际 %d", got)
	}
}

func TestTailFile_ExactMaxLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "exact.log")
	var sb strings.Builder
	for i := 0; i < 50; i++ {
		sb.WriteString("line content here\n")
	}
	_ = os.WriteFile(path, []byte(sb.String()), 0644)

	result, _, err := tailFile(path, 50, 4*1024*1024)
	if err != nil {
		t.Fatalf("不期望错误: %v", err)
	}
	if len(result) != 50 {
		t.Errorf("期望 50 行，实际 %d 行", len(result))
	}
}

func TestTailFile_OverMaxLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "over.log")
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		sb.WriteString("line content here\n")
	}
	_ = os.WriteFile(path, []byte(sb.String()), 0644)

	result, _, err := tailFile(path, 50, 4*1024*1024)
	if err != nil {
		t.Fatalf("不期望错误: %v", err)
	}
	if len(result) != 50 {
		t.Errorf("限制 50 行，实际 %d 行", len(result))
	}
}

func TestLogReadersBoundOversizedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oversized.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 4096)+" needle\nnormal\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lines, truncated, err := tailFileWithLineLimit(path, 10, 8192, 128)
	if err != nil || !truncated {
		t.Fatalf("tail oversized line: truncated=%v err=%v", truncated, err)
	}
	if len(lines[0]) > 160 || !strings.Contains(lines[0], "[truncated]") {
		t.Fatalf("tail returned unbounded or unmarked line: len=%d", len(lines[0]))
	}
	matched, _, truncated, _, err := searchLogFileWithLineLimit(path, "x", 10, 8192, true, 128)
	if err != nil || !truncated || len(matched) != 1 || len(matched[0]) > 160 {
		t.Fatalf("search oversized line was not bounded: lines=%d truncated=%v err=%v", len(matched), truncated, err)
	}
}

func BenchmarkLogWindow(b *testing.B) {
	for _, size := range []int{8 << 10, 4 << 20, 8 << 20} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "tail.log")
			line := strings.Repeat("x", 120) + " target\n"
			if err := os.WriteFile(path, []byte(strings.Repeat(line, size/len(line))), 0600); err != nil {
				b.Fatal(err)
			}
			b.Run("tail", func(b *testing.B) {
				for b.Loop() {
					lines, _, err := tailFile(path, 50, 4<<20)
					if err != nil || len(lines) != 50 {
						b.Fatal(err)
					}
				}
			})
			for _, keyword := range []string{"target", "absent"} {
				b.Run(keyword, func(b *testing.B) {
					for b.Loop() {
						_, n, _, _, err := searchLogFileWithLineLimit(path, keyword, 50, 8<<20, false, defaultLogLineBytes)
						if err != nil || (keyword == "target" && n != 50) || (keyword == "absent" && n != 0) {
							b.Fatal(err)
						}
					}
				})
			}
		})
	}
}

func TestLogWindowBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access")
	long := "prefix" + strings.Repeat("x", 3*logBlockSize) + "invisible"
	body := "ignore\nfirst\n\n" + long + "\nlast"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	got, truncated, err := tailFileWithLineLimit(path, 3, int64(len(body)-7), 6)
	if err != nil || !truncated || strings.Join(got, "|") != "first|prefix ... [truncated]|last" {
		t.Fatalf("tail: %v %v %v", got, truncated, err)
	}
	for _, q := range []string{"PREFIX", "invisible", ""} {
		lines, n, cut, _, err := searchLogFileWithLineLimit(path, q, 5, int64(len(body)+1), false, 6)
		if err != nil || !cut || (q == "PREFIX" && (n != 1 || lines[0] != "prefix ... [truncated]")) || (q == "invisible" && n != 0) || (q == "" && n != 4) {
			t.Fatalf("%q: %v %v %v", q, lines, cut, err)
		}
	}
}

func TestLogSearchCaseAndOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "case.log")
	if err := os.WriteFile(path, []byte("ÄBC\näbc\nÄbc\nabC\n"), 0600); err != nil {
		t.Fatal(err)
	}
	lines, _, cut, _, err := searchLogFileWithLineLimit(path, "äbc", 2, 1024, false, 256)
	if err != nil || !cut || strings.Join(lines, "|") != "ÄBC|äbc" {
		t.Fatalf("%q %v %v", lines, cut, err)
	}
	lines, _, cut, _, err = searchLogFileWithLineLimit(path, "äbc", 2, 1024, true, 256)
	if err != nil || cut || strings.Join(lines, "|") != "äbc" {
		t.Fatalf("%q %v %v", lines, cut, err)
	}
}
