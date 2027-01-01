package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/store"
)

func TestNativeBotSessionEndToEndAndLazyResume(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	discIdleInterruptGrace = 20 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	defer func() {
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
	}()

	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	// 第二个工作区（验证跨项目切换后清空 NativeSessionID）
	dir2 := t.TempDir()
	p2 := store.Project{ID: "p_native_2", Name: "proj2", Path: dir2, Kind: "dir", CreatedAt: time.Now()}
	if err := d.store.AddProject(p2); err != nil {
		t.Fatalf("AddProject: %v", err)
	}
	w2 := store.Workspace{ID: "w_native_2", ProjectID: p2.ID, Name: "main", Path: dir2, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(w2); err != nil {
		t.Fatalf("AddWorkspace: %v", err)
	}

	// 新建全局机器人并打开 1:1 并行会话
	bot, err := d.store.SaveBot(store.Bot{
		Name:               "Architect",
		Description:        "System architect",
		Agent:              "claude",
		DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatalf("SaveBot: %v", err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatalf("botChatOpen: %v", err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	transcript := filepath.Join(t.TempDir(), "native-sid-1.jsonl")
	const sessionID = "native-sid-1"

	var mu sync.Mutex
	var launchPrompts []string
	var resumedSIDs []string

	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		mu.Lock()
		launchPrompts = append(launchPrompts, prompt)
		mu.Unlock()
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: bot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{
			Status:         agent.StatusWorking,
			SessionID:      sessionID,
			TranscriptPath: transcript,
			At:             time.Now(),
		})
		return s, nil
	}
	d.disc.resume = func(w store.Workspace, name, sid string, m agent.Model, env ...string) (*session, error) {
		mu.Lock()
		resumedSIDs = append(resumedSIDs, sid)
		mu.Unlock()
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: bot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{
			Status:         agent.StatusStarting,
			SessionID:      sid,
			TranscriptPath: transcript,
			At:             time.Now(),
		})
		return s, nil
	}

	appendTranscript := func(line string) {
		t.Helper()
		f, err := os.OpenFile(transcript, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}

	// --- 第 1 轮：冷启动，无 posse task done 指令 + 实时草稿 + 正常停下自动定稿 ---
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "帮我梳理一下认证模块",
	})); err != nil {
		t.Fatalf("discPost round 1: %v", err)
	}
	d.dispatchAll()

	mu.Lock()
	if len(launchPrompts) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 cold launch, got %d", len(launchPrompts))
	}
	firstPrompt := launchPrompts[0]
	mu.Unlock()
	if strings.Contains(firstPrompt, "posse task done") || strings.Contains(firstPrompt, "posse discussion read") {
		t.Fatalf("native cold prompt must not inject posse task instructions, got:\n%s", firstPrompt)
	}
	if !strings.Contains(firstPrompt, "帮我梳理一下认证模块") {
		t.Fatalf("native cold prompt missing user body:\n%s", firstPrompt)
	}

	m1, err := d.store.Member(member.ID)
	if err != nil || m1.Worker == "" {
		t.Fatalf("expected member worker bound, got m=%+v err=%v", m1, err)
	}
	if m1.NativeSessionID != sessionID {
		t.Fatalf("expected NativeSessionID=%q persisted, got %q", sessionID, m1.NativeSessionID)
	}
	s1 := d.liveSession(m1.Worker)
	if s1 == nil {
		t.Fatalf("expected live session %s", m1.Worker)
	}
	// 写入第一轮日志正文，并确认活跃期间 discProgressFor 能带出实时 Draft
	appendTranscript(`{"type":"user","uuid":"u1","timestamp":"2026-10-29T00:00:00Z","message":{"role":"user","content":"帮我梳理一下认证模块"}}`)
	appendTranscript(`{"type":"assistant","uuid":"a1","timestamp":"2026-10-29T00:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"认证模块分为 Token 签发与 Hook 校验两层。"}]}}`)

	xsActive, _ := d.store.ActiveExecutions()
	prog := d.discProgressFor(xsActive)
	if len(xsActive) != 1 || !strings.Contains(prog[xsActive[0].ID].Draft, "认证模块分为 Token 签发与 Hook 校验两层") {
		t.Fatalf("expected live draft in discProgressFor, xs=%+v prog=%+v", xsActive, prog)
	}

	// 模拟 CLI 本轮工作后回到空闲并度过静默宽限期，触发 Stop 复核
	s1.noteBusy(time.Now())
	time.Sleep(5 * time.Millisecond)
	idleAt := time.Now()
	s1.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: sessionID, TranscriptPath: transcript, At: idleAt})
	s1.noteIdle(idleAt)
	time.Sleep(discIdleInterruptGrace + 10*time.Millisecond)
	d.checkDiscWorkerIdle(s1, 0, idleAt)

	msgs1, err := d.store.DiscMessages(disc.Key, 0, 20)
	if err != nil {
		t.Fatalf("DiscMessages round 1: %v", err)
	}
	var gotReply1 string
	for _, msg := range msgs1 {
		if msg.Kind == store.DiscReply {
			gotReply1 = msg.Body
		}
	}
	if gotReply1 != "认证模块分为 Token 签发与 Hook 校验两层。" {
		t.Fatalf("round 1 reply = %q", gotReply1)
	}

	// --- 第 2 轮：热 PTY 续轮（continueRound）直接投递干净用户文本，不走 hook，只提取第 2 轮增量回复 ---
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "继续展开 Hook 校验",
	})); err != nil {
		t.Fatalf("discPost round 2: %v", err)
	}
	d.dispatchAll()

	// 核对 continueRound 生成了干净的 MsgKindNativePrompt（不含 posse task check 模板），
	// 且 hook takeNudge 会跳过 native_prompt、deliver takeNudgeFor 直接返回原始用户文本。
	inbox2, err := d.store.Inbox(store.Inbox{TaskID: m1.TaskID})
	if err != nil {
		t.Fatalf("Inbox round 2: %v", err)
	}
	var nativeMsg store.Message
	for _, im := range inbox2 {
		if im.Kind == store.MsgKindNativePrompt {
			nativeMsg = im
		}
	}
	if nativeMsg.ID == "" || nativeMsg.Body != "继续展开 Hook 校验" {
		t.Fatalf("expected clean native_prompt in task inbox, got %+v", inbox2)
	}
	// 等 continueRound 异步触发的 deliver 跑完后，重置 nudged 标记以确定性验证 hook 路径跳过、deliver 路径返回原生提示
	time.Sleep(50 * time.Millisecond)
	d.store.UnmarkNudged([]string{nativeMsg.ID})
	if viaHook, _ := d.takeNudge(s1.ID); viaHook != "" {
		t.Fatalf("hook takeNudge must skip native_prompt, got %q", viaHook)
	}
	rawPrompt, _, isNative := d.takeNudgeFor(s1.ID, false, false)
	if !isNative || rawPrompt != "继续展开 Hook 校验" {
		t.Fatalf("deliver takeNudgeFor = (%q, isNative=%v), want raw user prompt", rawPrompt, isNative)
	}

	appendTranscript(`{"type":"user","uuid":"u2","timestamp":"2026-10-29T00:01:00Z","message":{"role":"user","content":"继续展开 Hook 校验"}}`)
	appendTranscript(`{"type":"assistant","uuid":"a2","timestamp":"2026-10-29T00:01:01Z","message":{"role":"assistant","content":[{"type":"text","text":"Hook 校验由 PreToolUse 拦截器执行。"}]}}`)

	s1.noteBusy(time.Now())
	time.Sleep(5 * time.Millisecond)
	idleAt2 := time.Now()
	s1.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: sessionID, TranscriptPath: transcript, At: idleAt2})
	s1.noteIdle(idleAt2)
	time.Sleep(discIdleInterruptGrace + 10*time.Millisecond)
	d.checkDiscWorkerIdle(s1, 0, idleAt2)

	msgs2, _ := d.store.DiscMessages(disc.Key, 0, 20)
	var replies []string
	for _, msg := range msgs2 {
		if msg.Kind == store.DiscReply {
			replies = append(replies, msg.Body)
		}
	}
	if len(replies) != 2 || replies[1] != "Hook 校验由 PreToolUse 拦截器执行。" {
		t.Fatalf("round 2 replies = %+v", replies)
	}

	// --- 第 3 轮：空闲回收 PTY 后发新消息，自动 --resume 同一 NativeSessionID ---
	if n := d.reclaimIdleWorkers(disc.Key, true); n != 1 {
		t.Fatalf("reclaimIdleWorkers = %d, want 1", n)
	}
	mAfterReclaim, err := d.store.Member(member.ID)
	if err != nil || mAfterReclaim.Worker != "" || mAfterReclaim.NativeSessionID != sessionID {
		t.Fatalf("after reclaim expected empty worker + preserved NativeSessionID, got %+v", mAfterReclaim)
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "再补一条测试建议",
	})); err != nil {
		t.Fatalf("discPost round 3: %v", err)
	}
	d.dispatchAll()

	mu.Lock()
	gotResumed := append([]string(nil), resumedSIDs...)
	mu.Unlock()
	if len(gotResumed) != 1 || gotResumed[0] != sessionID {
		t.Fatalf("expected lazy --resume with %q, got %+v", sessionID, gotResumed)
	}
	m3, _ := d.store.Member(member.ID)
	s3 := d.liveSession(m3.Worker)
	if s3 == nil {
		t.Fatalf("expected resumed live session")
	}
	inbox3, _ := d.store.Inbox(store.Inbox{TaskID: m3.TaskID})
	foundResumedPrompt := false
	for _, im := range inbox3 {
		if im.Kind == store.MsgKindNativePrompt && im.Body == "再补一条测试建议" {
			foundResumedPrompt = true
			d.store.MarkNudged([]string{im.ID}, time.Now())
		}
	}
	if !foundResumedPrompt {
		t.Fatalf("expected resumed native_prompt in task inbox, got %+v", inbox3)
	}
	appendTranscript(`{"type":"user","uuid":"u3","timestamp":"2026-10-29T00:02:00Z","message":{"role":"user","content":"再补一条测试建议"}}`)
	appendTranscript(`{"type":"assistant","uuid":"a3","timestamp":"2026-10-29T00:02:01Z","message":{"role":"assistant","content":[{"type":"text","text":"建议覆盖冷启、热续与 --resume 三条路径。"}]}}`)

	s3.noteBusy(time.Now())
	time.Sleep(5 * time.Millisecond)
	idleAt3 := time.Now()
	s3.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: sessionID, TranscriptPath: transcript, At: idleAt3})
	s3.noteIdle(idleAt3)
	time.Sleep(discIdleInterruptGrace + 10*time.Millisecond)
	d.checkDiscWorkerIdle(s3, 0, idleAt3)

	msgs3, _ := d.store.DiscMessages(disc.Key, 0, 20)
	var lastReply string
	for _, msg := range msgs3 {
		if msg.Kind == store.DiscReply {
			lastReply = msg.Body
		}
	}
	if lastReply != "建议覆盖冷启、热续与 --resume 三条路径。" {
		t.Fatalf("round 3 reply = %q", lastReply)
	}

	// --- 第 4 步：跨项目切换工作区后清空 NativeSessionID，不把旧目录会话带入新目录 ---
	if _, err := d.botChatWorkspace(context.Background(), mustJSON(map[string]any{
		"discussion":  disc.Key,
		"workspaceId": w2.ID,
	})); err != nil {
		t.Fatalf("botChatWorkspace: %v", err)
	}
	mSwitched, err := d.store.Member(member.ID)
	if err != nil {
		t.Fatalf("Member after workspace switch: %v", err)
	}
	if mSwitched.NativeSessionID != "" || mSwitched.WorkspaceID != w2.ID {
		t.Fatalf("expected NativeSessionID cleared on workspace switch, got %+v", mSwitched)
	}
}

func TestNativeBotInterruptDoesNotAutoComplete(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	discIdleInterruptGrace = 20 * time.Millisecond
	defer func() { discIdleInterruptGrace = oldGrace }()

	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	bot, err := d.store.SaveBot(store.Bot{
		Name: "Reviewer", Agent: "claude", DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	transcript := filepath.Join(t.TempDir(), "intr-sid.jsonl")
	_ = os.WriteFile(transcript, []byte(`{"type":"assistant","uuid":"a1","timestamp":"2026-10-29T00:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"半截回复"}]}}`+"\n"), 0o600)

	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "intr-sid", TranscriptPath: transcript, At: time.Now()})
		return s, nil
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "审查一下 diff",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, _ := d.store.Member(member.ID)
	s := d.liveSession(m.Worker)
	// 模拟用户按 Esc 显式中断并度过静默宽限期
	time.Sleep(5 * time.Millisecond)
	intrAt := time.Now()
	s.noteInterrupt(intrAt)
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Interrupt", SessionID: "intr-sid", TranscriptPath: transcript, At: intrAt})
	s.noteIdle(intrAt)
	time.Sleep(discIdleInterruptGrace + 10*time.Millisecond)
	d.checkDiscWorkerIdle(s, 0, intrAt)

	// 应记为 interrupted，不得误发成完成回复
	msgs, _ := d.store.DiscMessages(disc.Key, 0, 20)
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			t.Fatalf("interrupted native round must not auto-post DiscReply, got %q", msg.Body)
		}
	}
	rawShow, err := d.discShow(context.Background(), mustJSON(map[string]any{"discussion": disc.Key}))
	if err != nil {
		t.Fatal(err)
	}
	view := rawShow.(discView)
	if len(view.Executions) != 1 || view.Executions[0].State != store.ExecInterrupted {
		b, _ := json.Marshal(view.Executions)
		t.Fatalf("expected ExecInterrupted, got %s", string(b))
	}
}

// Antigravity 原生机器人冷启动期间发出的初始化 OSC working -> idle 抖动绝不能提前误判为 worker stopped without reporting；
// 待真正 PreInvocation 触发并完成回复后，应自动定稿。
func TestNativeBotAntigravityColdStartOSCNotInterrupted(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	discIdleInterruptGrace = 20 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	t.Cleanup(func() {
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
	})

	const sid = "44444444-4444-4444-4444-444444444444"
	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	bot, err := d.store.SaveBot(store.Bot{
		Name: "荷光者", Agent: "antigravity", DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	transcript := filepath.Join(t.TempDir(), "agy-cold.jsonl")
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		return startFakeAntigravityWithLock(t, d, w, sid), nil
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "检查一下什么原因",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, err := d.store.Member(member.ID)
	if err != nil || m.Worker == "" {
		t.Fatalf("member worker not bound: %+v err=%v", m, err)
	}
	s := d.liveSession(m.Worker)
	if s == nil {
		t.Fatal("missing live worker session")
	}

	// 模拟冷启动初始化期的 OSC working -> idle 抖动，并度过宽限期与兜底巡检：绝不能误杀。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "idle", App: "antigravity"})
	time.Sleep(discIdleInterruptGrace + 20*time.Millisecond)
	d.sweepIdleRunningExecutions()

	active, _ := d.store.ActiveExecutions()
	if len(active) != 1 || active[0].State != store.ExecRunning {
		t.Fatalf("cold-start OSC jitter wrongly ended execution: active=%+v", active)
	}

	// 随后真正触发 PreInvocation、写出回复并正常结束，应自动定稿为 ExecDone。
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "antigravity", "event": "PreInvocation",
		"payload": map[string]any{"conversationId": sid},
	})
	s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
		cur.SessionID = sid
		cur.TranscriptPath = transcript
		return cur, true
	})
	if err := os.WriteFile(transcript, []byte(
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T04:08:44Z","content":"检查一下什么原因"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T04:08:50Z","content":"已定位到根因：lark-cli 不在 PATH 中。"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "antigravity"})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()

	msgs, _ := d.store.DiscMessages(disc.Key, 0, 20)
	var gotReply string
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			gotReply = msg.Body
		}
	}
	if gotReply != "已定位到根因：lark-cli 不在 PATH 中。" {
		t.Fatalf("cold-start round reply = %q", gotReply)
	}
}

// Antigravity 原生机器人冷启动加载认证期间发出的 OSC blocked ("Sign in required") -> idle 抖动
// 绝不能污染 lastBusyAt 或在 2s 宽限后误判为 worker stopped without reporting；
// 待真正 PreInvocation 触发并写出回复后，应自动定稿。
func TestNativeBotAntigravityColdStartBlockedOSCNotInterrupted(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	discIdleInterruptGrace = 20 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	t.Cleanup(func() {
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
	})

	const sid = "44444444-4444-4444-4444-444444444445"
	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	bot, err := d.store.SaveBot(store.Bot{
		Name: "荷光者", Agent: "antigravity", DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	transcript := filepath.Join(t.TempDir(), "agy-cold-blocked.jsonl")
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		return startFakeAntigravityWithLock(t, d, w, sid), nil
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "审查 2 个提交",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, err := d.store.Member(member.ID)
	if err != nil || m.Worker == "" {
		t.Fatalf("member worker not bound: %+v err=%v", m, err)
	}
	s := d.liveSession(m.Worker)
	if s == nil {
		t.Fatal("missing live worker session")
	}

	// 模拟真实 agy 冷启动认证闪态：blocked ("Sign in required") -> idle，并度过宽限期与兜底巡检。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Sign in required"})
	if got := s.Agent().Status; got != agent.StatusWaiting {
		t.Fatalf("startup blocked status = %q, want waiting", got)
	}
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "idle", App: "antigravity"})
	time.Sleep(discIdleInterruptGrace + 25*time.Millisecond)
	d.sweepIdleRunningExecutions()

	active, _ := d.store.ActiveExecutions()
	if len(active) != 1 || active[0].State != store.ExecRunning {
		t.Fatalf("cold-start blocked -> idle wrongly ended execution: active=%+v", active)
	}

	// 随后真正触发 PreInvocation、写出回复并正常结束，应自动定稿为 ExecDone。
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "antigravity", "event": "PreInvocation",
		"payload": map[string]any{"conversationId": sid},
	})
	s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
		cur.SessionID = sid
		cur.TranscriptPath = transcript
		return cur, true
	})
	if err := os.WriteFile(transcript, []byte(
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T11:35:54Z","content":"审查 2 个提交"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T11:36:10Z","content":"两笔提交均已核验通过。"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "antigravity"})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()

	msgs, _ := d.store.DiscMessages(disc.Key, 0, 20)
	var gotReply string
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			gotReply = msg.Body
		}
	}
	if gotReply != "两笔提交均已核验通过。" {
		t.Fatalf("cold-start blocked round reply = %q", gotReply)
	}
}

// 原生机器人主线程已正常停下且无子 agent、仅遗留普通后台命令（BackgroundWait=true）时：
// 尚未写出正文前不得误判中断；写出本轮最终正文后应直接定稿，避免界面永久卡在「进行中」。
func TestNativeBotBackgroundWaitCompletesWithReply(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	discIdleInterruptGrace = 20 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	t.Cleanup(func() {
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
	})

	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	bot, err := d.store.SaveBot(store.Bot{
		Name: "荷光者", Agent: "antigravity", DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	const sid = "bgwait-native-sid"
	transcript := filepath.Join(t.TempDir(), "bgwait-agy.jsonl")
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: bot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{
			Status:         agent.StatusWorking,
			SessionID:      sid,
			TranscriptPath: transcript,
			At:             time.Now(),
		})
		return s, nil
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "这个问题也一起看下",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, _ := d.store.Member(member.ID)
	s := d.liveSession(m.Worker)
	if s == nil {
		t.Fatal("missing live worker session")
	}

	// 1. 尚无最终正文但进入 BackgroundWait=true：度过宽限期后绝不误杀为 interrupted。
	s.noteBusy(time.Now())
	time.Sleep(5 * time.Millisecond)
	d.setAgent(s, host.AgentState{
		Status:         agent.StatusIdle,
		Event:          "Stop",
		SessionID:      sid,
		TranscriptPath: transcript,
		BackgroundWait: true,
		At:             time.Now(),
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	if active, _ := d.store.ActiveExecutions(); len(active) != 1 || active[0].State != store.ExecRunning {
		t.Fatalf("empty BackgroundWait wrongly terminated: active=%+v", active)
	}

	// 2. 主线程写出本轮完整正文并再次以 BackgroundWait=true 停下：应自动定稿为 ExecDone。
	if err := os.WriteFile(transcript, []byte(
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T04:14:23Z","content":"这个问题也一起看下"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T04:19:02Z","content":"已定位到冷启动误杀 Bug。"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	s.noteBusy(time.Now())
	time.Sleep(5 * time.Millisecond)
	d.setAgent(s, host.AgentState{
		Status:         agent.StatusIdle,
		Event:          "Stop",
		SessionID:      sid,
		TranscriptPath: transcript,
		BackgroundWait: true,
		At:             time.Now(),
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()

	msgs, _ := d.store.DiscMessages(disc.Key, 0, 20)
	var gotReply string
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			gotReply = msg.Body
		}
	}
	if gotReply != "已定位到冷启动误杀 Bug。" {
		t.Fatalf("BackgroundWait native round did not auto-complete: reply=%q", gotReply)
	}
	if active, _ := d.store.ActiveExecutions(); len(active) != 0 {
		t.Fatalf("expected no active executions after auto-complete, got %+v", active)
	}
}

// 回归验证：
//  1. Antigravity 冷启动期发出的 OSC working 仍被忽略且不污染 oscStatus，而在 daemon 经 deliver 注入输入（markOSCTurnBegun）后，
//     即使没有人手键盘 LastInput，紧随其后的 OSC working 也能正常进入 working 并记 lastBusyAt；
//  2. 若某轮因异常丢失了 working / Stop 边沿信号，但本轮原生 transcript 已落盘最终回复且终端已回到空输入提示符并静默满宽限期，
//     巡检兜底应直接定稿为 ExecDone，且在回复尚未落盘时绝不误判中断。
func TestNativeBotAntigravityDeliveredWorkingAndTranscriptFallback(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	discIdleInterruptGrace = 20 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	t.Cleanup(func() {
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
	})

	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	bot, err := d.store.SaveBot(store.Bot{
		Name: "Architect", Agent: "antigravity", DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	const sid = "a7c56a48-c1db-4b5e-91a8-3720a40a6910"
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s := startFakeAntigravityWithLock(t, d, w, sid)
		s.SetAgent(host.AgentState{
			Status:         agent.StatusIdle,
			Event:          eventOSCStopped,
			SessionID:      sid,
			TranscriptPath: transcript,
			At:             time.Now(),
		})
		return s, nil
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "帮我看下今天天气",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, _ := d.store.Member(member.ID)
	s := d.liveSession(m.Worker)
	if s == nil {
		t.Fatal("missing live worker session")
	}
	emitToScreen(t, s, "────────────────────────────────────────\n> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)\n────────────────────────────────────────\n")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !s.LastOutput().IsZero() && len(s.Screen()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// 场景 A：冷启动未 markOSCTurnBegun 前的 OSC working 被忽略且不污染 oscStatus；
	// 且在首帧 OSC 尚未到达前（s.osc == ""）先 markOSCTurnBegun，首帧 OSC working 不得被 setOSCLocked 覆盖清零。
	d.onProgramStatus(s.ID, host.ProgramStatus{App: "antigravity", State: "working"})
	if got := s.Agent().Status; got != agent.StatusIdle {
		t.Fatalf("cold-start OSC working before deliver should be ignored, got %q", got)
	}
	if !s.lastBusy().IsZero() {
		t.Fatalf("cold-start OSC working polluted lastBusyAt: %v", s.lastBusy())
	}
	// 模拟首次 OSC 尚未建立（s.osc == ""）时 deliver 预先 markOSCTurnBegun
	s.mu.Lock()
	s.osc, s.oscStatus, s.oscMsg, s.oscTurn = "", "", "", false
	s.mu.Unlock()
	s.markOSCTurnBegun()
	d.onProgramStatus(s.ID, host.ProgramStatus{App: "antigravity", State: "working"})
	if got := s.Agent().Status; got != agent.StatusWorking {
		t.Fatalf("first OSC working after markOSCTurnBegun was swallowed, got %q", got)
	}
	if s.lastBusy().IsZero() {
		t.Fatal("expected lastBusyAt recorded after delivered turn entered working")
	}

	// 场景 B：模拟漏收 working/Stop 边沿信号（回到初始 osc-stop idle 且无 lastBusyAt），
	// 仅在 transcript 落盘本轮回复且终端回到提示符静默满宽限期后才自动定稿，无回复时不误杀。
	s.mu.Lock()
	s.lastBusyAt = time.Time{}
	s.oscTurn = false
	s.mu.Unlock()
	s.SetAgent(host.AgentState{
		Status:         agent.StatusIdle,
		Event:          eventOSCStopped,
		SessionID:      sid,
		TranscriptPath: transcript,
		At:             time.Now().Add(-time.Second),
	})
	// 消费掉未读 inbox（模拟本轮消息已送进终端）
	_, _ = d.takeNudge(s.ID)
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	if active, _ := d.store.ActiveExecutions(); len(active) != 1 || active[0].State != store.ExecRunning {
		t.Fatalf("without transcript reply, idle worker should stay running instead of interrupting: active=%+v", active)
	}

	// 写入本轮完整回复后再次巡检：应直接定稿为 ExecDone
	if err := os.WriteFile(transcript, []byte(
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T07:45:15Z","content":"帮我看下今天天气"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T07:45:32Z","content":"请问你在哪个城市？告诉我城市名称后我立刻帮你查今天的天气。"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	d.sweepIdleRunningExecutions()

	msgs, _ := d.store.DiscMessages(disc.Key, 0, 20)
	var gotReply string
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			gotReply = msg.Body
		}
	}
	if gotReply != "请问你在哪个城市？告诉我城市名称后我立刻帮你查今天的天气。" {
		t.Fatalf("transcript fallback did not complete round: reply=%q", gotReply)
	}
	if active, _ := d.store.ActiveExecutions(); len(active) != 0 {
		t.Fatalf("expected no active executions after transcript fallback, got %+v", active)
	}
}

// Grok 2.x 通过 --plugin-dir 上报 hooks 后：
// 1. Stop 携带 transcript_path（指向落盘的 agent-transcripts jsonl）时能正常提取并持久化 NativeTranscriptPath；
// 2. 续轮时即便 jsonl 导出超时或被压缩变小导致 ReadRoundReply 返回空，仍可用本轮 Stop 的未截断 last_assistant_message 定稿；
// 3. shutdown Stop 与上一轮缓存的 last_assistant_message 绝不串扰下一轮（真正无回复停止时仍按 interrupted 结算）。
func TestNativeBotGrokStopHookAndFallback(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	discIdleInterruptGrace = 20 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	t.Cleanup(func() {
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
	})

	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	bot, err := d.store.SaveBot(store.Bot{
		Name: "AI 万宝箱", Agent: "grok", DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	const sid = "11111111-2222-3333-4444-555555555555"
	trDir := filepath.Join(t.TempDir(), "projects", "work", "agent-transcripts", sid)
	if err := os.MkdirAll(trDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(trDir, sid+".jsonl")

	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: bot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{
			Status:    agent.StatusStarting,
			SessionID: sid,
			At:        time.Now(),
		})
		return s, nil
	}

	// 第 1 轮：冷启动后通过 Stop hook 携带 transcript_path 落盘并完成定稿
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "你好",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	m, err := d.store.Member(member.ID)
	if err != nil || m.Worker == "" {
		t.Fatalf("member worker not bound: %+v err=%v", m, err)
	}
	s := d.liveSession(m.Worker)
	if s == nil {
		t.Fatal("missing live worker session")
	}

	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": sid},
	})
	if err := os.WriteFile(transcript, []byte(
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n你好\n</user_query>"}]}}`+"\n"+
			`{"role":"assistant","message":{"content":[{"type":"text","text":"你好！第一轮从 transcript 正常读出。"}]}}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{
			"session_id":             sid,
			"transcript_path":        transcript,
			"last_assistant_message": "你好！第一轮从 transcript 正常读出。",
		},
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()

	msgs, _ := d.store.DiscMessages(disc.Key, 0, 20)
	var replies []string
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			replies = append(replies, msg.Body)
		}
	}
	if len(replies) != 1 || replies[0] != "你好！第一轮从 transcript 正常读出。" {
		t.Fatalf("round 1 replies = %#v", replies)
	}
	freshMember, err := d.store.Member(member.ID)
	if err != nil || freshMember.NativeTranscriptPath != transcript {
		t.Fatalf("NativeTranscriptPath = %q, want %q (err=%v)", freshMember.NativeTranscriptPath, transcript, err)
	}

	// 第 2 轮：续轮时 transcript 文件未增长（模拟导出超时或压缩变小），应自动回退到本轮未截断的 Stop last_assistant_message
	longReply := "刚回过啦，没有罢工：" + strings.Repeat("详细排查结论。", 60)
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "你为什么罢工了",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": sid},
	})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{
			"session_id":             sid,
			"transcript_path":        transcript,
			"last_assistant_message": longReply,
		},
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	// 显式触发同步反向扫描，验证本轮 Stop hook 已被裁剪，绝不产生重复回复。
	d.syncNativeBotSessions()

	msgs, _ = d.store.DiscMessages(disc.Key, 0, 20)
	replies = nil
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			replies = append(replies, msg.Body)
		}
	}
	if len(replies) != 2 || replies[1] != longReply {
		t.Fatalf("round 2 replies = %#v, want untruncated stop fallback len=%d", replies, len(longReply))
	}

	// 第 3 轮：开始后若未产生任何新回复、只收到无正文的 Stop（或 shutdown Stop），不得复用第 2 轮的 lastStopReply
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "第三轮空停测试",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": sid},
	})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{"session_id": sid, "reason": "shutdown", "last_assistant_message": "不应泄露"},
	})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{"session_id": sid, "reason": "channel_closed", "last_assistant_message": "不应泄露2"},
	})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{"session_id": sid},
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()

	xs, _ := d.store.Executions(disc.Key)
	if len(xs) < 3 {
		t.Fatalf("expected 3 executions, got %d", len(xs))
	}
	lastExec := xs[len(xs)-1]
	if lastExec.State != store.ExecInterrupted || lastExec.Reason != "worker stopped without reporting" {
		t.Fatalf("round 3 exec = %+v, want interrupted (worker stopped without reporting)", lastExec)
	}

	// 第 4 轮：模拟续轮含工具调用——PostToolUse 先导出了带前导语+tool_use+tool_result 的中间 .jsonl，
	// 终态导出滞后但 Stop 带回了完整 last_assistant_message；不得把前导语当最终回复，应采用 Stop 完整回复。
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "第四轮工具调用测试",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": sid},
	})
	if err := os.WriteFile(transcript, []byte(
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n你好\n</user_query>"}]}}`+"\n"+
			`{"role":"assistant","message":{"content":[{"type":"text","text":"你好！第一轮从 transcript 正常读出。"}]}}`+"\n"+
			`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n第四轮工具调用测试\n</user_query>"}]}}`+"\n"+
			`{"role":"assistant","message":{"content":[{"type":"text","text":"我先查看一下相关文件："},{"type":"tool_use","id":"tu-1","name":"Read","input":{"path":"a.go"}}]}}`+"\n"+
			`{"role":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu-1","content":"package main"}]}}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	const finalToolReply = "已检查完 a.go，根因在状态机分支，结论如下。"
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{
			"session_id":             sid,
			"transcript_path":        transcript,
			"last_assistant_message": finalToolReply,
		},
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	// 显式触发同步反向扫描，验证本轮 Stop hook 已被裁剪，绝不产生重复回复。
	d.syncNativeBotSessions()

	msgs, _ = d.store.DiscMessages(disc.Key, 0, 20)
	replies = nil
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			replies = append(replies, msg.Body)
		}
	}
	if len(replies) != 3 || replies[2] != finalToolReply {
		t.Fatalf("round 4 replies = %#v, want %q (must not short-circuit on PostToolUse preamble)", replies, finalToolReply)
	}

	// 第 5 轮：Grok Thinking 模型导出 .jsonl 时会把英文 reasoning 拍平塞进 type="text"（含工具中间步和终态后缀），
	// 而 Stop hook 的 last_assistant_message 仅含纯中文终态回复；未截断时必须优先采用 Stop 正文，不漏出英文思考。
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "甲乙丙三人赛跑排名？",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": sid},
	})
	if err := os.WriteFile(transcript, []byte(
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n甲乙丙三人赛跑排名？\n</user_query>"}]}}`+"\n"+
			`{"role":"assistant","message":{"content":[{"type":"text","text":"I'm checking the constraints first."},{"type":"tool_use","id":"tu-2","name":"Read","input":{"path":"notes.txt"}}]}}`+"\n"+
			`{"role":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu-2","content":"ok"}]}}`+"\n"+
			`{"role":"assistant","message":{"content":[{"type":"text","text":"乙第一，丙第二，甲第三。\n\nI'm checking the candidate orders against the constraints..."}]}}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	const cleanThinkingReply = "乙第一，丙第二，甲第三。"
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{
			"session_id":             sid,
			"transcript_path":        transcript,
			"reason":                 "end_turn",
			"last_assistant_message": cleanThinkingReply,
		},
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	// 显式触发同步反向扫描，验证本轮 Stop hook 已被裁剪，绝不产生重复回复。
	d.syncNativeBotSessions()

	msgs, _ = d.store.DiscMessages(disc.Key, 0, 20)
	replies = nil
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			replies = append(replies, msg.Body)
		}
	}
	if len(replies) != 4 || replies[3] != cleanThinkingReply {
		t.Fatalf("round 5 replies = %#v, want clean Stop reply %q without English reasoning", replies, cleanThinkingReply)
	}

	// 第 6 轮：当 Stop hook 标记 last_assistant_message_truncated=true（超过 32KB 载荷上限）时，
	// 不得直接截断短路，应回退读 .jsonl 提取完整正文。
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "输出完整长报告",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": sid},
	})
	const fullLongTranscriptReply = "完整长报告第一段……以及超过32KB后的最终结论段。"
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n输出完整长报告\n</user_query>"}]}}` + "\n" +
			`{"role":"assistant","message":{"content":[{"type":"text","text":"` + fullLongTranscriptReply + `"}]}}` + "\n",
	)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{
			"session_id":                       sid,
			"transcript_path":                  transcript,
			"reason":                           "end_turn",
			"last_assistant_message":           "完整长报告第一段……",
			"last_assistant_message_truncated": true,
		},
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	// 显式触发同步反向扫描，验证本轮 Stop hook 已被裁剪，绝不产生重复回复。
	d.syncNativeBotSessions()

	msgs, _ = d.store.DiscMessages(disc.Key, 0, 20)
	replies = nil
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			replies = append(replies, msg.Body)
		}
	}
	if len(replies) != 5 || replies[4] != fullLongTranscriptReply {
		t.Fatalf("round 6 replies = %#v, want full transcript reply %q when Stop payload is truncated", replies, fullLongTranscriptReply)
	}

	// 验证 SessionEnd 后迟到的 Stop(reason="channel_closed") 不会假复活已退出终端
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "SessionEnd",
		"payload": map[string]any{"session_id": sid, "reason": "channel_closed"},
	})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "grok", "event": "Stop",
		"payload": map[string]any{"session_id": sid, "reason": "channel_closed", "last_assistant_message": "残留"},
	})
	if got := s.agentName(); got != "" {
		t.Fatalf("terminal resurrected after SessionEnd + channel_closed Stop: agent=%q", got)
	}
}

// 存量升级前的 Grok 2.x 原生机器人会话（有 NativeSessionID 但无有效 NativeTranscriptPath）
// 不得走 --resume（Grok session/load 会忽略 --plugin-dir），必须回退冷启动绑定 hooks。
func TestCanResumeNativeSessionGrokRequiresTranscript(t *testing.T) {
	dir := t.TempDir()
	w := store.Workspace{Path: dir}
	base := store.Member{
		Agent:           "grok",
		NativeAgent:     "grok",
		NativeSessionID: "11111111-2222-3333-4444-555555555555",
		NativeCWD:       dir,
	}
	if canResumeNativeSession(base, w) {
		t.Fatal("grok member without NativeTranscriptPath must not resume")
	}
	missing := base
	missing.NativeTranscriptPath = filepath.Join(dir, "missing.jsonl")
	if canResumeNativeSession(missing, w) {
		t.Fatal("grok member with nonexistent NativeTranscriptPath must not resume")
	}
	validPath := filepath.Join(dir, "ok.jsonl")
	if err := os.WriteFile(validPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := base
	valid.NativeTranscriptPath = validPath
	if !canResumeNativeSession(valid, w) {
		t.Fatal("grok member with existing NativeTranscriptPath should resume")
	}
	// 非 grok（如 claude）不受该限制
	claude := base
	claude.Agent = "claude"
	claude.NativeAgent = "claude"
	if !canResumeNativeSession(claude, w) {
		t.Fatal("claude member with NativeSessionID should resume even without NativeTranscriptPath")
	}
}

// 复现 12-21 2447 事故：Antigravity 长命令切入后台（Tool is running as a background task）后，
// 模型输出过渡播报并进入 BackgroundWait=true 等待后台唤醒时，绝不能把过渡播报提前定稿；
// 待后台结束且模型输出终态报告（BackgroundWait=false）后再定稿，且正文不含之前的过渡播报。
func TestNativeBotPendingBackgroundTaskDelaysCompletion(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	discIdleInterruptGrace = 20 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	t.Cleanup(func() {
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
	})

	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	bot, err := d.store.SaveBot(store.Bot{
		Name: "猎荒者BG", Agent: "antigravity", DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	const sid = "bg-task-native-sid"
	transcript := filepath.Join(t.TempDir(), "bg-task-agy.jsonl")
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: bot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{
			Status:         agent.StatusWorking,
			SessionID:      sid,
			TranscriptPath: transcript,
			At:             time.Now(),
		})
		return s, nil
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "查一下流水不一致",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, _ := d.store.Member(member.ID)
	s := d.liveSession(m.Worker)
	if s == nil {
		t.Fatal("missing live worker session")
	}

	// 1. 工具转入后台，模型发出过渡语并处于 BackgroundWait=true：必须保持 ExecRunning，绝不提前结单
	step1 := `{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-21T12:50:00Z","content":"查一下流水不一致"}` + "\n" +
		`{"step_index":1,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T12:54:17Z","content":"Created At: 2026-12-21T20:54:17+08:00\nTool is running as a background task with task id: bg-task-native-sid/task-2508"}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T12:54:36Z","content":"正在拉取上周 6 个房间的服务端日志核实原因。"}` + "\n"
	if err := os.WriteFile(transcript, []byte(step1), 0o600); err != nil {
		t.Fatal(err)
	}
	s.noteBusy(time.Now())
	time.Sleep(5 * time.Millisecond)
	d.setAgent(s, host.AgentState{
		Status:         agent.StatusIdle,
		Event:          "Stop",
		SessionID:      sid,
		TranscriptPath: transcript,
		BackgroundWait: true,
		At:             time.Now(),
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	if active, _ := d.store.ActiveExecutions(); len(active) != 1 || active[0].State != store.ExecRunning {
		t.Fatalf("pending background task progress reply must not auto-complete early: active=%+v", active)
	}

	// 2. 后台任务完成以真实 Antigravity SYSTEM_MESSAGE(source=SYSTEM) 落盘，
	// 即使本轮因其他守护/定时器导致 BackgroundWait 仍为 true，完成后也应自动定稿且剥离唤醒前过渡语（H3 回归）
	step2 := step1 +
		`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-21T12:56:00Z","content":"<SYSTEM_MESSAGE>\n[Message] sender=bg-task-native-sid/task-2508 content=Task id \"bg-task-native-sid/task-2508\" finished with result:\nCommand exited with code 0.\nlog result"}` + "\n" +
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T12:56:10Z","content":"**原因定位**：报表口径差异（非丢数据）。"}` + "\n"
	if err := os.WriteFile(transcript, []byte(step2), 0o600); err != nil {
		t.Fatal(err)
	}
	s.noteBusy(time.Now())
	time.Sleep(5 * time.Millisecond)
	d.setAgent(s, host.AgentState{
		Status:         agent.StatusIdle,
		Event:          "Stop",
		SessionID:      sid,
		TranscriptPath: transcript,
		BackgroundWait: true,
		At:             time.Now(),
	})
	time.Sleep(discIdleInterruptGrace + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()

	msgs, _ := d.store.DiscMessages(disc.Key, 0, 20)
	var gotReply string
	for _, msg := range msgs {
		if msg.Kind == store.DiscReply {
			gotReply = msg.Body
		}
	}
	if gotReply != "**原因定位**：报表口径差异（非丢数据）。" {
		t.Fatalf("final reply = %q, want clean terminal reply without progress prefix", gotReply)
	}
}

func TestSweepStuckRunningExecutionTimeoutAndApprovalExemption(t *testing.T) {
	oldTimeout := discStuckExecTimeout
	discStuckExecTimeout = 50 * time.Millisecond
	t.Cleanup(func() { discStuckExecTimeout = oldTimeout })

	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	bot, err := d.store.SaveBot(store.Bot{
		Name: "超时测试Bot", Agent: "antigravity", DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: bot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
		return s, nil
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "模拟卡死",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, _ := d.store.Member(member.ID)
	s := d.liveSession(m.Worker)
	if s == nil {
		t.Fatal("missing live worker session")
	}

	// 1. 审批挂起期间绝不因超时误杀
	d.perms.SetDiscussionWatcher(d.isDiscussionWorkerTerminal, func() {})
	holdDone := make(chan struct{})
	holdCtx, holdCancel := context.WithCancel(context.Background())
	holdPayload := mustJSON(map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "git push origin main"}},
	})
	go func() {
		defer close(holdDone)
		_ = d.perms.Hold(holdCtx, s.ID, "antigravity", holdPayload, nil, nil)
	}()
	deadline := time.Now().Add(time.Second)
	for !d.perms.HasPending(s.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(discStuckExecTimeout + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	if active, _ := d.store.ActiveExecutions(); len(active) != 1 || active[0].State != store.ExecRunning {
		holdCancel()
		<-holdDone
		t.Fatalf("execution waiting on permission approval must not time out: active=%+v", active)
	}
	holdCancel()
	<-holdDone

	// 2. 审批解除且超过无进展超时阈值后，自动熔断为 interrupted 释放队列
	time.Sleep(discStuckExecTimeout + 30*time.Millisecond)
	d.sweepIdleRunningExecutions()
	if active, _ := d.store.ActiveExecutions(); len(active) != 0 {
		t.Fatalf("stuck execution should be interrupted and cleared, active=%+v", active)
	}
	exes, _ := d.store.Executions(disc.Key)
	if len(exes) == 0 || exes[len(exes)-1].State != store.ExecInterrupted || exes[len(exes)-1].Reason != "execution timed out without progress" {
		t.Fatalf("unexpected final execution state: %+v", exes)
	}
}
