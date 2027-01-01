package agent

import (
	"strings"
	"unicode/utf8"
)

// trustPromptWindow 是启动期扫描工作区信任弹窗的最大非空行数，
// 覆盖全屏居中模态框同时忽略已滚出视口的历史输出。
const (
	trustPromptWindow     = 32
	trustPromptMaxLineGap = 18
)

var (
	// trustQuestionHints 要求包含明确的工作区/目录/项目信任主题，避免裸 "do you trust" 误命中普通对话。
	trustQuestionHints = []string{
		"trust this workspace",
		"trust this folder",
		"trust this directory",
		"trust the files in this folder",
		"trust the files in this directory",
		"trust the contents of this",
		"do you trust this folder",
		"do you trust this workspace",
		"do you trust this directory",
		"do you trust this project",
		"quick safety check",
		"workspace trust",
	}

	// trustControlHints 匹配交互式信任确认的选项或确认快捷键，必须出现在信任问题下方。
	trustControlHints = []string{
		"yes, i trust",
		"yes, trust",
		"yes, proceed",
		"yes, continue",
		"trust folder",
		"trust workspace",
		"trust directory",
		"no, exit",
		"don't trust",
		"do not trust",
		"exit without trusting",
		"enter to confirm",
		"enter to select",
		"press enter to continue",
		"y to confirm",
	}

	// trustActiveChatHints 表示终端已进入正常对话界面或执行中，不再处于启动期信任弹窗。
	trustActiveChatHints = []string{
		"shift+tab to cycle",
		"? for shortcuts",
		"esc to interrupt",
		"tab to queue",
	}
)

// SupportsTrustPrompt 报告该 agent 是否可能在新工作区启动时阻塞在交互式目录信任弹窗。
func SupportsTrustPrompt(agentName string) bool {
	switch agentName {
	case "antigravity", "claude", "grok", "codex":
		return true
	}
	return false
}

// WorkspaceTrustPrompt 判断启动期终端屏幕是否正阻塞在交互式工作区信任确认弹窗。
// 仅在同时命中「信任主题行」且其下方一定行距内存在「交互确认选项/快捷键」且未进入主对话界面时返回 true，
// 以避免正文提及信任字样时误报。
func WorkspaceTrustPrompt(agentName string, screen []string) bool {
	if !SupportsTrustPrompt(agentName) || len(screen) == 0 {
		return false
	}
	if agentName == "antigravity" && AntigravityIdleEmptyPrompt(screen) {
		return false
	}

	var lines []string
	for _, raw := range screen {
		trimmed := trimTrustPromptLine(raw)
		if trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) < 2 {
		return false
	}
	if len(lines) > trustPromptWindow {
		lines = lines[len(lines)-trustPromptWindow:]
	}

	questionIdx := make([]int, 0, 2)
	controlIdx := make([]int, 0, 4)
	for i, line := range lines {
		if isTrustActiveChatLine(line) {
			return false
		}
		lower := strings.ToLower(line)
		if containsAnyHint(lower, trustQuestionHints) {
			questionIdx = append(questionIdx, i)
		}
		if containsAnyHint(lower, trustControlHints) {
			controlIdx = append(controlIdx, i)
		}
	}
	if len(questionIdx) == 0 || len(controlIdx) == 0 {
		return false
	}
	for _, qi := range questionIdx {
		for _, ci := range controlIdx {
			if ci > qi && ci-qi <= trustPromptMaxLineGap {
				return true
			}
		}
	}
	return false
}

func trimTrustPromptLine(line string) string {
	s := strings.TrimSpace(line)
	s = strings.Trim(s, "│┃║|")
	return strings.TrimSpace(s)
}

func isTrustActiveChatLine(trimmed string) bool {
	if strings.HasPrefix(trimmed, "● Running ") || strings.HasPrefix(trimmed, "● Running(") {
		return true
	}
	if r, size := utf8.DecodeRuneInString(trimmed); r >= 0x2800 && r <= 0x28FF {
		rest := trimmed[size:]
		if rest != "" && strings.TrimLeft(rest, " \t") != rest {
			return true
		}
	}
	lower := strings.ToLower(trimmed)
	return containsAnyHint(lower, trustActiveChatHints)
}

func containsAnyHint(lower string, hints []string) bool {
	for _, h := range hints {
		if strings.Contains(lower, h) {
			return true
		}
	}
	return false
}
