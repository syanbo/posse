<div align="center">
  <img src="docs/assets/readme/icon.png" alt="Posse" width="84" />
  <h1>Posse</h1>
  <p>
    <strong>面向 AI 编码 Agent 的 macOS 原生终端工作台</strong><br/>
    Claude Code、Codex、Grok、Antigravity、OpenCode 并排协作，状态一处看清；离开电脑用手机或飞书接着管，还能穿透隐私屏保远程操控 Mac 桌面。
  </p>
  <h3>
    下载 Posse：<a href="https://posse.shaoyan.uk/Posse.dmg">Apple 芯片</a> · <a href="https://posse.shaoyan.uk/Posse-Intel.dmg">Intel 芯片</a> · <a href="https://posse.shaoyan.uk/android/index.html">Android</a>
  </h3>
  <p>macOS 13+ · MyGo 原生界面 · libghostty-vt · <a href="LICENSE">MIT</a></p>
  <p><strong>简体中文</strong> · <a href="README.en.md">English</a> · <a href="CHANGELOG.md">更新日志</a></p>
</div>

<p align="center">
  <img src="docs/assets/readme/hero.png" alt="Posse 工作台：侧栏按项目展示 Agent 会话与状态，主区域分栏展示 Claude Code、终端与 Markdown 预览" width="100%" />
</p>

---

## 为什么是 Posse

- **关窗不断，升级无感**：所有终端由单个 Go 常驻进程托管，界面随时可关可重开；升级时新旧常驻进程无损交接 PTY，不打断正在干活的 Agent。
- **原生轻量，按需扩展**：界面基于 [MyGo](https://github.com/egoist/mygo) 原生自绘，窗口仅接入当前可见终端；Android 真机与 iOS 模拟器操控以官方插件按需下载，未激活零常驻内存。
- **零配置侵入**：状态靠启动参数动态注入 hooks 与 OSC 7501 获取，不污染用户的 `~/.claude`、`~/.codex` 配置。
- **一个窗口，全端互联**：终端、多仓库 Git、Markdown/代码/视频预览、角色群聊、SSH 远程主机、手机遥控与飞书网关全部收敛在同一个工作台。

> **特别适合你，如果：** 习惯 JetBrains（IDEA / WebStorm）风格的 Git 交互、喜欢 Orca/herdr 的多 Agent 工作流却不想要 Electron 的臃肿，或经常离开电脑仍想在手机和飞书上推进任务。

---

## 核心特性

<table>
  <tr>
    <td width="38%" valign="middle">
      <h3>手机远程桌面 &amp; 隐私屏保穿透</h3>
      <p>
        在手机上低延迟观看并操作 Mac 桌面：支持触控板手势、外接硬件键盘直通、折叠屏半折笔记本布局、单窗口观察与锁屏密码解锁；弱网自动降码率保文字清晰。
      </p>
      <p>
        Mac 开启<strong>全屏隐私屏保</strong>（<code>⌃⌥⌘L</code> 纯黑 / 5×7 LED 点阵时钟遮罩）挂机防窥时，手机端可<strong>直接穿透遮罩</strong>操作底层真实桌面，断连自动恢复防护。
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/mobile-desk.png" alt="手机横屏远程操控 Mac 桌面" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>手机随时续管 Agent</h3>
      <p>
        查看会话状态与后台等待态、切进终端发指令、发图传文件、审批 Claude 权限请求、浏览会话历史与 Git 改动。
      </p>
      <p>
        支持局域网、<strong>内置 Tailscale</strong> 直连及自建中转，全链路端到端加密（WebSocket / QUIC）。Posse 的大量功能本身就是作者在手机上随时给 Agent 派活做出来的。
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/mobile-terminal.png" alt="手机终端页" width="48%" />
      <img src="docs/assets/readme/mobile-home.png" alt="手机首页" width="48%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>多 Agent 编排与定时调度</h3>
      <p>
        用 <code>posse task</code> 给其他 Agent 派活，可指定模型、思考深度与独立 git worktree；worker 提问（含单选/多选）直接在任务页回复，改动汇总一目了然。
      </p>
      <p>
        同一面板内建 <code>posse schedule</code> <strong>定时任务与桌面收件箱</strong>，按 cron 在隔离工作区自动运行 Agent 或纯脚本巡检并跨轮记录 <code>memory.md</code>。
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/tasks.png" alt="任务页：查看派发任务与定时任务、回答 worker 提问与检查 worktree 改动" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>全局角色库与小队群聊</h3>
      <p>
        <strong>全局角色库</strong>支持自定义圆形头像、只读/审批/自动权限、长期记忆、挂载技能、文件可写范围、仓库角色发现与一句话 AI 生成，并可一键直启终端或绑定飞书机器人。
      </p>
      <p>
        支持<strong>小队模板一键拉群</strong>、工作区侧栏群聊标签页、成员互相 @ 接力、右侧摘要与关键消息面板，以及局域网多人协作。
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/roles.png" alt="全局角色弹框：自定义头像、权限档位、挂载技能与飞书机器人绑定" width="100%" /><br/>
      <img src="docs/assets/readme/groupchat.png" alt="工作区群聊视图：多角色协作讨论与右侧详情摘要面板" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>完整主题模式 &amp; 可视化主题编辑器</h3>
      <p>
        内置 <strong>8 套精选主题家族</strong>（含 2 套始终深色），同步驱动窗口 UI、16 色终端与光标、代码/Diff 语法高亮、Markdown/Mermaid 与移动端终端光标；支持 <code>⇧⌘T</code> 实时预览、Ghostty / iTerm2 / VS Code 导入与 <code>posse theme</code> CLI 热切换。
      </p>
      <p>
        自带 <strong>22 色可视化编辑器</strong>与内嵌 HSV 调色工作台，支持液态/系统毛玻璃、窗格密度、非聚焦分栏压暗及可选 Claude Code 主题联动。
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/themes.png" alt="独立设置窗口的外观与主题预设页" width="49%" />
      <img src="docs/assets/readme/theme-editor.png" alt="22 色可视化自定义主题编辑器与 HSV 工作台" width="49%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>照 WebStorm 做的多仓库 Git</h3>
      <p>
        改动分组、左右对照 Diff、提交、批量回滚、可展开储藏树、分支比较、逐行追溯（Annotate）、提交图、冲突处理与 worktree 同步合并全部内置；底栏芯片实时展示增删改与冲突计数。
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/git.png" alt="Git 改动列表与左右对照 Diff" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="38%" valign="middle">
      <h3>跨引擎会话历史</h3>
      <p>
        对 Claude Code、Codex、Grok、Antigravity、OpenCode 与 Cursor IDE 的本地历史做增量全文检索，展示模型与思考深度；选中会话即可在新终端按原配置一键续聊。
      </p>
    </td>
    <td width="62%">
      <img src="docs/assets/readme/history.png" alt="会话历史全文搜索" width="100%" />
    </td>
  </tr>
</table>

---

## 更多能力一览

<table>
  <tr>
    <td width="50%" valign="top">
      <h4>通用插件系统 &amp; 移动设备操控</h4>
      <ul>
        <li>支持 <strong>L0</strong> 配色主题/技能、<strong>L1</strong> 单文件脚本与动态 CLI（<code>posse run</code>）、<strong>L3</strong> 共享内存设备画布。</li>
        <li>官方 <code>posse.android</code>（Android 真机投屏与 <code>posse android</code> 操控）与 <code>posse.ios</code>（Xcode iOS 模拟器投屏与 Vision OCR 识屏操控）按需从 GitHub Releases 下载并校验 Ed25519 签名，未激活零常驻内存。</li>
      </ul>
    </td>
    <td width="50%" valign="top">
      <h4>SSH 远程多桌面并发 &amp; 飞书多机器人网关</h4>
      <ul>
        <li><strong>SSH 远程工作区</strong>：支持 macOS/Linux 无头节点与多台 Mac 并发操作同一主机，独立适配各自屏幕字号，切走后台保活 3 分钟、重连自动恢复控制。</li>
        <li><strong>飞书多机器人网关</strong>：托管 <code>lark-cli</code> 长连接，Card 2.0 进度/审批/多选卡片，与全局角色解耦路由，同事群细粒度权限隔离。</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <h4>编辑器与多格式预览</h4>
      <ul>
        <li>Markdown <strong>源码 / 实时编辑 / 预览</strong>三态切换（词法语法高亮、Callout、Mermaid、Wiki 链接）。</li>
        <li>内置图片、动图、视频与本地 HTML 预览，支持命令行或拖入标签栏临时预览外部文件。</li>
      </ul>
    </td>
    <td width="50%" valign="top">
      <h4>一站式开发工作台细节</h4>
      <ul>
        <li>任意嵌套分栏、弹簧收放侧栏（滑动时冻结终端重排）、<code>⇧⌘N</code> 随时草稿与一键安装 <code>posse</code> CLI。</li>
        <li>给 Agent 驱动的内置网页标签（<code>posse web</code>）、技能与 MCP 管理、各家套餐用量与防休眠、独立设置窗口（<code>⌘F</code> 全局中英搜索）。</li>
      </ul>
    </td>
  </tr>
</table>

---

## 支持的 Agent

| Agent | 状态来源 | 远程审批 |
| --- | --- | --- |
| [Claude Code](https://github.com/anthropics/claude-code) | OSC 7501 + hooks | 手机 / 飞书 |
| [Codex](https://github.com/openai/codex) | OSC 7501 + hooks | — |
| [Grok](https://docs.x.ai/build/overview) | OSC 7501 + 终端标题 | — |
| Antigravity (`agy`) | OSC 7501 + hooks | 飞书 |
| [OpenCode](https://opencode.ai) | 插件 hooks | — |

---

## 安装

### macOS（macOS 13+）

- **直接下载**：[Apple 芯片（Posse.dmg）](https://posse.shaoyan.uk/Posse.dmg) · [Intel 芯片（Posse-Intel.dmg）](https://posse.shaoyan.uk/Posse-Intel.dmg)，拖入「应用程序」后自动更新；可在应用内一键安装 `posse` CLI。
- **Homebrew**（同时安装 App 与 `posse` 命令）：

```sh
brew install --cask syanbo/tap/posse
```

### 手机端

- **Android**：手机浏览器访问 <https://posse.shaoyan.uk/android/index.html> 下载安装。
- **iOS**：暂未上架 App Store，可用 Xcode + [fvm](https://fvm.app) + Go 自行编译安装（免费 Apple ID 即可）。

<details>
<summary>展开查看 iOS 自行编译步骤</summary>

1. 用 Xcode 打开 `mobile/ios/Runner.xcworkspace`，将签名 Team 与 Bundle Identifier 改为你自己的：
   - **付费开发者账号**：将通知扩展 `PushService` 改为 `<你的 ID>.PushService`，两个 target 的 App Group 改为 `group.<你的 ID>`，并同步替换 `PushPlugin.swift`、`NotificationService.swift` 中的 `group.com.neolabsapp.posse.mobile`。
   - **免费 Apple ID**：在 `Runner` 的 Signing & Capabilities 中移除 Push Notifications 与 App Groups，并在 target 列表中删除 `PushService`（除离线推送外其余功能正常，7 天需重签）。
2. 连接 iPhone 并开启开发者模式后运行：
   ```sh
   cd mobile && fvm install && fvm flutter run --release
   ```
3. 首次打开前在「设置 › 通用 › VPN 与设备管理」中信任开发者证书。

</details>

安装完成后，在 Mac 侧栏点击「手机」扫码即可配对。

---

## 快速上手与常用 CLI

1. 点击左下角 **+** 添加项目目录，创建工作区（主目录或独立 git worktree）。
2. 新建 Agent 会话，或在任意 Posse 终端中直接运行 `claude`、`codex`、`grok`、`agy`、`opencode` 都会自动识别状态。
3. 终端内自带 `posse` 命令（人和 Agent 共用，运行 `posse --help` 查看全部）：

```sh
# 在独立 worktree 中启动 Agent
posse workspace create myapp feat-login --mode worktree --agent claude --prompt "给登录页加上记住密码"

# 多 Agent 编排派活（agent 先看 posse task guide）
posse task start --agent codex --worktree fix-crash "复现并修复启动时的空指针"

# 定时调度 Agent 或纯脚本任务
posse schedule create --name nightly-audit --cron "0 2 * * *" --agent claude --project myapp --prompt "检查昨日提交的潜在回归"

# 主题热切换 / 插件管理 / 全文历史搜索
posse theme set tokyo-night
posse plugin install posse.android
posse history search "重连"
```

---

## 架构概览

```mermaid
flowchart LR
  subgraph Mac["Mac 主机"]
    W["原生窗口<br/>posse app (MyGo)"] -- Unix Socket --> D["常驻进程<br/>posse daemon"]
    C["CLI / Agent<br/>posse ..."] -- Unix Socket --> D
    P3["L3 设备插件<br/>posse.android / posse.ios"] -- Socket + SHM --> D
    D --> T["PTY + libghostty-vt"]
  end
  M["手机 App (Flutter)"] -- "WebSocket / QUIC / Tailscale<br/>端到端加密" --> D
  R["SSH 远程无头节点<br/>macOS / Linux"] -. "SSH Socket 转发" .- W
  L["飞书机器人<br/>lark-cli 长连接"] -- Card 2.0 --> D
```

单个 `posse` 二进制同时承担原生窗口、常驻进程与 CLI。常驻进程托管全部终端与工作区状态，窗口、手机与飞书均为客户端；版本升级时通过热交接把运行中的终端平滑转移给新常驻进程。

---

## 从源码构建

需要 Go（版本见 `go.mod`，`GOTOOLCHAIN=auto` 自动获取）与 Xcode；国内网络建议先设 `export GOPROXY=https://goproxy.cn,direct`。

```sh
git clone https://github.com/syanbo/posse.git && cd posse
. scripts/ts-tags.sh && posse_apply_ts_tags && go build -o bin/posse ./cmd/posse
. scripts/ts-tags.sh && posse_apply_ts_tags && go tool mygo build -platform darwin/arm64 -skip-dmg -sign - -skip-notarize
# Intel 芯片将 darwin/arm64 换为 darwin/amd64
```

临时签名的本地包不会触发自动更新，也不会被官方版本覆盖。更多资料：

- 手机端构建：[`mobile/README.md`](mobile/README.md)
- 开发约定与验证命令：[`AGENTS.md`](AGENTS.md)
- 发布与打包说明：[`docs/release.md`](docs/release.md)
- 参与贡献与安全披露：[`CONTRIBUTING.md`](CONTRIBUTING.md) · [`SECURITY.md`](SECURITY.md)

---

## 致谢

- [MyGo](https://github.com/egoist/mygo)：原生桌面界面框架。
- [Ghostty](https://github.com/ghostty-org/ghostty)：`libghostty-vt` 终端内核。
- [Orca](https://github.com/stablyai/orca)：交互设计与手机协议握手参考。
- [WebStorm](https://www.jetbrains.com/webstorm/)：Git 交互模型与术语参考。
- [herdr](https://github.com/herdrdev/herdr)、[cmux](https://github.com/manaflow-ai/cmux)：Dock 角标提醒、Agent 网页标签与分屏灵感。
- [libghostty for Dart / flterm](https://github.com/elias8/libghostty)：手机端终端内核绑定与组件（含 `mobile/third_party/flterm` 定制补丁）。
- [Moonlight](https://moonlight-stream.org)、[RustDesk](https://github.com/rustdesk/rustdesk)：远程桌面码率统计与采集恢复参考。
- [Nerd Fonts](https://www.nerdfonts.com)：手机终端符号字体。
- [Pele](https://github.com/obsidianmd/pele)、[Mayoi](https://github.com/sorrycc/Mayoi)：Mermaid 排版方案与交互灵感。
- [Alma](https://alma.now)：手机与 Mac 加密二进制帧传输参考。
- 共同构建 Posse 的编码 Agent：[Claude Code](https://github.com/anthropics/claude-code)、[Codex](https://github.com/openai/codex)、[Grok Build](https://docs.x.ai/build/overview)、Antigravity（`agy`），以及 `go.mod` 与 `mobile/pubspec.yaml` 中的各位开源作者。

## 许可

[MIT](LICENSE)。「Posse」名称及应用图标不随代码授权，发布修改版请更换名称与图标。
