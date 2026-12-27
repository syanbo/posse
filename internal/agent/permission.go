package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// agent 的权限档位，照 Orca 的 Agent Permissions：默认跳过审批，启动时带上各家自己的跳过参数。
// 档位存在 $POSSE_HOME/agents.json，每次启动 agent 时读，改了之后新开的 agent 就生效，不用重启常驻进程。
const (
	PermissionSkip     = "skip"     // 跳过审批
	PermissionAsk      = "ask"      // 照各家默认逐项确认
	PermissionReadOnly = "readonly" // 严格只读：拒绝写文件、改代码和非只读命令
)

// SupportsHardReadOnly 报告该 agent 是否具备工具或沙盒层硬只读拦截能力：
// 不具备硬拦截的引擎（grok）不可豁免群聊同目录并发写锁。
func SupportsHardReadOnly(name string) bool {
	switch NormalizeName(name) {
	case "claude", "codex", "antigravity":
		return true
	default:
		return false
	}
}

// SupportsExternalReadOnly 报告该 agent 在外部不可信触发（trust=external）下是否具备敏感路径读拦截能力：
// Codex 默认只读沙箱无 shell 级 PreToolUse 钩子且可读 ~/.zshrc、~/.tccli 等凭据文件，外部只读场景暂不放行。
func SupportsExternalReadOnly(name string) bool {
	switch NormalizeName(name) {
	case "claude", "antigravity":
		return true
	default:
		return false
	}
}

// skipArgs 是各家跳过审批的参数，和 Orca 的 YOLO_TUI_AGENT_ARGS 一致。
var skipArgs = map[string][]string{
	"antigravity": {"--dangerously-skip-permissions"},
	"claude":      {"--dangerously-skip-permissions"},
	"codex":       {"--dangerously-bypass-approvals-and-sandbox"},
	"grok":        {"--permission-mode", "bypassPermissions"},
	"opencode":    {"--auto"},
}

// permissionFlags 是用户手动启动时自己指定权限的参数，带了就不再补：
// Codex 的跳过参数和 -a、-s 同时给会直接报错退出。
var permissionFlags = map[string][]string{
	"claude": {"--dangerously-skip-permissions", "--permission-mode"},
	"codex":  {"--dangerously-bypass-approvals-and-sandbox", "--approve-for-me", "--yolo", "--full-auto", "-a", "--ask-for-approval", "-s", "--sandbox"},
	// 合并 Cursor 后 grok 也认 Cursor 的 --yolo、--force
	"grok":     {"--permission-mode", "--always-approve", "--yolo", "-f", "--force"},
	"opencode": {"--auto"},
}

func settingsPath(home string) string { return filepath.Join(home, "agents.json") }

type agentSettings struct {
	Permissions string   `json:"permissions,omitempty"`
	Disabled    []string `json:"disabled,omitempty"` // 设置里关掉的 agent：菜单不列，常驻进程不启动
	Order       []string `json:"order,omitempty"`    // 设置里拖动排序后的 agent 展示与默认优先顺序
	// RestoreAll 是常驻进程启动时把上次留下的终端全部恢复；默认只列出来，接入时才恢复
	RestoreAll bool `json:"restoreAll,omitempty"`
	// ChatDir 是聊天磁贴的目录，空时用 ~/Posse；只由窗口写，见 chat.go
	ChatDir string `json:"chatDir,omitempty"`
	// WorkerIdleMinutes 是群聊空闲 Worker 自动回收阈值（分钟）；nil 表示默认 30 分钟，0 表示关闭自动回收。
	WorkerIdleMinutes *int `json:"workerIdleMinutes,omitempty"`
	// InlineImages 控制终端内联图片（Kitty 图形协议）与 agy 图形注入；nil 表示默认开启，确保旧配置升级后不静默关闭。
	InlineImages *bool `json:"inlineImages,omitempty"`
	// HistoryRecall 控制托管个人终端访问 history.* 会话历史接口的总开关；默认 false 关闭。
	HistoryRecall bool `json:"historyRecall,omitempty"`
}

// DefaultWorkerIdleTTL 是群聊空闲 Worker 的默认回收阈值（30 分钟）。
const DefaultWorkerIdleTTL = 30 * time.Minute

// WorkerIdleTTL 返回群聊空闲 Worker 的回收阈值；返回 0 表示关闭自动回收。
func WorkerIdleTTL(home string) time.Duration {
	if m := loadSettings(home).WorkerIdleMinutes; m != nil {
		if *m <= 0 {
			return 0
		}
		return time.Duration(*m) * time.Minute
	}
	return DefaultWorkerIdleTTL
}

func loadSettings(home string) agentSettings {
	var s agentSettings
	if b, err := os.ReadFile(settingsPath(home)); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

// saveSettings 先写临时文件再改名，正在启动的 agent 不会读到写了一半的文件。
func saveSettings(home string, s agentSettings) error {
	b, _ := json.Marshal(s)
	tmp := settingsPath(home) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, settingsPath(home))
}

// PermissionMode 读权限档位，没设过或读不出来时是跳过审批。
func PermissionMode(home string) string {
	if loadSettings(home).Permissions == PermissionAsk {
		return PermissionAsk
	}
	return PermissionSkip
}

func SetPermissionMode(home, mode string) error {
	if mode != PermissionAsk {
		mode = PermissionSkip
	}
	s := loadSettings(home)
	s.Permissions = mode
	return saveSettings(home, s)
}

// Disabled 是设置里关掉的 agent。
func Disabled(home string) []string { return loadSettings(home).Disabled }

// SetEnabled 打开或关掉一家 agent，存的顺序和 Known 一致。
func SetEnabled(home, name string, on bool) error {
	s := loadSettings(home)
	s.Disabled = slices.DeleteFunc(s.Disabled, func(n string) bool { return n == name })
	if !on {
		s.Disabled = append(s.Disabled, name)
		slices.SortFunc(s.Disabled, func(a, b string) int { return slices.Index(Known, a) - slices.Index(Known, b) })
	}
	if len(s.Disabled) == 0 {
		s.Disabled = nil
	}
	return saveSettings(home, s)
}

// Order 返回设置里保存的 agent 排序；未设置时返回 nil（沿用 Known 默认顺序）。
func Order(home string) []string { return loadSettings(home).Order }

// SetOrder 持久化设置里的 agent 排序（去重并过滤未知项，其余已知项按 Known 顺序补在末尾）。
func SetOrder(home string, order []string) error {
	clean := make([]string, 0, len(Known))
	for _, raw := range order {
		n := NormalizeName(raw)
		if slices.Contains(Known, n) && !slices.Contains(clean, n) {
			clean = append(clean, n)
		}
	}
	for _, n := range Known {
		if !slices.Contains(clean, n) {
			clean = append(clean, n)
		}
	}
	s := loadSettings(home)
	if slices.Equal(clean, Known) {
		s.Order = nil
	} else {
		s.Order = clean
	}
	return saveSettings(home, s)
}

// ApplyOrder 按 order 重排 names，保留 names 的 nil 语义（未检测完成），未出现在 order 中的项保持相对顺序追加在末尾。
func ApplyOrder(names, order []string) []string {
	if names == nil {
		return nil
	}
	if len(names) <= 1 || len(order) == 0 {
		return slices.Clone(names)
	}
	out := make([]string, 0, len(names))
	for _, raw := range order {
		n := NormalizeName(raw)
		if slices.Contains(names, n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	for _, n := range names {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// SortByOrder 读取 home 下 agents.json 的自定义顺序并重排 names。
func SortByOrder(home string, names []string) []string {
	if home == "" {
		return ApplyOrder(names, nil)
	}
	return ApplyOrder(names, Order(home))
}

// RestoreAll 是重启后是否一启动就恢复上次的全部终端，常驻进程启动时读。
func RestoreAll(home string) bool { return loadSettings(home).RestoreAll }

func SetRestoreAll(home string, on bool) error {
	s := loadSettings(home)
	s.RestoreAll = on
	return saveSettings(home, s)
}

// HistoryRecall 报告是否开启跨会话历史回溯；未配置时默认关闭。
func HistoryRecall(home string) bool {
	if home == "" {
		return false
	}
	return loadSettings(home).HistoryRecall
}

// SetHistoryRecall 持久化跨会话历史回溯开关到 $POSSE_HOME/agents.json。
func SetHistoryRecall(home string, on bool) error {
	s := loadSettings(home)
	s.HistoryRecall = on
	return saveSettings(home, s)
}

// InlineImages 报告是否开启终端内联图片（Kitty 图形协议）；未配置时默认开启。
func InlineImages(home string) bool {
	if home == "" {
		return true
	}
	if v := loadSettings(home).InlineImages; v != nil {
		return *v
	}
	return true
}

// SetInlineImages 持久化终端内联图片开关到 $POSSE_HOME/agents.json。
func SetInlineImages(home string, on bool) error {
	s := loadSettings(home)
	s.InlineImages = &on
	return saveSettings(home, s)
}

// WithoutDisabled 去掉 names 里关掉的 agent；names 为 nil（还没检测完）时原样返回。
func WithoutDisabled(home string, names []string) []string {
	off := Disabled(home)
	if names == nil || len(off) == 0 {
		return names
	}
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(off, n) })
}

// permissionArgs 是启动 name 时拼进 shell 命令的权限参数。
func (l Launcher) permissionArgs(name string) []string {
	return l.permissionArgsFor(name, "")
}

func (l Launcher) permissionArgsFor(name, override string) []string {
	return l.permissionArgsForModel(name, Model{Permission: override})
}

func (l Launcher) permissionArgsForModel(name string, m Model) []string {
	mode := strings.TrimSpace(m.Permission)
	if mode == "" {
		mode = PermissionMode(l.Home)
	} else if mode != PermissionAsk && mode != PermissionSkip && mode != PermissionReadOnly {
		// 非空非法权限值按最保守只读降级，避免 fail-open 回退到全局 skip
		mode = PermissionReadOnly
	}
	if mode == PermissionReadOnly {
		// 显式只读绝不回退用户全局 skip 配置
		switch name {
		case "codex":
			// 必须加 -a never 禁止提权审批（防止 auto_review 自动放行或在后台 TUI 审批框卡死）
			args := []string{"-s", "read-only", "-a", "never"}
			if strings.TrimSpace(m.NotesDir) != "" {
				args = append(args, "--add-dir", Quote(m.NotesDir))
			}
			return args
		case "claude":
			// 保留 Write 交由只读 PreToolUse 钩子按 IsSafeDiscussionWritePath 校验，
			// 使只读角色能安全写 $POSSE_NOTES/discussions/ 草稿，同时禁用原地改写工具。
			return []string{"--disallowedTools", "Edit,MultiEdit,NotebookEdit"}
		default:
			return nil
		}
	}
	if mode == PermissionSkip {
		return skipArgs[name]
	}
	return nil
}

// manualPermissionArgs 同 permissionArgs，但用户自己带了权限参数时不加。
func (l Launcher) manualPermissionArgs(name string, args []string) []string {
	for _, a := range args {
		if a == "--" {
			break
		}
		flag, _, _ := strings.Cut(a, "=")
		for _, f := range permissionFlags[name] {
			if flag == f {
				return nil
			}
		}
	}
	return l.permissionArgs(name)
}
