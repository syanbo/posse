package terminal

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TestTerminalScrollbarHoverAndScrollFlash 验证终端覆盖式滚动条（Mode B）：
// 被动输出与悬停内容区隐藏；右边缘热区悬停平滑淡入/离开淡出；滚轮与拖出松手淡入→停留→淡出；
// 支持 ReduceMotion 瞬切与 AlwaysShowScrollbars 常驻。 (Posse)
func TestTerminalScrollbarHoverAndScrollFlash(t *testing.T) {
	if err := Load(); err != nil {
		t.Skip(err)
	}
	term, err := New(Options{ReadOnly: true})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	defer term.Close()

	tt := ui.NewTester(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			View(term).Style(style.Width(300), style.Height(style.Fill))
			ui.Box().Style(style.Grow(1), style.Height(style.Fill))
		})
	}, 400, 200)
	tt.Frame()

	var sb strings.Builder
	for i := range 80 {
		fmt.Fprintf(&sb, "line %03d\r\n", i)
	}
	term.Feed([]byte(sb.String()))
	tt.Frame()
	tt.Frame()

	v := term.v
	if v == nil || v.scrollbar.Total <= v.scrollbar.Len {
		t.Fatalf("expected mounted terminal with scrollback, v=%v", v)
	}

	// 1. 区域外与内容区内部均保持隐藏。
	tt.MoveTo(ui.Point{X: 350, Y: 100})
	tt.Frame()
	tt.MoveTo(ui.Point{X: 120, Y: 100})
	tt.Frame()
	if !v.inView || v.barHover || v.barAlpha != 0 {
		t.Fatalf("interior hover: inView=%v barHover=%v alpha=%v", v.inView, v.barHover, v.barAlpha)
	}

	// 2. 右边缘热区淡入并稳态注销，回内容区后淡出归零。
	tt.MoveTo(ui.Point{X: 296, Y: 100})
	tt.Advance(40 * time.Millisecond)
	if !v.barHover || v.barAlpha <= 0 || v.barAlpha >= 1 {
		t.Fatalf("right strip fade-in: barHover=%v alpha=%v", v.barHover, v.barAlpha)
	}
	tt.Advance(ui.ScrollbarFadeIn)
	if v.barAlpha < 0.99 || v.barFade.Active() {
		t.Fatalf("right strip settled: alpha=%v active=%v", v.barAlpha, v.barFade.Active())
	}
	tt.MoveTo(ui.Point{X: 120, Y: 100})
	tt.Advance(ui.ScrollbarHoverFadeOut + 40*time.Millisecond)
	if v.barAlpha != 0 || v.barFade.Active() {
		t.Fatalf("leave right strip: alpha=%v active=%v", v.barAlpha, v.barFade.Active())
	}

	// 3. 滚轮与拖拽松手淡入→停留→淡出。
	tt.Wheel(ui.Point{X: 120, Y: 100}, 0, -120, false, 0)
	tt.Advance(40 * time.Millisecond)
	if v.barAlpha <= 0 || v.barAlpha >= 1 {
		t.Fatalf("wheel fade-in: alpha=%v", v.barAlpha)
	}
	tt.Advance(ui.ScrollbarFadeIn + barFlashHold + barFlashFade + 100*time.Millisecond)
	if v.barAlpha != 0 || v.barFade.Active() {
		t.Fatalf("wheel fade-out: alpha=%v active=%v", v.barAlpha, v.barFade.Active())
	}
	tt.MoveTo(ui.Point{X: 296, Y: 100})
	tt.Frame()
	tt.Press(ui.Point{X: 296, Y: 100}, 0)
	tt.MoveTo(ui.Point{X: 296, Y: 140})
	tt.Frame()
	if !v.barHeld || v.barAlpha < 0.99 {
		t.Fatalf("drag snap: barHeld=%v alpha=%v", v.barHeld, v.barAlpha)
	}
	tt.MoveTo(ui.Point{X: 350, Y: 140})
	tt.Release(ui.Point{X: 350, Y: 140})
	tt.Advance(barFlashHold + barFlashFade + 100*time.Millisecond)
	if v.barAlpha != 0 || v.barFade.Active() {
		t.Fatalf("drag release fade-out: alpha=%v active=%v", v.barAlpha, v.barFade.Active())
	}

	// 4. ReduceMotion 瞬切；AlwaysShowScrollbars 常驻 1.0。
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.MoveTo(ui.Point{X: 296, Y: 100})
	tt.Frame()
	if v.barAlpha != 1 || v.barFade.Active() {
		t.Fatalf("ReduceMotion hover: alpha=%v active=%v", v.barAlpha, v.barFade.Active())
	}
	tt.SetPreferences(ui.Preferences{AlwaysShowScrollbars: true})
	tt.MoveTo(ui.Point{X: 350, Y: 100})
	tt.Frame()
	if v.barAlpha != 1 {
		t.Fatalf("AlwaysShowScrollbars alpha = %v, want 1", v.barAlpha)
	}
}
