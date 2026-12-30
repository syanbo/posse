package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/store"
)

type fakeUserClient struct {
	mu          sync.Mutex
	ownerID     string
	recentMsgs  map[string][]FetchedMessage
	polledMsgs  map[string][]FetchedMessage
	fetchedByID map[string]FetchedMessage
	sentReplies []string
	sentTexts   []string
	reactions   []string
	cardsSent   int
	nextSentSeq int
	replyErr    error
	replyDelay  time.Duration
}

func (f *fakeUserClient) Profiles(context.Context) ([]ProfileInfo, error) { return nil, nil }
func (f *fakeUserClient) OwnerOpenID(context.Context, string) (string, error) {
	return f.ownerID, nil
}
func (f *fakeUserClient) Consume(ctx context.Context, _, _ string, _ func(), _ func([]byte)) error {
	<-ctx.Done()
	return ctx.Err()
}
func (f *fakeUserClient) SendCard(context.Context, string, string, string) (string, error) {
	f.mu.Lock()
	f.cardsSent++
	f.mu.Unlock()
	return "om_card", nil
}
func (f *fakeUserClient) ReplyCard(context.Context, string, string, bool, string) (string, error) {
	f.mu.Lock()
	f.cardsSent++
	f.mu.Unlock()
	return "om_rcard", nil
}
func (f *fakeUserClient) ReplyText(context.Context, string, string, bool, string) (string, error) {
	return "om_rtext", nil
}
func (f *fakeUserClient) PatchCard(context.Context, string, string, string) error { return nil }
func (f *fakeUserClient) SendFile(context.Context, string, string, string) error  { return nil }
func (f *fakeUserClient) DownloadResource(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}

func (f *fakeUserClient) ListUserChats(context.Context, string) (ChatListResult, error) {
	return ChatListResult{Chats: []ChatInfo{{ChatID: "oc_dev", Name: "Dev Support"}}}, nil
}
func (f *fakeUserClient) ListChatMessagesAsUser(_ context.Context, _, chatID string, _ time.Time, _ int) ([]FetchedMessage, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FetchedMessage(nil), f.polledMsgs[chatID]...), false, nil
}
func (f *fakeUserClient) ListRecentMessagesAsUser(_ context.Context, _, chatID string, _ int) ([]FetchedMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FetchedMessage(nil), f.recentMsgs[chatID]...), nil
}
func (f *fakeUserClient) ListChatMembersAsUser(context.Context, string, string) ([]ChatSender, error) {
	return nil, nil
}
func (f *fakeUserClient) GetMessageAsUser(_ context.Context, _, messageID, _ string) (FetchedMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := f.fetchedByID[messageID]; ok {
		return m, nil
	}
	return FetchedMessage{}, errors.New("not found")
}
func (f *fakeUserClient) DownloadResourceAsUser(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}
func (f *fakeUserClient) ReplyTextAsUser(_ context.Context, _, messageID string, _ bool, text string) (string, error) {
	f.mu.Lock()
	delay := f.replyDelay
	err := f.replyErr
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextSentSeq++
	id := "om_sent_" + string(rune('0'+f.nextSentSeq))
	f.sentReplies = append(f.sentReplies, messageID+"=>"+text)
	return id, nil
}
func (f *fakeUserClient) SendTextAsUser(_ context.Context, _, chatID, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replyErr != nil {
		return "", f.replyErr
	}
	f.nextSentSeq++
	id := "om_sent_" + string(rune('0'+f.nextSentSeq))
	f.sentTexts = append(f.sentTexts, chatID+"=>"+text)
	return id, nil
}
func (f *fakeUserClient) AddReactionAsUser(_ context.Context, _, messageID, emojiType string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = append(f.reactions, messageID+":"+emojiType)
	return nil
}

// fakeUserHost 严格模拟真实 larkHost.SyncTarget：群聊必须存在 kind="exec" 的 lark_cards 记录才返回 ok=true。
type fakeUserHost struct {
	mu            sync.Mutex
	binding       store.LarkBinding
	ensureIsOwner []bool
	postedBody    []string
	postedMeta    []string
	postedIsOwner []bool
	execSeq       int
	seenEvents    map[string]bool
	cards         map[string]store.LarkCard
}

func (h *fakeUserHost) EnabledAgents() []string    { return []string{"claude"} }
func (h *fakeUserHost) Workspaces() []WorkspaceRef { return nil }
func (h *fakeUserHost) EnsureDiscussion(bot BotConfig, chatID, chatType, _ string, isOwner bool) (store.LarkBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ensureIsOwner = append(h.ensureIsOwner, isOwner)
	h.binding = store.LarkBinding{
		BotID:          bot.ID,
		ChatID:         chatID,
		ChatType:       chatType,
		DiscussionKey:  "disc_user_1",
		MemberID:       "m_1",
		PermissionMode: PermAsk,
		Active:         true,
	}
	return h.binding, nil
}
func (h *fakeUserHost) ActiveBinding(string, string) (store.LarkBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.binding, nil
}
func (h *fakeUserHost) BindingByDiscussion(string) (store.LarkBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.binding, nil
}
func (h *fakeUserHost) SyncTarget(_ string, execID string, _ bool) (store.LarkBinding, string, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cards == nil {
		return store.LarkBinding{}, "", "", false
	}
	c, ok := h.cards["exec:"+execID]
	if !ok {
		return store.LarkBinding{}, "", "", false
	}
	return h.binding, c.ReplyTo, c.ThreadID, true
}
func (h *fakeUserHost) BindingByTerminal(string) (store.LarkBinding, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.binding, true
}
func (h *fakeUserHost) SwitchAgent(b store.LarkBinding, _, _ string) (store.LarkBinding, error) {
	return b, nil
}
func (h *fakeUserHost) SwitchWorkspace(b store.LarkBinding, _ string) (store.LarkBinding, error) {
	return b, nil
}
func (h *fakeUserHost) ResetBinding(string, string) (bool, error) { return false, nil }
func (h *fakeUserHost) PostFromLark(_ store.LarkBinding, body, metaHeader string, _ []string, isOwner bool) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.execSeq++
	id := "exec_" + string(rune('0'+h.execSeq))
	h.postedBody = append(h.postedBody, body)
	h.postedMeta = append(h.postedMeta, metaHeader)
	h.postedIsOwner = append(h.postedIsOwner, isOwner)
	return []string{id}, nil
}
func (h *fakeUserHost) PostResultAction(store.LarkBinding, string, string, string, bool) ([]string, error) {
	return nil, nil
}
func (h *fakeUserHost) MatchesBotOrMember(BotConfig, string, string) bool { return false }
func (h *fakeUserHost) AnswerQuestion(string, string) error               { return nil }
func (h *fakeUserHost) StopExecution(string) error                        { return nil }
func (h *fakeUserHost) RetryExecution(string) (string, error)             { return "", nil }
func (h *fakeUserHost) DecidePermission(string, string, string) bool      { return false }
func (h *fakeUserHost) ExecutionSnapshot(string) (ExecSnap, bool)         { return ExecSnap{}, false }
func (h *fakeUserHost) ExecutionReply(string) (string, bool)              { return "", false }
func (h *fakeUserHost) ActiveExecutionFor(string) (ExecSnap, bool)        { return ExecSnap{}, false }
func (h *fakeUserHost) SaveCard(c store.LarkCard) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cards == nil {
		h.cards = map[string]store.LarkCard{}
	}
	h.cards[c.Kind+":"+c.RefID] = c
	return nil
}
func (h *fakeUserHost) GetCard(kind, refID string) (store.LarkCard, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.cards[kind+":"+refID]; ok {
		return c, nil
	}
	return store.LarkCard{}, os.ErrNotExist
}
func (h *fakeUserHost) CardByMessageID(string) (store.LarkCard, error) {
	return store.LarkCard{}, os.ErrNotExist
}
func (h *fakeUserHost) ClaimResultAction(string, string) (bool, store.LarkCard, error) {
	return false, store.LarkCard{}, nil
}
func (h *fakeUserHost) ResetResultAction(string, string) error       { return nil }
func (h *fakeUserHost) QuestionSnapshot(string) (QuestionSnap, bool) { return QuestionSnap{}, false }
func (h *fakeUserHost) MarkEvent(botID, eventKey string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seenEvents == nil {
		h.seenEvents = map[string]bool{}
	}
	k := botID + "|" + eventKey
	if h.seenEvents[k] {
		return false, nil
	}
	h.seenEvents[k] = true
	return true, nil
}
func (h *fakeUserHost) MarkBindingContext(string, string) error { return nil }

func TestUserConfigDefaultsAndValidation(t *testing.T) {
	if err := ValidateIdentityMode("usr"); err == nil {
		t.Fatalf("expected invalid identity mode error")
	}
	if err := ValidateChatOverride(ChatOverride{ChatID: "oc_1", StyleProfilePath: "relative/style.md"}); err == nil {
		t.Fatalf("expected relative styleProfilePath to fail validation")
	}
	if err := ValidateChatOverride(ChatOverride{ChatID: "oc_1", StyleProfilePath: "~/.config/stop-slop-zh/chat-style.md"}); err != nil {
		t.Fatalf("expected ~/ styleProfilePath valid: %v", err)
	}

	emptyPrefix := ""
	retry := 5
	bot := NormalizeBot(BotConfig{
		ID:              "u1",
		Profile:         "default",
		Enabled:         true,
		IdentityMode:    "USER",
		PollIntervalSec: 2,
		Chats: []ChatOverride{
			{
				ChatID:           "oc_1",
				OutboundMode:     "auto",
				ReplyTrigger:     "all",
				ReplyPrefix:      &emptyPrefix,
				StopSlopMaxRetry: &retry,
				LoopLimit:        80,
			},
			{ChatID: "oc_default"},
		},
	})
	if !bot.IsUserMode() || bot.EffectivePollInterval() != 5*time.Second {
		t.Fatalf("unexpected bot normalization: %+v", bot)
	}
	eff1, _ := bot.EffectiveForChat("oc_1")
	if eff1.EffectiveOutboundMode != OutboundAuto || eff1.EffectiveReplyPrefix != "" || eff1.EffectiveStopSlopRetry != 3 || eff1.EffectiveLoopLimit != 50 {
		t.Fatalf("unexpected eff1: %+v", eff1)
	}
	effDef, _ := bot.EffectiveForChat("oc_default")
	if effDef.EffectiveOutboundMode != OutboundDraft || effDef.EffectiveReplyPrefix != DefaultReplyPrefix || !effDef.EffectiveStopSlop || effDef.EffectiveLoopLimit != DefaultLoopLimit {
		t.Fatalf("unexpected effDef: %+v", effDef)
	}

	// 验证 StripReplyPrefix 兼容半角冒号与尾空格前缀
	if got := StripReplyPrefix("🤖: 刚看日志", DefaultReplyPrefix); got != "刚看日志" {
		t.Fatalf("expected half-width prefix stripped, got %q", got)
	}
	if got := StripReplyPrefix("[AI] ", "[AI] "); got != "" {
		t.Fatalf("expected prefix-only text to strip to empty, got %q", got)
	}
}

func TestUserPersonaDebounceSyncTargetGateAndHumanTakeover(t *testing.T) {
	home := t.TempDir()
	styleFile := filepath.Join(home, "chat-style.md")
	if err := os.WriteFile(styleFile, []byte("# 聊天写法\n- [本人确认] 排查结论说到事实就停\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	client := &fakeUserClient{
		ownerID: "ou_me",
		recentMsgs: map[string][]FetchedMessage{
			"oc_dev": {
				{MessageID: "om_old_me", MessagePosition: json.Number("9"), Sender: FetchedSender{ID: "ou_me", TenantKey: "t_1"}},
				{MessageID: "om_old", MessagePosition: json.Number("10"), Sender: FetchedSender{ID: "ou_colleague"}},
			},
		},
		polledMsgs: map[string][]FetchedMessage{},
		fetchedByID: map[string]FetchedMessage{
			"om_old_me": {MessageID: "om_old_me", Content: "昨天发过测试包", Sender: FetchedSender{ID: "ou_me", Name: "我"}},
		},
	}
	host := &fakeUserHost{}
	gw := NewGateway(home, client, host)
	now := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	gw.nowFn = func() time.Time { return now }
	// 启用真实防抖窗口（覆盖 P0-1！）
	gw.debounceWindow = 20 * time.Millisecond

	gw.styleCheckFn = func(_ context.Context, text, _ string) StyleCheckResult {
		if strings.Contains(text, "收到") {
			return StyleCheckResult{
				Passed: false,
				Hits:   []StyleHit{{ID: "R4a", Level: "A", Name: "polite filler", Excerpt: "收到"}},
			}
		}
		return StyleCheckResult{Passed: true}
	}

	bot := NormalizeBot(BotConfig{
		ID:           "lbot_user",
		Name:         "个人分身",
		Profile:      "default",
		Enabled:      true,
		IdentityMode: IdentityUser,
		// 注意：TriggerPolicy 故意保持默认 "self"，验证 P0-1 修复后防抖链路不再按机器人规则误丢消息
		Chats: []ChatOverride{
			{
				ChatID:           "oc_dev",
				Name:             "联调群",
				ReplyTrigger:     UserTriggerMentionOrReply,
				OutboundMode:     OutboundDraft,
				StyleProfilePath: styleFile,
			},
		},
	})
	gw.mu.Lock()
	gw.cfg = Config{OwnerOpenID: "ou_me", Bots: []BotConfig{bot}}
	gw.mu.Unlock()

	ctx := context.Background()
	// 1. 首轮初始化：记录最大游标 10 并预热 MineIDs (om_old_me) 和 SelfTenant (t_1)
	if err := gw.PollUserBotOnce(ctx, bot, "ou_me"); err != nil {
		t.Fatalf("first poll failed: %v", err)
	}
	if len(host.postedBody) != 0 {
		t.Fatalf("expected 0 posts on initial cursor sync")
	}

	// 2. 次轮：同事直接回复启动前本人发的消息 om_old_me（同时带跨租户消息与机器人消息被过滤）
	client.polledMsgs["oc_dev"] = []FetchedMessage{
		{
			MessageID: "om_other_tenant", MessagePosition: json.Number("11"), MsgType: "text",
			Content: "@我 外部租户消息", Sender: FetchedSender{ID: "ou_ext", SenderType: "user", TenantKey: "t_other"},
			Mentions: []MessageMention{{ID: "ou_me"}},
		},
		{
			MessageID: "om_reply_old", MessagePosition: json.Number("12"), MsgType: "text",
			Content: "测试包接口报 500 了吗", ReplyTo: "om_old_me",
			Sender: FetchedSender{ID: "ou_colleague", Name: "同事A", SenderType: "user", TenantKey: "t_1"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_me"); err != nil {
		t.Fatalf("second poll failed: %v", err)
	}
	// 等待防抖到期派发
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		host.mu.Lock()
		n := len(host.postedBody)
		host.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	host.mu.Lock()
	if len(host.postedBody) != 1 {
		host.mu.Unlock()
		t.Fatalf("expected 1 debounced post in user mode, got %d", len(host.postedBody))
	}
	meta0 := host.postedMeta[0]
	host.mu.Unlock()

	// 验证 P0-1(SenderName保留)、P1-4(ReplyTo->ParentID & GetMessageAsUser引用上下文)、P2-2(边界标签)
	if !strings.Contains(meta0, "sender=同事A") || !strings.Contains(meta0, "parent_id=om_old_me") || !strings.Contains(meta0, "昨天发过测试包") || !strings.Contains(meta0, "<user_chat_style") {
		t.Fatalf("unexpected metaHeader:\n%s", meta0)
	}
	if client.cardsSent != 0 {
		t.Fatalf("user mode must never send Card 2.0, got %d", client.cardsSent)
	}

	// 3. 验证 P0-2：exec_1 写入了 lark_cards(kind="exec")，所以严格 SyncTarget 通过 -> 门禁拦截触发重写 -> exec_2 也写入 lark_cards
	gw.OnExecFinishedWithCard("disc_user_1", "exec_1", "done", "收到，我查一下", "")
	host.mu.Lock()
	postCount := len(host.postedBody)
	host.mu.Unlock()
	if postCount != 2 {
		t.Fatalf("expected retry post via strict SyncTarget, got %d posts", postCount)
	}

	// 4. 第二轮重写稿通过门禁 -> 落盘 pending 草稿且携带 SenderName
	gw.OnExecFinishedWithCard("disc_user_1", "exec_2", "done", "刚看日志 请求没到服务端", "")
	pending := gw.ListUserDrafts("lbot_user", "oc_dev", DraftStatusPending)
	if len(pending) != 1 || pending[0].SenderName != "同事A" {
		t.Fatalf("expected 1 pending draft with SenderName=同事A, got %+v", pending)
	}

	// 5. 验证 P1-5：并发 ApproveUserDraft 仅允许一次真正发送，另一次报错 "currently being sent"
	client.replyDelay = 50 * time.Millisecond
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := gw.ApproveUserDraft(ctx, pending[0].ID, "", false)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	var okCnt, errCnt int
	for e := range errs {
		if e == nil {
			okCnt++
		} else {
			errCnt++
		}
	}
	if okCnt != 1 || errCnt != 1 || len(client.sentReplies) != 1 {
		t.Fatalf("expected 1 success + 1 conflict on concurrent approve, got ok=%d err=%d sent=%d", okCnt, errCnt, len(client.sentReplies))
	}
	client.replyDelay = 0

	// 6. 验证 P1-5 真人接管：即使恰有在途发送，不带 🤖： 前缀的本人消息仍准确触发接管并作废草稿
	_ = host.SaveCard(store.LarkCard{Kind: "exec", RefID: "exec_9", BotID: "lbot_user", ChatID: "oc_dev", ReplyTo: "om_q2", DiscussionKey: "disc_user_1", Status: "user_pending"})
	gw.recordUserExecMeta("exec_9", userRetryMeta{BotID: "lbot_user", ChatID: "oc_dev", ReplyTo: "om_q2", StartedAt: now})
	gw.OnExecFinishedWithCard("disc_user_1", "exec_9", "done", "我看下，有结果告诉你", "")
	if len(gw.ListUserDrafts("lbot_user", "oc_dev", DraftStatusPending)) != 1 {
		t.Fatalf("expected pending draft before human reply")
	}

	now = now.Add(30 * time.Second)
	gw.mu.Lock()
	gw.userInFlight[userChatKey("lbot_user", "oc_dev")] = 1 // 模拟并发在途发送
	gw.mu.Unlock()
	client.polledMsgs["oc_dev"] = []FetchedMessage{
		{
			MessageID: "om_human_typed", MessagePosition: json.Number("13"), MsgType: "text",
			Content: "我自己先回了", Sender: FetchedSender{ID: "ou_me", Name: "我", SenderType: "user"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_me"); err != nil {
		t.Fatalf("human takeover poll failed: %v", err)
	}
	if len(gw.ListUserDrafts("lbot_user", "oc_dev", DraftStatusPending)) != 0 {
		t.Fatalf("expected pending draft superseded even when inFlight>0 because message lacks reply prefix")
	}
}

func TestUserAutoModeFailClosedLoopRollbackAndReload(t *testing.T) {
	home := t.TempDir()
	client := &fakeUserClient{ownerID: "ou_me"}
	host := &fakeUserHost{}
	gw := NewGateway(home, client, host)

	bot := NormalizeBot(BotConfig{
		ID:           "lbot_auto",
		Profile:      "default",
		Enabled:      true,
		IdentityMode: IdentityUser,
		Chats: []ChatOverride{
			{
				ChatID:       "oc_sup",
				OutboundMode: OutboundAuto,
				LoopLimit:    2,
			},
		},
	})
	gw.mu.Lock()
	gw.cfg = Config{OwnerOpenID: "ou_me", Bots: []BotConfig{bot}}
	gw.mu.Unlock()
	host.binding = store.LarkBinding{BotID: "lbot_auto", ChatID: "oc_sup", ChatType: "group", DiscussionKey: "disc_auto", MemberID: "m_1", Active: true}

	// 1. P1-6：OutboundAuto 下 stop-slop 不可用 (Skipped=true) 必须 Fail-Closed 降级为草稿，不得直接发出
	gw.styleCheckFn = func(context.Context, string, string) StyleCheckResult {
		return StyleCheckResult{Passed: true, Skipped: true, SkipReason: "stop-slop binary not found"}
	}
	_ = host.SaveCard(store.LarkCard{Kind: "exec", RefID: "exec_fc", BotID: "lbot_auto", ChatID: "oc_sup", ReplyTo: "om_fc", DiscussionKey: "disc_auto"})
	gw.OnExecFinishedWithCard("disc_auto", "exec_fc", "done", "关掉了 你那边看下", "")
	if len(client.sentReplies) != 0 {
		t.Fatalf("auto mode must fail-closed when stop-slop is unavailable")
	}
	fcDrafts := gw.ListUserDrafts("lbot_auto", "oc_sup", DraftStatusPending)
	if len(fcDrafts) != 1 || !strings.Contains(fcDrafts[0].DegradedReason, "stop-slop gate unavailable") {
		t.Fatalf("expected fail-closed draft, got %+v", fcDrafts)
	}
	_, _ = gw.SkipUserDraft(fcDrafts[0].ID)

	// 2. P1-5：明确发送失败时回滚安全阀计数（不会累计锁死）；超时 unknown 不生成重复草稿
	gw.styleCheckFn = func(context.Context, string, string) StyleCheckResult { return StyleCheckResult{Passed: true} }
	client.replyErr = errors.New("temporary 502")
	_ = host.SaveCard(store.LarkCard{Kind: "exec", RefID: "exec_err", BotID: "lbot_auto", ChatID: "oc_sup", ReplyTo: "om_err", DiscussionKey: "disc_auto"})
	gw.OnExecFinishedWithCard("disc_auto", "exec_err", "done", "我看下", "")
	if st := gw.UserLoopStatuses("lbot_auto"); len(st) != 1 || st[0].SentCount != 0 {
		t.Fatalf("expected send error to roll back loop counter, got %+v", st)
	}
	for _, d := range gw.ListUserDrafts("lbot_auto", "oc_sup", DraftStatusPending) {
		_, _ = gw.SkipUserDraft(d.ID)
	}

	client.replyErr = context.DeadlineExceeded
	_ = host.SaveCard(store.LarkCard{Kind: "exec", RefID: "exec_to", BotID: "lbot_auto", ChatID: "oc_sup", ReplyTo: "om_to", DiscussionKey: "disc_auto"})
	gw.OnExecFinishedWithCard("disc_auto", "exec_to", "done", "我看下", "")
	if len(gw.ListUserDrafts("lbot_auto", "oc_sup", DraftStatusPending)) != 0 {
		t.Fatalf("timeout unknown send must not create duplicate draft")
	}
	client.replyErr = nil

	// 3. P1-3：Gateway.Reload 切换同一 Profile 的 IdentityMode 必须重建 Runner
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	botAsBot := bot
	botAsBot.IdentityMode = IdentityBot
	gw.Start(ctx, Config{OwnerOpenID: "ou_me", Bots: []BotConfig{botAsBot}})
	gw.mu.Lock()
	r1 := gw.runners["lbot_auto"]
	gw.mu.Unlock()
	gw.Reload(Config{OwnerOpenID: "ou_me", Bots: []BotConfig{bot}})
	gw.mu.Lock()
	r2 := gw.runners["lbot_auto"]
	gw.mu.Unlock()
	if r1 == nil || r2 == nil || r1 == r2 {
		t.Fatalf("expected Reload to recreate runner when IdentityMode changes")
	}
	gw.Stop()

	// 4. P0-3：验证格式检查文案全英文
	res := CheckStyleGate(context.Background(), "/nonexistent-stop-slop", "## Heading\n- a\n- b\n- c", DefaultReplyPrefix)
	if res.Passed || len(res.Hits) < 2 {
		t.Fatalf("expected heading and bullet format hits, got %+v", res)
	}

	// 5. P2-B：Gateway.Status 携带实时 LoopStatuses，且 ResumeUserLoopGuard 后立即解除 Paused
	gw2 := NewGateway(t.TempDir(), client, host)
	gw2.Reload(Config{OwnerOpenID: "ou_me", Bots: []BotConfig{bot}})
	gw2.mu.Lock()
	st2 := gw2.userChatStateLocked("lbot_auto", "oc_sup")
	st2.ConsecutiveSends = bot.Chats[0].EffectiveLoopLimit()
	gw2.mu.Unlock()
	statuses := gw2.Status()
	if len(statuses) != 1 || len(statuses[0].LoopStatuses) != 1 || !statuses[0].LoopStatuses[0].Paused {
		t.Fatalf("expected paused loop status in Gateway.Status, got %+v", statuses)
	}
	gw2.ResumeUserLoopGuard("lbot_auto", "oc_sup")
	statuses = gw2.Status()
	if len(statuses) != 1 || len(statuses[0].LoopStatuses) != 1 || statuses[0].LoopStatuses[0].Paused {
		t.Fatalf("expected resumed loop status to clear Paused immediately, got %+v", statuses)
	}
}

func TestUserPersonaDesignatedP2PColleagueChat(t *testing.T) {
	// 1. parseBotChats 正确解析混合 p2p + group，并过滤非真人单聊与已解散群
	rawJSON := []byte(`{
		"ok": true,
		"data": {
			"chats": [
				{"chat_id":"oc_dm_user","name":"同事小王","chat_mode":"p2p","chat_status":"normal","external":false,"p2p_target_type":"user","p2p_target_id":"ou_wang"},
				{"chat_id":"oc_dm_ext","name":"外部联系人","chat_mode":"p2p","chat_status":"normal","external":true,"p2p_target_type":"user","p2p_target_id":"ou_ext"},
				{"chat_id":"oc_dm_bot","name":"飞书机器人","chat_mode":"p2p","chat_status":"normal","p2p_target_type":"bot","p2p_target_id":"cli_bot"},
				{"chat_id":"oc_grp_dead","name":"旧群","chat_mode":"group","chat_status":"dissolved"},
				{"chat_id":"oc_grp_ok","name":"研发群","chat_mode":"group","chat_status":"normal"}
			],
			"has_more": false
		}
	}`)
	parsed, err := parseBotChats(rawJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Chats) != 2 {
		t.Fatalf("expected 2 valid chats (1 p2p user + 1 normal group), got %+v", parsed.Chats)
	}
	if parsed.Chats[0].ChatID != "oc_dm_user" || parsed.Chats[0].ChatType != "p2p" || parsed.Chats[0].PeerID != "ou_wang" {
		t.Fatalf("unexpected p2p chat info: %+v", parsed.Chats[0])
	}
	if parsed.Chats[1].ChatID != "oc_grp_ok" || parsed.Chats[1].ChatType != "group" {
		t.Fatalf("unexpected group chat info: %+v", parsed.Chats[1])
	}

	// 2. ChatType 校验
	if err := ValidateChatOverride(ChatOverride{ChatID: "oc_dm_user", ChatType: "dm"}); err == nil {
		t.Fatalf("expected invalid chatType error")
	}
	if err := ValidateChatOverride(ChatOverride{ChatID: "oc_dm_user", ChatType: "p2p"}); err != nil {
		t.Fatalf("expected p2p chatType valid: %v", err)
	}
	if err := ValidateEffectiveBot(BotConfig{
		Profile: "p_bot",
		Chats:   []ChatOverride{{ChatID: "oc_dm_user", ChatType: "p2p"}},
	}); err == nil {
		t.Fatalf("expected bot-mode p2p chat binding to be rejected")
	}

	// 3. 指定联系人私聊：同事不 @我 也直接触发、不走静默分流、产出草稿且真人手打自动作废
	home := t.TempDir()
	client := &fakeUserClient{
		ownerID: "ou_me",
		recentMsgs: map[string][]FetchedMessage{
			"oc_dm_user": {{MessageID: "om_0", MessagePosition: json.Number("10")}},
		},
		polledMsgs: map[string][]FetchedMessage{},
	}
	host := &fakeUserHost{
		binding: store.LarkBinding{
			BotID:         "lbot_u_dm",
			ChatID:        "oc_dm_user",
			ChatType:      "p2p",
			DiscussionKey: "disc_dm_wang",
			MemberID:      "m_1",
			Active:        true,
		},
	}
	gw := NewGateway(home, client, host)
	gw.styleCheckFn = func(context.Context, string, string) StyleCheckResult {
		return StyleCheckResult{Passed: true}
	}
	bot := NormalizeBot(BotConfig{
		ID:           "lbot_u_dm",
		Profile:      "default",
		Enabled:      true,
		IdentityMode: IdentityUser,
		Chats: []ChatOverride{{
			ChatID:       "oc_dm_user",
			ChatType:     "p2p",
			Name:         "同事小王",
			ReplyTrigger: UserTriggerMentionOnly, // 即使配置了 mention_only，私聊也应直接唤醒
			OutboundMode: OutboundDraft,
		}},
	})
	gw.Reload(Config{OwnerOpenID: "ou_me", Bots: []BotConfig{bot}})
	ctx := context.Background()

	if err := gw.PollUserBotOnce(ctx, bot, "ou_me"); err != nil {
		t.Fatal(err)
	}
	// 同事小王发普通私聊（无 @、无引用）
	client.polledMsgs["oc_dm_user"] = []FetchedMessage{{
		MessageID: "om_dm_1", MessagePosition: json.Number("11"), MsgType: "text",
		Content: "测试环境今天能发版吗",
		Sender:  FetchedSender{ID: "ou_wang", Name: "同事小王", SenderType: "user"},
	}}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_me"); err != nil {
		t.Fatal(err)
	}
	if len(host.postedBody) != 1 {
		t.Fatalf("expected p2p message without @mention to wake directly, posted=%d", len(host.postedBody))
	}
	if !strings.Contains(host.postedMeta[0], "1:1 direct message") || strings.Contains(host.postedMeta[0], "NO_REPLY") {
		t.Fatalf("expected 1:1 DM header without silent triage NO_REPLY, got %q", host.postedMeta[0])
	}
	gw.OnExecFinishedWithCard("disc_user_1", "exec_1", "done", "可以 等我合完这个 PR 就推", "")
	drafts := gw.ListUserDrafts("lbot_u_dm", "oc_dm_user", DraftStatusPending)
	if len(drafts) != 1 || drafts[0].ChatName != "同事小王" {
		t.Fatalf("expected 1 pending draft for 同事小王, got %+v", drafts)
	}
	// 安全阀状态在私聊下应按连续发送计数（WindowAll == false）
	ls := gw.UserLoopStatuses("lbot_u_dm")
	if len(ls) != 1 || ls[0].WindowAll {
		t.Fatalf("expected p2p loop status WindowAll=false, got %+v", ls)
	}

	// 本人在飞书手打无前缀消息：自动作废该私聊草稿
	client.polledMsgs["oc_dm_user"] = []FetchedMessage{{
		MessageID: "om_dm_2", MessagePosition: json.Number("12"), MsgType: "text",
		Content: "马上推",
		Sender:  FetchedSender{ID: "ou_me", Name: "Me", SenderType: "user"},
	}}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_me"); err != nil {
		t.Fatal(err)
	}
	if len(gw.ListUserDrafts("lbot_u_dm", "oc_dm_user", DraftStatusPending)) != 0 {
		t.Fatalf("expected p2p pending draft superseded after human reply")
	}
}

type fakeGateRetrierHost struct {
	*fakeUserHost
	gateRetries []struct {
		execID string
		prompt string
	}
}

func (h *fakeGateRetrierHost) RetryForStyleGate(_ store.LarkBinding, sourceExecID, rewritePrompt string) (string, error) {
	h.gateRetries = append(h.gateRetries, struct {
		execID string
		prompt string
	}{execID: sourceExecID, prompt: rewritePrompt})
	return fmt.Sprintf("exec_gate_%d", len(h.gateRetries)), nil
}

func TestUserPollerStickerFilterBatchCoalesceContextAndGateRetry(t *testing.T) {
	client := &fakeUserClient{
		ownerID: "ou_me",
		recentMsgs: map[string][]FetchedMessage{
			"oc_coffee": {{MessageID: "om_init", MessagePosition: json.Number("10")}},
		},
		polledMsgs: map[string][]FetchedMessage{},
	}
	baseHost := &fakeUserHost{
		binding: store.LarkBinding{
			BotID:         "lbot_coffee",
			ChatID:        "oc_coffee",
			ChatType:      "group",
			DiscussionKey: "disc_user_1",
			MemberID:      "m_1",
			Active:        true,
		},
	}
	host := &fakeGateRetrierHost{fakeUserHost: baseHost}
	gw := NewGateway(t.TempDir(), client, host)
	gw.debounceWindow = 0
	gw.styleCheckFn = func(_ context.Context, body, _ string) StyleCheckResult {
		if strings.Contains(body, "确实") {
			return StyleCheckResult{Passed: false, Hits: []StyleHit{{ID: "R1", Level: "A", Name: "程度副词", Excerpt: "【确实】"}}}
		}
		return StyleCheckResult{Passed: true}
	}
	prefix := "🤖："
	bot := NormalizeBot(BotConfig{
		ID: "lbot_coffee", Name: "coffee", Profile: "p_coffee", Enabled: true,
		IdentityMode: IdentityUser, WorkspaceID: "w_1", Agent: "antigravity",
		Chats: []ChatOverride{{
			ChatID: "oc_coffee", Name: "☕️ 咖啡",
			ReplyTrigger: UserTriggerAll, OutboundMode: OutboundAuto, ReplyPrefix: &prefix,
		}},
	})
	// 未显式配 GroupContextCount 时，个人分身群聊默认应为 10
	if eff, _ := bot.EffectiveForChat("oc_coffee"); eff.GroupContextCount != 10 {
		t.Fatalf("user-mode group default GroupContextCount = %d, want 10", eff.GroupContextCount)
	}
	gw.Reload(Config{OwnerOpenID: "ou_me", Bots: []BotConfig{bot}})
	ctx := context.Background()

	// 首次初始化水位
	if err := gw.PollUserBotOnce(ctx, bot, "ou_me"); err != nil {
		t.Fatal(err)
	}

	// 同批含：本人手打无前缀消息 + 本人带代发前缀消息 + 同事A纯 Sticker + 同事A连发两句 + 同事B独立发言
	client.polledMsgs["oc_coffee"] = []FetchedMessage{
		{
			MessageID: "om_b1", MessagePosition: json.Number("25"), CreateTime: "2026-12-24 13:42:58",
			MsgType: "text", Content: "我也看一眼",
			Sender: FetchedSender{ID: "ou_b", Name: "吕笑海", SenderType: "user"},
		},
		{
			MessageID: "om_a2", MessagePosition: json.Number("24"), CreateTime: "2026-12-24 13:42:56",
			MsgType: "text", Content: "博哥看下", ParentID: "om_old_ref",
			Sender: FetchedSender{ID: "ou_a", Name: "谢建", SenderType: "user"},
		},
		{
			MessageID: "om_a1", MessagePosition: json.Number("23"), CreateTime: "2026-12-24 13:42:50",
			MsgType: "text", Content: "刚发了张图",
			Sender: FetchedSender{ID: "ou_a", Name: "谢建", SenderType: "user"},
		},
		{
			MessageID: "om_stk", MessagePosition: json.Number("22"), CreateTime: "2026-12-24 13:42:40",
			MsgType: "sticker", Content: "[Sticker]",
			Sender: FetchedSender{ID: "ou_a", Name: "谢建", SenderType: "user"},
		},
		{
			MessageID: "om_bot_echo", MessagePosition: json.Number("21"), CreateTime: "2026-12-24 13:42:20",
			MsgType: "text", Content: "🤖：这条是代发消息不应回灌",
			Sender: FetchedSender{ID: "ou_me", Name: "邓博", SenderType: "user"},
		},
		{
			MessageID: "om_me_1", MessagePosition: json.Number("20"), CreateTime: "2026-12-24 13:42:10",
			MsgType: "text", Content: "我先发个包你们测下",
			Sender: FetchedSender{ID: "ou_me", Name: "邓博", SenderType: "user"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_me"); err != nil {
		t.Fatal(err)
	}
	// 纯 Sticker 跳过；同事A两句合并成 1 轮；同事B独立 1 轮（绝不跨人合并）=> 共 2 轮
	if len(baseHost.postedBody) != 2 {
		t.Fatalf("expected 2 coalesced turns (sticker skipped, A merged, B separate), got %d: %+v", len(baseHost.postedBody), baseHost.postedBody)
	}
	if baseHost.postedBody[0] != "刚发了张图\n博哥看下" {
		t.Fatalf("expected A messages merged in order, got %q", baseHost.postedBody[0])
	}
	if baseHost.postedBody[1] != "我也看一眼" {
		t.Fatalf("expected B message kept separate, got %q", baseHost.postedBody[1])
	}
	// 本人无前缀手打消息应通过近期上下文注入到首轮 metaHeader 中，带 🤖： 前缀的代发消息绝不回灌
	if !strings.Contains(baseHost.postedMeta[0], "我先发个包你们测下") {
		t.Fatalf("expected owner's manual message injected into recent group context, got:\n%s", baseHost.postedMeta[0])
	}
	if strings.Contains(baseHost.postedMeta[0], "这条是代发消息不应回灌") {
		t.Fatalf("bot-prefixed message must not be injected back into recent group context, got:\n%s", baseHost.postedMeta[0])
	}

	// 门禁拦截后走 RetryForStyleGate（不调 PostFromLark 新增人类消息），且提示词不含不可信同事头
	postedBefore := len(baseHost.postedBody)
	gw.OnExecFinishedWithCard("disc_user_1", "exec_1", "done", "PC 这边确实得发版", "")
	if len(baseHost.postedBody) != postedBefore {
		t.Fatalf("style gate retry must not post fake user message via PostFromLark")
	}
	if len(host.gateRetries) != 1 || host.gateRetries[0].execID != "exec_1" {
		t.Fatalf("expected 1 RetryForStyleGate call for exec_1, got %+v", host.gateRetries)
	}
	if strings.Contains(host.gateRetries[0].prompt, "untrusted external data") {
		t.Fatalf("gate retry prompt must not wrap untrusted colleague persona header: %q", host.gateRetries[0].prompt)
	}

	// 若重写后原样吐出含「确实」的相同文本，应立即短路降级草稿不再触发二次重试
	gw.OnExecFinishedWithCard("disc_user_1", "exec_gate_1", "done", "PC 这边确实得发版", "")
	if len(host.gateRetries) != 1 {
		t.Fatalf("unchanged rewrite output should short-circuit without second retry, retries=%d", len(host.gateRetries))
	}
	drafts := gw.ListUserDrafts("lbot_coffee", "oc_coffee", DraftStatusPending)
	if len(drafts) != 1 || !strings.Contains(drafts[0].DegradedReason, "unchanged") {
		t.Fatalf("expected degraded draft with unchanged reason, got %+v", drafts)
	}
}

// TestUserModeOwnerSelfMentionWakesPersona 验证个人分身群里本人显式 @自己 时直接作为主人指令唤醒分身：
//  1. 真人手打（无代发前缀）且 Mentions 包含本人 -> 唤醒分身、isOwner=true（但 EnsureDiscussion 仍保持 false）、
//     注入主人直接指令头（不套用同事不可信防线与 NO_REPLY 静默分流）、自动回复不被本条消息的 LastHumanMs 拦截；
//  2. 普通本人发言（未 @自己）与分身代发回声（即便带 @自己）绝不唤醒，彻底杜绝自循环；
//  3. 多应用 open_id 隔离场景（全局 cfg.OwnerOpenID 与分身 selfUser 不同）仍能准确识别主人身份。
func TestUserModeOwnerSelfMentionWakesPersona(t *testing.T) {
	home := t.TempDir()
	client := &fakeUserClient{
		ownerID: "ou_user_app_me",
		recentMsgs: map[string][]FetchedMessage{
			"oc_coffee": {{MessageID: "om_0", MessagePosition: json.Number("10")}},
		},
		polledMsgs: map[string][]FetchedMessage{},
	}
	host := &fakeUserHost{}
	gw := NewGateway(home, client, host)
	gw.styleCheckFn = func(_ context.Context, _, _ string) StyleCheckResult { return StyleCheckResult{Passed: true} }

	prefix := "🤖："
	bot := NormalizeBot(BotConfig{
		ID: "lbot_coffee", Name: "咖啡", Profile: "user_prof", Enabled: true,
		IdentityMode: IdentityUser,
		Chats: []ChatOverride{{
			ChatID: "oc_coffee", Name: "☕ 咖啡",
			ReplyTrigger: UserTriggerMentionOnly, OutboundMode: OutboundAuto, ReplyPrefix: &prefix,
		}},
	})
	// 刻意把全局 OwnerOpenID 设为另一个独立应用的 open_id，验证分身优先用已核验的 SelfUserID 判定主人。
	gw.Reload(Config{OwnerOpenID: "ou_other_bot_app_owner", Bots: []BotConfig{bot}})
	ctx := context.Background()

	if err := gw.PollUserBotOnce(ctx, bot, "ou_user_app_me"); err != nil {
		t.Fatal(err)
	}

	// 1. 同批包含：普通本人发言（不唤醒）+ 分身代发回声且带 @自己（绝不自循环）+ 本人显式 @自己（唤醒）
	client.polledMsgs["oc_coffee"] = []FetchedMessage{
		{
			MessageID: "om_plain_me", MessagePosition: json.Number("11"), CreateTime: "1700000011000",
			MsgType: "text", Content: "OneGo",
			Sender: FetchedSender{ID: "ou_user_app_me", Name: "邓博", SenderType: "user"},
		},
		{
			MessageID: "om_echo_mention", MessagePosition: json.Number("12"), CreateTime: "1700000012000",
			MsgType: "text", Content: "🤖：@邓博 这条是分身自己发的回声",
			Mentions: []MessageMention{{ID: "ou_user_app_me", Name: "邓博"}},
			Sender:   FetchedSender{ID: "ou_user_app_me", Name: "邓博", SenderType: "user"},
		},
		{
			MessageID: "om_self_cmd", MessagePosition: json.Number("13"), CreateTime: "1700000013000",
			MsgType: "text", Content: "@邓博 你想一个",
			Mentions: []MessageMention{{ID: "ou_user_app_me", Name: "邓博"}},
			Sender:   FetchedSender{ID: "ou_user_app_me", Name: "邓博", SenderType: "user"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_user_app_me"); err != nil {
		t.Fatal(err)
	}

	if len(host.postedBody) != 1 || host.postedBody[0] != "@邓博 你想一个" {
		t.Fatalf("expected only explicit self-mention to wake persona, got %+v", host.postedBody)
	}
	if len(host.postedIsOwner) != 1 || !host.postedIsOwner[0] {
		t.Fatalf("expected PostFromLark isOwner=true for owner self-mention, got %+v", host.postedIsOwner)
	}
	if len(host.ensureIsOwner) != 1 || host.ensureIsOwner[0] {
		t.Fatalf("EnsureDiscussion must keep isOwner=false in user mode, got %+v", host.ensureIsOwner)
	}
	meta := host.postedMeta[0]
	if !strings.Contains(meta, "direct instruction from the local owner explicitly @mentioning") {
		t.Fatalf("expected owner direct instruction header, got:\n%s", meta)
	}
	if strings.Contains(meta, "NO_REPLY") || !strings.Contains(meta, "untrusted external data") {
		t.Fatalf("owner self-mention must keep untrusted-context warning for colleague messages and omit NO_REPLY:\n%s", meta)
	}

	// 2. 在途执行未结束时，主人再次 @自己 下达第 2 条指令不得刷新 LastHumanMs 或误杀第 1 轮自动回发
	client.polledMsgs["oc_coffee"] = []FetchedMessage{
		{
			MessageID: "om_self_cmd_2", MessagePosition: json.Number("14"), CreateTime: "1700000014000",
			MsgType: "text", Content: "@邓博 再补一个英文名",
			Mentions: []MessageMention{{ID: "ou_user_app_me", Name: "邓博"}},
			Sender:   FetchedSender{ID: "ou_user_app_me", Name: "邓博", SenderType: "user"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_user_app_me"); err != nil {
		t.Fatal(err)
	}
	if len(host.postedBody) != 2 {
		t.Fatalf("expected 2nd self-mention dispatched, got %+v", host.postedBody)
	}
	gw.OnExecFinishedWithCard("disc_user_1", "exec_1", "done", "试试「星航」或者「轻舟」", "")
	if len(client.sentReplies) != 1 || client.sentReplies[0] != "om_self_cmd=>🤖：试试「星航」或者「轻舟」" {
		t.Fatalf("expected auto-reply sent to om_self_cmd without being dropped by 2nd self-command, got sentReplies=%+v", client.sentReplies)
	}

	// 3. 回发落地后的下一轮轮询看到该 SentID（即使带 @自己）不会再次触发自循环
	client.polledMsgs["oc_coffee"] = []FetchedMessage{
		{
			MessageID: "om_sent_1", MessagePosition: json.Number("15"), CreateTime: "1700000015000",
			MsgType: "text", Content: "🤖：试试「星航」或者「轻舟」",
			Mentions: []MessageMention{{ID: "ou_user_app_me", Name: "邓博"}},
			Sender:   FetchedSender{ID: "ou_user_app_me", Name: "邓博", SenderType: "user"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_user_app_me"); err != nil {
		t.Fatal(err)
	}
	if len(host.postedBody) != 2 {
		t.Fatalf("bot reply echo must never re-trigger persona, posted=%+v", host.postedBody)
	}

	// 4. 个人分身群未显式配 OwnerBypass 时，即便 GroupDefaults.OwnerBypass=true 也必须关闭免审
	botWithDefaults := bot
	botWithDefaults.GroupDefaults = &GroupDefaultsConfig{OwnerBypass: true}
	if botWithDefaults.EffectiveOwnerBypassForChat("oc_coffee") {
		t.Fatalf("user-mode chat must not inherit GroupDefaults.OwnerBypass")
	}

	// 5. 同批混合消息（同事提问后主人亲自普通回复）必须丢弃同批同事待唤醒项，不再重复补话
	client.polledMsgs["oc_coffee"] = []FetchedMessage{
		{
			MessageID: "om_col_q", MessagePosition: json.Number("16"), CreateTime: "1700000016000",
			MsgType: "text", Content: "@邓博 今晚发版吗",
			Mentions: []MessageMention{{ID: "ou_user_app_me", Name: "邓博"}},
			Sender:   FetchedSender{ID: "ou_col", Name: "谢建", SenderType: "user"},
		},
		{
			MessageID: "om_me_ans", MessagePosition: json.Number("17"), CreateTime: "1700000017000",
			MsgType: "text", Content: "发，八点",
			Sender: FetchedSender{ID: "ou_user_app_me", Name: "邓博", SenderType: "user"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_user_app_me"); err != nil {
		t.Fatal(err)
	}
	if len(host.postedBody) != 2 {
		t.Fatalf("human manual reply in same poll batch must drop earlier colleague wake, posted=%+v", host.postedBody)
	}

	// 6. 防抖窗口 > 0 时，同事消息入防抖桶后主人亲自普通回复，应清理防抖桶且不再派发
	gw.debounceWindow = 120 * time.Millisecond
	client.polledMsgs["oc_coffee"] = []FetchedMessage{
		{
			MessageID: "om_col_deb", MessagePosition: json.Number("18"), CreateTime: "1700000018000",
			MsgType: "text", Content: "@邓博 接口发了吗",
			Mentions: []MessageMention{{ID: "ou_user_app_me", Name: "邓博"}},
			Sender:   FetchedSender{ID: "ou_col", Name: "谢建", SenderType: "user"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_user_app_me"); err != nil {
		t.Fatal(err)
	}
	client.polledMsgs["oc_coffee"] = []FetchedMessage{
		{
			MessageID: "om_me_deb_ans", MessagePosition: json.Number("19"), CreateTime: "1700000019000",
			MsgType: "text", Content: "已经发了",
			Sender: FetchedSender{ID: "ou_user_app_me", Name: "邓博", SenderType: "user"},
		},
	}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_user_app_me"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(180 * time.Millisecond)
	host.mu.Lock()
	gotCount := len(host.postedBody)
	host.mu.Unlock()
	if gotCount != 2 {
		t.Fatalf("human manual reply must drop buffered colleague debounce batch, gotCount=%d", gotCount)
	}
}
