package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"posse/internal/store"
)

// wantBotBrief 决定是否在该 hook 事件注入机器人档案（SOUL.md / MEMORY.md / 可写路径）。
// Claude 在新开、/compact 与 /clear 后都重新注入，避免压缩或清空上下文后丢失机器人人设与记忆；
// Codex 仅在新会话 SessionStart 注入（恢复会话已包含原上下文）。
func wantBotBrief(agentName, event string, payload json.RawMessage, command []string) bool {
	if event != "SessionStart" || (agentName != "claude" && agentName != "codex") {
		return false
	}
	var src struct {
		Source string `json:"source"`
	}
	json.Unmarshal(payload, &src)
	switch src.Source {
	case "", "startup":
		return !commandResumes(command)
	case "compact", "clear":
		return agentName == "claude"
	default:
		return false
	}
}

func commandResumes(cmd []string) bool {
	text := strings.Join(cmd, " ")
	return strings.Contains(text, "--resume") || strings.Contains(text, " resume '")
}

// botCapabilityNote 生成机器人文件可写路径约束的统一提示，供独立机器人终端与群聊成员共用。
func botCapabilityNote(r store.Bot) string {
	var b strings.Builder
	if r.Permission != store.BotPermReadOnly && len(r.WritePaths) > 0 {
		fmt.Fprintf(&b, "Allowed Write Paths: %s. Do not modify files outside these paths without explicit user confirmation.\n", strings.Join(r.WritePaths, ", "))
	}
	return strings.TrimSpace(b.String())
}

// writeBotIdentitySection 按「SOUL.md 优先、平滑回退 Description」规则写入机器人身份段。
// 纯函数，可供 renderContext 等事务内渲染安全调用。
func writeBotIdentitySection(b *strings.Builder, desc, soul string) {
	desc = strings.TrimSpace(desc)
	soul = strings.TrimSpace(soul)
	if soul != "" {
		if desc != "" && !strings.Contains(soul, desc) {
			b.WriteString("Bot Summary: ")
			b.WriteString(desc)
			b.WriteByte('\n')
		}
		b.WriteString("Bot Soul & Instructions:\n")
		b.WriteString(soul)
		b.WriteByte('\n')
		return
	}
	if desc != "" {
		b.WriteString("Bot Instructions:\n")
		b.WriteString(desc)
		b.WriteByte('\n')
	}
}

// botBrief 生成以全局机器人启动独立终端时注入给 Agent 的职责与权限边界说明。
func (d *Daemon) botBrief(botID string) string {
	if botID == "" || d.store == nil {
		return ""
	}
	r, err := d.store.Bot(botID)
	if err != nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Active Posse Bot: %s", r.Name)
	switch r.Permission {
	case store.BotPermReadOnly:
		b.WriteString(" (read-only: inspect and advise only; do not modify files or run mutating commands)")
	case store.BotPermAsk:
		b.WriteString(" (approval required for mutating actions)")
	case store.BotPermSkip:
		b.WriteString(" (auto-execute)")
	}
	b.WriteByte('\n')
	writeBotIdentitySection(&b, r.Description, d.botSoulText(r.ID))
	if capNote := botCapabilityNote(r); capNote != "" {
		b.WriteString(capNote)
		b.WriteByte('\n')
	}
	if mem := d.botMemorySection(r.ID); mem != "" {
		b.WriteString(mem)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// sessionBrief 在机器人终端启动或压缩/清空后附上机器人档案说明（SOUL.md / MEMORY.md）。不自动注入目录历史会话简报。
func (d *Daemon) sessionBrief(_ context.Context, s *session, p hookEventParams) string {
	if s == nil {
		return ""
	}
	if s.BotID != "" && wantBotBrief(p.Agent, p.Event, p.Payload, s.Command) {
		return d.botBrief(s.BotID)
	}
	return ""
}
