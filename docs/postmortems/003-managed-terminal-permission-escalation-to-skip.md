# 003: 托管终端子进程可将机器人或直聊提权至 skip

日期：2026-12-23 · 级别：P0 · 模块：`internal/daemon` · 修复：`7239cfc1`

## 现象

运行在 Posse 托管终端里的 Agent 子进程可以通过本地 CLI / RPC 调用 `bot.save` 或 `bot.chat.config`，新建 `permission=skip`（免审批自动执行）的机器人，或把已有的只读/审批档位机器人及直聊会话自行提权到 `skip`。

## 根因

`Daemon.roleSave`（`internal/daemon/bot.go`）和 `Daemon.applyBotChatConfig`（`internal/daemon/bot_chat.go`）未对来自托管终端子进程的 `BotPermSkip` 写入做同级拦截：只要 Agent 能调用 `posse` CLI，就可以绕过人工审批权限模型替自己开一条无审批通道。

## 修复与守卫

- `internal/daemon/bot.go`：`roleSave` 检查目标 `Permission == store.BotPermSkip` 时，若非已存在的 `skip` 机器人（仅允许编辑描述/模型或降权到 `ask`/`readonly`），调用 `d.deskRejectTerminalPeer(ctx, "bot.save (permission=skip)")` 拒绝托管终端子进程。
- `internal/daemon/bot_chat.go`：`applyBotChatConfig` 解析成员生效权限（含继承自全局机器人的权限），从非 `skip` 切到 `skip` 时同样调用 `d.deskRejectTerminalPeer` 拦截。
- 守卫测试：`internal/daemon/permission_rpc_test.go`。

## 教训

- 权限边界不能只靠提示词或前端隐藏按钮，所有能创建或修改执行权限的 RPC 必须在 daemon 侧按调用来源强制校验。
- 凡涉及免审批（`skip`）、凭据、跨用户隔离或远程操控授权的新增 RPC，都必须审视“托管终端里的 Agent 调它能不能自我提权”。
