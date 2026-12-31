package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/locales"
)

func newSnippetTestTerm(t *testing.T, done chan struct{}) (*terminal.Terminal, *captureTermConn) {
	t.Helper()
	conn := &captureTermConn{done: done, wrote: make(chan struct{}, 8)}
	light, dark := terminalThemes()
	tm, err := terminal.New(terminal.Options{
		Conn:      conn,
		Font:      terminal.Font{Family: termFontFamily, Size: defaultFontSize},
		Theme:     light,
		DarkTheme: dark,
	})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { tm.Close() })
	tm.Feed([]byte("\x1b[?2004h"))
	return tm, conn
}

func TestSnippetsPersistenceCorruptBackupAndRecovery(t *testing.T) {
	home := t.TempDir()
	l := locales.In("zh-Hans")

	// 1. 首次文件不存在时返回默认预置片段
	items := loadPromptSnippets(home, l)
	if len(items) < 3 {
		t.Fatalf("expected default snippets, got %+v", items)
	}

	// 2. 新增、编辑并持久化到 snippets.json
	a := &app{home: home}
	st := a.ensureSnippetsLoaded(l)
	a.startEditSnippet(nil)
	st.titleSig.Set("排查并发")
	st.textSig.Set("检查这段代码的锁顺序与竞态条件")
	if !a.saveEditSnippet() {
		t.Fatal("saveEditSnippet should succeed for non-empty content")
	}
	if len(st.items) != len(items)+1 || st.items[0].Title != "排查并发" {
		t.Fatalf("unexpected items after add: %+v", st.items)
	}
	addedID := st.items[0].ID

	// 编辑已有条目
	a.startEditSnippet(&st.items[0])
	st.titleSig.Set("并发审查")
	st.textSig.Set("检查锁顺序、goroutine 泄漏和竞态")
	if !a.saveEditSnippet() {
		t.Fatal("saveEditSnippet edit should succeed")
	}
	reloaded := loadPromptSnippets(home, l)
	if len(reloaded) != len(st.items) || reloaded[0].ID != addedID || reloaded[0].Title != "并发审查" {
		t.Fatalf("reloaded = %+v, want edited item at head", reloaded)
	}

	// 3. 删除全部片段后，重载不得复活默认条目
	for len(st.items) > 0 {
		a.deleteSnippet(st.items[0].ID)
	}
	afterEmpty := loadPromptSnippets(home, l)
	if len(afterEmpty) != 0 {
		t.Fatalf("emptied snippets should stay empty on reload, got %+v", afterEmpty)
	}

	// 4. 损坏的 JSON 只读加载返回空且不覆盖磁盘原文件；若随后新建保存，自动备份原文件到 snippets.json.bak
	bad := "{broken"
	snipFile := filepath.Join(home, snippetsFileName)
	if err := os.WriteFile(snipFile, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadPromptSnippets(home, l); len(got) != 0 {
		t.Fatalf("corrupt snippets.json should return empty, got %+v", got)
	}
	raw, _ := os.ReadFile(snipFile)
	if string(raw) != bad {
		t.Fatalf("corrupt snippets.json must not be overwritten on read, got %q", string(raw))
	}

	aCorrupt := &app{home: home}
	stCorrupt := aCorrupt.ensureSnippetsLoaded(l)
	if !stCorrupt.corrupt || stCorrupt.loadErr == "" {
		t.Fatalf("expected corrupt=true and loadErr set, got corrupt=%v loadErr=%q", stCorrupt.corrupt, stCorrupt.loadErr)
	}
	aCorrupt.startEditSnippet(nil)
	stCorrupt.titleSig.Set("恢复后新建")
	stCorrupt.textSig.Set("保留损坏备份后再写入新片段")
	if !aCorrupt.saveEditSnippet() {
		t.Fatal("saveEditSnippet after corrupt load should succeed after backup")
	}
	bakRaw, err := os.ReadFile(filepath.Join(home, snippetsBackupFileName))
	if err != nil {
		t.Fatalf("expected corrupt backup %s: %v", snippetsBackupFileName, err)
	}
	if string(bakRaw) != bad {
		t.Fatalf("backup content = %q, want %q", string(bakRaw), bad)
	}
	if stCorrupt.corrupt || stCorrupt.loadErr != "" {
		t.Fatalf("corrupt flags should clear after clean save, got corrupt=%v loadErr=%q", stCorrupt.corrupt, stCorrupt.loadErr)
	}
	if afterSave := loadPromptSnippets(home, l); len(afterSave) != 1 || afterSave[0].Title != "恢复后新建" {
		t.Fatalf("afterSave = %+v, want saved snippet", afterSave)
	}
}

func TestSnippetsFilterAndDisplayFallback(t *testing.T) {
	items := []promptSnippet{
		{ID: "1", Title: "审查代码", Text: "重点看边界条件"},
		{ID: "2", Title: "", Text: "先复述目的\n确认范围后再改"},
	}
	if got := filterPromptSnippets(items, "边界"); len(got) != 1 || got[0].ID != "1" {
		t.Fatalf("filter by body = %+v", got)
	}
	if got := filterPromptSnippets(items, "复述"); len(got) != 1 || got[0].ID != "2" {
		t.Fatalf("filter by untitled first line = %+v", got)
	}
	if got := snippetDisplayTitle(items[1]); got != "先复述目的" {
		t.Fatalf("snippetDisplayTitle = %q, want first line", got)
	}
	if got := snippetDisplayPreview(items[1]); got != "确认范围后再改" {
		t.Fatalf("snippetDisplayPreview = %q, want second line", got)
	}
}

func TestSnippetsApplyInsertSendWaitingAndShellConfirm(t *testing.T) {
	m := locales.In("zh-Hans")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })

	tmAgent, connAgent := newSnippetTestTerm(t, done)
	a := &app{
		home:     t.TempDir(),
		selected: "w1",
		workspaces: []workspace{{
			ID: "w1",
			Terminals: []terminalInfo{
				{ID: "t-agent", WorkspaceID: "w1", Agent: "claude", Running: true},
				{ID: "t-shell", WorkspaceID: "w1", Agent: "", Title: "zsh", Running: true},
				{ID: "t-exited", WorkspaceID: "w1", Agent: "", Title: "zsh", Running: false},
				{ID: "t-lost", WorkspaceID: "w1", Agent: "claude", Running: true, Lost: true},
			},
		}},
		activeTerm: map[string]string{"w1": "t-agent"},
	}
	a.indexWorkspaces()
	a.panes[0] = &termView{id: "t-agent", term: tmAgent, attached: time.Now()}
	item := promptSnippet{ID: "s1", Title: "复述", Text: "先复述我想要达成什么目的"}

	// 1. 「输入」仅粘贴文本，不发回车
	a.snippetsToggleForTest(true)
	a.applySnippet(m, item, false)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(connAgent.String(), "\x1b[200~先复述我想要达成什么目的\x1b[201~") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	gotInsert := connAgent.String()
	if !strings.Contains(gotInsert, "\x1b[200~先复述我想要达成什么目的\x1b[201~") || strings.Contains(gotInsert, "\r") {
		t.Fatalf("insert bytes = %q, want bracketed paste without CR", gotInsert)
	}
	if a.snippets.open {
		t.Fatal("popover should close after insert")
	}

	// 2. 「发送」粘贴文本并回车提交
	tmSend, connSend := newSnippetTestTerm(t, done)
	a.panes[0] = &termView{id: "t-agent", term: tmSend, attached: time.Now()}
	a.snippetsToggleForTest(true)
	a.applySnippet(m, item, true)
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(connSend.String(), "\x1b[200~先复述我想要达成什么目的\x1b[201~\r") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := connSend.String(); !strings.Contains(got, "\x1b[200~先复述我想要达成什么目的\x1b[201~\r") {
		t.Fatalf("send bytes = %q, want bracketed paste followed by CR", got)
	}

	// 3. Agent 处于等待审批态时拦截「发送」
	a.workspaces[0].Terminals[0].AgentState = &agentState{Status: agent.StatusWaiting}
	a.err = ""
	tmWait, connWait := newSnippetTestTerm(t, done)
	a.panes[0] = &termView{id: "t-agent", term: tmWait, attached: time.Now()}
	a.applySnippet(m, item, true)
	if a.err == "" {
		t.Fatal("expected waiting error when sending to waiting agent")
	}
	if connWait.String() != "" {
		t.Fatalf("must not write to waiting agent PTY, got %q", connWait.String())
	}

	// 4. 普通 Shell：「输入」免确认直接粘贴，「发送」弹确认框确认后才执行
	tmShell, connShell := newSnippetTestTerm(t, done)
	a.activeTerm["w1"] = "t-shell"
	a.panes[0] = &termView{id: "t-shell", term: tmShell, attached: time.Now()}
	a.confirmTitle = ""
	a.applySnippet(m, item, true)
	if a.confirmTitle != m.SnippetsSendShellTitle() {
		t.Fatalf("confirmTitle = %q, want %q", a.confirmTitle, m.SnippetsSendShellTitle())
	}
	if connShell.String() != "" {
		t.Fatalf("shell must not receive bytes before confirmation, got %q", connShell.String())
	}
	if a.confirmDo == nil {
		t.Fatal("confirmDo should be set for shell send")
	}
	a.confirmDo()
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(connShell.String(), "\x1b[200~先复述我想要达成什么目的\x1b[201~\r") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := connShell.String(); !strings.Contains(got, "\x1b[200~先复述我想要达成什么目的\x1b[201~\r") {
		t.Fatalf("confirmed shell send bytes = %q, want bracketed paste + CR", got)
	}

	// 5. 普通 Shell 确认框停留期间若关闭了括号粘贴，确认时刻须重算并压平多行文本，防止逐行回车执行
	tmMulti, connMulti := newSnippetTestTerm(t, done)
	a.panes[0] = &termView{id: "t-shell", term: tmMulti, attached: time.Now()}
	multiItem := promptSnippet{ID: "s-multi", Title: "多行", Text: "echo first\necho second"}
	a.confirmDo = nil
	a.applySnippet(m, multiItem, true)
	if a.confirmDo == nil {
		t.Fatal("expected confirmDo for multi-line shell send")
	}
	// 模拟确认前前台 TUI 退出关闭括号粘贴（?2004l）
	tmMulti.Feed([]byte("\x1b[?2004l"))
	a.confirmDo()
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(connMulti.String(), "echo first echo second\r") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	gotMulti := connMulti.String()
	if strings.Contains(gotMulti, "\n") || !strings.Contains(gotMulti, "echo first echo second\r") {
		t.Fatalf("multi-line shell send after bracketed paste off = %q, want flattened single line + CR", gotMulti)
	}

	// 6. 普通 Shell 确认框停留期间视图换代（viewGeneration 变化）或终端进入等待审批态时，确认回调必须拒绝写入
	tmStale, connStale := newSnippetTestTerm(t, done)
	a.panes[0] = &termView{id: "t-shell", term: tmStale, attached: time.Now()}
	a.confirmDo = nil
	a.applySnippet(m, item, true)
	savedConfirm := a.confirmDo
	a.viewGeneration.Add(1)
	savedConfirm()
	time.Sleep(30 * time.Millisecond)
	if connStale.String() != "" {
		t.Fatalf("stale viewGeneration confirmDo must not write, got %q", connStale.String())
	}

	// 7. 已退出（!Running）、失联（Lost）终端与文件标签均不可投递，已退出普通 Shell 也不得弹确认框
	tmExited, connExited := newSnippetTestTerm(t, done)
	a.activeTerm["w1"] = "t-exited"
	a.panes[0] = &termView{id: "t-exited", term: tmExited, attached: time.Now()}
	if a.resolveSnippetTarget().canDeliver(a.request()) {
		t.Fatal("exited terminal must not report canDeliver=true")
	}
	a.confirmTitle = ""
	a.err = ""
	a.applySnippet(m, item, true)
	if a.confirmTitle != "" || connExited.String() != "" || a.err != m.SnippetsNoTerminal() {
		t.Fatalf("exited shell send: confirm=%q wrote=%q err=%q, want no confirm and SnippetsNoTerminal", a.confirmTitle, connExited.String(), a.err)
	}

	tmLost, _ := newSnippetTestTerm(t, done)
	a.activeTerm["w1"] = "t-lost"
	a.panes[0] = &termView{id: "t-lost", term: tmLost, attached: time.Now()}
	if a.resolveSnippetTarget().canDeliver(a.request()) {
		t.Fatal("lost terminal must not report canDeliver=true")
	}

	a.activeTerm["w1"] = filesTabID
	a.err = ""
	a.applySnippet(m, item, false)
	if a.err != m.SnippetsNoTerminal() {
		t.Fatalf("err = %q, want %q", a.err, m.SnippetsNoTerminal())
	}
}

func TestSnippetsSplitColumnFocusCardModeAndDiscSubTab(t *testing.T) {
	m := locales.In("zh-Hans")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })

	tmSplit, connSplit := newSnippetTestTerm(t, done)
	tmDisc, connDisc := newSnippetTestTerm(t, done)
	a := &app{
		home:     t.TempDir(),
		selected: "w1",
		workspaces: []workspace{{
			ID: "w1",
			Terminals: []terminalInfo{
				{ID: "t-split", WorkspaceID: "w1", Agent: "claude", Running: true},
				{ID: "t-disc", WorkspaceID: "w1", Agent: "claude", Running: true, BotID: "bot1"},
			},
		}},
		activeTerm: map[string]string{"w1": "t-split"},
		cardMode:   map[string]bool{"t-split": true},
	}
	a.indexWorkspaces()
	// 左栏（col 0）挂载存活终端 t-split（且当前处于 B 面卡片流），右栏（col 1，当前焦点）查看文件标签
	a.split = true
	a.pane = 1
	a.cols = []colView{
		{id: "c0", tabs: []string{"t-split"}, active: "t-split"},
		{id: "c1", tabs: []string{"file:README.md"}, active: "file:README.md"},
	}
	a.panes[0] = &termView{id: "t-split", term: tmSplit, attached: time.Now()}
	a.panes[1] = nil

	item := promptSnippet{ID: "s1", Title: "定位", Text: "检查分栏焦点归还"}
	a.applySnippet(m, item, false)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(connSplit.String(), "检查分栏焦点归还") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(connSplit.String(), "检查分栏焦点归还") {
		t.Fatalf("split target did not receive snippet: %q", connSplit.String())
	}
	if a.pane != 0 {
		t.Fatalf("pane = %d, want 0 (focused column should switch back to target terminal column)", a.pane)
	}
	if a.isCardMode("t-split") {
		t.Fatal("inserting snippet into B-side card-mode terminal should switch back to A-side PTY")
	}
	if !a.focusTerm {
		t.Fatal("expected focusTerm=true on target pane 0")
	}

	// 切到机器人/讨论会话的内嵌终端子 Tab：可正常投递，且聚焦 disc.focusTermID 而不污染工作区 a.focusTerm
	a.focusTerm = false
	roomKey := "room_bot_1"
	a.selected = discTabKey(roomKey)
	tabSt := a.discTabsFor(roomKey)
	tabSt.tabs = []discSubTab{{key: discTermTabKey("t-disc"), termID: "t-disc", wsID: "w1"}}
	tabSt.active = discTermTabKey("t-disc")
	a.disc.termViews = map[string]*termView{
		"t-disc": {id: "t-disc", term: tmDisc, attached: time.Now()},
	}
	if !a.resolveSnippetTarget().canDeliver(a.request()) {
		t.Fatal("active discussion terminal sub-tab should report canDeliver=true")
	}
	a.applySnippet(m, item, false)
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(connDisc.String(), "检查分栏焦点归还") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(connDisc.String(), "检查分栏焦点归还") {
		t.Fatalf("disc terminal sub-tab did not receive snippet: %q", connDisc.String())
	}
	if a.disc.focusTermID != "t-disc" {
		t.Fatalf("disc.focusTermID = %q, want t-disc", a.disc.focusTermID)
	}
	if a.focusTerm {
		t.Fatal("delivering to discussion terminal sub-tab must not set workspace a.focusTerm=true")
	}
}

func TestSnippetsChatViewInsertAndDirectSendKeepCardMode(t *testing.T) {
	sock, fs := startFakeChatQueueServer(t)
	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID:          "t1",
		WorkspaceID: w.ID,
		Agent:       "claude",
		Title:       "Claude",
		Running:     true,
		AgentState:  &agentState{Status: agent.StatusIdle, SessionID: "sid-q-ui"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)
	m := locales.In("zh-Hans")

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 820)
	settle(tt)

	a.setCardMode("t1", true)
	waitCard(t, a, tt, "chat view ready", func() bool {
		cv := a.cardViews["t1"]
		return cv != nil && cv.usingChatStore() && tt.HasText("正在执行构建任务")
	})
	cv := a.cardViews["t1"]

	// 1. 对话视图内点填入片段：写入对话输入框且绝不切回终端视图
	target := a.resolveSnippetTarget()
	if target.kind != snippetTargetChat || !target.canDeliver(a.request()) {
		t.Fatalf("resolveSnippetTarget = %+v, want snippetTargetChat deliverable", target)
	}
	a.applySnippet(m, promptSnippet{ID: "sn1", Title: "复述", Text: "请先复述目标"}, false)
	settle(tt)
	if !a.isCardMode("t1") {
		t.Fatal("inserting snippet in chat view must NOT switch back to terminal")
	}
	if cv.comp.text != "请先复述目标" {
		t.Fatalf("comp.text = %q, want %q", cv.comp.text, "请先复述目标")
	}

	// 再次填入应追加在新行，不覆盖原草稿
	a.applySnippet(m, promptSnippet{ID: "sn2", Title: "补句", Text: "再列修改清单"}, false)
	settle(tt)
	if cv.comp.text != "请先复述目标\n再列修改清单" {
		t.Fatalf("appended comp.text = %q", cv.comp.text)
	}

	// 空闲态直发片段：直接走 session.chat.send，保持留在对话视图且保留输入框草稿
	a.applySnippet(m, promptSnippet{ID: "sn-idle", Title: "直发", Text: "总结本次改动"}, true)
	waitCard(t, a, tt, "idle snippet sent directly", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return len(fs.sentMsg) == 1 && fs.sentMsg[0] == "总结本次改动"
	})
	if !a.isCardMode("t1") || cv.comp.text != "请先复述目标\n再列修改清单" {
		t.Fatalf("idle direct send altered card mode or draft: card=%v text=%q", a.isCardMode("t1"), cv.comp.text)
	}

	// 2. 运行态直发片段：走常驻排队入队，保持留在对话视图，且不清空输入框原草稿
	w.Terminals[0].AgentState.Status = agent.StatusWorking
	a.markDirty()
	settle(tt)
	a.applySnippet(m, promptSnippet{ID: "sn3", Title: "审查", Text: "派给 Carbon 审查"}, true)
	waitCard(t, a, tt, "working snippet enqueued", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return len(fs.queue.Items) == 1 && fs.queue.Items[0].RawText == "派给 Carbon 审查"
	})
	if !a.isCardMode("t1") {
		t.Fatal("direct-sending snippet while working must NOT switch back to terminal")
	}
	if cv.comp.text != "请先复述目标\n再列修改清单" {
		t.Fatalf("direct-sending snippet must preserve composer draft, got %q", cv.comp.text)
	}

	// 3. 分栏焦点停在文件标签、另一栏为活跃对话视图（即使 PTY panes[0] 为 nil）：仍命中 snippetTargetChat 且不切回终端
	a.split = true
	a.pane = 1
	a.cols = []colView{
		{id: "c0", tabs: []string{"t1"}, active: "t1"},
		{id: "c1", tabs: []string{"file:README.md"}, active: "file:README.md"},
	}
	a.panes[0] = nil
	a.panes[1] = nil
	splitTarget := a.resolveSnippetTarget()
	if splitTarget.kind != snippetTargetChat || splitTarget.col != 0 || !splitTarget.canDeliver(a.request()) {
		t.Fatalf("split fallback target = %+v, want snippetTargetChat col=0", splitTarget)
	}
	a.applySnippet(m, promptSnippet{ID: "sn4", Title: "分栏", Text: "分栏追加"}, false)
	if a.pane != 0 || !a.isCardMode("t1") || !strings.HasSuffix(cv.comp.text, "分栏追加") {
		t.Fatalf("split chat snippet failed: pane=%d cardMode=%v text=%q", a.pane, a.isCardMode("t1"), cv.comp.text)
	}
}

func TestSnippetsStatusBarViewHostSwitchLocaleAndKeyboard(t *testing.T) {
	a := previewApp(t)
	a.home = newTestHome(t)
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Branch = "main"
	w.Terminals = nil
	v := a.filesFor(w)
	v.repos.scanned = true
	v.repos.single = true
	v.git.repo = w.Path
	a.selected = w.ID
	a.branchPop = &branchPopup{ws: w.ID}
	a.state.RightPanel = panelUsage

	mZH := locales.In("zh-Hans")
	mEN := locales.In("en")
	tt := newTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Spacer()
			a.statusBarView()
		})
	}, 900, 600)
	tt.Frame()

	snipEl, ok := tt.Find(mZH.SnippetsTitle())
	if !ok {
		t.Fatalf("snippets button %q not found in statusBarView", mZH.SnippetsTitle())
	}
	if wantX := float32(trafficLightX - chipPad); snipEl.X != wantX {
		t.Fatalf("snippets button X = %v, want %v so inner icon aligns at trafficLightX=%d", snipEl.X, wantX, trafficLightX)
	}
	branchEl, ok := tt.Find(mZH.BranchButtonLabel("main"))
	if !ok {
		t.Fatalf("branch button %q not found in statusBarView: texts=%v", mZH.BranchButtonLabel("main"), tt.Texts())
	}
	if snipEl.X >= branchEl.X {
		t.Fatalf("snippets button (x=%v) must sit left of branch button (x=%v)", snipEl.X, branchEl.X)
	}

	// 1. 点击常用片段按钮：打开浮层并互斥关闭分支弹窗与右侧面板；当前无终端显示不可投递提示
	tt.Click(mZH.SnippetsTitle())
	tt.Frame()
	if !a.snippetsOwner().open {
		t.Fatal("clicking snippets button should open snippets popover")
	}
	if a.branchPop != nil || a.state.RightPanel != "" {
		t.Fatalf("opening snippets must close branchPop and RightPanel, got branchPop=%v RightPanel=%q", a.branchPop, a.state.RightPanel)
	}
	if !tt.HasText(mZH.SnippetsDefaultReviewTitle()) || !tt.HasText(mZH.SnippetsNoTarget()) {
		t.Fatalf("snippets popover missing default item or no-target hint: %v", tt.Texts())
	}

	// 无可投递终端时在搜索框按回车：不得关闭浮层或刷出全局报错
	a.err = ""
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !a.snippetsOwner().open || a.err != "" {
		t.Fatalf("Enter while !canDeliver should be no-op, got open=%v err=%q", a.snippetsOwner().open, a.err)
	}

	// 2. 浮层保持打开期间切换语言：默认预置片段立刻原地刷新为英文且不关闭浮层
	tt.SetLocale("en")
	tt.Frame()
	if !a.snippetsOwner().open {
		t.Fatal("switching locale must not close open snippets popover")
	}
	if !tt.HasText(mEN.SnippetsDefaultReviewTitle()) {
		t.Fatalf("expected English default snippet after locale switch, got texts=%v", tt.Texts())
	}
	tt.SetLocale("zh-Hans")
	tt.Frame()
	if !tt.HasText(mZH.SnippetsDefaultReviewTitle()) {
		t.Fatalf("expected Chinese default snippet after switching back, got texts=%v", tt.Texts())
	}

	// 3. 浮层保持打开期间接入存活终端并推进 statusSig：canDeliver 原地变为可用，底部提示自动消失
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	tmLive, _ := newSnippetTestTerm(t, done)
	w.Terminals = []terminalInfo{{ID: "t-live", WorkspaceID: w.ID, Agent: "claude", Running: true}}
	a.activeTerm[w.ID] = "t-live"
	a.indexWorkspaces()
	a.panes[0] = &termView{id: "t-live", term: tmLive, attached: time.Now()}
	a.markStatusDirty()
	tt.Frame()
	if tt.HasText(mZH.SnippetsNoTerminal()) {
		t.Fatalf("SnippetsNoTerminal hint should disappear dynamically once live terminal attaches: %v", tt.Texts())
	}

	// 4. 编辑态按 Tab 移焦到按钮后按 Esc：只退回片段列表，不得直接关掉整个浮层；再按一次 Esc 才关闭浮层
	tt.Click(mZH.SnippetsNew())
	tt.Frame()
	if !a.snippetsOwner().editing || !tt.HasText(mZH.SnippetsNewTitle()) {
		t.Fatalf("clicking New should open snippet editor: texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyTab)
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.snippetsOwner().editing {
		t.Fatal("Escape from non-input focus inside editor should exit edit mode")
	}
	if !a.snippetsOwner().open || !tt.HasText(mZH.SnippetsDefaultReviewTitle()) {
		t.Fatalf("Escape inside editor must return to list rather than closing entire popover: open=%v texts=%v", a.snippetsOwner().open, tt.Texts())
	}

	// 新建并保存一条片段，随后能立刻在列表中看到
	tt.Click(mZH.SnippetsNew())
	tt.Frame()
	a.snippetsOwner().titleSig.Set("边界检查")
	a.snippetsOwner().textSig.Set("列出所有边界条件与错误恢复路径")
	tt.Frame()
	tt.Click(mZH.CommonSave())
	tt.Frame()
	if a.snippetsOwner().editing || !tt.HasText("边界检查") {
		t.Fatalf("saved snippet not visible in popover list: editing=%v texts=%v", a.snippetsOwner().editing, tt.Texts())
	}

	// 5. 多主机视图切换（hostViews.show）必须自动收起挂载在 windowOwner 上的共享浮层
	hv := newHostViews(a)
	remoteApp := newHostApp(&client.Client{Remote: true}, hostUIHome(a.home, "h_remote"))
	hv.add("h_remote", remoteApp)
	if !a.snippetsOwner().open {
		t.Fatal("precondition: snippets popover should be open before host switch")
	}
	hv.show("h_remote")
	if a.snippetsOwner().open || remoteApp.snippetsOwner().open {
		t.Fatal("switching hostViews must close shared snippets popover")
	}
}

func TestSnippetsInWindowAsyncEnterGuards(t *testing.T) {
	m := locales.In("zh-Hans")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })

	tm1, conn1 := newSnippetTestTerm(t, done)
	a := &app{
		home:     t.TempDir(),
		selected: "w1",
		workspaces: []workspace{{
			ID:        "w1",
			Terminals: []terminalInfo{{ID: "t1", WorkspaceID: "w1", Agent: "claude", Running: true, RunGen: 1}},
		}},
		activeTerm: map[string]string{"w1": "t1"},
	}
	a.indexWorkspaces()
	a.panes[0] = &termView{id: "t1", term: tm1, runGen: 1, painted: true, attached: time.Now()}
	item := promptSnippet{ID: "s1", Title: "审查", Text: "检查并发风险"}

	var trigger func()
	tt := newTester(func() {
		ui.Button("trigger-snippet-send").OnClick(func() {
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
		if err := tt.Click("trigger-snippet-send"); err != nil {
			t.Fatalf("click trigger: %v", err)
		}
	}

	// 1. 窗口内发送：立即粘贴，满 120ms 后补发 CR
	runInWindow(func() {
		a.applySnippet(m, item, true)
	})
	if !waitConnContains(conn1, "\x1b[200~检查并发风险\x1b[201~", time.Second) {
		t.Fatalf("expected immediate paste in window, got %q", conn1.String())
	}
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	if strings.Contains(conn1.String(), "\r") {
		t.Fatalf("CR sent too early before 120ms elapsed: %q", conn1.String())
	}
	tt.Advance(80 * time.Millisecond)
	tt.Frame()
	if !waitConnContains(conn1, "\x1b[200~检查并发风险\x1b[201~\r", time.Second) {
		t.Fatalf("expected CR after 120ms timer fired, got %q", conn1.String())
	}

	// 2. 120ms 窗口内 Agent 进入 StatusWaiting：到期不得补发 CR
	tmWait, connWait := newSnippetTestTerm(t, done)
	a.panes[0] = &termView{id: "t1", term: tmWait, runGen: 1, painted: true, attached: time.Now()}
	a.err = ""
	runInWindow(func() {
		a.applySnippet(m, item, true)
	})
	if !waitConnContains(connWait, "\x1b[200~检查并发风险\x1b[201~", time.Second) {
		t.Fatalf("expected initial paste, got %q", connWait.String())
	}
	tt.Advance(50 * time.Millisecond)
	a.workspaces[0].Terminals[0].AgentState = &agentState{Status: agent.StatusWaiting}
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	if strings.Contains(connWait.String(), "\r") || a.err == "" {
		t.Fatalf("must abort CR when agent enters StatusWaiting during 120ms: bytes=%q err=%q", connWait.String(), a.err)
	}

	// 3. 120ms 窗口内 Agent 退出跌回普通 Shell（Agent == ""）：未经确认绝不补发 CR
	a.workspaces[0].Terminals[0].AgentState = nil
	a.workspaces[0].Terminals[0].Agent = "claude"
	tmDrop, connDrop := newSnippetTestTerm(t, done)
	a.panes[0] = &termView{id: "t1", term: tmDrop, runGen: 1, painted: true, attached: time.Now()}
	a.err = ""
	runInWindow(func() {
		a.applySnippet(m, item, true)
	})
	if !waitConnContains(connDrop, "\x1b[200~检查并发风险\x1b[201~", time.Second) {
		t.Fatalf("expected initial paste, got %q", connDrop.String())
	}
	tt.Advance(50 * time.Millisecond)
	a.workspaces[0].Terminals[0].Agent = ""
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	if strings.Contains(connDrop.String(), "\r") {
		t.Fatalf("must not send unconfirmed CR after agent dropped to shell during 120ms: %q", connDrop.String())
	}
}

func TestSnippetsClosesOnDockedDrawerToggle(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	a.selected = w.ID

	openSnippets := func() {
		st := a.ensureSnippetsLoaded(locales.In("zh-Hans"))
		st.setOpen(true)
		if !a.snippetsOwner().open {
			t.Fatal("failed to open snippets")
		}
	}

	// 1. 改动抽屉（toggleFilesPanel）与日志抽屉（toggleLogPanel）互斥关闭片段浮层
	openSnippets()
	a.toggleFilesPanel(w, sideChanges)
	if a.snippetsOwner().open {
		t.Fatal("toggleFilesPanel(sideChanges) must close snippets popover")
	}

	openSnippets()
	a.toggleLogPanel(w)
	if a.snippetsOwner().open {
		t.Fatal("toggleLogPanel must close snippets popover")
	}

	// 2. 顶栏文件栏按钮、讨论右侧栏按钮、技能文件栏按钮点击均互斥关闭片段浮层
	mZH := locales.In("zh-Hans")
	tt := newTester(func() {
		ui.Row().Children(func() {
			a.filesPanelButton(w)
			a.discPanelButton()
			a.skillFilePanelButton()
		})
	}, 600, 120)
	tt.Frame()

	for _, label := range []string{
		a.withKey(mZH.FilesPanelTitle(), "filesPanel"),
		mZH.DiscShowPanel(),
		a.withKey(mZH.KeysFilesPanelLabel(), "filesPanel"),
	} {
		openSnippets()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v", label, err)
		}
		tt.Frame()
		if a.snippetsOwner().open {
			t.Fatalf("clicking %q must close snippets popover", label)
		}
	}
}

func TestSnippetsCompactCardPinReorderInlineDeleteAndDiscTarget(t *testing.T) {
	a := previewApp(t)
	a.home = t.TempDir()
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	a.selected = w.ID

	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	tm, conn := newSnippetTestTerm(t, done)
	w.Terminals = []terminalInfo{{ID: "t-live", WorkspaceID: w.ID, Agent: "claude", Running: true}}
	a.activeTerm[w.ID] = "t-live"
	a.indexWorkspaces()
	a.panes[0] = &termView{id: "t-live", term: tm, attached: time.Now()}

	mZH := locales.In("zh-Hans")
	tt := newTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Spacer()
			a.statusBarView()
		})
	}, 900, 600)
	tt.Frame()

	// 1. 打开精简单栏浮层：默认常态不展示管理图标，每行展示「填入输入框」与「直接发送」（填入在发送左侧）
	tt.Click(mZH.SnippetsTitle())
	tt.Frame()
	if _, ok := tt.Find(mZH.SnippetsNew()); !ok {
		t.Fatalf("top add icon button label %q not found", mZH.SnippetsNew())
	}
	if _, ok := tt.Find(mZH.SnippetsManage()); !ok {
		t.Fatalf("top manage toggle button label %q not found", mZH.SnippetsManage())
	}
	insertBtn, okInsert := tt.Find(mZH.SnippetsInsert())
	sendBtn, okSend := tt.Find(mZH.SnippetsSend())
	if !okInsert || !okSend {
		t.Fatalf("expected insert (%v) and send (%v) buttons in normal mode", okInsert, okSend)
	}
	if !(insertBtn.X < sendBtn.X) {
		t.Fatalf("insert button X=%v should be left of send button X=%v", insertBtn.X, sendBtn.X)
	}
	if _, ok := tt.Find(mZH.SnippetsDelete()); ok {
		t.Fatal("delete icon should stay hidden until manage toggle is enabled")
	}

	// 2. 置顶第二条片段：应自动移动到首位（无分组 header 占位，行内图钉标示置顶）
	secondID := a.snippetsOwner().items[1].ID
	a.togglePinSnippet(secondID)
	tt.Frame()
	if !a.snippetsOwner().items[0].Pinned || a.snippetsOwner().items[0].ID != secondID {
		t.Fatalf("expected pinned %s at index 0, got %+v", secondID, a.snippetsOwner().items)
	}

	// 3. 普通组内上移/下移，跨分组移动拒绝
	normalFirst := a.snippetsOwner().items[1].ID
	normalSecond := a.snippetsOwner().items[2].ID
	a.moveSnippet(normalSecond, -1)
	tt.Frame()
	if a.snippetsOwner().items[1].ID != normalSecond || a.snippetsOwner().items[2].ID != normalFirst {
		t.Fatalf("expected normal items swapped, got %+v", a.snippetsOwner().items)
	}
	a.moveSnippet(normalSecond, -1)
	if a.snippetsOwner().items[0].ID != secondID {
		t.Fatalf("normal item must not cross pinned boundary: %+v", a.snippetsOwner().items)
	}

	// 4. 开启右上角管理开关后展示管理图标、隐藏直发按钮；点击删除进入 inline 确认，Esc 先取消确认，再按 Esc 退出管理态不关浮层
	if err := tt.Click(mZH.SnippetsManage()); err != nil {
		t.Fatalf("enable manage mode: %v", err)
	}
	tt.Frame()
	if !a.snippetsOwner().managing {
		t.Fatal("expected managing=true after clicking manage toggle")
	}
	if _, ok := tt.Find(mZH.SnippetsSend()); ok {
		t.Fatal("send icon should hide in manage mode")
	}
	beforeCount := len(a.snippetsOwner().items)
	if err := tt.Click(mZH.SnippetsDelete()); err != nil {
		t.Fatalf("click delete icon: %v", err)
	}
	tt.Frame()
	if a.snippetsOwner().confirmDeleteID == "" || !tt.HasText(mZH.SnippetsConfirmDelete()) {
		t.Fatalf("expected inline confirm delete button, confirmID=%q texts=%v", a.snippetsOwner().confirmDeleteID, tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !a.snippetsOwner().open || !a.snippetsOwner().managing || a.snippetsOwner().confirmDeleteID != "" {
		t.Fatalf("first Esc should cancel delete confirm while keeping manage mode: open=%v managing=%v confirmID=%q", a.snippetsOwner().open, a.snippetsOwner().managing, a.snippetsOwner().confirmDeleteID)
	}
	if err := tt.Click(mZH.SnippetsDelete()); err != nil {
		t.Fatalf("re-click delete icon: %v", err)
	}
	tt.Frame()
	if err := tt.Click(mZH.SnippetsConfirmDelete()); err != nil {
		t.Fatalf("click confirm delete: %v", err)
	}
	tt.Frame()
	if len(a.snippetsOwner().items) != beforeCount-1 {
		t.Fatalf("items count = %d, want %d after confirmed delete", len(a.snippetsOwner().items), beforeCount-1)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !a.snippetsOwner().open || a.snippetsOwner().managing {
		t.Fatalf("Esc in manage mode should exit manage mode while keeping popover open: open=%v managing=%v", a.snippetsOwner().open, a.snippetsOwner().managing)
	}

	// 5. Cmd+E 直接进入当前高亮项编辑页并支持切换置顶
	tt.Key(ui.Cmd, ui.KeyE)
	tt.Frame()
	if !a.snippetsOwner().editing || !tt.HasText(mZH.SnippetsEditTitle()) {
		t.Fatalf("Cmd+E should open edit view: editing=%v texts=%v", a.snippetsOwner().editing, tt.Texts())
	}
	a.snippetsOwner().titleSig.Set("代码深查")
	a.snippetsOwner().pinnedSig.Set(true)
	tt.Frame()
	if err := tt.Click(mZH.CommonSave()); err != nil {
		t.Fatalf("save edit: %v", err)
	}
	tt.Frame()
	if a.snippetsOwner().editing || !tt.HasText("代码深查") {
		t.Fatalf("expected saved title visible: editing=%v texts=%v", a.snippetsOwner().editing, tt.Texts())
	}

	// 6. 点击行尾「填入输入框」按钮直接填入终端（不回车）
	wantText := a.snippetsOwner().items[0].Text
	if err := tt.Click(mZH.SnippetsInsert()); err != nil {
		t.Fatalf("click snippet insert button: %v", err)
	}
	tt.Frame()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(conn.String(), wantText) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(conn.String(), wantText) {
		t.Fatalf("expected terminal write containing snippet text, got %q", conn.String())
	}
	if a.snippetsOwner().open {
		t.Fatal("popover should close after insert")
	}

	// 7. 机器人对话目标：主聊天页可填入输入框且不丢失原草稿；打开文档子标签时不可投递；开启飞书群同步时直发弹二次确认
	roomKey := "bot-room-1"
	a.selected = discTabKey(roomKey)
	a.disc.sel = roomKey
	a.disc.details = map[string]*discDetail{
		roomKey: {
			key: roomKey,
			info: discSummary{
				Key:          roomKey,
				Title:        "研发群",
				Status:       "active",
				Lark:         true,
				LarkChatType: "group",
			},
		},
	}
	a.disc.text = "已有草稿"
	a.disc.clientID = "stale-id"
	a.disc.syncToLark = true

	target := a.resolveSnippetTarget()
	if target.kind != snippetTargetDiscussion || !target.syncToLark || !target.canDeliver(a.request()) {
		t.Fatalf("expected writable discussion target with syncToLark, got %+v", target)
	}
	// 填入机器人草稿应换行追加、清空旧 clientID 并设置焦点
	a.applySnippet(mZH, promptSnippet{ID: "x", Title: "T", Text: "请先复述计划"}, false)
	if a.disc.text != "已有草稿\n请先复述计划" || a.disc.clientID != "" || a.disc.focusInput != roomKey {
		t.Fatalf("unexpected disc draft after insert: text=%q clientID=%q focus=%q", a.disc.text, a.disc.clientID, a.disc.focusInput)
	}
	// 飞书群同步开启时直发必须弹确认框而非直接发送
	a.confirmTitle = ""
	a.confirmDo = nil
	a.applySnippet(mZH, promptSnippet{ID: "x", Title: "T", Text: "敏感内部提示词"}, true)
	if a.confirmDo == nil || a.confirmTitle != mZH.SnippetsSendLarkTitle() {
		t.Fatalf("expected lark group send confirmation, got title=%q do=%v", a.confirmTitle, a.confirmDo != nil)
	}
	a.confirmTitle = ""
	a.confirmDo = nil

	// 机器人内嵌文档子标签（hasSub=true 且 termID=""）不可向后台聊天盲发
	tabSt := a.discTabsFor(roomKey)
	tabSt.tabs = []discSubTab{{key: "doc:README.md"}}
	tabSt.active = "doc:README.md"
	docTarget := a.resolveSnippetTarget()
	if docTarget.canDeliver(a.request()) {
		t.Fatalf("doc sub-tab inside discussion must not be deliverable, got %+v", docTarget)
	}
}

func TestToggleSnippetsShortcut(t *testing.T) {
	a := previewApp(t)
	a.home = newTestHome(t)
	tt := newTester(a.build, 1200, 760)
	tt.Frame()

	// 1. 默认 ⌘; 打开常用片段浮层；进入管理/编辑态后再按 ⌘; 关闭并复位内部状态
	if a.snippetsOwner().open {
		t.Fatal("snippets popover should start closed")
	}
	tt.Key(ui.Cmd, ui.KeySemicolon)
	tt.Frame()
	if !a.snippetsOwner().open {
		t.Fatal("Cmd+; should open snippets popover")
	}
	st := a.snippetsOwner()
	st.confirmDeleteID = st.items[0].ID
	st.query = "审查"
	a.startEditSnippet(&st.items[0])
	tt.Frame()
	if !st.editing {
		t.Fatal("expected snippets edit mode active")
	}
	tt.Key(ui.Cmd, ui.KeySemicolon)
	tt.Frame()
	if st.open || st.confirmDeleteID != "" || st.editing || st.editID != "" {
		t.Fatalf("pressing Cmd+; in edit mode must close and reset state: open=%v confirmDeleteID=%q editing=%v editID=%q", st.open, st.confirmDeleteID, st.editing, st.editID)
	}
	tt.Key(ui.Cmd, ui.KeySemicolon)
	tt.Frame()
	if !st.open || st.query != "" {
		t.Fatalf("reopening via Cmd+; should reset query: open=%v query=%q", st.open, st.query)
	}
	tt.Key(ui.Cmd, ui.KeySemicolon)
	tt.Frame()

	// 2. 自定义改键后旧键失效、新键生效，且底栏按钮真实渲染的 Tooltip 同步刷新（无需切换语言）
	a.setKeys("toggleSnippets", []keyCombo{{mods: ui.Cmd | ui.Shift, key: ui.KeySemicolon}})
	tt.Frame()
	if got := a.withKey("常用片段", "toggleSnippets"); got != "常用片段 ⇧⌘;" {
		t.Fatalf("tooltip after rebind = %q", got)
	}
	if err := tt.Hover("常用片段"); err != nil {
		t.Fatalf("hover snippets button: %v", err)
	}
	tt.Advance(700 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("常用片段 ⇧⌘;") {
		t.Fatalf("rendered tooltip did not refresh after rebind, texts=%v", tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeySemicolon)
	tt.Frame()
	if a.snippetsOwner().open {
		t.Fatal("old key Cmd+; should no longer open snippets after rebind")
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeySemicolon)
	tt.Frame()
	if !a.snippetsOwner().open {
		t.Fatal("rebound key Shift+Cmd+; should open snippets popover")
	}
}
