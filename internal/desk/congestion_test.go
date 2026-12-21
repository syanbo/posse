package desk

import (
	"context"
	"testing"
	"time"
)

func TestEvaluateCongestionAndRateLimits(t *testing.T) {
	if got := EvaluateCongestion(rateDecision{congested: true, loss: 0.05}, 0); got != CongestionSevere {
		t.Fatalf("congested decision = %v, want severe", got)
	}
	if got := EvaluateCongestion(rateDecision{queue: 25 * time.Millisecond}, 0); got != CongestionMild {
		t.Fatalf("25ms queue = %v, want mild", got)
	}
	if got := EvaluateCongestion(rateDecision{loss: 0.015}, 0); got != CongestionMild {
		t.Fatalf("1.5%% loss = %v, want mild", got)
	}
	if got := EvaluateCongestion(rateDecision{}, time.Second); got != CongestionMild {
		t.Fatalf("recent cut 1s ago = %v, want mild", got)
	}
	if got := EvaluateCongestion(rateDecision{loss: 0.002, queue: 5 * time.Millisecond}, 5*time.Second); got != CongestionNone {
		t.Fatalf("healthy link = %v, want none", got)
	}
	// 5G 锯齿抖动豁免窗口：不因 queue >= 20ms 误升为 Mild，但丢包 >= 1% 或 2s 内刚降过码率仍保持 Mild
	if got := EvaluateCongestion(rateDecision{sawtooth: true, loss: 0.005, queue: 65 * time.Millisecond}, 10*time.Second); got != CongestionNone {
		t.Fatalf("sawtooth exempt link = %v, want none", got)
	}
	if got := EvaluateCongestion(rateDecision{sawtooth: true, loss: 0.012, queue: 65 * time.Millisecond}, 10*time.Second); got != CongestionMild {
		t.Fatalf("sawtooth with >=1%% loss = %v, want mild", got)
	}
	if got := EvaluateCongestion(rateDecision{sawtooth: true, loss: 0.0, queue: 65 * time.Millisecond}, time.Second); got != CongestionMild {
		t.Fatalf("sawtooth with recent cut = %v, want mild", got)
	}

	none := CongestionSnapshot{Level: CongestionNone, Bitrate: 20_000_000}
	if got := none.BulkTransferRateLimit(); got != 0 {
		t.Fatalf("none rate limit = %d, want 0", got)
	}
	mild := CongestionSnapshot{Level: CongestionMild, Bitrate: 32_000_000}
	// 32 Mbps / 8 / 4 = 1_000_000 B/s
	if got := mild.BulkTransferRateLimit(); got != 1_000_000 {
		t.Fatalf("mild rate limit = %d, want 1000000", got)
	}
	severe := CongestionSnapshot{Level: CongestionSevere, Bitrate: 4_000_000}
	// 4 Mbps / 8 / 16 = 31250 < floor 128 KiB/s
	if got := severe.BulkTransferRateLimit(); got != severeTransferFloorBytesPerSec {
		t.Fatalf("severe low-bitrate floor = %d, want %d", got, severeTransferFloorBytesPerSec)
	}
}

func TestCongestionPacerFastPathAndYield(t *testing.T) {
	level := CongestionNone
	pacer := NewCongestionPacer(func() CongestionSnapshot {
		return CongestionSnapshot{Level: level, Bitrate: 8_000_000}
	})

	start := time.Now()
	if err := pacer.Wait(context.Background(), 64<<10); err != nil {
		t.Fatalf("Wait(none): %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Millisecond {
		t.Fatalf("Wait(none) took %s, expected fast-path", elapsed)
	}

	// 严重拥塞时 8 Mbps -> 128 KiB/s，16 KiB 应退让约 125ms，且支持 ctx 取消立即返回
	level = CongestionSevere
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := pacer.Wait(ctx, 16<<10); err == nil {
		t.Fatal("expected Wait(severe) to honor context cancellation")
	}

	// 重置为轻微退让，确认正常等待完成
	pacer2 := NewCongestionPacer(func() CongestionSnapshot {
		return CongestionSnapshot{Level: CongestionMild, Bitrate: 32_000_000}
	})
	t0 := time.Now()
	if err := pacer2.Wait(context.Background(), 32<<10); err != nil {
		t.Fatalf("Wait(mild): %v", err)
	}
	if elapsed := time.Since(t0); elapsed < 20*time.Millisecond {
		t.Fatalf("Wait(mild 32KiB @ 1MB/s) elapsed = %s, want >= 20ms", elapsed)
	}
}
