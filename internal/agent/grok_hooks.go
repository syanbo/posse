package agent

import (
	"encoding/json"
	"path/filepath"
)

const grokHookDirName = ".posse-grok-hooks"

// GrokHookDir 是 Posse 通过 --plugin-dir 注入给 Grok 的会话级 hooks 插件目录，
// 仅含 hooks/hooks.json，不修改用户全局 ~/.grok/hooks/。
func GrokHookDir(home string) string { return filepath.Join(home, grokHookDirName) }

// grokEvents 是 Grok 2.x（[unified]）通过 --plugin-dir 订阅的生命周期事件。
// 挂上 Stop/工具 hooks 后，Grok 2.x 会按需把最新会话导出到 agent-transcripts/<sid>/<sid>.jsonl，
// 并在 Stop 载荷中附带 transcript_path、last_assistant_message 与 background_tasks。
var grokEvents = []struct {
	name    string
	matcher string
	timeout int
}{
	{"SessionStart", "", 5},
	{"UserPromptSubmit", "", 5},
	{"PreToolUse", claudeAskTool, 5},
	{"PostToolUse", ".*", 5},
	{"PostToolUseFailure", ".*", 5},
	{"Notification", "", 5},
	{"Stop", "", 5},
	{"StopFailure", "", 5},
	{"StopCancelled", "", 5},
	{"SubagentStop", "", 5},
	{"PostCompact", "", 5},
	{"SessionEnd", "", 3},
}

// EnsureGrokHooks 写出或刷新 Posse 专用的 Grok --plugin-dir hooks 配置目录。
func (l Launcher) EnsureGrokHooks() error {
	_, err := l.writeGrokHooks()
	return err
}

func (l Launcher) writeGrokHooks() (string, error) {
	if l.Exe == "" || l.Home == "" {
		return "", nil
	}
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
	for _, ev := range grokEvents {
		hooks[ev.name] = []group{{
			Matcher: ev.matcher,
			Hooks:   []handler{{Type: "command", Command: l.hookCommand("grok", ev.name), Timeout: ev.timeout}},
		}}
	}
	data, err := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	if err != nil {
		return "", err
	}
	dir := GrokHookDir(l.Home)
	if err := writeIfChanged(filepath.Join(dir, "hooks", "hooks.json"), append(data, '\n')); err != nil {
		return "", err
	}
	return dir, nil
}
