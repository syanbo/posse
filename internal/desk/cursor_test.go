package desk

import (
	"bytes"
	"runtime"
	"testing"
)

func TestCursorShapeRoundTrip(t *testing.T) {
	std := CursorShape{Kind: CursorKindStandard, StdID: CursorStdIBeam, Scale: 1, Hash: 0xdeadbeef}
	raw, err := EncodeCursorShape(std)
	if err != nil {
		t.Fatalf("EncodeCursorShape std: %v", err)
	}
	if len(raw) != cursorHeaderSize {
		t.Fatalf("std cursor bytes = %d, want %d", len(raw), cursorHeaderSize)
	}
	got, err := DecodeCursorShape(raw)
	if err != nil || got.Kind != std.Kind || got.StdID != std.StdID || got.Hash != std.Hash {
		t.Fatalf("DecodeCursorShape std = (%+v, %v), want %+v", got, err, std)
	}

	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	custom := CursorShape{
		Kind: CursorKindCustomPNG, Scale: 2, Hash: 0x12345678,
		HotX: 8, HotY: 12, Width: 24, Height: 24, PNG: png,
	}
	raw, err = EncodeCursorShape(custom)
	if err != nil {
		t.Fatalf("EncodeCursorShape custom: %v", err)
	}
	got, err = DecodeCursorShape(raw)
	if err != nil || got.Kind != custom.Kind || got.Scale != 2 || got.HotX != 8 || got.HotY != 12 || !bytes.Equal(got.PNG, png) {
		t.Fatalf("DecodeCursorShape custom = (%+v, %v)", got, err)
	}

	if _, err := EncodeCursorShape(CursorShape{Kind: CursorKindCustomPNG, PNG: make([]byte, CursorMaxPNGBytes+1)}); err == nil {
		t.Fatal("oversized cursor PNG should be rejected")
	}
	if _, err := DecodeCursorShape([]byte{99, 1, 1, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0}); err == nil {
		t.Fatal("bad wire version should be rejected")
	}
}

func TestCaptureSystemCursorDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin only")
	}
	shape, ok := CaptureSystemCursor()
	if !ok {
		t.Skip("AppKit NSCursor unavailable in headless session")
	}
	if shape.Hash == 0 {
		t.Fatalf("expected non-zero cursor hash, got %+v", shape)
	}
	raw, err := EncodeCursorShape(shape)
	if err != nil {
		t.Fatalf("EncodeCursorShape(%+v): %v", shape, err)
	}
	if _, err := DecodeCursorShape(raw); err != nil {
		t.Fatalf("DecodeCursorShape: %v", err)
	}
}
