# Posse 手机端设计规范

写 `mobile/lib` 界面时遵守的规则。取向、颜色语义、层级和桌面端一致（见 `docs/design.md` 的「取向」「颜色」「层级和分隔线」），这里只写手机端的取值。取值都在 `mobile/lib/ui/theme.dart`，调用处只用名字；`mobile/test/design_rules_test.dart` 拦下写死的字号、字重、行高、圆角、图标尺寸、颜色，以及不在阶梯上的间距和混用的 Material 图标。

## 字号与字体

全局正文统一使用内置 `Geist`（`uiFontFamily`，400/500/600/700，中文回退 `PingFang SC`），等宽代码、路径、终端统一使用内置 `GeistMono`（`monoFamily`，私有区图标回退 `Symbols Nerd Font Mono`，中文回退 `PingFang SC`）。界面文字只有四档（tiny、small、body、title），相邻差 2；等宽字和正文用同一套。

| 名字 | 值 | 用途 |
|---|---|---|
| `Fs.tiny` | 10 | 角标、徽标里的字（"正在输出"、计数气泡） |
| `Fs.small` | 12 | 说明、计数、路径、分支、时间、状态行、代码块和行内代码 |
| `Fs.body` | 14 | 正文、列表、按钮、输入框、会话正文、Markdown 正文 |
| `Fs.title` | 16 | 顶栏、卡片、弹窗、底部面板和页面标题，Markdown h2 |
| `Fs.heading` | 18 | 只给 Markdown h1 |

- 四档之外只有 `Fs.heading`（Markdown h1）和 `Fs.hero`（28，配对页的大标题）。文字画成图标时（项目的文字图标）按 `Ic` 定字号。
- 要让信息次要，先换次要色（`muted`、`faint`），不再缩小字号。Markdown h3 及以下用 `Fs.body` 加粗。
- 等宽字放在正文、元信息里用 `Fs.small`；只有输入框里等宽字是主要内容时用 `Fs.body`。终端字号在设置里，不在这套阶梯里。

## 字重和行高

- 字重 `Fw.body`（400）、`Fw.medium`（500，列表主标题、按钮、强调的数字）、`Fw.bold`（600，标题、待处理）。已经比旁边大一档的不再加粗。
- 行高 `Lh.title`（1.3，多行标题）、`Lh.code`（1.45，工具输出这类紧凑多行）、`Lh.body`（1.5，说明段落）、`Lh.read`（1.6，会话正文、Markdown 长文，以及源码、diff 和会话里的代码块：两页的行号要对得上）。单行文字不设行高。

## 间距

只用 **2 · 4 · 6 · 8 · 10 · 12 · 14 · 16 · 20 · 24 · 32**，直接写数字。

| 场景 | 取值 |
|---|---|
| 上下叠放的两行字 | 2 |
| 图标和紧挨的文字 | 4 到 6 |
| 一行里的几项 | 8 |
| 页面左右留白、卡片内边距 | 16 |
| 卡片之间、分组之间 | 12 到 16 |

- 对齐算出来的值（行首图标加间距后文字的缩进等）写成命名常量或 token 表达式，改了一边另一边跟着变。

## 图标

界面通用 UI 图标一律使用 Reicon 描边图标库（`lib/ui/reicon.dart`、`ReiconView` / `Reicons`，来源 https://reicon.dev/docs），业务代码禁止直接混用 Material `Icons.*`（`mobile/test/design_rules_test.dart` 检查）。图标统一归一化为 **24×24 透明外框、18px 光学基准网格、1.5px 线条粗细**，优先选用 Reicon 24×24 圆润主族；`theme.dart` 通过 `ActionIconThemeData` 全局将 `AppBar` 自动返回键（按文本方向自动取 `Reicons.chevronLeft` / `Reicons.chevronRight`）与关闭键统一到 `Reicons`，按下列档位容器尺寸等比缩放。三格 Wi-Fi 信号状态图形（`Reicons.signal*`）按状态行小字号场景采用 **2px SVG 线宽**（在 `Ic.small` 下实绘 `1.33pt`，与同行 `ContextMeter` 进度环 `1.35pt` 保持一致）。Agent 品牌色块、状态图形、按扩展名区分的彩色文件类型图标（`file_icons_data.dart`），以及其余平台下拉箭头（如 `DropdownButtonFormField`）保持独立。

| 名字 | 值 | 用途 |
|---|---|---|
| `Ic.glyph` | 12 | 行尾、状态行里的状态图形（蜂巢格、转圈） |
| `Ic.inline` | 14 | 跟在小字旁 |
| `Ic.small` | 16 | 跟在正文旁、行尾小按钮、卡片里的紧凑按钮 |
| `Ic.medium` | 20 | 列表行首、菜单项、输入区里的按钮 |
| `Ic.button` | 24 | 顶栏和工具栏的图标按钮、两行列表行首的图标（1:1 对应 24×24 外框 / 18px 本体 / 1.5px 线宽） |
| `Ic.large` | 28 | 单独的大图标、列表行首的 agent 色块 |
| `Ic.hero` | 36 | 整页加载动画、空状态的图标、视频的播放键 |

同一排按钮用同一档。顶栏的 `IconButton` 由主题统一成 `Ic.button`，不用再写尺寸。

## 圆角

| 名字 | 值 | 用途 |
|---|---|---|
| `Rd.small` | 4 | 小标签、行内代码、勾选框 |
| `Rd.button` | 8 | 列表行、菜单行、小按钮、芯片 |
| `Rd.input` | 10 | 按钮、输入框、分段控件、提示条 |
| `Rd.code` | 10 | 代码块、图片 |
| `Rd.card` | 14 | 卡片、浮层、弹出菜单 |
| `Rd.sheet` | 18 | 底部面板、对话框 |
| `Rd.composer` | 20 | 发送输入区 |
| `Rd.pill` | 999 | 胶囊、圆点、圆形按钮 |

嵌套时外圆角 = 内圆角 + 内边距；agent 色块按尺寸比例算。

## 颜色

颜色只在 `theme.dart` 定义（`PosseColors` 深浅两套、`Brand`、`DeskColors`），语法高亮配色在 `highlight.dart`、闪屏的底色在 `splash.dart`。调用处只用名字，`Colors` 只用 `white`、`black`、`transparent`（品牌色块、相机和图片上的字）。

| 类别 | 名字 |
|---|---|
| 文字 | `text`、`muted`、`faint` |
| 强调和语义 | `accent`；`honey`（待处理）、`sage`（完成、新增）、`danger`；数据色 `sky`（MCP）、`teal`（命令行程序）、`plum`（网址）、`gold`、`cyan`（后两个只给文件类型图标，和桌面 `palette.data` 同序） |
| 底色 | `band`、`canvas`、`card`、`raised`、`code` |
| 叠加 | `line`、`wash`、`fill`、`tint`（选中项的淡底） |
| 淡底 | `soft(色)`：语义色的提示条、提醒块 |
| 投影和遮罩 | `shadow`；`PosseColors.scrim`（图片、视频、相机上的深色底；小图上的删除角标用更实的 `scrimHeavy`；上面的次要字 `onScrimMuted`、按钮底 `scrimButton`）、`PosseColors.barrier`（对话框背后）、`PosseColors.lift`（拖动卡片时 Material 的阴影色）；`glass`（盖在桌面画面上的工具条） |

- 选中项（分段控件、Tab、切换、选中的行和格子）一律 `tint` 底加 `accent` 字或图标，不用实心 `accent` 底配白字：实心的强调色只给主按钮，以及看桌面按键栏里锁定的修饰键（和按下一次的淡底分开）。
- 文字三档：`text` 正文；`muted` 要读的次要信息（说明、作者、时间、路径）；`faint` 只给不读也不影响的东西（计数、箭头、占位、禁用），浅色下它对卡片只有 2.9:1，放说明会看不清。

## 弹框

- 所有底部弹出面板（确认框、菜单、选择器、表单、套餐明细、更新说明等）统一按套餐明细样式：主题 `bottomSheetTheme` 设 `constraints: const BoxConstraints(minWidth: double.infinity)` 覆写 Material 3 默认的 640 上限，宽屏（如折叠屏展开内屏、横屏）也统一撑满屏幕宽度；`showModalBottomSheet` 传 `showDragHandle: true`、`isScrollControlled: true`、`useSafeArea: true`（仅避开顶部状态栏和横屏左右安全区，让面板底色自然延伸到屏幕最底边），内部**不**再套外层 `SafeArea` 截断滚动区，改在内容或滚动视图的 `padding` 里叠加 `MediaQuery.paddingOf(context).bottom`（含输入框或可从编辑区拉起的选择器在拉起前收焦点，并在外层以 `Padding(padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom))` 实时避让软键盘）。
- 确认框一律用 `showPosseConfirm`（`lib/ui/widgets.dart`），不手写 `AlertDialog`：从底部弹出（随主题撑满屏宽、`maxHeight: 0.85`），系统开了减少动态效果时禁用滑入动画；内含标题、说明，下面取消和确认两个等宽按钮。语气三种：`normal` 陶土色按钮；`warning`（有风险但不删东西，如 agent 工作时切分支）标题前加琥珀色警示图标，面板落定后图标的淡底向外扩一圈，只播一次；`danger`（关会话、忘掉电脑这类删除）确认按钮用 `danger`。按钮按下缩到 0.97，不另开常驻动画。
- 带输入框、进度这类自定义表单对话框经 `showPosseDialog` 弹出：280ms 里从 0.94 带一点回弹放大、从下方升起 8、同时淡入，收起 160ms 不回弹；系统开了减少动态效果时只淡入淡出。标题、正文字号和离屏幕边的距离由主题的 `dialogTheme` 统一。

## 多语言与报错

- 界面文字经 Flutter 的 `gen-l10n`：译文表是 `mobile/lib/l10n/app_en.arb`（模板，每个键带 `description`）和 `app_zh.arb`，键名、ICU 写法和桌面一致（见 `docs/plans/i18n.md`）。界面里写 `context.l10n.settingsLanguageTitle`，不写中文字面量（`mobile/test/l10n_test.dart` 检查 `lib/` 里没有中文字面量）。改了 ARB 跑 `fvm flutter gen-l10n`，生成的 `app_localizations*.dart` 一起提交。
- 钟点经 `lib/l10n/dates.dart` 的 `clockTime`、`monthDayTime`，时制用 `use24Hour(context)` 传进去（测试在 `flutter_test_config.dart` 固定 24 小时制）。
- 界面语言（设置里选，或跟随系统）连上电脑时随 `runtime.clientCapabilities.update` 报过去，变了再报（`posseLocale`、`PosseAppModel.localeChanged`），电脑按它翻译报错。
- 原生插件（Kotlin、Swift）不写界面文字：报错给英文 `message` 和 `code`，Dart 按 `code` 写成界面语言（`PhoneError`、`friendlyError`，不直接 `'$error'`）；iOS 的权限说明 `Info.plist` 写英文，中文写在 `ios/Runner/zh-Hans.lproj/InfoPlist.strings`，加权限两边一起加（`l10n_test.dart` 也查原生）。
