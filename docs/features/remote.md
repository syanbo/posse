# SSH 远程工作区

最左侧全局导航栏（本机 `>_` 下方）与快捷键 `⌃⌥H` 接入本机和配置里的远端主机：可添加、编辑、连接、查看、自动或显式接管与断开。连接使用 SSH 认证、远端 Posse 发现、自动推送无头服务端、Unix socket 转发与实际 daemon 能力检查；桌面文件、会话媒体、历史与 Git 读写、文件夹批量上传下载、远端终端复制/拖入文件上传及多桌面并发协作均已接入目标服务，任何误调的旧本机 Git 闭包仍由防御性 `git.write` 门禁拦截。

## 配置与诊断

目标主机支持 **macOS（`darwin/arm64`、`darwin/amd64`）与 Linux（`linux/amd64`、`linux/arm64`，要求 glibc ≥ 2.28，如 Debian 10+、Ubuntu 18.10+、RHEL/Rocky 8+、Fedora；暂不支持 musl/Alpine）**，只需开启系统 SSH，**不再要求目标机预先安装或打开 `Posse.app`**。主 Mac 点击远端主机、或执行 `posse remote install <host>` / `posse remote check <host> --install` 时，若目标机尚未安装 Posse，会复用同一条已认证的 SSH 连接自动推送轻量无头服务端（`posse` + `libghostty-vt.dylib` / `libghostty-vt.so`）到目标机 `$POSSE_HOME/server/versions/<版本>-<摘要>/`、原子切换 `current` 符号链接并拉起常驻进程；已安装 `Posse.app` 的目标 Mac 继续直接复用。

```sh
posse remote add office office-mac
posse remote add linux-box dev@linux-dev.local
posse remote add studio user@studio.local --port 22 --home '~/.posse' --executable '/Applications/Posse.app/Contents/MacOS/Posse'
posse remote list
posse remote install office [--file build/server/posse-server-<版本>-darwin-arm64.tar.gz] [--launchd]
posse remote install linux-box [--file build/server/posse-server-<版本>-linux-amd64.tar.gz] [--systemd]
posse remote check office [--start] [--install]
```

- **SSH 认证与隔离**：目标可以是 `~/.ssh/config` 的 Host 别名，沿用系统 OpenSSH 的 `IdentityFile`、`ssh-agent`、Keychain、`known_hosts` 和 `ProxyJump`。Posse 默认不转发 `ssh-agent`，不执行配置中的额外 `LocalForward`/`RemoteForward` 或 `LocalCommand`。未知主机弹出指纹确认（默认聚焦取消，点击「信任并连接」才接受），主机密钥变化直接失败；密码和私钥口令仅经本次连接的私有认证通道，不写入配置或日志。安全密钥触摸通知在 SSH 结束时自动撤掉，不关闭后续排队提示。
- **安装、自启与发现**：`remote check` 默认只探测；`--start` 在未运行时拉起；`--install` 在未安装时自动推送并拉起（可 `--file` 指定本机包，或用 `scripts/build-server.sh --os linux --all` 离线构建）；`--batch` 禁止交互认证。`remote install` 显式推送或热升级（运行中自动 `daemon.handoff` 不断终端）；macOS 加 `--launchd` 写 Aqua 会话 `LaunchAgent`，Linux 加 `--systemd` 写 `Type=oneshot` + `KillMode=process` 的 `systemd --user` 单元与定时器（本机用 `posse server install|status|uninstall` 管理；卸载不停止运行中的 daemon；Linux 退出全部 SSH 后继续常驻需 `loginctl enable-linger $USER`）。未指定程序路径时依次查找目标 home 的 `server/current/posse`、`bin/posse`、系统/用户 Applications 的 `Posse.app`、Homebrew 路径与 `~/.local/bin/posse`，均未找到返回 `POSSE_REMOTE_MISSING:<os>:<arch>` 触发自动安装。目标 home 默认 `~/.posse`（解析软链参与身份核对）；远端 socket 须绝对路径、≤ 100 字节且不含 `: [ ] % \ $`。
- **能力握手与自动升级**：诊断来自隧道内 `daemon.info`（版本、构建、`edition`: `full`/`headless`、`managed`、`userHome`、`features`、`home`、`instanceId`、能力列表）。当前 daemon 宣布 `rpc.v1`、`terminal.stream.v1`、`desktop.control.v1`、`files.v1`、`git.v1`；桌面建连要求完整能力集，`remote check` 仅要求 `rpc.v1`。托管 `headless` 节点（`managed=true`）缺必需能力或在重连/健康复用时检测到严格更新的本机包会自动推送并热交接（绝不降级；非托管二进制和完整 `Posse.app` 不自动换包）。
- **连接池与进程清理**：主机配置存本机 `$POSSE_HOME/hosts.json`（0600，按稳定 ID 识别，`remote add --id` 更新，`remote rm` 仅忘配置）。每次连接用独立私有目录与 control socket，不复用外部 master；窗口连接管理器最多缓存 3 台空闲 master，5 分钟回收（复用须配置一致且复查 daemon home 与能力，不暗中重认证）。`openMaster` 退出协程在 `cmd.Wait` 后按 `Setpgid` 进程组回收 `ProxyCommand`/`ProxyJump` 子进程，`Session.Close` 等其完成后再清临时目录。

## 窗口主机入口与管理

- **全局导航与主机详情**：最左侧导航栏在 `>_` 下方平级展示每台远端 SSH 主机磁贴（自定义图标/文字，右下状态点：绿=在线、琥珀=连接中/只读查看、红=报错断开、灰圈=未连接/已断开；拖动排序存 `ui.json` 的 `hostOrder`；右键提供连接/重连/取消连接、断开、主机详情、编辑、移除，异常只读态才显示「接管控制」）。快捷键 `⌃⌥H`（或随处搜索「切换主机」）弹出切换菜单，未配主机时直接开「添加 SSH 主机」。底部状态栏内存按钮左侧的状态芯片仅在无主机、连接/部署中、只读查看或已断开时显示。窗口每秒 `stat` `$POSSE_HOME/hosts.json` 同步 CLI 变动。主机弹窗分「概览 / 连接设置」双页签：概览按需查 `daemon.info`、`daemon.memory`（`memory.v1`，锁外有界统计、只返内核可执行文件短名与路径不泄 argv）与 `server.autostart.status`（`autostart.v1`）；托管无头节点（`autostart.write.v1` + `Writable`）可经 `desktop.call` 调用 `server.autostart.set` 在线开关自启（30 秒超时与跨进程锁，遇 `outcome_unknown` 按原 ref 轮询并以 `server.autostart.status` 对账），并支持手动「检查更新」（仅查本机包或 Ed25519 验签的 `server-<os>-<arch>.json`）与「立即热升级」（上传可取消，进 `daemon.handoff` 后切 60 秒 `WithoutCancel` 预算，新 daemon `adopt` 后自愈 `server/current`，升级期间 pin 住 SSH 会话、抑制断线报错，完成后沿原隧道无感恢复控制）。
- **无感切换与断开**：切走自动释放旧租约、切入无人控制目标自动接管；已有他人控制时进只读查看，显式点击「接管控制」需确认对方名称。主动「断开连接」记入 `ui.json` 的 `disconnectedHosts`，停留在已断开卡片（保留已打开的内存草稿），之后再点磁贴不自动重连直至显式点击「重新连接」。处于远端主机时，**工作区、任务、历史**三个模块侧栏标题右侧显示主机归属标签；切入本机设备页（讨论、全局技能、手机、设置，标题标明「本机」）时本机自动请求控制，关闭或切回远端模块时若未手动断开自动复用池中隧道重连。
- **主机视图隔离**：各主机持有独立视图上下文，切换保留各自未保存文档、草稿、标签与分栏，退出前检查全部上下文的未保存文档。本机界面状态存 `$POSSE_HOME/ui.json`，远端主机状态存本机 `$POSSE_HOME/host-ui/<主机ID摘要>/ui.json`；主题、字体、快捷键与语言共用。本机首次读到空闲 daemon 实例时自动接管（交接遇 `busy` 不消耗机会，完成后自动接管）；心跳失败或接管回复丢失后降为查看，不借切回恢复写入。讨论、局域网协作与讨论附件始终绑定本机 base client，不携带桌面身份。

## 桌面控制与并发协作

- **并发多桌面租约（`desktop.concurrent.v1`）**：`desktop.status/take/heartbeat/release` 管理控制会话。新 daemon 宣告 `desktop.concurrent.v1` 并在 `desktop.status` 返回 `Concurrent: true`，支持多桌面端各自维护独立 15 秒租期、`desktopSequences` 序号窗口与终端连接集，互不抢占、互不踢线，多端默认配色按客户端记录避免深浅主题轮询互盖抖动；连不支持并发的旧 daemon 或旧客户端保留单控制者互斥与「接管控制」语义。
- **单终端尺寸主权与输入门禁**：带桌面身份的 `terminal.attach` 在并发模式下按单终端协商尺寸主权与查询应答权——打开不同终端各自独立驱动 PTY；同看同一终端时首入端为尺寸主权者兼唯一 VT 查询应答者（`AnswerQueries: true`），后入端保持可写（`ReadOnly: false`）但本地网格锁在握手尺寸（`Held: true`，按本机字号 1:1 渲染）并关闭自动 VT 应答，顶部提示条提供「适配此窗口」（`terminal.reclaimSize`）切换主权；主权端离开时自动移交仍在看该终端的另一端。旧 daemon 只读查看模式按远端网格显示、不启动待恢复记录、服务端丢弃输入与改尺寸。桌面输入写期限 250ms，满或取消即断连不重放。无身份旧窗口在有控制端时被拒；CLI 与手机独立入口不受影响。
- **项目排序同步（`project.order.v1`）**：项目列表顺序存目标 SQLite `projects.sort_order`，经 `project.reorder`（`writecoord` 键 `projects:order` 串行）多端同步；本机旧 `ui.json` 的 `ProjectOrder` 在库空时自动一次性迁移，连旧远端回退本机 `ui.json`。
- **已接受写操作与缓存（`desktop.call`）**：项目/工作区/终端/任务/历史恢复、文件保存与废纸篓、Git 写操作等均经 `desktop.call` 携带固定实例、客户端、控制代次与单调序号；服务端在控制锁内接受后脱离连接生命周期（断线、关弹窗、控制转移均不取消），完成前阻止 `daemon.handoff`。同一身份、序号和参数返回缓存结果，参数不同拒绝；结果缓存上限 128 条、总计 4 MiB、单条 256 KiB、保留 10 分钟（运行中不回收）。客户端写操作先 `Prepare` 固定操作 `ref` 再 `Execute`；回复丢失只返回 `outcome_unknown` 并按原 `ref` 查 `desktop.operation`/`desktop.operations`，绝不自动重发。`desktop.operation.cancel` 由当前控制身份取消原 `ref`，回执不等于完成或回滚。
- **只读查看白名单与请求绑定**：查看身份只放行明确只读清单（live 终端 `show`/`read`/`wait`、工作区与用量快照、历史列表/搜索/详情、文件与 Git 读取、`agent.models` 等），不隐式恢复终端、不改源文件、不触发后台在线用量查询。所有窗口动作（终端、项目/工作区、改名、收回手机尺寸、历史恢复、目标目录选择弹窗）在派发或开确认框前固定主机 Client 与控制代次，切主机或身份变化后旧确认与迟到回调作废。
- **草稿工作区与历史**：草稿目录由目标 `daemon.status.chat` 返回已有路径与工作区 ID，`chat.ensure` 在桌面写门禁内按需建目录并登记项目；远端只读查看不渲染空草稿行，不把远端路径交给本机访达。支持 `history.index.v1` 的目标允许控制端调用 `history.index` 手动同步；历史删除经 `history.trash` 走无界面废纸篓适配并核对会话路径与运行状态；恢复请求携带文件路径避免同 ID 误选；助手 Markdown 图片走目标资源服务。

## 写入协调（`writecoord`）

目标 daemon 将项目/工作区增删改移合、任务建 worktree、手机切分支、`files.save`/`files.trash` 以及全部桌面 Git 写操作统一纳入 `internal/writecoord`：

- 路径按实际软链目标解析，父子目录互斥；同一 Git `common-dir` 的多个 worktree 共用仓库键；项目登记修改持独占键，仓库级操作持项目共享键，不同仓库可并行。
- 多资源一次申请，冲突排队、等待可取消，不留空闲锁；拿锁后重查项目/工作区登记、仓库身份及点击时基线，不符返回 `conflict`（`Started=false`）且不改现场。
- 文件保存除独占目标路径外共享占用途中经过的软链条目，与删除链接或父目录互斥。
- CLI 与手机工作区写入虽不需桌面控制权，同样登记在交接/退出门禁内（阻止 `handoff`，交接新 daemon 拿 `possed.lock` 前拒绝）；worktree setup 脚本在释放资源锁后执行以防死锁。外部进程/编辑器不参与该锁。

## 目标文件与会话媒体服务

- **目标文件服务**：涵盖 `files.stat`、`files.readDirs`、`files.readRange`、`files.resourceRange`/`resourceVersion`、`files.list`/`search`、`files.symbols`/`definition`、`files.version`/`save`、`files.entry`/`trash`、`files.mkdir`、`files.pasteImage`、`files.pasteFile` 与 HTML 预览的 `posse-preview` scheme。各接口分段、摘要校验、单文件/文件夹传输上限（单文件 50 MiB，文件夹 500 项 / 32 层 / 256 MiB）、预算及条件保存细则见 [文件](files.md)。
- **目标会话媒体（`media.list` / `media.path`）**：桌面查看身份可调用，按 agent、会话 ID 和会话文件位置在目标增量扫描粘贴图片与最近 40 项生成图片/视频（回复 ≤ 4 MiB），为日志内嵌图片或视频缩略图生成目标私有派生文件（0700 目录 / 0600 文件，扫描器最多缓存 8 个，派生文件最多 64 个 / 128 MiB LRU 回收，daemon 退出清理），供窗口经资源分段校验读取。单图与派生缩略图上限 50 MiB，视频缩略图在目标生成不传完整视频本体；远端媒体复制仅写 PNG 到本机剪贴板，视频与「用本机应用打开副本…」先下载校验后打开，不暴露本机访达或拖出远端路径。

## 目标 Git 读写服务

### 读取接口与预算

- **公共约束**：所有目标 Git 读取均须带桌面身份（查看身份可用），查询前后核对规范化 `Root`、`GitDir`、`CommonDir` 的设备号与 inode，禁用 `fsmonitor` 与缺对象自动拉取，不改进程全局 Trace，绝不回退本机同名路径。通用 Git 输出、错误及目录发现元数据共用 4 MiB 读取预算，最终 JSON 上限 4 MiB；超限明确失败，取消终止子进程。带有效 `clean`/`process` 过滤器且已跟踪文件实际命中 `filter` 属性（含递归最多 32 层已初始化子模块）时明确报错，不执行目标过滤器脚本。
- **基础与文件 diff（`git.discover` / `git.status` / `git.branches` / `git.file` / `git.blobRange`）**：`git.status` 的索引清单和 filter 扫描各流式限 32 MiB，同时算出 `IndexID`（`ls-files -s -z` 原始输出 SHA-256）。`git.file` 解析固定 blob OID（空文件、缺失、`unborn` 明确区分），`git.blobRange` 每段 ≤ 1 MiB、单 blob ≤ 50 MiB，客户端核对完整 Git blob SHA-1/SHA-256。
- **日志、详情与追溯（`git.log` / `git.commitFiles` / `git.blame`）**：`git.log` 每批 ≤ 1000 条，分页携带引用 OID 与浅克隆边界基线，变动返回冲突；`git.commitFiles` 返回真实父提交、浅边界标记 `Shallow` 与 `DiffBase`（支持字符编码转 UTF-8）。`git.blame` 限单文件 1 MiB / 10000 行，使用请求级临时 Git 目录借用目标对象库，拒绝 `filter`/`ident`/`working-tree-encoding`，前后核对 HEAD/索引/属性/文件版本。
- **比较、推送预览与冲突预测（`git.compare` / `git.worktreeCompare` / `git.pushPreview` / `git.divergence`）**：
  - `git.compare` 每侧最多 1000 条并标记 `MoreCurrent`/`MoreOther`，前后核对两侧修订与基线。
  - `git.worktreeCompare` 在隔离索引/配置中计算，父仓与子模块扫描总预算 512 MiB（最多 20000 路径、64 仓库、8 层深度、30 秒期限），明确拒绝冲突索引、`skip-worktree`/`assume-unchanged` 及自定义过滤器/diff driver。
  - `git.pushPreview` 只读已有引用（最多 500 条 + `More`），远端 URL 只参与服务内部配置摘要不进错误原文。
  - `git.divergence` 在临时 Git 目录借 alternates 预演合并（输入树 ≤ 20000 路径，单 blob ≤ 8 MiB、去重合计 ≤ 32 MiB，元数据 48 MiB、30 秒期限、单文件 16 MiB、临时目录 64 MiB 监控阈值），返回 `completed`/`not_needed`/`unavailable`（支持 `PreviousBaseline` 返回 `Unchanged`）。

### 写入接口共用契约

桌面 Git 写操作全部通过已接受的 `desktop.call`（客户端 `Prepare` → `Execute`，超时 10 分钟）经目标执行，涵盖 `git.fetch`、`git.push`、`git.update`、`git.branch`、`git.paths`、`git.commit`、`git.stash`、`git.integrate`、`git.history` 与 `workspace.merge`（各命令的参数、基线校验、Git 子命令细节与界面交互见 [Git 界面](git.md)）：

- 请求原始参数上限 16 KiB（含文件正文的 `git.paths`/`git.commit` 限 `files.MaxSize`，说明限 1 MiB），结果上限 128 KiB；`gitx.WithTrace` 隔离每次操作日志，取消/超时按进程组清理后代，流式输出有界收集并净化 URL/SCP/认证字段与远端诊断原文；窗口按主机保留最多 500 项 / 4 MiB 本次运行操作记录（为在途和未知记录预留容量）。
- 一次申请仓库路径、`common-dir`、项目共享键及相关文件锁；锁内复查工作区登记、仓库身份与点击时基线（HEAD OID、`IndexID`、分支/跟踪 OID、文件版本），不符返回 `conflict`（`Started=false`）且不改现场；开始后失败、冲突或取消保留现场，不自动 reset/abort。
- 进行中与结果未知占住同仓库及同 `common-dir` 视图，本机旧队列排队等待；另开操作须明确确认并先续跑旧队列。查看端隐藏全部写入口并静默拒绝，不发 RPC、不报 `git.write` 错误；无桌面身份的旧测试窗口保留本机 `gitx` 路径。

## 远端工作区归属与设备能力收口

- **侧栏与工作区删除**：远端侧栏忽略本机访达拖入目录并提示用「添加项目」在目标选目录；右键隐藏本机访达打开、项目图标修改与 agent 痕迹清理。带桌面身份删 worktree 时传 `closeTerminals: true` 调 `workspace.rm`，由目标 daemon 在写锁内验脏后再关终端并删除。
- **任务、用量与防休眠**：任务总览的 worktree 改动统计经只读 `workspace.diff` 在目标获取；`awake.set` 与 `usage.refresh` 纳入桌面写门禁，查看模式隐藏按钮且不发起在线查询。
- **命令速查与文件栏技能**：远端技能与 agent 版本由目标常驻进程查询（Antigravity 含 `--add-dir`）；文件栏「技能」页签经目标文件读取查询工作区 `.grok/.agents/.claude/.cursor/.zcode` 下的 `SKILL.md`，点击在远端文件标签打开。
- **内存浮窗、快速重启与终端链接**：远端内存按钮与浮窗统计远端常驻进程并分列本机窗口；支持 `memory.v1` 的节点经 `daemon.memory` 展示按工作区/终端分组的进程树明细，控制态且宣告 `terminal.restart.v1` 时支持原地「快速重启会话」（`terminal.restart`）。远端终端链接不访问本机 `os.Stat` 或 `~`，卡片仅提供复制路径、在文件标签打开和在文件栏定位。
- **远端 Agent 模型目录（`models.v1`）**：`agent.models` 纳入桌面只读白名单，`RemoteFeatures` 宣告可选 `models.v1`；桌面按主机视图隔离缓存，连未宣告或返回 `CodeUnknown` 的旧节点静默隐藏模型与快速模式且不弹错误条。
- **手机一键接入协作**：版本常量在 `internal/buildinfo`；`remote.Options` 支持 `DisableAutoUpgrade` 与 `Env`（`DaemonSSHEnv` 补齐 `SSH_AUTH_SOCK` 与 `PATH`）。本机在 `$POSSE_HOME/host-mobile-keys.json`（0600，按 `ConnHash` 作废）维护远端公钥映射，供手机端 `posse.remote.v1` 自动去重与原位刷新（详见 [手机端](mobile.md#通过主-mac-接入-ssh-远程机posseremotev1)）。

## 验证

隔离回环 SSH 集成验证使用临时 sshd 配置、临时密钥与高位回环端口，不改动系统远程登录或用户 SSH 配置：

```sh
env -u GIT_TRACE2_EVENT -u GIT_TRACE2_ENV_VARS POSSE_SSH_TEST=1 go test ./internal/remote -count=1
```

真实双 Mac 的 TCC、休眠唤醒、退出登录、外网凭据与手机共存边界仍需真机实网验证。
