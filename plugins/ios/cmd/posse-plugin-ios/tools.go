package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"posse/internal/plugin"
	"posse/plugins/ios/internal/iossim"
)

type simEnvState struct {
	StatusClean    bool
	FaceIDEnrolled bool
	Lat            string
	Lng            string
}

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
	ls := s.logStreams[udid]
	delete(s.logStreams, udid)
	s.mu.Unlock()
	if ls != nil {
		ls.Close()
	}
}

func (s *iosPluginServer) stopAllLogStreams() {
	s.logOpMu.Lock()
	defer s.logOpMu.Unlock()
	s.mu.Lock()
	all := make([]*iossim.LogStream, 0, len(s.logStreams))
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
		s.logStreams[udid] = ls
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
		ls := s.logStreams[udid]
		s.mu.Unlock()
		// 严禁在流已停止后由在途 poll 隐式重建，杜绝关窗后子进程孤儿泄漏。
		if ls == nil {
			return map[string]any{"entries": []iossim.LogEntry{}, "seq": uint64(0), "stopped": true}, nil
		}
		if ls.ProcessFilter() != wantProc {
			ls.Close()
			next, err := tc.StartLogStream(context.Background(), udid, wantProc)
			if err != nil {
				s.mu.Lock()
				delete(s.logStreams, udid)
				s.mu.Unlock()
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.mu.Lock()
			s.logStreams[udid] = next
			s.mu.Unlock()
			entries, seq := next.Poll(0)
			return map[string]any{"entries": entries, "seq": seq, "reset": true}, nil
		}
		entries, seq := ls.Poll(d.AfterSeq)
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
