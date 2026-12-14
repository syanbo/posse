package ui

import (
	"math"
	"testing"

	s "github.com/egoist/mygo/style"
)

// TestElementPointerThroughInnerOnPointerMove 验证 Element.Pointer 不受内层子元素
// 注册 OnPointerMove 截断影响，且能准确换算为相对自身的局部坐标。(Posse)
func TestElementPointerThroughInnerOnPointerMove(t *testing.T) {
	var outer Element
	innerMoves := 0
	tt := NewTester(func() {
		Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(40, 0, 0, 60)).Children(func() {
			outer = Box().Style(s.Width(300), s.Height(200), s.Padding(10)).Children(func() {
				Box().Style(s.Width(s.Fill), s.Height(s.Fill)).OnPointerMove(func(float32, float32) {
					innerMoves++
				})
			})
		})
	}, 500, 400)
	tt.Frame()

	// 初始鼠标未进入窗口时应返回 false
	if pt, ok := outer.Pointer(); ok {
		t.Fatalf("Pointer before move = (%v, true), want false", pt)
	}

	// 鼠标移到内层 Box 中央：(60+150, 40+120) -> 相对 outer 应为 (150, 120)
	tt.MoveTo(Point{X: 210, Y: 160})
	tt.Frame()
	if innerMoves == 0 {
		t.Fatal("expected inner OnPointerMove to fire")
	}
	pt, ok := outer.Pointer()
	if !ok {
		t.Fatal("outer.Pointer() returned false over inner OnPointerMove child")
	}
	if math.Abs(float64(pt.X-150)) > 1 || math.Abs(float64(pt.Y-120)) > 1 {
		t.Fatalf("outer.Pointer() = (%g, %g), want (~150, ~120)", pt.X, pt.Y)
	}
}

// TestElementPointerOnDirectPressWithoutMove 验证非激活窗口首点（无前置 Move 直接 Press/Release）
// 时，Element.Pointer() 仍能返回点击处局部坐标。(Posse)
func TestElementPointerOnDirectPressWithoutMove(t *testing.T) {
	var outer Element
	var got Point
	var gotOK bool
	tt := NewTester(func() {
		Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(40, 0, 0, 60)).Children(func() {
			outer = Box().Style(s.Width(300), s.Height(200)).Children(func() {
				Box().Style(s.Width(s.Fill), s.Height(s.Fill)).OnPointer(func(ev PointerEvent) {
					if ev.Kind == PointerRelease {
						got, gotOK = outer.Pointer()
					}
				})
			})
		})
	}, 500, 400)
	tt.Frame()

	// 直接 Press + Release，不先发 MoveTo
	tt.Press(Point{X: 220, Y: 180}, 0)
	tt.Release(Point{X: 220, Y: 180})
	tt.Frame()
	if !gotOK {
		t.Fatal("outer.Pointer() returned false during direct press/release without prior move")
	}
	if math.Abs(float64(got.X-160)) > 1 || math.Abs(float64(got.Y-140)) > 1 {
		t.Fatalf("outer.Pointer() = (%g, %g), want (~160, ~140)", got.X, got.Y)
	}
}
