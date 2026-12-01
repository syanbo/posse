# 在 Posse 内替代 DroidMirror

目标是即使 Mac 从未安装 DroidMirror，用户仍可在 Posse 的终端旁选取已授权的 Android 真机，实时观看和操作，让当前会话里的 agent 接手，再随时取回控制。面向本机 USB 真机优先交付这条完整流程。Posse 自己拥有设备连接、分栏和 agent 工具，从上游引入固定版本的开源 scrcpy-server。

## 当前开发版

Posse.app 自带 Google ADB 35.0.2（按 Mac 架构打包）、scrcpy-server 4.1 和许可。通过底部状态栏与终端快捷入口打开最右侧全局停靠栏或独立窗口，直接通过 USB/无线连接手机。视频用 VideoToolbox 解码并在 MyGo 中绘制，人工输入和会话控制共用独立的 scrcpy 控制连接。会话内不再依赖外部或内置 MCP，直接使用零配置 `posse android` CLI 与内置技能 `posse-android`：只读命令（`devices`、`observe`、`screenshot`、`wait`、`top`、`logcat`）免确认可用，交互式写操作（`tap`、`swipe`、`fill`、`key`、`batch`）按需在窗口底部弹轻授权条（允许本次 / 本会话允许 / 拒绝），允许本会话后切去别的工作区或代码标签仍可持续后台操控，点击手机画面即刻收回控制权。UI 树采集复用随包 `app_process` DEX 按需连接 `UiAutomation`（空闲 5 秒自动断开，不可用时回退 `uiautomator dump`）。[分栏行为](../features/ui.md) · [终端控制](../features/agents.md) · [随包资源](../release.md)

小米 USB 真机上，在系统设置页往返拖动 22 次，33.70 秒内采到 31 组开发版读数。默认长边 1280、60 fps 上限、8 Mbps，解码中位数 57 FPS，分栏提交新画面的中位数 45 FPS。最高分别是 60 和 57。这是应用内计数；端到端的点击延迟需另测。实机用 Posse MCP 获取 586 × 1280 截图、拖动设置列表、点开搜索框，粘贴中文后从手机控件读到相同文字。收回控制后原终端调用系统按键被拒绝。

镜像顶栏、侧栏和「更多」的操作见[分栏行为](../features/ui.md)。在同一台手机上从侧栏保存了 586 × 1280 PNG 和 7.66 秒的 H.264 / AAC MOV，录像逐帧解码通过。热点面板能读取开关状态。在独立 Android 11 模拟器上验证了热点启停、当前 Wi-Fi 代理保存与重新连接后生效、分包安装和 Mac 图片粘贴。Apple Silicon 与同一干净基线的构建对比，安装后的 App 增加约 8.2 MiB，压缩 DMG 增加约 3.3 MiB。

## 从实际安装包确定替代范围

核对对象是 NeoLabs DroidMirror 0.6.1（1030），bundle ID 为 `com.neolabsapp.androidmirror`。Apple 商店同一标识的 1.0 另有公开功能说明。[本机版本的更新源](https://downloads.neolabsapp.com/droidmirror/appcast.xml) · [Apple 产品资料](https://itunes.apple.com/lookup?bundleId=com.neolabsapp.androidmirror&country=us)

- **投屏和触控。** 安装包自带 ADB、镜像宿主和 scrcpy-server。主包的 `Contents/Resources/scrcpy/scrcpy-server` 是 733706 字节，SHA-256 为 `deacb991ed2509715160ffdc7907e47b4160eb30d1566217e9047fd5b8850cae`，与 Genymobile 官方 4.1 发布件一致。本机安装包的镜像状态文案也标明 H.264。Posse 可从上游取同一发布件，重做 Mac 侧播放器和输入。[上游发布及校验值](https://api.github.com/repos/Genymobile/scrcpy/releases/tags/v4.1)
- **原型的外部依赖。** 最初的观看模式通过 ScreenCaptureKit 采集 DroidMirror 窗口，控制模式启动其包内的 MCP。开发版已替换这两个入口。[内置 USB 客户端](../../internal/androidmirror/session.go)
- **Agent。** 本机内置 MCP 在 `initialize` 报告版本 0.11.0，`tools/list` 实际返回 37 项。它们包括设备信息与网络、屏幕观察和操作、控制权释放、应用管理、文件操作、音量、录制、日志和崩溃报告。旧分栏调用其中六项。当前 Posse MCP 的工具集另行定义；按控件定位与等待条件是后续扩展方向。
- **Mac 集成。** 本机包还有独立应用窗口宿主、Finder File Provider、缩略图扩展和 NeoLabs 的 Android Helper。安装包文案将 Helper 与融合模式、图片剪贴板和链接接力关联。应用独立窗口标注 Android 15+。将无线配对、音频与录屏、APK/分包、Finder、图片和链接接力列入功能对齐清单。Native 宿主和 Helper 各自重新选实现；上游 scrcpy 的许可证只覆盖其自身。[Apple 产品资料](https://itunes.apple.com/lookup?bundleId=com.neolabsapp.androidmirror&country=us) · [上游许可](https://github.com/Genymobile/scrcpy/blob/v4.1/LICENSE)

手机端也可以自己写。普通 APK 通过 MediaProjection 录屏，每次开始都要用户同意；要跨应用操作，还要另外启用有手势能力的无障碍服务。优先做好 USB 开发机时，已有的 ADB 授权链路更适合。[Android 录屏授权](https://developer.android.com/media/grow/media-projection#user-consent) · [Android 无障碍服务](https://developer.android.com/reference/android/accessibilityservice/AccessibilityService)

## 从实际操作确定分栏入口

在本机 DroidMirror 选中 USB 在线的小米后，设备页的「屏幕镜像」会打开或切换到独立镜像窗口。返回、主屏、最近任务、截图和重连在镜像窗口内就能操作。安装应用、设备文件等入口收在「更多设备操作」。通用设置里的 MCP 开关允许本机 AI 客户端操作可见的整机镜像。

同一台手机息屏时，窗口提示「当前设备已息屏，点按亮屏」，底部显示「接收 0 · 显示 0 FPS」。通过 MCP 亮屏后，提示消失，一次读数为「接收 3 · 显示 3 FPS」。滚动时的读数见下文真机对照。

Posse 分栏内直接选机，沿用已有的返回、主屏、最近任务和文字输入。侧栏提供电源键与手机屏幕开关；设备断线时在同一位置提供重连。分栏显示绑定的终端和当前由谁操作，用户可在这里将设备交给当前会话或收回。截图放在分栏工具栏，安装应用和文件管理留在设备菜单。

## 为什么要换链路

旧分栏的操作模式用 `screen_take_screenshot` 传整张 JPEG。空闲时两轮取图之间再等 250 ms；点击时依次取图、发动作、再取图，这期间拒绝下一次输入。拖动在鼠标抬起后才把起点、终点和时长发给手机。[当前输入派发](../../internal/app/android_control.go) · [当前手势处理](../../internal/app/android_control_view.go)

本机对同一台小米连续调用 DroidMirror MCP，只取图，得到 735 × 1600 的预览。六次往返分别为 3155、543、439、556、536、428 ms，中位数约 540 ms。这包含工具调用和图片传输，只能作为旧截图接口的基线；还要单独测手指动作到窗口反馈的时间。

## 开源方案与现有 MCP 的取舍

- **scrcpy，作为分栏底层。** 手机持续编码，视频和输入走独立连接。Posse 能按鼠标按下、移动、松开的时机发事件，也能持续显示 agent 操作后的画面。需要自己完成 Mac 分栏嵌入和版本适配。其协议提供画面与输入，按控件名定位还需要单独的界面树。[scrcpy 架构](https://github.com/Genymobile/scrcpy/blob/v4.1/doc/develop.md#protocol)
- **Tango / ya-webadb，作为网页分栏的备选。** 开源 TypeScript SDK 已实现 ADB 和 scrcpy 客户端。若未来需要浏览器版本，可复用其取流、解码和控制代码；在当前 Mac 原生窗口使用时，还需验证 WebView 到 USB 的连接方式及视频表现。[Tango 开发文档](https://tangoadb.dev/scrcpy/) · [开源仓库](https://github.com/yume-chan/ya-webadb)
- **Mobile Next mobile-mcp，参考会话交互。** 它支持 Android 真机，让 agent 读取控件、按引用点击或按需截图。Claude Code 的 `/mobile-mirror` 与目标体验最接近；插件源码里是显示一张 PNG 后再请求下张截图。换用该插件能得到终端侧栏，其实现仍需要逐帧取图。[支持的设备和工具](https://github.com/mobile-next/mobile-mcp#main-features) · [侧栏取图循环](https://github.com/mobile-next/mobile-mcp/blob/d1e946953e533dfa047932b2b1b998fe944323e7/plugin/hooks/register.tsx#L114-L140)
- **Appium UiAutomator2，适合自动化测试。** 当需求是按资源 ID 或无障碍描述找控件、操作后做断言时，它有成熟接口，也支持 MJPEG 和 Android 10+ 的 BiDi 视频流。选它需要一起维护 Appium 驱动和设备上的测试会话。在已有 agent 操作工具的情况下，首版分栏可直接用 scrcpy。[控件定位](https://appium.github.io/appium-uiautomator2-driver/latest/reference/locator-strategies/) · [视频流](https://appium.github.io/appium-uiautomator2-driver/latest/guides/media-stream/) · [MJPEG](https://appium.github.io/appium-uiautomator2-driver/latest/guides/mjpeg/)
- **当前 DroidMirror MCP，作为行为对照。** 以同一测试页面分别核对控件文字和边界、点击、滑动、输入及结果。产品中的人工操作和 agent 工具都使用 Posse 的设备会话。[当前分栏行为](../features/ui.md)

## 视频和输入各走一条连接

```mermaid
flowchart LR
    A["当前会话的 agent"] -->|"按需截图、操作"| C["Posse 设备会话"]
    W["Posse 安卓分栏"] -->|"按下、移动、松开"| C
    C -->|"USB / ADB 控制连接"| S["手机上的 scrcpy-server"]
    S -->|"USB / ADB 视频连接 · H.264"| V["Mac 原生视频层"]
    V -->|"嵌入"| W
```

- **连接。** 用设备序列号定向连接。多台设备先选机，离线或未授权时显示对应状态。视频和输入共用一个临时 server。开启设备音频或监听剪贴板时按需另建专属连接，关闭时回收。开发和发布包均使用包内 ADB 和经过校验的固定版本 server，并附许可。上游的客户端与服务端协议需要版本匹配。某些小米机型的触控需要额外的「USB 调试（安全设置）」。[上游协议](https://github.com/Genymobile/scrcpy/blob/v4.1/doc/develop.md#protocol) · [设备要求](https://github.com/Genymobile/scrcpy/blob/v4.1/README.md#prerequisites)
- **显示。** 默认 H.264、长边 1280、60 fps 上限。Android 用 MediaCodec 编码，Mac 用 VideoToolbox 解码，MyGo 的位图控件负责分栏显示、裁剪及输入命中。只替换还没显示的已解码图像。保持压缩帧之间的解码依赖；会话截图使用窗口已经解码的画面。用户或 agent 请求截图时才生成图片。[MyGo 原生视图布局](../../third_party/mygo/ui/webview.go) · [Apple 视频显示层](https://developer.apple.com/documentation/avfoundation/avsamplebufferdisplaylayer)
- **输入。** 指针按下即发 down，移动发 move，抬起发 up；只合并尚未发出的连续 move。设备旋转、失焦、转移控制或断线时结束旧手势。每次手势绑定设备、当前视频尺寸和画面代次，避免旧坐标落到新画面。中文粘贴只在用户明确发送时把该段文字写入手机剪贴板，并请求 Android 粘贴；以目标输入框读回为验收。默认关闭双向剪贴板同步。[上游剪贴板与输入](https://github.com/Genymobile/scrcpy/blob/v4.1/doc/control.md#copy-paste)

## 会话怎样接手

从底部状态栏或终端右上角快捷入口打开手机，也可由终端里的 Agent 直接发起 `posse android` 触发窗口底部按需授权条（允许本次 / 本会话允许 / 拒绝）。窗口保存工作区、终端和设备的绑定；CLI 通过 Posse 的本机窗口 socket 接入（无头开发命令直接复用内置 ADB）。每次写操作核对工作区、正在运行的终端、设备控制权与画面代次；授权本会话后切去别的工作区或代码标签仍可后台继续操作。macOS 上的窗口 socket 仅允许同一系统用户访问。

用户收回后，排队中的旧输入失效，在途的触摸被取消。关闭或隐藏分栏时，窗口回收视频、控制连接和本次设备端临时文件。只读桌面身份打开无控制通道的镜像。

scrcpy 提供画面和输入。类似 iPhone Use 的「按控件文字定位」需要 Posse 自己读取 Android 界面树，候选实现是按需通过 UI Automator 读取文字、标识、可操作属性与边界；自绘页面允许按截图坐标操作。用新观察或截图检查操作结果，收到触控回执只表示已派发。

## 本机验证到哪里

Mac 已有 ADB 35.0.2 和 scrcpy 4.1。用 720 × 1280、30 fps 的半秒 H.264 合成片段做离屏验证，VideoToolbox 确认使用硬件解码，15 个输入帧全部输出为像素缓冲，错误为 0。相同的压缩样本交给 AVSampleBufferDisplayLayer 后，系统报告已准备显示，离屏环境未取回已呈现的像素。后续已在 Mac 分栏验证实时画面，结果见本页开头。

**USB 真机滚动。** 小米保持 DroidMirror「原始」画质，8 Mbps，分辨率和帧率均不限。在 Android 系统设置列表经 MCP 上下拖动 22 次，历时 33.98 秒。「显示与亮度」一项的上边缘从 y=1743 移到 769，结束时回到 1753。按手势开始和结束时刻对齐，Mac 原生镜像状态栏共采到 20 次读数。接收帧率中位数为 63.5 FPS（23–78），显示帧率中位数为 59.5 FPS（20–66）。数值来自窗口状态栏的抽样，触控到画面的耗时仍需单独测量。

**同页截图轮询。** 滚动结束后，在同一设置页按旧版 Posse 的空闲刷新节奏连续取 6 张截图，每张返回后等 250 ms 再取下一张。六次均成功，往返分别为 640、632、651、685、686、627 ms，中位数约 646 ms。首张与末张返回相隔 4.541 秒，5 个更新间隔折合每秒收到 1.10 张。该值测到 MCP 返回图片为止，未计入 Posse 解码和绘制。测试后已退出设置并释放控制权。

## 实施与验收

1. **先打通 USB 真机分栏。** 在 Posse Dev 中验证小米的首帧、连续拖动、长按、亮屏、返回和中文粘贴。覆盖旋转中抬手、拔插、多台同型号设备，以及菜单覆盖视频时点击不会穿透。客户端与固定服务端一起做协议回归。
2. **先测流畅度，再开放会话控制。** 同一手机和 USB 连接，分别测 DroidMirror 原生镜像、官方 scrcpy 和 Posse 分栏。三者设为长边 1280、30 fps 上限、8 Mbps，使用同一滚动页面连续测 30 秒。分别记录接收帧数、实际呈现帧数和帧间隔，拟定目标是 Posse 平均每秒呈现至少 27 个不同帧。再用点按立即变色的测试页，测从 Mac 收到按下到窗口首次呈现变色帧的耗时，目标 p95 ≤150 ms，用可识别帧或高速摄影核对。检查另一栏的终端响应，以及关闭分栏后的进程、连接数与 `phys_footprint`。开发版默认画质的真机读数见页首；三客户端同参数和触控延迟对照尚待测量。
3. **完成首版替代验收。** 在没有 DroidMirror Mac App、其 MCP 程序和手机 Helper 的独立测试环境，只配置 Posse 的 MCP，使用独立来源的 ADB 和固定校验值的 scrcpy-server。用 USB 接手机，从当前终端绑定，让 agent 找到测试页的输入框并输入中文，在分栏观察变化，用户收回后立即拖动。检查两个会话选机、待执行的旧指令失效、断线重连和关闭分栏后的资源回收。首版交付到此可独立运行。
4. **其余能力逐项补齐。** 先做面向开发的安装/启动应用、文件传输、日志、崩溃与录制，再对齐无线、音频、独立应用窗口、Finder、剪贴板及链接接力等桌面能力。以本机的 37 项工具和桌面功能分别验收。首版、开发工具对齐、整套 App 对齐分别记录完成情况。
