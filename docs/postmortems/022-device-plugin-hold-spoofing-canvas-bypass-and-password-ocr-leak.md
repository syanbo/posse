# 022: 设备插件人工接管 ID 伪造、终端画布越权与密码框残缺无障碍树 OCR 泄露

日期：2026-12-30 · 级别：P0 · 模块：`internal/daemon`, `plugins/{android,ios}` · 修复：`0549b873`, `cb488ad0`

## 现象

设备插件安全审计复现击穿人工控制与隐私边界的两类漏洞：
1. **人工接管绕过与画布越权**：托管终端子进程可在 `plugin.cliExec` 自报伪造 `deviceId`，或借 `--`、跨平台 `-s`/`-u` 混用、多设备冲突参数及模拟器别名（`booted`/`all`/名称）绕过人工 Hold 预检和在途取消；也可直调 `plugin.{setHold,reclaim,surfaceOpen,surfaceInput,surfaceAction,surfaceViewers,deviceAction}` 或经 `host.call` 代理解除 Hold、抢占控制权或向画布注输入。
2. **密码框明文 OCR 泄露**：Android/iOS 无障碍树采集失败或返回截断快照（`Partial=true`）时，Vision OCR 仍 fail-open 截屏识别；Android `tap-text` 在 120ms 稳帧复核前未重查焦点，期间焦点切入密码框会触发二次 OCR 泄露明文；`batch` 包装 `tap-text` 错误时将 `password_field_focused` / `accessibility_unavailable` 覆写为 `element_not_found`。

## 根因

- `internal/daemon/plugins.go`、`internal/daemon/host_proxy.go`：`pluginCLIExec` 优先采用调用方传入的 `p.DeviceID`；`classifyPluginCLI` 未保守处理非官方插件、参数歧义和 iOS 非规范 UDID；画布与 Hold 管理 RPC 缺少 `deskRejectTerminalPeer`，`pluginDeviceAction` 缺少 `authorizePluginCLIExec` 与 Hold 校验，`hostCallAllowed` 未屏蔽上述敏感接口。
- `plugins/ios/cmd/posse-plugin-ios/{cli,cli_physical,device_router}.go`：`boot`、`shutdown`、`runner` 未按实际目标设备逐台校验人工接管。
- `plugins/android/cmd/posse-plugin-android/cli.go`、`plugins/ios/cmd/posse-plugin-ios/{cli,cli_physical}.go`：密码框保护只在拿到完整树且显式命中密码框时熔断，采集报错或 `Partial` 快照按“无密码框”放行；Android `resolveAndroidTapText` 120ms 复核前未重查焦点，且 `batch` 写死错误码 `ErrCodeElementNotFound`。

## 修复与守卫

- `internal/daemon/plugins.go`、`internal/daemon/host_proxy.go`：`pluginCLIExec` 忽略调用方自报 `p.DeviceID`，统一由 `classifyPluginCLI` 从真实 `args` 解析（遇非官方插件、跨平台标志、参数歧义或非规范 iOS UDID 置空目标以保守命中 Hold/取消）；为 `plugin.{setHold,reclaim,surfaceOpen,surfaceInput,surfaceAction,surfaceViewers}` 增加 `deskRejectTerminalPeer` 并从 `hostCallAllowed` 剔除；为 `pluginDeviceAction` 补齐插件授权与人工 Hold 拦截。
- `plugins/ios/cmd/posse-plugin-ios/{cli,cli_physical,device_router}.go`：新增 `checkAnyIOSHold` 与 `checkSimTargetHold`，覆盖 `boot`/`shutdown`/`runner` 及 `booted`/`all`/模拟器名称目标。
- `plugins/android/cmd/posse-plugin-android/cli.go`、`plugins/ios/cmd/posse-plugin-ios/{cli,cli_physical}.go`：`observeAndroidOCR`、`observeIOSWithPrivacy`、`observePhysicalIOSWithPrivacy` 与 `hasFocusedPasswordFieldNow` 在无障碍树报错、为空或 `Partial` 时 fail-closed 拒绝 Vision OCR；Android `resolveAndroidTapText` 跳过聚焦密码框 `n.Text` 并在 120ms 稳帧复核前重查焦点；`batch` 透传原 `ActionError` 的 `Code`、`Reason` 与 `Retryable`。
- 守卫测试：
  - `internal/daemon/plugins_test.go`（`TestPluginHoldSpoofedDeviceIDAndTerminalPeerGuard`）；
  - `plugins/android/cmd/posse-plugin-android/cli_test.go`（`TestResolveAndroidTapTextBlocksOCRWhenPasswordFieldFocused`）。

## 教训

- 服务端实施人工接管或权限门禁时，禁止采信请求体自报的目标设备 ID，必须按真实执行参数解析，遇到任何歧义一律按最保守范围拦截。
- 密码框隐私保护必须采用 fail-closed：无障碍树报错、为空或 `Partial` 即视为无法证明安全，直接拒绝截屏与 OCR；任何延时复核前都必须重新检查焦点。
- 新增设备控制、画布输入或接管状态 RPC 时，须同时审查托管终端 `PeerPID` 门禁与 `host.call` 代理白名单。
