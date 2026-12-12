package app

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// appSignals 持有 mygo 1.0 保留式引擎驱动窗口刷新的版本信号。
// 过渡期用于替代即时模式的 win.Invalidate()，随着各功能域完成细粒度信号化可逐步拆解。
type appSignals struct {
	once    sync.Once
	rev     *ui.Signal[uint64]
	inBuild int
	postCtx atomic.Pointer[ui.Context]
}

// bindWindowCtx 记录当前挂载的窗口/Tester 上下文，供无窗口测试下后台 a.update 通过 c.Post 唤醒主线程消费 pending。
func (a *app) bindWindowCtx(c *ui.Context) {
	if a == nil || c == nil {
		return
	}
	a.sigs.postCtx.Store(c)
	ui.OnCleanup(func() {
		a.sigs.postCtx.CompareAndSwap(c, nil)
	})
}

func (g *appSignals) ensure() *ui.Signal[uint64] {
	g.once.Do(func() {
		g.rev = ui.NewSignal(uint64(1))
	})
	return g.rev
}

func (g *appSignals) bump() {
	if g.inBuild > 0 {
		return
	}
	sig := g.ensure()
	sig.Update(func(n uint64) uint64 { return n + 1 })
}

func (g *appSignals) track() uint64 {
	return g.ensure().Get()
}

// markDirty 通知本机主窗口及挂载到该 app 的保留式子树刷新。
// 只在界面线程（或测试直接驱动）调用。
func (a *app) markDirty() {
	if a == nil {
		return
	}
	a.sigs.bump()
	if owner := a.windowOwner(); owner != nil && owner != a {
		owner.sigs.bump()
	}
}

// invalidateWin 同时推进保留式信号并触发窗口重绘（用于替代 1.0 中仅重绘的 win.Invalidate）。
func (a *app) invalidateWin(win *mygo.Window) {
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
	if a.sigs.inBuild > 0 {
		fn()
		return
	}
	if ui.InWindow() && a.sigs.postCtx.Load() == nil {
		a.bindWindowCtx(ui.Current())
	}
	ui.Dynamic(func() {
		a.sigs.track()
		if ui.InWindow() {
			c := ui.Current()
			_ = currentTheme(c)
			_ = reduceMotion(c)
		}
		a.sigs.inBuild++
		defer func() { a.sigs.inBuild-- }()
		fn()
	})
}

// measureText 用 1.0 的 ui.ShapeText 测量纯文本宽高（替代已移除的 c.MeasureText / p.MeasureText）。
func measureText(text string, attr s.Attr, maxWidth float32) (float32, float32) {
	l := ui.ShapeText(text, attr, maxWidth)
	return l.Width, l.Height
}

// measureSpans 用 1.0 的 ui.ShapeRichText 测量富文本段宽高（替代 c.MeasureText(w, spans...)）。
func measureSpans(maxWidth float32, spans ...ui.Span) (float32, float32) {
	l := ui.ShapeRichText(spans, s.Attr{}, maxWidth)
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
func ptrSignal[T comparable](ptr *T, onChange func()) *ui.Signal[T] {
	var init T
	if ptr != nil {
		init = *ptr
	}
	sig := ui.NewSignal(init)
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
