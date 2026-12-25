package daemon

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/procmem"
	"posse/internal/store"
	"posse/internal/usage"
)

// agy 不写终端标题：会话按它持有的 presence 锁认，标题读它自己起的，posse 起的标题不被覆盖。
func TestSyncAntigravity(t *testing.T) {
	d, w := newTestDaemon(t)
	home := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: home}
	base := history.AntigravityBase(home)
	const sid = "ce5e30fa-8b92-42ae-8769-e19e80bdc9da"
	if err := os.MkdirAll(filepath.Join(base, "presence"), 0o755); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(base, "presence", sid+".lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(base, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, title text NOT NULL DEFAULT "")`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// 经叫 agy 的符号链接运行的 sleep 冒充 agy（复制系统程序会被签名检查杀掉），把锁开在标准输入上
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.Symlink("/bin/sleep", bin); err != nil {
		t.Fatal(err)
	}
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec " + bin + " 30 < " + lock}, "antigravity", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if found, _ := agent.OfProcess(s.Foreground()); found == "antigravity" {
			break
		}
		if time.Now().After(deadline) {
			found, args := agent.OfProcess(s.Foreground())
			t.Fatalf("fake agy never reached the foreground: %q %q running=%v", found, args, s.Running())
		}
		time.Sleep(20 * time.Millisecond)
	}

	d.syncAntigravity(s)
	dirs, err := d.store.AntigravitySessionDirs(t.Context())
	if err != nil || dirs[sid] != resolvePath(w.Path) {
		t.Fatalf("bound conversation directory = %q, %v", dirs[sid], err)
	}
	if st := s.Agent(); st.SessionID != sid || st.Title != "" {
		t.Fatalf("before agy titles the session: %+v", st)
	}
	if got := (mobileHost{d: d}).TerminalSessionID(s.ID); got != sid {
		t.Fatalf("current session not eligible for mobile input: %q", got)
	}

	db, err = sql.Open("sqlite", filepath.Join(base, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, 'Review Flutter Commit')`, sid); err != nil {
		t.Fatal(err)
	}
	d.syncAntigravity(s)
	if st := s.Agent(); st.Title != "Review Flutter Commit" {
		t.Fatalf("native title not shown: %+v", st)
	}
	if info := d.terminalInfo(s); info.AgentState == nil || info.AgentState.Title != "Review Flutter Commit" {
		t.Fatalf("terminal info: %+v", info.AgentState)
	}

	s.SetTitle("1120｜docs｜renamed", sid, false)
	d.syncAntigravity(s)
	if st := s.Agent(); st.Title != "1120｜docs｜renamed" {
		t.Fatalf("unchanged native title overwrote Posse title: %+v", st)
	}
	if _, err := db.Exec(`UPDATE conversation_summaries SET title = 'Something Else'`); err != nil {
		t.Fatal(err)
	}
	d.syncAntigravity(s)
	if st := s.Agent(); st.Title != "Something Else" {
		t.Fatalf("native rename not shown: %+v", st)
	}

	d.usage.store = usage.Open(d.cfg.Home)
	now := time.Now()
	reset := now.Add(time.Hour).Truncate(time.Second)
	d.usage.store.Update(usage.Usage{Agent: "antigravity", UpdatedAt: now.Add(-time.Minute).UnixMilli(),
		Windows: []usage.Window{{QuotaID: "gemini-weekly", Name: "Gemini", Percent: 10, ResetsAt: reset.UnixMilli()}}})
	path := filepath.Join(base, "brain", sid, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"PLANNER_RESPONSE","input_tokens":1000}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := func(at time.Time, session, title string, current map[string]any) {
		t.Helper()
		call(t, d.antigravityStatusline, map[string]any{"terminal": s.ID, "at": at, "payload": map[string]any{
			"product": "antigravity", "conversation_id": session, "conversation_title": title,
			"transcript_path": filepath.Join(home, ".gemini", "antigravity", "brain", session, ".system_generated", "logs", "transcript.jsonl"),
			"context_window":  map[string]any{"context_window_size": 1_048_576, "used_percentage": 19.7, "current_usage": current},
			"model":           map[string]any{"id": "gemini-4-neon-high", "display_name": "Gemini 4 Neon"},
			"plan_tier":       "Google AI Ultra",
			"email":           "alice@gmail.com",
			"quota":           map[string]any{"gemini-weekly": map[string]any{"remaining_fraction": 0.75, "reset_time": reset.Format(time.RFC3339)}},
		}})
	}
	report(now, sid, "From status line", map[string]any{"input_tokens": 1_000, "cache_read_input_tokens": 2_000})
	report(now.Add(-time.Second), sid, "Late status line", nil)
	report(now.Add(time.Millisecond), "66fedceb-d0b4-48ef-af10-c6f3adac9977", "Wrong session", nil)
	d.syncAntigravity(s)
	if st := s.Agent(); st.SessionID != sid || st.Title != "From status line" || st.TranscriptPath != path {
		t.Fatalf("status line binding: %+v", st)
	}
	if err := d.saveResumeErr(s, false); err != nil {
		t.Fatal(err)
	}
	if saved, err := d.store.TerminalResume(s.ID); err != nil || saved.Model != "gemini-4-neon" || saved.Effort != "high" {
		t.Fatalf("antigravity status line model not persisted: %+v, %v", saved, err)
	}
	if c, ok := history.ReadReportedContext(d.cfg.Home, "antigravity", sid, path); !ok || c.Used != 3000 || c.Percent() != 20 || c.Window != 1048576 {
		t.Fatalf("status line context: %+v, %v", c, ok)
	}
	if u := d.usage.store.List(now)[0]; u.Account != "alice@gmail.com" || u.Plan != "Google AI Ultra" || u.Windows[0].Percent != 25 || u.Windows[0].Name != "Gemini" {
		t.Fatalf("status line quota/plan/account: %+v", u)
	}
	// 本地 OAuth 凭据切换到另一账号后，旧终端进程继续上报旧账号的 statusline 不得覆盖当前账号的档位与额度。
	authPath := usage.AntigravityAuthPath(home)
	if err := os.WriteFile(authPath, []byte(`{"id_token_email":"bob@company.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d.usage.store.SyncAntigravityAccount("bob@company.com")
	call(t, d.antigravityStatusline, map[string]any{"terminal": s.ID, "at": now.Add(time.Millisecond), "payload": map[string]any{
		"product": "antigravity", "conversation_id": sid, "conversation_title": "From status line",
		"plan_tier": "Google AI Ultra",
		"email":     "alice@gmail.com",
		"quota":     map[string]any{"gemini-weekly": map[string]any{"remaining_fraction": 0.1, "reset_time": reset.Format(time.RFC3339)}},
	}})
	if u := d.usage.store.List(now)[0]; u.Account != "bob@company.com" || u.Plan != "" || len(u.Windows) != 0 {
		t.Fatalf("stale account statusline overwrote switched account: %+v", u)
	}
	d.usage.store.SetOff(true)
	report(now.Add(2*time.Millisecond), sid, "From status line", nil)
	if c, ok := history.ReadReportedContext(d.cfg.Home, "antigravity", sid, path); !ok || c.Used != 0 || c.Window != 0 {
		t.Fatalf("empty report or quota switch affected context: %+v, %v", c, ok)
	}

	// agy 空闲超过 5 秒后状态栏不再刷新，此时摘要库被其他进程回写旧标题也不应覆盖已上报标题。
	if _, err := db.Exec(`UPDATE conversation_summaries SET title = 'Stale Summary Title'`); err != nil {
		t.Fatal(err)
	}
	s.agyReportMu.Lock()
	s.agyReportAt = now.Add(-time.Minute)
	s.agyReportMu.Unlock()
	d.syncAntigravity(s)
	if st := s.Agent(); st.Title != "From status line" || st.NativeTitle != "From status line" {
		t.Fatalf("stale summary overwrote status line title after idle: %+v", st)
	}

	// 尚未收到状态栏上报时（如重启/交接后），优先读单会话独立的 annotations/<UUID>.pbtxt。
	if err := os.MkdirAll(filepath.Join(base, "annotations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "annotations", sid+".pbtxt"), []byte("title:\"1124｜修复｜原生标注\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.agyReportMu.Lock()
	s.agyReportPG, s.agyReportSID, s.agyReportTitle = 0, "", ""
	s.agyReportMu.Unlock()
	d.syncAntigravity(s)
	if st := s.Agent(); st.Title != "1124｜修复｜原生标注" || st.NativeTitle != "1124｜修复｜原生标注" {
		t.Fatalf("annotation title did not take precedence over stale summary: %+v", st)
	}
}

func TestAntigravityMobileInputRejectsAmbiguousLock(t *testing.T) {
	d, w := newTestDaemon(t)
	home := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: home}
	presence := filepath.Join(history.AntigravityBase(home), "presence")
	if err := os.MkdirAll(presence, 0o700); err != nil {
		t.Fatal(err)
	}
	presence, err := filepath.EvalSymlinks(presence)
	if err != nil {
		t.Fatal(err)
	}
	const old = "ce5e30fa-8b92-42ae-8769-e19e80bdc9da"
	const next = "66fedceb-d0b4-48ef-af10-c6f3adac9977"
	first, second := filepath.Join(presence, old+".lock"), filepath.Join(presence, next+".lock")
	for _, file := range []string{first, second} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.Symlink("/bin/sleep", bin); err != nil {
		t.Fatal(err)
	}
	command := "exec " + agent.Quote(bin) + " 30 3<" + agent.Quote(first) + " 4<" + agent.Quote(second)
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", command}, "antigravity", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	s.SetTitle("", old, false)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		pg := s.Foreground()
		name, _ := agent.OfProcess(pg)
		files := procmem.OpenFiles(pg)
		if name == "antigravity" && slices.Contains(files, first) && slices.Contains(files, second) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake agy did not open both presence locks")
		}
	}
	if got := (mobileHost{d: d}).TerminalSessionID(s.ID); got != "" {
		t.Fatalf("ambiguous session eligible for mobile input: %q", got)
	}
	if got := s.Agent().SessionID; got != old {
		t.Fatalf("checking input changed the displayed session: %q", got)
	}
}

func TestAntigravityOpenSession(t *testing.T) {
	home := "/Users/x"
	presence := filepath.Join(history.AntigravityBase(home), "presence")
	a, b := "ce5e30fa-8b92-42ae-8769-e19e80bdc9da", "66fedceb-d0b4-48ef-af10-c6f3adac9977"
	for _, c := range []struct {
		files []string
		want  string
	}{
		{nil, ""},
		{[]string{filepath.Join(presence, a+".lock"), "/dev/null"}, a},
		{[]string{filepath.Join(presence, a+".lock"), filepath.Join(presence, a+".lock")}, a},
		{[]string{filepath.Join(presence, a+".lock"), filepath.Join(presence, b+".lock")}, ""},
		{[]string{filepath.Join(presence, "not-a-uuid.lock")}, ""},
		{[]string{filepath.Join("/tmp/presence", a+".lock")}, ""},
	} {
		if got := history.AntigravityOpenSession(home, c.files); got != c.want {
			t.Errorf("%q: got %q, want %q", c.files, got, c.want)
		}
	}
}

func startFakeAntigravityWithLock(t *testing.T, d *Daemon, w store.Workspace, sid string) *session {
	t.Helper()
	home := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: home}
	presence := filepath.Join(history.AntigravityBase(home), "presence")
	if err := os.MkdirAll(presence, 0o755); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(presence, sid+".lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.Symlink("/bin/cat", bin); err != nil {
		t.Fatal(err)
	}
	// /bin/cat 保持 stdin 读 PTY（能回显 deliver 注入内容），同时用 fd 3 持有 presence 锁供 procmem 识别会话。
	cmd := "exec " + agent.Quote(bin) + " 3<" + agent.Quote(lock)
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", cmd}, "antigravity", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		pg := s.Foreground()
		if found, _ := agent.OfProcess(pg); found == "antigravity" &&
			history.AntigravityOpenSession(home, procmem.OpenFiles(pg)) == sid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake agy with presence lock never reached foreground")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return s
}

func TestAntigravityStopHookApprovePlanAndDeliver(t *testing.T) {
	const sid = "ce5e30fa-8b92-42ae-8769-e19e80bdc9da"
	d, w := newTestDaemon(t)
	s := startFakeAntigravityWithLock(t, d, w, sid)

	stopHook := func(reason string, fullyIdle bool) hookEventResult {
		t.Helper()
		res := call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID,
			"agent":      "antigravity",
			"event":      "Stop",
			"payload": map[string]any{
				"conversationId":    sid,
				"terminationReason": reason,
				"fullyIdle":         fullyIdle,
			},
		})
		return res.(hookEventResult)
	}

	preInv := func() {
		t.Helper()
		call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID,
			"agent":      "antigravity",
			"event":      "PreInvocation",
			"payload":    map[string]any{"conversationId": sid},
		})
	}

	// 1. 正常顺序（实测 agy 1.5.20）：Stop 先到，5~15ms 后 OSC blocked ("Approve plan") 到达，直接折算为 idle 且记未读，不闪 waiting。
	preInv()
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	if res := stopHook("NO_TOOL_CALL", true); res.Deliver != "" {
		t.Fatalf("unexpected deliver with empty inbox: %+v", res)
	}
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	st := wantStatus(t, s, agent.StatusIdle)
	if st.Event != eventAntigravityApprovePlanIdle || st.Message != "" {
		t.Fatalf("unexpected state after Stop + Approve plan: %+v", st)
	}
	if !s.isUnread() {
		t.Fatal("expected finished turn after Stop + Approve plan to be marked unread")
	}

	// 随后 worker 完成任务，因派发方已空闲，提醒立刻送达。
	task1 := call(t, d.taskStart, map[string]any{
		"caller": s.ID, "workspace": w.ID, "title": "t1", "spec": "do t1", "command": []string{"/bin/cat"},
	}).(taskInfo)
	call(t, d.taskDone, map[string]any{"task": task1.ID, "caller": task1.Worker, "summary": "t1 ok"})
	waitScreen(t, s, "Posse: "+task1.ID+" finished")

	// 重发同一 Approve plan 不反弹；其他真正 blocked 仍升回 waiting。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	wantStatus(t, s, agent.StatusIdle)
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve Bash: ls"})
	wantStatus(t, s, agent.StatusWaiting)

	// 2. 反转顺序：OSC blocked ("Approve plan") 先到，Stop 紧随其后到达 -> 立即降回 idle、保留完成未读并补发任务提醒。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	task2 := call(t, d.taskStart, map[string]any{
		"caller": s.ID, "workspace": w.ID, "title": "t2", "spec": "do t2", "command": []string{"/bin/cat"},
	}).(taskInfo)
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	wantStatus(t, s, agent.StatusWaiting)
	call(t, d.taskDone, map[string]any{"task": task2.ID, "caller": task2.Worker, "summary": "t2 ok"})
	// 正常完成反序时先由 Stop 直接续跑，无未读消息时则降回 idle 并保留未读；这里用 USER_CANCELED 验证不续跑但降回 idle 且经 deliver 补发。
	if res := stopHook("USER_CANCELED", true); res.Deliver != "" {
		t.Fatalf("USER_CANCELED should not continue: %+v", res)
	}
	if st := wantStatus(t, s, agent.StatusIdle); st.Event != eventAntigravityApprovePlanIdle {
		t.Fatalf("reverse order did not clear waiting: %+v", st)
	}
	waitScreen(t, s, "Posse: "+task2.ID+" finished")

	// 正常完成的反序（无待发消息）：working -> Approve plan -> Stop(NO_TOOL_CALL, fullyIdle=true) 应保留未读铃铛。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	wantStatus(t, s, agent.StatusWaiting)
	if res := stopHook("NO_TOOL_CALL", true); res.Deliver != "" {
		t.Fatalf("unexpected deliver: %+v", res)
	}
	if st := wantStatus(t, s, agent.StatusIdle); st.Event != eventAntigravityApprovePlanIdle {
		t.Fatalf("normal reverse stop did not clear waiting: %+v", st)
	}
	if !s.isUnread() {
		t.Fatal("reverse normal stop lost unread state")
	}

	// 3. 回合期间 worker 完成任务：fullyIdle=false 不续跑且抑制屏幕兜底；NO_TOOL_CALL + fullyIdle=true 直接由 Stop 返回 continue 提醒。
	setFastAntigravityApprovePlanQuiet(t, 40*time.Millisecond)
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	task3 := call(t, d.taskStart, map[string]any{
		"caller": s.ID, "workspace": w.ID, "title": "t3", "spec": "do t3", "command": []string{"/bin/cat"},
	}).(taskInfo)
	call(t, d.taskDone, map[string]any{"task": task3.ID, "caller": task3.Worker, "summary": "t3 ok"})
	if res := stopHook("NO_TOOL_CALL", false); res.Deliver != "" {
		t.Fatalf("fullyIdle=false should not deliver: %+v", res)
	}
	// fullyIdle=false 后即便屏幕是空输入框 + /artifact to review，也不应由屏幕兜底降回空闲。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	emitToScreen(t, s, "\r\n  1 artifact · /artifact to review\r\n  >\r\n")
	waitScreen(t, s, "/artifact to review")
	time.Sleep(70 * time.Millisecond)
	d.checkAntigravityApprovePlanIdle(s)
	wantStatus(t, s, agent.StatusWaiting)

	// 缺 fullyIdle 字段或未知终止原因不续跑、也不折算 Approve plan。
	if res := call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID, "agent": "antigravity", "event": "Stop",
		"payload": map[string]any{"conversationId": sid, "terminationReason": "NO_TOOL_CALL"},
	}).(hookEventResult); res.Deliver != "" {
		t.Fatalf("missing fullyIdle should not deliver: %+v", res)
	}
	wantStatus(t, s, agent.StatusWaiting)

	res := stopHook("NO_TOOL_CALL", true)
	if res.Deliver == "" || !strings.Contains(res.Deliver, task3.ID+" finished") {
		t.Fatalf("expected Stop hook to deliver task3 completion, got: %+v", res)
	}
	if unnudged, err := d.store.Inbox(store.Inbox{Coordinator: &s.ID, Unread: true, Unnudged: true}); err != nil || len(unnudged) != 0 {
		t.Fatalf("task3 message not marked nudged: %+v (err=%v)", unnudged, err)
	}
}

func TestAntigravityStopDeliveryRecoveryAndGuards(t *testing.T) {
	const sid = "ce5e30fa-8b92-42ae-8769-e19e80bdc9da"
	oldGrace := stopDeliveryGrace
	stopDeliveryGrace = 80 * time.Millisecond
	t.Cleanup(func() { stopDeliveryGrace = oldGrace })

	t.Run("lost RPC reply recovered immediately on trailing OSC done or Approve plan", func(t *testing.T) {
		for _, trailing := range []host.ProgramStatus{
			{State: "done", App: "antigravity", Msg: "done"},
			{State: "blocked", App: "antigravity", Msg: "Approve plan"},
		} {
			d, w := newTestDaemon(t)
			s := startFakeAntigravityWithLock(t, d, w, sid)
			call(t, d.hookEvent, map[string]any{
				"terminalId": s.ID, "agent": "antigravity", "event": "PreInvocation",
				"payload": map[string]any{"conversationId": sid},
			})
			d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
			task := call(t, d.taskStart, map[string]any{
				"caller": s.ID, "workspace": w.ID, "title": "lost-rpc", "spec": "do it", "command": []string{"/bin/cat"},
			}).(taskInfo)
			call(t, d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "summary": "done"})

			res := call(t, d.hookEvent, map[string]any{
				"terminalId": s.ID, "agent": "antigravity", "event": "Stop",
				"payload": map[string]any{"conversationId": sid, "terminationReason": "NO_TOOL_CALL", "fullyIdle": true},
			}).(hookEventResult)
			if res.Deliver == "" {
				t.Fatal("expected Stop to claim pending task nudge")
			}
			// 模拟 RPC 写回断开、CLI 回 {}，agy 10ms 后发收尾输出与 OSC done / Approve plan。
			emitToScreen(t, s, "\r\n  turn ended\r\n")
			waitScreen(t, s, "turn ended")
			d.onProgramStatus(s.ID, trailing)

			wantStatus(t, s, agent.StatusIdle)
			waitScreen(t, s, "Posse: "+task.ID+" finished")
		}
	})

	t.Run("timeout fallback reschedules on output and respects real waiting or agent change", func(t *testing.T) {
		d, w := newTestDaemon(t)
		s := startFakeAntigravityWithLock(t, d, w, sid)
		call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "antigravity", "event": "PreInvocation",
			"payload": map[string]any{"conversationId": sid},
		})
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
		task := call(t, d.taskStart, map[string]any{
			"caller": s.ID, "workspace": w.ID, "title": "timeout", "spec": "do it", "command": []string{"/bin/cat"},
		}).(taskInfo)
		call(t, d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "summary": "done"})

		res := call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "antigravity", "event": "Stop",
			"payload": map[string]any{"conversationId": sid, "terminationReason": "NO_TOOL_CALL", "fullyIdle": true},
		}).(hookEventResult)
		if res.Deliver == "" {
			t.Fatal("expected Deliver")
		}
		// 续跑进入真实审批阻塞，超过 stopDeliveryGrace 也绝不能把 waiting 强改回 idle。
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve Bash: rm"})
		time.Sleep(130 * time.Millisecond)
		if st := wantStatus(t, s, agent.StatusWaiting); st.Message != "Approve Bash: rm" {
			t.Fatalf("real blocked was clobbered: %+v", st)
		}

		// 再开一轮：收尾有短暂输出后彻底静默，定时器自动续约并在静默满窗口后回退并补发。
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
		task2 := call(t, d.taskStart, map[string]any{
			"caller": s.ID, "workspace": w.ID, "title": "reschedule", "spec": "do it", "command": []string{"/bin/cat"},
		}).(taskInfo)
		call(t, d.taskDone, map[string]any{"task": task2.ID, "caller": task2.Worker, "summary": "done2"})
		res = call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "antigravity", "event": "Stop",
			"payload": map[string]any{"conversationId": sid, "terminationReason": "NO_TOOL_CALL", "fullyIdle": true},
		}).(hookEventResult)
		if res.Deliver == "" {
			t.Fatal("expected Deliver for task2")
		}
		time.Sleep(40 * time.Millisecond)
		emitToScreen(t, s, "\r\n  brief tail output\r\n")
		waitScreen(t, s, "brief tail output")
		// 定时回调在第一次触发时距最后输出不足 80ms，应续约并在随后自动补发。
		waitScreen(t, s, "Posse: "+task2.ID+" finished")
		wantStatus(t, s, agent.StatusIdle)
	})

	t.Run("handoff pauses old daemon callbacks and carries pending delivery", func(t *testing.T) {
		setFastAntigravityApprovePlanQuiet(t, 40*time.Millisecond)
		d, w := newTestDaemon(t)
		s := startFakeAntigravityWithLock(t, d, w, sid)
		call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "antigravity", "event": "PreInvocation",
			"payload": map[string]any{"conversationId": sid},
		})
		d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
		task := call(t, d.taskStart, map[string]any{
			"caller": s.ID, "workspace": w.ID, "title": "handoff", "spec": "do it", "command": []string{"/bin/cat"},
		}).(taskInfo)
		call(t, d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "summary": "done"})
		res := call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "antigravity", "event": "Stop",
			"payload": map[string]any{"conversationId": sid, "terminationReason": "NO_TOOL_CALL", "fullyIdle": true},
		}).(hookEventResult)
		if res.Deliver == "" {
			t.Fatal("expected Deliver")
		}
		// 模拟交接进行中：旧进程回调不得改状态或向 PTY 写入。
		d.handoff.mu.Lock()
		d.handoff.on = true
		d.handoff.mu.Unlock()
		time.Sleep(120 * time.Millisecond)
		wantStatus(t, s, agent.StatusWorking)

		// 导出快照包含待确认的 AntigravityDelivery。
		ht, ptyFile, err := pauseForHandoff(s)
		if err != nil {
			t.Fatal(err)
		}
		if ptyFile != nil {
			ptyFile.Close()
		}
		if len(ht.AntigravityDelivery.IDs) != 1 || ht.AntigravityDelivery.SessionID != sid {
			t.Fatalf("handoffTerm missing AntigravityDelivery: %+v", ht.AntigravityDelivery)
		}
	})
}

func TestAntigravityBackgroundWait(t *testing.T) {
	origClear := antigravityStatuslineClearQuiet
	antigravityStatuslineClearQuiet = 120 * time.Millisecond
	t.Cleanup(func() { antigravityStatuslineClearQuiet = origClear })
	setFastAntigravityApprovePlanQuiet(t, 40*time.Millisecond)

	sid := "22222222-2222-2222-2222-222222222222"
	d, w := newTestDaemon(t)
	s := startFakeAntigravityWithLock(t, d, w, sid)
	// 存量旧 agy 进程（尚未收到 PreInvocation）由用户输入/已开启回合进入 working。
	s.mu.Lock()
	s.osc, s.oscTurn = "antigravity", true
	s.mu.Unlock()
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})

	reportStatus := func(at time.Time, tasks int, subs []map[string]any) {
		t.Helper()
		payload := map[string]any{
			"product":         "antigravity",
			"conversation_id": sid,
			"agent_state":     "initializing",
			"task_count":      tasks,
		}
		if subs != nil {
			payload["subagents"] = subs
		}
		call(t, d.antigravityStatusline, map[string]any{
			"terminal": s.ID, "at": at, "payload": payload,
		})
	}
	stopHook := func(reason string, fullyIdle bool) hookEventResult {
		return call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "antigravity", "event": "Stop",
			"payload": map[string]any{
				"conversationId":    sid,
				"terminationReason": reason,
				"fullyIdle":         fullyIdle,
			},
		}).(hookEventResult)
	}
	preInv := func() {
		call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "antigravity", "event": "PreInvocation",
			"payload": map[string]any{"conversationId": sid},
		})
	}

	lastAt := time.Now()
	nextAt := func(delta time.Duration) time.Time {
		now := time.Now()
		if now.After(lastAt) {
			lastAt = now
		}
		if delta < time.Millisecond {
			delta = time.Millisecond
		}
		lastAt = lastAt.Add(delta)
		return lastAt
	}

	// 1. 未见 PreInvocation（存量旧 agy 进程）时，Stop(fullyIdle=false) 走保守路径保持 working。
	reportStatus(nextAt(0), 1, nil)
	stopHook("NO_TOOL_CALL", false)
	if st := wantStatus(t, s, agent.StatusWorking); st.BackgroundWait {
		t.Fatalf("legacy agy without PreInvocation should stay working: %+v", st)
	}

	// 2. 收到 PreInvocation 且 statusLine 报有运行中子 agent：Stop(fullyIdle=false) 仍保持 working。
	preInv()
	reportStatus(nextAt(time.Millisecond), 1, []map[string]any{{"status": "running"}})
	stopHook("NO_TOOL_CALL", false)
	if st := wantStatus(t, s, agent.StatusWorking); st.BackgroundWait {
		t.Fatalf("running subagent should stay working: %+v", st)
	}
	// 子 agent 结束、定时器仍在：后续 statusLine 反序收敛到 StatusIdle + BackgroundWait。
	reportStatus(nextAt(time.Millisecond), 1, []map[string]any{{"status": "completed"}})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("expected convergence to BackgroundWait after subagent completed: %+v", st)
	}
	if n := d.workingAgents(); n != 0 {
		t.Fatalf("workingAgents = %d, want 0 while in BackgroundWait", n)
	}

	// 3. 重复 OSC working 不覆盖 BackgroundWait。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "working", App: "antigravity"})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("duplicate OSC working clobbered BackgroundWait: %+v", st)
	}

	// 4. 定时器到点触发 PreInvocation 唤醒回 working 并清 BackgroundWait。
	preInv()
	if st := wantStatus(t, s, agent.StatusWorking); st.BackgroundWait {
		t.Fatalf("PreInvocation did not wake BackgroundWait: %+v", st)
	}

	// 5. 常规设好定时器：Stop(fullyIdle=false) 直接进 StatusIdle + BackgroundWait，记未读且不计入工作中。
	reportStatus(nextAt(time.Millisecond), 1, nil)
	stopHook("NO_TOOL_CALL", false)
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("Stop(fullyIdle=false) with timer should set BackgroundWait: %+v", st)
	}
	if !s.isUnread() {
		t.Fatal("entering BackgroundWait from working should mark unread")
	}

	// 6. 紧随其后的 Approve plan 保持空闲且保留 BackgroundWait。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("Approve plan after BGWait Stop lost BackgroundWait: %+v", st)
	}

	// 7. pauseForHandoff 导出 OSC 与 AgyPreInvocationSeen，便于交接后防 SIGWINCH 覆盖。
	ht, ptyFile, err := pauseForHandoff(s)
	if err != nil {
		t.Fatal(err)
	}
	if ptyFile != nil {
		ptyFile.Close()
	}
	if !ht.AgyPreInvocationSeen || ht.OSC != "antigravity" || !ht.Term.Agent.BackgroundWait {
		t.Fatalf("handoffTerm missing BGWait/OSC fields: osc=%q status=%q pre=%v bg=%v",
			ht.OSC, ht.OSCStatus, ht.AgyPreInvocationSeen, ht.Term.Agent.BackgroundWait)
	}
	s.Resume()
	if st := s.Agent(); !st.BackgroundWait {
		t.Fatalf("BackgroundWait lost after handoff resume: %+v", st)
	}

	// 8. 空闲期 statusLine 报 task_count=0：单份落在防抖窗口内也应预约到期复查并自动清回纯空闲，不依赖第二份报告。
	// 前面 pauseForHandoff 耗时可能超过防抖窗口，这里先重新进入一次 BackgroundWait 获取新鲜的 cur.At。
	preInv()
	reportStatus(nextAt(time.Millisecond), 1, nil)
	stopHook("NO_TOOL_CALL", false)
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("fresh Stop(fullyIdle=false) should set BackgroundWait: %+v", st)
	}
	reportStatus(nextAt(2*time.Millisecond), 0, nil)
	if st := s.Agent(); !st.BackgroundWait {
		t.Fatalf("early zero task_count should wait for settle window: %+v", st)
	}
	for deadline := time.Now().Add(time.Second); ; time.Sleep(15 * time.Millisecond) {
		if st := s.Agent(); st.Status == agent.StatusIdle && !st.BackgroundWait {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("single early zero task_count never cleared BackgroundWait: %+v", s.Agent())
		}
	}

	// 8b. 子 agent 仍运行时：上一轮旧 statusLine 不能让本轮 Stop(false) 提前进 BackgroundWait；
	// 且若期间出现 Approve plan，子 agent 完成后新 statusLine 也能正确收敛到 BackgroundWait。
	preInv()
	stopHook("NO_TOOL_CALL", false)
	if st := wantStatus(t, s, agent.StatusWorking); st.BackgroundWait {
		t.Fatalf("stale pre-turn statusLine must not trigger BackgroundWait: %+v", st)
	}
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve plan"})
	wantStatus(t, s, agent.StatusWaiting)
	reportStatus(nextAt(time.Millisecond), 1, []map[string]any{{"status": "completed"}})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("Approve plan blocked convergence to BackgroundWait: %+v", st)
	}

	// 8c. 晚到 runningSubagents > 0 的 statusLine 应把后台等待拉回 working。
	reportStatus(nextAt(time.Millisecond), 1, []map[string]any{{"status": "running"}})
	if st := wantStatus(t, s, agent.StatusWorking); st.BackgroundWait {
		t.Fatalf("late running subagent statusLine did not restore working: %+v", st)
	}

	// 8d. OSC done 先于带后台任务的 Stop(false) 到达时，补上 BackgroundWait。
	preInv()
	reportStatus(nextAt(time.Millisecond), 1, nil)
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "antigravity"})
	wantStatus(t, s, agent.StatusIdle)
	stopHook("NO_TOOL_CALL", false)
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("Stop(false) after OSC done did not backfill BackgroundWait: %+v", st)
	}

	// 9. Stop(fullyIdle=false) 携带待提醒任务时允许走 decision:continue；失败走普通 done 且仍有任务时保留 BackgroundWait。
	preInv()
	reportStatus(nextAt(time.Millisecond), 1, nil)
	task := call(t, d.taskStart, map[string]any{
		"caller": s.ID, "workspace": w.ID, "title": "bg-continue", "spec": "do it", "command": []string{"/bin/cat"},
	}).(taskInfo)
	call(t, d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "summary": "done"})
	res := stopHook("NO_TOOL_CALL", false)
	if res.Deliver == "" {
		t.Fatal("expected Stop(fullyIdle=false) without subagents to allow continue delivery")
	}
	wantStatus(t, s, agent.StatusWorking)
	// 模拟未续跑、收到普通 done 且最新 statusLine 仍有任务：应保留 BackgroundWait。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "done", App: "antigravity"})
	if st := wantStatus(t, s, agent.StatusIdle); !st.BackgroundWait {
		t.Fatalf("failed continue fallback via OSC done should preserve BackgroundWait: %+v", st)
	}
	// OSC clear 必须清掉 BackgroundWait。
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "clear", App: "antigravity"})
	if st := s.Agent(); st.BackgroundWait {
		t.Fatalf("OSC clear did not clear BackgroundWait: %+v", st)
	}
}

func emitToScreen(t *testing.T, s *session, text string) {
	t.Helper()
	// 测试里的假 worker 跑 /bin/cat，回显写入的内容作为终端屏幕输出。
	if err := s.Inject([]byte(text)); err != nil {
		t.Fatalf("inject screen text: %v", err)
	}
}

// Antigravity 冷启动初始化阶段的 OSC working -> idle 抖动不得计入有效回合或标未读；
// 真正收到 PreInvocation hook 后（无论 OSC working 先到还是后到）才进入 working，完成时正常标未读。
func TestOSCIgnoresAntigravityStartupWork(t *testing.T) {
	const sid = "33333333-3333-3333-3333-333333333333"
	d, w := newTestDaemon(t)
	s := startFakeAntigravityWithLock(t, d, w, sid)
	osc := func(state string) { d.onProgramStatus(s.ID, host.ProgramStatus{State: state, App: "antigravity"}) }

	// 1. 冷启动初始化抖动：working -> idle 均不进入 working，不记 lastBusyAt，也不留未读。
	osc("working")
	if st := s.Agent(); st.Status == agent.StatusWorking {
		t.Fatalf("startup working counted as real turn: %+v", st)
	}
	osc("idle")
	if s.isUnread() {
		t.Fatal("startup working -> idle left terminal unread")
	}
	if !s.lastBusy().IsZero() {
		t.Fatalf("startup working polluted lastBusyAt: %v", s.lastBusy())
	}

	// 2. 真实回合开始前若 OSC working 略早于 PreInvocation 到达，随后 PreInvocation 仍应立刻拉进 working。
	osc("working")
	if st := s.Agent(); st.Status == agent.StatusWorking {
		t.Fatalf("working before PreInvocation should remain gated: %+v", st)
	}
	call(t, d.hookEvent, map[string]any{
		"terminalId": s.ID,
		"agent":      "antigravity",
		"event":      "PreInvocation",
		"payload":    map[string]any{"conversationId": sid},
	})
	wantStatus(t, s, agent.StatusWorking)
	osc("done")
	wantStatus(t, s, agent.StatusIdle)
	if !s.isUnread() {
		t.Fatal("finished real turn not marked unread")
	}
}

// Antigravity 冷启动加载登录态/目录信任期间发出的 OSC blocked ("Sign in required") -> idle 仍向界面展示 waiting，
// 但绝不能在回合未开启前污染 lastBusyAt；待 PreInvocation 开启正式回合后，真实 blocked 才计入 lastBusyAt。
func TestOSCAntigravityStartupBlockedDoesNotRecordBusy(t *testing.T) {
	const sid = "33333333-3333-3333-3333-333333333334"
	d, w := newTestDaemon(t)
	s := startFakeAntigravityWithLock(t, d, w, sid)

	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Sign in required"})
	if st := wantStatus(t, s, agent.StatusWaiting); st.Message != "Sign in required" {
		t.Fatalf("startup blocked message = %q, want Sign in required", st.Message)
	}
	if !s.lastBusy().IsZero() {
		t.Fatalf("startup blocked polluted lastBusyAt: %v", s.lastBusy())
	}

	d.onProgramStatus(s.ID, host.ProgramStatus{State: "idle", App: "antigravity"})
	wantStatus(t, s, agent.StatusIdle)
	if !s.lastBusy().IsZero() {
		t.Fatalf("startup blocked -> idle polluted lastBusyAt: %v", s.lastBusy())
	}
	if s.isUnread() {
		t.Fatal("startup blocked -> idle left terminal unread")
	}

	// 回合开启后再进入 blocked（例如真实授权提示），应正常记录 lastBusyAt。
	s.markOSCTurnBegun()
	d.onProgramStatus(s.ID, host.ProgramStatus{State: "blocked", App: "antigravity", Msg: "Approve Bash: ls"})
	wantStatus(t, s, agent.StatusWaiting)
	if s.lastBusy().IsZero() {
		t.Fatal("post-turn blocked did not record lastBusyAt")
	}
}
