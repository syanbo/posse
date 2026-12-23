package cli

import (
	"bufio"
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

func TestPhaseGEventsAndGuideCLI(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "posse-phase-g-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	// 1. posse agent guide overview & specific topic & --json & unknown topic
	code, out, errOut := runCLI(t, home, "agent", "guide")
	if code != 0 || !strings.Contains(out, "posse agent guide discussions") {
		t.Fatalf("agent guide overview failed (%d): %s %s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, home, "agent", "guide", "discussions", "--json")
	if code != 0 || !strings.Contains(out, `"topic":"discussions"`) {
		t.Fatalf("agent guide discussions --json failed (%d): %s %s", code, out, errOut)
	}
	if code, _, _ := runCLI(t, home, "agent", "guide", "nonexistent"); code == 0 {
		t.Fatal("expected unknown guide topic to fail")
	}

	// 2. posse daemon events 流式接收 NDJSON 并按 --limit 退出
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
	srv := rpc.NewServer()
	srv.HandleStream("events.subscribe", func(_ context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
		rpc.WriteResult(conn, map[string]any{"subscribed": true, "seq": 10})
		enc := json.NewEncoder(conn)
		_ = enc.Encode(streamEvent{Seq: 11, Topic: "system", Kind: "heartbeat", At: time.Now().UnixMilli()})
		_ = enc.Encode(streamEvent{Seq: 12, Topic: "task", Kind: "updated", ResourceID: "k_1", At: time.Now().UnixMilli()})
		_ = enc.Encode(streamEvent{Seq: 13, Topic: "discussion", Kind: "updated", ResourceID: "d_1", At: time.Now().UnixMilli()})
		return nil
	})
	go srv.Serve(ctx, ln)

	code, out, errOut = runCLI(t, home, "daemon", "events", "--topic", "task,discussion", "--limit", "2", "--json")
	if code != 0 {
		t.Fatalf("daemon events failed (%d): out=%s err=%s", code, out, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"k_1"`) || !strings.Contains(lines[1], `"d_1"`) {
		t.Fatalf("unexpected events output (heartbeats should be filtered by default): %q", out)
	}
}
