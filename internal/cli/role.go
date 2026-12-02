package cli

import (
	"flag"
	"fmt"
	"strings"

	"posse/internal/store"
)

func cmdRoleList(e *env, args []string) error {
	fs := flag.NewFlagSet("role list", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s", "role show <role>")
	}
	var r store.Role
	if err := e.call("role.get", map[string]string{"role": fs.Arg(0)}, &r); err != nil {
		return err
	}
	return e.emit(r, func() {
		fmt.Fprintf(e.out, "id:          %s\n", r.ID)
		fmt.Fprintf(e.out, "name:        %s\n", r.Name)
		fmt.Fprintf(e.out, "permission:  %s\n", r.Permission)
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
		if r.Description != "" {
			fmt.Fprintf(e.out, "description: %s\n", r.Description)
		}
	})
}

func cmdRoleAdd(e *env, args []string) error {
	fs := flag.NewFlagSet("role add", flag.ContinueOnError)
	name := fs.String("name", "", "role display name")
	desc := fs.String("desc", "", "role responsibilities")
	agentName := fs.String("agent", "", "agent name (claude|codex|antigravity|cursor|grok)")
	model := fs.String("model", "", "default model")
	effort := fs.String("effort", "", "default reasoning effort")
	perm := fs.String("permission", store.RolePermAsk, "permission mode (readonly|ask|skip)")
	ws := fs.String("workspace", "", "optional default workspace ID")
	color := fs.Int("color", 0, "palette color index (0..7)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*name) == "" {
		return fmt.Errorf("usage: %s", "role add --name <name> [--desc D] [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip] [--workspace W] [--color N]")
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
	ws := fs.String("workspace", "", "default workspace ID (empty string clears when passed)")
	color := fs.Int("color", -1, "palette color index (0..7)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s", "role edit <role> [--name N] [--desc D] [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip] [--workspace W] [--color N]")
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var cur store.Role
	if err := e.call("role.get", map[string]string{"role": fs.Arg(0)}, &cur); err != nil {
		return err
	}
	if set["name"] {
		cur.Name = *name
	}
	if set["desc"] {
		cur.Description = *desc
	}
	if set["agent"] {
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
	if set["color"] && *color >= 0 {
		cur.Color = *color
	}
	var saved store.Role
	if err := e.call("role.save", cur, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		fmt.Fprintf(e.out, "updated role %s (%s)\n", saved.ID, saved.Name)
	})
}

func cmdRoleRm(e *env, args []string) error {
	fs := flag.NewFlagSet("role rm", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s", "role rm <role>")
	}
	var out struct {
		Deleted string `json:"deleted"`
	}
	if err := e.call("role.delete", map[string]string{"role": fs.Arg(0)}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "removed role %s\n", out.Deleted)
	})
}

func cmdRoleInitPresets(e *env, args []string) error {
	fs := flag.NewFlagSet("role init-presets", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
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
