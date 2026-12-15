package nginx

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
)

type MarkerStatus struct {
	Valid      bool     `json:"valid"`
	Missing    []string `json:"missing"`
	Duplicated []string `json:"duplicated"`
}

type BlockPatch struct {
	Name string
	Body []byte
}

var markerNameRE = regexp.MustCompile(`^[A-Z0-9-]+$`)

var (
	ErrMarkerMissing    = errors.New("config marker missing")
	ErrMarkerDuplicated = errors.New("config marker duplicated")
)

func markerStart(name string) string { return MarkerPrefix + name + "-START" }
func markerEnd(name string) string   { return MarkerPrefix + name + "-END" }

type markerSpan struct {
	start, from, to, end int
}

// 统计完整文件中的起止标记，不能只匹配找到的第一对。保留起始行元数据及结束行缩进。
func locateMarker(content []byte, name string) (markerSpan, error) {
	var span markerSpan
	if !markerNameRE.MatchString(name) {
		return span, fmt.Errorf("invalid marker name: %s", name)
	}
	startToken, endToken := []byte(markerStart(name)), []byte(markerEnd(name))
	start, end := bytes.Index(content, startToken), bytes.Index(content, endToken)
	if start < 0 || end < 0 {
		return span, fmt.Errorf("%w: %s", ErrMarkerMissing, name)
	}
	if bytes.Contains(content[start+len(startToken):], startToken) || bytes.Contains(content[end+len(endToken):], endToken) {
		return span, fmt.Errorf("%w: %s", ErrMarkerDuplicated, name)
	}
	newline := bytes.IndexByte(content[start:], '\n')
	if newline < 0 {
		return span, fmt.Errorf("marker start line not closed: %s", name)
	}
	from := start + newline + 1
	if end < from {
		return markerSpan{start: start, from: from}, fmt.Errorf("%w: %s", ErrMarkerMissing, name)
	}
	return markerSpan{start, from, markerBodyEnd(content, from, end), end + len(endToken)}, nil
}

func ReplaceMarkerBlock(content []byte, name string, newBody []byte) ([]byte, error) {
	span, err := locateMarker(content, name)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(content)-span.to+span.from+len(newBody)+1)
	out = append(out, content[:span.from]...)
	out = appendBody(out, newBody)
	return append(out, content[span.to:]...), nil
}

func appendBody(out, body []byte) []byte {
	out = append(out, body...)
	if len(body) == 0 || body[len(body)-1] != '\n' {
		out = append(out, '\n')
	}
	return out
}

func ExtractMarkerBlock(content []byte, name string) ([]byte, error) {
	span, err := locateMarker(content, name)
	if err != nil {
		if span.from != 0 {
			return nil, fmt.Errorf("marker end missing: %s", name)
		}
		if errors.Is(err, ErrMarkerMissing) || errors.Is(err, ErrMarkerDuplicated) {
			return nil, fmt.Errorf("marker count invalid: %s", name)
		}
		return nil, err
	}
	return content[span.from:span.to], nil
}

func markerBodyEnd(content []byte, bodyStart, endIdx int) int {
	lineStart := endIdx
	for lineStart > bodyStart && content[lineStart-1] != '\n' {
		lineStart--
	}
	if lineStart < endIdx && len(bytes.TrimSpace(content[lineStart:endIdx])) == 0 {
		return lineStart
	}
	return endIdx
}

func ValidateRequiredMarkers(content []byte, required []string) MarkerStatus {
	status := MarkerStatus{Valid: true}
	for _, name := range required {
		startCount := bytes.Count(content, []byte(markerStart(name)))
		endCount := bytes.Count(content, []byte(markerEnd(name)))
		switch {
		case startCount == 0 || endCount == 0:
			status.Valid = false
			status.Missing = append(status.Missing, name)
		case startCount > 1 || endCount > 1:
			status.Valid = false
			status.Duplicated = append(status.Duplicated, name)
		}
	}
	return status
}

func ApplyMarkerPatches(content []byte, patches []BlockPatch) ([]byte, error) {
	return applyPatches(content, patches, "replace", ReplaceMarkerBlock)
}

func ApplyOptionalMarkerPatches(content []byte, patches []BlockPatch) ([]byte, error) {
	return applyPatches(content, patches, "ensure", EnsureMarkerBlock)
}

func applyPatches(content []byte, patches []BlockPatch, action string, apply func([]byte, string, []byte) ([]byte, error)) ([]byte, error) {
	if len(patches) > 1 {
		if out, ok := replaceIndependent(content, patches); ok {
			return out, nil
		}
	}
	for _, p := range patches {
		var err error
		content, err = apply(content, p.Name, p.Body)
		if err != nil {
			return nil, fmt.Errorf("%s marker %s: %w", action, p.Name, err)
		}
	}
	return content, nil
}

// 只合并已有且互不相交的块。缺失、嵌套、重复或新正文含标记时，
// 继续按输入顺序逐个处理，保留可选块的锚点依赖和首个错误。
func replaceIndependent(content []byte, patches []BlockPatch) ([]byte, bool) {
	type edit struct {
		markerSpan
		body []byte
	}
	edits := make([]edit, 0, len(patches))
	size := len(content)
	for _, p := range patches {
		span, err := locateMarker(content, p.Name)
		if err != nil || bytes.Contains(p.Body, []byte(MarkerPrefix)) {
			return nil, false
		}
		edits = append(edits, edit{span, p.Body})
		size += len(p.Body) + 1 - (span.to - span.from)
	}
	slices.SortFunc(edits, func(a, b edit) int { return a.start - b.start })
	for i := 1; i < len(edits); i++ {
		if edits[i].start < edits[i-1].end {
			return nil, false
		}
	}
	out := make([]byte, 0, size)
	pos := 0
	for _, e := range edits {
		out = append(out, content[pos:e.from]...)
		out = appendBody(out, e.body)
		pos = e.to
	}
	return append(out, content[pos:]...), true
}

func EnsureMarkerBlock(content []byte, name string, body []byte) ([]byte, error) {
	if !markerNameRE.MatchString(name) {
		return nil, fmt.Errorf("invalid marker name: %s", name)
	}
	startCount := bytes.Count(content, []byte(markerStart(name)))
	endCount := bytes.Count(content, []byte(markerEnd(name)))
	if startCount > 1 || endCount > 1 {
		return nil, fmt.Errorf("%w: %s", ErrMarkerDuplicated, name)
	}
	if startCount == 1 && endCount == 1 {
		return ReplaceMarkerBlock(content, name, body)
	}
	if startCount != endCount {
		return nil, fmt.Errorf("%w: %s", ErrMarkerMissing, name)
	}
	anchor, err := optionalMarkerAnchor(content, name)
	if err != nil {
		return nil, err
	}
	return InjectMarkerAfter(content, anchor, name, body)
}

func InjectMarkerAfter(content []byte, afterName, newName string, newBody []byte) ([]byte, error) {
	if !markerNameRE.MatchString(afterName) || !markerNameRE.MatchString(newName) {
		return nil, fmt.Errorf("invalid marker name")
	}

	startToken := []byte(markerStart(newName))
	if bytes.Count(content, startToken) > 0 {
		return content, nil
	}

	afterEndToken := []byte(markerEnd(afterName))
	endIdx := bytes.Index(content, afterEndToken)
	if endIdx < 0 {
		return nil, fmt.Errorf("%w: anchor marker %s", ErrMarkerMissing, afterName)
	}

	lineEnd := bytes.IndexByte(content[endIdx:], '\n')
	needsLeadingNewline := false
	var insertAt int
	if lineEnd < 0 {
		insertAt = len(content)
		needsLeadingNewline = true
	} else {
		insertAt = endIdx + lineEnd + 1
	}

	out := make([]byte, 0, len(content)+len(newBody)+2*len(newName)+48)
	out = append(out, content[:insertAt]...)
	if needsLeadingNewline {
		out = append(out, '\n')
	}
	out = append(out, "\n    "+markerStart(newName)+"\n"...)
	out = appendBody(out, newBody)
	out = append(out, "    "+markerEnd(newName)+"\n"...)
	out = append(out, content[insertAt:]...)
	return out, nil
}

func RequiredSiteMarkers() []string {
	return []string{
		MarkerNameSite,
		MarkerNameListen,
		MarkerNameServerName,
		MarkerNameRoot,
		MarkerNameLog,
		MarkerNameRewrite,
		MarkerNameDocument,
	}
}

func optionalMarkerAnchor(content []byte, name string) (string, error) {
	switch name {
	case MarkerNameSSL:
		return MarkerNameListen, nil
	case MarkerNameForceHTTPS:
		return MarkerNameSSL, nil
	case MarkerNameHotlink:
		return MarkerNameRewrite, nil
	case MarkerNameAccessLimit:
		return existingOptionalAnchor(content, MarkerNameHotlink, MarkerNameRewrite), nil
	case MarkerNameACMEChallenge:
		return MarkerNameDocument, nil
	case MarkerNameMainLocation:
		return existingOptionalAnchor(content, MarkerNameACMEChallenge, MarkerNameDocument), nil
	case MarkerNameExtraLocations:
		return MarkerNameMainLocation, nil
	default:
		return "", fmt.Errorf("marker %s is not optional", name)
	}
}

func existingOptionalAnchor(content []byte, optionalName, fallbackName string) string {
	if bytes.Count(content, []byte(markerStart(optionalName))) == 1 && bytes.Count(content, []byte(markerEnd(optionalName))) == 1 {
		return optionalName
	}
	return fallbackName
}
