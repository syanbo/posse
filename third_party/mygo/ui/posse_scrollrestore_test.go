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

// TestOverlayScrollbarHoverAndScrollFlash 验证覆盖式滚动条默认隐藏：
// 指针在容器外时隐藏，移入可滚动区域立即显示并支持拖拽，移出后隐藏；
// 拖拽松手移出后短暂闪现并淡出。 (Posse)
func TestOverlayScrollbarHoverAndScrollFlash(t *testing.T) {
	st := NewScrollState()
	var sc Element
	tt := NewTester(func() {
		Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			sc = ScrollView().Style(s.Width(200), s.Height(s.Fill)).TrackScroll(st).Children(func() {
				Column().Children(func() {
					for range 40 {
						Box().Style(s.Height(40))
					}
				})
			})
			Box().Style(s.Grow(1), s.Height(s.Fill))
		})
	}, 300, 400)
	tt.Frame()

	id := sc.node()
	xe := tt.e.ext[id]
	if id == 0 || xe == nil {
		t.Fatal("expected mounted ScrollView node")
	}

	// 1. 指针在可滚动区域外：滚动条隐藏。
	tt.MoveTo(Point{260, 200})
	tt.Frame()
	if tt.e.barsShown(id, xe) || tt.e.barFlashAlpha(id) > 0 {
		t.Fatalf("expected scrollbar hidden outside scroll view, shown=%v flash=%v", tt.e.barsShown(id, xe), tt.e.barFlashAlpha(id))
	}

	// 2. 指针移入可滚动内容区：滚动条立即显示；移出后恢复隐藏。
	tt.MoveTo(Point{100, 200})
	tt.Frame()
	if !tt.e.barsShown(id, xe) {
		t.Fatal("expected scrollbar visible when hovering scrollable area")
	}
	tt.MoveTo(Point{260, 200})
	tt.Frame()
	if tt.e.barsShown(id, xe) {
		t.Fatal("expected scrollbar hidden after leaving scrollable area")
	}

	// 3. 移到右侧滚动条轨道可拖拽，拖拽后移出容器松手短暂闪现并淡出。
	tt.MoveTo(Point{196, 40})
	tt.Frame()
	if !tt.e.barsShown(id, xe) {
		t.Fatal("expected scrollbar visible when hovering track strip")
	}
	before := st.PeekY()
	tt.Press(Point{196, 40}, 0)
	tt.MoveTo(Point{196, 220})
	tt.Frame()
	if st.PeekY() <= before {
		t.Fatalf("expected dragging scrollbar to scroll down: before=%v after=%v", before, st.PeekY())
	}
	tt.MoveTo(Point{260, 220})
	tt.Release(Point{260, 220})
	tt.Frame()
	if tt.e.barFlashAlpha(id) < 0.99 {
		t.Fatalf("expected brief flash after off-view drag release, got alpha=%v", tt.e.barFlashAlpha(id))
	}
	tt.Advance(barFlashHold + barFlashFade + 100*time.Millisecond)
	tt.Frame()
	if tt.e.barsShown(id, xe) || tt.e.barFlashAlpha(id) > 0 {
		t.Fatalf("expected scrollbar hidden after drag release fade, shown=%v flash=%v", tt.e.barsShown(id, xe), tt.e.barFlashAlpha(id))
	}
}

// TestListScrollToRelayedAcrossSameFrameRebuild 验证虚拟列表在事件回调里先调
// list.ScrollTo(i, 0) 再触发同帧 Dynamic 重建时，滚动目标经 ScrollState 接力给新 List，
// 且相对原视口做最小滚动（上下键盘导航跟随滚动且不跳回顶部）。 (Posse)
func TestListScrollToRelayedAcrossSameFrameRebuild(t *testing.T) {
	items := make([]int, 80)
	for i := range items {
		items[i] = i
	}
	rev := NewSignal(0)
	cur := 0
	st := NewScrollState()
	tt := NewTester(func() {
		Dynamic(func() {
			_ = rev.Get()
			l := List(items, func(v int) int { return v }, func(v int, _ ListRow) {
				Box().Style(s.Height(30)).Children(func() { Text("row") })
			}).Style(s.Width(s.Fill), s.Height(s.Fill))
			l.Focusable()
			l.TrackScroll(st)
			l.OnShortcut(0, KeyDown, func() {
				if cur+1 < len(items) {
					cur++
					l.ScrollTo(cur, 0)
					rev.Set(rev.Peek() + 1)
				}
			})
			l.OnShortcut(0, KeyUp, func() {
				if cur > 0 {
					cur--
					l.ScrollTo(cur, 0)
					rev.Set(rev.Peek() + 1)
				}
			})
			l.AutoFocus()
		})
	}, 240, 180) // 180px 高可完整容纳 6 行（每行 30px）
	tt.Frame()

	// 1. 连续按 ↓ 走出首屏（第 0..5 行可见，走到第 10 行应向下滚动约 5 行 = 150px）。
	for range 10 {
		tt.Key(0, KeyDown)
		tt.Frame()
	}
	if cur != 10 {
		t.Fatalf("cur = %d, want 10", cur)
	}
	yDown := st.PeekY()
	if yDown < 120 || yDown > 180 {
		t.Fatalf("expected list scrolled down to follow KeyDown (row 10), got y=%v", yDown)
	}

	// 2. 往回按 ↑ 移动到仍在视口内的行（第 8 行）：不应发生跳动。
	tt.Key(0, KeyUp)
	tt.Frame()
	tt.Key(0, KeyUp)
	tt.Frame()
	if st.PeekY() != yDown {
		t.Fatalf("KeyUp within visible viewport jumped scroll: before=%v after=%v", yDown, st.PeekY())
	}

	// 3. 继续按 ↑ 走出视口上沿（走到第 3 行）：应向上滚动使第 3 行贴顶（约 90px）。
	for range 5 {
		tt.Key(0, KeyUp)
		tt.Frame()
	}
	if cur != 3 {
		t.Fatalf("cur = %d, want 3", cur)
	}
	yUp := st.PeekY()
	if yUp < 80 || yUp > 100 {
		t.Fatalf("expected list scrolled up to follow KeyUp (row 3), got y=%v", yUp)
	}

	// 4. 变高列表（行高 70px 远大于默认估算行高 24px）首次越过视口底边（第 5 行）即应立刻向下滚动，不得被估算值误判在屏内。
	revTall := NewSignal(0)
	curTall := 0
	stTall := NewScrollState()
	ttTall := NewTester(func() {
		Dynamic(func() {
			_ = revTall.Get()
			l := List(items, func(v int) int { return v }, func(v int, _ ListRow) {
				Box().Style(s.Height(70)).Children(func() { Text("tall") })
			}).Style(s.Width(s.Fill), s.Height(s.Fill))
			l.Focusable()
			l.TrackScroll(stTall)
			l.OnShortcut(0, KeyDown, func() {
				if curTall+1 < len(items) {
					curTall++
					l.ScrollTo(curTall, 0)
					revTall.Set(revTall.Peek() + 1)
				}
			})
			l.AutoFocus()
		})
	}, 240, 350) // 350px 刚好容纳 5 行（0..4）
	ttTall.Frame()
	for range 5 {
		ttTall.Key(0, KeyDown)
		ttTall.Frame()
	}
	if curTall != 5 {
		t.Fatalf("curTall = %d, want 5", curTall)
	}
	if y := stTall.PeekY(); y < 60 || y > 80 {
		t.Fatalf("expected tall rebuilt list to scroll 1 row (70px) on row 5, got y=%v", y)
	}
}

// TestPendingRowClearedOnOutOfBoundsRebuild 验证 ScrollTo 越界或被同帧缩短的列表忽略后，
// pendingRowSet 会被彻底清理，不会在后续恢复列表长度重建时误跳回旧行。 (Posse)
func TestPendingRowClearedOnOutOfBoundsRebuild(t *testing.T) {
	full := make([]int, 60)
	for i := range full {
		full[i] = i
	}
	count := NewSignal(len(full))
	st := NewScrollState()
	var list *ListElement[int, int]
	tt := NewTester(func() {
		Dynamic(func() {
			n := count.Get()
			list = List(full[:n], func(v int) int { return v }, func(v int, _ ListRow) {
				Box().Style(s.Height(24)).Children(func() { Text("row") })
			}).RowHeight(24).Style(s.Width(s.Fill), s.Height(s.Fill))
			list.TrackScroll(st)
		})
	}, 240, 240)
	tt.Frame()

	// 先请求跳到第 40 行，紧接着同帧将列表缩短到 5 行（40 越界），该接力应被丢弃而非残留。
	list.ScrollTo(40, 0)
	count.Set(5)
	tt.Frame()
	if st.pendingRowSet {
		t.Fatal("expected pendingRowSet cleared when target row is out of bounds after rebuild")
	}

	// 随后恢复到 60 行：不应被旧的 pendingRow=40 拉走，应留在顶部。
	count.Set(len(full))
	tt.Frame()
	if y := st.PeekY(); y != 0 {
		t.Fatalf("expected list to remain at top after restoring length, got y=%v", y)
	}
}
