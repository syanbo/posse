# Posse 带的 mygo

github.com/egoist/mygo v0.11.1 的副本，go.mod 用 replace 指向这里。去掉了 website、examples、docs、docs-zh、benchmarks、native/internal/roundtrip、顶层及子目录隐藏配置（含 .gitignore）、上游测试文件（*_test.go、*.test.ts）和 testdata 目录，其余原样。

## 改动

改动处的注释都带 `Posse`。

`content.go`：`SurfaceEvent` 中 `DataDragOver`/`DataDrop`/`DataDragLeave` 被数据目标接管时补发 `FileDragLeave`，清除之前划过 `FileDragOver` 目标时残留的 `dropOver` 高亮与蒙层。

`webview.go`、`window.go`：`WebViewOptions.OnFirstPlacement` 在首次以非零尺寸完成原生布局后回调，供 Posse 在视图显示后发起导航。`WebView.NavigationState` 记录导航开始和提交，Posse 检查元素或文本时，允许匹配仍在加载子资源的新页面，并拒绝跳转期间旧页面上的匹配。macOS 的同页前进后退由 WebKit 的同页导航回调结束等待。

`page.go`、`bridge.go`、`window.go`、`webview.go`、`internal/platform/platform.go`、`internal/{darwin,linux,windows,web,fake}`：加 `PageOptions.NoBridge`（不注入 `bridge.js`/`preferencesScript`/`TitleBarScript`，不注册 `mygo` 消息处理器，`enqueue`/`sendPreferences`/`sendTitleBar`/`zoomChanged`/`pagesLocaleChanged` 短路以免积压事件或覆写预载脚本）、`Page.EstimatedProgress` / `Page.OnProgressChanged`（macOS KVO 监听 `estimatedProgress` 并在 `stopObserving` 注销）、`WebViewOptions.InitialSize`（供后台网页避免 0×0 排版塌缩）、`WebView.Blur`（macOS/Windows 嵌入式 WebView 失焦时把键盘焦点交回宿主 surface）与 `WindowOpenRequest.IsLink` / `HasFeatures`（区分超链接 `target=_blank` 与脚本 `window.open` 弹窗）。测试见 `posse_nobridge_test.go`（`!js`）。

`ui/editor/languages.go`：新增鸿蒙 ArkTS（`Name: "ArkTS"`，`.ets` 及 `.d.ets`，`ets`/`arkts` 围栏别名），复用 TypeScript 词法与 `@` 装饰器并补充 `struct` 关键字。测试见 `ui/editor/posse_languages_test.go`。

`ui/editor/posse_saved.go`：加 `Buffer.MarkSnapshotSaved(Snapshot)`，在 Buffer 的互斥锁内只把已保存文本与行尾设为提交快照的 `s.t` 与 `s.ends`，不改当前文本、版本、撤销/重做或行尾设置。异步保存期间的新编辑或行尾改动保持 Modified，撤回文本并还原已保存行尾时恢复干净；保存字节由 `Snapshot.WriteTo` 按快照的行尾输出。调用方负责拒绝过期保存请求及属于其他 Buffer 的快照。测试见 `posse_saved_test.go`，包括并发快照、编辑和标记的 race 检查。

`ui/editor` 的 diff 查看器：

- `diffview.go`：加 `DiffState.IgnoreWhitespace`。
- `diffmodel.go`：开着它时比较前去掉每行的空白（`cmpLines`），只差空白的行算没改；两边没改的段行数仍然相等，左右对照照常对齐。显示、行内高亮和回滚用的仍是原文。没有做"忽略空行"：把只增删空行的段去掉会让两边对不齐。

- `diffview.go`、`diffside.go`：加 `DiffState.RenderHunkMark`，左右对照时在旧版一侧的右边缘（挨着分隔线）给每处改动放一个按钮（`hunkTop` 找这处改动在旧版一侧的位置，没有行时是占位块），Posse 画成 WebStorm 的 `>>`；加 `DiffState.OldNumbersRight`，左右对照时旧版一侧的行号栏放到右边缘，两列行号挨着分隔线，`>>` 在行号左边（编辑器选项 `gutterRight`、`gutterExtra`，`editor.go` 的 `textLeft`、`rightGutter`、`inGutter`，`paint.go`、`input.go` 里原来按行号栏在左边算的地方改用它们）。
- `editor.go`、`input.go`、`paint.go`：左右对照的横向滚动加一个两边共用的位置（`sharedScroll.x`），上限取两边里最远的（`maxX`），每边按自己的上限截；唯一的横向滚动条（新版一侧，`bar` 按 `sideways` 给 `ui.Scrollbar` 的长度和位置；共用滚动时 `noScrollbar` 的旧版一侧不显示横向的，`FitContent` 不共用滚动时两边照上游各有横向的）、滚轮和光标跟随都改它（`sideways`、`setScrollX`）。旧版行号在右边时文字区更窄，原来新版滚到头时旧版行尾还压在行号栏下面；只有旧版超宽时新版也显示横向滚动条。
- `diffview.go`：加 `DiffState.Split`、`SplitDragging`，左右对照时旧版一侧占的宽度比例（0 是一半），分隔线上盖一条 5 DIP 宽的拖动条（`split-grip`，按上一帧的宽度摆），拖动改比例、限制在 0.15 到 0.85，拖动中 `SplitDragging` 为真，应用在松手后保存。
- `diffahead.go`、`diffmodel.go`：加 `CompareTexts`（任何协程都能调，按只读 `eol: true` 语义直接走 `compare`，不触发上游大文件后台任务）和 `DiffState.UseComparison`：下一次整体比较时两边文字、`IgnoreWhitespace` 与 `eol` 设置都和算过的一样，就直接用结果（`diffModel.takeAhead` 并清掉在途 `diffJob`），否则照常比较；同时 `diffModel` 的 `lines`/`sameLine`/`diffJob` 同步兼容 `IgnoreWhitespace`。Posse 在读文件的协程里先比好，几 MB 的文件不卡界面线程。
- `diffview.go`、`diffside.go`：加 `DiffState.Current`（改动的序号加一，0 表示没有），这一处的底色和行号栏比别的改动深、竖条总是显示，F7 上下切换时看得出走到了哪。

`ui/editor` 的编辑器（`gitdiff.go`、`input.go`、`paint.go`、`state.go`）：加 `State.OnChangeClick`，点行号栏里相对 DiffBase 的改动色条时回调（改动序号和这一行底边的位置），色条的位置抽成 `changeBarX` 和绘制共用；加 `State.Changes`（改动列表和改之前的内容）、`State.RevertChange`（回滚一处，可以撤销）、`State.LineBottom`（某一行底边相对编辑器顶的位置）。Posse 用它们做 WebStorm 那样的改动卡片。

`ui/editor` 的跳到定义（`state.go`、`input.go`）：加 `State.LinkAt`，按住 Command 时指针下要画下划线的范围（Posse 用它认引号里的路径和网址）；在上游 `editor.linkAt` 内优先调用 `ed.o.linkAt(off)`，没设或返回空范围时回退上游词匹配，并共用上游的链接下划线与手形指针绘制。

`ui/editor` 的粗体字重和字体平滑（`state.go`、`diffview.go`、`editor.go`、`paint.go`、`view.go`）：粗体和斜体的记号上游 0.6.4 起自己画（`faceStyle`）；加 `State.BoldWeight`、`DiffState.BoldWeight`，设了时代替上游 `boldWeight()` 的 700（`view.boldW`）；`Font.Antialiased` 开着时 `paintRow` 不用字体平滑画字（`setStyle` 记下它，它不进排版的 `text.Style`）。`ui/glyphs.go` 为此加 `Painter.TextLineWith`：可以不平滑，颜色透明的字不画。

`ui/window.go`：加 `ui.DrawWhenOccluded`，开着时窗口被完全挡住也照常画（`windowHost.occluded` 一直报没挡住，`holdFrame` 不再扣帧）。Posse 只在 PosseDev.app 里开，验收工具从别的窗口后面截图、操作它，不用把它叫到最前。

`ui/scroll.go`：`adoptScroll` 在鼠标滚轮的一格正在途中、应用把位置写成「到头」（跟随末尾的日志每帧写 `math.MaxFloat32`）而内容已经在头上时，不算应用接管、不清掉滚轮；内容这一帧变长时照常由布局放到新的末尾。上游这样会吞掉停在底部时往上滚的第一格：事件后的第一帧滚轮还没走（或不到容差），应用照常跟随写了一次。应用写别的位置仍然接管。测试见 `ui/posse_scroll_test.go`（`go test github.com/egoist/mygo/ui`）。

`ui/runtime.go`：`commit` 重置命中表 `rt.hits` 与 `rt.liftHits` 时先 `clear` 再截断。上游只截断，表里每项带元素的状态，长度之外的旧项会让较大一帧之后已剪掉的状态一直可达，直到又画出那么多元素：长讨论翻 12 页后关掉，约 2 万个状态、离屏约 38 MB 放不掉。测试见 `ui/posse_memory_test.go`。

`ui/headless.go`：加 `Tester.MoveWith`、`Tester.ScrollWith`，带修饰键移动指针、滚动（平台每个指针事件都带当前修饰键，`Move` 不带会把修饰键清掉）。

`ui/widgets.go`：对话框（`coreModal`）打开时遮罩淡入、对话框淡入并从 96% 放大，弹出面板（`stylePanel`：Popover、Select、ComboBox、日期、取色）淡入并下落 4 DIP，都用 `Keyframes` 播 160 ms，只在出现时播一次。

`ui/input.go`、`ui/context.go`、`ui/runtime.go`、`ui/api_gen.go`：加 `Element.MiddleClicked`（中键点击，Posse 用来关标签），`ui/headless.go` 加 `Tester.MiddleClickAt`。

`ui/base.go`、`ui/element.go`、`ui/input.go`、`ui/api_gen.go`：加 `Element.ClickedOutside`，对话框（`DialogBase`、`Modal`）是点遮罩关掉的（不是 Esc）时为真。Posse 的确认框据此把 `*open` 设回去，点遮罩不关，只有取消按钮和 Esc 关。

`ui/theme.go`、`ui/runtime.go`（`updateCursor`）：加 `Theme.PointerCursor`，开着时能点的元素（没有禁用）显示手形指针、窗口内拖动值时显示抓握的手，照网页的习惯；mygo 默认照原生控件用箭头。只为挡住点击才标成可点的对话框遮罩和面板、弹出面板（`base.go`、`combobox.go`）明确设成箭头。

`ui/theme.go`、`ui/paint.go`（`textForeground`）：加 `Theme.FlatText`，开着时元素的文字不用字体平滑画（和 `Font.Antialiased` 一样）。

`ui/theme.go`、`ui/context.go`（`weightFrom`）：加 `Theme.FontWeight`，大于 0 时设在窗口的根节点上，没设字重的文字都继承它；mygo 默认不设，字体自己的常规字重。

`internal/darwin/access.go`、`internal/platform/surface.go`、`ui/input.go`：辅助功能停用。上游在辅助功能客户端第一次问窗口后，每帧都生成整棵无障碍树，从此不停；Raycast、窗口管理器、自动化工具问过一次，窗口就一直付这笔开销。现在 30 秒没人问窗口或它的元素（`accessRequested`，元素的方法都经 `accessElementOf` 记下；更新元素期间 AppKit 的回调不算），并且旁白、切换控制和缩放（`UAZoomEnabled`，跟随焦点要靠通知）都没开时，发 `AccessibilityOff`，ui 停止生成；下次再问窗口时照常同步打开、马上给出当前的树。问的是元素（`elementAsked`）时等当前事件处理完再打开：同步更新会释放已经不在树里的元素，正在执行方法的那个也在其中。

`ui/menu.go`、`ui/runtime.go`：加 `Context.PresentMenus`，设了就不弹系统菜单，把菜单项（`MenuEntry`）、位置和选中回调交给应用自己画；右键菜单、菜单按钮、文字输入框和编辑器的编辑菜单都走它。

`ui/menu.go`、`ui/api_gen.go`：加 `Element.ContextMenuAsked`，元素照 `ContextMenu` 接右键、菜单键和 Shift+F10（文字选区也一样），但不弹系统菜单，下一帧报告位置（窗口坐标），Posse 自己画菜单。

`ui/text_layout.go`：加 `TextGeneration`，导出文本系统的代数：字体超过 512 个时整批释放、代数加一，之前 `ShapeText` 排好的 `TextLayout` 不能再画（Core Text 的字体已释放，画了会崩）。Posse 的 Mermaid 图按缩放缓存标签的排版，用它判断要不要重排。

`internal/text/layout.go`、`internal/text/paragraph.go`、`internal/text/coretext_darwin.go`、`internal/text/clusters.go`、`ui/textinput.go`、`ui/editor.go`、`ui/editor_layout.go`、`ui/editor_navigation.go`、`ui/textarea.go`、`ui/textbuffer.go`、`ui/editor_input.go`、`ui/textlines.go`、`ui/text_layout.go`、`ui/api_gen.go`：为 Markdown 实时预览编辑扩展 `TextArea` 排版原语——`text.Span.Hidden`（编解码位标志 `32`）把语法标记折叠为零宽不绘制对象且保留字符索引；`text.Params.Indent` 支持负值首行悬挂缩进；`TextRange` 补齐 `Background`、`Radius`、`Font`、`Size`、`Italic`、`Underline`、`Strikethrough`、`Hidden` 及内联对象占位；新增 `TextGap`/`Element.TextGaps`（段前段后间距、左右缩进、悬挂偏移 `Hang`、仅首行悬挂 `FirstLineHang`、行高覆盖）、`TextBlock`/`Element.TextBlocks`（将多行折叠为定高或零高块，`paragraph.measured` 区分零高与未测，编辑时按行号增量平移 `appliedGaps`/`appliedBlocks` 保留缓存并准确清理失效折叠块）；`Element.ReplaceText` 已改用上游原生实现；`area.moveVertical` 逐视觉行跨 `TextGap` 与折叠/零高块上下导航；`editor.dragMoved` 避免静止点击在每帧重建清空 `ranges` 时误触发 `drag` 造成偏移选区；`TextKey` 新增 `Selection`/`Replace`/`SetSelection` 支持可撤销按键辅助；`area.layout` 仅在首次重建恢复外部保存的 `ScrollState.Y` 时量上方段落并取消初始光标自动 reveal；`TextLines` 新增 `Ready`、`Visible`、`Scroll`、`ContentOrigin`、`LineHeight`、`ParaRect`、`LineObjects`、`IndexAt`。测试见 `ui/posse_textarea_live_test.go`。

`ui/modtap.go`：加 `Context.DoubleTap`，认出单独连按两下同一个修饰键（每下按住不超过 350ms、两下间隔不超过 450ms，中间没按别的键、没按鼠标），返回那个修饰键和累计次数。`input.go` 的 `modsChanged` 喂给它，`keyDownPhysical` 和按下鼠标时清掉进行中的；`api_gen.go` 的包装是手加的（`go generate ./ui` 会冲掉其他手改的包装）。Posse 的双击 ⇧ 打开随处搜索用它：界面只能逐帧读 `Modifiers`，两下按松可能落在同一帧之间，也看不到交给焦点元素的按键。

`ui/frame.go`：加 `Context.ModalOpen`，报告上一帧有没有对话框在最上层；Posse 的菜单项（⌘W 关闭标签）在帧外触发，用它和快捷键一样在对话框打开时不动作。

`internal/gpu/metal/metal.go`：窗口的 drawable 最多 2 个（上游是 3 个）。上游在窗口 2 秒没画东西后才还掉多的那个，Posse 的窗口一直在画（终端光标闪烁、状态栏每秒刷新），第三个一直占着，约 30 MB。另按 `holeKey` 比较相邻两帧的 `OpHole` 几何：仅层属性变化或 WebView 洞位置/尺寸/显隐变化时才走 `presentsWithTransaction` + `waitUntilScheduled` 同步提交，静态 WebView 滚动时零脏区直接跳过绘制、局部重绘走异步提交，避免每帧同步事务阻塞滚动；从 `presentsWithTransaction` 同步帧切回异步帧时在显式 `CATransaction` 中关闭 `presentsWithTransaction` 并由后台 `presenter` 线程获取下一张 drawable（`r.stash`），避免 2-drawable 池下主线程同步调 `nextDrawable` 触发 1 秒超时卡顿；`internal/darwin/surface.go` 在 `frameNow` 结束刷新 `lastFrame` 并阻止同一 `caPass` 轮次（尤其是刚以 `presentsWithTransaction` 提交后）经 `drawSoon`/`mygoTick`/`mygoTimer` 重入绘制，避免在事务提交前死锁 `nextDrawable`；`internal/darwin/webview.go` 的 `PlaceWebViews` 缓存上次 `clip`/`pane`/`pageSize`/`Radii`/`Opacity` 与宿主高度且隐藏时不清空 `placedValid`，仅几何或视觉属性确实变化时才调 `setFrame:`/`setBoundsSize:`/`roundPane`/`setAlphaValue:`；`internal/darwin/surface.go` 指针停留在无遮盖 WebView 上时跳过重复 `NSEventTypeMouseMoved` 转发。

终端插件 `plugins/terminal`（新加的方法放在 `posse.go`，升级时少冲突）：

- `links.go`：网址和路径遇到全角标点就结束（`fullWidthPunct`），`~/a.md)，然后` 这样紧跟着中文的也认得出；`trimURL` 也去掉结尾的中文标点（"。，）"等）；`pathPattern` 额外支持 `:行-行`、`:行:列-行:列` 与 `#L行`/`#L行-L行` 行号后缀（`pathLineSuffix`）。
- 跨行的链接（`view.go` 的 `linkAt`、`linkSpan`；`vt.Terminal.RowWrapped` 经 `ghostty_grid_ref_row` 读行的软换行标记）：终端软换行的行连起来认网址、路径和 OSC 8 链接；程序自己在路径的 `/` 后硬换行（Codex 这样断长路径）的，路径也接上下一行、去掉断开处两边的空格，接出来的路径 `LinkUsable` 说打不开时退回只认本行。下划线逐行画（每行记自己的起止，断开处的空白不算链接），悬停哪一行都打开整条；超过 16 行（`linkRows`）的链接后面的行不画下划线，照样能点。一次 `linkAt` 里每行的文字和软换行标记只读一次（`rows`）。测试见 `links_wrap_test.go`。
- `terminal.go`：加 `Options.LinkUsable`，链接打不开（文件已不存在）时不显示下划线、点击无效；加 `Options.OnHoverLink`，悬停的链接变化时通知（Posse 用来预览图片）；加 `Options.LinkClick`，设了就代替 `OpenLink`，多告诉点击时按着的修饰键（Posse 单击网址弹卡片、Command+点击在 Posse 里打开、Shift+Command+点击交给浏览器）；加 `Options.ContextMenu`，设了就不弹菜单，把右键的位置交给 Posse 自己画菜单；加 `Options.OnText`（`view.go` 的 `typed`），打进来的文字先给它看，它拿走的不发给程序，那个键的松开也一起吞掉（Posse 用来把 ⌘F 之后、查找框还没拿到焦点时打的字接进搜索词）。
- `view.go`：
  - 上游只在按住 Command 时给链接画下划线、换手形指针（`hover`、`linkUnder`）；Posse 改成不按 Command 也这样（`hoverUnder`、`setHover`），下划线沿用上游的画法；`linkUnder` 去掉了，Command+点击用的是同一次 `hoverUnder` 找到的链接，每次指针事件只认一遍。
  - 在链接上按下、没有拖动就松开，打开链接（`linkDown`）；拖动超过 4 DIP 照常选文字。Command+点击照旧。程序接管鼠标（鼠标跟踪）时，链接上的这次按下不交给程序，而是开始选区，之后的移动和松开跟着选区走，拖动照样能选中文字。
- `font.go`：加 `Font.BoldWeight`，粗体的字重可以单独设；为 0 时照上游比正文重 300、至少 700。加 `Font.Antialiased`，照 `ui.Font.Antialiased` 不用字体平滑画字：Core Text 的平滑让深色底上的浅色字看上去重一档。
- `terminal.go`、`view.go`：加 `Options.NoWheelZoom`，开着时按住 Command 滚动滚轮或在触控板上滑动照常滚动，不缩放字号；调字号的快捷键（⌘=、⌘-、⌘0）不受影响。
- `paint.go`、`view.go`：重建一行时拼行用的缓冲（`rowBuild`）挂在视图上，跨行、跨帧复用；字形切片沿用这一行上次的容量（`shapeRun`）。上游每行每次重建都新分配，程序持续输出时每帧都要重建所有变了的行：整屏 20 帧/秒重画时窗口 30 秒 GC 25 次，改后 5 次。
- `posse.go`、`view.go` 的 `linkAt`：agent 输入框里粘贴的图片占位 `[Image #N]`（Claude 发送前只是文字，没有 OSC 8）也认成链接（`imageTagPattern`，排在网址后、路径前，只在设了 `OpenLink` 或 `LinkClick` 时），原文交给 `LinkUsable`、`OnHoverLink`、`LinkClick`，由 Posse 换成图片文件；测试在 `links_wrap_test.go`。
- `posse.go`：`Terminal.Selection`、`SelectAll`、`PasteClipboard`（照常经过 `OnPaste`）给 Posse 自己的右键菜单用；`ScrollToEdge`、`AltScreen` 给 Posse 的 ⌘↑/⌘↓ 和编辑键用（视图把带 Command 的键都交给 app）；`BracketedPaste` 报告 DECSET 2004 括号粘贴模式，供网页开发者抽屉发送多行上下文前安全判断。
- `terminal.go`、`posse.go`、`view.go`、`paint.go`、`paste.go`：`Options.ReadOnly` 和连接可选的 `TerminalState() (cols, rows int, readOnly bool, err error)` 支持查看终端。首份输出前按握手实际网格初始化；连接的可选 `TerminalSnapshot` 让首份快照在同一把锁内整帧回放；到齐前不接受输入，回放期间不能按窗口改网格。查看端保持连接给出的网格，较小窗口按比例缩小字号以容纳完整屏幕，链接与选区始终使用远端行列坐标，不重排快照、不改远端尺寸；鼠标跟踪不阻止本地选择、复制与滚动。输入队列同时挡住键鼠、焦点报告和自动应答；粘贴、拖放、清屏和程序剪贴板请求在调用应用回调或读取内容前拒绝。`Terminal.ReadOnly` 供窗口自绘菜单查询。连接可选的 `SizePinned()` 为真时（握手时手机或另一台电脑占着尺寸），控制端停在握手网格上按本机字号 1:1 渲染，只把窗口想要的格子数告诉连接；`Terminal.SetResizeDeferred(bool)` 在外部布局滑移动画期间暂停按视口改网格与发 PTY `Resize`，解除时重绘一次性提交最终尺寸；连接可选的 `AnswerQueries() bool` 为假时（`passiveQueries`），保留正常用户输入，仅阻止自动 VT 查询回复、焦点与配色上报，避免多桌面同看一终端产生双份应答。测试见 `posse_readonly_test.go`。

`updater.go`、`updater_stage.go`：`Update.Install` 把下载和换包放在一步（0.7 起 macOS 上留一个 shell 进程等 app 退出再换，`stageBundle`）。拆出 `stageUpdate`（`Install` 照旧用它，下载经上游的 `get`，走系统代理和 `SetSource`）和 `swapUpdate`（macOS 上用保留下来的 `swapBundle` 当场换：Posse 换包后马上把常驻进程交接到新包，不能等 app 退出），加 `Update.Stage`（下载、校验、解压到 app 旁边的 `.<名字>.app.update-*`，app 不动）、`Staged.Apply`（换包）、`Staged.Discard`、`Updater.CleanStaged`（清掉上次留下的暂存和换包残留）和 `Updater.Configured`（这个包带不带更新地址）。macOS 上包被换掉后，进程还没用过的隐私授权（文稿、桌面等）会失效，常驻进程也从同一个包运行，所以 Posse 后台只暂存，用户重启时才换包。

`cmd/mygo/build.go`：`productionTags` 改按 Go `cmd/internal/quoted.Split` 与 `tagsFlag.Set` 边界解析 `GOFLAGS`，不再用 `strings.Fields` 拆词，避免把引号包裹的 `-ldflags` 等参数值内部出现的 `-tags=...` 误读为构建标签。测试见 `cmd/mygo/build_tags_test.go`。

`internal/darwin/objc.go`、`internal/darwin/surface_input.go`、`internal/darwin/access.go`、`internal/darwin/access_text.go`、`internal/text/coretext_darwin.go`：`nsString`（经 `sanitizeUTF8`）和 `cfString` 在遇到非法 UTF-8（如 GBK/GB18030 编码的 CSV 或文本文件）时先将非法字节逐字节替换为 `U+FFFD`（保持与 `rope`/`[]rune` 一致的 UTF-16 长度），`nsString` 兜底不返回 `nil`，避免 macOS 输入法回调 `attributedSubstringForProposedRange:actualRange:` 或辅助功能将 `nil` 传给 `[[NSAttributedString alloc] initWithString:]` / `NSMutableDictionary` 触发 `NSInvalidArgumentException` 崩溃；新增 `clampNSRange` 统一保护 `surface_input.go`、`access.go` 与 `access_text.go` 的 `nsRange` 夹紧，避免无符号加法溢出或切片越界。测试见 `internal/darwin/posse_nsstring_test.go`、`internal/text/posse_cfstring_test.go`。

`window.go`、`page.go`、`screenshield_darwin.go`、`screenshield_other.go`、`internal/platform/platform.go`、`internal/darwin/{screenshield.go,window.go,child_window.go,app.go,notify.go}`：加 `WindowOptions.ScreenShield` / `ScreenShieldLevel` / `Blank` / `OnActivity`、`Window.NativeWindowID` 及 `SetScreenShieldPresentation`、`SetScreenShieldNotifySuppressed`、`HideCursorUntilMouseMoves`、`HasModalWindow`、`PostMain`，供 Posse 在 macOS 上创建无边框非激活 `NSPanel`（`styleNonactivatingPanel`、`canHide = false`、吞掉 `cancelOperation:`）、`NSScreenSaverWindowLevel + ScreenShieldLevel`、跨全屏 Space、不裁剪 frame 的 0 MB 纯黑原生底窗（`Page()` 返回 `nil`，`CapturePage` 同步报无网页错）与交互浮窗，独立抑制前台通知横幅/排队通知，并在退出时按合法位集（同时剥离 `FullScreen | AutoHideToolbar`）恢复 `NSApp.presentationOptions` 与鼠标指针显示。

## 升级 mygo

用三方合并，不手工对着改：

1. `go mod download -json github.com/egoist/mygo@<旧版本>` 和 `@<新版本>`，拿到模块缓存里的两份源码。
2. 在临时目录建一个 git 仓库：旧版本按上面的规则去掉目录后提交成 `base`；从它分出 `posse` 分支，换成这里的内容；再从 `base` 分出 `up` 分支，换成新版本（同样去掉目录）。
3. 在 `posse` 分支上 `git merge up`（`merge.conflictstyle diff3` 看得到 base），解决冲突。上游自己做了同样的事时，用上游的、删掉这里的改动。
4. 合并结果拷回这里，改 go.mod 的版本，`go mod tidy`。逐个文件确认 `git diff base posse` 里加的行都还在（除了有意去掉的）。

然后跑 `go vet ./... && go test ./... && go tool mygo vet`，生成离屏预览和升级前的逐张比对（`POSSE_PREVIEW_DIR`），打包后用 `footprint` 比较窗口的内存。

v0.5.5 起 `ui.Tester` 有自己的时钟，只有 `Advance` 才走：动画、`c.After` 不再随真实时间推进。界面测试里等待用 `until`、`settle`、`pass`，它们让真实时间和 Tester 的时钟一起走。
