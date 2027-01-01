# 021: 飞书任务智能体外部评论提权、代答挂起提问与热 worker 复用逃逸

日期：2026-12-30 · 级别：P0 · 模块：`internal/lark`, `internal/daemon`, `internal/store` · 修复：`abf2c7d0`

## 现象

飞书任务智能体开启外部白名单协作时，存在四条权限越界路径：
1. 外部白名单用户在主人创建的任务下发评论时，会话沿用主人绑定与既有高权限热 worker，外部指令在主人权限下继续执行。
2. 主人高权限任务挂起等待 `posse task ask` 人工答复（`LarkTaskRunWaitingHuman`）期间，外部用户发表评论可直接代答并续跑原执行，或发非回复评论跌落普通追问分支并清掉 `PendingQuestionID`。
3. 提醒任务触发时将未授权评论和外部评论直接拼进提示词，同时仍按任务创建者赋予主人信任级，造成提示词注入或权限回升。
4. 任务执行结束决定是否允许文件交付（`AllowFileDelivery`）时，若 `tickTaskProgress` 提前移除内存 `activeTaskExec` 或常驻进程重启，外部执行可能借残留的 `TrustOwner` 外泄工作区文件。

## 根因

- `internal/lark/task_agent.go`：`handleTaskCreateOrReminder` 未按白名单过滤历史评论，也未在发现既有外部评论或历史 `TrustExternal` 时降级；`handleTaskCommentEvent` 在场景 1 漏校挂起提问所属执行的真实信任级，场景 2 仅按当次评论者 `isOwner` 判定而未单调锁定降级；`onTaskExecFinished` 仅校验 `run.Trust == store.TrustOwner`，缺少 `binding.IsOwner` 与持久化执行信任标记核对。
- `internal/daemon/lark_host.go`：`EnsureDiscussion` 仅同步 `chatType == "p2p"` 的归属，外部用户介入 `chatType == "task"` 时既未将 `binding.IsOwner` 降为 `false`，也未轮换同讨论的高权限热 worker。
- `internal/store/discussion.go`：`updateMember` 仅在成员配置字段变化时递增 `ConfigVersion`，飞书任务或群收紧权限显式置 `ApplyPending=true` 时版本号不变，导致 `ExecStarting` 窗口结束后 `BindWorker` 丢失 `apply_pending=1`（与 `014` 同类）。

## 修复与守卫

- `internal/lark/task_agent.go`：建任务与提醒时过滤未授权评论并检测既有外部评论，一旦存在外部参与者即单调锁定 `effOwner=false`；挂起等待主人答复期间按 `QuestionSnapshot` 和 `ExecutionSnapshot` fail-closed 拦截所有外部评论；`onTaskExecFinished` 用 `run.Trust == TrustOwner && binding.IsOwner && !isExternalExec` 门禁文件交付，并以持久化 `ExecutionSnapshot.IsExternal` 兜底。
- `internal/daemon/lark_host.go`：`EnsureDiscussion` 在 `chatType == "task"` 且 `b.IsOwner && !isOwner` 时将 `b.IsOwner` 单调降为 `false`，调用 `tightenTaskDiscussionWorkers` 取消在途审批、释放空闲热 worker 并对运行中成员置 `ApplyPending=true`。
- `internal/store/discussion.go`：`updateMember` 在 `applyPending && m.ApplyPending` 时同步递增 `ConfigVersion`。
- 守卫测试：
  - `internal/daemon/lark_task_agent_test.go`（`TestLarkTaskBindingDowngradesOwnerPermissionOnExternalComment`）；
  - `internal/lark/task_agent_test.go`（`TestTaskAgentExternalCommentDowngradesTrustAndBlocksFileExfilAndOwnerQuestion`）。

## 教训

- 共享任务与讨论的信任级只能单调降级：一旦外部用户介入，后续轮次不得回升为主人权限，并须立即轮换同讨论既有高权限热 worker。
- 显式置 `ApplyPending=true` 时必须同步递增 `ConfigVersion`，防止启动窗口结束后的 `BindWorker` 抹掉待生效轮换标记。
- 文件外发与高权限续跑的异步回调不能只依赖内存态 map，必须回查持久化快照并按 fail-closed 判定。
