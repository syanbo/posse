package app

import (
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestNavigationModulesAndNotices(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	a.disc.panel = false
	tt := newPreviewTester(a, true)
	if _, ok := tt.Find("feat-login"); !ok {
		t.Fatal("workspace tree missing in unified sidebar")
	}
	if _, ok := tt.Find("机器人"); !ok {
		t.Fatal("bots section missing in sidebar")
	}
	a.err = "navigation test error"
	tt.Key(ui.Cmd, ui.KeyB)
	settle(tt)
	for _, label := range []string{"工作台", "机器人", "navigation test error"} {
		if _, ok := tt.Find(label); !ok {
			t.Fatalf("%q missing with sidebar closed", label)
		}
	}
	if _, ok := tt.Find("feat-login"); ok {
		t.Fatal("sidebar still shown")
	}
	if err := tt.Click("技能"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if a.sidebarSlot() {
		t.Fatal("unrelated sidebar shown on settings page")
	}
	if err := tt.Click("工作台"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !a.state.SidebarHidden {
		t.Fatal("module switch changed sidebar preference")
	}
}

func TestChatSidebarArrowKeys(t *testing.T) {
	a := previewApp(t)
	a.chatDir = a.workspaces[0].Path
	a.selected = a.workspaces[0].ID
	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 300, 760)
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Codex"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.activeTerm[a.selected] != "t2" {
		t.Fatal("chat session was not selected")
	}
	i := a.navCur
	if i < 0 || i+1 >= len(a.navOrder) {
		t.Fatal("chat fixture has no next session")
	}
	want := a.navOrder[i+1].term
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if a.activeTerm[a.selected] != want {
		t.Fatalf("down selected %q, want %q", a.activeTerm[a.selected], want)
	}
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if a.activeTerm[a.selected] != "t2" {
		t.Fatal("up did not return to previous chat session")
	}
}

func TestNavigationConnectionErrorWithoutSidebar(t *testing.T) {
	a := previewApp(t)
	a.selected, a.loaded, a.err = settingsBoardID, false, "offline"
	tt := newPreviewTester(a, true)
	if !tt.HasText("offline") {
		t.Fatal("connection error hidden outside workspace module")
	}
}

func TestScheduleListVirtualized(t *testing.T) {
	a := previewApp(t)
	now := time.Now()
	a.sched.list = nil
	for i := range 80 {
		var s scheduleInfo
		s.ID = fmt.Sprintf("bulk-%03d", i)
		s.Name = fmt.Sprintf("bulk-sched-%03d", i)
		s.Expr = "0 9 * * *"
		s.Agent = "codex"
		s.CreatedAt = now.Add(-time.Duration(i) * time.Minute)
		s.WorkspaceName = "Apps/main"
		a.sched.list = append(a.sched.list, s)
	}
	a.selected, a.sched.home = taskBoardID, true
	tt := newPreviewTesterSize(a, true, 900, 700)
	if _, ok := tt.Find("bulk-sched-000"); !ok {
		t.Fatal("first schedule missing")
	}
	if _, ok := tt.Find("bulk-sched-079"); ok {
		t.Fatal("offscreen schedule was built")
	}
}

func TestPreviewNavigation(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("preview directory required")
	}
	for _, dark := range []bool{true, false} {
		suffix := map[bool]string{true: "dark", false: "light"}[dark]
		a := previewApp(t)
		a.state.TopTiles = []string{"w1", historyBoardID, "w6"}
		savePNG(t, newPreviewTester(a, dark), "navigation-workspaces-"+suffix+".png")
		b := previewApp(t)
		previewDiscussion(b)
		b.disc.panel, b.disc.quote = false, ""
		savePNG(t, newPreviewTester(b, dark), "navigation-discussions-"+suffix+".png")
		b.state.SidebarHidden = true
		b.err = "Connection interrupted"
		savePNG(t, newPreviewTester(b, dark), "navigation-hidden-"+suffix+".png")
		narrow := previewApp(t)
		previewDiscussion(narrow)
		savePNG(t, newPreviewTesterSize(narrow, dark, 900, 560), "navigation-narrow-"+suffix+".png")
		chat := previewApp(t)
		chat.chatDir = chat.workspaces[0].Path
		chat.selected = chat.workspaces[0].ID
		savePNG(t, newPreviewTester(chat, dark), "navigation-chat-"+suffix+".png")
	}
}

// 从没有侧栏的页面切回工作区，侧栏下一帧就整个在，不滑进来；点开关收起才走动画。
func TestModuleSwitchSidebarNoSlide(t *testing.T) {
	a := previewApp(t)
	tt := newPreviewTester(a, true)
	// 切到无侧栏板位（previewBoardID）验证切回工作台时不走滑入动画。
	a.selected = previewBoardID
	a.markDirty()
	settle(tt)
	if a.sidebarShown != 0 {
		t.Fatalf("sidebar shown on sidebarless board: %v", a.sidebarShown)
	}
	if err := tt.Click("工作台"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.sidebarShown != 1 {
		t.Fatalf("sidebar slid in after module switch: %v", a.sidebarShown)
	}
	tt.Key(ui.Cmd, ui.KeyB)
	tt.Frame()
	pass(tt, 50*time.Millisecond)
	if a.sidebarShown <= 0 || a.sidebarShown >= 1 {
		t.Fatalf("toggle no longer animates: %v", a.sidebarShown)
	}
}

// 定时任务、历史和工作区一样有模块侧栏：列表在侧栏里，开关能收起，切过去不滑动。
func TestTaskAndHistorySidebar(t *testing.T) {
	a := previewApp(t)
	tt := newPreviewTester(a, true)
	for _, page := range []string{"定时任务", "历史"} {
		if err := tt.Click(page); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if !a.sidebarSlot() || a.sidebarShown != 1 {
			t.Fatalf("%s: sidebar not shown at once: slot=%v shown=%v", page, a.sidebarSlot(), a.sidebarShown)
		}
		settle(tt)
	}
	if _, ok := tt.Find("会话列表"); !ok {
		t.Fatal("history list not in sidebar")
	}
	tt.Key(ui.Cmd, ui.KeyB)
	settle(tt)
	if a.sidebarSlot() {
		t.Fatal("history sidebar did not collapse")
	}
	if _, ok := tt.Find("会话列表"); ok {
		t.Fatal("history list still shown with sidebar collapsed")
	}
	// 收着时按搜索键先展开侧栏
	tt.Key(ui.Cmd, ui.KeyF)
	settle(tt)
	if a.state.SidebarHidden || !a.sidebarSlot() {
		t.Fatal("search shortcut did not open sidebar")
	}
}

// 草稿置顶在工作区项目列表最上方，不再在下方项目树重复列出；切换到「运行中」时草稿会话一并列出。
func TestChatPinnedAtTopAndIncludedInRunning(t *testing.T) {
	a := previewApp(t)
	for i := range a.workspaces {
		if a.workspaces[i].ID == "w2" {
			a.workspaces[i].Terminals = []terminalInfo{{ID: "t-draft", Agent: "claude", Title: "整理草稿方案", Running: true, AgentState: state("working")}}
		}
	}
	a.selected = a.workspaces[0].ID
	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.sidebar() })
		})
	}, 300, 1200)
	tt.Frame()
	if !tt.HasText("Apps") {
		t.Fatal("fixture project missing")
	}
	if !tt.HasText("Chat") {
		t.Fatal("chat project should be listed as regular project before chat dir matches")
	}
	a.chatDir = "/Users/x/Chat"
	a.markDirty()
	tt.Frame()
	if tt.HasText("Chat") {
		t.Fatal("chat project still duplicated under old name in workspace tree")
	}
	draftRect, ok := tt.Find("草稿")
	if !ok {
		t.Fatal("pinned Drafts row missing at top of project tree")
	}
	appsRect, ok := tt.Find("Apps")
	if !ok {
		t.Fatal("Apps project missing")
	}
	if !(draftRect.Y < appsRect.Y) {
		t.Fatalf("expected 草稿 pinned above Apps: draft=%v apps=%v", draftRect, appsRect)
	}
	a.state.SidebarGroup = sidebarByStatus
	a.runOrder = nil
	a.markDirty()
	tt.Frame()
	foundChatSession := false
	for _, w := range a.workspaces {
		if w.ID == "w2" {
			for _, term := range w.Terminals {
				if term.Agent != "" && term.Title != "" && tt.HasText(term.Title) {
					foundChatSession = true
				}
			}
		}
	}
	if !foundChatSession || !tt.HasText("草稿") {
		t.Fatal("draft session or its 草稿 label missing in running view")
	}
	a.selected = "w2"
	a.markDirty()
	tt.Frame()
	if !a.isChat(a.selected) {
		t.Fatal("chat workspace not recognized")
	}
}

// 手机页已迁入独立设置窗口：全局导航栏不再有独立「手机」磁贴，有手机在线时状态改在底栏呈现。
func TestMobileMovedFromNavigationToStatusBar(t *testing.T) {
	a := previewApp(t)
	a.daemon.MobileOnline = []string{"iPhone 12 Pro", "Pixel"}
	tt := newPreviewTester(a, true)

	if _, ok := tt.Find("手机"); ok {
		t.Fatal("mobile tile should not exist in global navigation")
	}
	chip, ok := tt.Find("iPhone 12 Pro、Pixel 正连着")
	if !ok {
		t.Fatal("mobile status chip missing from status bar")
	}
	if !tt.HasText("2 台手机") {
		t.Fatalf("expected multi-phone count in status bar chip, got %v", tt.Texts())
	}
	if chip.Y < 500 {
		t.Fatalf("expected mobile status chip in bottom status bar, got %v", chip)
	}
}

// 全局导航栏拖动排序：无缝热区落在磁贴间隙也能生效，跨分组不交换，远端主机磁贴同样支持无缝排序。
func TestNavigationDragReorderAndGaplessDrop(t *testing.T) {
	a := previewApp(t)
	a.home = newTestHome(t)
	h1Cfg, h2Cfg := remoteTestHost("h1"), remoteTestHost("h2")
	h1Cfg.Name, h2Cfg.Name = "Alpha", "Beta"
	writeHostMenuConfig(t, a, h1Cfg, h2Cfg)
	a.loadHostMenu()
	tt := newPreviewTester(a, true)

	drag := func(fromX, fromY, toX, toY float32) {
		tt.Press(ui.Point{X: fromX, Y: fromY}, 0)
		tt.Frame()
		tt.MoveTo(ui.Point{X: fromX, Y: fromY + 8})
		tt.Frame()
		tt.MoveTo(ui.Point{X: toX, Y: toY})
		tt.Frame()
		tt.Release(ui.Point{X: toX, Y: toY})
		tt.Frame()
	}

	// 1. 主分组内向下拖：把「定时任务」拖到「历史」下方 2px 的边缘里，应成功换位
	task, ok := tt.Find("定时任务")
	if !ok {
		t.Fatal("schedule tile missing")
	}
	hist, ok := tt.Find("历史")
	if !ok {
		t.Fatal("history tile missing")
	}
	drag(task.X+task.W/2, task.Y+task.H/2, hist.X+hist.W/2, hist.Y+hist.H+2)
	wantMain := []string{historyBoardID, taskBoardID, rolesBoardID, skillsBoardID}
	if !slices.Equal(a.state.NavigationOrder, wantMain) {
		t.Fatalf("after gap drop NavigationOrder = %v, want %v", a.state.NavigationOrder, wantMain)
	}

	// 1b. 主分组内向上拖：把「定时任务」拖回「历史」上，不能在同帧重复构建目标或排错，且渲染位置立刻生效
	task, _ = tt.Find("定时任务")
	hist, _ = tt.Find("历史")
	drag(task.X+task.W/2, task.Y+task.H/2, hist.X+hist.W/2, hist.Y-2)
	wantMainUp := []string{taskBoardID, historyBoardID, rolesBoardID, skillsBoardID}
	if !slices.Equal(a.state.NavigationOrder, wantMainUp) {
		t.Fatalf("after upward drop NavigationOrder = %v, want %v", a.state.NavigationOrder, wantMainUp)
	}
	taskAfter, _ := tt.Find("定时任务")
	histAfter, _ := tt.Find("历史")
	if !(taskAfter.Y < histAfter.Y) {
		t.Fatalf("after upward drop expected 定时任务 above 历史: task=%v hist=%v", taskAfter, histAfter)
	}

	// 2. 跨分组（主分组拖到次级分组「技能」）：不应改变顺序
	task, _ = tt.Find("定时任务")
	skills, ok := tt.Find("技能")
	if !ok {
		t.Fatal("skills tile missing")
	}
	drag(task.X+task.W/2, task.Y+task.H/2, skills.X+skills.W/2, skills.Y+skills.H/2)
	if !slices.Equal(a.state.NavigationOrder, wantMainUp) {
		t.Fatalf("cross-group drop mutated NavigationOrder = %v, want %v", a.state.NavigationOrder, wantMainUp)
	}

	// 3. 次级分组内向下拖再向上拖：先换为 [skills, roles]，再拖回 [roles, skills]
	roles, ok := tt.Find("机器人")
	if !ok {
		t.Fatal("bots tile missing")
	}
	skills, _ = tt.Find("技能")
	drag(roles.X+roles.W/2, roles.Y+roles.H/2, skills.X+skills.W/2, skills.Y+skills.H+2)
	wantSecondary := []string{taskBoardID, historyBoardID, skillsBoardID, rolesBoardID}
	if !slices.Equal(a.state.NavigationOrder, wantSecondary) {
		t.Fatalf("after secondary gap drop NavigationOrder = %v, want %v", a.state.NavigationOrder, wantSecondary)
	}
	roles, _ = tt.Find("机器人")
	skills, _ = tt.Find("技能")
	drag(roles.X+roles.W/2, roles.Y+roles.H/2, skills.X+skills.W/2, skills.Y-2)
	if !slices.Equal(a.state.NavigationOrder, wantMainUp) {
		t.Fatalf("after secondary upward drop NavigationOrder = %v, want %v", a.state.NavigationOrder, wantMainUp)
	}

	// 4. 远端主机磁贴：向下拖再向上拖，应更新 HostOrder 与实际位置
	h1, ok := tt.Find("Alpha")
	if !ok {
		t.Fatal("Alpha host tile missing")
	}
	h2, ok := tt.Find("Beta")
	if !ok {
		t.Fatal("Beta host tile missing")
	}
	drag(h1.X+h1.W/2, h1.Y+h1.H/2, h2.X+h2.W/2, h2.Y-2)
	if !slices.Equal(a.state.HostOrder, []string{"h2", "h1"}) {
		t.Fatalf("after host gap drop HostOrder = %v, want [h2 h1]", a.state.HostOrder)
	}
	h1, _ = tt.Find("Alpha")
	h2, _ = tt.Find("Beta")
	drag(h1.X+h1.W/2, h1.Y+h1.H/2, h2.X+h2.W/2, h2.Y+h2.H/2)
	if !slices.Equal(a.state.HostOrder, []string{"h1", "h2"}) {
		t.Fatalf("after host upward drop HostOrder = %v, want [h1 h2]", a.state.HostOrder)
	}
}

// 侧栏与右侧文件栏收起/展开时，外层槽宽连续变化（无空洞跳变）、顶部开关平滑跟随停驻，
// 动画途中冻结终端 PTY Resize，落定后恢复。
func TestSidebarContinuousSlideAndDeferredTerminalResize(t *testing.T) {
	a := previewApp(t)
	tt := newPreviewTester(a, true)

	fullSide := a.sidebarWidth() + 1
	openBtn, ok := tt.Find(a.withKey("收起侧栏", "toggleSidebar"))
	if !ok {
		t.Fatal("open sidebar toggle missing")
	}
	if a.sidebarSlotW != fullSide || a.paneResizeDeferred() {
		t.Fatalf("initial sidebar slotW=%v full=%v deferred=%v", a.sidebarSlotW, fullSide, a.paneResizeDeferred())
	}

	tt.Key(ui.Cmd, ui.KeyB)
	tt.Frame()
	tt.Advance(70 * time.Millisecond)
	midW := a.sidebarSlotW
	if midW <= 0 || midW >= fullSide {
		t.Fatalf("sidebar slot width did not shrink continuously: mid=%v full=%v", midW, fullSide)
	}
	if !a.paneResizeDeferred() {
		t.Fatal("terminal resize not deferred during sidebar collapse")
	}
	midBtn, ok := tt.Find(a.withKey("展开侧栏", "toggleSidebar"))
	if !ok {
		t.Fatal("sidebar toggle disappeared mid-animation")
	}
	if midBtn.X >= openBtn.X {
		t.Fatalf("sidebar toggle did not glide left: open=%v mid=%v", openBtn.X, midBtn.X)
	}

	settle(tt)
	if a.sidebarSlotW != 0 || a.paneResizeDeferred() {
		t.Fatalf("collapsed sidebar slotW=%v deferred=%v", a.sidebarSlotW, a.paneResizeDeferred())
	}
	closedBtn, ok := tt.Find(a.withKey("展开侧栏", "toggleSidebar"))
	if !ok {
		t.Fatal("collapsed sidebar toggle missing")
	}
	if closedBtn.X > midBtn.X {
		t.Fatalf("sidebar toggle jumped backwards: mid=%v closed=%v", midBtn.X, closedBtn.X)
	}

	// 右侧文件栏开关始终固定在右上角，动画期间槽宽连续变化并冻结终端 Resize
	filesBtnLabel := a.withKey("文件栏", "filesPanel")
	beforeFilesBtn, ok := tt.Find(filesBtnLabel)
	if !ok {
		t.Fatal("files panel toggle missing")
	}
	a.openFilesPanel(a.workspace(a.selected), sideFiles)
	tt.Frame()
	tt.Advance(70 * time.Millisecond)
	fullFiles := a.filesPanelWidth() + 1
	if a.filesPanelSlotW <= 0 || a.filesPanelSlotW >= fullFiles {
		t.Fatalf("files panel slot width did not grow continuously: mid=%v full=%v", a.filesPanelSlotW, fullFiles)
	}
	if !a.paneResizeDeferred() {
		t.Fatal("terminal resize not deferred during files panel open")
	}
	midFilesBtn, ok := tt.Find(filesBtnLabel)
	if !ok || midFilesBtn.X != beforeFilesBtn.X {
		t.Fatalf("files panel toggle moved mid-animation: before=%v mid=%v ok=%v", beforeFilesBtn.X, midFilesBtn.X, ok)
	}
	settle(tt)
	if a.filesPanelSlotW != fullFiles || a.paneResizeDeferred() {
		t.Fatalf("opened files panel slotW=%v full=%v deferred=%v", a.filesPanelSlotW, fullFiles, a.paneResizeDeferred())
	}
	afterFilesBtn, ok := tt.Find(filesBtnLabel)
	if !ok || afterFilesBtn.X != beforeFilesBtn.X {
		t.Fatalf("files panel toggle shifted after open: before=%v after=%v ok=%v", beforeFilesBtn.X, afterFilesBtn.X, ok)
	}
}
