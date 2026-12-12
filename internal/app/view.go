package app

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/media"
	"posse/locales"
)

func (a *app) build() {
	c := ui.Current()
	a.frameSeq++
	a.runPending()
	owner := a.windowOwner()
	c.SetTheme(posseTheme(c.Theme().Dark))
	curShade := map[bool]int32{false: 1, true: 2}[c.Theme().Dark]
	a.shade.Store(curShade)
	prevOwnerShade := owner.shade.Swap(curShade)
	if prevOwnerShade != curShade {
		owner.syncWindowMaterial()
		if prevOwnerShade != 0 && owner.state.ThemeSyncClaude && !owner.themePreviewing() {
			owner.syncClaudeThemeAsync(false)
		}
	}
	// TODO(mygo 1.0): c.Vibrancy() returns a ui.Reader[bool] in 1.0: read it with Get in a binding to follow it
	if c.Vibrancy() && normalizeThemeMaterial(owner.state.ThemeMaterial) != themeMaterialSolid {
		c.Root().Style(style.Background(style.Transparent))
	}
	// 文字输入框、编辑器这些 mygo 自己的菜单也由 Posse 自绘（sysMenuView）
	// TODO(mygo 1.0): c.PresentMenus is not in 1.0's *ui.Context
	c.PresentMenus(a.presentMenu)
	for _, t := range a.toasts {
		c.AddToast(t)
	}
	a.toasts = nil
	a.snapPanels()
	sideBg, _, canvasBg := chromeColors(owner.state.ThemeMaterial)
	board := a.selected == taskBoardID
	if !board {
		a.setWantedSchedule("")
	}
	if a.activeDiscKey() == "" {
		a.setWantedDisc("", 0)
	}
	a.setHistoryVisible(a.selected == historyBoardID)
	a.setSkillsVisible(a.selected == skillsBoardID)
	if a.selected == rolesBoardID || a.selected == mobileBoardID {
		a.closeBoard()
	}
	if a.loaded && a.selected != chatVirtualID && a.selected != previewBoardID && !isDiscKey(a.selected) && a.selected != a.state.Selected {
		a.state.Selected = a.selected
		a.saveState()
	}
	w := a.workspace(a.selected)
	if w != nil && a.remoteHost() {
		// 首次读取失败时还没有分支按钮，仍需约下一帧才能重试。
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(gitPollEvery)
	}
	if w != nil && w.ID != chatVirtualID {
		a.lastWS = w.ID
		if a.state.LastWorkspace != w.ID {
			a.state.LastWorkspace = w.ID
			a.saveState()
		}
	}
	a.cols, a.split, a.pane = a.cols[:0], false, 0
	if a.parkedPreview.termID != "" && (w == nil || a.parkedPreview.wsID != w.ID) {
		a.clearParkedPreview()
	}
	if a.selected == previewBoardID && a.preview != nil && len(a.preview.docs) > 0 {
		if a.pressed("nextTab") {
			a.stepPreviewTab(1)
		}
		if a.pressed("prevTab") {
			a.stepPreviewTab(-1)
		}
		keys := []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
		for _, kc := range a.keysFor("selectTab") {
			for i, k := range keys {
				// TODO(mygo 1.0): c.Shortcut is gone: use ui.Shortcut(mods, key, func() { … })
				if i < len(a.preview.docs) && a.keyRec == nil && c.Shortcut(kc.mods, k) {
					a.preview.cur = a.preview.docs[i]
					a.preview.cur.focus = true
				}
			}
		}
	} else if w != nil {
		a.syncColumns(w)
	}
	cur := a.currentTerminal(w)
	ids := a.paneIDs(cur)
	if a.previewingParked(w) != nil {
		// 预览休眠会话所在格暂停后台终端接入，避免顺带拉起默认 lost 终端或白占内核。
		if pi := a.parkedPreviewCol(w); pi >= 0 && pi < maxColumns {
			ids[pi] = ""
		}
	}
	a.ensurePanes(ids)
	a.flushPendingWebPaste()
	// 拖着的分隔线上一帧没画（那一层收起、变了样、切走）：松手的那一帧不会再画它，拖的状态在这里放掉
	if (strings.HasPrefix(a.resizingSplit, "split") || a.splitDbl != "") && !a.gripDrawn {
		a.resizingSplit, a.splitGrab, a.splitDbl = "", 0, ""
		if a.splitDirty {
			a.splitDirty = false
			a.saveState()
		}
	}
	a.gripDrawn = false
	if a.resizingStash && !a.stashGripDrawn {
		a.resizingStash = false
		a.saveState()
	}
	a.stashGripDrawn = false

	a.shortcuts(w, cur)
	if a.loaded && !a.remoteHost() {
		a.ensureRolesLoaded()
		if wait := a.rolesRetryWait(); wait > 0 {
			// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
			c.After(wait)
		}
	}
	// 看不见的文件内容放掉文件清单，再显示时重列；快速打开要用清单
	for id, v := range a.files {
		if v.remote {
			for _, g := range v.repos.list {
				if g.baseTrack != nil {
					g.baseTrack.drawn = false
				}
			}
			for _, d := range v.docs {
				if d.diff != nil && d.diff.worktreeBase != nil {
					d.diff.drawn = false
				}
				if d.comp != nil {
					d.comp.drawn = false
				}
				if d.blame != nil {
					d.blame.drawn = false
				}
			}
		}
		if (w == nil || id != w.ID) && v.repos.request.app != nil {
			v.cancelGitReads()
		}
		if w == nil || id != w.ID || !a.filesShown(w) && !(a.quick.open && a.quick.ws == id) {
			v.list = nil
		}
	}
	a.dirtyCount.Store(int32(len(a.dirtyDocs())))

	a.imagesDrawn = false
	if a.pluginDev.docked != nil {
		a.pluginDev.docked.drawn = false
	}
	root := ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch))
	// 收起、展开时侧栏外槽按弹簧进度连续缩宽，主区域实时跟随填满或让位；
	// 动画进行中冻结可见终端的 PTY 尺寸，落定后一次性提交，避免反复按新列数重排。
	// 有没有模块侧栏各用一路动画：在没有侧栏的页面和工作区之间切换时换了一路，直接到位不滑动，
	// 只有点开关收起、展开才滑。
	open, slide := float32(1), "sidebar"
	if !a.hasContextSidebar() {
		open, slide = 0, "sidebar-none"
	} else if a.state.SidebarHidden {
		open = 0
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	rawSide := root.AnimateTo(slide, open, panelSlideAnim)
	sideProgress := panelSlideProgress(rawSide)
	a.sidebarShown = sideProgress
	// TODO(mygo 1.0): animations keyed on an element are gone: Jump, Velocity and Settled are methods of the *ui.Animated made once (see docs/ui/migration.md#animation)
	a.sidebarAnimating = a.hasContextSidebar() && !root.Settled(slide)
	a.filesPanelAnimating, a.filesPanelSlotW = false, 0
	sideFullW := a.sidebarWidth() + 1
	if a.hasContextSidebar() {
		a.sidebarSlotW = panelSlotWidth(sideFullW, sideProgress)
	} else {
		a.sidebarSlotW = 0
	}
	root.Children(func() {
		a.navigation()
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if a.sidebarSlot() {
			// TODO(mygo 1.0): .Width(a.sidebarSlotW) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Width(a.sidebarSlotW), style.NoShrink(true), style.Overflow(style.Clip)).Children(func() {
				// 内层左对齐锁定完整宽度，竖分隔线贴在外槽右缘，收起时文字保持在左缘淡出而不被先推出视野。
				// 外槽不重复铺底，避免玻璃材质下双层半透明叠加发灰。
				// TODO(mygo 1.0): .Width(a.sidebarWidth()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Background(sideBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(0), style.Width(a.sidebarWidth()), style.Background(sideBg)).Children(func() {
					a.sidebarWithOpacity(sideProgress)
				})
				if a.sidebarSlotW > 0 {
					vline().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(0))
				}
			})
		}
		// 只占剩下的宽度：标签多了也不撑出窗口（右边停靠的文件栏要完整显示）。
		// 外层列不铺 canvasBg，避免底栏 statusBar 与工作区顶栏/留白框在玻璃材质下发生双层半透明叠加。
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			// 分支按钮只在工作区的主界面显示，分支弹窗也只在那里画
			var bw *workspace
			isMainWorkspace := !board && a.selected != historyBoardID && !isDiscKey(a.selected) &&
				a.selected != rolesBoardID && a.selected != skillsBoardID && a.selected != previewBoardID
			contentCol := ui.Column().Style(style.Grow(1), style.MinHeight(0))
			if !isMainWorkspace {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				contentCol.Background(canvasBg)
			}
			contentCol.Children(func() {
				switch {
				case board:
					a.scheduleBoard()
				case a.selected == historyBoardID:
					a.historyBoard()
				case isDiscKey(a.selected):
					a.groupChatPage(discRoomKey(a.selected))
				case a.selected == skillsBoardID:
					a.skillsBoard()
				case a.selected == previewBoardID:
					a.previewBoard()
				default:
					if a.remoteLandingCard(w) {
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						contentCol.Background(canvasBg)
					} else {
						a.main(w, cur)
						bw = w
					}
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if !a.sidebarSlot() {
				// TODO(mygo 1.0): .Background(canvasBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Style(style.AlignSelf(style.Start), style.MaxWidth(sidebarMax()), style.NoShrink(true), style.Background(canvasBg)).Children(func() {
					a.sidebarNotices()
				})
			}
			a.statusBar(bw)
		})
		a.pluginSurfaceDock()
		// 最后画，压在分隔线和主区域上面，才接得到分隔线两侧的拖动；动画途中不挂载避免误触
		if a.hasContextSidebar() && !a.state.SidebarHidden && a.sidebarShown >= 0.99 {
			a.sidebarGrip()
		}
		a.pluginSurfaceGrip()
	})
	// 应用名固定在红绿灯右边，不跟着侧栏滑动；侧栏开关始终由同一浮层绘制，
	// 展开时贴在侧栏顶栏最右端，收起时随侧栏左移并在应用名右侧自然停驻，全程无闪现跳变。
	// TODO(mygo 1.0): .Left(c.TitleBar().Left + titleGap) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Left(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Height(titleHeight()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Left(c.TitleBar().Left+titleGap), style.Height(titleHeight()), style.Gap(appNameGap), style.Align(style.Center)).Children(func() {
		// TODO(mygo 1.0): .Width(appNameWidth()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		name := titleText(appName(), fsBody).Style(style.Width(appNameWidth()), style.NoShrink(true))
		if a.state.SidebarHidden || !a.workspaceModule() || a.state.SidebarGroup == sidebarByStatus || !a.scratchPinned() {
			a.chatPickerView(name)
		}
	})
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if a.hasContextSidebar() {
		xClosed := c.TitleBar().Left + titleGap + appNameWidth() + appNameGap
		xBtn := max(xClosed, navigationWidth()+a.sidebarSlotW-1-iconBarPad()-buttonBox())
		// TODO(mygo 1.0): .Left(xBtn) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Left(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Height(titleHeight()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Left(xBtn), style.Height(titleHeight()), style.Padding(0, 0, hairline, 0), style.Align(style.Center)).Children(func() {
			a.sidebarButton()
		})
	}
	if a.chatPicker != nil && a.selected != a.chatPicker.openedSelected {
		a.chatPicker = nil
	}
	for _, v := range a.files {
		if v.remote {
			for _, g := range v.repos.list {
				if g.baseTrack != nil && !g.baseTrack.drawn {
					g.cancelTargetBase()
				}
			}
			for _, d := range v.docs {
				if d.diff != nil && d.diff.worktreeBase != nil && !d.diff.drawn {
					d.diff.cancelWorktreeDiff()
				}
				if d.comp != nil && !d.comp.drawn {
					d.comp.cancelTargetCompare()
				}
				if d.blame != nil && !d.blame.drawn {
					d.blame.cancelTargetBlame()
				}
			}
		}
	}
	// 图片面板这一帧没画（收起了、换到别的页面或普通终端）就放掉位图
	if !a.imagesDrawn && a.images.term != "" {
		a.closeImages()
	}
	if a.pluginDev.docked != nil && !a.pluginDev.docked.drawn {
		a.closeDockedPluginSurface()
	}
	a.newWorkspaceDialog()
	a.historyResumeDialog()
	a.scheduleDialog()
	a.newDiscussionDialog()
	a.editDiscussionDialog()
	a.memberDialog()
	a.roleMultiPickerDialog()
	a.joinDialog()
	a.inviteDialog()
	a.quickDialog()
	a.themePickerDialog(themePickerHostMain)
	a.defDialog()
	a.pushDialog()
	a.promptDialog()
	a.unsavedDialog()
	a.rollbackDialog()
	a.discImageDialog()
	a.confirmDialog()
	a.tracesDialog()
	a.skillChangeDialog()
	a.skillInstallDialog()
	a.skillRunDialog()
	a.skillNewDialog()
	a.projectIconDialog()
	a.sysMenuView()
	a.targetDirectoryDialog()
	a.hostDialog()
	a.sshAuthDialog()
	a.pluginDeviceDialogs()
	a.pauseHiddenVideos()
	if owner := a.windowOwner(); owner != nil {
		// TODO(mygo 1.0): c.ModalOpen is not in 1.0's *ui.Context
		modalOpen := c.ModalOpen()
		owner.webModalOpen = modalOpen
		webActive := a.currentWebDoc() != nil && !modalOpen
		if owner.webMenuActive != webActive {
			owner.webMenuActive = webActive
			owner.refreshMenu()
		}
	}
}

func (a *app) shortcuts(w *workspace, cur *terminalInfo) {
	c := ui.Current()
	if a.screenSaverBlocking() {
		return
	}
	// 离开设置窗口的快捷键分类就不再录了，免得快捷键一直不认
	if owner := a.windowOwner(); owner.keyRec != nil && (!owner.settingsOpen() || owner.settingsRoute() != settingsRouteKeys) {
		owner.keyRec = nil
	}
	if a.windowOwner().ssIsDarwin() && a.pressed("screenSaver") {
		a.windowOwner().handleScreenSaverHotkey()
		return
	}
	if a.pressed("switchTheme") {
		a.windowOwner().openThemePicker(themePickerHostMain)
		return
	}
	if a.pressed("newTerminal") {
		if a.selected == previewBoardID && a.preview != nil && len(a.preview.docs) > 0 {
			if a.pressed("nextTab") {
				a.stepPreviewTab(1)
			}
			if a.pressed("prevTab") {
				a.stepPreviewTab(-1)
			}
			keys := []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
			for _, kc := range a.keysFor("selectTab") {
				for i, k := range keys {
					// TODO(mygo 1.0): c.Shortcut is gone: use ui.Shortcut(mods, key, func() { … })
					if i < len(a.preview.docs) && a.keyRec == nil && c.Shortcut(kc.mods, k) {
						a.preview.cur = a.preview.docs[i]
						a.preview.cur.focus = true
					}
				}
			}
		} else if w != nil {
			a.startTerminal(w.ID, "")
		} else if a.selected == chatVirtualID && a.loaded && a.request().canWrite() && a.chatPath() != "" {
			a.startTerminal(chatVirtualID, "")
		}
	}
	if a.pressed("newWeb") && w != nil {
		a.openNewWeb(w)
	}
	if a.request().canWrite() && a.pressed("newChat") {
		a.openChat(L(), true)
	}
	// 双击 ⇧（设置里打开）：mygo 数着单独连按两下修饰键的次数，这一帧比上次多了就是又按了一次。
	// 每帧都把计数读掉，开不了（没有工作区、别的对话框开着）时这一下作废，不留到之后
	// TODO(mygo 1.0): c.DoubleTap is not in 1.0's *ui.Context
	if mods, n := c.DoubleTap(); n != a.doubleTaps {
		a.doubleTaps = n
		// TODO(mygo 1.0): c.ModalOpen is not in 1.0's *ui.Context
		if a.state.DoubleShift && mods == ui.Shift && w != nil && !a.quick.open && a.keyRec == nil && !c.ModalOpen() {
			a.openQuick(w, quickAll)
		}
	}
	if a.selected == previewBoardID && a.preview != nil && len(a.preview.docs) > 0 {
		if a.pressed("nextTab") {
			a.stepPreviewTab(1)
		}
		if a.pressed("prevTab") {
			a.stepPreviewTab(-1)
		}
		keys := []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
		for _, kc := range a.keysFor("selectTab") {
			for i, k := range keys {
				if i < len(a.preview.docs) && a.keyRec == nil && c.Shortcut(kc.mods, k) {
					a.preview.cur = a.preview.docs[i]
					a.preview.cur.focus = true
				}
			}
		}
	} else if w != nil {
		if a.pressed("quickOpen") {
			a.openQuick(w, quickFiles)
		}
		if a.pressed("searchEverywhere") {
			a.openQuick(w, quickAll)
		}
		if a.pressed("findAction") {
			a.openQuick(w, quickActions)
		}
		if a.pressed("searchFiles") {
			// 照 WebStorm：焦点在文件树上、选中的是目录时只搜这个目录，别处按下搜整个工作区
			dir := ""
			if w.ID != chatVirtualID {
				v := a.filesFor(w)
				// TODO(mygo 1.0): c.FocusWithin(h) is gone: el.FocusWithin() in a binding, on the ui.Element itself
				if a.filesPanelOpen() && c.FocusWithin(v.treeRef) && v.treeSelected() != "" && v.treeSelDir {
					dir = v.treeSel
				}
			}
			a.withRealWorkspace(L(), w, func(rw *workspace) {
				a.searchIn(rw, dir)
			})
		}
		// 窗口的快捷键先于焦点拿到按键。⌘L 照旧开关文件栏（编辑器的"选中整行"让出），
		// ⇧⌘G 在任意可见分栏格的编辑器有焦点，或 Markdown 预览、Annotate、终端开着查找栏时让给它们的"查找上一个"
		editing := a.paneFindActive(w)
		if a.pressed("filesPanel") {
			if a.filesPanelOpen() {
				a.closeFilesPanel()
			} else {
				a.withRealWorkspace(L(), w, func(rw *workspace) {
					a.openFilesPanel(rw, a.filesFor(rw).side)
				})
			}
		}
		a.termFindKeys()
		if !editing && a.pressed("changes") {
			a.toggleFilesPanel(w, sideChanges)
		}
		// ⌘K 在终端里是清屏（termKey），焦点在文件、文件栏上时才是提交；不注册快捷键，终端才收得到这个键
		commitKey := a.filesShown(w) && a.filesFor(w).git.repo != "" && (a.filesActive(w) || c.FocusWithin(a.filesPanelRef))
		if commitKey && a.pressed("commit") {
			a.openFilesPanel(w, sideChanges).ch.focusMsg = true
		}
		// ⌥⌘Z：焦点在改动页时批量回滚（编辑器、diff 里是回滚当前这一处，见 gitShortcuts）
		if a.filesPanelOpen() && a.filesFor(w).side == sideChanges && c.FocusWithin(a.filesPanelRef) && a.pressed("rollback") {
			a.openRollback(a.filesFor(w))
		}
		if a.gitBranch(w) != "" && a.pressed("push") {
			a.openPush(L(), w)
		}
		if a.gitBranch(w) != "" && a.pressed("newBranch") {
			a.askNewBranch(L(), w, a.filesFor(w), "")
		}
		if a.pressed("fileTree") {
			a.toggleFilesPanel(w, sideFiles)
		}
		if a.pressed("revealFile") {
			a.revealCurrent(w)
		}
	}
	if a.filesActive(w) {
		a.gitShortcuts(w, a.filesFor(w))
	}
	if fv := a.activeFilesView(w); fv != nil && fv.cur != nil {
		if a.pressed("save") {
			a.saveDoc(L(), fv.cur, nil)
		}
		if isJSON(fv.cur.path) && a.pressed("formatJSON") {
			a.formatJSON(L(), fv.cur)
		}
	}
	// 打包的 app 里 ⌘W 先被菜单拿走（installMenu），菜单只记下来，到这里和快捷键一样在有对话框时不动
	if a.menuCloseTab {
		a.menuCloseTab = false
		if !c.ModalOpen() {
			a.closeTab(L())
			// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
			c.AnimationFrame()
		}
	}
	if isDiscKey(a.selected) && a.pressed("filesPanel") {
		a.setDiscPanel(!a.disc.panel)
	}
	if a.pressed("closeTab") {
		a.closeTab(L())
		c.AnimationFrame()
	}
	// ⌃- 回到跳走之前的位置、⌃⇧- 再往前（和 VS Code 一样；⌘[ 是编辑器的减少缩进）
	if w != nil && a.pressed("jumpBack") {
		a.jumpBack(w)
	}
	if w != nil && a.pressed("jumpForward") {
		a.jumpForward(w)
	}
	if a.request().canWrite() && a.pressed("newWorkspace") {
		a.openNewWorkspace()
	}
	if a.pressed("toggleSidebar") {
		a.toggleSidebar()
	}
	if a.views != nil && a.pressed("switchHost") {
		a.openHostMenu()
	}
	if w != nil && a.gitBranch(w) != "" && a.pressed("gitLog") {
		a.toggleLogPanel(w)
	}
	switch {
	case a.pressed("zoomIn"):
		a.zoomActiveView(w, 1)
	case a.pressed("zoomOut"):
		a.zoomActiveView(w, -1)
	case a.pressed("zoomReset"):
		a.zoomActiveView(w, 0)
	}
	if a.selected == previewBoardID && a.preview != nil && len(a.preview.docs) > 0 {
		if a.pressed("nextTab") {
			a.stepPreviewTab(1)
		}
		if a.pressed("prevTab") {
			a.stepPreviewTab(-1)
		}
		keys := []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
		for _, kc := range a.keysFor("selectTab") {
			for i, k := range keys {
				if i < len(a.preview.docs) && a.keyRec == nil && c.Shortcut(kc.mods, k) {
					a.preview.cur = a.preview.docs[i]
					a.preview.cur.focus = true
				}
			}
		}
	} else if w != nil {
		if a.pressed("nextTab") {
			a.stepTab(w, 1)
		}
		if a.pressed("prevTab") {
			a.stepTab(w, -1)
		}
		// selectTab 表里只登记了 ⌘1，修饰键照它、数字键 1…9 依次对应焦点格里的第几个标签（兼容终端、文件与群聊 Tab）
		keys := []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
		tabList := a.tabKeys(w)
		if a.pane >= 0 && a.pane < len(a.cols) && len(a.cols[a.pane].tabs) > 0 {
			tabList = a.cols[a.pane].tabs
		}
		for _, kc := range a.keysFor("selectTab") {
			for i, k := range keys {
				if i < len(tabList) && a.keyRec == nil && c.Shortcut(kc.mods, k) {
					prev := a.currentKey(w)
					if a.parkedPreviewCol(w) == a.pane {
						a.clearParkedPreview()
					}
					a.selectKey(w, tabList[i], true)
					a.rememberTabReturn(w, tabList[i], prev)
				}
			}
		}
	}
}

// 图片和视频按比例缩放，网页标签按页缩放，其他内容调整当前阅读器使用的字号。step 为零时恢复默认值。
func (a *app) zoomActiveView(w *workspace, step float32) {
	if owner := a.windowOwner(); owner != nil && owner.webModalOpen {
		return
	}
	if wd := a.currentWebDoc(); wd != nil {
		a.stepWebZoom(wd, step)
		return
	}
	if img := a.frontImage(w); img != nil {
		if step == 0 {
			img.setZoom(0, 0, 0)
		} else {
			img.zoomStep(step > 0)
		}
		return
	}
	if a.skillFileActive() {
		if d := a.skills.reader.doc; d != nil && (d.kind == docImage || d.kind == docVideo) {
			if step == 0 {
				d.setZoom(0, 0, 0)
			} else {
				d.zoomStep(step > 0)
			}
			return
		}
	}
	size, def, setSize := a.fontSize, float32(defaultFontSize), a.setFontSize
	if a.activeFilesView(w) != nil || a.skillFileActive() || a.selected == historyBoardID && a.history.detail != nil || a.parkedPreviewFocused(w) && a.parkedPreview.detail != nil {
		size, def, setSize = a.editorSize, defaultEditorFontSize, a.setEditorFontSize
	}
	if step == 0 {
		setSize(def)
	} else {
		setSize(size + step)
	}
}

// isBoard 报告选中的是不是定时任务、历史、技能或临时预览这几个不属于工作区的页面。
func isBoard(id string) bool {
	return id == taskBoardID || id == historyBoardID || id == skillsBoardID || id == previewBoardID
}

// closeBoard 关掉当前的定时任务、历史、群聊或临时预览页，回到上次看的工作区，放掉页面读进来的内容；
// 再打开时重新读。
func (a *app) closeBoard() {
	switch a.selected {
	case historyBoardID:
		a.releaseHistory()
	case taskBoardID:
		a.sched.detail, a.sched.sel, a.sched.home, a.sched.scroll = nil, "", false, ""
		a.setWantedSchedule("")
	case skillsBoardID:
		a.releaseSkills()
	}
	wasGroupChat := isDiscKey(a.selected)
	if wasGroupChat {
		a.setWantedDisc("", 0)
	}
	if a.moduleOwner(workspacesBoardID) != a {
		a.openWorkspaces()
		return
	}
	next := a.lastWS
	if a.workspace(next) == nil && a.workspace(a.state.LastWorkspace) != nil {
		next = a.state.LastWorkspace
	}
	if a.workspace(next) == nil {
		next = ""
		if len(a.workspaces) > 0 {
			next = a.workspaces[0].ID
		}
	}
	a.selected, a.revealSel = next, true
	if wasGroupChat && next != "" {
		a.focusTerm = true
	}
}

// closeBoardButton 是页面顶栏最右边的关闭按钮。
func (a *app) closeBoardButton() {
	// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
	iconButton(iconClose, a.withKey(L().CommonClose(), "closeTab")).OnClick(func() {
		a.closeBoard()
	})
}

func (a *app) sidebarWidth() float32 {
	w := a.state.SidebarWidth
	if w == 0 {
		w = sidebarDefault()
	}
	return min(max(w, sidebarMin()), sidebarMax())
}

func (a *app) toggleSidebar() {
	a.state.SidebarHidden = !a.state.SidebarHidden
	a.saveState()
}

// sidebarButton 是收起、展开侧栏的开关。
func (a *app) sidebarButton() {
	label := a.withKey(L().SidebarHide(), "toggleSidebar")
	if a.state.SidebarHidden {
		label = a.withKey(L().SidebarShow(), "toggleSidebar")
	}
	// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
	iconButton(iconPanelLeft, label).OnClick(func() {
		a.toggleSidebar()
	})
}

// panelSlideAnim 驱动侧栏与右侧停靠面板的物理弹簧收放：
// 中途反向保留瞬时速度，系统开启减少动态效果时由 mygo 自动瞬切。
var panelSlideAnim = ui.Animation{
	Spring: ui.SpringOptions{
		Duration:  320 * time.Millisecond,
		Bounce:    0.1,
		Precision: 0.005,
	},
}

// panelSlideProgress 将弹簧进度夹紧到 [0, 1]，防止欠阻尼微回弹产生负宽或溢宽。
func panelSlideProgress(raw float32) float32 {
	return min(max(raw, 0), 1)
}

// panelSlotWidth 返回动画中侧栏或停靠面板当前占用的整数宽度。
func panelSlotWidth(full, progress float32) float32 {
	if progress <= 0 {
		return 0
	}
	if progress >= 1 {
		return full
	}
	return float32(math.Round(float64(full * progress)))
}

// paneResizeDeferred 报告主区域两侧停靠面板是否正处于宽度连续滑移的中间态；
// 收起进入最后收尾像素（<=8px）时提前解除冻结，避免终端右侧多等收尾留白。
func (a *app) paneResizeDeferred() bool {
	const settleMargin = 8
	sideFull := a.sidebarWidth() + 1
	sideMoving := a.hasContextSidebar() && a.sidebarAnimating && a.sidebarSlotW > 0 && a.sidebarSlotW < sideFull
	if sideMoving && a.state.SidebarHidden && a.sidebarSlotW <= settleMargin {
		sideMoving = false
	}
	filesFull := a.filesPanelWidth() + 1
	filesMoving := a.filesPanelAnimating && a.filesPanelSlotW > 0 && a.filesPanelSlotW < filesFull
	if filesMoving && !a.filesPanelOpen() && a.filesPanelSlotW <= settleMargin {
		filesMoving = false
	}
	return sideMoving || filesMoving
}

// sidebarSlot 报告侧栏占不占位置：展开着，或者收起动画还没完全合上。
func (a *app) sidebarSlot() bool {
	return a.hasContextSidebar() && (!a.state.SidebarHidden || a.sidebarSlotW > 0)
}

// 红绿灯右边的应用名占的宽度（跟着界面字号），和应用名加侧栏开关一共占的宽度。
const (
	titleGap   = 18 // 红绿灯到应用名
	appNameGap = 12 // 应用名到侧栏开关
)

// appName 是包的显示名：PosseDev 是"Posse Dev"，和日常的窗口分得清。不在 .app 里运行时是 Posse。
var appName = sync.OnceValue(func() string {
	if n := mygo.App.Name(); strings.HasPrefix(n, "Posse") {
		return n
	}
	return "Posse"
})

// windowClientLabel 返回当前桌面窗口上报给服务端的主机标识（多电脑共享同一终端时用于区分谁占着尺寸）。
var windowClientLabel = sync.OnceValue(func() string {
	if h, err := os.Hostname(); err == nil {
		h = strings.TrimSpace(strings.TrimSuffix(h, ".local"))
		if h != "" {
			// 按 UTF-8 rune 边界截断到不超过 64 字节，避免截断中文主机名导致乱码。
			if len(h) > 64 {
				cut := 0
				for i := range h {
					if i > 64 {
						break
					}
					cut = i
				}
				if cut > 0 {
					h = h[:cut]
				}
			}
			return h
		}
	}
	return appName()
})

// appNameWidth 至少照"Posse"留 46，名字更长（Posse Dev）时按实际宽度。名字不变，按字号记下量过的宽度。
func appNameWidth() float32 {
	c := ui.Current()
	key := [2]float32{fsBody, float32(fwBold)}
	w, ok := appNameWidths[key]
	if !ok {
		// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
		w, _ = c.MeasureText(0, ui.Span{Text: appName(), Style: style.Of(style.FontSize(fsBody), style.FontWeight(style.Weight(fwBold)))})
		appNameWidths[key] = w
	}
	return max(sz(46), w)
}

// appNameWidths 只在界面线程读写。
var appNameWidths = map[[2]float32]float32{}

// barInset 是主区域顶栏左边需要避让红绿灯、应用名和侧栏开关的连续宽度：
// 侧栏滑移途中按当前槽宽无缝互补，避免收起末帧或展开首帧跳动。
func (a *app) barInset() float32 {
	c := ui.Current()
	lead := appNameWidth()
	if a.hasContextSidebar() {
		lead += appNameGap + buttonBox()
	}
	chromeRight := c.TitleBar().Left + titleGap + lead
	return max(0, chromeRight-(navigationWidth()+a.sidebarSlotW))
}

// sidebarGrip 是侧栏右边缘的拖动条，松手才写 ui.json。
func (a *app) sidebarGrip() {
	// TODO(mygo 1.0): .Left(navigationWidth() + a.sidebarWidth() - 2) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Left(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	grip := ui.Box().Key("sidebar-grip").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(navigationWidth()+a.sidebarWidth()-2), style.Width(6), style.Cursor(style.CursorResizeEW))
	// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
	if dx, _, held := grip.Dragged(); held {
		a.state.SidebarWidth = min(max(a.sidebarWidth()+dx, sidebarMin()), sidebarMax())
		a.resizingSide = true
	} else if a.resizingSide {
		a.resizingSide = false
		a.saveState()
	}
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if grip.Hovered() || a.resizingSide {
		accent := style.Palette.Accent
		grip.Draw(func(pt *ui.Painter, r ui.Rect) {
			pt.Fill(ui.Rect{X: r.X + r.W/2 - 1, Y: r.Y, W: 2, H: r.H}, accent, 0)
		})
	}
}

// titleHeight 是顶栏高度：隐藏标题栏后，红绿灯按钮叠在侧栏顶部。
func titleHeight() float32 { c := ui.Current(); return max(c.TitleBar().Height, 40) }

// --- 侧栏

func (a *app) sidebar() {
	a.sidebarWithOpacity(1)
}

func (a *app) sidebarWithOpacity(opacity float32) {
	c := ui.Current()
	t := c.Theme()
	// 顶栏只负责铺底色、画底线和拖窗口；应用名和侧栏开关由顶部浮层统一连续定位。
	// TODO(mygo 1.0): .Height(titleHeight()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Style(style.Height(titleHeight()), style.NoShrink(true), style.Align(style.Center), style.BorderColor(colors(t).line), style.BorderWidth(0, 0, hairline, 0)).DragWindow()

	body := ui.Column().Style(style.Grow(1), style.MinHeight(0))
	if opacity < 1 {
		// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
		body.Style(ui.LiveOpacity(opacity))
	}
	body.Children(func() {
		a.navOrder, a.navCur = a.navOrder[:0], -1
		defer a.sidebarNotices()
		switch a.selected {
		case taskBoardID:
			a.scheduleSidebar()
			return
		case historyBoardID:
			a.historySidebar()
			return
		case skillsBoardID:
			a.skillsSidebar()
			return
		}
		a.sidebarGroupSwitch()
		nav := ui.ScrollView().Style(style.Grow(1)).Focusable().Label(L().SidebarWorkspaces())
		a.projectDrop(nav)
		nav.Children(func() {
			ui.Column().Style(style.Padding(0, navEnd, 12, trafficLightX-navPad), style.Gap(2)).Children(func() {
				if a.state.SidebarGroup == sidebarByStatus {
					if a.groupChatsSidebar() {
						hline().Style(style.Margin(4, 0, 4, navPad))
					}
					a.runningList()
					return
				}
				hasScratch := a.scratchItem()
				hasGroupChats := a.groupChatsSidebar()
				hasTopGroup := hasScratch || hasGroupChats
				// 要定位的工作区所在的项目
				reveal := ""
				if w := a.workspace(a.selected); a.revealSel && w != nil {
					reveal = w.ProjectID
				}
				// 遍历拷贝：拖放排序会在这一帧里改 a.projects
				a.navProjects = append(a.navProjects[:0], a.projects...)
				hasProject := false
				for _, p := range a.navProjects {
					if ws := a.byProject[p.ID]; len(ws) > 0 && !a.chatOnly(ws) {
						if hasTopGroup && !hasProject {
							hline().Style(style.Margin(4, 0, 4, navPad))
						}
						hasProject = true
						a.projectItem(p, ws, reveal == p.ID)
					}
				}
			})
		})
		a.sidebarKeys(nav)
	})
}

// 侧栏列表共用焦点路由，方向键只在当前列表的可见行之间移动。
func (a *app) sidebarKeys(nav ui.Element) {
	if n := len(a.navOrder); n > 0 {
		i, to := a.navCur, -1
		// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
		switch {
		case nav.Shortcut(0, ui.KeyDown):
			to = min(i+1, n-1)
		case nav.Shortcut(0, ui.KeyUp):
			to = max(i-1, 0)
		}
		if to >= 0 {
			if a.navOrder[to].ws == taskBoardID {
				a.showScheduleHome()
			}
			a.selected = a.navOrder[to].ws
			if term := a.navOrder[to].term; term != "" {
				if _, ti := a.findTerminal(term); ti != nil && ti.Parked {
					a.previewParked(a.selected, *ti)
				} else {
					a.clearParkedPreview()
					a.activeTerm[a.selected] = term
				}
			} else {
				a.clearParkedPreview()
			}
		}
	}
}

func (a *app) sectionOpenPtr(id string) *bool {
	if a.sectionsOpen == nil {
		a.sectionsOpen = map[string]*bool{}
	}
	if open := a.sectionsOpen[id]; open != nil {
		return open
	}
	v := !slices.Contains(a.state.CollapsedSections, id)
	a.sectionsOpen[id] = &v
	return &v
}

func (a *app) setSectionOpen(id string, open bool) {
	ptr := a.sectionOpenPtr(id)
	changed := *ptr != open
	*ptr = open
	idx := slices.Index(a.state.CollapsedSections, id)
	if !open && idx < 0 {
		a.state.CollapsedSections = append(a.state.CollapsedSections, id)
		changed = true
	} else if open && idx >= 0 {
		a.state.CollapsedSections = slices.Delete(a.state.CollapsedSections, idx, idx+1)
		changed = true
	}
	if changed {
		a.saveState()
	}
}

func (a *app) groupChatsOpenPtr() *bool {
	if a.groupChatsOpen == nil {
		v := !a.state.GroupChatsCollapsed
		a.groupChatsOpen = &v
	}
	return a.groupChatsOpen
}

func (a *app) setGroupChatsOpen(open bool) {
	ptr := a.groupChatsOpenPtr()
	changed := *ptr != open
	*ptr = open
	if a.state.GroupChatsCollapsed != !open {
		a.state.GroupChatsCollapsed = !open
		changed = true
	}
	if changed {
		a.saveState()
	}
}

func (a *app) keepCollapsedOnReveal() bool {
	return a.revealKeepWS != "" && a.revealKeepWS == a.selected
}

// projectItem 是侧栏里的一个项目。只有主工作区时项目行就是它，agent 会话缩进在下面；
// 有其他工作区时多一层：项目标题行下面是各工作区（主工作区单独占一行），会话再缩进在各自工作区下面。
// 收起时项目行汇总所有终端的状态，等你处理也看得到。reveal 表示要定位的工作区在这个项目里。
func (a *app) projectItem(p project, ws []workspace, reveal bool) {
	c := ui.Current()
	head := ws[0]
	open := a.sectionOpenPtr(p.ID)
	nested := len(ws) > 1
	// 要定位的行在收起的项目里时先展开；启动恢复滚动时尊重用户保存的收起状态，不强制展开
	if reveal && a.revealSel && !*open && !a.keepCollapsedOnReveal() && (nested || a.selectedSession(a.workspace(a.selected)) != "") {
		a.setSectionOpen(p.ID, true)
	}
	group := ui.Column().Key(p.ID).Style(style.Gap(2), style.NoShrink(true))
	// 展开收起时子项的高度跟着动画伸缩（箭头同时转），收起动画走完才不画
	target := float32(0)
	if *open {
		target = 1
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	shown := group.AnimateTo("open", target, ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
	group.Children(func() {
		if !nested {
			sessions := sidebarSessions(head.Terminals)
			discToggled := false
			var toggle func()
			if len(sessions) > 0 {
				toggle = func() {
					before := *open
					navDisclosure(open, L().SidebarShowSessions(len(sessions)), L().SidebarHideSessions(len(sessions)))
					if *open != before {
						discToggled = true
						a.setSectionOpen(p.ID, *open)
					}
				}
			}
			// 单击项目行就展开；已经选中并展开时再单击收起（当前看群聊 Tab 时点项目行切回工作区，不误折叠）
			wasSelected := a.selected == head.ID && a.activeDiscKey() == ""
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if row := a.sidebarItem(head, p.Name, false, !*open, toggle); row.Clicked() && !discToggled && len(sessions) > 0 {
				a.setSectionOpen(p.ID, !*open || !wasSelected)
			}
			collapsible(shown, func() { a.workspaceSessionRows(head, sessions, nil) })
			return
		}
		a.projectHeader(p, ws, open, reveal)
		collapsible(shown, func() {
			links := &remoteLinks{handles: a.linkHandleMap()}
			list := ui.Column().Style(style.Gap(2), style.Padding(0, 0, 0, navIndent))
			list.Children(func() {
				for _, w := range ws {
					label := cmp.Or(w.Shown, w.Name)
					if w.Kind == "main" {
						label = L().SidebarMainWorkspace()
					}
					a.sidebarItem(w, label, true, false, nil)
					a.workspaceSessionRows(w, sidebarSessions(w.Terminals), links)
				}
			})
			if len(links.order) > 0 {
				h := links.handle("list:" + p.ID)
				// TODO(mygo 1.0): Bind is gone: keep the element with .Ref(&el)
				list.Bind(h)
				color := colors(c.Theme()).guide
				list.DrawOver(func(p *ui.Painter, r ui.Rect) { links.draw(p, r, *h, color) })
			}
		})
	})
	a.reorderable(group, p.ID)
}

// collapsible 按展开的进度 shown（0 到 1）画 fn：完全展开时照常排，动画中裁到自然高度乘进度并跟着淡入淡出，
// 收起后不画。自然高度取上一帧量到的，刚开始展开的第一帧还没量过，高度为 0，正好是动画的起点。
func collapsible(shown float32, fn func()) {
	if shown <= 0.001 {
		return
	}
	wrap := ui.Column().Key("collapsible").Style(style.NoShrink(true), style.Overflow(style.Clip))
	var inner ui.Element
	wrap.Children(func() {
		inner = ui.Column().Style(style.NoShrink(true), style.Gap(2))
		inner.Children(fn)
	})
	if shown < 0.999 {
		// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
		wrap.Height(inner.Bounds().H * shown).Style(ui.LiveOpacity(shown))
	}
}

// navIndent 是侧栏下一层相对上一层的缩进。
const navIndent = 24

// statusSlot 是会话行左边的状态槽，占一层缩进的宽度。状态图形对着上一层行首图标的中线，
// 图标调到最大时放不下，就贴着槽的右边。
func statusSlot(glyph func()) ui.Element {
	// TODO(mygo 1.0): .Padding(statusSlotLeft()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	return ui.Row().Style(style.Width(navIndent), style.Padding(0, 0, 0, statusSlotLeft()), style.Align(style.Center), style.NoShrink(true)).Children(glyph)
}

// statusSlotLeft 是状态图形在状态槽里离左边的距离。
func statusSlotLeft() float32 { return min(navPad+(iconSize-smallIcon())/2, navIndent-smallIcon()) }

// trafficLightX 是红绿灯红点的左边缘。
const trafficLightX = 16

// iconBarPad 是顶栏、底栏两头放图标按钮时的内边距：按钮自带 (buttonBox-iconSize)/2 的留白，
// 加起来图标离窗口和侧栏的边 trafficLightX，和红点、侧栏行首图标一样。
func iconBarPad() float32 { return trafficLightX - (buttonBox()-iconSize)/2 }

// navPad 是侧栏行左右的内边距，两边一样；列表左边留 trafficLightX-navPad，顶层行首图标的左边缘和红点对齐。
const navPad = 10

// navEnd 是侧栏列表右边的内边距，比左边宽：选中行的底色离滚动条远一点。
const navEnd = 12

// projectHeader 是有多个工作区的项目的标题行：只管展开收起，不选中工作区；收起时汇总所有工作区的终端。
func (a *app) projectHeader(p project, ws []workspace, open *bool, reveal bool) {
	running, status := 0, ""
	for i := range ws {
		r, s := a.terminalSummary(ws[i].Terminals)
		running += r
		if statusRank(s) > statusRank(status) {
			status = s
		}
	}
	discToggled := false
	trailing := func() {
		if !*open {
			summaryTrailing(running, status)
		}
		before := *open
		navDisclosure(open, L().SidebarShowWorkspaces(len(ws)), L().SidebarHideWorkspaces(len(ws)))
		if *open != before {
			discToggled = true
			a.setSectionOpen(p.ID, *open)
		}
	}
	icon := func() { a.projectGlyph(p.ID, a.projIcons[p.ID], a.projectDefaultIcon(p.ID)) }
	sub := shortPath(ws[0].Path)
	if a.state.ProjectMetaHidden {
		sub = ""
	}
	row := a.navRowAt("head", false, icon, a.projectTitle(L(), p), sub, "", trailing)
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	if row.Clicked() && !discToggled {
		a.setSectionOpen(p.ID, !*open)
	}
	if reveal && a.revealSel && a.keepCollapsedOnReveal() && !*open {
		// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
		row.ScrollIntoView()
		a.revealSel, a.revealKeepWS = false, ""
	}
	if a.isChat(ws[0].ID) {
		w0 := ws[0]
		a.chatContextMenu(row, &w0, a.request().canWrite())
	} else {
		contextMenu(row, func(m *popMenu) { a.workspaceMenu(m, ws[0]) })
	}
}

// navDisclosure 是侧栏行尾的展开箭头：行尾的内容离行边 navPad、行离列表边 navEnd，箭头要再往右挪一点，
// 才和顶栏、底栏的图标在一条线上。
func navDisclosure(open *bool, expand, collapse string) {
	shift := navEnd + navPad + miniBox()/2 - sideIconCenter()
	// TODO(mygo 1.0): .Margin(-shift) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Margin(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	disclosure(open, expand, collapse).Style(style.Margin(0, -shift, 0, 0))
}

// sideIconCenter 是侧栏右边一列图标的中线离侧栏右边缘的距离：顶栏的侧栏开关、底栏的齿轮（iconBarPad 让图标离边 trafficLightX），
// 项目列表的筛选和各行的展开箭头都对着它。
func sideIconCenter() float32 { return trafficLightX + iconSize/2 }

// disclosure 是展开箭头，展开时转向下；expand、collapse 是收起和展开时的说明（"展开…""收起…"）。
func disclosure(open *bool, expand, collapse string) ui.Element {
	label := expand
	if *open {
		label = collapse
	}

	b := ui.Box().Style(style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Label(label).Tooltip(label)
	bg, fg := style.Transparent, style.Palette.TextMuted
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		bg, fg = style.Palette.SurfaceHover, style.Palette.Text
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		turn := float32(0)
		if *open {
			turn = 90
		}
		chev := ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(fg))
		// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
		// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.NewAnimated) or animate the element's style with ui.Animate(…) (see docs/ui/migration.md#animation)
		chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
	})
	// TODO(mygo 1.0): this handler changes *open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	b.OnClick(func() {
		*open = !*open
	})
	return b
}

// summaryTrailing 是行尾的运行终端数和最要紧的状态。
func summaryTrailing(running int, status string) {
	if status == agent.StatusWaiting {
		pendingLabel()
	} else if running > 0 {
		ui.Text(fmt.Sprint(running)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted)).Tooltip(L().SidebarRunningTip(running))
	}
	if status != "" {
		statusGlyph(status, smallIcon())
	}
}

// agentSessions 是运行中和等着恢复的 agent 终端，「运行中」视图和跨工作区的 worker 连线用它。
func agentSessions(ts []terminalInfo) []terminalInfo {
	var out []terminalInfo
	for _, t := range ts {
		if t.Agent != "" && (t.Running || t.Lost) {
			out = append(out, t)
		}
	}
	return out
}

// sidebarSessions 是侧栏列出的会话：运行中的终端（agent 和普通 shell），以及等着恢复或已固定休眠的 agent 会话。
// 等着恢复的 shell 只在标签栏：常驻进程重启后所有 shell 都等着恢复，全列出来会把侧栏挤满。
func sidebarSessions(ts []terminalInfo) []terminalInfo {
	var out []terminalInfo
	for _, t := range ts {
		if t.Running || (t.Lost || t.Parked) && t.Agent != "" {
			out = append(out, t)
		}
	}
	return out
}

// selectedSession 返回工作区当前显示的、侧栏里列着的会话；当前正在预览休眠项时返回该项 ID；当前是文件、不在侧栏里的终端或没有终端时为空。
func (a *app) selectedSession(w *workspace) string {
	if w == nil {
		return ""
	}
	if pt := a.previewingParked(w); pt != nil && a.parkedPreviewFocused(w) {
		return pt.ID
	}
	if a.filesActive(w) {
		return ""
	}
	if cur := a.currentTerminal(w); cur != nil && (cur.Running || (cur.Lost || cur.Parked) && cur.Agent != "") {
		return cur.ID
	}
	return ""
}

// sidebarItem 是侧栏里的一个工作区。nested 表示在项目标题下面（主工作区和同目录工作区的路径标题行已经写了）；
// collapsed 表示它的会话收起了，这时行尾汇总会话状态，当前会话也算选中这一行。extra 画在行尾最后（展开箭头）。
func (a *app) sidebarItem(w workspace, label string, nested, collapsed bool, extra func()) ui.Element {
	running, status := a.terminalSummary(w.Terminals)
	if !collapsed && len(sidebarSessions(w.Terminals)) > 0 {
		// 会话在下面各自显示状态
		status = ""
	}
	var trailing func()
	if status != "" || running > 0 || extra != nil {
		trailing = func() {
			summaryTrailing(running, status)
			if extra != nil {
				extra()
			}
		}
	}
	// worktree 都在 $POSSE_HOME/worktrees 下，路径截断后看不出什么，改显示分支；
	// 分支默认和工作区同名，同名时只留一行
	sub := shortPath(w.Path)
	if nested {
		sub = ""
	}
	if w.Kind == "worktree" {
		sub = w.Branch
		if sub == label {
			sub = ""
		}
	}
	// 项目目录和同目录的工作区：第二行先写当前分支（worktree 的第二行已经是分支）
	branch := ""
	if w.Kind != "worktree" {
		branch = w.Branch
	}
	if (!nested && a.state.ProjectMetaHidden) || (nested && a.state.WorkspaceMetaHidden) {
		sub, branch = "", ""
	}
	// 加进来的 worktree 名字已经是分支，不再写一遍
	if w.Shown != "" && branch == label {
		branch = ""
	}
	if w.Missing {
		sub, branch = "", ""
		more := trailing
		trailing = func() {
			ui.Text(L().SidebarMissing()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			if more != nil {
				more()
			}
		}
	}
	selected := a.selected == w.ID && a.activeDiscKey() == "" && (collapsed || a.selectedSession(a.workspace(w.ID)) == "")
	if selected || collapsed || len(sidebarSessions(w.Terminals)) == 0 {
		a.navOrder = append(a.navOrder, navTarget{ws: w.ID})
		if selected {
			a.navCur = len(a.navOrder) - 1
		}
	}

	glyph := a.wsIcon(&w)
	if w.Kind == "main" {
		glyph = iconHome
	}
	icon := func() {
		ui.Icon(glyph).Style(style.FontSize(iconSize), style.TextColor(style.Palette.Accent), style.NoShrink(true))
	}
	if !nested {
		// 没有其他工作区时这一行就是项目行，用项目的图标
		icon = func() { a.projectGlyph(w.ProjectID, a.projIcons[w.ProjectID], a.wsIcon(&w)) }
	}
	item := a.navRowAt(w.ID, selected, icon, label, sub, branch, trailing)
	item.OnClick(func() {
		a.focusWorkspaceSurface(&w)
	})
	if a.revealSel && selected {
		// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
		item.ScrollIntoView()
		a.revealSel, a.revealKeepWS = false, ""
	}
	if a.isChat(w.ID) {
		wc := w
		a.chatContextMenu(item, &wc, a.request().canWrite())
	} else {
		contextMenu(item, func(m *popMenu) { a.workspaceMenu(m, w) })
	}
	return item
}

// sessionRows 把工作区里的会话缩进列在它下面，单击切到对应的终端标签。
// links 不为空时 w 在多工作区项目的列表里：派到同一项目别的工作区的 worker 不画影子行，记进 links 由列表直接连线。
func (a *app) sessionRows(w workspace, sessions []terminalInfo, links *remoteLinks) {
	if len(sessions) == 0 {
		return
	}
	cur := ""
	if a.selected == w.ID {
		cur = a.selectedSession(a.workspace(w.ID))
	}
	// 任务的 worker 排在派发它的会话下面、多缩进一层；派发方不在这个工作区（别的工作区、用户派发）的照常排。
	// 派到别的项目的 worker 排在派发方同一工作区的 worker 后面，是一行影子，连上线、点了跳过去；
	// 同一项目里的两头都在侧栏这一块，直接连过去
	top, children := a.sessionTree(sessions)
	for _, term := range sessions {
		for _, k := range a.remoteWorkers[term.ID] {
			if links != nil && k.home.ProjectID == w.ProjectID {
				links.link(term.ID, k.term.ID)
			} else {
				children[term.ID] = append(children[term.ID], k)
			}
		}
	}
	// worker 最多嵌套 3 层，这里多留一层余量，防止数据成环时无限递归；影子行底下不再展开
	var below func(id string, depth int) []terminalInfo
	below = func(id string, depth int) []terminalInfo {
		var out []terminalInfo
		for _, k := range children[id] {
			out = append(out, k.current())
			if depth < 4 && k.home == nil {
				out = append(out, below(k.term.ID, depth+1)...)
			}
		}
		return out
	}
	// 缩进不用 Padding：每行自己画缩进、连接线和状态槽，选中底色铺满整行
	// prefix 是上面几层的连线；nested 时本层的每行再加一列，记它后面还有没有同一个派发方的 worker
	var rows func(list []sessionNode, prefix treeGuide, nested bool)
	rows = func(list []sessionNode, prefix treeGuide, nested bool) {
		ui.Column().Style(style.Gap(navRowGap)).Children(func() {
			for i, node := range list {
				term, g := node.term, prefix
				if nested {
					g = append(slices.Clone(prefix), i < len(list)-1)
				}
				if node.home != nil {
					term = node.current()
					a.navSession(*node.home, term, false, nil, nil, a.whereOf(*node.home), g, true)
					continue
				}
				kids := children[term.ID]
				if len(kids) == 0 || len(g) >= 4 {
					line, hasStatus := a.navSession(w, term, cur == term.ID, nil, nil, "", g, false)
					links.row(term.ID, line, len(g), hasStatus)
					continue
				}
				open := a.workersOpen[term.ID]
				if open == nil {
					open = new(bool)
					*open = true
					if a.workersOpen == nil {
						a.workersOpen = map[string]*bool{}
					}
					a.workersOpen[term.ID] = open
				}
				all := below(term.ID, len(g)+1)
				hidden := slices.ContainsFunc(all, func(k terminalInfo) bool { return k.ID == cur })
				// 要定位的会话收在里面时先展开
				if !*open && hidden && a.revealSel {
					*open = true
				}
				// 收起时当前会话在里面，这一行算选中
				line, hasStatus := a.navSession(w, term, cur == term.ID || (!*open && hidden), all, open, "", g, false)
				links.row(term.ID, line, len(g), hasStatus)
				if *open {
					rows(kids, g, true)
				}
			}
		})
	}
	rows(top, nil, false)
}

// whereOf 是工作区的「项目 · 工作区」，影子行的第二行写它。
func (a *app) whereOf(w workspace) string {
	if a.isChat(w.ID) && len(a.byProject[w.ProjectID]) <= 1 {
		return L().ChatTitle()
	}
	p := a.projectByID(w.ProjectID)
	if p == nil {
		return cmp.Or(w.Shown, w.Name)
	}
	return workspaceWhere(L(), a.projectTitle(L(), *p), a.byProject[w.ProjectID], w)
}

// navRowGap 是侧栏会话行之间的间隔，连接线要跨过它。
const navRowGap = 2

// navSession 是侧栏里的一个 agent 会话。有 worker 时 workers 是它下面所有层的 worker，open 是它们是否展开：
// 和项目行一样，单击切到这个会话、收着的顺便展开，已经在看它时再单击收起；收起时行尾写 +N，
// 有 worker 等你处理时这一行也显示待处理。where 非空时是「运行中」视图里的平铺行：第二行写它在哪个项目和工作区，不能拖动排序。
// guide 是 worker 的连接线，一层嵌套一列：状态槽之前先缩进这么多层，状态紧挨着自己的 agent 图标，
// 竖线走在上面几层派发方的状态槽下面。shadow 是派到别的工作区的 worker 的影子行：w 是它真正所在的工作区，
// 文字淡一些，点了切过去并滚到它真正那一行；方向键不经过它，免得同一个会话走两遍。
// 返回这一行和状态槽里有没有图形，给同一项目里跨工作区的连线定位。
func (a *app) navSession(w workspace, term terminalInfo, selected bool, workers []terminalInfo, open *bool, where string, guide treeGuide, shadow bool) (ui.Element, bool) {
	c := ui.Current()
	depth := len(guide)
	if !shadow {
		a.navOrder = append(a.navOrder, navTarget{ws: w.ID, term: term.ID})
		if selected {
			a.navCur = len(a.navOrder) - 1
		}
	}
	// 和标签一样：统一按「手动名 > 会话标题 > 任务标题 > 终端兜底」取显示名
	name, detail := a.terminalDisplay(L(), term)
	if detail == "" {
		detail = name
	}
	status, statusID := a.sessionStatus(term), term.ID
	folded := open != nil && !*open
	if folded {
		// 收起的 worker 里最要紧的状态是待处理或完成未读时，派发方这一行替它们显示
		for _, k := range workers {
			if ks := a.sessionStatus(k); (ks == agent.StatusWaiting || ks == statusUnread) && statusRank(ks) > statusRank(status) {
				status, statusID = ks, k.ID
			}
		}
	}
	var trailing func()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if status == agent.StatusWaiting || status == statusUnread || folded {
		trailing = func() {
			switch status {
			case agent.StatusWaiting:
				pendingLabel()
			case statusUnread:
				doneLabel()
			}
			if folded {
				ui.Textf("+%d", len(workers)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted)).
					Tooltip(L().SidebarFoldedWorkers(len(workers)))
			}
		}
	}
	// 行首一直是 agent 图标，忙起来也认得出是谁；状态画在图标左边的槽里，对着上一层行首图标的中线。
	// 点击、拖动和悬停都按包着状态槽的整行算；底色从第一个可见图形前 navPad 处开始：
	// 有状态图形时铺满整行，状态不会飘在底色外面，槽空着时跳过缩进和空槽，从 agent 图标前开始
	iconAgent := displayAgent(term)
	iconTip := name
	if iconAgent != "" {
		iconTip = agentTitle(iconAgent)
	}
	icon := func() {
		ringBg := colors(c.Theme()).side
		if selected {
			ringBg = colors(c.Theme()).tint.Over(ringBg)
		}
		tileEl := a.sessionTerminalTile(term, iconAgent, smallIcon(), term.Pinned, term.Parked, term.Lark, ringBg)
		if term.BotID == "" || a.findGlobalRole(term.BotID) == nil {
			tileEl.Tooltip(iconTip)
		}
	}
	key := "line-" + term.ID
	if shadow {
		key = "shadow-" + term.ID
	}
	// 正在当前工作区顶部预览标签中展示时由预览标签承载原地改名，避免侧栏隐藏时无输入框或出现双输入框。
	previewTabShown := a.selected == w.ID && a.parkedPreview.wsID == w.ID && a.parkedPreview.termID == term.ID
	renamingParked := term.Parked && a.renaming == term.ID && !previewTabShown
	line := ui.Row().Key(key).Style(style.Align(style.Center), style.Radius(rControl), style.NoShrink(true)).Label(detail).Role(ui.RoleButton)
	var bg style.Color
	if status != "" {
		selectedBg(line, selected)
	} else {
		bg = selectedColor(line, selected)
	}
	// 展开着 worker、自己又没有状态图形时，下面 worker 的竖线没有东西可接，顶端拐过来接到自己的 agent 图标
	head := open != nil && *open && status == ""
	if depth > 0 || head || bg.A > 0 {
		color, hasStatus := colors(c.Theme()).guide, status != ""
		line.Draw(func(p *ui.Painter, r ui.Rect) {
			// 先画底色，连接线横着伸进来接到图标前时压在底色上面
			if bg.A > 0 {
				inset := float32(depth+1) * navIndent
				p.Fill(ui.Rect{X: r.X + inset, Y: r.Y, W: r.W - inset, H: r.H}, bg, rControl)
			}
			drawGuide(p, r, guide, hasStatus, navRowGap, color)
			if head {
				drawGuideHead(p, r, depth, color)
			}
		})
	}
	line.Children(func() {
		if depth > 0 {
			ui.Box().Style(style.Width(float32(depth)*navIndent), style.NoShrink(true))
		}
		slot := statusSlot(func() {
			if status != "" {
				a.statusIcon(statusID, status, smallIcon())
			}
		})
		var content ui.Element
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if renamingParked {
			content = ui.Row().Key(term.ID).Style(style.Height(sz(32)), style.Padding(0, navPad), style.Gap(8), style.Radius(rControl), style.Grow(1), style.Shrink(1), style.Basis(0), style.Align(style.Center), style.BorderWidth(focusRing), style.BorderColor(style.Palette.
				Focus)).Children(func() {
				icon()
				a.renameInput(term)
			})
		} else {
			content = a.navRowSizedMuted(term.ID, false, icon, detail, fsSmall, where, "", trailing, term.Parked).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.Background(style.Transparent)).Role(ui.RoleNone)
		}
		if shadow {
			// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
			slot.Style(ui.LiveOpacity(shadowDim))
			// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
			content.Style(ui.LiveOpacity(shadowDim))
		}
	})
	row := line
	if term.Parked && !renamingParked {
		row.Tooltip(L().SidebarPinnedParkedTip())
	}
	if where == "" && !renamingParked {
		if ws := a.workspace(w.ID); ws != nil {
			a.reorderableTab(row, ws, term.ID, -1)
		}
	}
	if row.Clicked() && !renamingParked {
		if term.Parked {
			a.previewParked(w.ID, term)
		} else {
			a.clearParkedPreview()
			viewing := a.selected == w.ID && a.activeTerm[w.ID] == term.ID
			if open != nil {
				*open = !*open || !viewing
			}
			a.selected = w.ID
			a.selectKey(&w, term.ID, true)
			if shadow {
				a.revealSel = true
			}
		}
	}
	if a.revealSel && selected {
		row.ScrollIntoView()
		a.revealSel, a.revealKeepWS = false, ""
	}
	contextMenu(row, func(m *popMenu) {
		l := L()
		canWrite := a.request().canWrite()
		canPin := canWrite && a.supportsPin()
		if term.Parked {
			if canPin {
				if m.Item(l.TabOpenSession()).Icon(iconOpen).Chosen() {
					a.openParked(w.ID, term)
				}
				m.Separator()
			}
			a.sessionMenu(l, m, term, nil)
			if canPin {
				m.Separator()
				if m.Item(l.TabUnpin()).Icon(iconPin).Danger().Chosen() {
					go a.request().pinTerminal(term.ID, false, false)
				}
			}
			return
		}
		a.sessionMenu(l, m, term, func() {
			// 名字在标签上改：先照单击切到这个会话，标签才看得见
			a.selected = w.ID
			a.activeTerm[w.ID] = term.ID
		})
		m.Separator()
		if m.Item(l.SidebarCloseSession()).Icon(iconClose).Danger().Chosen() {
			a.askClose(l, term)
		}
	})
	return line, status != ""
}

// statusTasks 是界面自己的状态：会话在等它派出去的任务（阻塞在 posse task wait 上，或者停下来等 Posse 提醒），
// 不是在干活，也不用用户处理。
const statusTasks = "tasks"

// statusBackground 是界面自己的状态：主会话已空闲，仍有定时或非子 agent 后台任务挂起等待。
const statusBackground = "background"

// statusLost 是界面自己的状态：上一个常驻进程留下、还没恢复的终端，切到它时才拉起。
const statusLost = "lost"

// sessionStatus 是会话显示的状态：有进行中的任务、自己又没在干别的时是"等待任务"；
// 看过本轮完成且仍有定时/后台任务挂起时是"后台等待"。
func (a *app) sessionStatus(term terminalInfo) string {
	if term.Lost {
		return statusLost
	}
	status := ""
	if term.AgentState != nil {
		status = term.AgentState.Status
	}
	if a.runningFor[term.ID] > 0 && (term.WaitingTasks || status == agent.StatusIdle) {
		return statusTasks
	}
	if shown := a.shownStatus(term, status); shown != "" {
		return shown
	}
	if status == agent.StatusIdle && term.AgentState != nil && term.AgentState.BackgroundWait {
		return statusBackground
	}
	return ""
}

// workspaceMenu 是工作区行（和项目标题行）的右键菜单。
func (a *app) workspaceMenu(m *popMenu, w workspace) {
	lm := L()
	writable := true
	if a.host != nil {
		s := a.host.snapshot()
		writable = !s.Connected || s.Controlled
	}
	a.addAgentMenuItems(m, w, -1, true, writable, true)
	if !a.remoteHost() {
		m.Separator()
		if m.Item(lm.CommonOpenInFinder()).Icon(iconFolder).Chosen() {
			if err := mygo.Shell.OpenPath(w.Path); err != nil {
				a.err = lm.SidebarOpenInFinderError(errtext.Text(err))
			}
		}
	}
	if a.pathsControls() && hasBase(&w) {
		m.Separator()
		if m.Item(lm.SidebarMergeInto(w.BaseRef)).Icon(iconMerge).Chosen() {
			a.askMergeWorkspace(lm, w.ID)
		}
	} else if a.pathsControls() && w.Kind == "worktree" && len(w.Repos) > 0 {
		m.Separator()
		if m.Item(lm.SidebarMergeRepos()).Icon(iconMerge).Chosen() {
			a.askMergeRepos(lm, w.ID)
		}
	}
	m.Separator()
	if !a.remoteHost() && w.Kind == "main" && m.Item(lm.SidebarChangeIcon()).Icon(iconImage).Disabled(!a.request().canWrite()).Chosen() {
		if p := a.projectByID(w.ProjectID); p != nil {
			a.editProjectIcon(*p)
		}
	}
	if p := a.projectByID(w.ProjectID); w.Kind == "main" && p != nil && m.Item(lm.SidebarMultiRepo()).Checked(!p.SingleRepo).Disabled(!writable).Chosen() {
		a.setSingleRepo(p.ID, !p.SingleRepo)
	}
	if m.Item(lm.SidebarNewWorkspaceHere()).Icon(iconPlus).Disabled(!writable).Chosen() {
		a.openNewWorkspace()
		a.newProject = w.Project
	}
	// 项目行就是项目目录本身，删不了这个工作区，删的是整个项目
	if w.Kind == "main" {
		if !a.remoteHost() && m.Item(lm.SidebarCleanTraces()).Icon(iconEraser).Disabled(!writable).Chosen() {
			a.askCleanTraces(lm, w)
		}
		if m.Item(lm.SidebarRemoveProject()).Icon(iconTrash).Danger().Disabled(!writable).Chosen() {
			a.askRemoveProject(lm, w)
		}
	} else if m.Item(lm.SidebarDeleteWorkspace()).Icon(iconTrash).Danger().Disabled(!writable).Chosen() {
		a.askRemoveWorkspace(lm, w)
	}
}

// projectDrag 是侧栏里拖动的项目。
type projectDrag struct{ id string }

// reorderable 让侧栏里代表项目 id 的行（单行项目或整个分组）可以拖动排序：
// 按住拖到另一个项目上，占到它的位置；拖动中原处变淡，目标上画一道强调色的线表示落点。
func (a *app) reorderable(e ui.Element, id string) {
	c := ui.Current()
	serverOrder := a.useServerProjectOrder()
	if (serverOrder || a.remoteHost()) && !a.request().canWrite() {
		return
	}
	e.Drag(projectDrag{id})
	// TODO(mygo 1.0): Dragging() is gone: use .OnDragging(func(bool) { … })
	if e.Dragging() {
		// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
		e.Style(ui.LiveOpacity(0.4))
	}
	// TODO(mygo 1.0): ui.DragOver is gone: use el.OnDragOver(func(v T, over bool) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if d, over := ui.DragOver[projectDrag](e); over && d.id != id {
		dropMark(e, projectIndex(a.projects, d.id) < projectIndex(a.projects, id), false)
	}
	// TODO(mygo 1.0): ui.Drop is gone: use el.OnDrop(func(v T, at ui.Point) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if d, ok := ui.Drop[projectDrag](e); ok && d.id != id {
		order := moveProject(a.projects, d.id, id)
		sortProjects(a.projects, order)
		if serverOrder {
			a.submitProjectOrder(order, false)
		} else {
			a.state.ProjectOrder = order
			a.saveState()
		}
		// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
		c.AnimationFrame() // 这一帧已经按旧顺序画了，再画一帧
	}
}

// tabDrag 是拖动中的标签：标签栏的终端、文件，或侧栏的会话（key 是终端 ID 或 docKey），只能落在同一个工作区里。
type tabDrag struct{ ws, key string }

// reorderableTab 让标签栏的标签（col 是第几格）或侧栏的会话行（col 为 -1）可以拖动：
// 拖到同类的标签上排序，终端的顺序标签栏和侧栏共用（ui.json 的 termOrder），文件的随打开的文件存；
// 落在别的格的标签上还移进那一格。样子和拖项目一样，标签栏里的落点画成竖线。
func (a *app) reorderableTab(e ui.Element, w *workspace, key string, col int) {
	c := ui.Current()
	e.Drag(tabDrag{w.ID, key})
	// TODO(mygo 1.0): Dragging() is gone: use .OnDragging(func(bool) { … })
	if e.Dragging() {
		// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
		e.Style(ui.LiveOpacity(0.4))
	}
	index := func(k string) int { return slices.Index(a.tabKeys(w), k) }
	same := func(k string) bool { return isDocKey(k) == isDocKey(key) }
	moves := func(k string) bool { return col >= 0 && a.colOf(k) != col && a.cols[col].id != "" }
	// TODO(mygo 1.0): ui.DragOver is gone: use el.OnDragOver(func(v T, over bool) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if g, over := ui.DragOver[tabDrag](e); over && g.ws == w.ID && g.key != key && (same(g.key) || moves(g.key)) {
		if same(g.key) {
			dropMark(e, index(g.key) < index(key), col >= 0)
		} else {
			dropMark(e, true, true)
		}
	}
	// TODO(mygo 1.0): ui.Drop is gone: use el.OnDrop(func(v T, at ui.Point) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if g, ok := ui.Drop[tabDrag](e); ok && g.ws == w.ID && g.key != key {
		if same(g.key) {
			a.reorderTabs(w, g.key, key)
		}
		if moves(g.key) {
			a.moveTab(w, g.key, col, sideIn)
		}
		// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
		c.AnimationFrame() // 这一帧已经按旧顺序画了，再画一帧
	}
}

// reorderTabs 把标签 from 挪到同类的标签 to 的位置（往后拖落在它后面，往前拖落在它前面）。
func (a *app) reorderTabs(w *workspace, from, to string) {
	if !isDocKey(from) {
		if isDocKey(to) {
			return
		}
		order := moveTerminal(w.Terminals, from, to)
		if a.state.TermOrder == nil {
			a.state.TermOrder = map[string][]string{}
		}
		a.state.TermOrder[w.ID] = order
		sortTerminals(w.Terminals, order)
		a.saveState()
		return
	}
	v := a.files[w.ID]
	if v == nil || !isDocKey(to) {
		return
	}
	idx := func(k string) int { return slices.IndexFunc(v.docs, func(d *fileDoc) bool { return docKey(d) == k }) }
	if i, j := idx(from), idx(to); i >= 0 && j >= 0 {
		moved := v.docs[i]
		v.docs = slices.Insert(slices.Delete(v.docs, i, i+1), j, moved)
		a.saveFilesState(v)
	}
}

// dropMark 在拖动排序的目标上画一道强调色的线表示落点，after 表示落在它后面（下面或右边）；
// across 表示横排，线是竖的。始终画在元素内边缘，避免首尾行被折叠容器裁剪成半粗。
func dropMark(e ui.Element, after, across bool) {
	accent := style.Palette.Accent
	e.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if across {
			x := r.X
			if after {
				x = r.X + r.W - dropMarkWidth
			}
			p.Fill(ui.Rect{X: x, Y: r.Y + 4, W: dropMarkWidth, H: r.H - 8}, accent, full(dropMarkWidth))
			return
		}
		y := r.Y
		if after {
			y = r.Y + r.H - dropMarkWidth
		}
		p.Fill(ui.Rect{X: r.X + 8, Y: y, W: r.W - 16, H: dropMarkWidth}, accent, full(dropMarkWidth))
	})
}

// navTile 的接收方是模块所属主机，隐藏主机的选中项不能点亮当前导航。
func (a *app) navTile(id string, icon *ui.SVG, label string, badge func()) ui.Element {
	tile := navigationButton(id, icon, a.moduleLabel(id, label), a.displayed() == a && a.selected == id, badge)
	tile.OnClick(func() {
		a.openBoard(id)
	})
	return tile
}

// navRowAt 画侧栏的一行，选中、点击和方向键顺序由调用方处理；icon 画行首的图标。
// sub 非空时在名称下面用等宽小字显示（路径或分支），branch 非空时在 sub 上面单独一行；选中和悬停的样式见 selectedBg。
func (a *app) navRowAt(key string, selected bool, icon func(), label, sub, branch string, trailing func()) ui.Element {
	return a.navRowSized(key, selected, icon, label, fsBody, sub, branch, trailing)
}

// navRowSized 同 navRowAt，名称用 size 字号：agent 会话行照 Orca 用小一号的字。
func (a *app) navRowSized(key string, selected bool, icon func(), label string, size float32, sub, branch string, trailing func()) ui.Element {
	return a.navRowSizedMuted(key, selected, icon, label, size, sub, branch, trailing, false)
}

func (a *app) navRowSizedMuted(key string, selected bool, icon func(), label string, size float32, sub, branch string, trailing func(), muted bool) ui.Element {
	height, gap := sz(32), float32(2)
	switch {
	case sub != "" && branch != "":
		height, gap = sz(64), 2
	case sub != "" || branch != "":
		height = sz(46)
	}
	row := ui.Row().Key(key).Style(style.Height(height), style.Padding(0, navPad), style.Gap(8), style.Radius(rControl), style.NoShrink(true), style.Align(style.Center)).
		Label(label).Role(ui.RoleButton)
	selectedBg(row, selected)
	row.Children(func() {
		icon()
		ui.Column().Style(style.Gap(gap), style.Grow(1), style.Shrink(1)).Children(func() {
			// 选中只靠底色区分，文字不加粗；休眠项用次要色
			txt := ui.Text(label).Style(style.FontSize(size), style.SingleLine(true))
			if muted {
				// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
				txt.TextColor(style.Palette.TextMuted)
			}
			// 分支独占一行，路径在它下面
			if branch != "" {
				ui.Row().Style(style.Gap(2), style.Align(style.Center)).Children(func() {
					ui.Icon(iconBranch).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					ui.Text(branch).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
				})
			}
			if sub != "" {
				ui.Text(sub).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			}
		})
		// 行尾的数字、状态和箭头在整行里上下居中，两行的工作区也一样
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if trailing != nil {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(trailing)
		}
	})
	return row
}

// staleBar 提示窗口的 Posse.app 已被换掉：不重开的话，桌面、文稿里的项目读不了文件、跑不了 git。
func (a *app) staleBar() {
	if !a.staleApp || !a.loaded || a.staleHidden {
		return
	}
	// 收起只在这次窗口里有效：不重开，桌面、文稿里的项目一直读不了文件，底栏留圆点提醒
	hide := func() { a.staleHidden = true }
	m := L()
	sideNotice(false, m.SidebarUpdatedTitle(), m.SidebarUpdatedBody(), hide, func() {
		pressable(accentButton(m.SidebarReopenWindow())).OnClick(func() {
			a.relaunch(L())
		})
	})
}

// sideNotice 是侧栏底部的提示卡（重开窗口、新版本已就绪、操作报错）：淡底加图标，和上面的项目列表分得开，
// 一眼看出不是列表里的一项。danger 是报错：红色淡底、警示图标。title 为空时正文接在图标后面；
// onClose、actions 为空时不画。
func sideNotice(danger bool, title, body string, onClose func(), actions func()) {
	c := ui.Current()
	t := c.Theme()
	bg, icon, tone := colors(t).tint, iconRefresh, style.Palette.Accent
	align := style.Center
	if title == "" {
		align = style.Start
	}
	if danger {
		bg, icon, tone = soft(t, style.Palette.Danger), iconInfo, style.Palette.Danger
	}
	// TODO(mygo 1.0): .Background(bg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Style(style.Margin(0, 12, 8, 12), style.Padding(12, 8, 12, 12), style.Gap(8), style.Radius(rCard), style.Background(bg)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(align)).Children(func() {
			ui.Icon(icon).Style(style.FontSize(smallIcon()), style.TextColor(tone), style.NoShrink(true))
			if title != "" {
				ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			} else {
				ui.Text(body).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			}
			if onClose != nil {
				iconButtonSized(iconClose, L().SidebarDismissNotice(), compactBox(), smallIcon()).OnClick(func() {
					onClose()
				})
			}
		})
		if title != "" {
			ui.Text(body).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
		}
		if actions != nil {
			actions()
		}
	})
}

// showErr 把错误放进侧栏提示。用户关掉同一条之后，后台重试不再弹回来。
func (a *app) showErr(msg string) {
	if msg == "" || msg == a.err || msg == a.dismissedErr {
		return
	}
	a.dismissedErr = ""
	a.err = msg
}

// clearErr 在这条错误已经解决时收起提示，并允许以后再次出现。
func (a *app) clearErr(prev string) {
	if prev == "" {
		return
	}
	if a.err == prev {
		a.err = ""
	}
	if a.dismissedErr == prev {
		a.dismissedErr = ""
	}
}

func (a *app) errorBar() {
	if a.err == "" || !a.loaded {
		return
	}
	sideNotice(true, "", a.err, func() {
		a.dismissedErr = a.err
		a.err = ""
	}, nil)
}

// staleDot 是收起重开提示后留在齿轮旁的圆点，点了把提示卡放回来。
func (a *app) staleDot() {
	label := L().SidebarUpdatedDot()
	b := ui.Box().Style(style.Width(buttonBox()), style.Height(buttonBox()), style.Radius(buttonBox()/4), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Label(label).Tooltip(label)
	bg := style.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		bg = style.Palette.SurfaceHover
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	b.Background(bg).Children(func() {
		ui.Box().Style(style.Width(sz(7)), style.Height(sz(7)), style.Radius(sz(7)/2), style.Background(style.Palette.Accent))
	})
	// TODO(mygo 1.0): this handler changes a.staleHidden, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	b.OnClick(func() {
		a.staleHidden = false
	})
}

// footHeight 是侧栏底栏和主区域状态栏的高度：两条并排，看起来是贯穿窗口的一条。
const footHeight = 30

// mb 把 KB 写成界面上的内存：1 GB 以上用 GB、一位小数，以下用整数 MB。
func mb(kb int64) string {
	switch {
	case kb <= 0:
		return "—"
	case kb >= 1<<20:
		return fmt.Sprintf("%.1f GB", float64(kb)/(1<<20))
	}
	return fmt.Sprintf("%.0f MB", float64(kb)/1024)
}

// terminalSummary 返回运行中的终端数和其中 agent 最要紧的状态。
func (a *app) terminalSummary(ts []terminalInfo) (running int, status string) {
	for _, t := range ts {
		if !t.Running || (t.DiscussionID != "" && !t.Pinned) {
			continue
		}
		running++
		// 和侧栏会话行同一个口径：在等任务的会话不按它本轮完成没看算成铃铛
		if s := a.sessionStatus(t); statusRank(s) > statusRank(status) {
			status = s
		}
	}
	return running, status
}

// statusRank 是汇总状态时的优先级，等你处理最高，其次是完成了还没看的；不认识的状态不参与汇总。
func statusRank(s string) int {
	switch s {
	case agent.StatusWaiting:
		return 6
	case statusUnread:
		return 5
	case agent.StatusWorking:
		return 4
	case statusTasks:
		return 3
	case statusBackground:
		return 2
	case agent.StatusStarting:
		return 1
	}
	return 0
}

// statusGlyph 画状态的蜂巢格：形状区分进行中与已停下，颜色只是辅助。
func statusGlyph(status string, size float32) {
	c := ui.Current()
	t := c.Theme()
	p := colors(t)
	icon, color := iconHexOutline, style.Palette.TextMuted
	switch status {
	case agent.StatusWaiting:
		icon, color = iconHexAlert, p.honey
	case agent.StatusWorking:
		// 平时画星号（见下）；减少动态效果时退回静止的实心蜂巢格，用中性色
		icon, color = iconHexFill, style.Palette.TextMuted
	case agent.StatusIdle:
		icon, color = iconHexOutline, p.sage
	case agent.StatusStarting:
		icon, color = iconHexOutline, style.Palette.TextMuted
	case statusBackground:
		icon, color = iconClock, style.Palette.TextMuted
	case statusLost:
		icon, color = iconHexLost, style.Palette.TextMuted
	}
	if status == agent.StatusWorking && !c.Preferences().ReduceMotion {
		workingStar(size, style.Palette.Accent).Tooltip(statusText(L(), status))
		return
	}
	if status == statusTasks {
		waitingPulse(size, style.Palette.Accent, c.Preferences().ReduceMotion).Tooltip(statusText(L(), status))
		return
	}
	if status == statusUnread {
		icon, color = iconBell, style.Palette.Accent
	}
	ui.Icon(icon).Style(style.FontSize(size), style.TextColor(color), style.NoShrink(true)).Tooltip(statusText(L(), status))
}

// 工作中用 Claude Code 转圈的星号，来回换字符；每 starFrame 换一次。
const starFrame = 160 * time.Millisecond

var starFrames = []string{"·", "✢", "✳", "✶", "✻", "✽", "✻", "✶", "✳", "✢"}

// workingStar 在绘制阶段换字符，只重绘不重建界面，用 After 约好下一次。
// 按同一个时钟算第几帧，几个工作中的图标一起变。
func workingStar(size float32, color style.Color) ui.Element {
	return ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		now := time.Duration(p.Now().UnixNano())
		glyph := starFrames[int(now/starFrame)%len(starFrames)]
		p.RepaintAfter(starFrame - now%starFrame)
		fs := size * 1.15
		// TODO(mygo 1.0): MeasureText is gone: lay the text out with ui.ShapeText (p.ShapeText in a Draw), or its spans with ui.ShapeRichText, and read its Width and Height
		w, h := p.MeasureText(0, ui.Span{Text: glyph, Style: style.FontSize(fs)})
		// 按行框居中时星号的墨迹偏下约八分之一字号（实测），往上挪回来；"·" 本来就在中间
		lift := size * 0.125
		if glyph == "·" {
			lift = size * 0.02
		}
		p.Text(r.X+(r.W-w)/2, r.Y+(r.H-h)/2-lift, glyph, fs, color)
	})
}

// 等待任务的波形照 Orca 后台任务的 Activity 图标：一段亮的像心电图一样从左边进、右边出（pulseSweep），
// 两头加减速，之后停 pulseRest 再来一次。描的时候按 pulseFrame 重绘（只重绘不重建界面），停的时候不重绘：
// 平均每秒约 15 次，和原来 12 步一圈（每秒 10 次）相近；亮段位置按时间连续算，所以帧少也不跳格。
const (
	pulseSweep = 1000 * time.Millisecond
	pulseRest  = 300 * time.Millisecond
	pulseFrame = time.Second / 20
	pulseLen   = 0.4 // 亮段占整条波形的比例
)

// waitingPulse 画等待任务的波形；still 时（减少动态效果）整条画实，不动。
func waitingPulse(size float32, color style.Color, still bool) ui.Element {
	return ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		// 24×24 网格上的波形：平线、起、落、平线
		pts := [][2]float32{{2, 12}, {6.5, 12}, {9.5, 5}, {14.5, 19}, {17.5, 12}, {22, 12}}
		wave := func() *ui.Path {
			var path ui.Path
			k := r.W / 24
			for i, pt := range pts {
				x, y := r.X+pt[0]*k, r.Y+pt[1]*k
				if i == 0 {
					path.MoveTo(x, y)
				} else {
					path.LineTo(x, y)
				}
			}
			return &path
		}
		width := max(1.3, size/9)
		if still {
			p.StrokePath(wave(), width, color)
			return
		}
		p.StrokePath(wave(), width, color.Alpha(0.3))
		// 按同一个时钟算，几个等待中的图标一起动
		now := time.Duration(p.Now().UnixNano())
		at := now % (pulseSweep + pulseRest)
		if at >= pulseSweep {
			p.RepaintAfter(pulseSweep + pulseRest - at)
			return
		}
		p.RepaintAfter(min(pulseFrame-now%pulseFrame, pulseSweep-at))
		// 亮段的头从 0 走到 1+pulseLen，尾巴跟着走出右端
		x := float32(at) / float32(pulseSweep)
		head := smoothstep(x) * (1 + pulseLen)
		p.StrokePath(wave().Trim(max(0, head-pulseLen), min(1, head)), width, color)
	})
}

// posseLoader 是整块内容加载时的蜂巢动画，和手机端 PosseLoader（mobile/lib/ui/loading.dart）一样：
// 七格按真实蜂巢排，外圈六格从右上起顺时针逐格亮起、后面拖约两格的时间渐暗，1.2 秒一圈。
// 亮度按时间连续算，按 pulseFrame（每秒 20 次）重绘就够平滑，只重绘不重建界面；still 时停在一帧上。
func posseLoader(size float32, color style.Color, still bool) ui.Element {
	const cycle = 1200 * time.Millisecond
	return ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Role(ui.RoleProgress).Label(L().TermLoading()).Draw(func(p *ui.Painter, r ui.Rect) {
		// 横向放得下 3√3 个外接圆半径加两道缝
		const gapRatio = 0.2
		sqrt3 := float32(math.Sqrt(3))
		rad := min(r.W, r.H) / (3*sqrt3 + 2*gapRatio)
		step := sqrt3*rad + gapRatio*rad
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		round := rad * 0.22
		corner := func(x, y float32, i int) (float32, float32) {
			a := math.Pi/3*float64(i%6) - math.Pi/2
			return x + float32(math.Cos(a))*rad, y + float32(math.Sin(a))*rad
		}
		// 圆角六边形：每个角从两边各退 round 处用贝塞尔连过去，填充一次就成形，半透明的颜色不会叠出一圈深色
		cell := func(x, y float32, fill style.Color) {
			var path ui.Path
			k := round / rad
			for i := range 6 {
				vx, vy := corner(x, y, i)
				px, py := corner(x, y, i+5)
				nx, ny := corner(x, y, i+1)
				fx, fy := vx+(px-vx)*k, vy+(py-vy)*k
				tx, ty := vx+(nx-vx)*k, vy+(ny-vy)*k
				if i == 0 {
					path.MoveTo(fx, fy)
				} else {
					path.LineTo(fx, fy)
				}
				path.QuadTo(vx, vy, tx, ty)
			}
			p.FillPath(path.Close(), fill)
		}
		dim := color.Alpha(0.18)
		cell(cx, cy, color.Alpha(0.28))
		phase := float32(0.2)
		if !still {
			now := time.Duration(p.Now().UnixNano())
			phase = float32(now%cycle) / float32(cycle)
			p.RepaintAfter(pulseFrame - now%pulseFrame)
		}
		t := phase * 6
		for i := range 6 {
			// 从右上那格开始顺时针
			a := math.Pi/3*float64(i) - math.Pi/3
			x, y := cx+float32(math.Cos(a))*step, cy+float32(math.Sin(a))*step
			// 亮过之后约两格的时间里慢慢暗下去
			since := float32(math.Mod(float64(t-float32(i))+6, 6))
			lit := max(0, 1-since/2.4)
			cell(x, y, dim.Mix(color, easeOut(lit)))
		}
	})
}

// hexSpinner 是按钮与行内的小转圈，和手机端 HexSpinner（mobile/lib/ui/loading.dart）一致：
// 圆角六边形描边，1/3 周长的亮边顺时针绕行并带渐隐拖尾，1.1 秒一圈；减弱动态效果时停在一帧上。
func hexSpinner(size float32, color style.Color, label string) ui.Element {
	c := ui.Current()
	const cycle = 1100 * time.Millisecond
	still := c.Preferences().ReduceMotion
	if label == "" {
		label = L().CommonLoading()
	}
	return ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Role(ui.RoleProgress).Label(label).Draw(func(p *ui.Painter, r ui.Rect) {
		stroke := max(float32(1.5), min(r.W, r.H)/9)
		rad := min(r.W, r.H)/2 - stroke/2
		if rad <= 0 {
			return
		}
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		round := rad * 0.22
		k := round / rad
		corner := func(i int) (float32, float32) {
			a := math.Pi/3*float64(i%6) - math.Pi/2
			return cx + float32(math.Cos(a))*rad, cy + float32(math.Sin(a))*rad
		}
		buildHex := func() (ui.Path, float32) {
			var path ui.Path
			for i := range 6 {
				vx, vy := corner(i)
				px, py := corner(i + 5)
				nx, ny := corner(i + 1)
				fx, fy := vx+(px-vx)*k, vy+(py-vy)*k
				tx, ty := vx+(nx-vx)*k, vy+(ny-vy)*k
				if i == 0 {
					path.MoveTo(fx, fy)
				} else {
					path.LineTo(fx, fy)
				}
				path.QuadTo(vx, vy, tx, ty)
			}
			path.Close()
			// 120 度圆角二次贝塞尔弧长约等于 2*round*0.906，加上 6 段直边 (rad - 2*round)。
			total := 6 * ((rad - 2*round) + 2*round*0.906)
			return path, total
		}
		outline, total := buildHex()
		p.StrokePath(&outline, stroke, color.Alpha(0.2))

		phase := float32(0.2)
		if !still {
			now := time.Duration(p.Now().UnixNano())
			phase = float32(now%cycle) / float32(cycle)
			p.RepaintAfter(pulseFrame - now%pulseFrame)
		}
		span := total / 3
		headDist := phase * total
		tailDist := headDist - span
		if tailDist < 0 {
			tailDist += total
		}
		seg, _ := buildHex()
		seg.Dash(-tailDist, span, total-span)
		// 起点在顶点 0 逆时针退 round 处（约 -11°），折算成 ConicGradient 顺时针角度。
		const startOffsetDeg = -11.0
		tailDeg := float32(math.Mod(float64(tailDist/total*360+startOffsetDeg)+360, 360))
		clear := color.Alpha(0)
		p.StrokePathConicGradient(&seg, stroke, ui.ConicGradient{
			Angle: tailDeg,
			Stops: []ui.GradientStop{
				{At: 0, Color: clear},
				{At: 0.34, Color: color},
				{At: 0.67, Color: color},
				{At: 0.67, Color: clear},
			},
		})
	})
}

// easeOut 是先快后慢的缓动（Flutter 的 Curves.easeOut 近似）。
func easeOut(x float32) float32 { return 1 - (1-x)*(1-x)*(1-x) }

// smoothstep 是两头慢中间快的缓动。
func smoothstep(x float32) float32 { return x * x * (3 - 2*x) }

func statusText(m locales.Messages, status string) string {
	switch status {
	case agent.StatusWaiting:
		return m.TermStatusWaiting()
	case agent.StatusWorking:
		return m.TermStatusWorking()
	case agent.StatusIdle:
		return m.TermStatusIdle()
	case agent.StatusStarting:
		return m.TermStatusStarting()
	case agent.StatusExited:
		return m.TermStatusExited()
	case statusTasks:
		return m.TermStatusTasks()
	case statusBackground:
		return m.TermStatusBackground()
	case statusUnread:
		return m.TermStatusUnread()
	case statusLost:
		return m.TermStatusLost()
	}
	return status
}

// --- 主区域

func (a *app) main(w *workspace, cur *terminalInfo) {
	_, _, canvasBg := chromeColors(a.windowOwner().state.ThemeMaterial)
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if w == nil {
		if a.selected == chatVirtualID && a.loaded && a.request().canWrite() && a.chatPath() != "" {
			vw := workspace{ID: chatVirtualID, Kind: "main", Path: a.chatPath()}
			a.band(func() {})
			// TODO(mygo 1.0): .Background(canvasBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Background(canvasBg)).Children(func() {
				a.emptyWorkspace(&vw)
			})
			return
		}
		a.band(func() {})
		// TODO(mygo 1.0): .Background(canvasBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Background(canvasBg)).Children(func() {
			if a.loaded && len(a.projects) == 0 {
				a.firstRun()
			}
		})
		return
	}
	a.overPanelButton = false
	a.markRead(cur)
	// 目录不在了就不读：每一下都失败
	if !w.Missing {
		if a.filesShown(w) {
			a.filesTick(w)
		} else {
			a.pollReposBackground(w)
		}
	}
	// 文件栏停靠在最右边，按弹簧进度连续缩宽并带动主区域平滑让位；
	// 动画期间终端冻结 PTY 尺寸，落定后一次性提交，避免反复按新列数重排。
	row := ui.Row().Style(style.Grow(1), style.Align(style.Stretch))
	open := float32(0)
	if a.filesPanelOpen() {
		open = 1
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	rawFiles := row.AnimateTo("files-panel", open, panelSlideAnim)
	filesProgress := panelSlideProgress(rawFiles)
	a.filesPanelShown = filesProgress
	// TODO(mygo 1.0): animations keyed on an element are gone: Jump, Velocity and Settled are methods of the *ui.Animated made once (see docs/ui/migration.md#animation)
	a.filesPanelAnimating = !row.Settled("files-panel")
	filesFullW := a.filesPanelWidth() + 1
	a.filesPanelSlotW = panelSlotWidth(filesFullW, filesProgress)
	row.Children(func() {
		// Basis(0)+Clip：标签多到放不下时左边自己裁掉，不把文件栏挤出窗口
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Overflow(style.Clip)).Children(func() { a.mainColumn(w, cur) })
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if a.filesPanelOpen() || a.filesPanelSlotW > 0 {
			// 外槽不铺背景，由内层 filesPanel 单层绘制 bandBg，避免玻璃材质双层叠加。
			// TODO(mygo 1.0): .Width(a.filesPanelSlotW) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Width(a.filesPanelSlotW), style.NoShrink(true), style.Overflow(style.Clip)).Children(func() {
				// TODO(mygo 1.0): .Width(filesFullW) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(0), style.Width(filesFullW), style.Align(style.Stretch)).Children(func() {
					vline()
					a.filesPanel(w, filesProgress)
				})
			})
		}
		// 开关始终固定在工作区右上角（底下让出底线），收起与展开全程不跳位也不闪现
		// TODO(mygo 1.0): .Right(iconBarPad()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Right(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Height(titleHeight()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Right(iconBarPad()), style.Height(titleHeight()), style.Padding(0, 0, hairline, 0), style.Align(style.Center)).Children(func() {
			a.filesPanelButton(w)
		})
	})
}

// mainColumn 是主区域里文件栏左边的部分：标签栏和终端（或编辑器），浮层面板也浮在这里面。
func (a *app) mainColumn(w *workspace, cur *terminalInfo) {
	// 各格自带标签栏，贴着顶边的那几格的标签栏在标题栏的位置；浮层盖在标签栏下面
	ui.Column().Key("main-area").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		a.columnsView(w)
		a.mainBody(w, cur)
	})
}

// newTerminalButton 是第 i 格标签后面的"+"，选 agent（可展开右侧选模型、档位、快速模式与提示词）或普通终端，新终端放进这一格。
func (a *app) newTerminalButton(w *workspace, i int) {
	if !a.request().canWrite() {
		return
	}
	// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
	menuButton(iconButton(iconPlus, L().TabNewTerminal()), func(m *popMenu) {
		a.addAgentMenuItems(m, *w, i, true, true, false)
		if m.Item(L().WebTabName()).Icon(iconGlobe).Keys(a.keyText("newWeb")).Chosen() {
			if i >= 0 && i != a.pane {
				a.focusColumn(w, i, false)
			}
			a.openNewWeb(w)
		}
	})
}

// tabBarButtons 是标签栏右边的按钮组：文件栏的开关；设置里选了标签栏时，前面是分支和 Git 日志（默认在状态栏左端：分支名长时标签栏放不下）。
func (a *app) tabBarButtons(w *workspace) {
	c := ui.Current()
	if a.state.GitInTabBar && a.gitBranch(w) != "" {
		a.branchButton(w)
	}
	if a.state.GitInTabBar && a.gitBranch(w) != "" {
		// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
		b := iconButton(iconGitLog, a.withKey(L().GitLogTitle(), "gitLog"))
		if a.logPanelOpen() {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			b.Background(colors(c.Theme()).tint)
		}
		b.OnClick(func() {
			a.toggleLogPanel(w)
		})
		a.changesButton(w)
	}
	// 图片、技能与工具、命令速查跟着会话走，放在终端右上角（sessionButtons）；历史按项目，在文件栏里
	// 文件栏开关始终浮在工作区右上角（见 main），这里按文件栏当前槽宽连续互补留位，避免按钮跳动。
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if reserve := max(0, buttonBox()-a.filesPanelSlotW); reserve > 0 {
		// TODO(mygo 1.0): .Width(reserve) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(style.Width(reserve), style.NoShrink(true))
	}
}

// 会话按钮那一列离右边 findBarRight-sessionColGap：盖在右上角的终端查找栏右移 sessionColWidth 就让开了它，
// 两者之间留 sessionColGap
const (
	sessionColPad = 2
	sessionColGap = 12
)

// sessionColWidth 是会话按钮那一列的宽度。
func sessionColWidth() float32 { return buttonBox() + 2*sessionColPad }

// sessionButtons 是 agent 终端右上角竖排的一组按钮，都跟着这个会话走：worker 回到它的任务、
// 这个会话粘贴过的图片、用到的技能与工具、这家 agent 的命令速查。放在终端里而不是标签栏，标签多时也看得出是哪个会话的。
// 它盖在终端内容上：鼠标不在上面时变淡；底部的箭头收成贴着右边缘的小把手，点把手再展开（记在 ui.json）。
// rightmost 是这一格贴着主区域右边（没分栏，或最右一格）：右侧面板开着时会盖住它的右上角，
// 这一列跟着面板滑入往左让开，停在面板左边。
func (a *app) sessionButtons(cur *terminalInfo, rightmost bool) {
	task := a.taskByWorker(cur.ID)
	if cur.Agent == "" && task == nil {
		return
	}

	toggle := func() {
		a.state.SessionButtonsHidden = !a.state.SessionButtonsHidden
		a.saveState()
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if a.state.SessionButtonsHidden {
		label := L().TabShowSessionButtons()
		h := ui.Box().Key("session-handle").Style(style.Position(style.Absolute), style.Top(10), style.Right(-4), style.Width(16), style.Height(34), style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center), style.Background(style.Palette.
			Surface)).Label(label).Tooltip(label)
		fg := style.Palette.TextMuted
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if h.Hovered() {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			h.Background(style.Palette.SurfaceHover)
			fg = style.Palette.Text
		}
		h.Children(func() {
			// 箭头朝左，指向要展开的方向；往左挪一点，避开伸到边外的那部分
			// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
			ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(fg), style.Margin(0, 4, 0, 0)).Rotate(180)
		})
		h.OnClick(func() {
			toggle()
		})
		return
	}
	right := float32(findBarRight - sessionColGap)
	if rightmost && a.panelShown > 0 {
		right += a.panelShown * (panelWidth + sessionColGap)
	}
	col := ui.Column().Key("session-buttons").Style(style.Position(style.Absolute), style.Top(8), style.Right(right), style.Gap(2), style.Padding(sessionColPad), style.Radius(rControl), style.Background(style.Palette.Surface)) // 不透明：挡住底下的终端文字，不描边也和终端分得开
	// 鼠标不在上面、也没打开它的面板时变淡，底下的字透得出来
	ours := a.state.RightPanel == panelImages || a.state.RightPanel == panelUsage || a.state.RightPanel == panelCheat
	opacity := float32(0.5)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if col.Hovered() || ours {
		opacity = 1
	}
	// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	col.Style(ui.LiveOpacity(col.AnimateTo("fade", opacity, ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut})))
	col.Children(func() {
		// 这一列的按钮不带悬停提示：它们贴着终端内容，提示会盖住旁边的字
		// worker 按来源返回：agent 派发的回到派发方会话，群聊成员回到群聊，定时任务回到对应定时任务
		if task != nil {
			if w, coord := a.coordinatorTerminal(task); coord != nil {
				// TODO(mygo 1.0): quietIconButton no longer takes a context: give the key to the element it makes with .Key
				quietIconButton(iconTasks, L().TabBackToDispatcher(), buttonBox(), iconSize).OnClick(func() {
					a.openTerminal(w.ID, coord.ID)
				})
			} else if task.DiscussionID != "" && a == a.windowOwner() {
				// TODO(mygo 1.0): quietIconButton no longer takes a context: give the key to the element it makes with .Key
				quietIconButton(iconDiscussion, L().DiscOpen(), buttonBox(), iconSize).OnClick(func() {
					a.openDiscussion(task.DiscussionID)
				})
			} else if task.ScheduleID != "" {
				// TODO(mygo 1.0): quietIconButton no longer takes a context: give the key to the element it makes with .Key
				quietIconButton(iconSchedule, L().SchedTitle(), buttonBox(), iconSize).OnClick(func() {
					a.openSchedule(task.ScheduleID)
				})
			}
		}
		if media.Supported(cur.Agent) {
			a.panelButton(panelImages, iconImage, L().TabSessionImages())
		}
		if cur.Agent != "" {
			a.panelButton(panelUsage, iconExtensions, L().TabSessionTools())
			a.panelButton(panelCheat, iconSlash, L().TabCheatSheet())
		}
		a.pluginSessionDeviceButton(cur)
		hline().Style(style.Margin(2, 4))
		// TODO(mygo 1.0): quietIconButton no longer takes a context: give the key to the element it makes with .Key
		quietIconButton(iconChevron, L().TabHideSessionButtons(), buttonBox(), iconSize-4).OnClick(func() {
			toggle()
		})
	})
}

// terminalSizeHeld 判断第 i 格终端当前是否被手机或另一台电脑占着尺寸，返回占用方类型和展示名。
// 只读查看端隐藏尺寸收回入口，避免展示可写提示和触发门禁报错。
func (a *app) terminalSizeHeld(pane int, term *terminalInfo) (kind, label string, held bool) {
	if term == nil || !a.request().canWrite() {
		return "", "", false
	}
	if term.PhoneSized {
		return "phone", "", true
	}
	selfID := ""
	if a.host != nil {
		if c := a.host.snapshot().Client; c != nil && c.Desktop != nil {
			selfID = c.Desktop.ClientID
		}
	}
	if term.SizeOwnerKind == "desktop" && term.SizeOwnerID != "" && selfID != "" && term.SizeOwnerID != selfID {
		return "desktop", term.SizeOwnerLabel, true
	}
	if pane >= 0 && pane < len(a.panes) {
		if v := a.panes[pane]; v != nil && v.id == term.ID && v.conn != nil && v.conn.SizePinned() {
			k, lbl := v.conn.SizeOwner()
			if k == "" {
				k = "phone"
			}
			return k, lbl, true
		}
	}
	return "", "", false
}

// sizeHeldBar 是终端上方的一行：手机或另一台电脑正控制这个终端的尺寸；
// 本端仍可直接输入，也可以一键把尺寸切回当前窗口。
func (a *app) sizeHeldBar(id, kind, label string) {
	c := ui.Current()
	t := c.Theme()
	p := colors(t)
	m := L()
	icon := iconPhone
	msg := m.TermPhoneSized()
	btn := m.TermReclaimSize()
	if kind == "desktop" {
		icon = iconHost
		if label != "" {
			msg = m.TermDesktopSized(label)
		} else {
			msg = m.TermDesktopSizedUnnamed()
		}
		btn = m.TermFitThisWindow()
	}
	// TODO(mygo 1.0): .Background(p.band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key("phone-sized").Style(style.Height(sz(32)), style.NoShrink(true), style.Padding(0, 8, 0, 16), style.Gap(8), style.Align(style.Center), style.Background(p.band), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
		ui.Icon(icon).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Accent), style.NoShrink(true))
		ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
		ui.Spacer()
		pressable(textButton(btn)).OnClick(func() {
			a.reclaimSize(m, id)
		})
	})
}

// missingBar 是目录不在了、但还开着终端或文件时，标签栏下面的一条提示。
func (a *app) missingBar(w *workspace) {
	c := ui.Current()
	t, m := c.Theme(), L()
	p := colors(t)
	// TODO(mygo 1.0): .Background(p.band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key("missing").Style(style.Height(sz(32)), style.NoShrink(true), style.Padding(0, 8, 0, 16), style.Gap(8), style.Align(style.Center), style.Background(p.band), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
		ui.Icon(iconInfo).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Danger), style.NoShrink(true))
		ui.Text(m.TabMissingFolder(shortPath(w.Path))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1)).Tooltip(w.Path)
		ui.Spacer()
		pressable(textButton(m.TabLocateFolder())).OnClick(func() {
			a.relocateWorkspace(m, *w)
		})
		pressable(textButton(missingRemoveLabel(m, w))).OnClick(func() {
			a.askRemoveMissing(m, *w)
		})
	})
}

// missingActions 是空工作区页在目录不在了时代替启动按钮的说明和操作。
func (a *app) missingActions(w *workspace) {
	c := ui.Current()
	t, m := c.Theme(), L()
	ui.Column().Style(style.Gap(12), style.Padding(16), style.Radius(rCard), style.Background(soft(t, style.Palette.Danger))).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Icon(iconInfo).Style(style.FontSize(smallIcon()), style.TextColor(style.Palette.Danger), style.NoShrink(true))
			ui.Text(m.TabMissingTitle()).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
		})
		ui.Text(m.TabMissingBody()).
			Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
		ui.Row().Style(style.Gap(8)).Children(func() {
			pressable(accentButton(m.TabLocateFolder())).OnClick(func() {
				a.relocateWorkspace(m, *w)
			})
			pressable(textButton(missingRemoveLabel(m, w))).OnClick(func() {
				a.askRemoveMissing(m, *w)
			})
		})
	})
}

// missingRemoveLabel：项目目录不在时移除的是整个项目。
func missingRemoveLabel(m locales.Messages, w *workspace) string {
	if w.Kind == "main" {
		return m.SidebarRemoveProject()
	}
	return m.TabRemoveFromPosse()
}

// reclaimSize 让常驻进程放掉手机对终端尺寸的占用，按窗口的尺寸重排。
func (a *app) reclaimSize(m locales.Messages, id string) {
	r := a.request()
	if !r.mayWrite() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 5*time.Second)
		defer cancel()
		if err := r.invoke(ctx, "terminal.reclaimSize", map[string]any{"terminal": id}, nil); err != nil {
			r.update(func() { a.err = m.TermReclaimError(errtext.Text(err)) })
			return
		}
		r.update(func() {
			selfID := ""
			if r.client != nil && r.client.Desktop != nil {
				selfID = r.client.Desktop.ClientID
			}
			for i := range a.workspaces {
				for j := range a.workspaces[i].Terminals {
					if a.workspaces[i].Terminals[j].ID == id {
						a.workspaces[i].Terminals[j].PhoneSized = false
						if selfID != "" {
							a.workspaces[i].Terminals[j].SizeOwnerKind = "desktop"
							a.workspaces[i].Terminals[j].SizeOwnerID = selfID
						}
					}
				}
			}
		})
	}()
}

// mainBody 是标签栏下面的内容：终端、编辑器或空工作区，浮层面板浮在它上面。
func (a *app) mainBody(w *workspace, cur *terminalInfo) {
	// 右侧面板、Git 日志这些浮在标签栏下面，不挤压终端：终端宽度一变，程序就要按新列数重排输出。
	// 这一层不接指针，底下的各格照常点得到
	// TODO(mygo 1.0): .Top(titleHeight()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Top(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	body := ui.Column().Key("overlays").Style(style.Position(style.Absolute), style.Top(titleHeight()), style.Left(0), style.Right(0), style.Bottom(0)).PassThrough(true)
	if a.state.RightPanel != "" {
		a.lastPanel = a.state.RightPanel
	}
	// 打开时滑入淡入，关闭时反向；关掉后动画走完才移除，所以画的是最后打开的那个面板
	target := float32(0)
	if a.state.RightPanel != "" {
		target = 1
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	shown := body.AnimateTo("panel", target, ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
	a.panelShown = shown
	body.Children(func() {
		a.logPanel(w, body)
		a.branchPopupView(w)
		if shown < 0.01 {
			return
		}
		var panel ui.Element
		drawn := false
		switch a.lastPanel {
		case panelUsage:
			if cur != nil && cur.Agent != "" {
				panel, drawn = a.usagePanel(cur), true
			}
		case panelCheat:
			if cur != nil && cur.Agent != "" {
				panel, drawn = a.cheatPanel(cur), true
			}
		case panelImages:
			if cur != nil && cur.Agent != "" {
				panel, drawn = a.imagesPanel(cur), true
				a.imagePreview(body)
			}
		}
		if drawn {
			// TODO(mygo 1.0): an element's transform is attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate, s.Skew…, or s.Pose(s.Transform{…}), or ui.Transforms([]s.Transform{…}) in the order given); painting takes a ui.Matrix (p.Transform)
			// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
			panel.Style(ui.LiveOpacity(shown)).Transform(ui.Translation((1-shown)*24, 0))
			// 点面板外面任何地方都收起，这一下照常落到下面的终端或按钮上
			// TODO(mygo 1.0): PressedOutside() is gone: run the code in .OnPressOutside(func() { … })
			if a.state.RightPanel != "" && panel.PressedOutside() && !a.overPanelButton && !(a.lastPanel == panelImages && a.images.menuActive) {
				a.state.RightPanel = ""
				a.saveState()
			}
		}
	})
}

// termPane 画主区域的一格终端：终端视图，和浮在它上面的右键菜单、启动提示、会话按钮、查找栏、链接卡片。
func (a *app) termPane(i int, cur *terminalInfo) {
	v := a.panes[i]
	// 留一点内边距，文字不贴边；舒展模式下略放宽内边距提升呼吸感
	area := ui.Box().Key(i).Style(style.Grow(1), style.Background(style.Palette.Background)).Ref(&a.termAreaRef[i])
	if normalizePaneDensity(a.windowOwner().state.PaneDensity) == paneDensityComfortable {
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		area.Padding(8, 8, 6, 12)
	} else {
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		area.Padding(6, 4, 2, 12)
	}
	v.dir = v.term.Dir()
	v.term.SetResizeDeferred(a.paneResizeDeferred())
	area.Children(func() {
		tv := terminal.View(v.term).Key(v.id).Style(style.Width(style.Fill), style.Height(style.Fill))
		// 分栏时只有焦点格自动拿焦点：几格都要的话谁拿到看搭界面的顺序
		if i == a.pane {
			tv.AutoFocus()
		}
		if a.focusTerm && i == a.pane {
			a.focusTerm = false
			if a.renaming == "" {
				// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
				tv.Focus()
			}
		}
		// 右键菜单由终端插件交来位置，Posse 自己画（termMenu）；同帧固定一次只读/选区快照防双遍构建错位
		if a.termCtxID == v.id {
			readOnly, sel := false, ""
			if a.termCtx.open && v.term != nil {
				readOnly, sel = v.term.ReadOnly(), v.term.Selection()
			}
			contextMenuAt(&a.termCtx, func(m *popMenu) { a.termMenuSnapshot(L(), m, v, v.id, readOnly, sel) })
		}
		a.startingHint(v, cur)
		a.sessionButtons(cur, a.cols[i].right)
		a.termFindBar(v, cur)
	})
	a.termDrop(area, v, cur.Agent)
	a.linkCardView(area, v.id)
	a.hoverPreviewView(area, v.id)
}

// startingHint 在程序还没画出任何内容时居中画蜂巢加载动画和"正在启动"：新开的终端要先跑完用户的
// shell 配置再启动 agent，Claude 要一两秒才画第一屏，这期间整块空白像是没反应。
// 接入后等 300ms 再显示，切到已有内容的终端时快照还没到不会闪一下；出现过内容就不再检查。
func (a *app) startingHint(v *termView, cur *terminalInfo) {
	c := ui.Current()
	const settle, giveUp = 300 * time.Millisecond, 20 * time.Second
	if v.painted || !cur.Running {
		return
	}
	since := time.Since(v.attached)
	if since > giveUp || strings.TrimSpace(v.term.Text()) != "" {
		v.painted = true
		return
	}
	// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
	c.After(100 * time.Millisecond)
	if since < settle {
		return
	}

	name := L().TermName()
	if cur.Agent != "" {
		name = agentTitle(cur.Agent)
	}
	label := L().TermStarting(name)
	ui.Box().Key("starting-hint").Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorDefault)).Children(func() {
		ui.Column().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
			posseLoader(tileLarge(), style.Palette.Accent, c.Preferences().ReduceMotion)
			ui.Text(label).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
		})
	})
}

// firstRun 是还没有项目时的引导：空界面是去行动的邀请。
func (a *app) firstRun() {
	c := ui.Current()
	t, m := c.Theme(), L()
	ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		emptyCard().Style(style.MaxWidth(440), style.Padding(24), style.Gap(16)).Children(func() {
			tile(iconHexOutline, 48, soft(t, colors(t).honey), colors(t).honey)
			ui.Column().Style(style.Gap(6)).Children(func() {
				titleText(m.SidebarFirstRunTitle(), fsPage)
				ui.Text(m.SidebarFirstRunBody()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
			})
			ui.Row().Style(style.Gap(8)).Children(func() {
				pressable(accentButton(m.SidebarAddProject())).OnClick(func() {
					go a.addProject(m)
				})
			})
		})
	})
}

func (a *app) emptyWorkspace(w *workspace) {
	c := ui.Current()
	t := c.Theme()
	p := colors(t)
	// 名称、启动按钮和快捷键是一整块，在主区域里上下左右居中，名称上面不再套卡片。
	// 窗口矮时可以滚动：滚动区里不能靠 Grow 撑满，用它上一帧的高度当内容的最小高度，变了再画一帧。
	sc := ui.ScrollView().Key("empty-workspace").Style(style.Grow(1))
	// 宽度同理：主区域比 600 窄时（侧栏、右侧面板都开着）跟着收窄，启动格放不下一行就分两行
	if b := sc.LayoutBounds(); b.H != a.emptyHeight || b.W != a.emptyWidth {
		a.emptyHeight, a.emptyWidth = b.H, b.W
		// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
		c.AnimationFrame()
	}
	width := float32(600)
	if a.emptyWidth > 0 {
		width = max(min(width, a.emptyWidth-2*emptyPad), launchTileMin())
	}
	agents := a.agentChoices()
	sc.Children(func() {
		// TODO(mygo 1.0): .MinHeight(a.emptyHeight) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.MinHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Style(style.MinHeight(a.emptyHeight), style.Align(style.Center), style.Justify(style.Center), style.Padding(emptyPad)).Children(func() {
			ui.Column().Style(style.Width(width), style.Gap(16)).Children(func() {
				ui.Row().Style(style.Gap(16), style.Padding(0, 4), style.Align(style.Center)).Children(func() {
					tile(a.wsIcon(w), 52, p.tint, style.Palette.Accent)
					ui.Column().Style(style.Gap(6), style.Grow(1), style.Shrink(1)).Children(func() {
						titleText(a.workspaceTitle(L(), w), fsPage).Style(style.MaxLines(1))
						var branch func()
						// 加进来的 worktree 标题已经是分支
						if w.Branch != "" && w.Branch != w.Shown {
							branch = metaMono(iconBranch, w.Branch, "")
						}
						metaRow(metaMono(iconFolder, shortPath(w.Path), w.Path), branch)
					})
				})
				if w.Missing {
					a.missingActions(w)
					return
				}
				// TODO(mygo 1.0): .Columns(launchColumns(len(agents)+1, width, launchTileMin())) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Columns(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Columns(style.Repeat(launchColumns(len(agents)+1, width, launchTileMin()), style.Fr(1))), style.Gap(launchGap)).Children(func() {
					for _, ag := range agents {
						a.launchTile(w, ag, agentVendor(ag))
					}
					a.launchTile(w, "", a.keyText("newTerminal"))
				})
				ui.Row().Style(style.Gap(12), style.Padding(2, 4), style.Justify(style.Center), style.Wrap(true)).Children(func() {
					shortcutHint(a.keyText("newTerminal"), L().EmptyNewTerminal())
					shortcutHint(a.keyText("newWorkspace"), L().EmptyNewWorkspace())
					shortcutHint(keyActionByID("selectTab").text, L().EmptySwitchTerminal())
					if w.ID != chatVirtualID {
						shortcutHint(a.keyText("quickOpen"), L().EmptyOpenFile())
					}
				})
			})
		})
	})
}

// 空工作区页的外边距和启动格间距：算宽度和列数也用它们
const (
	emptyPad  = 24
	launchGap = 8
)

// launchTileMin 是启动格的最窄宽度：再窄图标两边贴边、"Anthropic" 放不下。跟着字号和图标大小放大。
func launchTileMin() float32 { return max(sz(96), tileLarge()+32) }

// launchColumns 是 n 个启动格在 width 里排几列（每格至少 minW）：一行放得下就一行，否则分成几行、每行个数尽量平均。
func launchColumns(n int, width, minW float32) int {
	fit := max(int((width+launchGap)/(minW+launchGap)), 1)
	if n <= fit {
		return n
	}
	rows := (n + fit - 1) / fit
	return (n + rows - 1) / rows
}

// launchTile 是空工作区里启动 agent 的一格：整卡点击按记忆/默认启动；
// 外层相对定位容器并列承载卡片本体与右上角配置按钮（不嵌套点击冒泡），右键卡片也弹出同一模型/档位浮层。
func (a *app) launchTile(w *workspace, ag, note string) {
	c := ui.Current()
	t := c.Theme()
	lm := L()
	writable := a.request().canWrite()
	name := agentTitle(ag)
	if ag == "" {
		name = lm.TermName()
	}
	canCfg := writable && agentCanConfigureModel(ag) && a.modelsSupported()
	pref := a.agentPref(ag)
	wrap := ui.Box().Key("launch-wrap-" + ag)
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	cfgOpen := ui.Local(wrap, "launch-cfg-open", func() bool { return false })
	cfgInst := ui.Local(wrap, "launch-cfg-inst", func() uint64 { return 0 })
	wasOpen := *cfgOpen
	wrap.Children(func() {
		b := ui.Column().Key("launch-"+ag).Style(style.Padding(16, 8, 16, 8), style.Gap(8), style.Radius(rCard), style.Align(style.Center)).Label(lm.TermStart(name)).Role(ui.RoleButton).Disabled(!writable)
		bg := colors(t).wash
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if writable && (b.Hovered() || *cfgOpen) {
			bg = style.Palette.SurfaceHover
		}
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
		b.Background(b.AnimateColor("bg", bg, hover))
		if writable {
			pressable(b)
		}
		b.Children(func() {
			agentTile(ag, tileLarge()).Tooltip("")
			ui.Column().Style(style.Gap(2), style.Align(style.Center)).Children(func() {
				ui.Text(name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if canCfg && !pref.isEmpty() {
					drawLaunchSummary(pref)
				} else {
					ui.Text(note).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				}
			})
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if writable && b.Clicked() {
			a.startAgentWithPref(w.ID, ag)
		}
		if canCfg {
			// TODO(mygo 1.0): .ContextMenuAsked is not in 1.0: see docs/ui/migration.md
			if _, _, ok := b.ContextMenuAsked(); ok {
				if !*cfgOpen {
					*cfgInst = launchPanelSeq.Add(1)
				}
				*cfgOpen = true
			}
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if wrap.Hovered() || *cfgOpen {
				// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
				cfgBtn := iconButtonSized(iconSliders, lm.LaunchConfigureAgent(name), compactBox(), smallIcon()).Style(style.Position(style.Absolute), style.Top(6), style.Right(6))
				if *cfgOpen {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					cfgBtn.Background(colors(t).tint)
				}
				// TODO(mygo 1.0): this handler changes *cfgOpen, *cfgInst, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(cfgBtn).OnClick(func() {
					*cfgOpen = !*cfgOpen
					if *cfgOpen {
						*cfgInst = launchPanelSeq.Add(1)
					}
				})
			}
		}
	})
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if canCfg && *cfgOpen {
		draft := ui.Local(wrap, "launch-cfg-draft", pref.clone)
		if !wasOpen {
			*draft = pref.clone()
		}
		a.agentLaunchOverlay(wrap, agentLaunchPanelOpts{
			key:            fmt.Sprintf("tile-%s-%s-%d", w.ID, ag, *cfgInst),
			agent:          ag,
			pref:           draft,
			showPrompt:     true,
			closeOnOutside: true,
			fresh:          !wasOpen,
			onLaunch: func(next agentLaunchPref, prompt string) {
				a.saveAgentPref(ag, next)
				a.startTerminalWith(w.ID, ag, a.resolvedPrefModel(ag, next), prompt)
				*cfgOpen = false
			},
			onEscape: func() { *cfgOpen = false },
		})
	}
}

func shortcutHint(keys, label string) {
	ui.Row().Style(style.Gap(6)).Children(func() {
		ui.Text(keys).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.Padding(2, 6), style.Radius(rSmall), style.Background(style.Palette.Surface))
		ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
	})
}

// tab 是第 i 格标签栏里的一个终端；active 是这格选中的，focused 表示这格是焦点格。
func (a *app) tab(w *workspace, term terminalInfo, i int, active, focused bool) {
	c := ui.Current()
	t := c.Theme()
	// 右边多留 4：左边的状态图标自带留白，两边都是 8 时文字一侧显得挤
	row := ui.Row().Key(term.ID).Style(style.Height(sz(28)), style.Padding(0, 12, 0, 8), style.Gap(6), style.Radius(rControl), style.Shrink(1), style.MaxWidth(tabMaxW))
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered := row.Hovered()
	bg := style.Transparent
	switch {
	case active:
		bg = style.Palette.SurfacePressed
	case hovered:
		bg = colors(t).wash
	}
	a.revealTab(row, i, term.ID, active)
	if active && focused && a.splitShown() {
		tabMark(row)
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	rowBg := row.AnimateColor("bg", bg, hover)
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	row.Background(rowBg)
	status := ""
	if term.AgentState != nil && term.Running || term.Lost {
		status = a.sessionStatus(term)
	}
	name, detail := a.terminalDisplay(L(), term)
	name, detail = truncate(name, 24), truncate(detail, 22)
	renaming := a.renaming == term.ID
	if renaming && !active {
		// 用快捷键切走了：按现在输入的保存
		a.finishRename(L(), term)
		renaming = false
	}
	if renaming {
		// TODO(mygo 1.0): .Border is an attribute now: put s.BorderWidth(…), s.BorderColor(…) in the element's Style, given a signal or a function of the state
		row.Border(focusRing, style.Palette.Focus)
	}
	waiting := status == agent.StatusWaiting
	iconAgent := displayAgent(term)
	hasTile := hasSessionTile(term)
	showClose := hovered
	showName := term.Agent == "" || detail == "" && !waiting
	showDetail := !waiting && detail != ""
	if !renaming {
		// 自己按字宽截断再交给排版：排版按分到的宽度截，末尾会空出将近一个汉字，标签不收紧
		used, items := float32(8+12), 0
		add := func(w float32) { used += w; items++ }
		if status != "" || !hasTile {
			add(smallIcon())
		}
		if hasTile {
			add(smallIcon())
		}
		if waiting {
			// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
			tw, _ := c.MeasureText(0, ui.Span{Text: L().TermPending(), Style: style.FontSize(fsSmall)})
			add(tw)
		}
		var nw, dw float32
		if showName {
			nw, _ = c.MeasureText(0, ui.Span{Text: name, Style: style.FontSize(fsSmall)})
			add(nw)
		}
		if showDetail {
			dw, _ = c.MeasureText(0, ui.Span{Text: detail, Style: style.FontSize(fsSmall)})
			add(dw)
		}
		natural := used + float32(max(items-1, 0))*6
		if natural > tabMaxW {
			avail := tabMaxW - (natural - nw - dw) - 1
			if showName {
				name = fitText(name, fsSmall, avail)
				nw, _ = c.MeasureText(0, ui.Span{Text: name, Style: style.FontSize(fsSmall)})
				avail -= nw
			}
			if showDetail {
				detail = fitText(detail, fsSmall, avail)
				showDetail = detail != ""
			}
		}
	}
	row.Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if status != "" {
			a.statusIcon(term.ID, status, smallIcon())
		} else if !hasTile {
			ui.Icon(iconTerminal).Style(style.FontSize(smallIcon()), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		}
		// agent 终端（含已固定会话退出回 shell 后保留原身份或带固定/飞书角标的终端）用色块图标；还没有标题时照旧写名字，标签不至于只剩图标。
		// 图标和左边的状态格一样大
		if hasTile {
			a.sessionTerminalTile(term, iconAgent, smallIcon(), term.Pinned, false, term.Lark, rowBg.Over(colors(t).band))
		}
		if renaming {
			a.renameInput(term)
			return
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if showName {
			tabText(ui.Text(name).Style(style.FontSize(fsSmall), style.Shrink(1), style.SingleLine(true)), active)
		}
		// 待处理时只显示这个提示，标题让位，标签不至于挤成一串
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if waiting {
			// 字号、字重和别的标签标题一样，只用琥珀色区分
			label := ui.Text(L().TermPending()).Style(style.FontSize(fsSmall), style.NoShrink(true))
			tabText(label, active)
			// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
			label.TextColor(colors(t).honey)
		} else if showDetail {
			title := ui.Text(detail).Style(style.FontSize(fsSmall), style.Shrink(1), style.SingleLine(true))
			if term.Agent != "" {
				tabText(title, active)
			} else {
				// TODO(mygo 1.0): .Margin is an attribute now: put s.Margin(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
				title.TextColor(style.Palette.TextMuted).Margin(0, 0, cjkLift, 0)
			}
		}
		// 关闭按钮只在悬停时出现（选中的也一样），平时省下这一格多放标题，切换标签时宽度也不变
		if !showClose {
			return
		}
		// x 浮在右端盖住标题末尾，不占排版位置：悬停时标签不变宽，后面的标签不跟着动。
		// 底下先垫标签栏的底色再叠标签的底色（悬停的底是半透明的），左边一段渐隐进标题
		band := colors(t).band
		ui.Row().Key("close-over").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(2), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Width(12), style.Height(miniBox()), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
				fadeIn(p, r, band, rowBg)
			})
			ui.Box().Style(style.Width(miniBox()), style.Height(miniBox()), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
				p.Fill(r, band, 0)
				p.Fill(r, rowBg, 0)
			}).Children(func() { a.tabClose(term) })
		})
	})
	// 改名时不能拖：在输入框里拖着选文字会变成拖标签
	if !renaming {
		a.reorderableTab(row, w, term.ID, i)
	}
	row.OnClick(func() {
		if i == a.parkedPreviewCol(w) {
			a.clearParkedPreview()
		}
		a.selectKey(w, term.ID, true)
	})
	// 双击改名，和 iTerm、Ghostty 一样
	// TODO(mygo 1.0): DoubleClicked() is gone: use .OnPointer and the event's click count
	if row.DoubleClicked() && !renaming {
		a.startRename(L(), term)
	}
	// 中键关闭，和浏览器、Orca 一样
	// TODO(mygo 1.0): .MiddleClicked is not in 1.0: see docs/ui/migration.md
	if row.MiddleClicked() {
		a.askClose(L(), term)
	}
	row.Tooltip(tabTooltipWith(L(), term, a.defaultTaskTitle(term)))
	contextMenu(row, func(m *popMenu) { a.tabMenu(L(), m, w, term) })
}

// tabClose 是终端标签上的关闭按钮。
func (a *app) tabClose(term terminalInfo) {
	closeBtn := ui.Box().Key("close").Style(style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Label(L().TermClose()).Tooltip(a.withKey(L().TermClose(), "closeTab"))
	closeBg := style.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if closeBtn.Hovered() {
		closeBg = style.Palette.SurfacePressed
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	closeBtn.Background(closeBtn.AnimateColor("bg", closeBg, hover))
	closeBtn.Children(func() { ui.Icon(iconClose).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted)) })
	closeBtn.OnClick(func() {
		a.askClose(L(), term)
	})
}

// tabTooltipWith 是终端标签的悬停提示：完整的名字和标题，标签上只有图标或标题被截断时看得到全文。
func tabTooltipWith(m locales.Messages, t terminalInfo, fallback string) string {
	name := agentTitle(t.Agent)
	title := t.Name
	if title == "" {
		title = sessionTitleOf(t)
	}
	if title == "" {
		title = fallback
	}
	if title == "" {
		title = termFallbackTitle(t)
	}
	switch {
	case name == "" && title == "":
		return m.TermName()
	case name == "":
		return title
	case title == "" || strings.EqualFold(title, name) || title == "Claude Code":
		return name
	}
	return name + "\n" + title
}

// tabMenu 是终端标签的右键菜单：关闭这个、其他的、右边的终端（照 Orca）；文件标签不受影响。
func (a *app) tabMenu(l locales.Messages, m *popMenu, w *workspace, term terminalInfo) {
	a.sessionMenu(l, m, term, nil)
	m.Separator()
	a.columnMenu(l, m, w, term.ID)
	m.Separator()
	if m.Item(l.CommonClose()).Icon(iconClose).Keys(a.keyText("closeTab")).Chosen() {
		a.askClose(l, term)
	}
	open := a.openTerminals(w)
	i := slices.IndexFunc(open, func(t terminalInfo) bool { return t.ID == term.ID })
	if i < 0 {
		return
	}
	others := slices.Concat(open[:i], open[i+1:])
	right := slices.Clone(open[i+1:])
	if m.Item(l.TabCloseOthers()).Disabled(len(others) == 0).Chosen() {
		a.askCloseAll(l, others)
	}
	if m.Item(l.TabCloseRight()).Disabled(len(right) == 0).Chosen() {
		a.askCloseAll(l, right)
	}
}

// sessionMenu 是终端标签和侧栏会话行右键菜单共有的几项：固定、快速重启、改名、复制引用和各个 ID、聊天会话的文件夹。
// reveal 在开始改名前调用（侧栏里要先切到这个会话），为 nil 时不调。
func (a *app) sessionMenu(l locales.Messages, m *popMenu, term terminalInfo, reveal func()) {
	canWrite := a.request().canWrite()
	topGroup := false
	if (term.Agent != "" || term.Pinned) && !term.Parked && canWrite && a.supportsPin() {
		label := l.TabPin()
		if term.Pinned {
			label = l.TabUnpin()
		}
		if m.Item(label).Icon(iconPin).Chosen() {
			go a.request().pinTerminal(term.ID, !term.Pinned, term.Pinned && !term.Parked)
		}
		topGroup = true
	}
	if !term.Parked && canWrite && a.supportsRestart() {
		if m.Item(l.TabQuickRestart()).Icon(iconRefresh).Disabled(a.restarting[term.ID]).Chosen() {
			a.restartTerminal(term)
		}
		topGroup = true
	}
	if topGroup {
		m.Separator()
	}
	if !term.Parked || canWrite {
		if m.Item(l.TabRename()).Icon(iconPencil).Chosen() {
			if reveal != nil {
				reveal()
			}
			a.startRename(l, term)
		}
		if term.Name != "" && m.Item(l.TabResetName()).Icon(iconRollback).Chosen() {
			a.renameTerminal(term.ID, "")
		}
		m.Separator()
	}
	task := a.taskByWorker(term.ID)
	if m.Item(l.TabCopyRef()).Icon(iconCopy).Chosen() {
		writeClipboard(tabRef(l, term, task))
	}
	if m.Item(l.TabCopyTerminalId()).Icon(iconCopy).Chosen() {
		writeClipboard(term.ID)
	}
	if task != nil && m.Item(l.TabCopyTaskId()).Icon(iconCopy).Chosen() {
		writeClipboard(task.ID)
	}
	if sid := sessionID(term); sid != "" && m.Item(l.TermCopySessionId()).Icon(iconCopy).Chosen() {
		writeClipboard(sid)
	}
	a.chatFolderMenu(l, m, term)
}

// tabRef 是标签右键「复制引用」的一行字：贴给 agent 时带上每个 ID 是什么、用哪条命令看，不用它再去查。
func tabRef(m locales.Messages, t terminalInfo, task *taskInfo) string {
	// 不用 fullLabel：它对退出了的终端把标题换成「已退出」，引用里要的正是跑完的会话叫什么
	name, title := agentTitle(t.Agent), termTitle(t)
	switch {
	case name == "" && title != "":
		name = title
	case name == "":
		name = m.TermName()
	case title != "" && !strings.EqualFold(title, name) && title != "Claude Code":
		name = m.TabRefNamed(name, title)
	}
	parts := []string{m.TabRefTerminal(t.ID)}
	if task != nil {
		parts = append(parts, m.TabRefTask(task.ID))
	}
	if sid := sessionID(t); sid != "" {
		parts = append(parts, m.TabRefSession(sid))
	}
	return m.TabRefLine(name, strings.Join(parts, m.TabRefSeparator()))
}

// displayAgent 返回侧栏、标签栏和内存浮窗绘制图标用的 agent 名：
// 仅已固定会话退出回 shell 后保留上次的 ExitedAgent，未固定会话回到普通终端样式。
func displayAgent(t terminalInfo) string {
	if t.Agent != "" {
		return t.Agent
	}
	if t.Pinned {
		return t.ExitedAgent
	}
	return ""
}

// hasSessionTile 报告终端标签和内存浮窗是否使用带品牌色块/角标的图标，而不是裸终端符号。
func hasSessionTile(t terminalInfo) bool {
	return displayAgent(t) != "" || t.BotID != "" || t.Pinned || t.Lark
}

func sessionID(t terminalInfo) string {
	if t.AgentState != nil && t.AgentState.SessionID != "" {
		return t.AgentState.SessionID
	}
	return t.SessionID
}

// revealTab 在标签刚变成当前的那一帧把它滚进可见范围：标签多了要左右滚动时，切过去的那个不会藏在外面。
// 只在切换时滚一次，用户自己滚开了不拉回来。
func (a *app) revealTab(row ui.Element, i int, id string, active bool) {
	if active && i < maxColumns && a.shownTab[i] != id {
		a.shownTab[i] = id
		// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
		row.ScrollIntoView()
	}
}

// tabText 是标签上的主文字：没选中时用次要色。中文字形在行框里偏下，提半个像素才看着居中。
// 选中不加粗：长标题缩到标签最大宽度时，加粗的字截断的位置不同，切换时文字会跳。
// tabMaxW 是终端标签的最大宽度，不随字号缩放。
const tabMaxW = 260

// fitText 把 s 截到 size 字号下不超过 maxW 宽，截了的末尾带省略号；连省略号都放不下时是空串。
func fitText(s string, size, maxW float32) string {
	c := ui.Current()
	width := func(s string) float32 {
		// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
		w, _ := c.MeasureText(0, ui.Span{Text: s, Style: style.FontSize(size)})
		return w
	}
	if width(s) <= maxW {
		return s
	}
	r := []rune(strings.TrimSuffix(s, "…"))
	lo, hi := 0, len(r) // 二分找能放下的最长前缀
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if width(strings.TrimRight(string(r[:mid]), " ")+"…") <= maxW {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 && width("…") > maxW {
		return ""
	}
	return strings.TrimRight(string(r[:lo]), " ") + "…"
}

func tabText(e ui.Element, active bool) {
	// TODO(mygo 1.0): .Margin is an attribute now: put s.Margin(…) in the element's Style, given a signal or a function of the state
	e.Margin(0, 0, cjkLift, 0)
	if !active {
		// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
		e.TextColor(style.Palette.TextMuted)
	}
}

// tabLabel 返回标签的名字和补充说明（会话名，没有时是终端标题），分开显示而不是用分隔符拼接。
// 标签宽度跟着文字走，所以截短；侧栏行宽是定的，用不截短的 fullLabel，放不下才由排版截。
func tabLabel(m locales.Messages, t terminalInfo) (string, string) {
	name, detail := fullLabel(m, t)
	return truncate(name, 24), truncate(detail, 22)
}

// fullLabel 同 tabLabel，不截短。
func fullLabel(m locales.Messages, t terminalInfo) (string, string) {
	name, title := agentTitle(t.Agent), termTitle(t)
	detail := ""
	switch {
	case name == "" && title != "":
		name = title
	case name == "":
		name = m.TermName()
	case title != "" && !strings.EqualFold(title, name) && title != "Claude Code":
		detail = title
	}
	// 还没恢复或已固定休眠的照旧写原来的名字
	if !t.Running && !t.Lost && !t.Parked {
		detail = m.TermExited()
	}
	return name, detail
}

// sessionTitleOf 返回终端的显式会话标题：运行中取 AgentState.Title，退出或未恢复时取保留的 SessionTitle。
func sessionTitleOf(t terminalInfo) string {
	if t.AgentState != nil && t.AgentState.Title != "" {
		return t.AgentState.Title
	}
	return t.SessionTitle
}

// termTitle 是终端的标题：用户改的名字优先，其次会话标题，最后是退出兜底标题或终端标题。
func termTitle(t terminalInfo) string {
	if t.Name != "" {
		return t.Name
	}
	if title := sessionTitleOf(t); title != "" {
		return title
	}
	return termFallbackTitle(t)
}

func termFallbackTitle(t terminalInfo) string {
	if t.FallbackTitle != "" {
		return t.FallbackTitle
	}
	return bareTitle(t)
}

// bareTitle 是去掉 agent 状态前缀（✳、转圈符）的终端标题。
func bareTitle(t terminalInfo) string {
	return agent.BareTitle(t.Title)
}

// displayName 是工作区的显示名：主工作区就是项目本身。
func displayName(w *workspace) string {
	if w.Kind == "main" {
		return w.Project
	}
	if w.Shown != "" {
		return w.Project + "/" + w.Shown
	}
	return w.Label
}

func (a *app) workspaceTitle(m locales.Messages, w *workspace) string {
	if w == nil {
		return ""
	}
	// TODO(mygo 1.0): title reads ui.Current() itself in 1.0, where this call gave it a context taken elsewhere: call it while that window's view, handlers or effects run, or keep the context in a parameter of another type
	return w.title(a.isChatProject(w.ProjectID))
}

func (w *workspace) title(m locales.Messages, scratch bool) string {
	if w.ID == chatVirtualID || scratch && w.Kind == "main" {
		return m.ChatTitle()
	}
	if scratch {
		return m.ChatTitle() + "/" + cmp.Or(w.Shown, w.Name)
	}
	return displayName(w)
}

func agentTitle(agent string) string {
	switch agent {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "grok":
		return "Grok"
	case "antigravity":
		return "Antigravity"
	}
	return agent
}

// agentVendor 是空工作区启动格里 agent 名字下面的一行小字。
func agentVendor(agent string) string {
	switch agent {
	case "claude":
		return "Anthropic"
	case "codex":
		return "OpenAI"
	case "grok":
		return "xAI"
	case "antigravity":
		return "Google"
	}
	return ""
}

// --- 控件

// pressable 给按钮按下时 0.98 的缩放反馈。
func pressable(e ui.Element) ui.Element {
	scale := float32(1)
	// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
	if e.Pressed() {
		scale = 0.98
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.NewAnimated) or animate the element's style with ui.Animate(…) (see docs/ui/migration.md#animation)
	s := e.AnimateWith("press", scale, 100*time.Millisecond, ui.EaseOut)
	// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
	return e.Scale(s, s)
}

// iconButton 是只有图标的无边框按钮，大小跟着设置里的图标大小（buttonBox、iconSize）。
func iconButton(icon *ui.SVG, label string) ui.Element {
	return iconButtonSized(icon, label, buttonBox(), iconSize)
}

func iconButtonSized(icon *ui.SVG, label string, box, glyph float32) ui.Element {
	return quietIconButton(icon, label, box, glyph).Tooltip(label)
}

// toggleIconButton 是带开关状态的小图标按钮（图片的棋盘格、改动页的按目录分组），开着时垫强调色淡底；
// 返回这一帧是否被点了。
func toggleIconButton(key string, icon *ui.SVG, label string, on bool) bool {
	return toggleIconButtonSized(key, icon, label, on, compactBox(), fsBody, rRow)
}

// toggleIconButtonSized 同 toggleIconButton，方框、图标和圆角自定（顶栏里和 iconButton 一样大）。
func toggleIconButtonSized(key string, icon *ui.SVG, label string, on bool, box, glyph, radius float32) bool {
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	return toggleIconBox(key, icon, label, on, box, glyph, radius).Clicked()
}

// toggleIconBox 画 toggleIconButtonSized 的按钮并返回它，好接 menuButton。
func toggleIconBox(key string, icon *ui.SVG, label string, on bool, box, glyph, radius float32) ui.Element {
	c := ui.Current()
	t := c.Theme()
	b := ui.Box().Key(key).Style(style.Width(box), style.Height(box), style.Radius(radius), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Role(ui.RoleButton).Label(label).Tooltip(label).Checked(on)
	bg, fg := style.Transparent, style.Palette.TextMuted
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case on:
		bg, fg = colors(t).tint, style.Palette.Accent
	case b.Hovered():
		bg, fg = style.Palette.SurfaceHover, style.Palette.Text
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(glyph), style.TextColor(fg)) })
	return b
}

// quietIconButton 是不带悬停提示的图标按钮，用在一眼认得出、提示反而挡视线的地方（终端右上角的会话按钮）。
func quietIconButton(icon *ui.SVG, label string, box, glyph float32) ui.Element {
	b := ui.Box().Style(style.Width(box), style.Height(box), style.Radius(box/4), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Label(label)
	bg, fg := style.Transparent, style.Palette.TextMuted
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		bg, fg = style.Palette.SurfaceHover, style.Palette.Text
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	pressable(b)
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(glyph), style.TextColor(fg)) })
	return b
}

// --- 对话框

func (a *app) confirmDialog() {
	// 点遮罩不关，免得误点丢掉要确认的事；取消按钮和 Esc 照常关
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep a.confirming in a *ui.Signal and pass it
	// TODO(mygo 1.0): .ClickedOutside is not in 1.0: see docs/ui/migration.md
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ui.Modal(&a.confirming, func() {
		ui.Column().Style(style.Width(340), style.Gap(8)).Children(func() {
			titleText(a.confirmTitle, fsTitle)
			if a.confirmBody != "" {
				ui.Text(a.confirmBody).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			}
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				// 键盘：打开时选中取消（关闭、删除这类确认误按回车也不出事），←→ 和 Tab 换按钮，回车、空格按下选中的
				var cancel ui.Element
				if a.confirmDo != nil {
					cancel = confirmButton(pressable(textButton(L().CommonCancel()))).AutoFocus()
					cancel.OnClick(func() {
						a.confirming = false
					})
				}
				var alt ui.Element
				if a.confirmAltDo != nil {
					alt = confirmButton(pressable(textButton(a.confirmAltVerb)))
					alt.OnClick(func() {
						a.confirming = false
						go a.confirmAltDo()
					})
				}
				ok := confirmButton(pressable(accentButton(a.confirmVerb)))
				if a.confirmDo == nil || (a.confirmAltDo != nil && !a.confirmFocusCancel) {
					ok.AutoFocus()
				}
				// TODO(mygo 1.0): this handler changes a.confirming, a.confirmCancel, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				ok.OnClick(func() {
					a.confirming = false
					a.confirmCancel = nil
					if a.confirmDo != nil {
						go a.confirmDo()
					}
				})
				if a.confirmDo != nil && a.confirmAltDo != nil {
					// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
					if cancel.Shortcut(0, ui.KeyRight) {
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						alt.Focus()
					}
					if alt.Shortcut(0, ui.KeyLeft) {
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						cancel.Focus()
					}
					if alt.Shortcut(0, ui.KeyRight) {
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						ok.Focus()
					}
					if ok.Shortcut(0, ui.KeyLeft) {
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						alt.Focus()
					}
				} else if a.confirmDo != nil {
					if cancel.Shortcut(0, ui.KeyRight) {
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						ok.Focus()
					}
					if ok.Shortcut(0, ui.KeyLeft) {
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						cancel.Focus()
					}
				}
			})
		})
	}).ClickedOutside() {
		a.confirming = true
	}
	if !a.confirming {
		a.cancelConfirmation()
	}
}

// confirmButton 给确认框的按钮画选中框：打开时焦点不是从键盘来的，mygo 自己的聚焦框不画，这里一直画。
func confirmButton(b ui.Element) ui.Element {
	b.FocusRing(false)
	if b.Focused() {
		// 和按钮隔一道缝，强调色的按钮上也看得出
		b.DrawOver(func(p *ui.Painter, r ui.Rect) {
			// TODO(mygo 1.0): p.FocusRing takes one radius in 1.0, not four: p.FocusRing(r, radius) (was [4]float32{rControl, rControl, rControl, rControl})
			p.FocusRing(r, [4]float32{rControl, rControl, rControl, rControl})
		})
	}
	return b
}

func (a *app) newWorkspaceDialog() {
	c := ui.Current()
	t, m := c.Theme(), L()
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep a.creating in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&a.creating, func() {
		// 英文的 agent 选择条（"Workspace Only" 加四家带图标 agent）在 440 里偏挤，给到 480
		ui.Column().Style(style.Width(480), style.Gap(12)).Children(func() {
			titleText(m.NewWorkspaceTitle(), fsTitle)
			kind := ""
			if p := a.projectByName(a.newProject); p != nil {
				kind = p.Kind
			}
			// 不是仓库的项目目录下有仓库（Works 这种）：勾上的仓库各建一个 worktree
			var repos, picked []string
			if kind != "git" {
				repos = a.projectRepos(a.newProject)
				if a.newReposFor != a.newProject {
					a.newRepos, a.newReposFor = map[string]bool{}, a.newProject
				}
				for _, r := range repos {
					if a.newRepos[r] {
						picked = append(picked, r)
					}
				}
			}
			ui.Column().Style(style.Gap(6)).Children(func() {
				a.projectSelect(&a.newProject)
				hint := m.NewWorkspaceFolderHint()
				switch {
				case kind == "git":
					hint = m.NewWorkspaceGitHint()
				case len(picked) > 0:
					hint = m.NewWorkspaceReposHint(len(picked))
				case len(repos) > 0:
					hint = m.NewWorkspacePickReposHint()
				}
				ui.Text(hint).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				if len(repos) > 0 {
					ui.Row().Style(style.Wrap(true), style.Gap(12), style.Padding(4, 0, 0, 0)).Children(func() {
						for _, r := range repos {
							on := a.newRepos[r]
							// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep on in a *ui.Signal and pass it
							// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
							// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
							if ui.Checkbox(&on, r).Key("repo:" + r).Changed() {
								a.newRepos[r] = on
							}
						}
					})
				}
			})
			// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
			submitted := fieldInput(&a.newName, m.NewWorkspaceNamePlaceholder()).AutoFocus().Submitted()
			choices := a.newAgentChoices()
			if a.newAgent >= len(choices) {
				a.newAgent = 0
			}
			labels := agentTitles(choices)
			labels[0] = m.NewWorkspaceOnly()
			leads := make([]func(), len(choices))
			for i := 1; i < len(choices); i++ {
				ag := choices[i]
				leads[i] = func() { agentIcon(ag, smallIcon()) }
			}
			segmentedIcons(&a.newAgent, m.NewWorkspaceStartWith(), 8, leads, labels...)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if a.newAgent != 0 {
				selAg := choices[a.newAgent]
				if agentCanConfigureModel(selAg) && a.modelsSupported() {
					if a.newLaunch == nil {
						a.newLaunch = map[string]agentLaunchPref{}
					}
					pref := a.newLaunch[selAg]
					var pickerEscaped bool
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(m.LaunchModelOption()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
						ui.Spacer()
						pickerEscaped = a.dialogModelChip("newws-model-"+selAg, selAg, &pref, &a.newLaunchOpen)
					})
					a.newLaunch[selAg] = pref
					if pickerEscaped {
						// 右栏模型浮层消费 Esc 后不关闭外层新建工作区 Modal
						a.creating = true
					}
				} else {
					a.newLaunchOpen = false
				}
				// TODO(mygo 1.0): this handler changes submitted, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				fieldInput(&a.newPrompt, m.NewWorkspacePromptPlaceholder()).OnSubmit(func() {
					submitted = true
				})
			} else {
				a.newLaunchOpen = false
			}
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes a.creating, a.newLaunchOpen, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					a.creating = false
					a.newLaunchOpen = false
				})
				pressable(accentButton(m.NewWorkspaceCreate())).OnClick(func() {
					submitted = true
				})
			})
			if submitted && strings.TrimSpace(a.newName) != "" {
				a.creating = false
				a.newLaunchOpen = false
				if !a.newRequest.canWrite() {
					return
				}
				selAg := choices[a.newAgent]
				params := map[string]any{"project": a.newProject, "name": strings.TrimSpace(a.newName), "agent": selAg, "prompt": a.newPrompt}
				if agentCanConfigureModel(selAg) && a.modelsSupported() {
					pref := a.newLaunch[selAg]
					a.saveAgentPref(selAg, pref)
					lm := a.resolvedPrefModel(selAg, pref)
					if lm.Name != "" {
						params["model"] = lm.Name
					}
					if lm.Effort != "" {
						params["effort"] = lm.Effort
					}
					if lm.Fast != nil {
						params["fast"] = *lm.Fast
					}
				}
				if len(picked) > 0 {
					params["repos"] = picked
				}
				go a.newRequest.createWorkspace(m, params)
			}
		})
	})
}
