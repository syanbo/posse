package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/rpc"
)

func TestTerminalTurnSnapshotCLICommands(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-cli-snap-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	var gotUndo []rpc.TerminalTurnRestoreParams
	var gotRedo []rpc.TerminalTurnRestoreParams
	srv := rpc.NewServer()
	srv.Handle("terminal.turnSnapshots", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.TerminalTurnSnapshotsParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		return rpc.TerminalTurnSnapshotsResult{
			Terminal: p.Terminal,
			ActiveTurn: &rpc.TurnSnapshotActive{
				Seq:       3,
				Dir:       "/repo",
				FileCount: 1,
				Files:     []rpc.TurnSnapshotFile{{Path: "wip.go", Status: "M"}},
			},
			Undo: []rpc.TurnSnapshot{{
				Seq:       2,
				Dir:       "/repo",
				FileCount: 1,
				Files:     []rpc.TurnSnapshotFile{{Path: "main.go", Status: "M"}},
			}},
			Redo: []rpc.TurnSnapshot{},
		}, nil
	})
	srv.Handle("terminal.turnUndo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.TerminalTurnRestoreParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		gotUndo = append(gotUndo, p)
		if p.Seq == 77 && !p.Force {
			data, _ := json.Marshal(rpc.TurnSnapshotConflictData{
				Kind:  rpc.TurnConflictWorktreeModified,
				Seq:   77,
				Files: []rpc.TurnSnapshotFile{{Path: "main.go", Status: "M"}},
			})
			return nil, &rpc.Error{
				Code:    rpc.CodeConflict,
				Message: "worktree was modified after the last turn (1 file(s))",
				Data:    data,
			}
		}
		return rpc.TerminalTurnRestoreResult{
			Terminal: p.Terminal,
			Snapshot: rpc.TurnSnapshot{
				Seq:       2,
				FileCount: 1,
				Files:     []rpc.TurnSnapshotFile{{Path: "main.go", Status: "M"}},
			},
			Files: []rpc.TurnSnapshotFile{{Path: "main.go", Status: "M"}},
		}, nil
	})
	srv.Handle("terminal.turnRedo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.TerminalTurnRestoreParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		gotRedo = append(gotRedo, p)
		return rpc.TerminalTurnRestoreResult{
			Terminal: p.Terminal,
			Snapshot: rpc.TurnSnapshot{
				Seq:       2,
				FileCount: 1,
				Files:     []rpc.TurnSnapshotFile{{Path: "main.go", Status: "M"}},
			},
			Files: []rpc.TurnSnapshotFile{{Path: "main.go", Status: "M"}},
		}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	run := func(jsonOut bool, fn func(*env, []string) error, args ...string) (string, string, error) {
		var out, errOut bytes.Buffer
		e := &env{home: dir, socket: sock, json: jsonOut, out: &out, errOut: &errOut}
		err := fn(e, args)
		return out.String(), errOut.String(), err
	}

	// 1. 设 POSSE_TERMINAL_ID=t_self，验证默认终端推导与 AllowActiveSelf 自动置位
	t.Setenv("POSSE_TERMINAL_ID", "t_self")

	out, _, err := run(false, cmdTerminalSnapshots)
	if err != nil {
		t.Fatalf("snapshots failed: %v", err)
	}
	if !strings.Contains(out, "active turn #3") || !strings.Contains(out, "seq 2") || !strings.Contains(out, "M main.go") {
		t.Fatalf("unexpected snapshots output:\n%s", out)
	}

	// 本终端 --current
	out, _, err = run(false, cmdTerminalUndo, "--current")
	if err != nil {
		t.Fatalf("undo --current failed: %v", err)
	}
	if !strings.Contains(out, "reverted current turn t_self") {
		t.Fatalf("unexpected undo --current output: %q", out)
	}
	if len(gotUndo) != 1 || gotUndo[0].Terminal != "t_self" || !gotUndo[0].Current || !gotUndo[0].AllowActiveSelf {
		t.Fatalf("unexpected undo --current params: %+v", gotUndo)
	}

	// 跨终端调用（目标不是 POSSE_TERMINAL_ID）绝不置位 AllowActiveSelf
	_, _, err = run(false, cmdTerminalUndo, "t_other")
	if err != nil {
		t.Fatalf("undo t_other failed: %v", err)
	}
	if len(gotUndo) != 2 || gotUndo[1].Terminal != "t_other" || gotUndo[1].AllowActiveSelf {
		t.Fatalf("cross-terminal undo must not set AllowActiveSelf: %+v", gotUndo[1])
	}

	// 冲突时输出可读冲突文件与 --force 提示
	_, errOut, err := run(false, cmdTerminalUndo, "--seq", "77")
	if err == nil {
		t.Fatal("expected conflict error")
	}
	if !strings.Contains(errOut, "M main.go") || !strings.Contains(errOut, "--seq 77 --force") {
		t.Fatalf("expected conflict hint with file and --force command, got:\n%s", errOut)
	}

	// 重做（JSON 模式）
	out, _, err = run(true, cmdTerminalRedo, "--seq", "2")
	if err != nil {
		t.Fatalf("redo json failed: %v", err)
	}
	if len(gotRedo) != 1 || gotRedo[0].Terminal != "t_self" || !gotRedo[0].AllowActiveSelf || gotRedo[0].Seq != 2 {
		t.Fatalf("unexpected redo params: %+v", gotRedo)
	}
	var jsonResp map[string]any
	if err := json.Unmarshal([]byte(out), &jsonResp); err != nil || jsonResp["ok"] != true {
		t.Fatalf("unexpected json output: %q err=%v", out, err)
	}
}
