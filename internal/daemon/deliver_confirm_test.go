package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/store"
)

func setFastDeliverConfirmDelay(t *testing.T, d time.Duration) {
	t.Helper()
	prev := setDeliverConfirmDelay(d)
	t.Cleanup(func() { setDeliverConfirmDelay(prev) })
}

func pendingScreenFor(agentName, text string) []string {
	switch agentName {
	case "claude":
		return []string{
			"──────────────────────────────",
			"❯ " + text,
			"──────────────────────────────",
		}
	case "codex":
		return []string{
			"• Done",
			"› " + text,
		}
	case "antigravity":
		return []string{
			"────────────────────────────────────────",
			"> " + text,
			"────────────────────────────────────────",
		}
	default:
		return []string{
			"──────────────────────────────",
			"❯ " + text,
			"──────────────────────────────",
		}
	}
}

func emptyScreenFor(agentName string) []string {
	switch agentName {
	case "claude":
		return []string{
			"──────────────────────────────",
			"❯ ",
			"──────────────────────────────",
		}
	case "codex":
		return []string{
			"• Done",
			"› ",
		}
	case "antigravity":
		return []string{
			"────────────────────────────────────────",
			"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
			"────────────────────────────────────────",
		}
	default:
		return nil
	}
}

func setupDeliverWorkerFixture(t *testing.T, agentName string, body string) (*Daemon, *session, *sendStubTerm, store.Task) {
	t.Helper()
	d, w := newTestDaemon(t)
	past := time.Now().Add(-10 * time.Second)
	stub := &sendStubTerm{
		running:    true,
		bracketed:  true,
		lastInput:  past,
		agentState: host.AgentState{Status: agent.StatusIdle, At: past},
	}
	s := &session{
		ID:        "t_worker_" + agentName,
		Terminal:  stub,
		agent:     agentName,
		runGen:    1,
		CreatedAt: past,
	}
	d.mu.Lock()
	d.terms[s.ID] = s
	d.mu.Unlock()

	tk := store.Task{
		ID:          "k_deliver_" + agentName,
		Title:       "confirm test",
		Spec:        "confirm test",
		WorkspaceID: w.ID,
		Worker:      s.ID,
		Agent:       agentName,
		Status:      store.TaskRunning,
		CreatedAt:   past,
	}
	if err := d.store.AddTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddMessage(store.Message{
		ID:        "m_native_" + agentName,
		TaskID:    tk.ID,
		Kind:      store.MsgKindNativePrompt,
		Body:      body,
		CreatedAt: past,
	}); err != nil {
		t.Fatal(err)
	}
	return d, s, stub, tk
}

func setupCompactFixture(t *testing.T, agentName string) (*Daemon, *session, *sendStubTerm, store.LarkBinding, string) {
	t.Helper()
	d, w := newTestDaemon(t)
	now := time.Now().Add(-10 * time.Second)
	discKey, err := d.store.CreateDiscussion(store.Discussion{
		Key: "disc-confirm-" + agentName, LocalID: "confirm-" + agentName, Title: "Confirm",
		ProjectID: w.ProjectID, WorkspaceID: w.ID, Host: "me", CreatedAt: now,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID: "mb_confirm_" + agentName, Discussion: discKey, Name: "Bot", Agent: agentName,
		WorkspaceID: w.ID, Owner: "me", CreatedAt: now,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	stub := &sendStubTerm{
		running:    true,
		bracketed:  true,
		lastInput:  now,
		agentState: host.AgentState{Status: agent.StatusIdle, At: now},
	}
	s := &session{ID: "t_compact_" + agentName, Terminal: stub, agent: agentName, runGen: 1, CreatedAt: now}
	d.mu.Lock()
	d.terms[s.ID] = s
	d.mu.Unlock()
	_, xBind, _, err := d.store.PostMessage(store.PostInput{
		Discussion: discKey,
		Body:       "init",
		Target:     mid,
		ExecID:     "x_confirm_init_" + agentName,
		At:         now,
	})
	if err != nil || xBind == nil {
		t.Fatalf("PostMessage: %v", err)
	}
	taskID := "k_compact_" + agentName
	if _, _, err := d.store.ClaimExecution(store.ClaimInput{
		Exec:   xBind.ID,
		TaskID: taskID,
		At:     now,
		Render: func(store.ContextSource) (string, []store.ContextEnd) { return "ctx", nil },
	}); err != nil {
		t.Fatalf("ClaimExecution: %v", err)
	}
	if err := d.store.BindWorker(xBind.ID, store.Task{
		ID: taskID, WorkspaceID: w.ID, Worker: s.ID, Agent: agentName,
		DiscussionID: discKey, Status: store.TaskRunning, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.FinishExecution(store.FinishInput{
		RoundCheck: store.RoundCheck{TaskID: taskID, Exec: xBind.ID, Worker: s.ID},
		Body:       "done",
		Summary:    "done",
		TaskMsg:    store.Message{ID: "m_compact_done_" + agentName, TaskID: taskID, Kind: "done", Body: "done", Outcome: store.TaskDone, CreatedAt: now.Add(time.Second)},
		At:         now.Add(time.Second),
		SkipAck:    true,
	}); err != nil {
		t.Fatal(err)
	}
	return d, s, stub, store.LarkBinding{DiscussionKey: discKey, MemberID: mid}, mid
}

func TestDeliverConfirmResendsSingleCRWhenPending(t *testing.T) {
	setFastDeliverConfirmDelay(t, 40*time.Millisecond)

	for _, ag := range []string{"claude", "codex", "antigravity"} {
		t.Run(ag, func(t *testing.T) {
			const prompt = "run targeted verification"
			d, s, stub, _ := setupDeliverWorkerFixture(t, ag, prompt)
			// 模拟首次 \r 被吞：屏幕底部输入框仍停留着注入的文本且未进入忙碌状态行
			stub.SetScreen(pendingScreenFor(ag, prompt))

			d.deliver(s.ID)
			// deliver 本身不阻塞等待确认窗口
			if got := len(stub.snapshotInjects()); got != 2 {
				t.Fatalf("immediate injects = %d, want 2 (payload + initial CR)", got)
			}

			waitFor(t, "single CR resend", func() bool {
				return len(stub.snapshotInjects()) == 3
			})
			injects := stub.snapshotInjects()
			if string(injects[1].data) != "\r" || string(injects[2].data) != "\r" {
				t.Fatalf("injects[1..2] = [%q, %q], want two CRs", injects[1].data, injects[2].data)
			}
			if d.deliverConfirmResent.Load() != 1 {
				t.Fatalf("deliverConfirmResent = %d, want 1", d.deliverConfirmResent.Load())
			}

			// 即使屏幕一直保持残留，也绝不再发第 2 次补发
			time.Sleep(120 * time.Millisecond)
			if got := len(stub.snapshotInjects()); got != 3 {
				t.Fatalf("injects after extra wait = %d, want exactly 3 (no retry loop)", got)
			}
		})
	}

	t.Run("restores_oscTurn_on_resend_error", func(t *testing.T) {
		const prompt = "retry error rollback"
		d, s, stub, _ := setupDeliverWorkerFixture(t, "claude", prompt)
		stub.SetScreen(pendingScreenFor("claude", prompt))

		var crCalls atomic.Int32
		resendFailed := make(chan struct{}, 1)
		stub.mu.Lock()
		stub.onInject = func(data []byte) error {
			if string(data) == "\r" {
				switch crCalls.Add(1) {
				case 1:
					// 在首次 \r 写完、确认定时器尚未启动前同步复位 oscTurn，杜绝定时器抢跑
					s.restoreOSCTurn(false)
				case 2:
					select {
					case resendFailed <- struct{}{}:
					default:
					}
					return errors.New("pty write failed")
				}
			}
			return nil
		}
		stub.mu.Unlock()

		d.deliver(s.ID)

		select {
		case <-resendFailed:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for resend attempt")
		}
		waitFor(t, "oscTurn restored after failed resend", func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return !s.oscTurn
		})
		if d.deliverConfirmResent.Load() != 0 {
			t.Fatalf("deliverConfirmResent = %d, want 0 on error", d.deliverConfirmResent.Load())
		}
	})
}

func TestDeliverConfirmAbortsWhenAlreadySubmittedOrStateChanged(t *testing.T) {
	setFastDeliverConfirmDelay(t, 45*time.Millisecond)
	const prompt = "check deliver confirm guards"

	cases := []struct {
		name         string
		agent        string
		initScr      []string
		onFirstEnter func(d *Daemon, s *session, stub *sendStubTerm, tk store.Task)
	}{
		{
			name:    "already_submitted_empty_prompt",
			agent:   "claude",
			initScr: emptyScreenFor("claude"),
		},
		{
			name:    "status_working",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
			},
		},
		{
			name:  "busy_status_line_on_screen",
			agent: "claude",
			initScr: []string{
				"✻ Thinking… (2s)",
				"──────────────────────────────",
				"❯ " + prompt,
				"──────────────────────────────",
			},
		},
		{
			name:  "claude_esc_to_interrupt_footer",
			agent: "claude",
			initScr: []string{
				"──────────────────────────────",
				"❯ " + prompt,
				"──────────────────────────────",
				"  esc to interrupt · tab to queue",
			},
		},
		{
			name:  "codex_esc_to_interrupt_footer",
			agent: "codex",
			initScr: []string{
				"• Streaming reply",
				"› " + prompt,
				"  esc to interrupt",
			},
		},
		{
			name:  "codex_history_echo_with_output_below",
			agent: "codex",
			initScr: []string{
				"  Worked for 5s • 02:02",
				"› " + prompt,
				"• Working on it",
			},
		},
		{
			name:    "unrelated_user_draft",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "user typed something else"),
		},
		{
			name:    "soft_stop_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.noteSoftStop()
			},
		},
		{
			name:    "interrupt_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.noteInterrupt(time.Now())
			},
		},
		{
			name:    "status_waiting_during_window",
			agent:   "codex",
			initScr: pendingScreenFor("codex", prompt),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetAgent(host.AgentState{Status: agent.StatusWaiting, At: time.Now()})
			},
		},
		{
			name:    "status_exited_during_window",
			agent:   "codex",
			initScr: pendingScreenFor("codex", prompt),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetAgent(host.AgentState{Status: agent.StatusExited, At: time.Now()})
			},
		},
		{
			name:    "stop_failure_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "StopFailure", At: time.Now().Add(time.Millisecond)})
			},
		},
		{
			name:    "fast_round_lastBusy_changed",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.noteBusy(time.Now())
			},
		},
		{
			name:    "agent_restarted_agentGen_changed",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.mu.Lock()
				s.agentGen++
				s.mu.Unlock()
			},
		},
		{
			name:    "round_reused_lastRoundStart_changed",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.noteRoundStart(time.Now())
			},
		},
		{
			name:    "user_input_via_send_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				_ = stub.Send([]byte("x"))
			},
		},
		{
			name:    "user_typing_flag_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.noteUserTyping(time.Now())
			},
		},
		{
			name:    "session_restarted_new_runGen",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(d *Daemon, s *session, stub *sendStubTerm, _ store.Task) {
				replacement := &session{
					ID:        s.ID,
					Terminal:  stub,
					agent:     s.agent,
					runGen:    s.runGen + 1,
					CreatedAt: time.Now(),
				}
				d.mu.Lock()
				d.terms[s.ID] = replacement
				d.mu.Unlock()
			},
		},
		{
			name:    "session_not_running",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetRunning(false)
			},
		},
		{
			name:    "worker_task_finished",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(d *Daemon, _ *session, _ *sendStubTerm, tk store.Task) {
				_, _ = d.store.FinishTask(tk.ID, store.TaskDone, "done", "", time.Now())
			},
		},
		{
			name:    "daemon_stopping",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(d *Daemon, _ *session, _ *sendStubTerm, _ store.Task) {
				d.stopping.Store(true)
			},
		},
		{
			name:    "session_closed_cancels_timer",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.Close(0)
			},
		},
		{
			name:    "grok_fail_closed",
			agent:   "grok",
			initScr: pendingScreenFor("grok", prompt),
		},
		{
			name:    "opencode_fail_closed",
			agent:   "opencode",
			initScr: pendingScreenFor("opencode", prompt),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, s, stub, tk := setupDeliverWorkerFixture(t, tc.agent, prompt)
			stub.SetScreen(tc.initScr)
			if tc.onFirstEnter != nil {
				var once sync.Once
				stub.mu.Lock()
				stub.onInject = func(data []byte) error {
					if string(data) == "\r" {
						// 在确认定时器尚未创建前同步施加状态变更，消除定时器抢跑
						once.Do(func() { tc.onFirstEnter(d, s, stub, tk) })
					}
					return nil
				}
				stub.mu.Unlock()
			}

			d.deliver(s.ID)
			if got := len(stub.snapshotInjects()); got != 2 {
				t.Fatalf("initial injects = %d, want 2", got)
			}
			time.Sleep(110 * time.Millisecond)
			if got := len(stub.snapshotInjects()); got != 2 {
				t.Fatalf("injects after confirm window = %d, want 2 (must not resend CR)", got)
			}
			if d.deliverConfirmResent.Load() != 0 {
				t.Fatalf("deliverConfirmResent = %d, want 0", d.deliverConfirmResent.Load())
			}
		})
	}
}

func TestDeliverConfirmParkedCoordinatorAllowsSingleResend(t *testing.T) {
	setFastDeliverConfirmDelay(t, 40*time.Millisecond)
	d, w := newTestDaemon(t)
	past := time.Now().Add(-10 * time.Second)
	stub := &sendStubTerm{
		running:   true,
		bracketed: true,
		lastInput: past,
		agentState: host.AgentState{
			Status:    agent.StatusWorking,
			Event:     "Stop",
			Subagents: []string{"sub-1"},
			At:        past,
		},
	}
	coord := &session{ID: "t_parked_coord", Terminal: stub, agent: "claude", runGen: 1, CreatedAt: past}
	d.mu.Lock()
	d.terms[coord.ID] = coord
	d.mu.Unlock()

	tk := store.Task{
		ID: "k_parked_done", Title: "done", Spec: "done",
		Coordinator: coord.ID, WorkspaceID: w.ID, Worker: "t_done_w",
		Agent: "claude", Status: store.TaskDone, CreatedAt: past,
	}
	if err := d.store.AddTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddMessage(store.Message{
		ID: "m_parked_done", TaskID: tk.ID, Kind: "done", Body: "ok", Outcome: store.TaskDone, CreatedAt: past,
	}); err != nil {
		t.Fatal(err)
	}
	wantNudge := "Posse: k_parked_done finished. Run `posse task inbox` to read."
	stub.SetScreen(pendingScreenFor("claude", wantNudge))

	d.deliver(coord.ID)
	waitFor(t, "parked coordinator single CR resend", func() bool {
		return len(stub.snapshotInjects()) == 3
	})
	if d.deliverConfirmResent.Load() != 1 {
		t.Fatalf("deliverConfirmResent = %d, want 1", d.deliverConfirmResent.Load())
	}
}

func TestCompactSessionConfirmSingleCRAndGuards(t *testing.T) {
	setFastDeliverConfirmDelay(t, 45*time.Millisecond)

	t.Run("claude_compact_with_instructions_resends_once", func(t *testing.T) {
		d, _, stub, b, _ := setupCompactFixture(t, "claude")
		stub.SetScreen(pendingScreenFor("claude", "/compact focus on auth"))

		if err := (larkHost{d}).CompactSession(b, "focus on auth"); err != nil {
			t.Fatalf("CompactSession: %v", err)
		}
		if got := len(stub.snapshotInjects()); got != 2 {
			t.Fatalf("immediate injects = %d, want 2", got)
		}
		waitFor(t, "compact single CR resend", func() bool {
			return len(stub.snapshotInjects()) == 3
		})
		injects := stub.snapshotInjects()
		if string(injects[2].data) != "\r" {
			t.Fatalf("resend payload = %q, want CR", injects[2].data)
		}
		time.Sleep(110 * time.Millisecond)
		if got := len(stub.snapshotInjects()); got != 3 {
			t.Fatalf("injects after extra wait = %d, want 3 (at most one resend)", got)
		}
	})

	for _, ag := range []string{"codex", "antigravity"} {
		t.Run(ag+"_compact_resends_once", func(t *testing.T) {
			d, _, stub, b, _ := setupCompactFixture(t, ag)
			stub.SetScreen(pendingScreenFor(ag, "/compact"))

			if err := (larkHost{d}).CompactSession(b, ""); err != nil {
				t.Fatalf("CompactSession: %v", err)
			}
			waitFor(t, ag+" compact single CR resend", func() bool {
				return len(stub.snapshotInjects()) == 3
			})
			time.Sleep(110 * time.Millisecond)
			if got := len(stub.snapshotInjects()); got != 3 {
				t.Fatalf("injects = %d, want 3", got)
			}
		})
	}

	t.Run("abort_initial_cr_when_user_inputs_during_enter_delay", func(t *testing.T) {
		d, _, stub, b, _ := setupCompactFixture(t, "claude")
		stub.SetScreen(pendingScreenFor("claude", "/compact"))
		stub.mu.Lock()
		stub.onInject = func(data []byte) error {
			if string(data) != "\r" {
				// 模拟 300ms EnterDelay 期间用户/外部写入输入
				_ = stub.Send([]byte("u"))
			}
			return nil
		}
		stub.mu.Unlock()

		if err := (larkHost{d}).CompactSession(b, ""); err == nil {
			t.Fatal("CompactSession should abort when user input arrived during EnterDelay")
		}
		if got := len(stub.snapshotInjects()); got != 1 {
			t.Fatalf("injects = %d, want 1 (only payload, no CR)", got)
		}
	})

	guardCases := []struct {
		name         string
		agent        string
		initScr      []string
		onFirstEnter func(d *Daemon, s *session, stub *sendStubTerm, b store.LarkBinding, mid string)
	}{
		{
			name:    "already_submitted_empty_prompt",
			agent:   "claude",
			initScr: emptyScreenFor("claude"),
		},
		{
			name:  "codex_history_echo_compacting",
			agent: "codex",
			initScr: []string{
				"  Worked for 12s • 02:02",
				"› /compact",
				"• Compacting conversation…",
			},
		},
		{
			name:    "status_working",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "/compact"),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.LarkBinding, _ string) {
				stub.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
			},
		},
		{
			name:    "soft_stop",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "/compact"),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.LarkBinding, _ string) {
				s.noteSoftStop()
			},
		},
		{
			name:    "interrupt",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "/compact"),
			onFirstEnter: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.LarkBinding, _ string) {
				s.noteInterrupt(time.Now())
			},
		},
		{
			name:    "status_waiting",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "/compact"),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.LarkBinding, _ string) {
				stub.SetAgent(host.AgentState{Status: agent.StatusWaiting, At: time.Now()})
			},
		},
		{
			name:    "user_input",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "/compact"),
			onFirstEnter: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.LarkBinding, _ string) {
				_ = stub.Send([]byte("a"))
			},
		},
		{
			name:    "runGen_replaced",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "/compact"),
			onFirstEnter: func(d *Daemon, s *session, stub *sendStubTerm, _ store.LarkBinding, _ string) {
				d.mu.Lock()
				d.terms[s.ID] = &session{ID: s.ID, Terminal: stub, agent: s.agent, runGen: s.runGen + 1}
				d.mu.Unlock()
			},
		},
		{
			name:    "member_worker_unbound",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "/compact"),
			onFirstEnter: func(d *Daemon, _ *session, _ *sendStubTerm, _ store.LarkBinding, _ string) {
				_ = d.store.UnbindTask("k_compact_claude")
			},
		},
		{
			name:    "new_queued_round",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "/compact"),
			onFirstEnter: func(d *Daemon, _ *session, _ *sendStubTerm, b store.LarkBinding, mid string) {
				_, _, _, _ = d.store.PostMessage(store.PostInput{
					Discussion: b.DiscussionKey,
					Body:       "new round arrived",
					Target:     mid,
					ExecID:     "x_new_queued_during_compact",
					At:         time.Now(),
				})
			},
		},
	}

	for _, tc := range guardCases {
		t.Run("abort_"+tc.name, func(t *testing.T) {
			d, s, stub, b, mid := setupCompactFixture(t, tc.agent)
			stub.SetScreen(tc.initScr)
			if tc.onFirstEnter != nil {
				var once sync.Once
				stub.mu.Lock()
				stub.onInject = func(data []byte) error {
					if string(data) == "\r" {
						once.Do(func() { tc.onFirstEnter(d, s, stub, b, mid) })
					}
					return nil
				}
				stub.mu.Unlock()
			}

			if err := (larkHost{d}).CompactSession(b, ""); err != nil {
				t.Fatalf("CompactSession: %v", err)
			}
			time.Sleep(110 * time.Millisecond)
			if got := len(stub.snapshotInjects()); got != 2 {
				t.Fatalf("injects after confirm window = %d, want 2 (must not resend CR)", got)
			}
			if d.deliverConfirmResent.Load() != 0 {
				t.Fatalf("deliverConfirmResent = %d, want 0", d.deliverConfirmResent.Load())
			}
		})
	}
}

// P0-1 回归守卫：后台 go d.deliver 与 d.closeAll() 并发退场绝不触发 WaitGroup Add/Wait 竞态或 panic。
func TestDeliverConfirmConcurrentCloseAllNoRace(t *testing.T) {
	setFastDeliverConfirmDelay(t, 20*time.Millisecond)

	for round := range 8 {
		d, s, stub, tk := setupDeliverWorkerFixture(t, "claude", fmt.Sprintf("race-check-%d", round))
		stub.SetScreen(pendingScreenFor("claude", fmt.Sprintf("race-check-%d", round)))

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			d.deliver(s.ID)
		}()
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(round%4) * 50 * time.Millisecond)
			d.closeAll()
		}()
		wg.Wait()
		// 再次调 scheduleDeliverConfirm 确认关闭后严格拒绝新入队
		d.scheduleDeliverConfirm(deliverConfirmSpec{
			source:        "deliver",
			terminalID:    s.ID,
			session:       s,
			agentName:     "claude",
			sentText:      tk.Title,
			runGen:        s.runGen,
			confirmSeq:    s.currentConfirmSeq(),
			prevInterrupt: s.lastInterrupt(),
			prevSoftStop:  s.softStopSeq(),
			postEnterIn:   s.LastInput(),
			prevTyping:    s.lastUserTyping(),
		})
	}
}

// P1-2 回归守卫：确认窗口内发起第二次 CompactSession 或 deliver，
// 新投递在写入 payload 前即递增 confirmSeq，确保旧确认协程绝不在新投递 EnterDelay 睡眠期间抢发双回车。
func TestDeliverAndCompactConcurrentSecondSendCancelsFirstConfirm(t *testing.T) {
	t.Run("compact_second_call_cancels_first_confirm_before_sleep", func(t *testing.T) {
		setFastDeliverConfirmDelay(t, 120*time.Millisecond)
		d, _, stub, b, _ := setupCompactFixture(t, "claude")
		stub.SetScreen(pendingScreenFor("claude", "/compact"))

		if err := (larkHost{d}).CompactSession(b, ""); err != nil {
			t.Fatalf("first CompactSession: %v", err)
		}
		if got := len(stub.snapshotInjects()); got != 2 {
			t.Fatalf("after first compact injects = %d, want 2", got)
		}

		// 在第 1 次确认窗口（120ms）到期前启动第 2 次 CompactSession（Claude 需睡 300ms 才发首次 \r）
		time.Sleep(40 * time.Millisecond)
		secondDone := make(chan error, 1)
		go func() {
			secondDone <- (larkHost{d}).CompactSession(b, "")
		}()

		// 等第 2 次写入 payload 后且越过第 1 次 120ms 到期时间点，第 1 次绝不能提前打入 \r
		waitFor(t, "second compact payload injected", func() bool {
			return len(stub.snapshotInjects()) >= 3
		})
		time.Sleep(120 * time.Millisecond)
		if got := len(stub.snapshotInjects()); got != 3 {
			t.Fatalf("first confirm fired early during second compact sleep: injects = %d, want 3", got)
		}

		// 等第 2 次完成其自身首次 \r，再让屏幕清空，全程仅有第 2 次自己的 1 个 \r（累计 4 条注入）
		stub.SetScreen(emptyScreenFor("claude"))
		if err := <-secondDone; err != nil {
			t.Fatalf("second CompactSession: %v", err)
		}
		time.Sleep(160 * time.Millisecond)
		injects := stub.snapshotInjects()
		if len(injects) != 4 {
			t.Fatalf("final injects = %d, want 4 (2 per compact, zero early/double CR)", len(injects))
		}
		if gap := injects[3].at.Sub(injects[2].at); gap < 270*time.Millisecond {
			t.Fatalf("second compact CR gap = %v, want >= 270ms", gap)
		}
	})

	t.Run("deliver_second_call_cancels_first_confirm_before_sleep", func(t *testing.T) {
		setFastDeliverConfirmDelay(t, 80*time.Millisecond)
		const prompt = "same nudge prompt"
		d, s, stub, tk := setupDeliverWorkerFixture(t, "claude", prompt)
		stub.SetScreen(pendingScreenFor("claude", prompt))

		d.deliver(s.ID)
		if got := len(stub.snapshotInjects()); got != 2 {
			t.Fatalf("after first deliver injects = %d, want 2", got)
		}

		// 投递第二条同类消息，在第 1 次确认（80ms）到期前发起第 2 次 deliver（150ms EnterDelay）
		if err := d.store.AddMessage(store.Message{
			ID:        "m_native_second",
			TaskID:    tk.ID,
			Kind:      store.MsgKindNativePrompt,
			Body:      prompt,
			CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
		secondDone := make(chan struct{})
		go func() {
			defer close(secondDone)
			d.deliver(s.ID)
		}()

		waitFor(t, "second deliver payload injected", func() bool {
			return len(stub.snapshotInjects()) >= 3
		})
		time.Sleep(85 * time.Millisecond)
		if got := len(stub.snapshotInjects()); got != 3 {
			t.Fatalf("first deliver confirm fired early during second deliver sleep: injects = %d, want 3", got)
		}

		stub.SetScreen(emptyScreenFor("claude"))
		<-secondDone
		time.Sleep(120 * time.Millisecond)
		if got := len(stub.snapshotInjects()); got != 4 {
			t.Fatalf("final injects = %d, want 4", got)
		}
		if d.deliverConfirmResent.Load() != 0 {
			t.Fatalf("deliverConfirmResent = %d, want 0", d.deliverConfirmResent.Load())
		}
	})
}

func TestTerminalSendNeverAutoConfirmsCR(t *testing.T) {
	setFastDeliverConfirmDelay(t, 30*time.Millisecond)

	d, stub := newSendStubDaemon(t, "t_claude_send", "claude", true)
	stub.SetScreen(pendingScreenFor("claude", "/compact"))

	raw, _ := json.Marshal(terminalSendParams{
		Terminal: "t_claude_send",
		Text:     "/compact",
		Enter:    true,
	})
	if _, err := d.terminalSend(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	if got := len(stub.snapshotWrites()); got != 2 {
		t.Fatalf("terminalSend writes = %d, want 2 (no auto CR confirm)", got)
	}
	if got := len(stub.snapshotInjects()); got != 0 {
		t.Fatalf("terminalSend injects = %d, want 0", got)
	}
}

func setFastDeliverNoAcceptDelay(t *testing.T, d time.Duration) {
	t.Helper()
	prev := setDeliverNoAcceptDelay(d)
	t.Cleanup(func() { setDeliverNoAcceptDelay(prev) })
}

func setupDeliverDiscussionFixture(t *testing.T, agentName, body string) (*Daemon, *session, *sendStubTerm, store.Task, store.Execution) {
	t.Helper()
	d, w := newTestDaemon(t)
	now := time.Now().Add(-10 * time.Second)
	discKey, err := d.store.CreateDiscussion(store.Discussion{
		Key: "disc-noaccept-" + agentName, LocalID: "noaccept-" + agentName, Title: "NoAccept",
		ProjectID: w.ProjectID, WorkspaceID: w.ID, Host: "me", CreatedAt: now,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID: "mb_noaccept_" + agentName, Discussion: discKey, Name: "Bot", Agent: agentName,
		WorkspaceID: w.ID, Owner: "me", CreatedAt: now,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	stub := &sendStubTerm{
		running:    true,
		bracketed:  true,
		lastInput:  now,
		agentState: host.AgentState{Status: agent.StatusIdle, At: now},
	}
	s := &session{ID: "t_noaccept_" + agentName, Terminal: stub, agent: agentName, runGen: 1, CreatedAt: now}
	d.mu.Lock()
	d.terms[s.ID] = s
	d.mu.Unlock()

	_, x, _, err := d.store.PostMessage(store.PostInput{
		Discussion: discKey,
		Body:       body,
		Target:     mid,
		ExecID:     "x_noaccept_" + agentName,
		At:         now,
	})
	if err != nil || x == nil {
		t.Fatalf("PostMessage: %v", err)
	}
	taskID := "k_noaccept_" + agentName
	if _, _, err := d.store.ClaimExecution(store.ClaimInput{
		Exec:   x.ID,
		TaskID: taskID,
		At:     now,
		Render: func(store.ContextSource) (string, []store.ContextEnd) { return body, nil },
	}); err != nil {
		t.Fatalf("ClaimExecution: %v", err)
	}
	tk := store.Task{
		ID: taskID, DiscussionID: discKey, WorkspaceID: w.ID, Worker: s.ID, Agent: agentName,
		Status: store.TaskRunning, CreatedAt: now,
	}
	if err := d.store.BindWorker(x.ID, tk); err != nil {
		t.Fatalf("BindWorker: %v", err)
	}
	if err := d.store.AddMessage(store.Message{
		ID:        "m_noaccept_" + agentName,
		TaskID:    taskID,
		Kind:      store.MsgKindNativePrompt,
		Body:      body,
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	curExec, err := d.store.ActiveExecutionForTask(taskID)
	if err != nil {
		t.Fatalf("ActiveExecutionForTask: %v", err)
	}
	return d, s, stub, tk, curExec
}

// 回归守卫：PTY deliver 注入后若终端持续空闲且空输入框、无任何忙碌/Hook/日志推进，
// 看门狗必须先自动重投精确 1 次；若重投后仍未接单则快速中止该讨论轮次（保留活终端方便重试），绝不静默卡死。
func TestDeliverNoAcceptWatchdogRetriesOnceThenFailsDiscussionRound(t *testing.T) {
	setFastDeliverConfirmDelay(t, 15*time.Millisecond)
	setFastDeliverNoAcceptDelay(t, 35*time.Millisecond)

	d, s, stub, tk, x := setupDeliverDiscussionFixture(t, "antigravity", "回填一下")
	stub.SetScreen(emptyScreenFor("antigravity"))

	d.deliver(s.ID)

	waitFor(t, "no-accept watchdog retries once then aborts stalled round", func() bool {
		return d.deliverNoAcceptFailed.Load() == 1
	})
	if got := d.deliverNoAcceptRetried.Load(); got != 1 {
		t.Fatalf("deliverNoAcceptRetried = %d, want 1", got)
	}
	injects := stub.snapshotInjects()
	if len(injects) != 4 {
		t.Fatalf("inject count = %d, want 4 (initial payload+CR + single retry payload+CR)", len(injects))
	}
	wantPayload := "\x1b[200~回填一下\x1b[201~"
	if string(injects[0].data) != wantPayload || string(injects[1].data) != "\r" ||
		string(injects[2].data) != wantPayload || string(injects[3].data) != "\r" {
		t.Fatalf("unexpected inject sequence: %+v", injects)
	}
	exes, err := d.store.Executions(tk.DiscussionID)
	if err != nil || len(exes) == 0 {
		t.Fatalf("Executions: %v (%d)", err, len(exes))
	}
	var settled store.Execution
	for _, item := range exes {
		if item.ID == x.ID {
			settled = item
			break
		}
	}
	if settled.State != store.ExecInterrupted || settled.Reason != deliverNoAcceptReason {
		t.Fatalf("settled execution = (state=%q, reason=%q), want (%q, %q)", settled.State, settled.Reason, store.ExecInterrupted, deliverNoAcceptReason)
	}
	// 额外等待确认绝不会再循环重投
	time.Sleep(80 * time.Millisecond)
	if got := len(stub.snapshotInjects()); got != 4 {
		t.Fatalf("inject count grew after abort = %d, want 4", got)
	}
}

func TestDeliverNoAcceptWatchdogHealsOnSingleRetry(t *testing.T) {
	setFastDeliverConfirmDelay(t, 15*time.Millisecond)
	setFastDeliverNoAcceptDelay(t, 35*time.Millisecond)

	d, s, stub, tk, x := setupDeliverDiscussionFixture(t, "antigravity", "确认回填")
	stub.SetScreen(emptyScreenFor("antigravity"))

	d.deliver(s.ID)

	// 等待首次自动重投完成，随后模拟 Agent 正常接单进入工作态
	waitFor(t, "single retry fired", func() bool {
		return d.deliverNoAcceptRetried.Load() == 1
	})
	s.noteBusy(time.Now())
	stub.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})

	time.Sleep(120 * time.Millisecond)
	if got := d.deliverNoAcceptFailed.Load(); got != 0 {
		t.Fatalf("deliverNoAcceptFailed = %d, want 0 after retry accepted", got)
	}
	if cur, err := d.store.ActiveExecutionForTask(tk.ID); err != nil || cur.ID != x.ID || cur.State != store.ExecRunning {
		t.Fatalf("execution after healed retry = (%+v, %v), want running %s", cur, err, x.ID)
	}
}

func TestDeliverNoAcceptWatchdogFailClosedGuards(t *testing.T) {
	setFastDeliverConfirmDelay(t, 15*time.Millisecond)
	setFastDeliverNoAcceptDelay(t, 35*time.Millisecond)

	cases := []struct {
		name  string
		setup func(t *testing.T, d *Daemon, s *session, stub *sendStubTerm, tk store.Task, x store.Execution)
	}{
		{
			name: "busy_advanced",
			setup: func(t *testing.T, d *Daemon, s *session, stub *sendStubTerm, tk store.Task, x store.Execution) {
				s.noteBusy(time.Now())
			},
		},
		{
			name: "hook_seq_advanced",
			setup: func(t *testing.T, d *Daemon, s *session, stub *sendStubTerm, tk store.Task, x store.Execution) {
				s.mu.Lock()
				s.hookSeq++
				s.mu.Unlock()
			},
		},
		{
			name: "fast_turn_agent_at_advanced",
			setup: func(t *testing.T, d *Daemon, s *session, stub *sendStubTerm, tk store.Task, x store.Execution) {
				stub.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", At: time.Now().Add(time.Second)})
			},
		},
		{
			name: "transcript_grew",
			setup: func(t *testing.T, d *Daemon, s *session, stub *sendStubTerm, tk store.Task, x store.Execution) {
				tp := filepath.Join(t.TempDir(), "transcript.jsonl")
				if err := os.WriteFile(tp, []byte("{\"step\":1}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := d.store.SaveExecTraceAnchor(x.ID, "antigravity", "sid-1", tp, 0, time.Now()); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "user_typed",
			setup: func(t *testing.T, d *Daemon, s *session, stub *sendStubTerm, tk store.Task, x store.Execution) {
				s.noteUserTyping(time.Now())
			},
		},
		{
			name: "message_already_read",
			setup: func(t *testing.T, d *Daemon, s *session, stub *sendStubTerm, tk store.Task, x store.Execution) {
				if err := d.store.MarkRead([]string{"m_noaccept_antigravity"}, time.Now()); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, s, stub, tk, x := setupDeliverDiscussionFixture(t, "antigravity", "确认回填")
			stub.SetScreen(emptyScreenFor("antigravity"))
			// 同步挂载到首次 \r 注入回调，避免高负载 -race 下定时器抢跑导致测试抖动
			var once sync.Once
			stub.onInject = func(b []byte) error {
				if string(b) == "\r" {
					once.Do(func() {
						tc.setup(t, d, s, stub, tk, x)
					})
				}
				return nil
			}
			d.deliver(s.ID)

			time.Sleep(110 * time.Millisecond)
			if got := d.deliverNoAcceptRetried.Load(); got != 0 {
				t.Fatalf("deliverNoAcceptRetried = %d, want 0", got)
			}
			if got := d.deliverNoAcceptFailed.Load(); got != 0 {
				t.Fatalf("deliverNoAcceptFailed = %d, want 0", got)
			}
			if got := len(stub.snapshotInjects()); got != 2 {
				t.Fatalf("injects = %d, want 2", got)
			}
		})
	}
}

func TestDeliverNoAcceptWatchdogResumeMultiAgentAndConcurrentClose(t *testing.T) {
	t.Run("resume_blank_status_and_claude_placeholder", func(t *testing.T) {
		setFastDeliverConfirmDelay(t, 15*time.Millisecond)
		setFastDeliverNoAcceptDelay(t, 35*time.Millisecond)

		d, s, stub, _, _ := setupDeliverDiscussionFixture(t, "claude", "继续排查")
		// 模拟 --resume 懒恢复期间 st.Status == "" 且底部显示默认占位文案
		stub.SetAgent(host.AgentState{Status: "", At: time.Now().Add(-10 * time.Second)})
		stub.SetScreen([]string{
			"──────────────────────────────",
			`❯ Try "fix lint errors"`,
			"──────────────────────────────",
		})
		d.deliver(s.ID)

		waitFor(t, "claude --resume watchdog retries once then aborts", func() bool {
			return d.deliverNoAcceptFailed.Load() == 1
		})
		if got := d.deliverNoAcceptRetried.Load(); got != 1 {
			t.Fatalf("deliverNoAcceptRetried = %d, want 1", got)
		}
	})

	t.Run("non_discussion_worker_unmarks_nudged_after_retry_failure", func(t *testing.T) {
		setFastDeliverConfirmDelay(t, 15*time.Millisecond)
		setFastDeliverNoAcceptDelay(t, 35*time.Millisecond)

		d, s, stub, tk := setupDeliverWorkerFixture(t, "antigravity", "回填任务")
		stub.SetScreen(emptyScreenFor("antigravity"))
		d.deliver(s.ID)

		waitFor(t, "non-discussion watchdog unmarks nudged after retry failure", func() bool {
			return d.deliverNoAcceptFailed.Load() == 1
		})
		unread, err := d.store.Inbox(store.Inbox{TaskID: tk.ID, Unread: true, Unnudged: true})
		if err != nil || len(unread) != 1 {
			t.Fatalf("expected non-discussion message unmarked unnudged, got len=%d err=%v", len(unread), err)
		}
	})

	t.Run("concurrent_closeAll_during_no_accept_retry_no_race", func(t *testing.T) {
		setFastDeliverConfirmDelay(t, 10*time.Millisecond)
		setFastDeliverNoAcceptDelay(t, 20*time.Millisecond)

		for round := range 6 {
			d, s, stub, _, _ := setupDeliverDiscussionFixture(t, "antigravity", fmt.Sprintf("回填并发-%d", round))
			stub.SetScreen(emptyScreenFor("antigravity"))
			d.deliver(s.ID)
			time.Sleep(time.Duration(20+round*15) * time.Millisecond)
			d.closeAll()
		}
	})
}
