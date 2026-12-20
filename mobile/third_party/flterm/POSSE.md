# mobile/third_party/flterm 维护与升级说明

仓内 vendored `flterm`（基线 `0.0.5`），具体补丁见 Dart 源码内 `Posse` 注释。

## 升级步骤

从 pub cache 复制新版本（仅保留 `lib/`、`LICENSE`、`README.md`、`CHANGELOG.md`、`pubspec.yaml`），删去 `pubspec.yaml` 中的 `resolution: workspace`，逐项重新应用 `Posse` 注释补丁并跑 `fvm flutter test`。

## 不可丢弃补丁的外部 TUI 原因

- **`CSI 14t/16t/18t` 应答禁调 `RenderState.update`**：`update` 会清掉 libghostty 行脏标记，Claude Code 发 `CSI 16t` 查尺寸后会把未变行（分隔线/状态栏）画残影。
- **Codex 滚动与模式 1007**：Codex 第 1 行固定输入框按坐标分区滚动（上游写死 `(0,0)` 滚不动），且关闭 DEC 模式 1007（转方向键会翻输入历史），仅在 1007 开启时把备用屏滚轮转方向键。
- **Grok 边缘色延伸**：Grok 满格涂 `#141414` 且不查背景色，须将行首尾色延伸到边距避免画框感。
- **`CSI 3J` 清屏防闪**：Cursor/Ink 重绘不带模式 2026 同步更新，按输入流计数 `CSI 3J` 短暂挂起帧（上限 1s、切备用屏立即刷），不可用 scrollback 长度变小判断（环形淘汰也会变小）。
- **小字号 ASCII 水平拉伸与移除 `ShapedRun`**：内置 `GeistMono` 不含 `liga`/`calt` 连字，连续 ASCII 标点/运算符走 `ShapedRun` 仅带来每帧大量 `Paragraph` 重建与绘制开销；统一改为逐格走 Atlas 绘制，并在 `TextLane.rasterizeText` 光栅化 `- = _ ~` 时按格宽一次性横向拉伸对齐，保持 `----|` 连贯且每帧零排字开销。
- **备用屏单帧滚轮合批与静默发送**：`TerminalControllerImpl.handleScroll` 将同帧多条 SGR 滚轮合并为单次字节写入并限制极端突发行数，经 `TerminalController.onScrollOutput` 静默发送（保持原生惯性与流水线直发，不做停等阻塞）。
- **主屏亚行平滑滚动与越界回弹**：`TerminalRenderBox` 保留 `pixels % cellHeight` 的亚行纵移量与 iOS 越界偏移（格内滑动零行重建），用 `GridRef` 补画底部露出的一行合批提交，并在手势点击、选区、链接与 IME 几何中同步换算纵移偏移；`_paintBleed` 合并相邻同色行减少 `drawRect`。
- **Android 软键盘 `scanCode == 0` 回退 `logicalKey`**：华为安全键盘（`com.huawei.secime`）等 Android 软键盘按退格/功能键发 `sendKeyEvent(KEYCODE_DEL)` 且 `scanCode == 0`，Flutter 将 `physicalKey` 落到 Android 扩展平面导致 `keyFromPhysical` 查表失败；`handleKeyEvent` 须在未命中时回退 `keyFromLogical`，且非组合态哨兵被删空或光标移到 0 时立即复位哨兵。
- **终端输入保留 `enableSuggestions: true` 及组合态收尾**：Flutter Android 引擎（`TextInputPlugin.inputTypeFromTextInputType`）将 `enableSuggestions: false` 映射为 `TYPE_TEXT_VARIATION_VISIBLE_PASSWORD`，导致华为 EMUI/HarmonyOS 强制切到安全键盘（`com.huawei.secime`），只能输英文、无法切换中文且触发防截屏；`TerminalInputClient._configuration` 须保持 `enableSuggestions: true`（`autocorrect` 仍为 `false` 以免 iOS 系统自动更正破坏终端命令，长中文建议走底部草稿栏）。开启后 Android 输入法在英文/中英混输时常经 `TextEditingDeltaInsertion` 前缀扩展退出可见组合态，`_processDelta` 在 `_hadVisiblePreeditText && !hasActiveComposition` 时须统一走 `_commitEndedCompositionFromValue()` 提交完整 `_value.terminalCommittedText`；并暴露 `takeComposition()` / `discardComposition()` 供终端快捷键栏（Tab/Enter/Ctrl+C/清空）按序收尾预编辑。
- **Kitty Unicode Placeholders（`U+10EEEE` + 虚拟放置）**：Claude Code / Antigravity CLI / Codex 通过 Kitty `U=1` 虚拟放置与 `U+10EEEE` 占位格排布内联图片，上游 `flterm` 仅采集 `viewportVisible` 普通放置。补齐 `kitty_placeholders.dart`、`KittyPlacementCache`（保留 `isVirtual` 并按占位运行段生成切片快照）、`TerminalFrameBuilder` 与 `CellContentResolver`（拦截 `0x10EEEE` 跳过字形与装饰绘制）。
- **光标行上报与点击网格坐标回调**：`TerminalRenderer` 新增 `onCursorRow(row, cursorVisible)`，与 `onContentRows` 统一受非 `held` 且实时贴底视口（`activeScreen == .alternate || scrollbackLen <= 0 || scrollbar.offset >= scrollbackLen`）门控，避免离底翻历史或同步更新等待期误报历史页末行/隐藏态；`TerminalGestureDetector` 与 `TerminalView` 新增 `onTapCell`（非链接点击上报已换算亚行滚动的网格坐标），用于移动端防误弹键盘热区与行尾微按钮定位。
