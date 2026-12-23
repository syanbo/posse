package cli

import (
	"flag"
	"fmt"
	"strings"
	"time"
)

type permRequestOut struct {
	ID          string    `json:"id"`
	TerminalID  string    `json:"terminalId"`
	Agent       string    `json:"agent"`
	Tool        string    `json:"tool"`
	Summary     string    `json:"summary"`
	FullCommand string    `json:"fullCommand,omitempty"`
	Workspace   string    `json:"workspace,omitempty"`
	RuleLabel   string    `json:"ruleLabel,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

type resolvedPermOut struct {
	ID         string    `json:"id"`
	TerminalID string    `json:"terminalId"`
	Agent      string    `json:"agent"`
	Tool       string    `json:"tool"`
	Summary    string    `json:"summary"`
	Behavior   string    `json:"behavior"`
	Source     string    `json:"source"`
	ResolvedAt time.Time `json:"resolvedAt"`
}

// cmdPermissionList 列出当前挂起的权限请求（仅 Claude PermissionRequest 与 Antigravity PreToolUse 进入挂起队列，默认 3 分钟超时回退 TUI）。
func cmdPermissionList(e *env, args []string) error {
	fs := flag.NewFlagSet("agent permission list", flag.ContinueOnError)
	terminal := fs.String("terminal", "", "filter by terminal ID")
	resolved := fs.Bool("resolved", false, "include recently resolved permission decisions")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse agent permission list [--terminal T] [--resolved]")
	}
	var out struct {
		Pending  []permRequestOut  `json:"pending"`
		Resolved []resolvedPermOut `json:"resolved,omitempty"`
	}
	return e.do("permission.list", map[string]any{
		"terminal": strings.TrimSpace(*terminal),
		"resolved": *resolved,
	}, &out, func() {
		if len(out.Pending) == 0 && len(out.Resolved) == 0 {
			fmt.Fprintln(e.out, "no pending permissions")
			return
		}
		for _, p := range out.Pending {
			fmt.Fprintf(e.out, "%-20s  %-10s  %-11s  %-14s  %s\n", p.ID, p.TerminalID, p.Agent, p.Tool, p.Summary)
		}
		if len(out.Resolved) > 0 {
			if len(out.Pending) > 0 {
				fmt.Fprintln(e.out)
			}
			fmt.Fprintln(e.out, "recently resolved:")
			for _, r := range out.Resolved {
				fmt.Fprintf(e.out, "  %-20s  %-10s  %-6s  %-16s  %s\n", r.ID, r.TerminalID, r.Behavior, r.Source, r.Summary)
			}
		}
	})
}

func cmdPermissionDecide(allow bool) func(*env, []string) error {
	return func(e *env, args []string) error {
		cmdName := "agent permission deny"
		if allow {
			cmdName = "agent permission allow"
		}
		fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
		session := fs.Bool("session", false, "allow matching tool rules for the rest of this terminal session")
		pos, err := parse(fs, args)
		if err != nil {
			return err
		}
		if err := need(pos, 1, cmdName); err != nil {
			return err
		}
		if len(pos) > 1 {
			if allow {
				return fmt.Errorf("usage: posse agent permission allow <permId> [--session]")
			}
			return fmt.Errorf("usage: posse agent permission deny <permId>")
		}
		if !allow && *session {
			return fmt.Errorf("--session is only valid with agent permission allow")
		}
		behavior := "deny"
		if allow {
			behavior = "allow"
			if *session {
				behavior = "allow_session"
			}
		}
		var out struct {
			Decided  bool             `json:"decided"`
			Resolved *resolvedPermOut `json:"resolved,omitempty"`
		}
		return e.do("permission.decide", map[string]any{
			"permId":   pos[0],
			"behavior": behavior,
			"caller":   caller(),
		}, &out, func() {
			if out.Decided {
				fmt.Fprintf(e.out, "decided %s: %s\n", pos[0], behavior)
				return
			}
			if out.Resolved != nil {
				fmt.Fprintf(e.out, "%s was already resolved (%s via %s)\n", pos[0], out.Resolved.Behavior, out.Resolved.Source)
				return
			}
			fmt.Fprintf(e.out, "%s is no longer pending\n", pos[0])
		})
	}
}
