package app

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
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

// discTabState 维护单条会话内打开的附加标签、当前激活标签与分屏状态。
type discTabState struct {
	tabs   []discSubTab
	active string // "" = 主「对话」标签；否则对应某个 discSubTab.key
	split  bool   // true = 左「对话」+ 右「当前附加标签」并排分屏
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

// discLiveWorker 返回当前会话里正在运行（或最近存活）的一个后台 worker 终端及其状态，供顶栏快捷打开终端。
func (a *app) discLiveWorker(d *discDetail) (wsID, termID, status string) {
	if d == nil {
		return "", "", ""
	}
	for _, m := range activeMembers(d) {
		if m.Worker == "" || d.live[m.Worker] == "gone" {
			continue
		}
		w, ti := a.findTerminal(m.Worker)
		if ti == nil || !ti.Running {
			continue
		}
		st := a.sessionStatus(*ti)
		if wsID == "" || statusRank(st) > statusRank(status) {
			wsID = w.ID
			termID = ti.ID
			status = st
		}
	}
	return wsID, termID, status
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
	st.active = key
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
	st.active = dKey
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
			st.split = false
		}
	}
	if len(st.tabs) == 0 {
		st.split = false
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
			st.split = false
		}
	}
	if len(st.tabs) == 0 {
		st.split = false
	}
}

// activeDiscSubTab 返回当前激活的附加标签（当处于纯对话模式且未分屏时 ok=false）。
func (a *app) activeDiscSubTab(st *discTabState) (discSubTab, bool) {
	if st == nil || len(st.tabs) == 0 {
		return discSubTab{}, false
	}
	if st.active != "" {
		if i := slices.IndexFunc(st.tabs, func(t discSubTab) bool { return t.key == st.active }); i >= 0 {
			return st.tabs[i], true
		}
	}
	if st.split {
		return st.tabs[len(st.tabs)-1], true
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

// discTabBar 渲染机器人/讨论会话页的顶部栏：
// 当处于机器人会话或已打开终端/文件附加标签时，使用与项目工作区统一风格的标签条（固定主「对话」Tab + 可关闭终端/文件 Tab）；
// 无附加标签的旧多人群聊继续沿用原 discHeaderInfo，兼容既有标题栏布局测试。
func (a *app) discTabBar(c *ui.Context, d *discDetail, discWS *workspace) {
	m := L(c)
	st := a.discTabsFor(d.key)
	a.pruneDiscSubTabs(d.key, st)
	useTabs := d.info.BotID != "" || len(st.tabs) > 0
	if !useTabs {
		a.discHeaderInfo(c, d)
		a.discHeaderActions(c, d)
		return
	}

	t, p := c.Theme(), colors(c.Theme())
	archived := d.info.Status == "archived"

	// 左侧横向标签条：主「对话」Tab（不可关闭）+ 终端/文件可关闭 Tab + 快捷打开终端入口
	ui.Row(c.Key("disc-tab-strip")).Grow(1).Shrink(1).Basis(0).MinWidth(0).Gap(4).AlignItems(ui.Center).ClipX().Children(func() {
		// 1. 主「对话」Tab（固定不可关闭）
		chatActive := st.active == "" || st.split
		chatRow := documentTabRow(c.Key("disc-tab-chat"), d.info.Title, chatActive).Tooltip(d.info.Title)
		chatRow.Children(func() {
			if d.info.Lark {
				larkIcon(c, smallIcon(), m.BotsLarkDmBadge())
			} else if d.info.BotID != "" {
				if r := a.findGlobalRole(d.info.BotID); r != nil {
					a.roleAvatar(c, *r, smallIcon())
				} else {
					ui.Icon(c, iconDiscussion).FontSize(smallIcon()).TextColor(t.TextMuted).Shrink(0)
				}
			} else {
				ui.Icon(c, iconDiscussion).FontSize(smallIcon()).TextColor(t.TextMuted).Shrink(0)
			}
			label := ui.Text(c, cmp.Or(d.info.Title, m.DiscTabChat())).FontSize(fsSmall).SingleLine().MaxWidth(180)
			tabText(c, label, chatActive)
			if archived {
				ui.Icon(c, iconArchive).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
			} else if d.info.Questions > 0 {
				statusGlyph(c, agent.StatusWaiting, fsSmall)
			} else if d.info.Active > 0 {
				statusGlyph(c, agent.StatusWorking, fsSmall)
			}
		})
		if chatRow.Clicked() {
			st.active = ""
			a.disc.focusInput = d.key
		}

		// 2. 动态附加的可关闭 Tab（终端 / 文件 / Diff）
		for _, sub := range st.tabs {
			active := st.active == sub.key
			if sub.termID != "" {
				a.discTerminalSubTab(c, d.key, st, sub, active)
			} else if w := a.workspace(sub.wsID); w != nil {
				a.discDocSubTab(c, d.key, w, st, sub, active)
			}
		}

		// 3. 若当前会话已有存活的后台 worker 且尚未打开对应的终端 Tab，展示紧凑快捷按钮
		if liveWS, liveTermID, liveStatus := a.discLiveWorker(d); liveTermID != "" {
			termKey := discTermTabKey(liveTermID)
			if !slices.ContainsFunc(st.tabs, func(x discSubTab) bool { return x.key == termKey }) {
				btn := ui.Row(c.Key("disc-quick-term")).Height(sz(26)).Padding(0, 6).Gap(4).Radius(rSmall).
					AlignItems(ui.Center).Shrink(0).Role(ui.RoleButton).Label(m.DiscOpenTerminal()).Tooltip(m.DiscOpenTerminal()).Focusable()
				bg := ui.Transparent
				if btn.Hovered() {
					bg = p.wash
				}
				btn.Background(btn.AnimateColor("bg", bg, hover))
				pressable(btn)
				btn.Children(func() {
					ui.Icon(c, iconTerminal).FontSize(smallIcon()).TextColor(t.TextMuted).Shrink(0)
					if liveStatus == agent.StatusWaiting {
						statusGlyph(c, agent.StatusWaiting, fsSmall)
					}
				})
				if btn.Clicked() {
					a.openDiscTabTerm(d.key, liveWS, liveTermID)
				}
			}
		}
	})

	// 右侧紧凑操作区：分屏对照 + 更多 + 右侧栏开关（切换工作项目与新建并行会话收进「更多」和侧栏）
	ui.Row(c.Key("disc-tab-actions")).Gap(6).AlignItems(ui.Center).Shrink(0).Children(func() {
		// 有附加 Tab 时提供一键分屏开关（左：对话 | 右：终端/文件）
		if len(st.tabs) > 0 {
			tip := m.DiscSplitToggle()
			if st.split {
				tip = m.DiscSplitClose()
			}
			if toggleIconButtonSized(c, "disc-split", iconSplitRight, tip, st.split, buttonBox(), smallIcon(), rControl) {
				st.split = !st.split
				if st.split && st.active == "" && len(st.tabs) > 0 {
					st.active = st.tabs[len(st.tabs)-1].key
				}
			}
		}

		a.discHeaderActions(c, d)
	})
}

func (a *app) discTerminalSubTab(c *ui.Context, roomKey string, st *discTabState, sub discSubTab, active bool) {
	t, m := c.Theme(), L(c)
	_, ti := a.findTerminal(sub.termID)
	title := m.DiscOpenTerminal()
	agentName, status := "", ""
	if ti != nil {
		title = cmp.Or(strings.TrimSpace(ti.MemberName), strings.TrimSpace(ti.Agent), m.DiscOpenTerminal())
		agentName = ti.Agent
		status = a.sessionStatus(*ti)
	}
	row := documentTabRow(c.Key("disc-sub-"+sub.key), title, active).Tooltip(title)
	hovered, closeClicked := row.Hovered(), false
	row.Children(func() {
		if agentName != "" {
			agentTile(c, agentName, smallIcon())
		} else {
			ui.Icon(c, iconTerminal).FontSize(smallIcon()).TextColor(t.TextMuted).Shrink(0)
		}
		lbl := ui.Text(c, title).FontSize(fsSmall).SingleLine().MaxWidth(150)
		tabText(c, lbl, active)
		if status == agent.StatusWaiting {
			statusGlyph(c, agent.StatusWaiting, fsSmall)
		} else if status == agent.StatusWorking {
			statusGlyph(c, agent.StatusWorking, fsSmall)
		}
		btn := ui.Box(c.Key("close")).Size(miniBox(), miniBox()).Radius(rSmall).Center().Shrink(0).
			Role(ui.RoleButton).Label(m.CommonClose()).Tooltip(m.CommonClose())
		if btn.Hovered() {
			btn.Background(t.SurfaceHover)
		}
		if hovered || active {
			btn.Children(func() { ui.Icon(c, iconClose).FontSize(fsSmall).TextColor(t.TextMuted) })
		}
		closeClicked = btn.Clicked()
	})
	if closeClicked || row.MiddleClicked() {
		a.closeDiscSubTab(roomKey, sub.key)
		return
	}
	if row.Clicked() {
		st.active = sub.key
		a.disc.focusTermID = sub.termID
	}
}

func (a *app) discDocSubTab(c *ui.Context, roomKey string, w *workspace, st *discTabState, sub discSubTab, active bool) {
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
	row, closed := a.documentTab(c.Key("disc-doc-"+sub.key), doc, "", tip, active)
	if closed || row.MiddleClicked() {
		a.closeDiscSubTab(roomKey, sub.key)
		return
	}
	if doc.transient && row.DoubleClicked() {
		doc.transient = false
	}
	contextMenu(c, row, func(pm *popMenu) { a.docTabMenu(c, pm, v, doc) })
	if row.Clicked() {
		st.active = sub.key
		v.cur = doc
		doc.focus = true
	}
}

// discSubTabBody 渲染会话内当前激活的终端或文件/Diff 标签正文。
func (a *app) discSubTabBody(c *ui.Context, d *discDetail, sub discSubTab) {
	t, m := c.Theme(), L(c)
	if sub.termID != "" {
		_, ti := a.findTerminal(sub.termID)
		if ti == nil || !ti.Running {
			ui.Column(c.Key("disc-term-gone-" + sub.termID)).Grow(1).Center().Gap(8).Padding(24).Background(t.Background).Children(func() {
				ui.Icon(c, iconTerminal).FontSize(fsPage).TextColor(t.TextMuted)
				ui.Text(c, m.TermExited()).FontSize(fsBody).TextColor(t.TextMuted)
			})
			return
		}
		tv := a.discTermView(sub.termID)
		if tv == nil || tv.term == nil {
			ui.Column(c.Key("disc-term-loading-" + sub.termID)).Grow(1).Center().Background(t.Background).Children(func() {
				ui.Text(c, m.CommonLoading()).FontSize(fsSmall).TextColor(t.TextMuted)
			})
			return
		}
		area := ui.Box(c.Key("disc-term-area-" + sub.termID)).Grow(1).MinWidth(0).MinHeight(0).Background(t.Background)
		if normalizePaneDensity(a.windowOwner().state.PaneDensity) == paneDensityComfortable {
			area.Padding(8, 8, 6, 12)
		} else {
			area.Padding(6, 4, 2, 12)
		}
		tv.dir = tv.term.Dir()
		area.Children(func() {
			view := terminal.View(c.Key("disc-term-"+tv.id), tv.term).Fill().AutoFocus()
			if a.disc.focusTermID == sub.termID {
				a.disc.focusTermID = ""
				view.Focus()
			}
			if a.termCtxID == tv.id {
				readOnly, sel := false, ""
				if a.termCtx.open && tv.term != nil {
					readOnly, sel = tv.term.ReadOnly(), tv.term.Selection()
				}
				contextMenuAt(c, &a.termCtx, func(pm *popMenu) { a.termMenuSnapshot(m, pm, tv, tv.id, readOnly, sel) })
			}
			a.startingHint(c, tv, ti)
			a.termFindBar(c, tv, ti)
		})
		a.termDrop(c, area, tv, ti.Agent)
		a.linkCardView(c, area, tv.id)
		a.hoverPreviewView(c, area, tv.id)
		return
	}

	// 文件 / Diff 标签：直接复用 Posse 原生 docArea（完整编辑、Markdown 预览、Git Diff）
	w := a.workspace(sub.wsID)
	if w == nil {
		w = a.discWorkspaceObj(d)
	}
	if w == nil {
		a.filesEmpty(c)
		return
	}
	v := a.filesFor(w)
	doc := a.docByKey(w, sub.key)
	if doc == nil {
		a.filesEmpty(c)
		return
	}
	if doc.kind == docLoading && !doc.started {
		doc.started = true
		a.loadDoc(doc)
	}
	v.cur = doc
	a.docFocusPane = true
	box := ui.Column(c.Key("disc-doc-body-" + sub.key)).Grow(1).Shrink(1).MinWidth(0).MinHeight(0).Background(t.Background).Focusable()
	box.Children(func() {
		a.docArea(c, w, v, doc, box)
	})
	if doc.focus {
		doc.focus = false
		box.Focus()
	}
}

// discRightSidebar 是机器人/讨论会话复用的右侧停靠栏：
// 顶部以与工作区文件栏一致的图标页签切换「会话详情 / 文件（含检索与改动） / 历史 / 技能」。
func (a *app) discRightSidebar(c *ui.Context, d *discDetail, w *workspace, compact bool) {
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	// 没有关联工作区时只能展示「会话」详情页签
	if w == nil && a.disc.rightTab != discRightInfo {
		a.disc.rightTab = discRightInfo
	}
	var v *filesView
	if w != nil {
		v = a.filesFor(w)
	}

	// 顶部页签条（仅在关联了工作区时呈现「会话 | 文件 | 历史 | 技能」切换；无工作区时保持清爽原样）
	if w != nil {
		ui.Row(c.Key("disc-right-tabs")).Height(sz(38)).Shrink(0).Padding(0, 8, 0, 8).Gap(4).AlignItems(ui.Center).
			BorderWidth(0, 0, hairline, 0).BorderColor(p.line).Children(func() {
			tab := a.disc.rightTab
			if panelTab(c, iconDiscussion, m.DiscPanelInfoTab(), tab == discRightInfo) {
				a.disc.rightTab = discRightInfo
			}
			if panelTab(c, iconFile, m.FilesPanelFilesTab(), tab == discRightFiles) {
				a.disc.rightTab = discRightFiles
			}
			if panelTab(c, iconHistory, m.FilesPanelHistoryTab(), tab == discRightHistory) {
				a.disc.rightTab = discRightHistory
			}
			if panelTab(c, iconSkill, m.FilesPanelSkillsTab(), tab == discRightSkills) {
				a.disc.rightTab = discRightSkills
			}
			ui.Spacer(c)
			if tab == discRightFiles && v != nil && !w.Missing && v.side == sideFiles && !v.search.active() {
				wrap := ui.Box(c).Shrink(0)
				if !revealable(v, v.cur) {
					wrap.Disabled(true).Opacity(0.5)
				}
				wrap.Children(func() {
					if iconButton(c.Key("disc-tree-locate"), iconLocate, a.withKey(m.FilesRevealCurrent(), "revealFile")).Clicked() {
						a.revealCurrent(w)
					}
				})
				if iconButton(c.Key("disc-tree-collapse"), iconCollapse, m.FilesCollapseAll()).Clicked() {
					v.tree.CollapseAll()
					v.reveal = ""
					a.saveFilesState(v)
				}
			}
			if compact && iconButtonSized(c.Key("disc-right-close"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
				a.setDiscPanel(false)
			}
		})
	}

	switch a.disc.rightTab {
	case discRightFiles:
		if w == nil || w.Missing {
			ui.Text(c, m.FilesWorkspaceGone()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 16)
			return
		}
		a.filesSide(c, w, v)
	case discRightHistory:
		if w != nil {
			a.recentList(c, w)
		}
	case discRightSkills:
		if w != nil && !w.Missing {
			a.skillsPanel(c, w)
		} else {
			ui.Text(c, m.FilesWorkspaceGone()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 16)
		}
	default:
		// 已有顶部页签条时，compact 关闭按钮已放在顶部页签条右侧，避免重复渲染两个关闭按钮
		a.discPanel(c, d, compact && w == nil)
	}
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
