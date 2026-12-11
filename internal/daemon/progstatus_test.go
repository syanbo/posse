package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/store"
)

func oscTerminal(t *testing.T, name string) (*Daemon, *session, func(event string, payload map[string]any)) {
	t.Helper()
	d, ws := newTestDaemon(t)
	s, err := d.startTerminal(ws, []string{"/bin/cat"}, name, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook := func(event string, payload map[string]any) {
		t.Helper()
		payload["session_id"] = "sid"
		raw, _ := json.Marshal(map[string]any{"terminalId": s.ID, "agent": name, "event": event, "payload": payload})
		if _, err := d.hookEvent(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
	}
	return d, s, hook
}

func wantStatus(t *testing.T, s *session, status string) host.AgentState {
	t.Helper()
	st := s.Agent()
	if st.Status != status {
		t.Fatalf("status %q, want %q (%+v)", st.Status, status, st)
	}
	return st
}

func TestAntigravityOSCStatus(t *testing.T) {
	d, s, _ := oscTerminal(t, "antigravity")
	// 冷启动初始化期（未见 PreInvocation 也无用户输入）的 working -> idle 抖动不得算作有效回合。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	if st := s.Agent(); st.Status == agent.StatusWorking {
		t.Fatalf("startup OSC working should be ignored before turn begins: %+v", st)
	}
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "idle", App: "antigravity"})
	if s.isUnread() {
		t.Fatal("startup OSC working -> idle left terminal unread")
	}

	// 用户键入后开启一轮，后续 working / blocked / done 正常流转。
	time.Sleep(time.Millisecond)
	if err := s.Send([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ state, want, msg string }{
		{"working", agent.StatusWorking, ""},
		{"blocked", agent.StatusWaiting, "Choose a workspace"},
		{"working", agent.StatusWorking, ""},
		{"done", agent.StatusIdle, "Done"},
	} {
		d.onProgramStatus(s.ID, host.ProgramStatus{State: tc.state, App: "antigravity", Msg: tc.msg})
		st := wantStatus(t, s, tc.want)
		if tc.state == "blocked" && st.Message != tc.msg {
			t.Fatalf("unexpected state: %+v", st)
		}
	}
}

// 报过 7501 之后工作中、空闲以它为准：Esc 中断没有 hook 也回到空闲，之后晚到的 hook 改不了状态；
// 会话 ID、Stop 带的最后一条回复照旧来自 hook。事件顺序照 Claude Code 2.1.318 实测。
func TestOSCStatusOverridesHooks(t *testing.T) {
	d, s, hook := oscTerminal(t, "claude")
	osc := func(state string) { d.onProgramStatus(s.ID, host.ProgramStatus{State: state, App: "claude-code"}) }

	hook("UserPromptSubmit", map[string]any{})
	osc("working")
	osc("idle") // 按 Esc 中断：Claude 不发 hook
	wantStatus(t, s, agent.StatusIdle)
	hook("PostToolUse", map[string]any{"tool_name": "Bash"})
	wantStatus(t, s, agent.StatusIdle)

	osc("working")
	hook("Stop", map[string]any{"last_assistant_message": "all done"})
	wantStatus(t, s, agent.StatusWorking)
	osc("done")
	if st := wantStatus(t, s, agent.StatusIdle); st.Message != "all done" || st.SessionID != "sid" {
		t.Fatalf("lost hook fields %+v", st)
	}
	if !s.isUnread() {
		t.Fatal("finished turn not unread")
	}
}

// hook 记下的等待（带审批卡）不被同一状态下的工作中说明冲掉，7501 的 blocked 也留着卡；离开等待才清。
func TestOSCKeepsHookWaiting(t *testing.T) {
	d, s, hook := oscTerminal(t, "claude")
	osc := func(state, msg string) {
		d.onProgramStatus(s.ID, host.ProgramStatus{State: state, App: "claude-code", Msg: msg})
	}
	hook("UserPromptSubmit", map[string]any{})
	osc("working", "")
	hook("PermissionRequest", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "rm -rf build"}})
	st := wantStatus(t, s, agent.StatusWaiting)
	if st.Prompt == "" {
		t.Fatalf("no approval card %+v", st)
	}
	osc("working", "Removing build") // 挂着等手机时还在报工作中
	wantStatus(t, s, agent.StatusWaiting)
	osc("blocked", "permission")
	if st := wantStatus(t, s, agent.StatusWaiting); st.Prompt == "" {
		t.Fatalf("blocked dropped the card %+v", st)
	}
	osc("working", "")
	if st := wantStatus(t, s, agent.StatusWorking); st.Prompt != "" || st.Message != "" {
		t.Fatalf("card left %+v", st)
	}
	// 在等待时按 Esc：回到空闲，不带着等待的说明
	hook("Notification", map[string]any{"notification_type": "permission_prompt", "message": "Claude needs your permission"})
	osc("blocked", "")
	osc("idle", "")
	if st := wantStatus(t, s, agent.StatusIdle); st.Message != "" {
		t.Fatalf("kept waiting message %+v", st)
	}
}

// 7501 先报等待时用它的说明；别的程序报的、clear 之后都回到 hooks 和标题。
func TestOSCOtherAppsAndClear(t *testing.T) {
	d, s, hook := oscTerminal(t, "claude")
	hook("UserPromptSubmit", map[string]any{})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "claude-code", Msg: "red or blue?"})
	if st := wantStatus(t, s, agent.StatusWaiting); st.Message != "red or blue?" {
		t.Fatalf("message %+v", st)
	}
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "brew"})
	wantStatus(t, s, agent.StatusWaiting)

	d.onProgramStatus(s.ID, host.ProgramStatus{State: "idle", App: "claude-code"})
	// 报过 7501 不再看标题：Claude 这时不往标题里写状态，✳ 不算空闲信号
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "claude-code"})
	d.onTitle(s.ID, "✳ Claude Code")
	wantStatus(t, s, agent.StatusWorking)

	d.onProgramStatus(s.ID, host.ProgramStatus{State: "clear", App: "claude-code"})
	hook("Stop", map[string]any{})
	wantStatus(t, s, agent.StatusIdle)
}

// 后台子 agent 还在跑时 7501 报空闲：仍算工作中，但主线程已停下，可以往终端里打提醒。
func TestOSCIdleWithSubagents(t *testing.T) {
	d, s, hook := oscTerminal(t, "claude")
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "claude-code"})
	hook("Stop", map[string]any{"background_tasks": []map[string]any{{"id": "a1", "type": "subagent", "status": "running"}}})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "claude-code"})
	if st := wantStatus(t, s, agent.StatusWorking); !agent.Parked(st) {
		t.Fatalf("not parked %+v", st)
	}
}

// Codex 启动时先报两秒工作中：带 hooks 时一轮从 hook 或键入开始，这段不算，刚开的终端不成未读。
func TestOSCIgnoresStartupWork(t *testing.T) {
	d, s, hook := oscTerminal(t, "codex")
	osc := func(state string) { d.onProgramStatus(s.ID, host.ProgramStatus{State: state, App: "codex"}) }
	before := s.Agent().Status
	osc("idle")
	osc("working")
	if st := s.Agent(); st.Status == agent.StatusWorking {
		t.Fatalf("startup counted as work %+v (was %q)", st, before)
	}
	osc("idle")
	if s.isUnread() {
		t.Fatal("startup left the terminal unread")
	}
	osc("working") // 实测 Codex 0.166.0：键入提交后 7501 比 UserPromptSubmit 先到
	hook("UserPromptSubmit", map[string]any{})
	wantStatus(t, s, agent.StatusWorking)
	osc("done")
	wantStatus(t, s, agent.StatusIdle)
	if !s.isUnread() {
		t.Fatal("finished turn not unread")
	}
}

// 在 shell 里手动启动的 Codex 第一个 hook 之前不算带 hooks，没经同名脚本启动的根本没有：启动时的工作中照样不算。
func TestOSCIgnoresStartupWorkOfManualCodex(t *testing.T) {
	d, s, _ := oscTerminal(t, "codex")
	s.mu.Lock()
	s.hooked = false
	s.mu.Unlock()
	for _, state := range []string{"idle", "working", "idle"} {
		d.onProgramStatus(s.ID, host.ProgramStatus{State: state, App: "codex"})
		if st := s.Agent(); st.Status == agent.StatusWorking {
			t.Fatalf("startup counted as work after %q: %+v", state, st)
		}
	}
	if s.isUnread() {
		t.Fatal("startup left the terminal unread")
	}
}

// 报过 7501 后标题的 Action Required 仍能升成等待，标题不这样写了退回 7501 报的状态；hook 记的等待不受标题影响。
func TestOSCTitleWaiting(t *testing.T) {
	d, s, hook := oscTerminal(t, "codex")
	osc := func(state string) { d.onProgramStatus(s.ID, host.ProgramStatus{State: state, App: "codex"}) }
	hook("UserPromptSubmit", map[string]any{})
	osc("working")
	d.onTitle(s.ID, "Action Required - posse")
	wantStatus(t, s, agent.StatusWaiting)
	d.onTitle(s.ID, "⠋ posse")
	wantStatus(t, s, agent.StatusWorking)

	hook("PermissionRequest", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}})
	d.onTitle(s.ID, "⠋ posse")
	if st := wantStatus(t, s, agent.StatusWaiting); st.Prompt == "" {
		t.Fatalf("title dropped the hook card %+v", st)
	}
}

// posse 用 --prompt 派出去、没人键入的 Grok：记着 hooked 也等不到 hook，第一轮的 7501 工作中照样算数，完成记未读。
// 1.x 报 app=grok-build，与 Cursor 合并后的 2.x 报 app=grok。
func TestOSCGrokFirstTurnWithoutInput(t *testing.T) {
	for _, app := range []string{"grok-build", "grok"} {
		t.Run(app, func(t *testing.T) {
			d, s, _ := oscTerminal(t, "grok")
			if !s.isHooked() {
				t.Fatal("posse-started grok expected to be marked hooked")
			}
			for _, state := range []string{"idle", "working"} {
				d.onProgramStatus(s.ID, host.ProgramStatus{State: state, App: app})
			}
			wantStatus(t, s, agent.StatusWorking)
			d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: app})
			wantStatus(t, s, agent.StatusIdle)
			if !s.isUnread() {
				t.Fatal("finished turn not unread")
			}
		})
	}
}

// 标题升等待、再退回时沿用当前状态：空闲时 Stop 带来的最后一条回复不丢。
func TestOSCTitleWaitingKeepsMessage(t *testing.T) {
	d, s, hook := oscTerminal(t, "codex")
	osc := func(state string) { d.onProgramStatus(s.ID, host.ProgramStatus{State: state, App: "codex"}) }
	hook("UserPromptSubmit", map[string]any{})
	osc("working")
	hook("Stop", map[string]any{"last_assistant_message": "all done"})
	osc("done")
	d.onTitle(s.ID, "Action Required - posse")
	if st := wantStatus(t, s, agent.StatusWaiting); st.Message != "all done" {
		t.Fatalf("waiting lost message %+v", st)
	}
	d.onTitle(s.ID, "posse")
	if st := wantStatus(t, s, agent.StatusIdle); st.Message != "all done" {
		t.Fatalf("idle lost message %+v", st)
	}
}

func setFastAntigravityApprovePlanQuiet(t *testing.T, d time.Duration) {
	t.Helper()
	old := antigravityApprovePlanQuiet
	antigravityApprovePlanQuiet = d
	t.Cleanup(func() { antigravityApprovePlanQuiet = old })
}

func TestAntigravityApprovePlanIdleFallbackDeliversTaskMessage(t *testing.T) {
	setFastAntigravityApprovePlanQuiet(t, 80*time.Millisecond)
	d, ws := newTestDaemon(t)
	coord, err := d.startTerminal(ws, []string{"/bin/cat"}, "antigravity", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	coord.SetTitle("Plan Session", "1738d1c2-2865-49bb-89b3-45c8c0469bd1", false)
	coord.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
		cur.NativeTitle = "Plan Session"
		return cur, true
	})
	// 模拟已开启本轮（不经 Write 触发 nudgeQuiet，保持快速单测）。
	coord.mu.Lock()
	coord.osc, coord.oscTurn = "antigravity", true
	coord.mu.Unlock()

	d.onProgramStatus(coord.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	d.onProgramStatus(coord.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	if st := wantStatus(t, coord, agent.StatusWaiting); st.Event != eventOSC || st.Message != "Approve plan" {
		t.Fatalf("unexpected waiting state: %+v", st)
	}

	// worker 在派发方卡在 Approve plan 时完成任务：消息入库但此时尚未提醒送达。
	task := call(t, d.taskStart, map[string]any{
		"caller":    coord.ID,
		"workspace": ws.ID,
		"title":     "review plan",
		"spec":      "review",
		"command":   []string{"/bin/cat"},
	}).(taskInfo)
	call(t, d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "summary": "review finished"})

	msgs, err := d.store.Inbox(store.Inbox{Coordinator: &coord.ID, Unread: true, Unnudged: true})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("expected 1 unnudged message while waiting, got %v (err=%v)", msgs, err)
	}

	// 派发方屏幕停在空输入框并显示 /artifact to review（状态栏不带 reviewing 也应生效）。
	emitToScreen(t, coord, "\r\n  1 artifact · /artifact to review\r\n  ────\r\n  >\r\n  ────\r\n")
	waitScreen(t, coord, "/artifact to review")

	// 未过静默窗口前保持 waiting。
	d.checkAntigravityApprovePlanIdle(coord)
	wantStatus(t, coord, agent.StatusWaiting)

	// 静默超过窗口后触发兜底：降回 idle、记独立事件、保留会话元数据，并经 deliver 补发任务完成提醒。
	time.Sleep(110 * time.Millisecond)
	d.checkAntigravityApprovePlanIdle(coord)

	st := wantStatus(t, coord, agent.StatusIdle)
	if st.Event != eventAntigravityApprovePlanIdle || st.Message != "" || st.SessionID != "1738d1c2-2865-49bb-89b3-45c8c0469bd1" || st.NativeTitle != "Plan Session" {
		t.Fatalf("unexpected idle fallback state: %+v", st)
	}
	if !coord.isUnread() {
		t.Fatal("fallback from working -> Approve plan -> idle should preserve unread state")
	}
	waitScreen(t, coord, "Posse: "+task.ID+" finished")

	deadline := time.Now().Add(2 * time.Second)
	for {
		unnudged, err := d.store.Inbox(store.Inbox{Coordinator: &coord.ID, Unread: true, Unnudged: true})
		if err == nil && len(unnudged) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("task done message was not marked nudged: %+v (err=%v)", unnudged, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 降回空闲后重复收到同一 Approve plan 不闪烁回 waiting；收到其他真正 blocked 仍升回 waiting。
	d.onProgramStatus(coord.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	if st := wantStatus(t, coord, agent.StatusIdle); st.Event != eventAntigravityApprovePlanIdle {
		t.Fatalf("duplicate Approve plan bounced back: %+v", st)
	}
	d.onProgramStatus(coord.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Choose a workspace"})
	if st := wantStatus(t, coord, agent.StatusWaiting); st.Event != eventOSC || st.Message != "Choose a workspace" {
		t.Fatalf("real blocked did not raise waiting: %+v", st)
	}
	d.onProgramStatus(coord.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	wantStatus(t, coord, agent.StatusWorking)
}

func TestAntigravityApprovePlanIdleFallbackGuards(t *testing.T) {
	setFastAntigravityApprovePlanQuiet(t, 40*time.Millisecond)

	t.Run("other blocked reasons stay waiting", func(t *testing.T) {
		for _, msg := range []string{"Choose a workspace", "Allow bash command", "Sign in required", ""} {
			d, s, _ := oscTerminal(t, "antigravity")
			d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
			d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: msg})
			emitToScreen(t, s, "\r\n  1 artifact · /artifact to review\r\n  >\r\n")
			waitScreen(t, s, "/artifact to review")
			time.Sleep(70 * time.Millisecond)
			d.checkAntigravityApprovePlanIdle(s)
			wantStatus(t, s, agent.StatusWaiting)
		}
	})

	t.Run("empty prompt without artifact review stays waiting even with reviewing statusline", func(t *testing.T) {
		d, s, _ := oscTerminal(t, "antigravity")
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
		emitToScreen(t, s, "\r\n  >\r\n  Gemini 4 Neon medium 9% | reviewing\r\n")
		waitScreen(t, s, "reviewing")
		time.Sleep(70 * time.Millisecond)
		d.checkAntigravityApprovePlanIdle(s)
		wantStatus(t, s, agent.StatusWaiting)
	})

	t.Run("draft or interactive prompt stays waiting", func(t *testing.T) {
		for _, screen := range []string{
			"\r\n  1 artifact · /artifact to review\r\n  > edit step 2\r\n",
			"\r\n  1 artifact · /artifact to review\r\n  > Proceed\r\n  Enter to confirm · Esc to cancel\r\n",
		} {
			d, s, _ := oscTerminal(t, "antigravity")
			d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
			d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
			emitToScreen(t, s, screen)
			waitScreen(t, s, "/artifact to review")
			time.Sleep(70 * time.Millisecond)
			d.checkAntigravityApprovePlanIdle(s)
			wantStatus(t, s, agent.StatusWaiting)
		}
	})

	t.Run("other agents and non-osc waiting stay waiting", func(t *testing.T) {
		d, claude, hook := oscTerminal(t, "claude")
		hook("UserPromptSubmit", map[string]any{})
		d.onProgramStatus(claude.ID, host.ProgramStatus{State: "blocked", App: "claude-code", Msg: "Approve plan"})
		emitToScreen(t, claude, "\r\n  1 artifact · /artifact to review\r\n  >\r\n")
		waitScreen(t, claude, "/artifact to review")
		time.Sleep(70 * time.Millisecond)
		d.checkAntigravityApprovePlanIdle(claude)
		wantStatus(t, claude, agent.StatusWaiting)

		d2, agy, _ := oscTerminal(t, "antigravity")
		d2.setAgent(agy, host.AgentState{Status: agent.StatusWaiting, Event: "hook", Message: "Approve plan", At: time.Now().Add(-time.Second)})
		emitToScreen(t, agy, "\r\n  1 artifact · /artifact to review\r\n  >\r\n")
		waitScreen(t, agy, "/artifact to review")
		time.Sleep(70 * time.Millisecond)
		d2.checkAntigravityApprovePlanIdle(agy)
		wantStatus(t, agy, agent.StatusWaiting)
	})

	t.Run("cross-kind consecutive blocked updates state without deduplication", func(t *testing.T) {
		// Approve plan -> 真实 blocked：不能被去重吞掉，且屏幕兜底绝不能清掉真实阻塞。
		d, s, _ := oscTerminal(t, "antigravity")
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve Bash: ls"})
		if st := wantStatus(t, s, agent.StatusWaiting); st.Message != "Approve Bash: ls" {
			t.Fatalf("real blocked after Approve plan lost: %+v", st)
		}
		emitToScreen(t, s, "\r\n  1 artifact · /artifact to review\r\n  >\r\n")
		waitScreen(t, s, "/artifact to review")
		time.Sleep(70 * time.Millisecond)
		d.checkAntigravityApprovePlanIdle(s)
		if st := wantStatus(t, s, agent.StatusWaiting); st.Message != "Approve Bash: ls" {
			t.Fatalf("screen fallback cleared real blocked: %+v", st)
		}

		// 反向：真实 blocked -> Approve plan：更新说明并由定时器自行收敛为空闲。
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
		if st := wantStatus(t, s, agent.StatusWaiting); st.Message != "Approve plan" {
			t.Fatalf("Approve plan after real blocked lost: %+v", st)
		}
		deadline := time.Now().Add(time.Second)
		for {
			if st := s.Agent(); st.Status == agent.StatusIdle && st.Event == eventAntigravityApprovePlanIdle {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timer did not converge Approve plan to idle: %+v", s.Agent())
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	t.Run("OSC clear blocks queued screen fallback and non-plan OSC invalidates stale Stop", func(t *testing.T) {
		d, s, _ := oscTerminal(t, "antigravity")
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
		emitToScreen(t, s, "\r\n  1 artifact · /artifact to review\r\n  >\r\n")
		waitScreen(t, s, "/artifact to review")
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "clear", App: "antigravity"})
		time.Sleep(70 * time.Millisecond)
		d.checkAntigravityApprovePlanIdle(s)
		wantStatus(t, s, agent.StatusWaiting)

		// 普通 done 必须作废旧 Stop 标记，避免后续新一轮的 Approve plan 借用到上一轮 Stop。
		d2, s2, _ := oscTerminal(t, "antigravity")
		d2.onProgramStatus(s2.ID, host.ProgramStatus{State: "working", App: "antigravity"})
		s2.mu.Lock()
		s2.agyStoppedAt, s2.agyStoppedGen, s2.agyStoppedNormal = time.Now(), s2.agentGen, true
		s2.mu.Unlock()
		d2.onProgramStatus(s2.ID, host.ProgramStatus{State: "done", App: "antigravity"})
		wantStatus(t, s2, agent.StatusIdle)
		d2.onProgramStatus(s2.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
		wantStatus(t, s2, agent.StatusWaiting)
	})
}

// Claude Stop 带 session_crons 或后台 shell 且先于 OSC done 到达时：
// preferOSC 暂留 working，随后 OSC done 补上 BackgroundWait；60s idle_prompt 不清标记；新轮次清空。
func TestClaudeBackgroundWaitOSCOrderingAndIdlePrompt(t *testing.T) {
	d, s, _ := oscTerminal(t, "claude")
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": "cs1"},
	})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "claude-code"})
	wantStatus(t, s, agent.StatusWorking)

	// Stop 先到、OSC done 后到：先暂留 working，记下待补标记。
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "Stop",
		"payload": map[string]any{"session_id": "cs1", "session_crons": []map[string]any{{"id": "c1"}}},
	})
	wantStatus(t, s, agent.StatusWorking)
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "claude-code"})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("expected BackgroundWait after Claude OSC done: %+v", st)
	}

	// 60s idle_prompt 与手动 PostCompact 不能清空 BackgroundWait。
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "Notification",
		"payload": map[string]any{"session_id": "cs1", "notification_type": "idle_prompt"},
	})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("idle_prompt cleared BackgroundWait: %+v", st)
	}
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "PostCompact",
		"payload": map[string]any{"session_id": "cs1", "trigger": "manual"},
	})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("PostCompact cleared BackgroundWait: %+v", st)
	}

	// 新一轮 UserPromptSubmit + OSC working 清空 BackgroundWait；下一轮无 cron 的 Stop 回到纯空闲。
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": "cs1"},
	})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "claude-code"})
	if st := wantStatus(t, s, agent.StatusWorking); st.BackgroundWait {
		t.Fatalf("working did not clear BackgroundWait: %+v", st)
	}
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "claude-code"})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "Stop",
		"payload": map[string]any{"session_id": "cs1"},
	})
	if st := wantStatus(t, s, agent.StatusIdle); st.BackgroundWait {
		t.Fatalf("plain Stop kept BackgroundWait: %+v", st)
	}

	// blocked 后直接 Stop(cron) + OSC done：不得丢掉后台等待标记。
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": "cs1"},
	})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "claude-code"})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "claude-code", Msg: "Approve"})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "Stop",
		"payload": map[string]any{"session_id": "cs1", "session_crons": []map[string]any{{"id": "c2"}}},
	})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "claude-code"})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("Stop(cron) from blocked lost BackgroundWait: %+v", st)
	}

	// 新一轮出错触发缺少任务字段的 StopFailure 时，按会话记忆恢复原 BackgroundWait。
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": "cs1"},
	})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "claude-code"})
	wantStatus(t, s, agent.StatusWorking)
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "claude-code"})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "StopFailure",
		"payload": map[string]any{"session_id": "cs1", "error": "rate_limit"},
	})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("StopFailure without task fields after new turn cleared BackgroundWait: %+v", st)
	}

	// 同时存在子 agent 和 cron，最后一个子 agent 结束走宽限回退后应恢复 BackgroundWait。
	origSubGrace := subagentGrace
	subagentGrace = 30 * time.Millisecond
	t.Cleanup(func() { subagentGrace = origSubGrace })
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": "cs1"},
	})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "claude-code"})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "claude-code"})
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "Stop",
		"payload": map[string]any{
			"session_id":    "cs1",
			"session_crons": []map[string]any{{"id": "c3"}},
			"background_tasks": []map[string]any{
				{"id": "sub1", "type": "subagent", "status": "running"},
			},
		},
	})
	wantStatus(t, s, agent.StatusWorking)
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "SubagentStop",
		"payload": map[string]any{"session_id": "cs1", "agent_id": "sub1"},
	})
	for deadline := time.Now().Add(time.Second); ; time.Sleep(15 * time.Millisecond) {
		if st := s.Agent(); st.Status == agent.StatusIdle && st.BackgroundWait {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("subagentGrace fallback did not restore BackgroundWait: %+v", s.Agent())
		}
	}

	// 60s idle_prompt 不得取消 Stop 续跑失败回退。
	origStopGrace := stopDeliveryGrace
	stopDeliveryGrace = 60 * time.Millisecond
	t.Cleanup(func() { stopDeliveryGrace = origStopGrace })
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "UserPromptSubmit",
		"payload": map[string]any{"session_id": "cs1"},
	})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "claude-code"})
	wantStatus(t, s, agent.StatusWorking)
	task := call(t, d.taskStart, map[string]any{
		"caller": s.ID, "workspace": s.WorkspaceID, "title": "claude-continue", "spec": "do it", "command": []string{"/bin/cat"},
	}).(taskInfo)
	call(t, d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "summary": "done"})
	res := call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "Stop",
		"payload": map[string]any{"session_id": "cs1", "session_crons": []map[string]any{{"id": "c4"}}},
	}).(hookEventResult)
	if res.Deliver == "" {
		t.Fatal("expected Claude Stop to deliver task nudge")
	}
	// 期间收到 idle_prompt 不得取消 checkStopDelivery 回退。
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "claude", "event": "Notification",
		"payload": map[string]any{"session_id": "cs1", "notification_type": "idle_prompt"},
	})
	for deadline := time.Now().Add(time.Second); ; time.Sleep(15 * time.Millisecond) {
		if st := s.Agent(); st.Status == agent.StatusIdle && st.BackgroundWait {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("idle_prompt canceled checkStopDelivery fallback: %+v", s.Agent())
		}
	}
}
