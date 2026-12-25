package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

type sendWriteRecord struct {
	data []byte
	at   time.Time
}

type sendStubTerm struct {
	host.Terminal
	mu         sync.Mutex
	running    bool
	bracketed  bool
	cursorApp  bool
	screen     []string
	agentState host.AgentState
	lastInput  time.Time
	writes     []sendWriteRecord
	injects    []sendWriteRecord
	onSend     func(ctx context.Context, data []byte) error
	onInject   func(data []byte) error
}

func (t *sendStubTerm) Running() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running
}

func (t *sendStubTerm) SetRunning(v bool) {
	t.mu.Lock()
	t.running = v
	t.mu.Unlock()
}

func (t *sendStubTerm) ExitCode() int        { return 0 }
func (t *sendStubTerm) Foreground() int      { return 0 }
func (t *sendStubTerm) CursorKeysApp() bool  { return t.cursorApp }
func (t *sendStubTerm) BracketedPaste() bool { return t.bracketed }

func (t *sendStubTerm) Screen() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.screen) == 0 {
		return nil
	}
	out := make([]string, len(t.screen))
	copy(out, t.screen)
	return out
}

func (t *sendStubTerm) SetScreen(lines []string) {
	t.mu.Lock()
	t.screen = append([]string(nil), lines...)
	t.mu.Unlock()
}

func (t *sendStubTerm) LastOutput() time.Time { return time.Time{} }
func (t *sendStubTerm) Close(time.Duration)   {}

func (t *sendStubTerm) LastInput() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastInput
}

func (t *sendStubTerm) Agent() host.AgentState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.agentState
}

func (t *sendStubTerm) SetAgent(s host.AgentState) {
	t.mu.Lock()
	t.agentState = s
	t.mu.Unlock()
}

func (t *sendStubTerm) Send(data []byte) error {
	return t.SendContext(context.Background(), data)
}

func (t *sendStubTerm) SendContext(ctx context.Context, data []byte) error {
	if t.onSend != nil {
		if err := t.onSend(ctx, data); err != nil {
			return err
		}
	}
	t.mu.Lock()
	t.writes = append(t.writes, sendWriteRecord{data: append([]byte(nil), data...), at: time.Now()})
	t.lastInput = time.Now()
	t.mu.Unlock()
	return nil
}

func (t *sendStubTerm) Inject(data []byte) error {
	t.mu.Lock()
	fn := t.onInject
	t.mu.Unlock()
	if fn != nil {
		if err := fn(data); err != nil {
			return err
		}
	}
	t.mu.Lock()
	t.injects = append(t.injects, sendWriteRecord{data: append([]byte(nil), data...), at: time.Now()})
	t.mu.Unlock()
	return nil
}

func (t *sendStubTerm) snapshotWrites() []sendWriteRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]sendWriteRecord, len(t.writes))
	copy(out, t.writes)
	return out
}

func (t *sendStubTerm) snapshotInjects() []sendWriteRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]sendWriteRecord, len(t.injects))
	copy(out, t.injects)
	return out
}

func newSendStubDaemon(t *testing.T, id, agentName string, bracketed bool) (*Daemon, *sendStubTerm) {
	t.Helper()
	stub := &sendStubTerm{
		running:   true,
		bracketed: bracketed,
	}
	d := &Daemon{
		instanceID: "send-test",
		terms: map[string]*session{
			id: {
				ID:       id,
				Terminal: stub,
				agent:    agentName,
				runGen:   1,
			},
		},
	}
	t.Cleanup(d.desktop.shutdown)
	return d, stub
}

func TestTerminalSendPolicyShellCodexAndClaude(t *testing.T) {
	t.Run("shell and vim preserve raw single-line bytes and never auto-enter", func(t *testing.T) {
		d, stub := newSendStubDaemon(t, "t_shell", "", true)
		raw, _ := json.Marshal(terminalSendParams{Terminal: "t_shell", Text: ":wq", Enter: false})
		if _, err := d.terminalSend(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
		writes := stub.snapshotWrites()
		if len(writes) != 1 || string(writes[0].data) != ":wq" {
			t.Fatalf("shell writes = %+v, want exact raw \":wq\" without CR or bracketed paste", writes)
		}

		// 多行文本在开启括号粘贴时依然防逐行误执行
		rawMulti, _ := json.Marshal(terminalSendParams{Terminal: "t_shell", Text: "echo 1\necho 2", Enter: false})
		if _, err := d.terminalSend(context.Background(), rawMulti); err != nil {
			t.Fatal(err)
		}
		writes = stub.snapshotWrites()
		if len(writes) != 2 || string(writes[1].data) != "\x1b[200~echo 1\necho 2\x1b[201~" {
			t.Fatalf("shell multiline writes = %q, want bracketed paste", string(writes[1].data))
		}
	})

	t.Run("codex wraps single-line multi-char in bracketed paste but keeps single-char raw", func(t *testing.T) {
		d, stub := newSendStubDaemon(t, "t_codex", "codex", true)
		raw, _ := json.Marshal(terminalSendParams{Terminal: "t_codex", Text: "fix bug", Enter: true})
		if _, err := d.terminalSend(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
		writes := stub.snapshotWrites()
		if len(writes) != 2 {
			t.Fatalf("writes len = %d, want 2 (paste + CR)", len(writes))
		}
		if string(writes[0].data) != "\x1b[200~fix bug\x1b[201~" || string(writes[1].data) != "\r" {
			t.Fatalf("codex writes = [%q, %q], want bracketed paste then CR", writes[0].data, writes[1].data)
		}
		if gap := writes[1].at.Sub(writes[0].at); gap < 100*time.Millisecond {
			t.Fatalf("codex enter gap = %v, want >= 100ms", gap)
		}

		// 确认菜单单字符保持裸写
		rawSingle, _ := json.Marshal(terminalSendParams{Terminal: "t_codex", Text: "y", Enter: false})
		if _, err := d.terminalSend(context.Background(), rawSingle); err != nil {
			t.Fatal(err)
		}
		writes = stub.snapshotWrites()
		if string(writes[2].data) != "y" {
			t.Fatalf("codex single-char write = %q, want raw \"y\"", writes[2].data)
		}
	})

	t.Run("claude slash command waits 300ms before CR", func(t *testing.T) {
		d, stub := newSendStubDaemon(t, "t_claude", "claude", true)
		raw, _ := json.Marshal(terminalSendParams{Terminal: "t_claude", Text: "/compact", Enter: true})
		if _, err := d.terminalSend(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
		writes := stub.snapshotWrites()
		if len(writes) != 2 {
			t.Fatalf("writes len = %d, want 2", len(writes))
		}
		if string(writes[0].data) != "\x1b[200~/compact\x1b[201~" || string(writes[1].data) != "\r" {
			t.Fatalf("claude writes = [%q, %q]", writes[0].data, writes[1].data)
		}
		if gap := writes[1].at.Sub(writes[0].at); gap < 270*time.Millisecond {
			t.Fatalf("claude /compact enter gap = %v, want >= 270ms (300ms policy)", gap)
		}
	})
}

func TestTerminalSendRequestIDDedupAndConcurrency(t *testing.T) {
	d, stub := newSendStubDaemon(t, "t_dedup", "codex", true)

	// 1. 同 requestId 重发只注入 1 次，第二次返回 deduplicated: true
	raw1, _ := json.Marshal(terminalSendParams{
		Terminal:  "t_dedup",
		Text:      "run tests",
		Enter:     true,
		RequestID: "req-abc",
	})
	res1, err := d.terminalSend(context.Background(), raw1)
	if err != nil {
		t.Fatal(err)
	}
	if m := res1.(map[string]any); m["sent"] != true || m["deduplicated"] != nil {
		t.Fatalf("first response = %+v", m)
	}
	res2, err := d.terminalSend(context.Background(), raw1)
	if err != nil {
		t.Fatal(err)
	}
	if m := res2.(map[string]any); m["sent"] != true || m["deduplicated"] != true {
		t.Fatalf("second response = %+v, want deduplicated: true", m)
	}
	if got := len(stub.snapshotWrites()); got != 2 {
		t.Fatalf("writes after duplicate requestId = %d, want 2 (1 paste + 1 CR)", got)
	}

	// 2. 不同 requestId 正常注入
	raw2, _ := json.Marshal(terminalSendParams{
		Terminal:  "t_dedup",
		Text:      "run tests",
		Enter:     false,
		RequestID: "req-def",
	})
	if _, err := d.terminalSend(context.Background(), raw2); err != nil {
		t.Fatal(err)
	}
	if got := len(stub.snapshotWrites()); got != 3 {
		t.Fatalf("writes after new requestId = %d, want 3", got)
	}

	// 3. 不带 requestId 的老客户端行为 100% 不变：连续发送相同文本每次都写入
	rawLegacy, _ := json.Marshal(terminalSendParams{Terminal: "t_dedup", Text: "ok", Enter: false})
	if _, err := d.terminalSend(context.Background(), rawLegacy); err != nil {
		t.Fatal(err)
	}
	if _, err := d.terminalSend(context.Background(), rawLegacy); err != nil {
		t.Fatal(err)
	}
	if got := len(stub.snapshotWrites()); got != 5 {
		t.Fatalf("writes after two legacy sends = %d, want 5", got)
	}

	// 4. 并发同 requestId 只注入 1 次
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	rawConc, _ := json.Marshal(terminalSendParams{
		Terminal:  "t_dedup",
		Text:      "parallel",
		Enter:     true,
		RequestID: "req-conc",
	})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.terminalSend(context.Background(), rawConc); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent send err: %v", err)
	}
	if got := len(stub.snapshotWrites()); got != 7 {
		t.Fatalf("writes after 8 concurrent identical requestIds = %d, want 7 (5 + 2)", got)
	}

	// 5. 超长 requestId 拒绝
	rawLong, _ := json.Marshal(terminalSendParams{
		Terminal:  "t_dedup",
		Text:      "x",
		RequestID: strings.Repeat("a", agent.MaxSendRequestIDLen+1),
	})
	if _, err := d.terminalSend(context.Background(), rawLong); err == nil {
		t.Fatal("expected error for overlong requestId")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("unexpected error for overlong requestId: %v", err)
		}
	}

	// 6. 同 requestId 复用于不同载荷必须返回 conflict，不得静默吞掉新指令（P2-2）
	rawConflict, _ := json.Marshal(terminalSendParams{
		Terminal:  "t_dedup",
		Text:      "different command",
		Enter:     true,
		RequestID: "req-abc",
	})
	if _, err := d.terminalSend(context.Background(), rawConflict); err == nil {
		t.Fatal("expected conflict error when reusing requestId with different payload")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
			t.Fatalf("unexpected error for requestId payload conflict: %v", err)
		}
	}

	// 7. 首次写入失败时不污染缓存，重试同 requestId 可成功
	failOnce := true
	stub.onSend = func(_ context.Context, _ []byte) error {
		if failOnce {
			failOnce = false
			return errors.New("temporary write error")
		}
		return nil
	}
	rawRetry, _ := json.Marshal(terminalSendParams{
		Terminal:  "t_dedup",
		Text:      "retry-me",
		Enter:     false,
		RequestID: "req-retry",
	})
	if _, err := d.terminalSend(context.Background(), rawRetry); err == nil {
		t.Fatal("expected first send to fail")
	}
	if res, err := d.terminalSend(context.Background(), rawRetry); err != nil {
		t.Fatalf("retry after failed send should succeed, got %v", err)
	} else if m := res.(map[string]any); m["deduplicated"] != nil {
		t.Fatalf("retry after failure must not be marked deduplicated: %+v", m)
	}

	// 8. 写阻塞或回车等待时响应 ctx 取消并及时释放 inflight 占位，后续同 requestId 重试可成功（P1-3）
	stub.onSend = func(ctx context.Context, _ []byte) error {
		<-ctx.Done()
		return ctx.Err()
	}
	rawBlock, _ := json.Marshal(terminalSendParams{
		Terminal:  "t_dedup",
		Text:      "blocked-send",
		Enter:     true,
		RequestID: "req-block",
	})
	cancelCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := d.terminalSend(cancelCtx, rawBlock); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked terminalSend err = %v, want DeadlineExceeded", err)
	}
	stub.onSend = nil
	if res, err := d.terminalSend(context.Background(), rawBlock); err != nil {
		t.Fatalf("retry after timed-out blocked send should succeed, got %v", err)
	} else if m := res.(map[string]any); m["deduplicated"] != nil {
		t.Fatalf("retry after cancelled write must not be deduplicated: %+v", m)
	}
}

func TestLarkCompactSessionUsesUnifiedPolicy(t *testing.T) {
	d, w := newTestDaemon(t)
	now := time.Now()
	discKey, err := d.store.CreateDiscussion(store.Discussion{
		Key: "disc-compact", LocalID: "compact", Title: "Compact",
		ProjectID: w.ProjectID, WorkspaceID: w.ID, Host: "me", CreatedAt: now,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID: "mb_compact", Discussion: discKey, Name: "ClaudeBot", Agent: "claude",
		WorkspaceID: w.ID, Owner: "me", CreatedAt: now,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	stub := &sendStubTerm{
		running:    true,
		bracketed:  true,
		agentState: host.AgentState{Status: agent.StatusIdle, At: now},
	}
	s := &session{ID: "t_compact", Terminal: stub, agent: "claude", runGen: 1}
	d.mu.Lock()
	d.terms[s.ID] = s
	d.mu.Unlock()
	_, xBind, _, err := d.store.PostMessage(store.PostInput{
		Discussion: discKey,
		Body:       "init",
		Target:     mid,
		ExecID:     "x_compact_init",
		At:         now,
	})
	if err != nil || xBind == nil {
		t.Fatalf("PostMessage: %v", err)
	}
	if _, _, err := d.store.ClaimExecution(store.ClaimInput{
		Exec:   xBind.ID,
		TaskID: "k_compact",
		At:     now,
		Render: func(store.ContextSource) (string, []store.ContextEnd) { return "ctx", nil },
	}); err != nil {
		t.Fatalf("ClaimExecution: %v", err)
	}
	if err := d.store.BindWorker(xBind.ID, store.Task{
		ID: "k_compact", WorkspaceID: w.ID, Worker: s.ID, Agent: "claude",
		DiscussionID: discKey, Status: store.TaskRunning, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.FinishExecution(store.FinishInput{
		RoundCheck: store.RoundCheck{TaskID: "k_compact", Exec: xBind.ID, Worker: s.ID},
		Body:       "done",
		Summary:    "done",
		TaskMsg:    store.Message{ID: "m_compact_done", TaskID: "k_compact", Kind: "done", Body: "done", Outcome: store.TaskDone, CreatedAt: now.Add(time.Second)},
		At:         now.Add(time.Second),
		SkipAck:    true,
	}); err != nil {
		t.Fatal(err)
	}

	b := store.LarkBinding{DiscussionKey: discKey, MemberID: mid}
	if err := (larkHost{d}).CompactSession(b, "focus\non   auth"); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	injects := stub.snapshotInjects()
	if len(injects) != 2 {
		t.Fatalf("injects len = %d, want 2", len(injects))
	}
	if string(injects[0].data) != "\x1b[200~/compact focus on auth\x1b[201~" || string(injects[1].data) != "\r" {
		t.Fatalf("CompactSession injects = [%q, %q]", injects[0].data, injects[1].data)
	}
	if gap := injects[1].at.Sub(injects[0].at); gap < 270*time.Millisecond {
		t.Fatalf("Claude CompactSession gap = %v, want >= 270ms (300ms policy)", gap)
	}

	// P2-4 回归守卫：300ms 睡眠期间收到软停或进入 StatusWaiting，唤醒后不得补发 \r
	for _, tc := range []struct {
		name   string
		mutate func()
	}{
		{"softStop", func() { s.noteSoftStop() }},
		{"interrupt", func() { s.noteInterrupt(time.Now()) }},
		{"statusWaiting", func() { stub.SetAgent(host.AgentState{Status: agent.StatusWaiting, At: time.Now()}) }},
	} {
		t.Run("abort_on_"+tc.name, func(t *testing.T) {
			stub.SetAgent(host.AgentState{Status: agent.StatusIdle, At: time.Now()})
			before := len(stub.snapshotInjects())
			go func() {
				time.Sleep(60 * time.Millisecond)
				tc.mutate()
			}()
			err := (larkHost{d}).CompactSession(b, "")
			if err == nil {
				t.Fatalf("CompactSession should abort when %s occurred during sleep", tc.name)
			}
			after := stub.snapshotInjects()
			if len(after) != before+1 {
				t.Fatalf("injects delta = %d, want 1 (only command text, no CR)", len(after)-before)
			}
		})
	}
}

// P1-2 回归守卫：终端原地重启换代后（launchTerminalLocked 挂载新 *session），
// 复用同一 terminalId 与同一 requestId 必须重新注入新进程而不被旧代次缓存吞掉。
func TestTerminalRestartClearsSendDedup(t *testing.T) {
	d, w := newTestDaemon(t)
	s1, err := d.startTerminal(w, []string{"/bin/cat"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(terminalSendParams{
		Terminal:  s1.ID,
		Text:      "echo-restart-guard",
		Enter:     true,
		RequestID: "req-restart-1",
	})
	res1, err := d.terminalSend(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if m := res1.(map[string]any); m["deduplicated"] != nil {
		t.Fatalf("first send = %+v", m)
	}
	// 同代次重发命中去重
	resDup, err := d.terminalSend(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if m := resDup.(map[string]any); m["deduplicated"] != true {
		t.Fatalf("same-gen resend = %+v, want deduplicated: true", m)
	}
	// 原地重启换代（复用同一 terminalId，runGen 递增）
	s2, err := d.restartTerminal(context.Background(), s1.ID, 80, 24, time.Second)
	if err != nil {
		t.Fatalf("restartTerminal: %v", err)
	}
	if s2.ID != s1.ID || s2.runGen <= s1.runGen {
		t.Fatalf("restarted session = (id=%s gen=%d), want same id %s and gen > %d", s2.ID, s2.runGen, s1.ID, s1.runGen)
	}
	resAfter, err := d.terminalSend(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if m := resAfter.(map[string]any); m["deduplicated"] != nil {
		t.Fatalf("send after restartTerminal must not hit stale dedup cache: %+v", m)
	}
	waitScreen(t, s2, "echo-restart-guard")
}

func TestDeliverCodexNudgeUsesBracketedPaste(t *testing.T) {
	d, w := newTestDaemon(t)
	now := time.Now().Add(-10 * time.Second)
	stub := &sendStubTerm{
		running:    true,
		bracketed:  true,
		lastInput:  now,
		agentState: host.AgentState{Status: agent.StatusIdle, At: now},
	}
	coord := &session{ID: "t_codex_coord", Terminal: stub, agent: "codex", runGen: 1, CreatedAt: now}
	d.mu.Lock()
	d.terms[coord.ID] = coord
	d.mu.Unlock()

	tk := store.Task{
		ID: "k_codex_nudge", Title: "check", Spec: "check",
		Coordinator: coord.ID, WorkspaceID: w.ID, Worker: "t_worker_done",
		Agent: "codex", Status: store.TaskDone, CreatedAt: now,
	}
	if err := d.store.AddTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddMessage(store.Message{
		ID: "m_codex_done", TaskID: tk.ID, Kind: "done", Body: "ok", Outcome: store.TaskDone, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	d.deliver(coord.ID)
	injects := stub.snapshotInjects()
	if len(injects) != 2 {
		t.Fatalf("deliver injects len = %d, want 2", len(injects))
	}
	wantText := "\x1b[200~Posse: k_codex_nudge finished. Run `posse task inbox` to read.\x1b[201~"
	if string(injects[0].data) != wantText || string(injects[1].data) != "\r" {
		t.Fatalf("deliver injects = [%q, %q], want [%q, \"\\r\"]", injects[0].data, injects[1].data, wantText)
	}
	if gap := injects[1].at.Sub(injects[0].at); gap < 130*time.Millisecond {
		t.Fatalf("deliver gap = %v, want >= 130ms (150ms nudge policy)", gap)
	}
}
