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
		// TODO(mygo 1.0): title reads ui.Current() itself in 1.0, where this call gave it a context taken elsewhere: call it while that window's view, handlers or effects run, or keep the context in a parameter of another type
		return w.title(true)
	}
	return fallback
}

type workspaceChoice struct {
	id, value, title string
}

// 下拉框按显示文字选项，表单仍保存常驻进程的原值；同名选项附上 ID 以免选中另一工作区或项目。
func chooseWorkspaceTitle(value *string, choices []workspaceChoice) bool {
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
	// TODO(mygo 1.0): ui.Select takes a signal in 1.0, not a pointer: keep selected in a *ui.Signal and pass it
	// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ui.Select(&selected, titles).Style(s.Height(sz(32))).Changed() {
		if i := slices.Index(titles, selected); i >= 0 {
			*value = choices[i].value
			return true
		}
	}
	return false
}

func (a *app) projectSelect(value *string) bool {
	m := L()
	choices := make([]workspaceChoice, 0, len(a.projects))
	for _, p := range a.projects {
		choices = append(choices, workspaceChoice{p.ID, p.Name, a.projectTitle(m, p)})
	}
	return chooseWorkspaceTitle(value, choices)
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
	b := ui.Box().Key("chat-plus").Style(s.Width(miniBox()), s.Height(miniBox()), s.Radius(rSmall), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	bg, fg := s.Transparent, s.Palette.TextMuted
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		bg, fg = s.Palette.SurfaceHover, s.Palette.Text
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Icon(iconPlus).Style(s.FontSize(fsSmall), s.TextColor(fg))
	})
	if rightmost {
		shift := navEnd + navPad + miniBox()/2 - sideIconCenter()
		// TODO(mygo 1.0): .Margin is an attribute now: put s.Margin(…) in the element's Style, given a signal or a function of the state
		b.Margin(0, -shift, 0, 0)
	}
	return b
}

func (a *app) addChatDefaultModelItem(m *popMenu, w *workspace) {
	l := L()
	item := m.Item(l.ChatDefaultModel()).Icon(iconSliders)
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
	canWrite := a.request().canWrite()
	hasAgents := len(a.agentChoices()) > 0
	hasLocal := !a.remoteHost() && w != nil
	if !canWrite && !hasLocal {
		return
	}
	l := L()
	contextMenu(target, func(m *popMenu) {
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
	contextMenu(target, func(m *popMenu) {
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
	c := ui.Current()
	if !a.scratchPinned() {
		return false
	}
	w := a.chatWorkspace()

	l, t := L(), c.Theme()
	writable := a.request().canWrite() && len(a.agentChoices()) > 0
	newTip := a.withKey(l.KeysNewChatLabel(), "newChat")

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if w == nil {
		var plus ui.Element
		plusClicked := false
		var trailing func()
		if writable {
			trailing = func() {
				plus = scratchPlusButton(newTip, true)
				// TODO(mygo 1.0): this handler changes plusClicked, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				plus.OnClick(func() {
					plusClicked = true
					a.openChat(l, true)
				})
				a.scratchContextMenu(plus, nil)
			}
		}
		selected := a.selected == chatVirtualID
		icon := func() {
			ui.Icon(iconScratch).Style(s.FontSize(iconSize), s.TextColor(s.Palette.Accent), s.NoShrink(true))
		}
		row := a.navRowAt("chat-scratch", selected, icon, l.ChatTitle(), "", "", trailing)
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if row.Clicked() && !plusClicked {
			// 单击未创建的草稿行仅切到虚拟启动页，不提前写盘建目录；真正启动会话时才创建。
			a.clearParkedPreview()
			a.selected, a.revealSel = chatVirtualID, true
		}
		if a.revealSel && selected {
			// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
			row.ScrollIntoView()
			a.revealSel = false
		}
		a.scratchContextMenu(row, nil)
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
	sessions := sidebarSessions(w.Terminals)
	if a.revealSel && a.selected == w.ID && !*open && !a.keepCollapsedOnReveal() && a.selectedSession(w) != "" {
		a.setSectionOpen(w.ProjectID, true)
	}
	collapsed := !*open
	selected := a.selected == w.ID && a.activeDiscKey() == "" && (collapsed || a.selectedSession(w) == "")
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

	group := ui.Column().Key("scratch:"+w.ProjectID).Style(s.Gap(2), s.NoShrink(true))
	target := float32(0)
	if *open {
		target = 1
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	shown := group.AnimateTo("open", target, ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
	group.Children(func() {
		var plus ui.Element
		plusClicked, discToggled := false, false
		var trailing func()
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if status != "" || running > 0 || writable || len(sessions) > 0 {
			trailing = func() {
				summaryTrailing(running, status)
				if writable || len(sessions) > 0 {
					ui.Row().Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
						if writable {
							plus = scratchPlusButton(newTip, len(sessions) == 0)
							plus.OnClick(func() {
								plusClicked = true
								a.openChat(l, true)
							})
							a.scratchContextMenu(plus, w)
						}
						if len(sessions) > 0 {
							before := *open
							navDisclosure(open, l.SidebarShowSessions(len(sessions)), l.SidebarHideSessions(len(sessions)))
							if *open != before {
								discToggled = true
								a.setSectionOpen(w.ProjectID, *open)
							}
						}
					})
				}
			}
		}
		icon := func() { a.projectGlyph(w.ProjectID, a.projIcons[w.ProjectID], iconScratch) }
		wasSelected := a.selected == w.ID && a.activeDiscKey() == ""
		row := a.navRowAt(w.ID, selected, icon, l.ChatTitle(), "", "", trailing)
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if row.Clicked() && !plusClicked && !discToggled {
			a.focusWorkspaceSurface(w)
			if len(sessions) > 0 {
				a.setSectionOpen(w.ProjectID, !*open || !wasSelected)
			}
		}
		if a.revealSel && selected {
			// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
			row.ScrollIntoView()
			a.revealSel, a.revealKeepWS = false, ""
		}
		a.scratchContextMenu(row, w)
		if !a.state.SidebarHidden {
			anchor := row
			if plus != (ui.Element{}) {
				anchor = plus
			}
			a.chatPickerView(anchor)
		}
		collapsible(shown, func() { a.workspaceSessionRows(*w, sessions, nil) })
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
	if picker := a.chatPicker; picker != nil && picker.workspace == workspaceID && picker.request.canWrite() {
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
	a.chatPicker = &chatLaunchPicker{
		request: r, workspace: workspaceID, openedSelected: a.selected, launch: launch, menu: menuState{open: true},
	}
}

func (a *app) chatPickerView(anchor ui.Element) {
	c := ui.Current()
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
	panel := menuAt(anchor, &picker.menu, func(m *popMenu) {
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
				item.PanelOnly().Panel(func(row ui.Element, inst uint64, closePanel, closeMenu func()) (bool, bool) {
					return a.agentLaunchOverlay(row, agentLaunchPanelOpts{
						key: fmt.Sprintf("chat-default-%s-%d", ag, inst), agent: ag, pref: agentMenuDraft(row, ag, pref), submitLabel: label,
						onLaunch: func(next agentLaunchPref, _ string) {
							save(ag, next)
							closeMenu()
						},
						onEscape: closePanel,
					})
				})
			} else if item.Chosen() {
				save(ag, pref)
			}
		}
	})
	// TODO(mygo 1.0): c.FocusWithin(h) is gone: el.FocusWithin() in a binding, on the ui.Element itself
	if !picker.menu.open {
		a.chatPicker = nil
	} else if c.FocusWithin(a.termAreaRef[a.pane]) {
		// 从别的页面切入聊天时，晚到的终端会自动取焦点，导致 Esc 被发进终端。
		// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
		panel.Focus()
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

// chatSettings 是设置页的聊天目录：显示在用的目录，可以换成别的或恢复默认。
// 只在这里改（存在 agents.json），手机和 CLI 改不了，免得被远程指到任意目录。
func (a *app) chatSettings() {
	l := L()
	settingsCard(l.ChatTitle(), l.ChatSettingsNote(), func() {
		settingsRow(shortPath(a.chatPath()), func() {
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if a.chatPath() != agent.DefaultChatDir() && textButton(l.CommonResetToDefault()).Clicked() {
				a.setChatDir("")
			}
			textButton(l.ChatChangeFolderButton()).OnClick(func() {
				go a.pickChatDir(L())
			})
		})
	})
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
