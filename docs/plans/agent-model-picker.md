# Agent 模型、思考深度与快速模式选择方案

为 Posse 桌面端（含远端 SSH 工作区）与手机端补齐统一的 Agent 启动配置体验：用户既可一键按记忆配置快速启动，也可在原地展开配置面板自由选择**具体版本模型、思考深度（Effort）、快速模式（Fast）与可选初始提示词**，无需跳入重型设置页或手敲 CLI 参数。

> 本文已结合仓库源码、`third_party/mygo` 运行时、本机 CLI 实测以及 `antigravity:gemini-4-carbon/high` 审查报告完成修订。

## 一、已核实约束与设计目标

### 1. 已确认的产品决策与边界
- **记忆与默认启动策略（A2）**：按 Agent 记住上次选定的模型、思考深度与快速模式；点击左栏 Agent 主区（或空工作区启动卡片本体）直接沿用上次配置启动，未自定义过时沿用 Agent 自身默认。已自定义过的 Agent 在入口处用次要色小字与图标标出当前配置（如 `Opus 5.5` + 间距 + `Med` + `iconBolt`，**不用中点串与 Emoji**），想改或重置再展开右侧浮层。
- **自动展开（悬停触发 + 防误触）**：桌面端指针移入支持选模型的 Agent 行停顿 ~160ms（或直接移入行尾 `>` 立即展开）自动展开右侧浮层；支持全键盘流。
- **初始提示词（一期纯文本）**：右侧浮层保留可选多行提示词输入框，一期为纯文本（走 `terminal.create` 的 `prompt`），`/` 技能与 `@` 文件补全留作二期独立增量。
- **覆盖范围与非目标**：
  - 本期覆盖：具体版本模型与快速模式、桌面全部终端/工作区/任务启动入口（含远端 SSH 工作区）、CLI 参数、手机端新建会话面板。
  - **显式非目标**：讨论成员（`internal/daemon/discussion.go`）与飞书机器人配置（`internal/lark/config.go`）本期保持兼容新版具体版本模型清单，暂不扩展 `fast` 持久化配置（留待后续独立迭代）。

### 2. 各家 Agent 实测事实与差异适配

以下均经本机 CLI 实测核验（`claude` 2.1.332、`codex` 0.172.0、`cursor-agent` 2026.11.22、`agy` 1.5.19、`grok` 1.0.89）：

- **Claude (`claude`)**
  - **具体版本发现**：通过 `claude -p --input-format stream-json --output-format stream-json --verbose --strict-mcp-config --settings '{"disableAllHooks":true}'` 向 stdin 写入 `{"type":"control_request","request_id":"posse-models","request":{"subtype":"list_models"}}`（无 API 回合，约 2s 返回）。若企业托管策略拒绝 `--strict-mcp-config`，去掉该参数重试一次（单测桩覆盖）；失败或旧版 CLI 不支持时静默回退静态别名列表。子进程设 `cmd.Dir = os.TempDir()` 且对齐 `HOME = d.agentDataHome()`，**绝不加 `--bare`**（会跳过 OAuth/Keychain 登录态）。
  - **字段映射与旧别名兼容**：跳过 `disabled: true` 占位项与 `value == "default"` 行（记录其 `resolvedModel` 标出默认项）。`ID` 取 `cmp.Or(resolvedModel, value)`，并在 `ModelOption.Aliases` 保留短别名（如 `["opus"]`），确保飞书设置页（[lark.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/lark.go#L1302)）与存量配置继续命中而不是误跳「自定义模型」。显示名从 `description` 前段 / `resolvedModel` 提取带具体版本号的名称（如 `Opus 5.5`、`Fable 5.2`、`Sonnet 5.5`、`Haiku 5.5`），保留 `supportedEffortLevels` 与 `supportsFastMode`。合并 `~/.claude/settings.json` 的 `model`、`effortLevel`、`fastMode`，其中 `modelSettings` **仅吸收 `claude-` 开头且不含 `/` 的干净官方 ID**（过滤 `group/codex-opus5.5` 等代理键），去重并按版本号稳定排序。
  - **快速模式传参与原子写盘**：经核查 `claude` 二进制，`--settings`（`flagSettings`）原生消费 `"fastMode": true/false` 且优先级高于 `~/.claude/settings.json`，会在整场会话期间压制会话内 `/fast` 切换。因此：
    - **未显式覆盖快速模式时保持 `Model.Fast == nil`**，继续传 `$POSSE_HOME/claude-hooks.json`（不写入 `fastMode`，不锁死 `/fast`）；
    - 仅当用户显式开启/关闭快速模式（`Fast != nil`）时，写入独立的合并配置文件 `$POSSE_HOME/claude-hooks-fast.json`（`"fastMode": true`）或 `claude-hooks-nofast.json`（`"fastMode": false`），仍只传**单个 `--settings`**；
    - 保留无参 `claudeSettings()` 给 `Resume`、`ManualArgs` 与既有测试调用，内部委托 `claudeSettingsFor(fast *bool)`；写盘改为**同目录临时文件 + `os.Rename` 原子替换**，避免并发派发或 `statusLine` 变更时读到半截 JSON。
- **Codex (`codex`)**
  - **具体版本与配置默认**：[models.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/agent/models.go#L166-L239) 读取 `$CODEX_HOME/models_cache.json` 中 `visibility == "list"` 的模型及 `supported_reasoning_levels`、`default_reasoning_level`；补充优先读 `service_tiers`（含 `id == "priority"` 或 `"fast"` 置 `SupportsFast = true`），兜底读已废弃的 `additional_speed_tiers`。使用仓库已有 `github.com/BurntSushi/toml`（与 [daemon/lark.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/daemon/lark.go#L1278) 统一）解析 `$CODEX_HOME/config.toml` 顶层 `model`、`model_reasoning_effort`、`service_tier`，填出 `Default`、`DefaultEffort`、`DefaultFast`。
  - **快速模式传参（已经 `codex app-server thread/start` 实测）**：`Fast == true` 传 `-c 'service_tier="fast"'`（解析为 `priority`）；`Fast == false` 传 `-c 'service_tier=""'`（实测清空为 `null`，可靠覆盖 `config.toml` 中的 `service_tier = "fast"`，不使用非官方枚举 `"standard"`）；`Fast == nil` 不传。
- **Cursor (`cursor-agent`)**
  - **实测实况**：本机 `cursor-agent models` 返回 160+ 行变体，绝大多数多档位模型**不存在无档位后缀的裸基础 ID**（如 `claude-opus-5-5-*` 无裸 ID、无档位词展示项实为 `claude-opus-5-5-medium`；`grok-4.7-*` 无裸 ID），且包含 `-none`、`-minimal`、`-extra-high`、`-max`、倒装后缀 `-<effort>-thinking`（如 `claude-4.6-opus-high-thinking`）以及**组内仅部分档位支持 `-fast`**（如 `gpt-5.4-low` 无 `-fast`、`medium/high/xhigh` 有 `-fast`）。
  - **兼容聚合与精确反查**：
    - 保持 `ModelList.Models` 平铺原样（确保 `lark.go` 与既有 `ValidateModel` 单测零回归）；在 `ModelList` 新增 `Groups []ModelOption`（每项带 `Variants []ModelVariant`）；
    - 后缀表覆盖 `none`、`minimal`、`low`、`medium`、`high`、`xhigh`、`extra-high`（归一为 `xhigh`）、`max`，同步在 `effortOrder`（[models.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/agent/models.go#L30)）前插 `"none"`、`"minimal"`；剥离 `-<effort>-thinking` 并归一到 `<base>-thinking` 组；
    - 每组计算明确的 `DefaultEffort`（优先 `Effort == ""` 变体；否则取显示名去除 `(NO ZDR)` 后不含档位词的变体；仍无则按 `"medium"` → `"high"` → 首变体），`ResolveLaunchModel` 在 `effort == ""` 时永远反查该默认变体，**保证输出 ID 必定是 `Variants` 中真实存在的变体 ID，绝不拼伪组 ID**；
    - 快速模式可用性改为按当前 `(group, effectiveEffort)` 在 `Variants` 中检索是否存在 `Fast == true` 变体；切换到无 `-fast` 的档位时自动禁用并回退 `Fast`。最终下发 `Model{Name: "<真实ID>"}`（`Effort: ""`、`Fast: nil`）；手输自定义 ID 与旧平铺 ID 原样透传。
- **Antigravity (`agy`)**：沿用现有 `agy models` 解析与基础模型聚合，无快速模式开关。
- **Grok (`grok`)**：沿用现有 `grok models` 解析与 `low/medium/high/xhigh`，无快速模式开关。
- **ZCode (`zcode`)**：命令行不支持模型、档位、快速模式与首条提示；桌面左栏不显示 `>`，手机端选中 ZCode 时隐藏相关区域。

---

## 二、数据结构与协议变更

### 1. `internal/agent` 模型与启动结构
- `Model`（[agent.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/agent/agent.go#L39-L50)）：
  - 新增 `Fast *bool`（`json:"fast,omitempty"`）。
  - 新增 `Model.IsZero() bool`（判断 `Name == "" && Effort == "" && Fast == nil`），统一替换 `internal/daemon/terminal.go`、`workspace.go`、`task.go` 中的 `p.Model != (agent.Model{})` 与 ZCode 拦截判断。
  - `ValidateModel` / `ValidateModelWithCatalog`：ZCode 拦截 `!m.IsZero()`；Cursor、Grok、Antigravity 拦截不支持的 `Fast != nil`；目录已加载时按模型 `SupportsFast` 校验；**同步更新 [internal/errtext/zh.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/errtext/zh.go)**，保证新增与改动报错均有准确中文译文且通过 `TestFormatsStillInSource`。
- `ModelVariant` / `ModelOption` / `ModelList`（[models.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/agent/models.go#L12-L27)）：
  ```go
  type ModelVariant struct {
      ID     string `json:"id"`
      Effort string `json:"effort,omitempty"` // 空表示无档位后缀的变体
      Fast   bool   `json:"fast,omitempty"`
  }

  type ModelOption struct {
      ID            string         `json:"id"`
      Label         string         `json:"label"`
      Aliases       []string       `json:"aliases,omitempty"` // 旧短别名，如 Claude 的 ["opus"]
      Description   string         `json:"description,omitempty"`
      Efforts       []string       `json:"efforts,omitempty"`
      DefaultEffort string         `json:"defaultEffort,omitempty"`
      Default       bool           `json:"default,omitempty"`
      SupportsFast  bool           `json:"supportsFast,omitempty"`
      Variants      []ModelVariant `json:"variants,omitempty"`
  }

  type ModelList struct {
      Agent         string        `json:"agent"`
      Models        []ModelOption `json:"models,omitempty"`
      Groups        []ModelOption `json:"groups,omitempty"` // Cursor 等按系列聚合的展示目录
      Efforts       []string      `json:"efforts,omitempty"`
      DefaultModel  string        `json:"defaultModel,omitempty"`
      DefaultEffort string        `json:"defaultEffort,omitempty"`
      DefaultFast   bool          `json:"defaultFast,omitempty"`
      SupportsFast  bool          `json:"supportsFast,omitempty"`
      Source        string        `json:"source,omitempty"` // "cli" | "cache" | "static"
      Error         string        `json:"error,omitempty"`
  }
  ```
- 提供共享目录操作函数（桌面端与单测共用，手机端对称实现）：
  - `DisplayModels(list ModelList) []ModelOption`
  - `OptionSupportsFast(list ModelList, opt *ModelOption, effort string) bool`（Cursor 按 `(opt, effectiveEffort)` 查 `Variants`）
  - `ResolveLaunchModel(agentName string, list ModelList, selID, effort string, fast *bool) Model`
  - `MatchModelSelection(list ModelList, m Model) (groupID, effort string, fast *bool)`（兼容 `Aliases` 与 Cursor 平铺变体 ID 反解）

### 2. 存储、常驻进程、远端 SSH 与 CLI
- **`store.Task` 与任务重试**（[internal/store/task.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/store/task.go)、[internal/daemon/task.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/daemon/task.go)、[internal/cli/task.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/cli/task.go)）：
  - `tasks` 表迁移新增可空列 `fast INTEGER`（`store.Task.Fast *bool`），`taskStart` 落库、`task show` / `task list` 展示 fast 标记、`cmdTaskRetry` 默认继承 `old.Fast` 并支持 `--fast` / `--no-fast` 覆盖。
- **`internal/daemon/models.go`**：
  - `queryAgentModels("claude")` 改为先走 Claude `list_models` CLI 探测（`runModelListCmd` 扩展可选 `stdin`、`cmd.Dir = os.TempDir()`、对齐 `HOME = d.agentDataHome()`，遇企业策略拒绝 `--strict-mcp-config` 重试一次），失败回退静态别名；
  - `queryCLIModels("cursor")` 在解析 `list.Models` 后生成 `list.Groups`；
  - 其余 10 分钟缓存、30s 错误缓存与 singleflight 合流保持不变。
- **远端 SSH 能力与只读白名单**：
  - [internal/rpc/desktop.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/rpc/desktop.go#L40-L45) `DesktopMethod` 只读列表加入 `"agent.models"`；
  - [internal/rpc/remote.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/rpc/remote.go#L14-L26) 在**可选特性** `RemoteFeatures` 加入 `"models.v1"`（**切勿**加进 `RemoteCapabilities`，避免阻断连接旧版远端）；
  - 桌面端拉取模型目录一律调用 **`r.invoke(ctx, "agent.models", ...)`（不用 `r.call`）**，避免连旧远端返回 `rpc.CodeUnknown` 污染全局 `a.err` 弹出红色错误条；遇 `CodeUnknown` 或远端未宣告 `"models.v1"` 时置 `a.modelsUnsupported = true`，静默隐藏模型目录与快速模式（旧远端 `terminal.create` 也会忽略 `fast`）。
- **CLI 对齐**：`terminal create`、`workspace create`、`task start`、`task retry` 增加可选 `--fast` / `--no-fast`，同步更新 [internal/cli/cli.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/cli/cli.go) 帮助签名与 [internal/cli/task_guide.md](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/cli/task_guide.md)。

### 3. 手机端通信协议（新增能力 `posse.models.v1`）
- 手机端 [rpc.dart](file:///Users/dengbo/Desktop/AI/Apps/posse/mobile/lib/protocol/rpc.dart#L12-L30) `posseCapabilities` 加入 `'posse.models.v1'`；
- Mac 端 `buildMobileHostMeta`（[internal/daemon/mobile.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/daemon/mobile.go#L86-L99)）在 `hostCapabilities` 加入 `"models"`，手机握手读取 `status.get` 即可第一时间知晓电脑是否支持，避免在旧电脑上秒点启动时误发 `model/effort/fast`；
- `internal/mobile` 新增 `agent.models` RPC（校验 `c.hasCapability("posse.models.v1")`）：走异步并发分发并使用 `context.WithTimeout(c.ctx, 16*time.Second)`，手机断连即取消子进程等待；
- 扩展 `session.tabs.createTerminal`（[internal/mobile/methods.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/mobile/methods.go#L967-L1004)）接收可选 `model`、`effort`、`fast`（当 `agent == ""` 但携带任一字段时返回 `invalid_params`）；扩展 `mobile.Host.CreateTerminal` 透传 `agent.Model` 给 `d.startUserAgent`，并新增 `Host.AgentModels`。

---

## 三、桌面端交互与 UI 设计

严格遵守 [docs/design.md](file:///Users/dengbo/Desktop/AI/Apps/posse/docs/design.md)（只用 `style.go` 符号、不用中点串与 Emoji、浮层 `Padding(6)` 搭配 `rRow` 保持同心圆角、全部文案走 `locales` 且新增键与引用代码同批落地以满足 `TestCatalogKeysUsed`）。

### 1. 记忆持久化与并发安全（`$POSSE_HOME/ui.json`）
- 在 [uistate.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/uistate.go) 的 `uiState` 增加：
  ```go
  type agentLaunchPref struct {
      Model      string `json:"model,omitempty"`
      ModelLabel string `json:"modelLabel,omitempty"`
      Effort     string `json:"effort,omitempty"`
      Fast       *bool  `json:"fast,omitempty"`
  }
  // uiState 新增：
  AgentLaunch map[string]agentLaunchPref `json:"agentLaunch,omitempty"`
  ```
- **深拷贝防并发崩溃（必须）**：在 `uistate.go` 实现 `cloneAgentLaunch`（深拷贝 map 与 `Fast *bool` 指针），并在 [app.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/app.go#L1393-L1417) 的 `saveStateFile()` 中调用 `s.AgentLaunch = cloneAgentLaunch(s.AgentLaunch)`，避免主线程连续点击芯片写 map 时与后台 `json.Marshal` 发生 `concurrent map iteration and map write` panic。

### 2. 核心复用组件：`agentLaunchPanel`（新建 `internal/app/agentlaunch.go`）
- **每主机目录缓存与静默预热**：
  - 挂在 `app` 实例上（天然按本机/远端主机视图隔离）：`modelCatalogs map[string]agent.ModelList`、`modelLoading map[string]bool`、`modelReqGen map[string]uint64`、`modelsUnsupported bool`；
  - 经 `a.request().invoke(...)` 拉取目标主机目录；打开 `+` 菜单或弹窗时，对所有非 ZCode 已启用 Agent 后台静默预热一次。
- **右侧配置浮层布局**：
  - 独立 `ui.Overlay` + `.AttachTo(anchor, ui.AnchorTopRight, ui.AnchorTopLeft)`（空间不足自动翻到左侧，**不撑宽左栏**，维持 `PressedOutside` 锚点链），外框调 `floating(c, panel).Width(sz(340)).Padding(6).Gap(6).Cursor(ui.CursorDefault)`；
  - **顶部搜索行**：填充底搜索框（`搜索 <Agent> 模型或输入自定义 ID…`）+ 行尾紧凑刷新按钮（`iconRefresh`，加载中换 `ui.Spinner`）；
  - **模型列表**（最大高度约 `sz(216)`）：模型按名称宽度排成可换行的选择块，过长的名称在块内折行。首项「默认」旁用次要色显示已知的默认模型名，选中块用强调色淡底和对勾。搜索无精确匹配时末尾提供「使用自定义模型 `<query>`」，内容溢出时可在浮层右缘滚动；
  - **档位 + 快速模式行**（按选中模型能力动态渲染）：
    - 左侧横向芯片组：`默认` + 当前模型支持的 `Efforts`（`fsSmall`、`rRow`，选中 `tint` 底 + `Accent` 文字）；切换模型时若原档位不在新列表内自动回退默认；
    - 右侧 `iconBolt`（新增描边图标到 [icons.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/icons.go)）+ 「快速」切换芯片，仅当 `OptionSupportsFast(list, opt, eff)` 为真时显示；遵循本机默认态展示，用户未点选时保持 `Fast == nil`，点选后才显式覆盖 `true/false`；
  - **可选初始提示词区**：紧凑多行 `fieldArea`（支持 `⌘↩` 启动；弹窗复用模式可隐藏提示词区与底部启动按钮）；
  - **底部操作栏**：有自定义配置时左侧给「恢复默认」，右侧主按钮 `accentButton`「启动终端 ↩」。

### 3. 双栏菜单、MyGo 焦点与防误触机制
- **规避 `popMenu` 双遍 `build` 冲突**：自定义子面板渲染回调**仅在绘制遍调用一次**，绝不在 `acted` 触发遍重复执行（防 `Tester` 重复 Key panic）。
- **左栏行结构**：主区为 `agentIcon` + Agent 名称 + 已自定义配置摘要（`ui.Row(c).Gap(6)` 排布模型名、档位与 `iconBolt`，不用中点串/Emoji），点击直接用该 Agent 的记忆配置启动。左栏显示上次保存的配置，右栏里的修改点启动后才写入记忆；关闭整个菜单丢弃草稿。行尾为 `iconChevron` 展开槽。
- **定时悬停展开与斜移宽限**：在 `menuState` 记录 `(hoverSeq, hoverSince)`，每帧计算剩余时间 `rem := delay - time.Since(hoverSince)` 并调 `c.After(rem)` 预约重绘：
  - 移入 `>` 槽立即展开，移入整行停顿 ~160ms 自动展开；
  - 已展开右栏时移入左栏相邻行等待 ~220ms 切换，进入右栏区域取消计时；
  - **输入锁定**：当搜索框或提示词框聚焦或有非空文本时，悬停左栏其他行不切换右栏。
- **独立 `Esc` 拦截与快捷键隔离**：
  - 右栏 `Overlay` 根容器率先调用 `rightPanel.OverlayShortcut(0, ui.KeyEscape)` 消费 `Esc`：菜单模式下收起右栏并 `leftPanel.Focus()`，对话框模式下只收起模型浮层而不关闭外层 `ui.Modal`；
  - 当搜索框或提示词框聚焦时屏蔽菜单级 `←`、`Space`、`↑/↓` 抢占，普通打字与编辑不受干扰。
- **远端只读查看模式（Viewer）门控**：`menuItem.disabled == true` 时禁止悬停或方向键展开子面板；`!a.request().canWrite()` 时隐藏或禁用 `+`、空工作区启动卡片与聊天新建入口，不发写请求、不报门禁错。

### 4. 全部桌面入口接入清单
1. **标签栏 `+`**（[view.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/view.go#L1762-L1782) `newTerminalButton`）：双栏自动展开浮层；普通终端保持 `⌘T`、无 `>`。
2. **侧栏工作区右键菜单**（[view.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/view.go#L1151-L1165) `workspaceMenu`）：各 Agent 项接入同款右侧自动展开浮层（`!writable` 时禁展开）。
3. **空工作区启动卡片**（[view.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/view.go#L2175-L2198) `launchTile`）：外层相对定位容器**并列承载**整卡本体按钮（点击直接按记忆/默认启动，副标在已自定义时用 `Row.Gap(6)` 显示配置摘要）与右上角 `Absolute().Top(6).Right(6)` 的 `compactBox()` 配置按钮（悬停可见，避免冒泡触发整卡点击），卡片同时支持右键弹出同一浮层；ZCode 与普通终端无配置按钮。
4. **聊天侧栏 `+` 与快捷启动**（[chat.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/chat.go#L91-L125)）：用按主机保存的聊天默认配置启动。没有可用默认值时，复用 Agent 菜单和模型浮层，点「设为默认并启动」后保存；右键「聊天默认模型」只保存。左栏显示已保存的配置，编辑中的模型和档位留在右侧。
5. **新建工作区弹窗**（[view.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/view.go#L2771-L2852) `newWorkspaceDialog`）：打开时从 `a.state.AgentLaunch` 拷贝初值到弹窗局部草稿，点击配置行弹出无提示词版浮层；**点取消不落盘**；提交时带 `model/effort/fast` 传给 `workspace.create` 并更新全局记忆。
6. **任务派发弹窗**（[tasks.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/tasks.go#L907-L983) `dispatchDialog`）：打开时按 Agent 从全局记忆拷贝初值到弹窗局部映射，每个勾选的非 ZCode Agent 显示紧凑配置芯片可独立调整；**仅作本次派发覆写，不覆盖标签栏 `+` 的日常主会话记忆**；提交时逐个随 `task.start` 透传。
7. **飞书设置页**（[lark.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/lark.go#L1214-L1490)）：匹配模型时同时核对 `opt.ID` 与 `opt.Aliases`，确保既有短别名配置无回归且展示具体版本号。

---

## 四、手机端交互与 UI 设计

严格遵守 [docs/mobile-design.md](file:///Users/dengbo/Desktop/AI/Apps/posse/docs/mobile-design.md)（`theme.dart` token、`Reicons` 图标、间距阶梯 `[0, 2, 4, 6, 8, 10, 12, 14, 16, 20, 24, 32]`、全部文案入 `app_en.arb` / `app_zh.arb` 并跑 `fvm flutter gen-l10n`）。

### 1. 数据层、缓存隔离与本地记忆
- 新增 `mobile/lib/workspace/agent_models.dart`：定义 `AgentModelList` / `AgentModelOption` / `AgentModelVariant` 与 Cursor 分组反查逻辑（与 Go 端完全对称）。
- 在 `PosseAppModel`（[app_state.dart](file:///Users/dengbo/Desktop/AI/Apps/posse/mobile/lib/app_state.dart)）增加：
  - 将模型目录缓存与 `supportsModels` 能力标记**绑定在当前 `PhoneRpc` 实例上**（切电脑或同电脑升级常驻进程原地重连 `now != seen` 时自动清空重建）；优先从 `status.get` 的 `hostCapabilities.contains('models')` 读取能力位，兜底拦截 `missingMethod`。
  - 在 `AppSettings`（`app_state.dart:176`，补齐 `toJson`/`fromJson`）新增 `agentLaunchPrefs` 按 Agent 持久化 `{model, modelLabel, effort, fast}`。

### 2. 新建会话面板改造（[new_session.dart](file:///Users/dengbo/Desktop/AI/Apps/posse/mobile/lib/workspace/new_session.dart)）
- **Agent 选择栏**：改为横向滚动定宽卡片列（`SingleChildScrollView(scrollDirection: Axis.horizontal)`），适配 6 家 Agent + 普通终端。
- **模型选择行**（仅非 ZCode 且当前 `PhoneRpc` 支持模型能力时显示）：
  - `Section` + `RowTile` 显示当前模型名（或「默认」），打开面板异步预加载当前选中 Agent 的模型目录；
  - 点击前先调用 **`FocusManager.instance.primaryFocus?.unfocus()`**（避免下层 `_prompt` 与上层搜索框抢焦点引起软键盘高度抖动），再弹出全宽 `ModalBottomSheet`（带搜索框、`Reicons.refresh` 刷新、首项「默认」、具体版本列表、无精确命中时的自定义模型入口）。
- **思考深度与快速模式区**：
  - `Wrap`（间距严格取 `6` / `8`）展示「默认」+ 当前模型支持的档位芯片（选中用 `c.tint` 底 + `c.accent` 字，禁用实心强调色底）；
  - 当前 `(模型, 档位)` 支持快速模式时，同行末尾附 `Reicons.bolt` + 「快速」开关芯片（在 `reicon_data.dart` 新增归一化 `scale(0.9)` + `stroke-width="1.667"` 描边闪电图标并加入 `reicon_test.dart` `upgraded` 列表，不含 `<mask`/`clip-path`）；
  - 电脑不支持模型能力时，完全隐藏模型/档位/快速区且 `createTerminal` 不发送 `model/effort/fast`。

---

## 五、分阶段实施顺序与验收标准

### 实施顺序
1. **阶段 1（后端核心、存储与协议）**：`internal/agent`（Claude `list_models` 探测 + `Aliases` + 原子写盘 `claudeSettingsFor`、Codex `service_tiers` + `toml` 解析 + `service_tier=""`、Cursor 全后缀/倒装 `-thinking` 聚合与默认变体精确反查、`Model.Fast` / `IsZero`）→ `internal/errtext/zh.go` → `internal/store/task.go`（`fast` 列迁移）→ `internal/daemon`（`models.go`、`terminal.go`、`workspace.go`、`task.go`、`mobile.go`）→ `internal/rpc`（`desktop.go`、`remote.go`）→ `internal/cli` → `internal/mobile`（`posse.models.v1`、`agent.models` 异步超时与 `createTerminal` 透传）。
2. **阶段 2（桌面端浮层与全入口）**：`uistate.go` + `app.go`（`cloneAgentLaunch` 深拷贝）→ `icons.go`（`iconBolt`）→ `agentlaunch.go`、`menu.go` 独立 `Overlay` / `Esc` 拦截 / 防误触定时 → 接入 `newTerminalButton`、`workspaceMenu`、`launchTile`、`chat.go`、`newWorkspaceDialog`、`dispatchDialog`、`lark.go`（同批补齐 `locales/{en,zh-Hans}.json` 并跑 `go tool mygo generate`）。
3. **阶段 3（手机端协议与界面）**：`rpc.dart`、`app_state.dart`（`PhoneRpc` 级缓存 + `AppSettings`）、`reicon_data.dart` + `reicon_test.dart`、`agent_models.dart`、`new_session.dart`、`app_{en,zh}.arb` + `fvm flutter gen-l10n`。
4. **阶段 4（全量验证、离屏预览与文档）**：补全 Go 与 Flutter 单测/并发竞态测/Widget 测试、离屏预览深浅主题核对、更新 `docs/features/ui.md`、`docs/features/agents.md`、`docs/features/mobile.md`。

### 验收清单
- **Go 侧**：
  - `internal/agent`：Claude `list_models`（含 `disabled`/`default`/`supportsFastMode`/`Aliases`/过滤脏 `modelSettings`/企业策略重试回退）、原子写 `claude-hooks*.json` 与 `Fast==nil` 不写 `fastMode`、Codex `service_tiers` + `config.toml` + `service_tier=""`、Cursor 160+ 异形后缀（`-none`/`-minimal`/`-extra-high`/`-<effort>-thinking`/部分档位缺 `-fast`）聚合与反查、ZCode `!IsZero()` 拦截；
  - `internal/errtext`：`TestFormatsStillInSource` 全绿；
  - `internal/store` & `internal/daemon`：`tasks.fast` 迁移与 `task retry` 继承、Claude 缓存回退、`agent.models` 远端白名单与 `RemoteFeatures`；
  - `internal/mobile`：`posse.models.v1` 能力门控、`hostCapabilities` 宣告、`agent.models` 超时取消、`createTerminal` 参数校验与透传；
  - `internal/app`：`go test -race ./internal/app`（含 `AgentLaunch` 并发落盘）、样式/多语言守卫（`TestNoLiteralType`、`TestSpacingScale`、`TestColorsInPalette`、`TestElevationAndLines`、`TestNoChineseLiterals`、`TestCatalogGenerated`、`TestCatalogKeysUsed`）、双栏浮层/输入锁定/分层 `Esc`/Viewer 门控/旧远端降级不弹 `a.err` 单测，以及 `POSSE_PREVIEW_DIR=/tmp/posse-preview go test ./internal/app -run TestPreview` 离屏预览检查；
  - 全量命令：`go vet ./... && env -u GIT_TRACE2_EVENT -u GIT_TRACE2_ENV_VARS go test ./... && go tool mygo vet && go tool mygo i18n check`。
- **手机端**：
  - `mobile/test`：`agent_models` 解析与反查单测、`new_session` Widget 测试（含支持/不支持 `models` 能力电脑、切连接/重连清缓存、嵌套 BottomSheet 收焦点、窄屏滚动、模型搜索、档位/快速动态联动、ZCode 隐藏、记忆持久化）；
  - 全量命令：`fvm flutter analyze && fvm flutter test`（含 `design_rules_test.dart`、`l10n_test.dart`、`reicon_test.dart`）。
