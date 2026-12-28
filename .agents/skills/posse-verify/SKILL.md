---
name: posse-verify
description: 通过实际运行改动并尝试弄坏它来验证 Posse 改动。在交付任何影响运行行为的改动前使用，仅修改文档、注释或测试时无需使用。
user-invocable: true
---

在仓库根目录执行，全程与日常 `~/.posse` 隔离。

## 1. 跑起来

- 桌面端与常驻进程：`scripts/dev.sh open`（编译替换并以后台防抢焦模式启动 `build/dev/PosseDev.app`，隔离在 `~/.posse-dev`，端口 `6790`）；验证后用 `scripts/dev.sh stop` 收尾。纯布局/样式优先走离屏 `ui.Tester` / `POSSE_PREVIEW_DIR`，真窗操作优先用 `cua-driver` 无障碍元素路径、避免后台像素右键弹原生菜单。
- CLI / 纯常驻进程：`scripts/dev.sh cli <args...>`，或清掉日常环境变量后运行 `env -u POSSE_SOCKET -u POSSE_TERMINAL_ID -u POSSE_WORKSPACE_ID POSSE_HOME=/tmp/posse-e2e/home ./bin/posse ...`。
- 官方插件：`scripts/dev.sh plugins`（重编并安装到 `~/.posse-dev/plugins`）。
- 移动端：`cd mobile && fvm flutter run -d <设备ID>`，连接开发常驻进程验证。
- 官网：`website/` 为静态页面，直接起本地静态服务或在浏览器打开验证。

## 2. 弄坏它

挑和改动有关的做：

- 空状态、超长输出、中文与特殊字符括号粘贴
- 连点两次；操作未完成就关弹窗、切标签或关闭含 NativeView 的次级窗口
- 断连重连、`daemon handoff` 或重启恢复终端
- 权限边界改动：验证只读或审批档是否无法绕过
- 移动端改动：测冷启动、前后台切换、横竖屏与弱网重连
- 内存相关改动：操作后用 `footprint -p <pid>` 看 `phys_footprint` 是否回落
- 桌面端、移动端或 CLI 共用协议的改动，受影响端都跑一遍

## 3. 说明你运行了什么、观察到了什么

写清验证的环境（`~/.posse-dev` / `POSSE_HOME` / 设备）、操作步骤和观察结果；截图或日志存到 `local/verify/<任务名>/`（已被 `.gitignore` 忽略）。
构建或启动失败时给出错误原文；未跑到的项标“未验证”和原因。

## 不要做

- 不碰日常 `~/.posse`，不原地覆盖正在运行的 `Posse.app`。
- 不直接执行 `open build/dev/PosseDev.app` 或 `open -a`（绕过后台防抢焦环境变量）；启动 `PosseDev` 一律走 `scripts/dev.sh open`。
- 不跑发布、上传或改远端状态的脚本：`scripts/release.sh`、`scripts/github-release.sh`、`scripts/homebrew-cask.sh`、`scripts/website-release.sh`、`scripts/android-release.sh`、`scripts/ios-adhoc.sh`。
- 不对 `fvm flutter test` 或 `go test` 套只杀外层父 PID 的超时包装（如 `perl -e 'alarm ...'`），以免遗留孤儿 `flutter_tester`。
