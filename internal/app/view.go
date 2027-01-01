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

// 系统切换主题时应用数据版本可能不变，保留式面板也要刷新构建时取出的颜色。
type chromeKey struct {
	rev   uint64
	theme *ui.Theme
}

func (a *app) build() {
	c := ui.Current()
	a.bindWindowCtx(c)
	// 文字输入框、编辑器这些 mygo 自己的菜单也由 Posse 自绘（sysMenuView）
	c.PresentMenus(a.presentMenu)

	vibrant := c.Vibrancy()
	c.Root().Style(style.Dynamic(func() style.Attr {
		a.sigs.track()
		if vibrant.Get() && normalizeThemeMaterial(a.windowOwner().state.ThemeMaterial) != themeMaterialSolid {
			return style.Background(style.Transparent)
		}
		return style.Attr{}
	}))

	var syncedRev uint64
	var gitPollCancel, rolesPollCancel func()
	holdSig := ui.NewSignal(uint64(0))
	hold := &dragHoldState{bump: func() {
		holdSig.Update(func(n uint64) uint64 { return n + 1 })
	}}
	setDragHold(a, hold)
	ui.OnCleanup(func() {
		clearDragHold(a, hold)
		if gitPollCancel != nil {
			gitPollCancel()
		}
		if rolesPollCancel != nil {
			rolesPollCancel()
		}
	})
	ensureSynced := func() uint64 {
		rev := a.sigs.track()
		if syncedRev != rev {
			syncedRev = rev
			a.syncFrame(c, &gitPollCancel, &rolesPollCancel)
		}
		return rev
	}
	// 首帧同步执行一次，保证初次构建树时 a.cols / a.panes / a.tree 和主题已就绪。
	ensureSynced()

	ui.Watch(a.sigs.track, func(_, _ uint64) {
		ensureSynced()
	})
	// 双击 ⇧（设置里打开）：mygo 计数单独连按两下修饰键的次数。
	ui.Watch(func() uint64 {
		_, n := c.DoubleTap()
		return n
	}, func(n, _ uint64) {
		if n == a.doubleTaps {
			return
		}
		a.doubleTaps = n
		mods, _ := c.DoubleTap()
		w := a.workspace(a.selected)
		if !a.screenSaverBlocking() && a.state.DoubleShift && mods == ui.Shift && w != nil && !a.quick.open && a.keyRec == nil && !c.ModalOpen() {
			a.openQuick(w, quickAll)
			a.markDirty()
		}
	})
	// 同步弹窗打开状态与网页菜单可用状态。
	ui.Effect(func() {
		ensureSynced()
		modalOpen := c.ModalOpen()
		// 切离工作区页面（日程/历史/群聊/技能/空页）时及时释放图片面板位图；
		// 仅在工作区内分栏或切换语言重建壳层时不中断进行中的图片操作。
		if !a.isMainWorkspaceSelected() && a.images.term != "" {
			a.closeImages()
		}
		if owner := a.windowOwner(); owner != nil {
			owner.webModalOpen = modalOpen
			webActive := a.currentWebDoc() != nil && !modalOpen
			if owner.webMenuActive != webActive {
				owner.webMenuActive = webActive
				owner.refreshMenu()
			}
		}
	})

	// 顶层窗口快捷键只绑定一次；Diff 页的 Git 快捷键随当前文档动态切换。
	a.bindWindowShortcuts()
	ui.DynamicOn(func() string {
		ensureSynced()
		w := a.workspace(a.selected)
		if !a.filesActive(w) {
			return ""
		}
		v := a.filesFor(w)
		if v == nil || v.cur == nil || v.cur.diff == nil {
			return ""
		}
		return fmt.Sprintf("%s:%p:%d", w.ID, v.cur, v.cur.kind)
	}, func(k string) {
		if k == "" {
			return
		}
		w := a.workspace(a.selected)
		if w != nil {
			a.gitShortcuts(w, a.filesFor(w))
		}
	})

	// 收起、展开时侧栏与右侧停靠面板按弹簧进度连续缩宽；
	// 在没有侧栏的页面和工作区之间切换时直接到位不滑动，只有开关收起/展开才滑。
	sideTarget := func() (hasSide bool, target float32) {
		if !a.hasContextSidebar() {
			return false, 0
		}
		if a.state.SidebarHidden {
			return true, 0
		}
		return true, 1
	}
	prevHasSide, initSide := sideTarget()
	sideAnim := ui.NewAnimated(initSide, panelSlideAnim)
	a.sideAnim = sideAnim
	ui.OnCleanup(func() {
		if a.sideAnim == sideAnim {
			a.sideAnim = nil
		}
	})
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		ensureSynced()
		hasSide, target := sideTarget()
		if hasSide != prevHasSide {
			prevHasSide = hasSide
			sideAnim.Jump(target)
		} else {
			sideAnim.Set(target)
		}
	})

	filesAnim := ui.NewAnimated(boolFloat(a.filesPanelOpen()), panelSlideAnim)
	a.filesAnim = filesAnim
	ui.OnCleanup(func() {
		if a.filesAnim == filesAnim {
			a.filesAnim = nil
		}
	})
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		ensureSynced()
		filesAnim.Set(boolFloat(a.filesPanelOpen()))
	})

	panelAnim := ui.NewAnimated(boolFloat(a.state.RightPanel != ""), ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
	a.panelAnim = panelAnim
	ui.OnCleanup(func() {
		if a.panelAnim == panelAnim {
			a.panelAnim = nil
		}
	})
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		ensureSynced()
		if a.state.RightPanel != "" {
			a.lastPanel = a.state.RightPanel
		}
		panelAnim.Set(boolFloat(a.state.RightPanel != ""))
	})
	ui.Effect(func() {
		a.panelShown = panelAnim.Get()
	})

	// 实时把侧栏和文件栏的动画进度与拖拽宽度同步回 app 字段，供 PTY 延迟重排与按钮避让读取。
	syncSlotState := func() (sideProgress, filesProgress float32) {
		a.sigs.layoutSig().Get()
		sideProgress = panelSlideProgress(sideAnim.Get())
		a.sidebarShown = sideProgress
		a.sidebarAnimating = a.hasContextSidebar() && !sideAnim.Settled()
		sideFullW := a.sidebarWidth() + 1
		if a.hasContextSidebar() {
			a.sidebarSlotW = panelSlotWidth(sideFullW, sideProgress)
		} else {
			a.sidebarSlotW = 0
		}
		filesProgress = panelSlideProgress(filesAnim.Get())
		a.filesPanelShown = filesProgress
		a.filesPanelAnimating = !filesAnim.Settled()
		filesFullW := a.filesPanelWidth() + 1
		a.filesPanelSlotW = panelSlotWidth(filesFullW, filesProgress)
		return sideProgress, filesProgress
	}
	syncSlotState()
	// 侧栏与文件栏滑移动画推进及落定时实时向可见终端同步 ResizeDeferred，
	// 防止动画期间逐帧发 SIGWINCH 或落定后卡在冻结态。
	ui.Effect(func() {
		ensureSynced()
		syncSlotState()
		deferred := a.paneResizeDeferred()
		for _, pv := range a.panes {
			if pv != nil && pv.term != nil {
				pv.term.SetResizeDeferred(deferred)
			}
		}
	})

	root := ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch))
	root.Children(func() {
		navHoldSig := ui.NewSignal(uint64(0))
		navHold := &dragHoldState{bump: func() {
			navHoldSig.Update(func(n uint64) uint64 { return n + 1 })
		}}
		var lastNavKey string
		var lastNavTheme *ui.Theme
		var hasNavKey bool
		ui.DynamicOn(func() string {
			ensureSynced()
			navHoldSig.Get()
			th := curTheme()
			if hasNavKey && navHold.active() && lastNavTheme == th {
				return lastNavKey
			}
			lastNavKey = a.navViewKey(c)
			lastNavTheme = th
			hasNavKey = true
			return lastNavKey
		}, func(string) {
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			withMenuHold(navHold, func() {
				a.navigation()
			})
		})
		ui.Show(func() bool {
			ensureSynced()
			syncSlotState()
			return a.sidebarSlot()
		}, func() {
			ui.Box().Style(
				style.Width(func() float32 {
					ensureSynced()
					syncSlotState()
					return a.sidebarSlotW
				}),
				style.NoShrink(true),
				style.Overflow(style.Clip),
			).Children(func() {
				// 内层左对齐锁定完整宽度，竖分隔线贴在外槽右缘，收起时文字保持在左缘淡出而不被先推出视野。
				// 外槽不重复铺底，避免玻璃材质下双层半透明叠加发灰。
				ui.Column().Style(
					style.Position(style.Absolute),
					style.Top(0),
					style.Bottom(0),
					style.Left(0),
					style.Width(func() float32 {
						ensureSynced()
						a.sigs.layoutSig().Get()
						return a.sidebarWidth()
					}),
					style.Background(func() style.Color {
						ensureSynced()
						sideBg, _, _ := chromeColors(a.windowOwner().state.ThemeMaterial)
						return sideBg
					}),
				).Children(func() {
					sideScroll := ui.NewScrollState()
					sideOpacity := func() float32 {
						p, _ := syncSlotState()
						return p
					}
					type sideShellKey struct {
						history bool
						rev     uint64
						theme   *ui.Theme
					}
					var lastSideKey sideShellKey
					var hasSideKey bool
					ui.DynamicOn(func() sideShellKey {
						rev := ensureSynced()
						holdSig.Get()
						th := curTheme()
						// 历史侧栏自己按细粒度信号拆分搜索框与列表，外层不随全局 rev 重建，避免后台刷脏打断搜索框焦点与输入法。
						if a.selected == historyBoardID {
							lastSideKey = sideShellKey{history: true, theme: th}
							hasSideKey = true
							return lastSideKey
						}
						// 侧栏行按下、拖放排序或菜单打开期间暂缓整棵侧栏重建，避免后台刷脏打断交互（主题切换仍即时生效）。
						// 滑移动画透明度由 LiveOpacity 合成层直接驱动，不把动画进度放进键中避免逐帧整树重建。
						if hasSideKey && !lastSideKey.history && hold.active() && lastSideKey.theme == th {
							return lastSideKey
						}
						lastSideKey = sideShellKey{rev: rev, theme: th}
						hasSideKey = true
						return lastSideKey
					}, func(k sideShellKey) {
						if k.history {
							withMenuHold(hold, func() {
								_, pal := curPalette()
								ui.Row().Style(style.Height(titleHeight()), style.NoShrink(true), style.Align(style.Center), style.BorderColor(pal.line), style.BorderWidth(0, 0, hairline, 0)).DragWindow()
								body := ui.Column().Style(style.Grow(1), style.MinHeight(0), ui.LiveOpacity(sideOpacity))
								body.Children(func() {
									a.historySidebar()
									a.reactive(a.sidebarNotices)
								})
							})
							return
						}
						a.sigs.inBuild++
						defer func() { a.sigs.inBuild-- }()
						withMenuHold(hold, func() {
							a.sidebarWithOpacity(sideOpacity, sideScroll)
						})
					})
				})
				ui.Show(func() bool {
					ensureSynced()
					syncSlotState()
					return a.sidebarSlotW > 0
				}, func() {
					vline().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(0))
				})
			})
		})

		// 只占剩下的宽度：标签多了也不撑出窗口（右边停靠的文件栏要完整显示）。
		// 外层列不铺 canvasBg，避免底栏 statusBar 与工作区顶栏/留白框在玻璃材质下发生双层半透明叠加。
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			contentCol := ui.Column().Style(
				style.Grow(1),
				style.MinHeight(0),
				style.Dynamic(func() style.Attr {
					ensureSynced()
					w := a.workspace(a.selected)
					_, _, canvasBg := chromeColors(a.windowOwner().state.ThemeMaterial)
					if !a.isMainWorkspaceSelected() || (w == nil && a.remoteHost() && a.remoteOffline()) {
						return style.Background(canvasBg)
					}
					return style.Attr{}
				}),
			)
			contentCol.Children(func() {
				// 主工作区与各功能页由结构键隔离：终端格只在切换标签/分栏/工作区时重建，普通脏刷新不销毁终端与焦点。
				ui.DynamicOn(func() string {
					ensureSynced()
					return a.contentViewKey()
				}, func(viewKey string) {
					switch {
					case viewKey == "board:schedule":
						a.reactive(a.scheduleBoard)
					case viewKey == "board:history":
						a.reactive(a.historyBoard)
					case strings.HasPrefix(viewKey, "board:disc:"):
						room := strings.TrimPrefix(viewKey, "board:disc:")
						a.groupChatPage(room)
					case viewKey == "board:skills":
						a.skillsBoard()
					case viewKey == "board:preview":
						a.previewBoard()
					case viewKey == "main:empty":
						a.reactive(func() {
							w := a.workspace(a.selected)
							if !a.remoteLandingCard(w) {
								a.mainEmpty(w)
							}
						})
					default:
						a.mainWorkspaceShell(ensureSynced, filesAnim, panelAnim, syncSlotState)
					}
				})
			})
			ui.Show(func() bool {
				ensureSynced()
				syncSlotState()
				return !a.sidebarSlot()
			}, func() {
				a.reactive(func() {
					_, _, canvasBg := chromeColors(a.windowOwner().state.ThemeMaterial)
					ui.Column().Style(style.AlignSelf(style.Start), style.MaxWidth(sidebarMax()), style.NoShrink(true), style.Background(canvasBg)).Children(func() {
						a.sidebarNotices()
					})
				})
			})
			a.statusBarView()
		})
		ui.DynamicOn(func() chromeKey {
			rev := ensureSynced()
			if a.windowOwner().pluginDev.docked == nil || a.remoteHost() {
				return chromeKey{}
			}
			return chromeKey{rev, curTheme()}
		}, func(k chromeKey) {
			if k.rev == 0 {
				return
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			a.pluginSurfaceDock()
			if a.pluginDev.docked != nil && !a.pluginDev.docked.drawn {
				a.closeDockedPluginSurface()
			}
		})
		// 最后画，压在分隔线和主区域上面，才接得到分隔线两侧的拖动；动画途中不挂载避免误触
		ui.Show(func() bool {
			ensureSynced()
			sideProgress, _ := syncSlotState()
			return a.hasContextSidebar() && !a.state.SidebarHidden && sideProgress >= 0.99
		}, func() {
			a.sidebarGrip()
		})
		ui.Show(func() bool {
			ensureSynced()
			owner := a.windowOwner()
			if owner.pluginDev.docked == nil || a.remoteHost() {
				owner.pluginDev.dockDrag = rightPanelDrag{}
				return false
			}
			return true
		}, func() {
			a.pluginSurfaceGrip()
		})
	})

	// 应用名固定在红绿灯右边，不跟着侧栏滑动；侧栏开关始终由同一浮层绘制，
	// 展开时贴在侧栏顶栏最右端，收起时随侧栏左移并在应用名右侧自然停驻，全程无闪现跳变。
	ui.Row().Style(
		style.Position(style.Absolute),
		style.Top(0),
		style.Left(func() float32 { return c.TitleBar().Get().Left + titleGap }),
		style.Height(func() float32 { return titleHeight() }),
		style.Gap(appNameGap),
		style.Align(style.Center),
	).Children(func() {
		ui.DynamicOn(func() titleChromeKey {
			rev := ensureSynced()
			return a.titleChromeKey(c, rev)
		}, func(titleChromeKey) {
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			name := titleText(appName(), fsBody).Style(style.Width(appNameWidth()), style.NoShrink(true))
			if a.state.SidebarHidden || !a.workspaceModule() || a.state.SidebarGroup == sidebarByStatus || !a.scratchPinned() {
				a.chatPickerView(name)
			}
		})
	})
	ui.Show(func() bool {
		ensureSynced()
		return a.hasContextSidebar()
	}, func() {
		ui.Row().Style(
			style.Position(style.Absolute),
			style.Top(0),
			style.Left(func() float32 {
				ensureSynced()
				syncSlotState()
				xClosed := c.TitleBar().Get().Left + titleGap + appNameWidth() + appNameGap
				return max(xClosed, navigationWidth()+a.sidebarSlotW-1-iconBarPad()-buttonBox())
			}),
			style.Height(func() float32 { return titleHeight() }),
			style.Padding(0, 0, hairline, 0),
			style.Align(style.Center),
		).Children(func() {
			ui.DynamicOn(func() sidebarToggleKey {
				ensureSynced()
				return sidebarToggleKey{
					hidden:   a.state.SidebarHidden,
					theme:    curTheme(),
					locale:   c.Locale(),
					iconSize: iconSize,
					keyHint:  a.withKey("", "toggleSidebar"),
				}
			}, func(sidebarToggleKey) {
				a.sigs.inBuild++
				defer func() { a.sigs.inBuild-- }()
				a.sidebarButton()
			})
		})
	})

	// Domain 1 稳定保留式对话框直接挂在顶层，避免后台脏刷新与主题切换打断焦点、实时预览和关闭动画。
	a.newWorkspaceDialog()
	a.confirmDialog()
	a.projectIconDialog()
	a.hostDialog()
	a.quickDialog()
	a.themePickerDialog(themePickerHostMain)
	a.sshAuthDialog()
	a.discImageDialog()
	a.mdPreviewDialog()
	a.sysMenuView()

	// 自响应对话框仅按打开位掩码与主题/语言门控（不含 rev、不置 inBuild），
	// 避免 markDirty 销毁内嵌终端（skillRunDialog）或打断对话框内部 reactive 与焦点。
	ui.DynamicOn(func() selfDialogGateKey {
		ensureSynced()
		mask := a.openSelfReactiveDialogsMask()
		if mask == 0 {
			return selfDialogGateKey{}
		}
		return selfDialogGateKey{mask: mask, theme: curTheme(), locale: c.Locale()}
	}, func(k selfDialogGateKey) {
		if k.mask == 0 {
			return
		}
		a.scheduleDialog()
		a.scheduleExportDialog()
		a.scheduleImportDialog()
		a.editDiscussionDialog()
		a.tracesDialog()
		a.skillChangeDialog()
		a.skillInstallDialog()
		a.skillRunDialog()
		a.skillNewDialog()
		a.instructionNewDialog()
		a.memoryNewDialog()
		a.memoryPreviewDialog()
		a.targetDirectoryDialog()
		a.pluginDeviceDialogs()
	})

	// 过渡期非自响应对话框由位掩码与 rev 门控：全关时返回零键，高频脏刷新零开销不构造任何弹窗节点。
	ui.DynamicOn(func() dialogGateKey {
		rev := ensureSynced()
		mask := a.openLegacyDialogsMask()
		if mask == 0 {
			return dialogGateKey{}
		}
		return dialogGateKey{mask: mask, rev: rev, theme: curTheme(), locale: c.Locale()}
	}, func(k dialogGateKey) {
		if k.mask == 0 {
			return
		}
		a.sigs.inBuild++
		defer func() { a.sigs.inBuild-- }()
		a.historyResumeDialog()
		a.defDialog()
		a.pushDialog()
		a.promptDialog()
		a.unsavedDialog()
		a.rollbackDialog()
		a.setupTrustDialog()
		a.taskGroupDialog()
	})
}

func boolFloat(on bool) float32 {
	if on {
		return 1
	}
	return 0
}

type titleChromeKey struct {
	showPicker bool
	pickerRev  uint64
	theme      *ui.Theme
	locale     string
	fontSize   float32
	boldWeight int
}

type sidebarToggleKey struct {
	hidden   bool
	theme    *ui.Theme
	locale   string
	iconSize float32
	keyHint  string
}

type selfDialogGateKey struct {
	mask   uint32
	theme  *ui.Theme
	locale string
}

type dialogGateKey struct {
	mask   uint32
	rev    uint64
	theme  *ui.Theme
	locale string
}

type filesPanelKey struct {
	rev      uint64
	theme    *ui.Theme
	locale   string
	vibrant  bool
	material string
}

func (a *app) titleChromeKey(c *ui.Context, rev uint64) titleChromeKey {
	showPicker := a.state.SidebarHidden || !a.workspaceModule() || a.state.SidebarGroup == sidebarByStatus || !a.scratchPinned()
	var pickerRev uint64
	if showPicker && a.chatPicker != nil {
		pickerRev = rev
	}
	return titleChromeKey{
		showPicker: showPicker,
		pickerRev:  pickerRev,
		theme:      curTheme(),
		locale:     c.Locale(),
		fontSize:   fsBody,
		boldWeight: fwBold,
	}
}

// openLegacyDialogsMask 返回依赖 rev 重建的过渡期对话框位掩码。
func (a *app) openLegacyDialogsMask() uint32 {
	var mask uint32
	set := func(bit uint, on bool) {
		if on {
			mask |= 1 << bit
		}
	}
	set(0, a.history.resumePicker != nil)
	set(8, a.defPick.open)
	set(9, a.push != nil && !a.confirming)
	set(10, a.promptDlg != nil)
	set(11, a.unsaved != nil)
	set(12, a.rollback.open)
	set(14, a.setupTrust.open)
	set(15, a.taskGroup.open)
	return mask
}

// openSelfReactiveDialogsMask 返回内部已用 dialogOpenSig + reactive 自响应的对话框位掩码。
func (a *app) openSelfReactiveDialogsMask() uint32 {
	owner := a.windowOwner()
	var mask uint32
	set := func(bit uint, on bool) {
		if on {
			mask |= 1 << bit
		}
	}
	set(1, a.sched.editing || a.sched.importing || a.sched.exporting)
	set(3, a.disc.edit.open && a.disc.d != nil)
	set(14, a.traces.open)
	set(15, a.skillChange.open)
	set(16, a.skillInstall.open)
	set(17, a.skillRun.open || a.skillRun.request.app != nil || a.skillRun.title != "")
	set(18, a.skillNew.open)
	set(23, a.instNew.open)
	set(24, a.memNew.open)
	set(25, a.memPreview.open)
	set(19, a.targetDir != nil)
	set(20, owner.pluginDev.wireless != nil)
	set(21, owner.pluginDev.tool != nil)
	set(22, owner.pluginDev.rebootSess != nil)
	return mask
}

// navViewKey 仅捕获全局导航栏依赖的状态，避免内存/用量/文件/输入等无关刷新重建导航磁贴与无障碍句柄。
func (a *app) navViewKey(c *ui.Context) string {
	local := a.windowOwner()
	target := a.moduleOwner(taskBoardID)
	activeID, targetID := localHostID, localHostID
	if a.views != nil {
		if act := a.views.active.Load(); act != nil {
			activeID = act.viewID
		}
		if a.views.target != nil {
			targetID = a.views.target.viewID
		}
	}
	wsStatus := ""
	if activeID == localHostID {
		for _, w := range local.workspaces {
			if _, st := local.terminalSummary(w.Terminals); statusRank(st) > statusRank(wsStatus) {
				wsStatus = st
			}
		}
	}
	selBoard := ""
	if isBoard(a.selected) {
		selBoard = a.selected
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%p|%v|%s|%v|%.1f|%s|%s|%s|%s|%v|%s|%v|%v|%v|%v|%v|%v|%s|%d|",
		curTheme(), reduceMotion(c), c.Locale(), c.Vibrancy().Get(), iconSize, local.state.ThemeMaterial,
		a.keyText("settings"), activeID, targetID, a.workspaceModule(), selBoard,
		local.settingsOpen(), a.rolesOwner().rolesWindowOpen(),
		a.staleApp && a.staleHidden, a.revealSel && selBoard != "",
		local.hostMenu.openRequested, target.scheduleUnreadCount() > 0, wsStatus, len(a.navigationOrder()))
	for _, id := range a.navigationOrder() {
		b.WriteString(id)
		b.WriteByte(',')
	}
	for _, h := range a.orderedHosts() {
		var hView *app
		if a.views != nil {
			hView = a.views.all[h.ID]
		}
		offline, hStatus := false, ""
		if hView != nil {
			offline = hView.remoteOffline()
			if activeID == h.ID {
				for _, w := range hView.workspaces {
					if _, st := hView.terminalSummary(w.Terminals); statusRank(st) > statusRank(hStatus) {
						hStatus = st
					}
				}
			}
		}
		fmt.Fprintf(&b, "|%s:%s:%s:%s:%s:%d:%v:%s",
			h.ID, h.Name, h.Icon, h.IconImage, h.Avatar, a.remoteHostConnState(h.ID), offline, hStatus)
	}
	return b.String()
}

func (a *app) isMainWorkspaceSelected() bool {
	return a.selected != taskBoardID && a.selected != historyBoardID && !isDiscKey(a.selected) &&
		a.selected != rolesBoardID && a.selected != skillsBoardID && a.selected != previewBoardID
}

func syncPollTimer(c *ui.Context, cancel *func(), active bool, delay time.Duration, onFire func()) {
	if active {
		if *cancel == nil {
			*cancel = c.After(delay, func() {
				*cancel = nil
				onFire()
			})
		}
	} else if *cancel != nil {
		(*cancel)()
		*cancel = nil
	}
}

// syncFrame 同步主窗口每一拍的状态、主题、待执行队列、分栏数据与后台定时重试。
func (a *app) syncFrame(c *ui.Context, gitPollCancel, rolesPollCancel *func()) {
	a.frameSeq++
	a.runPending()
	owner := a.windowOwner()
	applyPosseThemes(c)
	dark := ui.Untrack(func() bool { return c.Theme().Dark })
	curShade := map[bool]int32{false: 1, true: 2}[dark]
	a.shade.Store(curShade)
	prevOwnerShade := owner.shade.Swap(curShade)
	if prevOwnerShade != curShade {
		owner.syncWindowMaterial()
		if prevOwnerShade != 0 && owner.state.ThemeSyncClaude && !owner.themePreviewing() {
			owner.syncClaudeThemeAsync(false)
		}
	}
	for _, t := range a.toasts {
		c.AddToast(t)
	}
	a.toasts = nil
	a.snapPanels()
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
	// 首次读取失败或远端工作区空闲时按周期后台推进仓库轮询，不触发无关整窗刷脏。
	syncPollTimer(c, gitPollCancel, w != nil && a.remoteHost(), gitPollEvery, a.tickRemoteGit)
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
	if w != nil && !(a.selected == previewBoardID && a.preview != nil && len(a.preview.docs) > 0) {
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
	// 统一按当前实际查看的终端（常规工作区或机器人会话内嵌终端子 Tab）同步已读，
	// 避免切离终端子 Tab、切到日程/历史或空页后 a.viewing 残留。
	a.markRead(a.activeViewedTerminal())
	a.flushPendingWebPaste()
	a.flushPendingSkillRename()
	// 拖着的分隔线上一拍没画（那一层收起、变了样、切走）：松手时不再画它，拖的状态在这里放掉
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
	// 离开设置窗口的快捷键分类就不再录了，免得快捷键一直不认
	if owner.keyRec != nil && (!owner.settingsOpen() || owner.settingsRoute() != settingsRouteKeys) {
		owner.keyRec = nil
	}
	// 打包的 app 里关闭标签先被系统菜单拿走（installMenu），菜单只记下来，到这里和快捷键一样在有对话框时不动
	if a.menuCloseTab {
		a.menuCloseTab = false
		if !c.ModalOpen() {
			a.closeTab(L())
		}
	}
	if a.loaded && !a.remoteHost() {
		a.ensureRolesLoaded()
		wait := a.rolesRetryWait()
		syncPollTimer(c, rolesPollCancel, wait > 0, wait, a.markDirty)
	}
	// 看不见的文件内容放掉文件清单，再显示时重列；快速打开要用清单
	for id, v := range a.files {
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
	if a.chatPicker != nil && a.selected != a.chatPicker.openedSelected {
		a.chatPicker = nil
	}
	a.pauseHiddenVideos()
}

// contentViewKey 计算主内容区的结构签名：只有切页、换工作区、改分栏结构/权重或切换某格终端/文档时才变化，
// 避免普通脏刷新重建终端格。
func (a *app) contentViewKey() string {
	switch {
	case a.selected == taskBoardID:
		return "board:schedule"
	case a.selected == historyBoardID:
		return "board:history"
	case isDiscKey(a.selected):
		return "board:disc:" + discRoomKey(a.selected)
	case a.selected == skillsBoardID:
		return "board:skills"
	case a.selected == previewBoardID:
		return "board:preview"
	}
	w := a.workspace(a.selected)
	if w == nil || (a.remoteHost() && a.remoteOffline() && len(a.workspaces) == 0) {
		return "main:empty"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "ws:%s|d:%s|off:%v|", w.ID, normalizePaneDensity(a.windowOwner().state.PaneDensity), a.remoteOffline())
	writeNodeKey(&b, a.tree)
	for i, col := range a.cols {
		var pv any
		var pid string
		if i < maxColumns && a.panes[i] != nil {
			pv = a.panes[i].term
			pid = a.panes[i].id
		}
		parked := a.previewingParked(w) != nil && i == a.parkedPreviewCol(w)
		fmt.Fprintf(&b, "|c%d:%s:%s:%s:%p:%v", i, col.id, col.active, pid, pv, parked)
	}
	return b.String()
}

func writeNodeKey(b *strings.Builder, n *nodeView) {
	if n == nil {
		b.WriteByte('_')
		return
	}
	if n.cell >= 0 {
		fmt.Fprintf(b, "L%d", n.cell)
		return
	}
	fmt.Fprintf(b, "(%s:%s:", n.split, n.key)
	for i, kid := range n.kids {
		if i > 0 {
			b.WriteByte(',')
		}
		writeNodeKey(b, kid)
	}
	b.WriteByte(')')
}

// bindWindowShortcuts 一次性绑定主窗口的全部快捷键，遵守 keymap.go 配置并响应运行时最新状态。
func (a *app) bindWindowShortcuts() {
	guard := func(fn func()) func() {
		return func() {
			if a.screenSaverBlocking() {
				return
			}
			fn()
		}
	}
	a.bindShortcut("screenSaver", guard(func() {
		if a.windowOwner().ssIsDarwin() {
			a.windowOwner().handleScreenSaverHotkey()
		}
	}))
	a.bindShortcut("switchTheme", guard(func() {
		a.windowOwner().openThemePicker(themePickerHostMain)
	}))
	a.bindScopedShortcut("toggleCardView", guard(func() {
		a.toggleActiveCardMode()
	}))
	a.bindShortcut("newTerminal", guard(func() {
		if a.selected == previewBoardID && a.preview != nil && len(a.preview.docs) > 0 {
			return
		}
		if w := a.workspace(a.selected); w != nil {
			a.startTerminal(w.ID, "")
		} else if a.selected == chatVirtualID && a.loaded && a.request().canWrite() && a.chatPath() != "" {
			a.startTerminal(chatVirtualID, "")
		}
	}))
	a.bindShortcut("newWeb", guard(func() {
		if w := a.workspace(a.selected); w != nil {
			a.openNewWeb(w)
		}
	}))
	a.bindShortcut("newChat", guard(func() {
		if a.request().canWrite() {
			a.openChat(L(), true)
		}
	}))
	wsShortcut := func(id string, fn func(*workspace)) {
		a.bindShortcut(id, guard(func() {
			if w := a.workspace(a.selected); w != nil && a.selected != previewBoardID {
				fn(w)
			}
		}))
	}
	wsShortcut("quickOpen", func(w *workspace) { a.openQuick(w, quickFiles) })
	wsShortcut("searchEverywhere", func(w *workspace) { a.openQuick(w, quickAll) })
	wsShortcut("findAction", func(w *workspace) { a.openQuick(w, quickActions) })
	wsShortcut("searchFiles", func(w *workspace) {
		// 照 WebStorm：焦点在文件树上、选中的是目录时只搜这个目录，别处按下搜整个工作区
		dir := ""
		if w.ID != chatVirtualID {
			v := a.filesFor(w)
			if a.filesPanelOpen() && v.treeRef.FocusWithin() && v.treeSelected() != "" && v.treeSelDir {
				dir = v.treeSel
			}
		}
		a.withRealWorkspace(L(), w, func(rw *workspace) {
			a.searchIn(rw, dir)
		})
	})
	a.bindShortcut("filesPanel", guard(func() {
		if isDiscKey(a.selected) {
			a.setDiscPanel(!a.disc.panel)
			return
		}
		w := a.workspace(a.selected)
		if w == nil || a.selected == previewBoardID {
			return
		}
		if a.filesPanelOpen() {
			a.closeFilesPanel()
		} else {
			a.withRealWorkspace(L(), w, func(rw *workspace) {
				a.openFilesPanel(rw, a.filesFor(rw).side)
			})
		}
	}))
	a.termFindKeys()
	a.bindShortcut("changes", guard(func() {
		// 终端查找栏打开且聚焦在终端区域时，⇧⌘G 优先用于查找上一个命中（与默认改动页快捷键同键位）。
		if v := a.focusedFindingTerm(); v != nil {
			v.term.SearchPrevious()
			return
		}
		if w := a.workspace(a.selected); w != nil && a.selected != previewBoardID && !a.paneFindActive(w) {
			a.toggleFilesPanel(w, sideChanges)
		}
	}))
	wsShortcut("commit", func(w *workspace) {
		if a.filesShown(w) && a.filesFor(w).git.repo != "" && (a.filesActive(w) || a.filesPanelRef.FocusWithin()) {
			a.openFilesPanel(w, sideChanges).ch.focusMsg = true
		}
	})
	wsShortcut("rollback", func(w *workspace) {
		if a.filesPanelOpen() && a.filesFor(w).side == sideChanges && a.filesPanelRef.FocusWithin() {
			a.openRollback(a.filesFor(w))
		}
	})
	wsShortcut("push", func(w *workspace) {
		if a.gitBranch(w) != "" {
			a.openPush(L(), w)
		}
	})
	wsShortcut("newBranch", func(w *workspace) {
		if a.gitBranch(w) != "" {
			a.askNewBranch(L(), w, a.filesFor(w), "")
		}
	})
	wsShortcut("fileTree", func(w *workspace) { a.toggleFilesPanel(w, sideFiles) })
	wsShortcut("revealFile", func(w *workspace) { a.revealCurrent(w) })
	a.bindShortcut("save", guard(func() {
		if fv := a.activeFilesView(a.workspace(a.selected)); fv != nil && fv.cur != nil {
			a.saveDoc(L(), fv.cur, nil)
		}
	}))
	a.bindShortcut("formatJSON", guard(func() {
		if fv := a.activeFilesView(a.workspace(a.selected)); fv != nil && fv.cur != nil && isJSON(fv.cur.path) {
			a.formatJSON(L(), fv.cur)
		}
	}))
	a.bindShortcut("closeTab", guard(func() {
		a.closeTab(L())
	}))
	a.bindShortcut("jumpBack", guard(func() {
		if w := a.workspace(a.selected); w != nil {
			a.jumpBack(w)
		}
	}))
	a.bindShortcut("jumpForward", guard(func() {
		if w := a.workspace(a.selected); w != nil {
			a.jumpForward(w)
		}
	}))
	a.bindShortcut("newWorkspace", guard(func() {
		if a.request().canWrite() {
			a.openNewWorkspace()
		}
	}))
	a.bindShortcut("toggleSidebar", guard(func() {
		a.toggleSidebar()
	}))
	a.bindShortcut("toggleSnippets", guard(func() {
		a.toggleSnippets()
	}))
	a.bindShortcut("switchHost", guard(func() {
		if a.views != nil {
			a.openHostMenu()
		}
	}))
	// selectTab 表里只登记了 1 号位，修饰键照它、数字键 1…9 依次对应焦点格里的第几个标签（兼容终端、文件与预览 Tab）；
	// 须先于 gitLog（⌘9）注册，避免 mygo 1.0 逆序快捷键分发下 ⌘9 遮蔽 Git 日志面板。
	keys := []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
	for _, kc := range a.keysFor("selectTab") {
		for idx, k := range keys {
			i := idx
			ui.Shortcut(kc.mods, k, func() {
				if a.screenSaverBlocking() || a.keyRec != nil {
					return
				}
				if a.selected == previewBoardID && a.preview != nil && len(a.preview.docs) > 0 {
					if i < len(a.preview.docs) {
						if a.preview.cur != nil && a.preview.cur != a.preview.docs[i] {
							a.autoSaveDocOnBlur(a.preview.cur)
						}
						a.preview.cur = a.preview.docs[i]
						a.preview.cur.focus = true
						a.markDirty()
					}
					return
				}
				w := a.workspace(a.selected)
				if w == nil {
					return
				}
				tabList := a.tabKeys(w)
				if a.pane >= 0 && a.pane < len(a.cols) && len(a.cols[a.pane].tabs) > 0 {
					tabList = a.cols[a.pane].tabs
				}
				if i < len(tabList) {
					prev := a.currentKey(w)
					if a.parkedPreviewCol(w) == a.pane {
						a.clearParkedPreview()
					}
					a.selectKey(w, tabList[i], true)
					a.rememberTabReturn(w, tabList[i], prev)
					a.markDirty()
				}
			})
		}
	}
	a.bindShortcut("gitLog", guard(func() {
		if w := a.workspace(a.selected); w != nil && a.gitBranch(w) != "" {
			a.toggleLogPanel(w)
		}
	}))
	a.bindShortcut("zoomIn", guard(func() {
		a.zoomActiveView(a.workspace(a.selected), 1)
	}))
	a.bindShortcut("zoomOut", guard(func() {
		a.zoomActiveView(a.workspace(a.selected), -1)
	}))
	a.bindShortcut("zoomReset", guard(func() {
		a.zoomActiveView(a.workspace(a.selected), 0)
	}))
	stepTabShortcut := func(id string, dir int) {
		a.bindShortcut(id, guard(func() {
			if a.selected == previewBoardID && a.preview != nil && len(a.preview.docs) > 0 {
				a.stepPreviewTab(dir)
				return
			}
			if w := a.workspace(a.selected); w != nil {
				a.stepTab(w, dir)
			}
		}))
	}
	stepTabShortcut("nextTab", 1)
	stepTabShortcut("prevTab", -1)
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
	zoomMedia := func(d *fileDoc) {
		if step == 0 {
			d.setZoom(0, 0, 0)
		} else {
			d.zoomStep(step > 0)
		}
	}
	if img := a.frontImage(w); img != nil {
		zoomMedia(img)
		return
	}
	if a.skillFileActive() {
		if d := a.skills.reader.doc; d != nil && (d.kind == docImage || d.kind == docVideo || d.svgPreview()) {
			zoomMedia(d)
			return
		}
	}
	size, def, setSize := a.fontSize, float32(defaultFontSize), a.setFontSize
	if a.activeFilesView(w) != nil || a.skillFileActive() || a.selected == historyBoardID && a.history.detail != nil || a.parkedPreviewFocused(w) && a.parkedPreview.detail != nil || a.focusedCardMode(w) {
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
	a.markDirty()
}

// closeBoardButton 是页面顶栏最右边的关闭按钮。
func (a *app) closeBoardButton() {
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
	a.markDirty()
}

// sidebarButton 是收起、展开侧栏的开关。
func (a *app) sidebarButton() {
	label := a.withKey(L().SidebarHide(), "toggleSidebar")
	if a.state.SidebarHidden {
		label = a.withKey(L().SidebarShow(), "toggleSidebar")
	}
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
	key := [2]float32{fsBody, float32(fwBold)}
	w, ok := appNameWidths[key]
	if !ok {
		w, _ = measureSpans(0, ui.Span{Text: appName(), Style: style.Of(style.FontSize(fsBody), style.FontWeight(style.Weight(fwBold)))})
		appNameWidths[key] = w
	}
	return max(sz(46), w)
}

// appNameWidths 只在界面线程读写。
var appNameWidths = map[[2]float32]float32{}

// filesPanelSlotWidth 返回当前帧文件栏实际占位宽度，并自动订阅文件栏滑移动画与布局信号。
func (a *app) filesPanelSlotWidth() float32 {
	if a.filesAnim != nil {
		a.sigs.layoutSig().Get()
		return panelSlotWidth(a.filesPanelWidth()+1, panelSlideProgress(a.filesAnim.Get()))
	}
	return a.filesPanelSlotW
}

// sidebarSlotWidth 返回当前帧侧栏实际占位宽度，并自动订阅侧栏滑移动画与布局信号。
func (a *app) sidebarSlotWidth() float32 {
	if !a.hasContextSidebar() {
		return 0
	}
	if a.sideAnim != nil {
		a.sigs.layoutSig().Get()
		return panelSlotWidth(a.sidebarWidth()+1, panelSlideProgress(a.sideAnim.Get()))
	}
	return a.sidebarSlotW
}

// barInset 是主区域顶栏左边需要避让红绿灯、应用名和侧栏开关的连续宽度：
// 侧栏滑移途中按当前槽宽无缝互补，避免收起末帧或展开首帧跳动。
func (a *app) barInset() float32 {
	c := ui.Current()
	lead := appNameWidth()
	if a.hasContextSidebar() {
		lead += appNameGap + buttonBox()
	}
	chromeRight := c.TitleBar().Get().Left + titleGap + lead
	return max(0, chromeRight-(navigationWidth()+a.sidebarSlotWidth()))
}

// sidebarGrip 是侧栏右边缘的拖动条，拖动期间仅推进布局信号不重建整窗，松手写 ui.json。
func (a *app) sidebarGrip() {
	grip := ui.Box().Key("sidebar-grip").Style(
		style.Position(style.Absolute),
		style.Top(0),
		style.Bottom(0),
		style.Left(func() float32 {
			a.sigs.layoutSig().Get()
			return navigationWidth() + a.sidebarWidth() - 3
		}),
		style.Width(6),
		style.Cursor(style.CursorResizeEW),
	)
	hl := newGripHighlight(grip, a.resizingSide)
	var grabX, startW float32
	grip.OnHover(hl.setHovered)
	grip.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			a.resizingSide = true
			grabX = ev.Window.X
			startW = a.sidebarWidth()
			hl.setDragging(true)
		case ui.PointerMove:
			if !a.resizingSide {
				return
			}
			next := min(max(startW+(ev.Window.X-grabX), sidebarMin()), sidebarMax())
			if next != a.state.SidebarWidth {
				a.state.SidebarWidth = next
				a.markLayoutDirty()
			}
		case ui.PointerRelease, ui.PointerCancel:
			if a.resizingSide {
				a.resizingSide = false
				a.saveState()
				hl.setDragging(false)
				a.markLayoutDirty()
			}
		}
	})
	grip.Draw(func(pt *ui.Painter, r ui.Rect) {
		hl.paint(pt, r, true, 0)
	})
}

// titleHeight 是顶栏高度：隐藏标题栏后，红绿灯按钮叠在侧栏顶部。
func titleHeight() float32 { c := ui.Current(); return max(c.TitleBar().Get().Height, 40) }

// --- 侧栏

func (a *app) sidebar() {
	a.sidebarWithOpacity(nil, nil)
}

func (a *app) sidebarWithOpacity(opacity func() float32, scroll *ui.ScrollState) {
	_, pal := curPalette()
	// 顶栏只负责铺底色、画底线和拖窗口；应用名和侧栏开关由顶部浮层统一连续定位。
	ui.Row().Style(style.Height(titleHeight()), style.NoShrink(true), style.Align(style.Center), style.BorderColor(pal.line), style.BorderWidth(0, 0, hairline, 0)).DragWindow()

	body := ui.Column().Style(style.Grow(1), style.MinHeight(0))
	if opacity != nil {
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
		if scroll != nil {
			nav.TrackScroll(scroll)
		}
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
	step := func(delta int) {
		n := len(a.navOrder)
		if n == 0 {
			return
		}
		to := min(max(a.navCur+delta, 0), n-1)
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
		a.revealSel = true
		a.markDirty()
	}
	nav.OnShortcut(0, ui.KeyDown, func() { step(1) })
	nav.OnShortcut(0, ui.KeyUp, func() { step(-1) })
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

// revealRow 把侧栏选中行滚进可见区，并在该行真正完成首帧排版后再清空 revealSel：
// 若同帧布局前侧栏因其他脏信号重建，旧行被销毁而不会误吞 revealSel，新行会继续排队滚动。
func (a *app) revealRow(el ui.Element) {
	el.ScrollIntoView(ui.ScrollIntoViewOptions{})
	sz := el.Size()
	ui.Watch(sz.Get, func(cur, _ ui.Size) {
		if cur.Height > 0 {
			a.revealSel, a.revealKeepWS = false, ""
		}
	})
}

// projectItem 是侧栏里的一个项目。只有主工作区时项目行就是它，agent 会话缩进在下面；
// 有其他工作区时多一层：项目标题行下面是各工作区（主工作区单独占一行），会话再缩进在各自工作区下面。
// 收起时项目行汇总所有终端的状态，等你处理也看得到。reveal 表示要定位的工作区在这个项目里。
func (a *app) projectItem(p project, ws []workspace, reveal bool) {
	head := ws[0]
	open := a.sectionOpenPtr(p.ID)
	nested := len(ws) > 1
	viewingBotTask := a.viewingBotTaskTerminal(a.workspace(a.selected))
	// 要定位的行在收起的项目里时先展开；启动恢复滚动时尊重用户保存的收起状态，不强制展开
	if reveal && a.revealSel && !*open && !a.keepCollapsedOnReveal() && !viewingBotTask && (nested || a.selectedSession(a.workspace(a.selected)) != "") {
		a.setSectionOpen(p.ID, true)
	}
	group := ui.Column().Key(p.ID).Style(style.NoShrink(true))
	var handle ui.Element
	group.Children(func() {
		if !nested {
			sessions := a.workspaceSidebarSessions(head.Terminals)
			discToggled := false
			var toggle func()
			if len(sessions) > 0 {
				toggle = func() {
					a.sectionDisclosure(p.ID, open, L().SidebarShowSessions(len(sessions)), L().SidebarHideSessions(len(sessions)), &discToggled)
				}
			}
			// 单击项目行就展开；已经选中并展开时再单击收起（当前看群聊 Tab 时点项目行切回工作区，不误折叠）
			row := a.sidebarItem(head, p.Name, false, !*open, toggle)
			handle = row
			if len(sessions) > 0 {
				w := head
				row.OnClick(func() {
					if discToggled {
						discToggled = false
						return
					}
					wasSelected := a.selected == w.ID && a.activeDiscKey() == ""
					a.focusWorkspaceSurface(&w)
					a.setSectionOpen(p.ID, !*open || !wasSelected)
					a.markDirty()
				})
			}
			a.collapsible("proj:"+p.ID, *open, 180*time.Millisecond, func() { a.workspaceSessionRows(head, sessions, nil) }, style.Padding(2, 0, 0, 0))
			return
		}
		handle = a.projectHeader(p, ws, open, reveal && !viewingBotTask)
		a.collapsible("proj:"+p.ID, *open, 180*time.Millisecond, func() {
			links := &remoteLinks{handles: a.linkHandleMap()}
			list := ui.Column().Style(style.Gap(2), style.Padding(0, 0, 0, navIndent))
			list.Children(func() {
				for _, w := range ws {
					label := cmp.Or(w.Shown, w.Name)
					if w.Kind == "main" {
						label = L().SidebarMainWorkspace()
					}
					a.sidebarItem(w, label, true, false, nil)
					a.workspaceSessionRows(w, a.workspaceSidebarSessions(w.Terminals), links)
				}
			})
			if len(links.order) > 0 {
				links.bind("list:"+p.ID, list)
				_, pal := curPalette()
				color := pal.guide
				list.DrawOver(func(p *ui.Painter, r ui.Rect) { links.draw(p, r, list, color) })
			}
		}, style.Padding(2, 0, 0, 0))
	})
	a.reorderable(group, handle, p.ID)
}

type keptAnimState struct {
	val    float32
	from   float32
	target float32
	height float32 // collapsible 上次测得的自然高度，供跨 reactive 重建首帧直接衔接
}

// keptAnim 返回跨 reactive 重建保活的动画值：首次挂载停在 target；
// target 变化时从上次进度平顺过渡，动画中途因 markDirty 重建时按剩余比例续播。
func (a *app) keptAnim(key string, target float32, anim ui.Animation) *ui.Animated {
	if a.keptAnims == nil {
		a.keptAnims = map[string]*keptAnimState{}
	}
	st, ok := a.keptAnims[key]
	if !ok {
		if len(a.keptAnims) >= 256 {
			for k, v := range a.keptAnims {
				if v.val == v.target {
					delete(a.keptAnims, k)
				}
			}
		}
		st = &keptAnimState{val: target, from: target, target: target}
		a.keptAnims[key] = st
		return ui.NewAnimated(target, anim)
	}
	if st.target == target && st.val == target {
		return ui.NewAnimated(target, anim)
	}
	x := ui.NewAnimated(st.val, anim)
	if st.target != target {
		st.from = st.val
		st.target = target
		x.Animate(target, anim)
	} else {
		dur := anim.Duration
		if span := math.Abs(float64(st.target - st.from)); span > 0 {
			// EaseOut 为三次缓出，剩余位移比例开立方对应剩余时间比例，避免重建续播尾部骤停。
			remFrac := min(math.Abs(float64(st.target-st.val))/span, 1)
			dur = max(time.Duration(float64(dur)*math.Cbrt(remFrac)), time.Millisecond)
		}
		resume := anim
		resume.Duration = dur
		x.Animate(target, resume)
	}
	if cur := x.Peek(); cur == target {
		st.val = target
		return x
	}
	ui.Watch(x.Get, func(v, _ float32) { st.val = v })
	ui.OnCleanup(func() { st.val = x.Peek() })
	return x
}

// chevronIcon 渲染带 150ms 旋转过渡的展开指示箭头，跨 reactive 重建保活角度。
func (a *app) chevronIcon(key string, open bool, size float32, col style.Color) ui.Element {
	turn := float32(0)
	if open {
		turn = 90
	}
	anim := a.keptAnim("chev:"+key, turn, ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut})
	return styledIcon(iconChevron, size, col, ui.LivePose(ui.AnimatedPose{Rotate: anim}))
}

// collapsible 按展开状态驱动平滑高度裁剪与淡入淡出：展开首帧即挂载以测量自然高度，
// 动画中按自然高度乘进度裁剪，完全展开后恢复 Auto，收起结束后卸载。
func (a *app) collapsible(key string, open bool, dur time.Duration, fn func(), innerStyles ...style.Attr) {
	animKey := "collapse:" + key
	anim := a.keptAnim(animKey, boolFloat(open), ui.Animation{Duration: dur, Ease: ui.EaseOut})
	st := a.keptAnims[animKey]
	ui.Show(func() bool { return open || anim.Get() > 0.001 }, func() {
		wrap := ui.Column().Key("collapsible").Style(style.NoShrink(true), style.Overflow(style.Clip))
		if !open {
			wrap.IgnoreInput(true)
		}
		var inner ui.Element
		wrap.Children(func() {
			inner = ui.Column().Style(style.NoShrink(true), style.Gap(2))
			if len(innerStyles) > 0 {
				inner.Style(innerStyles...)
			}
			inner.Children(fn)
		})
		innerSize := inner.Size()
		// 持续记录自然高度：reactive 重建后的首帧在 layout 之前 loops.run 会先推进动画，
		// 此时新建 inner 的 Size 仍为 0，需要回退到上次高度才能平滑衔接而不闪塌为 0。
		ui.Watch(innerSize.Get, func(sz ui.Size, _ ui.Size) {
			if sz.Height > 0 && st != nil {
				st.height = sz.Height
			}
		})
		wrap.Style(
			style.Height(func() style.Length {
				v := anim.Get()
				if v >= 0.999 {
					return style.Auto
				}
				h := innerSize.Get().Height
				if h <= 0 && st != nil {
					h = st.height
				}
				if h <= 0 {
					if !open {
						return style.Auto
					}
					return style.Px(0)
				}
				return style.Px(h * v)
			}),
			ui.LiveOpacity(anim),
		)
	})
}

// navIndent 是侧栏下一层相对上一层的缩进。
const navIndent = 24

// statusSlot 是会话行左边的状态槽，占一层缩进的宽度。状态图形对着上一层行首图标的中线，
// 图标调到最大时放不下，就贴着槽的右边。
func statusSlot(glyph func()) ui.Element {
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

func (a *app) sectionDisclosure(id string, open *bool, expand, collapse string, toggled *bool) {
	a.navDisclosureOn("sec:"+id, open, expand, collapse, func(next bool) {
		*toggled = true
		afterUI(0, func() { *toggled = false })
		a.setSectionOpen(id, next)
		a.markDirty()
	})
}

// projectHeader 是有多个工作区的项目的标题行：只管展开收起，不选中工作区；收起时汇总所有工作区的终端。
func (a *app) projectHeader(p project, ws []workspace, open *bool, reveal bool) ui.Element {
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
		a.sectionDisclosure(p.ID, open, L().SidebarShowWorkspaces(len(ws)), L().SidebarHideWorkspaces(len(ws)), &discToggled)
	}
	icon := func() { a.projectGlyph(p.ID, a.projIcons[p.ID], a.projectDefaultIcon(p.ID)) }
	sub := shortPath(ws[0].Path)
	if a.state.ProjectMetaHidden {
		sub = ""
	}
	row := a.navRowAt("head", false, icon, a.projectTitle(L(), p), sub, "", trailing)
	row.OnClick(func() {
		if discToggled {
			discToggled = false
			return
		}
		a.setSectionOpen(p.ID, !*open)
		a.markDirty()
	})
	if reveal && a.revealSel && a.keepCollapsedOnReveal() && !*open {
		a.revealRow(row)
	}
	if a.isChat(ws[0].ID) {
		w0 := ws[0]
		a.chatContextMenu(row, &w0, a.request().canWrite())
	} else {
		contextMenuKey(row, "ws:"+ws[0].ID, func(m *popMenu) { a.workspaceMenu(m, ws[0]) })
	}
	return row
}

// navRightShift 是侧栏行尾最右侧 miniBox 按钮所需的右外边距补偿，使其中心对齐顶栏筛选/底栏齿轮一列。
func navRightShift() float32 { return navEnd + navPad + miniBox()/2 - sideIconCenter() }

// navDisclosureOn 是侧栏行尾的展开箭头：行尾的内容离行边 navPad、行离列表边 navEnd，箭头要再往右挪一点，
// 才和顶栏、底栏的图标在一条线上。
func (a *app) navDisclosureOn(key string, open *bool, expand, collapse string, onToggle func(bool)) {
	a.disclosureOn(key, open, expand, collapse, onToggle).Style(style.Margin(0, -navRightShift(), 0, 0))
}

// sideIconCenter 是侧栏右边一列图标的中线离侧栏右边缘的距离：顶栏的侧栏开关、底栏的齿轮（iconBarPad 让图标离边 trafficLightX），
// 项目列表的筛选和各行的展开箭头都对着它。
func sideIconCenter() float32 { return trafficLightX + iconSize/2 }

// disclosureOn 是展开箭头，展开时转向下；expand、collapse 是收起和展开时的说明（"展开…""收起…"）。
func (a *app) disclosureOn(key string, open *bool, expand, collapse string, onToggle func(bool)) ui.Element {
	label := expand
	if *open {
		label = collapse
	}
	turn := float32(0)
	if *open {
		turn = 90
	}
	anim := a.keptAnim("chev:"+key, turn, ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut})
	b := ui.Box().Style(
		style.Width(miniBox()),
		style.Height(miniBox()),
		style.Radius(rSmall),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(style.Transparent),
		style.TextColor(style.Palette.TextMuted),
		style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
		hoverColorTransition,
	).Label(label).Tooltip(label)
	b.Children(func() {
		ui.Icon(iconChevron).Style(
			style.FontSize(fsSmall),
			ui.LivePose(ui.AnimatedPose{Rotate: anim}),
		)
	})
	b.OnClick(func() {
		*open = !*open
		if onToggle != nil {
			onToggle(*open)
		}
	})
	return b
}

// summaryTrailing 是行尾的运行终端数和最要紧的状态。
func summaryTrailing(running int, status string) {
	if status == agent.StatusWaiting {
		pendingLabel()
	} else if running > 0 {
		mutedText(fmt.Sprint(running), style.FontFeatures("tnum")).Tooltip(L().SidebarRunningTip(running))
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

// sidebarSessions 是侧栏列出的会话：运行中的常规终端（agent 和普通 shell），以及等着恢复或已固定休眠的常规 agent 会话。
// 未固定的机器人/讨论后台 worker 收口在机器人会话内，不在项目侧栏露出，避免空工作区画幽灵展开箭头。
// 等着恢复的 shell 只在标签栏：常驻进程重启后所有 shell 都等着恢复，全列出来会把侧栏挤满。
func sidebarSessions(ts []terminalInfo) []terminalInfo {
	var out []terminalInfo
	for _, t := range ts {
		if isHiddenDiscWorker(t) {
			continue
		}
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
	sessions := a.workspaceSidebarSessions(w.Terminals)
	running, status := a.terminalSummary(w.Terminals)
	if !collapsed && len(sessions) > 0 {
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
	// 受管 worktree 都在独立根目录（默认 ~/Posse/worktrees）下，路径截断后看不出什么，改显示分支；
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
			mutedText(L().SidebarMissing(), style.NoShrink(true))
			if more != nil {
				more()
			}
		}
	}
	selected := a.selected == w.ID && a.activeDiscKey() == "" && !a.viewingBotTaskTerminal(&w) && (collapsed || a.selectedSession(a.workspace(w.ID)) == "")
	if selected || collapsed || len(sessions) == 0 {
		a.navOrder = append(a.navOrder, navTarget{ws: w.ID})
		if selected {
			a.navCur = len(a.navOrder) - 1
		}
	}

	glyph := a.wsIcon(&w)
	if w.Kind == "main" {
		glyph = iconHome
	}
	icon := func() { styledIcon(glyph, iconSize, style.Palette.Accent) }
	if !nested {
		// 没有其他工作区时这一行就是项目行，用项目的图标
		icon = func() { a.projectGlyph(w.ProjectID, a.projIcons[w.ProjectID], a.wsIcon(&w)) }
	}
	item := a.navRowAt(w.ID, selected, icon, label, sub, branch, trailing)
	item.OnClick(func() {
		a.focusWorkspaceSurface(&w)
		a.markDirty()
	})
	if a.revealSel && selected {
		a.revealRow(item)
	}
	if a.isChat(w.ID) {
		wc := w
		a.chatContextMenu(item, &wc, a.request().canWrite())
	} else {
		contextMenuKey(item, "ws:"+w.ID, func(m *popMenu) { a.workspaceMenu(m, w) })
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
	_, pal := curPalette()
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
	if status == agent.StatusWaiting || status == statusUnread || folded {
		trailing = func() {
			switch status {
			case agent.StatusWaiting:
				pendingLabel()
			case statusUnread:
				doneLabel()
			}
			if folded {
				mutedText(fmt.Sprintf("+%d", len(workers)), style.FontFeatures("tnum")).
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
		ringBg := pal.side
		if selected {
			ringBg = pal.tint.Over(ringBg)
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
	if selected && !renamingParked {
		line.KeepFocus()
	}
	var bg style.Color
	if status != "" {
		selectedBg(line, selected)
	} else {
		bg = selectedColor(line, selected)
	}
	// 展开着 worker、自己又没有状态图形时，下面 worker 的竖线没有东西可接，顶端拐过来接到自己的 agent 图标
	head := open != nil && *open && status == ""
	if depth > 0 || head || bg.A > 0 {
		color, hasStatus := pal.guide, status != ""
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
		if renamingParked {
			content = ui.Row().Key(term.ID).Style(style.Height(sz(32)), style.Padding(0, navPad), style.Gap(8), style.Radius(rControl), style.Grow(1), style.Shrink(1), style.Basis(0), style.Align(style.Center), style.BorderWidth(focusRing), style.BorderColor(style.Palette.
				Focus)).Children(func() {
				icon()
				a.renameInput(term)
			})
		} else {
			content = a.navRowSizedMuted(term.ID, false, icon, detail, fsSmall, where, "", trailing, term.Parked).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.Background(style.Transparent)).Role(ui.RoleNone)
			// 有状态图标或已选中时由外层整行承载底色与悬停态，清掉内层默认 Hover 底色避免叠出双层圆角框
			if status != "" || selected {
				content.Style(style.Hover(style.Background(style.Transparent)))
			}
		}
		if shadow {
			slot.Style(ui.LiveOpacity(shadowDim))
			content.Style(ui.LiveOpacity(shadowDim))
		}
	})
	row := line
	if term.Parked && !renamingParked {
		row.Tooltip(L().SidebarPinnedParkedTip())
	}
	if where == "" && !renamingParked {
		if ws := a.workspace(w.ID); ws != nil {
			a.reorderableTab(row, ws, term.ID, -1, false)
		}
	}
	if !renamingParked {
		row.OnClick(func() {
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
			a.markDirty()
		})
	}
	if a.revealSel && selected {
		a.revealRow(row)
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
	if w.Kind == "main" {
		if p := a.projectByID(w.ProjectID); p != nil && m.Item(lm.SidebarSetupScript()).Icon(iconCode).Disabled(!writable).Chosen() {
			a.openSetupTrust(p.ID, nil)
		}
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

// dragHoldState 在行按下、拖放排序或附属菜单打开期间暂缓外层整体重建，防止后台刷脏中途销毁交互节点或浮层。
type dragHoldState struct {
	press int
	drag  int
	menu  int
	bump  func()
}

func (h *dragHoldState) active() bool {
	return h != nil && (h.press > 0 || h.drag > 0 || h.menu > 0)
}

func (h *dragHoldState) bindPress(e ui.Element) {
	if h == nil {
		return
	}
	var pressed bool
	release := func(bump bool) {
		if !pressed {
			return
		}
		pressed = false
		if h.press > 0 {
			h.press--
		}
		if bump && !h.active() && h.bump != nil {
			h.bump()
		}
	}
	e.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 && !pressed {
				pressed = true
				h.press++
			}
		case ui.PointerRelease, ui.PointerCancel:
			release(true)
		}
	})
	ui.OnCleanup(func() {
		release(false)
	})
}

func (h *dragHoldState) bindMenu(st *menuState) {
	if h == nil || st == nil {
		return
	}
	st.ensure()
	held := false
	setHeld := func(on, bump bool) {
		if on == held {
			return
		}
		held = on
		if on {
			h.menu++
		} else {
			if h.menu > 0 {
				h.menu--
			}
			if bump && !h.active() && h.bump != nil {
				h.bump()
			}
		}
	}
	if st.openGenSig.Peek() > 0 {
		setHeld(true, false)
	}
	ui.Watch(st.openGenSig.Get, func(gen, _ uint64) {
		setHeld(gen > 0, true)
	})
	ui.OnCleanup(func() {
		setHeld(false, false)
	})
}

func (h *dragHoldState) bind(e ui.Element, onDrag func(bool)) {
	if h == nil {
		if onDrag != nil {
			e.OnDragging(onDrag)
		}
		return
	}
	var pressed, dragging bool
	release := func(flag *bool, count *int, bump bool) {
		if !*flag {
			return
		}
		*flag = false
		if *count > 0 {
			*count--
		}
		if bump && !h.active() && h.bump != nil {
			h.bump()
		}
	}
	e.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 && !pressed {
				pressed = true
				h.press++
			}
		case ui.PointerRelease:
			release(&pressed, &h.press, true)
		case ui.PointerCancel:
			// dragger 启动拖拽时先派发 PointerCancel 再调 OnDragging(true)；此时不立刻触发重绘，等拖拽结束或点击取消再恢复。
			release(&pressed, &h.press, false)
		}
	})
	// OnDragging 为单回调：合并业务回调，避免覆盖拖拽半透明反馈。
	e.OnDragging(func(on bool) {
		if onDrag != nil {
			onDrag(on)
		}
		if on {
			if !dragging {
				dragging = true
				h.drag++
			}
		} else {
			release(&dragging, &h.drag, true)
		}
	})
	ui.OnCleanup(func() {
		release(&pressed, &h.press, false)
		release(&dragging, &h.drag, false)
	})
}

// bindDragOnly 仅挂接 OnDragging 与清理（不覆写目标元素的 OnPointer），用于 ui.List.Reorder 自带拖拽源的行容器。
func (h *dragHoldState) bindDragOnly(e ui.Element, onDrag func(bool)) {
	if h == nil {
		if onDrag != nil {
			e.OnDragging(onDrag)
		}
		return
	}
	var dragging bool
	release := func(bump bool) {
		if !dragging {
			return
		}
		dragging = false
		if h.drag > 0 {
			h.drag--
		}
		if bump && !h.active() && h.bump != nil {
			h.bump()
		}
	}
	e.OnDragging(func(on bool) {
		if onDrag != nil {
			onDrag(on)
		}
		if on {
			if !dragging {
				dragging = true
				h.drag++
			}
		} else {
			release(true)
		}
	})
	ui.OnCleanup(func() {
		release(false)
	})
}

var (
	dragHoldMu sync.Mutex
	dragHolds  = map[*app]*dragHoldState{}
)

func setDragHold(a *app, h *dragHoldState) {
	dragHoldMu.Lock()
	dragHolds[a] = h
	dragHoldMu.Unlock()
}

func clearDragHold(a *app, h *dragHoldState) {
	dragHoldMu.Lock()
	if dragHolds[a] == h {
		delete(dragHolds, a)
	}
	dragHoldMu.Unlock()
}

func getDragHold(a *app) *dragHoldState {
	dragHoldMu.Lock()
	h := dragHolds[a]
	dragHoldMu.Unlock()
	return h
}

// projectDrag 是侧栏里拖动的项目。
type projectDrag struct{ id string }

func dragDimOpacity(e ui.Element, dragging *ui.Signal[bool]) {
	e.Style(style.Opacity(func() float32 {
		if dragging.Get() {
			return 0.4
		}
		return 1
	}))
}

// reorderable 让侧栏里代表项目 id 的行（单行项目或整个分组）可以拖动排序：
// 按住拖到另一个项目上，占到它的位置；拖动中原处变淡，目标上画一道强调色的线表示落点。
// handle 是挂了右键菜单的项目标题/单行节点，直接在其上也声明 Drag 源，避免其 OnPointer 截断 dragger 向上查找。
func (a *app) reorderable(e, handle ui.Element, id string) {
	serverOrder := a.useServerProjectOrder()
	if (serverOrder || a.remoteHost()) && !a.request().canWrite() {
		return
	}
	e.Drag(projectDrag{id})
	dragging := ui.NewSignal(false)
	hold := getDragHold(a)
	hold.bind(e, dragging.Set)
	if handle != (ui.Element{}) && handle != e {
		handle.Drag(projectDrag{id})
		hold.bind(handle, dragging.Set)
	}
	dragDimOpacity(e, dragging)
	overSide := ui.NewSignal(0) // 0=无，-1=前，1=后
	e.OnDragOver(func(d projectDrag, over bool) {
		if over && d.id != id {
			if projectIndex(a.projects, d.id) < projectIndex(a.projects, id) {
				overSide.Set(1)
			} else {
				overSide.Set(-1)
			}
		} else {
			overSide.Set(0)
		}
		e.Repaint()
	})
	dropMarkLive(e, overSide, false, false)
	e.OnDrop(func(d projectDrag, _ ui.Point) {
		overSide.Set(0)
		if d.id == id {
			return
		}
		order := moveProject(a.projects, d.id, id)
		sortProjects(a.projects, order)
		if serverOrder {
			a.submitProjectOrder(order, false)
		} else {
			a.state.ProjectOrder = order
			a.saveState()
		}
		a.markDirty()
	})
}

// tabDrag 是拖动中的标签：标签栏的终端、文件，或侧栏的会话（key 是终端 ID 或 docKey），只能落在同一个工作区里。
type tabDrag struct{ ws, key string }

// reorderableTab 让标签栏的标签（col 是第几格）或侧栏的会话行（col 为 -1）可以拖动：
// 拖到同类的标签上排序，终端的顺序标签栏和侧栏共用（ui.json 的 termOrder），文件的随打开的文件存；
// 落在别的格的标签上还移进那一格。样子和拖项目一样，标签栏里的落点画成竖线。
func (a *app) reorderableTab(e ui.Element, w *workspace, key string, col int, marked bool) {
	e.Drag(tabDrag{w.ID, key})
	dragging := ui.NewSignal(false)
	if col < 0 {
		getDragHold(a).bind(e, dragging.Set)
	} else {
		e.OnDragging(dragging.Set)
	}
	dragDimOpacity(e, dragging)
	index := func(k string) int { return slices.Index(a.tabKeys(w), k) }
	same := func(k string) bool { return isDocKey(k) == isDocKey(key) }
	moves := func(k string) bool { return col >= 0 && col < len(a.cols) && a.colOf(k) != col && a.cols[col].id != "" }
	overSide := ui.NewSignal(0)
	overAcross := col >= 0
	e.OnDragOver(func(g tabDrag, over bool) {
		if over && g.ws == w.ID && g.key != key && (same(g.key) || moves(g.key)) {
			if same(g.key) {
				if index(g.key) < index(key) {
					overSide.Set(1)
				} else {
					overSide.Set(-1)
				}
			} else {
				overSide.Set(1)
			}
		} else {
			overSide.Set(0)
		}
		e.Repaint()
	})
	dropMarkLive(e, overSide, overAcross, marked)
	e.OnDrop(func(g tabDrag, _ ui.Point) {
		overSide.Set(0)
		if g.ws != w.ID || g.key == key {
			return
		}
		if same(g.key) {
			a.reorderTabs(w, g.key, key)
		}
		if moves(g.key) {
			a.moveTab(w, g.key, col, sideIn)
		}
		a.markDirty()
	})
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

func dropMarkLive(e ui.Element, side *ui.Signal[int], across, marked bool) {
	accent := style.Palette.Accent
	// DrawOver 为单回调：把分栏焦点底线（tabMark）与拖拽落点线合在同一回调里，避免互盖。
	e.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if marked {
			p.Fill(ui.Rect{X: r.X + 8, Y: r.Y + r.H - 2, W: r.W - 16, H: 2}, accent, 1)
		}
		v := side.Peek()
		if v == 0 {
			return
		}
		after := v > 0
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
		a.markDirty()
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
	if selected {
		row.KeepFocus()
	}
	selectedBg(row, selected)
	row.Children(func() {
		icon()
		ui.Column().Style(style.Gap(gap), style.Grow(1), style.Shrink(1)).Children(func() {
			// 选中只靠底色区分，文字不加粗；休眠项用次要色
			txt := ui.Text(label).Style(style.FontSize(size), style.SingleLine(true))
			if muted {
				txt.Style(style.TextColor(style.Palette.TextMuted))
			}
			// 分支独占一行，路径在它下面
			if branch != "" {
				ui.Row().Style(style.Gap(2), style.Align(style.Center)).Children(func() {
					styledIcon(iconBranch, fsSmall, style.Palette.TextMuted)
					mutedText(branch, style.Font(monoFont), style.SingleLine(true), style.Shrink(1))
				})
			}
			if sub != "" {
				mutedText(sub, style.Font(monoFont), style.SingleLine(true))
			}
		})
		// 行尾的数字、状态和箭头在整行里上下居中，两行的工作区也一样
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
	hide := func() {
		a.staleHidden = true
		a.markDirty()
	}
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
	t, p := curPalette()
	bg, icon, tone := p.tint, iconRefresh, style.Palette.Accent
	align := style.Center
	if title == "" {
		align = style.Start
	}
	if danger {
		bg, icon, tone = soft(t, style.Palette.Danger), iconInfo, style.Palette.Danger
	}
	ui.Column().Style(style.Margin(0, 12, 8, 12), style.Padding(12, 8, 12, 12), style.Gap(8), style.Radius(rCard), style.Background(bg)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(align)).Children(func() {
			styledIcon(icon, smallIcon(), tone)
			if title != "" {
				bodyText(title, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			} else {
				ui.Text(body).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			}
			if onClose != nil {
				iconButtonSized(iconClose, L().SidebarDismissNotice(), compactBox(), smallIcon()).OnClick(onClose)
			}
		})
		if title != "" && body != "" {
			mutedText(body, style.LineHeight(1.45))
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

func (a *app) sandboxAlertDetail() (key, detail string, failing bool) {
	sb := a.daemon.Sandbox
	if sb == nil || sb.Available {
		return "", "", false
	}
	detail = strings.TrimSpace(sb.Error)
	if detail == "" {
		detail = sb.Backend
	}
	return sb.Backend + ":" + detail, detail, true
}

func (a *app) sandboxAlertBar() {
	if !a.loaded {
		return
	}
	key, detail, failing := a.sandboxAlertDetail()
	if !failing {
		a.dismissedSandboxErr = ""
		return
	}
	if a.dismissedSandboxErr == key {
		return
	}
	m := L()
	sideNotice(true, m.SandboxAlertTitle(), m.SandboxAlertBody(detail), func() {
		a.dismissedSandboxErr = key
		a.markDirty()
	}, nil)
}

func (a *app) errorBar() {
	if a.err == "" || !a.loaded {
		return
	}
	sideNotice(true, "", a.err, func() {
		a.dismissedErr = a.err
		a.err = ""
		a.markDirty()
	}, nil)
}

// staleDot 是收起重开提示后留在齿轮旁的圆点，点了把提示卡放回来。
func (a *app) staleDot() {
	label := L().SidebarUpdatedDot()
	b := ui.Box().Style(
		style.Width(buttonBox()),
		style.Height(buttonBox()),
		style.Radius(buttonBox()/4),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(style.Transparent),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		hoverColorTransition,
	).Label(label).Tooltip(label)
	b.Children(func() {
		ui.Box().Style(style.Width(sz(7)), style.Height(sz(7)), style.Radius(sz(7)/2), style.Background(style.Palette.Accent))
	})
	b.OnClick(func() {
		a.staleHidden = false
		a.markDirty()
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
		if !t.Running || isHiddenDiscWorker(t) || a.botTaskOwnerID(t) != "" {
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

// statusGlyph 画状态的蜂巢格：形状区分进行中与已停下，颜色只是辅助，并附带悬停状态提示。
func statusGlyph(status string, size float32) {
	statusGlyphElement(status, size).Tooltip(statusText(L(), status))
}

// statusGlyphElement 仅渲染状态图形本身而不附带 Tooltip，供旁边已带状态文案的胶囊条复用，避免悬停重复弹提示。
func statusGlyphElement(status string, size float32) ui.Element {
	c := ui.Current()
	return statusGlyphElementWith(currentTheme(c), reduceMotion(c), status, size)
}

func statusGlyphElementWith(t *ui.Theme, still bool, status string, size float32) ui.Element {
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
	if status == agent.StatusWorking && !still {
		return workingStar(size, style.Palette.Accent)
	}
	if status == statusTasks {
		return waitingPulse(size, style.Palette.Accent, still)
	}
	if status == statusUnread {
		icon, color = iconBell, style.Palette.Accent
	}
	return styledIcon(icon, size, color)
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
		drawWorkingStarGlyph(p, r, glyph, size, color)
	})
}

// drawWorkingStarGlyph 把单帧星号按字形墨迹中心垂直居中在 r 内。
// 显式指定 system-ui，避免 Geist 中 "·" 偏低或 PingFang SC 截胡 "✽" 导致字形大小和高度跳变；
// 再按各字形相对基线的实测墨迹中心对齐盒子中线，避免不同字体行框（ascent/descent）差异引入偏移。
func drawWorkingStarGlyph(p *ui.Painter, r ui.Rect, glyph string, size float32, color style.Color) {
	fs := size * 1.15
	l := p.ShapeText(glyph, style.Of(style.Font("system-ui"), style.FontSize(fs)), 0)
	x := r.X + (r.W-l.Width)/2
	y := r.Y + (r.H-l.Height)/2
	if len(l.Lines) > 0 {
		aboveBase := fs * 0.315
		if glyph == "·" {
			aboveBase = fs * 0.355
		}
		y = r.Y + r.H/2 + aboveBase - l.Lines[0].Baseline
	}
	p.Text(l, x, y, color)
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

// roundHexPath 构造以 (cx, cy) 为中心、外接圆半径为 rad 的圆角六边形路径并返回估算周长。
func roundHexPath(cx, cy, rad float32) (ui.Path, float32) {
	const k = float32(0.22)
	corner := func(i int) (float32, float32) {
		a := math.Pi/3*float64(i%6) - math.Pi/2
		return cx + float32(math.Cos(a))*rad, cy + float32(math.Sin(a))*rad
	}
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
	round := rad * k
	// 120 度圆角二次贝塞尔弧长约等于 2*round*0.906，加上 6 段直边 (rad - 2*round)。
	return path, 6 * ((rad - 2*round) + 2*round*0.906)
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
		// 圆角六边形：填充一次就成形，半透明的颜色不会叠出一圈深色
		cell := func(x, y float32, fill style.Color) {
			path, _ := roundHexPath(x, y, rad)
			p.FillPath(&path, fill)
		}
		// 局部遮蔽 color：既避免改写外层闭包变量影响后续换肤，也先解析 Palette 令牌避免 Mix/Alpha 丢色相。
		color := p.Theme().Resolve(color)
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
	still := reduceMotion(ui.Current())
	if label == "" {
		label = L().CommonLoading()
	}
	return hexSpinnerWith(still, size, color, label)
}

func hexSpinnerWith(still bool, size float32, color style.Color, label string) ui.Element {
	const cycle = 1100 * time.Millisecond
	return ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Role(ui.RoleProgress).Label(label).Draw(func(p *ui.Painter, r ui.Rect) {
		stroke := max(float32(1.5), min(r.W, r.H)/9)
		rad := min(r.W, r.H)/2 - stroke/2
		if rad <= 0 {
			return
		}
		color := p.Theme().Resolve(color)
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		outline, total := roundHexPath(cx, cy, rad)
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
		seg, _ := roundHexPath(cx, cy, rad)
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

func (a *app) mainEmpty(w *workspace) {
	_, _, canvasBg := chromeColors(a.windowOwner().state.ThemeMaterial)
	if a.selected == chatVirtualID && a.loaded && a.request().canWrite() && a.chatPath() != "" {
		vw := workspace{ID: chatVirtualID, Kind: "main", Path: a.chatPath()}
		a.band(func() {})
		ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Background(canvasBg)).Children(func() {
			a.emptyWorkspace(&vw)
		})
		return
	}
	a.band(func() {})
	ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Background(canvasBg)).Children(func() {
		if a.loaded && len(a.projects) == 0 {
			a.firstRun()
		}
	})
}

func (a *app) mainWorkspaceShell(ensureSynced func() uint64, filesAnim, panelAnim *ui.Animated, syncSlotState func() (float32, float32)) {
	w := a.workspace(a.selected)
	if w == nil {
		a.mainEmpty(nil)
		return
	}
	wsID := w.ID
	// 目录不在了就不读：每一下都失败；在脏刷新时同步未读与仓库轮询。
	syncWorkspace := func() *workspace {
		ensureSynced()
		curW := a.workspace(wsID)
		if curW == nil {
			return nil
		}
		a.overPanelButton = false
		a.markRead(a.currentTerminal(curW))
		if !curW.Missing {
			if a.filesShown(curW) {
				a.filesTick(curW)
			} else {
				a.pollReposBackground(curW)
			}
		}
		return curW
	}
	syncWorkspace()
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		syncWorkspace()
	})

	// 文件栏停靠在最右边，按弹簧进度连续缩宽并带动主区域平滑让位；
	// 动画期间终端冻结 PTY 尺寸，落定后一次性提交，避免反复按新列数重排。
	row := ui.Row().Style(style.Grow(1), style.Align(style.Stretch))
	row.Children(func() {
		// Basis(0)+Clip：标签多到放不下时左边自己裁掉，不把文件栏挤出窗口
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Overflow(style.Clip)).Children(func() {
			ui.Column().Key("main-area").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
				a.columnsView(w)
				a.mainBody(wsID, ensureSynced, panelAnim)
			})
		})
		filesOpacity := func() float32 {
			_, p := syncSlotState()
			return p
		}
		ui.Show(func() bool {
			ensureSynced()
			syncSlotState()
			return a.filesPanelOpen() || a.filesPanelSlotW > 0
		}, func() {
			// 外槽不铺背景，由内层 filesPanel 单层绘制 bandBg，避免玻璃材质双层叠加。
			ui.Box().Style(
				style.Width(func() float32 {
					ensureSynced()
					syncSlotState()
					return a.filesPanelSlotW
				}),
				style.NoShrink(true),
				style.Overflow(style.Clip),
			).Children(func() {
				ui.Row().Style(
					style.Position(style.Absolute),
					style.Top(0),
					style.Bottom(0),
					style.Left(0),
					style.Width(func() float32 {
						ensureSynced()
						a.sigs.layoutSig().Get()
						return a.filesPanelWidth() + 1
					}),
					style.Align(style.Stretch),
				).Children(func() {
					vline()
					filesHoldSig := ui.NewSignal(uint64(0))
					filesHold := &dragHoldState{bump: func() {
						filesHoldSig.Update(func(n uint64) uint64 { return n + 1 })
					}}
					var lastFilesKey filesPanelKey
					var lastFilesQuery string
					var lastChoseRev uint64
					c := ui.Current()
					ui.DynamicOn(func() filesPanelKey {
						// 仅订阅 filesSig（markDirty 也会同步推进 filesSig），Peek 主信号避免 unbatched markDirty 触发双次重建。
						rev := a.sigs.filesSig().Get()
						mainRev := a.sigs.ensure().Peek()
						filesHoldSig.Get()
						curW := a.workspace(wsID)
						curQuery := ""
						if a.state.FilesPanelTab == tabSkills && a.state.SkillsPanelSub == contextSubMemory {
							curQuery = a.memTab.query
						} else if curW != nil {
							if v := a.files[curW.ID]; v != nil {
								curQuery = v.search.query.Text
							}
						}
						th := curTheme()
						// 文件/Git/储藏右键菜单打开期间暂缓重建文件栏，防止后台刷新关闭无 key 列表菜单（主题切换仍即时生效）。
						if lastFilesKey.rev != 0 && filesHold.active() && lastFilesKey.theme == th {
							return lastFilesKey
						}
						// 系统编辑菜单打开期间，以及点击菜单项触发当拍（如全选/复制，检索词未变）时保留输入框，
						// 避免重建破坏选区；按 Esc/点外面取消菜单不会推进 choseRev，不吞掉后续正常刷新。
						if a.sysMenu.st.open {
							if lastFilesKey.rev != 0 {
								return lastFilesKey
							}
						} else if a.sysMenu.choseRev != lastChoseRev {
							lastChoseRev = a.sysMenu.choseRev
							if lastFilesKey.rev != 0 && curQuery == lastFilesQuery {
								return lastFilesKey
							}
						}
						hash := a.filesPanelContentHash(curW, mainRev, rev)
						if hash == 0 {
							hash = 1
						}
						lastFilesKey = filesPanelKey{
							rev:      hash,
							theme:    th,
							locale:   c.Locale(),
							vibrant:  c.Vibrancy().Get(),
							material: a.windowOwner().state.ThemeMaterial,
						}
						lastFilesQuery = curQuery
						return lastFilesKey
					}, func(filesPanelKey) {
						a.sigs.inBuild++
						defer func() { a.sigs.inBuild-- }()
						if curW := a.workspace(wsID); curW != nil {
							withMenuHold(filesHold, func() {
								a.filesPanel(curW, filesOpacity)
							})
						}
					})
				})
			})
		})
		// 文件栏左边缘拖动把手挂在外层行级 Show 中，动画落定后挂载、拖动期间不随 filesSig 自毁。
		ui.Show(func() bool {
			ensureSynced()
			_, p := syncSlotState()
			return a.filesPanelOpen() && p >= 0.99
		}, func() {
			a.filesPanelGrip()
		})
		// 开关始终固定在工作区右上角（底下让出底线），收起与展开全程不跳位也不闪现
		ui.Row().Style(
			style.Position(style.Absolute),
			style.Top(0),
			style.Right(func() float32 {
				ensureSynced()
				return iconBarPad()
			}),
			style.Height(func() float32 { return titleHeight() }),
			style.Padding(0, 0, hairline, 0),
			style.Align(style.Center),
		).Children(func() {
			a.reactive(func() {
				if curW := a.workspace(wsID); curW != nil {
					a.filesPanelButton(curW)
				}
			})
		})
	})
}

// newTerminalButton 是第 i 格标签后面的"+"，选 agent（可展开右侧选模型、档位、快速模式与提示词）或普通终端，新终端放进这一格。
func (a *app) newTerminalButton(w *workspace, i int) {
	if !a.request().canWrite() {
		return
	}
	key := fmt.Sprintf("new-term:%s:%d", w.ID, i)
	if i >= 0 && i < len(a.cols) && a.cols[i].id != "" {
		key = "new-term:" + a.cols[i].id
	}
	menuButtonKey(iconButton(iconPlus, L().TabNewTerminal()), key, func(m *popMenu) {
		a.addAgentMenuItems(m, *w, i, true, true, false)
		if m.Item(L().WebTabName()).Icon(iconGlobe).Keys(a.keyText("newWeb")).Chosen() {
			if i >= 0 && i != a.pane {
				a.focusColumn(w, i, false)
			}
			a.openNewWeb(w)
			a.markDirty()
		}
	})
}

// tabBarButtons 是标签栏右边的按钮组：文件栏的开关；设置里选了标签栏时，前面是分支和 Git 日志（默认在状态栏左端：分支名长时标签栏放不下）。
// 独立订阅 statusSig（由 markFilesDirty / markStatusDirty 推进），使 GitInTabBar 启用时文件改动与 ahead/behind 刷新不升级为全局 markDirty。
func (a *app) tabBarButtons(w *workspace) {
	c := ui.Current()
	wsID := w.ID
	type tabGitKey struct {
		hasGit     bool
		wsID       string
		branch     string
		baseRef    string
		branchRepo string
		ahead      int
		behind     int
		track      gitTrackKey
		logOpen    bool
		popOpen    bool
		chgTotal   int
		chgConf    int
		chgAdd     int
		chgMod     int
		chgDel     int
		chgRepos   int
		panelOpen  bool
		theme      *ui.Theme
		locale     string
	}
	ui.DynamicOn(func() tabGitKey {
		a.sigs.statusSig().Get()
		curW := a.workspace(wsID)
		k := tabGitKey{
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
		if curW == nil || !a.state.GitInTabBar {
			return k
		}
		branch := a.gitBranch(curW)
		if branch == "" {
			return k
		}
		k.hasGit = true
		k.wsID = curW.ID
		k.branch = branch
		k.baseRef = curW.BaseRef
		k.logOpen = a.logPanelOpen()
		k.popOpen = a.branchPop != nil && a.branchPop.ws == curW.ID
		if v := a.files[curW.ID]; v != nil {
			cs := v.changesSummary()
			k.chgTotal, k.chgConf, k.chgAdd, k.chgMod, k.chgDel, k.chgRepos = cs.total, cs.conflicts, cs.added, cs.modified, cs.deleted, len(cs.repos)
			k.panelOpen = a.filesPanelOpen() && a.state.FilesPanelTab == "" && v.side == sideChanges
			if v.multiRepo() && !v.sameBranch(branch) {
				k.branchRepo = v.repoName(v.git)
			}
			if g := v.git; g != nil {
				if g.status != nil {
					k.ahead, k.behind = g.status.Ahead, g.status.Behind
				}
				k.track = a.gitTrackKeyFor(curW, g)
			}
		}
		return k
	}, func(k tabGitKey) {
		if !k.hasGit {
			return
		}
		curW := a.workspace(k.wsID)
		if curW == nil {
			return
		}
		a.sigs.inBuild++
		defer func() { a.sigs.inBuild-- }()
		ui.Row().Style(style.NoShrink(true), style.Gap(2), style.Align(style.Center)).Children(func() {
			a.branchButton(curW)
			b := iconButton(iconGitLog, a.withKey(L().GitLogTitle(), "gitLog"))
			if a.logPanelOpen() {
				_, p := curPalette()
				b.Style(style.Background(p.tint))
			}
			b.OnClick(func() {
				a.toggleLogPanel(curW)
				a.markDirty()
			})
			a.changesButton(curW)
		})
	})
	// 图片、技能与工具、命令速查跟着会话走，放在终端右上角（sessionButtons）；历史按项目，在文件栏里
	// 文件栏开关始终浮在工作区右上角（见 main），这里动态订阅文件栏滑移动画连续互补留位，避免收起后与 Git 按钮重叠。
	ui.Box().Key("files-panel-reserve").Style(
		style.Width(func() float32 {
			a.sigs.statusSig().Get()
			need := buttonBox()
			if curW := a.workspace(wsID); curW != nil && a.state.GitInTabBar && a.gitBranch(curW) != "" {
				need += 2
			}
			return max(0, need-a.filesPanelSlotWidth())
		}),
		style.NoShrink(true),
	)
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
		a.markDirty()
	}
	if a.state.SessionButtonsHidden {
		label := L().TabShowSessionButtons()
		h := ui.Box().Key("session-handle").Style(
			style.Position(style.Absolute),
			style.Top(10),
			style.Right(-4),
			style.Width(16),
			style.Height(34),
			style.Radius(rRow),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Background(style.Palette.Surface),
			style.TextColor(style.Palette.TextMuted),
			style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
			hoverColorTransition,
		).Label(label).Tooltip(label)
		h.Children(func() {
			// 箭头朝左，指向要展开的方向；往左挪一点，避开伸到边外的那部分
			ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.Margin(0, 4, 0, 0), style.Rotate(180))
		})
		h.OnClick(func() {
			toggle()
		})
		return
	}
	ours := a.state.RightPanel == panelImages || a.state.RightPanel == panelUsage || a.state.RightPanel == panelCheat
	hovered := ui.NewSignal(false)
	col := ui.Column().Key("session-buttons").Style(
		style.Position(style.Absolute),
		style.Top(8),
		style.Right(func() float32 {
			right := float32(findBarRight - sessionColGap)
			if rightmost {
				if shown := a.rightPanelShown(); shown > 0 {
					right += shown * (panelWidth + sessionColGap)
				}
			}
			return right
		}),
		style.Gap(2),
		style.Padding(sessionColPad),
		style.Radius(rControl),
		style.Background(style.Palette.Surface), // 不透明：挡住底下的终端文字，不描边也和终端分得开
		style.Opacity(func() float32 {
			// 鼠标不在上面、也没打开它的面板时变淡，底下的字透得出来
			if hovered.Get() || ours {
				return 1
			}
			return 0.5
		}),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true}),
	)
	col.OnHover(func(in bool) { hovered.Set(in) })
	col.Children(func() {
		// 这一列的按钮不带悬停提示：它们贴着终端内容，提示会盖住旁边的字
		// 第一颗为活跃 Agent 会话的 A 面（PTY）↔ B 面（对话视图）原位双面翻转入口。
		if canFlipCardMode(cur) {
			termID := cur.ID
			ui.DynamicOn(func() bool {
				a.sigs.track()
				a.sigs.cardModeSig().Get()
				return a.isCardMode(termID)
			}, func(inCard bool) {
				ico := iconCardView
				label := a.withKey(L().CardFlipToCards(), "toggleCardView")
				if inCard {
					ico = iconTerminal
					label = a.withKey(L().CardFlipToTerminal(), "toggleCardView")
				}
				b := quietIconButton(ico, label, buttonBox(), iconSize)
				b.Key("card-flip:" + termID)
				if inCard {
					_, p := curPalette()
					b.Style(style.Background(p.tint), style.TextColor(style.Palette.Accent))
				}
				b.OnClick(func() {
					if col := a.colOf(termID); col >= 0 && len(a.cols) >= 2 && col != a.pane {
						if curW := a.workspace(a.selected); curW != nil {
							a.focusColumn(curW, col, false)
						}
					}
					a.toggleCardMode(termID)
				})
			})
		}
		// worker 按来源返回：agent 派发的回到派发方会话，群聊成员回到群聊，定时任务回到对应定时任务
		if task != nil {
			if w, coord := a.coordinatorTerminal(task); coord != nil {
				quietIconButton(iconTasks, L().TabBackToDispatcher(), buttonBox(), iconSize).OnClick(func() {
					a.openTerminal(w.ID, coord.ID)
					a.markDirty()
				})
			} else if task.DiscussionID != "" && a == a.windowOwner() {
				quietIconButton(iconDiscussion, L().DiscOpen(), buttonBox(), iconSize).OnClick(func() {
					a.openDiscussion(task.DiscussionID)
					a.markDirty()
				})
			} else if task.ScheduleID != "" {
				quietIconButton(iconSchedule, L().SchedTitle(), buttonBox(), iconSize).OnClick(func() {
					a.openSchedule(task.ScheduleID)
					a.markDirty()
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
		hline().Style(style.Margin(2, 4))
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

func paneNoticeBar(key string, icon *ui.SVG, iconCol style.Color, msg, tip string, actions func()) {
	t := curTheme()
	ui.Row().Key(key).Style(
		style.Height(sz(36)),
		style.NoShrink(true),
		style.Padding(0, 12, 0, 16),
		style.Gap(8),
		style.Align(style.Center),
		style.Background(softBubble(t, iconCol)),
		style.BorderColor(softBubbleBorder(t, iconCol)),
		style.BorderWidth(0, 0, hairline, 0),
	).Children(func() {
		styledIcon(icon, smallIcon(), iconCol)
		txt := smallText(msg, noticeTextColor(), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		if tip != "" {
			txt.Tooltip(tip)
		}
		ui.Spacer()
		actions()
	})
}

// sizeHeldBar 在终端左上方内嵌一枚紧凑状态胶囊：提示手机或另一台电脑正控制尺寸，
// 让状态与「改回电脑尺寸」操作紧贴窄终端内容区上方，不再横跨空白拉远视线。
func (a *app) sizeHeldBar(id, kind, label string) {
	t, p := curPalette()
	m := L()
	icon, msg, btn := iconPhone, m.TermPhoneSized(), m.TermReclaimSize()
	if kind == "desktop" {
		icon, btn = iconHost, m.TermFitThisWindow()
		if label != "" {
			msg = m.TermDesktopSized(label)
		} else {
			msg = m.TermDesktopSizedUnnamed()
		}
	}
	pillH := sz(36)
	badge := sz(24)
	ui.Row().Key("phone-sized").Style(
		style.NoShrink(true),
		style.Background(style.Palette.Background),
		style.Padding(8, 12, 2, 12),
		style.Align(style.Center),
	).Children(func() {
		ui.Row().Key("phone-sized-pill").Style(
			style.Height(pillH),
			style.Shrink(1),
			style.MinWidth(0),
			style.Padding(0, 6),
			style.Gap(8),
			style.Radius(full(pillH)),
			style.Align(style.Center),
			style.Background(softBubble(t, style.Palette.Accent)),
			style.BorderWidth(hairline),
			style.BorderColor(softBubbleBorder(t, style.Palette.Accent)),
		).Children(func() {
			ui.Box().Style(
				style.Width(badge),
				style.Height(badge),
				style.Radius(full(badge)),
				style.Background(p.tint),
				style.Align(style.Center),
				style.Justify(style.Center),
				style.NoShrink(true),
			).Children(func() {
				styledIcon(icon, fsSmall, style.Palette.Accent)
			})
			ui.Text(msg).Style(
				style.FontSize(fsSmall),
				style.TextColor(noticeTextColor()),
				style.Margin(0, 0, 2*cjkLift, 0),
				style.SingleLine(true),
				style.Shrink(1),
				style.MinWidth(0),
			).Tooltip(msg)
			ui.Box().Style(
				style.Width(hairline),
				style.Height(sz(12)),
				style.NoShrink(true),
				style.Background(softBubbleBorder(t, style.Palette.Accent)),
			)
			pressable(compactTintPillButton(iconFitWindow, btn)).OnClick(func() { a.reclaimSize(m, id) })
		})
	})
}

// missingBar 是目录不在了、但还开着终端或文件时，标签栏下面的一条提示。
func (a *app) missingBar(w *workspace) {
	m := L()
	paneNoticeBar("missing", iconInfo, style.Palette.Danger, m.TabMissingFolder(shortPath(w.Path)), w.Path, func() {
		pressable(compactButton(m.TabLocateFolder())).OnClick(func() { a.relocateWorkspace(m, *w) })
		pressable(compactButton(missingRemoveLabel(m, w))).OnClick(func() { a.askRemoveMissing(m, *w) })
	})
}

// missingActions 是空工作区页在目录不在了时代替启动按钮的说明和操作。
func (a *app) missingActions(w *workspace) {
	t := curTheme()
	m := L()
	ui.Column().Style(style.Gap(12), style.Padding(16), style.Radius(rCard), style.Background(soft(t, style.Palette.Danger))).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			styledIcon(iconInfo, smallIcon(), style.Palette.Danger)
			bodyText(m.TabMissingTitle(), style.FontWeight(style.Weight(fwMedium)))
		})
		mutedText(m.TabMissingBody(), style.LineHeight(1.5))
		ui.Row().Style(style.Gap(8)).Children(func() {
			pressable(accentButton(m.TabLocateFolder())).OnClick(func() { a.relocateWorkspace(m, *w) })
			pressable(textButton(missingRemoveLabel(m, w))).OnClick(func() { a.askRemoveMissing(m, *w) })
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

// rightPanelShown 返回右侧浮层面板当前滑入进度；存在动画源时响应式读取，避免整树重建。
func (a *app) rightPanelShown() float32 {
	if a.panelAnim != nil {
		return a.panelAnim.Get()
	}
	return a.panelShown
}

// mainBody 是标签栏下面的浮层容器：日志、分支弹窗与右侧滑入面板均浮在各格上方。
// 右侧面板仅在可见性跨越阈值或落定态切换时挂载/重建，滑移动画全程走 LiveOpacity/LivePose 零重建合成。
func (a *app) mainBody(wsID string, ensureSynced func() uint64, panelAnim *ui.Animated) {
	// 右侧面板、Git 日志这些浮在标签栏下面，不挤压终端：终端宽度一变，程序就要按新列数重排输出。
	// 这一层不接指针，底下的各格照常点得到
	body := ui.Column().Key("overlays").Style(style.Position(style.Absolute), style.Top(titleHeight()), style.Left(0), style.Right(0), style.Bottom(0)).PassThrough(true)
	ui.Effect(func() {
		ensureSynced()
		showing := panelAnim.Get() >= 0.01
		curW := a.workspace(wsID)
		var cur *terminalInfo
		if curW != nil {
			cur = a.currentTerminal(curW)
		}
		if a.state.RightPanel != "" {
			a.lastPanel = a.state.RightPanel
		}
		// 图片面板已不可见（收起、切到别的面板或普通终端）时及时释放位图。
		wantImages := showing && a.lastPanel == panelImages && cur != nil && cur.Agent != ""
		if !wantImages && a.images.term != "" {
			a.closeImages()
		}
	})
	body.Children(func() {
		a.logPanelHost(wsID, body, ensureSynced)
		a.reactive(func() {
			curW := a.workspace(wsID)
			if curW == nil {
				return
			}
			a.branchPopupView(curW)
		})
		ui.Show(func() bool { return panelAnim.Get() >= 0.01 }, func() {
			panelHoldSig := ui.NewSignal(uint64(0))
			panelHold := &dragHoldState{bump: func() {
				panelHoldSig.Update(func(n uint64) uint64 { return n + 1 })
			}}
			type rightPanelKey struct {
				rev      uint64
				panelRev uint64
				settled  bool
				theme    *ui.Theme
			}
			var lastKey rightPanelKey
			var hasKey bool
			// 仅在是否停稳（>=1，用于开启图片卡片拖拽）或业务状态变更时重建，滑移中间帧由 LiveOpacity/LivePose 合成；
			// 面板内右键菜单打开期间暂缓重建，防止悬停或后台刷脏撕毁菜单。
			ui.DynamicOn(func() rightPanelKey {
				rev := ensureSynced()
				panelRev := a.sigs.panelSig().Get()
				settled := panelAnim.Get() >= 1
				panelHoldSig.Get()
				th := curTheme()
				if hasKey && panelHold.active() && lastKey.theme == th {
					return lastKey
				}
				lastKey = rightPanelKey{rev: rev, panelRev: panelRev, settled: settled, theme: th}
				hasKey = true
				return lastKey
			}, func(k rightPanelKey) {
				a.sigs.inBuild++
				defer func() { a.sigs.inBuild-- }()
				curW := a.workspace(wsID)
				if curW == nil {
					return
				}
				cur := a.currentTerminal(curW)
				if a.state.RightPanel != "" {
					a.lastPanel = a.state.RightPanel
				}
				if k.settled {
					a.panelShown = 1
				} else {
					a.panelShown = panelAnim.Peek()
				}
				withMenuHold(panelHold, func() {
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
							ui.DynamicOn(a.sigs.hoverPreviewSig().Get, func(uint64) {
								a.imagePreview(body)
							})
						}
					}
					if drawn {
						panel.Style(
							ui.LiveOpacity(panelAnim),
							ui.LivePose(func() style.Transform {
								return style.Transform{X: (1 - panelAnim.Get()) * 24}
							}),
						)
						// 点面板外面任何地方都收起，这一下照常落到下面的终端或按钮上
						panel.OnPressOutside(func() {
							if a.state.RightPanel != "" && !a.overPanelButton && !(a.lastPanel == panelImages && a.images.menuActive) {
								a.state.RightPanel = ""
								a.saveState()
								a.markDirty()
							}
						})
					}
				})
			})
		})
	})
}

// termPane 画主区域的一格终端：终端视图稳定挂载不随普通脏刷新重建，
// 右键菜单、启动提示、会话按钮、查找栏、链接卡片放进独立响应式叠层。
func (a *app) termPane(i int, cur *terminalInfo) {
	v := a.panes[i]
	// 留一点内边距，文字不贴边；右侧不额外留内边距，让终端滚动条贴近右边缘（终端视图本身保留 padX 文字边距）
	area := ui.Box().Key(i).Style(style.Grow(1), style.Background(style.Palette.Background)).Ref(&a.termAreaRef[i])
	if normalizePaneDensity(a.windowOwner().state.PaneDensity) == paneDensityComfortable {
		area.Style(style.Padding(8, 0, 6, 12))
	} else {
		area.Style(style.Padding(6, 0, 2, 12))
	}
	v.dir = v.term.Dir()
	v.area = area
	v.term.SetResizeDeferred(a.paneResizeDeferred())
	a.termDrop(area, v, cur.Agent)

	var tv ui.Element
	area.Children(func() {
		tv = terminal.View(v.term).Key(v.id).Style(style.Width(style.Fill), style.Height(style.Fill))
		// 分栏时只有焦点格自动拿焦点：几格都要的话谁拿到看搭界面的顺序
		if i == a.pane {
			tv.AutoFocus()
		}
		if a.focusTerm && i == a.pane {
			a.focusTerm = false
			if a.renaming == "" {
				tv.Focus()
			}
		}
		// 右键菜单由终端插件交来位置，Posse 自己画（termMenu）；独立订阅 termCtxSig，不被无关 markDirty 撕毁。
		ui.DynamicOn(a.sigs.termCtxSig().Get, func(uint64) {
			if a.termCtxID != v.id || !a.termCtx.open {
				return
			}
			menuState := a.captureTermMenuState(v, v.id)
			contextMenuAt(&a.termCtx, func(m *popMenu) { a.termMenuWithState(L(), m, v, menuState) })
		})
		a.startingHint(v, cur)
		a.reactive(func() {
			_, liveCur := a.findTerminal(v.id)
			if liveCur == nil {
				liveCur = cur
			}
			rightmost := i < len(a.cols) && a.cols[i].right
			a.sessionButtons(liveCur, rightmost)
			a.linkCardView(area, v.id)
		})
		ui.DynamicOn(a.sigs.hoverPreviewSig().Get, func(uint64) {
			a.hoverPreviewView(area, v.id)
		})
		a.termFindBar(v, cur)
	})
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		v.dir = v.term.Dir()
		v.term.SetResizeDeferred(a.paneResizeDeferred())
		if a.focusTerm && i == a.pane {
			a.focusTerm = false
			if a.renaming == "" {
				tv.Focus()
			}
		}
	})
}

// startingHint 在程序还没画出任何内容时居中画蜂巢加载动画和"正在启动"：新开的终端要先跑完用户的
// shell 配置再启动 agent，Claude 要一两秒才画第一屏，这期间整块空白像是没反应。
// 接入后等 300ms 再显示，切到已有内容的终端时快照还没到不会闪一下；出现过内容就不再检查。
func (a *app) startingHint(v *termView, cur *terminalInfo) {
	c := ui.Current()
	const settle, giveUp = 300 * time.Millisecond, 20 * time.Second
	if v.painted {
		return
	}
	tick := ui.NewSignal(uint64(0))
	ui.Dynamic(func() {
		tick.Get()
		if v.painted {
			return
		}
		_, liveCur := a.findTerminal(v.id)
		if liveCur == nil {
			liveCur = cur
		}
		if !liveCur.Running {
			return
		}
		since := time.Since(v.attached)
		if since > giveUp || strings.TrimSpace(v.term.Text()) != "" {
			v.painted = true
			return
		}
		cancel := c.After(100*time.Millisecond, func() {
			tick.Update(func(n uint64) uint64 { return n + 1 })
		})
		ui.OnCleanup(cancel)
		if since < settle {
			return
		}
		_ = currentTheme(c)

		name := L().TermName()
		if liveCur.Agent != "" {
			name = agentTitle(liveCur.Agent)
		}
		label := L().TermStarting(name)
		ui.Box().Key("starting-hint").Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorDefault)).Children(func() {
			ui.Column().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
				posseLoader(tileLarge(), style.Palette.Accent, reduceMotion(c))
				bodyText(label, style.TextColor(style.Palette.TextMuted))
			})
		})
	})
}

// firstRun 是还没有项目时的引导：空界面是去行动的邀请。
func (a *app) firstRun() {
	t, p := curPalette()
	m := L()
	ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		emptyCard().Children(func() {
			tile(iconHexOutline, 48, soft(t, p.honey), p.honey)
			titleText(m.SidebarFirstRunTitle(), fsPage)
			ui.Row().Style(style.Gap(8)).Children(func() {
				pressable(accentButton(m.SidebarAddProject())).OnClick(func() {
					go a.addProject(m)
				})
			})
		})
	})
}

func (a *app) emptyWorkspace(w *workspace) {
	sc := ui.ScrollView().Key("empty-workspace").TrackScroll(a.scrollSlot("empty-ws", w.ID)).Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0))
	size := sc.Size()
	agents := a.agentChoices()
	calcWidth := func(vp ui.Size) float32 {
		if vp.Width > 0 && vp.Height > 0 {
			a.emptyHeight, a.emptyWidth = vp.Height, vp.Width
		}
		width := max(float32(600), float32(len(agents)+1)*(launchTileMin()+launchGap)-launchGap)
		if a.emptyWidth > 0 {
			width = max(min(width, a.emptyWidth-2*emptyPad), launchTileMin())
		}
		return width
	}
	sc.Children(func() {
		// 宽/高由响应式样式连续跟随窗口尺寸，仅在跨越磁贴列数阈值时重建网格。
		ui.Column().Style(
			style.MinHeight(func() float32 {
				calcWidth(size.Get())
				return a.emptyHeight
			}),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Padding(emptyPad),
		).Children(func() {
			ui.Column().Style(
				style.Width(func() float32 { return calcWidth(size.Get()) }),
				style.Gap(16),
			).Children(func() {
				a.emptyWorkspaceContent(w, agents, func() int {
					return launchColumns(len(agents)+1, calcWidth(size.Get()), launchTileMin())
				})
			})
		})
	})
}

func (a *app) emptyWorkspaceContent(w *workspace, agents []string, colsFn func() int) {
	ui.Row().Style(style.Gap(16), style.Padding(0, 4), style.Align(style.Center)).Children(func() {
		kubaiEmptyIcon(a.wsKubaiIcon(w), 52, style.Palette.Accent)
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
	ui.DynamicOn(colsFn, func(cols int) {
		ui.Box().Style(style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(launchGap)).Children(func() {
			for _, ag := range agents {
				a.launchTile(w, ag, agentVendor(ag))
			}
			a.launchTile(w, "", a.keyText("newTerminal"))
		})
	})
	ui.Row().Style(style.Gap(12), style.Padding(2, 4), style.Justify(style.Center), style.Wrap(true)).Children(func() {
		shortcutHint(a.keyText("newTerminal"), L().EmptyNewTerminal())
		shortcutHint(a.keyText("newWorkspace"), L().EmptyNewWorkspace())
		shortcutHint(keyActionByID("selectTab").text, L().EmptySwitchTerminal())
		if w.ID != chatVirtualID {
			shortcutHint(a.keyText("quickOpen"), L().EmptyOpenFile())
		}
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

type launchTileState struct {
	open    bool
	wasOpen bool
	inst    uint64
	draft   agentLaunchPref
}

var launchTileStates = map[string]*launchTileState{}

func getLaunchTileState(key string) *launchTileState {
	st := launchTileStates[key]
	if st == nil {
		st = &launchTileState{}
		launchTileStates[key] = st
	}
	return st
}

// launchTile 是空工作区里启动 agent 的一格：整卡点击按记忆/默认启动；
// 外层相对定位容器并列承载卡片本体与右上角配置按钮（不嵌套点击冒泡），右键卡片也弹出同一模型/档位浮层。
func (a *app) launchTile(w *workspace, ag, note string) {
	_, pal := curPalette()
	lm := L()
	writable := a.request().canWrite()
	name := agentTitle(ag)
	if ag == "" {
		name = lm.TermName()
	}
	canCfg := writable && agentCanConfigureModel(ag) && a.modelsSupported()
	pref := a.agentPref(ag)
	st := getLaunchTileState(w.ID + ":" + ag)
	wasOpen := st.wasOpen
	st.wasOpen = st.open
	wrap := ui.Box().Key("launch-wrap-" + ag)
	wrapHovered := ui.NewSignal(false)
	wrap.OnHover(wrapHovered.Set)
	wrap.Children(func() {
		bg := pal.wash
		if writable && st.open {
			bg = style.Palette.SurfaceHover
		}
		b := ui.Column().Key("launch-"+ag).Style(
			style.Padding(16, 8, 16, 8),
			style.Gap(8),
			style.Radius(rCard),
			style.Align(style.Center),
			style.Background(bg),
			hoverColorTransition,
		).Label(lm.TermStart(name)).Role(ui.RoleButton).Disabled(!writable)
		if writable && !st.open {
			b.Style(style.Hover(style.Background(style.Palette.SurfaceHover)))
		}
		if writable {
			pressable(b)
		}
		b.Children(func() {
			agentTile(ag, tileLarge()).Tooltip("")
			ui.Column().Style(style.Gap(2), style.Align(style.Center)).Children(func() {
				bodyText(name, style.FontWeight(style.Weight(fwMedium)))
				if canCfg && !pref.isEmpty() {
					drawLaunchSummary(pref)
				} else {
					mutedText(note)
				}
			})
		})
		if writable {
			b.OnClick(func() {
				a.startAgentWithPref(w.ID, ag)
				a.markDirty()
			})
		}
		if canCfg {
			b.OnPointer(func(ev ui.PointerEvent) {
				if ev.Kind == ui.PointerPress && (ev.Button == 1 || (ev.Button == 0 && ev.Mods&ui.Ctrl != 0)) {
					if !st.open {
						st.inst = launchPanelSeq.Add(1)
					}
					st.open = true
					a.markDirty()
				}
			})
			ui.Show(func() bool { return wrapHovered.Get() || st.open }, func() {
				cfgBtn := iconButtonSized(iconSliders, lm.LaunchConfigureAgent(name), compactBox(), smallIcon()).Style(style.Position(style.Absolute), style.Top(6), style.Right(6))
				if st.open {
					cfgBtn.Style(style.Background(pal.tint))
				}
				pressable(cfgBtn).OnClick(func() {
					st.open = !st.open
					if st.open {
						st.inst = launchPanelSeq.Add(1)
					}
					a.markDirty()
				})
			})
		}
	})
	if canCfg && st.open {
		if !wasOpen {
			st.draft = pref.clone()
		}
		a.agentLaunchOverlay(wrap, agentLaunchPanelOpts{
			key:            fmt.Sprintf("tile-%s-%s-%d", w.ID, ag, st.inst),
			agent:          ag,
			pref:           &st.draft,
			showPrompt:     true,
			closeOnOutside: true,
			fresh:          !wasOpen,
			onLaunch: func(next agentLaunchPref, prompt string) {
				a.saveAgentPref(ag, next)
				a.startTerminalWith(w.ID, ag, a.resolvedPrefModel(ag, next), prompt)
				st.open = false
				a.markDirty()
			},
			onEscape: func() {
				st.open = false
				a.markDirty()
			},
		})
	}
}

func shortcutHint(keys, label string) {
	ui.Row().Style(style.Gap(6)).Children(func() {
		smallText(keys, style.Palette.Text, style.Padding(2, 6), style.Radius(rSmall), style.Background(style.Palette.Surface))
		mutedText(label)
	})
}

// tab 是第 i 格标签栏里的一个终端；active 是这格选中的，focused 表示这格是焦点格。
func (a *app) tab(w *workspace, term terminalInfo, i int, active, focused bool) {
	t, pal := curPalette()
	// 右边多留 4：左边的状态图标自带留白，两边都是 8 时文字一侧显得挤
	rowHovered := ui.NewSignal(false)
	closeKeep := ui.NewSignal(false)
	baseBg := style.Transparent
	if active {
		baseBg = style.Palette.SurfacePressed
	}
	row := ui.Row().Key(term.ID).Style(
		style.Height(sz(28)),
		style.Padding(0, 12, 0, 8),
		style.Gap(6),
		style.Radius(rControl),
		style.Shrink(1),
		style.MaxWidth(tabMaxW),
		style.Background(baseBg),
		hoverColorTransition,
	)
	if !active {
		row.Style(style.Hover(style.Background(pal.wash)))
	}
	row.OnHover(rowHovered.Set)
	a.revealTab(row, i, term.ID, active)
	marked := active && focused && a.splitShown()
	rowBg := t.Resolve(baseBg)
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
		row.Style(style.BorderWidth(focusRing), style.BorderColor(style.Palette.Focus))
	} else {
		row.KeepFocus()
	}
	waiting := status == agent.StatusWaiting
	iconAgent := displayAgent(term)
	hasTile := hasSessionTile(term)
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
			tw, _ := measureSpans(0, ui.Span{Text: L().TermPending(), Style: style.FontSize(fsSmall)})
			add(tw)
		}
		var nw, dw float32
		if showName {
			nw, _ = measureSpans(0, ui.Span{Text: name, Style: style.FontSize(fsSmall)})
			add(nw)
		}
		if showDetail {
			dw, _ = measureSpans(0, ui.Span{Text: detail, Style: style.FontSize(fsSmall)})
			add(dw)
		}
		natural := used + float32(max(items-1, 0))*6
		if natural > tabMaxW {
			avail := tabMaxW - (natural - nw - dw) - 1
			if showName {
				name = fitText(name, fsSmall, avail)
				nw, _ = measureSpans(0, ui.Span{Text: name, Style: style.FontSize(fsSmall)})
				avail -= nw
			}
			if showDetail {
				detail = fitText(detail, fsSmall, avail)
				showDetail = detail != ""
			}
		}
	}
	row.Children(func() {
		if status != "" {
			a.statusIcon(term.ID, status, smallIcon())
		} else if !hasTile {
			styledIcon(iconTerminal, smallIcon(), style.Palette.TextMuted)
		}
		// agent 终端（含已固定会话退出回 shell 后保留原身份或带固定/飞书角标的终端）用色块图标；还没有标题时照旧写名字，标签不至于只剩图标。
		// 图标和左边的状态格一样大
		if hasTile {
			a.sessionTerminalTile(term, iconAgent, smallIcon(), term.Pinned, false, term.Lark, rowBg.Over(pal.band))
		}
		if renaming {
			a.renameInput(term)
			return
		}
		if showName {
			tabText(ui.Text(name).Style(style.FontSize(fsSmall), style.Shrink(1), style.SingleLine(true)), active)
		}
		// 待处理时只显示这个提示，标题让位，标签不至于挤成一串
		if waiting {
			// 字号、字重和别的标签标题一样，只用琥珀色区分
			label := ui.Text(L().TermPending()).Style(style.FontSize(fsSmall), style.NoShrink(true))
			tabText(label, active)
			label.Style(style.TextColor(pal.honey))
		} else if showDetail {
			title := ui.Text(detail).Style(style.FontSize(fsSmall), style.Shrink(1), style.SingleLine(true))
			if term.Agent != "" {
				tabText(title, active)
			} else {
				title.Style(style.TextColor(style.Palette.TextMuted), style.Margin(0, 0, cjkLift, 0))
			}
		}
		// 关闭按钮只在悬停时出现（选中的也一样），平时省下这一格多放标题，切换标签时宽度也不变
		band := pal.band
		hoverBg := rowBg
		if !active {
			hoverBg = pal.wash
		}
		ui.Show(func() bool { return rowHovered.Get() || closeKeep.Get() }, func() {
			// x 浮在右端盖住标题末尾，不占排版位置：悬停时标签不变宽，后面的标签不跟着动。
			// 底下先垫标签栏的底色再叠标签的底色（悬停的底是半透明的），左边一段渐隐进标题
			ui.Row().Key("close-over").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(2), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Width(12), style.Height(miniBox()), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
					fadeIn(p, r, band, hoverBg)
				})
				ui.Box().Style(style.Width(miniBox()), style.Height(miniBox()), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
					p.Fill(r, band, 0)
					p.Fill(r, hoverBg, 0)
				}).Children(func() { a.tabClose(w, term, closeKeep) })
			})
		})
	})
	// 改名时不能拖：在输入框里拖着选文字会变成拖标签
	if renaming {
		if marked {
			tabMark(row)
		}
	} else {
		a.reorderableTab(row, w, term.ID, i, marked)
	}
	row.OnClick(func() {
		if i == a.parkedPreviewCol(w) {
			a.clearParkedPreview()
		}
		a.selectKey(w, term.ID, true)
		a.markDirty()
	})
	// 双击改名、中键关闭，和 iTerm、Ghostty、浏览器、Orca 一样
	row.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind != ui.PointerPress {
			return
		}
		if ev.Button == 2 {
			a.askClose(L(), term)
			a.markDirty()
			return
		}
		if ev.Button == 0 && ev.Clicks == 2 && !renaming {
			a.startRename(L(), term)
			a.markDirty()
		}
	})
	row.Tooltip(tabTooltipWith(L(), term, a.defaultTaskTitle(term)))
	contextMenuKey(row, "tab:"+term.ID, func(m *popMenu) { a.tabMenu(L(), m, w, term) })
}

// tabClose 是终端标签上的关闭按钮。
func (a *app) tabClose(w *workspace, term terminalInfo, keep *ui.Signal[bool]) {
	closeBtn := ui.Box().Key("close").Style(
		style.Width(miniBox()),
		style.Height(miniBox()),
		style.Radius(rSmall),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(style.Transparent),
		style.Hover(style.Background(style.Palette.SurfacePressed)),
		hoverColorTransition,
	).Label(L().TermClose()).Tooltip(a.withKey(L().TermClose(), "closeTab"))
	closeBtn.Children(func() { ui.Icon(iconClose).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted)) })
	closeBtn.OnClick(func() {
		a.askClose(L(), term)
		a.markDirty()
	})
	// 短标签悬停时关闭按钮可能盖住文字中段：右键与中键仍照标签本体生效，并在右键弹出期间保活节点。
	closeBtn.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind != ui.PointerPress {
			return
		}
		if ev.Button == 2 {
			a.askClose(L(), term)
			a.markDirty()
			return
		}
		if ev.Button == 1 || (ev.Button == 0 && ev.Mods&ui.Ctrl != 0) {
			if keep != nil {
				keep.Set(true)
			}
		}
	})
	contextMenuKey(closeBtn, "tab-close:"+term.ID, func(m *popMenu) { a.tabMenu(L(), m, w, term) })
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
		if term.CanDetachToWritable {
			busy := term.AgentState != nil && (term.AgentState.Status == agent.StatusWorking || term.AgentState.Status == agent.StatusWaiting)
			if m.Item(l.ChatPermDetachAction()).Icon(iconShieldHalf).Disabled(a.restarting[term.ID] || busy).Chosen() {
				target := term
				a.confirm(
					l.ChatPermDetachConfirmTitle(),
					l.ChatPermDetachConfirmBody(agentTitle(target.Agent)),
					l.ChatPermDetachAction(),
					func() {
						a.runOnMain(func() { a.detachReadOnlyTerminal(target) })
					},
				)
			}
		}
		topGroup = true
	}
	if topGroup {
		m.Separator()
	}
	if a.turnSnapshotMenuItems(l, m, term) {
		m.Separator()
	}
	if !term.Parked || canWrite {
		if m.Item(l.TabRename()).Icon(iconPencil).Chosen() {
			if reveal != nil {
				reveal()
			}
			a.startRename(l, term)
		}
		if a.canSkillRenameTerm(term, canWrite) {
			if m.Item(l.TabRenameWithSkill(skillRenameCommand(term.Agent))).Icon(iconSkill).Chosen() {
				a.renameWithSkill(l, term)
			}
		}
		if term.Name != "" && m.Item(l.TabResetName()).Icon(iconRollback).Chosen() {
			a.renameTerminal(term.ID, "")
		}
		m.Separator()
	}
	task := a.taskByWorker(term.ID)
	if task != nil && task.Group != "" && a.groupCount[task.Group] > 1 {
		if m.Item(l.TabCompareGroup(a.groupCount[task.Group])).Icon(iconCode).Chosen() {
			a.openTaskGroup(task.Group)
		}
		m.Separator()
	}
	menuCopyItem(m, l.TabCopyRef(), tabRef(l, term, task))
	menuCopyItem(m, l.TabCopyTerminalId(), term.ID)
	if task != nil {
		menuCopyItem(m, l.TabCopyTaskId(), task.ID)
	}
	if sid := sessionID(term); sid != "" {
		menuCopyItem(m, l.TermCopySessionId(), sid)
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
	if active && i < maxColumns {
		a.activeTabRef[i] = row
		if a.shownTab[i] != id {
			a.shownTab[i] = id
			row.ScrollIntoView(ui.ScrollIntoViewOptions{})
		}
	}
}

// tabText 是标签上的主文字：没选中时用次要色。中文字形在行框里偏下，提半个像素才看着居中。
// 选中不加粗：长标题缩到标签最大宽度时，加粗的字截断的位置不同，切换时文字会跳。
// tabMaxW 是终端标签的最大宽度，不随字号缩放。
const tabMaxW = 260

// fitText 把 s 截到 size 字号下不超过 maxW 宽，截了的末尾带省略号；连省略号都放不下时是空串。
func fitText(s string, size, maxW float32) string {
	width := func(s string) float32 {
		w, _ := measureSpans(0, ui.Span{Text: s, Style: style.FontSize(size)})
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
	e.Style(style.Margin(0, 0, cjkLift, 0))
	if !active {
		e.Style(style.TextColor(style.Palette.TextMuted))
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
	return w.title(m, a.isChatProject(w.ProjectID))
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
	case "opencode":
		return "OpenCode"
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
	case "opencode":
		return "Anomaly"
	}
	return ""
}

// --- 控件

var pressScaleTransition = ui.Animate(&ui.Transition{
	Animation: ui.Animation{Duration: 100 * time.Millisecond, Ease: ui.EaseOut},
	Pose:      true,
})

// pressable 给按钮按下时 0.98 的缩放反馈。
func pressable(e ui.Element) ui.Element {
	return e.Style(style.Pressed(style.Scale(0.98)), pressScaleTransition)
}

// iconButton 是只有图标的无边框按钮，大小跟着设置里的图标大小（buttonBox、iconSize）。
func iconButton(icon *ui.SVG, label string) ui.Element {
	return iconButtonSized(icon, label, buttonBox(), iconSize)
}

func iconButtonSized(icon *ui.SVG, label string, box, glyph float32) ui.Element {
	return quietIconButton(icon, label, box, glyph).Tooltip(label)
}

// toggleIconButton 是带开关状态的小图标按钮（图片的棋盘格、改动页的按目录分组），开着时垫强调色淡底。
func toggleIconButton(key string, icon *ui.SVG, label string, on bool) ui.Element {
	return toggleIconButtonSized(key, icon, label, on, compactBox(), fsBody, rRow)
}

// toggleIconButtonSized 同 toggleIconButton，方框、图标和圆角自定（顶栏里和 iconButton 一样大）。
func toggleIconButtonSized(key string, icon *ui.SVG, label string, on bool, box, glyph, radius float32) ui.Element {
	return toggleIconBox(key, icon, label, on, box, glyph, radius)
}

// toggleIconBox 画 toggleIconButtonSized 的按钮并返回它，好接 menuButton 或 OnClick。
func toggleIconBox(key string, icon *ui.SVG, label string, on bool, box, glyph, radius float32) ui.Element {
	_, pal := curPalette()
	b := ui.Box().Key(key).Style(
		style.Width(box),
		style.Height(box),
		style.Radius(radius),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Tooltip(label).Checked(on)
	if on {
		b.Style(style.Background(pal.tint), style.TextColor(style.Palette.Accent))
	} else {
		b.Style(
			style.Background(style.Transparent),
			style.TextColor(style.Palette.TextMuted),
			style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
		)
	}
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(glyph)) })
	return b
}

// quietIconButton 是不带悬停提示的图标按钮，用在一眼认得出、提示反而挡视线的地方（终端右上角的会话按钮）。
func quietIconButton(icon *ui.SVG, label string, box, glyph float32) ui.Element {
	b := ui.Box().Style(
		style.Width(box),
		style.Height(box),
		style.Radius(box/4),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(style.Transparent),
		style.TextColor(style.Palette.TextMuted),
		style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
		hoverColorTransition,
	).Label(label)
	pressable(b)
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(glyph)) })
	return b
}

// --- 对话框

func (a *app) confirmDialog() {
	c := ui.Current()
	openSig := ui.NewSignal(a.confirming)
	seenSeq := a.confirmSeq
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		if openSig.Peek() != a.confirming {
			openSig.Set(a.confirming)
		}
		if a.confirming && a.confirmSeq != seenSeq {
			seenSeq = a.confirmSeq
			// confirmChoice / confirmCancelChoice 在 confirm() 标脏之后才补写 confirmAlt* 与 confirmFocusCancel，
			// 同步刷新会漏掉后补字段，借帧前 Post 重绘一次使三按钮与默认焦点立即一致。
			c.Post(a.markDirty)
		}
	})
	// 点遮罩不关，免得误点丢掉要确认的事；取消按钮和 Esc 会先把 a.confirming 置 false。
	ui.Watch(openSig.Get, func(on, _ bool) {
		if !on && a.confirming {
			openSig.Set(true)
		}
	})
	ui.Dialog(openSig, func(panel ui.Element) {
		dismissConfirm := func() {
			a.confirming = false
			a.cancelConfirmation()
			a.markDirty()
		}
		panel.OnShortcut(0, ui.KeyEscape, dismissConfirm)
		a.reactive(func() {
			if !a.confirming {
				return
			}
			ui.Column().Style(style.Width(340), style.Gap(8)).Children(func() {
				titleText(a.confirmTitle, fsTitle)
				if a.confirmSubtitle != "" {
					bodyText(
						a.confirmSubtitle,
						style.FontWeight(style.Weight(fwMedium)),
						style.TextColor(style.Palette.Text),
						style.LineHeight(1.4),
						style.MaxLines(2),
					).Tooltip(a.confirmSubtitle)
				}
				if a.confirmBody != "" {
					bodyText(a.confirmBody, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
				}
				ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
					// 键盘：打开时选中取消（关闭、删除这类确认误按回车也不出事），←→ 和 Tab 换按钮，回车、空格按下选中的
					focusOK := a.confirmDo == nil || (a.confirmAltDo != nil && !a.confirmFocusCancel)
					var cancel ui.Element
					if a.confirmDo != nil {
						cancel = confirmButton(pressable(textButton(L().CommonCancel())))
						if !focusOK {
							cancel.AutoFocus()
						}
						cancel.OnClick(dismissConfirm)
					}
					var alt ui.Element
					if a.confirmAltDo != nil {
						alt = confirmButton(pressable(textButton(a.confirmAltVerb)))
						alt.OnClick(func() {
							fn := a.confirmAltDo
							dismissConfirm()
							if fn != nil {
								go fn()
							}
						})
					}
					ok := confirmButton(pressable(accentButton(a.confirmVerb)))
					if focusOK {
						ok.AutoFocus()
					}
					ok.OnClick(func() {
						fn := a.confirmDo
						a.confirming = false
						a.confirmCancel = nil
						a.markDirty()
						if fn != nil {
							go fn()
						}
					})
					if a.confirmDo != nil && a.confirmAltDo != nil {
						cancel.OnShortcut(0, ui.KeyRight, func() { alt.Focus() })
						alt.OnShortcut(0, ui.KeyLeft, func() { cancel.Focus() })
						alt.OnShortcut(0, ui.KeyRight, func() { ok.Focus() })
						ok.OnShortcut(0, ui.KeyLeft, func() { alt.Focus() })
					} else if a.confirmDo != nil {
						cancel.OnShortcut(0, ui.KeyRight, func() { ok.Focus() })
						ok.OnShortcut(0, ui.KeyLeft, func() { cancel.Focus() })
					}
				})
			})
		})
	})
}

// confirmButton 给确认框的按钮画选中框：打开时焦点不是从键盘来的，mygo 自己的聚焦框不画，这里一直画。
func confirmButton(b ui.Element) ui.Element {
	b.FocusRing(false)
	b.OnFocus(func(bool) { b.Repaint() })
	b.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if b.Focused() {
			p.FocusRing(r, rControl)
		}
	})
	return b
}

func (a *app) projectByName(name string) *project {
	for i := range a.projects {
		if a.projects[i].Name == name {
			return &a.projects[i]
		}
	}
	return nil
}

func (a *app) newWorkspaceDialog() {
	openSig := a.dialogOpenSig(&a.creating, func() { a.newLaunchOpen = false })
	anchoredDialog(openSig, 0.11, func(panel ui.Element) {
		panel.Key("new-workspace-dialog").Style(style.MaxWidth(600))
		needFocus := true
		a.reactive(func() {
			if !a.creating {
				return
			}
			m := L()
			// 英文的 agent 选择条（"Workspace Only" 加五家带图标 agent）在 480 里偏挤，给到 560
			ui.Column().Style(style.Width(560), style.MaxWidth(style.Percent(100)), style.Gap(12), style.Shrink(1), style.MinHeight(0)).Children(func() {
				titleText(m.NewWorkspaceTitle(), fsTitle).Style(style.NoShrink(true))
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
				choices := a.newAgentChoices()
				if a.newAgent >= len(choices) {
					a.newAgent = 0
				}
				submit := func() {
					if strings.TrimSpace(a.newName) == "" {
						return
					}
					a.creating = false
					a.newLaunchOpen = false
					a.markDirty()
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
				ui.ScrollView().Style(style.Margin(0, -dialogPad), style.Shrink(1), style.MinHeight(0)).Children(func() {
					ui.Column().Style(style.Gap(12), style.Padding(2, dialogPad)).Children(func() {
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
							mutedText(hint)
							if len(repos) > 0 {
								ui.Row().Style(style.Wrap(true), style.Gap(12), style.Padding(4, 0, 0, 0)).Children(func() {
									for _, repo := range repos {
										r := repo
										sig := ui.NewSignal(a.newRepos[r])
										ui.Checkbox(sig, r).Key("repo:" + r).OnChange(func() {
											a.newRepos[r] = sig.Peek()
											a.markDirty()
										})
									}
								})
							}
						})
						nameIn := fieldInput(&a.newName, m.NewWorkspaceNamePlaceholder())
						nameIn.Key("newws-name")
						nameIn.OnSubmit(submit)
						if needFocus {
							needFocus = false
							nameIn.Element.AutoFocus()
						}
						labels := agentTitles(choices)
						labels[0] = m.NewWorkspaceOnly()
						leads := make([]func(), len(choices))
						for i := 1; i < len(choices); i++ {
							ag := choices[i]
							leads[i] = func() { agentIcon(ag, smallIcon()) }
						}
						segmentedIcons(&a.newAgent, m.NewWorkspaceStartWith(), 8, leads, labels...).OnChange(a.markDirty)
						if a.newAgent != 0 {
							selAg := choices[a.newAgent]
							if agentCanConfigureModel(selAg) && a.modelsSupported() {
								if a.newLaunch == nil {
									a.newLaunch = map[string]agentLaunchPref{}
								}
								pref := a.newLaunch[selAg]
								var pickerEscaped bool
								ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
									bodyText(m.LaunchModelOption(), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
									ui.Spacer()
									pickerEscaped = a.dialogModelChip("newws-model-"+selAg, selAg, &pref, &a.newLaunchOpen)
								})
								a.newLaunch[selAg] = pref
								if pickerEscaped {
									// 右栏模型浮层消费 Esc 后不关闭外层新建工作区 Dialog
									a.creating = true
									ui.Current().Post(func() { openSig.Set(true) })
								}
							} else {
								a.newLaunchOpen = false
							}
							promptIn := fieldInput(&a.newPrompt, m.NewWorkspacePromptPlaceholder())
							promptIn.Key("newws-prompt")
							promptIn.OnSubmit(submit)
						} else {
							a.newLaunchOpen = false
						}
					})
				})
				dialogFooter(m.CommonCancel(), func() {
					a.creating = false
					a.newLaunchOpen = false
					a.markDirty()
				}, func() {
					pressable(accentButton(m.NewWorkspaceCreate())).OnClick(submit)
				})
			})
		})
	})
}
