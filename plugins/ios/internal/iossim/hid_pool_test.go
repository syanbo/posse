package iossim

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeHIDSender struct {
	kind           HIDTransportKind
	healthy        atomic.Bool
	closed         atomic.Bool
	closeCnt       atomic.Int32
	flushCnt       atomic.Int32
	releaseActCnt  atomic.Int32
	lastError      string
	onStaleRelease func(digitizerOwner)
}

func newFakeSender(kind HIDTransportKind) *fakeHIDSender {
	f := &fakeHIDSender{kind: kind}
	f.healthy.Store(true)
	return f
}

func (f *fakeHIDSender) SetOnStaleRelease(fn func(digitizerOwner)) { f.onStaleRelease = fn }
func (f *fakeHIDSender) Kind() HIDTransportKind                    { return f.kind }
func (f *fakeHIDSender) Touch(TouchAction, digitizerOwner, NormPoint, *NormPoint, DisplayInfo) error {
	return nil
}
func (f *fakeHIDSender) ReleaseActive() error                             { f.releaseActCnt.Add(1); return nil }
func (f *fakeHIDSender) Button(context.Context, ButtonKind, int) error    { return nil }
func (f *fakeHIDSender) KeyChord(context.Context, []uint32, uint32) error { return nil }
func (f *fakeHIDSender) Flush() error                                     { f.flushCnt.Add(1); return nil }
func (f *fakeHIDSender) Healthy() bool                                    { return f.healthy.Load() && !f.closed.Load() }
func (f *fakeHIDSender) LastError() string                                { return f.lastError }
func (f *fakeHIDSender) Close() error {
	if !f.closed.Swap(true) {
		f.closeCnt.Add(1)
	}
	return nil
}

func TestHIDPoolLeaseReuseEvictAndReap(t *testing.T) {
	curNow := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return curNow }

	var openCount atomic.Int32
	var legacyOpenCount atomic.Int32
	var mu sync.Mutex
	var created []*fakeHIDSender
	var createdLeg []*fakeHIDSender
	pool := newHIDPoolWithOpeners(func(_ context.Context, _ Toolchain, _ string, mode HIDTransportMode) (hidSender, hidSender, HIDStatus, error) {
		openCount.Add(1)
		p := newFakeSender(HIDTransportDTUHID)
		if mode == HIDModeIndigo {
			p = newFakeSender(HIDTransportIndigo)
		}
		mu.Lock()
		created = append(created, p)
		mu.Unlock()
		return p, nil, HIDStatus{Transport: p.Kind()}, nil
	}, func(_ Toolchain, _ string) (hidSender, error) {
		legacyOpenCount.Add(1)
		l := newFakeSender(HIDTransportIndigo)
		mu.Lock()
		createdLeg = append(createdLeg, l)
		mu.Unlock()
		return l, nil
	}, 90*time.Second, 3*time.Second, nowFn)
	defer pool.CloseAll(time.Second)

	tc := Toolchain{CoreSimulatorVersion: "1174.21"}
	ctx := context.Background()
	udid := "B5FE03A4-8473-4725-87ED-3A03895C5F9E"

	// 两次 Acquire 复用同一连接，且单屏场景不提前开 Legacy 备胎（P2-2）
	l1, err := pool.Acquire(ctx, tc, udid)
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	l2, err := pool.Acquire(ctx, tc, udid)
	if err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	if openCount.Load() != 1 {
		t.Fatalf("expected 1 open, got %d", openCount.Load())
	}
	if legacyOpenCount.Load() != 0 {
		t.Fatalf("single-screen acquire must not eagerly open legacy indigo, got %d", legacyOpenCount.Load())
	}
	if !l1.Valid() || !l2.Valid() {
		t.Fatal("fresh leases must be valid")
	}

	// 主屏走 DTUHID，首次请求非主屏时才懒建 Legacy 备胎
	if s := l1.SenderForDisplay(DisplayInfo{DisplayID: 1, Primary: true}); s.Kind() != HIDTransportDTUHID {
		t.Fatalf("primary display should use dtuhid, got %q", s.Kind())
	}
	if legacyOpenCount.Load() != 0 {
		t.Fatal("primary display must not trigger legacy open")
	}
	if s := l1.SenderForDisplay(DisplayInfo{DisplayID: 2, Primary: false}); s.Kind() != HIDTransportIndigo {
		t.Fatalf("non-primary display should lazily open indigo, got %q", s.Kind())
	}
	if legacyOpenCount.Load() != 1 {
		t.Fatalf("expected 1 lazy legacy open, got %d", legacyOpenCount.Load())
	}

	// 看门狗 stale release 回调已接入 arbiter（P1-6）
	if _, _, ok := l1.Arbiter().Claim(ctx, ownerCanvas, 0); !ok {
		t.Fatal("canvas claim failed")
	}
	if created[0].onStaleRelease == nil {
		t.Fatal("expected pool to wire onStaleRelease to arbiter")
	}
	created[0].onStaleRelease(ownerCanvas)
	if _, _, ok := l1.Arbiter().Claim(ctx, ownerCLI, 0); !ok {
		t.Fatal("CLI should acquire immediately after stale watchdog release")
	}
	l1.Arbiter().Release(ownerCLI)

	// 持有租约期间超过 idleTTL 也不得被回收
	curNow = curNow.Add(120 * time.Second)
	pool.reapOnce()
	if created[0].closed.Load() {
		t.Fatal("active leased entry must not be reaped")
	}

	// P1-7：Evict 后旧租约 Valid() 立即变 false；且在租约归零前不关闭连接，全部 Release 后立即关闭
	pool.Evict(udid)
	if l1.Valid() || l2.Valid() {
		t.Fatal("evicted leases must report Valid()==false immediately")
	}
	if created[0].closed.Load() {
		t.Fatal("evicted entry must wait until leases release")
	}
	l1.Release()
	if created[0].closed.Load() {
		t.Fatal("entry still has 1 lease")
	}
	l2.Release()
	if !created[0].closed.Load() || !createdLeg[0].closed.Load() {
		t.Fatal("evicted entry should close both primary and lazy legacy when refs hit 0")
	}

	// 再次 Acquire 建立新连接，且空闲超时后自动回收
	l3, err := pool.Acquire(ctx, tc, udid)
	if err != nil {
		t.Fatalf("Acquire 3: %v", err)
	}
	if openCount.Load() != 2 {
		t.Fatalf("expected 2 opens, got %d", openCount.Load())
	}
	pool.UpdateDisplay(udid, DisplayInfo{DisplayID: 1, Width: 1206, Height: 2622, Primary: true, Orientation: "rot0"})
	if d, ok := pool.CachedDisplay(udid, 2*time.Second); !ok || d.Width != 1206 {
		t.Fatalf("expected cached display, got %+v ok=%v", d, ok)
	}
	pool.InvalidateDisplay(udid)
	if _, ok := pool.CachedDisplay(udid, 2*time.Second); ok {
		t.Fatal("expected invalidated display cache")
	}

	l3.Release()
	curNow = curNow.Add(95 * time.Second)
	pool.reapOnce()
	if !created[1].closed.Load() {
		t.Fatal("idle entry should be reaped after idleTTL")
	}

	// 检查状态透传 CoreSimulatorVersion
	if st := pool.Status(udid); st.CoreSimulatorVersion != "1174.21" || st.Transport != HIDTransportDTUHID {
		t.Fatalf("unexpected status: %+v", st)
	}
}

func TestHIDPoolSetModeConcurrentAcquireNegCacheAndCloseAll(t *testing.T) {
	var mu sync.Mutex
	curNow := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curNow
	}

	var failNext atomic.Bool
	var openCalls atomic.Int32
	gate := make(chan struct{})
	var waitGate atomic.Bool
	var allSenders []*fakeHIDSender

	pool := newHIDPoolWithOpeners(func(_ context.Context, _ Toolchain, _ string, mode HIDTransportMode) (hidSender, hidSender, HIDStatus, error) {
		openCalls.Add(1)
		if waitGate.Load() {
			<-gate
		}
		if failNext.Load() {
			return nil, nil, HIDStatus{}, errors.New("sim unreachable")
		}
		k := HIDTransportDTUHID
		if mode == HIDModeIndigo {
			k = HIDTransportIndigo
		}
		s := newFakeSender(k)
		mu.Lock()
		allSenders = append(allSenders, s)
		mu.Unlock()
		return s, nil, HIDStatus{Transport: k}, nil
	}, nil, 90*time.Second, 3*time.Second, nowFn)

	tc := Toolchain{CoreSimulatorVersion: "1174.21"}
	ctx := context.Background()
	udid := "11111111-2222-3333-4444-555555555555"

	// 1. 负缓存：建连失败在 3s 内快速复用错误，Evict 立即清掉负缓存
	failNext.Store(true)
	if _, err := pool.Acquire(ctx, tc, udid); err == nil {
		t.Fatal("expected open failure")
	}
	if _, err := pool.Acquire(ctx, tc, udid); err == nil {
		t.Fatal("expected cached open failure")
	}
	if openCalls.Load() != 1 {
		t.Fatalf("negative cache should prevent redundant open, got %d calls", openCalls.Load())
	}
	failNext.Store(false)
	pool.Evict(udid)

	// 2. 并发 Acquire 去重：多协程同时建连最终只留 1 个存活实例，多余实例被自动关闭
	waitGate.Store(true)
	var wg sync.WaitGroup
	leases := make([]*HIDLease, 4)
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			l, err := pool.Acquire(ctx, tc, udid)
			if err != nil {
				t.Errorf("concurrent Acquire %d: %v", idx, err)
				return
			}
			leases[idx] = l
		}(i)
	}
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()
	waitGate.Store(false)

	alive := 0
	mu.Lock()
	for _, s := range allSenders {
		if !s.closed.Load() {
			alive++
		}
	}
	mu.Unlock()
	if alive != 1 {
		t.Fatalf("concurrent Acquire should keep exactly 1 live sender, got %d", alive)
	}
	for _, l := range leases {
		l.Release()
	}

	// 3. SetMode 切换模式后驱逐旧连接并按新模式重连
	pool.SetMode(HIDModeIndigo)
	lInd, err := pool.Acquire(ctx, tc, udid)
	if err != nil {
		t.Fatalf("Acquire after SetMode(indigo): %v", err)
	}
	if lInd.Kind() != HIDTransportIndigo {
		t.Fatalf("expected indigo after SetMode, got %q", lInd.Kind())
	}

	// 4. CloseAll 在仍有活跃租约时也能安全关闭所有条目并拒绝后续 Acquire
	pool.CloseAll(time.Second)
	if lInd.Valid() {
		t.Fatal("lease must be invalid after CloseAll")
	}
	if !lInd.SenderForDisplay(DisplayInfo{Primary: true}).Healthy() == false {
		t.Fatal("sender should be closed after CloseAll")
	}
	lInd.Release()
	if _, err := pool.Acquire(ctx, tc, udid); err == nil {
		t.Fatal("Acquire on closed pool must fail")
	}
}

func TestHIDPoolStandaloneDisplayCache(t *testing.T) {
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	pool := newHIDPoolWithOpeners(nil, nil, 90*time.Second, 3*time.Second, func() time.Time { return now })
	defer pool.CloseAll(time.Second)

	udid := "B5FE03A4-8473-4725-87ED-3A03895C5F9E"
	// 未建立任何 HID 连接条目时，纯只读 observe 写入的显示器缓存也必须可命中（且大小写无关）。
	pool.UpdateDisplay(udid, DisplayInfo{DisplayID: 1, Width: 1206, Height: 2622, Scale: 3, Primary: true, Orientation: "rot0"})
	got, ok := pool.CachedDisplay("b5fe03a4-8473-4725-87ed-3a03895c5f9e", 5*time.Second)
	if !ok || got.Width != 1206 || got.Height != 2622 {
		t.Fatalf("expected standalone display cache hit, got %+v ok=%v", got, ok)
	}
	now = now.Add(6 * time.Second)
	if _, ok := pool.CachedDisplay(udid, 5*time.Second); ok {
		t.Fatal("expected expired display cache miss after 6s")
	}
	pool.UpdateDisplay(udid, DisplayInfo{DisplayID: 1, Width: 1206, Height: 2622, Scale: 3, Primary: true, Orientation: "rot90"})
	pool.InvalidateDisplay(udid)
	if _, ok := pool.CachedDisplay(udid, 5*time.Second); ok {
		t.Fatal("expected invalidated display cache miss")
	}

	// Evict 与 CloseAll 必须一并清理独立 displays 缓存（且 CachedDisplay 命中不会滑动续期 TTL）。
	pool.UpdateDisplay(udid, DisplayInfo{DisplayID: 1, Width: 1206, Height: 2622, Scale: 3, Primary: true, Orientation: "rot0"})
	now = now.Add(3 * time.Second)
	if _, ok := pool.CachedDisplay(udid, 5*time.Second); !ok {
		t.Fatal("expected display cache hit at t+3s")
	}
	now = now.Add(3 * time.Second) // 距写入已 6s，不得因 t+3s 的读取而续期
	if _, ok := pool.CachedDisplay(udid, 5*time.Second); ok {
		t.Fatal("CachedDisplay read must NOT slide-extend TTL")
	}
	pool.UpdateDisplay(udid, DisplayInfo{DisplayID: 1, Width: 1206, Height: 2622, Scale: 3, Primary: true, Orientation: "rot0"})
	pool.Evict(udid)
	if _, ok := pool.CachedDisplay(udid, 5*time.Second); ok {
		t.Fatal("Evict must clear standalone display cache")
	}
	pool.UpdateDisplay(udid, DisplayInfo{DisplayID: 1, Width: 1206, Height: 2622, Scale: 3, Primary: true, Orientation: "rot0"})
	pool.CloseAll(time.Second)
	if _, ok := pool.CachedDisplay(udid, 5*time.Second); ok {
		t.Fatal("CloseAll must clear standalone display cache")
	}
}
