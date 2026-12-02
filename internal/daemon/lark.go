package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"posse/internal/agent"
	"posse/internal/collaboration"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

type execModelSnap struct {
	model  string
	effort string
	frozen bool
}

type larkState struct {
	mu         sync.Mutex
	cfgMu      sync.Mutex // 串行化 lark-bots.json 读改写与 Reload，防止并发写丢更新
	gw         *lark.Gateway
	client     lark.Client
	execModels map[string]execModelSnap // 按 execID 记录实时采样与终态冻结，防止停终端或复用 worker 后结果卡错标
}

type larkPermAdapter struct{ d *Daemon }

func (a larkPermAdapter) WatchPermission(req PermRequest) bool {
	gw := a.d.larkGateway()
	if gw == nil {
		return false
	}
	cfgModel, cfgEffort := a.d.configuredModelForTerminal(req.TerminalID)
	model, effort := a.d.resolveLarkModel("", req.Agent, cfgModel, cfgEffort, req.TerminalID, true)
	return gw.WatchPermission(lark.PermNotice{
		ID:         req.ID,
		TerminalID: req.TerminalID,
		Agent:      req.Agent,
		Model:      model,
		Effort:     effort,
		Tool:       req.Tool,
		Summary:    req.Summary,
		RuleLabel:  req.RuleLabel,
	})
}

func (a larkPermAdapter) PermissionResolved(reqID, behavior, source string) {
	if gw := a.d.larkGateway(); gw != nil {
		gw.PermissionResolved(reqID, behavior, source)
	}
}

func (d *Daemon) larkClient() lark.Client {
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	if d.lark.client == nil {
		d.lark.client = &lark.CLIClient{}
	}
	return d.lark.client
}

func (d *Daemon) larkGateway() *lark.Gateway {
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	return d.lark.gw
}

func (d *Daemon) larkStart(ctx context.Context) {
	client := d.larkClient()
	cfg, _ := migrateLarkConfigToRoles(d.cfg.Home, d.store)
	gw := lark.NewGateway(d.cfg.Home, client, larkHost{d: d})
	d.lark.mu.Lock()
	d.lark.gw = gw
	d.lark.mu.Unlock()
	d.perms.SetWatcher(larkPermAdapter{d: d})
	d.perms.SetRootsResolver(d.larkReadOnlyRoots)
	gw.Start(ctx, cfg)
}

// resolveBotRole 按 bot.RoleID 从全局角色库加载最新配置并合并回运行时 BotConfig（角色未配置项保留原值）。
func (d *Daemon) resolveBotRole(bot lark.BotConfig) (lark.BotConfig, *store.Role) {
	if d.store == nil || strings.TrimSpace(bot.RoleID) == "" {
		return bot, nil
	}
	role, err := d.store.FindRole(bot.RoleID)
	if err != nil {
		return bot, nil
	}
	if role.Agent != "" {
		bot.Agent = role.Agent
		bot.Model = role.Model
		bot.Effort = role.Effort
	}
	if role.Description != "" {
		bot.Role = role.Description
	}
	if role.DefaultWorkspaceID != "" && bot.WorkspaceID == "" {
		bot.WorkspaceID = role.DefaultWorkspaceID
	}
	switch role.Permission {
	case store.RolePermSkip:
		bot.PermissionMode = lark.PermSkip
	case store.RolePermAsk, store.RolePermReadOnly:
		bot.PermissionMode = lark.PermAsk
	}
	if len(role.ReadOnlyHosts) > 0 {
		bot.ReadOnlyHosts = append(append([]string(nil), bot.ReadOnlyHosts...), role.ReadOnlyHosts...)
	}
	if len(role.TrustedScripts) > 0 {
		bot.TrustedScripts = append(append([]string(nil), bot.TrustedScripts...), role.TrustedScripts...)
	}
	return bot, &role
}

func (d *Daemon) larkStop() {
	d.perms.SetWatcher(nil)
	d.lark.mu.Lock()
	gw := d.lark.gw
	d.lark.gw = nil
	d.lark.mu.Unlock()
	if gw != nil {
		gw.Stop()
	}
}

func (d *Daemon) larkBotByID(botID string) (lark.BotConfig, bool) {
	if botID == "" {
		return lark.BotConfig{}, false
	}
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		return lark.BotConfig{}, false
	}
	for _, bot := range cfg.Bots {
		if bot.ID == botID {
			return bot, true
		}
	}
	return lark.BotConfig{}, false
}

func (d *Daemon) larkReadOnlyRoots(terminalID string) agent.ScratchRoots {
	roots := agent.DefaultScratchRoots()
	roots.ReadOnlyHosts = nil
	roots.TrustedScripts = nil
	if d.store == nil || terminalID == "" {
		return roots
	}
	if b, ok := (larkHost{d: d}).BindingByTerminal(terminalID); ok {
		if bot, ok := d.larkBotByID(b.BotID); ok {
			bot, _ = d.resolveBotRole(bot)
			roots.ReadOnlyHosts = append(roots.ReadOnlyHosts, bot.ReadOnlyHosts...)
			roots.TrustedScripts = append(roots.TrustedScripts, bot.TrustedScripts...)
		}
	}
	// 同时合并群聊成员关联的全局角色只读白名单
	if meta, ok := d.store.DiscussionTerminal(terminalID); ok && meta.DiscussionID != "" {
		if ms, err := d.store.Members(meta.DiscussionID); err == nil {
			for _, m := range ms {
				if m.Worker == terminalID && m.RoleID != "" {
					if role, rerr := d.store.FindRole(m.RoleID); rerr == nil {
						roots.ReadOnlyHosts = append(roots.ReadOnlyHosts, role.ReadOnlyHosts...)
						roots.TrustedScripts = append(roots.TrustedScripts, role.TrustedScripts...)
					}
					break
				}
			}
		}
	}
	return roots
}

func (d *Daemon) larkLaunchOptions(discKey string) (permOverride string, externalApproval bool, extraEnv []string) {
	if d.store == nil || discKey == "" {
		return "", false, nil
	}
	b, err := d.store.LarkBindingByDiscussion(discKey)
	if err != nil || !b.Active {
		return "", false, nil
	}
	if b.PermissionMode == lark.PermSkip {
		return agent.PermissionSkip, false, nil
	}
	extraEnv = []string{
		"POSSE_LARK_APPROVAL=1",
		"POSSE_LARK_BOT_ID=" + b.BotID,
	}
	var scripts, hosts string
	if bot, ok := d.larkBotByID(b.BotID); ok {
		bot, _ = d.resolveBotRole(bot)
		scripts = strings.Join(bot.TrustedScripts, ":")
		hosts = strings.Join(bot.ReadOnlyHosts, ",")
	}
	extraEnv = append(extraEnv,
		"POSSE_LARK_TRUSTED_SCRIPTS="+scripts,
		"POSSE_LARK_READONLY_HOSTS="+hosts,
	)
	return agent.PermissionAsk, true, extraEnv
}

func (d *Daemon) larkOnExecFinished(discKey, execID, outcome, body string) {
	if execID != "" {
		if x, err := d.store.Execution(execID); err == nil {
			d.freezeExecModel(x.ID, x.Agent, x.Worker)
		}
	}
	if gw := d.larkGateway(); gw != nil && discKey != "" && execID != "" {
		go gw.OnExecFinished(discKey, execID, outcome, body)
	}
}

func (d *Daemon) larkOnQuestion(discKey, execID, questionID, agentName, question string, choices []string, multi bool) {
	if gw := d.larkGateway(); gw != nil && discKey != "" && questionID != "" {
		go gw.OnQuestion(discKey, execID, questionID, agentName, question, choices, multi)
	}
}

func (d *Daemon) larkOnQuestionAnswered(questionID, answer string) {
	if gw := d.larkGateway(); gw != nil && questionID != "" {
		go gw.OnQuestionAnswered(questionID, answer)
	}
}

func (d *Daemon) larkOnDesktopUserMessage(discKey, body string) {
	if gw := d.larkGateway(); gw != nil && discKey != "" && strings.TrimSpace(body) != "" {
		go gw.OnDesktopUserMessage(discKey, body)
	}
}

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
	if err := lark.ValidateBotPolicy(p.Bot.ReadOnlyHosts, p.Bot.TrustedScripts); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	for _, ch := range p.Bot.Chats {
		if err := lark.ValidateChatOverride(ch); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
	}
	bot := lark.NormalizeBot(p.Bot)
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
	hasPrev := false
	for i := range cfg.Bots {
		if cfg.Bots[i].ID == bot.ID {
			prevBot = lark.CloneBot(cfg.Bots[i])
			hasPrev = true
			if p.PreserveChats {
				bot.Chats = prevBot.Chats
			}
			cfg.Bots[i] = bot
			break
		}
	}
	if !hasPrev {
		if err := d.validateEffectiveLarkBot(bot); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
		cfg.Bots = append(cfg.Bots, bot)
	} else {
		if err := d.validateEffectiveLarkBot(bot); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
		for i := range cfg.Bots {
			if cfg.Bots[i].ID == bot.ID {
				cfg.Bots[i] = bot
				break
			}
		}
	}
	if hasPrev {
		var finish func()
		var err error
		ctx, finish, err = d.beginWorkspaceOperation(ctx)
		if err != nil {
			return nil, err
		}
		defer finish()
	}
	cfg.Revision++
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		return nil, err
	}
	if hasPrev {
		d.reconcileLarkBotChanges(ctx, prevBot, bot)
	}
	if gw := d.larkGateway(); gw != nil {
		gw.Reload(cfg)
	}
	return bot, nil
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
	cfg.Revision++
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		return nil, err
	}
	if gw := d.larkGateway(); gw != nil {
		gw.Reload(cfg)
	}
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
	cfg.Revision++
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		return nil, err
	}
	if gw := d.larkGateway(); gw != nil {
		gw.Reload(cfg)
	}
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
	type chatLister interface {
		ListBotChats(ctx context.Context, profile string) (lark.ChatListResult, error)
	}
	lister, ok := d.larkClient().(chatLister)
	if !ok {
		return lark.ChatListResult{}, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := lister.ListBotChats(cctx, bot.Profile)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "lark bot chats: %v", err)
	}
	return res, nil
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

func (d *Daemon) mutateLarkChatOverrideOpts(botID, chatID string, createOnly bool, expectedRev int64, mutate func(*lark.ChatOverride)) (lark.BotConfig, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return lark.BotConfig{}, rpc.Errorf(rpc.CodeBadRequest, "chat ID is required")
	}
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
	cur, found := nextBot.ChatOverrideOf(chatID)
	if found && createOnly {
		return lark.BotConfig{}, rpc.Errorf(rpc.CodeConflict, "group persona for %s already exists", chatID)
	}
	if !found {
		cur = lark.ChatOverride{ChatID: chatID}
	}
	mutate(&cur)
	cur.ChatID = chatID
	cur = lark.NormalizeChatOverride(cur)
	if err := lark.ValidateChatOverride(cur); err != nil {
		return lark.BotConfig{}, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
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
	nextBot = lark.NormalizeBot(nextBot)
	if err := d.validateEffectiveLarkBot(nextBot); err != nil {
		return lark.BotConfig{}, rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	opCtx, finish, err := d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return lark.BotConfig{}, err
	}
	defer finish()
	cfg.Bots[idx] = nextBot
	cfg.Revision++
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		return lark.BotConfig{}, err
	}
	d.reconcileLarkChatBindings(opCtx, prevBot, nextBot, chatID)
	if gw := d.larkGateway(); gw != nil {
		gw.Reload(cfg)
	}
	return nextBot, nil
}

func (d *Daemon) deleteLarkChatOverride(botID, chatID string, expectedRev int64) (lark.BotConfig, error) {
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
	out := make([]lark.ChatOverride, 0, len(nextBot.Chats))
	for _, c := range nextBot.Chats {
		if c.ChatID != chatID {
			out = append(out, c)
		}
	}
	nextBot.Chats = out
	nextBot = lark.NormalizeBot(nextBot)
	opCtx, finish, err := d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return lark.BotConfig{}, err
	}
	defer finish()
	cfg.Bots[idx] = nextBot
	cfg.Revision++
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		return lark.BotConfig{}, err
	}
	d.reconcileLarkChatBindings(opCtx, prevBot, nextBot, chatID)
	if gw := d.larkGateway(); gw != nil {
		gw.Reload(cfg)
	}
	return nextBot, nil
}

func larkEffectiveRuntimeChanged(a, b lark.BotConfig) bool {
	return a.Profile != b.Profile ||
		a.WorkspaceID != b.WorkspaceID ||
		a.Agent != b.Agent ||
		a.Model != b.Model ||
		a.Effort != b.Effort ||
		a.PermissionMode != b.PermissionMode ||
		a.Role != b.Role ||
		a.SessionMode != b.SessionMode
}

func (d *Daemon) reconcileLarkBotChanges(ctx context.Context, prevBot, nextBot lark.BotConfig) {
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

// reconcileLarkChatBindings 在群分身或上级默认配置发生实质变更（profile、工作区、Agent、角色、权限、会话粒度）时，
// 先取消该群旧讨论中尚未启动的排队轮次（防止旧队列在绑定退役后退回全局默认权限启动），
// 再退役旧活跃绑定并清理旧 worker 审批缓存，使下一条消息按新配置与新启动参数生效。
func (d *Daemon) reconcileLarkChatBindings(ctx context.Context, prevBot, nextBot lark.BotConfig, chatID string) {
	prevEff, _ := prevBot.EffectiveForChat(chatID)
	nextEff, _ := nextBot.EffectiveForChat(chatID)
	if !larkEffectiveRuntimeChanged(prevEff, nextEff) {
		return
	}
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return
	}
	defer finish()
	bindings, err := d.store.ListLarkBindings(nextBot.ID)
	if err != nil {
		return
	}
	activeExecs, _ := d.store.ActiveExecutions()
	for _, b := range bindings {
		if b.ChatID != chatID {
			continue
		}
		hasRunning := false
		for _, x := range activeExecs {
			if x.Discussion != b.DiscussionKey {
				continue
			}
			if x.State == store.ExecQueued {
				_, _ = d.store.CancelExecution(x.ID)
				d.larkOnExecFinished(x.Discussion, x.ID, store.ExecStopped, "group configuration changed")
				continue
			}
			hasRunning = true
		}
		if m, err := d.store.Member(b.MemberID); err == nil && m.Worker != "" {
			d.perms.ClearTerminal(m.Worker)
			if !hasRunning {
				d.destroyTerminal(m.Worker, 2*time.Second)
			}
		}
		if !hasRunning {
			_ = d.store.SetArchived(b.DiscussionKey, true, time.Now())
		}
		_ = d.store.DeactivateLarkBinding(b.BotID, b.ChatID, b.ThreadKey)
	}
	d.taskNotify()
}

// --- lark.Host 适配 ---

type larkHost struct{ d *Daemon }

func (h larkHost) EnabledAgents() []string {
	allowed := h.d.enabledAgents()
	if allowed == nil {
		allowed = agent.WithoutDisabled(h.d.cfg.Home, agent.Known)
	}
	var out []string
	for _, a := range allowed {
		if agent.CanJoinDiscussion(a) {
			out = append(out, a)
		}
	}
	return out
}

func (h larkHost) Workspaces() []lark.WorkspaceRef {
	ps, _ := h.d.store.Projects()
	pnames := map[string]string{}
	for _, p := range ps {
		pnames[p.ID] = p.Name
	}
	ws, _ := h.d.store.Workspaces("")
	out := make([]lark.WorkspaceRef, 0, len(ws))
	for _, w := range ws {
		label := w.Name
		if pn := pnames[w.ProjectID]; pn != "" {
			label = pn + "/" + w.Name
		}
		out = append(out, lark.WorkspaceRef{ID: w.ID, Label: label, Path: w.Path})
	}
	return out
}

func (h larkHost) resolveWorkspace(query string) (store.Workspace, error) {
	ws, err := h.d.store.Workspaces("")
	if err != nil {
		return store.Workspace{}, err
	}
	if query == "" {
		if len(ws) == 0 {
			return store.Workspace{}, errors.New("no workspaces registered in Posse")
		}
		return ws[0], nil
	}
	ps, _ := h.d.store.Projects()
	pnames := map[string]string{}
	for _, p := range ps {
		pnames[p.ID] = p.Name
	}
	q := strings.ToLower(strings.TrimSpace(query))
	for _, w := range ws {
		if w.ID == query {
			return w, nil
		}
		pn := pnames[w.ProjectID]
		label := strings.ToLower(pn + "/" + w.Name)
		if label == q || strings.ToLower(pn) == q || strings.ToLower(w.Name) == q {
			return w, nil
		}
	}
	return store.Workspace{}, fmt.Errorf("workspace %q not found", query)
}

func (h larkHost) ActiveBinding(botID, chatID, threadKey string) (store.LarkBinding, error) {
	return h.d.store.ActiveLarkBinding(botID, chatID, threadKey)
}

func (h larkHost) BindingByDiscussion(discKey string) (store.LarkBinding, error) {
	return h.d.store.LarkBindingByDiscussion(discKey)
}

func (h larkHost) BindingByTerminal(termID string) (store.LarkBinding, bool) {
	if termID == "" {
		return store.LarkBinding{}, false
	}
	ms, err := h.d.store.ActiveMembers()
	if err != nil {
		return store.LarkBinding{}, false
	}
	for _, m := range ms {
		if m.Worker == termID {
			b, err := h.d.store.LarkBindingByDiscussion(m.Discussion)
			if err == nil && b.Active {
				return b, true
			}
		}
	}
	return store.LarkBinding{}, false
}

func (h larkHost) EnsureDiscussion(bot lark.BotConfig, chatID, chatType, threadKey, titleHint string) (store.LarkBinding, error) {
	effBot, boundRole := h.d.resolveBotRole(bot)
	if b, err := h.d.store.ActiveLarkBinding(bot.ID, chatID, threadKey); err == nil {
		if disc, err := h.d.store.Discussion(b.DiscussionKey); err == nil && disc.Status != store.DiscussionArchived {
			// 若路由显式切换到了另一已有群聊，重新绑定
			if effBot.DiscussionKey == "" || effBot.DiscussionKey == b.DiscussionKey {
				return b, nil
			}
		}
		_ = h.d.store.DeactivateLarkBinding(bot.ID, chatID, threadKey)
	}

	// 1. 若路由绑定显式指向某个已有未归档 Posse 群聊，直接复用该群聊，不创建孤岛讨论
	if effBot.DiscussionKey != "" {
		if disc, err := h.d.store.Discussion(effBot.DiscussionKey); err == nil && disc.Status == store.DiscussionActive {
			var member store.Member
			var merr error
			if boundRole != nil {
				member, merr = h.d.ensureRoleMember(context.Background(), disc, *boundRole)
			} else {
				ms, _ := h.d.store.Members(disc.Key)
				for _, m := range ms {
					if m.RemovedAt == nil {
						member = m
						break
					}
				}
				if member.ID == "" {
					w, werr := h.resolveWorkspace(cmpOr(effBot.WorkspaceID, disc.WorkspaceID))
					if werr != nil {
						return store.LarkBinding{}, werr
					}
					id, ierr := h.d.identity()
					if ierr != nil {
						return store.LarkBinding{}, ierr
					}
					agentName := effBot.Agent
					if !agent.CanJoinDiscussion(agentName) {
						agentName = "antigravity"
					}
					mid, _, aerr := h.d.store.AddMemberOnce(store.Member{
						ID:          store.NewID("mb_"),
						Discussion:  disc.Key,
						Name:        effBot.Name,
						Agent:       agentName,
						Model:       effBot.Model,
						Effort:      effBot.Effort,
						WorkspaceID: w.ID,
						Role:        effBot.Role,
						Owner:       id.ID,
						CreatedAt:   time.Now(),
					}, "")
					if aerr != nil {
						return store.LarkBinding{}, aerr
					}
					member, merr = h.d.store.Member(mid)
				}
			}
			if merr != nil {
				return store.LarkBinding{}, merr
			}
			b := store.LarkBinding{
				ID:             store.NewID("lb_"),
				BotID:          bot.ID,
				ChatID:         chatID,
				ChatType:       chatType,
				ThreadKey:      threadKey,
				DiscussionKey:  disc.Key,
				MemberID:       member.ID,
				WorkspaceID:    member.WorkspaceID,
				Agent:          member.Agent,
				PermissionMode: effBot.PermissionMode,
				Active:         true,
			}
			if err := h.d.store.SaveLarkBinding(b); err != nil {
				return store.LarkBinding{}, err
			}
			h.d.taskNotify()
			return b, nil
		}
	}

	// 2. 否则新建标准群聊（不再硬拼 [Feishu] 前缀，由 DiscussionSummary.Lark 结构化标识飞书来源）
	w, err := h.resolveWorkspace(effBot.WorkspaceID)
	if err != nil {
		return store.LarkBinding{}, err
	}
	proj, _ := h.d.store.FindProject(w.ProjectID)
	title := strings.TrimSpace(titleHint)
	if title == "" {
		if boundRole != nil && boundRole.Name != "" {
			title = boundRole.Name
		} else {
			title = effBot.Name
		}
	}
	if len([]rune(title)) > 80 {
		title = string([]rune(title)[:79]) + "…"
	}
	id, err := h.d.identity()
	if err != nil {
		return store.LarkBinding{}, err
	}
	local := collaboration.NewDiscussionID()
	disc := store.Discussion{
		Key:         collaboration.RoomKey(id.ID, local),
		LocalID:     local,
		Title:       title,
		Description: "Feishu chat " + chatID,
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		ProjectPath: proj.Path,
		WorkspaceID: w.ID,
		Host:        id.ID,
		CreatedAt:   time.Now(),
	}
	key, err := h.d.store.CreateDiscussion(disc, "")
	if err != nil {
		return store.LarkBinding{}, err
	}
	agentName := effBot.Agent
	modelName := effBot.Model
	effortLevel := effBot.Effort
	if !agent.CanJoinDiscussion(agentName) {
		agentName = "antigravity"
		modelName = ""
		effortLevel = ""
	}
	memberName := effBot.Name
	memberRole := effBot.Role
	var roleID, memberPerm string
	if boundRole != nil {
		roleID = boundRole.ID
		memberPerm = boundRole.Permission
		if boundRole.Name != "" {
			memberName = boundRole.Name
		}
		if boundRole.Description != "" {
			memberRole = boundRole.Description
		}
	}
	m := store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  key,
		Name:        memberName,
		Agent:       agentName,
		Model:       modelName,
		Effort:      effortLevel,
		WorkspaceID: w.ID,
		Role:        memberRole,
		RoleID:      roleID,
		Permission:  memberPerm,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}
	mid, _, err := h.d.store.AddMemberOnce(m, "")
	if err != nil {
		return store.LarkBinding{}, err
	}
	b := store.LarkBinding{
		ID:             store.NewID("lb_"),
		BotID:          bot.ID,
		ChatID:         chatID,
		ChatType:       chatType,
		ThreadKey:      threadKey,
		DiscussionKey:  key,
		MemberID:       mid,
		WorkspaceID:    w.ID,
		Agent:          agentName,
		PermissionMode: effBot.PermissionMode,
		Active:         true,
	}
	if err := h.d.store.SaveLarkBinding(b); err != nil {
		return store.LarkBinding{}, err
	}
	h.d.taskNotify()
	return b, nil
}

func (h larkHost) SwitchAgent(b store.LarkBinding, agentName, model string) (store.LarkBinding, error) {
	agentName = strings.ToLower(strings.TrimSpace(agentName))
	if agentName == "agy" {
		agentName = "antigravity"
	}
	if !agent.CanJoinDiscussion(agentName) {
		return b, fmt.Errorf("agent %q cannot join discussions", agentName)
	}
	if err := h.d.checkEnabled(agentName); err != nil {
		return b, err
	}
	m, err := h.d.store.Member(b.MemberID)
	if err != nil {
		return b, err
	}
	if m.Agent != agentName {
		m.Model = ""
		m.Effort = ""
	} else if model != "" && m.Model != model {
		m.Effort = ""
	}
	m.Agent = agentName
	if model != "" {
		m.Model = model
	}
	_, finish, err := h.d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return b, err
	}
	defer finish()
	old, _, err := h.d.store.UpdateMemberApplyNow(m)
	if err != nil {
		return b, err
	}
	if old.Worker != "" {
		h.d.perms.ClearTerminal(old.Worker)
		h.d.destroyTerminal(old.Worker, 2*time.Second)
	}
	b.Agent = agentName
	if err := h.d.store.SaveLarkBinding(b); err != nil {
		return b, err
	}
	h.d.taskNotify()
	return b, nil
}

func (h larkHost) SwitchWorkspace(b store.LarkBinding, query string) (store.LarkBinding, error) {
	w, err := h.resolveWorkspace(query)
	if err != nil {
		return b, err
	}
	m, err := h.d.store.Member(b.MemberID)
	if err != nil {
		return b, err
	}
	_, finish, err := h.d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return b, err
	}
	defer finish()
	m.WorkspaceID = w.ID
	old, _, err := h.d.store.UpdateMemberApplyNow(m)
	if err != nil {
		return b, err
	}
	if old.Worker != "" {
		h.d.perms.ClearTerminal(old.Worker)
		h.d.destroyTerminal(old.Worker, 2*time.Second)
	}
	b.WorkspaceID = w.ID
	if err := h.d.store.SaveLarkBinding(b); err != nil {
		return b, err
	}
	h.d.taskNotify()
	return b, nil
}

// ResetBinding 实现飞书 /new：在当前群聊原地释放 worker 并推进上下文起始 seq 游标，
// 避免不断归档和批量新建孤岛讨论；若原讨论已归档或不存在，退回停用旧绑定。
func (h larkHost) ResetBinding(botID, chatID, threadKey string) error {
	_, finish, err := h.d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return err
	}
	defer finish()
	b, err := h.d.store.ActiveLarkBinding(botID, chatID, threadKey)
	if err != nil {
		return h.d.store.DeactivateLarkBinding(botID, chatID, threadKey)
	}
	disc, derr := h.d.store.Discussion(b.DiscussionKey)
	if derr != nil || disc.Status == store.DiscussionArchived {
		return h.d.store.DeactivateLarkBinding(botID, chatID, threadKey)
	}
	if m, merr := h.d.store.Member(b.MemberID); merr == nil {
		if m.Worker != "" {
			h.d.perms.ClearTerminal(m.Worker)
			h.d.destroyTerminal(m.Worker, 2*time.Second)
		}
		_, _ = h.d.store.ReleaseWorker(b.MemberID, true)
	}
	// 写入一条轻量上下文重置提示消息并把该成员的 ContextSinceSeq 推进到此消息，后续不再灌入旧历史
	sepMsg, _, _, perr := h.d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key,
		Body:       "--- Context reset (/new) ---",
		ClientID:   "lark-reset-" + store.NewID(""),
		At:         time.Now(),
	})
	sinceSeq := disc.MsgSeq
	if perr == nil && sepMsg.Seq > sinceSeq {
		sinceSeq = sepMsg.Seq
	}
	if b.MemberID != "" {
		_ = h.d.store.SetMemberContextSinceSeq(b.MemberID, sinceSeq)
	}
	h.d.taskNotify()
	return nil
}

func (h larkHost) MemberModel(memberID string) (model, effort string, ok bool) {
	if memberID == "" {
		return "", "", false
	}
	if m, err := h.d.store.Member(memberID); err == nil {
		return m.Model, m.Effort, true
	}
	return "", "", false
}

// validateEffectiveLarkBot 校验机器人自身及每个群分身合并后的模型/思考深度，
// 对已缓存的模型目录额外检查已知模型是否支持目标档位。
func (d *Daemon) validateEffectiveLarkBot(bot lark.BotConfig) error {
	if err := lark.ValidateEffectiveBot(bot); err != nil {
		return err
	}
	norm := lark.NormalizeBot(bot)
	if cat, ok := d.cachedAgentModels(norm.Agent); ok {
		if err := agent.ValidateModelWithCatalog(norm.Agent, agent.Model{Name: norm.Model, Effort: norm.Effort}, &cat); err != nil {
			return err
		}
	}
	for _, ch := range norm.Chats {
		eff, _ := norm.EffectiveForChat(ch.ChatID)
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
	return nil
}

func (h larkHost) PostFromLark(b store.LarkBinding, body, metaHeader string, attachments []string) (string, error) {
	disc, err := h.d.store.Discussion(b.DiscussionKey)
	if err != nil {
		return "", err
	}
	var attIn []discAttachIn
	for _, p := range attachments {
		attIn = append(attIn, discAttachIn{Path: p})
	}
	atts, cleanup, err := h.d.copyAttachments(disc, attIn)
	if err != nil {
		return "", err
	}
	for _, p := range attachments {
		_ = os.Remove(p)
	}
	// 支持飞书群内直接 @角色名（匹配群内活跃成员或本机全局角色库）精准路由，未命中时回退默认绑定成员
	targetID := b.MemberID
	postBody := body
	if mentionName, stripped := extractLeadingRoleMention(body); mentionName != "" {
		if resolved, rerr := h.d.resolveMemberOrRole(context.Background(), disc, mentionName, ""); rerr == nil && resolved.ID != "" {
			targetID = resolved.ID
			postBody = stripped
		}
	}
	fullBody := postBody
	if metaHeader != "" {
		if fullBody != "" {
			fullBody = metaHeader + "\n\n" + fullBody
		} else {
			fullBody = metaHeader
		}
	}
	_, xs, _, err := h.d.store.PostMessageMulti(store.PostInput{
		Discussion:  disc.Key,
		Body:        fullBody,
		Target:      targetID,
		Targets:     []string{targetID},
		ClientID:    "lark-" + store.NewID(""),
		Attachments: atts,
		At:          time.Now(),
	})
	if err != nil {
		cleanup()
		return "", err
	}
	h.d.taskNotify()
	h.d.discKick()
	if len(xs) == 0 {
		return "", errors.New("failed to schedule execution")
	}
	return xs[0].ID, nil
}

func (h larkHost) AnswerQuestion(questionID, body string) error {
	_, err := h.d.answerDiscussion(questionID, body, "lark-"+store.NewID(""))
	return err
}

func (h larkHost) StopExecution(execID string) error {
	x, err := h.d.ownExecSel(execID)
	if err != nil {
		return err
	}
	if !store.ExecActive(x.State) {
		return nil
	}
	_, finish, err := h.d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return err
	}
	defer finish()
	h.d.freezeExecModel(x.ID, x.Agent, x.Worker)
	h.d.finalizeTraceAsync(x.ID, x.Worker)
	h.d.store.EndTask(x.TaskID, store.TaskStopped, nil, store.ExecStopped, "stopped by the user", false, time.Now())
	h.d.destroyTerminal(x.Worker, 2*time.Second)
	h.d.taskNotify()
	h.d.discKick()
	h.d.larkOnExecFinished(x.Discussion, x.ID, store.ExecStopped, "stopped by the user")
	return nil
}

func (h larkHost) RetryExecution(execID string) (string, error) {
	x, err := h.d.ownExecSel(execID)
	if err != nil {
		return "", err
	}
	nx, err := h.d.store.RetryExecution(x.ID, store.NewID("x_")+store.NewID(""), time.Now())
	if err != nil {
		return "", err
	}
	h.d.taskNotify()
	h.d.discKick()
	return nx.ID, nil
}

func (h larkHost) DecidePermission(permID, behavior, source string) bool {
	return h.d.perms.Decide(permID, behavior, source)
}

func (h larkHost) ExecutionSnapshot(execID string) (lark.ExecSnap, bool) {
	x, err := h.d.store.Execution(execID)
	if err != nil {
		return lark.ExecSnap{}, false
	}
	snap := lark.ExecSnap{
		ID:         x.ID,
		Discussion: x.Discussion,
		Agent:      x.Agent,
		Workspace:  x.WorkspaceLabel,
		State:      x.State,
		StartedAt:  x.StartedAt,
		EndedAt:    x.EndedAt,
	}
	cfgModel, cfgEffort := x.Model, x.Effort
	if m, err := h.d.store.Member(x.Member); err == nil {
		snap.MemberName = m.Name
		if cfgModel == "" && cfgEffort == "" && (m.Agent == "" || m.Agent == x.Agent) {
			cfgModel = m.Model
			cfgEffort = m.Effort
		}
	}
	snap.Model, snap.Effort = h.d.resolveLarkModel(x.ID, x.Agent, cfgModel, cfgEffort, x.Worker, store.ExecActive(x.State))
	if counts := h.d.store.ExecTraceCounts([]string{x.ID}); counts[x.ID] > 0 {
		snap.TraceCount = counts[x.ID]
	}
	if store.ExecActive(x.State) {
		if pm := h.d.discProgressFor([]store.Execution{x}); len(pm) > 0 {
			p := pm[x.ID]
			snap.Tool = p.Tool
			snap.ToolInput = p.ToolInput
			snap.Phase = p.Phase
			snap.Subagents = p.Subagents
		}
	}
	return snap, true
}

func (h larkHost) ActiveExecutionFor(discKey string) (lark.ExecSnap, bool) {
	xs, err := h.d.store.ActiveExecutions()
	if err != nil {
		return lark.ExecSnap{}, false
	}
	for _, x := range xs {
		if x.Discussion == discKey {
			return h.ExecutionSnapshot(x.ID)
		}
	}
	return lark.ExecSnap{}, false
}

func (h larkHost) SaveCard(c store.LarkCard) error { return h.d.store.SaveLarkCard(c) }
func (h larkHost) GetCard(kind, refID string) (store.LarkCard, error) {
	return h.d.store.LarkCard(kind, refID)
}
func (h larkHost) CardByMessageID(cardMsgID string) (store.LarkCard, error) {
	return h.d.store.LarkCardByMessageID(cardMsgID)
}
func (h larkHost) QuestionSnapshot(questionID string) (lark.QuestionSnap, bool) {
	q, err := h.d.store.QuestionByTaskMessage(questionID)
	if err != nil {
		return lark.QuestionSnap{}, false
	}
	snap := lark.QuestionSnap{
		Discussion: q.Discussion,
		Execution:  q.Execution,
		Agent:      q.AuthorAgent,
		Body:       q.Body,
		Choices:    q.Choices,
		Multi:      q.Multi,
	}
	if a, err := h.d.store.Answer(questionID); err == nil {
		snap.Answer = a.Body
	}
	return snap, true
}
func (h larkHost) MarkEvent(botID, eventKey string) (bool, error) {
	return h.d.store.MarkLarkEvent(botID, eventKey, time.Now())
}

func (h larkHost) MutateChatOverride(botID, chatID string, mutate func(*lark.ChatOverride)) (lark.BotConfig, error) {
	return h.d.mutateLarkChatOverride(botID, chatID, mutate)
}

// liveReportedModel 仅在终端前台进程与当前会话 ID 均与最近一次 statusline 上报一致时返回实时模型与档位，防止跨进程/跨会话串味。
func (d *Daemon) liveReportedModel(agentName, workerTermID string) (model, effort string) {
	if workerTermID == "" || !strings.EqualFold(strings.TrimSpace(agentName), "antigravity") {
		return "", ""
	}
	s := d.liveSession(workerTermID)
	if s == nil || !s.Running() {
		return "", ""
	}
	pg := s.Foreground()
	curSID := strings.TrimSpace(s.Agent().SessionID)
	s.agyReportMu.Lock()
	if s.agyReportPG > 0 && s.agyReportPG == pg && (curSID == "" || s.agyReportSID == curSID) {
		model = strings.TrimSpace(s.agyReportModel)
		effort = strings.TrimSpace(s.agyReportEffort)
	}
	s.agyReportMu.Unlock()
	return model, effort
}

func (d *Daemon) recordExecModel(execID, model, effort string) {
	if execID == "" || model == "" {
		return
	}
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	if d.lark.execModels == nil {
		d.lark.execModels = map[string]execModelSnap{}
	}
	if cur, ok := d.lark.execModels[execID]; ok && cur.frozen {
		return
	}
	if len(d.lark.execModels) >= 200 {
		for k := range d.lark.execModels {
			delete(d.lark.execModels, k)
			if len(d.lark.execModels) < 150 {
				break
			}
		}
	}
	d.lark.execModels[execID] = execModelSnap{model: model, effort: effort}
}

func (d *Daemon) frozenExecModel(execID string) (model, effort string, ok bool) {
	if execID == "" {
		return "", "", false
	}
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	v, ok := d.lark.execModels[execID]
	return v.model, v.effort, ok && v.model != ""
}

func (d *Daemon) freezeExecModel(execID, agentName, workerTermID string) {
	if execID == "" {
		return
	}
	d.lark.mu.Lock()
	if cur, ok := d.lark.execModels[execID]; ok && cur.frozen {
		d.lark.mu.Unlock()
		return
	}
	d.lark.mu.Unlock()

	m, e := d.liveReportedModel(agentName, workerTermID)

	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	if d.lark.execModels == nil {
		d.lark.execModels = map[string]execModelSnap{}
	}
	if cur, ok := d.lark.execModels[execID]; ok && cur.frozen {
		return
	}
	if m != "" {
		d.lark.execModels[execID] = execModelSnap{model: m, effort: e, frozen: true}
		return
	}
	if cur, ok := d.lark.execModels[execID]; ok && cur.model != "" {
		cur.frozen = true
		d.lark.execModels[execID] = cur
	}
}

func (d *Daemon) configuredModelForTerminal(termID string) (model, effort string) {
	if termID == "" {
		return "", ""
	}
	execFound := false
	if xs, err := d.store.ActiveExecutions(); err == nil {
		for _, x := range xs {
			if x.Worker == termID {
				execFound = true
				model, effort = x.Model, x.Effort
				if model == "" && effort == "" {
					if m, merr := d.store.Member(x.Member); merr == nil && (m.Agent == "" || m.Agent == x.Agent) {
						model = m.Model
						effort = m.Effort
					}
				}
				break
			}
		}
	}
	if !execFound {
		if b, ok := (larkHost{d: d}).BindingByTerminal(termID); ok {
			memberAgent := b.Agent
			memberFound := false
			if m, err := d.store.Member(b.MemberID); err == nil {
				memberFound = true
				if m.Agent != "" {
					memberAgent = m.Agent
				}
				if model == "" && effort == "" {
					model = m.Model
					effort = m.Effort
				}
			}
			if !memberFound && model == "" && effort == "" {
				if gw := d.larkGateway(); gw != nil {
					for _, bot := range gw.Config().Bots {
						if bot.ID == b.BotID {
							effBot, _ := bot.EffectiveForChat(b.ChatID)
							if memberAgent == "" || effBot.Agent == memberAgent {
								model = effBot.Model
								effort = effBot.Effort
							}
							break
						}
					}
				}
			}
		}
	}
	return model, effort
}

// resolveLarkModel 按「本轮实时/冻结上报 > 显式配置 > 本机默认配置」的顺序解析飞书卡片显示的模型与思考档位。
// 一旦拿到实时或冻结上报的模型名，直接以该上报的 (model, effort) 为准（即使 effort 为空也不跨模型拼接旧启动档位）。
func (d *Daemon) resolveLarkModel(execID, agentName, cfgModel, cfgEffort, workerTermID string, active bool) (model, effort string) {
	if active {
		if m, e := d.liveReportedModel(agentName, workerTermID); m != "" {
			d.recordExecModel(execID, m, e)
			return m, e
		}
	} else if m, e, ok := d.frozenExecModel(execID); ok && m != "" {
		return m, e
	}
	model = strings.TrimSpace(cfgModel)
	effort = strings.TrimSpace(cfgEffort)
	if model == "" || effort == "" {
		defModel, defEffort := readDefaultAgentModel(d.agentDataHome(), agentName, model)
		if model == "" {
			model = defModel
		}
		if effort == "" && defEffort != "" {
			effort = defEffort
		}
	}
	return model, effort
}

// readDefaultAgentModel 读取各 agent 本机默认配置中的模型与思考档位，仅作未显式指定且尚未收到实时上报时的兜底。
func readDefaultAgentModel(homeDir, agentName, explicitModel string) (model, effort string) {
	if homeDir == "" {
		return "", ""
	}
	explicitModel = strings.TrimSpace(explicitModel)
	switch strings.ToLower(strings.TrimSpace(agentName)) {
	case "antigravity":
		raw, err := os.ReadFile(filepath.Join(homeDir, ".gemini", "antigravity-cli", "settings.json"))
		if err != nil {
			return "", ""
		}
		var cfg struct {
			Model  string `json:"model"`
			Effort string `json:"effort"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			return "", ""
		}
		defModel := strings.TrimSpace(cfg.Model)
		defEffort := strings.TrimSpace(cfg.Effort)
		if explicitModel != "" && defModel != "" && !strings.EqualFold(explicitModel, defModel) {
			return defModel, ""
		}
		return defModel, defEffort
	case "codex":
		codexDir := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if codexDir == "" {
			codexDir = filepath.Join(homeDir, ".codex")
		}
		var cfg struct {
			Model                string `toml:"model"`
			ModelReasoningEffort string `toml:"model_reasoning_effort"`
		}
		if _, err := toml.DecodeFile(filepath.Join(codexDir, "config.toml"), &cfg); err != nil {
			return "", ""
		}
		model = strings.TrimSpace(cfg.Model)
		effort = strings.TrimSpace(cfg.ModelReasoningEffort)
		if explicitModel != "" && model != "" && !strings.EqualFold(explicitModel, model) {
			return model, ""
		}
		return model, effort
	case "claude":
		claudeDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
		if claudeDir == "" {
			claudeDir = filepath.Join(homeDir, ".claude")
		}
		raw, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
		if err != nil {
			return "", ""
		}
		var cfg struct {
			Model         string `json:"model"`
			EffortLevel   string `json:"effortLevel"`
			ModelSettings map[string]struct {
				EffortLevel string `json:"effortLevel"`
			} `json:"modelSettings"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			return "", ""
		}
		model = strings.TrimSpace(cfg.Model)
		target := explicitModel
		if target == "" {
			target = model
		}
		if target != "" {
			if ms, ok := cfg.ModelSettings[target]; ok && strings.TrimSpace(ms.EffortLevel) != "" {
				effort = strings.TrimSpace(ms.EffortLevel)
			}
		}
		if effort == "" && (explicitModel == "" || model == "" || strings.EqualFold(explicitModel, model)) {
			effort = strings.TrimSpace(cfg.EffortLevel)
		}
		return model, effort
	default:
		return "", ""
	}
}
