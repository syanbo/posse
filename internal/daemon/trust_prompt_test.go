package daemon

import (
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
)

type trustStubTerm struct {
	sendStubTerm
}

func (t *trustStubTerm) UpdateAgent(fn func(host.AgentState) (host.AgentState, bool)) (prev, next host.AgentState, changed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	prev = t.agentState
	next, changed = fn(prev)
	if changed {
		t.agentState = next
	}
	return prev, next, changed
}

func newTrustPromptSession(d *Daemon, id, ag string, hooked bool, st host.AgentState) (*session, *trustStubTerm) {
	stub := &trustStubTerm{sendStubTerm: sendStubTerm{running: true, agentState: st}}
	s := &session{
		Terminal: stub,
		ID:       id,
		agent:    ag,
		agentGen: 1,
		hooked:   hooked,
	}
	d.mu.Lock()
	d.terms[id] = s
	d.mu.Unlock()
	return s, stub
}

func TestCheckTrustPromptTransitionsAndNoFalsePositive(t *testing.T) {
	d, _ := newTestDaemon(t)

	agyTrustScreen := []string{
		"┌──────────────────────────────────────────────┐",
		"│ Trust this workspace?                        │",
		"│ /Users/alice/Posse/worktrees/demo/feat       │",
		"│ Do you trust the contents of this project?   │",
		"│ ❯ 1. Yes, trust this workspace               │",
		"│   2. No, exit                                │",
		"│ Enter to confirm · Esc to cancel             │",
		"└──────────────────────────────────────────────┘",
	}
	agyIdleScreen := []string{
		"────────────────────────────────────────────────",
		"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
		"────────────────────────────────────────────────",
	}

	s, stub := newTrustPromptSession(d, "t_agy_trust", "antigravity", true, host.AgentState{
		Status: agent.StatusStarting,
		At:     time.Now(),
	})
	stub.SetScreen(agyTrustScreen)

	d.checkTrustPrompt(s)
	st := s.Agent()
	if st.Status != agent.StatusWaiting || st.Event != eventTrustPrompt || st.Message != trustPromptMessage {
		t.Fatalf("expected trust prompt waiting, got %+v", st)
	}
	if !s.lastBusy().IsZero() {
		t.Fatalf("trust prompt waiting must not record lastBusyAt, got %v", s.lastBusy())
	}
	if s.isUnread() {
		t.Fatal("trust prompt waiting must not mark unread")
	}

	// 用户确认信任后回到主输入界面：自动退回空闲，且不产生误未读。
	stub.SetScreen(agyIdleScreen)
	d.checkTrustPrompt(s)
	st = s.Agent()
	if st.Status != agent.StatusIdle || st.Event != eventTrustPromptClear || st.Message != "" {
		t.Fatalf("expected idle after trust cleared, got %+v", st)
	}
	if s.isUnread() {
		t.Fatal("clearing trust prompt must not mark unread")
	}

	// 一旦进入正式对话（收到 hook 或进入 working），即使正文重新打印整套信任框原文也绝不误报。
	s.mu.Lock()
	s.hookSeq++
	s.mu.Unlock()
	stub.SetScreen(agyTrustScreen)
	d.checkTrustPrompt(s)
	if got := s.Agent().Status; got != agent.StatusIdle {
		t.Fatalf("post-hook output must never trigger trust prompt waiting, got %q", got)
	}
}

func TestCheckTrustPromptClaudeAndManualGrok(t *testing.T) {
	d, _ := newTestDaemon(t)

	// 1. Claude Code 启动期命中 Quick safety check，随后 SessionStart hook 接管并退出启动期。
	claudeScreen := []string{
		"Accessing workspace:",
		"/Users/alice/Posse/worktrees/demo/wt1",
		"Quick safety check: Is this a project you created or one you trust?",
		"❯ 1. Yes, I trust this folder",
		"  2. No, exit",
		"Enter to confirm · Esc to cancel",
	}
	sc, stubC := newTrustPromptSession(d, "t_claude_trust", "claude", true, host.AgentState{
		Status: agent.StatusStarting,
		At:     time.Now(),
	})
	stubC.SetScreen(claudeScreen)
	d.checkTrustPrompt(sc)
	if got := sc.Agent(); got.Status != agent.StatusWaiting || got.Event != eventTrustPrompt {
		t.Fatalf("claude trust waiting = %+v", got)
	}
	// 信任确认后 Claude 发出 SessionStart（更新状态为 idle 并递增 hookSeq）。
	sc.mu.Lock()
	sc.hookSeq++
	sc.mu.Unlock()
	d.setAgent(sc, host.AgentState{Status: agent.StatusIdle, Event: "SessionStart", SessionID: "s1", At: time.Now()})
	d.checkTrustPrompt(sc)
	if got := sc.Agent(); got.Status != agent.StatusIdle || got.Event != "SessionStart" {
		t.Fatalf("claude after SessionStart must stay idle, got %+v", got)
	}

	// 2. 手动在终端启动的 Grok（无 hook）：命中目录信任框 -> 弹窗消失恢复空闲 -> 工作过一轮后永不再误报。
	grokScreen := []string{
		"Trust this directory?",
		"/Users/alice/Posse/worktrees/demo/wt2",
		"❯ 1. Yes, trust this directory",
		"  2. Don't trust",
		"Enter to confirm",
	}
	sg, stubG := newTrustPromptSession(d, "t_grok_trust", "grok", false, host.AgentState{
		Status: agent.StatusIdle,
		Event:  "process",
		At:     time.Now(),
	})
	stubG.SetScreen(grokScreen)
	d.checkTrustPrompt(sg)
	if got := sg.Agent(); got.Status != agent.StatusWaiting || got.Event != eventTrustPrompt {
		t.Fatalf("grok trust waiting = %+v", got)
	}
	stubG.SetScreen([]string{"> "})
	d.checkTrustPrompt(sg)
	if got := sg.Agent(); got.Status != agent.StatusIdle {
		t.Fatalf("grok should return idle after trust disappears, got %+v", got)
	}
	// 进入一次工作态再回到空闲：agentWorked=true 后绝不再被正文信任字样误报。
	d.setAgent(sg, host.AgentState{Status: agent.StatusWorking, Event: "title", At: time.Now()})
	d.setAgent(sg, host.AgentState{Status: agent.StatusIdle, Event: "title", At: time.Now()})
	stubG.SetScreen(grokScreen)
	d.checkTrustPrompt(sg)
	if got := sg.Agent().Status; got != agent.StatusIdle {
		t.Fatalf("worked manual grok must never false-trigger trust prompt, got %q", got)
	}
}

func TestCheckTrustPromptOSCHandoff(t *testing.T) {
	d, _ := newTestDaemon(t)

	agyTrustScreen := []string{
		"Trust this workspace?",
		"❯ 1. Yes, trust this workspace",
		"Enter to confirm",
	}
	s, stub := newTrustPromptSession(d, "t_osc_handoff", "antigravity", true, host.AgentState{
		Status: agent.StatusStarting,
		At:     time.Now(),
	})
	stub.SetScreen(agyTrustScreen)

	// 先由屏幕识别进入 trust-prompt waiting
	d.checkTrustPrompt(s)
	if got := s.Agent(); got.Status != agent.StatusWaiting || got.Event != eventTrustPrompt {
		t.Fatalf("expected trust-prompt waiting, got %+v", got)
	}

	// 随后 OSC 7501 报自己的 blocked 说明，应无缝接管而不是被同态去重吞掉。
	d.onProgramStatus(s.ID, host.ProgramStatus{App: "antigravity", State: "blocked", Msg: "Sign in required"})
	if got := s.Agent(); got.Status != agent.StatusWaiting || got.Event != eventOSC || got.Message != "Sign in required" {
		t.Fatalf("expected OSC blocked to take over trust-prompt, got %+v", got)
	}

	// 再次扫描屏幕时不得覆盖 OSC 7501 已接管的等待态。
	d.checkTrustPrompt(s)
	if got := s.Agent(); got.Event != eventOSC || got.Message != "Sign in required" {
		t.Fatalf("checkTrustPrompt must not overwrite OSC blocked, got %+v", got)
	}
}
