package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/internal/platform"
	s "github.com/egoist/mygo/style"
)

// TestDragWindowClickKeepsFocus 验证点击纯标题栏拖拽区（含窗口失焦后切回点击）不会清空已有键盘焦点，
// 同时不影响标题栏内可聚焦按钮/输入框的正常点击聚焦。Posse。
func TestDragWindowClickKeepsFocus(t *testing.T) {
	text := NewSignal("")
	barText := NewSignal("")
	var mainIn, barIn *TextInputElement
	tt := NewTester(func() {
		Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Row().Style(s.Height(40)).DragWindow().Children(func() {
				barIn = TextInputBase(barText)
				barIn.Style(s.Width(100), s.Height(28))
				Box().Style(s.Grow(1))
			})
			mainIn = TextInputBase(text)
			mainIn.Style(s.Width(200), s.Height(32)).AutoFocus()
			Box().Style(s.Grow(1))
		})
	}, 400, 300)
	tt.Frame()
	if !mainIn.Focused() {
		t.Fatal("main input did not receive initial AutoFocus")
	}

	// 模拟切到别的窗口后点击标题栏空白拖拽区切回。
	tt.send(platform.SurfaceEvent{Kind: platform.SurfaceBlur})
	tt.send(platform.SurfaceEvent{Kind: platform.SurfaceFocus})
	tt.ClickAt(Point{260, 20})
	if !mainIn.Focused() {
		t.Fatal("clicking DragWindow titlebar cleared keyboard focus")
	}

	// 标题栏里的输入框被点击时仍应正常获得焦点。
	tt.ClickAt(Point{40, 20})
	if !barIn.Focused() || mainIn.Focused() {
		t.Fatalf("clicking focusable child inside DragWindow failed: barFocused=%v mainFocused=%v", barIn.Focused(), mainIn.Focused())
	}

	// 点回主输入框后，再点击普通内容区空白仍按原有语义清焦。
	tt.ClickAt(Point{40, 56})
	if !mainIn.Focused() {
		t.Fatal("clicking main input did not refocus it")
	}
	tt.ClickAt(Point{300, 200})
	if mainIn.Focused() {
		t.Fatal("clicking ordinary non-DragWindow background should still clear focus")
	}
}

// TestDoubleTapAndPresentMenusAndModalOpen 验证 Posse 重移植到 1.0 的三项核心能力：
// 1. Context.DoubleTap 修饰键双击检测及响应式通知；
// 2. Context.PresentMenus 拦截原生右键菜单并交给应用自绘回调；
// 3. Context.ModalOpen 随 Dialog 开关响应式变化；
// 4. Theme.PointerCursor 对可点击控件显示手形指针。
func TestDoubleTapAndPresentMenusAndModalOpen(t *testing.T) {
	openModal := NewSignal(false)
	var (
		doubleTapMods Modifiers
		doubleTaps    uint64
		modalSeen     []bool
		presented     []MenuEntry
		menuChosen    bool
		ctx           *Context
	)
	tt := NewTester(func() {
		ctx = Current()
		th := *DarkTheme()
		th.PointerCursor = true
		th.FlatText = true
		th.FontWeight = 500
		ctx.SetTheme(&th)
		ctx.PresentMenus(func(items []MenuEntry, x, y float32, choose func(id int)) {
			presented = items
			if len(items) > 0 {
				choose(items[0].ID)
			}
		})
		Effect(func() {
			doubleTapMods, doubleTaps = ctx.DoubleTap()
		})
		Effect(func() {
			modalSeen = append(modalSeen, ctx.ModalOpen())
		})
		Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			btn := Button("Action").Style(s.Width(120), s.Height(36)).OnClick(func() {})
			btn.ContextMenu(func(m *Menu) {
				m.Item("Run").OnClick(func() { menuChosen = true })
				m.Separator()
				m.Item("Disabled").Disabled(true)
			})
		})
		Dialog(openModal, func(panel Element) {
			Text("Inside dialog")
		})
	}, 400, 300)
	tt.Frame()

	// 1. PointerCursor over clickable button
	tt.MoveTo(Point{60, 18})
	if cur := tt.Cursor(); cur != s.CursorPointer {
		t.Fatalf("cursor over button with PointerCursor=true: got %v, want CursorPointer", cur)
	}

	// 2. PresentMenus intercepts context menu instead of native popup
	tt.RightClickAt(Point{60, 18})
	tt.Frame()
	if len(presented) != 3 || presented[0].Label != "Run" || !presented[1].Separator || presented[2].Enabled {
		t.Fatalf("unexpected PresentMenus entries: %+v", presented)
	}
	if !menuChosen {
		t.Fatal("PresentMenus choose callback did not invoke menu item OnClick")
	}

	// 3. DoubleTap Shift detection + reactive Effect notification
	tt.HoldModifiers(Shift)
	tt.Advance(80 * time.Millisecond)
	tt.HoldModifiers(0)
	tt.Advance(100 * time.Millisecond)
	tt.HoldModifiers(Shift)
	tt.Advance(80 * time.Millisecond)
	tt.HoldModifiers(0)
	if doubleTapMods != Shift || doubleTaps != 1 {
		t.Fatalf("DoubleTap = (%v, %d), want (Shift, 1)", doubleTapMods, doubleTaps)
	}

	// 4. ModalOpen reactive tracking
	if ctx.ModalOpen() {
		t.Fatal("ModalOpen should be false initially")
	}
	openModal.Set(true)
	tt.Frame()
	if !ctx.ModalOpen() {
		t.Fatal("ModalOpen should be true when Dialog is open")
	}
	openModal.Set(false)
	tt.Frame()
	if ctx.ModalOpen() {
		t.Fatal("ModalOpen should return to false after Dialog closes")
	}
	if len(modalSeen) < 3 || modalSeen[0] || !modalSeen[1] || modalSeen[2] {
		t.Fatalf("unexpected ModalOpen reactive transitions: %v", modalSeen)
	}

	// 5. TextGeneration is exported and callable
	_ = TextGeneration()
}

// TestDynamicRebuildKeepsHoverAndCursorWithoutFlicker 验证 Dynamic 重建被悬停节点时，
// 既不瞬间把指针闪回默认箭头，也不在下一帧先画出未悬停底色再重新淡入。Posse。
func TestDynamicRebuildKeepsHoverAndCursorWithoutFlicker(t *testing.T) {
	rev := NewSignal(0)
	base := s.RGB(28, 28, 27)
	hov := s.RGB(40, 40, 39)
	tr := Animate(&Transition{Animation: Animation{Duration: 120 * time.Millisecond}, Colors: true})

	tt := NewTester(func() {
		th := *DarkTheme()
		th.PointerCursor = true
		Current().SetTheme(&th)
		DynamicOn(rev.Get, func(_ int) {
			row := Box().Key("row").Style(
				s.Width(200), s.Height(36),
				s.Background(base), s.Hover(s.Background(hov)),
				tr,
			).OnClick(func() {})
			row.Children(func() { Text("Draft") })
		})
	}, 240, 80)
	tt.Frame()

	pt := Point{100, 18}
	tt.MoveTo(pt)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if cur := tt.Cursor(); cur != s.CursorPointer {
		t.Fatalf("initial hover cursor = %v, want CursorPointer", cur)
	}
	wantPx := tt.Image().RGBAAt(180, 18)

	// 触发整棵 Dynamic 重建：帧前不应闪成默认箭头，下一帧应直接画成悬停底色。
	rev.Set(1)
	if cur := tt.Cursor(); cur != s.CursorPointer {
		t.Fatalf("cursor flashed to %v immediately after Dynamic rebuild", cur)
	}
	tt.Frame()
	if cur := tt.Cursor(); cur != s.CursorPointer {
		t.Fatalf("cursor after rebuild Frame = %v, want CursorPointer", cur)
	}
	if gotPx := tt.Image().RGBAAt(180, 18); gotPx != wantPx {
		t.Fatalf("rebuilt hovered row painted %v, want %v (unhovered flash)", gotPx, wantPx)
	}
}

// TestPressBeforeUnlaidAttachedLayerDoesNotDismiss 验证新挂载的 AttachTo 浮层在首帧布局前收到点击时，
// pressOutside 会先完成布局，不会把点击误判为浮层外从而关闭下层菜单。Posse。
func TestPressBeforeUnlaidAttachedLayerDoesNotDismiss(t *testing.T) {
	open := NewSignal(false)
	clicked := false
	tt := NewTester(func() {
		Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(20)).Children(func() {
			anchor := Button("Open").Style(s.Width(80), s.Height(28)).OnClick(func() {
				open.Set(true)
			})
			DynamicOn(open.Get, func(on bool) {
				if !on {
					return
				}
				AttachTo(anchor, Placement{Side: SideBottom, Align: s.Start, Offset: 4}, func(menu Element) {
					menu.Style(s.Width(160), s.Height(80), s.Background(s.RGB(40, 40, 40)))
					menu.OnPressOutside(func() { open.Set(false) })
					menu.Children(func() {
						item := Box().Style(s.Width(160), s.Height(32)).Children(func() { Text("Codex") })
						AttachTo(item, Placement{Side: SideRight, Align: s.Start, Offset: 4}, func(sub Element) {
							sub.Style(s.Width(140), s.Height(60), s.Background(s.RGB(50, 50, 50)))
							sub.Children(func() {
								Button("PickModel").Style(s.Width(120), s.Height(32)).OnClick(func() {
									clicked = true
								})
							})
						})
					})
				})
			})
		})
	}, 500, 300)
	tt.Frame()

	// 先打开一次记住目标按钮位置，再关闭并重开但不跑 Frame（模拟 markDirty 重建后、首帧布局前到达的点击）。
	open.Set(true)
	tt.Frame()
	r, ok := tt.Find("PickModel")
	if !ok {
		t.Fatal("PickModel not found")
	}
	pt := Point{r.X + r.W/2, r.Y + r.H/2}

	open.Set(false)
	tt.Frame()
	open.Set(true)
	// 不调用 tt.Frame()，直接在新浮层未布局时点击目标按钮。
	tt.Press(pt, 0)
	tt.Frame()
	tt.Release(pt)
	tt.Frame()

	if !open.Peek() {
		t.Fatal("unlaid attached layer dismissed menu on press inside its real bounds")
	}
	if !clicked {
		t.Fatal("button inside freshly mounted attached layer did not receive OnClick")
	}
}
