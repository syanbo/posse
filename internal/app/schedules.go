package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/kubai087/kubai-icons/packages/mygo/kubai"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/rpc"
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
	list             []scheduleInfo
	sel              string
	scroll           string
	home             bool
	detail           *scheduleDetail
	listScroll       *ui.ScrollState
	bodyW            float32 // 缓存最近一次非零主区宽度，避免窄屏脏刷新首帧短暂回落双栏引发重建抖动
	lastRunKey       map[string]string
	cancelingRuns    map[string]bool
	pendingOrder     []string // 拖拽排序提交中的乐观顺序，防止下一次轮询回跳
	orderSeq         uint64
	orderLocalTarget string // 返回过 CodeUnknown 的 daemon 目标标识，实例变化后自动失效
	unsupported      bool
	larkTargets      []scheduleLarkTarget

	// 新建/编辑定时任务对话框
	editing        bool
	focusName      bool
	submitting     bool
	dialogGen      uint64
	editID         string
	origWorkspace  string
	origBotID      string
	origRoleName   string
	origLarkBot    string
	origLarkChat   string
	larkDirty      bool
	fWorkspace     string
	fName          string
	fExpr          string
	fTimezone      string
	fBotID         string
	fAgent         string
	fWSMode        int // 0 new-per-run, 1 existing
	fReuseSession  bool
	fPerm          int // 0 readonly, 1 ask, 2 skip
	fPrecheck      string
	fPrompt        string
	fUseMemory     bool
	fNotifyDesktop bool
	fNotifyMobile  bool
	fLarkBot       string
	fLarkChat      string

	// 分享/导出定时任务对话框
	exporting        bool
	exportLoading    bool
	exportBusy       bool
	exportGen        uint64
	exportTarget     scheduleInfo
	exportErr        string
	exportIncludeMem bool
	exportPreview    *scheduleExportPreviewResult
	exportSkills     map[string]bool
	exportScripts    map[string]bool

	// 导入分享的定时任务对话框
	importing        bool
	importBusy       bool
	importGen        uint64
	importRaw        string
	importErr        string
	importWorkspace  string
	importName       string
	importRoleMode   int  // 0 reuse, 1 create, 2 none
	importSkillMode  int  // 0 bundle, 1 reuse, 2 none
	importScripts    bool // 默认 true：安装随包脚本到任务专属目录
	importInspectKey string
}

// isScheduleSuppressedTerminal 判断该终端当前是否仍处于定时任务归属的未读/运行期：
// 仅在关联定时任务仍在执行或收件箱仍有未读时由定时通道接管桌面通知与 Dock 角标，
// 一旦用户接手已结案且已读的终端继续人工对话，恢复常规桌面通知与角标。
func (a *app) isScheduleSuppressedTerminal(t terminalInfo) bool {
	task := a.taskByWorker(t.ID)
	if task == nil || task.ScheduleID == "" {
		return false
	}
	if task.Status == "running" {
		return true
	}
	if sc := a.scheduleByID(task.ScheduleID); sc != nil {
		if sc.UnreadCount > 0 {
			return true
		}
		if sc.LastRun != nil && store.ScheduleRunActive(sc.LastRun.Status) {
			return true
		}
	}
	return false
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
	same := a.sched.sel == id && !a.sched.home
	if same && a.wantedSchedule() == id && a.sched.detail != nil {
		return
	}
	a.sched.home = false
	if !same {
		a.sched.sel = id
		a.sched.detail = nil
	}
	a.setWantedSchedule(id)
	a.pollForce.Store(true)
	if !a.refreshQueued.Swap(true) {
		go a.refresh()
	}
}

func (a *app) useServerScheduleOrder() bool {
	if a.sched.orderLocalTarget != "" && a.sched.orderLocalTarget == a.projectOrderTargetKey() {
		return false
	}
	return true
}

func hasServerScheduleOrder(list []scheduleInfo) bool {
	for _, sc := range list {
		if sc.SortOrder > 0 {
			return true
		}
	}
	return false
}

func scheduleIDs(list []scheduleInfo) []string {
	ids := make([]string, len(list))
	for i, sc := range list {
		ids[i] = sc.ID
	}
	return ids
}

func sortSchedules(list []scheduleInfo, order []string) {
	if len(list) <= 1 || len(order) == 0 {
		return
	}
	rank := make(map[string]int, len(order))
	for i, id := range order {
		if _, exists := rank[id]; !exists {
			rank[id] = i
		}
	}
	slices.SortStableFunc(list, func(a, b scheduleInfo) int {
		ra, oa := rank[a.ID]
		rb, ob := rank[b.ID]
		switch {
		case oa && ob:
			return ra - rb
		case oa:
			return -1
		case ob:
			return 1
		default:
			return 0
		}
	})
}

func (a *app) applyScheduleOrder(list []scheduleInfo) {
	if a.useServerScheduleOrder() {
		switch {
		case len(a.sched.pendingOrder) > 0:
			sortSchedules(list, a.sched.pendingOrder)
		case hasServerScheduleOrder(list):
			// 服务端已有自定义排序，直接以服务端返回的顺序为准，实现多端同步
		case len(a.state.ScheduleOrder) > 0:
			sortSchedules(list, a.state.ScheduleOrder)
		}
		return
	}
	sortSchedules(list, a.state.ScheduleOrder)
}

func (a *app) reorderSchedules(rows []int, to int) {
	if !a.request().canWrite() || len(rows) == 0 || len(a.sched.list) <= 1 {
		return
	}
	next := ui.MoveItems(a.sched.list, rows, to)
	order := scheduleIDs(next)
	if slices.Equal(order, scheduleIDs(a.sched.list)) {
		return
	}
	a.sched.list = next
	a.submitScheduleOrder(order)
	a.markDirty()
}

func (a *app) submitScheduleOrder(order []string) {
	r := a.request()
	if !r.canWrite() {
		return
	}
	ids := slices.Clone(order)
	if !a.useServerScheduleOrder() || r.client == nil {
		a.state.ScheduleOrder = ids
		a.saveState()
		return
	}
	targetKey := a.projectOrderTargetKey()
	a.sched.orderSeq++
	seq := a.sched.orderSeq
	a.sched.pendingOrder = ids
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		err := r.invoke(ctx, "schedule.reorder", map[string]any{"schedules": ids}, nil)
		cancel()
		a.update(func() {
			if a.sched.orderSeq != seq {
				return
			}
			a.sched.pendingOrder = nil
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					a.sched.orderLocalTarget = targetKey
					a.state.ScheduleOrder = ids
					a.saveState()
					return
				}
				if r.current() {
					a.err = errtext.Text(err)
				}
				a.pollForce.Store(true)
				return
			}
			if r.current() {
				a.state.ScheduleOrder = ids
				a.saveState()
			}
		})
		r.refresh()
	}()
}

func (a *app) applySchedules(list []scheduleInfo, detail *scheduleDetail) {
	a.applyScheduleOrder(list)
	a.sched.list = list
	if detail != nil && detail.ID == a.sched.sel {
		a.sched.detail = detail
	} else if a.sched.detail != nil && a.sched.detail.ID == a.sched.sel {
		// 本次轮询未携带新 detail 时，同步列表里的最新配置/未读数，避免头部与侧栏不同步
		if cur := a.scheduleByID(a.sched.sel); cur != nil {
			a.sched.detail.scheduleInfo = *cur
		}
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
		case store.ScheduleRunFailed, store.ScheduleRunTimedOut, store.ScheduleRunLost:
			title = m.SchedNoticeFailed()
		default:
			continue
		}
		if a.state.NotifyOff || a.screenSaverActive() || (a.win != nil && a.win.IsFocused() && a.selected == taskBoardID && !a.sched.home && a.sched.sel == sc.ID) {
			continue
		}
		n := mygo.NewNotification(mygo.NotificationOptions{ID: "posse-sched:" + sc.ID + ":" + sc.LastRun.ID, Title: title, Body: sc.Name, Group: "tasks"})
		go func() {
			if err := n.Show(); err != nil {
				log.Printf("schedule notification: %v", err)
			}
		}()
	}
	a.updateBadge()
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
	s.larkDirty = false
	if edit != nil {
		s.editID = edit.ID
		s.origWorkspace = edit.WorkspaceName
		s.origBotID = edit.BotID
		s.origRoleName = edit.RoleName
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
		s.fNotifyDesktop = edit.NotifyDesktop
		s.fNotifyMobile = edit.NotifyMobile
		s.fLarkBot = edit.NotifyLarkBot
		s.fLarkChat = edit.NotifyLarkChat
	} else {
		s.editID = ""
		s.origWorkspace = ""
		s.origBotID = ""
		s.origRoleName = ""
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
		s.fNotifyDesktop = true
		s.fNotifyMobile = true
		s.fLarkBot = ""
		s.fLarkChat = ""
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
				// 仅刷新可选列表，绝不覆写用户已选或原配置的 fLarkBot/fLarkChat
				a.sched.larkTargets = targets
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
		"notifyDesktop": s.fNotifyDesktop,
		"notifyMobile":  notifyMob,
	}
	// 编辑态未变更绑定角色时不重传 botId，避免远端编辑或原角色状态变化时静默解绑/报错。
	if editID == "" {
		if s.fBotID != "" {
			params["botId"] = s.fBotID
		} else {
			params["agent"] = s.fAgent
			params["permission"] = perm
		}
	} else if s.fBotID != s.origBotID {
		params["botId"] = s.fBotID
		if s.fBotID == "" {
			params["agent"] = s.fAgent
			params["permission"] = perm
		}
	} else if s.fBotID == "" {
		params["agent"] = s.fAgent
		params["permission"] = perm
	}
	// 编辑 project 级计划时，未显式选择新工作区则不覆写原 projectId/workspaceId
	if w != nil && (editID == "" || s.fWorkspace != s.origWorkspace) {
		params["workspace"] = w.ID
	}
	// 仅在新建或用户显式改动过飞书下拉框时提交，防止远端或加载失败时静默覆盖原有配置。
	if editID == "" || s.larkDirty {
		if editID == "" || s.fLarkBot != s.origLarkBot || s.fLarkChat != s.origLarkChat {
			params["notifyLarkBot"] = s.fLarkBot
			params["notifyLarkChat"] = s.fLarkChat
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
	// 乐观更新本地启停状态，图标与状态文案立即反馈，随后经 refresh 与后端对齐
	for i := range a.sched.list {
		if a.sched.list[i].ID == sc.ID {
			a.sched.list[i].Enabled = next
			if !next {
				a.sched.list[i].NextRunAt = nil
			}
			break
		}
	}
	if a.sched.detail != nil && a.sched.detail.ID == sc.ID {
		a.sched.detail.Enabled = next
		if !next {
			a.sched.detail.NextRunAt = nil
		}
	}
	a.markDirty()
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

func (a *app) cancelScheduleRunUI(runID string) {
	if !a.request().canWrite() || runID == "" || a.sched.cancelingRuns[runID] {
		return
	}
	if a.sched.cancelingRuns == nil {
		a.sched.cancelingRuns = map[string]bool{}
	}
	a.sched.cancelingRuns[runID] = true
	a.markDirty()
	r := a.request()
	go func() {
		r.call("schedule.cancel", map[string]any{"runId": runID}, nil, 15*time.Second)
		r.update(func() {
			delete(a.sched.cancelingRuns, runID)
		})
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
		a.updateBadge()
		a.markDirty()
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
	a.updateBadge()
	a.markDirty()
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
			iconButton(iconImport, m.SchedImportEllipsis()).OnClick(func() {
				a.openScheduleImportDialog()
				a.markDirty()
			})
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
	canReorder := a.request().canWrite() && len(a.sched.list) > 1
	list := ui.List(a.sched.list, func(sc scheduleInfo) string { return sc.ID }, func(sc scheduleInfo, lr ui.ListRow) {
		a.scheduleRow(sc, lr, canReorder)
	}).Style(style.Grow(1), style.Padding(0, 0, 8, 0), style.Gap(4))
	if canReorder {
		list.Reorder(func(rows []int, to int) {
			a.reorderSchedules(rows, to)
		})
	}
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

func (a *app) scheduleRow(sc scheduleInfo, lr ui.ListRow, canReorder bool) {
	t, p := curPalette()
	m := L()
	row := ui.Row().Key(sc.ID).Style(style.Margin(0, 8), style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Align(style.Start))
	selectedBg(row, a.sched.sel == sc.ID && !a.sched.home)
	if canReorder {
		dragging := ui.NewSignal(false)
		getDragHold(a).bindDragOnly(lr.Element(), dragging.Set)
		dragDimOpacity(row, dragging)
	}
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
				if sc.LastRun != nil && store.ScheduleRunActive(sc.LastRun.Status) {
					statusLbl, statusCol = scheduleRunStatus(m, t, *sc.LastRun)
				} else if sc.Enabled {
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
		a.closeBoardButton()
	})

	if len(a.sched.list) == 0 {
		a.scheduleEmptyBoard()
		return
	}
	body := ui.Column().Key("sched-board-body").Style(style.Grow(1), style.MinHeight(0))
	body.Children(func() {
		if sel != nil && !a.sched.home {
			bodySize := body.Size()
			// 方案 D 响应式宽屏双栏：缓存非零宽度并按缩放后断点 sz(780) 切换，避免窄屏脏刷新闪建双栏拍掉菜单
			ui.DynamicOn(func() bool {
				measured := bodySize.Get().Width
				if measured > 0 {
					a.sched.bodyW = measured
				}
				w := cmp.Or(measured, a.sched.bodyW)
				return w == 0 || w >= sz(780)
			}, func(wide bool) {
				if wide {
					a.scheduleDetailSplit(*sel)
					return
				}
				ui.ScrollView().TrackScroll(a.scrollSlot("sched-detail", sel.ID)).Style(style.Grow(1)).Children(func() {
					a.scheduleDetailStacked(*sel)
				})
			})
			return
		}
		a.scheduleOverviewCard()
	})
	ui.Shortcut(0, ui.KeyDown, func() {
		if a.sched.editing || a.sched.importing || a.sched.exporting || a.confirming {
			return
		}
		a.stepSchedule(1)
		a.markDirty()
	})
	ui.Shortcut(0, ui.KeyUp, func() {
		if a.sched.editing || a.sched.importing || a.sched.exporting || a.confirming {
			return
		}
		a.stepSchedule(-1)
		a.markDirty()
	})
}

func scheduleEmptyCard(title, body string, padded bool, action func()) {
	col := ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center))
	if padded {
		col.Style(style.Padding(pageGap))
	}
	col.Children(func() {
		emptyCard().Children(func() {
			kubaiEmptyIcon(kubai.CalendarDaysCheck(), 48, style.Palette.Accent)
			ui.Column().Style(style.Gap(6)).Children(func() {
				titleText(title, fsPage)
				if body != "" {
					bodyText(body, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
				}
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
			ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
				pressable(accentButton(m.SchedNewEllipsis())).OnClick(func() { a.openScheduleDialog(nil); a.markDirty() })
				pressable(textButton(m.SchedImportEllipsis())).OnClick(func() { a.openScheduleImportDialog(); a.markDirty() })
			})
		}
	}
	scheduleEmptyCard(m.SchedEmptyTitle(), "", true, action)
}

func (a *app) scheduleOverviewCard() {
	m := L()
	scheduleEmptyCard(m.SchedTitle(), m.SchedHomeNote(), true, nil)
}

// scheduleDetailSplit 为宽屏方案 D 左右双栏：左栏独立滚动承载操作、配置与记忆，右栏独立滚动专注运行收件箱与历史。
func (a *app) scheduleDetailSplit(sc scheduleInfo) {
	ui.Row().Style(style.Grow(1), style.MinHeight(0), style.Align(style.Stretch)).Children(func() {
		ui.ScrollView().TrackScroll(a.scrollSlot("sched-left", sc.ID)).Style(style.Width(sz(368)), style.NoShrink(true)).Children(func() {
			ui.Column().Style(style.Gap(pageGap), style.Padding(pageGap, 0, pageGap+16, pageGap)).Children(func() {
				a.scheduleActionCard(sc)
				a.scheduleConfigCard(sc)
				a.scheduleMemoryCard(sc)
			})
		})
		ui.ScrollView().TrackScroll(a.scrollSlot("sched-runs", sc.ID)).Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			ui.Column().Style(style.Gap(pageGap), style.Padding(pageGap, pageGap, pageGap+16, pageGap)).Children(func() {
				a.scheduleRunsBlock(sc)
			})
		})
	})
}

// scheduleDetailStacked 在窄屏自动折回单列纵向布局，复用同一组卡片组件。
func (a *app) scheduleDetailStacked(sc scheduleInfo) {
	ui.Column().Style(style.Gap(pageGap), style.Padding(pageGap, pageGap, pageGap+16, pageGap)).Children(func() {
		a.scheduleActionCard(sc)
		a.scheduleConfigCard(sc)
		a.scheduleMemoryCard(sc)
		a.scheduleRunsBlock(sc)
	})
}

func (a *app) scheduleActionCard(sc scheduleInfo) {
	t, p := curPalette()
	m := L()
	canWrite := a.request().canWrite()
	card().Style(style.Padding(cardPad), style.Gap(10)).Children(func() {
		// 状态、下次执行时间与启停按钮（右侧固定启停按钮，避免左侧折行把按钮挤到第二行最左）
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				statusLbl, statusCol := m.SchedStatusPaused(), style.Palette.TextMuted
				if sc.LastRun != nil && store.ScheduleRunActive(sc.LastRun.Status) {
					statusLbl, statusCol = scheduleRunStatus(m, t, *sc.LastRun)
				} else if sc.Enabled {
					statusLbl, statusCol = m.SchedStatusEnabled(), p.sage
				}
				smallText(statusLbl, statusCol, style.FontWeight(style.Weight(fwBold)))
				if sc.Enabled && sc.NextRunAt != nil {
					mutedText(m.SchedNextRun(sc.NextRunAt.Local()), style.FontFeatures("tnum"))
				}
			})
			if canWrite {
				toggleLbl := m.SchedEnable()
				if sc.Enabled {
					toggleLbl = m.SchedPause()
				}
				pressable(textButton(toggleLbl)).Style(style.NoShrink(true)).OnClick(func() {
					a.toggleScheduleEnabled(sc)
				})
			}
		})

		// 主操作行：立即试跑 / 编辑 / 分享放左侧可折行区，「更多」固定右侧远离关闭页 ✕ 防误删
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if canWrite {
					pressable(accentButton(m.SchedRunNow())).OnClick(func() {
						a.runScheduleNow(sc)
					})
					pressable(textButton(m.SchedEdit())).OnClick(func() {
						scCopy := sc
						a.openScheduleDialog(&scCopy)
						a.markDirty()
					})
				}
				pressable(textButton(m.SchedShare())).OnClick(func() {
					a.openScheduleExportDialog(sc)
					a.markDirty()
				})
			})
			if canWrite {
				moreBtn := iconButton(iconMore, m.SchedMoreActions()).Style(style.NoShrink(true))
				menuButton(moreBtn, func(menu *popMenu) {
					if menu.Item(m.SchedDelete()).Icon(iconTrash).Danger().Chosen() {
						a.askDeleteSchedule(m, sc)
						a.markDirty()
					}
				})
			}
		})
	})
}

func (a *app) scheduleConfigCard(sc scheduleInfo) {
	_, p := curPalette()
	m := L()
	codeBox := func(text string, extra ...style.Attr) {
		ui.Box().Style(style.Background(p.code), style.Radius(rRow), style.Padding(8, 12)).Children(func() {
			ui.Text(text).Style(style.FontSize(fsSmall), style.Font(monoFont)).Style(extra...).Selectable()
		})
	}
	a.block(m.SchedSectionConfig(), func() {
		ui.Column().Style(style.Gap(8)).Children(func() {
			ui.Row().Style(style.Gap(10), style.Wrap(true), style.Align(style.Center)).Children(func() {
				scheduleAgentTile(sc.Agent, smallIcon())
				bodyText(scheduleAgentLabel(m, sc.Agent), style.FontWeight(style.Weight(fwMedium)))
				if sc.RoleName != "" {
					ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.wash), style.Shrink(1), style.MinWidth(0)).Children(func() {
						mutedText(sc.RoleName, style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
					})
				}
				ui.Text(sc.Expr).Style(style.FontSize(fsCode), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
				if sc.Timezone != "" {
					mutedText(sc.Timezone, style.Font(monoFont))
				}
			})
			ui.Row().Style(style.Gap(10), style.Wrap(true), style.Align(style.Center)).Children(func() {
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
					if sc.BaseBranch != "" {
						mutedText(sc.BaseBranch, style.Font(monoFont))
					}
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
}

func (a *app) scheduleMemoryCard(sc scheduleInfo) {
	if !sc.UseMemory || sc.Agent == store.ScheduleAgentShell {
		return
	}
	m := L()
	var detail *scheduleDetail
	if a.sched.detail != nil && a.sched.detail.ID == sc.ID {
		detail = a.sched.detail
	}
	a.block(m.SchedSectionMemory(), func() {
		if detail == nil {
			mutedText(m.CommonLoading())
		} else if strings.TrimSpace(detail.Memory) != "" {
			mutedText(detail.Memory, style.LineHeight(1.55)).Selectable()
		} else {
			mutedText(m.SchedMemoryEmpty())
		}
	})
}

func (a *app) scheduleRunsBlock(sc scheduleInfo) {
	_, p := curPalette()
	m := L()
	var detail *scheduleDetail
	if a.sched.detail != nil && a.sched.detail.ID == sc.ID {
		detail = a.sched.detail
	}
	card().Style(style.Padding(cardPad), style.Gap(10)).Children(func() {
		// 收件箱标题行：左侧标题 + 未读计数，右侧就地放置「全部标为已读」
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			cardTitle(m.SchedSectionRuns())
			if sc.UnreadCount > 0 {
				smallText(fmt.Sprint(sc.UnreadCount), p.honey, style.FontWeight(style.Weight(fwBold)), style.FontFeatures("tnum"))
			}
			ui.Spacer()
			if sc.UnreadCount > 0 && a.request().canWrite() {
				pressable(textButton(m.SchedMarkAllRead())).OnClick(func() {
					a.markScheduleRead(sc.ID, "")
				})
			}
		})
		if detail == nil {
			bodyText(m.CommonLoading(), style.TextColor(style.Palette.TextMuted))
			return
		}
		if len(detail.Runs) == 0 {
			bodyText(m.SchedRunsEmpty(), style.TextColor(style.Palette.TextMuted))
			return
		}
		ui.Column().Style(style.Gap(8)).Children(func() {
			for _, run := range detail.Runs {
				a.scheduleRunCard(sc, run)
			}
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
	lbl, col := scheduleRunStatus(m, t, run)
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
				if store.ScheduleRunActive(run.Status) {
					rid := run.ID
					canceling := a.sched.cancelingRuns[rid]
					pressable(textButton(m.SchedCancelRun()).Disabled(canceling)).OnClick(func() { a.cancelScheduleRunUI(rid) })
				}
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

func scheduleRunStatus(m locales.Messages, t *ui.Theme, run store.ScheduleRun) (string, style.Color) {
	p := colors(t)
	switch run.Status {
	case store.ScheduleRunQueued:
		return m.SchedRunQueued(), p.sky
	case store.ScheduleRunPrechecking:
		return m.SchedRunPrechecking(), p.sky
	case store.ScheduleRunSkippedPrecheck:
		return m.SchedRunSkippedPrecheck(), t.TextMuted
	case store.ScheduleRunRunning:
		return m.SchedRunRunning(), t.Accent
	case store.ScheduleRunNeedsReview:
		if run.Unread {
			return m.SchedRunNeedsReview(), p.honey
		}
		return m.SchedRunDone(), p.sage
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
		return run.Status, t.TextMuted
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
			editing       bool
			dialogGen     uint64
			editID        string
			submitting    bool
			canWrite      bool
			workspace     string
			botID         string
			agent         string
			wsMode        int
			reuseSession  bool
			perm          int
			larkBot       string
			larkChat      string
			useMemory     bool
			notifyDesktop bool
			notifyMobile  bool
			optionsHash   uint64
			theme         *ui.Theme
			locale        string
			reduceMotion  bool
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
				editing:       true,
				dialogGen:     s.dialogGen,
				editID:        s.editID,
				submitting:    s.submitting,
				canWrite:      a.request().canWrite(),
				workspace:     s.fWorkspace,
				botID:         s.fBotID,
				agent:         s.fAgent,
				wsMode:        s.fWSMode,
				reuseSession:  s.fReuseSession,
				perm:          s.fPerm,
				larkBot:       s.fLarkBot,
				larkChat:      s.fLarkChat,
				useMemory:     s.fUseMemory,
				notifyDesktop: s.fNotifyDesktop,
				notifyMobile:  s.fNotifyMobile,
				optionsHash:   h,
				theme:         curTheme(),
				locale:        c.Locale(),
				reduceMotion:  reduceMotion(c),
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
					if len(availRoles) > 0 && (s.fBotID == "" || boundRole != nil) {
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
					} else if s.fBotID != "" {
						// 角色列表尚在加载或原角色不在本机列表时保留只读展示并提供显式解绑，避免隐藏全部执行器配置。
						roleLabel := s.origRoleName
						if roleLabel == "" {
							roleLabel = s.fBotID
						}
						ui.Column().Style(style.Gap(6)).Children(func() {
							mutedText(m.SchedRoleLabel())
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								bodyText(roleLabel, style.FontWeight(style.Weight(fwMedium)), style.Shrink(1), style.MinWidth(0), style.MaxLines(1))
								ui.Spacer()
								pressable(textButton(m.SchedRoleNone())).OnClick(func() {
									s.fBotID = ""
									a.markDirty()
								})
							})
							mutedText(m.SchedRoleInheritedHint())
						})
					}
				} else if s.fBotID != "" {
					// 远端视图绝不静默清空 s.fBotID；以只读形式保留显示并允许显式解除绑定。
					roleLabel := s.origRoleName
					if roleLabel == "" {
						roleLabel = s.fBotID
					}
					ui.Column().Style(style.Gap(6)).Children(func() {
						mutedText(m.SchedRoleLabel())
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							bodyText(roleLabel, style.FontWeight(style.Weight(fwMedium)), style.Shrink(1), style.MinWidth(0), style.MaxLines(1))
							ui.Spacer()
							pressable(textButton(m.SchedRoleNone())).OnClick(func() {
								s.fBotID = ""
								a.markDirty()
							})
						})
						mutedText(m.SchedRoleInheritedHint())
					})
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

				ui.Row().Style(style.Gap(16), style.Wrap(true)).Children(func() {
					ui.Checkbox(ptrSignal(&s.fNotifyDesktop, a.markDirty), m.SchedNotifyDesktop()).Key("sched-desk")
					if !isShell {
						ui.Checkbox(ptrSignal(&s.fUseMemory, a.markDirty), m.SchedUseMemory()).Key("sched-mem")
						ui.Checkbox(ptrSignal(&s.fNotifyMobile, a.markDirty), m.SchedNotifyMobile()).Key("sched-mob")
					}
				})

				if len(s.larkTargets) > 0 || (s.fLarkBot != "" && s.fLarkChat != "") {
					larkKey := func(botID, chatID string) string {
						if botID == "" || chatID == "" {
							return ""
						}
						return botID + "|" + chatID
					}
					curKey := larkKey(s.fLarkBot, s.fLarkChat)
					keys := make([]string, 0, len(s.larkTargets)+2)
					labels := make(map[string]string, len(s.larkTargets)+2)
					byKey := make(map[string]scheduleLarkTarget, len(s.larkTargets)+1)
					keys = append(keys, "")
					labels[""] = m.SchedLarkNone()
					for _, lt := range s.larkTargets {
						k := larkKey(lt.BotID, lt.ChatID)
						if k == "" {
							continue
						}
						if _, dup := byKey[k]; dup {
							continue
						}
						keys = append(keys, k)
						labels[k] = lt.Label
						byKey[k] = lt
					}
					if curKey != "" {
						if _, ok := byKey[curKey]; !ok {
							keys = append(keys, curKey)
							labels[curKey] = s.fLarkBot + " / " + s.fLarkChat
							byKey[curKey] = scheduleLarkTarget{BotID: s.fLarkBot, ChatID: s.fLarkChat, Label: labels[curKey]}
						}
					}
					selSig := ui.NewSignal(curKey)
					ui.Column().Style(style.Gap(6)).Children(func() {
						mutedText(m.SchedLarkTarget())
						ui.SelectNamed(selSig, keys, func(v string) string {
							if lbl, ok := labels[v]; ok {
								return lbl
							}
							return m.SchedLarkNone()
						}).Key("sched-lark-target").Label(m.SchedLarkTarget()).Style(style.Height(sz(32))).OnChange(func() {
							chosen := selSig.Peek()
							if lt, ok := byKey[chosen]; ok {
								s.fLarkBot, s.fLarkChat = lt.BotID, lt.ChatID
							} else {
								s.fLarkBot, s.fLarkChat = "", ""
							}
							s.larkDirty = true
							a.markDirty()
						})
					})
				}
			})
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
