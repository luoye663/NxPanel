package accessanalysis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var nginxTimeLayouts = []string{
	"02/Jan/2006:15:04:05 -0700",
	time.RFC3339,
	"2006-01-02T15:04:05-07:00",
	"2006-01-02 15:04:05",
}

// Parser 负责把单行 access log 转成统一 Entry。
// 自定义正则只在初始化时编译一次，并预解析命名捕获组下标，避免扫描热路径重复编译和 map 分配。
type Parser struct {
	format         LogFormat
	customPattern  string
	customRe       *regexp.Regexp
	normalizeQuery bool

	idxIP        int
	idxTime      int
	idxMethod    int
	idxPath      int
	idxStatus    int
	idxBytes     int
	idxReferer   int
	idxUserAgent int
}

func NewParser(format, customPattern string, normalizeQuery bool) (*Parser, error) {
	f := LogFormat(strings.TrimSpace(format))
	if f == "" {
		f = FormatCombined
	}
	p := &Parser{
		format:         f,
		customPattern:  customPattern,
		normalizeQuery: normalizeQuery,
		idxIP:          -1,
		idxTime:        -1,
		idxMethod:      -1,
		idxPath:        -1,
		idxStatus:      -1,
		idxBytes:       -1,
		idxReferer:     -1,
		idxUserAgent:   -1,
	}
	if f == FormatCustom {
		if len(customPattern) == 0 || len(customPattern) > 2048 {
			return nil, fmt.Errorf("自定义正则长度必须在 1-2048 字符之间")
		}
		re, err := regexp.Compile(customPattern)
		if err != nil {
			return nil, fmt.Errorf("自定义正则编译失败: %w", err)
		}
		missing := missingGroups(re, []string{"ip", "time", "method", "path", "status", "bytes"})
		if len(missing) > 0 {
			return nil, fmt.Errorf("自定义正则缺少命名字段: %s", strings.Join(missing, ", "))
		}
		p.customRe = re
		for i, name := range re.SubexpNames() {
			if i <= 0 || name == "" {
				continue
			}
			switch name {
			case "ip":
				p.idxIP = i
			case "time":
				p.idxTime = i
			case "method":
				p.idxMethod = i
			case "path":
				p.idxPath = i
			case "status":
				p.idxStatus = i
			case "bytes":
				p.idxBytes = i
			case "referer":
				p.idxReferer = i
			case "user_agent":
				p.idxUserAgent = i
			}
		}
	}
	return p, nil
}

func (p *Parser) ParseLine(line string) (Entry, error) {
	entry, _, err := p.ParseLineWithTime(line)
	return entry, err
}

func (p *Parser) ParseLineWithTime(line string) (Entry, time.Time, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return Entry{}, time.Time{}, fmt.Errorf("空日志行")
	}
	return p.ParseLineBytes([]byte(line))
}

// ParseLineBytes 直接基于字节切片解析单行日志并返回解析后的 UTC 时间戳，
// 避免将整行原始日志转成 string 并通过子串切片钉死底层大缓冲区。
func (p *Parser) ParseLineBytes(line []byte) (Entry, time.Time, error) {
	line = trimASCIISpaceBytes(line)
	if len(line) == 0 {
		return Entry{}, time.Time{}, fmt.Errorf("空日志行")
	}
	switch p.format {
	case FormatCommon, FormatCombined:
		return p.parseCommonCombinedBytes(line)
	case FormatNxpanelJSON:
		return p.parseNxpanelJSONBytes(line)
	case FormatCustom:
		return p.parseCustomBytes(line)
	default:
		return Entry{}, time.Time{}, fmt.Errorf("不支持的日志格式: %s", p.format)
	}
}

func (p *Parser) parseCommonCombinedBytes(line []byte) (Entry, time.Time, error) {
	open := bytes.IndexByte(line, '[')
	if open <= 0 {
		return Entry{}, time.Time{}, fmt.Errorf("common/combined 格式不完整")
	}
	closeRel := bytes.IndexByte(line[open+1:], ']')
	if closeRel <= 0 {
		return Entry{}, time.Time{}, fmt.Errorf("common/combined 格式不完整")
	}
	closeIdx := open + 1 + closeRel
	quoteRel := bytes.IndexByte(line[closeIdx+1:], '"')
	if quoteRel < 0 {
		return Entry{}, time.Time{}, fmt.Errorf("common/combined 格式不完整")
	}
	firstQuote := closeIdx + 1 + quoteRel

	ipBytes := firstFieldBytes(line[:open])
	ts, err := parseLogTimeBytes(line[open+1 : closeIdx])
	if err != nil {
		return Entry{}, time.Time{}, err
	}

	requestBytes, afterReq, err := takeQuotedBytes(line[firstQuote:])
	if err != nil {
		return Entry{}, time.Time{}, err
	}
	methodBytes, reqTail := nextTokenBytes(requestBytes)
	rawPathBytes, _ := nextTokenBytes(reqTail)
	if len(methodBytes) == 0 || len(rawPathBytes) == 0 {
		return Entry{}, time.Time{}, fmt.Errorf("request 字段不完整")
	}

	statusBytes, afterStatus := nextTokenBytes(afterReq)
	bytesBytes, afterBytes := nextTokenBytes(afterStatus)
	if len(statusBytes) == 0 || len(bytesBytes) == 0 {
		return Entry{}, time.Time{}, fmt.Errorf("状态码或流量字段缺失")
	}
	status := parseASCIIInt(statusBytes)
	bytesSent := parseBytesBytes(bytesBytes)

	rawPath := truncateUTF8Bytes(rawPathBytes, MaxPathBytes)
	entry := Entry{
		TS:      formatRFC3339UTC(ts),
		IP:      truncateUTF8Bytes(ipBytes, MaxIPBytes),
		Method:  internMethodBytes(methodBytes),
		RawPath: rawPath,
		Path:    p.normalizePathBytes(rawPathBytes, rawPath),
		Status:  status,
		Bytes:   bytesSent,
	}

	// combined 在 common 之后追加 referer 和 user_agent 两个引号字段。
	if p.format == FormatCombined {
		if refererBytes, tail, err := takeNextQuotedBytes(afterBytes); err == nil {
			entry.Referer = truncateUTF8Bytes(emptyDashBytes(refererBytes), MaxRefererBytes)
			if uaBytes, _, err := takeNextQuotedBytes(tail); err == nil {
				entry.UserAgent = truncateUTF8Bytes(emptyDashBytes(uaBytes), MaxUserAgentBytes)
			}
		}
	}

	markEntryAnomaly(&entry)
	return entry, ts, nil
}

func (p *Parser) parseNxpanelJSONBytes(line []byte) (Entry, time.Time, error) {
	var raw struct {
		Time    string `json:"time"`
		IP      string `json:"ip"`
		Method  string `json:"method"`
		URI     string `json:"uri"`
		Path    string `json:"path"`
		Status  int    `json:"status"`
		Bytes   int64  `json:"bytes"`
		Referer string `json:"referer"`
		UA      string `json:"ua"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return Entry{}, time.Time{}, fmt.Errorf("JSON 日志解析失败: %w", err)
	}
	ts, err := parseLogTime(raw.Time)
	if err != nil {
		return Entry{}, time.Time{}, err
	}
	rawPath := raw.URI
	if rawPath == "" {
		rawPath = raw.Path
	}
	entry := Entry{
		TS:        formatRFC3339UTC(ts),
		IP:        truncateUTF8(raw.IP, MaxIPBytes),
		Method:    internMethodString(raw.Method),
		RawPath:   truncateUTF8(rawPath, MaxPathBytes),
		Path:      p.normalizePath(rawPath),
		Status:    raw.Status,
		Bytes:     raw.Bytes,
		Referer:   truncateUTF8(emptyDash(raw.Referer), MaxRefererBytes),
		UserAgent: truncateUTF8(emptyDash(raw.UA), MaxUserAgentBytes),
	}
	markEntryAnomaly(&entry)
	return entry, ts, nil
}

func (p *Parser) parseCustomBytes(line []byte) (Entry, time.Time, error) {
	match := p.customRe.FindSubmatch(line)
	if match == nil {
		return Entry{}, time.Time{}, fmt.Errorf("自定义正则未匹配")
	}
	sub := func(idx int) []byte {
		if idx <= 0 || idx >= len(match) {
			return nil
		}
		return match[idx]
	}
	ts, err := parseLogTimeBytes(sub(p.idxTime))
	if err != nil {
		return Entry{}, time.Time{}, err
	}
	rawPathBytes := sub(p.idxPath)
	rawPath := truncateUTF8Bytes(rawPathBytes, MaxPathBytes)
	entry := Entry{
		TS:        formatRFC3339UTC(ts),
		IP:        truncateUTF8Bytes(sub(p.idxIP), MaxIPBytes),
		Method:    internMethodBytes(sub(p.idxMethod)),
		RawPath:   rawPath,
		Path:      p.normalizePathBytes(rawPathBytes, rawPath),
		Status:    parseASCIIInt(sub(p.idxStatus)),
		Bytes:     parseBytesBytes(sub(p.idxBytes)),
		Referer:   truncateUTF8Bytes(emptyDashBytes(sub(p.idxReferer)), MaxRefererBytes),
		UserAgent: truncateUTF8Bytes(emptyDashBytes(sub(p.idxUserAgent)), MaxUserAgentBytes),
	}
	markEntryAnomaly(&entry)
	return entry, ts, nil
}

func (p *Parser) normalizePath(raw string) string {
	if raw == "" {
		return "/"
	}
	if raw[0] == '/' && strings.IndexByte(raw, '%') < 0 && strings.IndexByte(raw, '#') < 0 {
		if p.normalizeQuery {
			if idx := strings.IndexByte(raw, '?'); idx >= 0 {
				return truncateUTF8(raw[:idx], MaxPathBytes)
			}
		}
		return truncateUTF8(raw, MaxPathBytes)
	}
	path := raw
	if parsed, err := url.ParseRequestURI(raw); err == nil && parsed.Path != "" {
		path = parsed.Path
		if !p.normalizeQuery && parsed.RawQuery != "" {
			path += "?" + parsed.RawQuery
		}
	} else if p.normalizeQuery {
		if idx := strings.IndexByte(path, '?'); idx >= 0 {
			path = path[:idx]
		}
	}
	return truncateUTF8(path, MaxPathBytes)
}

func (p *Parser) normalizePathBytes(raw []byte, rawTruncated string) string {
	if len(raw) == 0 {
		return "/"
	}
	if raw[0] == '/' && bytes.IndexByte(raw, '%') < 0 && bytes.IndexByte(raw, '#') < 0 {
		if p.normalizeQuery {
			if idx := bytes.IndexByte(raw, '?'); idx >= 0 {
				return truncateUTF8Bytes(raw[:idx], MaxPathBytes)
			}
		}
		return rawTruncated
	}
	return p.normalizePath(string(raw))
}

func parseLogTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if ts, ok := parseFastLogTimeBytes([]byte(value)); ok {
		return ts, nil
	}
	for _, layout := range nginxTimeLayouts {
		if ts, err := time.Parse(layout, value); err == nil {
			return ts.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析日志时间: %s", value)
}

func parseLogTimeBytes(value []byte) (time.Time, error) {
	value = trimASCIISpaceBytes(value)
	if ts, ok := parseFastLogTimeBytes(value); ok {
		return ts, nil
	}
	s := string(value)
	for _, layout := range nginxTimeLayouts {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析日志时间: %s", s)
}

// parseFastLogTimeBytes 零分配解析常见 Nginx 日志时间格式与 RFC3339 格式。
func parseFastLogTimeBytes(b []byte) (time.Time, bool) {
	// 1. Nginx common/combined: "02/Jan/2006:15:04:05 -0700" (26 bytes)
	if len(b) == 26 && b[2] == '/' && b[6] == '/' && b[11] == ':' && b[14] == ':' && b[17] == ':' && b[20] == ' ' {
		day, ok1 := parse2Digits(b[0], b[1])
		mon, ok2 := parseMonthAbbr(b[3], b[4], b[5])
		year, ok3 := parse4Digits(b[7], b[8], b[9], b[10])
		hour, ok4 := parse2Digits(b[12], b[13])
		min, ok5 := parse2Digits(b[15], b[16])
		sec, ok6 := parse2Digits(b[18], b[19])
		tzH, ok7 := parse2Digits(b[22], b[23])
		tzM, ok8 := parse2Digits(b[24], b[25])
		sign := b[21]
		if ok1 && ok2 && ok3 && ok4 && ok5 && ok6 && ok7 && ok8 && (sign == '+' || sign == '-') &&
			day >= 1 && day <= 31 && hour <= 23 && min <= 59 && sec <= 59 && tzH <= 23 && tzM <= 59 {
			offsetSec := (tzH*60 + tzM) * 60
			if sign == '-' {
				offsetSec = -offsetSec
			}
			ts := time.Date(year, mon, day, hour, min, sec, 0, time.UTC)
			if ts.Day() != day {
				return time.Time{}, false
			}
			if offsetSec != 0 {
				ts = ts.Add(-time.Duration(offsetSec) * time.Second)
			}
			return ts, true
		}
	}
	// 2. RFC3339 UTC: "2006-01-02T15:04:05Z" (20 bytes) or offset "2006-01-02T15:04:05+08:00" (25 bytes)
	if (len(b) == 20 || len(b) == 25) && b[4] == '-' && b[7] == '-' && (b[10] == 'T' || b[10] == ' ') && b[13] == ':' && b[16] == ':' {
		year, ok1 := parse4Digits(b[0], b[1], b[2], b[3])
		mon, ok2 := parse2Digits(b[5], b[6])
		day, ok3 := parse2Digits(b[8], b[9])
		hour, ok4 := parse2Digits(b[11], b[12])
		min, ok5 := parse2Digits(b[14], b[15])
		sec, ok6 := parse2Digits(b[17], b[18])
		if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6 && mon >= 1 && mon <= 12 && day >= 1 && day <= 31 && hour <= 23 && min <= 59 && sec <= 59) {
			return time.Time{}, false
		}
		if len(b) == 20 && b[19] == 'Z' {
			ts := time.Date(year, time.Month(mon), day, hour, min, sec, 0, time.UTC)
			if ts.Day() != day {
				return time.Time{}, false
			}
			return ts, true
		}
		if len(b) == 25 && (b[19] == '+' || b[19] == '-') && b[22] == ':' {
			tzH, ok7 := parse2Digits(b[20], b[21])
			tzM, ok8 := parse2Digits(b[23], b[24])
			if ok7 && ok8 && tzH <= 23 && tzM <= 59 {
				offsetSec := (tzH*60 + tzM) * 60
				if b[19] == '-' {
					offsetSec = -offsetSec
				}
				ts := time.Date(year, time.Month(mon), day, hour, min, sec, 0, time.UTC)
				if ts.Day() != day {
					return time.Time{}, false
				}
				if offsetSec != 0 {
					ts = ts.Add(-time.Duration(offsetSec) * time.Second)
				}
				return ts, true
			}
		}
	}
	return time.Time{}, false
}

func parse2Digits(a, b byte) (int, bool) {
	if a < '0' || a > '9' || b < '0' || b > '9' {
		return 0, false
	}
	return int(a-'0')*10 + int(b-'0'), true
}

func parse4Digits(a, b, c, d byte) (int, bool) {
	hi, ok1 := parse2Digits(a, b)
	lo, ok2 := parse2Digits(c, d)
	if !ok1 || !ok2 {
		return 0, false
	}
	return hi*100 + lo, true
}

func parseMonthAbbr(a, b, c byte) (time.Month, bool) {
	switch uint32(a)<<16 | uint32(b)<<8 | uint32(c) {
	case uint32('J')<<16 | uint32('a')<<8 | uint32('n'):
		return time.January, true
	case uint32('F')<<16 | uint32('e')<<8 | uint32('b'):
		return time.February, true
	case uint32('M')<<16 | uint32('a')<<8 | uint32('r'):
		return time.March, true
	case uint32('A')<<16 | uint32('p')<<8 | uint32('r'):
		return time.April, true
	case uint32('M')<<16 | uint32('a')<<8 | uint32('y'):
		return time.May, true
	case uint32('J')<<16 | uint32('u')<<8 | uint32('n'):
		return time.June, true
	case uint32('J')<<16 | uint32('u')<<8 | uint32('l'):
		return time.July, true
	case uint32('A')<<16 | uint32('u')<<8 | uint32('g'):
		return time.August, true
	case uint32('S')<<16 | uint32('e')<<8 | uint32('p'):
		return time.September, true
	case uint32('O')<<16 | uint32('c')<<8 | uint32('t'):
		return time.October, true
	case uint32('N')<<16 | uint32('o')<<8 | uint32('v'):
		return time.November, true
	case uint32('D')<<16 | uint32('e')<<8 | uint32('c'):
		return time.December, true
	default:
		return 0, false
	}
}

func formatRFC3339UTC(ts time.Time) string {
	u := ts.UTC()
	y, m, d := u.Date()
	if y < 0 || y > 9999 {
		return u.Format(time.RFC3339)
	}
	hh, mm, ss := u.Clock()
	var buf [20]byte
	buf[0] = byte('0' + y/1000)
	buf[1] = byte('0' + (y/100)%10)
	buf[2] = byte('0' + (y/10)%10)
	buf[3] = byte('0' + y%10)
	buf[4] = '-'
	buf[5] = byte('0' + int(m)/10)
	buf[6] = byte('0' + int(m)%10)
	buf[7] = '-'
	buf[8] = byte('0' + d/10)
	buf[9] = byte('0' + d%10)
	buf[10] = 'T'
	buf[11] = byte('0' + hh/10)
	buf[12] = byte('0' + hh%10)
	buf[13] = ':'
	buf[14] = byte('0' + mm/10)
	buf[15] = byte('0' + mm%10)
	buf[16] = ':'
	buf[17] = byte('0' + ss/10)
	buf[18] = byte('0' + ss%10)
	buf[19] = 'Z'
	return string(buf[:])
}

func trimASCIISpaceBytes(b []byte) []byte {
	start := 0
	for start < len(b) && isASCIISpace(b[start]) {
		start++
	}
	end := len(b)
	for end > start && isASCIISpace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func isASCIISpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f'
}

func firstFieldBytes(b []byte) []byte {
	tok, _ := nextTokenBytes(b)
	return tok
}

func nextTokenBytes(b []byte) ([]byte, []byte) {
	i := 0
	for i < len(b) && isASCIISpace(b[i]) {
		i++
	}
	start := i
	for i < len(b) && !isASCIISpace(b[i]) {
		i++
	}
	return b[start:i], b[i:]
}

func takeQuoted(value string) (string, string, error) {
	inner, rest, err := takeQuotedBytes([]byte(value))
	if err != nil {
		return "", value, err
	}
	return string(inner), string(rest), nil
}

func takeQuotedBytes(value []byte) ([]byte, []byte, error) {
	if len(value) == 0 || value[0] != '"' {
		return nil, value, fmt.Errorf("缺少引号字段")
	}
	for i := 1; i < len(value); i++ {
		if value[i] == '\\' {
			i++
			continue
		}
		if value[i] == '"' {
			return value[1:i], value[i+1:], nil
		}
	}
	return nil, value, fmt.Errorf("引号字段未闭合")
}

func takeNextQuotedBytes(value []byte) ([]byte, []byte, error) {
	idx := bytes.IndexByte(value, '"')
	if idx < 0 {
		return nil, value, fmt.Errorf("未找到下一个引号字段")
	}
	return takeQuotedBytes(value[idx:])
}

func parseASCIIInt(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
	} else if b[0] == '+' {
		i = 1
	}
	if i >= len(b) {
		return 0
	}
	var n int
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			v, _ := strconv.Atoi(string(b))
			return v
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		return -n
	}
	return n
}

func parseBytesBytes(b []byte) int64 {
	if len(b) == 0 || (len(b) == 1 && b[0] == '-') {
		return 0
	}
	var n int64
	for _, c := range b {
		if c < '0' || c > '9' {
			v, _ := strconv.ParseInt(string(b), 10, 64)
			return v
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

func emptyDashBytes(b []byte) []byte {
	if len(b) == 1 && b[0] == '-' {
		return nil
	}
	return b
}

func truncateUTF8Bytes(b []byte, maxBytes int) string {
	if len(b) == 0 {
		return ""
	}
	if maxBytes <= 0 {
		return ""
	}
	if len(b) > maxBytes {
		b = b[:maxBytes]
	}
	return truncateUTF8(string(b), maxBytes)
}

func internMethodBytes(b []byte) string {
	switch len(b) {
	case 3:
		if b[0] == 'G' && b[1] == 'E' && b[2] == 'T' {
			return "GET"
		}
		if b[0] == 'P' && b[1] == 'U' && b[2] == 'T' {
			return "PUT"
		}
	case 4:
		if b[0] == 'P' && b[1] == 'O' && b[2] == 'S' && b[3] == 'T' {
			return "POST"
		}
		if b[0] == 'H' && b[1] == 'E' && b[2] == 'A' && b[3] == 'D' {
			return "HEAD"
		}
	case 5:
		if string(b) == "PATCH" {
			return "PATCH"
		}
	case 6:
		if string(b) == "DELETE" {
			return "DELETE"
		}
	case 7:
		if string(b) == "OPTIONS" {
			return "OPTIONS"
		}
	}
	return truncateUTF8Bytes(b, MaxMethodBytes)
}

func internMethodString(s string) string {
	switch s {
	case "GET":
		return "GET"
	case "POST":
		return "POST"
	case "HEAD":
		return "HEAD"
	case "PUT":
		return "PUT"
	case "DELETE":
		return "DELETE"
	case "OPTIONS":
		return "OPTIONS"
	case "PATCH":
		return "PATCH"
	default:
		return truncateUTF8(s, MaxMethodBytes)
	}
}

func emptyDash(value string) string {
	if value == "-" {
		return ""
	}
	return value
}

func missingGroups(re *regexp.Regexp, required []string) []string {
	found := map[string]bool{}
	for _, name := range re.SubexpNames() {
		found[name] = true
	}
	var missing []string
	for _, name := range required {
		if !found[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

func markEntryAnomaly(entry *Entry) {
	if entry.Status >= 500 {
		entry.IsAnomaly = true
		entry.AnomalyReason = "5xx 响应"
		return
	}
	if entry.Status == 404 && (containsFoldASCII(entry.Path, "/wp-") || containsFoldASCII(entry.Path, ".env") || containsFoldASCII(entry.Path, "phpmyadmin")) {
		entry.IsAnomaly = true
		entry.AnomalyReason = "疑似扫描器路径"
		return
	}
	if entry.UserAgent != "" && (containsFoldASCII(entry.UserAgent, "sqlmap") || containsFoldASCII(entry.UserAgent, "nikto") || containsFoldASCII(entry.UserAgent, "masscan")) {
		entry.IsAnomaly = true
		entry.AnomalyReason = "异常 UA"
	}
}

// containsFoldASCII 零分配检查 s 是否包含全小写 ASCII 子串 subLower。
func containsFoldASCII(s, subLower string) bool {
	n := len(subLower)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	first := subLower[0]
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != subLower[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
