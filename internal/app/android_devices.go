package app

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/androidassets"
	"posse/internal/androidmirror"
	"posse/internal/errtext"
	"posse/locales"
)

type androidDeviceState struct {
	started     bool
	unavailable bool
	refreshing  bool
	devices     []androidmirror.Device
	err         error
	popOpen     bool
	wireless    *androidWirelessForm
}

type androidWirelessForm struct {
	win        *mygo.Window
	pair       bool
	addr       string
	code       string
	busy       bool
	err        string
	notice     string
	focusField bool
}

func (a *app) androidDevices() *androidDeviceState {
	return &a.windowOwner().androidDev
}

func (a *app) hasReadyAndroidDevice() bool {
	for _, d := range a.androidDevices().devices {
		if d.Ready() {
			return true
		}
	}
	return false
}

func (a *app) findTrackedAndroidDevice(id string) (androidmirror.Device, bool) {
	if id == "" {
		return androidmirror.Device{}, false
	}
	for _, d := range a.androidDevices().devices {
		if d.ID == id {
			return d, true
		}
	}
	return androidmirror.Device{}, false
}

func (a *app) isAndroidMirrorBoundTo(termID string) bool {
	return a.findAndroidStreamByTerminal(termID) != nil
}

// startAndroidDeviceWatch 在本机窗口启动一条轻量 adb host:track-devices-l 长连接，
// 零轮询感知插拔、无线连接和授权变化；窗口退出时随 windowContext 自动停止。
func (a *app) startAndroidDeviceWatch() {
	owner := a.windowOwner()
	if owner.androidDev.started {
		return
	}
	owner.androidDev.started = true
	ctx := owner.windowContext()
	owner.androidStreams.Go(func() {
		adb, server, err := androidassets.Paths()
		if err != nil {
			owner.update(func() {
				owner.androidDev.unavailable = true
			})
			return
		}
		client := androidmirror.Client{ADBPath: adb, ServerPath: server}
		backoff := time.Second
		const maxBackoff = 5 * time.Second
		lastErrText := ""
		for ctx.Err() == nil {
			received := false
			err := client.TrackDevices(ctx, func(devices []androidmirror.Device) {
				received = true
				lastErrText = ""
				owner.update(func() {
					owner.applyAndroidDevices(devices, nil)
				})
			})
			if ctx.Err() != nil {
				return
			}
			if received {
				backoff = time.Second
			}
			// 瞬时断线（如外部 adb server 重启）先清空旧列表并静默重连，不兼容桥接等确定性错误直接保留供查看。
			reportErr := err
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
				reportErr = nil
			}
			errText := ""
			if reportErr != nil {
				errText = reportErr.Error()
			}
			if received || errText != lastErrText {
				lastErrText = errText
				owner.update(func() {
					owner.applyAndroidDevices(nil, reportErr)
				})
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, maxBackoff)
		}
	})
}

func (a *app) refreshAndroidDevices() {
	owner := a.windowOwner()
	st := &owner.androidDev
	if st.refreshing || st.unavailable {
		return
	}
	st.refreshing = true
	ctx := owner.windowContext()
	owner.androidStreams.Go(func() {
		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		adb, server, err := androidassets.Paths()
		var devices []androidmirror.Device
		if err == nil {
			devices, err = (androidmirror.Client{ADBPath: adb, ServerPath: server}).Devices(reqCtx)
		}
		owner.update(func() {
			st.refreshing = false
			if reqCtx.Err() != nil && ctx.Err() != nil {
				return
			}
			if err != nil {
				st.err = err
				return
			}
			owner.applyAndroidDevices(devices, nil)
		})
	})
}

func sortAndroidDevices(in []androidmirror.Device) []androidmirror.Device {
	out := slices.Clone(in)
	rank := func(d androidmirror.Device) int {
		switch {
		case d.Ready():
			return 0
		case d.Unauthorized():
			return 1
		case d.Offline():
			return 2
		default:
			return 3
		}
	}
	slices.SortStableFunc(out, func(a, b androidmirror.Device) int {
		if r := cmp.Compare(rank(a), rank(b)); r != 0 {
			return r
		}
		if n := cmp.Compare(a.DisplayName(), b.DisplayName()); n != 0 {
			return n
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func readyAndroidDevices(in []androidmirror.Device) []androidmirror.Device {
	var out []androidmirror.Device
	for _, d := range in {
		if d.Ready() {
			out = append(out, d)
		}
	}
	return out
}

func (a *app) applyAndroidDevices(devices []androidmirror.Device, err error) {
	owner := a.windowOwner()
	st := &owner.androidDev
	wasReady := make(map[string]bool, len(st.devices))
	for _, d := range st.devices {
		if d.Ready() {
			wasReady[d.ID] = true
		}
	}
	sorted := sortAndroidDevices(devices)
	st.devices = sorted
	st.err = err

	var newlyReady []androidmirror.Device
	for _, d := range sorted {
		if d.Ready() && !wasReady[d.ID] {
			newlyReady = append(newlyReady, d)
		}
	}
	owner.reconcileAndroidMirror(sorted, newlyReady)
	owner.invalidateAndroidWindows()
}

// reconcileAndroidMirror 在设备热插拔或手机点按「允许 USB 调试」后自动恢复已打开的停靠栏与独立设备窗，
// 并实时刷新多设备选择列表。仅在设备新转为就绪时触发重连，避免编码失败时死循环重试。
func (a *app) reconcileAndroidMirror(devices, newlyReady []androidmirror.Device) {
	owner := a.windowOwner()
	ready := readyAndroidDevices(devices)
	for _, s := range owner.allAndroidStreams() {
		if s == nil || !s.streamCurrent(owner) || (!s.detached() && owner.remoteHost()) {
			continue
		}
		// 多设备选择界面：列表随插拔实时更新；只剩一台就绪设备时直接选中；全拔出时重启切入无设备状态避免永久卡死。
		if !s.ready && s.err == nil && s.choosing {
			s.devices = ready
			if len(ready) == 0 {
				s.choosing = false
				if owner.win != nil {
					owner.restartAndroidStream(s, "", s.control && s.streamCanWrite())
				} else {
					s.err = errAndroidNoDevice
					if s.cancel != nil {
						s.cancel()
					}
				}
				continue
			}
			if len(ready) == 1 {
				select {
				case s.choices <- ready[0].ID:
					s.devices = nil
					s.choosing = false
				default:
				}
			}
			continue
		}
		if s.ready || s.err == nil || len(newlyReady) == 0 {
			continue
		}
		target := s.deviceID
		if target != "" {
			if slices.ContainsFunc(newlyReady, func(d androidmirror.Device) bool { return d.ID == target }) {
				if owner.win != nil {
					owner.restartAndroidStream(s, target, s.control && s.streamCanWrite())
				}
			}
			continue
		}
		if !isAndroidAutoReconnectErr(s.err) {
			continue
		}
		if owner.win != nil {
			id := ""
			if len(ready) == 1 {
				id = ready[0].ID
			}
			owner.restartAndroidStream(s, id, s.control && s.streamCanWrite())
		}
	}
}

func (a *app) targetAndroidWorkspace() *workspace {
	if w := a.workspace(a.selected); w != nil {
		return w
	}
	if w := a.workspace(a.state.Selected); w != nil {
		return w
	}
	if len(a.workspaces) > 0 {
		return &a.workspaces[0]
	}
	return nil
}

func (a *app) activeTerminalInPane(w *workspace, pane int) string {
	if w == nil || pane < 0 || pane >= len(a.cols) {
		return ""
	}
	for _, t := range w.Terminals {
		if t.ID == a.cols[pane].active && a.isOpenTab(t) {
			return t.ID
		}
	}
	return ""
}

// androidChip 画在底部状态栏右侧（紧挨主机/内存/防休眠），仅本机模式显示：
// 检测到设备时显示机型或台数（待授权带琥珀提示点），无设备时仅留紧凑手机图标作为无线配对弱入口。
func (a *app) androidChip(c *ui.Context, w *workspace) {
	if a.remoteHost() || a.remoteOffline() {
		return
	}
	st := a.androidDevices()
	if (!st.started || st.unavailable) && len(st.devices) == 0 && st.err == nil {
		return
	}
	t, pal, m := c.Theme(), colors(c.Theme()), L(c)
	total := len(st.devices)
	unauth := 0
	for _, d := range st.devices {
		if d.Unauthorized() {
			unauth++
		}
	}
	mirroring := false
	for _, s := range a.allAndroidStreams() {
		if s.ready && s.deviceID != "" {
			mirroring = true
			break
		}
	}

	iconColor := t.TextMuted
	textColor := t.TextMuted
	switch {
	case st.err != nil && total == 0:
		iconColor = t.Danger
	case mirroring:
		iconColor = t.Accent
		textColor = t.Text
	case unauth > 0:
		iconColor = pal.honey
		textColor = t.Text
	case total == 0:
		iconColor = pal.faint
	}

	tip := m.AndroidChipOpenTip()
	switch {
	case total == 0:
		tip = m.AndroidChipNoneTip()
	case unauth > 0:
		tip = m.AndroidChipAuthTip()
	}

	b := ui.Row(c.Key("android-chip")).Height(sz(24)).Padding(0, chipPad).Gap(6).Radius(rRow).AlignItems(ui.Center).
		Shrink(0).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	bg := ui.Transparent
	if st.popOpen || b.Hovered() {
		bg = pal.wash
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Icon(c, iconPhone).FontSize(fsBody).TextColor(iconColor).Shrink(0)
		switch {
		case total == 1:
			ui.Text(c, st.devices[0].DisplayName()).FontSize(fsSmall).TextColor(textColor).SingleLine().Ellipsis("…").MaxWidth(hostChipNameMax())
		case total > 1:
			ui.Text(c, m.AndroidChipCount(total)).FontSize(fsSmall).FontFeatures("tnum").TextColor(textColor).SingleLine()
		}
		if unauth > 0 {
			ui.Box(c).Size(6, 6).Radius(full(6)).Background(pal.honey).Shrink(0)
		}
	})
	if b.Clicked() {
		st.popOpen = !st.popOpen
		if st.popOpen && st.err != nil && st.started && !st.unavailable {
			a.refreshAndroidDevices()
		}
	}
	ui.Popover(c, b, &st.popOpen, func() {
		a.androidDevicesPanel(c, w)
	})
}

func androidTransportLabel(m locales.Messages, d androidmirror.Device) string {
	switch d.Transport {
	case androidmirror.TransportWiFi:
		return m.AndroidTransportWiFi()
	case androidmirror.TransportEmulator:
		return m.AndroidTransportEmulator()
	default:
		return m.AndroidTransportUSB()
	}
}

func (a *app) androidDevicesPanel(c *ui.Context, w *workspace) {
	t, pal, m := c.Theme(), colors(c.Theme()), L(c)
	st := a.androidDevices()

	ui.Column(c).Width(androidDevicePanelWidth()).Gap(8).Padding(8, 8, 6, 8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			titleText(c, m.AndroidDevicesTitle(), fsTitle).Grow(1)
			refresh := iconButtonSized(c.Key("android-refresh"), iconRefresh, m.AndroidDevicesRefresh(), compactBox(), smallIcon()).Disabled(st.refreshing)
			if refresh.Clicked() && !st.refreshing {
				a.refreshAndroidDevices()
			}
		})

		switch {
		case st.err != nil && len(st.devices) == 0:
			ui.Text(c, errtext.Text(st.err)).FontSize(fsSmall).TextColor(t.Danger).Wrap()
		case len(st.devices) == 0:
			ui.Column(c).Padding(4, 2).Gap(4).Children(func() {
				ui.Text(c, m.AndroidDevicesEmpty()).FontSize(fsBody).TextColor(t.TextMuted)
				ui.Text(c, m.AndroidDevicesEmptyHint()).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5).Wrap()
			})
		default:
			ui.Column(c).Gap(2).Children(func() {
				for _, d := range st.devices {
					stream := a.findAndroidStreamByDevice(d.ID)
					active := stream != nil && stream.ready
					row := ui.Row(c.Key("dev-"+d.ID)).FillWidth().Padding(6, 8).Gap(8).Radius(rRow).AlignItems(ui.Center).
						Role(ui.RoleButton).Label(d.DisplayName()).Tooltip(d.ID)
					bg := ui.Transparent
					if active {
						bg = pal.tint
					} else if row.Hovered() {
						bg = pal.wash
					}
					row.Background(row.AnimateColor("bg", bg, hover))

					disconnected := false
					row.Children(func() {
						dotColor := pal.faint
						switch {
						case d.Ready():
							dotColor = pal.sage
						case d.Unauthorized():
							dotColor = pal.honey
						}
						ui.Box(c).Size(6, 6).Radius(full(6)).Background(dotColor).Shrink(0)
						ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Text(c, d.DisplayName()).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Ellipsis("…").Shrink(1).MinWidth(0)
								ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(pal.fill).AlignItems(ui.Center).Shrink(0).Children(func() {
									if d.Wireless() {
										ui.Icon(c, iconWifi).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
									}
									ui.Text(c, androidTransportLabel(m, d)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
								})
							})
							stateText := d.State
							stateColor := t.TextMuted
							switch {
							case active && stream.detached():
								stateText = m.AndroidStateWindow()
								stateColor = t.Accent
							case active:
								stateText = m.AndroidStateMirroring()
								stateColor = t.Accent
							case d.Ready():
								stateText = m.AndroidStateReady()
							case d.Unauthorized():
								stateText = m.AndroidStateUnauthorized()
								stateColor = pal.honey
							case d.Offline():
								stateText = m.AndroidStateOffline()
								stateColor = pal.faint
							}
							ui.Text(c, stateText).FontSize(fsSmall).TextColor(stateColor).SingleLine().Ellipsis("…")
						})
						if d.Wireless() {
							disc := iconButtonSized(c.Key("disc-"+d.ID), iconClose, m.AndroidWirelessDisconnect(), compactBox(), smallIcon())
							if disc.Clicked() {
								disconnected = true
								a.disconnectAndroidWireless(d.ID)
							}
						}
					})
					if row.Clicked() && !disconnected {
						st.popOpen = false
						wsID, termID := "", ""
						if w != nil {
							wsID = w.ID
							termID = a.activeTerminalInPane(w, a.pane)
						}
						// 全局状态栏点击已打开设备仅聚焦/重试，不强行中断并改绑其他会话的 Agent。
						a.openAndroidDeviceMode(d.ID, wsID, termID, false)
					}
				}
			})
		}

		hline(c)
		wireBtn := ui.Row(c.Key("android-wireless-open")).FillWidth().Padding(6, 8).Gap(8).Radius(rRow).AlignItems(ui.Center).
			Role(ui.RoleButton).Label(m.AndroidWirelessAction())
		wbg := ui.Transparent
		if wireBtn.Hovered() {
			wbg = pal.wash
		}
		wireBtn.Background(wireBtn.AnimateColor("bg", wbg, hover)).Children(func() {
			ui.Icon(c, iconWifi).FontSize(fsBody).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, m.AndroidWirelessAction()).FontSize(fsBody).SingleLine()
		})
		if wireBtn.Clicked() {
			st.popOpen = false
			a.openAndroidWirelessDialogFor(a.windowOwner().win)
		}
	})
}

func (a *app) openAndroidWirelessDialog() {
	a.openAndroidWirelessDialogFor(a.windowOwner().win)
}

func (a *app) openAndroidWirelessDialogFor(win *mygo.Window) {
	st := a.androidDevices()
	st.wireless = &androidWirelessForm{win: win, focusField: true}
}

func (a *app) disconnectAndroidWireless(serial string) {
	owner := a.windowOwner()
	ctx := owner.windowContext()
	owner.androidStreams.Go(func() {
		reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		adb, server, err := androidassets.Paths()
		if err == nil {
			err = (androidmirror.Client{ADBPath: adb, ServerPath: server}).Disconnect(reqCtx, serial)
		}
		owner.update(func() {
			if err != nil {
				a.err = errtext.Text(err)
			}
			owner.refreshAndroidDevices()
		})
	})
}

func (a *app) submitAndroidWireless(f *androidWirelessForm) {
	if f.busy {
		return
	}
	pair := f.pair
	addr := strings.TrimSpace(f.addr)
	code := strings.TrimSpace(f.code)
	if addr == "" || (pair && code == "") {
		return
	}
	f.busy = true
	f.err = ""
	f.notice = ""
	owner := a.windowOwner()
	ctx := owner.windowContext()
	m := appL()
	owner.androidStreams.Go(func() {
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		adb, server, err := androidassets.Paths()
		if err == nil {
			client := androidmirror.Client{ADBPath: adb, ServerPath: server}
			if pair {
				err = client.Pair(reqCtx, addr, code)
			} else {
				err = client.Connect(reqCtx, addr)
			}
		}
		owner.update(func() {
			cur := owner.androidDev.wireless
			if cur != f {
				return
			}
			f.busy = false
			if err != nil {
				f.err = errtext.Text(err)
				owner.invalidateAndroidWindows()
				return
			}
			owner.refreshAndroidDevices()
			if pair {
				f.pair = false
				f.code = ""
				if host, _, splitErr := net.SplitHostPort(addr); splitErr == nil && host != "" {
					if strings.Contains(host, ":") {
						f.addr = "[" + host + "]:"
					} else {
						f.addr = host + ":"
					}
				}
				f.notice = m.AndroidWirelessPairedHint()
				f.focusField = true
				owner.invalidateAndroidWindows()
				return
			}
			owner.androidDev.wireless = nil
			targetID := androidmirror.NormalizeWirelessAddress(addr)
			// 连接成功后，优先复用同设备或报错/空占位面板，不误抢正在连接其他设备的流。
			for _, s := range owner.allAndroidStreams() {
				if s.deviceID == targetID || s.err != nil || s.deviceID == "" {
					owner.restartAndroidStream(s, targetID, s.streamCanWrite())
					break
				}
			}
			owner.invalidateAndroidWindows()
		})
	})
}

func (a *app) androidWirelessDialog(c *ui.Context) {
	a.androidWirelessDialogFor(c, a.windowOwner().win)
}

func (a *app) androidWirelessDialogFor(c *ui.Context, win *mygo.Window) {
	if a.remoteHost() && win == a.windowOwner().win {
		return
	}
	st := a.androidDevices()
	f := st.wireless
	if f == nil || (f.win != nil && win != nil && f.win != win) {
		return
	}
	t, pal, m := c.Theme(), colors(c.Theme()), L(c)
	open := true
	ui.Modal(c.Key("android-wireless-dialog"), &open, func() {
		ui.Column(c).Width(hostDialogWidth()).Gap(pageGap).Children(func() {
			titleText(c, m.AndroidWirelessTitle(), fsTitle)
			// 模式切换：连接设备 / 配对新设备
			ui.Row(c).FillWidth().Padding(2).Gap(2).Radius(rControl).Background(pal.fill).Children(func() {
				seg := func(key, label string, active bool) bool {
					btn := ui.Box(c.Key(key)).Grow(1).Padding(6, 8).Radius(rRow).Center().
						Role(ui.RoleButton).Label(label)
					if active {
						btn.Background(pal.card)
					} else if btn.Hovered() {
						btn.Background(pal.wash)
					}
					fg := t.TextMuted
					if active {
						fg = t.Text
					}
					btn.Children(func() {
						ui.Text(c, label).FontSize(fsBody).TextColor(fg).SingleLine()
					})
					return btn.Clicked()
				}
				if seg("wireless-connect", m.AndroidWirelessTabConnect(), !f.pair) && f.pair && !f.busy {
					f.pair = false
					f.err = ""
					f.focusField = true
				}
				if seg("wireless-pair", m.AndroidWirelessTabPair(), f.pair) && !f.pair && !f.busy {
					f.pair = true
					f.err = ""
					f.notice = ""
					f.focusField = true
				}
			})

			submit := false
			if f.pair {
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.AndroidWirelessPairAddr()).FontSize(fsSmall).TextColor(t.TextMuted)
					in := fieldInput(c.Key("wireless-pair-addr"), &f.addr, "192.168.1.10:37123").Disabled(f.busy)
					if f.focusField {
						in.Focus()
						f.focusField = false
					}
					if in.Submitted() {
						submit = true
					}
				})
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.AndroidWirelessPairCode()).FontSize(fsSmall).TextColor(t.TextMuted)
					codeIn := fieldInput(c.Key("wireless-pair-code"), &f.code, "123456").Disabled(f.busy)
					if codeIn.Submitted() {
						submit = true
					}
				})
				ui.Text(c, m.AndroidWirelessPairHint()).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5).Wrap()
			} else {
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.AndroidWirelessAddr()).FontSize(fsSmall).TextColor(t.TextMuted)
					in := fieldInput(c.Key("wireless-connect-addr"), &f.addr, "192.168.1.10:5555").Disabled(f.busy)
					if f.focusField {
						in.Focus()
						f.focusField = false
					}
					if in.Submitted() {
						submit = true
					}
				})
				ui.Text(c, m.AndroidWirelessConnectHint()).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5).Wrap()
			}

			if f.notice != "" {
				ui.Box(c).FillWidth().Padding(8, 12).Radius(rControl).Background(soft(t, pal.sage)).Children(func() {
					ui.Text(c, f.notice).FontSize(fsSmall).TextColor(t.Text).LineHeight(1.5).Wrap()
				})
			}
			if f.err != "" {
				ui.Text(c, f.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
			}

			canSubmit := !f.busy && strings.TrimSpace(f.addr) != "" && (!f.pair || strings.TrimSpace(f.code) != "")
			btnLabel := m.AndroidWirelessConnectBtn()
			if f.pair {
				btnLabel = m.AndroidWirelessPairBtn()
			}
			if f.busy {
				if f.pair {
					btnLabel = m.AndroidWirelessPairing()
				} else {
					btnLabel = m.AndroidWirelessConnecting()
				}
			}
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spacer(c)
				if textButton(c.Key("wireless-cancel"), m.CommonCancel()).Disabled(f.busy).Clicked() {
					open = false
				}
				okBtn := accentButton(c.Key("wireless-submit"), btnLabel).Disabled(!canSubmit)
				if (submit || okBtn.Clicked()) && canSubmit {
					a.submitAndroidWireless(f)
				}
			})
		})
	})
	if !open && !f.busy {
		st.wireless = nil
	}
}
