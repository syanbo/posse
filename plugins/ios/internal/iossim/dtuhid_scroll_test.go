package iossim

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordedTouch struct {
	action TouchAction
	x, y   int
}

func TestScrollAggregatorDeadzoneAndPhaseInertia(t *testing.T) {
	var mu sync.Mutex
	var events []recordedTouch
	agg := NewScrollAggregator(func(action TouchAction, x, y, _, _ int) error {
		mu.Lock()
		events = append(events, recordedTouch{action: action, x: x, y: y})
		mu.Unlock()
		return nil
	}, func() float64 { return 2.0 })
	agg.sleepFn = func(time.Duration) {}

	// 1. 轻触低于 9pt 死区即 ended：必须产出 0 条触摸（绝不误点）
	agg.Handle(ScrollInput{X: 300, Y: 600, Width: 780, Height: 1688, Precise: true, Phase: "began"})
	agg.Handle(ScrollInput{X: 300, Y: 600, Width: 780, Height: 1688, DeltaY: -3, Precise: true, Phase: "changed"})
	agg.Handle(ScrollInput{X: 300, Y: 600, Width: 780, Height: 1688, Precise: true, Phase: "ended"})
	mu.Lock()
	if len(events) != 0 {
		t.Fatalf("sub-deadzone gesture must emit 0 touches, got %+v", events)
	}
	mu.Unlock()

	// 2. 越过死区 + 锁定纵轴 + Phase=ended 立即抬手保留惯性
	agg.Handle(ScrollInput{X: 10, Y: 10, Width: 780, Height: 1688, Precise: true, Phase: "began"})
	agg.Handle(ScrollInput{X: 10, Y: 10, Width: 780, Height: 1688, DeltaX: 2, DeltaY: -15, Precise: true, Phase: "changed"})
	agg.Handle(ScrollInput{X: 10, Y: 10, Width: 780, Height: 1688, DeltaX: 5, DeltaY: -20, Precise: true, Phase: "changed"})
	agg.Handle(ScrollInput{X: 10, Y: 10, Width: 780, Height: 1688, Precise: true, Phase: "ended"})

	mu.Lock()
	defer mu.Unlock()
	if len(events) < 4 {
		t.Fatalf("expected down + moves + up, got %+v", events)
	}
	if events[0].action != TouchDown {
		t.Fatalf("first event must be TouchDown, got %+v", events[0])
	}
	// 锚点必须被钳制到安全区内（left>=64, top>=120）
	if events[0].x < 64 || events[0].y < 120 {
		t.Fatalf("anchor violated safe margins: %+v", events[0])
	}
	// 主轴锁定时 X 不漂移
	if events[1].x != events[0].x || events[2].x != events[0].x {
		t.Fatalf("vertical axis lock failed: %+v", events)
	}
	if events[len(events)-1].action != TouchUp {
		t.Fatalf("last event must be TouchUp, got %+v", events[len(events)-1])
	}
}

func TestScrollAggregatorPreemptAndReanchor(t *testing.T) {
	var mu sync.Mutex
	var events []recordedTouch
	agg := NewScrollAggregator(func(action TouchAction, x, y, _, _ int) error {
		mu.Lock()
		events = append(events, recordedTouch{action: action, x: x, y: y})
		mu.Unlock()
		return nil
	}, func() float64 { return 1.0 })
	agg.sleepFn = func(time.Duration) {}

	// 向下大幅滚动超过底部安全区，验证自动零速停顿并重锚
	agg.Handle(ScrollInput{X: 200, Y: 700, Width: 390, Height: 844, Precise: true, Phase: "began"})
	agg.Handle(ScrollInput{X: 200, Y: 700, Width: 390, Height: 844, DeltaY: 20, Precise: true, Phase: "changed"})
	agg.Handle(ScrollInput{X: 200, Y: 700, Width: 390, Height: 844, DeltaY: 200, Precise: true, Phase: "changed"})
	agg.Preempt()

	mu.Lock()
	defer mu.Unlock()
	downs, ups := 0, 0
	for _, ev := range events {
		if ev.action == TouchDown {
			downs++
		}
		if ev.action == TouchUp {
			ups++
		}
	}
	if downs < 2 || downs != ups {
		t.Fatalf("expected re-anchor (>=2 downs) and balanced ups, downs=%d ups=%d events=%+v", downs, ups, events)
	}
}

func TestDiscreteWheelDeltaConservation(t *testing.T) {
	// P0-2 回归：连续 2 格鼠标滚轮（间隔 30ms）不得丢行程、不得在 worker 退出后滞留 wheelDY。
	var mu sync.Mutex
	var events []recordedTouch
	agg := NewScrollAggregator(func(action TouchAction, x, y, _, _ int) error {
		mu.Lock()
		events = append(events, recordedTouch{action: action, x: x, y: y})
		mu.Unlock()
		return nil
	}, func() float64 { return 1.0 })
	agg.sleepFn = func(time.Duration) { time.Sleep(15 * time.Millisecond) }

	// 每格 DeltaY=40 → 72px，连续 2 格预期总位移约 144px
	agg.Handle(ScrollInput{X: 200, Y: 200, Width: 390, Height: 844, DeltaY: 40, Precise: false})
	time.Sleep(30 * time.Millisecond)
	agg.Handle(ScrollInput{X: 200, Y: 200, Width: 390, Height: 844, DeltaY: 40, Precise: false})

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		agg.mu.Lock()
		done := !agg.wheelBusy && math.Abs(agg.wheelDY) < 1
		agg.mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	agg.mu.Lock()
	remDY, busy := agg.wheelDY, agg.wheelBusy
	agg.mu.Unlock()
	if busy || math.Abs(remDY) >= 1 {
		t.Fatalf("wheel worker left pending state: busy=%v remDY=%v", busy, remDY)
	}

	mu.Lock()
	defer mu.Unlock()
	var totalTravel float64
	var downY int
	inStroke := false
	for _, ev := range events {
		switch ev.action {
		case TouchDown:
			if inStroke {
				t.Fatalf("back-to-back TouchDown in discrete wheel: %+v", events)
			}
			inStroke = true
			downY = ev.y
		case TouchUp:
			if !inStroke {
				t.Fatalf("orphan TouchUp in discrete wheel: %+v", events)
			}
			totalTravel += float64(ev.y - downY)
			inStroke = false
		}
	}
	if inStroke {
		t.Fatalf("unbalanced discrete wheel stroke: %+v", events)
	}
	if math.Abs(totalTravel-144) > 3 {
		t.Fatalf("discrete wheel lost delta: travelled=%.1f px, want ~144 px (events=%+v)", totalTravel, events)
	}
}

func TestDiscreteWheelZeroFramesAfterPreempt(t *testing.T) {
	// P0-2 回归：Preempt() 返回后后台滚轮 worker 绝不再发出任何 Move/Up 帧。
	var preempted atomic.Bool
	var afterPreempt atomic.Int32
	var mu sync.Mutex
	var events []recordedTouch

	agg := NewScrollAggregator(func(action TouchAction, x, y, _, _ int) error {
		if preempted.Load() {
			afterPreempt.Add(1)
		}
		mu.Lock()
		events = append(events, recordedTouch{action: action, x: x, y: y})
		mu.Unlock()
		return nil
	}, func() float64 { return 1.0 })
	agg.sleepFn = func(time.Duration) { time.Sleep(15 * time.Millisecond) }

	agg.Handle(ScrollInput{X: 200, Y: 200, Width: 390, Height: 844, DeltaY: 40, Precise: false})
	time.Sleep(25 * time.Millisecond)

	agg.Preempt()
	preempted.Store(true)

	// 等待足够长的时间让 worker 退出，确认绝不再产生任何帧。
	time.Sleep(150 * time.Millisecond)
	if n := afterPreempt.Load(); n != 0 {
		t.Fatalf("wheel worker emitted %d frames after Preempt()", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 || events[len(events)-1].action != TouchUp {
		t.Fatalf("Preempt must synchronously end active wheel stroke with TouchUp, got %+v", events)
	}
}

func TestDiscreteWheelAndIdleScrollReleaseArbiter(t *testing.T) {
	// P0-1 回归：离散滚轮结束与无 Phase 精准滚轮空闲抬手后，arbiter 必须回到 ownerNone，CLI 立刻拿权。
	arb := newDigitizerArbiter()
	ctx := context.Background()
	var scrollEp atomic.Uint64

	agg := NewScrollAggregator(func(TouchAction, int, int, int, int) error { return nil }, func() float64 { return 1.0 })
	agg.sleepFn = func(time.Duration) { time.Sleep(5 * time.Millisecond) }
	agg.idleDelay = 30 * time.Millisecond
	agg.SetLifecycleHooks(func() bool {
		ep, _, ok := arb.Claim(ctx, ownerScroll, 0)
		if !ok {
			return false
		}
		scrollEp.Store(ep)
		return true
	}, func() {
		arb.ReleaseEpoch(ownerScroll, scrollEp.Swap(0))
	})

	// 1. 离散鼠标滚轮完成后，owner 必须已归位（甚至连 ownerScroll 再次拿权也会返回 prev=ownerNone）
	agg.Handle(ScrollInput{X: 200, Y: 400, Width: 390, Height: 844, DeltaY: 40, Precise: false})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		agg.mu.Lock()
		busy := agg.wheelBusy
		agg.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	ep, prev, ok := arb.Claim(ctx, ownerCLI, 0)
	if !ok || prev != ownerNone {
		t.Fatalf("arbiter must be ownerNone after discrete wheel finishes, got ok=%v prev=%v", ok, prev)
	}
	arb.ReleaseEpoch(ownerCLI, ep)

	// 2. 无 Phase 精准滚轮依赖空闲定时器抬手后，owner 也必须归位
	agg.Handle(ScrollInput{X: 200, Y: 400, Width: 390, Height: 844, DeltaY: -30, Precise: true})
	time.Sleep(80 * time.Millisecond)
	ep, prev, ok = arb.Claim(ctx, ownerCLI, 0)
	if !ok || prev != ownerNone {
		t.Fatalf("arbiter must be ownerNone after idle lift, got ok=%v prev=%v", ok, prev)
	}
	arb.ReleaseEpoch(ownerCLI, ep)
}

func TestTouchPointerMergerHostPinchOrder(t *testing.T) {
	// P1-1 + P2-4：宿主捏合先发 pointer 2 再发 pointer 1，合并后绝无前置单指 start、move 不翻倍且双点同步、仅发 1 次 TouchTwo(Up)。
	var merger TouchPointerMerger
	var singleCalls int
	type twoEvt struct {
		action         TouchAction
		x1, y1, x2, y2 int
	}
	var twoEvents []twoEvt
	sink := PointerTouchSink{
		Touch: func(TouchAction, int, int, int, int) error {
			singleCalls++
			return nil
		},
		TouchTwo: func(a TouchAction, x1, y1, x2, y2, _, _ int) error {
			twoEvents = append(twoEvents, twoEvt{action: a, x1: x1, y1: y1, x2: x2, y2: y2})
			return nil
		},
	}

	_ = merger.Handle(2, TouchDown, 290, 200, 390, 844, sink)
	_ = merger.Handle(1, TouchDown, 100, 200, 390, 844, sink)
	_ = merger.Handle(2, TouchMove, 310, 200, 390, 844, sink)
	_ = merger.Handle(1, TouchMove, 80, 200, 390, 844, sink)
	_ = merger.Handle(2, TouchUp, 310, 200, 390, 844, sink)
	_ = merger.Handle(1, TouchUp, 80, 200, 390, 844, sink)

	if singleCalls != 0 {
		t.Fatalf("host pinch order must emit 0 single-finger events, got %d", singleCalls)
	}
	if len(twoEvents) != 3 {
		t.Fatalf("expected exactly 3 two-finger events (Down, Move, Up), got %+v", twoEvents)
	}
	if twoEvents[0].action != TouchDown || twoEvents[0].x1 != 100 || twoEvents[0].x2 != 290 {
		t.Fatalf("unexpected Down: %+v", twoEvents[0])
	}
	if twoEvents[1].action != TouchMove || twoEvents[1].x1 != 80 || twoEvents[1].x2 != 310 {
		t.Fatalf("unexpected Move (must contain both fresh coords): %+v", twoEvents[1])
	}
	if twoEvents[2].action != TouchUp || twoEvents[2].x1 != 80 || twoEvents[2].x2 != 310 {
		t.Fatalf("unexpected Up: %+v", twoEvents[2])
	}
	if merger.Active() {
		t.Fatal("merger must be inactive after both fingers lift")
	}
}
