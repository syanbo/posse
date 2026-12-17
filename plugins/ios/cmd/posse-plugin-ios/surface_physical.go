package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"posse/internal/plugin"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iosrunner"
)

type rawTouchPt struct {
	x   float64
	y   float64
	tMs int
}

type pointerTrail struct {
	startAt   time.Time
	startX    float64
	startY    float64
	maxDistPx float64
	points    []rawTouchPt
}

type physicalGestureAgg struct {
	mu          sync.Mutex
	closed      bool
	pointers    map[int]*pointerTrail
	lifted      []*pointerTrail
	hadTwoFing  bool
	scrollX     float64
	scrollY     float64
	scrollDX    float64
	scrollDY    float64
	scrollW     int
	scrollH     int
	scrollTimer *time.Timer
	execCh      chan func()
	stopCh      chan struct{}
	stopOnce    sync.Once
}

func newPhysicalGestureAgg() *physicalGestureAgg {
	g := &physicalGestureAgg{
		pointers: map[int]*pointerTrail{},
		execCh:   make(chan func(), 16),
		stopCh:   make(chan struct{}),
	}
	go func() {
		for {
			select {
			case <-g.stopCh:
				return
			case fn := <-g.execCh:
				fn()
			}
		}
	}()
	return g
}

func (g *physicalGestureAgg) close() {
	if g == nil {
		return
	}
	g.stopOnce.Do(func() {
		g.mu.Lock()
		g.closed = true
		if g.scrollTimer != nil {
			g.scrollTimer.Stop()
			g.scrollTimer = nil
		}
		clear(g.pointers)
		g.lifted = nil
		g.hadTwoFing = false
		g.mu.Unlock()
		close(g.stopCh)
	})
}

// enqueue 安全投递串行手势任务；绝不关闭 execCh，避免关窗与在途触控/滚轮定时器竞态触发 send on closed channel。
func (g *physicalGestureAgg) enqueue(fn func()) {
	if g == nil {
		return
	}
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return
	}
	select {
	case <-g.stopCh:
	case g.execCh <- fn:
	default:
	}
}

// decimateDragPath 将离散采样轨迹抽稀为 2..maxPts 个点（常规拖曳保持 12..20 点），始终保留首尾点并钳制总时长 <= 1500ms。
func decimateDragPath(pts []iosrunner.PathPoint, maxPts int) []iosrunner.PathPoint {
	if len(pts) <= 2 {
		return clampPathDuration(pts)
	}
	if maxPts < 2 {
		maxPts = 16
	}
	var out []iosrunner.PathPoint
	if len(pts) <= maxPts {
		out = append([]iosrunner.PathPoint(nil), pts...)
	} else {
		out = make([]iosrunner.PathPoint, 0, maxPts)
		last := len(pts) - 1
		for i := range maxPts {
			idx := i * last / (maxPts - 1)
			out = append(out, pts[idx])
		}
	}
	return clampPathDuration(out)
}

func clampPathDuration(pts []iosrunner.PathPoint) []iosrunner.PathPoint {
	if len(pts) == 0 {
		return nil
	}
	base := pts[0].TMs
	span := pts[len(pts)-1].TMs - base
	if span < 40 {
		span = 40
	}
	const maxMs = 1500
	scale := 1.0
	if span > maxMs {
		scale = float64(maxMs) / float64(span)
	}
	out := make([]iosrunner.PathPoint, len(pts))
	for i, p := range pts {
		rel := max(0, p.TMs-base)
		t := int(math.Round(float64(rel) * scale))
		if i > 0 && t <= out[i-1].TMs {
			t = out[i-1].TMs + 8
		}
		if t > maxMs {
			t = maxMs
		}
		out[i] = iosrunner.PathPoint{X: p.X, Y: p.Y, TMs: t}
	}
	return out
}

func canvasToLogical(x, y float64, w, h int, sess *iosrunner.Session) (float64, float64) {
	sw, sh := 393.0, 852.0
	if sess != nil && sess.ScreenW > 0 && sess.ScreenH > 0 {
		sw, sh = sess.ScreenW, sess.ScreenH
	}
	// 横屏画面时自动对齐逻辑宽高朝向。
	if w > 0 && h > 0 && ((w > h && sw < sh) || (h > w && sh < sw)) {
		sw, sh = sh, sw
	}
	if w <= 0 || h <= 0 {
		return x, y
	}
	lx := x * sw / float64(w)
	ly := y * sh / float64(h)
	lx = max(0, min(sw, lx))
	ly = max(0, min(sh, ly))
	return lx, ly
}

func (s *iosPluginServer) physicalActionBanner(udid string) *plugin.SurfaceBanner {
	if s.runner != nil && s.runner.ActiveSession(udid) != nil {
		return nil
	}
	cfg, _ := iosrunner.LoadConfig(s.runnerDataDir())
	if strings.TrimSpace(cfg.TeamID) == "" {
		return &plugin.SurfaceBanner{
			Text:        "View-only (USB L1)",
			ActionLabel: "Enable Touch Control",
			ToolKind:    "runner",
			Tone:        "info",
		}
	}
	return &plugin.SurfaceBanner{
		Text:        "Touch control ready (tap to activate)",
		ActionLabel: "Runner Setup",
		ToolKind:    "runner",
		Tone:        "info",
	}
}

func (s *iosPluginServer) runnerDataDir() string {
	if s.runner != nil {
		return s.runner.DataDir()
	}
	return iosrunner.DefaultDataDir()
}

// enqueuePhysicalCancel 通过手势串行队列发送 POST /cancel，严格保证先于紧随其后的用户手势执行，避免快点反杀自己。
func (s *iosPluginServer) enqueuePhysicalCancel(surf *iosSurface, sess *iosrunner.Session) {
	if surf == nil || sess == nil || sess.Client == nil || surf.physGest == nil {
		return
	}
	surf.physGest.enqueue(func() {
		ctx, cancel := context.WithTimeout(surf.ctx, 500*time.Millisecond)
		defer cancel()
		_, _ = sess.Client.Cancel(ctx)
	})
}

func (s *iosPluginServer) triggerRunnerColdStart(surf *iosSurface) {
	if s.runner == nil || surf == nil {
		return
	}
	if s.runner.IsStarting(surf.udid) {
		return
	}
	go func() {
		s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
			st.BusyMessage = "Launching Posse Runner on iPhone…"
			st.BusyProgress = -1
		})
		ctx, cancel := context.WithTimeout(surf.ctx, 90*time.Second)
		defer cancel()
		_, err := s.runner.EnsureSession(ctx, surf.udid, func(msg string) {
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.BusyMessage = msg
				st.BusyProgress = -1
			})
		})
		s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
			st.BusyMessage = ""
			if err != nil {
				st.StatusMessage = err.Error()
				st.ActionBanner = s.physicalActionBanner(surf.udid)
			} else {
				st.StatusMessage = "Touch control active (L2)"
				st.ActionBanner = &plugin.SurfaceBanner{}
			}
		})
	}()
}

func (s *iosPluginServer) handlePhysicalSurfaceInput(ctx context.Context, surf *iosSurface, in plugin.SurfaceInput) (any, error) {
	switch in.Kind {
	case "drop":
		cli := iosdevice.NewClient("")
		var pkgs []string
		for _, p := range in.Paths {
			ext := strings.ToLower(filepath.Ext(p))
			if ext == ".app" || ext == ".ipa" {
				pkgs = append(pkgs, p)
			}
		}
		if len(pkgs) == 0 {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "drop an .ipa or .app package to install on physical iPhone"}
		}
		for _, p := range pkgs {
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.BusyMessage = fmt.Sprintf("Installing %s…", filepath.Base(p))
				st.BusyProgress = -1
			})
			err := cli.InstallApp(ctx, surf.udid, p)
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.BusyMessage = ""
				if err == nil {
					st.StatusMessage = fmt.Sprintf("Installed %s", filepath.Base(p))
				}
			})
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		}
		return map[string]bool{"ok": true}, nil

	case "touch":
		sess := s.runner.ActiveSession(surf.udid)
		if sess == nil {
			if in.Action == "down" {
				cfg, _ := iosrunner.LoadConfig(s.runnerDataDir())
				if strings.TrimSpace(cfg.TeamID) != "" {
					// 冷启动保护：按需拉起 Runner，但绝不回放触发冷启动的那次点击，避免误触页面按钮。
					s.triggerRunnerColdStart(surf)
				} else {
					surf.stateMu.Lock()
					notify := time.Since(surf.lastViewHintAt) >= 3*time.Second
					if notify {
						surf.lastViewHintAt = time.Now()
					}
					surf.stateMu.Unlock()
					if notify {
						s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
							st.StatusMessage = "View-only (USB L1)"
							st.ActionBanner = s.physicalActionBanner(surf.udid)
						})
					}
				}
			}
			return map[string]bool{"ok": true}, nil
		}

		sess.Touch()
		g := surf.physGest
		if g == nil {
			return map[string]bool{"ok": true}, nil
		}
		pid := in.PointerID
		if pid == 0 {
			pid = 1
		}
		w, h := in.Width, in.Height
		if w <= 0 || h <= 0 {
			surf.frameMu.RLock()
			w, h = surf.lastW, surf.lastH
			surf.frameMu.RUnlock()
		}

		switch in.Action {
		case "down":
			s.enqueuePhysicalCancel(surf, sess)
			g.mu.Lock()
			if g.closed {
				g.mu.Unlock()
				return map[string]bool{"ok": true}, nil
			}
			now := time.Now()
			if len(g.pointers) == 0 {
				g.lifted = nil
				g.hadTwoFing = false
			}
			g.pointers[pid] = &pointerTrail{
				startAt: now,
				startX:  float64(in.X),
				startY:  float64(in.Y),
				points:  []rawTouchPt{{x: float64(in.X), y: float64(in.Y), tMs: 0}},
			}
			if len(g.pointers)+len(g.lifted) >= 2 {
				g.hadTwoFing = true
			}
			g.mu.Unlock()

		case "move":
			g.mu.Lock()
			if !g.closed {
				if tr := g.pointers[pid]; tr != nil {
					dist := math.Hypot(float64(in.X)-tr.startX, float64(in.Y)-tr.startY)
					if dist > tr.maxDistPx {
						tr.maxDistPx = dist
					}
					tMs := int(time.Since(tr.startAt).Milliseconds())
					if len(tr.points) < 256 {
						tr.points = append(tr.points, rawTouchPt{x: float64(in.X), y: float64(in.Y), tMs: tMs})
					}
				}
			}
			g.mu.Unlock()

		case "cancel":
			// 失焦或系统取消手势时直接丢弃未提交缓冲，绝不向真机发送残缺轨迹。
			g.mu.Lock()
			clear(g.pointers)
			g.lifted = nil
			g.hadTwoFing = false
			g.mu.Unlock()

		case "up":
			g.mu.Lock()
			if g.closed {
				g.mu.Unlock()
				return map[string]bool{"ok": true}, nil
			}
			tr := g.pointers[pid]
			if tr != nil {
				dist := math.Hypot(float64(in.X)-tr.startX, float64(in.Y)-tr.startY)
				if dist > tr.maxDistPx {
					tr.maxDistPx = dist
				}
				tr.points = append(tr.points, rawTouchPt{x: float64(in.X), y: float64(in.Y), tMs: int(time.Since(tr.startAt).Milliseconds())})
				delete(g.pointers, pid)
			}
			var p1, p2 *pointerTrail
			twoFing := g.hadTwoFing
			if twoFing {
				if tr != nil {
					g.lifted = append(g.lifted, tr)
				}
				if len(g.pointers) > 0 {
					// 保留已抬起手指轨迹，待所有手指松开后统一提交双指捏合。
					g.mu.Unlock()
					return map[string]bool{"ok": true}, nil
				}
				if len(g.lifted) >= 2 {
					p1, p2 = g.lifted[0], g.lifted[1]
				}
				g.lifted = nil
				g.hadTwoFing = false
			} else {
				p1 = tr
			}
			g.mu.Unlock()

			if twoFing && p1 != nil && p2 != nil {
				s1x, s1y := canvasToLogical(p1.startX, p1.startY, w, h, sess)
				s2x, s2y := canvasToLogical(p2.startX, p2.startY, w, h, sess)
				e1 := p1.points[len(p1.points)-1]
				e2 := p2.points[len(p2.points)-1]
				e1x, e1y := canvasToLogical(e1.x, e1.y, w, h, sess)
				e2x, e2y := canvasToLogical(e2.x, e2.y, w, h, sess)
				d0 := math.Hypot(s2x-s1x, s2y-s1y)
				d1 := math.Hypot(e2x-e1x, e2y-e1y)
				if d0 >= 4 {
					cx, cy := (s1x+s2x)/2, (s1y+s2y)/2
					scale := max(0.2, min(5.0, d1/d0))
					durMs := max(120, min(1500, int(time.Since(p1.startAt).Milliseconds())))
					g.enqueue(func() {
						rctx, rcancel := context.WithTimeout(surf.ctx, 3*time.Second)
						defer rcancel()
						_ = sess.Client.Pinch(rctx, cx, cy, scale, durMs)
					})
				}
				return map[string]bool{"ok": true}, nil
			}

			if p1 == nil || len(p1.points) == 0 {
				return map[string]bool{"ok": true}, nil
			}
			durMs := int(time.Since(p1.startAt).Milliseconds())
			if durMs > 1500 {
				durMs = 1500
			}
			if p1.maxDistPx <= 6 {
				lx, ly := canvasToLogical(p1.startX, p1.startY, w, h, sess)
				if durMs < 450 {
					g.enqueue(func() {
						rctx, rcancel := context.WithTimeout(surf.ctx, 3*time.Second)
						defer rcancel()
						_ = sess.Client.Tap(rctx, lx, ly, false)
					})
				} else {
					g.enqueue(func() {
						rctx, rcancel := context.WithTimeout(surf.ctx, 3*time.Second)
						defer rcancel()
						_ = sess.Client.Press(rctx, lx, ly, durMs)
					})
				}
				return map[string]bool{"ok": true}, nil
			}
			pathPts := make([]iosrunner.PathPoint, 0, len(p1.points))
			for _, pt := range p1.points {
				lx, ly := canvasToLogical(pt.x, pt.y, w, h, sess)
				pathPts = append(pathPts, iosrunner.PathPoint{X: lx, Y: ly, TMs: pt.tMs})
			}
			decimated := decimateDragPath(pathPts, 18)
			g.enqueue(func() {
				rctx, rcancel := context.WithTimeout(surf.ctx, 4*time.Second)
				defer rcancel()
				_ = sess.Client.DragPath(rctx, decimated)
			})
		}
		return map[string]bool{"ok": true}, nil

	case "scroll":
		if in.Momentum {
			return map[string]bool{"ok": true}, nil
		}
		sess := s.runner.ActiveSession(surf.udid)
		if sess == nil || surf.physGest == nil {
			return map[string]bool{"ok": true}, nil
		}
		sess.Touch()
		g := surf.physGest
		w, h := in.Width, in.Height
		if w <= 0 || h <= 0 {
			surf.frameMu.RLock()
			w, h = surf.lastW, surf.lastH
			surf.frameMu.RUnlock()
		}
		needCancel := false
		g.mu.Lock()
		if g.closed {
			g.mu.Unlock()
			return map[string]bool{"ok": true}, nil
		}
		g.scrollX = float64(in.X)
		g.scrollY = float64(in.Y)
		g.scrollW = w
		g.scrollH = h
		g.scrollDX += in.DeltaX * 4
		g.scrollDY += in.DeltaY * 4
		if g.scrollTimer == nil {
			needCancel = true
			g.scrollTimer = time.AfterFunc(60*time.Millisecond, func() {
				g.mu.Lock()
				if g.closed {
					g.scrollTimer = nil
					g.mu.Unlock()
					return
				}
				x0, y0 := g.scrollX, g.scrollY
				dx, dy := g.scrollDX, g.scrollDY
				sw, sh := g.scrollW, g.scrollH
				g.scrollDX, g.scrollDY = 0, 0
				g.scrollTimer = nil
				g.mu.Unlock()
				if math.Hypot(dx, dy) < 2 {
					return
				}
				if x0 <= 0 && sw > 0 {
					x0 = float64(sw) / 2
				}
				if y0 <= 0 && sh > 0 {
					y0 = float64(sh) / 2
				}
				lx1, ly1 := canvasToLogical(x0, y0, sw, sh, sess)
				lx2, ly2 := canvasToLogical(x0+dx, y0+dy, sw, sh, sess)
				g.enqueue(func() {
					rctx, rcancel := context.WithTimeout(surf.ctx, 3*time.Second)
					defer rcancel()
					_ = sess.Client.Swipe(rctx, lx1, ly1, lx2, ly2, 180)
				})
			})
		}
		g.mu.Unlock()
		if needCancel {
			s.enqueuePhysicalCancel(surf, sess)
		}
		return map[string]bool{"ok": true}, nil

	case "text":
		sess := s.runner.ActiveSession(surf.udid)
		if sess == nil || in.Text == "" {
			return map[string]bool{"ok": true}, nil
		}
		sess.Touch()
		_, _ = sess.Client.Cancel(ctx)
		if _, err := sess.Client.Type(ctx, iosrunner.TypeRequest{Text: in.Text}); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	case "paste":
		if in.Action == "sync_only" || in.Text == "" {
			return map[string]bool{"ok": true}, nil
		}
		sess := s.runner.ActiveSession(surf.udid)
		if sess == nil {
			return map[string]bool{"ok": true}, nil
		}
		sess.Touch()
		_, _ = sess.Client.Cancel(ctx)
		if _, err := sess.Client.Type(ctx, iosrunner.TypeRequest{Text: in.Text}); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	case "key":
		sess := s.runner.ActiveSession(surf.udid)
		if sess == nil || in.Key == "" {
			return map[string]bool{"ok": true}, nil
		}
		sess.Touch()
		_, _ = sess.Client.Cancel(ctx)
		if err := sess.Client.Key(ctx, in.Key, ""); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	default:
		return map[string]bool{"ok": true}, nil
	}
}

func (s *iosPluginServer) handleRunnerTool(ctx context.Context, udid, action string, data json.RawMessage) (any, error) {
	dataDir := s.runnerDataDir()
	switch action {
	case "status", "get":
		cfg, _ := iosrunner.LoadConfig(dataDir)
		doc := iosrunner.RunDoctor(ctx, dataDir, udid)
		activeSess := s.runner.ActiveSession(udid)
		bundleID := cfg.BundleID
		if bundleID == "" && cfg.TeamID != "" {
			bundleID = iosrunner.DefaultBundleID(cfg.TeamID)
		}
		res := map[string]any{
			"teamId":      cfg.TeamID,
			"bundleId":    bundleID,
			"certSha1":    cfg.CertSHA1,
			"certName":    cfg.CertName,
			"teams":       doc.Teams,
			"checks":      doc.Checks,
			"doctorReady": doc.Ready,
			"running":     activeSess != nil,
			"starting":    s.runner.IsStarting(udid),
		}
		if activeSess != nil {
			res["port"] = activeSess.Port
		}
		return res, nil

	case "open_xcode":
		if err := exec.Command("open", "-a", "Xcode").Start(); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil

	case "save", "setup":
		var d struct {
			TeamID   string `json:"teamId"`
			BundleID string `json:"bundleId"`
			CertSHA1 string `json:"certSha1"`
			CertName string `json:"certName"`
		}
		if err := json.Unmarshal(data, &d); err != nil {
			return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
		}
		d.TeamID = strings.TrimSpace(d.TeamID)
		if err := iosrunner.ValidateTeamID(d.TeamID); err != nil {
			return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
		}
		d.BundleID = strings.TrimSpace(d.BundleID)
		if d.BundleID == "" {
			d.BundleID = iosrunner.DefaultBundleID(d.TeamID)
		}
		if err := iosrunner.ValidateBundleID(d.BundleID); err != nil {
			return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
		}
		cfg := iosrunner.Config{
			TeamID:   d.TeamID,
			BundleID: d.BundleID,
			CertSHA1: strings.TrimSpace(d.CertSHA1),
			CertName: strings.TrimSpace(d.CertName),
		}
		if err := iosrunner.SaveConfig(dataDir, cfg); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if surf := s.findSurfaceByUDID(udid); surf != nil && surf.physical {
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.ActionBanner = s.physicalActionBanner(surf.udid)
			})
		}
		return map[string]any{"ok": true, "teamId": cfg.TeamID, "bundleId": cfg.BundleID}, nil

	case "build", "start":
		var d struct {
			TeamID       string `json:"teamId"`
			BundleID     string `json:"bundleId"`
			CertSHA1     string `json:"certSha1"`
			CertName     string `json:"certName"`
			ForceRebuild bool   `json:"forceRebuild"`
		}
		_ = json.Unmarshal(data, &d)
		cfg, _ := iosrunner.LoadConfig(dataDir)
		if strings.TrimSpace(d.TeamID) != "" {
			cfg.TeamID = strings.TrimSpace(d.TeamID)
			if strings.TrimSpace(d.BundleID) != "" {
				cfg.BundleID = strings.TrimSpace(d.BundleID)
			} else if cfg.BundleID == "" {
				cfg.BundleID = iosrunner.DefaultBundleID(cfg.TeamID)
			}
			if strings.TrimSpace(d.CertSHA1) != "" {
				cfg.CertSHA1 = strings.TrimSpace(d.CertSHA1)
			}
			if strings.TrimSpace(d.CertName) != "" {
				cfg.CertName = strings.TrimSpace(d.CertName)
			}
			if err := iosrunner.ValidateTeamID(cfg.TeamID); err != nil {
				return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
			}
			if err := iosrunner.ValidateBundleID(cfg.BundleID); err != nil {
				return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
			}
			_ = iosrunner.SaveConfig(dataDir, cfg)
		}
		if action == "build" || d.ForceRebuild {
			res, err := iosrunner.Build(ctx, iosrunner.BuildSpec{
				DataDir:      dataDir,
				UDID:         udid,
				TeamID:       cfg.TeamID,
				BundleID:     cfg.BundleID,
				CertSHA1:     cfg.CertSHA1,
				ForceRebuild: d.ForceRebuild,
			})
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			if action == "build" {
				return res, nil
			}
		}
		sess, err := s.runner.EnsureSession(ctx, udid, nil)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if surf := s.findSurfaceByUDID(udid); surf != nil && surf.physical {
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.StatusMessage = "Touch control active (L2)"
				st.ActionBanner = &plugin.SurfaceBanner{}
			})
		}
		return map[string]any{
			"ok":       true,
			"running":  true,
			"port":     sess.Port,
			"teamId":   sess.TeamID,
			"bundleId": sess.BundleID,
		}, nil

	case "stop":
		s.runner.StopSession(udid)
		if surf := s.findSurfaceByUDID(udid); surf != nil && surf.physical {
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.StatusMessage = "Posse Runner stopped"
				st.ActionBanner = s.physicalActionBanner(surf.udid)
			})
		}
		return map[string]any{"ok": true, "running": false}, nil

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported runner action %q", action)}
	}
}
