package app

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"posse/internal/rpc"
)

func TestReloadTaskGroupDecodesWorkspaceDiffChanges(t *testing.T) {
	a, f := requestTestApp(t, "local")
	takeRequestTestControl(t, a)
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, dc rpc.DesktopCall) (any, error) {
		switch dc.Method {
		case "task.list":
			return []taskGroupItem{{
				ID: "k_1", Group: "g_1", Agent: "antigravity", Model: "gemini-4-carbon",
				Status: "done", WorkspaceID: "w_1", WorkspaceKind: "worktree", Branch: "feat-1-agy",
			}}, nil
		case "workspace.diff":
			return map[string]any{
				"workspace":  "posse/feat-1-agy",
				"branch":     "feat-1-agy",
				"base":       "main",
				"commits":    1,
				"files":      2,
				"insertions": 14,
				"deletions":  3,
				"untracked":  1,
				"dirty":      false,
			}, nil
		default:
			return json.RawMessage(`{}`), nil
		}
	}
	f.mu.Unlock()

	a.openTaskGroup("g_1")
	awaitHostUpdate(t, a)
	if len(a.taskGroup.items) != 1 {
		t.Fatalf("items = %+v, want 1 item", a.taskGroup.items)
	}
	got := a.taskGroup.items[0]
	if !got.DiffLoaded || got.DiffFiles != 3 || got.DiffAdd != 14 || got.DiffDel != 3 {
		t.Fatalf("decoded diff stats = loaded:%v (%d,+%d,-%d), want (3,+14,-3)", got.DiffLoaded, got.DiffFiles, got.DiffAdd, got.DiffDel)
	}
}

func TestTaskGroupAdoptOnlyCleansAfterMergeSucceeds(t *testing.T) {
	run := func(mergeErr error) []string {
		a, f := requestTestApp(t, "local")
		takeRequestTestControl(t, a)
		var mu sync.Mutex
		var calls []string
		f.mu.Lock()
		f.desktopCall = func(_ context.Context, dc rpc.DesktopCall) (any, error) {
			mu.Lock()
			calls = append(calls, dc.Method)
			mu.Unlock()
			switch dc.Method {
			case "workspace.merge":
				if mergeErr != nil {
					return nil, mergeErr
				}
				return map[string]any{"merged": true}, nil
			case "task.close", "workspace.rm":
				return map[string]any{"ok": true}, nil
			case "task.list":
				return []taskGroupItem{}, nil
			default:
				return json.RawMessage(`{}`), nil
			}
		}
		f.mu.Unlock()

		winner := taskGroupItem{ID: "k_win", WorkspaceID: "w_win", WorkspaceKind: "worktree", Branch: "feat-1-agy", Status: "done"}
		loser := taskGroupItem{ID: "k_lose", WorkspaceID: "w_lose", WorkspaceKind: "worktree", Branch: "feat-2-grok", Status: "done"}
		a.taskGroup = taskGroupView{
			open:    true,
			groupID: "g_1",
			items:   []taskGroupItem{winner, loser},
		}
		a.adoptGroupWinner(winner)
		awaitHostUpdate(t, a)
		if mergeErr == nil {
			awaitHostUpdate(t, a)
		}
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}

	failCalls := run(rpc.Errorf(rpc.CodeConflict, "merge conflict"))
	if slices.Contains(failCalls, "task.close") || slices.Contains(failCalls, "workspace.rm") {
		t.Fatalf("merge failure must never clean up sibling branches, calls=%v", failCalls)
	}

	okCalls := run(nil)
	if !slices.Contains(okCalls, "workspace.merge") || !slices.Contains(okCalls, "task.close") || !slices.Contains(okCalls, "workspace.rm") {
		t.Fatalf("successful adopt should merge then close and remove sibling, calls=%v", okCalls)
	}
}
