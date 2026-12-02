package app

import (
	"os"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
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
	a.disc.list = []discSummary{{
		Key: "peer/d_mirror", Title: "跨主机联调", Mirror: true, ProjectName: "Alice Mac", Status: "active",
	}}
	a.disc.d = &discDetail{key: "peer/d_mirror", info: a.disc.list[0], md: map[string][]mdBlock{}}

	a.openDiscTab("peer/d_mirror")
	if a.selected != chatVirtualID {
		t.Fatalf("selected = %q, want %q", a.selected, chatVirtualID)
	}
	if vw := a.virtualChatWorkspace(); vw == nil || vw.ID != chatVirtualID {
		t.Fatalf("virtualChatWorkspace = %+v, want chatVirtualID", vw)
	}
	if got := a.activeDiscKey(); got != "peer/d_mirror" {
		t.Fatalf("activeDiscKey = %q, want peer/d_mirror", got)
	}
	tt := newPreviewTester(a, true)
	if !tt.HasText("跨主机联调") {
		t.Fatal("mirror group chat did not render in virtual workspace")
	}

	// 真实草稿工作区出现后，虚拟容器里的群聊 Tab 应平滑迁入
	a.chatDir = "/Users/x/Chat"
	a.projects = []project{{ID: "p-chat", Name: "Chat", Path: a.chatDir}}
	a.workspaces = []workspace{{ID: "w-chat", ProjectID: "p-chat", Kind: "main", Path: a.chatDir}}
	a.indexWorkspaces()
	a.migrateVirtualDiscTabs()
	if !slices.Equal(a.openDiscTabs["w-chat"], []string{"peer/d_mirror"}) {
		t.Fatalf("migrated openDiscTabs = %v", a.openDiscTabs)
	}
	if a.activeTerm["w-chat"] != discTabKey("peer/d_mirror") {
		t.Fatalf("migrated activeTerm = %q", a.activeTerm["w-chat"])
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

	// 当后台 worker 进入 waiting 状态时，自动透出展开避免审批卡点隐身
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

// TestGroupChatRightPanelMutualExclusion 验证群聊详情栏与工作区右侧文件栏双向互斥。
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

	// 在群聊 Tab 重新打开详情栏并渲染一帧，应自动关闭文件栏
	a.disc.panel = true
	tt := newPreviewTester(a, true)
	_ = tt
	if a.filesPanelOpen() {
		t.Fatal("opening group chat detail panel did not close files panel")
	}
}

// TestGroupChatOpenWorkerSplitsSideBySide 验证从群聊 Tab 点「打开终端」时，
// 若终端位于同一工作区且尚未分栏，自动在右侧旁栏分屏打开。
func TestGroupChatOpenWorkerSplitsSideBySide(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.openDiscTab("fp/d_1") // 宿主工作区 w5
	w := a.workspace("w5")
	w.Terminals = append(w.Terminals, terminalInfo{
		ID: "t_worker_split", WorkspaceID: "w5", Agent: "claude", Title: "Claude 方案", Running: true,
		DiscussionID: "fp/d_1", DiscussionTitle: "重做登录流程", MemberName: "Claude 方案",
	})
	a.syncColumns(w)
	if a.splitShown() {
		t.Fatal("expected single column before opening worker terminal")
	}

	a.openDiscWorkerTerminal("w5", "t_worker_split")
	a.syncColumns(w)
	if !a.splitShown() || len(a.cols) != 2 {
		t.Fatalf("expected side-by-side split, split=%v cols=%d", a.splitShown(), len(a.cols))
	}
	if a.colOf(discTabKey("fp/d_1")) == a.colOf("t_worker_split") {
		t.Fatalf("group chat tab and worker terminal should be in separate panes: cols=%+v", a.cols)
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
