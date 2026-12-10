package nativechat

import (
	"os"
	"path/filepath"
	"testing"

	"posse/internal/history"
)

func TestExtractAssistantText(t *testing.T) {
	msgs := []history.ChatMessage{
		{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "old prompt"}}},
		{ID: "a1", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "old reply"}}},
		{ID: "u2", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "new prompt"}}},
		{ID: "a2", Role: "assistant", Blocks: []history.ChatBlock{{Type: "tool_use", Text: "ls"}}},
		{ID: "a3", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "first part"}}},
		{ID: "a3", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "first part"}}},
		{ID: "a4", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "second part"}}},
	}
	got := ExtractAssistantText(msgs)
	want := "first part\n\nsecond part"
	if got != want {
		t.Fatalf("ExtractAssistantText = %q, want %q", got, want)
	}
}

func TestReadRoundReplyDeltaAndTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sid.jsonl")
	turn1 := `{"type":"user","uuid":"u1","timestamp":"2026-10-29T00:00:00Z","message":{"role":"user","content":"hello"}}` + "\n" +
		`{"type":"assistant","uuid":"a1","timestamp":"2026-10-29T00:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"reply one"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(turn1), 0o600); err != nil {
		t.Fatal(err)
	}
	// 首轮 fromOffset=0 读到 reply one
	got, _, watch := ReadRoundReply("claude", "sid", path, 0)
	if watch != path {
		t.Fatalf("watchPath = %q, want %q", watch, path)
	}
	if got != "reply one" {
		t.Fatalf("round 1 reply = %q, want %q", got, "reply one")
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	offset := fi.Size()

	// 文件尚未增长时，不应误把上一轮 reply one 当本轮回复
	if got, _, _ := ReadRoundReply("claude", "sid", path, offset); got != "" {
		t.Fatalf("unchanged file returned %q, want empty", got)
	}

	// 追加第二轮对话，只返回 reply two
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	turn2 := `{"type":"user","uuid":"u2","timestamp":"2026-10-29T00:01:00Z","message":{"role":"user","content":"next"}}` + "\n" +
		`{"type":"assistant","uuid":"a2","timestamp":"2026-10-29T00:01:01Z","message":{"role":"assistant","content":[{"type":"text","text":"reply two"}]}}` + "\n"
	if _, err := f.WriteString(turn2); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	if got, _, _ := ReadRoundReply("claude", "sid", path, offset); got != "reply two" {
		t.Fatalf("round 2 reply = %q, want %q", got, "reply two")
	}
}
