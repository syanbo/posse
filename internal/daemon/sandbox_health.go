package daemon

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"posse/internal/sandbox"
)

// sandboxStatus 记录常驻进程启动期操作系统沙箱 canary 自检结果，随 daemon.status 透出给 CLI 与桌面告警 UI。
type sandboxStatus struct {
	Backend   string    `json:"backend"`
	Available bool      `json:"available"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

type sandboxHealthState struct {
	mu     sync.RWMutex
	status *sandboxStatus
}

func (s *sandboxHealthState) snapshot() *sandboxStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.status == nil {
		return nil
	}
	cp := *s.status
	return &cp
}

func (s *sandboxHealthState) set(st sandboxStatus) {
	s.mu.Lock()
	s.status = &st
	s.mu.Unlock()
}

// runSandboxSelfTest 在后台或测试中运行一次内核沙箱金丝雀自检并缓存结果。
// 进程主动退出取消时不记录虚假告警；自检失败时打印日志并通过 daemon.status 提前向界面告警。
func (d *Daemon) runSandboxSelfTest(ctx context.Context) sandboxStatus {
	b := currentWorkspaceSandboxBackend()
	if b == nil {
		b = sandbox.Default()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := b.SelfTest(probeCtx)
	if ctx.Err() != nil {
		return sandboxStatus{Backend: b.Name(), CheckedAt: time.Now()}
	}
	st := sandboxStatus{
		Backend:   b.Name(),
		Available: err == nil,
		CheckedAt: time.Now(),
	}
	if err != nil {
		st.Error = strings.TrimSpace(err.Error())
		log.Printf("sandbox self-test (%s) failed: %s", st.Backend, st.Error)
	}
	d.sandboxHealth.set(st)
	return st
}

func (d *Daemon) startSandboxSelfTest(ctx context.Context) {
	d.runSandboxSelfTest(ctx)
}

func (d *Daemon) sandboxStatusSnapshot() *sandboxStatus {
	return d.sandboxHealth.snapshot()
}
