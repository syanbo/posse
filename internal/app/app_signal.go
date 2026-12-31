package app

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// appSignals 持有 mygo 1.0 保留式引擎驱动窗口刷新的细粒度域信号。
// 高频局部更新（内存/终端数、底栏用量与防休眠、文件/Git 面板、讨论流、独立设置/角色窗）
// 各自推进独立信号，避免无关子树重建与无障碍句柄抖动；全局结构变更仍经 markDirty 统一广播。
type appSignals struct {
	once            sync.Once
	rev             *ui.Signal[uint64]
	memRev          *ui.Signal[uint64]
	statusRev       *ui.Signal[uint64]
	filesRev        *ui.Signal[uint64]
	discRev         *ui.Signal[uint64]
	settingsRev     *ui.Signal[uint64]
	pluginsRev      *ui.Signal[uint64]
	rolesRev        *ui.Signal[uint64]
	termCtxRev      *ui.Signal[uint64]
	layoutRev       *ui.Signal[uint64]
	hoverPreviewRev *ui.Signal[uint64]
	gitConsoleRev   *ui.Signal[uint64]
	deviceRev       *ui.Signal[uint64]
	panelRev        *ui.Signal[uint64]
	cardModeRev     *ui.Signal[uint64]
	cardViewRev     *ui.Signal[uint64]
	chatLiveRev     *ui.Signal[uint64]
	taskIDsRev      *ui.Signal[uint64]
	inBuild         int
	reactiveSig     *ui.Signal[uint64] // 当前无条件 reactiveOn 订阅的信号，仅用于同域嵌套去重；按键门控的 ui.DynamicOn 不设置此字段
	postCtx         atomic.Pointer[ui.Context]
	postCtxMu       sync.Mutex
	postCtxOrder    []*ui.Context       // 按挂载顺序保序，首个仍存活的上下文（通常为主窗）始终优先，避免设置/角色等副窗劫持主窗 postCtx
	postCtxRefs     map[*ui.Context]int // 按上下文独立引用计数，兼顾动态重建「先建后清」与多窗口并发存活
}

// bindWindowCtx 记录当前挂载的窗口/Tester 上下文，供无窗口测试下后台 a.update 通过 c.Post 唤醒主线程消费 pending。
// 按上下文独立维护引用计数与挂载顺序：动态重建（先建新子树、后清旧子树）不会误清存活上下文，
// 独立设置窗/角色窗打开或关闭也不会劫持或清空仍存活的主窗口 postCtx。
func (a *app) bindWindowCtx(c *ui.Context) {
	if a == nil || c == nil {
		return
	}
	a.sigs.postCtxMu.Lock()
	if a.sigs.postCtxRefs == nil {
		a.sigs.postCtxRefs = map[*ui.Context]int{}
	}
	if a.sigs.postCtxRefs[c] == 0 {
		a.sigs.postCtxOrder = append(a.sigs.postCtxOrder, c)
	}
	a.sigs.postCtxRefs[c]++
	a.sigs.postCtx.Store(a.sigs.postCtxOrder[0])
	a.sigs.postCtxMu.Unlock()
	ui.OnCleanup(func() {
		a.sigs.postCtxMu.Lock()
		if n := a.sigs.postCtxRefs[c]; n > 1 {
			a.sigs.postCtxRefs[c] = n - 1
		} else if n == 1 {
			delete(a.sigs.postCtxRefs, c)
			for i, item := range a.sigs.postCtxOrder {
				if item == c {
					a.sigs.postCtxOrder = append(a.sigs.postCtxOrder[:i], a.sigs.postCtxOrder[i+1:]...)
					break
				}
			}
			if len(a.sigs.postCtxOrder) > 0 {
				a.sigs.postCtx.Store(a.sigs.postCtxOrder[0])
			} else {
				a.sigs.postCtx.Store(nil)
			}
		}
		a.sigs.postCtxMu.Unlock()
	})
}

// uiContext 返回当前窗口上下文；在定时器回调等非构建栈中回退到 postCtx，保证定时续约不因 !ui.InWindow() 断链。
func (a *app) uiContext() *ui.Context {
	if ui.InWindow() {
		return ui.Current()
	}
	if a == nil {
		return nil
	}
	return a.sigs.postCtx.Load()
}

func (g *appSignals) init() {
	g.once.Do(func() {
		g.rev = ui.NewSignal(uint64(1))
		g.memRev = ui.NewSignal(uint64(1))
		g.statusRev = ui.NewSignal(uint64(1))
		g.filesRev = ui.NewSignal(uint64(1))
		g.discRev = ui.NewSignal(uint64(1))
		g.settingsRev = ui.NewSignal(uint64(1))
		g.pluginsRev = ui.NewSignal(uint64(1))
		g.rolesRev = ui.NewSignal(uint64(1))
		g.termCtxRev = ui.NewSignal(uint64(1))
		g.layoutRev = ui.NewSignal(uint64(1))
		g.hoverPreviewRev = ui.NewSignal(uint64(1))
		g.gitConsoleRev = ui.NewSignal(uint64(1))
		g.deviceRev = ui.NewSignal(uint64(1))
		g.panelRev = ui.NewSignal(uint64(1))
		g.cardModeRev = ui.NewSignal(uint64(1))
		g.cardViewRev = ui.NewSignal(uint64(1))
		g.chatLiveRev = ui.NewSignal(uint64(1))
		g.taskIDsRev = ui.NewSignal(uint64(1))
	})
}

func (g *appSignals) ensure() *ui.Signal[uint64]          { g.init(); return g.rev }
func (g *appSignals) memSig() *ui.Signal[uint64]          { g.init(); return g.memRev }
func (g *appSignals) statusSig() *ui.Signal[uint64]       { g.init(); return g.statusRev }
func (g *appSignals) filesSig() *ui.Signal[uint64]        { g.init(); return g.filesRev }
func (g *appSignals) discSig() *ui.Signal[uint64]         { g.init(); return g.discRev }
func (g *appSignals) settingsSig() *ui.Signal[uint64]     { g.init(); return g.settingsRev }
func (g *appSignals) pluginsSig() *ui.Signal[uint64]      { g.init(); return g.pluginsRev }
func (g *appSignals) rolesSig() *ui.Signal[uint64]        { g.init(); return g.rolesRev }
func (g *appSignals) termCtxSig() *ui.Signal[uint64]      { g.init(); return g.termCtxRev }
func (g *appSignals) layoutSig() *ui.Signal[uint64]       { g.init(); return g.layoutRev }
func (g *appSignals) hoverPreviewSig() *ui.Signal[uint64] { g.init(); return g.hoverPreviewRev }
func (g *appSignals) gitConsoleSig() *ui.Signal[uint64]   { g.init(); return g.gitConsoleRev }
func (g *appSignals) deviceSig() *ui.Signal[uint64]       { g.init(); return g.deviceRev }
func (g *appSignals) panelSig() *ui.Signal[uint64]        { g.init(); return g.panelRev }
func (g *appSignals) cardModeSig() *ui.Signal[uint64]     { g.init(); return g.cardModeRev }
func (g *appSignals) cardViewSig() *ui.Signal[uint64]     { g.init(); return g.cardViewRev }
func (g *appSignals) chatLiveSig() *ui.Signal[uint64]     { g.init(); return g.chatLiveRev }
func (g *appSignals) taskIDsSig() *ui.Signal[uint64]      { g.init(); return g.taskIDsRev }

func (g *appSignals) bumpOne(sig *ui.Signal[uint64]) {
	if g.inBuild > 0 {
		return
	}
	sig.Update(func(n uint64) uint64 { return n + 1 })
}

func (g *appSignals) bump() {
	if g.inBuild > 0 {
		return
	}
	g.init()
	inc := func(n uint64) uint64 { return n + 1 }
	g.rev.Update(inc)
	g.memRev.Update(inc)
	g.statusRev.Update(inc)
	g.filesRev.Update(inc)
	g.discRev.Update(inc)
	g.settingsRev.Update(inc)
	g.rolesRev.Update(inc)
	g.layoutRev.Update(inc)
	g.hoverPreviewRev.Update(inc)
	g.gitConsoleRev.Update(inc)
	g.deviceRev.Update(inc)
	g.panelRev.Update(inc)
}

func (g *appSignals) track() uint64    { return g.ensure().Get() }
func (g *appSignals) trackMem() uint64 { return g.memSig().Get() }

func (a *app) bumpScoped(fn func(*appSignals)) {
	if a == nil {
		return
	}
	fn(&a.sigs)
	owner := a.windowOwner()
	if owner != nil && owner != a {
		fn(&owner.sigs)
	}
	// owner 发起的局部刷新也要下发到当前展示中的远端视图，避免远端态漏刷 owner 共享控件。
	if owner == a {
		if disp := a.displayed(); disp != nil && disp != a {
			fn(&disp.sigs)
		}
	}
}

// markDirty 通知本机主窗口及挂载到该 app 的全部保留式子树刷新。
// 只在界面线程（或测试直接驱动）调用。
func (a *app) markDirty() {
	if a == nil {
		return
	}
	a.sigs.bump()
	owner := a.windowOwner()
	if owner != nil && owner != a {
		owner.sigs.bump()
	}
	if disp := a.displayed(); disp != nil && disp != a && disp != owner {
		disp.sigs.bump()
	}
}

// markMemoryDirty 仅刷新底栏内存/运行终端数字段及已打开的内存浮窗，零子树重建。
func (a *app) markMemoryDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.memSig()) })
}

// markStatusDirty 仅刷新底栏状态区（用量、防休眠、分支统计与内存），不重建侧栏/导航/文件/独立窗。
func (a *app) markStatusDirty() {
	a.bumpScoped(func(g *appSignals) {
		g.bumpOne(g.statusSig())
		g.bumpOne(g.memSig())
	})
}

// markFilesDirty 仅刷新右侧文件/Git 面板及底栏分支统计，不重建侧栏/导航/标签栏/独立窗。
func (a *app) markFilesDirty() {
	a.bumpScoped(func(g *appSignals) {
		g.bumpOne(g.filesSig())
		g.bumpOne(g.statusSig())
	})
}

// markDiscDirty 仅刷新当前群聊/讨论页面，不重建侧栏/导航/底栏/独立窗。
func (a *app) markDiscDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.discSig()) })
}

// markSettingsDirty 仅刷新独立设置窗口。
func (a *app) markSettingsDirty() {
	if a == nil {
		return
	}
	owner := a.windowOwner()
	owner.sigs.bumpOne(owner.sigs.settingsSig())
}

// markPluginsDirty 仅刷新「设置 → 插件」页面与弹窗，避免主窗口或其他设置域刷新引发抖动。
func (a *app) markPluginsDirty() {
	if a == nil {
		return
	}
	owner := a.windowOwner()
	owner.sigs.bumpOne(owner.sigs.pluginsSig())
}

// markRolesDirty 仅刷新独立角色/机器人窗口。
func (a *app) markRolesDirty() {
	if a == nil {
		return
	}
	owner := a.rolesOwner()
	owner.sigs.bumpOne(owner.sigs.rolesSig())
}

// openTermContextMenu 在主线程打开指定终端内容区的自绘右键菜单，走独立信号不触发整窗重建。
func (a *app) openTermContextMenu(id string, x, y float32) {
	a.termCtx, a.termCtxID = menuState{open: true, x: x, y: y}, id
	a.sigs.bumpOne(a.sigs.termCtxSig())
}

// markLayoutDirty 仅通知依赖面板宽度/分栏比例/抽屉高度的布局样式重算，拖动把手时不触发子树重建。
func (a *app) markLayoutDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.layoutSig()) })
}

// markHoverPreviewDirty 仅刷新终端悬停图片预览浮层，不触发整窗重建。
func (a *app) markHoverPreviewDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.hoverPreviewSig()) })
}

// markGitConsoleDirty 仅刷新 Git 日志浮层中的操作记录与错误标记，不触发主工作区重建。
func (a *app) markGitConsoleDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.gitConsoleSig()) })
}

// markDeviceDirty 仅刷新底栏设备插件芯片与设备弹窗，不触发主工作区重建。
func (a *app) markDeviceDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.deviceSig()) })
}

// markRightPanelDirty 仅刷新终端右侧抽屉面板（技能与工具/图片），不触发主工作区重建。
func (a *app) markRightPanelDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.panelSig()) })
}

// markCardModeDirty 仅刷新活跃终端 A/B 双面切换（PTY ↔ 结构化阅读）及右侧会话胶囊翻转按钮，不重建外层窗口或侧栏。
func (a *app) markCardModeDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.cardModeSig()) })
}

// markCardViewDirty 仅刷新 B 面结构化阅读内容与折叠态，不触发外层窗口或侧栏重建。
func (a *app) markCardViewDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.cardViewSig()) })
}

// markChatLiveDirty 仅刷新对话视图底部实时草稿与状态胶囊动态文案，不触发消息列表重算与全局重绘。
func (a *app) markChatLiveDirty() {
	a.bumpScoped(func(g *appSignals) { g.bumpOne(g.chatLiveSig()) })
}

// markTaskIDsDirty 在已知任务 ID 集合增减时推进任务芯片信号与 B 面视图信号，让已挂载含任务号的行原地升格。
func (a *app) markTaskIDsDirty() {
	a.bumpScoped(func(g *appSignals) {
		g.bumpOne(g.taskIDsSig())
		g.bumpOne(g.cardViewSig())
	})
}

// invalidateWin 同时推进对应窗口的保留式信号并触发窗口重绘（用于替代 1.0 中仅重绘的 win.Invalidate）。
func (a *app) invalidateWin(win *mygo.Window) {
	if a != nil && win != nil {
		owner := a.windowOwner()
		switch win {
		case owner.settings.win:
			a.markSettingsDirty()
			win.Invalidate()
			return
		case owner.rolesWin.win:
			a.markRolesDirty()
			win.Invalidate()
			return
		}
	}
	a.markDirty()
	if win != nil {
		win.Invalidate()
	}
}

// currentTheme / reduceMotion 读取当前窗口的主题与减动效偏好。
// a.reactive 的 ui.Dynamic 会显式订阅这两项，确保主题或系统偏好变更时整个响应子树都会重建。
func currentTheme(c *ui.Context) *ui.Theme {
	return c.Theme()
}

func reduceMotion(c *ui.Context) bool {
	return c.Preferences().ReduceMotion
}

// curTheme 返回当前窗口的主题（经 currentTheme 间接读取，与 a.reactive 的顶层主题订阅保持一致）。
func curTheme() *ui.Theme {
	return currentTheme(ui.Current())
}

// curPalette 返回当前窗口的主题与 Posse 扩展调色板。
func curPalette() (*ui.Theme, palette) {
	t := currentTheme(ui.Current())
	return t, colors(t)
}

// reactive 在过渡期用 ui.Dynamic 绑定 app 级脏信号，确保依赖普通结构体字段的子树在状态变更时重建。
// 注意：终端、编辑器、WebView、输入框等持久态控件不应放在高频重建的 reactive 内。
func (a *app) reactive(fn func()) {
	a.reactiveOn((*appSignals).ensure, fn)
}

// bumpedWithRev 报告 sig 是否会随全局 bump()（markDirty）同步推进。
func (g *appSignals) bumpedWithRev(sig *ui.Signal[uint64]) bool {
	switch sig {
	case g.rev, g.memRev, g.statusRev, g.filesRev, g.discRev,
		g.settingsRev, g.rolesRev, g.layoutRev, g.hoverPreviewRev,
		g.gitConsoleRev, g.deviceRev, g.panelRev:
		return true
	default:
		return false
	}
}

// subsumedByActive 判断目标信号 sig 是否已被当前外层的无条件 reactiveOn 完全覆盖：
// 一旦跨越 Owner.Run 非跟踪边界（如 ui.DynamicOn/ui.Show/ui.Popover），或外层只置 inBuild、
// 订阅了不同细粒度域信号时，绝不短路，必须新建独立 ui.Dynamic 订阅。
func (g *appSignals) subsumedByActive(sig *ui.Signal[uint64]) bool {
	if !ui.Tracking() {
		return false
	}
	active := g.reactiveSig
	if active == nil {
		return false
	}
	if active == sig {
		return true
	}
	return sig == g.rev && g.bumpedWithRev(active)
}

// reactiveOn 用 ui.Dynamic 仅绑定指定域信号、窗口主题与减动效偏好，避免无关域刷新触发子树重建。
func (a *app) reactiveOn(sel func(*appSignals) *ui.Signal[uint64], fn func()) {
	sig := sel(&a.sigs)
	if a.sigs.subsumedByActive(sig) {
		fn()
		return
	}
	if ui.InWindow() {
		a.bindWindowCtx(ui.Current())
	}
	ui.Dynamic(func() {
		sig.Get()
		if ui.InWindow() {
			c := ui.Current()
			_ = currentTheme(c)
			_ = reduceMotion(c)
			_ = c.Locale()
		}
		prevSig := a.sigs.reactiveSig
		a.sigs.reactiveSig = sig
		a.sigs.inBuild++
		defer func() {
			a.sigs.inBuild--
			a.sigs.reactiveSig = prevSig
		}()
		fn()
	})
}

// measureText 用 1.0 的 ui.ShapeText 测量纯文本宽高（替代已移除的 c.MeasureText / p.MeasureText）。
func measureText(text string, attr s.Attr, maxWidth float32) (float32, float32) {
	l := ui.ShapeText(text, withUIFont(attr), maxWidth)
	return l.Width, l.Height
}

// measureSpans 用 1.0 的 ui.ShapeRichText 测量富文本段宽高（替代 c.MeasureText(w, spans...)）。
func measureSpans(maxWidth float32, spans ...ui.Span) (float32, float32) {
	l := ui.ShapeRichText(spans, withUIFont(s.Attr{}), maxWidth)
	return l.Width, l.Height
}

// hoverColorTransition 是按钮与列表行悬停变色的统一 1.0 动画属性。
var hoverColorTransition = ui.Animate(&ui.Transition{Animation: hover, Colors: true})

// after 在延迟 d 后于主线程执行 fn（若当前存在窗口上下文则用 c.After，否则返回空取消函数）。
func afterUI(d time.Duration, fn func()) func() {
	c := ui.Current()
	if c == nil {
		return func() {}
	}
	return c.After(d, fn)
}

// ptrSignal 为过渡期的指针字段创建局部 Signal，在用户编辑或信号变化时自动写回 *ptr 并回调 onChange。
type livePtrSigEntry struct {
	sig  any
	refs int
}

var (
	livePtrSigsMu sync.Mutex
	livePtrSigs   = map[any]*livePtrSigEntry{}
)

// ptrSignal 把外部值指针桥接成保留式 Signal：
// 在窗口构建期对同一指针复用活跃中的 Signal（引用计数并随 OnCleanup 释放），
// 使 Dynamic 重建时 TextInput/TextArea 的 carry() 保留光标、选区与撤销历史；
// 若外部代码直接改写了 *ptr（与 sig.Peek() 不等），则重建新 Signal 同步新值。
func ptrSignal[T comparable](ptr *T, onChange func()) *ui.Signal[T] {
	var init T
	if ptr != nil {
		init = *ptr
	}
	var sig *ui.Signal[T]
	if ptr != nil && ui.InWindow() {
		livePtrSigsMu.Lock()
		ent := livePtrSigs[ptr]
		if ent != nil {
			if existing, ok := ent.sig.(*ui.Signal[T]); ok && existing.Peek() == init {
				sig = existing
				ent.refs++
			}
		}
		if sig == nil {
			sig = ui.NewSignal(init)
			ent = &livePtrSigEntry{sig: sig, refs: 1}
			livePtrSigs[ptr] = ent
		}
		livePtrSigsMu.Unlock()
		curEnt := ent
		ui.OnCleanup(func() {
			livePtrSigsMu.Lock()
			curEnt.refs--
			if curEnt.refs <= 0 && livePtrSigs[ptr] == curEnt {
				delete(livePtrSigs, ptr)
			}
			livePtrSigsMu.Unlock()
		})
	} else {
		sig = ui.NewSignal(init)
	}
	ui.Watch(sig.Get, func(v, _ T) {
		if ptr != nil && *ptr != v {
			*ptr = v
			if onChange != nil {
				onChange()
			}
		}
	})
	return sig
}

// keyedScroll 按键保留单个滚动槽位：键不变时跨保留式重建恢复滚动位置，
// 键变化（切页/换搜索词/切对象）时重置回顶部，避免 map 无限增长。
type keyedScroll struct {
	key   string
	state ui.ScrollState
}

func (k *keyedScroll) get(key string) *ui.ScrollState {
	if k.key != key {
		k.key = key
		k.state = ui.ScrollState{}
	}
	return &k.state
}

// scrollSlot 返回指定滚动槽位在当前 key 下持久化的 ScrollState，用于跨 reactive 重建保住滚动位置。
func (a *app) scrollSlot(slot, key string) *ui.ScrollState {
	if a.scrollSlots == nil {
		a.scrollSlots = map[string]*keyedScroll{}
	}
	ks := a.scrollSlots[slot]
	if ks == nil {
		ks = &keyedScroll{}
		a.scrollSlots[slot] = ks
	}
	return ks.get(key)
}
