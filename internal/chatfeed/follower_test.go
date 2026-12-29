package chatfeed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestFollowerSnapshotAppendTruncateAndSameSizeRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "claude.jsonl")

	f := New(Config{
		Agent:          "claude",
		SessionID:      "s1",
		TranscriptPath: path,
		Limit:          20,
		Poll:           10 * time.Millisecond,
		PollMax:        40 * time.Millisecond,
	})

	// 1. 文件尚未出现：首轮 KindPending，次轮 KindNone 且退避翻倍
	r1 := f.Tick()
	if r1.Kind != KindPending {
		t.Fatalf("r1.Kind = %v, want KindPending", r1.Kind)
	}
	r2 := f.Tick()
	if r2.Kind != KindNone || r2.Wait <= r1.Wait {
		t.Fatalf("r2 = (%v, %v), want KindNone with backoff > %v", r2.Kind, r2.Wait, r1.Wait)
	}

	// 2. 写入首条消息 + 半行：首帧 KindSnapshot 只含完整行
	l1 := `{"type":"user","uuid":"u1","timestamp":"2026-12-30T01:00:00Z","message":{"content":"first"}}` + "\n"
	partial := `{"type":"assistant","uuid":"a1"`
	if err := os.WriteFile(path, []byte(l1+partial), 0o644); err != nil {
		t.Fatal(err)
	}
	r3 := f.Tick()
	if r3.Kind != KindSnapshot || len(r3.Messages) != 1 || r3.Messages[0].ID != "u1" {
		t.Fatalf("r3 = (%v, %+v), want Snapshot [u1]", r3.Kind, r3.Messages)
	}

	// 3. 补全半行并追加换行：应推送 KindAppended
	rest := `,"timestamp":"2026-12-30T01:00:01Z","message":{"content":[{"type":"text","text":"reply"}]}}` + "\n"
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(rest)
	file.Close()

	r4 := f.Tick()
	if r4.Kind != KindAppended || len(r4.Messages) != 1 || r4.Messages[0].ID != "a1" {
		t.Fatalf("r4 = (%v, %+v), want Appended [a1]", r4.Kind, r4.Messages)
	}

	// 4. 同 inode 截短后立即长回更长内容：FileMark 必须捕获并触发 KindReplacement
	rewritten := `{"type":"user","uuid":"u-new","timestamp":"2026-12-30T01:05:00Z","message":{"content":"rewritten long content to exceed old size completely"}}` + "\n" +
		`{"type":"assistant","uuid":"a-new","timestamp":"2026-12-30T01:05:01Z","message":{"content":[{"type":"text","text":"fresh reply after truncate"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(rewritten), 0o644); err != nil {
		t.Fatal(err)
	}
	r5 := f.Tick()
	if r5.Kind != KindReplacement || len(r5.Messages) != 2 || r5.Messages[0].ID != "u-new" {
		t.Fatalf("r5 = (%v, %+v), want Replacement [u-new, a-new]", r5.Kind, r5.Messages)
	}
}

func TestFollowerSeedFromAndAntigravityRewind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	l0 := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-30T01:00:00Z","content":"<USER_REQUEST>ask</USER_REQUEST>"}` + "\n"
	l1 := `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T01:00:01Z","content":"old-1"}` + "\n"
	if err := os.WriteFile(path, []byte(l0+l1), 0o644); err != nil {
		t.Fatal(err)
	}

	// 从已知行尾偏移续跟：无新增时返回 KindNone（不重复发快照）
	f := New(Config{
		Agent:          "antigravity",
		SessionID:      "agy-1",
		TranscriptPath: path,
		Limit:          20,
		InitialFrom:    int64(len(l0 + l1)),
		Poll:           10 * time.Millisecond,
	})
	if r := f.Tick(); r.Kind != KindNone || !f.Ready() {
		t.Fatalf("seeded tick = (%v, ready=%v), want (KindNone, true)", r.Kind, f.Ready())
	}

	// 追加回退分支 step_index=1：必须检出 rewind 并下发 KindReplacement（过滤掉 old-1）
	rewound := `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T01:00:09Z","content":"new-1"}` + "\n"
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(rewound)
	file.Close()

	r := f.Tick()
	if r.Kind != KindReplacement || len(r.Messages) != 2 {
		t.Fatalf("rewind tick = (%v, %+v), want Replacement with 2 msgs", r.Kind, r.Messages)
	}
	if r.Messages[1].Blocks[0].Text != "new-1" {
		t.Fatalf("msg[1] = %q, want new-1", r.Messages[1].Blocks[0].Text)
	}
}

// TestFollowerCompressedZstNoReplacementLoop 验证 Codex .jsonl.zst 压缩文件首帧 Snapshot 后次轮返回 KindNone，
// 绝不因解压大小 > 磁盘压缩大小陷入无限 KindReplacement 循环（P0-1）。
func TestFollowerCompressedZstNoReplacementLoop(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-1.jsonl.zst")
	var plain strings.Builder
	plain.WriteString(`{"type":"session_meta","payload":{"id":"s-zst"}}` + "\n")
	for i := 0; i < 40; i++ {
		plain.WriteString(`{"type":"event_msg","payload":{"type":"user_message","message":"` + strings.Repeat("compressible-codex-payload-", 20) + `"}}` + "\n")
	}
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	compressed := enc.EncodeAll([]byte(plain.String()), nil)
	enc.Close()
	if len(compressed) >= plain.Len() {
		t.Fatalf("expected compressed (%d) < plain (%d)", len(compressed), plain.Len())
	}
	if err := os.WriteFile(path, compressed, 0o644); err != nil {
		t.Fatal(err)
	}

	f := New(Config{
		Agent:          "codex",
		SessionID:      "s-zst",
		TranscriptPath: path,
		Limit:          10,
		Poll:           10 * time.Millisecond,
	})
	r1 := f.Tick()
	if r1.Kind != KindSnapshot || len(r1.Messages) == 0 {
		t.Fatalf("r1 = (%v, %d msgs), want KindSnapshot with messages", r1.Kind, len(r1.Messages))
	}
	for i := 0; i < 3; i++ {
		if r := f.Tick(); r.Kind != KindNone {
			t.Fatalf("subsequent tick %d = %v, want KindNone (no replacement loop)", i, r.Kind)
		}
	}
}

// TestFollowerGrokInPlaceRewriteTriggersReplacement 验证 Grok chat_history.jsonl 同 inode 原地重写且体积变大时触发 KindReplacement（P1-6）。
func TestFollowerGrokInPlaceRewriteTriggersReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chat_history.jsonl")
	l1 := `{"type":"user","content":"old-prompt-1"}` + "\n"
	if err := os.WriteFile(path, []byte(l1), 0o644); err != nil {
		t.Fatal(err)
	}
	f := New(Config{
		Agent:          "grok",
		SessionID:      "g1",
		TranscriptPath: path,
		Limit:          20,
		Poll:           10 * time.Millisecond,
	})
	r1 := f.Tick()
	if r1.Kind != KindSnapshot || len(r1.Messages) != 1 {
		t.Fatalf("r1 = (%v, %+v), want Snapshot [1]", r1.Kind, r1.Messages)
	}
	// 同 inode 原地覆盖成更长的新内容
	rewritten := `{"type":"user","content":"brand-new-compacted-prompt-longer-than-before"}` + "\n" +
		`{"type":"assistant","content":"brand-new-reply"}` + "\n"
	if err := os.WriteFile(path, []byte(rewritten), 0o644); err != nil {
		t.Fatal(err)
	}
	r2 := f.Tick()
	if r2.Kind != KindReplacement || len(r2.Messages) != 2 {
		t.Fatalf("r2 = (%v, %+v), want Replacement with 2 msgs", r2.Kind, r2.Messages)
	}
}
