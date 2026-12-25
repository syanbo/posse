# 009: 常驻进程单连接事务重入数据库与锁序死锁

日期：2026-12-06 · 级别：P0 · 模块：`internal/daemon`, `internal/store` · 修复：`c0382db9`, `a6b94241`

## 现象

群聊领取角色任务或并发执行终端/交接操作时，`possed` 常驻进程完全卡死无响应，所有客户端 CLI 与窗口 RPC 挂起。

## 根因

1. **事务内回调重入单连接 SQLite（`c0382db9`）**：`store.ClaimExecution` 在单写连接事务内回调 `d.renderContext`，而 `renderContext` 又调用 `d.store.Role(...)` 重新向同一个单连接池申请连接，直接自死锁。
2. **跨模块锁序反转与写连接争用（`a6b94241`）**：持有 `handoff.startMu` 期间调用 `lockTerminal` / `destroyTerminal` 与另一路径锁序相反；且读写共享单一 SQLite 连接，长事务期间只读查询全被堵死。

## 修复与守卫

- `internal/daemon/discussion.go`：`renderContext` 改为无 `*Daemon` 依赖的纯函数，角色信息由 `ClaimExecution` 在事务内一并查好经 `src.Roles` 传入，彻底禁止事务回调内再查 `d.store` 或做外部 I/O。
- `internal/store/store.go`：为非内存 SQLite 拆分独立 `query_only(1)` 只读连接池（`readDB`），读写解耦。
- `internal/daemon/sigusr1_unix.go`：接入 `SIGUSR1` 协程栈转储与退出诊断兜底，现场卡死可直接抓全量堆栈。
- 静态 AST 守卫测试：
  - `internal/store/tx_guard_test.go`（`TestStoreTransactionsAreSelfContained`：禁止事务内重入 `s.db`/`s.readDB`、禁止调 Store 查库方法、禁止 `os`/`net`/`exec`/`syscall` I/O）；
  - `internal/daemon/deadlock_guard_test.go`（`TestRenderContextAndStartMuLockOrderGuards`：校验 `renderContext` 纯函数性与 `handoff.startMu` 锁序禁令）；
  - `internal/store/readpool_test.go`、`internal/daemon/role_p1_test.go`。

## 教训

- SQLite 事务回调只能做纯内存计算，所需数据必须在事务内提前查齐打包传入，严禁回调里再次触碰 `Store` 或外部 I/O。
- 靠人工记锁序迟早破防，关键锁序与事务边界应写成 AST 静态守卫测试编入 `go test ./...`。
