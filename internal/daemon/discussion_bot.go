package daemon

import (
	"cmp"
	"context"
	"errors"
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
	return m.Permission == store.BotPermReadOnly && agent.SupportsHardReadOnly(m.Agent)
}

func normalizeMemberPermission(perm string) string {
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case store.BotPermReadOnly:
		return store.BotPermReadOnly
	case store.BotPermAsk:
		return store.BotPermAsk
	case store.BotPermSkip:
		return store.BotPermSkip
	default:
		return ""
	}
}

// pickDefaultMemberAgent 为未绑定引擎的全局角色选择本机首个已启用且可加入讨论的 Agent。
func (d *Daemon) pickDefaultMemberAgent() (string, error) {
	return d.pickDefaultMemberAgentFor("")
}

// pickDefaultMemberAgentFor 按权限约束为未绑定引擎的全局角色挑选合适的 Agent；只读角色只挑支持硬只读的引擎。
func (d *Daemon) pickDefaultMemberAgentFor(perm string) (string, error) {
	needRO := perm == store.BotPermReadOnly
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
		if needRO && !agent.SupportsHardReadOnly(name) {
			continue
		}
		if d.checkMemberAgent(name) == nil {
			return name, nil
		}
	}
	if needRO {
		return "", rpc.Errorf(rpc.CodeBadRequest, "no available agent with strict read-only support installed for this bot")
	}
	return "", rpc.Errorf(rpc.CodeBadRequest, "no available agent installed for this bot")
}

// resolveBotWorkspace 为按需入群的全局机器人挑选合适的执行工作区：
// 本机群聊优先机器人默认工作区（需属于群聊项目），其次群聊默认工作区或项目主工作区；
// Mirror 群聊优先机器人默认工作区，其次本机首个可用工作区。
func (d *Daemon) resolveBotWorkspace(disc store.Discussion, bot store.Bot) (store.Workspace, error) {
	if bot.DefaultWorkspaceID != "" {
		if w, err := d.store.Workspace(bot.DefaultWorkspaceID); err == nil {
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
	return store.Workspace{}, rpc.Errorf(rpc.CodeBadRequest, "no workspace available for bot %q", bot.Name)
}

// ensureBotMember 确保全局机器人已作为活跃成员加入指定群聊：同 BotID 的活跃成员直接复用；
// 同名但没绑机器人的旧成员认领为该机器人（按机器人配置更新）；同名却绑了别的机器人时报冲突，不冒名复用。
func (d *Daemon) ensureBotMember(_ context.Context, disc store.Discussion, bot store.Bot) (store.Member, error) {
	if disc.Status != store.DiscussionActive {
		return store.Member{}, discError(store.ErrArchived)
	}
	ms, err := d.store.Members(disc.Key)
	if err != nil {
		return store.Member{}, err
	}
	removedCount := 0
	var sameName *store.Member
	for i, m := range ms {
		if m.RemovedAt != nil {
			if (m.BotID != "" && m.BotID == bot.ID) || strings.EqualFold(m.Name, bot.Name) {
				removedCount++
			}
			continue
		}
		if m.BotID != "" && m.BotID == bot.ID {
			return m, nil
		}
		if strings.EqualFold(m.Name, bot.Name) && sameName == nil {
			sameName = &ms[i]
		}
	}
	if sameName != nil {
		if sameName.BotID != "" {
			return store.Member{}, rpc.Errorf(rpc.CodeConflict, "member name %q is already used by another bot in this group chat", sameName.Name)
		}
		if disc.Mirror {
			return *sameName, nil
		}
		out, _, aerr := d.applyBotToMember(*sameName, bot)
		if aerr != nil {
			return store.Member{}, discError(aerr)
		}
		d.taskNotify()
		return out, nil
	}
	// 使用确定性 clientID 由 AddMemberOnce 单事务防并发重复插入；附带已移除计数避免移除后再次拉入命中旧记录。
	clientID := fmt.Sprintf("auto-bot:%s:%d", bot.ID, removedCount)
	agentName := agent.NormalizeName(bot.Agent)
	perm := normalizeMemberPermission(bot.Permission)
	if agentName == "" {
		agentName, err = d.pickDefaultMemberAgentFor(perm)
		if err != nil {
			return store.Member{}, err
		}
	} else {
		if err := d.checkMemberAgent(agentName); err != nil {
			return store.Member{}, err
		}
		if perm == store.BotPermReadOnly && !agent.SupportsHardReadOnly(agentName) {
			return store.Member{}, rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", agentName)
		}
	}
	w, err := d.resolveBotWorkspace(disc, bot)
	if err != nil {
		return store.Member{}, err
	}
	self, err := d.identity()
	if err != nil {
		return store.Member{}, err
	}
	m := store.Member{
		ID:             store.NewID("dmb_") + store.NewID(""),
		Discussion:     disc.Key,
		Name:           bot.Name,
		Agent:          agentName,
		Model:          bot.Model,
		Effort:         bot.Effort,
		WorkspaceID:    w.ID,
		WorkspaceLabel: d.workspaceLabel(w),
		CreatedAt:      time.Now(),
		Owner:          self.ID,
		BotID:          bot.ID,
		Permission:     perm,
		Sandbox:        bot.Sandbox,
	}
	memberID, _, err := d.store.AddMemberOnce(m, clientID)
	if err != nil {
		return store.Member{}, discError(err)
	}
	d.taskNotify()
	return d.store.Member(memberID)
}

// applyBotToMember 把机器人最新配置写到本机成员上（名字在群内不冲突时跟随机器人改名），生效时机见 commitMemberConfig。
// 调用方负责持有工作区操作锁。
func (d *Daemon) applyBotToMember(m store.Member, bot store.Bot) (out store.Member, pending bool, err error) {
	next := m
	next.BotID = bot.ID
	next.Permission = normalizeMemberPermission(bot.Permission)
	next.Sandbox = bot.Sandbox
	if a := agent.NormalizeName(bot.Agent); a != "" {
		next.Agent = a
		next.Model = bot.Model
		next.Effort = bot.Effort
	}
	if !strings.EqualFold(next.Name, bot.Name) {
		taken := false
		if ms, lerr := d.store.Members(m.Discussion); lerr == nil {
			for _, o := range ms {
				if o.ID != m.ID && o.RemovedAt == nil && strings.EqualFold(o.Name, bot.Name) {
					taken = true
					break
				}
			}
		}
		if !taken {
			next.Name = bot.Name
		}
	}
	if next.Name == m.Name && next.BotID == m.BotID && next.Permission == m.Permission && next.Sandbox == m.Sandbox &&
		next.Agent == m.Agent && next.Model == m.Model && next.Effort == m.Effort {
		return m, false, nil
	}
	return d.commitMemberConfig(m, next)
}

// commitMemberConfig 写入成员新配置：Agent、模型、思考深度、权限、沙箱边界或工作区变了（或已有待生效配置）且成员空闲时立即应用并关掉旧 worker，
// 成员忙时（含 starting 尚未 BindWorker 的阶段）先写配置并标记 apply_pending=true，等当前轮次结束、下轮派发前自动轮换 worker 生效。
func (d *Daemon) commitMemberConfig(m, next store.Member) (out store.Member, pending bool, err error) {
	runtimeChanged := next.Agent != m.Agent || next.Model != m.Model || next.Effort != m.Effort ||
		next.Permission != m.Permission || next.Sandbox != m.Sandbox || next.WorkspaceID != m.WorkspaceID
	if runtimeChanged || m.ApplyPending || next.ApplyPending {
		old, updated, aerr := d.store.UpdateMemberApplyNow(next)
		if aerr == nil {
			if old.Worker != "" {
				d.perms.ClearTerminal(old.Worker)
				d.destroyTerminal(old.Worker, 2*time.Second)
			}
			return updated, false, nil
		}
		if !errors.Is(aerr, store.ErrBusyMember) {
			return m, false, aerr
		}
		out, err = d.store.UpdateMemberWithPending(next, true)
		if err != nil {
			return m, false, err
		}
		return out, out.ApplyPending, nil
	}
	out, err = d.store.UpdateMember(next)
	if err != nil {
		return m, false, err
	}
	return out, out.ApplyPending, nil
}

// resolveMemberOrBot 先在群聊活跃成员中查找；找不到时按全局机器人库查找并按需自动入群。
func (d *Daemon) resolveMemberOrBot(ctx context.Context, disc store.Discussion, sel, skipMember string) (store.Member, error) {
	t, err := d.findMember(disc, sel, skipMember)
	if err == nil {
		return t, nil
	}
	clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sel), "@"))
	if clean == "" {
		return store.Member{}, err
	}
	bot, rerr := d.store.FindBot(clean)
	if rerr != nil {
		return store.Member{}, err
	}
	m, aerr := d.ensureBotMember(ctx, disc, bot)
	if aerr != nil {
		return store.Member{}, aerr
	}
	if skipMember != "" && m.ID == skipMember {
		return store.Member{}, err
	}
	return m, nil
}

// memberLaunchOptions 以成员自己的权限与沙箱边界为准拉起 worker，同时输出 Codex 只读放行目录：
// 飞书绑定只决定「需审批」时把审批卡发到飞书，不能把同群其他角色的「自动通过」带给本成员；
// 只有没带权限的旧成员（飞书旧版直接建的成员）才沿用绑定上的权限模式。
func (d *Daemon) memberLaunchOptions(disc store.Discussion, m store.Member, w store.Workspace) (permOverride, sandboxOverride string, externalApproval bool, notesDir string, extraEnv []string) {
	larkPerm, larkSandbox, larkExternal, larkEnv := d.larkLaunchOptions(disc.Key)
	var boundEnv []string
	if b, ok := d.activeLarkBinding(disc.Key); ok {
		boundEnv = d.larkApprovalEnv(b)
	}
	// 单群信任域上限与隔离下限：启动策略经 EffectivePolicy 统一计算，防止开放群以 skip/host 进程启动后无法降权。
	effPerm := d.effectiveMemberPermission(disc.Key, m.Permission)
	effPolicy := d.effectiveMemberPolicy(disc.Key, m.Permission, m.Sandbox)
	switch effPerm {
	case store.BotPermAsk:
		permOverride = agent.PermissionAsk
		sandboxOverride = effPolicy.Sandbox
		externalApproval = true
		if boundEnv != nil {
			extraEnv = append(extraEnv, boundEnv...)
		}
		extraEnv = append(extraEnv, "POSSE_EXTERNAL_APPROVAL=1")
	case store.BotPermSkip:
		permOverride = agent.PermissionSkip
		sandboxOverride = effPolicy.Sandbox
	case store.BotPermReadOnly:
		// 只读角色优先级最高：绝不因飞书 skip 或全局 skip 放开写权限；飞书环境仍带上供 hook 读机器人白名单
		permOverride = agent.PermissionReadOnly
		sandboxOverride = agent.SandboxReadOnly
		extraEnv = append(extraEnv, boundEnv...)
		extraEnv = append(extraEnv, "POSSE_READONLY=1")
	default:
		permOverride, sandboxOverride, externalApproval = larkPerm, larkSandbox, larkExternal
		extraEnv = append(extraEnv, larkEnv...)
		if m.Sandbox != "" {
			sandboxOverride = agent.CapSandbox(m.Sandbox, d.larkChatMinSandbox(disc.Key))
		} else if sandboxOverride == "" {
			if minSB := d.larkChatMinSandbox(disc.Key); minSB != "" {
				sandboxOverride = minSB
			}
		}
		// 本地群聊未显式选权限且全局模式为 ask 时，同步开启外部审批，避免隐藏后台 PTY 弹原生确认框卡死。
		if !externalApproval && permOverride == "" && agent.PermissionMode(d.cfg.Home) == agent.PermissionAsk {
			externalApproval = true
		}
		if externalApproval {
			extraEnv = append(extraEnv, "POSSE_EXTERNAL_APPROVAL=1")
		}
	}
	if sandboxOverride != "" {
		extraEnv = append(extraEnv, "POSSE_SANDBOX="+sandboxOverride)
	}
	if m.BotID != "" {
		extraEnv = append(extraEnv, "POSSE_BOT_ID="+m.BotID)
	}
	if disc.Key != "" {
		extraEnv = append(extraEnv, "POSSE_DISCUSSION="+disc.Key)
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
		if effPerm == store.BotPermReadOnly {
			// 提前创建目录，确保 Codex Seatbelt 沙盒能够正确挂载该目录的可写规则。
			_ = os.MkdirAll(notesDir, 0o700)
		}
	}
	return permOverride, sandboxOverride, externalApproval, notesDir, extraEnv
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
func appendMentionedCollaborators(b *strings.Builder, src store.ContextSource) {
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
	globalBots := src.Bots
	botByID := make(map[string]store.Bot, len(globalBots))
	for _, r := range globalBots {
		if r.ID != "" {
			botByID[r.ID] = r
		}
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
			desc := ""
			if b, ok := botByID[m.BotID]; ok {
				desc = b.Description
			}
			hints = append(hints, collabHint{name: m.Name, desc: desc, inGroup: true})
			continue
		}
		for _, r := range globalBots {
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
	b.WriteString("The user mentioned the following collaborators by @name. Delegate subtasks to them with `posse discussion mention --execution " + src.Exec.ID + " --to \"<name>\" --body-file <file>` when appropriate (global bots not yet in the group are invited automatically):\n")
	for _, h := range hints {
		status := "in group"
		if !h.inGroup {
			status = "global bot"
		}
		if h.desc != "" {
			fmt.Fprintf(b, "- %s (%s): %s\n", h.name, status, agent.Truncate(strings.ReplaceAll(h.desc, "\n", " "), 160))
		} else {
			fmt.Fprintf(b, "- %s (%s)\n", h.name, status)
		}
	}
}
