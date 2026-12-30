package app

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/store"
	"posse/internal/winkfold"
	"posse/locales"
)

const (
	rolesWindowWidth     = 980
	rolesWindowHeight    = 680
	rolesWindowMinWidth  = 760
	rolesWindowMinHeight = 520
	roleDraftID          = "__draft__"
	rolesMasterWidth     = 264
)

type roleScheduleUsageItem struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Expr    string `json:"expr,omitempty"`
	Enabled bool   `json:"enabled"`
}

type roleLarkUsageItem struct {
	BotID    string `json:"botId,omitempty"`
	BotName  string `json:"botName"`
	ChatID   string `json:"chatId,omitempty"`
	ChatName string `json:"chatName,omitempty"`
	Label    string `json:"label"`
}

type roleTerminalUsageItem struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Title       string `json:"title,omitempty"`
}

type roleUsageSnapshot struct {
	BotID           string                     `json:"botId"`
	Discussions     []store.BotDiscussionUsage `json:"discussions"`
	Schedules       []roleScheduleUsageItem    `json:"schedules"`
	LarkBots        []roleLarkUsageItem        `json:"larkBots"`
	Terminals       []roleTerminalUsageItem    `json:"terminals"`
	DeleteBlockedBy []string                   `json:"deleteBlockedBy,omitempty"`
}

func (u roleUsageSnapshot) total() int {
	return len(u.Discussions) + len(u.Schedules) + len(u.LarkBots) + len(u.Terminals)
}

// rolesWindowState 保存独立全局「角色与小队」原生窗口的状态，仅挂在本机 windowOwner 上。
type rolesWindowState struct {
	win        *mygo.Window
	open       bool
	focused    bool
	blurAt     time.Time
	hiddenBySS bool

	tab              int // 0=机器人 | 1=飞书应用 | 2=仓库发现
	search           string
	focusSearch      bool
	selectedBotID    string // "" | roleDraftID | 角色 ID
	selectedRepoPath string
	docTab           int // 0=SOUL.md | 1=MEMORY.md
	formRev          *ui.Signal[uint64]
	searchRev        *ui.Signal[uint64]

	detailSeq              uint64
	detailLoading          bool
	usage                  roleUsageSnapshot
	usageArchivedCollapsed bool
	botChatOpening         string
	botChatResetting       string

	confirming           bool
	confirmTitle         string
	confirmBody          string
	confirmVerb          string
	confirmDanger        bool
	confirmBlocked       bool
	confirmSecondaryVerb string
	confirmDo            func()
	confirmSecondaryDo   func()

	masterScroll keyedScroll
	detailScroll keyedScroll

	share botShareDialogState

	sysMenu sysMenu
}

func (a *app) rolesWindowOpen() bool {
	owner := a.windowOwner()
	return owner != nil && (owner.rolesWin.open || owner.rolesWin.win != nil)
}

func (a *app) isRolesWindow(w *mygo.Window) bool {
	owner := a.windowOwner()
	return owner != nil && w != nil && owner.rolesWin.win == w
}

func (a *app) isAuxWindow(w *mygo.Window) bool {
	return a.isSettingsWindow(w) || a.isRolesWindow(w)
}

func (a *app) rolesDialogParent() *mygo.Window {
	owner := a.windowOwner()
	if owner == nil {
		return nil
	}
	if owner.rolesWin.win != nil {
		return owner.rolesWin.win
	}
	return owner.win
}

func (a *app) invalidateRolesWindow() {
	owner := a.windowOwner()
	if owner != nil {
		owner.invalidateWin(owner.rolesWin.win)
	}
}

func (a *app) focusMainWindow() {
	owner := a.windowOwner()
	if owner == nil || owner.win == nil || owner.screenSaverBlocking() {
		return
	}
	owner.win.Show()
	owner.win.Focus()
	owner.invalidateWin(owner.win)
}

func (a *app) presentRolesMenu(items []ui.MenuEntry, x, y float32, choose func(id int)) {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	owner.rolesWin.sysMenu.present(items, x, y, choose)
}

func (a *app) rolesSysMenuView() {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	owner.sysMenuViewFor(&owner.rolesWin.sysMenu)
}

func (a *app) openRolesWindow() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	rw := &owner.rolesWin
	rw.open = true
	owner.loadRoles()
	if !owner.lark.loaded && !owner.lark.loading && owner.c != nil {
		owner.loadLark()
	}
	wsID := owner.defaultRepoScanWorkspaceID()
	if wsID != "" {
		owner.loadRepoRoles(wsID, false)
	}
	owner.ensureRolesSelection()

	if owner.win == nil {
		return
	}
	if rw.win != nil {
		if !owner.screenSaverBlocking() {
			rw.hiddenBySS = false
			if rw.win.IsVisible() {
				if !rw.focused {
					rw.win.Focus()
				}
			} else {
				rw.win.Show()
				rw.win.Focus()
			}
		} else if !rw.win.IsVisible() || rw.win.IsMinimized() {
			rw.hiddenBySS = true
		}
		owner.invalidateWin(rw.win)
		owner.invalidateWin(owner.win)
		return
	}

	win := mygo.NewWindow(mygo.WindowOptions{
		Title:                appL().BotsWindowTitle(),
		Width:                rolesWindowWidth,
		Height:               rolesWindowHeight,
		MinWidth:             rolesWindowMinWidth,
		MinHeight:            rolesWindowMinHeight,
		Hidden:               true,
		StateKey:             "roles",
		TitleBarStyle:        mygo.TitleBarHidden,
		TrafficLightPosition: &mygo.Point{X: trafficLightX, Y: 14},
		Content:              ui.View(owner.rolesWindowView),
	})
	rw.win = win
	owner.plugins.rolesVib = mygo.VibrancyNone
	owner.plugins.rolesTint = ""
	owner.syncWindowMaterial()
	win.OnShow(func() {
		rw.open = true
		owner.invalidateWin(win)
	})
	win.OnRestore(func() {
		rw.open = true
		owner.invalidateWin(win)
	})
	win.OnFocus(func() {
		rw.focused = true
		rw.blurAt = time.Time{}
		owner.refreshSelectedRoleUsage()
		if rw.tab == 1 && owner.c != nil && !owner.lark.loading {
			owner.loadLark()
		}
		owner.invalidateWin(win)
	})
	win.OnBlur(func() {
		rw.focused = false
		rw.blurAt = time.Now()
	})
	win.OnClose(func(e *mygo.CloseEvent) {
		if owner.rolesFormHasUnsaved() {
			e.PreventDefault()
			owner.guardRolesWindowLeave(func() {
				owner.closeRolesWindowForce()
			})
			owner.invalidateWin(win)
		}
	})
	win.OnClosed(func() {
		owner.resetRolesWindowClosedState()
		owner.invalidateWin(owner.win)
	})
	if !owner.screenSaverBlocking() {
		rw.hiddenBySS = false
		win.Show()
		win.Focus()
	} else {
		rw.hiddenBySS = true
	}
	owner.invalidateWin(owner.win)
}

// toggleRolesWindow 供主窗口左侧栏「角色」按钮调用：前台时点击收起，否则唤起并聚焦。
func (a *app) toggleRolesWindow() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	rw := &owner.rolesWin
	if owner.rolesWindowOpen() && (owner.win == nil || rw.focused || (!rw.blurAt.IsZero() && time.Since(rw.blurAt) < 500*time.Millisecond)) {
		owner.closeRolesWindow()
		return
	}
	owner.openRolesWindow()
}

func (a *app) closeRolesWindow() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	if owner.rolesFormHasUnsaved() {
		owner.guardRolesWindowLeave(func() {
			owner.closeRolesWindowForce()
		})
		return
	}
	owner.closeRolesWindowForce()
}

func (a *app) closeRolesWindowForce() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	win := owner.rolesWin.win
	owner.resetRolesWindowClosedState()
	if win != nil {
		win.Close()
	}
	owner.invalidateWin(owner.win)
}

func (a *app) resetRolesWindowClosedState() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	rw := &owner.rolesWin
	owner.roles.aiSeq++
	rw.win = nil
	rw.open = false
	rw.focused = false
	rw.blurAt = time.Time{}
	rw.hiddenBySS = false
	rw.confirming = false
	rw.confirmDo = nil
	rw.confirmSecondaryDo = nil
	rw.share.reset()
	rw.sysMenu.close()
	owner.closeLarkSetupWizard()
	owner.closeLarkStyleLearn()
	owner.roles.form = roleFormState{seq: owner.roles.form.seq + 1}
}

func (a *app) defaultRepoScanWorkspaceID() string {
	owner := a.rolesOwner()
	if owner == nil {
		return ""
	}
	if owner.roles.repoWSID != "" && owner.workspace(owner.roles.repoWSID) != nil {
		return owner.roles.repoWSID
	}
	if w := owner.workspace(owner.selected); w != nil {
		return w.ID
	}
	for _, p := range owner.projects {
		if ws := owner.byProject[p.ID]; len(ws) > 0 {
			return ws[0].ID
		}
	}
	return ""
}

func (a *app) ensureRolesSelection() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	rw := &owner.rolesWin
	if rw.selectedBotID != roleDraftID {
		if rw.selectedBotID == "" || owner.findGlobalRole(rw.selectedBotID) == nil {
			if len(owner.roles.list) > 0 {
				owner.selectRoleInWindow(owner.roles.list[0].ID)
			} else {
				rw.selectedBotID = ""
			}
		} else if owner.roles.form.id != rw.selectedBotID {
			owner.selectRoleInWindow(rw.selectedBotID)
		}
	}
	if len(owner.roles.repoRoles) > 0 {
		if rw.selectedRepoPath == "" || !slices.ContainsFunc(owner.roles.repoRoles, func(dr roleDiscovered) bool { return dr.SourcePath == rw.selectedRepoPath }) {
			rw.selectedRepoPath = owner.roles.repoRoles[0].SourcePath
		}
	} else {
		rw.selectedRepoPath = ""
	}
}

// syncRolesSelectionFromList 在 bot.list 刷新后同步当前未脏表单，避免左侧列表与右侧详情名字/配置脱节。
func (a *app) syncRolesSelectionFromList() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.ensureRolesSelection()
	rw := &owner.rolesWin
	f := &owner.roles.form
	if rw.selectedBotID == "" || rw.selectedBotID == roleDraftID || f.id != rw.selectedBotID {
		return
	}
	if f.busy || f.legacyMigrated || owner.rolesFormHasUnsaved() {
		return
	}
	if r := owner.findGlobalRole(rw.selectedBotID); r != nil && f.syncedDigest != "" && roleBotDigest(*r) != f.syncedDigest {
		owner.selectRoleInWindow(r.ID)
	}
}

func (a *app) selectRoleInWindow(roleID string) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	r := owner.findGlobalRole(roleID)
	if r == nil {
		return
	}
	owner.rolesWin.selectedBotID = r.ID
	if owner.rolesWin.share.importWarnBotID != r.ID {
		owner.rolesWin.share.importWarnBotID = ""
		owner.rolesWin.share.importWarnings = nil
	}
	owner.populateRoleForm(r)
	owner.loadRoleDetail(r.ID, owner.roles.form.seq)
}

func (a *app) startNewRoleDraftInWindow() {
	a.startNewRoleDraftWithPrefill(nil, "")
}

func (a *app) startNewRoleDraftWithPrefill(prefill *store.Bot, soul string) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.rolesWin.tab = 0
	owner.rolesWin.selectedBotID = roleDraftID
	owner.rolesWin.docTab = 0
	owner.rolesWin.usage = roleUsageSnapshot{}
	owner.rolesWin.detailLoading = false
	owner.populateRoleForm(prefill)
	if strings.TrimSpace(soul) != "" {
		owner.roles.form.soul = soul
		owner.roles.form.soulDirty = true
		owner.roles.form.soulLoaded = true
	}
}

// loadRoleDetail 通过单次 role.detail RPC 同时拉取 SOUL.md、MEMORY.md 与 role.usage，避免三路并发竞态。
func (a *app) loadRoleDetail(roleID string, formSeq uint64) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || roleID == "" {
		return
	}
	rw := &owner.rolesWin
	rw.detailSeq++
	seq := rw.detailSeq
	rw.detailLoading = true
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Bot    store.Bot         `json:"bot"`
			Soul   string            `json:"soul"`
			Memory string            `json:"memory"`
			Usage  roleUsageSnapshot `json:"usage"`
		}
		err := client.Call(ctx, "bot.detail", map[string]string{"id": roleID}, &out)
		cancel()
		owner.update(func() {
			if owner.rolesWin.detailSeq != seq || owner.rolesWin.selectedBotID != roleID {
				return
			}
			owner.rolesWin.detailLoading = false
			f := &owner.roles.form
			if f.seq != formSeq || f.id != roleID {
				return
			}
			if err != nil {
				owner.invalidateRolesWindow()
				return
			}
			owner.rolesWin.usage = out.Usage
			wasClean := f.savedSnap != "" && snapshotRoleForm(f) == f.savedSnap
			f.soulLoaded = true
			f.memoryLoaded = true
			if !f.memoryDirty {
				f.memory = out.Memory
			}
			if !f.soulDirty {
				soul := out.Soul
				// 未迁移老角色（SOUL.md 为空且 Description 为多行或超长）：自动预填到 SOUL.md 并提取首行作简介
				if wasClean && strings.TrimSpace(soul) == "" && isLegacyMultilineRoleDesc(f.desc) {
					f.soul = f.desc
					f.desc = firstRoleSummaryForUI(f.desc)
					f.legacyMigrated = true
				} else {
					f.soul = soul
					f.legacyMigrated = false
				}
			}
			if wasClean {
				f.savedSnap = snapshotRoleForm(f)
			} else if f.savedSnap != "" {
				// 用户在 detail 返回前已开始编辑表单：只更新基线里的 soul/memory，避免把未保存改动吞成已保存态。
				f.savedSnap = replaceRoleFormSnapDocs(f.savedSnap, out.Soul, out.Memory)
			}
			owner.invalidateRolesWindow()
		})
	}()
}

// refreshSelectedRoleUsage 供飞书保存、群聊/定时变更及窗口聚焦时轻量刷新当前角色的引用芯片。
func (a *app) refreshSelectedRoleUsage() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || !owner.rolesWindowOpen() {
		return
	}
	roleID := owner.rolesWin.selectedBotID
	if roleID == "" || roleID == roleDraftID {
		return
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out roleUsageSnapshot
		err := client.Call(ctx, "bot.usage", map[string]string{"id": roleID}, &out)
		cancel()
		owner.update(func() {
			if err == nil && owner.rolesWin.selectedBotID == roleID {
				owner.rolesWin.usage = out
				owner.invalidateRolesWindow()
			}
		})
	}()
}

func isLegacyMultilineRoleDesc(desc string) bool {
	s := strings.TrimSpace(desc)
	return strings.Contains(s, "\n") || utf8.RuneCountInString(s) > 100
}

func firstRoleSummaryForUI(raw string) string {
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line != "" {
			r := []rune(line)
			if len(r) > 80 {
				return string(r[:80])
			}
			return line
		}
	}
	return ""
}

func snapshotRoleForm(f *roleFormState) string {
	if f == nil {
		return ""
	}
	return strings.Join([]string{
		f.id, f.name, f.desc, f.agent, f.model, f.effort,
		fmt.Sprintf("%d:%d:%t:%d:%s", f.permIdx, f.color, f.avatarRemove, len(f.avatarData), f.avatar),
		f.wsID,
		strings.Join(f.writePaths, "\x1f"),
		strings.Join(f.readOnlyHosts, "\x1f"),
		strings.Join(f.trustedScripts, "\x1f"),
		strings.Join(f.allowedMCPServers, "\x1f"),
		strings.Join(f.allowedPlugins, "\x1f"),
		f.soul,
		f.memory,
	}, "\x1e")
}

const roleFormSnapPrefixFields = 13

func replaceRoleFormSnapDocs(snap, soul, memory string) string {
	parts := strings.SplitN(snap, "\x1e", roleFormSnapPrefixFields+1)
	if len(parts) < roleFormSnapPrefixFields {
		return snap
	}
	out := make([]string, 0, roleFormSnapPrefixFields+2)
	out = append(out, parts[:roleFormSnapPrefixFields]...)
	out = append(out, soul, memory)
	return strings.Join(out, "\x1e")
}

func roleBotDigest(b store.Bot) string {
	return strings.Join([]string{
		b.ID, b.Name, b.Description, b.Agent, b.Model, b.Effort, b.Permission, b.Sandbox,
		fmt.Sprintf("%d:%s:%s", store.NormalizeBotColor(b.Color), b.Avatar, b.DefaultWorkspaceID),
		strings.Join(b.WritePaths, "\x1f"),
		strings.Join(b.ReadOnlyHosts, "\x1f"),
		strings.Join(b.TrustedScripts, "\x1f"),
		strings.Join(b.AllowedMCPServers, "\x1f"),
		strings.Join(b.AllowedPlugins, "\x1f"),
	}, "\x1e")
}

func (a *app) rolesFormHasUnsaved() bool {
	owner := a.rolesOwner()
	if owner == nil {
		return false
	}
	if owner.lark.editing || owner.lark.chatEditing {
		return true
	}
	rw := &owner.rolesWin
	if rw.tab == 0 {
		if rw.selectedBotID == roleDraftID {
			f := &owner.roles.form
			return strings.TrimSpace(f.name) != "" || strings.TrimSpace(f.desc) != "" || strings.TrimSpace(f.soul) != "" || strings.TrimSpace(f.memory) != ""
		}
		if rw.selectedBotID != "" && owner.roles.form.id == rw.selectedBotID {
			return owner.roles.form.savedSnap != "" && snapshotRoleForm(&owner.roles.form) != owner.roles.form.savedSnap
		}
	}
	return false
}

func (a *app) guardRolesWindowLeave(proceed func()) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	if !owner.rolesFormHasUnsaved() {
		if proceed != nil {
			proceed()
		}
		return
	}
	m := appL()
	rw := &owner.rolesWin
	larkEditing := owner.lark.editing || owner.lark.chatEditing
	rw.confirming = true
	rw.confirmTitle = m.BotsDiscardTitle()
	rw.confirmBody = ""
	rw.confirmVerb = m.BotsDiscardVerb()
	rw.confirmDanger = true
	rw.confirmBlocked = false
	if larkEditing {
		rw.confirmSecondaryVerb = ""
		rw.confirmSecondaryDo = nil
	} else {
		rw.confirmSecondaryVerb = m.CommonSave()
		rw.confirmSecondaryDo = func() {
			if rw.tab == 0 {
				owner.saveRoleForm()
			}
		}
	}
	rw.confirmDo = func() {
		if rw.tab == 0 {
			if rw.selectedBotID == roleDraftID {
				rw.selectedBotID = ""
			}
			owner.roles.form = roleFormState{seq: owner.roles.form.seq + 1}
		}
		owner.closeLarkBotEditor()
		owner.closeLarkChatEditor()
		owner.closeLarkSetupWizard()
		owner.closeLarkStyleLearn()
		if proceed != nil {
			proceed()
		}
	}
	owner.invalidateRolesWindow()
}

func (a *app) rolesWindowConfirm(title, body, verb string, danger, blocked bool, do func()) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	rw := &owner.rolesWin
	rw.confirming = true
	rw.confirmTitle = title
	rw.confirmBody = body
	rw.confirmVerb = verb
	rw.confirmDanger = danger
	rw.confirmBlocked = blocked
	rw.confirmSecondaryVerb = ""
	rw.confirmDo = do
	rw.confirmSecondaryDo = nil
	owner.invalidateRolesWindow()
}

// rolesBadge 渲染机器人窗口内统一的小号胶囊标签（草稿/未保存/状态/单聊/群聊等）。
func rolesBadge(text string, bg, fg style.Color) {
	ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(bg), style.NoShrink(true)).Children(func() {
		smallText(text, fg, style.SingleLine(true))
	})
}

func rolesSoftBadge(text string, fg style.Color) {
	rolesBadge(text, soft(curTheme(), fg), fg)
}

func rolesAlertBox(col style.Color, text string) {
	ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(curTheme(), col))).Children(func() {
		smallText(text, col)
	})
}

func rolesFieldLabel(text string) ui.Element {
	return mutedText(text, style.FontWeight(style.Weight(fwMedium)))
}

func rolesSectionCard(gap float32, body func()) {
	settingsGroupCard().Style(style.Padding(12, 16), style.Gap(gap)).Children(body)
}

func rolesDetailHeader(key string, body func()) {
	ui.Row().Key(key).Style(style.Padding(12, 16), style.Gap(12), style.Align(style.Center), style.NoShrink(true)).Children(body)
}

func rolesDraftRow(key string, body func()) ui.Element {
	_, p := curPalette()
	row := ui.Row().Key(key).Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.Background(p.tint), style.BorderWidth(hairline), style.BorderColor(style.Palette.Accent)).Role(ui.RoleTab).Checked(true).Focusable()
	row.Children(body)
	return row
}

func rolesMasterRow(key string, active bool, body func()) ui.Element {
	_, p := curPalette()
	border := style.Transparent
	if active {
		border = p.line
	}
	row := ui.Row().Key(key).Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.BorderWidth(hairline), style.BorderColor(border), hoverColorTransition).Role(ui.RoleTab).Checked(active).Focusable()
	if active {
		row.Style(style.Background(p.fill))
	} else {
		row.Style(style.Background(style.Transparent), style.Hover(style.Background(p.wash)))
	}
	row.Children(body)
	return row
}

func (a *app) rolesConfirmDialog() {
	owner := a.rolesOwner()
	rw := &owner.rolesWin
	clearConfirm := func() {
		rw.confirming = false
		rw.confirmDo = nil
		rw.confirmSecondaryDo = nil
	}
	openSig := owner.dialogOpenCondSig(func() bool {
		owner.sigs.rolesSig().Get()
		return rw.confirming
	}, clearConfirm)
	ui.Dialog(openSig, func(panel ui.Element) {
		panel.Key("roles-confirm")
		owner.reactiveOn((*appSignals).rolesSig, func() {
			if !rw.confirming {
				return
			}
			m := L()
			ui.Column().Style(style.Width(sz(400)), style.Gap(12)).Children(func() {
				titleText(rw.confirmTitle, fsTitle)
				if rw.confirmBody != "" {
					bodyText(rw.confirmBody, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
				}
				cancelLbl := ""
				if !rw.confirmBlocked {
					cancelLbl = m.CommonCancel()
				}
				dismiss := func() {
					clearConfirm()
					openSig.Set(false)
					owner.invalidateRolesWindow()
				}
				runAction := func(do func()) {
					clearConfirm()
					openSig.Set(false)
					owner.invalidateRolesWindow()
					if do != nil {
						do()
					}
					owner.markDirty()
				}
				dialogFooter(cancelLbl, dismiss, func() {
					if rw.confirmSecondaryVerb != "" && rw.confirmSecondaryDo != nil {
						do := rw.confirmSecondaryDo
						pressable(accentButton(rw.confirmSecondaryVerb)).OnClick(func() { runAction(do) })
					}
					var okBtn ui.Element
					if rw.confirmDanger && !rw.confirmBlocked {
						okBtn = pillDangerButton(rw.confirmVerb)
					} else {
						okBtn = accentButton(rw.confirmVerb)
					}
					do := rw.confirmDo
					pressable(okBtn).OnClick(func() { runAction(do) })
				})
			})
		})
	})
}

func (rw *rolesWindowState) formSig() *ui.Signal[uint64] {
	if rw.formRev == nil {
		rw.formRev = ui.NewSignal(uint64(1))
	}
	return rw.formRev
}

func (rw *rolesWindowState) bumpForm() {
	rw.formSig().Update(func(n uint64) uint64 { return n + 1 })
}

func (rw *rolesWindowState) searchSig() *ui.Signal[uint64] {
	if rw.searchRev == nil {
		rw.searchRev = ui.NewSignal(uint64(1))
	}
	return rw.searchRev
}

func (rw *rolesWindowState) bumpSearch() {
	rw.searchSig().Update(func(n uint64) uint64 { return n + 1 })
}

// rolesWindowView 渲染独立全局「角色与小队」窗口：顶栏 Tab + 单一主按钮 + 左栏列表 / 右栏直接编辑详情。
func (a *app) rolesWindowView() {
	c := ui.Current()
	owner := a.rolesOwner()
	c.PresentMenus(owner.presentRolesMenu)
	applyPosseThemes(c)
	owner.runPending()
	ui.Watch(owner.sigs.rolesSig().Get, func(_, _ uint64) {
		applyPosseThemes(c)
		owner.runPending()
	})
	owner.reactiveOn((*appSignals).rolesSig, func() {
		if c.Vibrancy().Get() && normalizeThemeMaterial(owner.state.ThemeMaterial) != themeMaterialSolid {
			c.Root().Style(style.Background(style.Transparent))
		}
		t, p, m := c.Theme(), colors(c.Theme()), L()
		sideBg, _, canvasBg := chromeColors(owner.state.ThemeMaterial)
		rw := &owner.rolesWin
		owner.ensureRolesSelection()

		if owner.roles.notice != "" && !owner.roles.noticeUntil.IsZero() && time.Now().After(owner.roles.noticeUntil) {
			owner.roles.notice = ""
			owner.roles.noticeUntil = time.Time{}
		}

		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			// 顶栏（仅空白拖拽区挂 DragWindow，避免拦截 Tab 与按钮点击；红绿灯占位宽由独立 Box 提供以符合间距阶梯）
			ui.Row().Key("rw-topbar").Style(style.Height(sz(48)), style.NoShrink(true), style.Padding(0, 16), style.Gap(12), style.Align(style.Center), style.Background(sideBg)).Children(func() {
				ui.Box().Style(style.Width(sz(72)), style.Height(sz(48)), style.NoShrink(true)).DragWindow()
				tabLabels := []string{
					fmt.Sprintf("%s (%d)", m.BotsModalTabRoles(), len(owner.roles.list)),
					fmt.Sprintf("%s (%d)", m.BotsTabLarkApps(), len(owner.lark.bots)),
					fmt.Sprintf("%s (%d)", m.BotsTabRepo(), len(owner.roles.repoRoles)),
				}
				tabIdx := rw.tab
				segmented(&tabIdx, m.BotsWindowTitle(), tabLabels...).OnChange(func() {
					if tabIdx == rw.tab {
						return
					}
					nextTab := tabIdx
					owner.guardRolesWindowLeave(func() {
						rw.tab = nextTab
						if nextTab == 1 {
							owner.loadLark()
						} else if nextTab == 2 {
							if wsID := owner.defaultRepoScanWorkspaceID(); wsID != "" {
								owner.loadRepoRoles(wsID, false)
							}
						}
						owner.ensureRolesSelection()
						owner.markRolesDirty()
					})
					owner.markRolesDirty()
				})

				ui.Spacer().Style(style.Height(sz(48))).DragWindow()

				if owner.roles.notice != "" {
					ui.Box().Style(style.Padding(4, 8), style.Radius(rSmall), style.Background(soft(t, p.sage))).Children(func() {
						smallText(owner.roles.notice, p.sage, style.SingleLine(true))
					})
				}

				switch rw.tab {
				case 0:
					pressable(textButton(m.BotsImportEllipsis())).Disabled(owner.roles.form.busy || owner.roles.form.aiBusy).OnClick(func() {
						owner.guardRolesWindowLeave(func() {
							owner.openBotImportDialog()
						})
						owner.markRolesDirty()
					})
					pressable(accentButton(m.BotsNew())).Disabled(owner.roles.form.busy || owner.roles.form.aiBusy).OnClick(func() {
						owner.guardRolesWindowLeave(func() {
							owner.startNewRoleDraftInWindow()
							owner.markRolesDirty()
						})
					})
				case 1:
					iconButton(iconRefresh, m.LarkRefresh()).Tooltip(m.LarkRefresh()).OnClick(func() {
						owner.loadLark()
						owner.markRolesDirty()
					})
					addBtn := pressable(accentMenuButton(m.LarkAllowlistAdd())).Key("rw-lark-add-menu")
					menuButton(addBtn, func(pm *popMenu) {
						if pm.Item(m.LarkAddBot()).Icon(iconRole).Chosen() {
							owner.openLarkBotSetupWizard()
						}
						if pm.Item(m.LarkSetupUserButton()).Icon(iconPeople).Chosen() {
							owner.openLarkSetupWizard()
						}
					})
				}
			})

			hline()

			// 主体双栏 Master-Detail
			ui.Row().Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.MinWidth(0), style.Align(style.Stretch)).Children(func() {
				// 左栏：主列表
				ui.Column().Key("rw-master").Style(style.Width(sz(rolesMasterWidth)), style.NoShrink(true), style.MinHeight(0), style.Padding(12), style.Gap(8), style.Background(sideBg)).Children(func() {
					// 仓库发现 Tab 专属：内嵌工作区扫描选择器
					if rw.tab == 2 {
						owner.rolesRepoScanBar(m)
					}

					searchPH := m.BotsModalSearchPlaceholder()
					if rw.tab == 1 {
						searchPH = m.BotsLarkSearchPlaceholder()
					}
					in := fieldInput(&rw.search, searchPH)
					in.Element.Key("rw-search")
					in.OnChange(rw.bumpSearch)
					if rw.focusSearch {
						in.AutoFocus()
						rw.focusSearch = false
					}

					ui.DynamicOn(rw.searchSig().Get, func(uint64) {
						masterKey := fmt.Sprint(rw.tab, ":", strings.TrimSpace(rw.search))
						ui.ScrollView().Key("rw-master-scroll").TrackScroll(rw.masterScroll.get(masterKey)).Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.Margin(0, -12)).Children(func() {
							ui.Column().Style(style.Padding(0, 12), style.Gap(4)).Children(func() {
								switch rw.tab {
								case 0:
									owner.rolesMasterRoleList(m)
								case 1:
									owner.rolesMasterLarkList(m)
								case 2:
									owner.rolesMasterRepoList(m)
								}
							})
						})
					})

					// 底部导入推荐预设快捷入口（列表为空或随时补齐）
					if rw.tab == 0 {
						pressable(textButton(m.BotsImportPresets())).Disabled(owner.roles.busy || owner.roles.form.busy).OnClick(func() {
							owner.importRolePresets(m)
							owner.markDirty()
						})
					}
				})

				vline()

				// 右栏：直接编辑详情（零二级跳转）
				ui.Column().Key("rw-detail").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.MinHeight(0), style.Background(canvasBg)).Children(func() {
					if _, _, failing := owner.sandboxAlertDetail(); failing {
						ui.Box().Style(style.Padding(12, 16, 0, 16)).Children(func() {
							owner.rolesSandboxAlertBanner(m)
						})
					}
					if owner.roles.err != "" {
						ui.Box().Style(style.Padding(12, 16, 0, 16)).Children(func() {
							owner.rolesErrorBanner(m)
						})
					}
					switch rw.tab {
					case 0:
						owner.rolesDetailRolePane(m)
					case 1:
						owner.rolesDetailLarkPane(m)
					case 2:
						owner.rolesDetailRepoPane(m)
					}
				})
			})
		})
	})
	owner.larkChatEditorDialog()
	owner.larkSetupDialog()
	owner.larkStyleLearnDialog()
	owner.botExportDialog()
	owner.botImportDialog()
	// 确认弹窗挂在顶层，由 dialogOpenCondSig 自响应显隐，避免 rolesSig 重建时把刚关闭的弹窗重新挂出。
	owner.rolesConfirmDialog()
	owner.rolesSysMenuView()
}

func (a *app) rolesRepoScanBar(m locales.Messages) {
	owner := a.rolesOwner()

	var choices []workspaceChoice
	for _, proj := range owner.projects {
		for _, w := range owner.byProject[proj.ID] {
			choices = append(choices, workspaceChoice{id: w.ID, value: w.ID, title: owner.workspaceLabel(m, w)})
		}
	}
	if len(choices) == 0 {
		return
	}
	cur := owner.defaultRepoScanWorkspaceID()
	ui.Column().Style(style.Gap(4)).Children(func() {
		mutedText(m.BotsRepoScanLabel())
		chooseWorkspaceTitle(&cur, choices, func() { owner.loadRepoRoles(cur, true); owner.markRolesDirty() })
	})
}

func (a *app) rolesMasterRoleList(m locales.Messages) {
	owner := a.rolesOwner()
	_, p := curPalette()
	rw := &owner.rolesWin

	if rw.selectedBotID == roleDraftID {
		f := &owner.roles.form
		rolesDraftRow("rw-role-draft", func() {
			draftAvatar := f.avatar
			if f.avatarRemove {
				draftAvatar = ""
			}
			ui.DynamicOn(func() string {
				rw.formSig().Get()
				return cmp.Or(strings.TrimSpace(f.name), m.BotsNewTitle())
			}, func(name string) {
				owner.roleAvatarView(f.avatarPreview, draftAvatar, f.id, name, f.color, compactBox(), nil)
			})
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(func() string {
					rw.formSig().Get()
					return cmp.Or(strings.TrimSpace(f.name), m.BotsNewTitle())
				}).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				mutedText(rolesDraftSubLabel(m, f.agent), style.SingleLine(true))
			})
			rolesSoftBadge(m.BotsDraftBadge(), p.honey)
		})
	}

	q := strings.ToLower(strings.TrimSpace(rw.search))
	matched := 0
	for _, r := range owner.roles.list {
		r := r
		if q != "" &&
			!strings.Contains(strings.ToLower(r.Name), q) &&
			!strings.Contains(strings.ToLower(r.Description), q) &&
			!strings.Contains(strings.ToLower(r.Agent), q) {
			continue
		}
		matched++
		active := rw.selectedBotID == r.ID
		row := rolesMasterRow("rw-role-"+r.ID, active, func() {
			owner.roleAvatar(r, compactBox())
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				bodyText(r.Name, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				sub := strings.Join(slices.DeleteFunc([]string{agentTitle(r.Agent), r.Model}, func(s string) bool { return s == "" }), " · ")
				mutedText(cmp.Or(sub, m.BotsAgentClear()), style.SingleLine(true))
			})
			rolePolicyBadge(m, r.Permission, r.Sandbox)
		})
		row.OnClick(func() {
			if active {
				return
			}
			targetID := r.ID
			owner.guardRolesWindowLeave(func() {
				owner.selectRoleInWindow(targetID)
				owner.markRolesDirty()
			})
		})
	}
	if matched == 0 && rw.selectedBotID != roleDraftID {
		mutedText(m.BotsModalNoMatches(), style.Padding(12, 8))
	}
}

func rolesDraftSubLabel(m locales.Messages, ag string) string {
	if ag == "" {
		return m.BotsDraftBadge()
	}
	return agentTitle(ag)
}

func (a *app) rolesMasterRepoList(m locales.Messages) {
	owner := a.rolesOwner()
	rw := &owner.rolesWin

	q := strings.ToLower(strings.TrimSpace(rw.search))
	matched := 0
	for _, dr := range owner.roles.repoRoles {
		dr := dr
		if q != "" && !strings.Contains(strings.ToLower(dr.Bot.Name), q) && !strings.Contains(strings.ToLower(dr.SourcePath), q) {
			continue
		}
		matched++
		row := rolesMasterRow("rw-repo-"+dr.SourcePath, rw.selectedRepoPath == dr.SourcePath, func() {
			owner.roleAvatar(dr.Bot, compactBox())
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				bodyText(dr.Bot.Name, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				mutedText(dr.SourcePath, style.SingleLine(true))
			})
			rolePolicyBadge(m, dr.Bot.Permission, dr.Bot.Sandbox)
		})
		row.OnClick(func() { rw.selectedRepoPath = dr.SourcePath; owner.markRolesDirty() })
	}
	if matched == 0 {
		mutedText(m.BotsRepoEmpty(), style.Padding(12, 8))
	}
}

func (a *app) rolesDetailRolePane(m locales.Messages) {
	owner := a.rolesOwner()
	_, p := curPalette()
	rw := &owner.rolesWin
	if rw.selectedBotID == "" {
		owner.rolesEmptyState(m)
		return
	}
	isDraft := rw.selectedBotID == roleDraftID
	f := &owner.roles.form

	// 详情头部：仅监听表单局部信号 formRev，输入框打字时原地刷新标题、未保存徽标与保存按钮，不重建下方编辑表单。
	type roleHeadKey struct {
		title   string
		dirty   bool
		canSave bool
	}
	ui.DynamicOn(func() roleHeadKey {
		rw.formSig().Get()
		return roleHeadKey{
			title:   cmp.Or(strings.TrimSpace(f.name), m.BotsNewTitle()),
			dirty:   owner.rolesFormHasUnsaved() || f.legacyMigrated,
			canSave: strings.TrimSpace(f.name) != "",
		}
	}, func(hk roleHeadKey) {
		rolesDetailHeader("rw-role-head", func() {
			previewSHA := f.avatar
			if f.avatarRemove {
				previewSHA = ""
			}
			owner.roleAvatarView(f.avatarPreview, previewSHA, f.id, hk.title, f.color, tileMedium(), nil)
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					titleText(hk.title, fsTitle)
					headPerm, headSB := rolePolicyFromPresetIndex(f.permIdx)
					rolePolicyBadge(m, headPerm, headSB)
					if isDraft {
						rolesSoftBadge(m.BotsDraftBadge(), p.honey)
					} else if hk.dirty {
						rolesSoftBadge(m.BotsUnsavedBadge(), p.honey)
					}
				})
				if !isDraft && f.id != "" {
					smallText(f.id, p.faint, style.SingleLine(true))
				}
			})

			if isDraft {
				pressable(textButton(m.CommonCancel())).Disabled(f.busy || f.aiBusy).OnClick(func() {
					rw.selectedBotID = ""
					owner.ensureRolesSelection()
					owner.markRolesDirty()
				})
				pressable(accentButton(m.CommonSave())).Disabled(f.busy || f.aiBusy || !hk.canSave).OnClick(func() {
					owner.saveRoleForm()
					owner.markDirty()
				})
			} else {
				pressable(textButton(m.BotsOpenDirectChat())).OnClick(func() { owner.openBotDirectChat(f.id) })
				// 动作级工作区下拉：「启动终端 ▾」
				owner.roleStartTerminalMenuButton(m, f.id)
				shareBtn := pressable(textButton(m.BotsShareBtn())).Disabled(f.busy || hk.dirty).OnClick(func() {
					if r := owner.findGlobalRole(f.id); r != nil {
						owner.openBotExportDialog(*r)
					}
				})
				if hk.dirty {
					shareBtn.Tooltip(m.BotsShareUnsavedTip())
				}
				if hk.dirty {
					pressable(accentButton(m.CommonSave())).Disabled(f.busy || !hk.canSave).OnClick(func() {
						owner.saveRoleForm()
						owner.markDirty()
					})
				}
				pressable(pillDangerButton(m.CommonDelete())).Disabled(f.busy || owner.roles.busy).OnClick(func() {
					owner.confirmDeleteRoleInWindow(m, f.id, hk.title)
				})
			}
		})
	})

	hline()

	ui.ScrollView().Key("rw-role-scroll").TrackScroll(owner.rolesWin.detailScroll.get("role:"+owner.rolesWin.selectedBotID)).Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Padding(16), style.Gap(16)).Disabled(f.busy).Children(func() {
			if f.err != "" {
				rolesAlertBox(style.Palette.Danger, f.err)
			}
			if !isDraft && f.id != "" {
				owner.botImportWarningsBanner(m, f.id)
			}
			if f.legacyMigrated {
				rolesAlertBox(p.honey, m.BotsLegacyMigratedNotice())
			}

			// 1. 新建草稿顶部：内置 AI 生成角色草稿条（仅预填不直接入库）
			if isDraft {
				owner.rolesAIGenerateCard(m, f)
			}

			// 2. 既有机器人顶部：「飞书派驻」原地管理卡片 + 「正在使用（role.usage）」反查卡片
			if !isDraft && f.id != "" {
				owner.roleLarkDeployCard(m, f.id, strings.TrimSpace(f.name), f.memory)
				owner.rolesUsageCard(m)
			}

			// 3. 基础身份与引擎卡片
			owner.rolesBasicIdentityCard(m, f)

			// 4. 角色双文件档案卡片（SOUL.md | MEMORY.md）
			owner.rolesDocsCard(m, f)

			// 5. 能力与安全边界卡片（WritePaths / ReadOnlyHosts / TrustedScripts / AllowedMCPServers）
			rolesSectionCard(12, func() {
				rolesFieldLabel(m.BotsEditTabCaps())
				owner.roleEditorCapabilitiesTab(m, f)
			})
		})
	})
}

func (a *app) roleStartTerminalMenuButton(m locales.Messages, roleID string) {
	owner := a.rolesOwner()
	_, p := curPalette()
	btn := ui.Row().Key("rw-launch-term").Style(
		style.MinHeight(buttonBox()), style.Padding(4, 12), style.Gap(6), style.Radius(rControl), style.Align(style.Center),
		style.BorderWidth(hairline), style.BorderColor(p.line),
		style.Background(p.fill), style.Hover(style.Background(p.fillHi)), hoverColorTransition,
	).Role(ui.RoleButton).Label(m.BotsStartTerminalBtn()).Focusable()
	pressable(btn)
	btn.Children(func() {
		bodyText(m.BotsStartTerminalBtn(), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.SingleLine(true))
		styledIcon(iconDown, fsSmall, style.Palette.TextMuted)
	})
	menuButton(btn, func(pm *popMenu) {
		count := 0
		for _, proj := range owner.projects {
			for _, w := range owner.byProject[proj.ID] {
				w := w
				count++
				it := pm.Item(owner.workspaceLabel(m, w))
				if w.ID == owner.selected {
					it.Tail(func() { rolesBadge(m.BotsCurrentWorkspaceTag(), p.tint, style.Palette.Accent) })
				}
				if it.Chosen() {
					owner.startRoleTerminal(w.ID, roleID)
					owner.focusMainWindow()
				}
			}
		}
		if count == 0 {
			pm.Item(m.BotsNoWorkspaces()).Disabled(true)
		}
	})
}

func (a *app) confirmDeleteRoleInWindow(m locales.Messages, roleID, roleName string) {
	owner := a.rolesOwner()
	u := owner.rolesWin.usage
	if u.BotID == roleID && len(u.DeleteBlockedBy) > 0 {
		var refs []string
		for _, sc := range u.Schedules {
			refs = append(refs, sc.Name)
		}
		for _, b := range u.LarkBots {
			refs = append(refs, b.Label)
		}
		if len(refs) == 0 {
			refs = u.DeleteBlockedBy
		}
		owner.rolesWindowConfirm(
			m.BotsDeleteBlockedTitle(roleName),
			m.BotsDeleteBlockedBody(strings.Join(refs, ", ")),
			m.BotsGotIt(),
			false,
			true,
			nil,
		)
		return
	}
	var notes []string
	if u.BotID == roleID && len(u.Discussions) > 0 {
		names := make([]string, 0, len(u.Discussions))
		for _, d := range u.Discussions {
			names = append(names, d.Title)
		}
		notes = append(notes, m.BotsUsageDiscBadge()+": "+strings.Join(names, ", "))
	}
	impact := m.BotsDeleteConfirmBody()
	if len(notes) > 0 {
		impact = strings.Join(notes, "; ") + ". " + impact
	}
	owner.rolesWindowConfirm(
		m.BotsDeleteConfirm(roleName),
		m.BotsDeleteImpactBody(roleID, impact),
		m.CommonDelete(),
		true,
		false,
		func() {
			owner.deleteRole(roleID)
		},
	)
}

func (a *app) rolesAIGenerateCard(m locales.Messages, f *roleFormState) {
	c := ui.Current()
	owner := a.rolesOwner()
	p := colors(currentTheme(c))
	ui.Column().Key("rw-ai-card").Style(style.Gap(6)).Children(func() {
		box := ui.Row().Style(style.MinHeight(sz(36)), style.Padding(4, 4, 4, 12), style.Gap(8), style.Radius(rCard), style.Background(p.card), style.Align(style.Center))
		btnText := m.BotsAIGenAction()
		if f.aiBusy {
			btnText = m.BotsAIGenRunning()
		}
		runGen := func() {
			if !f.aiBusy && strings.TrimSpace(f.aiPrompt) != "" {
				owner.generateRoleFromPrompt(m, string(c.Locale()))
				owner.markRolesDirty()
			}
		}
		fieldBorder(box, false, p.line, style.Palette.Focus)
		box.Children(func() {
			styledIcon(iconSkill, smallIcon(), p.faint)
			in := ui.TextInputBase(ptrSignal(&f.aiPrompt, owner.rolesWin.bumpForm)).Placeholder(m.BotsAIGenPlaceholder())
			in.Element.Key("role-ai-prompt").Label(m.BotsAIGenPlaceholder()).Style(style.FontSize(fsBody), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Disabled(f.aiBusy)
			in.OnSubmit(runGen)
			pressable(compactButton(btnText)).Disabled(func() bool {
				owner.rolesWin.formSig().Get()
				return f.aiBusy || strings.TrimSpace(f.aiPrompt) == ""
			}).OnClick(runGen)
		})
		if f.aiNotice != "" {
			smallText(f.aiNotice, p.sage)
		}
	})
}

func (a *app) rolesUsageCard(m locales.Messages) {
	owner := a.rolesOwner()
	t, p := curPalette()
	rw := &owner.rolesWin
	u := rw.usage
	rolesSectionCard(8, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			rolesFieldLabel(m.BotsUsageTitle())
			ui.Spacer()
			if rw.detailLoading {
				smallText(m.BotsMemoryLoading(), p.faint)
			}
		})
		if u.total() == 0 {
			smallText(m.BotsUsageEmpty(), p.faint)
			return
		}
		var activeDiscs, archivedDiscs []store.BotDiscussionUsage
		for _, d := range u.Discussions {
			if d.Status == "archived" {
				archivedDiscs = append(archivedDiscs, d)
			} else {
				activeDiscs = append(activeDiscs, d)
			}
		}
		hasActive := len(activeDiscs)+len(u.Schedules)+len(u.LarkBots)+len(u.Terminals) > 0
		usageChip := func(key, badge, label string, danger bool, onClick func()) {
			chip := ui.Row().Key(key).Style(style.Padding(4, 8), style.Gap(6), style.Radius(rSmall), style.Align(style.Center))
			if danger {
				chip.Style(style.Background(soft(t, style.Palette.Danger)))
			} else {
				chip.Style(style.Background(p.fill), style.BorderWidth(hairline), style.BorderColor(p.line), style.Hover(style.BorderColor(style.Palette.Accent)))
			}
			if onClick != nil {
				chip.Role(ui.RoleButton).Focusable().OnClick(onClick)
			}
			chip.Children(func() {
				if danger {
					smallText(badge, style.Palette.Danger, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
					smallText(label, style.Palette.Danger, style.SingleLine(true))
				} else {
					rolesFieldLabel(badge).Style(style.SingleLine(true))
					ui.Text(label).Style(style.FontSize(fsSmall), style.SingleLine(true))
				}
			})
		}
		archivedChip := func(key, label string, onClick func()) {
			chip := ui.Row().Key(key).Style(
				style.Padding(4, 8),
				style.Gap(6),
				style.Radius(rSmall),
				style.Align(style.Center),
				style.Background(style.Transparent),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Hover(style.Background(p.wash), style.BorderColor(style.Palette.Accent)),
			).Tooltip(m.DiscArchivedBadge())
			if onClick != nil {
				chip.Role(ui.RoleButton).Focusable().OnClick(onClick)
			}
			chip.Children(func() {
				styledIcon(iconArchive, fsSmall, p.faint)
				smallText(label, style.Palette.TextMuted, style.SingleLine(true))
			})
		}
		if hasActive {
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
				for _, d := range activeDiscs {
					key := d.Key
					usageChip("ru-disc-"+key, m.BotsUsageDiscBadge(), cmp.Or(d.Title, key), false, func() { owner.openDiscussion(key); owner.focusMainWindow() })
				}
				for _, sc := range u.Schedules {
					scID := sc.ID
					usageChip("ru-sc-"+scID, m.BotsUsageSchedBadge(), sc.Name, true, func() {
						owner.openSchedule(scID)
						owner.markDirty()
						owner.focusMainWindow()
					})
				}
				for i, b := range u.LarkBots {
					botID := b.BotID
					usageChip(fmt.Sprintf("ru-lark-%d", i), m.BotsUsageLarkBadge(), b.Label, true, func() { owner.openRolesWindowToLark(botID) })
				}
				for _, tm := range u.Terminals {
					wsID, termID := tm.WorkspaceID, tm.ID
					usageChip("ru-term-"+termID, m.BotsUsageTermBadge(), cmp.Or(tm.Title, termID), false, func() { owner.openTerminal(wsID, termID); owner.focusMainWindow() })
				}
			})
		}
		if len(archivedDiscs) > 0 {
			ui.Column().Style(style.Gap(6)).Children(func() {
				if hasActive {
					hline()
				}
				open := !rw.usageArchivedCollapsed
				chev := iconChevron
				if open {
					chev = iconDown
				}
				label := m.BotsUsageArchivedChats(len(archivedDiscs))
				toggle := ui.Row().Key("ru-archived-toggle").Style(
					style.Height(sz(24)),
					style.Padding(0, 4),
					style.Margin(0, 0, 0, -4),
					style.Gap(4),
					style.Radius(rSmall),
					style.Align(style.Center),
					style.AlignSelf(style.Start),
					style.Background(style.Transparent),
					style.Hover(style.Background(p.wash)),
					hoverColorTransition,
				).Role(ui.RoleButton).Label(label).Focusable()
				toggle.Children(func() {
					styledIcon(chev, fsSmall, p.faint)
					smallText(label, p.faint, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
				})
				toggle.OnClick(func() {
					rw.usageArchivedCollapsed = !rw.usageArchivedCollapsed
					owner.markRolesDirty()
				})
				if open {
					ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
						for _, d := range archivedDiscs {
							key := d.Key
							archivedChip("ru-disc-"+key, cmp.Or(d.Title, key), func() { owner.openDiscussion(key); owner.focusMainWindow() })
						}
					})
				}
			})
		}
	})
}

func (a *app) rolesBasicIdentityCard(m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	rolesSectionCard(12, func() {
		rolesFieldLabel(m.BotsEditTabBase())
		owner.roleEditorBasicFields(m, f)
	})
}

// openRoleDirPath 供点击角色档案路径时在系统文件管理器中打开目录（测试可替换）。
var openRoleDirPath = mygo.Shell.OpenPath

func (a *app) openRoleDir(roleID string) {
	owner := a.rolesOwner()
	if owner == nil || owner.home == "" || roleID == "" || strings.ContainsAny(roleID, `/\`) || roleID == "." || roleID == ".." {
		return
	}
	dir := filepath.Join(owner.home, "bots", roleID)
	_ = os.MkdirAll(dir, 0o700)
	_ = openRoleDirPath(dir)
}

func (a *app) rolesDocsCard(m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	_, p := curPalette()
	rw := &owner.rolesWin

	rolesSectionCard(12, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			segmented(&rw.docTab, m.BotsSoulTab(), m.BotsSoulTab(), m.BotsMemoryTab()).OnChange(owner.markRolesDirty)
			ui.Spacer()
			ui.Text(func() string {
				rw.formSig().Get()
				curText := f.soul
				if rw.docTab == 1 {
					curText = f.memory
				}
				return m.BotsDocBudget(len(strings.TrimSpace(curText)))
			}).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.FontFeatures("tnum"))
			if rw.docTab == 0 {
				pressable(textButton(m.BotsSoulInsertTemplate())).OnClick(func() {
					f.soul = m.BotsSoulTemplateBody(cmp.Or(strings.TrimSpace(f.name), m.BotsNewTitle()))
					f.soulDirty = true
					owner.markRolesDirty()
				})
			} else {
				ui.Show(func() bool {
					rw.formSig().Get()
					return strings.TrimSpace(f.memory) != ""
				}, func() {
					pressable(textButton(m.BotsMemoryClear())).OnClick(func() {
						f.memory = ""
						f.memoryDirty = true
						owner.markRolesDirty()
					})
				})
			}
		})

		fileName, hint := "SOUL.md", m.BotsSoulHint()
		if rw.docTab == 0 {
			fieldArea(&f.soul, m.BotsSoulPlaceholder(), sz(168)).Key("role-soul").OnChange(func() { f.soulDirty = true; rw.bumpForm() })
		} else {
			fileName, hint = "MEMORY.md", m.BotsMemoryHint()
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				var in *ui.TextInputElement
				ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					in = fieldInput(&f.memoryQuick, m.BotsMemoryQuickPlaceholder())
					in.Element.Key("role-memory-quick")
				})
				add := func() {
					if strings.TrimSpace(f.memoryQuick) == "" {
						return
					}
					f.memory = appendRoleMemoryNote(f.memory, f.memoryQuick)
					f.memoryQuick = ""
					f.memoryDirty = true
					owner.markRolesDirty()
				}
				in.OnChange(rw.bumpForm)
				in.OnSubmit(add)
				pressable(textButton(m.BotsChipAdd())).Disabled(func() bool {
					rw.formSig().Get()
					return strings.TrimSpace(f.memoryQuick) == ""
				}).OnClick(add)
			})
			fieldArea(&f.memory, m.BotsMemoryPlaceholder(), sz(152)).Key("role-memory").OnChange(func() { f.memoryDirty = true; rw.bumpForm() })
		}

		// 底部档案路径与说明：已保存机器人点击路径直接在访达中打开 bots/<id>/ 文件夹
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			pathLabel := "bots/<id>/" + fileName
			canOpen := f.id != "" && owner.home != ""
			if f.id != "" {
				pathLabel = "bots/" + f.id + "/" + fileName
			}
			link := ui.Row().Key("rw-doc-path-"+fileName).Style(style.Padding(2, 6), style.Gap(4), style.Radius(rSmall), style.Align(style.Center)).Role(ui.RoleButton).Label(pathLabel).Disabled(!canOpen)
			if canOpen {
				link.Focusable().Tooltip(m.CommonOpenInFinder()).Style(
					style.Cursor(style.CursorPointer), style.Background(style.Transparent), style.TextColor(style.Palette.TextMuted),
					style.Hover(style.Background(p.wash), style.TextColor(style.Palette.Text)), hoverColorTransition,
				)
			} else {
				link.Style(style.TextColor(p.faint))
			}
			link.Children(func() {
				ui.Icon(iconFolder).Style(style.FontSize(fsSmall), style.NoShrink(true))
				ui.Text(pathLabel).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true))
			})
			link.OnClick(func() {
				if canOpen {
					owner.openRoleDir(f.id)
				}
			})
			smallText(hint, p.faint, style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		})
	})
}

func (a *app) rolesDetailRepoPane(m locales.Messages) {
	owner := a.rolesOwner()
	_, p := curPalette()
	rw := &owner.rolesWin

	idx := slices.IndexFunc(owner.roles.repoRoles, func(dr roleDiscovered) bool { return dr.SourcePath == rw.selectedRepoPath })
	if idx < 0 {
		ui.Column().Style(style.Padding(24, 16), style.Align(style.Center)).Children(func() {
			bodyText(m.BotsRepoEmpty(), style.TextColor(style.Palette.TextMuted))
		})
		return
	}
	dr := owner.roles.repoRoles[idx]
	r := dr.Bot

	rolesDetailHeader("rw-repo-head", func() {
		owner.roleAvatar(r, tileMedium())
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				titleText(r.Name, fsTitle)
				rolePolicyBadge(m, r.Permission, r.Sandbox)
			})
			mutedText(dr.SourcePath, style.SingleLine(true))
		})
		pressable(accentButton(m.BotsRepoImport())).Disabled(owner.roles.busy).OnClick(func() {
			owner.importRepoRole(m, dr)
			owner.markDirty()
		})
	})

	hline()

	ui.ScrollView().Key("rw-repo-scroll").TrackScroll(owner.rolesWin.detailScroll.get("repo:"+owner.rolesWin.selectedRepoPath)).Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Padding(16), style.Gap(12)).Children(func() {
			rolesSectionCard(8, func() {
				if r.Agent != "" {
					mutedText(m.BotsAgentLabel() + ": " + agentTitle(r.Agent))
				}
				if r.Description != "" {
					bodyText(r.Description, style.LineHeight(1.5))
				}
				if len(r.WritePaths) > 0 {
					ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
						for _, wp := range r.WritePaths {
							ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.fill)).Children(func() {
								ui.Text(wp).Style(style.FontSize(fsSmall), style.Font(monoFont))
							})
						}
					})
				}
			})
			if dr.Soul != "" {
				rolesSectionCard(8, func() {
					rolesFieldLabel(m.BotsSoulTab())
					ui.Text(dr.Soul).Style(style.FontSize(fsSmall), style.LineHeight(1.5)).Selectable()
				})
			}
		})
	})
}

// roleEditorBasicFields 渲染角色基础身份与引擎表单（含单行「一句话简介」）。
func (a *app) roleEditorBasicFields(m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	t, p := curPalette()
	if owner.loaded && f.wsID != "" && owner.workspace(f.wsID) == nil {
		f.wsID = ""
	}
	choices := owner.discussionAgentChoices()
	if f.agent != "" && !slices.Contains(choices, f.agent) {
		choices = append(choices, f.agent)
	}

	ui.Column().Style(style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
			previewSHA := f.avatar
			if f.avatarRemove {
				previewSHA = ""
			}
			previewRef := previewSHA
			if f.avatarPreview != nil {
				previewRef = ""
			}
			winkfoldClickablePreview("role-avatar-preview", full(tileLarge()), m.AvatarPresetChoose(), f.busy, func() {
				f.avatarPicker.toggle(previewRef, winkfold.DefaultPackBot)
				owner.markRolesDirty()
			}, func() {
				ui.DynamicOn(func() string {
					owner.rolesWin.formSig().Get()
					return f.name
				}, func(name string) {
					owner.roleAvatarView(f.avatarPreview, previewSHA, f.id, name, f.color, tileLarge(), nil)
				})
			})
			ui.Column().Style(style.Gap(6), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				hasCustom := f.avatarPreview != nil || (f.avatar != "" && !f.avatarRemove)
				setPresetAvatar := func(ref string) {
					f.avatar, f.avatarData, f.avatarPreview, f.avatarRemove = ref, nil, nil, false
					owner.markRolesDirty()
				}
				winkfoldActionBar(winkfoldActionOpts{
					key:         "role-avatar",
					picker:      &f.avatarPicker,
					currentRef:  previewRef,
					defaultPack: winkfold.DefaultPackBot,
					pickLabel:   m.BotsAvatarChoose(),
					picking:     f.avatarPicking,
					disabled:    f.busy,
					hasCustom:   hasCustom,
					resetLabel:  m.BotsAvatarRemove(),
					dangerReset: true,
					onRandom:    setPresetAvatar,
					onPickImage: func() { f.avatarPicking = true; owner.markRolesDirty(); go owner.pickRoleAvatar(m, f.seq) },
					onReset: func() {
						f.avatar, f.avatarData, f.avatarPreview, f.avatarRemove = "", nil, nil, true
						owner.markRolesDirty()
					},
				})
			})
		})
		previewRef := f.avatar
		if f.avatarRemove || f.avatarPreview != nil {
			previewRef = ""
		}
		winkfoldPickerPanel("role-avatar-wf", &f.avatarPicker, previewRef, winkfold.DefaultPackBot, true, func(ref string) {
			f.avatar, f.avatarData, f.avatarPreview, f.avatarRemove = ref, nil, nil, false
			owner.markRolesDirty()
		})

		ui.Row().Style(style.Gap(12)).Children(func() {
			ui.Column().Style(style.Gap(4), style.Grow(1), style.Basis(0)).Children(func() {
				rolesFieldLabel(m.BotsNameLabel())
				fieldInput(&f.name, m.BotsNamePlaceholder()).Key("role-name").OnChange(owner.rolesWin.bumpForm)
			})
			ui.Column().Style(style.Gap(4), style.Grow(1), style.Basis(0)).Children(func() {
				rolesFieldLabel(m.BotsSummaryLabel())
				fieldInput(&f.desc, "").Key("role-desc").OnChange(owner.rolesWin.bumpForm)
			})
		})

		ui.Column().Style(style.Gap(6)).Children(func() {
			rolesFieldLabel(m.BotsColorLabel())
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				for i := range store.BotColorCount {
					idx := i
					dot := ui.Box().Key(fmt.Sprintf("role-color-%d", idx)).Style(style.Width(sz(24)), style.Height(sz(24)), style.Radius(full(sz(24))), style.Background(dataColor(t, idx)), style.Align(style.Center), style.Justify(style.Center)).Role(ui.RoleButton).Focusable()
					if store.NormalizeBotColor(f.color) == idx {
						dot.Children(func() { styledIcon(iconCheck, fsSmall, white) })
					}
					dot.OnClick(func() { f.color = idx; owner.markRolesDirty() })
				}
			})
		})

		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				rolesFieldLabel(m.BotsAgentLabel())
				ui.Spacer()
				if f.agent != "" {
					clearBtn := ui.Box().Key("role-agent-clear").Style(
						style.Padding(2, 6), style.Radius(rSmall),
						style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
					).Role(ui.RoleButton).Focusable()
					clearBtn.Children(func() { mutedText(m.BotsAgentClear()) })
					clearBtn.OnClick(func() {
						f.agent, f.model, f.modelLabel, f.effort = "", "", "", ""
						f.modelDirty = true
						owner.markRolesDirty()
					})
				}
			})
			if len(choices) == 0 {
				bodyText(m.TasksNoAgents(), style.TextColor(style.Palette.TextMuted))
			} else {
				owner.agentModelPicker(agentModelPickerOpts{
					key:       "role-agent-model",
					label:     m.BotsAgentLabel(),
					choices:   choices,
					curAgent:  f.agent,
					curPref:   agentLaunchPref{Model: f.model, ModelLabel: f.modelLabel, Effort: f.effort},
					fullWidth: true,
					hideFast:  true,
					disabled:  f.busy,
					onDirty:   owner.markRolesDirty,
					onSelect: func(ag string, pref agentLaunchPref, _, _, _, _ bool) {
						f.agent = ag
						f.model, f.modelLabel, f.effort = pref.Model, pref.ModelLabel, pref.Effort
						f.modelDirty = true
						if ag != "" && !agent.SupportsHardReadOnly(ag) && f.permIdx == 0 {
							f.permIdx = 1
						}
						owner.markRolesDirty()
					},
				})
			}
		})

		ui.Column().Style(style.Gap(6)).Children(func() {
			rolesFieldLabel(m.BotsPermLabel())
			segmented(&f.permIdx, m.BotsPermLabel(),
				m.BotsPermReadOnly(), m.BotsPermAsk(), m.BotsPermWorkspace(), m.BotsPermSkip()).OnChange(func() {
				if f.agent != "" && !agent.SupportsHardReadOnly(f.agent) && f.permIdx == 0 {
					f.permIdx = 1
				}
				owner.markRolesDirty()
			})
			if f.agent != "" && !agent.SupportsHardReadOnly(f.agent) && f.permIdx == 0 {
				f.permIdx = 1
			}
			switch f.permIdx {
			case 2:
				mutedText(m.BotsPermWorkspaceHint(), style.LineHeight(1.5))
			case 3:
				mutedText(m.BotsPermSkipHint(), style.LineHeight(1.5))
			}
		})

		ui.Column().Style(style.Gap(4)).Children(func() {
			rolesFieldLabel(m.BotsWorkspaceLabel())
			wsChoices := []workspaceChoice{{id: "", value: "", title: m.BotsWorkspaceNone()}}
			for _, proj := range owner.projects {
				for _, w := range owner.byProject[proj.ID] {
					wsChoices = append(wsChoices, workspaceChoice{id: w.ID, value: w.ID, title: owner.workspaceLabel(m, w)})
				}
			}
			chooseWorkspaceTitle(&f.wsID, wsChoices, owner.markRolesDirty)
		})
	})
}

func (a *app) populateRoleForm(r *store.Bot) {
	owner := a.rolesOwner()
	owner.roles.aiSeq++
	owner.roles.form.seq++
	seq := owner.roles.form.seq
	choices := owner.discussionAgentChoices()
	if r == nil {
		defaultAgent := ""
		if len(choices) > 0 {
			defaultAgent = choices[0]
		}
		owner.roles.form = roleFormState{
			seq:          seq,
			agent:        defaultAgent,
			permIdx:      1,
			origPermIdx:  1,
			color:        store.NormalizeBotColor(len(owner.roles.list)),
			soulLoaded:   true,
			memoryLoaded: true,
		}
		owner.roles.form.savedSnap = snapshotRoleForm(&owner.roles.form)
		if defaultAgent != "" {
			owner.ensureAgentModels(defaultAgent, false)
		}
		return
	}

	ag := r.Agent
	dispModel, dispEffort := r.Model, r.Effort
	if ag == "antigravity" && dispModel != "" && dispEffort == "" {
		if base, ef, ok := agent.SplitAntigravityModelEffort(dispModel); ok {
			dispModel, dispEffort = base, ef
		}
	} else if ag == "opencode" && dispModel != "" && dispEffort == "" {
		if base, ef, ok := agent.SplitOpenCodeModelVariant(dispModel); ok {
			dispModel, dispEffort = base, ef
		}
	}
	if ag != "" && dispModel != "" {
		if cat, ok := owner.modelCatalogs[ag]; ok {
			if selID, ef, _ := agent.MatchModelSelection(cat, agent.Model{Name: dispModel, Effort: dispEffort}); selID != "" {
				dispModel = selID
				if ef != "" {
					dispEffort = ef
				}
			}
		}
	}
	wsID := r.DefaultWorkspaceID
	if owner.loaded && wsID != "" && owner.workspace(wsID) == nil {
		wsID = ""
	}
	presetIdx := rolePolicyPresetIndex(r.Permission, r.Sandbox)
	owner.roles.form = roleFormState{
		seq:               seq,
		id:                r.ID,
		name:              r.Name,
		desc:              r.Description,
		agent:             ag,
		model:             dispModel,
		effort:            dispEffort,
		origAgent:         ag,
		origModel:         r.Model,
		origEffort:        r.Effort,
		permIdx:           presetIdx,
		origPermIdx:       presetIdx,
		origSandbox:       r.Sandbox,
		color:             store.NormalizeBotColor(r.Color),
		avatar:            r.Avatar,
		wsID:              wsID,
		readOnlyHosts:     slices.Clone(r.ReadOnlyHosts),
		trustedScripts:    slices.Clone(r.TrustedScripts),
		allowedMCPServers: slices.Clone(r.AllowedMCPServers),
		allowedPlugins:    slices.Clone(r.AllowedPlugins),
		writePaths:        slices.Clone(r.WritePaths),
		syncedDigest:      roleBotDigest(*r),
	}
	owner.roles.form.savedSnap = snapshotRoleForm(&owner.roles.form)
	if ag != "" {
		owner.ensureAgentModels(ag, false)
	}
}
