package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/collaboration"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

// roleChatGroupItem 描述挂在某个机器人名下的飞书同事群分身及其当前活跃会话摘要。
type roleChatGroupItem struct {
	BotID         string                   `json:"botId"`
	BotName       string                   `json:"botName"`
	ChatID        string                   `json:"chatId"`
	ChatName      string                   `json:"chatName"`
	WorkspaceID   string                   `json:"workspaceId,omitempty"`
	TriggerPolicy string                   `json:"triggerPolicy,omitempty"`
	NoMention     bool                     `json:"noMention,omitempty"`
	Discussion    *store.DiscussionSummary `json:"discussion,omitempty"`
}

// roleChatItem 汇总单个机器人的多条并行 1:1 直聊、飞书单聊绑定与名下飞书同事群分身。
type roleChatItem struct {
	Bot           store.Bot                 `json:"bot"`
	DirectChat    *store.DiscussionSummary  `json:"directChat,omitempty"`
	Chats         []store.DiscussionSummary `json:"chats,omitempty"`
	LarkDMAppID   string                    `json:"larkDmAppId,omitempty"`
	LarkDMAppName string                    `json:"larkDmAppName,omitempty"`
	LarkGroups    []roleChatGroupItem       `json:"larkGroups,omitempty"`
}

// roleChatList 返回全量机器人的 1:1 直聊与飞书会话视图（供桌面侧栏与移动端共用）。
func (d *Daemon) roleChatList(ctx context.Context, _ json.RawMessage) (any, error) {
	roles, err := d.store.BotsContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	summaries, err := d.store.DiscussionSummariesContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list discussions: %v", err)
	}
	seq, _ := d.store.DiscussionSeqContext(ctx)
	self := d.store.Self()

	// 建立索引：按 discussion key、按 bot_id（多条并行会话，已按最近变更倒序）、按 (larkBotID, larkChatID)
	byKey := make(map[string]store.DiscussionSummary, len(summaries))
	chatsByRole := make(map[string][]store.DiscussionSummary)
	byLarkChat := make(map[string]store.DiscussionSummary)
	for _, s := range summaries {
		if s.Status != store.DiscussionActive || s.Mirror {
			continue
		}
		byKey[s.Key] = s
		if s.BotID != "" {
			chatsByRole[s.BotID] = append(chatsByRole[s.BotID], s)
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

	usedDisc := map[string]bool{}
	items := make([]roleChatItem, 0, len(roles))
	for _, r := range roles {
		it := roleChatItem{Bot: r}
		if list := chatsByRole[r.ID]; len(list) > 0 {
			it.Chats = append([]store.DiscussionSummary(nil), list...)
			cp := list[0]
			it.DirectChat = &cp
			for _, dm := range list {
				usedDisc[dm.Key] = true
			}
		}
		for _, app := range cfg.Bots {
			if app.TargetBotID == r.ID {
				if it.LarkDMAppID == "" {
					it.LarkDMAppID = app.ID
					it.LarkDMAppName = cmpOr(app.Name, app.Profile)
				}
				// 兜底：若主人的飞书单聊 p2p 绑定早于 bot_id 产生，补关联为该机器人的并行会话之一
				for _, s := range summaries {
					if s.Status == store.DiscussionActive && !s.Mirror && s.Lark && s.LarkBotID == app.ID && s.LarkChatType == "p2p" && ownerP2PByDisc[s.Key] && !usedDisc[s.Key] {
						cp := s
						it.Chats = append(it.Chats, cp)
						if it.DirectChat == nil {
							it.DirectChat = &cp
						}
						usedDisc[s.Key] = true
					}
				}
			}
			for _, ch := range app.Chats {
				effBotID := ch.TargetBotID
				if effBotID == "" {
					effBotID = app.TargetBotID
				}
				if effBotID != r.ID {
					continue
				}
				eff, noMention := app.EffectiveForChat(ch.ChatID)
				grp := roleChatGroupItem{
					BotID:         app.ID,
					BotName:       cmpOr(app.Name, app.Profile),
					ChatID:        ch.ChatID,
					ChatName:      cmpOr(ch.Name, ch.ChatID),
					WorkspaceID:   eff.WorkspaceID,
					TriggerPolicy: eff.TriggerPolicy,
					NoMention:     noMention,
				}
				if s, ok := byLarkChat[app.ID+"\x00"+ch.ChatID]; ok {
					cp := s
					grp.Discussion = &cp
					usedDisc[s.Key] = true
				} else if ch.DiscussionKey != "" {
					if s, ok := byKey[ch.DiscussionKey]; ok {
						cp := s
						grp.Discussion = &cp
						usedDisc[s.Key] = true
					}
				}
				it.LarkGroups = append(it.LarkGroups, grp)
			}
		}
		// 补充：若该机器人已通过飞书同事群收到消息（未在 Chats 显式列出的动态群绑定），也归到名下不丢失
		for _, s := range summaries {
			if s.Status != store.DiscussionActive || s.Mirror || !s.Lark || s.LarkChatType != "group" || usedDisc[s.Key] {
				continue
			}
			belongs := false
			for _, mb := range s.MemberList {
				if mb.BotID == r.ID {
					belongs = true
					break
				}
			}
			if !belongs {
				continue
			}
			appName := s.LarkBotID
			for _, app := range cfg.Bots {
				if app.ID == s.LarkBotID {
					appName = cmpOr(app.Name, app.Profile)
					break
				}
			}
			cp := s
			it.LarkGroups = append(it.LarkGroups, roleChatGroupItem{
				BotID:      s.LarkBotID,
				BotName:    appName,
				ChatID:     s.LarkChatID,
				ChatName:   cmpOr(s.Title, s.LarkChatID),
				Discussion: &cp,
			})
			usedDisc[s.Key] = true
		}
		items = append(items, it)
	}

	// 兜底保留尚未归属到任何机器人的活跃飞书会话（如未绑角色的旧飞书应用）
	var unassignedLark []store.DiscussionSummary
	for _, s := range summaries {
		if s.Status == store.DiscussionActive && !s.Mirror && s.Lark && !usedDisc[s.Key] {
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
		m, merr := d.ensureRoleMember(ctx, disc, r)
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
			if app.TargetBotID != r.ID {
				continue
			}
			for _, b := range bindings {
				if b.BotID != app.ID || b.ChatType != "p2p" || !b.Active || !b.IsOwner {
					continue
				}
				disc, derr := d.store.Discussion(b.DiscussionKey)
				if derr != nil || disc.Status != store.DiscussionActive || disc.Mirror {
					continue
				}
				_ = d.store.SetDiscussionBot(disc.Key, r.ID)
				disc.BotID = r.ID
				m, merr := d.ensureRoleMember(ctx, disc, r)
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

// createBotChatLocked 为指定机器人创建一条全新的并行 1:1 会话，支持独立指定工作项目、标题与父会话。
func (d *Daemon) createBotChatLocked(ctx context.Context, r store.Bot, explicitWS, title, parentKey string, wsPinned bool) (store.Discussion, store.Member, error) {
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
		if parent.Mirror || parent.BotID != r.ID {
			return store.Discussion{}, store.Member{}, rpc.Errorf(rpc.CodeBadRequest, "parent discussion %q does not belong to role %q", parentKey, r.Name)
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
	local := collaboration.NewDiscussionID()
	disc := store.Discussion{
		Key:             collaboration.RoomKey(id.ID, local),
		LocalID:         local,
		Title:           chatTitle,
		Description:     r.Description,
		ProjectID:       proj.ID,
		ProjectName:     proj.Name,
		ProjectPath:     proj.Path,
		WorkspaceID:     w.ID,
		Host:            id.ID,
		CreatedAt:       time.Now(),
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
		Role:           r.Description,
		Agent:          agentName,
		Model:          r.Model,
		Effort:         r.Effort,
		WorkspaceID:    w.ID,
		WorkspaceLabel: d.workspaceLabel(w),
		BotID:          r.ID,
		Permission:     perm,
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

// roleChatCreate 为指定机器人新建一条并行 1:1 会话，可独立指定工作项目/工作区与父会话。
func (d *Daemon) roleChatCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID          string `json:"id"`
		Bot         string `json:"bot"`
		Role        string `json:"role"`
		WorkspaceID string `json:"workspaceId,omitempty"`
		Title       string `json:"title,omitempty"`
		ParentKey   string `json:"parentKey,omitempty"`
		Caller      string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	sel := cmpOr(strings.TrimSpace(p.ID), cmpOr(strings.TrimSpace(p.Bot), strings.TrimSpace(p.Role)))
	if sel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	r, err := d.store.FindBotContext(ctx, sel)
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find role: %v", err)
	}
	explicitWS := strings.TrimSpace(p.WorkspaceID)
	d.botChatMu.Lock()
	disc, m, err := d.createBotChatLocked(ctx, r, explicitWS, p.Title, p.ParentKey, explicitWS != "")
	d.botChatMu.Unlock()
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) {
			return nil, err
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "create bot chat: %v", err)
	}
	return map[string]any{
		"discussion": disc,
		"member":     m,
		"created":    true,
	}, nil
}

// roleChatWorkspace 为指定机器人并行会话切换工作项目/工作区（支持跨项目），同时更新会话与成员配置。
func (d *Daemon) roleChatWorkspace(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Discussion  string `json:"discussion"`
		WorkspaceID string `json:"workspaceId"`
		Workspace   string `json:"workspace"`
		Caller      string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	discKey := strings.TrimSpace(p.Discussion)
	wsSel := cmpOr(strings.TrimSpace(p.WorkspaceID), strings.TrimSpace(p.Workspace))
	if discKey == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion is required")
	}
	if wsSel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "workspace is required")
	}
	disc, err := d.store.FindDiscussion(discKey)
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "discussion %q not found", discKey)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find discussion: %v", err)
	}
	if disc.Mirror || disc.BotID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion %q is not a bot chat", disc.Key)
	}
	if disc.Status != store.DiscussionActive {
		return nil, discError(store.ErrArchived)
	}
	w, err := d.workspace(wsSel)
	if err != nil {
		return nil, err
	}
	proj, _ := d.store.FindProject(w.ProjectID)
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	if err := d.store.UpdateDiscussionWorkspace(disc.Key, proj.ID, proj.Name, proj.Path, w.ID, true); err != nil {
		return nil, discError(err)
	}
	var updatedMember store.Member
	pending := false
	if ms, merr := d.store.Members(disc.Key); merr == nil {
		for _, m := range ms {
			if m.RemovedAt != nil || m.BotID != disc.BotID {
				continue
			}
			next := m
			next.WorkspaceID = w.ID
			next.WorkspaceLabel = d.workspaceLabel(w)
			if out, wait, cerr := d.commitMemberConfig(m, next); cerr == nil {
				updatedMember = out
				pending = wait
				d.refreshLarkBindingsForMember(out)
			}
			break
		}
	}
	savedD, err := d.store.Discussion(disc.Key)
	if err != nil {
		return nil, discError(err)
	}
	d.taskNotify()
	return map[string]any{
		"discussion": savedD,
		"member":     updatedMember,
		"pending":    pending,
	}, nil
}

// roleChatOpen 幂等打开（或新建）指定机器人的 1:1 专属直聊。
func (d *Daemon) roleChatOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID          string `json:"id"`
		Bot         string `json:"bot"`
		Role        string `json:"role"`
		WorkspaceID string `json:"workspaceId,omitempty"`
		Caller      string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	sel := cmpOr(strings.TrimSpace(p.ID), cmpOr(strings.TrimSpace(p.Bot), strings.TrimSpace(p.Role)))
	if sel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	r, err := d.store.FindBotContext(ctx, sel)
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find role: %v", err)
	}
	disc, m, created, err := d.openOrCreateBotChat(ctx, r, p.WorkspaceID)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) {
			return nil, err
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "open bot chat: %v", err)
	}
	return map[string]any{
		"discussion": disc,
		"member":     m,
		"created":    created,
	}, nil
}

// archiveBotChatLocked 原子归档并清理指定 1:1 机器人直聊（含多条飞书绑定、在途执行卡/问答卡与 worker 终端）。
func (d *Daemon) archiveBotChatLocked(ctx context.Context, discKey, reason string) error {
	_, finish, werr := d.beginWorkspaceOperation(ctx)
	if werr != nil {
		return werr
	}
	stoppedExecs, workers, aerr := d.store.ArchiveAndDrainDiscussion(discKey, reason, time.Now())
	finish()
	if aerr != nil {
		return aerr
	}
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
	d.taskNotify()
	return nil
}

// roleChatReset 实现桌面与移动端一键 /new：归档当前 1:1 机器人会话或飞书会话（连带清理在途轮次、飞书卡片与 worker），
// 仅对 1:1 机器人直聊自动重建干净的新会话，保留机器人的 SOUL.md 与 MEMORY.md。
func (d *Daemon) roleChatReset(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID         string `json:"id"`
		Bot        string `json:"bot"`
		Role       string `json:"role"`
		Discussion string `json:"discussion"`
		Caller     string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	discKey := strings.TrimSpace(p.Discussion)
	sel := cmpOr(strings.TrimSpace(p.ID), cmpOr(strings.TrimSpace(p.Bot), strings.TrimSpace(p.Role)))
	if discKey == "" && sel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role or discussion is required")
	}

	d.botChatMu.Lock()
	defer d.botChatMu.Unlock()

	var (
		role     store.Bot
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
		role, err = d.store.FindBotContext(ctx, sel)
		if errors.Is(err, store.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "find role: %v", err)
		}
	}
	// 归属校验：禁止用 role.chat.reset 误归档任意普通讨论，也禁止传入与会话 BotBotID 不匹配的 role
	if discKey != "" {
		if disc.BotID != "" && role.ID != "" && disc.BotID != role.ID {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion %q does not belong to role %q", disc.Key, role.Name)
		}
		if disc.BotID == "" && len(bindings) == 0 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion %q is not a bot or Feishu chat", disc.Key)
		}
	}
	reopenBotChat := false
	if discKey == "" && role.ID != "" {
		reopenBotChat = true
		if existing, eerr := d.store.ActiveBotChat(role.ID); eerr == nil {
			disc = existing
			discKey = existing.Key
		}
	} else if discKey != "" && disc.BotID != "" {
		reopenBotChat = true
	}

	archivedKey := ""
	if discKey != "" {
		if disc.BotID != "" {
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
	if reopenBotChat && role.ID != "" {
		explicitWS := ""
		wsPinned := false
		if disc.WorkspacePinned && strings.TrimSpace(disc.WorkspaceID) != "" {
			explicitWS = disc.WorkspaceID
			wsPinned = true
		} else if strings.TrimSpace(role.DefaultWorkspaceID) == "" {
			explicitWS = disc.WorkspaceID
		}
		nextDisc, nextMember, oerr := d.createBotChatLocked(ctx, role, explicitWS, "", disc.ParentKey, wsPinned)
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
