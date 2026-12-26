# 019: 括号粘贴按裸字节剥离 0x9B 破坏合法 UTF-8 中文导致消息截断与卡死

日期：2026-12-27 · 级别：P0 · 模块：`internal/agent`, `internal/nativechat`, `internal/daemon` · 修复：`4c71fcc2`

## 现象

从飞书点击结果卡按钮（如「确认回填」）或发送包含「回」「因」「进」「直」「目」「相」「图」「国」「；」等常见中文字符的消息给 Antigravity 托管终端时，出现严重丢字或整条消息被吞：
- 长消息（含 52 处 `0x9B` 续字节字符）整条未送达 TUI，执行卡死 18 分钟直到人工停止；
- 短消息「回填卡住了吧 你看下记录」前 10 个字被吞，终端仅收到「下记录」；
- 短消息「回填一下」首字即含 `0x9B`，整条输入丢失，执行停在 `running`、终端停在空提示符。

## 根因

1. `internal/agent/send.go` 在 commit `33354904` 新增 `stripBracketedPasteEnd` 防范 8-bit C1 CSI（`0x9B`）提前闭合括号粘贴时，直接调用了 `strings.ReplaceAll(next, "\x9b", "")`。Go 的 `strings.ReplaceAll` 按原始字节匹配而非 UTF-8 rune：UTF-8 合法多字节字符的续字节范围为 `0x80–0xBF`，CJK 常用区（`U+4E00–U+9FFF`）共有 643 个汉字（如「回」`E5 9B 9E`、「因」`E5 9B A0`、「进」`E8 BF 9B`）以及全角分号「；」（`EF BC 9B`）和部分 4 字节 emoji 均包含字节 `0x9B`。按字节删除后变成非法 UTF-8（如 `E5 9E`），经 `\x1b[200~...\x1b[201~` 注入 PTY 后被 TUI 输入解析器截断或丢弃。
2. `internal/daemon/task.go` 的 `confirmSingleEnter` 仅兜底「文本留在输入框未提交」场景，未覆盖「输入被 TUI 吞掉导致空输入框且零进展」场景，导致一次投递丢失后讨论轮次无限挂死在 `running`。

## 修复与守卫

- `internal/agent/send.go`：新增 `sanitizeBracketedPasteUTF8`，按 `utf8.DecodeRuneInString` 仅剔除 `U+009B` 与孤立非法 `0x9B`，其余非法 UTF-8 收敛为 `U+FFFD`，循环剥离 `\x1b[201~` 并清理正文残留 ESC（阻断 `\x1b[0201~` / `\x1b[20\x7f1~` 等 VT500 变体）；新增 `EncodeNudgeText` 防止后台投递把单行前导 `\x1b` 当交互按键裸写。
- `internal/nativechat/draft.go`：补齐 Claude / Codex `IdleEmptyInput` 的忙碌页脚拦截（`hasExternalBusyHint` 与 Codex 尾部校验）及默认占位符识别。
- `internal/daemon/task.go`、`internal/errtext/zh.go`：在 `deliver()` 后追加严格 fail-closed 的无接单看门狗（`checkDeliverNoAccept`，默认 6s），覆盖空闲、`--resume` 懒恢复及 Codex 后台复用，无进展时自动重投 1 次，仍未接单则快速中止讨论轮次或回退非讨论任务 `nudged_at`。
- 守卫测试：`internal/agent/send_test.go`、`internal/nativechat/reply_test.go`、`internal/daemon/deliver_confirm_test.go`。

## 教训

- 凡是对 UTF-8 文本清洗 8-bit 控制字节（`0x80–0x9F`），严禁使用 `strings.ReplaceAll` / `bytes.ReplaceAll` 按裸字节删改，必须用 `utf8.DecodeRuneInString` 按 rune 判定并区分合法多字节续字节与孤立非法字节。
- 终端括号粘贴清洗函数必须同时守住两条不变式：正文不含任何 ESC / `U+009B` / 孤立 `0x9B`，且对任意输入输出始终满足 `utf8.ValidString`；后台自动投递绝不能将前导 ESC 当裸键直写。
- PTY 投递确认不能只检测「输入框残留文本」，还必须对「空输入框且无任何接单信号」建立有限次重投 + 快速失败闭环，杜绝单次吞输入导致整轮永久假死。
