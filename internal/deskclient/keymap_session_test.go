package deskclient

import (
	"testing"

	"posse/internal/desk"
)

func TestNormalizeVideoPointLetterbox(t *testing.T) {
	// 16:9 视频放在 1000x1000 正方形视图中：上下各留 (1000-562.5)/2 = 218.75 黑边
	nx, ny, inside := NormalizeVideoPoint(500, 500, 1000, 1000, 1920, 1080)
	if !inside || nx != 32768 || ny != 32768 {
		t.Fatalf("center = (%d,%d,%v), want (32768,32768,true)", nx, ny, inside)
	}
	_, nyTop, insideTop := NormalizeVideoPoint(500, 100, 1000, 1000, 1920, 1080)
	if insideTop || nyTop != 0 {
		t.Fatalf("letterbox top = (%d,%v), want (0,false)", nyTop, insideTop)
	}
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
