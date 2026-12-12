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
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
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
	// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
	owner.win.Invalidate()
}

// TODO(mygo 1.0): ui.MenuEntry is not in 1.0: see docs/ui/migration.md
func (a *app) presentRolesMenu(items []ui.MenuEntry, x, y float32, choose func(id int)) {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	owner.rolesWin.sysMenu = sysMenu{items: items, choose: choose, st: menuState{open: true, x: x, y: y}}
}

func (a *app) rolesSysMenuView() {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	sm := &owner.rolesWin.sysMenu
	if !sm.st.open {
		return
	}
	choose := sm.choose
	contextMenuAt(&sm.st, func(m *popMenu) {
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
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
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
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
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

func (a *app) rolesConfirmDialog() {
	c := ui.Current()
	owner := a.rolesOwner()
	rw := &owner.rolesWin
	if !rw.confirming {
		return
	}
	open := true
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		t, m := c.Theme(), L()
		ui.Column().Style(style.Width(sz(400)), style.Gap(12)).Children(func() {
			titleText(rw.confirmTitle, fsTitle)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if rw.confirmBody != "" {
				ui.Text(rw.confirmBody).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
			}
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				if !rw.confirmBlocked {
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(m.CommonCancel())).OnClick(func() {
						rw.confirming = false
						rw.confirmDo = nil
						rw.confirmSecondaryDo = nil
					})
				}
				if rw.confirmSecondaryVerb != "" && rw.confirmSecondaryDo != nil {
					// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
					pressable(accentButton(rw.confirmSecondaryVerb)).OnClick(func() {
						do := rw.confirmSecondaryDo
						rw.confirming = false
						rw.confirmDo = nil
						rw.confirmSecondaryDo = nil
						do()
					})
				}
				var okBtn ui.Element
				if rw.confirmDanger && !rw.confirmBlocked {
					// TODO(mygo 1.0): pillDangerButton no longer takes a context: give the key to the element it makes with .Key
					okBtn = pillDangerButton(rw.confirmVerb)
				} else {
					// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
					okBtn = accentButton(rw.confirmVerb)
				}
				// TODO(mygo 1.0): this handler changes rw.confirming, rw.confirmDo, rw.confirmSecondaryDo, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(okBtn).OnClick(func() {
					do := rw.confirmDo
					rw.confirming = false
					rw.confirmDo = nil
					rw.confirmSecondaryDo = nil
					if do != nil {
						do()
					}
				})
			})
		})
	}).Key("roles-confirm")

	if !open {
		rw.confirming = false
		rw.confirmDo = nil
		rw.confirmSecondaryDo = nil
	}
}

// rolesWindowView 渲染独立全局「角色与小队」窗口：顶栏 Tab + 单一主按钮 + 左栏列表 / 右栏直接编辑详情。
func (a *app) rolesWindowView() {
	c := ui.Current()
	owner := a.rolesOwner()
	owner.runPending()
	c.SetTheme(posseTheme(c.Theme().Dark))
	// TODO(mygo 1.0): c.Vibrancy() returns a ui.Reader[bool] in 1.0: read it with Get in a binding to follow it
	if c.Vibrancy() && normalizeThemeMaterial(owner.state.ThemeMaterial) != themeMaterialSolid {
		c.Root().Style(style.Background(style.Transparent))
	}
	// TODO(mygo 1.0): c.PresentMenus is not in 1.0's *ui.Context
	c.PresentMenus(owner.presentRolesMenu)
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
		// TODO(mygo 1.0): .Background(sideBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("rw-topbar").Style(style.Height(sz(48)), style.NoShrink(true), style.Padding(0, 16), style.Gap(12), style.Align(style.Center), style.Background(sideBg)).Children(func() {
			ui.Box().Style(style.Width(sz(72)), style.Height(sz(48)), style.NoShrink(true)).DragWindow()
			tabLabels := []string{
				fmt.Sprintf("%s (%d)", m.BotsModalTabRoles(), len(owner.roles.list)),
				fmt.Sprintf("%s (%d)", m.BotsTabLarkApps(), len(owner.lark.bots)),
				fmt.Sprintf("%s (%d)", m.BotsTabRepo(), len(owner.roles.repoRoles)),
			}
			tabIdx := rw.tab
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			segmented(&tabIdx, m.BotsWindowTitle(), tabLabels...)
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

			ui.Spacer().Style(style.Height(sz(48))).DragWindow()

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if owner.roles.notice != "" {
				// TODO(mygo 1.0): .Background(soft(t, p.sage)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(4, 8), style.Radius(rSmall), style.Background(soft(t, p.sage))).Children(func() {
					// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(owner.roles.notice).Style(style.FontSize(fsSmall), style.TextColor(p.sage), style.SingleLine(true))
				})
			}

			switch rw.tab {
			case 0:
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				pressable(accentButton(m.BotsNew())).Disabled(owner.roles.form.busy || owner.roles.form.aiBusy).OnClick(func() {
					owner.guardRolesWindowLeave(func() {
						owner.startNewRoleDraftInWindow()
					})
				})
			case 1:
				// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
				iconButton(iconRefresh, m.LarkRefresh()).Tooltip(m.LarkRefresh()).OnClick(func() {
					owner.loadLark()
				})
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				pressable(accentButton(m.LarkAddBot())).OnClick(func() {
					owner.startNewLarkBot()
				})
			}
		})

		hline()

		// 主体双栏 Master-Detail
		ui.Row().Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.MinWidth(0), style.Align(style.Stretch)).Children(func() {
			// 左栏：主列表
			// TODO(mygo 1.0): .Background(sideBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Key("rw-master").Style(style.Width(sz(rolesMasterWidth)), style.NoShrink(true), style.MinHeight(0), style.Padding(12), style.Gap(8), style.Background(sideBg)).Children(func() {
				// 仓库发现 Tab 专属：内嵌工作区扫描选择器
				if rw.tab == 2 {
					owner.rolesRepoScanBar(m)
				}

				searchPH := m.BotsModalSearchPlaceholder()
				if rw.tab == 1 {
					searchPH = m.BotsLarkSearchPlaceholder()
				}
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				in := fieldInput(&rw.search, searchPH)
				if rw.focusSearch {
					in.AutoFocus()
					rw.focusSearch = false
				}

				ui.ScrollView().Key("rw-master-scroll").Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
					ui.Column().Style(style.Gap(4)).Children(func() {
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

				// 底部导入推荐预设快捷入口（列表为空或随时补齐）
				if rw.tab == 0 {
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(m.BotsImportPresets())).Disabled(owner.roles.busy || owner.roles.form.busy).OnClick(func() {
						owner.importRolePresets(m)
					})
				}
			})

			vline()

			// 右栏：直接编辑详情（零二级跳转）
			// TODO(mygo 1.0): .Background(canvasBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Key("rw-detail").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.MinHeight(0), style.Background(canvasBg)).Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
		ui.Text(m.BotsRepoScanLabel()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		// TODO(mygo 1.0): chooseWorkspaceTitle no longer takes a context: give the key to the element it makes with .Key
		if chooseWorkspaceTitle(&cur, choices) {
			owner.loadRepoRoles(cur, true)
		}
	})
}

func (a *app) rolesMasterRoleList(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if rw.selectedBotID == roleDraftID {
		f := &owner.roles.form
		draftName := strings.TrimSpace(f.name)
		if draftName == "" {
			draftName = m.BotsNewTitle()
		}
		// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		row := ui.Row().Key("rw-role-draft").Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.Background(p.tint), style.BorderWidth(hairline), style.BorderColor(style.Palette.
			Accent)).Role(ui.RoleTab).Checked(true).Focusable()
		row.Children(func() {
			draftAvatar := f.avatar
			if f.avatarRemove {
				draftAvatar = ""
			}
			owner.roleAvatarView(f.avatarPreview, draftAvatar, f.id, draftName, f.color, compactBox(), nil)
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(draftName).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				ui.Text(rolesDraftSubLabel(m, f.agent)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
			// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(soft(t, p.honey)), style.NoShrink(true)).Children(func() {
				// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.BotsDraftBadge()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.SingleLine(true))
			})
		})
	}

	q := strings.ToLower(strings.TrimSpace(rw.search))
	matched := 0
	// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
		bg := style.Transparent
		border := style.Transparent
		if active {
			bg = p.fill
			border = p.line
		}
		row := ui.Row().Key("rw-role-"+r.ID).Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.BorderWidth(hairline), style.BorderColor(border)).Role(ui.RoleTab).Checked(active).Focusable()
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if !active && row.Hovered() {
			bg = p.wash
		}
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
		row.Background(row.AnimateColor("bg", bg, hover))
		row.Children(func() {
			owner.roleAvatar(r, compactBox())
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(r.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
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
				ui.Text(sub).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
			rolePermBadge(m, r.Permission)
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if row.Clicked() && !active {
			targetID := r.ID
			owner.guardRolesWindowLeave(func() {
				owner.selectRoleInWindow(targetID)
			})
		}
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if matched == 0 && rw.selectedBotID != roleDraftID {
		ui.Text(m.BotsModalNoMatches()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 8))
	}
}

func rolesDraftSubLabel(m locales.Messages, ag string) string {
	if ag == "" {
		return m.BotsDraftBadge()
	}
	return agentTitle(ag)
}

func (a *app) rolesMasterSquadList(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if rw.selectedSquadID == roleDraftID {
		sf := &owner.roles.squadForm
		name := strings.TrimSpace(sf.name)
		if name == "" {
			name = m.BotsSquadNew()
		}
		// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("rw-sq-draft").Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.Background(p.tint), style.BorderWidth(hairline), style.BorderColor(style.Palette.
			Accent)).Children(func() {
			tile(iconDiscussion, compactBox(), p.tint, style.Palette.Accent)
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.BotsDraftBadge()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.SingleLine(true))
			})
		})
	}

	q := strings.ToLower(strings.TrimSpace(rw.search))
	matched := 0
	// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	for _, sq := range owner.roles.squads {
		sq := sq
		if q != "" && !strings.Contains(strings.ToLower(sq.Name), q) && !strings.Contains(strings.ToLower(sq.Description), q) {
			continue
		}
		matched++
		active := rw.selectedSquadID == sq.ID
		bg := style.Transparent
		border := style.Transparent
		if active {
			bg = p.fill
			border = p.line
		}
		row := ui.Row().Key("rw-sq-"+sq.ID).Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.BorderWidth(hairline), style.BorderColor(border)).Role(ui.RoleTab).Checked(active).Focusable()
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if !active && row.Hovered() {
			bg = p.wash
		}
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
		row.Background(row.AnimateColor("bg", bg, hover))
		row.Children(func() {
			tile(iconDiscussion, compactBox(), p.tint, style.Palette.Accent)
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(sq.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				ui.Textf("%s · %s", m.BotsSquadRolesSelected(len(sq.BotIDs)), squadModeLabel(m, sq.Mode)).
					Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if row.Clicked() && !active {
			targetID := sq.ID
			owner.guardRolesWindowLeave(func() {
				owner.selectSquadInWindow(targetID)
			})
		}
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if matched == 0 && rw.selectedSquadID != roleDraftID {
		ui.Text(m.BotsSquadEmptyTitle()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 8))
	}
}

func (a *app) rolesMasterRepoList(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	q := strings.ToLower(strings.TrimSpace(rw.search))
	matched := 0
	// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	for _, dr := range owner.roles.repoRoles {
		dr := dr
		if q != "" && !strings.Contains(strings.ToLower(dr.Role.Name), q) && !strings.Contains(strings.ToLower(dr.SourcePath), q) {
			continue
		}
		matched++
		active := rw.selectedRepoPath == dr.SourcePath
		bg := style.Transparent
		border := style.Transparent
		if active {
			bg = p.fill
			border = p.line
		}
		row := ui.Row().Key("rw-repo-"+dr.SourcePath).Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.BorderWidth(hairline), style.BorderColor(border)).Role(ui.RoleTab).Checked(active).Focusable()
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if !active && row.Hovered() {
			bg = p.wash
		}
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
		row.Background(row.AnimateColor("bg", bg, hover))
		row.Children(func() {
			owner.roleAvatar(dr.Role, compactBox())
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(dr.Role.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				ui.Text(dr.SourcePath).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
			rolePermBadge(m, dr.Role.Permission)
		})
		// TODO(mygo 1.0): this handler changes rw.selectedRepoPath, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		row.OnClick(func() {
			rw.selectedRepoPath = dr.SourcePath
		})
	}
	if matched == 0 {
		ui.Text(m.BotsRepoEmpty()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 8))
	}
}

func (a *app) rolesDetailRolePane(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin
	if rw.selectedBotID == "" {
		owner.rolesEmptyState(m)
		return
	}
	isDraft := rw.selectedBotID == roleDraftID
	f := &owner.roles.form
	dirty := owner.rolesFormHasUnsaved()

	// 详情头部
	ui.Row().Key("rw-role-head").Style(style.Padding(12, 16), style.Gap(12), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		previewSHA := f.avatar
		if f.avatarRemove {
			previewSHA = ""
		}
		titleName := strings.TrimSpace(f.name)
		if titleName == "" {
			titleName = m.BotsNewTitle()
		}
		owner.roleAvatarView(f.avatarPreview, previewSHA, f.id, titleName, f.color, tileMedium(), nil)
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				titleText(titleName, fsTitle)
				rolePermBadge(m, rolePermFromIndex(f.permIdx))
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if isDraft {
					// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(soft(t, p.honey)), style.NoShrink(true)).Children(func() {
						// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(m.BotsDraftBadge()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.SingleLine(true))
					})
				} else if dirty || f.legacyMigrated {
					// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(soft(t, p.honey)), style.NoShrink(true)).Children(func() {
						// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(m.BotsUnsavedBadge()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.SingleLine(true))
					})
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if !isDraft && f.id != "" {
				// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(f.id).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.SingleLine(true))
			}
		})

		if isDraft {
			// TODO(mygo 1.0): this handler changes rw.selectedBotID, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.CommonCancel())).Disabled(f.busy || f.aiBusy).OnClick(func() {
				rw.selectedBotID = ""
				owner.ensureRolesSelection()
			})
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(m.CommonSave())).Disabled(f.busy || f.aiBusy || strings.TrimSpace(f.name) == "").OnClick(func() {
				owner.saveRoleForm()
			})
		} else {
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.BotsOpenDirectChat())).OnClick(func() {
				owner.openBotDirectChat(f.id)
			})
			// 动作级工作区下拉：「启动终端 ▾」
			owner.roleStartTerminalMenuButton(m, f.id)
			if dirty || f.legacyMigrated {
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				pressable(accentButton(m.CommonSave())).Disabled(f.busy || strings.TrimSpace(f.name) == "").OnClick(func() {
					owner.saveRoleForm()
				})
			}
			// TODO(mygo 1.0): pillDangerButton no longer takes a context: give the key to the element it makes with .Key
			pressable(pillDangerButton(m.CommonDelete())).Disabled(f.busy || owner.roles.busy).OnClick(func() {
				owner.confirmDeleteRoleInWindow(m, f.id, titleName)
			})
		}
	})

	hline()

	ui.ScrollView().Key("rw-role-scroll").Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Padding(16), style.Gap(16)).Disabled(f.busy).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if f.err != "" {
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, style.Palette.Danger))).Children(func() {
					ui.Text(f.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				})
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if f.legacyMigrated {
				// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, p.honey))).Children(func() {
					// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.BotsLegacyMigratedNotice()).Style(style.FontSize(fsSmall), style.TextColor(p.honey))
				})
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

			// 5. 能力与安全边界卡片（Skills / WritePaths / ReadOnlyHosts / TrustedScripts）
			settingsGroupCard().Style(style.Padding(12, 16), style.Gap(12)).Children(func() {
				ui.Text(m.BotsEditTabCaps()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				owner.roleEditorCapabilitiesTab(m, f)
			})
		})
	})
}

func (a *app) roleStartTerminalMenuButton(m locales.Messages, roleID string) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	btn := ui.Row().Key("rw-launch-term").Style(style.MinHeight(buttonBox()), style.Padding(4, 12), style.Gap(6), style.Radius(rControl), style.Align(style.Center), style.BorderWidth(hairline), style.BorderColor(p.line)).Role(ui.RoleButton).Label(m.BotsStartTerminalBtn()).Focusable()
	bg := p.fill
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if btn.Hovered() {
		bg = p.fillHi
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	btn.Background(btn.AnimateColor("bg", bg, hover))
	pressable(btn)
	btn.Children(func() {
		ui.Text(m.BotsStartTerminalBtn()).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.SingleLine(true))
		ui.Icon(iconDown).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
	})
	menuButton(btn, func(pm *popMenu) {
		count := 0
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, proj := range owner.projects {
			for _, w := range owner.byProject[proj.ID] {
				w := w
				count++
				it := pm.Item(owner.workspaceLabel(m, w))
				if w.ID == owner.selected {
					it.Tail(func() {
						// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.tint)).Children(func() {
							ui.Text(m.BotsCurrentWorkspaceTag()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.SingleLine(true))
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

func (a *app) rolesAIGenerateCard(m locales.Messages, f *roleFormState) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	ui.Column().Key("rw-ai-card").Style(style.Gap(6)).Children(func() {
		// TODO(mygo 1.0): .Background(p.card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		box := ui.Row().Style(style.MinHeight(sz(36)), style.Padding(4, 4, 4, 12), style.Gap(8), style.Radius(rCard), style.Background(p.card), style.Align(style.Center))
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
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(iconSkill).Style(style.FontSize(smallIcon()), style.TextColor(p.faint), style.NoShrink(true))
			// TODO(mygo 1.0): ui.TextInputBase takes a signal in 1.0, not a pointer: keep f.aiPrompt in a *ui.Signal and pass it
			in = ui.TextInputBase(&f.aiPrompt).
				Placeholder(m.BotsAIGenPlaceholder()).Key("role-ai-prompt").
				Label(m.BotsAIGenPlaceholder()).
				Style(style.FontSize(fsBody), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Disabled(f.aiBusy)
			// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
			if in.Submitted() && canGen {
				runGen()
			}
			// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactButton(btnText)).Disabled(!canGen).OnClick(func() {
				runGen()
			})
		})
		fieldBorder(box, in.Focused(), p.line, style.Palette.Focus)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if f.aiNotice != "" {
			// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(f.aiNotice).Style(style.FontSize(fsSmall), style.TextColor(p.sage))
		}
	})
}

func (a *app) rolesUsageCard(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin
	u := rw.usage
	// TODO(mygo 1.0): settingsGroupCard no longer takes a context: give the key to the element it makes with .Key
	settingsGroupCard().Style(style.Padding(12, 16), style.Gap(8)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(m.BotsUsageTitle()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
			ui.Spacer()
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if rw.detailLoading {
				// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.BotsMemoryLoading()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if u.total() == 0 {
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.BotsUsageEmpty()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
			return
		}
		ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, d := range u.Discussions {
				d := d
				// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				chip := ui.Row().Key("ru-disc-"+d.Key).Style(style.Padding(4, 8), style.Gap(6), style.Radius(rSmall), style.Align(style.Center), style.Background(p.fill), style.BorderWidth(hairline), style.BorderColor(p.line)).Role(ui.RoleButton).Focusable()
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if chip.Hovered() {
					// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
					chip.BorderColor(style.Palette.Accent)
				}
				chip.Children(func() {
					ui.Text(m.BotsUsageDiscBadge()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					ui.Text(d.Title).Style(style.FontSize(fsSmall), style.SingleLine(true))
				})
				chip.OnClick(func() {
					owner.openDiscussion(d.Key)
					owner.focusMainWindow()
				})
			}
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, sc := range u.Schedules {
				ui.Row().Key("ru-sc-"+sc.ID).Style(style.Padding(4, 8), style.Gap(6), style.Radius(rSmall), style.Align(style.Center), style.Background(soft(t, style.Palette.
					Danger))).Children(func() {
					ui.Text(m.BotsUsageSchedBadge()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Danger), style.SingleLine(true))
					ui.Text(sc.Name).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.SingleLine(true))
				})
			}
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for i, b := range u.LarkBots {
				b := b
				chip := ui.Row().Key(fmt.Sprintf("ru-lark-%d", i)).Style(style.Padding(4, 8), style.Gap(6), style.Radius(rSmall), style.Align(style.Center), style.Background(soft(t, style.Palette.
					Danger))).Role(ui.RoleButton).Focusable()
				chip.Children(func() {
					ui.Text(m.BotsUsageLarkBadge()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Danger), style.SingleLine(true))
					ui.Text(b.Label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.SingleLine(true))
				})
				chip.OnClick(func() {
					owner.openRolesWindowToLark(b.BotID)
				})
			}
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, tm := range u.Terminals {
				tm := tm
				// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				chip := ui.Row().Key("ru-term-"+tm.ID).Style(style.Padding(4, 8), style.Gap(6), style.Radius(rSmall), style.Align(style.Center), style.Background(p.fill), style.BorderWidth(hairline), style.BorderColor(p.line)).Role(ui.RoleButton).Focusable()
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if chip.Hovered() {
					// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
					chip.BorderColor(style.Palette.Accent)
				}
				chip.Children(func() {
					ui.Text(m.BotsUsageTermBadge()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					ui.Text(cmp.Or(tm.Title, tm.ID)).Style(style.FontSize(fsSmall), style.SingleLine(true))
				})
				chip.OnClick(func() {
					owner.openTerminal(tm.WorkspaceID, tm.ID)
					owner.focusMainWindow()
				})
			}
		})
	})
}

func (a *app) rolesBasicIdentityCard(m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()

	// TODO(mygo 1.0): settingsGroupCard no longer takes a context: give the key to the element it makes with .Key
	settingsGroupCard().Style(style.Padding(12, 16), style.Gap(12)).Children(func() {
		ui.Text(m.BotsEditTabBase()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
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
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	// TODO(mygo 1.0): settingsGroupCard no longer takes a context: give the key to the element it makes with .Key
	settingsGroupCard().Style(style.Padding(12, 16), style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			segmented(&rw.docTab, m.BotsSoulTab(), m.BotsSoulTab(), m.BotsMemoryTab())
			ui.Spacer()
			curText := f.soul
			if rw.docTab == 1 {
				curText = f.memory
			}
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.BotsDocBudget(len(strings.TrimSpace(curText)))).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.FontFeatures("tnum"))
			if rw.docTab == 0 {
				// TODO(mygo 1.0): this handler changes f.soul, f.soulDirty, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.BotsSoulInsertTemplate())).OnClick(func() {
					name := cmp.Or(strings.TrimSpace(f.name), m.BotsNewTitle())
					f.soul = m.BotsSoulTemplateBody(name)
					f.soulDirty = true
				})
			} else if strings.TrimSpace(f.memory) != "" {
				// TODO(mygo 1.0): this handler changes f.memory, f.memoryDirty, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.BotsMemoryClear())).OnClick(func() {
					f.memory = ""
					f.memoryDirty = true
				})
			}
		})

		fileName := "SOUL.md"
		hint := m.BotsSoulHint()
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if rw.docTab == 0 {
			prev := f.soul
			// TODO(mygo 1.0): fieldArea no longer takes a context: give the key to the element it makes with .Key
			fieldArea(&f.soul, m.BotsSoulPlaceholder(), sz(168))
			if f.soul != prev {
				f.soulDirty = true
			}
		} else {
			fileName = "MEMORY.md"
			hint = m.BotsMemoryHint()
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				var in ui.Element
				ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
					in = fieldInput(&f.memoryQuick, m.BotsMemoryQuickPlaceholder())
				})
				add := func() {
					if strings.TrimSpace(f.memoryQuick) == "" {
						return
					}
					f.memory = appendRoleMemoryNote(f.memory, f.memoryQuick)
					f.memoryQuick = ""
					f.memoryDirty = true
				}
				in.OnSubmit(func() {
					add()
				})
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.BotsChipAdd())).Disabled(strings.TrimSpace(f.memoryQuick) == "").OnClick(func() {
					add()
				})
			})
			prev := f.memory
			// TODO(mygo 1.0): fieldArea no longer takes a context: give the key to the element it makes with .Key
			fieldArea(&f.memory, m.BotsMemoryPlaceholder(), sz(152))
			if f.memory != prev {
				f.memoryDirty = true
			}
		}

		// 底部档案路径与说明：已保存机器人点击路径直接在访达中打开 bots/<id>/ 文件夹
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			pathLabel := "bots/<id>/" + fileName
			canOpen := f.id != "" && owner.home != ""
			if f.id != "" {
				pathLabel = "bots/" + f.id + "/" + fileName
			}
			link := ui.Row().Key("rw-doc-path-"+fileName).Style(style.Padding(2, 6), style.Gap(4), style.Radius(rSmall), style.Align(style.Center)).Role(ui.RoleButton).Label(pathLabel).Disabled(!canOpen)
			fg := p.faint
			if canOpen {
				// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
				link.Focusable().Cursor(style.CursorPointer).Tooltip(m.CommonOpenInFinder())
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if link.Hovered() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					link.Background(p.wash)
					fg = style.Palette.Text
				} else {
					fg = style.Palette.TextMuted
				}
			}
			link.Children(func() {
				// TODO(mygo 1.0): .TextColor(fg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Icon(iconFolder).Style(style.FontSize(fsSmall), style.TextColor(fg), style.NoShrink(true))
				// TODO(mygo 1.0): .TextColor(fg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(pathLabel).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(fg), style.SingleLine(true))
			})
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if canOpen && link.Clicked() {
				owner.openRoleDir(f.id)
			}
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(hint).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		})
	})
}

func (a *app) rolesDetailSquadPane(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin
	if rw.selectedSquadID == "" {
		owner.rolesSquadEmptyView(m)
		return
	}
	isDraft := rw.selectedSquadID == roleDraftID
	sf := &owner.roles.squadForm
	dirty := owner.rolesFormHasUnsaved()

	titleName := strings.TrimSpace(sf.name)
	if titleName == "" {
		titleName = m.BotsSquadNew()
	}

	ui.Row().Key("rw-sq-head").Style(style.Padding(12, 16), style.Gap(12), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		tile(iconDiscussion, tileMedium(), p.tint, style.Palette.Accent)
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				titleText(titleName, fsTitle)
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if isDraft {
					// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(soft(t, p.honey)), style.NoShrink(true)).Children(func() {
						// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(m.BotsDraftBadge()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.SingleLine(true))
					})
				} else if dirty {
					// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(soft(t, p.honey)), style.NoShrink(true)).Children(func() {
						// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(m.BotsUnsavedBadge()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.SingleLine(true))
					})
				}
			})
		})

		if isDraft {
			// TODO(mygo 1.0): this handler changes rw.selectedSquadID, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.CommonCancel())).Disabled(sf.busy).OnClick(func() {
				rw.selectedSquadID = ""
				owner.ensureRolesSelection()
			})
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(m.CommonSave())).Disabled(sf.busy || strings.TrimSpace(sf.name) == "" || len(sf.roleIDs) == 0).OnClick(func() {
				owner.saveSquadForm()
			})
		} else {
			if idx := slices.IndexFunc(owner.roles.squads, func(s store.Squad) bool { return s.ID == sf.id }); idx >= 0 {
				owner.squadLaunchMenuButton(m, owner.roles.squads[idx])
			}
			if dirty {
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				pressable(accentButton(m.CommonSave())).Disabled(sf.busy || strings.TrimSpace(sf.name) == "" || len(sf.roleIDs) == 0).OnClick(func() {
					owner.saveSquadForm()
				})
			}
			// TODO(mygo 1.0): pillDangerButton no longer takes a context: give the key to the element it makes with .Key
			pressable(pillDangerButton(m.CommonDelete())).Disabled(sf.busy || owner.roles.busy).OnClick(func() {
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
			})
		}
	})

	hline()

	ui.ScrollView().Key("rw-sq-scroll").Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Padding(16), style.Gap(16)).Disabled(sf.busy).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if sf.err != "" {
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, style.Palette.Danger))).Children(func() {
					ui.Text(sf.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				})
			}

			settingsGroupCard().Style(style.Padding(12, 16), style.Gap(12)).Children(func() {
				ui.Column().Style(style.Gap(4)).Children(func() {
					ui.Text(m.BotsSquadNameLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
					// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
					fieldInput(&sf.name, m.BotsSquadNamePlaceholder())
				})

				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Text(m.BotsSquadModeLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
					// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
					segmented(&sf.modeIdx, m.BotsSquadModeLabel(),
						m.BotsSquadModeFree(), m.BotsSquadModePipeline(), m.BotsSquadModeParallel())
					hint := m.BotsSquadModeFreeHint()
					switch sf.modeIdx {
					case 1:
						hint = m.BotsSquadModePipelineHint()
					case 2:
						hint = m.BotsSquadModeParallelHint()
					}
					ui.Text(hint).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if sf.modeIdx == 1 {
						ui.Column().Style(style.Gap(2), style.Padding(4, 0, 0, 0)).Children(func() {
							// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep sf.autoHandoff in a *ui.Signal and pass it
							ui.Checkbox(&sf.autoHandoff, m.BotsSquadAutoHandoff()).Key("sq-auto-handoff")
							// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Text(m.BotsSquadAutoHandoffHint()).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.LineHeight(1.4))
						})
					}
					ui.Box().Style(style.Padding(4, 0, 0, 0)).Children(func() {
						// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep rw.squadIsolateWT in a *ui.Signal and pass it
						ui.Checkbox(&rw.squadIsolateWT, m.BotsSquadIsolateWorktrees()).Key("sq-isolate-wt")
					})
				})

				ui.Column().Style(style.Gap(4)).Children(func() {
					ui.Text(m.BotsSquadDescLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
					// TODO(mygo 1.0): fieldArea no longer takes a context: give the key to the element it makes with .Key
					fieldArea(&sf.desc, m.BotsSquadDescPlaceholder(), sz(72))
				})
			})

			// 成员选择与顺序
			settingsGroupCard().Style(style.Padding(12, 16), style.Gap(8)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(m.BotsSquadRolesLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
					ui.Spacer()
					// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.BotsSquadRolesSelected(len(sf.roleIDs))).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.FontFeatures("tnum"))
				})
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if len(owner.roles.list) == 0 {
					// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.BotsSquadRolesEmpty()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
				} else {
					ui.Box().Key("sq-roles-grid").Style(style.Columns(style.Repeat(2, style.Fr(1))), style.Gap(8), style.Align(style.Stretch)).Children(func() {
						for _, r := range owner.roles.list {
							r := r
							orderIdx := slices.Index(sf.roleIDs, r.ID)
							picked := orderIdx >= 0
							atLimit := !picked && len(sf.roleIDs) >= maxSquadRolesUI
							bg := style.Palette.Background
							if picked {
								bg = p.tint
							}
							// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							cell := ui.Row().Key("sq-role-"+r.ID).Style(style.MinWidth(0), style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.Background(bg), style.BorderWidth(hairline), style.BorderColor(p.line)).
								Role(ui.RoleCheckBox).Label(r.Name).Checked(picked).Disabled(atLimit).Focusable()
							cell.Children(func() {
								if picked {
									ui.Box().Style(style.Width(iconSize), style.Height(iconSize), style.Radius(full(iconSize)), style.Background(style.Palette.Accent), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
										ui.Textf("%d", orderIdx+1).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.AccentText), style.FontFeatures("tnum"), style.SingleLine(true))
									})
								} else {
									roleSelectDot(false)
								}
								owner.roleAvatar(r, compactBox())
								ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
									ui.Text(r.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
									if r.Agent != "" {
										ui.Text(agentTitle(r.Agent)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
									}
								})
							})
							// TODO(mygo 1.0): this handler changes sf.roleIDs, sf.leadBotID, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
							cell.OnClick(func() {
								if picked {
									sf.roleIDs = slices.Delete(sf.roleIDs, orderIdx, orderIdx+1)
									if sf.leadBotID == r.ID {
										sf.leadBotID = ""
									}
								} else if len(sf.roleIDs) < maxSquadRolesUI {
									sf.roleIDs = append(sf.roleIDs, r.ID)
								}
							})
						}
					})
				}
			})
		})
	})
}

func (a *app) squadLaunchMenuButton(m locales.Messages, sq store.Squad) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	btn := ui.Row().Key("rw-launch-sq").Style(style.MinHeight(buttonBox()), style.Padding(4, 12), style.Gap(6), style.Radius(rControl), style.Align(style.Center), style.BorderWidth(hairline), style.BorderColor(p.line)).Role(ui.RoleButton).Label(m.BotsSquadLaunchBtn()).Focusable()
	bg := p.fill
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if btn.Hovered() {
		bg = p.fillHi
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	btn.Background(btn.AnimateColor("bg", bg, hover))
	pressable(btn)
	btn.Children(func() {
		ui.Text(m.BotsSquadLaunchBtn()).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.SingleLine(true))
		ui.Icon(iconDown).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
	})
	menuButton(btn, func(pm *popMenu) {
		count := 0
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, proj := range owner.projects {
			for _, w := range owner.byProject[proj.ID] {
				w := w
				count++
				it := pm.Item(owner.workspaceLabel(m, w))
				if w.ID == owner.selected {
					it.Tail(func() {
						// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.tint)).Children(func() {
							ui.Text(m.BotsCurrentWorkspaceTag()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.SingleLine(true))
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

func (a *app) rolesSquadEmptyView(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t := c.Theme()
	ui.Column().Style(style.Padding(24, 16), style.Gap(12), style.Align(style.Center)).Children(func() {
		tile(iconDiscussion, tileLarge(), colors(t).tint, style.Palette.Accent)
		ui.Column().Style(style.Gap(6), style.Align(style.Center), style.MaxWidth(sz(380))).Children(func() {
			titleText(m.BotsSquadEmptyTitle(), fsTitle)
			ui.Text(m.BotsSquadEmptyNote()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5), style.TextAlign(style.Center))
		})
		ui.Row().Style(style.Gap(8)).Children(func() {
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(m.BotsSquadImportPresets())).Disabled(owner.roles.busy).OnClick(func() {
				owner.importSquadPresets(m)
			})
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.BotsSquadNew())).OnClick(func() {
				owner.startNewSquadDraftInWindow()
			})
		})
	})
}

func (a *app) rolesDetailRepoPane(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	rw := &owner.rolesWin

	idx := slices.IndexFunc(owner.roles.repoRoles, func(dr roleDiscovered) bool { return dr.SourcePath == rw.selectedRepoPath })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if idx < 0 {
		ui.Column().Style(style.Padding(24, 16), style.Align(style.Center)).Children(func() {
			ui.Text(m.BotsRepoEmpty()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
		})
		return
	}
	dr := owner.roles.repoRoles[idx]
	r := dr.Role

	ui.Row().Key("rw-repo-head").Style(style.Padding(12, 16), style.Gap(12), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		owner.roleAvatar(r, tileMedium())
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				titleText(r.Name, fsTitle)
				rolePermBadge(m, r.Permission)
			})
			ui.Text(dr.SourcePath).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		})
		// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
		pressable(accentButton(m.BotsRepoImport())).Disabled(owner.roles.busy).OnClick(func() {
			owner.importRepoRole(m, dr)
		})
	})

	hline()

	ui.ScrollView().Key("rw-repo-scroll").Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Padding(16), style.Gap(12)).Children(func() {
			settingsGroupCard().Style(style.Padding(12, 16), style.Gap(8)).Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if r.Agent != "" {
					ui.Text(m.BotsAgentLabel()+": "+agentTitle(r.Agent)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if r.Description != "" {
					ui.Text(r.Description).Style(style.FontSize(fsBody), style.LineHeight(1.5))
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if len(r.WritePaths) > 0 {
					ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
						for _, wp := range r.WritePaths {
							// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.fill)).Children(func() {
								ui.Text(wp).Style(style.FontSize(fsSmall), style.Font(monoFont))
							})
						}
					})
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if dr.Soul != "" {
				settingsGroupCard().Style(style.Padding(12, 16), style.Gap(8)).Children(func() {
					ui.Text(m.BotsSoulTab()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
					ui.Text(dr.Soul).Style(style.FontSize(fsSmall), style.LineHeight(1.5)).Selectable()
				})
			}
		})
	})
}

// roleEditorBasicFields 渲染角色基础身份与引擎表单（含单行「一句话简介」）。
func (a *app) roleEditorBasicFields(m locales.Messages, f *roleFormState) {
	c := ui.Current()
	owner := a.rolesOwner()
	t := c.Theme()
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
			}, func() {
				owner.roleAvatarView(f.avatarPreview, previewSHA, f.id, f.name, f.color, tileLarge(), nil)
			})
			ui.Column().Style(style.Gap(6), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				hasCustom := f.avatarPreview != nil || (f.avatar != "" && !f.avatarRemove)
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
				ui.Text(m.BotsAvatarHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			})
		})
		previewRef := f.avatar
		if f.avatarRemove || f.avatarPreview != nil {
			previewRef = ""
		}
		winkfoldPickerPanel("role-avatar-wf", &f.avatarPicker, previewRef, winkfold.DefaultPackBot, true, func(ref string) {
			f.avatar = ref
			f.avatarData = nil
			f.avatarPreview = nil
			f.avatarRemove = false
		})

		ui.Row().Style(style.Gap(12)).Children(func() {
			ui.Column().Style(style.Gap(4), style.Grow(1), style.Basis(0)).Children(func() {
				ui.Text(m.BotsNameLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				fieldInput(&f.name, m.BotsNamePlaceholder())
			})
			ui.Column().Style(style.Gap(4), style.Grow(1), style.Basis(0)).Children(func() {
				ui.Text(m.BotsSummaryLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				fieldInput(&f.desc, m.BotsSummaryPlaceholder())
			})
		})

		ui.Column().Style(style.Gap(6)).Children(func() {
			ui.Text(m.BotsColorLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				for i := 0; i < store.BotColorCount; i++ {
					col := dataColor(t, i)
					selected := store.NormalizeBotColor(f.color) == i
					dot := ui.Box().Key(fmt.Sprintf("role-color-%d", i)).Style(style.Width(sz(24)), style.Height(sz(24)), style.Radius(full(sz(24))), style.Background(col), style.Align(style.Center), style.Justify(style.Center)).Role(ui.RoleButton).Focusable()
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if selected {
						dot.Children(func() {
							ui.Icon(iconCheck).Style(style.FontSize(fsSmall), style.TextColor(white))
						})
					}
					// TODO(mygo 1.0): this handler changes f.color, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					dot.OnClick(func() {
						f.color = i
					})
				}
			})
		})

		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(m.BotsAgentLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				ui.Spacer()
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if f.agent != "" {
					clearBtn := ui.Box().Key("role-agent-clear").Style(style.Padding(2, 6), style.Radius(rSmall)).Role(ui.RoleButton).Focusable()
					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					if clearBtn.Hovered() {
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						clearBtn.Background(colors(t).wash)
					}
					clearBtn.Children(func() {
						ui.Text(m.BotsAgentClear()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					})
					// TODO(mygo 1.0): this handler changes f.agent, f.model, f.modelLabel, f.effort, f.modelDirty, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					clearBtn.OnClick(func() {
						f.agent, f.model, f.modelLabel, f.effort = "", "", "", ""
						f.modelDirty = true
					})
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if len(choices) == 0 {
				ui.Text(m.TasksNoAgents()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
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

		ui.Column().Style(style.Gap(6)).Children(func() {
			ui.Text(m.BotsPermLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			segmented(&f.permIdx, m.BotsPermLabel(),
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
			ui.Text(hint).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
		})

		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Text(m.BotsWorkspaceLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
			wsChoices := []workspaceChoice{{id: "", value: "", title: m.BotsWorkspaceNone()}}
			for _, proj := range owner.projects {
				for _, w := range owner.byProject[proj.ID] {
					wsChoices = append(wsChoices, workspaceChoice{id: w.ID, value: w.ID, title: owner.workspaceLabel(m, w)})
				}
			}
			// TODO(mygo 1.0): chooseWorkspaceTitle no longer takes a context: give the key to the element it makes with .Key
			chooseWorkspaceTitle(&f.wsID, wsChoices)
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
