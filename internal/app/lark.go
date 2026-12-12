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
	chatRoleMode        int  // 0=继承默认 | 1=自定义 | 2=无角色
	chatRoleText        string
	chatSearch          string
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
		var profOut struct {
			OwnerOpenID string             `json:"ownerOpenId"`
			Profiles    []lark.ProfileInfo `json:"profiles"`
		}
		_ = a.c.Call(ctx, "lark.profiles", nil, &profOut)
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
			if a.lark.owner == "" {
				a.lark.owner = profOut.OwnerOpenID
			}
			a.lark.bots = listOut.Bots
			a.lark.statuses = map[string]lark.BotStatus{}
			for _, st := range listOut.Statuses {
				a.lark.statuses[st.ID] = st
			}
			a.lark.profiles = profOut.Profiles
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
	// 兼容旧配置：agy 带档位后缀的完整 ID 仅用于展示拆分为基础模型与档位，未改模型时不改写原值
	if l.draft.Agent == "antigravity" && dispModel != "" && dispEffort == "" {
		if base, ef, ok := agent.SplitAntigravityModelEffort(dispModel); ok {
			dispModel = base
			dispEffort = ef
		}
	}
	if dispModel == "" {
		l.botModelMode = 1
		l.botModelText = ""
	} else {
		l.botModelMode = 2
		l.botModelText = dispModel
	}
	if dispEffort == "" {
		l.botEffortMode = 1
		l.botEffortText = ""
	} else {
		l.botEffortMode = 2
		l.botEffortText = dispEffort
	}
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
	l.chatWSPickSeq++
	l.chatWSPicking = false
	l.chatWSErr = ""
	a.invalidateRolesWindow()
}

func (a *app) openLarkChatEditor(botID string, ov lark.ChatOverride, isNew bool) {
	l := &a.lark
	a.closeLarkBotEditor()
	l.chatEditGen++
	l.chatWSPickSeq++
	l.chatWSPicking = false
	l.chatWSErr = ""
	l.chatEditing = true
	l.chatEditOriginTab = a.rolesWin.tab
	l.chatEditOriginBotID = a.rolesWin.selectedBotID
	l.chatEditIsNew = isNew
	l.chatBotID = botID
	l.chatDraft = lark.NormalizeChatOverride(ov)
	l.chatOrigModel = cloneOptStr(l.chatDraft.Model)
	l.chatOrigEffort = cloneOptStr(l.chatDraft.Effort)
	l.chatModelDirty = false
	l.chatEffortDirty = false
	l.chatSplitSuffix = false
	l.chatAllowInput = ""
	l.chatNoMentionInput = ""
	if l.chatSendersBotID != botID || l.chatSendersChatID != l.chatDraft.ChatID {
		l.chatSendersReqID++
		l.chatSendersLoading = false
		l.chatSendersLoaded = false
		l.chatSendersErr = ""
		l.chatSenders = nil
		l.chatSendersBotID = ""
		l.chatSendersChatID = ""
	}
	if l.chatDraft.ChatID != "" && (l.chatDraft.TriggerPolicy == lark.TriggerAllowlist || l.chatDraft.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist) {
		a.loadLarkChatSenders(botID, l.chatDraft.ChatID)
	}
	var parentAgent string
	for _, b := range l.bots {
		if b.ID == botID {
			parentAgent = b.Agent
			break
		}
	}
	effAgent := l.chatDraft.Agent
	if effAgent == "" {
		effAgent = parentAgent
	}
	dispModelPtr := cloneOptStr(l.chatDraft.Model)
	dispEffortPtr := cloneOptStr(l.chatDraft.Effort)
	// 兼容旧配置：agy 带档位后缀的完整 ID 仅用于展示拆分，未改模型时不改写原三态
	if l.chatDraft.Agent == "antigravity" && dispModelPtr != nil && *dispModelPtr != "" &&
		(dispEffortPtr == nil || *dispEffortPtr == "") {
		if base, ef, ok := agent.SplitAntigravityModelEffort(*dispModelPtr); ok {
			dispModelPtr = &base
			dispEffortPtr = &ef
			l.chatSplitSuffix = true
		}
	}
	if dispModelPtr == nil {
		if l.chatDraft.Agent != "" && l.chatDraft.Agent != parentAgent {
			l.chatModelMode = 1
		} else {
			l.chatModelMode = 0
		}
		l.chatModelText = ""
	} else if *dispModelPtr == "" {
		l.chatModelMode = 1
		l.chatModelText = ""
	} else {
		l.chatModelMode = 2
		l.chatModelText = *dispModelPtr
	}
	if dispEffortPtr == nil {
		if l.chatDraft.Agent != "" && l.chatDraft.Agent != parentAgent {
			l.chatEffortMode = 1
		} else {
			l.chatEffortMode = 0
		}
		l.chatEffortText = ""
	} else if *dispEffortPtr == "" {
		l.chatEffortMode = 1
		l.chatEffortText = ""
	} else {
		l.chatEffortMode = 2
		l.chatEffortText = *dispEffortPtr
	}
	l.chatNameAuto = isNew && strings.TrimSpace(ov.Name) == ""
	l.chatSearch = ""
	l.chatShowManual = !isNew
	if l.chatDraft.Role == nil {
		l.chatRoleMode = 0
		l.chatRoleText = ""
	} else if *l.chatDraft.Role == "" {
		l.chatRoleMode = 2
		l.chatRoleText = ""
	} else {
		l.chatRoleMode = 1
		l.chatRoleText = *l.chatDraft.Role
	}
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

func (a *app) toggleLarkBot(id string, on bool) {
	if a.c == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var saved lark.BotConfig
		err := a.c.Call(ctx, "lark.bots.toggle", map[string]any{"id": id, "enabled": on}, &saved)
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

func (a *app) deleteLarkBot(id string) {
	if a.c == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out map[string]bool
		err := a.c.Call(ctx, "lark.bots.delete", map[string]any{"id": id}, &out)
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

func (a *app) larkBotEditor() {
	c := ui.Current()
	m := L()
	d := &a.lark.draft
	title := m.LarkAddBot()
	if d.ID != "" {
		title = m.LarkEditBot()
	}
	settingsCard(title, "", func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(m.LarkFieldName()).Style(style.FontSize(fsBody), style.NoShrink(true))
			ui.Spacer()
			// TODO(mygo 1.0): fieldInputSized no longer takes a context: give the key to the element it makes with .Key
			fieldInputSized(&d.Name, m.LarkFieldName(), sz(280), sz(120))
		})
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(m.LarkFieldProfile()).Style(style.FontSize(fsBody), style.NoShrink(true))
			ui.Spacer()
			// TODO(mygo 1.0): fieldInputSized no longer takes a context: give the key to the element it makes with .Key
			fieldInputSized(&d.Profile, m.LarkFieldProfile(), sz(280), sz(120))
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(a.lark.profiles) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, p := range a.lark.profiles {
					prof := p
					// TODO(mygo 1.0): this handler changes d.Profile, d.Name, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(prof.Name)).OnClick(func() {
						d.Profile = prof.Name
						if strings.TrimSpace(d.Name) == "" {
							d.Name = prof.Name
						}
					})
				}
			})
		}
		a.larkWorkspaceRow("lark-f-ws", false, &d.WorkspaceID, a.lark.botWSPicking, a.lark.botWSErr, func() {
			a.pickLarkWorkspaceFolder(m, larkPickBot)
		})
		a.larkRoleRow("lark-f-roleid", false, &d.TargetBotID)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.TargetBotID != "" {
			ui.Text(m.LarkRoleManagedHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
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
				// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
				if segmented(&permIdx, m.LarkFieldPermission(), m.SettingsPermissionAsk(), m.SettingsPermissionSkip()) {
					if permIdx == 1 {
						d.PermissionMode = lark.PermSkip
					} else {
						d.PermissionMode = lark.PermAsk
					}
				}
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
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&trigIdx, m.LarkFieldTrigger(), m.LarkTriggerSelf(), m.LarkTriggerAllowlist(), m.LarkTriggerGroup()) {
				switch trigIdx {
				case 1:
					d.TriggerPolicy = lark.TriggerAllowlist
				case 2:
					d.TriggerPolicy = lark.TriggerGroup
				default:
					d.TriggerPolicy = lark.TriggerSelf
				}
			}
		})
		if d.TriggerPolicy == lark.TriggerAllowlist {
			a.larkAllowlistEditor("lark-f-allow", &d.AllowedUsers, &a.lark.botAllowInput, m.LarkAllowlistOwnerHint(), d.ID, "")
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.TriggerPolicy != "" && d.TriggerPolicy != lark.TriggerSelf {
			if br := a.findGlobalRole(d.TargetBotID); br != nil && len(br.TrustedScripts) > 0 {
				// TODO(mygo 1.0): .TextColor(colors(c.Theme()).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.LarkPublicTrustedScriptWarn()).Style(style.FontSize(fsSmall), style.TextColor(colors(c.Theme()).honey))
			}
		}
		ctxCounts := []int{0, 10, 20, 30}
		ctxIdx := 0
		switch {
		case d.GroupContextCount >= 25:
			ctxIdx = 3
		case d.GroupContextCount >= 15:
			ctxIdx = 2
		case d.GroupContextCount > 0:
			ctxIdx = 1
		}
		settingsRow(m.LarkFieldGroupContext(), func() {
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&ctxIdx, m.LarkFieldGroupContext(),
				m.LarkGroupContextOff(), m.LarkGroupContextCount(10), m.LarkGroupContextCount(20), m.LarkGroupContextCount(30)) {
				d.GroupContextCount = ctxCounts[ctxIdx]
			}
		})

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.TargetBotID == "" {
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(m.LarkFieldRole()).Style(style.FontSize(fsBody), style.NoShrink(true))
					ui.Text(m.LarkFieldRoleHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Shrink(1))
					ui.Spacer()
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if strings.TrimSpace(d.Role) != "" && pressable(textButton(m.LarkClear())).Clicked() {
						d.Role = ""
					}
				})
				// TODO(mygo 1.0): fieldArea no longer takes a context: give the key to the element it makes with .Key
				fieldArea(&d.Role, m.LarkFieldRolePlaceholder(), sz(104))
			})
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Spacer()
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.LarkCancel())).OnClick(func() {
				a.closeLarkBotEditor()
			})
			valid := strings.TrimSpace(d.Profile) != ""
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if valid && !a.lark.saving && !a.lark.botWSPicking && pressable(accentButton(m.LarkSave())).Clicked() {
				addAllowlistIDs(&d.AllowedUsers, a.lark.botAllowInput)
				a.lark.botAllowInput = ""
				out := *d
				out.AllowedUsers = append([]string(nil), d.AllowedUsers...)
				if !a.lark.botModelDirty && !a.lark.botEffortDirty {
					out.Model = a.lark.botOrigModel
					out.Effort = a.lark.botOrigEffort
				} else {
					if a.lark.botModelMode == 1 {
						out.Model = ""
					} else {
						out.Model = strings.TrimSpace(a.lark.botModelText)
					}
					if a.lark.botEffortMode == 1 {
						out.Effort = ""
					} else {
						out.Effort = strings.ToLower(strings.TrimSpace(a.lark.botEffortText))
					}
				}
				a.saveLarkBot(out)
			}
		})
	})
}

func (a *app) larkChatEditor() {
	c := ui.Current()
	t, m := c.Theme(), L()
	l := &a.lark
	d := &l.chatDraft
	title := m.LarkAddChat()
	if !l.chatEditIsNew {
		title = m.LarkEditChat()
	}
	var parentBot lark.BotConfig
	for _, b := range l.bots {
		if b.ID == l.chatBotID {
			parentBot = b
			break
		}
	}

	_ = parentBot
	settingsCard(title, "", func() {
		// 1. 已加入飞书群一键选择器（免手抄 Chat ID）
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if l.chatEditIsNew {
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(m.LarkChatPickLabel()).Style(style.FontSize(fsBody), style.NoShrink(true))
					ui.Spacer()
					// TODO(mygo 1.0): this handler changes l.chatShowManual, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(m.LarkChatManualToggle())).OnClick(func() {
						l.chatShowManual = !l.chatShowManual
					})
				})
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Grow(1), style.Shrink(1)).Children(func() {
						// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
						fieldInput(&l.chatSearch, m.LarkChatSearchPlaceholder()).OnSubmit(func() {
							a.loadLarkBotChats(l.chatBotID)
						})
					})
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(m.LarkChatSearchButton())).OnClick(func() {
						a.loadLarkBotChats(l.chatBotID)
					})
				})
				switch {
				case l.chatListLoading:
					ui.Text(m.LarkChatLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				case l.chatListErr != "":
					ui.Text(l.chatListErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				case len(l.chatList) == 0:
					ui.Text(m.LarkChatNoneJoined()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				default:
					// 统计同名群，遇重名时自动附短 ID 消歧
					nameCount := map[string]int{}
					for _, ch := range l.chatList {
						nameCount[ch.Name]++
					}
					query := strings.ToLower(strings.TrimSpace(l.chatSearch))
					ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
						for _, ch := range l.chatList {
							item := ch
							if query != "" && !strings.Contains(strings.ToLower(item.Name), query) && !strings.Contains(strings.ToLower(item.ChatID), query) {
								continue
							}
							label := item.Name
							if nameCount[item.Name] > 1 {
								label = item.Name + " (" + shortChatID(item.ChatID) + ")"
							}
							selected := d.ChatID == item.ChatID
							var btn ui.Element
							if selected {
								// TODO(mygo 1.0): compactTintButton no longer takes a context: give the key to the element it makes with .Key
								btn = compactTintButton(label)
							} else {
								// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
								btn = compactButton(label)
							}
							// TODO(mygo 1.0): this handler changes d.ChatID, d.Name, l.chatNameAuto, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
							pressable(btn).OnClick(func() {
								prevID := d.ChatID
								d.ChatID = item.ChatID
								if l.chatNameAuto || strings.TrimSpace(d.Name) == "" {
									d.Name = item.Name
									l.chatNameAuto = true
								}
								if prevID != item.ChatID && (d.TriggerPolicy == lark.TriggerAllowlist || d.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist) {
									a.loadLarkChatSenders(l.chatBotID, item.ChatID)
								}
							})
						}
					})
					if l.chatListHasMore {
						ui.Text(m.LarkChatHasMore()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					}
				}
			})
		}

		// 手动输入 Chat ID（新建时默认折叠兜底，编辑时只读/可见）
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if l.chatShowManual || !l.chatEditIsNew {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(m.LarkChatIDLabel()).Style(style.FontSize(fsBody), style.NoShrink(true))
				ui.Spacer()
				if l.chatEditIsNew {
					// TODO(mygo 1.0): fieldInputSized no longer takes a context: give the key to the element it makes with .Key
					fieldInputSized(&d.ChatID, "oc_…", sz(280), sz(120))
				} else {
					ui.Text(d.ChatID).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
				}
			})
		}

		// 2. 群分身显示名
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(m.LarkFieldName()).Style(style.FontSize(fsBody), style.NoShrink(true))
			ui.Spacer()
			beforeName := d.Name
			// TODO(mygo 1.0): fieldInputSized no longer takes a context: give the key to the element it makes with .Key
			fieldInputSized(&d.Name, m.LarkChatNamePlaceholder(), sz(280), sz(120))
			if d.Name != beforeName {
				l.chatNameAuto = strings.TrimSpace(d.Name) == ""
			}
		})

		// 3. 绑定接待机器人（继承默认机器人或选定全局机器人）
		a.larkRoleRow("lark-cf-roleid", true, &d.TargetBotID)

		// 4. 工作区（首项继承默认，按索引映射 ID 避免同名工作区覆盖）
		a.larkWorkspaceRow("lark-cf-ws", true, &d.WorkspaceID, l.chatWSPicking, l.chatWSErr, func() {
			a.pickLarkWorkspaceFolder(m, larkPickChat)
		})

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
				// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
				if segmented(&nmIdx, m.LarkChatNoMention(),
					m.LarkGroupContextOff(), m.LarkChatNoMentionAll(), m.LarkChatNoMentionAllowlist()) {
					switch nmIdx {
					case 1:
						d.NoMention = true
						d.NoMentionPolicy = lark.NoMentionAll
					case 2:
						d.NoMention = true
						d.NoMentionPolicy = lark.NoMentionAllowlist
						if strings.TrimSpace(d.ChatID) != "" && (l.chatSendersChatID != strings.TrimSpace(d.ChatID) || !l.chatSendersLoaded) && !l.chatSendersLoading {
							a.loadLarkChatSenders(l.chatBotID, d.ChatID)
						}
					default:
						d.NoMention = false
						d.NoMentionPolicy = lark.NoMentionOff
					}
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if d.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist {
				ui.Text(m.LarkChatNoMentionAllowlistHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				a.larkAllowlistEditor("lark-cf-nm-allow", &d.NoMentionAllowlist, &l.chatNoMentionInput, m.LarkAllowlistOwnerHint(), l.chatBotID, d.ChatID)
			} else {
				ui.Text(m.LarkChatNoMentionHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			}
		})

		// 6. 触发权限（继承 / 仅自己 / 白名单 / 全群可用）
		ui.Column().Style(style.Gap(6)).Children(func() {
			trigIdx := 0
			switch d.TriggerPolicy {
			case lark.TriggerSelf:
				trigIdx = 1
			case lark.TriggerAllowlist:
				trigIdx = 2
			case lark.TriggerGroup:
				trigIdx = 3
			}
			settingsRow(m.LarkFieldTrigger(), func() {
				// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
				if segmented(&trigIdx, m.LarkFieldTrigger(),
					m.LarkInherit(), m.LarkTriggerSelf(), m.LarkTriggerAllowlist(), m.LarkTriggerGroup()) {
					switch trigIdx {
					case 1:
						d.TriggerPolicy = lark.TriggerSelf
					case 2:
						d.TriggerPolicy = lark.TriggerAllowlist
						if strings.TrimSpace(d.ChatID) != "" && (l.chatSendersChatID != strings.TrimSpace(d.ChatID) || !l.chatSendersLoaded) && !l.chatSendersLoading {
							a.loadLarkChatSenders(l.chatBotID, d.ChatID)
						}
					case 3:
						d.TriggerPolicy = lark.TriggerGroup
					default:
						d.TriggerPolicy = ""
					}
				}
			})
			if d.TriggerPolicy == lark.TriggerAllowlist {
				a.larkAllowlistEditor("lark-cf-trig-allow", &d.AllowedUsers, &l.chatAllowInput, m.LarkAllowlistInheritHint(), l.chatBotID, d.ChatID)
			}
		})
		effTrig := d.TriggerPolicy
		if effTrig == "" {
			effTrig = parentBot.TriggerPolicy
		}
		effBotID := d.TargetBotID
		if effBotID == "" {
			effBotID = parentBot.TargetBotID
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist && (effTrig == "" || effTrig == lark.TriggerSelf) {
			// TODO(mygo 1.0): .TextColor(colors(c.Theme()).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.LarkChatNoMentionSelfWarn()).Style(style.FontSize(fsSmall), style.TextColor(colors(c.Theme()).honey))
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if effTrig != "" && effTrig != lark.TriggerSelf {
			if cr := a.findGlobalRole(effBotID); cr != nil && len(cr.TrustedScripts) > 0 {
				// TODO(mygo 1.0): .TextColor(colors(c.Theme()).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.LarkPublicTrustedScriptWarn()).Style(style.FontSize(fsSmall), style.TextColor(colors(c.Theme()).honey))
			}
		}

		// 7. 群聊近期上下文（继承默认 / 关闭 / 近 10 / 20 / 30 条）
		ui.Column().Style(style.Gap(2)).Children(func() {
			ctxCounts := []int{0, 10, 20, 30}
			ctxIdx := 0
			if d.GroupContextCount != nil {
				n := *d.GroupContextCount
				switch {
				case n >= 25:
					ctxIdx = 4
				case n >= 15:
					ctxIdx = 3
				case n > 0:
					ctxIdx = 2
				default:
					ctxIdx = 1
				}
			}
			settingsRow(m.LarkFieldGroupContext(), func() {
				// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
				if segmented(&ctxIdx, m.LarkFieldGroupContext(),
					m.LarkInherit(), m.LarkGroupContextOff(), m.LarkGroupContextCount(10), m.LarkGroupContextCount(20), m.LarkGroupContextCount(30)) {
					if ctxIdx == 0 {
						d.GroupContextCount = nil
					} else {
						n := ctxCounts[ctxIdx-1]
						d.GroupContextCount = &n
					}
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if d.EffectiveNoMentionPolicy() == lark.NoMentionAll && d.GroupContextCount == nil {
				ui.Text(m.LarkChatGroupContextNoMentionHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			}
		})

		ui.Text(m.LarkChatEffectHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))

		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Spacer()
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.LarkCancel())).OnClick(func() {
				a.closeLarkChatEditor()
			})
			valid := strings.TrimSpace(d.ChatID) != ""
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if valid && !l.saving && !l.chatWSPicking && pressable(accentButton(m.LarkSave())).Clicked() {
				// 路由绑定（Layer 2）统一引用全局角色与目标群聊，不再保存冗余的三态 Agent/Model/Effort/Role/Permission 覆写
				addAllowlistIDs(&d.AllowedUsers, l.chatAllowInput)
				l.chatAllowInput = ""
				addAllowlistIDs(&d.NoMentionAllowlist, l.chatNoMentionInput)
				l.chatNoMentionInput = ""
				out := *d
				out.GroupContextCount = cloneOptInt(d.GroupContextCount)
				out.AllowedUsers = append([]string(nil), d.AllowedUsers...)
				out.NoMentionAllowlist = append([]string(nil), d.NoMentionAllowlist...)
				out.Agent = ""
				out.Model = nil
				out.Effort = nil
				out.Role = nil
				out.PermissionMode = ""
				a.saveLarkChat(l.chatBotID, out, l.chatEditIsNew)
			}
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

func (a *app) larkRoleRow(key string, allowInherit bool, roleID *string) {
	m := L()
	firstLabel := m.LarkRoleUnbound()
	if allowInherit {
		firstLabel = m.LarkInherit()
	}
	settingsRow(m.LarkBindRole(), func() {
		a.roleSelectButton(roleSelectOpts{
			key:       key,
			curBotID:  *roleID,
			allowNone: true,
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
	c := ui.Current()
	t, m := c.Theme(), L()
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

	// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.BorderWidth(hairline), style.BorderColor(colors(t).line)).Children(func() {
		if hint != "" {
			ui.Text(hint).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		}
		// 已加入白名单的条目（点击即可移除）
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(*items) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				cur := append([]string(nil), (*items)...)
				for _, id := range cur {
					itemID := id
					label := itemID
					if s, ok := senderByID[itemID]; ok && s.Name != "" && s.Name != itemID {
						label = s.Name + " (" + shortChatID(itemID) + ")"
					}
					// TODO(mygo 1.0): compactTintButton no longer takes a context: give the key to the element it makes with .Key
					pressable(compactTintButton(label + " ×")).OnClick(func() {
						toggleAllowlistID(items, itemID)
					})
				}
			})
		}
		// 手动输入 ID + 添加按钮 + 可选「加载群成员」
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Grow(1), style.Shrink(1)).Children(func() {
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				fieldInput(input, m.LarkAllowlistPlaceholder()).OnSubmit(func() {
					addAllowlistIDs(items, *input)
					*input = ""
				})
			})
			// TODO(mygo 1.0): this handler changes *input, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.LarkAllowlistAdd())).OnClick(func() {
				addAllowlistIDs(items, *input)
				*input = ""
			})
			if chatID != "" && botID != "" {
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.LarkAllowlistLoadSenders())).OnClick(func() {
					a.loadLarkChatSenders(botID, chatID)
				})
			}
		})
		// 群成员与机器人候选列表（同高紧凑胶囊，选中高亮）
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if chatID != "" && l.chatSendersChatID == chatID {
			switch {
			case l.chatSendersLoading:
				ui.Text(m.LarkAllowlistLoadingSenders()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			case l.chatSendersErr != "":
				ui.Text(l.chatSendersErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
			case l.chatSendersLoaded && len(l.chatSenders) == 0:
				ui.Text(m.LarkAllowlistNoSenders()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			case len(l.chatSenders) > 0:
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, s := range l.chatSenders {
						sender := s
						selected := slices.Contains(*items, sender.ID) || (sender.AltID != "" && slices.Contains(*items, sender.AltID))
						label := sender.Name
						if label == "" {
							label = shortChatID(sender.ID)
						}
						if sender.SenderType == "app" || sender.SenderType == "bot" || strings.HasPrefix(sender.ID, "cli_") {
							label += " · " + m.LarkAllowlistBotTag()
						}
						// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if selected {
							// TODO(mygo 1.0): compactTintButton no longer takes a context: give the key to the element it makes with .Key
							pressable(compactTintButton("✓ " + label)).OnClick(func() {
								if slices.Contains(*items, sender.ID) {
									toggleAllowlistID(items, sender.ID)
								}
								if sender.AltID != "" && slices.Contains(*items, sender.AltID) {
									toggleAllowlistID(items, sender.AltID)
								}
							})
						} else if pressable(compactButton(label)).Clicked() {
							toggleAllowlistID(items, sender.ID)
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
	c := ui.Current()
	t, m := c.Theme(), L()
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
			lookup := strings.TrimSpace(parentModel)
			if normAgent == "antigravity" {
				if base, _, ok := agent.SplitAntigravityModelEffort(lookup); ok {
					lookup = base
				}
			}
			capPref.Model = lookup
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
				},
			})
		})
		if warn != "" {
			ui.Text(warn).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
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
	c := ui.Current()
	t, m := c.Theme(), L()
	mLabels := []string{m.LarkInherit(), m.LarkModelAgentDefault()}
	mSel := mLabels[0]
	if *modelMode == 1 {
		mSel = mLabels[1]
	}
	settingsRow(m.LarkFieldModel(), func() {
		// TODO(mygo 1.0): ui.Select takes a signal in 1.0, not a pointer: keep mSel in a *ui.Signal and pass it
		// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ui.Select(&mSel, mLabels).Key(keyPrefix + "-model").Changed() {
			if mSel == mLabels[1] {
				*modelMode = 1
			} else {
				*modelMode = 0
			}
			*modelText = ""
			*modelDirty = true
		}
	})
	eLabels := []string{m.LarkInherit(), m.LarkModelAgentDefault()}
	eSel := eLabels[0]
	if *effortMode == 1 {
		eSel = eLabels[1]
	}
	ui.Column().Style(style.Gap(2)).Children(func() {
		settingsRow(m.LarkFieldEffort(), func() {
			// TODO(mygo 1.0): ui.Select takes a signal in 1.0, not a pointer: keep eSel in a *ui.Signal and pass it
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Select(&eSel, eLabels).Key(keyPrefix + "-effort").Changed() {
				if eSel == eLabels[1] {
					*effortMode = 1
				} else {
					*effortMode = 0
				}
				*effortText = ""
				*effortDirty = true
			}
		})
		ui.Text(m.LarkModelPinAgentHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
	})
}

type larkPickTarget uint8

const (
	larkPickBot larkPickTarget = iota
	larkPickChat
)

type larkPickToken struct {
	target  larkPickTarget
	editGen uint64
	pickSeq uint64
}

func (a *app) larkWorkspaceRow(key string, allowInherit bool, wsID *string, picking bool, wsErr string, onPick func()) {
	c := ui.Current()
	t, m := c.Theme(), L()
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
				// TODO(mygo 1.0): chooseWorkspaceTitle no longer takes a context: give the key to the element it makes with .Key
				if len(choices) > 0 && chooseWorkspaceTitle(&selected, choices) {
					*wsID = selected
				}
				if canPick {
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(textButton(m.LarkChooseFolder())).Clicked() && !picking {
						onPick()
					}
				}
			})
		})
		if wsErr != "" {
			ui.Text(wsErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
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
