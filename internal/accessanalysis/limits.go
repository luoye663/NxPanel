package accessanalysis

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	MaxIPBytes            = 64
	MaxMethodBytes        = 16
	MaxPathBytes          = 2048
	MaxRefererBytes       = 2048
	MaxUserAgentBytes     = 1024
	MaxAnomalyReasonBytes = 512
	MaxAnomalyKindBytes   = 64
	MaxSeverityBytes      = 16
	MaxDateBytes          = 10
	MaxTimestampBytes     = 20
	MaxScanHourlyResults  = 1000
	MaxScanPathResults    = 50000
	MaxScanIPResults      = 50000
	MaxScanAnomalies      = 10000
	MaxScanEntries        = 100000
	MaxScanParseErrors    = 20
	MaxScanRotatedCursors = 64
)

type AggregationLimits struct {
	Paths         int
	IPs           int
	Hourly        int
	Anomalies     int
	Entries       int
	TotalDistinct int
}

func DefaultAggregationLimits() AggregationLimits {
	return AggregationLimits{Paths: 10000, IPs: 10000, Hourly: 1000, Anomalies: 1000, Entries: 100000, TotalDistinct: 50000}
}

func NormalizeEntryStrings(entry Entry) Entry {
	entry.IP = truncateUTF8(entry.IP, MaxIPBytes)
	entry.Method = truncateUTF8(entry.Method, MaxMethodBytes)
	entry.Path = truncateUTF8(entry.Path, MaxPathBytes)
	entry.RawPath = truncateUTF8(entry.RawPath, MaxPathBytes)
	entry.Referer = truncateUTF8(entry.Referer, MaxRefererBytes)
	entry.UserAgent = truncateUTF8(entry.UserAgent, MaxUserAgentBytes)
	entry.AnomalyReason = truncateUTF8(entry.AnomalyReason, MaxAnomalyReasonBytes)
	return entry
}

func TruncateUTF8(value string, maxBytes int) string {
	return truncateUTF8(value, maxBytes)
}

func normalizePathStat(item PathStat) PathStat {
	item.Path = truncateUTF8(item.Path, MaxPathBytes)
	return item
}

func normalizeIPStat(item IPStat) IPStat {
	item.IP = truncateUTF8(item.IP, MaxIPBytes)
	item.SampleUserAgent = truncateUTF8(item.SampleUserAgent, MaxUserAgentBytes)
	return item
}

func normalizeAnomaly(item Anomaly) Anomaly {
	item.Kind = truncateUTF8(item.Kind, MaxAnomalyKindBytes)
	item.Target = truncateUTF8(item.Target, MaxPathBytes)
	item.Severity = truncateUTF8(item.Severity, MaxSeverityBytes)
	item.Reason = truncateUTF8(item.Reason, MaxAnomalyReasonBytes)
	return item
}

func parseASCII2(s string, off int) (int, bool) {
	a, b := s[off]-'0', s[off+1]-'0'
	if a > 9 || b > 9 {
		return 0, false
	}
	return int(a)*10 + int(b), true
}

func parseASCII4(s string, off int) (int, bool) {
	hi, ok1 := parseASCII2(s, off)
	lo, ok2 := parseASCII2(s, off+2)
	if !ok1 || !ok2 {
		return 0, false
	}
	return hi*100 + lo, true
}

func daysInMonth(year, month int) int {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if (year%4 == 0 && year%100 != 0) || year%400 == 0 {
			return 29
		}
		return 28
	default:
		return 0
	}
}

func validateDate(value string) error {
	if len(value) != MaxDateBytes || value[4] != '-' || value[7] != '-' {
		return fmt.Errorf("日期必须是 YYYY-MM-DD 格式")
	}
	year, okY := parseASCII4(value, 0)
	month, okM := parseASCII2(value, 5)
	day, okD := parseASCII2(value, 8)
	if !okY || !okM || !okD || month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) {
		return fmt.Errorf("日期必须是有效的 YYYY-MM-DD")
	}
	return nil
}

func validateTimestamp(value string) error {
	if len(value) != MaxTimestampBytes {
		return fmt.Errorf("时间戳必须是 UTC RFC3339 格式")
	}
	if value[4] != '-' || value[7] != '-' || value[10] != 'T' || value[13] != ':' || value[16] != ':' || value[19] != 'Z' {
		return fmt.Errorf("时间戳必须是 UTC RFC3339 格式")
	}
	if err := validateDate(value[:10]); err != nil {
		return fmt.Errorf("时间戳必须是 UTC RFC3339 格式")
	}
	hour, okH := parseASCII2(value, 11)
	minute, okMin := parseASCII2(value, 14)
	second, okS := parseASCII2(value, 17)
	if !okH || !okMin || !okS || hour > 23 || minute > 59 || second > 59 {
		return fmt.Errorf("时间戳必须是 UTC RFC3339 格式")
	}
	return nil
}

func validateHour(value string) error {
	if err := validateTimestamp(value); err != nil {
		return err
	}
	if value[14] != '0' || value[15] != '0' || value[17] != '0' || value[18] != '0' {
		return fmt.Errorf("小时聚合时间必须对齐整点")
	}
	return nil
}

func validateScanResultMetadata(result *AgentScanResponse) error {
	if result == nil {
		return fmt.Errorf("Agent 扫描结果不能为空")
	}
	for _, item := range result.Hourly {
		if err := validateHour(item.Hour); err != nil {
			return fmt.Errorf("无效小时聚合 %q: %w", item.Hour, err)
		}
	}
	for _, item := range result.Paths {
		if err := validateDate(item.Date); err != nil {
			return fmt.Errorf("无效路径聚合日期 %q: %w", item.Date, err)
		}
		if err := validateTimestamp(item.LastSeenAt); err != nil {
			return fmt.Errorf("无效路径聚合时间: %w", err)
		}
	}
	for _, item := range result.IPs {
		if err := validateDate(item.Date); err != nil {
			return fmt.Errorf("无效 IP 聚合日期 %q: %w", item.Date, err)
		}
		if err := validateTimestamp(item.FirstSeenAt); err != nil {
			return fmt.Errorf("无效 IP 首次时间: %w", err)
		}
		if err := validateTimestamp(item.LastSeenAt); err != nil {
			return fmt.Errorf("无效 IP 最后时间: %w", err)
		}
	}
	for _, item := range result.EntriesSample {
		if err := validateTimestamp(item.TS); err != nil {
			return fmt.Errorf("无效明细时间: %w", err)
		}
	}
	for _, item := range result.Anomalies {
		if err := validateDate(item.Date); err != nil {
			return fmt.Errorf("无效异常日期 %q: %w", item.Date, err)
		}
		if item.Kind == "" || len(item.Kind) > MaxAnomalyKindBytes || !utf8.ValidString(item.Kind) {
			return fmt.Errorf("异常 kind 必须是 1-%d 字节的 UTF-8 字符串", MaxAnomalyKindBytes)
		}
		if err := validateTimestamp(item.FirstSeenAt); err != nil {
			return fmt.Errorf("无效异常首次时间: %w", err)
		}
		if err := validateTimestamp(item.LastSeenAt); err != nil {
			return fmt.Errorf("无效异常最后时间: %w", err)
		}
	}
	for date, count := range result.DailyUniqueIPs {
		if err := validateDate(date); err != nil {
			return fmt.Errorf("无效日独立 IP 日期 %q: %w", date, err)
		}
		if count < 0 {
			return fmt.Errorf("日独立 IP 计数不能为负数")
		}
	}
	return nil
}

func validateScanResultBounds(result *AgentScanResponse, settings *Settings) error {
	if result == nil {
		return fmt.Errorf("Agent 扫描结果不能为空")
	}
	if settings == nil {
		return fmt.Errorf("访问分析设置不能为空")
	}
	if len(result.Hourly) > MaxScanHourlyResults {
		return fmt.Errorf("小时聚合数量超过上限 %d", MaxScanHourlyResults)
	}
	if len(result.Paths) > MaxScanPathResults {
		return fmt.Errorf("路径聚合数量超过上限 %d", MaxScanPathResults)
	}
	if len(result.IPs) > MaxScanIPResults {
		return fmt.Errorf("IP 聚合数量超过上限 %d", MaxScanIPResults)
	}
	if len(result.Anomalies) > MaxScanAnomalies {
		return fmt.Errorf("异常聚合数量超过上限 %d", MaxScanAnomalies)
	}
	entryLimit := min(max(settings.MaxEntries, 0), MaxScanEntries)
	if !settings.SaveEntries {
		entryLimit = 0
	}
	if len(result.EntriesSample) > entryLimit {
		return fmt.Errorf("访问明细数量超过请求上限 %d", entryLimit)
	}
	if len(result.ParseErrors) > MaxScanParseErrors {
		return fmt.Errorf("解析错误数量超过上限 %d", MaxScanParseErrors)
	}
	if len(result.DailyUniqueIPs) > MaxScanHourlyResults {
		return fmt.Errorf("日独立 IP 汇总数量超过上限 %d", MaxScanHourlyResults)
	}
	if len(result.RotatedCursors) > MaxScanRotatedCursors {
		return fmt.Errorf("切割日志游标数量超过上限 %d", MaxScanRotatedCursors)
	}
	for _, parseError := range result.ParseErrors {
		if len(parseError) > MaxAnomalyReasonBytes || !utf8.ValidString(parseError) {
			return fmt.Errorf("解析错误必须是不超过 %d 字节的 UTF-8 字符串", MaxAnomalyReasonBytes)
		}
	}
	if result.ScannedLines < 0 || result.SkippedLines < 0 {
		return fmt.Errorf("扫描行数计数不能为负数")
	}
	counters := []int64{
		result.Truncation.PathsDropped,
		result.Truncation.IPsDropped,
		result.Truncation.HourlyDropped,
		result.Truncation.AnomaliesDropped,
		result.Truncation.EntriesDropped,
		result.Truncation.UniqueValuesDropped,
	}
	truncated := false
	for _, counter := range counters {
		if counter < 0 {
			return fmt.Errorf("截断计数不能为负数")
		}
		truncated = truncated || counter > 0
	}
	if result.Truncation.Truncated != truncated {
		return fmt.Errorf("截断标志与截断计数不一致")
	}
	return nil
}

func truncateUTF8(value string, maxBytes int) string {
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "\uFFFD")
	}
	if maxBytes <= 0 {
		return ""
	}
	if len(value) <= maxBytes {
		return value
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
}
