package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

func cmdRoleList(e *env, args []string) error {
	fs := flag.NewFlagSet("role list", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse role list")
	}
	var out struct {
		Roles []store.Role `json:"roles"`
	}
	if err := e.call("role.list", nil, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if len(out.Roles) == 0 {
			fmt.Fprintln(e.out, "(no roles configured; run `posse role init-presets` or `posse role add --name <name>`)")
			return
		}
		for _, r := range out.Roles {
			agentStr := r.Agent
			if agentStr == "" {
				agentStr = "-"
			}
			line := fmt.Sprintf("%-14s  %-16s  perm=%-8s  agent=%-11s", r.ID, r.Name, r.Permission, agentStr)
			if r.Model != "" {
				line += "  model=" + r.Model
			}
			if r.Effort != "" {
				line += "  effort=" + r.Effort
			}
			if r.DefaultWorkspaceID != "" {
				line += "  ws=" + r.DefaultWorkspaceID
			}
			fmt.Fprintln(e.out, line)
		}
	})
}

func cmdRoleShow(e *env, args []string) error {
	fs := flag.NewFlagSet("role show", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "role show"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse role show <role>")
	}
	type roleShowUsage struct {
		RoleID      string                      `json:"roleId"`
		Discussions []store.RoleDiscussionUsage `json:"discussions"`
		Squads      []store.RoleSquadUsage      `json:"squads"`
		Schedules   []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Expr    string `json:"expr,omitempty"`
			Enabled bool   `json:"enabled"`
		} `json:"schedules"`
		LarkBots []struct {
			Label string `json:"label"`
		} `json:"larkBots"`
		Terminals []struct {
			ID          string `json:"id"`
			WorkspaceID string `json:"workspaceId"`
			Title       string `json:"title,omitempty"`
		} `json:"terminals"`
		DeleteBlockedBy []string `json:"deleteBlockedBy,omitempty"`
	}
	var detail struct {
		Role        store.Role    `json:"role"`
		Soul        string        `json:"soul"`
		SoulBytes   int           `json:"soulBytes"`
		Memory      string        `json:"memory"`
		MemoryBytes int           `json:"memoryBytes"`
		Usage       roleShowUsage `json:"usage"`
	}
	if err := e.call("role.detail", map[string]string{"role": pos[0]}, &detail); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
			if gerr := e.call("role.get", map[string]string{"role": pos[0]}, &detail.Role); gerr != nil {
				return gerr
			}
		} else {
			return err
		}
	}
	r := detail.Role
	type roleShowOut struct {
		store.Role
		Soul        string        `json:"soul,omitempty"`
		SoulBytes   int           `json:"soulBytes,omitempty"`
		Memory      string        `json:"memory,omitempty"`
		MemoryBytes int           `json:"memoryBytes,omitempty"`
		Usage       roleShowUsage `json:"usage"`
	}
	out := roleShowOut{
		Role:        r,
		Soul:        detail.Soul,
		SoulBytes:   detail.SoulBytes,
		Memory:      detail.Memory,
		MemoryBytes: detail.MemoryBytes,
		Usage:       detail.Usage,
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "id:          %s\n", r.ID)
		fmt.Fprintf(e.out, "name:        %s\n", r.Name)
		fmt.Fprintf(e.out, "permission:  %s\n", r.Permission)
		fmt.Fprintf(e.out, "color:       %d\n", r.Color)
		if r.Avatar != "" {
			fmt.Fprintf(e.out, "avatar:      %s\n", r.Avatar)
		}
		if r.Agent != "" {
			fmt.Fprintf(e.out, "agent:       %s\n", r.Agent)
		}
		if r.Model != "" {
			fmt.Fprintf(e.out, "model:       %s\n", r.Model)
		}
		if r.Effort != "" {
			fmt.Fprintf(e.out, "effort:      %s\n", r.Effort)
		}
		if r.DefaultWorkspaceID != "" {
			fmt.Fprintf(e.out, "workspace:   %s\n", r.DefaultWorkspaceID)
		}
		if len(r.Skills) > 0 {
			fmt.Fprintf(e.out, "skills:      %s\n", strings.Join(r.Skills, ", "))
		}
		if len(r.WritePaths) > 0 {
			fmt.Fprintf(e.out, "writePaths:  %s\n", strings.Join(r.WritePaths, ", "))
		}
		if len(r.ReadOnlyHosts) > 0 {
			fmt.Fprintf(e.out, "hosts:       %s\n", strings.Join(r.ReadOnlyHosts, ", "))
		}
		if len(r.TrustedScripts) > 0 {
			fmt.Fprintf(e.out, "scripts:     %s\n", strings.Join(r.TrustedScripts, ", "))
		}
		if r.Description != "" {
			fmt.Fprintf(e.out, "description: %s\n", r.Description)
		}
		if detail.SoulBytes > 0 {
			fmt.Fprintf(e.out, "soul:        %d bytes\n", detail.SoulBytes)
		}
		if detail.MemoryBytes > 0 {
			fmt.Fprintf(e.out, "memory:      %d bytes\n", detail.MemoryBytes)
		}
		if len(detail.Usage.Discussions) > 0 {
			names := make([]string, 0, len(detail.Usage.Discussions))
			for _, d := range detail.Usage.Discussions {
				names = append(names, fmt.Sprintf("%s (%s)", d.Title, d.Status))
			}
			fmt.Fprintf(e.out, "discussions: %s\n", strings.Join(names, ", "))
		}
		if len(detail.Usage.Squads) > 0 {
			names := make([]string, 0, len(detail.Usage.Squads))
			for _, sq := range detail.Usage.Squads {
				lbl := sq.Name
				if sq.IsLead {
					lbl += " [lead]"
				}
				names = append(names, lbl)
			}
			fmt.Fprintf(e.out, "squads:      %s\n", strings.Join(names, ", "))
		}
		if len(detail.Usage.Schedules) > 0 {
			names := make([]string, 0, len(detail.Usage.Schedules))
			for _, sc := range detail.Usage.Schedules {
				names = append(names, sc.Name)
			}
			fmt.Fprintf(e.out, "schedules:   %s\n", strings.Join(names, ", "))
		}
		if len(detail.Usage.LarkBots) > 0 {
			names := make([]string, 0, len(detail.Usage.LarkBots))
			for _, b := range detail.Usage.LarkBots {
				names = append(names, b.Label)
			}
			fmt.Fprintf(e.out, "feishu:      %s\n", strings.Join(names, ", "))
		}
		if len(detail.Usage.Terminals) > 0 {
			names := make([]string, 0, len(detail.Usage.Terminals))
			for _, tm := range detail.Usage.Terminals {
				names = append(names, tm.ID)
			}
			fmt.Fprintf(e.out, "terminals:   %s\n", strings.Join(names, ", "))
		}
	})
}

func cmdRoleAdd(e *env, args []string) error {
	fs := flag.NewFlagSet("role add", flag.ContinueOnError)
	name := fs.String("name", "", "role display name")
	desc := fs.String("desc", "", "role summary or responsibilities")
	soul := fs.String("soul", "", "optional SOUL.md persona and instructions")
	agentName := fs.String("agent", "", "agent name (claude|codex|antigravity|grok)")
	model := fs.String("model", "", "default model")
	effort := fs.String("effort", "", "default reasoning effort")
	perm := fs.String("permission", store.RolePermAsk, "permission mode (readonly|ask|skip)")
	ws := fs.String("workspace", "", "optional default workspace ID or name")
	color := fs.Int("color", 0, "palette color index (0..5)")
	avatar := fs.String("avatar", "", "optional custom avatar image path")
	var readOnlyHosts, trustedScripts, skillsList, writePaths multiFlag
	fs.Var(&readOnlyHosts, "read-only-host", "allowed HTTPS read-only query host (repeatable)")
	fs.Var(&trustedScripts, "trusted-script", "trusted script absolute path or directory ending with / (repeatable)")
	fs.Var(&skillsList, "skill", "mounted skill name (repeatable)")
	fs.Var(&writePaths, "write-path", "allowed write path glob (repeatable)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || strings.TrimSpace(*name) == "" {
		return fmt.Errorf("usage: posse role add --name <name> [--desc D] [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip] [--workspace W] [--color 0..5] [--avatar PATH] [--skill S]... [--write-path P]... [--read-only-host HOST]... [--trusted-script PATH]...")
	}
	params := map[string]any{
		"name":               *name,
		"description":        *desc,
		"agent":              *agentName,
		"model":              *model,
		"effort":             *effort,
		"permission":         *perm,
		"defaultWorkspaceId": *ws,
		"color":              *color,
		"avatarPath":         *avatar,
		"skills":             []string(skillsList),
		"writePaths":         []string(writePaths),
		"readOnlyHosts":      []string(readOnlyHosts),
		"trustedScripts":     []string(trustedScripts),
		"caller":             os.Getenv("POSSE_TERMINAL_ID"),
	}
	if strings.TrimSpace(*soul) != "" {
		params["soul"] = *soul
	}
	var saved store.Role
	if err := e.call("role.save", params, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		fmt.Fprintf(e.out, "saved role %s (%s)\n", saved.ID, saved.Name)
	})
}

func cmdRoleEdit(e *env, args []string) error {
	fs := flag.NewFlagSet("role edit", flag.ContinueOnError)
	name := fs.String("name", "", "new role name")
	desc := fs.String("desc", "", "new role summary or responsibilities")
	soul := fs.String("soul", "", "replace SOUL.md persona instructions")
	agentName := fs.String("agent", "", "agent name")
	model := fs.String("model", "", "default model")
	effort := fs.String("effort", "", "default reasoning effort")
	perm := fs.String("permission", "", "permission mode (readonly|ask|skip)")
	ws := fs.String("workspace", "", "default workspace ID or name (empty string clears when passed)")
	color := fs.Int("color", 0, "palette color index (0..5)")
	avatar := fs.String("avatar", "", "custom avatar image path")
	clearAvatar := fs.Bool("clear-avatar", false, "remove custom avatar")
	var readOnlyHosts, trustedScripts, skillsList, writePaths multiFlag
	fs.Var(&readOnlyHosts, "read-only-host", "replace read-only host allowlist (repeatable)")
	fs.Var(&trustedScripts, "trusted-script", "replace trusted scripts allowlist (repeatable)")
	fs.Var(&skillsList, "skill", "replace mounted skills (repeatable)")
	fs.Var(&writePaths, "write-path", "replace allowed write paths (repeatable)")
	clearHosts := fs.Bool("clear-read-only-hosts", false, "clear read-only host allowlist")
	clearScripts := fs.Bool("clear-trusted-scripts", false, "clear trusted scripts allowlist")
	clearSkills := fs.Bool("clear-skills", false, "clear mounted skills")
	clearWritePaths := fs.Bool("clear-write-paths", false, "clear allowed write paths")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "role edit"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse role edit <role> [--name N] [--desc D] [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip] [--workspace W] [--color 0..5] [--avatar PATH] [--clear-avatar]")
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var cur store.Role
	if err := e.call("role.get", map[string]string{"role": pos[0]}, &cur); err != nil {
		return err
	}
	if set["name"] {
		cur.Name = *name
	}
	if set["desc"] {
		cur.Description = *desc
	}
	if set["agent"] {
		nextAgent := agent.NormalizeName(strings.ToLower(strings.TrimSpace(*agentName)))
		if nextAgent != cur.Agent {
			if !set["model"] {
				cur.Model = ""
			}
			if !set["effort"] {
				cur.Effort = ""
			}
		}
		cur.Agent = *agentName
	}
	if set["model"] {
		cur.Model = *model
	}
	if set["effort"] {
		cur.Effort = *effort
	}
	if set["permission"] {
		cur.Permission = *perm
	}
	if set["workspace"] {
		cur.DefaultWorkspaceID = *ws
	}
	if set["color"] {
		cur.Color = *color
	}
	if *clearHosts {
		cur.ReadOnlyHosts = nil
	} else if set["read-only-host"] {
		cur.ReadOnlyHosts = []string(readOnlyHosts)
	}
	if *clearScripts {
		cur.TrustedScripts = nil
	} else if set["trusted-script"] {
		cur.TrustedScripts = []string(trustedScripts)
	}
	if *clearSkills {
		cur.Skills = nil
	} else if set["skill"] {
		cur.Skills = []string(skillsList)
	}
	if *clearWritePaths {
		cur.WritePaths = nil
	} else if set["write-path"] {
		cur.WritePaths = []string(writePaths)
	}
	params := map[string]any{
		"id":                 cur.ID,
		"name":               cur.Name,
		"description":        cur.Description,
		"agent":              cur.Agent,
		"model":              cur.Model,
		"effort":             cur.Effort,
		"permission":         cur.Permission,
		"color":              cur.Color,
		"avatar":             cur.Avatar,
		"defaultWorkspaceId": cur.DefaultWorkspaceID,
		"skills":             cur.Skills,
		"writePaths":         cur.WritePaths,
		"readOnlyHosts":      cur.ReadOnlyHosts,
		"trustedScripts":     cur.TrustedScripts,
		"caller":             os.Getenv("POSSE_TERMINAL_ID"),
	}
	if set["soul"] {
		params["soul"] = *soul
	}
	if *clearAvatar {
		params["avatarRemove"] = true
	} else if set["avatar"] {
		params["avatarPath"] = *avatar
	}
	var saved store.Role
	if err := e.call("role.save", params, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		fmt.Fprintf(e.out, "updated role %s (%s)\n", saved.ID, saved.Name)
	})
}

func cmdRoleRm(e *env, args []string) error {
	fs := flag.NewFlagSet("role rm", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "role rm"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse role rm <role>")
	}
	var out struct {
		Deleted string `json:"deleted"`
	}
	if err := e.call("role.delete", map[string]string{
		"role":   pos[0],
		"caller": os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "removed role %s\n", out.Deleted)
	})
}

func cmdRoleInitPresets(e *env, args []string) error {
	fs := flag.NewFlagSet("role init-presets", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse role init-presets")
	}
	var out struct {
		Added []store.Role `json:"added"`
		Roles []store.Role `json:"roles"`
	}
	if err := e.call("role.presets", nil, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "added %d preset role(s), %d total\n", len(out.Added), len(out.Roles))
	})
}

func cmdRoleReorder(e *env, args []string) error {
	fs := flag.NewFlagSet("role reorder", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return fmt.Errorf("usage: posse role reorder <role>...")
	}
	ids := make([]string, 0, len(pos))
	for _, sel := range pos {
		var r store.Role
		if err := e.call("role.get", map[string]string{"role": sel}, &r); err != nil {
			return err
		}
		ids = append(ids, r.ID)
	}
	var out struct {
		Roles []store.Role `json:"roles"`
	}
	if err := e.call("role.reorder", map[string]any{
		"ids":    ids,
		"caller": os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		for i, r := range out.Roles {
			fmt.Fprintf(e.out, "%d. %s (%s)\n", i+1, r.Name, r.ID)
		}
	})
}

func cmdRoleMemory(e *env, args []string) error {
	fs := flag.NewFlagSet("role memory", flag.ContinueOnError)
	selfFlag := fs.Bool("self", false, "target the current terminal's bound role")
	setText := fs.String("set", "", "replace role long-term memory content")
	appendText := fs.String("append", "", "append a note to role long-term memory")
	clearMem := fs.Bool("clear", false, "clear role long-term memory")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *selfFlag && len(pos) > 0 {
		return fmt.Errorf("cannot combine --self with explicit role")
	}
	if !*selfFlag {
		if err := need(pos, 1, "role memory"); err != nil {
			return err
		}
		if len(pos) > 1 {
			return fmt.Errorf("usage: posse role memory (<role> | --self) [--set TEXT | --append TEXT | --clear]")
		}
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	modes := 0
	for _, k := range []string{"set", "append", "clear"} {
		if visited[k] {
			modes++
		}
	}
	if modes > 1 {
		return fmt.Errorf("use at most one of --set, --append, or --clear")
	}

	type memResp struct {
		ID      string `json:"id"`
		Content string `json:"content"`
		Bytes   int    `json:"bytes"`
	}
	baseParams := func() map[string]any {
		m := map[string]any{"caller": os.Getenv("POSSE_TERMINAL_ID")}
		if *selfFlag {
			m["self"] = true
		} else {
			m["role"] = pos[0]
		}
		return m
	}
	var out memResp
	switch {
	case *clearMem:
		p := baseParams()
		p["mode"] = "set"
		p["content"] = ""
		if err := e.call("role.memory.set", p, &out); err != nil {
			return err
		}
	case visited["set"]:
		p := baseParams()
		p["mode"] = "set"
		p["content"] = *setText
		if err := e.call("role.memory.set", p, &out); err != nil {
			return err
		}
	case visited["append"]:
		p := baseParams()
		p["mode"] = "append"
		p["content"] = *appendText
		if err := e.call("role.memory.set", p, &out); err != nil {
			return err
		}
	default:
		if err := e.call("role.memory.get", baseParams(), &out); err != nil {
			return err
		}
	}
	return e.emit(out, func() {
		if out.Content == "" {
			fmt.Fprintln(e.out, "(empty)")
			return
		}
		fmt.Fprintln(e.out, out.Content)
	})
}

func cmdRoleSoul(e *env, args []string) error {
	fs := flag.NewFlagSet("role soul", flag.ContinueOnError)
	selfFlag := fs.Bool("self", false, "target the current terminal's bound role")
	setText := fs.String("set", "", "replace role SOUL.md content")
	clearSoul := fs.Bool("clear", false, "clear role SOUL.md")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *selfFlag && len(pos) > 0 {
		return fmt.Errorf("cannot combine --self with explicit role")
	}
	if !*selfFlag {
		if err := need(pos, 1, "role soul"); err != nil {
			return err
		}
		if len(pos) > 1 {
			return fmt.Errorf("usage: posse role soul (<role> | --self) [--set TEXT | --clear]")
		}
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	if visited["set"] && visited["clear"] {
		return fmt.Errorf("use at most one of --set or --clear")
	}
	type soulResp struct {
		ID      string `json:"id"`
		Content string `json:"content"`
		Bytes   int    `json:"bytes"`
	}
	p := map[string]any{"caller": os.Getenv("POSSE_TERMINAL_ID")}
	if *selfFlag {
		p["self"] = true
	} else {
		p["role"] = pos[0]
	}
	var out soulResp
	switch {
	case *clearSoul:
		p["content"] = ""
		if err := e.call("role.soul.set", p, &out); err != nil {
			return err
		}
	case visited["set"]:
		p["content"] = *setText
		if err := e.call("role.soul.set", p, &out); err != nil {
			return err
		}
	default:
		if err := e.call("role.soul.get", p, &out); err != nil {
			return err
		}
	}
	return e.emit(out, func() {
		if out.Content == "" {
			fmt.Fprintln(e.out, "(empty)")
			return
		}
		fmt.Fprintln(e.out, out.Content)
	})
}

const roleLearnGuideText = `# Posse Learn: Capture Reusable Lessons

Use this guide when the user explicitly invokes posse-learn to persist durable lessons from the current session.
Present your proposed diff and questions to the user in the language used in the conversation.

## 1. Discover the Lesson
- If the user passed a focus argument, capture that lesson directly.
- Otherwise, review recent turns for explicit user corrections, failed attempts vs. the eventual fix, and root causes.
- If the session produced nothing durable or reusable, say so plainly and stop without proposing edits.

## 2. Inspect Existing Context First
- If POSSE_ROLE_ID is set (a role-bound terminal):
  - Read current files before proposing changes:
    posse role memory --self
    posse role soul --self
- If POSSE_ROLE_ID is empty (an unbound workspace terminal) or the lesson spans multiple roles:
  - Run: posse role list
  - Read each candidate role's memory/soul if needed:
    posse role memory <role>
    posse role soul <role>
- If Posse daemon is unavailable, fall back to proposing edits for the repository's AGENTS.md only.

## 3. Route Each Lesson to the Right Home
- Role MEMORY.md (default for role-specific lessons): recurring conventions, pitfalls, debugging recipes, and commands for that role. Keep entries concise; prefer merging or updating existing bullets over duplicating them. If approaching the 4096-byte prompt injection budget, propose a deduplicated/trimmed replacement.
- Role SOUL.md (low-frequency): changes to persona, tone, decision posture, or review principles. Never put hard permission/write-path limits only in SOUL.md; those belong in structured role settings.
- Repository AGENTS.md: build, test, or workflow invariants that apply to every role working in this repository.

## 4. Handle Multi-Role and Unbound Sessions
- Multi-role lessons: split into one numbered proposal with separate target sections (for example: [1] Frontend -> MEMORY.md, [2] Backend -> MEMORY.md, [3] AGENTS.md) so the user can approve all or pick specific numbers.
- Unbound sessions: put repo-wide rules in AGENTS.md; for role-specific lessons, name the candidate role in the proposal (or list candidate roles and ask the user to choose if ambiguous). Never guess silently.

## 5. Mandatory Proposal Before Writing
- NEVER modify role memory, SOUL.md, or AGENTS.md before the user explicitly approves your proposal.
- Print a clear numbered proposal showing: target (role + file or AGENTS.md), exact lines to add/update/remove, and brief rationale.
- Wait for explicit user confirmation.

## 6. Apply After Approval (Respecting Read-Only Boundaries)
- Editable sessions (ask / skip / unbound):
  - Append a new note atomically: posse role memory (--self | <role>) --append "<concise bullet>"
  - Replace/compact memory:        posse role memory (--self | <role>) --set "<full markdown>"
  - Update SOUL.md:                posse role soul (--self | <role>) --set "<full markdown>"
- Strict read-only sessions (POSSE_READONLY=1):
  - ONLY self-append to MEMORY.md is permitted (<= 1024 bytes, interactive terminals only; Feishu and scheduled runs are rejected):
    posse role memory --self --append "<concise bullet>"
  - Read-only sessions CANNOT edit SOUL.md, replace/clear MEMORY.md, modify other roles, or edit repository AGENTS.md. For those targets, print the exact suggested diff or command for the user to apply.
`

func cmdRoleLearnGuide(e *env, args []string) error {
	fs := flag.NewFlagSet("role learn-guide", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse bot learn-guide")
	}
	fmt.Fprint(e.out, roleLearnGuideText)
	return nil
}

func cmdBotChat(e *env, args []string) error {
	fs := flag.NewFlagSet("bot chat", flag.ContinueOnError)
	ws := fs.String("workspace", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse bot chat [<bot>] [--workspace W]")
	}
	if len(pos) == 0 {
		var out struct {
			Items []struct {
				Role          store.Role               `json:"role"`
				DirectChat    *store.DiscussionSummary `json:"directChat,omitempty"`
				LarkDMAppName string                   `json:"larkDmAppName,omitempty"`
				LarkGroups    []struct {
					BotName    string                   `json:"botName"`
					ChatID     string                   `json:"chatId"`
					ChatName   string                   `json:"chatName"`
					Discussion *store.DiscussionSummary `json:"discussion,omitempty"`
				} `json:"larkGroups,omitempty"`
			} `json:"items"`
		}
		if err := e.call("role.chat.list", nil, &out); err != nil {
			return err
		}
		return e.emit(out, func() {
			if len(out.Items) == 0 {
				fmt.Fprintln(e.out, "(no bots configured; run `posse bot add --name <name>`)")
				return
			}
			for _, it := range out.Items {
				dmKey := "-"
				if it.DirectChat != nil {
					dmKey = it.DirectChat.Key
				}
				line := fmt.Sprintf("%-14s  %-16s  chat=%s", it.Role.ID, it.Role.Name, dmKey)
				if it.LarkDMAppName != "" {
					line += "  lark_dm=" + it.LarkDMAppName
				}
				if len(it.LarkGroups) > 0 {
					line += fmt.Sprintf("  lark_groups=%d", len(it.LarkGroups))
				}
				fmt.Fprintln(e.out, line)
			}
		})
	}
	var out struct {
		Discussion store.Discussion `json:"discussion"`
		Member     store.Member     `json:"member"`
		Created    bool             `json:"created"`
	}
	if err := e.call("role.chat.open", map[string]string{
		"role":        pos[0],
		"workspaceId": strings.TrimSpace(*ws),
		"caller":      os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "%s  %s  member=%s\n", out.Discussion.Key, out.Discussion.Title, out.Member.ID)
	})
}

func cmdBotChatReset(e *env, args []string) error {
	fs := flag.NewFlagSet("bot chat reset", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot chat reset"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse bot chat reset <bot>")
	}
	var out struct {
		Archived   string           `json:"archived,omitempty"`
		Discussion store.Discussion `json:"discussion"`
		Member     store.Member     `json:"member"`
	}
	if err := e.call("role.chat.reset", map[string]string{
		"role":   pos[0],
		"caller": os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "reset %s -> %s\n", out.Archived, out.Discussion.Key)
	})
}
