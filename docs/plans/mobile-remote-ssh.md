# 手机端通过主 Mac 接入 SSH 远程机方案

在 Posse 手机端（iOS / Android）提供通过已配对主 Mac 发现并一键接入 SSH 远程机的入口：主 Mac 常驻进程用本机 `/usr/bin/ssh` 协助完成一次性建连与凭据签发，手机保存为独立节点后直接连远端（局域网 / Tailscale / 内置 `tsquic://` / 自建外网中转 QUIC），主 Mac 离线后不受影响。

## 目标与范围

- **核心体验**：手机连着主 Mac 时，首页电脑列表面板（`_ComputerSheet`）自动展示主 Mac `$POSSE_HOME/hosts.json` 中的 SSH 远程机（与手机本地已配对节点自动去重），点一下即可完成配对并直连切入，零手机包体积增长、零新增原生钥匙串/FFI 插件。
- **一期最小可行范围（MVP）**：
  - 主 Mac 只读暴露已有 `hosts.json` 清单及经传输指纹校验的远端公钥映射；
  - 主 Mac 常驻进程按需发起一次性 SSH 引导（仅拉起已安装节点，不做隐式热升级与自动推送安装），将密码/口令/首次主机指纹确认/安全密钥触摸提示透传到手机交互；
  - 远端签发带 TTL 的独立配对票据并预签发 QUIC/中转路由（含 `WaitAck` 确认），手机首次即可经外网中转或 Tailscale 直连；
  - 手机端支持按公钥去重、纯中转占位展示、原位「刷新连接信息」以及连接升级/切网不断配对作业。
- **二期规划（不在一期阻塞）**：
  - 手机端新增/编辑/删除主 Mac `hosts.json` 条目（须补齐跨进程编辑与桌面 `isHostUpgrading` 协调）；
  - 手机端触发主 Mac 自动推送安装无头服务端（须在 `remote.Options` 新增 `ConfirmInstall` 回调复用单条 SSH master）；
  - 外网中转一键下发（须补齐 `deskrelay` 无鉴权中转编码格式、确定性无碰撞主机名派生与 `CheckRelay` 预检）；
  - 手机端独立纯 Go SSH 隧道直连（覆盖仅开放 22 端口、既无局域网也无 Tailscale/中转的隔离机）。

## 关键决策

### 1. 解除包循环依赖（前置）
- `internal/remote` 仅因读取 `daemon.Version` 而导入 `internal/daemon`，直接从 `daemon` 调用 `remote` 会构成 Go 编译期循环依赖。
- 将 `Version` 抽离至无依赖叶包（如 `internal/buildinfo`），`daemon.Version` 保留别名兼容现有调用方，移除 `internal/remote` 对 `internal/daemon` 的依赖。

### 2. 远端独立配对票据与预签发 QUIC/中转（`"mobile.pair.quic.v1"`）
- **独立票据（Dedicated Pairing Ticket）**：绝不复用桌面二维码的单一 `pending` 槽，避免 `rotate` 泄漏 16 个中转会话上限、多手机并发拿同 token 互踢、废弃 pending 重启僵尸占坑以及作废桌面静态二维码。
  - `mobile.Device` 新增 `Dedicated bool` 与 `ExpiresAt time.Time`（10 分钟 TTL）；
  - `mobile.pair` 支持 `dedicated: true` 与 `includeQuic: true`：每次创建全新独立 `Device`，未认领 ticket 设上限（8 条），新建与后台每分钟定时清扫过期/超限条目并同步 `s.dropRelays`；
  - `auth()` 首次认证成功时清零 `Dedicated`/`ExpiresAt` 转为正式设备；`relayDevices()` 与 `Server.Start()` 纳入未过期 ticket；同步修复既有 `pending(true)` 换码未调用 `dropRelays` 的隐患。
- **同步中转就绪确认与首连快速重发**：
  - `mquic.RelayConn` 增加 `WaitAck(ctx)`（配对入口设 2 秒总限，前 2 秒每 250ms 补发登记包、配置密钥时发 `SignedRegister`，收到 `IsAck(RoleMac)` 返回就绪，收到 `IsDenied` 立刻报错）；远端 `PairWithOptions(IncludeQuic: true)` 返回前最多等 2 秒确认中转会话就绪，失败返回 `relayError`；
  - 手机侧 `mquic.Dial` 在 `waitAck`（1.5 秒）内改为每 300ms 补发 `RolePhone` 登记包，对抗单次 UDP 丢包。
- **纯公网/仅中转节点与降级语义**：
  - 当 `IncludeQuic: true` 且无局域网/Tailscale 地址、但中转已 `WaitAck` 就绪（或内置 `tsHost` 就绪）时，`PairWithOptions` 不再报 `no LAN or Tailscale address found`，改返回虚拟占位主地址 `posse://relay`（RPC 顶层 `endpoints` 省略，配对码内 `endpoints` 为 `["posse://relay"]`，中转地址与 `relayToken` 走独立 `quic` 字段）；
  - 若 UDP 配置端口监听失败但存在可用 WebSocket `Endpoint`（LAN/TS），`IncludeQuic` 仍尝试内置 Tailscale/中转并可降级返回 `quicError`；
  - 远端 `daemon.info` 的 `Features` 新增 `"mobile.pair.quic.v1"`；主 Mac 探测到老版远端缺失该特性时，固定以 `rotate: false` 调旧 `mobile.pair`（不破坏远端桌面二维码）并标记 `legacyPair: true`。
- **远端交接持锁门禁**：
  - 远端 `mobile.pair`、`mobile.rm`、`relay.set`、`relay.clear` 增加 `possed.lock` 就绪检查，未就绪时返回 `rpc.CodeRestarting`，防止刚 `daemon.handoff` 后撞监听端口或并行写 `mobile.json`；主 Mac 遇到 `CodeRestarting` 按 250ms 退避重试（共享 8s deadline）。

### 3. 主 Mac 常驻进程托管短作业与环境边界（`posse.remote.v1`）
- **托管短作业替代硬绑单条连接**：
  - 手机 WS→QUIC 或中转打洞升级时 `closeWhenIdle()` 最多只等流式 `_subs` 10 秒，硬绑单连接会强杀正在输密码的 SSH 进程。
  - 在主 Mac `daemon` 维护 `remotePairs` 作业管理器（单主机互斥、全局并发上限 2）：`posse.remote.pair` 返回 `jobId` 并流式推送进度与交互提示，断线保留 20 秒宽限期供新连接调用 `posse.remote.attach(jobId)` 续订；显式 `posse.remote.cancel(jobId)` 或超时立即取消并 kill SSH 进程组。
  - `posse.remote.pair` 不登记 `beginWorkspaceOperation`（不阻塞主 Mac 交接）；主 Mac `daemon.Run` 退出链路在 `d.mobile.Close()` 之前调用 `d.remotePairs.Close()` 尝试向活跃流排入 `restarting`、取消全部 `ctx` 并最多等待 `wg.Wait()` 3 秒（超时记日志后继续关闭），随后关闭 `d.mobile`。
- **SSH 环境补救与禁止隐式热升级**：
  - `remote.Options` 新增 `DisableAutoUpgrade bool` 与可选 `Env []string`，配对路径固定传 `Start: true, AutoInstall: false, DisableAutoUpgrade: true`，绝不触发 `maybeUpgradeHeadless()` 踢掉桌面窗口控制权；未安装时向手机返回明确提示引导在主 Mac 安装。
  - 建连前检查 `SSH_AUTH_SOCK` 存活，缺失或僵死时在 macOS 通过 `/bin/launchctl getenv SSH_AUTH_SOCK`（1s 超时）动态补齐 Aqua 会话 socket；若 `PATH` 缺少 `/opt/homebrew/bin`、`/usr/local/bin` 则追加到尾部兼容 `ProxyCommand`。
  - 无交互认证阶段设明确超时（20s），超时且未收到 askpass 提示时向手机返回可诊断提示（主 Mac 锁屏 / 第三方密钥代理待解锁）。
- **三态认证交互与安全脱敏**：
  - `prompt` 帧携带 `jobId`、`promptId`、`kind`（`secret` / `confirm` / `notify`）与 `text`；`askpass` 的 `requestCtx` 结束时自动下发 `promptDismiss{jobId, promptId}` 及时关闭硬件安全密钥触摸提示；`posse.remote.authReply` 核对 `jobId` + `promptId` 一次性消费。
  - 主 Mac 经 SSH 转发 Unix socket 只调硬编码白名单（`daemon.info`、`mobile.pair`、`relay.status`、`tailscale.status`），不申请 `desktop.take`；透传 `tailscale.status` 时**强制剥离 `AuthURL`**，手机终态仅接收 `tailscaleState`/`tailscaleIp` 与 `relayConfigured`/`relayState` 摘要；凭据、配对码、密码与外部原始报错绝不进主 Mac 日志（主 Mac 仅持久化公钥映射 `host-mobile-keys.json`，目标机保存配对设备凭据，手机在配对成功后保存配对码和已验证路由），主 Mac 审计日志仅记录本地分类码、阶段与受控标识（`deviceID`、`hostID`、`instanceID`、动作、状态）。

### 4. 主机去重、传输指纹与手机端首连修复
- **防脏映射公钥缓存**：
  - 主 Mac 维护 `$POSSE_HOME/host-mobile-keys.json`（`0600`、临时文件原子替换 + 文件锁），每条记录存 `hostId`、`connHash = sha256(target, user, port, home, executable)`、`publicKey`、`updatedAt`（手机一键配对成功及桌面「手机」页签取码成功时写入）。
  - `posse.remote.list` 读取时实时核对 `hosts.json` 的 `connHash`：主机被编辑改目标或已删除时立即丢弃旧映射，防止错连旧机器。
- **手机端 `connectCode` 与 `_remember` 修复**：
  - `connectCode` 扩展接收 `initialQuicUrls`、`existingComputerId`（原位刷新用）及来源元信息 `sourceHostKey`/`sourceRemoteId`，将 `initialQuicUrls` 投入首连竞速（同步触发内置 `tsquic://` 派生）；
  - 修复 `_learnQuic` 早于 `_remember` 返回导致 `SavedComputer.quic` 丢盘的竞态：`_remember` 合并 `created.quicUrls` 后再落盘；
  - 过滤占位 `posse://relay` 不参与拨号，在 UI 副标题显示「经外网中转」；
  - 对首次新接入且含私有局域网地址的远程机保留有限重试窗口（15s，遇 `E2eeException`/`RpcException` 立即停），兼容 iOS 首次「本地网络」权限弹窗。
- **去重展示与原位刷新**：
  - `_ComputerSheet` 在主 Mac 宣告 `posse.remote.v1` 且存在未关联主机时，在「已配对电脑」下方展示「`<电脑名>` 的 SSH 远程机」分组；
  - 严格按 `publicKeyB64` 匹配去重（兼容同公钥多地址条目，已接入主机不重复列行）；
  - 长按已关联的远程机提供「经 `<主 Mac>` 刷新连接信息」：新配对首连前核对 `publicKeyB64` 一致后原位更新 `code`、`quic`（及必要时的 `id`/`active` 迁移），保留 `customName`、项目排序与折叠状态，并借 `identify()` 自动作废远端旧 token 与中转出口。

## 实施步骤

1. **阶段 1：抽离版本常量与远端 `mobile.pair.quic.v1` 能力**
   - 抽离 `internal/buildinfo` 解除 `daemon <-> remote` 循环依赖。
   - 在 `internal/mquic`、`internal/mobile`、`internal/daemon`、`internal/rpc` 落地：Dedicated Pairing Ticket（TTL + 自动回收）、`WaitAck` 与客户端 300ms 快速重发、纯中转占位 `endpoint`、UDP 局部失败降级、远端持锁 `CodeRestarting` 门禁及 `"mobile.pair.quic.v1"` 特性宣告。
2. **阶段 2：主 Mac `posse.remote.v1` 作业管理与安全透传**
   - 在 `internal/remote` 补 `DisableAutoUpgrade` 与环境构造（`SSH_AUTH_SOCK` 探活回退 + `PATH` 补齐）；实现带 `connHash` 的 `host-mobile-keys.json` 读写。
   - 在 `internal/daemon` 与 `internal/mobile` 实现 `remotePairs` 短作业管理器、`posse.remote.list` / `pair` / `attach` / `authReply` / `cancel`、`daemon.Run` 退出同步回收 SSH 进程组及 `internal/errtext/zh.go` 译文。
3. **阶段 3：手机端连接修复与 UI 接入（`mobile/lib`）**
   - 修复 `app_state.dart` / `protocol/pairing.dart` / `protocol/link.dart`：`initialQuicUrls` 首连竞速、`_remember` 落盘合并、`posse://relay` 占位处理、原位刷新与局域网首连有限重试。
   - 接入 `_ComputerSheet` 远程机分组、三态 SSH 认证弹窗与进度面板、长按刷新入口；补齐 `app_en.arb` / `app_zh.arb` 与 `fvm flutter gen-l10n`。
4. **阶段 4：自动化测试与实机验收**
   - Go `-race` 回归：`internal/mobile`、`internal/daemon`、`internal/remote`、`internal/mquic`（覆盖并发 ticket、过期 `dropRelays`、`WaitAck` 丢包/拒签、远端 `CodeRestarting` 退避、主 Mac 退出回收 SSH 进程组、禁止隐式热升级、`connHash` 脏映射、`AuthURL` 脱敏）。
   - Flutter 测试：`design_rules_test.dart`、`l10n_test.dart`、纯中转 QUIC 首连与 `_remember` 竞态、原位刷新保留偏好、连接升级不断配对作业的 Widget/单元测试。
   - 实机端到端验收（`PosseDev.app` + 隔离 `~/.posse-dev` + 真机）：
     - **必验未知项**：主 Mac **锁屏状态**下，经 `disclaim` + APFS 运行副本的 `daemon` 调 `/usr/bin/ssh` 使用 `UseKeychain yes` 私钥与局域网出站（macOS 15+ Local Network TCC）的实际行为；
     - 5G 外网经中转/内置 Tailscale 首次直连无头 Linux 与 Mac 节点，以及断开主 Mac 后手机独立操作远端；
     - 桌面打开远端「手机」页签展示二维码的同时，手机端一键接入同一主机，确认互不干扰且桌面控制权不丢失。
   - 更新 `docs/features/mobile.md` 与 `docs/features/remote.md`。

## 实施与验收状态

- **阶段 1（`826b9475`）**：经 Codex 初审修复全部 P1/P2 后，Cursor Grok 独立验收 PASS。
- **阶段 2（`9cfca0cf`）**：经 Codex 初审修复全部 P1/P2，以及 Cursor Grok 复验锁等待改址修复后 PASS。
- **阶段 3（`542d8293`）**：经 Codex 初审修复全部 P1/P2 后，Cursor Grok 独立验收 PASS。
- **阶段 4（文档与全分支收口）**：修复全分支审查发现的 4 项 P1 与 4 项 P2（写盘期间取消保留原连接并回滚磁盘、同提示换线保留密码输入、失败新配对不误淘汰既有中转票据、审计日志不记录外部原始错误文本，以及文档与真实代码细节对齐）；定向 Go `-race`、`POSSE_SSH_TEST=1` 回环 OpenSSH 集成、双平台无头构建及 Flutter 全量回归测试通过。
- **未验证项（需物理真机与实网环境）**：
  - 主 Mac **锁屏状态**下经 `disclaim` + APFS 运行副本调 `/usr/bin/ssh` 使用 `UseKeychain yes` 私钥与 macOS 15+ Local Network TCC 行为；
  - iOS 首次「本地网络」系统弹窗交互；
  - 5G 外网经中转 / 内置 Tailscale 首次直连真实无头 Linux 与 Mac 节点，以及断开主 Mac 后的独立重连；
  - 实体硬件安全密钥（FIDO2 / YubiKey）触摸提示全链路；
  - 桌面打开远端「手机」页签展示二维码的同时手机一键接入同一主机时的桌面控制权连续性，以及真实双 daemon 交接。
