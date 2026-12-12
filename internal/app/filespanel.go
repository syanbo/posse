package app

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 文件栏：主区域最右边的一栏，顶上分"历史"（当前项目的会话）和"文件"，文件下面再分文件树、检索、改动，照 Orca 的右侧栏。它停靠在那里、挤窄终端和编辑器，
// 不像"图片 / 技能与工具"那样浮在上面、点别处就收起：边看文件边编辑时要一直开着。
// 开关默认按项目记在 ui.json（在 A 项目打开，切到 B 项目不跟着打开），设置里可改成所有项目共用；宽度所有项目共用。
const (
	filesPanelDefault = 300
	filesPanelMin     = 220
	filesPanelMax     = 640
)

func (a *app) filesPanelWidth() float32 {
	w := a.state.FilesPanelWidth
	if w == 0 {
		w = filesPanelDefault
	}
	return min(max(w, filesPanelMin), filesPanelMax)
}

// filesPanelOpen 报告文件栏开着：共用时看共用的开关，否则看选中的工作区所在的项目。
func (a *app) filesPanelOpen() bool {
	if a.state.FilesPanelShared {
		return a.state.FilesPanelOn && a.panelProject() != ""
	}
	return a.state.FilesPanels[a.panelProject()]
}

// setFilesPanel 开关文件栏，变了才写 ui.json。
func (a *app) setFilesPanel(project string, open bool) {
	if !a.state.FilesPanelShared {
		a.setProjectPanel(&a.state.FilesPanels, project, open)
		return
	}
	if a.state.FilesPanelOn != open {
		a.state.FilesPanelOn = open
		a.saveState()
	}
}

// setFilesPanelShared 切换文件栏开关是否所有项目共用：当前项目的开关原样带过去，切换时界面不变。
func (a *app) setFilesPanelShared(shared bool) {
	if a.state.FilesPanelShared == shared {
		return
	}
	open := a.filesPanelOpen()
	a.state.FilesPanelShared = shared
	if shared {
		a.state.FilesPanelOn = open
	} else {
		a.state.FilesPanelOn = false
		if p := a.panelProject(); p != "" {
			if a.state.FilesPanels == nil {
				a.state.FilesPanels = map[string]bool{}
			}
			if open {
				a.state.FilesPanels[p] = true
			} else {
				delete(a.state.FilesPanels, p)
			}
		}
	}
	a.saveState()
}

// panelProject 是选中的工作区所在的项目：文件栏和日志浮层的开关按项目记。
func (a *app) panelProject() string {
	if w := a.workspace(a.selected); w != nil {
		return w.ProjectID
	}
	return ""
}

// setProjectPanel 记下项目的文件栏或日志浮层开没开，变了才写 ui.json。
func (a *app) setProjectPanel(m *map[string]bool, project string, open bool) {
	if project == "" || (*m)[project] == open {
		return
	}
	if open {
		if *m == nil {
			*m = map[string]bool{}
		}
		(*m)[project] = true
	} else {
		delete(*m, project)
	}
	a.saveState()
}

// snapPanels 在每帧开头调用：切到面板开关不一样的项目时，文件栏和日志浮层直接是那个项目的样子，
// 不播滑进滑出（只有点开关时才播）。这一帧别的动画也跟着跳到终点，所以开关一样时不调。
func (a *app) snapPanels() {
	c := ui.Current()
	now := panelSnap{a.panelProject(), a.filesPanelOpen(), a.logPanelOpen()}
	if now.project != a.lastPanels.project && (now.files != a.lastPanels.files || now.log != a.lastPanels.log) {
		c.DisableAnimations()
	}
	a.lastPanels = now
}

type panelSnap struct {
	project    string
	files, log bool
}

// migratePanels 在拿到工作区列表后调用：旧版不分项目的开关记到当前项目上，删掉的项目不再记着。
func (a *app) migratePanels() {
	if p := a.panelProject(); p != "" && (a.state.FilesPanel || a.state.LogPanel) {
		if a.state.FilesPanel {
			a.setProjectPanel(&a.state.FilesPanels, p, true)
		}
		if a.state.LogPanel {
			a.setProjectPanel(&a.state.LogPanels, p, true)
		}
		a.state.FilesPanel, a.state.LogPanel = false, false
		a.saveState()
	}
	pruned := false
	for _, m := range []map[string]bool{a.state.FilesPanels, a.state.LogPanels} {
		for id := range m {
			if !slices.ContainsFunc(a.projects, func(p project) bool { return p.ID == id }) {
				delete(m, id)
				pruned = true
			}
		}
	}
	if pruned {
		a.saveState()
	}
}

// openFilesPanel 打开工作区所在项目的文件栏并切到 side；若正处于机器人/讨论会话页，则直接打开该会话复用的右侧文件页签。
func (a *app) openFilesPanel(w *workspace, side int) *filesView {
	v := a.filesFor(w)
	v.side = side
	if isDiscKey(a.selected) {
		a.disc.rightTab = discRightFiles
		a.setDiscPanel(true)
		return v
	}
	a.setFilesPanelTab("")
	a.setFilesPanel(w.ProjectID, true)
	return v
}

// revealInFiles 打开文件栏的文件树，展开到 path 并选中它（链接卡片的"在文件栏中显示"）。
func (a *app) revealInFiles(w *workspace, path string) {
	v := a.openFilesPanel(w, sideFiles)
	a.clearSearch(v)
	a.loadDirs(v, v.tree.Reveal(path))
	v.reveal, v.revealCur, v.revealScroll = path, v.cur, true
}

// revealable 报告文件树能不能定位到 d：diff、日志和无文件树的临时预览不在树上，工作区外的文件也不在树上。
func revealable(v *filesView, d *fileDoc) bool {
	return v != nil && v.root != "" && v.tree != nil && d != nil && !d.virtual() && strings.HasPrefix(d.path, v.root+string(filepath.Separator))
}

// revealCurrent 在文件树里定位当前文件（⌥F1、文件栏顶栏和文件顶栏的准星）。
func (a *app) revealCurrent(w *workspace) {
	v := a.filesFor(w)
	if revealable(v, v.cur) {
		a.revealInFiles(w, v.cur.path)
		a.saveFilesState(v)
	}
}

// toggleFilesPanel 开着且就在 side 上时关掉，否则打开到 side（⇧⌘E、⇧⌘G）。
// ⇧⌘E 要的是文件树：正在检索时先清掉检索回到树，不关文件栏。
func (a *app) toggleFilesPanel(w *workspace, side int) {
	if w == nil {
		return
	}
	if w.ID == chatVirtualID {
		a.withRealWorkspace(appL(), w, func(cw *workspace) {
			a.toggleFilesPanel(cw, side)
		})
		return
	}
	v := a.filesFor(w)
	open := a.filesPanelOpen() && a.state.FilesPanelTab == "" && v.side == side
	if open && side == sideFiles && v.search.active() {
		a.clearSearch(v)
		return
	}
	if open {
		a.closeFilesPanel()
		return
	}
	a.openFilesPanel(w, side)
	if side == sideFiles {
		a.clearSearch(v)
	}
}

func (a *app) closeFilesPanel() {
	if v := a.files[a.selected]; v != nil {
		v.cancelGitReads()
	}
	a.setFilesPanel(a.panelProject(), false)
}

// filesShown 报告工作区的文件内容这一帧看不看得见：文件栏开着，选中了文件标签，或者别的格里显示着文件。
func (a *app) filesShown(w *workspace) bool {
	if w == nil {
		return false
	}
	if a.filesPanelOpen() || a.filesActive(w) {
		return true
	}
	if w.ID != a.selected {
		return false
	}
	for _, col := range a.cols {
		if isDocKey(col.active) {
			return true
		}
	}
	return false
}

// filesTick 是文件内容看得见时每帧的事：到点轮询磁盘和 git，清单过期就重列，当前文件还没读就读。
func (a *app) filesTick(w *workspace) {
	v := a.filesFor(w)
	if v.poll.due(filesPollEvery) {
		a.pollFiles(v)
	}
	a.pollRepos(v)
	a.refreshList(v, false, nil)
	a.reportListErr(v)
	if s := &v.search; s.active() && s.request.app != nil && !s.request.current() {
		a.startSearch(v, 0)
	}
	if d := v.cur; a.filesActive(w) && d != nil && d.kind == docLoading && !d.started {
		d.started = true
		a.loadDoc(d)
	}
}

// filesPanelButton 是开关文件栏的按钮：关着时在标签栏最右边，开着时在文件栏顶栏最右边，垫一层强调色淡底。
func (a *app) filesPanelButton(w *workspace) {
	c := ui.Current()
	// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
	b := iconButton(iconPanelRight, a.withKey(L().FilesPanelTitle(), "filesPanel"))
	if a.filesPanelOpen() {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		b.Background(colors(c.Theme()).tint)
	}
	b.OnClick(func() {
		if a.filesPanelOpen() {
			a.closeFilesPanel()
		} else if w.ID == chatVirtualID {
			a.withRealWorkspace(L(), w, func(cw *workspace) {
				a.setFilesPanel(cw.ProjectID, true)
			})
		} else {
			a.setFilesPanel(w.ProjectID, true)
		}
	})
}

// 文件栏顶上的页签（ui.json 的 filesPanelTab），空是"文件"。
const (
	tabHistory = "history"
	tabSkills  = "skills"
)

// setFilesPanelTab 切文件栏顶上的"历史""文件""技能"，变了才写 ui.json。
func (a *app) setFilesPanelTab(tab string) {
	if a.state.FilesPanelTab != tab {
		a.state.FilesPanelTab = tab
		a.saveState()
	}
}

// filesPanel 画文件栏：顶上和标签栏一样高，放"历史""文件""技能"三个图标页签和开关按钮；文件下面一行是文件、检索、改动。
// 左边缘拖动调宽。
func (a *app) filesPanel(w *workspace, opacity float32) {
	c := ui.Current()
	p := colors(c.Theme())
	_, bandBg, _ := chromeColors(a.windowOwner().state.ThemeMaterial)
	v := a.filesFor(w)
	// TODO(mygo 1.0): .Width(a.filesPanelWidth()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Background(bandBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	col := ui.Column().Style(style.Width(a.filesPanelWidth()), style.NoShrink(true), style.Background(bandBg)).Ref(&a.filesPanelRef)
	col.Children(func() {
		// 右边距和标签栏一样，开关按钮打开前后不挪位置；复用 col 的单层 bandBg 避免玻璃材质叠加。
		// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		head := ui.Row().Style(style.Height(titleHeight()), style.NoShrink(true), style.Padding(0, 16, 0, 12), style.Gap(4), style.Align(style.Center), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0)).DragWindow()
		head.Children(func() {
			tabs := ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Gap(4), style.Align(style.Center))
			if opacity < 1 {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				tabs.Style(ui.LiveOpacity(opacity))
			}
			tabs.Children(func() {
				tab := a.state.FilesPanelTab
				if panelTab(iconHistory, L().FilesPanelHistoryTab(), tab == tabHistory) {
					a.setFilesPanelTab(tabHistory)
				}
				if panelTab(iconFile, L().FilesPanelFilesTab(), tab == "") {
					a.setFilesPanelTab("")
				}
				if panelTab(iconSkill, L().FilesPanelSkillsTab(), tab == tabSkills) {
					a.setFilesPanelTab(tabSkills)
				}
				ui.Spacer()
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if tab == "" && !w.Missing && v.side == sideFiles && !v.search.active() {
					if a.remoteHost() {
						disabled := v.transfer != nil || !a.request().saveAllowed()
						wrap := ui.Box().Style(style.NoShrink(true)).Disabled(disabled)
						if disabled {
							// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
							wrap.Style(ui.LiveOpacity(0.5))
						}
						wrap.Children(func() {
							// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
							btn := iconButton(iconArrowUp, L().FilesUpload())
							if !disabled {
								menuButton(btn, func(m *popMenu) {
									if m.Item(L().FilesUpload()).Icon(iconFile).Chosen() {
										a.chooseUpload(L(), v, v.root)
									}
									if m.Item(L().FilesUploadFolder()).Icon(iconFolder).Chosen() {
										a.chooseUploadFolder(L(), v, v.root)
									}
								})
							}
						})
					}
					// 没有能定位的文件时置灰：外面包一层先禁用，按钮里的悬停才不亮
					wrap := ui.Box().Style(style.NoShrink(true))
					if !revealable(v, v.cur) {
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						wrap.Disabled(true).Style(ui.LiveOpacity(0.5))
					}
					wrap.Children(func() {
						// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
						iconButton(iconLocate, a.withKey(L().FilesRevealCurrent(), "revealFile")).OnClick(func() {
							a.revealCurrent(w)
						})
					})
					// TODO(mygo 1.0): this handler changes v.reveal, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
					iconButton(iconCollapse, L().FilesCollapseAll()).OnClick(func() {
						v.tree.CollapseAll()
						v.reveal = ""
						a.saveFilesState(v)
					})
				}
			})
			// 开关按钮浮在这里（见 main），留出它的位置
			ui.Box().Style(style.Width(buttonBox()), style.NoShrink(true))
		})
		body := ui.Column().Style(style.Grow(1), style.MinHeight(0))
		if opacity < 1 {
			// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
			body.Style(ui.LiveOpacity(opacity))
		}
		body.Children(func() {
			// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			switch {
			case a.state.FilesPanelTab == tabHistory:
				a.recentList(w)
			case a.state.FilesPanelTab == tabSkills && !w.Missing:
				a.skillsPanel(w)
			case w.Missing:
				ui.Text(L().FilesWorkspaceGone()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16))
			default:
				a.filesSide(w, v)
			}
		})
		if a.filesPanelOpen() && a.filesPanelShown >= 0.99 {
			a.filesPanelGrip()
		}
	})
}

// panelTab 是文件栏顶上的图标页签：选中的垫一层强调色淡底、图标用正文色。返回这一帧是否点了它。
func panelTab(icon *ui.SVG, label string, active bool) bool {
	c := ui.Current()
	t := c.Theme()
	b := ui.Box().Key("panel-tab-"+label).Style(style.Width(30), style.Height(28), style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Role(ui.RoleTab).Label(label).Tooltip(label).Checked(active)
	bg, fg := style.Transparent, style.Palette.TextMuted
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case active:
		bg, fg = colors(t).tint, style.Palette.Text
	case b.Hovered():
		bg, fg = style.Palette.SurfaceHover, style.Palette.Text
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(iconSize), style.TextColor(fg)) })
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	return b.Clicked() && !active
}

// filesSide 是文件栏"文件"页：上面一行分段切换文件、改动。文件页顶上是检索框，
// 框里有字时下面是检索结果，清空回到文件树。
func (a *app) filesSide(w *workspace, v *filesView) {
	ui.Row().Style(style.NoShrink(true), style.Padding(8, 12, 4, 12)).Children(func() {
		// 撑满栏宽：分段平分宽度，带计数的"改动"长一些的才放得下
		ui.Column().Style(style.Grow(1)).Children(func() {
			badges := []int{0, v.changeCount()}
			segmentedBadges(&v.side, L().FilesPanelTitle(), badges, L().FilesPanelFilesTab(), L().FilesPanelChangesTab())
		})
	})
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if v.transfer != nil {
		ui.Text(L().FilesTransferring(v.transfer.name)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 12))
	}
	if v.side == sideFiles {
		a.searchView(w, v)
	} else {
		a.changesView(w, v)
	}
}

// filesPanelGrip 是文件栏左边缘调宽的把手，松手才写 ui.json。
func (a *app) filesPanelGrip() {
	grip := ui.Box().Key("files-panel-grip").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(-3), style.Width(6), style.Cursor(style.CursorResizeEW))
	// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
	if dx, _, held := grip.Dragged(); held {
		a.state.FilesPanelWidth = min(max(a.filesPanelWidth()-dx, filesPanelMin), filesPanelMax)
		a.resizingPanel = true
	} else if a.resizingPanel {
		a.resizingPanel = false
		a.saveState()
	}
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if grip.Hovered() || a.resizingPanel {
		accent := style.Palette.Accent
		grip.Draw(func(pt *ui.Painter, r ui.Rect) {
			pt.Fill(ui.Rect{X: r.X + r.W/2 - 1, Y: r.Y, W: 2, H: r.H}, accent, 0)
		})
	}
}

type rightPanelDrag struct {
	start, width, grabX float32
}

func (a *app) rightPanelGrip(drag *rightPanelDrag, width, maxWidth float32, preferred *float32) {
	grip := ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(width-splitGripWidth/2), style.Width(splitGripWidth), style.Cursor(style.CursorResizeEW)).KeepFocus()
	// TODO(mygo 1.0): HandleInput is gone: use OnPointer, OnPointerMove, OnKey, OnScroll and OnTouch
	grip.HandleInput(func(ev ui.InputEvent) bool {
		if ev.Button != 0 {
			return false
		}
		// TODO(mygo 1.0): this ui.InputKind is gone: use OnPointer (ui.PointerEvent), OnPointerMove, OnKey (ui.KeyEvent), OnScroll, OnPinch and OnTouch
		switch ev.Kind {
		case ui.InputPointerDown:
			*drag = rightPanelDrag{start: width, width: width, grabX: ev.X}
		case ui.InputPointerMove, ui.InputPointerUp:
			if drag.start == 0 {
				return false
			}
			// 把手会跟着栏移动；用当前画出的宽度和最初抓住的位置算，松手前的最后一段也算进去。
			drag.width = min(max(width+drag.grabX-ev.X, filesPanelMin), maxWidth)
			if ev.Kind == ui.InputPointerUp {
				if drag.width != drag.start {
					*preferred = drag.width
					a.saveState()
				}
				*drag = rightPanelDrag{}
			}
		default:
			return false
		}
		return true
	})
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if grip.Hovered() || drag.start != 0 {
		accent := style.Palette.Accent
		grip.Draw(func(pt *ui.Painter, r ui.Rect) {
			pt.Fill(ui.Rect{X: r.X + r.W/2 - focusRing, Y: r.Y, W: 2 * focusRing, H: r.H}, accent, 0)
		})
	}
}
