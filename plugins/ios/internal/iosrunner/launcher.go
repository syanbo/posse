package iosrunner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"howett.net/plist"

	"posse/plugins/ios/internal/iosdevice"
)

const defaultIdleTimeout = 180 * time.Second

var readyPortRe = regexp.MustCompile(`POSSE_RUNNER_READY\s+port=(\d+)`)

// Session 表示单台 USB iPhone 上受管运行中的 PosseIOSRunner 实例。
type Session struct {
	UDID         string
	Port         uint16
	Token        string
	TeamID       string
	BundleID     string
	ScreenW      float64
	ScreenH      float64
	ScreenScale  float64
	Client       *Client
	StartedAt    time.Time
	cmd          *exec.Cmd
	pgid         int
	runXctestrun string
	done         chan struct{}

	mu       sync.Mutex
	lastUsed time.Time
	closed   bool
}

func (s *Session) Touch() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.lastUsed = time.Now()
	s.mu.Unlock()
}

// PID 返回受管 xcodebuild 进程 ID（未存活时返回 0），供宿主统计真机点控会话内存占用。
func (s *Session) PID() int {
	if s == nil || !s.alive() {
		return 0
	}
	if s.cmd != nil && s.cmd.Process != nil && s.cmd.Process.Pid > 0 {
		return s.cmd.Process.Pid
	}
	if s.pgid > 0 {
		return s.pgid
	}
	return 0
}

// ScreenSize 线程安全地读取当前真机逻辑屏幕尺寸与缩放倍数。
func (s *Session) ScreenSize() (w, h, scale float64) {
	if s == nil {
		return 0, 0, 0
	}
	s.mu.Lock()
	w, h, scale = s.ScreenW, s.ScreenH, s.ScreenScale
	s.mu.Unlock()
	return w, h, scale
}

// UpdateScreen 用 Observe 返回的前台 App 真实 rootFrame 同步逻辑屏尺寸，避免宿主兼容模式导致坐标偏移。
func (s *Session) UpdateScreen(w, h, scale float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if w > 0 && h > 0 {
		s.ScreenW = w
		s.ScreenH = h
	}
	if scale > 0 {
		s.ScreenScale = scale
	}
	s.mu.Unlock()
}

func (s *Session) alive() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// Close 按约定先发送 300ms 超时 POST /shutdown，随后立即 kill(-pgid, SIGKILL) 彻底清除进程组。
func (s *Session) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()

	if s.Client != nil {
		_ = s.Client.Shutdown(context.Background())
	}
	if s.pgid > 0 {
		_ = syscall.Kill(-s.pgid, syscall.SIGKILL)
	}
	select {
	case <-s.done:
	case <-time.After(800 * time.Millisecond):
	}
	if s.runXctestrun != "" {
		_ = os.Remove(s.runXctestrun)
	}
}

// Manager 按归一化 UDID 管理所有真机的受管 xcodebuild test-without-building 生命周期与 180s 空闲回收。
type Manager struct {
	dataDir     string
	idleTimeout time.Duration

	mu               sync.Mutex
	closed           bool
	sessions         map[string]*Session
	starting         map[string]chan struct{}
	startCancel      map[string]context.CancelFunc
	stopGen          map[string]uint64
	onSessionStarted func(udid string, sess *Session)
	onSessionStopped func(udid, reason string)
	stopIdle         chan struct{}
	stopOnce         sync.Once
}

func NewManager(dataDir string) *Manager {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = DefaultDataDir()
	}
	m := &Manager{
		dataDir:     dataDir,
		idleTimeout: defaultIdleTimeout,
		sessions:    map[string]*Session{},
		starting:    map[string]chan struct{}{},
		startCancel: map[string]context.CancelFunc{},
		stopGen:     map[string]uint64{},
		stopIdle:    make(chan struct{}),
	}
	go m.idleLoop()
	return m
}

func (m *Manager) DataDir() string { return m.dataDir }

// SetOnSessionStarted 注册 Runner 会话启动就绪时的异步通知回调，供投屏窗口跨 GUI/CLI 实时同步状态。
func (m *Manager) SetOnSessionStarted(fn func(udid string, sess *Session)) {
	m.mu.Lock()
	m.onSessionStarted = fn
	m.mu.Unlock()
}

func (m *Manager) notifySessionStarted(udid string, sess *Session) {
	m.mu.Lock()
	fn := m.onSessionStarted
	m.mu.Unlock()
	if fn != nil {
		fn(udid, sess)
	}
}

// SetOnSessionStopped 注册 Runner 因空闲回收（"idle"）、进程意外退出（"exited"）或主动停止（"manual"）时的通知回调。
func (m *Manager) SetOnSessionStopped(fn func(udid, reason string)) {
	m.mu.Lock()
	m.onSessionStopped = fn
	m.mu.Unlock()
}

func (m *Manager) notifySessionStopped(udid, reason string) {
	m.mu.Lock()
	fn := m.onSessionStopped
	m.mu.Unlock()
	if fn != nil {
		fn(udid, reason)
	}
}

type stoppedEntry struct {
	sess   *Session
	reason string
}

func (m *Manager) reapStaleSessions(now time.Time) []stoppedEntry {
	var stale []stoppedEntry
	m.mu.Lock()
	for k, s := range m.sessions {
		s.mu.Lock()
		idle := now.Sub(s.lastUsed)
		s.mu.Unlock()
		alive := s.alive()
		if !alive || idle >= m.idleTimeout {
			reason := "idle"
			if !alive {
				reason = "exited"
			}
			stale = append(stale, stoppedEntry{sess: s, reason: reason})
			delete(m.sessions, k)
		}
	}
	m.mu.Unlock()
	for _, item := range stale {
		item.sess.Close()
		m.notifySessionStopped(item.sess.UDID, item.reason)
	}
	return stale
}

func (m *Manager) idleLoop() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopIdle:
			return
		case <-ticker.C:
			m.reapStaleSessions(time.Now())
		}
	}
}

func (m *Manager) watchSessionExit(key string, sess *Session) {
	if sess == nil || sess.done == nil {
		return
	}
	<-sess.done
	m.mu.Lock()
	cur := m.sessions[key]
	if cur != sess || m.closed {
		m.mu.Unlock()
		return
	}
	delete(m.sessions, key)
	m.mu.Unlock()
	sess.Close()
	m.notifySessionStopped(sess.UDID, "exited")
}

// ActiveSession 返回当前已就绪的真机 Runner 会话（不会触发冷启动）。
func (m *Manager) ActiveSession(udid string) *Session {
	key := iosdevice.NormalizeUDID(udid)
	m.mu.Lock()
	s := m.sessions[key]
	m.mu.Unlock()
	if s != nil && s.alive() {
		return s
	}
	return nil
}

// IsStarting 返回指定真机是否正在冷启动 Runner。
func (m *Manager) IsStarting(udid string) bool {
	key := iosdevice.NormalizeUDID(udid)
	m.mu.Lock()
	_, ok := m.starting[key]
	m.mu.Unlock()
	return ok
}

// EnsureSession 按需拉起或复用目标真机的 PosseIOSRunner；同设备并发请求会合并等待，不会重复拉起两个 xcodebuild。
func (m *Manager) EnsureSession(ctx context.Context, udid string, onProgress func(string)) (*Session, error) {
	key := iosdevice.NormalizeUDID(udid)
	if key == "" {
		return nil, errors.New("device UDID is required")
	}

	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, errors.New("Posse Runner manager is closed")
		}
		if s := m.sessions[key]; s != nil && s.alive() {
			s.Touch()
			m.mu.Unlock()
			return s, nil
		}
		if waitCh, busy := m.starting[key]; busy {
			m.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		waitCh := make(chan struct{})
		runCtx, runCancel := context.WithCancel(ctx)
		gen := m.stopGen[key]
		m.starting[key] = waitCh
		m.startCancel[key] = runCancel
		m.mu.Unlock()

		sess, err := m.startSession(runCtx, udid, onProgress)
		runCancel()

		var discardSess *Session
		started := false
		m.mu.Lock()
		delete(m.starting, key)
		delete(m.startCancel, key)
		if err == nil && sess != nil {
			if m.closed || m.stopGen[key] != gen {
				discardSess = sess
				sess = nil
				err = context.Canceled
			} else {
				if old := m.sessions[key]; old != nil {
					go old.Close()
				}
				m.sessions[key] = sess
				started = true
				go m.watchSessionExit(key, sess)
			}
		}
		close(waitCh)
		m.mu.Unlock()
		if discardSess != nil {
			discardSess.Close()
		}
		if started {
			m.notifySessionStarted(sess.UDID, sess)
		}
		return sess, err
	}
}

// StopSession 停止单台真机的 Runner 会话并取消该设备任何在途冷启动。
func (m *Manager) StopSession(udid string) {
	key := iosdevice.NormalizeUDID(udid)
	m.mu.Lock()
	m.stopGen[key]++
	if cancel := m.startCancel[key]; cancel != nil {
		cancel()
	}
	s := m.sessions[key]
	delete(m.sessions, key)
	m.mu.Unlock()
	if s != nil {
		s.Close()
		m.notifySessionStopped(s.UDID, "manual")
	}
}

// StopAll 停止全部运行中的 Runner 会话并取消所有在途冷启动，但不关闭 Manager，后续仍可按需拉起。
func (m *Manager) StopAll() {
	m.mu.Lock()
	for k := range m.sessions {
		m.stopGen[k]++
	}
	for k, cancel := range m.startCancel {
		m.stopGen[k]++
		if cancel != nil {
			cancel()
		}
	}
	list := make([]*Session, 0, len(m.sessions))
	for k, s := range m.sessions {
		list = append(list, s)
		delete(m.sessions, k)
	}
	m.mu.Unlock()
	for _, s := range list {
		s.Close()
		m.notifySessionStopped(s.UDID, "manual")
	}
}

// CloseAll 停止所有 Runner 会话、取消全部在途冷启动并退出空闲清理协程（仅用于插件进程退出）。
func (m *Manager) CloseAll() {
	m.stopOnce.Do(func() { close(m.stopIdle) })
	m.mu.Lock()
	m.closed = true
	for _, cancel := range m.startCancel {
		if cancel != nil {
			cancel()
		}
	}
	list := make([]*Session, 0, len(m.sessions))
	for k, s := range m.sessions {
		list = append(list, s)
		delete(m.sessions, k)
	}
	m.mu.Unlock()
	for _, s := range list {
		s.Close()
	}
}

func (m *Manager) startSession(ctx context.Context, udid string, onProgress func(string)) (*Session, error) {
	cfg, err := LoadConfig(m.dataDir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.TeamID) == "" {
		return nil, &RunnerError{
			Code:    "signing_required",
			Message: "configure an Apple signing team in Runner Setup first",
		}
	}
	if onProgress != nil {
		onProgress("Preparing Posse Runner…")
	}
	buildRes, err := Build(ctx, BuildSpec{
		DataDir:    m.dataDir,
		UDID:       udid,
		TeamID:     cfg.TeamID,
		BundleID:   cfg.BundleID,
		CertSHA1:   cfg.CertSHA1,
		OnProgress: onProgress,
	})
	if err != nil {
		return nil, err
	}

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tokenBytes)

	// 写入当次运行专属的 .xctestrun（注入随机 32B X-Posse-Token 与动态端口 0）。
	runXctestrun, err := writeRuntimeXCTestRun(buildRes.XCTestRunPath, token)
	if err != nil {
		return nil, err
	}
	cleanupXctestrun := true
	defer func() {
		if cleanupXctestrun {
			_ = os.Remove(runXctestrun)
		}
	}()

	if onProgress != nil {
		if buildRes.Cached {
			onProgress("Launching Posse Runner on iPhone…")
		} else {
			onProgress("2/3 Installing & launching Runner on iPhone…")
		}
	}

	cmd := exec.Command("xcodebuild",
		"test-without-building",
		"-xctestrun", runXctestrun,
		"-destination", "id="+udid,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return nil, fmt.Errorf("start xcodebuild test-without-building: %w", err)
	}
	pgid := cmd.Process.Pid
	doneCh := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = pw.Close()
		close(doneCh)
	}()

	portCh := make(chan uint16, 1)
	var logMu sync.Mutex
	var logLines []string
	go func() {
		defer pr.Close()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 512*1024)
		for sc.Scan() {
			line := sc.Text()
			logMu.Lock()
			if len(logLines) >= 200 {
				logLines = logLines[1:]
			}
			logLines = append(logLines, line)
			logMu.Unlock()
			if m := readyPortRe.FindStringSubmatch(line); len(m) == 2 {
				if p, perr := strconv.Atoi(m[1]); perr == nil && p > 0 && p <= 65535 {
					select {
					case portCh <- uint16(p):
					default:
					}
				}
			}
		}
	}()

	killProc := func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		select {
		case <-doneCh:
		case <-time.After(800 * time.Millisecond):
		}
	}

	getLogs := func() string {
		logMu.Lock()
		defer logMu.Unlock()
		return strings.Join(logLines, "\n")
	}

	var port uint16
	select {
	case port = <-portCh:
	case <-doneCh:
		return nil, ClassifyRunnerError(getLogs(), errors.New("xcodebuild exited before Runner became ready"))
	case <-ctx.Done():
		killProc()
		return nil, ctx.Err()
	case <-time.After(45 * time.Second):
		killProc()
		return nil, ClassifyRunnerError(getLogs(), errors.New("timed out waiting for Posse Runner to become ready"))
	}

	if onProgress != nil {
		if buildRes.Cached {
			onProgress("Connecting to Posse Runner…")
		} else {
			onProgress("3/3 Connecting to Posse Runner…")
		}
	}

	client := NewClient(udid, port, token)
	var st StatusResponse
	var stErr error
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, stErr = client.Status(ctx)
		if stErr == nil && st.Ready {
			break
		}
		select {
		case <-ctx.Done():
			killProc()
			return nil, ctx.Err()
		case <-doneCh:
			return nil, ClassifyRunnerError(getLogs(), errors.New("Runner exited during startup"))
		case <-time.After(120 * time.Millisecond):
		}
	}
	if stErr != nil || !st.Ready {
		killProc()
		if stErr != nil {
			return nil, fmt.Errorf("connect Posse Runner on port %d: %w", port, stErr)
		}
		return nil, errors.New("Posse Runner did not report ready")
	}

	cleanupXctestrun = false
	now := time.Now()
	return &Session{
		UDID:         udid,
		Port:         port,
		Token:        token,
		TeamID:       buildRes.TeamID,
		BundleID:     buildRes.BundleID,
		ScreenW:      st.Screen.W,
		ScreenH:      st.Screen.H,
		ScreenScale:  st.Screen.Scale,
		Client:       client,
		StartedAt:    now,
		lastUsed:     now,
		cmd:          cmd,
		pgid:         pgid,
		runXctestrun: runXctestrun,
		done:         doneCh,
	}, nil
}

// writeRuntimeXCTestRun 复制构建期 .xctestrun 并注入本次会话的随机 X-Posse-Token 与端口 0。
func writeRuntimeXCTestRun(basePath, token string) (string, error) {
	raw, err := os.ReadFile(basePath)
	if err != nil {
		return "", err
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("parse xctestrun: %w", err)
	}
	injectEnvIntoXCTestRun(doc, map[string]any{
		"POSSE_RUNNER_TOKEN": token,
		"POSSE_RUNNER_PORT":  "0",
	})
	var buf bytes.Buffer
	enc := plist.NewEncoderForFormat(&buf, plist.XMLFormat)
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	dir := filepath.Dir(basePath)
	f, err := os.CreateTemp(dir, "posse-run-*.xctestrun")
	if err != nil {
		return "", err
	}
	outPath := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(outPath)
		return "", err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		_ = os.Remove(outPath)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(outPath)
		return "", err
	}
	return outPath, nil
}

// injectEnvIntoXCTestRun 兼容 xctestrun FormatVersion 1 与 2，同时写入 EnvironmentVariables 与 TestingEnvironmentVariables。
func injectEnvIntoXCTestRun(doc map[string]any, vars map[string]any) {
	applyTarget := func(m map[string]any) {
		for _, key := range []string{"EnvironmentVariables", "TestingEnvironmentVariables"} {
			envMap, _ := m[key].(map[string]any)
			if envMap == nil {
				envMap = map[string]any{}
			}
			for k, v := range vars {
				envMap[k] = v
			}
			m[key] = envMap
		}
	}
	// FormatVersion 2: TestConfigurations -> TestTargets
	if cfgs, ok := doc["TestConfigurations"].([]any); ok {
		for _, c := range cfgs {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			targets, _ := cm["TestTargets"].([]any)
			for _, t := range targets {
				if tm, ok := t.(map[string]any); ok {
					applyTarget(tm)
				}
			}
		}
		return
	}
	// FormatVersion 1: 顶层 target 字典
	for k, v := range doc {
		if k == "__xctestrun_metadata__" {
			continue
		}
		if tm, ok := v.(map[string]any); ok {
			if _, hasHost := tm["TestHostPath"]; hasHost {
				applyTarget(tm)
			}
		}
	}
}
