package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/plugin"
	"posse/locales"
)

func deviceRightRailWidth() float32  { return sz(36) }
func deviceRailButtonBox() float32   { return sz(28) }
func deviceRailIconSize() float32    { return iconSize }
func deviceStatusBarHeight() float32 { return sz(28) }
func deviceFoldBarHeight() float32   { return sz(46) }
func deviceFoldStagePad() float32    { return sz(38) }
func foldStageBgColor() style.Color  { return style.RGB(20, 20, 22) }

func isValidUpstreamProxy(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "http://"), "https://")
	s = strings.TrimSuffix(s, "/")
	host, portStr, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return false
	}
	port, err := strconv.Atoi(portStr)
	return err == nil && port >= 1 && port <= 65535
}

// surfaceHasAction 判断插件在 surface.open 返回的工具栏里是否声明了指定动作 ID。
func surfaceHasAction(res plugin.SurfaceOpenResult, id string) bool {
	for _, it := range res.Toolbar {
		if it.ID == id {
			return true
		}
	}
	return false
}

// surfaceHostWindow 返回当前画布所在的真实窗口（独立窗优先，否则主窗口）。
func (s *pluginSurfaceSession) hostWindow(owner *app) *mygo.Window {
	if s != nil && s.detachedWin != nil && s.detachedWin.win != nil {
		return s.detachedWin.win
	}
	if owner != nil {
		return owner.win
	}
	return nil
}

// surfaceTextClient 为设备画布提供原生 NSTextInputClient 与编辑菜单命令（复制/粘贴/全选/剪切/撤销/重做），
// 完整承载 macOS 中文 IME 上屏与全部 Shift 符号输入，并同时兼容 Android 与 iOS 插件。
type surfaceTextClient struct {
	owner *app
	sess  *pluginSurfaceSession
	res   plugin.SurfaceOpenResult
}

func (tc *surfaceTextClient) InsertText(s string, _ bool, _, _ int) {
	if s == "" || tc.sess == nil || tc.sess.disconnected {
		return
	}
	if tc.sess.aiActive {
		tc.sess.clearAIPointer()
		tc.sess.bumpState(tc.owner)
	}
	tc.owner.reclaimPluginDevice(tc.sess.pluginID, tc.sess.deviceID)
	tc.owner.sendSurfaceInput(tc.sess, plugin.SurfaceInput{
		Kind: "text",
		Text: s,
	})
}

func (tc *surfaceTextClient) Compose(_ string, _ int, _ bool, _, _ int) {}
func (tc *surfaceTextClient) EndComposition()                           {}

func (tc *surfaceTextClient) TextInputState() ui.TextInputState {
	box := tc.sess.screenRef.Bounds()
	return ui.TextInputState{
		Caret: ui.Rect{X: box.X + box.W/2, Y: box.Y + box.H - sz(32), W: 1, H: sz(18)},
	}
}

func (tc *surfaceTextClient) Command(name string, run bool) bool {
	if tc.sess == nil || tc.sess.disconnected {
		return false
	}
	switch name {
	case "copy":
		if !tc.res.SupportsClipboard || !surfaceHasAction(tc.res, "clipboard") {
			return false
		}
		if run {
			tc.owner.invokeSurfaceActionWithPayload(tc.sess, "clipboard", map[string]string{"action": "copy"})
		}
		return true
	case "paste":
		if !tc.res.SupportsClipboard {
			return false
		}
		if run {
			tc.owner.pasteFromMacClipboard(tc.sess, tc.res)
		}
		return true
	case "cut":
		if run {
			tc.owner.sendSurfaceInput(tc.sess, plugin.SurfaceInput{Kind: "key", Key: "x", Mods: uint32(ui.Ctrl)})
		}
		return true
	case "selectAll":
		if run {
			tc.owner.sendSurfaceInput(tc.sess, plugin.SurfaceInput{Kind: "key", Key: "a", Mods: uint32(ui.Ctrl)})
		}
		return true
	case "undo":
		if run {
			tc.owner.sendSurfaceInput(tc.sess, plugin.SurfaceInput{Kind: "key", Key: "z", Mods: uint32(ui.Ctrl)})
		}
		return true
	case "redo":
		if run {
			tc.owner.sendSurfaceInput(tc.sess, plugin.SurfaceInput{Kind: "key", Key: "z", Mods: uint32(ui.Ctrl | ui.Shift)})
		}
		return true
	default:
		return false
	}
}

// pasteFromMacClipboard 将 Mac 剪贴板中的文本或 PNG 图片粘贴到设备（图片通过 0600 临时文件异步传输，不占 RPC 帧上限、不阻塞触控队列）。
func (a *app) pasteFromMacClipboard(s *pluginSurfaceSession, res plugin.SurfaceOpenResult) {
	if s == nil || s.disconnected {
		return
	}
	if txt := mygo.Clipboard.ReadText(); txt != "" {
		a.sendSurfaceInput(s, plugin.SurfaceInput{Kind: "paste", Text: txt})
		return
	}
	if s.platform == "android" && res.SupportsClipboard {
		if pngBytes := mygo.Clipboard.ReadImage(); len(pngBytes) > 0 {
			a.pasteClipboardImageToSurface(s, pngBytes)
		}
	}
}

func (a *app) pasteClipboardImageToSurface(s *pluginSurfaceSession, pngBytes []byte) {
	if s == nil {
		return
	}
	owner := a.windowOwner()
	s.mu.Lock()
	sid := s.sessionID
	pid := s.pluginID
	s.mu.Unlock()
	if sid == "" {
		return
	}
	c := owner.baseClient()
	go func() {
		f, err := os.CreateTemp("", "posse-clip-*.png")
		if err != nil {
			owner.runOnMainQuiet(func() {
				s.setStatus(errtext.Text(err))
				s.bumpState(owner)
			})
			return
		}
		tmpPath := f.Name()
		defer os.Remove(tmpPath)
		_ = f.Chmod(0o600)
		if _, err := f.Write(pngBytes); err != nil {
			_ = f.Close()
			owner.runOnMainQuiet(func() {
				s.setStatus(errtext.Text(err))
				s.bumpState(owner)
			})
			return
		}
		if err := f.Close(); err != nil {
			owner.runOnMainQuiet(func() {
				s.setStatus(errtext.Text(err))
				s.bumpState(owner)
			})
			return
		}
		rawPayload, _ := json.Marshal(map[string]string{"path": tmpPath})
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		err = c.Call(ctx, "plugin.surfaceAction", map[string]any{
			"pluginId":  pid,
			"sessionId": sid,
			"actionId":  "paste_image",
			"payload":   json.RawMessage(rawPayload),
		}, nil)
		if err != nil {
			owner.runOnMainQuiet(func() {
				s.setStatus(errtext.Text(err))
				s.bumpState(owner)
			})
		}
	}()
}

// drawPluginSurfaceRightRail 绘制对齐 AndroidMirror 风格的 44px 右侧竖向工具栏：
// 顶部导航组（返回/主页/最近）→ 中部高频操作组（支持小屏滚动）→ 底部「更多」九宫格弹卡。
// 所有 Popover 锚点均挂在稳定节点上，避免随每秒 FPS 推送销毁重建导致滑块断触。
func (a *app) drawPluginSurfaceRightRail(s *pluginSurfaceSession, res plugin.SurfaceOpenResult) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	midScroll := ui.NewScrollState()

	var navItems, midItems, moreItems []plugin.ToolbarItem
	for _, it := range res.Toolbar {
		switch it.Group {
		case "nav":
			navItems = append(navItems, it)
		case "overflow":
			moreItems = append(moreItems, it)
		default:
			midItems = append(midItems, it)
		}
	}

	ui.Row().Style(style.NoShrink(true), style.Height(style.Fill), style.Align(style.Stretch)).Children(func() {
		vline()
		ui.Column().Style(
			style.Width(deviceRightRailWidth()),
			style.Height(style.Fill),
			style.Background(pal.band),
			style.Align(style.Center),
		).Children(func() {
			// 顶部导航区：返回 / 主页 / 最近
			if len(navItems) > 0 {
				ui.Column().Style(style.Width(style.Fill), style.Padding(6, 0), style.Gap(4), style.Align(style.Center)).Children(func() {
					for _, item := range navItems {
						it := item
						glyph := surfaceToolbarIcon(s, it)
						label := surfaceToolbarLabel(m, it)
						iconButtonSized(glyph, label, deviceRailButtonBox(), deviceRailIconSize()).Key("rail-" + it.ID).
							Style(style.TextColor(style.Palette.Text)).
							Disabled(func() bool {
								s.trackState()
								return s.disconnected || s.loading || s.err != "" || it.Disabled
							}).
							OnClick(func() {
								owner.invokeSurfaceAction(s, it.ID)
							})
					}
				})
				hline().Style(style.Margin(0, 8))
			}

			// 中部高频控制区 + 「更多」入口（可滚动适配小窗，窄竖条隐藏滚动条避免压住图标按钮与抢占点击区）
			ui.ScrollView().Key("rail-mid-"+s.deviceID).TrackScroll(midScroll).Scrollbars(false).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Padding(6, 0), style.Gap(4), style.Align(style.Center)).Children(func() {
						for _, item := range midItems {
							it := item
							switch it.ID {
							case "audio":
								owner.drawSoundRailButton(s)
							case "notifications":
								owner.drawNotificationsRailButton(s)
							case "record":
								owner.drawRecordRailButton(s)
							case "throttle":
								owner.drawThrottleRailButton(s)
							case "fit_window":
								iconButtonSized(iconFitWindow, m.DeviceControlFitWindow(), deviceRailButtonBox(), deviceRailIconSize()).Key("rail-fit-window").
									Style(style.TextColor(style.Palette.Text)).
									Disabled(func() bool {
										s.trackState()
										return s.frameW <= 0 || s.frameH <= 0
									}).
									OnClick(func() {
										owner.fitPluginSurfaceWindow(s, true)
									})
							default:
								glyph := surfaceToolbarIcon(s, it)
								label := surfaceToolbarLabel(m, it)
								btn := iconButtonSized(glyph, label, deviceRailButtonBox(), deviceRailIconSize()).Key("rail-" + it.ID).
									Style(style.TextColor(style.Palette.Text)).
									Disabled(func() bool {
										s.trackState()
										return s.disconnected || s.loading || s.err != "" || it.Disabled
									})
								if it.ID == "screen_off_control" {
									btn.Style(style.Background(func() style.Color {
										s.trackState()
										if s.displayOff {
											return pal.tint
										}
										return style.Transparent
									}))
								}
								btn.OnClick(func() {
									owner.invokeSurfaceAction(s, it.ID)
								})
								if it.ID == "rotate" && !surfaceHasAction(res, "fit_window") {
									iconButtonSized(iconFitWindow, m.DeviceControlFitWindow(), deviceRailButtonBox(), deviceRailIconSize()).Key("rail-fit-window").
										Style(style.TextColor(style.Palette.Text)).
										Disabled(func() bool {
											s.trackState()
											return s.frameW <= 0 || s.frameH <= 0
										}).
										OnClick(func() {
											owner.fitPluginSurfaceWindow(s, true)
										})
								}
							}
						}
					})
					if len(moreItems) > 0 {
						hline().Style(style.Margin(0, 8))
						ui.Column().Style(style.Width(style.Fill), style.Padding(6, 0), style.Gap(4), style.Align(style.Center)).Children(func() {
							owner.drawQuickActionsRailButton(s, moreItems)
						})
					}
				})
			})

			// 底部固定：快捷重连（对齐原生侧边栏底锚点）
			hline().Style(style.Margin(0, 8))
			ui.Column().Style(style.Width(style.Fill), style.Padding(6, 0), style.Align(style.Center)).Children(func() {
				iconButtonSized(iconRefresh, m.DeviceControlReconnect(), deviceRailButtonBox(), deviceRailIconSize()).Key("rail-reconnect").
					Style(style.TextColor(style.Palette.Text)).
					OnClick(func() {
						owner.reconnectPluginSurface(s)
					})
			})
		})
	})
}

func (a *app) drawRecordRailButton(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	ui.DynamicOn(func() bool {
		s.trackState()
		return s.recording
	}, func(rec bool) {
		glyph := iconVideoCamera
		if rec {
			glyph = iconPause
		}
		btn := iconButtonSized(glyph, m.DeviceRecord(), deviceRailButtonBox(), deviceRailIconSize()).Key("rail-record").
			Style(style.TextColor(style.Palette.Text)).
			Disabled(func() bool {
				s.trackState()
				return s.disconnected || s.loading || s.err != ""
			})
		if rec {
			btn.Style(style.Background(pal.tint), style.TextColor(style.Palette.Danger))
		}
		btn.OnClick(func() {
			owner.invokeSurfaceAction(s, "record")
		})
	})
}

func (a *app) drawSoundRailButton(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	popSig := s.ensureSoundPopSig()
	btn := ui.Box().Key("rail-audio-anchor").Style(
		style.Width(deviceRailButtonBox()),
		style.Height(deviceRailButtonBox()),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Background(func() style.Color {
			s.trackState()
			if s.audioOn || popSig.Get() {
				return pal.tint
			}
			return style.Transparent
		}),
		style.Hover(style.Background(pal.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(m.DeviceAudio()).Tooltip(m.DeviceAudio()).
		Disabled(func() bool {
			s.trackState()
			return s.disconnected || s.loading || s.err != ""
		})
	btn.Children(func() {
		ui.DynamicOn(func() bool {
			s.trackState()
			return s.audioOn
		}, func(on bool) {
			if on {
				styledIcon(iconVolume, deviceRailIconSize(), style.Palette.Accent)
			} else {
				styledIcon(iconVolume, deviceRailIconSize(), style.Palette.Text)
			}
		})
	})
	btn.OnClick(func() {
		next := !popSig.Peek()
		s.soundPopOpen = next
		popSig.Set(next)
		if next {
			s.closeOtherPopovers("sound")
		}
		s.bumpState(owner)
	})
	ui.Popover(btn, popSig, func(_ ui.Element) {
		owner.drawSoundPopoverContent(s)
	})
}

func throttlePresetLabel(m locales.Messages, preset string) string {
	switch preset {
	case "4g_weak":
		return m.DeviceThrottlePreset4GWeak()
	case "3g":
		return m.DeviceThrottlePreset3G()
	case "edge":
		return "EDGE"
	case "2g":
		return m.DeviceThrottlePreset2G()
	case "jitter":
		return m.DeviceThrottlePresetJitter()
	case "dns":
		return "DNS 3s"
	case "offline":
		return m.DeviceThrottlePresetOffline()
	case "custom":
		return m.DeviceThrottlePresetCustom()
	case "", "off":
		return m.DeviceThrottleOff()
	default:
		return strings.TrimPrefix(preset, "SlowNetwork")
	}
}

func formatThrottleRate(bps int64) string {
	if bps < 1024 {
		return fmt.Sprintf("%d B/s", bps)
	}
	if bps < 1024*1024 {
		return fmt.Sprintf("%.0f KB/s", float64(bps)/1024)
	}
	return fmt.Sprintf("%.1f MB/s", float64(bps)/(1024*1024))
}

func (a *app) drawThrottleRailButton(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	popSig := s.ensureThrottlePopSig()
	btn := ui.Box().Key("rail-throttle-anchor").Style(
		style.Width(deviceRailButtonBox()),
		style.Height(deviceRailButtonBox()),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Background(func() style.Color {
			s.trackState()
			if s.throttleActive || popSig.Get() {
				return pal.tint
			}
			return style.Transparent
		}),
		style.Hover(style.Background(pal.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(m.DeviceControlThrottle()).Tooltip(m.DeviceControlThrottle()).
		Disabled(func() bool {
			s.trackState()
			return s.disconnected || s.loading || s.err != ""
		})
	btn.Children(func() {
		ui.DynamicOn(func() bool {
			s.trackState()
			return s.throttleActive
		}, func(on bool) {
			if on {
				styledIcon(iconGauge, deviceRailIconSize(), style.Palette.Accent)
			} else {
				styledIcon(iconGauge, deviceRailIconSize(), style.Palette.Text)
			}
		})
	})
	btn.OnClick(func() {
		next := !popSig.Peek()
		s.throttlePopOpen = next
		popSig.Set(next)
		if next {
			s.closeOtherPopovers("throttle")
			s.syncThrottleInputSigs()
		}
		s.bumpState(owner)
	})
	ui.Popover(btn, popSig, func(_ ui.Element) {
		owner.drawThrottlePopoverContent(s)
	})
}

func (a *app) drawThrottlePopoverContent(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	isIOS := s.platform == "ios"
	s.ensureThrottleInputSigs()

	applyPreset := func(id string) {
		if id == "off" {
			s.throttleCustomOpen = false
			owner.invokeSurfaceActionWithPayload(s, "throttle", map[string]any{"action": "off"})
			s.bumpState(owner)
			return
		}
		if !isIOS && id == "custom" {
			s.throttleCustomOpen = true
			s.bumpState(owner)
			return
		}
		s.throttleCustomOpen = false
		payload := map[string]any{
			"action": "set",
			"preset": id,
		}
		if !isIOS {
			up := strings.TrimSpace(s.throttleUpProxySig.Peek())
			if !isValidUpstreamProxy(up) {
				up = s.throttleUpstream
			}
			payload["upstream"] = up
		}
		owner.invokeSurfaceActionWithPayload(s, "throttle", payload)
		s.bumpState(owner)
	}

	applyCustom := func() {
		downKBps, _ := strconv.Atoi(strings.TrimSpace(s.throttleDownSig.Peek()))
		upKBps, _ := strconv.Atoi(strings.TrimSpace(s.throttleUpSig.Peek()))
		latMs, _ := strconv.Atoi(strings.TrimSpace(s.throttleLatSig.Peek()))
		jitMs, _ := strconv.Atoi(strings.TrimSpace(s.throttleJitSig.Peek()))
		dropPct, _ := strconv.Atoi(strings.TrimSpace(s.throttleDropSig.Peek()))
		owner.invokeSurfaceActionWithPayload(s, "throttle", map[string]any{
			"action":    "set",
			"preset":    "custom",
			"downKBps":  max(0, downKBps),
			"upKBps":    max(0, upKBps),
			"latencyMs": max(0, latMs),
			"jitterMs":  max(0, jitMs),
			"dropPct":   min(100, max(0, dropPct)),
			"upstream":  strings.TrimSpace(s.throttleUpProxySig.Peek()),
		})
	}

	ui.Column().Style(style.Width(sz(300)), style.Gap(8), style.Padding(12)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			titleText(m.DeviceControlThrottle(), fsTitle).Style(style.Grow(1))
			ui.DynamicOn(func() bool {
				s.trackState()
				return s.throttleActive
			}, func(active bool) {
				if active {
					textButton(m.DeviceThrottleOff()).Key("thr-quick-off").OnClick(func() {
						applyPreset("off")
					})
				}
			})
		})
		hline()

		// 预设一键切换（Android 含自定义展开；iOS 展示内核 ConditionInducer 预设）
		ui.Dynamic(func() {
			s.trackState()
			cur := cmp.Or(s.throttlePreset, "off")
			if !s.throttleActive {
				cur = "off"
			}
			type throttlePresetItem struct {
				id    string
				label string
			}
			var presets []throttlePresetItem
			if isIOS {
				presets = []throttlePresetItem{
					{"off", m.DeviceThrottleOff()},
					{"4g_weak", m.DeviceThrottlePreset4GWeak()},
					{"3g", m.DeviceThrottlePreset3G()},
					{"edge", "EDGE"},
					{"2g", m.DeviceThrottlePreset2G()},
					{"jitter", m.DeviceThrottlePresetJitter()},
					{"dns", "DNS 3s"},
					{"offline", m.DeviceThrottlePresetOffline()},
				}
			} else {
				presets = []throttlePresetItem{
					{"off", m.DeviceThrottleOff()},
					{"4g_weak", m.DeviceThrottlePreset4GWeak()},
					{"3g", m.DeviceThrottlePreset3G()},
					{"2g", m.DeviceThrottlePreset2G()},
					{"jitter", m.DeviceThrottlePresetJitter()},
					{"offline", m.DeviceThrottlePresetOffline()},
					{"custom", m.DeviceThrottlePresetCustom()},
				}
			}
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, item := range presets {
					it := item
					btn := textButton(it.label).Key("thr-preset-" + it.id)
					if (!isIOS && it.id == "custom" && (s.throttleCustomOpen || cur == "custom")) || (it.id != "custom" && cur == it.id) {
						btn.Style(style.Background(pal.tint))
					}
					btn.OnClick(func() { applyPreset(it.id) })
				}
			})
		})

		// 自定义参数输入区：仅 Android 代理弱网支持；按开关状态门控，不受 1s 实时吞吐刷新重建，打字不丢焦点
		ui.DynamicOn(func() bool {
			s.trackState()
			return !isIOS && (s.throttleCustomOpen || (s.throttleActive && s.throttlePreset == "custom"))
		}, func(show bool) {
			if !show {
				return
			}
			hline()
			ui.Column().Style(style.Gap(6)).Children(func() {
				numField := func(key, label string, sig *ui.Signal[string]) {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						mutedText(label, style.SingleLine(true))
						in := fieldInputSig(sig, "0")
						in.Key(key)
						in.OnSubmit(applyCustom)
					})
				}
				ui.Row().Style(style.Gap(6)).Children(func() {
					numField("thr-down", m.DeviceThrottleDown(), s.throttleDownSig)
					numField("thr-up", m.DeviceThrottleUp(), s.throttleUpSig)
				})
				ui.Row().Style(style.Gap(6)).Children(func() {
					numField("thr-lat", m.DeviceThrottleLatency(), s.throttleLatSig)
					numField("thr-jit", m.DeviceThrottleJitter(), s.throttleJitSig)
					numField("thr-drop", m.DeviceThrottleDrop(), s.throttleDropSig)
				})
				upIn := fieldInputSig(s.throttleUpProxySig, m.DeviceThrottleUpstream())
				upIn.Key("thr-upstream")
				upIn.OnSubmit(applyCustom)
				ui.Row().Style(style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
					pressable(accentButton(m.DeviceToolApply())).Key("thr-apply").OnClick(applyCustom)
				})
			})
		})

		// 活跃时展示当前限速规格（Android 额外展示代理实时吞吐与连接数）
		ui.Dynamic(func() {
			s.trackState()
			if !s.throttleActive {
				return
			}
			hline()
			ui.Column().Style(style.Gap(4)).Children(func() {
				if s.throttleOffline {
					smallText(m.DeviceThrottlePresetOffline(), style.Palette.Danger)
				} else if isIOS {
					var spec string
					isDNSPreset := s.throttlePreset == "dns" || strings.Contains(strings.ToLower(s.throttlePreset), "dns")
					if isDNSPreset && s.throttleLatency > 0 {
						spec = fmt.Sprintf("DNS +%dms", s.throttleLatency)
					} else if s.throttleDownKBps > 0 || s.throttleUpKBps > 0 || s.throttleLatency > 0 || s.throttleDropPct > 0 {
						spec = fmt.Sprintf("↓ %d KB/s · ↑ %d KB/s · %dms", s.throttleDownKBps, s.throttleUpKBps, s.throttleLatency)
						if s.throttleDropPct > 0 {
							spec += fmt.Sprintf(" · %d%%", s.throttleDropPct)
						}
					}
					if spec != "" {
						mutedText(spec, style.FontFeatures("tnum"), style.SingleLine(true), style.Ellipsis("…"))
					}
				} else {
					spec := fmt.Sprintf("↓ %d KB/s · ↑ %d KB/s · %dms (±%dms)", s.throttleDownKBps, s.throttleUpKBps, s.throttleLatency, s.throttleJitter)
					if s.throttleDropPct > 0 {
						spec += fmt.Sprintf(" · %d%%", s.throttleDropPct)
					}
					mutedText(spec, style.FontFeatures("tnum"), style.SingleLine(true), style.Ellipsis("…"))
					live := fmt.Sprintf("↓ %s · ↑ %s · %s", formatThrottleRate(s.throttleDownRate), formatThrottleRate(s.throttleUpRate), m.DeviceThrottleConns(s.throttleConns))
					smallText(live, style.Palette.Accent, style.FontFeatures("tnum"), style.SingleLine(true), style.Ellipsis("…"))
				}
			})
		})

		if isIOS {
			hint := "ConditionInducer · TCP / UDP / DNS"
			mutedText(hint)
		} else {
			mutedText(m.DeviceThrottleHint())
		}
	})
}

func (a *app) drawSoundPopoverContent(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	m := L()
	playSig := s.ensureAudioPlaySig()
	macVolSig := s.ensureMacVolSig()
	devVolSig := s.ensureDevVolSig()

	ui.Column().Style(style.Width(sz(270)), style.Gap(8), style.Padding(12)).Children(func() {
		titleText(m.DeviceAudio(), fsTitle)
		ui.Dynamic(func() {
			s.trackState()
			if s.audioErr != "" {
				smallText(errtext.Message(s.audioErr), style.Palette.Danger)
			}
		})
		hline()
		sw := ui.Switch(playSig, m.DeviceSoundPlayOnMac())
		sw.Key("snd-play-mac").OnChange(func() {
			want := playSig.Peek()
			s.audioOn = want
			owner.invokeSurfaceActionWithPayload(s, "audio", map[string]any{"enabled": want})
			s.bumpState(owner)
		})
		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				mutedText(m.DeviceSoundMacVolume(), style.Grow(1))
				ui.Dynamic(func() {
					v := int(math.Round(macVolSig.Get()))
					mutedText(fmt.Sprintf("%d%%", v), style.FontFeatures("tnum"))
				})
			})
			sl := ui.Slider(macVolSig, 0, 100)
			sl.Key("snd-mac-vol").Disabled(func() bool { return !playSig.Get() }).OnChange(func() {
				v := int(math.Round(macVolSig.Peek()))
				if v != s.audioVolume {
					s.audioVolume = v
					owner.scheduleSurfaceAudioVolume(s, v, false)
				}
			})
		})
		ui.DynamicOn(func() int {
			s.trackState()
			if s.deviceVol >= 0 && s.deviceVolMax > 0 {
				return s.deviceVolMax
			}
			return 0
		}, func(maxVol int) {
			if maxVol <= 0 {
				return
			}
			hline()
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					mutedText(m.DeviceSoundDeviceVolume(), style.Grow(1))
					ui.Dynamic(func() {
						v := int(math.Round(devVolSig.Get()))
						mutedText(fmt.Sprintf("%d/%d", v, maxVol), style.FontFeatures("tnum"))
					})
				})
				sl := ui.Slider(devVolSig, 0, float64(maxVol))
				sl.Key("snd-dev-vol").OnChange(func() {
					v := int(math.Round(devVolSig.Peek()))
					if v != s.deviceVol {
						s.deviceVol = v
						owner.scheduleSurfaceAudioVolume(s, v, true)
					}
				})
			})
		})
		if s.platform == "ios" && s.deviceKind != "simulator" {
			hline()
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				mutedText(m.DeviceSoundDeviceVolume(), style.Grow(1))
				textButton("−").Key("snd-ios-vol-down").OnClick(func() {
					owner.invokeSurfaceActionWithPayload(s, "audio", map[string]any{"step": -1})
				})
				textButton("+").Key("snd-ios-vol-up").OnClick(func() {
					owner.invokeSurfaceActionWithPayload(s, "audio", map[string]any{"step": 1})
				})
			})
		}
	})
}

// scheduleSurfaceAudioVolume 对滑块高频变更做 80ms 防抖合并，避免并发拉起大量 ADB 音量进程导致乱序回弹。
func (a *app) scheduleSurfaceAudioVolume(s *pluginSurfaceSession, value int, isDevice bool) {
	owner := a.windowOwner()
	s.volMu.Lock()
	if isDevice {
		s.pendingDevVol = value
		if s.devVolTimer != nil {
			s.devVolTimer.Reset(80 * time.Millisecond)
			s.volMu.Unlock()
			return
		}
		s.devVolTimer = time.AfterFunc(80*time.Millisecond, func() {
			s.volMu.Lock()
			v := s.pendingDevVol
			s.devVolTimer = nil
			s.volMu.Unlock()
			owner.invokeSurfaceActionWithPayload(s, "audio", map[string]any{"deviceVolume": v})
		})
	} else {
		s.pendingMacVol = value
		if s.macVolTimer != nil {
			s.macVolTimer.Reset(60 * time.Millisecond)
			s.volMu.Unlock()
			return
		}
		s.macVolTimer = time.AfterFunc(60*time.Millisecond, func() {
			s.volMu.Lock()
			v := s.pendingMacVol
			s.macVolTimer = nil
			s.volMu.Unlock()
			owner.invokeSurfaceActionWithPayload(s, "audio", map[string]any{"volume": v})
		})
	}
	s.volMu.Unlock()
}

func (a *app) drawNotificationsRailButton(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	popSig := s.ensureNotifPopSig()
	btn := iconButtonSized(iconBellOutline, m.DeviceControlNotifications(), deviceRailButtonBox(), deviceRailIconSize()).Key("rail-notif").
		Style(style.TextColor(style.Palette.Text), style.Background(func() style.Color {
			if popSig.Get() {
				return pal.tint
			}
			return style.Transparent
		})).
		Disabled(func() bool {
			s.trackState()
			return s.disconnected || s.loading || s.err != ""
		})
	btn.OnClick(func() {
		next := !popSig.Peek()
		s.notifPopOpen = next
		popSig.Set(next)
		if next {
			s.closeOtherPopovers("notif")
		}
		s.bumpState(owner)
	})
	ui.Popover(btn, popSig, func(_ ui.Element) {
		ui.Column().Style(style.Width(sz(240)), style.Gap(8), style.Padding(12)).Children(func() {
			titleText(m.DeviceControlNotifications(), fsTitle)
			hline()
			ui.Row().Style(style.Gap(8)).Children(func() {
				textButton(m.DeviceNotifExpand()).Key("notif-expand").Style(style.Grow(1)).OnClick(func() {
					s.notifPopOpen = false
					popSig.Set(false)
					owner.invokeSurfaceActionWithPayload(s, "notifications", map[string]string{"action": "expand"})
				})
				textButton(m.DeviceNotifCollapse()).Key("notif-collapse").Style(style.Grow(1)).OnClick(func() {
					s.notifPopOpen = false
					popSig.Set(false)
					owner.invokeSurfaceActionWithPayload(s, "notifications", map[string]string{"action": "collapse"})
				})
			})
		})
	})
}

func (a *app) drawQuickActionsRailButton(s *pluginSurfaceSession, moreItems []plugin.ToolbarItem) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	popSig := s.ensureMorePopSig()
	btn := iconButtonSized(iconMoreCircle, m.DeviceControlMore(), deviceRailButtonBox(), deviceRailIconSize()).Key("rail-more").
		Style(style.TextColor(style.Palette.Text), style.Background(func() style.Color {
			if popSig.Get() {
				return pal.tint
			}
			return style.Transparent
		}))
	btn.OnClick(func() {
		next := !popSig.Peek()
		s.morePopOpen = next
		s.morePage = "actions"
		popSig.Set(next)
		if next {
			s.closeOtherPopovers("more")
		}
		s.bumpState(owner)
	})
	ui.Popover(btn, popSig, func(_ ui.Element) {
		owner.drawQuickActionsPopover(s, moreItems)
	})
}

func (a *app) drawQuickActionsPopover(s *pluginSurfaceSession, moreItems []plugin.ToolbarItem) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	popSig := s.ensureMorePopSig()
	hasMore := func(id string) bool {
		for _, it := range moreItems {
			if it.ID == id || it.ToolKind == id {
				return true
			}
		}
		return false
	}

	ui.Column().Style(style.Width(sz(300)), style.Gap(8), style.Padding(12)).Children(func() {
		ui.DynamicOn(func() string {
			s.trackState()
			return cmp.Or(s.morePage, "actions")
		}, func(page string) {
			switch page {
			case "clipboard":
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					iconButtonSized(iconChevronLeft, m.DeviceControlBack(), compactBox(), smallIcon()).Key("more-back-clip").OnClick(func() {
						s.morePage = "actions"
						s.bumpState(owner)
					})
					titleText(m.DeviceClipboardTitle(), fsTitle)
				})
				hline()
				modes := []struct {
					id    string
					label string
				}{
					{"bidirectional", m.DeviceClipboardBidirectional()},
					{"send", m.DeviceClipboardSendOnly()},
					{"receive", m.DeviceClipboardReceiveOnly()},
					{"off", m.DeviceClipboardOff()},
				}
				ui.Dynamic(func() {
					s.trackState()
					ui.Column().Style(style.Gap(4)).Children(func() {
						for _, item := range modes {
							it := item
							row := toolListRow("clip-mode-"+it.id, 8, pal)
							if s.clipboardMode == it.id {
								row.Style(style.Background(pal.tint))
							}
							row.Children(func() {
								bodyText(it.label, style.Grow(1))
								if s.clipboardMode == it.id {
									styledIcon(iconCheck, fsBody, style.Palette.Accent)
								}
							})
							row.OnClick(func() {
								s.clipboardMode = it.id
								owner.invokeSurfaceActionWithPayload(s, "clipboard", map[string]string{"action": "set_mode", "mode": it.id})
								s.bumpState(owner)
							})
						}
					})
				})
				hline()
				textButton(m.DeviceClipboardCopyNow()).Key("clip-copy-now").
					Disabled(func() bool {
						s.trackState()
						return s.disconnected || s.loading || s.err != ""
					}).
					OnClick(func() {
						owner.invokeSurfaceActionWithPayload(s, "clipboard", map[string]string{"action": "pull"})
					})

			case "touch_feedback":
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					iconButtonSized(iconChevronLeft, m.DeviceControlBack(), compactBox(), smallIcon()).Key("more-back-touch").OnClick(func() {
						s.morePage = "actions"
						s.bumpState(owner)
					})
					titleText(m.DeviceTouchFeedbackTitle(), fsTitle)
				})
				hline()
				localSig := s.ensureTouchLocalSig()
				ui.Switch(localSig, m.DeviceTouchLocal()).Key("tf-local").OnChange(func() {
					v := localSig.Peek()
					s.touchFeedback = v
					owner.invokeSurfaceActionWithPayload(s, "touch_feedback", map[string]any{"local": v})
					s.bumpState(owner)
				})
				if s.platform != "ios" {
					devSig := s.ensureTouchDeviceSig()
					ui.Switch(devSig, m.DeviceTouchDevice()).Key("tf-device").
						Disabled(func() bool {
							s.trackState()
							return s.disconnected || s.loading || s.err != ""
						}).
						OnChange(func() {
							v := devSig.Peek()
							s.showDeviceTouches = v
							owner.invokeSurfaceActionWithPayload(s, "touch_feedback", map[string]any{"device": v})
							s.bumpState(owner)
						})
				}

			default: // "actions" 九宫格快捷面板（按插件声明的 overflow 项渲染）
				titleText(m.DeviceControlMore(), fsTitle)
				type gridTile struct {
					id       string
					title    string
					glyph    *ui.SVG
					accent   func() bool
					needConn bool
					onClick  func()
				}
				var tiles []gridTile
				handled := map[string]bool{}
				if hasMore("apps") {
					installLabel := m.DeviceToolInstallAPK()
					openOpts := mygo.OpenDialogOptions{Title: installLabel, ButtonLabel: installLabel, Multiple: true}
					if s.platform == "ios" {
						installLabel = m.DeviceToolInstallApp()
						exts := []string{"app"}
						if s.deviceKind != "simulator" {
							exts = []string{"app", "ipa"}
						}
						openOpts = mygo.OpenDialogOptions{
							Title:       installLabel,
							ButtonLabel: installLabel,
							Multiple:    true,
							Filters:     []mygo.FileFilter{{Name: "iOS App", Extensions: exts}},
						}
					}
					tiles = append(tiles, gridTile{
						id: "install", title: installLabel, glyph: iconPlus, needConn: true,
						onClick: func() {
							s.morePopOpen = false
							popSig.Set(false)
							opts := openOpts
							opts.Parent = s.hostWindow(owner)
							go func() {
								paths, err := openDialog(opts)
								if err != nil || len(paths) == 0 {
									return
								}
								owner.runOnMainQuiet(func() {
									owner.sendSurfaceInput(s, plugin.SurfaceInput{Kind: "drop", Paths: paths})
								})
							}()
						},
					})
				}
				if hasMore("proxy") {
					handled["proxy"] = true
					tiles = append(tiles, gridTile{
						id: "proxy", title: m.DeviceToolProxy(), glyph: iconGlobe,
						accent: func() bool { s.trackState(); return s.proxyActive }, needConn: true,
						onClick: func() {
							s.morePopOpen = false
							popSig.Set(false)
							owner.openPluginToolDialog(s, "proxy")
						},
					})
				}
				if hasMore("hotspot") {
					handled["hotspot"] = true
					tiles = append(tiles, gridTile{
						id: "hotspot", title: m.DeviceToolHotspot(), glyph: iconWifi, needConn: true,
						onClick: func() {
							s.morePopOpen = false
							popSig.Set(false)
							owner.openPluginToolDialog(s, "hotspot")
						},
					})
				}
				if hasMore("apps") {
					handled["apps"] = true
					tiles = append(tiles, gridTile{
						id: "apps", title: m.DeviceToolApps(), glyph: iconExtensions, needConn: true,
						onClick: func() {
							s.morePopOpen = false
							popSig.Set(false)
							owner.openPluginToolDialog(s, "apps")
						},
					})
				}
				if hasMore("files") {
					handled["files"] = true
					tiles = append(tiles, gridTile{
						id: "files", title: m.DeviceToolFiles(), glyph: iconFolder, needConn: true,
						onClick: func() {
							s.morePopOpen = false
							popSig.Set(false)
							owner.openPluginToolDialog(s, "files")
						},
					})
				}
				if hasMore("clipboard") {
					handled["clipboard"] = true
					tiles = append(tiles, gridTile{
						id: "clipboard", title: m.DeviceClipboardTitle(), glyph: iconPaste,
						accent: func() bool { s.trackState(); return s.clipboardMode != "" && s.clipboardMode != "off" },
						onClick: func() {
							s.morePage = "clipboard"
							s.bumpState(owner)
						},
					})
				}
				if hasMore("touch_feedback") {
					handled["touch_feedback"] = true
					tiles = append(tiles, gridTile{
						id: "touch", title: m.DeviceTouchFeedbackTitle(), glyph: iconLocate,
						accent: func() bool { s.trackState(); return s.touchFeedback || s.showDeviceTouches },
						onClick: func() {
							s.morePage = "touch_feedback"
							s.bumpState(owner)
						},
					})
				}
				if hasMore("prefs") {
					handled["prefs"] = true
					tiles = append(tiles, gridTile{
						id: "prefs", title: m.DeviceToolPrefs(), glyph: iconSettings,
						onClick: func() {
							s.morePopOpen = false
							popSig.Set(false)
							owner.openPluginToolDialog(s, "prefs")
						},
					})
				}
				if hasMore("reboot") {
					handled["reboot"] = true
					tiles = append(tiles, gridTile{
						id: "reboot", title: m.DeviceRebootAction(), glyph: iconRefresh, needConn: true,
						onClick: func() {
							s.morePopOpen = false
							popSig.Set(false)
							owner.pluginDev.rebootSess = s
							owner.pluginDev.rebootWin = s.hostWindow(owner)
							owner.markDirty()
						},
					})
				}
				// 动态渲染插件声明的其它 overflow 项（例如 iOS 的实时日志、调试环境、摇一摇等）
				for _, item := range moreItems {
					if handled[item.ID] {
						continue
					}
					it := item
					tiles = append(tiles, gridTile{
						id:       it.ID,
						title:    surfaceToolbarLabel(m, it),
						glyph:    surfaceToolbarIcon(s, it),
						needConn: true,
						onClick: func() {
							s.morePopOpen = false
							popSig.Set(false)
							if it.ToolKind != "" {
								owner.openPluginToolDialog(s, it.ToolKind)
							} else {
								owner.invokeSurfaceAction(s, it.ID)
							}
						},
					})
				}
				for r := 0; r < len(tiles); r += 3 {
					end := min(r+3, len(tiles))
					ui.Row().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
						for _, tile := range tiles[r:end] {
							t := tile
							cell := ui.Column().Key("qa-"+t.id).Style(
								style.Grow(1),
								style.MinWidth(0),
								style.Padding(8, 6),
								style.Gap(6),
								style.Radius(rRow),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.Background(func() style.Color {
									if t.accent != nil && t.accent() {
										return pal.tint
									}
									return pal.fill
								}),
								style.Hover(style.Background(pal.wash)),
								hoverColorTransition,
							).Role(ui.RoleButton).Label(t.title).Disabled(func() bool {
								if !t.needConn {
									return false
								}
								s.trackState()
								return s.disconnected || s.loading || s.err != ""
							})
							cell.Children(func() {
								styledIcon(t.glyph, fsTitle, style.Palette.Text)
								smallText(t.title, style.Palette.Text, style.SingleLine(true), style.Ellipsis("…"))
							})
							cell.OnClick(t.onClick)
						}
					})
				}
			}
		})
	})
}

// surfaceStatusBarAction 渲染对齐 DroidMirror 底栏风格的轻量无框强调操作按钮，
// 避免传统带底色矩形按钮在 28px 细状态栏里显得拥挤生硬。
func surfaceStatusBarAction(label, key string, pal palette) ui.Element {
	btn := ui.Row().Key(key).Style(
		style.Padding(2, 6),
		style.Radius(rSmall),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(style.Transparent),
		style.Hover(style.Background(pal.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label)
	btn.Children(func() {
		smallText(label, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
	})
	return btn
}

// drawPluginSurfaceBottomBar 绘制对齐 AndroidMirror 的底部状态栏：
// 仅订阅当前会话自身的 stateSig，彻底不触发主窗口全局 markDirty。
func (a *app) drawPluginSurfaceBottomBar(s *pluginSurfaceSession, hasRightRail bool) {
	c := ui.Current()
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()

	hline()
	ui.Dynamic(func() {
		s.trackState()
		now := time.Now()
		hasStatus := s.status != "" && now.Before(s.statusUntil)
		if hasStatus {
			rem := s.statusUntil.Sub(now)
			if rem > 0 {
				ui.OnCleanup(c.After(min(rem+20*time.Millisecond, 3500*time.Millisecond), func() {
					s.bumpState(owner)
				}))
			}
		}
		ui.Row().Style(
			style.NoShrink(true),
			style.Width(style.Fill),
			style.Height(deviceStatusBarHeight()),
			style.Background(pal.band),
			style.Align(style.Center),
		).Children(func() {
			// 左侧状态与快捷动作
			ui.Row().Style(
				style.Grow(1),
				style.MinWidth(0),
				style.Height(style.Fill),
				style.Padding(0, 12),
				style.Gap(8),
				style.Align(style.Center),
			).Children(func() {
				ui.DynamicOn(func() int {
					s.trackState()
					if s.manualHold {
						return 1
					}
					if s.aiActive {
						return 2
					}
					if !s.reclaimHintUntil.IsZero() && time.Now().Before(s.reclaimHintUntil) {
						return 3
					}
					return 0
				}, func(mode int) {
					switch mode {
					case 1:
						holdHovered := ui.NewSignal(false)
						btn := ui.Box().Key("sb-manual-hold").Style(
							style.Padding(2, 6),
							style.Radius(rSmall),
							style.NoShrink(true),
							style.Background(style.Transparent),
							style.Hover(style.Background(pal.wash)),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(m.DeviceStatusHandBackAI()).Tooltip(m.DeviceStatusHandBackAI())
						pressable(btn)
						btn.OnHover(func(in bool) { holdHovered.Set(in) })
						btn.OnClick(func() {
							holdHovered.Set(false)
							owner.setPluginDeviceHold(s.pluginID, s.deviceID, false)
						})
						btn.Children(func() {
							ui.Row().Style(
								style.Gap(4), style.Align(style.Center), style.NoShrink(true),
								style.Opacity(func() float32 {
									if holdHovered.Get() {
										return 0
									}
									return 1
								}),
							).Children(func() {
								styledIcon(iconLock, sz(12), style.Palette.Warning)
								smallText(m.DeviceStatusManualHold(), style.Palette.Warning, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
							})
							ui.Row().Style(
								style.Position(style.Absolute),
								style.Left(0), style.Right(0), style.Top(0), style.Bottom(0),
								style.Gap(4), style.Align(style.Center), style.Justify(style.Center),
								style.Opacity(func() float32 {
									if holdHovered.Get() {
										return 1
									}
									return 0
								}),
							).Children(func() {
								styledIcon(iconSparkles, sz(12), style.Palette.Accent)
								smallText(m.DeviceStatusHandBackAI(), style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
							})
						})
					case 2:
						// 默认显示「AI 控制中」，悬停原地切换为居中「结束」并保持占位等宽，
						// 既省掉独立按钮宽度，又避免鼠标停在右缘时因按钮缩窄触发反复进出抖动。
						aiHovered := ui.NewSignal(false)
						btn := ui.Box().Key("sb-end-ai").Style(
							style.Padding(2, 6),
							style.Radius(rSmall),
							style.NoShrink(true),
							style.Background(style.Transparent),
							style.Hover(style.Background(pal.wash)),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(m.DeviceStatusEndAI()).Tooltip(m.DeviceStatusEndAI())
						pressable(btn)
						btn.OnHover(func(in bool) { aiHovered.Set(in) })
						btn.OnClick(func() {
							aiHovered.Set(false)
							s.clearAIPointer()
							owner.sendSurfaceInput(s, plugin.SurfaceInput{Kind: "clear_cursor"})
							owner.reclaimPluginDevice(s.pluginID, s.deviceID)
							s.showReclaimTakeOverHint(owner)
							s.bumpState(owner)
						})
						btn.Children(func() {
							ui.Row().Style(
								style.Gap(4), style.Align(style.Center), style.NoShrink(true),
								style.Opacity(func() float32 {
									if aiHovered.Get() {
										return 0
									}
									return 1
								}),
							).Children(func() {
								styledIcon(iconSparkles, sz(12), style.Palette.Accent)
								smallText(m.DeviceStatusAIActive(), style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
							})
							ui.Row().Style(
								style.Position(style.Absolute),
								style.Left(0), style.Right(0), style.Top(0), style.Bottom(0),
								style.Gap(4), style.Align(style.Center), style.Justify(style.Center),
								style.Opacity(func() float32 {
									if aiHovered.Get() {
										return 1
									}
									return 0
								}),
							).Children(func() {
								styledIcon(iconClose, sz(12), style.Palette.Danger)
								smallText(m.DeviceStatusEndAI(), style.Palette.Danger, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
							})
						})
						surfaceStatusBarAction(m.DeviceStatusTakeOverAI(), "sb-take-over-ai", pal).OnClick(func() {
							owner.setPluginDeviceHold(s.pluginID, s.deviceID, true)
						})
					case 3:
						smallText(m.DeviceStatusAIReclaimed(), style.Palette.TextMuted, style.SingleLine(true), style.NoShrink(true))
						surfaceStatusBarAction(m.DeviceStatusTakeOverAI(), "sb-take-over-hint", pal).OnClick(func() {
							owner.setPluginDeviceHold(s.pluginID, s.deviceID, true)
						})
					}
				})
				switch {
				case s.busyMessage != "":
					smallText(errtext.Message(s.busyMessage), style.Palette.Text, style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
					if s.busyProgress >= 0 && s.busyProgress <= 1 {
						smallText(fmt.Sprintf("%d%%", int(math.Round(s.busyProgress*100))), style.Palette.TextMuted, style.FontFeatures("tnum"), style.NoShrink(true))
					}
					if s.canCancelBusy {
						surfaceStatusBarAction(m.CommonCancel(), "sb-cancel-busy", pal).OnClick(func() {
							owner.sendSurfaceInput(s, plugin.SurfaceInput{Kind: "cancel_busy"})
						})
					}
				case hasStatus:
					smallText(errtext.Message(s.status), style.Palette.Text, style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
				case s.disconnected:
					smallText(m.DeviceDisconnectedTitle(), style.Palette.Danger, style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
				case s.recording && s.recordElapsedSec > 0:
					smallText(fmt.Sprintf("%s %02d:%02d", m.DeviceRecord(), s.recordElapsedSec/60, s.recordElapsedSec%60), style.Palette.Danger, style.FontFeatures("tnum"), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
				case s.actionBanner != nil && s.actionBanner.Text != "":
					b := s.actionBanner
					fg := style.Palette.TextMuted
					if b.Tone == "warning" {
						fg = style.Palette.Warning
					} else if b.Tone == "info" {
						fg = style.Palette.Accent
					}
					smallText(errtext.Message(b.Text), fg, style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
					if b.ActionLabel != "" && (b.ToolKind != "" || b.ActionID != "") {
						surfaceStatusBarAction(errtext.Message(b.ActionLabel), "sb-banner-act", pal).OnClick(func() {
							if b.ToolKind != "" {
								owner.openPluginToolDialog(s, b.ToolKind)
							} else {
								owner.invokeSurfaceAction(s, b.ActionID)
							}
						})
					}
				default:
					label := m.DeviceStatusReady()
					if s.frameW > 0 && s.frameH > 0 {
						label = fmt.Sprintf("%dx%d", s.frameW, s.frameH)
					}
					mutedText(label, style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
				}

				if s.throttleActive {
					// 仅保留强调文字颜色不铺底色（悬停轻高亮），与底栏其余指标风格统一
					pill := ui.Row().Key("sb-throttle-off").Style(
						style.Padding(2, 6),
						style.Gap(4),
						style.Radius(rRow),
						style.Align(style.Center),
						style.Background(style.Transparent),
						style.Hover(style.Background(pal.wash)),
						style.NoShrink(true),
						hoverColorTransition,
					).Role(ui.RoleButton).Label(m.DeviceThrottleOff()).Tooltip(m.DeviceThrottleOff())
					pill.Children(func() {
						smallText(m.DeviceThrottleBadge(throttlePresetLabel(m, s.throttlePreset)), style.Palette.Accent, style.SingleLine(true))
						smallText("×", style.Palette.Accent, style.SingleLine(true))
					})
					pill.OnClick(func() {
						owner.invokeSurfaceActionWithPayload(s, "throttle", map[string]any{"action": "off"})
					})
				}
				if s.qualityFallback != "" {
					fbLabel := m.DeviceStatusSoftwareFallback()
					if s.qualityFallback == "video_settings_fallback_safe" {
						fbLabel = m.DeviceStatusQualityFallback()
					}
					smallText(fbLabel, style.Palette.Danger, style.NoShrink(true))
				}
				if !s.manualHold && !s.aiActive {
					holdBtn := ui.Row().Key("sb-hold-toggle").Style(
						style.Padding(2, 6),
						style.Gap(4),
						style.Radius(rRow),
						style.Align(style.Center),
						style.Shrink(0),
						style.Hover(style.Background(pal.wash)),
						hoverColorTransition,
					).Role(ui.RoleButton).Label(m.DeviceStatusTakeOverAI()).Tooltip(m.DeviceStatusTakeOverAI())
					pressable(holdBtn)
					holdBtn.OnClick(func() {
						owner.setPluginDeviceHold(s.pluginID, s.deviceID, true)
					})
					holdBtn.Children(func() {
						styledIcon(iconLock, sz(12), style.Palette.TextMuted)
						mutedText(m.DeviceStatusTakeOverAI(), style.SingleLine(true), style.NoShrink(true))
					})
				}

				if s.settingsNeedReconnect {
					surfaceStatusBarAction(m.DeviceStatusApplySettings(), "sb-apply-settings", pal).OnClick(func() {
						s.settingsNeedReconnect = false
						owner.reconnectPluginSurface(s)
					})
				}
			})

			// 右下角实时 FPS 格子（与 44px 右侧工具栏对齐，静止画面如实显示 0 fps）
			if hasRightRail {
				vline()
				fpsText := "—"
				if !s.disconnected && s.hasFPS {
					fpsText = fmt.Sprintf("%.0f", s.fps)
				}
				tip := fmt.Sprintf("%s FPS", fpsText)
				if s.frameW > 0 && s.frameH > 0 {
					tip = fmt.Sprintf("%dx%d · %s FPS · %s", s.frameW, s.frameH, fpsText, cmp.Or(s.encoderName, "H.264"))
				}
				ui.Box().Style(
					style.Width(deviceRightRailWidth()),
					style.Height(style.Fill),
					style.Align(style.Center),
					style.Justify(style.Center),
					style.NoShrink(true),
				).Tooltip(tip).Children(func() {
					mutedText(fpsText+"fps", style.FontFeatures("tnum"), style.SingleLine(true))
				})
			}
		})
	})
}

func (a *app) drawPluginRebootConfirmDialogFor(hostWin *mygo.Window) {
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool {
		return owner.pluginDev.rebootSess != nil && owner.pluginDialogBelongsTo(owner.pluginDev.rebootWin, hostWin)
	}, func() {
		owner.pluginDev.rebootSess = nil
		owner.pluginDev.rebootWin = nil
	})
	ui.Dialog(openSig, func(panel ui.Element) {
		sess := owner.pluginDev.rebootSess
		if sess == nil {
			return
		}
		m := L()
		innerW := responsiveDialogWidth(panel, sz(340))
		ui.Column().Style(style.Width(innerW), style.Gap(12)).Children(func() {
			titleText(m.DeviceRebootTitle(), fsTitle)
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				pressable(textButton(m.CommonCancel())).Key("reboot-cancel").OnClick(func() {
					owner.pluginDev.rebootSess = nil
					owner.pluginDev.rebootWin = nil
					owner.markDirty()
				})
				pressable(accentButton(m.DeviceRebootAction())).Key("reboot-confirm").OnClick(func() {
					target := sess
					owner.pluginDev.rebootSess = nil
					owner.pluginDev.rebootWin = nil
					owner.invokeSurfaceAction(target, "reboot")
					owner.markDirty()
				})
			})
		})
	})
}

// drawSurfaceOverlayMarks 在视频画布上绘制本地按压/双指反馈圆环与 Agent 模拟鼠标指针。
func (a *app) drawSurfaceOverlayMarks(s *pluginSurfaceSession) {
	t, pal := curPalette()
	toBox := func(box ui.Rect, px, py, fw, fh int) (float32, float32) {
		var ox, oy, sc float32
		if s.foldable {
			ox, oy, _, _, sc = surfaceFittedRectForFold(box, image.Pt(fw, fh), s.foldInner, cmp.Or(s.foldAxis, "vertical"))
		} else {
			ox, oy, _, _, sc = surfaceFittedRect(box, image.Pt(fw, fh), false)
		}
		if sc <= 0 {
			return 0, 0
		}
		return ox + float32(px)*sc, oy + float32(py)*sc
	}

	// 1. 本地触点/拖曳轨迹/双指反馈（按会话状态信号轻量刷新）
	ui.Dynamic(func() {
		s.trackState()
		box := s.screenRef.Bounds()
		if box.W <= 0 || box.H <= 0 || s.frameW <= 0 || s.frameH <= 0 {
			return
		}
		if s.touchFeedback && s.gesture.down {
			if s.gesture.mode == surfaceGestureSingle && len(s.gesture.trail) >= 2 {
				trail := s.gesture.trail[:len(s.gesture.trail)-1]
				for i, tp := range trail {
					tx, ty := toBox(box, tp.X, tp.Y, s.gesture.size.X, s.gesture.size.Y)
					ratio := float32(i+1) / float32(len(trail)+1)
					dr := 2.5 + ratio*2.5
					ui.Box().Key(fmt.Sprintf("tf-tr-%d", i)).Style(
						style.Position(style.Absolute),
						style.Left(tx-dr),
						style.Top(ty-dr),
						style.Width(dr*2),
						style.Height(dr*2),
						style.Radius(full(dr*2)),
						style.Background(pal.tint),
						style.BorderWidth(hairline),
						style.BorderColor(style.Palette.Accent),
					).IgnoreInput(true)
				}
			}
			pts := []image.Point{s.gesture.last}
			if s.gesture.mode != surfaceGestureSingle {
				pts = append(pts, mirrorSurfacePoint(s.gesture.last, s.gesture.size, s.gesture.mode))
			}
			longActive := s.gesture.mode == surfaceGestureSingle &&
				!s.gesture.startAt.IsZero() &&
				time.Since(s.gesture.startAt) >= 450*time.Millisecond &&
				s.gesture.maxDist <= 6
			var r float32 = 12
			var bw float32 = 2
			if longActive {
				r = 17
				bw = 2.5
			}
			for i, pt := range pts {
				lx, ly := toBox(box, pt.X, pt.Y, s.gesture.size.X, s.gesture.size.Y)
				ui.Box().Key(fmt.Sprintf("tf-pt-%d", i)).Style(
					style.Position(style.Absolute),
					style.Left(lx-r),
					style.Top(ly-r),
					style.Width(r*2),
					style.Height(r*2),
					style.Radius(full(r*2)),
					style.Background(pal.tint),
					style.BorderWidth(bw),
					style.BorderColor(style.Palette.Accent),
				).IgnoreInput(true)
			}
		}
	})

	// 2. Agent 模拟鼠标指针（参考 DroidMirror AutomationPointerView）：
	// 常驻合成层经 LivePose/LiveOpacity 60fps 驱动平滑滑移、点击按压回弹、波纹扩散、滑动拖拽与空闲半透明驻留。
	a.drawSurfaceAIPointerOverlay(s, t, pal, toBox)
}

func (a *app) drawSurfaceAIPointerOverlay(
	s *pluginSurfaceSession,
	t *ui.Theme,
	pal palette,
	toBox func(box ui.Rect, px, py, fw, fh int) (float32, float32),
) {
	glideAnim := ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut}
	fadeAnim := ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut, NonMotion: true}
	scaleAnim := ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut}
	rotAnim := ui.Animation{Duration: 320 * time.Millisecond, Ease: ui.EaseInOut}

	ptrX := ui.NewAnimated(0, glideAnim)
	ptrY := ui.NewAnimated(0, glideAnim)
	ptrScale := ui.NewAnimated(1, scaleAnim)
	ptrRotate := ui.NewAnimated(0, rotAnim)
	ptrOpacity := ui.NewAnimated(0, fadeAnim)

	ripX := ui.NewAnimated(0, ui.Animation{Duration: time.Millisecond})
	ripY := ui.NewAnimated(0, ui.Animation{Duration: time.Millisecond})
	ripScale := ui.NewAnimated(0.45, ui.Animation{Duration: 360 * time.Millisecond, Ease: ui.EaseOut})
	ripOpacity := ui.NewAnimated(0, ui.Animation{Duration: 360 * time.Millisecond, Ease: ui.EaseOut, NonMotion: true})

	var lastGen uint64
	hasPos := false
	applyCursor := func() {
		if !s.aiActive || s.aiCursor == nil {
			ptrOpacity.Animate(0, fadeAnim)
			ptrScale.Animate(1, scaleAnim)
			ptrRotate.Animate(0, rotAnim)
			hasPos = false
			return
		}
		box := s.screenRef.Bounds()
		if box.W <= 0 || box.H <= 0 {
			return
		}
		cur := s.aiCursor
		fw, fh := cur.Width, cur.Height
		if fw <= 0 || fh <= 0 {
			fw, fh = s.frameW, s.frameH
		}
		if fw <= 0 || fh <= 0 {
			return
		}
		x1, y1 := toBox(box, cur.X1, cur.Y1, fw, fh)

		// 仅状态切入 paused 驻留（未产生新动作）：光标柔和淡到 0.52 并摆正角度，停在原地等待下一次 AI 指令。
		if !s.aiCursorActive {
			if !hasPos {
				ptrX.Jump(x1)
				ptrY.Jump(y1)
				hasPos = true
			}
			ptrOpacity.Animate(0.52, ui.Animation{Duration: 240 * time.Millisecond, Ease: ui.EaseInOut, NonMotion: true})
			ptrScale.Animate(1, scaleAnim)
			ptrRotate.Animate(0, rotAnim)
			return
		}

		// 若同一动作重复触发 Watch（非新动作），避免重播点击动画。
		if lastGen == s.aiCursorGen && hasPos {
			return
		}
		lastGen = s.aiCursorGen

		if !hasPos {
			// 首次出现时从画布中心偏下柔和滑入目标点，符合视觉预期。
			ptrX.Jump(box.W * 0.5)
			ptrY.Jump(box.H * 0.55)
			hasPos = true
		}
		curX, curY := ptrX.Peek(), ptrY.Peek()
		dist := float32(math.Hypot(float64(x1-curX), float64(y1-curY)))
		glideDur := time.Duration(min(220, max(90, int(dist*0.42)))) * time.Millisecond

		ptrOpacity.Animate(1, fadeAnim)
		// 活跃态轻柔摆动（对齐 DroidMirror ±10° 呼吸感，幅度收敛到 ±8° 保持克制）。
		ptrRotate.Play([]ui.Keyframe{
			{At: 0, Value: ptrRotate.Peek()},
			{At: 220 * time.Millisecond, Value: 8, Ease: ui.EaseInOut},
			{At: 640 * time.Millisecond, Value: -8, Ease: ui.EaseInOut},
			{At: 1020 * time.Millisecond, Value: 0, Ease: ui.EaseInOut},
		})

		fireRipple := func(rx, ry float32, delay time.Duration) {
			ripX.Jump(rx)
			ripY.Jump(ry)
			ripScale.Play([]ui.Keyframe{
				{At: 0, Value: 0.45},
				{At: 380 * time.Millisecond, Value: 1.65, Ease: ui.EaseOut},
			}, ui.KeyframeOptions{Delay: delay})
			ripOpacity.Play([]ui.Keyframe{
				{At: 0, Value: 0.72},
				{At: 380 * time.Millisecond, Value: 0, Ease: ui.EaseOut},
			}, ui.KeyframeOptions{Delay: delay, NonMotion: true})
		}

		switch cur.Kind {
		case "swipe":
			x2, y2 := toBox(box, cur.X2, cur.Y2, fw, fh)
			dragDur := time.Duration(max(160, min(cur.DurationMs, 1500))) * time.Millisecond
			if cur.DurationMs <= 0 {
				dragDur = 280 * time.Millisecond
			}
			reachAt := min(glideDur, 130*time.Millisecond)
			holdEnd := reachAt + 40*time.Millisecond
			dragEnd := holdEnd + dragDur

			ptrX.Play([]ui.Keyframe{
				{At: 0, Value: curX},
				{At: reachAt, Value: x1, Ease: ui.EaseOut},
				{At: holdEnd, Value: x1, Ease: ui.Linear},
				{At: dragEnd, Value: x2, Ease: ui.Linear},
			})
			ptrY.Play([]ui.Keyframe{
				{At: 0, Value: curY},
				{At: reachAt, Value: y1, Ease: ui.EaseOut},
				{At: holdEnd, Value: y1, Ease: ui.Linear},
				{At: dragEnd, Value: y2, Ease: ui.Linear},
			})
			ptrScale.Play([]ui.Keyframe{
				{At: 0, Value: 1},
				{At: reachAt, Value: 1, Ease: ui.Linear},
				{At: holdEnd, Value: 0.88, Ease: ui.EaseOut},
				{At: dragEnd, Value: 0.88, Ease: ui.Linear},
				{At: dragEnd + 110*time.Millisecond, Value: 1, Ease: ui.EaseOut},
			})
			fireRipple(x1, y1, reachAt)

		case "press":
			holdDur := time.Duration(max(350, min(cur.DurationMs, 1500))) * time.Millisecond
			ptrX.Animate(x1, ui.Animation{Duration: glideDur, Ease: ui.EaseOut})
			ptrY.Animate(y1, ui.Animation{Duration: glideDur, Ease: ui.EaseOut})
			ptrScale.Play([]ui.Keyframe{
				{At: 0, Value: 1},
				{At: glideDur, Value: 1, Ease: ui.Linear},
				{At: glideDur + 70*time.Millisecond, Value: 0.84, Ease: ui.EaseOut},
				{At: glideDur + holdDur, Value: 0.84, Ease: ui.Linear},
				{At: glideDur + holdDur + 120*time.Millisecond, Value: 1, Ease: ui.EaseOut},
			})
			fireRipple(x1, y1, glideDur)

		case "double_tap":
			ptrX.Animate(x1, ui.Animation{Duration: glideDur, Ease: ui.EaseOut})
			ptrY.Animate(y1, ui.Animation{Duration: glideDur, Ease: ui.EaseOut})
			ptrScale.Play([]ui.Keyframe{
				{At: 0, Value: 1},
				{At: glideDur, Value: 1, Ease: ui.Linear},
				{At: glideDur + 55*time.Millisecond, Value: 0.86, Ease: ui.EaseOut},
				{At: glideDur + 120*time.Millisecond, Value: 1, Ease: ui.EaseOut},
				{At: glideDur + 185*time.Millisecond, Value: 0.86, Ease: ui.EaseOut},
				{At: glideDur + 260*time.Millisecond, Value: 1, Ease: ui.EaseOut},
			})
			fireRipple(x1, y1, glideDur)

		default: // "tap"
			ptrX.Animate(x1, ui.Animation{Duration: glideDur, Ease: ui.EaseOut})
			ptrY.Animate(y1, ui.Animation{Duration: glideDur, Ease: ui.EaseOut})
			ptrScale.Play([]ui.Keyframe{
				{At: 0, Value: 1},
				{At: glideDur, Value: 1, Ease: ui.Linear},
				{At: glideDur + 60*time.Millisecond, Value: 0.86, Ease: ui.EaseOut},
				{At: glideDur + 170*time.Millisecond, Value: 1, Ease: ui.EaseOut},
			})
			fireRipple(x1, y1, glideDur)
		}
	}

	// 若窗口拆出/停靠切换时 AI 已处于活跃态，挂载即同步当前位置。
	applyCursor()
	ui.Watch(s.ensureAICursorSig().Get, func(_, _ uint64) {
		applyCursor()
	})
	if ui.InWindow() {
		ui.Watch(ui.Current().Size().Get, func(_, _ ui.Size) {
			if s.aiActive && !s.aiCursorActive && s.aiCursor != nil {
				hasPos = false
				applyCursor()
			}
		})
	}

	// 点击波纹层（独立于指针箭头，避免按压缩放相互干扰）
	const ripSize float32 = 28
	ui.Box().Key("ai-ptr-ripple").Style(
		style.Position(style.Absolute),
		style.Left(-ripSize/2),
		style.Top(-ripSize/2),
		style.Width(ripSize),
		style.Height(ripSize),
		style.Radius(full(ripSize)),
		style.Background(pal.tint),
		style.BorderWidth(2),
		style.BorderColor(style.Palette.Accent),
		ui.LivePose(ui.AnimatedPose{X: ripX, Y: ripY, Scale: ripScale}),
		ui.LiveOpacity(ripOpacity),
	).IgnoreInput(true)

	// 模拟鼠标指针主体：底层强调色光晕 + 强调色填充箭头 + 白色描边（尖端对齐原点 (0,0)）
	const ptrSize float32 = 22
	glowColor := style.RGBA(t.Accent.R, t.Accent.G, t.Accent.B, 0.72)
	glowOuter := style.RGBA(t.Accent.R, t.Accent.G, t.Accent.B, 0.42)
	ui.Box().Key("ai-ptr-root").Style(
		style.Position(style.Absolute),
		style.Left(-4),
		style.Top(-4),
		style.Width(ptrSize),
		style.Height(ptrSize),
		ui.LivePose(ui.AnimatedPose{X: ptrX, Y: ptrY, Scale: ptrScale, Rotate: ptrRotate}),
		ui.LiveOpacity(ptrOpacity),
	).IgnoreInput(true).Children(func() {
		elevAIPointerGlow(ui.Box().Key("ai-ptr-glow").Style(
			style.Position(style.Absolute),
			style.Left(5),
			style.Top(5),
			style.Width(10),
			style.Height(10),
			style.Radius(full(10)),
			style.Background(glowOuter),
		), glowColor, glowOuter).IgnoreInput(true)
		ui.Icon(iconAIPointerFill).Key("ai-ptr-fill").Style(
			style.Position(style.Absolute),
			style.Left(0),
			style.Top(0),
			style.FontSize(ptrSize),
			style.TextColor(style.Palette.Accent),
			ui.LiveOpacity(0.88),
		).IgnoreInput(true)
		ui.Icon(iconAIPointerOutline).Key("ai-ptr-stroke").Style(
			style.Position(style.Absolute),
			style.Left(0),
			style.Top(0),
			style.FontSize(ptrSize),
			style.TextColor(white),
		).IgnoreInput(true)
	})
}

func (a *app) invokeSurfaceActionWithPayload(s *pluginSurfaceSession, actionID string, payload any) {
	a.invokeSurfaceActionTimeout(s, actionID, payload, 15*time.Second)
}

func (a *app) invokeSurfaceActionTimeout(s *pluginSurfaceSession, actionID string, payload any, timeout time.Duration) {
	if s == nil {
		return
	}
	owner := a.windowOwner()
	switch actionID {
	case "back", "home", "recent", "notifications", "control_center", "lock", "power", "rotate", "wake", "shake":
		if s.aiActive {
			s.clearAIPointer()
			owner.sendSurfaceInput(s, plugin.SurfaceInput{Kind: "clear_cursor"})
			owner.reclaimPluginDevice(s.pluginID, s.deviceID)
			s.bumpState(owner)
		}
	}
	s.mu.Lock()
	sid := s.sessionID
	pid := s.pluginID
	s.mu.Unlock()
	if sid == "" {
		return
	}
	var rawPayload json.RawMessage
	if payload != nil {
		rawPayload, _ = json.Marshal(payload)
	}
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		var raw json.RawMessage
		err := c.Call(ctx, "plugin.surfaceAction", map[string]any{
			"pluginId":  pid,
			"sessionId": sid,
			"actionId":  actionID,
			"payload":   rawPayload,
		}, &raw)
		owner.runOnMainQuiet(func() {
			if err != nil {
				s.setStatus(errtext.Text(err))
				s.bumpState(owner)
				return
			}
			var toggleRes struct {
				Audio      *bool `json:"audio"`
				Recording  *bool `json:"recording"`
				DisplayOff *bool `json:"displayOff"`
			}
			if json.Unmarshal(raw, &toggleRes) == nil {
				if toggleRes.Audio != nil {
					s.audioOn = *toggleRes.Audio
					s.syncAudioSignals()
				}
				if toggleRes.Recording != nil {
					s.recording = *toggleRes.Recording
				}
				if toggleRes.DisplayOff != nil {
					s.displayOff = *toggleRes.DisplayOff
				}
			}
			var capRes plugin.CaptureResult
			if json.Unmarshal(raw, &capRes) == nil && capRes.Path != "" && (capRes.Kind == "screenshot" || capRes.Kind == "recording") {
				if capRes.Kind == "recording" {
					s.recording = false
				}
				owner.showPluginCapturePreview(s, capRes)
			}
			s.bumpState(owner)
		})
	}()
}

// surfaceControlKeyName 仅映射非字符控制/导航键（以及含 Ctrl/Alt 修饰键时的快捷键），
// 普通文字、Shift 符号与中文 IME 均交给 ui.TextClient.InsertText 处理。
func surfaceControlKeyName(ev ui.KeyEvent) string {
	switch ev.Key {
	case ui.KeyEnter:
		return "enter"
	case ui.KeyEscape:
		return "escape"
	case ui.KeyBackspace:
		return "backspace"
	case ui.KeyDelete:
		return "delete"
	case ui.KeyTab:
		return "tab"
	case ui.KeyUp:
		return "up"
	case ui.KeyDown:
		return "down"
	case ui.KeyLeft:
		return "left"
	case ui.KeyRight:
		return "right"
	case ui.KeyHome:
		return "home"
	case ui.KeyEnd:
		return "end"
	case ui.KeyPageUp:
		return "pageup"
	case ui.KeyPageDown:
		return "pagedown"
	}
	if ev.Mods&(ui.Ctrl|ui.Alt) != 0 {
		if ev.Key >= ui.KeyA && ev.Key <= ui.KeyZ {
			return string(rune('a' + (ev.Key - ui.KeyA)))
		}
		if ev.Key >= ui.Key0 && ev.Key <= ui.Key9 {
			return string(rune('0' + (ev.Key - ui.Key0)))
		}
	}
	return ""
}

func isAPKFileList(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		lower := strings.ToLower(p)
		if !strings.HasSuffix(lower, ".apk") && !strings.HasSuffix(lower, ".apks") && !strings.HasSuffix(lower, ".apkm") && !strings.HasSuffix(lower, ".xapk") {
			return false
		}
	}
	return true
}
