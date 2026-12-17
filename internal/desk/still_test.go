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

	// 前 4 遍快拍，之后按低帧率温和收敛
	if gap := stillRefineInterval(60, 0); gap != stillBurstMinGap {
		t.Fatalf("burst gap(60, 0) = %s, want %s", gap, stillBurstMinGap)
	}
	if gap := stillRefineInterval(10, 0); gap != 100*time.Millisecond {
		t.Fatalf("burst gap(10, 0) = %s, want 100ms", gap)
	}
	if gap := stillRefineInterval(60, stillBurstPasses); gap != time.Second/6 {
		t.Fatalf("steady gap(60, 4) = %s, want %s", gap, time.Second/6)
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
