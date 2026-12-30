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
// PreToolUse 使用 ".*" + 200s 超时且沿用同一插件目录（Grok 2.x 在 --resume 时会忽略新的 --plugin-dir），
// 以同时承接提问态识别、写路径白名单校验与 180s 群聊/飞书外部审批挂起；普通终端在 CLI 侧直接零 RPC 放行。
var grokEvents = []struct {
	name       string
	matcher    string
	timeout    int
	failClosed bool
}{
	{"SessionStart", "", 5, false},
	{"UserPromptSubmit", "", 5, false},
	{"PreToolUse", ".*", 200, true},
	{"PostToolUse", ".*", 5, false},
	{"PostToolUseFailure", ".*", 5, false},
	{"Notification", "", 5, false},
	{"Stop", "", 5, false},
	{"StopFailure", "", 5, false},
	{"StopCancelled", "", 5, false},
	{"SubagentStop", "", 5, false},
	{"PostCompact", "", 5, false},
	{"SessionEnd", "", 3, false},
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
		Type       string `json:"type"`
		Command    string `json:"command"`
		Timeout    int    `json:"timeout"`
		FailClosed bool   `json:"failClosed,omitempty"`
	}
	type group struct {
		Matcher string    `json:"matcher,omitempty"`
		Hooks   []handler `json:"hooks"`
	}
	hooks := map[string][]group{}
	for _, ev := range grokEvents {
		hooks[ev.name] = []group{{
			Matcher: ev.matcher,
			Hooks:   []handler{{Type: "command", Command: l.hookCommand("grok", ev.name), Timeout: ev.timeout, FailClosed: ev.failClosed}},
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
