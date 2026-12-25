# 005: reactiveOn 仅按 inBuild 去重导致浮层刷新卡死

日期：2026-12-25 · 级别：P1 · 模块：`internal/app`, `third_party/mygo/ui` · 修复：`d2f8355d`

## 现象

套餐用量浮层（以及跨 `ui.DynamicOn` / `ui.Show` / `ui.Popover` 挂载的子视图）在数据更新后界面停滞不刷新；同时打开或关闭设置窗、角色窗等次级窗口时，可能劫持或误清主窗口的 `postCtx`，导致后台回调无法唤醒主窗消费更新。

## 根因

1. `app.reactiveOn`（`internal/app/app_signal.go`）原本用 `if a.sigs.inBuild > 0` 直接短路跳过创建 `ui.Dynamic`。当外层仅置了 `inBuild`、订阅的是不同细粒度域信号，或中途跨越了 `Owner.Run` 非跟踪边界（`ui.DynamicOn` / `ui.Show` / `ui.Popover`）时，内层视图被错误短路，完全丢失信号订阅。
2. `bindWindowCtx` 用单个 `postCtx.Store(c)` 并在 `OnCleanup` 里 `CompareAndSwap(c, nil)`：动态重建“先建新子树、后清旧子树”以及次级窗口开关都会覆盖或清空仍存活的主窗口上下文。

## 修复与守卫

- `third_party/mygo/ui/tracked.go`：暴露 `ui.Tracking()` 查询当前是否处于响应式跟踪作用域内。
- `internal/app/app_signal.go`：引入 `reactiveSig` 与 `subsumedByActive(sig)`，仅在 `ui.Tracking()` 为真且外层无条件 `reactiveOn` 真正覆盖目标信号时才去重短路，解耦 `inBuild`；将 `postCtx` 改为按上下文独立引用计数 + 挂载顺序保序（`postCtxRefs` / `postCtxOrder`），首个存活窗口（主窗）始终优先。
- 守卫测试：`internal/app/planusage_test.go`。

## 教训

- `inBuild` 只表示“当前处于构建调用栈内”，不能用来替代“当前处于同域响应式跟踪作用域内”。
- 跨越 `Show` / `Popover` / `DynamicOn` 边界时，必须用 `ui.Tracking()` 确认跟踪链未断，绝不能盲目短路子订阅。
- 多窗口共享上下文指针时，单槽 `Store + CompareAndSwap` 必然在重建或副窗关闭时竞态，应按对象引用计数并保留主窗优先级。
