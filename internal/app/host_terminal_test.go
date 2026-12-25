package app

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/rpc"
)

type hostAttachEvent struct {
	identity rpc.DesktopIdentity
	terminal string
	closed   chan struct{}
}

func hostAttachRecorder(f *hostControlFixture) <-chan hostAttachEvent {
	events := make(chan hostAttachEvent, 8)
	f.mu.Lock()
	f.attach = func(ctx context.Context, raw json.RawMessage, conn net.Conn, reader *bufio.Reader) error {
		var p struct {
			Terminal string               `json:"terminal"`
			Desktop  *rpc.DesktopIdentity `json:"desktop"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return err
		}
		if p.Desktop == nil {
			return rpc.Errorf(rpc.CodeReadOnly, "desktop identity required")
		}
		closed := make(chan struct{})
		defer close(closed)
		f.mu.Lock()
		readOnly := *p.Desktop != f.state.Identity(f.state.Owner)
		f.mu.Unlock()
		rpc.WriteResult(conn, map[string]any{"cols": 80, "rows": 24, "readOnly": readOnly})
		if err := rpc.WriteFrame(conn, rpc.FrameSnapshot, []byte("connected")); err != nil {
			return err
		}
		events <- hostAttachEvent{*p.Desktop, p.Terminal, closed}
		_, err := io.Copy(io.Discard, reader)
		return err
	}
	f.mu.Unlock()
	return events
}

func awaitHostAttach(t *testing.T, events <-chan hostAttachEvent) hostAttachEvent {
	t.Helper()
	select {
	case e := <-events:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("terminal did not attach with desktop identity")
	}
	return hostAttachEvent{}
}

func awaitHostClose(t *testing.T, closed <-chan struct{}) {
	t.Helper()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("old terminal connection remained open")
	}
}

func awaitHostUpdate(t *testing.T, a *app) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.pendingMu.Lock()
		n := len(a.pending)
		a.pendingMu.Unlock()
		if n != 0 {
			a.runPending()
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("UI result was not queued")
}

func TestHostTerminalIdentityAndReconnect(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	events := hostAttachRecorder(f)
	ids := [maxColumns]string{"same-t"}
	a.ensurePanes(ids)
	t.Cleanup(func() { a.ensurePanes([maxColumns]string{}) })
	first := a.panes[0]
	if first == nil {
		t.Fatal("viewer was not attached")
	}
	first.term.Resize(80, 24)
	viewer := awaitHostAttach(t, events)
	if viewer.identity != *a.request().client.Desktop || !first.term.ReadOnly() {
		t.Fatal("viewer identity or mode lost")
	}
	first.find.query, first.find.open = "needle", true
	if err := a.host.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.ensurePanes(ids)
	if a.panes[0] != first {
		t.Fatal("heartbeat unnecessarily recreated renderer")
	}

	takeRequestTestControl(t, a)
	if a.live(first) {
		t.Fatal("stale renderer still considered live")
	}
	a.ensurePanes(ids)
	second := a.panes[0]
	if second == nil || second == first || second.find.query != "needle" || !second.find.open {
		t.Fatal("identity change lost renderer state or reused old renderer")
	}
	second.term.Resize(80, 24)
	controller := awaitHostAttach(t, events)
	awaitHostClose(t, viewer.closed)
	if controller.identity != *a.request().client.Desktop || controller.identity == viewer.identity {
		t.Fatal("controller reused viewer identity")
	}
	deadline := time.Now().Add(time.Second)
	for second.term.ReadOnly() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if second.term.ReadOnly() {
		t.Fatal("controller renderer remained read-only")
	}
	a.runPending()
	if a.panes[0] != second {
		t.Fatal("late exit callback removed new renderer")
	}

	a.host.detach()
	a.ensurePanes(ids)
	awaitHostClose(t, controller.closed)
	if a.panes[0] != nil || a.attachView("same-t") != nil {
		t.Fatal("disconnected host attached through base client")
	}
}

func TestHostTerminalSkillUsesCapturedIdentity(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	takeRequestTestControl(t, a)
	events := hostAttachRecorder(f)
	created := make(chan rpc.DesktopIdentity, 1)
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method == "terminal.create" {
			created <- p.Desktop
			return terminalInfo{ID: "skill-t"}, nil
		}
		return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected desktop call")
	}
	f.mu.Unlock()
	a.askSkillCommand(appL(), "Install", "", "true", &workspace{ID: "w"}, true)
	awaitHostUpdate(t, a)
	if a.skillRun.term == nil || !a.hiddenTerms["skill-t"] {
		t.Fatalf("skill terminal not attached: %s", a.skillRun.err)
	}
	a.skillRun.term.Resize(80, 24)
	attached := awaitHostAttach(t, events)
	if attached.identity != <-created || attached.terminal != "skill-t" {
		t.Fatal("skill create and attach used different identities")
	}
	a.detachSkillRun()
	awaitHostClose(t, attached.closed)
	if a.hiddenTerms["skill-t"] || a.skillRun.term != nil {
		t.Fatal("detaching left hidden renderer or terminal")
	}
}

func TestHostTerminalSkillOldConfirmation(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	takeRequestTestControl(t, a)
	var calls atomic.Int32
	f.mu.Lock()
	f.desktopCall = func(context.Context, rpc.DesktopCall) (any, error) {
		calls.Add(1)
		return terminalInfo{ID: "wrong"}, nil
	}
	f.mu.Unlock()
	a.askSkillCommand(appL(), "Install", "", "true", &workspace{ID: "w"}, false)
	takeRequestTestControl(t, a)
	a.startSkillRun(appL())
	awaitHostUpdate(t, a)
	if calls.Load() != 0 || a.skillRun.starting || a.skillRun.err == "" || a.skillRun.term != nil {
		t.Fatal("old confirmation acquired a new desktop identity")
	}
}

func TestHostTerminalSkillLateCreateAfterSwitch(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	takeRequestTestControl(t, a)
	accepted, finish := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method != "terminal.create" {
			return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected desktop call")
		}
		close(accepted)
		select {
		case <-finish:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return terminalInfo{ID: "skill-t"}, nil
	}
	f.mu.Unlock()
	v := newHostViews(a)
	v.add("other", &app{c: &client.Client{Remote: true}})
	a.askSkillCommand(appL(), "Install", "", "true", &workspace{ID: "w"}, true)
	select {
	case <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("create was not accepted")
	}
	v.activate("other")
	close(finish)
	awaitHostUpdate(t, a)
	if a.skillRun.term != nil || a.skillRun.starting || a.skillRun.open || len(a.hiddenTerms) != 0 {
		t.Fatal("late creation reopened hidden skill dialog")
	}
}

func TestHostTerminalReadOnlyContextMenuAndCopyOnSelectSync(t *testing.T) {
	v, local, remoteApp := hostViewsFixture(t)
	conn := &hostViewConn{closed: make(chan struct{})}
	term, err := terminal.New(terminal.Options{Conn: conn, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	term.Resize(80, 24)
	term.Feed([]byte("hello remote world\r\n"))

	tv := &termView{id: "t1", term: term}
	remoteApp.panes[0] = tv
	t.Cleanup(func() { remoteApp.panes[0] = nil })
	v.active.Store(remoteApp)

	// 1. 只读查看态下，终端右键菜单应禁用「粘贴」、「清屏」以及选区对应的「填入终端」「直接发送」，避免静默失效。
	seq := 0
	m := newPopMenu(&seq, -1)
	remoteApp.termMenuSnapshot(appL(), m, tv, "t1", true, "hello remote")
	var pasteDisabled, clearDisabled, insertDisabled, sendDisabled bool
	var foundPaste, foundClear, foundInsert, foundSend bool
	for _, it := range m.items {
		switch it.label {
		case appL().CommonPaste():
			foundPaste, pasteDisabled = true, it.disabled
		case appL().TermClear():
			foundClear, clearDisabled = true, it.disabled
		case appL().TermInsertSelection():
			foundInsert, insertDisabled = true, it.disabled
		case appL().TermSendSelection():
			foundSend, sendDisabled = true, it.disabled
		}
	}
	if !foundPaste || !pasteDisabled || !foundClear || !clearDisabled || !foundInsert || !insertDisabled || !foundSend || !sendDisabled {
		t.Fatalf("read-only termMenu items: paste=(%v,%v) clear=(%v,%v) insert=(%v,%v) send=(%v,%v)",
			foundPaste, pasteDisabled, foundClear, clearDisabled, foundInsert, insertDisabled, foundSend, sendDisabled)
	}

	// 1b. 远端无写权限查看态（canWrite == false，即便终端视图本身未标只读）也必须禁用「填入终端」与「直接发送」。
	viewerApp, _ := requestTestApp(t, "remote-viewer-sel")
	rwTerm, err := terminal.New(terminal.Options{Conn: &hostViewConn{closed: make(chan struct{})}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rwTerm.Close() })
	rwTV := &termView{id: "t-viewer", term: rwTerm}
	viewerApp.panes[0] = rwTV
	viewerSeq := 0
	viewerMenu := newPopMenu(&viewerSeq, -1)
	viewerApp.termMenuSnapshot(appL(), viewerMenu, rwTV, "t-viewer", false, "echo hi")
	var viewerInsertFound, viewerInsertDisabled, viewerSendFound, viewerSendDisabled bool
	for _, it := range viewerMenu.items {
		switch it.label {
		case appL().TermInsertSelection():
			viewerInsertFound, viewerInsertDisabled = true, it.disabled
		case appL().TermSendSelection():
			viewerSendFound, viewerSendDisabled = true, it.disabled
		}
	}
	if !viewerInsertFound || !viewerInsertDisabled || !viewerSendFound || !viewerSendDisabled {
		t.Fatalf("remote viewer (!canWrite) termMenu items: insert=(%v,%v) send=(%v,%v)",
			viewerInsertFound, viewerInsertDisabled, viewerSendFound, viewerSendDisabled)
	}

	// 2. 在本机独立设置窗口开启「选中即复制」时，必须实时同步到当前已接入的远端终端。
	local.setCopyOnSelect(true)
	if !remoteApp.state.TermCopyOnSelect {
		t.Fatal("remote host state did not receive TermCopyOnSelect")
	}
	tt := newTester(func() {
		terminal.View(term).Key("t1").Style(style.Width(style.Fill), style.Height(style.Fill))
	}, 600, 300)
	tt.Frame()
	tt.Press(ui.Point{X: 4, Y: 10}, 0)
	tt.MoveTo(ui.Point{X: 90, Y: 10})
	tt.Release(ui.Point{X: 90, Y: 10})
	tt.Frame()
	if got := tt.Clipboard(); got == "" {
		t.Fatal("copy-on-select did not sync to already-attached remote terminal")
	}
}

func TestHostTerminalRemoteDarwinCopyKey(t *testing.T) {
	origWrite := writeTextClipboard
	var copied []string
	writeTextClipboard = func(s string) { copied = append(copied, s) }
	t.Cleanup(func() { writeTextClipboard = origWrite })

	newAttached := func(t *testing.T, a *app, f *hostControlFixture, id string) (*termView, <-chan string) {
		t.Helper()
		ptyCh := make(chan string, 1)
		f.mu.Lock()
		f.attach = func(ctx context.Context, raw json.RawMessage, conn net.Conn, reader *bufio.Reader) error {
			rpc.WriteResult(conn, map[string]any{"cols": 80, "rows": 24, "readOnly": false})
			if err := rpc.WriteFrame(conn, rpc.FrameSnapshot, []byte("\x1b[>7u")); err != nil {
				return err
			}
			var got []byte
			for {
				kind, payload, err := rpc.ReadFrame(reader)
				if err != nil {
					ptyCh <- string(got)
					return err
				}
				if kind == rpc.FrameInput {
					got = append(got, payload...)
					if string(got) == "\x1b[99;9u" {
						ptyCh <- string(got)
						return nil
					}
				}
			}
		}
		f.mu.Unlock()
		a.ensurePanes([maxColumns]string{id})
		t.Cleanup(func() { a.ensurePanes([maxColumns]string{}) })
		tv := a.panes[0]
		if tv == nil {
			t.Fatal("terminal not attached")
		}
		tv.term.Resize(80, 24)
		deadline := time.Now().Add(2 * time.Second)
		for tv.term.ReadOnly() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if tv.term.ReadOnly() {
			t.Fatal("terminal stayed read-only")
		}
		return tv, ptyCh
	}

	t.Run("remote darwin syncs changed clipboard text", func(t *testing.T) {
		copied = nil
		a, f := requestTestApp(t, "remote")
		a.platform = "darwin"
		takeRequestTestControl(t, a)
		tv, _ := newAttached(t, a, f, "t-mac")

		var gotMethod string
		var gotParams struct {
			Terminal string `json:"terminal"`
			Data     string `json:"data"`
		}
		f.mu.Lock()
		f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
			gotMethod = p.Method
			_ = json.Unmarshal(p.Params, &gotParams)
			return map[string]any{"changed": true, "text": "烧录示例"}, nil
		}
		f.mu.Unlock()

		if !a.forwardRemoteCopyKey(tv, "t-mac", []byte("\x1b[99;9u")) {
			t.Fatal("remote darwin did not intercept copy key")
		}
		awaitHostUpdate(t, a)
		if gotMethod != "terminal.copyKey" || gotParams.Terminal != "t-mac" || gotParams.Data != "\x1b[99;9u" {
			t.Fatalf("RPC = %q %+v", gotMethod, gotParams)
		}
		if len(copied) != 1 || copied[0] != "烧录示例" {
			t.Fatalf("clipboard writes = %q, want [%q]", copied, "烧录示例")
		}
	})

	t.Run("newer local or OSC 52 copy prevents stale RPC overwrite", func(t *testing.T) {
		copied = nil
		a, f := requestTestApp(t, "remote")
		a.platform = "darwin"
		takeRequestTestControl(t, a)
		tv, _ := newAttached(t, a, f, "t-race")

		release := make(chan struct{})
		f.mu.Lock()
		f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
			<-release
			return map[string]any{"changed": true, "text": "stale-rpc"}, nil
		}
		f.mu.Unlock()

		if !a.forwardRemoteCopyKey(tv, "t-race", []byte("\x1b[99;9u")) {
			t.Fatal("remote darwin did not intercept copy key")
		}
		// 模拟 OSC 52 或新一次复制先到达（递增 copySeq）
		tv.copySeq.Add(1)
		close(release)
		awaitHostUpdate(t, a)
		if len(copied) != 0 {
			t.Fatalf("stale RPC overwrote newer clipboard: %q", copied)
		}
	})

	t.Run("old remote daemon unknown method falls back to PTY stream", func(t *testing.T) {
		copied = nil
		a, f := requestTestApp(t, "remote")
		a.platform = "darwin"
		takeRequestTestControl(t, a)
		tv, ptyCh := newAttached(t, a, f, "t-old")

		f.mu.Lock()
		f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
			return nil, rpc.Errorf(rpc.CodeUnknown, "unknown method")
		}
		f.mu.Unlock()

		if !a.forwardRemoteCopyKey(tv, "t-old", []byte("\x1b[99;9u")) {
			t.Fatal("remote darwin did not intercept copy key")
		}
		awaitHostUpdate(t, a)
		select {
		case got := <-ptyCh:
			if got != "\x1b[99;9u" {
				t.Fatalf("fallback PTY input = %q, want %q", got, "\x1b[99;9u")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("fallback copy key never reached PTY")
		}
	})

	t.Run("remote linux and local darwin bypass RPC", func(t *testing.T) {
		aLinux, fLinux := requestTestApp(t, "remote")
		aLinux.platform = "linux"
		takeRequestTestControl(t, aLinux)
		tvLinux, _ := newAttached(t, aLinux, fLinux, "t-linux")
		if aLinux.forwardRemoteCopyKey(tvLinux, "t-linux", []byte("\x1b[99;9u")) {
			t.Fatal("remote linux should not use terminal.copyKey RPC")
		}

		aLocal, fLocal := requestTestApp(t, "local")
		aLocal.platform = "darwin"
		takeRequestTestControl(t, aLocal)
		tvLocal, _ := newAttached(t, aLocal, fLocal, "t-local")
		if aLocal.forwardRemoteCopyKey(tvLocal, "t-local", []byte("\x1b[99;9u")) {
			t.Fatal("local darwin should not use terminal.copyKey RPC")
		}
	})
}

func TestMissingWorkspaceOpenErrStopsLoopAndRecoversOnRelocate(t *testing.T) {
	a, f := requestTestApp(t, "local")
	var attempts atomic.Int32
	fail := atomic.Bool{}
	fail.Store(true)
	attached := make(chan struct{}, 4)

	f.mu.Lock()
	f.attach = func(ctx context.Context, raw json.RawMessage, conn net.Conn, reader *bufio.Reader) error {
		attempts.Add(1)
		if fail.Load() {
			return rpc.Errorf(rpc.CodeNotFound, "terminal not found")
		}
		rpc.WriteResult(conn, map[string]any{"cols": 80, "rows": 24, "readOnly": false})
		if err := rpc.WriteFrame(conn, rpc.FrameSnapshot, []byte("recovered")); err != nil {
			return err
		}
		attached <- struct{}{}
		_, err := io.Copy(io.Discard, reader)
		return err
	}
	f.mu.Unlock()

	// 模拟目录缺失的工作区：握手失败后保持失败视图占位，不得循环重连。
	a.workspaces = []workspace{{
		ID:        "w1",
		Name:      "missing-ws",
		Missing:   true,
		Terminals: []terminalInfo{{ID: "same-t", Running: true}},
	}}
	w := &a.workspaces[0]
	ids := [maxColumns]string{"same-t"}
	a.ensurePanes(ids)
	t.Cleanup(func() { a.ensurePanes([maxColumns]string{}) })
	first := a.panes[0]
	if first == nil {
		t.Fatal("expected initial pane view")
	}
	first.term.Resize(80, 24)

	deadline := time.Now().Add(2 * time.Second)
	for first.conn.OpenErr() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if first.conn.OpenErr() == nil {
		t.Fatal("expected handshake OpenErr on missing workspace terminal")
	}
	// 执行 OnExit 排队的 UI 回调：应保留占位视图且不触发重连。
	time.Sleep(30 * time.Millisecond)
	a.runPending()
	if a.panes[0] != first {
		t.Fatal("missing workspace OnExit should keep dead view instead of tight reconnect loop")
	}
	a.ensurePanes(ids)
	if a.panes[0] != first || attempts.Load() != 1 {
		t.Fatalf("missing workspace ensurePanes should reuse view without reconnecting: same=%v attempts=%d", a.panes[0] == first, attempts.Load())
	}

	// 目录重定位/恢复后：ensurePanes 应立刻淘汰 OpenErr 死视图并重新建立连接。
	fail.Store(false)
	w.Missing = false
	a.ensurePanes(ids)
	second := a.panes[0]
	if second == nil || second == first {
		t.Fatal("recovered workspace should replace OpenErr dead view with a new pane")
	}
	second.term.Resize(80, 24)
	select {
	case <-attached:
	case <-time.After(2 * time.Second):
		t.Fatal("recovered workspace did not reconnect")
	}
	if attempts.Load() != 2 {
		t.Fatalf("reconnect attempts = %d, want 2", attempts.Load())
	}
}
