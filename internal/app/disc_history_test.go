package app

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/locales"
)

// TestDiscHistoryChatsTabAndBotMenuEntry 验证形态 2 右侧栏「历史 → 对话记录」及侧栏「··· → 已归档会话」入口：
// 1) 默认仅展示当前机器人的已归档对话，不混入其他机器人；
// 2) 搜索框按标题/摘要过滤，漏斗支持切到「全部机器人」；
// 3) 点击行只读打开该归档会话，点击「恢复」触发 discussion.archive(archived=false)；
// 4) 侧栏机器人「··· → 已归档会话」直达右侧历史面板的已归档对话列表。
func TestDiscHistoryChatsTabAndBotMenuEntry(t *testing.T) {
	a := previewApp(t)
	var mu sync.Mutex
	var restoredKey string
	var restoredArchived *bool
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"discussion.archive": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Discussion string `json:"discussion"`
				Archived   bool   `json:"archived"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			restoredKey = p.Discussion
			v := p.Archived
			restoredArchived = &v
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		},
	})
	a.c = c
	a.loaded = true

	now := time.Now()
	archAt1 := now.Add(-2 * time.Hour)
	archAt2 := now.Add(-5 * time.Hour)
	keke := store.Bot{ID: "b_keke", Name: "Keke", Agent: "claude", DefaultWorkspaceID: a.workspaces[0].ID}
	coffee := store.Bot{ID: "b_coffee", Name: "咖啡", Agent: "antigravity", DefaultWorkspaceID: a.workspaces[0].ID}
	a.roles.list = []store.Bot{keke, coffee}
	a.roles.loaded = true
	a.disc.self = "host1"

	kekeActive := discSummary{
		Key: "host1/keke_main", Host: "host1", Title: "Keke", BotID: keke.ID,
		ProjectID: a.projects[0].ID, ProjectName: a.projects[0].Name, WorkspaceID: a.workspaces[0].ID,
		Status: "active", CreatedAt: now.Add(-24 * time.Hour),
	}
	kekeArch1 := discSummary{
		Key: "host1/keke_arch_1", Host: "host1", Title: "排查支付回调超时", BotID: keke.ID,
		ProjectID: a.projects[0].ID, ProjectName: a.projects[0].Name, WorkspaceID: a.workspaces[0].ID,
		Status: "archived", CreatedAt: now.Add(-10 * time.Hour), ArchivedAt: &archAt1,
		Last: &discMessage{Kind: "reply", AuthorName: "Keke", Body: "根因是 Redis 锁过期时间偏短", CreatedAt: archAt1},
	}
	coffeeArch := discSummary{
		Key: "host1/coffee_arch", Host: "host1", Title: "咖啡群排查记录", BotID: coffee.ID,
		ProjectID: a.projects[0].ID, ProjectName: a.projects[0].Name, WorkspaceID: a.workspaces[0].ID,
		Status: "archived", CreatedAt: now.Add(-12 * time.Hour), ArchivedAt: &archAt2,
		Last: &discMessage{Kind: "reply", AuthorName: "咖啡", Body: "已完成线上排查", CreatedAt: archAt2},
	}
	a.disc.list = []discSummary{kekeActive, kekeArch1, coffeeArch}
	a.disc.details = map[string]*discDetail{
		kekeActive.Key: {key: kekeActive.Key, info: kekeActive, md: map[string][]mdBlock{}},
		kekeArch1.Key:  {key: kekeArch1.Key, info: kekeArch1, md: map[string][]mdBlock{}},
	}
	a.disc.d = a.disc.details[kekeActive.Key]
	a.disc.sel = kekeActive.Key
	a.disc.panel = false
	a.disc.rightTab = discRightInfo

	// 1. 即使当前停在工作区终端页（a.selected = w.ID），点侧栏「已归档会话」也必须切入该机器人会话并展开右侧「历史 → 对话记录」
	a.selected = a.workspaces[0].ID
	a.openBotArchivedHistory(keke)
	if a.activeDiscKey() != kekeActive.Key || !a.disc.panel || a.disc.rightTab != discRightHistory || a.disc.hist.tab != discHistTabChats {
		t.Fatalf("openBotArchivedHistory state = active:%q panel:%v rightTab:%q histTab:%q", a.activeDiscKey(), a.disc.panel, a.disc.rightTab, a.disc.hist.tab)
	}

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(320), style.Height(640)).Children(func() {
				a.discHistoryPanel(a.disc.d, &a.workspaces[0])
			})
		})
	}, 360, 680)
	settle(tt)

	// 默认仅展示 Keke 的已归档对话，不展示咖啡的归档对话
	if !tt.HasText("排查支付回调超时") {
		t.Fatalf("expected Keke archived chat visible, texts=%v", tt.Texts())
	}
	if tt.HasText("咖啡群排查记录") {
		t.Fatalf("should not show another bot's archived chat under default bot scope, texts=%v", tt.Texts())
	}

	// 2. 切到「全部机器人」后应同时展示咖啡的已归档对话
	click(t, tt, locales.In("zh-Hans").DiscHistoryFilterTip())
	click(t, tt, locales.In("zh-Hans").DiscHistoryScopeAllBots())
	settle(tt)
	if !tt.HasText("咖啡群排查记录") {
		t.Fatalf("expected all-bots scope to include 咖啡 archived chat, texts=%v", tt.Texts())
	}

	// 3. 点击行尾「恢复」应触发 discussion.archive(archived=false)
	a.disc.hist.chatScope = discHistScopeBot
	a.markDiscDirty()
	settle(tt)
	click(t, tt, locales.In("zh-Hans").CommonRestore())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		gotKey, gotArch := restoredKey, restoredArchived
		mu.Unlock()
		if gotKey == kekeArch1.Key && gotArch != nil && !*gotArch {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if restoredKey != kekeArch1.Key || restoredArchived == nil || *restoredArchived {
		t.Fatalf("restore RPC = key:%q archived:%v, want %q false", restoredKey, restoredArchived, kekeArch1.Key)
	}
	mu.Unlock()

	// 4. 点击归档行应打开该归档会话详情，并记住来源活跃会话支持不恢复直接返回
	click(t, tt, "排查支付回调超时")
	settle(tt)
	if a.activeDiscKey() != kekeArch1.Key {
		t.Fatalf("clicking archived chat row opened %q, want %q", a.activeDiscKey(), kekeArch1.Key)
	}
	if got := a.archivedReturnTarget(a.disc.d); got != kekeActive.Key {
		t.Fatalf("archivedReturnTarget = %q, want %q", got, kekeActive.Key)
	}

	// 验证已归档页顶栏「←」与底栏「返回对话」可不恢复归档直接跳回原活跃会话
	ttArch := newTester(func() {
		a.reactive(func() {
			a.groupChatPage(kekeArch1.Key)
		})
	}, 960, 640)
	settle(ttArch)
	click(t, ttArch, locales.In("zh-Hans").DiscBackToChat())
	settle(ttArch)
	if a.activeDiscKey() != kekeActive.Key {
		t.Fatalf("clicking 返回对话 jumped to %q, want %q", a.activeDiscKey(), kekeActive.Key)
	}
}

// TestDiscHistorySessionsTabBotScope 验证右侧栏「历史 → 底层会话」默认按当前机器人 botId 请求 history.list，
// 并支持通过漏斗切到「全部机器人」(botOnly=true) 与「当前项目全部」(cwd)。
func TestDiscHistorySessionsTabBotScope(t *testing.T) {
	a := previewApp(t)
	var mu sync.Mutex
	var calls []map[string]any
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.list": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			calls = append(calls, p)
			mu.Unlock()
			return map[string]any{
				"sessions": []history.Session{{
					ID:        "sess-bot-1",
					Agent:     "claude",
					Title:     "咖啡专属底层会话",
					UpdatedAt: time.Now(),
				}},
			}, nil
		},
		"history.search": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			calls = append(calls, p)
			mu.Unlock()
			return map[string]any{
				"hits": []history.Hit{{
					Session: history.Session{
						ID:        "sess-bot-1",
						Agent:     "claude",
						Title:     "咖啡专属底层会话",
						UpdatedAt: time.Now(),
					},
				}},
			}, nil
		},
	})
	a.c = c
	a.loaded = true

	coffee := store.Bot{ID: "b_coffee", Name: "咖啡", Agent: "claude", DefaultWorkspaceID: a.workspaces[0].ID}
	a.roles.list = []store.Bot{coffee}
	a.roles.loaded = true
	a.disc.d = &discDetail{
		key: "host1/coffee_main",
		info: discSummary{
			Key: "host1/coffee_main", Title: "咖啡", BotID: coffee.ID,
			ProjectID: a.projects[0].ID, ProjectName: a.projects[0].Name, WorkspaceID: a.workspaces[0].ID,
			Status: "active",
		},
		md: map[string][]mdBlock{},
	}
	a.disc.rightTab = discRightHistory
	a.disc.hist.tab = discHistTabSessions

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(320), style.Height(640)).Children(func() {
				a.discHistoryPanel(a.disc.d, &a.workspaces[0])
			})
		})
	}, 360, 680)
	settle(tt)

	waitCall := func(desc string, pred func(map[string]any) bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			tt.Frame()
			mu.Lock()
			for _, p := range calls {
				if pred(p) {
					mu.Unlock()
					return
				}
			}
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("timed out waiting for %s; calls=%+v", desc, calls)
	}

	// 1. 默认仅当前机器人：传 botId 且不传 cwd
	waitCall("botId=b_coffee without cwd", func(p map[string]any) bool {
		return p["botId"] == "b_coffee" && p["cwd"] == nil
	})
	if !tt.HasText("咖啡专属底层会话") {
		t.Fatalf("expected bot session card rendered, texts=%v", tt.Texts())
	}

	// 2. 切到「全部机器人」：传 botOnly=true
	click(t, tt, locales.In("zh-Hans").DiscHistoryScopeBot())
	click(t, tt, locales.In("zh-Hans").DiscHistoryScopeAllBots())
	settle(tt)
	waitCall("botOnly=true", func(p map[string]any) bool {
		v, _ := p["botOnly"].(bool)
		return v && p["botId"] == nil
	})

	// 3. 切到「当前项目全部」：传 cwd 且不传 botId/botOnly，同时保留搜索词与筛选状态
	a.recent.query = "keep-query"
	a.recent.ensureQuerySig().Set("keep-query")
	click(t, tt, locales.In("zh-Hans").DiscHistoryScopeAllBots())
	click(t, tt, locales.In("zh-Hans").DiscHistoryScopeProject())
	settle(tt)
	waitCall("project cwd without bot filter", func(p map[string]any) bool {
		cwd, _ := p["cwd"].(string)
		return cwd != "" && p["botId"] == nil && p["botOnly"] == nil
	})
	if a.recent.query != "keep-query" {
		t.Fatalf("switching scope lost search query: got %q, want keep-query", a.recent.query)
	}

	// 4. 在机器人会话页（w != nil）点击底层会话卡片，应挂载为当前讨论顶部的历史子标签并同步 activeHistoryKey
	a.disc.details = map[string]*discDetail{a.disc.d.key: a.disc.d}
	a.openDiscTab(a.disc.d.key)
	waitCall("history.search with keep-query", func(p map[string]any) bool {
		return p["query"] == "keep-query"
	})
	deadline := time.Now().Add(2 * time.Second)
	var cardRect ui.Rect
	var found bool
	for time.Now().Before(deadline) {
		a.runPending()
		tt.Frame()
		if cardRect, found = tt.Find("咖啡专属底层会话"); found && cardRect.W > 0 && cardRect.H > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !found {
		t.Fatalf("session card not rendered after search, texts=%v", tt.Texts())
	}
	tt.ClickAt(cardRect.Center())
	settle(tt)
	st := a.disc.tabStates[a.disc.d.key]
	sub, ok := a.activeDiscSubTab(st)
	if !ok || sub.wsID != a.workspaces[0].ID {
		t.Fatalf("clicking session card did not attach history sub-tab to active discussion: st=%+v", st)
	}
	if got := a.activeHistoryKey(&a.workspaces[0]); got == "" {
		t.Fatal("activeHistoryKey returned empty for active history sub-tab in discussion")
	}
}
