package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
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

func TestBuildDiscFeedItemsLiveWaitingWithoutPerm(t *testing.T) {
	now := time.Now()
	d := &discDetail{
		key:  "fp/grok1",
		info: discSummary{Key: "fp/grok1", Status: "active", BotID: "bot_grok", LiveWaiting: 1},
		members: []discMember{
			{ID: "m1", Name: "Grok助手", BotID: "bot_grok", Agent: "grok", Worker: "w_grok"},
		},
		msgs: []discMessage{
			{ID: "u1", Seq: 1, Kind: "user", Body: "检查一下配置", Target: "m1", Execution: "x1", CreatedAt: now},
		},
		execs: map[string]discExec{
			"x1": {ID: "x1", Member: "m1", Message: "u1", Worker: "w_grok", Agent: "grok", State: "running", Terminal: true},
		},
		live: map[string]string{"w_grok": "waiting"},
		progress: map[string]discProgress{
			"x1": {Waiting: true, WaitingMessage: "是否允许执行该操作？"},
		},
	}

	if got := discWaitingCount(d.info); got != 1 {
		t.Fatalf("discWaitingCount = %d, want 1", got)
	}
	if !d.isExecLiveWaiting(d.execs["x1"]) || !d.hasLiveWaiting() {
		t.Fatal("expected isExecLiveWaiting and hasLiveWaiting to be true")
	}

	_, turns := buildDiscFeedItems(d, "", nil)
	if len(turns) != 1 || !turns[0].Attention || turns[0].StatusKind != "wait" {
		t.Fatalf("expected live-waiting turn to be attention+wait, got %+v", turns)
	}
	attItems, _ := buildDiscFeedItems(d, "attention", nil)
	if len(attItems) != 2 || attItems[1].kind != "exec_left" {
		t.Fatalf("attention filter should include live-waiting turn, got %+v", attItems)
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
	if !tt.HasText("长期记忆") || !tt.HasText("原则与规范") {
		t.Fatalf("missing memory/soul sections; texts=%v", tt.Texts())
	}

	// 快速追加记忆应直接走服务端 mode=append，不再先读后整篇覆盖
	a.appendDiscBotMemory("bot_dev", "新增规则：检查虚拟列表")
	if p := waitCall(t, tt, f, "bot.memory.set"); p["id"] != "bot_dev" || p["mode"] != "append" || p["content"] != "新增规则：检查虚拟列表" {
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

	// sender= 元信息解析：支持含空格的人名，过滤裸 open_id
	rawSender := "[Feishu chat_id=oc_1 chat_type=group message_id=om_s sender=Alex Chen]\n\n帮我看下白屏"
	gotSender := parseFeishuDisplayBody(rawSender)
	if !gotSender.FromFeishu || gotSender.Sender != "Alex Chen" || gotSender.Body != "帮我看下白屏" {
		t.Fatalf("unexpected sender parse: %+v", gotSender)
	}
	rawID := "[Feishu chat_id=oc_1 chat_type=group message_id=om_id sender=ou_1234567890ab]\n\n测试"
	if gotID := parseFeishuDisplayBody(rawID); gotID.Sender != "" {
		t.Fatalf("raw open_id should not parse as display sender: %+v", gotID)
	}
	rawEmptySender := "[Feishu chat_id=oc_1 sender= message_id=om_empty]\n\n空发信人"
	if gotEmpty := parseFeishuDisplayBody(rawEmptySender); gotEmpty.Sender != "" || gotEmpty.Body != "空发信人" {
		t.Fatalf("empty sender= must not swallow next key=value: %+v", gotEmpty)
	}
	rawTabField := "[Feishu chat_id=oc_1 sender=Alex\tparent_id=om_x]\n\n制表符分隔"
	if gotTab := parseFeishuDisplayBody(rawTabField); gotTab.Sender != "Alex" {
		t.Fatalf("tab-delimited key=value after sender= not truncated: %+v", gotTab)
	}
}

func TestDiscOwnMessageShowsFeishuSenderName(t *testing.T) {
	a, tt, _ := discTester(t, nil)
	now := time.Now()
	a.disc.self = "host_self"
	chatKey := "fp/lark_sender"
	info := discSummary{
		Key: chatKey, Title: "报障排查群", Status: "active",
		Lark: true, LarkChatType: "group", LarkChatName: "报障排查群", CreatedAt: now,
	}
	a.disc.list = []discSummary{info}
	a.disc.sel = chatKey
	a.disc.d = &discDetail{
		key:  chatKey,
		info: info,
		members: []discMember{
			{ID: "mb_1", Discussion: chatKey, Name: "猎荒者·马克", Agent: "claude"},
		},
		msgs: []discMessage{
			{
				ID: "m_colleague", Seq: 1, Kind: "user",
				AuthorID: "lark:ou_colleague", AuthorName: "张三",
				Target: "mb_1", TargetName: "猎荒者·马克",
				Body:      "[Feishu chat_id=oc_1 chat_type=group message_id=om_1 sender=张三]\n\n有台 iOS 报白屏",
				CreatedAt: now,
			},
			{
				ID: "m_owner_lark", Seq: 2, Kind: "user",
				AuthorID: "host_self", AuthorName: "邓博",
				Target: "mb_1", TargetName: "猎荒者·马克",
				Body:      "[Feishu chat_id=oc_1 chat_type=group message_id=om_2 sender=邓博]\n\n帮我看下目录结构",
				CreatedAt: now.Add(time.Minute),
			},
			{
				ID: "m_legacy_meta", Seq: 3, Kind: "user",
				AuthorID: "host_self", AuthorName: "",
				Target: "mb_1", TargetName: "猎荒者·马克",
				Body:      "[Feishu chat_id=oc_1 chat_type=group message_id=om_3 sender=李四]\n\n历史消息兜底",
				CreatedAt: now.Add(2 * time.Minute),
			},
		},
		execs:  map[string]discExec{},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	a.disc.details = map[string]*discDetail{chatKey: a.disc.d}
	a.openDiscTab(chatKey)
	a.markDirty()
	tt.Resize(1200, 800)
	settle(tt)

	// 方案 A：外部同事左对齐柔蓝气泡顶行展示姓名，自己（房主）右对齐中性气泡省略头像与姓名头行，且全程去掉冗余「飞书群」标签。
	for _, want := range []string{"张三", "李四", "帮我看下目录结构"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q rendered in Feishu group discussion; texts=%v", want, tt.Texts())
		}
	}
	for _, omitted := range []string{"邓博", "飞书群", "@猎荒者·马克"} {
		if tt.HasText(omitted) {
			t.Fatalf("expected %q omitted in single-member Scheme A Feishu group; texts=%v", omitted, tt.Texts())
		}
	}

	// 新增第 2 名成员后，多成员讨论需恢复展示 @目标成员 标签
	a.disc.d.members = append(a.disc.d.members, discMember{
		ID: "mb_2", Discussion: chatKey, Name: "架构审校", Agent: "codex",
	})
	a.disc.d.rev++
	a.disc.uiRev++
	a.markDiscDirty()
	settle(tt)
	if !tt.HasText("@猎荒者·马克") {
		t.Fatalf("expected @target badge shown once discussion has multiple active members; texts=%v", tt.Texts())
	}
}

func TestDiscMentionHighlightMatching(t *testing.T) {
	h := &discMentionHighlight{
		knownNames: []string{"☕ 咖啡", "Alex Chen", "邓博", "谢建", "Alex"},
		selfNames:  []string{"邓博"},
	}

	got := findDiscMentions("@邓博 像某种导航的\n请@谢建 和 @☕ 咖啡 看下，联系 test@acme.com 或 @google/genai，@所有人", h)
	type wantSpan struct {
		text string
		self bool
	}
	src := "@邓博 像某种导航的\n请@谢建 和 @☕ 咖啡 看下，联系 test@acme.com 或 @google/genai，@所有人"
	wants := []wantSpan{
		{"@邓博", true},
		{"@谢建", false},
		{"@☕ 咖啡", false},
		{"@所有人", true},
	}
	if len(got) != len(wants) {
		t.Fatalf("mentions count = %d, want %d: %+v", len(got), len(wants), got)
	}
	for i, w := range wants {
		tok := src[got[i].start:got[i].end]
		if tok != w.text || got[i].self != w.self {
			t.Fatalf("mention[%d] = (%q, self=%v), want (%q, self=%v)", i, tok, got[i].self, w.text, w.self)
		}
	}

	// 长名优先且不截断英文与非汉字 Unicode 单词；无空格长中文从句不被未知回退吞并；全角 ＠ 同样生效
	h.knownNames = append(h.knownNames, "André")
	src2 := "@Alex Chen 和 @Alexander 和 @Andréa 以及 ＠邓博 和 @王五确认一下进度 和 @@跳过 @123 @example.com"
	got2 := findDiscMentions(src2, h)
	wants2 := []wantSpan{
		{"@Alex Chen", false},
		{"@Alexander", false},
		{"@Andréa", false},
		{"＠邓博", true},
	}
	if len(got2) != len(wants2) {
		t.Fatalf("src2 mentions = %d, want %d: %+v", len(got2), len(wants2), got2)
	}
	for i, w := range wants2 {
		tok := src2[got2[i].start:got2[i].end]
		if tok != w.text || got2[i].self != w.self {
			t.Fatalf("src2 mention[%d] = (%q, self=%v), want (%q, self=%v)", i, tok, got2[i].self, w.text, w.self)
		}
	}

	// Markdown 回复 strict 模式：跳过未知英文注解与长中文词组，但高亮中文短姓名、已知参与人与 @all
	strictH := *h
	strictH.strict = true
	src3 := "@Override 和 @MainActor 和 @匹配前缀时需要转义 不标，@邓博 @Alex @李四 @all 标出"
	got3 := findDiscMentions(src3, &strictH)
	wants3 := []wantSpan{
		{"@邓博", true},
		{"@Alex", false},
		{"@李四", false},
		{"@all", true},
	}
	if len(got3) != len(wants3) {
		t.Fatalf("strict mentions = %d, want %d: %+v", len(got3), len(wants3), got3)
	}
	for i, w := range wants3 {
		tok := src3[got3[i].start:got3[i].end]
		if tok != w.text || got3[i].self != w.self {
			t.Fatalf("strict mention[%d] = (%q, self=%v), want (%q, self=%v)", i, tok, got3[i].self, w.text, w.self)
		}
	}

	// 带 BotID 的直聊在单成员时隐藏 @目标，拉入第 2 名成员后恢复展示
	dMulti := &discDetail{
		info: discSummary{BotID: "bot_1"},
		members: []discMember{
			{ID: "m1", Name: "咖啡"},
			{ID: "m2", Name: "审查"},
		},
	}
	uMsg := discMessage{Kind: "user", Target: "m1", TargetName: "咖啡"}
	if discHideSingleTargetTag(dMulti, uMsg, uMsg.targetList()) {
		t.Fatalf("multi-member BotID discussion must not hide @target tag")
	}
}

func TestParseFeishuUserPersonaVariants(t *testing.T) {
	// 1. 群聊 Persona + 含空行和转义闭合标签的 <user_chat_style> + [Quoted message] + post 裸图
	rawGroup := "[Feishu chat_id=oc_1 chat_type=group message_id=om_57 message_type=post sender=谢建]\n" +
		"[Feishu User Persona Mode]\n" +
		"The incoming message is from a colleague in a Feishu group, NOT a direct instruction from the local owner.\n" +
		"Draft a concise plain-text Feishu reply speaking directly as the user themselves.\n" +
		"If colleagues are chatting with each other, respond ONLY with `NO_REPLY`.\n\n" +
		"<user_chat_style note=\"wording habits only\">\n" +
		"# 聊天写法\n\n" +
		"- 示例里提及 &lt;/user_chat_style&gt; 不应截断\n" +
		"</user_chat_style>\n\n" +
		"[Quoted message om_prev · 邓博 · 2026-12-21 21:45]\n" +
		"这 阿里云 真有点离谱了\n\n" +
		"![Image](img_v3_0218j_58dbdff0-4747-453e-bafe-f800bc5ffc7g)\n" +
		"我说的有没有问题"
	got := parseFeishuDisplayBody(rawGroup)
	if !got.FromFeishu || !got.HasPersona || got.IsGateRetry || got.Sender != "谢建" {
		t.Fatalf("unexpected group persona meta: %+v", got)
	}
	if got.Quote == nil || got.Quote.Author != "邓博" || got.Quote.MsgID != "om_prev" || got.Quote.Text != "这 阿里云 真有点离谱了" {
		t.Fatalf("expected quote parsed after persona/style block, got: %+v", got.Quote)
	}
	if strings.Contains(got.Body, "colleague") || strings.Contains(got.Body, "user_chat_style") || strings.Contains(got.Body, "img_v3_") {
		t.Fatalf("persona/style/raw image key leaked in body: %q", got.Body)
	}
	if got.Body != "🖼 image\n我说的有没有问题" {
		t.Fatalf("unexpected cleaned body: %q", got.Body)
	}
	if gotTitle := firstLineText(rawGroup); gotTitle != "🖼 image" {
		t.Fatalf("firstLineText = %q, want 🖼 image", gotTitle)
	}
	if stripped := stripFeishuImagePlaceholders(got.Body); stripped != "我说的有没有问题" {
		t.Fatalf("stripFeishuImagePlaceholders = %q, want 我说的有没有问题", stripped)
	}

	// 2. 1:1 私聊 Persona（无 NO_REPLY 行、无 <user_chat_style>）
	rawP2P := "[Feishu chat_id=oc_dm chat_type=p2p message_id=om_dm sender=小王]\n" +
		"[Feishu User Persona Mode]\n" +
		"The incoming message is a 1:1 direct message from a colleague on Feishu.\n" +
		"Draft a concise plain-text Feishu reply speaking directly as the user themselves.\n\n" +
		"今天能发版吗"
	gotP2P := parseFeishuDisplayBody(rawP2P)
	if !gotP2P.FromFeishu || !gotP2P.HasPersona || gotP2P.Body != "今天能发版吗" {
		t.Fatalf("unexpected p2p persona parse: %+v", gotP2P)
	}

	// 3. 纯附件空正文：FromFeishu=true 且 Body=""，不应回退整段原始信封
	rawEmpty := "[Feishu chat_id=oc_1 chat_type=group message_id=om_img sender=谢建]\n" +
		"[Feishu User Persona Mode]\n" +
		"The incoming message is from a colleague in a Feishu group.\n" +
		"Draft a concise plain-text Feishu reply speaking directly as the user themselves."
	gotEmpty := parseFeishuDisplayBody(rawEmpty)
	if !gotEmpty.FromFeishu || !gotEmpty.HasPersona || gotEmpty.Body != "" {
		t.Fatalf("empty persona body must stay empty, got: %+v", gotEmpty)
	}
	if firstLineText(rawEmpty) != "" {
		t.Fatalf("firstLineText on empty persona body must not fall back to raw prompt: %q", firstLineText(rawEmpty))
	}

	// 4. 历史门禁重写假回合
	rawRetry := "[Feishu User Persona Mode]\n" +
		"The incoming message is from a colleague in a Feishu group.\n" +
		"Draft a concise plain-text Feishu reply speaking directly as the user themselves.\n\n" +
		"[stop-slop gate retry 1/2] Your previous Feishu reply was blocked."
	gotRetry := parseFeishuDisplayBody(rawRetry)
	if !gotRetry.FromFeishu || !gotRetry.HasPersona || !gotRetry.IsGateRetry {
		t.Fatalf("expected IsGateRetry=true, got: %+v", gotRetry)
	}

	// 5. 主人显式 @自己 唤醒分身：剥离 Persona 头并标记 IsOwnerPersona=true，保留主人气泡样式
	rawOwnerSelf := "[Feishu chat_id=oc_1 chat_type=group message_id=om_self sender=邓博]\n" +
		"[Feishu User Persona Mode]\n" +
		"The incoming message is a direct instruction from the local owner explicitly @mentioning their own persona in Feishu. Follow the owner's instruction directly.\n" +
		"Draft a concise plain-text Feishu reply speaking directly as the user themselves (no Markdown headings, no multi-bullet walls, no robotic openers or sign-offs). Do NOT include any bot prefix — Posse adds the configured prefix automatically on outbound delivery.\n\n" +
		"@邓博 你想一个"
	gotOwnerSelf := parseFeishuDisplayBody(rawOwnerSelf)
	if !gotOwnerSelf.FromFeishu || !gotOwnerSelf.HasPersona || !gotOwnerSelf.IsOwnerPersona || gotOwnerSelf.Body != "@邓博 你想一个" {
		t.Fatalf("unexpected owner self-mention persona parse: %+v", gotOwnerSelf)
	}
}

func TestBuildDiscFeedItemsSilentTurnsGateRetryAndInterleavedQuote(t *testing.T) {
	now := time.Now()
	d := &discDetail{
		key: "fp/coffee",
		msgs: []discMessage{
			{ID: "u1", Seq: 1, Kind: "user", AuthorID: "lark:ou_a", AuthorName: "谢建", Body: "[Feishu chat_id=oc_1 sender=谢建]\n\n[Sticker]", Execution: "x1", CreatedAt: now},
			{ID: "r1", Seq: 2, Kind: "reply", AuthorName: "咖啡", Body: "NO_REPLY", Execution: "x1", CreatedAt: now.Add(time.Second)},
			{ID: "u2", Seq: 3, Kind: "user", AuthorID: "lark:ou_b", AuthorName: "吕笑海", Body: "[Feishu chat_id=oc_1 sender=吕笑海]\n\n嗯", Execution: "x2", CreatedAt: now.Add(2 * time.Second)},
			{ID: "r2", Seq: 4, Kind: "reply", AuthorName: "咖啡", Body: "`NO_REPLY`", Execution: "x2", CreatedAt: now.Add(3 * time.Second)},
			// 星标 NO_REPLY 绝不折叠
			{ID: "u3", Seq: 5, Kind: "user", AuthorID: "lark:ou_a", AuthorName: "谢建", Body: "[Feishu chat_id=oc_1 sender=谢建]\n\n重要备注", Execution: "x3", KeyAt: &now, CreatedAt: now.Add(4 * time.Second)},
			{ID: "r3", Seq: 6, Kind: "reply", AuthorName: "咖啡", Body: "NO_REPLY", Execution: "x3", CreatedAt: now.Add(5 * time.Second)},
			// 交错 + 历史门禁重试假回合 + 最终回复
			{ID: "u4", Seq: 7, Kind: "user", AuthorID: "lark:ou_a", AuthorName: "谢建", Body: "[Feishu chat_id=oc_1 sender=谢建]\n\n需要发版本么", Execution: "x4", CreatedAt: now.Add(6 * time.Second)},
			{ID: "u5", Seq: 8, Kind: "user", AuthorID: "lark:ou_b", AuthorName: "吕笑海", Body: "[Feishu chat_id=oc_1 sender=吕笑海]\n\n插一句", Execution: "x5", CreatedAt: now.Add(7 * time.Second)},
			{ID: "r4", Seq: 9, Kind: "reply", AuthorName: "咖啡", Body: "PC 这边确实得发版", Execution: "x4", CreatedAt: now.Add(8 * time.Second)},
			{ID: "u_retry", Seq: 10, Kind: "user", AuthorID: "host_self", Body: "[Feishu User Persona Mode]\nThe incoming message is from a colleague.\n\n[stop-slop gate retry 1/2] rewrite", Execution: "x4_retry", CreatedAt: now.Add(9 * time.Second)},
			{ID: "r4_final", Seq: 11, Kind: "reply", AuthorName: "咖啡", Body: "PC 这边得发版", Execution: "x4_retry", CreatedAt: now.Add(10 * time.Second)},
			{ID: "r5", Seq: 12, Kind: "reply", AuthorName: "咖啡", Body: "好的明白", Execution: "x5", CreatedAt: now.Add(11 * time.Second)},
		},
		execs: map[string]discExec{
			"x1":       {ID: "x1", Message: "u1", State: "done", Reply: "r1"},
			"x2":       {ID: "x2", Message: "u2", State: "done", Reply: "r2"},
			"x3":       {ID: "x3", Message: "u3", State: "done", Reply: "r3"},
			"x4":       {ID: "x4", Message: "u4", State: "done", Reply: "r4"},
			"x4_retry": {ID: "x4_retry", Message: "u_retry", State: "done", Reply: "r4_final"},
			"x5":       {ID: "x5", Message: "u5", State: "done", Reply: "r5"},
		},
	}

	items, turns := buildDiscFeedItems(d, "", nil)
	// u_retry 不应计为独立回合，总共应为 5 个回合（u1..u5）
	if len(turns) != 5 {
		t.Fatalf("want 5 turns (gate retry merged into parent), got %d", len(turns))
	}
	if !turns[0].Silent || !turns[1].Silent {
		t.Fatalf("u1/u2 should be marked silent, got %+v %+v", turns[0], turns[1])
	}
	if turns[2].Silent {
		t.Fatalf("starred u3 must not be folded as silent")
	}

	// u1+u2 应折叠为一个 silent_group 胶囊，且列表中不应出现 r1/r2/u_retry/r4（r4 已收拢进 r4_final.supersededDrafts）
	var silentGroups int
	var r4FinalItem *discListItem
	var r5Item *discListItem
	for i := range items {
		it := &items[i]
		if it.kind == "silent_group" {
			silentGroups++
			if len(it.silentGroup.Turns) != 2 {
				t.Fatalf("silent_group turns = %d, want 2", len(it.silentGroup.Turns))
			}
		}
		if it.kind == "msg" {
			switch it.msg.ID {
			case "r1", "r2", "u_retry", "r4":
				t.Fatalf("hidden/superseded msg %s should not appear as standalone row", it.msg.ID)
			case "r4_final":
				r4FinalItem = it
			case "r5":
				r5Item = it
			}
		}
	}
	if silentGroups != 1 {
		t.Fatalf("expected 1 silent_group for u1+u2, got %d", silentGroups)
	}
	if r4FinalItem == nil || len(r4FinalItem.supersededDrafts) != 1 || r4FinalItem.supersededDrafts[0].ID != "r4" {
		t.Fatalf("expected r4 folded into r4_final.supersededDrafts, got %+v", r4FinalItem)
	}
	// r4_final 位于 u5 之后（视觉不相邻于 u4），应自动生成指向 u4 的合成引用条；r5 同样不相邻于 u5，应指向 u5
	if r4FinalItem.syntheticQuote == nil || r4FinalItem.syntheticQuote.TargetID != "u4" {
		t.Fatalf("expected syntheticQuote targeting u4 on interleaved r4_final, got %+v", r4FinalItem.syntheticQuote)
	}
	if r5Item == nil || r5Item.syntheticQuote == nil || r5Item.syntheticQuote.TargetID != "u5" {
		t.Fatalf("expected syntheticQuote targeting u5 on interleaved r5, got %+v", r5Item)
	}
}

func TestManagedSubtaskCardParsingTurnMergeAndQuoteCardCleanup(t *testing.T) {
	// 1. 顶层飞书 <card title="..."> 正文在引用与首行摘要中不得裸露 XML 标签
	rawCardMsg := "[Feishu chat_id=oc_1 chat_type=group message_id=om_1 message_type=interactive sender_type=bot sender=多维表格助手]\n\n" +
		`<card title="【捞月狗】 主播反馈 PC 端私聊记录不显示">` + "\n正文细节\n</card>"
	parsedCard := parseFeishuDisplayBody(rawCardMsg)
	if parsedCard.Sender != "多维表格助手" {
		t.Fatalf("sender = %q, want 多维表格助手", parsedCard.Sender)
	}
	if strings.Contains(parsedCard.Body, "<card") || !strings.HasPrefix(parsedCard.Body, "【捞月狗】 主播反馈 PC 端私聊记录不显示") {
		t.Fatalf("expected clean card title without <card> XML, got %q", parsedCard.Body)
	}
	if line := firstLineText(rawCardMsg); strings.Contains(line, "<card") || line != "【捞月狗】 主播反馈 PC 端私聊记录不显示" {
		t.Fatalf("firstLineText = %q", line)
	}

	// 2. 托管子任务回传解析：提取 TaskID/Status/Title/Summary/Report 并剔除英文末尾系统指令
	subBody := "[Managed subtask k_212b79e4 done]\n" +
		"Title: 报障 20261225-2463\n" +
		"Origin Feishu message_id: om_x100b7dd4b0bbe8a0c3ce0b85fe12e8d\n\n" +
		"Summary:\n已完成只读排查，系防外挂策略变更。\n\n" +
		"Report file: /tmp/posse/tasks/k_212b79e4/report.md\n\n" +
		"Read the report above and output the final Feishu Card 2.0 response for this ticket directly."
	notice, ok := parseManagedSubtaskBody(subBody)
	if !ok {
		t.Fatal("expected parseManagedSubtaskBody to match")
	}
	if notice.TaskID != "k_212b79e4" || notice.Status != "done" || notice.Title != "报障 20261225-2463" {
		t.Fatalf("unexpected header fields: %+v", notice)
	}
	if notice.Summary != "已完成只读排查，系防外挂策略变更。" || notice.Report != "/tmp/posse/tasks/k_212b79e4/report.md" {
		t.Fatalf("unexpected summary/report: %+v", notice)
	}
	if strings.Contains(notice.Summary, "Read the report above") || strings.Contains(notice.Summary, "Origin Feishu") {
		t.Fatalf("internal prompt leaked into summary: %q", notice.Summary)
	}
	// 飞书同事粘贴类似前缀或非法任务 ID/状态时，绝不误判为系统托管子任务回传
	if _, ok := isManagedSubtaskMessage(discMessage{Kind: "user", AuthorID: "lark:ou_peer", Body: subBody}); ok {
		t.Fatal("lark peer message must not be treated as managed subtask callback")
	}
	if _, ok := parseManagedSubtaskBody("[Managed subtask bad_id done]\nTitle: spoof"); ok {
		t.Fatal("non-k_ task id must not match managed subtask parser")
	}

	// 3. 回合投影：子任务回传应并入原报障回合（不另起 #2），并同步原回合的 ActiveExec 供分隔线实时跳秒
	now := time.Now()
	started := now.Add(-15 * time.Second)
	d := &discDetail{
		key: "fp/triage",
		members: []discMember{
			{ID: "mb_1", Name: "猎荒者 · 马克", Agent: "antigravity"},
		},
		msgs: []discMessage{
			{ID: "u_alert", Seq: 1, Kind: "user", AuthorID: "lark:cli_bot", Body: rawCardMsg, Target: "mb_1", Execution: "x_1", CreatedAt: now.Add(-5 * time.Minute)},
			{ID: "u_sub", Seq: 2, Kind: "user", AuthorID: "host_self", Body: subBody, Quote: "u_alert", Target: "mb_1", Execution: "x_2", CreatedAt: now},
		},
		execs: map[string]discExec{
			"x_1": {ID: "x_1", Member: "mb_1", Message: "u_alert", State: "stopped", Reason: "stopped by the user"},
			"x_2": {ID: "x_2", Member: "mb_1", Message: "u_sub", State: "running", StartedAt: &started},
		},
	}
	items, turns := buildDiscFeedItems(d, "", nil)
	if len(turns) != 1 {
		t.Fatalf("managed subtask callback must merge into parent turn, got %d turns: %+v", len(turns), turns)
	}
	if !turns[0].Active || turns[0].ActiveExec == nil || turns[0].ActiveExec.ID != "x_2" {
		t.Fatalf("parent turn should track active subtask exec x_2 for live divider timer, got %+v", turns[0])
	}
	if !isDiscAgentSide(d.msgs[1]) {
		t.Fatal("managed subtask callback must not be treated as human right-side message")
	}

	// 4. 界面渲染校验：展示中性系统回传卡片、干净引用与报告芯片，绝不裸露英文系统指令或原始 <card> 标签
	a, tt, _ := discTester(t, nil)
	info := discSummary{
		Key: d.key, Title: "猎荒者报障群", Status: "active", BotID: "bot_1",
		Lark: true, LarkChatType: "group", LarkChatName: "猎荒者报障群", CreatedAt: now,
	}
	d.info = info
	d.md = map[string][]mdBlock{}
	d.follow = true
	a.disc.list = []discSummary{info}
	a.disc.sel = d.key
	a.disc.d = d
	a.disc.details = map[string]*discDetail{d.key: d}
	a.openDiscTab(d.key)
	a.markDirty()
	tt.Resize(1360, 860)
	settle(tt)
	_ = items
	joined := strings.Join(tt.Texts(), "\n")
	if strings.Contains(joined, "[Managed subtask") || strings.Contains(joined, "Read the report above") || strings.Contains(joined, "<card") {
		t.Fatalf("raw internal prompt or <card> XML leaked into rendered UI:\n%s", joined)
	}
	if !strings.Contains(joined, "报障 20261225-2463") || !strings.Contains(joined, "k_212b79e4") || !strings.Contains(joined, "多维表格助手") || !strings.Contains(joined, "report.md") {
		t.Fatalf("expected clean subtask card content in UI, got:\n%s", joined)
	}
}

func TestAppendDiscBotMemoryUsesServerAppendAndPreservesHistory(t *testing.T) {
	var (
		mu       sync.Mutex
		getCalls atomic.Int32
		stored   = "- 历史规则一：严禁碰 ~/.posse\n- 历史规则二：保留完整审计日志"
	)
	// 模拟服务端带锁去重 append；若客户端仍传整篇覆写（mode != "append"）立即失败。
	serverAppend := func(note string) string {
		mu.Lock()
		defer mu.Unlock()
		line := strings.TrimSpace(note)
		if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "* ") && !strings.HasPrefix(line, "#") {
			line = "- " + line
		}
		for _, existing := range strings.Split(stored, "\n") {
			if strings.TrimSpace(existing) == line {
				return stored
			}
		}
		if stored == "" {
			stored = line
		} else {
			stored += "\n" + line
		}
		return stored
	}

	a, tt, _ := discTester(t, map[string]rpc.Handler{
		"bot.memory.get": func(context.Context, json.RawMessage) (any, error) {
			getCalls.Add(1)
			return nil, rpc.Errorf(rpc.CodeInternal, "simulated memory read failure")
		},
		"bot.memory.set": func(_ context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				ID      string `json:"id"`
				Mode    string `json:"mode"`
				Content string `json:"content"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if p.ID != "bot_dev" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "unexpected bot id %q", p.ID)
			}
			if p.Mode != "append" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "expected mode=append, got %q", p.Mode)
			}
			return map[string]any{"id": p.ID, "content": serverAppend(p.Content)}, nil
		},
	})

	waitSavingDone := func() discBotMemCache {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			st := a.disc.memCache["bot_dev"]
			if !st.saving && (st.loaded || st.err != "") {
				return st
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("appendDiscBotMemory did not settle: %+v", a.disc.memCache["bot_dev"])
		return discBotMemCache{}
	}

	// 1. 即使 bot.memory.get 不可用，追加也不应调用 get 或清空历史记忆，且须保留原有条目。
	a.appendDiscBotMemory("bot_dev", "新增规则：先备份再迁移")
	st := waitSavingDone()
	if st.err != "" {
		t.Fatalf("unexpected append error: %s", st.err)
	}
	if got := getCalls.Load(); got != 0 {
		t.Fatalf("appendDiscBotMemory must not call bot.memory.get, got %d call(s)", got)
	}
	want1 := "- 历史规则一：严禁碰 ~/.posse\n- 历史规则二：保留完整审计日志\n- 新增规则：先备份再迁移"
	if st.memory != want1 {
		t.Fatalf("memory after first append =\n%s\nwant:\n%s", st.memory, want1)
	}

	// 2. 并发另一写入方写入新条目后，客户端再次追加（含重复条目）时原有与并发条目均逐字保留并正常去重。
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		serverAppend("并发条目 A：飞书群审批不走自动放行")
	}()
	go func() {
		defer wg.Done()
		serverAppend("新增规则：先备份再迁移") // 重复条目，应幂等去重
	}()
	wg.Wait()

	// 再次通过客户端追加同一条已存在记忆，验证去重且保留并发写入的条目 A。
	a.appendDiscBotMemory("bot_dev", "新增规则：先备份再迁移")
	st = waitSavingDone()
	if st.err != "" {
		t.Fatalf("unexpected dedup append error: %s", st.err)
	}
	want2 := want1 + "\n- 并发条目 A：飞书群审批不走自动放行"
	if st.memory != want2 {
		t.Fatalf("memory after concurrent + dedup append =\n%s\nwant:\n%s", st.memory, want2)
	}

	// 再追加全新条目，验证正常追加在末尾且历史条目一字不差。
	a.appendDiscBotMemory("bot_dev", "新增规则：补齐回归单测")
	st = waitSavingDone()
	if st.err != "" {
		t.Fatalf("unexpected second append error: %s", st.err)
	}
	want3 := want2 + "\n- 新增规则：补齐回归单测"
	if st.memory != want3 {
		t.Fatalf("memory after final append =\n%s\nwant:\n%s", st.memory, want3)
	}
}

func TestExecCardRendersLiveWaitingBanner(t *testing.T) {
	a, tt, _ := discTester(t, nil)
	now := time.Now()
	bot := store.Bot{ID: "bot_grok", Name: "Grok助手", Agent: "grok", Permission: store.BotPermAsk}
	a.roles.loaded = true
	a.roles.list = []store.Bot{bot}
	chatKey := "fp/grok_wait_ui"
	d := &discDetail{
		key:  chatKey,
		info: discSummary{Key: chatKey, Title: "Grok助手", Status: "active", BotID: bot.ID, LiveWaiting: 1, Members: 1, CreatedAt: now},
		members: []discMember{
			{ID: "mb_grok", Name: "Grok助手", BotID: bot.ID, Agent: "grok", Worker: "w_grok"},
		},
		msgs: []discMessage{
			{ID: "u1", Seq: 1, Kind: "user", Body: "检查发版状态", Target: "mb_grok", TargetName: "Grok助手", Execution: "x_wait", CreatedAt: now},
		},
		execs: map[string]discExec{
			"x_wait": {
				ID: "x_wait", Discussion: chatKey, Member: "mb_grok", Message: "u1",
				Worker: "w_grok", Agent: "grok", State: "running", Terminal: true,
				StartedAt: &now, CreatedAt: now,
			},
		},
		live: map[string]string{"w_grok": "waiting"},
		progress: map[string]discProgress{
			"x_wait": {Waiting: true, WaitingMessage: "确认继续发布到预发环境？"},
		},
		md: map[string][]mdBlock{},
	}
	a.disc.list = []discSummary{d.info}
	a.disc.sel = chatKey
	a.disc.d = d
	a.disc.details = map[string]*discDetail{chatKey: d}
	a.openDiscTab(chatKey)
	a.markDirty()
	tt.Resize(1200, 820)
	settle(tt)

	// 验证执行卡内嵌渲染了等待提示卡、问题摘要与一键切回终端按钮
	if !tt.HasText("确认继续发布到预发环境？") {
		t.Fatalf("expected waiting prompt message rendered in execCard; texts=%v", tt.Texts())
	}
	if !tt.HasText(L().CardHandleInTerminal()) {
		t.Fatalf("expected handle-in-terminal button rendered in execCard; texts=%v", tt.Texts())
	}
	if !tt.HasText(L().TermPending()) {
		t.Fatalf("expected TermPending status rendered in execCard; texts=%v", tt.Texts())
	}
	if _, waiting, _ := a.discTabTitle(L(), chatKey); !waiting {
		t.Fatal("expected discTabTitle to report waiting=true for live-waiting execution")
	}
	// P2-2 回归：liveWaiting 卡片已渲染「切回终端处理」，下方操作栏不应重复出现「打开终端」
	if tt.HasText(L().DiscOpenTerminal()) {
		t.Fatalf("expected duplicate DiscOpenTerminal button suppressed while liveWaiting; texts=%v", tt.Texts())
	}
	// P2-1 回归：macOS Dock 角标 badgeCount 应计入隐藏讨论 worker 的 LiveWaiting
	a.disc.list[0].LiveWaiting = 0
	baseBadge := a.badgeCount()
	a.disc.list[0].LiveWaiting = 1
	if got := a.badgeCount(); got != baseBadge+1 {
		t.Fatalf("badgeCount() delta with LiveWaiting=1: got %d, want %d (base=%d)", got, baseBadge+1, baseBadge)
	}
}
