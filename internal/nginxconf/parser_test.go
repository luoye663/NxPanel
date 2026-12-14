package nginxconf

import (
	"strings"
	"testing"
)

func BenchmarkParameters(b *testing.B) {
	content := "worker_processes auto;\nevents { worker_connections 1024; }\nhttp {\n    sendfile on;\n" + strings.Repeat("    server { location / { sendfile off; } }\n", 500) + "}\n"
	for b.Loop() {
		if ParseParameters(content)["sendfile"] != "on" {
			b.Fatal("sendfile")
		}
	}
}

func TestParametersScopedPatches(t *testing.T) {
	const nested = "server { sendfile off; location / { client_max_body_size 3m; return 200 \"};#\"; } }"
	src := "# sendfile on;\nhttp {\n    # sendfile off; example\n    client_max_body_size 2m; # comment\n" + nested + "\n}\n"
	if ParseParameters(src)["sendfile"] != "off" {
		t.Fatal("没有读取 http 层的注释默认值")
	}
	result, err := ApplyParameters(src, map[string]string{"sendfile": "on", "client_max_body_size": "__clear__", "worker_connections": "8192", "worker_processes": "4"})
	if err != nil {
		t.Fatal(err)
	}
	parsed := ParseParameters(result)
	if !strings.Contains(result, nested) || !strings.Contains(result, "sendfile on; # example") || strings.Contains(result, "2m;") || parsed["sendfile"] != "on" || parsed["worker_connections"] != "8192" || parsed["worker_processes"] != "4" || strings.Count(result, "worker_connections") != 1 {
		t.Fatal(result)
	}
	for _, bad := range []string{"on; include file", "off\n}", "off #"} {
		if _, err := ApplyParameters(result, map[string]string{"sendfile": bad}); err == nil {
			t.Fatalf("接受了非法值 %q", bad)
		}
	}
}
