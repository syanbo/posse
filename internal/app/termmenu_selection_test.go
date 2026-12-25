package app

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/locales"
)

func TestJoinSelectionSingleLine(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "wrapped ssh command",
			in: "ssh -t -i ~/.ssh/id_laoyuegou lygpacker@172.31.10.9 'sudo sh -c \"echo \\\"172.31.10.6 zealot\\\"\"\n" +
				"      >> /etc/hosts && curl -sI https://zealot.corp.laoyuegou.com/api/health | grep -iE\n" +
				"      \"HTTP/|REMOTE|x-server\"'",
			want: "ssh -t -i ~/.ssh/id_laoyuegou lygpacker@172.31.10.9 'sudo sh -c \"echo \\\"172.31.10.6 zealot\\\"\" >> /etc/hosts && curl -sI https://zealot.corp.laoyuegou.com/api/health | grep -iE \"HTTP/|REMOTE|x-server\"'",
		},
		{
			name: "wrapped https url joins directly",
			in:   "https://example.com/very/long/\n  path/to/resource?a=1\n  &b=2",
			want: "https://example.com/very/long/path/to/resource?a=1&b=2",
		},
		{
			name: "wrapped url with dashed path segment after slash joins directly",
			in:   "https://example.com/api/\n  -v2/health",
			want: "https://example.com/api/-v2/health",
		},
		{
			name: "two separate urls join with space",
			in:   "https://example.com/a\nhttps://example.com/b",
			want: "https://example.com/a https://example.com/b",
		},
		{
			name: "url followed by cli flags or pipe joins with space",
			in:   "https://example.com/api/health\n--max-time=5\n-H\n|jq",
			want: "https://example.com/api/health --max-time=5 -H |jq",
		},
		{
			name: "wrapped path joins directly",
			in:   "/Users/dengbo/Desktop/AI/\n  Apps/posse/internal/\n  app/termmenu.go",
			want: "/Users/dengbo/Desktop/AI/Apps/posse/internal/app/termmenu.go",
		},
		{
			name: "relative wrapped path joins directly",
			in:   "./internal/app/\n  termmenu.go",
			want: "./internal/app/termmenu.go",
		},
		{
			name: "directory listing joins with space",
			in:   "cmd/\ninternal/\nlocales/",
			want: "cmd/ internal/ locales/",
		},
		{
			name: "two absolute paths join with space",
			in:   "/tmp/a/\n/var/log/b",
			want: "/tmp/a/ /var/log/b",
		},
		{
			name: "path followed by short flag joins with space",
			in:   "/tmp/a/\n-rf",
			want: "/tmp/a/ -rf",
		},
		{
			name: "explicit backslash continuation with space and tab",
			in:   "curl -sI \\\n  -H 'Accept: application/json'\t\\\n  https://example.com",
			want: "curl -sI -H 'Accept: application/json' https://example.com",
		},
		{
			name: "odd consecutive backslashes trim only continuation slash",
			in:   "echo \\\\\\\n  next",
			want: "echo \\\\ next",
		},
		{
			name: "even consecutive backslashes preserved",
			in:   "echo \\\\\n  next",
			want: "echo \\\\ next",
		},
		{
			name: "two plain words join with space",
			in:   "alpha\nbeta",
			want: "alpha beta",
		},
		{
			name: "ignores blank lines",
			in:   "\n  echo hi  \n\n  echo bye \n",
			want: "echo hi echo bye",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := joinSelectionSingleLine(tc.in); got != tc.want {
				t.Fatalf("joinSelectionSingleLine() =\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}
}

func TestTermCopySingleLineShortcut(t *testing.T) {
	a := previewApp(t)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	conn := &recordConn{nopConn: nopConn{done}}
	term, err := terminal.New(terminal.Options{Conn: conn, Font: a.termFont()})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	tv := &termView{id: "t1", term: term}
	a.panes[0] = tv
	term.Feed([]byte("      ssh host 'cmd1\r\n      && cmd2'"))
	tt := newPreviewTester(a, true)
	tt.Frame()

	var copied []string
	origWrite := writeTextClipboard
	writeTextClipboard = func(s string) { copied = append(copied, s) }
	t.Cleanup(func() { writeTextClipboard = origWrite })

	// 无选区时不拦截按键。
	if a.termKey(tv, "t1", ui.Cmd|ui.Shift, ui.KeyC) {
		t.Fatal("expected termCopySingleLine to return false with empty selection")
	}
	if len(copied) != 0 {
		t.Fatalf("unexpected clipboard write: %v", copied)
	}

	// 选中全部两行后，按 ⇧⌘C 合并成单行写入剪贴板并递增 copySeq。
	term.SelectAll()
	tt.Frame()
	if got := term.Selection(); got != "ssh host 'cmd1\n&& cmd2'" {
		t.Fatalf("Selection() = %q, want %q", got, "ssh host 'cmd1\n&& cmd2'")
	}
	seqBefore := tv.copySeq.Load()
	if !a.termKey(tv, "t1", ui.Cmd|ui.Shift, ui.KeyC) {
		t.Fatal("expected termCopySingleLine to handle ⇧⌘C when selection exists")
	}
	if tv.copySeq.Load() != seqBefore+1 {
		t.Fatalf("copySeq = %d, want %d", tv.copySeq.Load(), seqBefore+1)
	}
	if len(copied) != 1 || copied[0] != "ssh host 'cmd1 && cmd2'" {
		t.Fatalf("copied = %q, want %q", copied, "ssh host 'cmd1 && cmd2'")
	}
}

func TestTermMenuSnapshotSingleLineCopyAndStability(t *testing.T) {
	a := previewApp(t)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	conn := &recordConn{nopConn: nopConn{done}}
	term, err := terminal.New(terminal.Options{Conn: conn, Font: a.termFont()})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	tv := &termView{id: "t1", term: term}
	lm := appL()

	// 单行选区不显示“合并为单行复制”。
	singleSeq := 0
	singleMenu := newPopMenu(&singleSeq, -1)
	a.termMenuSnapshot(lm, singleMenu, tv, "t1", false, "single line")
	for _, it := range singleMenu.items {
		if it.label == lm.TermCopySingleLine() {
			t.Fatalf("single-line selection should not show %q", lm.TermCopySingleLine())
		}
	}

	// 多行选区显示“合并为单行复制”，且以同一快照执行第二遍点击不会因终端并发变化错位触发粘贴。
	var copied []string
	origWrite := writeTextClipboard
	writeTextClipboard = func(s string) { copied = append(copied, s) }
	t.Cleanup(func() { writeTextClipboard = origWrite })

	const multi = "ssh host 'echo 1\n&& echo 2'"
	pass1Seq := 0
	pass1 := newPopMenu(&pass1Seq, -1)
	a.termMenuSnapshot(lm, pass1, tv, "t1", false, multi)
	targetSeq := 0
	for _, it := range pass1.items {
		if it.label == lm.TermCopySingleLine() {
			targetSeq = it.seq
			break
		}
	}
	if targetSeq == 0 {
		t.Fatalf("multi-line selection missing %q menu item", lm.TermCopySingleLine())
	}

	// 模拟第二遍执行前底层终端选区已被并发输出清空，使用同帧快照仍精确命中单行复制而非粘贴。
	seqBefore := tv.copySeq.Load()
	pass2Seq := 0
	pass2 := newPopMenu(&pass2Seq, targetSeq)
	a.termMenuSnapshot(lm, pass2, tv, "t1", false, multi)
	if tv.copySeq.Load() != seqBefore+1 {
		t.Fatalf("copySeq = %d, want %d", tv.copySeq.Load(), seqBefore+1)
	}
	if len(copied) != 1 || copied[0] != "ssh host 'echo 1 && echo 2'" {
		t.Fatalf("copied = %q, want %q", copied, "ssh host 'echo 1 && echo 2'")
	}
}

func TestTermMenuSelectionInsertAndSend(t *testing.T) {
	m := locales.In("zh-Hans")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })

	var clipboardWrites []string
	origWrite := writeTextClipboard
	writeTextClipboard = func(s string) { clipboardWrites = append(clipboardWrites, s) }
	t.Cleanup(func() { writeTextClipboard = origWrite })

	newTestTerm := func(bracketed bool) (*terminal.Terminal, *captureTermConn) {
		t.Helper()
		conn := &captureTermConn{done: done, wrote: make(chan struct{}, 8)}
		tm, err := terminal.New(terminal.Options{Conn: conn, Font: terminal.Font{Family: termFontFamily, Size: defaultFontSize}})
		if err != nil {
			t.Skip("terminal unavailable:", err)
		}
		t.Cleanup(func() { tm.Close() })
		if bracketed {
			tm.Feed([]byte("\x1b[?2004h"))
		}
		return tm, conn
	}

	waitWritten := func(conn *captureTermConn, want string) string {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if got := conn.String(); strings.Contains(got, want) {
				return got
			}
			time.Sleep(10 * time.Millisecond)
		}
		return conn.String()
	}

	findMenuItem := func(items []*menuItem, label string) (int, *menuItem, bool) {
		for i, it := range items {
			if it.label == label {
				return i, it, true
			}
		}
		return -1, nil, false
	}

	chooseTermMenu := func(a *app, tv *termView, st termMenuState, label string) {
		t.Helper()
		pass1 := newPopMenu(new(int), -1)
		a.termMenuWithState(m, pass1, tv, st)
		_, it, ok := findMenuItem(pass1.items, label)
		if !ok {
			t.Fatalf("menu missing %q: %+v", label, pass1.items)
		}
		if it.disabled {
			t.Fatalf("menu item %q unexpectedly disabled", label)
		}
		a.termMenuWithState(m, newPopMenu(new(int), it.seq), tv, st)
	}

	a := &app{
		selected: "w1",
		workspaces: []workspace{{
			ID: "w1",
			Terminals: []terminalInfo{
				{ID: "t-shell", WorkspaceID: "w1", Title: "zsh", Running: true, RunGen: 1},
				{ID: "t-agent", WorkspaceID: "w1", Agent: "claude", Running: true, RunGen: 1},
				{ID: "t-wait", WorkspaceID: "w1", Agent: "claude", Running: true, RunGen: 1, AgentState: &agentState{Status: agent.StatusWaiting}},
				{ID: "t-disc", WorkspaceID: "w1", Agent: "codex", Running: true, RunGen: 1},
			},
		}},
		activeTerm: map[string]string{"w1": "t-shell"},
	}
	a.indexWorkspaces()

	// 1. 菜单可见性与位置：无选区不显示；有单行/多行选区紧跟在复制项之后；纯控制字符选区禁用。
	tmMenu, _ := newTestTerm(false)
	tvMenu := &termView{id: "t-shell", term: tmMenu}
	a.panes[0] = tvMenu

	noSel := a.captureTermMenuState(tvMenu, "t-shell")
	noSel.sel = ""
	pmNoSel := newPopMenu(new(int), -1)
	a.termMenuWithState(m, pmNoSel, tvMenu, noSel)
	if _, _, ok := findMenuItem(pmNoSel.items, m.TermInsertSelection()); ok {
		t.Fatal("empty selection must not show TermInsertSelection")
	}
	if _, _, ok := findMenuItem(pmNoSel.items, m.TermSendSelection()); ok {
		t.Fatal("empty selection must not show TermSendSelection")
	}

	singleSel := noSel
	singleSel.sel = "echo hi"
	pmSingle := newPopMenu(new(int), -1)
	a.termMenuWithState(m, pmSingle, tvMenu, singleSel)
	copyIdx, _, okCopy := findMenuItem(pmSingle.items, m.CommonCopy())
	insIdx, insIt, okIns := findMenuItem(pmSingle.items, m.TermInsertSelection())
	sendIdx, sendIt, okSend := findMenuItem(pmSingle.items, m.TermSendSelection())
	if !okCopy || !okIns || !okSend || insIdx != copyIdx+1 || sendIdx != copyIdx+2 {
		t.Fatalf("single-line menu order wrong: copy=%d insert=%d send=%d items=%+v", copyIdx, insIdx, sendIdx, pmSingle.items)
	}
	if insIt.disabled || sendIt.disabled {
		t.Fatalf("writable single-line selection items should be enabled: insert=%v send=%v", insIt.disabled, sendIt.disabled)
	}

	multiSel := noSel
	multiSel.sel = "echo one\necho two"
	pmMulti := newPopMenu(new(int), -1)
	a.termMenuWithState(m, pmMulti, tvMenu, multiSel)
	slIdx, _, okSL := findMenuItem(pmMulti.items, m.TermCopySingleLine())
	insIdx, _, okIns = findMenuItem(pmMulti.items, m.TermInsertSelection())
	sendIdx, _, okSend = findMenuItem(pmMulti.items, m.TermSendSelection())
	if !okSL || !okIns || !okSend || insIdx != slIdx+1 || sendIdx != slIdx+2 {
		t.Fatalf("multi-line menu order wrong: singleLine=%d insert=%d send=%d items=%+v", slIdx, insIdx, sendIdx, pmMulti.items)
	}

	ctrlOnlySel := noSel
	ctrlOnlySel.sel = "\x1b\r\x07"
	pmCtrl := newPopMenu(new(int), -1)
	a.termMenuWithState(m, pmCtrl, tvMenu, ctrlOnlySel)
	_, insCtrl, okInsCtrl := findMenuItem(pmCtrl.items, m.TermInsertSelection())
	_, sendCtrl, okSendCtrl := findMenuItem(pmCtrl.items, m.TermSendSelection())
	if !okInsCtrl || !okSendCtrl || !insCtrl.disabled || !sendCtrl.disabled {
		t.Fatalf("control-only selection should disable both items: insert=(%v,%v) send=(%v,%v)", okInsCtrl, insCtrl.disabled, okSendCtrl, sendCtrl.disabled)
	}

	// 2. 点击「填入终端」：仅 Paste 清理后的选中文本、不发 \r、不写系统剪贴板、聚焦终端。
	tmIns, connIns := newTestTerm(false)
	tvIns := &termView{id: "t-shell", term: tmIns}
	a.panes[0] = tvIns
	a.focusTerm = false
	stIns := a.captureTermMenuState(tvIns, "t-shell")
	stIns.sel = "\x1bhello world\r"
	chooseTermMenu(a, tvIns, stIns, m.TermInsertSelection())
	gotIns := waitWritten(connIns, "hello world")
	if gotIns != "hello world" || strings.Contains(gotIns, "\r") {
		t.Fatalf("insert wrote %q, want %q without CR", gotIns, "hello world")
	}
	if !a.focusTerm {
		t.Fatal("insert should restore terminal focus")
	}
	if len(clipboardWrites) != 0 {
		t.Fatalf("insert must not write system clipboard, got %v", clipboardWrites)
	}

	// 3. 点击「直接发送」：普通 shell 不弹确认框、执行 Paste + \r、不写系统剪贴板。
	tmSend, connSend := newTestTerm(false)
	tvSend := &termView{id: "t-shell", term: tmSend}
	a.panes[0] = tvSend
	a.confirming = false
	a.confirmTitle = ""
	a.focusTerm = false
	stSend := a.captureTermMenuState(tvSend, "t-shell")
	stSend.sel = "ls -la"
	chooseTermMenu(a, tvSend, stSend, m.TermSendSelection())
	gotSend := waitWritten(connSend, "ls -la\r")
	if gotSend != "ls -la\r" {
		t.Fatalf("shell send wrote %q, want %q", gotSend, "ls -la\r")
	}
	if a.confirming || a.confirmTitle != "" {
		t.Fatalf("shell direct send must not show confirm dialog: confirming=%v title=%q", a.confirming, a.confirmTitle)
	}
	if !a.focusTerm {
		t.Fatal("send should restore terminal focus")
	}
	if len(clipboardWrites) != 0 {
		t.Fatalf("send must not write system clipboard, got %v", clipboardWrites)
	}

	// 4. 多行选区：Bracketed Paste 开启时保留换行，关闭时折叠为单行。
	tmBPOn, connBPOn := newTestTerm(true)
	tvBPOn := &termView{id: "t-agent", term: tmBPOn}
	a.panes[0] = tvBPOn
	stBPOn := a.captureTermMenuState(tvBPOn, "t-agent")
	stBPOn.sel = "line one\nline two"
	chooseTermMenu(a, tvBPOn, stBPOn, m.TermInsertSelection())
	gotBPOnIns := waitWritten(connBPOn, "\x1b[200~line one\nline two\x1b[201~")
	if gotBPOnIns != "\x1b[200~line one\nline two\x1b[201~" || strings.Contains(gotBPOnIns, "\r") {
		t.Fatalf("bracketed insert wrote %q, want multiline bracketed paste without CR", gotBPOnIns)
	}

	tmBPOnSend, connBPOnSend := newTestTerm(true)
	tvBPOnSend := &termView{id: "t-agent", term: tmBPOnSend}
	a.panes[0] = tvBPOnSend
	stBPOnSend := a.captureTermMenuState(tvBPOnSend, "t-agent")
	stBPOnSend.sel = "line one\nline two"
	chooseTermMenu(a, tvBPOnSend, stBPOnSend, m.TermSendSelection())
	gotBPOnSend := waitWritten(connBPOnSend, "\x1b[200~line one\nline two\x1b[201~\r")
	if gotBPOnSend != "\x1b[200~line one\nline two\x1b[201~\r" {
		t.Fatalf("bracketed send wrote %q, want multiline bracketed paste + CR", gotBPOnSend)
	}

	tmBPOff, connBPOff := newTestTerm(false)
	tvBPOff := &termView{id: "t-shell", term: tmBPOff}
	a.panes[0] = tvBPOff
	stBPOff := a.captureTermMenuState(tvBPOff, "t-shell")
	stBPOff.sel = "echo one\necho two"
	chooseTermMenu(a, tvBPOff, stBPOff, m.TermSendSelection())
	gotBPOff := waitWritten(connBPOff, "echo one echo two\r")
	if strings.Contains(gotBPOff, "\n") || gotBPOff != "echo one echo two\r" {
		t.Fatalf("non-bracketed multiline send wrote %q, want flattened single line + CR", gotBPOff)
	}

	// 5. Agent 等待审批态：「直接发送」拦截并提示等待错误，「填入终端」仍可粘贴不发回车。
	tmWait, connWait := newTestTerm(true)
	tvWait := &termView{id: "t-wait", term: tmWait}
	a.panes[0] = tvWait
	a.err = ""
	stWait := a.captureTermMenuState(tvWait, "t-wait")
	stWait.sel = "approve"
	chooseTermMenu(a, tvWait, stWait, m.TermSendSelection())
	wantWaitErr := m.CheatsheetAgentWaiting(agentTitle("claude"))
	if a.err != wantWaitErr {
		t.Fatalf("waiting agent send err = %q, want %q", a.err, wantWaitErr)
	}
	if connWait.String() != "" {
		t.Fatalf("waiting agent must not receive bytes on send, got %q", connWait.String())
	}
	chooseTermMenu(a, tvWait, stWait, m.TermInsertSelection())
	gotWaitIns := waitWritten(connWait, "\x1b[200~approve\x1b[201~")
	if strings.Contains(gotWaitIns, "\r") || gotWaitIns != "\x1b[200~approve\x1b[201~" {
		t.Fatalf("waiting agent insert wrote %q, want paste without CR", gotWaitIns)
	}

	// 6. 讨论内嵌终端同样支持选中填入/直接发送并将焦点回到讨论终端子标签。
	const roomKey = "local:r1"
	tmDisc, connDisc := newTestTerm(true)
	tvDisc := &termView{id: "t-disc", term: tmDisc}
	a.selected = discTabKey(roomKey)
	a.disc.termViews = map[string]*termView{"t-disc": tvDisc}
	a.disc.tabStates = map[string]*discTabState{
		roomKey: {
			tabs:   []discSubTab{{key: discTermTabKey("t-disc"), termID: "t-disc", wsID: "w1"}},
			active: discTermTabKey("t-disc"),
		},
	}
	a.disc.focusTermID = ""
	stDisc := a.captureTermMenuState(tvDisc, "t-disc")
	stDisc.sel = "check logs"
	chooseTermMenu(a, tvDisc, stDisc, m.TermSendSelection())
	gotDisc := waitWritten(connDisc, "\x1b[200~check logs\x1b[201~\r")
	if gotDisc != "\x1b[200~check logs\x1b[201~\r" {
		t.Fatalf("discussion terminal send wrote %q", gotDisc)
	}
	if a.disc.focusTermID != "t-disc" {
		t.Fatalf("discussion focusTermID = %q, want %q", a.disc.focusTermID, "t-disc")
	}

	// 7. 延迟回车前复核：请求失效、视图卸载、只读、ID/RunGen 变更或进入等待审批态均须拦截。
	a.selected = "w1"
	tmGuard, _ := newTestTerm(true)
	tvGuard := &termView{id: "t-agent", term: tmGuard}
	a.panes[0] = tvGuard
	req := a.request()
	if !a.canWriteTermSelection(m, req, tvGuard, "t-agent", 1, true, true) {
		t.Fatal("baseline canWriteTermSelection should succeed")
	}
	// RunGen 变更
	a.workspaces[0].Terminals[1].RunGen = 2
	if a.canWriteTermSelection(m, req, tvGuard, "t-agent", 1, true, true) {
		t.Fatal("changed RunGen must fail canWriteTermSelection")
	}
	a.workspaces[0].Terminals[1].RunGen = 1
	// 目标 ID 变更
	if a.canWriteTermSelection(m, req, tvGuard, "t-other", 1, true, true) {
		t.Fatal("mismatched terminal ID must fail canWriteTermSelection")
	}
	// 进入等待审批态
	a.err = ""
	a.workspaces[0].Terminals[1].AgentState = &agentState{Status: agent.StatusWaiting}
	if a.canWriteTermSelection(m, req, tvGuard, "t-agent", 1, true, true) {
		t.Fatal("waiting agent must fail canWriteTermSelection")
	}
	if a.err != wantWaitErr {
		t.Fatalf("waiting guard err = %q, want %q", a.err, wantWaitErr)
	}
	a.workspaces[0].Terminals[1].AgentState = nil
	// 视图卸载
	a.panes[0] = nil
	if a.canWriteTermSelection(m, req, tvGuard, "t-agent", 1, true, true) {
		t.Fatal("unmounted view must fail canWriteTermSelection")
	}
	a.panes[0] = tvGuard
	// 变为只读
	tmROGuard, err := terminal.New(terminal.Options{Conn: &captureTermConn{done: done, wrote: make(chan struct{}, 8)}, ReadOnly: true})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { tmROGuard.Close() })
	tvROGuard := &termView{id: "t-agent", term: tmROGuard}
	a.panes[0] = tvROGuard
	if a.canWriteTermSelection(m, req, tvROGuard, "t-agent", 1, true, true) {
		t.Fatal("read-only terminal must fail canWriteTermSelection")
	}
	a.panes[0] = tvGuard
	// 请求换代失权
	a.viewGeneration.Add(1)
	if a.canWriteTermSelection(m, req, tvGuard, "t-agent", 1, true, true) {
		t.Fatal("stale request generation must fail canWriteTermSelection")
	}
}

func TestTermMenuSelectionInWindowAsyncEnterGuards(t *testing.T) {
	m := locales.In("zh-Hans")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })

	tm1, conn1 := newSnippetTestTerm(t, done)
	a := &app{
		selected: "w1",
		workspaces: []workspace{{
			ID:        "w1",
			Terminals: []terminalInfo{{ID: "t1", WorkspaceID: "w1", Agent: "claude", Running: true, RunGen: 1}},
		}},
		activeTerm: map[string]string{"w1": "t1"},
	}
	a.indexWorkspaces()
	tv1 := &termView{id: "t1", term: tm1, runGen: 1, painted: true, attached: time.Now()}
	a.panes[0] = tv1

	var trigger func()
	tt := newTester(func() {
		ui.Button("trigger-term-sel-send").OnClick(func() {
			if trigger != nil {
				fn := trigger
				trigger = nil
				fn()
			}
		})
	}, 400, 300)
	tt.Frame()
	runInWindow := func(fn func()) {
		trigger = fn
		if err := tt.Click("trigger-term-sel-send"); err != nil {
			t.Fatalf("click trigger: %v", err)
		}
	}

	// 1. 窗口态下「直接发送」：立即粘贴，未满 120ms 不发回车，满 120ms 后补发 CR。
	st1 := a.captureTermMenuState(tv1, "t1")
	st1.sel = "run check"
	runInWindow(func() {
		a.applyTermSelection(m, tv1, st1, sanitizeForTerminal(st1.sel), true)
	})
	if !waitConnContains(conn1, "\x1b[200~run check\x1b[201~", time.Second) {
		t.Fatalf("expected immediate paste in window, got %q", conn1.String())
	}
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	if strings.Contains(conn1.String(), "\r") {
		t.Fatalf("CR sent too early before 120ms elapsed: %q", conn1.String())
	}
	tt.Advance(80 * time.Millisecond)
	tt.Frame()
	if !waitConnContains(conn1, "\x1b[200~run check\x1b[201~\r", time.Second) {
		t.Fatalf("expected CR after 120ms timer fired, got %q", conn1.String())
	}

	// 2. 120ms 窗口内 Agent 进入等待审批态：到期拦截 CR 并提示等待错误。
	tmWait, connWait := newSnippetTestTerm(t, done)
	tvWait := &termView{id: "t1", term: tmWait, runGen: 1, painted: true, attached: time.Now()}
	a.panes[0] = tvWait
	a.err = ""
	stWait := a.captureTermMenuState(tvWait, "t1")
	stWait.sel = "continue"
	runInWindow(func() {
		a.applyTermSelection(m, tvWait, stWait, sanitizeForTerminal(stWait.sel), true)
	})
	if !waitConnContains(connWait, "\x1b[200~continue\x1b[201~", time.Second) {
		t.Fatalf("expected initial paste, got %q", connWait.String())
	}
	tt.Advance(50 * time.Millisecond)
	a.workspaces[0].Terminals[0].AgentState = &agentState{Status: agent.StatusWaiting}
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	wantWaitErr := m.CheatsheetAgentWaiting(agentTitle("claude"))
	if strings.Contains(connWait.String(), "\r") || a.err != wantWaitErr {
		t.Fatalf("must abort CR on StatusWaiting during 120ms: bytes=%q err=%q wantErr=%q", connWait.String(), a.err, wantWaitErr)
	}

	// 3. 120ms 窗口内终端 RunGen 变更：到期拦截 CR。
	a.workspaces[0].Terminals[0].AgentState = nil
	tmGen, connGen := newSnippetTestTerm(t, done)
	tvGen := &termView{id: "t1", term: tmGen, runGen: 1, painted: true, attached: time.Now()}
	a.panes[0] = tvGen
	stGen := a.captureTermMenuState(tvGen, "t1")
	stGen.sel = "status"
	runInWindow(func() {
		a.applyTermSelection(m, tvGen, stGen, sanitizeForTerminal(stGen.sel), true)
	})
	if !waitConnContains(connGen, "\x1b[200~status\x1b[201~", time.Second) {
		t.Fatalf("expected initial paste, got %q", connGen.String())
	}
	tt.Advance(50 * time.Millisecond)
	a.workspaces[0].Terminals[0].RunGen = 2
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	if strings.Contains(connGen.String(), "\r") {
		t.Fatalf("must abort CR when RunGen changed during 120ms: bytes=%q", connGen.String())
	}
}
