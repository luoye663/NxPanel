package nginx

import (
	"strings"
	"testing"
)

func TestInjectMarkerAfterWithoutTrailingNewline(t *testing.T) {
	content := []byte("    #NXPANEL-ROOT-START\n    root /www;\n    #NXPANEL-ROOT-END")
	out, err := InjectMarkerAfter(content, MarkerNameRoot, MarkerNameRewrite, []byte("    include /etc/nginx/rw.conf;"))
	if err != nil {
		t.Fatalf("InjectMarkerAfter failed: %v", err)
	}
	s := string(out)
	rootEnd := strings.Index(s, markerEnd(MarkerNameRoot))
	rwStart := strings.Index(s, markerStart(MarkerNameRewrite))
	if rootEnd < 0 || rwStart < 0 || rwStart < rootEnd {
		t.Fatalf("injected marker before anchor end:\n%s", s)
	}
}

func TestParseWebUserHandlesTabsAndInlineComments(t *testing.T) {
	conf := "# comment\nuser\tnginx www-data; # inline comment\nevents {}\n"
	user, group := ParseWebUser(conf)
	if user != "nginx" || group != "www-data" {
		t.Fatalf("got user=%q group=%q, want nginx/www-data", user, group)
	}

	confSingle := "user nginx; # default\nhttp {\n    # user ignored;\n}\n"
	user2, group2 := ParseWebUser(confSingle)
	if user2 != "nginx" || group2 != "nginx" {
		t.Fatalf("got user=%q group=%q, want nginx/nginx", user2, group2)
	}
}

func TestInsertIncludeInHTTPBlockIgnoresCommentsAndQuotedBraces(t *testing.T) {
	if err := InitBuiltinTemplates(""); err != nil {
		t.Fatal(err)
	}
	conf := `worker_processes auto;
# http { fake comment brace
http {
    # location /old { unbalanced comment
    log_format main '$remote_addr "{not a brace"';
    server {
        listen 80;
    }
}
`
	out, err := InsertIncludeInHTTPBlock(conf, "/opt/nxpanel/nginx")
	if err != nil {
		t.Fatalf("InsertIncludeInHTTPBlock failed: %v", err)
	}
	if !strings.Contains(out, MarkerIncludeStart) || !strings.Contains(out, MarkerIncludeEnd) {
		t.Fatalf("missing include markers:\n%s", out)
	}
	if strings.LastIndex(out, "}") < strings.Index(out, MarkerIncludeEnd) {
		t.Fatalf("include inserted outside http block:\n%s", out)
	}
}
