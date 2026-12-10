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
	listState   ui.ListState
	lastRunKey  map[string]string
	unsupported bool
	larkTargets []scheduleLarkTarget

	// 新建/编辑定时任务对话框
	editing       bool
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
	perm := store.SchedulePermReadOnly
	useMem := s.fUseMemory
	notifyMob := s.fNotifyMobile
	if s.fAgent == store.ScheduleAgentShell {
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

func (a *app) scheduleSidebarItem(c *ui.Context) ui.Element {
	schedUnread := a.scheduleUnreadCount()
	var badge func()
	if schedUnread > 0 {
		badge = func() {
			statusGlyph(c, agent.StatusWaiting, smallIcon())
		}
	}
	item := a.navTile(c, taskBoardID, iconSchedule, L(c).SchedTitle(), badge)
	if a.revealSel && a.selected == taskBoardID {
		item.ScrollIntoView()
		a.revealSel = false
	}
	return item
}

func (a *app) scheduleSidebar(c *ui.Context) {
	t, m := c.Theme(), L(c)
	a.moduleHeader(c, a.moduleLabel(c, taskBoardID, m.SchedTitle()), func() {
		if a.schedulesSupported() && a.request().canWrite() {
			if iconButton(c, iconPlus, m.SchedNewEllipsis()).Clicked() {
				a.openScheduleDialog(nil)
			}
		}
	})
	if !a.schedulesSupported() {
		ui.Text(c, m.SchedUnsupported()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(4, 20)
		return
	}
	ui.Column(c).Grow(1).MinHeight(0).Focusable().FocusRing(false).Label(m.SchedList()).Children(func() {
		a.scheduleSidebarList(c)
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

func (a *app) scheduleSidebarList(c *ui.Context) {
	t, m := c.Theme(), L(c)
	c.After(30 * time.Second)
	if len(a.sched.list) == 0 {
		ui.Text(c, m.SchedEmptyTitle()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(4, 20)
		return
	}
	if a.sched.scroll != "" {
		for i, sc := range a.sched.list {
			if sc.ID == a.sched.scroll {
				a.sched.listState.ScrollIntoView(i)
				break
			}
		}
		a.sched.scroll = ""
	}
	a.sched.listState.Key = func(i int) any { return a.sched.list[i].ID }
	fadeEdges(ui.List(c, &a.sched.listState, len(a.sched.list), func(i int) {
		a.scheduleRow(c, a.sched.list[i])
	}).Grow(1).Padding(0, 0, 8, 0).Gap(4), &a.sched.listState, colors(t).side)
}

func (a *app) scheduleRow(c *ui.Context, sc scheduleInfo) {
	t, m := c.Theme(), L(c)
	row := ui.Row(c.Key(sc.ID)).Margin(0, 8).Padding(8, 12).Gap(8).Radius(rControl).AlignItems(ui.Start)
	selectedBg(c, row, a.sched.sel == sc.ID && !a.sched.home)
	row.Children(func() {
		ui.Box(c).Padding(2, 0, 0, 0).Children(func() {
			scheduleAgentTile(c, sc.Agent, smallIcon())
		})
		ui.Column(c).Grow(1).Shrink(1).Basis(0).MinWidth(0).Gap(2).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, sc.Name).FontSize(fsBody).FontWeight(fwMedium).MaxLines(1).Shrink(1).MinWidth(0)
				ui.Spacer(c)
				if sc.UnreadCount > 0 {
					ui.Text(c, fmt.Sprint(sc.UnreadCount)).FontSize(fsSmall).FontWeight(fwBold).FontFeatures("tnum").TextColor(colors(t).honey).Shrink(0)
				}
			})
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, sc.Expr).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).MaxLines(1).Shrink(1)
				statusLbl, statusCol := m.SchedStatusPaused(), t.TextMuted
				if sc.Enabled {
					statusLbl, statusCol = m.SchedStatusEnabled(), colors(t).sage
				}
				ui.Spacer(c)
				ui.Text(c, statusLbl).FontSize(fsSmall).TextColor(statusCol).Shrink(0)
			})
			if sc.Enabled && sc.NextRunAt != nil {
				ui.Text(c, m.SchedNextRun(sc.NextRunAt.Local())).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).MaxLines(1)
			} else if sc.WorkspaceName != "" {
				ui.Text(c, sc.WorkspaceName).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1)
			}
		})
	})
	if row.Clicked() {
		a.selectSchedule(sc.ID)
	}
}

func (a *app) scheduleBoard(c *ui.Context) {
	m := L(c)
	if !a.schedulesSupported() {
		a.setWantedSchedule("")
		a.band(c, func() {
			titleText(c, m.SchedTitle(), fsTitle).MaxLines(1).Shrink(1).MinWidth(0)
			ui.Spacer(c)
			a.closeBoardButton(c)
		})
		a.scheduleUnsupportedBoard(c)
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

	a.band(c, func() {
		label := m.SchedTitle()
		if sel != nil && !a.sched.home {
			label = sel.Name
		}
		titleText(c, label, fsTitle).MaxLines(1).Shrink(1).MinWidth(0)
		ui.Spacer(c)
		if sel != nil && !a.sched.home && a.request().canWrite() {
			if sel.UnreadCount > 0 {
				if iconButton(c, iconCheck, m.SchedMarkAllRead()).Clicked() {
					a.markScheduleRead(sel.ID, "")
				}
			}
			if iconButton(c, iconBolt, m.SchedRunNow()).Clicked() {
				a.runScheduleNow(*sel)
			}
			toggleIcon, toggleLbl := iconPlay, m.SchedEnable()
			if sel.Enabled {
				toggleIcon, toggleLbl = iconPause, m.SchedPause()
			}
			if iconButton(c, toggleIcon, toggleLbl).Clicked() {
				a.toggleScheduleEnabled(*sel)
			}
			if iconButton(c, iconPencil, m.SchedEdit()).Clicked() {
				a.openScheduleDialog(sel)
			}
			if iconButton(c, iconTrash, m.SchedDelete()).Clicked() {
				a.askDeleteSchedule(m, *sel)
			}
		}
		a.closeBoardButton(c)
	})

	if len(a.sched.list) == 0 {
		a.scheduleEmptyBoard(c)
		return
	}
	ui.Column(c).Grow(1).MinHeight(0).Padding(pageGap).Children(func() {
		if sel != nil && !a.sched.home {
			ui.Scroll(c).Grow(1).Children(func() { a.scheduleDetailView(c, *sel) })
			return
		}
		a.scheduleOverviewCard(c)
	})
	if a.sched.editing || a.confirming {
		return
	}
	switch {
	case c.Shortcut(0, ui.KeyDown):
		a.stepSchedule(1)
	case c.Shortcut(0, ui.KeyUp):
		a.stepSchedule(-1)
	}
}

func (a *app) scheduleUnsupportedBoard(c *ui.Context) {
	t, m := c.Theme(), L(c)
	ui.Column(c).Grow(1).Center().Padding(pageGap).Children(func() {
		emptyCard(c).MaxWidth(440).Padding(24).Gap(12).Children(func() {
			tile(c, iconSchedule, 48, colors(t).tint, t.Accent)
			ui.Column(c).Gap(6).Children(func() {
				titleText(c, m.SchedTitle(), fsPage)
				ui.Text(c, m.SchedUnsupported()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5)
			})
		})
	})
}

func (a *app) scheduleEmptyBoard(c *ui.Context) {
	t, m := c.Theme(), L(c)
	ui.Column(c).Grow(1).Center().Padding(pageGap).Children(func() {
		emptyCard(c).MaxWidth(440).Padding(24).Gap(12).Children(func() {
			tile(c, iconSchedule, 48, colors(t).tint, t.Accent)
			ui.Column(c).Gap(6).Children(func() {
				titleText(c, m.SchedEmptyTitle(), fsPage)
				ui.Text(c, m.SchedEmptyBody()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5)
			})
			if a.request().canWrite() {
				if pressable(accentButton(c, m.SchedNewEllipsis())).Clicked() {
					a.openScheduleDialog(nil)
				}
			}
		})
	})
}

func (a *app) scheduleOverviewCard(c *ui.Context) {
	t, m := c.Theme(), L(c)
	ui.Column(c).Grow(1).Center().Children(func() {
		emptyCard(c).MaxWidth(440).Padding(24).Gap(12).Children(func() {
			tile(c, iconSchedule, 48, colors(t).tint, t.Accent)
			ui.Column(c).Gap(6).Children(func() {
				titleText(c, m.SchedTitle(), fsPage)
				ui.Text(c, m.SchedHomeNote()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5)
			})
		})
	})
}

func (a *app) scheduleDetailView(c *ui.Context, sc scheduleInfo) {
	t, m := c.Theme(), L(c)
	var detail *scheduleDetail
	if a.sched.detail != nil && a.sched.detail.ID == sc.ID {
		detail = a.sched.detail
	}

	ui.Column(c).Gap(pageGap).Padding(0, 0, 16, 0).Children(func() {
		// 配置摘要卡片
		a.block(c, m.SchedSectionConfig(), func() {
			ui.Column(c).Gap(8).Children(func() {
				ui.Row(c).Gap(12).Wrap().AlignItems(ui.Center).Children(func() {
					scheduleAgentTile(c, sc.Agent, smallIcon())
					ui.Text(c, scheduleAgentLabel(m, sc.Agent)).FontSize(fsBody).FontWeight(fwMedium)
					if sc.RoleName != "" {
						ui.Box(c).Padding(2, 6).Radius(rSmall).Background(colors(t).wash).Shrink(0).Children(func() {
							ui.Text(c, sc.RoleName).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
						})
					}
					ui.Text(c, sc.Expr).FontSize(fsCode).Font(monoFont).TextColor(t.TextMuted)
					if sc.Timezone != "" {
						ui.Text(c, sc.Timezone).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted)
					}
					statusLbl, statusCol := m.SchedStatusPaused(), t.TextMuted
					if sc.Enabled {
						statusLbl, statusCol = m.SchedStatusEnabled(), colors(t).sage
					}
					ui.Text(c, statusLbl).FontSize(fsSmall).FontWeight(fwMedium).TextColor(statusCol)
					if sc.Enabled && sc.NextRunAt != nil {
						ui.Text(c, m.SchedNextRun(sc.NextRunAt.Local())).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
					}
				})
				ui.Row(c).Gap(12).Wrap().AlignItems(ui.Center).Children(func() {
					wsLabel := sc.WorkspaceName
					if wsLabel == "" {
						wsLabel = sc.ProjectName
					}
					if wsLabel != "" {
						ui.Text(c, wsLabel).FontSize(fsSmall).TextColor(t.TextMuted)
					}
					modeLbl := m.SchedWSNewPerRun()
					if sc.WorkspaceMode == store.ScheduleWSExisting {
						modeLbl = m.SchedWSExisting()
					}
					ui.Text(c, modeLbl).FontSize(fsSmall).TextColor(t.TextMuted)
					if sc.WorkspaceMode == store.ScheduleWSNewPerRun {
						ui.Text(c, m.SchedMetaWorktreeKeep(sc.KeepWorktrees)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
					}
					if sc.Agent != store.ScheduleAgentShell {
						ui.Text(c, schedulePermLabel(m, sc.Permission)).FontSize(fsSmall).TextColor(t.TextMuted)
					}
					ui.Text(c, m.SchedMetaTimeout(max(1, sc.TimeoutSec/60), sc.GraceMinutes)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
				})
				if sc.PrecheckCmd != "" {
					ui.Box(c).Background(colors(t).code).Radius(rRow).Padding(8, 12).Children(func() {
						ui.Text(c, sc.PrecheckCmd).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).Selectable()
					})
				}
				if sc.Agent == store.ScheduleAgentShell {
					ui.Box(c).Background(colors(t).code).Radius(rRow).Padding(8, 12).Children(func() {
						ui.Text(c, sc.Prompt).FontSize(fsSmall).Font(monoFont).LineHeight(1.5).Selectable()
					})
				} else {
					ui.Text(c, sc.Prompt).FontSize(fsBody).LineHeight(1.55).Selectable()
				}
			})
		})

		// memory.md 卡片
		if sc.UseMemory && sc.Agent != store.ScheduleAgentShell {
			a.block(c, m.SchedSectionMemory(), func() {
				if detail != nil && strings.TrimSpace(detail.Memory) != "" {
					ui.Text(c, detail.Memory).FontSize(fsSmall).LineHeight(1.55).TextColor(t.TextMuted).Selectable()
				} else {
					ui.Text(c, m.SchedMemoryEmpty()).FontSize(fsSmall).TextColor(t.TextMuted)
				}
			})
		}

		// 运行收件箱卡片
		a.block(c, m.SchedSectionRuns(), func() {
			if detail == nil || len(detail.Runs) == 0 {
				ui.Text(c, m.SchedRunsEmpty()).FontSize(fsBody).TextColor(t.TextMuted)
				return
			}
			ui.Column(c).Gap(8).Children(func() {
				for _, run := range detail.Runs {
					a.scheduleRunCard(c, sc, run)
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

func (a *app) scheduleRunCard(c *ui.Context, sc scheduleInfo, run store.ScheduleRun) {
	t, m := c.Theme(), L(c)
	lbl, col := scheduleRunStatus(m, t, run.Status)
	wsID, termID := a.scheduleRunTarget(sc, run)
	ui.Column(c.Key(run.ID)).Background(colors(t).code).Radius(rControl).Padding(12).Gap(6).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			if run.Unread {
				dot := sz(6)
				ui.Box(c).Size(dot, dot).Radius(full(dot)).Background(colors(t).honey).Shrink(0)
			}
			ui.Text(c, lbl).FontSize(fsSmall).FontWeight(fwBold).TextColor(col)
			ui.Text(c, m.SchedRunAt(run.ScheduledAt.Local())).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
			ui.Text(c, run.TriggerKind).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted)
			if run.StartedAt != nil && run.EndedAt != nil && !run.EndedAt.Before(*run.StartedAt) {
				dur := run.EndedAt.Sub(*run.StartedAt).Truncate(time.Second)
				ui.Text(c, dur.String()).FontSize(fsSmall).Font(monoFont).FontFeatures("tnum").TextColor(t.TextMuted)
			}
			ui.Spacer(c)
			if termID != "" {
				if pressable(textButton(c, m.DiscOpenTerminal())).Clicked() {
					if run.Unread && a.request().canWrite() {
						a.setScheduleRunUnread(sc.ID, run.ID, false)
					}
					a.openTerminal(wsID, termID)
				}
			} else if wsID != "" {
				if pressable(textButton(c, m.SchedOpenWorkspace())).Clicked() {
					if run.Unread && a.request().canWrite() {
						a.setScheduleRunUnread(sc.ID, run.ID, false)
					}
					a.selected, a.revealSel = wsID, true
				}
			}
			if a.request().canWrite() {
				if run.Unread {
					if pressable(textButton(c, m.SchedMarkRead())).Clicked() {
						a.setScheduleRunUnread(sc.ID, run.ID, false)
					}
				} else if scheduleRunCanMarkUnread(run) {
					if pressable(textButton(c, m.SchedMarkUnread())).Clicked() {
						a.setScheduleRunUnread(sc.ID, run.ID, true)
					}
				}
			}
		})
		if run.Summary != "" {
			ui.Text(c, run.Summary).FontSize(fsBody).LineHeight(1.5).Selectable()
		}
		if rep := strings.TrimSpace(run.Report); rep != "" && rep != strings.TrimSpace(run.Summary) {
			ui.Text(c, trimScheduleOutput(rep, 4000)).FontSize(fsSmall).Font(monoFont).LineHeight(1.45).TextColor(t.TextMuted).Selectable()
		}
		if run.PrecheckOut != "" {
			ui.Text(c, run.PrecheckOut).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).Selectable()
		}
	})
}

func scheduleAgentLabel(m locales.Messages, ag string) string {
	if ag == store.ScheduleAgentShell {
		return m.SchedAgentShell()
	}
	return agentTitle(ag)
}

func scheduleAgentTile(c *ui.Context, ag string, size float32) ui.Element {
	if ag == store.ScheduleAgentShell {
		return agentIcon(c, ag, size).Tooltip(scheduleAgentLabel(L(c), ag))
	}
	return agentTile(c, ag, size)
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

func scheduleRunStatus(m locales.Messages, t *ui.Theme, status string) (string, ui.Color) {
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

func (a *app) scheduleDialog(c *ui.Context) {
	t, m := c.Theme(), L(c)
	s := &a.sched
	ui.Modal(c, &s.editing, func() {
		ui.Column(c).Width(520).Gap(12).Children(func() {
			heading := m.SchedNewTitle()
			if s.editID != "" {
				heading = m.SchedEditTitle()
			}
			titleText(c, heading, fsTitle)

			chooseWorkspaceTitle(c, &s.fWorkspace, a.workspaceChoices(m, a.workspaces))
			fieldInput(c, &s.fName, m.SchedFieldName()).AutoFocus()

			ui.Row(c).Gap(6).Wrap().Children(func() {
				for _, p := range []struct {
					label string
					expr  string
				}{
					{m.SchedPresetHourly(), "0 * * * *"},
					{m.SchedPresetDaily(), "0 9 * * *"},
					{m.SchedPresetWeekdays(), "0 9 * * 1-5"},
					{m.SchedPresetWeekly(), "0 9 * * 1"},
				} {
					if pressable(textButton(c, p.label)).Clicked() {
						s.fExpr = p.expr
					}
				}
			})
			ui.Row(c).Gap(8).Children(func() {
				fieldInput(c, &s.fExpr, m.SchedFieldCron()).Basis(0).MinWidth(0).Grow(1)
				fieldInput(c, &s.fTimezone, m.SchedFieldTimezone()).Basis(0).MinWidth(0).Grow(1)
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
					ui.Column(c).Gap(6).Children(func() {
						ui.Text(c, m.SchedRoleLabel()).FontSize(fsSmall).TextColor(t.TextMuted)
						roleEscaped := a.roleSelectButton(c, roleSelectOpts{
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
							},
						})
						if roleEscaped {
							s.editing = true
						}
						if boundRole != nil {
							ui.Text(c, m.SchedRoleInheritedHint()).FontSize(fsSmall).TextColor(t.TextMuted)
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
						agLeads[i] = func() { agentIcon(c, "", smallIcon()) }
					} else {
						agLeads[i] = func() { agentIcon(c, name, smallIcon()) }
					}
				}
				if segmentedIcons(c, &agIdx, m.TasksAssignTo(), 8, agLeads, agLabels...) {
					s.fAgent = choices[agIdx]
					if s.fAgent != store.ScheduleAgentShell && s.fPerm == 0 && !agent.SupportsHardReadOnly(s.fAgent) {
						s.fPerm = 1
					}
				}
				isShell = s.fAgent == store.ScheduleAgentShell
			}
			segmented(c, &s.fWSMode, m.TasksWorkDir(), m.SchedWSNewPerRun(), m.SchedWSExisting())
			if !isShell && s.fBotID == "" {
				if agent.SupportsHardReadOnly(s.fAgent) {
					segmented(c, &s.fPerm, m.SchedPermLabel(), m.SchedPermReadOnly(), m.SchedPermAsk(), m.SchedPermSkip())
				} else {
					// 不支持硬只读的引擎（如 Grok）不展示只读项，避免提交必败组合
					if s.fPerm == 0 {
						s.fPerm = 1
					}
					pIdx := s.fPerm - 1
					if segmented(c, &pIdx, m.SchedPermLabel(), m.SchedPermAsk(), m.SchedPermSkip()) {
						s.fPerm = pIdx + 1
					}
				}
			}

			fieldInput(c, &s.fPrecheck, m.SchedFieldPrecheck())
			promptHint := m.SchedFieldPrompt()
			if isShell {
				promptHint = m.SchedFieldScript()
			}
			fieldArea(c, &s.fPrompt, promptHint, 112)

			if !isShell {
				ui.Row(c).Gap(16).Wrap().Children(func() {
					ui.Checkbox(c.Key("sched-mem"), &s.fUseMemory, m.SchedUseMemory())
					ui.Checkbox(c.Key("sched-mob"), &s.fNotifyMobile, m.SchedNotifyMobile())
				})
			}

			if len(s.larkTargets) > 0 {
				opts := make([]string, 0, len(s.larkTargets)+1)
				opts = append(opts, m.SchedLarkNone())
				for _, lt := range s.larkTargets {
					opts = append(opts, lt.Label)
				}
				if s.fLarkTarget >= len(opts) {
					s.fLarkTarget = 0
				}
				segmented(c, &s.fLarkTarget, m.SchedLarkTarget(), opts...)
			}

			if s.editID == "" {
				ui.Text(c, m.SchedSavePausedHint()).FontSize(fsSmall).TextColor(t.TextMuted)
			}

			ready := !s.submitting && a.request().canWrite() && (s.editID != "" || a.workspaceByLabel(s.fWorkspace) != nil) && strings.TrimSpace(s.fName) != "" && strings.TrimSpace(s.fExpr) != "" && strings.TrimSpace(s.fPrompt) != ""
			ui.Row(c).Gap(8).Justify(ui.End).Padding(6, 0, 0, 0).Children(func() {
				if pressable(textButton(c, m.CommonCancel())).Clicked() {
					s.editing = false
				}
				if s.editID == "" {
					btnPaused := textButton(c, m.SchedSavePaused()).Disabled(!ready)
					if pressable(btnPaused).Clicked() && ready {
						a.submitScheduleDialog(false)
					}
					btnTest := accentButton(c, m.SchedSaveAndTest()).Disabled(!ready)
					if pressable(btnTest).Clicked() && ready {
						a.submitScheduleDialog(true)
					}
				} else {
					btnSave := accentButton(c, m.CommonSave()).Disabled(!ready)
					if pressable(btnSave).Clicked() && ready {
						a.submitScheduleDialog(false)
					}
				}
			})
		})
	})
}
