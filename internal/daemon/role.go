package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	maxRoleNameRunes = 40
	maxRoleDescRunes = 4000
	roleColorCount   = 6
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
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	sel := strings.TrimSpace(p.Role)
	if sel == "" {
		sel = strings.TrimSpace(p.ID)
	}
	if sel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	r, err := d.store.FindRole(sel)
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
	if utf8.RuneCountInString(desc) > maxRoleDescRunes {
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "role description is too long")
	}
	agentName := strings.ToLower(strings.TrimSpace(p.Agent))
	if agentName != "" {
		agentName = agent.NormalizeName(agentName)
		if !slices.Contains(agent.Known, agentName) {
			return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "unknown agent %q", p.Agent)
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
	color := p.Color
	if color < 0 {
		color = 0
	}
	color %= roleColorCount

	wsID := strings.TrimSpace(p.DefaultWorkspaceID)
	if wsID != "" {
		if _, err := d.store.Workspace(wsID); errors.Is(err, store.ErrNotFound) {
			return store.Role{}, rpc.Errorf(rpc.CodeNotFound, "workspace %q not found", wsID)
		} else if err != nil {
			return store.Role{}, rpc.Errorf(rpc.CodeInternal, "find workspace: %v", err)
		}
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
	if agentName == "cursor" {
		effort = ""
	}

	return store.Role{
		ID:                 strings.TrimSpace(p.ID),
		Name:               name,
		Description:        desc,
		Agent:              agentName,
		Model:              model,
		Effort:             effort,
		Permission:         perm,
		Color:              color,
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

func (d *Daemon) roleSave(_ context.Context, raw json.RawMessage) (any, error) {
	var p roleSaveParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	role, err := d.normalizeRoleParams(p)
	if err != nil {
		return nil, err
	}
	saved, err := d.store.SaveRole(role)
	if errors.Is(err, store.ErrRoleNameTaken) {
		return nil, rpc.Errorf(rpc.CodeConflict, "role %q already exists", role.Name)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save role: %v", err)
	}
	return saved, nil
}

func (d *Daemon) roleDelete(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Role string `json:"role"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	sel := strings.TrimSpace(p.ID)
	if sel == "" {
		sel = strings.TrimSpace(p.Role)
	}
	if sel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	found, err := d.store.FindRole(sel)
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find role: %v", err)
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
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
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

// pickPresetAgent 按优先顺序挑一个本机已安装且可加入群聊的 Agent；都未检测到时退回首选项。
func (d *Daemon) pickPresetAgent(prefer ...string) string {
	order := append(append([]string(nil), prefer...), "claude", "codex", "antigravity", "cursor", "grok")
	for _, name := range order {
		if !agent.CanJoinDiscussion(name) {
			continue
		}
		if d.agentInstalled(name) {
			return name
		}
	}
	if len(prefer) > 0 {
		return prefer[0]
	}
	return "claude"
}

func (d *Daemon) defaultRolePresets() []roleSaveParams {
	return []roleSaveParams{
		{
			Name:        "Architect",
			Description: "Clarify requirements, evaluate tradeoffs, and produce actionable implementation plans without editing files directly.",
			Agent:       d.pickPresetAgent("claude", "antigravity", "codex"),
			Permission:  store.RolePermReadOnly,
			Color:       0,
		},
		{
			Name:        "Frontend",
			Description: "Build UI layouts, interactions, and styling following the repository design system and visual conventions.",
			Agent:       d.pickPresetAgent("claude", "antigravity", "cursor"),
			Permission:  store.RolePermAsk,
			Color:       1,
		},
		{
			Name:        "Backend",
			Description: "Design data models, RPC/API contracts, concurrency safety, and targeted unit tests.",
			Agent:       d.pickPresetAgent("codex", "claude", "antigravity"),
			Permission:  store.RolePermAsk,
			Color:       2,
		},
		{
			Name:        "Reviewer",
			Description: "Audit diffs for edge cases, regressions, security risks, and test coverage without modifying files.",
			Agent:       d.pickPresetAgent("codex", "claude", "antigravity"),
			Permission:  store.RolePermReadOnly,
			Color:       3,
		},
	}
}

func (d *Daemon) rolePresets(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Roles []roleSaveParams `json:"roles,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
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

	var added []store.Role
	for _, tpl := range templates {
		role, err := d.normalizeRoleParams(tpl)
		if err != nil {
			return nil, err
		}
		role.ID = ""
		saved, err := d.store.SaveRole(role)
		if errors.Is(err, store.ErrRoleNameTaken) {
			continue
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "save preset role: %v", err)
		}
		added = append(added, saved)
	}
	roles, err := d.store.Roles()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	return map[string]any{"added": added, "roles": roles}, nil
}
