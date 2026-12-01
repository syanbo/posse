package app

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"posse/internal/client"
	"posse/internal/rpc"
)

// 目录被删掉的 worktree 工作区（posse 建的、加进来的）在轮询时移除；还有终端在跑的、上一级目录也不在的不动。
func TestDropGoneWorktrees(t *testing.T) {
	dir, _ := os.MkdirTemp("/tmp", "hv")
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var removed []string
	srv := rpc.NewServer()
	srv.Handle("workspace.rm", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct{ Workspace string }
		json.Unmarshal(raw, &p)
		mu.Lock()
		removed = append(removed, p.Workspace)
		mu.Unlock()
		return map[string]string{"removed": p.Workspace}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	repo := filepath.Join(dir, "repo")
	os.MkdirAll(repo, 0o755)
	a := &app{chatDir: repo, c: &client.Client{Socket: sock}}
	ws := []workspace{
		{ID: "m", ProjectID: "p", Kind: "main", Path: repo},
		{ID: "f", ProjectID: "p", Kind: "folder", Path: repo},
		{ID: "posse", ProjectID: "p", Kind: "worktree", Project: "聊天", Label: "聊天/feat", Name: "feat", Path: filepath.Join(dir, "gone-a")},
		{ID: "attached", ProjectID: "p", Kind: "folder", Project: "聊天", Label: "聊天/attached", Name: "attached", Shown: "branch", Path: filepath.Join(dir, "gone-b")},
		{ID: "busy", ProjectID: "p", Kind: "worktree", Path: filepath.Join(dir, "gone-c"), Terminals: []terminalInfo{{Running: true}}},
		{ID: "unmounted", ProjectID: "p", Kind: "worktree", Path: filepath.Join(dir, "no-volume", "wt")},
	}
	left := a.dropGoneWorktreesRequest(ctx, ws, a.request())
	var ids []string
	for _, w := range left {
		ids = append(ids, w.ID)
	}
	if got, want := ids, []string{"m", "f", "busy", "unmounted"}; !slices.Equal(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}
	// 首次轮询时窗口没有旧的工作区列表，两种目录的通知都从本轮快照识别草稿项目。
	a.runPending()
	m := appL()
	want := m.AppWorkspacesRemoved(strings.Join([]string{m.ChatTitle() + "/feat", m.ChatTitle() + "/branch"}, m.AppListSeparator()))
	if len(a.toasts) != 1 || a.toasts[0].Title != want {
		t.Fatalf("removed notifications %v, want %q", a.toasts, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(removed, []string{"posse", "attached"}) {
		t.Fatalf("removed %v", removed)
	}
}
