package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func startSessionChatServer(t *testing.T, d *Daemon) (string, rpc.DesktopIdentity) {
	t.Helper()
	if d.instanceID == "" {
		d.instanceID = "inst-session-chat"
	}
	sockDir, err := os.MkdirTemp("/tmp", "posse-sc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "sc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
		d.desktop.shutdown()
	})
	srv := rpc.NewServer()
	d.registerRemote(srv)
	d.registerDesktop(srv)
	srv.Handle("session.chat.page", d.sessionChatPage)
	srv.Handle("session.chat.pending", d.sessionChatPending)
	srv.Handle("session.chat.send", d.sessionChatSend)
	srv.Handle("permission.decide", d.permissionDecide)
	srv.HandleStream("session.chat.subscribe", d.sessionChatSubscribe)
	go srv.Serve(ctx, ln)

	var st rpc.DesktopState
	if err := rpc.Call(ctx, sock, "desktop.take", rpc.DesktopRequest{
		InstanceID: d.instanceID,
		ClientID:   "desktop-1",
		Label:      "test-desktop",
		Concurrent: true,
	}, &st); err != nil {
		t.Fatalf("desktop.take: %v", err)
	}
	return sock, st.Identity("desktop-1")
}

func TestSessionChatAllowlistsAndFeatures(t *testing.T) {
	for _, tc := range []struct {
		method    string
		wantWrite bool
		wantAllow bool
	}{
		{"session.chat.page", false, true},
		{"session.chat.pending", false, true},
		{"session.chat.send", true, true},
		{"permission.decide", true, true},
	} {
		w, ok := rpc.DesktopMethod(tc.method)
		if w != tc.wantWrite || ok != tc.wantAllow {
			t.Fatalf("DesktopMethod(%q) = (%v, %v), want (%v, %v)", tc.method, w, ok, tc.wantWrite, tc.wantAllow)
		}
	}
	if !deskDirectAllowMethod("session.chat.subscribe", true) {
		t.Fatal("deskDirectAllowMethod must allow session.chat.subscribe stream")
	}
	if deskDirectAllowMethod("session.chat.subscribe", false) {
		t.Fatal("deskDirectAllowMethod must reject session.chat.subscribe as non-stream")
	}
	// host.call 跨主机 CLI 代理严禁放行 permission.decide 与 session.chat.*
	for _, blocked := range []string{"permission.decide", "session.chat.page", "session.chat.pending", "session.chat.send"} {
		if _, ok := hostCallAllowed(blocked); ok {
			t.Fatalf("hostCallAllowed(%q) = true, want false", blocked)
		}
	}
	for _, tc := range [][2]string{{"darwin", "full"}, {"darwin", "headless"}, {"linux", "headless"}} {
		if !slices.Contains(rpc.RemoteFeatures(tc[0], tc[1]), "session.chat.v1") {
			t.Fatalf("RemoteFeatures(%s, %s) missing session.chat.v1", tc[0], tc[1])
		}
	}
}

func TestSessionChatPageSubscribeStreamAndSessionChanged(t *testing.T) {
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "claude.jsonl")
	l1 := `{"type":"user","uuid":"u1","timestamp":"2026-12-30T01:00:00Z","message":{"content":"first"}}` + "\n"
	l2 := `{"type":"assistant","uuid":"a1","timestamp":"2026-12-30T01:00:01Z","message":{"content":[{"type":"text","text":"reply-1"}]}}` + "\n"
	if err := os.WriteFile(tpath, []byte(l1+l2), 0o644); err != nil {
		t.Fatal(err)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-1", TranscriptPath: tpath, At: time.Now()})

	sock, deskID := startSessionChatServer(t, d)
	ctx := context.Background()

	// 1. 经 desktop.call 读取最新分页
	callPage := func(p rpc.SessionChatPageParams) rpc.SessionChatPageResult {
		t.Helper()
		raw, _ := json.Marshal(p)
		var out rpc.SessionChatPageResult
		if err := rpc.Call(ctx, sock, "desktop.call", rpc.DesktopCall{
			Desktop: deskID,
			Method:  "session.chat.page",
			Params:  raw,
		}, &out); err != nil {
			t.Fatalf("session.chat.page: %v", err)
		}
		return out
	}

	page := callPage(rpc.SessionChatPageParams{Terminal: s.ID, Limit: 1})
	if page.Unavailable != nil || len(page.Messages) != 1 || page.Messages[0].ID != "a1" || !page.HasMore {
		t.Fatalf("unexpected page: %+v", page)
	}
	older := callPage(rpc.SessionChatPageParams{Terminal: s.ID, Before: page.BeforeOffset, Limit: 10})
	if len(older.Messages) != 1 || older.Messages[0].ID != "u1" || older.HasMore {
		t.Fatalf("unexpected older page: %+v", older)
	}

	// 2. 打开增量流（from=page.EndOffset），验证首帧 tick、追加后推送 items + todos、切会话推送 session_changed
	var init rpc.SessionChatSubscribeInit
	conn, br, err := rpc.Open(ctx, sock, "session.chat.subscribe", rpc.SessionChatSubscribeParams{
		Terminal:  s.ID,
		From:      page.EndOffset,
		SessionID: "sid-1",
		Desktop:   &deskID,
	}, &init)
	if err != nil {
		t.Fatalf("session.chat.subscribe: %v", err)
	}
	defer conn.Close()
	if !init.Subscribed || init.ReadOnly || init.SessionID != "sid-1" {
		t.Fatalf("unexpected init: %+v", init)
	}

	readFrame := func(r *bufio.Reader) rpc.SessionChatFrame {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var f rpc.SessionChatFrame
		if err := json.Unmarshal(line, &f); err != nil {
			t.Fatalf("decode frame %q: %v", string(line), err)
		}
		return f
	}

	// 首帧必为 tick
	first := readFrame(br)
	if first.Type != rpc.ChatFrameTick {
		t.Fatalf("first frame = %q, want tick", first.Type)
	}

	// 追加包含 TodoWrite 的新助手消息，并校验 since 追平也能拿到
	l3 := `{"type":"assistant","uuid":"a2","timestamp":"2026-12-30T01:00:02Z","message":{"content":[{"type":"tool_use","id":"tc1","name":"TodoWrite","input":{"todos":[{"content":"Do X","status":"in_progress"}]}}]}}` + "\n"
	f, err := os.OpenFile(tpath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(l3)
	f.Close()

	sincePage := callPage(rpc.SessionChatPageParams{Terminal: s.ID, Since: page.EndOffset})
	if sincePage.Replaced || len(sincePage.Messages) != 1 || sincePage.Messages[0].ID != "a2" {
		t.Fatalf("sincePage = %+v, want [a2] without replace", sincePage)
	}
	// 非行首 since 必须回退整页并标记 Replaced=true
	badSince := callPage(rpc.SessionChatPageParams{Terminal: s.ID, Since: page.EndOffset - 2, Limit: 10})
	if !badSince.Replaced || len(badSince.Messages) != 3 {
		t.Fatalf("badSince = %+v, want Replaced=true with 3 msgs", badSince)
	}

	var sawItems, sawTodos bool
	for i := 0; i < 12 && (!sawItems || !sawTodos); i++ {
		fr := readFrame(br)
		if fr.Type == rpc.ChatFrameItems && len(fr.Messages) == 1 && fr.Messages[0].ID == "a2" {
			sawItems = true
		}
		if fr.Type == rpc.ChatFrameTodos && len(fr.Todos) == 1 && fr.Todos[0].Content == "Do X" {
			sawTodos = true
		}
	}
	if !sawItems || !sawTodos {
		t.Fatalf("expected items and todos frames: items=%v todos=%v", sawItems, sawTodos)
	}

	// 同终端切换到新会话 ID -> 流应下发 session_changed 并结束
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-2", TranscriptPath: tpath, At: time.Now()})
	var sawChanged bool
	for i := 0; i < 10; i++ {
		fr := readFrame(br)
		if fr.Type == rpc.ChatFrameSessionChanged && fr.SessionID == "sid-2" {
			sawChanged = true
			break
		}
	}
	if !sawChanged {
		t.Fatal("expected session_changed frame when terminal switches session")
	}
}

func TestSessionChatPermissionHoldDecideAndDetachRelease(t *testing.T) {
	d, w := newTestDaemon(t)
	d.perms.timeout = 5 * time.Second
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	payload := json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/demo"}}`)

	// 1. 无桌面 Chat 订阅、无飞书、非讨论组时，Hold 立刻返回空串（交回 TUI）
	if got := d.perms.Hold(context.Background(), s.ID, "claude", payload, nil, nil); got != "" {
		t.Fatalf("Hold without approver = %q, want empty", got)
	}

	sock, deskID := startSessionChatServer(t, d)
	ctx := context.Background()

	// 2. controlled 桌面流订阅后，Hold 挂起并实时推送 permissions 帧；通过 desktop.call 调 permission.decide 放行
	var init rpc.SessionChatSubscribeInit
	conn, br, err := rpc.Open(ctx, sock, "session.chat.subscribe", rpc.SessionChatSubscribeParams{
		Terminal: s.ID,
		Desktop:  &deskID,
	}, &init)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer conn.Close()

	// 等首帧 tick 确保 approver 已注册
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := br.ReadBytes('\n'); err != nil {
		t.Fatalf("read first tick: %v", err)
	}

	holdRes := make(chan string, 1)
	go func() {
		holdRes <- d.perms.Hold(context.Background(), s.ID, "claude", payload, nil, nil)
	}()

	var permID string
	for i := 0; i < 10 && permID == ""; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read perm frame: %v", err)
		}
		var fr rpc.SessionChatFrame
		if json.Unmarshal(line, &fr) == nil && fr.Type == rpc.ChatFramePermissions && len(fr.Permissions) == 1 {
			permID = fr.Permissions[0].ID
		}
	}
	if permID == "" {
		t.Fatal("did not receive permissions frame for pending approval")
	}

	decParams, _ := json.Marshal(map[string]string{"permId": permID, "behavior": "allow"})
	var decOut map[string]any
	if err := rpc.Call(ctx, sock, "desktop.call", rpc.DesktopCall{
		Desktop:  deskID,
		Sequence: 1,
		Method:   "permission.decide",
		Params:   decParams,
	}, &decOut); err != nil {
		t.Fatalf("desktop.call permission.decide: %v", err)
	}
	select {
	case b := <-holdRes:
		if b != "allow" {
			t.Fatalf("Hold behavior = %q, want allow", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Hold did not wake up after permission.decide")
	}

	// 3. 挂起期间桌面关闭订阅流：UnregisterChatApprover 必须立刻释放 Hold 返回 ""（交回 TUI，不静默 deny）
	holdRes2 := make(chan string, 1)
	go func() {
		holdRes2 <- d.perms.Hold(context.Background(), s.ID, "claude", payload, nil, nil)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !d.perms.HasPending(s.ID) {
		time.Sleep(10 * time.Millisecond)
	}
	if !d.perms.HasPending(s.ID) {
		t.Fatal("expected second Hold to pend while desktop stream is open")
	}
	conn.Close()
	select {
	case b := <-holdRes2:
		if b != "" {
			t.Fatalf("Hold after desktop detach = %q, want empty (fallback to TUI)", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Hold did not release after desktop stream closed")
	}

	// 4. P0-3 回归：桌面租约被 desktop.release 释放（连接尚未主动关）时，流必须自动退出并立刻释放挂起中的 Hold
	conn3, br3, err := rpc.Open(ctx, sock, "session.chat.subscribe", rpc.SessionChatSubscribeParams{
		Terminal: s.ID,
		Desktop:  &deskID,
	}, &init)
	if err != nil {
		t.Fatalf("subscribe3: %v", err)
	}
	defer conn3.Close()
	_ = conn3.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := br3.ReadBytes('\n'); err != nil {
		t.Fatalf("read tick3: %v", err)
	}
	holdRes3 := make(chan string, 1)
	go func() {
		holdRes3 <- d.perms.Hold(context.Background(), s.ID, "claude", payload, nil, nil)
	}()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !d.perms.HasPending(s.ID) {
		time.Sleep(10 * time.Millisecond)
	}
	if !d.perms.HasPending(s.ID) {
		t.Fatal("expected third Hold to pend while desktop lease is active")
	}
	if err := rpc.Call(ctx, sock, "desktop.release", deskID, nil); err != nil {
		t.Fatalf("desktop.release: %v", err)
	}
	select {
	case b := <-holdRes3:
		if b != "" {
			t.Fatalf("Hold after desktop.release = %q, want empty", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Hold did not release after desktop.release revoked lease")
	}
}

func TestSessionChatSendGuardsDedupAndStopFirst(t *testing.T) {
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-A", At: time.Now()})

	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())

	// 1. 终端子进程 peer 必须拒绝
	termCtx := rpc.WithPeerPID(context.Background(), s.Pid())
	rawSend, _ := json.Marshal(rpc.SessionChatSendParams{Terminal: s.ID, Text: "hi", Enter: true})
	if _, err := d.sessionChatSend(termCtx, rawSend); err == nil {
		t.Fatal("expected permission_denied from terminal peer")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 2. expectedSessionId 不匹配必须返回 conflict
	wrongSID, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Text: "hi", Enter: true, ExpectedSessionID: "sid-OTHER",
	})
	if _, err := d.sessionChatSend(guiCtx, wrongSID); err == nil {
		t.Fatal("expected conflict on mismatched expectedSessionId")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}

	// 3. 非括号粘贴模式必须拒绝多行文本，纯控制字符带 Enter 也必须拒绝（P2-1）
	multiRaw, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Text: "line1\nline2", Enter: true, ExpectedSessionID: "sid-A",
	})
	if _, err := d.sessionChatSend(guiCtx, multiRaw); err == nil {
		t.Fatal("expected bad_request for multiline without bracketed paste")
	} else {
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	}
	ctlOnlyRaw, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Text: "\x1b\x03", Enter: true, ExpectedSessionID: "sid-A",
	})
	if _, err := d.sessionChatSend(guiCtx, ctlOnlyRaw); err == nil {
		t.Fatal("expected bad_request for control-only chat text")
	} else {
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	}

	// 4. 同 requestId + 同参数命中去重；不同 stopFirst 拒绝 conflict
	req1, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Text: "hello\x1b[31mworld", Enter: true, ExpectedSessionID: "sid-A", RequestID: "r-1",
	})
	v1, err := d.sessionChatSend(guiCtx, req1)
	if err != nil {
		t.Fatalf("first send: %v", err)
	}
	res1 := v1.(rpc.SessionChatSendResult)
	if !res1.Sent || res1.Deduplicated {
		t.Fatalf("res1 = %+v, want Sent=true Deduplicated=false", res1)
	}
	v2, err := d.sessionChatSend(guiCtx, req1)
	if err != nil {
		t.Fatalf("dup send: %v", err)
	}
	if !v2.(rpc.SessionChatSendResult).Deduplicated {
		t.Fatalf("expected Deduplicated=true, got %+v", v2)
	}
	reqConflict, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Text: "hello\x1b[31mworld", Enter: true, StopFirst: true, ExpectedSessionID: "sid-A", RequestID: "r-1",
	})
	if _, err := d.sessionChatSend(guiCtx, reqConflict); err == nil {
		t.Fatal("expected conflict when stopFirst differs for same requestId")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}

	// 5. stopFirst 在 working 状态下先发 Esc，等待转为 idle 后完成正文发送
	s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-A", At: time.Now()})
	go func() {
		time.Sleep(120 * time.Millisecond)
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-A", At: time.Now()})
	}()
	stopRaw, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Text: "after-stop", Enter: true, StopFirst: true, ExpectedSessionID: "sid-A", RequestID: "r-2",
	})
	if _, err := d.sessionChatSend(guiCtx, stopRaw); err != nil {
		t.Fatalf("stopFirst send: %v", err)
	}
	// cat 回显会包含清洗后的 helloworld 和 after-stop（不包含 \x1b[31m）
	time.Sleep(100 * time.Millisecond)
	screen := strings.Join(s.Screen(), "\n")
	if !strings.Contains(screen, "hello[31mworld") || !strings.Contains(screen, "after-stop") {
		t.Fatalf("screen missing sanitized echo: %q", screen)
	}

	// 6. Grok 终端的 stopFirst 必须发送 Ctrl-C (0x03) 而非 Escape (0x1b)
	d.handoff.startMu.RLock()
	gs, err := d.launchTerminalLocked(w, []string{"/bin/sh", "-c", "stty -echo raw; dd bs=1 count=1 2>/dev/null | od -An -tx1; cat"}, "grok", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch grok stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{gs}, time.Second) })
	time.Sleep(80 * time.Millisecond)
	gs.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-grok", At: time.Now()})
	go func() {
		time.Sleep(120 * time.Millisecond)
		gs.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-grok", At: time.Now()})
	}()
	grokStopRaw, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: gs.ID, Text: "after-grok-stop", Enter: true, StopFirst: true, ExpectedSessionID: "sid-grok", RequestID: "r-grok-1",
	})
	if _, err := d.sessionChatSend(guiCtx, grokStopRaw); err != nil {
		t.Fatalf("grok stopFirst send: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	grokScreen := strings.Join(gs.Screen(), "\n")
	if !strings.Contains(grokScreen, "03") {
		t.Fatalf("grok stopFirst did not send Ctrl-C (0x03), screen=%q", grokScreen)
	}
}

func TestSessionChatAuthRejectsNonLocalBareSubscribeAndUnauthorizedPeer(t *testing.T) {
	d, w := newTestDaemon(t)
	d.instanceID = "inst-auth"
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	// 1. 禁用历史回溯时，托管个人终端 peer 调 session.chat.page 必须返回 permission_denied
	termCtx := rpc.WithPeerPID(context.Background(), s.Pid())
	rawPage, _ := json.Marshal(rpc.SessionChatPageParams{Terminal: s.ID})
	if _, err := d.sessionChatPage(termCtx, rawPage); err == nil {
		t.Fatal("expected permission_denied for terminal peer when history recall is disabled")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 2. P0-3 回归：托管终端子进程（带终端 PeerPID 且 Desktop==nil）调 session.chat.subscribe 必须返回 permission_denied
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	rawSub, _ := json.Marshal(rpc.SessionChatSubscribeParams{Terminal: s.ID})
	err = d.sessionChatSubscribe(termCtx, rawSub, c1, bufio.NewReader(c1))
	desktopErrorCode(t, err, rpc.CodePermissionDenied)

	// 3. MF-2A-1：无 PeerPID 且 Desktop==nil 调 session.chat.subscribe 必须返回 read_only
	err = d.sessionChatSubscribe(context.Background(), rawSub, c1, bufio.NewReader(c1))
	desktopErrorCode(t, err, rpc.CodeReadOnly)

	// 4. 错误 InstanceID 必须返回 conflict
	badSub, _ := json.Marshal(rpc.SessionChatSubscribeParams{
		Terminal: s.ID,
		Desktop:  &rpc.DesktopIdentity{ClientID: "c1", InstanceID: "wrong-inst", Epoch: 1},
	})
	err = d.sessionChatSubscribe(context.Background(), badSub, c1, bufio.NewReader(c1))
	desktopErrorCode(t, err, rpc.CodeConflict)
}

// TestSessionChatSeededTodosAndAgentExitToShell 验证：
// 1. P1-2：From > 0 续接订阅时仍会初始化下发既有 Todos；
// 2. P1-5：Agent 退出回纯 shell 时流立刻推送 session_changed。
func TestSessionChatSeededTodosAndAgentExitToShell(t *testing.T) {
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "claude.jsonl")
	l1 := `{"type":"assistant","uuid":"a1","timestamp":"2026-12-30T01:00:00Z","message":{"content":[{"type":"tool_use","id":"tc1","name":"TodoWrite","input":{"todos":[{"content":"Seeded Task","status":"in_progress"}]}}]}}` + "\n"
	if err := os.WriteFile(tpath, []byte(l1), 0o644); err != nil {
		t.Fatal(err)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-seed", TranscriptPath: tpath, At: time.Now()})

	sock, deskID := startSessionChatServer(t, d)
	ctx := context.Background()

	var init rpc.SessionChatSubscribeInit
	conn, br, err := rpc.Open(ctx, sock, "session.chat.subscribe", rpc.SessionChatSubscribeParams{
		Terminal:  s.ID,
		From:      int64(len(l1)),
		SessionID: "sid-seed",
		Desktop:   &deskID,
	}, &init)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer conn.Close()

	var sawTodos bool
	for i := 0; i < 8 && !sawTodos; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var fr rpc.SessionChatFrame
		if json.Unmarshal(line, &fr) == nil && fr.Type == rpc.ChatFrameTodos && len(fr.Todos) == 1 && fr.Todos[0].Content == "Seeded Task" {
			sawTodos = true
		}
	}
	if !sawTodos {
		t.Fatal("expected seeded todos frame when subscribing with From > 0")
	}

	// 模拟 Agent 退出回纯 shell（清空 agent 与状态）
	_, gen := s.agentIdentity()
	d.exitAgentFor(s, host.AgentState{Status: agent.StatusExited, SessionID: "sid-seed"}, gen, "sid-seed", true)

	var sawChanged bool
	for i := 0; i < 10; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read exit frame: %v", err)
		}
		var fr rpc.SessionChatFrame
		if json.Unmarshal(line, &fr) == nil && fr.Type == rpc.ChatFrameSessionChanged {
			sawChanged = true
			break
		}
	}
	if !sawChanged {
		t.Fatal("expected session_changed frame when agent exits to plain shell")
	}
}

func TestSessionChatSubscribeWakeCoalescingAndMetaCache(t *testing.T) {
	origCoalesce := sessionChatWakeCoalesce
	sessionChatWakeCoalesce = 80 * time.Millisecond
	t.Cleanup(func() { sessionChatWakeCoalesce = origCoalesce })

	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "claude-cache.jsonl")
	l1 := `{"type":"assistant","uuid":"a1","timestamp":"2026-12-30T01:00:00Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":12000,"output_tokens":100},"content":[{"type":"text","text":"hello"}]}}` + "\n"
	if err := os.WriteFile(tpath, []byte(l1), 0o600); err != nil {
		t.Fatal(err)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-cache", TranscriptPath: tpath, At: time.Now()})

	// 1. buildSessionChatMeta 缓存：文件未变时连续调用 10 次仅读盘 1 次；文件追加后立即失效重读
	d.chatMetaDiskReads.Store(0)
	for i := 0; i < 10; i++ {
		meta := d.buildSessionChatMeta(s, "claude", "sid-cache", tpath)
		if meta.Model != "claude-sonnet-4-6" || meta.Context == nil || meta.Context.Used != 12000 {
			t.Fatalf("iter %d unexpected meta: %+v", i, meta)
		}
	}
	if reads := d.chatMetaDiskReads.Load(); reads != 1 {
		t.Fatalf("expected 1 disk read across 10 cached buildSessionChatMeta calls, got %d", reads)
	}
	l2 := `{"type":"assistant","uuid":"a2","timestamp":"2026-12-30T01:00:05Z","message":{"role":"assistant","model":"claude-opus-4-6","usage":{"input_tokens":28000,"output_tokens":150},"content":[{"type":"text","text":"updated"}]}}` + "\n"
	f, err := os.OpenFile(tpath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(l2)
	_ = f.Close()
	meta2 := d.buildSessionChatMeta(s, "claude", "sid-cache", tpath)
	if meta2.Model != "claude-opus-4-6" || meta2.Context == nil || meta2.Context.Used != 28000 {
		t.Fatalf("cache did not invalidate on transcript change: %+v", meta2)
	}
	if reads := d.chatMetaDiskReads.Load(); reads != 2 {
		t.Fatalf("expected 2 disk reads after transcript update, got %d", reads)
	}

	// 2. collectWorkerTaskTree 缓存：任务版本不变时连续 10 次仅查库 1 次；taskNotify 后立即失效
	now := time.Now()
	d.workerTreeDBQueries.Store(0)
	for i := 0; i < 10; i++ {
		_ = d.collectWorkerTaskTree(context.Background(), s.ID, nil, now)
	}
	if q := d.workerTreeDBQueries.Load(); q != 1 {
		t.Fatalf("expected 1 SQLite query across 10 cached collectWorkerTaskTree calls, got %d", q)
	}
	if err := d.store.AddTask(store.Task{
		ID: "k_cache_inv", Title: "New Subtask", Spec: "s", Coordinator: s.ID,
		WorkspaceID: w.ID, Worker: "t_sub_cache", Agent: "claude", Status: store.TaskRunning, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	d.taskNotify()
	nodes := d.collectWorkerTaskTree(context.Background(), s.ID, nil, now)
	if len(nodes) != 1 || nodes[0].Task.ID != "k_cache_inv" {
		t.Fatalf("worker tree cache did not invalidate after taskNotify: %+v", nodes)
	}
	if q := d.workerTreeDBQueries.Load(); q != 2 {
		t.Fatalf("expected 2 SQLite queries after taskNotify, got %d", q)
	}

	// 3. session.chat.subscribe 的 <-wake 突发合并节流与完成态即时透传：
	// 在 80ms 窗口内快速注入 25 次 PTY 输出，DB 查询与磁盘读均保持低频；状态切为 idle 时立刻推送新 meta 帧。
	sock, deskID := startSessionChatServer(t, d)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var init rpc.SessionChatSubscribeInit
	conn, br, err := rpc.Open(ctx, sock, "session.chat.subscribe", rpc.SessionChatSubscribeParams{
		Terminal:  s.ID,
		From:      int64(len(l1) + len(l2)),
		SessionID: "sid-cache",
		Desktop:   &deskID,
	}, &init)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer conn.Close()

	// 先读掉首帧 tick + 初始 meta/tasks
	gotInitialMeta := false
	for i := 0; i < 8 && !gotInitialMeta; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read initial frame: %v", err)
		}
		var fr rpc.SessionChatFrame
		if json.Unmarshal(line, &fr) == nil && fr.Type == rpc.ChatFrameMeta && fr.Meta != nil && fr.Meta.Status == agent.StatusWorking {
			gotInitialMeta = true
		}
	}
	if !gotInitialMeta {
		t.Fatal("did not receive initial working meta frame")
	}

	diskBefore := d.chatMetaDiskReads.Load()
	dbBefore := d.workerTreeDBQueries.Load()
	for i := 0; i < 25; i++ {
		_ = s.SendContext(ctx, []byte("burst\n"))
		time.Sleep(time.Millisecond)
	}
	time.Sleep(120 * time.Millisecond)
	if delta := d.chatMetaDiskReads.Load() - diskBefore; delta > 1 {
		t.Fatalf("expected cached buildSessionChatMeta during PTY burst, extra disk reads=%d", delta)
	}
	if delta := d.workerTreeDBQueries.Load() - dbBefore; delta > 2 {
		t.Fatalf("expected cached collectWorkerTaskTree during PTY burst, extra DB queries=%d", delta)
	}

	// 状态切回 idle 必须绕过合并窗口立即推送 meta（status=idle）
	startSwitch := time.Now()
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: "sid-cache", TranscriptPath: tpath, At: time.Now()})
	gotIdleMeta := false
	for i := 0; i < 16 && !gotIdleMeta; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read idle meta frame: %v", err)
		}
		var fr rpc.SessionChatFrame
		if json.Unmarshal(line, &fr) == nil && fr.Type == rpc.ChatFrameMeta && fr.Meta != nil && fr.Meta.Status == agent.StatusIdle {
			gotIdleMeta = true
		}
	}
	if !gotIdleMeta {
		t.Fatal("expected immediate idle meta frame on status transition")
	}
	if elapsed := time.Since(startSwitch); elapsed > 500*time.Millisecond {
		t.Fatalf("idle transition meta frame delayed too long: %v", elapsed)
	}
}

var _ = errors.New
