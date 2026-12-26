# 016: 托管终端借 desktop.call 抹除 PeerPID 与后台孤儿进程脱离父链绕过门禁

日期：2026-12-26 · 级别：P0 · 模块：`internal/daemon`, `internal/procmem` · 修复：`b2a67874`

## 现象

托管终端内的子进程可通过两条路径绕过基于 `rpc.PeerPID` 的权限边界（含 `deskRejectTerminalPeer`、`resolveRoleCaller` 及 `authorizeTerminalHistoryAccess`）：
1. 直连本机 `$POSSE_SOCKET` 调 `desktop.take`（`concurrent=true`）获取桌面控制身份后，再经 `desktop.call` 调用任意 `write=true` 接口，下游处理器看到的 `FromPeerPID` 恒为 `false`。
2. 在托管终端内执行 `(posse ... &)` 让外层子壳立即退出，后台 `posse` 进程过继给 `PID 1` 后，同样被判定为非终端外部进程。

此外，受限终端可借助未校验调用方身份的 `terminal.create`、`history.resume` 或跨机 `host.call` 派生无约束顶层终端或读取历史会话。

## 根因

- `Daemon.desktopTake` 与 `Daemon.desktopCall` 未拒绝本机托管终端连接，且 `desktopCall`（`internal/daemon/desktop_call.go`）在启动异步写操作时用 `context.Background()` 新建 `opCtx`，丢弃了原连接上下文中的 `PeerPID`。
- `isDescendantOrSamePID`（`internal/daemon/restore.go`）沿 `procmem.Parent` 上溯遇到 `ppid <= 1` 直接返回 `false`，未核对 PTY 会话首进程的 POSIX 会话 ID（`SID`）。
- `terminalCreate`、`historyResume`、`historyTrash` 与 `hostCall`（`history.*` 读分支及独立角色终端写分支）缺少与直调接口对等的终端身份校验。

## 修复与守卫

- `internal/daemon/desktop.go`、`internal/daemon/desktop_call.go`：`desktopTake` 与 `desktopCall` 入口调用 `deskRejectTerminalPeer` 拒绝托管终端子进程接入，并在 `opCtx` 中透传 `rpc.WithPeerPID`。
- `internal/procmem/procmem_{darwin,linux,other}.go`、`internal/daemon/restore.go`：新增 `procmem.SessionID`（`unix.Getsid`），父链中断时核对 `SessionID(targetPID) == rootPID` 识别同 PTY 会话下的孤儿进程。
- `internal/daemon/{terminal,history,history_trash,host_proxy}.go`、`internal/agent/readonly.go`：收口 `terminal.create`、`history.resume/trash/index` 与 `host.call` 的受限/只读终端门禁，只读白名单拒绝携带 `--host` 的跨机命令。
- 守卫测试：`internal/daemon/history_read_test.go`（`TestHistorySecurityGatesDesktopCallAndOrphanSubshell`）、`internal/daemon/host_proxy_test.go`（`TestHostCallProxyAllowlistSecurityAndReuse`）。

## 教训

- 在 RPC 转发层或异步执行器中用 `context.Background()` 派生新上下文时，必须显式透传 `PeerPID` 等不可伪造的调用源身份。
- 基于 `LOCAL_PEERPID` 判定进程是否属于某个 PTY 终端时，除遍历 `PPID` 父链外还须兜底核对 POSIX `SID`，防止后台子壳过继给 `PID 1` 后脱管。
- 新增敏感数据读取或执行态门禁时，必须同时审计 `desktop.call`、`host.call` 以及可派生新终端的旁路接口。
