package editor

import (
	"strings"
	"testing"
)

func TestPosseBufferResetDropsPriorFullCopiesFromLog(t *testing.T) {
	b := NewBuffer("initial\n")
	v0 := b.Version()
	big := strings.Repeat("abcdefghij\n", 1024)
	b.Reset(big)
	// 相邻版本仍保留本次 Reset 的增量条目，挂载中的编辑器可直接拿到 reloadChange。
	entries, v1, ok := b.entriesSinceLocked(v0)
	if !ok || len(entries) != 1 || v1 != b.Version() {
		t.Fatalf("expected 1 log entry after first Reset, got ok=%v len=%d v1=%d", ok, len(entries), v1)
	}
	for i := range 20 {
		b.Reset(big + string(rune('a'+i)))
	}
	if len(b.log) != 1 {
		t.Fatalf("expected b.log to retain only latest Reset snapshot, got %d", len(b.log))
	}
}

func TestPosseBufferUndoRespectsByteBudget(t *testing.T) {
	b := NewBuffer("")
	chunk := strings.Repeat("x", 4<<20) // 4 MiB
	for i := range 16 {
		b.Set(chunk + string(rune('a'+i)))
	}
	total := 0
	for i := range b.undo {
		total += b.undo[i].textBytes()
	}
	if total > undoMaxBytes {
		t.Fatalf("undo stack bytes %d exceeded budget %d", total, undoMaxBytes)
	}
	if len(b.undo) == 0 {
		t.Fatal("expected at least the latest undo transaction to remain")
	}
}
