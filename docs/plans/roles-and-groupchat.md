# 角色、工作区群聊与飞书解耦落地方案

## 1. 背景与目标

当前 Posse 的「讨论」「飞书机器人」「工作区终端」存在三处结构性割裂：

1. **缺少「全局角色」层**：讨论成员（`disc_members`）与飞书机器人/群分身（`lark-bots.json` 的 `BotConfig` / `ChatOverride`）各自重复配置名字、职责、Agent、模型、思考深度与工作区，导致大量三态继承复杂度且无法跨处复用。
2. **「讨论」与「工作区」割裂**：讨论独立在顶级模块里，与工作区的代码文件、Git、终端分处两地；而讨论拉起的后台 worker 终端又平级混进工作区项目列表，只有飞书终端单独贴了角标。
3. **飞书反客为主**：飞书每来一个新单聊、群聊或 `/new` 就隐式新建一条 1 人 `[Feishu]` 讨论，无法自然融入多角色群聊，也难以和团队里其他角色协同。

借鉴 OpenClaw 的三层解耦（传输 / 路由 / 认知实体）与「预设职位/角色 + `@` 调度」的直觉交互，结合 Posse 原生工作台与分屏 Tab 的优势，确立 **四层架构**：

```text
Layer 1 · 渠道连接（设置 › 飞书）
  └── 只管账号与传输：lark-cli profile、长连接状态、主人身份、事件与卡片收发

Layer 2 · 渠道绑定（Bindings）
  └── 确定性路由表：飞书单聊 / 飞书群 ──→ 绑定「目标群聊 + 默认接待角色」+ 触发策略
      （消除 ChatOverride 的三态 Agent/Model/Effort/Role 继承）

Layer 3 · 群聊（工作区侧栏置顶分组 → 工作区 Tab）
  └── 承载：所属工作区目录、消息流、多角色按需 @ 协同、过程折叠、局域网多人、同屏对照终端/文件/Git

Layer 4 · 全局角色库（Roles）
  └── 一次定义、全站复用：名称、图标/色标、职责、Agent + 模型 + 档位、权限（只读 / 审批 / 自动）、
      可选默认工作区与只读白名单（ReadOnlyHosts / TrustedScripts）
```

### 已确认产品决策

- **核心命名**：**「角色」**（英文 `Roles` / `Role`），界面采用工牌式卡片展示（名称 + 权限标签 + 一句话职责 + `Agent · 模型`）。
- **「群聊」归属**：原「讨论」升级为「群聊」，置顶放进**工作区侧栏顶部紧跟「草稿」**；点击后在工作区主区域以 **Tab** 形式打开（支持与终端、文件同屏分屏）。
- **全局导航栏**：移除原「讨论」顶级图标，腾出位置放 **「角色」**。
- **后台 worker 终端**：项目侧栏默认隐藏/折叠群聊拉起的后台 worker 终端；需要排障或接管时，从群聊 Tab 点「打开终端」直接在工作区新开/激活对应终端 Tab。

---

## 2. 分阶段实施路线

整个改造分为三个独立可验证的里程碑，逐步交付、每阶段保证 `go test ./...`、`go tool mygo vet`、`go tool mygo i18n check` 与离屏预览全绿。

---

### 阶段一：全局「角色」库（Roles）

先立起核心资产层，不破坏现有讨论与飞书行为。

#### 2.1 数据模型与存储（`internal/store/role.go`）

在主 SQLite 库中新增 `roles` 表（与 `projects`/`discussions`/`lark_bindings` 同库，支持原子排序、热交接与未来外键关联）：

```sql
CREATE TABLE IF NOT EXISTS roles (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	permission TEXT NOT NULL DEFAULT 'ask', -- readonly | ask | skip
	color INTEGER NOT NULL DEFAULT 0,       -- 调色板索引（映射到 app dataColor）
	default_workspace_id TEXT NOT NULL DEFAULT '',
	readonly_hosts TEXT NOT NULL DEFAULT '',   -- JSON []string
	trusted_scripts TEXT NOT NULL DEFAULT '',  -- JSON []string
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
```

- **唯一性与规范**：
  - `id` 使用 `store.NewID("role_")`。
  - `name` 非空（去首尾空白，≤ 40 字符），库内大小写不敏感唯一（为后续 `@角色名` 无歧义路由打基础）。
  - `permission` 枚举：`readonly`（只读）、`ask`（逐项审批）、`skip`（跳过审批）；非法值拒绝。
  - `agent` 留空或为 `agent.CanJoinDiscussion` 允许的 agent；`readonly_hosts` / `trusted_scripts` 复用 `lark.ValidateReadOnlyHost` / `lark.ValidateTrustedScript` 校验规则（或下沉公共校验到 `internal/agent`）。
- **预置角色模板（Presets）**：
  - 提供一键导入 4 个推荐研发角色（幂等：同名已存在则跳过，用户可随意修改/删除），按本机可用 Agent 自动择优：
    1. **架构师**（`readonly`）：拆解需求、评估方案与边界风险，产出清晰可执行的实施计划。
    2. **前端**（`ask`）：实现页面布局、交互细节与视觉一致性，按现有组件规范修改代码。
    3. **后端**（`ask`）：设计数据模型、接口契约与并发安全逻辑，补齐关键单元测试。
    4. **审查官**（`readonly`）：审查代码改动、边界条件、安全隐患与测试覆盖，只提结论不直接改文件。

#### 2.2 Daemon RPC（`internal/daemon/role.go`）

注册以下本机 RPC：
- `role.list`：按 `sort_order` 与创建时间返回全部角色。
- `role.get`：按 `id` 或 `name` 查询单个角色。
- `role.save`：创建或更新角色（含名称冲突校验、参数规范化、只读白名单合法性校验）。
- `role.delete`：删除角色（保留历史讨论成员快照，不级联破坏历史记录）。
- `role.reorder`：原子重排角色顺序（同 `ReorderProjects` 模式）。
- `role.presets`：一键导入推荐预设角色，返回新增列表。

#### 2.3 CLI（`internal/cli/role.go`）

新增 `posse role` 子命令族（均支持 `-h` / `--json`）：
- `posse role list`
- `posse role show <id|name>`
- `posse role add --name ... [--desc ...] [--agent ...] [--model ...] [--effort ...] [--permission readonly|ask|skip] [--workspace ...] [--color N]`
- `posse role edit <id|name> [...]`
- `posse role rm <id|name>`
- `posse role init-presets`

#### 2.4 桌面端「角色」界面（`internal/app/roles.go`）

- 严格遵守 `docs/design.md`（不写字面量颜色、字号、圆角、间距，全走 `style.go` 与 `locales`）。
- **导航入口**：阶段一先新增 `rolesBoardID = "roles"` 与 `iconRole`（工牌/角色单色线框图标），放在全局导航栏下半区（`roles` / `skills` / `mobile`）；阶段二移除 `discBoardID` 后全局导航保持极简对称。
- **页面布局**：
  - 顶栏：页面标题「角色」+ 计数 + 右侧「导入推荐角色」（可选）与主按钮「新建角色」。
  - 主内容区：响应式卡片网格（工牌式卡片）：
    - 卡片顶部细色带（取 `dataColor(t, r.Color)`，只用规范数据色）
    - 角色头像块 + 名称 + 权限小徽标（`只读` 用 `sky` 淡底、`需审批` 用 `honey` 淡底、`自动` 用次要标签）
    - 一句话职责说明（2–3 行截断）
    - 底部元数据：`agentTile` + 模型/档位摘要 + 可选默认工作区标签 + 编辑/复制/删除操作按钮
  - 空状态：居中说明卡片，支持「导入推荐角色」或「新建角色」。
- **新建/编辑表单**：复用 `agentModelPicker`（Agent + 模型 + 档位统一选择，支持保留空 Agent 与无模型目录兜底）、色标选择器（6 档 `dataColor`，索引 `0..5`）、权限分段控件（只读 / 需审批 / 自动）、职责多行输入、可选默认工作区选择器（工作区/项目删除时自动联动置空）。
- **多语言与错误翻译**：
  - 补全 `locales/en.json`、`locales/zh-Hans.json` 并运行 `go tool mygo generate`。
  - 新增错误串同步补进 `internal/errtext/zh.go`。
- **离屏预览验收**：
  - 新增 `internal/app/roles_preview_test.go`（`TestPreviewRoles`：亮/暗色、角色墙网格、空状态、新建/编辑表单）。

---

### 阶段二：「讨论」升级为「群聊」，融入工作区与 Tab 体系

把「讨论」收进工作区，消除双工作台割裂感。

#### 2.5 工作区侧栏「群聊」分组

- 在 [view.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/view.go#L647) 的 `scratchItem(c)` 下方紧接渲染 `groupChatSection(c)`：
  - 标题行：`iconDiscussion` + 「群聊」+ 折叠箭头 + 未读/待回答汇总标 + `+`（新建/加入群聊菜单）。
  - 展开项：按最近活跃排序展示进行中的群聊（归档项折叠在底部或通过菜单/搜索进入）；每行显示群名、来源/项目小标（本机项目、局域网协作、飞书来源）与未读/待回答状态。
  - 远端 SSH 主机隔离：切到远端主机时，工作区侧栏仅显示该远端主机的工作区，不混入本机群聊。
- **全局导航栏迁移**：
  - `globalTiles` 移除 `discBoardID`，更新 `migrateNavigation`（[pinned.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/pinned.go)）清理旧 `ui.json` 里的 `"discussions"`，将 `rolesBoardID` 纳入导航顺序。
  - 快捷键与系统通知点击 `posse-disc:<roomKey>` 改为切到本机工作区并打开/聚焦对应群聊 Tab。

#### 2.6 工作区「群聊 Tab」（`layout.go` + `discussions.go`）

- 参照 `docKeyPrefix = "doc:"`，在 [layout.go](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/app/layout.go#L118) 引入 `discKeyPrefix = "disc:"`（键为 `"disc:" + roomKey`）。
- 群聊 Tab 与终端 Tab、文件 Tab、休眠预览 Tab 共享同一套分栏分割树（`paneNode`），支持：
  - 点击侧栏群聊项 → 若当前工作区已打开则聚焦，否则在焦点格打开群聊 Tab；
  - 左右/上下分屏：一侧开群聊 Tab，另一侧直接开终端 Tab、Diff 或代码文件；
  - 关闭群聊 Tab 仅收起视图，不归档或删除群聊。
- **右侧抽屉互斥**：当焦点格激活的是群聊 Tab 时，右侧面板默认承载群聊详情（成员、摘要、关键消息、搜索），并允许在顶栏切到该群聊对应工作区的文件/Git 栏，避免双右栏挤压。

#### 2.7 工作区侧栏隐藏/折叠群聊后台 worker 终端

- 后端 [terminalInfo](file:///Users/dengbo/Desktop/AI/Apps/posse/internal/daemon/terminal.go#L52) 扩展托管来源信息：
  - `DiscussionID`、`DiscussionTitle`、`MemberName`（或 `RoleName`），同时修正 `Lark` 仅在 `lark_bindings.active = 1` 时为真（退役绑定自动清除活跃飞书标）。
- 项目工作区侧栏渲染终端列表时：
  - 属于群聊的后台 worker 终端默认折叠收纳（仅在存在此类运行中终端时，于该工作区末尾提供极轻的折叠行「群聊后台终端 (N)」，默认收起），不再与用户手动开启的终端平级混排。
  - 从群聊 Tab 点击「打开终端」→ 在对应工作区直接打开/激活该终端 Tab（支持自动分屏到旁栏或当前栏），并在该终端内容区顶部显示轻量提示条：「由群聊《XXX》· 角色 YYY 托管 [回到群聊]」，明确告知边界并支持一键跳回。

#### 2.8 手机端对齐（规划）

- 手机端首页紧跟「草稿」置顶呈现「群聊」分组，复用现有讨论 RPC 与详情页，保持双端心智一致。

---

### 阶段三：打通「角色 + 群聊 + 飞书」

完成四层解耦与自然 `@` 编排闭环。

#### 2.9 群聊接入全局「角色」与自然 `@` 编排

- `disc_members` 增量加列：`role_id TEXT NOT NULL DEFAULT ''`、`permission TEXT NOT NULL DEFAULT ''`、`color INTEGER NOT NULL DEFAULT 0`（兼容老数据与局域网同步）。
- **建群与按需召唤**：
  - 新建群聊只需填标题、选项目/工作区，无需强迫提前手动加成员。
  - 输入框打 `@` 时同时检索「群内成员 + 全局角色库」；选中尚未入群的全局角色并发送时，在 `discussion.post` 同一事务里自动将其加入群聊并排队执行。
- **句中自然 `@` 编排**：
  - 句首 `@A`（或顶部选定接收者）指定接单角色；正文中提及全局或群内其他 `@B`、`@C` 时，上下文自动附上 B、C 的角色 ID/职责，提示接单角色按用户意图经 `posse discussion mention`（或按需先自动入群再 `mention`）链式/并行调度，仍受 `MaxChainDepth / MaxChainRounds` 保护。
- **只读角色权限落地**：
  - `permission == "readonly"` 的角色在拉起 worker 时注入只读模式标记（复用 `internal/agent/readonly.go` 拦截写操作并明确拒绝，同时在系统提示词中声明只读边界）。
  - 调度器（`discussion.go` 的同目录写冲突检查）对只读角色放行并发执行，不触发 `held` 冲突、不强制建 worktree。

#### 2.10 飞书解耦为「渠道连接 + 路由绑定」

- **Layer 1（设置 › 飞书）**：仅保留 `lark-cli` profile 列表、长连接运行状态、主人 OpenID、全局兜底白名单。
- **Layer 2（飞书路由绑定）**：
  - 每个飞书单聊或群聊只绑定：`(botId, chatId) → (discussionKey, defaultRoleId, triggerPolicy, noMention, groupContextCount, sessionMode)`。
  - 彻底移除 `ChatOverride` 中重复的三态 `Agent / Model / Effort / Role` 字段；启动加载旧版 `lark-bots.json` 时自动无损迁移为对应全局角色 + 绑定记录（保留原文件备份或版本字段防重复迁移）。
- **飞书互动体验升级**：
  - 支持将飞书群直接绑定到**已有群聊**，或一键创建标准群聊（去掉硬拼的 `[Feishu]` 英文前缀，在 `discSummary` 增加结构化 `Lark` 来源元信息，侧栏与群成员上展示飞书标识）。
  - 飞书消息默认交给绑定角色处理，该角色可按需在群聊内 `@` 其他角色协同，群内过程留在 Posse 群聊 Tab，最终结论回写飞书卡片。
  - 飞书群内支持直接 `@角色名`（匹配群内或全局角色）精准路由。
  - 飞书 `/new` 改为在当前群聊内重置该角色的 worker 上下文并插入轻量分隔提示，不再不断新建孤岛讨论。

---

## 3. 风险、架构边界与兼容性约束

- **热交接兼容**：不修改 `handoffVersion`，`terminalInfo` 新增字段均为 `omitempty` 可选字段，老窗口/新 daemon 与新窗口/老 daemon 双向兼容。
- **局域网协作兼容**：`roles` 为本机全局资产表，不直接同步；加入群聊的成员快照字段保持原协议结构，旧版房主/加入者不受影响。`Role.Description` 上限按 UTF-8 4000 字节与 `collab` 对齐。
- **历史讨论无损**：已有 `discussions` / `disc_members` / `disc_messages` 全量保留，平滑出现在工作区「群聊」分组中。
- **阶段二关键边界（落地时必处理）**：
  1. **Mirror / 无工作区群聊的容器归属**：`layoutState` 强绑定于非空 `*workspace`。点击群聊项时先切到其绑定的本机工作区；局域网 `Mirror` 或无工作区群聊统一挂入 `chatVirtualID`（草稿容器）再打开 `disc:<roomKey>` Tab，避免 `w == nil` 或右栏 Git/文件串项目；同步改造 `isTermKey`、`paneIDs` 与 `⌘1..9` 快捷键，防止把 `disc:` 键误传给 `terminal.attach`。
  2. **折叠后台 worker 的待审批透出**：当工作区折叠的群聊后台终端内存在 `waiting`（待确认/提问）状态时，自动高亮或展开该折叠行，并在群聊执行卡上提供一键「打开终端确认」入口，避免 `ask` 模式卡死不可见。
- **阶段三关键边界（落地时必处理）**：
  1. **多引擎真实只读隔离**：`permissionArgsFor` 必须显式处理 `readonly`，绝不回退用户全局 `skip`；逐家落实硬只读拦截（Codex `-s read-only` 并放行 `$POSSE_NOTES`、Claude `--disallowedTools` + `PreToolUse`、Antigravity 独立只读 `PreToolUse` deny hook）；对无法在工具层硬拦截写操作的 `cursor` / `grok`，不豁免同目录并发 `held` 写锁。
  2. **Mirror 群聊按需 `@全局角色`**：加入者侧不能单库事务直接写成员，改为先经房主 WebSocket 完成成员注册再发消息的两阶段编排，空 Agent 角色自动填充默认可用 Agent。
  3. **飞书 `thread` 模式、`AllowedUsers` 与 `/new` 游标**：路由表兼容 `sessionMode == "thread"` 的按话题派生绑定，保留原 `AllowedUsers` 触发白名单迁移归属；飞书 `/new` 在同一群聊内重置上下文时，须在成员/绑定上推进上下文起始 `seq` 游标，防止 `discussion.read` 重新灌入 `/new` 之前的旧历史。
- **测试验证**：每阶段独立覆盖 `store` 单测、`daemon` RPC 单测、`cli` 单测、`app` 交互测试与离屏预览检查（亮/暗双主题）。
