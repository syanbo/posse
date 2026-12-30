package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
	"posse/locales"
)

// TestGroupChatSidebarPlacementAndTabLifecycle 验证群聊独立单顶栏主视图核心行为：
// 1. 「群聊」置顶在工作区侧栏「草稿」下方、「项目」上方，全局导航栏无「讨论」磁贴；
// 2. 点击群聊打开独立单顶栏视图（selected = disc:<key>），不混入工作区标签栏与 paneIDs；
// 3. ⌘W / closeTab 关闭群聊视图而不归档，并切回之前所在的工作区与终端。
func TestGroupChatSidebarPlacementAndTabLifecycle(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.disc.list[0].Lark = true
	a.chatDir = "/Users/x/Chat"
	a.selected = a.workspaces[0].ID
	a.disc.panel = false

	tt := newPreviewTester(a, true)

	// 全局导航栏已用「机器人」替代原「讨论」
	if _, ok := tt.Find("讨论"); ok {
		t.Fatal("legacy discussions tile still shown in global navigation")
	}
	if _, ok := tt.Find("机器人"); !ok {
		t.Fatal("bots tile missing in global navigation")
	}

	// 工作区侧栏中：草稿 < 机器人 < 项目（Apps）
	draftRect, ok := tt.Find("草稿")
	if !ok {
		t.Fatal("drafts row missing")
	}
	gcRect, ok := tt.Find("机器人")
	if !ok {
		t.Fatal("bots section missing")
	}
	appsRect, ok := tt.Find("Apps")
	if !ok {
		t.Fatal("projects tree missing")
	}
	if !(draftRect.Y < gcRect.Y && gcRect.Y < appsRect.Y) {
		t.Fatalf("expected 草稿 < 群聊 < Apps, got draft=%v gc=%v apps=%v", draftRect, gcRect, appsRect)
	}

	// 点击群聊行：进入独立单顶栏群聊视图（selected = disc:fp/d_1），保留左侧工作区侧栏，且不污染工作区标签栏
	if err := tt.Click("重做登录流程"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if a.selected != discTabKey("fp/d_1") {
		t.Fatalf("selected = %q, want %q", a.selected, discTabKey("fp/d_1"))
	}
	if got := a.activeDiscKey(); got != "fp/d_1" {
		t.Fatalf("activeDiscKey = %q, want fp/d_1", got)
	}
	// 主区只有群聊自己的单层顶栏：不再出现工作区标签栏的新建终端按钮，顶栏右侧也不再显示易产生歧义的 × 关闭按钮
	if _, ok := tt.Find("新建终端"); ok {
		t.Fatal("workspace tab bar unexpectedly shown above standalone group chat")
	}
	if _, ok := tt.Find(a.withKey("关闭", "closeTab")); ok {
		t.Fatal("standalone group chat header should not show close board × button")
	}
	if _, ok := tt.Find("显示详情"); !ok {
		t.Fatal("group chat header detail toggle missing")
	}
	var titles int
	for _, txt := range tt.Texts() {
		if txt == "重做登录流程" {
			titles++
		}
	}
	// 侧栏单行群聊行（行标签与唯一文字同名会被 Tester.labelShown 去重）1 份 + 主区单顶栏 1 份，共 2 份（若存在双顶栏则是 3 份）
	if titles != 2 {
		t.Fatalf("found %d copies of title in window, want 2 (sidebar row + single header)", titles)
	}

	// ⌘W 关闭群聊视图，回到之前的工作区，列表里的群聊仍为 active
	a.closeTab(appL())
	settle(tt)
	if a.activeDiscKey() != "" || a.selected != a.workspaces[0].ID {
		t.Fatalf("after closeTab selected=%q activeDiscKey=%q, want %q / empty", a.selected, a.activeDiscKey(), a.workspaces[0].ID)
	}
	if s := a.discussion("fp/d_1"); s == nil || s.Status != "active" {
		t.Fatalf("closing group chat view unexpectedly mutated discussion: %+v", s)
	}
}

// TestGroupChatVirtualWorkspaceFallbackAndMigration 验证本机零项目 / Mirror 群聊可直接以独立视图打开，
// 不依赖工作区存在，也不会将 disc: 哨兵写脏持久化的 Selected / LastWorkspace。
func TestGroupChatVirtualWorkspaceFallbackAndMigration(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.projects = nil
	a.workspaces = nil
	a.indexWorkspaces()
	a.disc.list = []discSummary{
		{Key: "peer/d_mirror", Title: "跨主机联调", Mirror: true, ProjectName: "Alice Mac", Status: "active"},
		{Key: "peer/d_mirror2", Title: "联调记录二", Mirror: true, ProjectName: "Bob Mac", Status: "active"},
	}
	a.disc.d = &discDetail{key: "peer/d_mirror", info: a.disc.list[0], md: map[string][]mdBlock{}}
	a.disc.details = map[string]*discDetail{
		"peer/d_mirror":  a.disc.d,
		"peer/d_mirror2": {key: "peer/d_mirror2", info: a.disc.list[1], md: map[string][]mdBlock{}},
	}

	a.openDiscTab("peer/d_mirror")
	if a.selected != discTabKey("peer/d_mirror") {
		t.Fatalf("selected = %q, want %q", a.selected, discTabKey("peer/d_mirror"))
	}
	tt := newPreviewTester(a, true)
	if !tt.HasText("跨主机联调") {
		t.Fatal("mirror group chat did not render with zero local projects")
	}
	// 群聊视图键绝不能写脏持久化的 LastWorkspace 或 Selected
	if isDiscKey(a.state.LastWorkspace) || isDiscKey(a.state.Selected) {
		t.Fatalf("disc key leaked to persisted state: selected=%q last=%q", a.state.Selected, a.state.LastWorkspace)
	}
	a.openDiscTab("peer/d_mirror2")
	settle(tt)
	if a.activeDiscKey() != "peer/d_mirror2" || !tt.HasText("联调记录二") {
		t.Fatalf("switching mirror group chat failed: active=%q", a.activeDiscKey())
	}
}

// TestGroupChatWorkersFoldAndWaitingReveal 验证项目侧栏彻底隐藏未置顶的机器人后台 worker 终端、
// 仅保留常规会话与用户主动置顶的终端，且托管终端顶部仍保留一键「打开对话」回跳条。
func TestGroupChatWorkersFoldAndWaitingReveal(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	// 给 w1（Apps/main）塞入：一个普通终端、一个群聊后台终端（working）、一个固定的群聊终端
	for i := range a.workspaces {
		if a.workspaces[i].ID == "w1" {
			a.workspaces[i].Terminals = []terminalInfo{
				{ID: "t_reg", WorkspaceID: "w1", Agent: "claude", Title: "常规开发会话", Running: true, AgentState: state("idle")},
				{ID: "t_gc_bg", WorkspaceID: "w1", Agent: "codex", Title: "群聊后台执行", Running: true, AgentState: state("working"),
					DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Codex 审查"},
				{ID: "t_gc_pin", WorkspaceID: "w1", Agent: "claude", Title: "固定群聊终端", Running: true, Pinned: true, AgentState: state("idle"),
					DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Claude 方案"},
			}
		}
	}
	a.indexWorkspaces()
	a.selected = "w1"
	a.activeTerm["w1"] = "t_reg"

	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
	}, 320, 900)
	settle(tt)

	// 常规会话与已固定项可见；未置顶的后台机器人终端彻底收口到会话内 Tab，不再出现在项目侧栏与项目标签栏
	if !tt.HasText("常规开发会话") || !tt.HasText("固定群聊终端") {
		t.Fatal("regular or pinned session missing")
	}
	if tt.HasText("机器人后台终端 (1)") || tt.HasText("群聊后台执行") {
		t.Fatal("unpinned bot background worker should be hidden from workspace sidebar")
	}
	w1 := a.workspace("w1")
	gotTabs := a.tabKeys(w1)
	if !slices.Contains(gotTabs, "t_reg") || !slices.Contains(gotTabs, "t_gc_pin") || slices.Contains(gotTabs, "t_gc_bg") {
		t.Fatalf("workspace tabKeys = %v, want t_reg & t_gc_pin without unpinned bot worker t_gc_bg", gotTabs)
	}
	// 跨入口直接 openTerminal 未固定的机器人后台终端时，应切到所属会话的内置终端 Tab，而不是切回项目工作区
	a.openTerminal("w1", "t_gc_bg")
	if a.activeDiscKey() != "fp/d_1" {
		t.Fatalf("openTerminal on unpinned bot worker did not route to discussion tab, activeDiscKey=%q selected=%q", a.activeDiscKey(), a.selected)
	}
	if st := a.discTabsFor("fp/d_1"); st.active != discTermTabKey("t_gc_bg") {
		t.Fatalf("openTerminal did not activate discussion sub-tab, active=%q", st.active)
	}
	a.selected = "w1"
	a.activeTerm["w1"] = "t_reg"

	// 即使后台 worker 进入 waiting 状态，也不再在项目侧栏冒出冗余的后台终端分组
	for i := range a.workspaces {
		if a.workspaces[i].ID == "w1" {
			a.workspaces[i].Terminals[1].AgentState = state("waiting")
		}
	}
	a.indexWorkspaces()
	settle(tt)
	if tt.HasText("机器人后台终端 (1)") || tt.HasText("群聊后台执行") {
		t.Fatal("waiting bot background worker should stay inside chat tabs instead of workspace sidebar")
	}

	// 测试终端顶部托管条与一键「打开对话」跳转
	term := a.workspaces[0].Terminals[1]
	barTester := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.discTerminalBar(&a.workspaces[0], term) })
	}, 800, 120)
	settle(barTester)
	if !barTester.HasText("由机器人「重做登录流程」（Codex 审查）托管") {
		t.Fatal("hosted terminal bar text missing")
	}
	if err := barTester.Click("打开对话"); err != nil {
		t.Fatal(err)
	}
	settle(barTester)
	if a.activeDiscKey() != "fp/d_1" {
		t.Fatalf("clicking 打开对话 did not focus discussion tab, got %q", a.activeDiscKey())
	}
}

// TestGroupChatRightPanelMutualExclusion 验证独立群聊详情栏默认展开、开关持久化且不与工作区右侧文件栏冲突：
// 1. 新窗口默认展开详情栏（DiscPanelHidden == false）；
// 2. 即使所属工作区的文件栏开着，切到群聊后文件栏隐藏、群聊详情栏可自由开关，且绝不改写工作区的 FilesPanels 持久化状态。
func TestGroupChatRightPanelMutualExclusion(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	if fresh := newHostApp(a.c, t.TempDir()); !fresh.disc.panel {
		t.Fatal("newHostApp should default group chat detail panel to open")
	}
	w := a.workspace("w5")
	a.setFilesPanel(w.ProjectID, true)
	a.openDiscTab("fp/d_1")
	a.disc.panel = true

	tt := newPreviewTester(a, true)
	if a.filesPanelOpen() {
		t.Fatal("workspace files panel must stay closed while viewing standalone group chat")
	}
	if !tt.HasText("搜索这个会话") {
		t.Fatal("default-open group chat detail panel missing")
	}
	if err := tt.Click("隐藏详情"); err != nil {
		t.Fatalf("click hide disc-panel failed: %v", err)
	}
	settle(tt)
	if a.disc.panel || !a.state.DiscPanelHidden {
		t.Fatalf("hiding group chat detail panel did not persist: panel=%v hidden=%v", a.disc.panel, a.state.DiscPanelHidden)
	}
	if err := tt.Click("显示详情"); err != nil {
		t.Fatalf("click show disc-panel failed: %v", err)
	}
	settle(tt)
	if !a.disc.panel || a.state.DiscPanelHidden || !tt.HasText("搜索这个会话") {
		t.Fatalf("opening group chat detail panel failed: panel=%v hidden=%v", a.disc.panel, a.state.DiscPanelHidden)
	}
	if !a.state.FilesPanels[w.ProjectID] {
		t.Fatal("viewing group chat unexpectedly cleared workspace FilesPanels state")
	}
}

// TestGroupChatOpenWorkerSplitsSideBySide 验证从会话内点「打开终端」时留在当前会话页并在顶栏打开终端 Tab，
// 关闭终端 Tab 后回到主「对话」Tab，不再强行跳走去项目工作区。
func TestGroupChatOpenWorkerSplitsSideBySide(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.openDiscTab("fp/d_1")
	w := a.workspace("w5")
	w.Terminals = append(w.Terminals,
		terminalInfo{
			ID: "t_worker_split_1", WorkspaceID: "w5", Agent: "claude", Title: "Claude 方案", Running: true,
			DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Claude 方案",
		},
	)
	a.indexWorkspaces()

	a.openDiscWorkerTerminal("w5", "t_worker_split_1")
	if a.activeDiscKey() != "fp/d_1" {
		t.Fatalf("openDiscWorkerTerminal should stay in discussion fp/d_1, got selected=%q", a.selected)
	}
	st := a.discTabsFor("fp/d_1")
	if st.active != discTermTabKey("t_worker_split_1") || len(st.tabs) != 0 {
		t.Fatalf("expected active embedded terminal view without adding top tab, got active=%q tabs=%+v", st.active, st.tabs)
	}
	a.closeDiscSubTab("fp/d_1", st.active)
	if st.active != "" || len(st.tabs) != 0 {
		t.Fatalf("closing embedded terminal view should return to chat, got active=%q tabs=%+v", st.active, st.tabs)
	}
}

// TestGroupChatLeaveToWorkspaceAndRunningSidebar 验证：
// 1. 在群聊 Tab 上点击所属工作区或草稿行可退回工作区（不再卡死在群聊，也不误折叠会话列表）；
// 2. 侧栏切到「运行中」（sidebarByStatus）过滤时仍保留「群聊」分组入口。
func TestGroupChatLeaveToWorkspaceAndRunningSidebar(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	// w5 是单工作区项目或主工作区，打开其上的群聊 Tab
	a.openDiscTab("fp/d_1")
	w5 := a.workspace("w5")
	if a.activeDiscKey() != "fp/d_1" {
		t.Fatalf("activeDiscKey = %q, want fp/d_1", a.activeDiscKey())
	}
	// 清空 w5 常规终端以验证空工作区场景也能退回启动页
	w5.Terminals = nil
	a.indexWorkspaces()
	a.focusWorkspaceSurface(w5)
	if a.activeDiscKey() != "" || a.selected != "w5" {
		t.Fatalf("focusWorkspaceSurface did not leave group chat: selected=%q activeDisc=%q", a.selected, a.activeDiscKey())
	}
	// 重新打开会话 Tab，并验证「运行中」过滤下侧栏依然展示「机器人」与飞书会话
	a.disc.list[0].Lark = true
	a.openDiscTab("fp/d_1")
	a.state.SidebarGroup = sidebarByStatus
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
	}, 320, 900)
	settle(tt)
	if !tt.HasText("机器人") || !tt.HasText("重做登录流程") {
		t.Fatal("bots section missing in running sidebar filter mode")
	}
}

// TestGroupChatAtGlobalRolesAndLarkBadge 验证：
// 1. 输入框 @ 同时检索群内成员与尚未入群的全局角色，句首选中进接收者列表，句中已有接单目标时保留 @角色名 触发自然编排；
// 2. 侧栏群聊行根据结构化 s.Lark 显示飞书图标（带「飞书」标签/提示，不再是文字胶囊），并与侧栏子级按 navIndent 对齐。
func TestGroupChatAtGlobalRolesAndLarkBadge(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.disc.list[0].Lark = true
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_sec", Name: "安全审计", Description: "只读安全检查", Agent: "codex", Permission: store.BotPermReadOnly, Color: 2},
		{ID: "r_dup", Name: "Claude 方案", Description: "与群内成员同名，应去重", Agent: "claude"},
	}

	// 验证候选检索：应含群内成员与未入群的「安全审计」，不重复列同名「Claude 方案」
	cands := atCandidatesWithRoles(a.disc.d, activeMembers(a.disc.d), a.roles.list, "")
	var secCand *atCandidate
	dupCount := 0
	for i := range cands {
		if cands[i].role != nil && cands[i].role.ID == "r_sec" {
			secCand = &cands[i]
		}
		if cands[i].name() == "Claude 方案" {
			dupCount++
		}
	}
	if secCand == nil {
		t.Fatal("global role r_sec missing from @ candidates")
	}
	if dupCount != 1 {
		t.Fatalf("duplicate member/role candidate count = %d, want 1", dupCount)
	}

	// 句首无目标时选中全局角色：加入接收者 targets（发送即按需入群）
	a.disc.targets = nil
	out := a.pickAt("@安全", 0, "安全", *secCand)
	if out != "" || !slices.Equal(a.disc.targets, []string{"r_sec"}) {
		t.Fatalf("leading @ global role: out=%q targets=%v", out, a.disc.targets)
	}

	// 已有接单目标且在正文中间输入 @：保留 @安全审计 供自然语言编排
	out = a.pickAt("先看方案再让 @安全 复查", 7, "安全", *secCand)
	if out != "先看方案再让 @安全审计  复查" || !slices.Equal(a.disc.targets, []string{"r_sec"}) {
		t.Fatalf("mid-body @ global role: out=%q targets=%v", out, a.disc.targets)
	}

	// 侧栏结构化飞书图标渲染、群聊卡片缩进及「群聊后台终端」行与会话行对齐
	a.workspaces[0].Terminals = append(a.workspaces[0].Terminals, terminalInfo{
		ID: "t_gc_align", WorkspaceID: a.workspaces[0].ID, Agent: "codex", Title: "Codex 审查", Running: true, AgentState: state("idle"),
		DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Codex 审查",
	})
	a.indexWorkspaces()
	a.selected = a.workspaces[0].ID
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
	}, 320, 900)
	settle(tt)
	larkRect, ok := tt.Find("飞书")
	if !ok {
		t.Fatal("structured Feishu icon missing on group chat sidebar row")
	}
	if larkRect.W != smallIcon() || larkRect.H != smallIcon() {
		t.Fatalf("Feishu badge should render as smallIcon square: got %gx%g, want %gx%g", larkRect.W, larkRect.H, smallIcon(), smallIcon())
	}
	headRect, ok := tt.Find("机器人")
	if !ok {
		t.Fatal("bots header missing")
	}
	cardRect, ok := tt.Find(a.disc.list[0].Title)
	if !ok {
		t.Fatal("feishu chat card missing")
	}
	if got, want := cardRect.X, headRect.X; got != want {
		t.Fatalf("orphan lark row X = %g, want %g (aligned with header)", got, want)
	}
	if got, want := cardRect.X+cardRect.W, headRect.X+headRect.W; got != want {
		t.Fatalf("orphan lark row right edge = %g, want %g", got, want)
	}
	if tt.HasText("机器人后台终端 (1)") {
		t.Fatal("workspace sidebar should not render redundant bot background workers row")
	}
}

// TestDiscWorkersCollapsedStatusBadge 验证项目侧栏汇总计数与状态仅统计常规终端，不被后台讨论 worker 污染；
// 同时验证机器人会话右侧复用侧边栏可自由切换「会话 / 文件」页签，点击文件可原地挂入会话 Tab 栏。
func TestDiscWorkersCollapsedStatusBadge(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.projects = a.projects[:1]
	a.workspaces = []workspace{{
		ID: "w1", ProjectID: a.projects[0].ID, Name: "main", Label: a.projects[0].Name + "/main", Kind: "main", Path: "/Users/x/Apps",
		Terminals: []terminalInfo{
			{ID: "t_reg", WorkspaceID: "w1", Agent: "claude", Title: "常规会话", Running: true, AgentState: state("idle")},
			{ID: "t_gc_u", WorkspaceID: "w1", Agent: "codex", Title: "Codex 审查", Running: true, Unread: true, AgentState: state("waiting"), DiscussionID: "fp/d_1"},
		},
	}}
	a.indexWorkspaces()
	running, status := a.terminalSummary(a.workspaces[0].Terminals)
	if running != 1 || status != "" {
		t.Fatalf("terminalSummary should ignore unpinned discussion workers: running=%d status=%q", running, status)
	}

	// 验证会话页复用右侧侧边栏：默认「会话」页签，切到「文件」页签展示文件/改动分段，打开文件后留在当前会话 Tab 栏
	previewDiscussion(a)
	a.disc.d.info.BotID = "bot_dev"
	a.disc.d.info.WorkspaceID = "w1"
	a.disc.list[0].BotID = "bot_dev"
	a.disc.list[0].WorkspaceID = "w1"
	a.disc.panel = true
	a.disc.rightTab = discRightInfo
	a.openDiscTab("fp/d_1")
	tt := newPreviewTesterSize(a, true, 1280, 760)
	settle(tt)
	if !tt.HasText("搜索这个会话") {
		t.Fatal("expected chat info tab content by default in right sidebar")
	}
	a.disc.rightTab = discRightFiles
	settle(tt)
	if !tt.HasText("改动") {
		t.Fatal("expected shared files/changes panel when switching right sidebar to Files tab")
	}
	w1 := a.workspace("w1")
	a.openDoc(w1, "/Users/x/Apps/README.md", 0, [2]int{}, false)
	st := a.discTabsFor("fp/d_1")
	if a.activeDiscKey() != "fp/d_1" || len(st.tabs) != 1 || st.active != st.tabs[0].key {
		t.Fatalf("opening file from bot chat should attach file tab in-place: selected=%q active=%q tabs=%+v", a.selected, st.active, st.tabs)
	}
}

// TestGroupChatSplitDualDraftIsolation 验证左右分屏并排打开两个不同群聊（disc:A | disc:B）时：
// 1. 焦点在 B 时，A 的每帧渲染不会清空 B 选中的接收者芯片、答题态或镜像 B 的输入草稿；
// 2. 切回 A 时保留 A 原有的滚动偏移，不会跳回顶部。
func TestGroupChatSplitDualDraftIsolation(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	dA := a.disc.d
	dA.info.Title = "群聊 A"
	a.disc.list[0].Title = "群聊 A"
	sumB := discSummary{
		Key: "fp/d_2", Title: "群聊 B", Status: "active", ProjectID: dA.info.ProjectID, WorkspaceID: dA.info.WorkspaceID,
		Members: 1, MsgSeq: 2, CreatedAt: time.Now(),
	}
	a.disc.list = append(a.disc.list, sumB)
	dB := &discDetail{
		key:  "fp/d_2",
		info: sumB,
		members: []discMember{
			{ID: "mb_b1", Name: "ReviewerB", Agent: "codex"},
		},
		msgs: []discMessage{
			{ID: "mb1", Seq: 1, Kind: "user", Body: "群聊 B 消息", CreatedAt: time.Now()},
		},
		execs:  map[string]discExec{},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	if a.disc.details == nil {
		a.disc.details = map[string]*discDetail{}
	}
	a.disc.details["fp/d_1"] = dA
	a.disc.details["fp/d_2"] = dB

	// 在 A 中设置草稿与滚动位置
	a.openDiscTab("fp/d_1")
	a.disc.text = "A 的草稿"
	a.disc.targets = []string{dA.members[0].ID}
	dA.scrollState().ScrollTo(0, 120)
	dA.follow = false

	// 切到 B 并设置 B 自己的接收者与草稿
	a.openDiscTab("fp/d_2")
	a.disc.text = "B 的草稿"
	a.disc.targets = []string{"mb_b1"}

	// 同屏渲染左格 A（非焦点）与右格 B（焦点）
	tt := newTester(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Key("pane-a").Style(style.Grow(1), style.Basis(0), style.Height(style.Fill)).Children(func() { a.discDetailView(dA, true) })
			ui.Column().Key("pane-b").Style(style.Grow(1), style.Basis(0), style.Height(style.Fill)).Children(func() { a.discDetailView(dB, true) })
		})
	}, 1200, 700)
	for range 3 {
		tt.Frame()
	}
	// B 的接收者与草稿绝不能被非焦点格 A 洗掉
	if a.disc.sel != "fp/d_2" || a.disc.text != "B 的草稿" || !slices.Equal(a.disc.targets, []string{"mb_b1"}) {
		t.Fatalf("focused group chat B draft corrupted by inactive pane A: sel=%q text=%q targets=%v", a.disc.sel, a.disc.text, a.disc.targets)
	}
	// 切回 A 时保留 A 的草稿与滚动偏移（不跳顶）
	a.selectDiscussion("fp/d_1")
	if a.disc.text != "A 的草稿" || dA.scrollState().Y() != 120 || dA.follow {
		t.Fatalf("switching back to A lost draft or scroll position: text=%q scrollY=%v follow=%v", a.disc.text, dA.scrollState().Y(), dA.follow)
	}
}

// TestPreviewGroupChatInWorkspace 输出阶段二工作区群聊 Tab + 折叠后台终端 + 左右分屏离屏预览图。
func TestPreviewGroupChatInWorkspace(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("preview directory required")
	}
	for _, dark := range []bool{true, false} {
		suffix := map[bool]string{true: "dark", false: "light"}[dark]

		// 场景 1：工作区侧栏置顶「草稿 + 群聊」，右侧主区为独立单顶栏群聊视图（默认展开右侧详情栏，顶栏无 ×）
		a := previewApp(t)
		offlineClient(t, a)
		previewDiscussion(a)
		a.disc.list[0].Lark = true
		a.disc.list[1].Lark = true
		a.disc.list[1].Shared = true
		a.chatDir = "/Users/x/Chat"
		for i := range a.workspaces {
			if a.workspaces[i].Path == a.chatDir {
				a.workspaces[i].Terminals = []terminalInfo{
					{ID: "t_draft_1", WorkspaceID: a.workspaces[i].ID, Agent: "antigravity", Title: "X Post Summary", Running: true, AgentState: state("idle")},
				}
			}
			if a.workspaces[i].ID == "w1" {
				a.workspaces[i].Terminals = append(a.workspaces[i].Terminals, terminalInfo{
					ID: "t_gc_w1", WorkspaceID: "w1", Agent: "codex", Title: "Codex 审查", Running: true, Unread: true, AgentState: state("idle"),
					DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Codex 审查",
				})
			}
			if a.workspaces[i].ID == "w5" {
				a.workspaces[i].Terminals = append(a.workspaces[i].Terminals, terminalInfo{
					ID: "t_gc_w5", WorkspaceID: "w5", Agent: "codex", Title: "Codex 审查", Running: true, AgentState: state("working"),
					DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Codex 审查",
				})
			}
		}
		a.indexWorkspaces()
		a.openDiscTab("fp/d_1")
		a.disc.panel = true
		savePNG(t, newPreviewTester(a, dark), "groupchat-workspace-"+suffix+".png")

		// 场景 2：从群聊点「打开终端」切到后台 worker 终端（顶部保留一键返回群聊的托管条）
		b := previewApp(t)
		offlineClient(t, b)
		previewDiscussion(b)
		b.chatDir = "/Users/x/Chat"
		for i := range b.workspaces {
			if b.workspaces[i].ID == "w5" {
				b.workspaces[i].Terminals = append(b.workspaces[i].Terminals, terminalInfo{
					ID: "t_gc_w5", WorkspaceID: "w5", Agent: "codex", Title: "Codex 审查", Running: true, AgentState: state("waiting"),
					DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Codex 审查",
				})
			}
		}
		b.indexWorkspaces()
		b.openDiscTab("fp/d_1")
		b.openDiscWorkerTerminal("w5", "t_gc_w5")
		b.panes[0] = &termView{id: "t_gc_w5", term: previewShell(t)}
		savePNG(t, newPreviewTester(b, dark), "groupchat-worker-"+suffix+".png")

		// 场景 3：群聊 Tab 打开右侧详情栏，滚动展示单选/执行卡与成员列表
		p := previewApp(t)
		offlineClient(t, p)
		previewDiscussion(p)
		p.chatDir = "/Users/x/Chat"
		p.indexWorkspaces()
		p.openDiscTab("fp/d_1")
		p.disc.quote = ""
		p.disc.panel = true
		p.disc.reveal = "m5"
		tp := newPreviewTester(p, dark)
		for range 3 {
			tp.Frame()
		}
		savePNG(t, tp, "groupchat-panel-choices-"+suffix+".png")

		// 场景 4：多 @ 并行执行卡 + 实时进度行 + 展开过程时间线
		mp := previewApp(t)
		offlineClient(t, mp)
		previewDiscussion(mp)
		mp.chatDir = "/Users/x/Chat"
		mp.indexWorkspaces()
		mp.openDiscTab("fp/d_1")
		mp.disc.quote = ""
		mp.disc.panel = true
		mp.disc.targets = []string{"mb1", "mb2"}
		now := time.Now()
		s1, e1 := now.Add(-42*time.Second), now.Add(-14*time.Second)
		s2 := now.Add(-18 * time.Second)
		mp.disc.d.msgs = append(mp.disc.d.msgs, discMessage{
			ID: "m12", Seq: 12, Kind: "user", Target: "mb1", TargetName: "Claude 方案", Execution: "x12a",
			Targets: []discTargetRef{
				{ID: "mb1", Name: "Claude 方案", Execution: "x12a"},
				{ID: "mb2", Name: "Codex 审查", Execution: "x12b"},
			},
			Body: "两位分别从交互和安全性评估一下登录态刷新方案。", CreatedAt: now.Add(-45 * time.Second),
		})
		mp.disc.d.execs["x12a"] = discExec{ID: "x12a", Member: "mb1", Message: "m12", State: "done", Agent: "claude", WorkspaceLabel: "Skill/main", TaskID: "k9", Worker: "t9", Terminal: true, StartedAt: &s1, EndedAt: &e1, TraceCount: 4}
		mp.disc.d.execs["x12b"] = discExec{ID: "x12b", Member: "mb2", Message: "m12", State: "running", Agent: "codex", WorkspaceLabel: "Skill/feat-login", TaskID: "k2", Worker: "t5", Terminal: true, StartedAt: &s2}
		mp.disc.d.progress = map[string]discProgress{
			"x12b": {Tool: "shell", ToolInput: "go test ./internal/store ./internal/daemon", Subagents: 1},
		}
		mp.disc.traceOpen = map[string]bool{"x12a": true}
		mp.disc.traceAt = map[string]time.Time{"x12a": now}
		mp.disc.traceData = map[string]discExecTrace{
			"x12a": {
				ExecID: "x12a", EventCount: 4, Finalized: true,
				Summary: discExecTraceSummary{Tools: 2, Commands: 1, Web: 1, Events: []discExecTraceEvent{
					{Kind: "tool", Name: "Read", Detail: "internal/app/login.go", Count: 2},
					{Kind: "cli", Name: "shell", Detail: "go test ./internal/app -run TestLogin"},
					{Kind: "search", Name: "search", Detail: "macOS Keychain kSecAttrAccessible"},
				}},
			},
		}
		mp.disc.reveal = "m12"
		tmp := newPreviewTester(mp, dark)
		for range 3 {
			tmp.Frame()
		}
		savePNG(t, tmp, "groupchat-panel-progress-"+suffix+".png")
	}
}

// TestGroupChatPollHostSwitchVanishedAndMemberMenu 覆盖代码审查发现的回归路径：
// 1. 窗口轮询刷新工作区快照不得把当前群聊切回第一个工作区；
// 2. 切换主机不把 disc:<key> 写入 ui.json；
// 3. 完整讨论列表确认房间消失时关闭对应页、清理缓存与订阅，而归档房间保持可读；
// 4. 远端 worker 托管条不展示回跳本机按钮；
// 5. 窄窗口详情栏关闭按钮持久化 DiscPanelHidden；
// 6. 详情栏成员「更多」菜单在指针移入弹出项后保持打开可点。
func TestGroupChatPollHostSwitchVanishedAndMemberMenu(t *testing.T) {
	home := newTestHome(t)
	a := previewApp(t)
	offlineClient(t, a)
	a.home = home
	previewDiscussion(a)
	a.selected = "w5"
	a.state.Selected = "w5"
	a.state.LastWorkspace = "w5"
	a.openDiscTab("fp/d_1")

	// 1. 模拟一次正常轮询刷新：selected 必须保持在 disc:fp/d_1
	a.apply(slices.Clone(a.projects), slices.Clone(a.workspaces))
	if a.selected != discTabKey("fp/d_1") {
		t.Fatalf("apply poll kicked group chat back to %q, want %q", a.selected, discTabKey("fp/d_1"))
	}

	// 2. 切换主机不得把 disc: 写入磁盘 ui.json
	v := newHostViews(a)
	remote := previewApp(t)
	offlineClient(t, remote)
	v.add("h_remote", remote)
	v.show("h_remote")
	uiPath := filepath.Join(home, "ui.json")
	var raw []byte
	var err error
	for range 40 {
		raw, err = os.ReadFile(uiPath)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("read ui.json: %v", err)
	}
	if strings.Contains(string(raw), `"disc:`) {
		t.Fatalf("host switch persisted disc route to ui.json: %s", raw)
	}
	v.show(localHostID)

	// 3. 归档房间留在列表中时可继续阅读；完整列表确认房间消失时退出独立页并清缓存与订阅
	archivedList := slices.Clone(a.disc.list)
	archivedList[0].Status = "archived"
	a.applyDiscussions(&discPoll{list: &discList{Seq: 10, Items: archivedList}})
	if a.selected != discTabKey("fp/d_1") {
		t.Fatalf("archiving active room unexpectedly closed group chat: selected=%q", a.selected)
	}
	a.applyDiscussions(&discPoll{list: &discList{Seq: 11, Items: []discSummary{}}})
	if a.selected != "w5" {
		t.Fatalf("vanished room should return to lastWS w5, got %q", a.selected)
	}
	if key, _ := a.wantedDisc(); key != "" {
		t.Fatalf("vanished room kept wantedDisc=%q", key)
	}
	if a.disc.details["fp/d_1"] != nil {
		t.Fatal("vanished room kept stale cached detail")
	}

	// 4. 远端视图上的 worker 托管条不显示「打开群聊」按钮
	remoteTerm := terminalInfo{ID: "t_rem_worker", DiscussionID: "peer/fp", DiscussionTitle: "远端群", MemberName: "Codex"}
	rt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { remote.discTerminalBar(nil, remoteTerm) })
	}, 720, 120)
	settle(rt)
	if rt.HasText("打开群聊") {
		t.Fatal("remote discTerminalBar should not show local jump button")
	}

	// 5. 窄窗口详情栏内点关闭会持久化 DiscPanelHidden=true
	a2 := previewApp(t)
	offlineClient(t, a2)
	a2.home = t.TempDir()
	previewDiscussion(a2)
	a2.openDiscTab("fp/d_1")
	a2.disc.panel = true
	a2.state.DiscPanelHidden = false
	nt := newTester(func() {
		a2.build()
	}, 900, 560)
	settle(nt)
	if err := nt.Click("关闭"); err != nil {
		t.Fatalf("click compact panel close failed: %v", err)
	}
	settle(nt)
	if a2.disc.panel || !a2.state.DiscPanelHidden {
		t.Fatalf("compact close did not persist: panel=%v hidden=%v", a2.disc.panel, a2.state.DiscPanelHidden)
	}
	for range 40 {
		if _, err := os.Stat(filepath.Join(a2.home, "ui.json")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestGroupChatCollapsedCountMatchesDraftStyle 验证收起的「群聊」行尾数量使用与「草稿」一致的纯文本样式并像素对齐。
func TestGroupChatCollapsedCountMatchesDraftStyle(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	// 仅保留草稿项目与三个无等待问题的未读活跃群聊：草稿行显示「2」，群聊行显示「3」（同为一位等宽数字 tnum）
	var chatWS workspace
	for _, w := range a.workspaces {
		if w.Path == a.chatDir {
			chatWS = w
			break
		}
	}
	chatWS.Terminals = []terminalInfo{
		{ID: "t_c1", WorkspaceID: chatWS.ID, Agent: "claude", Title: "草稿一", Running: true, AgentState: state("idle")},
		{ID: "t_c2", WorkspaceID: chatWS.ID, Agent: "codex", Title: "草稿二", Running: true, AgentState: state("idle")},
	}
	a.projects = []project{{ID: chatWS.ProjectID, Name: chatWS.Project, Path: chatWS.Path}}
	a.workspaces = []workspace{chatWS}
	a.selected = chatWS.ID
	a.indexWorkspaces()
	a.setSectionOpen(chatWS.ProjectID, false)
	a.setGroupChatsOpen(false)
	lastMsg := &discMessage{Kind: "assistant", Body: "已完成"}
	a.disc.list = []discSummary{
		{Key: "fp/u1", Title: "机器人一", Status: "active", BotID: "r1", MsgSeq: 3, Members: 1, Last: lastMsg},
		{Key: "fp/u2", Title: "飞书会话二", Status: "active", Lark: true, MsgSeq: 5, Members: 1, Last: lastMsg},
		{Key: "fp/u3", Title: "飞书会话三", Status: "active", Lark: true, MsgSeq: 2, Members: 1, Last: lastMsg},
		{Key: "fp/old", Title: "旧多人群聊（不计入）", Status: "active", MsgSeq: 9, Members: 3, Last: lastMsg},
	}
	a.state.DiscRead = map[string]int64{}

	tt := newPreviewTesterSize(a, true, 320, 260)
	settle(tt)

	if _, ok := tt.Find("草稿"); !ok {
		t.Fatal("draft row missing in workspace sidebar")
	}
	if _, ok := tt.Find("机器人"); !ok {
		t.Fatal("bots row missing in workspace sidebar")
	}
	draftCount, ok := tt.Find("2")
	if !ok {
		t.Fatal("draft running count '2' missing")
	}
	gcCount, ok := tt.Find("3")
	if !ok {
		t.Fatal("group chat unread count '3' missing")
	}
	near := func(a, b float32) bool { return a-b <= 0.01 && b-a <= 0.01 }
	if !near(draftCount.X, gcCount.X) || !near(draftCount.W, gcCount.W) || !near(draftCount.H, gcCount.H) {
		t.Fatalf("group chat count rect %v does not match draft count rect %v", gcCount, draftCount)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "groupchat-collapsed-count-dark.png")
	}
}

func TestBotParallelChatTreeAndWorkspaceHeader(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	a.indexWorkspaces()
	a.roles.loaded = true
	a.roles.list = []store.Bot{{
		ID:                 "bot_dev",
		Name:               "研发搭档",
		Description:        "处理多项目开发任务",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: "w1",
	}}
	a.setGroupChatsOpen(true)
	now := time.Now()
	a.disc.list = []discSummary{
		{
			Key: "fp/chat_a", Title: "修复登录鉴权", Status: "active", BotID: "bot_dev",
			ProjectID: "p1", ProjectName: a.projects[0].Name, WorkspaceID: "w1",
			CreatedAt: now.Add(-time.Hour), Changed: 20, MsgSeq: 2, Members: 1,
			Last: &discMessage{Kind: "reply", AuthorName: "研发搭档", Body: "已定位鉴权中间件"},
		},
		{
			Key: "fp/chat_b", Title: "优化打包脚本", Status: "active", BotID: "bot_dev",
			ProjectID: "p2", ProjectName: a.projects[1].Name, WorkspaceID: "w5",
			CreatedAt: now.Add(-30 * time.Minute), Changed: 10, MsgSeq: 1, Members: 1, WorkspacePinned: true,
			Last: &discMessage{Kind: "user", Body: "检查一下 release 构建速度"},
		},
		{
			Key: "fp/chat_main", Title: "研发搭档", Status: "active", BotID: "bot_dev",
			ProjectID: "p1", ProjectName: a.projects[0].Name, WorkspaceID: "w1",
			CreatedAt: now.Add(-2 * time.Hour), Changed: 5, MsgSeq: 1, Members: 1,
			Last: &discMessage{Kind: "reply", AuthorName: "研发搭档", Body: "主聊天就绪"},
		},
	}
	a.disc.d = &discDetail{
		key:  "fp/chat_a",
		info: a.disc.list[0],
		members: []discMember{{
			ID: "mb_dev", Discussion: "fp/chat_a", Name: "研发搭档", Agent: "claude",
			BotID: "bot_dev", WorkspaceID: "w1", WorkspaceLabel: a.wsLabel("w1"), Permission: store.BotPermAsk,
		}},
		msgs: []discMessage{{
			ID: "dm_1", Discussion: "fp/chat_a", Seq: 1, Kind: "user",
			Body: "看一下登录鉴权逻辑", Target: "mb_dev", TargetName: "研发搭档", CreatedAt: now,
		}},
		execs: map[string]discExec{
			"x_live": {
				ID: "x_live", Discussion: "fp/chat_a", Member: "mb_dev", Message: "dm_1",
				State: "running", Agent: "claude", Worker: "t_live", WorkspaceID: "w1",
				WorkspaceLabel: a.wsLabel("w1"), CreatedAt: now, StartedAt: &now,
			},
		},
		progress: map[string]discProgress{
			"x_live": {
				Phase: "Thinking…",
				Draft: "正在流式输出：登录鉴权在 middleware.go 处理。",
			},
		},
	}
	a.disc.details = map[string]*discDetail{"fp/chat_a": a.disc.d}
	a.openDiscTab("fp/chat_a")

	tt := newPreviewTesterSize(a, true, 1280, 760)
	settle(tt)

	// 1. 侧栏应同时展示机器人分组头与两条并行会话标题
	if !tt.HasText("研发搭档") {
		t.Fatal("expected bot header '研发搭档' in sidebar")
	}
	if !tt.HasText("修复登录鉴权") {
		t.Fatal("expected parallel chat #1 '修复登录鉴权' in sidebar tree")
	}
	if !tt.HasText("优化打包脚本") {
		t.Fatal("expected parallel chat #2 '优化打包脚本' in sidebar tree")
	}
	// 2. 顶栏保持清爽（新建并行会话与切换工作项目收进「更多」菜单与侧栏 + 号），进行中的执行卡实时展示流式草稿
	if r, ok := tt.Find("新建并行会话"); ok && r.X > 320 {
		t.Fatalf("expected '新建并行会话' button folded out of top tab bar, found at %+v", r)
	}
	if _, ok := tt.Find("切换工作项目"); ok {
		t.Fatal("expected workspace switcher dropdown folded out of top tab bar")
	}
	if !tt.HasText("正在流式输出：登录鉴权在 middleware.go 处理。") {
		t.Fatal("expected live streaming draft inside active execution card")
	}
	// 3. 折叠该机器人节点后，两条并行子会话应隐藏
	*a.botTreeOpenPtr("bot_dev") = false
	a.markDirty()
	settle(tt)
	if tt.HasText("优化打包脚本") {
		t.Fatal("expected parallel chat #2 to be hidden when bot tree is collapsed")
	}
}

// TestBotSidebarFlatListAndHoverMenu 验证侧栏所有机器人平铺展示与悬停菜单核心行为：
// 1. 所有机器人直接按顺序平铺，不折叠进「其他 N 个机器人」抽屉，也不渲染「正在活跃」小标题或静态权限色块；
// 2. 悬停机器人分组头显露「新建并行会话」与「更多」按钮且与「机器人」头部的「+ / 收起箭头」像素对齐，移入菜单项不闪退；
// 3. 点击任意已有会话的机器人可直接展开子树并打开对应会话。
func TestBotSidebarFlatListAndHoverMenu(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	a.indexWorkspaces()
	a.roles.loaded = true
	now := time.Now()
	a.roles.list = []store.Bot{
		{ID: "b_keke", Name: "Keke", Agent: "claude", Permission: store.BotPermSkip, Color: 0, DefaultWorkspaceID: "w1"},
		{ID: "b_box", Name: "AI 万宝箱", Agent: "claude", Permission: store.BotPermSkip, Color: 1},
		{ID: "b_iter", Name: "Posse 迭代", Agent: "claude", Permission: store.BotPermSkip, Color: 2, DefaultWorkspaceID: "w1"},
		{ID: "b_arch", Name: "架构师", Agent: "codex", Permission: store.BotPermReadOnly, Color: 3},
		{ID: "b_fe", Name: "前端", Agent: "claude", Permission: store.BotPermAsk, Color: 4},
		{ID: "b_be", Name: "后端", Agent: "codex", Permission: store.BotPermAsk, Color: 5},
		{ID: "b_hg", Name: "荷光者", Agent: "claude", Permission: store.BotPermReadOnly, Color: 6, DefaultWorkspaceID: "w1"},
	}
	a.state.DiscRead = map[string]int64{
		"fp/c_keke": 1,
		"fp/c_arch": 1,
		"fp/c_hg":   1,
	}
	a.disc.list = []discSummary{
		{Key: "fp/c_keke", Title: "日常协助", Status: "active", BotID: "b_keke", MsgSeq: 1, Members: 1, CreatedAt: now.Add(-2 * time.Hour),
			Last: &discMessage{Kind: "reply", AuthorName: "Keke", Body: "已整理完 PR 描述", CreatedAt: now.Add(-2 * time.Hour)}},
		{Key: "fp/c_box", Title: "整理调研笔记", Status: "active", BotID: "b_box", MsgSeq: 3, Members: 1, CreatedAt: now.Add(-15 * time.Minute),
			Last: &discMessage{Kind: "reply", AuthorName: "AI 万宝箱", Body: "已提炼核心结论", CreatedAt: now.Add(-15 * time.Minute)}},
		{Key: "fp/c_iter", Title: "侧边栏重构", Status: "active", BotID: "b_iter", Active: 1, MsgSeq: 2, Members: 1, WorkspaceID: "w1", ProjectID: "p1", ProjectName: a.projects[0].Name, CreatedAt: now.Add(-5 * time.Minute),
			Last: &discMessage{Kind: "reply", AuthorName: "Posse 迭代", Body: "正在检查布局", CreatedAt: now.Add(-5 * time.Minute)}},
		{Key: "fp/c_arch_main", Title: "架构师", Status: "active", BotID: "b_arch", MsgSeq: 1, Members: 1, CreatedAt: now.Add(-25 * time.Hour),
			Last: &discMessage{Kind: "reply", AuthorName: "架构师", Body: "主聊天", CreatedAt: now.Add(-25 * time.Hour)}},
		{Key: "fp/c_arch", Title: "架构评审", Status: "active", BotID: "b_arch", MsgSeq: 1, Members: 1, CreatedAt: now.Add(-24 * time.Hour),
			Last: &discMessage{Kind: "reply", AuthorName: "架构师", Body: "建议单向数据流", CreatedAt: now.Add(-24 * time.Hour)}},
		{Key: "fp/c_hg", Title: "检查一下什么原因", Status: "active", BotID: "b_hg", MsgSeq: 1, Members: 1, WorkspaceID: "w1", ProjectID: "p1", ProjectName: a.projects[0].Name, CreatedAt: now.Add(-36 * time.Minute),
			Last: &discMessage{Kind: "user", Body: "这是什么触发的冷启动？", CreatedAt: now.Add(-36 * time.Minute)}},
	}
	a.disc.details = map[string]*discDetail{
		"fp/c_hg":   {key: "fp/c_hg", info: a.disc.list[5], md: map[string][]mdBlock{}},
		"fp/c_arch": {key: "fp/c_arch", info: a.disc.list[4], md: map[string][]mdBlock{}},
	}
	a.setGroupChatsOpen(true)
	a.openDiscTab("fp/c_hg")

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 300, 760)
	settle(tt)

	// 1. 全部 7 个机器人直接平铺展示，不再出现「其他 N 个机器人」抽屉或冗余微标题
	if tt.HasText("正在活跃") || tt.HasText("其他") {
		t.Fatalf("unexpected partition header or standby drawer in sidebar, texts=%v", tt.Texts())
	}
	for _, name := range []string{"Keke", "AI 万宝箱", "Posse 迭代", "架构师", "前端", "后端", "荷光者"} {
		if !tt.HasText(name) {
			t.Fatalf("expected bot %q directly visible in sidebar, texts=%v", name, tt.Texts())
		}
	}
	// 静止态不应再铺满彩色权限徽章文字
	if tt.HasText("只读") || tt.HasText("需审批") || tt.HasText("自动") {
		t.Fatalf("sidebar should not clutter rows with static permission badges, texts=%v", tt.Texts())
	}

	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "bot-sidebar-flat-light.png")
	}

	// 2. 悬停机器人分组头，显露「新建并行会话」与「更多」按钮，且点击更多后移入菜单项不消失
	iterRect, ok := tt.Find("Posse 迭代")
	if !ok {
		t.Fatal("bot row 'Posse 迭代' missing")
	}
	tt.MoveTo(iterRect.Center())
	settle(tt)
	plusRect, ok := tt.Find("新建并行会话")
	if !ok {
		t.Fatal("expected hover '+' new parallel chat button")
	}
	moreRect, ok := tt.Find("更多")
	if !ok {
		t.Fatal("expected hover '···' more button")
	}
	// 机器人行悬停的「+ / ···」应与「机器人」分组头的「+ / 收起箭头」垂直像素对齐
	if headerPlus, ok := tt.Find("新建机器人"); !ok || headerPlus.X != plusRect.X || headerPlus.W != plusRect.W {
		t.Fatalf("bot hover '+' %v should align with header '+' %v (ok=%v)", plusRect, headerPlus, ok)
	}
	if headerToggle, ok := tt.Find("收起机器人"); !ok || headerToggle.X != moreRect.X || headerToggle.W != moreRect.W {
		t.Fatalf("bot hover '···' %v should align with header chevron %v (ok=%v)", moreRect, headerToggle, ok)
	}
	tt.ClickAt(moreRect.Center())
	settle(tt)
	manageRect, ok := tt.Find("管理机器人…")
	if !ok {
		t.Fatal("bot hover more menu did not open")
	}
	tt.MoveTo(manageRect.Center())
	settle(tt)
	if _, ok := tt.Find("管理机器人…"); !ok {
		t.Fatal("bot hover more menu vanished when moving pointer onto menu item")
	}
	// 点击空白关闭菜单
	tt.ClickAt(ui.Point{X: 4, Y: 4})
	settle(tt)

	// 3. 点击「架构师」展开其并行会话树并点击会话打开
	if err := tt.Click("架构师"); err != nil {
		t.Fatalf("click bot '架构师' failed: %v", err)
	}
	settle(tt)
	if !tt.HasText("架构评审") {
		t.Fatalf("expected expanded chat '架构评审' under '架构师', texts=%v", tt.Texts())
	}
	if err := tt.Click("架构评审"); err != nil {
		t.Fatalf("click chat '架构评审' failed: %v", err)
	}
	settle(tt)
	if a.activeDiscKey() != "fp/c_arch" {
		t.Fatalf("clicking bot chat should open it, got activeDiscKey=%q", a.activeDiscKey())
	}
}

// TestDiscLiveWorkerAutoTabAndSwitchBack 验证方案 2 顶栏终端标签行为：
// TestDiscLiveWorkerAutoTabAndSwitchBack 验证机器人会话顶栏改为「切换到原始终端」按钮（不再默认挂双 Tab）：
// 1. 会话存在存活的后台 worker 时，顶栏不挂额外终端 Tab，右侧展示「切换到原始终端」按钮且无裸挂「/new 换新」；
// 2. 点击顶栏「切换到原始终端」切入终端后按钮切为「返回对话」，再点一键切回对话；
// 3. 切换会话与 worker 退出时自动隐藏切换按钮并释放关联视图避免泄漏。
func TestDiscLiveWorkerAutoTabAndSwitchBack(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "b_arch", Name: "Architect", Agent: "antigravity", Permission: store.BotPermReadOnly}}
	a.disc.list[0].BotID = "b_arch"
	a.disc.list[0].WorkspaceID = "w1"
	a.disc.d.info = a.disc.list[0]
	a.disc.d.members = []discMember{{
		ID: "mb_arch", Discussion: "fp/d_1", Name: "Architect", Agent: "antigravity",
		BotID: "b_arch", Worker: "t_live_arch", WorkspaceID: "w1",
	}}
	a.disc.d.live = map[string]string{"t_live_arch": "idle"}
	w1 := a.workspace("w1")
	w1.Terminals = append(w1.Terminals, terminalInfo{
		ID: "t_live_arch", WorkspaceID: "w1", Agent: "antigravity", Title: "Architect 终端",
		MemberName: "Architect", DiscussionID: "fp/d_1", Running: true, AgentState: state("idle"),
	})
	a.indexWorkspaces()
	a.disc.panel = false
	a.openDiscTab("fp/d_1")

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.groupChatPage("fp/d_1") })
		})
	}, 960, 720)
	settle(tt)

	// 1. 存活 worker 不再自动挂进 st.tabs，默认停留对话态，顶栏右侧提供「切换到原始终端」按钮
	st := a.discTabsFor("fp/d_1")
	if st.active != "" || len(st.tabs) != 0 {
		t.Fatalf("expected no auto terminal tab in st.tabs, got active=%q tabs=%+v", st.active, st.tabs)
	}
	if _, ok := tt.Find("分屏对照"); ok {
		t.Fatal("split view toggle button should be removed from discussion tab bar")
	}
	if _, ok := tt.Find("/new 换新"); ok {
		t.Fatal("topbar /new text button should be removed")
	}
	switchBtn, ok := tt.Find("切换到原始终端")
	if !ok || switchBtn.Y > 60 {
		t.Fatalf("expected topbar switch-to-terminal button, got ok=%v rect=%+v", ok, switchBtn)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "disc-topbar-plan2.png")
	}

	// 2. 点击「切换到原始终端」切入终端，再点同一位置的「返回对话」切回对话
	if err := tt.Click("切换到原始终端"); err != nil {
		t.Fatalf("click switch-to-terminal failed: %v", err)
	}
	tt.Frame()
	if st.active != discTermTabKey("t_live_arch") {
		t.Fatalf("clicking switch-to-terminal button did not activate terminal, got active=%q", st.active)
	}
	backBtn, ok := tt.Find("返回对话")
	if !ok || backBtn.Y > 60 {
		t.Fatalf("expected topbar back-to-chat button while viewing terminal, got ok=%v rect=%+v", ok, backBtn)
	}
	if err := tt.Click("返回对话"); err != nil {
		t.Fatalf("click back-to-chat failed: %v", err)
	}
	tt.Frame()
	if st.active != "" {
		t.Fatalf("clicking back-to-chat button did not switch back to conversation, got active=%q", st.active)
	}

	// 2.5 飞书会话顶栏也不裸挂「/new 换新」，统一收进「更多」菜单的「重置当前会话」
	a.disc.list[0].BotID = ""
	a.disc.list[0].Lark = true
	a.disc.d.info = a.disc.list[0]
	a.markDirty()
	tt.Frame()
	if _, ok := tt.Find("/new 换新"); ok {
		t.Fatal("lark chat topbar must not render raw /new text button")
	}
	if err := tt.Click("更多"); err != nil {
		t.Fatalf("open more menu failed: %v", err)
	}
	tt.Frame()
	if !tt.HasText("重置当前会话") {
		t.Fatalf("expected '重置当前会话' inside more menu for lark chat, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	a.disc.list[0].BotID = "b_arch"
	a.disc.list[0].Lark = false
	a.disc.d.info = a.disc.list[0]
	a.markDirty()
	tt.Frame()

	// 3. 切换会话时保留各房间的 tabStates，并释放不再激活的内嵌 termViews；
	// 随后 worker 退出时隐藏顶栏切换按钮并释放关联视图避免泄漏。
	a.disc.termViews = map[string]*termView{"t_live_arch": {id: "t_live_arch"}}
	a.selectDiscussion("fp/other")
	if a.disc.tabStates["fp/d_1"] == nil {
		t.Fatal("selectDiscussion dropped cached tabStates")
	}
	if _, leaked := a.disc.termViews["t_live_arch"]; leaked {
		t.Fatal("selectDiscussion leaked inactive termView")
	}
	a.selectDiscussion("fp/d_1")
	a.disc.termViews = map[string]*termView{"t_live_arch": {id: "t_live_arch"}}
	for i := range w1.Terminals {
		if w1.Terminals[i].ID == "t_live_arch" {
			w1.Terminals[i].Running = false
		}
	}
	a.indexWorkspaces()
	a.markDirty()
	settle(tt)
	if _, ok := tt.Find("切换到原始终端"); ok {
		t.Fatal("expected switch-to-terminal button hidden after worker exited")
	}
	a.releaseInactiveDiscTermViews()
	if _, leaked := a.disc.termViews["t_live_arch"]; leaked {
		t.Fatal("expected exited worker termView to be released without leak")
	}
}

func TestBotMainChatDisplayTitle(t *testing.T) {
	m := locales.In("zh-Hans")
	base := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	chats := []discSummary{
		{Key: "fp/new_empty", Title: "Architect", CreatedAt: base.Add(2 * time.Hour)},
		{Key: "fp/named", Title: "你好", CreatedAt: base.Add(time.Hour)},
		{Key: "fp/main", Title: "Architect", CreatedAt: base},
	}
	primaryKey := botPrimaryChatKey(chats, "Architect")
	if primaryKey != "fp/main" {
		t.Fatalf("expected earliest default chat fp/main, got %q", primaryKey)
	}
	if got := botChatDisplayTitle(m, "Architect", chats[2], primaryKey); got != "主聊天" {
		t.Fatalf("primary chat title: got %q, want 主聊天", got)
	}
	if got := botChatDisplayTitle(m, "Architect", chats[1], primaryKey); got != "你好" {
		t.Fatalf("named chat title: got %q, want 你好", got)
	}
	if got := botChatDisplayTitle(m, "Architect", chats[0], primaryKey); got != "新会话" {
		t.Fatalf("secondary untitled chat title: got %q, want 新会话", got)
	}
	ordered := orderBotChatsPrimaryFirst(chats, primaryKey)
	if len(ordered) != 3 || ordered[0].Key != "fp/main" || ordered[1].Key != "fp/new_empty" || ordered[2].Key != "fp/named" {
		t.Fatalf("expected primary chat first while keeping sibling order, got %+v", ordered)
	}
	// 即使历史最早会话曾被改过旧标题，主聊天仍恒定保持主位、显示为「主聊天」并排在第一位
	renamedChats := []discSummary{
		{Key: "fp/new_empty", Title: "Architect", CreatedAt: base.Add(time.Hour)},
		{Key: "fp/old_named", Title: "旧任务", CreatedAt: base},
	}
	pk := botPrimaryChatKey(renamedChats, "Architect")
	if pk != "fp/old_named" {
		t.Fatalf("expected earliest chat fp/old_named to remain primary, got %q", pk)
	}
	if got := botChatDisplayTitle(m, "Architect", renamedChats[1], pk); got != "主聊天" {
		t.Fatalf("primary chat with legacy title: got %q, want 主聊天", got)
	}
	if got := botChatDisplayTitle(m, "Architect", renamedChats[0], pk); got != "新会话" {
		t.Fatalf("untitled secondary chat: got %q, want 新会话", got)
	}
	orderedLegacy := orderBotChatsPrimaryFirst(renamedChats, pk)
	if len(orderedLegacy) != 2 || orderedLegacy[0].Key != "fp/old_named" {
		t.Fatalf("expected legacy primary chat first, got %+v", orderedLegacy)
	}
}

// TestBotPrimaryChatHidesRenameMenu 验证机器人主聊天在顶栏「···」菜单与侧栏右键菜单均不显示「重命名…」，
// 仅并行会话显示「重命名…」，且主聊天在侧栏子树中始终位于第一位。
func TestBotPrimaryChatHidesRenameMenu(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	role := store.Bot{ID: "bot_hunter", Name: "猎荒者", Agent: "claude"}
	a.roles.list = []store.Bot{role}
	a.roles.loaded = true
	a.disc.self = "host1"

	primary := discSummary{
		Key:       "host1/main",
		Title:     "猎荒者",
		BotID:     role.ID,
		Status:    "active",
		CreatedAt: base,
		Changed:   10,
	}
	parallel := discSummary{
		Key:       "host1/par",
		Title:     "排查接口超时",
		BotID:     role.ID,
		Status:    "active",
		CreatedAt: base.Add(time.Hour),
		Changed:   99, // 更晚活跃，但侧栏排序仍须把主聊天置顶在第一位
	}
	a.disc.list = []discSummary{parallel, primary}

	if !a.isBotPrimaryChat(role.ID, primary.Key) {
		t.Fatal("expected primary chat to be detected by isBotPrimaryChat")
	}
	if a.isBotPrimaryChat(role.ID, parallel.Key) {
		t.Fatal("expected parallel chat not to be detected as primary")
	}

	chats := a.matchRoleDirectSummaries(role)
	ordered := orderBotChatsPrimaryFirst(chats, botPrimaryChatKey(chats, role.Name))
	if len(ordered) != 2 || ordered[0].Key != primary.Key || ordered[1].Key != parallel.Key {
		t.Fatalf("expected primary chat first despite newer sibling, got %+v", ordered)
	}

	// 验证顶栏「···」菜单：主聊天隐藏「重命名…」，并行会话保留「重命名…」
	checkHeaderMenu := func(key, title string, wantRename bool) {
		t.Helper()
		a.disc.d = &discDetail{
			key: key,
			info: discSummary{
				Key:    key,
				Host:   "host1",
				Title:  title,
				BotID:  role.ID,
				Status: "active",
			},
		}
		tt := newTester(func() {
			a.discHeaderActions(a.disc.d, nil)
		}, 480, 320)
		tt.Frame()
		click(t, tt, "更多")
		got := tt.HasText("重命名…")
		if got != wantRename {
			t.Fatalf("header menu for %s: HasText(重命名…) = %v, want %v", key, got, wantRename)
		}
	}
	checkHeaderMenu(primary.Key, primary.Title, false)
	checkHeaderMenu(parallel.Key, parallel.Title, true)

	// 验证侧栏子行右键菜单：主聊天隐藏「重命名…」，并行会话保留「重命名…」
	m := locales.In("zh-Hans")
	tt := newTester(func() {
		ui.Column().Style(style.Width(260)).Children(func() {
			for _, s := range ordered {
				a.botChatSubRow(m, role, s, false, primary.Key)
			}
		})
	}, 400, 320)
	tt.Frame()
	if err := tt.RightClick("主聊天"); err != nil {
		t.Fatalf("right click 主聊天: %v", err)
	}
	tt.Frame()
	if tt.HasText("重命名…") {
		t.Fatal("primary bot chat sidebar context menu should not show 重命名…")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if err := tt.RightClick("排查接口超时"); err != nil {
		t.Fatalf("right click parallel chat: %v", err)
	}
	tt.Frame()
	if !tt.HasText("重命名…") {
		t.Fatal("parallel bot chat sidebar context menu should show 重命名…")
	}
}

// TestDirectBotChatHeaderEmptyStateAndReadOnlyInspectorProject 验证 1:1 机器人直聊：
// 1) 顶栏不再显示冗余的「1 个成员」；
// 2) 空会话不再显示误导性的「普通消息不会唤醒任何人；@ 成员把请求交给它。」；
// 3) 右侧详情栏的「项目」为纯展示，不再弹出重复的工作区下拉菜单。
func TestDirectBotChatHeaderEmptyStateAndReadOnlyInspectorProject(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	role := store.Bot{
		ID:                 "bot_mark",
		Name:               "猎荒者 · 马克",
		Agent:              "claude",
		DefaultWorkspaceID: a.workspaces[0].ID,
		TrustedScripts:     []string{"/Users/dengbo/Desktop/AI/Works/.agents/skills/works-ops/scripts/check-sentry-alert.sh"},
	}
	a.roles.list = []store.Bot{role}
	a.roles.loaded = true
	a.disc.self = "host1"

	d := &discDetail{
		key: "host1/direct_mark",
		info: discSummary{
			Key:         "host1/direct_mark",
			Host:        "host1",
			Title:       role.Name,
			BotID:       role.ID,
			ProjectID:   a.projects[0].ID,
			ProjectName: a.projects[0].Name,
			WorkspaceID: a.workspaces[0].ID,
			Status:      "active",
			Members:     1,
		},
		members: []discMember{
			{ID: "mb_1", Name: role.Name, Agent: "claude", BotID: role.ID, WorkspaceID: a.workspaces[0].ID, WorkspaceLabel: "main"},
		},
		md: map[string][]mdBlock{},
	}
	a.disc.list = []discSummary{d.info}
	a.disc.details = map[string]*discDetail{d.key: d}
	a.disc.d = d
	a.disc.panel = true

	tt := newTester(func() {
		a.reactive(func() {
			a.groupChatPage(d.key)
		})
	}, 1120, 720)
	settle(tt)

	if tt.HasText("1 个成员") {
		t.Fatalf("1:1 bot direct chat header should hide '1 个成员', texts=%v", tt.Texts())
	}
	if tt.HasText("普通消息不会唤醒任何人") {
		t.Fatalf("1:1 bot direct chat empty state should hide '@ 成员' hint, texts=%v", tt.Texts())
	}
	// 右侧详情栏中「项目」应为纯展示，不带切换工作项目菜单提示
	if _, ok := tt.Find(locales.In("zh-Hans").BotsSwitchWorkspace()); ok {
		t.Fatal("inspector project row should be read-only without switch-workspace menu trigger")
	}
	// 受信脚本长路径应换行完整展示（多行高度大于单行），不再被单行省略截断
	scriptRect, ok := tt.Find(role.TrustedScripts[0])
	if !ok {
		t.Fatalf("trusted script full path not found, texts=%v", tt.Texts())
	}
	if scriptRect.H <= sz(24) {
		t.Fatalf("expected long trusted script path to wrap across multiple lines, got rect=%+v", scriptRect)
	}
}

// TestBotSidebarUnreadCountMatchesDraftStyle 验证机器人行与子会话行的未读数与「草稿」数量使用一致的纯等宽文字样式，
// 同时验证 1:1 子会话保持单行（与飞书群子行等高）且飞书群会话优先展示飞书群名称。
func TestBotSidebarUnreadCountMatchesDraftStyle(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	var chatWS workspace
	for _, w := range a.workspaces {
		if w.Path == a.chatDir {
			chatWS = w
			break
		}
	}
	chatWS.Terminals = []terminalInfo{
		{ID: "t_c1", WorkspaceID: chatWS.ID, Agent: "claude", Title: "草稿一", Running: true, AgentState: state("idle")},
		{ID: "t_c2", WorkspaceID: chatWS.ID, Agent: "codex", Title: "草稿二", Running: true, AgentState: state("idle")},
		{ID: "t_c3", WorkspaceID: chatWS.ID, Agent: "claude", Title: "草稿三", Running: true, AgentState: state("idle")},
	}
	a.projects = []project{{ID: chatWS.ProjectID, Name: chatWS.Project, Path: chatWS.Path}}
	a.workspaces = []workspace{chatWS}
	a.selected = chatWS.ID
	a.indexWorkspaces()
	a.setSectionOpen(chatWS.ProjectID, false)
	a.setGroupChatsOpen(true)
	a.roles.loaded = true
	a.lark.loaded = true
	a.lark.bots = []lark.BotConfig{{
		ID: "lb_1", Name: "Keke", Profile: "keke",
		Chats: []lark.ChatOverride{{
			ChatID: "oc_group_1", Name: "Hybrid bibi", TargetBotID: "b_expanded",
		}},
	}}
	now := time.Now()
	a.roles.list = []store.Bot{
		{ID: "b_collapsed", Name: "猎荒者", Agent: "claude", Color: 0},
		{ID: "b_expanded", Name: "荷光者", Agent: "codex", Color: 1},
	}
	*a.botTreeOpenPtr("b_expanded") = true
	a.disc.list = []discSummary{
		{
			Key: "fp/b1", Title: "排查构建", Status: "active", BotID: "b_collapsed", MsgSeq: 8, Members: 1,
			CreatedAt: now.Add(-12 * time.Minute),
			Last:      &discMessage{Kind: "reply", AuthorName: "猎荒者", Body: "已定位原因", CreatedAt: now.Add(-12 * time.Minute)},
		},
		{
			Key: "fp/b2", Title: "荷光者", Status: "active", BotID: "b_expanded", MsgSeq: 5, Members: 1,
			CreatedAt: now.Add(-22 * time.Hour),
			Last:      &discMessage{Kind: "reply", AuthorName: "荷光者", Body: "不应渲染的第二行预览正文", CreatedAt: now.Add(-6 * time.Minute)},
		},
		{
			Key: "fp/b2_lark", Title: "![Image](img_v3_0218c_abc)", Status: "active",
			Lark: true, LarkBotID: "lb_1", LarkChatID: "oc_group_1", LarkChatType: "group",
			MsgSeq: 7, Members: 1,
			CreatedAt: now.Add(-49 * time.Minute),
			Last:      &discMessage{Kind: "reply", AuthorName: "荷光者", Body: "已完成增量审查", CreatedAt: now.Add(-49 * time.Minute)},
		},
	}
	a.state.DiscRead = map[string]int64{
		"fp/b2": 5, // 主聊天已读，验证仅显示相对耗时；Hybrid bibi 未读，验证仅显示未读数避免「49 分钟 7」粘连
	}

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 300, 420)
	settle(tt)

	draftRect, ok := tt.Find("3")
	if !ok {
		t.Fatal("draft running count '3' missing")
	}
	botRect, ok := tt.Find("8")
	if !ok {
		t.Fatal("collapsed bot unread count '8' missing")
	}
	larkUnreadRect, ok := tt.Find("7")
	if !ok {
		t.Fatal("expanded lark sub-row unread count '7' missing")
	}
	// 同为一位等宽数字 tnum 的纯文本：宽高应与草稿行数量完全一致（不再包胶囊底色撑大高度/宽度）
	if botRect.W != draftRect.W || botRect.H != draftRect.H {
		t.Fatalf("collapsed bot count rect %v does not match draft count size %v", botRect, draftRect)
	}
	if larkUnreadRect.W != draftRect.W || larkUnreadRect.H != draftRect.H {
		t.Fatalf("expanded lark sub-row count rect %v does not match draft count size %v", larkUnreadRect, draftRect)
	}
	// 已读子会话显示相对耗时，有未读的子会话仅显示未读数（不再把相对耗时与未读数并排粘连）
	if !tt.HasText("6 分钟") {
		t.Fatalf("read sub-row should show relative elapsed time, texts=%v", tt.Texts())
	}
	if tt.HasText("49 分钟") {
		t.Fatalf("unread sub-row should not clutter tail with elapsed time next to unread count, texts=%v", tt.Texts())
	}
	// 主聊天保持单行，不渲染第二行消息预览，且标题与飞书群子行左侧严格对齐
	if tt.HasText("不应渲染的第二行预览正文") {
		t.Fatalf("botChatSubRow should stay single-line without preview body, texts=%v", tt.Texts())
	}
	mainChatRect, ok := tt.Find("主聊天")
	if !ok {
		t.Fatalf("expected primary chat row '主聊天', texts=%v", tt.Texts())
	}
	// 飞书群会话优先展示飞书群名称，而非首条图片/闲聊消息占位标题
	if tt.HasText("![Image](img_v3_0218c_abc)") {
		t.Fatalf("lark group row should display Feishu group name instead of raw image markdown, texts=%v", tt.Texts())
	}
	larkGroupRect, ok := tt.Find("Hybrid bibi")
	if !ok {
		t.Fatalf("expected Feishu group name 'Hybrid bibi' in sidebar, texts=%v", tt.Texts())
	}
	if mainChatRect.X != larkGroupRect.X {
		t.Fatalf("main chat title X=%g should align with lark group title X=%g", mainChatRect.X, larkGroupRect.X)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "bot-sidebar-unread-count-light.png")
	}
}

// TestBotSidebarUnifiedGridAndOrphanLark 验证侧栏机器人分组重构后的三列对齐网格、
// 应用默认 TargetBotID 归属回退，以及未归属独立飞书群在全字号/图标档位下的视觉一致性。
func TestBotSidebarUnifiedGridAndOrphanLark(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	a.indexWorkspaces()
	a.setGroupChatsOpen(true)
	a.roles.loaded = true
	a.lark.loaded = true
	now := time.Now()
	a.roles.list = []store.Bot{
		{ID: "b_keke", Name: "Keke", Agent: "claude", Color: 0},
		{ID: "b_box", Name: "AI 万宝箱", Agent: "claude", Color: 1},
		{ID: "b_iter", Name: "Posse 迭代", Agent: "claude", Color: 2},
		{ID: "b_qa", Name: "对外代码答疑", Agent: "claude", Color: 3},
		{ID: "b_scav", Name: "猎荒者", Agent: "claude", Color: 4},
		{ID: "b_hyb", Name: "荷光者 · Hybrid", Agent: "codex", Color: 5},
		{ID: "b_web", Name: "荷光者 · Web", Agent: "codex", Color: 6},
		{ID: "b_flt", Name: "荷光者 · Flutter", Agent: "codex", Color: 1},
	}
	a.lark.bots = []lark.BotConfig{
		{ID: "lb_scav", Name: "猎荒者", TargetBotID: "b_scav", Enabled: true},
		{
			ID: "lb_hyb", Name: "荷光者", TargetBotID: "b_hyb", Enabled: true,
			Chats: []lark.ChatOverride{{ChatID: "oc_hyb", Name: "Hybrid bibi", TargetBotID: "b_hyb"}},
		},
	}
	*a.botTreeOpenPtr("b_scav") = true
	*a.botTreeOpenPtr("b_hyb") = true
	lastReply := func(name string, at time.Time) *discMessage {
		return &discMessage{Kind: "reply", AuthorName: name, Body: "已更新", CreatedAt: at}
	}
	a.disc.list = []discSummary{
		{Key: "fp/keke", Title: "Keke", Status: "active", BotID: "b_keke", MsgSeq: 25, Members: 1, CreatedAt: now.Add(-time.Hour), Last: lastReply("Keke", now.Add(-time.Hour))},
		{Key: "fp/box", Title: "AI 万宝箱", Status: "active", BotID: "b_box", MsgSeq: 22, Members: 1, CreatedAt: now.Add(-2 * time.Hour), Last: lastReply("AI 万宝箱", now.Add(-2*time.Hour))},
		{Key: "fp/iter", Title: "Posse 迭代", Status: "active", BotID: "b_iter", Active: 1, MsgSeq: 19, Members: 1, CreatedAt: now.Add(-5 * time.Minute), Last: lastReply("Posse 迭代", now.Add(-5*time.Minute))},
		{Key: "fp/qa", Title: "对外代码答疑", Status: "active", BotID: "b_qa", MsgSeq: 3, Members: 1, CreatedAt: now.Add(-3 * time.Hour), Last: lastReply("对外代码答疑", now.Add(-3*time.Hour))},
		{Key: "fp/scav_dm", Title: "猎荒者", Status: "active", BotID: "b_scav", MsgSeq: 1, Members: 1, CreatedAt: now.Add(-8 * 24 * time.Hour), Last: lastReply("猎荒者", now.Add(-8*24*time.Hour))},
		// 未显式配置在 lb_scav.Chats 中的飞书群应回退到应用默认 TargetBotID (b_scav)
		{Key: "fp/scav_grp", Title: "报障排查", Status: "active", Lark: true, LarkBotID: "lb_scav", LarkChatID: "oc_not_in_chats", LarkChatType: "group", LarkChatName: "报障排查", MsgSeq: 17, Members: 1, CreatedAt: now.Add(-15 * time.Hour), Last: lastReply("猎荒者", now.Add(-15*time.Hour))},
		{Key: "fp/hyb_dm", Title: "检查一下什么原因", Status: "active", BotID: "b_hyb", MsgSeq: 1, Members: 1, CreatedAt: now.Add(-11 * 24 * time.Hour), Last: lastReply("荷光者 · Hybrid", now.Add(-11*24*time.Hour))},
		{Key: "fp/hyb_grp", Title: "Hybrid bibi", Status: "active", Lark: true, LarkBotID: "lb_hyb", LarkChatID: "oc_hyb", LarkChatType: "group", MsgSeq: 3, Members: 1, CreatedAt: now.Add(-4 * 24 * time.Hour), Last: lastReply("荷光者 · Hybrid", now.Add(-4*24*time.Hour))},
		// 未绑定任何机器人的独立飞书群
		{Key: "fp/coffee", Title: "☕ 咖啡", Status: "active", Lark: true, LarkChatID: "oc_coffee", LarkChatType: "group", LarkChatName: "☕ 咖啡", ProjectID: "p1", ProjectName: "Works", MsgSeq: 24, Members: 1, CreatedAt: now.Add(-21 * time.Minute), Last: &discMessage{Kind: "reply", AuthorName: "☕ 咖啡", Body: "NO_REPLY", CreatedAt: now.Add(-21 * time.Minute)}},
	}
	a.state.DiscRead = map[string]int64{
		"fp/scav_dm": 1,
		"fp/hyb_dm":  1,
	}

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 300, 760)
	tt.SetScale(2)
	tt.SetDark(true)
	settle(tt)
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "bot-sidebar-unified-dark.png")
	}

	// 1. 「报障排查」通过应用默认 TargetBotID 归入「猎荒者」子树下（位于「猎荒者」与「荷光者 · Hybrid」之间）
	scavHead, ok1 := tt.Find("猎荒者")
	triageRow, ok2 := tt.Find("报障排查")
	hybHead, ok3 := tt.Find("荷光者 · Hybrid")
	if !ok1 || !ok2 || !ok3 || triageRow.Y <= scavHead.Y || triageRow.Y >= hybHead.Y {
		t.Fatalf("expected '报障排查' nested under '猎荒者' via app TargetBotID fallback: scav=%v triage=%v hyb=%v, texts=%v", scavHead, triageRow, hybHead, tt.Texts())
	}
	// 2. 全部机器人直接平铺（无「其他 N 个机器人」抽屉），独立飞书群「☕ 咖啡」单行展示且有未读时隐藏相对耗时
	if tt.HasText("其他") {
		t.Fatalf("unexpected standby drawer in flattened bot sidebar, texts=%v", tt.Texts())
	}
	if tt.HasText("NO_REPLY") || tt.HasText("21 分钟") {
		t.Fatalf("orphan lark row should stay single-line and hide elapsed time when unread > 0, texts=%v", tt.Texts())
	}
	kekeRow, okK := tt.Find("Keke")
	webRow, okW := tt.Find("荷光者 · Web")
	fltRow, okF := tt.Find("荷光者 · Flutter")
	coffeeRow, okC := tt.Find("☕ 咖啡")
	if !okK || !okW || !okF || !okC {
		t.Fatalf("missing expected rows: keke=%v web=%v flt=%v coffee=%v", okK, okW, okF, okC)
	}
	// 3. 所有一级行左右边界全部严格对齐，子行右边缘同样与一级行齐平
	if kekeRow.X != webRow.X || kekeRow.X != fltRow.X || kekeRow.X != coffeeRow.X {
		t.Fatalf("left edges misaligned: keke=%v web=%v flt=%v coffee=%v", kekeRow, webRow, fltRow, coffeeRow)
	}
	if kekeRow.X+kekeRow.W != coffeeRow.X+coffeeRow.W || kekeRow.X+kekeRow.W != triageRow.X+triageRow.W {
		t.Fatalf("right edges misaligned: keke=%v coffee=%v triage=%v", kekeRow, coffeeRow, triageRow)
	}
	if !(webRow.Y < fltRow.Y && fltRow.Y < coffeeRow.Y) {
		t.Fatalf("expected flat vertical order web < flt < coffee: web=%v flt=%v coffee=%v", webRow, fltRow, coffeeRow)
	}

	// 4. 在最小/默认/最大字号 × 图标档位组合下，子行飞书图标中线应与独立飞书群（父级头像列）0px 严丝合缝
	origBody, origIcon := fsBody, iconSize
	t.Cleanup(func() {
		setUIType(origBody, 0, 0)
		iconSize = origIcon
	})
	for _, tc := range []struct {
		body float32
		icon float32
	}{{12, 14}, {14, 16}, {18, 18}, {12, 18}, {18, 14}} {
		setUIType(tc.body, 0, 0)
		iconSize = tc.icon
		a.markDirty()
		settle(tt)
		orphanIcon, okO := tt.Find("飞书")
		subIcon, okS := tt.Find("飞书群")
		if !okO || !okS {
			t.Fatalf("body=%g icon=%g missing icons: orphan=%v sub=%v", tc.body, tc.icon, okO, okS)
		}
		orphanCX := orphanIcon.X + orphanIcon.W/2
		subCX := subIcon.X + subIcon.W/2
		if diff := orphanCX - subCX; diff < -0.01 || diff > 0.01 {
			t.Fatalf("body=%g icon=%g sub-row icon center=%g drifted from parent column center=%g (orphan=%v sub=%v)", tc.body, tc.icon, subCX, orphanCX, orphanIcon, subIcon)
		}
	}
}

// TestBotSidebarLarkOwnershipAndMenuCleanupGuards 验证侧栏飞书归属边界与悬停菜单卸载恢复：
// 1. openDiscTab 打开仅通过应用默认 TargetBotID 归属的飞书群时，自动展开对应机器人子树；
// 2. 配置侧 TargetBotID 已删除时回退至 MemberList 首个存活机器人；个人分身（UserMode）不继承残留应用级 TargetBotID；禁用应用保留历史群归属；
// 3. 个人分身按群覆写出来的 p2p 会话显示「飞书私聊」而非「飞书群」；
// 4. 展开悬停菜单期间折叠分组卸载后重新展开，botMenuOpen 应自动纠偏释放悬停锁死态。
func TestBotSidebarLarkOwnershipAndMenuCleanupGuards(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	a.indexWorkspaces()
	a.setGroupChatsOpen(true)
	a.roles.loaded = true
	a.lark.loaded = true
	now := time.Now()
	a.roles.list = []store.Bot{
		{ID: "b_default", Name: "默认接待", Agent: "claude", Color: 0},
		{ID: "b_fallback", Name: "存活兜底", Agent: "codex", Color: 1},
		{ID: "b_disabled", Name: "历史归属", Agent: "claude", Color: 2},
		{ID: "b_user_ov", Name: "分身覆写", Agent: "codex", Color: 3},
	}
	a.lark.bots = []lark.BotConfig{
		{ID: "lb_default", Name: "应用A", TargetBotID: "b_default", Enabled: true},
		{ID: "lb_dangling", Name: "应用B", TargetBotID: "b_deleted", Enabled: true},
		{ID: "lb_disabled", Name: "应用C", TargetBotID: "b_disabled", Enabled: false},
		{
			ID: "lb_user", Name: "个人分身", IdentityMode: lark.IdentityUser, TargetBotID: "b_default", Enabled: true,
			Chats: []lark.ChatOverride{{ChatID: "oc_user_p2p", TargetBotID: "b_user_ov"}},
		},
	}
	lastMsg := func(at time.Time) *discMessage {
		return &discMessage{Kind: "reply", AuthorName: "bot", Body: "ok", CreatedAt: at}
	}
	a.disc.list = []discSummary{
		// 仅由 lb_default 应用级 TargetBotID 归属（MemberList 无 BotID）
		{Key: "fp/g_default", Title: "默认归属群", Status: "active", Lark: true, LarkBotID: "lb_default", LarkChatID: "oc_any", LarkChatType: "group", LarkChatName: "默认归属群", MsgSeq: 2, Members: 1, CreatedAt: now.Add(-5 * time.Minute), Last: lastMsg(now.Add(-5 * time.Minute))},
		// 应用级 TargetBotID 已删除，MemberList[0] 也已删除，应回退到 MemberList[1] (b_fallback)
		{
			Key: "fp/g_dangling", Title: "删号回退群", Status: "active", Lark: true, LarkBotID: "lb_dangling", LarkChatID: "oc_dangling", LarkChatType: "group", LarkChatName: "删号回退群",
			MsgSeq: 1, Members: 2, CreatedAt: now.Add(-10 * time.Minute), Last: lastMsg(now.Add(-10 * time.Minute)),
			MemberList: []discMemberBrief{{ID: "m1", BotID: "b_deleted_2"}, {ID: "m2", BotID: "b_fallback"}},
		},
		// 禁用飞书应用仍保留历史群归属
		{Key: "fp/g_disabled", Title: "停用历史群", Status: "active", Lark: true, LarkBotID: "lb_disabled", LarkChatID: "oc_dis", LarkChatType: "group", LarkChatName: "停用历史群", MsgSeq: 1, Members: 1, CreatedAt: now.Add(-15 * time.Minute), Last: lastMsg(now.Add(-15 * time.Minute))},
		// UserMode 未覆写群不应继承残留 b.TargetBotID (b_default)，应落入独立飞书群
		{Key: "fp/g_user_orphan", Title: "分身未覆写群", Status: "active", Lark: true, LarkBotID: "lb_user", LarkChatID: "oc_user_other", LarkChatType: "group", LarkChatName: "分身未覆写群", MsgSeq: 1, Members: 1, CreatedAt: now.Add(-20 * time.Minute), Last: lastMsg(now.Add(-20 * time.Minute))},
		// UserMode 显式覆写的 p2p 会话应归入 b_user_ov 且图标标签为「飞书私聊」
		{Key: "fp/g_user_p2p", Title: "分身单聊", Status: "active", Lark: true, LarkBotID: "lb_user", LarkChatID: "oc_user_p2p", LarkChatType: "p2p", MsgSeq: 1, Members: 1, CreatedAt: now.Add(-25 * time.Minute), Last: lastMsg(now.Add(-25 * time.Minute))},
	}
	a.disc.details = map[string]*discDetail{
		"fp/g_default": {key: "fp/g_default", info: a.disc.list[0], md: map[string][]mdBlock{}},
	}
	a.state.DiscRead = map[string]int64{}

	// 1. 验证 larkSessionOwnerBotID 各种归属边界
	if got := a.larkSessionOwnerBotID(a.disc.list[0]); got != "b_default" {
		t.Fatalf("app default owner = %q, want b_default", got)
	}
	if got := a.larkSessionOwnerBotID(a.disc.list[1]); got != "b_fallback" {
		t.Fatalf("dangling TargetBotID fallback = %q, want b_fallback", got)
	}
	if got := a.larkSessionOwnerBotID(a.disc.list[2]); got != "b_disabled" {
		t.Fatalf("disabled lark app owner = %q, want b_disabled", got)
	}
	if got := a.larkSessionOwnerBotID(a.disc.list[3]); got != "" {
		t.Fatalf("user-mode unoverridden chat should not inherit stale TargetBotID, got %q", got)
	}
	if got := a.larkSessionOwnerBotID(a.disc.list[4]); got != "b_user_ov" {
		t.Fatalf("user-mode explicit override owner = %q, want b_user_ov", got)
	}

	// 2. openDiscTab 打开仅通过应用默认 TargetBotID 归属的飞书群应自动展开对应机器人子树
	if *a.botTreeOpenPtr("b_default") {
		t.Fatal("expected b_default tree initially collapsed")
	}
	a.openDiscTab("fp/g_default")
	if !*a.botTreeOpenPtr("b_default") {
		t.Fatal("openDiscTab should expand b_default tree for app-default TargetBotID group")
	}

	// 3. 验证 UserMode p2p 覆写子行显示「飞书单聊」而非「飞书群」
	*a.botTreeOpenPtr("b_user_ov") = true
	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 300, 760)
	settle(tt)
	if _, ok := tt.Find("飞书单聊"); !ok {
		t.Fatalf("expected p2p lark sub-row to use '飞书单聊' badge, texts=%v", tt.Texts())
	}

	// 4. 悬停并打开「存活兜底」的「更多」菜单后，折叠整个「机器人」分组触发卸载，再重新展开并移走鼠标：
	// botMenuOpen 应自动纠偏清零，行不应卡死在悬停按钮态。
	fbRect, ok := tt.Find("存活兜底")
	if !ok {
		t.Fatal("bot row '存活兜底' missing")
	}
	tt.MoveTo(fbRect.Center())
	settle(tt)
	moreRect, ok := tt.Find("更多")
	if !ok {
		t.Fatal("expected hover '···' button on '存活兜底'")
	}
	tt.ClickAt(moreRect.Center())
	settle(tt)
	if !a.disc.botMenuOpen["bot-sb-more:b_fallback"] {
		t.Fatal("expected botMenuOpen recorded while menu is open")
	}
	// 将光标移出区域并收起「机器人」分组触发卸载
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	a.setGroupChatsOpen(false)
	a.markDirty()
	settle(tt)
	// 重新展开分组：应自动清理残留 botMenuOpen，不再锁死悬停态
	a.setGroupChatsOpen(true)
	a.markDirty()
	settle(tt)
	if a.disc.botMenuOpen["bot-sb-more:b_fallback"] {
		t.Fatalf("stale botMenuOpen leaked across unmount/remount: %+v", a.disc.botMenuOpen)
	}
	if _, ok := tt.Find("更多"); ok {
		t.Fatal("bot row remained stuck in hover action state after remount")
	}
}

// TestBotSidebarAggregatesRunningRoleTasks 验证带 botId 的运行中任务终端仅聚合在对应机器人子树下：
// 1. 归属到对应机器人（如「猎荒者 · 飞雪」）下显示任务标题，并从工作区侧栏及工作区汇总计数中去重；
// 2. 点击子行切入对应终端，不误展开或同时高亮已收起的项目工作区行；
// 3. 收起态「机器人」分组计数包含任务终端的等待/未读态；
// 4. 普通非任务角色终端与手动置顶的任务终端留在工作区侧栏，已结束（Running=false）的任务终端自动从机器人下消失。
func TestBotSidebarAggregatesRunningRoleTasks(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	now := time.Now()
	a.projects = []project{{ID: "p_works", Name: "Works", Path: "/Users/x/Works"}}
	a.workspaces = []workspace{{
		ID:        "w_works",
		ProjectID: "p_works",
		Name:      "main",
		Kind:      "main",
		Path:      "/Users/x/Works",
		Terminals: []terminalInfo{
			{
				ID:          "t_worker",
				WorkspaceID: "w_works",
				Agent:       "antigravity",
				BotID:       "b_feixue",
				Running:     true,
				CreatedAt:   now.Add(-2 * time.Minute),
				AgentState:  &agentState{Status: agent.StatusWorking, Title: "Investigate incident 20261224-2461"},
			},
			{
				ID:          "t_standalone",
				WorkspaceID: "w_works",
				Agent:       "claude",
				BotID:       "b_feixue",
				Running:     true,
				CreatedAt:   now.Add(-5 * time.Minute),
				AgentState:  &agentState{Status: agent.StatusIdle, Title: "普通角色终端"},
			},
			{
				ID:          "t_pinned_worker",
				WorkspaceID: "w_works",
				Agent:       "antigravity",
				BotID:       "b_feixue",
				Running:     true,
				Pinned:      true,
				CreatedAt:   now.Add(-6 * time.Minute),
				AgentState:  &agentState{Status: agent.StatusIdle, Title: "置顶任务终端"},
			},
		},
	}}
	a.indexWorkspaces()
	a.applyTasks([]taskInfo{
		{ID: "k_1", Title: "报障 20261224-2461", Worker: "t_worker", Status: "running"},
		{ID: "k_2", Title: "置顶任务", Worker: "t_pinned_worker", Status: "running"},
	})
	a.roles.loaded = true
	a.lark.loaded = true
	a.roles.list = []store.Bot{{ID: "b_feixue", Name: "猎荒者 · 飞雪", Agent: "antigravity", Color: 1}}
	a.disc.list = []discSummary{{
		Key: "fp/feixue_main", Title: "猎荒者 · 飞雪", BotID: "b_feixue", Status: "active",
		MsgSeq: 1, Members: 1, CreatedAt: now.Add(-10 * time.Hour),
		Last: &discMessage{Kind: "reply", AuthorName: "猎荒者 · 飞雪", Body: "ok", CreatedAt: now.Add(-10 * time.Hour)},
	}}
	a.state.DiscRead = map[string]int64{"fp/feixue_main": 1}
	a.setGroupChatsOpen(true)
	*a.botTreeOpenPtr("b_feixue") = true
	a.setSectionOpen("p_works", false)
	a.selected = discTabKey("fp/feixue_main")

	// 1. 仅 t_worker 归属到机器人侧栏；普通角色终端和手动置顶任务终端保留在工作区侧栏
	if got := a.botTaskOwnerID(a.workspaces[0].Terminals[0]); got != "b_feixue" {
		t.Fatalf("botTaskOwnerID(t_worker) = %q, want b_feixue", got)
	}
	if got := a.botTaskOwnerID(a.workspaces[0].Terminals[1]); got != "" {
		t.Fatalf("botTaskOwnerID(t_standalone) = %q, want empty", got)
	}
	if got := a.botTaskOwnerID(a.workspaces[0].Terminals[2]); got != "" {
		t.Fatalf("botTaskOwnerID(t_pinned_worker) = %q, want empty", got)
	}
	wsSessions := a.workspaceSidebarSessions(a.workspaces[0].Terminals)
	if len(wsSessions) != 2 {
		t.Fatalf("workspaceSidebarSessions len = %d, want 2 (exclude t_worker)", len(wsSessions))
	}
	if running, status := a.terminalSummary(a.workspaces[0].Terminals); running != 2 || status != "" {
		t.Fatalf("terminalSummary = (%d, %q), want (2, \"\") excluding working t_worker", running, status)
	}

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 320, 720)
	settle(tt)

	// 2. 「报障 20261224-2461」应出现在「猎荒者 · 飞雪」下方，点击后切入 t_worker 且不误展开已收起的 Works
	taskRect, ok := tt.Find("报障 20261224-2461")
	if !ok {
		t.Fatalf("expected bot task row '报障 20261224-2461' under 飞雪, texts=%v", tt.Texts())
	}
	tt.ClickAt(taskRect.Center())
	settle(tt)
	if a.selected != "w_works" || a.activeTerm["w_works"] != "t_worker" {
		t.Fatalf("after clicking bot task row: selected=%q activeTerm=%q, want w_works/t_worker", a.selected, a.activeTerm["w_works"])
	}
	if !a.viewingBotTaskTerminal(&a.workspaces[0]) {
		t.Fatal("expected viewingBotTaskTerminal to be true when viewing t_worker")
	}
	if *a.sectionOpenPtr("p_works") {
		t.Fatal("clicking bot task row should not auto-expand collapsed Works project section")
	}

	// 3. 任务终端进入等待/未读态时，discCounts 同步计入，便于收起「机器人」分组时可见提醒
	a.workspaces[0].Terminals[0].AgentState.Status = agent.StatusWaiting
	if q, u := a.discCounts(); q != 1 || u != 0 {
		t.Fatalf("discCounts with waiting bot task = (%d, %d), want (1, 0)", q, u)
	}
	a.workspaces[0].Terminals[0].AgentState.Status = agent.StatusIdle
	a.workspaces[0].Terminals[0].Unread = true
	if q, u := a.discCounts(); q != 0 || u != 1 {
		t.Fatalf("discCounts with unread bot task = (%d, %d), want (0, 1)", q, u)
	}

	// 4. 任务终端回收退出（Running=false）后，自动从机器人侧栏移除
	a.workspaces[0].Terminals[0].Running = false
	a.markDirty()
	settle(tt)
	if _, ok := tt.Find("报障 20261224-2461"); ok {
		t.Fatalf("exited bot task should disappear from bot sidebar, texts=%v", tt.Texts())
	}
}

// TestBotSidebarRoleTasksReviewRegressions 回归验证机器人任务侧栏聚合的边界条件：
// 1. workspacesBadge 在仅存在机器人任务终端活跃时仍返回全局状态角标；
// 2. 跨工作区派单在角色列表后到达时，重算 indexRemoteWorkers 不残留影子行；
// 3. 多工作区收起项目 + keepCollapsedOnReveal 下查看机器人任务终端，projectHeader 不抢占 revealSel；
// 4. indexTasks 维护的 workerTask O(1) 索引优先返回进行中任务，否则返回最后一个非进行中任务。
func TestBotSidebarRoleTasksReviewRegressions(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	now := time.Now()
	a.projects = []project{
		{ID: "p_a", Name: "RepoA", Path: "/Users/x/RepoA"},
		{ID: "p_b", Name: "RepoB", Path: "/Users/x/RepoB"},
	}
	a.workspaces = []workspace{
		{
			ID: "w_a_main", ProjectID: "p_a", Name: "main", Kind: "main", Path: "/Users/x/RepoA",
			Terminals: []terminalInfo{
				{ID: "t_coord", WorkspaceID: "w_a_main", Agent: "claude", Running: true, AgentState: &agentState{Status: agent.StatusIdle}},
			},
		},
		{
			ID: "w_b_main", ProjectID: "p_b", Name: "main", Kind: "main", Path: "/Users/x/RepoB",
			Terminals: []terminalInfo{
				{
					ID: "t_role_worker", WorkspaceID: "w_b_main", Agent: "antigravity", BotID: "b_feixue",
					Running: true, CreatedAt: now.Add(-time.Minute),
					AgentState: &agentState{Status: agent.StatusWorking, Title: "Investigate"},
				},
			},
		},
		{
			ID: "w_b_wt", ProjectID: "p_b", Name: "feat", Kind: "worktree", Path: "/Users/x/RepoB-wt",
		},
	}
	a.indexWorkspaces()
	// 1. 先按 roles 未加载状态 applyTasks：此时 t_role_worker 会先算入 remoteWorkers，且 workerTask 优先指向进行中任务
	a.applyTasks([]taskInfo{
		{ID: "k_old_done", Title: "旧任务", Coordinator: "t_coord", Worker: "t_role_worker", Status: "done"},
		{ID: "k_running", Title: "报障排查", Coordinator: "t_coord", Worker: "t_role_worker", Status: "running"},
		{ID: "k_later_done", Title: "后续记录", Coordinator: "t_coord", Worker: "t_role_worker", Status: "done"},
	})
	if got := a.taskByWorker("t_role_worker"); got == nil || got.ID != "k_running" {
		t.Fatalf("taskByWorker O(1) index = %+v, want k_running", got)
	}
	if len(a.remoteWorkers["t_coord"]) != 1 {
		t.Fatalf("before roles loaded: remoteWorkers[t_coord] len = %d, want 1", len(a.remoteWorkers["t_coord"]))
	}

	// 2. 角色列表加载完成并重算 indexRemoteWorkers 后，跨工作区影子行应立即清除
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "b_feixue", Name: "猎荒者 · 飞雪", Agent: "antigravity", Color: 1}}
	a.indexRemoteWorkers()
	if len(a.remoteWorkers["t_coord"]) != 0 {
		t.Fatalf("after roles loaded: stale remoteWorkers[t_coord] remained: %+v", a.remoteWorkers["t_coord"])
	}

	// 3. terminalSummary 排除 t_role_worker，但全局工作台 workspacesBadge 仍能反映其 working 状态
	if running, status := a.terminalSummary(a.workspaces[1].Terminals); running != 0 || status != "" {
		t.Fatalf("terminalSummary = (%d, %q), want (0, \"\")", running, status)
	}
	if badge := a.workspacesBadge(); badge == nil {
		t.Fatal("workspacesBadge returned nil when bot task terminal is working")
	}

	// 4. 多工作区收起项目 + keepCollapsedOnReveal 时，正查看机器人任务终端且机器人分组收起，projectHeader 不应抢占 revealSel
	a.setGroupChatsOpen(false)
	a.setSectionOpen("p_b", false)
	a.selected = "w_b_main"
	a.activeTerm["w_b_main"] = "t_role_worker"
	a.revealSel = true
	a.revealKeepWS = "w_b_main"
	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 320, 720)
	settle(tt)
	if !a.revealSel || a.revealKeepWS != "w_b_main" {
		t.Fatalf("collapsed multi-workspace projectHeader stole revealSel while viewing bot task: revealSel=%v keepWS=%q", a.revealSel, a.revealKeepWS)
	}
}

func TestBotTaskSubRowUsesScheduleIconForScheduledTasks(t *testing.T) {
	m := L()
	// 1. ScheduleID 非空或 [Schedule] 标题兜底使用 iconSchedule；普通任务使用 iconTerminal
	schedByID := botTaskItem{task: &taskInfo{ID: "k_s1", Title: "晚间审查", ScheduleID: "sc_1"}}
	if ico, lbl := botTaskSubRowIcon(m, schedByID, "晚间审查"); ico != iconSchedule || lbl != m.SchedTitle() {
		t.Fatalf("schedByID icon/label = (%v, %q), want (iconSchedule, %q)", ico == iconSchedule, lbl, m.SchedTitle())
	}
	schedByTitle := botTaskItem{task: &taskInfo{ID: "k_s2", Title: "[Schedule] 荷光者 · Web 22:00"}}
	if ico, lbl := botTaskSubRowIcon(m, schedByTitle, "[Schedule] 荷光者 · Web 22:00"); ico != iconSchedule || lbl != m.SchedTitle() {
		t.Fatalf("schedByTitle icon/label = (%v, %q), want (iconSchedule, %q)", ico == iconSchedule, lbl, m.SchedTitle())
	}
	normalTask := botTaskItem{task: &taskInfo{ID: "k_n1", Title: "报障排查"}}
	if ico, lbl := botTaskSubRowIcon(m, normalTask, "报障排查"); ico != iconTerminal || lbl != "" {
		t.Fatalf("normalTask icon/label = (%v, %q), want (iconTerminal, \"\")", ico == iconTerminal, lbl)
	}

	// 2. 侧栏渲染验证定时任务子行显示定时任务语义图标
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	now := time.Now()
	a.projects = []project{{ID: "p_web", Name: "Web"}}
	a.workspaces = []workspace{{
		ID: "w_web", ProjectID: "p_web", Name: "main", Kind: "main", Path: "/Users/x/Web",
		Terminals: []terminalInfo{{
			ID: "t_sched", WorkspaceID: "w_web", Agent: "antigravity", BotID: "b_web",
			Running: true, CreatedAt: now.Add(-16 * time.Hour),
		}},
	}}
	a.indexWorkspaces()
	a.applyTasks([]taskInfo{{
		ID: "k_sched", Title: "[Schedule] 荷光者 · Web 22:00", Worker: "t_sched",
		ScheduleID: "sc_web", Status: "running",
	}})
	a.roles.loaded = true
	a.lark.loaded = true
	a.roles.list = []store.Bot{{ID: "b_web", Name: "荷光者 · Web", Agent: "antigravity", Color: 2}}
	a.setGroupChatsOpen(true)
	*a.botTreeOpenPtr("b_web") = true
	a.setSectionOpen("p_web", false)

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 320, 720)
	settle(tt)

	if _, ok := tt.Find("荷光者 · Web 22:00"); !ok {
		t.Fatalf("expected stripped schedule title '荷光者 · Web 22:00'; texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("[Schedule] 荷光者 · Web 22:00"); ok {
		t.Fatalf("redundant [Schedule] prefix should be stripped when schedule icon is shown; texts=%v", tt.Texts())
	}
	if _, ok := tt.Find(m.SchedTitle()); !ok {
		t.Fatalf("missing schedule icon accessibility label %q on bot task row", m.SchedTitle())
	}
	if got := stripScheduleTitlePrefix("[Schedule]"); got != "[Schedule]" {
		t.Fatalf("empty stripped title should fall back to original, got %q", got)
	}
}

func TestLiveIncludesEmbeddedDiscussionTermViews(t *testing.T) {
	a := &app{}
	tv := &termView{id: "t_disc_embed"}
	tv.term = interactivePreviewShell(t, a, tv)
	a.disc.termViews = map[string]*termView{tv.id: tv}

	if !a.live(tv) {
		t.Fatal("app.live(tv) returned false for embedded discussion terminal view")
	}
	if !a.termKey(tv, tv.id, ui.Cmd, ui.KeyF) {
		t.Fatal("Cmd+F on embedded discussion terminal view was not handled")
	}
	if !tv.find.open {
		t.Fatal("Cmd+F did not open terminal find bar on embedded discussion terminal view")
	}
	if !a.termFindText(tv, "hello") || tv.find.query != "hello" {
		t.Fatalf("termFindText failed on embedded discussion terminal: query=%q", tv.find.query)
	}

	// 视图被替换后旧引用不再视为 live
	a.disc.termViews[tv.id] = &termView{id: tv.id}
	if a.live(tv) {
		t.Fatal("replaced embedded discussion terminal view should not be live")
	}
}

// TestDiscussionPendingPermsExternalIndicatorsAndSingleMemberExecCard 回归验证：
//  1. 讨论存在挂起工具权限审批（PendingPerms>0）时，discCounts、botSidebarStats、discTabTitle、
//     workspacesBadge 与展开态「机器人」分组头均正确呈现等待标识，清零后自动恢复；
//  2. 单成员执行卡将成员名置于卡片外上方且卡片内不再重复小头像/成员名，挂起审批时卡片头同步显示「需要审批」。
func TestDiscussionPendingPermsExternalIndicatorsAndSingleMemberExecCard(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.workspaces = nil
	a.projects = nil
	a.indexWorkspaces()

	now := time.Now()
	const key = "fp/d_coffee"
	a.disc.list = []discSummary{{
		Key:          key,
		Title:        "☕ 咖啡",
		Status:       "active",
		Lark:         true,
		LarkChatType: "group",
		Active:       1,
		PendingPerms: 1,
		Members:      1,
		CreatedAt:    now.Add(-time.Minute),
	}}
	// 模拟真实运行期：discussion.show 返回的 d.info 不携带 Questions/Requests/PendingPerms/Active 摘要字段
	detailInfo := a.disc.list[0]
	detailInfo.Active, detailInfo.PendingPerms = 0, 0
	a.disc.d = &discDetail{
		key:  key,
		info: detailInfo,
		members: []discMember{{
			ID:     "mb_coffee",
			Name:   "咖啡助手",
			Agent:  "antigravity",
			Worker: "t_coffee",
			TaskID: "k_coffee",
		}},
		msgs: []discMessage{{
			ID:        "m_u1",
			Seq:       1,
			Kind:      "user",
			Body:      "查一下状态",
			Target:    "mb_coffee",
			Execution: "x_coffee",
			CreatedAt: now.Add(-30 * time.Second),
		}},
		execs: map[string]discExec{
			"x_coffee": {
				ID:        "x_coffee",
				Member:    "mb_coffee",
				Message:   "m_u1",
				State:     "running",
				Agent:     "antigravity",
				Worker:    "t_coffee",
				TaskID:    "k_coffee",
				StartedAt: &now,
				CreatedAt: now.Add(-30 * time.Second),
			},
		},
		perms: []discPerm{{
			ID:        "perm_1",
			ExecID:    "x_coffee",
			Worker:    "t_coffee",
			Member:    "mb_coffee",
			Agent:     "antigravity",
			Tool:      "run_command",
			Summary:   "git status",
			CreatedAt: now,
		}},
		live: map[string]string{"t_coffee": agent.StatusWorking},
	}
	a.disc.sel = key
	a.selected = discTabKey(key)
	a.disc.panel = false
	a.setGroupChatsOpen(true)

	// 1. 外部计数、侧栏统计、Tab 标题、最左工作台角标与 Dock 角标全部把 PendingPerms 识别为等待态
	if q, _ := a.discCounts(); q != 1 {
		t.Fatalf("discCounts with PendingPerms=1: questions=%d, want 1", q)
	}
	if st := a.computeBotSidebarStats(a.disc.list, nil); st.questions != 1 {
		t.Fatalf("computeBotSidebarStats with PendingPerms=1: questions=%d, want 1", st.questions)
	}
	if _, waiting, active := a.discTabTitle(appL(), key); !waiting || !active {
		t.Fatalf("discTabTitle = (waiting=%v, active=%v), want (true, true)", waiting, active)
	}
	if a.workspacesBadge() == nil {
		t.Fatal("workspacesBadge returned nil despite discussion PendingPerms=1")
	}
	if got := a.badgeCount(); got != 1 {
		t.Fatalf("badgeCount with PendingPerms=1 = %d, want 1", got)
	}

	tt := newPreviewTesterSize(a, true, 1280, 760)
	settle(tt)

	// 展开态「机器人」分组头显示待处理计数徽标（位于左侧栏 X < 280）
	if r, ok := tt.Find("1"); !ok || r.X >= 280 {
		t.Fatalf("expected expanded bots header waiting count badge in sidebar (X<280), got ok=%v rect=%+v texts=%v", ok, r, tt.Texts())
	}
	if !tt.HasText("需要审批") {
		t.Fatalf("expected exec card header to show 需要审批 when pending perm exists; texts=%v", tt.Texts())
	}
	if tt.HasText("进行中") {
		t.Fatalf("exec card header should not show 进行中 while waiting for permission; texts=%v", tt.Texts())
	}
	// 单成员执行卡：成员名在卡片外上方只出现 1 次且位于审批卡之上（卡片内不再重复小头像与成员名）
	if n := countText(tt, "咖啡助手"); n != 1 {
		t.Fatalf("single-member exec card should render member name once above card, got %d copies; texts=%v", n, tt.Texts())
	}
	nameRect, okName := tt.Find("咖啡助手")
	permRect, okPerm := tt.Find("run_command")
	if !okName || !okPerm || nameRect.Y >= permRect.Y {
		t.Fatalf("expected single-member name above perm card (name=%+v ok=%v, perm=%+v ok=%v)", nameRect, okName, permRect, okPerm)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "01-pending-perm-visible.png")
	}

	// 1.5 多成员并行执行时，各自卡片内均展示对应成员名以区分
	a.disc.d.members = append(a.disc.d.members, discMember{
		ID: "mb_tester", Name: "测试员", Agent: "claude", Worker: "t_tester", TaskID: "k_tester",
	})
	a.disc.d.execs["x_tester"] = discExec{
		ID: "x_tester", Member: "mb_tester", Message: "m_u1", State: "running",
		Agent: "claude", Worker: "t_tester", TaskID: "k_tester", StartedAt: &now, CreatedAt: now.Add(-20 * time.Second),
	}
	a.markDirty()
	settle(tt)
	if !tt.HasText("测试员") {
		t.Fatalf("multi-member exec cards should show each member name; texts=%v", tt.Texts())
	}
	delete(a.disc.d.execs, "x_tester")
	a.disc.d.members = a.disc.d.members[:1]

	// 2. 审批裁决清零后，外部等待计数、工作台角标与 Dock 角标恢复
	a.disc.list[0].PendingPerms = 0
	a.disc.d.perms = nil
	a.markDirty()
	settle(tt)
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "02-pending-perm-cleared.png")
	}
	if q, _ := a.discCounts(); q != 0 {
		t.Fatalf("discCounts after perm cleared: questions=%d, want 0", q)
	}
	if _, waiting, _ := a.discTabTitle(appL(), key); waiting {
		t.Fatal("discTabTitle should not report waiting after perm cleared")
	}
	if a.workspacesBadge() != nil {
		t.Fatal("workspacesBadge should be nil when no terminals and no waiting discussions")
	}
	if got := a.badgeCount(); got != 0 {
		t.Fatalf("badgeCount after perm cleared = %d, want 0", got)
	}
}
