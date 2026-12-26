package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestDaemonHandoffRejectedFromManagedTerminal(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 挂载真实 unix listener，确保不会在 d.ln == nil 处提前返回
	sockDir, err := os.MkdirTemp("/tmp", "posse-hd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	uln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(sockDir, "possed.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer uln.Close()
	d.ln = newGateListener(uln)

	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	marker := filepath.Join(t.TempDir(), "handoff-ran.txt")
	script := filepath.Join(t.TempDir(), "probe.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ran > "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(daemonHandoffParams{Exe: script})
	termCtx := rpc.WithPeerPID(ctx, s.Pid())
	_, err = d.daemonHandoff(termCtx, raw, func() {})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("daemonHandoff from terminal peer = %v, want permission_denied", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("daemonHandoff executed arbitrary binary despite rejection: %v", statErr)
	}
}

func TestBotPresetsAndDiscussionMemberSkipEscalationRejectedFromTerminal(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()

	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	termCtx := rpc.WithPeerPID(ctx, s.Pid())
	guiCtx := rpc.WithPeerPID(ctx, os.Getpid())

	// 1. bot.presets 禁止托管终端新建 permission=skip 机器人
	presetRaw, _ := json.Marshal(map[string]any{
		"bots": []map[string]any{
			{"name": "PresetSkip", "agent": "claude", "permission": store.BotPermSkip},
		},
	})
	_, err = d.rolePresets(termCtx, presetRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("rolePresets(skip) from terminal peer = %v, want permission_denied", err)
	}

	// 2. discussion.member.add 禁止托管终端添加 permission=skip 成员
	addSkipRaw, _ := json.Marshal(map[string]any{
		"discussion": disc.Key,
		"name":       "EscSkip",
		"agent":      "claude",
		"workspace":  w.ID,
		"permission": store.BotPermSkip,
	})
	_, err = d.discMemberAdd(termCtx, addSkipRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("discMemberAdd(skip) from terminal peer = %v, want permission_denied", err)
	}

	// 3. GUI 添加 ask 成员后，托管终端禁止通过 discussion.member.update 提权到 skip
	addAskRaw, _ := json.Marshal(map[string]any{
		"discussion": disc.Key,
		"name":       "AskMem",
		"agent":      "claude",
		"workspace":  w.ID,
		"permission": store.BotPermAsk,
	})
	added, err := d.discMemberAdd(guiCtx, addAskRaw)
	if err != nil {
		t.Fatalf("gui discMemberAdd(ask): %v", err)
	}
	mem := added.(store.Member)

	updSkipRaw, _ := json.Marshal(map[string]any{
		"member":     mem.ID,
		"permission": store.BotPermSkip,
		"applyNow":   true,
	})
	_, err = d.discMemberUpdate(termCtx, updSkipRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("discMemberUpdate(ask->skip) from terminal peer = %v, want permission_denied", err)
	}
}

func TestReconcileLarkChatTighteningReleasesAllMembersWithoutBlocking(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()

	// 创建两个全局角色（均为 skip），加入同一飞书绑定讨论（多成员 -> 非原生模式）
	botA, err := d.store.SaveBot(store.Bot{
		Name: "LarkHost", Agent: "claude", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	botB, err := d.store.SaveBot(store.Bot{
		Name: "LarkPeer", Agent: "claude", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	addMem := func(bot store.Bot) store.Member {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"discussion": disc.Key,
			"botId":      bot.ID,
			"workspace":  w.ID,
		})
		res, err := d.discMemberAdd(ctx, raw)
		if err != nil {
			t.Fatalf("discMemberAdd(%s): %v", bot.Name, err)
		}
		return res.(store.Member)
	}
	m1 := addMem(botA)
	m2 := addMem(botB)

	// 绑定到飞书群 oc_tighten（默认接待成员 m1）
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		BotID: "lk_bot_1", ChatID: "oc_tighten",
		DiscussionKey: disc.Key, MemberID: m1.ID,
		Active: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// 为两个成员各跑完一轮并保留空闲存活的旧 skip worker 与 TaskDone 绑定
	attachIdleWorker := func(m store.Member) *session {
		t.Helper()
		d.handoff.startMu.RLock()
		s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{BotID: m.BotID})
		d.handoff.startMu.RUnlock()
		if err != nil {
			t.Fatalf("launch worker: %v", err)
		}
		t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })
		_, x, _, err := d.store.PostMessage(store.PostInput{
			Discussion: disc.Key, Author: disc.Host, Body: "seed " + m.ID,
			Target: m.ID, ClientID: "seed-" + m.ID, At: time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		taskID := store.NewID("k_")
		if _, ok, err := d.store.ClaimExecution(store.ClaimInput{
			Exec: x.ID, TaskID: taskID, At: time.Now(),
			Render: func(store.ContextSource) (string, []store.ContextEnd) { return "ctx", nil },
		}); err != nil || !ok {
			t.Fatalf("claim seed exec: ok=%v err=%v", ok, err)
		}
		if err := d.store.BindWorker(x.ID, store.Task{
			ID: taskID, WorkspaceID: w.ID, DiscussionID: disc.Key, Worker: s.ID,
			Agent: "claude", BotID: m.BotID, Permission: store.BotPermSkip,
			Status: store.TaskRunning, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.store.FinishExecution(store.FinishInput{
			RoundCheck: store.RoundCheck{TaskID: taskID, Exec: x.ID, Worker: s.ID},
			Body:       "seed done",
			Summary:    "seed done",
			TaskMsg:    store.Message{ID: "m_seed_" + m.ID, TaskID: taskID, Kind: "done", Body: "seed done", Outcome: store.TaskDone, CreatedAt: time.Now()},
			SkipAck:    true,
			At:         time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		afterSeed, err := d.store.Member(m.ID)
		if err != nil || afterSeed.TaskID == "" || afterSeed.Worker != s.ID {
			t.Fatalf("expected idle worker binding preserved after FinishExecution, got %+v err=%v", afterSeed, err)
		}
		return s
	}
	s1 := attachIdleWorker(m1)
	s2 := attachIdleWorker(m2)

	prevBot := lark.BotConfig{
		ID: "lk_bot_1", Name: "LarkBot", Profile: "p1", Enabled: true,
		TargetBotID: botA.ID, WorkspaceID: w.ID, Agent: "claude",
		PermissionMode: lark.PermSkip,
		Chats:          []lark.ChatOverride{{ChatID: "oc_tighten", MaxPermission: lark.PermSkip}},
	}
	nextBot := prevBot
	nextBot.Chats = []lark.ChatOverride{{ChatID: "oc_tighten", MaxPermission: lark.PermReadOnly}}

	d.reconcileLarkChatBindings(ctx, prevBot, nextBot, "oc_tighten")

	// 1. m1 与同群 m2 的空闲旧 skip worker 都必须被解绑且销毁（不能遗留指向死终端的 task_id/worker，也不能漏放 m2）
	got1, err := d.store.Member(m1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.TaskID != "" || got1.Worker != "" {
		t.Fatalf("m1 worker binding leaked after tightening: task=%q worker=%q", got1.TaskID, got1.Worker)
	}
	if s1.Running() {
		t.Fatal("m1 old skip worker still running after tightening")
	}
	got2, err := d.store.Member(m2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.TaskID != "" || got2.Worker != "" {
		t.Fatalf("sibling member m2 worker binding leaked after tightening: task=%q worker=%q", got2.TaskID, got2.Worker)
	}
	if s2.Running() {
		t.Fatal("sibling member m2 old skip worker escaped group maxPermission tightening")
	}

	// 2. 向 m1 派发下一条消息不得进入 ExecBlocked（以前因残留死亡 TaskID/Worker 会永久卡死）
	var launched int
	d.disc.launch = func(ws store.Workspace, _ string, _ agent.Model, _ string, _ ...string) (*session, error) {
		launched++
		d.handoff.startMu.RLock()
		ns, lerr := d.launchTerminalLocked(ws, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
		d.handoff.startMu.RUnlock()
		if lerr == nil {
			t.Cleanup(func() { d.closeSessions([]*session{ns}, time.Second) })
		}
		return ns, lerr
	}
	postRaw, _ := json.Marshal(map[string]any{
		"discussion": disc.Key,
		"body":       "next message after tighten",
		"target":     m1.ID,
	})
	if _, err := d.discPost(ctx, postRaw); err != nil {
		t.Fatalf("discPost after tighten: %v", err)
	}
	d.dispatchAll()
	execs, err := d.store.Executions(disc.Key)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range execs {
		if x.State == store.ExecBlocked {
			t.Fatalf("member execution wedged in ExecBlocked after tightening: %+v", x)
		}
	}
	if launched == 0 {
		t.Fatal("expected next round to launch a fresh worker instead of blocking")
	}
}
