# Posse 插件系统设计方案（极简核心 + 可选装官方插件 + 用户自定义生态）

> 状态：已通过 Carbon（`gemini-4-carbon-high`）对照源码审查并修订定案（v1.1）
> 适用范围：Posse 桌面端、常驻进程（`possed`）、CLI（`posse`）、官方插件（`plugins/android`、`plugins/ios`）与第三方/用户自定义插件。

---

## 1. 背景与设计目标

Posse 的核心定位是**低内存、高稳定的多 Agent 终端管理器**。随着移动设备投屏与控制能力的演进（现有 Android 模块达 ~18,200 行 Go 代码并随包携带 `adb` / `scrcpy-server` 共约 7.4 MiB 未压缩资源；iOS 模拟器/真机又强依赖 Xcode 私有框架与独立相机 TCC 权限），将重型垂直能力全部编译进 Posse 主程序带来四个结构性问题：

1. **包体积与依赖膨胀**：无需移动端开发的用户被迫携带 `adb`、`scrcpy-server` 和大量平台绑定代码。
2. **稳定性风险传导**：Xcode 私有 SPI 升级或 ADB/驱动异常若在主进程内发生，会直接拖垮正在运行的 AI Agent 终端。
3. **权限边界混杂**：iOS 真机录屏需要相机 `CoreMediaIO` TCC 权限与独立 entitlements，不应耦合到 Posse 主窗口。
4. **用户无法扩展**：用户想定制配色主题、常用脚本命令、CLI 工具或 Agent Skill 时，缺乏标准扩展入口。

### 核心目标

- **极简稳定核心**：Posse 主包剥离 Android/iOS 业务代码与大体积二进制资源，核心只保留稳定的插件宿主（清单与注册、进程托管、Socketpair 双向 RPC、SHM 帧环拷贝渲染、通用设备画布宿主与 L0 主题引擎）。
- **官方插件按需下载**：`posse.android` 与 `posse.ios` 在本 monorepo 中维护（`plugins/android`、`plugins/ios`），发布为独立签名并公证的归档产物，通过现有 **Cloudflare R2（`https://posse.shaoyan.uk/plugins/`）+ Ed25519 签名清单**按需下载安装（GitHub Release 作为备份镜像与第三方插件源）；开发期由 `scripts/dev.sh` 自动按当前架构构建、签名并接入 `~/.posse-dev/plugins/`。
- **低门槛用户自定义**：吸收 VS Code（静态声明 + 按需激活 + 主题格式）、Raycast（单文件脚本命令）、HashiCorp `go-plugin`（独立进程崩溃隔离）、GitHub CLI（子命令转发）、Claude Code Plugins（打包 `skills/`）、Mayoi（`$POSSE_HOME/scripts/` + VS Code 主题兼容）和 Magpie（统一声明式配置 + `plugin dump` 诊断）的优势，让用户几分钟就能写出主题、单文件脚本、CLI 或自定义工具插件。
- **严格对齐 Posse 既有架构约束**：
  - 遵循 `possed` 64 MiB 堆预算、内存透明统计、`daemon.handoff` 无损终端交接与 `possed.lock` 门禁；
  - 区分「控制连接/CLI 守护」与「音视频流」生命周期：无窗口观看且未录屏时必须立即停解码、停音频、停相机采集；
  - 严格隔离本机窗口与 SSH 远程主机（`c.Remote` / Linux `headless`）。

---

## 2. 总体分层架构（v1 精简三层模型：L0 / L1 / L3）

经 Carbon 对照源码审查，v1 **裁减掉通用跨进程声明式多页面 UI DSL 引擎**（避免在宿主新增数千行易出状态同步 bug 的 UI 框架，同时避免降级 Android 现有 7 类精细交互），聚焦于边界清晰、投入产出比最高的三层架构：

### 2.1 三层能力模型

- **L0：静态资源插件（0 进程、0 内存）**
  - **主题（`contributes.themes`）**：Posse 原生主题 JSON，或直接兼容 **VS Code Color Theme JSON** 映射，驱动 `ui.Theme` + `palette` + 终端 16 色 + Markdown/Mermaid，支持明暗独立配对（`themeLight` / `themeDark`），切主题时热更新所有已开终端与多窗口。
  - **Agent Skills（`contributes.skills`）**：随显式安装/启用/禁用/卸载动作同步至用户技能目录（`~/.agents/skills`、`~/.claude/skills`、`~/.gemini/config/skills`），带 `managed-by: posse-plugin:<id>` 标记，兼容接管存量 `posse-android` 技能且绝不跨 `$POSSE_HOME` 互相误删。

- **L1：脚本与 CLI 插件（按次拉起或按需 RPC，零 SDK、任意语言）**
  - **超轻单文件脚本（`$POSSE_HOME/scripts/`）**：参考 Mayoi + Raycast Script Commands，放入任意带可执行权限（`chmod +x` + shebang，支持 `.sh` / `.py` / `.js` 等）的脚本，通过前 20 行注释元数据（`@posse.title`、`@posse.mode`、`@posse.description`）自动出现在命令面板与 `posse run <name>` 中，窗口内执行时走用户登录 shell（复用 `agent.ShellCommand`）。
  - **标准 CLI 子命令（`contributes.cli`）**：内置一级命令享有绝对保留权；未命中内置命令时查询已启用插件的 `contributes.cli`，透传完整参数（**保留并补回被 `cli.Main` 提前剥离的 `--json` 且注入 `POSSE_JSON=1`，同时跳过宿主 `wantsHelp` 将二级 `-h`/`--help` 原样透传给插件**）、stdin/stdout/exit code 及上下文环境变量（`POSSE_HOME`、`POSSE_SOCKET`、`POSSE_WORKSPACE_ID`、`POSSE_TERMINAL_ID`、`POSSE_PLUGIN_DIR`、`POSSE_PLUGIN_DATA`、`POSSE_PLUGIN_ID`、`POSSE_LOCALE`）。未装官方插件而执行 `posse android` / `posse ios` 时，输出明确的安装引导提示。
  - **无界面动作（`commands[].mode = "no-view"`）与静态 Schema 设置（`contributes.settings`）**：命令面板可触发无界面命令（返回 Toast / 剪贴板写入 / 终端文本注入）；`plugin.json` 中声明的 `settings` 无需启动子进程即可在「设置 → 插件」自动生成原生表单。

- **L3：实时设备画布插件（Daemon 托管控制面 + `SCM_RIGHTS` SHM 帧环 + 原生宿主画布）**
  - 在 `plugin.json` 声明 `hostCapabilities: ["surface.shm", "agent.control"]` 与 `contributes.deviceProvider`。
  - **控制面**：由 `possed` 托管插件子进程（`unix.Socketpair` fd 3 双向 NDJSON RPC），提供设备列表、会话管理、输入转发、CLI/Agent RPC 与宿主侧统一审批锁。
  - **数据面**：插件进程内完成 H.264 / `SimulatorKit` 解码并转为紧凑预乘 `RGBA8888`（`stride == width * 4`），写入经 `SCM_RIGHTS` 传递的已 `unlink` 匿名三缓冲 SHM；窗口在持住槽位期间执行一次高速 `copy`（1280×720 约 `0.18 ms`）进窗口自有双缓冲 Go 堆 `*image.RGBA` 后立刻释放槽位，再喂给 `mygo` `ui.Bitmap.Update`——兼得跨进程零序列化与 100% 免疫 `mygo` 异步渲染撕裂 / `munmap` `SIGSEGV`。
  - **共享宿主画布外壳（`internal/app/plugin_surface.go`）**：统一承接 Android 与 iOS（及未来鸿蒙/云真机）的全部高频交互且保证零体验回退：
    - 底部统一设备入口芯片（聚合所有 `deviceProvider` 在线设备计数与弹层列表）
    - 右侧停靠栏与独立置顶窗口无缝切换（沿用兼容 `StateKey`）
    - 标准化手势（单指、Ctrl+左键对称捏合旋转、Shift+左键对称倾斜、滚轮区分 `ev.Precise`/`ev.Momentum`、键盘与内联文本输入）
    - 泛化快捷键作用域 `scopeDevice` 与 macOS 菜单让键 `deviceAwareWebAccel`
    - 平台可配置的双热区毛玻璃拖放（如 Android 相册/Download/APK 与取消按钮，iOS `.app` 目录包）+ 自拖放互斥
    - 窗口协同的剪贴板监听与 SHA-256 防回声环路
    - 6 秒可拖拽截图/录屏浮卡
    - 底部轻审批条（**`允许本次` / `本会话允许`（绑定 `boundTerminal`）/ `拒绝`**，点击画布推进 `writerEpoch` 立即人工接管）+ 虚拟点击/滑动光标
    - 设备工具栏与原生标准工具弹层协议（偏好覆写表单、文件树、代理配置、热点+QR、应用列表、无线配对，由插件提供紧凑结构化数据与动作，宿主用 `style.go` 原生渲染，不发明通用跨进程 UI DSL）。

### 2.2 进程与数据流架构

```mermaid
flowchart LR
    CLI["posse CLI / AI Agent"] -->|"Unix Socket (possed.sock)"| Daemon
    UI["Posse 桌面窗口 (mygo 极简宿主)"] <-->|"possed.sock (RPC + plugin.subscribe 流)"| Daemon["possed 常驻守护进程"]
    Daemon <-->|"unix.Socketpair (fd 3) + EOF Watchdog"| PAnd["plugins/android (PossePluginAndroid.app)"]
    Daemon <-->|"unix.Socketpair (fd 3) + EOF Watchdog"| PIOS["plugins/ios (PossePluginIOS.app)"]
    Daemon -->|"按次 exec / Socketpair"| PUser["用户 L1 插件 & scripts/"]
    PAnd -.->|"SCM_RIGHTS 匿名 SHM → 窗口 Go 双缓冲 copy"| UI
    PIOS -.->|"SCM_RIGHTS 匿名 SHM → 窗口 Go 双缓冲 copy"| UI
    L0["L0 静态插件 (themes / skills)"] -.->|"只读文件扫描 (0 进程)"| UI
```

### 2.3 本机与 SSH 远程主机边界

严格对齐 [`docs/features/remote.md`](file:///Users/dengbo/.posse/worktrees/posse/plugin-system/docs/features/remote.md)：
- **固定绑定本机窗口与本机 `base` Client**：L0 主题、「设置 → 插件」管理页、底部统一设备入口与 L3 设备画布一律只连本机 `base` Client（与「手机」「全局技能」同级）。主窗口切到远端 SSH 主机时，遵循现行约定禁用主窗设备停靠栏，本机已弹出的独立设备窗口继续可用。
- **只读查看端（`!canWrite`）**：仅可只读观看设备画布，隐藏写入口并拒绝 `surface.input`、工具操作与审批决策。
- **Linux `headless` 远端服务端（`Edition == "headless"`）**：禁用 L0 主题与 L3 `device.surface`，仅开放无界面的 L0 `skills` 与 L1 `cli` / `scripts`，并在 `daemon.info` `Features` 中宣告能力。

---

## 3. 目录布局与清单规范（`plugin.json`）

### 3.1 仓库目录布局（Monorepo 多入口）

```text
posse/
├── internal/
│   ├── plugin/                  # 核心插件宿主（清单、注册、进程托管、RPC、SHM、主题、技能同步、安装器）
│   │   ├── manifest.go          # plugin.json 与 scripts/ 注释头解析、内置命令黑名单与校验
│   │   ├── registry.go          # 扫描、plugins.json 启停/覆写状态、dump/doctor 诊断
│   │   ├── manager.go           # Daemon 侧进程托管（Socketpair fd 3、EOF watchdog、lock 门禁、空闲休眠、内存聚合）
│   │   ├── proto.go             # 双向 NDJSON RPC（限长 bufio.Reader、取消、流式背压、单槽合并帧事件）
│   │   ├── surface.go           # L3 设备画布协议、工具栏/工具弹层数据结构、审批状态机
│   │   ├── shm_unix.go          # 匿名 SHM 创建（unlink + FD）、SCM_RIGHTS 传递、Seqlock 三缓冲防 TOCTOU
│   │   ├── shm_other.go         # 非 Unix 占位
│   │   ├── theme.go             # 无 panic ParseColor、Posse 主题与 VS Code 主题兼容映射（Alpha 压平/对比度保底）
│   │   ├── skills_sync.go       # 插件 skills/ 显式同步（含 Antigravity 链接、旧 posse-android 接管与锁文件清理）
│   │   ├── installer.go         # R2 + Ed25519 清单验签下载、GitHub 镜像/本地安装、停进程后原子切换
│   │   └── scripts.go           # $POSSE_HOME/scripts/ 单文件扫描与登录 shell 执行
│   ├── app/
│   │   ├── plugin_host.go       # 本机 base Client 插件状态同步、plugin.subscribe 流接入、L0 主题热切换
│   │   ├── plugin_surface.go    # L3 通用设备画布宿主（Go 堆双缓冲 copy、手势、拖放、剪贴板协同、底部审批条、6s 浮卡）
│   │   ├── plugin_tools.go      # L3 设备标准工具弹层原生渲染（偏好覆写/文件树/代理/热点 QR/应用列表/配对）
│   │   └── plugin_settings.go   # 设置 → 插件 页（官方按需安装、已装管理、Schema 配置、日志、内存占用）
│   └── cli/
│       └── plugin.go            # posse plugin * 管理命令 + posse run <script> + 动态 CLI 路由（回填 --json 与透传 --help）
├── plugins/
│   ├── android/                 # 官方 Android 插件（打包为极简签名 PossePluginAndroid.app + 随附 adb/scrcpy-server + skills/）
│   │   ├── plugin.json
│   │   ├── cmd/posse-plugin-android/
│   │   ├── internal/...         # 迁入原 internal/android*（保留全部单元测试）
│   │   └── skills/posse-android/SKILL.md
│   ├── ios/                     # 官方 iOS 插件（打包为签名 PossePluginIOS.app + entitlements.plist + skills/）
│   │   ├── plugin.json
│   │   ├── entitlements.plist   # 含 com.apple.security.device.camera 等 Hardened Runtime 授权
│   │   ├── cmd/posse-plugin-ios/
│   │   ├── internal/iossim/     # 迁自 ios-sim-mvp + calloc IndigoMessage 动态自校准 + USB HID 键盘 + 滚轮修正
│   │   ├── internal/ocr/        # Apple Vision OCR
│   │   └── skills/posse-ios/SKILL.md
│   └── examples/                # 官方示例与用户模板（VS Code/Posse 主题、L1 单文件脚本、L1 CLI）
│       ├── theme-tokyo-night/
│       └── script-quick-ping/
└── scripts/
    └── build-plugins.sh         # 按 GOARCH 组装、codesign、notarytool (.zip) + stapler、生成 R2 Ed25519 清单
```

### 3.2 运行时用户目录布局

所有插件数据严格跟随 `$POSSE_HOME`，天然实现日常 `~/.posse` 与开发 `~/.posse-dev` 隔离：

```text
$POSSE_HOME/
├── plugins.json                 # 启停状态、软链源、配置覆写、用户能力确认、官方源索引缓存
├── plugins/
│   ├── posse.android/           # 安装目录（或开发期构建产出目录软链）
│   ├── posse.ios/
│   └── <user-plugin-id>/
├── plugin-data/
│   └── <plugin-id>/             # 持久化私有数据（升级插件不丢失，remove --purge 才删）
├── logs/
│   └── plugin-<id>.log          # 插件 stdout/stderr 合并轮转日志（上限 2 MiB，保留 .1）
└── scripts/                     # 单文件可执行用户脚本（.sh / .py / .js 等）
```

### 3.3 `plugin.json` Schema（v1）

```json
{
  "schemaVersion": 1,
  "id": "posse.ios",
  "name": "iOS Device & Simulator",
  "nameZh": "iOS 模拟器与真机",
  "version": "0.1.0",
  "description": "Mirror, inspect, and automate iOS simulators and devices.",
  "descriptionZh": "投屏、检查与自动化控制 iOS 模拟器与真机。",
  "author": "Posse",
  "minPosseVersion": "0.10.0",
  "platforms": ["darwin"],
  "runtime": {
    "type": "rpc",
    "command": "bin/PossePluginIOS.app/Contents/MacOS/posse-plugin-ios",
    "args": [],
    "disclaim": true,
    "idleTimeoutSec": 300,
    "restartPolicy": "on-failure"
  },
  "activation": ["onCli:ios", "onCommand:ios.*", "onDevicePanel", "onSurface:ios"],
  "hostCapabilities": ["surface.shm", "agent.control"],
  "contributes": {
    "cli": [{ "name": "ios", "summary": "Control local iOS simulators and devices" }],
    "skills": ["skills/posse-ios"],
    "themes": [],
    "commands": [{ "id": "ios.open", "title": "Open iOS Simulator", "mode": "surface" }],
    "deviceProvider": {
      "platform": "ios",
      "title": "iOS",
      "icon": "phone",
      "supportsHotplug": true,
      "supportsApproveControl": true
    },
    "settings": [
      {
        "key": "captureFps",
        "title": "Capture FPS",
        "titleZh": "采集帧率",
        "type": "select",
        "options": [30, 60],
        "default": 60
      }
    ]
  }
}
```

#### 字段与安全约束
- `id`：小写字母/数字/`-`/`.`，长度 3–64；官方插件保留 `posse.*` 前缀。
- `runtime.type`：`"none"`（L0 静态）、`"exec"`（L1 按次运行）、`"rpc"`（L3/常驻按需 `Socketpair` 子进程）。
- `runtime.disclaim`：**仅对拥有独立签名 `.app` Bundle 的插件允许开启 `disclaim: true`**（经 `spawn.Start` 新增的 `Options{Disclaim bool}` 显式控制）；裸二进制/脚本插件默认 `disclaim: false`。
- `hostCapabilities`：如实收敛为宿主可强制执行的受控接口能力（`terminal.write`、`surface.shm`、`agent.control`），**不虚构操作系统无法拦截的 `files.read`/`network` 伪沙箱权限**；首次启用第三方可执行插件时，在确认弹窗中明示「该插件以当前用户原生权限运行，不受系统沙箱限制」。
- `contributes.cli` 保留字黑名单：禁止插件注册任何 Posse 内置一级命令名（`app`、`daemon`、`remote`、`server`、`project`、`workspace`、`trace`、`terminal`、`task`、`discussion`、`collab`、`profile`、`session`、`hook`、`agent`、`web`、`plugin`、`run`、`help`、`version` 等）。

---

## 4. 传输协议、SHM 帧环、生命周期与 `daemon.handoff`

### 4.1 `possed` ↔ 插件与窗口 ↔ `possed` 传输设计

1. **`possed` ↔ `rpc` 插件：全双工 `unix.Socketpair`（fd 3）+ EOF Watchdog**
   - 彻底放弃文件系统 `.sock` 路径（消除 macOS `sun_path` 104 字节上限、残留文件与权限竞争）和脆弱的 `stdio` 模式（消除第三方库打印 `stdout` 污染协议）。
   - `possed` 创建 `unix.Socketpair(AF_UNIX, SOCK_STREAM, 0)`，子端经 `cmd.ExtraFiles`（fd 3）传给插件并置 `POSSE_PLUGIN_FD=3`；插件的 `stdout` 与 `stderr` 一并重定向到轮转日志 `$POSSE_HOME/logs/plugin-<id>.log`。
   - **孤儿进程免疫**：插件内建 watchdog 监听 fd 3 连接断开（EOF / `EPIPE`），一旦 `possed` 崩溃或被 `SIGKILL` 杀掉，内核自动关闭父端 FD，插件立即收到 EOF 并在 200ms 内自毁退出（`os.Exit(1)`）。
   - **帧读取与背压**：读写使用 `bufio.Reader` 强制单帧上限 `4 MiB`（禁用 64 KiB 上限的 `bufio.Scanner`）；帧就绪通知采用**单槽合并信号（coalescing）**绝不排队；大输出流（如 `logcat`）采用窗口 credit 背压。

2. **窗口 ↔ `possed`：本机流式订阅 `plugin.subscribe`**
   - 在 `internal/rpc` 与 `internal/client/client.go` 的 `Client.Open` 白名单中显式加入 `plugin.subscribe`（要求带有效本机桌面身份 `c.Desktop != nil && !c.Remote`），复用与 `terminal.attach` 相同的长连接帧机制，向窗口实时推送：
     - 合并后的 `surface.frame` 唤醒信号（含 `sessionId`、`shmGen`、`seq`）
     - `surface.state`、`surface.cursor`、`device.changed`、Agent 审批请求与工具操作进度
   - 大体积读取类请求（如应用列表、文件树、状态快照）走独立只读通道，不占用 `desktop.call` 的 256 KiB 写结果缓存限额。

3. **内存统计透明化**
   - `plugin/manager.go` 跟踪所有活跃插件 PID 及其子进程树 `procmem.Footprint`，并入 `daemon.memory` 与桌面底栏内存浮窗（单列「插件」分组，可一键停止空闲插件回收内存），确保不会冲击 `possed` 自身的 64 MiB Go 堆软上限，也不会在内存视图中隐形。

4. **音视频流与审批生命周期（修复后台空转与死锁）**
   - **严格区分「控制态」与「音视频流」**：当 `surfaceViewers == 0`（主窗关闭或最小化/遮挡超时且无独立设备窗）且未处于录屏中时，宿主立即下发 `surface.stopStream` 停止视频解码、SHM 写入、音频播放与相机采集；无任何活跃请求达 `idleTimeoutSec` 后退出插件子进程。
   - **统一底部轻审批条**：对齐现行 [`android_auth.go`](file:///Users/dengbo/.posse/worktrees/posse/plugin-system/internal/app/android_auth.go) 语义：提供 **`允许本次`** / **`本会话允许`（绑定 `boundTerminal`，终端退出或用户点击画布推进 `writerEpoch` 即刻回收控制权）** / **`拒绝`**。
   - **无窗快速失败**：若审批策略为 `ask` 且当前无活跃本机控制窗口（无 `plugin.subscribe` 写权限订阅者），立即返回 `no_window` 错误并提示用户打开 Posse 窗口或预先授权，严禁盲等超时。

### 4.2 匿名 SHM 三缓冲帧环（`SCM_RIGHTS` + Seqlock 防 TOCTOU + 窗口 Go 堆双缓冲拷贝）

```text
匿名 SHM FD（创建后立即 unlink，经 Socketpair / plugin.subscribe 的 SCM_RIGHTS 传递 FD）
┌──────────────────────────────────────────────────────────────────────┐
│ Header (64 bytes, 8-byte aligned)                                    │
│  [0..3]   magic = "PSHM" (0x5053484D)                                │
│  [4..7]   version = 1                                                │
│  [8..11]  slotCount = 3                                              │
│  [12..15] slotCapacity (bytes per slot)                              │
│  [16..23] latestSeq (atomic uint64, 始终为偶数表示已提交帧号)          │
│  [24..27] latestSlot (atomic uint32, 0..2)                           │
│  [28..31] readingSlot (atomic uint32, 0..2 or 0xFFFFFFFF)            │
│  [32..63] reserved                                                   │
├──────────────────────────────────────────────────────────────────────┤
│ SlotMeta[3] (each 32 bytes)                                          │
│  seq (atomic uint64: 0=空, 奇数=写入中, 偶数=已发布帧号)               │
│  width, height, stride (强制 stride == width * 4, 预乘 RGBA8888)      │
│  orientation, timestampNs                                            │
├──────────────────────────────────────────────────────────────────────┤
│ Slot[0..2]: 3 × slotCapacity bytes                                   │
└──────────────────────────────────────────────────────────────────────┘
```

- **防 TOCTOU 并发协议（Seqlock + 双重确认）**：
  - **写者（插件）**：
    1. 选取 `w != latestSlot && w != atomic.Load(&readingSlot)` 的槽位；
    2. 原子写 `SlotMeta[w].seq = nextSeq - 1`（奇数写入中标记）；
    3. 复核 `atomic.Load(&readingSlot) == w`（若刚好撞车则重选另一空闲槽）；
    4. 写入紧凑预乘 `RGBA8888` 像素与宽高/方向元数据；
    5. 原子写 `SlotMeta[w].seq = nextSeq`（偶数已发布），再依次原子写 `latestSlot = w`、`latestSeq = nextSeq`；
    6. 触发单槽合并的 `surface.frame` 唤醒信号。
  - **读者（窗口，安全对接 `mygo` `ui.Bitmap`）**：
    1. 读取 `seq := atomic.Load(&latestSeq)`；若等于上次已拷贝帧号或为 0 则跳过；
    2. 读 `s := atomic.Load(&latestSlot)` → `atomic.Store(&readingSlot, s)`；
    3. 复核 `atomic.Load(&SlotMeta[s].seq) == seq` 且 `seq % 2 == 0`（不吻合则放弃本次并清 `readingSlot` 重试 1 次）；
    4. **在持住 `readingSlot` 期间，将 `Slot[s]` 像素 `copy` 到窗口自有的复用双缓冲 Go 堆 `*image.RGBA`（`front`/`back` 交替，1280×720 仅 ~0.18 ms）**；
    5. 再次复核 `atomic.Load(&SlotMeta[s].seq) == seq` 后立即 `atomic.Store(&readingSlot, 0xFFFFFFFF)`；
    6. 将纯 Go 堆管理的 `*image.RGBA` 交给 `ui.Bitmap.Update(goBuf)`。
- **零风险收益**：彻底消灭 `mygo` `halveInto` / `render` / 后台截图编码读取已覆写或已 `munmap` 内存导致的画面撕裂与 `SIGSEGV`/`SIGBUS`；匿名 `unlink` + `SCM_RIGHTS`（复用 `internal/daemon/handoff.go` 现有 `sendFile`/`recvFile`）保证崩溃零磁盘残留且可任意重连；分辨率超过 `slotCapacity` 时新建匿名 SHM FD 并随 `shmGen` 递增下发，旧 FD 在窗口拷贝完成后安全 `munmap` + `Close`。

### 4.3 `daemon.handoff` 无损升级与 `possed.lock` 门禁

- **不递增 `handoffVersion`**：插件不参与 PTY FD 交接，终端 100% 不中断。
- **活跃事务阻断自动交接**：插件处于录屏中、文件推送或装包事务中时，向 `possed` 登记活跃操作计数，接入 `d.desktop.blockHandoff()`，阻止窗口自动触发 `handoff` 腰斩录屏或传输。
- **`possed.lock` 串行门禁（防新旧插件双开踩踏）**：
  1. 旧 `possed` 完成终端交接准备退出前，向所有活跃插件发 `plugin.shutdown`（等最多 1.5s，超时强杀），确认全部退出后才释放 `possed.lock`。
  2. 新 `possed` 在交接启动模式（`in != nil`）下，所有插件启动请求与 `plugin.*` / `surface.*` RPC 必须像 `startMobile()` 一样**等待 `possed.lock` 拿到后再放行**（等待超时回 `CodeRestarting`）。
  3. 窗口断流后重连到新 `possed` 自动恢复 `surface.open`；长等待 CLI（如 `wait`）收到 `restarting` 后携带剩余截止时间与审批上下文经 `doWait` 自动续等。

---

## 5. L0 主题插件与 VS Code 主题兼容

### 5.1 配置与热切换架构（修复 `terminalThemes()` 与 `colors(t)` 缓存）
- `ui.json` 保留 `theme`（`""` / `"light"` / `"dark"`），新增 `themeLight` 与 `themeDark`（空为内置默认主题；缺失或插件禁用时无声回退内置主题）。
- 引入不可变主题快照结构体 `resolvedThemes{ light, dark *ui.Theme; palLight, palDark palette; termLight, termDark *terminal.Theme; winLight, winDark term.Colors }`，通过 `atomic.Pointer[resolvedThemes]` 发布：
  - 主线程 `posseTheme(dark)`、`colors(t)`、`dataColor(t, i)`、`terminalThemes()` 与后台轮询协程 `windowColors(dark)` 全部无锁读取同一份不可变快照；
  - 切换主题或重载插件时，原子替换快照，**遍历所有已打开的 `termView` 显式调用 `v.term.SetTheme(cur.termLight, cur.termDark)`**，并触发主窗与所有独立设备窗口重绘；
  - 白底二维码等固定浅底组件使用独立固定常量色，不读用户可变 `posseTheme(false)`。

### 5.2 安全解析与 VS Code Color Theme 兼容
- **严禁调用会 `panic` 的 `ui.Hex`**：`internal/plugin/theme.go` 实现无 panic 的 `ParseColor(s string) (ui.Color, error)`（支持 `#RGB`、`#RGBA`、`#RRGGBB`、`#RRGGBBAA`），非法色值跳过并记录诊断警告（`posse plugin doctor` 可见），绝不崩溃。
- **VS Code 主题映射（支持 JSONC 注释/尾逗号及限插件目录内的单层相对路径 `include`）**：
  - 底色槽位（`background`/`side`/`canvas`/`band`/`raised`/`code`）若带 Alpha 一律 `.Over(baseBg)` 压平为不透明色（满足 `docs/design.md` 与 `mermaidStyle` 要求）；
  - `panel.border` 若 Alpha `< 0.04` 回退内置默认分隔线色，防止分隔线和深色浮层内高光消失；
  - 检测 `card` 与 `canvas` 相对亮度差，若 `< 0.02` 自动微调 `canvas` 明度，保住无边框卡片层级；
  - 自动从 `ui.accent` / `ui.surface` 派生 `Hover`/`Pressed`；搜索选中高亮 `SearchSelectedText` 按 `markOn` 亮度自适应选 `black` 或 `white`（WCAG 对比度 `≥ 4.5:1`）。

---

## 6. 官方插件迁移与体验升级

### 6.1 `plugins/android`（100% 零功能回退）
- 打包为极简签名 `PossePluginAndroid.app`（`disclaim: true`，内置随架构组装并签名的 `adb`、`scrcpy-server` 以及 `//go:embed` 的 `hotspothelper/classes.dex`）。
- 完整迁入原 `internal/android*`、`internal/app/android_*.go` 逻辑与 `internal/cli/android.go` 全部 18 个子命令；原 Android 单测全部在 `plugins/android` 下保留并运行。
- 音频播放由插件进程在活跃流期间负责（`surfaceViewers == 0` 立即停止）；画质/偏好逐字段覆写表单、双热区毛玻璃拖放、400ms 剪贴板 SHA-256 防回声协同、文件树、Wi-Fi 代理候选探测与覆盖确认、热点+QR、多包/OBB 安装回执均通过 L3 宿主标准工具协议与原生弹层无损承接。

### 6.2 `plugins/ios`（迁自 `ios-sim-mvp` + 安全可控的 60Hz 输入升级）
- 打包为签名 `PossePluginIOS.app`（独立 Bundle ID `com.dengbo.posse.plugin.ios`、`disclaim: true`、`Info.plist` 含 `NSCameraUsageDescription`、`entitlements.plist` 含 `com.apple.security.device.camera`，并在 M3 实测 Hardened Runtime `--options runtime` 下加载 `SimulatorKit.framework` 是否需 `com.apple.security.cs.disable-library-validation`）。
- **60Hz 原始 `IndigoMessage` 快路径 + 启动动态自校准**：
  - 报文内存一律经 `libSystem` 的 `calloc` 分配，交给 `sendWithMessage:freeWhenDone:true` 释放（杜绝 Go 堆被 C `free()` `SIGABRT` 或 UAF）；
  - 初始化时先调用官方符号 `IndigoHIDMessageForMouseNSEvent` 生成样本缓冲，校验 `msgh_size`、版本号与已知坐标/target 偏移量；完全吻合才开启 60Hz 原始报文快路径，任何偏差立即无声回退官方符号，保证未来 Xcode 升级绝不崩溃。
- **低延迟 USB HID 键盘**：ASCII 与功能键直发 USB HID Usage Code（`<1ms` 不碰剪贴板），仅中文/IME 走粘贴板 + `⌘V`。
- **精确区分滚轮与触控板**：保留 `ev.Momentum` 过滤，触控板（`ev.Precise == true`）直接跟随手势帧，离散鼠标滚轮补充平滑微步，且收到 `PointerDown` 时立即清空在途滚动序列。

---

## 7. 安装分发、技能同步与代码规范守门

### 7.1 官方分发、公证与升级安全
- **主分发源**：复用现有 **Cloudflare R2（`https://posse.shaoyan.uk/plugins/`）+ 扩展 `tools/servermanifest` 的 Ed25519 签名清单**（公钥复用 `mygo.json` 的 `updates.publicKey`），GitHub Release 仅作镜像与第三方插件源；同时支持 `posse plugin install <local.tar.gz | local-dir>` 离线安装。
- **签名与公证流程（`scripts/build-plugins.sh`）**：Developer ID 签名内部全部 Mach-O（`adb`、插件主程序、`.app`）→ 打包 `.zip` 提交 `xcrun notarytool submit --wait` → 对 `.app` 执行 `xcrun stapler staple` → 封包并生成 Ed25519 签名清单。`installer.go` 自建下载解压不附加 `com.apple.quarantine`。
- **先停后换**：安装、升级、卸载或 `plugin reload` 前，必须先经 `possed` 停止目标插件并确认 PID 完全退出，再原子切换目录（防运行中换包导致 `tccd` `EPERM`）。

### 7.2 技能同步与防双实例互踩（`internal/plugin/skills_sync.go`）
- 仅在用户显式执行插件 `install`/`enable`/`disable`/`remove` 时同步该单个插件的技能，**绝不在 `possed` 启动扫描时静默清扫全局 `$HOME` 技能目录**，避免 `~/.posse` 与 `~/.posse-dev` 互相删技能。
- 同步目标完整覆盖 `~/.agents/skills`、`~/.claude/skills` 与 `~/.gemini/config/skills`（Antigravity 相对软链），测试环境支持虚拟 `UserHome` 注入。
- 兼容接管老版本带有 `managed-by: posse` 标记的 `posse-android` 技能；卸载或迁移旧 `posse-android` 时同步清理 `~/.agents/.skill-lock.json` 对应条目并递增 `posseSkillsVersion`（`3 → 4`）。

### 7.3 既有代码规范守门单测对齐
- `internal/app/fonts_test.go`：`TestColorsInPalette` 保持严守，所有动态主题色计算收口在 `internal/app/style.go` 与 `internal/plugin/theme.go`。
- `internal/errtext/errtext_test.go` & `literals_test.go`：扫描范围扩展至覆盖顶层 `plugins/` 目录，确保插件内英文报错译文与禁写中文守门持续生效。
- `internal/app/l10n_test.go`：M5 清理旧 Android 界面时同步清理废弃 `locales` 键并重新运行 `go tool mygo generate`。

---

## 8. 分阶段实施路线与验收标准

- **M1：核心插件运行时、L0 主题映射、L1 脚本与 CLI（`internal/plugin` + `daemon` + `cli`）**
  - `manifest.go`、`registry.go`、`scripts.go`、`theme.go`（含安全 `ParseColor` + VS Code 兼容映射）、`shm_unix.go`（匿名 FD + `SCM_RIGHTS` + Seqlock 三缓冲）、`proto.go`（`Socketpair` + 4 MiB 限长 + 取消）、`manager.go`（`spawn` `Disclaim` 开关、EOF watchdog、`possed.lock` 门禁、内存聚合）、`skills_sync.go`、`installer.go`（R2 Ed25519 + 本地/归档）、`daemon` RPC 与 `plugin.subscribe`、`cli/plugin.go`（含 `--json` 回填、二级 `--help` 透传、保留字与未装引导）。
  - 验收：全套单测（含 SHM 高并发防撕裂压测、主题映射与非法色值安全测试、Socketpair/EOF 孤儿清理测试、CLI 透传与技能同步隔离测试、`errtext` 守门更新）。
- **M2：桌面极简宿主 UI（`internal/app/plugin_*.go` + L0 主题热切换）**
  - 不可变 `resolvedThemes` 快照与活跃 `termView.SetTheme` 热切、设置 → 外观选主题（明暗独立）、设置 → 插件管理页（官方按需下载/已装启停/Schema 设置/日志/内存）、`plugin_surface.go`（Go 堆双缓冲 copy、底部统一设备入口、停靠/独立窗、手势、`scopeDevice` 菜单让键、底部轻审批条、6s 浮卡）与 `plugin_tools.go`。
  - 验收：`TestPreview` 离屏截图验收 + `mygo vet` + `mygo i18n check`。
- **M3：`plugins/ios` 落地与 60Hz 输入升级**
  - 迁移 `ios-sim-mvp` 到 `plugins/ios`，落地 `PossePluginIOS.app` + `entitlements.plist` + `calloc` 原始 `IndigoMessage` 启动自校准 + USB HID 键盘 + 滚轮区分。
  - 验收：`POSSE_LIVE_IOS_SIM=1` 实测 + `PosseDev.app` 真窗连 `iPhone Duo` 拖拽/打字/滚轮/旋转/OCR/审批联调。
- **M4：`plugins/android` 迁出与零回退验证**
  - 迁移 `internal/android*` 与全部工具逻辑到 `plugins/android`（`PossePluginAndroid.app`），全量保留原单测与 18 个 CLI 子命令。
  - 验收：`plugins/android` 单测全绿 + `PosseDev.app` 真窗连 Android 真机逐项核对。
- **M5：主包瘦身、打包公证脚本与双插件真窗终验**
  - 清理主包旧 Android 代码与 `resources/darwin*/android`、补齐 `scripts/build-plugins.sh`、接入 `scripts/dev.sh` 与 `release.sh`、更新文档与 `locales/`；同时挂载 Android + iOS + 示例主题/脚本插件跑完真窗验收与全仓测试。
