package cli

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/rpc"
)

func TestPluginCLIWorkflowAndJSONHelpPassthrough(t *testing.T) {
	home := t.TempDir()
	devDir := filepath.Join(t.TempDir(), "my-tool")

	// 1. posse plugin init --template cli
	var out, errOut strings.Builder
	code := runMainForTest([]string{"plugin", "init", "my.tool", "--template", "cli", "--dir", devDir}, home, &out, &errOut)
	if code != 0 {
		t.Fatalf("plugin init failed (%d): %s", code, errOut.String())
	}

	// 改写 bin/run.sh 打印收到的完整参数和 POSSE_JSON，用于验证 --json 回填与二级 --help 透传
	runSh := filepath.Join(devDir, "bin", "run.sh")
	body := "#!/usr/bin/env bash\necho \"JSON=${POSSE_JSON:-0} ARGS=$*\"\n"
	if err := os.WriteFile(runSh, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	// 2. posse plugin link
	out.Reset()
	errOut.Reset()
	if code := runMainForTest([]string{"plugin", "link", devDir}, home, &out, &errOut); code != 0 {
		t.Fatalf("plugin link failed (%d): %s", code, errOut.String())
	}

	// 3. 动态 CLI 路由 + --json 回填 + 二级 --help 透传（不被宿主 wantsHelp 截胡）
	out.Reset()
	errOut.Reset()
	if code := runMainForTest([]string{"my-tool", "sub", "--help", "--json"}, home, &out, &errOut); code != 0 {
		t.Fatalf("plugin cli forward failed (%d): %s", code, errOut.String())
	}
	got := strings.TrimSpace(out.String())
	if !strings.Contains(got, "JSON=1") || !strings.Contains(got, "sub --help --json") {
		t.Fatalf("expected --json backfill and --help passthrough, got %q", got)
	}

	// 4. 未安装官方插件 ios 应输出明确安装引导
	out.Reset()
	errOut.Reset()
	if code := runMainForTest([]string{"ios", "devices"}, home, &out, &errOut); code == 0 {
		t.Fatalf("expected uninstalled official plugin 'ios' to fail with guidance")
	}
	if !strings.Contains(errOut.String(), "posse plugin install posse.ios") {
		t.Fatalf("expected official install guidance, got %q", errOut.String())
	}

	// 5. posse plugin dump & doctor
	out.Reset()
	errOut.Reset()
	if code := runMainForTest([]string{"plugin", "doctor", "--json"}, home, &out, &errOut); code != 0 {
		t.Fatalf("plugin doctor failed (%d): %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"ok":true`) {
		t.Fatalf("unexpected doctor json: %s", out.String())
	}

	// 6. posse plugin init --template script + posse run
	out.Reset()
	errOut.Reset()
	if code := runMainForTest([]string{"plugin", "init", "hello", "--template", "script"}, home, &out, &errOut); code != 0 {
		t.Fatalf("script init failed (%d): %s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runMainForTest([]string{"run", "hello"}, home, &out, &errOut); code != 0 {
		t.Fatalf("posse run hello failed (%d): %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Hello from hello") {
		t.Fatalf("unexpected script output: %q", out.String())
	}
}

func TestPluginListRoutesThroughRemoteHost(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "posse-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	sock := filepath.Join(home, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	srv := rpc.NewServer()
	var gotHost, gotMethod string
	srv.Handle("host.call", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Host   string `json:"host"`
			Method string `json:"method"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		gotHost, gotMethod = p.Host, p.Method
		return map[string]any{
			"plugins": []map[string]any{
				{
					"id":          "remote.demo",
					"version":     "1.2.3",
					"runtimeType": "rpc",
					"enabled":     true,
					"source":      "github:demo/remote",
					"status":      map[string]any{"running": true},
				},
			},
			"official": []any{},
		}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	var out, errOut strings.Builder
	code := runMainForTest([]string{"--host", "remote-mac", "plugin", "list", "--json"}, home, &out, &errOut)
	if code != 0 {
		t.Fatalf("plugin list --host failed (%d): %s", code, errOut.String())
	}
	if gotHost != "remote-mac" || gotMethod != "plugin.list" {
		t.Fatalf("host.call = (%q, %q), want (remote-mac, plugin.list)", gotHost, gotMethod)
	}
	if !strings.Contains(out.String(), `"remote.demo"`) || !strings.Contains(out.String(), `"running":true`) {
		t.Fatalf("expected remote plugin output, got: %s", out.String())
	}
}
