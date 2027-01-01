# 更新内容

每个版本一节，标题是 `## <版本>`：发布时这一节写进更新清单，Posse 在设置「关于」里显示它。
一节里先写中文条目，再在 `### English` 小节里写对应的英文条目：界面是中文时只显示中文条目，其余语言只显示英文小节（没写英文小节的旧版本整节照旧显示）。

## 0.2.11

- 升级机器人对话停靠栈、预发送队列与托管子任务联动：统一桌面端机器人停靠栈、预发送草稿排队与任务清单自动退场归档，原生机器人托管子任务自动挂载并与终端双向同步；支持正文任务号点击跳转、飞书卡片 2.0 展示与时间线导轨，并修复 Grok 双 hook 队列裁剪、排队托盘重复展示与审批快捷键冲突。
- 补齐只读会话热切换、托管目录配置与全局 CLI：支持一键脱离只读会话并原地热重启为可写模式，启动期自动识别信任弹窗等待态，合入分支后可按需安全清理工作区与分支；统一默认草稿箱与 worktree 托管目录至 `~/Posse/{drafts,worktrees}` 并在设置页可配置；默认会话/终端视图开关迁至设置「Agent」页，补齐设置搜索条目与 `posse config`、`session`、`snippets` 等全局 CLI 入口。
- 新增桌面端覆盖式滚动条淡入淡出动画并修复界面细节：通用滚动容器、多行输入框、代码编辑器/并排 Diff、终端与 Markdown 实时编辑宽表格统一接入引擎 VSync 驱动的 macOS 风格滚动条（悬停内容区隐藏，滚动或移至边缘热区平滑淡入淡出，支持减少动态效果）；对齐 Markdown 实时编辑表格样式至预览模式，修复 SVG 灯箱、冷启动设备红点、浮层互斥及历史与媒体内存上限。
- 升级 `posse.ios` 插件至 `0.2.12` 并加固安全与稳定性（配合手机端 `0.2.11`）：`posse.ios` 修复截屏 TCC 挂死与超时进程组清理、Runner 定时器竞态及密码脱敏；收口派单命令逃逸、沙箱自检毒化与多仓嵌套 Git 状态过滤，修复 cron 星期步长、CRLF 文件搜索高亮、游离 HEAD worktree 合并与 16 KiB 记忆边界问题；同步配合手机端 `0.2.11` 的活跃会话停靠栈、多级任务树与附件队列修复。

### English

- Upgraded Bot Chat dock stacks, pre-send queuing, and managed subtask sync: unified the desktop bot dock stack, pre-send draft queue, and auto-archiving task list, with automatic mounting and two-way terminal sync for native managed subtasks; added clickable task IDs in message bodies, refined Feishu Card 2.0 output, and timeline rail alignment, while fixing Grok dual-hook queue trimming, duplicate tray items, and approval shortcut conflicts.
- Added one-click read-only exit, unified managed directories, and global CLI coverage: users can now detach a read-only session and hot-restart it in writable mode, startup detects trust-prompt waiting states, and branch merges offer optional safe cleanup; unified default drafts and worktree paths under `~/Posse/{drafts,worktrees}` with Settings controls; moved the default Session/Terminal view toggle to the Agent settings page and completed settings search plus `posse config`, `session`, and `snippets` CLI commands.
- Added VSync-driven overlay scrollbar fade animations and UI fixes: unified `ScrollView`, `TextArea`, code editor / split Diff, terminal, and Live Markdown wide tables onto macOS-style overlay scrollbars (hidden on interior hover, smooth fade-in/out on scroll or edge-strip hover, respecting Reduce Motion); aligned Live Markdown table styling with Preview mode, and fixed SVG lightboxes, cold-start device badges, popover mutual exclusion, and history/media memory caps.
- Upgraded the `posse.ios` plugin to `0.2.12` and hardened security and reliability (paired with mobile `0.2.11`): `posse.ios` fixes screenshot TCC hangs with timeout process-group cleanup, Runner timer races, and password redaction; closed dispatch command escapes, sandbox self-test poisoning, and nested multi-repo Git status leaks, and fixed cron weekday steps, CRLF search highlights, detached-HEAD worktree merges, and 16 KiB memory boundary handling; paired with mobile `0.2.11` for unified active-session dock stacks, task trees, and attachment queue fixes.

## 0.2.10

- 升级桌面端对话交互与媒体内容预览：新增常驻消息队列、运行中排队发送与行内处理态，补齐活跃会话底栏控件、五家 Agent 上下文构成与后台任务列表，并重构会话右侧波浪时间线导轨与锚定预览浮卡；支持内嵌会话图片按需加载，并统一推出 `92% × 90%` 近全屏预览浮层（支持图片 / 动图 / SVG 缩放平移与像素、格式、体积显示，原生视频浮层播放，Mermaid 图表矢量缩放与源码切换，以及表格和超宽代码块大窗查看），同时根治开关图片预览时的整窗闪烁并消除队列多图浮层切换抖动。
- 优化对话排版、表格与搜索高亮细节：提亮深色默认主文字对比度，显式与反引号本地文件链接统一为前置文件图标 + 等宽天蓝字，消除行内代码胶囊内搜索高亮的溢出叠层，补齐步骤组命中胶囊对称内边距与展开命令词级高亮；Markdown 表格在宽度富足时铺满版心并配备圆角、表头底色区分及悬停渐隐「放大 / 复制 Markdown」操作。
- 升级 `posse.ios` 插件至 `0.2.11` 并修复真机投屏与授权问题：`posse.ios` 新增原生 NV12 真机投屏、Runner 合成快路径与长连接优化，修复冷启动竞态、锁屏黑底及 Keep-Alive 写前探活竞争 `readLock` 导致的死锁；`desk helper` 优先从原安装路径启动以减少升级重弹屏幕录制授权，修复续轮并发投递偶发吞回车问题。
- 优化全端历史加载、飞书链路并配合手机端 `0.2.10` 升级：改进会话、讨论与提交历史的预加载和锚定翻页并修复滑窗循环与分屏串态，接入传输层高优分片调度与历史游标分页；飞书补齐个人权限与沙箱配置、简单消息改用 Typing 表情占位并按需升级卡片，同时清理已退役群聊与小队残留字段。

### English

- Upgraded desktop Chat View interactions and near-fullscreen media/content previews: added a persistent message queue with in-flight enqueueing and inline processing state, completed active session footer controls, 5-agent context breakdowns, and a background task list, and rebuilt the wavy timeline rail with anchored preview cards; added on-demand embedded chat image loading and a unified `92% × 90%` near-fullscreen overlay for images/animations/SVGs (with pan, zoom, and pixel/format/size metadata), native video playback, zoomable Mermaid diagrams with source toggle, and expanded table and code block modals, while eliminating window flashing on lightbox open/close and thumbnail strip jitter across queue slides.
- Polished chat typography, tables, and search highlights: brightened default dark body text contrast, unified explicit and backtick local file links to icon + monospace sky-blue text, fixed search highlight bleed/overlap inside inline code capsules, and added symmetric step-group hit padding with keyword highlighting inside expanded tool commands; Markdown tables now fill available width with rounded borders, distinct header tinting, and hover fade-in Expand and Copy as Markdown actions.
- Upgraded the `posse.ios` plugin to `0.2.11` and improved Remote Desk reliability: added native NV12 physical-device mirroring, a Runner compositing fast path, and persistent connection tuning, fixing cold-start races, lock-screen black frames, and a Keep-Alive pre-write probe `readLock` deadlock; `desk helper` now prefers the original installed app path to avoid repeated Screen Recording prompts after upgrades, and fixed rare swallowed Enter keys on concurrent turn continuation.
- Improved cross-platform history loading, Feishu integration, and mobile `0.2.10` parity: refined preloading and anchored paging across sessions, discussions, and git history with fixes for sliding-window loops and split-pane state leaks, added prioritized transport chunk scheduling and cursor-paginated history lists, completed Feishu personal permissions/sandbox rules with Typing reaction placeholders that upgrade to cards on demand, and removed retired group-chat/squad fields.

## 0.2.9

- 重构桌面端交互式对话视图与历史会话预览：引入增量会话流，支持在对话视图内直接发消息、处理权限审批卡与键盘快选，并补齐步骤时间线、页内查找和终端速览；历史页、工作区历史标签与休眠预览同步切换为新版视图，改用融合顶栏与底部续聊停靠卡，并修复 Grok 编辑 Diff、停止键与历史浮卡重复文案。
- 接入 Grok 聊天内审批并补齐机器人主聊天等待态反馈（配合手机端 `0.2.9`）：Grok 工具调用支持在聊天内直接审批放行；当终端停在提问确认等交互等待态时，机器人主聊天会显示实时待办状态与快捷跳转卡；同步补齐讨论卡片的外部审批标识，并将飞书任务智能体切到受控执行协议。
- 升级官方设备插件（`posse.android` `0.2.7`、`posse.ios` `0.2.10`）并支持释放设备内存：设备面板新增运行中 iOS 模拟器关机与 Android/iOS 真机断开功能，断开后及时释放投屏与插件内存，同时展示设备与插件的实时内存占用。
- 优化常用片段与侧边栏历史搜索并配合手机端 `0.2.9` 升级：桌面端常用片段浮层新增管理模式开关与填入输入框按钮，项目侧边栏历史搜索改用六边形加载动画；手机端 `0.2.9` 同步支持常用片段斜杠快捷面板、主聊天终端等待态提示，并修复远程桌面双指滚动与缩放手势误判。

### English

- Rebuilt the desktop interactive Chat View and history previews: added an incremental session stream with direct messaging, inline permission approval cards with keyboard quick-select, a step timeline, in-page find, and terminal quick-peek; unified the History page, workspace history tabs, and sleeping previews onto the new view with a merged top bar and bottom resume dock card, and fixed Grok edit diffs, stop button behavior, and duplicate labels in history cards.
- Added Grok in-chat approval and live waiting feedback in Bot Main Chat (paired with mobile `0.2.9`): Grok tool calls can now be approved directly inside chat; when a terminal pauses for interactive prompts or confirmation, Bot Main Chat surfaces live waiting status and quick-jump cards; added external approval badges to discussion cards and moved Feishu Task Agent onto a managed execution protocol.
- Upgraded official device plugins (`posse.android` `0.2.7`, `posse.ios` `0.2.10`) with device memory release and usage display: added one-click shutdown for running iOS simulators and disconnect controls for Android/iOS devices to free mirror and plugin memory, alongside live per-device and per-plugin memory usage.
- Improved prompt snippets, sidebar history search, and mobile `0.2.9` parity: added a manage-mode toggle and insert-to-input button to the desktop snippets popover and switched sidebar history search loading to a hexagonal spinner; paired with mobile `0.2.9` for the snippets slash quick panel, Bot Main Chat live waiting feedback, and improved Remote Desk two-finger scroll versus pinch-zoom detection.

## 0.2.8

- 新增 SVG 矢量预览、源码切换与终端链接预览：桌面端文件与图片查看器支持原生渲染 `.svg` 矢量图并一键切换查看源码，终端内点击 SVG 文件路径可直接打开预览；手机端文件查看器同步支持 SVG 预览与源码切换。
- 优化 Diff 工具栏操作体验：新增「折叠未更改片段」开关与「编辑源码」快捷按钮，查看代码变更时可快速收起无关上下文并直接跳转编辑。

### English

- Added SVG vector preview, source toggle, and terminal link preview: desktop file and image viewers now render `.svg` files natively with a one-click source view toggle, and clicking SVG file paths in the terminal opens the preview directly; the mobile file viewer also supports SVG preview and source switching.
- Improved the Diff toolbar workflow: added a "Collapse unchanged" toggle and an "Edit source" button so you can hide surrounding context while reviewing diffs and jump straight into editing.

## 0.2.7

- 优化飞书群聊展示、个人分身唤醒、任务智能体与引导弹窗：优化飞书群聊标识与 `@` 高亮，个人分身支持显式 `@自己` 唤醒；优化飞书口吻学习与引导弹窗动效、布局稳定性及按钮层级；补齐飞书任务智能体指派与状态触发事件并修正步骤毫秒时间戳；修复结果卡快捷动作失败重试复用旧执行导致卡片卡死的问题。
- 加固沙箱、任务智能体安全边界并完善只读汇报命令放行：封堵 Seatbelt 工作区 `.git` 重命名、`commondir` 重定向与裸仓 worktree 绕过；封堵飞书任务智能体外部评论提权、代答劫持与热 worker 复用逃逸；放行规范多行与单引号 heredoc 形态的 `posse` 汇报命令。
- 升级官方设备插件（`posse.android` `0.2.6`、`posse.ios` `0.2.9`）：封堵插件与 IPA 解压软链词法折叠、前向引用及包边界逃逸；封堵人工接管设备 ID 伪造、参数混淆与终端画布/代理越权；封堵 Android/iOS 密码框与残缺无障碍树下的 Vision OCR 泄露，并修复 `batch` 错误覆写。
- 修复移动端服务端事件停写与会话续推并配合手机端 `0.2.7` 升级：修复后台停写前后台切换空转并补齐终端与标签事件流停写门禁；修复会话尾行超 64 KiB 未换行时 `completeOffset` 归零导致全量历史重推；配合手机端 `0.2.7` 支持终端草稿栏与对话页未发送草稿持久化保持，修复 `PosseLink.wake` 锁死及远程桌面输入编码孤立 UTF-16 代理项问题。

### English

- Refined Feishu group chat mentions, personal persona wake-up, Task Agent events, and onboarding dialogs: improved Feishu group identifiers and `@` mention highlighting and added explicit `@self` wake-up for personal personas; polished motion, layout stability, and button hierarchy in Feishu style learning and setup dialogs; completed Feishu Task Agent assignment and status trigger events with millisecond step timestamps; fixed result card quick-action retries reusing stale executions and stalling cards.
- Hardened sandbox and Task Agent boundaries and expanded read-only report command handling: blocked Seatbelt workspace `.git` renames, `commondir` redirection, and bare-repo worktree bypasses; closed Feishu Task Agent external-comment privilege escalation, impersonation hijacking, and warm-worker reuse escapes; allowed well-formed multiline and single-quoted heredoc `posse` reporting commands in read-only mode.
- Upgraded official device plugins (`posse.android` `0.2.6`, `posse.ios` `0.2.9`): blocked symlink lexical folding, forward references, and archive boundary escapes during plugin and IPA extraction; closed Manual Hold device ID spoofing, argument confusion, and terminal canvas/proxy privilege escapes; prevented Vision OCR leaks on Android/iOS password fields and incomplete accessibility trees, and fixed `batch` error overwrites.
- Fixed mobile server pause-write and session resume bugs and paired with mobile `0.2.7`: fixed foreground/background spin loops in background pause-write and added pause-write gates for terminal and tab event streams; fixed `completeOffset` resetting to zero when a trailing session line exceeds 64 KiB without a newline; paired with mobile `0.2.7` for persistent terminal and chat drafts, `PosseLink.wake` hang/deadlock fixes, and lone UTF-16 surrogate handling in Remote Desk input encoding.

## 0.2.6

- 新增飞书引导向导、任务智能体接入与托管子任务卡同步：新增飞书个人与应用分步引导向导，支持环境体检、按需授权、首群绑定、回调测试卡、授权生命周期管理与个人口吻校准；原生接入飞书任务智能体事件流、状态同步、CLI 与桌面端配置及会话展示；修复托管子任务停止与重试状态同步，去掉结果卡群名标题并原地收口按钮。
- 全端清理遗留角色概念并精简提示词片段：移除旧版 `role` 概念、兼容 RPC 与 `posse role` 命令，全端统一为机器人（CLI 参数统一为 `--bot`，`lark drafts` 使用 `--app`）；移除内置 `posse-learn` 技能、`posse bot learn-guide` 与记忆 L2 溯源检查；精简桌面端与手机端提示词片段交互并同步机器人。
- 升级官方设备插件（`posse.android` `0.2.5`、`posse.ios` `0.2.8`）：统一移动端插件结构化错误契约、batch 逐步结果与密码脱敏；落地严格选择器、`ContentTag` 乐观锁、ref 目标复核、双端 `--expect` 断言与静态能力自省；支持设备显式人工接管（Manual Hold）并与桌面画布联动；安卓插件支持 `install --skip-matching` 按 SHA-256 跳过同包重装。
- 治理桌面端内存占用并优化窗口交互：设置桌面窗口默认内存上限并新增 `posse app memory` 诊断命令；Diff 与图片预览在读盘和解码前按大小与像素上限拦截；macOS 高频 git 子进程改用 `posix_spawn`；修复 `mygo` 编辑器历史副本、样式表、文本节点与终端缓存内存滞留；机器人卡片支持折叠已归档对话，优化弹窗滚动条贴边与移动设备浮层滚动，并修复设备独立窗退后与跨屏抢焦问题。
- 升级远程桌面采集暂停并配合手机端 `0.2.6` 升级：Mac 端支持远程桌面采集暂停、两维会话状态机与跨连接原地续接；配合手机端 `0.2.6` 支持远程桌面热暂停、无闪烁恢复与跨连接 rekey，主控与聊天先建后断续接，服务端后台停写与终端增量续接，终端快捷键栏新增内置空格键与无框像素小蜜蜂手柄，并修复安卓 OpenGLES/海思机型黑屏及 iOS 解码自愈。

### English

- Added Feishu onboarding wizards, native Task Agent integration, and managed subtask card sync: added guided Feishu personal and app setup wizards covering environment checks, exact user scopes, first chat binding, callback test cards, auth lifecycle management, and personal reply style calibration; integrated native Feishu Task Agent event streams, state sync, CLI commands, and desktop configuration/chat views; synced managed subtask stop/retry states, removed group titles from result cards, and settled card buttons in place.
- Unified all platforms on Bots and streamlined prompt snippets: removed legacy `role` concepts, compatibility RPCs, and `posse role` commands across desktop, mobile, daemon, and CLI (standardizing flags on `--bot` and `lark drafts --app`); removed the built-in `posse-learn` skill, `posse bot learn-guide`, and memory L2 provenance checks; simplified prompt snippet interactions across desktop and mobile with bot sync.
- Upgraded official device plugins (`posse.android` `0.2.5`, `posse.ios` `0.2.8`): unified structured error contracts, per-step `batch` results, and password redaction; added strict selectors, `ContentTag` optimistic locking, ref target verification, cross-platform `--expect` assertions, and static capability introspection; added explicit device Manual Hold synced with the desktop canvas; added Android `install --skip-matching` using SHA-256 package comparison.
- Improved desktop memory governance and window polish: added a default desktop window memory limit and `posse app memory` diagnostics; added pre-read file size and pixel guards for Diff and image previews; switched high-frequency macOS git calls to `posix_spawn`; fixed `mygo` memory retention in editor history copies, stylesheets, text nodes, and terminal caches; added collapsible archived bot chats, edge-aligned dialog scrollbars, scrollable mobile device popovers, and fixed standalone device window focus/z-order issues.
- Upgraded Remote Desk capture pause and paired with mobile `0.2.6`: added Mac-side capture pause, a two-dimensional session state machine, and in-place cross-connection resume; paired with mobile `0.2.6` for Remote Desk hot-pause, flicker-free resume, and cross-connection rekey, make-before-break host and chat reconnects, server background pause-write and incremental terminal resume, a built-in Space key and frameless pixel-bee handle in the terminal, Android OpenGLES/HiSilicon Skia fallback, and iOS decoder self-healing.

## 0.2.5

- 升级权限模型、内置 OS 沙箱与插件白名单：新增独立 `sandbox` 隔离字段与 4 档策略预设（只读、需审批、工作区、自动），Claude 与 Antigravity 在工作区档位由 macOS Seatbelt 整进程隔离写操作；新增离线只读沙箱 `posse sandbox exec`、域名白名单出站代理（`--net=egress`）、Sentry/GitLab 零信任只读反向代理，以及只读终端凭据环境变量清洗和敏感路径/派单门禁；支持飞书群「沙箱下限」、常驻进程启动期沙箱自检与桌面端告警横幅，以及机器人细粒度 `allowedPlugins` 插件白名单与外部轮次 `plugin.cliExec` 鉴权。
- 新增机器人分享、worktree 初始化信任门禁与多模型并发派单：支持将机器人配置与技能脚本打包为自包含分享文件并安全导入；支持 `.posse/worktree-setup` 信任哈希门禁，以及按多模型并发派单并排对比结果。
- 优化飞书免 @ 群触发与桌面终端状态提示：免 @ 群新增纯表情过滤、分场景防抖与忙时攒批，修复群聊显式纯 @ 提及被丢弃的问题并自动补查回复引用；终端尺寸占用提示收敛为左上角紧凑状态胶囊。
- 更新移动端权限徽标与锁屏一键登录：移动端首页机器人行、操作菜单与讨论成员行补齐 4 档权限与工作区沙箱徽标；桌面小窗新增锁屏一键登录电脑；修复终端切换会话弹框列表未延伸至底部安全区的问题。

### English

- Upgraded the permission model, built-in OS sandbox, and plugin allowlists: introduced an orthogonal `sandbox` boundary with four policy presets (Read-only, Ask, Workspace, Auto) and whole-process macOS Seatbelt workspace write isolation for Claude and Antigravity; added `posse sandbox exec` offline read-only execution, allowlisted egress proxying (`--net=egress`), zero-trust Sentry/GitLab read-only reverse proxies, read-only credential scrubbing, and sensitive-path/dispatch guards; added per-group Feishu minimum sandbox caps, daemon startup sandbox self-checks with desktop alert banners, and per-bot `allowedPlugins` allowlists for external-turn `plugin.cliExec` authorization.
- Added bot sharing, worktree setup trust gates, and side-by-side multi-model dispatch: bots can now be exported as self-contained share bundles and safely imported; added hash-based trust approval for `.posse/worktree-setup` scripts and multi-model concurrent task dispatch with side-by-side comparison.
- Improved Feishu no-mention group handling and desktop terminal size badges: added emoji-only filtering, per-scenario debouncing, and busy-time batching for no-mention groups, fixed explicit bare `@` mentions being dropped while fetching replied-to context, and compacted the terminal size takeover indicator into a top-left status capsule.
- Updated mobile permission badges and lock-screen sign-in: added four-tier permission and workspace sandbox badges across the mobile Home bot rows, action sheets, and discussion members; added one-tap host lock-screen sign-in in the Remote Desk mini-window; and extended the terminal session switcher sheet list into the bottom safe area.

## 0.2.4

- 支持顶层只读讨论主会话托管派单与管控：允许绑定 `readonly` 角色的顶层讨论成员发起 `posse task start --dispatch` 并对自派子任务执行 `task send` / `task close`，同时保持重启恢复的 `POSSE_DISCUSSION` 环境变量；托管子 Worker 与定时任务仍严格禁止嵌套派单或越权操作。
- 补齐只读白名单并支持信任脚本单引号 heredoc：将 `posse agent guide` 加入只读命令白名单；显式配置在 `trustedScripts` 中的脚本支持末尾单个单引号 heredoc（如 `<<'PY'`），同时拒绝双引号/无引号展开、提前闭合定界符注入与管道/分号拼接。

### English

- Enabled managed dispatch for top-level read-only discussion coordinators: top-level discussion members bound to a `readonly` role can now run `posse task start --dispatch` and control their own dispatched subtasks (`task send` / `task close`), with `POSSE_DISCUSSION` preserved across restores, while dispatched child workers and scheduled tasks remain strictly blocked from nesting or cross-task control.
- Expanded read-only allowlists and trusted-script heredoc support: added `posse agent guide` to the read-only `posse` allowlist and permitted trailing single-quoted heredocs (such as `<<'PY'`) on direct `trustedScripts` invocations while rejecting unquoted/double-quoted expansion, early delimiter injection, and piped or chained commands.

## 0.2.3

- 修复括号粘贴破坏 UTF-8 中文并新增无接单看门狗：括号粘贴过滤改为按 UTF-8 字符解码，仅剔除 `U+009B` 与孤立非法字节，不再按裸字节删掉含 `0x9B` 续字节的汉字和标点；投递后新增无接单看门狗，未见进展时自动重投一次，仍未接单则快速中止讨论轮次或回退任务标记。
- 新增飞书派单受理卡与 `/tasks` 单任务停止和重试：派单受理卡按运行中、已停止、已失败、已完成切换状态与按钮，`/tasks` 为每条运行中任务提供独立停止按钮；群成员按群策略享有停止与重试权限，重试持久化记录源任务防重，非主人重试统一按外部信任执行并拦截转发卡片越权点击。
- 拆分托管 worktree 根目录并收口只读路径校验：为新建托管 worktree 拆出独立根目录并豁免历史目录，同时统一收口只读 `posse` 命令的路径参数校验。
- 补齐关闭弹窗会话标题并配合手机端 `0.2.3` 升级：桌面端与手机端补齐关闭确认弹窗中的会话标题并清理旧多成员讨论残留，手机端同步修复后台 worker 终端误判结束，并统一机器人会话附件托盘与倒序定底。

### English

- Fixed UTF-8 corruption in bracketed paste and added a no-accept delivery watchdog: bracketed paste sanitization now decodes UTF-8 runes instead of stripping raw `0x9B` bytes (preserving valid CJK characters and punctuation containing `0x9B` continuation bytes), and post-delivery checks now retry once on no progress before failing the turn or reverting task nudge state.
- Added per-task stop and retry controls on Feishu dispatch cards and `/tasks`: dispatch cards now update status and show stop/retry actions across running, stopped, failed, and completed states, and `/tasks` renders individual stop buttons per running task; group permissions follow group policy, retries persist source linkage against duplicates, non-owner retries run with external trust, and forwarded-card clicks are blocked.
- Separated managed worktree root directories and tightened read-only path checks: isolated new managed worktrees under a dedicated root while grandfathering existing directories, and tightened path argument validation for read-only `posse` commands.
- Added session titles to close dialogs and paired with mobile `0.2.3`: added session titles to close confirmation dialogs and removed legacy multi-member discussion leftovers on desktop and mobile, while mobile also fixed false background worker exit detection and unified bot-chat attachment trays and bottom-anchored lists.

## 0.2.2

- 修复飞书审批卡误标只读命令段：常驻进程在解析 `BlockedSegments`、同类放行规则和本轮高危判定时，不再回退使用常驻进程自身工作目录（`~/.posse`），改按终端真实工作目录校验，避免管道中的 `jq`、`grep`、`head` 等只读命令被整段误判。
- 补齐只读排查白名单：`glab api` 在保留防路径穿越、`%25` 双编码和 `graphql` 拦截的前提下，放行 GitLab 标准的百分号编码项目/文件路径（如 `%2F`）与查询参数；支持无写文件参数（不含 `-o`/`--output`）的只读 `base64` 编解码，同时让 CLI Hook 的 `run_command`/`Bash` 校验读取显式 `cwd`。
- 修复飞书外部触发轮次的结果卡页脚缺失上下文百分比与真实模型名：将 `statusline.antigravity` 和 `usage.report` 加入外部轮次最小 RPC 白名单，并通过内核 `peerPID` 与会话 ID 校验限制其仅更新本终端状态、不修改宿主机全局额度。

### English

- Fixed false-positive blocked segments in Feishu approval cards: daemon-side `BlockedSegments`, session rule derivation, and round-allow danger checks now evaluate commands against the terminal's actual working directory instead of falling back to the daemon's own `~/.posse` cwd, preventing harmless pipeline commands (`jq`, `grep`, `head`) from being flagged.
- Completed read-only inspection allowlists: `glab api` now permits standard percent-encoded GitLab project/file paths (such as `%2F`) and query parameters while continuing to block path traversal, `%25` double-encoding, control characters, and `graphql`; added read-only `base64` support (rejecting `-o`/`--output` file writes) and propagated explicit tool `cwd` into CLI hook command checks.
- Fixed missing context usage percentage and reported model labels in Feishu result card footers during external-caller turns by allowing `statusline.antigravity` and `usage.report` in the external RPC allowlist, gated by kernel `peerPID` and active session ID checks without touching global host quota state.

## 0.2.1

- 新增跨引擎会话历史按需回溯与角色记忆治理：新增默认关闭的「设置 › Agent › 会话历史回溯」开关与 `posse history read` 受限片段精读（支持 `--around` 邻域与 `--from/--to` 区间，单条上限 4 KiB、单次上限 16 KiB / 30 条并剥离思考过程）；`history search` / `list` 支持 `--since` 与 `--branch` 过滤，加入近期衰减与标题加权排序并补齐命中上下文线索，同时移除启动简报自动注入；角色 `MEMORY.md` 新增 L2 溯源锚点统计与 4000 字节尾部优先注入裁剪。
- 收紧跨通道权限边界与投递可靠性：基于内核 `PeerPID` 与 POSIX 会话组 `SID` 统一加固 `history.*`、`desktop.take/call`、`host.call`、`terminal.create` 及只读 `--host` 调用门禁，修复后台孤儿子进程绕过、只读角色 `uniq`/`cd` 逃逸与飞书群权限收敛缺口；为 `deliver` 与 `CompactSession` 增加严格条件投递确认与单次补发，统一四端 `terminal.send` 编码节拍与请求去重，并支持讨论原地清空重启（`--fresh`）免归档。
- 优化长讨论渲染性能、远程桌面与日常交互：长讨论改用持久虚拟消息列表与超长 Markdown 块级虚拟化，消除翻页整表重建与入屏慢帧，修复等长改文漏刷、空态跳行与角色头像刷新；切断空闲态状态栏内存轮询自激重绘以消除 GPU 显存震荡，修复远程桌面缩放阻塞、丢包重组竞态、观看窗与内嵌终端问题，以及日程间距与主题同步落盘竞态。
- 升级官方设备插件（`posse.android` `0.2.4`、`posse.ios` `0.2.7`）、上线官网文档并配合手机端 `0.2.1` 升级：加固插件包解压软链越界拦截，修复启动崩溃缓存污染、远程插件列表与 SHA-256 Git Blame；上线 Posse 官网与使用文档（含两个官方设备插件专章）；配合手机端 `0.2.1` 支持经能力协商的 E2EE 加密前 `raw deflate` 压缩、降级熔断与短命连接退避，统一输入区附件托盘，消除对话页后台重建发热与远程桌面触控板抬指漂移，并修复冷启动闪屏卡死与机器人未读状态同步。

### English

- Added opt-in cross-agent session history recall and role memory governance: added a default-off "Session History Recall" toggle under Settings > Agent and `posse history read` bounded snippet reads (`--around` neighborhood and `--from/--to` range with 4 KiB/message and 16 KiB/30-message caps, stripping reasoning blocks); added `--since` and `--branch` filters, calibrated logarithmic recency decay with title boost, and richer search cues to `history search` / `list` while removing automatic session-start brief injection; added L2 provenance anchor telemetry and 4000-byte tail-preserving prompt injection trimming for role `MEMORY.md`.
- Hardened cross-channel security gates and delivery reliability: unified kernel `PeerPID` and POSIX `SID` session-group attribution across `history.*`, `desktop.take/call`, `host.call`, `terminal.create`, and read-only `--host` calls, closing orphan-subshell bypasses, read-only `uniq`/`cd` escapes, and Feishu group permission gaps; added conditional delivery confirmation with single retry to `deliver` and `CompactSession`, unified cross-platform `terminal.send` pacing and request deduplication, and added in-place discussion restart (`--fresh`) without archiving.
- Improved long-discussion rendering performance, Remote Desk, and desktop polish: introduced persistent virtualized message lists and block-level Markdown virtualization for long discussions (fixing equal-length edit refreshes, empty-state jumps, and bot avatar updates); stopped idle status-bar memory-poll self-redraws to eliminate GPU memory oscillation, and fixed Remote Desk scaling stalls, packet reassembly races, viewer window and embedded terminal glitches, schedule spacing, and theme-sync persistence races.
- Upgraded official device plugins (`posse.android` `0.2.4`, `posse.ios` `0.2.7`), launched the official website/docs, and paired with mobile `0.2.1`: blocked archive symlink-escape extraction and fixed startup crash cache pollution, remote plugin listing, and SHA-256 Git blame; launched the Posse website and documentation with dedicated official device plugin guides; paired with mobile `0.2.1` for capability-negotiated pre-E2EE `raw deflate` compression with fallback circuit-breakers and short-drop backoff, a unified attachment tray, chat thermal/rebuild fixes, Remote Desk trackpad lift-drift fixes, and cold-start splash and bot unread fixes.

## 0.2.0

- 升级定时任务编排与分享能力：支持拖拽排序、双栏布局与全链路调度状态同步；定时任务分享支持自包含技能脚本打包、路径重写与导入源码审查；机器人侧栏定时任务子行改用定时图标并隐藏 `[Schedule]` 前缀。
- 统一四端停止与核心执行稳定性：收敛桌面、手机、CLI 与飞书停止入口，支持原生会话单 `Esc` 软停与代次防误杀，修复权限收紧软停逃逸、停单级联取消托管子任务、执行阻塞事务竞争及过期成员绑定误标阻塞；角色记忆追加改走服务端去重模式并在不可读或超限时拒绝覆写；修复飞书发信人识别、回合展示与个人分身入站重试，补齐 PTY 耗尽中英文提示并在 `daemon status` 展示用量与上限。
- 升级隐私屏保与桌面操作体验：隐私屏保收敛为纯密码解锁并支持穿透态实体键鼠唤醒；支持 macOS `NSFilePromiseReceiver` 异步文件承诺拖入（可直接从相册、微信等应用拖入文件）并修复多文件竞态与重复拖入问题；终端选中文本右键新增「填入终端」与「直接发送」，分隔线拖拽把手增加中点双向展开悬停动画，修复固定会话预览恢复焦点回退、套餐用量浮层刷新卡死与常用片段多余悬停提示。
- 配合手机端 `0.2.0` 升级移动端协作与连接安全：手机端首页机器人列表同步对齐桌面端平铺可折叠子树并聚合运行中任务终端，讨论附件支持断点续传、活跃续期与断连无损续发；补齐手机端讨论/机器人记忆 RPC 白名单并加固 WS 与 QUIC 监听入口的 Origin 校验、认证前读上限与并发限流；修复官方 iOS 真机 Runner 状态同步并改为按需热插拔音频采集。

### English

- Upgraded Scheduled Tasks and sharing: added drag-and-drop reordering, split two-column layout, and end-to-end schedule state sync; schedule sharing now bundles self-contained skill scripts with path rewriting and pre-import source review; scheduled task sub-rows in the bot sidebar now use a schedule icon with the `[Schedule]` prefix stripped.
- Unified cross-platform stop handling and execution reliability: consolidated desktop, mobile, CLI, and Feishu stop flows with single-`Esc` soft stop and generation guards, fixing permission-tightening soft-stop escapes, managed subtask cancellation on stop, execution-blocking transaction races, and stale member-binding mis-blocking; switched bot memory appends to server-side deduplication with read-failure/size guards; fixed Feishu sender attribution, turn display, and user-persona inbound retries, and added localized PTY exhaustion errors with usage/limit reporting in `daemon status`.
- Improved privacy screensaver and desktop interactions: simplified privacy screensaver unlock to password-only with physical keyboard/mouse passthrough wake; added macOS `NSFilePromiseReceiver` async file-promise drag-and-drop with multi-file and duplicate-drop fixes; added "Insert into terminal" and "Send directly" to terminal selection context menus, centered hover expansion on splitter handles, and fixed focus restore from parked previews, quota popover refresh stalls, and noisy snippet tooltips.
- Paired with mobile `0.2.0` for mobile collaboration and transport hardening: aligned the mobile Home bots list with the flat collapsible tree and running bot-task aggregation, added resumable discussion attachment uploads with active renewal and disconnect recovery, completed the mobile discussion/bot-memory RPC allowlist, and hardened mobile WS/QUIC listeners with Origin checks, pre-auth read caps, and unauthenticated concurrency limits; fixed physical iOS Runner status sync and switched audio capture to on-demand hot-plug.

## 0.1.99

- 重构飞书权限模型、审批收件箱与多用户隔离：配置升级至 v5（支持自动备份、双算校验迁移与高版本只读防覆盖），支持专属审批群收件箱（`--approval-chat`，硬阻断入站触发并持久化审批来源与操作人）、四元组「本轮允许（`allow_round`）」放行同轮非高危调用，以及按群启动权限上限（`--max-permission`）与主人免审开关（`--owner-bypass`）；新增外部同事单聊隔离（`--ext-dm-*`，独立角色与物理工作区校验、并发与每小时配额持久化限流、移除白名单即时吊销在途任务与终端），并在常驻进程侧通过内核 `peer-PID` 白名单隔离外部轮次与托管子任务信任级别，收紧只读模式对敏感凭据目录（`~/.ssh`、`~/.posse`、本地 Agent 会话记录与祖先搜索路径）及 `lark-cli --as user` 隐私域的拦截。
- 扩展飞书快捷指令与卡片能力：新增 `/compact`、`/model`、`/tasks`、`/retry`、`/queue` 指令与 `posse task status` 别名，结果卡页脚展示会话上下文百分比，支持预渲染卡片快照解析与折叠面板默认样式，外部会话进度卡、结果卡与 `/status` 自动隐藏工作区路径。
- 升级桌面端内置技能管理与日常交互：新增内置技能独立设置页与按项同步，插件设置页展示技能贡献条并支持右键联动保护；机器人侧栏聚合展示带角色的运行中任务终端，优化菜单滚动、主聊天锁定与右侧机器人历史筛选；常用片段新增全局快捷键 `⌘;`，修复角色编辑器与仓库导入保存时清空 `allowedMcpServers` 白名单的问题。
- 升级官方 iOS 插件（`posse.ios` 0.2.6）：支持 iPhone Duo 折叠屏 3D 开合动画、侧键交互与外壳渲染。

### English

- Redesigned Feishu permissions, approval inbox, and multi-user isolation: upgraded config to v5 (with automatic backup, dual-calculation migration verification, and read-only protection against newer schema versions), added a dedicated approval group inbox (`--approval-chat`, hard-blocking inbound triggers and persisting approval origin and approver), 4-tuple `allow_round` approval for non-dangerous calls within the same turn, and per-group startup permission caps (`--max-permission`) with owner bypass toggles (`--owner-bypass`); added isolated external colleague DMs (`--ext-dm-*` with separate role and workspace path enforcement, persistent concurrency and hourly rate limits, and immediate revocation of active runs on allowlist removal), enforced kernel `peer-PID` RPC allowlists and trust inheritance across managed subtasks, and tightened read-only guards for sensitive credential directories (`~/.ssh`, `~/.posse`, local agent session histories, and home ancestor searches) plus `lark-cli --as user` privacy domains.
- Expanded Feishu commands and card rendering: added `/compact`, `/model`, `/tasks`, `/retry`, and `/queue` commands along with the `posse task status` alias, displayed session context percentage in result card footers, added pre-rendered card snapshot parsing with default collapsible panel styling, and masked workspace labels in external progress/result cards and `/status`.
- Upgraded desktop built-in skills settings and workspace workflows: added a standalone Built-in Skills settings page with per-skill sync and plugin skill contribution badges with context-menu protection; grouped running role-bound task terminals in the bot sidebar, refined menu scrolling, primary chat locking, and right-panel bot history filtering; added global shortcut `⌘;` for prompt snippets and fixed `allowedMcpServers` allowlists being cleared on role editor save or repo import.
- Upgraded the official iOS plugin (`posse.ios` 0.2.6): added 3D hinge fold/unfold animation, side-button interactions, and bezel rendering for the foldable iPhone Duo simulator.

## 0.1.98

- 增强飞书群机器人权限治理与并发派单稳定性：支持机器人级 MCP 服务白名单（`--allow-mcp-server`）、`posse task start --dispatch` 只读托管派单（含同工作区锁定、3 并发上限、独立回传防合并、内核 `PeerPID` 鉴权与子终端自动回收）及结果卡按钮一次性 `action_grant` 授权凭证；放开白名单群员停止/重试当前轮次，补齐断线与休眠唤醒水位补拉、25 分钟无进展超时熔断以及 Antigravity 后台任务 `SYSTEM_MESSAGE` 完成解析与前导过程语过滤。
- 重构机器人会话与桌面设置体验：重排机器人会话详情布局与飞书同步，顶栏切换为原始终端按钮并收拢重置入口，同时下线局域网协作、多 Agent 编队与旧多成员讨论界面；常用片段弹窗拆分管理模式、收紧单行排布并支持正文悬停预览；重构插件设置页布局与信号隔离以消除界面抖动。
- 优化网络代理、存储性能与移动端交互：统一外网请求接入系统代理并修正网络错误翻译与 Codex 请求头，修复 SQLite 临时表高频写盘并精简任务轮询载荷；手机端统一竖向 iOS 风格滚动条与安全区回注，移除终端行尾微按钮并下移小幽灵，升级全局桌面小窗默认触控板模式、光标交接与放下缩回体验。

### English

- Hardened Feishu group bot permissions and concurrent task dispatch: added bot-level MCP server allowlists (`--allow-mcp-server`), `posse task start --dispatch` managed read-only subtasks (workspace-locked, 3-way concurrency cap, unmerged result delivery, kernel `PeerPID` verification, and worker auto-reclaim), and one-time `action_grant` tokens on result card clicks; opened stop/retry controls to authorized group members, added persistent per-chat reconnect/sleep-wakeup catch-up, 25-minute stuck execution timeouts, and Antigravity `SYSTEM_MESSAGE` background-task completion parsing with pre-tool progress filtering.
- Streamlined bot sessions and desktop UI: redesigned bot session details and Feishu sync with a top-bar raw terminal toggle and consolidated reset controls while retiring LAN collaboration, multi-agent squads, and legacy multi-member discussion views; split prompt snippets into browse/manage modes with compact rows and hover previews; refactored the plugins settings layout with fine-grained signals to eliminate flicker.
- Improved proxy routing, storage efficiency, and mobile interactions: routed outbound requests through the system proxy with fixed error translations and Codex headers, eliminated frequent SQLite temp-table disk writes and trimmed task polling payloads; unified iOS-style vertical scrollbars and safe-area insets on mobile, removed inline row buttons, lowered the Ghost handle, and upgraded the floating desktop PiP window with default trackpad mode, cursor handoff, and drop-to-shrink behavior.

## 0.1.97

- 全面扩展 CLI 自动化能力与权限门禁：补齐本地技能与 Agent MCP/记忆/指令管理、全局 `--host` 远端白名单代理（含直连主机添加、远程唤醒及网页/应用控制）、讨论与直聊等待（`discussion.wait` / `bot chat send --wait`）、`events.subscribe` 实时事件流以及 `posse guide` / `posse-cli` 引导技能；统一 `permission` 命令并增加审批门禁，禁止托管终端子进程将机器人或直聊提权至 `skip`。
- 升级桌面端工作区与日常操作体验：右侧栏新增工作区指令与记忆管理，底栏新增常用提示词片段浮层与终端安全发送，会话与终端右键菜单支持调用 `posse-rename` 技能重命名；重构侧栏机器人平铺网格布局，精简移除机器人技能绑定及侧栏端口胶囊/单轮耗时，补齐 macOS 相机与麦克风权限及 Hardened Runtime entitlements，修复机器人未读红点与后台终端角标残留及 Grok 原生回复思考泄漏问题。
- 升级官方设备插件（`posse.ios` 0.2.5、`posse.android` 0.2.3）：iOS 插件新增模拟器 DTUHID XPC 输入通道与连接池、`crashes` 崩溃堆栈解析及 `launch` 环境变量注入/冷重启，增强 Agent 操作准确度（Auto-Settle、`scroll-to`、遮挡标记、模拟器 alert、`perform`、多机并发与无头 observe 及真机 Runner 稳定性）；Android 插件对齐原画默认投屏画质并扩容 SHM 与安全回退。
- 优化远程桌面传输与多端体验（配合手机端 `0.1.68`）：优化输入防争抢唤醒与静止 300ms 峰值清晰补帧，新增数据校准的 5G 锯齿抖动豁免并对齐拥塞档位语义，补充四端共享二进制协议 Golden Vectors 校验与码控排队延迟诊断日志。

### English

- Expanded CLI automation and permission guards: added local skill and Agent MCP/memory/instructions asset commands, global `--host` remote proxy with daemon allowlisting (plus direct host add, remote wake, and web/app control), level-triggered `discussion.wait` and `bot chat send --wait`, real-time `events.subscribe` streams, and `posse guide` / `posse-cli` onboarding; unified `permission` commands with approval gates and blocked managed terminal subprocesses from escalating bots or direct chats to `skip`.
- Upgraded desktop workspace workflows and reliability: added workspace instructions and memory management to the right sidebar, a bottom-bar prompt snippets popover with safe terminal send, and right-click `posse-rename` skill renaming; redesigned sidebar bots into a flat grid, removed unused bot skill bindings and sidebar port/turn-timer pills, declared macOS camera/microphone permissions and Hardened Runtime entitlements, and fixed sticky bot/terminal unread badges and Grok native reply reasoning leaks.
- Upgraded official device plugins (`posse.ios` 0.2.5, `posse.android` 0.2.3): iOS adds the Simulator DTUHID XPC input transport and connection pool, Simulator crash list and stack symbolication, `launch` env-var injection and cold restart, and higher Agent accuracy (Auto-Settle, `scroll-to`, occlusion markers, Simulator alerts, `perform`, concurrent/headless observe, and physical Runner stability); Android aligns original-quality default mirroring with expanded SHM and safe fallback.
- Improved Remote Desk streaming and cross-device fidelity (paired with mobile `0.1.68`): refined input wake anti-contention and 300ms still-frame peak clarity refresh, added calibrated 5G sawtooth jitter exemption aligned with congestion tiers, and introduced four-platform binary protocol Golden Vectors and rate-control queue-delay diagnostics.

## 0.1.96

- 新增手机比例虚拟显示器与远程桌面体验升级（配合手机端 `0.1.67`）：支持 120Hz 虚拟屏、原地快旋重配、按窗口 ID 精准移入 Mac 虚拟屏与 AX 窗口匹配，修复移入空桌面、最小宽度报错与退出竞态；配合移动端新增虚拟屏面板、终端 2D 桌面小窗悬浮、底部移窗/聚焦搜索胶囊与多显示器切换保留策略。
- 升级官方设备插件（`posse.android` 0.2.2、`posse.ios` 0.2.4）与长事务保护：新增共享设备录屏编解码，Android 支持无重编码录屏、只读诊断命令并修复 ADB 冷启与路径解析；iOS 支持 CLI 录屏、模拟器多任务入口并修复旋转与硬件键映射。
- 优化桌面端日常交互细节：为 HTML 预览顶栏新增左侧刷新按钮并优化未提交文件 Annotate 提示，消除 Markdown 实时编辑与文件视图首帧闪动，修复机器人详情表单与列表名称脱节、滚动条、终端重连、技能选择、列表跟滚及 Git 键盘导航问题。

### English

- Added phone-aspect virtual display and Remote Desk upgrades (paired with mobile `0.1.67`): supports 120Hz virtual displays, in-place rotation reconfiguration, moving specific windows by ID with accurate AX window matching, and fixes empty-desktop moves, minimum-width errors, and exit races; paired with the mobile virtual-display panel, floating 2D terminal desktop PiP, bottom move-window/focus-search capsules, and multi-display switch retention.
- Upgraded official device plugins (`posse.android` 0.2.2, `posse.ios` 0.2.4) with long-transaction guards and shared recording codecs: Android adds zero-reencode recording, read-only diagnostics, and ADB cold-start/path fixes; iOS adds CLI recording, simulator multitasking controls, and rotation/hardware-key mapping fixes.
- Polished desktop UI and reliability: added a left-side refresh button to HTML preview and improved Annotate hints for uncommitted files, eliminated first-frame flashes in live Markdown and file views, and fixed bot detail form sync, scrollbars, terminal reconnects, skill selection, list follow-scroll, and Git keyboard navigation.

## 0.1.95

- 修复远程桌面屏幕保护穿透截图并支持手机端保护标识与快捷开关：Mac 开启隐私屏保遮蔽时远端仍可正常捕捉桌面画面，手机端状态胶囊同步展示保护标识并支持一键开启与确认关闭。
- 配合手机端 `0.1.66` 推出终端单手微交互套装：支持光标行热区防误弹键盘与发送后 15 秒自动收起、方案 2 智能焦点伴生底栏、光标行尾自适应 `Enter ↵`/`Esc ⎋` 胶囊、右侧小幽灵双模手柄（短按 5 项专属轨 / 长按 7 键上下文弧环）以及集成套餐额度的 `ContextMeter` 面板。
- 修复 OpenCode 插件模板内中文注释导致的多语言守卫测试问题。

### English

- Fixed remote desktop capture passthrough while the privacy screensaver shield is active, and added a mobile shield status badge with one-tap enable and confirmed disable.
- Paired with mobile `0.1.66` to ship the one-hand terminal micro-UX suite: cursor-row hotzone anti-mistap keyboard guard with 15s post-send auto-hide, Scheme 2 focus-companion bottom dock, adaptive inline `Enter ↵` / `Esc ⎋` pill, dual-mode right-edge Ghost handle (5-item action rail on tap / 7-key contextual radial ring on hold), and an upgraded `ContextMeter` sheet with plan quota bars.
- Fixed Chinese comments in the OpenCode plugin template to keep localization guard tests passing.

## 0.1.94

- 新增桌面端 PTY 终端与结构化卡片流一键双面翻转（`⇧⌘J`）：统一历史会话与实时卡片流的极简阅读样式，将翻转入口置于右侧会话胶囊，切换时不中断底层 PTY 进程。
- 新增 Agent Turn 级隐式 Git 快照与一键撤回/重做：常驻进程自动记录每轮文件变更快照并补齐 `posse terminal snapshots/undo/redo` CLI 子命令，同时修复临时索引 racy-git 漏检与并发安全问题。
- 桌面端内置 Geist 与 Geist Mono 字体并调优小尺寸图标线宽：仅在窗口启动时按需注册（常驻进程零内存开销），外观设置支持一键切回系统默认字体；14–16px 侧栏与工具栏图标线宽调优至 `1.7` 并补齐筛选按钮激活填充态。
- 新增侧栏本地监听端口胶囊监控、Agent 单轮实时耗时与编辑器文件自动保存：侧栏自动显示项目本地监听端口（支持一键打开、复制地址与终止进程）及本轮运行耗时；编辑器支持失焦与空闲静默安全写入，保留撤销历史并防磁盘冲突覆盖。

### English

- Added one-key dual-face flipping (`⇧⌘J`) between the desktop PTY terminal and a structured session card stream: unified minimal reading layout across history and live cards with a right-side session pill toggle, without interrupting the underlying PTY process.
- Added Agent turn-level implicit Git snapshots with one-click Undo/Redo: the daemon automatically captures per-turn workspace snapshots, exposes `posse terminal snapshots/undo/redo` CLI subcommands, and fixes temporary-index racy-git detection and concurrency issues.
- Bundled Geist and Geist Mono fonts on desktop and refined small icon stroke weights: fonts register on demand at window startup (zero daemon memory overhead) with a Settings → Appearance toggle to fall back to the system default; 14–16px sidebar and toolbar icons now use a `1.7` optical stroke with filled active filter icons.
- Added sidebar local listening port capsules, live per-turn Agent elapsed timers, and editor auto-save: projects surface active local dev ports (open in browser, copy URL, or kill process) alongside live turn timers; the editor supports safe silent saving on blur/idle while preserving undo history and preventing silent disk-conflict overwrites.

## 0.1.93

- 新增三端 Kitty 终端内联图片支持：桌面端、Daemon 快照与移动端完整打通 Kitty 图形协议与 `U+10EEEE` 虚拟放置（适配 Claude Code、Antigravity、Codex 终端内联图片与图表渲染），并在桌面「设置 → 终端」提供「终端内联图片」开关。
- 配合手机端 `0.1.65` 优化终端静态滑动流畅度：主屏支持亚行平滑滚动与越界回弹，备用屏合批滚轮并收敛惯性长尾，同时移除零连字收益的 `ShapedRun` 重绘开销。

### English

- Added cross-platform Kitty inline image support across desktop, daemon snapshots, and mobile: supports Kitty graphics and `U+10EEEE` virtual placements (used by Claude Code, Antigravity, and Codex for inline images and diagrams), along with an "Inline images" toggle under Settings → Terminal.
- Paired with mobile `0.1.65` terminal scrolling improvements: sub-cell smooth scrolling and overscroll bounce on the primary screen, batched wheel pacing and bounded fling inertia on the alternate screen, and removal of zero-ligature `ShapedRun` paragraph overhead.

## 0.1.92

- 新增 OpenCode Agent 全链路支持：打通终端启动、Hook 状态感知、多厂商模型与思考变体目录、会话历史索引与搜索、技能及项目级 MCP 扫描，并同步补齐桌面端与移动端界面；修复长会话增量同步越界、缓存锁保护、详情删除文案及技能工具 `id` 参数解析问题。
- 接入精简 LobeHub AI 厂商标并升级主 Agent 图标：双端内置 16 枚常用 AI 厂商标，桌面与手机端模型选择器按模型家族与提供商自动匹配彩色/单色图标（支持浅/深色主题与选中态自适应）；将 Codex 主色块升级为官方紫蓝渐变终端花瓣彩标，将 OpenCode 主色块更新为极简方框标。
- 修复桌面端界面细节并优化发布链路：修复滚动恢复闪条、隐藏会话顶栏滚动条、收敛多处局部信号刷新，修复技能执行弹窗内层宽度右溢；发布链路升级为桌面、无头服务端与官方插件全并发构建，支持无改动清单复用与 R2 S3 直传。

### English

- Added end-to-end OpenCode agent support: integrates terminal launch, hook status tracking, multi-provider model and variant catalogs, session history indexing and search, skills, and project-level MCP scanning across desktop and mobile; fixed incremental sync bounds for long sessions, cache lock protection, delete copy, and skill tool `id` parameter parsing.
- Added curated LobeHub AI brand icons and updated primary agent tiles: bundled 16 P0 AI brand icons across desktop and mobile so model pickers automatically display color or theme-adaptive monochrome provider icons; upgraded the Codex tile to the official blue-violet gradient emblem and updated the OpenCode tile to the minimal frame mark.
- Fixed desktop UI glitches and sped up releases: eliminated scroll-restore scrollbar flashes, hid the session header scrollbar, narrowed local reactive refreshes, and fixed right-edge overflow in the skill execution modal; parallelized desktop, headless server, and official plugin release lanes with unchanged-artifact reuse and direct R2 S3 uploads.

## 0.1.91

- 升级内置设备插件（`posse.ios` 0.2.3、`posse.android` 0.2.1）：iOS USB 真机新增纯 Go `ConditionInducer` 内核级弱网模拟，优化模拟器输入、置前、手势反馈与诊断体验，修复真机 CoreMediaIO 开关 FourCC 与隐私 UUID 匹配及 Apple Silicon 连续 Vision OCR 报错；补齐模拟 AI 光标、息屏唤醒、录屏叠录、安卓 CLI 能力，并修复安卓开始录屏误弹截图卡片的问题。
- 新增个人飞书分身模式并调整机器人弹窗布局：支持个人飞书分身、指定联系人私聊、口吻门禁与权限隔离；群与私聊分身编辑改为居中模态弹窗并补齐进退场动画，修复删除确认弹窗重建时重复弹出及弹窗切连接状态残留。
- 升级桌面端界面图标与稳定性：升级内置 `mygo` 至 `v1.0.0-beta.14`，修复文本输入、代码编辑器与实时 Markdown 回归，以及关闭远程桌面次级窗口触发整机退出的越界 panic；接入 Kubai Icons（MyGo v1 适配并内置动画中间帧自动回收），升级左侧窄导航轨（悬停提亮、点击播放单次动效）、设置页侧栏与空状态大图标，统一空状态卡片尺寸消除切换抖动，并精简双端冗余文案。

### English

- Upgraded built-in device plugins (`posse.ios` 0.2.3, `posse.android` 0.2.1): added pure-Go `ConditionInducer` kernel-level network throttling for USB physical iPhones, improved iOS Simulator input, focus, gesture feedback, and diagnostics, fixed CoreMediaIO toggle FourCC / privacy UUID matching and Apple Silicon Vision OCR errors; refined simulated AI cursor, screen-off wake, recording overlays, Android CLI capabilities, and fixed a spurious screenshot toast when starting Android recording.
- Added personal Feishu persona mode and updated Bots modals: supports personal Feishu personas, allowlisted direct-message contacts, tone guards, and permission isolation; moved group and direct-message persona editors into centered modals with enter/exit transitions, and fixed duplicate delete confirmations and stale connection state on modal switches.
- Upgraded desktop icons and stability: updated vendored `mygo` to `v1.0.0-beta.14`, fixed text input, code editor, and live Markdown regressions plus an out-of-bounds panic when closing remote desktop windows that crashed the entire app; integrated Kubai Icons (adapted for MyGo v1 with automatic transient-frame pruning) across the left navigation rail (brighten on hover, one-shot click motion), Settings sidebar, and empty states, unified empty-state card dimensions to prevent switch jitter, and trimmed redundant UI copy across desktop and mobile.

## 0.1.90

- 升级内置 iOS 插件（`posse.ios` 0.2.0）并支持模拟器与 USB 物理真机全链路研发调试：模拟器对齐右侧快捷工具栏、磁吸外挂窗、本地 `.mov` 录屏、拖媒体进相册、一键打开沙盒、实时日志与测试环境面板（深浅色、状态栏、定位、Face ID、隐私权限、抓包根证书）；USB 真机支持 L1 免签名即插即看 60fps 画面、48kHz 音频、录屏、`.ipa`/`.app` 装包、启停、实时 `syslog`、崩溃日志与开发包沙盒导出，并内嵌自研 Swift `PosseIOSRunner` 提供 L2 画布手势点控、统一 `posse ios` Agent CLI 与 Xcode/钥匙串双源前置体检引导（`runner doctor` / `runner init`）。
- 新增纯 Go 原生远程桌面与免 SSH QUIC 直连：支持主机端 4K120 硬件编码、HiDPI 虚拟显示器、零延迟本地光标、Opus 系统音频、双向剪贴板防环、钥匙串记住密码与浮层权限/解锁引导，支持离线主机直接打开、跨机原生文件双向拖拽（含远端窗口边缘拖出本机与通知条一键访达显示、静止文字清晰度收敛与后台拥塞退让），以及免 SSH 多流 QUIC 直连、局域网自动发现、跨网段中继 WoL 与内置 Tailscale 代理桥。
- 完善官方插件更新与日常工作流体验：官方插件支持检查更新、一键更新与构建版本同步，移除设备操控审批弹窗并统一采用磁吸外挂设备窗；定时任务新增复用上次会话开关与自动轮换，接入 Grok 2.x hooks；补齐局部刷脏隔离边界与后台文件/仓库轮询定时续链，并在分支列表隐藏远端已删除且未检出的本地分支。

### English

- Upgraded the built-in iOS plugin (`posse.ios` 0.2.0) for end-to-end iOS Simulator and USB physical iPhone development: Simulators now feature the right-side quick toolbar, snapped companion window, local `.mov` recording, media drag-and-drop to Photos, one-click sandbox container opening, live logs, and a Test Environment panel (appearance, clean status bar, GPS, Face ID, privacy reset, HTTPS root CA); USB physical iPhones support zero-signing L1 60fps mirroring, 48kHz audio, recording, `.ipa`/`.app` install, app launch/stop, live USB syslog, crash logs, and dev container export, plus an embedded self-developed Swift `PosseIOSRunner` for L2 touch control, unified `posse ios` Agent CLI, and Xcode/Keychain preflight onboarding (`runner doctor` / `runner init`).
- Added native pure-Go Remote Desk and SSH-free QUIC direct connections: delivers 4K120 host encoding, HiDPI virtual displays, zero-latency local cursor rendering, Opus system audio, loop-free bidirectional clipboard sync, Keychain password memory, floating permission/unlock overlays, offline host launch, bidirectional cross-machine native file drag-and-drop (including drag-out from remote window edges with Reveal in Finder, still-text clarity convergence, and congestion pacing), plus multi-stream QUIC direct connect, LAN discovery, cross-subnet relayed WoL, and a built-in Tailscale proxy bridge.
- Improved official plugin updates and desktop workflow reliability: added official plugin update checks, one-click updates, and build version sync; removed device-control approval prompts in favor of snapped companion windows; added session reuse and auto-rotation to Schedules; added Grok 2.x hooks; tightened reactive dirty-isolation and background file/repo polling chains, and hid un-checked-out local branches already deleted on the remote.

## 0.1.89

- 重构 Android 真机插件（`posse.android` 0.2.0）并新增弱网模拟与右侧快捷栏：投屏界面新增右侧快捷工具栏（电源、旋转、贴合窗口、息屏控屏、通知栏、音量与声音路由、剪贴板双向同步、触点反馈、设备重启等），内置 HTTP/HTTPS 弱网模拟（预设挡位、可选上游代理串联，关闭时自动恢复），支持局域网无线调试发现、拖拽导入相册/下载/安装 APK、文件管理与应用清理/卸载，以及全局与单设备独立画质预设。
- 修复实时 Markdown 编辑卡顿与同类响应式视图抖动：隔离实时 Markdown 编辑器与滚动容器的状态订阅（`ScrollState.PeekY`、`TextLines.Live`、`Dynamic` 保活），消除编辑长文档并滚动时 ~10Hz 布局振荡、闪跳与滚轮卡滞，同时同步隔离预览板、Diff 视图、文档内查找栏与远程落地页的响应式重绘。
- 新增 `.jsonl` / `.ndjson`（JSON Lines）双端语法高亮与文件图标支持：桌面端与移动端为 `.jsonl` / `.ndjson` 提供独立按行高亮及 Markdown `jsonl`/`ndjson` 围栏代码块支持，单行未闭合引号、行尾反斜杠或孤立 `/*` 均不会跨行污染后续记录，文件树同步显示数据文件图标。

### English

- Refactored the Android device plugin (`posse.android` 0.2.0) with network throttling and a right-side control bar: added quick controls for power, rotation, fit-to-window, screen-off control, notification shade, audio/volume routing, bidirectional clipboard sync, touch feedback, and reboot; introduced HTTP/HTTPS network throttling with presets, optional upstream proxy chaining, and automatic restore on close; added LAN wireless debugging discovery, drag-and-drop photo/download/APK transfer, file and app management, and global/per-device stream presets.
- Fixed live Markdown editor lag and similar retained-mode reactive jitter: isolated scroll and layout subscriptions (`ScrollState.PeekY`, `TextLines.Live`, focus-preserving `Dynamic`) to eliminate ~10Hz scroll/wrap oscillation and wheel stutter in long Markdown documents, and applied matching reactive isolation to the preview board, Diff view, document find bar, and remote landing card.
- Added `.jsonl` / `.ndjson` (JSON Lines) syntax highlighting and file icons across desktop and mobile: added per-line JSONL highlighting and `jsonl`/`ndjson` Markdown fenced code block support so unterminated quotes, trailing backslashes, or stray `/*` on one line never bleed into subsequent records, and assigned the data file icon in file trees.

## 0.1.88

- 推送提交弹窗、Git 日志与分支比较统一支持 WebStorm 式多提交多选与合并查看：支持 `⌘` 点选加减、`⇧` 区间多选、`⇧+↑/↓` 键盘扩展与收缩选区；推送弹窗支持点击顶部分支行或 `⌘A` 一键全选全部待推送提交，右侧实时聚合全部选中提交的净改动文件（含重命名与增删抵消）并直接打开跨提交合并 Diff，刷新或部分提交合入时自动收敛选区。
- 全面消除弹窗 Tab 切换与输入区重绘抖动：为全局快速检索、主题选择器、插件管理、SSH 主机、定时任务、新建工作区、讨论/成员编辑及项目图标等弹窗引入顶锚定（`anchoredDialog`）与持久化信号分段条（`segmentedSig`），切 Tab、实时预览深浅色主题、切换分支表单与 6 套 Winkfold 头像风格时顶部坐标零漂移、搜索框焦点不断，小窗 18pt 字号下滚动区自动收缩不裁切底栏；同步隔离讨论页终端与输入区响应槽并消除编辑器/侧栏重绘抖动。
- 修复顶栏按钮重叠与加载动画配色：将文件栏与左侧栏滑移动画源接入顶栏按钮留位与 `barInset()` 动态绑定，彻底解决「Git 放顶栏」模式下收起文件栏后 Git 日志图标与悬浮文件栏开关重叠、以及收起侧栏后左侧避让滞后的问题；修复 `posseLoader` / `hexSpinner` 直接对主题令牌色混色导致六边形加载动画变黑变灰的问题。

### English

- Unified WebStorm-style multi-commit selection and combined file diffs across the Push Commits dialog, Git Log, and Branch Compare: supports `⌘`-click toggle, `⇧`-click range selection, and `⇧+↑/↓` keyboard range expansion/contraction; the Push dialog also supports clicking the top branch header or pressing `⌘A` to select all outgoing commits, aggregating net file changes (including rename chains and add/delete cancellations) and opening combined diffs directly in place while reconciling selections cleanly on refresh.
- Eliminated modal tab-switching and composer jitter across desktop dialogs: introduced top-anchored dialogs (`anchoredDialog`) and signal-backed segmented controls (`segmentedSig`) for Search Everywhere, Theme Picker, Plugin Settings, SSH Host, Schedule, New Workspace, Discussion/Member, and Project Icon dialogs so switching tabs, live-previewing themes, toggling conditional form sections, and switching Winkfold avatar packs keep zero vertical drift and preserve search focus while shrinking cleanly inside compact 18pt windows; also isolated Discussion terminal and composer reactive slots to prevent input/editor repaint jitter.
- Fixed top-bar icon overlap and loader tinting: bound tab-bar button reserve and `barInset()` reactively to the files-panel and sidebar slide animations, preventing the Git Log icon from overlapping the floating files-panel toggle after closing the panel (and eliminating stale left-inset lag on sidebar collapse) when Git controls are in the tab bar; resolved palette color tokens before alpha/mix operations in `posseLoader` and `hexSpinner` so loading hexagons retain theme accent colors.

## 0.1.87

- 修复 `posse-rename` 改名后侧边历史迟迟不同步的问题：改名成功时立即直写历史索引与标题全文表并推进 `HistoryGen`，右侧历史面板打开时同步开启目录监视，同时补齐 Antigravity 标注文件（`annotations/*.pbtxt`）、Codex `session_index.jsonl` 与 Claude 待交标题的实时覆盖，改名约 1 秒内即可同步到侧边历史与搜索结果。
- 修复多项 `mygo` 1.0 升级后的桌面端交互回归：合并分栏焦点标签底线（`tabMark`）与拖拽落点绘制避免互盖，修复新建工作区、讨论/成员编辑、定时任务、SSH 主机及角色多选等弹窗在后台刷新时抢焦点或跳回顶部的问题，同步补齐推送提交、历史恢复、定义跳转、技能变更、诊断日志等滚动区的状态持久化。
- 优化多行输入框、定时任务弹窗与图片悬停预览体验：修复多行输入框与长面板滚动条紧贴文本的问题，定时任务飞书直推目标改为下拉选择以防窄窗溢出，修复单工作区项目点击收起失效与拖拽按住保活冲突，并统一终端与图片面板的静图悬停预览按 2 倍高清边长上限等比解码与缩放。

### English

- Fixed delayed sidebar history updates after `posse-rename`: renaming a session now updates `history.db` and its title FTS index immediately and advances `HistoryGen`, enables directory watching while the right-side History panel is open, and adds support for Antigravity `annotations/*.pbtxt`, Codex `session_index.jsonl`, and live overlay for pending Claude titles so sidebar history and search reflect new titles within ~1s.
- Fixed multiple desktop regressions from the `mygo` 1.0 upgrade: combined split-pane focused tab underlines (`tabMark`) with drag drop-mark rendering so they no longer overwrite each other, prevented background refreshes from stealing focus or resetting scroll in New Workspace, Discussion/Member, Schedule, SSH Host, and Role Multi-Picker dialogs, and persisted scroll state across Push, History Resume, Definition, Skill Change, and Trace dialogs.
- Refined multiline textareas, Schedule dialog layout, and hover image previews: fixed scrollbar-text overlap in multiline inputs and long panels, replaced overflowing Schedule Feishu target chips with a dropdown selector, fixed single-workspace project collapse clicks and drag-hold callback overwrites, and unified static hover image previews across terminals and the Images panel to decode and scale proportionally within a 2× retina dimension cap.

## 0.1.86

- 修复侧栏折叠过渡跳动并补齐同类重建动画保活：缓存折叠区域自然高度并将分组顶距移入折叠体内部，消除「草稿 / 机器人 / 项目」收起首帧闪塌回弹与尾帧 2pt 跳变；同步为技能详情页右侧文件栏保活滑移动画与容器宽度、为网页手机预览缓存舞台尺寸避免重建首帧闪回 100%，并将 Git 改动面板及回滚弹窗的目录折叠箭头迁至保活旋转过渡。
- 修复高图在多处视图中的原始像素高度泄漏：为终端链接悬停预览、右侧图片面板缩略图与悬停大图显式传入等比缩放高度，并为 Markdown 预览图片补充 `Height(Auto)` 以使 `AspectRatio` 生效，解决竖屏长图撑出视口或留出大片空白的问题。

### English

- Fixed sidebar collapse jump glitches and preserved animations across reactive rebuilds: cached natural collapsible heights and moved group top spacing inside the clipped body to eliminate the first-frame collapse-to-zero bounce and final 2pt gap jump in Drafts, Bots, and Projects; also preserved slide animation and container width for the Skills file panel, cached stage size in mobile web preview to prevent 100% scale flashes on rebuild, and migrated Git changes and rollback directory chevrons to retained rotation transitions.
- Fixed raw bitmap height leaks for tall images across views: passed explicit aspect-fitted heights for terminal hover previews as well as right-side Images panel thumbnails and hover previews, and added `Height(Auto)` to Markdown preview images so `AspectRatio` takes effect without overflowing the viewport or leaving blank space.

## 0.1.85

- 新增底栏套餐用量简洁模式：隐藏各窗口短标签并改为紧凑双数比例（如 `13/9%`），悬停仍可查看完整窗口明细，并在用量浮层顶栏与设置页「Agent › 套餐用量」提供同步开关。
- 修复多项桌面端交互与渲染异常：为独立设置窗口、机器人窗口、用量/内存浮层、主题编辑器及各主区长页持久化滚动位置，消除升级或后台刷新时自动跳回顶部的问题；改用引擎局部指针查询并在点击瞬间同步采样坐标，修复终端链接卡片跑偏左上角与会话内图片悬停不显示预览的问题；恢复底部 Git 日志面板滑入滑出、侧栏折叠与箭头旋转过渡动画，同步修复无固定宽度输入框塌缩、浮层重建闪透明、空白区光标穿透与分栏拖线权重不同步。
- 优化机器人侧栏与飞书群聊协同：统一侧栏机器人数量样式与单行排版并优先展示飞书群名称；补齐免 `@` 白名单外部机器人进度卡并禁止飞书消息排队合并，同时禁止测试进程自举拉起常驻进程。

### English

- Added Compact Status Bar mode for Plan Usage: hides window short labels to show compact dual ratios (e.g. `13/9%`) with full details on hover, controlled by synchronized toggles in the Plan Usage popover header and Settings → Agent → Plan Usage.
- Fixed multiple desktop interaction and rendering issues: persisted scroll state across retained-mode rebuilds in the standalone Settings and Bots windows, Plan Usage/Memory popovers, Theme Editor, and main panels so updates and background refreshes no longer jump pages back to the top; switched to engine local pointer lookup with synchronous click sampling to fix top-left link card offsets and missing image hover previews in terminals; restored slide transitions for the bottom Git log panel as well as sidebar collapse and chevron rotation animations, and fixed collapsed un-sized inputs, popover transparency flashes, blank-area cursor bleed, and split-divider weight sync.
- Refined Bots sidebar layout and Feishu group collaboration: unified bot count styling and single-line chat rows while prioritizing Feishu group names; added progress cards for allowlisted external bots in no-@ groups, disabled Feishu message queue coalescing, and prevented test processes from auto-spawning the daemon.

## 0.1.84

- 修复升级 `mygo` 1.0 保留式 UI 引擎后的多项交互回归：消除侧栏悬停高亮与光标闪烁，修复未布局浮层误触发外部点击导致「+」启动菜单、Codex 模型配置右栏及各处右键菜单闪退或吞点击的问题；为终端内容区右键菜单拆分独立信号，并在导航栏、侧栏、标签栏、文件栏（含虚拟列表行）、右侧面板与讨论页统一接入菜单保活；同步修复草稿分组折叠回弹、讨论页图片缩略图解码、移动端网页缩放、Web 开发者抽屉限幅、标签栏自动滚动与定时器卸载泄漏。
- 全面优化桌面端交互流畅度与高频刷新性能：侧栏与右侧浮层面板（用量 / 速查 / 图片）开关动画改走合成层零重建并恢复滑移期终端 `SetResizeDeferred` 实时同步；6 处面板与分栏拖动把手改用局部布局信号，代码编辑器连续敲字零整窗重建并支持分栏 Markdown 局部预览同步；空闲 Git/文件轮询、Web 导航同步与插件视频流后续帧静默免刷脏；讨论流式正文、文件栏与底栏（套餐用量 / 防休眠 / 内存）改结构指纹与原地响应式刷新，显著降低 CPU 占用与内存分配。

### English

- Fixed post-upgrade interaction regressions from the `mygo` 1.0 retained-mode UI engine: eliminated sidebar hover and cursor flicker, fixed clicks on unlaid popovers misfiring outside-press dismissal (resolving dropped clicks and sudden closes on the `+` launch menu, Codex model drawer, and context menus), isolated terminal context menus onto a dedicated signal, and added menu-hold protection across navigation, sidebar, tab strip, files panel (including virtual list rows), right overlays, and discussions; also fixed scratch disclosure collapse persistence, discussion image thumbnail decoding, mobile web preview scaling, web dev drawer clamping, tab-strip auto-reveal, and timer cleanups on unmount.
- Significantly improved desktop UI responsiveness and high-frequency update performance: moved sidebar and right-panel (Usage / Cheat / Images) slide animations to zero-rebuild compositor layers with live terminal `SetResizeDeferred` sync, switched all 6 panel/split resize grips to local layout signals, eliminated full-window rebuilds while typing in the code editor (keeping split Markdown previews synced locally), silenced no-op background Git/file/web/plugin polls, and refactored discussion streaming, files panel, and status bar (plan usage / awake / memory) to structural fingerprinting and in-place reactive updates for drastically lower CPU usage and allocations.

## 0.1.83

- 升级内置图形框架 `mygo` 至 1.0 保留式 UI 引擎并完成全仓桌面视图重构与高频信号拆分：显著降低轮询与窗口切换重绘开销，恢复系统深浅色无缝切换，同步裁剪冗余死代码并修复主题残色、空工作区裁剪、定时任务表单与多窗口并发竞态等问题。
- 补齐机器人与飞书跨端协作闭环：原生单机器人模式支持飞书卡片 2.0 富组件结果卡与底部快捷操作按钮；新增桌面/手机/飞书三端原子权限审批同步（含本会话允许同类命令）、外部第三方卡片完整解析与安全外链展示、轮次交付物汇总（修改文件直达 Diff 与真实测试状态）、排队重排以及机器人会话级配置（忙时自动延后至下轮生效）。
- 修复手机端自定义草稿框向终端发送单行多字符文本时的括号粘贴写入，解决 Codex 吞回车变换行的问题；配合手机端 `0.1.63` 同步跨端权限审批卡、第三方卡片渲染、终端与草稿框点击顺滑切换焦点以及首页机器人卡片对齐与飞书群图标。

### English

- Upgraded the vendored `mygo` graphics framework to the 1.0 retained-mode UI engine and refactored all desktop views with fine-grained domain signals: reduced high-frequency polling and window-switch overhead, restored seamless system light/dark theme switching, trimmed dead code, and fixed theme residue, empty workspace clipping, schedule form layout, and multi-window races.
- Completed cross-device Bot and Feishu collaboration workflows: native single-bot mode now supports Feishu Card 2.0 rich result cards and quick follow-up action buttons; added atomic desktop/mobile/Feishu permission approval sync (including allow-for-session rules), full read-only external card parsing with safe URL gating, per-round deliverable summaries (changed files opening straight to Diff and verified test statuses), queue reordering, and per-chat bot runtime config with deferred apply while busy.
- Fixed single-line multi-character terminal sends from the mobile draft composer using bracketed paste so Codex submits instead of inserting a newline; pairs with mobile `0.1.63` for cross-device permission cards, external card rendering, seamless tap-to-switch focus between terminal and draft composer, and refined Home Bots alignment with inline Feishu group icons.

## 0.1.82

- 接入双端内置 Winkfold 矢量头像体系（6 套风格共 118 款离线 SVG）：覆盖机器人、个人资料/协作成员、SSH 远端电脑与普通项目图标，按各自 ID 确定性分配默认头像并完整保留已有自定义上传与文字/Emoji；桌面与手机端统一为点击预览展开与图标优先操作栏，并向旧版协作房主自动降级兼容。
- 统一桌面端机器人/讨论页与工作区右侧栏：改为全高单顶栏停靠抽屉（`会话 / 历史 / 文件 / 技能` 页签顺序、开关按钮位置与材质完全对齐），在「会话」页签补齐平铺式「基础」信息区（引擎/模型、权限档位、原地切换工作项目、飞书渠道、技能与边界）及消息计数，并隐藏成员静默态的「未启动 / 空闲」干扰文案。
- 优化机器人会话列表与手机端交互：机器人首个默认会话统一展示为「主聊天」并置顶第一行（其余未命名并行会话显示「新会话」），清理子行冗余的项目标签与重复发送人前缀；修复桌面端机器人列表选中时的边框与分区抖动；手机端修复机器人未读消息无法消除的游标竞态，延迟栏改为点击原地切换直连/中转并在 3 秒后自动恢复数值。

### English

- Added built-in Winkfold vector avatars across desktop and mobile (6 styles, 118 offline SVGs) for Bots, profiles/collaborators, SSH remote hosts, and project icons with deterministic ID-based defaults while preserving all existing custom uploads and text/emoji icons; unified desktop and mobile pickers onto clickable previews and icon-first action bars with backwards-compatible fallback for older collab hosts.
- Unified the Bot/Discussion right sidebar with the workspace Files panel: full-height single-header docked drawer (`Chat / History / Files / Skills` tab order, aligned toggle button and chrome), added a flat "Basic" inspector section (engine/model, permission badge, inline workspace switcher, Feishu channel, skills/boundaries) plus message count, and hid noisy "Not started / Idle" labels for standby members.
- Polished Bot chat lists and mobile interactions: display and pin each bot's first default session as "Main chat" (secondary untitled sessions as "New chat"), removed redundant workspace chips and repeated sender prefixes from sub-rows, eliminated desktop bot list border/partition selection jitter, fixed the mobile bot unread cursor race, and switched mobile latency route display to tap-to-toggle with 3-second auto-revert.

## 0.1.81

- 修复 Antigravity 机器人冷启动与 `--resume` 懒恢复误判中断：本轮尚未开启前收到的瞬态 OSC `blocked`（如登录态加载期闪过的 `Sign in required` 或首次目录信任提示）保留界面等待状态但不计入工作起点，避免约 4 秒后误判为「worker 未汇报就停止了」。
- 精简桌面端机器人侧栏与飞书结果卡展示：移除侧栏机器人区冗余的「正在活跃 (N)」微标题，并将飞书结果卡中的系统失败与中断原因自动翻译为中文。

### English

- Fixed false interrupts on Antigravity bot cold start and lazy `--resume`: pre-turn OSC `blocked` states (such as transient `Sign in required` checks during auth initialization or initial folder trust prompts) still surface as waiting in the UI without marking the round as busy, preventing false "worker stopped without reporting" interrupts ~4s after launch.
- Refined the Bots sidebar and Feishu result cards: removed the redundant "Active (N)" micro-header from the desktop Bots sidebar and localized single-line system failure/interrupt reasons on Feishu result cards.

## 0.1.80

- 重构机器人侧栏与会话顶栏交互：超过 3 个机器人时自动切分上方活跃区与底部叠放头像折叠抽屉（展开 2 列紧凑卡片）；机器人会话顶栏自动并排挂载存活的 Agent 终端标签并移除冗余分屏，同步优化顶栏垂直居中与间距；讨论输入框改为回车发送、`Shift+Enter` 换行；项目侧栏与手机端工作区列表统一隐藏未固定的机器人后台终端。
- 升级用量展示与配对协议：支持 Grok 双分池用量展示，移除桌面端、手机端与 CLI 的套餐内金额显示；手机配对二维码统一改为 `posse://pair?code=…`（手机端同时向后兼容旧 `orca://`），配合手机端 `0.1.61` 同步机器人并行会话、折叠抽屉、流式草稿与首页关联会话树形展示。
- 修复 Antigravity 稳定性问题：修复向机器人终端注入提示词后工作态被冷启动门控吞掉、冷启动误判中断、后台等待卡住定稿及无边沿回复无法自动定稿等问题。

### English

- Redesigned the Bots sidebar and chat header: automatically splits more than 3 bots into an active top section and a collapsible stacked-avatar drawer (expanding into a 2-column compact card grid); auto-attaches the live Agent terminal tab alongside the chat in the top bar, removes the redundant split view, and refines top-bar alignment and padding; switches the discussion composer to Enter to send (`Shift+Enter` for newline); hides unpinned bot background worker terminals from both desktop project tabs and mobile workspace lists.
- Updated Plan Usage and pairing links: added dual-pool usage display for Grok and removed in-plan dollar amounts across desktop, mobile, and CLI; migrated pairing QR URLs to `posse://pair?code=…` (keeping backward compatibility for legacy `orca://`), pairing with mobile `0.1.61` for parallel bot chats, standby drawer, live streaming drafts, and linked session trees.
- Improved Antigravity stability: fixed injected prompts having their working state swallowed by cold-start gating, false cold-start interrupts, stuck background-wait finalization, and missing turn-completion edges.

## 0.1.79

- 升级机器人为多条并行会话树与原生流式对话模式：每个机器人支持创建多条独立并行会话并按会话指定或跨项目切换工作区；1:1 机器人会话与单机器人飞书会话改由原生交互式 PTY 直接驱动，支持实时流式草稿展示、回合自动定稿以及空闲 PTY 回收后 `--resume` 无感懒恢复，同时完整保留原有只读与路径权限沙盒及审批流。
- 升级机器人会话工作台体验：在会话内支持项目级「对话 / 终端 / 文件 / Diff」多标签与一键左右分屏对照，复用共享右侧栏（「会话 / 文件 / 历史 / 技能」四页签），并将操作收口至右键与「更多」菜单，移除项目侧栏重复的后台终端分组与消息悬停浮条。
- 增强飞书群分身并收口桌面端定时任务：飞书群分身支持增量近期上下文拉取、白名单免 `@` 触发与进度卡流式草稿展示；移除桌面端派发任务页与弹窗，将任务模块聚焦收口为定时任务。

### English

- Upgraded Bots to parallel chat trees with native streaming conversations: each bot now supports multiple parallel sessions with per-chat cross-project workspace selection; 1:1 bot chats and single-bot Feishu sessions run directly on interactive PTYs with live streaming drafts, automatic turn completion from native transcripts, and lazy `--resume` recovery after idle PTY reclamation while keeping all read-only/write-path sandboxes and approval flows intact.
- Upgraded the Bot Chat workspace: added in-chat project-style tabs (Chat, Terminal, File, and Diff) with side-by-side split view, reused the shared right sidebar (Chat / Files / History / Skills), folded duplicate top-bar and hover actions into menus, and removed redundant background worker groups from the project sidebar.
- Enhanced Feishu group bots and streamlined Schedules: added incremental recent-context fetching, allowlist no-@ triggers, and live progress-card drafts for Feishu group bots; removed the desktop dispatch task page and modal to focus the module cleanly on Schedules.

## 0.1.78

- 升级飞书免 `@` 群聊自主判断能力：多人免 `@` 群支持接收其他机器人发送的消息与互动卡片（如多维表格报障卡片），自动拉取渲染后的完整卡片正文并保留 `@` 信息，同时通过多重身份与自发卡片校验防自循环、禁止外部机器人触发斜杠命令。
- 新增免 `@` 群静默自主判断与按需发卡机制：未显式 `@` 机器人的群消息不再预先弹出进度卡，由机器人结合职责自主判断，无需回复时返回 `NO_REPLY` 全程静默零打扰；确认需要处理并开始实质工具调用时自动补发进度卡，完成后原地更新为最终结果。

### English

- Upgraded Feishu direct-mode (no-@) group handling: multi-user direct-mode groups can now receive messages and interactive cards from other bots (such as Base alert cards), automatically fetching readable card content while preserving `@mentions`, with multi-layer self-loop protection and command isolation.
- Added silent auto-triage with on-demand progress cards: unmentioned group messages no longer pre-post a progress card; the bot decides based on its role and replies `NO_REPLY` to stay completely silent when no response is needed, or automatically posts a progress card once substantive tool work begins and updates it in place with the final result.

## 0.1.77

- 升级「机器人（Bots）」体验并收口飞书应用：将飞书应用配置从设置迁入独立「机器人」管理窗，主侧栏聚焦机器人 1:1 直聊与飞书同事群会话并换用全新机器人图标；1:1 直聊与单机器人飞书会话支持免 `@` 直接发送与 `/new 换新` 重置上下文（保留 `SOUL.md` 与 `MEMORY.md`），自动将旧版角色数据平滑无损迁移至 `bots/` 与 `bot-policies.json` 并修复冷启加载重试问题，配合手机端 `0.1.60` 同步支持机器人直聊。
- 优化终端选区与复制体验：跨行复制自动去除公共前导缩进，按实际内容宽度收紧视觉高亮，并新增合并单行复制支持。
- 修复用量与远程控制细节并精简设置页：修复 Antigravity 切号串号与用量查询超时，远程桌面穿透态放行独立辅助窗口与完整应用菜单，并精简设置页文案与冗余说明行。

### English

- Upgraded Bots and consolidated Feishu Apps: moved Feishu app management out of Settings into the standalone Bots window, focused the main sidebar on 1:1 Bot direct chats and Feishu group sessions with a new robot icon, enabled direct messaging without `@` and `/new` session resets (preserving `SOUL.md` and `MEMORY.md`), seamlessly migrated legacy role data to `bots/` and `bot-policies.json` with cold-start retry recovery, and paired with mobile `0.1.60` for 1:1 Bot chats.
- Improved terminal text selection and copying: automatically trims shared leading indentation on multi-line copy, tightens selection highlights to actual text bounds, and adds single-line joined copy support.
- Fixed usage and remote-control edge cases while streamlining Settings: prevented Antigravity cross-account leakage and usage query timeouts, allowed standalone utility windows and full app menus during remote desktop passthrough, and trimmed redundant descriptions across Settings.

## 0.1.76

- 新增宿主机电量与外接电源状态采集（支持 macOS `pmset` 与 Linux `/sys/class/power_supply`，含 USB-C PD 供电识别与非阻塞缓存），随手机端协议接口下发，配合手机端 `0.1.59` 在会话顶栏与主机详情页实时显示电脑剩余电量与供电状态。
- 升级群聊详情与飞书联动体验：群聊详情融合飞书卡片 2.0 语义并支持内嵌权限审批，修复悬停抖动、消息流卡顿与终端中断未收口问题；飞书结果卡片新增一次性快捷后续操作按钮。
- 优化息屏遮罩、定时任务与图片预览：手机解锁系统锁屏后保持黑屏遮罩并重构设置分组；定时任务改为消费即已读并与工作区清理保护解耦；图片面板与终端悬停预览按 2 倍图限制显示尺寸。

### English

- Added host computer battery and external power monitoring (supporting macOS `pmset` and Linux `/sys/class/power_supply` including USB-C PD supplies, with non-blocking TTL caching) exposed over the mobile RPC protocol, pairing with mobile `0.1.59` to display live computer battery and power status in the session header and Host Details.
- Enhanced Group Chat and Feishu integration: brought Feishu Card 2.0 semantics and inline permission approvals into Group Chat details, fixed hover jitter, stream jank, and unclosed terminal interrupts, and added one-shot quick follow-up action buttons to Feishu result cards.
- Refined screensaver, schedules, and image previews: keep the black privacy veil active after unlocking the Mac from mobile and reorganized settings groups, decoupled schedule read-on-consume from workspace cleanup protection, and capped image panel and terminal hover previews at 2x scale.

## 0.1.75

- 升级套餐用量展示与防串号能力：浮窗与 CLI 展示各家当前登录账号邮箱，支持 Antigravity 切换 OAuth 账号时自动清空旧读数并刷新防串号；底部状态栏中 Codex 与 Claude 与 Antigravity 一致并排展示 5 小时与每周双窗口（避免短周期归零掩盖已满的周额度），并修复 Grok 免费套餐名重复显示为 `Free Free` 的问题。
- 加速手机端文件浏览服务端查询：`files.tree` 改用轻量 Git 状态读取（跳过冗余索引哈希计算）、多仓库并发状态查询及目录与 Git 并行执行，并将文件清单缓存提升至服务端跨连接复用，配合手机端 `0.1.58` 显著降低进入文件页与展开目录的等待时间。
- 修复终端与窗口稳定性问题：修复 App Nap 或系统休眠导致桌面控制权过期后永久只读的问题、修复切回窗口或关闭设备面板后终端丢失键盘焦点无法输入的问题、修复大段括号粘贴超时截断导致终端卡死的问题，并移除状态栏 Git 改动芯片末尾多余的省略号。

### English

- Enhanced Plan Usage display and account isolation: shows the active account email in the usage popover and CLI, clears stale Antigravity readings automatically on OAuth account switches to prevent cross-account leakage, displays both 5-hour and weekly windows side-by-side for Codex and Claude in the status bar (matching Antigravity so a reset 5-hour window never hides an exhausted weekly quota), and fixes duplicate `Free Free` labels for Grok free plans.
- Sped up mobile file browsing on the daemon: switched `files.tree` to lightweight Git status reads (skipping unnecessary index hashing), parallelized multi-repo status queries with directory and file-list reads, and promoted the file-list cache to server scope across reconnects, pairing with mobile `0.1.58` for faster file tree loading.
- Improved terminal and window reliability: prevented permanent read-only lockouts after App Nap or system sleep expires desktop control, fixed lost keyboard focus in terminals after switching back to the window or closing the device panel, fixed large bracketed pastes timing out and wedging terminal input, and removed the trailing ellipsis from the status bar Git changes chip.

## 0.1.74

- 升级角色管理为独立全局「角色与小队」窗口并统一全端轻量选角色控件：采用左列表右详情的 Master-Detail 直接编辑布局（与设置窗口统一的卡片风格及降噪 AI 生成条），支持 `$POSSE_HOME/roles/<id>/{SOUL.md, MEMORY.md}` 双文件档案、两段式 `SOUL.md` 模板、点击路径直达访达、`role.usage` 实时引用反查与硬引用删除阻断，以及「启动终端 ▾」「一键拉群 ▾」动作级工作区选择；飞书、派发任务、定时任务、群聊添加成员与接收人统一改用原地轻量选角色控件。
- 完善角色执行边界与经验沉淀闭环：补齐角色 `WritePaths` 可写范围硬拦截并将全局角色贯通派发任务与定时调度；新增 `/posse-learn` 技能与基于 `LOCAL_PEERPID` 的只读会话记忆追加鉴权；补齐 Grok 独立角色终端 `--rules` 注入及 Claude `/compact`、`/clear` 后角色档案自动重注入。
- 增强群聊协作与飞书接入：新增群聊空闲 Worker 自动回收、冷启暖机窗口与小队流水线自动接力；取消飞书群内话题截断并收口飞书 v3 角色与白名单边界。
- 支持自定义 Agent 排序并补齐全端图标：默认将 Antigravity 排在首位，支持在「设置 → Agent」上下拖动调整显示与默认优先顺序（实时同步至桌面端新建会话、任务、定时、角色、历史筛选及手机端），并为桌面与手机端剩余 6 处 Agent 选择和筛选入口补齐品牌图标。

### English

- Upgraded Role management into a standalone global Roles & Squads window and unified lightweight role pickers across the app: features a Master-Detail inline editor matching Settings card styling with a quiet inline AI generator, dual-file `$POSSE_HOME/roles/<id>/{SOUL.md, MEMORY.md}` profiles, a two-section `SOUL.md` starter template, click-on-path Finder reveal, live `role.usage` backlinks with deletion blocking, and action-level workspace menus (`Start Terminal ▾`, `Launch Group Chat ▾`); replaced heavy role modals/chip walls in Feishu, Dispatch Task, Schedules, and Group Chats with lightweight in-place pickers.
- Hardened role boundaries and lesson capture: enforced hard `WritePaths` write-scope checks and wired global roles through Tasks and Schedules; added `/posse-learn` with `LOCAL_PEERPID`-verified read-only self-append auth; added Grok `--rules` role profile injection for standalone terminals and automatic Claude role profile re-injection after `/compact` and `/clear`.
- Enhanced Group Chat and Feishu workflows: added automatic idle worker reclamation, cold-start warmup windows, and automatic Squad pipeline handoffs; removed Feishu group topic truncation and tightened v3 role/allowlist boundaries.
- Added customizable Agent ordering and completed Agent icons: put Antigravity first by default, added drag-to-reorder in Settings → Agent (persisted and synced live across desktop launchers, tasks, schedules, roles, history filters, and mobile), and added brand icons to the remaining 6 agent pickers and filters across desktop and mobile.

## 0.1.73

- 消除常驻进程锁序死锁并拆分 SQLite 只读连接池，补充退出与异常诊断兜底，提升高并发会话、群聊与定时任务下的稳定性。
- 手机端文件服务接口新增本机绝对路径与 `~` 路径只读支持（含目录列举、文本/图片预览与分段读取），配合手机端 `0.1.57` 实现工作区外文件与目录直接预览。

### English

- Eliminated daemon lock-ordering deadlocks, split SQLite read-only connection pooling, and added exit/diagnostic safeguards for higher stability under concurrent sessions, group chats, and scheduled tasks.
- Extended mobile file RPC endpoints to support read-only host absolute paths and `~` expansion (directory listing, text/image preview, and range reads), pairing with mobile `0.1.57` for outside-workspace file and folder previews.

## 0.1.72

- 将桌面端「手机」页迁入独立设置窗口，精简左侧模块导航栏，并在主窗口底部状态栏按需展示当前在线手机连接状态。
- 按 APCA 对比度优化各主题主按钮字色，统一禁用态中性样式，提升浅色与深色主题下的按钮可读性。
- 修复群聊领取角色任务时重入数据库导致的死锁问题。

### English

- Moved the desktop Mobile page into the standalone Settings window, streamlined the left module sidebar, and surfaced live mobile connection status in the main window status bar on demand.
- Tuned primary button foreground contrast using APCA across themes and unified neutral disabled states for better legibility in both light and dark themes.
- Fixed a database re-entrancy deadlock when claiming role tasks in group chats.

## 0.1.71

- 修复 SSH 远端终端内全屏 TUI（如 Codex CLI）的复制快捷键失效问题：当终端自身无原生选区且程序启用 Kitty 键盘协议时自动转发复制键，多桌面并发可写端在主动键鼠交互后的短窗口内放行程序 OSC 52 写剪贴板；针对远端 macOS 主机新增单次 RPC 剪贴板版本号增量回读，将远端程序直接写入 `NSPasteboard` 的新文本同步回本机剪贴板（不泄露既有剪贴板内容，旧版远端服务端自动降级直传按键）。
- 新增内置主题与主题导出能力：新增 Claude 与 Grok Bot 两套浅色/深色主题家族；外观设置页、主题右键菜单、主题编辑器与 `posse theme export` CLI 均支持导出主题配置，方便分享与备份。

### English

- Fixed the copy shortcut in fullscreen TUIs (such as Codex CLI) over remote SSH terminals: forwards the Kitty copy key when no native terminal selection exists and allows OSC 52 clipboard writes during a short active-interaction window on concurrent writable desktops; for remote macOS hosts, adds a single-RPC pasteboard `changeCount` delta sync so programs that write directly to remote `NSPasteboard` copy back to the local clipboard without exposing pre-existing clipboard data (with automatic fallback for older remote daemons).
- Added built-in themes and theme export: introduced Claude and Grok Bot light/dark theme families, and added theme export across Appearance settings, theme context menus, the Theme Editor, and the `posse theme export` CLI.

## 0.1.70

- 推出完整主题模式与可视化自定义主题编辑器：内置 8 套精选主题家族（Posse 默认、Merino、Tokyo Night、Catppuccin、Coastal Linen、Forest 与 2 套始终深色 Abyssal Trench、Cathode Amber），同步驱动窗口 UI、16 色终端与光标、代码编辑器/Diff 语法高亮、Markdown/Mermaid 及移动端终端光标；新增快捷颜色主题实时预览面板（`⇧⌘T`）、Ghostty/iTerm2/VS Code 主题导入、`posse theme` CLI 热切换、强调色覆盖（带对比度保护）、窗口液态/系统毛玻璃材质、窗格密度与非聚焦分栏压暗、可选 Claude Code CLI 主题安全联动，以及 22 色 + 内嵌 SV/色相/明度工作台的可视化主题编辑器与 Mayoi 风格选中徽标交互。
- 全面升级全局角色与协作小队体验：将角色管理与选择统一为可自由拉伸的独立弹框，支持自定义圆形头像（群聊与飞书同步展示）、以全局角色直启独立终端并展示实时关联状态；新增角色挂载技能、文件可写范围、只读主机白名单、受信脚本、仓库角色发现与一句话 AI 生成角色，并支持角色长期记忆（自动注入上下文）与小队模板一键拉群。
- 优化设置窗口与远端主机稳定性：打开设置默认进入「Posse 服务」并升级服务卡选中态与运行状态圆点，精简外观页顶栏动作按钮，移除旧版讨论页、旧角色看板及工作区内嵌群聊标签残留代码，并修复飞书子页前进返回历史栈；切走远端 SSH 主机时后台保活 3 分钟、重连自动恢复控制，并同步远端终端复制设置。

### English

- Introduced full Theme Mode and a Visual Theme Editor: ships with 8 curated theme families (Posse Default, Merino, Tokyo Night, Catppuccin, Coastal Linen, Forest, plus 2 always-dark themes Abyssal Trench and Cathode Amber) driving window UI, 16-color terminals and cursors, code editor/Diff syntax highlighting, Markdown/Mermaid, and mobile terminal cursors; added the quick live-preview theme switcher (`⇧⌘T`), Ghostty/iTerm2/VS Code theme import, `posse theme` CLI hot reload, contrast-safe accent color overrides, Liquid Glass and System Vibrancy window materials, pane density and inactive pane dimming, opt-in Claude Code CLI theme sync, a 22-color visual editor with an inline SV/Hue/Brightness workbench, and pop-in selection check badges.
- Upgraded global Roles and collaborative Teams: unified role management and selection into a resizable standalone modal with custom circular avatars (synced across group chats and Feishu) and direct role terminal launch with live linkage status; added role skill mounting, writable file scopes, read-only host allowlists, trusted scripts, repository role discovery, one-line AI role generation, persistent role memory injected into context, and one-click Team template group chats.
- Refined Settings and remote SSH stability: Settings now opens on Posse Service by default with a refined selected state and live status indicator, streamlined Appearance header actions, removed legacy Discussions/Roles boards and inline workspace group-chat tab remnants, and fixed Feishu subpage back/forward history; switching away from an SSH host now keeps it alive in the background for 3 minutes with automatic control recovery on reconnect and synced remote terminal copy settings.

## 0.1.69

- 重构桌面端「设置」为独立窗口：采用双栏布局、顶部「Posse 服务」状态入口、素雅单色分类导航、全局中英文搜索（`⌘F`）与 `< | >` 历史前进后退；表单升级为分组卡片结构，新增外观三联主题缩略图、L0 主题色板卡与紧凑排版步进条，平铺展示通知、防休眠与隐私屏保；多主机浏览远端时打开设置不切走主窗口工作区，再次点击侧栏设置图标可平滑收起。
- 对齐 Markdown 预览与实时编辑排版样式：统一预览与实时编辑的标题、列表、代码块、引用与段落视觉层级，补齐 Callout 渲染并优化行内输入体验。
- 升级内置 MyGo 引擎至 v0.11.1：完成框架同步并适配失焦窗口主题色、列表 Key 顺序与大文件 Diff 校验。

### English

- Redesigned desktop Settings as a standalone window: features a two-column layout, a top Posse Service status entry, monochrome category navigation, bilingual global search (`⌘F`), and `< | >` history navigation; reorganized preferences into grouped form cards with 3-mode appearance thumbnails, L0 theme color swatches, compact typography steppers, and flattened Notifications, Keep Awake, and Privacy Screen Saver cards; opening Settings never disturbs active remote host workspaces, and clicking the sidebar Settings button again toggles it cleanly.
- Aligned Markdown preview and Live Edit typography: unified heading, list, code block, blockquote, and paragraph styling across modes, added Callout support, and refined inline editing behavior.
- Upgraded embedded MyGo framework to v0.11.1: synced upstream updates and adapted unfocused window theme colors, list key ordering, and large-file Diff checks.

## 0.1.68

- 优化侧栏与停靠面板收放动效：左侧模块栏及右侧文件栏、群聊详情栏、技能文件栏统一改用物理弹簧连续收放，顶栏开关按钮与留白无缝联动，滑移期间冻结可见终端的 PTY 尺寸并在落定后一次性提交，彻底消除空洞占位、跳变与终端重排闪烁。
- 增强状态栏 Git 改动芯片与网页体验：状态栏改动芯片按新增、修改、删除与冲突分色展示；新增网页与本地 HTML 访问历史及空白页快捷筛选，并修复网页标签切换时 Metal 同步事务导致的卡顿。
- 升级点阵屏保、加载动效与历史性能：屏保点阵时钟新增秒变化动画、更新进度改用主题色点阵，双端小尺寸加载动画统一为六边形流光；优化会话历史索引查询、非阻塞首屏与顶栏进度布局，为横向标签栏左右溢出边缘增加柔和渐隐，并简化侧栏收起态群聊数量样式。

### English

- Upgraded sidebar and docked panel transitions: switched the left sidebar and right docked panels (Files, Group Chat details, and Skill files) to continuous spring animations with smooth titlebar button and inset coupling, deferring PTY resizes during motion to eliminate layout jumps and terminal reflow flicker.
- Improved Git status chip and built-in Web tabs: color-coded the status-bar Git changes chip by additions, modifications, deletions, and conflicts; added Web and local HTML visit history with blank-tab quick filtering, and fixed Metal transaction stalls when switching Web tabs.
- Refined screen saver, loading indicators, and history performance: added second-transition animations to the dot-matrix clock, switched update progress to accent dot-matrix indicators, and unified small loading animations across desktop and mobile as a hexagonal shimmer; sped up session history indexing with non-blocking first paint, added soft edge fades to overflowing tab strips, and simplified collapsed sidebar group-chat counts.

## 0.1.67

- 新增命令行工具一键安装、路径/深链接打开与外部文件临时预览：支持在桌面端一键安装 `posse` CLI，通过本地路径或深链接直接打开项目，并支持经命令行或直接拖入项目标签栏/临时预览顶栏打开外部文件临时预览。
- 新增 Antigravity 与 Claude Code「后台等待」状态：识别后台等待任务并在桌面端、手机端与热交接中统一保持和展示。
- 优化工作台、网页标签与群聊体验：持久化工作台侧栏折叠状态并为网页标签启用恢复时懒加载；优化侧栏群聊对齐与飞书角标展示，补齐收起态状态标识，并支持在群聊中直接创建 worktree。
- 调整飞书群聊回复策略并修复隐私屏保：飞书群聊默认直接引用回复在主聊天流，仅用户在飞书话题内发起的发言自动留在原话题；隐私屏保改用非激活面板以正确覆盖全屏空间，并补全切屏时的 `SCContentFilter` 排除重试。

### English

- Added one-click CLI installation, path/deep-link project opening, and external file temporary preview: install the `posse` command-line tool in one click, open projects via local paths or deep links, and preview external files via CLI or by dragging them directly onto the project tab bar or temporary preview header.
- Added Background Waiting status for Antigravity and Claude Code: detects background-waiting states and displays them consistently across desktop, mobile, and daemon handoffs.
- Improved Workspace, Web Tabs, and Group Chat experience: persisted Workspace sidebar collapse state and switched restored Web tabs to lazy loading; refined sidebar Group Chat alignment and Feishu badges, added collapsed status indicators, and added worktree creation inside Group Chats.
- Adjusted Feishu group reply behavior and fixed Privacy Screen Saver: Feishu group chats now reply directly in the main chat stream by default and stay in-thread only when triggered inside a Feishu thread; switched Privacy Screen Saver shields to non-activating panels to cover full-screen spaces and added retry handling for display-switch exclusion.

## 0.1.66

- 隐私屏保支持手机穿透看桌面与无抖动点阵时钟：Mac 开着隐私屏保（或手机观看中开启屏保）时，电脑端保持纯黑/点阵时钟遮罩，遮罩窗自动切入鼠标穿透并经 `SCContentFilter` 整屏排除，手机端不断流且可直接看到并操作底层真实桌面（保留 Posse 主窗口与菜单栏/Dock），断开后自动恢复拦截；屏保时钟升级为 5×7 LED 点阵风格（含秒，按整秒刷新，12 小时制保留本地化时段标签），固定双槽几何布局并仅在静默未唤醒时执行防烧屏微移，输入密码与报错零抖动。
- 新增定时任务调度与桌面端收件箱：支持在隔离工作区按计划运行 Agent 任务或无 Agent 纯脚本任务，配套 `posse schedule` CLI 与桌面端收件箱管理。
- 优化工作台与群聊界面体验：重构群聊独立单顶栏视图与成员头像叠放，统一窗口外框配色，并将侧栏标题调整为「工作台」、本机导航图标更换为电脑。

### English

- Added Remote Desktop passthrough for Privacy Screen Saver and a zero-jitter dot-matrix clock: when Privacy Screen Saver is active (or enabled mid-stream), the Mac display stays covered while shields switch to mouse pass-through and are excluded from ScreenCaptureKit whole-display capture, letting Posse Mobile view and control the real desktop seamlessly (including the main Posse window, menu bar, and Dock) and restoring interception on disconnect; upgraded the minimal clock to a 5×7 LED dot-matrix display with seconds (`HH:MM:SS`, localized AM/PM support) in a fixed-slot layout with burn-in drift paused during active unlock so password entry never jitters.
- Added scheduled task execution and desktop inbox: supports running scheduled Agent workflows or agent-free shell scripts in isolated workspaces, with `posse schedule` CLI and a desktop inbox view.
- Refined Workspace and Group Chat UI: redesigned Group Chat with a standalone single top bar and overlapping member avatars, unified window frame colors, renamed the sidebar header to Workspace, and switched the local host icon to a computer icon.

## 0.1.65

- 新增 macOS 全屏隐私屏保：配合防休眠（特别是「Posse 运行时，屏幕也亮」）在挂机或离开工位时用无边框全屏遮罩覆盖所有显示器，显存占用极低，不替代系统锁屏；支持「纯黑」与「极简时钟」（整分防烧屏微移）两种画面、底栏咖啡杯/顶部窗口菜单/随处搜索/全局快捷键（默认 `⌃⌥⌘L`）手动触发以及按空闲时长自动开启（手机看桌面时自动跳过，系统锁屏/休眠时自动收起）；支持快捷键与 Argon2id 本地密码两种轻量解锁方式，屏保期间自动隐藏菜单栏与 Dock、抑制通知横幅并拦截外部焦点抢占。
- 统一文档与群聊标签关闭返回链：将原仅限网页标签的关闭回切逻辑统一推广至普通文件、Markdown、HTML 预览、图片、视频、Git Diff、分支比较、历史会话及群聊标签，关闭时稳定回到来源会话并恢复焦点；同步补齐切离可见网页与本地 HTML 预览时的原生 WebView 失焦，以及打开文档与返回来源格时的休眠预览协同。

### English

- Added macOS full-screen Privacy Screen Saver: pairs with Keep Awake (especially “Keep Display On”) to cover every connected display with ultra-low-memory borderless shields while tasks keep running, without replacing macOS Lock Screen; supports Pure Black and Minimal Clock (with subtle minute-aligned burn-in drift) displays, manual activation via the status bar Keep Awake menu, Window menu, Search Everywhere, or a customizable global shortcut (default `⌃⌥⌘L`), and optional idle auto-start (paused while Remote Desktop is active and auto-dismissed on system lock/sleep); supports shortcut or Argon2id local password unlock while suppressing notification banners and external focus steals.
- Unified tab-close return navigation across documents and group chats: extended source-session return and focus restoration from web tabs to files, Markdown, HTML preview, images, videos, Git diffs, branch comparisons, history sessions, and group chat tabs; also aligned native WebView blur when leaving visible web/HTML tabs and parked-preview coordination.

## 0.1.64

- 新增全局角色库与工作区群聊升级：推出全局角色库、CLI 与桌面端「角色」管理页（替代原全局导航「讨论」），并将讨论升级为工作区侧栏「群聊」分组与主区域群聊标签页，支持按需入群、多引擎只读隔离、分屏多群聊独立草稿与后台终端折叠；飞书机器人与角色配置解耦并统一在触发话题内回复。
- 增强 Git 储藏与改动感知：储藏页支持 IDEA 风格点击展开改动文件树与右键操作；状态栏与标签栏新增 Git 改动文件数芯片及轻量后台轮询。
- 升级 Markdown 预览体验：预览模式代码块支持词法语法高亮；Markdown 文件默认进入只读预览模式并将「实时编辑」移至切换栏末尾；修复实时编辑与预览下的任务复选框绘制。
- 优化内置网页标签关闭回切与焦点管理：关闭当前网页标签时优先切回来源会话（终端、群聊或父标签）并恢复键盘焦点，兼容单栏、分栏、嵌套网页、批量关闭、休眠预览与 `⌘⇧[`/`⌘⇧]` 切换；分栏后台 `posse web open --reuse` 不再抢焦点格，点击侧栏会话同步交回终端焦点。
- 升级 Agent 与会话恢复：将 Cursor CLI 合并至统一 Grok Agent 并适配 Grok 2.x；移除 ZCode 集成并补齐兼容清理；恢复、原地重启与历史页续接会话保留原模型、思考深度与快速模式；未固定会话退出回 Shell 后恢复终端图标样式并保留原标题；系统通知展示会话标题。
- 优化手机看桌面通信与外接键盘协同：融合 QUIC 与视频流 RTT 提升延迟探活与断线收敛速度，配合手机端完善外接硬件键盘直通的锁屏隔离、连发与修饰键状态协同；同步修复技能同步校验与远端内存行运行态标记。

### English

- Introduced global Roles and upgraded Discussions to workspace Group Chats: added the global Role library, CLI, and desktop Roles page (replacing the top-level Discussions tile), moved group chats into a pinned workspace sidebar section with main-area tabs supporting on-demand role joining, multi-engine read-only isolation, per-pane split drafts, and folded background worker terminals; decoupled Feishu bot configuration from roles and unified replies inside triggering threads.
- Enhanced Git stash and change visibility: added IDEA-style expandable change trees and context menus on the Stash tab, plus a Git changed-file count chip in the status/tab bar with lightweight background polling.
- Upgraded Markdown preview: added lexical syntax highlighting for code blocks in preview mode, switched Markdown files to open in read-only preview by default with Live Edit moved last, and fixed task checkbox rendering.
- Improved built-in Web tab return and focus handling: closing an active web tab now returns to its source session (terminal, group chat, or parent tab) with keyboard focus restored across single-pane, split-pane, nested web tabs, batch close, parked previews, and `⌘⇧[`/`⌘⇧]` switching; background `posse web open --reuse` no longer steals split focus, and clicking a sidebar session reliably returns focus to its terminal.
- Updated Agent integrations and session restoration: merged Cursor CLI into the unified Grok agent with Grok 2.x support; removed ZCode integration with migration cleanup; preserved model, effort, and fast-mode settings across restart, resume, and history continuation; restored plain terminal icon styling while keeping titles after unpinned sessions exit back to shell; added session titles to Agent completion/waiting notifications.
- Improved Remote Desktop networking and hardware keyboard support: fused QUIC and video-stream RTT for faster probing and disconnect recovery, paired with lock-screen isolation, key repeat, and modifier synchronization for direct hardware keyboard input; also fixed skill sync validation and remote memory row running indicators.

## 0.1.63

- 新增通用插件系统并拆出官方设备插件：支持 L0 配色主题/技能、L1 单文件用户脚本与动态 CLI、L3 共享内存设备画布；原内置 Android 投屏操控迁出为独立官方插件 `posse.android`，新增 iOS 模拟器投屏与 Vision OCR 识屏操控插件 `posse.ios`（按需从 GitHub Releases 下载并校验 Ed25519 签名，主包体积缩减约 9 MB，未激活插件零常驻内存）；设置「插件」页支持「添加插件…」（本地文件夹/压缩包、GitHub/链接、创建模板）与「新建脚本…」。
- 升级内置网页标签体验：优化 WebView 滚动渲染性能、无桥隔离、加载进度显示与焦点归还，新增开发者抽屉、元素拾取与新建入口。
- 优化模型目录与界面一致性：模型目录支持本地持久化与过期先返减少转圈等待；统一飞书与讨论成员 Agent 模型选择组件与菜单悬停延迟；保留退出回 Shell 的会话图标与固定图钉角标；统一 Git 改动树/回滚弹窗目录行、拖拽插入线及主机详情页签高度。
- 修复 macOS 打开非 UTF-8 编码文本或 CSV 文件时，输入法与辅助功能回调因 `NSString` 返回 `nil` 或范围计算溢出导致的崩溃。

### English

- Introduced the Posse plugin system and extracted official device plugins: supports L0 themes/skills, L1 single-file user scripts and dynamic CLI commands, and L3 shared-memory device surfaces; moved Android mirroring and control into the standalone official `posse.android` plugin and added the `posse.ios` plugin for Xcode iOS Simulator mirroring, Vision OCR inspection, and automation (downloaded on demand from GitHub Releases with Ed25519 signature verification, shrinking the core app by ~9 MB with zero idle memory); Settings › Plugins adds "Add Plugin…" (local folder/archive, GitHub/URL, starter template) and "New Script…".
- Upgraded built-in Web tabs with smoother scrolling/rendering, bridge-free WebView isolation, loading progress, focus restoration, a developer drawer, element picking, and quick creation.
- Improved model catalog loading and UI polish: persisted model catalogs locally with stale-while-revalidate; unified Agent model pickers for Feishu and Discussions with smoother hover delays; preserved session icons and pin badges after exiting back to shell; aligned Git change tree/rollback rows, drag insertion indicators, and Host Details tab heights.
- Fixed a macOS crash when opening non-UTF-8 text or CSV files where invalid UTF-8 caused `NSString` to return `nil` or unsigned range clamping to overflow during IME and accessibility callbacks.

## 0.1.62

- SSH 远程主机升级为多桌面并发协作与单终端尺寸协商（`desktop.concurrent.v1`）：取消整机互斥接管，两台电脑可同时操作同一台主机上的不同项目与终端，各自按本机屏幕独立应用字体与字号；同时查看同一终端时仍可直接输入，并提供顶部提示条一键「适配此窗口」切换该终端尺寸主权；多端不同深浅主题不再互相覆盖抖动。
- 项目列表排序服务端化并跨端同步（`project.order.v1`）：侧栏拖拽排好的项目顺序存入常驻进程数据库，SSH 远端连接自动保持一致，旧版 `ui.json` 顺序首次升级自动迁移。
- 新增内置 Android 真机投屏与设备控制：内置 ADB 与 scrcpy-server，支持多机全局停靠窗口、USB 热插拔监听、无线配对、无 APK UI 树采集以及原生 CLI 按需授权控制。
- 文件编辑器支持 Markdown 实时预览编辑与三态切换（源码 / 实时编辑 / 预览），并支持在文件标签页内嵌预览视频。
- 内存浮窗与主机详情优化：进程明细悬停显示完整路径，浮窗滚动条贴边，支持在内存浮窗与会话标签上快速重启会话。
- 优化手机看桌面奇偶恢复、长期参考帧与输入延迟；为飞书分身终端的 Agent 图标左下角叠加官方飞书角标；异步缓存工作区 Git HEAD 避免外接盘阻塞轮询，修复数据拖放接管时的残留状态。

### English

- Upgraded SSH remote hosts to concurrent multi-desktop sessions with per-terminal size ownership (`desktop.concurrent.v1`): removed host-wide exclusive takeover so multiple Macs can operate different projects and terminals simultaneously with independent per-screen fonts and sizes; shared terminals stay writable with a top bar to click "Fit This Window" on demand, and differing light/dark themes no longer flap across clients.
- Persisted sidebar project ordering on the daemon (`project.order.v1`): drag-reordered project order now syncs across SSH clients, with one-time automatic migration from local `ui.json`.
- Added built-in Android device mirroring and control with bundled ADB and scrcpy-server: global docked multi-device window, hot-plug monitoring, wireless pairing, APK-free UI tree capture, and on-demand CLI authorization.
- Added live Markdown preview editing with three-state switching (Source / Live / Preview) and inline video preview in file tabs.
- Improved the Memory popover and Host Details: hover process rows for full paths, flush-right scrollbar, and quick session restart from both the Memory popover and session tabs.
- Improved Remote Desktop parity recovery, long-term reference frames, and input latency; added official Feishu badges to Feishu-clone agent icons; asynchronously cached workspace Git HEAD to avoid blocking polls on external drives; and fixed stale file-drop state during data drag handoff.

## 0.1.61

- 改版全局历史与项目历史体验：会话卡片采用定高三段布局，展示两行最新消息预览（短回复自动补前一条）、气泡消息数、模型与思考深度（支持 Claude/Codex/Cursor/Antigravity）以及左缘淡化的悬浮删除按钮；子会话默认收起，点子会话按钮或再次点击已选中的父卡片展开；项目右侧历史页签新增项目内搜索与按 Agent 筛选，单击卡片直接在当前工作区顶部标签栏以预览标签查看消息（双击常驻、恢复后自动关闭、右键可跳去历史页）。
- 休眠固定会话改为在工作区顶部标签栏预览历史记录并对齐历史详情布局；技能页分组支持展开收起，并改用顶栏技能名标签。
- 讨论与任务提问（`posse task ask`）支持多选与附言，桌面讨论页支持勾选多选并保留草稿，飞书卡片同步自适应排版。
- 套餐用量完善：Antigravity 通过状态栏同步套餐名称并在桌面与手机端展示；Cursor 底部状态栏与手机摘要优先显示自家模型池；桌面用量浮层滚动条贴齐右边缘，并支持长按拖动调整各家顺序、持久化记忆且与底栏同步。
- 修复 Antigravity 回合结束的 `Stop` hook 与兜底处理，解决计划待处理状态卡住及任务提醒丢失的问题。

### English

- Redesigned History and Project History: session cards now use a fixed-height three-part layout with a two-line message preview (showing the previous message when the last reply is short), compact message counts, model and reasoning effort across Claude/Codex/Cursor/Antigravity, and a floating fade-in delete button; nested sub-sessions start collapsed and toggle via the count button or by clicking the selected parent card again; the project History panel adds project-scoped search and agent filtering, and clicking a card opens its transcript in a preview tab at the top of the current workspace (double-click to pin, auto-closes on resume, right-click to open in History).
- Parked pinned sessions now preview their history in a workspace tab aligned with History details; Skills groups can be expanded and collapsed and use top-bar skill name pills.
- Discussions and `posse task ask` now support multi-select questions with notes, preserving drafts in the desktop discussion view and adapting Lark card layouts automatically.
- Plan Usage improvements: Antigravity now displays its subscription plan name from status line updates on desktop and mobile; Cursor summary indicators prioritize Cursor’s own model pool; the desktop usage popover aligns its scrollbar flush to the right edge and supports drag-to-reorder with persisted order shared with the status bar.
- Integrated Antigravity’s `Stop` hook with fallback recovery to fix stuck plan-approval waiting states and dropped task reminders.

## 0.1.60

- 技能和 MCP 现在从左栏切换。点技能看详情，展开右侧文件栏可在独立标签里阅读 Markdown、脚本和配置文件。目录树和正文链接打开同一文件时会复用标签，并保留阅读位置。
- 讨论页把标题、项目和成员数合并到顶栏。右侧详情栏可以拖宽，也可以直接搜索当前讨论，点结果跳到原消息。历史页新增同步按钮，可立即更新本机或已接管主机的会话索引并查看进度。
- 右键「草稿」或行尾加号可选默认模型，也可直接启动指定 Agent。历史恢复、工作区确认框和 Git 提示会显示草稿副工作区的名称。
- 修复 Cursor 在同一终端内切换会话后，工具事件把会话标题和恢复目标切回旧会话的问题。
- 已配对手机的多个连接会合并显示最新设备名和在线状态。生成手机配对票据时若切换中转，主机会在剩余时间内确认新中转地址。

### English

- Switch between Skills and MCP in the sidebar. Select a skill for its details, or open the file panel on the right to read Markdown, scripts and configuration files in tabs. The file tree and links in a document share the same tab for each file and preserve your reading position.
- Discussions now show the title, project and member count in the top bar. Resize the details panel or search the discussion there and select a result to jump to the message. The History sidebar has a sync button to update the session index on this Mac or a host you control and follow its progress.
- Right-click Drafts or its plus button to choose a default model or launch a specific agent. History restore, workspace confirmations and Git messages now show the names of additional Drafts workspaces.
- Fixed an issue where Cursor tool events could restore the previous session title and resume target after switching sessions in the same terminal.
- Multiple connections from a paired phone now appear together with its latest device name and online status. If the relay changes while a pairing ticket is being issued, the host checks the new relay within the time remaining.

## 0.1.59

- 整合聊天入口为工作区侧栏顶部的「草稿」置顶入口：精简全局导航栏，草稿会话直接归入工作区侧栏并支持固定、休眠、切换默认目录与快捷键新建（`⇧⌘N`），同步适配远端主机与手机端协议。
- 修复分栏快捷键搜索冲突：左侧对话/终端或代码编辑器与右侧 Markdown 预览、Annotate 并排分栏时，`⌘F`、`⌘G`、`⇧⌘G` 按当前焦点格生效，不再被右侧预览抢走，并支持 `Tab` 跨格跳转与关闭查找栏后归还焦点。
- 优化分栏分隔线拖拽手感：将拖拽热区置顶并对称扩展至 9pt 避免右侧遮挡，拖动时实时跟手调整各格宽度（松手才落盘 `ui.json`），消除拖影双线、越界回拉死区与拖完失焦问题，并防抖双击平分。

### English

- Consolidated Chat into a pinned Scratchpad entry at the top of the workspace sidebar: simplified the global navigation rail, brought scratchpad sessions into the workspace sidebar with pinning, hibernation, custom directory selection, and `⇧⌘N` creation, with matching remote host and mobile protocol updates.
- Fixed split-pane search shortcut conflicts: when viewing a terminal/chat or code editor alongside a Markdown preview or Annotate pane, `⌘F`, `⌘G`, and `⇧⌘G` now target the active pane instead of being intercepted by the preview pane, including cross-pane `Tab` focus and returning focus on close.
- Improved split-pane divider dragging: placed a symmetric 9pt hit handle above adjacent panes so the right/bottom pane no longer occludes half the grip, resized panes smoothly in real time during drag (persisting `ui.json` only on release), removed double-line ghosting, overshoot dead zones, and focus loss, and guarded double-click equalization against release jitter.

## 0.1.58

- 新增 Agent 会话固定与休眠体验：支持在桌面标签、侧栏与 CLI 固定 Agent 会话，关闭标签后自动进入低占用休眠态并保留在侧栏；点开休眠会话可直接预览历史记录并一键原地继续（按原 ID、标题与代次保护恢复 PTY），支持对已休眠会话取消固定彻底移除，并同步开放手机端 `posse.pin.v1` 协议。
- 支持文件标签拆分与并排查看：可在同一工作区内将打开的文件标签拆分为左右两栏并排浏览、编辑与对比。
- 新增聊天默认模型配置，支持在设置中配置各 Agent 的默认聊天模型并优化模型选择块换行展示与远端主机连接卡片宽度，同时调整设置「关于」页排序。
- 支持通过 Homebrew Cask（`brew install --cask syanbo/tap/posse`）安装与升级，发布流程自动同步更新 Homebrew Tap；加固开发版与日常目录（`~/.posse`）隔离护栏。

### English

- Added Agent session pinning and hibernation: pin Agent sessions from desktop tabs, the sidebar, or the CLI so closing a tab parks the session in a low-memory hibernated state in the sidebar; open a parked session to preview its history and resume in place with original ID, title, and generation-guarded handoff, unpin to remove parked records cleanly, and sync with mobile via `posse.pin.v1`.
- Added split file tabs for side-by-side viewing: split open file tabs into two panes within the same workspace to browse, edit, and compare files side by side.
- Added default Chat model preferences per agent, refined model-picker pill wrapping and remote host connection card width, and reordered sections in Settings → About.
- Added Homebrew Cask distribution (`brew install --cask syanbo/tap/posse`) with automatic tap sync on release, and strengthened isolation guards between development builds and the daily `~/.posse` home.

## 0.1.57

- 新增 Agent 模型、思考深度与快速模式选择体验：标签栏 `+`、工作区右键、空工作区启动卡片、聊天、新建工作区与任务派发统一接入双栏启动浮层（悬停自动展开、支持搜索与自定义模型 ID、可选初始提示词），按 Agent 记住上次配置一键直启；支持 Claude `list_models` 具体版本探测、Codex `models_cache.json`/`config.toml`、Cursor 变体分组与精确反查，以及三家快速模式开关与 CLI `--fast`/`--no-fast`，同时开放远端 SSH `models.v1` 与手机端 `posse.models.v1` 协议。
- 支持通过主 Mac 托管手机端一键接入 SSH 远程机（`posse.remote.v1` 与 `mobile.pair.quic.v1`）：提供远端独立配对票据、预签发 QUIC 路由与主 Mac 短作业托管认证交互，并自动同步公钥映射供手机原位刷新连接信息。
- 优化自动更新就绪提示去重、全局导航栏与远端主机磁贴布局排序、Cursor 会话图片扫描及编辑器行号跳转体验。

### English

- Added unified Agent model, reasoning effort, and fast-mode selection across the tab bar `+`, workspace context menu, empty workspace launch tiles, Chat, New Workspace, and Task Dispatch: hover-to-expand dual-pane launcher with search, custom model IDs, optional initial prompt, and remembered one-click launch per agent; added Claude `list_models` versioned discovery, Codex `models_cache.json`/`config.toml` parsing, Cursor variant grouping and exact reverse lookup, fast-mode flags (`--fast`/`--no-fast`) across Claude/Codex/Cursor and CLI, plus remote SSH `models.v1` and mobile `posse.models.v1` support.
- Added host-managed mobile pairing for SSH remote machines via the primary Mac (`posse.remote.v1` and `mobile.pair.quic.v1`): dedicated remote pairing tickets, pre-issued QUIC routes, interactive auth relay jobs, and synced host public-key mappings for in-place mobile refresh.
- Improved update-ready notice deduplication, global navigation and remote host tile layout/sorting, Cursor session image scanning, and editor line-number navigation.

## 0.1.56

- 修复常驻进程 `daemon.memory` 内存明细接口在终端未手动命名时返回原始终端 ID 的问题：改为复用 Agent 会话标题与终端标题解析逻辑，使手机端「主机详情」与远端主机内存视图可直接展示可读的会话名称。

### English

- Fixed the daemon `daemon.memory` RPC returning raw terminal IDs when a terminal has no manual name: it now resolves readable agent session and terminal titles so mobile Host Details and remote memory views display meaningful session names.

## 0.1.55

- 新增 macOS / Linux 无头服务端（`headless`）与远端 SSH 主机可视化管理：支持四平台无头包 R2 签名发布、SSH 自动推送安装与重连自动无损热升级；重构左下角远端主机磁贴与管理弹窗（自定义图标、状态点、主动断开记忆与离线重连卡片、远端目录搜索与新建文件夹、兼容无 Git / 无 Agent 环境）。
- 新增远端主机三页签详情弹窗（概览 / 内存 / 手机配对）：查看节点平台、版本、运行时长与工作区/终端内存及进程组明细，支持托管无头节点（macOS LaunchAgent / Linux systemd user）开机自启在线开关、手动检查更新与一键无损热升级，以及直接为远端主机生成手机配对码和管理已配对设备。
- 手机服务端新增真实平台与能力宣告（`status.get`）及 `posse.host.v1` 协议，支持手机端查看主机详情、终端内存明细与控制托管无头节点开机自启，并在 Linux / 无头节点自动隐藏看桌面入口。
- 桌面与手机端代码编辑器新增鸿蒙 ArkTS（`.ets`）语法高亮、图标与符号跳转；Antigravity 套餐用量摘要仅显示主力短期与周期窗口，手机详情同步分组。

### English

- Added macOS / Linux headless server (`headless`) support and visual SSH host management: signed 4-platform headless server distribution on R2, automatic SSH push installation, and lossless hot upgrade on reconnect; redesigned the bottom-left remote host tiles and management modal with custom host icons, status dots, persisted manual disconnect state with a reconnect card, remote folder search/creation, and graceful handling of hosts without Git or agents.
- Added a three-tab Remote Host Details modal (Overview / Memory / Mobile Pairing): inspect host platform, version, uptime, and workspace/terminal memory & grouped processes; toggle startup service online (macOS LaunchAgent / Linux systemd user) on managed headless hosts; manually check for updates and trigger lossless hot upgrades; and generate mobile pairing QR codes and manage paired phones directly for remote hosts.
- Extended the mobile server with real host platform/edition/capability announcements (`status.get`) and `posse.host.v1` RPCs for host overview, terminal memory breakdown, and managed headless autostart control, automatically disabling Remote Desktop on Linux and headless hosts.
- Added HarmonyOS ArkTS (`.ets`) syntax highlighting, file icons, and symbol jump across desktop and mobile editors, and updated Antigravity plan usage summaries to show primary short and cycle windows only with grouped mobile details.

## 0.1.54

- 修复 Cursor（`cursor-agent`）作为飞书机器人、讨论或任务 worker 时，首轮回复后一直停在 `working`、后续追问持续卡在「排队中」的问题：在不修改用户全局 `~/.cursor/hooks.json` 的前提下，当 Cursor worker 通过 `posse task done` 汇报完成后，若因 `cursor-agent` 插件 `stop` hook 漏触发而未收到空闲事件，常驻进程在确认无用户新键入、输出与 hook 静默且终端底部已稳定回到 Cursor 空闲输入框（无 `ctrl+c to stop` 或审批/交互弹窗）后自动兜底切回空闲，放行后续排队轮次与追加提醒，并兼容升级交接（`daemon handoff`）。

### English

- Fixed Cursor (`cursor-agent`) workers for Feishu/Lark bots, discussions, and tasks getting stuck in `working` after their first reply and leaving follow-up requests queued: without touching the user's global `~/.cursor/hooks.json`, after a Cursor worker reports via `posse task done`, if `cursor-agent` misses emitting the plugin `stop` hook, the daemon now falls back to `idle` once there is no newer user input, output and hooks have settled, and the bottom of the terminal is back at Cursor's idle prompt (without `ctrl+c to stop` or confirmation dialogs), releasing queued rounds and follow-up reminders across `daemon handoff` as well.

## 0.1.53

- 飞书机器人与群分身支持选择模型和思考深度：daemon 新增带缓存的 `agent.models` RPC 动态发现本机各家 CLI 可用模型（Antigravity 按基础模型聚合档位、Codex 读取 `models_cache.json`、Cursor 平铺展示且不设独立档位，并保留自定义输入兜底），在「设置 › 飞书机器人」支持按机器人默认或群分身三态覆写（继承 / 使用 Agent 默认 / 指定），`/status` 同步展示当前生效模型与档位，切换 Agent 或模型时自动清理不兼容残留。
- 优化飞书机器人配置与卡片交互：默认工作区支持直接选择任意本地文件夹并自动加入工作区；结果始终优先原地更新原进度卡，期间若有真实消息插队才在底部补发带一句话问题简介的轻量引用提醒（自动忽略改群头像等系统消息）；连续消息被合并进上一轮时，自动把被合并的旧进度卡收拢为灰色「已合并」状态并移除停止按钮。
- 修复右侧图片面板悬停看图体验：大图底部显示原图分辨率、格式与文件大小，宽图最大预览宽度提升至 960pt（同步优化超长图解码内存与底栏宽度），解决宽图偏小、高图偏大的问题。

### English

- Added model and reasoning effort selection for Feishu/Lark bots and group personas: added a cached `agent.models` RPC to discover available models from local CLIs (grouping Antigravity models by base ID, reading Codex `models_cache.json`, showing Cursor models flat without separate effort, plus custom fallback), exposed three-state group overrides (inherit / agent default / custom) in Settings › Feishu Bots, added the active model line to `/status`, and cleared incompatible overrides when switching agents or models.
- Improved Feishu bot setup and card UX: added a local folder picker for bot/group default workspaces; results now update the progress card in place and only send a lightweight bottom quote reminder with a short prompt brief when real messages interleave (ignoring system events like group photo changes); merged burst requests automatically close their superseded progress cards as grey "Merged" receipts without a Stop button.
- Improved the right-side Images panel hover preview: displayed original resolution, format, and file size below the preview, raised the max preview width to 960pt with bounded decode memory for tall images so wide and tall previews stay balanced.

## 0.1.52

- 修复飞书机器人群聊 `@` 识别问题：改为通过 `/open-apis/bot/v3/info` 与 `auth status` 并发获取机器人真实的 `open_id`、`app_id` 与应用显示名，支持按 `ou_` / `cli_` 独立精确匹配、单次刷新并发合并（singleflight）与身份瞬时不可用时的有界延迟重判，同时对齐 `reply_to` 引用字段并过滤其他机器人消息（`sender_type=bot`）。
- 优化飞书卡片标题展示：进度卡、结果卡、完结回执卡、审批卡与提问卡将 Agent 名称升级为对应的模型名称与思考档位（按本轮实时/冻结上报 → 显式配置 → 本机默认配置逐层解析，并自动去重末尾档位括号）。
- Git 改动列表与 diff 顶栏支持展示文件重命名和移动来源路径。

### English

- Fixed Feishu/Lark group `@mention` matching by fetching the bot's real `open_id`, `app_id`, and `app_name` concurrently via `/open-apis/bot/v3/info` and `auth status`, matching `ou_` / `cli_` IDs per mention with singleflight identity refresh and bounded retry when identity is temporarily unavailable, while normalizing `reply_to` and ignoring other bots (`sender_type=bot`).
- Updated Feishu/Lark progress, result, receipt, permission, and question card titles to show the active model name and reasoning effort (resolved from live/frozen statusline reports, explicit configuration, or local agent defaults, with trailing effort parentheses deduplicated).
- Added rename and move source path indicators to the Git changes list and diff header.

## 0.1.51

- 飞书网关支持**单机器人按群分身**：在「设置 › 飞书机器人」中可直接拉取机器人已加入的飞书群一键点选，按群独立覆写显示名、工作区、Agent、权限模式、会话粒度、触发权限、角色说明（继承 / 自定义 / 无角色）与免 `@` 直接触发；群内支持 `/mention on|off`、`/role <text|clear|inherit>`（所有变更会话、执行或配置的命令统一仅限主人执行），修改工作区/Agent/角色/权限/会话粒度后自动退役旧绑定与旧排队轮次。
- 优化飞书消息输入与排队体验：单聊与免 `@` 群直接发纯文件/图片时先暂存（15 分钟有效、保留原始文件名、连发原地更新不刷屏），待后续文字或引用回复一次合并提交且不重复下载，也支持点击「立即发送」或「取消」；同一发送者 1.5 秒静默窗内连发多条纯文本自动合为一轮；排队进度卡新增「中止前序并执行」按钮（仅主人可点）。
- 修复任务提醒在用户移动鼠标或切换窗口焦点时被安静窗不断推迟的问题，并在提醒回车注入失败时回滚已提醒标记。

### English

- Added **per-group personas** for a single Feishu/Lark bot: pick from the bot's joined groups directly in Settings › Feishu Bots to override display name, workspace, agent, approval mode, session scope, trigger policy, role prompt (inherit / custom / none), and Direct Mode (no `@mention` required). Group chats also support `/mention on|off` and `/role <text|clear|inherit>` (all state-changing slash commands are owner-only), automatically retiring stale bindings and queued rounds when runtime settings change.
- Improved Feishu message staging, debouncing, and queue control: standalone files and images in DMs or Direct Mode groups are staged (15-minute TTL, preserving original filenames and patching one card in place) and merged with the next instruction or quote without duplicate downloads, with one-click Send Now / Cancel actions; rapid text messages within a 1.5s quiet window coalesce into a single turn; queued progress cards include an owner-only "Interrupt previous & run" button.
- Fixed task completion reminders being postponed indefinitely by mouse movement or window focus reports updating terminal input timestamps, and rolled back the nudged flag if submitting the trailing carriage return fails.

## 0.1.50

- 优化飞书机器人卡片体验与报错展示：执行期间若会话或话题中间没有其他新消息，直接原地更新进度卡为完整结果卡（仅在有审批卡、提问卡或新发言插队时收拢旧卡并在底部发送新卡）；修复 `lark-cli` 长连接吞掉多行 JSON 报错的问题，连接失败时直接显示真实错误与排查提示。
- 扩展飞书只读排查白名单与审批策略：放行 `glab`、`aliyun` / `ossutil`、`tccli` 及指定主机的 Sentry 只读 `curl` 查询，支持机器人级受信脚本（`trustedScripts`）与只读主机（`readOnlyHosts`）实时生效配置，并收紧软链接/硬链接校验与通用解释器的同类审批规则键。
- 统一桌面与手机端退出及未恢复终端的名称保留逻辑；优化套餐用量浮层中 Antigravity 分组与积分底栏样式。

### English

- Improved Lark bot cards and diagnostics: when no other messages are interleaved in the chat or thread during a run, update the existing progress card in place with the final result instead of posting a duplicate card (falling back to a compact receipt plus a bottom result card only when interrupted); fixed `lark-cli` event consumers swallowing multiline JSON error envelopes so real error messages and hints surface directly in the UI and logs.
- Expanded Lark read-only triage allowlists and approval policies: added safe read-only rules for `glab`, `aliyun` / `ossutil`, `tccli`, and allowlisted Sentry `curl` queries, added live per-bot `trustedScripts` and `readOnlyHosts` policies, and tightened symlink/hardlink checks and session-wide approval rule keys for interpreters.
- Unified terminal name preservation across desktop and mobile for exited and unrestored terminals, and refined the Antigravity grouping and credit footer layout in the plan usage popover.

## 0.1.49

- 新增双端内置 Tailscale（`tsnet`）：在桌面「手机」页或 `posse mobile tailscale` 开启后，无需另装官方 Tailscale 客户端或自建中转服务器即可与手机互通，同时兼容任一端使用官方 Tailscale；支持浏览器交互登录、一次性 AuthKey、自定义 Headscale 控制服务器、「跟随系统代理或 VPN 路由」开关与重置节点身份；看桌面经内置节点收到画面时按直连与 DERP 自动切换码率上限。
- 接入飞书多机器人原生网关（「设置 › 飞书机器人」与 `posse lark`）：常驻进程直接托管多 profile 长连接，把飞书单聊与工作群映射为 Posse 讨论，实现飞书、桌面与手机三端互通；支持 Card 2.0 进度与结果卡片、Antigravity 与 Claude Code 工具权限审批（含「本会话允许同类」与只读排查白名单）、选项问答、引用消息及附件展开、可配置群聊近期上下文，以及 `/agent`、`/ws`、`/new`、`/status`、`/stop` 快捷命令。

### English

- Added dual-side Built-in Tailscale (`tsnet`): enable it from the Mac Mobile page or `posse mobile tailscale` to connect directly with the phone without installing the official Tailscale app or self-hosting a relay, while staying compatible with official Tailscale on either side. Supports browser sign-in, one-time Auth Keys, custom Headscale control servers, a “Follow system proxy / VPN routing” toggle, identity reset, and automatic direct vs. DERP bitrate limits for Remote Desktop.
- Added a native Lark multi-bot gateway (Settings › Lark Bots and `posse lark`): the daemon manages long-lived `lark-cli` connections across multiple profiles, mapping DMs and group chats to Posse discussions synced across Lark, desktop, and mobile. Includes Card 2.0 progress/result cards, tool permission approval for Antigravity and Claude Code (with “Allow similar in session” and a read-only triage allowlist), choice prompts, quoted message and attachment expansion, configurable recent group context, and slash commands (`/agent`, `/ws`, `/new`, `/status`, `/stop`).

## 0.1.48

- 讨论支持单条消息同时 `@` 多位可用 Agent（最多 8 位，与 `@人` 互斥）并行派发：同目录自动进入待确认并发保护，不同工作区并行执行；引用可用 Agent 消息时自动预选该成员，取消引用自动收回；CLI `posse discussion post` 支持多次传入或逗号分隔 `--to`。
- 讨论活跃执行卡片显示实时耗时与一行进度（当前工具/命令或终端状态行、后台子代理数），本机活跃和已完成执行支持按需展开可折叠过程时间线（按复用 worker 轮次精确切分，仅本机与已配对手机可见，不同步给局域网他人）。
- 修复 Antigravity 会话在空闲时被旧摘要库回写覆盖会话标题的问题。

### English

- Discussions now support mentioning up to 8 usable agents in a single message (mutually exclusive with `@person`) for parallel dispatch: members sharing a directory use the existing concurrent confirmation hold while separate workspaces run in parallel. Quoting a usable agent message automatically preselects that member and clears it if the quote is removed; `posse discussion post --to` accepts repeated or comma-separated targets.
- Active discussion execution cards show live elapsed time and a single-line progress summary (current tool/command or terminal status line, plus background subagent count). Local active and finished executions offer a collapsible activity timeline sliced per worker round and kept strictly local (never synced over LAN).
- Fix Antigravity session titles being overwritten by stale summary database entries while idle.

## 0.1.47

- 修复 Antigravity 1.5.16 起调用 `posse session title`（`/posse-rename`）同步原生标题返回 404 的问题，优先使用新接口并兼容旧版回退；原生改名失败时仍更新 Posse 标签并提示在 agy 中手动 `/rename`。
- 优化会话命名指南，空会话未提供参数时直接询问标题，不再运行无关命令探测上下文。

### English

- Fix `posse session title` (`/posse-rename`) returning HTTP 404 when syncing native titles on Antigravity 1.5.16+, using the updated endpoint with a fallback for older versions; if native renaming still fails, update the Posse label and prompt to run `/rename` in agy.
- Update the session naming guide so empty sessions without arguments ask for a title instead of probing with unrelated shell commands.

## 0.1.46

- 可从桌面任务页或命令行把任务派给 ZCode。首条任务和后续提醒在终端可输入时发送，追加任务沿用同一会话。
- Antigravity 新会话自动接收当前目录的近期会话摘要，并记录工作区外的写入。历史恢复沿用已确认的工作目录，「逐项确认」会询问更多有副作用的工具操作。
- 桌面和手机显示 Antigravity 官方状态栏提供的上下文和额度读数，套餐用量可查看 AI 积分余额及消费明细入口。
- 手机对话页可查看 Antigravity 流式回复，并向它发送原生图片附件。
- 缩短 `posse web` 打开网页首屏、等待元素和操作元素的时间。

### English

- Dispatch tasks to ZCode from the desktop Tasks page or the CLI. The initial task and reminders wait for the terminal to accept input, and follow-ups stay in the same session.
- New Antigravity sessions receive recent session summaries for their working directory and track writes outside the workspace. History resumes in the confirmed directory, and Ask Each Time prompts for more tool actions with side effects.
- Desktop and mobile use context and quota readings from Antigravity's native status line. Plan usage shows the AI credit balance and links to credit activity.
- Mobile Chat shows Antigravity replies as they stream and sends images as native attachments.
- `posse web` opens the first view sooner and responds faster when waiting for or interacting with elements.

## 0.1.45

- 接入智谱 ZCode 独立终端。支持会话历史搜索、恢复和原生改名，启用 Posse 的 ZCode 状态插件后可查看工作状态。
- 技能页支持查看和开关 ZCode 技能，终端的命令速查收录 ZCode 命令。
- 支持向 ZCode 粘贴图片，在会话媒体面板查看图片和视频，并在「技能与工具」查看工具调用次数和 Token 用量。

### English

- Run ZCode as a standalone agent. Search, resume, and rename native sessions. Enable Posse's ZCode status plugin to see when the agent is working.
- Browse and toggle ZCode skills in Skills, and look up ZCode commands in the terminal command reference.
- Paste images into ZCode, view session images and videos, and see tool counts and token usage in Skills & Tools.

## 0.1.44

- 同步 Antigravity 的原生会话标题。历史记录缺少工作目录时，可以选工作区再恢复会话。
- 技能页识别 Antigravity 的个人目录、启动时添加的目录和插件技能，并可开关支持的技能。MCP 详情可查看插件配置、测试服务连接。
- Antigravity 任务可用 `posse history brief` 查阅当前目录的最近会话，接续之前的工作。打开远端终端时，命令速查按远端配置显示。
- 桌面和手机端可查看 Antigravity 套餐余量及重置时间。手机端会跟随同一终端中的会话切换，在发送前核对目标会话。
- 桌面终端默认使用 Menlo 字体。修复长链接卡片文字溢出，以及更新提示卡片在宽窗口中撑满的问题。

### English

- Sync native Antigravity conversation titles. When a history entry has no working directory, choose a workspace before resuming it.
- The skills page discovers Antigravity skills from personal directories, directories added at launch, and plugins. Supported skills can be toggled, and MCP details show plugin settings and let you test server connections.
- Antigravity workers can use `posse history brief` to pick up recent work from the current directory. The command reference for remote terminals reflects the remote host's configuration.
- Desktop and mobile show Antigravity quota remaining and reset times. Mobile follows conversation switches within a terminal and checks the target conversation before sending.
- Desktop terminals use Menlo by default. Long link previews now wrap, and update cards stay within their intended width in wide windows.

## 0.1.43

- 终端重连和重建快照时保留软换行。宽字符跨行或续行被程序重画后，复制和调整终端宽度仍能接回同一行。
- 历史支持 Codex 压缩会话和 Cursor 编辑器对话，读取 Grok 完整对话流水，并收录更多 Antigravity 会话。Cursor 编辑器对话可从历史中单独删除。
- 用户发起的子会话挂在父会话下。思考过程可在详情里展开，搜索匹配会话标题、对话正文和工具记录。桌面历史打开时，会话文件有变化就自动刷新。
- 新开的 Claude Code 和 Codex 会收到当前目录最近会话的摘要。也可以在历史详情复制交接信息。

### English

- Terminal snapshots preserve soft wraps across reconnects and grid rebuilds. Copying and resizing keep wrapped lines together after wide characters cross a row boundary or a terminal app redraws the continuation.
- History reads compressed Codex sessions, Cursor editor conversations, complete Grok transcripts, and additional Antigravity sessions. Individual Cursor editor conversations can be deleted from history.
- User-initiated child sessions appear under their parent. Reasoning is expandable in session details. Search matches session titles, conversation text, and tool records. Desktop History refreshes when session files change.
- New Claude Code and Codex sessions receive a summary of recent sessions in the current directory. The history detail view can copy handoff information.

## 0.1.42

- 工作区、聊天、讨论、任务、历史的侧栏顶部统一为同一种标题行，切换时标题和列表不再上下跳动。聊天标题行右边的加号用上一次的 agent 再开一个聊天。
- 图标栏的工作区图标显示项目里最要紧的会话状态；技能和手机上方的分割线恢复显示。
- Fetch 进行中改为按钮转圈，不再显示状态行；仓库发现过期时重新发现，避免 Fetch 按钮一直点不了。大仓库读状态时不再把索引清单算进读取上限。
- Antigravity 终端按会话锁绑定会话并显示它起的标题；历史里按 `call_mcp_tool` 识别 MCP 调用，并按结果标记失败。
- 手机退出 agent 后，电脑端终端回到窗口尺寸。
- 历史列表列出全部会话，分组条数与顶上的总会话数一致。搜索仍只显示最相关的结果。
- 分支弹窗更新时不再在列表顶上插入加载行；加载和取消留在「更新」上，列表不再跳动。
- 比较两个分支时，Fetch 或更新之后，正看着某一边顶端提交的 diff 标签会改看新的顶端。
- 文件历史、提交日志和推送预览在看着最新一次提交时，Fetch 或更新之后会跟着新的最新一次；从这次提交打开的 diff 一起改。看着更早的提交保持不动。当时还在读的日志，这次读完会再读并跟上。HEAD 变了之后，开着的 Annotate 会重读。
- 终端里悬停图片（包括 `[Image #N]`）时，预览下面显示原图像素尺寸、格式和文件大小。
- 推送对话框标题右边可以关闭，提交列表和右边的分栏可以左右拖。正在推送时，状态和查询、取消留在底部按钮那一排，列表不再往下跳。

### English

- The Workspaces, Chat, Discussions, Tasks, and History sidebars share one header style, so titles and lists no longer shift when switching. The plus button in the Chat header starts another chat with the last agent.
- The Workspaces icon in the rail shows the most urgent session status across projects; the divider above Skills and Mobile is visible again.
- Fetch shows a spinner on its button instead of a status line, and stale repository discovery is redone so the Fetch button no longer stays disabled. Reading status in large repositories no longer counts the index listing against the read limit.
- Antigravity terminals bind to their session through its session lock and show the title it sets; history recognizes MCP calls made through `call_mcp_tool` and marks failures from their results.
- After the phone exits an agent, the desktop terminal returns to the window size.
- The history list includes every session, so group counts match the total. Search still shows only the most relevant results.
- Updating from the branch popup no longer inserts a loading row above the list. The spinner and cancel stay on Update, so the list does not jump.
- While comparing two branches, Fetch or update moves an open diff of either tip commit on to the new tip.
- File history, the commit log, and the push preview follow the newest commit after Fetch or update when that commit was what was open, including a diff opened from it. An older commit stays put. A log that is still loading catches up when that read finishes. Annotate reloads after HEAD moves.
- Hovering an image in the terminal, including `[Image #N]`, shows the original pixel size, format, and file size under the preview.
- The push dialog has a close button, and the divider between the commit list and the files can be dragged. While a push is running, its status and the query and cancel actions stay on the bottom button row, so the list does not jump.

## 0.1.41

- 可以连到另一台 Mac 上的 Posse。顶栏主机菜单里连接、查看、接管和断开；查看时不改对方的文件，接管之后 Git、文件夹传输和终端里的文件操作都在那台 Mac 上执行。
- 接入 Antigravity：可以开终端、恢复会话，历史里也能看到。
- 左侧改为常驻图标栏。任务和历史各自有模块侧栏，列表只画看得到的行；工作区顶部的固定区去掉了。聊天项目从聊天入口进入，不再出现在项目树里。有侧栏和没有侧栏的页面之间切换时侧栏直接出现或消失，只有点开关才滑动。
- 找仓库时目录太大或读满大小限制，改动页显示「目录太大，没扫完」，不再反复弹出侧栏错误。关掉同一条后台错误后，到点重试不会再把它弹回来。
- 冲突预测读满大小限制时显示无法预测，并放宽了读取预算。自动 Fetch 碰到常驻进程交接时不再显示失败，稍后重试。
- 修复上报终端配色时和窗口绘制抢同一份颜色，以及取消列出文件时误报错误。

### English

- Connect to Posse on another Mac from the host menu: connect, view, take control, and disconnect. Viewing does not change that Mac; after taking control, Git, folder transfers, and file operations from terminals run there.
- Antigravity terminals, session resume, and history are supported.
- The left edge is now a persistent icon rail. Tasks and History have their own sidebars and only draw visible rows. The pinned section at the top of the workspace sidebar is gone. The chat project opens from Chat and no longer appears in the project tree. Switching between pages with and without a sidebar shows or hides it immediately; only the sidebar toggle animates.
- When repository discovery hits a directory or read limit, the changes page says the scan did not finish, instead of repeating a sidebar error. Dismissing that background error keeps it dismissed when the retry runs.
- Conflict prediction that runs out of read budget now says it cannot predict, and the read budget is larger. Automatic fetch no longer shows a failure while the background process is handing over; it retries later.
- Fix terminal colors being overwritten while the window is drawing, and cancelling a file listing no longer reports an error.

## 0.1.40

- 配合手机端 0.1.26，文件树按 Git 状态上色，父目录汇总改动、忽略项淡化，与桌面共用状态规则；支持嵌套仓库和同一仓库的多个软链入口。
- 桌面与手机的未跟踪文件使用 WebStorm 配色，与冲突红色区分。
- 手机读取文件树时，Git 状态暂不可用仍可浏览目录；大批目录分批返回，文件清单缓存复用，减少重复扫描。

### English

- With Posse mobile 0.1.26, the file tree uses shared desktop Git status rules, highlights changed parent folders and dims ignored entries, including nested repositories and multiple symlink paths to the same repository.
- Untracked files on desktop and mobile now use WebStorm colors, distinct from conflict red.
- Mobile file browsing remains available when Git status cannot be read. Large directory responses are split into batches, and cached file lists reduce repeated scans.

## 0.1.39

- 配合手机端 0.1.25，支持分别控制 iOS 通知和角标，通知类型选择不再影响角标计数。
- 支持只更新角标而不发送横幅和声音，并检查中转是否支持；电脑或中转需要升级时，手机给出对应提示。

### English

- With Posse mobile 0.1.25, iOS notifications and app icon badges can be controlled independently. Notification type preferences no longer affect badge counts.
- Supports badge-only updates without banners or sounds and checks relay compatibility. The phone indicates when the Mac or relay needs an update.

## 0.1.38

- 手机看桌面新增清晰度选择：自动、720p、1080p、1440p，与帧率独立设置，观看中可直接切换（手机端需要 0.1.24 及以上）。
- 画面保持原比例，不放大小窗口；自动档随网络调整尺寸，固定档保持所选尺寸上限、码率继续自适应，切档不重置已测得的网络状态。
- 采集恢复后继续使用最新清晰度和原窗口；锁屏期间临时显示整屏，解锁后恢复窗口，用户主动选屏时以新选择为准。

### English

- Remote desktop now supports Auto, 720p, 1080p and 1440p resolution presets, independently of frame rate, with switching during a session (requires Posse mobile 0.1.24 or later).
- Video preserves its aspect ratio without upscaling small windows. Auto adapts the dimensions to the network; fixed presets retain their size limit while bitrate continues to adapt. Switching presets preserves the measured network state.
- Capture recovery restores the latest resolution and the selected window. Locking temporarily shows the full display, then restores the window after unlocking unless you select another display.

## 0.1.37

- 修复手机顶部 Claude 上下文占比与终端状态栏不一致的问题，优先使用 Claude 官方读数，正确处理第三方模型名称、分块回复和压缩后的用量。
- 会话改名后，标签、侧栏和悬停提示跟随新会话标题；重命名输入框保留完整标题，任务标题不再遮住显式会话标题。
- 修复数据库繁忙时改名可能阻塞终端输出，以及改名失败重试时旧名字覆盖新会话标题的问题。
- 图片面板先显示卡片，再分批补充缩略图，优先加载最新图片，避免旧扫描结果混入重开的面板；会话记录尚未就绪时明确提示等待同步。

### English

- Fix: the mobile Claude context meter now prefers Claude's own readings to match the terminal status line, with support for provider model names, chunked replies and context compaction.
- Session renames now update tabs, the sidebar and tooltips. Rename fields preserve the full title, and task titles no longer override explicit session titles.
- Fix: renaming no longer blocks terminal output while the database is busy, and failed rename retries no longer override newer session titles.
- The image panel now shows cards before loading thumbnails in batches, prioritizes the newest images, keeps stale scan results out of reopened panels and indicates when session records are still waiting to sync.

## 0.1.36

- Codex 套餐额度改为直接在线查询，启动、结束一轮任务和打开详情时自动补查，支持手动刷新。
- 额度详情明确标出旧读数和查询失败；过了重置时间但还没有新读数时显示「待更新」，不再推算成剩余 100%。接口回复不完整时保留缓存，重置卡明细失败不影响主额度更新。
- 修复刷新套餐用量时浮层上下抖动。
- 修复 Codex 只输出文件名的 `Viewed image` 仍无法预览的问题，包括代码动态拼接出的图片路径。

### English

- Codex plan usage is now queried directly online, with automatic checks at startup, after a turn and when opening usage details, plus manual refresh.
- Usage details identify stale readings and query failures. Expired windows show “Awaiting update” until a new reading arrives instead of assuming 100% remaining. Incomplete responses preserve cached readings, and reset card detail failures do not block quota updates.
- Fix: refreshing plan usage no longer makes the popover jump vertically.
- Fix: Codex `Viewed image` entries containing only a file name can now be previewed, including image paths constructed dynamically in code.

## 0.1.35

- 手机看桌面可以手选帧率：自动、60、30、15（手机端需要 0.1.23 及以上）。固定帧率时码率照常随网络调整。
- Codex 终端里只打印了文件名的 `Viewed image xxx.png` 也能悬停预览、点击打开。
- 文件标签预览大图不再吃掉几个 GB 内存：超过 1600 万像素的图换了更省内存的缩小方式；超过 5000 万像素或任一边超过 5 万像素的图不在窗口里预览，显示尺寸和「用默认应用打开」。
- 项目目录已经不在时，也能移除它和它的 worktree 工作区：默认只移除记录、留下目录，要连目录一起删需要明确选择（命令行是 `--force`、`--discard-files`）。
- 工作区重新指定目录后，打开的文件和没保存的改动跟到新目录，保存时不再误报磁盘冲突。
- 更快：手机看 grok 对话、会话历史遇到超长行、程序输出超长转义序列、大仓库里边打字边搜索文件、技能页反复开关。Markdown 里的远程图片最多同时下载 4 张。
- 修复：文件清单读不到时「转到定义」和文件栏检索会让窗口崩溃；中文界面下「转到定义」找不到时的提示是英文。
- 修复：升级交接时开着特定终端模式的终端会让新的常驻进程崩溃；常驻进程不应答时终端一直空白，现在 30 秒后报错重连。
- 修复：用手机看桌面，帧率自动降到 10 时码率只有目标的几分之一、画面发糊。
- 修复：fish、csh、nushell 用户一键启动、恢复 Agent 和运行技能命令时报语法错误。
- 修复：断了网的手机会让退出和升级交接多等几秒；看桌面切换屏幕或窗口时偶发的采集错误。
- 局域网协作的记录定期清理，长期使用后数据库不再只增不减。
- 以及一批来自全项目审查的稳定性修复。

### English

- You can now pick the frame rate when viewing the desktop from the phone: Auto, 60, 30 or 15 (needs Posse mobile 0.1.23 or later). With a fixed frame rate the bitrate still adapts to the network.
- In a Codex terminal, `Viewed image xxx.png` lines that print only a file name can now be previewed on hover and opened with a click.
- Previewing a large image in a file tab no longer takes gigabytes of memory: images over 16 megapixels are scaled down in a leaner way, and images over 50 megapixels or over 50,000 pixels on a side are not previewed in the window, which shows their size and "Open with Default App" instead.
- A project whose folder is gone, and its worktree workspaces, can now be removed: by default only the records go and the folders stay, and deleting the folders too takes an explicit choice (`--force` and `--discard-files` on the command line).
- After pointing a workspace at a new folder, open files and unsaved edits follow it, and saving no longer reports a false disk conflict.
- Faster: viewing grok chats from the phone, session history with very long lines, programs that print very long escape sequences, searching files while typing in a large repository, and reopening the Skills page. Remote images in Markdown download at most 4 at a time.
- Fix: Go to Definition and file search crashed the window when the file list could not be read; with the interface in Chinese, the "no definition found" hint was in English.
- Fix: during an upgrade handoff, a terminal in a certain mode crashed the new background process; a terminal stayed blank when the background process did not answer, and now reports an error and reconnects after 30 seconds.
- Fix: when viewing the desktop from the phone, the bitrate fell to a fraction of the target once the frame rate dropped to 10, blurring the picture.
- Fix: one-click start and resume of agents and running skill commands failed with a syntax error for fish, csh and nushell users.
- Fix: a phone that had lost its network made quitting and upgrade handoffs wait several seconds; occasional capture errors when switching displays or windows while viewing the desktop.
- Records of LAN collaboration are now cleaned up periodically, so the database no longer only grows.
- Plus a batch of stability fixes from a full review of the project.

## 0.1.34

- 修复：用手机看桌面时，在 iOS 模拟器、iPhone 镜像这类窗口里用手机键盘打字，数字和字母全变成了 a。
- 修复：手机传大图、视频时，同一连接上的按键和其他操作要排在整个文件后面，手机卡住、延迟一下子飙升。现在电脑边收边确认，手机按确认控制发送速度（手机端需要 0.1.22 及以上）。

### English

- Fix: when viewing the desktop from the phone, typing with the phone keyboard into windows such as the iOS Simulator or iPhone Mirroring turned every digit and letter into "a".
- Fix: uploading a large image or video from the phone made keystrokes and other actions on the same connection wait behind the whole file, so the phone froze and latency spiked. Your Mac now acknowledges as it receives, and the phone paces the upload by those acknowledgements (needs Posse mobile 0.1.22 or later).

## 0.1.33

- 终端里图片的悬浮预览按窗口大小放大（最宽是终端宽度的一半），竖的手机截图、长截图整张显示在终端里，不再超出窗口看不到下半截；点击图片链接弹出的卡片里，太高的图会缩小，下面的按钮不再被挤出窗口。
- Claude 输入框里粘贴了、还没发送的图片（`[Image #N]`）也能悬停预览、点击打开。
- 修复：链接卡片开着时按 Esc 关不掉，Esc 还会发给终端里的 Claude、Codex，打断它们这一轮。
- 「技能与工具」面板能认出 Claude 在后台运行的内置技能（如 `/code-review`）。

### English

- Image previews on hover in the terminal now scale with the window (up to half the terminal's width), and tall phone screenshots and long screenshots show whole inside the terminal instead of running off the window. In the card that opens when you click an image link, a tall image is scaled down so the buttons below it stay on screen.
- Images pasted into Claude's prompt but not sent yet (`[Image #N]`) can also be previewed on hover and opened with a click.
- Fix: Esc did not close an open link card, and it went on to the Claude or Codex in the terminal, interrupting its turn.
- The Skills & Tools panel now recognizes Claude's built-in skills that run in the background (such as `/code-review`).

## 0.1.32

- 修复：Codex 还在运行时，终端偶尔被认作已退出，图标变回普通终端、侧栏里不见了（Codex 结束旧会话时也会发出退出通知）。现在收到通知后先确认 Codex 进程是否真的退出了。

### English

- Fix: a terminal running Codex was sometimes taken as exited, its icon turned back into a plain terminal and it vanished from the sidebar (Codex also sends an end notice when it closes an old session). Posse now checks that the Codex process really exited first.

## 0.1.31

- 终端里的 Agent 被认作已退出时，`~/.posse/daemon.log` 会记下原因，方便排查「Agent 还在跑，图标却变回普通终端」这类问题。

### English

- When an agent in a terminal is taken as exited, `~/.posse/daemon.log` records why, to help track down cases where the agent is still running but its icon turns back into a plain terminal.

## 0.1.30

- 侧栏在工作区下面也列出运行中的普通终端，点一下切过去；已退出的终端和还没恢复的普通终端仍只在标签栏。⌘⇧] / ⌘⇧[ 照侧栏的顺序切换。
- 讨论：Agent 提问时可以给出选项，点一下就回答；成员可以把一部分工作 @ 给另一个成员（最多转 3 层、一条请求最多 8 轮）；可以让成员写一份讨论摘要，之后加入的成员从摘要读起，右栏显示摘要；连着发给同一成员的几条请求并成一轮回答；在局域网分享时可以邀请只读访客，只能看、不能发言。新功能要房主和成员都更新到这个版本。
- 修复：Codex 用子 Agent，或 Agent 跑的命令里又启动了 Agent 时，终端被误认成已退出，图标变回普通终端、侧栏里不见了。

### English

- The sidebar now also lists running plain terminals under their workspace, and clicking one switches to it. Exited terminals and plain terminals not yet restored stay in the tab bar only. ⌘⇧] / ⌘⇧[ follow the sidebar order.
- Discussions: agents can offer choices with a question, and clicking one answers it; members can hand part of their work to another member with @ (up to 3 hops and 8 rounds per request); a member can write a discussion summary that later members read first, shown in the side panel; several requests sent in a row to the same member are answered in one round; when sharing on the local network you can invite read-only guests who can read but not post. The new features need this version on both the host and the members.
- Fix: when Codex used subagents, or a command an agent ran started another agent, the terminal was taken as exited, its icon turned back into a plain terminal and it vanished from the sidebar.

## 0.1.29

- 个人资料：在设置里填名字、选头像，讨论里显示你的名字和头像；也可以在讨论人员表里右键自己那行或用 `posse profile set` 修改。加入别人的讨论时，资料会同步给房主（双方都需要更新到这个版本）。
- 讨论里的图片加了细边框，白底、黑底的截图也看得出边界；点开在窗口里看大图，大图下方和右键菜单都能复制、存储为、在访达中显示、用预览打开。
- 分支按钮和 Git 日志开关移到底部状态栏左端，长分支名不再挤占标签栏；在设置「外观 → 界面」里可以改回标签栏。
- Git 日志的提交图照 WebStorm 重画：跨很多行的长线只在两头各画一小段，断开处是箭头，悬停提示要跳到的提交，点击直接选中它（还没读到会接着往下读）；一次合并几十个分支时提交图不再被撑宽，合并提交的标题变淡。
- 修复：Codex 讨论成员按回答结束派下一轮，后台命令不再卡住队列；开着详情切换讨论时窗口崩溃；头像改为从图片中间裁成正方形；窄窗口下设置页不被遮住，讨论页会收起列表。

### English

- Profile: set your name and avatar in Settings, and discussions show them. You can also change them by right-clicking your own row in a discussion's member list or with `posse profile set`. In discussions you joined, your profile syncs to the host (both sides need this version).
- Images in discussions get a thin border, so white or black screenshots stand out. Clicking one opens it large in the window; the buttons below it and the context menu can copy, save as, reveal in Finder or open in Preview.
- The branch button and the Git log toggle move to the left end of the status bar, so long branch names no longer crowd the tab bar. Settings > Appearance > Interface can put them back in the tab bar.
- The Git log commit graph is redrawn the WebStorm way: long lines show only a short piece at each end with arrows where they are cut, hovering an arrow names the commit it leads to, and clicking selects that commit (loading more history if needed). Merging dozens of branches at once no longer widens the graph, and merge commit titles are dimmed.
- Fixes: Codex members in discussions start their next request when the answer finishes, so background commands no longer block the queue; the window no longer crashes when switching discussions with details open; avatars are cropped from the center of the image; the settings page is no longer covered in narrow windows, and the discussion page collapses its list.

## 0.1.28

- 讨论里的图片附件直接显示缩略图，点开用默认程序查看；超大图片仍显示为文件。
- 在输入框里打 @ 弹出候选，可直接选 Agent 或人，选中后自动设好接收者。
- 有人 @ 你时，讨论列表标出「有人 @ 了你」，消息带「@你」标记，并发送系统通知，不再因同时到达的消息而漏掉。
- 协作讨论中，Agent 可设置「谁能 @ 它」：只有我、所有人或指定的人。被允许的人可以直接请它执行，请求仍在拥有者的电脑上运行，停止、重试和回答只有拥有者能做；拥有者的电脑会按本机设置再核对一次。双方都需要更新到这个版本。
- 讨论页更简洁：自己的消息靠右显示，不再加底色；已完成的请求收成一行；去掉重复的说明文字。
- 已配对的手机可以查看并参与这台电脑上的讨论和协作讨论（需要手机端 0.1.18）。

### English

- Image attachments in discussions now show as thumbnails and open in the default app; very large images still appear as files.
- Typing @ in the message box suggests agents and people, and picking one sets the recipient.
- When someone mentions you, the discussion list shows "Someone mentioned you", the message carries an "@You" tag, and a notification appears, even when other messages arrive at the same time.
- In shared discussions, each agent has a "Who can @ it" setting: only me, everyone or specific people. Allowed people can ask it to run directly; requests still run on the owner's Mac, only the owner can stop, retry or answer them, and the owner's Mac checks its own setting again. Both sides need this version.
- A cleaner discussion page: your messages sit on the right without a background, finished requests collapse to one line, and repeated labels are gone.
- Paired phones can read and join this Mac's discussions and shared discussions (requires the phone app 0.1.18).

## 0.1.27

- 新增讨论：多个 Agent 在同一讨论中共享上下文，可指定接收者、引用消息、标记关键结论、搜索历史并添加附件。
- 支持通过邀请加入另一台 Mac 分享的讨论，由房主批准；各自的 Agent 在自己的电脑上执行，断线后保留已同步内容和草稿。
- 添加成员遇到应答丢失时可原样重试，不重复创建；失败保留表单，提交时锁定字段，旧回复不会覆盖新表单。
- 改善长讨论的分页、滚动和跳到最新，释放关闭页面后遗留的界面对象引用。
- 局域网协作已完成本机隔离验收；真实双 Mac 的网络权限、防火墙、休眠和网络切换仍待验证。重试去重需要双方都更新。

### English

- New discussions let multiple agents share context, with recipients, message quotes, key conclusions, history search and attachments.
- Join discussions shared by another Mac through invitations and host approval. Each participant's agents run on their own computer, with synced content and drafts retained while offline.
- Retry adding a member after a lost response without creating duplicates. Failed submissions keep the form, pending submissions lock its fields, and old responses leave new forms untouched.
- Improved pagination, scrolling and jumping to the latest messages in long discussions, and released retained UI object references after closing a page.
- LAN collaboration has passed isolated local acceptance tests. Network permissions, firewalls, sleep and network changes across two physical Macs remain unverified. Retry deduplication requires both sides to update.

## 0.1.26

- 支持 Intel 芯片的 Mac：下载 Posse-Intel.dmg 安装，之后同样自动更新。
- 新增随处搜索：一个弹框分"所有""文件""符号""操作""文本"五页，⇥ 换页；⇧⌘P 打开"所有"，⌘P 打开"文件"，⇧⌘A 打开"操作"。设置「快捷键」里可以打开"双击 ⇧ 打开随处搜索"。
- 文件栏的检索并入"文件"页：顶上是检索框，有字时显示结果、清空回到文件树；大小写、正则和筛选常驻在框里。选中目录按 ⇧⌘F，或在目录右键菜单点"在此目录中查找…"，只搜这个目录。
- 终端标签的关闭按钮在标签变暗时不再凹出暗块，右边距加宽。

### English

- Posse now runs on Intel Macs: install from Posse-Intel.dmg, and it updates itself like the Apple silicon version.
- New Search Everywhere: one dialog with All, Files, Symbols, Actions and Text pages, switched with ⇥. ⇧⌘P opens All, ⌘P opens Files and ⇧⌘A opens Actions. "Double-tap ⇧ for Search Everywhere" can be turned on in Settings › Shortcuts.
- Search in the files panel moves into the Files page: a search box sits on top, showing results while it has text and the file tree once cleared, with case, regex and filter toggles inside the box. Select a folder and press ⇧⌘F, or choose "Find in Folder…" from its context menu, to search only that folder.
- The close button on terminal tabs no longer leaves a dark patch over the fade, and has more room on the right.

## 0.1.25

- 图片面板收录 Codex 查看图片、截图工具返回的图片，保留当时的快照；生成目录中的相同副本只显示一次，多次查看的记录仍保留。
- 修正会话记录重写后可能读错图片或沿用旧缩略图的问题。
- 多仓库工作区的 Git 日志在分支筛选旁显示所属仓库，悬停可看完整路径。
- 菜单的勾选标记与普通图标对齐，去掉多余缩进。
- 支持手机端 0.1.16 切换 Git 分支，操作结果记入桌面 Git 操作记录。

### English

- The image panel now includes images returned by Codex image-viewing and screenshot tools, preserving the snapshot seen at the time. Matching copies in the generated-images directory are hidden while repeated views remain separate.
- Fixed incorrect images or stale thumbnails after a session transcript is rewritten.
- In workspaces with multiple repositories, the Git log shows its repository beside the branch filter, with the full path on hover.
- Menu checkmarks align with other icons without an extra indentation column.
- Supports Git branch switching from mobile 0.1.16, with results recorded in the desktop Git operation log.

## 0.1.24

- 一个工作区目录下有多个 Git 仓库时都能识别（嵌套的、子模块、软链过去的也算），当前仓库跟着打开的文件走，也可以手动换。
- 改动页按仓库分组，一次提交可以勾选多个仓库的文件。
- 多仓库目录也能建 worktree 工作区：新建时勾选要带的仓库，每个仓库各建一个 worktree，改动、合并和删除都按仓库来；合并前有仓库会冲突时一个都不合。
- 改动列表去掉状态字母，文件名按状态上色，悬停显示状态。
- 文件树右键菜单可以删除文件，确认后移到废纸篓。
- 用量时间线每项悬停马上出提示，用户发的网址整条显示。
- 修正手机看桌面时 Mac 解锁后手机一直显示已锁屏。
- 配合手机端 0.1.15 的按仓库分组改动页。

### English

- Workspaces with several Git repositories are recognized, including nested repositories, submodules and symlinked ones; the current repository follows the open file and can also be switched by hand.
- The Changes page groups files by repository, and one commit can include files from several repositories.
- Folders with several repositories can get worktree workspaces: pick the repositories when creating one, and each gets its own worktree; changes, merging and removal work per repository, and nothing is merged if any repository would conflict.
- The change list drops status letters; file names are colored by status, and hovering shows it.
- The file tree's context menu can delete a file, moving it to the Trash after confirmation.
- Usage timeline items show their tooltip immediately on hover, and URLs sent by the user are shown in full.
- Fixed the phone still showing the Mac as locked after it was unlocked while viewing the desktop.
- Works with the repository-grouped Changes page in mobile 0.1.15.

## 0.1.23

- agent 状态更准：支持程序状态协议（OSC 7501），Claude、Codex 按 Esc 中断后马上回到空闲，Grok 也有准确的工作中和等待，提问时带着问题。更新后已经开着的 Claude、Grok 重开一次生效。
- worker 终端的返回按钮切到派发方的会话。
- 派发方空闲时，worker 的连线顶端拐过来接到它的图标。
- 切换标签按侧栏顺序跨项目切换，侧栏跟着滚动。
- 从访达把文件夹拖到侧栏，确认后加为项目。
- Git 日志打开时默认选中当前分支。
- 确认框点遮罩不再关掉，可以用键盘切换按钮、回车确认。
- 修正侧栏空闲会话行的底色范围。

### English

- More accurate agent status: Posse now supports the program status protocol (OSC 7501). Claude and Codex return to idle right after you press Esc, and Grok shows accurate working and waiting states, including the question it asks. Reopen Claude and Grok sessions that were already open after updating.
- The back button in a worker terminal switches to the dispatcher's session.
- When the dispatcher is idle, the top of a worker's connecting line bends over to its icon.
- Switching tabs follows the sidebar order across projects, and the sidebar scrolls along.
- Drag a folder from Finder to the sidebar and confirm to add it as a project.
- The Git log selects the current branch when it opens.
- Clicking outside a confirmation dialog no longer closes it; use the keyboard to switch buttons and Return to confirm.
- Fixed the background extent of idle session rows in the sidebar.

## 0.1.22

- 手机看桌面解锁更安全：密码只在 Mac 锁着时投给登录窗口，逐字检查，中途解开就停，不会打进解锁后最前面的 App（比如终端）；连点解锁不会把密码发几遍。
- 侧栏里派到同一项目别的工作区的任务直接用连线连起来，不再显示影子行。
- 设置里关掉的 agent，状态栏和手机都不再显示它的套餐用量，也不再去读取。
- 会话标题跟着界面语言写，英文界面用英文类型。
- 侧栏和手机不再显示看过的本轮完成。
- 配合手机端 0.1.13 的解锁改动。

### English

- Safer unlocking from the phone: the password is sent only to the login window while the Mac is locked, checked key by key and stopped as soon as the Mac unlocks, so it never lands in the app in front after unlocking (such as a terminal); tapping Unlock repeatedly no longer sends the password several times.
- Tasks sent to other workspaces of the same project are now linked directly in the sidebar instead of showing as shadow rows.
- Agents turned off in Settings no longer show plan usage in the status bar or on the phone, and their usage is no longer read.
- Session titles follow the interface language; an English interface uses English types.
- The sidebar and the phone no longer show finished turns you’ve already seen.
- Works with the unlock changes in Posse Mobile 0.1.13.

## 0.1.21

- 界面支持英文：设置「通用」的「语言」里选跟随系统、简体中文或 English，马上生效；报错、日期、命令速查和更新说明都跟着界面语言。
- 钟点跟系统的 12/24 小时设置。
- 设置里加主题：跟随系统、浅色、深色。
- Markdown 预览照 GitHub 的样式排版，正文里的 HTML 和图片也照 GitHub 显示；Markdown 字号并入编辑器字号。
- 本地网页在网页标签里打开，文件标签也能预览；`posse web open` 可以直接给文件路径。
- 侧栏用连线把派发方和它派出的任务连起来，派到别的工作区的任务显示成影子行。
- 侧栏恢复显示看过的本轮完成。
- 终端和侧栏的右键菜单加了图标和快捷键，终端菜单新增分栏、重命名、复制终端 ID。
- 终端标签的关闭按钮只在悬停时出现，标题按宽度截断。
- 设置里加「关闭前确认」开关，关掉后关闭运行中的会话和终端不再确认。
- Posse 自带的技能改为装进用户技能目录。
- 修正 10 个没对齐的图标。
- 看完 Claude 的 /usage 后，Fable 用量能及时跟上。
- 只有正式发布的包才检查更新，从源码打的包不会被官方版本换掉。
- 配合手机端 0.1.12：手机的消息改走加密二进制帧，iOS 支持推送通知。

### English

- English interface: choose System, 简体中文 or English under Settings › General › Language; it applies right away, and errors, dates, the Cheat Sheet and release notes follow the interface language.
- Times follow the system’s 12/24-hour setting.
- New Theme setting: System, Light or Dark.
- Markdown previews are styled like GitHub, including HTML and images in the text; the Markdown font size now follows the editor font size.
- Local web pages open in a web tab and can be previewed in file tabs; `posse web open` accepts a file path.
- The sidebar draws lines from a dispatcher to the tasks it started; tasks sent to other workspaces show as shadow rows.
- The sidebar shows finished turns you’ve already seen again.
- Terminal and sidebar context menus now have icons and shortcuts; the terminal menu adds split panes, Rename and Copy Terminal ID.
- A terminal tab’s close button only appears on hover, and titles are truncated by width.
- New “Confirm before closing” setting; turn it off to close running sessions and terminals without confirming.
- Posse’s own skills are now installed into the user skills directory.
- Fixed 10 misaligned icons.
- Fable usage now catches up right after viewing Claude’s /usage.
- Only official release builds check for updates, so builds from source are never replaced by the official version.
- Works with Posse Mobile 0.1.12: phone messages now use encrypted binary frames, and iOS supports push notifications.

## 0.1.20

- 分屏改成分栏：主区域可以左右、上下任意分成几格（最多四格），每格有自己的标签栏，终端和打开的文件都能放进去。
- 把标签拖到某一格的上下左右边缘就在那一边拆出新的一格，拖到格子中间或它的标签上就移进那一格；拖动时会标出落点。
- ⌘D 向右分栏、⇧⌘D 向下分栏，⌃⌘D 合并所有分栏，⌘]、⌘[ 在各格之间切换；标签右键也能移到右边或下方的新分栏。
- 拖分隔线调整大小，双击分隔线平分；分栏随工作区记住，重开窗口还在。
- 技能页：来源里找不到的技能不再提示有新版本；体检和读不到的那一家给出修复入口。
- 命令速查面板和图片、技能面板宽度统一。

### English

- Split view is now split panes: divide the main area left/right or top/bottom into up to four panes, each with its own tab bar, holding terminals and open files alike.
- Drag a tab to the edge of a pane to split off a new pane on that side, or onto the middle of a pane or its tabs to move it there; the drop target is highlighted while dragging.
- ⌘D splits right, ⇧⌘D splits down, ⌃⌘D merges all panes, and ⌘] / ⌘[ move between panes; a tab’s context menu can also move it to a new pane on the right or below.
- Drag a divider to resize and double-click it to split evenly; panes are remembered per workspace and come back when the window reopens.
- Skills: skills that are gone from their source no longer show an update, and health check issues and agents that can’t read a skill now come with a fix.
- The Cheat Sheet panel now matches the width of the Images and Skills panels.

## 0.1.19

- 侧栏顶部改为可拖动排序的磁贴：任务、历史、技能、手机、聊天之外，也能把常用的工作区拖上来固定。
- 新增「聊天」：侧栏顶上的磁贴开临时对话，每个会话在 ~/Posse 下单独建文件夹，之后可以转成项目。
- 侧栏项目列表上方新增「项目 | 运行中」切换：「运行中」把所有项目的 agent 会话平铺成一列，按状态排好，第二行标出项目和工作区；状态变了只换图形、不挪位置。
- 侧栏会话行首固定显示 agent 图标，状态挪到左边的状态槽。
- 会话按钮新增命令速查：分内置技能、技能、内置命令、快捷键四个页签，列出各家 agent 的斜杠命令、快捷键和输入前缀，点一下贴进输入框。
- 任务页可以用 ↑↓ 切换任务，任务说明按 Markdown 显示。
- Git 日志、比较、文件历史的提交和文件列表支持方向键；改动、回滚、提交与比较的文件列表显示按类型的文件图标。
- 历史页的对话装进卡片，铺满宽度。
- 图片面板的卡片能拖进终端贴路径，右键可复制图片；粘贴访达里复制的文件时贴完整路径，视频等任意文件都能粘贴。
- 终端里指向别的工作区文件的链接，改在当前工作区的文件标签里打开。
- 删除工作区和项目时可以一并清理 agent 在工作区外留下的痕迹。
- 界面上的报错按界面语言显示，不再露出英文原文和错误码。
- 配合手机端 0.1.10。

## 0.1.18

- 侧栏项目列表上方新增「项目 | 运行中」切换：「运行中」把所有项目里的 agent 会话平铺成一列，按状态排好，第二行写项目和工作区。

### English

- A "Projects | Running" switch above the sidebar's project list: Running lays out the agent sessions of every project in one list, sorted by status, with the project and workspace on the second line.

## 0.1.17

- 技能页新增「检查更新」：查出 npx skills 装的技能哪些有新版本，列表里标出来，可以只看它们，详情里的更新按钮跟着变醒目。
- 安装技能先读出来源里有哪些技能再勾选，已经装过的会标出来；没装 Node.js 时提示安装。
- 安装、更新、删除技能改在对话框里的终端运行，跑完当场显示结果并刷新列表，不用切走。
- 技能详情标出触发方式（自动或手动）和经软链读到的路径，能直接打开来源网页；列表可以用上下键切换。
- 新增 MCP 分页：集中查看 Claude、Codex、Grok、Cursor 配置的 MCP 服务，每家是否用上、从哪个文件读到、怎么启动、用过几次，环境变量只显示名字。

## 0.1.16

- 新增技能管理：侧栏「技能」页集中查看 Claude、Codex、Grok、Cursor 装的技能，每家是否生效一目了然，可以搜索、按 agent 筛选、按用量排序；详情里有跨会话的使用次数和最近一次使用时间。
- 技能可以按 agent 单独开关，改配置文件前弹框列出要改的文件和 diff，确认后才写。
- 用 `npx skills` 安装、更新、删除技能；文件栏新增「技能」页签，看项目里的技能，也能新建项目技能。
- 技能体检：找出断掉的链接、重复的副本、多余的链接和锁文件里缺的条目，链接可以一键移到废纸篓。
- 派出去的 Cursor worker 不再卡在工作区信任框上。
- Markdown 预览里的行内代码改用强调色文字和代码块底色，和手机端一致。

## 0.1.15

- 任务汇报后可以接着给同一个 worker 追加任务：任务页「追加任务」，agent 用 `posse task send`。派发任务的 agent 派完不再干等结果，用户随时能插话。
- Claude、Codex、Cursor 忙着的时候也能收到任务消息，在两次工具调用之间读到，不用等它停下来。
- 文件栏按文件类型显示图标，认得 Flutter、iOS、Android、Vue 工程和 Xcode 的包目录；侧栏项目下的主工作区改用房子图标。
- Markdown 预览重新排版：文件开头的 YAML 画成属性列表，`[[名字]]` 可以点，代码块不折行、左右滚动；切走再回来保留滚动位置；预览和历史页的对话可以单独调字号。
- 网页标签 ⌘R 刷新、⇧⌘R 强制刷新，可以切到手机预览。
- 技能与工具面板新增网址一组，列出访问过的网址和网页搜索，可以只看网址；出错的 MCP 调用不算次数、标成失败；技能识别更准，搜一下技能文件不再算用了一次。
- Codex 自己设了 developer_instructions 时，编排说明接在后面，不再把它顶掉。
- 同一份数据只开一个窗口；空工作区页窗口窄时启动格分行；标签栏的「+」跟着标签走。

## 0.1.14

- 终端可以左右分屏：终端里按 ⌘D 把当前终端放到右栏，⌘] 或 ⌘[ 换到另一栏，⇧⌘D 关闭分屏；标签右键「在右侧打开」。拖中间的线调宽，松手后两边只重排一次；重开窗口分屏还在。
- agent 能用 `posse web` 打开、查看和操作 Posse 里的网页标签：列出页面上的按钮和输入框、填表、点击、截图、看控制台输出（给 agent 的说明在 `posse web guide`）。
- 改动页可以按目录分组查看，目录能收起、整个勾选和回滚。
- Markdown 预览里的 mermaid 代码块画成图。
- 文件预览和图片 diff 支持动图，更多格式的图片能打开。
- 看过的本轮完成不再显示状态图标。
- Codex 里自己发的消息不再是深灰底。
- 续接的 Codex、Cursor 会话在第一轮对话之前，技能与工具面板也能找到会话。
- 连着改界面设置时，设置文件不会再写坏。

## 0.1.13

- 终端里被换行的长路径和网址按整条识别：终端自动折行的、Codex 在 `/` 后自己换行的都算，悬停、点击哪一行都打开完整的链接。
- 终端里的文件路径 ⌘ 点击直接在文件标签里打开并跳到行号，目录在文件栏中显示；⇧⌘ 点击交给系统，文件用默认程序打开，目录在访达中打开。
- 设置「通用」新增「终端链接」：可以改成单击直接打开、⌘ 点击弹卡片，也可以让 ⌘ 点击和 ⇧⌘ 点击互换。
- 设置「通用」新增「选中即复制」：在终端里选中文字、松手就复制。
- 终端标签右键可以复制引用（贴给 agent 的一行说明），以及终端、任务、会话的 ID。
- Dock 图标的角标显示待处理和未读会话数；设置里可以关掉通知和角标。

## 0.1.12

- Codex 忙着的时候在终端里滚动鼠标滚轮，输入框里不再冒出一串 `[<64;53;8M`。

## 0.1.11

- 终端里可以查找：⌘F 打开查找栏，⌘G、⇧⌘G 在命中之间跳转，命中会高亮；agent 的终端搜不到时，可以一键跳到历史页按同一个词搜会话。
- 文件栏顶部加「定位当前文件」（⌥F1）和「全部折叠」；Markdown 的源码、预览切换改成图标。
- 工作区目录在打开文件栏之后才创建的，文件树也能读出来。
- 打开几 MB 大文件的 diff 不再让 Posse 占用上 GB 内存，关掉后内存也会降回来。
- 终端持续输出、辅助功能类工具读过窗口之后，Posse 窗口更省内存；窗口隐藏或最小化时不再统计终端的内存。

## 0.1.10

- 终端里的网址可以在 Posse 里打开：单击弹出卡片，可以在 Posse 中打开、在浏览器中打开或复制；⌘ 点击直接在 Posse 里打开，⇧⌘ 点击交给默认浏览器。
- 网页在文件标签里显示，用系统的 WebKit：有后退、前进、重新载入和地址栏，本机和局域网地址自动补 http://，页面里新开窗口的链接在旁边再开一个标签；打不开时显示原因，可以重新载入。
- 文件路径的卡片也把「复制路径」换成路径后面的复制图标。
- 侧栏项目的图标可以自定义：右键选「更换图标…」，填 emoji、一两个字或选一张图片，手机首页同步显示。
- 窗口自动更新常驻进程时，如果正好已有一次更新在进行，不再报错。

## 0.1.9

- Git 分支比较：每栏有自己的搜索框，按提交信息、作者或哈希筛选；⌘ 点、⇧ 点可以多选提交，一次 Cherry-pick 多个，按提交先后应用。Cherry-pick、交换、刷新挪到上一栏标题旁，交换换成图标，中间的分隔改成细线。
- 文件树、改动、提交和比较里的文件照 WebStorm 按 Git 状态上色：修改蓝、新增绿、删除灰、未加入 Git 和冲突红，含改动的目录也标蓝。
- 会话的图片面板顶部分成「生成」「粘贴」两页切换。
- JSON 文件的「格式化」换成花括号图标。

## 0.1.8

- 设置里新加「快捷键」：Posse、终端和编辑器的快捷键都列在这里，可以按名称或按键搜索，点一下重新录、加一组或恢复默认。
- Markdown 预览和 Annotate 里 ⌘F 可以查找，回车、⌘G 跳到下一个，命中会高亮。
- JSON 文件的顶栏有「格式化」（⇧⌥F），按原来的缩进重排，能撤销。
- 文件树里的符号链接换成带箭头的图标，悬停显示指向哪里。
- 分支弹窗里更新项目、更新分支、删除分支后弹窗不再关掉，结果就地刷新。

## 0.1.7

- 重新打包或更新 Posse 后，已经开着的终端访问桌面、文稿等目录不再被系统拒绝：常驻进程改从 Posse 的一份副本运行，换包不影响它和它开的终端。
- 重启后未恢复的终端保留原来的名字，「未恢复」改成状态图标。
- 完成未读的提醒改由常驻进程记，关掉窗口再打开、在手机上看过都会同步。
- Git 分支比较的顶栏加了 Cherry-pick，界面里的「拣选」统一叫 Cherry-pick。
- Git 操作记录按操作分行显示结果图标，重复的自动 Fetch 合成一条。
- 技能与工具的时间线里，技能、MCP、命令行各留最近 300 条，命令行用得多时不再挤掉技能。
- 配合手机端新版：对话页显示 agent 正在输出的内容，首页同步等待任务、启动中、完成未读和未恢复状态，会话页能看技能与工具。

## 0.1.6

- 重启电脑或常驻进程后，上次的终端还在：侧栏和标签栏照常列出，标着「未恢复」，切到它时才拉起，agent 接着原来的会话，普通终端在原来的目录重开（之前的输出不保留）。设置 › 通用 › 恢复终端 可以改成启动时全部恢复。
- 在 Posse 外面挪走或删掉了目录的工作区会标出来，可以重新指定目录，或从 Posse 移除。
- 从别处加进来的 worktree 在侧栏和标题显示它当前的分支。
- 设置里可以把右侧文件栏的开关改成所有项目共用。
- 文件列表读取失败后隔一会儿再试，不再反复报错。
- Markdown 预览的列表圆点更大，和首行对齐。
- Git 日志的选中和悬停底色改成内缩圆角，三栏列表行距统一；分支菜单的重要操作加了图标。
- 窄窗口里空状态的说明卡片跟着变窄，不再盖住左边的列表。

## 0.1.5

- 设置 › Agent 可以单独关掉某家 agent：关掉后新建会话、派发任务、新建工作区和手机里都不再列出它，也不能从历史里恢复它的会话；在终端里自己敲命令照样能用。
- 设置 › Agent 可以整个关掉套餐用量：关掉后不再读取、查询，底栏和手机首页都不显示。
- 设置 › 外观可以隐藏侧栏项目行的分支和路径、工作区行的分支，只留名字。
- 侧栏顶上的任务、历史、手机固定不动，只有项目列表跟着滚动。
- 侧栏底部的"已更新""已就绪"和报错提示换成带图标的淡底卡片，和项目列表分得开；"已更新"的提示可以先收起，齿轮旁留一个圆点提醒还没重开。

## 0.1.4

- 侧栏会话行和顶部标签排法一致：最左是状态，接着 agent 图标和名字，字和图标都小一档；名字有空位时完整显示，不再提前截断。
- 侧栏、标签栏和状态栏两头的间距统一，和左上角的红绿灯对齐。
- 切换标签时文字不再跳动：选中的标签只换底色和文字颜色，不再加粗。

## 0.1.3

- 手机看桌面更清楚：直连时起步码率提高到原来的两三倍（照 Moonlight 的默认值）；画面停下后自动把最后一帧补清楚，滚动、打字停下来文字不再糊着。
- 画面一变时的一个大帧不再被当成网络拥堵，没丢包的直连不会被降码率。

## 0.1.2

- Git 更新项目时，本地改动取回有冲突不再报"更新失败"：照 WebStorm 打开改动页，横幅说明冲突文件、怎么解决，解决完可以确认删掉留下的储藏；没能取回时提示去储藏里手动应用。

## 0.1.1

- 打开新版本时，如果还在运行的常驻进程是旧版本、读不到项目，会自动把它换成新版本，终端不断；换不了时提示到设置 › 关于 重启常驻进程。

## 0.1.0

- 第一个经公证的版本，装在「应用程序」里之后会自动更新。
