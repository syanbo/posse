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

func TestEscapeComboDarwin(t *testing.T) {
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
