package desk

import (
	"testing"
	"time"
)

func TestInputMagnifyAndExtendedButtonsRoundTrip(t *testing.T) {
	in := []Event{
		{Kind: EventDown, Seq: 1, Button: ButtonMiddle, Clicks: 1, X: 1000, Y: 2000},
		{Kind: EventUp, Seq: 2, Button: ButtonMiddle, Clicks: 1, X: 1000, Y: 2000},
		{Kind: EventDown, Seq: 3, Button: ButtonBack, Clicks: 1, X: 1200, Y: 2200},
		{Kind: EventUp, Seq: 4, Button: ButtonForward, Clicks: 1, X: 1300, Y: 2300},
		{Kind: EventMagnify, Seq: 5, Phase: MagnifyPhaseBegin, X: 32768, Y: 32768, Delta: 0},
		{Kind: EventMagnify, Seq: 6, Phase: MagnifyPhaseChange, X: 32768, Y: 32768, Delta: -125},
		{Kind: EventMagnify, Seq: 7, Phase: MagnifyPhaseEnd, X: 32768, Y: 32768, Delta: 250},
	}
	raw, err := EncodeInput(in)
	if err != nil {
		t.Fatalf("EncodeInput: %v", err)
	}
	got, err := DecodeInput(raw)
	if err != nil {
		t.Fatalf("DecodeInput: %v", err)
	}
	if len(got) != len(in) {
		t.Fatalf("len=%d, want %d", len(got), len(in))
	}
	for i := range in {
		if got[i] != in[i] {
			t.Fatalf("event[%d]=%+v, want %+v", i, got[i], in[i])
		}
	}
}

func TestPinnedResolution4KAndDesktopRateCeil(t *testing.T) {
	if got := PinnedResolution(2160); got != 2160 {
		t.Fatalf("PinnedResolution(2160)=%d, want 2160", got)
	}
	w, h := FitResolution(5120, 2880, 5120, 2160, 1)
	if w != 3840 || h != 2160 {
		t.Fatalf("FitResolution 5K->2160 = %dx%d, want 3840x2160", w, h)
	}

	var r rateState
	t0 := time.Unix(0, 0)
	r.reset(t0, 45_000_000, DesktopMaxBitrate)
	if r.maxBit != DesktopMaxBitrate || r.bitrate != 45_000_000 {
		t.Fatalf("desktop reset got bitrate=%d max=%d", r.bitrate, r.maxBit)
	}
	// 120fps 采集间隔约 7.08ms~8.33ms，必须进入 gaps 滤波而非被 8ms 误滤。
	_ = r.add(t0.Add(100*time.Millisecond), 0, 200, 7*time.Millisecond, 8*time.Millisecond)
	if len(r.gaps) != 1 || r.gaps[0] != 7*time.Millisecond {
		t.Fatalf("120fps 7ms gap filtered out: %v", r.gaps)
	}
}

func TestResyncRestores120FPS(t *testing.T) {
	log := &controlLog{}
	c := &caster{control: log, fps: 120, pinned: 120, autoFPS: 60, bitrate: 30_000_000, scale: 1}
	c.resync()
	cs := log.take(t)
	if f, ok := lastOf(cs, CtrlFPS); !ok || f.FPS != 120 {
		t.Fatalf("resync did not restore 120fps: %v", cs)
	}
}
