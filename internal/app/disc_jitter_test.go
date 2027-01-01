package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"posse/internal/store"
)

func setupLiveBotDiscussion(t *testing.T) (*app, string, *termView) {
	t.Helper()
	a := previewApp(t)
	previewDiscussion(a)
	room := a.disc.d.key
	a.roles.loaded = true
	a.roles.list = []store.Bot{{
		ID:         "b_hunter",
		Name:       "猎荒者",
		Agent:      "antigravity",
		Permission: store.BotPermAsk,
	}}
	a.disc.list[0].Title = "报障排查"
	a.disc.list[0].BotID = "b_hunter"
	a.disc.list[0].WorkspaceID = "w1"
	a.disc.list[0].Lark = true
	a.disc.list[0].Active = 1
	a.disc.d.info = a.disc.list[0]
	a.disc.d.members = []discMember{{
		ID:          "mb_hunter",
		Discussion:  room,
		Name:        "猎荒者",
		Agent:       "antigravity",
		BotID:       "b_hunter",
		Worker:      "t_hunter_live",
		WorkspaceID: "w1",
	}}
	a.disc.d.execs = map[string]discExec{
		"x_run": {
			ID:     "x_run",
			Member: "mb_hunter",
			State:  "running",
			Worker: "t_hunter_live",
		},
	}
	a.disc.d.live = map[string]string{"t_hunter_live": "working"}
	a.disc.d.progress = map[string]discProgress{
		"x_run": {Phase: "running", Tool: "bash", Events: 1},
	}

	w1 := a.workspace("w1")
	w1.Terminals = append(w1.Terminals, terminalInfo{
		ID:           "t_hunter_live",
		WorkspaceID:  "w1",
		Agent:        "antigravity",
		Title:        "猎荒者终端",
		MemberName:   "猎荒者终端",
		DiscussionID: room,
		Running:      true,
		RunGen:       1,
		AgentState:   state("working"),
	})
	a.indexWorkspaces()
	a.disc.panel = false

	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	tm, err := terminal.New(terminal.Options{Conn: nopConn{done}, Font: a.termFont()})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	t.Cleanup(func() { tm.Close() })
	tv := &termView{id: "t_hunter_live", term: tm, runGen: 1, attached: time.Now()}
	a.disc.termViews = map[string]*termView{"t_hunter_live": tv}

	a.openDiscTab(room)
	return a, room, tv
}

// TestDiscussionComposerNoJitterOnPollAndSidebarClick 验证群聊/机器人会话页中：
// 1. 后台执行进度、trace、消息流和全局 markDirty 刷新不会触发输入框重建或抢走焦点；
// 2. 鼠标按下并点击侧栏当前已选中的会话行期间，输入框全程保持焦点（焦点框与光标不闪烁）且不触发冗余全窗刷脏。
func TestDiscussionComposerNoJitterOnPollAndSidebarClick(t *testing.T) {
	a, room, _ := setupLiveBotDiscussion(t)
	tt := newTester(a.build, 1200, 760)
	settle(tt)

	placeholder := L().DiscQueuePlaceholder("猎荒者")
	if !tt.Focused(placeholder) {
		t.Fatalf("composer input not focused initially (placeholder=%q)", placeholder)
	}

	// 1. 后台进度、trace、新消息与无关 markDirty 期间，输入区指纹不变、焦点不断、外部修改文本可原地同步
	baseHash := a.discComposerHash(room)
	a.disc.d.progress["x_run"] = discProgress{Phase: "running", Tool: "grep", Events: 5}
	a.disc.traceData = map[string]discExecTrace{
		"x_run": {ExecID: "x_run", EventCount: 5, Summary: discExecTraceSummary{Tools: 3}},
	}
	a.disc.d.msgs = append(a.disc.d.msgs, discMessage{
		ID:         "m_live_bg",
		Seq:        999,
		Kind:       "user",
		AuthorName: "测试",
		Body:       "后台新消息",
	})
	a.markDiscDirty()
	tt.Frame()
	a.markDirty()
	tt.Frame()

	if got := a.discComposerHash(room); got != baseHash {
		t.Fatalf("background progress/trace/message changed discComposerHash: %x -> %x", baseHash, got)
	}
	if !tt.Focused(placeholder) {
		t.Fatal("composer lost focus after background disc/global refresh")
	}

	// 验证输入框连续输入不受干扰
	tt.Type("hello")
	tt.Frame()
	if a.disc.text != "hello" {
		t.Fatalf("typing into composer failed: got %q", a.disc.text)
	}

	// 2. 模拟鼠标按下并点击侧栏已选中的会话行：按下瞬间与抬起后焦点均不得闪灭，也不应推进全局 mainRev
	sidebarRow, ok := tt.Find("主聊天")
	if !ok || sidebarRow.X >= 320 {
		t.Fatalf("sidebar row '主聊天' not found in sidebar: ok=%v rect=%+v", ok, sidebarRow)
	}
	beforeRev := a.sigs.ensure().Peek()
	tt.Press(sidebarRow.Center(), 0)
	tt.Frame()
	if !tt.Focused(placeholder) {
		t.Fatal("composer lost focus on sidebar pointer press (focus ring flicker)")
	}
	tt.Release(sidebarRow.Center())
	tt.Frame()
	if !tt.Focused(placeholder) {
		t.Fatal("composer lost focus after clicking already-selected sidebar row")
	}
	if afterRev := a.sigs.ensure().Peek(); afterRev != beforeRev {
		t.Fatalf("clicking already-selected sidebar row bumped global rev: %d -> %d", beforeRev, afterRev)
	}
}

// TestDiscussionTerminalSubTabNoRebuildOnDirtyOrSidebarClick 验证切到机器人后台会话终端 Tab 后，
// 后台进度刷新、全局 markDirty、重复点击侧栏已选中会话行或重复点击当前终端 Tab 均不会重建 terminal.View（防整屏黑闪）。
func TestDiscussionTerminalSubTabNoRebuildOnDirtyOrSidebarClick(t *testing.T) {
	a, room, tv := setupLiveBotDiscussion(t)
	st := a.discTabsFor(room)
	a.syncDiscLiveWorkerTabs(a.disc.d, st)
	a.setDiscActiveTab(st, discTermTabKey("t_hunter_live"))
	a.disc.focusTermID = "t_hunter_live"

	tt := newTester(a.build, 1200, 760)
	settle(tt)

	origArea := tv.area
	if origArea == (ui.Element{}) {
		t.Fatal("terminal subtab area was not mounted")
	}

	// 1. 后台讨论进度/trace 更新 + markDiscDirty
	a.disc.d.progress["x_run"] = discProgress{Phase: "running", Tool: "read", Events: 9}
	a.disc.traceData = map[string]discExecTrace{
		"x_run": {ExecID: "x_run", EventCount: 9, Summary: discExecTraceSummary{Tools: 4}},
	}
	a.markDiscDirty()
	tt.Frame()
	if tv.area != origArea {
		t.Fatal("terminal subtab rebuilt on markDiscDirty / progress update")
	}

	// 2. 全局 markDirty（模拟每秒 workspace.list 轮询更新其他终端状态）
	a.markDirty()
	tt.Frame()
	if tv.area != origArea {
		t.Fatal("terminal subtab rebuilt on global markDirty")
	}

	// 2.5 顶栏展示「返回对话」切换按钮（不再平铺终端 Tab）
	backBtn, ok := tt.Find("返回对话")
	if !ok || backBtn.X < 320 || backBtn.Y >= 60 {
		t.Fatalf("top bar back-to-chat toggle button not found: ok=%v rect=%+v", ok, backBtn)
	}

	// 3. 重复点击侧栏当前已选中的会话行（清空未读/问题标记以测停留终端不重建）
	a.disc.list[0].Questions = 0
	a.disc.list[0].MsgSeq = 0
	sidebarRow, ok := tt.Find("主聊天")
	if !ok || sidebarRow.X >= 320 {
		t.Fatalf("sidebar row '主聊天' not found in sidebar: ok=%v rect=%+v", ok, sidebarRow)
	}
	tt.ClickAt(sidebarRow.Center())
	tt.Frame()
	if tv.area != origArea {
		t.Fatal("terminal subtab rebuilt when clicking already-selected sidebar row")
	}
}

// TestCodeEditorPaneNoRebuildOnGlobalMarkDirty 验证普通代码文件编辑态下，
// 后台轮询触发全局 markDirty 不会重建 editor.View（防止行缓存重建、光标闪跳与输入法打断）。
func TestCodeEditorPaneNoRebuildOnGlobalMarkDirty(t *testing.T) {
	a := previewApp(t)
	dir := filesWorkspace(t, a)
	path := filepath.Join(dir, "main.go")
	w := a.workspace(a.selected)
	a.openFile(w, path, 0, [2]int{})

	tt := newTester(a.build, 1200, 760)
	v := a.filesFor(w)
	until(t, tt, "code doc loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil && v.cur.edRef != (ui.Element{})
	})
	settle(tt)

	d := v.cur
	origEd := d.edRef
	if origEd == (ui.Element{}) {
		t.Fatal("editor element was not mounted")
	}

	for range 3 {
		a.markDirty()
		tt.Frame()
		if d.edRef != origEd {
			t.Fatal("editor.View rebuilt on unrelated global markDirty")
		}
	}
}

// TestScheduleDialogTypingDoesNotBumpGlobalRevOrLoseFocus 验证定时任务弹窗内输入文本时，
// 不触发全局 markDirty 与弹窗重建，输入框保持焦点，且提交按钮禁用态随输入实时更新。
func TestScheduleDialogTypingDoesNotBumpGlobalRevOrLoseFocus(t *testing.T) {
	a := previewApp(t)
	a.openScheduleDialog(nil)
	a.sched.fWorkspace = a.workspaces[0].Label
	a.sched.fExpr = "0 9 * * *"
	a.sched.fPrompt = "检查构建"

	tt := newTester(a.build, 1200, 760)
	settle(tt)

	namePH := L().SchedFieldName()
	if err := tt.Click(namePH); err != nil {
		t.Fatalf("click schedule name input: %v", err)
	}
	tt.Frame()
	if !tt.Focused(namePH) {
		t.Fatalf("schedule name input not focused after click (placeholder=%q)", namePH)
	}
	beforeRev := a.sigs.ensure().Peek()
	tt.Type("每日巡检")
	tt.Frame()
	if a.sched.fName != "每日巡检" {
		t.Fatalf("schedule name typing failed: got %q", a.sched.fName)
	}
	if !tt.Focused(namePH) {
		t.Fatal("schedule name input lost focus while typing")
	}
	if afterRev := a.sigs.ensure().Peek(); afterRev != beforeRev {
		t.Fatalf("typing in schedule dialog bumped global rev: %d -> %d", beforeRev, afterRev)
	}
}

// TestRolesWindowTypingDoesNotBumpMainOrRolesRev 验证独立机器人窗口编辑名称/简介/灵魂时，
// 既不刷脏主窗口也不重建整个机器人窗口，同时顶部标题实时同步。
func TestRolesWindowTypingDoesNotBumpMainOrRolesRev(t *testing.T) {
	a := previewApp(t)
	a.roles.loaded = true
	a.startNewRoleDraftWithPrefill(nil, "")
	tt := newTester(a.rolesWindowView, 1100, 760)
	settle(tt)

	nameBox, ok := tt.Find(L().BotsNamePlaceholder())
	if !ok {
		t.Fatal("role name input not found")
	}
	tt.ClickAt(nameBox.Center())
	tt.Frame()

	beforeMain := a.sigs.ensure().Peek()
	beforeRoles := a.sigs.rolesSig().Peek()
	tt.Type("架构审校")
	tt.Frame()

	if a.roles.form.name != "架构审校" {
		t.Fatalf("role name typing failed: got %q", a.roles.form.name)
	}
	if !tt.HasText("架构审校") {
		t.Fatal("role header did not reactively reflect typed name")
	}
	if afterMain := a.sigs.ensure().Peek(); afterMain != beforeMain {
		t.Fatalf("typing in roles window bumped main rev: %d -> %d", beforeMain, afterMain)
	}
	if afterRoles := a.sigs.rolesSig().Peek(); afterRoles != beforeRoles {
		t.Fatalf("typing in roles window rebuilt entire roles window: rolesSig %d -> %d", beforeRoles, afterRoles)
	}
}

// TestSettingsSearchDoesNotBumpMainRev 验证独立设置窗口搜索框输入时仅刷新设置窗，不刷脏主窗口且不丢失焦点。
func TestSettingsSearchDoesNotBumpMainRev(t *testing.T) {
	a := previewApp(t)
	a.settings.open = true
	a.settings.route = settingsRouteGeneral
	a.settings.focusSearch = true

	tt := newTester(a.settingsWindowView, 920, 680)
	settle(tt)

	searchPH := L().SettingsSearchPlaceholder()
	if !tt.Focused(searchPH) {
		t.Fatalf("settings search input not focused initially (placeholder=%q)", searchPH)
	}
	beforeMain := a.sigs.ensure().Peek()
	tt.Type("theme")
	tt.Frame()

	if a.settings.search != "theme" {
		t.Fatalf("settings search typing failed: got %q", a.settings.search)
	}
	if !tt.Focused(searchPH) {
		t.Fatal("settings search input lost focus while typing")
	}
	if afterMain := a.sigs.ensure().Peek(); afterMain != beforeMain {
		t.Fatalf("typing in settings search bumped main rev: %d -> %d", beforeMain, afterMain)
	}
}

// TestDiscussionDocSubTabReclickConsumesFocusWithoutRebuild 验证讨论页文件子标签已激活时：
// 焦点移走后再次点击当前文件标签，docPaneView 通过 discSig 消费 doc.focus 恢复编辑器焦点，且不重建 editor.View。
func TestDiscussionDocSubTabReclickConsumesFocusWithoutRebuild(t *testing.T) {
	a, _, _ := setupLiveBotDiscussion(t)
	dir := filesWorkspace(t, a)
	path := filepath.Join(dir, "main.go")
	w := a.workspace("w1")
	a.openFile(w, path, 0, [2]int{})

	tt := newTester(a.build, 1200, 760)
	v := a.filesFor(w)
	until(t, tt, "disc code doc loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil && v.cur.edRef != (ui.Element{})
	})
	settle(tt)

	d := v.cur
	origEd := d.edRef
	// 先把焦点移出编辑器（点击侧栏空白区清除焦点），再点击顶栏当前已激活的文件子标签
	tt.ClickAt(ui.Point{X: 20, Y: 720})
	tt.Frame()
	if d.edRef.FocusWithin() {
		t.Fatal("editor should lose focus after clicking outside")
	}

	topDocTab, ok := tt.Find("main.go")
	if !ok || topDocTab.X < 320 || topDocTab.Y >= 60 {
		t.Fatalf("top doc tab 'main.go' not found: ok=%v rect=%+v", ok, topDocTab)
	}
	beforeMain := a.sigs.ensure().Peek()
	tt.ClickAt(topDocTab.Center())
	tt.Frame()

	if d.focus {
		t.Fatal("doc.focus was not consumed after re-clicking active disc doc subtab")
	}
	if !d.edRef.FocusWithin() {
		t.Fatal("editor did not regain focus after re-clicking active disc doc subtab")
	}
	if d.edRef != origEd {
		t.Fatal("editor.View rebuilt when re-clicking active disc doc subtab")
	}
	if afterMain := a.sigs.ensure().Peek(); afterMain != beforeMain {
		t.Fatalf("re-clicking active disc doc subtab bumped main rev: %d -> %d", beforeMain, afterMain)
	}
}

// TestScheduleDialogWorkspaceSelectEnablesSave 验证新建定时任务弹窗先填完文本字段、
// 最后通过工作区下拉选择器选定工作区时，提交按钮会通过 formRev 实时解锁为可点击状态。
func TestScheduleDialogWorkspaceSelectEnablesSave(t *testing.T) {
	a := previewApp(t)
	a.selected = taskBoardID
	a.openScheduleDialog(nil)
	a.sched.fWorkspace = ""
	a.sched.fName = "每日构建"
	a.sched.fExpr = "0 9 * * *"
	a.sched.fPrompt = "检查构建状态"

	tt := newTester(a.build, 1200, 760)
	settle(tt)

	// 尚未选择工作区时，保存按钮处于禁用态，点击不会进入提交
	a.err = ""
	if err := tt.Click(L().SchedSavePaused()); err != nil {
		t.Fatalf("click disabled save: %v", err)
	}
	tt.Frame()
	if a.sched.submitting || a.err != "" {
		t.Fatalf("save submitted while workspace was still empty: submitting=%v err=%q", a.sched.submitting, a.err)
	}

	// 打开位于名称输入框正上方的工作区下拉菜单并选中第一个工作区
	nameRect, ok := tt.Find(L().SchedFieldName())
	if !ok {
		t.Fatal("schedule name field not found")
	}
	tt.ClickAt(ui.Point{X: nameRect.X + nameRect.W/2, Y: nameRect.Y - 28})
	tt.Frame()
	wsLabel := a.workspaceChoices(L(), a.workspaces)[0].title
	if err := tt.Click(wsLabel); err != nil {
		t.Fatalf("select workspace %q: %v", wsLabel, err)
	}
	tt.Frame()
	if a.sched.fWorkspace != a.workspaces[0].Label {
		t.Fatalf("expected fWorkspace=%q, got %q", a.workspaces[0].Label, a.sched.fWorkspace)
	}
	// 现在表单完整，保存按钮应已实时解锁：点击即触发 submitScheduleDialog（立即置 submitting=true，随后离线 invoke 返回错误写入 a.err）
	a.err = ""
	if err := tt.Click(L().SchedSavePaused()); err != nil {
		t.Fatalf("click enabled save: %v", err)
	}
	submitted := a.sched.submitting
	tt.Frame()
	if !submitted && a.err == "" && a.sched.editing {
		t.Fatal("save button stayed disabled after selecting workspace")
	}
}

// TestDiscussionTermFindCloseRestoresDiscTermFocus 验证在讨论页内嵌终端打开并关闭查找栏时：
// 查找栏立即关闭、焦点回到该讨论终端、不重建 terminal.View，且不会把普通工作区 a.focusTerm 误置为 true。
func TestDiscussionTermFindCloseRestoresDiscTermFocus(t *testing.T) {
	a, room, tv := setupLiveBotDiscussion(t)
	st := a.discTabsFor(room)
	a.syncDiscLiveWorkerTabs(a.disc.d, st)
	a.setDiscActiveTab(st, discTermTabKey("t_hunter_live"))
	a.disc.focusTermID = "t_hunter_live"

	tt := newTester(a.build, 1200, 760)
	settle(tt)

	origArea := tv.area
	a.focusTerm = false

	a.openTermFind(tv)
	settle(tt)
	if !tv.find.open || !tt.Focused(L().TermFindLabel()) {
		t.Fatalf("disc term find bar did not open/focus: open=%v focused=%v", tv.find.open, tt.Focused(L().TermFindLabel()))
	}

	beforeMain := a.sigs.ensure().Peek()
	tt.Key(0, ui.KeyEscape)
	settle(tt)

	if tv.find.open {
		t.Fatal("disc term find bar remained open after Escape")
	}
	if a.focusTerm {
		t.Fatal("closing disc term find erroneously set workspace a.focusTerm = true")
	}
	if !tv.area.FocusWithin() {
		t.Fatal("disc terminal did not regain focus after closing find bar")
	}
	if tv.area != origArea {
		t.Fatal("disc terminal rebuilt while opening/closing find bar")
	}
	if afterMain := a.sigs.ensure().Peek(); afterMain != beforeMain {
		t.Fatalf("closing disc term find bumped main rev: %d -> %d", beforeMain, afterMain)
	}
}

// TestHistorySearchTypingIsolatesGlobalRevAndRefreshesWaiting 验证历史页搜索框输入时：
// 不刷脏全局 mainRev、不丢焦点，且在旧空结果下重新输入时能通过局部 histRev 立即清除过期“没有找到”提示。
func TestHistorySearchTypingIsolatesGlobalRevAndRefreshesWaiting(t *testing.T) {
	a := previewApp(t)
	previewHistory(a, "")
	h := &a.history
	h.query, h.resQuery = "nope", "nope"
	h.hits = nil
	h.setSessions(nil)

	tt := newTester(a.build, 1200, 760)
	settle(tt)
	if !tt.HasText("没有找到“nope”") {
		t.Fatal("expected initial empty-result message")
	}

	searchLabel := L().HistorySearchLabel()
	if err := tt.Click(searchLabel); err != nil {
		t.Fatalf("click history search: %v", err)
	}
	tt.Frame()
	if !tt.Focused(searchLabel) {
		t.Fatal("history search not focused")
	}

	beforeMain := a.sigs.ensure().Peek()
	tt.Type("x")
	tt.Frame()

	if h.query != "nopex" {
		t.Fatalf("history search typing failed: got %q", h.query)
	}
	if !tt.Focused(searchLabel) {
		t.Fatal("history search lost focus while typing")
	}
	if tt.HasText("没有找到“nope”") {
		t.Fatal("stale empty-result message stayed visible after typing new query")
	}
	if afterMain := a.sigs.ensure().Peek(); afterMain != beforeMain {
		t.Fatalf("typing in history search bumped global main rev: %d -> %d", beforeMain, afterMain)
	}
}

// TestDiscussionComposerFullLifecycleIMEZeroJitter 验证机器人输入卡 disc-input 在全生命周期内零抖动、不丢焦点且绝不打断中文 IME 预编辑：
// 覆盖 idle -> starting -> running -> waiting -> done、mem.Worker/TaskID/ApplyPending 变化、增删草稿附件、
// 切换引用与排队/Todo/任务/上下文更新，以及全局 projects/workspaces/modelCatalogs 刷新与全量 discView 替换。
func TestDiscussionComposerFullLifecycleIMEZeroJitter(t *testing.T) {
	a, room, _ := setupLiveBotDiscussion(t)
	a.disc.d.execs = map[string]discExec{}
	a.disc.d.live = map[string]string{}
	a.disc.d.progress = nil
	a.disc.d.members[0].Worker = ""
	a.disc.d.members[0].TaskID = ""

	tt := newTester(a.build, 1280, 800)
	settle(tt)

	ds := a.discDockFor(room)
	origIn := ds.inputEl
	if origIn == nil || !origIn.Valid() {
		t.Fatal("disc-input was not mounted")
	}
	origEl := origIn.Element
	baseHash := a.discComposerHash(room)

	origIn.Focus()
	tt.Frame()
	tt.Compose("ceshi", 5)
	tt.Frame()
	if !origIn.Focused() || !origIn.Composing() {
		t.Fatalf("expected disc-input focused and composing, got focused=%v composing=%v", origIn.Focused(), origIn.Composing())
	}

	assertUnbroken := func(stage string) {
		t.Helper()
		tt.Frame()
		if got := a.discComposerHash(room); got != baseHash {
			t.Fatalf("%s: discComposerHash changed: %x -> %x", stage, baseHash, got)
		}
		if ds.inputEl != origIn || ds.inputEl.Element != origEl {
			t.Fatalf("%s: disc-input TextArea rebuilt!", stage)
		}
		if !origIn.Focused() {
			t.Fatalf("%s: disc-input lost focus", stage)
		}
		if !origIn.Composing() {
			t.Fatalf("%s: Chinese IME composition was interrupted", stage)
		}
	}

	// 1. idle -> starting -> running -> waiting -> done，同时变更 mem.Worker / TaskID / ApplyPending
	for _, st := range []struct {
		name   string
		state  string
		worker string
		taskID string
		apply  bool
	}{
		{"starting", "starting", "t_w1", "k_1111aaaa", false},
		{"running", "running", "t_w1", "k_1111aaaa", true},
		{"waiting", "waiting", "t_w1", "k_1111aaaa", true},
		{"done", "done", "", "", false},
	} {
		a.disc.d.members[0].Worker = st.worker
		a.disc.d.members[0].TaskID = st.taskID
		a.disc.d.members[0].ApplyPending = st.apply
		a.disc.d.execs["x_cycle"] = discExec{ID: "x_cycle", Member: "mb_hunter", State: st.state, Worker: st.worker, TaskID: st.taskID}
		a.disc.d.live = map[string]string{st.worker: st.state}
		a.markDiscDirty()
		assertUnbroken("exec-" + st.name)
	}

	// 2. 增删本地附件与召回附件，点击移除钮（KeepFocus 不丢焦不打断 IME）
	tmpFile := filepath.Join(t.TempDir(), "spec.txt")
	if err := os.WriteFile(tmpFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.attachDiscDraftPaths(room, ds, []string{tmpFile})
	assertUnbroken("attach-local-file")
	a.disc.recalledAtts = []discRecalledAttachment{{Token: "tok_1", AttachmentID: "a_rec1", Name: "note.md", Path: "note.md"}}
	ds.bumpComp()
	assertUnbroken("attach-recalled-file")
	if err := tt.Click(L().CommonRemove()); err != nil {
		t.Fatalf("click remove attachment: %v", err)
	}
	assertUnbroken("remove-attachment-click")

	// 3. 切换无竖杠单行引用条并点击清除钮
	a.quoteDiscMessage(a.disc.d, a.disc.d.msgs[0])
	assertUnbroken("quote-set")
	if err := tt.Click(L().CommonCancel()); err != nil {
		t.Fatalf("click clear quote: %v", err)
	}
	assertUnbroken("quote-clear")

	// 4. 排队队列、暂停态、同步飞书、全局 projects/workspaces/modelCatalogs 变化与全局 markDirty
	a.disc.d.queuedDrafts = []store.DiscQueuedMessage{{ID: "dq_1", Discussion: room, Body: "下一条任务", State: store.DiscQueueStateQueued}}
	a.disc.d.queuePaused = true
	a.disc.d.queuePauseReason = store.DiscQueuePauseUserStop
	a.disc.syncToLark = !a.disc.syncToLark
	a.modelCatalogRev++
	a.projects = append(a.projects, project{ID: "p_extra", Name: "Extra"})
	a.markDirty()
	assertUnbroken("queue-and-global-dirty")

	// 5. 全量 discussion.show 替换 *discDetail 实例时，disc-input 依然保持原实例且不中断 IME
	full := discView{
		Discussion: a.disc.d.info,
		Members:    a.disc.d.members,
		Messages:   a.disc.d.msgs,
		Live:       map[string]string{},
		QueuedDrafts: []store.DiscQueuedMessage{
			{ID: "dq_2", Discussion: room, Body: "刷新后排队消息", State: store.DiscQueueStateQueued},
		},
	}
	a.applyDiscussions(&discPoll{view: &full, key: room, since: 0, gen: a.discGen()})
	assertUnbroken("full-discView-replace")
}
