# 025: 空闲态状态栏内存轮询触发 Metal trim 自激重绘导致 78MB 显存震荡

日期：2026-12-25 · 级别：P1 · 模块：`internal/app` · 修复：`116142bd`, `70a91af2`

## 现象

Posse 桌面端进入空闲态满 2 秒后，Metal 显存裁剪释放约 76–78MB GPU 显存，右下角底栏内存数字随之下降；紧接着下一次重绘又把显存重新分配回来，每 3 秒左右出现一次 78MB 显存震荡，空闲态 `phys_footprint` 无法回落。

后续在远端主机视图与短开闭内存浮窗场景中，还发现 `lastPoll.selfKB` 基线与主线程已展示数值失步的问题。

## 根因

1. `internal/app/app.go` 的 `refreshRequest` 此前仅靠 `samePoll` 判定是否需要刷脏。窗口空闲触发 Metal 2s `trimAfter` 释放显存后，`selfMB` 与 `totalMB` 变小，`samePoll` 认为状态变化并触发整窗重绘。
2. 这次重绘只为更新底栏数字，但提交新帧会立即打断 Metal 空闲裁剪并重建渲染目标与显存缓冲，2 秒后再次触发 `trimAfter`，形成周期性自激震荡。
3. 远端视图底栏不展示本机 `selfKB`，仅悬停底栏芯片不应触发本机内存刷脏；内存浮窗短开闭或异步 `loadMemory` 晚到时，若直接推进 `memSig` 或未把主线程展示值同步回 `lastPoll`，会让轮询基线与界面脱节。

## 修复与守卫

- `internal/app/app.go`：新增 `skipSelfOnlyMemoryPoll` 与 `samePollExceptSelf`。本机视图仅有窗口自身内存变化时，若未打开内存浮窗（`memOpen`）且未悬停底栏内存芯片（`memHover`），跳过仅 `selfKB` 下降及无运行中终端时低于 `idleSelfMemHysteresisKB`（16MiB）的微小上升；远端视图仅在 `memOpen > 0` 时放行。
- `internal/app/app.go`、`internal/app/memory.go`：新增 `setSelfKB` 与无锁 `displayedSelfKB`，主线程更新自身内存时同步写入 `windowOwner`，供 `refreshRequest` 比较前对齐 `lastPoll.selfKB`；`loadMemory` 按 `loadGen` 代次与 `m.open` 门禁刷脏，浮窗已关闭时不再推进 `memSig`。
- 守卫测试：`internal/app/memory_test.go`（`TestSkipSelfOnlyMemoryPollBreaksTrimOscillation`、`TestMemoryButtonHoverAndPopoverTrackInspectCounters`、`TestRefreshRequestSkipsSelfDropAndRefreshesWhenPopoverOpen`、`TestRemoteMemoryPollUpdatesOwnerSelfKBAndSkipsHoverOnly`、`TestShortOpenCloseMemoryPopoverSyncsLastPollBaselineAndLoadGen`）。

## 教训

- 底栏或调试面板展示进程自身内存时，禁止因 `selfKB` 下降触发整窗重绘，否则会在 GPU 空闲释放显存后立即重建显存并制造自激震荡。
- 后台轮询依赖上次快照（`lastPoll`）做差量跳过时，主线程绕过轮询直接更新界面展示值的路径必须同步回写对齐基线。
- 浮窗异步加载回调必须同时校验代次（`loadGen`）与当前打开状态，防止关窗后晚到结果唤醒空闲窗口。
