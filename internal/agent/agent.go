// Package agent 生成各 agent 的启动命令（在启动参数里注入 hooks，不改用户的全局配置），
// 并把 hooks 上报事件映射成状态。
package agent

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// Known 是支持一键启动的 agent（默认顺序：antigravity 优先，可在设置中拖动调整）。
var Known = []string{"antigravity", "claude", "codex", "grok", "opencode"}

// CanJoinDiscussion 要求讨论调度器能判断上一轮何时结束并领取下一轮。
func CanJoinDiscussion(name string) bool { return slices.Contains(Known, name) }

// Launcher 生成 agent 的启动命令；Exe 是 hooks 回调的 posse 可执行文件。
type Launcher struct {
	Exe  string
	Home string
}

// Launch 是一次 agent 启动：在交互式登录 shell 里运行的 argv、原始命令串，以及预先确定的会话 ID。
type Launch struct {
	Argv      []string
	Command   string
	SessionID string
}

// Model 是派发时指定的模型、思考深度与快速模式，为空的项用 agent 自己的默认设置；值原样交给 agent 核对。
type Model struct {
	Name   string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// Fast 控制是否显式覆盖快速模式：nil 沿用 agent 默认设置，true 开启，false 关闭。
	Fast *bool `json:"fast,omitempty"`
	// Worker 表示是 posse task 派出去的 worker：终端前面没人守着，Grok 加 --trust，
	// 不然在没信任过的目录（新建的 worktree）里卡在工作区信任框上，hooks 也还没起作用，不会报待处理
	Worker bool `json:"-"`
	// Permission 可选覆盖全局权限档位（PermissionAsk / PermissionSkip），为空时沿用全局设置。
	Permission string `json:"-"`
	// Sandbox 可选指定执行环境沙箱边界（SandboxReadOnly / SandboxWorkspace / SandboxHost），为空时按 Permission 推导。
	Sandbox string `json:"-"`
	// ExternalApproval 表示工具权限由外部审批端（如飞书卡片）通过 PreToolUse hook 把关：
	// Antigravity 挂入独立的飞书 PreToolUse hook 目录并跳过内置二次确认弹窗，避免飞书点允许后终端再卡住。
	ExternalApproval bool
	// NotesDir 是当前项目 .posse 目录路径，Codex 只读沙盒下通过 --add-dir 放行讨论报告写入。
	NotesDir string `json:"-"`
	// RoleBrief 是独立角色终端在无 SessionStart hook 引擎（Grok）下经 --rules 追加的角色灵魂、记忆与边界说明。
	RoleBrief string `json:"-"`
}

// IsZero 报告是否未指定任何模型、思考深度或快速模式覆盖。
func (m Model) IsZero() bool {
	return strings.TrimSpace(m.Name) == "" && strings.TrimSpace(m.Effort) == "" && m.Fast == nil
}

// NormalizeResumeModel 将来自终端记录、状态栏或历史索引的模型、档位与快速模式规整为可直接传给
// ResumeWithModel 的安全组合：过滤占位名（如 default / <synthetic>）、拆分 agy 档位后缀、
// 去掉该 agent 不支持的独立 effort / fast 字段，避免恢复时触发参数冲突。
func NormalizeResumeModel(agentName, model, effort string, fast *bool) Model {
	name := NormalizeName(agentName)
	m := strings.TrimSpace(model)
	ef := strings.ToLower(strings.TrimSpace(effort))
	if m == "" || strings.EqualFold(m, "default") || strings.EqualFold(m, "<synthetic>") {
		m = ""
	}
	var fastCopy *bool
	if fast != nil {
		v := *fast
		fastCopy = &v
	}
	switch name {
	case "antigravity":
		fastCopy = nil
		if m != "" {
			if base, suf, ok := SplitAntigravityModelEffort(m); ok {
				m = base
				if ef == "" {
					ef = suf
				}
			}
		}
		if ef != "" && !slices.Contains(agyEfforts, ef) {
			ef = ""
		}
	case "grok":
		// 快速模式写在模型名的方括号里，没有模型时无处可写
		if m == "" {
			fastCopy = nil
		}
	case "opencode":
		fastCopy = nil
		if m != "" {
			if base, vr, ok := SplitOpenCodeModelVariant(m); ok {
				m = base
				if ef == "" {
					ef = vr
				}
			}
		}
		// 思考档位写在 OPENCODE_CONFIG_CONTENT.model 的 #variant 后缀里，没有模型时无处可写
		if m == "" {
			ef = ""
		}
	case "claude", "codex":
	default:
		return Model{}
	}
	return Model{Name: m, Effort: ef, Fast: fastCopy}
}

// ValidateModel 校验某家 agent 与指定模型/思考深度/快速模式的组合是否合法（供配置保存与界面拦截）。
func ValidateModel(agentName string, m Model) error {
	name := NormalizeName(agentName)
	model := strings.TrimSpace(m.Name)
	effort := strings.ToLower(strings.TrimSpace(m.Effort))
	switch name {
	case "antigravity":
		if m.Fast != nil {
			return fmt.Errorf("%s does not support fast mode", name)
		}
		if model != "" && effort != "" {
			if _, suf, ok := SplitAntigravityModelEffort(model); ok && !strings.EqualFold(suf, effort) {
				return fmt.Errorf("model %q conflicts with effort %q", model, effort)
			}
		}
	case "grok":
		if m.Fast != nil && model == "" {
			return fmt.Errorf("grok sets fast mode on a model; choose a model")
		}
		if m.Fast != nil && strings.Contains(strings.ToLower(model), "fast=") {
			return fmt.Errorf("model %q already sets fast mode; leave fast empty", model)
		}
	case "opencode":
		if m.Fast != nil {
			return fmt.Errorf("%s does not support fast mode", name)
		}
		if model == "" && effort != "" {
			return fmt.Errorf("opencode sets effort on a model; choose a model")
		}
		if model != "" && effort != "" {
			if _, vr, ok := SplitOpenCodeModelVariant(model); ok && !strings.EqualFold(vr, effort) {
				return fmt.Errorf("model %q conflicts with effort %q", model, effort)
			}
		}
	}
	return nil
}

// ValidateFastWithCatalog 结合已发现的模型目录校验显式开启 Fast==true 时目标模型是否支持快速模式。
// 模型名为空且目录已知默认模型时按默认项校验；未知自定义模型、未知默认项及显式关闭（Fast==false）放行。
func ValidateFastWithCatalog(agentName string, m Model, catalog *ModelList) error {
	if m.Fast == nil || !*m.Fast || catalog == nil || len(catalog.Models) == 0 {
		return nil
	}
	model := strings.TrimSpace(m.Name)
	if model == "" {
		for _, opt := range catalog.Models {
			if opt.Default || (catalog.DefaultModel != "" && OptionMatchesID(opt, catalog.DefaultModel)) {
				if !opt.FastUnknown && !opt.SupportsFast {
					return fmt.Errorf("model %q does not support fast mode", opt.ID)
				}
				return nil
			}
		}
		return nil
	}
	lookup := model
	switch NormalizeName(agentName) {
	case "antigravity":
		if base, _, ok := SplitAntigravityModelEffort(model); ok {
			lookup = base
		}
	case "opencode":
		if base, _, ok := SplitOpenCodeModelVariant(model); ok {
			lookup = base
		}
	}
	for _, opt := range catalog.Models {
		if OptionMatchesID(opt, lookup) {
			if !opt.FastUnknown && !opt.SupportsFast {
				return fmt.Errorf("model %q does not support fast mode", opt.ID)
			}
			return nil
		}
	}
	return nil
}

// ValidateModelWithCatalog 结合已发现的模型目录校验已知模型是否支持指定思考深度与快速模式；
// 目录未加载或模型不在目录中（自定义模型）时放行，仅校验基础规则。
func ValidateModelWithCatalog(agentName string, m Model, catalog *ModelList) error {
	if err := ValidateModel(agentName, m); err != nil {
		return err
	}
	if err := ValidateFastWithCatalog(agentName, m, catalog); err != nil {
		return err
	}
	if catalog == nil || len(catalog.Models) == 0 {
		return nil
	}
	model := strings.TrimSpace(m.Name)
	effort := strings.ToLower(strings.TrimSpace(m.Effort))
	if model == "" || effort == "" {
		return nil
	}
	lookup := model
	switch NormalizeName(agentName) {
	case "antigravity":
		if base, _, ok := SplitAntigravityModelEffort(model); ok {
			lookup = base
		}
	case "opencode":
		if base, _, ok := SplitOpenCodeModelVariant(model); ok {
			lookup = base
		}
	}
	for _, opt := range catalog.Models {
		if OptionMatchesID(opt, lookup) {
			if len(opt.Efforts) == 0 {
				return fmt.Errorf("model %q does not support reasoning effort", opt.ID)
			}
			for _, ef := range opt.Efforts {
				if strings.EqualFold(ef, effort) {
					return nil
				}
			}
			return fmt.Errorf("model %q does not support effort %q", opt.ID, effort)
		}
	}
	return nil
}

// args 是 agent 启动参数里的模型部分。Grok 的快速模式只能写进模型名的方括号，
// 实测与 --reasoning-effort 同时生效。OpenCode 顶层 TUI 不接受 --model，模型与 variant 改经 OPENCODE_CONFIG_CONTENT 传递。
func (m Model) args(agentName string) ([]string, error) {
	if agentName == "opencode" {
		if err := ValidateModel(agentName, m); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var parts []string
	model := m.Name
	if m.Fast != nil {
		switch agentName {
		case "antigravity":
			return nil, fmt.Errorf("%s does not support fast mode", agentName)
		case "grok":
			if err := ValidateModel(agentName, m); err != nil {
				return nil, err
			}
			model = withModelParam(model, "fast", strconv.FormatBool(*m.Fast))
		}
	}
	if model != "" {
		parts = append(parts, "--model", Quote(model))
	}
	if m.Effort != "" {
		switch agentName {
		case "claude", "antigravity":
			parts = append(parts, "--effort", Quote(m.Effort))
		case "codex":
			v, _ := json.Marshal(m.Effort)
			parts = append(parts, "-c", Quote("model_reasoning_effort="+string(v)))
		case "grok":
			parts = append(parts, "--reasoning-effort", Quote(m.Effort))
		}
	}
	if m.Fast != nil && agentName == "codex" {
		if *m.Fast {
			parts = append(parts, "-c", Quote(`service_tier="fast"`))
		} else {
			// Codex app-server 实测：空字符串清空 service_tier 为 null，可靠覆盖 config.toml 中的 service_tier="fast"
			parts = append(parts, "-c", Quote(`service_tier=""`))
		}
	}
	return parts, nil
}

// withModelParam 把 key=value 加进模型名末尾的方括号：grok-4.7 → grok-4.7[fast=true]，
// grok-4.7[context=256k] → grok-4.7[context=256k,fast=true]。
func withModelParam(model, key, value string) string {
	if strings.HasSuffix(model, "]") && strings.Contains(model, "[") {
		inner := model[strings.LastIndex(model, "[")+1 : len(model)-1]
		sep := ","
		if strings.TrimSpace(inner) == "" {
			sep = ""
		}
		return model[:len(model)-1] + sep + key + "=" + value + "]"
	}
	return model + "[" + key + "=" + value + "]"
}

// ValidateLaunch 无副作用地校验启动参数组合（供建工作区/worktree 前拦截，不写配置文件也不分配会话 ID）。
func (l Launcher) ValidateLaunch(name string, m Model, prompt string) error {
	name = NormalizeName(name)
	if _, err := m.args(name); err != nil {
		return err
	}
	switch name {
	case "claude", "codex", "grok", "antigravity", "opencode":
		return nil
	default:
		return fmt.Errorf("unknown agent %q (known: %s)", name, strings.Join(Known, ", "))
	}
}

func (l Launcher) Launch(name string, m Model, prompt string) (Launch, error) {
	name = NormalizeName(name)
	margs, err := m.args(name)
	if err != nil {
		return Launch{}, err
	}
	var parts []string
	var sessionID string
	switch name {
	case "claude":
		settings, err := l.claudeSettingsForOptions(m.Fast, m.Permission == PermissionReadOnly, m.ExternalApproval)
		if err != nil {
			return Launch{}, err
		}
		sessionID = newUUID()
		parts = []string{"claude", "--settings", Quote(settings), "--append-system-prompt", Quote(notesHint), "--session-id", sessionID}
	case "codex":
		parts = []string{"codex"}
		for _, a := range l.codexArgs() {
			parts = append(parts, Quote(a))
		}
	case "grok":
		// 状态靠 hooks + OSC 7501 + 终端标题；会话 ID 预先指定，并通过 --plugin-dir 注入会话级 hooks
		sessionID = newUUID()
		parts = []string{"grok", "--session-id", sessionID}
		if dir, err := l.writeGrokHooks(); err != nil {
			return Launch{}, err
		} else if dir != "" {
			parts = append(parts, "--plugin-dir", Quote(dir))
		}
		if brief := strings.TrimSpace(m.RoleBrief); brief != "" {
			parts = append(parts, "--rules", Quote(brief))
		}
		if prompt != "" {
			parts = append(parts, "--verbatim")
		}
		parts = append(parts, workerTrust(m)...)
	case "antigravity":
		parts = l.antigravityCommandPrefix()
	case "opencode":
		sessionID = newOpenCodeSessionID()
		var err error
		parts, err = l.opencodeCommandParts(sessionID, m)
		if err != nil {
			return Launch{}, err
		}
	default:
		return Launch{}, fmt.Errorf("unknown agent %q (known: %s)", name, strings.Join(Known, ", "))
	}
	parts = append(parts, margs...)
	if name == "antigravity" {
		args, err := l.antigravityLaunchArgs(m.Permission, m.Sandbox, m.ExternalApproval)
		if err != nil {
			return Launch{}, err
		}
		parts = append(parts, args...)
	} else {
		parts = append(parts, l.permissionArgsForModel(name, m)...)
	}
	if prompt != "" {
		switch name {
		case "antigravity":
			parts = append(parts, "-i")
		case "opencode":
			parts = append(parts, "--prompt")
		}
		parts = append(parts, Quote(prompt))
	}
	cmd := strings.Join(parts, " ")
	if m.Permission == PermissionReadOnly {
		cmd = readOnlyEnvScrubPrefix(l.Home) + cmd
	}
	return Launch{Argv: ShellArgv(cmd), Command: cmd, SessionID: sessionID}, nil
}

// antigravityCommandPrefix 返回启动 agy 时的命令前缀。
// 终端内联图片开启时使用命令级 POSIX 展开（无冒号 -），仅在用户未显式定义 AGY_CLI_GRAPHICS 时设为 kitty，
// 且退出跌落到交互式 shell 后不污染后续环境。
func (l Launcher) antigravityCommandPrefix() []string {
	if InlineImages(l.Home) {
		return []string{`AGY_CLI_GRAPHICS="${AGY_CLI_GRAPHICS-kitty}"`, "agy"}
	}
	return []string{"agy"}
}

// Resume 生成继续某个历史会话的启动命令，hooks 的注入方式与 Launch 相同。
// dir 是会话原来的目录：claude 按目录查找会话，必须回到原目录才能恢复。
func (l Launcher) Resume(name, sessionID, dir string) (Launch, error) {
	return l.ResumeWithModel(name, sessionID, dir, Model{})
}

// ResumeWithModel 与 Resume 相同，同时保留指定的模型/思考深度/快速模式以及权限/只读/飞书审批与放行目录选项。
func (l Launcher) ResumeWithModel(name, sessionID, dir string, m Model) (Launch, error) {
	name = NormalizeName(name)
	if sessionID == "" {
		return Launch{}, fmt.Errorf("session id required")
	}
	margs, err := m.args(name)
	if err != nil {
		return Launch{}, err
	}
	var parts []string
	switch name {
	case "claude":
		settings, err := l.claudeSettingsForOptions(m.Fast, m.Permission == PermissionReadOnly, m.ExternalApproval)
		if err != nil {
			return Launch{}, err
		}
		// 恢复后沿用原会话 ID，hooks 上报的也是它
		parts = []string{"claude", "--settings", Quote(settings), "--append-system-prompt", Quote(notesHint), "--resume", Quote(sessionID)}
		parts = append(parts, margs...)
	case "codex":
		parts = []string{"codex"}
		for _, a := range l.codexArgs() {
			parts = append(parts, Quote(a))
		}
		parts = append(parts, margs...)
		parts = append(parts, l.permissionArgsForModel(name, m)...)
		parts = append(parts, "resume", Quote(sessionID))
	case "grok":
		parts = []string{"grok", "--resume", Quote(sessionID)}
		if dir, err := l.writeGrokHooks(); err != nil {
			return Launch{}, err
		} else if dir != "" {
			parts = append(parts, "--plugin-dir", Quote(dir))
		}
		if brief := strings.TrimSpace(m.RoleBrief); brief != "" {
			parts = append(parts, "--rules", Quote(brief))
		}
		parts = append(parts, workerTrust(m)...)
		parts = append(parts, margs...)
	case "antigravity":
		parts = append(l.antigravityCommandPrefix(), "--conversation", Quote(sessionID))
		parts = append(parts, margs...)
	case "opencode":
		var err error
		parts, err = l.opencodeCommandParts(sessionID, m)
		if err != nil {
			return Launch{}, err
		}
	default:
		return Launch{}, fmt.Errorf("cannot resume %q sessions", name)
	}
	// codex 的已经加在 resume 子命令前面
	switch name {
	case "antigravity":
		args, err := l.antigravityLaunchArgs(m.Permission, m.Sandbox, m.ExternalApproval)
		if err != nil {
			return Launch{}, err
		}
		parts = append(parts, args...)
	case "codex":
	default:
		parts = append(parts, l.permissionArgsForModel(name, m)...)
	}
	cmd := strings.Join(parts, " ")
	if m.Permission == PermissionReadOnly {
		cmd = readOnlyEnvScrubPrefix(l.Home) + cmd
	}
	if dir != "" {
		cmd = "cd " + Quote(dir) + " && " + cmd
	}
	return Launch{Argv: ShellArgv(cmd), Command: cmd, SessionID: sessionID}, nil
}

// workerTrust 给 posse task 派出去的 Grok worker 加 --trust：终端前面没人守着，
// 在没信任过的目录（新建的 worktree）里会卡在工作区信任框上。
func workerTrust(m Model) []string {
	if m.Worker {
		return []string{"--trust"}
	}
	return nil
}

func (l Launcher) hookCommand(agentName, event string) string {
	return Quote(l.Exe) + " hook " + agentName + " " + event
}

// hook 是同步调用的，每个都要拉起一次 posse：只订阅改状态用得上的事件。
// 不订阅 SubagentStart：后台子 agent 不发它，还在跑的子 agent 以 Stop 的 background_tasks 为准。
var claudeEvents = []string{
	"SessionStart", "UserPromptSubmit", "PreToolUse", "PermissionRequest", "PostToolUse", "PostToolUseFailure",
	"Notification", "Stop", "StopFailure", "SubagentStop", "PostCompact", "SessionEnd",
}

// claudeSettings 写出只含 posse hooks 的 settings 文件，经 --settings 与用户配置合并。
// 不设 async：异步 hook 可能乱序到达。
func (l Launcher) claudeSettings() (string, error) {
	return l.claudeSettingsFor(nil)
}

// claudeSettingsFor 按可选 fastMode 写出对应的合并 settings 文件，仍只传单个 --settings，
// 避免覆盖 hooks 或修改用户 ~/.claude/settings.json；未显式指定 fast 时不写 fastMode，避免锁死会话内 /fast。
func (l Launcher) claudeSettingsFor(fast *bool) (string, error) {
	return l.claudeSettingsForOptions(fast, false, false)
}

// claudeSettingsForOptions 在只读模式下将 PreToolUse matcher 放宽到 "*" 并写入独立文件，
// 防止用户 ~/.claude/settings.json 中的 permissions.allow 绕过 PermissionRequest；
// 在外部审批模式下将 PermissionRequest 超时拉长到 200 秒，盖过常驻进程 3 分钟的群聊/飞书审批窗口。
func (l Launcher) claudeSettingsForOptions(fast *bool, readOnly, externalApproval bool) (string, error) {
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	type group struct {
		Matcher string    `json:"matcher,omitempty"`
		Hooks   []handler `json:"hooks"`
	}
	hooks := map[string][]group{}
	for _, ev := range claudeEvents {
		// PermissionRequest 要能挂起等外部决定：普通终端盖过手机 30 秒，群聊/飞书外部审批盖过 180 秒窗口。
		timeout := 5
		if ev == "PermissionRequest" {
			timeout = 40
			if externalApproval {
				timeout = 200
			}
		}
		g := group{Hooks: []handler{{Type: "command", Command: l.hookCommand("claude", ev), Timeout: timeout}}}
		switch ev {
		// PreToolUse：只读角色用 "*" 全工具硬拦截；非只读角色覆盖 AskUserQuestion 与文件写工具（供 Role.WritePaths 校验，放行时静默不绕过审批）。
		case "PreToolUse":
			if readOnly {
				g.Matcher = "*"
			} else {
				g.Matcher = claudeAskTool + "|Write|Edit|MultiEdit|NotebookEdit"
			}
		case "PermissionRequest", "PostToolUse", "PostToolUseFailure":
			g.Matcher = "*"
		}
		hooks[ev] = []group{g}
	}
	doc := map[string]any{"hooks": hooks}
	// 套餐用量只出现在 statusLine 的输入里，注入 posse statusline 转给常驻进程。--settings 里的
	// statusLine 会盖掉用户自己的，所以沿用用户的其余字段（refreshInterval、padding），
	// 由 posse statusline 替它跑原来的命令；用户设置读不出来时不注入，免得把它的状态行弄没
	if user, ok := UserStatusLine(); ok {
		sl := map[string]any{}
		for k, v := range user {
			sl[k] = v
		}
		sl["type"], sl["command"] = "command", Quote(l.Exe)+" statusline"
		doc["statusLine"] = sl
	}
	name := "claude-hooks"
	if fast != nil {
		doc["fastMode"] = *fast
		if *fast {
			name += "-fast"
		} else {
			name += "-nofast"
		}
	}
	if readOnly {
		name += "-readonly"
	}
	if externalApproval {
		name += "-approval"
	}
	name += ".json"
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(l.Home, name)
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return path, nil
	}
	return path, writeFileAtomic(path, b, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".posse-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// claudeUserSettings 是 Claude 的用户级设置文件，测试里换掉。
var claudeUserSettings = func() string {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	return filepath.Join(dir, "settings.json")
}

// UserStatusLine 是用户级设置里的 statusLine，没配时为空；设置文件读不出来时 ok 为 false。
func UserStatusLine() (sl map[string]any, ok bool) {
	b, err := os.ReadFile(claudeUserSettings())
	if os.IsNotExist(err) {
		return nil, true
	}
	var s struct {
		StatusLine map[string]any `json:"statusLine"`
	}
	if err != nil || json.Unmarshal(b, &s) != nil {
		return nil, false
	}
	return s.StatusLine, true
}

var codexEvents = []struct {
	name    string
	key     string
	timeout int
	matcher string // 按工具名过滤，空是全部
}{
	{"SessionStart", "session_start", 5, ""},
	{"UserPromptSubmit", "user_prompt_submit", 5, ""},
	// 同 Claude：PreToolUse 只用来认出向用户提问
	{"PreToolUse", "pre_tool_use", 5, codexAskTool},
	{"PermissionRequest", "permission_request", 5, ""},
	{"PostToolUse", "post_tool_use", 5, ""},
	{"Stop", "stop", 5, ""},
	// Codex 把这两个事件的超时限制在 1–3 秒
	{"Interrupt", "interrupt", 3, ""},
	{"SessionEnd", "session_end", 3, ""},
}

// codexArgs 用 -c 注入 hooks，并附上预先算好的信任 hash；
// 未被信任的 hook 会让 Codex 启动时弹出全屏审核。
func (l Launcher) codexArgs() []string {
	var args, state []string
	for _, ev := range codexEvents {
		cmd := l.hookCommand("codex", ev.name)
		cmdJSON, _ := json.Marshal(cmd)
		matcher := ""
		if ev.matcher != "" {
			m, _ := json.Marshal(ev.matcher)
			matcher = "matcher=" + string(m) + ","
		}
		args = append(args, "-c", fmt.Sprintf(`hooks.%s=[{%shooks=[{type="command",command=%s,timeout=%d}]}]`, ev.name, matcher, cmdJSON, ev.timeout))
		key, _ := json.Marshal("/<session-flags>/config.toml:" + ev.key + ":0:0")
		state = append(state, fmt.Sprintf(`%s={trusted_hash="%s"}`, key, codexHookHash(ev.key, ev.matcher, cmd, ev.timeout)))
	}
	return append(args, "-c", "hooks.state={"+strings.Join(state, ",")+"}")
}

// codexHookHash 复刻 Codex 对 hook 定义的指纹：键排序的紧凑 JSON 取 sha256。
// 与 Rust serde_json 一致，不转义 HTML 字符和非 ASCII 字符。设了 matcher 时它也算在指纹里（0.166 用 hooks/list 核对过）。
func codexHookHash(eventKey, matcher, command string, timeout int) string {
	ident := map[string]any{
		"event_name": eventKey,
		"hooks":      []any{map[string]any{"type": "command", "command": command, "timeout": timeout, "async": false}},
	}
	if matcher != "" {
		ident["matcher"] = matcher
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(ident)
	sum := sha256.Sum256(bytes.TrimRight(buf.Bytes(), "\n"))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ShellFallback 返回 agent 正常退出后换回用户交互式登录 shell 的 POSIX sh 片段。
func ShellFallback() string {
	sh := UserShell()
	back := "exec " + Quote(sh) + " -l"
	return `if [ -n "$POSSE_ZDOTDIR" ]; then ZDOTDIR=$POSSE_ZDOTDIR ` + back + `; else ` + back + `; fi`
}

// ShellArgv 在交互式登录 shell 里执行 cmd（加载用户的 rc，如 nvm），结束后换成新的交互式 shell。
// cmd 和后面接的脚本是 POSIX sh 的写法：fish、csh 这类 shell 读不懂，交给 /bin/sh 跑（见 shellFamily）。
func ShellArgv(cmd string) []string {
	sh := UserShell()
	if cmd == "" {
		return []string{sh, "-l"}
	}
	// agent 退出后换回的 shell 也走 posse 的 zsh 集成（POSSE_ZDOTDIR 只在 zsh 终端里有），
	// 在里面手动再敲 claude 照样带 hooks
	return shellScriptArgv(sh, cmd+"; "+ShellFallback())
}

// ShellCommand 在交互式登录 shell 里执行 cmd（加载用户的 rc）后退出，退出码就是 cmd 的。cmd 是 POSIX sh 的写法。
func ShellCommand(cmd string) []string {
	return shellScriptArgv(UserShell(), cmd)
}

// shellScriptArgv 让用户的 shell sh 读完自己的配置后执行 POSIX sh 脚本 script：fish、csh 这类读不懂的交给 /bin/sh。
func shellScriptArgv(sh, script string) []string {
	switch shellFamily(sh) {
	case "fish":
		// 先让 fish 读完自己的配置（PATH、nvm 之类），再把脚本原样交给 /bin/sh：脚本经参数传，不经 fish 的引号规则
		return []string{sh, "-l", "-i", "-c", `exec /bin/sh -c "$argv[1]"`, script}
	case "csh":
		// csh、tcsh 的 -l 只能单独用；-c 时照样读 .cshrc/.tcshrc，脚本同样经 $argv 交给 /bin/sh
		return []string{sh, "-c", `exec /bin/sh -c "$argv[1]"`, script}
	case "other":
		// nushell、xonsh、elvish、PowerShell：传参写法各不相同，直接用 /bin/sh 的登录 shell 跑（读 /etc/profile、~/.profile），
		// 跑完照样换回用户的 shell
		return []string{"/bin/sh", "-l", "-c", script}
	}
	return []string{sh, "-l", "-i", "-c", script}
}

// shellFamily 按 shell 的名字分：posix（sh、bash、zsh 等，也是认不出的默认）、fish、csh（含 tcsh）、
// other（不认 POSIX 语法、也没有统一传参写法的）。
func shellFamily(sh string) string {
	switch filepath.Base(sh) {
	case "fish":
		return "fish"
	case "csh", "tcsh":
		return "csh"
	case "nu", "xonsh", "elvish", "pwsh", "powershell":
		return "other"
	}
	return "posix"
}

func UserShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	if sh := passwdShell(os.Getuid()); sh != "" {
		return sh
	}
	for _, cand := range []string{"/bin/bash", "/usr/bin/bash", "/bin/zsh", "/bin/sh"} {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return "/bin/sh"
}

func passwdShell(uid int) string {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return ""
	}
	defer f.Close()
	want := strconv.Itoa(uid)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) >= 7 && fields[2] == want {
			sh := strings.TrimSpace(fields[6])
			if sh != "" && !strings.HasSuffix(sh, "/nologin") && !strings.HasSuffix(sh, "/false") {
				if info, err := os.Stat(sh); err == nil && !info.IsDir() {
					return sh
				}
			}
			break
		}
	}
	return ""
}

// Quote 用单引号转义，适用于 sh/bash/zsh。
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
