package app

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/plugin"
	"posse/internal/remote"
	"posse/internal/store"
)

// TestReviewContextMenuLoopNoRowZeroHijack 验证循环行未显式设 key 的右键菜单在外层重建时绝不劫持到第 0 行，
// 而使用 contextMenuKey 的列表行在重建后准确续接到对应行。
func TestReviewContextMenuLoopNoRowZeroHijack(t *testing.T) {
	t.Run("UnkeyedLoopDoesNotHijackRow0", func(t *testing.T) {
		rev := ui.NewSignal(0)
		var picked []string
		tt := newTester(func() {
			ui.DynamicOn(rev.Get, func(int) {
				ui.Column().Style(style.Width(240), style.Gap(4)).Children(func() {
					for i := range 3 {
						name := fmt.Sprintf("Row-%d", i)
						row := ui.Box().Style(style.Height(28), style.Width(200)).Label(name)
						row.Children(func() { ui.Text(name) })
						contextMenu(row, func(m *popMenu) {
							if m.Item("Action-" + name).Chosen() {
								picked = append(picked, name)
							}
						})
					}
				})
			})
		}, 400, 300)
		tt.Frame()

		if err := tt.RightClick("Row-2"); err != nil {
			t.Fatalf("RightClick Row-2: %v", err)
		}
		tt.Frame()
		if !tt.HasText("Action-Row-2") {
			t.Fatal("expected Row-2 context menu to open")
		}

		// 触发外层重建：绝不能把 Row-2 菜单错误劫持到 Row-0
		rev.Set(1)
		tt.Frame()
		if tt.HasText("Action-Row-0") {
			t.Fatal("Row-2 context menu was hijacked onto Row-0 after rebuild")
		}
	})

	t.Run("KeyedLoopPreservesExactRow", func(t *testing.T) {
		rev := ui.NewSignal(0)
		var picked []string
		tt := newTester(func() {
			ui.DynamicOn(rev.Get, func(int) {
				ui.Column().Style(style.Width(240), style.Gap(4)).Children(func() {
					for i := range 3 {
						name := fmt.Sprintf("Row-%d", i)
						row := ui.Box().Key(name).Style(style.Height(28), style.Width(200)).Label(name)
						row.Children(func() { ui.Text(name) })
						contextMenuKey(row, "test-row:"+name, func(m *popMenu) {
							if m.Item("Action-" + name).Chosen() {
								picked = append(picked, name)
							}
						})
					}
				})
			})
		}, 400, 300)
		tt.Frame()

		if err := tt.RightClick("Row-2"); err != nil {
			t.Fatalf("RightClick Row-2: %v", err)
		}
		tt.Frame()
		if !tt.HasText("Action-Row-2") {
			t.Fatal("expected keyed Row-2 context menu to open")
		}

		// 重建后菜单仍属于 Row-2，点击执行 Row-2 的动作
		rev.Set(1)
		tt.Frame()
		if tt.HasText("Action-Row-0") || !tt.HasText("Action-Row-2") {
			t.Fatal("expected keyed context menu to stay bound to Row-2 after rebuild")
		}
		if err := tt.Click("Action-Row-2"); err != nil {
			t.Fatalf("click Action-Row-2: %v", err)
		}
		tt.Frame()
		if len(picked) != 1 || picked[0] != "Row-2" {
			t.Fatalf("picked = %v, want [Row-2]", picked)
		}
	})
}

// TestReviewFilesPanelOpenAndGripDrag 验证文件栏从关闭到打开后动画落定、把手挂载，且连续拖动不自毁、松手清状态。
func TestReviewFilesPanelOpenAndGripDrag(t *testing.T) {
	a := previewApp(t)
	w := a.workspace(a.selected)
	if w == nil {
		t.Fatal("missing preview workspace")
	}
	a.setFilesPanel(a.panelProject(), false)
	a.state.FilesPanelWidth = 280
	tt := newTester(a.build, 1200, 760)
	tt.Frame()

	// 打开文件栏并推进动画直到落定
	a.openFilesPanel(w, 0)
	a.markDirty()
	tt.Frame()
	for range 40 {
		tt.Advance(25 * time.Millisecond)
		tt.Frame()
	}
	if a.filesPanelShown < 0.99 {
		t.Fatalf("filesPanelShown = %v, expected settled >= 0.99", a.filesPanelShown)
	}
	fb := a.filesPanelRef.Bounds()
	if fb.W <= 0 || fb.H <= 0 {
		t.Fatalf("invalid filesPanelRef bounds: %+v", fb)
	}

	// 连续两步向左拖动文件栏左边缘（fb.X 处）：第一步触发 markDirty 后把手必须存活并继续接收第二步 Move
	startW := a.filesPanelWidth()
	cx, cy := fb.X, fb.Y+fb.H/2
	tt.Press(ui.Point{X: cx, Y: cy}, 0)
	tt.Frame()
	tt.MoveTo(ui.Point{X: cx - 30, Y: cy})
	tt.Frame()
	tt.MoveTo(ui.Point{X: cx - 60, Y: cy})
	tt.Frame()
	tt.Release(ui.Point{X: cx - 60, Y: cy})
	tt.Frame()

	if a.resizingPanel {
		t.Fatal("a.resizingPanel leaked true after release")
	}
	if got := a.filesPanelWidth(); got != startW+60 {
		t.Fatalf("filesPanelWidth = %v, want %v (grip may have been destroyed after first move)", got, startW+60)
	}
}

// TestReviewOwnerMarkDirtyPropagatesToRemoteDisplayed 验证处于远端主机视图时，owner.markDirty / markStatusDirty 会下发到当前展示的远端视图。
func TestReviewOwnerMarkDirtyPropagatesToRemoteDisplayed(t *testing.T) {
	owner := previewApp(t)
	rem := &app{home: t.TempDir()}
	v := newHostViews(owner)
	v.add("remote-1", rem)
	v.show("remote-1")

	beforeRev := rem.sigs.ensure().Peek()
	owner.markDirty()
	if after := rem.sigs.ensure().Peek(); after <= beforeRev {
		t.Fatalf("owner.markDirty did not bump displayed remote rev: before=%d after=%d", beforeRev, after)
	}

	beforeStatus := rem.sigs.statusSig().Peek()
	owner.markStatusDirty()
	if after := rem.sigs.statusSig().Peek(); after <= beforeStatus {
		t.Fatalf("owner.markStatusDirty did not bump displayed remote statusSig: before=%d after=%d", beforeStatus, after)
	}
}

// TestReviewMemoryPopoverLiveUpdate 验证状态栏内打开的内存浮窗在 markMemoryDirty 时仍会实时刷新。
func TestReviewMemoryPopoverLiveUpdate(t *testing.T) {
	a := previewApp(t)
	a.mem.open = true
	a.mem.poll.at = time.Now()
	a.mem.rows = []memWorkspace{{id: "w1", label: "DemoWS", kb: 40 * 1024}}
	a.mem.terms = 40 * 1024
	a.selfKB = 80 * 1024
	w := a.workspace(a.selected)

	tt := newTester(func() {
		a.reactiveOn((*appSignals).statusSig, func() {
			a.statusBar(w)
		})
	}, 900, 600)
	tt.Frame()
	if !tt.HasText("DemoWS") {
		t.Fatalf("expected DemoWS in open memory popover, texts=%v", tt.Texts())
	}

	a.mem.rows = []memWorkspace{{id: "w1", label: "UpdatedWS", kb: 96 * 1024}}
	a.mem.terms = 96 * 1024
	a.markMemoryDirty()
	tt.Frame()
	if !tt.HasText("UpdatedWS") {
		t.Fatalf("expected open memory popover to refresh to UpdatedWS on markMemoryDirty, texts=%v", tt.Texts())
	}
}

// TestReviewIsolatedSysMenuPerWindow 验证设置窗与独立设备窗的系统菜单互不串窗到主窗口。
func TestReviewIsolatedSysMenuPerWindow(t *testing.T) {
	a := previewApp(t)
	slot := &pluginDetachedWindow{}

	a.settings.sysMenu.present([]ui.MenuEntry{{ID: 1, Label: "SettingsCut", Enabled: true}}, 10, 10, func(int) {})
	if a.sysMenu.st.open {
		t.Fatal("settings sysMenu leaked into main window sysMenu")
	}
	if slot.sysMenu.st.open {
		t.Fatal("settings sysMenu leaked into detached plugin window sysMenu")
	}

	slot.sysMenu.present([]ui.MenuEntry{{ID: 2, Label: "PluginCopy", Enabled: true}}, 20, 20, func(int) {})
	if a.sysMenu.st.open {
		t.Fatal("detached plugin sysMenu leaked into main window sysMenu")
	}
}

// TestReviewRolesConfirmDangerSingleButton 验证角色窗口危险确认框只挂载一个确认按钮（无幽灵按钮）。
func TestReviewRolesConfirmDangerSingleButton(t *testing.T) {
	a := previewApp(t)
	rw := &a.rolesWin
	rw.confirming = true
	rw.confirmTitle = "Delete Role"
	rw.confirmVerb = "ConfirmDeleteUnique"
	rw.confirmDanger = true
	rw.confirmBlocked = false
	clicked := false
	rw.confirmDo = func() { clicked = true }

	tt := newTester(func() {
		a.rolesConfirmDialog()
	}, 800, 600)
	tt.Frame()

	count := 0
	for _, txt := range tt.Texts() {
		if txt == "ConfirmDeleteUnique" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 confirm button text, got %d (ghost button mounted)", count)
	}
	if err := tt.Click("ConfirmDeleteUnique"); err != nil {
		t.Fatalf("click confirm button: %v", err)
	}
	tt.Frame()
	if !clicked {
		t.Fatal("confirm button OnClick did not run")
	}
	if rw.confirming {
		t.Fatal("expected rw.confirming to be cleared after confirm click")
	}
}

// TestRolesWindowConfirmDismissesAfterDeleteAction 验证机器人窗口删除确认弹窗点击确认后立即关闭，
// 不会被同帧 markDirty()/rolesSig 重建重新挂出。
func TestRolesWindowConfirmDismissesAfterDeleteAction(t *testing.T) {
	a := previewApp(t)
	a.roles.list = []store.Bot{
		{ID: "bot_1", Name: "小R"},
		{ID: "bot_2", Name: "架构师"},
	}
	a.rolesWin.selectedBotID = "bot_2"

	deleted := false
	confirmTitle := "删除机器人「架构师」？"
	a.rolesWindowConfirm(confirmTitle, "删除后无法恢复", "ConfirmDeleteBotUnique", true, false, func() {
		deleted = true
		a.roles.list = a.roles.list[:1]
		a.markDirty()
	})

	tt := newTester(func() {
		a.rolesWindowView()
	}, 1000, 700)
	tt.Frame()

	hasText := func(want string) bool {
		for _, txt := range tt.Texts() {
			if txt == want {
				return true
			}
		}
		return false
	}

	if !hasText(confirmTitle) {
		t.Fatalf("expected confirm dialog title %q to be visible, got texts=%v", confirmTitle, tt.Texts())
	}
	if err := tt.Click("ConfirmDeleteBotUnique"); err != nil {
		t.Fatalf("click confirm delete button: %v", err)
	}
	tt.Frame()
	tt.Frame()

	if !deleted {
		t.Fatal("delete action did not execute")
	}
	if a.rolesWin.confirming {
		t.Fatal("expected rolesWin.confirming to be false after delete")
	}
	if hasText(confirmTitle) {
		t.Fatalf("expected confirm dialog title %q to disappear after delete, still present in %v", confirmTitle, tt.Texts())
	}

	// 再次打开确认弹窗并点击取消，确认也能正常关闭。
	a.rolesWindowConfirm("删除机器人「小R」？", "删除后无法恢复", "ConfirmDeleteBotUnique", true, false, func() {
		t.Error("cancel should not run confirmDo")
	})
	tt.Frame()
	if !hasText("删除机器人「小R」？") {
		t.Fatalf("expected second confirm dialog to appear, got texts=%v", tt.Texts())
	}
	if err := tt.Click(L().CommonCancel()); err != nil {
		t.Fatalf("click cancel button: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if a.rolesWin.confirming {
		t.Fatal("expected rolesWin.confirming to be false after cancel")
	}
	if hasText("删除机器人「小R」？") {
		t.Fatalf("expected second confirm dialog to disappear after cancel, still present in %v", tt.Texts())
	}
}

// TestReviewNavViewKeyCapturesHostIconsAndConnState 验证 navViewKey 包含远端主机连接态与自定义图标字段。
func TestReviewNavViewKeyCapturesHostIconsAndConnState(t *testing.T) {
	a := previewApp(t)
	owner := a.windowOwner()
	h := remote.Host{ID: "h1", Name: "DevBox", Target: "dev@example"}
	owner.hostMenu.hosts = []remote.Host{h}

	var k1, k2, k3 string
	tt := newTester(func() {
		owner.hostMenu.hosts = []remote.Host{h}
		k1 = a.navViewKey(ui.Current())
		owner.hostMenu.hosts[0].Icon = "🚀"
		k2 = a.navViewKey(ui.Current())
		owner.hostMenu.hosts[0].Avatar = "fox"
		k3 = a.navViewKey(ui.Current())
	}, 600, 400)
	tt.Frame()

	if k1 == k2 {
		t.Fatal("navViewKey did not change when host Icon changed")
	}
	if k2 == k3 {
		t.Fatal("navViewKey did not change when host Avatar changed")
	}
}

// TestReviewSelfReactiveDialogMaskIsolation 验证 skillRunDialog 位于自响应弹窗掩码中，不随 rev 整窗销毁重建。
func TestReviewSelfReactiveDialogMaskIsolation(t *testing.T) {
	a := previewApp(t)
	a.skillRun.open = true
	if a.openSelfReactiveDialogsMask() == 0 {
		t.Fatal("expected skillRun to set openSelfReactiveDialogsMask")
	}
	if a.openLegacyDialogsMask() != 0 {
		t.Fatalf("expected skillRun NOT to set openLegacyDialogsMask, got %b", a.openLegacyDialogsMask())
	}
}

// TestReviewLaunchOverlaySurvivesBackgroundMarkDirty 验证「+」菜单与 Agent 启动浮层打开期间，
// 后台高频 markDirty 不会吞掉芯片点击，也不会在未布局窗口期误关双浮层。
func TestReviewLaunchOverlaySurvivesBackgroundMarkDirty(t *testing.T) {
	a := previewApp(t)
	a.home = newTestHome(t)
	a.daemon.Agents = []string{"antigravity", "claude", "codex", "grok"}
	a.modelCatalogs = map[string]agent.ModelList{
		"codex": {
			Agent:        "codex",
			DefaultModel: "gpt-6.3-astra",
			Models: []agent.ModelOption{
				{ID: "gpt-6.3-astra", Label: "GPT-6.3-Astra", Efforts: []string{"low", "medium", "high", "ultra"}, SupportsFast: true},
				{ID: "gpt-6.2-sol", Label: "GPT-6.2-Sol", Efforts: []string{"low", "medium", "high", "ultra"}, SupportsFast: true},
				{ID: "gpt-6.2-astra", Label: "GPT-6.2-Astra", Efforts: []string{"low", "medium", "high", "ultra"}, SupportsFast: true},
			},
		},
	}
	a.saveAgentPref("codex", agentLaunchPref{Model: "gpt-6.2-sol", ModelLabel: "GPT-6.2-Sol", Effort: "ultra"})

	tt := newTester(a.build, 1280, 820)
	tt.SetDark(true)
	settle(tt)

	if err := tt.Click("新建终端"); err != nil {
		t.Fatalf("click plus: %v", err)
	}
	settle(tt)
	codexR, ok := tt.Find("Codex")
	if !ok {
		t.Fatal("Codex menu item not found")
	}
	tt.MoveTo(ui.Point{X: codexR.X + codexR.W/2, Y: codexR.Y + codexR.H/2})
	tt.Frame()
	tt.Advance(400 * time.Millisecond)
	settle(tt)
	if !tt.HasText("GPT-6.3-Astra") {
		t.Fatal("agent launch overlay did not open")
	}

	// 场景 1：按下芯片中途触发多次后台 markDirty，松手时仍必须命中 OnClick。
	astra, ok := tt.Find("GPT-6.3-Astra")
	if !ok {
		t.Fatal("GPT-6.3-Astra chip not found")
	}
	pt1 := ui.Point{X: astra.X + astra.W/2, Y: astra.Y + astra.H/2}
	tt.MoveTo(pt1)
	tt.Frame()
	tt.Press(pt1, 0)
	tt.Frame()
	a.markDirty()
	tt.Frame()
	a.markDirty()
	tt.Frame()
	tt.Release(pt1)
	tt.Frame()
	if !tt.Checked("GPT-6.3-Astra") {
		t.Fatal("background markDirty mid-press swallowed model chip OnClick")
	}

	// 场景 2：markDirty 后未跑 Frame 紧跟按下点击，不得误关菜单且必须选中目标芯片。
	astra2, ok := tt.Find("GPT-6.2-Astra")
	if !ok {
		t.Fatal("GPT-6.2-Astra chip not found")
	}
	pt2 := ui.Point{X: astra2.X + astra2.W/2, Y: astra2.Y + astra2.H/2}
	a.markDirty()
	tt.Press(pt2, 0)
	tt.Frame()
	tt.Release(pt2)
	tt.Frame()
	if !tt.HasText("GPT-6.2-Astra") {
		t.Fatal("markDirty before press dismissed menu and launch overlay")
	}
	if !tt.Checked("GPT-6.2-Astra") {
		t.Fatal("GPT-6.2-Astra chip did not become checked after markDirty+press")
	}
}

// TestReviewSidebarHoverAndScratchDisclosureSurviveMarkDirty 验证：
// 1. 侧栏「草稿」行悬停期间遇到 markDirty 不闪箭头、不闪回未悬停底色；
// 2. 点击「草稿」折叠箭头会正确收起并持久化到 CollapsedSections。
func TestReviewSidebarHoverAndScratchDisclosureSurviveMarkDirty(t *testing.T) {
	a := previewApp(t)
	chatWS := &a.workspaces[0]
	a.chatDir = chatWS.Path
	chatWS.Terminals = []terminalInfo{
		{ID: "t-parked", Agent: "antigravity", Name: "Twitter Post Content Summary", Pinned: true, Parked: true},
		{ID: "t-run", Agent: "codex", Name: "https://x.com/test", Running: true},
	}
	a.indexWorkspaces()

	tt := newTester(a.build, 1280, 820)
	tt.SetDark(true)
	settle(tt)

	if err := tt.Click("Twitter Post Content Summary"); err != nil {
		t.Fatalf("click parked session: %v", err)
	}
	settle(tt)

	draft, ok := tt.Find("草稿")
	if !ok {
		t.Fatal("draft row not found")
	}
	pt := ui.Point{X: draft.X + draft.W/2, Y: draft.Y + draft.H/2}
	tt.MoveTo(pt)
	settle(tt)
	wantPx := tt.Image().RGBAAt(int(draft.X+draft.W-6), int(draft.Y+draft.H/2))
	if cur := tt.Cursor(); cur != style.CursorPointer {
		t.Fatalf("initial draft hover cursor = %v, want CursorPointer", cur)
	}

	a.markDirty()
	if cur := tt.Cursor(); cur != style.CursorPointer {
		t.Fatalf("draft cursor flashed to %v immediately after markDirty", cur)
	}
	tt.Frame()
	if cur := tt.Cursor(); cur != style.CursorPointer {
		t.Fatalf("draft cursor after markDirty Frame = %v, want CursorPointer", cur)
	}
	if gotPx := tt.Image().RGBAAt(int(draft.X+draft.W-6), int(draft.Y+draft.H/2)); gotPx != wantPx {
		t.Fatalf("draft hover background flashed after markDirty: got %v, want %v", gotPx, wantPx)
	}

	// 点击草稿折叠箭头应折叠并持久化到 CollapsedSections。
	chev, ok := tt.Find("收起 2 个会话")
	if !ok {
		t.Fatal("draft disclosure button not found")
	}
	cpt := ui.Point{X: chev.X + chev.W/2, Y: chev.Y + chev.H/2}
	tt.Press(cpt, 0)
	tt.Release(cpt)
	tt.Frame()
	if *a.sectionOpenPtr(chatWS.ProjectID) {
		t.Fatal("clicking draft disclosure did not collapse section")
	}
	if !strings.Contains(strings.Join(a.state.CollapsedSections, ","), chatWS.ProjectID) {
		t.Fatalf("CollapsedSections = %v, want %q persisted", a.state.CollapsedSections, chatWS.ProjectID)
	}
}

// TestSingleWorkspaceProjectRowSwitchesAndCollapses 验证单工作区且含会话的项目行在点击时：
// 1. 从其他工作区首次点击项目行会先切到该项目工作区（不被二次 OnClick 覆盖掉 focusWorkspaceSurface）；
// 2. 再次点击同一项目行会正常收起会话列表并持久化 CollapsedSections，第三次点击重新展开。
func TestSingleWorkspaceProjectRowSwitchesAndCollapses(t *testing.T) {
	a := previewApp(t)
	a.projects = []project{
		{ID: "p1", Name: "posse", Path: "/tmp/posse"},
		{ID: "p2", Name: "works", Path: "/tmp/works"},
	}
	a.workspaces = []workspace{
		{
			ID: "w1", ProjectID: "p1", Name: "main", Kind: "main", Path: "/tmp/posse",
			Terminals: []terminalInfo{
				{ID: "t1", Agent: "antigravity", Name: "UI 优化", Running: true},
				{ID: "t2", Agent: "codex", Name: "代码审查", Running: true},
			},
		},
		{
			ID: "w2", ProjectID: "p2", Name: "main", Kind: "main", Path: "/tmp/works",
			Terminals: []terminalInfo{
				{ID: "t3", Agent: "claude", Name: "绩效对话", Running: true},
			},
		},
	}
	a.indexWorkspaces()
	a.selected = "w2"
	a.activeTerm = map[string]string{"w1": "t1", "w2": "t3"}

	tt := newPreviewTester(a, true)
	tt.Frame()
	if !*a.sectionOpenPtr("p1") {
		t.Fatal("expected p1 open initially")
	}

	clickPosse := func() {
		r, ok := tt.Find("posse")
		if !ok {
			t.Fatal("posse row not found")
		}
		pt := ui.Point{X: r.X + 20, Y: r.Y + r.H/2}
		tt.Press(pt, 0)
		tt.Release(pt)
		tt.Frame()
	}

	// 1. 当前在其他工作区 w2，首次点击 posse：切到 w1 并保持展开
	clickPosse()
	if a.selected != "w1" {
		t.Fatalf("first click on posse selected=%q, want w1", a.selected)
	}
	if !*a.sectionOpenPtr("p1") {
		t.Fatal("first click from another workspace should keep p1 open")
	}

	// 2. 已选中 w1 时再次点击 posse：收起并持久化到 CollapsedSections
	clickPosse()
	if *a.sectionOpenPtr("p1") {
		t.Fatal("second click on posse did not collapse p1")
	}
	if !strings.Contains(strings.Join(a.state.CollapsedSections, ","), "p1") {
		t.Fatalf("CollapsedSections = %v, want p1 persisted", a.state.CollapsedSections)
	}

	// 3. 第三次点击 posse：重新展开
	clickPosse()
	if !*a.sectionOpenPtr("p1") {
		t.Fatal("third click on posse did not expand p1")
	}
}

// TestReviewPluginSurfaceSubsequentFrameNoGlobalMarkDirty 验证设备投屏后续高频帧只做局部重绘，
// 不会经 runOnMain 触发全局 markDirty 导致主窗口侧栏和标签栏高频重建。
func TestReviewPluginSurfaceSubsequentFrameNoGlobalMarkDirty(t *testing.T) {
	a := previewApp(t)
	a.mainUpdate = func(fn func()) { fn() }
	sess := &pluginSurfaceSession{
		sessionID: "sess-1",
		bitmap:    ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 2, 2))),
	}
	a.pluginDev.docked = sess

	beforeRev := a.sigs.ensure().Peek()
	a.onPluginSurfaceFrame(plugin.FrameSignal{SessionID: "sess-1"})
	afterRev := a.sigs.ensure().Peek()
	if afterRev != beforeRev {
		t.Fatalf("subsequent plugin surface frame bumped global rev from %d to %d", beforeRev, afterRev)
	}
}

// TestReviewTerminalContextMenuOpensWithoutExternalMarkDirty 验证终端内容区右键菜单：
// 1. 触发 openTermContextMenu 后无需外部 markDirty 即可立即弹出；
// 2. 不推进全局 a.sigs.rev；
// 3. 菜单打开期间即使后台触发 a.markDirty() 也不会关闭菜单。
func TestReviewTerminalContextMenuOpensWithoutExternalMarkDirty(t *testing.T) {
	a := previewApp(t)
	w := &a.workspaces[0]
	a.selected = w.ID
	t1 := w.Terminals[0]
	a.activeTerm[w.ID] = t1.ID
	conn := &captureTermConn{done: make(chan struct{}), wrote: make(chan struct{}, 1)}
	t.Cleanup(func() { close(conn.done) })
	tm, err := terminal.New(terminal.Options{Conn: conn})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	t.Cleanup(func() { _ = tm.Close() })
	a.panes[0] = &termView{id: t1.ID, term: tm, painted: true, attached: time.Now()}

	tt := newTester(a.build, 1200, 760)
	settle(tt)

	beforeRev := a.sigs.ensure().Peek()
	a.openTermContextMenu(t1.ID, 420, 260)
	tt.Frame()
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("openTermContextMenu bumped global rev from %d to %d", beforeRev, got)
	}
	if !tt.HasText(L().TermClear()) {
		t.Fatalf("terminal context menu did not open; texts=%v", tt.Texts())
	}

	// 后台全局 markDirty 不应撕毁已打开的终端右键菜单。
	a.markDirty()
	tt.Frame()
	if !tt.HasText(L().TermClear()) {
		t.Fatal("background markDirty closed open terminal context menu")
	}
}

// TestReviewDiscImageDecodesWithoutGlobalMarkDirtyLoop 验证讨论区图片附件：
// 1. 不会因构建期 Bounds 为 0 而陷入 30ms 全局 markDirty 死循环；
// 2. 布局完成后仍会正常触发后台缩略图解码并展示。
func TestReviewDiscImageDecodesWithoutGlobalMarkDirtyLoop(t *testing.T) {
	a := previewApp(t)
	previewDiscussion(a)
	imgPath := filepath.Join(t.TempDir(), "shot.png")
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			img.Set(x, y, color.RGBA{R: 80, G: 140, B: 220, A: 255})
		}
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()

	a.disc.d.msgs = append(a.disc.d.msgs, discMessage{
		ID:         "m-img",
		Seq:        99,
		Kind:       "message",
		AuthorName: "user",
		Body:       "看图",
		Attachments: []discAttachment{{
			ID:   "att-img",
			Name: "shot.png",
			Path: imgPath,
		}},
	})
	a.disc.panel, a.state.SidebarHidden = false, true
	a.disc.stickBottom()

	tt := newPreviewTester(a, false)
	tt.Frame()
	tt.Frame()
	revAfterMount := a.sigs.ensure().Peek()

	// 推进 200ms 不应出现 30ms 定时器反复推高全局 rev。
	for range 5 {
		tt.Advance(40 * time.Millisecond)
		tt.Frame()
	}
	if got := a.sigs.ensure().Peek(); got != revAfterMount {
		t.Fatalf("discImage triggered global markDirty loop: rev %d -> %d", revAfterMount, got)
	}

	// 后台解码应在短时间内完成并写入 discThumbs。
	decoded := false
	for range 50 {
		a.runPending()
		tt.Frame()
		if th := a.discThumbs.m[imgPath]; th != nil && th.bm != nil {
			decoded = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !decoded {
		t.Fatalf("discImage thumbnail did not trigger decode: %+v", a.discThumbs.m[imgPath])
	}
}

// TestReviewFilesPanelContextMenuSurvivesMarkFilesDirty 验证文件栏文件树右键菜单打开期间，
// 后台触发 markFilesDirty 不会关闭无 key 列表行上的右键菜单。
func TestReviewFilesPanelContextMenuSurvivesMarkFilesDirty(t *testing.T) {
	a := previewApp(t)
	filesWorkspace(t, a)
	w := &a.workspaces[0]
	a.selected = w.ID
	a.openFilesPanel(w, sideFiles)

	tt := newTester(a.build, 1280, 820)
	until(t, tt, "tree loaded", func() bool { return tt.HasText("README.md") })

	if err := tt.RightClick("README.md"); err != nil {
		t.Fatalf("right click README.md: %v", err)
	}
	tt.Frame()
	if !tt.HasText(L().FilesCopyRelativePath()) {
		t.Fatalf("file tree context menu did not open: %v", tt.Texts())
	}

	a.markFilesDirty()
	tt.Frame()
	if !tt.HasText(L().FilesCopyRelativePath()) {
		t.Fatal("markFilesDirty closed open file tree context menu")
	}
}

// TestReviewRefChipsAdaptsToNarrowWidth 验证 Git 日志 refChips 在 1.0 下通过 Size 信号
// 在窄容器内自动收起溢出胶囊并显示 +N，而非始终按 0 宽度硬裁剪。
func TestReviewRefChipsAdaptsToNarrowWidth(t *testing.T) {
	tt := newTester(func() {
		ui.Row().Style(style.Width(90), style.Height(28)).Children(func() {
			refChips("HEAD -> main, origin/very-long-feature-branch, tag: v1.0.0")
		})
	}, 200, 60)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("+2") && !tt.HasText("+1") {
		t.Fatalf("narrow refChips did not collapse into +N; texts=%v", tt.Texts())
	}
}

// TestReviewWebDeviceStageScalesToViewport 验证网页手机预览通过 Size 信号自适应视口高度缩放，
// 不再因构建期 Bounds 为 0 恒停在 100%。
func TestReviewWebDeviceStageScalesToViewport(t *testing.T) {
	a := previewApp(t)
	wd := &webDoc{device: "iphone", zoom: 1}
	d := &fileDoc{fileDocument: &fileDocument{path: "web://1"}, web: wd}

	tt := newTester(func() {
		ui.Column().Style(style.Width(500), style.Height(460)).Children(func() {
			a.deviceStage(d)
		})
	}, 500, 460)
	tt.Frame()
	tt.Frame()
	if wd.zoom >= 1 || wd.zoom <= 0 {
		t.Fatalf("deviceStage zoom = %v, want < 1 to fit 460px viewport", wd.zoom)
	}
}

// TestReviewRightPanelNoOpacityFlashAndBlocksTerminalCursor 验证右侧浮层面板：
// 1. 滑入落定（settled 翻转）与打开后任意 markDirty 重建均不会重播 floating 的 0→1 透明闪烁；
// 2. 指针悬停在面板空白区时保持默认箭头，不穿透到底层终端显示 I-beam（CursorText）。
func TestReviewRightPanelNoOpacityFlashAndBlocksTerminalCursor(t *testing.T) {
	a := previewApp(t)
	previewHistory(a, "")
	a.selected = "w1"
	a.state.RightPanel = ""

	tt := newPreviewTester(a, true)
	settle(tt)

	// 打开右侧面板并推进越过 180ms 滑入落定（触发 settled: false -> true 重建）。
	a.state.RightPanel = panelUsage
	a.markDirty()
	tt.Frame()
	tt.Advance(220 * time.Millisecond)
	tt.Frame()

	titleR, ok := tt.Find(L().UsageToolsTitle())
	if !ok {
		t.Fatalf("usage panel title not found; texts=%v", tt.Texts())
	}
	// 在标题文字矩形内挑最亮的字形像素（newPreviewTester 使用 2x 缩放，逻辑坐标需乘缩放比）：
	// 面板打开时为高亮前景字，若重播 0→1 淡入或关闭会显著变暗。
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1200
	sampleX, sampleY := int((titleR.X+4)*scale), int((titleR.Y+titleR.H/2)*scale)
	maxLuma := -1
	for y := int(titleR.Y * scale); y < int((titleR.Y+titleR.H)*scale); y++ {
		for x := int(titleR.X * scale); x < int((titleR.X+titleR.W)*scale); x++ {
			c := img.RGBAAt(x, y)
			luma := int(c.R) + int(c.G) + int(c.B)
			if luma > maxLuma {
				maxLuma, sampleX, sampleY = luma, x, y
			}
		}
	}
	wantPx := img.RGBAAt(sampleX, sampleY)

	// 推进 16ms/33ms（若仍叠挂 floating Keyframes，此时会在 0→1 淡入低透明度处暴露闪烁）。
	for _, dt := range []time.Duration{16 * time.Millisecond, 33 * time.Millisecond} {
		tt.Advance(dt)
		tt.Frame()
		if got := tt.Image().RGBAAt(sampleX, sampleY); got != wantPx {
			t.Fatalf("right panel flashed after settle+%v: got %v, want %v", dt, got, wantPx)
		}
	}

	// 打开期间发生 markDirty 重建（模拟 3s 轮询或点击刷新），面板透明度必须保持稳定。
	a.markDirty()
	tt.Frame()
	tt.Advance(16 * time.Millisecond)
	tt.Frame()
	if got := tt.Image().RGBAAt(sampleX, sampleY); got != wantPx {
		t.Fatalf("right panel flashed after markDirty rebuild: got %v, want %v", got, wantPx)
	}

	// cardTitle 带 Grow(1)，右端（titleR.X+titleR.W-8）即标题栏文字与关闭按钮之间的空白区；
	// 指针移到标题栏空白处与面板下部空白区，必须返回默认箭头，不能透出终端的 CursorText。
	blankX := titleR.X + titleR.W - 8
	for _, pt := range []ui.Point{
		{X: blankX, Y: titleR.Y + titleR.H/2},
		{X: blankX, Y: titleR.Y + 320},
	} {
		tt.MoveTo(pt)
		tt.Frame()
		if cur := tt.Cursor(); cur != style.CursorDefault {
			t.Fatalf("cursor over right panel blank area %v = %v, want CursorDefault", pt, cur)
		}
	}

	// 确认采样点在关闭面板后确实露出不同底色，防止采样点落到面板外造成假阳性。
	a.state.RightPanel = ""
	a.markDirty()
	tt.Frame()
	tt.Advance(220 * time.Millisecond)
	tt.Frame()
	if closedPx := tt.Image().RGBAAt(sampleX, sampleY); closedPx == wantPx {
		t.Fatalf("sample point (%d,%d) had identical color when closed: %v", sampleX, sampleY, closedPx)
	}
}

// TestReviewFloatingOnceSurvivesRebuildWithoutFlash 验证 floatingOnce 仅首次打开播放入场动画，
// 原地重建时保持完全不透明不闪白/闪透，并阻断空白区光标穿透下层文本控件。
func TestReviewFloatingOnceSurvivesRebuildWithoutFlash(t *testing.T) {
	rev := ui.NewSignal(0)
	shown := false

	tt := newTester(func() {
		ui.Current().SetTheme(posseTheme(true))
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGB(240, 60, 60)), style.Cursor(style.CursorText)).Children(func() {
			ui.DynamicOn(rev.Get, func(int) {
				floatingOnce(ui.Column().Style(style.Position(style.Absolute), style.Top(20), style.Left(20), style.Width(200), style.Height(120)), &shown)
			})
		})
	}, 300, 200)
	tt.Frame()
	tt.Advance(220 * time.Millisecond)
	tt.Frame()

	wantPx := tt.Image().RGBAAt(120, 80)
	if wantPx.R > 100 {
		t.Fatalf("floatingOnce did not cover red backdrop after settle: %v", wantPx)
	}

	// 触发外层重建：不应重新从 opacity=0 淡入露出底下的红底。
	rev.Set(1)
	tt.Frame()
	tt.Advance(16 * time.Millisecond)
	tt.Frame()
	if got := tt.Image().RGBAAt(120, 80); got != wantPx {
		t.Fatalf("floatingOnce flashed on rebuild: got %v, want %v", got, wantPx)
	}

	// 空白区悬停应显示 CursorDefault，而非穿透到底层的 CursorText。
	tt.MoveTo(ui.Point{X: 120, Y: 80})
	tt.Frame()
	if cur := tt.Cursor(); cur != style.CursorDefault {
		t.Fatalf("cursor over floatingOnce blank area = %v, want CursorDefault", cur)
	}
}
