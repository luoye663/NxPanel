package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

func TestModuleSwitchFragment(t *testing.T) {
	for _, scenario := range []string{"success", "configuration rejected", "service changed", "start failed", "rollback failed", "ambiguous restart", "fragment drift"} {
		t.Run(scenario, func(t *testing.T) {
			executor, proc, add := runtimeFixture(t)
			runtime := loadRuntimeFixture(t, executor, proc)
			root := filepath.Dir(proc)
			runtime.systemd = true
			runtime.prefix, runtime.conf = root, filepath.Join(root, "nginx.conf")
			writeRestartFixture(t, runtime.conf, "events {}")
			path := filepath.Join(root, "active.conf")
			original := []byte("load_module \"/old.so\";\n")
			writeRestartFixture(t, path, string(original))
			offer := moduleOffer{module: nginxmodule.GeoIP2Module(), managed: managedModule{fragment: original, path: "/old.so"}, path: "/new.so", restartService: "nginx.service"}
			read := func() []byte {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			pid := 100
			start := func(id int, asset string) {
				pid = id
				add(id, 1, nginxMasterTitle+"nginx -p "+root+" -c "+runtime.conf, 1)
				add(id+1, id, "nginx: worker process", 1)
				dir := filepath.Join(proc, strconv.Itoa(id))
				task := filepath.Join(dir, "task", strconv.Itoa(id))
				if err := os.MkdirAll(task, 0755); err != nil {
					t.Fatal(err)
				}
				writeRestartFixture(t, filepath.Join(task, "children"), strconv.Itoa(id+1))
				writeRestartFixture(t, filepath.Join(dir, "maps"), "0000-0100 r-xp 00000000 00:01 1 "+asset+"\n")
			}
			start(100, offer.managed.path)
			before, err := runtime.inspect(t.Context())
			if err != nil || before.master == nil {
				t.Fatal("missing old master", err)
			}
			binaryHash, err := fingerprintModuleBinary(t.Context(), runtime.bin)
			if err != nil {
				t.Fatal(err)
			}
			var commands []string
			runtime.run = func(_ context.Context, bin string, args ...string) (CmdResult, error) {
				switch {
				case bin == runtime.bin && args[0] == "-t":
					if scenario == "configuration rejected" || scenario == "fragment drift" {
						if scenario == "fragment drift" {
							writeRestartFixture(t, path, "user edit")
						}
						return CmdResult{Stderr: "unknown directive"}, errors.New("invalid configuration")
					}
				case bin == "systemctl" && args[0] == "show":
					if args[2] == "--property=MainPID" {
						if args[1] != "nginx.service" {
							return CmdResult{Stdout: "0"}, nil
						}
						return CmdResult{Stdout: strconv.Itoa(pid)}, nil
					}
					return CmdResult{Stdout: fmt.Sprintf("Id=nginx.service\nExecStart={ path=%s ; argv[]=%s -p %s -c %s ; }", runtime.bin, runtime.bin, root, runtime.conf)}, nil
				case bin == "systemctl" && args[1] == "nginx.service":
					commands = append(commands, args[0])
					switch args[0] {
					case "restart":
						if err := os.RemoveAll(filepath.Join(proc, "100")); err != nil {
							t.Fatal(err)
						}
						pid = 0
						if scenario == "start failed" || scenario == "rollback failed" {
							return CmdResult{}, errors.New("restart failed")
						}
						start(102, offer.path)
						if scenario == "ambiguous restart" {
							add(104, 1, nginxMasterTitle+"nginx -p "+root+" -c "+runtime.conf, 1)
						}
					case "start":
						if !bytes.Equal(read(), original) {
							t.Fatal("started before restoring old fragment")
						}
						if scenario == "rollback failed" {
							return CmdResult{}, errors.New("start failed")
						}
						start(106, offer.managed.path)
					default:
						t.Fatal(args)
					}
				default:
					t.Fatalf("unexpected command: %s %v", bin, args)
				}
				return CmdResult{}, nil
			}
			instance := moduleRuntime{nginxRuntime: runtime, selection: before, confPath: runtime.conf, conf: []byte("events {}"), binaryHash: binaryHash}
			if scenario == "service changed" {
				offer.restartService = "openresty.service"
			}
			master, err, uncertain := instance.switchModuleFragment(t.Context(), path, offer)
			want := original
			wantCommands := ""
			switch scenario {
			case "success", "ambiguous restart":
				want = offer.fragmentBody(instance)
				wantCommands = "restart"
			case "start failed", "rollback failed":
				wantCommands = "restart,start"
			case "fragment drift":
				want = []byte("user edit")
			}
			wantUncertain := scenario == "rollback failed" || scenario == "ambiguous restart" || scenario == "fragment drift"
			if (err == nil) != (scenario == "success") || uncertain != wantUncertain || !bytes.Equal(read(), want) ||
				strings.Join(commands, ",") != wantCommands || !uncertain && master.pid != strconv.Itoa(pid) {
				t.Fatalf("commands=%v master=%v err=%v uncertain=%v fragment=%s", commands, master, err, uncertain, read())
			}
		})
	}
}
