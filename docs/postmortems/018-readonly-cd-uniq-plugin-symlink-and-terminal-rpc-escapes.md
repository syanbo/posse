# 018: 只读命令 uniq/cd 绕过、插件软链逃逸与终端越权门禁漏网

日期：2026-12-26 · 级别：P0 · 模块：`internal/agent`, `internal/plugin`, `internal/daemon` · 修复：`f5c7800a`, `7ab35a30`

## 现象

全仓安全审计复现三类可直接击穿权限或文件系统边界的问题：
1. 只读角色（`POSSE_READONLY=1`）下，`uniq in out` 可通过第 2 个位置参数写/覆盖任意文件；`cd ~ && grep -r ... .`、`cd ~/.docker && cat config.json` 可借 `cd` 绕过敏感祖先目录拦截。
2. 插件 `.tar.gz`/`.zip` 含多级软链链条时，解压阶段仅做词法校验且 `ResolveInside` 在目标尚未落盘（`ENOENT`）时静默跳过 `EvalSymlinks`，可将文件写到插件目录之外。
3. 托管终端可直连本机 socket 调用 `daemon.handoff`、`bot.presets`（`permission=skip`）或 `discussion.member.{add,update}`（伪造 JSON `caller`）完成越权提权（003 同类漏网）；飞书群收紧 `MaxPermission` 时仅杀空闲 worker 未解绑 `disc_members.task_id/worker` 且漏收敛同群其他成员。

## 根因

- `internal/agent/readonly.go`：`uniq` 未校验操作数个数；`cd` 无条件放行且未跨分句跟踪 CWD，`IsSensitiveAncestorPathInDir` 遗漏 `~/.config`、`~/.docker` 等多层敏感项父目录。
- `internal/plugin/{manifest,installer}.go`：`ResolveInside` 仅在目标已存在时执行 `EvalSymlinks`；解压创建软链前未基于磁盘真实父路径验证链接目标，写文件前未阻止同名软链碰撞。
- `internal/daemon/{handoff,bot,discussion,lark_rpc}.go`：新增或演进的写 RPC 丢弃 `ctx` 或信任可伪造的 JSON `caller`，未统一经 `deskRejectTerminalPeer` / `rejectReadOnlyRoleMutation` 校验；`reconcileLarkChatBindings` 未按整个 `DiscussionKey` 遍历成员，也未原子释放 `disc_members` 绑定。

## 修复与守卫

- `internal/agent/readonly.go`：新增 `isSafeReadOnlyUniq`、`isSafeReadOnlyCD`、跨分句 CWD 追踪与敏感父目录检查。
- `internal/plugin/{manifest,installer}.go`：新增 `evalPathPrefix` 递归解析已存在父路径（兼容 macOS `/var -> /private/var`），解压阶段增加 `validateArchiveSymlink` 与写文件前软链碰撞拒绝。
- `internal/daemon/{handoff,bot,discussion,lark_rpc}.go`：补齐 `ctx` 门禁，收紧飞书群权限时遍历同群全部成员并走 `ReleaseWorker + closeDiscWorker`（忙碌时置 `ApplyPending`）。
- 守卫测试：`internal/agent/readonly_test.go`、`internal/plugin/plugin_test.go`、`internal/daemon/{handoff,permission_rpc,lark_chain}_test.go`。

## 教训

- 只读命令白名单必须逐项核对带输出文件操作数的 POSIX/GNU 命令（如 `uniq`）以及改变后续分句解析上下文的内置命令（如 `cd`）。
- 校验未创建路径是否落在根目录内，绝不能因 `EvalSymlinks` 返回 `ENOENT` 就放行，必须沿父目录向上解析到首个真实存在路径再比对。
- 所有可启动进程、批量建机器人或变更成员权限的 RPC 都必须基于 `ctx` 中的 `PeerPID` 校验调用方，禁止以请求体字段替代身份认证。
