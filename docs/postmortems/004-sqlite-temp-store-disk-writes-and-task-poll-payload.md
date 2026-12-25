# 004: SQLite 临时表高频写盘与任务每秒轮询大载荷

日期：2026-12-23 · 级别：P1 · 模块：`internal/store`, `internal/daemon` · 修复：`5dfe9d77`

## 现象

桌面常驻运行期间出现持续高频磁盘写入，同时每秒轮询任务列表时载荷过大，随着历史任务和定时记录累积，读写延迟与内存抖动明显上升。

## 根因

1. `internal/store/store.go` 打开读写 SQLite 连接时未设置 `temp_store=MEMORY`（`_pragma=temp_store(2)`），含 `ORDER BY` / `IN` / 子查询的临时 B-Tree 频繁落盘。
2. 桌面每秒轮询 `task.list` 时拉取了完整 `Task` 记录（包含 `spec`、`summary` 等大文本列）以及额外关联查询。
3. `ScheduleIDsByTasksContext` 把全部 `taskIDs` 拼进单条 `IN (?, ?, ...)`，任务数超过 SQLite 参数上限时存在超限风险；且 `tasks(discussion_id)` 缺少部分索引。

## 修复与守卫

- `internal/store/store.go`：读写 SQLite DSN 统一增加 `_pragma=temp_store(2)`，并为 `tasks(discussion_id) WHERE discussion_id != ''` 补建索引；历史与记忆扫描连接同步统一。
- `internal/daemon/task.go`、`internal/store/task.go`、`internal/app/app.go`：`task.list` 新增 `compact` 模式与 `TaskSummariesContext`，桌面轮询仅返回侧栏/标题/定时归属所需的精简字段，跳过大文本列。
- `internal/store/schedule.go`：`ScheduleIDsByTasksContext` 按每批 500 个 ID 分片查询。
- 守卫测试：`internal/store/readpool_test.go`、`internal/daemon/list_test.go`。

## 教训

- 高频轮询接口（1s 级）不要直接复用详情查询结构体，必须做投影裁剪避开大文本列。
- SQLite `IN (...)` 列表必须显式分批（如 500 条），临时表策略明确设为内存（`temp_store(2)`）。
