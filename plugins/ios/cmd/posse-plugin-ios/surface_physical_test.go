package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"posse/plugins/ios/internal/ioscond"
	"posse/plugins/ios/internal/iosrunner"
)

func TestMapHostModsToRunnerMods(t *testing.T) {
	if got := mapHostModsToRunnerMods(0); len(got) != 0 {
		t.Fatalf("mods(0) = %v, want empty", got)
	}
	if got := mapHostModsToRunnerMods(hostModCtrl); !slices.Equal(got, []string{"command"}) {
		t.Fatalf("mods(Ctrl) = %v, want [command]", got)
	}
	if got := mapHostModsToRunnerMods(hostModSuper | hostModShift); !slices.Equal(got, []string{"command", "shift"}) {
		t.Fatalf("mods(Super|Shift) = %v, want [command shift]", got)
	}
	if got := mapHostModsToRunnerMods(hostModAlt); !slices.Equal(got, []string{"option"}) {
		t.Fatalf("mods(Alt) = %v, want [option]", got)
	}
}

func TestPhysicalLogicalScreenOrientation(t *testing.T) {
	sess := &iosrunner.Session{ScreenW: 393, ScreenH: 852}
	surf := &iosSurface{lastW: 1179, lastH: 2556}
	sw, sh := physicalLogicalScreen(surf, sess)
	if sw != 393 || sh != 852 {
		t.Fatalf("portrait = (%v,%v), want (393,852)", sw, sh)
	}
	surf.lastW, surf.lastH = 2556, 1179
	sw, sh = physicalLogicalScreen(surf, sess)
	if sw != 852 || sh != 393 {
		t.Fatalf("landscape = (%v,%v), want (852,393)", sw, sh)
	}
}

func TestPhysicalGestureScrollLatestWins(t *testing.T) {
	g := newPhysicalGestureAgg()
	defer g.close()
	g.scrollDelay = 10 * time.Millisecond

	sess := &iosrunner.Session{ScreenW: 400, ScreenH: 800}
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var mu sync.Mutex
	var calls int
	var lastDY float64

	dispatch := func(_, y1, _, y2 float64, _ int) {
		mu.Lock()
		calls++
		c := calls
		lastDY = y2 - y1
		mu.Unlock()
		started <- struct{}{}
		if c == 1 {
			<-release
		}
	}

	g.recordScroll(200, 400, 0, 40, 400, 800, sess, nil, dispatch)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first scroll dispatch")
	}

	// 在第一笔滑动尚未结束时连续发送 8 次滚轮事件，应合并为最多 1 笔最新增量，绝不积压 8 笔。
	for range 8 {
		g.recordScroll(200, 400, 0, 15, 400, 800, sess, nil, dispatch)
	}
	close(release)

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for coalesced second scroll dispatch")
	}
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("scroll dispatch count = %d, want 2 (1 in-flight + 1 coalesced)", calls)
	}
	if lastDY < 100 {
		t.Fatalf("coalesced delta = %v, want >= 100", lastDY)
	}
}

func TestPhysicalGestureTextBatchingAndFlushOrder(t *testing.T) {
	g := newPhysicalGestureAgg()
	defer g.close()
	g.textDelay = 30 * time.Millisecond

	var mu sync.Mutex
	var events []string
	done := make(chan struct{}, 1)

	dispatchText := func(batch string) {
		mu.Lock()
		events = append(events, "text:"+batch)
		mu.Unlock()
	}

	g.recordText("h", dispatchText)
	g.recordText("i", dispatchText)
	g.recordText("!", dispatchText)
	// 在 30ms 窗口到期前触发 flushText + key，必须先把 "hi!" 合批入队再执行回车。
	g.flushText()
	g.enqueue(func() {
		mu.Lock()
		events = append(events, "key:enter")
		mu.Unlock()
		done <- struct{}{}
	})

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for flushed text + key")
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"text:hi!", "key:enter"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestPhysicalGestureHoldTimerLifecycle(t *testing.T) {
	g := newPhysicalGestureAgg()
	defer g.close()

	fired := make(chan struct{}, 2)
	g.mu.Lock()
	tr := &pointerTrail{startAt: time.Now(), startX: 100, startY: 200}
	g.pointers[1] = tr
	tr.holdTimer = time.AfterFunc(25*time.Millisecond, func() {
		g.mu.Lock()
		if g.closed || g.pointers[1] != tr || tr.longFired || tr.maxDistPx > 6 {
			g.mu.Unlock()
			return
		}
		tr.longFired = true
		tr.holdTimer = nil
		g.mu.Unlock()
		fired <- struct{}{}
	})
	g.mu.Unlock()

	select {
	case <-fired:
	case <-time.After(time.Second):
		t.Fatal("expected hold timer to fire while stationary")
	}
	g.mu.Lock()
	if !tr.longFired {
		g.mu.Unlock()
		t.Fatal("expected tr.longFired to be true after hold timer")
	}
	g.mu.Unlock()

	// 验证超过 6px 移动或 stopAllHoldTimersLocked 后不会误触。
	tr2 := &pointerTrail{startAt: time.Now(), startX: 100, startY: 200}
	g.mu.Lock()
	g.pointers[2] = tr2
	tr2.holdTimer = time.AfterFunc(25*time.Millisecond, func() {
		fired <- struct{}{}
	})
	g.stopAllHoldTimersLocked()
	g.mu.Unlock()

	select {
	case <-fired:
		t.Fatal("stopped hold timer must not fire")
	case <-time.After(60 * time.Millisecond):
	}
}

func TestPhysicalGestureRunSyncOrdersAfterFlushedText(t *testing.T) {
	g := newPhysicalGestureAgg()
	defer g.close()
	g.textDelay = 50 * time.Millisecond

	var mu sync.Mutex
	var events []string

	g.recordText("hello", func(batch string) {
		mu.Lock()
		events = append(events, "text:"+batch)
		mu.Unlock()
	})
	err := g.runSync(context.Background(), func() error {
		mu.Lock()
		events = append(events, "toolbar:home")
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("runSync err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"text:hello", "toolbar:home"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestIOSThrottleSurfaceMappingAndFormat(t *testing.T) {
	dnsSt := ioscond.Status{
		Active:      true,
		Preset:      "dns",
		ProfileID:   "SlowNetworkHighLatencyDNS",
		ProfileName: "High Latency DNS",
		DNSDelayMs:  3000,
	}
	surfSt := surfaceThrottleFromIOSStatus(dnsSt)
	if !surfSt.Active || surfSt.Preset != "dns" || surfSt.LatencyMs != 3000 || surfSt.Offline {
		t.Fatalf("surfaceThrottleFromIOSStatus(dns) = %+v", surfSt)
	}
	if got := formatIOSThrottleSpec(dnsSt); got != "DNS +3000ms" {
		t.Fatalf("formatIOSThrottleSpec(dns) = %q, want %q", got, "DNS +3000ms")
	}

	jitterSt := ioscond.Status{
		Active:    true,
		Preset:    "jitter",
		ProfileID: "SlowNetworkVeryBadNetwork",
		DownKBps:  125,
		UpKBps:    125,
		LatencyMs: 500,
		DropPct:   10,
	}
	if got := formatIOSThrottleSpec(jitterSt); got != "down=125 KB/s up=125 KB/s latency=500ms loss=10%" {
		t.Fatalf("formatIOSThrottleSpec(jitter) = %q", got)
	}

	offSt := ioscond.Status{Active: true, Preset: "offline", Offline: true, DropPct: 100}
	if got := formatIOSThrottleSpec(offSt); got != "100% packet loss / offline" {
		t.Fatalf("formatIOSThrottleSpec(offline) = %q", got)
	}
}
