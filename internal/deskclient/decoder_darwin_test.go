//go:build darwin

package deskclient

import (
	"testing"

	"posse/internal/desk"
)

func TestDarwinSymbolsAndDecoderLifecycle(t *testing.T) {
	if err := vtAPI.load(); err != nil {
		t.Fatalf("vtAPI.load failed: %v", err)
	}
	if err := vAPI.load(); err != nil {
		t.Fatalf("vAPI.load failed: %v", err)
	}
	dec, err := NewVideoDecoder(0, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewVideoDecoder: %v", err)
	}
	dec.Close()
	// 重复关闭应安全无 panic
	dec.Close()
}

func TestKeyCodeToHIDMapping(t *testing.T) {
	cases := []struct {
		mac uint16
		hid uint16
	}{
		{0x00, 0x04}, // A
		{0x24, 0x28}, // Return
		{0x35, 0x29}, // Escape
		{0x31, 0x2C}, // Space
		{0x7B, 0x50}, // Left Arrow
		{0x7A, 0x3A}, // F1
	}
	for _, tc := range cases {
		got, ok := MacKeyCodeToHID(tc.mac)
		if !ok || got != tc.hid {
			t.Errorf("MacKeyCodeToHID(0x%02x) = (0x%02x, %v), want (0x%02x, true)", tc.mac, got, ok, tc.hid)
		}
	}
	if got := NSEventFlagsToDeskMods(0x100000 | 0x20000); got != desk.ModLGUI|desk.ModLShift {
		t.Errorf("NSEventFlagsToDeskMods = %d, want %d", got, desk.ModLGUI|desk.ModLShift)
	}
	// MF-3：逃生键必须是 ⌃⌥Esc，不能是 ⌃⌥⌘Esc（避免撞上 macOS 强制退出）
	if !isEscapeCombo(0x35, desk.ModLCtrl|desk.ModLAlt) {
		t.Error("expected Ctrl+Opt+Esc to trigger escape combo")
	}
	if isEscapeCombo(0x35, desk.ModLCtrl|desk.ModLAlt|desk.ModLGUI) {
		t.Error("Ctrl+Opt+Cmd+Esc must not be treated as escape combo")
	}
}

func TestLTRCallbackOnlyConfirmsLTRFrames(t *testing.T) {
	var confirmed []uint64
	dec, err := NewVideoDecoder(0, func(n uint64) {
		confirmed = append(confirmed, n)
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()

	dec.pendMu.Lock()
	dec.pend[1] = decodeMeta{frameNo: 10, isLTR: true}
	dec.pend[2] = decodeMeta{frameNo: 11, isLTR: false}
	dec.pendMu.Unlock()

	vtDecompressionOutputCallback(dec.id, 1, 0, 0, 0, cmTime{}, cmTime{})
	vtDecompressionOutputCallback(dec.id, 2, 0, 0, 0, cmTime{}, cmTime{})

	if len(confirmed) != 1 || confirmed[0] != 10 {
		t.Fatalf("confirmed = %v, want [10] only (MF-4)", confirmed)
	}
}

func TestSessionRoutePriorityAndPasswordZeroing(t *testing.T) {
	if !(routeRank("direct") > routeRank("ts") && routeRank("ts") > routeRank("relay")) {
		t.Fatalf("unexpected route ranking: direct=%d ts=%d relay=%d", routeRank("direct"), routeRank("ts"), routeRank("relay"))
	}
	s := &Session{}
	s.pendingIn = []desk.Event{
		{Seq: 1, Kind: desk.EventPassword, Text: "super-secret"},
		{Seq: 2, Kind: desk.EventKeyDown, HID: 0x04},
	}
	backing := s.pendingIn[:2]
	s.ackInput(1)
	if len(s.pendingIn) != 1 || s.pendingIn[0].Seq != 2 {
		t.Fatalf("pendingIn after ack(1) = %+v", s.pendingIn)
	}
	if backing[1].Text != "" || backing[1].Kind != 0 {
		t.Fatalf("backing array slot not zeroed after ackInput: %+v", backing[1])
	}
}
