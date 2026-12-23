package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"posse/internal/rpc"
	"posse/internal/store"
)

func TestPermissionDecideRejectsTerminalPeer(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	// 放入一条挂起的工具权限审批
	req := PermRequest{
		ID:         "perm_test_1",
		TerminalID: s.ID,
		Agent:      "claude",
		Tool:       "Bash",
		Summary:    "rm -rf /tmp/demo",
		CreatedAt:  time.Now(),
	}
	ch := make(chan permOutcome, 1)
	d.perms.mu.Lock()
	if d.perms.waits == nil {
		d.perms.waits = map[string]*permWaiter{}
	}
	d.perms.waits[req.ID] = &permWaiter{req: req, ch: ch, isDiscussion: true}
	d.perms.mu.Unlock()

	raw, _ := json.Marshal(map[string]string{"permId": req.ID, "behavior": "allow"})

	// 1. 终端子进程（即便未传 caller）调用 discussion.permission.decide 与 permission.decide 都必须返回 permission_denied
	termCtx := rpc.WithPeerPID(ctx, s.Pid())
	for _, fn := range []struct {
		name string
		call func(context.Context, json.RawMessage) (any, error)
	}{
		{"discussion.permission.decide", d.discPermissionDecide},
		{"permission.decide", d.permissionDecide},
	} {
		_, err := fn.call(termCtx, raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("%s from terminal peer = %v, want permission_denied", fn.name, err)
		}
	}

	// 2. permission.list 可见该挂起项
	listRaw, _ := json.Marshal(map[string]any{"terminal": s.ID})
	listRes, err := d.permissionList(termCtx, listRaw)
	if err != nil {
		t.Fatalf("permission.list: %v", err)
	}
	pending := listRes.(map[string]any)["pending"].([]PermRequest)
	if len(pending) != 1 || pending[0].ID != req.ID {
		t.Fatalf("pending = %+v, want [%s]", pending, req.ID)
	}

	// 3. 非终端进程（模拟本机 GUI / 人工终端外调用）可正常裁决
	guiCtx := rpc.WithPeerPID(ctx, os.Getpid())
	decRes, err := d.permissionDecide(guiCtx, raw)
	if err != nil {
		t.Fatalf("permission.decide from GUI peer: %v", err)
	}
	if decided, _ := decRes.(map[string]any)["decided"].(bool); !decided {
		t.Fatalf("decided = %v, want true", decRes)
	}
	select {
	case out := <-ch:
		if out.behavior != "allow" || out.source != "desktop" {
			t.Fatalf("outcome = %+v, want allow/desktop", out)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for permission outcome")
	}

	// 4. 已裁决记录可通过 permission.list --resolved 查到
	resRaw, _ := json.Marshal(map[string]any{"terminal": s.ID, "resolved": true})
	resList, err := d.permissionList(guiCtx, resRaw)
	if err != nil {
		t.Fatalf("permission.list resolved: %v", err)
	}
	resolved := resList.(map[string]any)["resolved"].([]ResolvedPerm)
	if len(resolved) != 1 || resolved[0].ID != req.ID || resolved[0].Behavior != "allow" {
		t.Fatalf("resolved = %+v, want [%s allow]", resolved, req.ID)
	}
}
