package ui

import (
	"fmt"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
)

// 验证前插旧页后同帧发起带动画 ScrollTo（非 instant 真机路径）不会按未同步的旧 anchor 反向俯冲。
func TestPosseGlideToAfterPrependDoesNotDiveDownward(t *testing.T) {
	items := NewSignalFunc(makeStartReachRows(20, 40), nil)
	st := NewScrollState()
	var list *ListElement[string, string]
	tt := NewTester(func() {
		list = List(items, func(v string) string { return v }, func(v string, _ ListRow) {
			Box().Style(s.Height(60)).Children(func() { Text(v) })
		}).EstimatedRowHeight(60).Style(s.Width(s.Fill), s.Height(s.Fill))
		list.TrackScroll(st)
	}, 320, 300)
	tt.Frame()
	// 停在顶部第 0 行（k20）
	if st.PeekY() != 0 {
		t.Fatalf("expected initial top Y=0, got %v", st.PeekY())
	}

	// 模拟真实桌面窗口（instant=false）在前插 20 行后同帧调用带动画 ScrollTo(18, style.Start)
	tt.e.instant = false
	items.Set(makeStartReachRows(0, 40))
	list.HoldPlace()
	list.ScrollTo(18, s.Start, Animation{Duration: 180 * time.Millisecond, Ease: EaseOut})
	tt.Frame()

	// 动画起点应从同步后的旧首行偏移（~1200）向上滑向第 18 行（~1080），绝不朝底部俯冲（> 1250）
	maxYSeen := st.PeekY()
	for range 12 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
		if y := st.PeekY(); y > maxYSeen {
			maxYSeen = y
		}
	}
	if maxYSeen > 1250 {
		t.Fatalf("animated ScrollTo after prepend dived downward: maxY=%v (want <= 1250)", maxYSeen)
	}
	if got := st.PeekY(); got < 1020 || got > 1140 {
		t.Fatalf("expected animated ScrollTo to land near row 18 (~1080), got %v", got)
	}
}

// 验证 List.NearStart / NearStartPx / StartReached：
// 1. 程序化 ScrollTo(0) 与向下滚动均不触发；
// 2. 触控板/滚轮/键盘 PageUp 向上滚动进入顶部缓冲即触发一次，前插增行后重新武装；
// 3. 已在顶部（Y==0）时继续向上滚轮也能触发。
func TestPosseListStartReachedDirectionsAndSources(t *testing.T) {
	items := NewSignalFunc(makeStartReachRows(20, 50), nil)
	st := NewScrollState()
	hits := 0
	var list *ListElement[string, string]
	tt := NewTester(func() {
		list = List(items, func(v string) string { return v }, func(v string, _ ListRow) {
			Box().Style(s.Height(60)).Children(func() { Text(v) })
		}).NearStart(3).NearStartPx(180).StartReached(func(int) {
			hits++
		}).Style(s.Width(s.Fill), s.Height(s.Fill))
		list.Focusable()
		list.TrackScroll(st)
	}, 320, 300)
	tt.Frame()

	// 1. 初始在顶部、向下滚、程序化 ScrollTo(0) 均不得触发 StartReached
	tt.Scroll(Point{160, 150}, 0, 200)
	tt.Frame()
	if hits != 0 {
		t.Fatalf("downward scroll triggered StartReached: hits=%d", hits)
	}
	list.ScrollTo(0, s.Start)
	tt.Frame()
	if hits != 0 {
		t.Fatalf("programmatic ScrollTo(0) triggered StartReached: hits=%d", hits)
	}

	// 2. 滚到中部后通过触控板向上滚进入近顶区 -> 触发 1 次
	list.ScrollTo(15, s.Start)
	tt.Frame()
	for range 8 {
		tt.Scroll(Point{160, 150}, 0, -180)
		tt.Frame()
		if hits > 0 {
			break
		}
	}
	if hits != 1 {
		t.Fatalf("expected 1 StartReached on upward scroll, got %d", hits)
	}

	// 3. 前插新行后跳到中部，用键盘 PageUp 上翻近顶 -> 再次触发
	items.Set(makeStartReachRows(0, 50))
	tt.Frame()
	list.ScrollTo(12, s.Start)
	list.Focus()
	tt.Frame()
	beforeKey := hits
	for range 8 {
		tt.Key(0, KeyPageUp)
		tt.Frame()
		if hits > beforeKey {
			break
		}
	}
	if hits != beforeKey+1 {
		t.Fatalf("expected keyboard PageUp to trigger StartReached, hits=%d->%d focused=%v y=%v first=%d", beforeKey, hits, list.Focused(), st.PeekY(), list.v.first)
	}

	// 4. 已停在顶部 Y==0 时再向上推一次滚轮 -> 触发 bumpAtStart
	list.ScrollTo(0, s.Start)
	tt.Frame()
	beforeBump := hits
	tt.Scroll(Point{160, 150}, 0, -60)
	tt.Frame()
	if hits != beforeBump+1 {
		t.Fatalf("expected upward scroll at Y==0 to trigger StartReached, hits=%d->%d", beforeBump, hits)
	}
}

func makeStartReachRows(from, to int) []string {
	out := make([]string, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, fmt.Sprintf("k%02d", i))
	}
	return out
}
