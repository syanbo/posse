package app

import (
	"cmp"
	"context"
	"encoding/json"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/plugin"
)

type pluginWirelessDialog struct {
	pair   bool
	addr   string
	code   string
	busy   bool
	err    string
	notice string
}

type deviceFileEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
}

type deviceProxyInfo struct {
	Host   string `json:"host"`
	Port   string `json:"port"`
	Bypass string `json:"bypass"`
	PAC    bool   `json:"pac"`
}

type deviceAppEntry struct {
	Name     string `json:"name"`
	Package  string `json:"package"`
	Activity string `json:"activity"`
	System   bool   `json:"system"`
}

type pluginToolState struct {
	pluginID   string
	deviceID   string
	deviceName string
	kind       string // "prefs", "files", "proxy", "hotspot", "apps"
	sess       *pluginSurfaceSession
	loading    bool
	busy       bool
	err        string
	notice     string

	// prefs
	maxSize     int
	fps         int
	bitrateMbps float64

	// files
	dir     string
	entries []deviceFileEntry

	// proxy
	ssid       string
	proxyHost  string
	proxyPort  string
	proxyByps  string
	macProxies []deviceProxyInfo

	// hotspot
	hsSSID     string
	hsPass     string
	hsSecurity string
	hsBand     string
	hsEnabled  bool

	// apps
	appQuery string
	apps     []deviceAppEntry
}

func (a *app) hasAndroidPlugin() bool {
	owner := a.windowOwner()
	for _, p := range owner.plugins.plugins {
		if p.Active() && p.Manifest.ID == plugin.OfficialAndroid {
			return true
		}
	}
	return false
}

func (a *app) openPluginWirelessDialog() {
	owner := a.windowOwner()
	owner.pluginDev.popOpen = false
	owner.pluginDev.wireless = &pluginWirelessDialog{}
	if owner.win != nil {
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		owner.win.Invalidate()
	}
}

func (a *app) submitPluginWireless() {
	owner := a.windowOwner()
	dlg := owner.pluginDev.wireless
	if dlg == nil || dlg.busy {
		return
	}
	addr := strings.TrimSpace(dlg.addr)
	code := strings.TrimSpace(dlg.code)
	if addr == "" {
		return
	}
	dlg.busy = true
	dlg.err = ""
	dlg.notice = ""
	method := "device.connect"
	payloadMap := map[string]string{"addr": addr}
	if dlg.pair {
		method = "device.pair"
		payloadMap["code"] = code
	}
	payload, _ := json.Marshal(payloadMap)
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err := c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": plugin.OfficialAndroid,
			"method":   method,
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
			if owner.pluginDev.wireless != dlg {
				return
			}
			dlg.busy = false
			if err != nil {
				dlg.err = errtext.Text(err)
				return
			}
			if dlg.pair {
				dlg.pair = false
				dlg.code = ""
				dlg.notice = addr
				return
			}
			owner.pluginDev.wireless = nil
			owner.refreshPluginDevices()
		})
	}()
}

func (a *app) disconnectWirelessDevice(dev plugin.DeviceInfo) {
	owner := a.windowOwner()
	payload, _ := json.Marshal(map[string]string{"addr": dev.ID})
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": dev.PluginID,
			"method":   "device.disconnect",
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
			owner.refreshPluginDevices()
		})
	}()
}

func (a *app) openPluginToolDialog(s *pluginSurfaceSession, kind string) {
	owner := a.windowOwner()
	ts := &pluginToolState{
		pluginID:    s.pluginID,
		deviceID:    s.deviceID,
		deviceName:  s.deviceName,
		kind:        kind,
		sess:        s,
		dir:         "/sdcard",
		maxSize:     1280,
		fps:         60,
		bitrateMbps: 8,
	}
	owner.pluginDev.tool = ts
	owner.reloadPluginTool(ts)
	if owner.win != nil {
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		owner.win.Invalidate()
	}
}

func (a *app) callDeviceTool(ts *pluginToolState, action string, data any, onDone func(json.RawMessage, error)) {
	owner := a.windowOwner()
	var rawData json.RawMessage
	if data != nil {
		rawData, _ = json.Marshal(data)
	}
	payload, _ := json.Marshal(map[string]any{
		"deviceId": ts.deviceID,
		"tool":     ts.kind,
		"action":   action,
		"data":     rawData,
	})
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var res json.RawMessage
		err := c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": ts.pluginID,
			"method":   "device.tool",
			"payload":  json.RawMessage(payload),
		}, &res)
		owner.runOnMain(func() {
			if owner.pluginDev.tool != ts {
				return
			}
			onDone(res, err)
		})
	}()
}

func (a *app) reloadPluginTool(ts *pluginToolState) {
	if ts == nil {
		return
	}
	ts.loading = true
	ts.err = ""
	switch ts.kind {
	case "prefs":
		a.callDeviceTool(ts, "get", nil, func(raw json.RawMessage, err error) {
			ts.loading = false
			if err != nil {
				ts.err = errtext.Text(err)
				return
			}
			var r struct {
				MaxSize     int     `json:"maxSize"`
				FPS         int     `json:"fps"`
				BitrateMbps float64 `json:"bitrateMbps"`
			}
			if json.Unmarshal(raw, &r) == nil {
				if r.MaxSize > 0 {
					ts.maxSize = r.MaxSize
				}
				if r.FPS > 0 {
					ts.fps = r.FPS
				}
				if r.BitrateMbps > 0 {
					ts.bitrateMbps = r.BitrateMbps
				}
			}
		})
	case "files":
		a.callDeviceTool(ts, "list", map[string]string{"dir": ts.dir}, func(raw json.RawMessage, err error) {
			ts.loading = false
			if err != nil {
				ts.err = errtext.Text(err)
				return
			}
			var r struct {
				Dir     string            `json:"dir"`
				Entries []deviceFileEntry `json:"entries"`
			}
			if json.Unmarshal(raw, &r) == nil {
				if r.Dir != "" {
					ts.dir = r.Dir
				}
				ts.entries = r.Entries
			}
		})
	case "proxy":
		a.callDeviceTool(ts, "get", nil, func(raw json.RawMessage, err error) {
			ts.loading = false
			if err != nil {
				ts.err = errtext.Text(err)
				return
			}
			var r struct {
				Proxy struct {
					deviceProxyInfo
					SSID string `json:"ssid"`
				} `json:"proxy"`
				MacProxies []deviceProxyInfo `json:"macProxies"`
			}
			if json.Unmarshal(raw, &r) == nil {
				ts.ssid = r.Proxy.SSID
				ts.proxyHost = r.Proxy.Host
				ts.proxyPort = r.Proxy.Port
				ts.proxyByps = r.Proxy.Bypass
				ts.macProxies = r.MacProxies
			}
		})
	case "hotspot":
		a.callDeviceTool(ts, "get", nil, func(raw json.RawMessage, err error) {
			ts.loading = false
			if err != nil {
				ts.err = errtext.Text(err)
				return
			}
			var r struct {
				SSID     string `json:"ssid"`
				Password string `json:"password"`
				Security string `json:"security"`
				Band     string `json:"band"`
				Enabled  bool   `json:"enabled"`
			}
			if json.Unmarshal(raw, &r) == nil {
				ts.hsSSID = r.SSID
				ts.hsPass = r.Password
				ts.hsSecurity = r.Security
				ts.hsBand = r.Band
				ts.hsEnabled = r.Enabled
			}
		})
	case "apps":
		a.callDeviceTool(ts, "list", nil, func(raw json.RawMessage, err error) {
			ts.loading = false
			if err != nil {
				ts.err = errtext.Text(err)
				return
			}
			var r struct {
				Apps []deviceAppEntry `json:"apps"`
			}
			if json.Unmarshal(raw, &r) == nil {
				ts.apps = r.Apps
			}
		})
	default:
		ts.loading = false
	}
}

func (a *app) pluginDeviceDialogs() {
	owner := a.windowOwner()
	owner.drawPluginWirelessDialog()
	owner.drawPluginToolDialog()
}

func (a *app) drawPluginWirelessDialog() {
	c := ui.Current()
	owner := a.windowOwner()
	open := owner.pluginDev.wireless != nil
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		dlg := owner.pluginDev.wireless
		if dlg == nil {
			return
		}
		m := L()
		t := c.Theme()
		ui.Column().Style(style.Width(sz(380)), style.Gap(12)).Children(func() {
			titleText(m.DeviceWirelessTitle(), fsTitle)
			ui.Row().Style(style.Gap(6)).Children(func() {
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				connBtn := textButton(m.DeviceWirelessConnect())
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pairBtn := textButton(m.DeviceWirelessPair())
				if !dlg.pair {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					connBtn.Background(colors(t).tint)
				} else {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					pairBtn.Background(colors(t).tint)
				}
				// TODO(mygo 1.0): this handler changes dlg.pair, dlg.err, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				connBtn.OnClick(func() {
					dlg.pair = false
					dlg.err = ""
				})
				pairBtn.OnClick(func() {
					dlg.pair = true
					dlg.err = ""
				})
			})
			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
			submitted := fieldInput(&dlg.addr, m.DeviceWirelessAddr()).AutoFocus().Submitted()
			if dlg.pair {
				// TODO(mygo 1.0): this handler changes submitted, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				fieldInput(&dlg.code, m.DeviceWirelessCode()).OnSubmit(func() {
					submitted = true
				})
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if dlg.err != "" {
				ui.Text(dlg.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if dlg.notice != "" {
				ui.Text(dlg.notice).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent))
			}
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes owner.pluginDev.wireless, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					owner.pluginDev.wireless = nil
				})
				label := m.DeviceWirelessConnect()
				if dlg.pair {
					label = m.DeviceWirelessPair()
				}
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if pressable(accentButton(label)).Disabled(dlg.busy || strings.TrimSpace(dlg.addr) == "").Clicked() || submitted {
					owner.submitPluginWireless()
				}
			})
		})
	})
	if !open {
		owner.pluginDev.wireless = nil
	}
}

func (a *app) drawPluginToolDialog() {
	owner := a.windowOwner()
	open := owner.pluginDev.tool != nil
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		ts := owner.pluginDev.tool
		if ts == nil {
			return
		}
		m := L()

		title := m.DeviceGroupTitle()
		switch ts.kind {
		case "prefs":
			title = m.DeviceToolPrefs()
		case "files":
			title = m.DeviceToolFiles()
		case "proxy":
			title = m.DeviceToolProxy()
		case "hotspot":
			title = m.DeviceToolHotspot()
		case "apps":
			title = m.DeviceToolApps()
		}
		ui.Column().Style(style.Width(sz(460)), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				titleText(title, fsTitle).Style(style.Grow(1))
				// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
				iconButtonSized(iconRefresh, m.DeviceRefresh(), compactBox(), smallIcon()).Disabled(ts.loading || ts.busy).OnClick(func() {
					owner.reloadPluginTool(ts)
				})
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … }) (left as it is: the if has an init, an else, or leaves the function)
				// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
				if iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
					owner.pluginDev.tool = nil
					return
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ts.err != "" {
				ui.Text(ts.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ts.notice != "" {
				ui.Text(ts.notice).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent))
			}
			switch ts.kind {
			case "prefs":
				owner.drawPrefsToolBody(ts)
			case "files":
				owner.drawFilesToolBody(ts)
			case "proxy":
				owner.drawProxyToolBody(ts)
			case "hotspot":
				owner.drawHotspotToolBody(ts)
			case "apps":
				owner.drawAppsToolBody(ts)
			}
		})
	})
	if !open {
		owner.pluginDev.tool = nil
	}
}

func (a *app) drawPrefsToolBody(ts *pluginToolState) {
	c := ui.Current()
	m := L()
	t := c.Theme()
	pal := colors(t)
	ui.Column().Style(style.Gap(8)).Children(func() {
		ui.Text(m.DeviceToolMaxSize()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		ui.Row().Style(style.Gap(6)).Children(func() {
			for _, szOpt := range []int{720, 1080, 1280, 1600} {
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				b := textButton(strconv.Itoa(szOpt))
				if ts.maxSize == szOpt {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					b.Background(pal.tint)
				}
				// TODO(mygo 1.0): this handler changes ts.maxSize, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				b.OnClick(func() {
					ts.maxSize = szOpt
				})
			}
		})
		ui.Text(m.DeviceToolFPS()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		ui.Row().Style(style.Gap(6)).Children(func() {
			for _, f := range []int{30, 60} {
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				b := textButton(strconv.Itoa(f))
				if ts.fps == f {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					b.Background(pal.tint)
				}
				// TODO(mygo 1.0): this handler changes ts.fps, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				b.OnClick(func() {
					ts.fps = f
				})
			}
		})
		ui.Text(m.DeviceToolBitrate()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		ui.Row().Style(style.Gap(6)).Children(func() {
			for _, br := range []float64{4, 8, 12, 16} {
				lbl := strconv.Itoa(int(br))
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				b := textButton(lbl)
				if ts.bitrateMbps == br {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					b.Background(pal.tint)
				}
				// TODO(mygo 1.0): this handler changes ts.bitrateMbps, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				b.OnClick(func() {
					ts.bitrateMbps = br
				})
			}
		})
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
			// TODO(mygo 1.0): this handler changes ts.busy, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(m.DeviceToolApply())).Disabled(ts.busy).OnClick(func() {
				ts.busy = true
				a.callDeviceTool(ts, "set", map[string]any{
					"maxSize":     ts.maxSize,
					"fps":         ts.fps,
					"bitrateMbps": ts.bitrateMbps,
				}, func(_ json.RawMessage, err error) {
					ts.busy = false
					if err != nil {
						ts.err = errtext.Text(err)
						return
					}
					a.windowOwner().pluginDev.tool = nil
					if ts.sess != nil {
						a.windowOwner().reconnectPluginSurface(ts.sess)
					}
				})
			})
		})
	})
}

func (a *app) drawFilesToolBody(ts *pluginToolState) {
	c := ui.Current()
	owner := a.windowOwner()
	m := L()
	t := c.Theme()
	pal := colors(t)
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		// TODO(mygo 1.0): this handler changes ts.dir, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		textButton(m.DeviceToolUp()).Disabled(ts.dir == "/" || ts.dir == "" || ts.loading).OnClick(func() {
			ts.dir = path.Dir(strings.TrimSuffix(ts.dir, "/"))
			owner.reloadPluginTool(ts)
		})
		ui.Text(ts.dir).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		textButton(m.DeviceToolUpload()).Disabled(ts.busy).OnClick(func() {
			go func() {
				paths, err := openDialog(mygo.OpenDialogOptions{Parent: owner.win, Title: m.DeviceToolUpload(), ButtonLabel: m.DeviceToolUpload()})
				if err != nil || len(paths) == 0 {
					return
				}
				owner.runOnMain(func() {
					if owner.pluginDev.tool != ts {
						return
					}
					ts.busy = true
					owner.callDeviceTool(ts, "upload", map[string]string{"source": paths[0], "dir": ts.dir}, func(_ json.RawMessage, err error) {
						ts.busy = false
						if err != nil {
							ts.err = errtext.Text(err)
							return
						}
						owner.reloadPluginTool(ts)
					})
				})
			}()
		})
	})
	ui.ScrollView().Key("tool-files-list").Style(style.Height(sz(280)), style.Width(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, e := range ts.entries {
				row := ui.Row().Key("f-"+e.Path).Style(style.Width(style.Fill), style.Padding(4, 8), style.Gap(8), style.Radius(rRow), style.Align(style.Center))
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if row.Hovered() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					row.Background(pal.wash)
				}
				dlClicked := false
				row.Children(func() {
					glyph := iconFile
					if e.IsDir {
						glyph = iconFolder
					}
					ui.Icon(glyph).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					ui.Text(e.Name).Style(style.FontSize(fsBody), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
					if !e.IsDir {
						// TODO(mygo 1.0): this handler changes dlClicked, ts.busy, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
						textButton(m.DeviceToolDownload()).Disabled(ts.busy).OnClick(func() {
							dlClicked = true
							ts.busy = true
							owner.callDeviceTool(ts, "download", map[string]string{"source": e.Path}, func(raw json.RawMessage, err error) {
								ts.busy = false
								if err != nil {
									ts.err = errtext.Text(err)
									return
								}
								var r struct {
									Destination string `json:"destination"`
								}
								if json.Unmarshal(raw, &r) == nil && r.Destination != "" {
									ts.notice = r.Destination
								}
							})
						})
					}
				})
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if row.Clicked() && !dlClicked && e.IsDir {
					ts.dir = e.Path
					owner.reloadPluginTool(ts)
				}
			}
		})
	})
}

func (a *app) drawProxyToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	m := L()

	ui.Column().Style(style.Gap(8)).Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ts.ssid != "" {
			ui.Text(ts.ssid).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		}
		if len(ts.macProxies) > 0 {
			// TODO(mygo 1.0): this handler changes ts.proxyHost, ts.proxyPort, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			textButton(m.DeviceToolUseMacProxy()).OnClick(func() {
				ts.proxyHost = ts.macProxies[0].Host
				ts.proxyPort = ts.macProxies[0].Port
			})
		}
		// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
		fieldInput(&ts.proxyHost, m.DeviceToolProxyHost())
		// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
		fieldInput(&ts.proxyPort, m.DeviceToolProxyPort())
		// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
		fieldInput(&ts.proxyByps, m.DeviceToolProxyBypass())
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
			// TODO(mygo 1.0): this handler changes ts.busy, ts.err, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.DeviceToolClear())).Disabled(ts.busy).OnClick(func() {
				ts.busy = true
				ts.err = ""
				owner.callDeviceTool(ts, "clear", nil, func(_ json.RawMessage, err error) {
					ts.busy = false
					if err != nil {
						ts.err = errtext.Text(err)
						return
					}
					ts.proxyHost, ts.proxyPort, ts.proxyByps = "", "", ""
				})
			})
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(m.DeviceToolApply())).Disabled(ts.busy).OnClick(func() {
				ts.busy = true
				ts.err = ""
				owner.callDeviceTool(ts, "set", map[string]string{
					"host":   ts.proxyHost,
					"port":   ts.proxyPort,
					"bypass": ts.proxyByps,
				}, func(_ json.RawMessage, err error) {
					ts.busy = false
					if err != nil {
						ts.err = errtext.Text(err)
						return
					}
					owner.reloadPluginTool(ts)
				})
			})
		})
	})
}

func (a *app) drawHotspotToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	m := L()
	ui.Column().Style(style.Gap(8)).Children(func() {
		// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
		fieldInput(&ts.hsSSID, m.DeviceToolHotspotSSID())
		// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
		fieldInput(&ts.hsPass, m.DeviceToolHotspotPass())
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
			label := m.DeviceToolHotspotOn()
			if ts.hsEnabled {
				label = m.DeviceToolHotspotOff()
			}
			// TODO(mygo 1.0): this handler changes ts.busy, ts.err, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(label)).Disabled(ts.busy).OnClick(func() {
				ts.busy = true
				ts.err = ""
				want := !ts.hsEnabled
				owner.callDeviceTool(ts, "set", map[string]any{
					"ssid":     ts.hsSSID,
					"password": ts.hsPass,
					"security": cmp.Or(ts.hsSecurity, "wpa2"),
					"band":     cmp.Or(ts.hsBand, "auto"),
					"enabled":  want,
				}, func(_ json.RawMessage, err error) {
					ts.busy = false
					if err != nil {
						ts.err = errtext.Text(err)
						return
					}
					owner.reloadPluginTool(ts)
				})
			})
		})
	})
}

func (a *app) drawAppsToolBody(ts *pluginToolState) {
	c := ui.Current()
	owner := a.windowOwner()
	m := L()
	t := c.Theme()
	pal := colors(t)
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
		fieldInput(&ts.appQuery, m.DeviceToolSearchApps()).Style(style.Grow(1))
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		textButton(m.DeviceToolInstallAPK()).Disabled(ts.busy).OnClick(func() {
			go func() {
				paths, err := openDialog(mygo.OpenDialogOptions{Parent: owner.win, Title: m.DeviceToolInstallAPK(), ButtonLabel: m.DeviceToolInstallAPK(), Multiple: true})
				if err != nil || len(paths) == 0 {
					return
				}
				owner.runOnMain(func() {
					if owner.pluginDev.tool != ts {
						return
					}
					ts.busy = true
					ts.err = ""
					owner.callDeviceTool(ts, "install", map[string]any{"paths": paths}, func(_ json.RawMessage, err error) {
						ts.busy = false
						if err != nil {
							ts.err = errtext.Text(err)
							return
						}
						owner.reloadPluginTool(ts)
					})
				})
			}()
		})
	})
	q := strings.ToLower(strings.TrimSpace(ts.appQuery))
	ui.ScrollView().Key("tool-apps-list").Style(style.Height(sz(280)), style.Width(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, appItem := range ts.apps {
				if q != "" && !strings.Contains(strings.ToLower(appItem.Name), q) && !strings.Contains(strings.ToLower(appItem.Package), q) {
					continue
				}
				row := ui.Row().Key("app-"+appItem.Package).Style(style.Width(style.Fill), style.Padding(4, 8), style.Gap(6), style.Radius(rRow), style.Align(style.Center))
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if row.Hovered() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					row.Background(pal.wash)
				}
				row.Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(cmp.Or(appItem.Name, appItem.Package)).Style(style.FontSize(fsBody), style.SingleLine(true), style.Ellipsis("…"))
						ui.Text(appItem.Package).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
					})
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					textButton(m.DeviceToolLaunch()).Disabled(ts.busy).OnClick(func() {
						target := cmp.Or(appItem.Activity, appItem.Package)
						owner.callDeviceTool(ts, "launch", map[string]string{"target": target}, func(_ json.RawMessage, err error) {
							if err != nil {
								ts.err = errtext.Text(err)
							}
						})
					})
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					textButton(m.DeviceToolStop()).Disabled(ts.busy).OnClick(func() {
						owner.callDeviceTool(ts, "stop", map[string]string{"package": appItem.Package}, func(_ json.RawMessage, err error) {
							if err != nil {
								ts.err = errtext.Text(err)
							}
						})
					})
				})
			}
		})
	})
}
