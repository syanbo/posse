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
	owner.invalidateWin(owner.win)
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
	owner.markDirty()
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
				owner.markDirty()
				return
			}
			if dlg.pair {
				dlg.pair = false
				dlg.code = ""
				dlg.notice = addr
				owner.markDirty()
				return
			}
			owner.pluginDev.wireless = nil
			owner.refreshPluginDevices()
			owner.markDirty()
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
	owner.invalidateWin(owner.win)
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
			owner.markDirty()
		})
	}()
}

func (a *app) runDeviceToolAction(ts *pluginToolState, action string, data any, clearErr bool, onOK func(json.RawMessage)) {
	owner := a.windowOwner()
	ts.busy = true
	if clearErr {
		ts.err = ""
	}
	owner.markDirty()
	owner.callDeviceTool(ts, action, data, func(raw json.RawMessage, err error) {
		ts.busy = false
		if err != nil {
			ts.err = errtext.Text(err)
			return
		}
		if onOK != nil {
			onOK(raw)
		}
	})
}

func (a *app) reloadPluginTool(ts *pluginToolState) {
	if ts == nil {
		return
	}
	ts.loading = true
	ts.err = ""
	a.markDirty()
	load := func(action string, data any, decode func(json.RawMessage)) {
		a.callDeviceTool(ts, action, data, func(raw json.RawMessage, err error) {
			ts.loading = false
			if err != nil {
				ts.err = errtext.Text(err)
				return
			}
			decode(raw)
		})
	}
	switch ts.kind {
	case "prefs":
		load("get", nil, func(raw json.RawMessage) {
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
		load("list", map[string]string{"dir": ts.dir}, func(raw json.RawMessage) {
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
		load("get", nil, func(raw json.RawMessage) {
			var r struct {
				Proxy struct {
					deviceProxyInfo
					SSID string `json:"ssid"`
				} `json:"proxy"`
				MacProxies []deviceProxyInfo `json:"macProxies"`
			}
			if json.Unmarshal(raw, &r) == nil {
				ts.ssid, ts.proxyHost, ts.proxyPort, ts.proxyByps, ts.macProxies = r.Proxy.SSID, r.Proxy.Host, r.Proxy.Port, r.Proxy.Bypass, r.MacProxies
			}
		})
	case "hotspot":
		load("get", nil, func(raw json.RawMessage) {
			var r struct {
				SSID     string `json:"ssid"`
				Password string `json:"password"`
				Security string `json:"security"`
				Band     string `json:"band"`
				Enabled  bool   `json:"enabled"`
			}
			if json.Unmarshal(raw, &r) == nil {
				ts.hsSSID, ts.hsPass, ts.hsSecurity, ts.hsBand, ts.hsEnabled = r.SSID, r.Password, r.Security, r.Band, r.Enabled
			}
		})
	case "apps":
		load("list", nil, func(raw json.RawMessage) {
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
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool { return owner.pluginDev.wireless != nil }, func() {
		owner.pluginDev.wireless = nil
	})
	ui.Dialog(openSig, func(_ ui.Element) {
		dlg := owner.pluginDev.wireless
		if dlg == nil {
			return
		}
		m := L()
		ui.Column().Style(style.Width(sz(380)), style.Gap(12)).Children(func() {
			titleText(m.DeviceWirelessTitle(), fsTitle)
			owner.reactive(func() {
				_, pal := curPalette()
				ui.Row().Style(style.Gap(6)).Children(func() {
					modeBtn := func(label, key string, isPair bool) {
						b := textButton(label).Key(key)
						if dlg.pair == isPair {
							b.Style(style.Background(pal.tint))
						}
						b.OnClick(func() {
							dlg.pair = isPair
							dlg.err = ""
							owner.markDirty()
						})
					}
					modeBtn(m.DeviceWirelessConnect(), "wl-mode-conn", false)
					modeBtn(m.DeviceWirelessPair(), "wl-mode-pair", true)
				})
			})
			addrIn := fieldInput(&dlg.addr, m.DeviceWirelessAddr())
			addrIn.Key("wl-addr").AutoFocus()
			addrIn.OnChange(owner.markDirty)
			addrIn.OnSubmit(owner.submitPluginWireless)
			ui.Show(func() bool {
				owner.sigs.track()
				return dlg.pair
			}, func() {
				codeIn := fieldInput(&dlg.code, m.DeviceWirelessCode())
				codeIn.Key("wl-code")
				codeIn.OnSubmit(owner.submitPluginWireless)
			})
			owner.reactive(func() {
				if dlg.err != "" {
					smallText(dlg.err, style.Palette.Danger)
				}
				if dlg.notice != "" {
					smallText(dlg.notice, style.Palette.Accent)
				}
				ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
					pressable(textButton(m.CommonCancel())).Key("wl-cancel").OnClick(func() {
						owner.pluginDev.wireless = nil
						owner.markDirty()
					})
					label := m.DeviceWirelessConnect()
					if dlg.pair {
						label = m.DeviceWirelessPair()
					}
					pressable(accentButton(label)).Key("wl-submit").Disabled(dlg.busy || strings.TrimSpace(dlg.addr) == "").OnClick(owner.submitPluginWireless)
				})
			})
		})
	})
}

func (a *app) drawPluginToolDialog() {
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool { return owner.pluginDev.tool != nil }, func() {
		owner.pluginDev.tool = nil
	})
	ui.Dialog(openSig, func(_ ui.Element) {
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
			owner.reactive(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					titleText(title, fsTitle).Style(style.Grow(1))
					iconButtonSized(iconRefresh, m.DeviceRefresh(), compactBox(), smallIcon()).Key("tool-refresh").Disabled(ts.loading || ts.busy).OnClick(func() {
						owner.reloadPluginTool(ts)
					})
					iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("tool-close").OnClick(func() {
						owner.pluginDev.tool = nil
						owner.markDirty()
					})
				})
				if ts.err != "" {
					smallText(ts.err, style.Palette.Danger)
				}
				if ts.notice != "" {
					smallText(ts.notice, style.Palette.Accent)
				}
			})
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
}

func toolListRow(key string, gap float32, pal palette) ui.Element {
	return ui.Row().Key(key).Style(
		style.Width(style.Fill),
		style.Padding(4, 8),
		style.Gap(gap),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Background(style.Transparent),
		style.Hover(style.Background(pal.wash)),
		hoverColorTransition,
	)
}

func (a *app) drawPrefsToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	owner.reactive(func() {
		_, pal := curPalette()
		m := L()
		optionRow := func(title, keyPrefix string, opts []int, cur int, set func(int)) {
			mutedText(title)
			ui.Row().Style(style.Gap(6)).Children(func() {
				for _, opt := range opts {
					v := opt
					lbl := strconv.Itoa(v)
					b := textButton(lbl).Key(keyPrefix + lbl)
					if cur == v {
						b.Style(style.Background(pal.tint))
					}
					b.OnClick(func() {
						set(v)
						owner.markDirty()
					})
				}
			})
		}
		ui.Column().Style(style.Gap(8)).Children(func() {
			optionRow(m.DeviceToolMaxSize(), "pref-sz-", []int{720, 1080, 1280, 1600}, ts.maxSize, func(v int) { ts.maxSize = v })
			optionRow(m.DeviceToolFPS(), "pref-fps-", []int{30, 60}, ts.fps, func(v int) { ts.fps = v })
			optionRow(m.DeviceToolBitrate(), "pref-br-", []int{4, 8, 12, 16}, int(ts.bitrateMbps), func(v int) { ts.bitrateMbps = float64(v) })
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				pressable(accentButton(m.DeviceToolApply())).Key("pref-apply").Disabled(ts.busy).OnClick(func() {
					owner.runDeviceToolAction(ts, "set", map[string]any{
						"maxSize":     ts.maxSize,
						"fps":         ts.fps,
						"bitrateMbps": ts.bitrateMbps,
					}, false, func(_ json.RawMessage) {
						owner.pluginDev.tool = nil
						if ts.sess != nil {
							owner.reconnectPluginSurface(ts.sess)
						}
					})
				})
			})
		})
	})
}

func (a *app) drawFilesToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	listScroll := ui.NewScrollState()
	owner.reactive(func() {
		_, pal := curPalette()
		m := L()
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			textButton(m.DeviceToolUp()).Key("tool-files-up").Disabled(ts.dir == "/" || ts.dir == "" || ts.loading).OnClick(func() {
				ts.dir = path.Dir(strings.TrimSuffix(ts.dir, "/"))
				owner.reloadPluginTool(ts)
			})
			mutedText(ts.dir, style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
			textButton(m.DeviceToolUpload()).Key("tool-files-upload").Disabled(ts.busy).OnClick(func() {
				go func() {
					paths, err := openDialog(mygo.OpenDialogOptions{Parent: owner.win, Title: m.DeviceToolUpload(), ButtonLabel: m.DeviceToolUpload()})
					if err != nil || len(paths) == 0 {
						return
					}
					owner.runOnMain(func() {
						if owner.pluginDev.tool != ts {
							return
						}
						owner.runDeviceToolAction(ts, "upload", map[string]string{"source": paths[0], "dir": ts.dir}, false, func(_ json.RawMessage) {
							owner.reloadPluginTool(ts)
						})
					})
				}()
			})
		})
		ui.ScrollView().Key("tool-files-list").TrackScroll(listScroll).Style(style.Height(sz(280)), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
				for _, e := range ts.entries {
					entry := e
					row := toolListRow("f-"+entry.Path, 8, pal)
					row.Children(func() {
						glyph := iconFile
						if entry.IsDir {
							glyph = iconFolder
						}
						styledIcon(glyph, fsBody, style.Palette.TextMuted)
						bodyText(entry.Name, style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
						if !entry.IsDir {
							textButton(m.DeviceToolDownload()).Key("dl-" + entry.Path).Disabled(ts.busy).OnClick(func() {
								owner.runDeviceToolAction(ts, "download", map[string]string{"source": entry.Path}, false, func(raw json.RawMessage) {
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
					if entry.IsDir {
						row.OnClick(func() {
							ts.dir = entry.Path
							owner.reloadPluginTool(ts)
						})
					}
				}
			})
		})
	})
}

func (a *app) drawProxyToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	owner.reactive(func() {
		m := L()
		ui.Column().Style(style.Gap(8)).Children(func() {
			if ts.ssid != "" {
				mutedText(ts.ssid)
			}
			if len(ts.macProxies) > 0 {
				textButton(m.DeviceToolUseMacProxy()).Key("proxy-use-mac").OnClick(func() {
					ts.proxyHost, ts.proxyPort = ts.macProxies[0].Host, ts.macProxies[0].Port
					owner.markDirty()
				})
			}
			fieldInput(&ts.proxyHost, m.DeviceToolProxyHost()).Key("proxy-host")
			fieldInput(&ts.proxyPort, m.DeviceToolProxyPort()).Key("proxy-port")
			fieldInput(&ts.proxyByps, m.DeviceToolProxyBypass()).Key("proxy-bypass")
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				pressable(textButton(m.DeviceToolClear())).Key("proxy-clear").Disabled(ts.busy).OnClick(func() {
					owner.runDeviceToolAction(ts, "clear", nil, true, func(_ json.RawMessage) {
						ts.proxyHost, ts.proxyPort, ts.proxyByps = "", "", ""
					})
				})
				pressable(accentButton(m.DeviceToolApply())).Key("proxy-apply").Disabled(ts.busy).OnClick(func() {
					owner.runDeviceToolAction(ts, "set", map[string]string{
						"host":   ts.proxyHost,
						"port":   ts.proxyPort,
						"bypass": ts.proxyByps,
					}, true, func(_ json.RawMessage) {
						owner.reloadPluginTool(ts)
					})
				})
			})
		})
	})
}

func (a *app) drawHotspotToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	owner.reactive(func() {
		m := L()
		ui.Column().Style(style.Gap(8)).Children(func() {
			fieldInput(&ts.hsSSID, m.DeviceToolHotspotSSID()).Key("hs-ssid")
			fieldInput(&ts.hsPass, m.DeviceToolHotspotPass()).Key("hs-pass")
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				label := m.DeviceToolHotspotOn()
				if ts.hsEnabled {
					label = m.DeviceToolHotspotOff()
				}
				pressable(accentButton(label)).Key("hs-toggle").Disabled(ts.busy).OnClick(func() {
					owner.runDeviceToolAction(ts, "set", map[string]any{
						"ssid":     ts.hsSSID,
						"password": ts.hsPass,
						"security": cmp.Or(ts.hsSecurity, "wpa2"),
						"band":     cmp.Or(ts.hsBand, "auto"),
						"enabled":  !ts.hsEnabled,
					}, true, func(_ json.RawMessage) {
						owner.reloadPluginTool(ts)
					})
				})
			})
		})
	})
}

func (a *app) drawAppsToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	listScroll := ui.NewScrollState()
	m := L()
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			qIn := fieldInput(&ts.appQuery, m.DeviceToolSearchApps())
			qIn.Key("apps-search")
			qIn.OnChange(owner.markDirty)
		})
		owner.reactive(func() {
			textButton(m.DeviceToolInstallAPK()).Key("apps-install-apk").Disabled(ts.busy).OnClick(func() {
				go func() {
					paths, err := openDialog(mygo.OpenDialogOptions{Parent: owner.win, Title: m.DeviceToolInstallAPK(), ButtonLabel: m.DeviceToolInstallAPK(), Multiple: true})
					if err != nil || len(paths) == 0 {
						return
					}
					owner.runOnMain(func() {
						if owner.pluginDev.tool != ts {
							return
						}
						owner.runDeviceToolAction(ts, "install", map[string]any{"paths": paths}, true, func(_ json.RawMessage) {
							owner.reloadPluginTool(ts)
						})
					})
				}()
			})
		})
	})
	owner.reactive(func() {
		_, pal := curPalette()
		q := strings.ToLower(strings.TrimSpace(ts.appQuery))
		ui.ScrollView().Key("tool-apps-list").TrackScroll(listScroll).Style(style.Height(sz(280)), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
				for _, item := range ts.apps {
					appItem := item
					if q != "" && !strings.Contains(strings.ToLower(appItem.Name), q) && !strings.Contains(strings.ToLower(appItem.Package), q) {
						continue
					}
					row := toolListRow("app-"+appItem.Package, 6, pal)
					row.Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							bodyText(cmp.Or(appItem.Name, appItem.Package), style.SingleLine(true), style.Ellipsis("…"))
							mutedText(appItem.Package, style.SingleLine(true), style.Ellipsis("…"))
						})
						textButton(m.DeviceToolLaunch()).Key("app-launch-" + appItem.Package).Disabled(ts.busy).OnClick(func() {
							target := cmp.Or(appItem.Activity, appItem.Package)
							owner.callDeviceTool(ts, "launch", map[string]string{"target": target}, func(_ json.RawMessage, err error) {
								if err != nil {
									ts.err = errtext.Text(err)
								}
							})
						})
						textButton(m.DeviceToolStop()).Key("app-stop-" + appItem.Package).Disabled(ts.busy).OnClick(func() {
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
	})
}
