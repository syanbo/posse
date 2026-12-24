package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/history"
	"posse/internal/store"
)

// TestHistoryListAndSearchFilterByBot 验证 history.list / history.search 支持按 botId 与 botOnly 精准筛选，
// 覆盖已归档讨论成员的 native_session_id 与 terminals.bot_id，且不混入同项目手动会话。
func TestHistoryListAndSearchFilterByBot(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	ctx := context.Background()

	roots := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: roots}
	t.Cleanup(d.closeHistory)

	writeClaude := func(sid, userText, replyText string) string {
		t.Helper()
		p := filepath.Join(roots, ".claude", "projects", "-works", sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"type":"user","cwd":"` + w.Path + `","sessionId":"` + sid + `","timestamp":"2026-12-20T10:00:00Z","message":{"role":"user","content":"` + userText + `"}}` + "\n" +
			`{"type":"assistant","sessionId":"` + sid + `","timestamp":"2026-12-20T10:00:02Z","message":{"role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"` + replyText + `"}]}}` + "\n"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	sidBot1 := "11111111-1111-4111-8111-111111111111"
	sidBot2 := "22222222-2222-4222-8222-222222222222"
	sidManual := "33333333-3333-4333-8333-333333333333"
	pathBot1 := writeClaude(sidBot1, "sharedkeyword from bot1 archived chat", "bot1 reply")
	writeClaude(sidBot2, "sharedkeyword from bot2 terminal", "bot2 reply")
	writeClaude(sidManual, "sharedkeyword from manual user terminal", "manual reply")

	bot1, err := d.store.SaveBot(store.Bot{Name: "咖啡", Agent: "claude", DefaultWorkspaceID: w.ID, Permission: store.BotPermAsk})
	if err != nil {
		t.Fatal(err)
	}
	bot2, err := d.store.SaveBot(store.Bot{Name: "Keke", Agent: "claude", DefaultWorkspaceID: w.ID, Permission: store.BotPermAsk})
	if err != nil {
		t.Fatal(err)
	}
	botEmpty, err := d.store.SaveBot(store.Bot{Name: "空机器人", Agent: "claude", DefaultWorkspaceID: w.ID, Permission: store.BotPermAsk})
	if err != nil {
		t.Fatal(err)
	}

	// Bot 1: 通过已归档讨论成员的 native_session_id 关联
	disc1, m1, _, err := d.openOrCreateBotChat(ctx, bot1, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.UpdateMemberNativeSession(m1.ID, "claude", sidBot1, pathBot1, w.Path); err != nil {
		t.Fatal(err)
	}
	if err := d.store.SetArchived(disc1.Key, true, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Bot 2: 通过 terminals.bot_id + session_id 关联
	if err := d.store.AddTerminal(store.Terminal{
		ID:          "t_bot2",
		WorkspaceID: w.ID,
		Title:       "Keke 终端",
		Agent:       "claude",
		BotID:       bot2.ID,
		SessionID:   sidBot2,
		Cwd:         w.Path,
		State:       "exited",
		CreatedAt:   time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	callList := func(params map[string]any) []history.Session {
		t.Helper()
		raw, _ := json.Marshal(params)
		res, err := d.historyList(ctx, raw)
		if err != nil {
			t.Fatalf("historyList(%v): %v", params, err)
		}
		return res.(historyListResult).Sessions
	}
	callSearch := func(params map[string]any) []history.Hit {
		t.Helper()
		raw, _ := json.Marshal(params)
		res, err := d.historySearch(ctx, raw)
		if err != nil {
			t.Fatalf("historySearch(%v): %v", params, err)
		}
		return res.(historySearchResult).Hits
	}

	// 1. 全量不筛：3 条全出
	if got := callList(map[string]any{"limit": 50}); len(got) != 3 {
		t.Fatalf("unfiltered list = %d, want 3", len(got))
	}

	// 2. 按 bot1 筛选：只返回已归档讨论里的 bot1 会话
	gotBot1 := callList(map[string]any{"botId": bot1.ID, "limit": 50})
	if len(gotBot1) != 1 || gotBot1[0].ID != sidBot1 {
		t.Fatalf("bot1 list = %+v, want only %s", gotBot1, sidBot1)
	}

	// 3. 按 botOnly 筛选：返回 bot1 + bot2，排除手动会话
	gotAllBots := callList(map[string]any{"botOnly": true, "limit": 50})
	if len(gotAllBots) != 2 {
		t.Fatalf("botOnly list = %d (%+v), want 2", len(gotAllBots), gotAllBots)
	}
	for _, s := range gotAllBots {
		if s.ID == sidManual {
			t.Fatalf("botOnly list unexpectedly included manual session %s", sidManual)
		}
	}

	// 4. 按空机器人筛选：必须返回空（绝不回退全量）
	if got := callList(map[string]any{"botId": botEmpty.ID, "limit": 50}); len(got) != 0 {
		t.Fatalf("empty bot list = %+v, want empty", got)
	}

	// 5. 全文搜索 + botId：三者都含 sharedkeyword，仅命中 bot1
	hitsBot1 := callSearch(map[string]any{"query": "sharedkeyword", "botId": bot1.ID, "limit": 50})
	if len(hitsBot1) != 1 || hitsBot1[0].ID != sidBot1 {
		t.Fatalf("bot1 search hits = %+v, want only %s", hitsBot1, sidBot1)
	}

	// 6. 重启清理已退出终端（PruneTerminals）后，bot2 的历史引用仍应从 bot_session_refs 持久保留
	if err := d.store.PruneTerminals(); err != nil {
		t.Fatalf("PruneTerminals: %v", err)
	}
	gotBot2AfterPrune := callList(map[string]any{"botId": bot2.ID, "limit": 50})
	if len(gotBot2AfterPrune) != 1 || gotBot2AfterPrune[0].ID != sidBot2 {
		t.Fatalf("bot2 list after PruneTerminals = %+v, want %s", gotBot2AfterPrune, sidBot2)
	}

	// 7. 子代理会话（parent 指向 bot1 会话）应在按 bot1 搜索时一并命中
	subPath := filepath.Join(roots, ".claude", "projects", "-works", sidBot1, "subagents", "agent-sub1.jsonl")
	if err := os.MkdirAll(filepath.Dir(subPath), 0o755); err != nil {
		t.Fatal(err)
	}
	subBody := `{"type":"user","isSidechain":true,"agentId":"sub1","cwd":"` + w.Path + `","sessionId":"` + sidBot1 + `","timestamp":"2026-12-20T10:05:00Z","message":{"role":"user","content":"subagentuniquemarker for bot1"}}` + "\n" +
		`{"type":"assistant","isSidechain":true,"agentId":"sub1","sessionId":"` + sidBot1 + `","timestamp":"2026-12-20T10:05:02Z","message":{"role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"subagent answer"}]}}` + "\n"
	if err := os.WriteFile(subPath, []byte(subBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.historyIndexNow(ctx, nil); err != nil {
		t.Fatalf("historyIndexNow: %v", err)
	}
	subHits := callSearch(map[string]any{"query": "subagentuniquemarker", "botId": bot1.ID, "limit": 50})
	if len(subHits) != 1 {
		t.Fatalf("expected subagent search hit under bot1, got %+v", subHits)
	}
}
