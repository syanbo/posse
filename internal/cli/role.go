package cli

import (
	"flag"
	"fmt"
	"strings"

	"posse/internal/agent"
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
	var r store.Role
	if err := e.call("role.get", map[string]string{"role": pos[0]}, &r); err != nil {
		return err
	}
	return e.emit(r, func() {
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
	})
}

func cmdRoleAdd(e *env, args []string) error {
	fs := flag.NewFlagSet("role add", flag.ContinueOnError)
	name := fs.String("name", "", "role display name")
	desc := fs.String("desc", "", "role responsibilities")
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
	var saved store.Role
	if err := e.call("role.save", map[string]any{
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
	}, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		fmt.Fprintf(e.out, "saved role %s (%s)\n", saved.ID, saved.Name)
	})
}

func cmdRoleEdit(e *env, args []string) error {
	fs := flag.NewFlagSet("role edit", flag.ContinueOnError)
	name := fs.String("name", "", "new role name")
	desc := fs.String("desc", "", "new responsibilities")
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
	if err := e.call("role.delete", map[string]string{"role": pos[0]}, &out); err != nil {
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
	if err := e.call("role.reorder", map[string]any{"ids": ids}, &out); err != nil {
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
	setText := fs.String("set", "", "replace role long-term memory content")
	appendText := fs.String("append", "", "append a note to role long-term memory")
	clearMem := fs.Bool("clear", false, "clear role long-term memory")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "role memory"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse role memory <role> [--set TEXT | --append TEXT | --clear]")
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
	var out memResp
	switch {
	case *clearMem:
		if err := e.call("role.memory.set", map[string]any{"role": pos[0], "content": ""}, &out); err != nil {
			return err
		}
	case visited["set"]:
		if err := e.call("role.memory.set", map[string]any{"role": pos[0], "content": *setText}, &out); err != nil {
			return err
		}
	case visited["append"]:
		var cur memResp
		if err := e.call("role.memory.get", map[string]any{"role": pos[0]}, &cur); err != nil {
			return err
		}
		note := strings.TrimSpace(*appendText)
		next := cur.Content
		if note != "" {
			if next != "" {
				next += "\n"
			}
			if !strings.HasPrefix(note, "- ") && !strings.HasPrefix(note, "* ") {
				note = "- " + note
			}
			next += note
		}
		if err := e.call("role.memory.set", map[string]any{"id": cur.ID, "content": next}, &out); err != nil {
			return err
		}
	default:
		if err := e.call("role.memory.get", map[string]any{"role": pos[0]}, &out); err != nil {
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
