# 手机端更新内容

每个版本一节，标题是 `## <版本>`：发布 iOS、安卓安装包时这一节写进 latest.json 和安装页，App 首页提示更新时显示它。
一节里先写中文条目，再在 `### English` 小节里写对应的英文条目：中文条目写进 latest.json 的 `notes` 和安装页，英文条目写进 `notes_en`。

## 0.2.11

- 统一移动端活跃会话、机器人停靠栈与预发送队列（配合桌面端 `0.2.11`）：接入预发送草稿排队、多级任务树与任务跳转，统一机器人主对话与飞书群对话界面，收口排队托盘仅显示待发草稿并避免与正文重复，修复任务清单帧键名、旧版服务端降级与界面溢出问题。
- 优化斜杠常用片段面板与会话交互：斜杠面板默认置首「片段」页签并支持长按拖动排序，Agent 终端工具栏隐藏重复的独立片段键，会话详情悬浮小蜜蜂新增亮起前段翅膀扑翼动画。
- 修复会话附件、上下文与历史分页稳定性：补齐 Grok/Codex 转录路径互认与在途附件配额保护，修复附件入队与生命周期管理、上下文明细、历史分页拉穿、卡片表格排版及画中画恢复，并将终端存活态收口至订阅流以即时同步新建会话标签。

### English

- Unified active sessions, bot dock stacks, and pre-send queuing (paired with desktop `0.2.11`): added pre-send draft queuing, nested task trees, and task jump links, unified Bot Main Chat and Feishu group chat views, scoped the queue tray to unsent drafts without duplicating message bodies, and fixed task-list frame keys, older-daemon fallbacks, and layout overflows.
- Polished the slash snippets panel and chat interactions: put the Snippets tab first in the slash panel with long-press drag reordering, hid the duplicate standalone snippet button in the Agent terminal toolbar, and added a wing-flap animation on the floating bee button when lighting up in chat details.
- Fixed attachment, context, and history paging reliability: added Grok/Codex transcript path recognition and in-flight attachment quota guards, fixed attachment enqueueing and lifecycle handling, context breakdowns, history pagination overshoot, card table layout, and PiP restoration, and moved terminal liveness onto the event stream for instant new-tab sync.

## 0.2.10

- 接入传输层高优分片调度与历史列表游标分页（配合桌面端 `0.2.10`）：优先调度高频交互分片，减少大消息阻塞界面，并优化长历史列表的翻页加载速度。
- 优化会话、讨论与提交历史的预加载与锚定翻页：机器人会话短首屏支持自动补页与顶边过滑预加载，修复滑窗循环、动画俯冲与分屏串态问题。
- 对齐桌面端 `0.2.10` 对话样式与暗色对比度：提亮默认深色主文字对比度，优化行内代码配色，统一本地文件链接为前置类型图标 + 等宽天蓝字，并将 SVG 预览棋盘格颜色收口至主题色板。
- 清理已退役群聊、小队与跨机器人协作残留界面，精简导航与设置项。

### English

- Added prioritized transport chunk scheduling and cursor-paginated history lists (paired with desktop `0.2.10`): prioritizes interactive chunks so large payloads do not stall UI actions, and speeds up paging through long history lists.
- Improved preloading and anchored paging for chats, discussions, and git history: added automatic short first-screen backfill and top overscroll preloading in bot chats, fixing sliding-window loops, animation dives, and split-pane state leaks.
- Aligned chat typography and dark-mode contrast with desktop `0.2.10`: brightened default dark body text, refined inline code colors, unified local file links to leading file icon + monospace sky-blue text, and moved SVG preview checkerboard colors into `PosseColors`.
- Removed retired group-chat, squad, and cross-bot collaboration UI remnants.

## 0.2.9

- 补齐机器人主聊天等待态反馈并收敛讨论卡片（配合桌面端 `0.2.9`）：当 Grok 等代理终端停在提问确认或交互等待态时，机器人主聊天会显示待办状态、未处理筛选与等待卡片，点卡片可直接跳到对应终端处理；同步补齐讨论卡片的外部工具审批标识并收敛卡片视觉。
- 常用片段新增管理模式并接入斜杠快捷面板：常用片段列表增加管理模式开关，避免日常点选误触发编辑，输入 `/` 即可在快捷面板中快速插入常用片段。
- 文件查看器支持 SVG 预览与源码切换：在手机端打开 `.svg` 文件时可直接渲染矢量图预览，并一键切换到文本源码查看。
- 优化远程桌面双指滚动与缩放手势判定：区分双指平行滚动与捏合缩放意图，减少远程桌面双指滚动时误触发缩放的问题。

### English

- Added live waiting feedback in Bot Main Chat and refined discussion cards (paired with desktop `0.2.9`): when Grok or other agent terminals pause for interactive confirmation, Bot Main Chat shows live waiting status, an attention filter, and a waiting card that jumps straight to the worker terminal; added external tool approval badges and cleaned up discussion card styling.
- Added snippet manage mode and slash quick-panel integration: added a manage-mode toggle to prevent accidental edits while picking snippets, and wired snippets into the `/` quick panel for fast insertion.
- Added SVG preview and source toggle in the file viewer: opening `.svg` files on mobile now renders a vector preview with a one-tap switch to source view.
- Improved Remote Desk two-finger scroll and pinch-zoom gesture discrimination: better separates parallel two-finger scrolling from pinch zooming so scrolling no longer triggers accidental zoom.

## 0.2.7

- 终端草稿栏与对话页未发送草稿持久化保持：切换标签、退后台或重启 App 后自动保留尚未发送的输入草稿，不再丢失编辑中的内容。
- 修复连接唤醒与远程桌面输入稳定性（配合桌面端 `0.2.7`）：修复 `PosseLink.wake` 在旧连接断开、替换或关闭时永久挂起与 `resuming` 锁死；修复远程桌面输入编码遇到孤立 UTF-16 代理项导致后续输入包永久作废；配合桌面端修复后台停写空转、终端与标签事件流停写门禁及超 64 KiB 尾行导致的历史重推问题。
- 修正飞书个人分身消息归属展示：区分本人直接发出的指令与个人分身代答消息的气泡标识，避免本人指令被误标为分身消息。

### English

- Added persistent unsent drafts for terminal and chat inputs: switching tabs, backgrounding, or restarting the app now preserves unsent text in both the terminal draft bar and chat composer.
- Fixed connection wake-up and Remote Desk input reliability (paired with desktop `0.2.7`): fixed `PosseLink.wake` hanging indefinitely or deadlocking `resuming` when an old connection drops, is replaced, or closes; fixed lone UTF-16 surrogates in Remote Desk input encoding corrupting subsequent packets; paired with desktop fixes for background pause-write spin loops, terminal/tab event pause-write gates, and >64 KiB trailing-line history replays.
- Refined Feishu personal persona message attribution: distinguished direct instructions from the owner versus persona replies so owner messages are no longer mislabeled as persona messages.

## 0.2.6

- 升级远程桌面热暂停与先建后断续接（配合桌面端 `0.2.6`）：支持远程桌面热暂停、无闪烁恢复与跨连接 rekey；主控连接与聊天改用先建后断重连并拆分移动端 QUIC 配置，新增服务端后台停写与终端增量续接；修复前后台切换推送丢失、桌面清理 busy 竞态与 iOS 解码自愈。
- 优化终端操作、小窗手柄与安卓图形兼容：终端快捷键栏新增内置空格键用于多选勾选；终端悬浮手柄改为无框像素小蜜蜂与六边形关闭钮，对齐小窗恢复胶囊内边距；安卓 OpenGLES 及海思机型回退 Skia，避免混合合成退后台黑屏。
- 精简提示词片段并清理旧版角色字段：优化提示词片段交互并同步机器人；移除讨论成员旧版 `role` 字段与对应表单输入。

### English

- Upgraded Remote Desk hot-pause and make-before-break reconnects (paired with desktop `0.2.6`): added Remote Desk hot-pause, flicker-free resume, and cross-connection rekey; switched host and chat connections to make-before-break reconnects with split mobile QUIC settings, server background pause-write, and incremental terminal resume; fixed foreground/background push drops, desk cleanup busy races, and iOS decoder self-healing.
- Refined terminal controls, floating handle, and Android rendering compatibility: added a built-in Space key to the terminal shortcut bar for multi-select toggles; updated the floating handle to a frameless pixel bee with a hexagonal close button and aligned PiP restore pill padding; enabled Skia fallback on Android OpenGLES and HiSilicon devices to prevent backgrounding black screens.
- Streamlined prompt snippets and removed legacy role fields: simplified prompt snippet interactions with bot sync, and removed legacy discussion member `role` fields and form inputs.

## 0.2.5

- 补齐 4 档权限与工作区沙箱徽标（配合桌面端 `0.2.5`）：首页机器人行、操作菜单与讨论成员行同步显示只读、需审批、工作区与自动权限档位徽标。
- 桌面小窗新增锁屏一键登录电脑：远程桌面小窗检测到宿主机锁屏时，支持一键填充密码登录电脑。
- 修复终端切换会话弹框底部安全区显示：让终端切换会话弹框列表延伸至底部安全区，消除底部留白截断。

### English

- Added four-tier permission and workspace sandbox badges (paired with desktop `0.2.5`): Home bot rows, action sheets, and discussion member rows now display Read-only, Ask, Workspace, and Auto policy badges.
- Added one-tap lock-screen sign-in in the Remote Desk mini-window: when the host Mac is locked, the floating desktop PiP window lets you sign in with one tap.
- Extended the terminal session switcher sheet into the bottom safe area: the session list now scrolls cleanly through the bottom inset without clipping.

## 0.2.3

- 修复后台 worker 终端误判结束：仅在收到终端退出事件或服务端确认状态已退出时标记结束，避免查看运行中任务终端时误显已结束状态。
- 统一机器人会话附件托盘与倒序定底（配合桌面端 `0.2.3`）：对齐机器人会话附件托盘交互与倒序贴底滚动，在关闭确认弹窗中补齐会话标题，并清理旧多成员讨论界面残留。

### English

- Fixed false exit detection on background worker terminals: terminals are now marked exited only on real exit events or server-confirmed exited status, avoiding spurious ended states while viewing running worker terminals.
- Unified bot-chat attachment tray and reverse bottom-anchoring (paired with desktop `0.2.3`): aligned bot session attachment trays and bottom-anchored message lists, added session titles to close confirmation dialogs, and removed remaining legacy discussion UI code.

## 0.2.1

- 升级加密链路压缩、重连退避与发送去重（配合桌面端 `0.2.1`）：支持经能力协商的端到端加密前 `raw deflate` 压缩（含 8 MiB 明文上限、防解压炸弹校验与异常降级熔断），为短命断连保持指数退避并修复 WebSocket 连接上下文超时；统一各端发送编码与间隔策略，支持 `terminal.send` 请求去重与失败安全重试。
- 降低对话页发热耗电并优化远程桌面触控：切断对话页根组件树无关重建、后台离屏动画唤醒与满帧脉冲刷新；消除远程桌面触控板抬指漂移与批处理零间隔增益尖峰。
- 优化附件输入与日常交互稳定性：统一输入区附件托盘并缩短电脑端上传临时路径；修复冷启动闪屏卡死、网址工具展示遗漏、权限审批竞态、机器人未读铃铛与子行实心图标状态，以及讨论室图片识别与滚底对齐偏差。

### English

- Added negotiated E2EE compression, reconnect backoff, and send deduplication (paired with desktop `0.2.1`): introduced capability-negotiated pre-encryption `raw deflate` compression (with an 8 MiB plaintext cap, decompression bomb guard, and fallback circuit-breaker), preserved exponential backoff across short-lived drops, and fixed WebSocket connect context timeouts; unified cross-client send encoding and pacing with `terminal.send` request deduplication and safe retries.
- Reduced chat-page thermal/battery drain and refined Remote Desk trackpad input: eliminated root widget tree rebuilds, offscreen animation wakeups, and full-frame pulse redraws while hidden; fixed Remote Desk trackpad finger-lift drift and zero-dt batch gain spikes.
- Unified composer attachments and fixed startup/session UI bugs: consolidated the input attachment tray with shorter host upload temp paths; fixed cold-start splash hangs, omitted URL tool cards, permission approval races, bot unread bell and solid sub-row icon states, and discussion room image detection and bottom-scroll alignment.

## 0.2.0

- 重构首页机器人列表并聚合运行中任务终端（配合桌面端 `0.2.0`）：移除底部「其他机器人」双列抽屉，改为全部机器人直接平铺为可独立展开/收起的子树，支持长按快捷菜单与单行紧凑子行；运行中且未置顶的带角色任务终端自动聚合到对应机器人名下（定时任务改用定时图标并隐藏 `[Schedule]` 前缀），项目卡片不再重复展示，「运行中」页签保持完整可见；修复选具体工作区新建并行会话与切换工作区的网关参数校验。
- 新增讨论附件断点续传与记忆安全追加：支持讨论附件续传状态查询、活跃续期清理与断连/交接重启期间无损续发；角色记忆追加改走服务端 `append` 去重模式，同步补齐讨论与机器人记忆 RPC 支持。
- 升级远程桌面小窗与终端快捷栏体验：远程桌面小窗支持显示 Mac 隐私屏保状态并快捷切换；新增「默认展开快捷按键栏」配置，并按草稿栏显隐自动联动键盘开关。

### English

- Redesigned the Home Bots list with running bot-task aggregation (paired with desktop `0.2.0`): removed the standby drawer in favor of a flat collapsible per-bot tree with compact single-line sub-rows and long-press quick actions; unpinned running role-bound task terminals now group under their bot (scheduled tasks use a schedule icon with the `[Schedule]` prefix stripped) without duplicating in project cards while staying visible in the Running tab; fixed workspace parameter formatting when creating parallel chats or switching bot workspaces.
- Added resumable discussion attachment uploads and safe memory appends: supports upload status probing, active TTL renewal, and lossless resume across disconnects or daemon handoffs; switched bot memory appends to server-side `append` mode with full mobile discussion/memory RPC support.
- Improved Remote Desk PiP and terminal keyboard controls: the floating desktop PiP now reflects Mac privacy screensaver state with a quick toggle; added a "Show shortcut key bar by default" setting and linked the keyboard toggle with draft bar visibility.

## 0.1.69

- 升级全局桌面小窗与终端单手操作（配合桌面端 `0.1.98`）：桌面小窗默认启用触控板模式并打通全屏/小窗光标交接，新增放下缩回体验；移除终端行尾微按钮并下移小幽灵，统一竖向 iOS 风格滚动条并修正安全区回注问题。
- 重构机器人会话详情与顶栏操作：顶栏切换为原始终端按钮并收拢重置入口，优化飞书同步展示，同时下线局域网协作、多 Agent 编队与旧多成员讨论界面。

### English

- Upgraded the floating desktop PiP window and one-hand terminal controls (paired with desktop `0.1.98`): enabled trackpad mode by default with cursor handoff and drop-to-shrink behavior; removed inline terminal row buttons, lowered the Ghost handle, unified iOS-style vertical scrollbars, and fixed safe-area inset propagation.
- Streamlined bot session details and top-bar controls: replaced the header toggle with a raw terminal switch and consolidated reset actions, refined Feishu sync presentation, and retired LAN collaboration, multi-agent squads, and legacy multi-member discussion views.

## 0.1.68

- 新增对话、讨论室与终端多选文件及媒体批量上传，并紧凑化会话与历史「更多操作」底部菜单，行尾 ID 按屏宽自适应展示。
- 升级远程桌面协议接收内核（配合桌面端 `0.1.97`）：抽离安卓与 iOS 纯协议内核与接收状态机并补齐四端共享二进制协议 Golden Vectors 校验，修复接收端乱序误记丢包并统一单调时钟延迟与计时。
- 优化终端输入体验：移除发送后自动收起键盘的干扰行为，并固定条件槽位 Key 彻底避免切换输入状态时键盘闪退。

### English

- Added multi-file and batch media uploads across Chat, Discussions, and Terminal, and streamlined the session/history More Actions bottom sheet with width-adaptive inline IDs.
- Upgraded the Remote Desk receiver core (paired with desktop `0.1.97`): extracted pure protocol and receiver state machines on Android and iOS backed by four-platform binary Golden Vectors, fixed false packet-loss counts on out-of-order packets, and unified monotonic-clock latency timing.
- Refined terminal typing UX: removed automatic keyboard dismissal after sending and stabilized conditional slot keys to prevent keyboard flashes or crashes.

## 0.1.67

- 配合桌面端 `0.1.96` 新增手机比例虚拟屏面板与终端 2D 桌面小窗悬浮：支持零重连全屏/小窗交接、5/120fps 动态帧率、底部「移窗」与「聚焦搜索」快捷胶囊及开启虚拟屏后的多显示器切换保留策略；修复全屏/小窗交接序号、关闭栅栏竞态、面板状态同步及聚焦拉起软键盘闪退问题。
- 优化安卓全屏沉浸与远程桌面渲染体验：启动闪屏与主题全面对齐 `edgeToEdge` 透明系统栏，退页即时卸载 `SurfaceView` 消除返回主页残留闪帧，修复远程桌面挖孔区黑边、返回主页抖动、`SurfaceView` 首次绑定与低版本边到边恢复。
- 优化终端小幽灵位置、上下文配额展示、远程桌面状态胶囊性能及首页机器人图标轮廓与视觉尺寸规范，并按内容底边不变量与实时贴底门控根治各 Agent 行尾微按钮跳动。

### English

- Paired with desktop `0.1.96` to introduce the phone-aspect virtual display panel and floating 2D desktop PiP in terminal: supports zero-reconnect fullscreen/PiP handoff, 5/120fps dynamic streaming, bottom Move Window and Focus Search quick capsules, and multi-display switch retention; fixed handoff sequencing, close-barrier races, panel state sync, and soft-keyboard crash on virtual display focus.
- Refined Android edge-to-edge visuals and Remote Desk rendering: aligned splash screen and theme with transparent `edgeToEdge` system bars, unmounted `SurfaceView` immediately on exit to eliminate home flash frames, and fixed notch-area letterboxing, back-to-home jitter, initial `SurfaceView` binding, and legacy Android edge-to-edge restoration.
- Improved Ghost handle positioning, context quota display, Remote Desk status pill performance, and Home bot icon consistency, and eliminated Agent inline action pill jitter using a content-bottom invariant with live bottom-pin gating.

## 0.1.66

- 新增移动端终端单手微交互套装：光标行热区防误弹键盘（±2 行保底 40pt 触控半径，自动避让鼠标跟踪 TUI 与回滚历史）及发送后 15 秒自动收起倒计时条；方案 2 智能焦点伴生底栏（常驻草稿默认单行多出 40px 视口，左侧 `⌘` 随时拉出快捷键栏，切入终端直输自动伴生快捷键栏并由 `✎` 无闪屏切回草稿）；光标行尾 24pt 毛玻璃自适应胶囊（`Enter ↵` / `Esc ⎋`）。
- 新增右侧「小幽灵」双模单手手柄并升级 `ContextMeter` 面板：静置 3 秒淡隐，短按展开无边框 5 项专属轨（切换活跃会话、看桌面、发图文件、看图、Git 改动），长按拖出按 Agent 定制的 7 键上下文弧环（中轴固定 `⇧Tab`/`^C`，滑回圆心取消）；顶栏上下文圆环 ≥90% 呼吸提醒，点开面板同屏查看上下文进度条与 5h/7d 套餐额度。
- 配合桌面端 `0.1.95` 支持远程桌面隐私屏保穿透与手机端保护标识快捷开关：状态胶囊显示保护状态，支持一键开启并在关闭前二次确认。

### English

- Added the mobile one-hand terminal micro-UX suite: cursor-row hotzone anti-mistap keyboard guard (±2 rows / 40pt touch floor, respecting mouse-tracking TUIs and scrollback) with a 15-second post-send auto-hide bar; Scheme 2 focus-companion bottom dock (single-row draft bar by default for +40px terminal height, leading `⌘` to toggle the key bar, automatic companion key bar on PTY focus with flicker-free `✎` back to draft); and a 24pt frosted inline adaptive pill (`Enter ↵` / `Esc ⎋`).
- Added the dual-mode right-edge Ghost handle and upgraded the `ContextMeter` sheet: fades after 3s idle, tap opens a borderless 5-item rail (Switch session, Desktop, Attach, Media, Git changes), and hold-and-drag opens a 7-key per-agent contextual radial ring (anchored `⇧Tab`/`^C` axis with center cancel zone); `ContextMeter` pulses at ≥90% and displays both session context progress and 5h/7d plan quota bars.
- Paired with desktop `0.1.95` to support remote desktop privacy screensaver passthrough with a mobile shield status badge and one-tap toggle.

## 0.1.65

- 优化终端静态滑动与翻看体验：主屏支持亚行像素级平滑滚动、底部补画行与 iOS 越界回弹（点击、长按选区、链接与拖动手把均同步亚行对齐）；备用屏（OpenCode / Codex）收敛无限边界惯性长尾，校准 OpenCode 滚轮步长并按输出节拍合批静默发送；移除无连字收益的 `ShapedRun` 统一走 Atlas 绘制并一次性拉伸对齐 `- = _ ~`，滑动或翻看历史期间推迟 Agent 停稳全量快照重订阅。
- 配合桌面端 `0.1.93` 支持 Kitty 终端内联图片与 `U+10EEEE` 虚拟放置渲染，覆盖 Claude Code、Antigravity 与 Codex 终端内联图片与图表显示。

### English

- Improved terminal scrolling smoothness across primary and alternate screens: added sub-cell smooth scrolling, bottom overscan row painting, and iOS overscroll bounce on the primary screen (with tap, selection, link, and handle hit-testing aligned to sub-cell offsets); bounded alternate-screen fling inertia, calibrated OpenCode wheel step, and added output-paced batched silent wheel sends; replaced zero-ligature `ShapedRun` paragraphs with direct Atlas rendering (with one-time horizontal stretch for `- = _ ~`) and deferred full snapshot resubscription while scrolling or reading scrollback.
- Paired with desktop `0.1.93` to support Kitty inline images and `U+10EEEE` virtual placements for Claude Code, Antigravity, and Codex terminal sessions.

## 0.1.64

- 配合桌面端 `0.1.92` 新增 OpenCode Agent 全链路支持：新建会话、模型选择、快捷命令、历史筛选与机器人配置均已支持 OpenCode，并同步接入精简 LobeHub AI 厂商标（模型选择列表按模型家族与提供商自动展示彩色/单色厂商标并适配深浅色主题）；将 Codex 主色块升级为官方紫蓝渐变彩标，将 OpenCode 主色块更新为极简方框标。
- 新增 `.jsonl` / `.ndjson` 逐行语法高亮与文件图标：支持文件浏览与 Markdown 围栏代码块按行高亮，单行异常符号不跨行污染后续记录。
- 优化日常浏览与连接体验：分支列表隐藏远端已删除且未检出的本地分支，精简多处页面冗余说明文案，并同步支持桌面端流式远程桌面 RPC 与隧道保活。

### English

- Paired with desktop `0.1.92` to add end-to-end OpenCode agent support across new sessions, model selection, quick commands, history filters, and Bots, alongside curated LobeHub AI brand icons in the model picker (color or theme-adaptive monochrome provider icons); upgraded the Codex tile to the official blue-violet gradient mark and updated OpenCode to the minimal frame mark.
- Added per-line `.jsonl` / `.ndjson` syntax highlighting and file icons for file previews and Markdown code fences so malformed tokens on one line never bleed into following records.
- Refined everyday navigation and remote connectivity: hid un-checked-out local branches already deleted on the remote, trimmed redundant UI copy, and aligned streaming Remote Desk RPC and tunnel keepalive with desktop.

## 0.1.63

- 终端画面与底部草稿框支持点击顺滑切换焦点：草稿框聚焦且软键盘弹起时，点按终端区域直接将焦点交接给终端直输，软键盘保持不落不闪（反向切回草稿框同理）；键盘开关按钮同步记忆最近使用的输入框，不再强行抢回草稿框。
- 配合桌面端 `0.1.83` 补齐讨论页跨端权限审批与第三方卡片展示：内嵌权限卡支持「允许 / 本会话允许同类 / 拒绝」并具备只读拦截与防连点保护；外部第三方卡片补全安全外链、元数据与降级回退展示。
- 优化首页机器人卡片与窄屏排版：对齐「机器人」标题行右侧计数与按钮纵轴，去掉子会话行左侧冗余灰圆点，飞书群改用与桌面端一致的官方三色飞书行内图标；同步适配窄屏与放大字号下的扫码底栏、消息与用量布局。

### English

- Seamless tap-to-switch focus between the terminal view and the bottom draft composer: tapping the terminal while typing in the draft bar hands focus directly to the terminal without dismissing or bouncing the soft keyboard (and vice versa), while the keyboard toggle remembers your last active input target.
- Paired with desktop `0.1.83` for cross-device permission approval cards (Allow / Allow for session / Deny with read-only gating and double-submit protection) and complete read-only external card rendering (safe HTTP links, metadata, and fallback text).
- Refined Home Bots card and narrow-screen layouts: aligned the Bots count with the right action axis, removed decorative bullet dots from sub-chat rows, switched Feishu groups to the official inline three-color Feishu icon matching desktop, and fixed narrow-screen / large-text wrapping on scan buttons, messages, and usage metadata.

## 0.1.62

- 配合桌面端 `0.1.82` 接入内置 Winkfold 矢量头像体系（6 套风格 118 款离线 SVG）：覆盖机器人、个人资料/协作成员、SSH 远端电脑与普通项目图标，按 ID 确定性分配默认头像并保留已有自定义上传与文字/Emoji；个人资料页改为点击大头像与图标优先操作栏，选择面板 6 套风格标签单屏完整展示。
- 精简首页机器人与延迟展示：修复机器人未读消息无法消除的游标与轮询竞态；移除「机器人」标题行多余的右侧箭头按钮，首个默认会话置顶展示为「主聊天」（其余未命名并行会话显示「新会话」），清理子行多余的项目标签与重复未读圆点；延迟栏取消常驻「直连/中转」字样，改为点击原地无抖动切换并在 3 秒后自动恢复数值。

### English

- Paired with desktop `0.1.82` to bring built-in Winkfold vector avatars (6 styles, 118 offline SVGs) to Bots, profiles/collaborators, SSH remote hosts, and project icons with deterministic ID-based defaults while preserving existing custom uploads and text/emoji icons; redesigned the Profile avatar controls into a tappable preview with an icon-first action bar and a single-row 6-style picker strip.
- Refined Home Bots and latency display: fixed the bot unread cursor and polling race; removed the redundant right chevron button on the Bots header, pinned each bot's first default session as "Main chat" (secondary untitled sessions as "New chat"), removed redundant workspace chips and duplicate unread dots; removed persistent direct/relay route labels from the latency bar in favor of jitter-free tap-to-toggle with 3-second auto-revert.

## 0.1.61

- 配合桌面端 `0.1.80` 升级首页机器人体验：首页置顶机器人卡片支持活跃展示与底部叠放头像折叠抽屉（展开 2 列紧凑卡片），支持多条并行会话展示、工作项目标签与新建并行会话，移除顶栏重复的机器人图标；新增首页派发关联会话树形展示。
- 升级机器人会话页：进行中执行卡片实时渲染原生流式草稿，顶栏为存活后台 Agent 提供一键终端入口，详情页支持切换绑定工作项目。
- 优化终端快捷体验与用量/配对：终端快捷命令键 `/` 默认前移至最前，命令与技能面板移除底部提示栏并延伸至底部安全区；支持 Grok 双分池用量展示并移除套餐内金额显示；配对码统一升级为 `posse://pair?code=…`（兼容旧 `orca://`）。

### English

- Upgraded Home Bots alongside desktop `0.1.80`: added a pinned Home Bots card with a collapsible stacked-avatar drawer (expanding into a 2-column card grid), multi-chat parallel session lists with workspace badges and new-chat creation, removed the redundant top-bar bot button, and added linked sub-session tree views on Home.
- Enhanced Bot Chat rooms: live streaming drafts now render inside active execution cards, the header provides a quick terminal button for live Agent workers, and room details support switching the bound workspace.
- Refined terminal quick commands, usage, and pairing: moved the `/` quick commands key to the front by default, removed the footer hint so the command/skills sheet extends into the bottom safe area, added Grok dual-pool usage without in-plan dollar amounts, and migrated pairing codes to `posse://pair?code=…` (with legacy `orca://` compatibility).

## 0.1.60

- 配合桌面端 `0.1.77` 上线「机器人（Bots）」1:1 直聊：原讨论列表升级为机器人直聊与飞书同事群视图并换用全新机器人图标，1:1 直聊与单机器人飞书会话支持免 `@` 直接发送与顶栏 `/new 换新` 重置上下文。
- 终端页按当前 Agent 新增快捷输入命令面板，并同步跨行选区去缩进复制、视觉高亮收紧与断行拼接优化。
- 精简设置页文案并移除多余说明行，修复窄屏会话顶栏宿主机电量显示。

### English

- Paired with Posse desktop `0.1.77` for 1:1 Bot direct chats: upgraded the list view to Bot direct chats and Feishu group sessions with a new robot icon, supporting direct messaging without `@` and `/new` context resets in the room header.
- Added an Agent-aware quick command palette to the terminal screen, and synced multi-line selection dedent copy, tightened selection highlights, and wrapped-line joining.
- Streamlined Settings copy by removing redundant descriptions and fixed host battery display in narrow session headers.

## 0.1.59

- 修复华为等安卓手机在终端直接输入时强制拉起安全键盘（锁死英文、无法切换中文且触发防截屏）的问题，并完善输入法组合态前缀补全提交及点击快捷键栏（`Tab`、`Enter`、`Ctrl+C`、清空等）时对未确认预编辑的按序收尾。
- 配合桌面端 `0.1.76`，在会话顶栏与主机详情页新增宿主机（电脑）实时电量与外接电源状态显示，未插电低电量时自动变色提醒，窄屏与放大字号下按整项自适应防溢出。

### English

- Fixed Android terminals (including Huawei devices) triggering the system secure keyboard—which locked input to English only and blocked screenshots—and improved IME composition commits on prefix completions as well as flushing or discarding uncommitted preedit text when tapping shortcut bar keys (`Tab`, `Enter`, `Ctrl+C`, Clear).
- Paired with Posse desktop `0.1.76` to display live host computer battery percentage and external power status in the session header and Host Details, with low-battery highlights when unplugged and overflow-safe layout on narrow screens and large text scales.

## 0.1.58

- 优化文件浏览与预览加载速度：新增按电脑隔离的文件树、目录与文本内容轻量内存缓存（带容量上限与内存压力自动释放），再次进入工作区「文件」页或已读文件时首帧直出并在后台静默刷新，展开目录不再被后台轮询阻塞；配合桌面端 `0.1.75` 进一步提速目录树加载。
- 升级套餐用量展示：详情页展示各家当前登录账号邮箱，首页用量卡片中 Codex 与 Claude 与 Antigravity 一致并排展示 5 小时与每周双窗口，避免短周期归零时掩盖已满的周额度。
- 同步桌面端自定义 Agent 排序与补齐各处筛选/选择入口的品牌图标；修复安卓系统软键盘在终端会话中删除键失效的问题。

### English

- Sped up file browsing and previews: added a bounded, per-computer in-memory cache (auto-cleared on memory pressure) for file trees, directories, and text files so reopening Files or recent files renders immediately on the first frame while refreshing quietly in the background, and expanding folders is no longer blocked by background polling; pairs with Posse desktop `0.1.75` for faster `files.tree` responses.
- Enhanced Plan Usage: displays the active account email in usage details and shows both 5-hour and weekly windows side-by-side for Codex and Claude on the Home usage card (matching Antigravity) so a reset 5-hour window never hides an exhausted weekly quota.
- Synced custom Agent ordering from desktop and added missing Agent brand icons across pickers and filters; fixed Android soft-keyboard Backspace not working in terminal sessions.

## 0.1.57

- 修复从空框获焦输入后键盘滑移光标失效的问题；终端草稿栏、聊天与讨论输入栏键盘右下角统一改为默认「发送」，长按右侧发送按钮可在光标处插入换行。
- 终端、聊天与讨论会话页拖动滚动时主动收起键盘（支持短内容与空讨论页），后台新输出到达时不误收起；终端长按选字浮条首位新增「填入输入框」，一键回填草稿框并聚焦编辑。
- 配合桌面端 `0.1.73` 支持直接预览工作区外绝对路径与 `~` 路径文件；点击文件夹链接（含无点号多段相对目录）直接进入轻量目录浏览页，支持钻入子目录与同目录图片左右翻看。
- 新增 `.html` / `.htm` 文件默认 WebView 预览模式，支持完整样式与交互脚本，并可在顶栏一键切换「源码 / 预览」。

### English

- Fixed keyboard cursor trackpad sliding failing when typing from an empty focused composer; unified Terminal, Chat, and Discussion composers so the keyboard action defaults to Send and long-pressing the right Send button inserts a newline at the cursor.
- Automatically dismiss the keyboard when dragging to scroll in Terminal, Chat, and Discussion screens (including short content and empty rooms) without dismissing on incoming output; added "To input" as the first action in the terminal selection bar to insert selected text straight into the draft composer.
- Paired with Posse desktop `0.1.73` to preview files outside the current workspace (absolute and `~` paths); tapping folder links (including bare multi-segment relative directories) now opens a lightweight directory browser with nested drill-down and swipeable media galleries.
- Added default WebView preview mode for `.html` / `.htm` files with full CSS/JS interactivity and a top-bar toggle between Preview and Source.

## 0.1.56

- 手机终端新增可拖动右侧滚动条：有回滚历史时滑动显现、停在历史中保持轻度可见并支持按住滑块快拖定位，自动适配深浅主题、电脑布局与键盘/草稿栏避让，备用屏幕下自动隐藏；同时同步桌面主题的终端光标配色并加入对比度保护。
- 终端快捷键栏「清空」键支持智能分流：草稿/语音栏可见且有内容时优先清空草稿（含语音转写完成未聚焦态），草稿为空或焦点在终端时清空远端终端；同时修复终端页与看桌面页偶现点「放下键盘」按钮失效的问题。
- 优化首页及列表交互体验：长按拖拽排序项目卡片时自动临时收起所有展开项目、落手后平滑恢复原展开态；去掉长按时的灰底选中框并将缩进移入点击热区内，同时换用更修长的文件夹图标。

### English

- Added a draggable right-edge scrollbar to the mobile terminal: reveals on scroll, stays subtly visible while reading scrollback, supports fast scrubbing, adapts to light/dark themes, PC layout, and keyboard/draft-bar avoidance, and hides on the alternate screen; also synced terminal cursor colors from desktop themes with contrast protection.
- Made the terminal key bar's Clear button smartly target the voice/draft bar when visible with text (including unfocused voice transcriptions) and fall back to clearing the remote terminal when empty or focused; fixed intermittent failures of the dismiss-keyboard button on Terminal and Remote Desktop screens.
- Refined Home screen and list interactions: dragging a project card now temporarily collapses all expanded projects for compact reordering and restores their prior state on drop; removed harsh gray press highlights on long-press rows, moved row indents inside the tap area, and updated folder icons to a cleaner silhouette.

## 0.1.55

- 配合桌面端 `0.1.68` 统一双端小尺寸加载动画为六边形流光样式，保持整体视觉与动效一致。

### English

- Pairs with Posse desktop `0.1.68` and unifies small loading indicators across desktop and mobile as a hexagonal shimmer animation.

## 0.1.54

- 配合桌面端 `0.1.67` 新增 Antigravity 与 Claude Code「后台等待」状态展示，在首页会话列表、顶栏会话切换条与终端界面清晰区分后台等待态。

### English

- Pairs with Posse desktop `0.1.67` to display the new Background Waiting status for Antigravity and Claude Code across the Home session list, top session bar, and terminal view.

## 0.1.53

- 首页会话列表支持长按拖拽混排排序（Agent 会话与普通终端自由混排），支持向左滑动快捷操作（固定 / 取消固定 / 关闭 / 打开）以及在项目与工作区行右侧一键快捷新建会话。
- 配合桌面端 `0.1.66` 隐私屏保穿透看桌面能力，Mac 开着隐私屏保时手机进入「看桌面」可直接穿透黑屏查看并操作真实桌面。

### English

- Added drag-to-reorder across mixed Agent and terminal sessions on the Home screen, swipe-left quick actions (pin, unpin, close, open), and one-tap `+` session creation buttons on project and workspace rows.
- Pairs with Posse desktop `0.1.66` Privacy Screen Saver passthrough so Remote Desktop seamlessly views and controls the real Mac desktop while the Mac screen stays covered.

## 0.1.52

- 看桌面支持外接硬件键盘默认直通 Mac 输入，并配合桌面端完善锁屏隔离、长按连发与修饰键状态协同。
- 融合 QUIC 与视频流 RTT，优化移动网络下的延迟探活与断线收敛体验。
- 同步桌面端将 Cursor CLI 合并至统一 Grok Agent，并移除已下线的 ZCode 集成。

### English

- Enabled direct pass-through to Mac for external hardware keyboards in Remote Desktop by default, paired with lock-screen isolation, key repeat, and modifier synchronization on desktop.
- Fused QUIC and video-stream RTT for faster latency probing and disconnect recovery over mobile networks.
- Synced with desktop changes merging Cursor CLI into the unified Grok agent and removing the retired ZCode integration.

## 0.1.51

- 看桌面支持自定义双指滚动方向，可在设置中按个人习惯切换自然滚动或传统滚动方向。
- 优化 iPhone Duo 桌面键盘布局与输入法切换体验；同步桌面端飞书分身角标与套餐用量排序，并移除主机详情中的开机自启项。

### English

- Added customizable two-finger scroll direction in Remote Desktop so you can switch between natural and traditional scrolling.
- Improved iPhone Duo desktop keyboard layout and IME switching; synced Feishu clone badges and Plan Usage ordering with desktop, and removed the startup launch toggle from Host Details.

## 0.1.50

- 支持 iPhone Duo 半折笔记本布局与折痕避让：展开与半折态自动避开折痕并适配屏幕比例，同步修正折叠方向锁边界、触控板缩放锚点与键盘遮挡问题。
- 完善手机看桌面交互体验：新增手势练习引导、隐藏找回、只读观察模式与常用系统快捷键，并配合桌面端优化奇偶恢复、长期参考帧与输入延迟。

### English

- Added iPhone Duo half-folded laptop layout with crease avoidance, plus fixes for fold orientation lock boundaries, trackpad zoom anchor, and keyboard occlusion.
- Improved Remote Desktop interactions with gesture practice, hide-and-recover controls, observe mode, and common system shortcuts, paired with desktop-side parity recovery, long-term reference frame, and input latency optimizations.

## 0.1.49

- 讨论页支持多选提问与附言弹窗：收到支持多选的提问时可同时勾选多个选项并补充说明，回复自动汇总提交。
- 修复终端退出 agent 后回退到电脑排版的问题，保持手机布局并修正电脑布局快照的写入时机。
- 套餐用量摘要卡片优先显示 Cursor 自家模型池（Cursor 模型），并在 Antigravity 详情标题旁展示套餐名称。

### English

- Discussions now support multi-select questions and an optional note sheet: select multiple options and add context before replying.
- Fixed an issue where exiting an agent in a terminal could revert from mobile layout to desktop layout, and corrected when desktop layout snapshots are recorded.
- The Plan Usage summary card now prioritizes Cursor’s own model pool (Cursor models), and the detail sheet shows the plan name next to Antigravity.

## 0.1.48

- 首页电脑列表现在可以手动同步主 Mac 的 SSH 远程机。已配对的电脑会显示「已配对」，点一下即可切换，长按可刷新连接信息。远程机更换密钥后可以重新配对，指向主 Mac 自身的 SSH 别名会自动隐藏。
- 改进 iPhone 和 iPad 的机型识别。配对时能识别 iPhone Duo、M3 iPad Air 等机型，尚未收录的新机型会显示硬件型号标识。

### English

- You can now refresh the host Mac’s SSH computers from the Home screen. Paired computers are marked in the list. Tap one to switch to it, or press and hold to refresh its connection details. You can pair a computer again after its key changes. SSH aliases for the host Mac itself are hidden.
- Pairing now recognizes more iPhone and iPad models, including iPhone Duo and iPad Air with M3. New models that Posse doesn’t recognize yet show their hardware identifier.

## 0.1.47

- 新增首页置顶「草稿」入口（`posse.chat.v1`，需搭配 Posse 0.1.59 或更新版本）：将聊天工作区固定置顶在项目列表最上方，行尾提供 `+` 按钮可直接按需创建草稿目录并启动会话，并在「运行中」视图与历史记录中同步展示草稿会话。

### English

- Added a pinned "Scratchpad" entry at the top of the home workspace list (`posse.chat.v1`, requires Posse 0.1.59 or later): keeps the chat workspace pinned above projects with a trailing `+` button to initialize the scratchpad directory on demand and launch sessions, and shows scratchpad sessions across the Running view and History.

## 0.1.46

- 支持 Agent 会话固定、休眠详情预览与原地恢复（`posse.pin.v1`，需搭配 Posse 0.1.58 或更新版本）：工作区列表与会话更多菜单新增「固定会话 / 取消固定」和「固定并关闭」入口，已固定会话关闭后以低占用休眠态保留在工作区；点开休眠会话可直接查看历史对话并一键恢复运行，连接旧版电脑时自动兼容隐藏。

### English

- Added Agent session pinning, parked-session detail preview, and in-place resume (`posse.pin.v1`, requires Posse 0.1.58 or later): pin/unpin sessions or choose "Pin and Close" from the workspace list and session actions sheet to keep closed sessions parked in the workspace; tap a parked session to inspect its history and resume it in place, with automatic fallback on older hosts.

## 0.1.45

- 新建会话面板支持选择 Agent 模型、思考深度与快速模式（`posse.models.v1`，需搭配 Posse 0.1.57 或更新版本）：Agent 选择栏改为横向滚动卡片列，支持可搜索、可刷新与自定义 ID 的模型底部选择器、动态思考深度与快速模式切换芯片，按 Agent 本地记住配置并适配冷启动与跨电脑切换，连接旧版电脑时自动兼容隐藏。
- 支持通过主 Mac 一键发现、配对与原位刷新 SSH 远程主机（`posse.remote.v1`）：电脑列表新增主 Mac 的 SSH 远程机分组，底部配对面板支持密码输入、主机指纹确认与安全密钥触摸提示及预签发 QUIC 首连竞速，长按已关联远程机可一键原位刷新连接信息。
- 优化视觉与交互细节：统一顶栏返回键为 Reicon 图标、加粗三格信号图标，并对齐远程配对面板关闭按钮尺寸与密码输入属性。

### English

- Added Agent model, reasoning effort, and fast-mode selection in the New Session sheet (`posse.models.v1`, requires Posse 0.1.57 or later): horizontally scrollable agent cards, a searchable/refreshable model picker sheet with custom model ID support, dynamic effort and fast-mode chips, per-agent persisted preferences with cold-start and cross-host adaptation, and silent fallback on older hosts.
- Added one-tap discovery, interactive pairing, and in-place refresh for SSH remote hosts via a primary Mac (`posse.remote.v1`): grouped remote hosts in the computer picker, interactive password/fingerprint/security-key pairing sheet with pre-issued QUIC racing, and long-press in-place route refresh for linked remote hosts.
- Polished UI details: unified the top-bar back button with Reicon, thickened the 3-tier signal icon, and aligned the remote pairing sheet close button size and password input attributes.

## 0.1.44

- 统一文件与历史两个搜索 UI：共用单行 `38px` 吸顶搜索框（实时清除键、加载转圈与大字体单行横向滚动），文件页移除底部搜索弹窗改为就地卡片展示结果并支持长按保存与重试，同时修复短屏弹出键盘时的空态溢出。
- 协调三格 Wi-Fi 信号与上下文进度环：信号图标精简为 3 格（2 条扇形弧 + 底部圆点，1.5px 描边）并在首页、会话与看桌面统一 `Ic.small`（16px）尺寸，会话详情上下文进度环调为 `10.5px / 1.35px` 与同行图标粗细一致。
- 升级 18 枚 Reicon 24×24 圆润主族图标并柔化状态图形：将列表右箭头、关闭、刷新、相机、眼睛、指针、更新等 18 枚 18px 锋锐旧款替换为 Reicon 圆润主族，并将 `StatusHex` 与 `HexSpinner` 统一为圆角六边形。
- 终端默认快捷键栏新增内置 `⌥M`（Alt + M，排在 `⇧Tab` 后），方便一键触发追问。

### English

- Unified the Files and History search UI with a shared sticky 38px single-line search bar (live clear button, loading spinner, horizontal scroll for large text, and keyboard-safe empty/error states), replacing the Files search sheet with in-place result cards, long-press save, and retry.
- Harmonized the Wi-Fi signal icon and session context ring: simplified signal icons to 3 tiers (2 arcs + dot, 1.5px stroke) at a consistent `Ic.small` (16px) size across Home, Session, and Remote Desktop, and adjusted the context ring to `10.5px / 1.35px` to match adjacent status glyphs.
- Upgraded 18 sharp 18px icons (chevrons, close, refresh, camera, eye, pointer, update, etc.) to Reicon's native 24×24 rounded family and softened `StatusHex` and `HexSpinner` with rounded hexagon corners.
- Added built-in `⌥M` (Alt + M) to the default terminal key bar right after `⇧Tab` to trigger follow-ups quickly.

## 0.1.43

- 重构「主机详情」页：新增连接线路与延迟行，移除顶栏手动刷新键改用下拉刷新与 10 秒静默刷新，完整版 macOS 隐藏无头自启项，资源视图拆分为总内存概览与按工作区分组的可展开终端卡片（支持显示会话标题、打开与关闭会话，并优化右边缘对齐与大字体适配）。
- 改版延迟信号与看桌面状态胶囊：信号图标更换为 3 弧扇形 Wi-Fi 样式并统一显示 `Nms`（直连省略线路后缀，非直连追加线路名），覆盖首页顶栏、会话详情与看桌面状态胶囊；看桌面状态胶囊改为单行展示延迟与实时 FPS / 静止状态，会话详情上下文进度环粗细对齐相邻图标。
- 优化多处界面与图标细节：终端页移除顶栏、草稿栏与快捷键栏多余细分隔线并精简 Antigravity 更多菜单；文件树文件夹图标统一桌面端轮廓；首页历史入口与历史空态改用时钟图标；套餐用量顶部刷新按钮与积分明细行样式统一；校准横竖屏、相机、预览、信息、断链与显示器等多处 Reicon 图标居中与线宽。

### English

- Redesigned the Host Details screen: added a Connection (route and latency) row, replaced the top refresh button with pull-to-refresh and 10s silent auto-refresh, hid headless autostart controls on full macOS editions, and split Resources into a total-memory summary plus per-workspace expandable terminal cards with readable session titles, Open/Close actions, flush right-edge alignment, and large-text layout safety.
- Updated latency indicators and the Remote Desktop status pill: switched signal icons to a 3-arc Wi-Fi wave style showing `Nms` (omitting "Direct" and appending route labels only when relayed or over Tailscale) across the Home top bar, session header, and Remote Desktop pill; streamlined the Remote Desktop status pill into a single row with latency plus live FPS / Still status, and aligned the session context ring stroke with adjacent icons.
- Refined UI and icon consistency: removed extra hairline dividers on the Terminal header, draft bar, and key bar and streamlined Antigravity's More sheet; unified file-tree folder outlines with the desktop app; switched Home history and empty-state icons to the clock icon; aligned the Plan Usage refresh button and inline credits action; and recentered/normalized Reicon strokes across portrait/landscape, camera, eye, info, link-off, and display icons.

## 0.1.42

- 重构全量通用 UI 图标为 Reicon 描边图标库（24×24 透明外框、18px 光学基准网格、1.5px 统一线宽），并全局启用内置 Geist / GeistMono 字体（中文回退系统苹方，保留 Agent 品牌色块、状态图形与彩色文件类型图标）。
- 适配 iPhone Duo 折叠屏展开内屏与横屏宽屏显示：使用 iOS 27.1 SDK 构建并统一全部底部弹出面板与确认框撑满可用宽度，不再在宽屏下缩成 640pt/480pt 居中窄框。

### English

- Replaced all general UI icons with normalized Reicon outline icons (24×24 transparent frame, 18px optical grid, 1.5px stroke) and enabled bundled Geist / GeistMono fonts globally (with system CJK fallback, while keeping Agent brand tiles, status glyphs, and colored file type icons).
- Adapted unfolded iPhone Duo and wide landscape layouts: built with the iOS 27.1 SDK and unified all bottom sheets and confirmation sheets to span the full available width instead of capping at 640pt/480pt.

## 0.1.41

- 适配 Linux 与无头服务端节点并新增「主机详情」页（从电脑列表进入）：按平台区分服务器/Mac 图标与标签，自动隐藏无头与 Linux 主机的「看桌面」入口；支持查看主机平台、形态、版本、PID、运行时长、各终端内存明细与可展开进程组，以及在线开关托管无头节点的开机自启（需搭配 Posse 0.1.55 或更新版本）。
- 统一全量底部弹框与会话顶栏样式：关闭会话、忘掉电脑、压缩上下文、切分支等确认框统一改为底部滑出面板，所有底部弹框均与套餐明细一致延伸底色至屏幕底部安全区并避让 Home Indicator 与软键盘；会话详情与历史详情顶栏的 Agent 图标缩小并与标题同行垂直居中，移除右下角连接状态小圆点。
- 文件浏览与代码查看新增鸿蒙 ArkTS（`.ets`）图标与语法高亮；首页 Antigravity 套餐卡片仅展示主力短期与周期窗口，套餐明细同步按池分组显示。

### English

- Added Linux and headless server support plus a new Host Details screen (from the computer picker): distinguishes server vs. Mac icons and tags, hides Remote Desktop on headless/Linux hosts, displays host platform, edition, version, PID, uptime, expandable per-terminal memory and grouped process breakdowns, and provides an online startup-service toggle for managed headless hosts (requires Posse 0.1.55 or later).
- Unified all bottom sheets and streamlined the session detail header: converted all confirmation prompts (close session, forget computer, compact context, switch branch, etc.) to bottom sheets, aligned every modal sheet with the Plan Usage sheet so backgrounds extend seamlessly into the bottom safe area while padding avoids the Home Indicator and soft keyboard, and shrunk the Agent icon inline with the title while removing the corner connection dot in Chat, Terminal, and History headers.
- Added HarmonyOS ArkTS (`.ets`) file icons and syntax highlighting in Files, and updated the Antigravity usage card to show primary short and cycle windows only with grouped pools in Plan Usage details.

## 0.1.40

- 修复 iOS 界面中英文混排字重割裂与副标题偏细发虚的问题：iOS 全局界面字体统一使用系统内置 `PingFang SC`，与等宽代码字体独立、不影响安卓端。

### English

- Fixed iOS mixed Chinese/Latin font weight mismatch and overly thin subtitles by setting iOS global UI font family to built-in `PingFang SC` (keeping monospace code fonts and Android unchanged).

## 0.1.39

- 语音识别改为输入框内联交互（覆盖终端草稿栏、对话页与讨论页）：移除上方独立预览框，识别文字直接流式显示在输入框内，右侧显示柔和的小声波动画与取消/完成键，输入栏单行高度保持不变、零跳动。
- 新增按住说话手势：输入框为空时长按输入框即可直接说话（松手完成转写、上滑取消，参考微信输入法），有文字时长按仍完整保留系统选字与移动光标；麦克风按钮同时支持轻点免手按与长按说话。

### English

- Redesigned voice recognition as an inline in-field experience across the Terminal draft bar, Chat, and Discussions: removed the floating preview box above the composer, streams recognized text directly inside the input box, and shows a subtle mini sound-wave animation with cancel/finish controls on the right at the exact same row height.
- Added hold-to-talk gestures: long-press an empty input box to speak (release to transcribe, slide up to cancel), while non-empty fields keep native cursor and text selection untouched; the mic button also supports both tap (hands-free) and long-press hold-to-talk.

## 0.1.38

- 修复初次进入终端时常驻语音与草稿输入栏会短暂遮挡底部会话内容的问题：常驻模式下直接预留单行基准高度并关闭入场滑动动画，多行输入与键盘弹出仍保持不改变终端尺寸。

### English

- Fixed the persistent voice & draft bar briefly overlapping the bottom of a terminal session on initial entry: reserves the single-line bar height directly in the terminal viewport and skips the entry slide animation, while keeping multi-line expansion and keyboard lift free of PTY resizes.

## 0.1.37

- 终端「常驻语音与草稿输入栏」（设置 › 终端）改为默认开启：开启后草稿与语音栏常驻在终端快捷键栏上方，并自动隐藏工具栏中的语音按钮与收起键；关闭后恢复从工具栏随时展开或收起。
- 修复 iOS 系统语音识别持续报错「语音转写失败」的问题：改为 `.record + .measurement` 音频会话、调整识别任务与音频引擎启停顺序、清理旧识别任务避免连续报错，并放开强锁离线限制（优先本机离线，离线包未就绪时自动回退 Apple 系统语音服务）且开启自动标点。
- 修复 iOS 应用内点击更新下载后需手动杀掉 App 才能完成安装的问题：触发更新前自动暂停后台静音保活与后台任务，切回主屏幕后系统可直接覆盖安装。

### English

- Enabled the Persistent Voice & Draft Bar (Settings › Terminal) by default: keeps the voice and multi-line draft bar pinned above the terminal key bar while hiding the toolbar voice button and collapse arrow; turn it off to toggle the bar from the key bar.
- Fixed iOS system speech recognition repeatedly failing: switched to `.record` + `.measurement` audio session, fixed task/engine start order, cancelled stale recognition tasks on teardown, added automatic punctuation, and allowed fallback to Apple speech services when on-device assets are not ready.
- Fixed iOS in-app updates waiting until the app is manually force-quit: pauses background silent audio keep-alive and background tasks before launching OTA installation so iOS can replace the app cleanly once you return to the Home Screen.

## 0.1.36

- 新增「语音输入转可编辑草稿」（设置 › 语音输入），覆盖终端草稿栏、对话页与讨论页：支持系统本机离线识别及云端转写（OpenAI 兼容 / Groq / 硅基流动 / 火山豆包极速版 / 自定义），支持项目、分支、Agent 与自定义编程术语提示词，API Key 存于系统钥匙串 / Keystore，录音中断或转写失败自动保留音频供原地重试。
- 终端页新增折叠式草稿输入栏（Staged Input）：快捷键栏新增「草稿 / 语音」入口，支持多行草稿编辑、单行「仅填入」与「发送」，收起后保留草稿并显示指示点，展开不触发终端尺寸重排，并可在设置中设为默认展开。

### English

- Added Voice-to-Editable-Draft input (Settings › Voice Input) across the Terminal draft bar, Chat, and Discussions: supports on-device offline speech recognition and cloud transcription (OpenAI-compatible / Groq / SiliconFlow / Volcengine Doubao Flash / Custom), project/branch/agent and custom developer term prompts, Keychain/Keystore API key storage, and in-place retry with retained audio on interruption or failure.
- Added a collapsible Terminal Draft Bar (Staged Input): adds a Draft / Voice key to the terminal keybar with multi-line editing, single-line Paste-only and Send actions, draft persistence with an indicator dot when collapsed, zero PTY resize when toggling, and an option to expand by default.

## 0.1.35

- 远程桌面的返回、连接状态/FPS 和工具条三个按钮均支持自由拖动，拖动范围可延伸至屏幕安全区，横竖屏位置分别记住并自动避开重叠。
- 连接状态/FPS 按钮优化为与返回按钮同尺寸的紧凑布局，常驻展示当前 FPS 数值（或「静止」「—」）。
- 修复设置页向上滑动时偶尔发生画面跳动的问题。

### English

- All three Remote Desktop floating controls (Back, Status/FPS, and Toolbar) can now be dragged freely—including into the safe area—with per-orientation position memory and automatic overlap avoidance.
- Compacted the Status/FPS button to match the Back button size while showing the live FPS value (or Still / —).
- Fixed occasional scroll jumps when scrolling the Settings screen.

## 0.1.34

- 新增「内置 Tailscale」（设置 › 内置 Tailscale）：无需安装官方 Tailscale App，也不占用系统 VPN 槽位，可与 Surge、Shadowrocket、Clash 等代理工具同时使用；支持浏览器交互登录、一次性 AuthKey、自定义 Headscale 控制服务器、「跟随系统代理或 VPN 路由」开关与重置节点身份。
- 开启并登录后，连接电脑的 Tailscale 地址自动经内置节点以 QUIC 通信（兼容电脑端官方 Tailscale 或内置 Tailscale）；看桌面支持显式 Tailscale 线路，并在配了自建中转且对端走 DERP 时自动优先自建中转。
- 会话页状态行与看桌面调试面板区分「Tailscale 直连」与「Tailscale 中继 (DERP)」。电脑端内置 Tailscale 需要 Posse for Mac 0.1.49 或更新版本。

### English

- Added Built-in Tailscale (Settings › Built-in Tailscale): runs a standalone node inside Posse without taking the system VPN slot, so it works alongside proxy apps like Surge, Shadowrocket, or Clash. Supports browser sign-in, one-time Auth Keys, custom Headscale control servers, a “Follow system proxy / VPN routing” toggle, and identity reset.
- Once connected, Posse automatically reaches your Mac’s Tailscale address over QUIC through the built-in node (compatible with both official Tailscale and Built-in Tailscale on Mac). Remote Desktop adds an explicit Tailscale path and prefers your self-hosted relay when the peer is on DERP.
- Session status lines and the Remote Desktop debug panel now distinguish Tailscale Direct from Tailscale Relay (DERP). Mac-side Built-in Tailscale requires Posse for Mac 0.1.49 or later.

## 0.1.33

- 讨论支持单条消息同时 `@` 多位可用 Agent（最多 8 位，与 `@人` 互斥），长按引用可用 Agent 消息时自动预选该成员，取消引用自动收回。
- 讨论执行行显示实时耗时，本机活跃执行额外显示一行当前工具/状态进度和后台子代理数，点击「过程」可展开折叠该轮工具调用时间线。
- 以上讨论新功能需要 Posse for Mac 0.1.48 或更新版本。

### English

- Discussions now support mentioning up to 8 usable agents in one message (mutually exclusive with `@person`). Long-pressing to quote a usable agent message automatically preselects that member and clears it if the quote is removed.
- Discussion executions show live elapsed time, active local rounds show a single-line tool/status progress summary and background subagent count, and tapping Activity expands a collapsible timeline of tool calls for that round.
- These discussion features require Posse for Mac 0.1.48 or later.

## 0.1.32

- Antigravity 回复会在手机对话页逐步显示，发送图片时会作为原生附件交给 Antigravity。
- 查看 Antigravity 的上下文用量、各额度池余量和重置时间。套餐用量也可查看 AI 积分余额，并打开消费明细。
- 这些 Antigravity 功能需要 Posse for Mac 0.1.46 或更新版本。

### English

- Antigravity replies appear as they stream in mobile Chat, and images sent from Chat are passed to Antigravity as native attachments.
- See Antigravity context usage, remaining quota, and reset times. Plan usage also shows the AI credit balance and links to credit activity.
- These Antigravity features require Posse for Mac 0.1.46 or later.

## 0.1.31

- 连接安装了 ZCode CLI 的 Mac 后，可以新开 ZCode 终端、搜索会话历史并续接。需要 Posse for Mac 0.1.45 或更新版本。
- 从 ZCode 终端的「更多」菜单查看会话图片、视频、工具调用次数和 Token 用量。可上传图片，让 ZCode 从文件路径读取。

### English

- Start ZCode terminals, search their history, and resume sessions on a connected Mac with the ZCode CLI installed. Requires Posse for Mac 0.1.45 or later.
- Open the ZCode terminal's More menu to see session images, videos, tool counts, and token usage. Upload images for ZCode to read from their file paths.

## 0.1.30

- Antigravity 在同一个终端切换会话时，对话和草稿跟随各自的会话。发送消息和压缩上下文前会核对目标会话。需搭配 Mac 0.1.44 或更新版本。
- 可查看 Antigravity 套餐余量和重置时间。轻点会话的上下文读数可压缩上下文，终端的「更多」菜单可复制 `/skills` 和 `/mcp`。
- Antigravity 的历史记录缺少工作目录时，可以选工作区再恢复会话。

### English

- When Antigravity switches conversations within a terminal, messages and drafts stay with their own conversations. Sending and compacting context check the target conversation. Requires Mac 0.1.44 or later.
- See remaining Antigravity quota and reset times. Tap the context readout to compact context, or copy `/skills` and `/mcp` from the terminal's More menu.
- When an Antigravity history entry has no working directory, choose a workspace before resuming it.

## 0.1.29

- 跨行复制命令时保留参数间的空格。带选项的命令可保留换行或用空格连接，断行网址仍可不加空格拼接。

### English

- Copying wrapped commands preserves argument boundaries. Commands with options can keep their line breaks or join with spaces. Split URLs can still join without spaces.

## 0.1.28

- 普通「复制」和键盘复制快捷键遇到跨行选区时先预览。疑似折行的命令默认用空格连接，断行网址默认直接拼接，多行代码可保留原有换行和缩进。

### English

- Terminal Copy and its keyboard shortcut preview selections with line breaks. Wrapped commands suggest joining with spaces, split URLs suggest joining without spaces, and multiline code can keep its original line breaks and indentation.

## 0.1.27

- 终端复制会接回自动折行，保留正文的换行和缩进。跨硬换行的选区支持预览「复制为单行」，可用空格连接或直接拼接。重连后保留软换行需要 Mac 0.1.43。
- 终端可长按 OSC 8 超链接复制完整地址；对话和历史可长按 Markdown 链接或复制代码块原文。
- 历史支持 Codex 压缩会话、Cursor 编辑器对话和 Grok 完整对话流水，子会话挂在父会话下，思考过程默认折叠。支持启动和恢复 Antigravity 会话。
- 远程桌面工具条可拖动，返回和连接状态固定在顶部。键盘按操作位置避让，画面保持原缩放比例。

### English

- Terminal copy joins automatic wraps and preserves line breaks and indentation in the original text. For selections across hard breaks, Copy as One Line previews joining with or without spaces. Preserving soft wraps after reconnecting requires Posse for Mac 0.1.43.
- Long-press an OSC 8 terminal hyperlink to copy its full address. In Chat and History, long-press Markdown links or use the copy button on code blocks.
- History reads compressed Codex sessions, Cursor editor conversations, and complete Grok transcripts. Child sessions appear under their parent, and reasoning is collapsed by default. Antigravity sessions can be started and resumed.
- The remote desktop toolbar can be dragged, with Back and connection status fixed at the top. The keyboard keeps the active area visible at the current zoom.

## 0.1.26

- 看桌面的清晰度和帧率改为紧凑入口，选项以浮层展开，不再挤动屏幕与窗口列表；展开、切组和收起带过渡动画，选完保持面板打开。
- 修复打开或刷新套餐用量时面板上下跳动的问题。
- 文件树按 Git 状态上色，父目录汇总改动、忽略项淡化，与桌面保持一致；未跟踪文件使用 WebStorm 配色，与冲突红色区分（文件树上色需要 Mac 0.1.40 及以上）。
- 文件页可见时自动刷新，支持嵌套仓库和软链；Git 状态读取失败仍可浏览，切后台或换连接后停止旧目录请求。
- 历史列表列出全部会话，分组条数与电脑上的总会话数一致。搜索仍只显示最相关的结果。

### English

- Remote desktop quality and frame rate now use compact controls with floating options that do not shift the display and window lists. Opening, switching and closing animate smoothly, and selecting a value keeps the panel open.
- Fixed layout jumps when opening or refreshing plan usage.
- The file tree now matches desktop Git status colors, highlights changed parent folders and dims ignored entries. Untracked files use WebStorm colors, distinct from conflict red (file tree colors require Posse for Mac 0.1.40 or later).
- Files refresh automatically while visible, including nested repositories and symlinks. Browsing remains available when Git status fails, and pending directory requests stop when the app enters the background or changes connections.
- The history list includes every session, so group counts match the total on the Mac. Search still shows only the most relevant results.

## 0.1.25

- 看桌面的工具条始终展开，可用拖柄自由移动，松手不吸边，横竖屏位置分别记住；返回和 FPS 固定在画面上方，不占用画面空间，键盘弹出时自动避让。
- 看桌面新增页内设置，可直接切换触控板／直接点按、查看手势和清除记住的密码，与全局设置同步，无需重连。
- 触控板模式只保留三指拖动，抬手后 1 秒内可放回三指续拖；改用一指移动或双指滚动时先松开鼠标左键。直接点按模式仍支持长按拖动。
- iOS 通知和角标可独立开关，关闭角标立即清零，回前台时重新核对系统权限；独立控制需要 Mac 0.1.39 及以上，只更新角标还需要新版中转。
- 会话快捷工具条支持长按拖动排序，与设置页双向同步并保存；键盘入口保持固定。
- Git 文件状态颜色与桌面端一致，正确显示暂存后又修改或删除的文件；调整首页讨论图标大小，保留原点击区域。

### English

- The remote desktop toolbar stays expanded and can be moved freely with its drag handle without snapping to an edge. Portrait and landscape positions are remembered separately. Back and FPS remain fixed over the picture without reducing its size, and the toolbar avoids the keyboard.
- Remote desktop now has settings for switching between trackpad and direct touch, viewing gestures and clearing saved passwords. These share the global preferences and apply without reconnecting.
- Trackpad dragging now uses three fingers only. Lift and replace three fingers within one second to continue dragging; switching to one-finger pointing or two-finger scrolling releases the mouse button first. Direct touch still supports long-press dragging.
- iOS notifications and badges can be controlled independently. Disabling badges clears them immediately, and system permissions are rechecked on returning to the app. Independent control requires Mac 0.1.39 or later; badge-only updates also require the updated relay.
- Long-press and drag to reorder the session shortcut bar. Changes sync with Settings and are saved; the keyboard button stays fixed.
- Git status colors now match the desktop, including files modified or deleted after staging. The home screen discussion icon is smaller while retaining its tap area.

## 0.1.24

- 看桌面可选清晰度：自动、720p、1080p、1440p，在悬浮球的「画面」面板里与帧率分别设置，按电脑记住，观看中可直接切换（需要电脑端 0.1.38 及以上）。
- 自动档随网络调整画面尺寸；固定档保持所选尺寸上限，画面等比缩小、不放大小窗口，码率继续自适应。
- 连续选择清晰度时，尚未发出的选择只保留最后一档；切后台或观看目标变化时自动收起旧面板，窗口消失回到整屏时显示提示。

### English

- Choose Auto, 720p, 1080p or 1440p under Picture in the floating ball, independently of frame rate. The choice is remembered per computer and can be changed while viewing (requires Posse for Mac 0.1.38 or later).
- Auto adapts video dimensions to the network. Fixed presets retain their size limit, preserve the aspect ratio without upscaling small windows, and keep adaptive bitrate enabled.
- Rapid resolution changes keep only the latest choice that has not yet been sent. The picture panel closes when the app enters the background or the capture target changes, and a message appears when a missing window falls back to the full display.

## 0.1.23

- 看桌面可以手选帧率：悬浮球的「画面」里选自动、60、30、15，按电脑记住，观看中改了立即生效（需要电脑端 0.1.35 及以上）。
- 修复：看桌面时一次输入或粘贴较长的文字，前面一段会重复发到电脑上。
- 修复：终端打不开时一直转圈，现在显示电脑给出的原因。
- 修复：换网络、换连接时正在上传的文件失败；上传大文件更快。
- 修复：讨论里被电脑拒绝的发言之后输入框不能再用；讨论详情页自己操作出错时没有提示。
- 修复：看桌面在弱网下确认迟迟不到时，连续输入越打越卡。
- 修复：项目图标加载失败后不再重试；工作区列表偶尔停止刷新。
- 修复：iOS、安卓看桌面在切换、退出时偶发的问题；按 IPv6 地址配对的电脑看不了桌面。
- 以及一批来自全项目审查的稳定性修复。

### English

- Pick the frame rate when viewing the desktop: choose Auto, 60, 30 or 15 under Picture in the floating ball. It is remembered per computer and applies at once while viewing (needs Posse for Mac 0.1.35 or later).
- Fix: typing or pasting a long piece of text while viewing the desktop sent its first part to the computer twice.
- Fix: a terminal that could not open kept spinning; it now shows the reason the computer gave.
- Fix: an upload in progress failed when the network or connection changed; large uploads are faster.
- Fix: after the computer rejected a message in a discussion, the message box could not be used again; the discussion details page showed nothing when your own action failed.
- Fix: on a weak network, typing while viewing the desktop got slower and slower when acknowledgements were late.
- Fix: a project icon that failed to load was never retried; the workspace list occasionally stopped refreshing.
- Fix: occasional problems when switching or leaving the desktop view on iOS and Android; the desktop could not be viewed on a computer paired by an IPv6 address.
- Plus a batch of stability fixes from a full review of the project.

## 0.1.22

- 修复：传大图、视频时 App 卡住、延迟一下子飙升。现在按电脑的确认控制发送速度，上传时按键和其他操作照常响应（需要电脑端 0.1.34 及以上，旧版电脑照旧）。
- 配合电脑端 0.1.34：看桌面时在 iOS 模拟器、iPhone 镜像这类窗口里打字，数字和字母不再全变成 a。

### English

- Fix: the app froze and latency spiked while uploading a large image or video. Uploads are now paced by acknowledgements from your Mac, so keystrokes and other actions stay responsive (needs Posse for Mac 0.1.34 or later; older Macs behave as before).
- With Posse for Mac 0.1.34: typing into windows such as the iOS Simulator or iPhone Mirroring while viewing the desktop no longer turns every digit and letter into "a".

## 0.1.21

- 讨论模块重新整理：添加、编辑 Agent 改成整页表单，标签都在输入框上方；打开终端、继续、重启、移除放在编辑页底部。
- 回答 Agent 的提问改在输入框里写，上方标出在回答谁；输入框多了一个 @ 按钮。
- 搜索消息改在顶栏，讨论详情改成整页；讨论列表右上一个「+」新建或加入，归档的讨论在列表底部。

### English

- Reorganized discussions: adding or editing an agent is now a full-page form with labels above each field; open terminal, resume, restart and remove sit at the bottom of the edit page.
- Answer an agent's question right in the message box, which shows who you're answering; the message box also has an @ button.
- Message search moved to the top bar and discussion details open as a full page; one "+" in the list creates or joins a discussion, and archived discussions are at the bottom of the list.

## 0.1.20

- 新增「名字和头像」：在设置里或讨论详情里点自己，就能改名字、换头像，和电脑端设置里的个人资料是同一份；讨论里的消息显示每个人的名字和头像。
- 修复讨论页轮询时消息区域上下抖动。
- 名字和头像需要电脑端 0.1.29 及以上。

### English

- New "Name and avatar": change your name and avatar in Settings or by tapping yourself in discussion details. They are the same profile as on your Mac, and discussion messages show each person's name and avatar.
- Fixed the message area jittering while the discussion page polls for updates.
- Name and avatar need Posse for Mac 0.1.29 or later.

## 0.1.19

- 讨论页重新设计，和电脑端一致：自己的话靠右，执行状态收成一行，详情改成分组卡片。
- 讨论里的图片直接显示缩略图，点开看原图。
- 输入框打 @ 弹出候选；别人放开给你的 Agent 也能直接 @，用不了的会提醒它的拥有者。
- 讨论列表标出 @ 你的讨论；自己的 Agent 可以设「谁能 @ 它」。
- 需要电脑端 0.1.29 及以上才能看到图片缩略图。

### English

- Redesigned discussions to match the Mac: your messages sit on the right, execution status is a single line, and details use grouped cards.
- Images in discussions show as thumbnails; tap to open the original.
- Typing @ in the message box shows suggestions. You can @ agents their owners opened to you; picking one you can't use reminds its owner.
- The discussion list marks rooms where someone mentioned you, and you can set who can @ your agents.
- Image thumbnails need Posse for Mac 0.1.29 or later.

## 0.1.18

- 手机端新增群聊讨论：创建和加入讨论，发送消息、引用、标记关键内容、搜索历史及分享附件。
- 可在讨论中添加自己的 Agent、发起任务、回答提问、取消排队或停止执行，并打开对应终端。
- 支持协作成员权限、归档恢复和离线阅读；断线保留草稿，发送重试避免重复消息。
- 群聊需要电脑端支持手机讨论协议；连接旧版电脑时会提示升级。

### English

- Discussions are now available on mobile: create and join rooms, send and quote messages, mark key content, search history, and share attachments.
- Add your own agents, start tasks, answer questions, cancel queued requests or stop executions, and open their terminals.
- Includes collaboration permissions, archiving and restoring, and offline reading. Drafts survive disconnects, and retries avoid duplicate messages.
- Discussions require a Mac version with mobile discussion support; older versions show an upgrade prompt.

## 0.1.17

- iOS 切到别的 App 后连接留约 30 秒，这期间回来不用重连。
- 设置新增「后台保持连接」：打开后 App 在后台一直保持连接，终端照常收输出；更费电，默认关闭。

### English

- On iOS, the connection now stays for about 30 seconds after you switch to another app, so coming back within that time doesn't reconnect.
- New Settings option, Stay Connected in Background: keeps the connection alive while the app is in the background so terminals keep streaming. Uses more battery; off by default.

## 0.1.16

- 工作区和 Git 页面支持查看、搜索并切换分支，多仓库工作区可分别操作；切换结果记入电脑端 Git 操作记录，需要电脑端 0.1.25。
- 工作区页的分段切换移到顶栏，统一页面间距；横屏避开刘海，底部面板内容可滚动。
- 弹框统一字号与边距，确认框使用等宽按钮，并优化弹出和分层动画。
- 配合电脑端 0.1.25，图片与视频页可查看 Codex 工具返回的图片快照，生成目录中的相同副本不再重复显示。

### English

- Browse, search and switch Git branches from workspace and Git pages, including individual repositories in multi-repository workspaces. Results appear in the desktop Git operation log. Requires Posse 0.1.25 on the Mac.
- Workspace tabs move into the top bar with consistent page spacing. Landscape layouts respect display cutouts, and bottom-sheet content can scroll.
- Dialogs use consistent typography and spacing, equal-width confirmation buttons, and improved entrance and layered animations.
- With Posse 0.1.25 on the Mac, the media page shows snapshots returned by Codex tools without duplicate copies from the generated-images directory.

## 0.1.15

- 工作区下有多个 Git 仓库时，改动页按仓库分组：每组标题写仓库名、文件数、正在进行的合并或变基、分支和领先落后数，点标题收起；从改动打开完整文件会打开对应仓库里的那个文件。
- 改动列表去掉状态字母，文件名按状态上色。
- 工具时间线里用户发的网址整条显示。
- 按仓库分组需要电脑端 0.1.24，连旧版电脑时照旧只显示一个仓库。

### English

- When a workspace has several Git repositories, the Changes page groups files by repository: each header shows the repository name, file count, a merge or rebase in progress, the branch and ahead/behind counts, and tapping it collapses the group; opening the full file from a change opens the file in that repository.
- The change list drops status letters; file names are colored by status.
- URLs sent by the user are shown in full in the tool timeline.
- Grouping by repository requires Posse 0.1.24 on the Mac; with an older Mac, a single repository is shown as before.

## 0.1.14

- 新建会话只列电脑上能用的 agent（装了、又没在设置里关掉的），默认选第一个；电脑上刚改了开关，打开面板就生效。

### English

- New sessions list only the agents available on the computer (installed and not turned off in Settings), with the first one selected; a switch just changed on the computer takes effect when you open the panel.

## 0.1.13

- 看桌面解锁更安全：密码作为单独的消息发给 Mac，只在锁屏时打进登录窗口，不会落进解锁后的 App；点了解锁后按钮显示「正在解锁…」，连点不会重复发送。
- 连着旧版电脑时不再发密码，提示先更新电脑上的 Posse。
- 记住的密码要确认整串打完、Mac 解开后才存。
- 首页不再显示看过的本轮完成。
- 解锁需要电脑端 0.1.22。

### English

- Safer unlocking in Desktop view: the password goes to the Mac as its own message and is typed into the login window only while the Mac is locked, never into the app in front after unlocking; after tapping Unlock the button shows “Unlocking…” and repeated taps don’t send it again.
- With an older Mac, the password isn’t sent; you’re asked to update Posse on the Mac first.
- A remembered password is saved only after it was fully typed and the Mac unlocked.
- The home screen no longer shows finished turns you’ve already seen.
- Unlocking requires Posse 0.1.22 on the Mac.

## 0.1.12

- 界面支持英文：设置里的「语言」可选跟随系统、简体中文或 English；报错、日期、权限说明都跟着界面语言，电脑发来的报错也按手机的语言显示。
- 钟点跟系统的 12/24 小时设置。
- iOS 推送通知：App 在后台、Mac 没人在用时，agent 等你处理或一轮完成，iPhone 收到通知，点开进到那个会话；在设置里可以分别开关。电脑要配好外网中转。
- 手机终端照电脑窗口的配色画，跟着电脑的深浅主题。
- 和电脑之间的消息改走加密的二进制帧，更省流量；发图片不再整张转 base64。连上旧版电脑时提示先更新电脑。
- 设置「关于」可以手动检查更新。
- 首页恢复显示看过的本轮完成。
- 已连着别的电脑时，添加电脑失败的原因不再被刷新清掉。
- 安卓的包名换了：这一版装上是一个新的 App，要重新配对；旧版不会被替换，确认新版能用后把旧版卸掉。
- 需要电脑端 0.1.21。

### English

- English interface: choose System, 简体中文 or English under Language in Settings; errors, dates and permission prompts follow the interface language, and errors from the Mac are shown in the phone’s language too.
- Times follow the system’s 12/24-hour setting.
- iOS push notifications: while the app is in the background and nobody is using the Mac, your iPhone is notified when an agent needs you or finishes a turn, and tapping it opens that session; each kind can be turned off in Settings. The Mac needs a relay set up.
- Terminals on the phone use the Mac window’s colors and follow its light or dark theme.
- Messages to and from the Mac now travel as encrypted binary frames, using less data; images are no longer converted to base64 before sending. Connecting to an older Mac asks you to update it first.
- You can check for updates manually under About in Settings.
- The home screen shows finished turns you’ve already seen again.
- When already connected to another Mac, the reason adding a Mac failed is no longer cleared by the refresh.
- Android has a new package name: this version installs as a new app and needs pairing again; the old app isn’t replaced, so uninstall it once the new one works.
- Requires Posse 0.1.21 on the Mac.

## 0.1.11

- 文件页的 Markdown 预览照 GitHub 解释 HTML：居中的标题和徽章、折叠内容、图文表格、按键和换行都能正常显示，不再露出标签原文。
- Markdown 里的图片都能显示：网上的图、徽章（SVG）、内嵌的图，以及工作区里按相对路径或根目录写的图；点包在链接里的图打开链接。

### English

- Markdown previews in Files now render HTML the way GitHub does: centered headings and badges, collapsible sections, tables with images, keys and line breaks display properly instead of showing raw tags.
- All images in Markdown now display: web images, badges (SVG), embedded images, and workspace images referenced by relative or root paths; tapping an image wrapped in a link opens the link.

## 0.1.10

- 报错按界面语言显示，不再露出英文原文和错误码。
- 改动页的文件按类型显示文件图标，删除的文件图标变灰，子模块和嵌套仓库显示成目录。

## 0.1.9

- 终端里 Cursor 整段重画时不再闪出对话开头，等这一屏画完再显示。
- 首页新增「项目 | 运行中」切换：「运行中」把所有项目的 agent 会话平铺在一张卡片里，按状态排好。
- 首页的项目和工作区可以点击展开收起，收起时显示里面最需要注意的会话状态。
- 文件页照电脑端按类型显示文件图标。

## 0.1.8

- 项目详情页新增「历史」：只列这个项目目录里的会话，可以搜索、按 agent 筛选，点开或在电脑上继续。

## 0.1.7

- 终端等程序一次画完再显示，Claude Code 重画时不再出现画到一半、整屏上下跳动的情况。
- 打开终端时，第一屏内容到达前显示加载动画，不再空白多等一会儿。
- 首页的项目和工作区换成和电脑侧栏一样的图标，缩进逐级对齐。
- 统一了各页面的颜色、图标和选中样式。

## 0.1.6

- 技能与工具页新增网址一组：列出访问过的网址和网页搜索，可以只看网址。
- 出错的 MCP 调用标成「失败」，不算进次数；技能识别更准（需要电脑端 0.1.15）。
- 电脑端以后新加的记录类型先跳过，不再显示成没有名字的条目。

## 0.1.5

- Markdown 里的 mermaid 代码块画成图，和电脑上一样。
- 看桌面选屏时，排布图上直接写屏幕名称和分辨率，下面不再列一遍。
- 首页显示电脑上自定义的项目图标（需要电脑端 0.1.13）。
- 看过的本轮完成不再显示状态图标，和电脑同步。

## 0.1.4

- 修复从后台回来时偶尔整个界面卡住、点不动的问题。
- 安卓可以扫码配对、看桌面了，和 iPhone 一样。
- 安卓在 App 里就能更新：首页提示新版本，点「更新」下载后系统弹出安装确认，配对不会丢。
- 修复安卓在首页按返回键后再打开会闪退的问题。

## 0.1.3

- 对话页实时显示 agent 正在输出的内容，不用等整段写完；写完后换成正式的排版（需要电脑端 0.1.7）。
- 会话页状态行在延迟后面标出这条连接是「中转」还是「直连」。
- 首页和电脑同步等待任务、启动中、完成未读和未恢复的状态；工作区照电脑侧栏命名，设置里可以隐藏分支和路径。
- 会话页、终端页的「更多」里加了「技能与工具」，和电脑上的面板一样。
- 看桌面改成常驻功能，默认打开、默认用触控板；触控板改用三指拖动，悬浮球里加了「手势」说明。
- 改动页去掉下拉刷新，打开着时每 3 秒自己刷新。
- 更新弹窗说明安装在后台下载，可以在主屏幕看进度。

## 0.1.2

- 看桌面的帧率、码率等读数改成每秒更新一次，不再一秒跳好几下；刚出画面时先显示「— fps」。

## 0.1.1

- App 里提示新版本：首页顶部出现更新提示，点开看更新内容，一键更新；设置「关于」里也能更新。
- 历史页重新设计：搜索框放进顶栏，按 agent 筛选换成一行小标签，分组可以展开收起，默认只展开第一组。
- 手机和电脑深浅色相反时，终端里的暗灰、黄色等文字自动加深或提亮，看得清。
- 上下文圆圈和延迟信号格一样粗；套餐用量面板去掉关闭按钮，电脑列表去掉标题，首页电脑胶囊和卡片左对齐。
