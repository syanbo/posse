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
