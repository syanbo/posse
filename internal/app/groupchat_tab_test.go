package app

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/store"
)

// TestGroupChatSidebarPlacementAndTabLifecycle 验证阶段二核心行为：
// 1. 「群聊」置顶在工作区侧栏「草稿」下方、「项目」上方，全局导航栏无「讨论」磁贴；
// 2. 点击群聊打开宿主工作区的 disc: Tab，绝不把 disc: 交给 paneIDs（terminal.attach）；
// 3. ⌘W / closeTab 仅关闭群聊 Tab 而不归档，并切回相邻终端标签。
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

	// 点击群聊行：应切到其宿主工作区（ProjectID=p5 -> w5）并打开 disc: Tab
	if err := tt.Click("重做登录流程"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if a.selected != "w5" {
		t.Fatalf("selected = %q, want w5", a.selected)
	}
	if got := a.activeDiscKey(); got != "fp/d_1" {
		t.Fatalf("activeDiscKey = %q, want fp/d_1", got)
	}
	// paneIDs 绝不能包含 disc: 键
	w := a.workspace("w5")
	a.syncColumns(w)
	for i, id := range a.paneIDs(a.currentTerminal(w)) {
		if isDiscKey(id) {
			t.Fatalf("paneIDs[%d] = %q must not contain disc key", i, id)
		}
	}

	// 关闭群聊 Tab 仅收起视图，列表里的群聊仍为 active
	a.closeTab(appL())
	settle(tt)
	if a.activeDiscKey() != "" {
		t.Fatalf("after closeTab activeDiscKey = %q, want empty", a.activeDiscKey())
	}
	if len(a.openDiscTabs["w5"]) != 0 {
		t.Fatalf("openDiscTabs[w5] = %v, want empty", a.openDiscTabs["w5"])
	}
	if s := a.discussion("fp/d_1"); s == nil || s.Status != "active" {
		t.Fatalf("closing group chat tab unexpectedly mutated discussion: %+v", s)
	}
}

// TestGroupChatVirtualWorkspaceFallbackAndMigration 验证本机零项目 / Mirror 群聊可挂载到虚拟草稿容器，
// 待真实草稿工作区建立后平滑迁移并保留激活态。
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
	a.openDiscTab("peer/d_mirror2")
	if a.selected != chatVirtualID {
		t.Fatalf("selected = %q, want %q", a.selected, chatVirtualID)
	}
	vw := a.virtualChatWorkspace()
	if vw == nil || vw.ID != chatVirtualID {
		t.Fatalf("virtualChatWorkspace = %+v, want chatVirtualID", vw)
	}
	// 在虚拟草稿里把两个群聊做成左右分屏
	a.syncColumns(vw)
	a.moveTab(vw, discTabKey("peer/d_mirror2"), 0, sideRight)
	tt := newPreviewTester(a, true)
	if !tt.HasText("跨主机联调") || !tt.HasText("联调记录二") {
		t.Fatal("split mirror group chats did not both render in virtual workspace")
	}
	// 虚拟草稿哨兵绝不能写脏 LastWorkspace 或 Selected
	if a.state.LastWorkspace == chatVirtualID || a.state.Selected == chatVirtualID {
		t.Fatalf("virtual sentinel leaked to persisted state: selected=%q last=%q", a.state.Selected, a.state.LastWorkspace)
	}

	// 真实草稿工作区出现后，selected、openDiscTabs、activeTerm 与分栏布局 Panes 必须全部平滑迁入
	a.chatDir = "/Users/x/Chat"
	a.projects = []project{{ID: "p-chat", Name: "Chat", Path: a.chatDir}}
	a.workspaces = []workspace{{ID: "w-chat", ProjectID: "p-chat", Kind: "main", Path: a.chatDir}}
	a.indexWorkspaces()
	a.migrateVirtualDiscTabs()
	if a.selected != "w-chat" {
		t.Fatalf("migrated selected = %q, want w-chat", a.selected)
	}
	if !slices.Equal(a.openDiscTabs["w-chat"], []string{"peer/d_mirror", "peer/d_mirror2"}) {
		t.Fatalf("migrated openDiscTabs = %v", a.openDiscTabs)
	}
	if a.activeTerm["w-chat"] != discTabKey("peer/d_mirror2") {
		t.Fatalf("migrated activeTerm = %q", a.activeTerm["w-chat"])
	}
	if _, ok := a.state.Panes["w-chat"]; !ok {
		t.Fatal("migrated split Panes missing on real chat workspace")
	}
	if _, stale := a.state.Panes[chatVirtualID]; stale {
		t.Fatal("stale chatVirtualID Panes entry not cleaned up")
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

// TestGroupChatRightPanelMutualExclusion 验证群聊详情栏与工作区右侧文件栏双向互斥：
// 渲染期绝不偷改 ui.json 里的 FilesPanels，且纯只读兜底确保不会同屏双右栏；用户显式点击详情栏按钮才关闭文件栏。
func TestGroupChatRightPanelMutualExclusion(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.openDiscTab("fp/d_1")
	w := a.workspace(a.selected)
	a.disc.panel = true

	// 打开工作区右侧文件栏应自动关闭群聊详情栏
	a.setFilesPanel(w.ProjectID, true)
	if a.disc.panel {
		t.Fatal("opening files panel did not close group chat detail panel")
	}

	// 即便 b.panel 在外部状态为 true，渲染期也不得偷改持久化的 FilesPanels，且详情栏不与文件栏同屏出现
	a.disc.panel = true
	tt := newPreviewTester(a, true)
	if !a.filesPanelOpen() {
		t.Fatal("render pass unexpectedly persisted files panel closed")
	}
	// 显式点击群聊详情按钮（关→开）：重新打开时才关闭文件栏
	a.disc.panel = false
	settle(tt)
	if err := tt.Click("显示详情"); err != nil {
		t.Fatalf("click disc-panel failed: %v", err)
	}
	settle(tt)
	if !a.disc.panel || a.filesPanelOpen() {
		t.Fatalf("explicitly opening disc detail did not toggle cleanly: discPanel=%v filesOpen=%v", a.disc.panel, a.filesPanelOpen())
	}
}

// TestGroupChatOpenWorkerSplitsSideBySide 验证从群聊 Tab 点「打开终端」时：
// 即使工作区中已有多个终端与已打开文件，左栏仍保留当前群聊 Tab，右栏激活目标终端；Parked 终端回退普通打开。
func TestGroupChatOpenWorkerSplitsSideBySide(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.openDiscTab("fp/d_1") // 宿主工作区 w5
	w := a.workspace("w5")
	w.Terminals = append(w.Terminals,
		terminalInfo{
			ID: "t_worker_split_1", WorkspaceID: "w5", Agent: "claude", Title: "Claude 方案", Running: true,
			DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Claude 方案",
		},
		terminalInfo{
			ID: "t_worker_split_2", WorkspaceID: "w5", Agent: "codex", Title: "Codex 审查", Running: true,
			DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Codex 审查",
		},
		terminalInfo{
			ID: "t_worker_parked", WorkspaceID: "w5", Agent: "claude", Title: "休眠终端", Parked: true,
			DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "历史",
		},
	)
	// 同时挂一个已打开文件 Tab，验证左栏不会被文件或第二个终端顶掉
	fv := a.filesFor(w)
	fv.docs = []*fileDoc{{fileDocument: &fileDocument{path: w.Path + "/README.md", started: true}}}
	a.syncColumns(w)
	if a.splitShown() {
		t.Fatal("expected single column before opening worker terminal")
	}

	a.openDiscWorkerTerminal("w5", "t_worker_split_1")
	a.syncColumns(w)
	if !a.splitShown() || len(a.cols) != 2 {
		t.Fatalf("expected side-by-side split, split=%v cols=%d", a.splitShown(), len(a.cols))
	}
	if a.cols[0].active != discTabKey("fp/d_1") {
		t.Fatalf("left pane active = %q, want %q (group chat tab must stay visible)", a.cols[0].active, discTabKey("fp/d_1"))
	}
	if a.cols[1].active != "t_worker_split_1" {
		t.Fatalf("right pane active = %q, want t_worker_split_1", a.cols[1].active)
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
// 2. 侧栏群聊行根据结构化 s.Lark 显示「飞书」标牌，无需标题硬拼 [Feishu]。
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

	// 侧栏结构化飞书标牌渲染
	a.selected = a.workspaces[0].ID
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.sidebar(c) })
	}, 320, 900)
	settle(tt)
	if !tt.HasText("飞书") {
		t.Fatal("structured Feishu badge missing on group chat sidebar row")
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

		// 场景 1：工作区侧栏置顶「草稿 + 群聊」，项目下折叠群聊后台终端，右侧主区为群聊 Tab
		a := previewApp(t)
		offlineClient(t, a)
		previewDiscussion(a)
		a.chatDir = "/Users/x/Chat"
		for i := range a.workspaces {
			if a.workspaces[i].ID == "w5" {
				a.workspaces[i].Terminals = append(a.workspaces[i].Terminals, terminalInfo{
					ID: "t_gc_w5", WorkspaceID: "w5", Agent: "codex", Title: "Codex 审查", Running: true, AgentState: state("working"),
					DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Codex 审查",
				})
			}
		}
		a.indexWorkspaces()
		a.openDiscTab("fp/d_1")
		a.disc.panel = false
		savePNG(t, newPreviewTester(a, dark), "groupchat-workspace-"+suffix+".png")

		// 场景 2：同一工作区内「群聊 Tab | 后台终端（含顶部回跳条）」左右分屏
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
		b.disc.panel = false
		w5 := b.workspace("w5")
		b.syncColumns(w5)
		b.openDiscWorkerTerminal("w5", "t_gc_w5")
		b.panes[1] = &termView{id: "t_gc_w5", term: previewShell(t)}
		savePNG(t, newPreviewTester(b, dark), "groupchat-split-"+suffix+".png")
	}
}
