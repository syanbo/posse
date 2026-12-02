package iossim

import "testing"

func TestLookupASCIIHID(t *testing.T) {
	if u, shift, ok := LookupASCIIHID('a'); !ok || shift || u != 0x04 {
		t.Fatalf("'a' = (%#x, %v, %v)", u, shift, ok)
	}
	if u, shift, ok := LookupASCIIHID('Z'); !ok || !shift || u != 0x1D {
		t.Fatalf("'Z' = (%#x, %v, %v)", u, shift, ok)
	}
	if u, shift, ok := LookupASCIIHID('!'); !ok || !shift || u != 0x1E {
		t.Fatalf("'!' = (%#x, %v, %v)", u, shift, ok)
	}
	if _, _, ok := LookupASCIIHID('中'); ok {
		t.Fatalf("expected CJK rune to return ok=false")
	}
	if !IsFastASCIIText("Hello, World 123!\n") {
		t.Fatalf("expected ASCII text to qualify for fast HID typing")
	}
	if IsFastASCIIText("Hello 世界") {
		t.Fatalf("expected mixed CJK text to fall back to pasteboard")
	}
}
