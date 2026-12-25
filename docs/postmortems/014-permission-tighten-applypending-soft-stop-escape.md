# 014: 权限收紧置 ApplyPending 被静默丢弃与软停保活旧 skip 进程

日期：2026-12-25 · 级别：P0 · 模块：`internal/daemon`, `internal/store` · 修复：`34a45704`（关联 `7e548629`）

## 现象

在飞书群将绑定原生 Claude/Codex 机器人的权限从 `skip`（免审批）收紧为 `ask`/`readonly` 后，用户点击「停止」终止当前轮次时，旧 `skip` 进程没有被硬停销毁，后续消息继续复用免审批终端；或者当前序轮次仍有后台子任务在跑时，权限已收紧的成员停止当前轮次仍走软停保活了旧进程。

## 根因

存在两条独立逃逸路径（与复盘 `003` 同属权限边界缺陷）：

1. **`ApplyPending` 落库被吞**：`lark_rpc.go` 在飞书群 `EffectiveMaxPerm` 收紧且存在运行中轮次时置 `nextM.ApplyPending = true` 并调 `commitMemberConfig(m, nextM)`；但因群级权限收紧未改 `m` 自身字段（`runtimeChanged == false`），`commitMemberConfig` 走了 `UpdateMember(next)`（传 `applyPending=false`），而 `store.updateMember` 只读数据库旧值 `old.ApplyPending` 忽略入参，导致 `apply_pending` 仍落库为 `0`。
2. **`hasOtherRunningOrigins` 优先级越过权限轮换守卫**：`shouldSoftStopExecution` 先于 `ApplyPending` / `WorkerConfig != ConfigVersion` 判断是否存在其他轮次在途子任务并直接返回 `true`，放行了软停。

## 修复与守卫

- `internal/daemon/discussion_bot.go`：`commitMemberConfig` 将分支条件扩为 `runtimeChanged || m.ApplyPending || next.ApplyPending`。
- `internal/store/discussion.go`：`updateMember` 正确保留并落库显式置位的 `ApplyPending`。
- `internal/daemon/discussion_stop.go`：`shouldSoftStopExecution` 在判断 `hasOtherRunningOrigins` 之前先查 `d.store.Member(x.Member)`，凡 `m.ApplyPending || (m.WorkerConfig != 0 && m.WorkerConfig != m.ConfigVersion)` 一律返回 `false` 强制硬停。
- 守卫测试：`internal/daemon/discussion_stop_test.go`（覆盖飞书群权限收紧 `ApplyPending` 落库与 `hasOtherRunningOrigins` 并发下强制硬停）。

## 教训

- 安全/权限收紧类强硬停守卫必须排在所有“性能优化/保活”分支（如 `hasOtherRunningOrigins`）之前。
- 写配置更新方法时，绝不能在调用链中间静默忽略入参状态字段；测试不能用“顺便多改一个无关字段”的方式构造用例，否则会掩盖单字段写入失效。
