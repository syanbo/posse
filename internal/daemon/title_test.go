package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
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

func TestConcurrentSessionAndTerminalRename(t *testing.T) {
	d, w := newTestDaemon(t)
	home := t.TempDir()
	t.Setenv("GROK_HOME", home)
	meta := filepath.Join(home, "agent-host", "sessions", "g_conc", "meta.json")
	os.MkdirAll(filepath.Dir(meta), 0o755)
	os.WriteFile(meta, []byte(`{"id":"g_conc"}`), 0o644)
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "grok", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, SessionID: "g_conc"})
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

func TestSessionTitleSyncsHistoryImmediately(t *testing.T) {
	d, w := newTestDaemon(t)
	roots := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: roots}

	// 1. 已入库的 Claude 会话：posse-rename 后无需等下一条消息或 15 秒刷新周期，history.list(staleOk) 与 history.search 应立即可见且 HistoryGen 推进。
	sid1 := "11111111-1111-4111-8111-111111111111"
	p1 := filepath.Join(roots, ".claude", "projects", "-work-proj", sid1+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p1, []byte(
		`{"type":"user","sessionId":"`+sid1+`","cwd":"`+w.Path+`","timestamp":"2026-12-15T01:00:00Z","message":{"role":"user","content":"旧问题"}}`+"\n"+
			`{"type":"assistant","sessionId":"`+sid1+`","timestamp":"2026-12-15T01:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"旧回答"}]}}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	d.refreshHistory(context.Background(), true, 5*time.Second)
	genBefore := d.historyGeneration()

	s1, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	d.setAgent(s1, term.AgentState{Status: agent.StatusIdle, SessionID: sid1})

	res1 := call(t, d.sessionTitle, map[string]any{"terminal": s1.ID, "title": "fix｜侧边历史立即同步"}).(sessionTitleResult)
	if d.historyGeneration() <= genBefore {
		t.Fatalf("HistoryGen did not advance after sessionTitle: before=%d after=%d", genBefore, d.historyGeneration())
	}
	list := call(t, d.historyList, map[string]any{"cwd": w.Path, "staleOk": true}).(historyListResult)
	if len(list.Sessions) != 1 || list.Sessions[0].Title != res1.Title {
		t.Fatalf("historyList(staleOk) after rename = %+v, want title %q", list.Sessions, res1.Title)
	}
	searchRes := call(t, d.historySearch, map[string]any{"query": "侧边历史立即同步", "staleOk": true}).(historySearchResult)
	if len(searchRes.Hits) != 1 || searchRes.Hits[0].Title != res1.Title {
		t.Fatalf("historySearch after rename = %+v, want title %q", searchRes.Hits, res1.Title)
	}

	// 2. 尚未入库的新会话：posse-rename 立刻触发后台增量索引，并在入库后补写新标题（不等待 15 秒）。
	sid2 := "22222222-2222-4222-8222-222222222222"
	p2 := filepath.Join(roots, ".claude", "projects", "-work-proj", sid2+".jsonl")
	if err := os.WriteFile(p2, []byte(
		`{"type":"user","sessionId":"`+sid2+`","cwd":"`+w.Path+`","timestamp":"2026-12-15T01:10:00Z","message":{"role":"user","content":"新会话首句"}}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	d.setAgent(s2, term.AgentState{Status: agent.StatusIdle, SessionID: sid2})
	genBefore2 := d.historyGeneration()
	res2 := call(t, d.sessionTitle, map[string]any{"terminal": s2.ID, "title": "feat｜新会话立刻入库"}).(sessionTitleResult)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if d.historyGeneration() > genBefore2 {
			got := call(t, d.historyList, map[string]any{"cwd": w.Path, "staleOk": true}).(historyListResult)
			for _, item := range got.Sessions {
				if item.ID == sid2 && item.Title == res2.Title {
					return
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	got := call(t, d.historyList, map[string]any{"cwd": w.Path, "staleOk": true}).(historyListResult)
	t.Fatalf("brand-new renamed session did not sync to history: sessions=%+v want=%q", got.Sessions, res2.Title)
}
