package ui

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
)

// TrackScroll 跨 Dynamic 重建恢复先前滚动位置时，应静默回填而不闪现覆盖式滚动条；
// 显式 ScrollTo 与用户滚轮仍正常闪现滚动条。
func TestTrackScrollRestoreDoesNotFlashScrollbar(t *testing.T) {
	rev := NewSignal(0)
	st := NewScrollState()
	tt := NewTester(func() {
		Dynamic(func() {
			_ = rev.Get()
			ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(st).Children(func() {
				Column().Children(func() {
					for range 40 {
						Box().Style(s.Height(40))
					}
				})
			})
		})
	}, 300, 400)
	tt.Frame()

	// 1. 用户滚轮滚动应触发覆盖式滚动条闪现。
	tt.Wheel(Point{150, 200}, 0, 120, false, 0)
	tt.Frame()
	if st.PeekY() <= 0 {
		t.Fatalf("expected non-zero scroll offset after wheel, got %v", st.PeekY())
	}
	if len(tt.e.barFlashes) == 0 {
		t.Fatalf("expected overlay scrollbar flash after wheel scroll")
	}

	// 2. 等待滚动条闪现彻底淡出。
	tt.Advance(barFlashHold + barFlashFade + 100*time.Millisecond)
	tt.Frame()
	if len(tt.e.barFlashes) != 0 {
		t.Fatalf("expected scrollbar flash cleared after fade, got %d", len(tt.e.barFlashes))
	}

	// 3. 触发 Dynamic 重建，ScrollView 重新挂载并经 TrackScroll 恢复原位置：不应闪现滚动条。
	wantY := st.PeekY()
	rev.Set(1)
	tt.Frame()
	tt.Frame()
	if st.PeekY() != wantY {
		t.Fatalf("restored scroll offset = %v, want %v", st.PeekY(), wantY)
	}
	if len(tt.e.barFlashes) != 0 {
		t.Fatalf("TrackScroll remount restore unexpectedly flashed scrollbar: %+v", tt.e.barFlashes)
	}

	// 4. 显式 ScrollTo 仍应正常闪现滚动条。
	st.ScrollTo(0, wantY+80)
	tt.Frame()
	if st.PeekY() != wantY+80 {
		t.Fatalf("explicit ScrollTo offset = %v, want %v", st.PeekY(), wantY+80)
	}
	if len(tt.e.barFlashes) == 0 {
		t.Fatalf("expected explicit ScrollTo to flash scrollbar")
	}
}
