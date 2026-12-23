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

func TestBotSkipEscalationRejectedFromTerminalPeer(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 启动一个普通非只读托管终端，模拟终端内运行的 agent
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	termCtx := rpc.WithPeerPID(ctx, s.Pid())
	guiCtx := rpc.WithPeerPID(ctx, os.Getpid())

	// 1. 终端子进程禁止新建 permission=skip 的机器人
	_, err = d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		Name:       "SkipBot",
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal creating skip bot = %v, want permission_denied", err)
	}

	// 2. 终端子进程可创建 ask 机器人，但禁止将其提权到 skip
	askRes, err := d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		Name:       "AskBot",
		Agent:      "claude",
		Permission: store.BotPermAsk,
	}))
	if err != nil {
		t.Fatalf("terminal creating ask bot: %v", err)
	}
	askBot := askRes.(roleSaveResult).Bot

	_, err = d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		ID:         askBot.ID,
		Name:       askBot.Name,
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal escalating ask->skip = %v, want permission_denied", err)
	}

	// 3. 人工/GUI 可创建 skip 机器人；此后终端子进程修改其描述（保持 skip）或降权到 ask 均允许
	skipRes, err := d.roleSave(guiCtx, roleStage1JSON(t, roleSaveParams{
		Name:       "HumanSkipBot",
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	if err != nil {
		t.Fatalf("GUI creating skip bot: %v", err)
	}
	skipBot := skipRes.(roleSaveResult).Bot

	if _, err := d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		ID:          skipBot.ID,
		Name:        skipBot.Name,
		Description: "updated by agent",
		Agent:       "claude",
		Permission:  store.BotPermSkip,
	})); err != nil {
		t.Fatalf("terminal editing non-permission field on existing skip bot failed: %v", err)
	}
	if _, err := d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		ID:         skipBot.ID,
		Name:       skipBot.Name,
		Agent:      "claude",
		Permission: store.BotPermAsk,
	})); err != nil {
		t.Fatalf("terminal downgrading skip->ask failed: %v", err)
	}

	// 4. bot.chat.config：终端子进程禁止将 ask 机器人直聊提权到 skip，GUI 允许
	openRaw, _ := json.Marshal(map[string]any{"role": askBot.ID, "workspaceId": w.ID})
	openRes, err := d.roleChatOpen(guiCtx, openRaw)
	if err != nil {
		t.Fatalf("roleChatOpen: %v", err)
	}
	discKey := openRes.(map[string]any)["discussion"].(store.Discussion).Key

	escRaw, _ := json.Marshal(map[string]any{"discussion": discKey, "permission": store.BotPermSkip})
	_, err = d.roleChatConfig(termCtx, escRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal escalating bot chat to skip = %v, want permission_denied", err)
	}
	if _, err := d.roleChatConfig(guiCtx, escRaw); err != nil {
		t.Fatalf("GUI escalating bot chat to skip failed: %v", err)
	}
}
