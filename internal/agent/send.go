package agent

import (
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultEnterDelay 是向终端或 Agent 写入普通文本后与发送回车（\r）之间的基础间隔，
	// 避免 TUI 把紧随文本到达的回车合并到同一次粘贴块中。
	DefaultEnterDelay = 120 * time.Millisecond
	// DefaultSlashEnterDelay 是向大多数 Agent 发送斜杠/技能命令后等待提交的间隔。
	DefaultSlashEnterDelay = 150 * time.Millisecond
	// ClaudeSlashEnterDelay 是 Claude Code 发送斜杠命令（如 /compact、/posse-rename）后的提交间隔。
	// 实测 120ms 时斜杠补全菜单尚未收拢导致命令留在输入框不提交，300ms 才稳定提交（见 mobile/lib/chat/send.dart）。
	ClaudeSlashEnterDelay = 300 * time.Millisecond
	// DefaultNudgeEnterDelay 是后台向空闲 Agent 注入任务提醒（deliver）后等待发送回车的间隔。
	DefaultNudgeEnterDelay = 150 * time.Millisecond
	// DefaultKeyGap 是逐键发送（rawKeys）时相邻按键之间的间隔，避免多键被 TUI 合并为一次读取。
	DefaultKeyGap = 20 * time.Millisecond
)

// SendIntent 表示本次发送文本的语义类型，供策略表选择合适的回车等待间隔。
type SendIntent int

const (
	// SendInput 表示普通用户输入、代码片段或选区发送。
	SendInput SendIntent = iota
	// SendSlashCommand 表示斜杠/技能命令（如 /compact、/posse-rename、$posse-rename）。
	SendSlashCommand
	// SendNudge 表示 Posse 后台投递给空闲 Agent 的任务提醒。
	SendNudge
)

// SendPolicy 描述向指定目标（普通 shell/vim 或特定 Agent CLI）发送文本的编码与节拍策略。
type SendPolicy struct {
	// Agent 是归一化后的目标 Agent 名；普通 shell/vim 或未知程序为空串。
	Agent string
	// BracketedSingleLine 控制在终端开启括号粘贴（DECSET 2004）时，是否把单行多字符文本包进 ESC[200~ ... ESC[201~。
	// Agent CLI 统一开启以防止 Codex PasteBurst 把单行多字符后的回车吞成换行（commit 9b2e633d）；
	// 普通 shell/vim 关闭以保持单行原字节序不变（多行仍受括号粘贴保护，单字符与 ESC 序列始终裸写）。
	BracketedSingleLine bool
	// EnterDelay 是普通文本与后续回车（\r）之间的等待间隔。
	EnterDelay time.Duration
	// SlashEnterDelay 是斜杠/技能命令与后续回车（\r）之间的等待间隔。
	SlashEnterDelay time.Duration
	// NudgeEnterDelay 是后台任务提醒与后续回车（\r）之间的等待间隔。
	NudgeEnterDelay time.Duration
	// KeyGap 是逐键发送（rawKeys）时相邻按键之间的等待间隔。
	KeyGap time.Duration
}

var shellSendPolicy = SendPolicy{
	Agent:               "",
	BracketedSingleLine: false,
	EnterDelay:          DefaultEnterDelay,
	SlashEnterDelay:     DefaultEnterDelay,
	NudgeEnterDelay:     DefaultNudgeEnterDelay,
	KeyGap:              DefaultKeyGap,
}

var agentSendPolicies = map[string]SendPolicy{
	"claude": {
		Agent:               "claude",
		BracketedSingleLine: true,
		EnterDelay:          DefaultEnterDelay,
		SlashEnterDelay:     ClaudeSlashEnterDelay,
		NudgeEnterDelay:     DefaultNudgeEnterDelay,
		KeyGap:              DefaultKeyGap,
	},
	"codex": {
		Agent:               "codex",
		BracketedSingleLine: true,
		EnterDelay:          DefaultEnterDelay,
		SlashEnterDelay:     DefaultSlashEnterDelay,
		NudgeEnterDelay:     DefaultNudgeEnterDelay,
		KeyGap:              DefaultKeyGap,
	},
	"grok": {
		Agent:               "grok",
		BracketedSingleLine: true,
		EnterDelay:          DefaultEnterDelay,
		SlashEnterDelay:     DefaultSlashEnterDelay,
		NudgeEnterDelay:     DefaultNudgeEnterDelay,
		KeyGap:              DefaultKeyGap,
	},
	"antigravity": {
		Agent:               "antigravity",
		BracketedSingleLine: true,
		EnterDelay:          DefaultEnterDelay,
		SlashEnterDelay:     DefaultSlashEnterDelay,
		NudgeEnterDelay:     DefaultNudgeEnterDelay,
		KeyGap:              DefaultKeyGap,
	},
	"opencode": {
		Agent:               "opencode",
		BracketedSingleLine: true,
		EnterDelay:          DefaultEnterDelay,
		SlashEnterDelay:     DefaultSlashEnterDelay,
		NudgeEnterDelay:     DefaultNudgeEnterDelay,
		KeyGap:              DefaultKeyGap,
	},
}

// SendPolicyFor 返回目标终端（普通 shell/vim 或已知 Agent CLI）的统一发送策略。
func SendPolicyFor(agentName string) SendPolicy {
	name := NormalizeName(agentName)
	if p, ok := agentSendPolicies[name]; ok {
		return p
	}
	return shellSendPolicy
}

// IsSlashCommand 报告 text 是否为发给目标 Agent 的单行斜杠或技能命令。
func IsSlashCommand(agentName, text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return false
	}
	if strings.HasPrefix(trimmed, "/") {
		return true
	}
	return NormalizeName(agentName) == "codex" && strings.HasPrefix(trimmed, "$")
}

// stripBracketedPasteEnd 剔除 8-bit C1 CSI（\u009b 与原始字节 \x9b）并循环剥离 ESC[201~ 直至不动点，
// 防止嵌套序列（如 \x1b[201\x1b[201~~）或 8-bit CSI 提前闭合括号粘贴注入控制字符。
func stripBracketedPasteEnd(text string) string {
	safe := text
	for {
		next := strings.ReplaceAll(safe, "\u009b", "")
		next = strings.ReplaceAll(next, "\x9b", "")
		next = strings.ReplaceAll(next, "\x1b[201~", "")
		if next == safe {
			return safe
		}
		safe = next
	}
}

// EncodeText 按策略与终端 DECSET 2004 括号粘贴状态编码待写入 PTY 的文本字节。
// 单字符（如权限/确认菜单 y / 1）与 ESC 开头的控制序列始终保持裸写；
// 启用括号粘贴时会循环剥离正文内的 ESC[201~ 与 8-bit CSI，防止提前闭合粘贴注入控制序列。
func (p SendPolicy) EncodeText(text string, bracketed bool) []byte {
	if text == "" {
		return nil
	}
	if !bracketed {
		return []byte(text)
	}
	multiline := strings.ContainsAny(text, "\r\n")
	if !multiline {
		if !p.BracketedSingleLine || utf8.RuneCountInString(text) <= 1 || strings.HasPrefix(text, "\x1b") {
			return []byte(text)
		}
	}
	safe := stripBracketedPasteEnd(text)
	return []byte("\x1b[200~" + safe + "\x1b[201~")
}

// EnterDelayFor 返回写入 text 后、发送提交回车（\r）前应等待的间隔。
// 仅在存在前置文本（或显式为斜杠命令/提醒）时等待；无文本纯回车不等待。
func (p SendPolicy) EnterDelayFor(text string, intent SendIntent) time.Duration {
	if text == "" && intent == SendInput {
		return 0
	}
	switch intent {
	case SendNudge:
		if IsSlashCommand(p.Agent, text) && p.SlashEnterDelay > p.NudgeEnterDelay {
			return p.SlashEnterDelay
		}
		return p.NudgeEnterDelay
	case SendSlashCommand:
		return p.SlashEnterDelay
	default:
		if IsSlashCommand(p.Agent, text) {
			return p.SlashEnterDelay
		}
		return p.EnterDelay
	}
}

// EncodeSendText 是 SendPolicyFor(agentName).EncodeText(text, bracketed) 的快捷方式。
func EncodeSendText(agentName, text string, bracketed bool) []byte {
	return SendPolicyFor(agentName).EncodeText(text, bracketed)
}
