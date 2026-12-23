package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"posse/internal/rpc"
	"posse/internal/store"
)

func TestBuildDiscFeedItemsTurnsAndChatter(t *testing.T) {
	now := time.Now()
	keyAt := now
	d := &discDetail{
		key: "fp/d1",
		info: discSummary{
			Key: "fp/d1", Status: "active", BotID: "bot_1", Lark: true, LarkChatType: "group",
		},
		members: []discMember{{ID: "m1", Name: "Keke", BotID: "bot_1", Agent: "claude"}},
		msgs: []discMessage{
			{ID: "u1", Seq: 1, Kind: "user", Body: "检查布局问题", Target: "m1", Execution: "x1", CreatedAt: now},
			{ID: "r1", Seq: 2, Kind: "reply", AuthorMember: "m1", AuthorName: "Keke", AuthorAgent: "claude", Execution: "x1", Body: "已完成定位", KeyAt: &keyAt, CreatedAt: now},
			// 连续 2 条飞书群旁听同事消息应自动折为 1 个 chatter_group
			{ID: "c1", Seq: 3, Kind: "user", AuthorID: "lark:ou_a", AuthorName: "陈默", Body: "今天发版吗？", CreatedAt: now},
			{ID: "c2", Seq: 4, Kind: "user", AuthorID: "lark:ou_b", AuthorName: "林悦", Body: "下午五点", CreatedAt: now},
			// 第三方只读卡片独立归左
			{ID: "card1", Seq: 5, Kind: "user", AuthorID: "lark:cli_bot", AuthorName: "DeployBot", Card: &store.ExternalCard{Title: "告警", HeaderColor: "red", ReadOnly: true}, CreatedAt: now},
			// 活跃回合（无回复）应把执行投影到左侧 exec_left 行
			{ID: "u2", Seq: 6, Kind: "user", Body: "跑回归测试", Target: "m1", Execution: "x2", CreatedAt: now},
		},
		execs: map[string]discExec{
			"x1": {ID: "x1", Member: "m1", Message: "u1", State: "done", Reply: "r1"},
			"x2": {ID: "x2", Member: "m1", Message: "u2", State: "running"},
		},
		perms: []discPerm{{ID: "p1", ExecID: "x2", Tool: "Bash"}},
	}

	items, turns := buildDiscFeedItems(d, "", nil)
	if len(turns) != 2 {
		t.Fatalf("expected 2 turns, got %d: %+v", len(turns), turns)
	}
	if !turns[0].Starred || turns[0].Attention {
		t.Fatalf("turn 0 should be starred and not attention, got %+v", turns[0])
	}
	if !turns[1].Attention || !turns[1].Active {
		t.Fatalf("turn 1 with pending perm should be attention+active, got %+v", turns[1])
	}

	var kinds []string
	var turnHeaderIDs []string
	for _, it := range items {
		kinds = append(kinds, it.kind)
		if it.turnHeader != nil {
			turnHeaderIDs = append(turnHeaderIDs, it.turnHeader.Key)
		}
	}
	want := []string{"msg", "msg", "chatter_group", "msg", "msg", "exec_left"}
	if len(kinds) != len(want) {
		t.Fatalf("items kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("items[%d].kind = %q, want %q (all=%v)", i, kinds[i], want[i], kinds)
		}
	}
	if len(turnHeaderIDs) != 2 || turnHeaderIDs[0] != "u1" || turnHeaderIDs[1] != "u2" {
		t.Fatalf("turnHeaderIDs = %v, want [u1 u2]", turnHeaderIDs)
	}

	// 展开旁听分组后应追加 2 条原旁听消息
	expanded, _ := buildDiscFeedItems(d, "", map[string]bool{"chatter-c1": true})
	if len(expanded) != len(items)+2 {
		t.Fatalf("expanded chatter should add 2 rows: got %d vs %d", len(expanded), len(items))
	}

	// 筛选「待处理」仅保留回合 2（触发消息带 turnHeader + exec_left）
	attItems, _ := buildDiscFeedItems(d, "attention", nil)
	if len(attItems) != 2 || attItems[0].turnHeader == nil || attItems[0].turnHeader.Key != "u2" || attItems[1].kind != "exec_left" {
		t.Fatalf("attention filter unexpected items: %+v", attItems)
	}
}

func TestBotInspectorMemoryTabAndCard20RichRendering(t *testing.T) {
	a, tt, f := discTester(t, map[string]rpc.Handler{
		"bot.memory.get": func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"content": "- 严禁碰 ~/.posse"}, nil
		},
		"bot.soul.get": func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"content": "先读源码再下结论"}, nil
		},
		"bot.memory.set": func(_ context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(raw, &p)
			return map[string]any{"content": p.Content}, nil
		},
		"lark.chat.sync.set": func(_ context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				SyncGroupChatter bool `json:"syncGroupChatter"`
			}
			_ = json.Unmarshal(raw, &p)
			return map[string]any{"syncGroupChatter": p.SyncGroupChatter}, nil
		},
	})
	now := time.Now()
	bot := store.Bot{ID: "bot_dev", Name: "研发搭档", Agent: "claude", Permission: store.BotPermAsk}
	a.roles.loaded = true
	a.roles.list = []store.Bot{bot}
	chatKey := "fp/bot_lark_grp"
	info := discSummary{
		Key: chatKey, Title: "研发架构群", Status: "active", BotID: bot.ID,
		Lark: true, LarkChatType: "group", LarkChatName: "研发架构群", CreatedAt: now,
	}
	cardMsg := discMessage{
		ID: "m_ext", Seq: 1, Kind: "user", AuthorName: "DeployBot", AuthorID: "lark:cli_bot", CreatedAt: now,
		Card: &store.ExternalCard{
			Platform: "lark", Source: "DeployBot", Title: "生产构建告警 #421", HeaderColor: "red",
			HeaderTags:      []string{"P1 告警"},
			Tables:          []store.CardTable{{Columns: []string{"节点", "错误率"}, Rows: [][]string{{"sh-edge-01", "4.82%"}}}},
			Panels:          []store.CardPanel{{Title: "错误堆栈", Body: "handshake timeout"}},
			DisabledActions: []string{"一键回滚"},
			ReadOnly:        true,
		},
	}
	a.disc.list = []discSummary{info}
	a.disc.sel = chatKey
	a.disc.panel = true
	a.disc.d = &discDetail{
		key: chatKey, info: info,
		members: []discMember{{ID: "mb_dev", Discussion: chatKey, Name: "研发搭档", Agent: "claude", BotID: bot.ID}},
		msgs:    []discMessage{cardMsg},
		execs:   map[string]discExec{},
		md:      map[string][]mdBlock{},
		follow:  true,
	}
	a.disc.details = map[string]*discDetail{chatKey: a.disc.d}
	a.openDiscTab(chatKey)
	a.markDirty()
	tt.Resize(1360, 860)
	settle(tt)

	// 1. 验证右侧 4-Tab 存在并可切入「记忆」Tab 加载 MEMORY.md / SOUL.md
	if !tt.HasText("记忆") || !tt.HasText("回合") || !tt.HasText("飞书") {
		t.Fatalf("missing 4-tab inspector buttons; texts=%v", tt.Texts())
	}
	if err := tt.Click("记忆"); err != nil {
		t.Fatalf("click memory tab: %v", err)
	}
	settle(tt)
	if !tt.HasText("长期记忆") || !tt.HasText("角色原则") {
		t.Fatalf("missing memory/soul sections; texts=%v", tt.Texts())
	}

	// 快速追加记忆触发 bot.memory.set
	a.appendDiscBotMemory("bot_dev", "新增规则：检查虚拟列表")
	if p := waitCall(t, tt, f, "bot.memory.set"); p["id"] != "bot_dev" {
		t.Fatalf("unexpected bot.memory.set params: %+v", p)
	}

	// 2. 切到「飞书」Tab 并切换群旁听开关
	if err := tt.Click("飞书"); err != nil {
		t.Fatalf("click feishu tab: %v", err)
	}
	settle(tt)
	if !tt.HasText("入站旁听普通群消息") {
		t.Fatalf("missing syncGroupChatter checkbox; texts=%v", tt.Texts())
	}
	a.setDiscLarkSyncChatter(a.disc.d.key, true)
	if p := waitCall(t, tt, f, "lark.chat.sync.set"); p["syncGroupChatter"] != true {
		t.Fatalf("unexpected lark.chat.sync.set params: %+v", p)
	}

	// 3. 验证卡片 2.0 结构化表格、折叠面板与只读按钮提示渲染
	a.disc.panel = false
	a.markDirty()
	settle(tt)
	if !tt.HasText("P1 告警") || !tt.HasText("sh-edge-01") || !tt.HasText("错误堆栈") || !tt.HasText("一键回滚（需在飞书操作）") {
		t.Fatalf("missing Card 2.0 rich components; texts=%v", tt.Texts())
	}
	if err := tt.Click("错误堆栈"); err != nil {
		t.Fatalf("expand collapsible panel: %v", err)
	}
	settle(tt)
	if !tt.HasText("handshake timeout") {
		t.Fatalf("expected collapsible panel body visible after click; texts=%v", tt.Texts())
	}
}

func TestParseFeishuDisplayBody(t *testing.T) {
	raw := "[Feishu chat_id=oc_47de2ee chat_type=group parent_id=om_1 message_id=om_2]\n\n" +
		"[Quoted message om_1 · Keke · 2026-12-23 18:02]\n" +
		"<card title=\"防 24GB Mac 死机：4 层落地计划\" subtitle=\"从规则约束到代码治本\">\n" +
		"**1. 规则层**\n- item\n</card>\n\n" +
		"只更新 posse/AGENTS.md 先排查4"
	got := parseFeishuDisplayBody(raw)
	if !got.FromFeishu {
		t.Fatal("expected FromFeishu=true")
	}
	if got.Quote == nil || got.Quote.Author != "Keke" || got.Quote.Title != "防 24GB Mac 死机：4 层落地计划" || got.Quote.Text != "从规则约束到代码治本" {
		t.Fatalf("unexpected quote: %+v", got.Quote)
	}
	if got.Body != "只更新 posse/AGENTS.md 先排查4" {
		t.Fatalf("unexpected body: %q", got.Body)
	}
	if preview := firstLineText(raw); preview != "只更新 posse/AGENTS.md 先排查4" {
		t.Fatalf("unexpected firstLineText: %q", preview)
	}

	rawFile := "[Feishu chat_id=oc_1 chat_type=p2p message_id=om_3]\n\n<file key=\"f1\" name=\"demo.zip\"/>"
	gotFile := parseFeishuDisplayBody(rawFile)
	if !gotFile.FromFeishu || gotFile.Body != "📎 demo.zip" {
		t.Fatalf("unexpected file display: %+v", gotFile)
	}

	// 多段带空行与 <card> 的 [Recent group messages] + <forwarded_messages> 引用应全部精准剥离，仅剩真实发言
	rawRecent := "[Feishu chat_id=oc_47de2ee chat_type=group parent_id=om_fwd message_id=om_cur]\n\n" +
		"[Recent group messages (2)]\n" +
		"- [2026-12-23 13:55] 助手: <card title=\"卡1\">\n第一段\n\n第二段\n</card>\n" +
		"- [2026-12-23 16:54] 邓博: @Keke /new\n\n" +
		"[Quoted message om_fwd · 邓博 · 2026-12-23 16:52]\n" +
		"<forwarded_messages>\n[2026-01-21T15:26:07+08:00] 李杰:\n    博哥帮看看这个接口哪里还有在用不\n</forwarded_messages>\n\n" +
		"看下还有哪些版本在使用"
	gotRecent := parseFeishuDisplayBody(rawRecent)
	if !gotRecent.FromFeishu || gotRecent.Body != "看下还有哪些版本在使用" {
		t.Fatalf("recent+forwarded not stripped cleanly: %+v", gotRecent)
	}
	if gotRecent.Quote == nil || gotRecent.Quote.Author != "邓博" || gotRecent.Quote.MsgID != "om_fwd" || gotRecent.Quote.Text != "博哥帮看看这个接口哪里还有在用不" {
		t.Fatalf("unexpected forwarded quote: %+v", gotRecent.Quote)
	}

	// [Auto-triage] + [Recent group messages] 末尾为 <card> 同样应精准剥离
	rawAuto := "[Feishu chat_id=oc_1 chat_type=group message_id=om_a]\n\n" +
		"[Auto-triage] This group message did not directly @mention you.\n\n" +
		"[Recent group messages (1)]\n" +
		"- [2026-12-10 13:41] Keke: <card title=\"执行中\">\n**running**\n\n细节\n</card>\n\n" +
		"它可能真会做"
	gotAuto := parseFeishuDisplayBody(rawAuto)
	if gotAuto.Body != "它可能真会做" {
		t.Fatalf("auto-triage + recent card not stripped cleanly: %+v", gotAuto)
	}
}
