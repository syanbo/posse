package iossim

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestHIDTransportModeParsing(t *testing.T) {
	if got := ParseHIDTransportMode("DTUHID"); got != HIDModeDTUHID {
		t.Fatalf("got %q, want dtuhid", got)
	}
	if got := ParseHIDTransportMode("legacy"); got != HIDModeIndigo {
		t.Fatalf("got %q, want indigo", got)
	}
	if got := ParseHIDTransportMode("unknown"); got != HIDModeAuto {
		t.Fatalf("got %q, want auto", got)
	}

	t.Setenv(EnvHIDTransport, "dtuhid")
	if got := EffectiveHIDTransportMode(HIDModeAuto); got != HIDModeDTUHID {
		t.Fatalf("env override failed: got %q", got)
	}
	if got := EffectiveHIDTransportMode(HIDModeIndigo); got != HIDModeIndigo {
		t.Fatalf("explicit mode should beat env: got %q", got)
	}
}

func findWireField(fields []wireField, key string) (wireField, bool) {
	for _, f := range fields {
		if f.Key == key {
			return f, true
		}
	}
	return wireField{}, false
}

func assertWireUint64(t *testing.T, fields []wireField, key string, want uint64) {
	t.Helper()
	f, ok := findWireField(fields, key)
	if !ok {
		t.Fatalf("missing wire field %q", key)
	}
	if f.Kind != wireUint64 {
		t.Fatalf("field %q kind=%d, want wireUint64 (int64 causes dtuhidd disconnect)", key, f.Kind)
	}
	if f.U64 != want {
		t.Fatalf("field %q=%d, want %d", key, f.U64, want)
	}
}

func TestDTUHIDWireEncodingStrictTypes(t *testing.T) {
	// 1. Digitizer 单指/双指编码：所有整数必须严格为 wireUint64
	p2 := NormPoint{X: 0.75, Y: 0.25}
	msg := buildDTUHIDDigitizerWire(TouchDown, NormPoint{X: 0.25, Y: 0.5}, &p2)
	if msg.MessageType != dtuhidMsgDigitizer || msg.IsBarrier || msg.FeatureIdentifier != dtuhidServiceDigitizer {
		t.Fatalf("unexpected digitizer envelope: %+v", msg)
	}
	assertWireUint64(t, msg.Payload, "eventType", dtuhidDigitizerStart)
	assertWireUint64(t, msg.Payload, "edge", 0)
	assertWireUint64(t, msg.Payload, "target", 0)
	if pt1, ok := findWireField(msg.Payload, "pointOne"); !ok || pt1.Kind != wireDict {
		t.Fatalf("missing pointOne dict: %+v", msg.Payload)
	}
	if pt2, ok := findWireField(msg.Payload, "pointTwo"); !ok || pt2.Kind != wireDict {
		t.Fatalf("missing pointTwo dict: %+v", msg.Payload)
	}

	msgMove := buildDTUHIDDigitizerWire(TouchMove, NormPoint{X: 0.3, Y: 0.6}, nil)
	assertWireUint64(t, msgMove.Payload, "eventType", dtuhidDigitizerPosition)
	if _, ok := findWireField(msgMove.Payload, "pointTwo"); ok {
		t.Fatal("single-finger event must omit pointTwo")
	}

	msgUp := buildDTUHIDDigitizerWire(TouchUp, NormPoint{X: 0.3, Y: 0.6}, nil)
	assertWireUint64(t, msgUp.Payload, "eventType", dtuhidDigitizerEnd)

	// 2. Button：usagePage=0x0c、state=1(down)/2(up)
	for kind, wantCode := range map[ButtonKind]uint64{
		ButtonHome:       0x40,
		ButtonLock:       0x30,
		ButtonSide:       0x30,
		ButtonSiri:       0xcf,
		ButtonVolumeUp:   0xe9,
		ButtonVolumeDown: 0xea,
	} {
		code, err := dtuhidButtonUsageCode(kind)
		if err != nil || code != wantCode {
			t.Fatalf("button %q code=(%#x, %v), want %#x", kind, code, err, wantCode)
		}
		bMsg := buildDTUHIDButtonWire(code, dtuhidButtonStateDown)
		if bMsg.MessageType != dtuhidMsgButton || bMsg.IsBarrier {
			t.Fatalf("unexpected button envelope: %+v", bMsg)
		}
		assertWireUint64(t, bMsg.Payload, "usagePage", 0x0c)
		assertWireUint64(t, bMsg.Payload, "usageCode", wantCode)
		assertWireUint64(t, bMsg.Payload, "state", 1)
	}

	// 3. Keyboard：仅 usageCode + state（无 usagePage），state=1/2
	kMsg := buildDTUHIDKeyboardWire(0x04, dtuhidButtonStateUp)
	if kMsg.MessageType != dtuhidMsgKeyboard || kMsg.IsBarrier {
		t.Fatalf("unexpected keyboard envelope: %+v", kMsg)
	}
	if _, hasPage := findWireField(kMsg.Payload, "usagePage"); hasPage {
		t.Fatal("keyboard event must not include usagePage")
	}
	assertWireUint64(t, kMsg.Payload, "usageCode", 0x04)
	assertWireUint64(t, kMsg.Payload, "state", 2)

	// 4. Configure barrier
	cMsg := buildDTUHIDConfigureBarrierWire()
	if cMsg.MessageType != dtuhidMsgConfigure || !cMsg.IsBarrier || cMsg.FeatureIdentifier != dtuhidServiceDigitizer {
		t.Fatalf("unexpected configure barrier envelope: %+v", cMsg)
	}
}

func TestContactTrackerStateMachine(t *testing.T) {
	var ct contactTracker
	now := time.Now()
	d1 := DisplayInfo{DisplayID: 1, Primary: true}
	d2 := DisplayInfo{DisplayID: 2, Primary: false}

	// 未按下时 TouchUp 静默忽略
	if steps := ct.Plan(TouchUp, ownerCanvas, NormPoint{0.5, 0.5}, nil, d1, now); len(steps) != 0 {
		t.Fatalf("unexpected steps on orphan TouchUp: %+v", steps)
	}

	// 宿主丢 down 后直接来 move，应自动补发 start
	steps := ct.Plan(TouchMove, ownerCanvas, NormPoint{0.3, 0.4}, nil, d1, now)
	if len(steps) != 1 || steps[0].Action != TouchDown {
		t.Fatalf("expected synthesized TouchDown, got %+v", steps)
	}

	// P1-1：同屏活跃态再次收到 TouchDown 必须先补旧触点 end 再发新 start，杜绝连续 start
	steps = ct.Plan(TouchDown, ownerCanvas, NormPoint{0.4, 0.4}, nil, d1, now.Add(10*time.Millisecond))
	if len(steps) != 2 || steps[0].Action != TouchUp || steps[1].Action != TouchDown {
		t.Fatalf("expected [TouchUp, TouchDown] on active re-down, got %+v", steps)
	}

	// 切屏时先在旧屏补 end，再在新屏 start
	steps = ct.Plan(TouchMove, ownerCanvas, NormPoint{0.6, 0.6}, nil, d2, now.Add(20*time.Millisecond))
	if len(steps) != 2 || steps[0].Action != TouchUp || steps[0].Disp.DisplayID != 1 || steps[1].Action != TouchDown || steps[1].Disp.DisplayID != 2 {
		t.Fatalf("unexpected display switch steps: %+v", steps)
	}

	// P2-5：无锁 MarkInterrupted 在下一次 Plan/Active 时生效，抑制当前半截手势直到新 TouchDown
	ct.MarkInterrupted()
	if ct.Active() {
		t.Fatal("expected inactive after MarkInterrupted")
	}
	if steps = ct.Plan(TouchMove, ownerCanvas, NormPoint{0.7, 0.7}, nil, d2, now.Add(40*time.Millisecond)); len(steps) != 0 {
		t.Fatalf("expected move suppressed after interrupt, got %+v", steps)
	}
	if steps = ct.Plan(TouchUp, ownerCanvas, NormPoint{0.7, 0.7}, nil, d2, now.Add(60*time.Millisecond)); len(steps) != 0 {
		t.Fatalf("expected up suppressed after interrupt, got %+v", steps)
	}

	// P1-4：画布长按 5s 绝不被 3s 阈值切断，仅在达到 canvasMaxAge（60s）时归位
	t0 := now.Add(100 * time.Millisecond)
	steps = ct.Plan(TouchDown, ownerCanvas, NormPoint{0.2, 0.2}, nil, d1, t0)
	if len(steps) != 1 || steps[0].Action != TouchDown {
		t.Fatalf("expected fresh TouchDown after interrupt, got %+v", steps)
	}
	if stale := ct.ReleaseIfStale(t0.Add(5*time.Second), 3*time.Second, 60*time.Second); stale != nil {
		t.Fatalf("canvas long-press must not be cut off at 5s: %+v", stale)
	}
	stale := ct.ReleaseIfStale(t0.Add(61*time.Second), 3*time.Second, 60*time.Second)
	if stale == nil || stale.Action != TouchUp || stale.Owner != ownerCanvas {
		t.Fatalf("expected canvas stale TouchUp at 61s, got %+v", stale)
	}

	// 滚轮/CLI 仍保持 3s 看门狗兜底
	t1 := t0.Add(70 * time.Second)
	_ = ct.Plan(TouchDown, ownerScroll, NormPoint{0.5, 0.5}, nil, d1, t1)
	if stale := ct.ReleaseIfStale(t1.Add(2*time.Second), 3*time.Second, 60*time.Second); stale != nil {
		t.Fatalf("scroll should not be stale at 2s: %+v", stale)
	}
	stale = ct.ReleaseIfStale(t1.Add(4*time.Second), 3*time.Second, 60*time.Second)
	if stale == nil || stale.Action != TouchUp || stale.Owner != ownerScroll {
		t.Fatalf("expected scroll stale TouchUp at 4s, got %+v", stale)
	}
}

func TestContactTrackerAtomicSendOrdering(t *testing.T) {
	// P1-2：在 sendMu 内原子执行 Plan+发送，并发多协程写入后线序绝不出现连续两次 TouchDown 或未按下时的 TouchMove/Up。
	var sendMu sync.Mutex
	var ct contactTracker
	var wire []TouchAction
	d1 := DisplayInfo{DisplayID: 1, Primary: true}

	send := func(act TouchAction, owner digitizerOwner) {
		sendMu.Lock()
		steps := ct.Plan(act, owner, NormPoint{0.5, 0.5}, nil, d1, time.Now())
		for _, st := range steps {
			wire = append(wire, st.Action)
		}
		sendMu.Unlock()
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				send(TouchDown, ownerCanvas)
				send(TouchMove, ownerCanvas)
				send(TouchUp, ownerCanvas)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 50 {
			sendMu.Lock()
			if st := ct.ReleaseIfStale(time.Now().Add(10*time.Second), 3*time.Second, 60*time.Second); st != nil {
				wire = append(wire, st.Action)
			}
			sendMu.Unlock()
		}
	}()
	wg.Wait()

	down := false
	for i, act := range wire {
		switch act {
		case TouchDown:
			if down {
				t.Fatalf("wire[%d]: back-to-back TouchDown without TouchUp", i)
			}
			down = true
		case TouchMove:
			if !down {
				t.Fatalf("wire[%d]: TouchMove while not down", i)
			}
		case TouchUp:
			if !down {
				t.Fatalf("wire[%d]: TouchUp while not down", i)
			}
			down = false
		}
	}
}

func TestDigitizerArbiterPriorityAndEpoch(t *testing.T) {
	arb := newDigitizerArbiter()
	ctx := context.Background()

	scrollEp, _, ok := arb.Claim(ctx, ownerScroll, 0)
	if !ok || scrollEp == 0 {
		t.Fatal("scroll should claim idle arbiter")
	}

	// P0-1：CLI 优先级高于滚轮，直接抢占 ownerScroll 而不超时失败
	cliEp, prev, ok := arb.Claim(ctx, ownerCLI, 0)
	if !ok || prev != ownerScroll || cliEp == scrollEp {
		t.Fatalf("CLI should preempt scroll directly: ep=%d prev=%v ok=%v", cliEp, prev, ok)
	}
	if arb.Owns(ownerScroll, scrollEp) {
		t.Fatal("preempted scroll epoch must no longer own arbiter")
	}

	// P1-6：画布手指立即抢占 CLI，被抢占的 CLI 旧 epoch 失效且无法误释放画布权
	canvasEp, prev, ok := arb.Claim(ctx, ownerCanvas, 0)
	if !ok || prev != ownerCLI {
		t.Fatalf("canvas should preempt CLI: prev=%v ok=%v", prev, ok)
	}
	if arb.Owns(ownerCLI, cliEp) {
		t.Fatal("preempted CLI epoch must no longer own arbiter")
	}
	arb.ReleaseEpoch(ownerCLI, cliEp)
	if !arb.Owns(ownerCanvas, canvasEp) {
		t.Fatal("stale CLI ReleaseEpoch must not release canvas")
	}

	// 画布占用期间滚轮不能抢占
	if _, _, ok := arb.Claim(ctx, ownerScroll, 0); ok {
		t.Fatal("scroll should not preempt canvas")
	}

	// CLI 在画布占用期间等待并在画布释放后拿到所有权
	done := make(chan bool, 1)
	go func() {
		ep, _, ok := arb.Claim(ctx, ownerCLI, 500*time.Millisecond)
		if ok {
			arb.ReleaseEpoch(ownerCLI, ep)
		}
		done <- ok
	}()
	time.Sleep(30 * time.Millisecond)
	arb.ReleaseEpoch(ownerCanvas, canvasEp)
	if !<-done {
		t.Fatal("CLI should acquire after canvas releases")
	}
}
