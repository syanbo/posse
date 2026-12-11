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

	// 追加仅非对话元数据行时，fromOffset 增量读取不得跌落 ReadChatTail 误读上一轮旧回复
	fi2, _ := os.Stat(path)
	offset2 := fi2.Size()
	f2, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f2.WriteString(`{"type":"file-history-snapshot","snapshot":{}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = f2.Close()
	if got, _, _ := ReadRoundReply("claude", "sid", path, offset2); got != "" {
		t.Fatalf("metadata-only append leaked old reply %q", got)
	}
}

func TestInputReadyIdleEmptyAndTerminalRoundReply(t *testing.T) {
	// 1. InputReady 不得在无提示符屏幕下对 claude/codex 恒返 true
	blank := []string{"loading...", "still booting"}
	if InputReady("claude", blank) || InputReady("codex", blank) || InputReady("antigravity", blank) {
		t.Fatal("InputReady returned true on screen without input prompt")
	}
	// 2. IdleEmptyInput 必须排除忙碌态和未提交草稿
	agyIdle := []string{
		"────────────────────────────────────────",
		"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
		"────────────────────────────────────────",
	}
	if !IdleEmptyInput("antigravity", agyIdle) {
		t.Fatal("expected IdleEmptyInput true for clean antigravity placeholder")
	}
	agyBusy := []string{
		"● Running command (esc to cancel)",
		"────────────────────────────────────────",
		"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
		"────────────────────────────────────────",
	}
	if IdleEmptyInput("antigravity", agyBusy) {
		t.Fatal("expected IdleEmptyInput false while antigravity is busy")
	}
	claudeDraft := []string{"────────", "❯ 还没发出去的草稿"}
	if IdleEmptyInput("claude", claudeDraft) {
		t.Fatal("expected IdleEmptyInput false when claude prompt has draft text")
	}
	claudeIdle := []string{"────────", "❯ "}
	if !IdleEmptyInput("claude", claudeIdle) {
		t.Fatal("expected IdleEmptyInput true for empty claude prompt")
	}

	// 3. TerminalRoundReply 拦截未完结 tool-call 与末尾 tool 记录，仅放行纯文本终态 assistant 回复
	midTool := []history.ChatMessage{
		{Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "查一下"}}},
		{Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "先查下文件"}, {Type: "tool-call", Name: "read_file"}}},
	}
	if _, ok := TerminalRoundReply(midTool, true); ok {
		t.Fatal("TerminalRoundReply wrongly accepted assistant message with tool-call")
	}
	afterTool := append(midTool, history.ChatMessage{Role: "tool", Blocks: []history.ChatBlock{{Type: "tool-result", Output: "ok"}}})
	if _, ok := TerminalRoundReply(afterTool, true); ok {
		t.Fatal("TerminalRoundReply wrongly accepted turn ending in tool-result")
	}
	finalTurn := append(afterTool, history.ChatMessage{Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "最终结论"}}})
	if reply, ok := TerminalRoundReply(finalTurn, true); !ok || reply == "" {
		t.Fatalf("TerminalRoundReply rejected clean final reply: ok=%v reply=%q", ok, reply)
	}
}
