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

	"posse/internal/history"
	"posse/internal/rpc"
)

func TestHistoryReadCLIAndGuide(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "posse-hist-read-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	// 1. agent guide history 可发现、可 JSON 输出
	code, out, errOut := runCLI(t, home, "agent", "guide", "history")
	if code != 0 || !strings.Contains(out, "posse history read <session>") {
		t.Fatalf("agent guide history failed (%d): %s %s", code, out, errOut)
	}

	// 2. 参数校验：缺少范围、--around 与 --from/--to 混用、单传 --from、带 --host 均应在本地直接拒绝
	badCases := [][]string{
		{"history", "read", "s1"},
		{"history", "read", "s1", "--around", "10", "--from", "5", "--to", "15"},
		{"history", "read", "s1", "--from", "5"},
		{"history", "read", "s1", "--before", "2", "--from", "0", "--to", "5"},
		{"--host", "mac1", "history", "read", "s1", "--around", "10"},
	}
	for _, args := range badCases {
		if c, _, _ := runCLI(t, home, args...); c == 0 {
			t.Fatalf("expected %v to fail", args)
		}
	}

	// 3. RPC 透传与人类可读 / JSON 输出核验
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

	var lastParams map[string]any
	srv := rpc.NewServer()
	srv.Handle("history.read", func(_ context.Context, raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &lastParams); err != nil {
			return nil, err
		}
		anchor := 12
		return map[string]any{
			"session": history.Session{
				Agent:     "claude",
				ID:        "11111111-1111-4111-8111-111111111111",
				Title:     "Reconnect Fix",
				Cwd:       "/work/posse",
				UpdatedAt: time.Now().Add(-5 * time.Minute),
			},
			"total":        40,
			"anchorSeq":    &anchor,
			"anchorRole":   "tool",
			"anchorHidden": true,
			"truncated":    true,
			"messages": []history.ReadMessage{
				{Seq: 11, Role: "assistant", Text: "Running test", At: time.Now().Add(-6 * time.Minute)},
				{Seq: 13, Role: "assistant", Text: "Found ECONNRESET", Truncated: true},
			},
		}, nil
	})
	go srv.Serve(ctx, ln)

	code, out, errOut = runCLI(t, home, "history", "read", "11111111", "--around", "12", "--before", "1", "--after", "2")
	if code != 0 {
		t.Fatalf("history read human failed (%d): %s %s", code, out, errOut)
	}
	if lastParams["session"] != "11111111" || lastParams["around"] != float64(12) || lastParams["before"] != float64(1) || lastParams["after"] != float64(2) || lastParams["tools"] != false {
		t.Fatalf("unexpected RPC params: %+v", lastParams)
	}
	if !strings.Contains(out, "[11] assistant") || !strings.Contains(out, "[13] assistant") || !strings.Contains(out, "(truncated)") {
		t.Fatalf("unexpected human stdout:\n%s", out)
	}
	if !strings.Contains(errOut, "anchor seq 12 role=tool hidden") {
		t.Fatalf("expected hidden anchor note on stderr, got:\n%s", errOut)
	}

	code, out, errOut = runCLI(t, home, "history", "read", "11111111", "--from", "0", "--to", "5", "--tools", "--json")
	if code != 0 {
		t.Fatalf("history read --json failed (%d): %s %s", code, out, errOut)
	}
	if lastParams["from"] != float64(0) || lastParams["to"] != float64(5) || lastParams["tools"] != true {
		t.Fatalf("unexpected range RPC params: %+v", lastParams)
	}
	if !strings.Contains(out, `"ok":true`) || !strings.Contains(out, `"anchorHidden":true`) {
		t.Fatalf("unexpected JSON stdout:\n%s", out)
	}
}
