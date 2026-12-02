# 在 Posse 内内置 iOS（模拟器 + 真机）替代 iPhone Use

目标是在彻底移除外部 `iPhoneUse.app`、`iphone-use` / `iphone-sim` MCP 与 LaunchAgent 后，用户可在 Posse 的终端旁直接连接本地 iOS 模拟器与真机，实时观看、触控、开发调试，并通过零配置 `posse ios` CLI 与内置技能 `posse-ios` 让当前会话的 Agent 接手，再随时取回控制。

界面与交互完全融入 Posse 现有移动设备范式：最右侧统一全局停靠栏、一键零断流弹出独立原生窗口（Android / iOS 模拟器 / iOS 真机可并排并行）、底部状态栏统一设备芯片，以及窗口底部按需轻授权条（只读免确认、交互写操作按需授权、用户点击画面即刻抢回）。

## 许可与独立实现原则

- 上游 `leeguooooo/iphone-use` 当前主仓为 PolyForm Shield 1.0.0（禁止用于竞争产品），`cameroncooke/AXe` 为 GPL v3，**均不得复制其代码或捆绑其二进制**。
- Posse 内置 iOS 能力全部独立自主实现；仅在协议层合理引入宽松许可（MIT / BSD）上游库或参考公开工程思路（如 `danielpaulus/go-ios` MIT 的 `usbmux` / `lockdown` / `syslog` 纯协议子包、`callstack/agent-device` MIT 与 `WebDriverAgent` BSD-3-Clause 的公开 XCTest 实践）。

## 本机实测基线与关键发现

基于本机 macOS（Xcode 27.1 `27A9275` 与 Xcode 26.4.1 `17E202` 共存，系统级 CoreDevice `651.13.5`、CoreSimulator `1174.9.2`）已核实的一手事实：

- **Xcode 27 架构变化**：Xcode 27 移除 `Simulator.app`，改由 `Contents/Applications/DeviceHub.app` 统一托管；`SimulatorKit.framework` 迁至 `Contents/SharedFrameworks/SimulatorKit.framework`。Apple 的 DeviceHub 显示模拟器走 `CoreSimulator + SimulatorKit`（IOSurface + Indigo HID），显示真机走 `AVConference`，均不经过 XCTest。
- **系统级单实例框架**：`CoreSimulator.framework`（含 `CoreSimDeviceIO`）与 `CoreDevice.framework` 安装在系统目录 `/Library/Developer/PrivateFrameworks/`，不随具体 Xcode 路径搬家。`CoreSimDeviceIO` 的 `registerScreenCallbacksWithUUID:...` 在本机 `iPhone Duo` 上 **113 ms** 即拿到双屏 BGRA `IOSurface`（`1398×2034` / `2007×2853`），整帧拷贝 **1.63–2.51 ms**，且按画面变化回调（静止 4 秒仅触发 2 次）。
- **多 Xcode `runFirstLaunch` 陷阱**：Xcode 26 的 `devicectl` 包装脚本硬编码 `EXPECTED_VERSION="518.27"`，与系统 `651.13.5` 不一致，走默认 `xcrun devicectl` 会反复触发 `xcodebuild -runFirstLaunch`。Posse 必须直接调用系统二进制 `/Library/Developer/PrivateFrameworks/CoreDevice.framework/Versions/A/Resources/bin/devicectl`，并通过 `DEVELOPER_DIR` 优先选用最新 Xcode（本机为 `/Applications/Xcode-27.1.0.app/Contents/Developer`）运行 `xcodebuild` 与加载 `SimulatorKit`，不修改系统全局 `xcode-select`。
- **多屏/折叠屏（`iPhone Duo`）选屏规则**：`devicectl device info displays` 实测外屏 `primary:true` 但 `active:false`（息屏），内屏 `LCD-1` 为 `active:true` 且 `currentOrientation: rot180`。不得假设默认主屏即当前亮屏，必须按 `active` 动态选屏并按各屏独立旋转角度换算坐标。
- **真机无线隧道约束**：`devicectl` 不提供通用端口转发子命令；CoreDevice 隧道依赖 `TunnelAssertionRequest` 存活，无持有者时宽限期一过即拆除。免 root 的可行路径是借系统已建隧道：由长驻的 `devicectl device process launch --console` 直接拉起已安装的 `.xctrunner`（同时免去常驻一两百 MiB 的 `xcodebuild` 并持有隧道 assertion），再从 `devicectl device info details -j` 读 `tunnelIPAddress` 由 Go 直拨 `[ipv6]:port`。
- **视频接缝与权限约束**：Posse 现有 `androidmedia/movie_darwin.go` 与 MyGo 上屏共用 `*image.RGBA`（而非 H.264），`androidvideo/decoder_darwin.go` 为同步解码不重排。USB 真机走 `CoreMediaIO / AVFoundation`（`kCMIOHardwarePropertyAllowScreenCaptureDevices = 1`）需要给 Posse（含 Hardened Runtime 公证）补 `NSCameraUsageDescription` 与 `com.apple.security.device.camera` entitlement。

## 总体架构

```mermaid
flowchart LR
    subgraph Posse["Posse 窗口进程（仅抽窄接缝）"]
        Pane["mirrorPane 停靠栏 / 独立多机窗"] --> Frame["MyGo Bitmap / androidmedia 录屏（RGBA）"]
        Auth["deviceAuthPrompt 共用授权条"]
        UI["androidui 通用树 + ParseIOS + Vision OCR"]
    end
    subgraph Sim["iOS 模拟器（零 Runner，全原生 purego）"]
        S1["CoreSimDeviceIO IOSurface 回调"] --> Pane
        S2["SimulatorKit Indigo HID + simctl pbcopy"]
        S3["AXPTranslator 无障碍树"] --> UI
    end
    subgraph Dev["iOS 真机（USB + Wi-Fi）"]
        D1["USB：CoreMediaIO 60fps 免签名观看"] --> Pane
        D2["PosseIOSRunner（600–900行 Swift：输入/AX/MJPEG）"] --> UI
        D3["系统路径 devicectl：拉起 Runner / 持隧道 / 工具"]
        D4["go-ios usbmux/lockdown：USB 转发 / syslog"]
    end
    D4 -->|"USB 127.0.0.1"| D2
    D3 -->|"Wi-Fi tunnelIPAddress"| D2
```

### 1. 模拟器路线：全原生 purego（首版无 Runner）

- **画面**：通过 `purego` 调用系统 `/Library/Developer/PrivateFrameworks/CoreSimulator.framework`（`CoreSimDeviceIO`）注册帧回调与 `surfacesChanged` 回调，按 `active` 选屏、加锁 `IOSurface` 并用 `vImage` 缩放到长边 1280 转成 `*image.RGBA` 喂给 MyGo `ui.Bitmap` 与现有录屏；静止画面零空转。
- **输入**：从选定 `DEVELOPER_DIR` 的 `SimulatorKit.framework` `dlopen` 加载 `SimDeviceLegacyHIDClient` 与 `IndigoHIDMessageFor...` 构造器，实现毫秒级单击、拖动、双指捏合、Home/锁屏/音量、硬件键盘输入；中文/Unicode 通过 `simctl pbcopy` + HID `⌘V` 粘贴。
- **无障碍 UI 树**：优先经 `CoreSimulator` `sendAccessibilityRequestAsync` / `AccessibilityPlatformTranslation`（`AXPTranslator`）直读模拟器 UI 树；仅在 P0 实测深度性能或准确度不达标时，才启用「按需 Runner 只读 AX」兜底（不承担视频和输入）。
- **开发工具**：通过 `xcrun simctl`（显式 `DEVELOPER_DIR`）与系统路径 `devicectl` 覆盖 `boot` / `shutdown` / `erase`、`install` / `uninstall`、`launch` / `terminate`、`openurl`、`devicectl device pasteboard copy|paste`（实测 Xcode 27 + DeviceHub 下 `simctl pbcopy` 易被忽略，`devicectl pasteboard` 稳定生效）、`location`、`privacy`、`status_bar`、`ui appearance`、`get_app_container`、`spawn log stream` 及 `io screenConfig`。

### 2. 真机路线：观看与操控解耦、USB 与 Wi-Fi 同阶段交付

- **设备发现与工具**：
  - 引入 MIT 许可 `go-ios` 的纯协议子包（`usbmux`、`lockdown`、`syslog`，不引带 `gvisor` 的 tunnel 包），实现毫秒级 USB 热插拔、TCP 端口转发与 `com.apple.syslog_relay` 实时日志。
  - 直接调用系统路径 `devicectl` 覆盖 Wi-Fi 已配对设备列表、应用安装/卸载/启停、深链、容器文件拷贝、剪贴板、锁屏状态、显示器信息、模拟定位/状态栏与系统崩溃日志（`systemCrashLogs`）。
- **USB 未签名观看（即插即看）**：通过 `CoreMediaIO` + `AVFoundation` 获取 60 fps 硬件级画面与音频（`CVPixelBuffer` → `*image.RGBA`），无需开发者账号与签名即可观看、截图、录屏与开发调试；顶栏提供一键「启用操控」触发 Runner 签名构建。
- **极简自研 `PosseIOSRunner`（Swift XCTest，600–900 行源码随包分发）**：
  - 单一常驻测试方法启动 `NWListener`，无宿主 App，仅生成 `.xctrunner`。
  - **UI 树与输入**：首版直接采用公开 `XCUIElement.snapshot`（带深度/节点上限）或经实测验证的轻量私有 9 属性 AX 快照 + 深度阶梯回退；跳过无意义 Quiescence 等待，直接合成单指/多指手势与键入，并按 `interfaceOrientation` 与系统根帧做坐标换算。
  - **视频（Wi-Fi 或无相机权限时）**：首版直接输出静止去重、长边 1280 的 MJPEG 流（无人观看即停抓，Mac 端 `ImageIO` 硬件解码）；仅当 P0-7 实测 Wi-Fi 带宽成为瓶颈时再追加无 B 帧 Annex-B `VideoToolbox` H.264 编码直喂现有解码器。
  - **启动与传输**：
    - USB 优先用系统路径 `devicectl device process launch --console` 直接拉起已安装 `.xctrunner`（省去常驻 `xcodebuild`，保留 `xcodebuild test-without-building` 为兜底），Runner 监听 `127.0.0.1` 经 `usbmux` 转发；
    - Wi-Fi 通过 `--console` 持有 CoreDevice 隧道 assertion，读取 `tunnelIPAddress` 直拨 `[ipv6]:port`（Runner 绑定隧道/双栈端口），所有请求强制每请求 HMAC-SHA256 + Nonce 验签（密钥启动时经环境变量注入）；若隧道受限则按 P0-6 结果决定是否提供显式局域网 IP 兜底。
  - **缓存与生命周期**：`.xctestrun` 缓存键绑定「源码哈希 + Team ID + Bundle ID + UDID + Xcode build + CoreDevice 版本 + 设备 iOS build」；绝不在后台探活时拉起 Runner（防手机反复弹密码框）；关窗或释放控制即 `POST /shutdown`；敏感密码/Face ID 界面自动暂停读屏；动作进入合成后遇错报 `outcome_unknown` 禁盲目重放。

### 3. 代码抽象与交互融合（控制回归风险）

- **窄接口优先，不急于大改 Android 现有 ~7k 行代码**：
  - 在 `internal/app` 新增 `mirrorPane` 槽位接口（`View(c)`、`Title()`、`DeviceKey()`、`Close()`、`Detached()`），`androidMirrorStream` 仅补适配方法，不改内部字段；主窗最右侧统一停靠栏与独立多机窗列表同时容纳 Android、iOS 模拟器与 iOS 真机。
  - 将 `internal/app/android_auth.go` 抽为平台无关的单槽位 `deviceAuthPrompt`，避免 Android 与 iOS 并发审批冲突。
  - 底部状态栏合并为单一「设备」芯片，弹出分组列表（Android / iOS 真机 / iOS 模拟器，已启动优先，底部可一键启动常用模拟器）；终端右上角快捷按钮按相同分组选机绑定。
  - iOS 直接复用 `internal/androidui` 平台无关的 `Node / Observation / Condition / SnapshotStore / Filter / AnnotateFrame`（仅补 `ParseIOS`），并新增基于 macOS `Vision.framework`（`purego`）的本地中文 OCR 能力，同时惠及 iOS 与 Android。
- **新增包布局**：
  - `internal/iossim/`：`CoreSimulator` / `SimulatorKit` / `AXPTranslator` purego 桥接与 `simctl` 封装
  - `internal/iosdevice/`：系统路径 `devicectl` 封装、`go-ios` usbmux/lockdown/syslog、`CoreMediaIO` 采集与工具链探测
  - `internal/iosrunner/`：内置极简 Swift XCTest Runner 源码、签名构建缓存管理与 HMAC HTTP/MJPEG 客户端
  - `internal/ocr/`：macOS `Vision.framework` 本地文字识别（`purego`），供 `wait --ocr-present` 与自绘页面定位
  - `internal/cli/ios.go` 与内嵌 `ios_guide.md`：提供 `posse ios` 零配置 CLI 并注册内置技能 `posse-ios`

## 分阶段实施与验收

### 阶段 0：本机 Xcode 27 PoC（消除全部核心未知项）

1. **P0-1 模拟器画面**：在 `iPhone Duo`（iOS 27.1）与 `iPhone 17`（iOS 27.0）滚动设置列表，验证 `CoreSimDeviceIO` 帧回调速率、缩放到 1280 后的上屏帧率、窗口 CPU、`surfacesChanged` 与 `active` 切屏及 `rot180` 方向校正。目标：中位数 ≥55 fps、CPU ≤10%、切屏 1 秒内跟上。
2. **P0-2 模拟器 HID**：分别从 Xcode 26.4.1 与 27.1 加载 `SimulatorKit`，验证单击、拖动、双指、Home/锁屏键、硬件键盘与 `simctl pbcopy + ⌘V` 中文输入（覆盖 `iPhone Duo` 双屏与 `rot180`）。目标：落点误差 ≤2 pt，双 Xcode 均可用。
3. **P0-3 模拟器 AX**：验证 `AXPTranslator` 读取设置、SpringBoard、系统权限弹窗、WebView、键盘的耗时与元素完整度，对比 XCTest 快照。目标：典型屏 ≤500 ms，label/frame 一致率 ≥95%；不达标则启用按需 Runner 只读 AX。
4. **P0-4 USB CoreMediaIO**：在带 `com.apple.security.device.camera` 与 `NSCameraUsageDescription` 的 `PosseDev.app` 中实测真机 TCC 弹窗、60 fps 画面、锁屏画面，以及与 `usbmux` / `devicectl` 并行 10 分钟稳定性。
5. **P0-5 免 `xcodebuild` 拉起 Runner**：实测删掉内嵌 XCTest 框架后经系统路径 `devicectl device process launch --console` 拉起已安装 `.xctrunner`，对比 `xcodebuild` 的内存占用（`phys_footprint`）与冷启耗时。
6. **P0-6 真机 USB & Wi-Fi 连接**：实测 (a) `usbmux` 连 `127.0.0.1` Runner；(b) `--console` 持隧道时读 `tunnelIPAddress` 由非 root Go 进程直拨 `[ipv6]:port`，测 RTT、锁屏/休眠重连与宽限期；(c) 局域网 IP 兜底与本地网络权限表现。
7. **P0-7 Runner 截图吞吐**：实测真机 `XCUIScreen` JPEG（0.5× 缩放、质量 0.6）帧率、CPU 与温升，对比 MJPEG 直传 vs 机上 H.264，决定 Wi-Fi 首版是否需要 H.264。
8. **P0-8 签名与错误分类**：实测自动签名构建（含冷/热构建耗时），提炼证书、描述文件、设备未信任、Developer Mode、DDI 未挂载的明确错误分类与 UI 引导文案。
9. **P0-9 工具链隔离**：保持 `xcode-select` 指向 Xcode 26，确认 Posse 调用系统路径 `devicectl` 不触发 `runFirstLaunch`，且 `DEVELOPER_DIR` 指向 Xcode 27 构建的 Runner 可在旧 iOS 真机运行。

### 阶段 0 已完成实测记录（本机 Xcode 27.1 + Xcode 26.4.1 共存环境）

以下非真机 PoC 已在 `iPhone Duo`（iOS 27.1，双屏）上实测通过，关键工程边界已锁定：

- **P0-9 工具链隔离（已通过）**：保持 `xcode-select` 指向 Xcode 26.4.1，直接调用系统路径 `/Library/Developer/PrivateFrameworks/CoreDevice.framework/Versions/A/Resources/bin/devicectl list devices -j -` 仅耗时 **83 ms**、零 `runFirstLaunch`、返回 6 台设备完整 JSON。
- **P0-1 模拟器画面（已通过）**：`CoreSimDeviceIO` 连接 **1.17 ms**；`iPhone Duo` 内屏 `2007×2853` → `vImage` 缩放到 `900×1280` 转 RGBA 单帧 **p50 = 1.80 ms / p95 = 2.04 ms**（外屏 `1398×2034` → `879×1280` **p50 = 1.16 ms**）。连续上下滚动实测：**Xcode 27.1 达 65.9 fps（平均缩放 3.01 ms/帧），Xcode 26.4.1 达 65.8 fps（平均缩放 2.50 ms/帧）**，静止时零空转回调。
- **P0-2 模拟器 HID 与剪贴板（基本通过，锁死 3 个工程坑）**：
  - 双版本 `SimulatorKit` 的 `IndigoHIDMessageFor*` 符号完全一致；多屏目标值由 `0x40000000 | displayId` 计算（实测 `0x40000001` 精准命中外屏，点击 `(418, 630)` 准确点开设置搜索页）。
  - `IndigoHIDMessageForMouseNSEvent` 内置 **~16 ms 拖动限流器**，连续 Move 间隔短于 16 ms 会被直接丢弃返回 `NULL`；Posse 派发层需按 ≥16 ms 合并拖动事件。
  - Xcode 27 + `DeviceHub` 下 `simctl pbcopy` 写入不稳定，改用系统路径 `devicectl device pasteboard copy --type public.utf8-plain-text` 实测写入并 `paste` 读回中文 `通用中文测试` 成功；外屏硬件键盘事件在开启/关闭软键盘模式下的行为需在阶段 1 补全（并验证 `AX` 直接 `setValue` 或软键盘输入）。
- **P0-3 模拟器无障碍树（已通过，碾压预期）**：
  - 走 `AXPTranslator` + `SimDevice sendAccessibilityRequestAsync`（需实现 macOS 27 的 `accessibilityTranslationConvertPlatformFrameToSystem:withContext:(uint32_t)postProcess:`），热读取整棵 UI 树仅 **32–84 ms**（冷启 **215 ms**），完整拿到 `role / label / identifier / frame`。
  - 坑点锁定：双屏切换后 `frontmostApplicationWithDisplayId:` 可能返回陈旧 PID；改用 **`objectAtPoint:(屏中心, activeDisplayId)`（73 ms）→ `translationApplicationObjectForPid:`（84 ms）** 可 100% 精准拿当前活跃屏真实前台 UI 树。
- **本地 Vision OCR 附加实测**：`VNRecognizeTextRequest`（`zh-Hans` + `en-US`）对 `iPhone Duo` 截图 8/8 全中中文与英文及精确坐标；但首次冷加载 `Accurate` 模型耗时 **13.4 s**，正式集成必须常驻/复用进程并支持 `Fast` 档，绝不按次起子进程冷加载。
- **待真机接通后补测**：P0-4（USB CoreMediaIO + 相机 entitlement）、P0-5（`devicectl` 免 `xcodebuild` 拉 Runner）、P0-6（USB `usbmux` + Wi-Fi 隧道直拨）、P0-7（Runner 截图吞吐）、P0-8（自动签名错误分类）。

### 阶段 1：窄接口 + iOS 模拟器全原生 MVP + Vision OCR

- 落地 `mirrorPane`、`deviceAuthPrompt` 与底栏统一设备芯片。
- 落地 `internal/iossim`（IOSurface 画面、Indigo HID 输入、AXPTranslator UI 树、`simctl` 开发工具）、`internal/ocr`、`posse ios` CLI 与 `posse-ios` 技能。
- 验收：无外部依赖下，1 秒内打开 `iPhone 17` / `iPhone Duo` 模拟器停靠栏与独立窗，滚动 ≥55 fps，完成点按/拖动/中文输入/装包/深链/Agent `posse ios` 授权接管与用户抢回。

### 阶段 2：iOS 真机全功能（USB + Wi-Fi 同阶段交付）

- 落地 `internal/iosdevice`（`go-ios` usbmux/lockdown/syslog、系统路径 `devicectl`、`CoreMediaIO` USB 60fps 观看、相机 entitlement 配置）与 `internal/iosrunner`（极简 Swift XCTest Runner、签名引导向导、缓存复用、`devicectl` 拉起与隧道直拨）。
- 覆盖 USB 未签名即插即看、USB 完整操控、Wi-Fi 无线连接与断线恢复、真机实时日志与崩溃日志读取。

### 阶段 3：移除 `iPhoneUse.app` 独立验收与代码整理

- 停止并卸载本机 `iPhoneUse.app` 及其 LaunchAgent、移除 `iphone-use` / `iphone-sim` MCP 配置，在干净环境下以 Posse 独立验收「Android + iOS 模拟器 + iOS 真机（USB 与 Wi-Fi）」并发观看、手控、Agent `posse ios` 全链路操作与关窗资源回收。
- 按实际重复度将稳定后的公共逻辑整理进共享包，并同步更新 `docs/features/ui.md`、`docs/features/agents.md` 与 `docs/release.md`。
