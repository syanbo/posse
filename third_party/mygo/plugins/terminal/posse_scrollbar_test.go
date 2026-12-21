package terminal

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TestTerminalScrollbarHoverAndScrollFlash 验证终端滚动条默认隐藏，
// 仅收到新输出不常驻；鼠标移入终端区域时显示、移出隐藏；
// 拖拽松手离开或在区域外触发滚动后短暂闪现并淡出。 (Posse)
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

	// 写入足够多的行形成回滚区，普通输出不应让滚动条在未悬停时常驻或闪现。
	var sb strings.Builder
	for i := range 80 {
		fmt.Fprintf(&sb, "line %03d\r\n", i)
	}
	term.Feed([]byte(sb.String()))
	tt.Frame()
	tt.Frame()

	v := term.v
	if v == nil {
		t.Fatal("expected mounted terminal view")
	}
	if v.scrollbar.Total <= v.scrollbar.Len {
		t.Fatalf("expected scrollback overflow, got total=%d len=%d", v.scrollbar.Total, v.scrollbar.Len)
	}

	// 1. 指针停留在终端区域外：滚动条保持隐藏。
	tt.MoveTo(ui.Point{X: 350, Y: 100})
	tt.Frame()
	tt.Frame()
	if v.inView || v.barAlpha != 0 {
		t.Fatalf("expected hidden scrollbar outside terminal, got inView=%v barAlpha=%v", v.inView, v.barAlpha)
	}

	// 2. 指针移入终端内容区：滚动条立即显现；移出后隐藏。
	tt.MoveTo(ui.Point{X: 120, Y: 100})
	tt.Frame()
	tt.Frame()
	if !v.inView || v.barAlpha < 0.99 {
		t.Fatalf("expected scrollbar visible when hovering terminal, got inView=%v barAlpha=%v", v.inView, v.barAlpha)
	}
	tt.MoveTo(ui.Point{X: 350, Y: 100})
	tt.Frame()
	tt.Frame()
	if v.inView || v.barAlpha != 0 {
		t.Fatalf("expected scrollbar hidden after leaving terminal, got inView=%v barAlpha=%v", v.inView, v.barAlpha)
	}

	// 3. 滚轮滚动后移出终端：滚动条短暂闪现，停留+淡出后隐藏。
	tt.Wheel(ui.Point{X: 120, Y: 100}, 0, -120, false, 0)
	tt.MoveTo(ui.Point{X: 350, Y: 100})
	tt.Frame()
	tt.Frame()
	if v.barAlpha < 0.99 {
		t.Fatalf("expected scrollbar flash after wheel scroll and leave, got barAlpha=%v", v.barAlpha)
	}
	tt.Advance(barFlashHold + barFlashFade + 100*time.Millisecond)
	tt.Frame()
	tt.Frame()
	if v.barAlpha != 0 {
		t.Fatalf("expected scrollbar hidden after flash fade, got barAlpha=%v", v.barAlpha)
	}

	// 4. 拖拽滑块期间保持显示，拖出终端松手后短暂闪现并淡出。
	tt.MoveTo(ui.Point{X: 296, Y: 100})
	tt.Frame()
	if !v.barHover || v.barAlpha < 0.99 {
		t.Fatalf("expected scrollbar track hover visible, got barHover=%v barAlpha=%v", v.barHover, v.barAlpha)
	}
	tt.Press(ui.Point{X: 296, Y: 100}, 0)
	tt.MoveTo(ui.Point{X: 296, Y: 140})
	tt.Frame()
	if !v.barHeld || v.barAlpha < 0.99 {
		t.Fatalf("expected scrollbar visible while dragging, got barHeld=%v barAlpha=%v", v.barHeld, v.barAlpha)
	}
	tt.MoveTo(ui.Point{X: 350, Y: 140})
	tt.Release(ui.Point{X: 350, Y: 140})
	tt.Frame()
	tt.Frame()
	if v.barAlpha < 0.99 {
		t.Fatalf("expected brief flash after off-view drag release, got barAlpha=%v", v.barAlpha)
	}
	tt.Advance(barFlashHold + barFlashFade + 100*time.Millisecond)
	tt.Frame()
	tt.Frame()
	if v.barAlpha != 0 {
		t.Fatalf("expected scrollbar hidden after drag release fade, got barAlpha=%v", v.barAlpha)
	}
}
