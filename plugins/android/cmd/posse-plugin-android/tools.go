package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/plugin"
	"posse/plugins/android/internal/androiddevice"
)

type deviceToolRequest struct {
	DeviceID string          `json:"deviceId"`
	Tool     string          `json:"tool"`   // "prefs", "files", "proxy", "hotspot", "apps", "touches", "reboot"
	Action   string          `json:"action"` // "get", "set", "list", "upload", "download", "clear", "launch", "stop", "install"
	Data     json.RawMessage `json:"data,omitempty"`
}

func (s *androidPluginServer) handleDeviceDisconnect(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Addr string `json:"addr"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Addr) == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "addr required"}
	}
	cli, err := s.bridge()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	if err := cli.Disconnect(ctx, strings.TrimSpace(p.Addr)); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	return map[string]bool{"ok": true}, nil
}

// handleDeviceTool 统一承载 Android 溢出菜单的设备工具后端（偏好/文件/代理/热点/应用/触点/重启）。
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
			entries, err := dev.Files(ctx, p.Dir)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			type fileItem struct {
				Name  string `json:"name"`
				Path  string `json:"path"`
				IsDir bool   `json:"isDir"`
			}
			out := make([]fileItem, 0, len(entries))
			for _, e := range entries {
				full := strings.TrimRight(p.Dir, "/") + "/" + e.Name
				if p.Dir == "/" {
					full = "/" + e.Name
				}
				out = append(out, fileItem{
					Name:  e.Name,
					Path:  full,
					IsDir: e.Directory,
				})
			}
			return map[string]any{"dir": p.Dir, "entries": out}, nil
		case "upload":
			var p struct {
				Source string `json:"source"`
				Dir    string `json:"dir"`
			}
			if err := json.Unmarshal(req.Data, &p); err != nil || p.Source == "" || p.Dir == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "source and dir required"}
			}
			if err := dev.EnsureDir(ctx, p.Dir); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			if err := dev.Upload(ctx, p.Source, p.Dir); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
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
				dst = filepath.Join(outDir, filepath.Base(p.Source))
			}
			if err := dev.Download(ctx, p.Source, dst); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]string{"destination": dst}, nil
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

func (s *androidPluginServer) handlePrefsTool(req deviceToolRequest) (any, error) {
	switch req.Action {
	case "get", "":
		s.mu.Lock()
		res := map[string]any{
			"maxSize":     s.maxSize,
			"fps":         s.fps,
			"bitrateMbps": s.bitrate,
			"audio":       s.audio,
		}
		s.mu.Unlock()
		return res, nil
	case "set":
		var p struct {
			MaxSize     int     `json:"maxSize"`
			FPS         int     `json:"fps"`
			BitrateMbps float64 `json:"bitrateMbps"`
			Audio       *bool   `json:"audio,omitempty"`
		}
		if err := json.Unmarshal(req.Data, &p); err != nil {
			return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
		}
		s.mu.Lock()
		if p.MaxSize >= 480 && p.MaxSize <= 2560 {
			s.maxSize = p.MaxSize
		}
		if p.FPS >= 15 && p.FPS <= 120 {
			s.fps = p.FPS
		}
		if p.BitrateMbps >= 1 && p.BitrateMbps <= 32 {
			s.bitrate = p.BitrateMbps
		}
		if p.Audio != nil {
			s.audio = *p.Audio
		}
		res := map[string]any{
			"maxSize":     s.maxSize,
			"fps":         s.fps,
			"bitrateMbps": s.bitrate,
			"audio":       s.audio,
		}
		s.mu.Unlock()
		return res, nil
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

func (s *androidPluginServer) toggleSurfaceRecord(surf *androidSurface) (any, error) {
	if surf == nil || surf.media == nil {
		return nil, fmt.Errorf("recording engine unavailable")
	}
	_, recording := surf.media.Status()
	if recording {
		path := surf.recordPath
		if err := surf.media.StopRecording(); err != nil {
			return nil, err
		}
		surf.recordPath = ""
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
	surf.recordPath = outPath
	return map[string]any{"recording": true, "path": outPath}, nil
}
