package history

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func seedOpenCodeTestDB(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema := `
	PRAGMA foreign_keys = ON;
	CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL);
	CREATE TABLE session_v2 (
		id TEXT PRIMARY KEY,
		project_id TEXT NOT NULL,
		parent_id TEXT,
		slug TEXT NOT NULL,
		directory TEXT NOT NULL,
		title TEXT,
		version TEXT NOT NULL,
		cost REAL DEFAULT 0 NOT NULL,
		tokens_input INTEGER DEFAULT 0 NOT NULL,
		tokens_output INTEGER DEFAULT 0 NOT NULL,
		tokens_reasoning INTEGER DEFAULT 0 NOT NULL,
		tokens_cache_read INTEGER DEFAULT 0 NOT NULL,
		tokens_cache_write INTEGER DEFAULT 0 NOT NULL,
		model TEXT,
		time_created INTEGER NOT NULL,
		time_updated INTEGER NOT NULL,
		time_archived INTEGER
	);
	CREATE TABLE session_message (
		id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL,
		type TEXT NOT NULL,
		seq INTEGER NOT NULL,
		time_created INTEGER NOT NULL,
		time_updated INTEGER NOT NULL,
		data TEXT NOT NULL,
		FOREIGN KEY (session_id) REFERENCES session_v2(id) ON DELETE CASCADE
	);
	CREATE TABLE session_part (
		message_id TEXT NOT NULL,
		session_id TEXT NOT NULL,
		ordinal INTEGER NOT NULL,
		type TEXT NOT NULL,
		call_id TEXT,
		time_created INTEGER NOT NULL,
		time_updated INTEGER NOT NULL,
		data TEXT NOT NULL,
		PRIMARY KEY (message_id, ordinal),
		FOREIGN KEY (message_id) REFERENCES session_message(id) ON DELETE CASCADE,
		FOREIGN KEY (session_id) REFERENCES session_v2(id) ON DELETE CASCADE
	);`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}

	catPayload := `[{"info":{"id":"google"},"models":[{"id":"gemini-2.5-pro","providerID":"google","name":"Gemini 2.5 Pro","variants":[{"id":"high"}],"limit":{"context":200000}}]}]`
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(catPayload))
	_ = zw.Close()
	kvVal, _ := json.Marshal(map[string]any{"base": base64.StdEncoding.EncodeToString(gz.Bytes())})
	if _, err := db.Exec(`INSERT INTO kv(key,value,time_created,time_updated) VALUES('models-dev:v7:catalog',?,1000,1000)`, string(kvVal)); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`
		INSERT INTO session_v2(id,project_id,slug,directory,title,version,tokens_input,tokens_cache_read,model,time_created,time_updated)
		VALUES
		('ses_alpha1234','p1','alpha','/tmp/proj','Alpha Session','2.5.1',12000,8000,'{"id":"gemini-2.5-pro","providerID":"google","variant":"high"}',1700000000000,1700000010000),
		('ses_beta5678','p1','beta','/tmp/proj','Beta Session','2.5.1',1000,0,'{"id":"big-pickle","providerID":"opencode"}',1700000020000,1700000030000);
		INSERT INTO session_v2(id,project_id,slug,directory,title,version,model,time_created,time_updated,time_archived)
		VALUES('ses_arch9999','p1','arch','/tmp/proj','Archived','2.5.1','{"id":"big-pickle","providerID":"opencode"}',1700000000000,1700000005000,1700000006000);
	`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`
		INSERT INTO session_message(id,session_id,type,seq,time_created,time_updated,data) VALUES
		('msg_u1','ses_alpha1234','user',1,1700000001000,1700000001000,'{"text":"check https://example.com/docs and run git status","files":[]}'),
		('msg_a1','ses_alpha1234','assistant',2,1700000002000,1700000005000,'{"model":{"id":"gemini-2.5-pro","providerID":"google","variant":"high"},"tokens":{"input":15000,"cache":{"read":5000,"write":0}}}'),
		('msg_u2','ses_beta5678','user',1,1700000021000,1700000021000,'{"text":"hello beta","files":[]}'),
		('msg_a2','ses_beta5678','assistant',2,1700000022000,1700000023000,'{"model":{"id":"big-pickle","providerID":"opencode"}}');
		INSERT INTO session_part(message_id,session_id,ordinal,type,call_id,time_created,time_updated,data) VALUES
		('msg_a1','ses_alpha1234',0,'reasoning',NULL,1700000002500,1700000002500,'{"type":"reasoning","text":"thinking about git"}'),
		('msg_a1','ses_alpha1234',1,'tool','call_1',1700000003000,1700000003500,'{"type":"tool","id":"call_1","name":"shell","state":{"status":"completed","input":{"command":"git status"},"content":[{"type":"text","text":"On branch main"}],"metadata":{"exit":0}}}'),
		('msg_a1','ses_alpha1234',2,'tool','call_2',1700000003600,1700000003800,'{"type":"tool","id":"call_2","name":"mcp__github__list_issues","state":{"status":"completed","input":{},"output":"ok"}}'),
		('msg_a1','ses_alpha1234',3,'text',NULL,1700000004000,1700000004000,'{"type":"text","text":"Repo is clean."}'),
		('msg_a2','ses_beta5678',0,'text',NULL,1700000022500,1700000022500,'{"type":"text","text":"Hi there!"}');
	`); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeIndexChatContextUsageAndDelete(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "opencode.db")
	t.Setenv("OPENCODE_DB", dbPath)
	seedOpenCodeTestDB(t, dbPath)

	idx, err := Open(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	ctx := context.Background()
	if err := idx.Update(ctx, Roots{Home: home}, nil); err != nil {
		t.Fatalf("Update: %v", err)
	}

	sessions, err := idx.Sessions(ctx, ListOptions{Agent: "opencode"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("len(sessions) = %d, want 2 (archived filtered)", len(sessions))
	}
	var alpha Session
	for _, s := range sessions {
		if s.ID == "ses_alpha1234" {
			alpha = s
		}
	}
	if alpha.ID == "" || alpha.Title != "Alpha Session" || alpha.Model != "google/gemini-2.5-pro" || alpha.Effort != "high" {
		t.Fatalf("alpha = %+v", alpha)
	}

	// ReadChatTail + ReadChatNew
	page, err := ReadChatTail("opencode", alpha.ID, alpha.Path, 20, 0)
	if err != nil {
		t.Fatalf("ReadChatTail: %v", err)
	}
	if len(page.Messages) != 3 {
		t.Fatalf("len(page.Messages) = %d, want 3 (user + assistant + tool)", len(page.Messages))
	}
	newMsgs, next, err := ReadChatNew("opencode", alpha.Path, page.Messages[0].Offset+1)
	if err != nil || len(newMsgs) != 2 || next <= page.Messages[len(page.Messages)-1].Offset {
		t.Fatalf("ReadChatNew = %d, next=%d, err=%v", len(newMsgs), next, err)
	}

	// ReadContext
	c, ok := ReadContext("opencode", alpha.Path, "")
	if !ok || c.Used != 20000 || c.Window != 200000 || c.Percent() != 10 {
		t.Fatalf("ReadContext = %+v, %v", c, ok)
	}

	// UsageScanner
	u, err := NewUsageScanner("opencode", alpha.Path).Scan()
	if err != nil {
		t.Fatalf("UsageScanner: %v", err)
	}
	if len(u.CLI) == 0 || u.CLI[0].Name != "git" {
		t.Fatalf("CLI usage = %+v", u.CLI)
	}
	if len(u.MCP) != 1 || u.MCP[0].Server != "github" {
		t.Fatalf("MCP usage = %+v", u.MCP)
	}
	if len(u.Web) != 1 || u.Web[0].Host != "example.com" {
		t.Fatalf("Web usage = %+v", u.Web)
	}

	// DeleteOpenCodeChat 只删 alpha，保留 beta
	if err := DeleteOpenCodeChat(ctx, dbPath, "ses_alpha1234"); err != nil {
		t.Fatalf("DeleteOpenCodeChat: %v", err)
	}
	if _, err := ReadChatTail("opencode", "ses_alpha1234", alpha.Path, 10, 0); err != ErrChatNotFound {
		t.Fatalf("deleted alpha still readable: %v", err)
	}
	if p2, err := ReadChatTail("opencode", "ses_beta5678", OpenCodeSessionPath(dbPath, "ses_beta5678"), 10, 0); err != nil || len(p2.Messages) != 2 {
		t.Fatalf("beta affected by alpha delete: %+v, %v", p2, err)
	}
}

func TestOpenCodeStreamingAttachmentsAndRecursiveDelete(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "opencode.db")
	t.Setenv("OPENCODE_DB", dbPath)
	seedOpenCodeTestDB(t, dbPath)

	imgFile := filepath.Join(home, "shot.png")
	if err := os.WriteFile(imgFile, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 用户消息携带 source.uri (file://...) 图片附件
	uFilesJSON, _ := json.Marshal(map[string]any{
		"text": "look at this screenshot",
		"files": []map[string]any{{
			"mime": "image/png",
			"name": "shot.png",
			"source": map[string]any{
				"type": "uri",
				"uri":  "file://" + imgFile,
			},
		}},
	})
	// 覆盖 v2 StructuredError 工具错误对象、流式未写 tokens 的 assistant 消息以及多级子会话递归删除
	if _, err := db.Exec(`
		UPDATE session_v2 SET tokens_input = 999999, tokens_cache_read = 0 WHERE id = 'ses_alpha1234';
		INSERT INTO session_message(id,session_id,type,seq,time_created,time_updated,data) VALUES
		('msg_u3','ses_alpha1234','user',3,1700000006000,1700000006000,?),
		('msg_a3','ses_alpha1234','assistant',4,1700000007000,1700000007500,'{"model":{"id":"gemini-2.5-pro","providerID":"google","variant":"high"}}');
		INSERT INTO session_part(message_id,session_id,ordinal,type,call_id,time_created,time_updated,data) VALUES
		('msg_a3','ses_alpha1234',0,'reasoning',NULL,1700000007100,1700000007100,'{"type":"reasoning","text":"checking error"}'),
		('msg_a3','ses_alpha1234',1,'tool','call_err',1700000007200,1700000007300,'{"type":"tool","id":"call_err","name":"shell","state":{"status":"error","input":{"command":"false"},"error":{"type":"shell_error","message":"permission denied"}}}');
		INSERT INTO session_v2(id,project_id,parent_id,slug,directory,title,version,time_created,time_updated) VALUES
		('ses_child1','p1','ses_alpha1234','c1','/tmp/proj','Child 1','2.5.1',1700000008000,1700000008000),
		('ses_grand1','p1','ses_child1','g1','/tmp/proj','Grandchild 1','2.5.1',1700000009000,1700000009000);
	`, string(uFilesJSON)); err != nil {
		t.Fatal(err)
	}

	vpath := OpenCodeSessionPath(dbPath, "ses_alpha1234")

	// path 为空时 ReadChatTail 仍可按 OPENCODE_DB 解析
	page, err := ReadChatTail("opencode", "ses_alpha1234", "", 50, 0)
	if err != nil {
		t.Fatalf("ReadChatTail empty path: %v", err)
	}
	var sawImg, sawStructErr bool
	for _, m := range page.Messages {
		for _, b := range m.Blocks {
			if b.Type == "image-ref" && b.Path == imgFile {
				sawImg = true
			}
			if b.Type == "tool-result" && b.IsError && strings.Contains(b.Output, "permission denied") {
				sawStructErr = true
			}
		}
	}
	if !sawImg {
		t.Fatalf("missing file:// source.uri image attachment in ReadChatTail")
	}
	if !sawStructErr {
		t.Fatalf("missing StructuredError tool-result in ReadChatTail")
	}

	// ImageScanner 扫描磁盘图片附件
	imgs, err := NewImageScanner("opencode", vpath).Scan()
	if err != nil {
		t.Fatalf("ImageScanner: %v", err)
	}
	foundDiskImg := false
	for _, im := range imgs {
		if im.Path == imgFile && im.OnDisk {
			foundDiskImg = true
		}
	}
	if !foundDiskImg {
		t.Fatalf("ImageScanner missed source.uri image: %+v", imgs)
	}

	// 最新 assistant 尚未写 tokens 时，ReadContext 取上一条有 tokens 的 assistant (20000)，不回退累计 999999
	c, ok := ReadContext("opencode", vpath, "")
	if !ok || c.Used != 20000 || c.Window != 200000 {
		t.Fatalf("ReadContext = %+v, %v; want Used=20000 Window=200000", c, ok)
	}

	// OpenCodeEndOffset 返回 (maxSeq+1)*2 = (4+1)*2 = 10
	if off := OpenCodeEndOffset(dbPath, "ses_alpha1234"); off != 10 {
		t.Fatalf("OpenCodeEndOffset = %d, want 10", off)
	}

	// 长会话首屏窗口（limit=2）后即便同库其它会话写入，ChatCursor.ReadNew 也不能把首屏之前的旧消息误当新增返回
	tailPage, err := ReadChatTail("opencode", "ses_alpha1234", vpath, 2, 0)
	if err != nil || len(tailPage.Messages) != 2 {
		t.Fatalf("ReadChatTail(limit=2) = %d msgs, err=%v", len(tailPage.Messages), err)
	}
	var cur ChatCursor
	cur.SeedOpenCode(vpath, tailPage.Messages)
	nextOff := tailPage.Messages[len(tailPage.Messages)-1].Offset + 1
	// 另一会话写入使 opencode.db 变更戳变化
	if _, err := db.Exec(`UPDATE session_v2 SET time_updated = time_updated + 1000 WHERE id = 'ses_beta5678'`); err != nil {
		t.Fatal(err)
	}
	if msgs, _, err := cur.ReadNew("opencode", vpath, nextOff); err != nil || len(msgs) != 0 {
		t.Fatalf("unrelated DB write leaked %d older messages outside tail window: %+v, err=%v", len(msgs), msgs, err)
	}
	// 同一 msg_a3 (seq=4) 追加 text part，应只返回这一条更新后的 assistant 消息
	if _, err := db.Exec(`
		INSERT INTO session_part(message_id,session_id,ordinal,type,call_id,time_created,time_updated,data)
		VALUES ('msg_a3','ses_alpha1234',2,'text',NULL,1700000007600,1700000007600,'{"type":"text","text":"Final streamed answer"}');
	`); err != nil {
		t.Fatal(err)
	}
	delta, _, err := cur.ReadNew("opencode", vpath, nextOff)
	if err != nil || len(delta) != 1 {
		t.Fatalf("in-place streaming ReadNew = %d msgs, err=%v; want 1 updated assistant msg", len(delta), err)
	}
	sawStreamed := false
	for _, b := range delta[0].Blocks {
		if b.Type == "text" && b.Text == "Final streamed answer" {
			sawStreamed = true
		}
	}
	if !sawStreamed {
		t.Fatalf("updated assistant message missing streamed text: %+v", delta[0].Blocks)
	}

	// 递归删除 alpha + child1 + grand1（UNION 防止脏数据环引用无限递归），保留 beta
	if err := DeleteOpenCodeChat(context.Background(), dbPath, "ses_alpha1234"); err != nil {
		t.Fatalf("DeleteOpenCodeChat recursive: %v", err)
	}
	for _, gone := range []string{"ses_alpha1234", "ses_child1", "ses_grand1"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM session_v2 WHERE id = ?`, gone).Scan(&n); err != nil || n != 0 {
			t.Fatalf("expected %s deleted, count=%d err=%v", gone, n, err)
		}
	}
	var betaN int
	if err := db.QueryRow(`SELECT COUNT(*) FROM session_v2 WHERE id = 'ses_beta5678'`).Scan(&betaN); err != nil || betaN != 1 {
		t.Fatalf("beta count = %d, err=%v", betaN, err)
	}
}

func TestOpenCodeSkillStats(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "opencode.db")
	t.Setenv("OPENCODE_DB", dbPath)
	seedOpenCodeTestDB(t, dbPath)

	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		INSERT INTO session_part(message_id,session_id,ordinal,type,call_id,time_created,time_updated,data) VALUES
		('msg_a1','ses_alpha1234',4,'tool','call_skill',1700000004500,1700000004500,'{"type":"tool","id":"call_skill","name":"skill","state":{"status":"completed","input":{"id":"posse-tasks"},"output":"loaded"}}');
	`); err != nil {
		t.Fatal(err)
	}

	cachePath := filepath.Join(t.TempDir(), "skill-usage.json")
	stats, err := SkillStats(context.Background(), Roots{Home: home}, cachePath, nil)
	if err != nil {
		t.Fatalf("SkillStats: %v", err)
	}
	sk := stats.Skills["posse-tasks"]
	if sk == nil || sk.Count != 1 || sk.Sessions != 1 || sk.ByAgent["opencode"] != 1 {
		t.Fatalf("Skills[posse-tasks] = %+v", sk)
	}
	mcp := stats.MCP["github"]
	if mcp == nil || mcp.Count != 1 || mcp.Sessions != 1 || mcp.ByAgent["opencode"] != 1 {
		t.Fatalf("MCP[github] = %+v", mcp)
	}

	// 二次读取命中缓存后删除会话，应自动从统计和缓存中清理
	if err := DeleteOpenCodeChat(context.Background(), dbPath, "ses_alpha1234"); err != nil {
		t.Fatal(err)
	}
	stats2, err := SkillStats(context.Background(), Roots{Home: home}, cachePath, nil)
	if err != nil {
		t.Fatalf("SkillStats after delete: %v", err)
	}
	if len(stats2.Skills) != 0 || len(stats2.MCP) != 0 {
		t.Fatalf("expected deleted session removed from stats, got skills=%+v mcp=%+v", stats2.Skills, stats2.MCP)
	}
}
