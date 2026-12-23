package app

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 右侧面板：标签栏右边的按钮打开，同一时间只开一个，开着哪个记在 ui.json。
const (
	panelUsage   = "usage"
	panelHistory = "history" // 旧版 ui.json 里历史是浮层面板，读进来时改成文件栏里的"历史"
	panelImages  = "images"
	panelCheat   = "cheat"
	panelFiles   = "files" // 旧版 ui.json 里文件栏也是浮层面板，读进来时改成 FilesPanel
)

// panelPoll 是右侧面板的定时刷新：面板开着时每隔一段时间在后台读一次，同一时间只读一次。
type panelPoll struct {
	busy   bool               // 后台正在读
	at     time.Time          // 上次读完的时间，零值表示还没读过
	rev    *ui.Signal[uint64] // 到点唤醒读取它的响应式子树
	cancel func()
}

// due 在画面板时调用，报告现在要不要开始读；要读时记为正在读，读完在界面线程调用 done。
// 不到点时约好到点的回调：通过内部信号唤醒重新检查。
func (p *panelPoll) due(every time.Duration) bool {
	var c *ui.Context
	if ui.InWindow() {
		c = ui.Current()
	}
	if p.busy {
		return false
	}
	if wait := every - time.Since(p.at); wait > 0 {
		if c != nil {
			if p.rev == nil {
				p.rev = ui.NewSignal(uint64(0))
			}
			p.rev.Get()
			if p.cancel == nil {
				p.cancel = c.After(wait, func() {
					p.cancel = nil
					if p.rev != nil {
						p.rev.Update(func(n uint64) uint64 { return n + 1 })
					}
				})
			}
		}
		return false
	}
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.busy = true
	return true
}

func (p *panelPoll) schedule(c *ui.Context, wait time.Duration, onDue func()) {
	if c == nil || onDue == nil || p.cancel != nil {
		return
	}
	p.cancel = c.After(wait, func() {
		p.cancel = nil
		onDue()
	})
}

// dueCallback 与 due 类似，但通过显式回调而非内部信号续期，
// 供 DynamicOn 非跟踪渲染体或定时器回调调用，避免产生 UntrackedRead 或因 !ui.InWindow() 导致周期轮询断链。
func (p *panelPoll) dueCallback(c *ui.Context, every time.Duration, onDue func()) bool {
	if p.busy {
		return false
	}
	if wait := every - time.Since(p.at); wait > 0 {
		if c == nil && ui.InWindow() {
			c = ui.Current()
		}
		p.schedule(c, wait, onDue)
		return false
	}
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.busy = true
	return true
}

func (p *panelPoll) done() {
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.busy, p.at = false, time.Now()
}

// panelWidth 是右侧面板的宽度，各面板一样宽。
const panelWidth = 280

// rightPanel 是右侧面板的外框：浮在终端右侧的卡片，有标题和关闭按钮，body 自己决定滚动。
// 滑入与淡入动画统一由 mainBody 的 panelAnim 驱动，外框用 floatingStatic 避免与 Keyframes 冲突。
func (a *app) rightPanel(title string, body func()) ui.Element {
	return floatingStatic(ui.Column().Style(s.Position(s.Absolute), s.Top(8), s.Right(8), s.Bottom(8), s.Width(panelWidth))).Children(func() {
		ui.Row().Style(s.Padding(16, 12, 12, 16), s.Gap(8), s.Align(s.Center)).Children(func() {
			cardTitle(title).Style(s.Grow(1))
			iconButtonSized(iconClose, L().CommonClose(), compactBox(), smallIcon()).OnClick(func() {
				a.state.RightPanel = ""
				a.saveState()
				a.markDirty()
			})
		})
		body()
	})
}

// panelButton 是终端右上角打开某个右侧面板的按钮（不带悬停提示，见 sessionButtons），开着时垫一层强调色淡底。
func (a *app) panelButton(name string, icon *ui.SVG, label string) {
	c := ui.Current()
	b := quietIconButton(icon, label, buttonBox(), iconSize)
	b.OnHover(func(in bool) {
		a.overPanelButton = in
	})
	if a.state.RightPanel == name {
		b.Style(s.Background(colors(currentTheme(c)).tint))
	}
	b.OnClick(func() {
		if a.state.RightPanel == name {
			a.state.RightPanel = ""
		} else {
			a.state.RightPanel = name
			a.branchPop = nil // 和分支弹窗互斥，见 branchButton
			a.closeSnippets()
		}
		a.saveState()
		a.markDirty()
	})
}
