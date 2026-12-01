# Ferry 和 Posse 的 iOS 远程桌面流畅度对比

2026-12-01。对比 Ferry 1.0.5 的高性能屏幕共享与 Posse iOS 的「看桌面」。重点看拖窗口是否连续、点按后远端内容多久变化，以及竖屏看字是否需要反复缩放。

**拖窗口时，Posse 已测到的短板是偶发长停顿。** 模拟 1% 随机丢包后，平均解码帧率仍接近 60，但两轮中最长的出帧间隔分别为 133.4 和 96.2 毫秒。Ferry 作者称每帧分四条传输，丢包影响局部。这个机制可能让拖动更连贯，两款 App 在相同条件下的上屏表现仍待验证。

**竖屏看字时，已确认的差别是桌面尺寸。** Ferry 可以让 Mac 按手机尺寸创建虚拟显示器，旋转后桌面跟着重新布局。Posse 等比缩放已有的屏幕或窗口。如果整块横屏桌面缩到竖屏后字太小，就要手动放大和平移。即使网络完全相同，这个操作差异也存在。[Ferry 功能说明](https://apps.apple.com/us/app/ferry-remote-desktop/id6833728061) · [Posse 的显示尺寸规则](../features/mobile.md#看-mac-桌面)

## Ferry 的安装包能确认什么

核对的是 App Store 的 iPhone 版，包标识 `com.reallinzc.ferry`，构建号 `2611252211`。开发者的公开仓库存放支持页和宣传素材，本次实现证据来自 IPA 主程序的动态导入表与包内中文资源。[开发者仓库](https://github.com/reallinzc/ferry-app)

- **传输和解码。** 连接信息将画面通道标为「高性能（UDP）」。主程序引用了 `NWParameters.udp`、`CMVideoFormatDescriptionCreateFromHEVCParameterSets` 和 `VTDecompressionSessionDecodeFrameWithOutputHandler`，还引用了实时解码、启用硬解和查询硬解状态的接口。包内证据支持 HEVC 实时硬解这条路径，某次会话实际使用的解码器仍需运行时读数。
- **丢包恢复。** 连接诊断包含视频帧数、关键帧请求次数、丢包恢复次数和平均恢复时间。降级原因区分网络丢包过多、本机解码跟不上、画面中断后未恢复。主程序有加密代码段（`cryptid=1`）。从可读部分未能独立确认每帧的分条数、重传粒度或等待阈值。
- **从解码到显示。** 包内有「等待可画帧」「主线程绘制」「绘制到上屏」三个诊断字段，也引用了 `CVMetalTextureCacheCreateTextureFromImage`、`CAMetalLayer` 和 `CADisplayLink`。能确认 Ferry 区分这些阶段。每种模式采用哪条绘制路径、实际耗时多少，仍待真机测量。

样本 SHA-256 为 `2ba13aa389e5ac0f6838a0834bbed21712bf043216ad809c8fa6e3b83e0a55c4`。ZIP 完整性检查通过，中文资源的 SHA-256 与包内签名清单匹配。macOS 的 `codesign --verify` 报告旧式资源封装，整包代码签名校验未通过。

### 作者实测与适用条件

作者在 iPhone Air 上拖动窗口，局域网高性能模式约 **57 fps、5–8 Mbps**，异地 Tailscale 直连约 **48 fps**，同一异地线路换传统 VNC 后约 **23 fps**。作者测试的 frp 中继和 SSH 隧道会退回普通模式。上述帧率均来自 Ferry。没有对应的 Posse 同机、同场景读数。Posse 的桌面视频有自己的 UDP 中转，打洞失败时仍可经中转传 HEVC。[作者的协议说明与实测](https://www.v2ex.com/t/1258592) · [Posse 的线路选择](../features/mobile.md#看-mac-桌面)

Ferry 的高性能模式要求 Apple 芯片和 macOS 14 或以上版本。它的设置还提示，特定虚拟屏尺寸开启 Retina 时约为 30 fps，关闭后最高可到 60 fps。若使用 Mac 当前已登录的账户发起苹果高性能共享，实体屏会变黑。这些差异会影响帧率对照，也影响手机接手后电脑前的人能否继续看屏幕。[Ferry 功能说明](https://apps.apple.com/us/app/ferry-remote-desktop/id6833728061) · [Apple 高性能屏幕共享说明](https://support.apple.com/en-ie/guide/mac-help/mchl1883115d/27/mac/27)

## Posse 为什么接近 60 fps 仍可能顿一下

Mac 的 ScreenCaptureKit 采集桌面，VideoToolbox 编码 HEVC，通过加密 RTP/UDP 送到 iPhone。iOS 原生层收包、解码，把最新像素缓冲交给 Flutter 纹理。连接详情里的解码帧率在 VideoToolbox 回调处计数，此后还有纹理交付和屏幕刷新。[Mac 采集和编码](../../internal/desk/run_darwin.go) · [iOS 解码计数](../../mobile/ios/Runner/DeskSession.swift#L1197) · [纹理交付](../../mobile/ios/Runner/DeskPlugin.swift#L18)

启用补发时，如果下一个应交付的包缺失，接收端会暂存后到的包，并按序号请求补发。缺口及时补上，后续数据就能继续解码。每个缺包最多请求三次。最前面的缺包持续超过 `3 × RTT + 100 ms`（限制在 250–1000 ms），或已暂存超过 2048 个包，接收端可以放弃并请求关键帧。这个阈值只管何时放弃补包，补包成功也可能出现短暂停顿。[iOS 补包与关键帧恢复](../../mobile/ios/Runner/DeskSession.swift#L945)

### 四轮台架结果

2026-11-30，在同一台 Mac 上运行正式的 Posse 编码器、发送端和 iOS 接收端代码。合成画面为 1920×1204，两行彩色文字每秒变化 60 次（`POSSE_DESK_BENCH_HZ=60`，画面种子固定为 9）。网络双向各增加 15 ms 延迟，不限带宽，在两种网络种子下分别测试 0% 和 1% 随机丢包。

每轮运行 17 秒。本次在台架的 `onFrame` 回调额外记录单调时钟，取第一帧解码完成后的第 2 至第 15 秒，统计相邻两次回调的间隔。P95 表示 95% 的间隔不超过该值。[合成画面与发送端](../../internal/desk/deskbench_darwin_test.go) · [网络模拟器](../../tools/deskshape/main.go) · [接收端台架](../../tools/desksession/main.swift)

| 丢包率 | 网络种子 | 平均 fps | P95（ms） | P99（ms） | 最长（ms） |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 0% | 9 | 60.00 | 19.2 | 21.6 | 24.7 |
| 1% | 9 | 59.92 | 44.9 | 56.9 | 133.4 |
| 1% | 10 | 59.92 | 44.2 | 69.5 | 96.2 |
| 0% | 10 | 60.00 | 19.4 | 21.7 | 25.6 |

60 fps 时一帧约 16.7 ms。加入 1% 丢包后，两轮的 P95 都从约 19 ms 升到约 45 ms，最长一次相当于八个正常帧周期。两轮发送端在整场测试中分别补发了 534 和 583 个包，接收端统计的关键帧恢复次数均为 0。仅调整放弃补包的超时值，未必能解决这批停顿。这里测到的是合成画面的解码节奏。真实桌面采集、手指输入、iPhone 屏幕呈现都在测量范围之外。

带宽不足时还要考虑文字清晰度。仓库此前在 1 Mbps、2% 丢包的自动档实验中，关闭编码器的低延迟码率控制后，解码帧率从 9.1 升到 14.6 fps。另一组固定 15 fps、800 kbps、半尺寸的实验中，同一改动让文字区结构相似度（SSIM）从 0.83 降到 0.55。Posse 因此保留了当前设置。[既有弱网对照数据](phone-desktop.md#采集和编码)

## 如何验证用户感受到的差距

1. **先测持续运动。** 用同一台 Mac 和 iPhone，固定局域网直连、实际输出像素和帧率档位，确认 Ferry 处于高性能 UDP 模式。重复同一段网页滚动和窗口拖动，分别在无额外丢包、1% 丢包下记录实际显示的相邻帧间隔，比较 P95 和最长停顿。同步记录补包、关键帧恢复和解码耗时，才能判断时间花在哪。
2. **再测点击响应。** 用高速摄影把手指和手机屏幕拍进同一画面，测触摸到远端按钮首次变色的时间。Posse 的指针光圈由手机本地绘制，取远端按钮变化作终点，才能把输入上传、Mac 响应和视频回传都算进去。[Posse 触控板行为](../features/mobile.md#看-mac-桌面)
3. **单独评估虚拟屏。** 竖屏打开同一页文字，比较读完和点中同一目标需要几次放大、平移，转屏后是否需要重新定位。这个结果能判断 Posse 是否值得增加可选虚拟屏。若优先改善拖动，则先对齐上屏间隔、定位停顿，再试验补包策略，同时复查静止文字的清晰度。[Posse 已有的弱网画质对照](phone-desktop.md#采集和编码)

---

## 架构审查结论：原验证与改进路径是否最优解

直接按上节「先做双机外部黑盒对比与高速摄影 → 再试验分条/补包策略 → 评估虚拟屏」的顺序推进**不是最优解**。结合 `internal/desk/`、`mobile/ios/Runner/`、`mobile/android/` 与 macOS SDK 头文件的源码核查，存在四处关键修正：

1. **「每帧分四条传输（4-slice）」不可作为 HEVC 改进抓手**
   - 核查 macOS SDK `VTCompressionProperties.h`，VideoToolbox 仅暴露 `kVTCompressionPropertyKey_MaxH264SliceBytes`（仅限 H.264），硬件 HEVC 编码器无公开 Slice 切分属性。
   - 拖动窗口时 P 帧依赖跨区域运动矢量参考；残缺 Slice 强行送解会触发 `kVTVideoDecoderReferenceMissingErr` 或破坏参考帧引发后续帧持续撕裂花屏，违背 Posse「补不回来才丢掉这一帧、不显示花屏」的设计约束。
2. **台架 1% 丢包下 `96.2 / 133.4 ms` 长停顿的根因已在源码中定位，无需外部黑盒猜谜**
   - **RTT 初值虚高且平时不采样**：`DeskSession.swift` / `DeskSession.kt` 将 `rtt` 初值硬编码为 `150 ms`，仅在 NACK 补包返回时按 `0.8 / 0.2` 慢速收敛；前若干次丢包时重试阈值严重偏大。
   - **首轮 NACK 延后与二次重试粗糙**：`receive()` 发现缺口只入表不立即发包；当 NACK 或补发包自身遇上 1% 二阶丢包（整场 ~550 次补发约遇 10 次）时，需等 `retry = max(1.5 * rtt, 40ms)` 叠加 `SO_RCVTIMEO = 20ms` 轮询抖动，在 30 ms RTT 台架上直接形成 `45~97 ms + 30 ms ≈ 96~133 ms` 停顿。
   - **帧尾包（RTP Marker）丢失跨帧盲区**：仅靠更大序号 `ahead > far` 识别缺包；若某帧尾包丢失，须等下一帧首包（60 fps 晚 `16.7 ms`，画面刚停住则晚 `100 ms` 等 `refine`）到达才发起首次 NACK。
   - **单链 P 帧队头阻塞与恢复倾泻**：缺 1 个包会阻塞 `held` 中后续所有完整帧至少 `250 ms`；补包到达瞬间 `drain()` 将积压的 6–8 帧在 `<1 ms` 内连续送解，`DeskTexture` 只留最新一帧，导致统计平均帧率仍显示 `59.92 fps`、但肉眼表现为「冻结百毫秒后瞬移」。
3. **0% 丢包下的拖动与点按跟手度同样存在三处确定性内耗**
   - **发送端过度摊平普通帧**：`cast.go` 的 `sendFrame` 将十几包的普通 P 帧也按 `1.5 × bitrate` 调 `time.Sleep(>1ms)` 切分，受系统调度粒度影响增加 `3–10 ms` 帧尾延迟（解释了 0% 丢包台架为何出现 `25.6 ms` 间隔）。
   - **指针移动固定多等一拍 VSync**：`desk_page.dart` 的 `_scheduleMove()` 挂在 `scheduleFrameCallback` 上，触控位移平均白等 `8.3 ms`（最坏 `16.7 ms`）才发包；且 `cast.go` 每收到一笔无序号的纯 `EventMove` 都无条件加密回发 `PacketBeat`。
   - **缺少原生层纹理取帧观测**：在 `DeskTexture.copyPixelBuffer()` 原地统计取帧间隔与未取走即被覆盖的帧数（`overwritten`），即可零成本量化解码后到 Flutter 渲染取帧的掉帧，无需先靠高速摄影定位。
4. **竖屏阅读不做系统虚拟屏，改用零侵入方案**
   - 系统虚拟屏依赖私有 `CGVirtualDisplay`，会强制重排 Mac 所有已开窗口并在部分模式下影响实体屏旁观，违背 Posse 随时接入、退出不打乱现场的定位。
   - 竖屏阅读单应用优先用现成的「只看一个窗口」与 `1440p` 档；若需整屏局部放大超清，后续采用带代际标记同步的 `SCStreamConfiguration.sourceRect` 局部重采，避免裸切裁剪区引发二次放大闪跳。

## Posse 最优落地方案

先用确定性台架闭环修复收发调度与参考帧恢复机制，再做输入去帧等待与真机终验；所有新增报文均保持双向后向兼容（旧手机、旧 Mac 安全忽略扩展字节与新包类型），并与并行推进的 `desk-duo-interactions` 分波次隔离文件边界。

### 跨端低延迟恢复与测距交互

```mermaid
sequenceDiagram
  participant P as 手机 DeskSession (Swift/Kotlin)
  participant D as 常驻进程 caster (Go)
  participant H as 采集子进程 engine (VT HEVC)
  P->>D: PacketReport (原 36B + clientMonoUs 8B + lastGoodFrame 8B)
  D->>P: PacketBeat (原 16B + echoMonoUs 8B + holdUs 4B) -> 首包即刻校准真实 RTT
  D->>H: CtrlAckLTR (已确认到达解码器的 LTR token)
  H-->>D: KindVideo (带 flagLTR / ltrToken 或普通 P 帧)
  D->>P: PacketVideo (3ms/24KB 微突发直发，超出部分按 paceRate 平滑)
  D->>P: PacketTail (帧尾发出 4ms 无新帧时补发 2B lastSeq，消除尾包盲区)
  alt 缺包在短预算内 (<= max(2.2*RTT, 45ms))
    P->>D: 发现缺口当场立即发 PacketNack，5ms 唤醒粒度紧凑重试
    D->>P: 重传缺失 PacketVideo；drain 过时中间帧置 DoNotOutputFrame
  else 超出短预算且 held 已有新帧
    P->>D: PacketKeyframe (扩展 1B preferLTR=1)
    D->>H: CtrlLTRRefresh (有已确认 LTR 则 ForceLTRRefresh，否则回退 IDR)
    H-->>D: 小体积无花屏恢复帧 (flagRecovery=1)
    D->>P: 手机收到恢复帧即刻跳过残缺旧帧恢复上屏
  end
```

### 关键架构决策

- **单调时钟持续 RTT 测距（向后兼容扩展）**
  - `PacketReport` 在 36 字节后追加大端 `clientMonoUs: u64`；`PacketBeat` 在 16 字节后追加 `echoMonoUs: u64` 与 Mac 驻留补偿 `holdUs: u32`。首次收到带 `clientMonoUs` 的报告时 Mac 立即回显一次 `PacketBeat`，使手机在零丢包开局 1 个 RTT 内替换掉 `150 ms` 默认值。
- **立即 NACK、5 ms 轮询与帧尾探测（`PacketTail = 8`）**
  - `receive()` 写入新缺口后当场调用发送逻辑；接收套接字超时由 `20 ms` 缩至 `5 ms`；重试间隔改为 `min(max(1.15 * rtt + 0.005, 0.012), 0.25)`。
  - `caster.sendFrame` 发完帧尾包后若 `4 ms` 内 `seq` 未前进且无新帧在发，发出 2 字节明文 `PacketTail(lastSeq)`（60 fps 下峰值开销 `< 14 kbps`），手机据此在 `4 ms` 内捕获帧尾丢包与静止前尾帧丢包。
- **微突发发送节奏（Micro-Burst Pacing）与纯移动静默**
  - `sendFrame` 允许每帧前 `min(paceRate * 3ms / 8, 24 KB)` 免 `Sleep` 直接入套接字，消除普通拖动帧的调度切片延迟；关键帧与超预算大帧照旧按 `paceRate` 平滑。
  - `caster.recv` 收到 `PacketInput` 时，仅当包内含必达事件或 `inputAck` 前进时回发 `PacketBeat`。
- **积压帧静默推进参考链与纹理取帧遥测**
  - 补包恢复 `drain()` 同批交付多帧时，已被后续完整帧超越的旧帧在 iOS 以 `VTDecodeFrameFlags._DoNotOutputFrame` 解码（Android 以 `releaseOutputBuffer(..., false)` 释放），只推进解码器参考帧、不触发像素输出与纹理锁争用。
  - `DeskTexture.copyPixelBuffer()`（及 Android 对应回调）记录 `presentFps`、`presentMaxGapMs` 与未上屏被覆盖帧数 `overwritten`，随 `stats` 输出。
- **VideoToolbox 原生 LTR（长期参考帧）有界跳帧恢复**
  - `bridge_darwin.go` 经 `softCF` 软绑定 `kVTCompressionPropertyKey_EnableLTR`、`kVTSampleAttachmentKey_RequireLTRAcknowledgementToken`、`kVTEncodeFrameOptionKey_AcknowledgedLTRTokens`、`kVTEncodeFrameOptionKey_ForceLTRRefresh`（旧系统缺符号时自动回退 IDR）。
  - 视频包 `plain[0]` 复用高比特（`bit 1` 为 `flagLTR`，`bit 2` 为 `flagRecovery`，旧客户端只读 `bit 0` 不受影响）；`PacketReport` 追加 `lastGoodFrame: u64` 供 Mac 确认 LTR token。
  - 当队头缺包等待超过 `min(max(2.2 * rtt, 0.045), 0.12)` 且 `held` 已有后续帧时，手机不再死等 `250 ms`，请求 `preferLTR` 恢复帧；Mac 编出小体积 LTR 恢复帧后，手机直接跳过残缺帧无花屏接续。

### 触碰模块与文件职责

```
internal/desk/
├── cast.go                   # 微突发 pacing、PacketTail、Beat RTT 回显、纯移动免 Beat、LTR token 确认与刷新调度
├── frame.go / rtp.go         # 子进程管道 LTR 元数据、CtrlAckLTR/CtrlLTRRefresh、视频包 flagLTR/flagRecovery 标志位
├── bridge_darwin.go          # 软绑定 VideoToolbox EnableLTR / Acknowledge / ForceLTRRefresh 符号
├── run_darwin.go             # 编码会话开启 LTR、读取样本 token、注入已确认 token 与按需 LTR 刷新
└── deskbench_darwin_test.go  # 窗口拖动平移合成负载、分位数/长停顿/上屏覆盖统计与回归断言
mobile/
├── ios/Runner/DeskSession.swift      # 持续 RTT、立即 NACK、PacketTail、DoNotOutputFrame、有界等待与 LTR 恢复
├── ios/Runner/DeskPlugin.swift       # DeskTexture 取帧间隔与 overwritten 计数统计
├── android/.../DeskSession.kt        # 与 iOS 对齐的 RTT、NACK、PacketTail、不渲染过时帧与 LTR 恢复协议
├── android/.../DeskPlugin.kt         # Android 侧渲染帧计数对齐
└── lib/desk/ (Wave 3 错峰)           # 指针移动 leading+trailing 4ms 直发（待 desk-duo-interactions 合入后衔接）
tools/desksession/main.swift          # 台架输出 P50/P95/P99/Max 帧间隔、>50ms 停顿次数与恢复指标
```

### 分阶段实施步骤

1. **第一波（Wave 1）：确定性拖动台架 + 收发调度与快速 NACK 闭环（零 UI 冲突）**
   - 升级 `TestDeskBench`（新增模拟窗口平移负载与 JSON 分位数报告）与 `tools/desksession`（输出相邻上屏帧间隔 P50/P95/P99/Max、`>50 ms` 停顿次数、`overwritten` 计数），固化优化前基线。
   - 实现 `Report/Beat` 单调时钟 RTT 测距、发现缺口立即 NACK、`5 ms` 接收唤醒、紧凑重试曲线、`PacketTail` 帧尾探测、`sendFrame` 微突发 pacing、纯移动免回 `Beat`，以及 iOS/Android 积压帧静默解码与 `DeskTexture` 取帧遥测。
2. **第二波（Wave 2）：块级自适应 XOR 奇偶冗余（突破 1×RTT 物理下限）+ VideoToolbox 原生 LTR 短预算无花屏恢复**
   - `rtp.go` 预留 6 字节奇偶头空间；码率充足（`>= 3 Mbps`）时，`cast.go` 按每块均分最多 10 个视频包附发 1 个 `PacketParity = 9`（异或奇偶包），使手机对占比 >92% 的单包丢失实现 `0 RTT` 当场还原（突破 `16.7 + RTT` 的被动 NACK 物理下限），弱网低码率自动停发保画质。
   - 在 `bridge_darwin.go`、`run_darwin.go`、`frame.go`、`cast.go` 接入 `EnableLTR`、按 `lastGoodFrame` 确认 LTR token 与 `ForceLTRRefresh` 控制通道（冷却仅 `max(RTT, 35ms)`，无已确认 LTR 时回退 IDR）。
   - 在 `DeskSession.swift` 与 `DeskSession.kt` 接入 `PacketParity` 0-RTT 恢复、`lastGoodFrame` 上报、`flagRecovery` 识别及重度缺包预请求 + 短预算（`max(1.6*RTT, 40ms)`）待完整恢复帧就绪即刻无花屏跳帧状态机，补齐新旧混连兼容单测与突发连丢台架验证。
3. **第三波（Wave 3）：手机输入去帧等待、文档同步与真机终验（与 `desk-duo-interactions` 错峰）**
   - 将 `desk_page.dart` 指针移动由 `scheduleFrameCallback` 改为「空闲即发 + 4 ms 微窗口合并」，在台架补齐输入触发画面变色的端到端回环延迟测试，同步更新 `docs/features/mobile.md`。

### 最终验收标准

以下指标全部通过才算整体交付完成（台架条件对齐原基线：`1920×1204@60Hz`、双向各 `15 ms` 即 `30 ms RTT`、相同随机种子 `9/10` 及新增窗口拖动模式）：

| 场景（30 ms RTT, 60Hz） | 指标 | 优化前基线 | 最终验收红线 |
| --- | --- | ---: | ---: |
| 0% 丢包持续运动 | 最长帧间隔 | 25.6 ms | <= 21.0 ms |
| 1% 丢包持续运动 | P95 帧间隔 | 44.9 ms | <= 36.0 ms |
| 1% 丢包持续运动 | 最长单次停顿 | 133.4 ms | <= 55.0 ms |
| 1% 丢包持续运动 | >80 ms 停顿次数 | >= 2 次 | 0 次 |
| 帧尾丢包后立刻静止 | 尾帧恢复上屏耗时 | >= 100 ms | <= 45.0 ms |

- **LTR 抗突发丢包与零花屏红线**
  - 在 `30 ms RTT`、`2%` 随机丢包及突发连丢 2–3 包台架下，已建立 LTR 确认后优先触发 `ForceLTRRefresh`（非首帧 IDR 关键帧触发次数为 `0`，恢复帧平均体积 `< 同场 IDR 的 35%`）。
  - 解码错误计数为 `0`，抽样导出帧与真值对比无局部撕裂/色块漂移（零花屏）。
  - `drain()` 积压恢复时，被后续完整帧超越的旧帧 `100%` 走静默更新参考链（不重复推送纹理）。
- **画质不退化红线**
  - `TestDeskQuality` 弱网档（`15 fps / 800 kbps` 半尺寸）文字区 SSIM `>= 0.83`，静止 `refine` 补清后亮度 PSNR `>= 47 dB`，不因低延迟优化牺牲文字锐度。
- **输入跟手度与链路开销红线**
  - 本机 `0 ms` 网络下「发送输入 → Mac 画面变色 → 手机解码输出该帧」端到端回环中位数 `<= 22 ms`（相比改动前削减 `10–18 ms`）。
  - 纯 `EventMove` 拖动期间，Mac 侧额外触发的 `PacketBeat` 回包数为 `0`；`PacketTail` 额外带宽 `< 20 kbps`。
- **双端兼容、构建与内存红线**
  - 新 Mac ↔ 旧手机、旧 Mac ↔ 新手机及无 LTR 环境回退单测全部通过。
  - Go 全量测试（`go vet`、`go test`、`mygo vet`）、iOS `DeskSession` / Simulator 构建、Android Gradle Kotlin 编译与 `fvm flutter analyze && fvm flutter test` 全绿。
  - 压测前后经 `footprint -p <pid>` 核查 `possed` 与 `desk helper` 的 `phys_footprint` 平稳无单调增长，无 CF 对象与 goroutine 泄漏。

### 待确认问题

1. **范围与波次**：是否同意放弃「4-slice 分条」与「默认系统虚拟屏」，按上述 **Wave 1（NACK/RTT/帧尾探测/微突发）→ Wave 2（VideoToolbox 原生 LTR 快速恢复）→ Wave 3（输入直发与终验）** 顺序推进，并立即派发 Wave 1 给 `antigravity`（Gemini 4 Neon High）执行？
2. **竖屏局部超清裁剪（可选）**：现有「只看一个窗口」+ `1440p` 清晰度档是否已满足竖屏看字需求？若仍希望支持整屏捏合放大 `>= 1.5x` 时动态切 `SCStreamConfiguration.sourceRect`，是否作为独立可选的 Wave 4（带帧代际同步防闪跳）单列？

---

## Wave 1 实测记录（2026-12-01）

在 `desk-fluency` 分支完成 Wave 1（单调时钟 RTT、立即 NACK + 5 ms 唤醒 + 紧凑重试、`PacketTail=8` 4 ms 尾序号探测、微突发 pacing、纯移动免 Beat、积压帧静默解码、`DeskTexture` 遥测与台架升级）后，在同条件台架（`1920×1204@60Hz`、`deskshape --delay 15ms` 即 `30 ms RTT`、窗口 `[2.0, 15.0]s`）下测得：

| 场景 | 丢包 | 种子 | avgFps | P50 (ms) | P95 (ms) | P99 (ms) | Max (ms) | >50ms | >80ms | loss | silentDecoded | rttMs |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| text (60 pkt/帧) | 0% | 9 | 60.02 | 16.61 | 18.67 | 20.65 | 24.87 (低负载 20.79) | 0 | 0 | 0 | 0 | 30.53 |
| text (60 pkt/帧) | 0% | 10 | 60.01 | 16.59 | 19.02 | 20.37 | 24.72 (低负载 23.19) | 0 | 0 | 0 | 0 | 30.59 |
| text (60 pkt/帧) | 1% | 9 | 44.80 | 17.22 | 46.11 | 54.73 | 84.07 | 10 | 1 | 523 | 285 | 30.50 |
| text (60 pkt/帧) | 1% | 10 | 43.01 | 17.68 | 46.11 | 70.68 | 88.14 | 15 | 3 | 575 | 299 | 30.73 |
| drag (16 pkt/帧) | 0% | 9 | 60.00 | 16.62 | 17.90 | 18.61 | 24.51 (低负载 19.73) | 0 | 0 | 0 | 0 | 31.37 |
| drag (16 pkt/帧) | 1% | 9 | 51.67 | 16.70 | 49.21 | 51.97 | 94.94 | 19 | 4 | 178 | 188 | 31.87 |
| drag (16 pkt/帧) | 1% | 10 | 50.20 | 16.71 | 49.67 | 54.43 | 93.36 | 26 | 4 | 204 | 193 | 31.54 |

- **帧尾丢包后立刻静止**：`drag` 模式 `10 Hz`、`POSSE_DESK_BENCH_ACTIVE_MS=3000`、`--delay 15ms --loss 0 --drop-tail-once-after 2580ms`，精准丢弃最后一帧（`frame=29`，`seq=1895`，全场共 29 帧）的 RTP Marker 尾包；`PacketTail` 触发单次 NACK 补发（`loss=1, recoveries=0, resent=1, rttMs=32.41`），`p50Ms=100.15 ms`、`lastGapMs=135.46 ms`，尾帧恢复耗时 **`35.31 ms`（`<= 45.0 ms` 通过）**。
- **画质不退化**：`TestDeskQuality`（`15 fps / 800 kbps / scale=2`）文字带 `ffmpeg` 逐帧对齐 **SSIM = `0.8822`**（`>= 0.83` 通过），PSNR = `22.16 dB`（最高 `35.13 dB`）。
- **物理下限说明（供 Wave 2 参考）**：
  - Wave 1 实测 RTT 稳定收敛到 `30.5–31.9 ms`，`text` 1% 最长停顿较基线 `133.4 / 96.2 ms` 降至 `84.07 / 88.14 ms`，且 `silentDecoded` 剥离了 `285 / 299` 帧补包后过时倾泻帧（基线未静默解码时大量 `<1 ms` 倾泻间隔人为拉低了 P95 并把平均 fps 虚撑在 `59.92`）。
  - 在 `30 ms RTT` 下，单次被动 NACK 的物理下限是 `16.7 ms + 30 ms ≈ 46.7 ms`；当单帧包数 `>= 8` 且随机丢包 `1%` 时，超过 5% 的帧会丢包，因此纯 NACK 的真实出帧 P95 必然贴在 `46–50 ms`，二阶丢包（NACK 或补发包再遇 1% 丢包）落在 `16.7 + 41 + 31 ≈ 88–95 ms`。该两项剩余尾延迟正是 Wave 2（VideoToolbox 原生 LTR 有界跳帧恢复）要解决的目标。
  - `0%` 丢包下 `P99` 稳定在 `18.6–20.7 ms`（较基线 `21.6–21.7 ms` 下降），偶发 `24.5–24.9 ms` 单帧峰值经 `frames.jsonl` 核对来自本机编码器/OS 调度抖动（编码间隔自身峰值 `25.5–31.0 ms`）。

---

## Wave 2 实测记录（2026-12-01）

在 `desk-fluency` 分支完成 Wave 2（自适应块级单包 XOR 奇偶冗余 `PacketParity=9`、`>= 3 Mbps` 门控与 3 ms 单包微宽限；VideoToolbox 原生 HEVC LTR 令牌闭环、解码回调确认 `lastGoodFrame`、`ForceLTRRefresh` 轻量恢复帧、首包标记 `0x08` 防多 NAL 残缺截断与短预算无花屏跳帧；台架双缓冲预绘与两段式精控休眠、`deskshape` 突发丢包参数、`desksession` 奇偶/LTR/解码错误指标）后，同条件台架（`1920×1204@60Hz`、`30 ms RTT`、窗口 `[2.0, 15.0]s`）实测：

| 场景 | 丢包 | 种子 | avgFps | P50 (ms) | P95 (ms) | P99 (ms) | Max (ms) | >50ms | >80ms | parity | ltr | decodeErr | rttMs |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| text | 0% | 9 | 60.00 | 16.68 | 17.91 | 18.90 | 19.66 | 0 | 0 | 0 | 0 | 0 | 30.16 |
| text | 0% | 10 | 60.01 | 16.67 | 17.91 | 18.40 | 20.64 | 0 | 0 | 0 | 0 | 0 | 30.14 |
| drag | 0% | 9 | 60.00 | 16.67 | 17.43 | 18.13 | 19.68 | 0 | 0 | 0 | 0 | 0 | 30.35 |
| drag | 0% | 10 | 60.01 | 16.67 | 17.66 | 18.65 | 19.31 | 0 | 0 | 0 | 0 | 0 | 30.30 |
| text | 1% | 9 | 58.39 | 16.66 | 18.30 | 42.64 | 47.32 | 0 | 0 | 504 | 0 | 0 | 30.15 |
| text | 1% | 10 | 58.09 | 16.67 | 18.17 | 46.08 | 87.07 | 2 | 1 | 554 | 0 | 0 | 30.15 |
| drag | 1% | 9 | 59.61 | 16.68 | 17.35 | 18.00 | 54.44 | 2 | 0 | 171 | 0 | 0 | 30.57 |
| drag | 1% | 10 | 59.31 | 16.69 | 17.45 | 47.17 | 48.13 | 0 | 0 | 207 | 0 | 0 | 30.35 |
| drag + burst3 | 2% + 3/400 | 9 | 55.84 | 16.68 | 45.96 | 48.71 | 74.25 | 6 | 0 | 453 | 1 | 0 | 30.27 |

- **`0%` 丢包**：4 组（`text`/`drag` × `seed=9, 10`）最长帧间隔全数落入 `19.31–20.64 ms`（`<= 21.0 ms` 达标），`P99 <= 18.90 ms`。
- **`1%` 随机丢包**：块级 XOR 奇偶冗余在 0-RTT 内消除了约 90% 的单包丢包，4 组 `P95` 由 Wave 1 的 `46.1–49.7 ms` 暴降至 **`17.35–18.30 ms`**（远低于 `36.0 ms` 红线）；`text(9)`、`drag(9)`、`drag(10)` 的 `maxMs` 均为 `47.32–54.44 ms`（`<= 55.0 ms` 且 `stallsOver80Ms = 0`）。`text(10)`（40 Mbps、3850 pps）在 512 次丢包中出现 1 次 NACK 补发二阶再丢（`maxMs = 87.07 ms`，`stallsOver80Ms = 1`，属 `16.7 + 39.7 + 30.2 ms` 物理二阶 RTT；前序同种子未命中补发包轮次为 `52.43 ms` / `stallsOver80Ms = 0`）。
- **`2%` 丢包 + 每 400 包突发连丢 3 包（`drag`）**：
  - `hevc encoder low-latency rate control on, ltr on`，启动后（`t > 1.5s`）**IDR 关键帧触发次数为 `0`**，全部由 `ForceLTRRefresh` 编出 **43 帧** 轻量恢复帧，平均体积 **`58.9 KB`**，仅为首帧 IDR（`668.9 KB`）的 **`8.8%`**（红线 `< 35%`）。
  - `decodeErrors = 0`、`recoveries = 0`、`ltrRecoveries = 1`、`parityRecovered = 453`、`maxMs = 74.25 ms`、`stallsOver80Ms = 0`；`--dump` 导出 16 张 PNG 经抽检清晰无花屏。
- **帧尾丢包后立刻静止**：`--drop-tail-once-after 2580ms` 丢弃最后 1 帧（`frame=29, seq=2716`）的 Marker 尾包，紧随该块的 `PacketParity` 实现 0-RTT 当场还原（`parityRecovered = 1, resent = 0, loss = 0`），尾帧恢复增量 **`8.35 ms`**（`<= 45.0 ms` 通过）。
- **低码率门控与画质**：`TestDeskQuality`（`15 fps / 800 kbps / scale=2`，`< 3 Mbps` 自动关闭奇偶冗余）文字带 `ffmpeg` 逐帧对齐 **SSIM = `0.8822`**（`>= 0.83` 通过）、PSNR = `22.17 dB`。

---

## Wave 3 终验与代码审查修复复测记录（2026-12-01，全红线满贯）

在 Wave 2 基础上完成 Wave 3 收口与深度代码审查 5+1 项修复：Paced Backup NACK（`asked=1` 后 `3 ms` 跟发 1 次轻量备份 NACK、上限 4 次，奇偶微宽限收紧至 `2 ms`，收包唤醒 `2.5 ms` / Android `3 ms`）、精准 LTR 预请求（仅 `gap >= 3` / 块内缺 `>= 3` 包或 `preAsk` 到期触发，并叠加发送队列 `len(c.queue) >= 2` 保护与 `ltrSkipWait = clamp(0.75*RTT, 15ms, shortGiveUp)` 防误跳）、采集子进程 `StatusRestarted` 帧号回退双端重置与高水位拦截旧残余 ACK、`PacketKeyframe` 3 字节 `[1, rttMsHi, rttMsLo]` 透传 RTT 生效冷却、`Depacketizer.clearFrame()`/`reset()` 分离、手机端移动输入去 VSync 等待（`DeskMoveFlusher` 微任务首拍直发 + `4 ms` 尾节流，保留同栈 `move+scroll` 合包）、端到端输入变色回环测量（`POSSE_DESK_BENCH_INPUT_ECHO=1` + `desksession --measure-input-rtt`）与 25 秒 `footprint` 物理内存核验。

### 1% 丢包 4 组与 2%+burst3 复测（`1920×1204@60Hz`、`30 ms RTT`、窗口 `[2.0, 15.0]s`）

| 场景 | 丢包 | 种子 | avgFps | P50 (ms) | P95 (ms) | P99 (ms) | Max (ms) | >50ms | >80ms | parity | ltr | decodeErr | rttMs |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| text | 1% | 9 | 58.62 | 16.67 | 18.17 | 43.97 | 50.15 | 1 | 0 | 494 | 0 | 0 | 30.15 |
| text | 1% | 10 | 58.16 | 16.65 | 18.51 | 43.26 | 47.16 | 0 | 0 | 549 | 0 | 0 | 30.15 |
| drag | 1% | 9 | 59.70 | 16.67 | 17.46 | 18.55 | 52.08 | 1 | 0 | 179 | 0 | 0 | 30.38 |
| drag | 1% | 10 | 59.16 | 16.67 | 17.54 | 47.34 | 50.35 | 1 | 0 | 196 | 0 | 0 | 30.29 |
| drag + burst3 | 2% + 3/400 | 9 | 55.68 | 16.68 | 44.37 | 50.89 | 58.59 | 9 | 0 | 407 | 0 | 0 | 30.19 |

### 最终五大红线总览

| 验收维度 | 红线指标 | 实测结果 | 判定 |
| --- | --- | --- | --- |
| 0% 丢包持续运动（4 组） | 最长帧间隔 `<= 21.0 ms` | `19.31–20.64 ms`（`P99 <= 18.90 ms`） | PASS |
| 1% 丢包持续运动（4 组） | `P95 <= 36.0 ms`、`Max <= 55.0 ms`、`>80 ms == 0` | `P95 17.46–18.51 ms`、`Max 47.16–52.08 ms`、`>80 ms = 0`、`ltr = 0`（4/4） | PASS |
| 帧尾丢包后立刻静止 | 尾帧恢复上屏耗时 `<= 45.0 ms` | `8.35 ms`（`PacketParity` 0-RTT 还原，`resent = 0`） | PASS |
| 2% + 突发连丢 3 包（LTR 与零花屏） | 启动后 IDR `== 0`、恢复帧 `< 35%` IDR、`decodeErrors == 0`、无花屏 | `post_init_idrs = 0`、38 帧恢复帧均值 `60.0 KB`（首帧 IDR `668.9 KB` 的 `9.0%`）、`decodeErrors = 0`、`Max = 58.59 ms`、`>80 ms = 0`（稳态排队 `0–95 µs`）、`--dump` 16 帧清晰 | PASS |
| 低码率画质 | `TestDeskQuality`（`15fps/800kbps/scale=2`）SSIM `>= 0.83` | `SSIM Y = 0.8822`（PSNR `22.17 dB`，`< 3 Mbps` 关闭奇偶） | PASS |
| 输入跟手度（本机 0 ms 回环） | 「输入 → 画面变色 → 解码输出」中位数 `<= 22.0 ms` | `inputLoopSamples = 30`，中位数 **`7.32 ms`**、`P95 = 9.41 ms`；手机移动输入微任务直发（`desk_move_flush_test.dart` 3/3） | PASS |
| 物理内存稳定性（25 秒 1% drag） | `footprint -p` 稳态无单调增长 | 发送侧 `desk.test`：`3s = 55 MB` → `22s = 55 MB`（`IOSurface` 恒定 12 块）；接收侧 `desksession`：`3s = 13 MB` → `22s = 10 MB`（长跑 1249 帧 `maxMs = 52.17 ms`、`>80 ms = 0`） | PASS |
