package agent

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/luoye663/nxpanel/internal/accessanalysis"
)

const (
	accessScanRequestBodyMaxBytes = 1 << 20
	accessScanMaxGzipRatio        = 100
	accessScanGzipMinAllowance    = 1 << 20
)

func (s *Server) handleAccessAnalysisScan(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, accessScanRequestBodyMaxBytes)
	var req accessanalysis.AgentScanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "请求体格式错误: "+err.Error())
		return
	}
	if req.Path == "" {
		writeAgentError(w, http.StatusBadRequest, "path 不能为空")
		return
	}
	if _, err := s.getPolicy().Validate(req.Path); err != nil {
		writeAgentError(w, http.StatusForbidden, "路径不允许: "+err.Error())
		return
	}
	from, err := time.Parse(time.RFC3339, req.FromTime)
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, "from_time 格式错误")
		return
	}
	to, err := time.Parse(time.RFC3339, req.ToTime)
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, "to_time 格式错误")
		return
	}
	parser, err := accessanalysis.NewParser(req.Format, req.CustomPattern, req.NormalizeQuery)
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, err.Error())
		return
	}
	limits := s.accessScanLimits()
	req.MaxBytes = clampRequested(req.MaxBytes, limits.maxBytes)
	req.MaxLines = clampRequested(req.MaxLines, limits.maxLines)
	aggregationLimits := requestedAggregationLimits(&req, limits.aggregation)
	ctx, cancel := context.WithTimeout(r.Context(), limits.timeout)
	defer cancel()

	agg := accessanalysis.NewAggregatorWithLimits(from, to, aggregationLimits)
	result := accessanalysis.AgentScanResponse{Cursor: req.Cursor}
	var paths []string
	if req.IncludeRotated {
		paths = append(paths, rotatedLogCandidates(req.Path, limits.rotatedFiles)...)
	}
	paths = append(paths, req.Path)
	budget := &accessScanBudget{bytesRemaining: req.MaxBytes, linesRemaining: req.MaxLines}
	for _, path := range paths {
		if _, err := s.getPolicy().Validate(path); err != nil {
			continue
		}
		var (
			fileCursor accessanalysis.Cursor
			scanned    int64
			skipped    int64
			truncated  bool
			errors     []string
		)
		if path == req.Path {
			fileCursor, scanned, skipped, truncated, errors = scanAccessLogFile(ctx, path, parser, agg, req.Cursor, budget, limits.maxLineBytes)
			result.Cursor = fileCursor
		} else {
			prev := req.RotatedCursors[path]
			if isGzipLogPath(path) {
				fileCursor, scanned, skipped, truncated, errors = scanCompressedAccessLogFile(ctx, path, parser, agg, prev, budget, limits.maxLineBytes)
			} else {
				fileCursor, scanned, skipped, truncated, errors = scanAccessLogFile(ctx, path, parser, agg, prev, budget, limits.maxLineBytes)
			}
			if fileCursor.Inode != 0 && fileCursor != prev {
				if result.RotatedCursors == nil {
					result.RotatedCursors = make(map[string]accessanalysis.Cursor)
				}
				result.RotatedCursors[path] = fileCursor
			}
		}
		result.ScannedLines += scanned
		result.SkippedLines += skipped
		result.Truncated = result.Truncated || truncated
		if len(result.ParseErrors) < 20 {
			result.ParseErrors = append(result.ParseErrors, errors...)
			if len(result.ParseErrors) > 20 {
				result.ParseErrors = result.ParseErrors[:20]
			}
		}
		if result.Truncated {
			break
		}
	}
	aggResult := agg.Result()
	result.DailyUniqueIPs = aggResult.DailyUniqueIPs
	result.Hourly = aggResult.Hourly
	result.Paths = aggResult.Paths
	result.IPs = aggResult.IPs
	result.EntriesSample = aggResult.EntriesSample
	result.Anomalies = aggResult.Anomalies
	result.Truncation = aggResult.Truncation
	result.Truncated = result.Truncated || aggResult.Truncation.Truncated
	writeAgentOK(w, result)
}

func (s *Server) handleAccessAnalysisFormatDetect(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, accessScanRequestBodyMaxBytes)
	var req accessanalysis.AgentFormatDetectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "请求体格式错误: "+err.Error())
		return
	}
	if req.Path == "" {
		writeAgentError(w, http.StatusBadRequest, "path 不能为空")
		return
	}
	if _, err := s.getPolicy().Validate(req.Path); err != nil {
		writeAgentError(w, http.StatusForbidden, "路径不允许: "+err.Error())
		return
	}
	if req.MaxLines <= 0 || req.MaxLines > 50 {
		req.MaxLines = 20
	}
	sample, err := readHeadLines(req.Path, req.MaxLines, s.accessScanLimits().maxLineBytes)
	if err != nil {
		writeAgentError(w, http.StatusInternalServerError, "读取日志样本失败: "+err.Error())
		return
	}
	writeAgentOK(w, accessanalysis.DetectFormatFromSample(sample))
}

type accessScanBudget struct {
	bytesRemaining int64
	linesRemaining int64
}

func clampRequested(value, maximum int64) int64 {
	if value <= 0 || value > maximum {
		return maximum
	}
	return value
}

func clampRequestedInt(value, maximum int) int {
	if value <= 0 || value > maximum {
		return maximum
	}
	return value
}

func requestedAggregationLimits(req *accessanalysis.AgentScanRequest, configured accessanalysis.AggregationLimits) accessanalysis.AggregationLimits {
	if !req.CollectEntries {
		req.MaxEntries = 0
		configured.Entries = 0
		return configured
	}
	req.MaxEntries = clampRequestedInt(req.MaxEntries, configured.Entries)
	configured.Entries = req.MaxEntries
	return configured
}

func scanAccessLogFile(ctx context.Context, path string, parser *accessanalysis.Parser, agg *accessanalysis.Aggregator, cursor accessanalysis.Cursor, budget *accessScanBudget, maxLineBytes int) (accessanalysis.Cursor, int64, int64, bool, []string) {
	file, err := os.Open(path)
	if err != nil {
		return cursor, 0, 0, false, []string{err.Error()}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return cursor, 0, 0, false, []string{err.Error()}
	}
	inode := inodeOf(info)
	startOffset := cursor.Offset
	if cursor.Inode != inode || cursor.FileSize > info.Size() || startOffset < 0 || startOffset > info.Size() {
		startOffset = 0
	}
	if startOffset > 0 {
		_, _ = file.Seek(startOffset, 0)
	}

	limited := &io.LimitedReader{R: file, N: budget.bytesRemaining}
	reader := bufio.NewReaderSize(limited, maxLineBytes+1)
	var scanned, skipped, readBytes int64
	parseErrors := []string{}
	truncated := false
	windowEnd := agg.To()
	cursorFrozen := false
	frozenOffset := startOffset
	for budget.linesRemaining > 0 && budget.bytesRemaining > 0 {
		select {
		case <-ctx.Done():
			truncated = true
			finalOffset := startOffset + readBytes
			if cursorFrozen {
				finalOffset = frozenOffset
			}
			return accessanalysis.Cursor{Inode: inode, Offset: finalOffset, FileSize: info.Size()}, scanned, skipped, truncated, parseErrors
		default:
		}
		lineStart := readBytes
		line, consumed, oversized, err := readBoundedLine(reader, maxLineBytes)
		if consumed == 0 && err != nil {
			break
		}
		readBytes += consumed
		budget.bytesRemaining -= consumed
		if err == io.EOF && limited.N == 0 && startOffset+readBytes < info.Size() && (len(line) == 0 || line[len(line)-1] != '\n') {
			// The request byte budget ended inside this physical line. Rewind the
			// persisted cursor so the next scan reparses the complete line.
			finalOffset := startOffset + lineStart
			if cursorFrozen {
				finalOffset = frozenOffset
			}
			return accessanalysis.Cursor{Inode: inode, Offset: finalOffset, FileSize: info.Size()}, scanned, skipped, true, parseErrors
		}
		budget.linesRemaining--
		if oversized {
			skipped++
			if err != nil && err != io.EOF {
				parseErrors = appendParseError(parseErrors, err)
			}
			continue
		}
		entry, parseErr := parser.ParseLine(string(line))
		if parseErr != nil {
			skipped++
			if len(parseErrors) < 20 {
				parseErrors = append(parseErrors, accessanalysis.TruncateUTF8(parseErr.Error(), accessanalysis.MaxAnomalyReasonBytes))
			}
			continue
		}
		if !windowEnd.IsZero() {
			if ts, tsErr := time.Parse(time.RFC3339, entry.TS); tsErr == nil && !ts.Before(windowEnd) {
				// 遇到扫描窗口之后的更新日志行时冻结游标在该行之前，避免历史范围扫描吞掉后续未统计的日志。
				if !cursorFrozen {
					cursorFrozen = true
					frozenOffset = startOffset + lineStart
				}
				if err != nil {
					break
				}
				continue
			}
		}
		if agg.Add(entry) {
			scanned++
		}
		if err != nil {
			break
		}
	}
	if budget.linesRemaining <= 0 || budget.bytesRemaining <= 0 || ctx.Err() != nil {
		truncated = true
	}
	finalOffset := startOffset + readBytes
	if cursorFrozen {
		finalOffset = frozenOffset
	}
	return accessanalysis.Cursor{Inode: inode, Offset: finalOffset, FileSize: info.Size()}, scanned, skipped, truncated, parseErrors
}

func isGzipLogPath(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".gz")
}

// scanCompressedAccessLogFile 在共享字节/行数/时间及解压比预算内流式扫描 .gz 切割日志。
func scanCompressedAccessLogFile(ctx context.Context, path string, parser *accessanalysis.Parser, agg *accessanalysis.Aggregator, prev accessanalysis.Cursor, budget *accessScanBudget, maxLineBytes int) (accessanalysis.Cursor, int64, int64, bool, []string) {
	file, err := os.Open(path)
	if err != nil {
		return prev, 0, 0, false, []string{err.Error()}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return prev, 0, 0, false, []string{err.Error()}
	}
	inode := inodeOf(info)
	if prev.Inode == inode && prev.FileSize == info.Size() && prev.Offset >= info.Size() && info.Size() > 0 {
		return prev, 0, 0, false, nil
	}

	gz, err := gzip.NewReader(file)
	if err != nil {
		return prev, 0, 0, false, []string{fmt.Sprintf("解压切割日志失败 %s: %v", filepath.Base(path), err)}
	}
	defer gz.Close()

	maxAllowed := budget.bytesRemaining
	ratioCap := info.Size() * accessScanMaxGzipRatio
	if ratioCap < accessScanGzipMinAllowance {
		ratioCap = accessScanGzipMinAllowance
	}
	if ratioCap < maxAllowed {
		maxAllowed = ratioCap
	}
	limited := &io.LimitedReader{R: gz, N: maxAllowed}
	reader := bufio.NewReaderSize(limited, maxLineBytes+1)
	var scanned, skipped int64
	parseErrors := []string{}
	truncated := false
	windowEnd := agg.To()
	sawFutureLine := false

	for budget.linesRemaining > 0 && budget.bytesRemaining > 0 && limited.N > 0 {
		select {
		case <-ctx.Done():
			return prev, scanned, skipped, true, parseErrors
		default:
		}
		line, consumed, oversized, err := readBoundedLine(reader, maxLineBytes)
		if consumed == 0 && err != nil {
			if err != io.EOF {
				parseErrors = appendParseError(parseErrors, err)
			}
			break
		}
		budget.bytesRemaining -= consumed
		budget.linesRemaining--
		if oversized {
			skipped++
			if err != nil && err != io.EOF {
				parseErrors = appendParseError(parseErrors, err)
			}
			continue
		}
		entry, parseErr := parser.ParseLine(string(line))
		if parseErr != nil {
			skipped++
			if len(parseErrors) < 20 {
				parseErrors = append(parseErrors, accessanalysis.TruncateUTF8(parseErr.Error(), accessanalysis.MaxAnomalyReasonBytes))
			}
			continue
		}
		if !windowEnd.IsZero() {
			if ts, tsErr := time.Parse(time.RFC3339, entry.TS); tsErr == nil && !ts.Before(windowEnd) {
				sawFutureLine = true
				if err != nil {
					break
				}
				continue
			}
		}
		if agg.Add(entry) {
			scanned++
		}
		if err != nil {
			if err != io.EOF {
				parseErrors = appendParseError(parseErrors, err)
			}
			break
		}
	}
	if budget.linesRemaining <= 0 || budget.bytesRemaining <= 0 || limited.N <= 0 || ctx.Err() != nil {
		truncated = true
	}
	if truncated || sawFutureLine {
		return prev, scanned, skipped, truncated, parseErrors
	}
	return accessanalysis.Cursor{Inode: inode, Offset: info.Size(), FileSize: info.Size()}, scanned, skipped, false, parseErrors
}

func inodeOf(info os.FileInfo) uint64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Ino
	}
	return 0
}

func rotatedLogCandidates(path string, maxFiles int) []string {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	items := make([]string, 0)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !isRotatedLogName(base, name) {
			continue
		}
		items = append(items, filepath.Join(dir, name))
	}
	sort.Strings(items)
	if maxFiles >= 0 && len(items) > maxFiles {
		items = items[len(items)-maxFiles:]
	}
	return items
}

func readHeadLines(path string, maxLines, maxLineBytes int) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	defer file.Close()
	reader := bufio.NewScanner(file)
	reader.Buffer(make([]byte, 4096), maxLineBytes)
	lines := []string{}
	for reader.Scan() && len(lines) < maxLines {
		lines = append(lines, reader.Text())
	}
	if err := reader.Err(); err != nil {
		return "", fmt.Errorf("读取样本失败: %w", err)
	}
	return strings.Join(lines, "\n"), nil
}

// 普通行借用 reader 的缓冲区，调用方必须在下一次读取前消费。跨块时仅保留
// 上限内的前缀，但仍读完整行并计入游标，避免把超长行的尾部当成新记录。
func readBoundedLine(reader *bufio.Reader, maxLineBytes int) ([]byte, int64, bool, error) {
	var line []byte
	var consumed int64
	for {
		fragment, err := reader.ReadSlice('\n')
		consumed += int64(len(fragment))
		part := fragment[:min(len(fragment), maxLineBytes-len(line))]
		if err != bufio.ErrBufferFull {
			if line == nil {
				return part, consumed, len(fragment) > maxLineBytes, err
			}
			return append(line, part...), consumed, consumed > int64(maxLineBytes), err
		}
		line = append(line, part...)
	}
}

func appendParseError(current []string, err error) []string {
	if err != nil && len(current) < 20 {
		return append(current, accessanalysis.TruncateUTF8(err.Error(), accessanalysis.MaxAnomalyReasonBytes))
	}
	return current
}
