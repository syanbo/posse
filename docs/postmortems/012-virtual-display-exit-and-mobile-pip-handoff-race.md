# 012: 虚拟屏退出竞态、移窗结果丢失与移动端全屏/小窗交接错乱

日期：2026-12-21 · 级别：P1 · 模块：`internal/daemon`, `internal/desk`, `mobile/lib/desk` · 修复：`9a258ff9`, `26ff257a`

## 现象

1. 手机端在全屏远程桌面与 2D 悬浮小窗（PiP）之间切换或快速关闭时，偶发旧会话状态残留、双流互踩或虚拟屏开关显示与真实显示器状态脱节。
2. Mac 侧虚拟屏退出或抢占切换时存在清理竞态，向手机端移动窗口后结果无法可靠回传。

## 根因

1. 移动端 `DeskPipController` 启动新流或切后台时，以通用 `virtualActive` 而非当前真实观看态 `_displays.watchingVirtual` 判断是否同步/恢复虚拟屏；且重启小窗时未重置 `_macLocked`、`_noAccess`、`_cachedWindows` 与防抖器，流结束栅栏（`_deskEnded`）与上一轮退订/停解码器之间存在交接序号与关闭竞态。
2. 桌面 daemon 侧 `deskState` 未按观看会话代次 `gen` 串行隔离移窗结果等待者（`moveWinWaiters`），虚拟屏退出和 AX 窗口匹配在并发切换下互相踩踏。

## 修复与守卫

- `internal/daemon/desk.go`、`internal/desk/vdisplay_darwin.go`：增加按 `d.desk.gen` 校验的 `moveWinWaiters` / `OnMoveWindowResult` 回传通道，收敛虚拟屏退出竞态并修正 AX 窗口精准匹配。
- `mobile/lib/desk/{pip_controller,pip_handoff,desk_page,display_picker}.dart`：切前统一经 `deskWatchBarrier.waitPrevious()` 等上一轮退订与原生解码器完全停止；启动时全量重置状态并补齐 `_deskEnded` `Completer` 栅栏；以 `_displays.watchingVirtual` 作为虚拟屏面板唯一真相。
- 守卫测试：`internal/desk/vdisplay_test.go`、`mobile/test/desk_pip_test.dart`、`mobile/test/desk_interactions_test.dart`。

## 教训

- 全屏与小窗共享同一远端视频流和硬件解码器时，交接必须带显式异步栅栏（等旧流与解码器彻底停稳再启新流）与单调代次号，避免双流并存互相覆盖。
- 移动端后台挂起/重连后，必须按服务端真实回传的 `displays` 状态驱动开关，不能依赖本地记忆标志。
