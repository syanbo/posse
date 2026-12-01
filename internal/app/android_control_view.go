package app

import (
	"cmp"
	"context"
	"fmt"
	"image"
	"math"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"posse/internal/androiddevice"
	"posse/internal/androidmirror"
	"posse/internal/errtext"
	"posse/locales"
)

var androidClipboardText = mygo.Clipboard.ReadText

type androidControlView struct {
	screen     ui.Ref
	draft      string
	composing  bool
	focusDraft bool
	dropHot    bool
	gesture    androidGesture
}

type androidScreen struct {
	box        ui.Rect
	size       image.Point
	generation uint64
}

func (p androidScreen) pixel(x, y float32) (image.Point, bool) {
	if p.size.X <= 0 || p.size.Y <= 0 || p.box.W <= 0 || p.box.H <= 0 {
		return image.Point{}, false
	}
	w, h := float32(p.size.X), float32(p.size.Y)
	scale := min(p.box.W/w, p.box.H/h)
	dx, dy := (x-(p.box.W-w*scale)/2)/scale, (y-(p.box.H-h*scale)/2)/scale
	inside := dx >= 0 && dy >= 0 && dx < w && dy < h
	return image.Pt(max(0, min(int(dx), p.size.X-1)), max(0, min(int(dy), p.size.Y-1))), inside
}

type androidMirrorGestureMode uint8

const (
	gestureSingle      androidMirrorGestureMode = iota
	gesturePinchRotate                          // Ctrl+左键：绕中心对称双指捏合与旋转
	gestureTilt                                 // Shift+左键：纵向对称倾斜双指
)

type androidGesture struct {
	screen        androidScreen
	last          image.Point
	mode          androidMirrorGestureMode
	down, focused bool
}

func mirrorPoint(pt, size image.Point, mode androidMirrorGestureMode) image.Point {
	switch mode {
	case gesturePinchRotate:
		return image.Pt(max(0, min(size.X-1, size.X-1-pt.X)), max(0, min(size.Y-1, size.Y-1-pt.Y)))
	case gestureTilt:
		return image.Pt(pt.X, max(0, min(size.Y-1, size.Y-1-pt.Y)))
	default:
		return pt
	}
}

func (g *androidGesture) buildEvents(action androidmirror.TouchAction, pt image.Point, p androidScreen, mode androidMirrorGestureMode) []androidInput {
	if mode == gestureSingle {
		return []androidInput{{kind: androidTouch, touch: action, point: pt, size: p.size, generation: p.generation}}
	}
	second := mirrorPoint(pt, p.size, mode)
	return []androidInput{
		{kind: androidTouch, pointerID: 1, touch: action, point: pt, size: p.size, generation: p.generation},
		{kind: androidTouch, pointerID: 2, touch: action, point: second, size: p.size, generation: p.generation},
	}
}

func (g *androidGesture) cancelAll() []androidInput {
	if !g.down {
		return nil
	}
	events := g.buildEvents(androidmirror.Cancel, g.last, g.screen, g.mode)
	*g = androidGesture{}
	return events
}

func (g *androidGesture) cancel() (androidInput, bool) {
	events := g.cancelAll()
	if len(events) == 0 {
		return androidInput{}, false
	}
	return events[0], true
}

func (g *androidGesture) pointerEvents(p androidScreen, ev ui.InputEvent, focused bool) []androidInput {
	// macOS 上 Ctrl+左键可能上报为右键（Button==1 且带 Ctrl）；普通右键忽略。
	if ev.Button != 0 && !(ev.Button == 1 && ev.Mods&ui.Ctrl != 0) {
		return nil
	}
	point, inside := p.pixel(ev.X, ev.Y)
	var action androidmirror.TouchAction
	mode := g.mode
	switch ev.Kind {
	case ui.InputPointerDown:
		if !inside {
			return nil
		}
		// 按下瞬间锁定手势模式，拖动中松开或切换修饰键不会导致触点跳变。
		mode = gestureSingle
		if ev.Mods&ui.Ctrl != 0 {
			mode = gesturePinchRotate
		} else if ev.Mods&ui.Shift != 0 {
			mode = gestureTilt
		}
		*g = androidGesture{screen: p, last: point, mode: mode, down: true, focused: focused}
		action = androidmirror.Down
	case ui.InputPointerMove, ui.InputPointerUp:
		if !g.down {
			return nil
		}
		if g.screen != p || g.focused && !focused {
			return g.cancelAll()
		}
		action = androidmirror.Move
		g.last = point
		g.focused = g.focused || focused
		if ev.Kind == ui.InputPointerUp {
			action = androidmirror.Up
			*g = androidGesture{}
		}
	default:
		return nil
	}
	return g.buildEvents(action, point, p, mode)
}

func (g *androidGesture) pointer(p androidScreen, ev ui.InputEvent, focused bool) (androidInput, bool) {
	events := g.pointerEvents(p, ev, focused)
	if len(events) == 0 {
		return androidInput{}, false
	}
	return events[0], true
}

func isPrintableASCII(s string) bool {
	if len(s) == 0 || len(s) > 300 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

var androidKeyMap = map[ui.Key]int{
	ui.KeyEnter:     66,
	ui.KeyEscape:    4,
	ui.KeyBackspace: 67,
	ui.KeyDelete:    112,
	ui.KeyTab:       61,
	ui.KeyUp:        19,
	ui.KeyDown:      20,
	ui.KeyLeft:      21,
	ui.KeyRight:     22,
	ui.KeyHome:      122,
	ui.KeyEnd:       123,
	ui.KeyPageUp:    92,
	ui.KeyPageDown:  93,
}

func (a *app) androidRunningTerminals(workspaceID string) []terminalInfo {
	w := a.workspace(workspaceID)
	if w == nil {
		return nil
	}
	var out []terminalInfo
	for _, t := range w.Terminals {
		if t.Running && a.isOpenTab(t) {
			out = append(out, t)
		}
	}
	return out
}

func androidTerminalName(m locales.Messages, t terminalInfo) string {
	name, detail := tabLabel(m, t)
	if detail != "" {
		return detail
	}
	return name
}

func (a *app) androidBoundTerminal(m locales.Messages, s *androidMirrorStream) (*terminalInfo, string) {
	if s.doc == nil || s.doc.androidTerminal == "" {
		return nil, ""
	}
	if _, t := a.findTerminal(s.doc.androidTerminal); t != nil {
		return t, androidTerminalName(m, *t)
	}
	return nil, ""
}

func (a *app) copyAndroidClipboardToMac(s *androidMirrorStream, m locales.Messages) {
	if !a.canUseDeviceTools(s) {
		return
	}
	dev := s.deviceSession.Load()
	if dev == nil {
		return
	}
	a.deviceJob(s, func(ctx context.Context, _ androiddevice.Device) (func(), error) {
		text, err := dev.ReadClipboard(ctx)
		return func() {
			if e := mygo.Clipboard.Write(transfer.TextData(text)); e != nil {
				a.err = errtext.Text(e)
				return
			}
			s.clipSync.noteLocalWrite()
			s.setStatus(m.AndroidStatusCopiedFromPhone())
		}, err
	})
}

func (a *app) androidControlView(c *ui.Context, s *androidMirrorStream) {
	m := L(c)
	t := c.Theme()
	pal := colors(t)
	if s.err != nil || !s.ready {
		// 重连同一设备且已有上一帧垫底时，保留画面减少黑屏闪烁，仅覆盖轻提示。
		if s.err == nil && s.bitmap != nil {
			ui.Box(c).Grow(1).MinHeight(0).Background(pal.canvas).Children(func() {
				ui.Image(c, s.bitmap).Fill().Fit(ui.Contain)
				ui.Column(c).Absolute().Fill().Center().Background(pal.scrim).Gap(8).Children(func() {
					ui.Text(c, m.AndroidControlConnecting()).FontSize(fsBody).TextColor(white)
				})
			})
			return
		}
		ui.Column(c).Grow(1).MinHeight(0).Center().Background(pal.canvas).Padding(cardPad).Gap(pageGap).Children(func() {
			switch {
			case s.err != nil:
				ui.Text(c, errtext.Text(s.err)).FontSize(fsBody)
				ui.Text(c, m.AndroidMirrorHint()).FontSize(fsSmall).TextColor(t.TextMuted)
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					if s.doc.androidDevice != "" && textButton(c, m.AndroidChooseAgain()).Clicked() {
						s.doc.androidDevice = ""
						s.doc.androidDeviceName = ""
						a.stopAndroidMirror()
						c.Invalidate()
					}
					if textButton(c, m.CommonRetry()).Clicked() {
						a.stopAndroidMirror()
						c.Invalidate()
					}
				})
			case len(s.devices) > 1:
				ui.Text(c, m.AndroidControlChoose()).FontSize(fsBody)
				for _, d := range s.devices {
					if textButton(c.Key(d.ID), cmp.Or(d.Name, d.ID)).Tooltip(d.ID).Clicked() {
						select {
						case s.choices <- d.ID:
							s.devices = nil
						default:
						}
					}
				}
			default:
				ui.Text(c, m.AndroidControlConnecting()).FontSize(fsBody)
			}
		})
		return
	}
	canWrite := s.request.canWrite() && !a.remoteHost()
	if a.androidMirror != s {
		return
	}
	send := func(e androidInput) bool {
		return a.enqueueAndroidInput(s, e)
	}
	sendAll := func(events []androidInput) bool {
		sent := false
		for _, e := range events {
			if send(e) {
				sent = true
			}
		}
		return sent
	}
	p := &s.phone
	if !canWrite || !s.control || s.agent {
		p.composing = false
	}
	bound, boundName := a.androidBoundTerminal(m, s)
	runningTerms := a.androidRunningTerminals(s.doc.androidWorkspace)

	a.androidToolbar(c, s, func() {
		// 顶栏左侧：设备名按钮，点击可切换设备或重连。
		devBtn := ui.Row(c.Key("android-device-btn")).Shrink(1).MinWidth(0).Padding(4, 6).Gap(4).Radius(rRow).
			AlignItems(ui.Center).Role(ui.RoleButton).Label(s.deviceName).Tooltip(m.AndroidMirrorFPS(s.decodedFPS, s.presentedFPS))
		if devBtn.Hovered() {
			devBtn.Background(t.SurfaceHover)
		}
		devBtn.Children(func() {
			ui.Text(c, s.deviceName).FontSize(fsBody).FontWeight(fwMedium).MaxLines(1).MinWidth(0)
			if a.win != nil {
				ui.Icon(c, iconDown).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
			}
		})
		if a.win != nil {
			menuButton(c, devBtn, func(pm *popMenu) {
				if pm.Item(m.AndroidChooseAgain()).Chosen() {
					s.doc.androidDevice = ""
					s.doc.androidDeviceName = ""
					a.startAndroidMirror(s.doc, "", s.control && canWrite)
				}
				if pm.Item(m.AndroidToolbarReconnect()).Chosen() {
					a.reconnectAndroid(s)
				}
				if canWrite && !s.agent {
					pm.Separator()
					modeLabel := m.AndroidViewOnly()
					if !s.control {
						modeLabel = m.AndroidControlStart()
					}
					if pm.Item(modeLabel).Chosen() {
						a.startAndroidMirror(s.doc, s.deviceID, !s.control)
					}
				}
			})
		}
		ui.Box(c).Grow(1).MinWidth(0)
		// 顶栏右侧：单一控制权区（交给会话 / 操作中+我来操作 / 从仅观看恢复操作）。
		if canWrite && s.control && (s.doc.androidTerminal != "" || len(runningTerms) > 0) {
			if s.agent {
				activeLabel := boundName
				if activeLabel == "" {
					activeLabel = m.AndroidAgentGrant()
				}
				ui.Row(c).Shrink(1).MinWidth(0).Padding(4, 8).Gap(6).Radius(full(sz(24))).Background(soft(t, pal.honey)).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(6, 6).Radius(full(6)).Background(pal.honey).Shrink(0)
					ui.Text(c, m.AndroidAgentActive(activeLabel)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Text).MaxLines(1).MinWidth(0)
				})
				if textButton(c.Key("agent-control"), m.AndroidAgentReclaim()).Clicked() {
					s.setAgent(false)
				}
			} else {
				// 已绑定且运行中时直接显示目标会话名；绑定终端已删除时保持禁用，避免误锁死。
				label := m.AndroidAgentGrant()
				enabled := false
				tip := ""
				if bound != nil {
					tip = m.AndroidAgentTerminal(boundName)
					if bound.Running {
						label = m.AndroidAgentGrantTo(boundName)
						enabled = true
					}
				} else if s.doc.androidTerminal == "" && len(runningTerms) > 0 {
					first := runningTerms[0]
					firstName := androidTerminalName(m, first)
					label = m.AndroidAgentGrantTo(firstName)
					tip = m.AndroidAgentTerminal(firstName)
					enabled = true
				}
				ui.Row(c).Shrink(1).MinWidth(0).Gap(2).AlignItems(ui.Center).Children(func() {
					grant := textButton(c.Key("agent-control"), label).Disabled(!enabled)
					if tip != "" {
						grant.Tooltip(tip)
					}
					if grant.Clicked() && enabled {
						if s.doc.androidTerminal == "" && len(runningTerms) > 0 {
							s.doc.androidTerminal = runningTerms[0].ID
						}
						s.setAgent(true)
					}
					if len(runningTerms) > 1 {
						pick := iconButtonSized(c.Key("agent-switch"), iconDown, m.AndroidAgentSwitch(), compactBox(), smallIcon())
						menuButton(c, pick, func(pm *popMenu) {
							for _, term := range runningTerms {
								it := pm.Item(androidTerminalName(m, term))
								if term.ID == s.doc.androidTerminal {
									it.Checked(true)
								}
								if it.Chosen() {
									s.doc.androidTerminal = term.ID
								}
							}
						})
					}
				})
			}
		} else if canWrite && !s.control && a.win != nil {
			if textButton(c.Key("control"), m.AndroidControlStart()).Clicked() {
				a.startAndroidMirror(s.doc, s.deviceID, true)
			}
		}
	}, func() {
		stage := ui.Box(c.Key("android-stage")).Grow(1).FillWidth().MinHeight(0)
		dropReady := a.canUseDeviceTools(s) && s.tools.busy == nil && !s.previewDragging
		dragOverStage := false
		if dropReady {
			dragOverStage = stage.FileDragOver()
			if dropped := stage.DroppedFiles(); len(dropped) > 0 {
				a.handleAndroidFileDrop(s, dropped, false)
			}
		}
		stage.Children(func() {
			if s.bitmap == nil {
				waitArea := ui.Column(c.Key("android-waiting")).Fill().Center().Padding(cardPad).Gap(8)
				if canWrite && s.control && !s.agent {
					waitArea.Focusable().HandleInput(func(ev ui.InputEvent) bool {
						if ev.Kind == ui.InputPointerDown && ev.Button == 0 {
							a.wakeAndroidScreen(s)
							return true
						}
						return false
					})
				}
				waitArea.Children(func() {
					ui.Text(c, m.AndroidMirrorWaiting()).FontSize(fsBody).TextColor(t.TextMuted)
					if canWrite && s.control && !s.agent {
						ui.Text(c, m.AndroidMirrorWakeHint()).FontSize(fsSmall).TextColor(t.TextMuted)
						if textButton(c.Key("android-wake"), m.AndroidMirrorWakeButton()).Clicked() {
							a.wakeAndroidScreen(s)
						}
					}
				})
			} else {
				w, h := s.bitmap.Size()
				screen := func() androidScreen {
					return androidScreen{box: p.screen.Bounds(c), size: image.Pt(w, h), generation: s.shown}
				}
				if p.gesture.down && p.gesture.screen != screen() {
					sendAll(p.gesture.cancelAll())
				}
				a.androidCanvas(c, s, func(display func(ui.Element) ui.Element) {
					img := display(ui.Image(c.Key("phone-screen"), s.bitmap).Focusable().Label(m.AndroidMirrorTitle()).Ref(&p.screen))
					if canWrite && s.control && !s.agent {
						box := p.screen.Bounds(c)
						img.TextCaret(ui.Rect{X: box.W / 2, Y: max(0, box.H-24), W: 1, H: 18})
					}
					s.drawTouchFeedback(c, img, s.shown, w, h)
					if canWrite && s.control {
						img.HandleInput(func(ev ui.InputEvent) bool {
							pos := screen()
							// Agent 控制中用户直接点击画布即无缝收回控制权，并立即派发当前按下手势。
							if s.agent {
								if ev.Kind == ui.InputPointerDown && ev.Button == 0 {
									if _, inside := pos.pixel(ev.X, ev.Y); inside {
										s.setAgent(false)
										s.setStatus(m.AndroidStatusReclaimed())
										events := p.gesture.pointerEvents(pos, ev, a.win == nil || a.win.IsFocused())
										return sendAll(events)
									}
								}
								return false
							}
							pasteClipboard := func() bool {
								text := androidClipboardText()
								if text == "" {
									s.setStatus(m.AndroidToolsEmptyClipboard())
									return true
								}
								if send(androidInput{kind: androidPaste, text: text}) {
									s.setStatus(m.AndroidStatusText())
								}
								return true
							}
							switch ev.Kind {
							case ui.InputPointerDown, ui.InputPointerMove, ui.InputPointerUp:
								events := p.gesture.pointerEvents(pos, ev, a.win == nil || a.win.IsFocused())
								return sendAll(events)
							case ui.InputScroll:
								// 忽略 macOS 触控板离手后的惯性滚轮，避免误滚和漂移。
								if ev.Momentum || ev.Mods != 0 {
									return false
								}
								point, inside := pos.pixel(ev.X, ev.Y)
								if !inside {
									return false
								}
								scale, limit := float64(40), float64(1)
								if ev.Precise {
									scale, limit = 24, 2
								} else {
									scale, limit = 8, 8
								}
								axis := func(delta float32) float64 {
									return math.Max(-limit, math.Min(limit, -float64(delta)/scale))
								}
								return send(androidInput{kind: androidScroll, point: point, size: pos.size, generation: pos.generation, dx: axis(ev.DX), dy: axis(ev.DY)})
							case ui.InputCommand:
								switch ev.Text {
								case "paste", "pasteAndMatchStyle":
									return pasteClipboard()
								case "copy":
									a.copyAndroidClipboardToMac(s, m)
									return true
								}
							case ui.InputText:
								if ev.Text == "" {
									return false
								}
								if isPrintableASCII(ev.Text) {
									if send(androidInput{kind: androidText, text: ev.Text}) {
										s.setStatusThrottled(m.AndroidStatusText())
										return true
									}
								} else if send(androidInput{kind: androidPaste, text: ev.Text}) {
									s.setStatus(m.AndroidStatusText())
									return true
								}
							case ui.InputKeyDown:
								if ev.Mods == ui.Cmd {
									switch ev.Key {
									case ui.KeyV:
										return pasteClipboard()
									case ui.KeyC:
										a.copyAndroidClipboardToMac(s, m)
										return true
									}
									return false
								}
								if ev.Mods != 0 {
									return false
								}
								if key := androidKeyMap[ev.Key]; key != 0 && send(androidInput{kind: androidKey, key: key}) {
									s.setStatusThrottled(m.AndroidStatusKey())
									return true
								}
							}
							return false
						})
					}
				})
				// 息屏/防截屏浮层提示
				switch s.screenMon.current() {
				case screenOff, screenWaking:
					waking := s.screenMon.current() == screenWaking
					overlay := ui.Column(c.Key("android-screen-off")).Absolute().Fill().Center().Background(pal.scrim).Padding(cardPad).Gap(8)
					if canWrite && s.control && !s.agent && !waking {
						overlay.Focusable().HandleInput(func(ev ui.InputEvent) bool {
							if ev.Kind == ui.InputPointerDown && ev.Button == 0 {
								a.wakeAndroidScreen(s)
								return true
							}
							return false
						})
					}
					overlay.Children(func() {
						title := m.AndroidScreenOff()
						if waking {
							title = m.AndroidScreenWaking()
						}
						ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium).TextColor(white)
						if canWrite && s.control && !s.agent && !waking {
							if textButton(c.Key("android-wake-overlay"), m.AndroidMirrorWakeButton()).Clicked() {
								a.wakeAndroidScreen(s)
							}
						}
					})
				case screenProtected:
					ui.Box(c.Key("android-protected")).Absolute().Top(pageGap).Left(pageGap).Right(pageGap).Center().Children(func() {
						ui.Row(c).Padding(6, pageGap).Gap(6).Radius(rRow).Background(pal.scrim).AlignItems(ui.Center).Children(func() {
							ui.Text(c, m.AndroidScreenProtected()).FontSize(fsSmall).TextColor(white).MaxLines(1)
						})
					})
				}
			}

			// 画布拖放：平时不放遮挡层；文件拖入时上下平分为相册与下载双热区（APK 不分热区直接安装）。
			if dropReady && (dragOverStage || p.dropHot) {
				upper := ui.Box(c.Key("android-drop-upper")).Absolute().Top(0).Left(0).Right(0).HeightPercent(50)
				lower := ui.Box(c.Key("android-drop-lower")).Absolute().Bottom(0).Left(0).Right(0).HeightPercent(50)
				overUpper, overLower := upper.FileDragOver(), lower.FileDragOver()
				if dropped := upper.DroppedFiles(); len(dropped) > 0 {
					p.dropHot = false
					a.handleAndroidFileDrop(s, dropped, true)
				} else if dropped := lower.DroppedFiles(); len(dropped) > 0 {
					p.dropHot = false
					a.handleAndroidFileDrop(s, dropped, false)
				} else {
					p.dropHot = dragOverStage || overUpper || overLower
				}
				if p.dropHot {
					// 卡片宽度贴齐手机画面实际显示宽度（留出内边距），不溢出到两侧黑边。
					var cardW float32
					if s.bitmap != nil && !s.toolbar.originalSize {
						bw, bh := s.bitmap.Size()
						box := p.screen.Bounds(c)
						if bw > 0 && bh > 0 && box.W > 0 && box.H > 0 {
							scale := min(box.W/float32(bw), box.H/float32(bh))
							if pw := float32(bw)*scale - 2*pageGap; pw > sz(120) {
								cardW = pw
							}
						}
					}
					drawZone := func(zone ui.Element, key string, svg *ui.SVG, title string, active bool) {
						zone.Padding(pageGap).Center().Children(func() {
							card := ui.Column(c.Key(key)).FillHeight().Padding(cardPad).Gap(6).Radius(rCard).Center()
							if cardW > 0 {
								card.Width(cardW)
							} else {
								card.FillWidth()
							}
							enter := card.Keyframes("drop-in", popInFrames)
							targetAct := float32(0)
							targetTint, targetFG := ui.Transparent, t.TextMuted
							if active {
								targetAct = 1
								targetTint, targetFG = pal.tint, t.Accent
							}
							act := card.Animate("drop-act", targetAct, 140*time.Millisecond)
							tint := card.AnimateColor("drop-tint", targetTint, hover)
							fg := card.AnimateColor("drop-fg", targetFG, hover)
							scale := (0.96 + 0.04*enter) * (1 + 0.015*act)
							card.Material(glass.Glass{Style: glass.Regular, Clarity: 0.56 - 0.24*act, Tint: tint}).
								Opacity(enter).Scale(scale, scale)
							card.Children(func() {
								ui.Icon(c, svg).FontSize(tileMedium()).TextColor(fg)
								ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium).TextColor(fg)
							})
						})
					}
					drawZone(upper, "drop-card-upper", iconImage, m.AndroidDropAlbum(), overUpper)
					drawZone(lower, "drop-card-lower", iconFolder, m.AndroidDropDownload(), overLower)
				}
			} else {
				p.dropHot = false
			}

			// 左下角 6 秒可悬停暂停缩略图预览卡
			a.drawAndroidSavedPreview(c, s)
		})

		if p.composing && canWrite && s.control && !s.agent {
			hline(c)
			ui.Row(c).Shrink(0).FillWidth().Padding(6, pageGap).Gap(8).AlignItems(ui.Center).Background(pal.band).Children(func() {
				in := fieldInput(c.Key("phone-text"), &p.draft, m.AndroidControlText()).Tooltip(m.AndroidControlPasteHint())
				if p.focusDraft {
					in.Focus()
					p.focusDraft = false
				}
				submit := in.Submitted()
				if in.Shortcut(0, ui.KeyEscape) {
					p.composing = false
					return
				}
				button := textButton(c.Key("send"), m.AndroidControlSend()).Disabled(p.draft == "")
				if (submit || button.Clicked()) && p.draft != "" && send(androidInput{kind: androidPaste, text: p.draft}) {
					p.draft = ""
					s.setStatus(m.AndroidStatusText())
				}
				if iconButtonSized(c.Key("close-phone-text"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
					p.composing = false
				}
			})
		}
	}, func() {
		// 底栏左侧：传输中 > 录屏计时 > 会话控制态 > 3 秒瞬时操作回执 > 剪贴板同步态。
		_, recording := a.androidMediaStatus(s)
		switch {
		case s.dropBusy && s.tools.busy != nil:
			ui.Text(c, m.AndroidDropSending()).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1)
			if iconButtonSized(c.Key("cancel-drop"), iconClose, m.CommonCancel(), miniBox(), fsSmall).Clicked() {
				s.tools.busy()
			}
		case recording:
			c.After(time.Second)
			elapsed := time.Duration(0)
			if !s.recordStart.IsZero() {
				elapsed = max(0, time.Since(s.recordStart))
			}
			mins, secs := int(elapsed.Minutes()), int(elapsed.Seconds())%60
			ui.Box(c).Size(6, 6).Radius(full(6)).Background(t.Danger).Shrink(0)
			ui.Text(c, m.AndroidStatusRecording(fmt.Sprintf("%02d:%02d", mins, secs))).FontSize(fsSmall).TextColor(t.Danger).FontFeatures("tnum").MaxLines(1)
		case s.agent:
			name := boundName
			if name == "" {
				name = m.AndroidAgentGrant()
			}
			ui.Box(c).Size(6, 6).Radius(full(6)).Background(pal.honey).Shrink(0)
			ui.Text(c, m.AndroidAgentActive(name)).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1)
		case s.status != "" && c.Now().Before(s.statusUntil):
			c.After(s.statusUntil.Sub(c.Now()))
			ui.Text(c, s.status).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1)
		case s.clipSync.mode != clipOff:
			ui.Text(c, m.AndroidStatusClipboard()).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1)
		}
	}, func() {
		if canWrite && s.control && !s.agent {
			btn := toggleIconBox(c, "toggle-phone-text", iconKeyboard, m.AndroidToolbarText(), p.composing, compactBox(), smallIcon(), rSmall)
			btn.Tooltip(m.AndroidToolbarTextTip())
			if btn.Clicked() {
				p.composing = !p.composing
				p.focusDraft = p.composing
			}
		}
	})
}
