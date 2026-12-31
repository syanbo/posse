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
	holdTimer *time.Timer
	longFired bool
}

const (
	defaultPhysicalHoldDelay   = 450 * time.Millisecond
	defaultPhysicalScrollDelay = 24 * time.Millisecond
	defaultPhysicalTextDelay   = 32 * time.Millisecond
	maxPhysicalTextBatchBytes  = 64
)

type physicalGestureAgg struct {
	mu          sync.Mutex
	closed      bool
	pointers    map[int]*pointerTrail
	lifted      []*pointerTrail
	hadTwoFing  bool
	holdDelay   time.Duration
	scrollDelay time.Duration
	textDelay   time.Duration

	// 滚轮 latest-wins 单槽合并：至多 1 个在途滑动 + 1 份最新增量，停手即停无惯性堆积。
	scrollPending  bool
	scrollInFlight bool
	scrollX        float64
	scrollY        float64
	scrollDX       float64
	scrollDY       float64
	scrollW        int
	scrollH        int
	scrollSess     *iosrunner.Session
	scrollDispatch func(x1, y1, x2, y2 float64, durMs int)
	scrollTimer    *time.Timer

	// 短窗文本合批：连续打字合并为单次 /type，并在 touch/key/paste 前强制刷盘保证顺序。
	textBuf      strings.Builder
	textTimer    *time.Timer
	textDispatch func(text string)

	execCh   chan func()
	stopCh   chan struct{}
	stopOnce sync.Once
}

func newPhysicalGestureAgg() *physicalGestureAgg {
	g := &physicalGestureAgg{
		pointers:    map[int]*pointerTrail{},
		holdDelay:   defaultPhysicalHoldDelay,
		scrollDelay: defaultPhysicalScrollDelay,
		textDelay:   defaultPhysicalTextDelay,
		execCh:      make(chan func(), 64),
		stopCh:      make(chan struct{}),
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

func (g *physicalGestureAgg) stopAllHoldTimersLocked() {
	for _, tr := range g.pointers {
		if tr != nil && tr.holdTimer != nil {
			tr.holdTimer.Stop()
			tr.holdTimer = nil
		}
	}
}

func (g *physicalGestureAgg) cancelPendingScrollLocked() {
	if g.scrollTimer != nil {
		g.scrollTimer.Stop()
		g.scrollTimer = nil
	}
	g.scrollPending = false
	g.scrollDX = 0
	g.scrollDY = 0
}

func (g *physicalGestureAgg) drainTextLocked() (string, func(string)) {
	if g.textTimer != nil {
		g.textTimer.Stop()
		g.textTimer = nil
	}
	if g.textBuf.Len() == 0 {
		return "", nil
	}
	str := g.textBuf.String()
	g.textBuf.Reset()
	fn := g.textDispatch
	return str, fn
}

func (g *physicalGestureAgg) close() {
	if g == nil {
		return
	}
	g.stopOnce.Do(func() {
		g.mu.Lock()
		g.closed = true
		g.stopAllHoldTimersLocked()
		g.cancelPendingScrollLocked()
		if g.textTimer != nil {
			g.textTimer.Stop()
			g.textTimer = nil
		}
		g.textBuf.Reset()
		clear(g.pointers)
		g.lifted = nil
		g.hadTwoFing = false
		g.mu.Unlock()
		close(g.stopCh)
	})
}

// enqueueLocked 在持有 g.mu 时无阻塞入队，消除“先清空缓冲/放锁再入队”导致的定时刷盘与并发按键乱序竞态。
func (g *physicalGestureAgg) enqueueLocked(fn func()) bool {
	if g == nil || g.closed {
		return false
	}
	select {
	case <-g.stopCh:
		return false
	case g.execCh <- fn:
		return true
	default:
		return false
	}
}

// enqueue 安全投递串行手势任务；绝不关闭 execCh，避免关窗与在途触控/滚轮定时器竞态触发 send on closed channel。
func (g *physicalGestureAgg) enqueue(fn func()) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	ok := g.enqueueLocked(fn)
	g.mu.Unlock()
	return ok
}

func (g *physicalGestureAgg) flushTextLocked() {
	str, fn := g.drainTextLocked()
	if str != "" && fn != nil {
		g.enqueueLocked(func() { fn(str) })
	}
}

// flushText 立即把尚未发出的短窗文本合批排入串行队列，保证随后的回车/退格/点击严格按序执行。
func (g *physicalGestureAgg) flushText() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if !g.closed {
		g.flushTextLocked()
	}
	g.mu.Unlock()
}

// runSync 刷盘文本、取消待发滚轮后将同步动作按严格 FIFO 排入串行手势队列执行，避免与文本/手势的 /cancel 竞态。
func (g *physicalGestureAgg) runSync(ctx context.Context, fn func() error) error {
	if g == nil {
		return fn()
	}
	resCh := make(chan error, 1)
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return context.Canceled
	}
	g.flushTextLocked()
	g.cancelPendingScrollLocked()
	ok := g.enqueueLocked(func() {
		resCh <- fn()
	})
	g.mu.Unlock()
	if !ok {
		return fmt.Errorf("gesture queue is busy")
	}
	select {
	case err := <-resCh:
		return err
	case <-g.stopCh:
		return context.Canceled
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *physicalGestureAgg) recordText(txt string, dispatch func(string)) {
	if g == nil || txt == "" || dispatch == nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.textBuf.WriteString(txt)
	g.textDispatch = dispatch
	if g.textBuf.Len() >= maxPhysicalTextBatchBytes {
		g.flushTextLocked()
	} else {
		delay := g.textDelay
		if delay <= 0 {
			delay = defaultPhysicalTextDelay
		}
		if g.textTimer != nil {
			g.textTimer.Reset(delay)
		} else {
			g.textTimer = time.AfterFunc(delay, g.flushText)
		}
	}
	g.mu.Unlock()
}

func (g *physicalGestureAgg) recordScroll(x, y, dx, dy float64, w, h int, sess *iosrunner.Session, onStart func(), dispatch func(x1, y1, x2, y2 float64, durMs int)) {
	if g == nil || dispatch == nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.flushTextLocked()
	wasIdle := !g.scrollPending && !g.scrollInFlight && g.scrollTimer == nil
	if wasIdle && onStart != nil {
		g.enqueueLocked(onStart)
	}
	g.scrollX = x
	g.scrollY = y
	g.scrollW = w
	g.scrollH = h
	g.scrollSess = sess
	g.scrollDispatch = dispatch
	maxDX := max(240.0, float64(w)*0.75)
	maxDY := max(240.0, float64(h)*0.75)
	g.scrollDX = max(-maxDX, min(maxDX, g.scrollDX+dx))
	g.scrollDY = max(-maxDY, min(maxDY, g.scrollDY+dy))
	g.scrollPending = true
	if !g.scrollInFlight && g.scrollTimer == nil {
		delay := g.scrollDelay
		if delay <= 0 {
			delay = defaultPhysicalScrollDelay
		}
		g.scrollTimer = time.AfterFunc(delay, g.flushScroll)
	}
	g.mu.Unlock()
}

func (g *physicalGestureAgg) flushScroll() {
	g.mu.Lock()
	if g.closed || g.scrollInFlight || !g.scrollPending {
		g.scrollTimer = nil
		g.mu.Unlock()
		return
	}
	x0, y0 := g.scrollX, g.scrollY
	dx, dy := g.scrollDX, g.scrollDY
	sw, sh := g.scrollW, g.scrollH
	sess := g.scrollSess
	dispatch := g.scrollDispatch
	g.scrollDX, g.scrollDY = 0, 0
	g.scrollPending = false
	g.scrollTimer = nil
	if math.Hypot(dx, dy) < 2 || dispatch == nil {
		g.mu.Unlock()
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
	dist := math.Hypot(lx2-lx1, ly2-ly1)
	durMs := int(math.Round(max(75.0, min(160.0, 65.0+dist*0.18))))
	g.scrollInFlight = true
	ok := g.enqueueLocked(func() {
		defer g.finishScroll()
		dispatch(lx1, ly1, lx2, ly2, durMs)
	})
	if !ok {
		g.scrollInFlight = false
	}
	g.mu.Unlock()
}

func (g *physicalGestureAgg) finishScroll() {
	g.mu.Lock()
	g.scrollInFlight = false
	if !g.closed && g.scrollPending && g.scrollTimer == nil {
		g.scrollTimer = time.AfterFunc(0, g.flushScroll)
	}
	g.mu.Unlock()
}

// compactTrailPoints 在高回报率鼠标超过 256 点时对历史前段偶数抽稀（保留首点与近期尾部密度），
// 避免硬截断丢弃松手前的真实末端轨迹。
func compactTrailPoints(pts []rawTouchPt) []rawTouchPt {
	if len(pts) < 256 {
		return pts
	}
	const tailKeep = 32
	headEnd := len(pts) - tailKeep
	out := make([]rawTouchPt, 0, headEnd/2+tailKeep+2)
	out = append(out, pts[0])
	for i := 2; i < headEnd; i += 2 {
		out = append(out, pts[i])
	}
	out = append(out, pts[headEnd:]...)
	return out
}

// prepareDragPath 按松手前 [tEnd-65ms, tEnd-15ms] 时间窗口估算末段速度：
// 快速列表甩动压缩回放时长至 [70ms, 220ms] 并动态限点数，停稳慢拖保留 1:1 原始节奏防止甩飞。
func prepareDragPath(pts []iosrunner.PathPoint) []iosrunner.PathPoint {
	if len(pts) <= 2 {
		return decimateDragPath(pts, 18)
	}
	tEnd := pts[len(pts)-1].TMs
	rawSpan := tEnd - pts[0].TMs
	if rawSpan <= 220 {
		return decimateDragPath(pts, max(3, min(18, max(70, rawSpan)/14)))
	}
	// 向前找 [tEnd-65ms, tEnd-15ms] 区间锚点计算末速，避开 up 事件与最后 move 坐标重合导致的假零速。
	endAnchor := pts[len(pts)-1]
	for i := len(pts) - 2; i >= 0; i-- {
		if tEnd-pts[i].TMs >= 15 {
			endAnchor = pts[i]
			break
		}
	}
	startAnchor := pts[0]
	for i := len(pts) - 2; i >= 0; i-- {
		if tEnd-pts[i].TMs >= 65 {
			startAnchor = pts[i]
			break
		}
	}
	// 再检查最后 50ms 窗口净位移：抬指前停稳则视为精准慢拖。
	var vEnd float64
	if dt := endAnchor.TMs - startAnchor.TMs; dt >= 10 {
		d := math.Hypot(endAnchor.X-startAnchor.X, endAnchor.Y-startAnchor.Y)
		vEnd = d * 1000.0 / float64(dt)
	}
	if vEnd >= 450 {
		targetMs := int(math.Round(max(70.0, min(220.0, float64(rawSpan)*0.35))))
		maxPts := max(3, min(18, targetMs/14))
		return decimateDragPathToDuration(pts, maxPts, targetMs)
	}
	return decimateDragPath(pts, 18)
}

func decimateDragPathToDuration(pts []iosrunner.PathPoint, maxPts, targetMs int) []iosrunner.PathPoint {
	sampled := decimateDragPath(pts, maxPts)
	if len(sampled) < 2 || targetMs <= 0 {
		return sampled
	}
	base := sampled[0].TMs
	span := sampled[len(sampled)-1].TMs - base
	if span <= targetMs {
		return sampled
	}
	scale := float64(targetMs) / float64(span)
	out := make([]iosrunner.PathPoint, len(sampled))
	for i, p := range sampled {
		rel := max(0, p.TMs-base)
		t := int(math.Round(float64(rel) * scale))
		if i > 0 && t <= out[i-1].TMs {
			t = out[i-1].TMs + 6
		}
		out[i] = iosrunner.PathPoint{X: p.X, Y: p.Y, TMs: t}
	}
	return out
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
			t = out[i-1].TMs + 6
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
	if sess != nil {
		if rw, rh, _ := sess.ScreenSize(); rw > 0 && rh > 0 {
			sw, sh = rw, rh
		}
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

func physicalLogicalScreen(surf *iosSurface, sess *iosrunner.Session) (float64, float64) {
	sw, sh := 393.0, 852.0
	if sess != nil {
		if rw, rh, _ := sess.ScreenSize(); rw > 0 && rh > 0 {
			sw, sh = rw, rh
		}
	}
	if surf != nil {
		surf.frameMu.RLock()
		fw, fh := surf.lastW, surf.lastH
		surf.frameMu.RUnlock()
		if fw > 0 && fh > 0 && ((fw > fh && sw < sh) || (fh > fw && sh < sw)) {
			sw, sh = sh, sw
		}
	}
	return sw, sh
}

// mapHostModsToRunnerMods 将宿主快捷键修饰位掩码映射为 PosseIOSRunner /key 的 mods 数组（Ctrl/Super 统一映射为 iOS Command）。
func mapHostModsToRunnerMods(mods uint32) []string {
	if mods == 0 {
		return nil
	}
	var out []string
	if mods&(hostModCtrl|hostModSuper) != 0 {
		out = append(out, "command")
	}
	if mods&hostModShift != 0 {
		out = append(out, "shift")
	}
	if mods&hostModAlt != 0 {
		out = append(out, "option")
	}
	return out
}

func (s *iosPluginServer) physicalActionBanner(udid string) *plugin.SurfaceBanner {
	if s.runner != nil && s.runner.ActiveSession(udid) != nil {
		// 返回非 nil 空结构体而非 nil，确保经 SurfaceState(omitempty) 序列化后能显式清空客户端旧提示条。
		return &plugin.SurfaceBanner{}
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
		Text:        "Touch control idle",
		ActionLabel: "Activate",
		ToolKind:    "runner",
		Tone:        "info",
	}
}

func (s *iosPluginServer) syncPhysicalRunnerBanner(udid string) {
	if strings.TrimSpace(udid) != "" {
		if surf := s.findSurfaceByUDID(udid); surf != nil && surf.physical {
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.ActionBanner = s.physicalActionBanner(surf.udid)
			})
		}
		return
	}
	// 全局配置变更且未指定 UDID（如 CLI runner setup）时，同步所有已打开的真机投屏窗。
	s.mu.Lock()
	var list []*iosSurface
	for _, surf := range s.surfaces {
		if surf != nil && surf.physical {
			list = append(list, surf)
		}
	}
	s.mu.Unlock()
	for _, surf := range list {
		s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
			st.ActionBanner = s.physicalActionBanner(surf.udid)
		})
	}
}

func (s *iosPluginServer) onRunnerSessionStarted(udid string, sess *iosrunner.Session) {
	// 放锁后回调前若会话已被并发停止或替换，绝不用过期启动事件覆盖最新底栏状态。
	if s.runner == nil || sess == nil || s.runner.ActiveSession(udid) != sess {
		return
	}
	surf := s.findSurfaceByUDID(udid)
	if surf == nil || !surf.physical {
		return
	}
	s.clearSurfaceBusy(surf)
	s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
		st.StatusMessage = "Touch control active (L2)"
		st.ActionBanner = s.physicalActionBanner(surf.udid)
	})
}

func (s *iosPluginServer) onRunnerSessionStopped(udid, reason string) {
	surf := s.findSurfaceByUDID(udid)
	if surf == nil || !surf.physical {
		return
	}
	// Session.Close 期间若已有新会话拉起或正在冷启动，绝不用旧会话退出状态覆盖新会话。
	if s.runner != nil && (s.runner.ActiveSession(udid) != nil || s.runner.IsStarting(udid)) {
		return
	}
	msg := "Posse Runner stopped"
	switch reason {
	case "idle":
		msg = "Posse Runner paused after 3m idle"
	case "exited":
		msg = "Posse Runner exited (click Activate to resume)"
	}
	s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
		st.StatusMessage = msg
		st.ActionBanner = s.physicalActionBanner(surf.udid)
	})
}

func (s *iosPluginServer) runnerDataDir() string {
	if s.runner != nil {
		return s.runner.DataDir()
	}
	return iosrunner.DefaultDataDir()
}

func (s *iosPluginServer) triggerRunnerColdStart(surf *iosSurface) {
	if s.runner == nil || surf == nil {
		return
	}
	if s.runner.IsStarting(surf.udid) {
		return
	}
	go func() {
		s.setSurfaceBusy(surf, "Launching Posse Runner on iPhone…", -1)
		ctx, cancel := context.WithTimeout(surf.ctx, 90*time.Second)
		defer cancel()
		_, err := s.runner.EnsureSession(ctx, surf.udid, func(msg string) {
			s.setSurfaceBusy(surf, msg, -1)
		})
		s.clearSurfaceBusy(surf)
		s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
			if err != nil {
				st.StatusMessage = err.Error()
				st.ActionBanner = s.physicalActionBanner(surf.udid)
			} else {
				if s.runner.ActiveSession(surf.udid) != nil {
					st.StatusMessage = "Touch control active (L2)"
				}
				st.ActionBanner = s.physicalActionBanner(surf.udid)
			}
		})
	}()
}

// preemptExternalRunnerIfNeeded 必须在串行 execCh 内同步执行：
// 仅当存在外部 CLI/Agent 在途或已被中止的远端任务时先发一次 /cancel，避免无意义双倍往返与并发乱序误杀用户点击。
func preemptExternalRunnerIfNeeded(parent context.Context, sess *iosrunner.Session) {
	if sess == nil || sess.Client == nil || !sess.Client.NeedPreemptCancel() {
		return
	}
	rctx, rcancel := context.WithTimeout(iosrunner.WithDesktopInput(parent), 500*time.Millisecond)
	defer rcancel()
	_, _ = sess.Client.Cancel(rctx)
}

func desktopRunnerCtx(parent context.Context, timeout time.Duration, surf *iosSurface, sess *iosrunner.Session) (context.Context, context.CancelFunc) {
	sw, sh := physicalLogicalScreen(surf, sess)
	ctx := iosrunner.WithDesktopInput(iosrunner.WithScreenHint(parent, sw, sh))
	return context.WithTimeout(ctx, timeout)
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
			s.setSurfaceBusy(surf, fmt.Sprintf("Installing %s…", filepath.Base(p)), -1)
			err := cli.InstallApp(ctx, surf.udid, p)
			s.clearSurfaceBusy(surf)
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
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
			g.mu.Lock()
			if g.closed {
				g.mu.Unlock()
				return map[string]bool{"ok": true}, nil
			}
			g.flushTextLocked()
			g.cancelPendingScrollLocked()
			if sess.Client.NeedPreemptCancel() {
				g.enqueueLocked(func() {
					rctx, rcancel := context.WithTimeout(iosrunner.WithDesktopInput(surf.ctx), 500*time.Millisecond)
					defer rcancel()
					_, _ = sess.Client.Cancel(rctx)
				})
			}
			now := time.Now()
			if len(g.pointers) == 0 {
				g.lifted = nil
				g.hadTwoFing = false
			}
			tr := &pointerTrail{
				startAt: now,
				startX:  float64(in.X),
				startY:  float64(in.Y),
				points:  []rawTouchPt{{x: float64(in.X), y: float64(in.Y), tMs: 0}},
			}
			g.pointers[pid] = tr
			if len(g.pointers)+len(g.lifted) >= 2 {
				g.hadTwoFing = true
				g.stopAllHoldTimersLocked()
			} else {
				// 单指静置 450ms 自动触发长按，不等松手即可在真机上弹出上下文菜单或抖动模式。
				holdDelay := g.holdDelay
				if holdDelay <= 0 {
					holdDelay = defaultPhysicalHoldDelay
				}
				cw, ch := w, h
				tr.holdTimer = time.AfterFunc(holdDelay, func() {
					g.mu.Lock()
					if g.closed || g.hadTwoFing || g.pointers[pid] != tr || tr.longFired || tr.maxDistPx > 6 {
						g.mu.Unlock()
						return
					}
					tr.longFired = true
					tr.holdTimer = nil
					lx, ly := canvasToLogical(tr.startX, tr.startY, cw, ch, sess)
					g.enqueueLocked(func() {
						preemptExternalRunnerIfNeeded(surf.ctx, sess)
						rctx, rcancel := desktopRunnerCtx(surf.ctx, 3*time.Second, surf, sess)
						defer rcancel()
						_ = sess.Client.Press(rctx, lx, ly, 650)
					})
					g.mu.Unlock()
				})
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
					if tr.maxDistPx > 6 && tr.holdTimer != nil {
						tr.holdTimer.Stop()
						tr.holdTimer = nil
					}
					tMs := int(time.Since(tr.startAt).Milliseconds())
					if len(tr.points) >= 256 {
						tr.points = compactTrailPoints(tr.points)
					}
					tr.points = append(tr.points, rawTouchPt{x: float64(in.X), y: float64(in.Y), tMs: tMs})
				}
			}
			g.mu.Unlock()

		case "cancel":
			// 失焦或系统取消手势时直接丢弃未提交缓冲，绝不向真机发送残缺轨迹。
			g.mu.Lock()
			g.stopAllHoldTimersLocked()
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
				if tr.holdTimer != nil {
					tr.holdTimer.Stop()
					tr.holdTimer = nil
				}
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
				if p1.longFired || p2.longFired {
					return map[string]bool{"ok": true}, nil
				}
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
						preemptExternalRunnerIfNeeded(surf.ctx, sess)
						rctx, rcancel := desktopRunnerCtx(surf.ctx, 3*time.Second, surf, sess)
						defer rcancel()
						_ = sess.Client.Pinch(rctx, cx, cy, scale, durMs)
					})
				}
				return map[string]bool{"ok": true}, nil
			}

			if p1 == nil || len(p1.points) == 0 || p1.longFired {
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
						preemptExternalRunnerIfNeeded(surf.ctx, sess)
						rctx, rcancel := desktopRunnerCtx(surf.ctx, 3*time.Second, surf, sess)
						defer rcancel()
						_ = sess.Client.Tap(rctx, lx, ly, false)
					})
				} else {
					g.enqueue(func() {
						preemptExternalRunnerIfNeeded(surf.ctx, sess)
						rctx, rcancel := desktopRunnerCtx(surf.ctx, 3*time.Second, surf, sess)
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
			prepared := prepareDragPath(pathPts)
			g.enqueue(func() {
				preemptExternalRunnerIfNeeded(surf.ctx, sess)
				rctx, rcancel := desktopRunnerCtx(surf.ctx, 4*time.Second, surf, sess)
				defer rcancel()
				_ = sess.Client.DragPath(rctx, prepared)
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
		g.recordScroll(float64(in.X), float64(in.Y), in.DeltaX*4, in.DeltaY*4, w, h, sess, func() {
			preemptExternalRunnerIfNeeded(surf.ctx, sess)
		}, func(x1, y1, x2, y2 float64, durMs int) {
			preemptExternalRunnerIfNeeded(surf.ctx, sess)
			rctx, rcancel := desktopRunnerCtx(surf.ctx, 3*time.Second, surf, sess)
			defer rcancel()
			_ = sess.Client.Swipe(rctx, x1, y1, x2, y2, durMs)
		})
		return map[string]bool{"ok": true}, nil

	case "text":
		sess := s.runner.ActiveSession(surf.udid)
		if sess == nil || in.Text == "" || surf.physGest == nil {
			return map[string]bool{"ok": true}, nil
		}
		sess.Touch()
		surf.physGest.recordText(in.Text, func(batch string) {
			preemptExternalRunnerIfNeeded(surf.ctx, sess)
			rctx, rcancel := desktopRunnerCtx(surf.ctx, 4*time.Second, surf, sess)
			defer rcancel()
			_ = sess.Client.TypeFast(rctx, batch)
		})
		return map[string]bool{"ok": true}, nil

	case "paste":
		if in.Action == "sync_only" || in.Text == "" {
			return map[string]bool{"ok": true}, nil
		}
		sess := s.runner.ActiveSession(surf.udid)
		if sess == nil || surf.physGest == nil {
			return map[string]bool{"ok": true}, nil
		}
		sess.Touch()
		g := surf.physGest
		txt := in.Text
		g.mu.Lock()
		if !g.closed {
			g.flushTextLocked()
			g.enqueueLocked(func() {
				preemptExternalRunnerIfNeeded(surf.ctx, sess)
				rctx, rcancel := desktopRunnerCtx(surf.ctx, 6*time.Second, surf, sess)
				defer rcancel()
				_ = sess.Client.TypeFast(rctx, txt)
			})
		}
		g.mu.Unlock()
		return map[string]bool{"ok": true}, nil

	case "key":
		sess := s.runner.ActiveSession(surf.udid)
		if sess == nil || in.Key == "" || surf.physGest == nil {
			return map[string]bool{"ok": true}, nil
		}
		sess.Touch()
		g := surf.physGest
		keyName := in.Key
		// 宿主物理键盘 Home 键用于光标定位而非退出到 iPhone 主屏。
		if strings.EqualFold(keyName, "home") {
			keyName = "cursor_home"
		}
		mods := mapHostModsToRunnerMods(in.Mods)
		g.mu.Lock()
		if !g.closed {
			g.flushTextLocked()
			g.cancelPendingScrollLocked()
			g.enqueueLocked(func() {
				preemptExternalRunnerIfNeeded(surf.ctx, sess)
				rctx, rcancel := desktopRunnerCtx(surf.ctx, 3*time.Second, surf, sess)
				defer rcancel()
				_ = sess.Client.KeyFast(rctx, keyName, mods)
			})
		}
		g.mu.Unlock()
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
			res["activeTeamId"] = activeSess.TeamID
			res["activeBundleId"] = activeSess.BundleID
		}
		if exp, daysLeft, ok := iosrunner.CachedBuildProfileExpiry(ctx, dataDir, udid); ok {
			res["profileExpiresAt"] = exp.Format("2006-01-02")
			res["profileDaysLeft"] = daysLeft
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
		// config.json 为全局共享，保存后同步全部已打开的真机投屏底栏。
		s.syncPhysicalRunnerBanner("")
		return map[string]any{"ok": true, "teamId": cfg.TeamID, "bundleId": cfg.BundleID}, nil

	case "build", "start":
		var d struct {
			TeamID       *string `json:"teamId"`
			BundleID     *string `json:"bundleId"`
			CertSHA1     *string `json:"certSha1"`
			CertName     *string `json:"certName"`
			ForceRebuild bool    `json:"forceRebuild"`
		}
		if len(strings.TrimSpace(string(data))) > 0 {
			if err := json.Unmarshal(data, &d); err != nil {
				return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
			}
		}
		cfg, _ := iosrunner.LoadConfig(dataDir)
		if d.TeamID != nil {
			cfg.TeamID = strings.TrimSpace(*d.TeamID)
			if err := iosrunner.ValidateTeamID(cfg.TeamID); err != nil {
				return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
			}
			if d.BundleID != nil {
				cfg.BundleID = strings.TrimSpace(*d.BundleID)
			}
			if cfg.BundleID == "" {
				cfg.BundleID = iosrunner.DefaultBundleID(cfg.TeamID)
			}
			if err := iosrunner.ValidateBundleID(cfg.BundleID); err != nil {
				return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
			}
			if d.CertSHA1 != nil {
				cfg.CertSHA1 = strings.TrimSpace(*d.CertSHA1)
			}
			if d.CertName != nil {
				cfg.CertName = strings.TrimSpace(*d.CertName)
			}
			if err := iosrunner.SaveConfig(dataDir, cfg); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.syncPhysicalRunnerBanner("")
		}
		surf := s.findSurfaceByUDID(udid)
		reportProgress := func(msg string) {
			if surf != nil && surf.physical {
				s.setSurfaceBusy(surf, msg, -1)
			}
		}
		if surf != nil && surf.physical {
			defer func() {
				surf.stateMu.Lock()
				hadBusy := surf.busyMessage != ""
				surf.busyMessage = ""
				surf.busyProgress = 0
				surf.stateMu.Unlock()
				if hadBusy {
					s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
						st.ActionBanner = s.physicalActionBanner(surf.udid)
					})
				}
			}()
		}
		if action == "start" {
			// 修改了签名 Team/Bundle 或要求强制重编时先停掉旧会话，避免 EnsureSession 静默复用旧配置。
			if active := s.runner.ActiveSession(udid); active != nil {
				wantBundle := strings.TrimSpace(cfg.BundleID)
				if wantBundle == "" && strings.TrimSpace(cfg.TeamID) != "" {
					wantBundle = iosrunner.DefaultBundleID(cfg.TeamID)
				}
				if d.ForceRebuild ||
					(cfg.TeamID != "" && !strings.EqualFold(active.TeamID, cfg.TeamID)) ||
					(wantBundle != "" && !strings.EqualFold(active.BundleID, wantBundle)) {
					reportProgress("Restarting Posse Runner…")
					s.runner.StopSession(udid)
				}
			}
		}
		if action == "build" || d.ForceRebuild {
			res, err := iosrunner.Build(ctx, iosrunner.BuildSpec{
				DataDir:      dataDir,
				UDID:         udid,
				TeamID:       cfg.TeamID,
				BundleID:     cfg.BundleID,
				CertSHA1:     cfg.CertSHA1,
				ForceRebuild: d.ForceRebuild,
				OnProgress:   reportProgress,
			})
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			if action == "build" {
				return res, nil
			}
		}
		reused := s.runner.ActiveSession(udid) != nil
		sess, err := s.runner.EnsureSession(ctx, udid, reportProgress)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if surf != nil && surf.physical && reused {
			s.clearSurfaceBusy(surf)
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				if s.runner.ActiveSession(surf.udid) == sess {
					st.StatusMessage = "Touch control active (L2)"
				}
				st.ActionBanner = s.physicalActionBanner(surf.udid)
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
		wasActive := s.runner.ActiveSession(udid) != nil
		s.runner.StopSession(udid)
		if !wasActive {
			if surf := s.findSurfaceByUDID(udid); surf != nil && surf.physical {
				s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
					st.StatusMessage = "Posse Runner stopped"
					st.ActionBanner = s.physicalActionBanner(surf.udid)
				})
			}
		}
		return map[string]any{"ok": true, "running": false}, nil

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported runner action %q", action)}
	}
}
