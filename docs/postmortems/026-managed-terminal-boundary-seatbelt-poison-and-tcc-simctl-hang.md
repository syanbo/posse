# 026: 托管终端边界漏网、Seatbelt 自检毒化、iOS 截屏 TCC 挂死与分页载荷退化

日期：2027-01-01 · 级别：P0 · 模块：`internal/{agent,sandbox,daemon,app}`、`plugins/ios`、`mobile/` · 修复：`e46e1ac8`、`208be320`、`e4875a82`、`f0a66ac4`、`e6f88e26`

## 现象

1. **安全边界击穿**：只读/询问派单白名单放行双引号 `$\<newline>(cmd)`、zsh `=(cmd)` / `(e:...:)` 与 `--spec-file ~/.ssh/id_rsa`；`sandbox=workspace` 终端经 `task.start` 自定义 `command` 逃逸；托管终端可改写飞书机器人 `OwnerOpenID`/提权并借 `plugin.deviceAction` 别名绕过人工接管；`allow_round` 放行重定向与敏感路径读。
2. **Seatbelt 单例永久毒化**：`seatbeltBackend.SelfTest` 首次被已取消的 `ctx` 调用后，`sync.Once` 永久缓存 `context canceled`，同进程后续所有工作区沙箱调用全部失效。
3. **iOS 截屏挂死与 Runner 竞态**：`posse ios screenshot -o ~/Desktop/...` 卡死在 `simctl -> MDItemCreate -> __open`（macOS TCC Desktop）长达 12 分钟且无视 `--timeout`，最终拖断插件连接；`PosseIOSRunner` 的 `ConnState.idleTimer` 在 `.concurrent` 队列无锁读写。
4. **分页与内存退化**：桌面 `history.show` 在 `chat:true` 下仍全量回传 10,651 条原始 `messages`（`11.28 MB`），导致 `phys_footprint` 飙升 `+181 MB`；移动端 `HistoryScreen` 将哨兵放进 `SliverToBoxAdapter`，0 滚动瀑布拉穿全部游标页。

## 根因

1. 对托管终端写配置与设备管理 RPC（`lark.bots.*`、`plugin.deviceAction`）采用逐字段/别名黑名单而非入口默认拒绝，新增字段或设备别名即漏网。
2. `sync.Once` 无法区分真实环境失效与调用方 `ctx` 提前取消；`simctl` 直接写用户 Desktop 目录触发 App 进程 TCC 阻塞且缺少进程组清理。
3. 桌面对话视图仅需总数与子会话路径却未做轻量契约；Flutter `SliverToBoxAdapter` 挂载即建子节点，导致视口外哨兵在 `initState` 立即触发翻页。

## 修复与守卫

- **安全与沙箱**（`e46e1ac8`、`208be320`）：加固 `IsSafeManagedDispatchCommandLine` 并收口敏感路径检查到 `internal/agent`；`lark.bots.*` 与写类 `plugin.deviceAction` 入口统一 `deskRejectTerminalPeer`；`workspace` 沙箱 `task.start` 对自定义 `command`/不支持引擎 fail-closed；`seatbeltBackend.SelfTest` 仅缓存有效 `ctx` 结果。守卫：`readonly_test.go`、`sandbox_darwin_test.go`、`permission_rpc_test.go`、`lark_task_agent_test.go`、`plugins_test.go`。
- **iOS 插件与并发**（`e4875a82`）：`screenshot` 解析 `--timeout` 并一律经 `os.TempDir()` 中转、`simctl` 按进程组强杀；`RunnerServer.swift` 用私有 `NSLock` 保护 `ConnState.idleTimer`。守卫：`cli_test.go`、`iossim_test.go`。
- **分页与载荷**（`208be320`、`f0a66ac4`、`e6f88e26`）：`history.show` 新增 `chatOnly`（实测 `11.28 MB → 23.1 KB`，缩减 476×）；移动端哨兵迁入懒构建 `SliverList.builder` 并校验视口距离。守卫：`history_chat_test.go`、`ui_memory_guards_test.go`、`history_paging_test.dart`。

## 教训

1. **配置与控制面 RPC 对托管终端必须默认拒绝（`deskRejectTerminalPeer`），绝不靠逐字段或设备别名黑名单兜底。**
2. **进程级自检单例缓存（`SelfTest`）严禁缓存调用方 `ctx.Err() != nil` 的取消错误。**
3. **跨进程子命令（`simctl` 等）先写 `os.TempDir()` 再由本进程落盘，并配置进程组取消；Flutter 滚动加载哨兵必须放入懒构建 sliver 并核验视口距离。**
