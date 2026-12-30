package agent

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrMultilineNoBracketedPaste 表示终端未启用括号粘贴（DECSET 2004），无法安全发送含换行的对话消息。
var ErrMultilineNoBracketedPaste = errors.New("terminal does not have bracketed paste enabled for multiline chat message")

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
	// StopKey 是中断当前生成轮次所需的按键名（留空默认 Escape；Grok TUI 运行中忽略 Escape，需 Ctrl-C）。
	StopKey string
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
		StopKey:             "Ctrl-C",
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

// StopKeyName 返回中断当前生成轮次的按键名（供 session.chat.send 的 Keys 使用）。
func (p SendPolicy) StopKeyName() string {
	if p.StopKey != "" {
		return p.StopKey
	}
	return "Escape"
}

// StopKeyBytes 返回中断当前生成轮次的原始终端字节序列。
func (p SendPolicy) StopKeyBytes() []byte {
	if strings.EqualFold(p.StopKey, "ctrl-c") {
		return []byte{0x03}
	}
	return []byte{0x1b}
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

// sanitizeBracketedPasteUTF8 剔除 Unicode C1 CSI（U+009B）与孤立非法字节 0x9B，
// 并将其他非法 UTF-8 孤立字节替换为 U+FFFD，避免按裸字节替换误伤合法多字节字符（如「回」E5 9B 9E、
// 「因」E5 9B A0、「；」EF BC 9B），同时保证注入终端括号粘贴的正文始终是合法 UTF-8。
func sanitizeBracketedPasteUTF8(s string) string {
	if strings.IndexByte(s, 0x9b) < 0 && utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == '\u009b' {
			changed = true
			i += size
			continue
		}
		if r == utf8.RuneError && size == 1 {
			changed = true
			if s[i] != 0x9b {
				b.WriteRune(utf8.RuneError)
			}
			i++
			continue
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	if !changed {
		return s
	}
	return b.String()
}

// stripBracketedPasteEnd 剔除 8-bit C1 CSI（U+009B 与孤立非法字节 0x9B）、清洗非法 UTF-8、
// 循环剥离 ESC[201~ 至不动点，并清理正文残留的 ESC（0x1B），
// 防止带前导零/子参数/DEL/NUL 的 CSI 201~ 变体（如 \x1b[0201~、\x1b[20\x7f1~）提前闭合括号粘贴。
func stripBracketedPasteEnd(text string) string {
	safe := text
	for {
		next := sanitizeBracketedPasteUTF8(safe)
		next = strings.ReplaceAll(next, "\x1b[201~", "")
		if next == safe {
			break
		}
		safe = next
	}
	return strings.ReplaceAll(safe, "\x1b", "")
}

// EncodeText 按策略与终端 DECSET 2004 括号粘贴状态编码待写入 PTY 的文本字节。
// 单字符（如权限/确认菜单 y / 1）与 ESC 开头的控制序列始终保持裸写；
// 启用括号粘贴时会清洗非法 UTF-8、8-bit CSI 与 ESC 逃逸序列，防止提前闭合粘贴注入控制字符。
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

// EncodeNudgeText 用于后台自动投递（deliver）纯文本提示词与任务提醒：
// 不把以 ESC 开头的文本当作交互按键裸写，始终清洗控制逃逸序列与非法 UTF-8，
// 防止外部单行消息（如 "\x1b[Z..."）绕过括号粘贴直接向 Agent PTY 注入控制按键。
func (p SendPolicy) EncodeNudgeText(text string, bracketed bool) []byte {
	if text == "" {
		return nil
	}
	safe := stripBracketedPasteEnd(text)
	if safe == "" {
		return nil
	}
	if !bracketed {
		return []byte(safe)
	}
	multiline := strings.ContainsAny(safe, "\r\n")
	if !multiline && (!p.BracketedSingleLine || utf8.RuneCountInString(safe) <= 1) {
		return []byte(safe)
	}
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

// EncodeChatMessage 用于对话视图 Composer 发送的用户消息：
// 无论终端是否开启括号粘贴，一律清洗非法 UTF-8、8-bit CSI、ESC 与除 \n/\t 外的 C0/DEL 控制字符，
// 并把 CR/CRLF 统一为 LF；终端未开启括号粘贴（DECSET 2004）时拒绝多行消息，避免换行被拆成多次误提交。
func (p SendPolicy) EncodeChatMessage(text string, bracketed bool) ([]byte, error) {
	if text == "" {
		return nil, nil
	}
	safe := stripBracketedPasteEnd(text)
	if safe == "" {
		return nil, nil
	}
	safe = strings.ReplaceAll(safe, "\r\n", "\n")
	safe = strings.ReplaceAll(safe, "\r", "\n")
	safe = stripChatC0Controls(safe)
	if safe == "" {
		return nil, nil
	}
	multiline := strings.ContainsRune(safe, '\n')
	if !bracketed {
		if multiline {
			return nil, ErrMultilineNoBracketedPaste
		}
		return []byte(safe), nil
	}
	if multiline || (p.BracketedSingleLine && utf8.RuneCountInString(safe) > 1) {
		return []byte("\x1b[200~" + safe + "\x1b[201~"), nil
	}
	return []byte(safe), nil
}

func stripChatC0Controls(s string) string {
	hasCtl := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b < 0x20 && b != '\n' && b != '\t') || b == 0x7f {
			hasCtl = true
			break
		}
	}
	if !hasCtl {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\n' && c != '\t') || c == 0x7f {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// EncodeSendText 是 SendPolicyFor(agentName).EncodeText(text, bracketed) 的快捷方式。
func EncodeSendText(agentName, text string, bracketed bool) []byte {
	return SendPolicyFor(agentName).EncodeText(text, bracketed)
}
