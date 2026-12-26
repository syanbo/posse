# 017: 移动端 late 字段懒求值导致冷启动永久卡死在闪屏页

日期：2026-12-26 · 级别：P0 · 模块：`mobile/lib` · 修复：`69bb341c`

## 现象

安卓真机安装冷启动后永久停在 `PosseSplash`（“A posse of agents.”），无法进入主界面或配对页。通过 Dart VM Service 检查确认 `PosseAppModel.restored` 已为 `true` 且已读取到保存的配对电脑，但根 widget 从未重建。

## 根因

`0fbd21f8` 为避免对话页触发整树重建，在 `_PosseAppState`（`mobile/lib/main.dart`）引入了状态快照字段：

```dart
late (String, String, bool, bool) _rootState = _captureRootState();
```

Dart 的带初始化表达式的 `late` 字段在首次被读取时才求值。首帧 `build()` 未读取 `_rootState`，等到异步 `restore()` 完成后触发 `_rebuild()`，比较 `final next = _captureRootState(); if (next == _rootState) return;` 时才首次求值 `_rootState`。此时 `model.restored` 已经变成 `true`，两侧快照完全相等，直接 `return` 跳过了 `setState()`，`PosseSplash` 永远收不到 `ready: true`。

## 修复与守卫

- `mobile/lib/main.dart`：移除字段声明处的懒初始化表达式，改为在 `initState()` 中立即执行 `_rootState = _captureRootState()`，在监听模型变更前锁定初始状态。
- 守卫测试：`mobile/test/splash_assets_test.dart`（`PosseApp cold start eagerly captures initial root state so restore() dismisses splash and shows WorkspaceScreen`）。

## 教训

- Dart 中用 `late T x = expr()` 做“前后状态差值比对”是隐蔽陷阱：只要首次读取发生在状态变更之后，初始化就会吞掉第一次变更。状态基线必须在 `initState()` 同步采集。
- 涉及根 widget 重建剪枝的优化，必须补一条覆盖 `restored: false -> true` 异步冷启动的真实 `PosseApp` widget 测试，并在真机上强停冷启验收。
