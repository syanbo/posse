package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/plugin"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmirror"
	"posse/plugins/android/internal/androidruntime"
)

type deviceToolRequest struct {
	DeviceID string          `json:"deviceId"`
	Tool     string          `json:"tool"`   // "prefs", "files", "proxy", "hotspot", "apps", "touches", "reboot"
	Action   string          `json:"action"` // "get", "set", "list", "upload", "download", "mkdir", "rename", "delete", "copy", "preview", "clear", "launch", "stop", "uninstall", "install"
	Data     json.RawMessage `json:"data,omitempty"`
}

func (s *androidPluginServer) handleDeviceDisconnect(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string `json:"deviceId"`
		Serial   string `json:"serial"`
		Addr     string `json:"addr"`
	}
	_ = json.Unmarshal(raw, &p)
	target := cmp.Or(strings.TrimSpace(p.DeviceID), strings.TrimSpace(p.Serial), strings.TrimSpace(p.Addr))
	if target == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId or addr required"}
	}
	s.releaseDeviceResources(ctx, target)
	switch {
	case androidmirror.IsWirelessSerial(target):
		cli, err := s.bridge()
		if err != nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
		}
		if err := cli.Disconnect(ctx, target); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case strings.HasPrefix(target, "emulator-"):
		cli, err := s.bridge()
		if err != nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
		}
		if err := cli.ShutdownEmulator(ctx, target); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	default:
		if s.rt != nil {
			s.rt.SetDisconnected(target, true)
		}
	}
	s.notifyDeviceChanged(target)
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) handleDeviceShutdown(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string `json:"deviceId"`
		Serial   string `json:"serial"`
	}
	_ = json.Unmarshal(raw, &p)
	target := cmp.Or(strings.TrimSpace(p.DeviceID), strings.TrimSpace(p.Serial))
	if target == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	s.releaseDeviceResources(ctx, target)
	if !strings.HasPrefix(target, "emulator-") {
		if s.rt != nil {
			s.rt.SetDisconnected(target, true)
		}
		s.notifyDeviceChanged(target)
		return map[string]bool{"ok": true}, nil
	}
	cli, err := s.bridge()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	if err := cli.ShutdownEmulator(ctx, target); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	s.notifyDeviceChanged(target)
	return map[string]bool{"ok": true}, nil
}

// handleDeviceTool 统一承载 Android 溢出菜单/弹出卡片的设备工具后端（偏好/文件/代理/热点/应用/触点/重启）。
func (s *androidPluginServer) handleDeviceTool(ctx context.Context, raw json.RawMessage) (any, error) {
	var req deviceToolRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.Tool == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "tool is required"}
	}

	if req.Tool == "prefs" {
		return s.handlePrefsTool(req)
	}

	if req.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId is required"}
	}
	cli, err := s.bridge()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	dev := androiddevice.Device{Bridge: cli, Serial: req.DeviceID}

	switch req.Tool {
	case "files":
		switch req.Action {
		case "list", "":
			var p struct {
				Dir string `json:"dir"`
			}
			_ = json.Unmarshal(req.Data, &p)
			if p.Dir == "" {
				p.Dir = "/sdcard"
			}
			entries, err := dev.FilesRich(ctx, p.Dir)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]any{"dir": p.Dir, "entries": entries}, nil
		case "upload":
			var p struct {
				Source  string   `json:"source"`
				Sources []string `json:"sources"`
				Dir     string   `json:"dir"`
				Policy  string   `json:"policy"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Dir == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "source and dir required"}
			}
			sources := p.Sources
			if p.Source != "" {
				sources = append([]string{p.Source}, sources...)
			}
			if len(sources) == 0 {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "source required"}
			}
			if err := dev.EnsureDir(ctx, p.Dir); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			policy := androiddevice.ConflictPolicy(p.Policy)
			if policy == "" {
				policy = androiddevice.ConflictKeepBoth
			}
			for _, src := range sources {
				if _, err := dev.UploadWithPolicy(ctx, src, p.Dir, policy, nil); err != nil {
					return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
				}
			}
			return map[string]bool{"ok": true}, nil
		case "download":
			var p struct {
				Source      string `json:"source"`
				Destination string `json:"destination"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Source == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "source required"}
			}
			dst := p.Destination
			if dst == "" {
				homeDir, _ := os.UserHomeDir()
				outDir := filepath.Join(homeDir, "Downloads", "Posse")
				_ = os.MkdirAll(outDir, 0o755)
				dst = uniqueLocalDownloadPath(outDir, filepath.Base(p.Source))
			}
			if err := dev.Download(ctx, p.Source, dst); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]string{"destination": dst}, nil
		case "preview":
			var p struct {
				Source string `json:"source"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Source == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "source required"}
			}
			previewDir := filepath.Join(os.TempDir(), "posse-android-preview")
			_ = os.MkdirAll(previewDir, 0o700)
			dst := filepath.Join(previewDir, fmt.Sprintf("%d-%s", time.Now().UnixNano(), filepath.Base(p.Source)))
			if err := dev.Download(ctx, p.Source, dst); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]string{"path": dst}, nil
		case "mkdir":
			var p struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Path == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "path required"}
			}
			if err := dev.Mkdir(ctx, p.Path); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "rename":
			var p struct {
				Source      string `json:"source"`
				Destination string `json:"destination"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Source == "" || p.Destination == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "source and destination required"}
			}
			if err := dev.RenamePath(ctx, p.Source, p.Destination); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "copy":
			var p struct {
				Source      string `json:"source"`
				Destination string `json:"destination"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Source == "" || p.Destination == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "source and destination required"}
			}
			if err := dev.CopyPath(ctx, p.Source, p.Destination); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "delete":
			var p struct {
				Path  string   `json:"path"`
				Paths []string `json:"paths"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil {
				return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
			}
			targets := p.Paths
			if p.Path != "" {
				targets = append([]string{p.Path}, targets...)
			}
			if len(targets) == 0 {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "path required"}
			}
			for _, t := range targets {
				if err := dev.RemovePath(ctx, t); err != nil {
					return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
				}
			}
			return map[string]bool{"ok": true}, nil
		default:
			return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown files action %q", req.Action)}
		}

	case "proxy":
		switch req.Action {
		case "get", "":
			wp, err := dev.Proxy(ctx)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			cands, loopbackOnly, _ := androiddevice.MacProxyCandidates(ctx)
			return map[string]any{
				"proxy":        wp,
				"macProxies":   cands,
				"loopbackOnly": loopbackOnly,
			}, nil
		case "set":
			var p struct {
				Host   string `json:"host"`
				Port   string `json:"port"`
				Bypass string `json:"bypass"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil {
				return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
			}
			before, err := dev.Proxy(ctx)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			want := androiddevice.Proxy{Host: p.Host, Port: p.Port, Bypass: p.Bypass}
			if err := dev.SetProxy(ctx, before, want); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			after, _ := dev.Proxy(ctx)
			s.syncProxyBadge(req.DeviceID, strings.TrimSpace(after.Host) != "")
			return map[string]any{"ok": true, "proxy": after}, nil
		case "clear":
			before, err := dev.Proxy(ctx)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			if err := dev.SetProxy(ctx, before, androiddevice.Proxy{}); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			after, _ := dev.Proxy(ctx)
			s.syncProxyBadge(req.DeviceID, false)
			return map[string]any{"ok": true, "proxy": after}, nil
		case "settings":
			if err := dev.WiFiSettings(ctx); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		default:
			return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown proxy action %q", req.Action)}
		}

	case "hotspot":
		switch req.Action {
		case "get", "":
			cfg, err := dev.GetHotspot(ctx)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]any{
				"ssid":     cfg.SSID,
				"password": cfg.Password,
				"security": cfg.Security,
				"band":     cfg.Band,
				"enabled":  cfg.Enabled,
			}, nil
		case "set":
			var p struct {
				SSID     string `json:"ssid"`
				Password string `json:"password"`
				Security string `json:"security"`
				Band     string `json:"band"`
				Enabled  bool   `json:"enabled"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil {
				return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
			}
			cur, err := dev.GetHotspot(ctx)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			if p.SSID != "" {
				cur.SSID = p.SSID
			}
			if p.Security != "" {
				cur.Security = p.Security
			}
			if p.Band != "" {
				cur.Band = p.Band
			}
			if p.Security == "open" {
				cur.Password = ""
			} else if p.Password != "" {
				cur.Password = p.Password
			}
			updated, err := dev.UpdateHotspot(ctx, cur, p.Enabled)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]any{
				"ssid":     updated.SSID,
				"password": updated.Password,
				"security": updated.Security,
				"band":     updated.Band,
				"enabled":  updated.Enabled,
			}, nil
		case "settings":
			if err := dev.Hotspot(ctx); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		default:
			return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown hotspot action %q", req.Action)}
		}

	case "apps":
		switch req.Action {
		case "list", "":
			apps, err := dev.Apps(ctx)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			type appItem struct {
				Name     string `json:"name"`
				Package  string `json:"package"`
				Activity string `json:"activity"`
				System   bool   `json:"system"`
			}
			out := make([]appItem, 0, len(apps))
			for _, a := range apps {
				out = append(out, appItem{
					Name:     a.Label,
					Package:  a.Package,
					Activity: a.Activity,
					System:   a.System,
				})
			}
			return map[string]any{"apps": out}, nil
		case "launch":
			var p struct {
				Target string `json:"target"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Target == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "target required"}
			}
			if err := dev.LaunchTarget(ctx, p.Target); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "stop":
			var p struct {
				Package string `json:"package"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Package == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "package required"}
			}
			if err := dev.StopApp(ctx, p.Package); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "clear":
			var p struct {
				Package string `json:"package"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Package == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "package required"}
			}
			if err := dev.ClearAppData(ctx, p.Package); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "uninstall":
			var p struct {
				Package string `json:"package"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Package == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "package required"}
			}
			if err := dev.UninstallApp(ctx, p.Package); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "install":
			var p struct {
				Paths []string `json:"paths"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || len(p.Paths) == 0 {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "paths required"}
			}
			var results []androiddevice.InstallResult
			if err := dev.InstallPackages(ctx, p.Paths, func(r androiddevice.InstallResult) {
				results = append(results, r)
			}); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]any{"installed": results}, nil
		default:
			return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown apps action %q", req.Action)}
		}

	case "touches":
		switch req.Action {
		case "get", "":
			on, err := dev.Touches(ctx)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"enabled": on}, nil
		case "set":
			var p struct {
				Enabled bool `json:"enabled"`
			}
			_ = json.Unmarshal(req.Data, &p)
			if err := dev.SetTouches(ctx, p.Enabled); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"enabled": p.Enabled}, nil
		}

	case "reboot":
		if err := dev.Reboot(ctx); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	}

	return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown tool %q", req.Tool)}
}

func (s *androidPluginServer) syncProxyBadge(serial string, active bool) {
	if surf := s.findSurfaceBySerial(serial); surf != nil {
		surf.stateMu.Lock()
		surf.proxyActive = active
		surf.stateMu.Unlock()
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, ProxyActive: boolPtr(active)})
	}
}

func (s *androidPluginServer) handlePrefsTool(req deviceToolRequest) (any, error) {
	store := s.ensureStore()
	managedID := ""
	if req.DeviceID != "" && s.rt != nil {
		managedID = s.rt.ManagedIDForSerial(req.DeviceID)
	}
	switch req.Action {
	case "get", "":
		eff, hasOv := store.EffectivePrefs(managedID)
		return map[string]any{
			"qualityPreset":     eff.QualityPreset,
			"maxSize":           eff.MaxSize,
			"fps":               eff.FPS,
			"bitrateMbps":       eff.BitrateMbps,
			"audio":             eff.Audio,
			"audioVolume":       eff.AudioVolume,
			"clipboardMode":     eff.ClipboardMode,
			"touchFeedback":     eff.TouchFeedback,
			"showDeviceTouches": eff.ShowDeviceTouches,
			"hasDeviceOverride": hasOv,
		}, nil
	case "clear_override":
		if managedID != "" {
			_ = store.ClearDeviceOverride(managedID)
		}
		eff, _ := store.EffectivePrefs(managedID)
		return map[string]any{
			"qualityPreset":     eff.QualityPreset,
			"maxSize":           eff.MaxSize,
			"fps":               eff.FPS,
			"bitrateMbps":       eff.BitrateMbps,
			"audio":             eff.Audio,
			"audioVolume":       eff.AudioVolume,
			"clipboardMode":     eff.ClipboardMode,
			"touchFeedback":     eff.TouchFeedback,
			"showDeviceTouches": eff.ShowDeviceTouches,
			"hasDeviceOverride": false,
		}, nil
	case "set":
		var p struct {
			Scope         string   `json:"scope"` // "global" | "device"
			QualityPreset string   `json:"qualityPreset"`
			MaxSize       *int     `json:"maxSize,omitempty"`
			FPS           *int     `json:"fps,omitempty"`
			BitrateMbps   *float64 `json:"bitrateMbps,omitempty"`
			Audio         *bool    `json:"audio,omitempty"`
			ClipboardMode string   `json:"clipboardMode,omitempty"`
		}
		if err := json.Unmarshal(req.Data, &p); err != nil {
			return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
		}
		base, _ := store.EffectivePrefs(managedID)
		if p.Scope != "device" {
			base = store.Defaults()
		}
		if p.QualityPreset != "" {
			base.QualityPreset = p.QualityPreset
			if ms, f, br, ok := androidruntime.PresetValues(p.QualityPreset); ok {
				base.MaxSize, base.FPS, base.BitrateMbps = ms, f, br
			}
		} else if p.MaxSize != nil || p.FPS != nil || p.BitrateMbps != nil {
			base.QualityPreset = androidruntime.PresetCustom
		}
		if base.QualityPreset == androidruntime.PresetCustom {
			if p.MaxSize != nil && (*p.MaxSize == 0 || (*p.MaxSize >= 480 && *p.MaxSize <= 4096)) {
				base.MaxSize = *p.MaxSize
			}
			if p.FPS != nil && (*p.FPS == 0 || (*p.FPS >= 15 && *p.FPS <= 120)) {
				base.FPS = *p.FPS
			}
			if p.BitrateMbps != nil && *p.BitrateMbps >= 1 && *p.BitrateMbps <= 100 {
				base.BitrateMbps = *p.BitrateMbps
			}
		}
		if p.Audio != nil {
			base.Audio = *p.Audio
		}
		if p.ClipboardMode != "" {
			base.ClipboardMode = p.ClipboardMode
		}
		base = androidruntime.NormalizePrefs(base)
		hasOv := false
		if p.Scope == "device" && managedID != "" {
			ov := androidruntime.DeviceOverride{
				QualityPreset:     &base.QualityPreset,
				MaxSize:           &base.MaxSize,
				FPS:               &base.FPS,
				BitrateMbps:       &base.BitrateMbps,
				Audio:             &base.Audio,
				AudioVolume:       &base.AudioVolume,
				ClipboardMode:     &base.ClipboardMode,
				TouchFeedback:     &base.TouchFeedback,
				ShowDeviceTouches: &base.ShowDeviceTouches,
				AutoReconnectWiFi: &base.AutoReconnectWiFi,
			}
			_ = store.SetDeviceOverride(managedID, ov)
			hasOv = true
		} else {
			_ = store.SetDefaults(base)
			if managedID != "" {
				// 明确在全局作用域下应用时，清除该设备的旧单机覆盖，确保重连后立即生效。
				_ = store.ClearDeviceOverride(managedID)
			}
			s.mu.Lock()
			s.maxSize, s.fps, s.bitrate, s.audio = base.MaxSize, base.FPS, base.BitrateMbps, base.Audio
			s.mu.Unlock()
		}
		if surf := s.findSurfaceBySerial(req.DeviceID); surf != nil {
			s.notifyState(plugin.SurfaceState{
				SessionID:             surf.id,
				Ready:                 true,
				SettingsNeedReconnect: boolPtr(true),
			})
		}
		return map[string]any{
			"qualityPreset":     base.QualityPreset,
			"maxSize":           base.MaxSize,
			"fps":               base.FPS,
			"bitrateMbps":       base.BitrateMbps,
			"audio":             base.Audio,
			"audioVolume":       base.AudioVolume,
			"clipboardMode":     base.ClipboardMode,
			"touchFeedback":     base.TouchFeedback,
			"showDeviceTouches": base.ShowDeviceTouches,
			"hasDeviceOverride": hasOv,
		}, nil
	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown prefs action %q", req.Action)}
	}
}

func (s *androidPluginServer) toggleSurfaceAudio(surf *androidSurface) (bool, error) {
	if surf == nil || surf.media == nil {
		return false, fmt.Errorf("audio engine unavailable")
	}
	playing, _ := surf.media.Status()
	want := !playing
	if err := surf.media.SetPlayback(want); err != nil {
		return false, err
	}
	return want, nil
}

func guiRecordTxID(surfaceID string) string {
	return "gui-rec:" + surfaceID
}

func (s *androidPluginServer) toggleSurfaceRecord(surf *androidSurface) (any, error) {
	if surf == nil || surf.media == nil {
		return nil, fmt.Errorf("recording engine unavailable")
	}
	_, recording := surf.media.Status()
	if recording {
		surf.stateMu.Lock()
		path := surf.recordPath
		surf.stateMu.Unlock()
		err := surf.media.StopRecording()
		surf.stateMu.Lock()
		surf.recordPath = ""
		surf.recordAt = time.Time{}
		surf.stateMu.Unlock()
		s.conn.EndTransaction(guiRecordTxID(surf.id))
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, Recording: boolPtr(false), RecordingElapsedSec: 0})
		if err != nil {
			return nil, err
		}
		return plugin.CaptureResult{
			SessionID: surf.id,
			Kind:      "recording",
			Path:      path,
		}, nil
	}
	homeDir, _ := os.UserHomeDir()
	outDir := filepath.Join(homeDir, "Downloads", "Posse")
	_ = os.MkdirAll(outDir, 0o755)
	outPath := filepath.Join(outDir, fmt.Sprintf("Android-%s.mp4", time.Now().Format("20060102-150405")))
	if err := surf.media.StartRecording(outPath); err != nil {
		return nil, err
	}
	surf.stateMu.Lock()
	surf.recordPath = outPath
	surf.recordAt = time.Now()
	surf.stateMu.Unlock()
	s.conn.BeginTransaction(guiRecordTxID(surf.id), "recording")
	s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, Recording: boolPtr(true), RecordingElapsedSec: 1})
	return map[string]any{"recording": true}, nil
}

func uniqueLocalDownloadPath(dir, name string) string {
	target := filepath.Join(dir, name)
	if _, err := os.Lstat(target); os.IsNotExist(err) {
		return target
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i <= 999; i++ {
		cand := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Lstat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, time.Now().Unix(), ext))
}
