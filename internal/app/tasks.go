package app

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/store"
	"posse/locales"
)

// --- 状态

// applyTasks 在主线程更新任务列表，并为用户自己派发的任务发通知；agent 派发的由它自己跟进。
func (a *app) applyTasks(ts []taskInfo) {
	a.tasks = ts
	a.indexTasks()
	for id := range a.lastTask {
		if a.task(id) == nil {
			delete(a.lastTask, id)
		}
	}
	for _, t := range ts {
		key := fmt.Sprintf("%s:%d", t.Status, t.Questions)
		prev, seen := a.lastTask[t.ID]
		a.lastTask[t.ID] = key
		// 讨论 worker 由讨论发通知，定时任务由定时收件箱统一通知，避免静默泄露或双弹通知
		if !seen || prev == key || t.Coordinator != "" || t.DiscussionID != "" || t.ScheduleID != "" {
			continue
		}
		var title string
		m := appL()
		switch {
		case t.Questions > 0 && !strings.HasSuffix(prev, fmt.Sprintf(":%d", t.Questions)) && t.Status == "running":
			title = m.TasksNoticeQuestion(agentTitle(t.Agent))
		case t.Status == "done" && !strings.HasPrefix(prev, "done"):
			title = m.TasksNoticeDone()
		case t.Status == "failed" && !strings.HasPrefix(prev, "failed"):
			title = m.TasksNoticeFailed()
		case t.Status == "exited" && !strings.HasPrefix(prev, "exited"):
			title = m.TasksNoticeExited()
		default:
			continue
		}
		if a.state.NotifyOff || a.screenSaverActive() || a.win.IsFocused() && a.selected == taskBoardID && a.taskSel == t.ID {
			continue
		}
		n := mygo.NewNotification(mygo.NotificationOptions{ID: "posse-task:" + t.ID, Title: title, Body: t.Title, Group: "tasks"})
		go func() {
			if err := n.Show(); err != nil {
				log.Printf("notification: %v", err)
			}
		}()
	}
	if a.taskSel != "" && a.task(a.taskSel) == nil {
		a.taskSel, a.detail = "", nil
	}
}

func (a *app) task(id string) *taskInfo {
	for i := range a.tasks {
		if a.tasks[i].ID == id {
			return &a.tasks[i]
		}
	}
	return nil
}

// taskByWorker 找这个终端上的任务：有进行中的就用它，否则用最后一个。
func (a *app) taskByWorker(terminalID string) *taskInfo {
	var found *taskInfo
	for i := range a.tasks {
		if a.tasks[i].Worker != terminalID {
			continue
		}
		found = &a.tasks[i]
		if a.tasks[i].Status == "running" {
			return found
		}
	}
	return found
}

// indexTasks 排好总览的顺序，记下每个 worker 终端的任务标题（同一终端有多个时取最后一个）。
func (a *app) indexTasks() {
	a.sorted = sortTasks(a.tasks)
	a.workerTitle = make(map[string]string, len(a.tasks))
	a.coordOf = map[string]string{}
	a.runningFor = map[string]int{}
	for _, t := range a.tasks {
		if t.Worker != "" {
			if t.Title != "" {
				a.workerTitle[t.Worker] = t.Title
			}
			if t.Coordinator != "" {
				a.coordOf[t.Worker] = t.Coordinator
			} else {
				delete(a.coordOf, t.Worker)
			}
		}
		if t.Coordinator != "" && t.Status == "running" {
			a.runningFor[t.Coordinator]++
		}
	}
	a.indexRemoteWorkers()
}

func (a *app) openTask(id string) {
	a.selected, a.taskTab, a.revealSel = taskBoardID, 0, true
	a.selectTask(id)
}

// showTaskHome 回到任务总览，不停留在上一个任务的详情里。
func (a *app) showTaskHome() {
	a.taskHome = true
	a.taskSel, a.detail = "", nil
	a.replyText, a.noteText = "", ""
	a.setWantedTask("")
}

func (a *app) selectTask(id string) {
	if a.taskSel == id && !a.taskHome {
		return
	}
	a.taskHome = false
	a.taskSel, a.replyText, a.noteText = id, "", ""
	a.detail = nil
	a.setWantedTask(id)
	// 详情刚清空，即使拉到的和上次一样也要交给界面
	a.pollForce.Store(true)
	// 按住方向键时每次都排一次完整轮询会堆起来：已有一次在等着就不再排，它开始时读到的就是最新选中的任务
	if !a.refreshQueued.Swap(true) {
		go a.refresh()
	}
}

// needsUser 判断任务是否在等用户：用户派发的任务里有没回复的问题。
func needsUser(t taskInfo) bool {
	return t.Coordinator == "" && t.Status == "running" && t.Questions > 0
}

// taskCounts 返回进行中的任务数和等用户回复的任务数。
func (a *app) taskCounts() (running, waiting int) {
	for _, t := range a.tasks {
		if t.Status == "running" {
			running++
		}
		if needsUser(t) {
			waiting++
		}
	}
	return
}

// taskGlyph 把任务映射到蜂巢格状态：进行中跟随 worker 里 agent 的状态，结束后是空心。
func taskGlyph(t taskInfo) string {
	switch {
	case needsUser(t):
		return agent.StatusWaiting
	case t.Status == "running":
		if t.Terminal != nil && t.Terminal.AgentState != nil && t.Terminal.AgentState.Status != "" {
			if t.Terminal.AgentState.Status == agent.StatusIdle && t.Terminal.AgentState.BackgroundWait {
				if t.Terminal.Unread {
					return statusUnread
				}
				return statusBackground
			}
			return t.Terminal.AgentState.Status
		}
		return agent.StatusWorking
	case t.Status == "done":
		return agent.StatusIdle
	}
	return "ended"
}

func taskStatusText(m locales.Messages, t taskInfo) string {
	switch t.Status {
	case "running":
		if needsUser(t) {
			return m.TasksStatusNeedsReply()
		}
		if t.Questions > 0 {
			return m.TasksStatusAwaitDispatcher()
		}
		if t.Terminal != nil && t.Terminal.AgentState != nil {
			if t.Terminal.AgentState.Status == agent.StatusWaiting {
				return m.TasksStatusNeedsApproval()
			}
			if t.Terminal.AgentState.Status == agent.StatusIdle && t.Terminal.AgentState.BackgroundWait && !t.Terminal.Unread {
				return m.TasksStatusBackground()
			}
		}
		return m.CommonInProgress()
	case "done":
		return m.CommonDone()
	case "failed":
		return m.CommonFailed()
	case "stopped":
		return m.TasksStatusStopped()
	case "exited":
		return m.TasksStatusExited()
	case "lost":
		return m.TasksStatusLost()
	}
	return t.Status
}

// elapsed 是 t 到现在过了多久，写成"20 分钟"；不到一分钟是"刚刚"。
func elapsed(m locales.Messages, t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return m.AppJustNow()
	case d < time.Hour:
		return m.AppMinutes(int(d.Minutes()))
	case d < 48*time.Hour:
		return m.AppHours(int(d.Hours()))
	}
	return m.AppDays(int(d.Hours() / 24))
}

// --- 动作

func (a *app) openDispatch() {
	if !a.request().canWrite() {
		return
	}
	a.dispatching = true
	a.dTitle, a.dSpec, a.dMode, a.dRoleID = "", "", 0, ""
	a.dBranch = "task-" + randomSuffix()
	a.dLaunch = cloneAgentLaunch(a.state.AgentLaunch)
	a.dLaunchAgent = ""
	if owner := a.rolesOwner(); owner != nil && len(owner.roles.list) == 0 && !owner.roles.loading {
		owner.loadRoles()
	}
	choices := a.agentChoices()
	if !slices.ContainsFunc(choices, func(ag string) bool { return a.dAgents[ag] }) && len(choices) > 0 {
		a.dAgents = map[string]bool{choices[0]: true}
	}
	if w := a.workspace(a.selected); w != nil {
		a.dWorkspace = w.Label
	} else if t := a.task(a.taskSel); t != nil {
		a.dWorkspace = t.Workspace
	} else if len(a.workspaces) > 0 && a.workspaceByLabel(a.dWorkspace) == nil {
		a.dWorkspace = a.workspaces[0].Label
	}
}

func randomSuffix() string { return fmt.Sprintf("%04x", time.Now().UnixNano()&0xffff) }

func (a *app) workspaceByLabel(label string) *workspace {
	for i := range a.workspaces {
		if a.workspaces[i].Label == label {
			return &a.workspaces[i]
		}
	}
	return nil
}

func (a *app) projectOf(w *workspace) *project {
	for i := range a.projects {
		if a.projects[i].ID == w.ProjectID {
			return &a.projects[i]
		}
	}
	return nil
}

// dispatch 把同一个任务派给选中的每个 agent（或绑定全局角色）；各自建 worktree 时分支名加上 agent 后缀。
func (r appRequest) dispatch(workspaceID, title, spec, branch, roleID string, agents []string, models map[string]agent.Model) {
	a := r.app
	if roleID != "" {
		params := map[string]any{"workspace": workspaceID, "roleId": roleID, "title": title, "spec": spec}
		if branch != "" {
			params["worktree"] = branch
		}
		var t taskInfo
		if r.call("task.start", params, &t, 2*time.Minute) == nil && t.ID != "" {
			r.refresh()
			r.update(func() { a.openTask(t.ID) })
			return
		}
		r.refresh()
		return
	}
	group := ""
	if len(agents) > 1 {
		group = "g_" + randomSuffix()
	}
	first := ""
	for _, ag := range agents {
		params := map[string]any{"workspace": workspaceID, "agent": ag, "title": title, "spec": spec, "group": group}
		if m, ok := models[ag]; ok {
			if m.Name != "" {
				params["model"] = m.Name
			}
			if m.Effort != "" {
				params["effort"] = m.Effort
			}
			if m.Fast != nil {
				params["fast"] = *m.Fast
			}
		}
		if branch != "" {
			name := branch
			if len(agents) > 1 {
				name += "-" + ag
			}
			params["worktree"] = name
		}
		var t taskInfo
		if r.call("task.start", params, &t, 2*time.Minute) != nil {
			break
		}
		if first == "" {
			first = t.ID
		}
	}
	r.refresh()
	if first != "" {
		r.update(func() { a.openTask(first) })
	}
}

func (r appRequest) reply(questionID, text string) {
	a := r.app
	if r.call("task.reply", map[string]any{"message": questionID, "body": text}, nil, 10*time.Second) == nil {
		r.update(func() { a.replyText = "" })
	}
	r.refresh()
}

func (r appRequest) sendNote(taskID, text string) {
	a := r.app
	if r.call("task.send", map[string]any{"task": taskID, "body": text}, nil, 10*time.Second) == nil {
		r.update(func() { a.noteText = "" })
	}
	r.refresh()
}

func (a *app) askCloseTask(m locales.Messages, t taskInfo) {
	r := a.request()
	body := m.TasksCloseBody()
	if t.Status == "running" {
		body = m.TasksCloseRunningBody()
	}
	a.confirm(m.TasksCloseConfirm(agentTitle(t.Agent)), body, m.CommonClose(), func() {
		r.call("task.close", map[string]any{"task": t.ID}, nil, 15*time.Second)
		r.refresh()
	})
}

// viewDiff 在 worktree 里开一个终端显示相对分叉点的改动，看完留在 shell 里。
func (a *app) viewDiff(t taskInfo) {
	r := a.request()
	diff := func(base string) string {
		mb := "$(git merge-base " + agent.Quote(base) + " HEAD)"
		return "git --no-pager diff --stat " + mb + " && git status --short && git diff " + mb
	}
	script := diff(t.BaseRef)
	if len(t.Repos) > 0 {
		// 多仓库：各仓库依次看，每段前面写仓库名
		var parts []string
		for _, r := range t.Repos {
			parts = append(parts, "(echo "+agent.Quote("== "+r.Path)+" && cd "+agent.Quote(r.Path)+" && "+diff(r.Base)+")")
		}
		script = strings.Join(parts, "; ")
	}
	go func() {
		var term terminalInfo
		// 跑完换回用户的 shell；fish、csh 这类读不懂 POSIX 写法的由 ShellArgv 交给 /bin/sh
		if r.call("terminal.create", map[string]any{"workspace": t.WorkspaceID, "command": agent.ShellArgv(script)}, &term, 10*time.Second) != nil {
			return
		}
		r.refresh()
		r.update(func() { a.openTerminal(t.WorkspaceID, term.ID) })
	}()
}

// --- 侧栏入口

func (a *app) taskSidebarItem(c *ui.Context) ui.Element {
	t := c.Theme()
	running, waiting := a.taskCounts()
	schedUnread := a.scheduleUnreadCount()
	var badge func()
	if running > 0 || waiting > 0 || schedUnread > 0 {
		badge = func() {
			if waiting > 0 || schedUnread > 0 {
				statusGlyph(c, agent.StatusWaiting, smallIcon())
				return
			}
			// 进行中只写个数，不跟转动的图标：这是入口，不是哪个会话的状态
			ui.Text(c, fmt.Sprint(running)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Tooltip(L(c).TasksRunningTip(running))
		}
	}
	item := a.navTile(c, taskBoardID, iconTasks, L(c).TasksTitle(), badge)
	if a.revealSel && a.selected == taskBoardID {
		item.ScrollIntoView()
		a.revealSel = false
	}
	return item
}

// --- 总览

func (a *app) taskBoard(c *ui.Context) {
	if !a.schedulesSupported() {
		a.taskTab = 0
	}
	if a.taskTab == 1 {
		a.setWantedTask("")
		a.scheduleBoard(c)
		return
	}
	a.setWantedSchedule("")
	if a.taskHome {
		a.setWantedTask("")
	} else {
		a.setWantedTask(a.taskSel)
	}
	ended := 0
	for _, x := range a.tasks {
		if x.Status != "running" {
			ended++
		}
	}
	m := L(c)
	a.band(c, func() {
		label := m.TasksTitle()
		if sel := a.task(a.taskSel); sel != nil && !a.taskHome {
			label = sel.Title
		}
		titleText(c, label, fsTitle).MaxLines(1).Shrink(1).MinWidth(0)
		ui.Spacer(c)
		if ended > 0 {
			if pressable(textButton(c, m.TasksClearEnded())).Clicked() {
				r := a.request()
				go func() {
					r.call("task.clear", nil, nil, 10*time.Second)
					r.refresh()
				}()
			}
		}
		a.closeBoardButton(c)
	})
	if len(a.tasks) == 0 {
		a.emptyBoard(c)
		return
	}
	// 从别的页面进来、还没指定要看总览时，打开列表里的第一个。点侧栏「任务」是要总览，不帮它再选上一个。
	if !a.taskHome && a.task(a.taskSel) == nil {
		a.selectTask(a.sorted[0].ID)
	}
	ui.Column(c).Grow(1).MinHeight(0).Padding(pageGap).Children(func() {
		if sel := a.task(a.taskSel); sel != nil && !a.taskHome {
			ui.Scroll(c).Grow(1).Children(func() { a.taskDetailView(c, *sel) })
			return
		}
		a.taskEmptyCard(c)
	})
	// 上下方向键换选中的任务，和历史页一样；焦点在回复框里时归输入框，开着对话框时不动
	if a.dispatching || a.confirming {
		return
	}
	switch {
	case c.Shortcut(0, ui.KeyDown):
		a.stepTask(1)
	case c.Shortcut(0, ui.KeyUp):
		a.stepTask(-1)
	}
}

// taskSidebar 是任务页的模块侧栏：标题行带新建按钮，顶部分段切换「派发任务 | 定时任务」。
func (a *app) taskSidebar(c *ui.Context) {
	t, m := c.Theme(), L(c)
	if !a.schedulesSupported() {
		a.taskTab = 0
	}
	a.moduleHeader(c, a.moduleLabel(c, taskBoardID, m.TasksTitle()), func() {
		if a.request().canWrite() {
			if a.taskTab == 1 {
				if iconButton(c, iconPlus, m.SchedNewEllipsis()).Clicked() {
					a.openScheduleDialog(nil)
				}
			} else {
				if iconButton(c, iconPlus, m.TasksDispatchEllipsis()).Clicked() {
					a.openDispatch()
				}
			}
		}
	})
	if a.schedulesSupported() {
		ui.Box(c).Padding(4, 12, 8, 12).Children(func() {
			// 左边定时任务、右边派发任务；taskTab 零值仍对应派发任务以兼容不支持 schedules.v1 的旧节点
			seg := 1
			if a.taskTab == 1 {
				seg = 0
			}
			if segmentedBadges(c, &seg, m.TasksTitle(), []int{a.scheduleUnreadCount(), 0}, m.TasksTabSchedules(), m.TasksTabDispatched()) {
				if seg == 0 {
					a.taskTab = 1
				} else {
					a.taskTab = 0
				}
			}
		})
	}
	if a.taskTab == 1 {
		ui.Column(c).Grow(1).MinHeight(0).Focusable().FocusRing(false).Label(m.SchedList()).Children(func() {
			a.scheduleSidebarList(c)
		})
		return
	}
	// 可以聚焦：点过列表后方向键归它，不被别处拿走（和历史页一样）
	ui.Column(c).Grow(1).MinHeight(0).Focusable().FocusRing(false).Label(m.TasksList()).Children(func() {
		if len(a.tasks) == 0 {
			ui.Text(c, m.TasksEmptyTitle()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(4, 20)
			return
		}
		a.taskList(c)
	})
}

// stepTask 选中列表里的下一个（step 为 1）或上一个任务；还没选中时下键选第一个、上键选最后一个。到头了不动。
func (a *app) stepTask(step int) {
	// 换任务会清掉回复和追加的草稿：写了一半时不让方向键顺手丢掉，要换就点别的任务
	if len(a.sorted) == 0 || strings.TrimSpace(a.replyText) != "" || strings.TrimSpace(a.noteText) != "" {
		return
	}
	i := -1
	if !a.taskHome {
		i = slices.IndexFunc(a.sorted, func(t taskInfo) bool { return t.ID == a.taskSel })
	}
	j := i + step
	if i < 0 {
		j = 0
		if step < 0 {
			j = len(a.sorted) - 1
		}
	}
	if j >= 0 && j < len(a.sorted) {
		a.taskScroll = a.sorted[j].ID
		a.selectTask(a.sorted[j].ID)
	}
}

// taskEmptyCard 是没选任务时右边的说明卡片，和历史页没选会话时的一样。
func (a *app) taskEmptyCard(c *ui.Context) {
	t, m := c.Theme(), L(c)
	var counts [3]int
	for _, k := range a.tasks {
		counts[taskSection(k)]++
	}
	ui.Column(c).Grow(1).Center().Children(func() {
		emptyCard(c).MaxWidth(420).Padding(24).Gap(12).Children(func() {
			tile(c, iconTasks, 48, colors(t).tint, t.Accent)
			ui.Column(c).Gap(6).Children(func() {
				titleText(c, m.TasksTitle(), fsPage)
				ui.Text(c, m.TasksHomeNote()).
					FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5)
			})
			if len(a.tasks) > 0 {
				ui.Row(c).Gap(12).Children(func() {
					for i, label := range []func(int) string{m.TasksCountPending, m.TasksCountRunning, m.TasksCountEnded} {
						if counts[i] > 0 {
							ui.Text(c, label(counts[i])).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
						}
					}
				})
			}
		})
	})
}

// taskSection 是任务在总览里的分组：0 等用户回复，1 进行中，2 已结束。
func taskSection(t taskInfo) int {
	switch {
	case needsUser(t):
		return 0
	case t.Status == "running":
		return 1
	}
	return 2
}

// sortTasks 按分组排，同组里新的在前。
func sortTasks(tasks []taskInfo) []taskInfo {
	ts := slices.Clone(tasks)
	slices.SortStableFunc(ts, func(x, y taskInfo) int {
		if sx, sy := taskSection(x), taskSection(y); sx != sy {
			return sx - sy
		}
		return y.CreatedAt.Compare(x.CreatedAt)
	})
	return ts
}

// taskListRow 是虚拟列表里的一行：分组标题（task 为 -1）或一个任务。
type taskListRow struct {
	section int
	task    int
}

func (a *app) taskRows() []taskListRow {
	rows := make([]taskListRow, 0, len(a.sorted)+3)
	section := -1
	for i, task := range a.sorted {
		if s := taskSection(task); s != section {
			section = s
			rows = append(rows, taskListRow{section: s, task: -1})
		}
		rows = append(rows, taskListRow{task: i})
	}
	return rows
}

func (a *app) taskList(c *ui.Context) {
	t, m := c.Theme(), L(c)
	// 列表里有"几分钟"这样的相对时间，界面不再每秒重建，自己约下一帧
	c.After(30 * time.Second)
	rows := a.taskRows()
	if a.taskScroll != "" {
		for i, r := range rows {
			if r.task >= 0 && a.sorted[r.task].ID == a.taskScroll {
				a.taskListState.ScrollIntoView(i)
				break
			}
		}
		a.taskScroll = ""
	}
	a.taskListState.Key = func(i int) any {
		r := rows[i]
		if r.task >= 0 {
			return a.sorted[r.task].ID
		}
		return fmt.Sprint("section-", r.section)
	}
	// 只画看得见的行：任务有几百条时，切到这一页不用把每一行都排出来
	fadeEdges(ui.List(c, &a.taskListState, len(rows), func(i int) {
		r := rows[i]
		if r.task < 0 {
			label := []string{m.TasksSectionNeedsReply(), m.CommonInProgress(), m.TasksSectionEnded()}[r.section]
			ui.Text(c.Key(fmt.Sprint("section-", r.section)), label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).Padding(12, 20, 4, 20)
			return
		}
		a.taskRow(c, a.sorted[r.task])
	}).Grow(1).Padding(0, 0, 8, 0).Gap(4), &a.taskListState, colors(t).side)
}

func (a *app) taskRow(c *ui.Context, task taskInfo) {
	t, m := c.Theme(), L(c)
	row := ui.Row(c.Key(task.ID)).Margin(0, 8).Padding(8, 12).Gap(8).Radius(rControl).AlignItems(ui.Start)
	selectedBg(c, row, a.taskSel == task.ID)
	row.Children(func() {
		ui.Box(c).Padding(2, 0, 0, 0).Children(func() { taskGlyphIcon(c, task, fsBody) })
		// MinWidth(0)：标题长时让它省略，不把右边的时间挤出卡片
		ui.Column(c).Grow(1).Shrink(1).Basis(0).MinWidth(0).Gap(2).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, task.Title).FontSize(fsBody).FontWeight(fwMedium).MaxLines(1).Shrink(1).MinWidth(0)
				// 结束但不是完成的任务，状态写成文字跟在标题后面，不只靠颜色
				if task.Status != "running" && task.Status != "done" {
					color := t.TextMuted
					if task.Status == "failed" {
						color = t.Danger
					}
					ui.Text(c, taskStatusText(m, task)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(color).Shrink(0)
				}
				ui.Spacer(c)
				ui.Text(c, elapsed(L(c), task.CreatedAt)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Shrink(0)
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				// 图标代替 agent 名字，悬停提示是名字
				agentTile(c, task.Agent, smallIcon())
				if task.RoleName != "" {
					ui.Box(c).Padding(1, 5).Radius(rSmall).Background(colors(t).wash).Shrink(0).Children(func() {
						ui.Text(c, task.RoleName).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
					})
				}
				ui.Text(c, a.workspaceRecordLabel(m, task.WorkspaceID, task.Workspace)).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1).Shrink(1)
			})
			preview, color := taskStatusText(m, task), t.TextMuted
			switch {
			case needsUser(task):
				color = colors(t).honey
			case task.Summary != "":
				preview = task.Summary
			}
			ui.Text(c, preview).FontSize(fsSmall).TextColor(color).MaxLines(2).LineHeight(1.35)
		})
	})
	if row.Clicked() {
		a.selectTask(task.ID)
	}
}

// taskGlyphIcon 画任务的状态格；失败、停止、退出都是空心灰，靠旁边的文字区分。
func taskGlyphIcon(c *ui.Context, task taskInfo, size float32) {
	g := taskGlyph(task)
	if g == "ended" {
		t := c.Theme()
		color := t.TextMuted
		if task.Status == "failed" {
			color = t.Danger
		}
		ui.Icon(c, iconHexOutline).FontSize(size).TextColor(color).Shrink(0).Tooltip(taskStatusText(L(c), task))
		return
	}
	statusGlyph(c, g, size)
}

func (a *app) emptyBoard(c *ui.Context) {
	t, m := c.Theme(), L(c)
	ui.Column(c).Grow(1).Center().Children(func() {
		emptyCard(c).MaxWidth(460).Padding(24).Gap(16).Children(func() {
			tile(c, iconTasks, 48, colors(t).tint, t.Accent)
			ui.Column(c).Gap(6).Children(func() {
				titleText(c, m.TasksEmptyTitle(), fsPage)
				ui.Text(c, m.TasksEmptyBody()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5)
			})
			if a.request().canWrite() {
				ui.Row(c).Gap(8).Children(func() {
					if pressable(accentButton(c, m.TasksDispatchEllipsis())).Clicked() {
						a.openDispatch()
					}
				})
			}
			ui.Row(c).Gap(6).Children(func() {
				ui.Text(c, "posse task guide").FontSize(fsSmall).Font(monoFont).TextColor(t.Text).Padding(2, 6).Radius(rSmall).Background(t.Surface)
				ui.Text(c, m.TasksGuideNote()).FontSize(fsSmall).TextColor(t.TextMuted)
			})
		})
	})
}

func (a *app) taskDetailView(c *ui.Context, task taskInfo) {
	t, m := c.Theme(), L(c)
	var msgs []taskMessage
	if a.detail != nil && a.detail.ID == task.ID {
		msgs = a.detail.Messages
	}
	ui.Column(c).Gap(pageGap).MaxWidth(860).Children(func() {
		card(c).Padding(cardPad).Gap(12).Children(func() {
			ui.Row(c).Gap(12).AlignItems(ui.Start).Children(func() {
				agentTile(c, task.Agent, tileLarge())
				ui.Column(c).Gap(8).Grow(1).Shrink(1).Children(func() {
					titleText(c, task.Title, fsPage).LineHeight(1.3).Selectable()
					status := func() {
						ui.Row(c).Gap(4).Children(func() {
							taskGlyphIcon(c, task, fsSmall)
							color := t.TextMuted
							if needsUser(task) {
								color = colors(t).honey
							}
							ui.Text(c, taskStatusText(m, task)).FontSize(fsSmall).TextColor(color).MaxLines(1)
						})
					}
					metaRow(c, status, meta(c, agentTitle(task.Agent)), metaMono(c, workspaceIcon(task.WorkspaceKind), a.workspaceRecordLabel(m, task.WorkspaceID, task.Workspace), ""),
						meta(c, a.coordinatorLabel(m, task)), meta(c, L(c).AppDateTime(task.CreatedAt)))
				})
			})
			a.taskActions(c, task)
			if task.WorkspaceKind == "worktree" {
				a.diffLine(c, task)
			}
		})
		if task.Summary != "" {
			title := m.TasksReport()
			if task.Status == "running" {
				title = m.TasksLastReport() // 追加的活还在做
			}
			a.block(c, title, func() {
				ui.Text(c, task.Summary).FontSize(fsBody).LineHeight(1.55).Selectable()
				if task.Report != "" {
					ui.Text(c, task.Report).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).Selectable()
				}
			})
		}
		if open := a.thread(c, task, msgs); open != nil && task.Status == "running" {
			q := *open
			placeholder := m.TasksReplyPlaceholder()
			if task.Coordinator != "" {
				placeholder = m.TasksReplyForDispatcher()
			}
			if a.composer(c, &a.replyText, placeholder, m.TasksReplyButton(), true) {
				go a.request().reply(q.ID, strings.TrimSpace(a.replyText))
			}
		} else if task.Status == "running" && task.Terminal != nil && task.DiscussionID == "" {
			if a.composer(c, &a.noteText, m.TasksNotePlaceholder(), m.TasksSend(), false) {
				go a.request().sendNote(task.ID, strings.TrimSpace(a.noteText))
			}
		} else if followable(task) {
			if a.composer(c, &a.noteText, m.TasksFollowUpPlaceholder(), m.TasksSend(), false) {
				go a.request().sendNote(task.ID, strings.TrimSpace(a.noteText))
			}
		}
		if task.Spec != "" {
			a.block(c, m.TasksSpec(), func() {
				// 派发方写的说明多是 Markdown（标题、列表、代码），和历史页 agent 的回复一样渲染
				ui.Column(c).Selectable().Children(func() {
					mdView{size: a.mdSize()}.page(c, a.specMarkdown(task.Spec))
				})
			})
		}
	})
}

// followable 是用户派发、已汇报、worker 里的 agent 还在的任务：追加的活由常驻进程重新打开任务交给它。
// agent 派发的任务不在这里追加，免得派发方收到一次不知来由的汇报；要追加就对派发方说，或者直接在 worker 终端里说。
func followable(task taskInfo) bool {
	return task.Coordinator == "" && task.DiscussionID == "" && (task.Status == "done" || task.Status == "failed") &&
		task.Terminal != nil && task.Terminal.Running && task.Terminal.Agent != "" && (task.Agent == "" || task.Terminal.Agent == task.Agent)
}

// coordinatorTerminal 是派发这个任务的 agent 的终端和它所在的工作区；用户派发或派发方终端不在了返回 nil。
func (a *app) coordinatorTerminal(task *taskInfo) (*workspace, *terminalInfo) {
	if task.Coordinator == "" {
		return nil, nil
	}
	return a.findTerminal(task.Coordinator)
}

func (a *app) coordinatorLabel(m locales.Messages, task taskInfo) string {
	if task.Coordinator == "" {
		return m.TasksByYou()
	}
	if _, term := a.findTerminal(task.Coordinator); term != nil {
		return m.TasksByAgent(agentTitle(term.Agent))
	}
	return m.TasksByAnyAgent()
}

func (a *app) taskActions(c *ui.Context, task taskInfo) {
	if task.Terminal == nil && task.WorkspaceKind != "worktree" && task.DiscussionID == "" {
		return
	}
	m := L(c)
	// 英文的按钮长，详情窄时换行
	ui.Row(c).Gap(8).Wrap().Children(func() {
		// 讨论成员的 worker：请求在讨论里发和排队，任务页不追加
		if task.DiscussionID != "" && a == a.windowOwner() && pressable(textButton(c, m.DiscOpen())).Clicked() {
			a.openDiscussion(task.DiscussionID)
		}
		if task.Terminal != nil {
			if pressable(textButton(c, m.TasksOpenWorker())).Clicked() {
				a.openTerminal(task.WorkspaceID, task.Worker)
			}
		}
		if task.WorkspaceKind == "worktree" {
			if pressable(textButton(c, m.TasksViewChanges())).Clicked() {
				a.viewDiff(task)
			}
			if len(task.Repos) > 0 {
				if a.pathsControls() && task.Status != "running" && pressable(textButton(c, m.TasksMergeRepos())).Clicked() {
					a.askMergeRepos(m, task.WorkspaceID)
				}
			} else if a.pathsControls() && task.Status != "running" && pressable(textButton(c, m.TasksMergeInto(task.BaseRef))).Clicked() {
				a.askMergeWorkspace(m, task.WorkspaceID)
			}
		}
		ui.Spacer(c)
		if task.Terminal != nil {
			if pressable(textButton(c, m.TasksCloseWorker())).Clicked() {
				a.askCloseTask(m, task)
			}
		}
	})
}

func (a *app) diffLine(c *ui.Context, task taskInfo) {
	t, m := c.Theme(), L(c)
	d := a.diffs[task.WorkspaceID]
	text := m.TasksCounting()
	if d != nil {
		parts := []string{}
		if d.Commits > 0 {
			parts = append(parts, m.TasksCommits(d.Commits))
		}
		if d.Files > 0 {
			parts = append(parts, m.TasksFilesChanged(d.Files, d.Insertions, d.Deletions))
		}
		if d.Untracked > 0 {
			parts = append(parts, m.TasksUntracked(d.Untracked))
		}
		text = strings.Join(parts, m.TasksDiffSeparator())
		if text == "" {
			text = m.TasksNoChanges()
		}
		if d.Dirty {
			text = m.TasksDiffDirty(text)
		}
	}
	ui.Row(c).Gap(8).Padding(12, 12).Radius(rControl).Background(colors(t).wash).Children(func() {
		ui.Icon(c, iconBranch).FontSize(fsBody).TextColor(t.TextMuted)
		base := task.BaseRef
		if len(task.Repos) > 0 {
			base = repoBases(task.Repos)
		}
		ui.Text(c, m.TasksBranchVsBase(task.Branch, base)).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).Shrink(0)
		ui.Text(c, text).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Shrink(1)
	})
}

// specMarkdown 返回任务说明解析好的 Markdown，只缓存正在看的这一份：说明不变时不必每帧重新解析。
func (a *app) specMarkdown(spec string) []mdBlock {
	if a.specMD.src != spec || a.specMD.blocks == nil {
		a.specMD.src, a.specMD.blocks = spec, parseMarkdown(strings.TrimSpace(spec))
	}
	return a.specMD.blocks
}

// block 是详情里的一张卡片：标题加内容。
func (a *app) block(c *ui.Context, label string, fn func()) {
	card(c).Padding(cardPad).Gap(8).Children(func() {
		cardTitle(c, label)
		fn()
	})
}

// monoFont 用于路径和命令；系统的 monospace 在部分环境下会落到 Courier
const monoFont = "SF Mono, Menlo, monospace"

var messageLabels = map[string]func(locales.Messages) string{
	"question": locales.Messages.TasksMsgQuestion, "answer": locales.Messages.TasksMsgAnswer, "note": locales.Messages.TasksMsgNote,
	"done": locales.Messages.TasksReport, "exit": locales.Messages.TasksMsgExit,
}

// messageLabel 是往来消息里一条消息的种类名，认不出的种类不写。
func messageLabel(m locales.Messages, kind string) string {
	if f := messageLabels[kind]; f != nil {
		return f(m)
	}
	return ""
}

// thread 画往来消息，返回还没回答的提问（没有为 nil）。
func (a *app) thread(c *ui.Context, task taskInfo, msgs []taskMessage) *taskMessage {
	t, l := c.Theme(), L(c)
	answered := map[string]bool{}
	var open *taskMessage
	var shown []taskMessage
	last := -1
	for i, m := range msgs {
		if m.Kind == "done" {
			last = i
		}
	}
	for i, m := range msgs {
		if m.Kind == "answer" {
			answered[m.ReplyTo] = true
		}
		// 最近一次汇报已在上面单独显示，追加过的任务前几轮的汇报留在往来消息里
		if i != last {
			shown = append(shown, m)
		}
	}
	for i := range msgs {
		if msgs[i].Kind == "question" && !answered[msgs[i].ID] {
			open = &msgs[i]
		}
	}
	if len(shown) == 0 {
		return open
	}
	a.block(c, l.TasksMessages(), func() {
		ui.Column(c).Gap(12).Children(func() {
			for _, m := range shown {
				ui.Column(c.Key(m.ID)).Gap(4).Children(func() {
					ui.Row(c).Gap(8).Children(func() {
						from := "worker"
						if m.Kind == "answer" || m.Kind == "note" {
							from = l.TasksDispatcher()
						}
						ui.Text(c, messageLabel(l, m.Kind)).FontSize(fsSmall).FontWeight(fwMedium)
						ui.Text(c, from).FontSize(fsSmall).TextColor(t.TextMuted)
						ui.Text(c, l.AppTime(m.CreatedAt.Local())).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
						if m.Kind == "question" && !answered[m.ID] && task.Status == "running" {
							label, color := l.TasksStatusAwaitDispatcher(), t.TextMuted
							if task.Coordinator == "" {
								label, color = l.TasksStatusNeedsReply(), colors(t).honey
							}
							ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(color)
						}
					})
					ui.Text(c, m.Body).FontSize(fsBody).LineHeight(1.55).Selectable()
				})
			}
		})
	})
	return open
}

// --- 派发对话框

func (a *app) dispatchDialog(c *ui.Context) {
	t, m := c.Theme(), L(c)
	ui.Modal(c, &a.dispatching, func() {
		ui.Column(c).Width(460).Gap(12).Children(func() {
			titleText(c, m.TasksDispatchTitle(), fsTitle)
			w := a.workspaceByLabel(a.dWorkspace)
			isGit := false
			if w != nil {
				if p := a.projectOf(w); p != nil && p.Kind == "git" {
					isGit = true
				}
			}
			ui.Column(c).Gap(6).Children(func() {
				chooseWorkspaceTitle(c, &a.dWorkspace, a.workspaceChoices(m, a.workspaces))
				hint := m.TasksDirHint()
				if isGit && a.dMode == 1 {
					hint = m.TasksWorktreeHint()
				}
				ui.Text(c, hint).FontSize(fsSmall).TextColor(t.TextMuted)
			})
			fieldInput(c, &a.dTitle, m.TasksTitlePlaceholder()).AutoFocus()
			fieldArea(c, &a.dSpec, m.TasksSpecPlaceholder(), 136)
			var selectedRole *store.Role
			if a == a.windowOwner() {
				owner := a.rolesOwner()
				var availRoles []store.Role
				if owner != nil {
					availRoles = owner.roles.list
				}
				if a.dRoleID != "" {
					for i := range availRoles {
						if availRoles[i].ID == a.dRoleID {
							selectedRole = &availRoles[i]
							break
						}
					}
					if selectedRole == nil {
						a.dRoleID = ""
					}
				}
				if len(availRoles) > 0 {
					ui.Column(c).Gap(6).Children(func() {
						ui.Text(c, m.TasksRoleLabel()).FontSize(fsSmall).TextColor(t.TextMuted)
						roleEscaped := a.roleSelectButton(c, roleSelectOpts{
							key:       "dispatch-role-picker",
							curRoleID: a.dRoleID,
							allowNone: true,
							noneLabel: m.TasksRoleNone(),
							fullWidth: true,
							bordered:  true,
							showPerm:  true,
							onSelect: func(roleID string) {
								a.dRoleID = roleID
								if roleID != "" {
									a.dLaunchAgent = ""
								}
							},
						})
						if roleEscaped {
							a.dispatching = true
						}
					})
				}
			} else {
				a.dRoleID = ""
			}
			if selectedRole == nil {
				p := colors(t)
				ui.Row(c).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.TasksAssignTo()).FontSize(fsBody).TextColor(t.TextMuted)
					if a.dAgents == nil {
						a.dAgents = map[string]bool{}
					}
					for _, name := range a.agentChoices() {
						name := name
						on := a.dAgents[name]
						chip := ui.Row(c.Key("agent-"+name)).Padding(4, 8).Gap(6).Radius(rControl).
							AlignItems(ui.Center).Role(ui.RoleCheckBox).Label(agentTitle(name)).Checked(on).Focusable()
						bg, fg := p.fill, t.TextMuted
						if on {
							bg, fg = p.tint, t.Text
						} else if chip.Hovered() {
							bg, fg = p.fillHi, t.Text
						}
						chip.Background(chip.AnimateColor("bg", bg, hover))
						chip.Children(func() {
							roleSelectDot(c, on)
							agentIcon(c, name, smallIcon())
							txt := ui.Text(c, agentTitle(name)).FontSize(fsSmall).TextColor(fg).SingleLine()
							if on {
								txt.FontWeight(fwMedium)
							}
						})
						if chip.Clicked() {
							a.dAgents[name] = !on
						}
					}
					if len(a.agentChoices()) == 0 {
						ui.Text(c, m.TasksNoAgents()).FontSize(fsBody).TextColor(t.TextMuted)
					}
				})
			}
			if isGit {
				segmented(c, &a.dMode, m.TasksWorkDir(), m.TasksInWorkspace(), m.TasksNewWorktrees())
				if a.dMode == 1 {
					ui.Column(c).Gap(6).Children(func() {
						fieldInput(c, &a.dBranch, m.TasksBranchPlaceholder())
						ui.Text(c, m.TasksBranchNote()).FontSize(fsSmall).TextColor(t.TextMuted)
					})
				}
			}
			var agents []string
			if selectedRole == nil {
				for _, name := range a.agentChoices() {
					if a.dAgents[name] {
						agents = append(agents, name)
					}
				}
			}
			// 为已勾选的可配置 agent 提供独立的临时模型/档位/快速覆写入口（不改全局日常记忆）
			if selectedRole == nil && a.modelsSupported() {
				var configurable []string
				for _, ag := range agents {
					if agentCanConfigureModel(ag) {
						configurable = append(configurable, ag)
					}
				}
				if len(configurable) > 0 {
					if a.dLaunch == nil {
						a.dLaunch = map[string]agentLaunchPref{}
					}
					ui.Column(c).Gap(6).Children(func() {
						for _, ag := range configurable {
							ag := ag
							pref := a.dLaunch[ag]
							open := a.dLaunchAgent == ag
							var escaped bool
							ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
								agentIcon(c, ag, smallIcon())
								ui.Text(c, agentTitle(ag)).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
								ui.Spacer(c)
								escaped = a.dialogModelChip(c, "dispatch-model-"+ag, ag, &pref, &open)
							})
							a.dLaunch[ag] = pref
							if open {
								a.dLaunchAgent = ag
							} else if a.dLaunchAgent == ag {
								a.dLaunchAgent = ""
							}
							if escaped {
								a.dispatching = true
							}
						}
					})
				} else {
					a.dLaunchAgent = ""
				}
			}
			ready := a.request().canWrite() && w != nil && (selectedRole != nil || len(agents) > 0) && strings.TrimSpace(a.dSpec) != "" && (!isGit || a.dMode == 0 || strings.TrimSpace(a.dBranch) != "")
			ui.Row(c).Gap(8).Justify(ui.End).Padding(8, 0, 0, 0).Children(func() {
				if pressable(textButton(c, m.CommonCancel())).Clicked() {
					a.dispatching = false
					a.dLaunchAgent = ""
				}
				verb := m.TasksDispatch()
				if selectedRole == nil && len(agents) > 1 {
					verb = m.TasksDispatchTo(len(agents))
				}
				btn := accentButton(c, verb).Disabled(!ready)
				if pressable(btn).Clicked() && ready && a.request().canWrite() {
					a.dispatching = false
					a.dLaunchAgent = ""
					branch := ""
					if isGit && a.dMode == 1 {
						branch = strings.TrimSpace(a.dBranch)
					}
					models := map[string]agent.Model{}
					for _, ag := range agents {
						if agentCanConfigureModel(ag) && a.modelsSupported() {
							models[ag] = a.resolvedPrefModel(ag, a.dLaunch[ag])
						}
					}
					roleID := a.dRoleID
					go a.request().dispatch(w.ID, strings.TrimSpace(a.dTitle), strings.TrimSpace(a.dSpec), branch, roleID, agents, models)
				}
			})
		})
	})
}
