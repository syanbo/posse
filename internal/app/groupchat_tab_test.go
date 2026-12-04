package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/rpc"
	"posse/internal/store"
)

// TestGroupChatSidebarPlacementAndTabLifecycle 验证群聊独立单顶栏主视图核心行为：
// 1. 「群聊」置顶在工作区侧栏「草稿」下方、「项目」上方，全局导航栏无「讨论」磁贴；
// 2. 点击群聊打开独立单顶栏视图（selected = disc:<key>），不混入工作区标签栏与 paneIDs；
// 3. ⌘W / closeTab 关闭群聊视图而不归档，并切回之前所在的工作区与终端。
func TestGroupChatSidebarPlacementAndTabLifecycle(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.chatDir = "/Users/x/Chat"
	a.selected = a.workspaces[0].ID
	a.disc.panel = false

	tt := newPreviewTester(a, true)

	// 全局导航栏已用「角色」替代原「讨论」
	if _, ok := tt.Find("讨论"); ok {
		t.Fatal("legacy discussions tile still shown in global navigation")
	}
	if _, ok := tt.Find("角色"); !ok {
		t.Fatal("roles tile missing in global navigation")
	}

	// 工作区侧栏中：草稿 < 群聊 < 项目（Apps）
	draftRect, ok := tt.Find("草稿")
	if !ok {
		t.Fatal("drafts row missing")
	}
	gcRect, ok := tt.Find("群聊")
	if !ok {
		t.Fatal("group chats section missing")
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
	if len(a.openDiscTabs) != 0 {
		t.Fatalf("openDiscTabs = %v, want empty (group chat must not mix into workspace tabs)", a.openDiscTabs)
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
	// 侧栏群聊行（行标签 + 文字）2 份 + 主区单顶栏 1 份，共 3 份（若存在双顶栏则是 4 份）
	if titles != 3 {
		t.Fatalf("found %d copies of title in window, want 3 (sidebar row + single header)", titles)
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

// TestGroupChatWorkersFoldAndWaitingReveal 验证项目侧栏默认折叠群聊后台 worker 终端、
// 固定项留在常规区、waiting 或选中时自动展开，且终端顶部显示回跳条并支持一键跳回群聊。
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

	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.sidebar(c) })
	}, 320, 900)
	settle(tt)

	// 默认状态：常规会话与已固定项可见；后台群聊终端折叠在「群聊终端 (1)」里
	if !tt.HasText("常规开发会话") || !tt.HasText("固定群聊终端") {
		t.Fatal("regular or pinned session missing")
	}
	if !tt.HasText("群聊后台终端 (1)") {
		t.Fatal("collapsed group chat workers header missing")
	}
	if tt.HasText("群聊后台执行") {
		t.Fatal("non-waiting group chat worker should be collapsed by default")
	}

	// 当后台 worker 进入 waiting 状态时，边沿自动透出展开避免审批卡点隐身
	for i := range a.workspaces {
		if a.workspaces[i].ID == "w1" {
			a.workspaces[i].Terminals[1].AgentState = state("waiting")
		}
	}
	a.indexWorkspaces()
	settle(tt)
	if !tt.HasText("群聊后台执行") {
		t.Fatal("waiting group chat worker did not auto-expand")
	}
	// 自动展开后用户仍应可以手动点击折叠收起，不再变成点不动的假开关
	if err := tt.Click("群聊后台终端 (1)"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if tt.HasText("群聊后台执行") {
		t.Fatal("clicking collapsed header did not fold waiting group chat workers")
	}

	// 测试终端顶部托管条与一键「打开群聊」跳转
	term := a.workspaces[0].Terminals[1]
	barTester := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.discTerminalBar(c, &a.workspaces[0], term) })
	}, 800, 120)
	settle(barTester)
	if !barTester.HasText("由群聊「重做登录流程」（Codex 审查）托管") {
		t.Fatal("hosted terminal bar text missing")
	}
	if err := barTester.Click("打开群聊"); err != nil {
		t.Fatal(err)
	}
	settle(barTester)
	if a.activeDiscKey() != "fp/d_1" {
		t.Fatalf("clicking 打开群聊 did not focus discussion tab, got %q", a.activeDiscKey())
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
	if !tt.HasText("搜索这个讨论") {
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
	if !a.disc.panel || a.state.DiscPanelHidden || !tt.HasText("搜索这个讨论") {
		t.Fatalf("opening group chat detail panel failed: panel=%v hidden=%v", a.disc.panel, a.state.DiscPanelHidden)
	}
	if !a.state.FilesPanels[w.ProjectID] {
		t.Fatal("viewing group chat unexpectedly cleared workspace FilesPanels state")
	}
}

// TestGroupChatOpenWorkerSplitsSideBySide 验证从群聊点「打开终端」时直接切到目标后台 worker 终端，不强行分屏。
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
	if a.selected != "w5" || a.activeTerm["w5"] != "t_worker_split_1" {
		t.Fatalf("openDiscWorkerTerminal selected=%q activeTerm=%q, want w5 / t_worker_split_1", a.selected, a.activeTerm["w5"])
	}
	if a.splitShown() {
		t.Fatal("opening worker terminal from group chat should not force split view")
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
	// 重新打开群聊 Tab，并验证「运行中」过滤下侧栏依然展示「群聊」
	a.openDiscTab("fp/d_1")
	a.state.SidebarGroup = sidebarByStatus
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.sidebar(c) })
	}, 320, 900)
	settle(tt)
	if !tt.HasText("群聊") || !tt.HasText("重做登录流程") {
		t.Fatal("group chats section missing in running sidebar filter mode")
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
	a.roles.list = []store.Role{
		{ID: "r_sec", Name: "安全审计", Description: "只读安全检查", Agent: "codex", Permission: store.RolePermReadOnly, Color: 2},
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
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.sidebar(c) })
	}, 320, 900)
	settle(tt)
	larkRect, ok := tt.Find("飞书")
	if !ok {
		t.Fatal("structured Feishu icon missing on group chat sidebar row")
	}
	if larkRect.W != smallIcon() || larkRect.H != smallIcon() {
		t.Fatalf("Feishu badge should render as smallIcon square: got %gx%g, want %gx%g", larkRect.W, larkRect.H, smallIcon(), smallIcon())
	}
	headRect, ok := tt.Find("群聊")
	if !ok {
		t.Fatal("group chats header missing")
	}
	cardRect, ok := tt.Find(a.disc.list[0].Title)
	if !ok {
		t.Fatal("group chat card missing")
	}
	if got, want := cardRect.X, headRect.X+navIndent; got != want {
		t.Fatalf("group chat card X = %g, want %g (head=%g + navIndent=%d)", got, want, headRect.X, navIndent)
	}
	if got, want := cardRect.X+cardRect.W, headRect.X+headRect.W; got != want {
		t.Fatalf("group chat card right edge = %g, want %g", got, want)
	}
	archRect, ok := tt.Find("已归档 (1)")
	if !ok {
		t.Fatal("archived group chats toggle missing")
	}
	if got, want := archRect.X, headRect.X+navIndent+navPad; got != want {
		t.Fatalf("archived label X = %g, want %g (aligned with group chat card text)", got, want)
	}
	workersRect, ok := tt.Find("群聊后台终端 (1)")
	if !ok {
		t.Fatal("group chat background workers row missing")
	}
	if got, want := workersRect.X, headRect.X+navIndent+navPad+smallIcon()+8; got != want {
		t.Fatalf("group chat workers label X = %g, want %g (aligned with session titles)", got, want)
	}
}

// TestDiscWorkersCollapsedStatusBadge 验证收起的「群聊后台终端」汇总展示未读/运行/待处理标识，
// 展开后由各终端行自行显示，不重复挂在折叠行尾。
func TestDiscWorkersCollapsedStatusBadge(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	// 只留一个工作区与单个后台终端，避免其他会话的「已完成/待处理」干扰断言
	a.projects = a.projects[:1]
	a.workspaces = []workspace{{
		ID: "w1", ProjectID: a.projects[0].ID, Name: "main", Label: a.projects[0].Name + "/main", Kind: "main", Path: "/Users/x/Apps",
		Terminals: []terminalInfo{
			{ID: "t_reg", WorkspaceID: "w1", Agent: "claude", Title: "常规会话", Running: true, AgentState: state("idle")},
			{ID: "t_gc_u", WorkspaceID: "w1", Agent: "codex", Title: "Codex 审查", Running: true, Unread: true, AgentState: state("idle"), DiscussionID: "fp/d_1"},
		},
	}}
	a.indexWorkspaces()
	a.selected = "w1"
	a.activeTerm["w1"] = "t_reg"
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.sidebar(c) })
	}, 320, 600)
	settle(tt)
	if !tt.HasText("群聊后台终端 (1)") || !tt.HasText("已完成") {
		t.Fatalf("collapsed workers row should surface unread done badge: %v", tt.Texts())
	}

	// 展开后折叠行尾不再重复，改由子行显示；手动收起带 waiting 的后台终端仍保留「待处理」标识
	if err := tt.Click("群聊后台终端 (1)"); err != nil {
		t.Fatalf("expand workers group: %v", err)
	}
	settle(tt)
	if !tt.HasText("Codex 审查") {
		t.Fatalf("expanded worker missing: %v", tt.Texts())
	}
	a.workspaces[0].Terminals[1].AgentState = state("waiting")
	a.workspaces[0].Terminals[1].Unread = false
	a.indexWorkspaces()
	open := false
	a.discWorkersOpen["w1"] = &open
	a.discWorkersAuto["w1"] = true
	settle(tt)
	if !tt.HasText("待处理") {
		t.Fatalf("manually collapsed waiting worker should keep pending badge: %v", tt.Texts())
	}
}

// TestNewDiscussionWorktreeMode 验证「新建讨论」弹窗支持为 Git 项目切换「新建 worktree」：
// 1. Git 项目展示「已有工作区 / 新建 worktree」分段切换，非 Git 项目隐藏并回落到已有工作区；
// 2. 切到「新建 worktree」提交时向 discussion.create 发送 worktree 与 clientId，不附带旧工作区 ID；
// 3. RPC 失败时保留弹窗与已填内容，成功后关闭弹窗并打开新讨论。
func TestNewDiscussionWorktreeMode(t *testing.T) {
	a := previewApp(t)
	previewDiscussion(a)
	var mu sync.Mutex
	var gotParams map[string]any
	failNext := true
	done := make(chan struct{}, 2)
	srv := rpc.NewServer()
	srv.Handle("discussion.create", func(_ context.Context, raw json.RawMessage) (any, error) {
		mu.Lock()
		gotParams = nil
		_ = json.Unmarshal(raw, &gotParams)
		shouldFail := failNext
		failNext = false
		mu.Unlock()
		defer func() { done <- struct{}{} }()
		if shouldFail {
			return nil, fmt.Errorf("worktree already exists")
		}
		return discSummary{Key: "fp/d_new", Title: "登录改造", Status: "active", ProjectID: "p1", ProjectName: "Apps", WorkspaceID: "w_new"}, nil
	})
	srv.Handle("discussion.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"seq": 1, "items": a.disc.list}, nil
	})
	srv.Handle("discussion.show", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"discussion": discSummary{Key: "fp/d_new", Title: "登录改造", Status: "active", ProjectID: "p1", ProjectName: "Apps", WorkspaceID: "w_new"}}, nil
	})
	a.c = &client.Client{Socket: startAppTestRPC(t, srv)}
	a.projects[0].Kind = "git"
	a.lastWS = "w1" // Apps
	a.openNewDiscussion()
	a.disc.newTitle = "登录改造"
	a.disc.newWorktree = "feat/login"

	tt := newTester(func(c *ui.Context) {
		a.runPending()
		ui.Box(c).Fill().Children(func() { a.newDiscussionDialog(c) })
	}, 640, 560)
	settle(tt)
	if !tt.HasText("已有工作区") || !tt.HasText("新建 worktree") {
		t.Fatalf("git project should show worktree mode switch: %v", tt.Texts())
	}
	if err := tt.Click("新建 worktree"); err != nil {
		t.Fatalf("click new worktree tab: %v", err)
	}
	settle(tt)
	if a.disc.newMode != 1 {
		t.Fatalf("newMode = %d, want 1", a.disc.newMode)
	}

	// 第一次提交失败：弹窗保持打开、内容不丢失且允许重试
	if err := tt.Click("创建"); err != nil {
		t.Fatalf("click create (first): %v", err)
	}
	<-done
	until(t, tt, "busy cleared after error", func() bool { return !a.disc.newBusy })
	if !a.disc.newOpen || a.disc.newTitle != "登录改造" {
		t.Fatalf("failed create should keep modal open and editable: open=%v busy=%v title=%q", a.disc.newOpen, a.disc.newBusy, a.disc.newTitle)
	}
	mu.Lock()
	paramsCopy := gotParams
	mu.Unlock()
	if paramsCopy["worktree"] != "feat/login" || paramsCopy["workspace"] != nil || paramsCopy["clientId"] == "" {
		t.Fatalf("unexpected discussion.create params: %+v", paramsCopy)
	}

	// 第二次提交成功：关闭弹窗并切到新讨论
	if err := tt.Click("创建"); err != nil {
		t.Fatalf("click create (retry): %v", err)
	}
	<-done
	until(t, tt, "modal closed after success", func() bool { return !a.disc.newOpen })
	if a.disc.newBusy || a.activeDiscKey() != "fp/d_new" {
		t.Fatalf("successful create state unexpected: open=%v busy=%v active=%q", a.disc.newOpen, a.disc.newBusy, a.activeDiscKey())
	}

	// 非 Git 项目隐藏切换并重置 newMode
	a.projects[0].Kind = "folder"
	a.openNewDiscussion()
	a.disc.newProj = a.projects[0].Name
	a.disc.newMode = 1
	settle(tt)
	if _, found := tt.Find("新建 worktree"); a.disc.newMode != 0 || found {
		t.Fatalf("non-git project must hide worktree switch: mode=%d found=%v texts=%v", a.disc.newMode, found, tt.Texts())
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
	dA.scroll.Y = 120
	dA.follow = false

	// 切到 B 并设置 B 自己的接收者与草稿
	a.openDiscTab("fp/d_2")
	a.disc.text = "B 的草稿"
	a.disc.targets = []string{"mb_b1"}

	// 同屏渲染左格 A（非焦点）与右格 B（焦点）
	tt := newTester(func(c *ui.Context) {
		ui.Row(c).Fill().Children(func() {
			ui.Column(c.Key("pane-a")).Grow(1).Basis(0).FillHeight().Children(func() { a.discDetailView(c, dA, true) })
			ui.Column(c.Key("pane-b")).Grow(1).Basis(0).FillHeight().Children(func() { a.discDetailView(c, dB, true) })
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
	if a.disc.text != "A 的草稿" || dA.scroll.Y != 120 || dA.follow {
		t.Fatalf("switching back to A lost draft or scroll position: text=%q scrollY=%v follow=%v", a.disc.text, dA.scroll.Y, dA.follow)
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

		// 场景 1b：新建讨论弹窗（Git 项目切到「新建 worktree」模式）
		nd := previewApp(t)
		offlineClient(t, nd)
		previewDiscussion(nd)
		nd.lastWS = "w5" // Skill（Git 项目）
		nd.openNewDiscussion()
		nd.disc.newTitle = "重做登录流程"
		nd.disc.newMode = 1
		nd.disc.newWorktree = "feat/redesign-login"
		savePNG(t, newPreviewTesterSize(nd, dark, 720, 620), "groupchat-new-worktree-"+suffix+".png")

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
	home := t.TempDir()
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
	rt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { remote.discTerminalBar(c, nil, remoteTerm) })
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
	nt := newTester(func(c *ui.Context) {
		a2.build(c)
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

	// 6. 详情栏成员行「更多」菜单在指针移到菜单项后仍保持打开
	a3 := previewApp(t)
	offlineClient(t, a3)
	previewDiscussion(a3)
	a3.openDiscTab("fp/d_1")
	a3.disc.panel = true
	mt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a3.discPanel(c, a3.disc.d, false) })
	}, 280, 760)
	settle(mt)
	memRect, ok := mt.Find("Codex 审查")
	if !ok {
		t.Fatal("member row not found in detail panel")
	}
	mt.Move(memRect.X+memRect.W/2, memRect.Y+memRect.H/2)
	settle(mt)
	memMore, ok := mt.Find("更多")
	if !ok {
		t.Fatal("expected member more button on hover")
	}
	mt.ClickAt(memMore.X+memMore.W/2, memMore.Y+memMore.H/2)
	settle(mt)
	rmRect, ok := mt.Find("移除成员…")
	if !ok {
		t.Fatal("member more menu did not open")
	}
	// 指针移出成员行到菜单项上，菜单不得消失
	mt.Move(rmRect.X+rmRect.W/2, rmRect.Y+rmRect.H/2)
	settle(mt)
	if _, ok := mt.Find("移除成员…"); !ok {
		t.Fatal("member more menu vanished when moving pointer onto menu item")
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
		{Key: "fp/u1", Title: "群聊一", Status: "active", MsgSeq: 3, Members: 2, Last: lastMsg},
		{Key: "fp/u2", Title: "群聊二", Status: "active", MsgSeq: 5, Members: 2, Last: lastMsg},
		{Key: "fp/u3", Title: "群聊三", Status: "active", MsgSeq: 2, Members: 2, Last: lastMsg},
	}
	a.state.DiscRead = map[string]int64{}

	tt := newPreviewTesterSize(a, true, 320, 260)
	settle(tt)

	if _, ok := tt.Find("草稿"); !ok {
		t.Fatal("draft row missing in workspace sidebar")
	}
	if _, ok := tt.Find("群聊"); !ok {
		t.Fatal("group chat row missing in workspace sidebar")
	}
	draftCount, ok := tt.Find("2")
	if !ok {
		t.Fatal("draft running count '2' missing")
	}
	gcCount, ok := tt.Find("3")
	if !ok {
		t.Fatal("group chat unread count '3' missing")
	}
	if draftCount.X != gcCount.X || draftCount.W != gcCount.W || draftCount.H != gcCount.H {
		t.Fatalf("group chat count rect %v does not match draft count rect %v", gcCount, draftCount)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "groupchat-collapsed-count-dark.png")
	}
}
