package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/botavatar"
	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/winkfold"
)

const (
	maxBotNameRunes   = 40
	maxBotDescBytes   = 4000
	maxBotModelBytes  = 200
	maxBotEffortBytes = 50
)

type botSaveParams struct {
	ID                 string    `json:"id,omitempty"`
	Name               string    `json:"name"`
	Description        string    `json:"description,omitempty"`
	Agent              string    `json:"agent,omitempty"`
	Model              string    `json:"model,omitempty"`
	Effort             string    `json:"effort,omitempty"`
	Permission         string    `json:"permission,omitempty"`   // readonly | ask | skip
	Sandbox            string    `json:"sandbox,omitempty"`      // "" 派生自 permission | readonly | workspace | host
	ClearSandbox       bool      `json:"clearSandbox,omitempty"` // 显式清空 sandbox 回到按 permission 派生
	Color              int       `json:"color"`
	Avatar             string    `json:"avatar,omitempty"`
	AvatarPath         string    `json:"avatarPath,omitempty"`
	AvatarData         []byte    `json:"avatarData,omitempty"`
	AvatarRemove       bool      `json:"avatarRemove,omitempty"`
	DefaultWorkspaceID string    `json:"defaultWorkspaceId,omitempty"`
	ReadOnlyHosts      []string  `json:"readOnlyHosts,omitempty"`
	TrustedScripts     []string  `json:"trustedScripts,omitempty"`
	WritePaths         []string  `json:"writePaths,omitempty"`
	AllowedMCPServers  *[]string `json:"allowedMcpServers,omitempty"`
	AllowedPlugins     *[]string `json:"allowedPlugins,omitempty"`
	Soul               *string   `json:"soul,omitempty"`
	Memory             *string   `json:"memory,omitempty"`
	Caller             string    `json:"caller,omitempty"`
}

func (d *Daemon) botList(ctx context.Context, _ json.RawMessage) (any, error) {
	bots, err := d.store.BotsContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list bots: %v", err)
	}
	return map[string]any{"bots": bots}, nil
}

func (d *Daemon) botGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Bot string `json:"bot"`
		ID  string `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := strings.TrimSpace(p.Bot)
	var (
		b   store.Bot
		err error
	)
	switch {
	case id != "":
		b, err = d.store.BotContext(ctx, id)
		sel = id
	case sel != "":
		b, err = d.store.FindBotContext(ctx, sel)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "bot is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "bot %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "get bot: %v", err)
	}
	if info, cerr := d.resolveBotCaller(ctx, ""); cerr != nil {
		return nil, cerr
	} else if info.Trust == store.TrustExternal && b.ID != info.BotID {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external session cannot inspect another bot")
	}
	return b, nil
}

// syncBotPolicies 将全量机器人策略原子写入 $POSSE_HOME/bot-policies.json，供 CLI Hook 零 RPC 读取。
func (d *Daemon) syncBotPolicies() {
	if d.store == nil || strings.TrimSpace(d.cfg.Home) == "" {
		return
	}
	d.botPolicyMu.Lock()
	defer d.botPolicyMu.Unlock()
	bots, err := d.store.Bots()
	if err != nil {
		log.Printf("sync bot policies: %v", err)
		return
	}
	policies := make(map[string]agent.BotPolicyEntry, len(bots))
	for _, b := range bots {
		policies[b.ID] = agent.BotPolicyEntry{
			Permission:        b.Permission,
			Sandbox:           b.Sandbox,
			WritePaths:        b.WritePaths,
			ReadOnlyHosts:     b.ReadOnlyHosts,
			TrustedScripts:    b.TrustedScripts,
			AllowedMCPServers: b.AllowedMCPServers,
			AllowedPlugins:    b.AllowedPlugins,
		}
	}
	if err := agent.SaveBotPolicies(d.cfg.Home, policies); err != nil {
		log.Printf("save bot policies: %v", err)
	}
}

func (d *Daemon) normalizeBotParams(p botSaveParams) (store.Bot, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "bot name is required")
	}
	if utf8.RuneCountInString(name) > maxBotNameRunes {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "bot name is too long")
	}
	desc := strings.TrimSpace(p.Description)
	if len(desc) > maxBotDescBytes {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "bot description is too long")
	}
	agentName := strings.ToLower(strings.TrimSpace(p.Agent))
	if agentName != "" {
		agentName = agent.NormalizeName(agentName)
		if !slices.Contains(agent.Known, agentName) {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "unknown agent %q (known: %s)", p.Agent, strings.Join(agent.Known, ", "))
		}
		if !agent.CanJoinDiscussion(agentName) {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "agent %q cannot be used for bots", agentName)
		}
	}
	perm := strings.ToLower(strings.TrimSpace(p.Permission))
	if perm == "" {
		perm = store.BotPermAsk
	}
	switch perm {
	case store.BotPermReadOnly, store.BotPermAsk, store.BotPermSkip:
	default:
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "invalid permission %q", p.Permission)
	}
	sandbox := strings.ToLower(strings.TrimSpace(p.Sandbox))
	if p.ClearSandbox {
		sandbox = ""
	}
	if err := agent.ValidatePermissionSandbox(perm, sandbox); err != nil {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	if agentName != "" && perm == store.BotPermReadOnly && !agent.SupportsHardReadOnly(agentName) {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", agentName)
	}
	if p.Color < 0 || p.Color >= store.BotColorCount {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "invalid bot color %d", p.Color)
	}

	wsID := strings.TrimSpace(p.DefaultWorkspaceID)
	if wsID != "" {
		w, err := d.workspace(wsID)
		if err != nil {
			return store.Bot{}, err
		}
		wsID = w.ID
	}

	hosts := cleanStringSlice(p.ReadOnlyHosts)
	scripts := cleanStringSlice(p.TrustedScripts)
	if err := lark.ValidateBotPolicy(hosts, scripts); err != nil {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	var allowedMCP []string
	if p.AllowedMCPServers != nil {
		cleaned, ok := agent.CleanMCPServerNames(*p.AllowedMCPServers)
		if !ok {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "invalid allowedMcpServers entry (use exact MCP server name without wildcards)")
		}
		allowedMCP = cleaned
	}
	var allowedPlugins []string
	if p.AllowedPlugins != nil {
		cleaned, ok := agent.CleanPluginIDs(*p.AllowedPlugins)
		if !ok {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "invalid allowedPlugins entry (use exact plugin ID without wildcards)")
		}
		allowedPlugins = cleaned
	}
	var writePaths []string
	if perm != store.BotPermReadOnly {
		writePaths = cleanStringSlice(p.WritePaths)
		if len(writePaths) > maxBotWritePaths {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "bot has too many write paths")
		}
		for _, wp := range writePaths {
			if !validBotWritePath(wp) {
				return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "invalid bot write path %q", wp)
			}
		}
	}

	model := strings.TrimSpace(p.Model)
	effort := strings.ToLower(strings.TrimSpace(p.Effort))
	if agentName == "" {
		model, effort = "", ""
	}
	if len(model) > maxBotModelBytes {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "bot model is too long")
	}
	if len(effort) > maxBotEffortBytes {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "bot effort is too long")
	}
	if agentName != "" {
		var catPtr *agent.ModelList
		if cat, ok := d.cachedAgentModels(agentName); ok {
			catPtr = &cat
		}
		if err := agent.ValidateModelWithCatalog(agentName, agent.Model{Name: model, Effort: effort}, catPtr); err != nil {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
	}

	return store.Bot{
		ID:                 strings.TrimSpace(p.ID),
		Name:               name,
		Description:        desc,
		Agent:              agentName,
		Model:              model,
		Effort:             effort,
		Permission:         perm,
		Sandbox:            sandbox,
		Color:              p.Color,
		DefaultWorkspaceID: wsID,
		ReadOnlyHosts:      hosts,
		TrustedScripts:     scripts,
		WritePaths:         writePaths,
		AllowedMCPServers:  allowedMCP,
		AllowedPlugins:     allowedPlugins,
	}, nil
}

func cleanStringSlice(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func (d *Daemon) botSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var p botSaveParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyBotMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	bot, err := d.normalizeBotParams(p)
	if err != nil {
		return nil, err
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rawFields)
	_, hasSandboxKey := rawFields["sandbox"]
	var prevBot store.Bot
	hasPrevBot := false
	if bot.ID != "" {
		if cur, cerr := d.store.Bot(bot.ID); cerr == nil {
			prevBot = cur
			hasPrevBot = true
			if !hasSandboxKey && !p.ClearSandbox && bot.Sandbox == "" && cur.Sandbox != "" {
				if agent.ValidatePermissionSandbox(bot.Permission, cur.Sandbox) == nil {
					bot.Sandbox = cur.Sandbox
				}
			}
		}
	}
	// 禁止托管终端子进程新建 skip 机器人、将非 skip 机器人提权到 skip，或放宽既有机器人的 sandbox 边界；
	// 已有 skip 机器人编辑描述/模型等其他字段或降权/收紧边界仍放行。
	if bot.Permission == store.BotPermSkip {
		alreadySkip := hasPrevBot && prevBot.Permission == store.BotPermSkip
		if !alreadySkip {
			if err := d.deskRejectTerminalPeer(ctx, "bot.save (permission=skip)"); err != nil {
				return nil, err
			}
		}
	}
	if hasPrevBot {
		oldEff := agent.EffectivePolicy(prevBot.Permission, prevBot.Sandbox, "", "", "")
		newEff := agent.EffectivePolicy(bot.Permission, bot.Sandbox, "", "", "")
		if agent.SandboxRank(newEff.Sandbox) > agent.SandboxRank(oldEff.Sandbox) {
			if err := d.deskRejectTerminalPeer(ctx, "bot.save (widen sandbox)"); err != nil {
				return nil, err
			}
		}
	}
	// 禁止托管终端子进程为机器人新增任何 allowedPlugins 授权（仅允许桌面端或宿主机直接操作授权；收窄或保持不变放行）。
	if p.AllowedPlugins != nil {
		var prevPlugins []string
		if hasPrevBot {
			prevPlugins = prevBot.AllowedPlugins
		}
		for _, pid := range bot.AllowedPlugins {
			if !agent.IsAllowedPluginID(pid, prevPlugins) {
				if err := d.deskRejectTerminalPeer(ctx, "bot.save (widen allowedPlugins)"); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	if p.Soul != nil && len(normalizeBotText(*p.Soul)) > maxBotSoulBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "bot soul is too long")
	}
	if p.Memory != nil && len(normalizeBotMemoryContent(*p.Memory)) > maxBotMemoryBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "bot memory is too long")
	}
	// 修改既有全局机器人时，同步校验所有引用该机器人的飞书连接，防止通过 bot.save 绕过外部只读或 Codex 个人分身红线。
	if bot.ID != "" {
		d.lark.cfgMu.Lock()
		lcfg, lerr := lark.LoadConfig(d.cfg.Home)
		d.lark.cfgMu.Unlock()
		if lerr == nil {
			for _, lb := range lcfg.Bots {
				refs := lb.TargetBotID == bot.ID ||
					(lb.OwnerDM != nil && lb.OwnerDM.TargetBotID == bot.ID) ||
					(lb.ExternalDM != nil && lb.ExternalDM.TargetBotID == bot.ID) ||
					(lb.TaskAgent != nil && lb.TaskAgent.TargetBotID == bot.ID)
				if !refs {
					for _, ch := range lb.Chats {
						if ch.TargetBotID == bot.ID {
							refs = true
							break
						}
					}
				}
				if !refs {
					continue
				}
				if verr := d.validateEffectiveLarkBotWithRoleOverride(lb, &bot); verr != nil {
					return nil, rpc.Errorf(rpc.CodeBadRequest, "feishu %s: %s", cmp.Or(lb.Name, lb.Profile), verr.Error())
				}
			}
		}
	}

	// 新图片读取与裁剪在锁外执行，避免大图片阻塞其他头像操作
	var newImg []byte
	if !p.AvatarRemove {
		src := p.AvatarData
		if len(src) == 0 && strings.TrimSpace(p.AvatarPath) != "" {
			path := strings.TrimSpace(p.AvatarPath)
			st, err := os.Stat(path)
			if err != nil || !st.Mode().IsRegular() || st.Size() > botavatar.MaxSource {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", botavatar.ErrBadAvatar)
			}
			if src, err = os.ReadFile(path); err != nil {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "read image: %v", err)
			}
		}
		if len(src) > 0 {
			if newImg, err = botavatar.Normalize(src); err != nil {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
			}
		}
	}

	d.avatarMu.Lock()
	var prevAvatar, prevName string
	var prevMCP, prevPlugins []string
	hasPrev := false
	if bot.ID != "" {
		if cur, cerr := d.store.Bot(bot.ID); cerr == nil {
			prevAvatar = cur.Avatar
			prevName = cur.Name
			prevMCP = cur.AllowedMCPServers
			prevPlugins = cur.AllowedPlugins
			hasPrev = true
		}
	}
	if p.AllowedMCPServers == nil && hasPrev {
		bot.AllowedMCPServers = prevMCP
	}
	if p.AllowedPlugins == nil && hasPrev {
		bot.AllowedPlugins = prevPlugins
	}
	switch {
	case p.AvatarRemove:
		bot.Avatar = ""
	case len(newImg) > 0:
		sha, err := botavatar.Save(d.cfg.Home, newImg)
		if err != nil {
			d.avatarMu.Unlock()
			return nil, rpc.Errorf(rpc.CodeInternal, "save bot avatar: %v", err)
		}
		bot.Avatar = sha
	case strings.TrimSpace(p.Avatar) != "":
		av := strings.TrimSpace(p.Avatar)
		switch {
		case winkfold.ValidRef(av):
			bot.Avatar = av
		case botavatar.ValidSHA(av):
			if botavatar.Has(d.cfg.Home, av) {
				bot.Avatar = av
			} else {
				bot.Avatar = ""
			}
		default:
			d.avatarMu.Unlock()
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bot avatar")
		}
	case hasPrev:
		bot.Avatar = prevAvatar
	}

	saved, err := d.store.SaveBot(bot)
	if err == nil && (saved.Avatar != prevAvatar || len(newImg) > 0 || p.AvatarRemove) {
		d.pruneBotAvatarsLocked()
	}
	d.avatarMu.Unlock()

	if errors.Is(err, store.ErrBotNameTaken) {
		return nil, rpc.Errorf(rpc.CodeConflict, "bot %q already exists", bot.Name)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "bot %q not found", bot.ID)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save bot: %v", err)
	}
	// SaveBot 一旦提交成功，无论后续双文件写入是否报 I/O 错，都必须同步策略快照并向既有成员传播配置。
	var fileErr error
	if p.Soul != nil {
		if _, _, serr := d.writeBotSoul(saved.ID, *p.Soul); serr != nil {
			fileErr = serr
		}
	}
	if p.Memory != nil {
		if _, _, merr := d.writeBotMemory(saved.ID, *p.Memory); merr != nil && fileErr == nil {
			fileErr = merr
		}
	}
	d.syncBotPolicies()
	pending := 0
	if bot.ID != "" {
		pending = d.propagateBot(ctx, saved, prevName)
	}
	d.taskNotify()
	if fileErr != nil {
		return nil, fileErr
	}
	return botSaveResult{Bot: saved, PendingMembers: pending}, nil
}

// botAvatar 给手机端按内容摘要读取机器人自定义 PNG 头像（内置 wf: 头像由双端本地直接渲染）。
func (d *Daemon) botAvatar(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SHA string `json:"sha"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	b, err := botavatar.Read(d.cfg.Home, p.SHA)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "avatar not found")
	}
	return map[string]any{"sha": p.SHA, "data": b}, nil
}

// pruneBotAvatarsLocked 清理不再被任何机器人引用的头像文件；调用方须持有 d.avatarMu。
func (d *Daemon) pruneBotAvatarsLocked() {
	if d.store == nil || d.cfg.Home == "" {
		return
	}
	keep, err := d.store.BotAvatarsInUse()
	if err != nil {
		return
	}
	if err := botavatar.Prune(d.cfg.Home, keep); err != nil {
		log.Printf("prune bot avatars: %v", err)
	}
}

// botSaveResult 在机器人字段之外报告还在执行、要等下一个新 worker 才用上新配置的成员数。
type botSaveResult struct {
	store.Bot
	PendingMembers int `json:"pendingMembers,omitempty"`
}

// propagateBot 把改过的机器人同步到本机群聊里绑定它的成员，
// 并刷新指向这些成员的飞书绑定；返回要等当前一轮结束、下个新 worker 才生效的成员数。
func (d *Daemon) propagateBot(ctx context.Context, bot store.Bot, prevName string) int {
	ms, err := d.store.ActiveMembers()
	if err != nil {
		return 0
	}
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return 0
	}
	defer finish()
	pending := 0
	changed := false
	for _, m := range ms {
		if m.BotID != bot.ID {
			continue
		}
		disc, derr := d.store.Discussion(m.Discussion)
		if derr != nil || disc.Status != store.DiscussionActive {
			continue
		}
		out, wait, aerr := d.applyBotToMember(m, bot)
		if aerr != nil {
			log.Printf("bot %s: update member %s: %v", bot.ID, m.ID, aerr)
			continue
		}
		if disc.BotID == bot.ID {
			wsID := disc.WorkspaceID
			if !disc.WorkspacePinned && bot.DefaultWorkspaceID != "" && bot.DefaultWorkspaceID != out.WorkspaceID {
				if w, werr := d.store.Workspace(bot.DefaultWorkspaceID); werr == nil {
					wsID = w.ID
					next := out
					next.WorkspaceID = w.ID
					next.WorkspaceLabel = d.workspaceLabel(w)
					if updated, wwait, cerr := d.commitMemberConfig(out, next); cerr == nil {
						out = updated
						if wwait {
							wait = true
						}
					}
					proj, _ := d.store.FindProject(w.ProjectID)
					_ = d.store.UpdateDiscussionWorkspace(disc.Key, proj.ID, proj.Name, proj.Path, w.ID, false)
				}
			}
			// 补充空标题或同步仍沿用旧机器人名的默认会话，不覆盖并行会话各自独立起好的标题与手动固定的工作项目。
			nextTitle := disc.Title
			curTitle := strings.TrimSpace(nextTitle)
			if curTitle == "" || (strings.TrimSpace(prevName) != "" && curTitle == strings.TrimSpace(prevName)) {
				nextTitle = bot.Name
			}
			if disc.Title != nextTitle || disc.Description != bot.Description || (!disc.WorkspacePinned && disc.WorkspaceID != wsID) {
				_ = d.store.UpdateDiscussion(disc.Key, nextTitle, bot.Description, wsID)
			}
		}
		if wait {
			pending++
		}
		changed = true
		d.refreshLarkBindingsForMember(out)
	}
	if changed {
		d.taskNotify()
	}
	return pending
}

// larkBotUsages 在 d.lark.cfgMu 保护下列出飞书配置里引用指定机器人的应用与群分身，供 bot.usage 与 botDelete 统一复用。
func (d *Daemon) larkBotUsages(botID string) []botLarkUsage {
	if botID == "" || d.cfg.Home == "" {
		return nil
	}
	d.lark.cfgMu.Lock()
	cfg, err := lark.LoadConfig(d.cfg.Home)
	d.lark.cfgMu.Unlock()
	if err != nil {
		return nil
	}
	var out []botLarkUsage
	for _, b := range cfg.Bots {
		botName := cmp.Or(strings.TrimSpace(b.Name), strings.TrimSpace(b.Profile), b.ID)
		if !b.IsUserMode() {
			if b.TargetBotID == botID {
				out = append(out, botLarkUsage{
					BotID:   b.ID,
					BotName: botName,
					Label:   botName,
				})
			}
			// NormalizeBot / v5 迁移会使 OwnerDM.TargetBotID 与顶层 TargetBotID 同值，仅在指向不同角色时单独计入，避免双计引用。
			if b.OwnerDM != nil && b.OwnerDM.TargetBotID == botID && b.OwnerDM.TargetBotID != b.TargetBotID {
				out = append(out, botLarkUsage{
					BotID:   b.ID,
					BotName: botName,
					Label:   botName + " / Owner DM",
				})
			}
			if b.ExternalDM != nil && b.ExternalDM.TargetBotID == botID {
				out = append(out, botLarkUsage{
					BotID:   b.ID,
					BotName: botName,
					Label:   botName + " / External DM",
				})
			}
			if b.TaskAgent != nil && b.TaskAgent.TargetBotID == botID {
				out = append(out, botLarkUsage{
					BotID:   b.ID,
					BotName: botName,
					Label:   botName + " / Task Agent",
				})
			}
		}
		for _, ch := range b.Chats {
			if ch.TargetBotID == botID {
				chatName := cmp.Or(strings.TrimSpace(ch.Name), ch.ChatID)
				out = append(out, botLarkUsage{
					BotID:    b.ID,
					BotName:  botName,
					ChatID:   ch.ChatID,
					ChatName: chatName,
					Label:    botName + " / " + chatName,
				})
			}
		}
	}
	return out
}

// larkBotReferences 列出飞书配置里仍引用该机器人的应用和群分身（显示名）。
func (d *Daemon) larkBotReferences(botID string) []string {
	usages := d.larkBotUsages(botID)
	if len(usages) == 0 {
		return nil
	}
	refs := make([]string, 0, len(usages))
	for _, u := range usages {
		refs = append(refs, u.Label)
	}
	return refs
}

func (d *Daemon) botDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Bot    string `json:"bot"`
		ID     string `json:"id"`
		Caller string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyBotMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := strings.TrimSpace(p.Bot)
	var (
		found store.Bot
		err   error
	)
	switch {
	case id != "":
		found, err = d.store.Bot(id)
		sel = id
	case sel != "":
		found, err = d.store.FindBot(sel)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "bot is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "bot %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find bot: %v", err)
	}
	if refs := d.larkBotReferences(found.ID); len(refs) > 0 {
		return nil, rpc.Errorf(rpc.CodeConflict, "bot %q is still used by Feishu bots: %s", found.Name, strings.Join(refs, ", "))
	}
	if scheds, serr := d.store.SchedulesReferencingBot(found.ID); serr == nil && len(scheds) > 0 {
		names := make([]string, 0, len(scheds))
		for _, sc := range scheds {
			names = append(names, cmp.Or(sc.Name, sc.ID))
		}
		return nil, rpc.Errorf(rpc.CodeConflict, "bot %q is still used by schedules: %s", found.Name, strings.Join(names, ", "))
	}
	// 删除机器人前先归档并清理其名下全部活跃并行 1:1 直聊及后台 worker，避免遗留僵尸直聊或孤儿终端
	d.botChatMu.Lock()
	if dms, derr := d.store.ActiveBotChats(found.ID); derr == nil {
		for _, dm := range dms {
			if aerr := d.archiveBotChatLocked(ctx, dm.Key, "bot deleted"); aerr != nil {
				d.botChatMu.Unlock()
				return nil, rpc.Errorf(rpc.CodeInternal, "archive bot chat: %v", aerr)
			}
		}
	}
	d.botChatMu.Unlock()
	d.avatarMu.Lock()
	err = d.store.DeleteBot(found.ID)
	if err == nil && found.Avatar != "" {
		d.pruneBotAvatarsLocked()
	}
	d.avatarMu.Unlock()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "delete bot: %v", err)
	}
	d.deleteBotFiles(found.ID)
	d.syncBotPolicies()
	d.taskNotify()
	return map[string]any{"deleted": found.ID}, nil
}

func (d *Daemon) botReorder(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		IDs    []string `json:"ids"`
		Caller string   `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyBotMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	if err := d.store.ReorderBots(p.IDs); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "reorder bots: %v", err)
	}
	d.taskNotify()
	bots, err := d.store.Bots()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list bots: %v", err)
	}
	return map[string]any{"bots": bots}, nil
}

// pickPresetAgent 按优先顺序挑一个已启用（且已安装）并支持群聊的 Agent；都未启用时退回首选项。
func (d *Daemon) pickPresetAgent(prefer ...string) string {
	enabled := d.enabledAgents()
	installedKnown := d.installedAgents() != nil
	order := append(append([]string(nil), prefer...), agent.SortByOrder(d.cfg.Home, agent.Known)...)
	for _, name := range order {
		if !agent.CanJoinDiscussion(name) {
			continue
		}
		if len(enabled) > 0 && !slices.Contains(enabled, name) {
			continue
		}
		if installedKnown && !d.agentInstalled(name) {
			continue
		}
		return name
	}
	if len(prefer) > 0 {
		return prefer[0]
	}
	return agent.Known[0]
}

type botPresetSeed struct {
	nameEN, descEN string
	prefer         []string
	perm           string
	color          int
}

var starterBotPresets = []botPresetSeed{
	{
		nameEN: "Architect",
		descEN: "Clarify requirements, evaluate tradeoffs, and produce actionable plans without modifying files.",
		prefer: []string{"claude", "antigravity", "codex"},
		perm:   store.BotPermReadOnly,
		color:  0,
	},
	{
		nameEN: "Frontend",
		descEN: "Implement UI layouts, interactions, and styling following the repository design conventions.",
		prefer: []string{"claude", "antigravity", "grok"},
		perm:   store.BotPermAsk,
		color:  1,
	},
	{
		nameEN: "Backend",
		descEN: "Design data models, RPC/API contracts, concurrency safety, and targeted unit tests.",
		prefer: []string{"codex", "claude", "antigravity"},
		perm:   store.BotPermAsk,
		color:  2,
	},
	{
		nameEN: "Reviewer",
		descEN: "Audit code changes for regressions, edge cases, security risks, and test coverage without editing files.",
		prefer: []string{"codex", "claude", "antigravity"},
		perm:   store.BotPermReadOnly,
		color:  3,
	},
}

// presetAliases 返回某推荐预设名在各界面语言下的同义别名列表，防止先 CLI 后桌面端（或切换语言后）重复导入同一套预设。
func presetAliases(name string) []string {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, s := range starterBotPresets {
		zh := errtext.MessageIn(errtext.ZH, s.nameEN)
		if low == strings.ToLower(s.nameEN) || (zh != "" && low == strings.ToLower(zh)) {
			if zh != "" && !strings.EqualFold(zh, s.nameEN) {
				return []string{s.nameEN, zh}
			}
			return []string{s.nameEN}
		}
	}
	return nil
}

func (d *Daemon) defaultBotPresets() []botSaveParams {
	lang := errtext.SystemLang()
	out := make([]botSaveParams, 0, len(starterBotPresets))
	for _, s := range starterBotPresets {
		out = append(out, botSaveParams{
			Name:        errtext.MessageIn(lang, s.nameEN),
			Description: errtext.MessageIn(lang, s.descEN),
			Agent:       d.pickPresetAgent(s.prefer...),
			Permission:  s.perm,
			Color:       s.color,
		})
	}
	return out
}

func (d *Daemon) botPresets(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Caller string          `json:"caller,omitempty"`
		Bots   []botSaveParams `json:"bots,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	if err := d.rejectReadOnlyBotMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	templates := p.Bots
	if len(templates) == 0 {
		templates = d.defaultBotPresets()
	} else {
		// 界面传入本地化预设时，若未指定 Agent 则自动匹配本机可用 Agent
		for i := range templates {
			if strings.TrimSpace(templates[i].Agent) == "" {
				switch i {
				case 0:
					templates[i].Agent = d.pickPresetAgent("claude", "antigravity", "codex")
				case 1:
					templates[i].Agent = d.pickPresetAgent("claude", "antigravity", "grok")
				case 2:
					templates[i].Agent = d.pickPresetAgent("codex", "claude", "antigravity")
				default:
					templates[i].Agent = d.pickPresetAgent("codex", "claude", "antigravity")
				}
			}
		}
	}

	// 先全量校验，避免中途出错造成半截写入
	normalized := make([]store.Bot, 0, len(templates))
	for _, tpl := range templates {
		bot, err := d.normalizeBotParams(tpl)
		if err != nil {
			return nil, err
		}
		if bot.Permission == store.BotPermSkip {
			if err := d.deskRejectTerminalPeer(ctx, "bot.presets (permission=skip)"); err != nil {
				return nil, err
			}
		}
		bot.ID = ""
		normalized = append(normalized, bot)
	}

	existing, err := d.store.Bots()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list bots: %v", err)
	}
	existingNames := make(map[string]bool, len(existing))
	for _, r := range existing {
		existingNames[strings.ToLower(strings.TrimSpace(r.Name))] = true
	}

	added := make([]store.Bot, 0, len(normalized))
	for _, bot := range normalized {
		dup := existingNames[strings.ToLower(strings.TrimSpace(bot.Name))]
		if !dup {
			for _, alias := range presetAliases(bot.Name) {
				if existingNames[strings.ToLower(alias)] {
					dup = true
					break
				}
			}
		}
		if dup {
			continue
		}
		saved, err := d.store.SaveBot(bot)
		if errors.Is(err, store.ErrBotNameTaken) {
			continue
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "save preset bot: %v", err)
		}
		existingNames[strings.ToLower(strings.TrimSpace(saved.Name))] = true
		added = append(added, saved)
	}
	if len(added) > 0 {
		d.syncBotPolicies()
	}
	bots, err := d.store.Bots()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list bots: %v", err)
	}
	return map[string]any{"added": added, "bots": bots}, nil
}
