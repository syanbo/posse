package app

import (
	"cmp"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// androidDetachedWindow 是弹出到独立原生窗口的 Android 设备槽位。
// 重连或切换画质会替换 slot.stream，窗口的 ui.View 始终读取当前槽位中的流。
type androidDetachedWindow struct {
	win     *mygo.Window
	shown   bool
	closing bool
	stream  *androidMirrorStream
}

func (a *app) androidDockWidth() float32 {
	owner := a.windowOwner()
	if owner.androidDockDrag.start != 0 {
		return owner.androidDockDrag.width
	}
	w := owner.state.AndroidDockWidth
	if w <= 0 {
		return androidDockDefault()
	}
	return min(max(w, androidDockMin()), androidDockMax())
}

func (a *app) invalidateAndroidWindows() {
	owner := a.windowOwner()
	for _, slot := range owner.androidWindows {
		if slot.win != nil {
			slot.win.Invalidate()
		}
	}
}

func (a *app) openDetachedAndroidSlot(s *androidMirrorStream, hintID, hintTitle string) *androidDetachedWindow {
	owner := a.windowOwner()
	slot := &androidDetachedWindow{shown: true, stream: s}
	owner.androidWindows = append(owner.androidWindows, slot)
	if s != nil {
		s.setDetachedWin(slot)
	}
	if owner.win != nil {
		stateKey := "android-mirror"
		title := appL().AndroidMirrorTitle()
		id := hintID
		if s != nil && s.deviceID != "" {
			id = s.deviceID
		}
		if id != "" {
			stateKey = "android-mirror-" + id
		}
		if s != nil {
			title = cmp.Or(s.deviceName, s.deviceID, hintTitle, title)
		} else {
			title = cmp.Or(hintTitle, hintID, title)
		}
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:                title,
			Width:                400,
			Height:               760,
			MinWidth:             300,
			MinHeight:            420,
			StateKey:             stateKey,
			TitleBarStyle:        mygo.TitleBarHidden,
			TrafficLightPosition: &mygo.Point{X: trafficLightX, Y: 13},
			Content:              ui.View(func(c *ui.Context) { owner.androidDetachedView(c, slot) }),
		})
		slot.win = win
		if s != nil {
			s.setInvalidate(win.Invalidate)
		}
		win.OnShow(func() {
			slot.shown = true
			win.Invalidate()
		})
		win.OnRestore(func() {
			slot.shown = true
			win.Invalidate()
		})
		win.OnFocus(func() {
			owner.refreshMenu()
		})
		win.OnBlur(func() {
			owner.cancelAndroidStreamPointer(slot.stream)
			owner.refreshMenu()
		})
		win.OnHide(func() { slot.shown = false })
		win.OnMinimize(func() { slot.shown = false })
		win.OnClosed(func() { owner.onDetachedAndroidClosed(slot) })
	}
	return slot
}

func (a *app) onDetachedAndroidClosed(slot *androidDetachedWindow) {
	owner := a.windowOwner()
	slot.closing = true
	slot.shown = false
	s := slot.stream
	slot.stream = nil
	owner.androidWindows = slices.DeleteFunc(owner.androidWindows, func(x *androidDetachedWindow) bool {
		return x == slot
	})
	if s != nil {
		// 窗口正在关闭，只清除置顶标志并先释放流，避免误改主窗置顶状态。
		s.toolbar.pinChanged = false
		owner.releaseAndroidStream(s)
		s.setDetachedWin(nil)
	}
	if owner.win != nil {
		owner.win.Invalidate()
	}
}

// detachAndroidStream 将停靠在主窗最右侧的设备流零断流迁出为独立原生窗口。
func (a *app) detachAndroidStream(s *androidMirrorStream) {
	owner := a.windowOwner()
	if s == nil || s.detached() || owner.androidMirror != s {
		return
	}
	// 主窗置顶只属于停靠态；迁出前恢复主窗原置顶状态，独立窗按自身状态管理置顶。
	s.toolbar.close(owner, s)
	if s.idle != nil {
		s.idle.Stop()
	}
	owner.androidMirror = nil
	slot := owner.openDetachedAndroidSlot(s, s.deviceID, s.deviceName)
	if slot.win != nil {
		slot.win.Show()
		slot.win.Focus()
	}
	if owner.win != nil {
		owner.win.Invalidate()
	}
}

// dockAndroidStream 将独立窗口里的设备流零断流吸回主窗最右侧停靠栏；
// 若最右侧已停靠另一台设备，两者互换槽位，不中断任何一路视频与录屏。
func (a *app) dockAndroidStream(s *androidMirrorStream) {
	owner := a.windowOwner()
	if s == nil || !s.detached() {
		return
	}
	slot := s.detachedWin
	prevDocked := owner.androidMirror
	if prevDocked != nil && prevDocked != s {
		prevDocked.toolbar.close(owner, prevDocked)
		s.toolbar.close(owner, s)
		if prevDocked.idle != nil {
			prevDocked.idle.Stop()
		}
		// 互换槽位：原停靠设备移入当前独立窗口，目标设备回到主窗最右侧。
		slot.stream = prevDocked
		prevDocked.setDetachedWin(slot)
		if slot.win != nil {
			prevDocked.setInvalidate(slot.win.Invalidate)
			slot.win.SetTitle(cmp.Or(prevDocked.deviceName, prevDocked.deviceID, appL().AndroidMirrorTitle()))
			slot.win.Invalidate()
		}
		s.setDetachedWin(nil)
		owner.androidMirror = s
		if s.idle != nil {
			s.seen = time.Now()
			s.idle.Reset(androidMirrorIdle)
		}
		if owner.win != nil {
			s.setInvalidate(owner.win.Invalidate)
			owner.win.Invalidate()
			owner.win.Show()
			owner.win.Focus()
		}
		return
	}
	s.toolbar.close(owner, s)
	slot.stream = nil
	s.setDetachedWin(nil)
	owner.androidMirror = s
	if s.idle != nil {
		s.seen = time.Now()
		s.idle.Reset(androidMirrorIdle)
	}
	if owner.win != nil {
		s.setInvalidate(owner.win.Invalidate)
	}
	owner.androidWindows = slices.DeleteFunc(owner.androidWindows, func(x *androidDetachedWindow) bool {
		return x == slot
	})
	if slot.win != nil && !slot.closing {
		slot.closing = true
		slot.win.Close()
	}
	if owner.win != nil {
		owner.win.Invalidate()
		owner.win.Show()
		owner.win.Focus()
	}
}

func (a *app) androidDetachedView(c *ui.Context, slot *androidDetachedWindow) {
	c.SetTheme(posseTheme(c.Theme().Dark))
	c.PresentMenus(a.presentMenu)
	if slot == nil || slot.stream == nil {
		return
	}
	a.androidStreamView(c, slot.stream)
	a.sysMenuView(c)
	a.androidWirelessDialogFor(c, slot.win)
}

// androidDockPanel 是贴在主窗口最右侧的全局停靠栏（通高吸顶到底），
// 切工作区、切终端或切到任务/历史/设置页时均不断流，可拖动左边缘调宽或一键弹出独立窗口。
func (a *app) androidDockPanel(c *ui.Context) {
	owner := a.windowOwner()
	s := owner.androidMirror
	if s == nil || a.remoteHost() {
		return
	}
	width := a.androidDockWidth()
	ui.Row(c.Key("android-dock")).Width(width).Shrink(0).FillHeight().AlignItems(ui.Stretch).Children(func() {
		vline(c)
		ui.Column(c).Grow(1).MinWidth(0).FillHeight().Background(colors(c.Theme()).canvas).Children(func() {
			a.androidStreamView(c, s)
		})
	})
}

func (a *app) androidDockGrip(c *ui.Context) {
	owner := a.windowOwner()
	if owner.androidMirror == nil || a.remoteHost() {
		owner.androidDockDrag = rightPanelDrag{}
		return
	}
	width := a.androidDockWidth()
	drag := &owner.androidDockDrag
	grip := ui.Box(c.Key("android-dock-grip")).Absolute().Top(0).Bottom(0).Right(width - splitGripWidth/2).
		Width(splitGripWidth).Cursor(ui.CursorResizeEW).KeepFocus()
	grip.HandleInput(func(ev ui.InputEvent) bool {
		if ev.Button != 0 {
			return false
		}
		switch ev.Kind {
		case ui.InputPointerDown:
			*drag = rightPanelDrag{start: width, width: width, grabX: ev.X}
		case ui.InputPointerMove, ui.InputPointerUp:
			if drag.start == 0 {
				return false
			}
			drag.width = min(max(width+drag.grabX-ev.X, androidDockMin()), androidDockMax())
			if ev.Kind == ui.InputPointerUp {
				if drag.width != drag.start {
					owner.state.AndroidDockWidth = drag.width
					owner.saveState()
				}
				*drag = rightPanelDrag{}
			}
		default:
			return false
		}
		return true
	})
	if grip.Hovered() || drag.start != 0 {
		accent := c.Theme().Accent
		grip.Draw(func(pt *ui.Painter, r ui.Rect) {
			pt.Fill(ui.Rect{X: r.X + r.W/2 - focusRing, Y: r.Y, W: 2 * focusRing, H: r.H}, accent, 0)
		})
	}
}
