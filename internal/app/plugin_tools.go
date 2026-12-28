package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/plugin"
)

type wirelessDiscoveredService struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"` // "connect" | "pair"
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Address string `json:"address"`
}

type wirelessHistoryItem struct {
	Addr       string `json:"addr"`
	ManagedID  string `json:"managedId,omitempty"`
	DeviceName string `json:"deviceName,omitempty"`
	LastUsed   int64  `json:"lastUsed"`
}

type pluginWirelessDialog struct {
	hostWin  *mygo.Window
	tab      string // "discover", "connect", "pair", "history"
	addr     string
	code     string
	addrSig  *ui.Signal[string]
	codeSig  *ui.Signal[string]
	busy     bool
	scanning bool
	services []wirelessDiscoveredService
	history  []wirelessHistoryItem
	err      string
	notice   string
}

type deviceFileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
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

type deviceLogEntry struct {
	Seq     uint64 `json:"seq"`
	Time    string `json:"time,omitempty"`
	Process string `json:"process,omitempty"`
	Level   string `json:"level,omitempty"` // "debug" | "info" | "warn" | "error"
	Message string `json:"message"`
}

type deviceRunnerTeam struct {
	TeamID   string `json:"teamId"`
	Name     string `json:"name"`
	TeamType string `json:"teamType,omitempty"`
	Free     bool   `json:"free,omitempty"`
	CertSHA1 string `json:"certSha1,omitempty"`
	CertName string `json:"certName,omitempty"`
	NotAfter string `json:"notAfter,omitempty"`
	HasCert  bool   `json:"hasCert"`
}

type deviceRunnerCheck struct {
	ID     string `json:"id"`
	Status string `json:"status"` // "ok" | "warn" | "fail"
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

type pluginToolState struct {
	hostWin    *mygo.Window
	pluginID   string
	deviceID   string
	deviceName string
	deviceKind string
	kind       string // "prefs", "files", "proxy", "hotspot", "apps", "logs", "sim_env"
	sess       *pluginSurfaceSession
	loading    bool
	loadedSeq  uint64
	busy       bool
	err        string
	notice     string

	// prefs
	prefScope   string // "global" | "device"
	prefPreset  string // "sharp" | "balanced" | "smooth" | "custom"
	hasOverride bool
	maxSize     int
	fps         int
	bitrateMbps float64

	// files
	dir           string
	filesRoot     string
	filesReadOnly bool
	filesHint     string
	entries       []deviceFileEntry
	mkdirOpen     bool
	mkdirName     string
	renamingPath  string
	renamingValue string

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
	appQuery            string
	appShowAll          bool
	appCanClearData     bool
	appCanOpenContainer bool
	apps                []deviceAppEntry

	// logs
	logEntries []deviceLogEntry
	logSeq     uint64
	logProcess string
	logKeyword string
	logLevel   string // "", "info", "warn", "error"
	logPaused  bool
	logPolling bool

	// sim_env
	simAppearance     string // "light" | "dark"
	simStatusClean    bool
	simLat            string
	simLng            string
	simFaceIDEnrolled bool
	simPrivacyBundle  string

	// runner (iOS physical L2 touch control)
	runnerTeamID          string
	runnerBundleID        string
	runnerCertSHA1        string
	runnerCertName        string
	runnerRunning         bool
	runnerPort            int
	runnerActiveTeamID    string
	runnerActiveBundleID  string
	runnerDirty           bool
	runnerReloadPending   bool
	runnerPreserveInputs  bool
	runnerProfileExpires  string
	runnerProfileDaysLeft int
	runnerTeams           []deviceRunnerTeam
	runnerChecks          []deviceRunnerCheck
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
	dlg := &pluginWirelessDialog{hostWin: owner.win, tab: "discover"}
	owner.pluginDev.wireless = dlg
	owner.discoverWirelessDevices(dlg)
	owner.invalidateWin(owner.win)
}

func (a *app) discoverWirelessDevices(dlg *pluginWirelessDialog) {
	if dlg == nil || dlg.scanning {
		return
	}
	owner := a.windowOwner()
	dlg.scanning = true
	dlg.err = ""
	owner.markDirty()
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		var raw json.RawMessage
		err := c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": plugin.OfficialAndroid,
			"method":   "device.discover",
			"payload":  json.RawMessage(`{}`),
		}, &raw)
		owner.runOnMain(func() {
			if owner.pluginDev.wireless != dlg {
				return
			}
			dlg.scanning = false
			if err != nil {
				dlg.err = errtext.Text(err)
				owner.markDirty()
				return
			}
			var r struct {
				Services []wirelessDiscoveredService `json:"services"`
				History  []wirelessHistoryItem       `json:"history"`
			}
			if json.Unmarshal(raw, &r) == nil {
				dlg.services = r.Services
				dlg.history = r.History
			}
			owner.markDirty()
		})
	}()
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
	if dlg.tab == "pair" {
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
			if dlg.tab == "pair" {
				dlg.tab = "connect"
				dlg.code = ""
				if dlg.codeSig != nil {
					dlg.codeSig.Set("")
				}
				dlg.notice = addr
				owner.discoverWirelessDevices(dlg)
				owner.markDirty()
				return
			}
			owner.pluginDev.wireless = nil
			owner.refreshPluginDevices()
			owner.markDirty()
		})
	}()
}

func (a *app) connectWirelessAddress(addr string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return
	}
	owner := a.windowOwner()
	payload, _ := json.Marshal(map[string]string{"addr": addr})
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": plugin.OfficialAndroid,
			"method":   "device.connect",
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
			owner.refreshPluginDevices()
		})
	}()
}

func (a *app) deleteOfflineDeviceHistory(managedID string) {
	if managedID == "" {
		return
	}
	owner := a.windowOwner()
	payload, _ := json.Marshal(map[string]string{"action": "delete_device", "managedId": managedID})
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": plugin.OfficialAndroid,
			"method":   "device.manage",
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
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

func (a *app) closePluginToolDialog() {
	owner := a.windowOwner()
	old := owner.pluginDev.tool
	if old == nil {
		return
	}
	owner.pluginDev.tool = nil
	if old.kind == "logs" {
		payload, _ := json.Marshal(map[string]any{
			"deviceId": old.deviceID,
			"tool":     "logs",
			"action":   "stop",
		})
		c := owner.baseClient()
		pid := old.pluginID
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = c.Call(ctx, "plugin.deviceAction", map[string]any{
				"pluginId": pid,
				"method":   "device.tool",
				"payload":  json.RawMessage(payload),
			}, nil)
		}()
	}
	owner.markDirty()
}

func (a *app) openPluginToolDialog(s *pluginSurfaceSession, kind string) {
	owner := a.windowOwner()
	if owner.pluginDev.tool != nil {
		owner.closePluginToolDialog()
	}
	hostWin := s.hostWindow(owner)
	initialDir := "/sdcard"
	if s.pluginID == plugin.OfficialIOS {
		initialDir = "/"
	}
	ts := &pluginToolState{
		hostWin:         hostWin,
		pluginID:        s.pluginID,
		deviceID:        s.deviceID,
		deviceName:      s.deviceName,
		deviceKind:      s.deviceKind,
		kind:            kind,
		sess:            s,
		prefScope:       "global",
		prefPreset:      "original",
		dir:             initialDir,
		filesRoot:       "/",
		maxSize:         0,
		fps:             0,
		bitrateMbps:     8,
		appCanClearData: true,
		simAppearance:   "light",
	}
	owner.pluginDev.tool = ts
	owner.reloadPluginTool(ts)
	owner.invalidateWin(cmp.Or(hostWin, owner.win))
}

func (a *app) callDeviceTool(ts *pluginToolState, action string, data any, onDone func(json.RawMessage, error)) {
	a.callDeviceToolOpts(ts, action, data, true, onDone)
}

func (a *app) callDeviceToolOpts(ts *pluginToolState, action string, data any, dirty bool, onDone func(json.RawMessage, error)) {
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
	timeout := 45 * time.Second
	if ts.kind == "runner" && (action == "start" || action == "build") {
		// 首次冷编译 Runner + 挂载 DDI 装机可能超过 45s，按需放宽至 180s。
		timeout = 180 * time.Second
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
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
			if onDone != nil {
				onDone(res, err)
			}
			if dirty {
				owner.markDirty()
			}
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
			ts.loadedSeq++
		})
	}
	switch ts.kind {
	case "prefs":
		load("get", nil, func(raw json.RawMessage) {
			var r struct {
				QualityPreset     string  `json:"qualityPreset"`
				MaxSize           int     `json:"maxSize"`
				FPS               int     `json:"fps"`
				BitrateMbps       float64 `json:"bitrateMbps"`
				HasDeviceOverride bool    `json:"hasDeviceOverride"`
			}
			if json.Unmarshal(raw, &r) == nil {
				if r.QualityPreset != "" {
					ts.prefPreset = r.QualityPreset
				}
				if r.MaxSize >= 0 {
					ts.maxSize = r.MaxSize
				}
				if r.FPS >= 0 {
					ts.fps = r.FPS
				}
				if r.BitrateMbps > 0 {
					ts.bitrateMbps = r.BitrateMbps
				}
				ts.hasOverride = r.HasDeviceOverride
				if r.HasDeviceOverride {
					ts.prefScope = "device"
				}
			}
		})
	case "files":
		load("list", map[string]string{"dir": ts.dir}, func(raw json.RawMessage) {
			var r struct {
				Dir      string            `json:"dir"`
				Root     string            `json:"root,omitempty"`
				ReadOnly bool              `json:"readOnly,omitempty"`
				Hint     string            `json:"hint,omitempty"`
				Entries  []deviceFileEntry `json:"entries"`
			}
			if json.Unmarshal(raw, &r) == nil {
				if r.Dir != "" {
					ts.dir = r.Dir
				}
				if r.Root != "" {
					ts.filesRoot = r.Root
				}
				ts.filesReadOnly = r.ReadOnly
				ts.filesHint = r.Hint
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
				Apps             []deviceAppEntry `json:"apps"`
				CanClearData     *bool            `json:"canClearData,omitempty"`
				CanOpenContainer bool             `json:"canOpenContainer,omitempty"`
			}
			if json.Unmarshal(raw, &r) == nil {
				ts.apps = r.Apps
				if r.CanClearData != nil {
					ts.appCanClearData = *r.CanClearData
				}
				ts.appCanOpenContainer = r.CanOpenContainer
			}
		})
	case "logs":
		load("start", map[string]any{"process": strings.TrimSpace(ts.logProcess)}, func(raw json.RawMessage) {
			var r struct {
				Entries []deviceLogEntry `json:"entries"`
				Seq     uint64           `json:"seq"`
			}
			if json.Unmarshal(raw, &r) == nil {
				ts.logEntries = r.Entries
				ts.logSeq = r.Seq
			}
		})
	case "sim_env":
		load("get", nil, func(raw json.RawMessage) {
			var r struct {
				Appearance     string `json:"appearance"`
				StatusClean    bool   `json:"statusClean"`
				FaceIDEnrolled bool   `json:"faceIdEnrolled"`
				Lat            string `json:"lat"`
				Lng            string `json:"lng"`
			}
			if json.Unmarshal(raw, &r) == nil {
				if r.Appearance != "" {
					ts.simAppearance = r.Appearance
				}
				ts.simStatusClean = r.StatusClean
				ts.simFaceIDEnrolled = r.FaceIDEnrolled
				if r.Lat != "" {
					ts.simLat = r.Lat
				}
				if r.Lng != "" {
					ts.simLng = r.Lng
				}
			}
		})
	case "runner":
		ts.runnerDirty = false
		ts.runnerPreserveInputs = false
		a.reloadRunnerToolStatus(ts)
	default:
		ts.loading = false
	}
}

// reloadRunnerToolPassive 响应投屏状态变化被动刷新 Runner 弹窗：保留用户未保存的输入，并在 loading 期间合并待刷请求避免丢状态。
func (a *app) reloadRunnerToolPassive(ts *pluginToolState) {
	if ts == nil || ts.kind != "runner" || ts.busy {
		return
	}
	if ts.loading {
		ts.runnerReloadPending = true
		return
	}
	ts.runnerPreserveInputs = ts.runnerDirty
	ts.loading = true
	ts.err = ""
	a.markDirty()
	a.reloadRunnerToolStatus(ts)
}

func (a *app) reloadRunnerToolStatus(ts *pluginToolState) {
	preserve := ts.runnerPreserveInputs
	a.callDeviceTool(ts, "status", nil, func(raw json.RawMessage, err error) {
		ts.loading = false
		ts.runnerPreserveInputs = false
		if err != nil {
			ts.err = errtext.Text(err)
		} else {
			var r struct {
				TeamID           string              `json:"teamId"`
				BundleID         string              `json:"bundleId"`
				CertSHA1         string              `json:"certSha1"`
				CertName         string              `json:"certName"`
				Running          bool                `json:"running"`
				Port             int                 `json:"port"`
				ActiveTeamID     string              `json:"activeTeamId"`
				ActiveBundleID   string              `json:"activeBundleId"`
				ProfileExpiresAt string              `json:"profileExpiresAt"`
				ProfileDaysLeft  int                 `json:"profileDaysLeft"`
				Teams            []deviceRunnerTeam  `json:"teams"`
				Checks           []deviceRunnerCheck `json:"checks"`
			}
			if json.Unmarshal(raw, &r) == nil {
				ts.runnerRunning = r.Running
				ts.runnerPort = r.Port
				if r.Running {
					ts.runnerActiveTeamID = cmp.Or(r.ActiveTeamID, r.TeamID)
					ts.runnerActiveBundleID = cmp.Or(r.ActiveBundleID, r.BundleID)
				} else {
					ts.runnerActiveTeamID = ""
					ts.runnerActiveBundleID = ""
				}
				ts.runnerProfileExpires = r.ProfileExpiresAt
				ts.runnerProfileDaysLeft = r.ProfileDaysLeft
				ts.runnerTeams = r.Teams
				ts.runnerChecks = r.Checks
				if !preserve {
					ts.runnerTeamID = r.TeamID
					ts.runnerBundleID = r.BundleID
					ts.runnerCertSHA1 = r.CertSHA1
					ts.runnerCertName = r.CertName
					// 若尚未保存配置但 Xcode/钥匙串已有可用 Team，预填建议 Team ID 与默认包名。
					if ts.runnerTeamID == "" && len(r.Teams) > 0 {
						ts.runnerTeamID = r.Teams[0].TeamID
						ts.runnerCertSHA1 = r.Teams[0].CertSHA1
						ts.runnerCertName = r.Teams[0].Name
						if ts.runnerTeamID != "" && ts.runnerBundleID == "" {
							ts.runnerBundleID = "app.posse.iosrunner." + strings.ToLower(ts.runnerTeamID)
						}
					}
					ts.runnerDirty = false
					ts.loadedSeq++
				}
			}
		}
		if ts.runnerReloadPending {
			ts.runnerReloadPending = false
			if a.windowOwner().pluginDev.tool == ts && !ts.busy {
				a.reloadRunnerToolPassive(ts)
			}
		}
	})
}

func (a *app) pluginDialogBelongsTo(dialogWin, hostWin *mygo.Window) bool {
	owner := a.windowOwner()
	if dialogWin == nil {
		return hostWin == nil || hostWin == owner.win
	}
	return dialogWin == hostWin
}

func (a *app) pluginDeviceDialogs() {
	owner := a.windowOwner()
	owner.pluginDeviceDialogsFor(owner.win)
}

func (a *app) pluginDeviceDialogsFor(hostWin *mygo.Window) {
	owner := a.windowOwner()
	owner.drawPluginWirelessDialogFor(hostWin)
	owner.drawPluginToolDialogFor(hostWin)
	owner.drawPluginRebootConfirmDialogFor(hostWin)
}

// responsiveDialogWidth 按宿主窗口宽度收敛模态弹窗内容宽度，并同步调整 panel 的 MaxWidth，
// 避免宽弹窗（如设备文件/应用管理）受默认 560px 上限挤压溢出，也避免在窄独立投屏窗内左右裁切。
func responsiveDialogWidth(panel ui.Element, preferred float32) func() float32 {
	c := ui.Current()
	inner := func() float32 {
		winW := c.Size().Get().Width
		if winW <= 0 {
			return preferred
		}
		// panel 左右 padding(20*2) + border(2) + 窗口外留白(24) ≈ 66
		return min(preferred, max(winW-66, sz(240)))
	}
	panel.Style(
		style.MinWidth(0),
		style.MaxWidth(func() float32 { return inner() + 44 }),
	)
	return inner
}

func (a *app) drawPluginWirelessDialogFor(hostWin *mygo.Window) {
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool {
		return owner.pluginDev.wireless != nil && owner.pluginDialogBelongsTo(owner.pluginDev.wireless.hostWin, hostWin)
	}, func() {
		owner.pluginDev.wireless = nil
	})
	ui.Dialog(openSig, func(panel ui.Element) {
		dlg := owner.pluginDev.wireless
		if dlg == nil {
			return
		}
		if dlg.addrSig == nil {
			dlg.addrSig = ptrSignal(&dlg.addr, nil)
		}
		if dlg.codeSig == nil {
			dlg.codeSig = ptrSignal(&dlg.code, nil)
		}
		m := L()
		innerW := responsiveDialogWidth(panel, sz(440))
		ui.Column().Style(style.Width(innerW), style.Gap(12)).Children(func() {
			owner.reactive(func() {
				_, pal := curPalette()
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					titleText(m.DeviceWirelessTitle(), fsTitle).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
					iconButtonSized(iconRefresh, m.DeviceRefresh(), compactBox(), smallIcon()).Key("wl-scan-refresh").Disabled(dlg.scanning || dlg.busy).OnClick(func() {
						owner.discoverWirelessDevices(dlg)
					})
					iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("wl-close").OnClick(func() {
						owner.pluginDev.wireless = nil
						owner.markDirty()
					})
				})
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					tabBtn := func(label, tab string) {
						b := textButton(label).Key("wl-tab-" + tab)
						if dlg.tab == tab {
							b.Style(style.Background(pal.tint))
						}
						b.OnClick(func() {
							dlg.tab = tab
							dlg.err = ""
							owner.markDirty()
						})
					}
					tabBtn(m.DeviceWirelessDiscover(), "discover")
					tabBtn(m.DeviceWirelessConnect(), "connect")
					tabBtn(m.DeviceWirelessPair(), "pair")
					tabBtn(m.DeviceWirelessHistory(), "history")
				})
			})

			// 仅在 tab 切换时重建主体，绝不因打字或状态刷新销毁重挂输入框导致抢焦点。
			ui.DynamicOn(func() string {
				owner.sigs.track()
				return dlg.tab
			}, func(tab string) {
				switch tab {
				case "discover":
					owner.reactive(func() {
						_, pal := curPalette()
						if dlg.scanning {
							mutedText(m.DeviceWirelessScanning(), style.Padding(8, 0))
						} else if len(dlg.services) == 0 {
							mutedText(m.DeviceWirelessNoFound(), style.Padding(8, 0))
						} else {
							ui.Column().Style(style.Gap(4)).Children(func() {
								for _, svc := range dlg.services {
									sv := svc
									row := toolListRow("wl-svc-"+sv.Address, 8, pal)
									row.Children(func() {
										styledIcon(iconWifi, fsBody, style.Palette.Accent)
										ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
											bodyText(cmp.Or(sv.Name, sv.Address), style.SingleLine(true), style.Ellipsis("…"))
											mutedText(sv.Address, style.SingleLine(true), style.Ellipsis("…"))
										})
										actionLabel := m.DeviceWirelessConnect()
										if sv.Kind == "pair" {
											actionLabel = m.DeviceWirelessPair()
										}
										textButton(actionLabel).Key("wl-use-" + sv.Address).Disabled(dlg.busy).OnClick(func() {
											dlg.addr = sv.Address
											dlg.addrSig.Set(sv.Address)
											if sv.Kind == "pair" {
												dlg.tab = "pair"
												owner.markDirty()
												return
											}
											dlg.tab = "connect"
											owner.submitPluginWireless()
										})
									})
								}
							})
						}
					})

				case "history":
					owner.reactive(func() {
						_, pal := curPalette()
						if len(dlg.history) == 0 {
							mutedText(m.DeviceEmpty(), style.Padding(8, 0))
						} else {
							ui.Column().Style(style.Gap(4)).Children(func() {
								for _, h := range dlg.history {
									item := h
									row := toolListRow("wl-hist-"+item.Addr, 8, pal)
									row.Children(func() {
										styledIcon(iconWifi, fsBody, style.Palette.TextMuted)
										ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
											bodyText(cmp.Or(item.DeviceName, item.Addr), style.SingleLine(true), style.Ellipsis("…"))
											if item.DeviceName != "" {
												mutedText(item.Addr, style.SingleLine(true), style.Ellipsis("…"))
											}
										})
										textButton(m.DeviceWirelessConnect()).Key("wl-hconn-" + item.Addr).Disabled(dlg.busy).OnClick(func() {
											dlg.addr = item.Addr
											dlg.addrSig.Set(item.Addr)
											dlg.tab = "connect"
											owner.submitPluginWireless()
										})
									})
								}
							})
						}
					})

				default:
					ui.Column().Style(style.Gap(8)).Children(func() {
						addrIn := ui.TextInput(dlg.addrSig).Placeholder(m.DeviceWirelessAddr())
						addrIn.Element.Key("wl-addr").Style(style.Width(style.Fill), style.Height(sz(30))).AutoFocus()
						addrIn.OnSubmit(owner.submitPluginWireless)
						if tab == "pair" {
							codeIn := ui.TextInput(dlg.codeSig).Placeholder(m.DeviceWirelessCode())
							codeIn.Element.Key("wl-code").Style(style.Width(style.Fill), style.Height(sz(30)))
							codeIn.OnSubmit(owner.submitPluginWireless)
						}
						ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
							pressable(textButton(m.CommonCancel())).Key("wl-cancel").OnClick(func() {
								owner.pluginDev.wireless = nil
								owner.markDirty()
							})
							label := m.DeviceWirelessConnect()
							if tab == "pair" {
								label = m.DeviceWirelessPair()
							}
							pressable(accentButton(label)).Key("wl-submit").Disabled(func() bool {
								owner.sigs.track()
								return dlg.busy || strings.TrimSpace(dlg.addrSig.Get()) == ""
							}).OnClick(owner.submitPluginWireless)
						})
					})
				}
			})

			owner.reactive(func() {
				if dlg.err != "" {
					smallText(dlg.err, style.Palette.Danger)
				}
				if dlg.notice != "" {
					smallText(dlg.notice, style.Palette.Accent)
				}
			})
		})
	})
}

func (a *app) drawPluginToolDialogFor(hostWin *mygo.Window) {
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool {
		return owner.pluginDev.tool != nil && owner.pluginDialogBelongsTo(owner.pluginDev.tool.hostWin, hostWin)
	}, func() {
		owner.closePluginToolDialog()
	})
	ui.Dialog(openSig, func(panel ui.Element) {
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
		case "logs":
			title = m.DeviceToolLogs()
		case "sim_env":
			title = m.DeviceToolSimEnv()
		case "runner":
			title = m.DeviceToolRunner()
		}
		prefW := sz(480)
		if ts.kind == "files" || ts.kind == "apps" || ts.kind == "runner" {
			prefW = sz(540)
		} else if ts.kind == "logs" {
			prefW = sz(640)
		} else if ts.kind == "sim_env" {
			prefW = sz(520)
		}
		innerW := responsiveDialogWidth(panel, prefW)
		ui.Column().Style(style.Width(innerW), style.Gap(12)).Children(func() {
			owner.reactive(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					titleText(title, fsTitle).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
					iconButtonSized(iconRefresh, m.DeviceRefresh(), compactBox(), smallIcon()).Key("tool-refresh").Disabled(ts.loading || ts.busy).OnClick(func() {
						owner.reloadPluginTool(ts)
					})
					iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("tool-close").OnClick(func() {
						owner.closePluginToolDialog()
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
			case "logs":
				owner.drawLogsToolBody(ts)
			case "sim_env":
				owner.drawSimEnvToolBody(ts)
			case "runner":
				owner.drawRunnerToolBody(ts)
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
		ui.Column().Style(style.Gap(8)).Children(func() {
			// 作用域：全局默认 vs 仅当前设备覆盖
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				scopeBtn := func(label, sc string) {
					b := textButton(label).Key("pref-scope-" + sc)
					if ts.prefScope == sc {
						b.Style(style.Background(pal.tint))
					}
					b.OnClick(func() {
						ts.prefScope = sc
						owner.markDirty()
					})
				}
				scopeBtn(m.DeviceScopeGlobal(), "global")
				if ts.deviceID != "" {
					scopeBtn(m.DeviceScopeDevice(), "device")
				}
				if ts.hasOverride {
					ui.Box().Style(style.Grow(1))
					textButton(m.DeviceResetOverride()).Key("pref-clear-ov").Disabled(ts.busy).OnClick(func() {
						owner.runDeviceToolAction(ts, "clear_override", nil, true, func(_ json.RawMessage) {
							ts.hasOverride = false
							ts.prefScope = "global"
							owner.reloadPluginTool(ts)
						})
					})
				}
			})

			// 画质预设：原画 / 清晰 / 均衡 / 流畅 / 自定义（对齐 AndroidMirror）
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				presetBtn := func(id, label string, maxSize, fps int, br float64) {
					b := textButton(label).Key("pref-preset-" + id)
					if ts.prefPreset == id {
						b.Style(style.Background(pal.tint))
					}
					b.OnClick(func() {
						ts.prefPreset = id
						if id != "custom" {
							ts.maxSize, ts.fps, ts.bitrateMbps = maxSize, fps, br
						}
						owner.markDirty()
					})
				}
				presetBtn("original", m.DevicePresetOriginal(), 0, 0, 8)
				presetBtn("sharp", m.DevicePresetSharp(), 2560, 60, 16)
				presetBtn("balanced", m.DevicePresetBalanced(), 1920, 60, 8)
				presetBtn("smooth", m.DevicePresetSmooth(), 1280, 60, 4)
				presetBtn("custom", m.DevicePresetCustom(), 0, 0, 0)
			})

			optionRow := func(title, keyPrefix string, opts []int, cur int, zeroLabel string, set func(int)) {
				mutedText(title)
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, opt := range opts {
						v := opt
						lbl := strconv.Itoa(v)
						if v == 0 && zeroLabel != "" {
							lbl = zeroLabel
						}
						b := textButton(lbl).Key(keyPrefix + strconv.Itoa(v))
						if cur == v {
							b.Style(style.Background(pal.tint))
						}
						b.OnClick(func() {
							ts.prefPreset = "custom"
							set(v)
							owner.markDirty()
						})
					}
				})
			}
			optionRow(m.DeviceToolMaxSize(), "pref-sz-", []int{0, 1280, 1600, 1920, 2560}, ts.maxSize, m.DeviceOptionNative(), func(v int) { ts.maxSize = v })
			optionRow(m.DeviceToolFPS(), "pref-fps-", []int{0, 30, 60}, ts.fps, m.DeviceOptionUnlimited(), func(v int) { ts.fps = v })
			optionRow(m.DeviceToolBitrate(), "pref-br-", []int{4, 8, 12, 16, 24, 32}, int(ts.bitrateMbps), "", func(v int) { ts.bitrateMbps = float64(v) })

			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				pressable(accentButton(m.DeviceToolApply())).Key("pref-apply").Disabled(ts.busy).OnClick(func() {
					owner.runDeviceToolAction(ts, "set", map[string]any{
						"scope":         ts.prefScope,
						"qualityPreset": ts.prefPreset,
						"maxSize":       ts.maxSize,
						"fps":           ts.fps,
						"bitrateMbps":   ts.bitrateMbps,
					}, true, func(_ json.RawMessage) {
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

func formatByteSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1024*1024*1024))
	}
}

func (a *app) drawFilesToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	listScroll := ui.NewScrollState()
	mkdirSig := ui.NewSignal(ts.mkdirName)
	renameSig := ui.NewSignal(ts.renamingValue)
	owner.reactive(func() {
		m := L()
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
			rootDir := cmp.Or(ts.filesRoot, "/")
			atRoot := ts.dir == "" || ts.dir == "/" || ts.dir == rootDir
			textButton(m.DeviceToolUp()).Key("tool-files-up").Disabled(atRoot || ts.loading).OnClick(func() {
				parent := path.Dir(strings.TrimSuffix(ts.dir, "/"))
				if parent == "." || parent == "" {
					parent = rootDir
				}
				ts.dir = parent
				owner.reloadPluginTool(ts)
			})
			mutedText(ts.dir, style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
			if !ts.filesReadOnly {
				textButton(m.DeviceFilesNewFolder()).Key("tool-files-mkdir").Disabled(ts.busy).OnClick(func() {
					ts.mkdirOpen = !ts.mkdirOpen
					ts.mkdirName = ""
					mkdirSig.Set("")
					owner.markDirty()
				})
				textButton(m.DeviceToolUpload()).Key("tool-files-upload").Disabled(ts.busy).OnClick(func() {
					parent := cmp.Or(ts.hostWin, owner.win)
					go func() {
						paths, err := openDialog(mygo.OpenDialogOptions{Parent: parent, Title: m.DeviceToolUpload(), ButtonLabel: m.DeviceToolUpload(), Multiple: true})
						if err != nil || len(paths) == 0 {
							return
						}
						owner.runOnMain(func() {
							if owner.pluginDev.tool != ts {
								return
							}
							owner.runDeviceToolAction(ts, "upload", map[string]any{"sources": paths, "dir": ts.dir, "policy": "keep_both"}, true, func(_ json.RawMessage) {
								owner.reloadPluginTool(ts)
							})
						})
					}()
				})
			}
		})
	})
	// 输入行按开关/目标路径拆出，避免目录列表或 busy 刷新重建 TextInput 丢焦点。
	ui.DynamicOn(func() bool {
		owner.sigs.track()
		return ts.mkdirOpen
	}, func(open bool) {
		if !open {
			return
		}
		m := L()
		submitMkdir := func() {
			name := strings.TrimSpace(mkdirSig.Peek())
			if name == "" || strings.Contains(name, "/") {
				return
			}
			target := path.Join(ts.dir, name)
			ts.mkdirOpen = false
			ts.mkdirName = ""
			mkdirSig.Set("")
			owner.runDeviceToolAction(ts, "mkdir", map[string]string{"path": target}, true, func(_ json.RawMessage) {
				owner.reloadPluginTool(ts)
			})
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
				in := fieldInputSig(mkdirSig, m.DeviceFilesNamePlaceholder())
				in.Key("tool-mkdir-in")
				in.OnChange(func() { ts.mkdirName = mkdirSig.Peek() })
				in.OnSubmit(submitMkdir)
			})
			ui.Dynamic(func() {
				owner.sigs.track()
				name := strings.TrimSpace(mkdirSig.Get())
				accentButton(m.DeviceToolApply()).Key("tool-mkdir-ok").Disabled(ts.busy || name == "").OnClick(submitMkdir)
			})
		})
	})
	ui.DynamicOn(func() string {
		owner.sigs.track()
		return ts.renamingPath
	}, func(renamingPath string) {
		if renamingPath == "" {
			return
		}
		m := L()
		submitRename := func() {
			name := strings.TrimSpace(renameSig.Peek())
			if name == "" || strings.Contains(name, "/") {
				return
			}
			src := ts.renamingPath
			dst := path.Join(path.Dir(src), name)
			ts.renamingPath = ""
			ts.renamingValue = ""
			renameSig.Set("")
			owner.runDeviceToolAction(ts, "rename", map[string]string{"source": src, "destination": dst}, true, func(_ json.RawMessage) {
				owner.reloadPluginTool(ts)
			})
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
				in := fieldInputSig(renameSig, m.DeviceFilesNamePlaceholder())
				in.Key("tool-rename-in")
				in.OnChange(func() { ts.renamingValue = renameSig.Peek() })
				in.OnSubmit(submitRename)
			})
			ui.Dynamic(func() {
				owner.sigs.track()
				name := strings.TrimSpace(renameSig.Get())
				accentButton(m.DeviceFilesRename()).Key("tool-rename-ok").Disabled(ts.busy || name == "").OnClick(submitRename)
			})
			textButton(m.CommonCancel()).Key("tool-rename-cancel").OnClick(func() {
				ts.renamingPath = ""
				ts.renamingValue = ""
				renameSig.Set("")
				owner.markDirty()
			})
		})
	})
	owner.reactive(func() {
		_, pal := curPalette()
		m := L()
		if ts.filesHint != "" {
			mutedText(errtext.Message(ts.filesHint))
		}
		ui.ScrollView().Key("tool-files-list").TrackScroll(listScroll).Style(style.Height(sz(300)), style.Margin(0, -dialogPad)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Padding(0, dialogPad)).Children(func() {
				for _, e := range ts.entries {
					entry := e
					row := toolListRow("f-"+entry.Path, 8, pal)
					row.Children(func() {
						glyph := iconFile
						if entry.IsDir {
							glyph = iconFolder
						}
						styledIcon(glyph, fsBody, style.Palette.TextMuted)
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							bodyText(entry.Name, style.SingleLine(true), style.Ellipsis("…"))
							if !entry.IsDir && entry.Size > 0 {
								mutedText(formatByteSize(entry.Size), style.SingleLine(true))
							}
						})
						if !entry.IsDir {
							textButton(m.DeviceFilesPreview()).Key("pv-" + entry.Path).Disabled(ts.busy).OnClick(func() {
								owner.runDeviceToolAction(ts, "preview", map[string]string{"source": entry.Path}, true, func(raw json.RawMessage) {
									var r struct {
										Path string `json:"path"`
									}
									if json.Unmarshal(raw, &r) == nil && prepareSafeLocalFile(r.Path) {
										go func(p string) { _ = exec.Command("open", "--", p).Run() }(r.Path)
									}
								})
							})
							textButton(m.DeviceToolDownload()).Key("dl-" + entry.Path).Disabled(ts.busy).OnClick(func() {
								owner.runDeviceToolAction(ts, "download", map[string]string{"source": entry.Path}, true, func(raw json.RawMessage) {
									var r struct {
										Destination string `json:"destination"`
									}
									if json.Unmarshal(raw, &r) == nil && r.Destination != "" {
										ts.notice = r.Destination
									}
								})
							})
						}
						if !ts.filesReadOnly {
							textButton(m.DeviceFilesRename()).Key("rn-" + entry.Path).Disabled(ts.busy).OnClick(func() {
								ts.renamingPath = entry.Path
								ts.renamingValue = entry.Name
								renameSig.Set(entry.Name)
								owner.markDirty()
							})
							textButton(m.DeviceFilesDelete()).Key("rm-" + entry.Path).Disabled(ts.busy).OnClick(func() {
								owner.runDeviceToolAction(ts, "delete", map[string]string{"path": entry.Path}, true, func(_ json.RawMessage) {
									owner.reloadPluginTool(ts)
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
	m := L()
	ui.DynamicOn(func() uint64 {
		owner.sigs.track()
		return ts.loadedSeq
	}, func(_ uint64) {
		ui.Column().Style(style.Gap(8)).Children(func() {
			if ts.ssid != "" {
				mutedText(ts.ssid)
			}
			if len(ts.macProxies) > 0 {
				textButton(m.DeviceToolUseMacProxy()).Key("proxy-use-mac").OnClick(func() {
					ts.proxyHost, ts.proxyPort = ts.macProxies[0].Host, ts.macProxies[0].Port
					ts.loadedSeq++
					owner.markDirty()
				})
			}
			fieldInput(&ts.proxyHost, m.DeviceToolProxyHost()).Key("proxy-host")
			fieldInput(&ts.proxyPort, m.DeviceToolProxyPort()).Key("proxy-port")
			fieldInput(&ts.proxyByps, m.DeviceToolProxyBypass()).Key("proxy-bypass")
			owner.reactive(func() {
				ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
					pressable(textButton(m.DeviceToolClear())).Key("proxy-clear").Disabled(ts.busy).OnClick(func() {
						owner.runDeviceToolAction(ts, "clear", nil, true, func(_ json.RawMessage) {
							ts.proxyHost, ts.proxyPort, ts.proxyByps = "", "", ""
							ts.loadedSeq++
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
	})
}

func (a *app) drawHotspotToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	m := L()
	ui.DynamicOn(func() uint64 {
		owner.sigs.track()
		return ts.loadedSeq
	}, func(_ uint64) {
		ui.Column().Style(style.Gap(8)).Children(func() {
			fieldInput(&ts.hsSSID, m.DeviceToolHotspotSSID()).Key("hs-ssid")
			fieldInput(&ts.hsPass, m.DeviceToolHotspotPass()).Key("hs-pass")
			owner.reactive(func() {
				ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
					pressable(textButton(m.DeviceToolApply())).Key("hs-save").Disabled(ts.busy).OnClick(func() {
						owner.runDeviceToolAction(ts, "set", map[string]any{
							"ssid":     ts.hsSSID,
							"password": ts.hsPass,
							"security": cmp.Or(ts.hsSecurity, "wpa2"),
							"band":     cmp.Or(ts.hsBand, "auto"),
							"enabled":  ts.hsEnabled,
						}, true, func(_ json.RawMessage) {
							owner.reloadPluginTool(ts)
						})
					})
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
			installLabel := m.DeviceToolInstallAPK()
			openOpts := mygo.OpenDialogOptions{Title: installLabel, ButtonLabel: installLabel, Multiple: true}
			if ts.pluginID == plugin.OfficialIOS {
				installLabel = m.DeviceToolInstallApp()
				exts := []string{"app"}
				if ts.deviceKind != "simulator" {
					exts = []string{"app", "ipa"}
				}
				openOpts = mygo.OpenDialogOptions{
					Title:       installLabel,
					ButtonLabel: installLabel,
					Multiple:    true,
					Filters:     []mygo.FileFilter{{Name: "iOS App", Extensions: exts}},
				}
			}
			textButton(installLabel).Key("apps-install-apk").Disabled(ts.busy).OnClick(func() {
				opts := openOpts
				opts.Parent = cmp.Or(ts.hostWin, owner.win)
				go func() {
					paths, err := openDialog(opts)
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
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			b3 := textButton(m.DeviceAppsThirdParty()).Key("apps-filter-3p")
			if !ts.appShowAll {
				b3.Style(style.Background(pal.tint))
			}
			b3.OnClick(func() {
				ts.appShowAll = false
				owner.markDirty()
			})
			ba := textButton(m.DeviceAppsAll()).Key("apps-filter-all")
			if ts.appShowAll {
				ba.Style(style.Background(pal.tint))
			}
			ba.OnClick(func() {
				ts.appShowAll = true
				owner.markDirty()
			})
		})
	})
	owner.reactive(func() {
		_, pal := curPalette()
		q := strings.ToLower(strings.TrimSpace(ts.appQuery))
		ui.ScrollView().Key("tool-apps-list").TrackScroll(listScroll).Style(style.Height(sz(300)), style.Margin(0, -dialogPad)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Padding(0, dialogPad)).Children(func() {
				for _, item := range ts.apps {
					appItem := item
					if !ts.appShowAll && appItem.System {
						continue
					}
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
						if ts.appCanOpenContainer {
							textButton(m.DeviceAppsOpenContainer()).Key("app-sandbox-" + appItem.Package).Disabled(ts.busy).OnClick(func() {
								owner.runDeviceToolAction(ts, "open_container", map[string]string{"package": appItem.Package}, true, func(raw json.RawMessage) {
									var r struct {
										Path string `json:"path"`
									}
									if json.Unmarshal(raw, &r) == nil && isSafeLocalDir(r.Path) {
										go func(p string) { _ = exec.Command("open", "--", p).Run() }(r.Path)
									}
								})
							})
						}
						if ts.appCanClearData {
							textButton(m.DeviceAppsClearData()).Key("app-clear-" + appItem.Package).Disabled(ts.busy).OnClick(func() {
								owner.runDeviceToolAction(ts, "clear", map[string]string{"package": appItem.Package}, true, nil)
							})
						}
						if !appItem.System {
							textButton(m.DeviceAppsUninstall()).Key("app-uninst-" + appItem.Package).Disabled(ts.busy).OnClick(func() {
								owner.runDeviceToolAction(ts, "uninstall", map[string]string{"package": appItem.Package}, true, func(_ json.RawMessage) {
									owner.reloadPluginTool(ts)
								})
							})
						}
					})
				}
			})
		})
	})
}

func isSafeLocalDir(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	clean := filepath.Clean(p)
	lower := strings.ToLower(clean)
	if strings.HasSuffix(lower, ".app") || strings.HasSuffix(lower, ".pkg") || strings.HasSuffix(lower, ".command") || strings.HasSuffix(lower, ".terminal") {
		return false
	}
	fi, err := os.Stat(clean)
	return err == nil && fi.IsDir()
}

func isSafeLocalFile(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	clean := filepath.Clean(p)
	lower := strings.ToLower(clean)
	for _, ext := range []string{
		".app", ".pkg", ".mpkg", ".dmg", ".xip",
		".command", ".terminal", ".term", ".tool",
		".sh", ".zsh", ".bash", ".scpt", ".applescript", ".osascript",
		".workflow", ".action",
		".webloc", ".inetloc", ".fileloc", ".url",
	} {
		if strings.HasSuffix(lower, ext) {
			return false
		}
	}
	// 用 Lstat 拒绝符号链接，避免预览路径指向宿主机任意目标。
	fi, err := os.Lstat(clean)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	// 仅允许打开位于系统临时目录下的预览文件。
	tmpRoot, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return false
	}
	resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(clean))
	if err != nil {
		return false
	}
	cleanTmp := filepath.Clean(tmpRoot)
	cleanParent := filepath.Clean(resolvedParent)
	if cleanParent != cleanTmp && !strings.HasPrefix(cleanParent, cleanTmp+string(os.PathSeparator)) {
		return false
	}
	return true
}

// prepareSafeLocalFile 校验本地预览文件安全性，并剥离所有可执行权限位以防止被 LaunchServices 当作 Unix 可执行文件启动。
func prepareSafeLocalFile(p string) bool {
	if !isSafeLocalFile(p) {
		return false
	}
	clean := filepath.Clean(p)
	return os.Chmod(clean, 0o600) == nil
}

func (a *app) pollDeviceLogs(ts *pluginToolState) {
	if ts == nil || ts.loading || ts.logPaused || ts.logPolling {
		return
	}
	owner := a.windowOwner()
	if owner.pluginDev.tool != ts {
		return
	}
	ts.logPolling = true
	owner.callDeviceToolOpts(ts, "poll", map[string]any{
		"afterSeq": ts.logSeq,
		"process":  strings.TrimSpace(ts.logProcess),
	}, false, func(raw json.RawMessage, err error) {
		ts.logPolling = false
		if err != nil {
			ts.err = errtext.Text(err)
			owner.markDirty()
			return
		}
		var r struct {
			Entries []deviceLogEntry `json:"entries"`
			Seq     uint64           `json:"seq"`
			Reset   bool             `json:"reset"`
		}
		if json.Unmarshal(raw, &r) == nil {
			changed := false
			if r.Reset {
				ts.logEntries = r.Entries
				ts.logSeq = r.Seq
				changed = true
			} else {
				if len(r.Entries) > 0 {
					ts.logEntries = append(ts.logEntries, r.Entries...)
					if len(ts.logEntries) > 500 {
						ts.logEntries = ts.logEntries[len(ts.logEntries)-500:]
					}
					changed = true
				}
				if r.Seq > ts.logSeq {
					ts.logSeq = r.Seq
				}
			}
			if changed {
				owner.markDirty()
			}
		}
	})
}

func (a *app) drawLogsToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	c := ui.Current()
	listScroll := ui.NewScrollState()
	m := L()

	// 挂载期独立自调度 600ms 轮询环，避免被全局 owner.markDirty() 重建打断饿死。
	stopped := false
	var cancelTimer func()
	var schedule func()
	schedule = func() {
		if stopped || owner.pluginDev.tool != ts {
			return
		}
		cancelTimer = c.After(600*time.Millisecond, func() {
			if stopped || owner.pluginDev.tool != ts {
				return
			}
			owner.pollDeviceLogs(ts)
			schedule()
		})
	}
	schedule()
	ui.OnCleanup(func() {
		stopped = true
		if cancelTimer != nil {
			cancelTimer()
		}
	})

	// 顶部进程/关键词过滤与操作按钮（稳定挂在输入框上，不随日志增量重建）
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			pIn := fieldInput(&ts.logProcess, m.DeviceLogsProcess())
			pIn.Key("logs-process")
			pIn.OnChange(owner.markDirty)
		})
		ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			kIn := fieldInput(&ts.logKeyword, m.DeviceLogsKeyword())
			kIn.Key("logs-keyword")
			kIn.OnChange(owner.markDirty)
		})
	})

	owner.reactive(func() {
		_, pal := curPalette()
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
			levels := []struct{ id, label string }{
				{"", m.DeviceLogsAll()},
				{"info", m.DeviceLogsInfo()},
				{"warn", m.DeviceLogsWarn()},
				{"error", m.DeviceLogsError()},
			}
			for _, lv := range levels {
				it := lv
				b := textButton(it.label).Key("logs-lvl-" + cmp.Or(it.id, "all"))
				if ts.logLevel == it.id {
					b.Style(style.Background(pal.tint))
				}
				b.OnClick(func() {
					ts.logLevel = it.id
					owner.markDirty()
				})
			}
			ui.Box().Style(style.Grow(1))
			pauseLabel := m.DeviceLogsPause()
			if ts.logPaused {
				pauseLabel = m.DeviceLogsResume()
			}
			textButton(pauseLabel).Key("logs-pause").OnClick(func() {
				ts.logPaused = !ts.logPaused
				if !ts.logPaused {
					owner.pollDeviceLogs(ts)
				}
				owner.markDirty()
			})
			textButton(m.DeviceToolClear()).Key("logs-clear").OnClick(func() {
				ts.logEntries = nil
				owner.markDirty()
			})
			textButton(m.DeviceLogsCopy()).Key("logs-copy").OnClick(func() {
				lines := filteredLogLines(ts)
				if len(lines) > 0 {
					mygo.Clipboard.WriteText(strings.Join(lines, "\n"))
				}
			})
		})

		filtered := filteredLogEntries(ts)
		ui.ScrollView().Key("tool-logs-list").TrackScroll(listScroll).Style(
			style.Height(sz(340)),
			style.Width(style.Fill),
			style.Padding(8, 12, 8, 8),
			style.Radius(rRow),
			style.Background(pal.fill),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
				if len(filtered) == 0 {
					mutedText(m.DeviceLogsEmpty())
					return
				}
				for i, entry := range filtered {
					fg := style.Palette.Text
					switch strings.ToLower(entry.Level) {
					case "error", "fault":
						fg = style.Palette.Danger
					case "warn", "warning":
						fg = style.Palette.Warning
					case "debug":
						fg = style.Palette.TextMuted
					}
					line := formatLogEntry(entry)
					smallText(line, fg, style.Font(monoFont), style.MaxLines(3)).Key(fmt.Sprintf("log-%d-%d", entry.Seq, i))
				}
			})
		})
	})
}

func filteredLogEntries(ts *pluginToolState) []deviceLogEntry {
	proc := strings.ToLower(strings.TrimSpace(ts.logProcess))
	kw := strings.ToLower(strings.TrimSpace(ts.logKeyword))
	lvl := strings.ToLower(ts.logLevel)
	out := make([]deviceLogEntry, 0, len(ts.logEntries))
	for _, e := range ts.logEntries {
		if proc != "" && !strings.Contains(strings.ToLower(e.Process), proc) {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(e.Message), kw) && !strings.Contains(strings.ToLower(e.Process), kw) {
			continue
		}
		if lvl != "" && strings.ToLower(e.Level) != lvl {
			if !(lvl == "error" && strings.ToLower(e.Level) == "fault") {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

func filteredLogLines(ts *pluginToolState) []string {
	entries := filteredLogEntries(ts)
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, formatLogEntry(e))
	}
	return out
}

func formatLogEntry(e deviceLogEntry) string {
	var b strings.Builder
	if e.Time != "" {
		b.WriteString(e.Time)
		b.WriteByte(' ')
	}
	if e.Process != "" {
		b.WriteByte('[')
		b.WriteString(e.Process)
		b.WriteString("] ")
	}
	b.WriteString(e.Message)
	return b.String()
}

func (a *app) drawSimEnvToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	m := L()
	ui.DynamicOn(func() uint64 {
		owner.sigs.track()
		return ts.loadedSeq
	}, func(_ uint64) {
		ui.Column().Style(style.Gap(12)).Children(func() {
			// 外观模式 + 状态栏
			owner.reactive(func() {
				_, pal := curPalette()
				ui.Column().Style(style.Gap(6)).Children(func() {
					mutedText(m.DeviceSimAppearance())
					ui.Row().Style(style.Gap(6)).Children(func() {
						lightBtn := textButton(m.DeviceSimLight()).Key("sim-app-light").Disabled(ts.busy)
						if ts.simAppearance == "light" {
							lightBtn.Style(style.Background(pal.tint))
						}
						lightBtn.OnClick(func() {
							owner.runDeviceToolAction(ts, "appearance", map[string]string{"mode": "light"}, true, func(_ json.RawMessage) {
								ts.simAppearance = "light"
							})
						})
						darkBtn := textButton(m.DeviceSimDark()).Key("sim-app-dark").Disabled(ts.busy)
						if ts.simAppearance == "dark" {
							darkBtn.Style(style.Background(pal.tint))
						}
						darkBtn.OnClick(func() {
							owner.runDeviceToolAction(ts, "appearance", map[string]string{"mode": "dark"}, true, func(_ json.RawMessage) {
								ts.simAppearance = "dark"
							})
						})
					})
				})

				ui.Column().Style(style.Gap(6)).Children(func() {
					mutedText(m.DeviceSimStatusBar())
					ui.Row().Style(style.Gap(6)).Children(func() {
						cleanBtn := textButton(m.DeviceSimStatusBarClean()).Key("sim-sb-clean").Disabled(ts.busy)
						if ts.simStatusClean {
							cleanBtn.Style(style.Background(pal.tint))
						}
						cleanBtn.OnClick(func() {
							owner.runDeviceToolAction(ts, "status_bar", map[string]string{"mode": "clean"}, true, func(_ json.RawMessage) {
								ts.simStatusClean = true
							})
						})
						textButton(m.DeviceSimStatusBarReset()).Key("sim-sb-reset").Disabled(ts.busy).OnClick(func() {
							owner.runDeviceToolAction(ts, "status_bar", map[string]string{"mode": "clear"}, true, func(_ json.RawMessage) {
								ts.simStatusClean = false
							})
						})
					})
				})
			})

			hline()

			// 模拟定位
			ui.Column().Style(style.Gap(6)).Children(func() {
				mutedText(m.DeviceSimLocation())
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						fieldInput(&ts.simLat, m.DeviceSimLat()).Key("sim-lat")
					})
					ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						fieldInput(&ts.simLng, m.DeviceSimLng()).Key("sim-lng")
					})
					owner.reactive(func() {
						accentButton(m.DeviceToolApply()).Key("sim-loc-apply").Disabled(ts.busy).OnClick(func() {
							owner.runDeviceToolAction(ts, "location", map[string]string{
								"lat": strings.TrimSpace(ts.simLat),
								"lng": strings.TrimSpace(ts.simLng),
							}, true, nil)
						})
						textButton(m.DeviceToolClear()).Key("sim-loc-clear").Disabled(ts.busy).OnClick(func() {
							owner.runDeviceToolAction(ts, "location", map[string]string{"action": "clear"}, true, func(_ json.RawMessage) {
								ts.simLat, ts.simLng = "", ""
								ts.loadedSeq++
							})
						})
					})
				})
			})

			hline()

			// Face ID 生物识别模拟
			owner.reactive(func() {
				_, pal := curPalette()
				ui.Column().Style(style.Gap(6)).Children(func() {
					mutedText(m.DeviceSimFaceID())
					ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
						enrollBtn := textButton(m.DeviceSimFaceIDEnroll()).Key("sim-fid-enroll").Disabled(ts.busy)
						if ts.simFaceIDEnrolled {
							enrollBtn.Style(style.Background(pal.tint))
						}
						enrollBtn.OnClick(func() {
							next := !ts.simFaceIDEnrolled
							owner.runDeviceToolAction(ts, "biometric", map[string]any{"action": "enroll", "enrolled": next}, true, func(_ json.RawMessage) {
								ts.simFaceIDEnrolled = next
							})
						})
						textButton(m.DeviceSimFaceIDMatch()).Key("sim-fid-match").Disabled(ts.busy).OnClick(func() {
							owner.runDeviceToolAction(ts, "biometric", map[string]any{"action": "match"}, true, nil)
						})
						textButton(m.DeviceSimFaceIDNonMatch()).Key("sim-fid-nomatch").Disabled(ts.busy).OnClick(func() {
							owner.runDeviceToolAction(ts, "biometric", map[string]any{"action": "non_match"}, true, nil)
						})
					})
				})
			})

			hline()

			// 隐私权限重置 + 抓包根证书导入
			ui.Column().Style(style.Gap(6)).Children(func() {
				mutedText(m.DeviceSimPrivacy())
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						fieldInput(&ts.simPrivacyBundle, m.DeviceSimPrivacyBundle()).Key("sim-priv-bundle")
					})
					owner.reactive(func() {
						textButton(m.DeviceSimPrivacyResetAll()).Key("sim-priv-reset").Disabled(ts.busy).OnClick(func() {
							owner.runDeviceToolAction(ts, "privacy", map[string]string{
								"action":  "reset",
								"service": "all",
								"bundle":  strings.TrimSpace(ts.simPrivacyBundle),
							}, true, nil)
						})
					})
				})
			})

			owner.reactive(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					mutedText(m.DeviceSimCert(), style.Grow(1))
					textButton(m.DeviceSimInstallCert()).Key("sim-add-cert").Disabled(ts.busy).OnClick(func() {
						parent := cmp.Or(ts.hostWin, owner.win)
						go func() {
							paths, err := openDialog(mygo.OpenDialogOptions{
								Parent:      parent,
								Title:       m.DeviceSimInstallCert(),
								ButtonLabel: m.DeviceSimInstallCert(),
								Filters:     []mygo.FileFilter{{Name: "Certificate", Extensions: []string{"cer", "crt", "pem", "der"}}},
							})
							if err != nil || len(paths) == 0 {
								return
							}
							owner.runOnMain(func() {
								if owner.pluginDev.tool != ts {
									return
								}
								owner.runDeviceToolAction(ts, "add_cert", map[string]string{"path": paths[0]}, true, func(raw json.RawMessage) {
									var r struct {
										Notice string `json:"notice"`
									}
									if json.Unmarshal(raw, &r) == nil && r.Notice != "" {
										ts.notice = r.Notice
									}
								})
							})
						}()
					})
				})
			})
		})
	})
}

func (a *app) drawRunnerToolBody(ts *pluginToolState) {
	owner := a.windowOwner()
	m := L()
	idScroll := ui.NewScrollState()

	owner.reactive(func() {
		_, pal := curPalette()
		statusLabel := m.DeviceRunnerStatusStopped()
		statusColor := style.Palette.TextMuted
		if ts.runnerRunning {
			statusLabel = m.DeviceRunnerStatusRunning()
			if ts.runnerPort > 0 {
				statusLabel = fmt.Sprintf("%s (127.0.0.1:%d)", statusLabel, ts.runnerPort)
			}
			statusColor = style.Palette.Accent
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			smallText(statusLabel, statusColor, style.Grow(1), style.SingleLine(true), style.Ellipsis("…"))
			if ts.runnerProfileDaysLeft > 0 && ts.runnerProfileDaysLeft <= 14 {
				fg := style.Palette.TextMuted
				if ts.runnerProfileDaysLeft <= 2 {
					fg = style.Palette.Warning
				}
				smallText(m.DeviceRunnerProfileDaysLeft(ts.runnerProfileDaysLeft), fg, style.NoShrink(true))
			}
			if ts.runnerRunning {
				textButton(m.DeviceRunnerStop()).Key("runner-stop").Disabled(ts.busy).OnClick(func() {
					owner.runDeviceToolAction(ts, "stop", nil, true, func(_ json.RawMessage) {
						ts.runnerRunning = false
						ts.runnerPort = 0
						ts.runnerActiveTeamID = ""
						ts.runnerActiveBundleID = ""
					})
				})
			}
		})
		if ts.sess != nil {
			ui.Dynamic(func() {
				ts.sess.trackState()
				if ts.sess.busyMessage != "" {
					smallText(errtext.Message(ts.sess.busyMessage), style.Palette.Accent)
				}
			})
		}

		if len(ts.runnerChecks) > 0 {
			needXcodeBtn := false
			ui.Column().Style(style.Gap(4)).Children(func() {
				mutedText(m.DeviceRunnerPreflight())
				for _, item := range ts.runnerChecks {
					ch := item
					if ch.Status == "fail" && (ch.ID == "xcode" || ch.ID == "signing") {
						needXcodeBtn = true
					}
					badge := "✓"
					badgeColor := style.Palette.Accent
					if ch.Status == "warn" {
						badge = "!"
						badgeColor = style.Palette.Warning
					} else if ch.Status == "fail" {
						badge = "✕"
						badgeColor = style.Palette.Danger
					}
					ui.Column().Style(style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							smallText(badge, badgeColor, style.NoShrink(true))
							smallText(errtext.Message(ch.Label), style.Palette.Text, style.NoShrink(true))
							if ch.Detail != "" {
								smallText(errtext.Message(ch.Detail), style.Palette.TextMuted, style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
							}
						})
						if ch.Fix != "" {
							smallText(errtext.Message(ch.Fix), style.Palette.Danger, style.Padding(0, 0, 0, 16))
						}
					})
				}
				if needXcodeBtn {
					ui.Row().Style(style.Gap(6), style.Padding(2, 0, 0, 0)).Children(func() {
						textButton(m.DeviceRunnerOpenXcode()).Key("runner-open-xcode").Disabled(ts.busy).OnClick(func() {
							owner.runDeviceToolAction(ts, "open_xcode", nil, false, nil)
						})
					})
				}
			})
		}

		ui.Column().Style(style.Gap(6)).Children(func() {
			mutedText(m.DeviceRunnerIdentities())
			if len(ts.runnerTeams) == 0 {
				smallText(m.DeviceRunnerNoIdentities(), style.Palette.TextMuted)
			} else {
				ui.ScrollView().Key("runner-id-list").TrackScroll(idScroll).Style(style.MaxHeight(sz(132)), style.Margin(0, -dialogPad)).Children(func() {
					ui.Column().Style(style.Gap(2), style.Padding(0, dialogPad)).Children(func() {
						for _, item := range ts.runnerTeams {
							tm := item
							selected := ts.runnerTeamID != "" && strings.EqualFold(ts.runnerTeamID, tm.TeamID)
							row := toolListRow("runner-team-"+tm.TeamID, 8, pal)
							if selected {
								row.Style(style.Background(pal.tint))
							}
							row.Children(func() {
								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
									bodyText(cmp.Or(tm.Name, tm.TeamID), style.SingleLine(true), style.Ellipsis("…"))
									metaParts := []string{tm.TeamID}
									if tm.Free {
										metaParts = append(metaParts, m.DeviceRunnerFreeTeam())
									} else if tm.TeamType != "" && tm.TeamType != "Keychain" {
										metaParts = append(metaParts, tm.TeamType)
									}
									if tm.HasCert && tm.NotAfter != "" {
										metaParts = append(metaParts, tm.NotAfter)
									} else if !tm.HasCert {
										metaParts = append(metaParts, m.DeviceRunnerAutoSign())
									}
									mutedText(strings.Join(metaParts, " · "), style.SingleLine(true), style.Ellipsis("…"))
								})
							})
							row.OnClick(func() {
								ts.runnerTeamID = tm.TeamID
								ts.runnerCertSHA1 = tm.CertSHA1
								ts.runnerCertName = tm.Name
								if ts.runnerBundleID == "" || strings.HasPrefix(ts.runnerBundleID, "app.posse.iosrunner") {
									ts.runnerBundleID = "app.posse.iosrunner." + strings.ToLower(tm.TeamID)
								}
								ts.runnerDirty = true
								ts.loadedSeq++
								owner.markDirty()
							})
						}
					})
				})
			}
		})
	})

	hline()

	ui.DynamicOn(func() uint64 {
		owner.sigs.track()
		return ts.loadedSeq
	}, func(_ uint64) {
		ui.Column().Style(style.Gap(8)).Children(func() {
			onEdit := func() {
				ts.runnerDirty = true
				owner.markDirty()
			}
			fieldInputSig(ptrSignal(&ts.runnerTeamID, onEdit), m.DeviceRunnerTeamID()).Key("runner-team-id")
			fieldInputSig(ptrSignal(&ts.runnerBundleID, onEdit), m.DeviceRunnerBundleID()).Key("runner-bundle-id")
			smallText(m.DeviceRunnerHint(), style.Palette.TextMuted)
			owner.reactive(func() {
				buildPayload := func(force bool) map[string]any {
					team := strings.TrimSpace(ts.runnerTeamID)
					certSHA1 := ""
					certName := ""
					// 仅当手动编辑后的 TeamID 与当前缓存证书所属 Team 仍一致时才附带指纹，避免手改 Team 携带旧指纹错配。
					for _, tm := range ts.runnerTeams {
						if strings.EqualFold(tm.TeamID, team) {
							certSHA1 = strings.TrimSpace(tm.CertSHA1)
							certName = strings.TrimSpace(tm.Name)
							break
						}
					}
					return map[string]any{
						"teamId":       team,
						"bundleId":     strings.TrimSpace(ts.runnerBundleID),
						"certSha1":     certSHA1,
						"certName":     certName,
						"forceRebuild": force,
					}
				}
				curTeam := strings.TrimSpace(ts.runnerTeamID)
				curBundle := strings.TrimSpace(ts.runnerBundleID)
				if curBundle == "" && curTeam != "" {
					curBundle = "app.posse.iosrunner." + strings.ToLower(curTeam)
				}
				configChanged := !strings.EqualFold(curTeam, strings.TrimSpace(ts.runnerActiveTeamID)) ||
					!strings.EqualFold(curBundle, strings.TrimSpace(ts.runnerActiveBundleID))
				ui.Row().Style(style.Gap(8), style.Wrap(true), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
					pressable(textButton(m.DeviceRunnerSave())).Key("runner-save").Disabled(ts.busy).OnClick(func() {
						owner.runDeviceToolAction(ts, "save", buildPayload(false), true, func(_ json.RawMessage) {
							owner.reloadPluginTool(ts)
						})
					})
					pressable(textButton(m.DeviceRunnerRebuild())).Key("runner-rebuild").Disabled(ts.busy).OnClick(func() {
						owner.runDeviceToolAction(ts, "start", buildPayload(true), true, func(_ json.RawMessage) {
							owner.reloadPluginTool(ts)
						})
					})
					if !ts.runnerRunning || configChanged {
						pressable(accentButton(m.DeviceRunnerBuildAndStart())).Key("runner-start").Disabled(ts.busy).OnClick(func() {
							owner.runDeviceToolAction(ts, "start", buildPayload(false), true, func(_ json.RawMessage) {
								owner.reloadPluginTool(ts)
							})
						})
					}
				})
			})
		})
	})
}
