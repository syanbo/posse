package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/term"
)

// Claude：起名后先记成待交，下一次 UserPromptSubmit 的 hook 回应里带上标题，只交一次；换了会话标题就不再算它的
func TestSessionTitleClaude(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, SessionID: "c1"})
	r := call(t, d.sessionTitle, map[string]any{"terminal": s.ID, "title": "fix｜登录按钮。", "sessionIds": map[string]string{"codex": "outer"}}).(sessionTitleResult)
	// 类型词跟着系统语言（CI 的 runner 是英文）
	want := "｜修复｜登录按钮"
	if errtext.SystemLang() == errtext.EN {
		want = "｜fix｜登录按钮"
	}
	if !strings.HasSuffix(r.Title, want) || r.Agent != "claude" {
		t.Fatalf("result %+v", r)
	}
	if st := d.terminalInfo(s).AgentState; st == nil || st.Title != r.Title || !st.TitlePending {
		t.Fatalf("state %+v", st)
	}
	submit := func(sid string) string {
		payload, _ := json.Marshal(map[string]string{"session_id": sid, "hook_event_name": "UserPromptSubmit"})
		res := call(t, d.hookEvent, map[string]any{"terminalId": s.ID, "agent": "claude", "event": "UserPromptSubmit", "payload": json.RawMessage(payload)})
		b, _ := json.Marshal(res)
		var out struct{ SessionTitle string }
		json.Unmarshal(b, &out)
		return out.SessionTitle
	}
	if got := submit("c1"); got != r.Title {
		t.Fatalf("hook gave %q", got)
	}
	if got := submit("c1"); got != "" {
		t.Fatalf("title handed over twice: %q", got)
	}
	if st := d.terminalInfo(s).AgentState; st.Title != r.Title || st.TitlePending {
		t.Fatalf("after hand-over %+v", st)
	}
	// /clear 之类换了会话
	submit("c2")
	if st := d.terminalInfo(s).AgentState; st.Title != "" {
		t.Fatalf("title kept on a new session: %+v", st)
	}
	// 格式不对报错，不改状态
	raw, _ := json.Marshal(map[string]any{"terminal": s.ID, "title": "随便写写"})
	if _, err := d.sessionTitle(context.Background(), raw); err == nil || !strings.Contains(err.Error(), "bad title format") {
		t.Fatalf("bad format: %v", err)
	}
}

func TestSessionTitleCodexReplacesCustomName(t *testing.T) {
	d, w := newTestDaemon(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	db, err := sql.Open("sqlite", filepath.Join(home, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE threads (id TEXT PRIMARY KEY, title TEXT NOT NULL, history_mode TEXT NOT NULL, name TEXT)`,
		`INSERT INTO threads VALUES ('c1', 'first message', 'paginated', 'old title')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "codex", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, SessionID: "previous"})
	call(t, d.terminalRename, map[string]any{"terminal": s.ID, "name": "old custom name"})
	// 写入会话失败时，保留原来的标签名。
	raw, _ := json.Marshal(map[string]any{"terminal": s.ID, "title": "fix｜rename", "sessionIds": map[string]string{"codex": "missing"}})
	if _, err := d.sessionTitle(context.Background(), raw); err == nil {
		t.Fatal("missing Codex session should fail")
	}
	if s.userName() != "old custom name" {
		t.Fatal("failed rename cleared the custom name")
	}
	for range 2 {
		r := call(t, d.sessionTitle, map[string]any{"terminal": s.ID, "title": "fix｜rename", "sessionIds": map[string]string{"codex": "c1"}}).(sessionTitleResult)
		d.setAgent(s, term.AgentState{Status: agent.StatusIdle, SessionID: "c1", Event: "Stop"})
		info := d.terminalInfo(s)
		if info.Name != "" || info.AgentState.Title != r.Title {
			t.Fatalf("after rename and Stop: %+v, state %+v", info, info.AgentState)
		}
		rec, err := d.store.TerminalResume(s.ID)
		if err != nil || rec.Title != "" {
			t.Fatalf("persisted name = %q, err %v", rec.Title, err)
		}
		var name string
		if err := db.QueryRow(`SELECT name FROM threads WHERE id = 'c1'`).Scan(&name); err != nil || name != r.Title {
			t.Fatalf("Codex title = %q, err %v", name, err)
		}
	}
	// 用户之后仍可单独设置标签名。
	call(t, d.terminalRename, map[string]any{"terminal": s.ID, "name": "later custom name"})
	if s.userName() != "later custom name" {
		t.Fatal("later custom name was ignored")
	}
}

func TestSessionTitleAntigravity(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "antigravity", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, SessionID: "previous"})
	call(t, d.terminalRename, map[string]any{"terminal": s.ID, "name": "old custom name"})
	const sid = "ce5e30fa-8b92-42ae-8769-e19e80bdc9da"
	var acceptPath = "/product.v1.ConversationService/UpdateConversation"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Connect-Protocol-Version") != "1" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong Antigravity request")
			http.Error(w, "", http.StatusBadRequest)
			return
		}
		if r.URL.Path != acceptPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Antigravity-CSRF-Token") != "test-token" {
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		var p struct {
			ConversationID string
			Annotations    map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.ConversationID != sid || len(p.Annotations) != 1 {
			t.Errorf("wrong Antigravity target or annotations: %+v, %v", p, err)
			http.Error(w, "", http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": p.ConversationID, "annotations": p.Annotations})
	}))
	defer server.Close()
	params := map[string]any{
		"terminal": s.ID, "title": "fix｜原生标题",
		"sessionIds":         map[string]string{"antigravity": sid},
		"antigravityAddress": server.Listener.Addr().String(),
		"antigravityToken":   "invalid-token",
	}
	// 原生接口失败时仍更新 Posse 标签，并在说明里提示失败原因和手动 /rename。
	r := call(t, d.sessionTitle, params).(sessionTitleResult)
	if !strings.Contains(r.Applies, "HTTP 401") || !strings.Contains(r.Applies, "/rename") ||
		s.userName() != "" || s.Agent().SessionID != sid || s.Agent().Title != r.Title {
		t.Fatalf("native failure fallback: result %+v, terminal %+v, label %q", r, s.Agent(), s.userName())
	}
	// 新路径成功。
	call(t, d.terminalRename, map[string]any{"terminal": s.ID, "name": "old custom name"})
	params["antigravityToken"] = "test-token"
	r = call(t, d.sessionTitle, params).(sessionTitleResult)
	if r.Applies != "updated in Posse and Antigravity" || s.userName() != "" ||
		s.Agent().SessionID != sid || s.Agent().Title != r.Title {
		t.Fatalf("result %+v, terminal %+v", r, s.Agent())
	}
	// 旧版 agy 路径 404 回退成功。
	acceptPath = "/jetski.product.v1.ConversationService/UpdateConversation"
	r = call(t, d.sessionTitle, params).(sessionTitleResult)
	if r.Applies != "updated in Posse and Antigravity" {
		t.Fatalf("legacy fallback result %+v", r)
	}
	delete(params, "antigravityAddress")
	r = call(t, d.sessionTitle, params).(sessionTitleResult)
	if !strings.Contains(r.Applies, "/rename") {
		t.Fatalf("missing native rename instruction: %+v", r)
	}
}

func TestSessionTitleZCodeOnlyChangesBoundSession(t *testing.T) {
	d, w := newTestDaemon(t)
	path := filepath.Join(t.TempDir(), "native title.sqlite")
	t.Setenv("ZCODE_SESSION_DB_PATH", path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const sid = "sess_29b8ce03-b68a-4c32-b17d-0cf68ec2174f"
	const other = "sess_68fe62ef-809f-4e83-a05a-1c2b3e4bf5d3"
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;
		CREATE TABLE session (id TEXT PRIMARY KEY, title TEXT, title_source TEXT, time_title_updated INTEGER, time_updated INTEGER);
		INSERT INTO session VALUES (?, 'Story', 'generated', NULL, 123), (?, 'Other', 'generated', NULL, 123)`, sid, other); err != nil {
		t.Fatal(err)
	}
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "zcode", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, SessionID: sid})
	call(t, d.terminalRename, map[string]any{"terminal": s.ID, "name": "old label"})
	params := map[string]any{"terminal": s.ID, "title": "feat｜ZCode title", "sessionIds": map[string]string{"zcode": other}}
	raw, _ := json.Marshal(params)
	if _, err := d.sessionTitle(t.Context(), raw); err == nil || !strings.Contains(err.Error(), "session changed") {
		t.Fatalf("wrong session accepted: %v", err)
	}
	params["sessionIds"] = nil
	r := call(t, d.sessionTitle, params).(sessionTitleResult)
	if r.Title == "" || r.Agent != "zcode" || s.Agent().Title != r.Title || s.userName() != "" {
		t.Fatalf("rename result %+v, terminal %+v, label %q", r, s.Agent(), s.userName())
	}
	var title, source string
	var changed, activity int64
	err = db.QueryRow(`SELECT title, title_source, time_title_updated, time_updated FROM session WHERE id = ?`, sid).Scan(&title, &source, &changed, &activity)
	if err != nil || title != r.Title || source != "custom" || changed <= 0 || activity != 123 {
		t.Fatalf("stored title %q (%s), changed=%d, activity=%d: %v", title, source, changed, activity, err)
	}
	if err := db.QueryRow(`SELECT title FROM session WHERE id = ?`, other).Scan(&title); err != nil || title != "Other" {
		t.Fatalf("another title changed to %q: %v", title, err)
	}
}

func TestSessionTitleCursorPreservedAcrossStaleToolHooks(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "cursor", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	sendHook := func(event, sid, transcript string) {
		t.Helper()
		payload := map[string]string{"session_id": sid}
		if transcript != "" {
			payload["transcript_path"] = transcript
		}
		b, _ := json.Marshal(payload)
		res := call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "cursor", "event": event, "payload": json.RawMessage(b),
		}).(hookEventResult)
		if stored := s.Agent(); !reflect.DeepEqual(res.AgentState, stored) {
			t.Fatalf("%s reply = %+v, stored = %+v", event, res.AgentState, stored)
		}
	}
	// 初始还没有会话 ID 时，工具 hook 照常补填会话归属。
	sendHook("postToolUse", "cur-init", "/tmp/cur-init.jsonl")
	if st := s.Agent(); st.SessionID != "cur-init" || st.TranscriptPath != "/tmp/cur-init.jsonl" {
		t.Fatalf("initial backfill: %+v", st)
	}
	// 同一 cursor-agent 进程内切到新会话 cur-new（首轮 beforeSubmitPrompt 可能尚未落盘 transcript）。
	sendHook("beforeSubmitPrompt", "cur-new", "")
	if st := s.Agent(); st.SessionID != "cur-new" || st.TranscriptPath != "" {
		t.Fatalf("after beforeSubmitPrompt switch: %+v", st)
	}
	// 工具执行完上报进程启动时的旧 session_id（cur-init），不得把会话归属翻回旧会话。
	sendHook("postToolUse", "cur-init", "/tmp/cur-init.jsonl")
	if st := s.Agent(); st.SessionID != "cur-new" || st.TranscriptPath != "" {
		t.Fatalf("stale postToolUse overwrote session: %+v", st)
	}
	// 随后执行 posse session title 绑定到 cur-new；紧接着的旧工具 hook 与本轮 stop 都应保留标题。
	r := call(t, d.sessionTitle, map[string]any{"terminal": s.ID, "title": "调研｜派活对照 Swarm 优化"}).(sessionTitleResult)
	sendHook("postToolUse", "cur-init", "/tmp/cur-init.jsonl")
	sendHook("postToolUseFailure", "cur-init", "/tmp/cur-init.jsonl")
	sendHook("stop", "cur-new", "/tmp/cur-new.jsonl")
	if st := s.Agent(); st.SessionID != "cur-new" || st.Title != r.Title || st.TranscriptPath != "/tmp/cur-new.jsonl" {
		t.Fatalf("after rename and stop: %+v, want title %q", st, r.Title)
	}
	if rec, err := d.store.TerminalResume(s.ID); err != nil || rec.SessionID != "cur-new" || rec.SessionTitle != r.Title {
		t.Fatalf("persisted resume = %+v, err=%v", rec, err)
	}
	// 下一轮继续执行工具也不冲掉标题与 transcriptPath。
	sendHook("beforeSubmitPrompt", "cur-new", "/tmp/cur-new.jsonl")
	sendHook("postToolUse", "cur-init", "/tmp/cur-init.jsonl")
	sendHook("stop", "cur-new", "/tmp/cur-new.jsonl")
	if st := s.Agent(); st.SessionID != "cur-new" || st.Title != r.Title || st.TranscriptPath != "/tmp/cur-new.jsonl" {
		t.Fatalf("next turn lost title or transcript: %+v", st)
	}
	// 真正切到第三个会话时，beforeSubmitPrompt 仍正常切换并清掉旧标题与旧 transcript。
	sendHook("beforeSubmitPrompt", "cur-third", "")
	if st := s.Agent(); st.SessionID != "cur-third" || st.Title != "" || st.TranscriptPath != "" {
		t.Fatalf("real session switch kept old metadata: %+v", st)
	}
	_, gen := s.agentIdentity()
	s.markHooked("claude", "next-agent")
	for _, status := range []string{agent.StatusWorking, agent.StatusExited} {
		old := term.AgentState{SessionID: "cur-init", Status: status}
		if reply := d.setAgentFor(s, old, gen); !reflect.DeepEqual(reply, s.Agent()) || reply.SessionID != "next-agent" {
			t.Fatalf("rejected generation reported %+v", reply)
		}
	}
}

func TestConcurrentSessionAndTerminalRename(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "cursor", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	rename, _ := json.Marshal(map[string]any{"terminal": s.ID, "name": "custom name"})
	title, _ := json.Marshal(map[string]any{"terminal": s.ID, "title": "fix｜rename"})
	for range 30 {
		start := make(chan struct{})
		done := make(chan error, 2)
		go func() {
			<-start
			_, err := d.terminalRename(context.Background(), rename)
			done <- err
		}()
		go func() {
			<-start
			_, err := d.sessionTitle(context.Background(), title)
			done <- err
		}()
		close(start)
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		rec, err := d.store.TerminalResume(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.userName(); got != rec.Title {
			t.Fatalf("memory name %q != persisted name %q", got, rec.Title)
		}
	}
}

// grok 写 summary.json；普通 shell 没有会话可起名
func TestSessionTitleGrokAndShell(t *testing.T) {
	d, w := newTestDaemon(t)
	home := t.TempDir()
	t.Setenv("GROK_HOME", home)
	summary := filepath.Join(home, "sessions", "grp", "g1", "summary.json")
	os.MkdirAll(filepath.Dir(summary), 0o755)
	os.WriteFile(summary, []byte(`{"generated_title":"auto"}`), 0o644)
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "grok", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle})
	r := call(t, d.sessionTitle, map[string]any{"terminal": s.ID, "title": "调研｜grok 标题", "sessionIds": map[string]string{"grok": "g1"}}).(sessionTitleResult)
	if b, _ := os.ReadFile(summary); !strings.Contains(string(b), r.Title) {
		t.Fatalf("summary %s", b)
	}
	if st := d.terminalInfo(s).AgentState; st == nil || st.Title != r.Title || st.TitlePending || st.SessionID != "g1" {
		t.Fatalf("state %+v", st)
	}
	sh, err := d.startTerminal(w, []string{"/bin/cat"}, "", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"terminal": sh.ID, "title": "调研｜x"})
	if _, err := d.sessionTitle(context.Background(), raw); err == nil {
		t.Fatal("named a plain shell")
	}
}

func TestRenameDatabaseWaitKeepsSessionResponsive(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "cursor", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(d.cfg.Home, "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE terminals SET title = title WHERE id = ?", s.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- d.setTerminalName(s, "new custom name") }()
	// 外部写事务占住 SQLite，确认改名已经进入串行区，不能靠调度碰巧绕过阻塞。
	deadline := time.Now().Add(time.Second)
	for {
		if !s.nameMu.TryLock() {
			break
		}
		s.nameMu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("rename did not start")
		}
		time.Sleep(time.Millisecond)
	}
	if !s.mu.TryLock() {
		t.Fatal("database wait blocked session state and PTY callbacks")
	}
	s.mu.Unlock()
	select {
	case err := <-done:
		t.Fatalf("rename passed the database writer: %v", err)
	default:
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rename did not finish after database unlock")
	}
	rec, err := d.store.TerminalResume(s.ID)
	if err != nil || rec.Title != "new custom name" || s.userName() != rec.Title {
		t.Fatalf("name after unlock: %+v, %v", rec, err)
	}
}
