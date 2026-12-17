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
	"posse/internal/store"
)

func TestScheduleCLISessionMode(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "ps")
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

	var lastCreate, lastUpdate map[string]any
	srv := rpc.NewServer()
	srv.Handle("schedule.create", func(_ context.Context, raw json.RawMessage) (any, error) {
		_ = json.Unmarshal(raw, &lastCreate)
		return scheduleInfo{
			Schedule: store.Schedule{
				ID:          "sc_cli1",
				Name:        "Daily draft",
				SessionMode: store.ScheduleSessionReuse,
			},
		}, nil
	})
	srv.Handle("schedule.update", func(_ context.Context, raw json.RawMessage) (any, error) {
		_ = json.Unmarshal(raw, &lastUpdate)
		return scheduleInfo{
			Schedule: store.Schedule{
				ID:          "sc_cli1",
				Name:        "Daily draft",
				SessionMode: store.ScheduleSessionNew,
			},
		}, nil
	})
	srv.Handle("schedule.show", func(_ context.Context, _ json.RawMessage) (any, error) {
		return scheduleDetail{
			scheduleInfo: scheduleInfo{
				Schedule: store.Schedule{
					ID:            "sc_cli1",
					Name:          "Daily draft",
					Enabled:       true,
					Expr:          "30 20 * * *",
					Timezone:      "Asia/Shanghai",
					GraceMinutes:  30,
					OverlapPolicy: store.ScheduleOverlapSkip,
					TimeoutSec:    900,
					Agent:         "antigravity",
					Permission:    store.SchedulePermReadOnly,
					WorkspaceMode: store.ScheduleWSExisting,
					SessionMode:   store.ScheduleSessionReuse,
					SessionRuns:   2,
					KeepWorktrees: 3,
				},
				WorkspaceName: "Works/main",
			},
		}, nil
	})
	go srv.Serve(ctx, ln)

	t.Setenv("POSSE_HOME", home)
	t.Setenv("POSSE_SOCKET", sock)

	run := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		e := &env{home: home, socket: sock, out: &out, errOut: &errBuf}
		cmd, cargs := lookup(args)
		if cmd == nil {
			t.Fatalf("unknown command: %v", args)
		}
		if err := cmd.run(e, cargs); err != nil {
			t.Fatalf("run(%v) failed: %v (stderr=%q stdout=%q)", args, err, errBuf.String(), out.String())
		}
		return out.String()
	}

	run("schedule", "create",
		"--name", "Daily draft",
		"--cron", "30 20 * * *",
		"--workspace", "w_1",
		"--workspace-mode", "existing",
		"--session-mode", "reuse",
		"--agent", "antigravity",
		"--prompt", "Draft report",
	)
	if lastCreate["sessionMode"] != "reuse" || lastCreate["workspaceMode"] != "existing" {
		t.Fatalf("unexpected create params: %+v", lastCreate)
	}

	// 未显式指定 --workspace-mode 时不应硬传 new-per-run，让非 git 文件夹项目按服务端自动落 existing
	lastCreate = nil
	run("schedule", "create",
		"--name", "Folder reuse",
		"--cron", "30 20 * * *",
		"--workspace", "w_folder",
		"--session-mode", "reuse",
		"--agent", "antigravity",
		"--prompt", "Draft report",
	)
	if _, hasWSMode := lastCreate["workspaceMode"]; hasWSMode {
		t.Fatalf("omitted --workspace-mode should not send workspaceMode: %+v", lastCreate)
	}
	if lastCreate["sessionMode"] != "reuse" {
		t.Fatalf("expected sessionMode=reuse, got %+v", lastCreate)
	}

	run("schedule", "update", "sc_cli1", "--session-mode", "new")
	if lastUpdate["sessionMode"] != "new" {
		t.Fatalf("unexpected update params: %+v", lastUpdate)
	}

	shown := run("schedule", "show", "sc_cli1")
	if !strings.Contains(shown, "session: reuse (runs=2)") {
		t.Fatalf("expected schedule show output to include session reuse info, got:\n%s", shown)
	}
}
