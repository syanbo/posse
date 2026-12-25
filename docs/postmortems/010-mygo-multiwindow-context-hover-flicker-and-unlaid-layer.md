# 010: MyGo 多窗口上下文错读、重建悬停闪烁与未布局浮层误关

日期：2026-12-13 · 级别：P1 · 模块：`third_party/mygo/ui`, `third_party/mygo/internal/darwin` · 修复：`6a7c6971`, `ee2d2ffd`

## 现象

1. 打开设置窗/角色窗等多窗口后，窗口外或另一窗口触发的 `Signal.Set` 刷新了目标窗口的 `NewMemo`/`bindValue`/`follow`，导致错读另一窗口的主题或尺寸；macOS 无障碍在次级窗口上返回错误父节点或命中屏幕外节点。
2. `Dynamic` 局部重建节点时，指针下的列表行会闪一下默认箭头光标和未悬停底色。
3. 新挂载的浮层/菜单尚未完成首帧布局时点击，触发 `OnPressOutside` / `pressOutside()`，把 `0×0` 空框判成“点击在外部”瞬间误关下层菜单。

## 根因

1. `ui/reactive.go` 等处原先只在 `top == &outside` 时切回所属窗口上下文 `c.enter()`；当信号是在**另一个活跃窗口**上下文中触发时，`top != &outside` 但 `top != c`，上下文未切换。
2. `gone()` 在节点销毁时立刻清理悬停状态并重置光标，导致重建期间出现 1 帧空窗；同时 `PointerDown` 在 `pressOutside` 命中前未先布局刚挂载的交互浮层，也未跳过 `l.waits` 状态的浮层。

## 修复与守卫

- `third_party/mygo/ui/{reactive,flow,styleattrs}.go`：将上下文恢复条件统一改为 `top != c`，并补齐 `follow` 的窗口上下文绑定；`internal/darwin/access.go` 显式返回次级 `NSWindow` 的 `AXParent`/`AXWindow`/`AXTopLevelUIElement` 并跳过 `AccessOffscreen`。
- `third_party/mygo/ui/{engine,input,layer,transition}.go`：`e.hoverLost` 期间 `updateCursor()` 保持现光标，并在下一帧绘制前以 `e.instant = true` 无动画补做 `rehover()`；`PointerDown` 与 `pressOutside` 命中前先调用 `layoutPendingLayers()` 布局新挂浮层并跳过 `l.waits`。
- 守卫测试：`third_party/mygo/ui/posse_context_test.go`、`third_party/mygo/ui/posse_focus_test.go`、`third_party/mygo/internal/darwin/posse_access_test.go`。

## 教训

- 多窗口应用的响应式副作用判断上下文归属必须用 `top != ownerCtx`，不能只判“是否不在任意窗口内”。
- 任何 `PointerDown` 外部点击关闭逻辑，命中前必须保证新挂浮层已经布局（非 `0×0`）。
