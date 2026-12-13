package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/remote"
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
