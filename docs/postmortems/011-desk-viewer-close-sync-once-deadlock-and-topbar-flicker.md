# 011: 远程桌面观看窗 sync.Once 关窗重入死锁与顶栏每秒闪烁

日期：2026-12-17 · 级别：P0 · 模块：`internal/app` · 修复：`a34c46fb`

## 现象

1. 通过菜单、退出应用或主窗关闭触发远程桌面观看窗 `dw.close(true)` 时，主线程直接死锁卡死。
2. 远程桌面观看窗的顶栏按钮每秒闪烁一次，悬停 Tooltip 和下拉菜单频繁被打断收起。

## 根因

1. `deskViewerWindow.close(closeWin bool)` 原本用 `dw.closeOnce.Do(...)` 包裹整个关闭流程，并在 `Do` 内部末尾调用 `dw.win.Close()`。而 `dw.win.Close()` 会同步触发 `win.OnClosed` 回调，在同一个主线程栈上重入 `dw.close(false)`；Go `sync.Once.Do` 发现首次执行尚未返回，原地阻塞等待自身，直接死锁。
2. 观看窗顶栏 `ui.Dynamic` 订阅了主窗口的 `owner.sigs.track()`，且 `invalidateStats()` 每秒更新 FPS/RTT 指标时调了 `owner.invalidateWin(dw.win)` 触发全局脏标，导致每秒整块重建顶栏按钮。

## 修复与守卫

- `internal/app/desk_viewer.go`：将 `dw.closeOnce` 改为 `atomic.Bool`（`if !dw.closed.CompareAndSwap(false, true) { return }`），重入立即返回绝不死锁，同时保持先同步停掉 `CGEventTap`、再释放解码器与 `NativeView`、最后 `dw.win.Close()` 的清理顺序。
- `internal/app/desk_viewer.go`、`settings_window.go`：顶栏移除 `owner.sigs.track()` 仅订阅 `dw.rev`，`invalidateStats()` 直接 `dw.win.Invalidate()` 隔离主窗刷新。
- 守卫测试：`internal/app/desk_viewer_test.go`。

## 教训

- 凡是关闭路径内部会同步触发平台回调（如 `win.Close()` → `OnClosed`）的函数，严禁用 `sync.Once` 防重入，必须使用 `atomic.Bool.CompareAndSwap`。
- 次级独立窗口绝不能订阅主窗口的全局刷新信号，高频统计徽章（RTT/FPS）必须独立成最细粒度信号。
