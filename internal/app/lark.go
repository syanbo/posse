package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/locales"
)

type larkUIState struct {
	loaded        bool
	loading       bool
	retryAfter    time.Time
	saving        bool
	loadedAt      time.Time
	revision      int64
	owner         string
	bots          []lark.BotConfig
	statuses      map[string]lark.BotStatus
	profiles      []lark.ProfileInfo
	err           string
	selectedBotID string

	editing        bool
	botEditGen     uint64
	botWSPickSeq   uint64
	botWSPicking   bool
	botWSErr       string
	draft          lark.BotConfig
	botModelMode   int // 1=使用 Agent 默认 | 2=指定模型
	botModelText   string
	botEffortMode  int // 1=默认 | 2=指定档位
	botEffortText  string
	botModelDirty  bool
	botEffortDirty bool
	botOrigModel   string
	botOrigEffort  string
	botAllowInput  string

	// 群分身编辑状态
	chatEditing         bool
	chatEditOriginTab   int
	chatEditOriginBotID string
	chatEditGen         uint64
	chatScroll          *ui.ScrollState
	chatWSPickSeq       uint64
	chatWSPicking       bool
	chatWSErr           string
	chatEditIsNew       bool
	chatBotID           string
	chatDraft           lark.ChatOverride
	chatModelMode       int // 0=继承默认 | 1=使用 Agent 默认 | 2=指定模型
	chatModelText       string
	chatEffortMode      int // 0=继承默认 | 1=使用 Agent 默认 | 2=指定档位
	chatEffortText      string
	chatModelDirty      bool
	chatEffortDirty     bool
	chatSplitSuffix     bool // 仅展示拆分了旧 agy 带档位后缀的模型 ID；修改档位时同步落盘基础 ID
	chatOrigModel       *string
	chatOrigEffort      *string
	chatNameAuto        bool // 当前显示名是否由选群自动填入，切换选中群时自动同步
	chatSearch          string
	chatTypeFilter      int // 0=全部 | 1=私聊 | 2=群聊（个人分身选择器筛选）
	chatShowManual      bool
	chatListBotID       string
	chatListReqID       uint64
	chatListLoading     bool
	chatListLoaded      bool
	chatListErr         string
	chatListHasMore     bool
	chatList            []lark.ChatInfo
	chatAllowInput      string
	chatNoMentionInput  string
	chatSendersBotID    string
	chatSendersChatID   string
	chatSendersReqID    uint64
	chatSendersLoading  bool
	chatSendersLoaded   bool
	chatSendersErr      string
	chatSenders         []lark.ChatSender
	chatPrefixText      string
	chatCtxUserSet      bool // 群/私聊编辑器中用户是否显式设置过近期上下文条数

	// 个人飞书分身草稿审核与口吻状态
	drafts        []lark.UserDraft
	draftEdits    map[string]*string
	draftActing   string
	styleStatus   lark.StyleStatus
	styleLoadedAt time.Time
	styleLoading  bool
	styleUI       larkStyleUIState

	// 3 步飞书个人自动化引导弹窗状态（纯内存，不落盘）
	setup larkSetupState

	// 飞书任务智能体配置与侧栏注册状态
	taskEditBotID  string
	taskEditGen    uint64
	taskWSPickSeq  uint64
	taskWSPicking  bool
	taskWSErr      string
	taskDraft      lark.TaskAgentConfig
	taskAllowInput string
	taskActing     string
}

// ensureLarkLoaded 在尚未成功加载飞书应用配置时触发一次加载；首次失败后按退避间隔自动重试。
func (a *app) ensureLarkLoaded() {
	if !a.loaded || a.lark.loaded || a.lark.loading || a.c == nil {
		return
	}
	if !a.lark.retryAfter.IsZero() && time.Now().Before(a.lark.retryAfter) {
		return
	}
	a.loadLark()
}

// larkRetryWait 返回飞书配置首次加载失败后距下次自动重试的剩余时长；无需等待时返回 0。
func (a *app) larkRetryWait() time.Duration {
	if a.lark.loaded || a.lark.loading || a.lark.retryAfter.IsZero() {
		return 0
	}
	if d := time.Until(a.lark.retryAfter); d > 0 {
		return d
	}
	return 0
}

func (a *app) loadLark() {
	if a.lark.loading || a.c == nil {
		return
	}
	a.lark.loading = true
	a.lark.retryAfter = time.Time{}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var listOut struct {
			Revision    int64            `json:"revision"`
			OwnerOpenID string           `json:"ownerOpenId"`
			Bots        []lark.BotConfig `json:"bots"`
			Statuses    []lark.BotStatus `json:"statuses"`
		}
		err := a.c.Call(ctx, "lark.bots.list", nil, &listOut)
		var draftOut struct {
			Drafts []lark.UserDraft `json:"drafts"`
		}
		draftErr := a.c.Call(ctx, "lark.drafts.list", map[string]any{"status": lark.DraftStatusPending}, &draftOut)
		var profOut struct {
			OwnerOpenID string             `json:"ownerOpenId"`
			Profiles    []lark.ProfileInfo `json:"profiles"`
		}
		profErr := a.c.Call(ctx, "lark.profiles", nil, &profOut)
		cancel()
		a.update(func() {
			a.lark.loading = false
			a.lark.loadedAt = time.Now()
			if err != nil {
				a.lark.err = errtext.Text(err)
				if !a.lark.loaded {
					a.lark.retryAfter = time.Now().Add(2 * time.Second)
				}
				return
			}
			a.lark.loaded = true
			a.lark.retryAfter = time.Time{}
			a.lark.err = ""
			a.lark.revision = listOut.Revision
			a.lark.owner = listOut.OwnerOpenID
			if a.lark.owner == "" && profErr == nil {
				a.lark.owner = profOut.OwnerOpenID
			}
			a.lark.bots = listOut.Bots
			a.lark.statuses = map[string]lark.BotStatus{}
			for _, st := range listOut.Statuses {
				a.lark.statuses[st.ID] = st
			}
			if profErr == nil {
				a.lark.profiles = profOut.Profiles
			}
			if draftErr == nil {
				a.lark.drafts = draftOut.Drafts
				if a.lark.draftEdits == nil {
					a.lark.draftEdits = map[string]*string{}
				}
				alive := make(map[string]bool, len(draftOut.Drafts))
				for _, dr := range draftOut.Drafts {
					alive[dr.ID] = true
					if _, exists := a.lark.draftEdits[dr.ID]; !exists {
						txt := dr.DraftText
						a.lark.draftEdits[dr.ID] = &txt
					}
				}
				for id := range a.lark.draftEdits {
					if !alive[id] {
						delete(a.lark.draftEdits, id)
					}
				}
			}
		})
	}()
}

func (a *app) draftEditPtr(d lark.UserDraft) *string {
	if a.lark.draftEdits == nil {
		a.lark.draftEdits = map[string]*string{}
	}
	if p, ok := a.lark.draftEdits[d.ID]; ok && p != nil {
		return p
	}
	txt := d.DraftText
	a.lark.draftEdits[d.ID] = &txt
	return &txt
}

func (a *app) approveLarkDraft(draftID, editedText string) {
	if a.lark.draftActing != "" || a.c == nil || strings.TrimSpace(draftID) == "" {
		return
	}
	a.lark.draftActing = draftID
	a.lark.err = ""
	params := map[string]any{"id": draftID}
	if trimmed := strings.TrimSpace(editedText); trimmed != "" {
		params["text"] = trimmed
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var out lark.UserDraft
		err := a.c.Call(ctx, "lark.drafts.approve", params, &out)
		cancel()
		a.update(func() {
			a.lark.draftActing = ""
			if err != nil {
				a.lark.err = errtext.Text(err)
				return
			}
			delete(a.lark.draftEdits, draftID)
			a.lark.err = ""
			a.loadLark()
		})
	}()
}

func (a *app) skipLarkDraft(draftID string) {
	if a.lark.draftActing != "" || a.c == nil || strings.TrimSpace(draftID) == "" {
		return
	}
	a.lark.draftActing = draftID
	a.lark.err = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out lark.UserDraft
		err := a.c.Call(ctx, "lark.drafts.skip", map[string]any{"id": draftID}, &out)
		cancel()
		a.update(func() {
			a.lark.draftActing = ""
			if err != nil {
				a.lark.err = errtext.Text(err)
				return
			}
			a.lark.err = ""
			a.loadLark()
		})
	}()
}

func (a *app) resumeLarkUserLoop(botID, chatID string) {
	if a.c == nil || strings.TrimSpace(botID) == "" || strings.TrimSpace(chatID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out map[string]bool
		err := a.c.Call(ctx, "lark.user.resume", map[string]any{"botId": botID, "chatId": chatID}, &out)
		cancel()
		a.update(func() {
			if err != nil {
				a.lark.err = errtext.Text(err)
				return
			}
			a.lark.err = ""
			a.loadLark()
		})
	}()
}

func (a *app) loadLarkStyleStatus() {
	if a.lark.styleLoading {
		return
	}
	a.lark.styleLoading = true
	go func() {
		var st lark.StyleStatus
		if a.c != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			err := a.c.Call(ctx, "lark.style.status", nil, &st)
			cancel()
			if err != nil {
				st = lark.InspectStyleStatus("")
			}
		} else {
			st = lark.InspectStyleStatus("")
		}
		a.update(func() {
			a.lark.styleLoading = false
			a.lark.styleStatus = st
			a.lark.styleLoadedAt = time.Now()
		})
	}()
}

func (a *app) saveLarkBot(bot lark.BotConfig) {
	if a.lark.saving || a.c == nil {
		return
	}
	a.lark.saving = true
	owner := a.lark.owner
	rev := a.lark.revision
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var saved lark.BotConfig
		err := a.c.Call(ctx, "lark.bots.save", map[string]any{
			"ownerOpenId":   owner,
			"bot":           bot,
			"preserveChats": true,
			"expectedRev":   rev,
		}, &saved)
		cancel()
		a.update(func() {
			a.lark.saving = false
			if err != nil {
				a.lark.err = errtext.Text(err)
				a.loadLark()
				return
			}
			a.lark.err = ""
			a.closeLarkBotEditor()
			a.closeLarkTaskAgentEditor()
			if saved.ID != "" {
				a.lark.selectedBotID = saved.ID
			}
			a.loadLark()
			a.refreshSelectedRoleUsage()
			a.invalidateRolesWindow()
		})
	}()
}

func (a *app) loadLarkBotChats(botID string) {
	if a.c == nil || botID == "" {
		return
	}
	if a.lark.chatListBotID != botID {
		// 切换连接时立刻清空旧连接的会话列表，避免拉取失败时误渲染另一个应用的群。
		a.lark.chatList = nil
		a.lark.chatListLoaded = false
		a.lark.chatListHasMore = false
	}
	a.lark.chatListReqID++
	reqID := a.lark.chatListReqID
	a.lark.chatListLoading = true
	a.lark.chatListBotID = botID
	a.lark.chatListErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var out lark.ChatListResult
		err := a.c.Call(ctx, "lark.bots.chats", map[string]any{"botId": botID}, &out)
		cancel()
		a.update(func() {
			if a.lark.chatListReqID != reqID || a.lark.chatListBotID != botID {
				return
			}
			a.lark.chatListLoading = false
			a.lark.chatListLoaded = true
			if err != nil {
				a.lark.chatListErr = errtext.Text(err)
				return
			}
			a.lark.chatListErr = ""
			a.lark.chatList = out.Chats
			a.lark.chatListHasMore = out.HasMore
		})
	}()
}

func (a *app) loadLarkChatSenders(botID, chatID string) {
	chatID = strings.TrimSpace(chatID)
	if a.c == nil || botID == "" || chatID == "" {
		return
	}
	a.lark.chatSendersReqID++
	reqID := a.lark.chatSendersReqID
	a.lark.chatSendersLoading = true
	a.lark.chatSendersBotID = botID
	a.lark.chatSendersChatID = chatID
	a.lark.chatSendersErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var out lark.ChatSendersResult
		err := a.c.Call(ctx, "lark.bots.chat.senders", map[string]any{"botId": botID, "chatId": chatID}, &out)
		cancel()
		a.update(func() {
			if a.lark.chatSendersReqID != reqID || a.lark.chatSendersBotID != botID || a.lark.chatSendersChatID != chatID {
				return
			}
			a.lark.chatSendersLoading = false
			a.lark.chatSendersLoaded = true
			if err != nil {
				a.lark.chatSendersErr = errtext.Text(err)
				return
			}
			a.lark.chatSendersErr = ""
			a.lark.chatSenders = out.Senders
		})
	}()
}

func (a *app) saveLarkChat(botID string, ov lark.ChatOverride, createOnly bool) {
	if a.lark.saving || a.c == nil {
		return
	}
	a.lark.saving = true
	rev := a.lark.revision
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var saved lark.BotConfig
		err := a.c.Call(ctx, "lark.bots.chat.save", map[string]any{
			"botId":       botID,
			"chat":        ov,
			"createOnly":  createOnly,
			"expectedRev": rev,
		}, &saved)
		cancel()
		a.update(func() {
			a.lark.saving = false
			if err != nil {
				a.lark.err = errtext.Text(err)
				a.loadLark()
				return
			}
			a.lark.err = ""
			a.closeLarkChatEditor()
			a.loadLark()
			a.refreshSelectedRoleUsage()
		})
	}()
}

func (a *app) deleteLarkChat(botID, chatID string) {
	if a.c == nil || botID == "" || chatID == "" {
		return
	}
	rev := a.lark.revision
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var saved lark.BotConfig
		err := a.c.Call(ctx, "lark.bots.chat.delete", map[string]any{
			"botId":       botID,
			"chatId":      chatID,
			"expectedRev": rev,
		}, &saved)
		cancel()
		a.update(func() {
			if err != nil {
				a.lark.err = errtext.Text(err)
				a.loadLark()
				return
			}
			a.lark.err = ""
			if a.lark.chatEditing && a.lark.chatBotID == botID && a.lark.chatDraft.ChatID == chatID {
				a.closeLarkChatEditor()
			}
			a.loadLark()
			a.refreshSelectedRoleUsage()
		})
	}()
}

func (a *app) openLarkBotEditor(bot lark.BotConfig) {
	l := &a.lark
	a.closeLarkChatEditor()
	a.closeLarkTaskAgentEditor()
	l.botEditGen++
	l.botWSPickSeq++
	l.botWSPicking = false
	l.botWSErr = ""
	l.draft = lark.CloneBot(bot)
	l.botOrigModel = l.draft.Model
	l.botOrigEffort = l.draft.Effort
	l.botModelDirty = false
	l.botEffortDirty = false
	l.botAllowInput = ""
	dispModel, dispEffort := l.draft.Model, l.draft.Effort
	// 兼容旧配置：agy/opencode 带档位后缀的完整 ID 仅用于展示拆分为基础模型与档位，未改模型时不改写原值
	if l.draft.Agent == "antigravity" && dispModel != "" && dispEffort == "" {
		if base, ef, ok := agent.SplitAntigravityModelEffort(dispModel); ok {
			dispModel = base
			dispEffort = ef
		}
	} else if l.draft.Agent == "opencode" && dispModel != "" && dispEffort == "" {
		if base, ef, ok := agent.SplitOpenCodeModelVariant(dispModel); ok {
			dispModel = base
			dispEffort = ef
		}
	}
	l.botModelMode, l.botModelText = resolveLarkOptMode(&dispModel, false)
	l.botEffortMode, l.botEffortText = resolveLarkOptMode(&dispEffort, false)
	l.editing = true
	a.ensureAgentModels(l.draft.Agent, false)
	a.invalidateRolesWindow()
}

func (a *app) startNewLarkBot() {
	l := &a.lark
	defProfile := ""
	if len(l.profiles) > 0 {
		defProfile = l.profiles[0].Name
	}
	defWS := ""
	if len(a.workspaces) > 0 {
		defWS = a.workspaces[0].ID
	}
	a.openLarkBotEditor(lark.BotConfig{
		Profile:        defProfile,
		Name:           defProfile,
		WorkspaceID:    defWS,
		Agent:          "antigravity",
		PermissionMode: lark.PermAsk,
		TriggerPolicy:  lark.TriggerSelf,
		Enabled:        true,
	})
}

func (a *app) closeLarkBotEditor() {
	l := &a.lark
	l.editing = false
	l.botEditGen++
	l.botWSPickSeq++
	l.botWSPicking = false
	l.botWSErr = ""
	a.invalidateRolesWindow()
}

func (a *app) closeLarkChatEditor() {
	l := &a.lark
	l.chatEditing = false
	l.chatEditOriginTab = 0
	l.chatEditOriginBotID = ""
	l.chatEditGen++
	l.chatScroll = nil
	l.chatWSPickSeq++
	l.chatWSPicking = false
	l.chatWSErr = ""
	a.invalidateRolesWindow()
}

func (a *app) openLarkTaskAgentEditor(bot lark.BotConfig) {
	l := &a.lark
	a.closeLarkBotEditor()
	a.closeLarkChatEditor()
	l.err = ""
	l.taskEditBotID = bot.ID
	l.taskEditGen++
	l.taskWSPickSeq++
	l.taskWSPicking = false
	l.taskWSErr = ""
	l.taskAllowInput = ""
	var ta lark.TaskAgentConfig
	if bot.TaskAgent != nil {
		ta = *bot.TaskAgent
		ta.AllowedUsers = append([]string(nil), bot.TaskAgent.AllowedUsers...)
	}
	syncSteps := ta.EffectiveSyncSteps()
	ta.SyncSteps = &syncSteps
	if ta.MaxPermission == "" {
		ta.MaxPermission = lark.PermReadOnly
	}
	if ta.TrustPolicy == "" {
		ta.TrustPolicy = lark.TaskTrustOwnerOnly
	}
	l.taskDraft = ta
	a.invalidateRolesWindow()
}

func (a *app) closeLarkTaskAgentEditor() {
	l := &a.lark
	if l.taskEditBotID == "" {
		return
	}
	l.taskEditBotID = ""
	l.taskEditGen++
	l.taskWSPickSeq++
	l.taskWSPicking = false
	l.taskWSErr = ""
	l.taskAllowInput = ""
	a.invalidateRolesWindow()
}

func (a *app) toggleLarkTaskAgent(bot lark.BotConfig, on bool) {
	next := lark.CloneBot(bot)
	if next.TaskAgent == nil {
		next.TaskAgent = &lark.TaskAgentConfig{}
	}
	next.TaskAgent.Enabled = on
	a.saveLarkBot(next)
}

func (a *app) callLarkTaskAgentRegistration(botID, method string) {
	if a.c == nil || botID == "" || a.lark.taskActing != "" {
		return
	}
	a.lark.taskActing = botID
	a.lark.err = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := a.c.Call(ctx, method, map[string]any{"botId": botID}, nil)
		cancel()
		a.update(func() {
			a.lark.taskActing = ""
			if err != nil {
				a.lark.err = errtext.Text(err)
				a.invalidateRolesWindow()
				return
			}
			a.lark.err = ""
			a.loadLark()
			a.invalidateRolesWindow()
		})
	}()
}

func (a *app) registerLarkTaskAgent(botID string) {
	a.callLarkTaskAgentRegistration(botID, "lark.task_agent.register")
}

func (a *app) unregisterLarkTaskAgent(botID string) {
	a.callLarkTaskAgentRegistration(botID, "lark.task_agent.unregister")
}

func (a *app) resetLarkChatSenders() {
	l := &a.lark
	l.chatSendersReqID++
	l.chatSendersLoading = false
	l.chatSendersLoaded = false
	l.chatSendersErr = ""
	l.chatSenders = nil
	l.chatSendersBotID = ""
	l.chatSendersChatID = ""
}

func (a *app) applyLarkChatParentDefaults(parentBot lark.BotConfig, forceResetPolicy bool) {
	l := &a.lark
	// 群/私聊编辑器不展示黑盒「继承默认」：将空字段（或切换连接时的默认策略）展开为实际生效的显式值。
	if l.chatDraft.TargetBotID == "" && parentBot.TargetBotID != "" {
		l.chatDraft.TargetBotID = parentBot.TargetBotID
	}
	if !parentBot.IsUserMode() {
		if forceResetPolicy || l.chatDraft.TriggerPolicy == "" {
			l.chatDraft.TriggerPolicy = parentBot.TriggerPolicy
			if l.chatDraft.TriggerPolicy == "" {
				l.chatDraft.TriggerPolicy = lark.TriggerSelf
			}
		}
	}
	if l.chatDraft.WorkspaceID == "" {
		if parentBot.WorkspaceID != "" {
			l.chatDraft.WorkspaceID = parentBot.WorkspaceID
		} else if len(a.workspaces) > 0 {
			l.chatDraft.WorkspaceID = a.workspaces[0].ID
		}
	}
	if forceResetPolicy || l.chatDraft.GroupContextCount == nil {
		ctxN := defaultLarkChatGroupContext(parentBot, l.chatDraft)
		l.chatDraft.GroupContextCount = &ctxN
		l.chatCtxUserSet = false
	}
}

func (a *app) openLarkChatEditor(botID string, ov lark.ChatOverride, isNew bool) {
	l := &a.lark
	a.closeLarkBotEditor()
	a.closeLarkTaskAgentEditor()
	l.err = ""
	l.chatEditGen++
	l.chatScroll = ui.NewScrollState()
	l.chatWSPickSeq++
	l.chatWSPicking = false
	l.chatWSErr = ""
	l.chatEditing = true
	l.chatEditOriginTab = a.rolesWin.tab
	l.chatEditOriginBotID = a.rolesWin.selectedBotID
	l.chatEditIsNew = isNew
	l.chatBotID = botID
	l.chatDraft = lark.NormalizeChatOverride(ov)
	l.chatPrefixText = l.chatDraft.EffectiveReplyPrefix()
	l.chatTypeFilter = 0
	l.chatCtxUserSet = ov.GroupContextCount != nil
	l.chatOrigModel = cloneOptStr(l.chatDraft.Model)
	l.chatOrigEffort = cloneOptStr(l.chatDraft.Effort)
	l.chatModelDirty = false
	l.chatEffortDirty = false
	l.chatSplitSuffix = false
	l.chatAllowInput = ""
	l.chatNoMentionInput = ""
	if l.chatSendersBotID != botID || l.chatSendersChatID != l.chatDraft.ChatID {
		a.resetLarkChatSenders()
	}
	var parentBot lark.BotConfig
	for _, b := range l.bots {
		if b.ID == botID {
			parentBot = b
			break
		}
	}
	a.applyLarkChatParentDefaults(parentBot, false)
	if l.chatDraft.ChatID != "" && (l.chatDraft.TriggerPolicy == lark.TriggerAllowlist || l.chatDraft.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist) {
		a.loadLarkChatSenders(botID, l.chatDraft.ChatID)
	}
	parentAgent := parentBot.Agent
	effAgent := l.chatDraft.Agent
	if effAgent == "" {
		effAgent = parentAgent
	}
	dispModelPtr := cloneOptStr(l.chatDraft.Model)
	dispEffortPtr := cloneOptStr(l.chatDraft.Effort)
	// 兼容旧配置：agy/opencode 带档位后缀的完整 ID 仅用于展示拆分，未改模型时不改写原三态
	if l.chatDraft.Agent == "antigravity" && dispModelPtr != nil && *dispModelPtr != "" &&
		(dispEffortPtr == nil || *dispEffortPtr == "") {
		if base, ef, ok := agent.SplitAntigravityModelEffort(*dispModelPtr); ok {
			dispModelPtr = &base
			dispEffortPtr = &ef
			l.chatSplitSuffix = true
		}
	} else if l.chatDraft.Agent == "opencode" && dispModelPtr != nil && *dispModelPtr != "" &&
		(dispEffortPtr == nil || *dispEffortPtr == "") {
		if base, ef, ok := agent.SplitOpenCodeModelVariant(*dispModelPtr); ok {
			dispModelPtr = &base
			dispEffortPtr = &ef
			l.chatSplitSuffix = true
		}
	}
	forceDefault := l.chatDraft.Agent != "" && l.chatDraft.Agent != parentAgent
	l.chatModelMode, l.chatModelText = resolveLarkOptMode(dispModelPtr, forceDefault)
	l.chatEffortMode, l.chatEffortText = resolveLarkOptMode(dispEffortPtr, forceDefault)
	l.chatNameAuto = isNew && strings.TrimSpace(ov.Name) == ""
	l.chatSearch = ""
	l.chatShowManual = !isNew
	if l.chatListBotID != botID || !l.chatListLoaded {
		l.chatList = nil
		l.chatListLoaded = false
		l.chatListHasMore = false
		l.chatListErr = ""
		a.loadLarkBotChats(botID)
	}
	a.ensureAgentModels(effAgent, false)
	a.invalidateRolesWindow()
}

func (a *app) callLarkBotAction(method string, params map[string]any) {
	if a.c == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := a.c.Call(ctx, method, params, nil)
		cancel()
		a.update(func() {
			if err != nil {
				a.lark.err = errtext.Text(err)
				return
			}
			a.lark.err = ""
			a.loadLark()
			a.refreshSelectedRoleUsage()
		})
	}()
}

func (a *app) toggleLarkBot(id string, on bool) {
	a.callLarkBotAction("lark.bots.toggle", map[string]any{"id": id, "enabled": on})
}

func (a *app) deleteLarkBot(id string) {
	a.callLarkBotAction("lark.bots.delete", map[string]any{"id": id})
}

func (a *app) larkWorkspaceLabel(m locales.Messages, id string) string {
	if w := a.workspace(id); w != nil {
		return w.recordLabel(m, a.chatWorkspace(), w.Label)
	}
	return id
}

func shortChatID(id string) string {
	r := []rune(strings.TrimSpace(id))
	if len(r) <= 10 {
		return string(r)
	}
	return string(r[:4]) + "…" + string(r[len(r)-4:])
}

func resolveLarkOptMode(val *string, forceAgentDefault bool) (int, string) {
	if val == nil {
		if forceAgentDefault {
			return 1, ""
		}
		return 0, ""
	}
	if *val == "" {
		return 1, ""
	}
	return 2, *val
}

func larkGroupContextIdx(n int) int {
	switch {
	case n >= 25:
		return 3
	case n >= 15:
		return 2
	case n > 0:
		return 1
	default:
		return 0
	}
}

// defaultLarkChatGroupContext 与后端 EffectiveForChat 对齐：个人分身群聊默认注入近 10 条上下文（私聊为 0），
// 应用机器人全群免 @ 默认为 0，其余继承连接级配置。
func defaultLarkChatGroupContext(parentBot lark.BotConfig, ov lark.ChatOverride) int {
	if parentBot.IsUserMode() {
		if ov.IsP2P() {
			return 0
		}
		return 10
	}
	if ov.EffectiveNoMentionPolicy() == lark.NoMentionAll {
		return 0
	}
	return parentBot.GroupContextCount
}

func larkLabeledInputRow(label string, val *string, placeholder string, onChange func()) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		bodyText(label, style.NoShrink(true))
		ui.Spacer()
		fieldInputSized(val, placeholder, sz(280), sz(120)).OnChange(onChange)
	})
}

func larkEditorFooter(cancelLabel string, onCancel func(), canSave bool, saveLabel string, onSave func()) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Spacer()
		pressable(textButton(cancelLabel)).OnClick(onCancel)
		if canSave {
			pressable(accentButton(saveLabel)).OnClick(onSave)
		}
	})
}

func (a *app) larkBotEditor() {
	_, p := curPalette()
	m := L()
	d := &a.lark.draft
	title := m.LarkAddBot()
	if d.ID != "" {
		title = m.LarkEditBot()
	}
	settingsCard(title, "", func() {
		// 身份模式按入口区分（添加飞书应用 -> Bot，添加飞书个人 -> 引导向导），编辑窗内仅只读展示避免与向导重复或误切身份。
		settingsRow(m.LarkIdentityMode(), func() {
			if d.IsUserMode() {
				rolesBadge(m.LarkIdentityUser(), p.tint, style.Palette.Accent)
			} else {
				rolesSoftBadge(m.LarkIdentityBot(), p.sky)
			}
		})
		if d.IsUserMode() {
			pollSecs := []int{10, 20, 30, 60}
			pollIdx := 1
			curSec := int(d.EffectivePollInterval().Seconds())
			for i, sec := range pollSecs {
				if curSec == sec {
					pollIdx = i
					break
				}
			}
			settingsRow(m.LarkPollInterval(), func() {
				segmented(&pollIdx, m.LarkPollInterval(),
					m.LarkPollSeconds("10"), m.LarkPollSeconds("20"), m.LarkPollSeconds("30"), m.LarkPollSeconds("60")).OnChange(func() {
					d.PollIntervalSec = pollSecs[pollIdx]
					a.markRolesDirty()
				})
			})
		}
		larkLabeledInputRow(m.LarkFieldName(), &d.Name, m.LarkFieldName(), a.markRolesDirty)
		larkLabeledInputRow(m.LarkFieldProfile(), &d.Profile, m.LarkFieldProfile(), a.markRolesDirty)
		if len(a.lark.profiles) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, prof := range a.lark.profiles {
					name := prof.Name
					pressable(textButton(name)).OnClick(func() {
						d.Profile = name
						if strings.TrimSpace(d.Name) == "" {
							d.Name = name
						}
						a.markRolesDirty()
					})
				}
			})
		}
		if !d.IsUserMode() {
			a.larkWorkspaceRow("lark-f-ws", false, &d.WorkspaceID, a.lark.botWSPicking, a.lark.botWSErr, func() {
				a.pickLarkWorkspaceFolder(m, larkPickBot)
			})
			a.larkRoleRow("lark-f-roleid", false, true, &d.TargetBotID)
			if d.TargetBotID != "" {
				mutedText(m.LarkRoleManagedHint())
			} else {
				var agents []string
				for _, ag := range a.installedAgents() {
					if !slices.Contains(a.disabled, ag) && agent.CanJoinDiscussion(ag) {
						agents = append(agents, ag)
					}
				}
				if d.Agent != "" && !slices.Contains(agents, d.Agent) {
					agents = append(agents, d.Agent)
				}
				a.larkAgentModelRow("lark-f", agents, "", "", "", false, &d.Agent,
					&a.lark.botModelMode, &a.lark.botModelText, &a.lark.botModelDirty,
					&a.lark.botEffortMode, &a.lark.botEffortText, &a.lark.botEffortDirty)
				permIdx := 0
				if d.PermissionMode == lark.PermSkip {
					permIdx = 1
				}
				settingsRow(m.LarkFieldPermission(), func() {
					segmented(&permIdx, m.LarkFieldPermission(), m.SettingsPermissionAsk(), m.SettingsPermissionSkip()).OnChange(func() {
						if permIdx == 1 {
							d.PermissionMode = lark.PermSkip
						} else {
							d.PermissionMode = lark.PermAsk
						}
						a.markRolesDirty()
					})
				})
			}
			trigIdx := 0
			switch d.TriggerPolicy {
			case lark.TriggerAllowlist:
				trigIdx = 1
			case lark.TriggerGroup:
				trigIdx = 2
			}
			settingsRow(m.LarkFieldTrigger(), func() {
				segmented(&trigIdx, m.LarkFieldTrigger(), m.LarkTriggerSelf(), m.LarkTriggerAllowlist(), m.LarkTriggerGroup()).OnChange(func() {
					d.TriggerPolicy = []string{lark.TriggerSelf, lark.TriggerAllowlist, lark.TriggerGroup}[trigIdx]
					a.markRolesDirty()
				})
			})
			if d.TriggerPolicy == lark.TriggerAllowlist {
				a.larkAllowlistEditor("lark-f-allow", &d.AllowedUsers, &a.lark.botAllowInput, m.LarkAllowlistOwnerHint(), d.ID, "")
			}
			if d.TriggerPolicy != "" && d.TriggerPolicy != lark.TriggerSelf {
				if br := a.findGlobalRole(d.TargetBotID); br != nil && len(br.TrustedScripts) > 0 {
					smallText(m.LarkPublicTrustedScriptWarn(), p.honey)
				}
			}
			ctxCounts := []int{0, 10, 20, 30}
			ctxIdx := larkGroupContextIdx(d.GroupContextCount)
			settingsRow(m.LarkFieldGroupContext(), func() {
				segmented(&ctxIdx, m.LarkFieldGroupContext(),
					m.LarkGroupContextOff(), m.LarkGroupContextCount(10), m.LarkGroupContextCount(20), m.LarkGroupContextCount(30)).OnChange(func() {
					d.GroupContextCount = ctxCounts[ctxIdx]
					a.markRolesDirty()
				})
			})
		}
		larkEditorFooter(m.LarkCancel(), func() { a.closeLarkBotEditor(); a.markRolesDirty() },
			strings.TrimSpace(d.Profile) != "" && !a.lark.saving && !a.lark.botWSPicking, m.LarkSave(), func() {
				addAllowlistIDs(&d.AllowedUsers, a.lark.botAllowInput)
				a.lark.botAllowInput = ""
				out := lark.CloneBot(*d)
				out.AllowedUsers = append([]string(nil), d.AllowedUsers...)
				if out.IsUserMode() {
					// 个人分身连接层不承接默认单聊：清空连接级角色与 OwnerDM 镜像，存量未指定角色的子会话由服务端 larkBotSave 原子下沉。
					out.TargetBotID = ""
					if out.OwnerDM != nil {
						out.OwnerDM.TargetBotID = ""
					}
				} else if out.OwnerDM != nil && out.OwnerDM.TargetBotID != out.TargetBotID {
					// 桌面端表单无独立 OwnerDM 角色项，改绑或清空默认角色时同步更新 OwnerDM，避免旧角色残留阻断删除。
					out.OwnerDM.TargetBotID = out.TargetBotID
				}
				if !a.lark.botModelDirty && !a.lark.botEffortDirty {
					out.Model, out.Effort = a.lark.botOrigModel, a.lark.botOrigEffort
				} else {
					out.Model, out.Effort = "", ""
					if a.lark.botModelMode != 1 {
						out.Model = strings.TrimSpace(a.lark.botModelText)
					}
					if a.lark.botEffortMode != 1 {
						out.Effort = strings.ToLower(strings.TrimSpace(a.lark.botEffortText))
					}
				}
				a.saveLarkBot(out)
				a.markRolesDirty()
			})
	})
}

// larkChatEditorDialog 以顶偏置居中模态弹窗形式承载群/私聊分身的新建与编辑，
// 固定顶部标题与底部保存栏、中间可滚，避免把表单甩到列表末尾打断视线。
func (a *app) larkChatEditorDialog() {
	owner := a.rolesOwner()
	l := &owner.lark
	openSig := ui.NewSignal(l.chatEditing)
	ui.Watch(func() bool {
		owner.sigs.rolesSig().Get()
		return l.chatEditing
	}, func(on, _ bool) {
		if openSig.Peek() != on {
			openSig.Set(on)
		}
	})
	anchoredDialog(openSig, 0.06, func(panel ui.Element) {
		panel.Key("lark-chat-editor-dialog")
		c := ui.Current()
		dialogMotion := ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Spring: ui.SpringOptions{Duration: 240 * time.Millisecond, Bounce: 0.12}},
			ExitDuration: 140 * time.Millisecond,
			Opacity:      true,
			Pose:         true,
		})
		panel.Style(
			style.Dynamic(func() style.Attr {
				return style.Width(min(sz(620), max(c.Size().Get().Width-48, sz(420))))
			}),
			style.MaxWidth(sz(640)),
			dialogMotion,
			style.Enter(style.Of(style.Opacity(0), style.Scale(0.95), style.Translate(0, 10))),
			style.Exit(style.Of(style.Opacity(0), style.Scale(0.96), style.Translate(0, 6))),
		)
		ui.Watch(openSig.Get, func(on, prev bool) {
			if prev && !on && l.chatEditing {
				if l.saving || l.chatWSPicking {
					openSig.Set(true)
					return
				}
				owner.closeLarkChatEditor()
				owner.markRolesDirty()
			}
		})
		// 仅在编辑态开启时推送内容更新，关闭播放退场动画期间保留表单快照避免瞬间闪空。
		contentRev := ui.NewSignal(uint64(0))
		ui.Watch(owner.sigs.rolesSig().Get, func(_, _ uint64) {
			if l.chatEditing {
				contentRev.Set(contentRev.Peek() + 1)
			}
		})
		type chatDialogKey struct {
			rev    uint64
			theme  *ui.Theme
			locale string
		}
		ui.DynamicOn(func() chatDialogKey {
			return chatDialogKey{
				rev:    contentRev.Get(),
				theme:  curTheme(),
				locale: c.Locale(),
			}
		}, func(_ chatDialogKey) {
			owner.larkChatEditorBody()
		})
	})
}

func (a *app) larkChatEditorBody() {
	c := ui.Current()
	_, p := curPalette()
	m := L()
	l := &a.lark
	d := &l.chatDraft
	if l.chatScroll == nil {
		l.chatScroll = ui.NewScrollState()
	}
	var parentBot lark.BotConfig
	for _, b := range l.bots {
		if b.ID == l.chatBotID {
			parentBot = b
			break
		}
	}
	title := m.LarkAddChat()
	if parentBot.IsUserMode() {
		if l.chatEditIsNew {
			title = m.LarkUserAddChat()
		} else {
			title = m.LarkUserEditChat()
		}
	} else if !l.chatEditIsNew {
		title = m.LarkEditChat()
	}

	// 顶部固定标题栏（标题 + 徽章 + 右上角关闭图标）
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		titleText(title, fsTitle)
		if parentBot.IsUserMode() && d.IsP2P() {
			rolesSoftBadge(m.LarkChatTypeP2P(), p.sky)
		}
		if connName := strings.TrimSpace(parentBot.Name); connName != "" {
			rolesSoftBadge(connName, style.Palette.TextMuted)
		} else if parentBot.Profile != "" {
			rolesSoftBadge(parentBot.Profile, style.Palette.TextMuted)
		}
		ui.Spacer()
		iconButton(iconClose, m.LarkCancel()).Key("lark-chat-editor-close").Role(ui.RoleButton).Disabled(l.saving || l.chatWSPicking).OnClick(func() {
			if l.saving || l.chatWSPicking {
				return
			}
			a.closeLarkChatEditor()
			a.markRolesDirty()
		})
	})
	if l.err != "" {
		rolesAlertBox(style.Palette.Danger, l.err)
	}

	// 中间自适应可滚表单区（小窗和大字号下底部操作栏始终留在视口内）；
	// 滚动区向两边扩到弹窗内边距里，内容再缩回来：滚动条落在弹窗最右边缘，不贴压输入框与按钮。
	ui.ScrollView().Key(fmt.Sprint("lark-chat-edit-scroll-", l.chatEditGen)).TrackScroll(l.chatScroll).Style(
		style.Margin(0, -dialogPad),
		style.Shrink(1),
		style.MinHeight(0),
		style.Dynamic(func() style.Attr {
			return style.MaxHeight(max(sz(200), c.Size().Get().Height-sz(220)))
		}),
	).Children(func() {
		ui.Column().Style(style.Gap(12), style.Padding(2, dialogPad, 4, dialogPad)).Children(func() {
			// 从「角色」Tab 新建派驻且存在多个连接时，允许在弹窗内直接切换目标飞书连接
			if l.chatEditOriginTab == 0 && l.chatEditIsNew && len(l.bots) > 1 {
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					mutedText(m.BotsTabLarkApps(), style.NoShrink(true))
					for _, b := range l.bots {
						bot := b
						name := bot.Name
						if name == "" {
							name = bot.Profile
						}
						if l.chatBotID == bot.ID {
							pressable(compactTintButton(name)).Key("rw-lapp-" + bot.ID)
						} else {
							pressable(compactButton(name)).Key("rw-lapp-" + bot.ID).OnClick(func() {
								l.chatBotID = bot.ID
								l.chatListBotID = ""
								l.chatList = nil
								l.chatListLoaded = false
								l.chatListHasMore = false
								l.chatListErr = ""
								l.chatSearch = ""
								l.chatTypeFilter = 0
								a.resetLarkChatSenders()
								// 切换目标飞书连接时清空上一个连接的已选会话与类型，防止把私聊或另一应用的群串绑过来。
								d.ChatID = ""
								d.ChatType = ""
								if l.chatNameAuto {
									d.Name = ""
								}
								a.applyLarkChatParentDefaults(bot, true)
								a.loadLarkBotChats(bot.ID)
								a.markRolesDirty()
							})
						}
					}
				})
			}
			// 从「角色」Tab 派驻含 MEMORY.md 的角色到公开群/个人分身时给出隐私提示
			if l.chatEditOriginTab == 0 && l.chatEditOriginBotID != "" && a.roles.form.id == l.chatEditOriginBotID && strings.TrimSpace(a.roles.form.memory) != "" {
				effTrigWarn := d.TriggerPolicy
				if effTrigWarn == "" {
					effTrigWarn = parentBot.TriggerPolicy
				}
				if parentBot.IsUserMode() || (effTrigWarn != "" && effTrigWarn != lark.TriggerSelf) {
					rolesAlertBox(p.honey, m.BotsLarkPublicMemoryWarn())
				}
			}

			// 1. 已加入飞书群（个人分身含同事私聊）一键选择器（免手抄 Chat ID）
			if l.chatEditIsNew {
				pickLabel := m.LarkChatPickLabel()
				searchPH := m.LarkChatSearchPlaceholder()
				if parentBot.IsUserMode() {
					pickLabel = m.LarkChatPickUserLabel()
					searchPH = m.LarkChatSearchUserPlaceholder()
				}
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						bodyText(pickLabel, style.NoShrink(true))
						ui.Spacer()
						pressable(compactButton(m.LarkChatManualToggle())).OnClick(func() { l.chatShowManual = !l.chatShowManual; a.markRolesDirty() })
					})
					refreshChats := func() { a.loadLarkBotChats(l.chatBotID); a.markRolesDirty() }
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Box().Style(style.Grow(1), style.Shrink(1)).Children(func() {
							in := fieldInput(&l.chatSearch, searchPH)
							in.Element.Key("lark-chat-search")
							in.OnChange(a.markRolesDirty)
						})
						pressable(textButton(m.LarkRefresh())).OnClick(refreshChats)
					})
					if parentBot.IsUserMode() && len(l.chatList) > 0 {
						segmented(&l.chatTypeFilter, m.LarkChatTypeLabel(),
							m.LarkChatTypeAll(), m.LarkChatTypeP2P(), m.LarkChatTypeGroup()).OnChange(a.markRolesDirty)
					}
					switch {
					case l.chatListLoading:
						mutedText(m.LarkChatLoading())
					case l.chatListErr != "":
						smallText(l.chatListErr, style.Palette.Danger)
					case len(l.chatList) == 0:
						mutedText(m.LarkChatNoneJoined())
					default:
						// 统计同名会话，遇重名时自动附短 ID 消歧
						nameCount := map[string]int{}
						scoped := make([]lark.ChatInfo, 0, len(l.chatList))
						var selectedItem *lark.ChatInfo
						for _, ch := range l.chatList {
							nameCount[ch.Name]++
							if ch.ChatID == d.ChatID {
								cp := ch
								selectedItem = &cp
							}
							isP2P := strings.EqualFold(ch.ChatType, "p2p")
							if parentBot.IsUserMode() {
								if l.chatTypeFilter == 1 && !isP2P {
									continue
								}
								if l.chatTypeFilter == 2 && isP2P {
									continue
								}
							}
							scoped = append(scoped, ch)
						}
						renderChatChip := func(item lark.ChatInfo) {
							isP2P := strings.EqualFold(item.ChatType, "p2p")
							label := item.Name
							if nameCount[item.Name] > 1 {
								label = item.Name + " (" + shortChatID(item.ChatID) + ")"
							}
							if isP2P {
								label = m.LarkChatTypeP2P() + " · " + label
							}
							var btn ui.Element
							if d.ChatID == item.ChatID {
								btn = compactTintButton(label)
							} else {
								btn = compactButton(label)
							}
							pressable(btn).OnClick(func() {
								prevID := d.ChatID
								d.ChatID = item.ChatID
								if parentBot.IsUserMode() && isP2P {
									d.ChatType = "p2p"
								} else {
									d.ChatType = ""
								}
								if !l.chatCtxUserSet {
									ctxN := defaultLarkChatGroupContext(parentBot, *d)
									d.GroupContextCount = &ctxN
								}
								if l.chatNameAuto || strings.TrimSpace(d.Name) == "" {
									d.Name = item.Name
									l.chatNameAuto = true
								}
								if prevID != item.ChatID && (d.TriggerPolicy == lark.TriggerAllowlist || d.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist) {
									a.loadLarkChatSenders(l.chatBotID, item.ChatID)
								}
								a.markRolesDirty()
							})
						}
						query := strings.ToLower(strings.TrimSpace(l.chatSearch))
						searchOnly := parentBot.IsUserMode() || len(l.chatList) > 12
						if searchOnly && query == "" {
							if selectedItem != nil {
								ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
									renderChatChip(*selectedItem)
								})
							}
							mutedText(m.LarkChatSearchPrompt(fmt.Sprint(len(scoped))))
						} else {
							const maxVisibleChats = 15
							matched := make([]lark.ChatInfo, 0, len(scoped))
							for _, item := range scoped {
								if query != "" &&
									!strings.Contains(strings.ToLower(item.Name), query) &&
									!strings.Contains(strings.ToLower(item.ChatID), query) &&
									!strings.Contains(strings.ToLower(item.PeerID), query) {
									continue
								}
								matched = append(matched, item)
							}
							if len(matched) == 0 {
								mutedText(m.LarkChatSearchNoMatch())
							} else {
								visible := matched
								if len(visible) > maxVisibleChats {
									visible = visible[:maxVisibleChats]
								}
								ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
									for _, item := range visible {
										renderChatChip(item)
									}
								})
								if len(matched) > maxVisibleChats {
									mutedText(m.LarkChatSearchMore(fmt.Sprint(maxVisibleChats), fmt.Sprint(len(matched))))
								}
							}
						}
						if l.chatListHasMore {
							mutedText(m.LarkChatHasMore())
						}
					}
				})
			}

			// 手动输入 Chat ID（新建时默认折叠兜底，编辑时只读/可见）
			if l.chatShowManual || !l.chatEditIsNew {
				if l.chatEditIsNew {
					larkLabeledInputRow(m.LarkChatIDLabel(), &d.ChatID, "oc_…", a.markRolesDirty)
					if parentBot.IsUserMode() {
						ctIdx := 0
						if d.IsP2P() {
							ctIdx = 1
						}
						settingsRow(m.LarkChatTypeLabel(), func() {
							segmented(&ctIdx, m.LarkChatTypeLabel(), m.LarkChatTypeGroup(), m.LarkChatTypeP2P()).OnChange(func() {
								if ctIdx == 1 {
									d.ChatType = "p2p"
								} else {
									d.ChatType = ""
								}
								if !l.chatCtxUserSet {
									ctxN := defaultLarkChatGroupContext(parentBot, *d)
									d.GroupContextCount = &ctxN
								}
								a.markRolesDirty()
							})
						})
					}
				} else {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						bodyText(m.LarkChatIDLabel(), style.NoShrink(true))
						if parentBot.IsUserMode() && d.IsP2P() {
							rolesSoftBadge(m.LarkChatTypeP2P(), p.sky)
						}
						ui.Spacer()
						mutedText(d.ChatID, style.Font(monoFont))
					})
				}
			}

			// 2. 群分身显示名
			larkLabeledInputRow(m.LarkFieldName(), &d.Name, m.LarkChatNamePlaceholder(), func() {
				l.chatNameAuto = strings.TrimSpace(d.Name) == ""
				a.markRolesDirty()
			})

			// 3. 绑定接待机器人（普通应用若已绑默认单聊角色则后端空串会继承，不展示会静默回弹的「未绑定」项）
			allowNoneRole := parentBot.IsUserMode() || parentBot.TargetBotID == ""
			a.larkRoleRow("lark-cf-roleid", false, allowNoneRole, &d.TargetBotID)

			// 4. 工作区（显式选择工作区，不含黑盒继承默认）
			a.larkWorkspaceRow("lark-cf-ws", false, &d.WorkspaceID, l.chatWSPicking, l.chatWSErr, func() {
				a.pickLarkWorkspaceFolder(m, larkPickChat)
			})

			ensureChatSenders := func() {
				if cid := strings.TrimSpace(d.ChatID); cid != "" && (l.chatSendersChatID != cid || !l.chatSendersLoaded) && !l.chatSendersLoading {
					a.loadLarkChatSenders(l.chatBotID, d.ChatID)
				}
			}

			if !parentBot.IsUserMode() {
				// 5. 免 @ 直接触发（关闭 / 全部可触发者 / 仅指定白名单）
				ui.Column().Style(style.Gap(6)).Children(func() {
					nmIdx := 0
					switch d.EffectiveNoMentionPolicy() {
					case lark.NoMentionAll:
						nmIdx = 1
					case lark.NoMentionAllowlist:
						nmIdx = 2
					}
					settingsRow(m.LarkChatNoMention(), func() {
						segmented(&nmIdx, m.LarkChatNoMention(),
							m.LarkGroupContextOff(), m.LarkChatNoMentionAll(), m.LarkChatNoMentionAllowlist()).OnChange(func() {
							switch nmIdx {
							case 1:
								d.NoMention, d.NoMentionPolicy = true, lark.NoMentionAll
								if !l.chatCtxUserSet {
									zero := 0
									d.GroupContextCount = &zero
								}
							case 2:
								d.NoMention, d.NoMentionPolicy = true, lark.NoMentionAllowlist
								if !l.chatCtxUserSet {
									n := parentBot.GroupContextCount
									d.GroupContextCount = &n
								}
								ensureChatSenders()
							default:
								d.NoMention, d.NoMentionPolicy = false, lark.NoMentionOff
								if !l.chatCtxUserSet {
									n := parentBot.GroupContextCount
									d.GroupContextCount = &n
								}
							}
							a.markRolesDirty()
						})
					})
					if d.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist {
						mutedText(m.LarkChatNoMentionAllowlistHint())
						a.larkAllowlistEditor("lark-cf-nm-allow", &d.NoMentionAllowlist, &l.chatNoMentionInput, m.LarkAllowlistOwnerHint(), l.chatBotID, d.ChatID)
					} else {
						mutedText(m.LarkChatNoMentionHint())
					}
				})

				// 6. 触发权限（仅自己 / 白名单 / 全群可用）
				ui.Column().Style(style.Gap(6)).Children(func() {
					effT := d.TriggerPolicy
					if effT == "" {
						effT = parentBot.TriggerPolicy
					}
					trigIdx := 0
					switch effT {
					case lark.TriggerAllowlist:
						trigIdx = 1
					case lark.TriggerGroup:
						trigIdx = 2
					}
					settingsRow(m.LarkFieldTrigger(), func() {
						segmented(&trigIdx, m.LarkFieldTrigger(),
							m.LarkTriggerSelf(), m.LarkTriggerAllowlist(), m.LarkTriggerGroup()).OnChange(func() {
							d.TriggerPolicy = []string{lark.TriggerSelf, lark.TriggerAllowlist, lark.TriggerGroup}[trigIdx]
							if d.TriggerPolicy == lark.TriggerAllowlist {
								ensureChatSenders()
							}
							a.markRolesDirty()
						})
					})
					if effT == lark.TriggerAllowlist {
						a.larkAllowlistEditor("lark-cf-trig-allow", &d.AllowedUsers, &l.chatAllowInput, m.LarkAllowlistInheritHint(), l.chatBotID, d.ChatID)
					}
				})
			}

			if parentBot.IsUserMode() && d.TargetBotID == "" {
				// 个人飞书分身未绑定接待机器人时，在会话层提供权限模式（只读 / 需审批 / 自动）
				ui.Column().Style(style.Gap(2)).Children(func() {
					permOpts := []string{lark.PermReadOnly, lark.PermAsk, lark.PermSkip}
					effPerm := d.PermissionMode
					if effPerm == "" {
						effPerm = parentBot.PermissionMode
					}
					if effPerm == "" {
						effPerm = lark.PermAsk
					}
					permIdx := 1
					switch strings.ToLower(strings.TrimSpace(effPerm)) {
					case lark.PermReadOnly:
						permIdx = 0
					case lark.PermSkip:
						permIdx = 2
					}
					settingsRow(m.BotsPermLabel(), func() {
						segmented(&permIdx, m.BotsPermLabel(),
							m.BotsPermReadOnly(), m.BotsPermAsk(), m.BotsPermSkip()).OnChange(func() {
							d.PermissionMode = permOpts[permIdx]
							a.markRolesDirty()
						})
					})
					if permIdx == 2 {
						mutedText(m.BotsPermSkipHint())
					}
				})
			}

			// 6b. 群级沙箱边界下限（跟随角色 / 只读 / 工作区 / 宿主机，应用机器人与个人分身均支持）
			ui.Column().Style(style.Gap(2)).Children(func() {
				sbxOpts := []string{"", lark.SandboxReadOnly, lark.SandboxWorkspace, lark.SandboxHost}
				sbxIdx := 0
				switch strings.ToLower(strings.TrimSpace(d.MinSandbox)) {
				case lark.SandboxReadOnly:
					sbxIdx = 1
				case lark.SandboxWorkspace:
					sbxIdx = 2
				case lark.SandboxHost:
					sbxIdx = 3
				}
				settingsRow(m.LarkFieldMinSandbox(), func() {
					segmented(&sbxIdx, m.LarkFieldMinSandbox(),
						m.LarkMinSandboxInherit(), m.LarkMinSandboxReadOnly(), m.LarkMinSandboxWorkspace(), m.LarkMinSandboxHost()).OnChange(func() {
						d.MinSandbox = sbxOpts[sbxIdx]
						a.markRolesDirty()
					})
				})
				mutedText(m.LarkMinSandboxHint())
			})
			effTrig := d.TriggerPolicy
			if effTrig == "" {
				effTrig = parentBot.TriggerPolicy
			}
			effBotID := d.TargetBotID
			if effBotID == "" {
				effBotID = parentBot.TargetBotID
			}
			if !parentBot.IsUserMode() && d.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist && (effTrig == "" || effTrig == lark.TriggerSelf) {
				smallText(m.LarkChatNoMentionSelfWarn(), p.honey)
			}
			if parentBot.IsUserMode() || (effTrig != "" && effTrig != lark.TriggerSelf) {
				if cr := a.findGlobalRole(effBotID); cr != nil && len(cr.TrustedScripts) > 0 {
					smallText(m.LarkPublicTrustedScriptWarn(), p.honey)
				}
			}

			// 7. 群聊近期上下文（关闭 / 近 10 / 20 / 30 条）
			ui.Column().Style(style.Gap(2)).Children(func() {
				ctxCounts := []int{0, 10, 20, 30}
				effCtx := defaultLarkChatGroupContext(parentBot, *d)
				if d.GroupContextCount != nil {
					effCtx = *d.GroupContextCount
				}
				ctxIdx := larkGroupContextIdx(effCtx)
				settingsRow(m.LarkFieldGroupContext(), func() {
					segmented(&ctxIdx, m.LarkFieldGroupContext(),
						m.LarkGroupContextOff(), m.LarkGroupContextCount(10), m.LarkGroupContextCount(20), m.LarkGroupContextCount(30)).OnChange(func() {
						n := ctxCounts[ctxIdx]
						d.GroupContextCount = &n
						l.chatCtxUserSet = true
						a.markRolesDirty()
					})
				})
				if !parentBot.IsUserMode() && d.EffectiveNoMentionPolicy() == lark.NoMentionAll && !l.chatCtxUserSet && effCtx == 0 {
					mutedText(m.LarkChatGroupContextNoMentionHint())
				}
			})

			if parentBot.IsUserMode() {
				// 个人飞书分身专属配置：私聊直响提示或群聊唤醒范围、出站策略、代发前缀、stop-slop --chat 门禁
				if d.IsP2P() {
					mutedText(m.LarkUserP2PWakeHint())
				} else {
					rtIdx := 1
					switch d.EffectiveReplyTrigger() {
					case lark.UserTriggerMentionOnly:
						rtIdx = 0
					case lark.UserTriggerAll:
						rtIdx = 2
					}
					settingsRow(m.LarkUserReplyTrigger(), func() {
						segmented(&rtIdx, m.LarkUserReplyTrigger(),
							m.LarkUserTriggerMentionOnly(), m.LarkUserTriggerMentionOrReply(), m.LarkUserTriggerAll()).OnChange(func() {
							d.ReplyTrigger = []string{lark.UserTriggerMentionOnly, lark.UserTriggerMentionOrReply, lark.UserTriggerAll}[rtIdx]
							a.markRolesDirty()
						})
					})
				}

				obIdx := 0
				if d.EffectiveOutboundMode() == lark.OutboundAuto {
					obIdx = 1
				}
				settingsRow(m.LarkUserOutboundMode(), func() {
					segmented(&obIdx, m.LarkUserOutboundMode(),
						m.LarkUserOutboundDraft(), m.LarkUserOutboundAuto()).OnChange(func() {
						if obIdx == 1 {
							d.OutboundMode = lark.OutboundAuto
						} else {
							d.OutboundMode = lark.OutboundDraft
						}
						a.markRolesDirty()
					})
				})

				larkLabeledInputRow(m.LarkUserReplyPrefix(), &l.chatPrefixText, m.LarkUserReplyPrefixPlaceholder(), func() {
					v := l.chatPrefixText
					d.ReplyPrefix = &v
					a.markRolesDirty()
				})

				slopOn := d.EffectiveStopSlopEnabled()
				slopSig := ui.NewSignal(slopOn)
				settingsRow(m.LarkUserStopSlop(), func() {
					ui.Switch(slopSig, "").Key("lark-cf-stopslop").Label(m.LarkUserStopSlop()).OnChange(func() {
						v := slopSig.Peek()
						d.StopSlopEnabled = &v
						a.markRolesDirty()
					})
				})
				if d.EffectiveStopSlopEnabled() {
					retryIdx := d.EffectiveStopSlopMaxRetry()
					if retryIdx > 3 {
						retryIdx = 3
					}
					settingsRow(m.LarkUserStopSlopRetry(), func() {
						segmented(&retryIdx, m.LarkUserStopSlopRetry(), "0", "1", "2", "3").OnChange(func() {
							v := retryIdx
							d.StopSlopMaxRetry = &v
							a.markRolesDirty()
						})
					})
				}
			}

		})
	})

	// 底部固定操作栏（保存或选文件夹期间禁止误关，与 Esc/遮罩守卫一致）
	busy := l.saving || l.chatWSPicking
	canSave := strings.TrimSpace(d.ChatID) != "" && !busy
	cancelLabel := m.LarkCancel()
	var onCancel func()
	if !busy {
		onCancel = func() { a.closeLarkChatEditor(); a.markRolesDirty() }
	}
	dialogFooter(cancelLabel, onCancel, func() {
		btn := accentButton(m.LarkSave())
		if !canSave {
			btn.Style(style.Opacity(0.45))
			return
		}
		pressable(btn).OnClick(func() {
			// 路由绑定（Layer 2）统一引用全局角色与目标群聊，不再保存冗余的三态 Agent/Model/Effort/Role/Permission 覆写
			addAllowlistIDs(&d.AllowedUsers, l.chatAllowInput)
			l.chatAllowInput = ""
			addAllowlistIDs(&d.NoMentionAllowlist, l.chatNoMentionInput)
			l.chatNoMentionInput = ""
			out := *d
			out.GroupContextCount = cloneOptInt(d.GroupContextCount)
			if out.GroupContextCount == nil {
				effCtx := defaultLarkChatGroupContext(parentBot, out)
				out.GroupContextCount = &effCtx
			}
			if !parentBot.IsUserMode() && out.TriggerPolicy == "" {
				out.TriggerPolicy = parentBot.TriggerPolicy
				if out.TriggerPolicy == "" {
					out.TriggerPolicy = lark.TriggerSelf
				}
			}
			out.AllowedUsers = append([]string(nil), d.AllowedUsers...)
			out.NoMentionAllowlist = append([]string(nil), d.NoMentionAllowlist...)
			if parentBot.IsUserMode() {
				v := l.chatPrefixText
				out.ReplyPrefix = &v
			} else {
				out.ChatType = ""
			}
			out.Agent, out.Model, out.Effort = "", nil, nil
			if !parentBot.IsUserMode() || out.TargetBotID != "" {
				out.PermissionMode = ""
			}
			a.saveLarkChat(l.chatBotID, out, l.chatEditIsNew)
			a.markRolesDirty()
		})
	})
}

func (a *app) findGlobalRole(id string) *store.Bot {
	if id == "" {
		return nil
	}
	for _, r := range a.availableGlobalRoles() {
		if r.ID == id {
			rc := r
			return &rc
		}
	}
	return nil
}

func (a *app) larkRoleRow(key string, allowInherit, allowNone bool, roleID *string) {
	m := L()
	firstLabel := m.LarkRoleUnbound()
	if allowInherit {
		firstLabel = m.LarkInherit()
	}
	settingsRow(m.LarkBindRole(), func() {
		a.roleSelectButton(roleSelectOpts{
			key:       key,
			curBotID:  *roleID,
			allowNone: allowNone,
			noneLabel: firstLabel,
			onSelect: func(id string) {
				*roleID = id
				a.invalidateRolesWindow()
			},
		})
	})
}

func cloneOptStr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneOptInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// larkAllowlistEditor 渲染用户/机器人白名单编辑区：支持手动粘贴 ID、点击移除已选条目，以及从群近期消息一键勾选同事与外部机器人。
func (a *app) larkAllowlistEditor(key string, items *[]string, input *string, hint, botID, chatID string) {
	_, p := curPalette()
	m := L()
	l := &a.lark
	chatID = strings.TrimSpace(chatID)

	senderByID := map[string]lark.ChatSender{}
	if chatID != "" && l.chatSendersChatID == chatID {
		for _, s := range l.chatSenders {
			senderByID[s.ID] = s
			if s.AltID != "" {
				senderByID[s.AltID] = s
			}
		}
	}

	ui.Column().Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.BorderWidth(hairline), style.BorderColor(p.line)).Children(func() {
		if hint != "" {
			mutedText(hint)
		}
		// 已加入白名单的条目（点击即可移除）
		if len(*items) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, itemID := range append([]string(nil), (*items)...) {
					itemID := itemID
					label := itemID
					if s, ok := senderByID[itemID]; ok && s.Name != "" && s.Name != itemID {
						label = s.Name + " (" + shortChatID(itemID) + ")"
					}
					pressable(compactTintButton(label + " ×")).OnClick(func() {
						toggleAllowlistID(items, itemID)
						a.markRolesDirty()
					})
				}
			})
		}
		// 手动输入 ID + 添加按钮 + 可选「加载群成员」
		addInput := func() {
			addAllowlistIDs(items, *input)
			*input = ""
			a.markRolesDirty()
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Grow(1), style.Shrink(1)).Children(func() {
				fieldInput(input, m.LarkAllowlistPlaceholder()).OnSubmit(addInput)
			})
			pressable(textButton(m.LarkAllowlistAdd())).OnClick(addInput)
			if chatID != "" && botID != "" {
				pressable(textButton(m.LarkAllowlistLoadSenders())).OnClick(func() { a.loadLarkChatSenders(botID, chatID); a.markRolesDirty() })
			}
		})
		// 群成员与机器人候选列表（同高紧凑胶囊，选中高亮）
		if chatID != "" && l.chatSendersChatID == chatID {
			switch {
			case l.chatSendersLoading:
				mutedText(m.LarkAllowlistLoadingSenders())
			case l.chatSendersErr != "":
				smallText(l.chatSendersErr, style.Palette.Danger)
			case l.chatSendersLoaded && len(l.chatSenders) == 0:
				mutedText(m.LarkAllowlistNoSenders())
			case len(l.chatSenders) > 0:
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, sender := range l.chatSenders {
						sender := sender
						selected := slices.Contains(*items, sender.ID) || (sender.AltID != "" && slices.Contains(*items, sender.AltID))
						label := sender.Name
						if label == "" {
							label = shortChatID(sender.ID)
						}
						if sender.SenderType == "app" || sender.SenderType == "bot" || strings.HasPrefix(sender.ID, "cli_") {
							label += " · " + m.LarkAllowlistBotTag()
						}
						if selected {
							pressable(compactTintButton("✓ " + label)).OnClick(func() {
								if slices.Contains(*items, sender.ID) {
									toggleAllowlistID(items, sender.ID)
								}
								if sender.AltID != "" && slices.Contains(*items, sender.AltID) {
									toggleAllowlistID(items, sender.AltID)
								}
								a.markRolesDirty()
							})
						} else {
							pressable(compactButton(label)).OnClick(func() { toggleAllowlistID(items, sender.ID); a.markRolesDirty() })
						}
					}
				})
			}
		}
	})
}

func addAllowlistIDs(items *[]string, raw string) {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || unicode.IsSpace(r)
	})
	for _, id := range parts {
		id = strings.TrimSpace(id)
		if id == "" || slices.Contains(*items, id) {
			continue
		}
		*items = append(*items, id)
	}
}

func toggleAllowlistID(items *[]string, id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if idx := slices.Index(*items, id); idx >= 0 {
		*items = slices.Delete(*items, idx, idx+1)
		return
	}
	*items = append(*items, id)
}

// larkAgentModelRow 将「默认 Agent」与「模型 / 思考深度」合并为单项统一选择器（复用 agentModelPicker）；
// 群分身未固定 Agent 时额外保留「继承默认 / 使用 Agent 默认」两态选择，防止父级换 Agent 后模型串扰。
func (a *app) larkAgentModelRow(

	keyPrefix string,
	agents []string,
	parentAgent, parentModel, parentEffort string,
	isChat bool,
	agentVal *string,
	modelMode *int, modelText *string, modelDirty *bool,
	effortMode *int, effortText *string, effortDirty *bool,
) {
	m := L()
	curAgent := *agentVal
	normAgent := agent.NormalizeName(curAgent)
	canInherit := isChat && (curAgent == "" || normAgent == agent.NormalizeName(parentAgent))
	modelInh := canInherit && *modelMode == 0
	effortInh := canInherit && *effortMode == 0

	curPref := agentLaunchPref{}
	if !modelInh && *modelMode >= 2 {
		curPref.Model = strings.TrimSpace(*modelText)
	}
	if !effortInh && *effortMode >= 2 {
		curPref.Effort = strings.TrimSpace(*effortText)
	}

	// 检查继承父级档位或既有显式档位是否与当前选中模型冲突
	var warn string
	if curAgent != "" && agentCanConfigureModel(normAgent) {
		list := a.modelCatalogs[normAgent]
		capPref := curPref
		if modelInh && strings.TrimSpace(parentModel) != "" {
			capPref.Model = parentModelLookup(normAgent, parentModel)
		}
		_, capOpt, availEfforts, _ := effectiveLaunchCap(normAgent, list, capPref)
		inheritedConflict := canInherit && effortInh && parentEffort != "" &&
			capOpt != nil && !slices.ContainsFunc(availEfforts, func(e string) bool { return strings.EqualFold(e, parentEffort) })
		staleExplicit := !effortInh && curPref.Effort != "" &&
			capOpt != nil && !slices.ContainsFunc(availEfforts, func(e string) bool { return strings.EqualFold(e, curPref.Effort) })
		if inheritedConflict || (len(availEfforts) == 0 && staleExplicit) {
			warn = m.LarkEffortNotSupported()
		}
	}

	ui.Column().Style(style.Gap(2)).Children(func() {
		settingsRow(m.LarkFieldAgent(), func() {
			a.agentModelPicker(agentModelPickerOpts{
				key:           keyPrefix + "-agent-model",
				label:         m.LarkFieldAgent(),
				choices:       agents,
				curAgent:      curAgent,
				curPref:       curPref,
				hideFast:      true,
				allowInherit:  isChat,
				modelInherit:  modelInh,
				effortInherit: effortInh,
				parentAgent:   parentAgent,
				parentModel:   parentModel,
				parentEffort:  parentEffort,
				onDirty:       a.markRolesDirty,
				onSelect: func(nextAgent string, nextPref agentLaunchPref, nextModelInh, nextEffortInh, modelChanged, effortChanged bool) {
					nextNorm := agent.NormalizeName(nextAgent)
					nextCanInh := isChat && (nextAgent == "" || nextNorm == agent.NormalizeName(parentAgent))
					*agentVal = nextAgent
					if modelChanged {
						*modelDirty = true
						switch {
						case nextCanInh && nextModelInh:
							*modelMode = 0
							*modelText = ""
						case strings.TrimSpace(nextPref.Model) == "":
							*modelMode = 1
							*modelText = ""
						default:
							*modelMode = 2
							*modelText = strings.TrimSpace(nextPref.Model)
						}
					}
					if effortChanged {
						*effortDirty = true
						switch {
						case nextCanInh && nextEffortInh:
							*effortMode = 0
							*effortText = ""
						case strings.TrimSpace(nextPref.Effort) == "":
							*effortMode = 1
							*effortText = ""
						default:
							*effortMode = 2
							*effortText = strings.TrimSpace(nextPref.Effort)
						}
					}
					if nextNorm != "" {
						a.ensureAgentModels(nextNorm, false)
					}
					a.markRolesDirty()
				},
			})
		})
		if warn != "" {
			smallText(warn, style.Palette.Danger)
		}
	})

	if isChat && *agentVal == "" {
		a.larkInheritedModelFields(keyPrefix, modelMode, modelText, modelDirty, effortMode, effortText, effortDirty)
	}
}

// larkInheritedModelFields 在群分身未固定 Agent 时展示模型/档位的两态开关（继承默认 / 使用 Agent 默认），
// 防止父级换 Agent 后模型串扰。
func (a *app) larkInheritedModelFields(
	keyPrefix string,
	modelMode *int, modelText *string, modelDirty *bool,
	effortMode *int, effortText *string, effortDirty *bool,
) {
	m := L()
	labels := []string{m.LarkInherit(), m.LarkModelAgentDefault()}
	inheritRow := func(label, key string, mode *int, text *string, dirty *bool) {
		sel := labels[0]
		if *mode == 1 {
			sel = labels[1]
		}
		settingsRow(label, func() {
			sig := ui.NewSignal(sel)
			ui.Select(sig, labels).Key(key).OnChange(func() {
				if sig.Peek() == labels[1] {
					*mode = 1
				} else {
					*mode = 0
				}
				*text, *dirty = "", true
				a.markRolesDirty()
			})
		})
	}
	inheritRow(m.LarkFieldModel(), keyPrefix+"-model", modelMode, modelText, modelDirty)
	ui.Column().Style(style.Gap(2)).Children(func() {
		inheritRow(m.LarkFieldEffort(), keyPrefix+"-effort", effortMode, effortText, effortDirty)
		mutedText(m.LarkModelPinAgentHint())
	})
}

type larkPickTarget uint8

const (
	larkPickBot larkPickTarget = iota
	larkPickChat
	larkPickTask
)

type larkPickToken struct {
	target  larkPickTarget
	editGen uint64
	pickSeq uint64
}

func (a *app) larkWorkspaceRow(key string, allowInherit bool, wsID *string, picking bool, wsErr string, onPick func()) {
	m := L()
	choices := a.workspaceChoices(m, a.workspaces)
	for i := range choices {
		choices[i].value = choices[i].id
	}
	if allowInherit {
		choices = slices.Insert(choices, 0, workspaceChoice{title: m.LarkInherit()})
	}
	selected := *wsID
	if len(choices) > 0 && !slices.ContainsFunc(choices, func(item workspaceChoice) bool { return item.value == selected }) {
		selected = choices[0].value
	}
	r := a.request()
	canPick := r.canWrite() && !a.remoteHost()
	ui.Column().Style(style.Gap(2)).Children(func() {
		settingsRow(m.LarkFieldWorkspace(), func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				if len(choices) > 0 {
					chooseWorkspaceTitle(&selected, choices, func() {
						*wsID = selected
						a.markRolesDirty()
					})
				}
				if canPick && onPick != nil {
					pressable(textButton(m.LarkChooseFolder())).Disabled(picking).OnClick(func() {
						if !picking {
							onPick()
							a.markRolesDirty()
						}
					})
				}
			})
		})
		if wsErr != "" {
			smallText(wsErr, style.Palette.Danger)
		}
	})
}

func (a *app) larkPickActive(tok larkPickToken) bool {
	l := &a.lark
	switch tok.target {
	case larkPickBot:
		return l.editing && l.botEditGen == tok.editGen && l.botWSPickSeq == tok.pickSeq
	case larkPickChat:
		return l.chatEditing && l.chatEditGen == tok.editGen && l.chatWSPickSeq == tok.pickSeq
	case larkPickTask:
		return l.taskEditBotID != "" && l.taskEditGen == tok.editGen && l.taskWSPickSeq == tok.pickSeq
	default:
		return false
	}
}

func (a *app) beginLarkPick(target larkPickTarget) (larkPickToken, bool) {
	l := &a.lark
	switch target {
	case larkPickBot:
		if !l.editing || l.botWSPicking {
			return larkPickToken{}, false
		}
		l.botWSPickSeq++
		l.botWSPicking = true
		l.botWSErr = ""
		return larkPickToken{target: target, editGen: l.botEditGen, pickSeq: l.botWSPickSeq}, true
	case larkPickChat:
		if !l.chatEditing || l.chatWSPicking {
			return larkPickToken{}, false
		}
		l.chatWSPickSeq++
		l.chatWSPicking = true
		l.chatWSErr = ""
		return larkPickToken{target: target, editGen: l.chatEditGen, pickSeq: l.chatWSPickSeq}, true
	case larkPickTask:
		if l.taskEditBotID == "" || l.taskWSPicking {
			return larkPickToken{}, false
		}
		l.taskWSPickSeq++
		l.taskWSPicking = true
		l.taskWSErr = ""
		return larkPickToken{target: target, editGen: l.taskEditGen, pickSeq: l.taskWSPickSeq}, true
	default:
		return larkPickToken{}, false
	}
}

func (a *app) finishLarkPick(tok larkPickToken, wsID string, errMsg string) {
	if !a.larkPickActive(tok) {
		return
	}
	l := &a.lark
	switch tok.target {
	case larkPickBot:
		l.botWSPicking = false
		l.botWSErr = errMsg
		if wsID != "" {
			l.draft.WorkspaceID = wsID
		}
	case larkPickChat:
		l.chatWSPicking = false
		l.chatWSErr = errMsg
		if wsID != "" {
			l.chatDraft.WorkspaceID = wsID
		}
	case larkPickTask:
		l.taskWSPicking = false
		l.taskWSErr = errMsg
		if wsID != "" {
			l.taskDraft.WorkspaceID = wsID
		}
	}
}

func (a *app) pickLarkWorkspaceFolder(m locales.Messages, target larkPickTarget) {
	r := a.request()
	if !r.canWrite() || !r.canChooseLocalDirectory() || a.dialogOpen {
		return
	}
	tok, ok := a.beginLarkPick(target)
	if !ok {
		return
	}
	var dialogErr error
	a.inDialog(func() []string {
		paths, err := openDialog(mygo.OpenDialogOptions{
			Parent:      a.rolesDialogParent(),
			Title:       m.LarkChooseFolderTitle(),
			ButtonLabel: m.ChatChooseButton(),
			Directory:   true,
		})
		dialogErr = err
		return paths
	}, func(paths []string) {
		if !r.current() || !a.larkPickActive(tok) {
			return
		}
		if dialogErr != nil {
			a.finishLarkPick(tok, "", errtext.Text(dialogErr))
			return
		}
		if len(paths) == 0 {
			a.finishLarkPick(tok, "", "")
			return
		}
		if !r.canWrite() {
			a.finishLarkPick(tok, "", "")
			return
		}
		a.startLarkWorkspaceForDir(r, tok, paths[0])
	})
}

// startLarkWorkspaceForDir 在界面线程校验路径与已有工作区；原样保留路径传给 daemon，不裁剪尾随空格或 link/..。
func (a *app) startLarkWorkspaceForDir(r appRequest, tok larkPickToken, dir string) {
	if !r.current() || r.client == nil || !a.larkPickActive(tok) {
		return
	}
	if dir == "" || !filepath.IsAbs(dir) {
		a.finishLarkPick(tok, "", "")
		return
	}
	if w, ok := findWorkspaceByDir(a.workspaces, dir); ok {
		a.finishLarkPick(tok, w.ID, "")
		return
	}
	projectNames := make([]string, 0, len(a.projects))
	for _, p := range a.projects {
		projectNames = append(projectNames, p.Name)
	}
	go r.ensureLarkWorkspaceForDir(tok, dir, projectNames)
}

func (r appRequest) ensureLarkWorkspaceForDir(tok larkPickToken, dir string, projectNames []string) {
	a := r.app
	if !r.current() || r.client == nil {
		return
	}
	var added struct {
		ID string `json:"id"`
	}
	tried := make(map[string]bool, len(projectNames)+4)
	for _, n := range projectNames {
		tried[strings.ToLower(n)] = true
	}
	// 首次不传 name，由 daemon 按原始目录名校验与登记；遇重名或非法字符再换候选名做有限次重试。
	err := r.callProjectAddForLark(dir, "", &added)
	if err != nil && isProjectNameErr(err) {
		tried[strings.ToLower(filepath.Base(dir))] = true
		for range 3 {
			cand := nextLarkProjectName(dir, tried)
			tried[strings.ToLower(cand)] = true
			err = r.callProjectAddForLark(dir, cand, &added)
			if err == nil || !isProjectNameErr(err) {
				break
			}
		}
	}
	if err != nil && !isProjectAlreadyAddedErr(err) {
		r.update(func() {
			a.finishLarkPick(tok, "", errtext.Text(err))
		})
		return
	}

	// 单独查询最新 workspace.list，不依赖整轮 refresh（避免 task.list 等无关 RPC 失败丢失自动选中）。
	ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
	var fresh []workspace
	listErr := r.invoke(ctx, "workspace.list", nil, &fresh)
	cancel()
	if listErr != nil {
		r.update(func() {
			a.finishLarkPick(tok, "", errtext.Text(listErr))
		})
		return
	}
	ws, ok := findWorkspaceForAddedProject(fresh, added.ID, dir)
	if !ok {
		r.update(func() {
			a.finishLarkPick(tok, "", errtext.Text(errors.New("workspace not found after adding project")))
		})
		return
	}
	r.update(func() {
		if !slices.ContainsFunc(a.workspaces, func(cur workspace) bool { return cur.ID == ws.ID }) {
			a.workspaces = append(a.workspaces, ws)
		}
		a.finishLarkPick(tok, ws.ID, "")
	})
	go r.refresh()
}

func (r appRequest) callProjectAddForLark(path, name string, out any) error {
	params := map[string]any{"path": path}
	if name != "" {
		params["name"] = name
	}
	ctx, cancel := context.WithTimeout(r.app.windowContext(), 10*time.Second)
	defer cancel()
	return r.invoke(ctx, "project.add", params, out)
}

func findWorkspaceForAddedProject(list []workspace, projectID, dir string) (workspace, bool) {
	if projectID != "" {
		for _, w := range list {
			if w.ProjectID == projectID && w.Kind == "main" {
				return w, true
			}
		}
		for _, w := range list {
			if w.ProjectID == projectID {
				return w, true
			}
		}
	}
	return findWorkspaceByDir(list, dir)
}

func findWorkspaceByDir(list []workspace, dir string) (workspace, bool) {
	var fallback workspace
	var foundFallback bool
	for _, w := range list {
		if !sameLocalDir(w.Path, dir) {
			continue
		}
		if w.Kind == "main" {
			return w, true
		}
		if !foundFallback {
			fallback = w
			foundFallback = true
		}
	}
	return fallback, foundFallback
}

// sameLocalDir 通过文件系统目录身份比对本机路径，涵盖软链接、大小写不敏感卷与带尾随空格的目录名。
func sameLocalDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(fa, fb)
	}
	return a == b
}

func isProjectAlreadyAddedErr(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
		return false
	}
	return strings.HasPrefix(re.Message, "project ") && strings.Contains(re.Message, " already added as ")
}

func isProjectNameErr(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	if re.Code == rpc.CodeConflict {
		return strings.HasPrefix(re.Message, "project name ") && strings.HasSuffix(re.Message, " already used")
	}
	if re.Code == rpc.CodeBadRequest {
		return re.Message == "name required" ||
			strings.HasPrefix(re.Message, "invalid name ") ||
			strings.HasSuffix(re.Message, " must not contain spaces")
	}
	return false
}

func sanitizeProjectName(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.TrimSpace(raw) {
		bad := unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|~^`, r)
		if bad {
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
			continue
		}
		b.WriteRune(r)
		lastDash = false
	}
	s := strings.Trim(b.String(), "-")
	if s == "" || s == "." || s == ".." {
		return "folder"
	}
	return s
}

func nextLarkProjectName(dir string, tried map[string]bool) string {
	base := sanitizeProjectName(filepath.Base(dir))
	if !tried[strings.ToLower(base)] {
		return base
	}
	if parent := sanitizeProjectName(filepath.Base(filepath.Dir(dir))); parent != "" && parent != "folder" && parent != base {
		cand := parent + "-" + base
		if !tried[strings.ToLower(cand)] {
			return cand
		}
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !tried[strings.ToLower(cand)] {
			return cand
		}
	}
}
