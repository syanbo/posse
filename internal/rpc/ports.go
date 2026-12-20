package rpc

// ListeningPort 描述受管终端进程树内正在监听的本地 TCP 端口。
type ListeningPort struct {
	Port       uint16 `json:"port"`
	PID        int    `json:"pid"`
	Addr       string `json:"addr"`
	ProcName   string `json:"procName,omitempty"`
	TerminalID string `json:"terminalId"`
}

// WorkspacePorts 是一个工作区内全部运行中终端监听的端口汇总。
type WorkspacePorts struct {
	WorkspaceID string          `json:"workspaceId"`
	Ports       []ListeningPort `json:"ports"`
}

// DaemonPortsResult 是 daemon.ports 的返回结果。
type DaemonPortsResult struct {
	Workspaces []WorkspacePorts `json:"workspaces"`
	Truncated  bool             `json:"truncated,omitempty"`
}

// TerminalKillPortParams 是 terminal.killPort 的参数：指定归属终端与要停止的监听进程 PID。
type TerminalKillPortParams struct {
	Terminal string `json:"terminal"`
	PID      int    `json:"pid"`
	Port     uint16 `json:"port,omitempty"`
}

// TerminalKillPortResult 是 terminal.killPort 的结果。
type TerminalKillPortResult struct {
	Killed bool `json:"killed"`
}
