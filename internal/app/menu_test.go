package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TestPopMenuLongListClampsAndScrolls 验证超长自绘菜单不会溢出外框遮挡底部工具栏/状态栏，
// 且支持滚轮滚动、键盘导航自动滚入视口以及展开时定位底部已勾选项。
func TestPopMenuLongListClampsAndScrolls(t *testing.T) {
	t.Run("BottomTriggerNoOverflowAndScrolls", func(t *testing.T) {
		var picked string
		var triggerEl ui.Element
		var panelEl ui.Element
		var st *menuState
		tt := newTester(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Spacer()
				ui.Row().Style(style.Padding(8, 16), style.Height(40), style.Align(style.Center)).Children(func() {
					triggerEl = ui.Button("Works/main").Key("ws-trigger")
					st = menuButtonKey(triggerEl, "test-long-ws", func(pm *popMenu) {
						for i := 1; i <= 30; i++ {
							name := fmt.Sprintf("workspace-%02d", i)
							if pm.Item(name).Icon(iconFolder).Checked(i == 2).Chosen() {
								picked = name
							}
						}
					})
				})
				ui.Row().Style(style.Height(28)).Children(func() {
					ui.Text("status-bar")
				})
			})
		}, 600, 900)
		tt.Frame()

		if err := tt.Click("Works/main"); err != nil {
			t.Fatalf("click trigger: %v", err)
		}
		tt.Frame()
		panelEl = st.panelEl
		if panelEl == (ui.Element{}) {
			t.Fatal("menu panel did not mount")
		}

		pb := panelEl.Bounds()
		tb := triggerEl.Bounds()
		if pb.H <= 0 {
			t.Fatalf("menu panel height = %v, want > 0", pb.H)
		}
		if pb.H > menuMaxHeight()+1 {
			t.Fatalf("menu panel height = %v, exceeds menuMaxHeight %v", pb.H, menuMaxHeight())
		}
		if pb.Y < 0 {
			t.Fatalf("menu panel top = %v, clipped above window", pb.Y)
		}
		if pb.Y+pb.H > tb.Y+0.5 {
			t.Fatalf("menu panel bottom (%v) overlaps trigger top (%v)", pb.Y+pb.H, tb.Y)
		}

		// 验证底部最后一项不在面板可视区下方漏出点击热区：点在状态栏区域不会误选中菜单项。
		tt.ClickAt(ui.Point{X: pb.X + pb.W/2, Y: tb.Y + tb.H + 10})
		tt.Frame()
		if picked != "" {
			t.Fatalf("clicking below menu panel unexpectedly picked %q", picked)
		}

		// 重新打开菜单，滚动到底部并点击最后一项。
		if err := tt.Click("Works/main"); err != nil {
			t.Fatalf("reopen trigger: %v", err)
		}
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		pb = st.panelEl.Bounds()
		for range 8 {
			tt.Scroll(ui.Point{X: pb.X + pb.W/2, Y: pb.Y + pb.H/2}, 0, 240)
			tt.Frame()
		}
		lastRow := st.rows[30]
		rb := lastRow.Bounds()
		if rb.Y+rb.H > pb.Y+pb.H+1 || rb.Y < pb.Y-1 {
			t.Fatalf("after scroll, last item bounds %+v not inside panel %+v", rb, pb)
		}
		tt.ClickAt(ui.Point{X: rb.X + rb.W/2, Y: rb.Y + rb.H/2})
		tt.Frame()
		if picked != "workspace-30" {
			t.Fatalf("picked = %q, want workspace-30", picked)
		}
	})

	t.Run("ShortWindowClampsToAvailableRoom", func(t *testing.T) {
		var triggerEl ui.Element
		var st *menuState
		tt := newTester(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Spacer()
				ui.Row().Style(style.Padding(8, 16)).Children(func() {
					triggerEl = ui.Button("Pick").Key("short-trigger")
					st = menuButtonKey(triggerEl, "test-short-win", func(pm *popMenu) {
						for i := 1; i <= 25; i++ {
							pm.Item(fmt.Sprintf("item-%02d", i))
						}
					})
				})
			})
		}, 500, 300)
		tt.Frame()

		if err := tt.Click("Pick"); err != nil {
			t.Fatalf("click Pick: %v", err)
		}
		tt.Frame()

		pb := st.panelEl.Bounds()
		tb := triggerEl.Bounds()
		if pb.H <= 0 || pb.Y+pb.H > tb.Y+0.5 || pb.Y < 0 {
			t.Fatalf("short-window menu panel %+v overflows available space above trigger %+v", pb, tb)
		}
	})

	t.Run("KeyboardNavigationAndInitialCheckedReveal", func(t *testing.T) {
		var picked string
		var st *menuState
		tt := newTester(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Spacer()
				ui.Row().Style(style.Padding(8, 16)).Children(func() {
					btn := ui.Button("OpenChecked").Key("checked-trigger")
					st = menuButtonKey(btn, "test-checked-reveal", func(pm *popMenu) {
						for i := 1; i <= 30; i++ {
							name := fmt.Sprintf("ws-%02d", i)
							if pm.Item(name).Checked(i == 28).Chosen() {
								picked = name
							}
						}
					})
				})
			})
		}, 500, 700)
		tt.Frame()

		if err := tt.Click("OpenChecked"); err != nil {
			t.Fatalf("click OpenChecked: %v", err)
		}
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()

		pb := st.panelEl.Bounds()
		checkedBounds := st.rows[28].Bounds()
		if checkedBounds.Y < pb.Y-1 || checkedBounds.Y+checkedBounds.H > pb.Y+pb.H+1 {
			t.Fatalf("checked item #28 (%+v) not scrolled into panel (%+v)", checkedBounds, pb)
		}

		// 按方向键上跳到最后一项并回车选中
		tt.Key(0, ui.KeyUp)
		tt.Frame()
		lastBounds := st.rows[30].Bounds()
		if lastBounds.Y < pb.Y-1 || lastBounds.Y+lastBounds.H > pb.Y+pb.H+1 {
			t.Fatalf("keyboard-focused item #30 (%+v) not scrolled into panel (%+v)", lastBounds, pb)
		}
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if picked != "ws-30" {
			t.Fatalf("picked = %q, want ws-30", picked)
		}
	})

	t.Run("SubmenuLongListClamps", func(t *testing.T) {
		var st *menuState
		tt := newTester(func() {
			ui.Column().Style(style.Padding(16)).Children(func() {
				btn := ui.Button("More").Key("sub-trigger")
				st = menuButtonKey(btn, "test-long-sub", func(pm *popMenu) {
					pm.Submenu("Switch Workspace", func(sub *popMenu) {
						for i := 1; i <= 30; i++ {
							sub.Item(fmt.Sprintf("sub-ws-%02d", i))
						}
					})
				})
			})
		}, 600, 700)
		tt.Frame()

		if err := tt.Click("More"); err != nil {
			t.Fatalf("click More: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Switch Workspace"); err != nil {
			t.Fatalf("click submenu: %v", err)
		}
		tt.Frame()

		if len(st.subRows) != 30 {
			t.Fatalf("subRows = %d, want 30", len(st.subRows))
		}
		if st.subPanelEl == (ui.Element{}) {
			t.Fatal("posse-submenu did not mount")
		}
		sb := st.subPanelEl.Bounds()
		if sb.H <= 0 || sb.H > menuMaxHeight()+1 {
			t.Fatalf("submenu height = %v, want in (0, %v]", sb.H, menuMaxHeight())
		}
	})
}
