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
