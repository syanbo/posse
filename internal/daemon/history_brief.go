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

func commandResumes(cmd []string) bool {
	text := strings.Join(cmd, " ")
	return strings.Contains(text, "--resume") || strings.Contains(text, " resume '")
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
	if desc := strings.TrimSpace(r.Description); desc != "" {
		b.WriteString("\nRole Instructions:\n")
		b.WriteString(desc)
	}
	return b.String()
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

// sessionBrief 从已有索引读这个终端所在目录的最近几条会话，并在角色终端启动时附上角色职责说明。不在这里刷新索引：hook 只有两秒。
func (d *Daemon) sessionBrief(ctx context.Context, s *session, p hookEventParams) string {
	if s == nil || !wantSessionBrief(p.Agent, p.Event, p.Payload, s.Command) {
		return ""
	}
	roleText := d.roleBrief(s.RoleID)
	var dirText string
	if s.Dir != "" {
		if idx, err := d.historyIndex(); err == nil {
			if text, err := idx.Brief(ctx, s.Dir, agent.SessionOf(p.Payload)); err == nil {
				dirText = text
			}
		}
	}
	return joinBriefs(roleText, dirText)
}
