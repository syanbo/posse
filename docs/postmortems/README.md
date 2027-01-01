# Postmortems（事故复盘库）

记录 Posse 真实遇到过的高复发、难排查或涉及安全与稳定性的 P0/P1 根因，供排查 bug 与修改相关模块前快速检索，避免重复踩坑。

## 使用规则

1. **改前先查**：排查同类故障或修改 MyGo 窗口/信号、权限边界、SQLite、OCR/设备插件、移动端同步等敏感区域前，先搜本目录。
2. **何时新增**：只收满足以下任一条件的修复（普通功能改动、文案调整不写）：
   - 会导致进程崩溃、死锁、数据/状态丢失、内存回涨或安全边界击穿；
   - 同一类根因复发过 2 次以上，或耗费大量时间才定位出反直觉原因（如系统框架 bug、时序竞态）。
3. **写法要求**：单篇控制在 30–50 行，只写核实过的事实与可复用约束，必须附上修复 commit、涉及文件与守卫测试名；顺手更新下表索引。
4. **定期兜底巡检**：本机已通过 `posse schedule` 配置每周五 18:00 只读巡检（配合 `scripts/postmortem-candidates.sh` 过滤已收录提交，无候选零开销跳过）；随时也可手动运行 `scripts/postmortem-candidates.sh --days 14` 查看候选，误报提交的短 SHA 可记入 `docs/postmortems/.ignored-shas` 静音。

## 索引

| 编号 | 标题 | 级别 | 日期 | 模块 | 守卫测试 |
| --- | --- | --- | --- | --- | --- |
| [001](./001-mygo-nativeview-secondary-window-close-panic.md) | 关闭含 NativeView 的次级窗口触发引擎越界 panic | P0 | 2026-12-18 | `third_party/mygo/ui` | `posse_nativeview_close_test.go` |
| [002](./002-vision-ocr-apple-silicon-e5rt.md) | Apple Silicon 上 Vision OCR 连续识别报 E5RT 错误 | P1 | 2026-12-18 | `internal/deviceocr` | `TestRecognizeImageRepeatedCallsDarwin` |
| [003](./003-managed-terminal-permission-escalation-to-skip.md) | 托管终端子进程可将机器人或直聊提权至 skip | P0 | 2026-12-23 | `internal/daemon` | `permission_rpc_test.go` |
| [004](./004-sqlite-temp-store-disk-writes-and-task-poll-payload.md) | SQLite 临时表高频写盘与任务每秒轮询大载荷 | P1 | 2026-12-23 | `internal/store`, `internal/daemon` | `readpool_test.go`, `list_test.go` |
| [005](./005-reactive-on-inbuild-guard-popup-freeze.md) | reactiveOn 仅按 inBuild 去重导致浮层刷新卡死 | P1 | 2026-12-25 | `internal/app`, `third_party/mygo/ui` | `planusage_test.go` |
| [006](./006-big-image-preview-memory-and-followdoc-leak.md) | 文件标签大图预览峰值爆内存与关标签残留引用 | P1 | 2026-11-11 | `internal/app`, `internal/media` | `bigimage_test.go`, `previewreuse_darwin_test.go` |
| [007](./007-darwin-nsstring-invalid-utf8-and-nsrange-overflow.md) | macOS NSString 非法 UTF-8 崩溃与 NSRange 无符号回绕溢出 | P0 | 2026-12-02 | `third_party/mygo/internal/darwin` | `posse_nsstring_test.go` |
| [008](./008-metal-2drawable-presents-transaction-reentry-stall.md) | 网页标签切换时 Metal 事务切换与同轮重入导致 1 秒死锁卡顿 | P0 | 2026-12-05 | `third_party/mygo/internal/{darwin,gpu/metal}` | `third_party/mygo/POSSE.md` |
| [009](./009-daemon-lock-order-and-sqlite-tx-reentry-deadlock.md) | 常驻进程单连接事务重入数据库与锁序死锁 | P0 | 2026-12-06 | `internal/daemon`, `internal/store` | `tx_guard_test.go`, `deadlock_guard_test.go` |
| [010](./010-mygo-multiwindow-context-hover-flicker-and-unlaid-layer.md) | MyGo 多窗口上下文错读、重建悬停闪烁与未布局浮层误关 | P1 | 2026-12-13 | `third_party/mygo/ui`, `internal/darwin` | `posse_context_test.go`, `posse_focus_test.go` |
| [011](./011-desk-viewer-close-sync-once-deadlock-and-topbar-flicker.md) | 远程桌面观看窗 sync.Once 关窗重入死锁与顶栏每秒闪烁 | P0 | 2026-12-17 | `internal/app` | `desk_viewer_test.go` |
| [012](./012-virtual-display-exit-and-mobile-pip-handoff-race.md) | 虚拟屏退出竞态、移窗结果丢失与移动端全屏/小窗交接错乱 | P1 | 2026-12-21 | `internal/daemon`, `internal/desk`, `mobile/lib/desk` | `vdisplay_test.go`, `desk_pip_test.dart` |
| [013](./013-flutter-tester-orphan-oom-from-parent-only-timeout.md) | 用外层超时包装杀 flutter test 遗留孤儿 flutter_tester 失控涨内存 | P1 | 2026-12-23 | `mobile/`, 测试基建 | `AGENTS.md` |
| [014](./014-permission-tighten-applypending-soft-stop-escape.md) | 权限收紧置 ApplyPending 被静默丢弃与软停保活旧 skip 进程 | P0 | 2026-12-25 | `internal/daemon`, `internal/store` | `discussion_stop_test.go` |
| [015](./015-macos-file-promise-duplicate-urilist-panic.md) | macOS 文件承诺含 public.url 触发重复 URIList 主线程 panic | P0 | 2026-12-25 | `third_party/mygo/internal/darwin` | `posse_drop_promise_test.go` |
| [016](./016-desktop-call-and-orphan-subshell-peerpid-bypass.md) | 托管终端借 desktop.call 抹除 PeerPID 与后台孤儿进程脱离父链绕过门禁 | P0 | 2026-12-26 | `internal/daemon`, `internal/procmem` | `history_read_test.go`, `host_proxy_test.go` |
| [017](./017-mobile-late-rootstate-coldstart-splash-freeze.md) | 移动端 late 字段懒求值导致冷启动永久卡死在闪屏页 | P0 | 2026-12-26 | `mobile/lib` | `splash_assets_test.dart` |
| [018](./018-readonly-cd-uniq-plugin-symlink-and-terminal-rpc-escapes.md) | 只读命令 uniq/cd 绕过、插件软链逃逸与终端越权门禁漏网 | P0 | 2026-12-26 | `internal/agent`, `internal/plugin`, `internal/daemon` | `readonly_test.go`, `plugin_test.go`, `permission_rpc_test.go` |
| [019](./019-bracketed-paste-raw-0x9b-utf8-corruption.md) | 括号粘贴按裸字节剥离 0x9B 破坏合法 UTF-8 中文导致消息截断与卡死 | P0 | 2026-12-27 | `internal/agent`, `internal/nativechat`, `internal/daemon` | `send_test.go`, `reply_test.go`, `deliver_confirm_test.go` |
| [020](./020-iosrunner-keepalive-rawconn-read-deadlock.md) | iOS Runner Keep-Alive 写前探活调 RawConn.Read 与 readLoop 竞争 readLock 死锁 | P0 | 2026-12-31 | `plugins/ios/internal/iosrunner` | `TestPeekableConnKeepAliveIdleWithConcurrentReadLoopDoesNotDeadlock` |
| [021](./021-lark-task-agent-external-comment-escalation-and-hijack.md) | 飞书任务智能体外部评论提权、代答挂起提问与热 worker 复用逃逸 | P0 | 2026-12-30 | `internal/lark`, `internal/daemon`, `internal/store` | `lark_task_agent_test.go`, `task_agent_test.go` |
| [022](./022-device-plugin-hold-spoofing-canvas-bypass-and-password-ocr-leak.md) | 设备插件人工接管 ID 伪造、终端画布越权与密码框残缺无障碍树 OCR 泄露 | P0 | 2026-12-30 | `internal/daemon`, `plugins/{android,ios}` | `plugins_test.go`, `cli_test.go` |
| [023](./023-mygo-long-lived-window-memory-retention.md) | MyGo 编辑器历史副本、样式表、富文本节点与终端缓存长驻内存滞留 | P1 | 2026-12-29 | `third_party/mygo` | `posse_buffer_mem_test.go`, `posse_mem_reclaim_test.go`, `posse_mem_test.go` |
| [024](./024-mobile-posselink-wake-completer-hang-and-resuming-lockout.md) | 移动端 PosseLink.wake 旧连接断开、替换或关闭时永久挂起与 resuming 锁死 | P1 | 2026-12-30 | `mobile/lib/protocol` | `link_wake_test.dart` |
| [025](./025-idle-statusbar-memory-poll-metal-trim-oscillation.md) | 空闲态状态栏内存轮询触发 Metal trim 自激重绘导致 78MB 显存震荡 | P1 | 2026-12-25 | `internal/app` | `memory_test.go` |
| [026](./026-managed-terminal-boundary-seatbelt-poison-and-tcc-simctl-hang.md) | 托管终端边界漏网、Seatbelt 自检毒化、iOS 截屏 TCC 挂死与分页载荷退化 | P0 | 2027-01-01 | `internal/{agent,sandbox,daemon,app}`, `plugins/ios`, `mobile/` | `readonly_test.go`, `sandbox_darwin_test.go`, `plugins_test.go`, `iossim_test.go`, `history_paging_test.dart` |

## 新篇模板

文件名：`NNN-short-kebab-slug.md`（编号三位递增）。

```markdown
# NNN: 一句话写清故障现象

日期：YYYY-MM-DD · 级别：P0/P1 · 模块：`internal/xxx` · 修复：`<commit>`

## 现象

实际观察到的崩溃、报错、卡死或越权表现。

## 根因

触发链路与真正原因（附关键函数/文件）。

## 修复与守卫

- 修改点与对应文件。
- 守卫测试：`path/to/xxx_test.go`（`TestXxx`）。

## 教训

以后改这块代码必须守住的 1–3 条硬规则。
```
