package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/locales"
)

// 工作区侧栏顶部的「草稿」入口：切到目标主机的草稿工作区，首次启动会话时由目标常驻进程建目录并登记项目。
// 在里面开的 agent 由常驻进程各自放进一个新的子文件夹（internal/agent/chat.go），普通终端在草稿目录本身。

const chatVirtualID = "__posse_chat_virtual__"

type chatLaunchPicker struct {
	request        appRequest
	workspace      string
	openedSelected string
	launch         bool
	menu           menuState
}

// 远端目录只来自目标状态，不能把本机 home 或默认目录当作远端配置。
func (a *app) chatPath() string {
	if a.chatDir == "" && !a.remoteHost() {
		a.chatDir = agent.ChatDir(a.home)
	}
	return a.chatDir
}

func (a *app) worktreePath() string {
	if a.worktreeDir == "" && !a.remoteHost() {
		a.worktreeDir = agent.WorktreeDir(a.home)
	}
	return a.worktreeDir
}

func (a *app) remoteHost() bool {
	return a.viewID != "" && a.viewID != localHostID || a.c != nil && a.c.Remote || a.host != nil && a.host.id != localHostID
}

// chatWorkspace 是聊天目录对应的工作区，还没加成项目时是 nil。
func (a *app) chatWorkspace() *workspace {
	path := a.chatPath()
	if path == "" {
		return nil
	}
	if a.remoteHost() && a.daemon.Chat != nil {
		return a.workspace(a.daemon.Chat.WorkspaceID)
	}
	dir := filepath.Clean(path)
	for i := range a.workspaces {
		if w := &a.workspaces[i]; w.Kind == "main" && filepath.Clean(w.Path) == dir {
			return w
		}
	}
	return nil
}

func (a *app) isChat(id string) bool {
	w := a.chatWorkspace()
	return w != nil && w.ID == id
}

func (a *app) isChatProject(projectID string) bool {
	w := a.chatWorkspace()
	return w != nil && w.ProjectID == projectID
}

func (a *app) projectDefaultIcon(projectID string) *ui.SVG {
	if a.isChatProject(projectID) {
		return iconScratch
	}
	return iconFolder
}

func (a *app) projectTitle(l locales.Messages, p project) string {
	if a.isChatProject(p.ID) {
		return l.ChatTitle()
	}
	return p.Name
}

func (a *app) workspaceProjectTitle(l locales.Messages, w workspace) string {
	if a.isChat(w.ID) || a.isChatProject(w.ProjectID) {
		return l.ChatTitle()
	}
	return w.Project
}

// 历史记录和远端快照可能包含已移除的工作区；只有当前主机还能确认草稿身份时才替换记录里的名称。
func (a *app) workspaceRecordLabel(m locales.Messages, id, label string) string {
	if w := a.workspace(id); w != nil {
		return w.recordLabel(m, a.chatWorkspace(), label)
	}
	return label
}

func (w *workspace) recordLabel(m locales.Messages, scratch *workspace, fallback string) string {
	if scratch != nil && w.ProjectID == scratch.ProjectID {
		return w.title(m, true)
	}
	return fallback
}

type workspaceChoice struct {
	id, value, title string
}

// 下拉框按显示文字选项，表单仍保存常驻进程的原值；同名选项附上 ID 以免选中另一工作区或项目。
func chooseWorkspaceTitle(value *string, choices []workspaceChoice, onChange ...func()) bool {
	counts := make(map[string]int, len(choices))
	for _, item := range choices {
		counts[item.title]++
	}
	titles := make([]string, len(choices))
	selected := *value
	for i, item := range choices {
		title := item.title
		if counts[title] > 1 && item.id != "" {
			for counts[title] > 0 {
				title += " (" + item.id + ")"
			}
			counts[title] = 1
		}
		titles[i] = title
		if item.value == *value {
			selected = title
		}
	}
	selSig := ui.NewSignal(selected)
	ui.Select(selSig, titles).Style(s.Height(sz(32))).OnChange(func() {
		if i := slices.Index(titles, selSig.Peek()); i >= 0 {
			*value = choices[i].value
			for _, fn := range onChange {
				if fn != nil {
					fn()
				}
			}
		}
	})
	return false
}

func (a *app) projectSelect(value *string, onChange ...func()) bool {
	m := L()
	choices := make([]workspaceChoice, 0, len(a.projects))
	for _, p := range a.projects {
		choices = append(choices, workspaceChoice{p.ID, p.Name, a.projectTitle(m, p)})
	}
	return chooseWorkspaceTitle(value, choices, append(onChange, a.markDirty)...)
}

func (a *app) workspaceChoices(m locales.Messages, list []workspace) []workspaceChoice {
	choices := make([]workspaceChoice, 0, len(list))
	scratch := a.chatWorkspace()
	for _, w := range list {
		choices = append(choices, workspaceChoice{w.ID, w.Label, w.recordLabel(m, scratch, w.Label)})
	}
	return choices
}

// chatOnly 报告项目是不是只有草稿主工作区：它在项目树顶部单独置顶展示，不再重复列进下方项目树。
// 草稿项目里另加了其他工作区时照常在项目树完整列出，免得那些工作区找不到。
func (a *app) chatOnly(ws []workspace) bool {
	return len(ws) == 1 && a.isChat(ws[0].ID)
}

func scratchPlusButton(tip string, rightmost bool) ui.Element {
	b := ui.Box().Key("chat-plus").Style(
		s.Width(miniBox()), s.Height(miniBox()), s.Radius(rSmall), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
		s.Background(s.Transparent), s.TextColor(s.Palette.TextMuted),
		s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	b.Children(func() {
		ui.Icon(iconPlus).Style(s.FontSize(fsSmall))
	})
	if rightmost {
		b.Style(s.Margin(0, -navRightShift(), 0, 0))
	}
	return b
}

func (a *app) addChatDefaultModelItem(m *popMenu, w *workspace) {
	l := L()
	item := m.Item(l.ChatDefaultModel()).Icon(iconSliders)
	if pref := a.state.ChatLaunch; slices.Contains(agent.Known, pref.Agent) {
		item.Tail(func() {
			ui.Text(agentTitle(pref.Agent)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		})
	}
	if item.Chosen() {
		wsID := ""
		if w != nil {
			wsID = w.ID
		}
		a.openChatPicker(wsID, false)
	}
}

// scratchContextMenu 是置顶「草稿」行及行尾加号的右键菜单：只保留草稿适用的启动、目录、图标与痕迹清理操作，
// 不混入多 Git 仓库、新建工作区和移除项目等普通项目菜单项。
func (a *app) scratchContextMenu(target ui.Element, w *workspace) {
	a.scratchContextMenuAt(target, w, "default")
}

func (a *app) scratchContextMenuAt(target ui.Element, w *workspace, slot string) {
	canWrite := a.request().canWrite()
	hasAgents := len(a.agentChoices()) > 0
	hasLocal := !a.remoteHost() && w != nil
	if !canWrite && !hasLocal {
		return
	}
	l := L()
	wsID := chatVirtualID
	if w != nil {
		wsID = w.ID
	}
	contextMenuKey(target, "scratch:"+slot+":"+wsID, func(m *popMenu) {
		if m.chosen >= 0 && a.views != nil {
			a.showModule(workspacesBoardID)
		}
		if canWrite && hasAgents {
			a.addChatDefaultModelItem(m, w)
			m.Separator()
		}
		if canWrite {
			targetWS := workspace{ID: chatVirtualID, Kind: "main", Path: a.chatPath()}
			if w != nil {
				targetWS = *w
			}
			a.addAgentMenuItems(m, targetWS, -1, true, true, true)
		}
		if hasLocal {
			if canWrite {
				m.Separator()
			}
			if m.Item(l.CommonOpenInFinder()).Icon(iconFolder).Chosen() {
				if err := mygo.Shell.OpenPath(w.Path); err != nil {
					a.err = l.SidebarOpenInFinderError(errtext.Text(err))
				}
			}
			if p := a.projectByID(w.ProjectID); p != nil && m.Item(l.SidebarChangeIcon()).Icon(iconImage).Disabled(!canWrite).Chosen() {
				a.editProjectIcon(*p)
			}
			if m.Item(l.SidebarCleanTraces()).Icon(iconEraser).Disabled(!canWrite).Chosen() {
				a.askCleanTraces(l, *w)
			}
		}
	})
}

// chatContextMenu 用于草稿项目包含多个工作区、退回下方项目树展示时的右键菜单。
func (a *app) chatContextMenu(target ui.Element, w *workspace, writable bool) {
	canPick := writable && len(a.agentChoices()) > 0
	if !canPick && w == nil {
		return
	}
	wsID := chatVirtualID
	if w != nil {
		wsID = w.ID
	}
	contextMenuKey(target, "chat-ws:"+wsID, func(m *popMenu) {
		if m.chosen >= 0 && a.views != nil {
			a.showModule(workspacesBoardID)
		}
		if canPick {
			a.addChatDefaultModelItem(m, w)
			if w != nil {
				m.Separator()
			}
		}
		if w != nil {
			a.workspaceMenu(m, *w)
		}
	})
}

// scratchPinned 报告工作区侧栏「项目」视图顶部当前是否渲染了置顶草稿行。
func (a *app) scratchPinned() bool {
	if w := a.chatWorkspace(); w != nil {
		return len(a.byProject[w.ProjectID]) <= 1
	}
	return a.loaded && a.request().canWrite() && a.chatPath() != ""
}

// scratchItem 在项目列表顶部画单行紧凑的「草稿」置顶入口，返回是否渲染了该分组。
func (a *app) scratchItem() bool {
	if !a.scratchPinned() {
		return false
	}
	w := a.chatWorkspace()

	l := L()
	writable := a.request().canWrite() && len(a.agentChoices()) > 0
	newTip := a.withKey(l.KeysNewChatLabel(), "newChat")

	if w == nil {
		var plus ui.Element
		var trailing func()
		if writable {
			trailing = func() {
				plus = scratchPlusButton(newTip, true)
				plus.OnClick(func() {
					a.openChat(l, true)
					a.markDirty()
				})
				a.scratchContextMenuAt(plus, nil, "plus")
			}
		}
		selected := a.selected == chatVirtualID
		icon := func() {
			ui.Icon(iconScratch).Style(s.FontSize(iconSize), s.TextColor(s.Palette.Accent), s.NoShrink(true))
		}
		row := a.navRowAt("chat-scratch", selected, icon, l.ChatTitle(), "", "", trailing)
		row.OnClick(func() {
			// 单击未创建的草稿行仅切到虚拟启动页，不提前写盘建目录；真正启动会话时才创建。
			a.clearParkedPreview()
			a.selected, a.revealSel = chatVirtualID, true
			a.markDirty()
		})
		if a.revealSel && selected {
			row.ScrollIntoView(ui.ScrollIntoViewOptions{})
			a.revealSel = false
		}
		a.scratchContextMenuAt(row, nil, "row")
		if !a.state.SidebarHidden {
			anchor := row
			if plus != (ui.Element{}) {
				anchor = plus
			}
			a.chatPickerView(anchor)
		}
		return true
	}

	open := a.sectionOpenPtr(w.ProjectID)
	sessions := a.workspaceSidebarSessions(w.Terminals)
	if a.revealSel && a.selected == w.ID && !*open && !a.keepCollapsedOnReveal() && !a.viewingBotTaskTerminal(w) && a.selectedSession(w) != "" {
		a.setSectionOpen(w.ProjectID, true)
	}
	collapsed := !*open
	selected := a.selected == w.ID && a.activeDiscKey() == "" && !a.viewingBotTaskTerminal(w) && (collapsed || a.selectedSession(w) == "")
	if selected || collapsed || len(sessions) == 0 {
		a.navOrder = append(a.navOrder, navTarget{ws: w.ID})
		if selected {
			a.navCur = len(a.navOrder) - 1
		}
	}
	running, status := a.terminalSummary(w.Terminals)
	if !collapsed && len(sessions) > 0 {
		status = ""
	}

	group := ui.Column().Key("scratch:" + w.ProjectID).Style(s.NoShrink(true))
	group.Children(func() {
		var plus ui.Element
		var trailing func()
		discToggled := false
		if status != "" || running > 0 || writable || len(sessions) > 0 {
			trailing = func() {
				summaryTrailing(running, status)
				if writable || len(sessions) > 0 {
					ui.Row().Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
						if writable {
							plus = scratchPlusButton(newTip, len(sessions) == 0)
							plus.OnClick(func() {
								a.openChat(l, true)
								a.markDirty()
							})
							a.scratchContextMenuAt(plus, w, "plus")
						}
						if len(sessions) > 0 {
							a.sectionDisclosure(w.ProjectID, open, l.SidebarShowSessions(len(sessions)), l.SidebarHideSessions(len(sessions)), &discToggled)
						}
					})
				}
			}
		}
		icon := func() { a.projectGlyph(w.ProjectID, a.projIcons[w.ProjectID], iconScratch) }
		wasSelected := a.selected == w.ID && a.activeDiscKey() == ""
		row := a.navRowAt(w.ID, selected, icon, l.ChatTitle(), "", "", trailing)
		getDragHold(a).bindPress(row)
		row.OnClick(func() {
			if discToggled {
				discToggled = false
				return
			}
			a.focusWorkspaceSurface(w)
			if len(sessions) > 0 {
				a.setSectionOpen(w.ProjectID, !*open || !wasSelected)
			}
			a.markDirty()
		})
		if a.revealSel && selected {
			row.ScrollIntoView(ui.ScrollIntoViewOptions{})
			a.revealSel, a.revealKeepWS = false, ""
		}
		a.scratchContextMenuAt(row, w, "row")
		if !a.state.SidebarHidden {
			anchor := row
			if plus != (ui.Element{}) {
				anchor = plus
			}
			a.chatPickerView(anchor)
		}
		a.collapsible("scratch:"+w.ProjectID, *open, 180*time.Millisecond, func() { a.workspaceSessionRows(*w, sessions, nil) }, s.Padding(2, 0, 0, 0))
	})
	return true
}

// openChat 切到草稿工作区。fresh 时用草稿默认值再开一个，或先打开选择器。
func (a *app) openChat(l locales.Messages, fresh bool) {
	a.showModuleReady(workspacesBoardID, func(target *app) {
		target.openChatReady(l, fresh)
	})
}

func (a *app) openChatReady(l locales.Messages, fresh bool) {
	if w := a.chatWorkspace(); w != nil {
		a.selected, a.revealSel = w.ID, true
		if fresh {
			a.startChat(w.ID)
		}
		return
	}
	if !fresh {
		// 仅切换到未创建的草稿页时停在虚拟启动页，不提前建目录或登记项目。
		if a.loaded && a.request().canWrite() && a.chatPath() != "" {
			a.clearParkedPreview()
			a.selected, a.revealSel = chatVirtualID, true
		}
		return
	}
	a.ensureChatAnd(l, func(wsID string) {
		a.startChat(wsID)
	})
}

func (a *app) ensureChatAnd(l locales.Messages, onReady func(wsID string)) {
	if w := a.chatWorkspace(); w != nil {
		a.selected, a.revealSel = w.ID, true
		if onReady != nil {
			onReady(w.ID)
		}
		return
	}
	// 还没拿到项目列表时不知道它是不是已经加过；当前身份正在创建时不重复发请求。
	if !a.loaded || a.chatAdding != nil && a.chatAdding.current() {
		return
	}
	r := a.request()
	if !r.canWrite() {
		return
	}
	params := rpc.ChatEnsureParams{ExpectedPath: a.chatPath(), Name: l.ChatTitle()}
	a.chatAdding = &r
	go func() {
		defer a.update(func() {
			if a.chatAdding == &r {
				a.chatAdding = nil
			}
		})
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		var location rpc.ChatLocation
		err := r.invoke(ctx, "chat.ensure", params, &location)
		cancel()
		r.refresh()
		r.update(func() {
			if err != nil {
				a.err = l.ChatAddProjectError(errtext.Text(err))
				return
			}
			if w := a.workspace(location.WorkspaceID); w != nil && a.isChat(w.ID) {
				a.selected, a.revealSel = w.ID, true
				if onReady != nil {
					onReady(w.ID)
				}
			} else if onReady != nil {
				a.err = l.ChatAddProjectError(errtext.Text(errors.New("chat directory changed; refresh before starting a chat")))
			}
		})
	}()
}

func (a *app) startChat(workspaceID string) {
	if !a.request().canWrite() {
		return
	}
	if picker := a.chatPicker; picker != nil && picker.menu.open && picker.workspace == workspaceID && picker.request.canWrite() {
		return
	}
	pref := a.state.ChatLaunch
	choices := a.agentChoices()
	if slices.Contains(choices, pref.Agent) && (pref.isEmpty() || a.modelsSupported()) {
		a.startTerminalWith(workspaceID, pref.Agent, a.resolvedPrefModel(pref.Agent, pref.agentLaunchPref), "")
	} else if len(choices) > 0 {
		a.openChatPicker(workspaceID, true)
	}
}

func (a *app) openChatPicker(workspaceID string, launch bool) {
	r := a.request()
	if !r.canWrite() {
		return
	}
	picker := &chatLaunchPicker{
		request: r, workspace: workspaceID, openedSelected: a.selected, launch: launch, menu: menuState{open: true},
	}
	picker.menu.onClose = func() {
		if a.chatPicker == picker {
			a.chatPicker = nil
			a.markDirty()
		}
	}
	a.chatPicker = picker
	a.markDirty()
}

func (a *app) chatPickerView(anchor ui.Element) {
	picker := a.chatPicker
	if picker == nil {
		return
	}
	choices := a.agentChoices()
	if a.selected != picker.openedSelected || (picker.workspace != "" && !a.isChat(picker.workspace)) || !picker.request.canWrite() || len(choices) == 0 {
		a.chatPicker = nil
		return
	}

	l := L()
	label := l.CommonSave()
	if picker.launch {
		label = l.ChatSaveDefaultAndStart()
	}
	save := func(ag string, pref agentLaunchPref) {
		if a.chatPicker != picker || !picker.request.canWrite() {
			return
		}
		a.state.ChatLaunch = chatLaunchPref{Agent: ag, agentLaunchPref: pref}
		a.saveState()
		a.chatPicker = nil
		a.markDirty()
		if picker.launch {
			if picker.workspace != "" {
				a.startChat(picker.workspace)
			} else {
				a.openChat(l, true)
			}
		}
	}
	models := a.modelsSupported()
	saved := a.state.ChatLaunch
	hasDefault := slices.Contains(choices, saved.Agent)
	menuAt(anchor, &picker.menu, func(m *popMenu) {
		for _, ag := range choices {
			configurable := models && agentCanConfigureModel(ag)
			var pref agentLaunchPref
			if configurable && saved.Agent == ag {
				pref = saved.agentLaunchPref
			}
			item := agentMenuItem(m, ag, agentTitle(ag), pref)
			if hasDefault {
				item.Checked(saved.Agent == ag)
			}
			if configurable {
				item.PanelOnly().Panel(func(h menuPanelHost) {
					a.agentLaunchOverlay(h.anchor, agentLaunchPanelOpts{
						key: fmt.Sprintf("chat-default-%s-%d", ag, h.inst), agent: ag, pref: agentMenuDraft(h.st, ag, pref), submitLabel: label,
						noAnimate: h.noAnimate,
						onHover:   h.setHovered,
						onLock:    h.setLocked,
						onLaunch: func(next agentLaunchPref, _ string) {
							save(ag, next)
							h.closeMenu()
						},
						onEscape: h.closePanel,
					})
				})
			} else if item.Chosen() {
				save(ag, pref)
			}
		}
	})
	if !picker.menu.open {
		a.chatPicker = nil
	} else {
		// 用独立 Watch 监听终端夺焦（避免在父级 reactive 内直接读 FocusWithin 引起焦点变更反复重建菜单）。
		ui.Watch(func() bool { return a.termAreaRef[a.pane].FocusWithin() }, func(focused, _ bool) {
			if focused && a.chatPicker == picker && picker.menu.open && picker.menu.panelEl != (ui.Element{}) {
				// 从别的页面切入聊天时，晚到的终端会自动取焦点，导致 Esc 被发进终端。
				picker.menu.panelEl.Focus()
			}
		})
	}
}

// chatFolderMenu 是草稿会话的右键菜单项：打开它的文件夹，或者把草稿里做出来的东西转成一个项目（原地登记，不挪目录）。
func (a *app) chatFolderMenu(l locales.Messages, m *popMenu, term terminalInfo) {
	if a.chatPath() == "" || !agent.IsChatFolder(a.chatPath(), term.Dir) {
		return
	}
	canOpen := !a.remoteHost()
	canConvert := a.request().canWrite()
	if !canOpen && !canConvert {
		return
	}
	m.Separator()
	if canOpen && m.Item(l.ChatOpenFolder()).Icon(iconFolder).Chosen() {
		if err := mygo.Shell.OpenPath(term.Dir); err != nil {
			a.err = l.ChatOpenFolderError(errtext.Text(err))
		}
	}
	if canConvert && m.Item(l.ChatConvertProject()).Icon(iconFolderLink).Chosen() {
		r := a.request()
		if !r.mayWrite() {
			return
		}
		dir := term.Dir
		go func() {
			if r.call("project.add", map[string]any{"path": dir}, nil, 10*time.Second) == nil {
				r.refresh()
			}
		}()
	}
}

func (a *app) pickChatDir(l locales.Messages) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.settingsDialogParent(), Title: l.ChatChooseFolderTitle(), ButtonLabel: l.ChatChooseButton(),
		DefaultPath: nearestDir(a.chatPath()), Directory: true})
	if err != nil || len(paths) == 0 {
		return
	}
	a.update(func() { a.setChatDir(paths[0]) })
}

func (a *app) setChatDir(dir string) {
	if a.home != "" {
		if err := agent.SetChatDir(a.home, dir); err != nil {
			a.err = errtext.Text(err)
			return
		}
	}
	a.chatDir = agent.DefaultChatDir()
	if dir != "" {
		a.chatDir = filepath.Clean(dir)
	}
}

func (a *app) pickWorktreeDir(l locales.Messages) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.settingsDialogParent(), Title: l.WorktreeDirChooseTitle(), ButtonLabel: l.ChatChooseButton(),
		DefaultPath: nearestDir(a.worktreePath()), Directory: true})
	if err != nil || len(paths) == 0 {
		return
	}
	a.update(func() { a.setWorktreeDir(paths[0]) })
}

func (a *app) setWorktreeDir(dir string) {
	if a.home != "" {
		if err := agent.SetWorktreeDir(a.home, dir); err != nil {
			a.err = errtext.Text(err)
			return
		}
	}
	a.worktreeDir = agent.DefaultWorktreeDir(a.home)
	if dir != "" {
		a.worktreeDir = filepath.Clean(dir)
	}
}
