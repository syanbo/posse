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

func (a *app) pluginDeviceDialogs(c *ui.Context) {
	owner := a.windowOwner()
	owner.drawPluginWirelessDialog(c)
	owner.drawPluginToolDialog(c)
}

func (a *app) drawPluginWirelessDialog(c *ui.Context) {
	owner := a.windowOwner()
	open := owner.pluginDev.wireless != nil
	ui.Modal(c, &open, func() {
		dlg := owner.pluginDev.wireless
		if dlg == nil {
			return
		}
		m := L(c)
		t := c.Theme()
		ui.Column(c).Width(sz(380)).Gap(12).Children(func() {
			titleText(c, m.DeviceWirelessTitle(), fsTitle)
			ui.Row(c).Gap(6).Children(func() {
				connBtn := textButton(c.Key("wl-tab-connect"), m.DeviceWirelessConnect())
				pairBtn := textButton(c.Key("wl-tab-pair"), m.DeviceWirelessPair())
				if !dlg.pair {
					connBtn.Background(colors(t).tint)
				} else {
					pairBtn.Background(colors(t).tint)
				}
				if connBtn.Clicked() {
					dlg.pair = false
					dlg.err = ""
				}
				if pairBtn.Clicked() {
					dlg.pair = true
					dlg.err = ""
				}
			})
			submitted := fieldInput(c.Key("wl-addr"), &dlg.addr, m.DeviceWirelessAddr()).AutoFocus().Submitted()
			if dlg.pair {
				if fieldInput(c.Key("wl-code"), &dlg.code, m.DeviceWirelessCode()).Submitted() {
					submitted = true
				}
			}
			if dlg.err != "" {
				ui.Text(c, dlg.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
			}
			if dlg.notice != "" {
				ui.Text(c, dlg.notice).FontSize(fsSmall).TextColor(t.Accent).Wrap()
			}
			ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
				if pressable(textButton(c.Key("wl-cancel"), m.CommonCancel())).Clicked() {
					owner.pluginDev.wireless = nil
				}
				label := m.DeviceWirelessConnect()
				if dlg.pair {
					label = m.DeviceWirelessPair()
				}
				if pressable(accentButton(c.Key("wl-submit"), label)).Disabled(dlg.busy || strings.TrimSpace(dlg.addr) == "").Clicked() || submitted {
					owner.submitPluginWireless()
				}
			})
		})
	})
	if !open {
		owner.pluginDev.wireless = nil
	}
}

func (a *app) drawPluginToolDialog(c *ui.Context) {
	owner := a.windowOwner()
	open := owner.pluginDev.tool != nil
	ui.Modal(c, &open, func() {
		ts := owner.pluginDev.tool
		if ts == nil {
			return
		}
		m := L(c)
		t := c.Theme()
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
		ui.Column(c).Width(sz(460)).Gap(12).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				titleText(c, title, fsTitle).Grow(1)
				if iconButtonSized(c.Key("tool-refresh"), iconRefresh, m.DeviceRefresh(), compactBox(), smallIcon()).Disabled(ts.loading || ts.busy).Clicked() {
					owner.reloadPluginTool(ts)
				}
				if iconButtonSized(c.Key("tool-close"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
					owner.pluginDev.tool = nil
					return
				}
			})
			if ts.err != "" {
				ui.Text(c, ts.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
			}
			if ts.notice != "" {
				ui.Text(c, ts.notice).FontSize(fsSmall).TextColor(t.Accent).Wrap()
			}
			switch ts.kind {
			case "prefs":
				owner.drawPrefsToolBody(c, ts)
			case "files":
				owner.drawFilesToolBody(c, ts)
			case "proxy":
				owner.drawProxyToolBody(c, ts)
			case "hotspot":
				owner.drawHotspotToolBody(c, ts)
			case "apps":
				owner.drawAppsToolBody(c, ts)
			}
		})
	})
	if !open {
		owner.pluginDev.tool = nil
	}
}

func (a *app) drawPrefsToolBody(c *ui.Context, ts *pluginToolState) {
	m := L(c)
	t := c.Theme()
	pal := colors(t)
	ui.Column(c).Gap(8).Children(func() {
		ui.Text(c, m.DeviceToolMaxSize()).FontSize(fsSmall).TextColor(t.TextMuted)
		ui.Row(c).Gap(6).Children(func() {
			for _, szOpt := range []int{720, 1080, 1280, 1600} {
				b := textButton(c.Key("ms-"+strconv.Itoa(szOpt)), strconv.Itoa(szOpt))
				if ts.maxSize == szOpt {
					b.Background(pal.tint)
				}
				if b.Clicked() {
					ts.maxSize = szOpt
				}
			}
		})
		ui.Text(c, m.DeviceToolFPS()).FontSize(fsSmall).TextColor(t.TextMuted)
		ui.Row(c).Gap(6).Children(func() {
			for _, f := range []int{30, 60} {
				b := textButton(c.Key("fps-"+strconv.Itoa(f)), strconv.Itoa(f))
				if ts.fps == f {
					b.Background(pal.tint)
				}
				if b.Clicked() {
					ts.fps = f
				}
			}
		})
		ui.Text(c, m.DeviceToolBitrate()).FontSize(fsSmall).TextColor(t.TextMuted)
		ui.Row(c).Gap(6).Children(func() {
			for _, br := range []float64{4, 8, 12, 16} {
				lbl := strconv.Itoa(int(br))
				b := textButton(c.Key("br-"+lbl), lbl)
				if ts.bitrateMbps == br {
					b.Background(pal.tint)
				}
				if b.Clicked() {
					ts.bitrateMbps = br
				}
			}
		})
		ui.Row(c).Gap(8).Justify(ui.End).Padding(8, 0, 0, 0).Children(func() {
			if pressable(accentButton(c.Key("prefs-apply"), m.DeviceToolApply())).Disabled(ts.busy).Clicked() {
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
			}
		})
	})
}

func (a *app) drawFilesToolBody(c *ui.Context, ts *pluginToolState) {
	owner := a.windowOwner()
	m := L(c)
	t := c.Theme()
	pal := colors(t)
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		if textButton(c.Key("files-up"), m.DeviceToolUp()).Disabled(ts.dir == "/" || ts.dir == "" || ts.loading).Clicked() {
			ts.dir = path.Dir(strings.TrimSuffix(ts.dir, "/"))
			owner.reloadPluginTool(ts)
		}
		ui.Text(c, ts.dir).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
		if textButton(c.Key("files-upload"), m.DeviceToolUpload()).Disabled(ts.busy).Clicked() {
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
		}
	})
	ui.Scroll(c.Key("tool-files-list")).Height(sz(280)).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Gap(2).Children(func() {
			for _, e := range ts.entries {
				row := ui.Row(c.Key("f-"+e.Path)).FillWidth().Padding(4, 8).Gap(8).Radius(rRow).AlignItems(ui.Center)
				if row.Hovered() {
					row.Background(pal.wash)
				}
				dlClicked := false
				row.Children(func() {
					glyph := iconFile
					if e.IsDir {
						glyph = iconFolder
					}
					ui.Icon(c, glyph).FontSize(fsBody).TextColor(t.TextMuted).Shrink(0)
					ui.Text(c, e.Name).FontSize(fsBody).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
					if !e.IsDir {
						if textButton(c.Key("dl-"+e.Path), m.DeviceToolDownload()).Disabled(ts.busy).Clicked() {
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
						}
					}
				})
				if row.Clicked() && !dlClicked && e.IsDir {
					ts.dir = e.Path
					owner.reloadPluginTool(ts)
				}
			}
		})
	})
}

func (a *app) drawProxyToolBody(c *ui.Context, ts *pluginToolState) {
	owner := a.windowOwner()
	m := L(c)
	t := c.Theme()
	ui.Column(c).Gap(8).Children(func() {
		if ts.ssid != "" {
			ui.Text(c, ts.ssid).FontSize(fsSmall).TextColor(t.TextMuted)
		}
		if len(ts.macProxies) > 0 {
			if textButton(c.Key("proxy-mac"), m.DeviceToolUseMacProxy()).Clicked() {
				ts.proxyHost = ts.macProxies[0].Host
				ts.proxyPort = ts.macProxies[0].Port
			}
		}
		fieldInput(c.Key("proxy-host"), &ts.proxyHost, m.DeviceToolProxyHost())
		fieldInput(c.Key("proxy-port"), &ts.proxyPort, m.DeviceToolProxyPort())
		fieldInput(c.Key("proxy-bypass"), &ts.proxyByps, m.DeviceToolProxyBypass())
		ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
			if pressable(textButton(c.Key("proxy-clear"), m.DeviceToolClear())).Disabled(ts.busy).Clicked() {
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
			}
			if pressable(accentButton(c.Key("proxy-apply"), m.DeviceToolApply())).Disabled(ts.busy).Clicked() {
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
			}
		})
	})
}

func (a *app) drawHotspotToolBody(c *ui.Context, ts *pluginToolState) {
	owner := a.windowOwner()
	m := L(c)
	ui.Column(c).Gap(8).Children(func() {
		fieldInput(c.Key("hs-ssid"), &ts.hsSSID, m.DeviceToolHotspotSSID())
		fieldInput(c.Key("hs-pass"), &ts.hsPass, m.DeviceToolHotspotPass())
		ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
			label := m.DeviceToolHotspotOn()
			if ts.hsEnabled {
				label = m.DeviceToolHotspotOff()
			}
			if pressable(accentButton(c.Key("hs-toggle"), label)).Disabled(ts.busy).Clicked() {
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
			}
		})
	})
}

func (a *app) drawAppsToolBody(c *ui.Context, ts *pluginToolState) {
	owner := a.windowOwner()
	m := L(c)
	t := c.Theme()
	pal := colors(t)
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		fieldInput(c.Key("apps-q"), &ts.appQuery, m.DeviceToolSearchApps()).Grow(1)
		if textButton(c.Key("apps-install"), m.DeviceToolInstallAPK()).Disabled(ts.busy).Clicked() {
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
		}
	})
	q := strings.ToLower(strings.TrimSpace(ts.appQuery))
	ui.Scroll(c.Key("tool-apps-list")).Height(sz(280)).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Gap(2).Children(func() {
			for _, appItem := range ts.apps {
				if q != "" && !strings.Contains(strings.ToLower(appItem.Name), q) && !strings.Contains(strings.ToLower(appItem.Package), q) {
					continue
				}
				row := ui.Row(c.Key("app-"+appItem.Package)).FillWidth().Padding(4, 8).Gap(6).Radius(rRow).AlignItems(ui.Center)
				if row.Hovered() {
					row.Background(pal.wash)
				}
				row.Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, cmp.Or(appItem.Name, appItem.Package)).FontSize(fsBody).SingleLine().Ellipsis("…")
						ui.Text(c, appItem.Package).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Ellipsis("…")
					})
					if textButton(c.Key("open-"+appItem.Package), m.DeviceToolLaunch()).Disabled(ts.busy).Clicked() {
						target := cmp.Or(appItem.Activity, appItem.Package)
						owner.callDeviceTool(ts, "launch", map[string]string{"target": target}, func(_ json.RawMessage, err error) {
							if err != nil {
								ts.err = errtext.Text(err)
							}
						})
					}
					if textButton(c.Key("stop-"+appItem.Package), m.DeviceToolStop()).Disabled(ts.busy).Clicked() {
						owner.callDeviceTool(ts, "stop", map[string]string{"package": appItem.Package}, func(_ json.RawMessage, err error) {
							if err != nil {
								ts.err = errtext.Text(err)
							}
						})
					}
				})
			}
		})
	})
}
