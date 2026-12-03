package history

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestGrokAgentHostIndexChatAndTrash(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sid := "0d621476-3abf-4ad4-a86f-c6975118812e"
	trDir := filepath.Join(home, ".grok", "agent-host", "projects", "work-repo", "agent-transcripts", sid)
	trPath := filepath.Join(trDir, sid+".jsonl")
	writeFile(t, trPath,
		`{"role":"user","message":{"content":[{"type":"text","text":"<timestamp>Thursday, Dec 3, 2026, 2:36 AM (UTC+8)</timestamp>\n<user_query>检查统一会话索引</user_query>"}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"text","text":"已经核对完成"}]}}`,
	)
	metaDir := filepath.Join(home, ".grok", "agent-host", "sessions", sid)
	writeFile(t, filepath.Join(metaDir, "meta.json"),
		`{"schemaVersion":1,"sessionId":"`+sid+`","createdAtMs":1796236603868,"updatedAtMs":1796238242875,"title":"统一 CLI 验收","workspacePaths":["/work/repo"]}`,
	)
	writeFile(t, filepath.Join(metaDir, "grok-session-model"), "grok-4.7\n")
	writeFile(t, filepath.Join(metaDir, "grok-session-effort"), "grok-4.7\nxhigh\n")

	x := openIndex(t)
	update(t, x, home)
	ctx := context.Background()
	ss, err := x.Sessions(ctx, ListOptions{Agent: "grok"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 1 {
		t.Fatalf("sessions = %+v", ss)
	}
	s := ss[0]
	if s.Agent != "grok" || s.ID != sid || s.Title != "统一 CLI 验收" || s.Cwd != "/work/repo" || s.Model != "grok-4.7" || s.Effort != "xhigh" {
		t.Fatalf("grok host session = %+v", s)
	}
	if s.LastMsg == nil || s.LastMsg.Text != "已经核对完成" {
		t.Fatalf("preview = %+v", s.LastMsg)
	}
	if got := TranscriptPath("grok", sid, ""); got != trPath {
		t.Fatalf("TranscriptPath = %q, want %q", got, trPath)
	}
	if got := ChatWatchPath("grok", sid, ""); got != trPath {
		t.Fatalf("ChatWatchPath = %q, want %q", got, trPath)
	}
	page, err := ReadChatTail("grok", sid, "", 20, 0)
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("ReadChatTail = %+v, %v", page, err)
	}
	trash := TrashPaths(home, s)
	if !slices.Equal(trash, []string{trDir, metaDir}) {
		t.Fatalf("TrashPaths = %v, want [%s %s]", trash, trDir, metaDir)
	}

	// 旧索引库里记在 cursor 名下的会话在更新时自动改记 grok。
	if _, err := x.db.Exec(`UPDATE sessions SET agent='cursor' WHERE session_id=?`, sid); err != nil {
		t.Fatal(err)
	}
	update(t, x, home)
	if ss, err := x.Sessions(ctx, ListOptions{Agent: "grok"}); err != nil || len(ss) != 1 || ss[0].ID != sid {
		t.Fatalf("migrated sessions = %+v, %v", ss, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".grok", "agent-host", "projects")); err != nil {
		t.Fatal(err)
	}
}
