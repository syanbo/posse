package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/history"
	"posse/locales"
)

func ids(ps []project) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.ID
	}
	return out
}

func TestMoveProject(t *testing.T) {
	ps := []project{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	for _, tc := range []struct {
		id, target string
		want       []string
	}{
		{"a", "c", []string{"b", "c", "a", "d"}}, // 往下拖落在目标后面
		{"d", "b", []string{"a", "d", "b", "c"}}, // 往上拖落在目标前面
		{"a", "d", []string{"b", "c", "d", "a"}}, // 能拖到最后
		{"d", "a", []string{"d", "a", "b", "c"}}, // 能拖到最前
		{"b", "b", []string{"a", "b", "c", "d"}},
	} {
		if got := moveProject(ps, tc.id, tc.target); !slices.Equal(got, tc.want) {
			t.Errorf("move %s to %s = %v, want %v", tc.id, tc.target, got, tc.want)
		}
	}
}

func TestSortProjects(t *testing.T) {
	ps := []project{{ID: "1", Name: "beta"}, {ID: "2", Name: "Alpha"}, {ID: "3", Name: "gamma"}, {ID: "4", Name: "delta"}}
	// 排过序的在前，新加的按名称排在后面
	sortProjects(ps, []string{"3", "1", "gone"})
	if got := ids(ps); !slices.Equal(got, []string{"3", "1", "2", "4"}) {
		t.Fatalf("order = %v", got)
	}
}

func TestUIStateRoundTrip(t *testing.T) {
	home := t.TempDir()
	if s := loadUIState(home); s.Selected != "" || s.ProjectOrder != nil {
		t.Fatalf("missing file should load empty, got %+v", s)
	}
	want := uiState{Selected: "w_1", ProjectOrder: []string{"p2", "p1"}}
	if err := saveUIState(home, want); err != nil {
		t.Fatal(err)
	}
	got := loadUIState(home)
	if got.Selected != want.Selected || !slices.Equal(got.ProjectOrder, want.ProjectOrder) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// 在侧栏里把 Server 拖到 Apps 上，顺序和 ui.json 都要变；选中项变化也要写进 ui.json。
func TestSidebarReorderAndRemember(t *testing.T) {
	home := newTestHome(t)
	a := previewApp(t)
	a.home = home
	tt := newPreviewTester(a, true)
	from, ok := tt.Find("Server")
	if !ok {
		t.Fatal("Server row not found")
	}
	to, ok := tt.Find("Apps")
	if !ok {
		t.Fatal("Apps row not found")
	}
	tt.Press(from.Center(), 0)
	tt.Frame()
	for i := 1; i <= 6; i++ {
		y := from.Y + from.H/2 + (to.Y-from.Y)*float32(i)/6
		tt.MoveTo(ui.Point{X: from.X + from.W/2, Y: y})
		tt.Frame()
	}
	tt.Release(to.Center())
	tt.Frame()
	tt.Frame()
	if got := ids(a.projects)[:4]; !slices.Equal(got, []string{"p4", "p1", "p2", "p3"}) {
		t.Fatalf("order after drag = %v", ids(a.projects))
	}
	waitState(t, home, func(s uiState) bool { return len(s.ProjectOrder) > 0 && s.ProjectOrder[0] == "p4" })

	if err := tt.Click("Chat"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	waitState(t, home, func(s uiState) bool { return s.Selected == "w2" })
}

// waitState 等后台写完 ui.json。
func waitState(t *testing.T, home string, ok func(uiState) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(uiStatePath(home)); err == nil && ok(loadUIState(home)) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ui.json = %+v", loadUIState(home))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 侧栏最多三层：项目、工作区（只有主工作区时省掉）、会话（agent 和运行中的 shell）。
func TestSidebarTree(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.sectionsOpen = map[string]*bool{}
	tt := newPreviewTester(a, true)
	// 窗口高一些：侧栏顶上任务、历史、技能之后，展开的 ios-crash 才在窗口里点得到
	tt.Resize(1200, 900)
	tt.Frame()
	for _, label := range []string{"重写 posse 界面", "feat-login", "ios-crash"} {
		if _, ok := tt.Find(label); !ok {
			t.Fatalf("%q not shown", label)
		}
	}
	// 标签栏里也有 zsh，只能从侧栏的行里看
	if !slices.Contains(a.navOrder, navTarget{ws: "w1", term: "t3"}) {
		t.Fatal("running shell missing from the sidebar")
	}
	// 单击会话切到这个终端。测试里没有常驻进程，先让界面以为已经接入了它，免得去接入
	// Apps 下面的第一个 Codex 是 t2（feat-login 里的 t5 排在后面）
	a.panes[0].id = "t2"
	if err := tt.Click("Codex"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.selected != "w1" || a.activeTerm["w1"] != "t2" {
		t.Fatalf("after click: selected %q term %q", a.selected, a.activeTerm["w1"])
	}
	// 项目标题行只展开收起，不改选中
	if err := tt.Click("Skill"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if a.selected != "w1" || *a.sectionsOpen["p5"] {
		t.Fatalf("after header click: selected %q open %v", a.selected, *a.sectionsOpen["p5"])
	}
	if _, ok := tt.Find("feat-login"); ok {
		t.Fatal("worktree row shown while project is collapsed")
	}
	if err := tt.Click("展开 3 个工作区"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	// ios-crash 没有终端，选中它不会去接入常驻进程
	if err := tt.Click("ios-crash"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.selected != "w9" {
		t.Fatalf("selected %q, want w9", a.selected)
	}
	// 方向键：从 ios-crash 往上是 feat-login 里的会话
	a.navCur = -1
	a.markDirty()
	tt.Frame()
	if a.navCur < 0 || a.navOrder[a.navCur] != (navTarget{ws: "w9"}) {
		t.Fatalf("navCur %d not on w9", a.navCur)
	}
	if prev := a.navOrder[a.navCur-1]; prev != (navTarget{ws: "w6", term: "t5"}) {
		t.Fatalf("row above ios-crash = %+v", prev)
	}
}

// 侧栏：拖右边缘调宽（有上下限），开关和 ⌘B 收起展开，都记进 ui.json。
func TestSidebarToggleAndResize(t *testing.T) {
	home := newTestHome(t)
	a := previewApp(t)
	a.home = home
	tt := newPreviewTester(a, true)
	x := navigationWidth() + sidebarDefault()
	tt.MoveTo(ui.Point{X: x, Y: 400})
	tt.Press(ui.Point{X: x, Y: 400}, 0)
	tt.MoveTo(ui.Point{X: x + 60, Y: 400})
	tt.MoveTo(ui.Point{X: x + 80, Y: 400})
	tt.Frame()
	tt.Release(ui.Point{X: x + 80, Y: 400})
	tt.Frame()
	if a.state.SidebarWidth != sidebarDefault()+80 {
		t.Fatalf("width after drag = %v", a.state.SidebarWidth)
	}
	waitState(t, home, func(s uiState) bool { return s.SidebarWidth == sidebarDefault()+80 })
	// 拖得太窄停在下限
	x = navigationWidth() + a.sidebarWidth()
	tt.MoveTo(ui.Point{X: x, Y: 400})
	tt.Press(ui.Point{X: x, Y: 400}, 0)
	tt.MoveTo(ui.Point{X: x - 400, Y: 400})
	tt.Frame()
	tt.Release(ui.Point{X: x - 400, Y: 400})
	tt.Frame()
	if a.sidebarWidth() != sidebarMin() {
		t.Fatalf("width after narrow drag = %v", a.sidebarWidth())
	}

	if err := tt.Click("收起侧栏 ⌘B"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !a.state.SidebarHidden {
		t.Fatal("sidebar not hidden")
	}
	if _, ok := tt.Find("定时任务"); !ok {
		t.Fatal("global navigation hidden with sidebar")
	}
	if _, ok := tt.Find("工作台"); !ok {
		t.Fatal("workbench navigation tile hidden with sidebar")
	}
	if _, ok := tt.Find("feat-login"); ok {
		t.Fatal("workspace tree shown while hidden")
	}
	waitState(t, home, func(s uiState) bool { return s.SidebarHidden })
	tt.Key(ui.Cmd, ui.KeyB)
	tt.Frame()
	if a.state.SidebarHidden {
		t.Fatal("⌘B did not show the sidebar")
	}
	if _, ok := tt.Find("收起侧栏 ⌘B"); !ok {
		t.Fatal("toggle missing after showing sidebar")
	}
}

// settle 多画几帧，等滑进滑出的动画（200ms）走完。
// findTab 找标签栏上写着 label 的标签：侧栏的会话行写着同样的名字、排在前面，先收起项目 project 再找，找到后展开回去。
func findTab(t *testing.T, a *app, tt *ui.Tester, project, label string) ui.Rect {
	t.Helper()
	open := a.sectionsOpen[project]
	if open == nil {
		t.Fatalf("project %s has no section", project)
	}
	*open = false
	a.markDirty()
	settle(tt)
	r, ok := tt.Find(label)
	*open = true
	a.markDirty()
	settle(tt)
	if !ok {
		t.Fatalf("tab %q missing", label)
	}
	return r
}

func settle(tt *ui.Tester) {
	for range 5 {
		tt.Frame()
		pass(tt, 60*time.Millisecond)
		tt.Advance(60 * time.Millisecond)
	}
	tt.Frame()
}

// 右侧面板：点外面收起；点面板里面不收。
func TestRightPanelDismiss(t *testing.T) {
	a := previewApp(t)
	previewHistory(a, "")
	a.selected = "w1"
	open := func() { a.state.RightPanel = panelUsage }
	open()
	tt := newPreviewTester(a, true)

	// 终端区域的左上角，离面板很远
	tt.ClickAt(ui.Point{X: 500, Y: 200})
	tt.Frame()
	if a.state.RightPanel != "" {
		t.Fatal("outside click did not close the panel")
	}

	open()
	a.markDirty()
	tt.Frame()
	// 面板里列表下面的空白处（窗口 1200×760，面板贴右边 280 宽，底下是 34 高的状态栏）
	tt.ClickAt(ui.Point{X: 1050, Y: 660})
	tt.Frame()
	if a.state.RightPanel != panelUsage {
		t.Fatal("click inside closed the panel")
	}
}

// 任务、历史、手机、设置页右上角的关闭回到上次看的工作区，⌘W 也一样；历史页的内容一起放掉。
func TestCloseBoard(t *testing.T) {
	a := previewApp(t)
	a.home = newTestHome(t)
	// 回到有终端的工作区会去接常驻进程，预览里没有，从一个没终端的工作区开始
	for _, w := range a.workspaces {
		if len(w.Terminals) == 0 {
			a.selected = w.ID
			break
		}
	}
	tt := newPreviewTester(a, true)
	start := a.selected
	for _, open := range []func(){
		// 预览里没有常驻进程：先当作已经在看，不触发去读
		func() {
			a.history.visible = true
			a.selected = historyBoardID
			a.history.setSessions([]history.Session{{ID: "s"}})
		},
		func() { a.sched.list, a.selected = nil, taskBoardID },
	} {
		open()
		a.markDirty()
		tt.Frame()
		if err := tt.Click("关闭 ⌘W"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if a.selected != start {
			t.Fatalf("after close selected = %q, want %q", a.selected, start)
		}
	}
	if a.history.sessions != nil {
		t.Fatal("history sessions kept after close")
	}
	a.sched.list, a.selected = nil, taskBoardID
	a.markDirty()
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyW)
	tt.Frame()
	if a.selected != start {
		t.Fatalf("⌘W left selected = %q", a.selected)
	}
}

func TestSaveUIStateOrderPerHost(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	older, newer := uiSaveSeq.Add(1), uiSaveSeq.Add(1)
	if err := saveUIStateSeq(b, uiState{Selected: "host-b"}, newer); err != nil {
		t.Fatal(err)
	}
	if err := saveUIStateSeq(a, uiState{Selected: "host-a"}, older); err != nil {
		t.Fatal(err)
	}
	if loadUIState(a).Selected != "host-a" || loadUIState(b).Selected != "host-b" {
		t.Fatal("one host suppressed the other host state save")
	}
}

// 后台保存的协程不按发起的顺序跑完：先发起的晚写到，不能盖掉后发起的。
func TestSaveUIStateOrder(t *testing.T) {
	home := t.TempDir()
	older := uiSaveSeq.Add(1)
	newer := uiSaveSeq.Add(1)
	if err := saveUIStateSeq(home, uiState{Selected: "newer"}, newer); err != nil {
		t.Fatal(err)
	}
	if err := saveUIStateSeq(home, uiState{Selected: "older"}, older); err != nil {
		t.Fatal(err)
	}
	if got := loadUIState(home).Selected; got != "newer" {
		t.Fatalf("selected = %q, want newer", got)
	}
}

// TestSidebarCollapsedPersistence 验证工作台侧栏的项目（含单/多工作区、草稿）与「群聊」折叠状态写入 ui.json，
// 窗口重开后保留收起态不被启动滚动误展开，且已删除项目的 ID 会被清理。
func TestSidebarCollapsedPersistence(t *testing.T) {
	home := t.TempDir()
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.home = ""
	a.selected = "w8" // 落在多工作区项目 p6（Works）内

	// 收起 p1（单工作区）、p6（含当前选中工作区 w8 的多工作区）以及置顶「群聊」分组
	a.setSectionOpen("p1", false)
	a.setSectionOpen("p6", false)
	a.setGroupChatsOpen(false)
	a.state.Selected = "w8"
	if err := saveUIStateSeq(home, a.state, uiSaveSeq.Add(1)); err != nil {
		t.Fatal(err)
	}

	// 模拟退出窗口后重新打开（newHostApp 会设 revealSel=true、revealKeepCollapsed=true）
	b := newHostApp(&client.Client{Socket: filepath.Join(t.TempDir(), "none.sock")}, home)
	b.home = ""
	b.projects, b.workspaces = slices.Clone(a.projects), slices.Clone(a.workspaces)
	b.apply(b.projects, b.workspaces)
	previewDiscussion(b)
	b.selected = "w8"
	tt := newTester(b.build, 1200, 760)
	tt.Frame()
	if *b.sectionOpenPtr("p1") || *b.sectionOpenPtr("p6") || *b.groupChatsOpenPtr() {
		t.Fatalf("reopened sections expanded unexpectedly: p1=%v p6=%v groupChats=%v",
			*b.sectionOpenPtr("p1"), *b.sectionOpenPtr("p6"), *b.groupChatsOpenPtr())
	}
	if b.revealSel || b.revealKeepWS != "" {
		t.Fatalf("startup reveal flags not cleared: revealSel=%v keep=%q", b.revealSel, b.revealKeepWS)
	}

	// 主动定位（非启动恢复）仍应自动展开包含目标工作区的收起项目
	b.selected, b.revealSel = "w8", true
	b.markDirty()
	tt.Frame()
	if !*b.sectionOpenPtr("p6") {
		t.Fatal("explicit reveal did not expand collapsed project p6")
	}

	// 退出停留在设置页重开后，首次显式跳到已收起项目时不应被启动标记吞掉
	a.state.Selected = settingsBoardID
	if err := saveUIStateSeq(home, a.state, uiSaveSeq.Add(1)); err != nil {
		t.Fatal(err)
	}
	s := newHostApp(&client.Client{Socket: filepath.Join(t.TempDir(), "none.sock")}, home)
	s.home = ""
	s.projects, s.workspaces = slices.Clone(a.projects), slices.Clone(a.workspaces)
	s.apply(s.projects, s.workspaces)
	previewDiscussion(s)
	s.selected, s.revealSel = "w8", true
	newTester(s.build, 1200, 760).Frame()
	if !*s.sectionOpenPtr("p6") {
		t.Fatal("reopening from settings swallowed explicit reveal of collapsed project p6")
	}

	// 显式打开群聊（含已归档群聊）应自动展开收起的群聊分组与归档子组
	s.setGroupChatsOpen(false)
	s.discArchivedOpen = false
	s.openDiscTab("fp/d_3")
	if !*s.groupChatsOpenPtr() || !s.discArchivedOpen {
		t.Fatalf("openDiscTab did not expand collapsed group chats / archived: open=%v archived=%v",
			*s.groupChatsOpenPtr(), s.discArchivedOpen)
	}

	// 项目被移除后清理残余的 collapsedSections 记录
	b.setSectionOpen("p_removed", false)
	b.apply(b.projects, b.workspaces)
	if slices.Contains(b.state.CollapsedSections, "p_removed") {
		t.Fatalf("stale project ID not pruned from CollapsedSections: %v", b.state.CollapsedSections)
	}
}

// TestWebTabsPersistAndLazyRestore 验证网页标签持久化与重开窗口时的懒加载恢复：
// 1. 保留文件与网页混排顺序及分栏位置，不把 web:N 写入旧字段 Open，过滤空白页与 about:blank；
// 2. 重开窗口单栏模式下恢复到标签栏但不自动切走终端，网页处于休眠态（view == nil），再次保存不丢失；
// 3. 推进 webSeq 避免与恢复标签撞键，点开网页标签后退出休眠态触发按需挂载。
func TestWebTabsPersistAndLazyRestore(t *testing.T) {
	home := t.TempDir()
	a := previewApp(t)
	offlineClient(t, a)
	a.home = ""
	w := a.workspace("w1")
	if w == nil {
		t.Fatal("missing workspace w1")
	}
	v := a.filesFor(w)
	filePath := filepath.Join(w.Path, "README.md")
	fileDoc1 := newFileDoc(filePath)
	v.docs = []*fileDoc{fileDoc1}

	wd1, d1 := a.openWebTab(w, "https://example.com/docs", false)
	wd1.title = "API Docs"
	a.saveFilesState(v)
	// 空白页与非可重开协议（about:blank / blob: / data: / javascript:）不应持久化
	for _, bad := range []string{"", "about:blank", "blob:https://example.com/123", "data:text/html,<h1>x</h1>", "javascript:alert(1)"} {
		a.openWebTab(w, bad, false)
	}
	a.saveFilesState(v)

	saved := a.state.Files[w.ID]
	if slices.Contains(saved.Open, d1.path) {
		t.Fatalf("legacy Open must not include virtual web path: %v", saved.Open)
	}
	if len(saved.Tabs) != 2 || saved.Tabs[0].Path != filePath || saved.Tabs[1].Path != d1.path ||
		saved.Tabs[1].WebURL != "https://example.com/docs" || saved.Tabs[1].WebTitle != "API Docs" {
		t.Fatalf("unexpected persisted tabs: %+v", saved.Tabs)
	}

	// 写入 ui.json 并另起窗口，先在未访问 w1 的情况下验证：
	// 1. CLI webDocs(w1) 能直接看到持久化网页且不触发目录树读取（dirsLoaded == false）；
	// 2. 在另一个工作区先开新网页时，webSeq 已被预留，不会与 w1 恢复编号撞号。
	if err := saveUIStateSeq(home, a.state, uiSaveSeq.Add(1)); err != nil {
		t.Fatal(err)
	}
	b := newHostApp(&client.Client{Socket: filepath.Join(t.TempDir(), "none.sock")}, home)
	b.home = ""
	b.projects, b.workspaces = slices.Clone(a.projects), slices.Clone(a.workspaces)
	b.apply(b.projects, b.workspaces)
	b.selected = "w5"
	wb := b.workspace(w.ID)
	if w5 := b.workspace("w5"); w5 != nil {
		_, dOther := b.openWebTab(w5, "https://other.example", false)
		if dOther.path == d1.path {
			t.Fatalf("web tab in another workspace collided with reserved saved ID %q", d1.path)
		}
	}
	if docs := b.webDocs(wb); len(docs) != 1 || docs[0].url != "https://example.com/docs" || !docs[0].dormant {
		t.Fatalf("CLI webDocs on unselected workspace missed restored web tab: %+v", docs)
	}
	if b.files[w.ID] == nil || b.files[w.ID].dirsLoaded {
		t.Fatalf("restoring tab bar metadata must not trigger eager directory reads: view=%+v", b.files[w.ID])
	}

	// 切到 w1 验证单栏恢复：保留在标签栏、停留在终端、保持休眠
	b.selected = w.ID
	b.syncColumns(wb)

	if len(b.cols) != 1 || !slices.Contains(b.cols[0].tabs, docKey(d1)) || !slices.Contains(b.cols[0].tabs, docKey(fileDoc1)) {
		t.Fatalf("restored tabs missing in single-pane bar: cols=%+v", b.cols)
	}
	if b.cols[0].active == docKey(d1) {
		t.Fatalf("single-pane restore should stay on terminal instead of activating web tab: active=%q", b.cols[0].active)
	}
	restored := b.docByKey(wb, docKey(d1))
	if restored == nil || restored.web == nil || !restored.web.dormant || restored.web.view != nil {
		t.Fatalf("restored web tab should stay dormant with nil view: %+v", restored)
	}
	if got := restored.name(locales.In("zh-Hans")); got != "API Docs" {
		t.Fatalf("dormant web tab title = %q, want API Docs", got)
	}

	// 未点击休眠标签再次保存：仍然保留在 ui.json
	b.saveFilesState(b.files[w.ID])
	if got := b.state.Files[w.ID].Tabs; len(got) != 2 || got[1].WebURL != "https://example.com/docs" {
		t.Fatalf("re-saving dormant web tab lost state: %+v", got)
	}

	// 跳转到新地址时清空上一页标题再落盘，避免新 URL 配旧标题
	b.loadWeb(restored.web, "https://example.com/next")
	if restored.web.title != "" || b.state.Files[w.ID].Tabs[1].WebTitle != "" || b.state.Files[w.ID].Tabs[1].WebURL != "https://example.com/next" {
		t.Fatalf("loadWeb left stale title in state: title=%q tab=%+v", restored.web.title, b.state.Files[w.ID].Tabs[1])
	}

	// 无窗口时复用休眠标签应返回错误而非假成功
	restored.web.dormant = true
	if err := b.reuseWebTab(wb, restored, "https://example.com/reuse", false); err == nil {
		t.Fatal("reuseWebTab without window should report mount error")
	}

	// 点击切到休眠网页标签并渲染一帧：触发按需挂载（dormant 转为 false）
	restored.web.dormant = true
	b.selectKey(wb, docKey(restored), true)
	tt := newTester(b.build, 1200, 760)
	tt.Frame()
	if restored.web.dormant {
		t.Fatal("visiting restored web tab did not wake it from dormant state")
	}

	// 删除工作区后 pruneFiles 同步清理 ui.json 中已失效的 Files 记录
	b.state.Files["w_deleted"] = filesState{Tabs: []fileTabState{{Path: "web:99", WebURL: "https://stale.example"}}}
	b.pruneFiles()
	if _, ok := b.state.Files["w_deleted"]; ok {
		t.Fatal("pruneFiles did not remove deleted workspace entry from state.Files")
	}

	// 分栏模式：Panes 里引用 doc:web:<n> 经重启后仍留在原分栏格
	c := newHostApp(&client.Client{Socket: filepath.Join(t.TempDir(), "none.sock")}, home)
	c.home = ""
	c.projects, c.workspaces = slices.Clone(a.projects), slices.Clone(a.workspaces)
	c.state.Panes = map[string]layoutState{
		w.ID: twoCols([]string{"t1"}, []string{docKey(d1)}, 0),
	}
	c.apply(c.projects, c.workspaces)
	c.selected = w.ID
	wc := c.workspace(w.ID)
	c.syncColumns(wc)
	if len(c.cols) != 2 || !slices.Equal(c.cols[1].tabs, []string{docKey(d1)}) {
		t.Fatalf("split-pane web tab not restored into original column: %+v", c.cols)
	}
}

func TestSaveStateFileClonesDisabledPosseSkillsNoRace(t *testing.T) {
	a := &app{home: t.TempDir()}
	a.state.DisabledPosseSkills = []string{"skill-a", "skill-b", "skill-c"}

	a.saveStateFile()
	a.setPosseSkillDisabled("skill-a", false)
	uiSaveWG.Wait()

	if len(a.state.DisabledPosseSkills) != 2 {
		t.Fatalf("DisabledPosseSkills = %v, want 2 items", a.state.DisabledPosseSkills)
	}
}
