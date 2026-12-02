package daemon

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
	removedCount := 0
	for _, m := range ms {
		if m.RemovedAt != nil {
			if (m.RoleID != "" && m.RoleID == role.ID) || strings.EqualFold(m.Name, role.Name) {
				removedCount++
			}
			continue
		}
		if (m.RoleID != "" && m.RoleID == role.ID) || strings.EqualFold(m.Name, role.Name) {
			return m, nil
		}
	}
	// 使用确定性 clientID 由 AddMemberOnce 单事务防并发重复插入；附带已移除计数避免移除后再次拉入命中旧记录。
	clientID := fmt.Sprintf("auto-role:%s:%d", role.ID, removedCount)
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
	memberID, _, err := d.store.AddMemberOnce(m, clientID)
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
	// 优先取本机工作区所属项目路径（避免 Mirror 群聊误用房主机器路径），仅放行 .posse/discussions 子目录。
	var projPath string
	if p, err := d.store.FindProject(w.ProjectID); err == nil && p.Path != "" {
		projPath = p.Path
	} else if !disc.Mirror && disc.ProjectPath != "" {
		projPath = disc.ProjectPath
	}
	if projPath != "" {
		notesDir = filepath.Join(projPath, ".posse", "discussions")
		if m.Permission == store.RolePermReadOnly {
			// 提前创建目录，确保 Codex Seatbelt 沙盒能够正确挂载该目录的可写规则。
			_ = os.MkdirAll(notesDir, 0o700)
		}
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

// isASCIIAlphaNum 判断是否为 ASCII 字母或数字，用于区分邮箱地址（foo@bar.com）与中文无空格自然 @（如"请让@架构师"）。
func isASCIIAlphaNum(r rune) bool {
	return r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func isASCIIWordRune(r rune) bool {
	return isASCIIAlphaNum(r) || r == '_' || r == '-'
}

// matchMentionCandidate 检查 body[offset:] 是否以候选名 cand 开头（大小写不敏感）。
// 当 cand 末尾为 ASCII 词字符时，要求右侧紧邻非 ASCII 词字符，避免 @QA 误命中 @QA2。
func matchMentionCandidate(rest, cand string) bool {
	if cand == "" || len(rest) < len(cand) {
		return false
	}
	cr := []rune(cand)
	rr := []rune(rest)
	if len(rr) < len(cr) {
		return false
	}
	if !strings.EqualFold(string(rr[:len(cr)]), cand) {
		return false
	}
	last := cr[len(cr)-1]
	if isASCIIWordRune(last) && len(rr) > len(cr) && isASCIIWordRune(rr[len(cr)]) {
		return false
	}
	return true
}

// extractAtTokens 从自然语言正文中提取 @<名称> 候选标识（忽略 ASCII 邮箱地址 user@host），
// 可传入已知候选名列表以准确识别中文无空格紧接正文（如"请让@架构师先看方案"）及含空格的角色名。
func extractAtTokens(body string, knownNames ...string) []string {
	var sorted []string
	if len(knownNames) > 0 {
		seen := make(map[string]bool, len(knownNames))
		for _, n := range knownNames {
			n = strings.TrimSpace(n)
			if n == "" {
				continue
			}
			k := strings.ToLower(n)
			if !seen[k] {
				seen[k] = true
				sorted = append(sorted, n)
			}
		}
		sort.Slice(sorted, func(i, j int) bool {
			li, lj := utf8.RuneCountInString(sorted[i]), utf8.RuneCountInString(sorted[j])
			if li != lj {
				return li > lj
			}
			return sorted[i] < sorted[j]
		})
	}
	var out []string
	runes := []rune(body)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' && runes[i] != '\uff20' {
			continue
		}
		if i > 0 && isASCIIAlphaNum(runes[i-1]) {
			// 类似 foo@bar.com 的邮箱，忽略；中文汉字后紧跟 @（如"让@架构师"）不忽略
			continue
		}
		rest := string(runes[i+1:])
		matched := ""
		for _, cand := range sorted {
			if matchMentionCandidate(rest, cand) {
				matched = cand
				break
			}
		}
		if matched != "" {
			if !slices.Contains(out, matched) {
				out = append(out, matched)
			}
			i += utf8.RuneCountInString(matched)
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
	if src.Exec.Depth >= store.MaxChainDepth {
		return
	}
	callerOwner := cmp.Or(src.Member.Owner, src.Discussion.Host)
	memberByName := map[string]store.Member{}
	var knownNames []string
	for _, m := range src.Members {
		if m.RemovedAt == nil && m.Allows(callerOwner, src.Discussion.Host) {
			memberByName[strings.ToLower(m.Name)] = m
			knownNames = append(knownNames, m.Name)
		}
	}
	globalRoles := src.Roles
	for _, r := range globalRoles {
		if r.Name != "" {
			knownNames = append(knownNames, r.Name)
		}
		if r.ID != "" {
			knownNames = append(knownNames, r.ID)
		}
	}
	var tokens []string
	for _, tok := range extractAtTokens(src.Request.Body, knownNames...) {
		if !slices.Contains(tokens, tok) {
			tokens = append(tokens, tok)
		}
	}
	for _, m := range src.More {
		for _, tok := range extractAtTokens(m.Body, knownNames...) {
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
