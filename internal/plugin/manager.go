package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"posse/internal/procmem"
	"posse/internal/spawn"
)

const (
	pluginLogMaxBytes   = 2 << 20
	pluginHelloTimeout  = 10 * time.Second
	pluginShutdownGrace = 1500 * time.Millisecond
)

// ManagerOptions 配置 Daemon 侧插件托管器。
type ManagerOptions struct {
	Home      string
	Locale    func() string
	LockReady <-chan struct{} // 交接启动时在 possed.lock 获取后关闭；nil 表示已就绪
	OnEvent   func(pluginID, event string, params json.RawMessage)
}

// RuntimeStatus 描述单个插件的实时运行与内存状态。
type RuntimeStatus struct {
	ID             string    `json:"id"`
	Running        bool      `json:"running"`
	PID            int       `json:"pid,omitempty"`
	StartedAt      time.Time `json:"startedAt,omitzero"`
	ActiveTx       int64     `json:"activeTransactions,omitempty"`
	SurfaceViewers int64     `json:"surfaceViewers,omitempty"`
	MemoryKB       uint64    `json:"memoryKB,omitempty"`
	LastError      string    `json:"lastError,omitempty"`
}

type runningPlugin struct {
	id             string
	pid            int
	proc           *os.Process
	conn           *Conn
	startedAt      time.Time
	idleTimeout    time.Duration
	lastUsedUnix   atomic.Int64
	activeTx       atomic.Int64
	txMu           sync.Mutex
	hostTx         int64
	pluginTxIDs    map[string]struct{}
	surfaceViewers atomic.Int64
	exited         chan struct{}
}

func (rp *runningPlugin) dead() bool {
	if rp == nil {
		return true
	}
	select {
	case <-rp.exited:
		return true
	default:
	}
	if rp.conn != nil {
		select {
		case <-rp.conn.Done():
			return true
		default:
		}
	}
	return false
}

func (rp *runningPlugin) applyTransactionEvent(ev TransactionEvent) (becameZero bool) {
	if ev.ID == "" {
		return false
	}
	rp.txMu.Lock()
	defer rp.txMu.Unlock()
	if rp.pluginTxIDs == nil {
		rp.pluginTxIDs = map[string]struct{}{}
	}
	prev := rp.hostTx + int64(len(rp.pluginTxIDs))
	switch ev.Action {
	case "begin":
		rp.pluginTxIDs[ev.ID] = struct{}{}
	case "end":
		delete(rp.pluginTxIDs, ev.ID)
	default:
		return false
	}
	next := rp.hostTx + int64(len(rp.pluginTxIDs))
	rp.activeTx.Store(next)
	return prev > 0 && next == 0
}

func (rp *runningPlugin) addHostTx(delta int64) (becameZero bool) {
	rp.txMu.Lock()
	defer rp.txMu.Unlock()
	prev := rp.hostTx + int64(len(rp.pluginTxIDs))
	rp.hostTx += delta
	if rp.hostTx < 0 {
		rp.hostTx = 0
	}
	next := rp.hostTx + int64(len(rp.pluginTxIDs))
	rp.activeTx.Store(next)
	return prev > 0 && next == 0
}

// Manager 负责 possed 侧所有 RPC 插件的按需拉起、空闲休眠、优雅停止、内存聚合与交接锁门禁。
type Manager struct {
	reg    *Registry
	opts   ManagerOptions
	frames *FrameCoalescer

	mu       sync.Mutex
	running  map[string]*runningPlugin
	starting map[string]chan struct{}
	lastErr  map[string]string
	stopped  bool
	stopCh   chan struct{}
}

// NewManager 创建插件托管器并启动后台空闲休眠巡检（不预先拉起任何插件）。
func NewManager(reg *Registry, opts ManagerOptions) *Manager {
	if opts.Home == "" && reg != nil {
		opts.Home = reg.Home()
	}
	m := &Manager{
		reg:      reg,
		opts:     opts,
		frames:   NewFrameCoalescer(),
		running:  map[string]*runningPlugin{},
		starting: map[string]chan struct{}{},
		lastErr:  map[string]string{},
		stopCh:   make(chan struct{}),
	}
	go m.idleLoop()
	return m
}

func (m *Manager) Registry() *Registry     { return m.reg }
func (m *Manager) Frames() *FrameCoalescer { return m.frames }

// WaitLockReady 在交接启动空档阻塞等待 possed.lock 拿到后再放行插件拉起，防止新旧两代插件并发双开。
func (m *Manager) WaitLockReady(ctx context.Context) error {
	if m.opts.LockReady == nil {
		return nil
	}
	select {
	case <-m.opts.LockReady:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-m.stopCh:
		return errors.New("plugin manager is shutting down")
	}
}

// EnsureRunning 按需启动指定 RPC 插件并返回其双向连接；已运行时直接复用。
func (m *Manager) EnsureRunning(ctx context.Context, id string) (*Conn, error) {
	if err := m.WaitLockReady(ctx); err != nil {
		return nil, err
	}
	for {
		m.mu.Lock()
		if m.stopped {
			m.mu.Unlock()
			return nil, errors.New("plugin manager is stopped")
		}
		if rp, ok := m.running[id]; ok {
			if rp.dead() {
				delete(m.running, id)
			} else {
				rp.lastUsedUnix.Store(time.Now().UnixNano())
				conn := rp.conn
				m.mu.Unlock()
				return conn, nil
			}
		}
		if wait, ok := m.starting[id]; ok {
			m.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		wait := make(chan struct{})
		m.starting[id] = wait
		m.mu.Unlock()

		rp, err := m.startOne(ctx, id)

		var stopLeaked *runningPlugin
		m.mu.Lock()
		delete(m.starting, id)
		if err != nil {
			m.lastErr[id] = err.Error()
		} else if m.stopped {
			// Shutdown 在 startOne 期间完成：绝不把新进程写入 m.running，交由锁外立即终止避免孤儿泄漏。
			stopLeaked = rp
			err = errors.New("plugin manager is stopped")
		} else if rp.dead() {
			// 进程或 RPC 连接在 plugin.init 或入表前已关闭：绝不将死连接写入 m.running 造成永久毒化。
			stopLeaked = rp
			err = errors.New("plugin exited during startup")
			m.lastErr[id] = err.Error()
		} else {
			delete(m.lastErr, id)
			m.running[id] = rp
		}
		close(wait)
		m.mu.Unlock()

		if stopLeaked != nil {
			_ = stopRunningPlugin(context.Background(), stopLeaked)
		}
		if err != nil {
			return nil, err
		}
		return rp.conn, nil
	}
}

func (m *Manager) startOne(ctx context.Context, id string) (*runningPlugin, error) {
	p, ok := m.reg.Get(id)
	if !ok {
		return nil, fmt.Errorf("plugin %q not found", id)
	}
	if !p.Active() {
		if p.LoadErr != "" {
			return nil, fmt.Errorf("plugin %q has load error: %s", id, p.LoadErr)
		}
		return nil, fmt.Errorf("plugin %q is disabled or unsupported on this platform", id)
	}
	if p.Manifest.EffectiveRuntimeType() != RuntimeRPC {
		return nil, fmt.Errorf("plugin %q does not use rpc runtime", id)
	}
	binPath, err := ResolveInside(p.Dir, p.Manifest.Runtime.Command)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(p.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create plugin data dir: %w", err)
	}
	logFile, err := openPluginLog(m.opts.Home, id)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	parentConn, childFile, err := Socketpair()
	if err != nil {
		return nil, err
	}
	defer childFile.Close()

	locale := "en"
	if m.opts.Locale != nil {
		if v := m.opts.Locale(); v != "" {
			locale = v
		}
	}
	env := append([]string{}, os.Environ()...)
	env = setEnv(env, "POSSE_HOME", m.opts.Home)
	env = setEnv(env, "POSSE_PLUGIN_ID", p.Manifest.ID)
	env = setEnv(env, "POSSE_PLUGIN_DIR", p.Dir)
	env = setEnv(env, "POSSE_PLUGIN_DATA", p.DataDir)
	env = setEnv(env, "POSSE_PLUGIN_PROTOCOL", fmt.Sprintf("%d", ProtocolVersion))
	env = setEnv(env, "POSSE_PLUGIN_FD", "3")
	env = setEnv(env, "POSSE_LOCALE", locale)

	cmd := exec.Command(binPath, p.Manifest.Runtime.Args...)
	cmd.Dir = p.Dir
	cmd.Env = env
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.ExtraFiles = []*os.File{childFile}

	proc, err := spawn.StartWithOptions(cmd, spawn.Options{Disclaim: p.Manifest.Runtime.Disclaim})
	if err != nil {
		_ = parentConn.Close()
		return nil, fmt.Errorf("spawn plugin %q: %w", id, err)
	}
	// 关闭父进程侧持有的子端 FD，确保父进程异常退出时子进程立刻收到 EOF。
	_ = childFile.Close()

	conn := NewConn(parentConn)
	hello, err := conn.ReadHello(pluginHelloTimeout)
	if err != nil {
		_ = conn.Close()
		terminateProcessGroup(proc)
		_, _ = proc.Wait()
		return nil, fmt.Errorf("plugin %q handshake failed: %w", id, err)
	}
	if hello.ID != "" && hello.ID != p.Manifest.ID {
		_ = conn.Close()
		terminateProcessGroup(proc)
		_, _ = proc.Wait()
		return nil, fmt.Errorf("plugin %q hello id mismatch: got %q", id, hello.ID)
	}

	idleSec := p.Manifest.Runtime.IdleTimeoutSec
	if idleSec <= 0 {
		idleSec = 300
	}
	rp := &runningPlugin{
		id:          p.Manifest.ID,
		pid:         proc.Pid,
		proc:        proc,
		conn:        conn,
		startedAt:   time.Now(),
		idleTimeout: time.Duration(idleSec) * time.Second,
		exited:      make(chan struct{}),
	}
	rp.lastUsedUnix.Store(time.Now().UnixNano())

	conn.OnEvent(func(event string, params json.RawMessage) {
		rp.lastUsedUnix.Store(time.Now().UnixNano())
		switch event {
		case "surface.frame":
			var sig FrameSignal
			if json.Unmarshal(params, &sig) == nil && sig.SessionID != "" {
				m.frames.Push(sig)
			}
		case EventTransaction:
			var ev TransactionEvent
			if json.Unmarshal(params, &ev) == nil && rp.applyTransactionEvent(ev) {
				if rp.surfaceViewers.Load() == 0 && rp.conn != nil {
					_ = rp.conn.Notify("surface.stopAllStreams", nil)
				}
			}
		}
		if m.opts.OnEvent != nil {
			m.opts.OnEvent(rp.id, event, params)
		}
	})
	conn.StartLoop()

	// 后台 Wait 防僵尸，进程退出后自动从 running 表移除并释放审批与状态。
	go func() {
		_, _ = proc.Wait()
		_ = conn.Close()
		m.mu.Lock()
		if cur, ok := m.running[rp.id]; ok && cur == rp {
			delete(m.running, rp.id)
		}
		m.mu.Unlock()
		close(rp.exited)
	}()

	// 发送初始化配置（失败仅记录日志，不阻断核心握手；若连接断开会由后续调用暴露）。
	settings, _ := p.EffectiveSettings()
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_ = conn.Call(initCtx, "plugin.init", map[string]any{
		"id":       p.Manifest.ID,
		"dataDir":  p.DataDir,
		"locale":   locale,
		"settings": settings,
	}, nil)
	cancel()

	return rp, nil
}

// Call 向指定 RPC 插件发起请求（按需拉起）。
func (m *Manager) Call(ctx context.Context, id, method string, params, out any) error {
	conn, err := m.EnsureRunning(ctx, id)
	if err != nil {
		return err
	}
	return conn.Call(ctx, method, params, out)
}

// BeginTransaction 登记不可被自动 handoff 打断的有状态事务（如录屏、大包安装、文件传输）。
func (m *Manager) BeginTransaction(id string) func() {
	m.mu.Lock()
	rp := m.running[id]
	m.mu.Unlock()
	if rp == nil {
		return func() {}
	}
	rp.addHostTx(1)
	var once sync.Once
	return func() {
		once.Do(func() {
			if rp.addHostTx(-1) && rp.surfaceViewers.Load() == 0 && rp.conn != nil {
				_ = rp.conn.Notify("surface.stopAllStreams", nil)
			}
		})
	}
}

// HasActiveTransactions 报告是否有插件处于录屏/传输等不可中断事务中（供 blockHandoff 调用）。
func (m *Manager) HasActiveTransactions() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rp := range m.running {
		if rp.activeTx.Load() > 0 {
			return true
		}
	}
	return false
}

// SetSurfaceViewers 更新指定插件的活跃视频画布观看者计数；归零且无录屏时立即通知插件停流停音。
func (m *Manager) SetSurfaceViewers(id string, delta int64) {
	m.mu.Lock()
	rp := m.running[id]
	m.mu.Unlock()
	if rp == nil {
		return
	}
	next := rp.surfaceViewers.Add(delta)
	if next < 0 {
		rp.surfaceViewers.Store(0)
		next = 0
	}
	if next == 0 && rp.activeTx.Load() == 0 {
		_ = rp.conn.Notify("surface.stopAllStreams", nil)
	}
}

// Stop 优雅停止指定插件并确保 PID 完全退出（供更新、卸载、重载和空闲回收调用）。
func (m *Manager) Stop(ctx context.Context, id string) error {
	m.mu.Lock()
	rp, ok := m.running[id]
	if ok {
		delete(m.running, id)
	}
	m.mu.Unlock()
	if !ok {
		return nil
	}
	return stopRunningPlugin(ctx, rp)
}

// Shutdown 优雅停止全部运行中插件并关闭托管器（possed 退出或交接前调用）。
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.stopped = true
	close(m.stopCh)
	list := make([]*runningPlugin, 0, len(m.running))
	for id, rp := range m.running {
		list = append(list, rp)
		delete(m.running, id)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, rp := range list {
		wg.Add(1)
		go func(r *runningPlugin) {
			defer wg.Done()
			_ = stopRunningPlugin(ctx, r)
		}(rp)
	}
	wg.Wait()
}

func stopRunningPlugin(ctx context.Context, rp *runningPlugin) error {
	graceCtx, cancel := context.WithTimeout(ctx, pluginShutdownGrace)
	_ = rp.conn.Call(graceCtx, "plugin.shutdown", nil, nil)
	cancel()
	_ = rp.conn.Close()

	select {
	case <-rp.exited:
		return nil
	case <-time.After(pluginShutdownGrace):
	}
	terminateProcessGroup(rp.proc)
	select {
	case <-rp.exited:
		return nil
	case <-time.After(500 * time.Millisecond):
		killProcessGroup(rp.proc)
		<-rp.exited
		return nil
	}
}

func terminateProcessGroup(proc *os.Process) {
	if proc == nil || proc.Pid <= 0 {
		return
	}
	_ = syscall.Kill(-proc.Pid, syscall.SIGTERM)
	_ = proc.Signal(syscall.SIGTERM)
}

func killProcessGroup(proc *os.Process) {
	if proc == nil || proc.Pid <= 0 {
		return
	}
	_ = syscall.Kill(-proc.Pid, syscall.SIGKILL)
	_ = proc.Kill()
}

func (m *Manager) idleLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			now := time.Now()
			var idle []*runningPlugin
			m.mu.Lock()
			for id, rp := range m.running {
				if rp.activeTx.Load() > 0 || rp.surfaceViewers.Load() > 0 {
					continue
				}
				last := time.Unix(0, rp.lastUsedUnix.Load())
				if now.Sub(last) >= rp.idleTimeout {
					idle = append(idle, rp)
					delete(m.running, id)
				}
			}
			m.mu.Unlock()
			for _, rp := range idle {
				go func(r *runningPlugin) {
					_ = stopRunningPlugin(context.Background(), r)
				}(rp)
			}
		}
	}
}

// Statuses 返回所有已安装插件的实时运行与内存占用快照。
func (m *Manager) Statuses(ctx context.Context) []RuntimeStatus {
	installed := m.reg.List()
	m.mu.Lock()
	runCopy := make(map[string]*runningPlugin, len(m.running))
	for k, v := range m.running {
		runCopy[k] = v
	}
	errCopy := make(map[string]string, len(m.lastErr))
	for k, v := range m.lastErr {
		errCopy[k] = v
	}
	m.mu.Unlock()

	budget := 128
	out := make([]RuntimeStatus, 0, len(installed))
	for _, p := range installed {
		st := RuntimeStatus{
			ID:        p.Manifest.ID,
			LastError: errCopy[p.Manifest.ID],
		}
		if rp, ok := runCopy[p.Manifest.ID]; ok {
			st.Running = true
			st.PID = rp.pid
			st.StartedAt = rp.startedAt
			st.ActiveTx = rp.activeTx.Load()
			st.SurfaceViewers = rp.surfaceViewers.Load()
			if bytes, _ := procmem.TreeFootprintBounded(ctx, rp.pid, &budget); bytes > 0 {
				st.MemoryKB = bytes / 1024
			}
		}
		out = append(out, st)
	}
	return out
}

// LogPath 返回指定插件的合并日志文件路径。
func LogPath(home, id string) string {
	return filepath.Join(PluginLogsDir(home), "plugin-"+id+".log")
}

func openPluginLog(home, id string) (*os.File, error) {
	dir := PluginLogsDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	p := LogPath(home, id)
	if fi, err := os.Stat(p); err == nil && fi.Size() >= pluginLogMaxBytes {
		_ = os.Rename(p, p+".1")
	}
	return os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}
