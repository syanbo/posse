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
	busy bool      // 后台正在读
	at   time.Time // 上次读完的时间，零值表示还没读过
}

// due 在画面板时调用，报告现在要不要开始读；要读时记为正在读，读完在界面线程调用 done。
// 不到点时约好到点的那一帧：界面没有变化时不会自己重建。
func (p *panelPoll) due(every time.Duration) bool {
	c := ui.Current()
	if p.busy {
		return false
	}
	if wait := every - time.Since(p.at); wait > 0 {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(wait)
		return false
	}
	p.busy = true
	return true
}

func (p *panelPoll) done() { p.busy, p.at = false, time.Now() }

// panelWidth 是右侧面板的宽度，各面板一样宽。
const panelWidth = 280

// rightPanel 是右侧面板的外框：浮在终端右侧的卡片，有标题和关闭按钮，body 自己决定滚动。
func (a *app) rightPanel(title string, body func()) ui.Element {
	return floating(ui.Column().Style(s.Position(s.Absolute), s.Top(8), s.Right(8), s.Bottom(8), s.Width(panelWidth))).Children(func() {
		ui.Row().Style(s.Padding(16, 12, 12, 16), s.Gap(8), s.Align(s.Center)).Children(func() {
			cardTitle(title).Style(s.Grow(1))
			// TODO(mygo 1.0): this handler changes a.state.RightPanel, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			iconButtonSized(iconClose, L().CommonClose(), compactBox(), smallIcon()).OnClick(func() {
				a.state.RightPanel = ""
				a.saveState()
			})
		})
		body()
	})
}

// panelButton 是终端右上角打开某个右侧面板的按钮（不带悬停提示，见 sessionButtons），开着时垫一层强调色淡底。
func (a *app) panelButton(name string, icon *ui.SVG, label string) {
	c := ui.Current()
	// TODO(mygo 1.0): quietIconButton no longer takes a context: give the key to the element it makes with .Key
	b := quietIconButton(icon, label, buttonBox(), iconSize)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		a.overPanelButton = true
	}
	if a.state.RightPanel == name {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		b.Background(colors(c.Theme()).tint)
	}
	// TODO(mygo 1.0): this handler changes a.state.RightPanel, a.branchPop, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	b.OnClick(func() {
		if a.state.RightPanel == name {
			a.state.RightPanel = ""
		} else {
			a.state.RightPanel = name
			a.branchPop = nil // 和分支弹窗互斥，见 branchButton
		}
		a.saveState()
	})
}
