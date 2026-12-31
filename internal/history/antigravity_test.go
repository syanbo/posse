package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const antigravitySID = "22222222-2222-4222-8222-222222222222"

func antigravityFixture(t *testing.T, home string) string {
	t.Helper()
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", antigravitySID, ".system_generated", "logs", "transcript.jsonl")
	writeFile(t, path,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-18T07:00:00Z","content":"<USER_REQUEST>Fix widget</USER_REQUEST><ADDITIONAL_METADATA>private metadata</ADDITIONAL_METADATA><USER_SETTINGS_CHANGE>hidden settings</USER_SETTINGS_CHANGE>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-18T07:00:01Z","model":"gemini-example","thinking":"secret reasoning","input_tokens":100,"cache_read_tokens":250,"tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/.agents/skills/check/SKILL.md\""}},{"name":"run_command","args":{"CommandLine":"\"git status\""}}]}`,
		`{"step_index":2,"type":"GENERIC","created_at":"2026-11-18T07:00:02Z","content":"tool result"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-11-18T07:00:03Z","content":"Fixed widget","thinking":"hidden thoughts"}`,
		`{"step_index":4,"type":"INTERNAL","content":"discard this"}`,
	)
	writeFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "cache", "conversation_metadata.json"), `{"conversations":{"`+antigravitySID+`":{"summary":{"ID":"`+antigravitySID+`","Title":"Widget fix","WorkspaceURIs":["file:///repo/a%20b"],"UpdatedAt":"2026-11-18T07:00:03Z"}}}}`)
	return path
}

// 行格式取自 agy 1.5.11 的真实会话：先读工具说明，再经 call_mcp_tool 调用；结果是紧跟的 GENERIC，出错时 status 为 ERROR。
func TestAntigravityMCPUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	writeFile(t, path,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:07:09Z","tool_calls":[{"name":"read_file","args":{"Path":"\"/Users/x/.gemini/antigravity-cli/mcp/droidmirror/device_list.json\""}},{"name":"read_file","args":{"Path":"\"/Users/x/.gemini/antigravity-cli/mcp/droidmirror/device_info.json\""}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:07:10Z","content":"schema"}`,
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:07:10Z","content":"schema"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:07:10Z","tool_calls":[{"name":"call_mcp_tool","args":{"Arguments":"{}","ServerName":"\"droidmirror\"","ToolName":"\"device_list\""}},{"name":"call_mcp_tool","args":{"Arguments":"{\"url\":\"https://example.com/a\"}","ServerName":"\"droidmirror\"","ToolName":"\"device_info\""}}]}`,
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:07:16Z","content":"devices"}`,
		`{"step_index":6,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:07:16Z","content":"info"}`,
		`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:07:16Z","tool_calls":[{"name":"call_mcp_tool","args":{"Arguments":"{}","ServerName":"\"droidmirror\"","ToolName":"\"screen_act\""}}]}`,
		`{"step_index":8,"source":"MODEL","type":"GENERIC","status":"ERROR","error":"probe failure","created_at":"2026-11-20T09:07:20Z","content":"Encountered error in step execution: probe failure"}`,
	)
	u, err := NewUsageScanner("antigravity", path).Scan()
	if err != nil {
		t.Fatal(err)
	}
	want := []MCPUsage{{Server: "droidmirror", Count: 2, Tools: []UsageItem{{Name: "device_info", Count: 1}, {Name: "device_list", Count: 1}}}}
	if !reflect.DeepEqual(u.MCP, want) {
		t.Fatalf("mcp: %+v", u.MCP)
	}
	var calls, failed int
	for _, e := range u.Events {
		if e.Server != "" {
			calls++
			if e.Failed {
				failed++
				if e.Tool != "screen_act" {
					t.Fatalf("wrong call marked failed: %+v", e)
				}
			}
		}
	}
	if calls != 3 || failed != 1 || len(u.Skills) != 0 {
		t.Fatalf("events: %+v skills: %+v", u.Events, u.Skills)
	}
	if len(u.Web) != 1 || u.Web[0].Host != "example.com" {
		t.Fatalf("web: %+v", u.Web)
	}
}

func TestAntigravityHistory(t *testing.T) {
	home := t.TempDir()
	path := antigravityFixture(t, home)
	t.Setenv("HOME", home)
	x := openIndex(t)
	update(t, x, home)
	sessions, err := x.Sessions(context.Background(), ListOptions{Agent: "antigravity"})
	if err != nil || len(sessions) != 1 {
		t.Fatal(sessions, err)
	}
	s := sessions[0]
	if s.ID != antigravitySID || s.Title != "Widget fix" || s.Cwd != "/repo/a b" || s.Model != "gemini-example" {
		t.Fatal(s)
	}
	if got := search(t, x, "secret", SearchOptions{}); len(got) != 0 {
		t.Fatal(got)
	}
	transcript, err := x.Transcript(context.Background(), s, TranscriptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var thought bool
	for _, m := range transcript {
		if m.Role == "reasoning" && m.Text == "secret reasoning" {
			thought = true
		}
	}
	if !thought {
		t.Fatal(transcript)
	}
	if got := search(t, x, "private", SearchOptions{}); len(got) != 0 {
		t.Fatal(got)
	}
	if got := TranscriptPath("antigravity", antigravitySID, ""); got != path {
		t.Fatal(got)
	}
	c, ok := ReadContext("antigravity", path, "")
	if !ok || c.Used != 350 || c.Window != 0 {
		t.Fatal(c, ok)
	}
	u, err := NewUsageScanner("antigravity", path).Scan()
	if err != nil || len(u.Skills) != 1 || u.Skills[0].Name != "check" || len(u.CLI) != 1 || u.CLI[0].Name != "git" {
		t.Fatal(u, err)
	}
	page, err := ReadChatTail("antigravity", antigravitySID, path, 20, 0)
	if err != nil || len(page.Messages) != 4 {
		t.Fatal(page, err)
	}
	if page.Messages[0].Blocks[0].Text != "Fix widget" {
		t.Fatal(page.Messages[0])
	}
	before, _ := os.Stat(path)
	appendFile(t, path, `{"step_index":5,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-18T07:00:04Z","content":"Next turn"}`)
	msgs, end, err := ReadChatNew("antigravity", path, before.Size())
	if err != nil || len(msgs) != 1 || msgs[0].Blocks[0].Text != "Next turn" || end <= before.Size() {
		t.Fatal(msgs, end, err)
	}
	if err := CheckTrashSession(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if got := TrashPaths(home, s); !reflect.DeepEqual(got, []string{AntigravityBrainDir(path)}) {
		t.Fatal(got)
	}
	s.ID = "another"
	if CheckTrashSession(context.Background(), s) == nil || len(TrashPaths(home, s)) != 0 {
		t.Fatal("mismatched identity accepted")
	}
	meta := filepath.Join(home, ".gemini", "antigravity-cli", "cache", "conversation_metadata.json")
	writeFile(t, meta, `{"conversations":{"`+antigravitySID+`":{"is_internal":true}}}`)
	update(t, x, home)
	sessions, err = x.Sessions(context.Background(), ListOptions{Agent: "antigravity"})
	if err != nil || len(sessions) != 0 {
		t.Fatal("internal session indexed", sessions, err)
	}
}

func TestAntigravityFullTranscript(t *testing.T) {
	home := t.TempDir()
	path := antigravityFixture(t, home)
	r := map[string]any{"step_index": 9, "type": "PLANNER_RESPONSE", "created_at": "2026-11-18T07:10:00Z", "content": "short", "truncated_fields": []string{"content"}}
	b, _ := json.Marshal(r)
	appendFile(t, path, string(b))
	r["content"] = "complete response"
	delete(r, "truncated_fields")
	b, _ = json.Marshal(r)
	writeFile(t, filepath.Join(filepath.Dir(path), "transcript_full.jsonl"), string(b))
	page, err := ReadChatTail("antigravity", antigravitySID, path, 1, 0)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Blocks[0].Text != "complete response" {
		t.Fatal(page, err)
	}
	r["created_at"] = "2026-10-01T00:00:00Z"
	b, _ = json.Marshal(r)
	writeFile(t, filepath.Join(filepath.Dir(path), "transcript_full.jsonl"), string(b))
	page, err = ReadChatTail("antigravity", antigravitySID, path, 1, 0)
	if err != nil || page.Messages[0].Blocks[0].Text != "short" {
		t.Fatal("mismatched full row accepted", page, err)
	}
}

func TestAntigravityMedia(t *testing.T) {
	path := antigravityFixture(t, t.TempDir())
	appendFile(t, path,
		`{"step_index":10,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"image","media":[{"mime_type":"image/png","uri":"file:///tmp/a%20b.png"},{"mime_type":"image/png","uri":"/tmp/100%20literal/paste.png"}]}`,
		`{"step_index":11,"type":"GENERIC","media":[{"mime_type":"video/mp4","uri":"file:///tmp/movie.mp4"},{"mime_type":"video/mp4","uri":"/tmp/clip.mp4"},{"mime_type":"image/png","uri":"/tmp/.tempmediaStorage/shot.png"},{"mime_type":"image/png","uri":"https://example.com/not-local.png"},{"mime_type":"image/png","uri":"//example.com/proto-relative.png"},{"mime_type":"image/png","uri":"file://remote/tmp/r.png"},{"mime_type":"image/png","uri":"relative/img.png"}]}`,
	)
	images, err := NewImageScanner("antigravity", path).Scan()
	if err != nil || len(images) != 3 {
		t.Fatalf("images = %+v, err = %v", images, err)
	}
	if images[0].Path != "/tmp/a b.png" || !images[0].Pasted {
		t.Fatalf("images[0] = %+v", images[0])
	}
	if images[1].Path != "/tmp/100%20literal/paste.png" || !images[1].Pasted {
		t.Fatalf("images[1] = %+v", images[1])
	}
	if images[2].Path != "/tmp/.tempmediaStorage/shot.png" || images[2].Pasted {
		t.Fatalf("images[2] = %+v", images[2])
	}
	videos, err := NewVideoScanner("antigravity", path).Scan()
	if err != nil || len(videos) != 2 || videos[0].Path != "/tmp/movie.mp4" || videos[1].Path != "/tmp/clip.mp4" {
		t.Fatalf("videos = %+v, err = %v", videos, err)
	}
	// 对话流应输出与其他 agent 一致的 image-ref 块，兼容 file:// 与裸绝对路径。
	page, err := ReadChatTail("antigravity", antigravitySID, path, 2, 0)
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("chat tail = %+v, err = %v", page, err)
	}
	gotUser := page.Messages[0].Blocks
	if len(gotUser) != 3 || gotUser[1].Type != "image-ref" || gotUser[1].Path != "/tmp/a b.png" || gotUser[2].Type != "image-ref" || gotUser[2].Path != "/tmp/100%20literal/paste.png" {
		t.Fatalf("user blocks = %+v", gotUser)
	}
	gotTool := page.Messages[1].Blocks
	if len(gotTool) != 1 || gotTool[0].Type != "image-ref" || gotTool[0].Path != "/tmp/.tempmediaStorage/shot.png" {
		t.Fatalf("tool blocks = %+v", gotTool)
	}
	for _, bad := range []string{"", "relative/a.png", "//example.com/a.png", "https://example.com/a.png", "file://remote/a.png", "file:////example.com/a.png", "/tmp/bad\x00.png", "file:///tmp/bad%00.png"} {
		if got := antigravityFileURI(bad); got != "" {
			t.Fatalf("antigravityFileURI(%q) = %q, want empty", bad, got)
		}
	}
	if got := antigravityFileURI("file://localhost/tmp/a%20b.png"); got != "/tmp/a b.png" {
		t.Fatalf("localhost file uri = %q", got)
	}
}

func TestAntigravityUserPastedImagePaths(t *testing.T) {
	path := antigravityFixture(t, t.TempDir())
	appendFile(t, path,
		`{"step_index":20,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n/var/folders/l0/abc/T/posse-paste-3815200156.png\n这里的 上下文 icon 期望补细节\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n</ADDITIONAL_METADATA>"}`,
		`{"step_index":21,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n'/Users/demo/Library/Application Support/shot 1.png'\n帮我看看\n</USER_REQUEST>"}`,
		`{"step_index":22,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n/tmp/posse-paste-1.png /tmp/posse-paste-2.jpg 对比这两张\n</USER_REQUEST>"}`,
		`{"step_index":23,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n帮我修复 /Users/demo/logo.png 加载失败，以及 /tmp/posse-paste-9.mp4 粘贴问题\n</USER_REQUEST>"}`,
	)

	page, err := ReadChatTail("antigravity", antigravitySID, path, 4, 0)
	if err != nil || len(page.Messages) != 4 {
		t.Fatalf("chat tail = %+v, err = %v", page, err)
	}
	// 1. 换行粘贴 posse-paste-*.png：拆成 image-ref + 干净正文
	b0 := page.Messages[0].Blocks
	if len(b0) != 2 || b0[0].Type != "image-ref" || b0[0].Path != "/var/folders/l0/abc/T/posse-paste-3815200156.png" || b0[1].Type != "text" || b0[1].Text != "这里的 上下文 icon 期望补细节" {
		t.Fatalf("msg0 blocks = %+v", b0)
	}
	// 2. 带空格引号的独立行本地图片路径：正确去引号提取 image-ref
	b1 := page.Messages[1].Blocks
	if len(b1) != 2 || b1[0].Type != "image-ref" || b1[0].Path != "/Users/demo/Library/Application Support/shot 1.png" || b1[1].Text != "帮我看看" {
		t.Fatalf("msg1 blocks = %+v", b1)
	}
	// 3. 单行多张 posse-paste-* 与说明同排：提取两张图并保留正文
	b2 := page.Messages[2].Blocks
	if len(b2) != 3 || b2[0].Path != "/tmp/posse-paste-1.png" || b2[1].Path != "/tmp/posse-paste-2.jpg" || b2[2].Text != "对比这两张" {
		t.Fatalf("msg2 blocks = %+v", b2)
	}
	// 4. 正文中途提及图片路径与视频路径不得误提取
	b3 := page.Messages[3].Blocks
	if len(b3) != 1 || b3[0].Type != "text" {
		t.Fatalf("msg3 should remain pure text, got %+v", b3)
	}

	// 5. ImageScanner 必须在没有 "media" 键时也能扫描 USER_INPUT 粘贴的本地图片路径。
	imgs, err := NewImageScanner("antigravity", path).Scan()
	if err != nil {
		t.Fatalf("ImageScanner.Scan: %v", err)
	}
	wantImgPaths := []string{
		"/var/folders/l0/abc/T/posse-paste-3815200156.png",
		"/Users/demo/Library/Application Support/shot 1.png",
		"/tmp/posse-paste-1.png",
		"/tmp/posse-paste-2.jpg",
	}
	if len(imgs) != len(wantImgPaths) {
		t.Fatalf("ImageScanner images = %+v, want %d paths", imgs, len(wantImgPaths))
	}
	for i, want := range wantImgPaths {
		if imgs[i].Path != want || !imgs[i].Pasted {
			t.Fatalf("imgs[%d] = %+v, want pasted %q", i, imgs[i], want)
		}
	}
}

func TestCrossAgentUserPastedImagePaths(t *testing.T) {
	pastePath := "/var/folders/l0/abc/T/posse-paste-3565755183.png"

	// 1. Claude：纯文本粘贴路径提取 image-ref + 干净正文；若已含结构化 image 块则不重复提取。
	clRaw := []byte(`{"type":"user","uuid":"u1","timestamp":"2026-12-31T10:00:00Z","message":{"role":"user","content":"` + pastePath + `\n帮我看下这张图"}}`)
	clMsg := decodeClaudeLine(clRaw, clRaw, 0)
	if clMsg == nil || len(clMsg.Blocks) != 2 || clMsg.Blocks[0].Type != "image-ref" || clMsg.Blocks[0].Path != pastePath || clMsg.Blocks[1].Text != "帮我看下这张图" {
		t.Fatalf("claude plain pasted image = %+v", clMsg)
	}
	clStructRaw := []byte(`{"type":"user","uuid":"u2","timestamp":"2026-12-31T10:00:01Z","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}},{"type":"text","text":"` + pastePath + `\n帮我看下"}]}}`)
	clStruct := decodeClaudeLine(clStructRaw, clStructRaw, 10)
	imgCount := 0
	for _, b := range clStruct.Blocks {
		if b.Type == "image-ref" {
			imgCount++
		}
	}
	if imgCount != 1 {
		t.Fatalf("claude with structured image must not duplicate image-ref: %+v", clStruct.Blocks)
	}

	// 2. Codex：user_message 纯文本粘贴路径提取 image-ref + 干净正文。
	cdxMsg := codexUserMessage("c1", &codexPayload{Message: pastePath + "\n排查样式"}, nil, 0, 0)
	if cdxMsg == nil || len(cdxMsg.Blocks) != 2 || cdxMsg.Blocks[0].Type != "image-ref" || cdxMsg.Blocks[0].Path != pastePath || cdxMsg.Blocks[1].Text != "排查样式" {
		t.Fatalf("codex pasted image = %+v", cdxMsg)
	}

	// 3. Grok：纯文本 posse-paste-* 提取 image-ref + 干净正文（对齐真实会话 f1a75d85）。
	var gSeg grokChatSeg
	gSeg.role = "user"
	gSeg.text.WriteString(pastePath + "\n看看哪里错了")
	gMsg := gSeg.message()
	if gMsg == nil || len(gMsg.Blocks) != 2 || gMsg.Blocks[0].Type != "image-ref" || gMsg.Blocks[0].Path != pastePath || gMsg.Blocks[1].Text != "看看哪里错了" {
		t.Fatalf("grok pasted image = %+v", gMsg)
	}

	// 4. OpenCode：纯文本 posse-paste-* 提取 image-ref + 干净正文；已有文件附件时不重复提取。
	ocMsgs := opencodeRowsToChatMessages([]opencodeMsgRow{
		{id: "m1", seq: 1, typ: "user", data: `{"text":"` + pastePath + `\n请核对"}`},
		{id: "m2", seq: 2, typ: "user", data: `{"text":"` + pastePath + `\n已有附件","files":[{"mime":"image/png","url":"file://` + pastePath + `"}]}`},
	})
	if len(ocMsgs) != 2 {
		t.Fatalf("opencode msgs = %+v", ocMsgs)
	}
	if len(ocMsgs[0].Blocks) != 2 || ocMsgs[0].Blocks[0].Type != "image-ref" || ocMsgs[0].Blocks[0].Path != pastePath || ocMsgs[0].Blocks[1].Text != "请核对" {
		t.Fatalf("opencode plain pasted image = %+v", ocMsgs[0].Blocks)
	}
	ocImgs := 0
	for _, b := range ocMsgs[1].Blocks {
		if b.Type == "image-ref" {
			ocImgs++
		}
	}
	if ocImgs != 1 {
		t.Fatalf("opencode with file attachment must not duplicate image-ref: %+v", ocMsgs[1].Blocks)
	}

	// 5. Claude 2.1.358 多行粘贴包裹 <pasted_content id="...">...</pasted_content id="..."> 时应剥掉外壳标签。
	clPasteRaw := []byte(`{"type":"user","uuid":"u3","timestamp":"2026-12-31T10:00:02Z","message":{"role":"user","content":"<pasted_content id=\"2649\">\n第一行\n第二行\n</pasted_content id=\"2649\">"}}`)
	clPaste := decodeClaudeLine(clPasteRaw, clPasteRaw, 20)
	if clPaste == nil || len(clPaste.Blocks) != 1 || clPaste.Blocks[0].Text != "第一行\n第二行" {
		t.Fatalf("claude pasted_content unwrap = %+v", clPaste)
	}
}

func TestAntigravitySubagents(t *testing.T) {
	home := t.TempDir()
	antigravityFixture(t, home)
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	db, err := sql.Open("sqlite", filepath.Join(base, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, query := range []string{
		`CREATE TABLE conversation_summaries (conversation_id TEXT, parent_conversation_id TEXT, nesting_depth INTEGER)`,
		`CREATE TABLE conversation_parents (conversation_id TEXT, parent_id TEXT)`,
		`INSERT INTO conversation_parents VALUES ('` + antigravitySID + `', 'parent')`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	got := discover(Roots{Home: home})
	if len(got) != 1 || got[0].parent != "parent" {
		t.Fatalf("discover = %+v", got)
	}
	x := openIndex(t)
	update(t, x, home)
	ss, err := x.Sessions(context.Background(), ListOptions{Agent: "antigravity"})
	if err != nil || len(ss) != 1 || ss[0].ID != antigravitySID || ss[0].Parent != "parent" {
		t.Fatalf("orphan child = %+v %v", ss, err)
	}
}

func TestAntigravityTrashSymlink(t *testing.T) {
	home := t.TempDir()
	path := antigravityFixture(t, home)
	dir := AntigravityBrainDir(path)
	outside := filepath.Join(t.TempDir(), "session")
	if err := os.Rename(dir, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if got := TrashPaths(home, Session{Agent: "antigravity", ID: antigravitySID, Path: path}); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAntigravityTitle(t *testing.T) {
	home := t.TempDir()
	base := AntigravityBase(home)
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(base, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, title text NOT NULL DEFAULT "");
		INSERT INTO conversation_summaries VALUES (?, 'Stale Summary Title')`, antigravitySID); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// 没有 annotations/<UUID>.pbtxt 时回退读摘要库。
	if got := AntigravityTitle(home, antigravitySID); got != "Stale Summary Title" {
		t.Fatalf("summary fallback = %q", got)
	}

	pbtxt := filepath.Join(base, "annotations", antigravitySID+".pbtxt")
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"compact", "title:\"1124｜修复｜agy 会话改名 404\"\n", "1124｜修复｜agy 会话改名 404"},
		{"nested_before_top", "pinned: true\nside_question_titles { key: \"1\" value: \"x\" title: \"nested\" }\n# comment\ntitle: \"Outer \\\"Quoted\\\" \\\\ Title\"\n", `Outer "Quoted" \ Title`},
		{"octal_utf8", "title: \"\\344\\277\\256\\345\\244\\215\"\n", "修复"},
		{"concat_and_unicode", "pinned:true title:\"Hello \" \"\\u4e16\\u754c\"", "Hello 世界"},
		{"no_title_falls_back", "pinned: true\n", "Stale Summary Title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFile(t, pbtxt, tc.body)
			if got := AntigravityTitle(home, antigravitySID); got != tc.want {
				t.Fatalf("AntigravityTitle = %q, want %q", got, tc.want)
			}
		})
	}

	// 非 UUID 不读取 annotations 目录，避免路径穿越。
	if got := AntigravityTitle(home, "../"+antigravitySID); got != "" {
		t.Fatalf("invalid id = %q", got)
	}
}

func TestAntigravitySharedMetaFastTouch(t *testing.T) {
	home := t.TempDir()
	sid1 := antigravitySID
	sid2 := "33333333-3333-4333-8333-333333333333"
	for _, sid := range []string{sid1, sid2} {
		p := AntigravityTranscriptPath(home, sid)
		writeFile(t, p, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-22T01:00:00Z","content":"<USER_REQUEST>hello `+sid+`</USER_REQUEST>"}`+"\n")
	}
	metaPath := filepath.Join(AntigravityBase(home), "cache", "conversation_metadata.json")
	writeFile(t, metaPath, `{"conversations":{
		"`+sid1+`":{"summary":{"ID":"`+sid1+`","Title":"Title One","WorkspaceURIs":["file:///work/one"],"UpdatedAt":"2026-11-22T01:00:00Z"}},
		"`+sid2+`":{"summary":{"ID":"`+sid2+`","Title":"Title Two","WorkspaceURIs":["file:///work/two"],"UpdatedAt":"2026-11-22T01:00:00Z"}}
	}}`)

	x := openIndex(t)
	update(t, x, home)

	// 只改 sid1 的标题，并推进共享 conversation_metadata.json 的 mtime；sid2 内容未变也应推进 meta_mtime。
	writeFile(t, metaPath, `{"conversations":{
		"`+sid1+`":{"summary":{"ID":"`+sid1+`","Title":"Title One Updated","WorkspaceURIs":["file:///work/one"],"UpdatedAt":"2026-11-22T02:00:00Z"}},
		"`+sid2+`":{"summary":{"ID":"`+sid2+`","Title":"Title Two","WorkspaceURIs":["file:///work/two"],"UpdatedAt":"2026-11-22T01:00:00Z"}}
	}}`)
	next := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(metaPath, next, next); err != nil {
		t.Fatal(err)
	}
	wantMtime := mtimeOf(metaPath)

	update(t, x, home)
	s1, err := x.Find(context.Background(), sid1)
	if err != nil || s1.Title != "Title One Updated" {
		t.Fatalf("sid1 = %+v %v", s1, err)
	}
	s2, err := x.Find(context.Background(), sid2)
	if err != nil || s2.Title != "Title Two" {
		t.Fatalf("sid2 = %+v %v", s2, err)
	}
	var gotMtime int64
	if err := x.db.QueryRow(`SELECT meta_mtime FROM sessions WHERE path=?`, AntigravityTranscriptPath(home, sid2)).Scan(&gotMtime); err != nil {
		t.Fatal(err)
	}
	if gotMtime != wantMtime {
		t.Fatalf("unchanged session meta_mtime = %d, want %d", gotMtime, wantMtime)
	}
}

func TestAntigravityAnnotationTitleOverridesMetadataCache(t *testing.T) {
	home := t.TempDir()
	sid := "44444444-4444-4444-8444-444444444444"
	writeFile(t, AntigravityTranscriptPath(home, sid), `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-22T01:00:00Z","content":"<USER_REQUEST>hello</USER_REQUEST>"}`+"\n")
	metaPath := filepath.Join(AntigravityBase(home), "cache", "conversation_metadata.json")
	writeFile(t, metaPath, `{"conversations":{"`+sid+`":{"summary":{"ID":"`+sid+`","Title":"Stale Cache Title","WorkspaceURIs":["file:///work/app"],"UpdatedAt":"2026-11-22T01:00:00Z"}}}}`)

	x := openIndex(t)
	update(t, x, home)
	s, err := x.Find(context.Background(), sid)
	if err != nil || s.Title != "Stale Cache Title" {
		t.Fatalf("initial = %+v %v", s, err)
	}

	// agy 改名写入 annotations/<UUID>.pbtxt 而 conversation_metadata.json 尚未刷新时，增量索引应立刻同步新标题。
	annPath := filepath.Join(AntigravityBase(home), "annotations", sid+".pbtxt")
	writeFile(t, annPath, "title: \"1215｜修复｜同步侧边历史\"\n")
	update(t, x, home)
	s, err = x.Find(context.Background(), sid)
	if err != nil || s.Title != "1215｜修复｜同步侧边历史" {
		t.Fatalf("after annotation rename = %+v %v", s, err)
	}
}

func TestSetSessionTitleUpdatesSearchAndSurvivesIncrementalIndex(t *testing.T) {
	home := t.TempDir()
	sid := "55555555-5555-4555-8555-555555555555"
	transcript := filepath.Join(home, ".claude", "projects", "-work-app", sid+".jsonl")
	writeFile(t, transcript, strings.Join([]string{
		`{"type":"user","sessionId":"` + sid + `","cwd":"/work/app","timestamp":"2026-12-15T01:00:00Z","message":{"role":"user","content":"原始提问"}}`,
		`{"type":"assistant","sessionId":"` + sid + `","timestamp":"2026-12-15T01:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"收到"}]}}`,
	}, "\n")+"\n")

	x := openIndex(t)
	update(t, x, home)

	ok, err := x.SetSessionTitle(context.Background(), "claude", sid, "1215｜修复｜侧边历史同步")
	if err != nil || !ok {
		t.Fatalf("SetSessionTitle = %v, %v", ok, err)
	}
	s, err := x.Find(context.Background(), sid)
	if err != nil || s.Title != "1215｜修复｜侧边历史同步" {
		t.Fatalf("after SetSessionTitle = %+v, %v", s, err)
	}
	if hits := search(t, x, "侧边历史同步", SearchOptions{}); len(hits) != 1 || hits[0].Title != "1215｜修复｜侧边历史同步" {
		t.Fatalf("search by renamed title = %+v", hits)
	}

	// 后续追加自动 ai-title 不能覆盖手动改名；只有显式 custom-title 才能覆盖。
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"ai-title","aiTitle":"自动生成的旧标题","sessionId":"` + sid + `"}` + "\n")
	f.Close()
	update(t, x, home)
	if s, err := x.Find(context.Background(), sid); err != nil || s.Title != "1215｜修复｜侧边历史同步" {
		t.Fatalf("ai-title clobbered manual title: %+v, %v", s, err)
	}

	f, err = os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"custom-title","customTitle":"原生再次改名","sessionId":"` + sid + `"}` + "\n")
	f.Close()
	update(t, x, home)
	if s, err := x.Find(context.Background(), sid); err != nil || s.Title != "原生再次改名" {
		t.Fatalf("explicit custom-title did not update: %+v, %v", s, err)
	}
}
