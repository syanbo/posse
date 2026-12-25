package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/store"
)

func setFastDeliverConfirmDelay(t *testing.T, d time.Duration) {
	t.Helper()
	prev := deliverConfirmDelay
	deliverConfirmDelay = d
	t.Cleanup(func() { deliverConfirmDelay = prev })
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
			if string(data) == "\r" && crCalls.Add(1) == 2 {
				select {
				case resendFailed <- struct{}{}:
				default:
				}
				return errors.New("pty write failed")
			}
			return nil
		}
		stub.mu.Unlock()

		d.deliver(s.ID)
		// 清掉首次 markOSCTurnBegun 以便准确观测补发失败后的回滚
		s.restoreOSCTurn(false)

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
	setFastDeliverConfirmDelay(t, 60*time.Millisecond)
	const prompt = "check deliver confirm guards"

	cases := []struct {
		name      string
		agent     string
		initScr   []string
		duringWin func(d *Daemon, s *session, stub *sendStubTerm, tk store.Task)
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
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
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
			name:    "unrelated_user_draft",
			agent:   "claude",
			initScr: pendingScreenFor("claude", "user typed something else"),
		},
		{
			name:    "soft_stop_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.noteSoftStop()
			},
		},
		{
			name:    "interrupt_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.noteInterrupt(time.Now())
			},
		},
		{
			name:    "status_waiting_during_window",
			agent:   "codex",
			initScr: pendingScreenFor("codex", prompt),
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetAgent(host.AgentState{Status: agent.StatusWaiting, At: time.Now()})
			},
		},
		{
			name:    "status_exited_during_window",
			agent:   "codex",
			initScr: pendingScreenFor("codex", prompt),
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetAgent(host.AgentState{Status: agent.StatusExited, At: time.Now()})
			},
		},
		{
			name:    "stop_failure_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "StopFailure", At: time.Now().Add(time.Millisecond)})
			},
		},
		{
			name:    "user_input_via_send_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				_ = stub.Send([]byte("x"))
			},
		},
		{
			name:    "user_typing_flag_during_window",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
				s.noteUserTyping(time.Now())
			},
		},
		{
			name:    "session_restarted_new_runGen",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(d *Daemon, s *session, stub *sendStubTerm, _ store.Task) {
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
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.Task) {
				stub.SetRunning(false)
			},
		},
		{
			name:    "worker_task_finished",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(d *Daemon, _ *session, _ *sendStubTerm, tk store.Task) {
				_, _ = d.store.FinishTask(tk.ID, store.TaskDone, "done", "", time.Now())
			},
		},
		{
			name:    "daemon_stopping",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(d *Daemon, _ *session, _ *sendStubTerm, _ store.Task) {
				d.stopping.Store(true)
			},
		},
		{
			name:    "session_closed_cancels_timer",
			agent:   "claude",
			initScr: pendingScreenFor("claude", prompt),
			duringWin: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.Task) {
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

			d.deliver(s.ID)
			if got := len(stub.snapshotInjects()); got != 2 {
				t.Fatalf("initial injects = %d, want 2", got)
			}
			if tc.duringWin != nil {
				tc.duringWin(d, s, stub, tk)
			}
			time.Sleep(140 * time.Millisecond)
			if got := len(stub.snapshotInjects()); got != 2 {
				t.Fatalf("injects after confirm window = %d, want 2 (must not resend CR)", got)
			}
			if d.deliverConfirmResent.Load() != 0 {
				t.Fatalf("deliverConfirmResent = %d, want 0", d.deliverConfirmResent.Load())
			}
		})
	}
}

func TestCompactSessionConfirmSingleCRAndGuards(t *testing.T) {
	setFastDeliverConfirmDelay(t, 50*time.Millisecond)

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
		time.Sleep(130 * time.Millisecond)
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
			time.Sleep(120 * time.Millisecond)
			if got := len(stub.snapshotInjects()); got != 3 {
				t.Fatalf("injects = %d, want 3", got)
			}
		})
	}

	guardCases := []struct {
		name      string
		initScr   []string
		duringWin func(d *Daemon, s *session, stub *sendStubTerm, b store.LarkBinding, mid string)
	}{
		{
			name:    "already_submitted_empty_prompt",
			initScr: emptyScreenFor("claude"),
		},
		{
			name:    "status_working",
			initScr: pendingScreenFor("claude", "/compact"),
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.LarkBinding, _ string) {
				stub.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
			},
		},
		{
			name:    "soft_stop",
			initScr: pendingScreenFor("claude", "/compact"),
			duringWin: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.LarkBinding, _ string) {
				s.noteSoftStop()
			},
		},
		{
			name:    "interrupt",
			initScr: pendingScreenFor("claude", "/compact"),
			duringWin: func(_ *Daemon, s *session, _ *sendStubTerm, _ store.LarkBinding, _ string) {
				s.noteInterrupt(time.Now())
			},
		},
		{
			name:    "status_waiting",
			initScr: pendingScreenFor("claude", "/compact"),
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.LarkBinding, _ string) {
				stub.SetAgent(host.AgentState{Status: agent.StatusWaiting, At: time.Now()})
			},
		},
		{
			name:    "user_input",
			initScr: pendingScreenFor("claude", "/compact"),
			duringWin: func(_ *Daemon, _ *session, stub *sendStubTerm, _ store.LarkBinding, _ string) {
				_ = stub.Send([]byte("a"))
			},
		},
		{
			name:    "runGen_replaced",
			initScr: pendingScreenFor("claude", "/compact"),
			duringWin: func(d *Daemon, s *session, stub *sendStubTerm, _ store.LarkBinding, _ string) {
				d.mu.Lock()
				d.terms[s.ID] = &session{ID: s.ID, Terminal: stub, agent: s.agent, runGen: s.runGen + 1}
				d.mu.Unlock()
			},
		},
		{
			name:    "new_queued_round",
			initScr: pendingScreenFor("claude", "/compact"),
			duringWin: func(d *Daemon, _ *session, _ *sendStubTerm, b store.LarkBinding, mid string) {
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
			d, s, stub, b, mid := setupCompactFixture(t, "claude")
			stub.SetScreen(tc.initScr)

			if err := (larkHost{d}).CompactSession(b, ""); err != nil {
				t.Fatalf("CompactSession: %v", err)
			}
			if tc.duringWin != nil {
				tc.duringWin(d, s, stub, b, mid)
			}
			time.Sleep(130 * time.Millisecond)
			if got := len(stub.snapshotInjects()); got != 2 {
				t.Fatalf("injects after confirm window = %d, want 2 (must not resend CR)", got)
			}
			if d.deliverConfirmResent.Load() != 0 {
				t.Fatalf("deliverConfirmResent = %d, want 0", d.deliverConfirmResent.Load())
			}
		})
	}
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
