package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"posse/internal/agent"
	"posse/internal/store"
)

// wantSessionBrief 是新开的 Claude、Codex 才带上这段目录里的近期会话。
// 恢复、压缩、清空都不带：Claude 看 source，Codex 的 SessionStart 不带 source，再看启动命令是不是恢复。
func wantSessionBrief(agentName, event string, payload json.RawMessage, command []string) bool {
	if event != "SessionStart" || (agentName != "claude" && agentName != "codex") {
		return false
	}
	var src struct {
		Source string `json:"source"`
	}
	json.Unmarshal(payload, &src)
	switch src.Source {
	case "", "startup":
	default:
		return false
	}
	return !commandResumes(command)
}

// wantRoleBrief 决定是否在该 hook 事件注入角色档案（SOUL.md / MEMORY.md / 技能 / 可写路径）。
// Claude 在新开、/compact 与 /clear 后都重新注入，避免压缩或清空上下文后丢失角色人设与记忆；
// Codex 仅在新会话 SessionStart 注入（恢复会话已包含原上下文）。
func wantRoleBrief(agentName, event string, payload json.RawMessage, command []string) bool {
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

// roleCapabilityNote 生成角色挂载技能与文件可写路径约束的统一提示，供独立角色终端与群聊成员共用。
func roleCapabilityNote(r store.Role) string {
	var b strings.Builder
	if len(r.Skills) > 0 {
		fmt.Fprintf(&b, "Mounted Skills (load and follow their SKILL.md when relevant): %s\n", strings.Join(r.Skills, ", "))
	}
	if r.Permission != store.RolePermReadOnly && len(r.WritePaths) > 0 {
		fmt.Fprintf(&b, "Allowed Write Paths: %s. Do not modify files outside these paths without explicit user confirmation.\n", strings.Join(r.WritePaths, ", "))
	}
	return strings.TrimSpace(b.String())
}

// writeRoleIdentitySection 按「SOUL.md 优先、老角色平滑回退 Description、群聊抑制重复注入」规则写入角色身份段。
// 纯函数，可供 renderContext 等事务内渲染安全调用。
func writeRoleIdentitySection(b *strings.Builder, desc, soul, existingMemberRole string) {
	desc = strings.TrimSpace(desc)
	soul = strings.TrimSpace(soul)
	existingMemberRole = strings.TrimSpace(existingMemberRole)
	if soul != "" {
		if existingMemberRole == "" && desc != "" && !strings.Contains(soul, desc) {
			b.WriteString("Role Summary: ")
			b.WriteString(desc)
			b.WriteByte('\n')
		}
		b.WriteString("Role Soul & Instructions:\n")
		b.WriteString(soul)
		b.WriteByte('\n')
		return
	}
	if desc != "" && desc != existingMemberRole {
		b.WriteString("Role Instructions:\n")
		b.WriteString(desc)
		b.WriteByte('\n')
	}
}

// roleBrief 生成以全局角色启动独立终端时注入给 Agent 的角色职责与权限边界说明。
func (d *Daemon) roleBrief(roleID string) string {
	if roleID == "" || d.store == nil {
		return ""
	}
	r, err := d.store.Role(roleID)
	if err != nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Active Posse Role: %s", r.Name)
	switch r.Permission {
	case store.RolePermReadOnly:
		b.WriteString(" (read-only: inspect and advise only; do not modify files or run mutating commands)")
	case store.RolePermAsk:
		b.WriteString(" (approval required for mutating actions)")
	case store.RolePermSkip:
		b.WriteString(" (auto-execute)")
	}
	b.WriteByte('\n')
	writeRoleIdentitySection(&b, r.Description, d.roleSoulText(r.ID), "")
	if capNote := roleCapabilityNote(r); capNote != "" {
		b.WriteString(capNote)
		b.WriteByte('\n')
	}
	if mem := d.roleMemorySection(r.ID); mem != "" {
		b.WriteString(mem)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

func joinBriefs(parts ...string) string {
	var out []string
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n\n")
}

// sessionBrief 从已有索引读这个终端所在目录的最近几条会话，并在角色终端启动或压缩/清空后附上角色档案说明。不在这里刷新索引：hook 只有两秒。
func (d *Daemon) sessionBrief(ctx context.Context, s *session, p hookEventParams) string {
	if s == nil {
		return ""
	}
	var roleText string
	if s.RoleID != "" && wantRoleBrief(p.Agent, p.Event, p.Payload, s.Command) {
		roleText = d.roleBrief(s.RoleID)
	}
	var dirText string
	if wantSessionBrief(p.Agent, p.Event, p.Payload, s.Command) && s.Dir != "" {
		if idx, err := d.historyIndex(); err == nil {
			if text, err := idx.Brief(ctx, s.Dir, agent.SessionOf(p.Payload)); err == nil {
				dirText = text
			}
		}
	}
	return joinBriefs(roleText, dirText)
}
