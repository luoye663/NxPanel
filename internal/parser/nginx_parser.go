// parser 包 — nginx -T 输出解析器
//
// 解析 nginx -T 的输出，提取 server block 信息。
// 用于站点导入扫描功能。
//
// nginx -T 输出格式：
//
//	# configuration file /etc/nginx/conf.d/legacy.conf:
//	server {
//	    listen 80;
//	    server_name old.example.com;
//	    root /var/www/old;
//	    ...
//	}
//
// 解析逻辑：
//  1. 识别 "# configuration file xxx:" 行获取来源文件
//  2. 提取 server { ... } 块
//  3. 从 server block 中解析 listen、server_name、root、access_log、error_log
package parser

import (
	"regexp"
	"strings"

	"github.com/luoye663/nxpanel/internal/nginxsyntax"
)

var configLineRe = regexp.MustCompile(`^#\s*configuration file\s+(.+):\s*$`)

type ParsedServer struct {
	SourceFile    string
	Listen        []string
	ServerNames   []string
	RootPath      string
	AccessLogPath string
	ErrorLogPath  string
	RawBlock      string
}

func ParseNginxDump(output string) []*ParsedServer {
	// nginx -T 的诊断行不是配置指令。只跳过开头的诊断，保留后续源文件标头。
	for strings.HasPrefix(output, "nginx: ") || strings.HasPrefix(output, "openresty: ") {
		_, output, _ = strings.Cut(output, "\n")
	}
	var servers []*ParsedServer
	var current *ParsedServer
	var source string
	var start, level int
	err := nginxsyntax.Walk(output, func(words []nginxsyntax.Token, end nginxsyntax.Token, depth int) {
		if current == nil {
			if end.Kind == '#' && depth == 0 && (end.Start == 0 || output[end.Start-1] == '\n') {
				if match := configLineRe.FindStringSubmatch(end.Value); match != nil {
					source = strings.TrimSpace(match[1])
				}
			}
			if end.Kind == '{' && len(words) == 1 && words[0].Value == "server" {
				current = &ParsedServer{SourceFile: source}
				level = depth
				start = words[0].Start
				// 保持历史单行缩进与末尾注释的哈希，同行并列的 server 则各自取独立区间。
				for start > 0 && (output[start-1] == ' ' || output[start-1] == '\t') {
					start--
				}
			}
			return
		}
		if end.Kind == '}' && depth == level {
			stop := end.End
			for stop < len(output) && (output[stop] == ' ' || output[stop] == '\t' || output[stop] == '\r') {
				stop++
			}
			if stop < len(output) && output[stop] == '#' {
				for stop < len(output) && output[stop] != '\n' {
					stop++
				}
			}
			current.RawBlock = output[start:stop]
			servers = append(servers, current)
			current = nil
			return
		}
		if end.Kind != ';' || depth != level+1 || len(words) < 2 {
			return
		}
		switch words[0].Value {
		case "listen":
			current.Listen = append(current.Listen, words[1].Value)
		case "server_name":
			for _, word := range words[1:] {
				current.ServerNames = append(current.ServerNames, word.Value)
			}
		case "root":
			current.RootPath = words[1].Value
		case "access_log":
			current.AccessLogPath = words[1].Value
		case "error_log":
			current.ErrorLogPath = words[1].Value
		}
	})
	if err != nil {
		return nil
	}
	return servers
}

func ExtractServerLogPaths(content string) (string, string) {
	if servers := ParseNginxDump(content); len(servers) > 0 {
		return servers[0].AccessLogPath, servers[0].ErrorLogPath
	}
	return "", ""
}
