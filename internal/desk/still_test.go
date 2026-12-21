package desk

import (
	"testing"
	"time"
)

func TestStillRefineParameters(t *testing.T) {
	if got := stillRefineFPS(120); got != 6 {
		t.Fatalf("stillRefineFPS(120) = %d, want 6", got)
	}
	if got := stillRefineFPS(60); got != 6 {
		t.Fatalf("stillRefineFPS(60) = %d, want 6", got)
	}
	if got := stillRefineFPS(30); got != 4 {
		t.Fatalf("stillRefineFPS(30) = %d, want 4", got)
	}
	if got := stillRefineFPS(10); got != 3 {
		t.Fatalf("stillRefineFPS(10) = %d, want 3", got)
	}

	// 码率分档预算：高码率 8 遍省资源，低码率保留 16 遍保证小字清晰度
	if got := stillRefineBudgetFor(8_000_000); got != stillRefineBudgetHigh {
		t.Fatalf("budget(8M) = %d, want %d", got, stillRefineBudgetHigh)
	}
	if got := stillRefineBudgetFor(800_000); got != stillRefineBudgetLow {
		t.Fatalf("budget(800k) = %d, want %d", got, stillRefineBudgetLow)
	}

	// 按各帧率档位断言峰值帧（pass=3）累计落点
	for _, tc := range []struct {
		fps      uint32
		wantPeak time.Duration
	}{
		{60, 280 * time.Millisecond}, // wait(100) + pass1(50) + pass2(50) + peak(80)
		{30, 280 * time.Millisecond},
		{15, 200*time.Millisecond + 2*(time.Second/15) + stillPeakGap},
		{10, 300*time.Millisecond + 2*(100*time.Millisecond) + stillPeakGap},
	} {
		refineWait := max(refineIdle, 3*time.Second/time.Duration(tc.fps))
		// pass 0 在 refineWait 到达时发出，随后叠加 pass 1, 2, 3 的间隔
		peakAt := refineWait + stillRefineInterval(tc.fps, 1) + stillRefineInterval(tc.fps, 2) + stillRefineInterval(tc.fps, stillPeakPass)
		if peakAt != tc.wantPeak {
			t.Fatalf("fps=%d peakAt=%s, want %s", tc.fps, peakAt, tc.wantPeak)
		}
	}
	if gap := stillRefineInterval(60, stillPeakPass+1); gap != time.Second/6 {
		t.Fatalf("steady gap(60, 4) = %s, want %s", gap, time.Second/6)
	}

	// 峰值帧码率拉升：仅 pass==stillPeakPass 且 CongestionNone 生效，并受 fullBit 与 24Mbps 双上限约束
	if got := stillRefineBitrate(4_000_000, 12_000_000, stillPeakPass, CongestionNone); got != 6_000_000 {
		t.Fatalf("peak boost(4M, full 12M) = %d, want 6000000", got)
	}
	if got := stillRefineBitrate(4_000_000, 5_000_000, stillPeakPass, CongestionNone); got != 5_000_000 {
		t.Fatalf("peak boost capped by fullBit = %d, want 5000000", got)
	}
	if got := stillRefineBitrate(20_000_000, 40_000_000, stillPeakPass, CongestionNone); got != stillPeakMaxBits {
		t.Fatalf("peak boost capped by 24M = %d, want %d", got, stillPeakMaxBits)
	}
	if got := stillRefineBitrate(4_000_000, 12_000_000, stillPeakPass, CongestionMild); got != 4_000_000 {
		t.Fatalf("peak boost disabled on mild congestion = %d, want 4000000", got)
	}
	if got := stillRefineBitrate(4_000_000, 12_000_000, 1, CongestionNone); got != 4_000_000 {
		t.Fatalf("non-peak pass should not boost = %d, want 4000000", got)
	}

	// 收敛早停判断：6Mbps @ 6fps -> 单帧预算 125_000B，3% 为 3_750B
	if !isStillFrameConverged(2_000, 6_000_000, 6) {
		t.Fatal("2000B should be treated as converged (<3% of 125000B)")
	}
	if isStillFrameConverged(5_000, 6_000_000, 6) {
		t.Fatal("5000B should not be treated as converged (>=3% of 125000B)")
	}

	// 平均码率相同，但静止突发窗口允许单帧更大预算（2.5x）
	mb, ms := dataRateLimitWindow(8_000_000, false)
	sb, ss := dataRateLimitWindow(8_000_000, true)
	if mb != 100_000 || ms != 0.1 {
		t.Fatalf("motion window = (%d, %v), want (100000, 0.1)", mb, ms)
	}
	if sb != 250_000 || ss != 0.25 {
		t.Fatalf("still window = (%d, %v), want (250000, 0.25)", sb, ss)
	}
	if float64(mb)/ms != float64(sb)/ss {
		t.Fatalf("average byte rate mismatch: motion=%v still=%v", float64(mb)/ms, float64(sb)/ss)
	}
}

func TestInputRefineAntiContention(t *testing.T) {
	// 纯光标移动不触发防争抢（避免 HideCursor 模式下饿死静止补帧）
	if hasActiveInputEvents([]Event{{Kind: EventMove, X: 100, Y: 200}}) {
		t.Fatal("EventMove alone must not defer still refinement")
	}
	for _, kind := range []byte{EventDown, EventUp, EventScroll, EventKeyDown, EventKeyUp, EventText, EventPassword} {
		if !hasActiveInputEvents([]Event{{Kind: EventMove}, {Kind: kind}}) {
			t.Fatalf("event kind %d should trigger input anti-contention", kind)
		}
	}

	t0 := time.Unix(1_700_000_000, 0)
	// 实质输入刚发生 50ms，且静止刚过 120ms -> 推迟补帧
	if !shouldDeferRefineForInput(t0.Add(120*time.Millisecond), t0.Add(70*time.Millisecond), t0) {
		t.Fatal("expected defer inside 120ms input hold window")
	}
	// 输入已过 130ms -> 放行补帧
	if shouldDeferRefineForInput(t0.Add(200*time.Millisecond), t0.Add(70*time.Millisecond), t0) {
		t.Fatal("expected no defer after 120ms input hold expires")
	}
	// 持续输入导致静止已达 refineIdle + 300ms 上限 -> 强制放行收敛
	if shouldDeferRefineForInput(t0.Add(410*time.Millisecond), t0.Add(390*time.Millisecond), t0) {
		t.Fatal("expected defer cap at 300ms to release refinement")
	}
}
