# 008: 网页标签切换时 Metal 事务切换与同轮重入导致 1 秒死锁卡顿

日期：2026-12-05 · 级别：P0 · 模块：`third_party/mygo/internal/darwin`, `third_party/mygo/internal/gpu/metal` · 修复：`b1e9d24b`（关联 `380c5ce3`）

## 现象

在含内嵌 WebView 网页标签与普通终端/视图之间切换时，窗口界面偶发僵死约 1 秒（`CAMetalLayer nextDrawable` 超时），交互明显卡顿。

## 根因

Posse 为压低常驻显存将 Metal drawable 池上限保持在 2 个（`380c5ce3`，因闪烁光标 + 1s 轮询导致上游 2s 空闲回收永不触发，省 ~30 MB）。在此前提下存在两条触发 1 秒超时的路径：

1. 同一 Core Animation runloop 轮次（`caPass`）内刚以 `presentsWithTransaction` 同步提交过一帧，事务尚未真正 commit 前，因较慢帧结束时 `lastFrame` 仍停在帧开始时刻，被 `RequestFrame` 误判为空闲后首帧而同轮次 `drawSoon` 重入，再次向 2-drawable 池要 `nextDrawable` 形成主线程互等。
2. 从 `presentsWithTransaction` 同步帧切回异步帧（如切出网页标签）时，未在显式 `CATransaction` 中先关闭 `presentsWithTransaction`，导致主线程同步取 `nextDrawable` 与刚提交的事务 drawable 互相等待 1 秒超时。

## 修复与守卫

- `third_party/mygo/internal/darwin/surface.go`：`frameNow` 结束时刷新 `s.lastFrame`；在 `RequestFrame`、`drawSoon`、displayLink 与 `mygoTimer:` 中增加 `s.framePass == caPass` 保护，同轮次已提交事务帧一律推迟到下一刷新周期。
- `third_party/mygo/internal/gpu/metal/metal.go`：退出 `presentsWithTransaction` 时先在显式 `CATransaction` 中复位开关，再由后台 `presenter` 暂存下一张 drawable（`r.stash`）。
- 维护登记：`third_party/mygo/POSSE.md`。

## 教训

- `presentsWithTransaction` 帧在当前 runloop 轮次未 commit 前绝不能二次重入取 drawable。
- 升级 `third_party/mygo` 时，2-drawable 上限必须与 `caPass` 重入保护及后台 `presenter` 暂存成套保留，缺一就会复发 1 秒卡死。
