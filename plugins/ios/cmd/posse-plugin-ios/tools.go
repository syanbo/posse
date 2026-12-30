package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"posse/internal/plugin"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iossim"
)

type simEnvState struct {
	StatusClean    bool
	FaceIDEnrolled bool
	Lat            string
	Lng            string
}

type logStreamHandle interface {
	ProcessFilter() string
	Close()
}

type simLogHandle struct{ s *iossim.LogStream }

func (h *simLogHandle) ProcessFilter() string { return h.s.ProcessFilter() }
func (h *simLogHandle) Close()                { h.s.Close() }

type physLogHandle struct{ s *iosdevice.SyslogStream }

func (h *physLogHandle) ProcessFilter() string { return h.s.ProcessFilter() }
func (h *physLogHandle) Close()                { h.s.Close() }

func (s *iosPluginServer) getSimEnvState(udid string) simEnvState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.simEnv[udid]
}

func (s *iosPluginServer) updateSimEnvState(udid string, fn func(*simEnvState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.simEnv[udid]
	fn(&st)
	s.simEnv[udid] = st
}

func (s *iosPluginServer) stopLogStream(udid string) {
	s.logOpMu.Lock()
	defer s.logOpMu.Unlock()
	s.mu.Lock()
	var matched []logStreamHandle
	for k, ls := range s.logStreams {
		if iosdevice.SameUDID(k, udid) {
			matched = append(matched, ls)
			delete(s.logStreams, k)
		}
	}
	s.mu.Unlock()
	for _, ls := range matched {
		if ls != nil {
			ls.Close()
		}
	}
}

func (s *iosPluginServer) stopAllLogStreams() {
	s.logOpMu.Lock()
	defer s.logOpMu.Unlock()
	s.mu.Lock()
	all := make([]logStreamHandle, 0, len(s.logStreams))
	for k, ls := range s.logStreams {
		all = append(all, ls)
		delete(s.logStreams, k)
	}
	s.mu.Unlock()
	for _, ls := range all {
		ls.Close()
	}
}

func (s *iosPluginServer) handleDeviceTool(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string          `json:"deviceId"`
		Tool     string          `json:"tool"`
		Action   string          `json:"action"`
		Data     json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId and tool required"}
	}

	if phys, isPhys := s.findPhysicalDevice(ctx, p.DeviceID); isPhys {
		switch p.Tool {
		case "apps":
			return s.handlePhysicalAppsTool(ctx, phys.UDID, p.Action, p.Data)
		case "logs":
			return s.handlePhysicalLogsTool(ctx, phys.UDID, p.Action, p.Data)
		case "files":
			return s.handlePhysicalFilesTool(ctx, phys.UDID, p.Action, p.Data)
		case "runner":
			return s.handleRunnerTool(ctx, phys.UDID, p.Action, p.Data)
		default:
			return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported physical device tool %q", p.Tool)}
		}
	}

	tc, err := iossim.DiscoverToolchain("")
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}

	switch p.Tool {
	case "apps":
		return s.handleAppsTool(ctx, tc, p.DeviceID, p.Action, p.Data)
	case "logs":
		return s.handleLogsTool(tc, p.DeviceID, p.Action, p.Data)
	case "sim_env":
		return s.handleSimEnvTool(ctx, tc, p.DeviceID, p.Action, p.Data)
	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported tool %q", p.Tool)}
	}
}

func (s *iosPluginServer) handlePhysicalAppsTool(ctx context.Context, udid, action string, data json.RawMessage) (any, error) {
	cli := iosdevice.NewClient("")
	switch action {
	case "list":
		apps, err := cli.ListApps(ctx, udid)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		type appRow struct {
			Name     string `json:"name"`
			Package  string `json:"package"`
			Activity string `json:"activity"`
			System   bool   `json:"system"`
		}
		rows := make([]appRow, 0, len(apps))
		for _, a := range apps {
			name := a.Name
			if name == "" {
				name = a.BundleID
			}
			rows = append(rows, appRow{
				Name:    name,
				Package: a.BundleID,
				System:  a.System,
			})
		}
		canClear := false
		return map[string]any{
			"apps":             rows,
			"canClearData":     canClear,
			"canOpenContainer": false,
		}, nil

	case "install":
		var d struct {
			Paths []string `json:"paths"`
		}
		if err := json.Unmarshal(data, &d); err != nil || len(d.Paths) == 0 {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "paths required"}
		}
		for _, p := range d.Paths {
			if err := cli.InstallApp(ctx, udid, p); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		}
		return map[string]bool{"ok": true}, nil

	case "launch":
		var d struct {
			Target string `json:"target"`
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Target == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "target required"}
		}
		pid, err := cli.LaunchApp(ctx, udid, d.Target)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]any{"ok": true, "pid": pid}, nil

	case "stop":
		var d struct {
			Package string `json:"package"`
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Package == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "package required"}
		}
		if err := cli.TerminateApp(ctx, udid, d.Package); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	case "uninstall":
		var d struct {
			Package string `json:"package"`
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Package == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "package required"}
		}
		if err := cli.UninstallApp(ctx, udid, d.Package); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported apps action %q", action)}
	}
}

func (s *iosPluginServer) handlePhysicalLogsTool(ctx context.Context, udid, action string, data json.RawMessage) (any, error) {
	switch action {
	case "start":
		var d struct {
			Process string `json:"process"`
		}
		_ = json.Unmarshal(data, &d)
		s.logOpMu.Lock()
		defer s.logOpMu.Unlock()
		s.mu.Lock()
		old := s.logStreams[udid]
		delete(s.logStreams, udid)
		s.mu.Unlock()
		if old != nil {
			old.Close()
		}
		ss, err := iosdevice.StartSyslogStream(ctx, udid, d.Process)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		s.mu.Lock()
		s.logStreams[udid] = &physLogHandle{s: ss}
		s.mu.Unlock()
		entries, seq := ss.Poll(0)
		return map[string]any{"entries": entries, "seq": seq}, nil

	case "poll":
		var d struct {
			AfterSeq uint64 `json:"afterSeq"`
			Process  string `json:"process"`
		}
		_ = json.Unmarshal(data, &d)
		wantProc := strings.TrimSpace(d.Process)
		s.logOpMu.Lock()
		defer s.logOpMu.Unlock()
		s.mu.Lock()
		h := s.logStreams[udid]
		s.mu.Unlock()
		ph, ok := h.(*physLogHandle)
		if !ok || ph == nil {
			return map[string]any{"entries": []iosdevice.SyslogEntry{}, "seq": uint64(0), "stopped": true}, nil
		}
		if ph.ProcessFilter() != wantProc {
			ph.Close()
			next, err := iosdevice.StartSyslogStream(ctx, udid, wantProc)
			if err != nil {
				s.mu.Lock()
				delete(s.logStreams, udid)
				s.mu.Unlock()
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.mu.Lock()
			s.logStreams[udid] = &physLogHandle{s: next}
			s.mu.Unlock()
			entries, seq := next.Poll(0)
			return map[string]any{"entries": entries, "seq": seq, "reset": true}, nil
		}
		entries, seq := ph.s.Poll(d.AfterSeq)
		return map[string]any{"entries": entries, "seq": seq}, nil

	case "stop":
		s.stopLogStream(udid)
		return map[string]bool{"ok": true}, nil

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported logs action %q", action)}
	}
}

func (s *iosPluginServer) handlePhysicalFilesTool(ctx context.Context, udid, action string, data json.RawMessage) (any, error) {
	cli := iosdevice.NewClient("")
	switch action {
	case "list":
		var d struct {
			Dir string `json:"dir"`
		}
		_ = json.Unmarshal(data, &d)
		cleanDir := path.Clean("/" + strings.TrimSpace(d.Dir))
		kind, domainType, domainID, rel, err := parsePhysicalVirtualPath(cleanDir)
		if err != nil {
			return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
		}
		switch kind {
		case "root":
			entries := []iosdevice.FileEntry{
				{Name: "crashes", Path: "/crashes", IsDir: true},
				{Name: "containers", Path: "/containers", IsDir: true},
			}
			return map[string]any{
				"dir":      "/",
				"root":     "/",
				"readOnly": true,
				"hint":     "Read-only USB access: system crash logs (/crashes) and developer-signed app containers (/containers).",
				"entries":  entries,
			}, nil

		case "containers_root":
			apps, err := cli.ListApps(ctx, udid)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			var entries []iosdevice.FileEntry
			for _, a := range apps {
				if !a.ContainerAccessible {
					continue
				}
				entries = append(entries, iosdevice.FileEntry{
					Name:  a.BundleID,
					Path:  "/containers/" + a.BundleID,
					IsDir: true,
				})
			}
			hint := "Showing developer-signed apps with accessible sandbox containers."
			if len(entries) == 0 {
				hint = "No developer-signed apps found. iOS only exposes sandbox containers for apps built with a development certificate."
			}
			return map[string]any{
				"dir":      "/containers",
				"root":     "/",
				"readOnly": true,
				"hint":     hint,
				"entries":  entries,
			}, nil

		case "domain":
			items, err := cli.ListDomainFiles(ctx, udid, domainType, domainID, rel)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			basePrefix := "/crashes"
			if domainType == "appDataContainer" {
				basePrefix = "/containers/" + domainID
			}
			for i := range items {
				items[i].Path = path.Join(basePrefix, items[i].Path)
			}
			return map[string]any{"dir": cleanDir, "root": "/", "readOnly": true, "entries": items}, nil
		}
		return nil, &plugin.RPCError{Code: "bad_request", Message: "invalid virtual path"}

	case "preview", "download":
		var d struct {
			Source string `json:"source"`
		}
		if err := json.Unmarshal(data, &d); err != nil || strings.TrimSpace(d.Source) == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "source required"}
		}
		kind, domainType, domainID, rel, err := parsePhysicalVirtualPath(d.Source)
		if err != nil || kind != "domain" || rel == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "select a file under /crashes or /containers/<bundleId>"}
		}
		baseName := filepath.Base(rel)
		if baseName == "." || baseName == "/" || baseName == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "invalid file name"}
		}
		var dstPath, tmpDir string
		if action == "preview" {
			var terr error
			tmpDir, terr = os.MkdirTemp("", "posse-ios-preview-*")
			if terr != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: terr.Error()}
			}
			dstPath = filepath.Join(tmpDir, baseName)
		} else {
			homeDir, _ := os.UserHomeDir()
			outDir := filepath.Join(homeDir, "Downloads", "Posse")
			_ = os.MkdirAll(outDir, 0o755)
			dstPath = uniqueLocalDownloadPath(outDir, baseName)
		}
		if err := cli.CopyFromDomain(ctx, udid, domainType, domainID, rel, dstPath); err != nil {
			if tmpDir != "" {
				_ = os.RemoveAll(tmpDir)
			}
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if action == "preview" {
			return map[string]string{"path": dstPath}, nil
		}
		return map[string]string{"destination": dstPath}, nil

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported read-only files action %q", action)}
	}
}

func uniqueLocalDownloadPath(dir, name string) string {
	base := filepath.Base(name)
	if base == "" || base == "." || base == string(os.PathSeparator) {
		base = "download"
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	candidate := filepath.Join(dir, base)
	for i := 1; i < 10000; i++ {
		if _, err := os.Lstat(candidate); os.IsNotExist(err) {
			return candidate
		}
		candidate = filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, i, ext))
	}
	return candidate
}

func (s *iosPluginServer) handleAppsTool(ctx context.Context, tc iossim.Toolchain, udid, action string, data json.RawMessage) (any, error) {
	switch action {
	case "list":
		apps, err := tc.ListApps(ctx, udid)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		type appRow struct {
			Name     string `json:"name"`
			Package  string `json:"package"`
			Activity string `json:"activity"`
			System   bool   `json:"system"`
		}
		rows := make([]appRow, 0, len(apps))
		for _, a := range apps {
			name := a.Name
			if name == "" {
				name = a.BundleID
			}
			rows = append(rows, appRow{
				Name:    name,
				Package: a.BundleID,
				System:  a.Type == "system",
			})
		}
		canClear := false
		return map[string]any{
			"apps":             rows,
			"canClearData":     canClear,
			"canOpenContainer": true,
		}, nil

	case "install":
		var d struct {
			Paths []string `json:"paths"`
		}
		if err := json.Unmarshal(data, &d); err != nil || len(d.Paths) == 0 {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "paths required"}
		}
		for _, p := range d.Paths {
			if err := tc.Install(ctx, udid, p); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		}
		return map[string]bool{"ok": true}, nil

	case "launch":
		var d struct {
			Target string `json:"target"`
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Target == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "target required"}
		}
		pid, err := tc.Launch(ctx, udid, d.Target)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]any{"ok": true, "pid": pid}, nil

	case "stop":
		var d struct {
			Package string `json:"package"`
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Package == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "package required"}
		}
		if err := tc.Terminate(ctx, udid, d.Package); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	case "uninstall":
		var d struct {
			Package string `json:"package"`
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Package == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "package required"}
		}
		if err := tc.Uninstall(ctx, udid, d.Package); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	case "open_container":
		var d struct {
			Package string `json:"package"`
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Package == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "package required"}
		}
		dir, err := tc.AppContainer(ctx, udid, d.Package, "data")
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]string{"path": dir}, nil

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported apps action %q", action)}
	}
}

func (s *iosPluginServer) handleLogsTool(tc iossim.Toolchain, udid, action string, data json.RawMessage) (any, error) {
	switch action {
	case "start":
		var d struct {
			Process string `json:"process"`
		}
		_ = json.Unmarshal(data, &d)
		s.logOpMu.Lock()
		defer s.logOpMu.Unlock()
		s.mu.Lock()
		old := s.logStreams[udid]
		delete(s.logStreams, udid)
		s.mu.Unlock()
		if old != nil {
			old.Close()
		}
		ls, err := tc.StartLogStream(context.Background(), udid, d.Process)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		s.mu.Lock()
		s.logStreams[udid] = &simLogHandle{s: ls}
		s.mu.Unlock()
		entries, seq := ls.Poll(0)
		return map[string]any{"entries": entries, "seq": seq}, nil

	case "poll":
		var d struct {
			AfterSeq uint64 `json:"afterSeq"`
			Process  string `json:"process"`
		}
		_ = json.Unmarshal(data, &d)
		wantProc := strings.TrimSpace(d.Process)
		s.logOpMu.Lock()
		defer s.logOpMu.Unlock()
		s.mu.Lock()
		h := s.logStreams[udid]
		s.mu.Unlock()
		sh, ok := h.(*simLogHandle)
		// 严禁在流已停止后由在途 poll 隐式重建，杜绝关窗后子进程孤儿泄漏。
		if !ok || sh == nil {
			return map[string]any{"entries": []iossim.LogEntry{}, "seq": uint64(0), "stopped": true}, nil
		}
		if sh.ProcessFilter() != wantProc {
			sh.Close()
			next, err := tc.StartLogStream(context.Background(), udid, wantProc)
			if err != nil {
				s.mu.Lock()
				delete(s.logStreams, udid)
				s.mu.Unlock()
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.mu.Lock()
			s.logStreams[udid] = &simLogHandle{s: next}
			s.mu.Unlock()
			entries, seq := next.Poll(0)
			return map[string]any{"entries": entries, "seq": seq, "reset": true}, nil
		}
		entries, seq := sh.s.Poll(d.AfterSeq)
		return map[string]any{"entries": entries, "seq": seq}, nil

	case "stop":
		s.stopLogStream(udid)
		return map[string]bool{"ok": true}, nil

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported logs action %q", action)}
	}
}

func (s *iosPluginServer) handleSimEnvTool(ctx context.Context, tc iossim.Toolchain, udid, action string, data json.RawMessage) (any, error) {
	switch action {
	case "get":
		mode, err := tc.GetAppearance(ctx, udid)
		if err != nil || mode == "" {
			mode = "light"
		}
		st := s.getSimEnvState(udid)
		return map[string]any{
			"appearance":     mode,
			"statusClean":    st.StatusClean,
			"faceIdEnrolled": st.FaceIDEnrolled,
			"lat":            st.Lat,
			"lng":            st.Lng,
		}, nil

	case "appearance":
		var d struct {
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal(data, &d); err != nil || (d.Mode != "light" && d.Mode != "dark") {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "mode must be light or dark"}
		}
		if err := tc.SetAppearance(ctx, udid, d.Mode); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	case "status_bar":
		var d struct {
			Mode string `json:"mode"`
		}
		_ = json.Unmarshal(data, &d)
		if d.Mode == "clear" {
			if err := tc.StatusBarClear(ctx, udid); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.updateSimEnvState(udid, func(st *simEnvState) { st.StatusClean = false })
			return map[string]bool{"ok": true}, nil
		}
		if err := tc.StatusBarOverride(ctx, udid,
			"--time", "9:41",
			"--batteryState", "charged",
			"--batteryLevel", "100",
			"--wifiBars", "3",
			"--cellularBars", "4",
		); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		s.updateSimEnvState(udid, func(st *simEnvState) { st.StatusClean = true })
		return map[string]bool{"ok": true}, nil

	case "location":
		var d struct {
			Action string `json:"action"`
			Lat    string `json:"lat"`
			Lng    string `json:"lng"`
		}
		_ = json.Unmarshal(data, &d)
		if d.Action == "clear" {
			if err := tc.ClearLocation(ctx, udid); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.updateSimEnvState(udid, func(st *simEnvState) { st.Lat, st.Lng = "", "" })
			return map[string]bool{"ok": true}, nil
		}
		lat, err1 := strconv.ParseFloat(strings.TrimSpace(d.Lat), 64)
		lng, err2 := strconv.ParseFloat(strings.TrimSpace(d.Lng), 64)
		if err1 != nil || err2 != nil {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "invalid latitude or longitude"}
		}
		if err := tc.SetLocation(ctx, udid, lat, lng); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		s.updateSimEnvState(udid, func(st *simEnvState) { st.Lat, st.Lng = d.Lat, d.Lng })
		return map[string]bool{"ok": true}, nil

	case "biometric":
		var d struct {
			Action   string `json:"action"`
			Enrolled bool   `json:"enrolled"`
		}
		_ = json.Unmarshal(data, &d)
		switch d.Action {
		case "enroll":
			if err := tc.BiometricsEnroll(ctx, udid, d.Enrolled); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.updateSimEnvState(udid, func(st *simEnvState) { st.FaceIDEnrolled = d.Enrolled })
		case "match":
			if err := tc.Biometrics(ctx, udid, true); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		case "non_match":
			if err := tc.Biometrics(ctx, udid, false); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		default:
			return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported biometric action %q", d.Action)}
		}
		return map[string]bool{"ok": true}, nil

	case "privacy":
		var d struct {
			Action  string `json:"action"`
			Service string `json:"service"`
			Bundle  string `json:"bundle"`
		}
		_ = json.Unmarshal(data, &d)
		act := strings.TrimSpace(d.Action)
		if act == "" {
			act = "reset"
		}
		svc := strings.TrimSpace(d.Service)
		if svc == "" {
			svc = "all"
		}
		if err := tc.Privacy(ctx, udid, act, svc, strings.TrimSpace(d.Bundle)); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	case "add_cert":
		var d struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(data, &d); err != nil || strings.TrimSpace(d.Path) == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "certificate path required"}
		}
		if err := tc.AddRootCert(ctx, udid, d.Path); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]string{"notice": filepath.Base(d.Path)}, nil

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported sim_env action %q", action)}
	}
}
