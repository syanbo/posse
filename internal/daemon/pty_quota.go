package daemon

// ptyStatus 描述常驻进程当前托管的活跃 PTY 数量与系统 PTY 上限。
type ptyStatus struct {
	// Active 是常驻进程当前托管的活跃 PTY 数量（运行中终端）。
	Active int `json:"active"`
	// Limit 是系统允许的 PTY 上限（macOS 取自 sysctl kern.tty.ptmx_max）；不可读取时为 0。
	Limit int `json:"limit,omitempty"`
}

// systemPTYLimitFn 允许单测注入或覆盖系统 PTY 上限查询。
var systemPTYLimitFn = systemPTYLimit

// ptyStatusSnapshot 构造 daemon.status 暴露的 PTY 状态快照（仅观测，不做自动 park）。
func (d *Daemon) ptyStatusSnapshot(active int) *ptyStatus {
	st := &ptyStatus{Active: active}
	if limit, ok := systemPTYLimitFn(); ok && limit > 0 {
		st.Limit = limit
	}
	return st
}
