package daemon

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
)

type larkState struct {
	mu              sync.Mutex
	cfgMu           sync.Mutex // 串行化 lark-bots.json 读改写与 Reload，防止并发写丢更新
	extQuotaMu      sync.Mutex // 串行化外部单聊并发与频次配额校验，防并发消息 TOCTOU 击穿上限
	extQuotaPending map[string][]time.Time
	gw              *lark.Gateway
	client          lark.Client
	execModels      map[string]execModelSnap // 按 execID 记录实时采样与终态冻结，防止停终端或复用 worker 后结果卡错标
	execModelSeq    uint64
}

type larkPermAdapter struct{ d *Daemon }

func (a larkPermAdapter) WatchPermission(req PermRequest) bool {
	if a.d == nil {
		return false
	}
	if req.ExecID != "" && a.d.isLocalOnlyExec(req.ExecID) {
		return false
	}
	// 安全红线：属于讨论成员 worker 的终端（含绑定飞书群或主人 p2p 单聊的原生机器人），
	// 在无活跃执行轮次（req.ExecID == ""，如终端直输回合或轮次刚结算后的残余 hook）时严禁外发飞书审批卡；
	// 有活跃轮次但未配置专属审批群时，还需经 SyncTarget 核验该轮次确实面向飞书会话。
	isDiscWorker := false
	var member store.Member
	if a.d.store != nil && req.TerminalID != "" {
		if m, err := a.d.store.MemberByWorker(req.TerminalID); err == nil && m.RemovedAt == nil {
			isDiscWorker = true
			member = m
		}
	}
	if !isDiscWorker && req.TerminalID != "" {
		if s := a.d.liveSession(req.TerminalID); s != nil && s.discWorker.Load() {
			isDiscWorker = true
		}
	}
	if isDiscWorker {
		if req.ExecID == "" {
			return false
		}
		if member.Discussion != "" {
			if b, ok := a.d.activeLarkBinding(member.Discussion); ok {
				hasApprovalInbox := false
				if bot, bok := a.d.larkBotByID(b.BotID); bok && bot.EffectiveApprovalChatID() != "" {
					hasApprovalInbox = true
				}
				if !hasApprovalInbox {
					if _, _, _, syncOK := (larkHost{d: a.d}).SyncTarget(member.Discussion, req.ExecID, true); !syncOK {
						return false
					}
				}
			}
		}
	}
	gw := a.d.larkGateway()
	if gw == nil {
		return false
	}
	cfgModel, cfgEffort := a.d.configuredModelForTerminal(req.TerminalID)
	model, effort := a.d.resolveLarkModel("", req.Agent, cfgModel, cfgEffort, req.TerminalID, true)
	return gw.WatchPermission(lark.PermNotice{
		ID:                 req.ID,
		ExecID:             req.ExecID,
		TerminalID:         req.TerminalID,
		CallerOpenID:       req.CallerOpenID,
		Trust:              req.Trust,
		Agent:              req.Agent,
		Model:              model,
		Effort:             effort,
		Workspace:          req.Workspace,
		Tool:               req.Tool,
		Summary:            req.Summary,
		FullCommand:        req.FullCommand,
		BlockedSegments:    req.BlockedSegments,
		RuleLabel:          req.RuleLabel,
		AllowRoundEligible: req.AllowRoundEligible,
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
	cfg, _ := migrateLarkConfig(d.cfg.Home, d.store)
	d.syncBotPolicies()
	gw := lark.NewGateway(d.cfg.Home, client, larkHost{d: d})
	d.lark.mu.Lock()
	d.lark.gw = gw
	d.lark.mu.Unlock()
	d.perms.SetWatcher(larkPermAdapter{d: d})
	d.perms.SetRootsResolver(d.larkReadOnlyRoots)
	gw.Start(ctx, cfg)
}

// resolveLarkTargetBot 按 bot.TargetBotID 从全局机器人库加载最新配置：绑定了全局机器人时 Agent、模型、思考深度和权限只认全局机器人；
// 工作区属于路由，群分身/应用显式指定的优先，没指定才用全局机器人默认工作区。
func (d *Daemon) resolveLarkTargetBot(bot lark.BotConfig) (lark.BotConfig, *store.Bot) {
	if d.store == nil || strings.TrimSpace(bot.TargetBotID) == "" {
		return bot, nil
	}
	target, err := d.store.FindBot(bot.TargetBotID)
	if err != nil {
		log.Printf("lark bot %s: target bot %s not found, falling back to bot defaults", bot.ID, bot.TargetBotID)
		return bot, nil
	}
	bot.Agent = agent.NormalizeName(target.Agent)
	if bot.Agent == "" {
		if name, perr := d.pickDefaultMemberAgent(); perr == nil {
			bot.Agent = name
		} else {
			bot.Agent = "antigravity"
		}
	}
	bot.Model = target.Model
	bot.Effort = target.Effort
	if bot.WorkspaceID == "" {
		bot.WorkspaceID = target.DefaultWorkspaceID
	}
	switch target.Permission {
	case store.BotPermSkip:
		bot.PermissionMode = lark.PermSkip
	case store.BotPermReadOnly:
		bot.PermissionMode = lark.PermReadOnly
	default:
		bot.PermissionMode = lark.PermAsk
	}
	return bot, &target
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
	// 优先读取群聊成员或独立终端关联的全局机器人白名单（单一事实源）
	botBound := false
	if meta, ok := d.store.DiscussionTerminal(terminalID); ok && meta.DiscussionID != "" {
		if ms, err := d.store.Members(meta.DiscussionID); err == nil {
			for _, m := range ms {
				if m.Worker == terminalID && m.BotID != "" {
					botBound = true
					if b, rerr := d.store.FindBot(m.BotID); rerr == nil {
						roots.ReadOnlyHosts = append(roots.ReadOnlyHosts, b.ReadOnlyHosts...)
						roots.TrustedScripts = append(roots.TrustedScripts, b.TrustedScripts...)
						roots.AllowedMCPServers = append(roots.AllowedMCPServers, b.AllowedMCPServers...)
					}
					break
				}
			}
		}
	}
	// 仅对启用中的个人飞书分身活跃绑定会话注入 BoundLarkChatID（防止普通应用机器人借用宿主机个人凭据），
	// 未绑全局机器人时一并回退应用级白名单。
	if b, ok := (larkHost{d: d}).BindingByTerminal(terminalID); ok {
		if bot, ok := d.larkBotByID(b.BotID); ok {
			if bot.IsUserMode() && bot.Enabled {
				if chatID := strings.TrimSpace(b.ChatID); chatID != "" && !strings.EqualFold(b.ChatType, "task") && !strings.HasPrefix(chatID, "task:") {
					if _, hasChat := bot.ChatOverrideOf(chatID); hasChat {
						roots.BoundLarkChatID = chatID
					}
				}
			}
			if !botBound {
				roots.ReadOnlyHosts = append(roots.ReadOnlyHosts, bot.ReadOnlyHosts...)
				roots.TrustedScripts = append(roots.TrustedScripts, bot.TrustedScripts...)
			}
		}
	}
	return roots
}

// activeLarkBinding 返回群聊当前活跃的飞书绑定。
func (d *Daemon) activeLarkBinding(discKey string) (store.LarkBinding, bool) {
	if d.store == nil || discKey == "" {
		return store.LarkBinding{}, false
	}
	b, err := d.store.LarkBindingByDiscussion(discKey)
	if err != nil || !b.Active {
		return store.LarkBinding{}, false
	}
	return b, true
}

// larkApprovalEnv 是飞书审批模式 worker 的环境变量，只带机器人级白名单。
func (d *Daemon) larkApprovalEnv(b store.LarkBinding) []string {
	var scripts, hosts string
	var boundUserChatID string
	if bot, ok := d.larkBotByID(b.BotID); ok {
		scripts = strings.Join(bot.TrustedScripts, ":")
		hosts = strings.Join(bot.ReadOnlyHosts, ",")
		if bot.IsUserMode() && bot.Enabled {
			if chatID := strings.TrimSpace(b.ChatID); chatID != "" && !strings.EqualFold(b.ChatType, "task") && !strings.HasPrefix(chatID, "task:") {
				if _, hasChat := bot.ChatOverrideOf(chatID); hasChat {
					boundUserChatID = chatID
				}
			}
		}
	}
	env := []string{
		"POSSE_LARK_APPROVAL=1",
		"POSSE_LARK_BOT_ID=" + b.BotID,
		"POSSE_LARK_TRUSTED_SCRIPTS=" + scripts,
		"POSSE_LARK_READONLY_HOSTS=" + hosts,
	}
	if boundUserChatID != "" {
		env = append(env, "POSSE_LARK_CHAT_ID="+boundUserChatID)
	}
	return env
}

// larkChatMaxPermission 返回讨论关联飞书会话的启动权限上限（"" 表示不额外收紧）。
// 非主人 1:1 单聊（externalDm）优先采用 ExternalDM.MaxPermission（默认 readonly）。
func (d *Daemon) larkChatMaxPermission(discKey string) string {
	b, ok := d.activeLarkBinding(discKey)
	if !ok {
		return ""
	}
	bot, ok := d.larkBotByID(b.BotID)
	if !ok {
		return ""
	}
	if strings.EqualFold(b.ChatType, "task") {
		return bot.EffectiveTaskMaxPermission(b.IsOwner)
	}
	if strings.EqualFold(b.ChatType, "p2p") && !b.IsOwner && bot.ExternalDM != nil {
		if bot.ExternalDM.MaxPermission != "" {
			return bot.ExternalDM.MaxPermission
		}
		return lark.PermReadOnly
	}
	return bot.EffectiveMaxPermissionForChat(b.ChatID)
}

// larkChatMinSandbox 返回讨论关联飞书会话的沙箱隔离下限（"" 表示不额外收紧）。
// 非主人 1:1 单聊（externalDm）优先采用 ExternalDM.MinSandbox；飞书任务会话走 TaskAgent 独立边界。
func (d *Daemon) larkChatMinSandbox(discKey string) string {
	b, ok := d.activeLarkBinding(discKey)
	if !ok {
		return ""
	}
	bot, ok := d.larkBotByID(b.BotID)
	if !ok {
		return ""
	}
	if strings.EqualFold(b.ChatType, "task") {
		return bot.EffectiveTaskMinSandbox(b.IsOwner)
	}
	if strings.EqualFold(b.ChatType, "p2p") && !b.IsOwner && bot.ExternalDM != nil {
		return bot.ExternalDM.MinSandbox
	}
	return bot.EffectiveMinSandboxForChat(b.ChatID)
}

// effectiveMemberPermission 计算讨论成员在飞书群/外部单聊上限压制后的最终生效权限。
func (d *Daemon) effectiveMemberPermission(discKey, rawPerm string) string {
	rawPerm = strings.TrimSpace(rawPerm)
	if rawPerm == "" {
		return ""
	}
	return lark.CapPermission(rawPerm, d.larkChatMaxPermission(discKey))
}

// effectiveMemberPolicy 计算讨论成员在飞书群/外部单聊权限上限与隔离下限压制后的最终生效策略。
func (d *Daemon) effectiveMemberPolicy(discKey, rawPerm, rawSandbox string) agent.Policy {
	return agent.EffectivePolicy(rawPerm, rawSandbox, d.larkChatMaxPermission(discKey), d.larkChatMinSandbox(discKey), "")
}

// larkChatOwnerBypass 报告讨论关联飞书会话是否允许主人触发 ask 角色时免审（开放群与任务默认关闭）。
func (d *Daemon) larkChatOwnerBypass(discKey string) bool {
	b, ok := d.activeLarkBinding(discKey)
	if !ok {
		return false
	}
	bot, ok := d.larkBotByID(b.BotID)
	if !ok {
		return false
	}
	if strings.EqualFold(b.ChatType, "task") {
		return bot.EffectiveTaskOwnerBypass()
	}
	return bot.EffectiveOwnerBypassForChat(b.ChatID)
}

func (d *Daemon) larkBindingIsUserMode(b store.LarkBinding) bool {
	if b.BotID == "" {
		return false
	}
	bot, ok := d.larkBotByID(b.BotID)
	return ok && bot.IsUserMode()
}

func (d *Daemon) larkDiscIsUserMode(discKey string) bool {
	b, ok := d.activeLarkBinding(discKey)
	return ok && d.larkBindingIsUserMode(b)
}

// larkLaunchOptions 是没带权限的旧成员沿用的绑定级权限与沙箱边界（带权限的成员见 memberLaunchOptions）。
func (d *Daemon) larkLaunchOptions(discKey string) (permOverride, sandboxOverride string, externalApproval bool, extraEnv []string) {
	b, ok := d.activeLarkBinding(discKey)
	if !ok {
		return "", "", false, nil
	}
	eff := agent.EffectivePolicy(b.PermissionMode, "", d.larkChatMaxPermission(discKey), d.larkChatMinSandbox(discKey), "")
	sandboxOverride = eff.Sandbox
	switch eff.Permission {
	case agent.PermissionReadOnly:
		return agent.PermissionReadOnly, sandboxOverride, false, append(d.larkApprovalEnv(b), "POSSE_READONLY=1")
	case agent.PermissionSkip:
		return agent.PermissionSkip, sandboxOverride, false, nil
	default:
		return agent.PermissionAsk, sandboxOverride, true, d.larkApprovalEnv(b)
	}
}

// isLocalOnlyExec 判断该讨论执行轮次（含重试链）是否源自原生机器人纯本地托管子任务回传，
// 命中时严禁经任何飞书路径外发消息、卡片或审批通知（即使绑定了飞书群或主人 p2p 单聊）。
func (d *Daemon) isLocalOnlyExec(execID string) bool {
	if execID == "" || d.store == nil {
		return false
	}
	cur := execID
	seen := make(map[string]bool)
	for cur != "" && len(seen) < 32 {
		if seen[cur] {
			break
		}
		seen[cur] = true
		x, err := d.store.Execution(cur)
		if err != nil {
			break
		}
		if x.Message != "" {
			cid := d.store.DiscMessageClientID(x.Message)
			if store.IsLocalOriginClientID(cid) {
				return true
			}
			if tid := store.OriginResultTaskID(cid); tid != "" {
				if o, oerr := d.store.TaskOrigin(tid); oerr == nil && o.LocalOnly {
					return true
				}
			}
		}
		cur = x.RetryOf
	}
	return false
}

func (d *Daemon) larkOnExecFinished(discKey, execID, outcome, body string, actions ...string) {
	d.larkOnExecFinishedWithCard(discKey, execID, outcome, body, "", actions...)
}

func (d *Daemon) larkOnExecFinishedWithCard(discKey, execID, outcome, body, cardSpec string, actions ...string) {
	if d.isLocalOnlyExec(execID) {
		return
	}
	if execID != "" {
		if x, err := d.store.Execution(execID); err == nil {
			d.freezeExecModel(x.ID, x.Agent, x.Worker)
		}
	}
	if gw := d.larkGateway(); gw != nil && discKey != "" && execID != "" {
		go gw.OnExecFinishedWithCard(discKey, execID, outcome, body, cardSpec, actions...)
	}
}

// larkOnExecFinishedSync 同步刷新终态卡片，供 ResetBinding 在退役绑定前收拢在途进度卡，避免异步竞态留下僵尸卡。
func (d *Daemon) larkOnExecFinishedSync(discKey, execID, outcome, body string) {
	if d.isLocalOnlyExec(execID) {
		return
	}
	if execID != "" {
		if x, err := d.store.Execution(execID); err == nil {
			d.freezeExecModel(x.ID, x.Agent, x.Worker)
		}
	}
	if gw := d.larkGateway(); gw != nil && discKey != "" && execID != "" {
		gw.OnExecFinished(discKey, execID, outcome, body)
	}
}

func (d *Daemon) larkOnQuestion(discKey, execID, questionID, agentName, question string, choices []string, multi bool) {
	if d.isLocalOnlyExec(execID) {
		return
	}
	if gw := d.larkGateway(); gw != nil && discKey != "" && questionID != "" {
		go gw.OnQuestion(discKey, execID, questionID, agentName, question, choices, multi)
	}
}

func (d *Daemon) larkOnQuestionAnswered(questionID, answer string) {
	if gw := d.larkGateway(); gw != nil && questionID != "" {
		go gw.OnQuestionAnswered(questionID, answer)
	}
}

func (d *Daemon) larkOnOriginTaskUpdated(origin store.TaskOrigin) {
	if origin.LocalOnly {
		return
	}
	if gw := d.larkGateway(); gw != nil && origin.DiscussionKey != "" && origin.OriginExec != "" {
		go gw.OnOriginTaskUpdated(origin.DiscussionKey, origin.OriginExec)
	}
}

func (d *Daemon) larkOnDesktopUserMessage(discKey, body string, syncGroup bool) {
	if gw := d.larkGateway(); gw != nil && discKey != "" && strings.TrimSpace(body) != "" {
		go gw.OnDesktopUserMessageWithOptions(discKey, body, syncGroup)
	}
}
