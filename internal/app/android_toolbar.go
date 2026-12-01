package app

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/locales"
)

type androidToolbarState struct {
	originalSize, displayOff, displayPending bool
	pinChanged, previousPin                  bool
	menuFocus                                bool
	pixelScale                               float32
}

func androidRailWidth() float32    { return max(buttonBox()+pageGap, sz(50)) }
func androidStatusHeight() float32 { return footHeight }

func (t *androidToolbarState) setMenuFocus(a *app, focused bool) {
	if t.menuFocus == focused {
		return
	}
	t.menuFocus = focused
	a.windowOwner().refreshMenu()
}

// macOS 的网页菜单会先于镜像收到按键。只有焦点在镜像中且绑定相同时才把键交还镜像。
func (a *app) androidAwareWebAccel(id string) string {
	acc := a.accel(id)
	if acc == "" {
		return acc
	}
	focused := false
	for _, s := range a.allAndroidStreams() {
		if s.toolbar.menuFocus && s.focused(a) {
			focused = true
			break
		}
	}
	if view := a.displayed(); focused && view != nil {
		for _, action := range posseKeys {
			if action.scope != scopeAndroid {
				continue
			}
			for _, kc := range view.keysFor(action.id) {
				if kc.accelerator() == acc {
					return ""
				}
			}
		}
	}
	return acc
}

func (t *androidToolbarState) close(a *app, s *androidMirrorStream) {
	t.setMenuFocus(a, false)
	if t.pinChanged {
		if w := s.hostWindow(a); w != nil {
			w.SetAlwaysOnTop(t.previousPin)
		}
		t.pinChanged = false
	}
}

func (a *app) androidManualInput(s *androidMirrorStream) bool {
	return a.isAndroidStreamActive(s) && s.ready && s.err == nil && s.control && !s.agent && s.streamCanWrite() && (s.detached() || !a.remoteHost())
}

func (a *app) enqueueAndroidInput(s *androidMirrorStream, e androidInput) bool {
	if !a.androidManualInput(s) {
		return false
	}
	e.agentEpoch = s.writerEpoch.Load()
	s.inputs.add(e)
	return true
}

func (a *app) reconnectAndroid(s *androidMirrorStream) {
	if !a.isAndroidStreamActive(s) || !s.streamCurrent(a) || (!s.detached() && a.remoteHost()) || a.windowOwner().win == nil {
		return
	}
	a.restartAndroidStream(s, s.deviceID, s.control && s.streamCanWrite())
}

func (a *app) writeAndroidScreenshot(s *androidMirrorStream, f *androidPicture, target string) {
	go func() {
		raw, err := encodePNGBytes(f.image)
		if err == nil {
			_, err = files.WriteFile(target, func(w io.Writer) error {
				_, e := w.Write(raw)
				return e
			})
		}
		a.updateAndroid(s, func() {
			if err != nil {
				a.err = errtext.Text(err)
			} else if a.isAndroidStreamActive(s) {
				s.setStatus(appL().AndroidStatusScreenshot())
				a.showAndroidSavedPreview(s, target, f.image, raw, false)
			}
		})
	}()
}

// saveAndroidScreenshot 直接将当前帧保存为 PNG 并弹出左下角缩略图浮卡，不弹保存框打断操作流。
func (a *app) saveAndroidScreenshot(s *androidMirrorStream, _ locales.Messages) {
	f := s.displayedFrame
	if !a.isAndroidStreamActive(s) || !s.request.current() || !s.ready || f == nil || f.image == nil || f.generation != s.generation.Load() {
		return
	}
	target := filepath.Join(androidScreenshotDir(), "Android-"+time.Now().Format("20060102-150405")+".png")
	a.writeAndroidScreenshot(s, f, target)
}

// saveAndroidScreenshotAs 通过系统保存对话框手动选择截图保存路径。
func (a *app) saveAndroidScreenshotAs(s *androidMirrorStream, m locales.Messages) {
	f := s.displayedFrame
	if !a.isAndroidStreamActive(s) || !s.request.current() || !s.ready || f == nil || f.image == nil || f.generation != s.generation.Load() {
		return
	}
	defaultPath := filepath.Join(androidScreenshotDir(), "Android-"+time.Now().Format("20060102-150405")+".png")
	parent := s.hostWindow(a)
	var dialogErr error
	a.inDialog(func() []string {
		path, err := saveDialog(mygo.SaveDialogOptions{
			Parent: parent, Title: m.AndroidToolbarScreenshot(), DefaultPath: defaultPath,
			Filters: []mygo.FileFilter{{Name: "PNG", Extensions: []string{"png"}}}, CreateDirectories: true,
		})
		dialogErr = err
		if path == "" || err != nil {
			return nil
		}
		return []string{path}
	}, func(paths []string) {
		if dialogErr != nil {
			a.err = errtext.Text(dialogErr)
			return
		}
		if len(paths) == 0 {
			return
		}
		// 保存点按钮时已呈现的帧。选路径期间视频可以继续播放或断开。
		a.writeAndroidScreenshot(s, f, paths[0])
	})
}

func (a *app) toggleAndroidDisplay(s *androidMirrorStream) {
	on := s.toolbar.displayOff
	sent := make(chan error, 1)
	if s.toolbar.displayPending || !a.enqueueAndroidInput(s, androidInput{kind: androidDisplay, displayOn: on, receipt: sent}) {
		return
	}
	s.toolbar.displayPending = true
	go func() {
		select {
		case <-s.done:
			return
		case err := <-sent:
			a.updateAndroid(s, func() {
				if !a.isAndroidStreamActive(s) {
					return
				}
				s.toolbar.displayPending = false
				if err == nil {
					s.toolbar.displayOff = !on
					if on {
						s.setStatus(appL().AndroidStatusDisplayOn())
					} else {
						s.setStatus(appL().AndroidStatusDisplayOff())
					}
				} else if !errors.Is(err, context.Canceled) {
					a.err = errtext.Text(err)
				}
			})
		}
	}()
}

var (
	androidRecentsIcon = icon(`<rect x="8" y="7" width="11" height="13" rx="2"/><path d="M15 4H7a2 2 0 0 0-2 2v10"/>`)
	androidRotateIcon  = icon(`<path d="M7 6a8 8 0 0 1 13 5m-1-6 1 6-6-1M17 18a8 8 0 0 1-13-5m1 6-1-6 6 1"/>`)
	androidCameraIcon  = icon(`<path d="M4 7.5h3l1.5-2h7l1.5 2h3v11H4z"/><circle cx="12" cy="13" r="3"/>`)
	androidRecordIcon  = icon(`<circle cx="12" cy="12" r="7"/><circle cx="12" cy="12" r="3" fill="currentColor"/>`)
	androidStopIcon    = icon(`<rect x="6" y="6" width="12" height="12" rx="2" fill="currentColor"/>`)
	androidAudioIcon   = icon(`<path d="M4 10h3l4-4v12l-4-4H4zM14 9a4 4 0 0 1 0 6m2-9a8 8 0 0 1 0 12"/>`)
	androidMuteIcon    = icon(`<path d="M4 10h3l4-4v12l-4-4H4zM15 10l4 4m0-4-4 4"/>`)
	androidPowerIcon   = icon(`<path d="M12 3v8M7.7 5.8a7.5 7.5 0 1 0 8.6 0"/>`)
	androidFitIcon     = icon(`<path d="M4 9V4h5m6 0h5v5m0 6v5h-5M9 20H4v-5"/>`)
)

// androidRailIconButton 画右侧工具栏的单个图标按钮，支持普通/选中/警示三种视觉态与快捷键触发。
func (a *app) androidRailIconButton(c *ui.Context, region ui.Element, id, label, tip string, svg *ui.SVG, enabled, active, danger bool) bool {
	if tip == "" {
		tip = label
	}
	if keyActionByID(id) != nil {
		tip = a.withKey(tip, id)
	}
	t := c.Theme()
	b := ui.Box(c.Key(id)).Size(buttonBox(), buttonBox()).Radius(rRow).Center().Shrink(0).
		Role(ui.RoleButton).Label(label).Tooltip(tip).Checked(active).Disabled(!enabled)
	bg, fg := ui.Transparent, t.TextMuted
	switch {
	case !enabled:
		fg = colors(t).faint
	case danger:
		bg, fg = soft(t, t.Danger), t.Danger
	case active:
		bg, fg = colors(t).tint, t.Accent
	case b.Hovered():
		bg, fg = t.SurfaceHover, t.Text
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	if enabled {
		pressable(b)
	}
	b.Children(func() { ui.Icon(c, svg).FontSize(iconSize).TextColor(fg) })
	if keyActionByID(id) != nil {
		return enabled && (b.Clicked() || a.pressedIn(region, id))
	}
	return enabled && b.Clicked()
}

func (a *app) androidToolbar(c *ui.Context, s *androidMirrorStream, header, screen, statusLeading, statusTrailing func()) {
	m := L(c)
	t := c.Theme()
	p := colors(t)
	railW := androidRailWidth()
	region := ui.Column(c.Key("android-toolbar-region")).FillWidth().Grow(1).Basis(0).MinHeight(0).MinWidth(0)
	s.toolbar.setMenuFocus(a, region.FocusWithin())
	railBtn := func(id, label, tip string, svg *ui.SVG, enabled, active, danger bool) bool {
		return a.androidRailIconButton(c, region, id, label, tip, svg, enabled, active, danger)
	}
	region.Children(func() {
		leftPad := float32(pageGap)
		if s.detached() && c.TitleBar().Left > 0 {
			leftPad = c.TitleBar().Left + titleGap
		}
		ui.Row(c).Shrink(0).FillWidth().Height(titleHeight(c)).Padding(0, iconBarPad(), 0, leftPad).Gap(6).AlignItems(ui.Center).
			Background(p.band).DragWindow().Children(header)
		hline(c)
		ui.Row(c).FillWidth().AlignItems(ui.Stretch).Grow(1).Basis(0).MinWidth(0).MinHeight(0).Children(func() {
			ui.Column(c).FillHeight().Grow(1).Basis(0).MinWidth(0).MinHeight(0).Background(p.canvas).Children(screen)
			vline(c)
			ui.Column(c).FillHeight().Shrink(0).Width(railW).Background(p.band).Children(func() {
				writable := s.request.canWrite() && (s.detached() || !a.remoteHost())
				manual := a.androidManualInput(s)
				ui.Scroll(c.Key("android-tools")).FillWidth().Grow(1).Basis(0).MinHeight(0).AlignItems(ui.Center).Padding(4, 0).Gap(4).Children(func() {
					if writable {
						for _, op := range []struct {
							id, label string
							svg       *ui.SVG
							key       int
						}{
							{"androidBack", m.AndroidControlBack(), iconBack, 4},
							{"androidHome", m.AndroidControlHome(), iconHome, 3},
							{"androidRecent", m.AndroidControlRecent(), androidRecentsIcon, 187},
						} {
							if railBtn(op.id, op.label, "", op.svg, manual, false, false) {
								if a.enqueueAndroidInput(s, androidInput{kind: androidKey, key: op.key}) {
									s.setStatus(m.AndroidStatusKey())
								}
							}
						}
						ui.Box(c).FillWidth().Padding(2, 0).Children(func() { hline(c) })
					}
					if railBtn("androidCapture", m.AndroidToolbarScreenshot(), "", androidCameraIcon, s.displayedFrame != nil, false, false) {
						a.saveAndroidScreenshot(s, m)
					}
					playing, recording := a.androidMediaStatus(s)
					label, glyph := m.AndroidToolbarRecord(), androidRecordIcon
					if recording {
						label, glyph = m.AndroidToolbarStopRecord(), androidStopIcon
					}
					if railBtn("androidRecord", label, "", glyph, s.ready && !s.mediaBusy && s.media.Load() != nil, recording, recording) {
						a.toggleAndroidRecording(s)
					}
					if writable && railBtn("device-power", m.AndroidToolbarPower(), "", androidPowerIcon, manual, false, false) {
						if a.enqueueAndroidInput(s, androidInput{kind: androidKey, key: 26}) {
							s.setStatus(m.AndroidStatusKey())
						}
					}
					label, glyph = m.AndroidToolbarListen(), androidMuteIcon
					if playing {
						label, glyph = m.AndroidToolbarMute(), androidAudioIcon
					}
					if railBtn("device-audio", label, "", glyph, s.ready && !s.mediaBusy && s.media.Load() != nil, playing, false) {
						a.toggleAndroidPlayback(s)
					}
					if writable {
						notify := iconButton(c.Key("device-notifications"), iconBell, m.AndroidToolbarNotifications()).Disabled(!manual)
						menuButton(c, notify, func(menu *popMenu) {
							if menu.Item(m.AndroidToolbarExpand()).Disabled(!manual).Chosen() {
								a.enqueueAndroidInput(s, androidInput{kind: androidNotify, displayOn: true})
							}
							if menu.Item(m.AndroidToolbarCollapse()).Disabled(!manual).Chosen() {
								a.enqueueAndroidInput(s, androidInput{kind: androidNotify, displayOn: false})
							}
						})
						label = m.AndroidToolbarDisplayOff()
						if s.toolbar.displayOff {
							label = m.AndroidToolbarDisplayOn()
						}
						if railBtn("device-display", label, "", iconPhone, manual && !s.toolbar.displayPending, s.toolbar.displayOff, false) {
							a.toggleAndroidDisplay(s)
						}
						if railBtn("device-rotate", m.AndroidToolbarRotate(), "", androidRotateIcon, manual, false, false) {
							if a.enqueueAndroidInput(s, androidInput{kind: androidRotate}) {
								s.setStatus(m.AndroidStatusRotated())
							}
						}
					}
					label, tip := m.AndroidToolbarActual(), ""
					if s.toolbar.originalSize {
						label, tip = m.AndroidToolbarFit(), m.AndroidToolbarPan()
					}
					if railBtn("device-fit", label, tip, androidFitIcon, s.bitmap != nil, s.toolbar.originalSize, false) {
						s.toolbar.originalSize = !s.toolbar.originalSize
						c.Invalidate()
					}
					ui.Box(c).FillWidth().Padding(2, 0).Children(func() { hline(c) })
					more := iconButton(c.Key("device-more"), iconMore, m.AndroidToolbarMore())
					menuButton(c, more, func(pm *popMenu) { a.androidDeviceMenu(c, pm, s) })
				})
				hline(c)
				ui.Column(c).FillWidth().Shrink(0).Padding(4, 0).Gap(4).AlignItems(ui.Center).Children(func() {
					hostWin := s.hostWindow(a)
					pinned := hostWin != nil && hostWin.IsAlwaysOnTop()
					label := m.AndroidToolbarPin()
					if s.detached() {
						label = m.AndroidToolbarPinWindow()
						if pinned {
							label = m.AndroidToolbarUnpinWindow()
						}
					} else if pinned {
						label = m.AndroidToolbarUnpin()
					}
					if railBtn("pin-android", label, "", iconPin, hostWin != nil, pinned, false) && hostWin != nil {
						if !s.toolbar.pinChanged {
							s.toolbar.previousPin = pinned
						}
						hostWin.SetAlwaysOnTop(!pinned)
						s.toolbar.pinChanged = s.toolbar.previousPin != !pinned
					}
					if railBtn("androidReconnect", m.AndroidToolbarReconnect(), "", iconRefresh, a.windowOwner().win != nil, false, false) {
						a.reconnectAndroid(s)
					}
				})
			})
		})
		hline(c)
		ui.Row(c).FillWidth().Shrink(0).Height(androidStatusHeight()).AlignItems(ui.Center).Background(p.band).Children(func() {
			ui.Row(c).FillHeight().Grow(1).Basis(0).MinWidth(0).Padding(0, pageGap).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Row(c).Grow(1).Basis(0).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(statusLeading)
				if statusTrailing != nil {
					statusTrailing()
				}
			})
			vline(c)
			ui.Box(c).FillHeight().Shrink(0).Width(railW).Center().Tooltip(m.AndroidMirrorFPS(s.decodedFPS, s.presentedFPS)).Children(func() {
				ui.Text(c, m.AndroidFPS(s.presentedFPS)).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").MaxLines(1)
			})
		})
	})
}

func (a *app) androidCanvas(c *ui.Context, s *androidMirrorStream, draw func(func(ui.Element) ui.Element)) {
	if !s.toolbar.originalSize || s.bitmap == nil {
		draw(func(img ui.Element) ui.Element {
			return img.Grow(1).Basis(0).MinHeight(0).WidthPercent(100).Fit(ui.Contain)
		})
		return
	}
	w, h := s.bitmap.Size()
	scale := max(s.toolbar.pixelScale, 1)
	scroll := ui.ScrollBoth(c.Key("android-original")).Grow(1).MinWidth(0).MinHeight(0)
	scroll.DrawOver(func(p *ui.Painter, _ ui.Rect) {
		// 原始大小就是一个手机像素对应一个显示像素；窗口跨显示器时比例会变。
		if v := p.Scale(); v > 0 && s.toolbar.pixelScale != v {
			s.toolbar.pixelScale = v
			c.Invalidate()
		}
	})
	scroll.Children(func() {
		draw(func(img ui.Element) ui.Element {
			return img.Shrink(0).Size(float32(w)/scale, float32(h)/scale).Fit(ui.Contain)
		})
	})
}
