package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	maxRoleNameRunes   = 40
	maxRoleDescBytes   = 4000 // 与局域网协作讨论成员 role 上限保持一致（UTF-8 字节）
	maxRoleModelBytes  = 200
	maxRoleEffortBytes = 50
)

type roleSaveParams struct {
	ID                 string   `json:"id,omitempty"`
	Name               string   `json:"name"`
	Description        string   `json:"description,omitempty"`
	Agent              string   `json:"agent,omitempty"`
	Model              string   `json:"model,omitempty"`
	Effort             string   `json:"effort,omitempty"`
	Permission         string   `json:"permission,omitempty"` // readonly | ask | skip
	Color              int      `json:"color"`
	DefaultWorkspaceID string   `json:"defaultWorkspaceId,omitempty"`
	ReadOnlyHosts      []string `json:"readOnlyHosts,omitempty"`
	TrustedScripts     []string `json:"trustedScripts,omitempty"`
}

func (d *Daemon) roleList(_ context.Context, _ json.RawMessage) (any, error) {
	roles, err := d.store.Roles()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	return map[string]any{"roles": roles}, nil
}

func (d *Daemon) roleGet(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Role string `json:"role"`
		ID   string `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := strings.TrimSpace(p.Role)
	var (
		r   store.Role
		err error
	)
	switch {
	case id != "":
		r, err = d.store.Role(id)
		sel = id
	case sel != "":
		r, err = d.store.FindRole(sel)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "get role: %v", err)
	}
	return r, nil
}

func (d *Daemon) normalizeRoleParams(p roleSaveParams) (store.Role, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "role name is required")
	}
	if utf8.RuneCountInString(name) > maxRoleNameRunes {
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "role name is too long")
	}
	desc := strings.TrimSpace(p.Description)
	if len(desc) > maxRoleDescBytes {
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "role description is too long")
	}
	agentName := strings.ToLower(strings.TrimSpace(p.Agent))
	if agentName != "" {
		agentName = agent.NormalizeName(agentName)
		if !slices.Contains(agent.Known, agentName) {
			return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "unknown agent %q (known: %s)", p.Agent, strings.Join(agent.Known, ", "))
		}
		if !agent.CanJoinDiscussion(agentName) {
			return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "agent %q cannot be used for roles", agentName)
		}
	}
	perm := strings.ToLower(strings.TrimSpace(p.Permission))
	if perm == "" {
		perm = store.RolePermAsk
	}
	switch perm {
	case store.RolePermReadOnly, store.RolePermAsk, store.RolePermSkip:
	default:
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "invalid permission %q", p.Permission)
	}
	if p.Color < 0 || p.Color >= store.RoleColorCount {
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "invalid role color %d", p.Color)
	}

	wsID := strings.TrimSpace(p.DefaultWorkspaceID)
	if wsID != "" {
		w, err := d.workspace(wsID)
		if err != nil {
			return store.Role{}, err
		}
		wsID = w.ID
	}

	hosts := cleanStringSlice(p.ReadOnlyHosts)
	scripts := cleanStringSlice(p.TrustedScripts)
	if err := lark.ValidateBotPolicy(hosts, scripts); err != nil {
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}

	model := strings.TrimSpace(p.Model)
	effort := strings.ToLower(strings.TrimSpace(p.Effort))
	if agentName == "" {
		model, effort = "", ""
	}
	if len(model) > maxRoleModelBytes {
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "role model is too long")
	}
	if len(effort) > maxRoleEffortBytes {
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "role effort is too long")
	}
	if agentName != "" {
		var catPtr *agent.ModelList
		if cat, ok := d.cachedAgentModels(agentName); ok {
			catPtr = &cat
		}
		if err := agent.ValidateModelWithCatalog(agentName, agent.Model{Name: model, Effort: effort}, catPtr); err != nil {
			return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
	}

	return store.Role{
		ID:                 strings.TrimSpace(p.ID),
		Name:               name,
		Description:        desc,
		Agent:              agentName,
		Model:              model,
		Effort:             effort,
		Permission:         perm,
		Color:              p.Color,
		DefaultWorkspaceID: wsID,
		ReadOnlyHosts:      hosts,
		TrustedScripts:     scripts,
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
	role, err := d.normalizeRoleParams(p)
	if err != nil {
		return nil, err
	}
	saved, err := d.store.SaveRole(role)
	if errors.Is(err, store.ErrRoleNameTaken) {
		return nil, rpc.Errorf(rpc.CodeConflict, "role %q already exists", role.Name)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", role.ID)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save role: %v", err)
	}
	pending := 0
	if role.ID != "" {
		pending = d.propagateRole(ctx, saved)
	}
	return roleSaveResult{Role: saved, PendingMembers: pending}, nil
}

// roleSaveResult 在角色字段之外报告还在执行、要等下一个新 worker 才用上新配置的成员数。
type roleSaveResult struct {
	store.Role
	PendingMembers int `json:"pendingMembers,omitempty"`
}

// propagateRole 把改过的角色同步到本机群聊里绑定它的成员（加入的群聊由房主记公开配置，不在这里改），
// 并刷新指向这些成员的飞书绑定；返回要等当前一轮结束、下个新 worker 才生效的成员数。
func (d *Daemon) propagateRole(ctx context.Context, role store.Role) int {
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
		if m.RoleID != role.ID {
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

// larkRoleReferences 列出飞书配置里仍引用该角色的机器人和群分身（显示名）。
func (d *Daemon) larkRoleReferences(roleID string) []string {
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		return nil
	}
	var refs []string
	for _, b := range cfg.Bots {
		if b.RoleID == roleID {
			refs = append(refs, b.Name)
		}
		for _, ch := range b.Chats {
			if ch.RoleID == roleID {
				refs = append(refs, b.Name+" / "+cmp.Or(ch.Name, ch.ChatID))
			}
		}
	}
	return refs
}

func (d *Daemon) roleDelete(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Role string `json:"role"`
		ID   string `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := strings.TrimSpace(p.Role)
	var (
		found store.Role
		err   error
	)
	switch {
	case id != "":
		found, err = d.store.Role(id)
		sel = id
	case sel != "":
		found, err = d.store.FindRole(sel)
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
	if err := d.store.DeleteRole(found.ID); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "delete role: %v", err)
	}
	return map[string]any{"deleted": found.ID}, nil
}

func (d *Daemon) roleReorder(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		IDs []string `json:"ids"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.store.ReorderRoles(p.IDs); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "reorder roles: %v", err)
	}
	roles, err := d.store.Roles()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	return map[string]any{"roles": roles}, nil
}

// pickPresetAgent 按优先顺序挑一个已启用（且已安装）并支持群聊的 Agent；都未启用时退回首选项。
func (d *Daemon) pickPresetAgent(prefer ...string) string {
	enabled := d.enabledAgents()
	installedKnown := d.installedAgents() != nil
	order := append(append([]string(nil), prefer...), "claude", "codex", "antigravity", "cursor", "grok")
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
	return "claude"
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
		perm:   store.RolePermReadOnly,
		color:  0,
	},
	{
		nameEN: "Frontend",
		descEN: "Implement UI layouts, interactions, and styling following the repository design conventions.",
		prefer: []string{"claude", "antigravity", "cursor"},
		perm:   store.RolePermAsk,
		color:  1,
	},
	{
		nameEN: "Backend",
		descEN: "Design data models, RPC/API contracts, concurrency safety, and targeted unit tests.",
		prefer: []string{"codex", "claude", "antigravity"},
		perm:   store.RolePermAsk,
		color:  2,
	},
	{
		nameEN: "Reviewer",
		descEN: "Audit code changes for regressions, edge cases, security risks, and test coverage without editing files.",
		prefer: []string{"codex", "claude", "antigravity"},
		perm:   store.RolePermReadOnly,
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

func (d *Daemon) rolePresets(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Roles []roleSaveParams `json:"roles,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	templates := p.Roles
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
					templates[i].Agent = d.pickPresetAgent("claude", "antigravity", "cursor")
				case 2:
					templates[i].Agent = d.pickPresetAgent("codex", "claude", "antigravity")
				default:
					templates[i].Agent = d.pickPresetAgent("codex", "claude", "antigravity")
				}
			}
		}
	}

	// 先全量校验，避免中途出错造成半截写入
	normalized := make([]store.Role, 0, len(templates))
	for _, tpl := range templates {
		role, err := d.normalizeRoleParams(tpl)
		if err != nil {
			return nil, err
		}
		role.ID = ""
		normalized = append(normalized, role)
	}

	existing, err := d.store.Roles()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	existingNames := make(map[string]bool, len(existing))
	for _, r := range existing {
		existingNames[strings.ToLower(strings.TrimSpace(r.Name))] = true
	}

	added := make([]store.Role, 0, len(normalized))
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
		saved, err := d.store.SaveRole(role)
		if errors.Is(err, store.ErrRoleNameTaken) {
			continue
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "save preset role: %v", err)
		}
		existingNames[strings.ToLower(strings.TrimSpace(saved.Name))] = true
		added = append(added, saved)
	}
	roles, err := d.store.Roles()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	return map[string]any{"added": added, "roles": roles}, nil
}
