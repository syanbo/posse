package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// 用户在 posse 终端的 shell 里自己敲 claude、codex、grok 时，也带上和界面启动一样的 hooks
// （grok 通过会话级 --plugin-dir 注入 hooks，同时为新会话补 --session-id）：
// $POSSE_HOME/bin 里放同名脚本，转给 `posse agent exec`，由它补上参数再换成真正的程序。
// 用户的 .zshrc 常把 ~/.local/bin 等目录插到 PATH 最前面，所以照 Ghostty 的 shell 集成，
// 用 ZDOTDIR 让 zsh 先读 posse 的 .zshenv，在每次出提示符前把 $POSSE_HOME/bin 挪回最前。
// agent 自己跑工具时再调这些命令，环境里有 ShimEnv，原样放过。

// ShimEnv 标记已经过 posse 的同名脚本启动：agent 的子进程再调同名命令时不再补 hooks，
// 免得子进程的状态记到这个终端上。
const ShimEnv = "POSSE_AGENT_SHIM"

// Shimmed 是会放同名脚本的命令和它对应的 agent。Cursor CLI 与 Grok CLI 合并后 cursor-agent、agent
// 都是同一个 grok 程序的入口，由 ShimTarget 在启动时按实际找到的程序确认。
var Shimmed = map[string]string{"claude": "claude", "codex": "codex", "cursor-agent": "grok", "grok": "grok", "agy": "antigravity", "agent": "grok", "opencode": "opencode"}

// ShimTarget 是同名脚本 cmd 找到的程序 real 该按哪个命令补参数：cursor-agent、agent 指向 grok 时按 grok 补，
// 指向别的程序（未升级的旧版 Cursor CLI）时返回空，原样运行。
func ShimTarget(cmd, real string) string {
	if cmd != "agent" && cmd != "cursor-agent" {
		return cmd
	}
	if agentEntry(real) == "grok" {
		return "grok"
	}
	return ""
}

const zshenv = `# Posse 的 zsh 集成，由常驻进程生成，改了会被覆盖。
# 先还原用户的 ZDOTDIR，照常读用户的启动文件；再在每次出提示符前把 $POSSE_HOME/bin 放回 PATH 最前，
# 手动敲的 claude、codex、grok 也带上 Posse 的参数。
if [[ -n "${POSSE_USER_ZDOTDIR-}" && "$POSSE_USER_ZDOTDIR" != "${POSSE_ZDOTDIR-}" ]]; then
  ZDOTDIR=$POSSE_USER_ZDOTDIR
else
  unset ZDOTDIR
fi
[[ -f "${ZDOTDIR:-$HOME}/.zshenv" ]] && source "${ZDOTDIR:-$HOME}/.zshenv"
if [[ -o interactive && -n "${POSSE_HOME-}" ]]; then
  _posse_path() { path=("$POSSE_HOME/bin" ${path:#$POSSE_HOME/bin}) }
  autoload -Uz add-zsh-hook && add-zsh-hook precmd _posse_path
fi
`

// ZshDir 是 posse 的 zsh 集成目录，终端的 ZDOTDIR 指向它。
func ZshDir(home string) string { return filepath.Join(home, "shell", "zsh") }

// ShimDir 是同名脚本所在的目录。
func ShimDir(home string) string { return filepath.Join(home, "bin") }

// WriteShellFiles 写出 zsh 集成和同名脚本，内容没变不重写。exe 是脚本要调用的 posse。
func WriteShellFiles(home, exe string) error {
	files := map[string]string{filepath.Join(ZshDir(home), ".zshenv"): zshenv}
	for cmd := range Shimmed {
		files[filepath.Join(ShimDir(home), cmd)] = "#!/bin/sh\nexec " + Quote(exe) + " agent exec " + cmd + " -- \"$@\"\n"
	}
	for path, content := range files {
		if b, err := os.ReadFile(path); err == nil && bytes.Equal(b, []byte(content)) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// ShellEnv 是终端要多带的环境：只有 zsh 走集成。userZdotdir 是用户原来的 ZDOTDIR。
func ShellEnv(home, shell, userZdotdir string) []string {
	if filepath.Base(shell) != "zsh" {
		return nil
	}
	dir := ZshDir(home)
	return []string{"ZDOTDIR=" + dir, "POSSE_ZDOTDIR=" + dir, "POSSE_USER_ZDOTDIR=" + userZdotdir}
}

// passthrough 是不补 hooks、原样运行的子命令和选项：非交互、管理类的用法。
var passthrough = map[string][]string{
	"agy": {"acp", "agent", "agents", "changelog", "help", "install", "mcp", "mic-serve", "models", "plugin", "plugins", "remote-control", "update",
		"-p", "--print", "--prompt", "-h", "--help", "-v", "--version"},
	"claude": {"mcp", "config", "update", "doctor", "install", "setup-token", "migrate-installer", "plugin", "plugins",
		"-p", "--print", "-v", "--version", "-h", "--help"},
	"codex": {"exec", "e", "login", "logout", "mcp", "mcp-server", "app-server", "completion", "sandbox", "debug",
		"apply", "a", "cloud", "features", "help", "proto", "-V", "--version", "-h", "--help"},
	"grok": {"about", "agent", "agent-host", "ah", "automations", "bedrock", "cloud", "dashboard", "env", "generate-rule", "persist", "rule", "team", "whoami", "clone", "completions", "doctor", "du", "disk-usage", "export", "help", "inspect", "leader",
		"login", "logout", "mcp", "memory", "models", "plugin", "sessions", "setup", "trace", "update", "usage",
		"version", "v", "worker", "worktree", "wrap", "-p", "--prompt-file", "--prompt-json", "--single", "-v", "--version", "-h", "--help"},
	// 注意：opencode 顶层 -p 是 --prompt（TUI 初始提示词），不是非交互 print，不能放进 passthrough。
	"opencode": {"acp", "api", "auth", "debug", "machine", "mcp", "mini", "models", "pair", "plugin", "reload", "run",
		"serve", "service", "session", "stats", "uninstall", "update", "upgrade",
		"--completions", "--wizard", "-v", "--version", "-h", "--help"},
}

// grokResumeFlags 说明用户自己指定了会话（继续哪个，或者新会话的 ID），不再补 --session-id。
var grokResumeFlags = []string{"-c", "--continue", "-r", "--resume", "-s", "--session-id"}

// ManualArgs 给用户手动敲的命令补上 hooks 参数，返回完整参数；不该补时原样返回。
// 不给 Claude 指定 --session-id：用户可能带了 --resume、--continue，会话 ID 由 hooks 报上来。
func (l Launcher) ManualArgs(cmd string, args []string) ([]string, error) {
	if cmd == "agy" {
		return l.manualAntigravityArgs(args)
	}
	skip := passthrough[cmd]
	for _, a := range args {
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			flag, _, _ := strings.Cut(a, "=")
			if slices.Contains(skip, flag) {
				return args, nil
			}
		}
	}
	// 子命令只看第一个不是选项的参数，别处的是提示词
	if i := firstPositional(args); i >= 0 && slices.Contains(skip, args[i]) {
		return args, nil
	}
	var extra []string
	switch cmd {
	case "claude":
		settings, err := l.claudeSettings()
		if err != nil {
			return nil, err
		}
		extra = []string{"--settings", settings}
		// 用户自己给了系统提示时不再追加，免得两个同名参数谁生效说不准
		if !hasFlag(args, []string{"--append-system-prompt", "--append-system-prompt-file", "--system-prompt", "--system-prompt-file"}) {
			extra = append(extra, "--append-system-prompt", notesHint)
		}
	case "codex":
		extra = l.codexArgs()
	case "grok":
		// 新会话补 --session-id 供常驻进程认出会话；同时按会话注入 --plugin-dir hooks，
		// 让 Grok 2.x 触发 transcript 导出与回合状态上报，且不污染用户全局 ~/.grok/hooks/。
		if !hasFlag(args, grokResumeFlags) {
			extra = append(extra, "--session-id", newUUID())
		}
		// Grok 支持多次传 --plugin-dir 合并，仅当已显式包含 Posse hook 目录时跳过；
		// 写盘失败时降级跳过 --plugin-dir，仍保留 --session-id 与权限参数。
		if !hasFlagValue(args, "--plugin-dir", GrokHookDir(l.Home)) {
			if dir, err := l.writeGrokHooks(); err == nil && dir != "" {
				extra = append(extra, "--plugin-dir", dir)
			}
		}
	case "opencode":
		// 未显式指定 --server 时补 --standalone，保证每终端独立服务，防止 OPENCODE_CONFIG_CONTENT 与 POSSE_TERMINAL_ID 串台。
		if !hasFlag(args, []string{"--standalone", "--server"}) {
			extra = append(extra, "--standalone")
		}
	default:
		return args, nil
	}
	extra = append(extra, l.manualPermissionArgs(Shimmed[cmd], args)...)
	return append(extra, args...), nil
}

// isPassthrough 报告 cmd args 是否属于非交互或管理类子命令，不补 hooks 也不改环境变量。
func isPassthrough(cmd string, args []string) bool {
	skip := passthrough[cmd]
	for _, a := range args {
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			flag, _, _ := strings.Cut(a, "=")
			if slices.Contains(skip, flag) {
				return true
			}
		}
	}
	if i := firstPositional(args); i >= 0 && slices.Contains(skip, args[i]) {
		return true
	}
	return false
}

// ManualEnv 返回手动运行 cmd 时需要叠加注入的环境变量（key=value）；不需注入时返回 nil。
// 目前用于：
// - opencode：经 OPENCODE_CONFIG_CONTENT 无侵入加载 Posse 插件与路径说明，并与用户已有值合并；
// - agy：在开启终端内联图片且用户未显式设置 AGY_CLI_GRAPHICS 时注入 AGY_CLI_GRAPHICS=kitty。
func (l Launcher) ManualEnv(cmd string, args, baseEnv []string) ([]string, error) {
	if isPassthrough(cmd, args) {
		return nil, nil
	}
	switch cmd {
	case "agy":
		if !InlineImages(l.Home) {
			return nil, nil
		}
		for _, kv := range baseEnv {
			if strings.HasPrefix(kv, "AGY_CLI_GRAPHICS=") {
				return nil, nil
			}
		}
		return []string{"AGY_CLI_GRAPHICS=kitty"}, nil
	case "opencode":
		// 用户显式连远程/共享 --server 时不覆盖其服务配置
		if hasFlag(args, []string{"--server"}) {
			return nil, nil
		}
		hookDir, err := l.writeOpenCodeHooks()
		if err != nil {
			return nil, err
		}
		var instructions []string
		if notesPath, err := l.writeOpenCodeNotes(); err == nil && notesPath != "" {
			instructions = append(instructions, notesPath)
		}
		var existing string
		for _, kv := range baseEnv {
			if v, ok := strings.CutPrefix(kv, "OPENCODE_CONFIG_CONTENT="); ok {
				existing = v
			}
		}
		merged, err := BuildOpenCodeConfigContent(existing, hookDir, "", instructions)
		if err != nil || merged == "" {
			return nil, err
		}
		return []string{"OPENCODE_CONFIG_CONTENT=" + merged}, nil
	default:
		return nil, nil
	}
}

// hasFlag 报告 args 里有 flags 中的某个选项（含 --x=v 的写法），-- 之后的不算。
func hasFlag(args, flags []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		flag, _, _ := strings.Cut(a, "=")
		if slices.Contains(flags, flag) {
			return true
		}
	}
	return false
}

// hasFlagValue 报告 args 里是否已传过取值等于 want 的 flag（含 --flag=v 与 --flag v），-- 之后的不算。
func hasFlagValue(args []string, flag, want string) bool {
	if want == "" {
		return false
	}
	want = filepath.Clean(want)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return false
		}
		k, v, inline := strings.Cut(a, "=")
		if k != flag {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				return false
			}
			i++
			v = args[i]
		}
		if v != "" && filepath.Clean(v) == want {
			return true
		}
	}
	return false
}

func firstPositional(args []string) int {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			return i
		}
	}
	return -1
}

// LookPathAfter 在 PATH 里找 cmd，跳过 skip 目录（同名脚本自己所在的地方）。
func LookPathAfter(cmd, path, skip string) string {
	skip = filepath.Clean(skip)
	for _, dir := range filepath.SplitList(path) {
		if dir == "" || filepath.Clean(dir) == skip {
			continue
		}
		p := filepath.Join(dir, cmd)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}
