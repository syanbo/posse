package app

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/store"
	"posse/locales"
)

type scheduleInfo struct {
	store.Schedule
	RoleName      string             `json:"roleName,omitempty"`
	ProjectName   string             `json:"projectName,omitempty"`
	WorkspaceName string             `json:"workspaceName,omitempty"`
	UnreadCount   int                `json:"unreadCount"`
	LastRun       *store.ScheduleRun `json:"lastRun,omitempty"`
}

type scheduleDetail struct {
	scheduleInfo
	Memory string              `json:"memory,omitempty"`
	Runs   []store.ScheduleRun `json:"runs"`
}

type scheduleLarkTarget struct {
	BotID   string `json:"botId"`
	BotName string `json:"botName"`
	ChatID  string `json:"chatId"`
	Label   string `json:"label"`
}

type schedulesView struct {
	list        []scheduleInfo
	sel         string
	scroll      string
	home        bool
	detail      *scheduleDetail
	listScroll  *ui.ScrollState
	lastRunKey  map[string]string
	unsupported bool
	larkTargets []scheduleLarkTarget

	// 新建/编辑定时任务对话框
	editing       bool
	focusName     bool
	submitting    bool
	dialogGen     uint64
	editID        string
	origWorkspace string
	origBotID     string
	origLarkBot   string
	origLarkChat  string
	larkLoaded    bool
	fWorkspace    string
	fName         string
	fExpr         string
	fTimezone     string
	fBotID        string
	fAgent        string
	fWSMode       int // 0 new-per-run, 1 existing
	fReuseSession bool
	fPerm         int // 0 readonly, 1 ask, 2 skip
	fPrecheck     string
	fPrompt       string
	fUseMemory    bool
	fNotifyMobile bool
	fLarkTarget   int // 0 none, 1..len(larkTargets)
}

func (a *app) schedulesSupported() bool {
	if a.remoteInfo != nil && !slices.Contains(a.remoteInfo.Features, "schedules.v1") {
		return false
	}
	return !a.sched.unsupported
}

func (a *app) scheduleUnreadCount() int {
	n := 0
	for _, s := range a.sched.list {
		n += s.UnreadCount
	}
	return n
}

func (a *app) scheduleByID(id string) *scheduleInfo {
	for i := range a.sched.list {
		if a.sched.list[i].ID == id {
			return &a.sched.list[i]
		}
	}
	return nil
}

func (a *app) wantedSchedule() string {
	a.wantMu.Lock()
	defer a.wantMu.Unlock()
	return a.wantSched
}

func (a *app) setWantedSchedule(id string) {
	a.wantMu.Lock()
	a.wantSched = id
	a.wantMu.Unlock()
}

func (a *app) openSchedule(id string) {
	a.selected, a.revealSel = taskBoardID, true
	a.selectSchedule(id)
}

func (a *app) showScheduleHome() {
	a.sched.home = true
	a.sched.sel, a.sched.scroll, a.sched.detail = "", "", nil
	a.setWantedSchedule("")
}

func (a *app) selectSchedule(id string) {
	if a.sched.sel == id && !a.sched.home {
		return
	}
	a.sched.home = false
	a.sched.sel = id
	a.sched.detail = nil
	a.setWantedSchedule(id)
	a.pollForce.Store(true)
	if !a.refreshQueued.Swap(true) {
		go a.refresh()
	}
}

func (a *app) applySchedules(list []scheduleInfo, detail *scheduleDetail) {
	a.sched.list = list
	if detail != nil && detail.ID == a.sched.sel {
		a.sched.detail = detail
	}
	if a.sched.sel != "" && a.scheduleByID(a.sched.sel) == nil {
		a.sched.sel, a.sched.detail = "", nil
	}
	if a.sched.lastRunKey == nil {
		a.sched.lastRunKey = map[string]string{}
	}
	for id := range a.sched.lastRunKey {
		if a.scheduleByID(id) == nil {
			delete(a.sched.lastRunKey, id)
		}
	}
	m := appL()
	for _, sc := range list {
		if sc.LastRun == nil {
			continue
		}
		key := sc.LastRun.ID + ":" + sc.LastRun.Status
		prev, seen := a.sched.lastRunKey[sc.ID]
		a.sched.lastRunKey[sc.ID] = key
		if !seen || prev == key || !sc.NotifyDesktop || !sc.LastRun.Unread {
			continue
		}
		var title string
		switch sc.LastRun.Status {
		case store.ScheduleRunNeedsReview:
			title = m.SchedNoticeReview()
		case store.ScheduleRunFailed, store.ScheduleRunTimedOut:
			title = m.SchedNoticeFailed()
		default:
			continue
		}
		if a.state.NotifyOff || a.screenSaverActive() || (a.win.IsFocused() && a.selected == taskBoardID && !a.sched.home && a.sched.sel == sc.ID) {
			continue
		}
		n := mygo.NewNotification(mygo.NotificationOptions{ID: "posse-sched:" + sc.ID + ":" + sc.LastRun.ID, Title: title, Body: sc.Name, Group: "tasks"})
		go func() {
			if err := n.Show(); err != nil {
				log.Printf("schedule notification: %v", err)
			}
		}()
	}
}

// --- 动作

func (a *app) openScheduleDialog(edit *scheduleInfo) {
	if !a.schedulesSupported() || !a.request().canWrite() {
		return
	}
	s := &a.sched
	s.editing = true
	s.focusName = true
	s.submitting = false
	s.dialogGen++
	gen := s.dialogGen
	s.larkLoaded = false
	if edit != nil {
		s.editID = edit.ID
		s.origWorkspace = edit.WorkspaceName
		s.origBotID = edit.BotID
		s.origLarkBot = edit.NotifyLarkBot
		s.origLarkChat = edit.NotifyLarkChat
		s.fName = edit.Name
		s.fExpr = edit.Expr
		s.fTimezone = edit.Timezone
		s.fBotID = edit.BotID
		s.fAgent = edit.Agent
		s.fWorkspace = edit.WorkspaceName
		if edit.WorkspaceMode == store.ScheduleWSExisting {
			s.fWSMode = 1
		} else {
			s.fWSMode = 0
		}
		s.fReuseSession = edit.SessionMode == store.ScheduleSessionReuse && edit.WorkspaceMode == store.ScheduleWSExisting && edit.Agent != store.ScheduleAgentShell
		switch edit.Permission {
		case store.SchedulePermAsk:
			s.fPerm = 1
		case store.SchedulePermSkip:
			s.fPerm = 2
		default:
			s.fPerm = 0
		}
		if s.fAgent != store.ScheduleAgentShell && s.fPerm == 0 && !agent.SupportsHardReadOnly(s.fAgent) {
			s.fPerm = 1
		}
		s.fPrecheck = edit.PrecheckCmd
		s.fPrompt = edit.Prompt
		s.fUseMemory = edit.UseMemory
		s.fNotifyMobile = edit.NotifyMobile
		s.fLarkTarget = 0
		for i, lt := range s.larkTargets {
			if lt.BotID == edit.NotifyLarkBot && lt.ChatID == edit.NotifyLarkChat {
				s.fLarkTarget = i + 1
				break
			}
		}
	} else {
		s.editID = ""
		s.origWorkspace = ""
		s.origBotID = ""
		s.origLarkBot = ""
		s.origLarkChat = ""
		s.fName = ""
		s.fExpr = "0 9 * * 1-5"
		s.fTimezone = ""
		s.fBotID = ""
		choices := a.agentChoices()
		if len(choices) > 0 {
			s.fAgent = choices[0]
		} else {
			s.fAgent = agent.Known[0]
		}
		if w := a.workspace(a.selected); w != nil {
			s.fWorkspace = w.Label
		} else if len(a.workspaces) > 0 {
			s.fWorkspace = a.workspaces[0].Label
		}
		s.fWSMode = 0
		s.fReuseSession = false
		s.fPerm = 0
		if !agent.SupportsHardReadOnly(s.fAgent) {
			s.fPerm = 1
		}
		s.fPrecheck = ""
		s.fPrompt = ""
		s.fUseMemory = true
		s.fNotifyMobile = true
		s.fLarkTarget = 0
	}
	if owner := a.rolesOwner(); owner != nil && len(owner.roles.list) == 0 && !owner.roles.loading {
		owner.loadRoles()
	}
	r := a.request()
	if r.client == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var targets []scheduleLarkTarget
		if r.invoke(ctx, "schedule.larkTargets", nil, &targets) == nil {
			r.update(func() {
				if a.sched.dialogGen != gen {
					return
				}
				a.sched.larkTargets = targets
				a.sched.larkLoaded = true
				if edit != nil {
					for i, lt := range targets {
						if lt.BotID == edit.NotifyLarkBot && lt.ChatID == edit.NotifyLarkChat {
							a.sched.fLarkTarget = i + 1
							break
						}
					}
				}
			})
		}
	}()
}

func (a *app) submitScheduleDialog(runTest bool) {
	if !a.request().canWrite() || a.sched.submitting {
		return
	}
	s := &a.sched
	w := a.workspaceByLabel(s.fWorkspace)
	if (s.editID == "" && w == nil) || strings.TrimSpace(s.fName) == "" || strings.TrimSpace(s.fExpr) == "" || strings.TrimSpace(s.fPrompt) == "" {
		return
	}
	wsMode := store.ScheduleWSNewPerRun
	if s.fWSMode == 1 {
		wsMode = store.ScheduleWSExisting
	}
	isShell := s.fBotID == "" && s.fAgent == store.ScheduleAgentShell
	sessMode := store.ScheduleSessionNew
	if wsMode == store.ScheduleWSExisting && !isShell && s.fReuseSession {
		sessMode = store.ScheduleSessionReuse
	}
	perm := store.SchedulePermReadOnly
	useMem := s.fUseMemory
	notifyMob := s.fNotifyMobile
	if isShell {
		perm = ""
		useMem = false
		notifyMob = false
	} else {
		switch s.fPerm {
		case 1:
			perm = store.SchedulePermAsk
		case 2:
			perm = store.SchedulePermSkip
		}
	}
	editID := s.editID
	gen := s.dialogGen
	params := map[string]any{
		"name":          strings.TrimSpace(s.fName),
		"expr":          strings.TrimSpace(s.fExpr),
		"timezone":      strings.TrimSpace(s.fTimezone),
		"workspaceMode": wsMode,
		"sessionMode":   sessMode,
		"precheckCmd":   strings.TrimSpace(s.fPrecheck),
		"prompt":        strings.TrimSpace(s.fPrompt),
		"useMemory":     useMem,
		"notifyMobile":  notifyMob,
	}
	if s.fBotID != "" {
		params["botId"] = s.fBotID
	} else {
		if editID != "" && s.origBotID != "" {
			params["botId"] = ""
		}
		params["agent"] = s.fAgent
		params["permission"] = perm
	}
	// 编辑 project 级计划时，未显式选择新工作区则不覆写原 projectId/workspaceId
	if w != nil && (editID == "" || s.fWorkspace != s.origWorkspace) {
		params["workspace"] = w.ID
	}
	// 仅在加载完飞书目标后或新建时提交飞书配置，防止编辑态丢失原有 bot/chat
	if editID == "" || s.larkLoaded {
		larkBot, larkChat := "", ""
		if s.fLarkTarget > 0 && s.fLarkTarget <= len(s.larkTargets) {
			lt := s.larkTargets[s.fLarkTarget-1]
			larkBot, larkChat = lt.BotID, lt.ChatID
		}
		if editID == "" || larkBot != s.origLarkBot || larkChat != s.origLarkChat {
			params["notifyLarkBot"] = larkBot
			params["notifyLarkChat"] = larkChat
		}
	}
	s.submitting = true
	r := a.request()
	go func() {
		var saved scheduleInfo
		var err error
		if editID == "" {
			params["enabled"] = false
			err = r.call("schedule.create", params, &saved, 15*time.Second)
			if err == nil && runTest && saved.ID != "" {
				r.call("schedule.run", map[string]any{"id": saved.ID, "test": true}, nil, 15*time.Second)
			}
		} else {
			params["id"] = editID
			err = r.call("schedule.update", params, &saved, 15*time.Second)
		}
		r.update(func() {
			if a.sched.dialogGen != gen {
				return
			}
			a.sched.submitting = false
			if err == nil {
				a.sched.editing = false
			}
		})
		if err != nil {
			return
		}
		r.refresh()
		r.update(func() {
			a.refreshSelectedRoleUsage()
			if saved.ID != "" {
				a.selectSchedule(saved.ID)
			}
		})
	}()
}

func (a *app) toggleScheduleEnabled(sc scheduleInfo) {
	if !a.request().canWrite() {
		return
	}
	r := a.request()
	next := !sc.Enabled
	go func() {
		r.call("schedule.update", map[string]any{"id": sc.ID, "enabled": next}, nil, 10*time.Second)
		r.refresh()
	}()
}

func (a *app) runScheduleNow(sc scheduleInfo) {
	if !a.request().canWrite() {
		return
	}
	r := a.request()
	go func() {
		r.call("schedule.run", map[string]any{"id": sc.ID}, nil, 15*time.Second)
		r.refresh()
	}()
}

func (a *app) markScheduleRead(scheduleID, runID string) {
	a.setScheduleRunUnread(scheduleID, runID, false)
}

func (a *app) setScheduleRunUnread(scheduleID, runID string, unread bool) {
	if !a.request().canWrite() {
		return
	}
	if unread && runID == "" {
		return
	}
	// 乐观更新本地已加载的未读计数与运行卡片状态，交互后红点立即反馈，随后经 refresh 与常驻进程对齐
	a.applyScheduleUnreadLocal(scheduleID, runID, unread)
	r := a.request()
	go func() {
		params := map[string]any{}
		if runID != "" {
			params["runId"] = runID
			if unread {
				params["unread"] = true
			}
		} else {
			params["id"] = scheduleID
		}
		r.call("schedule.markRead", params, nil, 10*time.Second)
		r.refresh()
	}()
}

func (a *app) applyScheduleUnreadLocal(scheduleID, runID string, unread bool) {
	if runID == "" {
		for i := range a.sched.list {
			if a.sched.list[i].ID == scheduleID {
				a.sched.list[i].UnreadCount = 0
				if a.sched.list[i].LastRun != nil {
					a.sched.list[i].LastRun.Unread = false
				}
				break
			}
		}
		if a.sched.detail != nil && a.sched.detail.ID == scheduleID {
			a.sched.detail.UnreadCount = 0
			if a.sched.detail.LastRun != nil {
				a.sched.detail.LastRun.Unread = false
			}
			for i := range a.sched.detail.Runs {
				a.sched.detail.Runs[i].Unread = false
			}
		}
		return
	}
	delta := 0
	if a.sched.detail != nil && a.sched.detail.ID == scheduleID {
		for i := range a.sched.detail.Runs {
			if a.sched.detail.Runs[i].ID != runID {
				continue
			}
			if a.sched.detail.Runs[i].Unread != unread {
				a.sched.detail.Runs[i].Unread = unread
				if unread {
					delta = 1
				} else {
					delta = -1
				}
			}
			break
		}
		if delta != 0 {
			a.sched.detail.UnreadCount = max(0, a.sched.detail.UnreadCount+delta)
		}
		if a.sched.detail.LastRun != nil && a.sched.detail.LastRun.ID == runID {
			a.sched.detail.LastRun.Unread = unread
		}
	}
	for i := range a.sched.list {
		if a.sched.list[i].ID != scheduleID {
			continue
		}
		if delta == 0 && a.sched.list[i].LastRun != nil && a.sched.list[i].LastRun.ID == runID && a.sched.list[i].LastRun.Unread != unread {
			if unread {
				delta = 1
			} else {
				delta = -1
			}
		}
		if delta != 0 {
			a.sched.list[i].UnreadCount = max(0, a.sched.list[i].UnreadCount+delta)
		}
		if a.sched.list[i].LastRun != nil && a.sched.list[i].LastRun.ID == runID {
			a.sched.list[i].LastRun.Unread = unread
		}
		break
	}
}

func (a *app) askDeleteSchedule(m locales.Messages, sc scheduleInfo) {
	if !a.request().canWrite() {
		return
	}
	r := a.request()
	a.confirm(m.SchedDeleteConfirm(sc.Name), m.SchedDeleteBody(), m.SchedDelete(), func() {
		go func() {
			r.call("schedule.delete", map[string]any{"id": sc.ID}, nil, 10*time.Second)
			r.refresh()
			r.update(func() { a.refreshSelectedRoleUsage() })
		}()
	})
}

// --- 侧栏与主区界面

func (a *app) scheduleSidebarItem() ui.Element {
	schedUnread := a.scheduleUnreadCount()
	var badge func()
	if schedUnread > 0 {
		badge = func() {
			statusGlyph(agent.StatusWaiting, smallIcon())
		}
	}
	item := a.navTile(taskBoardID, iconSchedule, L().SchedTitle(), badge)
	if a.revealSel && a.selected == taskBoardID {
		item.ScrollIntoView(ui.ScrollIntoViewOptions{})
		a.revealSel = false
	}
	return item
}

func (a *app) scheduleSidebar() {
	m := L()
	a.moduleHeader(a.moduleLabel(taskBoardID, m.SchedTitle()), func() {
		if a.schedulesSupported() && a.request().canWrite() {
			iconButton(iconPlus, m.SchedNewEllipsis()).OnClick(func() {
				a.openScheduleDialog(nil)
				a.markDirty()
			})
		}
	})
	if !a.schedulesSupported() {
		mutedText(m.SchedUnsupported(), style.Padding(4, 20))
		return
	}
	ui.Column().Style(style.Grow(1), style.MinHeight(0)).Focusable().FocusRing(false).Label(m.SchedList()).Children(func() {
		a.scheduleSidebarList()
	})
}

func (a *app) stepSchedule(step int) {
	if len(a.sched.list) == 0 {
		return
	}
	i := -1
	if !a.sched.home {
		i = slices.IndexFunc(a.sched.list, func(s scheduleInfo) bool { return s.ID == a.sched.sel })
	}
	j := i + step
	if i < 0 {
		j = 0
		if step < 0 {
			j = len(a.sched.list) - 1
		}
	}
	if j >= 0 && j < len(a.sched.list) {
		a.sched.scroll = a.sched.list[j].ID
		a.selectSchedule(a.sched.list[j].ID)
	}
}

func (a *app) scheduleSidebarList() {
	_, p := curPalette()
	m := L()
	ui.OnCleanup(afterUI(30*time.Second, a.markDirty))
	if len(a.sched.list) == 0 {
		mutedText(m.SchedEmptyTitle(), style.Padding(4, 20))
		return
	}
	if a.sched.listScroll == nil {
		a.sched.listScroll = ui.NewScrollState()
	}
	list := ui.List(a.sched.list, func(sc scheduleInfo) string { return sc.ID }, func(sc scheduleInfo, _ ui.ListRow) {
		a.scheduleRow(sc)
	}).Style(style.Grow(1), style.Padding(0, 0, 8, 0), style.Gap(4))
	list.TrackScroll(a.sched.listScroll)
	fadeEdges(list.Element, a.sched.listScroll, p.side)
	if a.sched.scroll != "" {
		for i, sc := range a.sched.list {
			if sc.ID == a.sched.scroll {
				list.ScrollTo(i, 0)
				break
			}
		}
		a.sched.scroll = ""
	}
}

func (a *app) scheduleRow(sc scheduleInfo) {
	_, p := curPalette()
	m := L()
	row := ui.Row().Key(sc.ID).Style(style.Margin(0, 8), style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Align(style.Start))
	selectedBg(row, a.sched.sel == sc.ID && !a.sched.home)
	row.Children(func() {
		ui.Box().Style(style.Padding(2, 0, 0, 0)).Children(func() {
			scheduleAgentTile(sc.Agent, smallIcon())
		})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				bodyText(sc.Name, style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
				ui.Spacer()
				if sc.UnreadCount > 0 {
					smallText(fmt.Sprint(sc.UnreadCount), p.honey, style.FontWeight(style.Weight(fwBold)), style.FontFeatures("tnum"), style.NoShrink(true))
				}
			})
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				mutedText(sc.Expr, style.Font(monoFont), style.MaxLines(1), style.Shrink(1))
				statusLbl, statusCol := m.SchedStatusPaused(), style.Palette.TextMuted
				if sc.Enabled {
					statusLbl, statusCol = m.SchedStatusEnabled(), p.sage
				}
				ui.Spacer()
				smallText(statusLbl, statusCol, style.NoShrink(true))
			})
			if sc.Enabled && sc.NextRunAt != nil {
				mutedText(m.SchedNextRun(sc.NextRunAt.Local()), style.FontFeatures("tnum"), style.MaxLines(1))
			} else if sc.WorkspaceName != "" {
				mutedText(sc.WorkspaceName, style.MaxLines(1))
			}
		})
	})
	row.OnClick(func() { a.selectSchedule(sc.ID); a.markDirty() })
}

func (a *app) scheduleBoard() {
	m := L()
	if !a.schedulesSupported() {
		a.setWantedSchedule("")
		a.band(func() {
			titleText(m.SchedTitle(), fsTitle).Style(style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
			ui.Spacer()
			a.closeBoardButton()
		})
		a.scheduleUnsupportedBoard()
		return
	}
	if a.sched.home {
		a.setWantedSchedule("")
	} else {
		a.setWantedSchedule(a.sched.sel)
	}
	sel := a.scheduleByID(a.sched.sel)
	if !a.sched.home && sel == nil && len(a.sched.list) > 0 {
		a.selectSchedule(a.sched.list[0].ID)
		sel = &a.sched.list[0]
	}

	a.band(func() {
		label := m.SchedTitle()
		if sel != nil && !a.sched.home {
			label = sel.Name
		}
		titleText(label, fsTitle).Style(style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
		ui.Spacer()
		if sel != nil && !a.sched.home && a.request().canWrite() {
			if sel.UnreadCount > 0 {
				iconButton(iconCheck, m.SchedMarkAllRead()).OnClick(func() {
					a.markScheduleRead(sel.ID, "")
				})
			}
			iconButton(iconBolt, m.SchedRunNow()).OnClick(func() {
				a.runScheduleNow(*sel)
			})
			toggleIcon, toggleLbl := iconPlay, m.SchedEnable()
			if sel.Enabled {
				toggleIcon, toggleLbl = iconPause, m.SchedPause()
			}
			iconButton(toggleIcon, toggleLbl).OnClick(func() {
				a.toggleScheduleEnabled(*sel)
			})
			iconButton(iconPencil, m.SchedEdit()).OnClick(func() {
				a.openScheduleDialog(sel)
				a.markDirty()
			})
			iconButton(iconTrash, m.SchedDelete()).OnClick(func() {
				a.askDeleteSchedule(m, *sel)
				a.markDirty()
			})
		}
		a.closeBoardButton()
	})

	if len(a.sched.list) == 0 {
		a.scheduleEmptyBoard()
		return
	}
	ui.Column().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		if sel != nil && !a.sched.home {
			ui.ScrollView().TrackScroll(a.scrollSlot("sched-detail", sel.ID)).Style(style.Grow(1)).Children(func() { a.scheduleDetailView(*sel) })
			return
		}
		a.scheduleOverviewCard()
	})
	ui.Shortcut(0, ui.KeyDown, func() {
		if a.sched.editing || a.confirming {
			return
		}
		a.stepSchedule(1)
		a.markDirty()
	})
	ui.Shortcut(0, ui.KeyUp, func() {
		if a.sched.editing || a.confirming {
			return
		}
		a.stepSchedule(-1)
		a.markDirty()
	})
}

func scheduleEmptyCard(title, body string, padded bool, action func()) {
	_, p := curPalette()
	col := ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center))
	if padded {
		col.Style(style.Padding(pageGap))
	}
	col.Children(func() {
		emptyCard().Style(style.MaxWidth(440), style.Padding(24), style.Gap(12)).Children(func() {
			tile(iconSchedule, 48, p.tint, style.Palette.Accent)
			ui.Column().Style(style.Gap(6)).Children(func() {
				titleText(title, fsPage)
				bodyText(body, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
			})
			if action != nil {
				action()
			}
		})
	})
}

func (a *app) scheduleUnsupportedBoard() {
	m := L()
	scheduleEmptyCard(m.SchedTitle(), m.SchedUnsupported(), true, nil)
}

func (a *app) scheduleEmptyBoard() {
	m := L()
	var action func()
	if a.request().canWrite() {
		action = func() {
			pressable(accentButton(m.SchedNewEllipsis())).OnClick(func() { a.openScheduleDialog(nil); a.markDirty() })
		}
	}
	scheduleEmptyCard(m.SchedEmptyTitle(), m.SchedEmptyBody(), true, action)
}

func (a *app) scheduleOverviewCard() {
	m := L()
	scheduleEmptyCard(m.SchedTitle(), m.SchedHomeNote(), true, nil)
}

func (a *app) scheduleDetailView(sc scheduleInfo) {
	_, p := curPalette()
	m := L()
	var detail *scheduleDetail
	if a.sched.detail != nil && a.sched.detail.ID == sc.ID {
		detail = a.sched.detail
	}
	codeBox := func(text string, extra ...style.Attr) {
		ui.Box().Style(style.Background(p.code), style.Radius(rRow), style.Padding(8, 12)).Children(func() {
			ui.Text(text).Style(style.FontSize(fsSmall), style.Font(monoFont)).Style(extra...).Selectable()
		})
	}

	ui.Column().Style(style.Gap(pageGap), style.Padding(pageGap, pageGap, pageGap+16, pageGap)).Children(func() {
		// 配置摘要卡片
		a.block(m.SchedSectionConfig(), func() {
			ui.Column().Style(style.Gap(8)).Children(func() {
				ui.Row().Style(style.Gap(12), style.Wrap(true), style.Align(style.Center)).Children(func() {
					scheduleAgentTile(sc.Agent, smallIcon())
					bodyText(scheduleAgentLabel(m, sc.Agent), style.FontWeight(style.Weight(fwMedium)))
					if sc.RoleName != "" {
						ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.wash), style.NoShrink(true)).Children(func() {
							mutedText(sc.RoleName, style.SingleLine(true))
						})
					}
					ui.Text(sc.Expr).Style(style.FontSize(fsCode), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
					if sc.Timezone != "" {
						mutedText(sc.Timezone, style.Font(monoFont))
					}
					statusLbl, statusCol := m.SchedStatusPaused(), style.Palette.TextMuted
					if sc.Enabled {
						statusLbl, statusCol = m.SchedStatusEnabled(), p.sage
					}
					smallText(statusLbl, statusCol, style.FontWeight(style.Weight(fwMedium)))
					if sc.Enabled && sc.NextRunAt != nil {
						mutedText(m.SchedNextRun(sc.NextRunAt.Local()), style.FontFeatures("tnum"))
					}
				})
				ui.Row().Style(style.Gap(12), style.Wrap(true), style.Align(style.Center)).Children(func() {
					wsLabel := sc.WorkspaceName
					if wsLabel == "" {
						wsLabel = sc.ProjectName
					}
					if wsLabel != "" {
						mutedText(wsLabel)
					}
					modeLbl := m.SchedWSNewPerRun()
					if sc.WorkspaceMode == store.ScheduleWSExisting {
						modeLbl = m.SchedWSExisting()
					}
					mutedText(modeLbl)
					if sc.WorkspaceMode == store.ScheduleWSNewPerRun {
						mutedText(m.SchedMetaWorktreeKeep(sc.KeepWorktrees), style.FontFeatures("tnum"))
					}
					if sc.Agent != store.ScheduleAgentShell && sc.SessionMode == store.ScheduleSessionReuse {
						mutedText(m.SchedSessionReuse())
					}
					if sc.Agent != store.ScheduleAgentShell {
						mutedText(schedulePermLabel(m, sc.Permission))
					}
					mutedText(m.SchedMetaTimeout(max(1, sc.TimeoutSec/60), sc.GraceMinutes), style.FontFeatures("tnum"))
				})
				if sc.PrecheckCmd != "" {
					codeBox(sc.PrecheckCmd, style.TextColor(style.Palette.TextMuted))
				}
				if sc.Agent == store.ScheduleAgentShell {
					codeBox(sc.Prompt, style.LineHeight(1.5))
				} else {
					bodyText(sc.Prompt, style.LineHeight(1.55)).Selectable()
				}
			})
		})

		// memory.md 卡片
		if sc.UseMemory && sc.Agent != store.ScheduleAgentShell {
			a.block(m.SchedSectionMemory(), func() {
				if detail != nil && strings.TrimSpace(detail.Memory) != "" {
					mutedText(detail.Memory, style.LineHeight(1.55)).Selectable()
				} else {
					mutedText(m.SchedMemoryEmpty())
				}
			})
		}

		// 运行收件箱卡片
		a.block(m.SchedSectionRuns(), func() {
			if detail == nil || len(detail.Runs) == 0 {
				bodyText(m.SchedRunsEmpty(), style.TextColor(style.Palette.TextMuted))
				return
			}
			ui.Column().Style(style.Gap(8)).Children(func() {
				for _, run := range detail.Runs {
					a.scheduleRunCard(sc, run)
				}
			})
		})
	})
}

func scheduleRunCanMarkUnread(run store.ScheduleRun) bool {
	return store.ScheduleRunCanMarkUnread(run.Status)
}

func (a *app) scheduleRunTarget(sc scheduleInfo, run store.ScheduleRun) (wsID, termID string) {
	if run.TaskID != "" {
		if t := a.task(run.TaskID); t != nil && t.Worker != "" {
			if ws, term := a.findTerminal(t.Worker); ws != nil && term != nil {
				return ws.ID, term.ID
			}
		}
	}
	if run.WorkspaceID != "" && (run.OwnedWorkspace || sc.WorkspaceMode == store.ScheduleWSNewPerRun) {
		if w := a.workspace(run.WorkspaceID); w != nil {
			return w.ID, ""
		}
	}
	return "", ""
}

func (a *app) scheduleRunCard(sc scheduleInfo, run store.ScheduleRun) {
	t, p := curPalette()
	m := L()
	lbl, col := scheduleRunStatus(m, t, run.Status)
	wsID, termID := a.scheduleRunTarget(sc, run)
	ui.Column().Key(run.ID).Style(style.Background(p.code), style.Radius(rControl), style.Padding(12), style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			if run.Unread {
				d := sz(6)
				ui.Box().Style(style.Width(d), style.Height(d), style.Radius(full(d)), style.Background(p.honey), style.NoShrink(true))
			}
			smallText(lbl, col, style.FontWeight(style.Weight(fwBold)))
			mutedText(m.SchedRunAt(run.ScheduledAt.Local()), style.FontFeatures("tnum"))
			mutedText(run.TriggerKind, style.Font(monoFont))
			if run.StartedAt != nil && run.EndedAt != nil && !run.EndedAt.Before(*run.StartedAt) {
				dur := run.EndedAt.Sub(*run.StartedAt).Truncate(time.Second)
				mutedText(dur.String(), style.Font(monoFont), style.FontFeatures("tnum"))
			}
			ui.Spacer()
			openTarget := func(label string, fn func()) {
				pressable(textButton(label)).OnClick(func() {
					if run.Unread && a.request().canWrite() {
						a.setScheduleRunUnread(sc.ID, run.ID, false)
					}
					fn()
					a.markDirty()
				})
			}
			if termID != "" {
				openTarget(m.DiscOpenTerminal(), func() { a.openTerminal(wsID, termID) })
			} else if wsID != "" {
				openTarget(m.SchedOpenWorkspace(), func() { a.selected, a.revealSel = wsID, true })
			}
			if a.request().canWrite() {
				if run.Unread {
					pressable(textButton(m.SchedMarkRead())).OnClick(func() { a.setScheduleRunUnread(sc.ID, run.ID, false) })
				} else if scheduleRunCanMarkUnread(run) {
					pressable(textButton(m.SchedMarkUnread())).OnClick(func() { a.setScheduleRunUnread(sc.ID, run.ID, true) })
				}
			}
		})
		if run.Summary != "" {
			bodyText(run.Summary, style.LineHeight(1.5)).Selectable()
		}
		if rep := strings.TrimSpace(run.Report); rep != "" && rep != strings.TrimSpace(run.Summary) {
			mutedText(trimScheduleOutput(rep, 4000), style.Font(monoFont), style.LineHeight(1.45)).Selectable()
		}
		if run.PrecheckOut != "" {
			mutedText(run.PrecheckOut, style.Font(monoFont)).Selectable()
		}
	})
}

func scheduleAgentLabel(m locales.Messages, ag string) string {
	if ag == store.ScheduleAgentShell {
		return m.SchedAgentShell()
	}
	return agentTitle(ag)
}

func scheduleAgentTile(ag string, size float32) ui.Element {
	if ag == store.ScheduleAgentShell {
		return agentIcon(ag, size).Tooltip(scheduleAgentLabel(L(), ag))
	}
	return agentTile(ag, size)
}

func trimScheduleOutput(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	s = s[:limit]
	for !utf8.ValidString(s) && len(s) > 0 {
		s = s[:len(s)-1]
	}
	return s + "\n..."
}

func schedulePermLabel(m locales.Messages, perm string) string {
	switch perm {
	case store.SchedulePermAsk:
		return m.SchedPermAsk()
	case store.SchedulePermSkip:
		return m.SchedPermSkip()
	default:
		return m.SchedPermReadOnly()
	}
}

func scheduleRunStatus(m locales.Messages, t *ui.Theme, status string) (string, style.Color) {
	p := colors(t)
	switch status {
	case store.ScheduleRunQueued:
		return m.SchedRunQueued(), p.sky
	case store.ScheduleRunPrechecking:
		return m.SchedRunPrechecking(), p.sky
	case store.ScheduleRunSkippedPrecheck:
		return m.SchedRunSkippedPrecheck(), t.TextMuted
	case store.ScheduleRunRunning:
		return m.SchedRunRunning(), t.Accent
	case store.ScheduleRunNeedsReview:
		return m.SchedRunNeedsReview(), p.honey
	case store.ScheduleRunSilentOK:
		return m.SchedRunSilentOK(), p.sage
	case store.ScheduleRunFailed:
		return m.SchedRunFailed(), t.Danger
	case store.ScheduleRunTimedOut:
		return m.SchedRunTimedOut(), t.Danger
	case store.ScheduleRunMissed:
		return m.SchedRunMissed(), t.TextMuted
	case store.ScheduleRunLost:
		return m.SchedRunLost(), t.Danger
	default:
		return status, t.TextMuted
	}
}

// --- 新建 / 编辑对话框

func (a *app) scheduleDialog() {
	s := &a.sched
	openSig := a.dialogOpenSig(&s.editing)
	anchoredDialog(openSig, 0.06, func(panel ui.Element) {
		c := ui.Current()
		panel.Key("schedule-dialog").Style(style.Width(560))

		formRev := ui.NewSignal(uint64(0))
		bumpForm := func() { formRev.Update(func(n uint64) uint64 { return n + 1 }) }

		type schedDialogKey struct {
			editing      bool
			dialogGen    uint64
			editID       string
			submitting   bool
			canWrite     bool
			workspace    string
			botID        string
			agent        string
			wsMode       int
			reuseSession bool
			perm         int
			larkTarget   int
			useMemory    bool
			notifyMobile bool
			optionsHash  uint64
			theme        *ui.Theme
			locale       string
			reduceMotion bool
		}
		ui.DynamicOn(func() schedDialogKey {
			a.sigs.track()
			if !s.editing {
				return schedDialogKey{}
			}
			const (
				offset64 = 14695981039346656037
				prime64  = 1099511628211
			)
			h := uint64(offset64)
			mixU64 := func(v uint64) { h = (h ^ v) * prime64 }
			mixStr := func(str string) {
				mixU64(uint64(len(str)))
				for i := 0; i < len(str); i++ {
					h = (h ^ uint64(str[i])) * prime64
				}
			}
			mixU64(uint64(len(a.workspaces)))
			for i := range a.workspaces {
				mixStr(a.workspaces[i].ID)
				mixStr(a.workspaces[i].Label)
			}
			if a == a.windowOwner() {
				if owner := a.rolesOwner(); owner != nil {
					mixU64(uint64(len(owner.roles.list)))
					for i := range owner.roles.list {
						r := &owner.roles.list[i]
						mixStr(r.ID)
						mixStr(r.Name)
						mixStr(r.Agent)
						mixStr(r.Avatar)
						mixStr(r.Permission)
						mixU64(uint64(r.Color))
					}
				}
			}
			mixU64(uint64(len(s.larkTargets)))
			for i := range s.larkTargets {
				mixStr(s.larkTargets[i].BotID)
				mixStr(s.larkTargets[i].ChatID)
				mixStr(s.larkTargets[i].Label)
			}
			return schedDialogKey{
				editing:      true,
				dialogGen:    s.dialogGen,
				editID:       s.editID,
				submitting:   s.submitting,
				canWrite:     a.request().canWrite(),
				workspace:    s.fWorkspace,
				botID:        s.fBotID,
				agent:        s.fAgent,
				wsMode:       s.fWSMode,
				reuseSession: s.fReuseSession,
				perm:         s.fPerm,
				larkTarget:   s.fLarkTarget,
				useMemory:    s.fUseMemory,
				notifyMobile: s.fNotifyMobile,
				optionsHash:  h,
				theme:        curTheme(),
				locale:       c.Locale(),
				reduceMotion: reduceMotion(c),
			}
		}, func(k schedDialogKey) {
			if !k.editing {
				return
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()

			m := L()
			heading := m.SchedNewTitle()
			if s.editID != "" {
				heading = m.SchedEditTitle()
			}
			titleText(heading, fsTitle)

			nameSig := ptrSignal(&s.fName, bumpForm)
			exprSig := ptrSignal(&s.fExpr, bumpForm)
			tzSig := ptrSignal(&s.fTimezone, bumpForm)
			precheckSig := ptrSignal(&s.fPrecheck, bumpForm)
			promptSig := ptrSignal(&s.fPrompt, bumpForm)
			var nameIn ui.Element

			ui.ScrollView().Key("schedule-fields").TrackScroll(a.scrollSlot("sched-dialog", s.editID)).Style(style.MinHeight(0), style.Shrink(1), style.Gap(12), style.Margin(0, -12, 0, 0), style.Padding(0, 12, 0, 0)).Children(func() {
				chooseWorkspaceTitle(&s.fWorkspace, a.workspaceChoices(m, a.workspaces), bumpForm)
				nameIn = fieldInputSig(nameSig, m.SchedFieldName()).Key("sched-name")
				if s.focusName {
					s.focusName = false
					nameIn.AutoFocus()
				}

				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, p := range []struct {
						label string
						expr  string
					}{
						{m.SchedPresetHourly(), "0 * * * *"},
						{m.SchedPresetDaily(), "0 9 * * *"},
						{m.SchedPresetWeekdays(), "0 9 * * 1-5"},
						{m.SchedPresetWeekly(), "0 9 * * 1"},
					} {
						expr := p.expr
						pressable(textButton(p.label)).OnClick(func() {
							s.fExpr = expr
							exprSig.Set(expr)
							bumpForm()
						})
					}
				})
				ui.Row().Style(style.Gap(8)).Children(func() {
					ui.Column().Style(style.Basis(0), style.MinWidth(0), style.Grow(1)).Children(func() {
						fieldInputSig(exprSig, m.SchedFieldCron()).Key("sched-cron")
					})
					ui.Column().Style(style.Basis(0), style.MinWidth(0), style.Grow(1)).Children(func() {
						fieldInputSig(tzSig, m.SchedFieldTimezone()).Key("sched-tz")
					})
				})

				if a == a.windowOwner() {
					owner := a.rolesOwner()
					var availRoles []store.Bot
					if owner != nil {
						availRoles = owner.roles.list
					}
					var boundRole *store.Bot
					if s.fBotID != "" {
						for i := range availRoles {
							if availRoles[i].ID == s.fBotID {
								boundRole = &availRoles[i]
								break
							}
						}
					}
					if len(availRoles) > 0 {
						ui.Column().Style(style.Gap(6)).Children(func() {
							mutedText(m.SchedRoleLabel())
							roleEscaped := a.roleSelectButton(roleSelectOpts{
								key:       "sched-role-picker",
								curBotID:  s.fBotID,
								allowNone: true,
								noneLabel: m.SchedRoleNone(),
								fullWidth: true,
								bordered:  true,
								showPerm:  true,
								onSelect: func(roleID string) {
									s.fBotID = roleID
									if rl := a.findGlobalRole(roleID); rl != nil && rl.Agent != "" {
										s.fAgent = rl.Agent
									}
									a.markDirty()
								},
							})
							if roleEscaped {
								s.editing = true
								ui.Current().Post(func() { openSig.Set(true) })
							}
							if boundRole != nil {
								mutedText(m.SchedRoleInheritedHint())
							}
						})
					}
				} else {
					s.fBotID = ""
				}

				isShell := s.fBotID == "" && s.fAgent == store.ScheduleAgentShell
				if s.fBotID == "" {
					baseChoices := a.agentChoices()
					if len(baseChoices) == 0 {
						baseChoices = agent.Known
					}
					choices := make([]string, 0, len(baseChoices)+1)
					choices = append(choices, baseChoices...)
					choices = append(choices, store.ScheduleAgentShell)
					agIdx := max(0, slices.Index(choices, s.fAgent))
					agLabels := make([]string, len(choices))
					agLeads := make([]func(), len(choices))
					for i, name := range choices {
						name := name
						agLabels[i] = scheduleAgentLabel(m, name)
						if name == store.ScheduleAgentShell {
							agLeads[i] = func() { agentIcon("", smallIcon()) }
						} else {
							agLeads[i] = func() { agentIcon(name, smallIcon()) }
						}
					}
					segmentedIcons(&agIdx, m.TasksAssignTo(), 8, agLeads, agLabels...).OnChange(func() {
						s.fAgent = choices[agIdx]
						if s.fAgent != store.ScheduleAgentShell && s.fPerm == 0 && !agent.SupportsHardReadOnly(s.fAgent) {
							s.fPerm = 1
						}
						a.markDirty()
					})
					isShell = s.fAgent == store.ScheduleAgentShell
				}
				segmented(&s.fWSMode, m.TasksWorkDir(), m.SchedWSNewPerRun(), m.SchedWSExisting()).OnChange(func() {
					if s.fWSMode != 1 {
						s.fReuseSession = false
					}
					a.markDirty()
				})
				if !isShell && s.fWSMode == 1 {
					ui.Column().Style(style.Gap(4)).Children(func() {
						ui.Checkbox(ptrSignal(&s.fReuseSession, a.markDirty), m.SchedSessionReuse()).Key("sched-session-reuse")
						mutedText(m.SchedSessionReuseHint())
					})
				}
				if !isShell && s.fBotID == "" {
					if agent.SupportsHardReadOnly(s.fAgent) {
						segmented(&s.fPerm, m.SchedPermLabel(), m.SchedPermReadOnly(), m.SchedPermAsk(), m.SchedPermSkip()).OnChange(a.markDirty)
					} else {
						// 不支持硬只读的引擎（如 Grok）不展示只读项，避免提交必败组合
						if s.fPerm == 0 {
							s.fPerm = 1
						}
						pIdx := s.fPerm - 1
						segmented(&pIdx, m.SchedPermLabel(), m.SchedPermAsk(), m.SchedPermSkip()).OnChange(func() {
							s.fPerm = pIdx + 1
							a.markDirty()
						})
					}
				}

				fieldInputSig(precheckSig, m.SchedFieldPrecheck()).Key("sched-precheck")
				promptHint := m.SchedFieldPrompt()
				if isShell {
					promptHint = m.SchedFieldScript()
				}
				fieldAreaSig(promptSig, promptHint, 112).Key("sched-prompt")

				if !isShell {
					ui.Row().Style(style.Gap(16), style.Wrap(true)).Children(func() {
						ui.Checkbox(ptrSignal(&s.fUseMemory, a.markDirty), m.SchedUseMemory()).Key("sched-mem")
						ui.Checkbox(ptrSignal(&s.fNotifyMobile, a.markDirty), m.SchedNotifyMobile()).Key("sched-mob")
					})
				}

				if len(s.larkTargets) > 0 {
					if s.fLarkTarget < 0 || s.fLarkTarget > len(s.larkTargets) {
						s.fLarkTarget = 0
					}
					keys := make([]string, 0, len(s.larkTargets)+1)
					labels := make(map[string]string, len(s.larkTargets)+1)
					keys = append(keys, "")
					labels[""] = m.SchedLarkNone()
					for i, lt := range s.larkTargets {
						k := fmt.Sprintf("%d:%s:%s", i, lt.BotID, lt.ChatID)
						keys = append(keys, k)
						labels[k] = lt.Label
					}
					selSig := ui.NewSignal(keys[s.fLarkTarget])
					ui.Column().Style(style.Gap(6)).Children(func() {
						mutedText(m.SchedLarkTarget())
						ui.SelectNamed(selSig, keys, func(v string) string {
							if lbl, ok := labels[v]; ok {
								return lbl
							}
							return m.SchedLarkNone()
						}).Key("sched-lark-target").Label(m.SchedLarkTarget()).Style(style.Height(sz(32))).OnChange(func() {
							if idx := slices.Index(keys, selSig.Peek()); idx >= 0 {
								s.fLarkTarget = idx
								a.markDirty()
							}
						})
					})
				}
			})
			if s.editID == "" {
				mutedText(m.SchedSavePausedHint(), style.NoShrink(true))
			}
			ui.Watch(a.sigs.track, func(_, _ uint64) {
				if !s.editing {
					return
				}
				changed := false
				syncStr := func(sig *ui.Signal[string], val string) {
					if sig.Peek() != val {
						sig.Set(val)
						changed = true
					}
				}
				syncStr(nameSig, s.fName)
				syncStr(exprSig, s.fExpr)
				syncStr(tzSig, s.fTimezone)
				syncStr(precheckSig, s.fPrecheck)
				syncStr(promptSig, s.fPrompt)
				if changed {
					bumpForm()
				}
				if s.focusName && nameIn != (ui.Element{}) {
					s.focusName = false
					nameIn.Focus()
				}
			})
			ready := func() bool {
				return !s.submitting && a.request().canWrite() && (s.editID != "" || a.workspaceByLabel(s.fWorkspace) != nil) && strings.TrimSpace(s.fName) != "" && strings.TrimSpace(s.fExpr) != "" && strings.TrimSpace(s.fPrompt) != ""
			}
			submitBtn := func(btn ui.Element, runTest bool) {
				pressable(btn.Disabled(func() bool {
					formRev.Get()
					return !ready()
				})).OnClick(func() {
					if ready() {
						a.submitScheduleDialog(runTest)
						a.markDirty()
					}
				})
			}
			dialogFooter(m.CommonCancel(), func() {
				s.editing = false
				openSig.Set(false)
				a.markDirty()
			}, func() {
				if s.editID == "" {
					submitBtn(textButton(m.SchedSavePaused()), false)
					submitBtn(accentButton(m.SchedSaveAndTest()), true)
				} else {
					submitBtn(accentButton(m.CommonSave()), false)
				}
			})
		})
	})
}
