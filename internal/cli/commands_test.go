package cli

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/rpc"
)

func TestDaemonStatusDisplaysPTYUsageAndLimit(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "posse-cli-status-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	sock := filepath.Join(home, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})

	limit := 511
	srv := rpc.NewServer()
	srv.Handle("daemon.status", func(_ context.Context, _ json.RawMessage) (any, error) {
		pty := map[string]any{"active": 12}
		if limit > 0 {
			pty["limit"] = limit
		}
		return map[string]any{
			"version":     "1.0.0-test",
			"pid":         4321,
			"home":        home,
			"startedAt":   time.Now().Add(-5 * time.Minute),
			"terminals":   15,
			"running":     12,
			"rssKB":       20480,
			"footprintKB": 10240,
			"pty":         pty,
		}, nil
	})
	go srv.Serve(ctx, ln)

	// 1. 人类可读输出展示活跃 PTY 用量与系统上限
	code, out, errOut := runCLI(t, home, "daemon", "status")
	if code != 0 {
		t.Fatalf("daemon status failed (%d): %s %s", code, out, errOut)
	}
	if !strings.Contains(out, "pty 12 / 511 (managed active / system limit)") {
		t.Fatalf("expected PTY line with limit in output, got:\n%s", out)
	}

	// 2. --json 透传完整 pty 对象
	code, out, errOut = runCLI(t, home, "daemon", "status", "--json")
	if code != 0 {
		t.Fatalf("daemon status --json failed (%d): %s %s", code, out, errOut)
	}
	var envJSON struct {
		OK     bool `json:"ok"`
		Result struct {
			PTY *struct {
				Active int `json:"active"`
				Limit  int `json:"limit"`
			} `json:"pty"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &envJSON); err != nil {
		t.Fatalf("unmarshal json output: %v\n%s", err, out)
	}
	if !envJSON.OK || envJSON.Result.PTY == nil || envJSON.Result.PTY.Active != 12 || envJSON.Result.PTY.Limit != 511 {
		t.Fatalf("unexpected JSON pty payload: %+v", envJSON.Result.PTY)
	}

	// 3. 系统上限不可用时（limit=0）退化为简洁 active 展示
	limit = 0
	code, out, errOut = runCLI(t, home, "daemon", "status")
	if code != 0 {
		t.Fatalf("daemon status without limit failed (%d): %s %s", code, out, errOut)
	}
	if !strings.Contains(out, "pty 12 active") {
		t.Fatalf("expected fallback PTY active line, got:\n%s", out)
	}
}
