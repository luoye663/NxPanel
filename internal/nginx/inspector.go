package nginx

import (
	"os"
	"strings"

	"github.com/luoye663/nxpanel/internal/nginxsyntax"
)

// 已迁移到 markers_constants.go: MarkerIncludeStart / MarkerIncludeEnd

type IncludeEntryData struct {
	ConfDDir        string
	SitesEnabledDir string
}

func RenderIncludeEntry(panelDir string) string {
	data := IncludeEntryData{
		ConfDDir:        panelDir + "/conf.d",
		SitesEnabledDir: panelDir + "/sites-enabled",
	}
	return executeTemplate(GetTemplateStore().IncludeEntry, data)
}

func CheckIncludeInstalled(filePath string) bool {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return false
	}
	content := string(data)
	return strings.Contains(content, MarkerIncludeStart) &&
		strings.Contains(content, MarkerIncludeEnd)
}

func InsertIncludeInHTTPBlock(content string, panelDir string) (string, error) {
	inHTTP := false
	insertPos := -1
	err := nginxsyntax.Walk(content, func(words []nginxsyntax.Token, end nginxsyntax.Token, depth int) {
		if insertPos >= 0 {
			return
		}
		if depth == 0 && end.Kind == '{' && len(words) == 1 && words[0].Value == "http" {
			inHTTP = true
			return
		}
		if inHTTP && depth == 0 && end.Kind == '}' {
			insertPos = end.Start
		}
	})
	if err != nil || insertPos < 0 {
		return "", errNoHTTPBlock
	}

	includeContent := RenderIncludeEntry(panelDir)
	insertText := "\n" + includeContent + "\n"

	result := content[:insertPos] + insertText + content[insertPos:]
	return result, nil
}

// DefaultWebUserOptions 自动检测 web 用户时的候选列表（可通过 SetWebUserCandidates 覆盖）
var DefaultWebUserOptions = []string{"www-data", "nginx", "www", "nobody"}

// SetWebUserCandidates 设置自动检测 web 用户的候选列表
func SetWebUserOptions(candidates []string) {
	if len(candidates) > 0 {
		DefaultWebUserOptions = candidates
	}
}

func ParseWebUser(content string) (user, group string) {
	found := false
	_ = nginxsyntax.Walk(content, func(words []nginxsyntax.Token, end nginxsyntax.Token, depth int) {
		if found || depth != 0 || end.Kind != ';' || len(words) < 2 || words[0].Value != "user" {
			return
		}
		user = words[1].Value
		if len(words) >= 3 {
			group = words[2].Value
		} else {
			group = user
		}
		found = true
	})
	return user, group
}

func EnsurePanelDirectories(panelDir string) error {
	dirs := []string{
		panelDir + "/conf.d",
		panelDir + "/sites-available",
		panelDir + "/sites-enabled",
		panelDir + "/rewrite",
		panelDir + "/ssl",
		panelDir + "/backups",
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	return nil
}

var errNoHTTPBlock = &httpBlockError{}

type httpBlockError struct{}

func (e *httpBlockError) Error() string { return "未找到 http 块" }
