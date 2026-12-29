package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

// --- RPC 接口 ---

func (d *Daemon) larkProfiles(ctx context.Context, _ json.RawMessage) (any, error) {
	c := d.larkClient()
	list, err := c.Profiles(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark-cli profiles: %v", err)
	}
	cfg, _ := lark.LoadConfig(d.cfg.Home)
	owner := cfg.OwnerOpenID
	if owner == "" {
		profile := ""
		if len(list) > 0 {
			profile = list[0].Name
		}
		if id, e := c.OwnerOpenID(ctx, profile); e == nil && id != "" {
			owner = id
		}
	}
	return map[string]any{"profiles": list, "ownerOpenId": owner}, nil
}

func (d *Daemon) larkBotsList(_ context.Context, _ json.RawMessage) (any, error) {
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		return nil, err
	}
	var statuses []lark.BotStatus
	if gw := d.larkGateway(); gw != nil {
		statuses = gw.Status()
	}
	return map[string]any{
		"revision":    cfg.Revision,
		"ownerOpenId": cfg.OwnerOpenID,
		"bots":        cfg.Bots,
		"statuses":    statuses,
	}, nil
}

func (d *Daemon) larkStatus(_ context.Context, _ json.RawMessage) (any, error) {
	cfg, _ := lark.LoadConfig(d.cfg.Home)
	var statuses []lark.BotStatus
	if gw := d.larkGateway(); gw != nil {
		statuses = gw.Status()
	}
	return map[string]any{"revision": cfg.Revision, "ownerOpenId": cfg.OwnerOpenID, "statuses": statuses}, nil
}

func (d *Daemon) larkBotSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		OwnerOpenID   string         `json:"ownerOpenId,omitempty"`
		Bot           lark.BotConfig `json:"bot"`
		PreserveChats bool           `json:"preserveChats,omitempty"`
		ExpectedRev   int64          `json:"expectedRev,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := lark.ValidateIdentityMode(p.Bot.IdentityMode); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	if err := lark.ValidateBotPolicy(p.Bot.ReadOnlyHosts, p.Bot.TrustedScripts); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	for _, ch := range p.Bot.Chats {
		if err := lark.ValidateChatOverride(ch); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
	}
	bot := lark.NormalizeBot(p.Bot)
	if bot.TargetBotID != "" {
		if len(bot.ReadOnlyHosts) > 0 || len(bot.TrustedScripts) > 0 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "read-only hosts and trusted scripts are managed on the bound global role")
		}
		if d.store != nil {
			if _, rerr := d.store.FindBot(bot.TargetBotID); rerr != nil {
				return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", bot.TargetBotID)
			}
		}
	}
	for _, ch := range bot.Chats {
		if ch.TargetBotID != "" && d.store != nil {
			if _, rerr := d.store.FindBot(ch.TargetBotID); rerr != nil {
				return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", ch.TargetBotID)
			}
		}
	}
	if bot.Profile == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "lark bot profile is required")
	}
	if bot.ID == "" {
		bot.ID = store.NewID("lbot_")
	}

	d.lark.cfgMu.Lock()
	defer d.lark.cfgMu.Unlock()
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		return nil, err
	}
	if p.ExpectedRev > 0 && cfg.Revision != p.ExpectedRev {
		return nil, rpc.Errorf(rpc.CodeConflict, "configuration was modified elsewhere; please refresh and try again")
	}
	if strings.TrimSpace(p.OwnerOpenID) != "" {
		cfg.OwnerOpenID = strings.TrimSpace(p.OwnerOpenID)
	}
	var prevBot lark.BotConfig
	prevIdx := -1
	for i := range cfg.Bots {
		if cfg.Bots[i].ID == bot.ID {
			prevBot = lark.CloneBot(cfg.Bots[i])
			prevIdx = i
			if p.PreserveChats {
				bot.Chats = lark.CloneBot(prevBot).Chats
			}
			break
		}
	}
	if prevIdx >= 0 && bot.IsUserMode() && bot.TargetBotID == "" && prevBot.TargetBotID != "" {
		// 切入或保存个人分身清空连接级默认角色时，在服务端将原继承角色下沉至未显式指定角色的子会话，兼容 preserveChats=true/false。
		chats := append([]lark.ChatOverride(nil), bot.Chats...)
		for i := range chats {
			if chats[i].TargetBotID == "" {
				chats[i].TargetBotID = prevBot.TargetBotID
			}
		}
		bot.Chats = chats
	}
	if err := d.validateEffectiveLarkBot(bot); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	if prevIdx < 0 {
		cfg.Bots = append(cfg.Bots, bot)
	} else {
		cfg.Bots[prevIdx] = bot
		var finish func()
		var err error
		ctx, finish, err = d.beginWorkspaceOperation(ctx)
		if err != nil {
			return nil, err
		}
		defer finish()
	}
	if err := d.saveLarkConfigLocked(&cfg); err != nil {
		return nil, err
	}
	if prevIdx >= 0 {
		d.reconcileLarkBotChanges(ctx, prevBot, bot)
	}
	d.reloadLarkGateway(cfg)
	return bot, nil
}

func (d *Daemon) saveLarkConfigLocked(cfg *lark.Config) error {
	if cfg.SchemaVersion < lark.CurrentSchemaVersion {
		cfg.SchemaVersion = lark.CurrentSchemaVersion
	}
	cfg.Revision++
	return lark.SaveConfig(d.cfg.Home, *cfg)
}

func (d *Daemon) reloadLarkGateway(cfg lark.Config) {
	if gw := d.larkGateway(); gw != nil {
		gw.Reload(cfg)
	}
}

func (d *Daemon) larkBotDelete(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID string `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	d.lark.cfgMu.Lock()
	defer d.lark.cfgMu.Unlock()
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		return nil, err
	}
	out := make([]lark.BotConfig, 0, len(cfg.Bots))
	found := false
	for _, b := range cfg.Bots {
		if b.ID == p.ID {
			found = true
			continue
		}
		out = append(out, b)
	}
	if !found {
		return nil, rpc.Errorf(rpc.CodeNotFound, "lark bot %s not found", p.ID)
	}
	cfg.Bots = out
	if err := d.saveLarkConfigLocked(&cfg); err != nil {
		return nil, err
	}
	d.reloadLarkGateway(cfg)
	return map[string]bool{"deleted": true}, nil
}

func (d *Daemon) larkBotToggle(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID      string `json:"id"`
		Enabled bool   `json:"enabled"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	d.lark.cfgMu.Lock()
	defer d.lark.cfgMu.Unlock()
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		return nil, err
	}
	var updated lark.BotConfig
	found := false
	for i := range cfg.Bots {
		if cfg.Bots[i].ID == p.ID {
			cfg.Bots[i].Enabled = p.Enabled
			updated = cfg.Bots[i]
			found = true
			break
		}
	}
	if !found {
		return nil, rpc.Errorf(rpc.CodeNotFound, "lark bot %s not found", p.ID)
	}
	if err := d.saveLarkConfigLocked(&cfg); err != nil {
		return nil, err
	}
	d.reloadLarkGateway(cfg)
	return updated, nil
}

func (d *Daemon) larkBotChats(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID string `json:"botId"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	bot, ok := d.larkBotByID(strings.TrimSpace(p.BotID))
	if !ok {
		return nil, rpc.Errorf(rpc.CodeNotFound, "lark bot %s not found", p.BotID)
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if bot.IsUserMode() {
		uc, ok := d.larkClient().(lark.UserClient)
		if !ok {
			return lark.ChatListResult{}, nil
		}
		res, err := uc.ListUserChats(cctx, bot.Profile)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "lark user chats: %v", err)
		}
		return res, nil
	}
	type chatLister interface {
		ListBotChats(ctx context.Context, profile string) (lark.ChatListResult, error)
	}
	lister, ok := d.larkClient().(chatLister)
	if !ok {
		return lark.ChatListResult{}, nil
	}
	res, err := lister.ListBotChats(cctx, bot.Profile)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark bot chats: %v", err)
	}
	return res, nil
}

// larkBotChatSenders 拉取该群的全部成员与外部机器人（优先调用 +chat-members-list，失败时回退到近期消息发送者），便于白名单一键勾选。
func (d *Daemon) larkBotChatSenders(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID  string `json:"botId"`
		ChatID string `json:"chatId"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	chatID := strings.TrimSpace(p.ChatID)
	if chatID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "chat ID is required")
	}
	bot, ok := d.larkBotByID(strings.TrimSpace(p.BotID))
	if !ok {
		return nil, rpc.Errorf(rpc.CodeNotFound, "lark bot %s not found", p.BotID)
	}
	// 尽量排除本机器人自身 ID，避免误把本机器人加入白名单
	var selfOpenID, selfAppID string
	type identProvider interface {
		BotIdentity(ctx context.Context, profile string) (lark.BotIdentity, error)
	}
	if ip, ok := d.larkClient().(identProvider); ok {
		ictx, icancel := context.WithTimeout(ctx, 5*time.Second)
		if id, ierr := ip.BotIdentity(ictx, bot.Profile); ierr == nil {
			selfOpenID = strings.TrimSpace(id.BotOpenID)
			selfAppID = strings.TrimSpace(id.BotAppID)
		}
		icancel()
	}
	isSelf := func(ids ...string) bool {
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if (selfOpenID != "" && id == selfOpenID) || (selfAppID != "" && id == selfAppID) {
				return true
			}
		}
		return false
	}

	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// 1. 优先拉取群内全部成员与机器人（涵盖未在最近 50 条发过言的外部机器人与同事）
	if bot.IsUserMode() {
		if uc, ok := d.larkClient().(lark.UserClient); ok {
			if members, err := uc.ListChatMembersAsUser(cctx, bot.Profile, chatID); err == nil {
				filtered := make([]lark.ChatSender, 0, len(members))
				for _, m := range members {
					if isSelf(m.ID, m.AltID) {
						continue
					}
					filtered = append(filtered, m)
				}
				return lark.ChatSendersResult{Senders: filtered}, nil
			}
		}
	}
	type memberLister interface {
		ListChatMembers(ctx context.Context, profile, chatID string) ([]lark.ChatSender, error)
	}
	if ml, ok := d.larkClient().(memberLister); ok {
		if members, err := ml.ListChatMembers(cctx, bot.Profile, chatID); err == nil {
			filtered := make([]lark.ChatSender, 0, len(members))
			for _, m := range members {
				if isSelf(m.ID, m.AltID) {
					continue
				}
				filtered = append(filtered, m)
			}
			return lark.ChatSendersResult{Senders: filtered}, nil
		}
	}

	// 2. 无群成员接口权限时回退到近期消息发送者列表
	type recentLister interface {
		ListRecentMessages(ctx context.Context, profile, chatID string, limit int) ([]lark.FetchedMessage, error)
	}
	lister, ok := d.larkClient().(recentLister)
	if !ok {
		return lark.ChatSendersResult{}, nil
	}
	msgs, err := lister.ListRecentMessages(cctx, bot.Profile, chatID, 50)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark chat senders: %v", err)
	}
	var bots, users []lark.ChatSender
	idxByID := map[string]int{}
	isBotByID := map[string]bool{}
	for _, m := range msgs {
		sid := strings.TrimSpace(m.Sender.ID)
		if sid == "" || isSelf(sid, m.Sender.OpenBotID) {
			continue
		}
		st := strings.ToLower(strings.TrimSpace(m.Sender.SenderType))
		name := strings.TrimSpace(m.Sender.Name)
		if name == "" {
			name = sid
		}
		isBot := st == "app" || st == "bot" || strings.HasPrefix(sid, "cli_")
		if pos, exists := idxByID[sid]; exists {
			if isBotByID[sid] {
				if bots[pos].Name == sid && name != sid {
					bots[pos].Name = name
				}
			} else if users[pos].Name == sid && name != sid {
				users[pos].Name = name
			}
			continue
		}
		item := lark.ChatSender{ID: sid, AltID: strings.TrimSpace(m.Sender.OpenBotID), Name: name, SenderType: st}
		if isBot {
			idxByID[sid] = len(bots)
			isBotByID[sid] = true
			bots = append(bots, item)
		} else {
			idxByID[sid] = len(users)
			users = append(users, item)
		}
	}
	senders := make([]lark.ChatSender, 0, len(bots)+len(users))
	senders = append(senders, bots...)
	senders = append(senders, users...)
	return lark.ChatSendersResult{Senders: senders}, nil
}

func (d *Daemon) larkBotChatSave(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID       string            `json:"botId"`
		Chat        lark.ChatOverride `json:"chat"`
		CreateOnly  bool              `json:"createOnly,omitempty"`
		ExpectedRev int64             `json:"expectedRev,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := lark.ValidateChatOverride(p.Chat); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	ov := lark.NormalizeChatOverride(p.Chat)
	return d.mutateLarkChatOverrideOpts(strings.TrimSpace(p.BotID), ov.ChatID, p.CreateOnly, p.ExpectedRev, func(cur *lark.ChatOverride) {
		*cur = ov
	})
}

func (d *Daemon) larkBotChatDelete(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID       string `json:"botId"`
		ChatID      string `json:"chatId"`
		ExpectedRev int64  `json:"expectedRev,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	chatID := strings.TrimSpace(p.ChatID)
	if chatID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "chat ID is required")
	}
	return d.deleteLarkChatOverride(strings.TrimSpace(p.BotID), chatID, p.ExpectedRev)
}

func (d *Daemon) mutateLarkChatOverride(botID, chatID string, mutate func(*lark.ChatOverride)) (lark.BotConfig, error) {
	return d.mutateLarkChatOverrideOpts(botID, chatID, false, 0, mutate)
}

func (d *Daemon) updateLarkChatOverride(botID, chatID string, expectedRev int64, update func(*lark.BotConfig) error) (lark.BotConfig, error) {
	d.lark.cfgMu.Lock()
	defer d.lark.cfgMu.Unlock()
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		return lark.BotConfig{}, err
	}
	if expectedRev > 0 && cfg.Revision != expectedRev {
		return lark.BotConfig{}, rpc.Errorf(rpc.CodeConflict, "configuration was modified elsewhere; please refresh and try again")
	}
	idx := -1
	for i := range cfg.Bots {
		if cfg.Bots[i].ID == botID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return lark.BotConfig{}, rpc.Errorf(rpc.CodeNotFound, "lark bot %s not found", botID)
	}
	prevBot := lark.CloneBot(cfg.Bots[idx])
	nextBot := lark.CloneBot(cfg.Bots[idx])
	if err := update(&nextBot); err != nil {
		return lark.BotConfig{}, err
	}
	nextBot = lark.NormalizeBot(nextBot)
	return withWorkspaceOp(d, context.Background(), func(opCtx context.Context) (lark.BotConfig, error) {
		cfg.Bots[idx] = nextBot
		if err := d.saveLarkConfigLocked(&cfg); err != nil {
			return lark.BotConfig{}, err
		}
		d.revokeRemovedLarkCallers(prevBot, nextBot)
		d.reconcileLarkChatBindings(opCtx, prevBot, nextBot, chatID)
		d.reloadLarkGateway(cfg)
		return nextBot, nil
	})
}

func (d *Daemon) mutateLarkChatOverrideOpts(botID, chatID string, createOnly bool, expectedRev int64, mutate func(*lark.ChatOverride)) (lark.BotConfig, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return lark.BotConfig{}, rpc.Errorf(rpc.CodeBadRequest, "chat ID is required")
	}
	return d.updateLarkChatOverride(botID, chatID, expectedRev, func(nextBot *lark.BotConfig) error {
		cur, found := nextBot.ChatOverrideOf(chatID)
		if found && createOnly {
			return rpc.Errorf(rpc.CodeConflict, "group persona for %s already exists", chatID)
		}
		if !found {
			cur = lark.ChatOverride{ChatID: chatID}
		}
		mutate(&cur)
		cur.ChatID = chatID
		cur = lark.NormalizeChatOverride(cur)
		if err := lark.ValidateChatOverride(cur); err != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
		replaced := false
		for i := range nextBot.Chats {
			if nextBot.Chats[i].ChatID == chatID {
				nextBot.Chats[i] = cur
				replaced = true
				break
			}
		}
		if !replaced {
			nextBot.Chats = append(nextBot.Chats, cur)
		}
		if err := d.validateEffectiveLarkBot(lark.NormalizeBot(*nextBot)); err != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
		return nil
	})
}

func (d *Daemon) deleteLarkChatOverride(botID, chatID string, expectedRev int64) (lark.BotConfig, error) {
	return d.updateLarkChatOverride(botID, chatID, expectedRev, func(nextBot *lark.BotConfig) error {
		out := make([]lark.ChatOverride, 0, len(nextBot.Chats))
		for _, c := range nextBot.Chats {
			if c.ChatID != chatID {
				out = append(out, c)
			}
		}
		nextBot.Chats = out
		return nil
	})
}

// refreshLarkBindingsForMember 让指向该成员的活跃飞书绑定跟上成员最新的 Agent、工作区和权限。
func (d *Daemon) refreshLarkBindingsForMember(m store.Member) {
	bs, err := d.store.ListLarkBindings("")
	if err != nil {
		return
	}
	for _, b := range bs {
		if !b.Active || b.MemberID != m.ID {
			continue
		}
		b.Agent = m.Agent
		b.WorkspaceID = m.WorkspaceID
		if m.Permission == store.BotPermSkip {
			b.PermissionMode = lark.PermSkip
		} else if m.Permission != "" {
			b.PermissionMode = lark.PermAsk
		}
		_ = d.store.SaveLarkBinding(b)
	}
}

func larkRoutingChanged(a, b lark.BotConfig) bool {
	return a.Profile != b.Profile || a.DiscussionKey != b.DiscussionKey || a.IsUserMode() != b.IsUserMode()
}

// rebindLarkMember 不换群聊，只让活跃绑定改由当前生效配置对应的成员接待：绑了角色就让该角色入群（已在群里则复用）；
// 没绑角色的旧配置就地更新原接待成员。显式工作区和成员不一致时一并改到成员上。
func (d *Daemon) rebindLarkMember(ctx context.Context, b store.LarkBinding, eff lark.BotConfig, role *store.Bot) (store.LarkBinding, error) {
	disc, err := d.store.Discussion(b.DiscussionKey)
	if err != nil {
		return b, err
	}
	if disc.Status != store.DiscussionActive || disc.Mirror {
		return b, errors.New("bound group chat is not an active local group chat")
	}
	var m store.Member
	if role != nil {
		if m, err = d.ensureRoleMember(ctx, disc, *role); err != nil {
			return b, err
		}
	} else {
		cur, merr := d.store.Member(b.MemberID)
		if merr != nil || cur.RemovedAt != nil {
			return b, errors.New("bound member is gone")
		}
		next := cur
		next.Agent, next.Model, next.Effort = eff.Agent, eff.Model, eff.Effort
		if !agent.CanJoinDiscussion(next.Agent) {
			next.Agent, next.Model, next.Effort = "antigravity", "", ""
		}
		next.Role = eff.Role
		if m, _, err = d.commitMemberConfig(cur, next); err != nil {
			return b, err
		}
	}
	if eff.WorkspaceID != "" && m.WorkspaceID != eff.WorkspaceID {
		if w, werr := d.store.Workspace(eff.WorkspaceID); werr == nil {
			next := m
			next.WorkspaceID = w.ID
			next.WorkspaceLabel = d.workspaceLabel(w)
			if m, _, err = d.commitMemberConfig(m, next); err != nil {
				return b, err
			}
		}
	}
	b.MemberID = m.ID
	b.Agent = m.Agent
	b.WorkspaceID = m.WorkspaceID
	b.PermissionMode = eff.PermissionMode
	if err := d.store.SaveLarkBinding(b); err != nil {
		return b, err
	}
	return b, nil
}

func larkEffectiveRuntimeChanged(a, b lark.BotConfig) bool {
	return a.Profile != b.Profile ||
		a.IsUserMode() != b.IsUserMode() ||
		a.TargetBotID != b.TargetBotID ||
		a.DiscussionKey != b.DiscussionKey ||
		a.WorkspaceID != b.WorkspaceID ||
		a.Agent != b.Agent ||
		a.Model != b.Model ||
		a.Effort != b.Effort ||
		a.PermissionMode != b.PermissionMode ||
		a.EffectiveMaxPerm != b.EffectiveMaxPerm ||
		a.EffectiveMinSandbox != b.EffectiveMinSandbox ||
		a.Role != b.Role
}

func (d *Daemon) reconcileLarkBotChanges(ctx context.Context, prevBot, nextBot lark.BotConfig) {
	d.revokeRemovedLarkCallers(prevBot, nextBot)
	bindings, err := d.store.ListLarkBindings(nextBot.ID)
	if err != nil || len(bindings) == 0 {
		return
	}
	seen := map[string]bool{}
	for _, b := range bindings {
		if seen[b.ChatID] {
			continue
		}
		seen[b.ChatID] = true
		d.reconcileLarkChatBindings(ctx, prevBot, nextBot, b.ChatID)
	}
}

// revokeRemovedLarkCallers 在同事被移出单聊/应用/群白名单、群策略收紧或外部单聊被关闭时，立即取消其排队轮次、
// 停掉正在运行的 worker（并取消挂起审批、托管子任务与规则缓存），并停用对应非主人 p2p 绑定（含销毁空闲终端）。
func (d *Daemon) revokeRemovedLarkCallers(prevBot, nextBot lark.BotConfig) {
	if d.store == nil {
		return
	}
	ownerOpenID := ""
	if cfg, err := lark.LoadConfig(d.cfg.Home); err == nil {
		ownerOpenID = strings.TrimSpace(cfg.OwnerOpenID)
	}
	removed := map[string]bool{}
	extDisabled := prevBot.ExternalDM != nil && prevBot.ExternalDM.Policy == lark.ExternalDMAllowlist &&
		(nextBot.ExternalDM == nil || nextBot.ExternalDM.Policy != lark.ExternalDMAllowlist)
	nextExtSet := map[string]bool{}
	if nextBot.ExternalDM != nil && nextBot.ExternalDM.Policy == lark.ExternalDMAllowlist {
		for _, u := range nextBot.ExternalDM.AllowedUsers {
			nextExtSet[u] = true
		}
	}
	if prevBot.ExternalDM != nil {
		for _, u := range prevBot.ExternalDM.AllowedUsers {
			if extDisabled || !nextExtSet[u] {
				removed[u] = true
			}
		}
	}
	nextAppSet := map[string]bool{}
	for _, u := range nextBot.AllowedUsers {
		nextAppSet[u] = true
	}
	for _, u := range prevBot.AllowedUsers {
		if !nextAppSet[u] && !nextExtSet[u] {
			removed[u] = true
		}
	}

	bindings, err := d.store.ListLarkBindings(nextBot.ID)
	if err != nil || len(bindings) == 0 {
		return
	}
	changed := false
	for _, b := range bindings {
		if !b.Active {
			continue
		}
		isTask := strings.EqualFold(b.ChatType, "task")
		isExternalP2P := strings.EqualFold(b.ChatType, "p2p") && !b.IsOwner
		nextEff, _ := nextBot.EffectiveForChat(b.ChatID)
		xs, err := d.store.Executions(b.DiscussionKey)
		if err != nil {
			continue
		}
		touchedThisBinding := false
		for _, x := range xs {
			if x.Trust != store.TrustExternal {
				continue
			}
			callerAllowed := true
			if isTask {
				if !nextBot.TaskAgentEnabled() {
					callerAllowed = false
				} else if x.CallerOpenID != "" {
					callerAllowed, _ = nextBot.AllowsTaskUser(x.CallerOpenID, ownerOpenID)
				}
			} else if x.CallerOpenID != "" {
				if isExternalP2P {
					_, callerAllowed, _ = nextBot.EffectiveForP2P(x.CallerOpenID, ownerOpenID)
				} else {
					callerAllowed = nextEff.AllowsTrigger(x.CallerOpenID, ownerOpenID, b.ChatID)
				}
			}
			shouldRevoke := (!isTask && removed[x.CallerOpenID]) || !callerAllowed || (extDisabled && isExternalP2P)
			if !shouldRevoke {
				continue
			}
			touchedThisBinding = true
			if store.ExecPending(x.State) {
				_, _ = d.store.CancelExecution(x.ID)
				d.larkOnExecFinished(x.Discussion, x.ID, store.ExecStopped, "caller removed from allowlist")
				changed = true
				continue
			}
			if store.ExecActive(x.State) {
				// 先把执行与任务结为 stopped，再终止终端，避免终端退出回调抢先写成 interrupted
				d.store.EndTask(x.TaskID, store.TaskStopped, nil, store.ExecStopped, "caller removed from allowlist", false, time.Now())
				if x.Worker != "" {
					d.perms.CancelTerminal(x.Worker)
					d.destroyTerminal(x.Worker, 2*time.Second)
				}
				d.larkOnExecFinished(x.Discussion, x.ID, store.ExecStopped, "caller removed from allowlist")
				changed = true
			}
		}
		if isExternalP2P && (extDisabled || touchedThisBinding) {
			d.cancelOriginTasksForDiscussion(b.DiscussionKey, "", "caller removed from allowlist")
			if m, merr := d.store.Member(b.MemberID); merr == nil && m.Worker != "" {
				d.perms.CancelTerminal(m.Worker)
				d.destroyTerminal(m.Worker, 2*time.Second)
			}
			_ = d.store.DeactivateLarkBinding(b.BotID, b.ChatID)
			changed = true
		} else if touchedThisBinding {
			d.cancelOriginTasksForDiscussion(b.DiscussionKey, "", "caller removed from allowlist")
		}
	}
	if changed {
		d.taskNotify()
	}
}

// isSharedLarkDiscussion 精确判断某条飞书绑定所指的 Posse 讨论是否属于共享讨论：
// 非飞书自动新建的专属讨论、配置显式绑定已有群聊、已开启局域网共享/含外部协作者、或存在其他活跃飞书绑定均视为共享讨论；
// 飞书独占讨论内通过 @角色 拉入多个全局角色不改变其独占属性，/new 仍整群归档换新。
func (d *Daemon) isSharedLarkDiscussion(eff lark.BotConfig, b store.LarkBinding, disc store.Discussion, allBindings []store.LarkBinding) bool {
	if eff.DiscussionKey != "" || disc.Shared || disc.Mirror {
		return true
	}
	// 存量库升级前已存在的活跃绑定按原始 Feishu 自动创建描述兼容识别为独占
	exclusive := b.Exclusive || strings.HasPrefix(disc.Description, "Feishu chat ")
	if !exclusive {
		return true
	}
	if hasPeople, err := d.store.HasCollabPeople(disc.Key); err == nil && hasPeople {
		return true
	}
	for _, ob := range allBindings {
		if ob.DiscussionKey == b.DiscussionKey && ob.ID != b.ID {
			return true
		}
	}
	return false
}

// reconcileLarkChatBindings 在群分身或上级默认配置发生实质变更时，先取消该群旧讨论中尚未启动的排队轮次
// （防止旧队列按旧成员的权限启动）并清理旧 worker 审批缓存。
// 只换角色、Agent、模型、权限或工作区时留在原群聊里换接待成员，不归档也不另建群聊；
// profile、目标群聊或会话粒度变了才退役旧绑定（飞书独占新建讨论顺带归档），下一条消息按新路由建绑定。
func (d *Daemon) reconcileLarkChatBindings(ctx context.Context, prevBot, nextBot lark.BotConfig, chatID string) {
	_, isTaskChat := lark.ParseTaskChatID(chatID)
	if isTaskChat {
		d.reconcileLarkTaskBindings(ctx, prevBot, nextBot, chatID)
		return
	}
	prevEff, _ := prevBot.EffectiveForChat(chatID)
	nextEff, _ := nextBot.EffectiveForChat(chatID)
	prevResolved, _ := d.resolveBotRole(prevEff)
	nextResolved, nextRole := d.resolveBotRole(nextEff)
	if !larkEffectiveRuntimeChanged(prevResolved, nextResolved) {
		return
	}
	rerouted := larkRoutingChanged(prevResolved, nextResolved)
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return
	}
	defer finish()
	bindings, err := d.store.ListLarkBindings(nextBot.ID)
	if err != nil {
		return
	}
	allBindings, _ := d.store.ListLarkBindings("")
	for _, b := range bindings {
		if b.ChatID != chatID {
			continue
		}
		// 查该讨论的全部执行，确保连同尚未启动的 queued/blocked 排队轮次一并取消；
		// 留在原群聊且群权限上限未变时只取消原接待成员的排队轮次；
		// 若群权限上限或沙箱隔离下限变化，群内所有成员（含 @角色 拉入的其他成员）均受新策略约束，须统一取消排队并轮换 worker。
		policyChanged := prevEff.EffectiveMaxPerm != nextEff.EffectiveMaxPerm || prevEff.EffectiveMinSandbox != nextEff.EffectiveMinSandbox
		execs, _ := d.store.Executions(b.DiscussionKey)
		runningByMember := map[string]bool{}
		for _, x := range execs {
			if !rerouted && !policyChanged && x.Member != b.MemberID {
				continue
			}
			if store.ExecPending(x.State) {
				_, _ = d.store.CancelExecution(x.ID)
				d.larkOnExecFinished(x.Discussion, x.ID, store.ExecStopped, "group configuration changed")
				continue
			}
			if store.ExecActive(x.State) {
				runningByMember[x.Member] = true
			}
		}
		hasRunning := len(runningByMember) > 0
		if !rerouted {
			var members []store.Member
			if policyChanged {
				if allM, merr := d.store.Members(b.DiscussionKey); merr == nil {
					members = allM
				}
			} else if m, merr := d.store.Member(b.MemberID); merr == nil {
				members = []store.Member{m}
			}
			for _, m := range members {
				if m.Worker == "" {
					continue
				}
				d.perms.CancelTerminal(m.Worker)
				if !policyChanged {
					continue
				}
				// 群权限上限或沙箱隔离下限发生变化（尤其是收紧到 readonly/workspace/ask）时：
				// 空闲旧 worker 须先解绑 disc_members.task_id/worker 再销毁终端，避免下条消息落入 ExecBlocked；
				// 若当前有轮次在跑（或并发抢占无法安全解绑），则标记 ApplyPending 让下一轮派发前强制轮换。
				if !runningByMember[m.ID] {
					if old, rerr := d.store.ReleaseWorker(m.ID, false); rerr == nil {
						d.closeDiscWorker(old.TaskID, old.Worker)
						continue
					}
				}
				nextM := m
				nextM.ApplyPending = true
				_, _, _ = d.commitMemberConfig(m, nextM)
			}
			if _, rerr := d.rebindLarkMember(ctx, b, nextResolved, nextRole); rerr == nil {
				continue
			} else {
				log.Printf("lark bot %s chat %s: rebind in place failed, retiring binding: %v", nextBot.ID, chatID, rerr)
			}
		}
		disc, derr := d.store.Discussion(b.DiscussionKey)
		sharedDiscussion := derr != nil || d.isSharedLarkDiscussion(prevEff, b, disc, allBindings)
		if m, err := d.store.Member(b.MemberID); err == nil && m.Worker != "" {
			d.perms.CancelTerminal(m.Worker)
			if !hasRunning && !sharedDiscussion {
				d.destroyTerminal(m.Worker, 2*time.Second)
			}
		}
		if !hasRunning && !sharedDiscussion {
			d.cancelOriginTasksForDiscussion(b.DiscussionKey, "", "discussion archived")
			_ = d.store.SetArchived(b.DiscussionKey, true, time.Now())
		}
		_ = d.store.DeactivateLarkBinding(b.BotID, b.ChatID)
	}
	d.taskNotify()
}

// validateEffectiveLarkBot 校验机器人自身及每个群分身合并后的模型/思考深度，
// 对已缓存的模型目录额外检查已知模型是否支持目标档位，并强制校验 externalDm 的 Agent 白名单与独立工作区目录隔离。
func (d *Daemon) validateEffectiveLarkBot(bot lark.BotConfig) error {
	if err := lark.ValidateEffectiveBot(bot); err != nil {
		return err
	}
	norm := lark.NormalizeBot(bot)
	if norm.TaskAgent != nil && norm.TaskAgent.Enabled && norm.TaskAgent.TargetBotID != "" && d.store != nil {
		if _, err := d.store.FindBot(norm.TaskAgent.TargetBotID); err != nil {
			return fmt.Errorf("taskAgent.targetBotId %q not found", norm.TaskAgent.TargetBotID)
		}
	}
	if norm.ExternalDM != nil && norm.ExternalDM.Policy == lark.ExternalDMAllowlist && d.store != nil {
		extRole, err := d.store.FindBot(norm.ExternalDM.TargetBotID)
		if err != nil {
			return fmt.Errorf("externalDm.targetBotId %q not found", norm.ExternalDM.TargetBotID)
		}
		ag := agent.NormalizeName(extRole.Agent)
		if ag != "antigravity" && ag != "claude" {
			return fmt.Errorf("externalDm only supports antigravity or claude roles (got %q)", extRole.Agent)
		}
		ownerWSID := norm.WorkspaceID
		if norm.OwnerDM != nil && norm.OwnerDM.WorkspaceID != "" {
			ownerWSID = norm.OwnerDM.WorkspaceID
		}
		if ownerWSID == "" {
			ownerRoleID := norm.TargetBotID
			if norm.OwnerDM != nil && norm.OwnerDM.TargetBotID != "" {
				ownerRoleID = norm.OwnerDM.TargetBotID
			}
			if ownerRoleID != "" {
				if ownRole, rerr := d.store.FindBot(ownerRoleID); rerr == nil && ownRole.DefaultWorkspaceID != "" {
					ownerWSID = ownRole.DefaultWorkspaceID
				}
			}
		}
		host := larkHost{d: d}
		extW, err1 := host.resolveWorkspace(norm.ExternalDM.WorkspaceID)
		if err1 != nil {
			return fmt.Errorf("externalDm.workspaceId %q not found", norm.ExternalDM.WorkspaceID)
		}
		if ownerWSID != "" {
			if ownW, err2 := host.resolveWorkspace(ownerWSID); err2 == nil {
				if extW.ID == ownW.ID || (extW.Path != "" && ownW.Path != "" && samePath(extW.Path, ownW.Path)) {
					return errors.New("externalDm workspace must not point to the same directory as ownerDm workspace")
				}
			}
		}
	}
	if norm.TargetBotID == "" && norm.Agent != "" {
		if cat, ok := d.cachedAgentModels(norm.Agent); ok {
			if err := agent.ValidateModelWithCatalog(norm.Agent, agent.Model{Name: norm.Model, Effort: norm.Effort}, &cat); err != nil {
				return err
			}
		}
	}
	for _, ch := range norm.Chats {
		eff, _ := norm.EffectiveForChat(ch.ChatID)
		if eff.TargetBotID == "" && eff.Agent != "" {
			if cat, ok := d.cachedAgentModels(eff.Agent); ok {
				if err := agent.ValidateModelWithCatalog(eff.Agent, agent.Model{Name: eff.Model, Effort: eff.Effort}, &cat); err != nil {
					label := ch.Name
					if label == "" {
						label = ch.ChatID
					}
					return fmt.Errorf("group %s: %w", label, err)
				}
			}
		}
	}
	return nil
}

func (d *Daemon) larkDraftsList(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID  string `json:"botId,omitempty"`
		ChatID string `json:"chatId,omitempty"`
		Status string `json:"status,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	gw := d.larkGateway()
	if gw == nil {
		return map[string]any{"drafts": []lark.UserDraft{}}, nil
	}
	return map[string]any{"drafts": gw.ListUserDrafts(p.BotID, p.ChatID, p.Status)}, nil
}

func (d *Daemon) larkDraftApprove(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID    string `json:"id"`
		Text  string `json:"text,omitempty"`
		Force bool   `json:"force,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	gw := d.larkGateway()
	if gw == nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark gateway not running")
	}
	draft, err := gw.ApproveUserDraft(ctx, p.ID, p.Text, p.Force)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	return draft, nil
}

func (d *Daemon) larkDraftSkip(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID string `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	gw := d.larkGateway()
	if gw == nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark gateway not running")
	}
	draft, err := gw.SkipUserDraft(p.ID)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	return draft, nil
}

func (d *Daemon) larkUserResume(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID  string `json:"botId"`
		ChatID string `json:"chatId"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.BotID) == "" || strings.TrimSpace(p.ChatID) == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "botId and chatId are required")
	}
	gw := d.larkGateway()
	if gw != nil {
		gw.ResumeUserLoopGuard(p.BotID, p.ChatID)
	}
	return map[string]bool{"resumed": true}, nil
}

func (d *Daemon) larkStyleStatus(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Path string `json:"path,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	return lark.InspectStyleStatus(p.Path), nil
}

// larkChatSyncSet 切换指定飞书群会话的「入站旁听同步普通群聊消息」开关，并热重载网关。
func (d *Daemon) larkChatSyncSet(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Discussion       string `json:"discussion,omitempty"`
		BotID            string `json:"botId,omitempty"`
		ChatID           string `json:"chatId,omitempty"`
		SyncGroupChatter bool   `json:"syncGroupChatter"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	botID, chatID := strings.TrimSpace(p.BotID), strings.TrimSpace(p.ChatID)
	if (botID == "" || chatID == "") && strings.TrimSpace(p.Discussion) != "" {
		disc, err := d.discussion(p.Discussion)
		if err != nil {
			return nil, err
		}
		bindings, err := d.store.LarkBindingsByDiscussion(disc.Key)
		if err != nil || len(bindings) == 0 {
			return nil, rpc.Errorf(rpc.CodeNotFound, "no active feishu binding for discussion")
		}
		botID, chatID = bindings[0].BotID, bindings[0].ChatID
	}
	if botID == "" || chatID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion or botId+chatId required")
	}
	if _, err := d.mutateLarkChatOverride(botID, chatID, func(ov *lark.ChatOverride) {
		ov.SyncGroupChatter = p.SyncGroupChatter
	}); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	d.taskNotify()
	return map[string]any{
		"botId":            botID,
		"chatId":           chatID,
		"syncGroupChatter": p.SyncGroupChatter,
	}, nil
}

// reconcileLarkTaskBindings 专门对 chat_type="task" 绑定按 EffectiveForTask 做热更新，
// 绝不走群覆写逻辑，避免保存配置误将任务讨论改绑成应用默认角色或停用正在进行的任务。
func (d *Daemon) reconcileLarkTaskBindings(ctx context.Context, prevBot, nextBot lark.BotConfig, chatID string) {
	bindings, err := d.store.ListLarkBindings(nextBot.ID)
	if err != nil || len(bindings) == 0 {
		return
	}
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return
	}
	defer finish()
	for _, b := range bindings {
		if b.ChatID != chatID || !strings.EqualFold(b.ChatType, "task") {
			continue
		}
		prevEff := prevBot.EffectiveForTask(b.IsOwner)
		nextEff := nextBot.EffectiveForTask(b.IsOwner)
		prevResolved, _ := d.resolveBotRole(prevEff)
		nextResolved, nextRole := d.resolveBotRole(nextEff)
		if !larkEffectiveRuntimeChanged(prevResolved, nextResolved) {
			continue
		}
		policyChanged := prevEff.EffectiveMaxPerm != nextEff.EffectiveMaxPerm || prevEff.EffectiveMinSandbox != nextEff.EffectiveMinSandbox
		execs, _ := d.store.Executions(b.DiscussionKey)
		runningByMember := map[string]bool{}
		for _, x := range execs {
			if store.ExecPending(x.State) {
				_, _ = d.store.CancelExecution(x.ID)
				d.larkOnExecFinished(x.Discussion, x.ID, store.ExecStopped, "task agent configuration changed")
				continue
			}
			if store.ExecActive(x.State) {
				runningByMember[x.Member] = true
			}
		}
		if policyChanged {
			if m, merr := d.store.Member(b.MemberID); merr == nil && m.Worker != "" {
				d.perms.CancelTerminal(m.Worker)
				if !runningByMember[m.ID] {
					if old, rerr := d.store.ReleaseWorker(m.ID, false); rerr == nil {
						d.closeDiscWorker(old.TaskID, old.Worker)
					}
				} else {
					nextM := m
					nextM.ApplyPending = true
					_, _, _ = d.commitMemberConfig(m, nextM)
				}
			}
		}
		if _, rerr := d.rebindLarkMember(ctx, b, nextResolved, nextRole); rerr != nil {
			log.Printf("lark task bot %s chat %s: rebind in place failed: %v", nextBot.ID, chatID, rerr)
		}
	}
	d.taskNotify()
}

func (d *Daemon) larkTaskAgentRegister(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID string `json:"botId"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	bot, ok := d.larkBotByID(strings.TrimSpace(p.BotID))
	if !ok {
		return nil, rpc.Errorf(rpc.CodeNotFound, "lark bot %q not found", p.BotID)
	}
	if bot.IsUserMode() {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "task agent is only supported in bot identity mode")
	}
	tc, ok := d.larkClient().(lark.TaskClient)
	if !ok {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark client does not support task agent operations")
	}
	info, err := tc.RegisterTaskAgent(ctx, bot.Profile)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "register task agent: %v", err)
	}
	d.setLarkTaskAgentRegistered(bot.ID, true)
	return map[string]any{
		"botId":      bot.ID,
		"appId":      info.AppID,
		"appName":    info.AppName,
		"registered": true,
	}, nil
}

func (d *Daemon) larkTaskAgentUnregister(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID string `json:"botId"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	bot, ok := d.larkBotByID(strings.TrimSpace(p.BotID))
	if !ok {
		return nil, rpc.Errorf(rpc.CodeNotFound, "lark bot %q not found", p.BotID)
	}
	if bot.IsUserMode() {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "task agent is only supported in bot identity mode")
	}
	tc, ok := d.larkClient().(lark.TaskClient)
	if !ok {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark client does not support task agent operations")
	}
	if err := tc.UnregisterTaskAgent(ctx, bot.Profile); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unregister task agent: %v", err)
	}
	d.setLarkTaskAgentRegistered(bot.ID, false)
	return map[string]any{
		"botId":      bot.ID,
		"registered": false,
	}, nil
}

func (d *Daemon) larkTaskAgentUpdateProfile(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		BotID   string `json:"botId"`
		Content string `json:"content"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	bot, ok := d.larkBotByID(strings.TrimSpace(p.BotID))
	if !ok {
		return nil, rpc.Errorf(rpc.CodeNotFound, "lark bot %q not found", p.BotID)
	}
	if bot.IsUserMode() {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "task agent is only supported in bot identity mode")
	}
	tc, ok := d.larkClient().(lark.TaskClient)
	if !ok {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark client does not support task agent operations")
	}
	if err := tc.UpdateTaskAgentProfile(ctx, bot.Profile, p.Content); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "update task agent profile: %v", err)
	}
	return map[string]any{"botId": bot.ID, "updated": true}, nil
}

func (d *Daemon) setLarkTaskAgentRegistered(botID string, registered bool) {
	d.lark.cfgMu.Lock()
	defer d.lark.cfgMu.Unlock()
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil || cfg.IsReadOnlyFutureVersion() {
		return
	}
	changed := false
	for i := range cfg.Bots {
		if cfg.Bots[i].ID != botID {
			continue
		}
		if cfg.Bots[i].TaskAgent == nil {
			cfg.Bots[i].TaskAgent = &lark.TaskAgentConfig{}
		}
		if cfg.Bots[i].TaskAgent.Registered != registered {
			cfg.Bots[i].TaskAgent.Registered = registered
			changed = true
		}
	}
	if !changed {
		return
	}
	if cfg.SchemaVersion < lark.CurrentSchemaVersion {
		cfg.SchemaVersion = lark.CurrentSchemaVersion
	}
	cfg.Revision++
	if err := lark.SaveConfig(d.cfg.Home, cfg); err == nil {
		if gw := d.larkGateway(); gw != nil {
			gw.Reload(cfg)
		}
	}
}
