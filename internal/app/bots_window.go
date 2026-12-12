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
	Squads          []store.BotSquadUsage      `json:"squads"`
	Schedules       []roleScheduleUsageItem    `json:"schedules"`
	LarkBots        []roleLarkUsageItem        `json:"larkBots"`
	Terminals       []roleTerminalUsageItem    `json:"terminals"`
	DeleteBlockedBy []string                   `json:"deleteBlockedBy,omitempty"`
}

func (u roleUsageSnapshot) total() int {
	return len(u.Discussions) + len(u.Squads) + len(u.Schedules) + len(u.LarkBots) + len(u.Terminals)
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
	selectedSquadID  string // "" | roleDraftID | 小队 ID
	selectedRepoPath string
	squadIsolateWT   bool
	docTab           int // 0=SOUL.md | 1=MEMORY.md

	detailSeq        uint64
	detailLoading    bool
	usage            roleUsageSnapshot
	botChatOpening   string
	botChatResetting string

	confirming           bool
	confirmTitle         string
	confirmBody          string
	confirmVerb          string
	confirmDanger        bool
	confirmBlocked       bool
	confirmSecondaryVerb string
	confirmDo            func()
	confirmSecondaryDo   func()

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
	if owner != nil && owner.rolesWin.win != nil {
		owner.rolesWin.win.Invalidate()
	}
}

func (a *app) focusMainWindow() {
	owner := a.windowOwner()
	if owner == nil || owner.win == nil || owner.screenSaverBlocking() {
		return
	}
	owner.win.Show()
	owner.win.Focus()
	owner.win.Invalidate()
}

func (a *app) presentRolesMenu(items []ui.MenuEntry, x, y float32, choose func(id int)) {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	owner.rolesWin.sysMenu = sysMenu{items: items, choose: choose, st: menuState{open: true, x: x, y: y}}
}

func (a *app) rolesSysMenuView(c *ui.Context) {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	sm := &owner.rolesWin.sysMenu
	if !sm.st.open {
		return
	}
	choose := sm.choose
	contextMenuAt(c, &sm.st, func(m *popMenu) {
		addEntries(m, sm.items, func(id int) {
			owner.update(func() { choose(id) })
		})
	})
}

func (a *app) openRolesWindow() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	rw := &owner.rolesWin
	rw.open = true
	owner.loadRoles()
	owner.loadSquads()
	if !owner.lark.loaded && !owner.lark.loading && owner.c != nil {
		owner.loadLark()
	}
	wsID := owner.defaultRepoScanWorkspaceID()
	if wsID != "" {
		owner.loadRepoRoles(wsID, false)
	}
	wsPath := ""
	if w := owner.workspace(owner.selected); w != nil {
		wsPath = w.Path
	}
	owner.ensureRoleSkillOptions(wsPath)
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
		rw.win.Invalidate()
		owner.win.Invalidate()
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
		win.Invalidate()
	})
	win.OnRestore(func() {
		rw.open = true
		win.Invalidate()
	})
	win.OnFocus(func() {
		rw.focused = true
		rw.blurAt = time.Time{}
		owner.refreshSelectedRoleUsage()
		win.Invalidate()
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
			win.Invalidate()
		}
	})
	win.OnClosed(func() {
		owner.resetRolesWindowClosedState()
		if owner.win != nil {
			owner.win.Invalidate()
		}
	})
	if !owner.screenSaverBlocking() {
		rw.hiddenBySS = false
		win.Show()
		win.Focus()
	} else {
		rw.hiddenBySS = true
	}
	owner.win.Invalidate()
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
	if owner.win != nil {
		owner.win.Invalidate()
	}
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
	rw.sysMenu = sysMenu{}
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
	if rw.selectedSquadID != roleDraftID {
		if rw.selectedSquadID == "" || !slices.ContainsFunc(owner.roles.squads, func(s store.Squad) bool { return s.ID == rw.selectedSquadID }) {
			if len(owner.roles.squads) > 0 {
				owner.selectSquadInWindow(owner.roles.squads[0].ID)
			} else {
				rw.selectedSquadID = ""
			}
		} else if owner.roles.squadForm.id != rw.selectedSquadID {
			owner.selectSquadInWindow(rw.selectedSquadID)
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

func (a *app) selectSquadInWindow(squadID string) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	idx := slices.IndexFunc(owner.roles.squads, func(s store.Squad) bool { return s.ID == squadID })
	if idx < 0 {
		return
	}
	sq := owner.roles.squads[idx]
	owner.rolesWin.selectedSquadID = sq.ID
	owner.populateSquadForm(&sq)
}

func (a *app) startNewSquadDraftInWindow() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.rolesWin.tab = 1
	owner.rolesWin.selectedSquadID = roleDraftID
	owner.populateSquadForm(nil)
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
			Role   store.Bot         `json:"role"`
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
			f.soulLoaded = true
			f.memoryLoaded = true
			if !f.memoryDirty {
				f.memory = out.Memory
			}
			if !f.soulDirty {
				soul := out.Soul
				// 未迁移老角色（SOUL.md 为空且 Description 为多行或超长）：自动预填到 SOUL.md 并提取首行作简介
				if strings.TrimSpace(soul) == "" && isLegacyMultilineRoleDesc(f.desc) {
					f.soul = f.desc
					f.desc = firstRoleSummaryForUI(f.desc)
					f.legacyMigrated = true
				} else {
					f.soul = soul
					f.legacyMigrated = false
				}
			}
			f.savedSnap = snapshotRoleForm(f)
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
		strings.Join(f.skills, "\x1f"),
		strings.Join(f.writePaths, "\x1f"),
		strings.Join(f.readOnlyHosts, "\x1f"),
		strings.Join(f.trustedScripts, "\x1f"),
		f.soul,
		f.memory,
	}, "\x1e")
}

func snapshotSquadForm(sf *squadFormState) string {
	if sf == nil {
		return ""
	}
	return strings.Join([]string{
		sf.id, sf.name, sf.desc,
		fmt.Sprintf("%d:%t:%s", sf.modeIdx, sf.autoHandoff, sf.leadBotID),
		strings.Join(sf.roleIDs, "\x1f"),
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
	rw.confirmBody = m.BotsDiscardBody()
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
		if rw.selectedBotID == roleDraftID {
			rw.selectedBotID = ""
		}
		if rw.selectedSquadID == roleDraftID {
			rw.selectedSquadID = ""
		}
		owner.roles.form.savedSnap = ""
		owner.roles.squadForm.savedSnap = ""
		owner.closeLarkBotEditor()
		owner.closeLarkChatEditor()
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

func (a *app) rolesConfirmDialog(c *ui.Context) {
	owner := a.rolesOwner()
	rw := &owner.rolesWin
	if !rw.confirming {
		return
	}
	open := true
	ui.Modal(c.Key("roles-confirm"), &open, func() {
		t, m := c.Theme(), L(c)
		ui.Column(c).Width(sz(400)).Gap(12).Children(func() {
			titleText(c, rw.confirmTitle, fsTitle)
			if rw.confirmBody != "" {
				ui.Text(c, rw.confirmBody).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5).Wrap()
			}
			ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
				if !rw.confirmBlocked {
					if pressable(textButton(c.Key("rc-cancel"), m.CommonCancel())).Clicked() {
						rw.confirming = false
						rw.confirmDo = nil
						rw.confirmSecondaryDo = nil
					}
				}
				if rw.confirmSecondaryVerb != "" && rw.confirmSecondaryDo != nil {
					if pressable(accentButton(c.Key("rc-secondary"), rw.confirmSecondaryVerb)).Clicked() {
						do := rw.confirmSecondaryDo
						rw.confirming = false
						rw.confirmDo = nil
						rw.confirmSecondaryDo = nil
						do()
					}
				}
				var okBtn ui.Element
				if rw.confirmDanger && !rw.confirmBlocked {
					okBtn = pillDangerButton(c.Key("rc-ok"), rw.confirmVerb)
				} else {
					okBtn = accentButton(c.Key("rc-ok"), rw.confirmVerb)
				}
				if pressable(okBtn).Clicked() {
					do := rw.confirmDo
					rw.confirming = false
					rw.confirmDo = nil
					rw.confirmSecondaryDo = nil
					if do != nil {
						do()
					}
				}
			})
		})
	})
	if !open {
		rw.confirming = false
		rw.confirmDo = nil
		rw.confirmSecondaryDo = nil
	}
}

// rolesWindowView 渲染独立全局「角色与小队」窗口：顶栏 Tab + 单一主按钮 + 左栏列表 / 右栏直接编辑详情。
func (a *app) rolesWindowView(c *ui.Context) {
	owner := a.rolesOwner()
	owner.runPending()
	c.SetTheme(posseTheme(c.Theme().Dark))
	if c.Vibrancy() && normalizeThemeMaterial(owner.state.ThemeMaterial) != themeMaterialSolid {
		c.Root().Background(ui.Transparent)
	}
	c.PresentMenus(owner.presentRolesMenu)
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	sideBg, _, canvasBg := chromeColors(c, owner.state.ThemeMaterial)
	rw := &owner.rolesWin
	owner.ensureRolesSelection()

	if owner.roles.notice != "" && !owner.roles.noticeUntil.IsZero() && time.Now().After(owner.roles.noticeUntil) {
		owner.roles.notice = ""
		owner.roles.noticeUntil = time.Time{}
	}

	ui.Column(c).Fill().Children(func() {
		// 顶栏（仅空白拖拽区挂 DragWindow，避免拦截 Tab 与按钮点击；红绿灯占位宽由独立 Box 提供以符合间距阶梯）
		ui.Row(c.Key("rw-topbar")).Height(sz(48)).Shrink(0).Padding(0, 16).Gap(12).AlignItems(ui.Center).
			Background(sideBg).Children(func() {
			ui.Box(c).Width(sz(72)).Height(sz(48)).Shrink(0).DragWindow()
			tabLabels := []string{
				fmt.Sprintf("%s (%d)", m.BotsModalTabRoles(), len(owner.roles.list)),
				fmt.Sprintf("%s (%d)", m.BotsTabLarkApps(), len(owner.lark.bots)),
				fmt.Sprintf("%s (%d)", m.BotsTabRepo(), len(owner.roles.repoRoles)),
			}
			tabIdx := rw.tab
			segmented(c.Key("rw-tabs"), &tabIdx, m.BotsWindowTitle(), tabLabels...)
			if tabIdx != rw.tab {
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
				})
			}

			ui.Spacer(c).Height(sz(48)).DragWindow()

			if owner.roles.notice != "" {
				ui.Box(c).Padding(4, 8).Radius(rSmall).Background(soft(t, p.sage)).Children(func() {
					ui.Text(c, owner.roles.notice).FontSize(fsSmall).TextColor(p.sage).SingleLine()
				})
			}

			switch rw.tab {
			case 0:
				if pressable(accentButton(c.Key("rw-add-role"), m.BotsNew())).Disabled(owner.roles.form.busy || owner.roles.form.aiBusy).Clicked() {
					owner.guardRolesWindowLeave(func() {
						owner.startNewRoleDraftInWindow()
					})
				}
			case 1:
				if iconButton(c.Key("rw-lark-refresh"), iconRefresh, m.LarkRefresh()).Tooltip(m.LarkRefresh()).Clicked() {
					owner.loadLark()
				}
				if pressable(accentButton(c.Key("rw-add-lark"), m.LarkAddBot())).Clicked() {
					owner.startNewLarkBot()
				}
			}
		})

		hline(c)

		// 主体双栏 Master-Detail
		ui.Row(c).Grow(1).Basis(0).MinHeight(0).MinWidth(0).AlignItems(ui.Stretch).Children(func() {
			// 左栏：主列表
			ui.Column(c.Key("rw-master")).Width(sz(rolesMasterWidth)).Shrink(0).MinHeight(0).Padding(12).Gap(8).
				Background(sideBg).Children(func() {
				// 仓库发现 Tab 专属：内嵌工作区扫描选择器
				if rw.tab == 2 {
					owner.rolesRepoScanBar(c, m)
				}

				searchPH := m.BotsModalSearchPlaceholder()
				if rw.tab == 1 {
					searchPH = m.BotsLarkSearchPlaceholder()
				}
				in := fieldInput(c.Key("rw-search"), &rw.search, searchPH)
				if rw.focusSearch {
					in.AutoFocus()
					rw.focusSearch = false
				}

				ui.Scroll(c.Key("rw-master-scroll")).Grow(1).Basis(0).MinHeight(0).Children(func() {
					ui.Column(c).Gap(4).Children(func() {
						switch rw.tab {
						case 0:
							owner.rolesMasterRoleList(c, m)
						case 1:
							owner.rolesMasterLarkList(c, m)
						case 2:
							owner.rolesMasterRepoList(c, m)
						}
					})
				})

				// 底部导入推荐预设快捷入口（列表为空或随时补齐）
				if rw.tab == 0 {
					if pressable(textButton(c.Key("rw-presets-role"), m.BotsImportPresets())).Disabled(owner.roles.busy || owner.roles.form.busy).Clicked() {
						owner.importRolePresets(m)
					}
				}
			})

			vline(c)

			// 右栏：直接编辑详情（零二级跳转）
			ui.Column(c.Key("rw-detail")).Grow(1).Shrink(1).Basis(0).MinWidth(0).MinHeight(0).Background(canvasBg).Children(func() {
				if owner.roles.err != "" {
					ui.Box(c).Padding(12, 16, 0, 16).Children(func() {
						owner.rolesErrorBanner(c, m)
					})
				}
				switch rw.tab {
				case 0:
					owner.rolesDetailRolePane(c, m)
				case 1:
					owner.rolesDetailLarkPane(c, m)
				case 2:
					owner.rolesDetailRepoPane(c, m)
				}
			})
		})
	})

	owner.rolesConfirmDialog(c)
	owner.rolesSysMenuView(c)
}

func (a *app) rolesRepoScanBar(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t := c.Theme()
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
	ui.Column(c).Gap(4).Children(func() {
		ui.Text(c, m.BotsRepoScanLabel()).FontSize(fsSmall).TextColor(t.TextMuted)
		if chooseWorkspaceTitle(c.Key("rw-repo-ws"), &cur, choices) {
			owner.loadRepoRoles(cur, true)
		}
	})
}

func (a *app) rolesMasterRoleList(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	if rw.selectedBotID == roleDraftID {
		f := &owner.roles.form
		draftName := strings.TrimSpace(f.name)
		if draftName == "" {
			draftName = m.BotsNewTitle()
		}
		row := ui.Row(c.Key("rw-role-draft")).Padding(8, 8).Gap(8).Radius(rControl).AlignItems(ui.Center).
			Background(p.tint).BorderWidth(hairline).BorderColor(t.Accent).Role(ui.RoleTab).Checked(true).Focusable()
		row.Children(func() {
			draftAvatar := f.avatar
			if f.avatarRemove {
				draftAvatar = ""
			}
			owner.roleAvatarView(c, f.avatarPreview, draftAvatar, f.id, draftName, f.color, compactBox(), nil)
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, draftName).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
				ui.Text(c, rolesDraftSubLabel(m, f.agent)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
			})
			ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, p.honey)).Shrink(0).Children(func() {
				ui.Text(c, m.BotsDraftBadge()).FontSize(fsSmall).TextColor(p.honey).SingleLine()
			})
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
		bg := ui.Transparent
		border := ui.Transparent
		if active {
			bg = p.fill
			border = p.line
		}
		row := ui.Row(c.Key("rw-role-"+r.ID)).Padding(8, 8).Gap(8).Radius(rControl).AlignItems(ui.Center).
			BorderWidth(hairline).BorderColor(border).Role(ui.RoleTab).Checked(active).Focusable()
		if !active && row.Hovered() {
			bg = p.wash
		}
		row.Background(row.AnimateColor("bg", bg, hover))
		row.Children(func() {
			owner.roleAvatar(c, r, compactBox())
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, r.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
				sub := agentTitle(r.Agent)
				if r.Model != "" {
					if sub != "" {
						sub += " · " + r.Model
					} else {
						sub = r.Model
					}
				}
				if sub == "" {
					sub = m.BotsAgentClear()
				}
				ui.Text(c, sub).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
			})
			rolePermBadge(c, m, r.Permission)
		})
		if row.Clicked() && !active {
			targetID := r.ID
			owner.guardRolesWindowLeave(func() {
				owner.selectRoleInWindow(targetID)
			})
		}
	}
	if matched == 0 && rw.selectedBotID != roleDraftID {
		ui.Text(c, m.BotsModalNoMatches()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 8)
	}
}

func rolesDraftSubLabel(m locales.Messages, ag string) string {
	if ag == "" {
		return m.BotsDraftBadge()
	}
	return agentTitle(ag)
}

func (a *app) rolesMasterSquadList(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	if rw.selectedSquadID == roleDraftID {
		sf := &owner.roles.squadForm
		name := strings.TrimSpace(sf.name)
		if name == "" {
			name = m.BotsSquadNew()
		}
		ui.Row(c.Key("rw-sq-draft")).Padding(8, 8).Gap(8).Radius(rControl).AlignItems(ui.Center).
			Background(p.tint).BorderWidth(hairline).BorderColor(t.Accent).Children(func() {
			tile(c, iconDiscussion, compactBox(), p.tint, t.Accent)
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, name).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
				ui.Text(c, m.BotsDraftBadge()).FontSize(fsSmall).TextColor(p.honey).SingleLine()
			})
		})
	}

	q := strings.ToLower(strings.TrimSpace(rw.search))
	matched := 0
	for _, sq := range owner.roles.squads {
		sq := sq
		if q != "" && !strings.Contains(strings.ToLower(sq.Name), q) && !strings.Contains(strings.ToLower(sq.Description), q) {
			continue
		}
		matched++
		active := rw.selectedSquadID == sq.ID
		bg := ui.Transparent
		border := ui.Transparent
		if active {
			bg = p.fill
			border = p.line
		}
		row := ui.Row(c.Key("rw-sq-"+sq.ID)).Padding(8, 8).Gap(8).Radius(rControl).AlignItems(ui.Center).
			BorderWidth(hairline).BorderColor(border).Role(ui.RoleTab).Checked(active).Focusable()
		if !active && row.Hovered() {
			bg = p.wash
		}
		row.Background(row.AnimateColor("bg", bg, hover))
		row.Children(func() {
			tile(c, iconDiscussion, compactBox(), p.tint, t.Accent)
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, sq.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
				ui.Text(c, fmt.Sprintf("%s · %s", m.BotsSquadRolesSelected(len(sq.BotIDs)), squadModeLabel(m, sq.Mode))).
					FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
			})
		})
		if row.Clicked() && !active {
			targetID := sq.ID
			owner.guardRolesWindowLeave(func() {
				owner.selectSquadInWindow(targetID)
			})
		}
	}
	if matched == 0 && rw.selectedSquadID != roleDraftID {
		ui.Text(c, m.BotsSquadEmptyTitle()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 8)
	}
}

func (a *app) rolesMasterRepoList(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	q := strings.ToLower(strings.TrimSpace(rw.search))
	matched := 0
	for _, dr := range owner.roles.repoRoles {
		dr := dr
		if q != "" && !strings.Contains(strings.ToLower(dr.Role.Name), q) && !strings.Contains(strings.ToLower(dr.SourcePath), q) {
			continue
		}
		matched++
		active := rw.selectedRepoPath == dr.SourcePath
		bg := ui.Transparent
		border := ui.Transparent
		if active {
			bg = p.fill
			border = p.line
		}
		row := ui.Row(c.Key("rw-repo-"+dr.SourcePath)).Padding(8, 8).Gap(8).Radius(rControl).AlignItems(ui.Center).
			BorderWidth(hairline).BorderColor(border).Role(ui.RoleTab).Checked(active).Focusable()
		if !active && row.Hovered() {
			bg = p.wash
		}
		row.Background(row.AnimateColor("bg", bg, hover))
		row.Children(func() {
			owner.roleAvatar(c, dr.Role, compactBox())
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, dr.Role.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
				ui.Text(c, dr.SourcePath).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
			})
			rolePermBadge(c, m, dr.Role.Permission)
		})
		if row.Clicked() {
			rw.selectedRepoPath = dr.SourcePath
		}
	}
	if matched == 0 {
		ui.Text(c, m.BotsRepoEmpty()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 8)
	}
}

func (a *app) rolesDetailRolePane(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin
	if rw.selectedBotID == "" {
		owner.rolesEmptyState(c, m)
		return
	}
	isDraft := rw.selectedBotID == roleDraftID
	f := &owner.roles.form
	dirty := owner.rolesFormHasUnsaved()

	// 详情头部
	ui.Row(c.Key("rw-role-head")).Padding(12, 16).Gap(12).AlignItems(ui.Center).Shrink(0).Children(func() {
		previewSHA := f.avatar
		if f.avatarRemove {
			previewSHA = ""
		}
		titleName := strings.TrimSpace(f.name)
		if titleName == "" {
			titleName = m.BotsNewTitle()
		}
		owner.roleAvatarView(c, f.avatarPreview, previewSHA, f.id, titleName, f.color, tileMedium(), nil)
		ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				titleText(c, titleName, fsTitle)
				rolePermBadge(c, m, rolePermFromIndex(f.permIdx))
				if isDraft {
					ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, p.honey)).Shrink(0).Children(func() {
						ui.Text(c, m.BotsDraftBadge()).FontSize(fsSmall).TextColor(p.honey).SingleLine()
					})
				} else if dirty || f.legacyMigrated {
					ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, p.honey)).Shrink(0).Children(func() {
						ui.Text(c, m.BotsUnsavedBadge()).FontSize(fsSmall).TextColor(p.honey).SingleLine()
					})
				}
			})
			if !isDraft && f.id != "" {
				ui.Text(c, f.id).FontSize(fsSmall).TextColor(p.faint).SingleLine()
			}
		})

		if isDraft {
			if pressable(textButton(c.Key("rw-draft-cancel"), m.CommonCancel())).Disabled(f.busy || f.aiBusy).Clicked() {
				rw.selectedBotID = ""
				owner.ensureRolesSelection()
			}
			if pressable(accentButton(c.Key("rw-draft-save"), m.CommonSave())).Disabled(f.busy || f.aiBusy || strings.TrimSpace(f.name) == "").Clicked() {
				owner.saveRoleForm()
			}
		} else {
			if pressable(textButton(c.Key("rw-open-dm"), m.BotsOpenDirectChat())).Clicked() {
				owner.openBotDirectChat(f.id)
			}
			// 动作级工作区下拉：「启动终端 ▾」
			owner.roleStartTerminalMenuButton(c, m, f.id)
			if dirty || f.legacyMigrated {
				if pressable(accentButton(c.Key("rw-role-save"), m.CommonSave())).Disabled(f.busy || strings.TrimSpace(f.name) == "").Clicked() {
					owner.saveRoleForm()
				}
			}
			if pressable(pillDangerButton(c.Key("rw-role-del"), m.CommonDelete())).Disabled(f.busy || owner.roles.busy).Clicked() {
				owner.confirmDeleteRoleInWindow(m, f.id, titleName)
			}
		}
	})

	hline(c)

	ui.Scroll(c.Key("rw-role-scroll")).Grow(1).Basis(0).MinHeight(0).Children(func() {
		ui.Column(c).Padding(16).Gap(16).Disabled(f.busy).Children(func() {
			if f.err != "" {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, f.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
				})
			}
			if f.legacyMigrated {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, p.honey)).Children(func() {
					ui.Text(c, m.BotsLegacyMigratedNotice()).FontSize(fsSmall).TextColor(p.honey).Wrap()
				})
			}

			// 1. 新建草稿顶部：内置 AI 生成角色草稿条（仅预填不直接入库）
			if isDraft {
				owner.rolesAIGenerateCard(c, m, f)
			}

			// 2. 既有机器人顶部：「飞书派驻」原地管理卡片 + 「正在使用（role.usage）」反查卡片
			if !isDraft && f.id != "" {
				owner.roleLarkDeployCard(c, m, f.id, strings.TrimSpace(f.name), f.memory)
				owner.rolesUsageCard(c, m)
			}

			// 3. 基础身份与引擎卡片
			owner.rolesBasicIdentityCard(c, m, f)

			// 4. 角色双文件档案卡片（SOUL.md | MEMORY.md）
			owner.rolesDocsCard(c, m, f)

			// 5. 能力与安全边界卡片（Skills / WritePaths / ReadOnlyHosts / TrustedScripts）
			settingsGroupCard(c).Padding(12, 16).Gap(12).Children(func() {
				ui.Text(c, m.BotsEditTabCaps()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				owner.roleEditorCapabilitiesTab(c, m, f)
			})
		})
	})
}

func (a *app) roleStartTerminalMenuButton(c *ui.Context, m locales.Messages, roleID string) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	btn := ui.Row(c.Key("rw-launch-term")).MinHeight(buttonBox()).Padding(4, 12).Gap(6).Radius(rControl).
		AlignItems(ui.Center).BorderWidth(hairline).BorderColor(p.line).Role(ui.RoleButton).Label(m.BotsStartTerminalBtn()).Focusable()
	bg := p.fill
	if btn.Hovered() {
		bg = p.fillHi
	}
	btn.Background(btn.AnimateColor("bg", bg, hover))
	pressable(btn)
	btn.Children(func() {
		ui.Text(c, m.BotsStartTerminalBtn()).FontSize(fsBody).FontWeight(fwMedium).TextColor(t.Text).SingleLine()
		ui.Icon(c, iconDown).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
	})
	menuButton(c, btn, func(pm *popMenu) {
		count := 0
		for _, proj := range owner.projects {
			for _, w := range owner.byProject[proj.ID] {
				w := w
				count++
				it := pm.Item(owner.workspaceLabel(m, w))
				if w.ID == owner.selected {
					it.Tail(func() {
						ui.Box(c).Padding(2, 6).Radius(rSmall).Background(p.tint).Children(func() {
							ui.Text(c, m.BotsCurrentWorkspaceTag()).FontSize(fsSmall).TextColor(t.Accent).SingleLine()
						})
					})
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
	if u.BotID == roleID && len(u.Squads) > 0 {
		names := make([]string, 0, len(u.Squads))
		for _, sq := range u.Squads {
			names = append(names, sq.Name)
		}
		notes = append(notes, m.BotsUsageSquadBadge()+": "+strings.Join(names, ", "))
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

func (a *app) rolesAIGenerateCard(c *ui.Context, m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	ui.Column(c.Key("rw-ai-card")).Gap(6).Children(func() {
		box := ui.Row(c).MinHeight(sz(36)).Padding(4, 4, 4, 12).Gap(8).Radius(rCard).
			Background(p.card).AlignItems(ui.Center)
		var in ui.Element
		btnText := m.BotsAIGenAction()
		if f.aiBusy {
			btnText = m.BotsAIGenRunning()
		}
		canGen := !f.aiBusy && strings.TrimSpace(f.aiPrompt) != ""
		runGen := func() {
			owner.generateRoleFromPrompt(m, string(c.Locale()))
		}
		box.Children(func() {
			ui.Icon(c, iconSkill).FontSize(smallIcon()).TextColor(p.faint).Shrink(0)
			in = ui.TextInputBase(c.Key("role-ai-prompt"), &f.aiPrompt).
				Placeholder(m.BotsAIGenPlaceholder()).Label(m.BotsAIGenPlaceholder()).
				FontSize(fsBody).Grow(1).Shrink(1).MinWidth(0).Disabled(f.aiBusy)
			if in.Submitted() && canGen {
				runGen()
			}
			if pressable(compactButton(c.Key("role-ai-btn"), btnText)).Disabled(!canGen).Clicked() {
				runGen()
			}
		})
		fieldBorder(box, in.Focused(), p.line, t.Focus)
		if f.aiNotice != "" {
			ui.Text(c, f.aiNotice).FontSize(fsSmall).TextColor(p.sage).Wrap()
		}
	})
}

func (a *app) rolesUsageCard(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin
	u := rw.usage
	settingsGroupCard(c.Key("rw-usage-card")).Padding(12, 16).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.BotsUsageTitle()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
			ui.Spacer(c)
			if rw.detailLoading {
				ui.Text(c, m.BotsMemoryLoading()).FontSize(fsSmall).TextColor(p.faint)
			}
		})
		if u.total() == 0 {
			ui.Text(c, m.BotsUsageEmpty()).FontSize(fsSmall).TextColor(p.faint).Wrap()
			return
		}
		ui.Row(c).Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
			for _, d := range u.Discussions {
				d := d
				chip := ui.Row(c.Key("ru-disc-"+d.Key)).Padding(4, 8).Gap(6).Radius(rSmall).AlignItems(ui.Center).
					Background(p.fill).BorderWidth(hairline).BorderColor(p.line).Role(ui.RoleButton).Focusable()
				if chip.Hovered() {
					chip.BorderColor(t.Accent)
				}
				chip.Children(func() {
					ui.Text(c, m.BotsUsageDiscBadge()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).SingleLine()
					ui.Text(c, d.Title).FontSize(fsSmall).SingleLine()
				})
				if chip.Clicked() {
					owner.openDiscussion(d.Key)
					owner.focusMainWindow()
				}
			}
			for _, sc := range u.Schedules {
				ui.Row(c.Key("ru-sc-"+sc.ID)).Padding(4, 8).Gap(6).Radius(rSmall).AlignItems(ui.Center).
					Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, m.BotsUsageSchedBadge()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Danger).SingleLine()
					ui.Text(c, sc.Name).FontSize(fsSmall).TextColor(t.Danger).SingleLine()
				})
			}
			for i, b := range u.LarkBots {
				b := b
				chip := ui.Row(c.Key(fmt.Sprintf("ru-lark-%d", i))).Padding(4, 8).Gap(6).Radius(rSmall).AlignItems(ui.Center).
					Background(soft(t, t.Danger)).Role(ui.RoleButton).Focusable()
				chip.Children(func() {
					ui.Text(c, m.BotsUsageLarkBadge()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Danger).SingleLine()
					ui.Text(c, b.Label).FontSize(fsSmall).TextColor(t.Danger).SingleLine()
				})
				if chip.Clicked() {
					owner.openRolesWindowToLark(b.BotID)
				}
			}
			for _, tm := range u.Terminals {
				tm := tm
				chip := ui.Row(c.Key("ru-term-"+tm.ID)).Padding(4, 8).Gap(6).Radius(rSmall).AlignItems(ui.Center).
					Background(p.fill).BorderWidth(hairline).BorderColor(p.line).Role(ui.RoleButton).Focusable()
				if chip.Hovered() {
					chip.BorderColor(t.Accent)
				}
				chip.Children(func() {
					ui.Text(c, m.BotsUsageTermBadge()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).SingleLine()
					ui.Text(c, cmp.Or(tm.Title, tm.ID)).FontSize(fsSmall).SingleLine()
				})
				if chip.Clicked() {
					owner.openTerminal(tm.WorkspaceID, tm.ID)
					owner.focusMainWindow()
				}
			}
		})
	})
}

func (a *app) rolesBasicIdentityCard(c *ui.Context, m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	t := c.Theme()
	settingsGroupCard(c.Key("rw-basic-card")).Padding(12, 16).Gap(12).Children(func() {
		ui.Text(c, m.BotsEditTabBase()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
		owner.roleEditorBasicFields(c, m, f)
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

func (a *app) rolesDocsCard(c *ui.Context, m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	settingsGroupCard(c.Key("rw-docs-card")).Padding(12, 16).Gap(12).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			segmented(c.Key("rw-doc-tabs"), &rw.docTab, m.BotsSoulTab(), m.BotsSoulTab(), m.BotsMemoryTab())
			ui.Spacer(c)
			curText := f.soul
			if rw.docTab == 1 {
				curText = f.memory
			}
			ui.Text(c, m.BotsDocBudget(len(strings.TrimSpace(curText)))).FontSize(fsSmall).TextColor(p.faint).FontFeatures("tnum")
			if rw.docTab == 0 {
				if pressable(textButton(c.Key("rw-soul-tpl"), m.BotsSoulInsertTemplate())).Clicked() {
					name := cmp.Or(strings.TrimSpace(f.name), m.BotsNewTitle())
					f.soul = m.BotsSoulTemplateBody(name)
					f.soulDirty = true
				}
			} else if strings.TrimSpace(f.memory) != "" {
				if pressable(textButton(c.Key("rw-mem-clear"), m.BotsMemoryClear())).Clicked() {
					f.memory = ""
					f.memoryDirty = true
				}
			}
		})

		fileName := "SOUL.md"
		hint := m.BotsSoulHint()
		if rw.docTab == 0 {
			prev := f.soul
			fieldArea(c.Key("rw-soul-body"), &f.soul, m.BotsSoulPlaceholder(), sz(168))
			if f.soul != prev {
				f.soulDirty = true
			}
		} else {
			fileName = "MEMORY.md"
			hint = m.BotsMemoryHint()
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				var in ui.Element
				ui.Box(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
					in = fieldInput(c.Key("rw-mem-quick"), &f.memoryQuick, m.BotsMemoryQuickPlaceholder())
				})
				add := func() {
					if strings.TrimSpace(f.memoryQuick) == "" {
						return
					}
					f.memory = appendRoleMemoryNote(f.memory, f.memoryQuick)
					f.memoryQuick = ""
					f.memoryDirty = true
				}
				if in.Submitted() {
					add()
				}
				if pressable(textButton(c.Key("rw-mem-add"), m.BotsChipAdd())).Disabled(strings.TrimSpace(f.memoryQuick) == "").Clicked() {
					add()
				}
			})
			prev := f.memory
			fieldArea(c.Key("rw-mem-body"), &f.memory, m.BotsMemoryPlaceholder(), sz(152))
			if f.memory != prev {
				f.memoryDirty = true
			}
		}

		// 底部档案路径与说明：已保存机器人点击路径直接在访达中打开 bots/<id>/ 文件夹
		ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			pathLabel := "bots/<id>/" + fileName
			canOpen := f.id != "" && owner.home != ""
			if f.id != "" {
				pathLabel = "bots/" + f.id + "/" + fileName
			}
			link := ui.Row(c.Key("rw-doc-path-"+fileName)).Padding(2, 6).Gap(4).Radius(rSmall).
				AlignItems(ui.Center).Role(ui.RoleButton).Label(pathLabel).Disabled(!canOpen)
			fg := p.faint
			if canOpen {
				link.Focusable().Cursor(ui.CursorPointer).Tooltip(m.CommonOpenInFinder())
				if link.Hovered() {
					link.Background(p.wash)
					fg = t.Text
				} else {
					fg = t.TextMuted
				}
			}
			link.Children(func() {
				ui.Icon(c, iconFolder).FontSize(fsSmall).TextColor(fg).Shrink(0)
				ui.Text(c, pathLabel).FontSize(fsSmall).Font(monoFont).TextColor(fg).SingleLine()
			})
			if canOpen && link.Clicked() {
				owner.openRoleDir(f.id)
			}
			ui.Text(c, hint).FontSize(fsSmall).TextColor(p.faint).LineHeight(1.45).Wrap().Grow(1).Shrink(1).MinWidth(0)
		})
	})
}

func (a *app) rolesDetailSquadPane(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin
	if rw.selectedSquadID == "" {
		owner.rolesSquadEmptyView(c, m)
		return
	}
	isDraft := rw.selectedSquadID == roleDraftID
	sf := &owner.roles.squadForm
	dirty := owner.rolesFormHasUnsaved()

	titleName := strings.TrimSpace(sf.name)
	if titleName == "" {
		titleName = m.BotsSquadNew()
	}

	ui.Row(c.Key("rw-sq-head")).Padding(12, 16).Gap(12).AlignItems(ui.Center).Shrink(0).Children(func() {
		tile(c, iconDiscussion, tileMedium(), p.tint, t.Accent)
		ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				titleText(c, titleName, fsTitle)
				if isDraft {
					ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, p.honey)).Shrink(0).Children(func() {
						ui.Text(c, m.BotsDraftBadge()).FontSize(fsSmall).TextColor(p.honey).SingleLine()
					})
				} else if dirty {
					ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, p.honey)).Shrink(0).Children(func() {
						ui.Text(c, m.BotsUnsavedBadge()).FontSize(fsSmall).TextColor(p.honey).SingleLine()
					})
				}
			})
		})

		if isDraft {
			if pressable(textButton(c.Key("rw-sq-cancel"), m.CommonCancel())).Disabled(sf.busy).Clicked() {
				rw.selectedSquadID = ""
				owner.ensureRolesSelection()
			}
			if pressable(accentButton(c.Key("rw-sq-save"), m.CommonSave())).Disabled(sf.busy || strings.TrimSpace(sf.name) == "" || len(sf.roleIDs) == 0).Clicked() {
				owner.saveSquadForm()
			}
		} else {
			if idx := slices.IndexFunc(owner.roles.squads, func(s store.Squad) bool { return s.ID == sf.id }); idx >= 0 {
				owner.squadLaunchMenuButton(c, m, owner.roles.squads[idx])
			}
			if dirty {
				if pressable(accentButton(c.Key("rw-sq-save-ex"), m.CommonSave())).Disabled(sf.busy || strings.TrimSpace(sf.name) == "" || len(sf.roleIDs) == 0).Clicked() {
					owner.saveSquadForm()
				}
			}
			if pressable(pillDangerButton(c.Key("rw-sq-del"), m.CommonDelete())).Disabled(sf.busy || owner.roles.busy).Clicked() {
				sqID, sqName := sf.id, titleName
				owner.rolesWindowConfirm(
					m.BotsSquadDeleteConfirm(sqName),
					m.BotsSquadDeleteConfirmBody(),
					m.CommonDelete(),
					true,
					false,
					func() {
						owner.deleteSquad(sqID)
					},
				)
			}
		}
	})

	hline(c)

	ui.Scroll(c.Key("rw-sq-scroll")).Grow(1).Basis(0).MinHeight(0).Children(func() {
		ui.Column(c).Padding(16).Gap(16).Disabled(sf.busy).Children(func() {
			if sf.err != "" {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, sf.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
				})
			}

			settingsGroupCard(c).Padding(12, 16).Gap(12).Children(func() {
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.BotsSquadNameLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					fieldInput(c.Key("sq-name"), &sf.name, m.BotsSquadNamePlaceholder())
				})

				ui.Column(c).Gap(6).Children(func() {
					ui.Text(c, m.BotsSquadModeLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					segmented(c.Key("sq-mode"), &sf.modeIdx, m.BotsSquadModeLabel(),
						m.BotsSquadModeFree(), m.BotsSquadModePipeline(), m.BotsSquadModeParallel())
					hint := m.BotsSquadModeFreeHint()
					switch sf.modeIdx {
					case 1:
						hint = m.BotsSquadModePipelineHint()
					case 2:
						hint = m.BotsSquadModeParallelHint()
					}
					ui.Text(c, hint).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45).Wrap()
					if sf.modeIdx == 1 {
						ui.Column(c).Gap(2).Padding(4, 0, 0, 0).Children(func() {
							ui.Checkbox(c.Key("sq-auto-handoff"), &sf.autoHandoff, m.BotsSquadAutoHandoff())
							ui.Text(c, m.BotsSquadAutoHandoffHint()).FontSize(fsSmall).TextColor(p.faint).LineHeight(1.4).Wrap()
						})
					}
					ui.Box(c).Padding(4, 0, 0, 0).Children(func() {
						ui.Checkbox(c.Key("sq-isolate-wt"), &rw.squadIsolateWT, m.BotsSquadIsolateWorktrees())
					})
				})

				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.BotsSquadDescLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					fieldArea(c.Key("sq-desc"), &sf.desc, m.BotsSquadDescPlaceholder(), sz(72))
				})
			})

			// 成员选择与顺序
			settingsGroupCard(c).Padding(12, 16).Gap(8).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.BotsSquadRolesLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					ui.Spacer(c)
					ui.Text(c, m.BotsSquadRolesSelected(len(sf.roleIDs))).FontSize(fsSmall).TextColor(p.faint).FontFeatures("tnum")
				})
				if len(owner.roles.list) == 0 {
					ui.Text(c, m.BotsSquadRolesEmpty()).FontSize(fsSmall).TextColor(p.faint)
				} else {
					ui.Grid(c.Key("sq-roles-grid")).Columns(2).Gap(8).AlignItems(ui.Stretch).Children(func() {
						for _, r := range owner.roles.list {
							r := r
							orderIdx := slices.Index(sf.roleIDs, r.ID)
							picked := orderIdx >= 0
							atLimit := !picked && len(sf.roleIDs) >= maxSquadRolesUI
							bg := t.Background
							if picked {
								bg = p.tint
							}
							cell := ui.Row(c.Key("sq-role-"+r.ID)).MinWidth(0).Padding(8, 12).Gap(8).Radius(rControl).
								AlignItems(ui.Center).Background(bg).BorderWidth(hairline).BorderColor(p.line).
								Role(ui.RoleCheckBox).Label(r.Name).Checked(picked).Disabled(atLimit).Focusable()
							cell.Children(func() {
								if picked {
									ui.Box(c).Size(iconSize, iconSize).Radius(full(iconSize)).Background(t.Accent).Center().Shrink(0).Children(func() {
										ui.Text(c, fmt.Sprintf("%d", orderIdx+1)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.AccentText).FontFeatures("tnum").SingleLine()
									})
								} else {
									roleSelectDot(c, false)
								}
								owner.roleAvatar(c, r, compactBox())
								ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
									ui.Text(c, r.Name).FontSize(fsSmall).FontWeight(fwMedium).SingleLine()
									if r.Agent != "" {
										ui.Text(c, agentTitle(r.Agent)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
									}
								})
							})
							if cell.Clicked() {
								if picked {
									sf.roleIDs = slices.Delete(sf.roleIDs, orderIdx, orderIdx+1)
									if sf.leadBotID == r.ID {
										sf.leadBotID = ""
									}
								} else if len(sf.roleIDs) < maxSquadRolesUI {
									sf.roleIDs = append(sf.roleIDs, r.ID)
								}
							}
						}
					})
				}
			})
		})
	})
}

func (a *app) squadLaunchMenuButton(c *ui.Context, m locales.Messages, sq store.Squad) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	btn := ui.Row(c.Key("rw-launch-sq")).MinHeight(buttonBox()).Padding(4, 12).Gap(6).Radius(rControl).
		AlignItems(ui.Center).BorderWidth(hairline).BorderColor(p.line).Role(ui.RoleButton).Label(m.BotsSquadLaunchBtn()).Focusable()
	bg := p.fill
	if btn.Hovered() {
		bg = p.fillHi
	}
	btn.Background(btn.AnimateColor("bg", bg, hover))
	pressable(btn)
	btn.Children(func() {
		ui.Text(c, m.BotsSquadLaunchBtn()).FontSize(fsBody).FontWeight(fwMedium).TextColor(t.Text).SingleLine()
		ui.Icon(c, iconDown).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
	})
	menuButton(c, btn, func(pm *popMenu) {
		count := 0
		for _, proj := range owner.projects {
			for _, w := range owner.byProject[proj.ID] {
				w := w
				count++
				it := pm.Item(owner.workspaceLabel(m, w))
				if w.ID == owner.selected {
					it.Tail(func() {
						ui.Box(c).Padding(2, 6).Radius(rSmall).Background(p.tint).Children(func() {
							ui.Text(c, m.BotsCurrentWorkspaceTag()).FontSize(fsSmall).TextColor(t.Accent).SingleLine()
						})
					})
				}
				if it.Chosen() {
					owner.launchSquad(sq, w.ID, owner.rolesWin.squadIsolateWT)
					owner.focusMainWindow()
				}
			}
		}
		if count == 0 {
			pm.Item(m.BotsNoWorkspaces()).Disabled(true)
		}
	})
}

func (a *app) rolesSquadEmptyView(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t := c.Theme()
	ui.Column(c).Padding(24, 16).Gap(12).AlignItems(ui.Center).Children(func() {
		tile(c, iconDiscussion, tileLarge(), colors(t).tint, t.Accent)
		ui.Column(c).Gap(6).AlignItems(ui.Center).MaxWidth(sz(380)).Children(func() {
			titleText(c, m.BotsSquadEmptyTitle(), fsTitle)
			ui.Text(c, m.BotsSquadEmptyNote()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5).TextAlign(ui.Center).Wrap()
		})
		ui.Row(c).Gap(8).Children(func() {
			if pressable(accentButton(c.Key("rw-sq-empty-presets"), m.BotsSquadImportPresets())).Disabled(owner.roles.busy).Clicked() {
				owner.importSquadPresets(m)
			}
			if pressable(textButton(c.Key("rw-sq-empty-new"), m.BotsSquadNew())).Clicked() {
				owner.startNewSquadDraftInWindow()
			}
		})
	})
}

func (a *app) rolesDetailRepoPane(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	idx := slices.IndexFunc(owner.roles.repoRoles, func(dr roleDiscovered) bool { return dr.SourcePath == rw.selectedRepoPath })
	if idx < 0 {
		ui.Column(c).Padding(24, 16).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.BotsRepoEmpty()).FontSize(fsBody).TextColor(t.TextMuted)
		})
		return
	}
	dr := owner.roles.repoRoles[idx]
	r := dr.Role

	ui.Row(c.Key("rw-repo-head")).Padding(12, 16).Gap(12).AlignItems(ui.Center).Shrink(0).Children(func() {
		owner.roleAvatar(c, r, tileMedium())
		ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				titleText(c, r.Name, fsTitle)
				rolePermBadge(c, m, r.Permission)
			})
			ui.Text(c, dr.SourcePath).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
		})
		if pressable(accentButton(c.Key("rw-repo-import"), m.BotsRepoImport())).Disabled(owner.roles.busy).Clicked() {
			owner.importRepoRole(m, dr)
		}
	})

	hline(c)

	ui.Scroll(c.Key("rw-repo-scroll")).Grow(1).Basis(0).MinHeight(0).Children(func() {
		ui.Column(c).Padding(16).Gap(12).Children(func() {
			settingsGroupCard(c).Padding(12, 16).Gap(8).Children(func() {
				if r.Agent != "" {
					ui.Text(c, m.BotsAgentLabel()+": "+agentTitle(r.Agent)).FontSize(fsSmall).TextColor(t.TextMuted)
				}
				if r.Description != "" {
					ui.Text(c, r.Description).FontSize(fsBody).LineHeight(1.5).Wrap()
				}
				if len(r.WritePaths) > 0 {
					ui.Row(c).Gap(6).Wrap().Children(func() {
						for _, wp := range r.WritePaths {
							ui.Box(c).Padding(2, 6).Radius(rSmall).Background(p.fill).Children(func() {
								ui.Text(c, wp).FontSize(fsSmall).Font(monoFont)
							})
						}
					})
				}
			})
			if dr.Soul != "" {
				settingsGroupCard(c).Padding(12, 16).Gap(8).Children(func() {
					ui.Text(c, m.BotsSoulTab()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					ui.Text(c, dr.Soul).FontSize(fsSmall).LineHeight(1.5).Wrap().Selectable()
				})
			}
		})
	})
}

// roleEditorBasicFields 渲染角色基础身份与引擎表单（含单行「一句话简介」）。
func (a *app) roleEditorBasicFields(c *ui.Context, m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	t := c.Theme()
	if owner.loaded && f.wsID != "" && owner.workspace(f.wsID) == nil {
		f.wsID = ""
	}
	choices := owner.discussionAgentChoices()
	if f.agent != "" && !slices.Contains(choices, f.agent) {
		choices = append(choices, f.agent)
	}

	ui.Column(c).Gap(12).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			previewSHA := f.avatar
			if f.avatarRemove {
				previewSHA = ""
			}
			previewRef := previewSHA
			if f.avatarPreview != nil {
				previewRef = ""
			}
			winkfoldClickablePreview(c, "role-avatar-preview", full(tileLarge()), m.AvatarPresetChoose(), f.busy, func() {
				f.avatarPicker.toggle(previewRef, winkfold.DefaultPackBot)
			}, func() {
				owner.roleAvatarView(c, f.avatarPreview, previewSHA, f.id, f.name, f.color, tileLarge(), nil)
			})
			ui.Column(c).Gap(6).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				hasCustom := f.avatarPreview != nil || (f.avatar != "" && !f.avatarRemove)
				winkfoldActionBar(c, winkfoldActionOpts{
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
					onRandom: func(ref string) {
						f.avatar = ref
						f.avatarData = nil
						f.avatarPreview = nil
						f.avatarRemove = false
					},
					onPickImage: func() {
						f.avatarPicking = true
						go owner.pickRoleAvatar(m, f.seq)
					},
					onReset: func() {
						f.avatar = ""
						f.avatarData = nil
						f.avatarPreview = nil
						f.avatarRemove = true
					},
				})
				ui.Text(c, m.BotsAvatarHint()).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45)
			})
		})
		previewRef := f.avatar
		if f.avatarRemove || f.avatarPreview != nil {
			previewRef = ""
		}
		winkfoldPickerPanel(c, "role-avatar-wf", &f.avatarPicker, previewRef, winkfold.DefaultPackBot, true, func(ref string) {
			f.avatar = ref
			f.avatarData = nil
			f.avatarPreview = nil
			f.avatarRemove = false
		})

		ui.Row(c).Gap(12).Children(func() {
			ui.Column(c).Gap(4).Grow(1).Basis(0).Children(func() {
				ui.Text(c, m.BotsNameLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				fieldInput(c.Key("role-name"), &f.name, m.BotsNamePlaceholder())
			})
			ui.Column(c).Gap(4).Grow(1).Basis(0).Children(func() {
				ui.Text(c, m.BotsSummaryLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				fieldInput(c.Key("role-desc"), &f.desc, m.BotsSummaryPlaceholder())
			})
		})

		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, m.BotsColorLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				for i := 0; i < store.BotColorCount; i++ {
					col := dataColor(t, i)
					selected := store.NormalizeBotColor(f.color) == i
					dot := ui.Box(c.Key(fmt.Sprintf("role-color-%d", i))).Size(sz(24), sz(24)).Radius(full(sz(24))).Background(col).Center().Role(ui.RoleButton).Focusable()
					if selected {
						dot.Children(func() {
							ui.Icon(c, iconCheck).FontSize(fsSmall).TextColor(white)
						})
					}
					if dot.Clicked() {
						f.color = i
					}
				}
			})
		})

		ui.Column(c).Gap(4).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, m.BotsAgentLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				ui.Spacer(c)
				if f.agent != "" {
					clearBtn := ui.Box(c.Key("role-agent-clear")).Padding(2, 6).Radius(rSmall).Role(ui.RoleButton).Focusable()
					if clearBtn.Hovered() {
						clearBtn.Background(colors(t).wash)
					}
					clearBtn.Children(func() {
						ui.Text(c, m.BotsAgentClear()).FontSize(fsSmall).TextColor(t.TextMuted)
					})
					if clearBtn.Clicked() {
						f.agent, f.model, f.modelLabel, f.effort = "", "", "", ""
						f.modelDirty = true
					}
				}
			})
			if len(choices) == 0 {
				ui.Text(c, m.TasksNoAgents()).FontSize(fsBody).TextColor(t.TextMuted)
			} else {
				owner.agentModelPicker(c, agentModelPickerOpts{
					key:       "role-agent-model",
					label:     m.BotsAgentLabel(),
					choices:   choices,
					curAgent:  f.agent,
					curPref:   agentLaunchPref{Model: f.model, ModelLabel: f.modelLabel, Effort: f.effort},
					fullWidth: true,
					hideFast:  true,
					disabled:  f.busy,
					onSelect: func(ag string, pref agentLaunchPref, _, _, _, _ bool) {
						f.agent = ag
						f.model, f.modelLabel, f.effort = pref.Model, pref.ModelLabel, pref.Effort
						f.modelDirty = true
						if ag == "grok" && f.permIdx == 0 {
							f.permIdx = 1
						}
					},
				})
			}
		})

		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, m.BotsPermLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
			segmented(c.Key("role-perm"), &f.permIdx, m.BotsPermLabel(),
				m.BotsPermReadOnly(), m.BotsPermAsk(), m.BotsPermSkip())
			if f.agent == "grok" && f.permIdx == 0 {
				f.permIdx = 1
			}
			hint := m.BotsPermAskHint()
			switch f.permIdx {
			case 0:
				hint = m.BotsPermReadOnlyHint()
			case 2:
				hint = m.BotsPermSkipHint()
			}
			ui.Text(c, hint).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5).Wrap()
		})

		ui.Column(c).Gap(4).Children(func() {
			ui.Text(c, m.BotsWorkspaceLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
			wsChoices := []workspaceChoice{{id: "", value: "", title: m.BotsWorkspaceNone()}}
			for _, proj := range owner.projects {
				for _, w := range owner.byProject[proj.ID] {
					wsChoices = append(wsChoices, workspaceChoice{id: w.ID, value: w.ID, title: owner.workspaceLabel(m, w)})
				}
			}
			chooseWorkspaceTitle(c.Key("role-ws"), &f.wsID, wsChoices)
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
	owner.roles.form = roleFormState{
		seq:            seq,
		id:             r.ID,
		name:           r.Name,
		desc:           r.Description,
		agent:          ag,
		model:          dispModel,
		effort:         dispEffort,
		origAgent:      ag,
		origModel:      r.Model,
		origEffort:     r.Effort,
		permIdx:        rolePermIndex(r.Permission),
		color:          store.NormalizeBotColor(r.Color),
		avatar:         r.Avatar,
		wsID:           wsID,
		readOnlyHosts:  slices.Clone(r.ReadOnlyHosts),
		trustedScripts: slices.Clone(r.TrustedScripts),
		skills:         slices.Clone(r.Skills),
		writePaths:     slices.Clone(r.WritePaths),
	}
	owner.roles.form.savedSnap = snapshotRoleForm(&owner.roles.form)
	if ag != "" {
		owner.ensureAgentModels(ag, false)
	}
}

func (a *app) populateSquadForm(sq *store.Squad) {
	owner := a.rolesOwner()
	owner.roles.squadForm.seq++
	seq := owner.roles.squadForm.seq
	if sq == nil {
		owner.roles.squadForm = squadFormState{
			seq:     seq,
			modeIdx: 1,
		}
	} else {
		owner.roles.squadForm = squadFormState{
			seq:         seq,
			id:          sq.ID,
			name:        sq.Name,
			desc:        sq.Description,
			modeIdx:     squadModeIndex(sq.Mode),
			roleIDs:     slices.Clone(sq.BotIDs),
			leadBotID:   sq.LeadBotID,
			autoHandoff: sq.AutoHandoff,
		}
	}
	owner.roles.squadForm.savedSnap = snapshotSquadForm(&owner.roles.squadForm)
}
