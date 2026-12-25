# third_party/mygo 维护与升级说明

仓内 vendored `mygo`（当前基线 `v1.0.0-beta.14`，仅保留桌面端 `darwin/linux/windows` 构建，不保留 `ios`/`android`/`unsupported` 后端），具体改动散见各文件 `Posse` 注释及 `posse_*_test.go`。

## 升级步骤（三方合并）

1. 拉取上游新 tag 到临时目录，删去裁剪项：`website/`、`examples/`、`docs/`、`docs-zh/`、`benchmarks/`、`packages/`、`scripts/`、`.github/`、`native/`、`apptest/`、`ffi/`、除 `plugins/terminal` 外的 `plugins/*`、未引用的 `audio/*`/`ui/{chart,command,golden,markdown,mobile,netimage,richtext,shader,video}`/`internal/{shader*,mobile,mobile/wire*,unsupported,automationcli,gpu/gputest}`、悬空的非桌面端文件（`backend_mobile.go`、`backend_other.go`、`jvm_android.go`、`audio/output_mobile.go`、`internal/text/paint_android.go`）、隐藏配置、上游 `*_test.go` / `*.test.ts` 与 `testdata/`。
2. 以旧基线、新上游、当前 `third_party/mygo` 做三方合并；保留所有 `Posse` 注释改动与 `posse_*_test.go`。
3. 跑全量 `go test ./...`、`go tool mygo vet && go tool mygo i18n check`、离屏预览 `POSSE_PREVIEW_DIR=/tmp/posse-preview go test ./internal/app -run TestPreview` 及 `footprint` 内存核对。

## 关键升级陷阱与不可丢弃补丁原因

- **`internal/text/layout.go` `Span.Hidden` 标志位**：上游 1.0 占用了 `32..512`，Posse 须保留 `Span.Hidden = 1024` 及对应的 `DecodeSpans` 解码，避免与上游位标志冲突。
- **`ui` 保留式引擎补丁**：
  - `NoContextMenu()`（`node.go`、`menu.go`、`textselect.go`）：禁用 `Selectable` 默认系统右键菜单，同时不吞掉元素自身 `OnPointer` 右键事件（Posse 全部菜单为自绘）。
  - `InWindow()`、`Tracking()` 与跨窗口/外部信号刷新上下文恢复（`engine.go`、`tracked.go`、`reactive.go`、`flow.go`、`styleattrs.go`）：允许无窗口单测安全判断上下文、`reactiveOn` 嵌套去重时识别是否跨越 `Owner.Run` 非跟踪边界，并让窗口外或另一窗口激活上下文中触发的 `Signal.Set` 在执行目标窗口的 `watchWhile`/`DynamicOn`/`NewMemo`/`bindValue`/`follow`/样式绑定时，按 `top != c` 切换并恢复归属窗口上下文（避免跨窗口错读主题与尺寸）。
  - `ScrollState` 零值懒初始化、`PeekY()` 非订阅读、`TrackScroll` 跨重建静默恢复滚动位置不闪现覆盖式滚动条且不覆盖新建虚拟列表的显式 `ScrollTo`/`ScrollToEnd`/`Reveal`，以及同帧重建前 `List.ScrollTo` 经 `ScrollState` 接力与 `seedRowPlace` 锚点预填（`scrollstate.go`、`virtual.go`、`scrollbar_flash.go`、`engine.go`、`posse_scrollrestore_test.go`）、`Element.OnScroll` 链式回落（`hooks.go`，不覆盖 `TextArea.scrollBy`）、`Dynamic` 重建先 `carry` 光标选区再 `setFocus`（`flow.go`）、`TextLines.Live()` 同帧实时绘制快照（`textlines.go`）、`TextAreaElement.DrawUnder` 排版后同帧文字底层绘制（`textarea.go`、`textedit.go`、`textedit_paint.go`）、`Element.Size` 绘制前收敛重排 `settleSizes`（`elsize.go`、`engine.go`、`layout.go`，消除首次挂载与缩放首帧 `0×0`/旧宽闪跳且抑制误起播过渡）、`Element.Pointer()` 局部指针查询与 `pointerDown`/`pointerUp` `pointerIn` 补齐（`engine.go`、`input.go`，不被内层子控件 `OnPointerMove` 截断，且非激活窗口首点无前置 Move 时也可读到点击坐标）、`KeepFocus` 命中容器保护（`input.go`）、`DoubleTap`（`modtap.go`）、`PresentMenus`、Live Markdown `TextArea` 扩展（`TextGaps`/`TextBlocks`/`TextKey` 选区与替换）。
  - 动态重建悬停与未布局浮层保护（`transition.go`、`engine.go`、`input.go`、`inputmore.go`、`accessprops.go`、`layer.go`）：`gone()` 将悬停清理延后到下一帧绘制前的即时 `rehover()`，`updateCursor()` 在 `e.hoverLost` 期间保持现有光标，`PassThrough`/`IgnoreInput` 构建期未布局时不提前 `rehover()`，避免 `Dynamic` 重建时闪烁默认箭头与未悬停底色；`PointerDown` 在 `OnPressOutside` watcher 与 `pressOutside()` 命中前先经 `layoutPendingLayers()` 完成新挂浮层布局并跳过 `l.waits` 浮层，防止 `0×0` 空框误关下层菜单。
- **`ui.Tester` 虚拟时钟**：自 v0.5.5 起须用 `Advance` 推进时间，界面测试用 `until`/`settle`/`pass`。
- **Metal 2-drawable 上限**：Posse 的闪烁光标 + 1s 轮询让上游 2s 空闲回收永不触发，2-drawable 上限省 ~30 MB；退出 `presentsWithTransaction` 须保留后台 `presenter` 暂存与 `caPass` 重入保护防 `nextDrawable` 1s 死锁。
- **无障碍 30s 自动关闭与 macOS 多窗口/离屏修正**（`internal/darwin/access.go`）：仅在 VoiceOver/SwitchControl/Zoom 关闭时触发，且 `elementAsked` 须延迟重开（避免在 ObjC 方法执行中途释放当前元素）；`accessibilityAttributeValue:` 显式处理 `AXParent` / `AXWindow` / `AXTopLevelUIElement` 以返回所属次级 `NSWindow` 与正确父节点；`accessAt` 跳过 `AccessOffscreen` 节点避免命中屏幕外元素。
- **`TextGeneration` 保护**：CoreText 超 512 字体会刷新缓存，直接绘制旧 `TextLayout` 会崩溃。
- **`updater_stage.go` 拆分为 `Stage` + 立即交接**：覆盖 `.app` 会失效未用 TCC，Posse 换包后立即 `daemon handoff` 而非等退出。
- **`nsString`/`cfString` 逐字节替换 `U+FFFD`**：防 GBK 文件触发 `NSInvalidArgumentException`，同时保持 UTF-16 长度与 `rope` 一致。
- **`DiffState` 扩展**（`ui/editor/diffmount.go`、`diffview.go`）：`IgnoreWhitespace` 故意不忽略空行（忽略会破坏并排 diff 对齐）；`Split`（0..1）同步到 `SplitPercent` 并在清零为 `0` 时重置 `SplitPercent`；新增 `OnSplitChange` 在拖拽松手与方向键调整后立即回调持久化比例；分隔条 `mountGrip` 注册 `ui.OnCleanup`（拖拽中途卸载清理 `SplitDragging` 与按压态），并复刻 Posse 统一的分隔线中点双向展开悬停/拖拽高亮动画。
- **`ui.NativeView` 宿主接线与布局/关闭补丁**（`native_view.go`、`internal/darwin/webview.go`、`ui/webview.go`、`ui/window.go`、`ui/node.go`、`posse_nativeview_test.go`、`ui/posse_nativeview_close_test.go`）：vendoring 裁剪了上游 `native/` 后在 `native_view.go` 初始化 `viewhost.Embed` 并暴露 `ReleaseNativeView`，使原生 `NSView` 可通过 `ui.NativeView` 零拷贝嵌入窗口并按序摘除释放；将 `darwin` `EmbedView` 中 `v.clip` 的 `setAutoresizingMask:` 改为 `0`（对齐 `NewWebView` 补丁），防窗口缩放时 `placedClip` 缓存失配引起跳动；同时修复次级窗口关闭顺序（`detachContent` -> `engine.close()` 清空 `e.nodes` 后 `OnClosed` 调 `ReleaseNativeView` -> `platformView.leave()`）触发 `e.mark(e.root)` 越界 panic 导致整个应用退出的问题。
- **桌面端裁剪 `internal/mobile/share`**（`device.go`）：桌面构建不保留 `internal/mobile/wire`，`OnOpenShare` 不注册 Android share 解码器。
- **文本输入与代码编辑器内核补丁**（`ui/textedit*.go`、`ui/scrollstate.go`、`ui/scrollto.go`、`ui/flow.go`、`ui/engine.go`、`ui/textinput.go`、`ui/editor/{input,mount,parts,edit,editor}.go`、`internal/{darwin,windows,linux}/surface*.go`、`ui/posse_textedit_fix_test.go`、`ui/editor/posse_editor_fix_test.go`）：
  - `textEdit.restore()` 在 `setText()` 前记录旧值并先恢复 `caret/anchor` 再 `commit()`，修复信号型输入框 Undo/Redo 跳过 `OnChange`；
  - 单行 `TextInput` 仅在无修饰键时触发 `OnSubmit`，放行 `Shift+Enter` 至 `OnShortcut`（编辑器内置 `FindBar` 改经 `barKey` 接管冒泡的 `Shift+Enter`/`Alt+Enter`/`Cmd+Enter`，不覆盖自定义 `RenderFindBar` 的 `OnTextKey`）；
  - `textEdit.splice()` 拆分折叠 `TextBlock` 改写新切片防越界 panic；`vertical()` 保留 `text.Upstream` 亲和性防折行按 `↑` 卡死；`load()` 保留多行滚动锚点；`ensureBoxMetrics`/`premeasureTo`/`scrollStateLimits`/`place` 统一经 `ownScroller` 首帧预测量折行段落并对齐 `NoWrap` 横向基准；`IndexForPoint` 多行复用 `indexAtPos(virtual=true)` 正确计入组合态偏移；`Dynamic.run` 在子输入框调 `Focus()`/`AutoFocus()` 时仍执行 `carry(from)`；
  - `editor.onKey` 校验 `ed.focused` 防止查找/替换/跳转行栏按键穿透误改代码；`detach()` 清理 `focused`/拖拽态防切标签与缩放后光标隐身；`Command` 补调 `followOptions()` 与 `ed.now()`；`UnmarkText()`/`SetTextSelection()` 补刷新、`pointerDown`/`undo`/`resetForBuffer` 清理 IME 组合态；`tellTextInput` 与 `darwin`/`windows`/`linux` surface 跟踪 `clientMarked`，内部取消组合时同步通知平台丢弃预编辑。
- **`cmd/mygo` 发布构建提速与中文 `hdiutil` 修正**（`cmd/mygo/{build.go,dmg.go,updates.go,posse_release_opt_test.go}`）：多架构非 Windows 桌面目标（`darwin/arm64` + `darwin/amd64`）并发编译、公证与打包（`dmgMu` 仅串行 `hdiutil` 挂载转换段）；合并为单次 `.dmg` 公证并同时为 `.dmg` 与外侧 `Posse.app` 装订离线票据（装订异常自动回退单独公证 `.app`）；`hdiutil` 固定 `LC_ALL=C`/`LANG=C` 且 `hdiutilBusy` 兼容中文 `"资源忙"` 以恢复自动重试；`writeDeltas` 并发生成增量包并优先复用经大小与 Ed25519 验签的本地同级发布目录归档（支持 `MYGO_DELTA_CACHE_DIR`）。
- **`plugins/terminal/posse.go` `SetImageLimit`**：暴露运行时动态切换 Kitty 图形存储上限的方法，供 Posse「终端内联图片」设置开关在桌面主权端实时禁用/恢复 `a=q` 应答与图片缓存。
- **覆盖式滚动条悬停显示与离区滚动闪现**（`internal/darwin/{system,app}.go`、`ui/input.go`、`plugins/terminal/{view,paint}.go`、`ui/posse_scrollrestore_test.go`、`plugins/terminal/posse_scrollbar_test.go`）：macOS 仅在用户显式将 `AppleShowScrollBars` 设为 `"Always"` 时启用 `AlwaysShowScrollbars`（避免默认“自动”模式连接外接鼠标时全局常驻），并监听 `AppleShowScrollBarsChangedNotification` 实时生效；普通滚动容器、编辑器与终端统一为默认隐藏、鼠标移入可滚动区域显示、移出隐藏，且拖出松手或区域外滚动时短暂停留（700ms）后平滑淡出（250ms）。
