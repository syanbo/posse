package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/userprofile"
)

// botChatGroupItem 描述挂在某个机器人名下的飞书同事群分身及其当前活跃会话摘要。
type botChatGroupItem struct {
	BotID         string                   `json:"botId"`
	BotName       string                   `json:"botName"`
	ChatID        string                   `json:"chatId"`
	ChatName      string                   `json:"chatName"`
	WorkspaceID   string                   `json:"workspaceId,omitempty"`
	TriggerPolicy string                   `json:"triggerPolicy,omitempty"`
	NoMention     bool                     `json:"noMention,omitempty"`
	Discussion    *store.DiscussionSummary `json:"discussion,omitempty"`
}

// botChatTaskItem 描述聚合到某个机器人名下展示的运行中任务终端（供移动端与桌面端对齐展示与直达）。
type botChatTaskItem struct {
	TerminalID     string    `json:"terminalId"`
	WorkspaceID    string    `json:"workspaceId"`
	WorktreeID     string    `json:"worktreeId"`
	WorkspaceName  string    `json:"workspaceName,omitempty"`
	Title          string    `json:"title"`
	CustomName     string    `json:"customName,omitempty"`
	TaskTitle      string    `json:"taskTitle,omitempty"`
	TaskID         string    `json:"taskId"`
	ScheduleID     string    `json:"scheduleId,omitempty"`
	Agent          string    `json:"agent,omitempty"`
	PosseStatus    string    `json:"posseStatus,omitempty"`
	State          string    `json:"state,omitempty"`
	SessionID      string    `json:"sessionId,omitempty"`
	TranscriptPath string    `json:"transcriptPath,omitempty"`
	ToolName       string    `json:"toolName,omitempty"`
	Prompt         string    `json:"prompt,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
}

// botChatItem 汇总单个机器人的多条并行 1:1 直聊、飞书单聊绑定、名下飞书同事群分身与运行中任务终端。
type botChatItem struct {
	Bot           store.Bot                 `json:"bot"`
	DirectChat    *store.DiscussionSummary  `json:"directChat,omitempty"`
	Chats         []store.DiscussionSummary `json:"chats,omitempty"`
	LarkDMAppID   string                    `json:"larkDmAppId,omitempty"`
	LarkDMAppName string                    `json:"larkDmAppName,omitempty"`
	LarkGroups    []botChatGroupItem        `json:"larkGroups,omitempty"`
	Tasks         []botChatTaskItem         `json:"tasks,omitempty"`
}

// botChatList 返回全量机器人的 1:1 直聊与飞书会话视图（供桌面侧栏与移动端共用）。
func (d *Daemon) botChatList(ctx context.Context, _ json.RawMessage) (any, error) {
	bots, err := d.store.BotsContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list bots: %v", err)
	}
	seq, err := d.store.DiscussionSeqContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "read discussion seq: %v", err)
	}
	seq = d.perms.ListSeq(seq)
	summaries, err := d.store.DiscussionSummariesContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list discussions: %v", err)
	}
	if pendingByDisc := d.discPendingPermsByKey(); len(pendingByDisc) > 0 {
		for i := range summaries {
			if n := pendingByDisc[summaries[i].Key]; n > 0 {
				summaries[i].PendingPerms = n
			}
		}
	}
	if waitingByDisc := d.discLiveWaitingByKey(); len(waitingByDisc) > 0 {
		for i := range summaries {
			if n := waitingByDisc[summaries[i].Key]; n > 0 {
				summaries[i].LiveWaiting = n
			}
		}
	}
	self := d.store.Self()

	// 建立索引：按 discussion key、按 bot_id（多条并行会话，已按最近变更倒序）、按 (larkBotID, larkChatID)
	byKey := make(map[string]store.DiscussionSummary, len(summaries))
	chatsByBot := make(map[string][]store.DiscussionSummary)
	byLarkChat := make(map[string]store.DiscussionSummary)
	for _, s := range summaries {
		if s.Status != store.DiscussionActive {
			continue
		}
		byKey[s.Key] = s
		if s.BotID != "" {
			chatsByBot[s.BotID] = append(chatsByBot[s.BotID], s)
		}
		if s.Lark && s.LarkBotID != "" && s.LarkChatID != "" {
			byLarkChat[s.LarkBotID+"\x00"+s.LarkChatID] = s
		}
	}

	d.lark.cfgMu.Lock()
	cfg, _ := lark.LoadConfig(d.cfg.Home)
	d.lark.cfgMu.Unlock()

	ownerP2PByDisc := map[string]bool{}
	if bindings, berr := d.store.ListLarkBindings(""); berr == nil {
		for _, b := range bindings {
			if b.Active && b.ChatType == "p2p" && b.IsOwner {
				ownerP2PByDisc[b.DiscussionKey] = true
			}
		}
	}

	tasksByBot := d.botChatTasksByBot(ctx, bots)
	liveBots := make(map[string]bool, len(bots))
	itemIdxByBot := make(map[string]int, len(bots))
	for i, r := range bots {
		liveBots[r.ID] = true
		itemIdxByBot[r.ID] = i
	}

	usedDisc := map[string]bool{}
	items := make([]botChatItem, 0, len(bots))
	for _, r := range bots {
		it := botChatItem{Bot: r, Tasks: tasksByBot[r.ID]}
		if list := chatsByBot[r.ID]; len(list) > 0 {
			it.Chats = append([]store.DiscussionSummary(nil), list...)
			cp := list[0]
			it.DirectChat = &cp
			for _, dm := range list {
				usedDisc[dm.Key] = true
			}
		}
		for _, app := range cfg.Bots {
			if !app.IsUserMode() && app.TargetBotID == r.ID {
				if it.LarkDMAppID == "" {
					it.LarkDMAppID = app.ID
					it.LarkDMAppName = cmpOr(app.Name, app.Profile)
				}
				// 兜底：若主人的飞书单聊 p2p 绑定早于 bot_id 产生，补关联为该机器人的并行会话之一
				for _, s := range summaries {
					if s.Status == store.DiscussionActive && s.Lark && s.LarkBotID == app.ID && s.LarkChatType == "p2p" && ownerP2PByDisc[s.Key] && !usedDisc[s.Key] {
						cp := s
						it.Chats = append(it.Chats, cp)
						usedDisc[s.Key] = true
					}
				}
			}
			for _, ch := range app.Chats {
				effBotID := ch.TargetBotID
				if effBotID == "" && !app.IsUserMode() {
					effBotID = app.TargetBotID
				}
				if effBotID != r.ID {
					continue
				}
				eff, noMention := app.EffectiveForChat(ch.ChatID)
				grp := botChatGroupItem{
					BotID:         app.ID,
					BotName:       cmpOr(app.Name, app.Profile),
					ChatID:        ch.ChatID,
					ChatName:      cmpOr(ch.Name, ch.ChatID),
					WorkspaceID:   eff.WorkspaceID,
					TriggerPolicy: eff.TriggerPolicy,
					NoMention:     noMention,
				}
				if s, ok := byLarkChat[app.ID+"\x00"+ch.ChatID]; ok && !usedDisc[s.Key] {
					cp := s
					grp.Discussion = &cp
					usedDisc[s.Key] = true
				} else if ch.DiscussionKey != "" {
					if s, ok := byKey[ch.DiscussionKey]; ok && !usedDisc[s.Key] {
						cp := s
						grp.Discussion = &cp
						usedDisc[s.Key] = true
					}
				}
				it.LarkGroups = append(it.LarkGroups, grp)
			}
		}
		// 将主聊天置顶为第一位，其余并行会话保持原有最近活跃倒序
		if len(it.Chats) > 0 {
			it.Chats = orderBotChatSummariesPrimaryFirst(it.Chats, r.Name)
			cp := it.Chats[0]
			it.DirectChat = &cp
		}
		items = append(items, it)
	}

	// 统一按与桌面端 larkSessionOwnerBotID 同构的归属规则归拢所有剩余活跃飞书会话（含仅配应用默认 TargetBotID 的动态群及非主人 p2p 单聊）
	for _, s := range summaries {
		if s.Status != store.DiscussionActive || !s.Lark || usedDisc[s.Key] {
			continue
		}
		ownerID := botChatLarkOwnerBotID(cfg, liveBots, s)
		if ownerID == "" {
			continue
		}
		idx, ok := itemIdxByBot[ownerID]
		if !ok {
			continue
		}
		appName := s.LarkBotID
		for _, app := range cfg.Bots {
			if app.ID == s.LarkBotID {
				appName = cmpOr(app.Name, app.Profile)
				break
			}
		}
		chatName := cmpOr(s.Title, s.LarkChatID)
		if s.LarkChatType == "group" {
			chatName = cmpOr(resolveLarkGroupChatName(cfg, d.larkGateway(), s.LarkBotID, s.LarkChatID), chatName)
		}
		cp := s
		items[idx].LarkGroups = append(items[idx].LarkGroups, botChatGroupItem{
			BotID:      s.LarkBotID,
			BotName:    appName,
			ChatID:     s.LarkChatID,
			ChatName:   chatName,
			Discussion: &cp,
		})
		usedDisc[s.Key] = true
	}

	// 兜底保留尚未归属到任何机器人的活跃飞书会话（如未绑角色的旧飞书应用）
	var unassignedLark []store.DiscussionSummary
	for _, s := range summaries {
		if s.Status == store.DiscussionActive && s.Lark && !usedDisc[s.Key] {
			unassignedLark = append(unassignedLark, s)
		}
	}

	return map[string]any{
		"seq":            seq,
		"self":           self,
		"items":          items,
		"unassignedLark": unassignedLark,
	}, nil
}

// botChatLarkOwnerBotID 与桌面端 larkSessionOwnerBotID 同口径：
//  1. 优先按 s.LarkBotID 匹配飞书应用配置：个人分身（UserMode）仅采纳显式群覆写 TargetBotID，
//     普通机器人应用通过 EffectiveForChat 合并按群覆写与应用默认 TargetBotID；
//  2. 若配置侧未指定或指向的机器人已被删除，回退到会话成员列表中首个存活的全局机器人。
func botChatLarkOwnerBotID(cfg lark.Config, liveBots map[string]bool, s store.DiscussionSummary) string {
	if !s.Lark {
		return ""
	}
	if s.LarkBotID != "" {
		for _, app := range cfg.Bots {
			if app.ID != s.LarkBotID {
				continue
			}
			var cand string
			if app.IsUserMode() {
				if ov, ok := app.ChatOverrideOf(s.LarkChatID); ok {
					cand = ov.TargetBotID
				}
			} else if s.LarkChatType == "task" {
				eff := app.EffectiveForTask(true)
				cand = eff.TargetBotID
			} else {
				eff, _ := app.EffectiveForChat(s.LarkChatID)
				cand = eff.TargetBotID
			}
			if cand != "" && liveBots[cand] {
				return cand
			}
			break
		}
	}
	for _, mb := range s.MemberList {
		if mb.BotID != "" && liveBots[mb.BotID] {
			return mb.BotID
		}
	}
	return ""
}

// botChatTasksByBot 汇总应聚合在机器人子树下展示的运行中任务终端，口径与桌面端 botTaskOwnerID 对齐：
// 运行中、非讨论宿主、未手动置顶、归属存活全局机器人且关联了任务；按创建时间倒序排。
func (d *Daemon) botChatTasksByBot(ctx context.Context, bots []store.Bot) map[string][]botChatTaskItem {
	if len(bots) == 0 {
		return nil
	}
	liveBots := make(map[string]bool, len(bots))
	for _, r := range bots {
		liveBots[r.ID] = true
	}
	byWS := d.sessionsByWorkspace()
	var cands []*session
	var termIDs []string
	for _, ss := range byWS {
		for _, s := range ss {
			if !s.Running() || s.BotID == "" || !liveBots[s.BotID] {
				continue
			}
			cands = append(cands, s)
			termIDs = append(termIDs, s.ID)
		}
	}
	if len(cands) == 0 {
		return nil
	}
	workerTitles, _, workerTasks, _ := d.store.WorkerTaskMeta(termIDs)
	if len(workerTasks) == 0 {
		return nil
	}
	discMeta := d.discussionTerminalsContext(ctx)
	coordinating := map[string]bool{}
	if ts, err := d.store.Tasks(store.TaskFilter{Running: true}); err == nil {
		for _, t := range ts {
			if t.Coordinator != "" {
				coordinating[t.Coordinator] = true
			}
		}
	}
	taskIDs := make([]string, 0, len(workerTasks))
	for _, tid := range workerTasks {
		if tid != "" {
			taskIDs = append(taskIDs, tid)
		}
	}
	var schedByTask map[string]string
	if len(taskIDs) > 0 {
		schedByTask, _ = d.store.ScheduleIDsByTasksContext(ctx, taskIDs)
	}
	wsByID := map[string]store.Workspace{}
	if ws, err := d.store.Workspaces(""); err == nil {
		for _, w := range ws {
			wsByID[w.ID] = w
		}
	}
	projName := map[string]string{}
	if ps, err := d.store.Projects(); err == nil {
		for _, p := range ps {
			projName[p.ID] = p.Name
		}
	}

	out := map[string][]botChatTaskItem{}
	for _, s := range cands {
		tid := workerTasks[s.ID]
		if tid == "" || discMeta[s.ID].DiscussionID != "" || !s.Running() {
			continue
		}
		v := s.snapshotView()
		if v.pinned || !s.Running() {
			continue
		}
		a := v.state
		w := wsByID[s.WorkspaceID]
		wtID := w.ProjectID + "::" + s.WorkspaceID
		wsName := w.Name
		if w.ProjectID != "" && w.Kind == "main" && projName[w.ProjectID] != "" {
			wsName = projName[w.ProjectID]
		}
		item := botChatTaskItem{
			TerminalID:    s.ID,
			WorkspaceID:   s.WorkspaceID,
			WorktreeID:    wtID,
			WorkspaceName: wsName,
			Title:         mobileTerminalTitle(v, workerTitles[s.ID]),
			CustomName:    v.name,
			TaskTitle:     workerTitles[s.ID],
			TaskID:        tid,
			ScheduleID:    schedByTask[tid],
			Agent:         v.agent,
			CreatedAt:     s.CreatedAt,
		}
		if v.agent != "" {
			switch a.Status {
			case agent.StatusStarting, agent.StatusWorking:
				item.State = "working"
			case agent.StatusWaiting:
				item.State = "waiting"
			case agent.StatusIdle:
				item.State = "done"
			}
			waitingChildren := coordinating[s.ID] && (d.waitingTasks(s.ID) || a.Status == agent.StatusIdle)
			switch {
			case waitingChildren:
				item.PosseStatus = "tasks"
			case a.Status == agent.StatusIdle && v.unread:
				item.PosseStatus = "unread"
			case a.Status == agent.StatusIdle && a.BackgroundWait:
				item.PosseStatus = "background"
			case a.Status == agent.StatusStarting, a.Status == agent.StatusWorking, a.Status == agent.StatusWaiting, a.Status == agent.StatusIdle:
				item.PosseStatus = string(a.Status)
			}
			item.SessionID = a.SessionID
			item.ToolName = a.ToolName
			item.Prompt = a.Prompt
			if a.SessionID != "" {
				item.TranscriptPath = cmp.Or(a.TranscriptPath, history.TranscriptPath(v.agent, a.SessionID, ""))
			}
		}
		out[s.BotID] = append(out[s.BotID], item)
	}
	for botID, list := range out {
		slices.SortFunc(list, func(x, y botChatTaskItem) int {
			if !x.CreatedAt.Equal(y.CreatedAt) {
				if x.CreatedAt.After(y.CreatedAt) {
					return -1
				}
				return 1
			}
			return cmp.Compare(x.TerminalID, y.TerminalID)
		})
		out[botID] = list
	}
	return out
}

// pickBotChatWorkspace 为机器人 1:1 直聊挑选默认工作区：显式参数（严格校验） → 角色默认工作区 → 首个非草稿工作区 → 任意工作区 → 自动创建草稿工作区。
func (d *Daemon) pickBotChatWorkspace(ctx context.Context, explicitWS string, r store.Bot) (store.Workspace, error) {
	if sel := strings.TrimSpace(explicitWS); sel != "" {
		return d.workspace(sel)
	}
	if def := strings.TrimSpace(r.DefaultWorkspaceID); def != "" {
		if w, err := d.workspace(def); err == nil {
			return w, nil
		}
	}
	ws, err := d.store.Workspaces("")
	if err != nil {
		return store.Workspace{}, err
	}
	chatDir := agent.ChatDir(d.cfg.Home)
	for _, w := range ws {
		if !samePath(w.Path, chatDir) {
			return w, nil
		}
	}
	if len(ws) > 0 {
		return ws[0], nil
	}
	loc, err := d.ensureChatWorkspace(ctx, "", false, "")
	if err != nil {
		return store.Workspace{}, err
	}
	return d.store.Workspace(loc.WorkspaceID)
}

func (d *Daemon) openOrCreateBotChat(ctx context.Context, r store.Bot, explicitWS string) (store.Discussion, store.Member, bool, error) {
	d.botChatMu.Lock()
	defer d.botChatMu.Unlock()
	return d.openOrCreateBotChatLocked(ctx, r, explicitWS)
}

func (d *Daemon) openOrCreateBotChatLocked(ctx context.Context, r store.Bot, explicitWS string) (store.Discussion, store.Member, bool, error) {
	// 若显式传入工作区参数，先严格校验其合法性，避免无效 --workspace 被静默吞掉
	if sel := strings.TrimSpace(explicitWS); sel != "" {
		if _, err := d.workspace(sel); err != nil {
			return store.Discussion{}, store.Member{}, false, err
		}
	}
	// 1. 已有本机 1:1 专属直聊则直接复用最近一条（保持 bot.chat.open 幂等语义）
	if disc, err := d.store.ActiveBotChat(r.ID); err == nil {
		m, merr := d.ensureBotMember(ctx, disc, r)
		if merr != nil {
			return store.Discussion{}, store.Member{}, false, merr
		}
		return disc, m, false, nil
	}
	// 2. 若某飞书应用默认单聊已绑该角色且已有主人的活跃 p2p 会话，将其升格/复用为 1:1 专属直聊
	d.lark.cfgMu.Lock()
	cfg, _ := lark.LoadConfig(d.cfg.Home)
	d.lark.cfgMu.Unlock()
	if bindings, err := d.store.ListLarkBindings(""); err == nil {
		for _, app := range cfg.Bots {
			if app.TargetBotID != r.ID || app.IsUserMode() {
				continue
			}
			for _, b := range bindings {
				if b.BotID != app.ID || b.ChatType != "p2p" || !b.Active || !b.IsOwner {
					continue
				}
				disc, derr := d.store.Discussion(b.DiscussionKey)
				if derr != nil || disc.Status != store.DiscussionActive {
					continue
				}
				_ = d.store.SetDiscussionBot(disc.Key, r.ID)
				disc.BotID = r.ID
				m, merr := d.ensureBotMember(ctx, disc, r)
				if merr != nil {
					return store.Discussion{}, store.Member{}, false, merr
				}
				return disc, m, false, nil
			}
		}
	}
	// 3. 没有活跃直聊时新建一条
	disc, m, err := d.createBotChatLocked(ctx, r, explicitWS, "", "", strings.TrimSpace(explicitWS) != "")
	if err != nil {
		return store.Discussion{}, store.Member{}, false, err
	}
	return disc, m, true, nil
}

// orderBotChatSummariesPrimaryFirst 将机器人最早创建的活跃 1:1 会话（「主聊天」）置顶为第一位，
// 其余并行会话保持原有最近活跃倒序。若存在 bot_id 非空的直聊则优先在其中选主聊天，与 EarliestBotChatKey 对齐；
// 同毫秒创建时间优先选默认标题会话，再按 key 稳定决胜。
func orderBotChatSummariesPrimaryFirst(chats []store.DiscussionSummary, botName string) []store.DiscussionSummary {
	if len(chats) <= 1 {
		return chats
	}
	botName = strings.TrimSpace(botName)
	hasBotID := false
	for _, c := range chats {
		if c.BotID != "" {
			hasBotID = true
			break
		}
	}
	isDefault := func(c store.DiscussionSummary) bool {
		t := strings.TrimSpace(c.Title)
		return t == "" || (botName != "" && t == botName)
	}
	before := func(a, b store.DiscussionSummary) bool {
		if hasBotID && (a.BotID != "") != (b.BotID != "") {
			return a.BotID != ""
		}
		if !a.CreatedAt.IsZero() && !b.CreatedAt.IsZero() && !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		if a.CreatedAt.IsZero() != b.CreatedAt.IsZero() {
			return !a.CreatedAt.IsZero()
		}
		if da, db := isDefault(a), isDefault(b); da != db {
			return da
		}
		return a.Key < b.Key
	}
	earliestIdx := 0
	for i := 1; i < len(chats); i++ {
		if before(chats[i], chats[earliestIdx]) {
			earliestIdx = i
		}
	}
	if earliestIdx == 0 {
		return chats
	}
	out := make([]store.DiscussionSummary, 0, len(chats))
	out = append(out, chats[earliestIdx])
	out = append(out, chats[:earliestIdx]...)
	out = append(out, chats[earliestIdx+1:]...)
	return out
}

// createBotChatLocked 为指定机器人创建一条全新的并行 1:1 会话，支持独立指定工作项目、标题与父会话。
func (d *Daemon) createBotChatLocked(ctx context.Context, r store.Bot, explicitWS, title, parentKey string, wsPinned bool) (store.Discussion, store.Member, error) {
	return d.createBotChatAtLocked(ctx, r, explicitWS, title, parentKey, wsPinned, time.Time{})
}

func (d *Daemon) createBotChatAtLocked(ctx context.Context, r store.Bot, explicitWS, title, parentKey string, wsPinned bool, createdAt time.Time) (store.Discussion, store.Member, error) {
	explicitWS = strings.TrimSpace(explicitWS)
	parentKey = strings.TrimSpace(parentKey)
	if parentKey != "" {
		parent, perr := d.store.Discussion(parentKey)
		if errors.Is(perr, store.ErrNotFound) {
			return store.Discussion{}, store.Member{}, rpc.Errorf(rpc.CodeNotFound, "parent discussion %q not found", parentKey)
		}
		if perr != nil {
			return store.Discussion{}, store.Member{}, perr
		}
		if parent.BotID != r.ID {
			return store.Discussion{}, store.Member{}, rpc.Errorf(rpc.CodeBadRequest, "parent discussion %q does not belong to bot %q", parentKey, r.Name)
		}
		if parent.Status != store.DiscussionActive {
			return store.Discussion{}, store.Member{}, discError(store.ErrArchived)
		}
	}
	// 新建前先校验工作区与 Agent 可用性，杜绝半截空成员讨论
	perm := normalizeMemberPermission(r.Permission)
	agentName := agent.NormalizeName(r.Agent)
	if agentName == "" {
		picked, perr := d.pickDefaultMemberAgentFor(perm)
		if perr != nil {
			return store.Discussion{}, store.Member{}, perr
		}
		agentName = picked
	} else {
		if cerr := d.checkMemberAgent(agentName); cerr != nil {
			return store.Discussion{}, store.Member{}, cerr
		}
		if perm == store.BotPermReadOnly && !agent.SupportsHardReadOnly(agentName) {
			return store.Discussion{}, store.Member{}, rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", agentName)
		}
	}
	w, err := d.pickBotChatWorkspace(ctx, explicitWS, r)
	if err != nil {
		return store.Discussion{}, store.Member{}, err
	}
	proj, _ := d.store.FindProject(w.ProjectID)
	id, err := d.identity()
	if err != nil {
		return store.Discussion{}, store.Member{}, err
	}
	chatTitle := strings.TrimSpace(title)
	if chatTitle == "" {
		chatTitle = r.Name
	}
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	local := userprofile.NewDiscussionID()
	disc := store.Discussion{
		Key:             userprofile.RoomKey(id.ID, local),
		LocalID:         local,
		Title:           chatTitle,
		Description:     r.Description,
		ProjectID:       proj.ID,
		ProjectName:     proj.Name,
		ProjectPath:     proj.Path,
		WorkspaceID:     w.ID,
		Host:            id.ID,
		CreatedAt:       createdAt,
		BotID:           r.ID,
		WorkspacePinned: wsPinned,
		ParentKey:       parentKey,
	}
	key, err := d.store.CreateDiscussion(disc, "")
	if err != nil {
		return store.Discussion{}, store.Member{}, err
	}
	disc.Key = key
	m := store.Member{
		ID:             store.NewID("mb_"),
		Discussion:     key,
		Name:           r.Name,
		Agent:          agentName,
		Model:          r.Model,
		Effort:         r.Effort,
		WorkspaceID:    w.ID,
		WorkspaceLabel: d.workspaceLabel(w),
		BotID:          r.ID,
		Permission:     perm,
		Sandbox:        r.Sandbox,
		Owner:          id.ID,
		CreatedAt:      time.Now(),
	}
	mid, _, err := d.store.AddMemberOnce(m, "")
	if err != nil {
		return store.Discussion{}, store.Member{}, err
	}
	savedM, err := d.store.Member(mid)
	if err != nil {
		return store.Discussion{}, store.Member{}, err
	}
	savedD, err := d.store.Discussion(key)
	if err != nil {
		savedD = disc
	}
	d.taskNotify()
	return savedD, savedM, nil
}

func (d *Daemon) resolveBotForChatMutation(ctx context.Context, caller, id, bot string) (store.Bot, error) {
	if err := d.rejectReadOnlyBotMutation(ctx, caller); err != nil {
		return store.Bot{}, err
	}
	sel := cmpOr(strings.TrimSpace(id), strings.TrimSpace(bot))
	if sel == "" {
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "bot is required")
	}
	r, err := d.store.FindBotContext(ctx, sel)
	if errors.Is(err, store.ErrNotFound) {
		return store.Bot{}, rpc.Errorf(rpc.CodeNotFound, "bot %q not found", sel)
	}
	if err != nil {
		return store.Bot{}, rpc.Errorf(rpc.CodeInternal, "find bot: %v", err)
	}
	return r, nil
}

func botChatResult(disc store.Discussion, m store.Member, created bool, op string, err error) (any, error) {
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) {
			return nil, err
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "%s: %v", op, err)
	}
	return map[string]any{
		"discussion": disc,
		"member":     m,
		"created":    created,
	}, nil
}

// botChatCreate 为指定机器人新建一条并行 1:1 会话，可独立指定工作项目/工作区与父会话。
func (d *Daemon) botChatCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID          string `json:"id"`
		Bot         string `json:"bot"`
		WorkspaceID string `json:"workspaceId,omitempty"`
		Title       string `json:"title,omitempty"`
		ParentKey   string `json:"parentKey,omitempty"`
		Caller      string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	r, err := d.resolveBotForChatMutation(ctx, p.Caller, p.ID, p.Bot)
	if err != nil {
		return nil, err
	}
	explicitWS := strings.TrimSpace(p.WorkspaceID)
	d.botChatMu.Lock()
	disc, m, err := d.createBotChatLocked(ctx, r, explicitWS, p.Title, p.ParentKey, explicitWS != "")
	d.botChatMu.Unlock()
	return botChatResult(disc, m, true, "create bot chat", err)
}

// botActiveWorkerConfig 描述成员当前仍在运行中的旧 worker 实际生效的运行参数，
// 供界面在 pending=true 时诚实展示「本轮生效中」与「下轮待生效」的差异，绝不显示假成功。
type botActiveWorkerConfig struct {
	Worker         string `json:"worker,omitempty"`
	Agent          string `json:"agent,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	Permission     string `json:"permission,omitempty"`
	Sandbox        string `json:"sandbox,omitempty"`
	WorkspaceID    string `json:"workspaceId,omitempty"`
	WorkspaceLabel string `json:"workspaceLabel,omitempty"`
	ConfigVersion  int64  `json:"configVersion,omitempty"`
}

func (d *Daemon) activeWorkerConfigForMember(prevMember, curMember store.Member) *botActiveWorkerConfig {
	worker := cmpOr(curMember.Worker, prevMember.Worker)
	taskID := cmpOr(curMember.TaskID, prevMember.TaskID)
	var activeExec *store.Execution
	if xs, err := d.store.MemberQueue(curMember.ID); err == nil {
		for i := range xs {
			if store.ExecActive(xs[i].State) && (taskID == "" || xs[i].TaskID == taskID) {
				activeExec = &xs[i]
				break
			}
		}
	}
	if worker == "" && activeExec == nil {
		return nil
	}
	// 兜底使用修改前的成员快照 prevMember，绝不把刚写入的新配置误报为旧运行中 worker 的生效配置。
	cfg := &botActiveWorkerConfig{
		Worker:         worker,
		Agent:          prevMember.Agent,
		Model:          prevMember.Model,
		Effort:         prevMember.Effort,
		Permission:     prevMember.Permission,
		Sandbox:        prevMember.Sandbox,
		WorkspaceID:    prevMember.WorkspaceID,
		WorkspaceLabel: prevMember.WorkspaceLabel,
		ConfigVersion:  prevMember.WorkerConfig,
	}
	if taskID != "" {
		if t, err := d.store.Task(taskID); err == nil {
			if t.Permission != "" {
				cfg.Permission = t.Permission
			}
			if t.Sandbox != "" {
				cfg.Sandbox = t.Sandbox
			}
		}
	}
	if activeExec != nil {
		cfg.Worker = cmpOr(activeExec.Worker, cfg.Worker)
		cfg.Agent = cmpOr(activeExec.Agent, cfg.Agent)
		cfg.Model = activeExec.Model
		cfg.Effort = activeExec.Effort
		cfg.WorkspaceID = cmpOr(activeExec.WorkspaceID, cfg.WorkspaceID)
		cfg.WorkspaceLabel = cmpOr(activeExec.WorkspaceLabel, cfg.WorkspaceLabel)
		cfg.ConfigVersion = activeExec.ConfigVersion
	}
	return cfg
}

// botChatWorkspace 为指定机器人并行会话切换工作项目/工作区（支持跨项目），同时更新会话与成员配置。
func (d *Daemon) botChatWorkspace(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Discussion  string `json:"discussion"`
		WorkspaceID string `json:"workspaceId"`
		Workspace   string `json:"workspace"`
		Caller      string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	wsSel := cmpOr(strings.TrimSpace(p.WorkspaceID), strings.TrimSpace(p.Workspace))
	if wsSel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "workspace is required")
	}
	return d.applyBotChatConfig(ctx, p.Caller, p.Discussion, &wsSel, nil, nil, nil, nil)
}

// botChatConfig 修改单条机器人直聊会话的运行环境配置（工作区、权限、沙箱边界、模型、思考深度），
// 仅作用于当前会话及其成员，绝不修改全局机器人默认配置或其他并行会话。
func (d *Daemon) botChatConfig(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Discussion  string  `json:"discussion"`
		WorkspaceID *string `json:"workspaceId,omitempty"`
		Workspace   *string `json:"workspace,omitempty"`
		Permission  *string `json:"permission,omitempty"`
		Sandbox     *string `json:"sandbox,omitempty"`
		Model       *string `json:"model,omitempty"`
		Effort      *string `json:"effort,omitempty"`
		Caller      string  `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	wsPtr := p.WorkspaceID
	if wsPtr == nil {
		wsPtr = p.Workspace
	}
	if wsPtr == nil && p.Permission == nil && p.Sandbox == nil && p.Model == nil && p.Effort == nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "at least one config field is required")
	}
	return d.applyBotChatConfig(ctx, p.Caller, p.Discussion, wsPtr, p.Permission, p.Sandbox, p.Model, p.Effort)
}

func (d *Daemon) applyBotChatConfig(ctx context.Context, caller, discKey string, wsSel, permPtr, sandboxPtr, modelPtr, effortPtr *string) (any, error) {
	// 拒绝所有 worker/任务/定时/飞书终端及只读会话调用，防止 ask 等受限 worker 自行提权到 skip 或篡改运行目录。
	info, err := d.resolveBotCaller(ctx, caller)
	if err != nil {
		return nil, err
	}
	if info.IsReadOnly {
		return nil, rpc.Errorf(rpc.CodeConflict, "read-only session cannot modify bot chat config")
	}
	if info.IsWorker || info.IsLark || info.IsSchedule {
		return nil, rpc.Errorf(rpc.CodeConflict, "worker terminal %s cannot modify bot chat config", info.TerminalID)
	}
	discKey = strings.TrimSpace(discKey)
	if discKey == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion is required")
	}
	disc, err := d.store.FindDiscussion(discKey)
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "discussion %q not found", discKey)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find discussion: %v", err)
	}
	if disc.BotID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion %q is not a bot chat", disc.Key)
	}
	if disc.Status != store.DiscussionActive {
		return nil, discError(store.ErrArchived)
	}

	var targetWS store.Workspace
	var targetProj store.Project
	changeWS := false
	if wsSel != nil {
		sel := strings.TrimSpace(*wsSel)
		if sel == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "workspace is required")
		}
		w, werr := d.workspace(sel)
		if werr != nil {
			return nil, werr
		}
		targetWS = w
		targetProj, _ = d.store.FindProject(w.ProjectID)
		changeWS = true
	}

	if permPtr != nil {
		rawPerm := strings.TrimSpace(*permPtr)
		if rawPerm != "" && rawPerm != store.BotPermAsk && rawPerm != store.BotPermSkip && rawPerm != store.BotPermReadOnly {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid permission %q", rawPerm)
		}
	}
	if sandboxPtr != nil {
		rawSandbox := strings.ToLower(strings.TrimSpace(*sandboxPtr))
		if rawSandbox != "" && rawSandbox != agent.SandboxReadOnly && rawSandbox != agent.SandboxWorkspace && rawSandbox != agent.SandboxHost {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid sandbox %q", *sandboxPtr)
		}
	}

	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()

	ms, merr := d.store.Members(disc.Key)
	if merr != nil {
		return nil, discError(merr)
	}
	var targetMember store.Member
	foundMember := false
	for _, m := range ms {
		if m.RemovedAt == nil && m.BotID == disc.BotID {
			targetMember = m
			foundMember = true
			break
		}
	}
	if !foundMember {
		return nil, rpc.Errorf(rpc.CodeNotFound, "bot member not found in discussion %q", disc.Key)
	}

	next := targetMember
	if changeWS {
		next.WorkspaceID = targetWS.ID
		next.WorkspaceLabel = d.workspaceLabel(targetWS)
	}
	effectivePrevPerm := targetMember.Permission
	effectivePrevSandbox := targetMember.Sandbox
	if (effectivePrevPerm == "" || effectivePrevSandbox == "") && disc.BotID != "" {
		if b, berr := d.store.Bot(disc.BotID); berr == nil {
			if effectivePrevPerm == "" {
				effectivePrevPerm = b.Permission
			}
			if effectivePrevSandbox == "" {
				effectivePrevSandbox = b.Sandbox
			}
		}
	}
	if permPtr != nil {
		next.Permission = normalizeMemberPermission(*permPtr)
		if next.Permission == store.BotPermSkip && effectivePrevPerm != store.BotPermSkip {
			if err := d.deskRejectTerminalPeer(ctx, "bot.chat.config (permission=skip)"); err != nil {
				return nil, err
			}
		}
	}
	if sandboxPtr != nil {
		next.Sandbox = strings.ToLower(strings.TrimSpace(*sandboxPtr))
	} else if permPtr != nil && next.Permission == store.BotPermReadOnly && next.Sandbox != "" && next.Sandbox != agent.SandboxReadOnly {
		next.Sandbox = agent.SandboxReadOnly
	}
	effNextPerm := cmpOr(next.Permission, effectivePrevPerm)
	if err := agent.ValidatePermissionSandbox(effNextPerm, next.Sandbox); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	oldEff := agent.EffectivePolicy(effectivePrevPerm, effectivePrevSandbox, "", "", "")
	newEff := agent.EffectivePolicy(effNextPerm, next.Sandbox, "", "", "")
	if agent.SandboxRank(newEff.Sandbox) > agent.SandboxRank(oldEff.Sandbox) {
		if err := d.deskRejectTerminalPeer(ctx, "bot.chat.config (widen sandbox)"); err != nil {
			return nil, err
		}
	}
	if next.Permission == store.BotPermReadOnly && !agent.SupportsHardReadOnly(targetMember.Agent) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", targetMember.Agent)
	}
	if modelPtr != nil {
		next.Model = strings.TrimSpace(*modelPtr)
	}
	if effortPtr != nil {
		next.Effort = strings.TrimSpace(*effortPtr)
	}

	if changeWS {
		if err := d.store.UpdateDiscussionWorkspace(disc.Key, targetProj.ID, targetProj.Name, targetProj.Path, targetWS.ID, true); err != nil {
			return nil, discError(err)
		}
	}
	updatedMember, pending, cerr := d.commitMemberConfig(targetMember, next)
	if cerr != nil {
		if changeWS {
			// 成员配置提交失败时回滚讨论工作区，绝不留下部分成功状态。
			_ = d.store.UpdateDiscussionWorkspace(disc.Key, disc.ProjectID, disc.ProjectName, disc.ProjectPath, disc.WorkspaceID, disc.WorkspacePinned)
		}
		return nil, discError(cerr)
	}
	d.refreshLarkBindingsForMember(updatedMember)

	savedD, err := d.store.Discussion(disc.Key)
	if err != nil {
		return nil, discError(err)
	}
	d.taskNotify()
	res := map[string]any{
		"discussion": savedD,
		"member":     updatedMember,
		"pending":    pending,
	}
	if pending {
		if aw := d.activeWorkerConfigForMember(targetMember, updatedMember); aw != nil {
			res["activeWorker"] = aw
		}
	}
	return res, nil
}

// botChatOpen 幂等打开（或新建）指定机器人的 1:1 专属直聊。
func (d *Daemon) botChatOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID          string `json:"id"`
		Bot         string `json:"bot"`
		WorkspaceID string `json:"workspaceId,omitempty"`
		Caller      string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	r, err := d.resolveBotForChatMutation(ctx, p.Caller, p.ID, p.Bot)
	if err != nil {
		return nil, err
	}
	disc, m, created, err := d.openOrCreateBotChat(ctx, r, p.WorkspaceID)
	return botChatResult(disc, m, created, "open bot chat", err)
}

// archiveBotChatLocked 原子归档并清理指定 1:1 机器人直聊（含多条飞书绑定、在途执行卡/问答卡与 worker 终端）。
func (d *Daemon) archiveBotChatLocked(ctx context.Context, discKey, reason string) error {
	_, finish, werr := d.beginWorkspaceOperation(ctx)
	if werr != nil {
		return werr
	}
	stoppedExecs, workers, cleanupAttIDs, aerr := d.store.ArchiveAndDrainDiscussion(discKey, reason, time.Now())
	finish()
	if aerr != nil {
		return aerr
	}
	d.dropNativeBotSyncForDiscussion(discKey)
	d.removeDiscAttachmentDirsByKey(discKey, cleanupAttIDs)
	for _, x := range stoppedExecs {
		d.freezeExecModel(x.ID, x.Agent, x.Worker)
		d.finalizeTraceAsync(x.ID, x.Worker)
	}
	for _, wid := range workers {
		d.perms.CancelTerminal(wid)
	}
	for _, x := range stoppedExecs {
		d.larkOnExecFinishedSync(discKey, x.ID, store.ExecStopped, reason)
	}
	if gw := d.larkGateway(); gw != nil {
		gw.CloseQuestionCardsForDiscussion(discKey)
	}
	_ = d.store.DeactivateLarkBindingsByDiscussion(discKey)
	for _, wid := range workers {
		d.destroyTerminal(wid, 2*time.Second)
	}
	d.cancelOriginTasksForDiscussion(discKey, "", reason)
	d.taskNotify()
	return nil
}

// botChatReset 实现桌面与移动端一键 /new：归档当前 1:1 机器人会话或飞书会话（连带清理在途轮次、飞书卡片与 worker），
// 仅对 1:1 机器人直聊自动重建干净的新会话，保留机器人的 SOUL.md 与 MEMORY.md。
func (d *Daemon) botChatReset(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID         string `json:"id"`
		Bot        string `json:"bot"`
		Discussion string `json:"discussion"`
		Caller     string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyBotMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	discKey := strings.TrimSpace(p.Discussion)
	sel := cmpOr(strings.TrimSpace(p.ID), strings.TrimSpace(p.Bot))
	if discKey == "" && sel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "bot or discussion is required")
	}

	d.botChatMu.Lock()
	defer d.botChatMu.Unlock()

	var (
		bot      store.Bot
		disc     store.Discussion
		bindings []store.LarkBinding
		err      error
	)
	if discKey != "" {
		disc, err = d.store.FindDiscussion(discKey)
		if errors.Is(err, store.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "discussion %q not found", discKey)
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "find discussion: %v", err)
		}
		discKey = disc.Key
		bindings, _ = d.store.LarkBindingsByDiscussion(discKey)
		if sel == "" {
			sel = disc.BotID
		}
	}
	if sel != "" {
		bot, err = d.store.FindBotContext(ctx, sel)
		if errors.Is(err, store.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "bot %q not found", sel)
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "find bot: %v", err)
		}
	}
	// 归属校验：禁止用 bot.chat.reset 误归档任意普通讨论，也禁止传入与会话 BotID 不匹配的 bot
	if discKey != "" {
		if disc.BotID != "" && bot.ID != "" && disc.BotID != bot.ID {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion %q does not belong to bot %q", disc.Key, bot.Name)
		}
		if disc.BotID == "" && len(bindings) == 0 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion %q is not a bot or Feishu chat", disc.Key)
		}
	}
	reopenBotChat := false
	if discKey == "" && bot.ID != "" {
		reopenBotChat = true
		if existing, eerr := d.store.ActiveBotChat(bot.ID); eerr == nil {
			disc = existing
			discKey = existing.Key
		}
	} else if discKey != "" && disc.BotID != "" {
		reopenBotChat = true
	}

	archivedKey := ""
	wasPrimary := false
	if discKey != "" {
		if disc.BotID != "" {
			if earliest, eerr := d.store.EarliestBotChatKey(disc.BotID); eerr == nil && earliest == disc.Key {
				wasPrimary = true
			}
			// 1:1 机器人专属直聊统一走整群原子归档并一次性停用其全部飞书绑定，避免多绑定触发 shared 死锁
			if aerr := d.archiveBotChatLocked(ctx, discKey, "reset by /new"); aerr != nil {
				var re *rpc.Error
				if errors.As(aerr, &re) {
					return nil, aerr
				}
				return nil, rpc.Errorf(rpc.CodeInternal, "reset chat: %v", aerr)
			}
			archivedKey = discKey
		} else if len(bindings) > 0 {
			for _, b := range bindings {
				if _, rerr := (larkHost{d: d}).ResetBinding(b.BotID, b.ChatID); rerr != nil {
					return nil, rpc.Errorf(rpc.CodeInternal, "reset lark binding: %v", rerr)
				}
			}
			archivedKey = discKey
		}
	}

	// 仅 1:1 机器人直聊在 /new 后自动新建一条干净的新会话（保留原会话手动固定的工作项目或跟随机器人默认工作区）；
	// 飞书同事群重置后不跳入私聊。
	if reopenBotChat && bot.ID != "" {
		explicitWS := ""
		wsPinned := false
		if disc.WorkspacePinned && strings.TrimSpace(disc.WorkspaceID) != "" {
			explicitWS = disc.WorkspaceID
			wsPinned = true
		} else if strings.TrimSpace(bot.DefaultWorkspaceID) == "" {
			explicitWS = disc.WorkspaceID
		}
		// 重置主聊天时令新主聊天的创建时间严格早于原主聊天及其余并行会话，
		// 即使后续从历史恢复刚归档的旧主聊天，双端与服务端仍稳定认定新主聊天为第一位。
		var nextCreatedAt time.Time
		if wasPrimary && !disc.CreatedAt.IsZero() {
			nextCreatedAt = disc.CreatedAt.Add(-time.Millisecond)
			if others, oerr := d.store.ActiveBotChats(bot.ID); oerr == nil {
				for _, other := range others {
					if !other.CreatedAt.IsZero() && !other.CreatedAt.After(nextCreatedAt) {
						nextCreatedAt = other.CreatedAt.Add(-time.Millisecond)
					}
				}
			}
		}
		nextDisc, nextMember, oerr := d.createBotChatAtLocked(ctx, bot, explicitWS, "", disc.ParentKey, wsPinned, nextCreatedAt)
		if oerr != nil {
			var re *rpc.Error
			if errors.As(oerr, &re) {
				return nil, oerr
			}
			return nil, rpc.Errorf(rpc.CodeInternal, "reopen bot chat: %v", oerr)
		}
		return map[string]any{
			"archived":   archivedKey,
			"discussion": nextDisc,
			"member":     nextMember,
		}, nil
	}
	return map[string]any{
		"archived": archivedKey,
	}, nil
}
