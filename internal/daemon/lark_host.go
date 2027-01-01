package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/nativechat"
	"posse/internal/store"
	"posse/internal/userprofile"
)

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

func (h larkHost) ActiveBinding(botID, chatID string) (store.LarkBinding, error) {
	return h.d.store.ActiveLarkBinding(botID, chatID)
}

func (h larkHost) BindingByDiscussion(discKey string) (store.LarkBinding, error) {
	return h.d.store.LarkBindingByDiscussion(discKey)
}

// SyncTarget 决定一轮执行的结果或提问回写到哪个飞书会话，返回目标绑定、应引用回复的飞书消息与原话题 ID：
// 飞书发起的轮次（自己有执行卡，或重试链上的原轮次、同一条飞书消息的其他目标有执行卡）回到发起它的那个会话；
// 单聊绑定双向全同步，其余轮次也回写；群聊里桌面发起的轮次和成员之间互相 @ 的中间轮次不回写，
// 只有提问（followRoot）按链根找回飞书发起的那一轮，好让主人在飞书里回答。
func (h larkHost) SyncTarget(discKey, execID string, followRoot bool) (store.LarkBinding, string, string, bool) {
	if execID != "" && h.d.isLocalOnlyExec(execID) {
		return store.LarkBinding{}, "", "", false
	}
	bindings, err := h.d.store.LarkBindingsByDiscussion(discKey)
	if err != nil || len(bindings) == 0 {
		// 绑定刚因 /new 或解绑退役时，终态结果卡刷新兜底按已持久化 lark_cards 定位原会话收拢，杜绝僵尸卡
		if !followRoot && execID != "" {
			if c, cerr := h.d.store.LarkCard("exec", execID); cerr == nil && c.BotID != "" && c.ChatID != "" {
				return store.LarkBinding{
					BotID:         c.BotID,
					ChatID:        c.ChatID,
					DiscussionKey: cmpOr(c.DiscussionKey, discKey),
				}, c.ReplyTo, c.ThreadID, true
			}
		}
		return store.LarkBinding{}, "", "", false
	}
	var execs []store.Execution
	execsLoaded := false
	queue := []string{execID}
	seen := map[string]bool{}
	for len(queue) > 0 && len(seen) < 32 {
		id := queue[0]
		queue = queue[1:]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if c, cerr := h.d.store.LarkCard("exec", id); cerr == nil {
			for _, b := range bindings {
				if b.BotID == c.BotID && b.ChatID == c.ChatID {
					return b, c.ReplyTo, c.ThreadID, true
				}
			}
		}
		x, xerr := h.d.store.Execution(id)
		if xerr != nil {
			continue
		}
		queue = append(queue, x.RetryOf)
		if followRoot {
			queue = append(queue, x.Root)
		}
		if x.Message != "" && x.Depth == 0 {
			if !execsLoaded {
				execs, _ = h.d.store.Executions(discKey)
				execsLoaded = true
			}
			for _, o := range execs {
				if o.Message == x.Message && o.ID != x.ID {
					queue = append(queue, o.ID)
				}
			}
		}
	}
	for _, b := range bindings {
		if strings.EqualFold(b.ChatType, "task") {
			return b, "", "", true
		}
	}
	for _, b := range bindings {
		if b.ChatType == "p2p" && b.IsOwner {
			return b, "", "", true
		}
	}
	return store.LarkBinding{}, "", "", false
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
				// 使用受群/外部单聊 maxPermission 压制后的有效权限，避免 skip 角色被压成 ask 后误判免审导致审批卡不发
				switch h.d.effectiveMemberPermission(m.Discussion, m.Permission) {
				case store.BotPermAsk:
					b.PermissionMode = lark.PermAsk
				case store.BotPermSkip, store.BotPermReadOnly:
					b.PermissionMode = lark.PermSkip
				}
				return b, true
			}
		}
	}
	return store.LarkBinding{}, false
}

func (h larkHost) EnsureDiscussion(bot lark.BotConfig, chatID, chatType, titleHint string, isOwner bool) (store.LarkBinding, error) {
	if bot.IsUserMode() {
		// 个人飞书分身面向外部同事，纵深强制 isOwner=false，杜绝多 Profile 场景误提权或触发 p2p 双向桌面回写。
		isOwner = false
	}
	effBot, boundBot := h.d.resolveLarkTargetBot(bot)
	fixedDiscKey := strings.TrimSpace(effBot.DiscussionKey)
	ownerDM := !bot.IsUserMode() && chatType == "p2p" && isOwner && boundBot != nil
	if ownerDM {
		h.d.botChatMu.Lock()
		defer h.d.botChatMu.Unlock()
	}
	if b, err := h.d.store.ActiveLarkBinding(bot.ID, chatID); err == nil {
		if disc, err := h.d.store.Discussion(b.DiscussionKey); err == nil && disc.Status == store.DiscussionActive {
			// 若路由显式切换到了另一已有群聊，重新绑定
			if fixedDiscKey == "" || fixedDiscKey == b.DiscussionKey {
				// 升级旧库升级前留下的 p2p 绑定归属标记，确保主人的单聊仍可双向同步；
				// 飞书任务绑定一旦有外部白名单用户介入，单调降级为非主人并轮换既有高权限热 worker。
				if chatType == "p2p" && b.IsOwner != isOwner {
					b.IsOwner = isOwner
					_ = h.d.store.SaveLarkBinding(b)
				} else if chatType == "task" && b.IsOwner && !isOwner {
					if derr := h.d.store.DowngradeLarkBindingToExternal(bot.ID, chatID); derr != nil {
						return store.LarkBinding{}, fmt.Errorf("downgrade task binding trust: %w", derr)
					}
					b.IsOwner = false
					if terr := h.tightenTaskDiscussionWorkers(b.DiscussionKey); terr != nil {
						return store.LarkBinding{}, fmt.Errorf("tighten task discussion workers: %w", terr)
					}
				}
				// 核对已绑定成员与当前目标机器人是否一致；不一致（含从绑定切回未绑定）时在原群聊里同步成员并刷新绑定。
				if boundBot != nil {
					curM, merr := h.d.store.Member(b.MemberID)
					if merr != nil || curM.RemovedAt != nil || curM.BotID != boundBot.ID {
						if nb, rerr := h.d.rebindLarkMember(context.Background(), b, effBot, boundBot); rerr == nil {
							b = nb
						} else {
							return store.LarkBinding{}, rerr
						}
					}
				} else if curM, merr := h.d.store.Member(b.MemberID); merr == nil && curM.RemovedAt == nil && curM.BotID != "" {
					if nb, rerr := h.d.rebindLarkMember(context.Background(), b, effBot, nil); rerr == nil {
						b = nb
					} else {
						return store.LarkBinding{}, rerr
					}
				}
				return b, nil
			}
		}
		_ = h.d.store.DeactivateLarkBinding(bot.ID, chatID)
	}

	// 1. 若路由绑定显式指向某个已有未归档的本机 Posse 群聊（非 Mirror），直接复用该群聊，不创建孤岛讨论；
	//    仅当主人自己的飞书单聊（p2p 且 isOwner）且绑定了全局机器人时，复用该机器人本机已开的 1:1 专属直聊。
	reusedBotChat := false
	if fixedDiscKey == "" && ownerDM {
		if existing, err := h.d.store.ActiveBotChat(boundBot.ID); err == nil {
			fixedDiscKey = existing.Key
			reusedBotChat = true
		}
	}
	if fixedDiscKey != "" {
		if disc, err := h.d.store.Discussion(fixedDiscKey); err == nil && disc.Status == store.DiscussionActive {
			var member store.Member
			var merr error
			if boundBot != nil {
				member, merr = h.d.ensureBotMember(context.Background(), disc, *boundBot)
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
			// 绑定已有群聊时，若路由/角色指定的工作区同属该群聊项目且与成员当前工作区不同，则同步到成员（跨项目保持群聊原工作区）
			if effBot.WorkspaceID != "" && member.WorkspaceID != effBot.WorkspaceID {
				if w, werr := h.d.store.Workspace(effBot.WorkspaceID); werr == nil && (disc.ProjectID == "" || w.ProjectID == disc.ProjectID) {
					next := member
					next.WorkspaceID = w.ID
					next.WorkspaceLabel = h.d.workspaceLabel(w)
					if updated, _, cerr := h.d.commitMemberConfig(member, next); cerr == nil {
						member = updated
					}
				}
			}
			b := store.LarkBinding{
				ID:             store.NewID("lb_"),
				BotID:          bot.ID,
				ChatID:         chatID,
				ChatType:       chatType,
				DiscussionKey:  disc.Key,
				MemberID:       member.ID,
				WorkspaceID:    member.WorkspaceID,
				Agent:          member.Agent,
				PermissionMode: effBot.PermissionMode,
				Active:         true,
				Exclusive:      reusedBotChat,
				IsOwner:        isOwner,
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
		if boundBot != nil && boundBot.Name != "" {
			title = boundBot.Name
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
	local := userprofile.NewDiscussionID()
	discBotID := ""
	if ownerDM {
		discBotID = boundBot.ID
	}
	disc := store.Discussion{
		Key:         userprofile.RoomKey(id.ID, local),
		LocalID:     local,
		Title:       title,
		Description: "Feishu chat " + chatID,
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		ProjectPath: proj.Path,
		WorkspaceID: w.ID,
		Host:        id.ID,
		CreatedAt:   time.Now(),
		BotID:       discBotID,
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
	var memberBotID, memberPerm string
	if boundBot != nil {
		memberBotID = boundBot.ID
		memberPerm = boundBot.Permission
		if boundBot.Name != "" {
			memberName = boundBot.Name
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
		BotID:       memberBotID,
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
		DiscussionKey:  key,
		MemberID:       mid,
		WorkspaceID:    w.ID,
		Agent:          agentName,
		PermissionMode: effBot.PermissionMode,
		Active:         true,
		Exclusive:      true,
		IsOwner:        isOwner,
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
	h.d.dropNativeBotSync(m.ID)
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
	h.d.dropNativeBotSync(m.ID)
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

// ResetBinding 实现飞书 /new（统一全平台「一群一事」，彻底取消群内话题分节）：
// - 分支 A（飞书独占讨论）：单事务原子终止全部排队/在途轮次（含 starting）、解绑成员并归档讨论 → 取消挂起审批 → 同步收拢飞书进度卡与问答卡 → 退役绑定 → 销毁旧终端；下条消息自然开启全新讨论。
// - 分支 B（绑定共享群聊）：不归档讨论、不停用绑定、不碰同群其他成员；仅停止当前接待成员的排队/在途轮次并释放其 worker 销毁终端（不标 paused），同步收拢对应卡片。
func (h larkHost) ResetBinding(botID, chatID string) (bool, error) {
	_, finish, err := h.d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return false, err
	}
	defer finish()
	b, err := h.d.store.ActiveLarkBinding(botID, chatID)
	if err != nil {
		return false, h.d.store.DeactivateLarkBinding(botID, chatID)
	}
	disc, derr := h.d.store.Discussion(b.DiscussionKey)
	if derr != nil || disc.Status == store.DiscussionArchived {
		return false, h.d.store.DeactivateLarkBinding(botID, chatID)
	}
	var effBot lark.BotConfig
	if rawBot, ok := h.d.larkBotByID(botID); ok {
		effBot, _ = rawBot.EffectiveForChat(chatID)
	}
	allBindings, _ := h.d.store.ListLarkBindings("")
	shared := h.d.isSharedLarkDiscussion(effBot, b, disc, allBindings)
	now := time.Now()

	var (
		stoppedExecs  []store.Execution
		workers       []string
		cleanupAttIDs []string
	)
	if !shared {
		stoppedExecs, workers, cleanupAttIDs, err = h.d.store.ArchiveAndDrainDiscussion(disc.Key, "reset by /new", now)
		if err != nil {
			return false, err
		}
		h.d.dropNativeBotSyncForDiscussion(disc.Key)
	} else {
		stoppedExecs, workers, cleanupAttIDs, err = h.d.store.DrainMemberForReset(b.MemberID, "reset by /new", now)
		if err != nil {
			return true, err
		}
		h.d.dropNativeBotSync(b.MemberID)
	}
	h.d.removeDiscAttachmentDirs(disc, cleanupAttIDs)

	// 1. 冻结模型快照、收集 trace，并主动取消所有挂起审批（同步关闭飞书审批卡）
	for _, x := range stoppedExecs {
		h.d.freezeExecModel(x.ID, x.Agent, x.Worker)
		h.d.finalizeTraceAsync(x.ID, x.Worker)
	}
	for _, wid := range workers {
		h.d.perms.CancelTerminal(wid)
	}

	// 2. 先同步收拢在途/排队飞书执行卡片与挂起问答卡，再退役绑定（杜绝异步竞态留下僵尸进度卡）
	for _, x := range stoppedExecs {
		h.d.larkOnExecFinishedSync(disc.Key, x.ID, store.ExecStopped, "reset by /new")
	}
	if !shared {
		if gw := h.d.larkGateway(); gw != nil {
			gw.CloseQuestionCardsForDiscussion(disc.Key)
		}
		if err := h.d.store.DeactivateLarkBinding(botID, chatID); err != nil {
			return false, err
		}
	}

	// 3. 销毁已解绑的旧终端进程，并同步清理该讨论/成员派出的在途托管子任务
	for _, wid := range workers {
		h.d.destroyTerminal(wid, 2*time.Second)
	}
	memberFilter := ""
	if shared {
		memberFilter = b.MemberID
	}
	h.d.cancelOriginTasksForDiscussion(disc.Key, memberFilter, "reset by /new")
	h.d.taskNotify()
	return shared, nil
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

// larkBoundMentionNames 返回当前飞书会话绑定机器人自身的可匹配名字列表（仅限本会话绑定目标，不跨机器人拉入其他全局机器人）。
func (h larkHost) larkBoundMentionNames(bot lark.BotConfig, chatID string) []string {
	var names []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(names, s) {
			names = append(names, s)
		}
	}
	if b, err := h.d.store.ActiveLarkBinding(bot.ID, chatID); err == nil && b.MemberID != "" {
		if m, merr := h.d.store.Member(b.MemberID); merr == nil && m.RemovedAt == nil {
			add(m.Name)
		}
	}
	if eff, bound := h.d.resolveLarkTargetBot(bot); bound != nil {
		add(bound.Name)
	} else {
		add(eff.Name)
	}
	add(bot.Name)
	return names
}

// MatchesBotOrMember 检查飞书免 @ 群纯文本开头是否显式 @ 了当前会话绑定的机器人自身。
func (h larkHost) MatchesBotOrMember(bot lark.BotConfig, chatID, text string) bool {
	known := h.larkBoundMentionNames(bot, chatID)
	if len(known) == 0 {
		return false
	}
	mentionName, _ := extractLeadingBotMention(text, known...)
	if mentionName == "" {
		return false
	}
	for _, k := range known {
		if strings.EqualFold(k, mentionName) {
			return true
		}
	}
	return false
}

func larkTrustForOwner(isOwner bool) string {
	if isOwner {
		return store.TrustOwner
	}
	return store.TrustExternal
}

// larkMessageAuthor 计算飞书入站消息的外部作者标识与显示名：
// 非主人消息写入 "lark:<id>" 使前后端按飞书同事样式与隔离身份渲染；主人自己在飞书群发言保留本机身份（维持暖底气泡与主人头像），同时写入真实姓名供头部展示。
func larkMessageAuthor(isOwner bool, callerOpenID, callerAppID, senderName string) (externalAuthorID, authorName string) {
	sid := cmpOr(strings.TrimSpace(callerOpenID), strings.TrimSpace(callerAppID))
	name := strings.TrimSpace(senderName)
	if name != "" && (name == sid || isRawLarkSenderID(name)) {
		name = ""
	}
	if !isOwner {
		if sid != "" {
			externalAuthorID = "lark:" + sid
		} else {
			externalAuthorID = "lark:member"
		}
	}
	return externalAuthorID, name
}

func isRawLarkSenderID(name string) bool {
	return (strings.HasPrefix(name, "ou_") || strings.HasPrefix(name, "on_") || strings.HasPrefix(name, "cli_")) &&
		!strings.ContainsAny(name, " \t") && len(name) >= 12
}

func (h larkHost) PostFromLark(b store.LarkBinding, body, metaHeader string, attachments []string, isOwner bool) ([]string, error) {
	return h.PostFromLarkCaller(b, body, metaHeader, attachments, nil, isOwner, "", "", "")
}

func (h larkHost) PostFromLarkWithCard(b store.LarkBinding, body, metaHeader string, attachments []string, card *store.ExternalCard, isOwner bool) ([]string, error) {
	return h.PostFromLarkCaller(b, body, metaHeader, attachments, card, isOwner, "", "", "")
}

// PostLarkChatter 仅把飞书群内未触发机器人的普通消息/只读卡片落库为上下文记录（Targets 为空，不派发执行）。
func (h larkHost) PostLarkChatter(b store.LarkBinding, senderID, senderName, body, msgID string, card *store.ExternalCard) error {
	author := "lark:member"
	if sid := strings.TrimSpace(senderID); sid != "" {
		author = "lark:" + sid
	}
	clientID := "lark-chatter-" + strings.TrimSpace(msgID)
	if clientID == "lark-chatter-" {
		clientID = "lark-chatter-" + store.NewID("")
	}
	_, _, _, err := h.d.store.PostMessageMulti(store.PostInput{
		Discussion: b.DiscussionKey,
		ClientID:   clientID,
		Body:       strings.TrimSpace(body),
		Author:     author,
		AuthorName: strings.TrimSpace(senderName),
		Card:       card,
		At:         time.Now(),
	})
	if err != nil {
		return err
	}
	h.d.taskNotify()
	return nil
}

func (h larkHost) PostFromLarkCaller(b store.LarkBinding, body, metaHeader string, attachments []string, card *store.ExternalCard, isOwner bool, callerOpenID, callerAppID, senderName string) ([]string, error) {
	disc, err := h.d.store.Discussion(b.DiscussionKey)
	if err != nil {
		return nil, err
	}
	var attIn []discAttachIn
	for _, p := range attachments {
		attIn = append(attIn, discAttachIn{Path: p})
	}
	atts, cleanup, err := h.d.copyAttachments(disc, attIn)
	if err != nil {
		return nil, err
	}
	for _, p := range attachments {
		_ = os.Remove(p)
	}
	// 飞书消息始终路由给当前绑定的唯一机器人成员（b.MemberID），不再按正文 @ 跨机器人自动入群或多目标派发；
	// 仅当正文开头显式写了 @本机器人名 时剥掉冗余前缀（保留提及同事或其他人的 @文本）。
	postBody := body
	if !h.d.larkBindingIsUserMode(b) && b.MemberID != "" {
		if m, merr := h.d.store.Member(b.MemberID); merr == nil && m.RemovedAt == nil && strings.TrimSpace(m.Name) != "" {
			if mentionName, stripped := extractLeadingBotMention(postBody, m.Name); strings.EqualFold(mentionName, m.Name) {
				postBody = stripped
			}
		}
	}
	targets := []string{b.MemberID}
	fullBody := postBody
	if metaHeader != "" {
		if fullBody != "" {
			fullBody = metaHeader + "\n\n" + fullBody
		} else {
			fullBody = metaHeader
		}
	}
	extAuthorID, authorName := larkMessageAuthor(isOwner, callerOpenID, callerAppID, senderName)
	_, xs, _, err := h.d.store.PostMessageMulti(store.PostInput{
		Discussion:       disc.Key,
		Body:             fullBody,
		Target:           targets[0],
		Targets:          targets,
		ClientID:         "lark-" + store.NewID(""),
		Attachments:      atts,
		Card:             card,
		At:               time.Now(),
		AuthorName:       authorName,
		ExternalAuthorID: extAuthorID,
		CallerOpenID:     callerOpenID,
		CallerAppID:      callerAppID,
		Trust:            larkTrustForOwner(isOwner),
	})
	if err != nil {
		cleanup()
		return nil, err
	}
	if !isOwner && strings.EqualFold(b.ChatType, "p2p") {
		h.consumeExternalQuotaReservation(b.BotID)
	}
	h.d.taskNotify()
	h.d.discKick()
	if len(xs) == 0 {
		return nil, errors.New("failed to schedule execution")
	}
	ids := make([]string, 0, len(xs))
	for _, x := range xs {
		ids = append(ids, x.ID)
	}
	return ids, nil
}

// EnqueueTaskOnce 按稳定 clientID 为飞书任务单目标幂等入队一轮执行，返回唯一 execID。
// 不解析正文 @ 多目标路由，防止任务正文误拉入其他成员；重复 clientID 返回已有 execID，避免崩溃重放双派。
func (h larkHost) EnqueueTaskOnce(b store.LarkBinding, clientID, body, metaHeader string, attachments []string, isOwner bool, callerOpenID, callerAppID, senderName string) (string, error) {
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
	fullBody := body
	if metaHeader != "" {
		if fullBody != "" {
			fullBody = metaHeader + "\n\n" + fullBody
		} else {
			fullBody = metaHeader
		}
	}
	cid := strings.TrimSpace(clientID)
	if cid == "" {
		cid = "lark-task-" + store.NewID("")
	} else if !strings.HasPrefix(cid, "lark-") {
		cid = "lark-" + cid
	}
	extAuthorID, authorName := larkMessageAuthor(isOwner, callerOpenID, callerAppID, senderName)
	_, xs, dup, err := h.d.store.PostMessageMulti(store.PostInput{
		Discussion:       disc.Key,
		Body:             fullBody,
		Target:           b.MemberID,
		Targets:          []string{b.MemberID},
		ClientID:         cid,
		Attachments:      atts,
		At:               time.Now(),
		AuthorName:       authorName,
		ExternalAuthorID: extAuthorID,
		CallerOpenID:     callerOpenID,
		CallerAppID:      callerAppID,
		Trust:            larkTrustForOwner(isOwner),
	})
	if err != nil {
		cleanup()
		return "", err
	}
	if !dup {
		h.d.taskNotify()
		h.d.discKick()
	}
	if len(xs) == 0 {
		return "", errors.New("failed to schedule task execution")
	}
	return xs[0].ID, nil
}

// StopTaskExecIfCurrent 按指定 execID 条件停止飞书任务执行：
// 覆盖 queued/held/blocked/claimed 及 active 态，受交接门禁保护，且绝不误杀已复用到下一轮的热 worker。
func (h larkHost) StopTaskExecIfCurrent(execID, reason string) (store.TaskStopResult, error) {
	if strings.TrimSpace(execID) == "" {
		return store.TaskStopResult{Outcome: store.TaskStopNotFound}, nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "stopped by the user"
	}
	res, err := withWorkspaceOp(h.d, context.Background(), func(context.Context) (store.TaskStopResult, error) {
		r, serr := h.d.store.StopTaskExecutionIfCurrent(execID, reason, time.Now())
		if serr != nil {
			return store.TaskStopResult{}, serr
		}
		switch r.Outcome {
		case store.TaskStopCancelled:
			h.d.taskNotify()
			h.d.discKick()
			h.d.larkOnExecFinished(r.Discussion, execID, store.ExecCancelled, reason)
		case store.TaskStopStoppedActive:
			h.d.cancelOriginTasksForExecBy(r.Discussion, execID, reason, "", "")
			if r.Worker != "" {
				h.d.perms.CancelTerminal(r.Worker)
				if r.ShouldDestroyWorker {
					h.d.destroyTerminal(r.Worker, 2*time.Second)
				}
			}
			h.d.taskNotify()
			h.d.discKick()
			h.d.larkOnExecFinished(r.Discussion, execID, store.ExecStopped, reason)
		}
		return r, nil
	})
	return res, err
}

// ResolveBot 按 ID 或名字查全局机器人（供飞书 `/bot` 切换本会话机器人）。
func (h larkHost) ResolveBot(sel string) (string, string, error) {
	r, err := h.d.store.FindBot(strings.TrimPrefix(strings.TrimSpace(sel), "@"))
	if err != nil {
		return "", "", fmt.Errorf("bot %q not found", sel)
	}
	return r.ID, r.Name, nil
}

// BotNames 是全局机器人名列表（按机器人页顺序）。
func (h larkHost) BotNames() []string {
	rs, err := h.d.store.Bots()
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return out
}

// BotRefs 返回带 ID 与名称的全局机器人列表（供飞书 `/bot` 按钮选择卡片使用）。
func (h larkHost) BotRefs() []lark.BotRef {
	rs, err := h.d.store.Bots()
	if err != nil {
		return nil
	}
	out := make([]lark.BotRef, 0, len(rs))
	for _, r := range rs {
		out = append(out, lark.BotRef{ID: r.ID, Name: r.Name})
	}
	return out
}

func (h larkHost) AnswerQuestion(questionID, body string) error {
	_, err := h.d.answerDiscussion(questionID, body, "lark-"+store.NewID(""))
	return err
}

func (h larkHost) StopExecution(execID string) error {
	return h.stopExecutionWithMode(execID, stopExecUser, "", "")
}

func (h larkHost) StopExecutionBy(execID, operatorID, operatorName string) error {
	return h.stopExecutionWithMode(execID, stopExecUser, operatorID, operatorName)
}

// InterruptExecution 供飞书卡片「中断前一轮并放行」按钮调用，强制走硬停立即放行排队中的下一轮。
func (h larkHost) InterruptExecution(execID string) error {
	return h.stopExecutionWithMode(execID, stopExecForceHard, "", "")
}

func (h larkHost) InterruptExecutionBy(execID, operatorID, operatorName string) error {
	return h.stopExecutionWithMode(execID, stopExecForceHard, operatorID, operatorName)
}

func (h larkHost) stopExecutionWithMode(execID string, mode stopExecMode, actorID, actorName string) error {
	x, err := h.d.ownExecSel(execID)
	if err != nil {
		return err
	}
	if !store.ExecActive(x.State) && x.State != store.ExecQueued && x.State != store.ExecHeld {
		return nil
	}
	if x.State == store.ExecQueued || x.State == store.ExecHeld {
		_, finish, err := h.d.beginWorkspaceOperation(context.Background())
		if err != nil {
			return err
		}
		ok, cerr := h.d.store.CancelExecution(x.ID)
		finish()
		if cerr != nil {
			return cerr
		}
		if ok {
			h.d.taskNotify()
			h.d.discKick()
			h.d.larkOnExecFinished(x.Discussion, x.ID, store.ExecCancelled, "stopped by the user")
			return nil
		}
		// 若排队轮次在取消瞬间已切入运行态，则转交统一停止核心处理，避免停单丢失。
		cur, gerr := h.d.store.Execution(x.ID)
		if gerr != nil || !store.ExecActive(cur.State) {
			return nil
		}
		x = cur
	}
	return h.d.stopActiveExecution(context.Background(), x, stopExecOptions{
		mode:      mode,
		actorID:   actorID,
		actorName: actorName,
	})
}

func (h larkHost) RetryExecution(execID string) (string, error) {
	return h.RetryExecutionCaller(execID, false, "", "")
}

func (h larkHost) RetryExecutionCaller(execID string, isOwner bool, callerOpenID, callerAppID string) (string, error) {
	x, err := h.d.ownExecSel(execID)
	if err != nil {
		return "", err
	}
	trust := ""
	if callerOpenID != "" || callerAppID != "" || !isOwner {
		trust = larkTrustForOwner(isOwner)
	}
	nx, err := h.d.store.RetryExecutionWithCaller(x.ID, store.NewID("x_")+store.NewID(""), callerOpenID, callerAppID, trust, time.Now())
	if err != nil {
		return "", err
	}
	if !isOwner {
		if b, berr := h.d.store.LarkBindingByDiscussion(x.Discussion); berr == nil && strings.EqualFold(b.ChatType, "p2p") {
			h.consumeExternalQuotaReservation(b.BotID)
		}
	}
	h.d.taskNotify()
	h.d.discKick()
	return nx.ID, nil
}

// RetryForStyleGate 为个人飞书分身被出站门禁拦截的轮次排入原回合重写执行，不向讨论流插入伪造人类消息。
func (h larkHost) RetryForStyleGate(b store.LarkBinding, sourceExecID, rewritePrompt string) (string, error) {
	if !b.Active || strings.TrimSpace(sourceExecID) == "" || strings.TrimSpace(rewritePrompt) == "" {
		return "", fmt.Errorf("invalid style gate retry arguments")
	}
	nx, err := h.d.store.RetryExecutionForGate(sourceExecID, store.NewID("x_")+store.NewID(""), rewritePrompt, time.Now())
	if err != nil {
		return "", err
	}
	h.d.taskNotify()
	h.d.discKick()
	return nx.ID, nil
}

func (h larkHost) DecidePermission(permID, behavior, source string) bool {
	ok := h.d.perms.Decide(permID, behavior, source)
	if ok {
		h.d.taskNotify()
	}
	return ok
}

func (h larkHost) PermissionStatus(permID string) (string, string, bool) {
	r, ok := h.d.perms.ResolvedStatus(permID)
	if !ok {
		return "", "", false
	}
	return r.Behavior, r.Source, true
}

func (h larkHost) SavePermRequest(r store.LarkPermRequest) error {
	return h.d.store.SaveLarkPermRequest(r)
}

func (h larkHost) GetPermRequest(permID string) (store.LarkPermRequest, error) {
	return h.d.store.GetLarkPermRequest(permID)
}

func (h larkHost) UpdatePermRequestDecision(permID, state, decidedBy, decidedSource string) error {
	return h.d.store.UpdateLarkPermRequestDecision(permID, state, decidedBy, decidedSource)
}

func (h larkHost) SavePermDelivery(d store.LarkPermDelivery) error {
	return h.d.store.SaveLarkPermDelivery(d)
}

func (h larkHost) ListPermDeliveries(permID string) ([]store.LarkPermDelivery, error) {
	return h.d.store.ListLarkPermDeliveries(permID)
}

const externalQuotaReserveTTL = 5 * time.Second

func (h larkHost) consumeExternalQuotaReservation(botID string) {
	if botID == "" {
		return
	}
	h.d.lark.extQuotaMu.Lock()
	defer h.d.lark.extQuotaMu.Unlock()
	list := h.d.lark.extQuotaPending[botID]
	if len(list) == 0 {
		return
	}
	if len(list) == 1 {
		delete(h.d.lark.extQuotaPending, botID)
		return
	}
	h.d.lark.extQuotaPending[botID] = list[1:]
}

// CheckAndRecordExternalQuota 串行校验外部单聊的并发上限（含等待审批、排队与在途预占）和持久化每小时频率上限；通过后落盘计数并预占并发槽位。
func (h larkHost) CheckAndRecordExternalQuota(botID, callerOpenID string, maxConcurrent, rateLimitPerHour int) error {
	if botID == "" || callerOpenID == "" {
		return nil
	}
	h.d.lark.extQuotaMu.Lock()
	defer h.d.lark.extQuotaMu.Unlock()

	now := time.Now()
	// 清理超时的短期预占，防止 EnsureDiscussion 失败导致永久占槽
	if h.d.lark.extQuotaPending != nil {
		if list := h.d.lark.extQuotaPending[botID]; len(list) > 0 {
			cutoff := now.Add(-externalQuotaReserveTTL)
			kept := list[:0]
			for _, ts := range list {
				if ts.After(cutoff) {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(h.d.lark.extQuotaPending, botID)
			} else {
				h.d.lark.extQuotaPending[botID] = kept
			}
		}
	}

	if maxConcurrent > 0 {
		inFlight := len(h.d.lark.extQuotaPending[botID])
		bindings, err := h.d.store.ListLarkBindings(botID)
		if err == nil {
			extDiscs := map[string]bool{}
			for _, b := range bindings {
				if b.Active && !b.IsOwner && (strings.EqualFold(b.ChatType, "p2p") || strings.EqualFold(b.ChatType, "task")) {
					extDiscs[b.DiscussionKey] = true
				}
			}
			for discKey := range extDiscs {
				xs, err := h.d.store.Executions(discKey)
				if err != nil {
					continue
				}
				for _, x := range xs {
					if x.Trust == store.TrustExternal && (store.ExecActive(x.State) || store.ExecPending(x.State)) {
						inFlight++
					}
				}
			}
		}
		if inFlight >= maxConcurrent {
			return fmt.Errorf("external DM concurrency limit reached (%d/%d); please wait for ongoing tasks to finish", inFlight, maxConcurrent)
		}
	}
	if rateLimitPerHour > 0 {
		cnt, err := h.d.store.CountLarkRateEvents(botID, callerOpenID, now.Add(-time.Hour))
		if err != nil {
			return err
		}
		if cnt >= rateLimitPerHour {
			return fmt.Errorf("external DM hourly rate limit reached (%d/%d); please try again later", cnt, rateLimitPerHour)
		}
	}
	if err := h.d.store.RecordLarkRateEvent(botID, callerOpenID, now); err != nil {
		return err
	}
	if maxConcurrent > 0 {
		if h.d.lark.extQuotaPending == nil {
			h.d.lark.extQuotaPending = map[string][]time.Time{}
		}
		h.d.lark.extQuotaPending[botID] = append(h.d.lark.extQuotaPending[botID], now)
	}
	return nil
}

func (h larkHost) ExecutionSnapshotDetailed(execID string) (lark.ExecSnap, bool, error) {
	x, err := h.d.store.Execution(execID)
	if errors.Is(err, store.ErrNotFound) {
		return lark.ExecSnap{}, false, nil
	}
	if err != nil {
		return lark.ExecSnap{}, false, err
	}
	snap, ok := h.ExecutionSnapshot(execID)
	if !ok {
		return lark.ExecSnap{}, false, nil
	}
	snap.Trust = x.Trust
	return snap, true, nil
}

func (h larkHost) ExecutionSnapshot(execID string) (lark.ExecSnap, bool) {
	x, err := h.d.store.Execution(execID)
	if err != nil {
		return lark.ExecSnap{}, false
	}
	snap := lark.ExecSnap{
		ID:              x.ID,
		Discussion:      x.Discussion,
		MemberID:        x.Member,
		Agent:           x.Agent,
		Workspace:       x.WorkspaceLabel,
		State:           x.State,
		StartedAt:       x.StartedAt,
		EndedAt:         x.EndedAt,
		PendingApproval: store.ExecActive(x.State) && h.d.perms.HasPending(x.Worker),
		IsExternal:      x.Trust == store.TrustExternal,
		Trust:           x.Trust,
	}
	cfgModel, cfgEffort := x.Model, x.Effort
	if m, err := h.d.store.Member(x.Member); err == nil {
		snap.MemberName = m.Name
		if cfgModel == "" && cfgEffort == "" && (m.Agent == "" || m.Agent == x.Agent) {
			cfgModel = m.Model
			cfgEffort = m.Effort
		}
	}
	active := store.ExecActive(x.State)
	snap.Model, snap.Effort = h.d.resolveLarkModel(x.ID, x.Agent, cfgModel, cfgEffort, x.Worker, active)
	snap.ContextPct = h.d.resolveLarkContextPct(x.ID, x.Agent, x.Worker, active)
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
			snap.Draft = p.Draft
		}
		// Antigravity 等不通过 hook 上报普通工具名的 agent，用实时轨迹补齐工具名与实质调用数。
		if sum, _, ok := h.d.liveExecTrace(x); ok && len(sum.Events) > 0 {
			substantiveCount := 0
			var lastEv store.ExecTraceEvent
			for _, ev := range sum.Events {
				if lark.IsPosseControlTool(ev.Name, ev.Detail) {
					continue
				}
				n := ev.Count
				if n <= 0 {
					n = 1
				}
				substantiveCount += n
				lastEv = ev
			}
			if substantiveCount > snap.TraceCount {
				snap.TraceCount = substantiveCount
			}
			if snap.Tool == "" && lastEv.Name != "" {
				snap.Tool = lastEv.Name
				snap.ToolInput = lastEv.Detail
			}
		}
	}
	return snap, true
}

func (h larkHost) ActiveExecutionFor(discKey string) (lark.ExecSnap, bool) {
	return h.ActiveExecutionForBinding(store.LarkBinding{DiscussionKey: discKey})
}

// ActiveExecutionForBinding 在共享多成员讨论中仅匹配当前绑定成员的活跃轮次，防止 `@A /stop` 误停 `@B`；
// 在飞书独占讨论中若当前成员空闲则允许回退匹配同讨论内（例如 /role 切换前或 @其他角色产生的）活跃轮次；
// 始终排除纯本地托管子任务唤醒轮次（isLocalOnlyExec），避免飞书 /stop 越界中断本机纯本地轮次。
func (h larkHost) ActiveExecutionForBinding(b store.LarkBinding) (lark.ExecSnap, bool) {
	xs, err := h.d.store.ActiveExecutions()
	if err != nil {
		return lark.ExecSnap{}, false
	}
	if b.MemberID != "" {
		for _, x := range xs {
			if x.Discussion == b.DiscussionKey && x.Member == b.MemberID && !h.d.isLocalOnlyExec(x.ID) {
				return h.ExecutionSnapshot(x.ID)
			}
		}
		if h.isSharedBindingDiscussion(b) {
			return lark.ExecSnap{}, false
		}
	}
	for _, x := range xs {
		if x.Discussion == b.DiscussionKey && !h.d.isLocalOnlyExec(x.ID) {
			return h.ExecutionSnapshot(x.ID)
		}
	}
	return lark.ExecSnap{}, false
}

func (h larkHost) isSharedBindingDiscussion(b store.LarkBinding) bool {
	if b.DiscussionKey == "" || h.d.store == nil {
		return false
	}
	disc, derr := h.d.store.Discussion(b.DiscussionKey)
	if derr != nil {
		return true
	}
	var effBot lark.BotConfig
	if b.BotID != "" {
		if rawBot, ok := h.d.larkBotByID(b.BotID); ok {
			effBot, _ = rawBot.EffectiveForChat(b.ChatID)
		}
	}
	allBindings, _ := h.d.store.ListLarkBindings("")
	return h.d.isSharedLarkDiscussion(effBot, b, disc, allBindings)
}

// ExecutionForTerminal 是这个 worker 终端正在执行的那一轮（供审批卡落到发起它的话题里），排除纯本地唤醒轮次。
func (h larkHost) ExecutionForTerminal(termID string) (lark.ExecSnap, bool) {
	if termID == "" {
		return lark.ExecSnap{}, false
	}
	xs, err := h.d.store.ActiveExecutions()
	if err != nil {
		return lark.ExecSnap{}, false
	}
	for _, x := range xs {
		if x.Worker == termID && !h.d.isLocalOnlyExec(x.ID) {
			return h.ExecutionSnapshot(x.ID)
		}
	}
	return lark.ExecSnap{}, false
}

func (h larkHost) tightenTaskDiscussionWorkers(discKey string) error {
	_, finish, err := h.d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return err
	}
	defer finish()
	members, err := h.d.store.Members(discKey)
	if err != nil {
		return err
	}
	execs, err := h.d.store.Executions(discKey)
	if err != nil {
		return err
	}
	runningByMember := map[string]bool{}
	for _, x := range execs {
		if store.ExecActive(x.State) {
			runningByMember[x.Member] = true
		}
	}
	for _, m := range members {
		// 无论成员是否空闲，先清除原生会话恢复 ID 并标记待轮换，防止跨信任降级后恢复高权上下文。
		if cerr := h.d.store.ClearMemberNativeSession(m.ID); cerr != nil {
			return cerr
		}
		h.d.dropNativeBotSync(m.ID)
		if m.Worker == "" && m.TaskID == "" && !runningByMember[m.ID] {
			continue
		}
		if m.Worker != "" {
			h.d.perms.CancelTerminal(m.Worker)
		}
		if !runningByMember[m.ID] && m.Worker != "" {
			if old, rerr := h.d.store.ReleaseWorker(m.ID, false); rerr == nil {
				h.d.closeDiscWorker(old.TaskID, old.Worker)
				continue
			}
		}
		nextM := m
		nextM.ApplyPending = true
		if _, _, cerr := h.d.commitMemberConfig(m, nextM); cerr != nil {
			return cerr
		}
	}
	return nil
}

func (h larkHost) SaveCard(c store.LarkCard) error { return h.d.store.SaveLarkCard(c) }
func (h larkHost) GetCard(kind, refID string) (store.LarkCard, error) {
	return h.d.store.LarkCard(kind, refID)
}
func (h larkHost) CardByMessageID(cardMsgID string) (store.LarkCard, error) {
	return h.d.store.LarkCardByMessageID(cardMsgID)
}
func (h larkHost) ExecutionReply(execID string) (string, bool) {
	if execID == "" {
		return "", false
	}
	x, err := h.d.store.Execution(execID)
	if err != nil || x.Reply == "" || strings.HasPrefix(x.Reply, "sha256:") {
		return "", false
	}
	msg, err := h.d.store.DiscMessage(x.Reply)
	if err != nil {
		return "", false
	}
	return msg.Body, true
}
func (h larkHost) ClaimResultAction(execID, acted string) (bool, store.LarkCard, error) {
	return h.d.store.ClaimLarkResultAction(execID, acted)
}
func (h larkHost) ResetResultAction(execID, acted string) error {
	return h.d.store.ResetLarkResultAction(execID, acted)
}

// PostResultAction 由结果卡快捷操作按钮发起新一轮跟进：定向路由回原结果卡所属成员并引用原回复，
// 并保持与 PostFromLark 一致的非主人权限边界（非默认写权限成员仅主人可触发）。
func (h larkHost) PostResultAction(b store.LarkBinding, sourceExecID, body, metaHeader string, isOwner bool) ([]string, error) {
	return h.PostResultActionCaller(b, sourceExecID, body, metaHeader, isOwner, "", "", "")
}

func (h larkHost) PostResultActionCaller(b store.LarkBinding, sourceExecID, body, metaHeader string, isOwner bool, callerOpenID, callerAppID, senderName string) ([]string, error) {
	disc, err := h.d.store.Discussion(b.DiscussionKey)
	if err != nil {
		return nil, err
	}
	if disc.Status != store.DiscussionActive {
		return nil, store.ErrArchived
	}
	targetID := b.MemberID
	var quoteID string
	if sourceExecID != "" {
		x, xerr := h.d.store.Execution(sourceExecID)
		if xerr != nil || x.Discussion != disc.Key {
			return nil, store.ErrNotFound
		}
		if x.Reply != "" && !strings.HasPrefix(x.Reply, "sha256:") {
			quoteID = x.Reply
		}
		if x.Member != "" {
			m, merr := h.d.store.Member(x.Member)
			if merr != nil || m.Discussion != disc.Key || m.RemovedAt != nil {
				return nil, store.ErrMemberGone
			}
			if !isOwner && m.ID != b.MemberID && m.Permission != store.BotPermReadOnly {
				return nil, errors.New("only the Posse owner can trigger non-readonly members other than the default one")
			}
			targetID = m.ID
		}
	}
	if targetID == "" {
		return nil, errors.New("no target member for result action")
	}
	fullBody := body
	if metaHeader != "" {
		if fullBody != "" {
			fullBody = metaHeader + "\n\n" + fullBody
		} else {
			fullBody = metaHeader
		}
	}
	// 结果卡并发/重复点击已由 ClaimResultAction 原子防重；失败或停止回滚后允许原地重试或改点其他按钮，
	// 每次跟进必须使用独立 clientID，避免 PostMessageMulti 去重返回已终结的旧执行导致卡片永久卡死在 Working…。
	clientID := "lark-" + store.NewID("")
	if sourceExecID != "" {
		clientID = "lark-action-" + sourceExecID + "-" + store.NewID("")
	}
	extAuthorID, authorName := larkMessageAuthor(isOwner, callerOpenID, callerAppID, senderName)
	_, xs, _, err := h.d.store.PostMessageMulti(store.PostInput{
		Discussion:       disc.Key,
		Body:             fullBody,
		Quote:            quoteID,
		Target:           targetID,
		Targets:          []string{targetID},
		ClientID:         clientID,
		At:               time.Now(),
		AuthorName:       authorName,
		ExternalAuthorID: extAuthorID,
		CallerOpenID:     callerOpenID,
		CallerAppID:      callerAppID,
		Trust:            larkTrustForOwner(isOwner),
	})
	if err != nil {
		return nil, err
	}
	if !isOwner && strings.EqualFold(b.ChatType, "p2p") {
		h.consumeExternalQuotaReservation(b.BotID)
	}
	h.d.taskNotify()
	h.d.discKick()
	if len(xs) == 0 {
		return nil, errors.New("failed to schedule execution")
	}
	ids := make([]string, 0, len(xs))
	for _, x := range xs {
		ids = append(ids, x.ID)
	}
	return ids, nil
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
func (h larkHost) HasEvent(botID, eventKey string) (bool, error) {
	return h.d.store.HasLarkEvent(botID, eventKey)
}

func (h larkHost) MarkEvent(botID, eventKey string) (bool, error) {
	return h.d.store.MarkLarkEvent(botID, eventKey, time.Now())
}

func (h larkHost) GetWatermark(botID, chatID string) (time.Time, bool) {
	return h.d.store.GetLarkWatermark(botID, chatID)
}

func (h larkHost) AdvanceWatermark(botID, chatID string, at time.Time) error {
	return h.d.store.AdvanceLarkWatermark(botID, chatID, at)
}

func (h larkHost) MarkBindingContext(bindingID, msgID string) error {
	return h.d.store.UpdateLarkBindingLastCtxMsgID(bindingID, msgID)
}

func (h larkHost) MutateChatOverride(botID, chatID string, mutate func(*lark.ChatOverride)) (lark.BotConfig, error) {
	return h.d.mutateLarkChatOverride(botID, chatID, mutate)
}

func (h larkHost) ListAgentModels(ctx context.Context, agentName string) []lark.ModelRef {
	ag := agent.NormalizeName(agentName)
	if ag == "" {
		return nil
	}
	ml, ok := h.d.cachedAgentModels(ag)
	if !ok || len(ml.Models) == 0 {
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ml = h.d.fetchAgentModels(qctx, ag, false)
		cancel()
	}
	out := make([]lark.ModelRef, 0, len(ml.Models))
	for _, m := range ml.Models {
		// 保持各模型原样 Efforts：空切片表示该模型不支持思考档位，不可回填全局档位误导渲染。
		out = append(out, lark.ModelRef{
			ID:            m.ID,
			Label:         m.Label,
			Efforts:       append([]string(nil), m.Efforts...),
			DefaultEffort: m.DefaultEffort,
			Default:       m.Default,
		})
	}
	return out
}

func (h larkHost) SwitchModel(b store.LarkBinding, model, effort string, effortOnly bool) (string, string, error) {
	m, err := h.d.store.Member(b.MemberID)
	if err != nil {
		return "", "", err
	}
	targetModel := strings.TrimSpace(model)
	targetEffort := strings.TrimSpace(effort)
	if effortOnly {
		targetModel = m.Model
	}
	if targetModel != "" || targetEffort != "" {
		var catPtr *agent.ModelList
		if ml, ok := h.d.cachedAgentModels(m.Agent); ok {
			catPtr = &ml
		} else {
			qctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			ml := h.d.fetchAgentModels(qctx, m.Agent, false)
			cancel()
			if len(ml.Models) > 0 || len(ml.Efforts) > 0 {
				catPtr = &ml
			}
		}
		// OpenCode 在默认模型下调思考档位需解析到目录默认模型，避免 ValidateModelWithCatalog 报未选模型。
		if agent.NormalizeName(m.Agent) == "opencode" && targetModel == "" && targetEffort != "" && catPtr != nil && catPtr.DefaultModel != "" {
			targetModel = catPtr.DefaultModel
		}
		if err := agent.ValidateModelWithCatalog(m.Agent, agent.Model{Name: targetModel, Effort: targetEffort}, catPtr); err != nil {
			return "", "", err
		}
		// 默认模型（targetModel == ""）时 ValidateModelWithCatalog 直接放行，此处显式校验 targetEffort 合法性。
		if targetModel == "" && targetEffort != "" {
			if err := validateDefaultModelEffort(m.Agent, targetEffort, catPtr); err != nil {
				return "", "", err
			}
		}
	}
	m.Model = targetModel
	m.Effort = targetEffort
	_, finish, err := h.d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return "", "", err
	}
	defer finish()
	old, _, err := h.d.store.UpdateMemberApplyNow(m)
	if err != nil {
		return "", "", err
	}
	h.d.dropNativeBotSync(m.ID)
	if old.Worker != "" {
		h.d.perms.ClearTerminal(old.Worker)
		h.d.destroyTerminal(old.Worker, 2*time.Second)
	}
	h.d.taskNotify()
	return m.Model, m.Effort, nil
}

func validateDefaultModelEffort(agentName, effort string, cat *agent.ModelList) error {
	var allowed []string
	if cat != nil {
		for _, opt := range cat.Models {
			if (cat.DefaultModel != "" && strings.EqualFold(opt.ID, cat.DefaultModel)) || (cat.DefaultModel == "" && opt.Default) {
				allowed = opt.Efforts
				break
			}
		}
		if len(allowed) == 0 && len(cat.Models) == 0 {
			allowed = cat.Efforts
		}
	}
	if len(allowed) == 0 && cat == nil {
		allowed = agent.DefaultEfforts(agentName)
	}
	if len(allowed) == 0 {
		return fmt.Errorf("default model for %s does not support reasoning effort", agentName)
	}
	for _, a := range allowed {
		if strings.EqualFold(a, effort) {
			return nil
		}
	}
	return fmt.Errorf("invalid reasoning effort %q (allowed: %s)", effort, strings.Join(allowed, ", "))
}

func (h larkHost) CompactSession(b store.LarkBinding, instructions string) error {
	if _, active := h.ActiveExecutionFor(b.DiscussionKey); active {
		return errors.New("Wait for the active round to finish or run `/stop` before compacting.")
	}
	m, err := h.d.store.Member(b.MemberID)
	if err != nil || m.Worker == "" {
		return errors.New("No active session to compact.")
	}
	if q, qerr := h.d.store.MemberQueue(m.ID); qerr == nil {
		for _, x := range q {
			switch x.State {
			case store.ExecQueued, store.ExecHeld, store.ExecBlocked, store.ExecStarting, store.ExecRunning, store.ExecWaiting:
				return errors.New("Wait for the active round to finish or run `/stop` before compacting.")
			}
		}
	}
	s := h.d.liveSession(m.Worker)
	if s == nil || !s.Running() {
		return errors.New("No active session to compact.")
	}
	name := agent.NormalizeName(s.agentName())
	if !slices.Contains(agent.Known, name) {
		return errors.New("No active session to compact.")
	}
	st := s.Agent()
	ready := st.Status == agent.StatusIdle || agent.Parked(st) || s.discussionReady()
	if !ready && (st.Status == "" || st.Status == agent.StatusStarting) {
		ready = nativechat.IdleEmptyInput(name, s.Screen())
	}
	if !ready {
		return errors.New("Session is busy; try `/compact` again when idle.")
	}
	cmd := "/compact"
	// 仅 Claude CLI 支持在 /compact 后附加保留指示，且单行化防止注入换行执行任意命令。
	if name == "claude" {
		if note := strings.Join(strings.Fields(strings.TrimSpace(instructions)), " "); note != "" {
			cmd = "/compact " + note
		}
	}
	runGen := s.runGen
	prevInterrupt := s.lastInterrupt()
	prevSoftStop := s.softStopSeq()
	preInput := s.LastInput()
	preTyping := s.lastUserTyping()
	prevRoundAt := s.lastRoundStart()
	prevBusy := s.lastBusy()
	_, prevAgentGen := s.agentIdentity()
	// 在写入 payload 前即刻递增确认序号，令尚未到期的旧确认协程失效，避免并发 /compact 抢发双回车。
	confirmSeq := s.nextConfirmSeq()
	policy := agent.SendPolicyFor(name)
	payload := policy.EncodeText(cmd, s.BracketedPaste())
	if err := s.Inject(payload); err != nil {
		return err
	}
	if delay := policy.EnterDelayFor(cmd, agent.SendSlashCommand); delay > 0 {
		time.Sleep(delay)
	}
	// 睡眠后复核会话存活、运行代次、确认序号、软停/中断、用户输入、轮次与等待审批态，避免补发误提交。
	if h.d.stopping.Load() || h.d.handoff.active() {
		return errors.New("Compact aborted because session state changed.")
	}
	cur := h.d.liveSession(m.Worker)
	if cur == nil || cur != s || !cur.Running() || cur.runGen != runGen ||
		cur.currentConfirmSeq() != confirmSeq ||
		cur.softStopSeq() != prevSoftStop || !cur.lastInterrupt().Equal(prevInterrupt) ||
		!cur.LastInput().Equal(preInput) || !cur.lastUserTyping().Equal(preTyping) ||
		!cur.lastRoundStart().Equal(prevRoundAt) ||
		cur.Agent().Status == agent.StatusWaiting {
		return errors.New("Compact aborted because session state changed.")
	}
	if _, curAgentGen := cur.agentIdentity(); curAgentGen != prevAgentGen {
		return errors.New("Compact aborted because session state changed.")
	}
	postEnterAt := time.Now()
	prevTurn := s.markOSCTurnBegun()
	if err := s.Inject([]byte("\r")); err != nil {
		s.restoreOSCTurn(prevTurn)
		return err
	}
	discKey := b.DiscussionKey
	memberID := m.ID
	workerID := m.Worker
	h.d.scheduleDeliverConfirm(deliverConfirmSpec{
		source:        "compact",
		terminalID:    workerID,
		session:       s,
		agentName:     name,
		sentText:      cmd,
		runGen:        runGen,
		confirmSeq:    confirmSeq,
		prevInterrupt: prevInterrupt,
		prevSoftStop:  prevSoftStop,
		postEnterAt:   postEnterAt,
		postEnterIn:   preInput,
		prevTyping:    preTyping,
		prevRoundAt:   prevRoundAt,
		prevBusy:      prevBusy,
		prevAgentGen:  prevAgentGen,
		extraCheck: func() bool {
			if h.d.store == nil {
				return false
			}
			curM, merr := h.d.store.Member(memberID)
			if merr != nil || curM.RemovedAt != nil || curM.Worker != workerID {
				return false
			}
			if _, active := h.ActiveExecutionFor(discKey); active {
				return false
			}
			q, qerr := h.d.store.MemberQueue(memberID)
			if qerr != nil {
				return false
			}
			for _, x := range q {
				switch x.State {
				case store.ExecQueued, store.ExecHeld, store.ExecBlocked, store.ExecStarting, store.ExecRunning, store.ExecWaiting:
					return false
				}
			}
			return true
		},
	})
	return nil
}

func (h larkHost) StatusExtras(b store.LarkBinding) lark.StatusExtras {
	var out lark.StatusExtras
	if m, err := h.d.store.Member(b.MemberID); err == nil {
		alive := false
		if m.Worker != "" {
			if pct, ok, isAlive := h.d.liveSessionContextPct(m.Agent, m.Worker); isAlive {
				alive = true
				if ok {
					out.ContextPct = &pct
				}
			}
		}
		// 仅在无存活 worker 时回退读取上一轮冻结快照；存活终端返回未知（如刚 /compact）时绝不回退旧值。
		if !alive && out.ContextPct == nil {
			if lastID, _, found := h.LatestExecutionForMember(b.DiscussionKey, b.MemberID); found {
				if pct, ok := h.d.frozenExecContextPct(lastID); ok {
					out.ContextPct = &pct
				}
			}
		}
		if q, err := h.d.store.MemberQueue(m.ID); err == nil {
			for _, x := range q {
				if (x.State == store.ExecQueued || x.State == store.ExecHeld) && !h.d.isLocalOnlyExec(x.ID) {
					out.QueuedCount++
				}
			}
		}
	}
	if origins, err := h.d.store.RunningTaskOriginsForDiscussion(b.DiscussionKey); err == nil {
		out.RunningTasks = countManagedRunningOrigins(origins)
	}
	return out
}

func (h larkHost) RunningTasksForDiscussion(discKey string) []lark.RunningTaskRef {
	origins, err := h.d.store.RunningTaskOriginsForDiscussion(discKey)
	if err != nil || len(origins) == 0 {
		return nil
	}
	out := make([]lark.RunningTaskRef, 0, len(origins))
	for _, o := range origins {
		if o.LocalOnly {
			continue
		}
		tk, err := h.d.store.Task(o.TaskID)
		if err != nil {
			continue
		}
		out = append(out, lark.RunningTaskRef{
			ID:        tk.ID,
			Title:     tk.Title,
			Agent:     tk.Agent,
			Model:     tk.Model,
			Status:    tk.Status,
			CreatedAt: tk.CreatedAt,
		})
	}
	return out
}

func (h larkHost) StopRunningTasksForBinding(b store.LarkBinding, operatorID, operatorName string) (int, error) {
	// 共享多成员讨论中按绑定成员过滤，避免 `@A /stop` 误停 `@B` 的后台子任务；
	// 飞书独占讨论与 `/tasks`、`StopOriginTask` 口径一致，兼容 `/role` 切换后仍能停掉原成员在途子任务。
	memberFilter := b.MemberID
	if !h.isSharedBindingDiscussion(b) {
		memberFilter = ""
	}
	n := h.d.cancelManagedOriginTasksForDiscussionBy(b.DiscussionKey, memberFilter, "stopped by the user", operatorID, operatorName)
	if n > 0 {
		h.d.taskNotify()
	}
	return n, nil
}

func (h larkHost) originTaskRef(o store.TaskOrigin, tk store.Task, retried, archived bool) lark.OriginTaskRef {
	return lark.OriginTaskRef{
		ID:            tk.ID,
		Title:         tk.Title,
		Status:        tk.Status,
		DiscussionKey: o.DiscussionKey,
		MemberID:      o.MemberID,
		OriginExec:    o.OriginExec,
		RetryOf:       o.RetryOf,
		StoppedBy:     o.StoppedBy,
		StoppedByName: o.StoppedByName,
		RetriedByName: o.RetriedByName,
		Retried:       retried,
		Archived:      archived,
		CreatedAt:     tk.CreatedAt,
	}
}

func (h larkHost) OriginTasksForExec(discKey, originExec string) []lark.OriginTaskRef {
	if discKey == "" || originExec == "" || h.d.store == nil {
		return nil
	}
	origins, err := h.d.store.TaskOriginsForExec(discKey, originExec)
	if err != nil || len(origins) == 0 {
		return nil
	}
	archived := false
	if disc, derr := h.d.store.Discussion(discKey); derr != nil || disc.Status != store.DiscussionActive {
		archived = true
	}
	retried := make(map[string]bool, len(origins))
	for _, o := range origins {
		if o.RetryOf != "" {
			retried[o.RetryOf] = true
		}
	}
	out := make([]lark.OriginTaskRef, 0, len(origins))
	for _, o := range origins {
		if o.LocalOnly {
			continue
		}
		tk, terr := h.d.store.Task(o.TaskID)
		if terr != nil {
			continue
		}
		out = append(out, h.originTaskRef(o, tk, retried[o.TaskID] || h.d.store.HasRetriedOrigin(o.TaskID), archived))
	}
	return out
}

func (h larkHost) OriginTaskByID(taskID string) (lark.OriginTaskRef, bool) {
	if taskID == "" || h.d.store == nil {
		return lark.OriginTaskRef{}, false
	}
	o, err := h.d.store.TaskOrigin(taskID)
	if err != nil || o.LocalOnly {
		return lark.OriginTaskRef{}, false
	}
	tk, err := h.d.store.Task(taskID)
	if err != nil {
		return lark.OriginTaskRef{}, false
	}
	archived := false
	if disc, derr := h.d.store.Discussion(o.DiscussionKey); derr != nil || disc.Status != store.DiscussionActive {
		archived = true
	}
	return h.originTaskRef(o, tk, h.d.store.HasRetriedOrigin(o.TaskID), archived), true
}

func (h larkHost) StopOriginTask(b store.LarkBinding, taskID, operatorID, operatorName string) (lark.OriginTaskRef, bool, error) {
	if h.d.store != nil {
		if o, err := h.d.store.TaskOrigin(strings.TrimSpace(taskID)); err == nil && o.LocalOnly {
			return lark.OriginTaskRef{}, false, store.ErrNotFound
		}
	}
	// 单任务按钮已显式指定 taskID 并校验 DiscussionKey 归属，不按当前默认 MemberID 限制，兼容同群 @其他成员与 /role 切换；
	// 飞书侧回调会同步刷新受理卡，此处传 notifyLark=false 避免双重 PatchCard。
	stopped, origin, err := h.d.stopOriginTask(b.DiscussionKey, "", taskID, "stopped by the user", operatorID, operatorName, false)
	if err != nil {
		return lark.OriginTaskRef{}, false, err
	}
	if ref, ok := h.OriginTaskByID(taskID); ok {
		return ref, stopped, nil
	}
	return lark.OriginTaskRef{
		ID:            taskID,
		DiscussionKey: origin.DiscussionKey,
		MemberID:      origin.MemberID,
		OriginExec:    origin.OriginExec,
		StoppedBy:     origin.StoppedBy,
		StoppedByName: origin.StoppedByName,
	}, stopped, nil
}

func (h larkHost) RetryOriginTask(b store.LarkBinding, taskID string, isOwner bool, operatorID, operatorName string) (lark.OriginTaskRef, error) {
	if h.d.store != nil {
		if o, err := h.d.store.TaskOrigin(strings.TrimSpace(taskID)); err == nil && o.LocalOnly {
			return lark.OriginTaskRef{}, store.ErrNotFound
		}
	}
	newTask, newOrigin, err := h.d.retryOriginTask(b.DiscussionKey, "", taskID, isOwner, operatorID, operatorName)
	if err != nil {
		return lark.OriginTaskRef{}, err
	}
	if ref, ok := h.OriginTaskByID(newTask.ID); ok {
		return ref, nil
	}
	return lark.OriginTaskRef{
		ID:            newTask.ID,
		Title:         newTask.Title,
		Status:        newTask.Status,
		DiscussionKey: newOrigin.DiscussionKey,
		MemberID:      newOrigin.MemberID,
		OriginExec:    newOrigin.OriginExec,
		RetriedByName: newOrigin.RetriedByName,
		CreatedAt:     newTask.CreatedAt,
	}, nil
}

func (h larkHost) QueuedExecutions(b store.LarkBinding) []lark.QueuedExecRef {
	q, err := h.d.store.MemberQueue(b.MemberID)
	if err != nil || len(q) == 0 {
		return nil
	}
	out := make([]lark.QueuedExecRef, 0, len(q))
	for _, x := range q {
		if x.State != store.ExecQueued && x.State != store.ExecHeld {
			continue
		}
		snippet := ""
		if msg, merr := h.d.store.DiscMessage(x.Message); merr == nil {
			snippet = stripFeishuMetaHeader(msg.Body)
		}
		out = append(out, lark.QueuedExecRef{
			ID:        x.ID,
			State:     x.State,
			CreatedAt: x.CreatedAt,
			Snippet:   snippet,
		})
	}
	return out
}

func stripFeishuMetaHeader(body string) string {
	lines := strings.Split(strings.TrimSpace(body), "\n")
	i := 0
	for i < len(lines) {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			i++
			continue
		}
		if line == "[Feishu User Persona Mode]" {
			i++
			for i < len(lines) {
				tl := strings.TrimSpace(lines[i])
				if tl == "" {
					i++
					continue
				}
				if strings.HasPrefix(tl, "The incoming message is ") ||
					strings.HasPrefix(tl, "Draft a concise plain-text Feishu reply ") ||
					strings.HasPrefix(tl, "If colleagues are chatting with each other") {
					i++
					continue
				}
				break
			}
			if i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "<user_chat_style") {
				closed := -1
				for j := i; j < len(lines); j++ {
					if strings.Contains(lines[j], "</user_chat_style>") {
						closed = j
						break
					}
				}
				if closed >= 0 {
					i = closed + 1
					continue
				}
				break
			}
			continue
		}
		if strings.HasPrefix(line, "[Feishu ") || strings.HasPrefix(line, "[Auto-triage") {
			i++
			continue
		}
		// 跳过多行群聊上下文块与引用块（直到遇到空行）
		if strings.HasPrefix(line, "[Recent group messages") || strings.HasPrefix(line, "[Quoted message") {
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
				i++
			}
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines[i:], "\n"))
}

func (h larkHost) ClearQueuedExecutions(b store.LarkBinding) (int, error) {
	q, err := h.d.store.MemberQueue(b.MemberID)
	if err != nil {
		return 0, err
	}
	var targets []store.Execution
	for _, x := range q {
		if x.State == store.ExecQueued || x.State == store.ExecHeld {
			targets = append(targets, x)
		}
	}
	if len(targets) == 0 {
		return 0, nil
	}
	_, finish, err := h.d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return 0, err
	}
	defer finish()
	cleared := 0
	for _, x := range targets {
		ok, cerr := h.d.store.CancelExecution(x.ID)
		if cerr != nil {
			return cleared, cerr
		}
		if ok {
			cleared++
			h.d.larkOnExecFinished(x.Discussion, x.ID, store.ExecCancelled, "stopped by the user")
		}
	}
	if cleared > 0 {
		h.d.taskNotify()
		h.d.discKick()
	}
	return cleared, nil
}

func (h larkHost) LatestExecutionForMember(discKey, memberID string) (string, string, bool) {
	xs, err := h.d.store.Executions(discKey)
	if err != nil {
		return "", "", false
	}
	// Executions 已按 created_at, rowid 升序返回；跳过被合并到前序回合的 ExecMerged 记录，取最后一条属于该成员的执行。
	var best store.Execution
	found := false
	for _, x := range xs {
		if x.Member != memberID || x.State == store.ExecMerged {
			continue
		}
		best = x
		found = true
	}
	if !found {
		return "", "", false
	}
	return best.ID, best.State, true
}

func (h larkHost) SaveTaskRun(r store.LarkTaskRun) error {
	if h.d.store == nil {
		return nil
	}
	return h.d.store.SaveLarkTaskRun(r)
}

func (h larkHost) SaveTaskRunCAS(r store.LarkTaskRun, expectedGen int64) error {
	if h.d.store == nil {
		return nil
	}
	return h.d.store.SaveLarkTaskRunCAS(r, expectedGen)
}

func (h larkHost) GetTaskRun(botID, taskGUID string) (store.LarkTaskRun, error) {
	if h.d.store == nil {
		return store.LarkTaskRun{}, store.ErrNotFound
	}
	return h.d.store.LarkTaskRun(botID, taskGUID)
}

func (h larkHost) GetTaskRunByDiscussion(discKey string) (store.LarkTaskRun, error) {
	if h.d.store == nil {
		return store.LarkTaskRun{}, store.ErrNotFound
	}
	return h.d.store.LarkTaskRunByDiscussion(discKey)
}

func (h larkHost) ListTaskRunsByStates(botID string, states ...string) ([]store.LarkTaskRun, error) {
	if h.d.store == nil {
		return nil, nil
	}
	return h.d.store.ListLarkTaskRunsByStates(botID, states...)
}

func (h larkHost) ListTaskRunsForReconcile(botID string) ([]store.LarkTaskRun, error) {
	if h.d.store == nil {
		return nil, nil
	}
	return h.d.store.ListLarkTaskRunsForReconcile(botID)
}

func (h larkHost) GetTaskCommand(botID, taskGUID, executionID string) (store.LarkTaskCommand, error) {
	if h.d.store == nil {
		return store.LarkTaskCommand{}, store.ErrNotFound
	}
	return h.d.store.GetLarkTaskCommand(botID, taskGUID, executionID)
}

func (h larkHost) SaveTaskCommand(c store.LarkTaskCommand) error {
	if h.d.store == nil {
		return nil
	}
	return h.d.store.SaveLarkTaskCommand(c)
}

func (h larkHost) GetTaskExecResult(execID string) (store.LarkTaskExecResult, error) {
	if h.d.store == nil {
		return store.LarkTaskExecResult{}, store.ErrNotFound
	}
	return h.d.store.GetLarkTaskExecResult(execID)
}

func (h larkHost) TaskDeliveryAllowedRoots(discKey, workspaceID string) []string {
	var roots []string
	if workspaceID != "" {
		if w, err := h.resolveWorkspace(workspaceID); err == nil && w.Path != "" {
			roots = append(roots, w.Path)
		}
	}
	if len(roots) == 0 && discKey != "" && h.d.store != nil {
		if disc, err := h.d.store.Discussion(discKey); err == nil && disc.WorkspaceID != "" {
			if w, err := h.resolveWorkspace(disc.WorkspaceID); err == nil && w.Path != "" {
				roots = append(roots, w.Path)
			}
		}
	}
	if h.d.cfg.Home != "" {
		roots = append(roots, filepath.Join(h.d.cfg.Home, "notes"))
	}
	return roots
}
