package history

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadChatSinceJSONLAndFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "claude.jsonl")
	l1 := `{"type":"user","uuid":"u1","timestamp":"2026-12-30T01:00:00Z","message":{"content":"hello"}}` + "\n"
	l2 := `{"type":"assistant","uuid":"a1","timestamp":"2026-12-30T01:00:01Z","message":{"content":[{"type":"text","text":"world"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(l1+l2), 0o644); err != nil {
		t.Fatal(err)
	}
	tail, err := ReadChatTail("claude", "s1", path, 10, 0)
	if err != nil {
		t.Fatalf("ReadChatTail: %v", err)
	}
	if len(tail.Messages) != 2 || tail.EndOffset != int64(len(l1+l2)) {
		t.Fatalf("tail = (%d msgs, end=%d), want (2, %d)", len(tail.Messages), tail.EndOffset, len(l1+l2))
	}

	// 追加第三行并写半行尾，验证 ReadChatSince 只读完整行并准确推进 EndOffset
	l3 := `{"type":"user","uuid":"u2","timestamp":"2026-12-30T01:00:02Z","message":{"content":"follow up"}}` + "\n"
	partial := `{"type":"assistant","uuid":"a2"`
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(l3 + partial)
	f.Close()

	sincePage, ok, err := ReadChatSince("claude", "s1", path, tail.EndOffset, 100, 1<<20)
	if err != nil || !ok {
		t.Fatalf("ReadChatSince = (ok=%v, err=%v), want ok=true", ok, err)
	}
	if len(sincePage.Messages) != 1 || sincePage.Messages[0].ID != "u2" {
		t.Fatalf("sincePage msgs = %+v, want [u2]", sincePage.Messages)
	}
	if wantEnd := int64(len(l1 + l2 + l3)); sincePage.EndOffset != wantEnd {
		t.Fatalf("sincePage.EndOffset = %d, want %d", sincePage.EndOffset, wantEnd)
	}

	// 非行首偏移必须返回 ok=false
	if _, ok, err := ReadChatSince("claude", "s1", path, tail.EndOffset-3, 100, 1<<20); err != nil || ok {
		t.Fatalf("misaligned offset = (ok=%v, err=%v), want ok=false", ok, err)
	}
	// 超出文件大小必须返回 ok=false
	if _, ok, err := ReadChatSince("claude", "s1", path, 999999, 100, 1<<20); err != nil || ok {
		t.Fatalf("past-EOF offset = (ok=%v, err=%v), want ok=false", ok, err)
	}
	// 超过 maxItems 返回 ok=false
	if _, ok, err := ReadChatSince("claude", "s1", path, 0, 1, 1<<20); err != nil || ok {
		t.Fatalf("exceed maxItems = (ok=%v, err=%v), want ok=false", ok, err)
	}
	// OpenCode 路径必须直接返回 ok=false（非字节偏移）
	if _, ok, err := ReadChatSince("opencode", "ses_1234", "/tmp/opencode.db#ses_1234", 2, 100, 1<<20); err != nil || ok {
		t.Fatalf("opencode since = (ok=%v, err=%v), want ok=false", ok, err)
	}
}

func TestAntigravityRewindFilteringAndCursorDetection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	// 步骤 0 -> 1 -> 2（随后回退到 1，写入新分支 1 -> 2）
	lines := "" +
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-30T01:00:00Z","content":"<USER_REQUEST>first</USER_REQUEST>"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T01:00:01Z","content":"abandoned-1"}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T01:00:02Z","content":"abandoned-2"}` + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}

	tail1, err := ReadChatTail("antigravity", "c1", path, 20, 0)
	if err != nil {
		t.Fatalf("ReadChatTail before rewind: %v", err)
	}
	if len(tail1.Messages) != 3 {
		t.Fatalf("before rewind got %d msgs, want 3", len(tail1.Messages))
	}

	var cur ChatCursor
	cur.SeedAntigravity(path, tail1.Messages)

	// 写入回退后的新分支 step 1 与 step 2
	rewoundLines := "" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T01:00:05Z","content":"kept-1"}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T01:00:06Z","content":"kept-2"}` + "\n"
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(rewoundLines)
	f.Close()

	// 1. 增量游标必须检出 ErrChatRewound
	if _, _, err := cur.ReadNew("antigravity", path, tail1.EndOffset); !errors.Is(err, ErrChatRewound) {
		t.Fatalf("cursor.ReadNew err = %v, want ErrChatRewound", err)
	}

	// 2. ReadChatSince 跨越回退区间必须返回 ok=false 迫使客户端整页替换
	if _, ok, err := ReadChatSince("antigravity", "c1", path, tail1.EndOffset, 100, 1<<20); err != nil || ok {
		t.Fatalf("ReadChatSince across rewind = (ok=%v, err=%v), want ok=false", ok, err)
	}

	// 3. ReadChatTail 倒序读取必须自动丢弃废弃分支，只留 [first, kept-1, kept-2]
	tail2, err := ReadChatTail("antigravity", "c1", path, 20, 0)
	if err != nil {
		t.Fatalf("ReadChatTail after rewind: %v", err)
	}
	if len(tail2.Messages) != 3 {
		t.Fatalf("after rewind got %d msgs (%+v), want 3", len(tail2.Messages), tail2.Messages)
	}
	wantTexts := []string{"first", "kept-1", "kept-2"}
	for i, want := range wantTexts {
		if got := tail2.Messages[i].Blocks[0].Text; got != want {
			t.Fatalf("msg[%d] = %q, want %q", i, got, want)
		}
	}

	// 4. P1-3 回归：分页 limit=1 向上翻页（beforeOffset > 0）必须用锚点行 step_index 初始化 floor，绝不复活废弃分支
	p1, err := ReadChatTail("antigravity", "c1", path, 1, 0)
	if err != nil || len(p1.Messages) != 1 || p1.Messages[0].Blocks[0].Text != "kept-2" {
		t.Fatalf("page1 = (%+v, %v), want [kept-2]", p1, err)
	}
	p2, err := ReadChatTail("antigravity", "c1", path, 1, p1.BeforeOffset)
	if err != nil || len(p2.Messages) != 1 || p2.Messages[0].Blocks[0].Text != "kept-1" {
		t.Fatalf("page2 = (%+v, %v), want [kept-1]", p2, err)
	}
	p3, err := ReadChatTail("antigravity", "c1", path, 5, p2.BeforeOffset)
	if err != nil || len(p3.Messages) != 1 || p3.Messages[0].Blocks[0].Text != "first" || p3.HasMore {
		t.Fatalf("page3 = (%+v, %v), want [first] with HasMore=false", p3, err)
	}
}

// TestCompleteOffsetWithOver64KBPartialLine 验证文件尾正在写入超过 64KB 的未换行半行时，
// CompleteLineOffset 与 ReadChatTail 准确停在上一完整行，不误返 0 清空页面（P1-4）。
func TestCompleteOffsetWithOver64KBPartialLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "claude.jsonl")
	l1 := `{"type":"user","uuid":"u1","timestamp":"2026-12-30T01:00:00Z","message":{"content":"hello"}}` + "\n"
	bigPartial := `{"type":"assistant","uuid":"a1","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", 96<<10)
	if err := os.WriteFile(path, []byte(l1+bigPartial), 0o644); err != nil {
		t.Fatal(err)
	}
	gotOff := CompleteLineOffset(path, int64(len(l1)+len(bigPartial)))
	if gotOff != int64(len(l1)) {
		t.Fatalf("CompleteLineOffset = %d, want %d", gotOff, len(l1))
	}
	page, err := ReadChatTail("claude", "s1", path, 10, 0)
	if err != nil {
		t.Fatalf("ReadChatTail: %v", err)
	}
	if len(page.Messages) != 1 || page.Messages[0].ID != "u1" || page.EndOffset != int64(len(l1)) {
		t.Fatalf("page = (%d msgs, end=%d), want ([u1], %d)", len(page.Messages), page.EndOffset, len(l1))
	}
}

func TestExtractTodosFromMessages(t *testing.T) {
	in1, _ := json.Marshal(map[string]any{
		"todos": []map[string]any{
			{"content": "Step A", "status": "completed"},
			{"content": "Step B", "status": "in_progress", "activeForm": "Running B"},
		},
	})
	in2, _ := json.Marshal(map[string]any{
		"steps": []map[string]any{
			{"title": "Done 1", "status": "done"},
			{"title": "Next 2", "status": "pending"},
		},
	})
	msgs := []ChatMessage{
		{ID: "m1", Role: "assistant", Blocks: []ChatBlock{{Type: "tool-call", Name: "TodoWrite", Input: in1}}},
		{ID: "m2", Role: "assistant", Blocks: []ChatBlock{{Type: "tool-call", Name: "update_steps", Input: in2}}},
	}
	todos, ok := ExtractTodosFromMessages(msgs)
	if !ok || len(todos) != 2 {
		t.Fatalf("ExtractTodos = (%+v, %v), want 2 items", todos, ok)
	}
	if todos[0].Content != "Done 1" || todos[0].Status != "completed" || todos[1].Content != "Next 2" || todos[1].Status != "pending" {
		t.Fatalf("unexpected todos: %+v", todos)
	}
}
