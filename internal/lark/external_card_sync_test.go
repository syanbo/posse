package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/store"
)

// TestParseExternalCardFormatsAndSecurity 验证第三方飞书卡片（2.0、1.0、模板、实体、未知组件、纯文本降级与安全边界）。
func TestParseExternalCardFormatsAndSecurity(t *testing.T) {
	t.Run("card20_with_links_and_stripped_callbacks", func(t *testing.T) {
		raw := `{
			"schema":"2.0",
			"header":{"title":{"tag":"plain_text","content":"CI 发布通知"},"subtitle":{"tag":"plain_text","content":"prod-cluster"}},
			"body":{"elements":[
				{"tag":"markdown","content":"构建 **#421** 已通过检查。"},
				{"tag":"div","fields":[
					{"is_short":true,"text":{"tag":"lark_md","content":"**环境**\nProduction"}},
					{"is_short":true,"text":{"tag":"lark_md","content":"**版本**: v2.4.1"}}
				]},
				{"tag":"button","text":{"tag":"plain_text","content":"查看工单"},"behaviors":[{"type":"open_url","default_url":"https://ops.example.com/tickets/421"}]},
				{"tag":"button","text":{"tag":"plain_text","content":"危险脚本"},"url":"javascript:alert(1)"},
				{"tag":"button","text":{"tag":"plain_text","content":"审批通过"},"behaviors":[{"type":"callback","value":{"action":"approve"}}]}
			]}
		}`
		ev := MessageEvent{MessageID: "om_1", MessageType: "interactive", Content: raw, CreateTime: "1765584000000"}
		card, plain := ParseExternalCard(ev, nil, "OpsBot")
		if card == nil {
			t.Fatal("expected parsed ExternalCard")
		}
		if !card.ReadOnly || card.Source != "OpsBot" || card.Title != "CI 发布通知" || card.Subtitle != "prod-cluster" {
			t.Fatalf("unexpected card header: %+v", card)
		}
		if len(card.Fields) != 2 || card.Fields[0].Label != "环境" || card.Fields[0].Value != "Production" {
			t.Fatalf("unexpected fields: %+v", card.Fields)
		}
		// 仅保留安全 https 链接；javascript: 与 callback 按钮均被剥离，且绝不编造 MessageURL
		if len(card.Links) != 1 || card.Links[0].URL != "https://ops.example.com/tickets/421" {
			t.Fatalf("unexpected links: %+v", card.Links)
		}
		if card.MessageURL != "" {
			t.Fatalf("must not fabricate message URL, got %q", card.MessageURL)
		}
		if !card.Degraded || card.DegradeNote == "" {
			t.Fatalf("expected degraded note when callback button omitted: %+v", card)
		}
		if card.SentAt == nil || !strings.Contains(plain, "CI 发布通知") {
			t.Fatalf("expected sentAt and readable plain text, got sentAt=%v plain=%q", card.SentAt, plain)
		}
	})

	t.Run("template_card", func(t *testing.T) {
		raw := `{"type":"template","data":{"template_id":"AAq001","template_variable":{"service":"billing","severity":"P1","doc":"https://wiki.example.com/runbook"}}}`
		ev := MessageEvent{MessageID: "om_tpl", MessageType: "interactive", Content: raw}
		card, _ := ParseExternalCard(ev, nil, "AlertBot")
		if card == nil || card.TemplateID != "AAq001" || !card.Degraded || len(card.Fields) != 3 {
			t.Fatalf("unexpected template card: %+v", card)
		}
		if len(card.Links) != 1 || card.Links[0].URL != "https://wiki.example.com/runbook" {
			t.Fatalf("expected safe link extracted from template_variable: %+v", card.Links)
		}
	})

	t.Run("entity_card_id_with_text_fallback", func(t *testing.T) {
		ev := MessageEvent{MessageID: "om_ent", MessageType: "interactive", Content: `{"type":"card","data":{"card_id":"7355001"}}`}
		fetched := &FetchedMessage{Content: "审批单 #908：请假申请（2 天）", Sender: FetchedSender{Name: "HR App"}}
		card, plain := ParseExternalCard(ev, fetched, "")
		if card == nil || card.CardID != "7355001" || !card.Degraded || card.Source != "HR App" {
			t.Fatalf("unexpected entity card: %+v", card)
		}
		if !strings.Contains(card.Body, "审批单 #908") || !strings.Contains(plain, "审批单 #908") {
			t.Fatalf("expected fetched text fallback preserved: card=%+v plain=%q", card, plain)
		}
	})

	t.Run("plain_text_degradation", func(t *testing.T) {
		ev := MessageEvent{MessageID: "om_txt", MessageType: "interactive", Content: "纯文本降级快照内容"}
		card, plain := ParseExternalCard(ev, nil, "ThirdParty")
		if card == nil || !card.Degraded || card.Body != "纯文本降级快照内容" || plain == "" {
			t.Fatalf("unexpected plain fallback card: %+v plain=%q", card, plain)
		}
	})

	t.Run("lark_cli_card_markup_snapshot_with_app_link", func(t *testing.T) {
		markup := `<card title="【捞月狗】礼物特效未显示">
报障人：@黎欣欣(ou_8959de5a34ec5d57bdbed8e92b8465a7)
平台名称：捞月狗
[查看详情](https://laoyuegou.feishu.cn/record/W0lOrenyleyElMcIKVVcdKuVnzc)
---
来自 [报障归纳](https://laoyuegou.feishu.cn/base/EHzJbcxeTaTjNXsgc1mca9Xbncf)
</card>`
		ev := MessageEvent{MessageID: "om_card_markup", MessageType: "interactive", Content: markup}
		fetched := &FetchedMessage{
			MessageID:      "om_card_markup",
			MsgType:        "interactive",
			Content:        markup,
			MessageAppLink: "https://applink.feishu.cn/client/chat/open?openChatId=oc_1&position=404",
			Sender:         FetchedSender{Name: "多维表格助手"},
		}
		card, plain := ParseExternalCard(ev, fetched, "")
		if card == nil {
			t.Fatal("expected parsed ExternalCard")
		}
		if card.Source != "多维表格助手" || card.Title != "【捞月狗】礼物特效未显示" {
			t.Fatalf("unexpected card header: %+v", card)
		}
		if card.Degraded || card.DegradeNote != "" {
			t.Fatalf("structured <card> snapshot should not show text-snapshot degrade warning: %+v", card)
		}
		if strings.Contains(card.Body, "<card") || strings.Contains(card.Body, "ou_8959de5a34ec5d57bdbed8e92b8465a7") {
			t.Fatalf("card body not cleaned: %q", card.Body)
		}
		if len(card.Links) != 1 || card.Links[0].Label != "查看详情" {
			t.Fatalf("expected button link extracted, got %+v", card.Links)
		}
		if card.MessageURL != "https://applink.feishu.cn/client/chat/open?openChatId=oc_1&position=404" {
			t.Fatalf("expected message_app_link wired into MessageURL, got %q", card.MessageURL)
		}
		if !strings.HasPrefix(card.Fallback, "<card title=") || !strings.Contains(plain, "【捞月狗】礼物特效未显示") {
			t.Fatalf("expected fallback and plain summary preserved, fallback=%q plain=%q", card.Fallback, plain)
		}
	})

	t.Run("table_only_card20_not_duplicated_and_json_message_url_takes_precedence", func(t *testing.T) {
		rawJSON := `{
			"schema":"2.0",
			"message_url":"https://explicit.example.com/msg/1",
			"header":{"title":{"tag":"plain_text","content":"监控表"}},
			"body":{"elements":[
				{"tag":"table","columns":[{"name":"svc","display_name":"服务"}],"rows":[{"svc":"gateway"}]}
			]}
		}`
		fetched := &FetchedMessage{
			Content:        "<card title=\"监控表\">\ngateway\n[详情](https://mget.example.com/1)\n</card>",
			MessageAppLink: "https://applink.feishu.cn/client/chat/open?openChatId=oc_1",
		}
		ev := MessageEvent{MessageID: "om_tbl", MessageType: "interactive", Content: rawJSON}
		card, _ := ParseExternalCard(ev, fetched, "MonBot")
		if card == nil || len(card.Tables) != 1 {
			t.Fatalf("expected structured table parsed: %+v", card)
		}
		if card.Body != "" {
			t.Fatalf("table-only Card 2.0 must not duplicate mget fallback into Body: %q", card.Body)
		}
		if card.MessageURL != "https://explicit.example.com/msg/1" {
			t.Fatalf("explicit JSON message_url should take precedence over MessageAppLink, got %q", card.MessageURL)
		}
	})

	t.Run("untitled_card_markup_fallback_matches_plain_for_dedup", func(t *testing.T) {
		markup := "<card>\n报障人：@张三(ou_12345)\n[查看详情](https://example.com/r/1)\n</card>"
		ev := MessageEvent{MessageID: "om_notitle", MessageType: "interactive", Content: markup}
		card, plain := ParseExternalCard(ev, nil, "OpsBot")
		if card == nil || card.Title != "" || card.Body != "报障人：@张三" {
			t.Fatalf("unexpected untitled card: %+v", card)
		}
		if card.Fallback != plain {
			t.Fatalf("untitled card Fallback must match plain to avoid duplicate LLM injection: fallback=%q plain=%q", card.Fallback, plain)
		}
	})
}

type syncTestHost struct {
	*fakeHost
	mu          sync.Mutex
	permResult  bool
	permDecided []string
	permStatus  map[string][2]string
	retryErr    error
	postedCards []*store.ExternalCard
}

func (h *syncTestHost) DecidePermission(permID, behavior, source string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.permDecided = append(h.permDecided, permID+":"+behavior+":"+source)
	return h.permResult
}

func (h *syncTestHost) RetryExecution(execID string) (string, error) {
	h.mu.Lock()
	err := h.retryErr
	h.mu.Unlock()
	if err != nil {
		return "", err
	}
	return h.fakeHost.RetryExecution(execID)
}

func (h *syncTestHost) PermissionStatus(permID string) (string, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.permStatus[permID]
	return v[0], v[1], ok
}

func (h *syncTestHost) PostFromLarkWithCard(b store.LarkBinding, body, metaHeader string, attachments []string, card *store.ExternalCard, isOwner bool) ([]string, error) {
	h.mu.Lock()
	h.postedCards = append(h.postedCards, card)
	h.mu.Unlock()
	return h.fakeHost.PostFromLark(b, body, metaHeader, attachments, isOwner)
}

// TestLarkPermissionSyncStaleCloseAndRetry 验证飞书审批权限校验、跨端已决迟到回调自动收口、瞬态 Patch 重试与重复 exec_retry 保护。
func TestLarkPermissionSyncStaleCloseAndRetry(t *testing.T) {
	oldWaits := permPatchRetryWaits
	permPatchRetryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { permPatchRetryWaits = oldWaits }()

	home := t.TempDir()
	fc := &fakeClient{}
	fh := newFakeHost()
	fh.termBinding["t_w1"] = store.LarkBinding{
		BotID: "bot_1", ChatID: "oc_1", ChatType: "p2p", DiscussionKey: "disc_1", PermissionMode: PermAsk,
	}
	h := &syncTestHost{fakeHost: fh, permStatus: map[string][2]string{}}
	bot := NormalizeBot(BotConfig{ID: "bot_1", Name: "DevBot", Profile: "bot-a", Enabled: true, WorkspaceID: "w_posse", Agent: "claude", PermissionMode: PermAsk, TriggerPolicy: TriggerSelf})
	gw := NewGateway(home, fc, h)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gw.Stop()

	// 1. 下发审批卡，包含目录与单次/同类授权说明
	if !gw.WatchPermission(PermNotice{
		ID: "perm_1", TerminalID: "t_w1", Agent: "claude", Workspace: "/repo/app",
		Tool: "Bash", Summary: "git push origin feat", RuleLabel: "git push",
	}) {
		t.Fatal("WatchPermission returned false")
	}
	if len(fc.sent) != 1 || !strings.Contains(fc.sent[0].cardJSON, "/repo/app") || !strings.Contains(fc.sent[0].cardJSON, "git push") {
		t.Fatalf("unexpected sent perm card: %+v", fc.sent)
	}

	// 2. 非主人点击审批按钮必须被拦截
	h.permResult = true
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_non_owner", OperatorID: "ou_intruder", ChatID: "oc_1", MessageID: "om_card_1",
		ActionValue: `{"action":"perm_allow","botId":"bot_1","permId":"perm_1"}`,
	})
	if len(h.permDecided) != 0 {
		t.Fatalf("non-owner should not decide permission: %+v", h.permDecided)
	}

	// 3. 模拟已在桌面端裁决（DecidePermission 返回 false，PermissionStatus 返回 allow/desktop），
	// 飞书主人迟到点击拒绝时必须自动把旧卡片原地收口为桌面端已允许终态并持久化到 lark_cards。
	h.permResult = false
	h.permStatus["perm_1"] = [2]string{"allow", "desktop"}
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_late_owner", OperatorID: "ou_owner", ChatID: "oc_1", MessageID: "om_card_1",
		ActionValue: `{"action":"perm_deny","botId":"bot_1","permId":"perm_1"}`,
	})
	if len(fc.patched) != 1 || !strings.Contains(fc.patched[0].cardJSON, "desktop") {
		t.Fatalf("expected stale card patched to desktop terminal state, got %+v", fc.patched)
	}
	stored, err := fh.GetCard("perm", "perm_1")
	if err != nil || stored.Status != "allow" || stored.ActedAction != "desktop" {
		t.Fatalf("expected persisted terminal lark_cards state, got %+v err=%v", stored, err)
	}

	// 4. 重复 EventID 回调幂等拦截，不再重复 Patch
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_late_owner", OperatorID: "ou_owner", ChatID: "oc_1", MessageID: "om_card_1",
		ActionValue: `{"action":"perm_deny","botId":"bot_1","permId":"perm_1"}`,
	})
	if len(fc.patched) != 1 {
		t.Fatalf("duplicate event should be ignored, patched=%d", len(fc.patched))
	}

	// 5. PermissionResolved 瞬态失败自动重试并持久化状态（异步执行，不阻塞调用方）
	if !gw.WatchPermission(PermNotice{
		ID: "perm_2", TerminalID: "t_w1", Agent: "claude", Tool: "Write", Summary: "a.go",
	}) {
		t.Fatal("WatchPermission perm_2 returned false")
	}
	var attempts atomic.Int32
	patchDone := make(chan struct{})
	fc.mu.Lock()
	fc.patchHook = func(_ context.Context, _, _ string) error {
		if attempts.Add(1) == 1 {
			return errors.New("temporary 503")
		}
		close(patchDone)
		return nil
	}
	fc.mu.Unlock()
	gw.PermissionResolved("perm_2", "deny", "mobile")
	select {
	case <-patchDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for async PermissionResolved retry, attempts=%d", attempts.Load())
	}
	fc.mu.Lock()
	fc.patchHook = nil
	fc.mu.Unlock()
	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected 1 retry after transient failure, attempts=%d", got)
	}
	stored2, _ := fh.GetCard("perm", "perm_2")
	if stored2.Status != "deny" || stored2.ActedAction != "mobile" {
		t.Fatalf("perm_2 card status not persisted: %+v", stored2)
	}

	// 6. exec_retry 遇到 ErrRetried 时回复温和提示且不发重复进度卡
	h.retryErr = store.ErrRetried
	beforeSent := len(fc.sent)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_dup_retry", OperatorID: "ou_owner", ChatID: "oc_1", MessageID: "om_res_1",
		ActionValue: `{"action":"exec_retry","botId":"bot_1","execId":"x_done"}`,
	})
	if len(fc.sent) != beforeSent+1 {
		t.Fatalf("expected 1 notice card, got %d", len(fc.sent)-beforeSent)
	}
	last := fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(last, "重试") && !strings.Contains(last, "retried") {
		t.Fatalf("expected already-retried notice, got %s", last)
	}

	// 7. 第三方卡片经 HandleMessage 入库：附带只读 ExternalCard，保持路由和防重
	cardJSON, _ := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{"title": map[string]any{"tag": "plain_text", "content": "告警卡片"}},
		"body":   map[string]any{"elements": []any{map[string]any{"tag": "markdown", "content": "数据库连接池满"}}},
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		EventID:     "ev_ext_card",
		MessageID:   "om_ext_1",
		ChatID:      "oc_1",
		ChatType:    "p2p",
		SenderID:    "ou_owner",
		SenderType:  "user",
		MessageType: "interactive",
		Content:     string(cardJSON),
	})
	if len(h.postedCards) != 1 || h.postedCards[0].Title != "告警卡片" || !h.postedCards[0].ReadOnly {
		t.Fatalf("expected ExternalCard posted via cardPoster, got %+v", h.postedCards)
	}
}

// TestParseExternalCardDoubleEncodedAndDedup 验证双重编码 RawContent 解包、拒绝原始 JSON 泄漏为纯文本，以及双候选字段/模板链接去重。
func TestParseExternalCardDoubleEncodedAndDedup(t *testing.T) {
	t.Run("double_encoded_raw_content_only", func(t *testing.T) {
		inner := `{"schema":"2.0","header":{"title":{"tag":"plain_text","content":"发布单 #88"}},"body":{"elements":[{"tag":"markdown","content":"准备灰度发布"}]}}`
		doubleEncoded, err := json.Marshal(inner)
		if err != nil {
			t.Fatal(err)
		}
		ev := MessageEvent{MessageID: "om_dbl", MessageType: "interactive", RawContent: doubleEncoded}
		card, _ := ParseExternalCard(ev, nil, "DeployBot")
		if card == nil || card.Title != "发布单 #88" || card.Body != "准备灰度发布" {
			t.Fatalf("expected double-encoded RawContent parsed cleanly, got %+v", card)
		}
	})

	t.Run("double_encoded_entity_card_never_leaks_json_to_body", func(t *testing.T) {
		inner := `{"type":"card","data":{"card_id":"7355009"}}`
		doubleEncoded, _ := json.Marshal(inner)
		ev := MessageEvent{
			MessageID:   "om_dbl_ent",
			MessageType: "interactive",
			Content:     inner,
			RawContent:  doubleEncoded,
		}
		card, _ := ParseExternalCard(ev, nil, "CardApp")
		if card == nil || card.CardID != "7355009" {
			t.Fatalf("unexpected entity card: %+v", card)
		}
		if strings.Contains(card.Body, `"card_id"`) || strings.Contains(card.Fallback, `"card_id"`) {
			t.Fatalf("raw JSON payload leaked into card body/fallback: %+v", card)
		}
	})

	t.Run("dual_candidates_dedup_fields_and_template_links", func(t *testing.T) {
		raw1 := `{
			"type":"template",
			"data":{"template_id":"AAq002","template_variable":{"doc":"https://wiki.example.com/a","mirror":"https://wiki.example.com/a","env":"prod"}},
			"body":{"elements":[{"tag":"div","fields":[{"text":{"tag":"lark_md","content":"**服务**: gateway"}}]}]}
		}`
		raw2 := `{"type":"template","data":{"template_id":"AAq002","template_variable":{"doc":"https://wiki.example.com/a","mirror":"https://wiki.example.com/a","env":"prod"}},"body":{"elements":[{"tag":"div","fields":[{"text":{"tag":"lark_md","content":"**服务**: gateway"}}]}]}}`
		ev := MessageEvent{MessageID: "om_dup", MessageType: "interactive", Content: raw2}
		card, _ := ParseExternalCard(ev, &FetchedMessage{Content: raw1}, "OpsBot")
		if card == nil {
			t.Fatal("expected parsed card")
		}
		if len(card.Links) != 1 || card.Links[0].URL != "https://wiki.example.com/a" {
			t.Fatalf("expected deduplicated template links, got %+v", card.Links)
		}
		// env + doc + mirror + 服务 = 4 个唯一字段，双候选不应翻倍
		if len(card.Fields) != 4 {
			t.Fatalf("expected 4 deduplicated fields, got %d: %+v", len(card.Fields), card.Fields)
		}
	})
}

// TestStalePermDBFallbackEmptyGuardAndNonBlockingResolved 验证迟到审批回退 DB 终态、空 permId 防护、终态防空字段覆盖，以及 PermissionResolved 非阻塞可取消。
func TestStalePermDBFallbackEmptyGuardAndNonBlockingResolved(t *testing.T) {
	home := t.TempDir()
	fc := &fakeClient{}
	fh := newFakeHost()
	fh.termBinding["t_w1"] = store.LarkBinding{
		BotID: "bot_1", ChatID: "oc_1", ChatType: "p2p", DiscussionKey: "disc_1", PermissionMode: PermAsk,
	}
	h := &syncTestHost{fakeHost: fh, permStatus: map[string][2]string{}}
	bot := NormalizeBot(BotConfig{ID: "bot_1", Name: "DevBot", Profile: "bot-a", Enabled: true, WorkspaceID: "w_posse", Agent: "claude", PermissionMode: PermAsk, TriggerPolicy: TriggerSelf})
	gw := NewGateway(home, fc, h)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gw.Stop()

	// 1. 空 permId 畸形回调不得 Patch ev.MessageID
	h.permResult = false
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_empty_perm", OperatorID: "ou_owner", ChatID: "oc_1", MessageID: "om_unrelated",
		ActionValue: `{"action":"perm_allow","botId":"bot_1","permId":""}`,
	})
	fc.mu.Lock()
	patchedCount := len(fc.patched)
	fc.mu.Unlock()
	if patchedCount != 0 {
		t.Fatalf("empty permId must not patch any card, patched=%d", patchedCount)
	}

	// 2. 内存 PermissionStatus 未命中但 DB 中卡片已是终态时（模拟重启后/并发迟到），
	//    回退查 DB 终态，且因已处于终态直接跳过空字段二次 Patch，保护原卡工具/目录/命令详情。
	_ = fh.SaveCard(store.LarkCard{
		Kind: "perm", RefID: "perm_closed_db", BotID: "bot_1", ChatID: "oc_1",
		CardMsgID: "om_closed_1", Status: "allow", ActedAction: "desktop",
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_stale_closed", OperatorID: "ou_owner", ChatID: "oc_1", MessageID: "om_closed_1",
		ActionValue: `{"action":"perm_deny","botId":"bot_1","permId":"perm_closed_db"}`,
	})
	fc.mu.Lock()
	patchedCount = len(fc.patched)
	fc.mu.Unlock()
	if patchedCount != 0 {
		t.Fatalf("already-closed stored card without activePerm must not be overwritten with empty fields, patched=%d", patchedCount)
	}

	// 3. 若内存仍有 activePerm 但 PermissionStatus 未命中，则回退 DB 终态（而非默认 timeout）并带完整上下文收口。
	if !gw.WatchPermission(PermNotice{
		ID: "perm_db_fallback", TerminalID: "t_w1", Agent: "claude", Workspace: "/repo/db",
		Tool: "Bash", Summary: "make build",
	}) {
		t.Fatal("WatchPermission perm_db_fallback failed")
	}
	sc, _ := fh.GetCard("perm", "perm_db_fallback")
	sc.Status = "allow"
	sc.ActedAction = "mobile"
	_ = fh.SaveCard(sc)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_db_fallback", OperatorID: "ou_owner", ChatID: "oc_1", MessageID: sc.CardMsgID,
		ActionValue: `{"action":"perm_deny","botId":"bot_1","permId":"perm_db_fallback"}`,
	})
	fc.mu.Lock()
	if len(fc.patched) != 1 {
		fc.mu.Unlock()
		t.Fatalf("expected 1 patch via DB fallback, got %d", len(fc.patched))
	}
	gotCard := fc.patched[0].cardJSON
	fc.mu.Unlock()
	if !strings.Contains(gotCard, "mobile") || !strings.Contains(gotCard, "make build") {
		t.Fatalf("expected DB terminal source and preserved command summary, got %s", gotCard)
	}

	// 4. PermissionResolved 必须立即返回（不阻塞于长退避重试），且 Stop() 能取消退避等待。
	oldWaits := permPatchRetryWaits
	permPatchRetryWaits = []time.Duration{10 * time.Second}
	defer func() { permPatchRetryWaits = oldWaits }()

	if !gw.WatchPermission(PermNotice{
		ID: "perm_async", TerminalID: "t_w1", Agent: "claude", Tool: "Bash", Summary: "sleep 1",
	}) {
		t.Fatal("WatchPermission perm_async failed")
	}
	firstAttempt := make(chan struct{})
	fc.mu.Lock()
	fc.patchHook = func(_ context.Context, _, _ string) error {
		select {
		case <-firstAttempt:
		default:
			close(firstAttempt)
		}
		return errors.New("temporary 503")
	}
	fc.mu.Unlock()

	start := time.Now()
	gw.PermissionResolved("perm_async", "allow", "desktop")
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("PermissionResolved blocked caller for %v", elapsed)
	}
	select {
	case <-firstAttempt:
	case <-time.After(time.Second):
		t.Fatal("expected first async patch attempt")
	}
	gw.Stop()
}

type chatterTestHost struct {
	*syncTestHost
	chatters []struct {
		senderID, senderName, body, msgID string
		card                              *store.ExternalCard
	}
}

func (h *chatterTestHost) PostLarkChatter(_ store.LarkBinding, senderID, senderName, body, msgID string, card *store.ExternalCard) error {
	h.chatters = append(h.chatters, struct {
		senderID, senderName, body, msgID string
		card                              *store.ExternalCard
	}{senderID, senderName, body, msgID, card})
	return nil
}

func TestCard20RichFieldsAndGroupSyncChatter(t *testing.T) {
	// 1. Card 2.0 丰富字段解析（主题色、标签、表格、折叠面板、成员、只读按钮降级）
	raw := `{
		"schema": "2.0",
		"header": {
			"template": "red",
			"title": {"tag": "plain_text", "content": "线上灰度发布告警"},
			"text_tag_list": [{"tag": "text_tag", "text": {"tag": "plain_text", "content": "P1 告警"}}]
		},
		"body": {
			"elements": [
				{"tag": "markdown", "content": "服务 5xx 抖动"},
				{"tag": "person_list", "persons": [{"name": "陈默"}, {"name": "林悦"}]},
				{"tag": "table", "columns": [{"name": "node", "display_name": "节点"}, {"name": "err", "display_name": "错误率"}], "rows": [{"node": "sh-edge-01", "err": "4.82%"}]},
				{"tag": "collapsible_panel", "header": {"title": {"tag": "plain_text", "content": "错误堆栈"}}, "elements": [{"tag": "markdown", "content": "handshake timeout"}]},
				{"tag": "button", "text": {"tag": "plain_text", "content": "一键回滚"}, "behaviors": [{"type": "callback", "value": {"op": "rollback"}}]},
				{"tag": "button", "text": {"tag": "plain_text", "content": "查看监控"}, "behaviors": [{"type": "open_url", "default_url": "https://monitor.example.com/1"}]}
			]
		}
	}`
	card, _ := ParseExternalCard(MessageEvent{MessageID: "om_c20", MessageType: "interactive", Content: raw}, nil, "DeployBot")
	if card == nil {
		t.Fatal("expected Card 2.0 parsed")
	}
	if card.HeaderColor != "red" || len(card.HeaderTags) != 1 || card.HeaderTags[0] != "P1 告警" {
		t.Fatalf("unexpected header color/tags: %+v", card)
	}
	if len(card.Tables) != 1 || len(card.Tables[0].Columns) != 2 || card.Tables[0].Columns[0] != "节点" || card.Tables[0].Rows[0][1] != "4.82%" {
		t.Fatalf("unexpected structured table: %+v", card.Tables)
	}
	if len(card.Panels) != 1 || card.Panels[0].Title != "错误堆栈" || !strings.Contains(card.Panels[0].Body, "handshake timeout") {
		t.Fatalf("unexpected collapsible panel: %+v", card.Panels)
	}
	if len(card.DisabledActions) != 1 || card.DisabledActions[0] != "一键回滚" {
		t.Fatalf("unexpected disabled actions: %+v", card.DisabledActions)
	}
	if len(card.Persons) != 2 || card.Persons[0] != "陈默" {
		t.Fatalf("unexpected persons: %+v", card.Persons)
	}
	if len(card.Links) != 1 || card.Links[0].URL != "https://monitor.example.com/1" {
		t.Fatalf("unexpected links: %+v", card.Links)
	}

	// 2. SyncGroupChatter 入站旁听落库但不触发执行 + 出站 syncGroup 显式同步开关
	home := t.TempDir()
	fc := &fakeClient{}
	fh := newFakeHost()
	fh.bindings[fh.bkey("bot_1", "oc_grp")] = store.LarkBinding{
		ID: "lb_1", BotID: "bot_1", ChatID: "oc_grp", ChatType: "group", DiscussionKey: "disc_grp", Active: true,
	}
	h := &chatterTestHost{syncTestHost: &syncTestHost{fakeHost: fh}}
	gw := NewGateway(home, fc, h)
	bot := BotConfig{
		ID: "bot_1", Name: "Keke", Profile: "p1", Enabled: true, TriggerPolicy: TriggerSelf,
		Chats: []ChatOverride{{ChatID: "oc_grp", SyncGroupChatter: true}},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	gw.HandleMessage(context.Background(), bot, MessageEvent{
		EventID: "ev_chat_1", MessageID: "om_chat_1", ChatID: "oc_grp", ChatType: "group",
		SenderID: "ou_colleague", SenderType: "user", MessageType: "text", Content: "今天几点发版？",
	})
	if len(h.chatters) != 1 || h.chatters[0].body != "今天几点发版？" {
		t.Fatalf("expected unmentioned group chatter synced without execution, got %+v", h.chatters)
	}
	if len(fh.posted) != 0 {
		t.Fatalf("chatter must not trigger execution, got posted=%d", len(fh.posted))
	}

	// 默认不刷同事群，显式 syncGroup=true 时发往群聊
	gw.OnDesktopUserMessageWithOptions("disc_grp", "内部追问", false)
	if len(fc.sent) != 0 {
		t.Fatalf("group message with syncGroup=false must not send to Feishu, sent=%d", len(fc.sent))
	}
	gw.OnDesktopUserMessageWithOptions("disc_grp", "同步给群里的结论", true)
	if len(fc.sent) != 1 || fc.sent[0].target != "oc_grp" {
		t.Fatalf("expected explicit syncGroup=true to send to Feishu group, got %+v", fc.sent)
	}
}
