package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/daemon"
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
		Bots []store.Bot `json:"bots"`
	}
	if err := e.call("bot.list", nil, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if len(out.Bots) == 0 {
			fmt.Fprintln(e.out, "(no roles configured; run `posse role init-presets` or `posse role add --name <name>`)")
			return
		}
		for _, r := range out.Bots {
			agentStr := r.Agent
			if agentStr == "" {
				agentStr = "-"
			}
			line := fmt.Sprintf("%-14s  %-16s  perm=%-8s  agent=%-11s", r.ID, r.Name, r.Permission, agentStr)
			if r.Sandbox != "" {
				line += "  sandbox=" + r.Sandbox
			}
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
		BotID       string                     `json:"botId"`
		Discussions []store.BotDiscussionUsage `json:"discussions"`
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
		Role        store.Bot     `json:"role"`
		Soul        string        `json:"soul"`
		SoulBytes   int           `json:"soulBytes"`
		Memory      string        `json:"memory"`
		MemoryBytes int           `json:"memoryBytes"`
		Usage       roleShowUsage `json:"usage"`
	}
	if err := e.call("bot.detail", map[string]string{"role": pos[0]}, &detail); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
			if gerr := e.call("bot.get", map[string]string{"role": pos[0]}, &detail.Role); gerr != nil {
				return gerr
			}
		} else {
			return err
		}
	}
	r := detail.Role
	type roleShowOut struct {
		store.Bot
		Soul        string        `json:"soul,omitempty"`
		SoulBytes   int           `json:"soulBytes,omitempty"`
		Memory      string        `json:"memory,omitempty"`
		MemoryBytes int           `json:"memoryBytes,omitempty"`
		Usage       roleShowUsage `json:"usage"`
	}
	out := roleShowOut{
		Bot:         r,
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
		if r.Sandbox != "" {
			fmt.Fprintf(e.out, "sandbox:     %s\n", r.Sandbox)
		}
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
		if len(r.WritePaths) > 0 {
			fmt.Fprintf(e.out, "writePaths:  %s\n", strings.Join(r.WritePaths, ", "))
		}
		if len(r.ReadOnlyHosts) > 0 {
			fmt.Fprintf(e.out, "hosts:       %s\n", strings.Join(r.ReadOnlyHosts, ", "))
		}
		if len(r.TrustedScripts) > 0 {
			fmt.Fprintf(e.out, "scripts:     %s\n", strings.Join(r.TrustedScripts, ", "))
		}
		if len(r.AllowedMCPServers) > 0 {
			fmt.Fprintf(e.out, "mcp:         %s\n", strings.Join(r.AllowedMCPServers, ", "))
		}
		if len(r.AllowedPlugins) > 0 {
			fmt.Fprintf(e.out, "plugins:     %s\n", strings.Join(r.AllowedPlugins, ", "))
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
	agentName := fs.String("agent", "", "agent name (claude|codex|antigravity|grok|opencode)")
	model := fs.String("model", "", "default model")
	effort := fs.String("effort", "", "default reasoning effort")
	perm := fs.String("permission", store.BotPermAsk, "permission mode (readonly|ask|skip)")
	sandbox := fs.String("sandbox", "", "sandbox boundary (readonly|workspace|host; empty derives from permission)")
	ws := fs.String("workspace", "", "optional default workspace ID or name")
	color := fs.Int("color", 0, "palette color index (0..5)")
	avatar := fs.String("avatar", "", "optional custom avatar image path")
	var readOnlyHosts, trustedScripts, writePaths, allowMCP, allowPlugins multiFlag
	fs.Var(&readOnlyHosts, "read-only-host", "allowed HTTPS read-only query host (repeatable)")
	fs.Var(&trustedScripts, "trusted-script", "trusted script absolute path or directory ending with / (repeatable)")
	fs.Var(&writePaths, "write-path", "allowed write path glob (repeatable)")
	fs.Var(&allowMCP, "allow-mcp-server", "allowed MCP server name exempt from ask/readonly blocking (repeatable)")
	fs.Var(&allowPlugins, "allow-plugin", "allowed Posse plugin ID for plugin.cliExec under external/readonly sessions (repeatable)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || strings.TrimSpace(*name) == "" {
		return fmt.Errorf("usage: posse role add --name <name> [--desc D] [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip] [--sandbox readonly|workspace|host] [--workspace W] [--color 0..5] [--avatar PATH] [--write-path P]... [--read-only-host HOST]... [--trusted-script PATH]... [--allow-mcp-server NAME]... [--allow-plugin ID]...")
	}
	params := map[string]any{
		"name":               *name,
		"description":        *desc,
		"agent":              *agentName,
		"model":              *model,
		"effort":             *effort,
		"permission":         *perm,
		"sandbox":            *sandbox,
		"defaultWorkspaceId": *ws,
		"color":              *color,
		"avatarPath":         *avatar,
		"writePaths":         []string(writePaths),
		"readOnlyHosts":      []string(readOnlyHosts),
		"trustedScripts":     []string(trustedScripts),
		"allowedMcpServers":  []string(allowMCP),
		"allowedPlugins":     []string(allowPlugins),
		"caller":             os.Getenv("POSSE_TERMINAL_ID"),
	}
	if strings.TrimSpace(*soul) != "" {
		params["soul"] = *soul
	}
	var saved store.Bot
	if err := e.call("bot.save", params, &saved); err != nil {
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
	sandbox := fs.String("sandbox", "", "sandbox boundary (readonly|workspace|host)")
	clearSandbox := fs.Bool("clear-sandbox", false, "clear explicit sandbox and derive from permission")
	ws := fs.String("workspace", "", "default workspace ID or name (empty string clears when passed)")
	color := fs.Int("color", 0, "palette color index (0..5)")
	avatar := fs.String("avatar", "", "custom avatar image path")
	clearAvatar := fs.Bool("clear-avatar", false, "remove custom avatar")
	var readOnlyHosts, trustedScripts, writePaths, allowMCP, allowPlugins multiFlag
	fs.Var(&readOnlyHosts, "read-only-host", "replace read-only host allowlist (repeatable)")
	fs.Var(&trustedScripts, "trusted-script", "replace trusted scripts allowlist (repeatable)")
	fs.Var(&writePaths, "write-path", "replace allowed write paths (repeatable)")
	fs.Var(&allowMCP, "allow-mcp-server", "replace allowed MCP server names (repeatable)")
	fs.Var(&allowPlugins, "allow-plugin", "replace allowed Posse plugin IDs (repeatable)")
	clearHosts := fs.Bool("clear-read-only-hosts", false, "clear read-only host allowlist")
	clearScripts := fs.Bool("clear-trusted-scripts", false, "clear trusted scripts allowlist")
	clearWritePaths := fs.Bool("clear-write-paths", false, "clear allowed write paths")
	clearAllowMCP := fs.Bool("clear-allow-mcp-servers", false, "clear allowed MCP server names")
	clearAllowPlugins := fs.Bool("clear-allow-plugins", false, "clear allowed Posse plugin IDs")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "role edit"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse role edit <role> [--name N] [--desc D] [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip] [--sandbox readonly|workspace|host] [--clear-sandbox] [--workspace W] [--color 0..5] [--avatar PATH] [--clear-avatar]")
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var cur store.Bot
	if err := e.call("bot.get", map[string]string{"role": pos[0]}, &cur); err != nil {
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
		if !set["sandbox"] && !*clearSandbox && cur.Permission == store.BotPermReadOnly && cur.Sandbox != "" && cur.Sandbox != agent.SandboxReadOnly {
			cur.Sandbox = ""
		}
	}
	if *clearSandbox {
		cur.Sandbox = ""
	} else if set["sandbox"] {
		cur.Sandbox = *sandbox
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
	if *clearWritePaths {
		cur.WritePaths = nil
	} else if set["write-path"] {
		cur.WritePaths = []string(writePaths)
	}
	if *clearAllowMCP {
		cur.AllowedMCPServers = []string{}
	} else if set["allow-mcp-server"] {
		cur.AllowedMCPServers = []string(allowMCP)
	}
	if *clearAllowPlugins {
		cur.AllowedPlugins = []string{}
	} else if set["allow-plugin"] {
		cur.AllowedPlugins = []string(allowPlugins)
	}
	params := map[string]any{
		"id":                 cur.ID,
		"name":               cur.Name,
		"description":        cur.Description,
		"agent":              cur.Agent,
		"model":              cur.Model,
		"effort":             cur.Effort,
		"permission":         cur.Permission,
		"sandbox":            cur.Sandbox,
		"color":              cur.Color,
		"avatar":             cur.Avatar,
		"defaultWorkspaceId": cur.DefaultWorkspaceID,
		"writePaths":         cur.WritePaths,
		"readOnlyHosts":      cur.ReadOnlyHosts,
		"trustedScripts":     cur.TrustedScripts,
		"caller":             os.Getenv("POSSE_TERMINAL_ID"),
	}
	if *clearSandbox {
		params["clearSandbox"] = true
	}
	if *clearAllowMCP || set["allow-mcp-server"] {
		params["allowedMcpServers"] = cur.AllowedMCPServers
	}
	if *clearAllowPlugins || set["allow-plugin"] {
		params["allowedPlugins"] = cur.AllowedPlugins
	}
	if set["soul"] {
		params["soul"] = *soul
	}
	if *clearAvatar {
		params["avatarRemove"] = true
	} else if set["avatar"] {
		params["avatarPath"] = *avatar
	}
	var saved store.Bot
	if err := e.call("bot.save", params, &saved); err != nil {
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
	if err := e.call("bot.delete", map[string]string{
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
		Added []store.Bot `json:"added"`
		Bots  []store.Bot `json:"bots"`
	}
	if err := e.call("bot.presets", nil, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "added %d preset role(s), %d total\n", len(out.Added), len(out.Bots))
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
		var r store.Bot
		if err := e.call("bot.get", map[string]string{"role": sel}, &r); err != nil {
			return err
		}
		ids = append(ids, r.ID)
	}
	var out struct {
		Bots []store.Bot `json:"bots"`
	}
	if err := e.call("bot.reorder", map[string]any{
		"ids":    ids,
		"caller": os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		for i, r := range out.Bots {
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
		ID                string `json:"id"`
		Content           string `json:"content"`
		Bytes             int    `json:"bytes"`
		InjectLimitBytes  int    `json:"injectLimitBytes,omitempty"`
		InjectTruncated   bool   `json:"injectTruncated,omitempty"`
		Entries           int    `json:"entries,omitempty"`
		AnchoredEntries   int    `json:"anchoredEntries,omitempty"`
		UnanchoredEntries int    `json:"unanchoredEntries,omitempty"`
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
		if err := e.call("bot.memory.set", p, &out); err != nil {
			return err
		}
	case visited["set"]:
		p := baseParams()
		p["mode"] = "set"
		p["content"] = *setText
		if err := e.call("bot.memory.set", p, &out); err != nil {
			return err
		}
	case visited["append"]:
		p := baseParams()
		p["mode"] = "append"
		p["content"] = *appendText
		if err := e.call("bot.memory.set", p, &out); err != nil {
			return err
		}
	default:
		if err := e.call("bot.memory.get", baseParams(), &out); err != nil {
			return err
		}
	}
	if out.InjectLimitBytes == 0 {
		out.InjectLimitBytes = 4000
		out.InjectTruncated = out.Bytes > out.InjectLimitBytes
	}
	if out.Entries == 0 && out.Content != "" {
		entries, anchored := daemon.AnalyzeRoleMemory(out.Content)
		out.Entries = entries
		out.AnchoredEntries = anchored
		out.UnanchoredEntries = entries - anchored
	}
	wrote := visited["set"] || visited["append"]
	return e.emit(out, func() {
		if wrote {
			if out.InjectTruncated && out.InjectLimitBytes > 0 {
				fmt.Fprintf(e.errOut, "(note: MEMORY.md is %d/%d bytes; older entries exceed prompt injection budget — compact with --set)\n", out.Bytes, out.InjectLimitBytes)
			}
			if out.UnanchoredEntries > 0 {
				fmt.Fprintf(e.errOut, "(tip: %d/%d memory entries lack L2 provenance refs; prefer adding (ref: file.go | commit SHA | TestName | session ID#seq))\n", out.UnanchoredEntries, out.Entries)
			}
		}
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
		ID               string `json:"id"`
		Content          string `json:"content"`
		Bytes            int    `json:"bytes"`
		InjectLimitBytes int    `json:"injectLimitBytes,omitempty"`
		InjectTruncated  bool   `json:"injectTruncated,omitempty"`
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
		if err := e.call("bot.soul.set", p, &out); err != nil {
			return err
		}
	case visited["set"]:
		p["content"] = *setText
		if err := e.call("bot.soul.set", p, &out); err != nil {
			return err
		}
	default:
		if err := e.call("bot.soul.get", p, &out); err != nil {
			return err
		}
	}
	return e.emit(out, func() {
		if visited["set"] && out.InjectTruncated && out.InjectLimitBytes > 0 {
			fmt.Fprintf(e.errOut, "(note: SOUL.md is %d/%d bytes; trailing content exceeds prompt injection budget)\n", out.Bytes, out.InjectLimitBytes)
		}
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
- If POSSE_BOT_ID is set (a role-bound terminal):
  - Read current files before proposing changes:
    posse role memory --self
    posse role soul --self
- If POSSE_BOT_ID is empty (an unbound workspace terminal) or the lesson spans multiple roles:
  - Run: posse role list
  - Read each candidate role's memory/soul if needed:
    posse role memory <role>
    posse role soul <role>
- If Posse daemon is unavailable, fall back to proposing edits for the repository's AGENTS.md only.

## 3. Route Each Lesson to the Right Home & Attach L2 Provenance Anchors
- Role MEMORY.md (default for role-specific lessons): recurring conventions, pitfalls, debugging recipes, and commands for that role.
  - Format every bullet with a date and at least one verifiable L2 provenance anchor so future sessions can verify in one hop whether the rule still holds after refactors:
    - [YYYY-MM-DD] <concise rule or fix> (ref: <path/file.go[:line] | commit SHA | TestName | session <id>#<seq>>)
  - Keep entries concise; prefer merging or replacing superseded bullets whose (ref: ...) targets moved or changed rather than stacking conflicting rules.
  - Prompt injection is capped at 4000 bytes (newest trailing entries win when oversized); when approaching 4000 bytes, propose a deduplicated/compacted --set replacement.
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
				Bot           store.Bot                `json:"bot"`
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
		if err := e.call("bot.chat.list", nil, &out); err != nil {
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
				line := fmt.Sprintf("%-14s  %-16s  chat=%s", it.Bot.ID, it.Bot.Name, dmKey)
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
	if err := e.call("bot.chat.open", map[string]string{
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
	if err := e.call("bot.chat.reset", map[string]string{
		"role":   pos[0],
		"caller": os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "reset %s -> %s\n", out.Archived, out.Discussion.Key)
	})
}

func cmdBotDiscover(e *env, args []string) error {
	fs := flag.NewFlagSet("bot discover", flag.ContinueOnError)
	ws := fs.String("workspace", "", "registered workspace ID or name")
	dir := fs.String("dir", "", "registered workspace directory")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse bot discover [--workspace W | --dir D]")
	}
	params := map[string]any{
		"workspace": strings.TrimSpace(*ws),
	}
	if d := strings.TrimSpace(*dir); d != "" {
		params["dir"] = filePath(d)
	}
	var out struct {
		Dir  string `json:"dir"`
		Bots []struct {
			Name        string `json:"name"`
			Description string `json:"description,omitempty"`
			Agent       string `json:"agent,omitempty"`
			Source      string `json:"source,omitempty"`
		} `json:"bots"`
	}
	if err := e.call("bot.discover", params, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if len(out.Bots) == 0 {
			fmt.Fprintln(e.out, "(no repository bot definitions found)")
			return
		}
		for _, b := range out.Bots {
			fmt.Fprintf(e.out, "%-18s  agent=%-11s  source=%s\n", b.Name, dash(b.Agent), b.Source)
		}
	})
}

func cmdBotGenerate(e *env, args []string) error {
	fs := flag.NewFlagSet("bot generate", flag.ContinueOnError)
	locale := fs.String("locale", "", "preferred output locale (e.g. en, zh-Hans)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot generate"); err != nil {
		return err
	}
	var out struct {
		Role      store.Bot `json:"role"`
		Soul      string    `json:"soul,omitempty"`
		Generator string    `json:"generator"`
	}
	if err := e.call("bot.generate", map[string]any{
		"prompt": strings.Join(pos, " "),
		"locale": strings.TrimSpace(*locale),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "generated bot draft %q via %s (agent=%s perm=%s)\n", out.Role.Name, out.Generator, dash(out.Role.Agent), out.Role.Permission)
		if out.Role.Description != "" {
			fmt.Fprintf(e.out, "description: %s\n", out.Role.Description)
		}
	})
}

func cmdBotUsage(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("bot usage", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot usage"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse bot usage <bot>")
	}
	var out struct {
		BotID       string                     `json:"botId"`
		Discussions []store.BotDiscussionUsage `json:"discussions"`
		Schedules   []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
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
	if err := e.call("bot.usage", map[string]string{"role": pos[0]}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "bot:         %s\n", out.BotID)
		fmt.Fprintf(e.out, "discussions: %d\n", len(out.Discussions))
		fmt.Fprintf(e.out, "schedules:   %d\n", len(out.Schedules))
		fmt.Fprintf(e.out, "feishu:      %d\n", len(out.LarkBots))
		fmt.Fprintf(e.out, "terminals:   %d\n", len(out.Terminals))
		if len(out.DeleteBlockedBy) > 0 {
			fmt.Fprintf(e.out, "blocked by:  %s\n", strings.Join(out.DeleteBlockedBy, ", "))
		}
	})
}

func cmdBotChatCreate(e *env, args []string) error {
	fs := flag.NewFlagSet("bot chat create", flag.ContinueOnError)
	ws := fs.String("workspace", "", "workspace ID or name")
	title := fs.String("title", "", "optional chat title")
	parent := fs.String("parent", "", "optional parent discussion key")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot chat create"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse bot chat create <bot> [--workspace W] [--title T] [--parent KEY]")
	}
	var out struct {
		Discussion store.Discussion `json:"discussion"`
		Member     store.Member     `json:"member"`
		Created    bool             `json:"created"`
	}
	if err := e.call("bot.chat.create", map[string]any{
		"role":        pos[0],
		"workspaceId": strings.TrimSpace(*ws),
		"title":       strings.TrimSpace(*title),
		"parentKey":   strings.TrimSpace(*parent),
		"caller":      os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "%s  %s  member=%s\n", out.Discussion.Key, out.Discussion.Title, out.Member.ID)
	})
}

func cmdBotChatWorkspace(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("bot chat workspace", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return need(nil, 2, "bot chat workspace")
	}
	var out map[string]any
	if err := e.call("bot.chat.workspace", map[string]any{
		"discussion": pos[0],
		"workspace":  pos[1],
		"caller":     os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "updated workspace of %s to %s\n", pos[0], pos[1])
	})
}

func cmdBotChatConfig(e *env, args []string) error {
	fs := flag.NewFlagSet("bot chat config", flag.ContinueOnError)
	ws := fs.String("workspace", "", "workspace ID or name")
	perm := fs.String("permission", "", "permission mode (readonly|ask|skip)")
	sandbox := fs.String("sandbox", "", "sandbox boundary (readonly|workspace|host)")
	model := fs.String("model", "", "model override")
	effort := fs.String("effort", "", "reasoning effort override")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot chat config"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse bot chat config <discussion> [--workspace W] [--permission readonly|ask|skip] [--sandbox readonly|workspace|host] [--model M] [--effort E]")
	}
	params := map[string]any{
		"discussion": pos[0],
		"caller":     os.Getenv("POSSE_TERMINAL_ID"),
	}
	changed := false
	fs.Visit(func(f *flag.Flag) {
		changed = true
		switch f.Name {
		case "workspace":
			params["workspace"] = *ws
		case "permission":
			params["permission"] = *perm
		case "sandbox":
			params["sandbox"] = *sandbox
		case "model":
			params["model"] = *model
		case "effort":
			params["effort"] = *effort
		}
	})
	if !changed {
		return fmt.Errorf("nothing to change: pass --workspace, --permission, --sandbox, --model or --effort")
	}
	var out map[string]any
	if err := e.call("bot.chat.config", params, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "updated bot chat config for %s\n", pos[0])
	})
}

// cmdBotChatSend 打开机器人 1:1 直聊并发送消息，可选等待回复/收敛（受 discussion.post userOnly 限制，task worker 不可调用）。
func cmdBotChatSend(e *env, args []string) error {
	fs := flag.NewFlagSet("bot chat send", flag.ContinueOnError)
	ws := fs.String("workspace", "", "optional workspace ID or name")
	wait := fs.Bool("wait", false, "wait until the bot replies or settles")
	until := fs.String("until", "settled", "wait condition when --wait is set (reply|question|permission|settled)")
	timeout := fs.Duration("timeout", 10*time.Minute, "wait timeout when --wait is set")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "bot chat send"); err != nil {
		return err
	}
	botSel := pos[0]
	body := strings.TrimSpace(strings.Join(pos[1:], " "))
	if body == "" {
		return fmt.Errorf("usage: posse bot chat send <bot> <text> [--workspace W] [--wait] [--until reply|question|permission|settled] [--timeout 10m]")
	}

	var opened struct {
		Discussion store.Discussion `json:"discussion"`
		Member     store.Member     `json:"member"`
		Created    bool             `json:"created"`
	}
	if err := e.call("bot.chat.open", map[string]string{
		"role":        botSel,
		"workspaceId": strings.TrimSpace(*ws),
		"caller":      os.Getenv("POSSE_TERMINAL_ID"),
	}, &opened); err != nil {
		return err
	}

	var posted struct {
		Message    discMsg    `json:"message"`
		Execution  *discExec  `json:"execution,omitempty"`
		Executions []discExec `json:"executions,omitempty"`
	}
	if err := e.call("discussion.post", map[string]any{
		"discussion": opened.Discussion.Key,
		"body":       body,
		"caller":     caller(),
	}, &posted); err != nil {
		return err
	}

	var waitRes *discWaitOut
	if *wait {
		execIDs := make([]string, 0, len(posted.Executions))
		for _, x := range posted.Executions {
			if x.ID != "" {
				execIDs = append(execIDs, x.ID)
			}
		}
		if len(execIDs) == 0 && posted.Execution != nil && posted.Execution.ID != "" {
			execIDs = append(execIDs, posted.Execution.ID)
		}
		wparams := map[string]any{
			"discussion": opened.Discussion.Key,
			"afterSeq":   posted.Message.Seq,
			"until":      strings.TrimSpace(*until),
			"timeoutMs":  timeout.Milliseconds(),
		}
		if len(execIDs) > 0 {
			wparams["executions"] = execIDs
		}
		var wr discWaitOut
		if err := e.callWait("discussion.wait", wparams, &wr); err != nil {
			return err
		}
		waitRes = &wr
	}

	out := map[string]any{
		"discussion": opened.Discussion,
		"message":    posted.Message,
		"executions": posted.Executions,
	}
	if waitRes != nil {
		out["wait"] = waitRes
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "sent #%d to %s (%s)\n", posted.Message.Seq, opened.Discussion.Key, opened.Discussion.Title)
		if waitRes != nil {
			printDiscWait(e.out, *waitRes)
		}
	})
}

func cmdBotExport(e *env, args []string) error {
	fs := flag.NewFlagSet("bot export", flag.ContinueOnError)
	outFile := fs.String("o", "", "write bundle to file path")
	format := fs.String("format", "json", "export format (json|md)")
	includeMem := fs.Bool("include-memory", false, "include bot MEMORY.md in the exported JSON bundle")
	noAssets := fs.Bool("no-assets", false, "exclude referenced local skills and script files from the exported JSON bundle")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot export"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("unexpected extra argument %q (use -o <file> to write to a file)", pos[1])
	}
	fmtNorm := strings.ToLower(strings.TrimSpace(*format))
	if fmtNorm == "" {
		fmtNorm = "json"
	}
	if fmtNorm == "markdown" {
		fmtNorm = "md"
	}
	if fmtNorm != "json" && fmtNorm != "md" {
		return fmt.Errorf("unsupported format %q (json, md)", *format)
	}
	if fmtNorm == "md" && *includeMem {
		return fmt.Errorf("cannot combine --format md with --include-memory")
	}

	params := map[string]any{
		"bot":           pos[0],
		"format":        fmtNorm,
		"includeMemory": *includeMem,
		"autoAssets":    fmtNorm == "json" && !*noAssets,
		"caller":        os.Getenv("POSSE_TERMINAL_ID"),
	}
	var raw json.RawMessage
	if err := e.call("bot.export", params, &raw); err != nil {
		return err
	}

	if fmtNorm == "md" {
		var mdRes struct {
			Format   string `json:"format"`
			Filename string `json:"filename"`
			Content  string `json:"content"`
		}
		if err := json.Unmarshal(raw, &mdRes); err != nil {
			return fmt.Errorf("decode markdown export: %w", err)
		}
		if path := strings.TrimSpace(*outFile); path != "" {
			if werr := os.WriteFile(path, []byte(mdRes.Content), 0o600); werr != nil {
				return fmt.Errorf("write %s: %w", path, werr)
			}
			return e.emit(map[string]any{"path": path, "format": "md"}, func() {
				fmt.Fprintf(e.out, "exported bot markdown to %s\n", path)
			})
		}
		return e.emit(raw, func() {
			_, _ = fmt.Fprint(e.out, mdRes.Content)
		})
	}

	pretty, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		pretty = raw
	}
	pretty = append(pretty, '\n')
	if path := strings.TrimSpace(*outFile); path != "" {
		if werr := os.WriteFile(path, pretty, 0o600); werr != nil {
			return fmt.Errorf("write %s: %w", path, werr)
		}
		return e.emit(map[string]any{"path": path, "format": "json"}, func() {
			fmt.Fprintf(e.out, "exported bot bundle to %s\n", path)
		})
	}
	return e.emit(raw, func() {
		_, _ = e.out.Write(pretty)
	})
}

func cmdBotImport(e *env, args []string) error {
	fs := flag.NewFlagSet("bot import", flag.ContinueOnError)
	name := fs.String("name", "", "override imported bot name")
	workspace := fs.String("workspace", "", "optional default workspace ID or name")
	onConflict := fs.String("on-conflict", "rename", "conflict handling (rename|fail)")
	skillMode := fs.String("skill-mode", "bundle", "bundled skill install mode (bundle|reuse|none)")
	noScripts := fs.Bool("no-scripts", false, "skip installing bundled scripts")
	noMemory := fs.Bool("no-memory", false, "skip importing bundled MEMORY.md")
	noAllowlists := fs.Bool("no-allowlists", false, "skip importing readOnlyHosts and allowedMcpServers")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot import"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("unexpected extra argument %q", pos[1])
	}
	text, err := readSpec("", pos[0])
	if err != nil {
		return err
	}
	if len(text) > 2<<20 {
		return fmt.Errorf("bot bundle is too large (max 2 MiB)")
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return fmt.Errorf("bot bundle is empty")
	}

	params := map[string]any{
		"name":             strings.TrimSpace(*name),
		"workspace":        strings.TrimSpace(*workspace),
		"onConflict":       strings.TrimSpace(*onConflict),
		"skillMode":        strings.TrimSpace(*skillMode),
		"importScripts":    !*noScripts,
		"importMemory":     !*noMemory,
		"importAllowlists": !*noAllowlists,
		"caller":           os.Getenv("POSSE_TERMINAL_ID"),
	}
	if pos[0] != "-" {
		params["filename"] = filepath.Base(pos[0])
	}
	if (trimmed[0] == '{' || trimmed[0] == '"') && json.Valid([]byte(trimmed)) {
		params["bundle"] = json.RawMessage(trimmed)
	} else {
		params["markdown"] = text
	}

	var out struct {
		Bot              store.Bot `json:"bot"`
		Format           string    `json:"format"`
		RenamedFrom      string    `json:"renamedFrom,omitempty"`
		InstalledSkills  []string  `json:"installedSkills,omitempty"`
		ReusedSkills     []string  `json:"reusedSkills,omitempty"`
		InstalledScripts []string  `json:"installedScripts,omitempty"`
		Warnings         []string  `json:"warnings,omitempty"`
	}
	return e.do("bot.import", params, &out, func() {
		fmt.Fprintf(e.out, "imported bot %s (%s) [perm=%s]\n", out.Bot.ID, out.Bot.Name, out.Bot.Permission)
		if out.RenamedFrom != "" {
			fmt.Fprintf(e.out, "  renamed from: %s\n", out.RenamedFrom)
		}
		if len(out.InstalledSkills) > 0 {
			fmt.Fprintf(e.out, "  skills installed: %s\n", strings.Join(out.InstalledSkills, ", "))
		}
		if len(out.ReusedSkills) > 0 {
			fmt.Fprintf(e.out, "  skills reused: %s\n", strings.Join(out.ReusedSkills, ", "))
		}
		if len(out.InstalledScripts) > 0 {
			fmt.Fprintf(e.out, "  scripts installed (%d):\n", len(out.InstalledScripts))
			for _, sp := range out.InstalledScripts {
				fmt.Fprintf(e.out, "    - %s\n", sp)
			}
		}
		for _, w := range out.Warnings {
			fmt.Fprintf(e.out, "  warning: %s\n", w)
		}
	})
}
