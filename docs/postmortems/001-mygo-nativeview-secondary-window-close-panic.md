# 001: 关闭含 NativeView 的次级窗口触发引擎越界 panic

日期：2026-12-18 · 级别：P0 · 模块：`third_party/mygo/ui` · 修复：`368c719d`

## 现象

关闭嵌入了原生 `NSView`（`ui.NativeView`）的次级窗口时，程序直接越界 panic 并导致整个 Posse 应用退出。

## 根因

窗口关闭顺序为：`detachContent` → `engine.close()` 清空 `e.nodes`（切片置 `nil`）→ 触发窗口 `OnClosed` 回调调用 `ReleaseNativeView` → `platformView.leave()` 仍对已关闭引擎执行 `p.w.e.mark(p.w.e.root, dirtyPaint)`。

此时 `e.root` 仍保留旧节点 ID，`e.nodes` 已被清空，`e.mark` 只检查了 `id == 0`，访问 `e.nodes[id]` 直接越界崩溃。

## 修复与守卫

- `third_party/mygo/ui/window.go`：`engine.close()` 在清空 `e.nodes` 的同时将 `e.root = 0`。
- `third_party/mygo/ui/webview.go`：`platformView.leave()` 在释放完底层原生视图后，若 `p.w == nil || p.w.e == nil || p.w.e.closed` 直接返回，不再触发脏标。
- `third_party/mygo/ui/node.go`：`engine.mark` 增加 `e.closed || int(id) >= len(e.nodes)` 边界防护。
- 守卫测试：`third_party/mygo/ui/posse_nativeview_close_test.go`。

## 教训

- 次级窗口关闭回调（`OnClosed` / `OnCleanup`）可能晚于引擎内部数组清空，任何释放路径都不能假设 `engine` 仍处于可脏标状态。
- `third_party/mygo` 升级做三方合并时必须保留该补丁和对应测试（已同步登记在 `third_party/mygo/POSSE.md`）。
