package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"posse/internal/store"
)

const (
	DraftStatusPending    = "pending"
	DraftStatusSent       = "sent"
	DraftStatusSkipped    = "skipped"
	DraftStatusSuperseded = "superseded"

	userStateFileName       = "lark-user-state.json"
	userDraftsFileName      = "lark-user-drafts.json"
	userUnknownSendGuardTTL = 90 * time.Second
	userAllLoopWindow       = time.Hour
	userRetryMetaTTL        = 2 * time.Hour
	maxUserRetryEntries     = 512
	maxTrackedUserMsgIDs    = 200
	maxPersistedDrafts      = 100
)

// UserDraft 表示个人飞书分身生成的待审核/历史回复草稿。
type UserDraft struct {
	ID             string     `json:"id"`
	BotID          string     `json:"botId"`
	Profile        string     `json:"profile"`
	ChatID         string     `json:"chatId"`
	ChatName       string     `json:"chatName,omitempty"`
	DiscussionKey  string     `json:"discussionKey,omitempty"`
	ExecID         string     `json:"execId,omitempty"`
	ReplyTo        string     `json:"replyTo,omitempty"`
	InThread       bool       `json:"inThread,omitempty"`
	Topic          string     `json:"topic,omitempty"`
	SenderName     string     `json:"senderName,omitempty"`
	SourceText     string     `json:"sourceText,omitempty"`
	DraftText      string     `json:"draftText"`
	Prefix         string     `json:"prefix"`
	Status         string     `json:"status"` // pending | sent | skipped | superseded
	DegradedReason string     `json:"degradedReason,omitempty"`
	StyleHits      []StyleHit `json:"styleHits,omitempty"`
	Edited         bool       `json:"edited,omitempty"`
	FinalText      string     `json:"finalText,omitempty"`
	SentMessageID  string     `json:"sentMessageId,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
}

// UserLoopStatus 报告某个个人分身群的防死循环安全阀当前状态。
type UserLoopStatus struct {
	BotID     string `json:"botId"`
	ChatID    string `json:"chatId"`
	SentCount int    `json:"sentCount"`
	Limit     int    `json:"limit"`
	Paused    bool   `json:"paused"`
	WindowAll bool   `json:"windowAll"`
}

type userChatState struct {
	Cursor             int64    `json:"cursor"`
	CursorInit         bool     `json:"cursorInit"`
	PolledAtMs         int64    `json:"polledAtMs,omitempty"`
	SentIDs            []string `json:"sentIds,omitempty"`
	MineIDs            []string `json:"mineIds,omitempty"`
	UnknownSendUntilMs int64    `json:"unknownSendUntilMs,omitempty"`
	ConsecutiveSends   int      `json:"consecutiveSends,omitempty"`
	WindowSendMs       []int64  `json:"windowSendMs,omitempty"`
	LastHumanMs        int64    `json:"lastHumanMs,omitempty"`
	SelfTenant         string   `json:"selfTenant,omitempty"`
	SelfUserID         string   `json:"selfUserId,omitempty"`
}

type userPollerDiskState struct {
	Chats map[string]*userChatState `json:"chats,omitempty"`
}

type userRetryMeta struct {
	BotID         string
	ChatID        string
	ChatName      string
	ReplyTo       string
	InThread      bool
	Topic         string
	SenderName    string
	SourceText    string
	PrevCleanBody string
	StartedAt     time.Time
	Attempt       int
}

type userSendTicket struct {
	botID     string
	chatID    string
	isAllMode bool
	tsMs      int64
}

func userChatKey(botID, chatID string) string {
	return strings.TrimSpace(botID) + ":" + strings.TrimSpace(chatID)
}

func (g *Gateway) ensureUserMapsLocked() {
	if g.userState == nil {
		g.userState = map[string]*userChatState{}
	}
	if g.userDrafts == nil {
		g.userDrafts = map[string]*UserDraft{}
	}
	if g.userRetries == nil {
		g.userRetries = map[string]userRetryMeta{}
	}
	if g.userPolledRecent == nil {
		g.userPolledRecent = map[string]userRecentSlot{}
	}
	if g.sendingDrafts == nil {
		g.sendingDrafts = map[string]bool{}
	}
	if g.userInFlight == nil {
		g.userInFlight = map[string]int{}
	}
}

func (g *Gateway) loadUserPersistence() {
	if strings.TrimSpace(g.home) == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureUserMapsLocked()
	if raw, err := os.ReadFile(filepath.Join(g.home, userStateFileName)); err == nil {
		var disk userPollerDiskState
		if json.Unmarshal(raw, &disk) == nil && disk.Chats != nil {
			g.userState = disk.Chats
		}
	}
	if raw, err := os.ReadFile(filepath.Join(g.home, userDraftsFileName)); err == nil {
		var list []UserDraft
		if json.Unmarshal(raw, &list) == nil {
			for i := range list {
				d := list[i]
				if d.ID != "" {
					g.userDrafts[d.ID] = &d
				}
			}
		}
	}
}

func (g *Gateway) saveUserStateLocked() {
	if strings.TrimSpace(g.home) == "" {
		return
	}
	disk := userPollerDiskState{Chats: g.userState}
	b, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return
	}
	_ = writePrivateFile(filepath.Join(g.home, userStateFileName), b)
}

func (g *Gateway) saveUserDraftsLocked() {
	if strings.TrimSpace(g.home) == "" {
		return
	}
	list := make([]UserDraft, 0, len(g.userDrafts))
	for _, d := range g.userDrafts {
		list = append(list, *d)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	if len(list) > maxPersistedDrafts {
		for _, old := range list[maxPersistedDrafts:] {
			delete(g.userDrafts, old.ID)
		}
		list = list[:maxPersistedDrafts]
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = writePrivateFile(filepath.Join(g.home, userDraftsFileName), b)
}

func writePrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (g *Gateway) userChatStateLocked(botID, chatID string) *userChatState {
	g.ensureUserMapsLocked()
	key := userChatKey(botID, chatID)
	st := g.userState[key]
	if st == nil {
		st = &userChatState{}
		g.userState[key] = st
	}
	return st
}

func appendCappedID(list []string, id string) []string {
	if id == "" || slices.Contains(list, id) {
		return list
	}
	list = append(list, id)
	if len(list) > maxTrackedUserMsgIDs {
		list = list[len(list)-maxTrackedUserMsgIDs:]
	}
	return list
}

func (g *Gateway) runUserPoller(ctx context.Context, r *botRunner) {
	uc, ok := g.client.(UserClient)
	if !ok {
		r.mu.Lock()
		r.running, r.msgReady, r.cardReady = false, false, false
		r.lastErr = "lark client does not support user polling mode"
		r.mu.Unlock()
		return
	}

	r.mu.Lock()
	r.running = true
	r.lastErr = ""
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.running, r.msgReady, r.cardReady = false, false, false
		r.mu.Unlock()
	}()

	resolveSelf := func() (string, error) {
		r.mu.Lock()
		curCfg := r.cfg
		r.mu.Unlock()
		octx, cancel := context.WithTimeout(ctx, 10*time.Second)
		id, err := g.client.OwnerOpenID(octx, curCfg.Profile)
		cancel()
		if err == nil && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id), nil
		}
		if id := strings.TrimSpace(curCfg.OwnerOpenID); id != "" {
			return id, nil
		}
		// 多应用并存时禁止回落到全局 OwnerOpenID，避免将其他应用的 open_id 误当本人导致手打消息误判为同事发言。
		cfgSnap := g.Config()
		hasOtherProfile := false
		for _, b := range cfgSnap.Bots {
			if strings.TrimSpace(b.Profile) != "" && strings.TrimSpace(b.Profile) != strings.TrimSpace(curCfg.Profile) {
				hasOtherProfile = true
				break
			}
		}
		if !hasOtherProfile {
			if globalID := strings.TrimSpace(cfgSnap.OwnerOpenID); globalID != "" {
				return globalID, nil
			}
		}
		if err != nil {
			return "", err
		}
		return "", errors.New("unable to resolve Feishu user open_id; run `lark-cli auth login`")
	}

	reauthBackoff := func(streak int) time.Duration {
		switch {
		case streak <= 1:
			return 1 * time.Minute
		case streak == 2:
			return 2 * time.Minute
		case streak == 3:
			return 5 * time.Minute
		default:
			return 15 * time.Minute
		}
	}

	markAuthFailure := func(err error) {
		r.mu.Lock()
		r.msgReady, r.cardReady = false, false
		r.needsReauth = true
		r.authFailStreak++
		wait := reauthBackoff(r.authFailStreak)
		r.nextRetryAt = g.now().Add(wait)
		r.lastErr = err.Error()
		r.mu.Unlock()
	}

	selfUser, initErr := resolveSelf()
	if selfUser == "" {
		if IsUserAuthError(initErr) {
			markAuthFailure(initErr)
		} else if initErr != nil {
			r.mu.Lock()
			r.msgReady, r.cardReady = false, false
			r.lastErr = initErr.Error()
			r.mu.Unlock()
		}
	} else {
		r.mu.Lock()
		r.msgReady, r.cardReady = true, true
		r.needsReauth = false
		r.authFailStreak = 0
		r.nextRetryAt = time.Time{}
		r.lastErr = ""
		r.mu.Unlock()
	}

	pollOnce := func() {
		r.mu.Lock()
		curCfg := r.cfg
		r.mu.Unlock()
		if selfUser == "" {
			var rerr error
			selfUser, rerr = resolveSelf()
			if selfUser == "" {
				if IsUserAuthError(rerr) {
					markAuthFailure(rerr)
				} else if rerr != nil {
					r.mu.Lock()
					r.msgReady, r.cardReady = false, false
					r.lastErr = rerr.Error()
					r.mu.Unlock()
				}
				return
			}
		}
		if err := g.pollUserBotOnce(ctx, uc, curCfg, selfUser); err != nil {
			if IsUserAuthError(err) {
				selfUser = ""
				markAuthFailure(err)
				return
			}
			r.mu.Lock()
			r.lastErr = err.Error()
			r.mu.Unlock()
			return
		}
		r.mu.Lock()
		r.msgReady, r.cardReady = true, true
		r.needsReauth = false
		r.authFailStreak = 0
		r.nextRetryAt = time.Time{}
		r.lastErr = ""
		r.mu.Unlock()
	}

	// 启动后立即执行首轮（初始化游标或消费新消息）
	if selfUser != "" {
		pollOnce()
	}

	for {
		r.mu.Lock()
		interval := r.cfg.EffectivePollInterval()
		if r.needsReauth && !r.nextRetryAt.IsZero() {
			if rem := r.nextRetryAt.Sub(g.now()); rem > 0 {
				interval = rem
			}
		}
		wakeCh := r.reauthWake
		r.mu.Unlock()
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wakeCh:
			timer.Stop()
			pollOnce()
		case <-timer.C:
			pollOnce()
		}
	}
}

// PollUserBotOnce 暴露单轮个人分身轮询入口（供单测同步驱动）。
func (g *Gateway) PollUserBotOnce(ctx context.Context, bot BotConfig, selfUser string) error {
	uc, ok := g.client.(UserClient)
	if !ok {
		return errors.New("lark client does not support user mode")
	}
	return g.pollUserBotOnce(ctx, uc, bot, selfUser)
}

func (g *Gateway) pollUserBotOnce(ctx context.Context, uc UserClient, bot BotConfig, selfUser string) error {
	if len(bot.Chats) == 0 {
		return nil
	}
	var firstErr error
	for _, ch := range bot.Chats {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		chatID := strings.TrimSpace(ch.ChatID)
		if chatID == "" {
			continue
		}
		if err := g.pollUserChatOnce(ctx, uc, bot, ch, selfUser); err != nil {
			if IsUserAuthError(err) {
				return err
			}
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func parseLarkCreateTimeMs(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	var n int64
	if _, err := fmt.Sscanf(s, "%d", &n); err == nil && n > 1_000_000_000 {
		if n < 1_000_000_000_000 {
			return n * 1000, true
		}
		return n, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli(), true
	}
	return 0, false
}

func (g *Gateway) pollUserChatOnce(ctx context.Context, uc UserClient, bot BotConfig, ch ChatOverride, selfUser string) error {
	chatID := strings.TrimSpace(ch.ChatID)
	now := g.now()

	g.mu.Lock()
	st := g.userChatStateLocked(bot.ID, chatID)
	initialized := st.CursorInit
	cursor := st.Cursor
	polledAtMs := st.PolledAtMs
	if selfUser != "" && st.SelfUserID != selfUser {
		st.SelfUserID = selfUser
	}
	g.mu.Unlock()

	// 首轮初始化：拉取最近 20 条，定位最大游标并预热本人历史消息 ID（MineIDs）与租户标识（SelfTenant），绝不重放历史消息。
	if !initialized {
		lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		recent, err := uc.ListRecentMessagesAsUser(lctx, bot.Profile, chatID, 20)
		cancel()
		if err != nil {
			return err
		}
		initCursor := int64(-1)
		var warmMine []string
		warmTenant := ""
		for _, m := range recent {
			if pos, ok := m.MessagePosInt(); ok && pos > initCursor {
				initCursor = pos
			}
			if strings.TrimSpace(m.Sender.ID) == selfUser {
				if id := strings.TrimSpace(m.MessageID); id != "" {
					warmMine = appendCappedID(warmMine, id)
				}
				if warmTenant == "" && m.Sender.TenantKey != "" {
					warmTenant = m.Sender.TenantKey
				}
			}
		}
		g.mu.Lock()
		st := g.userChatStateLocked(bot.ID, chatID)
		if !st.CursorInit {
			st.Cursor = initCursor
			st.CursorInit = true
			st.PolledAtMs = now.UnixMilli()
			st.SelfUserID = selfUser
			for _, id := range warmMine {
				st.MineIDs = appendCappedID(st.MineIDs, id)
			}
			if warmTenant != "" && st.SelfTenant == "" {
				st.SelfTenant = warmTenant
			}
			g.saveUserStateLocked()
		}
		g.mu.Unlock()
		return nil
	}

	// 稳态轮询：ListChatMessagesAsUser 按 --order desc 拉最新最多 5 页（250 条），始终覆盖最新消息不会卡在旧窗口前段。
	var start time.Time
	if polledAtMs > 0 {
		start = time.UnixMilli(polledAtMs).Add(-2 * time.Minute)
	}
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	msgs, hasMore, err := uc.ListChatMessagesAsUser(lctx, bot.Profile, chatID, start, 5)
	cancel()
	if err != nil {
		return err
	}

	type posMsg struct {
		pos    int64
		hasPos bool
		tsMs   int64
		msg    FetchedMessage
	}
	var fresh []posMsg
	for _, m := range msgs {
		pos, ok := m.MessagePosInt()
		tsMs, hasTS := parseLarkCreateTimeMs(m.CreateTime)
		if ok {
			if cursor >= 0 && pos <= cursor {
				continue
			}
			// 若首次初始化时整群都缺少 position（cursor == -1），兜底按时间跳过初始化前的历史消息
			if cursor < 0 && hasTS && polledAtMs > 0 && tsMs < polledAtMs {
				continue
			}
		} else {
			// 无位置序号时仅消费晚于上次轮询时间的消息
			if !hasTS || polledAtMs == 0 || tsMs <= polledAtMs {
				continue
			}
		}
		fresh = append(fresh, posMsg{pos: pos, hasPos: ok, tsMs: tsMs, msg: m})
	}
	sort.Slice(fresh, func(i, j int) bool {
		if fresh[i].hasPos && fresh[j].hasPos && fresh[i].pos != fresh[j].pos {
			return fresh[i].pos < fresh[j].pos
		}
		return fresh[i].tsMs < fresh[j].tsMs
	})
	if hasMore && len(fresh) > 0 {
		log.Printf("lark user poller %s/%s: message burst exceeded 5 pages; processing latest %d messages", bot.ID, chatID, len(fresh))
	}

	reached := cursor
	prefix := ch.EffectiveReplyPrefix()
	g.setUserPolledRecent(bot.ID, chatID, msgs)

	type pendingWake struct {
		ev           MessageEvent
		raw          FetchedMessage
		tsMs         int64
		silentTriage bool
		extraMsgIDs  []string
	}
	const batchCoalesceGapMs int64 = 45_000
	var wakes []pendingWake

	flushWakes := func() {
		for _, w := range wakes {
			// 非静默分流（明确 @我 或回复我）先异步贴 Typing 表情提示同事正在处理
			if !w.silentTriage {
				msgID := w.ev.MessageID
				go func() {
					rctx, rcancel := context.WithTimeout(g.backgroundCtx(), 5*time.Second)
					defer rcancel()
					_ = uc.AddReactionAsUser(rctx, bot.Profile, msgID, "Typing")
				}()
			}
			g.dispatchUserPolledMessage(ctx, bot, w.ev, w.raw, w.silentTriage, w.extraMsgIDs)
		}
		wakes = nil
	}

	for _, item := range fresh {
		m := item.msg
		if item.hasPos && item.pos > reached {
			reached = item.pos
		}
		if m.Deleted || m.MsgType == "system" || strings.TrimSpace(m.MessageID) == "" {
			continue
		}
		senderID := strings.TrimSpace(m.Sender.ID)
		if senderID == "" {
			continue
		}
		parentID := strings.TrimSpace(m.ParentID)
		if parentID == "" {
			parentID = strings.TrimSpace(m.ReplyTo)
		}
		mentionedMe := false
		for _, mt := range m.Mentions {
			if mt.ID == selfUser || mt.OpenID == selfUser {
				mentionedMe = true
				break
			}
		}

		silentTriage := false
		if senderID == selfUser {
			// 本人消息：结合 SentIDs、在途引用计数、超时保护窗与代发前缀精确区分「Agent 代发」与「真人手打」。
			humanTyped := false
			key := userChatKey(bot.ID, chatID)
			hasBotPrefix := HasReplyPrefix(m.Content, prefix)
			g.mu.Lock()
			st := g.userChatStateLocked(bot.ID, chatID)
			st.MineIDs = appendCappedID(st.MineIDs, m.MessageID)
			if m.Sender.TenantKey != "" && st.SelfTenant == "" {
				st.SelfTenant = m.Sender.TenantKey
			}
			inFlight := g.userInFlight[key] > 0
			unknownGuard := st.UnknownSendUntilMs > now.UnixMilli()
			alreadyRecorded := slices.Contains(st.SentIDs, m.MessageID)
			if !alreadyRecorded {
				switch {
				case prefix != "" && !hasBotPrefix:
					// 配置了非空代发前缀时，不带前缀的本人消息一定是真人手打（即使此刻恰有在途发送也不吞信号）。
					humanTyped = true
				case prefix != "" && hasBotPrefix:
					// 带代发前缀且不在 SentIDs（例如超时 unknown 后实际发出）：记入 SentIDs，绝不误判为真人手打。
					st.SentIDs = appendCappedID(st.SentIDs, m.MessageID)
				case !inFlight && !unknownGuard:
					humanTyped = true
				}
			}
			selfCommand := humanTyped && mentionedMe && !isPureStickerMessage(m, parentID)
			if humanTyped {
				st.ConsecutiveSends = 0
				st.WindowSendMs = nil
				if !selfCommand {
					st.LastHumanMs = now.UnixMilli()
				}
			}
			g.saveUserStateLocked()
			g.mu.Unlock()

			if humanTyped && !selfCommand {
				g.supersedePendingDraftsForChat(bot.ID, chatID)
				// 本人手动发普通消息接管群聊后，丢弃同批中尚未派发及防抖桶中挂起的非主人消息，避免重复补话。
				if len(wakes) > 0 {
					kept := wakes[:0]
					for _, w := range wakes {
						if w.ev.SenderID == selfUser {
							kept = append(kept, w)
						}
					}
					wakes = kept
				}
				g.dropUserDebouncedForChat(bot.ID, chatID, selfUser)
			}
			// 真人手打且显式 @自己 时直接作为主人指令唤醒分身；普通本人发言与分身代发回声一律跳过。
			if !selfCommand {
				continue
			}
		} else {
			// 只响应真人同事（跳过应用/机器人与跨租户成员）
			if m.Sender.SenderType != "" && m.Sender.SenderType != "user" {
				continue
			}
			g.mu.Lock()
			st := g.userChatStateLocked(bot.ID, chatID)
			selfTenant := st.SelfTenant
			mineIDs := append([]string(nil), st.MineIDs...)
			g.mu.Unlock()
			if selfTenant != "" && m.Sender.TenantKey != "" && m.Sender.TenantKey != selfTenant {
				continue
			}

			// 预过滤纯 Sticker 表情包（照常推进 Cursor，不唤醒 Agent、不入讨论流）
			if isPureStickerMessage(m, parentID) {
				continue
			}

			replyTarget := strings.TrimSpace(m.ReplyTo)
			if replyTarget == "" {
				replyTarget = strings.TrimSpace(m.ParentID)
			}
			repliedToMe := replyTarget != "" && slices.Contains(mineIDs, replyTarget)

			isP2P := ch.IsP2P()
			trigger := ch.EffectiveReplyTrigger()
			shouldWake := false
			if isP2P {
				// 指定联系人 1:1 私聊中对方消息本来就是直接发给本人，无需 @ 即可触发且不走静默分流。
				shouldWake = true
			} else {
				switch trigger {
				case UserTriggerMentionOnly:
					shouldWake = mentionedMe
				case UserTriggerAll:
					shouldWake = true
					silentTriage = !mentionedMe && !repliedToMe
				default: // UserTriggerMentionOrReply
					shouldWake = mentionedMe || repliedToMe
				}
			}
			if !shouldWake {
				continue
			}
		}

		ev := MessageEvent{
			EventID:     "userpoll:" + m.MessageID,
			MessageID:   m.MessageID,
			ChatID:      chatID,
			ChatType:    ch.EffectiveChatType(),
			RootID:      m.RootID,
			ParentID:    parentID,
			ReplyTo:     m.ReplyTo,
			ThreadID:    m.ThreadID,
			SenderID:    senderID,
			SenderType:  "user",
			MessageType: m.MsgType,
			Content:     m.Content,
			CreateTime:  m.CreateTime,
			Mentions:    m.Mentions,
		}
		// 同步批内同人合并：同一轮询批次内同一同事在 45s 内连发的 text/post（不含两个不同非空 ParentID），
		// 合并为单轮执行（绝不跨人合并，避免污染发送者身份与回复目标）。
		if n := len(wakes); n > 0 && canCoalesceUserPolled(wakes[n-1].ev, wakes[n-1].tsMs, ev, item.tsMs, batchCoalesceGapMs) {
			prev := &wakes[n-1]
			mergedBody := strings.TrimSpace(prev.ev.Content)
			nextBody := strings.TrimSpace(ev.Content)
			if mergedBody != "" && nextBody != "" {
				mergedBody += "\n" + nextBody
			} else if nextBody != "" {
				mergedBody = nextBody
			}
			prevEv := prev.ev
			prevHasPostMedia := prevEv.MessageType == "post" && postHasEmbeddedMedia(prevEv)
			if prevHasPostMedia {
				// 保留带内嵌图片的 post 的 MessageID/RawContent 以便 downloadEventAttachments 准确下载图片附件
				prev.extraMsgIDs = append(prev.extraMsgIDs, ev.MessageID)
				prev.ev.Content = mergedBody
				if prev.ev.ParentID == "" && ev.ParentID != "" {
					prev.ev.ParentID = ev.ParentID
					if prev.ev.ReplyTo == "" {
						prev.ev.ReplyTo = ev.ReplyTo
					}
				}
				if len(ev.Mentions) > 0 {
					prev.ev.Mentions = append(prev.ev.Mentions, ev.Mentions...)
				}
				prev.raw.Content = mergedBody
			} else {
				prev.extraMsgIDs = append(prev.extraMsgIDs, prevEv.MessageID)
				prev.ev = ev
				prev.ev.Content = mergedBody
				if prev.ev.ParentID == "" && prevEv.ParentID != "" {
					prev.ev.ParentID = prevEv.ParentID
					if prev.ev.ReplyTo == "" {
						prev.ev.ReplyTo = prevEv.ReplyTo
					}
				}
				if len(prevEv.Mentions) > 0 {
					prev.ev.Mentions = append(slices.Clone(prevEv.Mentions), ev.Mentions...)
				}
				prev.raw = m
				prev.raw.Content = mergedBody
			}
			prev.tsMs = item.tsMs
			prev.silentTriage = prev.silentTriage && silentTriage
			continue
		}
		wakes = append(wakes, pendingWake{
			ev:           ev,
			raw:          m,
			tsMs:         item.tsMs,
			silentTriage: silentTriage,
		})
	}
	flushWakes()

	g.mu.Lock()
	st = g.userChatStateLocked(bot.ID, chatID)
	if reached > st.Cursor {
		st.Cursor = reached
	}
	st.PolledAtMs = now.UnixMilli()
	g.saveUserStateLocked()
	g.mu.Unlock()
	return nil
}

func isPureStickerMessage(m FetchedMessage, parentID string) bool {
	if strings.EqualFold(strings.TrimSpace(m.MsgType), "sticker") {
		return true
	}
	return strings.TrimSpace(m.Content) == "[Sticker]" && len(m.Mentions) == 0 && parentID == ""
}

func canCoalesceUserPolled(prev MessageEvent, prevTs int64, next MessageEvent, nextTs, maxGapMs int64) bool {
	if prev.SenderID == "" || prev.SenderID != next.SenderID {
		return false
	}
	if prev.ThreadID != next.ThreadID {
		return false
	}
	if !isCoalesceableUserType(prev.MessageType) || !isCoalesceableUserType(next.MessageType) {
		return false
	}
	// 两条都是带内嵌媒体的 post 时不强合并，确保各自 MessageID 都能下载图片附件
	if prev.MessageType == "post" && postHasEmbeddedMedia(prev) && next.MessageType == "post" && postHasEmbeddedMedia(next) {
		return false
	}
	if prev.ParentID != "" && next.ParentID != "" && prev.ParentID != next.ParentID {
		return false
	}
	if prevTs > 0 && nextTs > 0 && nextTs-prevTs > maxGapMs {
		return false
	}
	return true
}

func isCoalesceableUserType(t string) bool {
	return t == "" || t == "text" || t == "post"
}

func (g *Gateway) setUserPolledRecent(botID, chatID string, msgs []FetchedMessage) {
	if botID == "" || chatID == "" || len(msgs) == 0 {
		return
	}
	copied := append([]FetchedMessage(nil), msgs...)
	g.mu.Lock()
	g.ensureUserMapsLocked()
	g.userPolledRecent[userChatKey(botID, chatID)] = userRecentSlot{
		fetchedAt: g.now(),
		msgs:      copied,
	}
	g.mu.Unlock()
}

func (g *Gateway) getUserPolledRecent(botID, chatID string) ([]FetchedMessage, bool) {
	if botID == "" || chatID == "" {
		return nil, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	slot, ok := g.userPolledRecent[userChatKey(botID, chatID)]
	if !ok || len(slot.msgs) == 0 {
		return nil, false
	}
	if g.now().Sub(slot.fetchedAt) > 10*time.Second {
		return nil, false
	}
	return append([]FetchedMessage(nil), slot.msgs...), true
}

func (g *Gateway) dispatchUserPolledMessage(ctx context.Context, bot BotConfig, ev MessageEvent, raw FetchedMessage, silentTriage bool, extraMsgIDs []string) {
	msgID := ev.MsgID()
	if msgID == "" {
		return
	}
	if fresh, err := g.host.MarkEvent(bot.ID, "msg:"+msgID); err == nil && !fresh {
		return
	}
	for _, eid := range extraMsgIDs {
		if eid != "" && eid != msgID {
			_, _ = g.host.MarkEvent(bot.ID, "msg:"+eid)
		}
	}
	effBot, _ := bot.EffectiveForChat(ev.ChatID)
	body := strings.TrimSpace(ev.Content)
	if body == "" {
		return
	}
	topic := strings.TrimSpace(ev.ThreadID)
	inThread := topic != ""
	// 复用现有防抖逻辑（单测 debounceWindow==0 时直接同步派发）
	if g.getDebounceWindow() > 0 && (ev.MessageType == "" || ev.MessageType == "text") && len(extraMsgIDs) == 0 {
		rawCopy := raw
		g.enqueueTextDebounceWithPrefetched(effBot, ev, topic, inThread, body, silentTriage, false, &rawCopy)
		return
	}
	// 非 text 消息或已批内合并的消息：先取走同发送者仍在防抖池中的前序文本，防止文字晚于后续截图/富文本倒序入库。
	if prev := g.takeDebounced(stagedKey{botID: effBot.ID, chatID: ev.ChatID, senderID: ev.SenderID}); prev != nil {
		if prevText := strings.TrimSpace(strings.Join(prev.bodies(), "\n")); prevText != "" {
			body = prevText + "\n" + body
		}
		if ev.ParentID == "" && prev.ev.ParentID != "" {
			ev.ParentID = prev.ev.ParentID
			if ev.ReplyTo == "" {
				ev.ReplyTo = prev.ev.ReplyTo
			}
		}
		silentTriage = silentTriage && prev.silentTriage
		extraMsgIDs = append(append([]string(nil), prev.msgIDs()...), extraMsgIDs...)
	}
	g.dispatchMessage(ctx, effBot, BotIdentity{}, ev, topic, inThread, body, silentTriage, false, extraMsgIDs, &raw)
}

func (g *Gateway) recordUserExecMeta(execID string, meta userRetryMeta) {
	if execID == "" {
		return
	}
	now := g.now()
	g.mu.Lock()
	g.ensureUserMapsLocked()
	// 清理超期未回调条目并限制容量，防止异常中断导致内存泄漏。
	if len(g.userRetries) >= maxUserRetryEntries {
		cutoff := now.Add(-userRetryMetaTTL)
		for k, v := range g.userRetries {
			if v.StartedAt.IsZero() || v.StartedAt.Before(cutoff) {
				delete(g.userRetries, k)
			}
		}
	}
	if len(g.userRetries) >= maxUserRetryEntries {
		// 仍超限时淘汰最老的一条
		var oldestKey string
		var oldestTime time.Time
		for k, v := range g.userRetries {
			if oldestKey == "" || v.StartedAt.Before(oldestTime) {
				oldestKey, oldestTime = k, v.StartedAt
			}
		}
		if oldestKey != "" {
			delete(g.userRetries, oldestKey)
		}
	}
	if meta.StartedAt.IsZero() {
		meta.StartedAt = now
	}
	g.userRetries[execID] = meta
	g.mu.Unlock()
}

func (g *Gateway) takeUserExecMeta(execID string) (userRetryMeta, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	meta, ok := g.userRetries[execID]
	if ok {
		delete(g.userRetries, execID)
	}
	return meta, ok
}

func (g *Gateway) userSelfFilterIDs(botID, chatID string) (string, map[string]struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	selfID := ""
	matched := false
	for _, b := range g.cfg.Bots {
		if b.ID == botID {
			matched = true
			if id := strings.TrimSpace(b.OwnerOpenID); id != "" {
				selfID = id
			} else if prof := strings.TrimSpace(b.Profile); prof != "" && g.profileOwners != nil {
				if pid := strings.TrimSpace(g.profileOwners[prof]); pid != "" {
					selfID = pid
				}
			}
			if selfID == "" {
				selfID = g.cfg.OwnerOpenIDForBot(b)
			}
			break
		}
	}
	if !matched {
		selfID = strings.TrimSpace(g.cfg.OwnerOpenID)
	}
	var sent map[string]struct{}
	if g.userState != nil {
		if st := g.userState[userChatKey(botID, chatID)]; st != nil {
			if st.SelfUserID != "" {
				selfID = st.SelfUserID
			}
			if len(st.SentIDs) > 0 {
				sent = make(map[string]struct{}, len(st.SentIDs))
				for _, id := range st.SentIDs {
					sent[id] = struct{}{}
				}
			}
		}
	}
	return selfID, sent
}

// handleUserModeExecFinished 处理个人飞书分身（IdentityUser）的一轮执行终态：
// 绝不向同事群发卡片；经 stop-slop --chat 门禁（可自动重写）后，按 draft / auto 策略落地。
func (g *Gateway) handleUserModeExecFinished(discKey, execID, outcome, body string, binding store.LarkBinding, bot, effBot BotConfig, replyTo, topic string, inThread bool) {
	meta, hasMeta := g.takeUserExecMeta(execID)
	if replyTo == "" && hasMeta {
		replyTo = meta.ReplyTo
	}
	if topic == "" && hasMeta {
		topic = meta.Topic
		inThread = meta.InThread
	}

	// 异常结束、静默跳过或空正文：同事群保持零打扰。
	cleanBody := StripReplyPrefix(body, effBot.EffectiveReplyPrefix)
	if outcome != "done" || cleanBody == "" || isNoReplyBody(cleanBody) {
		_ = g.host.SaveCard(store.LarkCard{
			Kind: "exec", RefID: execID, BotID: bot.ID, ChatID: binding.ChatID,
			ReplyTo: replyTo, ThreadID: topic, DiscussionKey: discKey, Status: "skipped",
		})
		return
	}

	// 若在生成期间本人在飞书亲自手打回复了，自动丢弃本轮结果避免重复补话。
	if hasMeta && !meta.StartedAt.IsZero() && g.humanSpokeSince(bot.ID, binding.ChatID, meta.StartedAt) {
		log.Printf("lark user-mode %s/%s: superseded by human reply, dropping exec %s", bot.ID, binding.ChatID, execID)
		return
	}

	// 1. 出站 stop-slop --chat 硬门禁
	var degradedReason string
	var gateHits []StyleHit
	if effBot.EffectiveStopSlop {
		res := g.runStyleGate(cleanBody, effBot.EffectiveReplyPrefix)
		if !res.Passed && len(res.Hits) > 0 {
			maxRetry := effBot.EffectiveStopSlopRetry
			attempt := 0
			if hasMeta {
				attempt = meta.Attempt
			}
			// 若重写结果与上一版一字未改，直接短路降级草稿，避免浪费额外重试轮次。
			unchanged := hasMeta && meta.PrevCleanBody != "" && cleanBody == meta.PrevCleanBody
			if !unchanged && attempt < maxRetry && binding.Active && strings.TrimSpace(binding.MemberID) != "" {
				nextAttempt := attempt + 1
				retryPrompt := BuildStyleRewritePrompt(cleanBody, res.Hits, nextAttempt, maxRetry)
				var newIDs []string
				var retryErr error
				if sr, ok := g.host.(styleGateRetrier); ok {
					var nid string
					nid, retryErr = sr.RetryForStyleGate(binding, execID, retryPrompt)
					if retryErr == nil && nid != "" {
						newIDs = []string{nid}
					}
				} else {
					newIDs, retryErr = g.host.PostFromLark(binding, retryPrompt, "", nil, false)
				}
				if retryErr == nil && len(newIDs) > 0 {
					nextMeta := meta
					nextMeta.BotID = bot.ID
					nextMeta.ChatID = binding.ChatID
					nextMeta.ReplyTo = replyTo
					nextMeta.InThread = inThread
					nextMeta.Topic = topic
					nextMeta.PrevCleanBody = cleanBody
					nextMeta.Attempt = nextAttempt
					if nextMeta.StartedAt.IsZero() {
						nextMeta.StartedAt = g.now()
					}
					for _, nid := range newIDs {
						g.recordUserExecMeta(nid, nextMeta)
						_ = g.host.SaveCard(store.LarkCard{
							Kind: "exec", RefID: nid, BotID: bot.ID, ChatID: binding.ChatID,
							ReplyTo: replyTo, ThreadID: topic, DiscussionKey: discKey, Status: "user_pending",
						})
					}
					return
				}
			}
			// 超过最大重写次数、输出未变化或重提失败：降级为草稿审核，绝不硬发带 AI 味的废话。
			if unchanged {
				degradedReason = fmt.Sprintf("stop-slop gate retry %d produced unchanged draft", attempt)
			} else {
				degradedReason = fmt.Sprintf("stop-slop gate blocked after %d retries", attempt)
			}
			gateHits = res.Hits
		} else if res.Skipped && res.SkipReason != "empty" && effBot.EffectiveOutboundMode == OutboundAuto {
			// 自动直发模式下门禁不可用/超时时坚持 Fail-Closed，自动降级为草稿等待主人确认。
			degradedReason = "stop-slop gate unavailable: " + res.SkipReason
		}
	}

	chatName := meta.ChatName
	if chatName == "" {
		chatName = g.resolveGroupChatName(g.backgroundCtx(), effBot, binding.ChatID)
	}

	// 2. 全自动直发模式（未因门禁降级）
	if effBot.EffectiveOutboundMode == OutboundAuto && degradedReason == "" {
		isAllMode := effBot.EffectiveChatType != "p2p" && effBot.EffectiveReplyTrigger == UserTriggerAll
		if ticket, ok, count := g.beginUserSend(bot.ID, binding.ChatID, isAllMode, effBot.EffectiveLoopLimit); ok {
			formatted := FormatUserReply(cleanBody, effBot.EffectiveReplyPrefix)
			sentID, err := g.sendUserText(g.backgroundCtx(), bot.Profile, binding.ChatID, replyTo, inThread, formatted)
			g.finishUserSend(ticket, sentID, err)
			if err == nil {
				_ = g.host.SaveCard(store.LarkCard{
					Kind: "result", RefID: execID, BotID: bot.ID, ChatID: binding.ChatID,
					ReplyTo: replyTo, ThreadID: topic, CardMsgID: sentID, DiscussionKey: discKey, Status: "sent",
				})
				return
			}
			if isUnknownSendErr(err) {
				// 超时/结果未知：消息可能已到达飞书，不生成重复草稿也不重试。
				log.Printf("lark user-mode %s/%s: auto send outcome unknown (%v); not creating duplicate draft", bot.ID, binding.ChatID, err)
				return
			}
			degradedReason = "auto send failed: " + err.Error()
		} else {
			degradedReason = fmt.Sprintf("loop guard paused (%d/%d)", count, effBot.EffectiveLoopLimit)
		}
	}

	// 3. 草稿审核模式（或安全降级）：落盘草稿等待主人一键发送 / 修改后发 / 跳过
	now := g.now()
	draft := &UserDraft{
		ID:             store.NewID("ud_"),
		BotID:          bot.ID,
		Profile:        bot.Profile,
		ChatID:         binding.ChatID,
		ChatName:       chatName,
		DiscussionKey:  discKey,
		ExecID:         execID,
		ReplyTo:        replyTo,
		InThread:       inThread,
		Topic:          topic,
		SenderName:     meta.SenderName,
		SourceText:     meta.SourceText,
		DraftText:      cleanBody,
		Prefix:         effBot.EffectiveReplyPrefix,
		Status:         DraftStatusPending,
		DegradedReason: degradedReason,
		StyleHits:      gateHits,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	g.mu.Lock()
	g.ensureUserMapsLocked()
	g.userDrafts[draft.ID] = draft
	g.saveUserDraftsLocked()
	g.mu.Unlock()
}

func isUnknownSendErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

func (g *Gateway) runStyleGate(text, prefix string) StyleCheckResult {
	if g.styleCheckFn != nil {
		return g.styleCheckFn(g.backgroundCtx(), text, prefix)
	}
	return CheckStyleGate(g.backgroundCtx(), "", text, prefix)
}

func (g *Gateway) userUnknownSendGuardDurationLocked(botID string) time.Duration {
	dur := userUnknownSendGuardTTL
	for _, b := range g.cfg.Bots {
		if b.ID == botID {
			if want := b.EffectivePollInterval() + 30*time.Second; want > dur {
				dur = want
			}
			break
		}
	}
	return dur
}

// dropUserDebouncedForChat 在真人手打普通消息接管群聊后，清理同群防抖桶中尚未派发的非主人待发批次。
func (g *Gateway) dropUserDebouncedForChat(botID, chatID, selfUser string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, b := range g.debounced {
		if k.botID != botID || k.chatID != chatID {
			continue
		}
		if selfUser != "" && k.senderID == selfUser {
			continue
		}
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(g.debounced, k)
	}
}

func (g *Gateway) humanSpokeSince(botID, chatID string, since time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.userState == nil {
		return false
	}
	st := g.userState[userChatKey(botID, chatID)]
	return st != nil && st.LastHumanMs > since.UnixMilli()
}

func (g *Gateway) supersedePendingDraftsForChat(botID, chatID string) int {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	changed := 0
	for _, d := range g.userDrafts {
		if d.BotID == botID && d.ChatID == chatID && d.Status == DraftStatusPending {
			d.Status = DraftStatusSuperseded
			d.UpdatedAt = now
			changed++
		}
	}
	if changed > 0 {
		g.saveUserDraftsLocked()
	}
	return changed
}

func (g *Gateway) beginUserSend(botID, chatID string, isAllMode bool, limit int) (userSendTicket, bool, int) {
	if limit <= 0 {
		limit = DefaultLoopLimit
	}
	nowMs := g.now().UnixMilli()
	key := userChatKey(botID, chatID)
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.userChatStateLocked(botID, chatID)
	if isAllMode {
		cutoff := nowMs - userAllLoopWindow.Milliseconds()
		kept := st.WindowSendMs[:0]
		for _, ts := range st.WindowSendMs {
			if ts >= cutoff {
				kept = append(kept, ts)
			}
		}
		st.WindowSendMs = kept
		if len(st.WindowSendMs) >= limit {
			return userSendTicket{}, false, len(st.WindowSendMs)
		}
		st.WindowSendMs = append(st.WindowSendMs, nowMs)
	} else {
		if st.ConsecutiveSends >= limit {
			return userSendTicket{}, false, st.ConsecutiveSends
		}
		st.ConsecutiveSends++
	}
	g.userInFlight[key]++
	g.saveUserStateLocked()
	return userSendTicket{botID: botID, chatID: chatID, isAllMode: isAllMode, tsMs: nowMs}, true, st.ConsecutiveSends
}

func (g *Gateway) finishUserSend(ticket userSendTicket, messageID string, sendErr error) {
	key := userChatKey(ticket.botID, ticket.chatID)
	nowMs := g.now().UnixMilli()
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.userChatStateLocked(ticket.botID, ticket.chatID)
	if g.userInFlight[key] > 0 {
		g.userInFlight[key]--
	}
	if sendErr == nil {
		if strings.TrimSpace(messageID) != "" {
			st.SentIDs = appendCappedID(st.SentIDs, messageID)
			st.MineIDs = appendCappedID(st.MineIDs, messageID)
		}
	} else if isUnknownSendErr(sendErr) {
		// 发送超时/结果未知：不回滚安全阀，并立起覆盖完整轮询周期的未知保护窗避免下一轮误判真人手打。
		st.UnknownSendUntilMs = nowMs + g.userUnknownSendGuardDurationLocked(ticket.botID).Milliseconds()
	} else {
		// 明确发送失败：回滚本次预扣计数，避免网络或鉴权抖动误锁死安全阀。
		if ticket.isAllMode {
			for i := len(st.WindowSendMs) - 1; i >= 0; i-- {
				if st.WindowSendMs[i] == ticket.tsMs {
					st.WindowSendMs = append(st.WindowSendMs[:i], st.WindowSendMs[i+1:]...)
					break
				}
			}
		} else if st.ConsecutiveSends > 0 {
			st.ConsecutiveSends--
		}
	}
	g.saveUserStateLocked()
}

func (g *Gateway) sendUserText(ctx context.Context, profile, chatID, replyTo string, inThread bool, text string) (string, error) {
	uc, ok := g.client.(UserClient)
	if !ok {
		return "", errors.New("lark client does not support user mode sending")
	}
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if strings.TrimSpace(replyTo) != "" {
		return uc.ReplyTextAsUser(sctx, profile, replyTo, inThread, text)
	}
	return uc.SendTextAsUser(sctx, profile, chatID, text)
}

// ListUserDrafts 返回个人飞书分身草稿列表（status 为空返回全部，常用 "pending"）。
func (g *Gateway) ListUserDrafts(botID, chatID, status string) []UserDraft {
	botID = strings.TrimSpace(botID)
	chatID = strings.TrimSpace(chatID)
	status = strings.TrimSpace(status)
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]UserDraft, 0, len(g.userDrafts))
	for _, d := range g.userDrafts {
		if botID != "" && d.BotID != botID {
			continue
		}
		if chatID != "" && d.ChatID != chatID {
			continue
		}
		if status != "" && d.Status != status {
			continue
		}
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// ApproveUserDraft 批准并发送指定草稿（原子占领防并发双发；editedText 非空时按修改后的正文发出，force 跳过门禁复检）。
func (g *Gateway) ApproveUserDraft(ctx context.Context, draftID, editedText string, force bool) (UserDraft, error) {
	draftID = strings.TrimSpace(draftID)
	if draftID == "" {
		return UserDraft{}, errors.New("draft ID is required")
	}
	g.mu.Lock()
	g.ensureUserMapsLocked()
	d, ok := g.userDrafts[draftID]
	if !ok {
		g.mu.Unlock()
		return UserDraft{}, fmt.Errorf("draft %s not found", draftID)
	}
	if d.Status != DraftStatusPending {
		cp := *d
		g.mu.Unlock()
		return cp, fmt.Errorf("draft %s is already %s", draftID, d.Status)
	}
	if g.sendingDrafts[draftID] {
		cp := *d
		g.mu.Unlock()
		return cp, fmt.Errorf("draft %s is currently being sent", draftID)
	}
	g.sendingDrafts[draftID] = true
	snap := *d
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.sendingDrafts, draftID)
		g.mu.Unlock()
	}()

	bot, ok := g.botByID(snap.BotID)
	if !ok {
		return UserDraft{}, fmt.Errorf("lark bot %s not found", snap.BotID)
	}
	effBot, _ := bot.EffectiveForChat(snap.ChatID)

	finalClean := snap.DraftText
	edited := false
	if strings.TrimSpace(editedText) != "" {
		cand := StripReplyPrefix(editedText, snap.Prefix)
		if cand != "" && cand != snap.DraftText {
			finalClean = cand
			edited = true
		}
	}

	if !force && edited && effBot.EffectiveStopSlop {
		if res := g.runStyleGate(finalClean, snap.Prefix); !res.Passed && len(res.Hits) > 0 {
			return snap, fmt.Errorf("edited draft blocked by stop-slop gate (%s: %s); pass force=true to send anyway", res.Hits[0].ID, res.Hits[0].Name)
		}
	}

	// 真正调用外部 CLI 前复查状态（防止门禁期间已被跳过或被飞书真人发言作废）并递增在途计数。
	key := userChatKey(snap.BotID, snap.ChatID)
	g.mu.Lock()
	cur, exists := g.userDrafts[draftID]
	if !exists || cur.Status != DraftStatusPending {
		st := "missing"
		if exists {
			st = cur.Status
			snap = *cur
		}
		g.mu.Unlock()
		return snap, fmt.Errorf("draft %s is already %s", draftID, st)
	}
	g.userInFlight[key]++
	g.mu.Unlock()

	formatted := FormatUserReply(finalClean, snap.Prefix)
	sentID, err := g.sendUserText(ctx, snap.Profile, snap.ChatID, snap.ReplyTo, snap.InThread, formatted)

	now := g.now()
	g.mu.Lock()
	if g.userInFlight[key] > 0 {
		g.userInFlight[key]--
	}
	st := g.userChatStateLocked(snap.BotID, snap.ChatID)
	if err == nil {
		if strings.TrimSpace(sentID) != "" {
			st.SentIDs = appendCappedID(st.SentIDs, sentID)
			st.MineIDs = appendCappedID(st.MineIDs, sentID)
		}
		if cur, exists := g.userDrafts[draftID]; exists {
			cur.Status = DraftStatusSent
			cur.Edited = edited
			cur.FinalText = formatted
			cur.SentMessageID = sentID
			cur.UpdatedAt = now
			g.saveUserDraftsLocked()
			snap = *cur
		}
	} else if isUnknownSendErr(err) {
		st.UnknownSendUntilMs = now.UnixMilli() + g.userUnknownSendGuardDurationLocked(snap.BotID).Milliseconds()
	}
	g.saveUserStateLocked()
	g.mu.Unlock()

	if err != nil {
		return snap, err
	}
	return snap, nil
}

// SkipUserDraft 将待审草稿标为跳过不回（同事群保持静默；正在发送中的草稿不可跳过）。
func (g *Gateway) SkipUserDraft(draftID string) (UserDraft, error) {
	draftID = strings.TrimSpace(draftID)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureUserMapsLocked()
	d, ok := g.userDrafts[draftID]
	if !ok {
		return UserDraft{}, fmt.Errorf("draft %s not found", draftID)
	}
	if d.Status != DraftStatusPending {
		return *d, fmt.Errorf("draft %s is already %s", draftID, d.Status)
	}
	if g.sendingDrafts[draftID] {
		return *d, fmt.Errorf("draft %s is currently being sent", draftID)
	}
	d.Status = DraftStatusSkipped
	d.UpdatedAt = g.now()
	g.saveUserDraftsLocked()
	return *d, nil
}

// ResumeUserLoopGuard 手动重置指定个人分身群的防死循环计数。
func (g *Gateway) ResumeUserLoopGuard(botID, chatID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.userChatStateLocked(botID, chatID)
	st.ConsecutiveSends = 0
	st.WindowSendMs = nil
	g.saveUserStateLocked()
}

// UserLoopStatuses 返回指定连接下所有已配置群的安全阀状态。
func (g *Gateway) UserLoopStatuses(botID string) []UserLoopStatus {
	bot, ok := g.botByID(botID)
	if !ok || !bot.IsUserMode() {
		return nil
	}
	nowMs := g.now().UnixMilli()
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.userLoopStatusesLocked(bot, nowMs)
}

func (g *Gateway) userLoopStatusesLocked(bot BotConfig, nowMs int64) []UserLoopStatus {
	if !bot.IsUserMode() || len(bot.Chats) == 0 {
		return nil
	}
	cutoff := nowMs - userAllLoopWindow.Milliseconds()
	out := make([]UserLoopStatus, 0, len(bot.Chats))
	for _, ch := range bot.Chats {
		isAll := !ch.IsP2P() && ch.EffectiveReplyTrigger() == UserTriggerAll
		limit := ch.EffectiveLoopLimit()
		st := g.userState[userChatKey(bot.ID, ch.ChatID)]
		count := 0
		if st != nil {
			if isAll {
				for _, ts := range st.WindowSendMs {
					if ts >= cutoff {
						count++
					}
				}
			} else {
				count = st.ConsecutiveSends
			}
		}
		out = append(out, UserLoopStatus{
			BotID:     bot.ID,
			ChatID:    ch.ChatID,
			SentCount: count,
			Limit:     limit,
			Paused:    count >= limit,
			WindowAll: isAll,
		})
	}
	return out
}

func (g *Gateway) pendingDraftCountLocked(botID string) int {
	n := 0
	for _, d := range g.userDrafts {
		if d.BotID == botID && d.Status == DraftStatusPending {
			n++
		}
	}
	return n
}
