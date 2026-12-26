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

func TestHistorySearchScentOutputAndSinceBranchFlags(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "posse-hist-scent-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	// 非法 --since 在本地直接拦截，不发 RPC
	for _, bad := range []string{"0d", "-7d", "invalid-date"} {
		if code, _, _ := runCLI(t, home, "history", "search", "PeerPID", "--since", bad); code == 0 {
			t.Fatalf("expected invalid --since %q to fail", bad)
		}
		if code, _, _ := runCLI(t, home, "history", "list", "--since", bad); code == 0 {
			t.Fatalf("expected history list --since %q to fail", bad)
		}
	}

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

	var searchParams, listParams map[string]any
	updated := time.Date(2026, 12, 25, 16, 40, 0, 0, time.Local)
	hitAt := time.Date(2026, 12, 25, 16, 15, 0, 0, time.Local)
	srv := rpc.NewServer()
	srv.Handle("history.search", func(_ context.Context, raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &searchParams); err != nil {
			return nil, err
		}
		return map[string]any{
			"hits": []history.Hit{{
				Session: history.Session{
					Agent:     "codex",
					ID:        "cx_scent_1",
					Title:     "Tighten PeerPID gate",
					Cwd:       "/work/posse",
					Branch:    "history-scent",
					Parent:    "aaaaaaaa-1111-4111-8111-111111111111",
					Messages:  48,
					UpdatedAt: updated,
				},
				Matches: 4,
				Role:    "assistant",
				Seq:     42,
				At:      hitAt,
				Snippet: "verified PeerPID and SID check",
			}},
			"status": map[string]any{"sessions": 10, "messages": 200},
		}, nil
	})
	srv.Handle("history.list", func(_ context.Context, raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &listParams); err != nil {
			return nil, err
		}
		return map[string]any{"sessions": []history.Session{}}, nil
	})
	go srv.Serve(ctx, ln)

	code, out, errOut := runCLI(t, home, "history", "search", "PeerPID", "--since", "7d", "--branch", "history-scent")
	if code != 0 {
		t.Fatalf("history search failed (%d): %s %s", code, out, errOut)
	}
	if searchParams["since"] != "7d" || searchParams["branch"] != "history-scent" {
		t.Fatalf("expected since/branch forwarded, got %+v", searchParams)
	}
	for _, wantCue := range []string{
		"2026-12-25 (",
		"4 matches",
		"branch:history-scent",
		"parent:aaaaaaaa-111",
		"[42/48] assistant (16:15):",
	} {
		if !strings.Contains(out, wantCue) {
			t.Fatalf("missing high-scent cue %q in search stdout:\n%s", wantCue, out)
		}
	}

	code, _, errOut = runCLI(t, home, "history", "list", "--since", "2026-12-01", "--branch", "main")
	if code != 0 {
		t.Fatalf("history list --since --branch failed (%d): %s", code, errOut)
	}
	if listParams["since"] != "2026-12-01" || listParams["branch"] != "main" {
		t.Fatalf("expected list since/branch forwarded, got %+v", listParams)
	}
}
