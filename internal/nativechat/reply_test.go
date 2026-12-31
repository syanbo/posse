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
	claudePlaceholder := []string{"────────", `❯ Try "fix lint errors"`, "────────"}
	if !IdleEmptyInput("claude", claudePlaceholder) {
		t.Fatal("expected IdleEmptyInput true for claude placeholder prompt")
	}
	claudeBusyFooter := []string{"────────", "❯ ", "────────", "  esc to interrupt · tab to queue"}
	if IdleEmptyInput("claude", claudeBusyFooter) {
		t.Fatal("expected IdleEmptyInput false when claude shows busy footer")
	}
	codexPlaceholder := []string{"• Done", "› Ask Codex to do anything", "  gpt-5.4 · 10% left · ~/work"}
	if !IdleEmptyInput("codex", codexPlaceholder) {
		t.Fatal("expected IdleEmptyInput true for codex placeholder prompt")
	}
	codexBusyFooter := []string{"› ", "  esc to interrupt"}
	if IdleEmptyInput("codex", codexBusyFooter) {
		t.Fatal("expected IdleEmptyInput false when codex shows busy footer")
	}
	codexHistoricalPrompt := []string{"› ", "• Streaming reply"}
	if IdleEmptyInput("codex", codexHistoricalPrompt) {
		t.Fatal("expected IdleEmptyInput false when codex has output below prompt")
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

func TestDrafterCodexTruncatesTriangleToolLinesAndDedupesKnownReply(t *testing.T) {
	d := NewDrafter("codex")
	screen := []string{
		"• 我会执行一次 sleep 3，不改文件。",
		"  ▸ Ran sleep 3",
		"› Ask Codex to do anything",
		"  gpt-6.3-astra · 93% left",
	}
	// 正文落盘前：只提取正文行，不把新版 codex-cli 的 "▸ Ran sleep 3" 拼进草稿。
	if got, changed := d.Next(screen, 80, true); !changed || got != "我会执行一次 sleep 3，不改文件。" {
		t.Fatalf("before Note: got=%q changed=%v", got, changed)
	}
	// 正文写入日志后：命中 d.known 自动清空草稿，不在底部重复渲染草稿卡。
	d.Note([]history.ChatMessage{
		{Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "我会执行一次 sleep 3，不改文件。"}}},
	})
	if got, changed := d.Next(screen, 80, true); !changed || got != "" {
		t.Fatalf("after Note: got=%q changed=%v, want empty draft", got, changed)
	}
}

func TestExtractAssistantTextFiltersPreToolProgressAndDetectsBackgroundTask(t *testing.T) {
	// 复现 12-13 2418 与 12-21 2446：工具调用前输出的过程播报/英文思考不得粘在最终报告开头
	msgs := []history.ChatMessage{
		{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "查一下报障"}}},
		{ID: "a_pre", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "I am tracing the user wallet balance..."}}},
		{ID: "t1", Role: "tool", Blocks: []history.ChatBlock{{Type: "text", Text: "run_command: sls query"}}},
		{ID: "a_mid", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "正在批量对比分析近期 65 份线上日志..."}}},
		{ID: "t2", Role: "tool", Blocks: []history.ChatBlock{{Type: "text", Text: "Created At: ...\nTool is running as a background task with task id: sid/task-2508"}}},
		{ID: "a_final", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "**现象与复现判断**\n已定位根因"}}},
	}
	if got := ExtractAssistantText(msgs); got != "**现象与复现判断**\n已定位根因" {
		t.Fatalf("ExtractAssistantText leaked pre-tool progress: %q", got)
	}
	if !HasPendingBackgroundTask(msgs) {
		t.Fatal("expected HasPendingBackgroundTask to detect running background task in current turn")
	}

	// H3 回归：后台任务完成唤醒（SYSTEM_MESSAGE 解析成的 tool-result）应抵消对应 task id，且剥离唤醒前过渡语
	afterDone := append(msgs,
		history.ChatMessage{ID: "t3", Role: "tool", Blocks: []history.ChatBlock{{Type: "tool-result", Output: `Task id "sid/task-2508" finished with result:\nexit 0`}}},
		history.ChatMessage{ID: "a_after", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "**最终结论**\n已核实完成"}}},
	)
	if HasPendingBackgroundTask(afterDone) {
		t.Fatal("expected HasPendingBackgroundTask to return false once task-2508 finished")
	}
	if got := ExtractAssistantText(afterDone); got != "**最终结论**\n已核实完成" {
		t.Fatalf("ExtractAssistantText after SYSTEM_MESSAGE completion = %q", got)
	}

	// 多后台任务：仅完成其中 1 个时仍应返回 true，全部完成后返回 false
	multi := []history.ChatMessage{
		{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "查两个日志"}}},
		{ID: "t1", Role: "tool", Blocks: []history.ChatBlock{{Type: "tool-result", Output: "Tool is running as a background task with task id: sid/task-1"}}},
		{ID: "t2", Role: "tool", Blocks: []history.ChatBlock{{Type: "tool-result", Output: "Tool is running as a background task with task id: sid/task-2"}}},
		{ID: "d1", Role: "tool", Blocks: []history.ChatBlock{{Type: "tool-result", Output: `Task id "sid/task-1" finished with result: ok`}}},
	}
	if !HasPendingBackgroundTask(multi) {
		t.Fatal("expected true while sid/task-2 is still pending")
	}
	multi = append(multi, history.ChatMessage{ID: "d2", Role: "tool", Blocks: []history.ChatBlock{{Type: "tool-result", Output: `Task id "sid/task-2" finished with result: ok`}}})
	if HasPendingBackgroundTask(multi) {
		t.Fatal("expected false once both sid/task-1 and sid/task-2 finished")
	}

	// 新一轮没有后台任务时不应误报
	nextTurn := append(msgs,
		history.ChatMessage{ID: "u2", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "下一轮"}}},
		history.ChatMessage{ID: "a_next", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "已完成"}}},
	)
	if HasPendingBackgroundTask(nextTurn) {
		t.Fatal("HasPendingBackgroundTask must scope to latest user turn only")
	}
}
