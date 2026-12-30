package lark

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/store"
)

type batchCallerRecord struct {
	body         string
	metaHeader   string
	isOwner      bool
	callerOpenID string
	callerAppID  string
	senderName   string
}

type batchChatterRecord struct {
	senderID   string
	senderName string
	body       string
	msgID      string
}

type batchTestHost struct {
	*fakeHost
	bmu     sync.Mutex
	records []batchCallerRecord
	chatter []batchChatterRecord
}

func newBatchTestHost() *batchTestHost {
	return &batchTestHost{fakeHost: newFakeHost()}
}

func (h *batchTestHost) PostFromLarkCaller(b store.LarkBinding, body, metaHeader string, attachments []string, _ *store.ExternalCard, isOwner bool, callerOpenID, callerAppID, senderName string) ([]string, error) {
	h.bmu.Lock()
	h.records = append(h.records, batchCallerRecord{
		body:         body,
		metaHeader:   metaHeader,
		isOwner:      isOwner,
		callerOpenID: callerOpenID,
		callerAppID:  callerAppID,
		senderName:   senderName,
	})
	h.bmu.Unlock()
	return h.fakeHost.PostFromLark(b, body, metaHeader, attachments, isOwner)
}

func (h *batchTestHost) PostLarkChatter(_ store.LarkBinding, senderID, senderName, body, msgID string, _ *store.ExternalCard) error {
	h.bmu.Lock()
	h.chatter = append(h.chatter, batchChatterRecord{
		senderID:   senderID,
		senderName: senderName,
		body:       body,
		msgID:      msgID,
	})
	h.bmu.Unlock()
	return nil
}

func (h *batchTestHost) snapshotRecords() []batchCallerRecord {
	h.bmu.Lock()
	defer h.bmu.Unlock()
	return append([]batchCallerRecord(nil), h.records...)
}

func (h *batchTestHost) snapshotChatter() []batchChatterRecord {
	h.bmu.Lock()
	defer h.bmu.Unlock()
	return append([]batchChatterRecord(nil), h.chatter...)
}

func waitForRecords(t *testing.T, h *batchTestHost, want int, timeout time.Duration) []batchCallerRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if recs := h.snapshotRecords(); len(recs) >= want {
			return recs
		}
		time.Sleep(10 * time.Millisecond)
	}
	recs := h.snapshotRecords()
	t.Fatalf("timed out waiting for %d posted records, got %d: %+v", want, len(recs), recs)
	return nil
}

func makeNoMentionGroupBot(id, chatID string, syncChatter bool) BotConfig {
	return NormalizeBot(BotConfig{
		ID:            id,
		Name:          "咖啡",
		Profile:       "coffee",
		Enabled:       true,
		TriggerPolicy: TriggerGroup,
		Chats: []ChatOverride{
			{
				ChatID:           chatID,
				TriggerPolicy:    TriggerGroup,
				NoMention:        true,
				NoMentionPolicy:  NoMentionAll,
				SyncGroupChatter: syncChatter,
			},
		},
	})
}

func TestIsPureEmojiReaction(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{"[泣不成声]", true},
		{"[赞] [捂脸]", true},
		{"[666][OK]", true},
		{"👍😂", true},
		{"[捂脸] 🔥", true},
		{"❤️", true},
		{"", false},
		{"   ", false},
		{"[泣不成声] 咋办", false},
		{"好的[赞]", false},
		{"[TODO] 修一下", false},
		{"1", false},
		{"ok", false},
		{"[]", false},
		{"[含 空格]", false},
		{"[超长的一串超过十二个字符的内容啊]", false},
	}
	for _, tc := range cases {
		if got := isPureEmojiReaction(tc.body); got != tc.want {
			t.Errorf("isPureEmojiReaction(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestNoMentionPureEmojiFilteredAndRecordedAsChatter(t *testing.T) {
	bot := makeNoMentionGroupBot("bot_emoji", "oc_grp_emoji", true)
	fc := &fakeClient{}
	fh := newBatchTestHost()
	fh.bindings[fh.bkey(bot.ID, "oc_grp_emoji")] = store.LarkBinding{
		ID: "lb_emoji", BotID: bot.ID, ChatID: "oc_grp_emoji", ChatType: "group",
		DiscussionKey: "disc_emoji", Agent: "claude", Active: true,
	}
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gw.Stop()

	// 1. 免 @ 群中无引用的纯表情：不触发执行，但开启 SyncGroupChatter 时记录为 chatter
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_emoji_1", ChatID: "oc_grp_emoji", ChatType: "group",
		SenderID: "ou_colleague", MessageType: "text", Content: "[泣不成声]",
	})
	if recs := fh.snapshotRecords(); len(recs) != 0 {
		t.Fatalf("pure emoji in noMention group must not trigger execution, got %+v", recs)
	}
	if ch := fh.snapshotChatter(); len(ch) != 1 || ch[0].body != "[泣不成声]" {
		t.Fatalf("expected pure emoji recorded as chatter, got %+v", ch)
	}

	// 2. 带引用回复的纯表情（例如引用某条消息回 [赞]）不拦截
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_emoji_2", ParentID: "om_prev", ChatID: "oc_grp_emoji", ChatType: "group",
		SenderID: "ou_colleague", MessageType: "text", Content: "[赞]",
	})
	if recs := fh.snapshotRecords(); len(recs) != 1 {
		t.Fatalf("replied emoji reaction should still dispatch, got %+v", recs)
	}

	// 3. 显式 @ 机器人的纯表情不拦截
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_emoji_3", ChatID: "oc_grp_emoji", ChatType: "group",
		SenderID: "ou_colleague", MessageType: "text", Content: "@咖啡 [泣不成声]",
		Mentions: []MessageMention{{Name: "咖啡"}},
	})
	if recs := fh.snapshotRecords(); len(recs) != 2 {
		t.Fatalf("explicitly @mentioned emoji should still dispatch, got %+v", recs)
	}
}

func TestBusySessionCoalescesMessagesAndFlushesOnRoundFinish(t *testing.T) {
	bot := makeNoMentionGroupBot("bot_busy", "oc_grp_busy", false)
	fc := &fakeClient{}
	fh := newBatchTestHost()
	fh.bindings[fh.bkey(bot.ID, "oc_grp_busy")] = store.LarkBinding{
		ID: "lb_busy", BotID: bot.ID, ChatID: "oc_grp_busy", ChatType: "group",
		DiscussionKey: "disc_busy", Agent: "claude", Active: true,
	}
	now := time.Now()
	fh.execSnaps["x_active"] = ExecSnap{
		ID: "x_active", Discussion: "disc_busy", Agent: "claude", State: "running", StartedAt: &now,
	}

	gw := NewGateway(t.TempDir(), fc, fh)
	gw.debounceWindow = 25 * time.Millisecond
	gw.debounceMax = 120 * time.Millisecond
	gw.triageDebounceWindow = 40 * time.Millisecond
	gw.triageDebounceMax = 160 * time.Millisecond
	gw.busyDebounceWindow = 600 * time.Millisecond
	gw.busyDebounceMax = 1500 * time.Millisecond
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gw.Stop()

	// 会话正忙时，谢建间隔 60ms（已超过闲时 40ms，但小于忙时 600ms）连发两条消息
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_b1", ParentID: "om_owner_msg", ChatID: "oc_grp_busy", ChatType: "group",
		SenderID: "ou_xiejian", MessageType: "text", Content: "@邓博 倒也没有，异曲同工",
	})
	time.Sleep(60 * time.Millisecond)
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_b2", ChatID: "oc_grp_busy", ChatType: "group",
		SenderID: "ou_xiejian", MessageType: "text", Content: "让输出的里面不要包含这种细节就行了",
	})

	// 再等 80ms：仍在忙时窗口内，不应刷出进队列
	time.Sleep(80 * time.Millisecond)
	if recs := fh.snapshotRecords(); len(recs) != 0 {
		t.Fatalf("expected busy session to hold debounced batch before round finishes, got %d", len(recs))
	}

	// 上一轮完成：应立即提前刷出，且合并为 1 轮，不等 600ms 兜底
	fh.mu.Lock()
	fh.execSnaps["x_active"] = ExecSnap{ID: "x_active", Discussion: "disc_busy", Agent: "claude", State: "done"}
	fh.mu.Unlock()
	finishAt := time.Now()
	gw.OnExecFinishedWithCard("disc_busy", "x_active", "done", "上一轮回答完成", "")

	recs := waitForRecords(t, fh, 1, 250*time.Millisecond)
	if elapsed := time.Since(finishAt); elapsed > 250*time.Millisecond {
		t.Fatalf("expected prompt flush after active round finished, took %v", elapsed)
	}
	if len(recs) != 1 {
		t.Fatalf("expected 1 coalesced record, got %d: %+v", len(recs), recs)
	}
	wantBody := "@邓博 倒也没有，异曲同工\n让输出的里面不要包含这种细节就行了"
	if recs[0].body != wantBody {
		t.Fatalf("merged body = %q, want %q", recs[0].body, wantBody)
	}
	if !strings.Contains(recs[0].metaHeader, "parent_id=om_owner_msg") {
		t.Fatalf("expected first message parent_id preserved, got meta:\n%s", recs[0].metaHeader)
	}
}

func TestNoMentionMultiSenderTriageBatchAndTrustIsolation(t *testing.T) {
	bot := makeNoMentionGroupBot("bot_triage", "oc_grp_triage", false)
	fc := &fakeClient{}
	fh := newBatchTestHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.debounceWindow = 30 * time.Millisecond
	gw.triageDebounceWindow = 80 * time.Millisecond
	gw.triageDebounceMax = 300 * time.Millisecond
	gw.recordSenderName(bot.Profile, "ou_zhang", "张三")
	gw.recordSenderName(bot.Profile, "ou_li", "李四")
	gw.recordSenderName(bot.Profile, "ou_owner", "邓博")
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gw.Stop()

	// 同事 A、同事 B 与主人在同一免 @ 群短时间内相继发言（均未 @ 机器人）
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t1", ChatID: "oc_grp_triage", ChatType: "group",
		SenderID: "ou_zhang", MessageType: "text", Content: "这个报错好像复现了",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t2", ChatID: "oc_grp_triage", ChatType: "group",
		SenderID: "ou_owner", MessageType: "text", Content: "我刚才也看到日志了",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t3", ChatID: "oc_grp_triage", ChatType: "group",
		SenderID: "ou_li", MessageType: "text", Content: "我这边环境也是同款错误",
	})

	recs := waitForRecords(t, fh, 2, time.Second)
	if len(recs) != 2 {
		t.Fatalf("expected 2 records (1 owner + 1 merged colleague batch), got %d: %+v", len(recs), recs)
	}

	var ownerRec, groupRec *batchCallerRecord
	for i := range recs {
		if recs[i].isOwner {
			ownerRec = &recs[i]
		} else {
			groupRec = &recs[i]
		}
	}
	if ownerRec == nil || groupRec == nil {
		t.Fatalf("expected strict owner/non-owner trust isolation, got %+v", recs)
	}
	if ownerRec.body != "我刚才也看到日志了" || ownerRec.callerOpenID != "ou_owner" {
		t.Fatalf("unexpected owner record: %+v", ownerRec)
	}
	wantGroupBody := "[张三] 这个报错好像复现了\n[李四] 我这边环境也是同款错误"
	if groupRec.body != wantGroupBody {
		t.Fatalf("group batch body = %q, want %q", groupRec.body, wantGroupBody)
	}
	if groupRec.callerOpenID != "" || groupRec.senderName != "张三, 李四" {
		t.Fatalf("unexpected multi-sender attribution: caller=%q senderName=%q", groupRec.callerOpenID, groupRec.senderName)
	}
	if !strings.Contains(groupRec.metaHeader, "[Batched group messages: 2 consecutive messages from 2 participants") {
		t.Fatalf("expected batched group header, got:\n%s", groupRec.metaHeader)
	}
	// 静默分流均不提前在飞书群发进度卡
	fc.mu.Lock()
	sentN := len(fc.sent)
	fc.mu.Unlock()
	if sentN != 0 {
		t.Fatalf("expected deferred silent triage without pre-sent Feishu cards, sent=%d", sentN)
	}
}

func TestGroupTriageOrderPreservedBeforeExplicitMentionAndFollowup(t *testing.T) {
	t.Run("colleague triage flushes before another colleague explicit mention", func(t *testing.T) {
		bot := makeNoMentionGroupBot("bot_order1", "oc_grp_ord1", false)
		fc := &fakeClient{}
		fh := newBatchTestHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.debounceWindow = 30 * time.Millisecond
		gw.triageDebounceWindow = 120 * time.Millisecond
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
		defer gw.Stop()

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_ord_a", ChatID: "oc_grp_ord1", ChatType: "group",
			SenderID: "ou_a", MessageType: "text", Content: "先讨论一下背景",
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_ord_b", ChatID: "oc_grp_ord1", ChatType: "group",
			SenderID: "ou_b", MessageType: "text", Content: "@咖啡 帮我查一下",
			Mentions: []MessageMention{{Name: "咖啡"}},
		})

		recs := waitForRecords(t, fh, 2, time.Second)
		if recs[0].body != "先讨论一下背景" || recs[1].body != "帮我查一下" {
			t.Fatalf("expected strict arrival order [A triage, B mention], got %+v", recs)
		}
	})

	t.Run("same colleague explicit mention absorbs immediate unmentioned followup", func(t *testing.T) {
		bot := makeNoMentionGroupBot("bot_order2", "oc_grp_ord2", false)
		fc := &fakeClient{}
		fh := newBatchTestHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.debounceWindow = 50 * time.Millisecond
		gw.triageDebounceWindow = 120 * time.Millisecond
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
		defer gw.Stop()

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_f1", ChatID: "oc_grp_ord2", ChatType: "group",
			SenderID: "ou_a", MessageType: "text", Content: "@咖啡 看下这个报错",
			Mentions: []MessageMention{{Name: "咖啡"}},
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_f2", ChatID: "oc_grp_ord2", ChatType: "group",
			SenderID: "ou_a", MessageType: "text", Content: "在预发环境刚复现",
		})

		recs := waitForRecords(t, fh, 1, time.Second)
		time.Sleep(150 * time.Millisecond)
		if all := fh.snapshotRecords(); len(all) != 1 {
			t.Fatalf("expected 1 merged turn, got %d: %+v", len(all), all)
		}
		if recs[0].body != "看下这个报错\n在预发环境刚复现" {
			t.Fatalf("unexpected merged body: %q", recs[0].body)
		}
		// 显式 @ 合并后保留非静默进度卡语义
		fc.mu.Lock()
		sentN := len(fc.sent)
		fc.mu.Unlock()
		if sentN == 0 {
			t.Fatalf("expected progress card for explicit @ + unmentioned followup")
		}
	})

	t.Run("same colleague unmentioned message absorbed by own explicit mention", func(t *testing.T) {
		bot := makeNoMentionGroupBot("bot_order3", "oc_grp_ord3", false)
		fc := &fakeClient{}
		fh := newBatchTestHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.debounceWindow = 40 * time.Millisecond
		gw.triageDebounceWindow = 120 * time.Millisecond
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
		defer gw.Stop()

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_u1", ChatID: "oc_grp_ord3", ChatType: "group",
			SenderID: "ou_a", MessageType: "text", Content: "刚发现一个问题",
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_u2", ChatID: "oc_grp_ord3", ChatType: "group",
			SenderID: "ou_a", MessageType: "text", Content: "@咖啡 帮我排查下",
			Mentions: []MessageMention{{Name: "咖啡"}},
		})

		recs := waitForRecords(t, fh, 1, time.Second)
		time.Sleep(150 * time.Millisecond)
		if all := fh.snapshotRecords(); len(all) != 1 {
			t.Fatalf("expected 1 merged turn, got %d: %+v", len(all), all)
		}
		if recs[0].body != "刚发现一个问题\n帮我排查下" {
			t.Fatalf("unexpected merged body: %q", recs[0].body)
		}
	})

	t.Run("distinct parent replies in group triage bucket do not coalesce", func(t *testing.T) {
		bot := makeNoMentionGroupBot("bot_order4", "oc_grp_ord4", false)
		fc := &fakeClient{}
		fh := newBatchTestHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.debounceWindow = 30 * time.Millisecond
		gw.triageDebounceWindow = 80 * time.Millisecond
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
		defer gw.Stop()

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_p1", ParentID: "om_inc_1", ChatID: "oc_grp_ord4", ChatType: "group",
			SenderID: "ou_a", MessageType: "text", Content: "看第一条",
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_p2", ParentID: "om_inc_2", ChatID: "oc_grp_ord4", ChatType: "group",
			SenderID: "ou_b", MessageType: "text", Content: "看第二条",
		})

		recs := waitForRecords(t, fh, 2, time.Second)
		if !strings.Contains(recs[0].metaHeader, "parent_id=om_inc_1") || !strings.Contains(recs[1].metaHeader, "parent_id=om_inc_2") {
			t.Fatalf("distinct parent replies must stay separate, got %+v", recs)
		}
	})
}

func TestSlashNewCancelsAllChatDebouncedBatches(t *testing.T) {
	bot := makeNoMentionGroupBot("bot_new", "oc_grp_new", false)
	fc := &fakeClient{}
	fh := newBatchTestHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.debounceWindow = 80 * time.Millisecond
	gw.triageDebounceWindow = 120 * time.Millisecond
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gw.Stop()

	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_n1", ChatID: "oc_grp_new", ChatType: "group",
		SenderID: "ou_colleague", MessageType: "text", Content: "旧上下文发言",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_n2", ChatID: "oc_grp_new", ChatType: "group",
		SenderID: "ou_owner", MessageType: "text", Content: "主人旧发言",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_n3", ChatID: "oc_grp_new", ChatType: "group",
		SenderID: "ou_owner", MessageType: "text", Content: "/new",
	})

	time.Sleep(180 * time.Millisecond)
	if recs := fh.snapshotRecords(); len(recs) != 0 {
		t.Fatalf("/new must cancel both personal and group triage pending batches, got %+v", recs)
	}
}

func TestGroupTriageRevalidatesPolicyOnFlush(t *testing.T) {
	bot := makeNoMentionGroupBot("bot_pol", "oc_grp_pol", false)
	fc := &fakeClient{}
	fh := newBatchTestHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.debounceWindow = 30 * time.Millisecond
	gw.triageDebounceWindow = 80 * time.Millisecond
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gw.Stop()

	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_pol1", ChatID: "oc_grp_pol", ChatType: "group",
		SenderID: "ou_allowed", MessageType: "text", Content: "保留这条",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_pol2", ChatID: "oc_grp_pol", ChatType: "group",
		SenderID: "ou_revoked", MessageType: "text", Content: "被收紧白名单移除",
	})

	// 刷出前把群收紧为仅允许 ou_allowed
	tightened := NormalizeBot(BotConfig{
		ID:            bot.ID,
		Name:          bot.Name,
		Profile:       bot.Profile,
		Enabled:       true,
		TriggerPolicy: TriggerAllowlist,
		AllowedUsers:  []string{"ou_allowed"},
		Chats: []ChatOverride{
			{
				ChatID:          "oc_grp_pol",
				TriggerPolicy:   TriggerAllowlist,
				AllowedUsers:    []string{"ou_allowed"},
				NoMention:       true,
				NoMentionPolicy: NoMentionAll,
			},
		},
	})
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{tightened}})

	recs := waitForRecords(t, fh, 1, time.Second)
	if len(recs) != 1 || recs[0].body != "保留这条" || recs[0].callerOpenID != "ou_allowed" {
		t.Fatalf("expected revoked colleague filtered out on flush, got %+v", recs)
	}
}
