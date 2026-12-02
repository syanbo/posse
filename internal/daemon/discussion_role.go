package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

// memberHardReadOnly 报告成员是否受真实只读硬隔离保护（仅对工具/沙盒层具备硬拦截的 agent 豁免同目录写锁）。
func memberHardReadOnly(m store.Member) bool {
	return m.Permission == store.RolePermReadOnly && agent.SupportsHardReadOnly(m.Agent)
}

func normalizeMemberPermission(perm string) string {
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case store.RolePermReadOnly:
		return store.RolePermReadOnly
	case store.RolePermAsk:
		return store.RolePermAsk
	case store.RolePermSkip:
		return store.RolePermSkip
	default:
		return ""
	}
}

// pickDefaultMemberAgent 为未绑定引擎的全局角色选择本机首个已启用且可加入讨论的 Agent。
func (d *Daemon) pickDefaultMemberAgent() (string, error) {
	candidates := d.enabledAgents()
	if len(candidates) == 0 {
		for _, name := range agent.Known {
			if agent.CanJoinDiscussion(name) && d.checkEnabled(name) == nil {
				candidates = append(candidates, name)
			}
		}
	}
	for _, name := range candidates {
		if !agent.CanJoinDiscussion(name) {
			continue
		}
		if d.checkMemberAgent(name) == nil {
			return name, nil
		}
	}
	return "", rpc.Errorf(rpc.CodeBadRequest, "no available agent installed for this role")
}

// resolveRoleWorkspace 为按需入群的全局角色挑选合适的执行工作区：
// 本机群聊优先角色默认工作区（需属于群聊项目），其次群聊默认工作区或项目主工作区；
// Mirror 群聊优先角色默认工作区，其次本机首个可用工作区。
func (d *Daemon) resolveRoleWorkspace(disc store.Discussion, role store.Role) (store.Workspace, error) {
	if role.DefaultWorkspaceID != "" {
		if w, err := d.store.Workspace(role.DefaultWorkspaceID); err == nil {
			if disc.Mirror || disc.ProjectID == "" || w.ProjectID == disc.ProjectID {
				return w, nil
			}
		}
	}
	if !disc.Mirror {
		if disc.WorkspaceID != "" {
			if w, err := d.store.Workspace(disc.WorkspaceID); err == nil {
				return w, nil
			}
		}
		if disc.ProjectID != "" {
			if ws, err := d.store.Workspaces(disc.ProjectID); err == nil && len(ws) > 0 {
				return ws[0], nil
			}
		}
	}
	if ws, err := d.store.Workspaces(""); err == nil && len(ws) > 0 {
		return ws[0], nil
	}
	return store.Workspace{}, rpc.Errorf(rpc.CodeBadRequest, "no workspace available for role %q", role.Name)
}

// ensureRoleMember 确保全局角色已作为活跃成员加入指定群聊（已存在同 RoleID 或同名活跃成员时直接复用）：
// 本机群聊直接写入本地库；Mirror 群聊采用两阶段编排——先向房主注册成员，再保存本机 OwnConfig。
func (d *Daemon) ensureRoleMember(_ context.Context, disc store.Discussion, role store.Role) (store.Member, error) {
	if disc.Status != store.DiscussionActive {
		return store.Member{}, discError(store.ErrArchived)
	}
	ms, err := d.store.Members(disc.Key)
	if err != nil {
		return store.Member{}, err
	}
	for _, m := range ms {
		if m.RemovedAt != nil {
			continue
		}
		if (m.RoleID != "" && m.RoleID == role.ID) || strings.EqualFold(m.Name, role.Name) {
			return m, nil
		}
	}
	agentName := agent.NormalizeName(role.Agent)
	if agentName == "" {
		agentName, err = d.pickDefaultMemberAgent()
		if err != nil {
			return store.Member{}, err
		}
	} else if err := d.checkMemberAgent(agentName); err != nil {
		return store.Member{}, err
	}
	w, err := d.resolveRoleWorkspace(disc, role)
	if err != nil {
		return store.Member{}, err
	}
	self, err := d.identity()
	if err != nil {
		return store.Member{}, err
	}
	perm := normalizeMemberPermission(role.Permission)
	desc := strings.TrimSpace(role.Description)
	if disc.Mirror {
		if d.guestIn(disc.Key) {
			return store.Member{}, guestErr()
		}
		rc, err := d.mirrorConn(disc)
		if err != nil {
			return store.Member{}, err
		}
		if !rc.online() {
			return store.Member{}, hostOffline(rc)
		}
		clientID := "role-" + role.ID + "-" + store.NewID("")
		var res struct {
			Member    string `json:"member"`
			Duplicate bool   `json:"duplicate"`
		}
		if err := rc.call("member.add", map[string]string{
			"name":   role.Name,
			"role":   desc,
			"agent":  agentName,
			"model":  role.Model,
			"effort": role.Effort,
			"client": clientID,
			"access": "",
		}, &res); err != nil {
			return store.Member{}, err
		}
		own := store.Member{
			ID:             res.Member,
			Name:           role.Name,
			Role:           desc,
			Agent:          agentName,
			Model:          role.Model,
			Effort:         role.Effort,
			WorkspaceID:    w.ID,
			WorkspaceLabel: d.workspaceLabel(w),
			RoleID:         role.ID,
			Permission:     perm,
		}
		if err := d.store.SetOwnConfig(own); err != nil {
			return store.Member{}, discError(err)
		}
		d.taskNotify()
		return d.store.Member(res.Member)
	}
	m := store.Member{
		ID:             store.NewID("dmb_") + store.NewID(""),
		Discussion:     disc.Key,
		Name:           role.Name,
		Role:           desc,
		Agent:          agentName,
		Model:          role.Model,
		Effort:         role.Effort,
		WorkspaceID:    w.ID,
		WorkspaceLabel: d.workspaceLabel(w),
		CreatedAt:      time.Now(),
		Owner:          self.ID,
		RoleID:         role.ID,
		Permission:     perm,
	}
	memberID, _, err := d.store.AddMemberOnce(m, "")
	if err != nil {
		return store.Member{}, discError(err)
	}
	d.taskNotify()
	return d.store.Member(memberID)
}

// resolveMemberOrRole 先在群聊活跃成员中查找；找不到时按全局角色库查找并按需自动入群。
func (d *Daemon) resolveMemberOrRole(ctx context.Context, disc store.Discussion, sel, skipMember string) (store.Member, error) {
	t, err := d.findMember(disc, sel, skipMember)
	if err == nil {
		return t, nil
	}
	clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sel), "@"))
	if clean == "" {
		return store.Member{}, err
	}
	role, rerr := d.store.FindRole(clean)
	if rerr != nil {
		return store.Member{}, err
	}
	m, aerr := d.ensureRoleMember(ctx, disc, role)
	if aerr != nil {
		return store.Member{}, aerr
	}
	if skipMember != "" && m.ID == skipMember {
		return store.Member{}, err
	}
	return m, nil
}

// memberLaunchOptions 合并群聊成员权限（含全局角色只读约束）与飞书审批配置，同时输出 Codex 只读放行目录。
func (d *Daemon) memberLaunchOptions(disc store.Discussion, m store.Member, w store.Workspace) (permOverride string, externalApproval bool, notesDir string, extraEnv []string) {
	permOverride, externalApproval, extraEnv = d.larkLaunchOptions(disc.Key)
	if m.RoleID != "" {
		extraEnv = append(extraEnv, "POSSE_ROLE_ID="+m.RoleID)
	}
	// 计算项目 .posse 目录供 Codex 只读沙盒 --add-dir 放行讨论报告写入
	if disc.ProjectPath != "" {
		notesDir = filepath.Join(disc.ProjectPath, ".posse")
	} else if p, err := d.store.FindProject(w.ProjectID); err == nil && p.Path != "" {
		notesDir = filepath.Join(p.Path, ".posse")
	}
	switch m.Permission {
	case store.RolePermReadOnly:
		// 只读角色优先级最高：绝不因飞书 skip 或全局 skip 放开写权限
		permOverride = agent.PermissionReadOnly
		externalApproval = false
		extraEnv = append(extraEnv, "POSSE_READONLY=1")
	case store.RolePermAsk:
		if permOverride == "" {
			permOverride = agent.PermissionAsk
		}
	case store.RolePermSkip:
		if permOverride == "" {
			permOverride = agent.PermissionSkip
		}
	}
	return permOverride, externalApproval, notesDir, extraEnv
}

// extractAtTokens 从自然语言正文中提取所有 @<名称> 候选标识（忽略邮箱地址 user@host）。
func extractAtTokens(body string) []string {
	var out []string
	runes := []rune(body)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' {
			continue
		}
		if i > 0 && isMentionTokenChar(runes[i-1]) {
			// 类似 foo@bar.com 的邮箱，忽略
			continue
		}
		j := i + 1
		for j < len(runes) && isMentionTokenChar(runes[j]) {
			j++
		}
		if j > i+1 {
			tok := string(runes[i+1 : j])
			if !slices.Contains(out, tok) {
				out = append(out, tok)
			}
		}
		i = j - 1
	}
	return out
}

func isMentionTokenChar(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return true
	}
	return r == '_' || r == '-'
}

// appendMentionedCollaborators 扫描当前请求正文中的句中自然 @，把提及到的其他群内成员或全局角色
// 以结构化线索附到上下文末尾，提示接单角色按用户意图经 posse discussion mention 协同编排。
func (d *Daemon) appendMentionedCollaborators(b *strings.Builder, src store.ContextSource) {
	var tokens []string
	for _, tok := range extractAtTokens(src.Request.Body) {
		if !slices.Contains(tokens, tok) {
			tokens = append(tokens, tok)
		}
	}
	for _, m := range src.More {
		for _, tok := range extractAtTokens(m.Body) {
			if !slices.Contains(tokens, tok) {
				tokens = append(tokens, tok)
			}
		}
	}
	if len(tokens) == 0 {
		return
	}
	type collabHint struct {
		name, desc string
		inGroup    bool
	}
	var hints []collabHint
	seenName := map[string]bool{strings.ToLower(src.Member.Name): true}
	memberByName := map[string]store.Member{}
	for _, m := range src.Members {
		if m.RemovedAt == nil {
			memberByName[strings.ToLower(m.Name)] = m
		}
	}
	globalRoles := src.Roles
	for _, tok := range tokens {
		low := strings.ToLower(tok)
		if seenName[low] {
			continue
		}
		if m, ok := memberByName[low]; ok {
			seenName[low] = true
			hints = append(hints, collabHint{name: m.Name, desc: m.Role, inGroup: true})
			continue
		}
		for _, r := range globalRoles {
			if strings.EqualFold(r.Name, tok) || r.ID == tok {
				k := strings.ToLower(r.Name)
				if !seenName[k] {
					seenName[k] = true
					hints = append(hints, collabHint{name: r.Name, desc: r.Description, inGroup: false})
				}
				break
			}
		}
	}
	if len(hints) == 0 {
		return
	}
	b.WriteString("\n## Collaborators mentioned in this request\n")
	b.WriteString("The user mentioned the following collaborators by @name. Delegate subtasks to them with `posse discussion mention --execution " + src.Exec.ID + " --to \"<name>\" --body-file <file>` when appropriate (global roles not yet in the group are invited automatically):\n")
	for _, h := range hints {
		status := "in group"
		if !h.inGroup {
			status = "global role"
		}
		if h.desc != "" {
			fmt.Fprintf(b, "- %s (%s): %s\n", h.name, status, agent.Truncate(strings.ReplaceAll(h.desc, "\n", " "), 160))
		} else {
			fmt.Fprintf(b, "- %s (%s)\n", h.name, status)
		}
	}
}
