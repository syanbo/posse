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
	maxRoleNameRunes   = 40
	maxRoleDescBytes   = 4000 // 与局域网协作讨论成员 role 上限保持一致（UTF-8 字节）
	maxRoleModelBytes  = 200
	maxRoleEffortBytes = 50
)

type roleSaveParams struct {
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

func (d *Daemon) roleList(ctx context.Context, _ json.RawMessage) (any, error) {
	roles, err := d.store.BotsContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list bots: %v", err)
	}
	return map[string]any{"bots": roles, "roles": roles}, nil
}

func (d *Daemon) roleGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Bot  string `json:"bot"`
		Role string `json:"role"`
		ID   string `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := cmp.Or(strings.TrimSpace(p.Bot), strings.TrimSpace(p.Role))
	var (
		r   store.Bot
		err error
	)
	switch {
	case id != "":
		r, err = d.store.BotContext(ctx, id)
		sel = id
	case sel != "":
		r, err = d.store.FindBotContext(ctx, sel)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "get role: %v", err)
	}
	if info, cerr := d.resolveRoleCaller(ctx, ""); cerr != nil {
		return nil, cerr
	} else if info.Trust == store.TrustExternal && r.ID != info.BotID {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external session cannot inspect another role")
	}
	return r, nil
}

// syncRolePolicies 将全量角色策略原子写入 $POSSE_HOME/role-policies.json，供 CLI Hook 零 RPC 读取。
func (d *Daemon) syncRolePolicies() {
	if d.store == nil || strings.TrimSpace(d.cfg.Home) == "" {
		return
	}
	d.rolePolicyMu.Lock()
	defer d.rolePolicyMu.Unlock()
	roles, err := d.store.Bots()
	if err != nil {
		log.Printf("sync role policies: %v", err)
		return
	}
	policies := make(map[string]agent.BotPolicyEntry, len(roles))
	for _, r := range roles {
		policies[r.ID] = agent.BotPolicyEntry{
			Permission:        r.Permission,
			Sandbox:           r.Sandbox,
			WritePaths:        r.WritePaths,
			ReadOnlyHosts:     r.ReadOnlyHosts,
			TrustedScripts:    r.TrustedScripts,
			AllowedMCPServers: r.AllowedMCPServers,
			AllowedPlugins:    r.AllowedPlugins,
		}
	}
	if err := agent.SaveBotPolicies(d.cfg.Home, policies); err != nil {
		log.Printf("save role policies: %v", err)
	}
}

func (d *Daemon) normalizeRoleParams(p roleSaveParams) (store.Bot, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "role name is required")
	}
	if utf8.RuneCountInString(name) > maxRoleNameRunes {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "role name is too long")
	}
	desc := strings.TrimSpace(p.Description)
	if len(desc) > maxRoleDescBytes {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "role description is too long")
	}
	agentName := strings.ToLower(strings.TrimSpace(p.Agent))
	if agentName != "" {
		agentName = agent.NormalizeName(agentName)
		if !slices.Contains(agent.Known, agentName) {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "unknown agent %q (known: %s)", p.Agent, strings.Join(agent.Known, ", "))
		}
		if !agent.CanJoinDiscussion(agentName) {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "agent %q cannot be used for roles", agentName)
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
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "invalid role color %d", p.Color)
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
		if len(writePaths) > maxRoleWritePaths {
			return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "role has too many write paths")
		}
		for _, wp := range writePaths {
			if !validRoleWritePath(wp) {
				return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "invalid role write path %q", wp)
			}
		}
	}

	model := strings.TrimSpace(p.Model)
	effort := strings.ToLower(strings.TrimSpace(p.Effort))
	if agentName == "" {
		model, effort = "", ""
	}
	if len(model) > maxRoleModelBytes {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "role model is too long")
	}
	if len(effort) > maxRoleEffortBytes {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "role effort is too long")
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

func (d *Daemon) roleSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var p roleSaveParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	role, err := d.normalizeRoleParams(p)
	if err != nil {
		return nil, err
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rawFields)
	_, hasSandboxKey := rawFields["sandbox"]
	var prevBot store.Bot
	hasPrevBot := false
	if role.ID != "" {
		if cur, cerr := d.store.Bot(role.ID); cerr == nil {
			prevBot = cur
			hasPrevBot = true
			// 旧客户端（如未适配 sandbox 字段的移动端）编辑其他字段时保留既有 sandbox，避免静默放宽回 host。
			if !hasSandboxKey && !p.ClearSandbox && role.Sandbox == "" && cur.Sandbox != "" {
				if agent.ValidatePermissionSandbox(role.Permission, cur.Sandbox) == nil {
					role.Sandbox = cur.Sandbox
				}
			}
		}
	}
	// 禁止托管终端子进程新建 skip 机器人、将非 skip 机器人提权到 skip，或放宽既有机器人的 sandbox 边界；
	// 已有 skip 机器人编辑描述/模型等其他字段或降权/收紧边界仍放行。
	if role.Permission == store.BotPermSkip {
		alreadySkip := hasPrevBot && prevBot.Permission == store.BotPermSkip
		if !alreadySkip {
			if err := d.deskRejectTerminalPeer(ctx, "bot.save (permission=skip)"); err != nil {
				return nil, err
			}
		}
	}
	if hasPrevBot {
		oldEff := agent.EffectivePolicy(prevBot.Permission, prevBot.Sandbox, "", "", "")
		newEff := agent.EffectivePolicy(role.Permission, role.Sandbox, "", "", "")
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
		for _, pid := range role.AllowedPlugins {
			if !agent.IsAllowedPluginID(pid, prevPlugins) {
				if err := d.deskRejectTerminalPeer(ctx, "bot.save (widen allowedPlugins)"); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	if p.Soul != nil && len(normalizeRoleText(*p.Soul)) > maxRoleSoulBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role soul is too long")
	}
	if p.Memory != nil && len(normalizeRoleMemoryContent(*p.Memory)) > maxRoleMemoryBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
	}
	// 修改既有全局角色时，同步校验所有引用该角色的飞书连接，防止通过 bot.save 绕过外部只读或 Codex 个人分身红线。
	if role.ID != "" {
		d.lark.cfgMu.Lock()
		lcfg, lerr := lark.LoadConfig(d.cfg.Home)
		d.lark.cfgMu.Unlock()
		if lerr == nil {
			for _, lb := range lcfg.Bots {
				refs := lb.TargetBotID == role.ID ||
					(lb.OwnerDM != nil && lb.OwnerDM.TargetBotID == role.ID) ||
					(lb.ExternalDM != nil && lb.ExternalDM.TargetBotID == role.ID)
				if !refs {
					for _, ch := range lb.Chats {
						if ch.TargetBotID == role.ID {
							refs = true
							break
						}
					}
				}
				if !refs {
					continue
				}
				if verr := d.validateEffectiveLarkBotWithRoleOverride(lb, &role); verr != nil {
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
	if role.ID != "" {
		if cur, cerr := d.store.Bot(role.ID); cerr == nil {
			prevAvatar = cur.Avatar
			prevName = cur.Name
			prevMCP = cur.AllowedMCPServers
			prevPlugins = cur.AllowedPlugins
			hasPrev = true
		}
	}
	if p.AllowedMCPServers == nil && hasPrev {
		// 未显式传 allowedMcpServers 的客户端（如桌面表单未编辑该字段）保留既有 MCP 白名单
		role.AllowedMCPServers = prevMCP
	}
	if p.AllowedPlugins == nil && hasPrev {
		// 未显式传 allowedPlugins 的客户端保留既有插件白名单
		role.AllowedPlugins = prevPlugins
	}
	switch {
	case p.AvatarRemove:
		role.Avatar = ""
	case len(newImg) > 0:
		sha, err := botavatar.Save(d.cfg.Home, newImg)
		if err != nil {
			d.avatarMu.Unlock()
			return nil, rpc.Errorf(rpc.CodeInternal, "save role avatar: %v", err)
		}
		role.Avatar = sha
	case strings.TrimSpace(p.Avatar) != "":
		av := strings.TrimSpace(p.Avatar)
		switch {
		case winkfold.ValidRef(av):
			role.Avatar = av
		case botavatar.ValidSHA(av):
			if botavatar.Has(d.cfg.Home, av) {
				role.Avatar = av
			} else {
				role.Avatar = ""
			}
		default:
			d.avatarMu.Unlock()
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid role avatar")
		}
	case hasPrev:
		// 未传入新图、未清除且未显式指定摘要时保留现有头像，兼容旧客户端与仅改其他字段的调用
		role.Avatar = prevAvatar
	}

	saved, err := d.store.SaveBot(role)
	if err == nil && (saved.Avatar != prevAvatar || len(newImg) > 0 || p.AvatarRemove) {
		d.pruneRoleAvatarsLocked()
	}
	d.avatarMu.Unlock()

	if errors.Is(err, store.ErrBotNameTaken) {
		return nil, rpc.Errorf(rpc.CodeConflict, "role %q already exists", role.Name)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", role.ID)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save role: %v", err)
	}
	// SaveRole 一旦提交成功，无论后续双文件写入是否报 I/O 错，都必须同步策略快照并向既有成员传播配置。
	var fileErr error
	if p.Soul != nil {
		if _, _, serr := d.writeRoleSoul(saved.ID, *p.Soul); serr != nil {
			fileErr = serr
		}
	}
	if p.Memory != nil {
		if _, _, merr := d.writeRoleMemory(saved.ID, *p.Memory); merr != nil && fileErr == nil {
			fileErr = merr
		}
	}
	d.syncRolePolicies()
	pending := 0
	if role.ID != "" {
		pending = d.propagateRole(ctx, saved, prevName)
	}
	d.taskNotify()
	if fileErr != nil {
		return nil, fileErr
	}
	return roleSaveResult{Bot: saved, PendingMembers: pending}, nil
}

// roleAvatar 给手机端按内容摘要读取机器人自定义 PNG 头像（内置 wf: 头像由双端本地直接渲染）。
func (d *Daemon) roleAvatar(ctx context.Context, raw json.RawMessage) (any, error) {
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

// pruneRoleAvatarsLocked 清理不再被任何角色引用的头像文件；调用方须持有 d.avatarMu。
func (d *Daemon) pruneRoleAvatarsLocked() {
	if d.store == nil || d.cfg.Home == "" {
		return
	}
	keep, err := d.store.BotAvatarsInUse()
	if err != nil {
		return
	}
	if err := botavatar.Prune(d.cfg.Home, keep); err != nil {
		log.Printf("prune role avatars: %v", err)
	}
}

// roleSaveResult 在角色字段之外报告还在执行、要等下一个新 worker 才用上新配置的成员数。
type roleSaveResult struct {
	store.Bot
	PendingMembers int `json:"pendingMembers,omitempty"`
}

// propagateRole 把改过的角色同步到本机群聊里绑定它的成员（加入的群聊由房主记公开配置，不在这里改），
// 并刷新指向这些成员的飞书绑定；返回要等当前一轮结束、下个新 worker 才生效的成员数。
func (d *Daemon) propagateRole(ctx context.Context, role store.Bot, prevName string) int {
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
		if m.BotID != role.ID {
			continue
		}
		disc, derr := d.store.Discussion(m.Discussion)
		if derr != nil || disc.Mirror || disc.Status != store.DiscussionActive {
			continue
		}
		out, wait, aerr := d.applyRoleToMember(m, role)
		if aerr != nil {
			log.Printf("role %s: update member %s: %v", role.ID, m.ID, aerr)
			continue
		}
		if disc.BotID == role.ID {
			wsID := disc.WorkspaceID
			if !disc.WorkspacePinned && role.DefaultWorkspaceID != "" && role.DefaultWorkspaceID != out.WorkspaceID {
				if w, werr := d.store.Workspace(role.DefaultWorkspaceID); werr == nil {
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
				nextTitle = role.Name
			}
			if disc.Title != nextTitle || disc.Description != role.Description || (!disc.WorkspacePinned && disc.WorkspaceID != wsID) {
				_ = d.store.UpdateDiscussion(disc.Key, nextTitle, role.Description, wsID)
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

// larkRoleUsages 在 d.lark.cfgMu 保护下列出飞书配置里引用指定角色的机器人与群分身，供 role.usage 与 roleDelete 统一复用。
func (d *Daemon) larkRoleUsages(roleID string) []roleLarkUsage {
	if roleID == "" || d.cfg.Home == "" {
		return nil
	}
	d.lark.cfgMu.Lock()
	cfg, err := lark.LoadConfig(d.cfg.Home)
	d.lark.cfgMu.Unlock()
	if err != nil {
		return nil
	}
	var out []roleLarkUsage
	for _, b := range cfg.Bots {
		botName := cmp.Or(strings.TrimSpace(b.Name), strings.TrimSpace(b.Profile), b.ID)
		if b.TargetBotID == roleID {
			out = append(out, roleLarkUsage{
				BotID:   b.ID,
				BotName: botName,
				Label:   botName,
			})
		}
		for _, ch := range b.Chats {
			if ch.TargetBotID == roleID {
				chatName := cmp.Or(strings.TrimSpace(ch.Name), ch.ChatID)
				out = append(out, roleLarkUsage{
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

// larkRoleReferences 列出飞书配置里仍引用该角色的机器人和群分身（显示名）。
func (d *Daemon) larkRoleReferences(roleID string) []string {
	usages := d.larkRoleUsages(roleID)
	if len(usages) == 0 {
		return nil
	}
	refs := make([]string, 0, len(usages))
	for _, u := range usages {
		refs = append(refs, u.Label)
	}
	return refs
}

func (d *Daemon) roleDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Bot    string `json:"bot"`
		Role   string `json:"role"`
		ID     string `json:"id"`
		Caller string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := cmp.Or(strings.TrimSpace(p.Bot), strings.TrimSpace(p.Role))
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
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find role: %v", err)
	}
	if refs := d.larkRoleReferences(found.ID); len(refs) > 0 {
		return nil, rpc.Errorf(rpc.CodeConflict, "role %q is still used by Feishu bots: %s", found.Name, strings.Join(refs, ", "))
	}
	if scheds, serr := d.store.SchedulesReferencingBot(found.ID); serr == nil && len(scheds) > 0 {
		names := make([]string, 0, len(scheds))
		for _, sc := range scheds {
			names = append(names, cmp.Or(sc.Name, sc.ID))
		}
		return nil, rpc.Errorf(rpc.CodeConflict, "role %q is still used by schedules: %s", found.Name, strings.Join(names, ", "))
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
		d.pruneRoleAvatarsLocked()
	}
	d.avatarMu.Unlock()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "delete role: %v", err)
	}
	d.deleteRoleFiles(found.ID)
	d.syncRolePolicies()
	d.taskNotify()
	return map[string]any{"deleted": found.ID}, nil
}

func (d *Daemon) roleReorder(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		IDs    []string `json:"ids"`
		Caller string   `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	if err := d.store.ReorderBots(p.IDs); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "reorder roles: %v", err)
	}
	d.taskNotify()
	roles, err := d.store.Bots()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list bots: %v", err)
	}
	return map[string]any{"bots": roles, "roles": roles}, nil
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

type rolePresetSeed struct {
	nameEN, descEN string
	prefer         []string
	perm           string
	color          int
}

var starterRolePresets = []rolePresetSeed{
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
	for _, s := range starterRolePresets {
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

func (d *Daemon) defaultRolePresets() []roleSaveParams {
	lang := errtext.SystemLang()
	out := make([]roleSaveParams, 0, len(starterRolePresets))
	for _, s := range starterRolePresets {
		out = append(out, roleSaveParams{
			Name:        errtext.MessageIn(lang, s.nameEN),
			Description: errtext.MessageIn(lang, s.descEN),
			Agent:       d.pickPresetAgent(s.prefer...),
			Permission:  s.perm,
			Color:       s.color,
		})
	}
	return out
}

func (d *Daemon) rolePresets(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Caller string           `json:"caller,omitempty"`
		Bots   []roleSaveParams `json:"bots,omitempty"`
		Roles  []roleSaveParams `json:"roles,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	templates := p.Bots
	if len(templates) == 0 {
		templates = p.Roles
	}
	if len(templates) == 0 {
		templates = d.defaultRolePresets()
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
		role, err := d.normalizeRoleParams(tpl)
		if err != nil {
			return nil, err
		}
		if role.Permission == store.BotPermSkip {
			if err := d.deskRejectTerminalPeer(ctx, "bot.presets (permission=skip)"); err != nil {
				return nil, err
			}
		}
		role.ID = ""
		normalized = append(normalized, role)
	}

	existing, err := d.store.Bots()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	existingNames := make(map[string]bool, len(existing))
	for _, r := range existing {
		existingNames[strings.ToLower(strings.TrimSpace(r.Name))] = true
	}

	added := make([]store.Bot, 0, len(normalized))
	for _, role := range normalized {
		dup := existingNames[strings.ToLower(strings.TrimSpace(role.Name))]
		if !dup {
			for _, alias := range presetAliases(role.Name) {
				if existingNames[strings.ToLower(alias)] {
					dup = true
					break
				}
			}
		}
		if dup {
			continue
		}
		saved, err := d.store.SaveBot(role)
		if errors.Is(err, store.ErrBotNameTaken) {
			continue
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "save preset role: %v", err)
		}
		existingNames[strings.ToLower(strings.TrimSpace(saved.Name))] = true
		added = append(added, saved)
	}
	if len(added) > 0 {
		d.syncRolePolicies()
	}
	roles, err := d.store.Bots()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	return map[string]any{"added": added, "bots": roles, "roles": roles}, nil
}
