package app

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
)

// 机器人/讨论会话右侧复用侧边栏的图标页签（空字符串默认显示「会话」详情，兼容旧版默认行为）。
const (
	discRightInfo    = ""
	discRightFiles   = "files"
	discRightHistory = "history"
	discRightSkills  = "skills"
)

const discTermTabPrefix = "term:"

func discTermTabKey(termID string) string { return discTermTabPrefix + termID }

// discSubTab 表示挂载在机器人/讨论会话主区 Tab 栏里的一个可关闭附加标签（后台终端或工作区文件/Diff）。
type discSubTab struct {
	key    string // "term:<termID>" 或 docKey(fileDoc)
	termID string // 非空表示终端标签
	wsID   string // 所属工作区 ID
}

// discTabState 维护单条会话内打开的附加标签与当前激活标签。
type discTabState struct {
	tabs   []discSubTab
	active string // "" = 主「对话」标签；否则对应某个 discSubTab.key
}

func (a *app) discTabsFor(roomKey string) *discTabState {
	if a.disc.tabStates == nil {
		a.disc.tabStates = map[string]*discTabState{}
	}
	st := a.disc.tabStates[roomKey]
	if st == nil {
		st = &discTabState{}
		a.disc.tabStates[roomKey] = st
	}
	return st
}

// discWorkspaceObj 解析该会话关联的本机工作区（优先会话 WorkspaceID，其次成员 WorkspaceID），供复用文件栏与文件标签使用。
func (a *app) discWorkspaceObj(d *discDetail) *workspace {
	if d == nil {
		return nil
	}
	if d.info.WorkspaceID != "" {
		if w := a.workspace(d.info.WorkspaceID); w != nil {
			return w
		}
	}
	for _, m := range d.members {
		if m.RemovedAt == nil && m.WorkspaceID != "" {
			if w := a.workspace(m.WorkspaceID); w != nil {
				return w
			}
		}
	}
	return nil
}

// discLiveWorkers 返回当前会话里所有正在运行的后台 worker 终端（按成员顺序去重），
// 供顶栏直接挂出为可一键切换的终端 Tab。
func (a *app) discLiveWorkers(d *discDetail) []discSubTab {
	if d == nil {
		return nil
	}
	var out []discSubTab
	seen := map[string]bool{}
	for _, m := range activeMembers(d) {
		if m.Worker == "" || seen[m.Worker] || d.live[m.Worker] == "gone" {
			continue
		}
		w, ti := a.findTerminal(m.Worker)
		if ti == nil || !ti.Running {
			continue
		}
		seen[m.Worker] = true
		out = append(out, discSubTab{
			key:    discTermTabKey(ti.ID),
			termID: ti.ID,
			wsID:   w.ID,
		})
	}
	return out
}

// isBotManagedDisc 判断该会话是否归属机器人管理（机器人 1:1 直聊或单机器人飞书群分身），
// 用于决定是否默认在顶栏自动挂出存活的 Agent 终端 Tab（旧多人群聊保持原样不挤占顶栏）。
func isBotManagedDisc(d *discDetail) bool {
	if d == nil {
		return false
	}
	if d.info.BotID != "" {
		return true
	}
	if d.info.Lark {
		ms := activeMembers(d)
		return len(ms) == 1 && ms[0].BotID != ""
	}
	return false
}

// syncDiscLiveWorkerTabs 为机器人会话自动把当前存活的后台 worker 终端挂在顶栏（紧跟主「对话」Tab，不抢占焦点），
// 并在 worker 退出且未停留在其标签上时自动收起并释放视图，保持无活终端会话与旧多人群聊的顶栏克制干净。
func (a *app) syncDiscLiveWorkerTabs(d *discDetail, st *discTabState) {
	if !isBotManagedDisc(d) || st == nil {
		return
	}
	live := a.discLiveWorkers(d)

	// 1. 先按顺序放入所有存活 worker 终端标签，并刷新所属工作区
	var next []discSubTab
	placed := map[string]bool{}
	for _, sub := range live {
		next = append(next, sub)
		placed[sub.key] = true
	}

	// 2. 保留其余已打开的文件/Diff 标签，以及用户正停留在上面的已退出终端标签；记录被收起的旧终端 ID 待赋回 st.tabs 后统一释放
	var droppedTerms []string
	for _, sub := range st.tabs {
		if placed[sub.key] {
			continue
		}
		if sub.termID != "" {
			if st.active == sub.key {
				next = append(next, sub)
				placed[sub.key] = true
				continue
			}
			droppedTerms = append(droppedTerms, sub.termID)
			continue
		}
		next = append(next, sub)
		placed[sub.key] = true
	}
	st.tabs = next
	for _, termID := range droppedTerms {
		if !a.discTermReferencedElsewhere(termID) {
			a.releaseDiscTermView(termID)
		}
	}
}

// discTermActiveElsewhere 报告指定终端是否仍在任意会话标签页中处于激活展示态。
func (a *app) discTermActiveElsewhere(termID string) bool {
	if termID == "" {
		return false
	}
	want := discTermTabKey(termID)
	for _, st := range a.disc.tabStates {
		if st != nil && st.active == want {
			return true
		}
	}
	return false
}

// releaseInactiveDiscTermViews 释放所有当前未在活跃会话页展示的内嵌终端视图与 attach 连接，
// 避免切换会话或切回普通工作区后悬空持有 C 侧 VT 或阻碍 daemon 按 TTL 回收空闲 worker。
func (a *app) releaseInactiveDiscTermViews() {
	if len(a.disc.termViews) == 0 {
		return
	}
	activeTermID := ""
	if roomKey := a.activeDiscKey(); roomKey != "" {
		if st := a.disc.tabStates[roomKey]; st != nil && strings.HasPrefix(st.active, discTermTabPrefix) {
			activeTermID = strings.TrimPrefix(st.active, discTermTabPrefix)
		}
	}
	for id := range a.disc.termViews {
		if id != activeTermID {
			a.releaseDiscTermView(id)
		}
	}
}

// setDiscActiveTab 切换当前会话激活的顶栏标签，清空挂起的回车发送标志；
// 若离开了原终端标签且该终端不再在任意房间处于激活展示态，立即释放其 attach 连接以免阻碍 daemon 按 TTL 回收空闲 worker。
func (a *app) setDiscActiveTab(st *discTabState, nextActive string) {
	if st == nil {
		return
	}
	prevActive := st.active
	st.active = nextActive
	if nextActive != "" {
		a.disc.enterSendKey = ""
	}
	if prevActive != nextActive && strings.HasPrefix(prevActive, discTermTabPrefix) {
		prevTermID := strings.TrimPrefix(prevActive, discTermTabPrefix)
		if !a.discTermActiveElsewhere(prevTermID) {
			a.releaseDiscTermView(prevTermID)
		}
	}
}

// openDiscTabTerm 在指定会话的顶部 Tab 栏中打开并激活对应的后台 worker 终端标签（不离开当前机器人会话）。
func (a *app) openDiscTabTerm(roomKey, workspaceID, termID string) {
	if roomKey == "" || termID == "" {
		return
	}
	st := a.discTabsFor(roomKey)
	key := discTermTabKey(termID)
	idx := slices.IndexFunc(st.tabs, func(t discSubTab) bool { return t.key == key })
	if idx < 0 {
		st.tabs = append(st.tabs, discSubTab{key: key, termID: termID, wsID: workspaceID})
	} else if workspaceID != "" {
		st.tabs[idx].wsID = workspaceID
	}
	a.setDiscActiveTab(st, key)
	a.disc.focusTermID = termID
}

// attachDocToActiveDisc 当用户正处于机器人/讨论会话页并从右侧复用文件栏打开文件或 Diff 时，
// 将文档直接挂入当前会话的 Tab 栏并激活显示，不跳离会话页。
func (a *app) attachDocToActiveDisc(w *workspace, dKey string) {
	if w == nil || dKey == "" {
		return
	}
	roomKey := a.activeDiscKey()
	if roomKey == "" {
		return
	}
	d := a.discDetailFor(roomKey)
	discWS := a.discWorkspaceObj(d)
	if discWS == nil || discWS.ID != w.ID {
		return
	}
	st := a.discTabsFor(roomKey)
	idx := slices.IndexFunc(st.tabs, func(t discSubTab) bool { return t.key == dKey })
	if idx < 0 {
		st.tabs = append(st.tabs, discSubTab{key: dKey, wsID: w.ID})
	} else {
		st.tabs[idx].wsID = w.ID
	}
	a.setDiscActiveTab(st, dKey)
}

// renameDiscSubTabKey 在预览文件就地替换或 Diff 换路径时同步更新当前会话 Tab 栏中的文档键。
func (a *app) renameDiscSubTabKey(wsID, oldKey, newKey string) {
	if oldKey == "" || newKey == "" || oldKey == newKey {
		return
	}
	for _, st := range a.disc.tabStates {
		for i := range st.tabs {
			if st.tabs[i].wsID == wsID && st.tabs[i].key == oldKey {
				st.tabs[i].key = newKey
			}
		}
		if st.active == oldKey {
			st.active = newKey
		}
	}
}

// closeDiscSubTab 关闭会话 Tab 栏里的一个附加标签（终端或文件/Diff），并按需释放内嵌终端视图。
func (a *app) closeDiscSubTab(roomKey, subKey string) {
	st := a.discTabsFor(roomKey)
	idx := slices.IndexFunc(st.tabs, func(t discSubTab) bool { return t.key == subKey })
	if idx < 0 {
		return
	}
	sub := st.tabs[idx]
	st.tabs = slices.Delete(st.tabs, idx, idx+1)
	if sub.termID != "" {
		if !a.discTermReferencedElsewhere(sub.termID) {
			a.releaseDiscTermView(sub.termID)
		}
	} else if sub.wsID != "" {
		if w := a.workspace(sub.wsID); w != nil {
			if v := a.files[w.ID]; v != nil {
				if doc := a.docByKey(w, sub.key); doc != nil && !doc.isModified() {
					// 仅当该文件未在其他会话 Tab 中引用时同步从 filesView 关闭，避免堆积未用文档。
					if !a.discDocReferencedElsewhere(w.ID, sub.key) {
						a.closeDoc(v, doc)
					}
				}
			}
		}
	}
	if st.active == subKey {
		if idx < len(st.tabs) {
			st.active = st.tabs[idx].key
		} else if len(st.tabs) > 0 {
			st.active = st.tabs[len(st.tabs)-1].key
		} else {
			st.active = ""
		}
	}
}

func (a *app) discTermReferencedElsewhere(termID string) bool {
	for _, st := range a.disc.tabStates {
		for _, t := range st.tabs {
			if t.termID == termID {
				return true
			}
		}
	}
	return false
}

func (a *app) discDocReferencedElsewhere(wsID, dKey string) bool {
	for _, st := range a.disc.tabStates {
		for _, t := range st.tabs {
			if t.wsID == wsID && t.key == dKey {
				return true
			}
		}
	}
	return false
}

// closeDiscTabsState 释放指定会话关闭/归档时残留的标签状态与内嵌终端连接。
func (a *app) closeDiscTabsState(roomKey string) {
	if a.disc.tabStates == nil {
		return
	}
	st := a.disc.tabStates[roomKey]
	if st == nil {
		return
	}
	delete(a.disc.tabStates, roomKey)
	for _, sub := range st.tabs {
		if sub.termID != "" && !a.discTermReferencedElsewhere(sub.termID) {
			a.releaseDiscTermView(sub.termID)
		}
	}
}

func (a *app) discTermView(termID string) *termView {
	if termID == "" {
		return nil
	}
	if a.disc.termViews == nil {
		a.disc.termViews = map[string]*termView{}
	}
	if tv := a.disc.termViews[termID]; tv != nil {
		if _, ti := a.findTerminal(termID); ti != nil && ti.RunGen != tv.runGen {
			a.releaseDiscTermView(termID)
		} else {
			return tv
		}
	}
	tv := a.attachView(termID)
	if tv != nil {
		a.disc.termViews[termID] = tv
	}
	return tv
}

func (a *app) releaseDiscTermView(termID string) {
	if a.disc.termViews == nil {
		return
	}
	tv := a.disc.termViews[termID]
	if tv == nil {
		return
	}
	delete(a.disc.termViews, termID)
	if tv.term != nil {
		tv.term.Close()
	}
	if tv.conn != nil {
		tv.conn.Close()
	}
}

// pruneDiscSubTabs 清理已经被从 filesView 移除的文件标签，确保标签栏与文档集合一致。
func (a *app) pruneDiscSubTabs(roomKey string, st *discTabState) {
	if st == nil || len(st.tabs) == 0 {
		return
	}
	kept := st.tabs[:0]
	for _, sub := range st.tabs {
		if sub.termID != "" {
			kept = append(kept, sub)
			continue
		}
		if w := a.workspace(sub.wsID); w != nil && a.docByKey(w, sub.key) != nil {
			kept = append(kept, sub)
		}
	}
	st.tabs = kept
	if st.active != "" && !slices.ContainsFunc(st.tabs, func(t discSubTab) bool { return t.key == st.active }) {
		if len(st.tabs) > 0 {
			st.active = st.tabs[len(st.tabs)-1].key
		} else {
			st.active = ""
		}
	}
}

// activeDiscSubTab 返回当前激活的附加标签（当处于主对话标签时 ok=false）。
func (a *app) activeDiscSubTab(st *discTabState) (discSubTab, bool) {
	if st == nil || st.active == "" || len(st.tabs) == 0 {
		return discSubTab{}, false
	}
	if i := slices.IndexFunc(st.tabs, func(t discSubTab) bool { return t.key == st.active }); i >= 0 {
		return st.tabs[i], true
	}
	return discSubTab{}, false
}

// discFilesShown 报告当前会话页是否正在展示该工作区的文件栏或打开的文件标签，用于驱动 filesTick 轮询。
func (a *app) discFilesShown(d *discDetail, w *workspace) bool {
	if d == nil || w == nil || w.Missing {
		return false
	}
	if a.disc.panel && (a.disc.rightTab == discRightFiles || a.disc.rightTab == discRightHistory || a.disc.rightTab == discRightSkills) {
		return true
	}
	st := a.discTabsFor(d.key)
	for _, sub := range st.tabs {
		if sub.termID == "" && sub.wsID == w.ID {
			return true
		}
	}
	return false
}

// discFixedTabRow 用于顶栏无关闭按钮的固定标签（主「对话」与存活 Agent 终端），左右内边距对称，
// 避免复用可关闭文件标签的右 4px 内边距导致文字贴边。
func discFixedTabRow(label string, active bool) ui.Element {
	c := ui.Current()
	row := ui.Row().Style(s.Height(sz(28)), s.Padding(0, 8), s.Gap(6), s.Radius(rControl), s.NoShrink(true), s.Align(s.Center)).Role(ui.RoleButton).Label(label)
	bg := s.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case active:
		bg = s.Palette.SurfacePressed
	case row.Hovered():
		bg = colors(c.Theme()).wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	return row.Background(row.AnimateColor("bg", bg, hover))
}

// discTopBar 渲染讨论/机器人详情页顶栏，与工作区 columnStrip 保持一致的高度、垂直居中与左右边距，
// 确保在工作区与机器人会话之间切换时顶栏标签与右侧面板按钮零跳动。
func (a *app) discTopBar(d *discDetail, discWS *workspace, roomKey string, rightReserve float32) {
	c := ui.Current()
	p, m := colors(c.Theme()), L()
	_, bandBg, _ := chromeColors(a.windowOwner().state.ThemeMaterial)
	useTabs := false
	if d != nil {
		st := a.discTabsFor(d.key)
		a.syncDiscLiveWorkerTabs(d, st)
		a.pruneDiscSubTabs(d.key, st)
		useTabs = isBotManagedDisc(d) || len(st.tabs) > 0
	}
	leftPad := 16 + a.barInset()
	if useTabs {
		leftPad = 8 + a.barInset()
	}
	// TODO(mygo 1.0): .Padding(leftPad) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Background(bandBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key("disc-top-bar").Style(s.Height(titleHeight()), s.NoShrink(true), s.Padding(0, iconBarPad(), 0, leftPad), s.Gap(8), s.Align(s.Center), s.Background(bandBg), s.BorderColor(p.line), s.BorderWidth(0, 0, hairline, 0)).DragWindow().Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d != nil {
			a.discTabBar(d, discWS, useTabs, rightReserve)
		} else {
			title, _, _ := a.discTabTitle(m, roomKey)
			titleText(title, fsTitle).Style(s.MaxLines(1), s.Shrink(1), s.MinWidth(0))
			ui.Spacer()
		}
	})
}

// discTabBar 渲染机器人/讨论会话页顶栏内容：
// 机器人会话有存活后台 worker 时自动把对应的 Agent 终端挂为顶栏 Tab，便于与主「对话」Tab 一键互切；
// 无存活 worker 且无打开文件时保持克制，不占多余终端标签位。
func (a *app) discTabBar(d *discDetail, discWS *workspace, useTabs bool, rightReserve float32) {
	m := L()
	st := a.discTabsFor(d.key)
	if !useTabs {
		a.discHeaderInfo(d)
		a.discHeaderActions(d, rightReserve)
		return
	}

	archived := d.info.Status == "archived"

	// 左侧横向标签条：主「对话」Tab（不可关闭）+ 存活 Agent 终端 Tab + 可关闭文件/Diff Tab
	ui.Row().Key("disc-tab-strip").Style(s.Grow(1), s.Shrink(1), s.Basis(0), s.MinWidth(0), s.Gap(4), s.Align(s.Center), s.Overflow(s.ClipX)).Children(func() {
		// 1. 主「对话」Tab（固定不可关闭，左右内边距对称）
		chatActive := st.active == ""
		// TODO(mygo 1.0): discFixedTabRow no longer takes a context: give the key to the element it makes with .Key
		chatRow := discFixedTabRow(d.info.Title, chatActive).Tooltip(d.info.Title)
		chatRow.Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if d.info.Lark {
				larkIcon(smallIcon(), m.BotsLarkDmBadge())
			} else if d.info.BotID != "" {
				if r := a.findGlobalRole(d.info.BotID); r != nil {
					a.roleAvatar(*r, smallIcon())
				} else {
					ui.Icon(iconDiscussion).Style(s.FontSize(smallIcon()), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
				}
			} else {
				ui.Icon(iconDiscussion).Style(s.FontSize(smallIcon()), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
			}
			label := ui.Text(cmp.Or(d.info.Title, m.DiscTabChat())).Style(s.FontSize(fsSmall), s.SingleLine(true), s.MaxWidth(180))
			tabText(label, chatActive)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if archived {
				ui.Icon(iconArchive).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
			} else if d.info.Questions > 0 {
				statusGlyph(agent.StatusWaiting, fsSmall)
			} else if d.info.Active > 0 {
				statusGlyph(agent.StatusWorking, fsSmall)
			}
		})
		// TODO(mygo 1.0): this handler changes a.disc.focusInput, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		chatRow.OnClick(func() {
			a.setDiscActiveTab(st, "")
			a.disc.focusInput = d.key
		})

		// 2. 存活 Agent 终端 Tab 与动态打开的文件/Diff Tab
		for _, sub := range st.tabs {
			active := st.active == sub.key
			if sub.termID != "" {
				a.discTerminalSubTab(d.key, st, sub, active)
			} else if w := a.workspace(sub.wsID); w != nil {
				a.discDocSubTab(d.key, w, st, sub, active)
			}
		}
	})

	// 右侧紧凑操作区：更多 + 与右上角固定开关互补的占位
	ui.Row().Key("disc-tab-actions").Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		a.discHeaderActions(d, rightReserve)
	})
}

func (a *app) discTerminalSubTab(roomKey string, st *discTabState, sub discSubTab, active bool) {
	c := ui.Current()
	t, m := c.Theme(), L()
	_, ti := a.findTerminal(sub.termID)
	running := ti != nil && ti.Running
	title := m.DiscOpenTerminal()
	agentName, status := "", ""
	if ti != nil {
		title = cmp.Or(strings.TrimSpace(ti.MemberName), strings.TrimSpace(ti.Agent), m.DiscOpenTerminal())
		agentName = ti.Agent
		status = a.sessionStatus(*ti)
	}
	var row ui.Element
	if running {
		// TODO(mygo 1.0): discFixedTabRow no longer takes a context: give the key to the element it makes with .Key
		row = discFixedTabRow(title, active).Tooltip(title)
	} else {
		// TODO(mygo 1.0): documentTabRow no longer takes a context: give the key to the element it makes with .Key
		row = documentTabRow(title, active).Tooltip(title)
	}
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered, closeClicked := row.Hovered(), false
	row.Children(func() {
		if agentName != "" {
			agentTile(agentName, smallIcon())
		} else {
			ui.Icon(iconTerminal).Style(s.FontSize(smallIcon()), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		}
		lbl := ui.Text(title).Style(s.FontSize(fsSmall), s.SingleLine(true), s.MaxWidth(150))
		tabText(lbl, active)
		if status == agent.StatusWaiting {
			statusGlyph(agent.StatusWaiting, fsSmall)
		} else if status == agent.StatusWorking {
			statusGlyph(agent.StatusWorking, fsSmall)
		}
		// 存活的会话 worker 终端作为与「对话」互切的固定入口不显示关闭叉，仅在已退出后允许手动关闭
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if !running {
			btn := ui.Box().Key("close").Style(s.Width(miniBox()), s.Height(miniBox()), s.Radius(rSmall), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).
				Role(ui.RoleButton).Label(m.CommonClose()).Tooltip(m.CommonClose())
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if btn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				btn.Background(s.Palette.SurfaceHover)
			}
			if hovered || active {
				btn.Children(func() { ui.Icon(iconClose).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted)) })
			}
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			closeClicked = btn.Clicked()
		}
	})
	// TODO(mygo 1.0): .MiddleClicked is not in 1.0: see docs/ui/migration.md
	if closeClicked || (!running && row.MiddleClicked()) {
		a.closeDiscSubTab(roomKey, sub.key)
		return
	}
	// TODO(mygo 1.0): this handler changes a.disc.focusTermID, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	row.OnClick(func() {
		a.setDiscActiveTab(st, sub.key)
		a.disc.focusTermID = sub.termID
	})
}

func (a *app) discDocSubTab(roomKey string, w *workspace, st *discTabState, sub discSubTab, active bool) {
	v := a.filesFor(w)
	doc := a.docByKey(w, sub.key)
	if doc == nil {
		return
	}
	tip := shortPath(doc.path)
	if doc.web != nil {
		tip = doc.web.url
	} else if doc.hist != nil {
		tip = doc.hist.tooltip()
	}
	// TODO(mygo 1.0): documentTab no longer takes a context: give the key to the element it makes with .Key
	row, closed := a.documentTab(doc, "", tip, active)
	if closed || row.MiddleClicked() {
		a.closeDiscSubTab(roomKey, sub.key)
		return
	}
	if doc.transient && row.DoubleClicked() {
		doc.transient = false
	}
	contextMenu(row, func(pm *popMenu) { a.docTabMenu(pm, v, doc) })
	if row.Clicked() {
		a.setDiscActiveTab(st, sub.key)
		v.cur = doc
		doc.focus = true
	}
}

// discSubTabBody 渲染会话内当前激活的终端或文件/Diff 标签正文。
func (a *app) discSubTabBody(d *discDetail, sub discSubTab) {
	c := ui.Current()
	t, m := c.Theme(), L()
	if sub.termID != "" {
		_, ti := a.findTerminal(sub.termID)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ti == nil || !ti.Running {
			ui.Column().Key("disc-term-gone-"+sub.termID).Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(8), s.Padding(24), s.Background(s.Palette.Background)).Children(func() {
				ui.Icon(iconTerminal).Style(s.FontSize(fsPage), s.TextColor(s.Palette.TextMuted))
				ui.Text(m.TermExited()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted))
				// TODO(mygo 1.0): this handler changes a.disc.focusInput, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
				pressable(compactButton(m.GroupChatOpen())).OnClick(func() {
					a.setDiscActiveTab(a.discTabsFor(d.key), "")
					a.disc.focusInput = d.key
				})
			})
			return
		}
		tv := a.discTermView(sub.termID)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if tv == nil || tv.term == nil {
			ui.Column().Key("disc-term-loading-"+sub.termID).Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Background(s.Palette.Background)).Children(func() {
				ui.Text(m.CommonLoading()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			})
			return
		}
		area := ui.Box().Key("disc-term-area-"+sub.termID).Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Background(s.Palette.Background))
		if normalizePaneDensity(a.windowOwner().state.PaneDensity) == paneDensityComfortable {
			// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
			area.Padding(8, 8, 6, 12)
		} else {
			// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
			area.Padding(6, 4, 2, 12)
		}
		tv.dir = tv.term.Dir()
		area.Children(func() {
			view := terminal.View(tv.term).Key("disc-term-"+tv.id).Style(s.Width(s.Fill), s.Height(s.Fill)).AutoFocus()
			if a.disc.focusTermID == sub.termID {
				a.disc.focusTermID = ""
				// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
				view.Focus()
			}
			if a.termCtxID == tv.id {
				readOnly, sel := false, ""
				if a.termCtx.open && tv.term != nil {
					readOnly, sel = tv.term.ReadOnly(), tv.term.Selection()
				}
				contextMenuAt(&a.termCtx, func(pm *popMenu) { a.termMenuSnapshot(m, pm, tv, tv.id, readOnly, sel) })
			}
			a.startingHint(tv, ti)
			a.termFindBar(tv, ti)
		})
		a.termDrop(area, tv, ti.Agent)
		a.linkCardView(area, tv.id)
		a.hoverPreviewView(area, tv.id)
		return
	}

	// 文件 / Diff 标签：直接复用 Posse 原生 docArea（完整编辑、Markdown 预览、Git Diff）
	w := a.workspace(sub.wsID)
	if w == nil {
		w = a.discWorkspaceObj(d)
	}
	if w == nil {
		a.filesEmpty()
		return
	}
	v := a.filesFor(w)
	doc := a.docByKey(w, sub.key)
	if doc == nil {
		a.filesEmpty()
		return
	}
	if doc.kind == docLoading && !doc.started {
		doc.started = true
		a.loadDoc(doc)
	}
	v.cur = doc
	a.docFocusPane = true
	box := ui.Column().Key("disc-doc-body-"+sub.key).Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.MinHeight(0), s.Background(s.Palette.Background)).Focusable()
	box.Children(func() {
		a.docArea(w, v, doc, box)
	})
	if doc.focus {
		doc.focus = false
		// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
		box.Focus()
	}
}

// discRightSidebar 是机器人/讨论会话复用的右侧停靠栏，
// 结构、顶栏高度、内边距、背景与图标页签顺序（会话 / 历史 / 文件 / 技能）与工作区 filesPanel 严格对齐。
func (a *app) discRightSidebar(d *discDetail, w *workspace, width, opacity float32, compact bool) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	_, bandBg, _ := chromeColors(a.windowOwner().state.ThemeMaterial)
	bg := bandBg
	if compact {
		// 窄屏叠层模式使用不透明底色，防止毛玻璃材质下透出底层顶栏与正文
		bg = p.band
	}
	// 没有关联工作区时只能展示「会话」详情页签
	if w == nil && a.disc.rightTab != discRightInfo {
		a.disc.rightTab = discRightInfo
	}
	var v *filesView
	if w != nil {
		v = a.filesFor(w)
	}

	// TODO(mygo 1.0): .Background(bg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Style(s.Width(width), s.Grow(1), s.MinHeight(0), s.Background(bg)).Children(func() {
		// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		head := ui.Row().Key("disc-right-tabs").Style(s.Height(titleHeight()), s.NoShrink(true), s.Padding(0, 16, 0, 12), s.Gap(4), s.Align(s.Center), s.BorderColor(p.line), s.BorderWidth(0, 0, hairline, 0)).DragWindow()
		head.Children(func() {
			tabs := ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Gap(4), s.Align(s.Center))
			if opacity < 1 {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				tabs.Style(ui.LiveOpacity(opacity))
			}
			tabs.Children(func() {
				tab := a.disc.rightTab
				if panelTab(iconDiscussion, m.DiscPanelInfoTab(), tab == discRightInfo) {
					a.disc.rightTab = discRightInfo
				}
				if w != nil {
					if panelTab(iconHistory, m.FilesPanelHistoryTab(), tab == discRightHistory) {
						a.disc.rightTab = discRightHistory
					}
					if panelTab(iconFile, m.FilesPanelFilesTab(), tab == discRightFiles) {
						a.disc.rightTab = discRightFiles
					}
					if panelTab(iconSkill, m.FilesPanelSkillsTab(), tab == discRightSkills) {
						a.disc.rightTab = discRightSkills
					}
				}
				ui.Spacer()
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if w != nil && tab == discRightFiles && v != nil && !w.Missing && v.side == sideFiles && !v.search.active() {
					wrap := ui.Box().Style(s.NoShrink(true))
					if !revealable(v, v.cur) {
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						wrap.Disabled(true).Style(ui.LiveOpacity(0.5))
					}
					wrap.Children(func() {
						// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
						iconButton(iconLocate, a.withKey(m.FilesRevealCurrent(), "revealFile")).OnClick(func() {
							a.revealCurrent(w)
						})
					})
					// TODO(mygo 1.0): this handler changes v.reveal, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
					iconButton(iconCollapse, m.FilesCollapseAll()).OnClick(func() {
						v.tree.CollapseAll()
						v.reveal = ""
						a.saveFilesState(v)
					})
				}
			})
			// 右侧栏开关按钮浮在右上角，留出等宽位置（与 filesPanel 对齐）
			ui.Box().Style(s.Width(buttonBox()), s.NoShrink(true))
		})

		body := ui.Column().Style(s.Grow(1), s.MinHeight(0))
		if opacity < 1 {
			// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
			body.Style(ui.LiveOpacity(opacity))
		}
		body.Children(func() {
			// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			switch a.disc.rightTab {
			case discRightFiles:
				if w == nil || w.Missing {
					ui.Text(m.FilesWorkspaceGone()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(12, 16))
					return
				}
				a.filesSide(w, v)
			case discRightHistory:
				if w != nil {
					a.recentList(w)
				}
			case discRightSkills:
				if w != nil && !w.Missing {
					a.skillsPanel(w)
				} else {
					ui.Text(m.FilesWorkspaceGone()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(12, 16))
				}
			default:
				a.discPanel(d, compact)
			}
		})
	})
}

// discActiveFilePath 供复用文件栏在会话页判断当前文件定位是否可用。
func (a *app) discActiveFileDoc(roomKey string) (*workspace, *fileDoc) {
	st := a.discTabsFor(roomKey)
	if st == nil || st.active == "" || strings.HasPrefix(st.active, discTermTabPrefix) {
		return nil, nil
	}
	i := slices.IndexFunc(st.tabs, func(t discSubTab) bool { return t.key == st.active })
	if i < 0 {
		return nil, nil
	}
	w := a.workspace(st.tabs[i].wsID)
	if w == nil {
		return nil, nil
	}
	return w, a.docByKey(w, st.tabs[i].key)
}
