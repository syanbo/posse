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

// TestListTrackScrollDoesNotClobberExplicitScrollTo 验证重建后的虚拟列表同时调用
// TrackScroll(st) 与显式 list.ScrollTo 时，wantRestore 不会把新跳转覆盖回旧行；
// 而不带显式 ScrollTo 的重建或换绑 ScrollState 仍能正常恢复原行。 (Posse)
func TestListTrackScrollDoesNotClobberExplicitScrollTo(t *testing.T) {
	items := make([]int, 120)
	for i := range items {
		items[i] = i
	}
	rev := NewSignal(0)
	jumpTo := -1
	st := NewScrollState()
	tt := NewTester(func() {
		Dynamic(func() {
			_ = rev.Get()
			l := List(items, func(v int) int { return v }, func(v int, _ ListRow) {
				Box().Style(s.Height(36)).Children(func() {
					Text("row")
				})
			}).Style(s.Width(s.Fill), s.Height(s.Fill))
			l.TrackScroll(st)
			if jumpTo >= 0 {
				l.ScrollTo(jumpTo, s.Start)
				jumpTo = -1
			}
		})
	}, 240, 200)
	tt.Frame()

	// 1. 先滚到底部附近并记录滚动位置。
	st.ScrollTo(0, 3000)
	tt.Frame()
	tt.Frame()
	bottomY := st.PeekY()
	if bottomY < 1000 {
		t.Fatalf("expected list near bottom, got y=%v", bottomY)
	}

	// 2. 不带显式 ScrollTo 重建：TrackScroll 应恢复到原底部位置。
	rev.Set(1)
	tt.Frame()
	if st.PeekY() < 1000 {
		t.Fatalf("remount without explicit ScrollTo lost scroll position: got y=%v want ~%v", st.PeekY(), bottomY)
	}

	// 3. 重建并同帧显式 ScrollTo(0)：wantRestore 不得把列表覆盖回底部。
	jumpTo = 0
	rev.Set(2)
	tt.Frame()
	if st.PeekY() > 40 {
		t.Fatalf("TrackScroll wantRestore clobbered explicit list.ScrollTo(0): got y=%v", st.PeekY())
	}

	// 4. 复用的稳定 List 在显式 ScrollTo 后换绑到另一份已有滚动位置的 ScrollState，应正常恢复。
	other := NewScrollState()
	other.row = rowPlace{i: 60, off: 0, ok: true}
	other.place.Set(scrollPlace{y: 2160, maxY: 4000})
	var stableList *ListElement[int, int]
	tt2 := NewTester(func() {
		stableList = List(items, func(v int) int { return v }, func(v int, _ ListRow) {
			Box().Style(s.Height(36)).Children(func() { Text("row") })
		}).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 240, 200)
	tt2.Frame()
	stableList.ScrollTo(2, s.Start)
	tt2.Frame()
	stableList.TrackScroll(other)
	tt2.Frame()
	if other.PeekY() < 1000 {
		t.Fatalf("rebound TrackScroll on reused list failed to restore after earlier ScrollTo: got y=%v", other.PeekY())
	}
}
