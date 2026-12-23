package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/instructions"
	"posse/internal/memory"
	"posse/internal/skills"
)

func resolveAssetDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		return filePath(dir)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return cwd
}

func skillStateName(st skills.State) string {
	switch st {
	case skills.On:
		return "on"
	case skills.Manual:
		return "manual"
	case skills.Off:
		return "off"
	case skills.Shadowed:
		return "shadowed"
	default:
		return "unseen"
	}
}

func agentStatusMap(statuses [skills.NumAgents]skills.Status) map[string]string {
	m := make(map[string]string, len(skills.Agents))
	for _, a := range skills.Agents {
		if statuses[a].State != skills.Unseen {
			m[a.String()] = skillStateName(statuses[a].State)
		}
	}
	return m
}

func cmdSkillList(e *env, args []string) error {
	fs := flag.NewFlagSet("agent skill list", flag.ContinueOnError)
	dir := fs.String("dir", "", "workspace directory (defaults to current directory)")
	filterAgent := fs.String("agent", "", "filter by agent (claude|codex|grok|antigravity|opencode)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse agent skill list [--dir D] [--agent A]")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cat := skills.Scan(skills.Options{Home: userHome, Dir: resolveAssetDir(*dir)})
	wantAgent := agent.NormalizeName(*filterAgent)

	type skillRow struct {
		Name        string            `json:"name"`
		Scope       skills.Scope      `json:"scope"`
		Description string            `json:"description,omitempty"`
		File        string            `json:"file"`
		Agents      map[string]string `json:"agents"`
	}
	rows := make([]skillRow, 0, len(cat.Skills))
	for _, sk := range cat.Skills {
		am := agentStatusMap(sk.Agents)
		if wantAgent != "" {
			if _, ok := am[wantAgent]; !ok {
				continue
			}
		}
		rows = append(rows, skillRow{
			Name:        sk.Name,
			Scope:       sk.Scope,
			Description: sk.Description,
			File:        sk.File,
			Agents:      am,
		})
	}
	return e.emit(map[string]any{"skills": rows, "issues": cat.Issues}, func() {
		if len(rows) == 0 {
			fmt.Fprintln(e.out, "(no skills found)")
			return
		}
		for _, r := range rows {
			var ags []string
			for _, a := range skills.Agents {
				if st, ok := r.Agents[a.String()]; ok {
					ags = append(ags, a.String()+"="+st)
				}
			}
			fmt.Fprintf(e.out, "%-24s  %-7s  [%s]  %s\n", r.Name, r.Scope, strings.Join(ags, ","), r.File)
		}
	})
}

func cmdSkillPosseStatus(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("agent skill posse-status", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse agent skill posse-status")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	st := skills.ReadPosse(userHome)
	out := map[string]any{
		"version":     skills.PosseVersion(),
		"installed":   st.Installed(),
		"current":     st.Current(),
		"claude":      st.Claude,
		"npx":         st.NPX,
		"missing":     st.Missing,
		"outdated":    st.Outdated,
		"taken":       st.Taken,
		"claudeTaken": st.ClaudeTaken,
		"pending":     st.Pending(),
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "posse skills v%s: installed=%v current=%v claude=%v\n", skills.PosseVersion(), st.Installed(), st.Current(), st.Claude)
		if len(st.Missing) > 0 {
			fmt.Fprintf(e.out, "  missing:  %s\n", strings.Join(st.Missing, ", "))
		}
		if len(st.Outdated) > 0 {
			fmt.Fprintf(e.out, "  outdated: %s\n", strings.Join(st.Outdated, ", "))
		}
		if len(st.Taken) > 0 {
			fmt.Fprintf(e.out, "  taken:    %s\n", strings.Join(st.Taken, ", "))
		}
	})
}

func cmdSkillPosseInstall(e *env, args []string) error {
	fs := flag.NewFlagSet("agent skill posse-install", flag.ContinueOnError)
	var names multiFlag
	fs.Var(&names, "name", "specific built-in Posse skill name to install (repeatable; defaults to all pending)")
	linkClaude := fs.Bool("claude", false, "also link into ~/.claude/skills")
	noClaude := fs.Bool("no-claude", false, "do not link into ~/.claude/skills")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || (*linkClaude && *noClaude) {
		return fmt.Errorf("usage: posse agent skill posse-install [--name N]... [--claude|--no-claude]")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	st := skills.ReadPosse(userHome)
	target := []string(names)
	if len(target) == 0 {
		target = st.Pending()
	}
	claude := st.LinkClaude()
	if *linkClaude {
		claude = true
	}
	if *noClaude {
		claude = false
	}
	if len(target) > 0 {
		if err := skills.CopyPosse(userHome, target, claude); err != nil {
			return err
		}
	}
	after := skills.ReadPosse(userHome)
	out := map[string]any{
		"installed": target,
		"claude":    claude,
		"current":   after.Current(),
	}
	return e.emit(out, func() {
		if len(target) == 0 {
			fmt.Fprintln(e.out, "all built-in Posse skills are already up to date")
			return
		}
		fmt.Fprintf(e.out, "installed Posse skills: %s (claude=%v)\n", strings.Join(target, ", "), claude)
	})
}

func cmdAgentMCPList(e *env, args []string) error {
	fs := flag.NewFlagSet("agent mcp list", flag.ContinueOnError)
	dir := fs.String("dir", "", "workspace directory (defaults to current directory)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse agent mcp list [--dir D]")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cat := skills.ScanMCP(ctx, skills.MCPOptions{Home: userHome, Dir: resolveAssetDir(*dir)})

	type mcpRow struct {
		Name   string            `json:"name"`
		Agents map[string]string `json:"agents"`
		Defs   []skills.MCPDef   `json:"defs"`
	}
	rows := make([]mcpRow, 0, len(cat.Servers))
	for _, sv := range cat.Servers {
		rows = append(rows, mcpRow{
			Name:   sv.Name,
			Agents: agentStatusMap(sv.Agents),
			Defs:   sv.Defs,
		})
	}
	return e.emit(map[string]any{"servers": rows, "issues": cat.Issues}, func() {
		if len(rows) == 0 {
			fmt.Fprintln(e.out, "(no MCP servers configured)")
			return
		}
		for _, r := range rows {
			var ags []string
			for _, a := range skills.Agents {
				if st, ok := r.Agents[a.String()]; ok {
					ags = append(ags, a.String()+"="+st)
				}
			}
			fmt.Fprintf(e.out, "%-24s  [%s]  (%d def(s))\n", r.Name, strings.Join(ags, ","), len(r.Defs))
		}
	})
}

func cmdAgentMemoryList(e *env, args []string) error {
	fs := flag.NewFlagSet("agent memory list", flag.ContinueOnError)
	dir := fs.String("dir", "", "workspace directory (defaults to current directory)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse agent memory list [--dir D]")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cat := memory.Scan(memory.Options{Home: userHome, Dir: resolveAssetDir(*dir)})
	type memRow struct {
		ID          string       `json:"id"`
		Agent       string       `json:"agent"`
		Scope       memory.Scope `json:"scope"`
		Kind        string       `json:"kind"`
		Title       string       `json:"title"`
		Description string       `json:"description,omitempty"`
		Path        string       `json:"path,omitempty"`
		ReadOnly    bool         `json:"readOnly,omitempty"`
		Bytes       int64        `json:"bytes"`
	}
	rows := make([]memRow, 0, len(cat.Entries))
	for _, en := range cat.Entries {
		rows = append(rows, memRow{
			ID:          en.ID,
			Agent:       en.Agent.String(),
			Scope:       en.Scope,
			Kind:        en.Kind,
			Title:       en.Title,
			Description: en.Description,
			Path:        en.Path,
			ReadOnly:    en.ReadOnly,
			Bytes:       en.Bytes,
		})
	}
	return e.emit(map[string]any{"entries": rows, "claudeMemoryDir": cat.ClaudeMemoryDir, "grokWorkspaceDir": cat.GrokWorkspaceDir}, func() {
		if len(rows) == 0 {
			fmt.Fprintln(e.out, "(no agent memory entries found)")
			return
		}
		for _, r := range rows {
			loc := r.Path
			if loc == "" {
				loc = r.ID
			}
			fmt.Fprintf(e.out, "%-10s  %-8s  %-10s  %-24s  %s\n", r.Agent, r.Scope, r.Kind, r.Title, loc)
		}
	})
}

func cmdAgentMemoryRead(e *env, args []string) error {
	fs := flag.NewFlagSet("agent memory read", flag.ContinueOnError)
	dir := fs.String("dir", "", "workspace directory (defaults to current directory)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "agent memory read"); err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cat := memory.Scan(memory.Options{Home: userHome, Dir: resolveAssetDir(*dir)})
	sel := pos[0]
	absSel := filePath(sel)
	var matched *memory.Entry
	for i := range cat.Entries {
		en := &cat.Entries[i]
		if en.ID == sel || en.Path == sel || (en.Path != "" && filepath.Clean(en.Path) == filepath.Clean(absSel)) {
			matched = en
			break
		}
	}
	if matched == nil {
		return fmt.Errorf("agent memory entry %q not found", sel)
	}
	content := matched.Content
	if matched.Path != "" {
		b, rerr := os.ReadFile(matched.Path)
		if rerr != nil {
			return rerr
		}
		content = string(b)
	}
	return e.emit(map[string]any{
		"id":      matched.ID,
		"agent":   matched.Agent.String(),
		"title":   matched.Title,
		"path":    matched.Path,
		"content": content,
	}, func() {
		fmt.Fprint(e.out, content)
		if !strings.HasSuffix(content, "\n") {
			fmt.Fprintln(e.out)
		}
	})
}

func cmdAgentMemoryCreate(e *env, args []string) error {
	fs := flag.NewFlagSet("agent memory create", flag.ContinueOnError)
	agentName := fs.String("agent", "claude", "target agent: claude or grok")
	slug := fs.String("slug", "", "memory slug")
	memType := fs.String("type", memory.TypeFeedback, "Claude memory type (feedback|project|user|reference)")
	desc := fs.String("desc", "", "short description")
	dir := fs.String("dir", "", "workspace directory (defaults to current directory)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || strings.TrimSpace(*slug) == "" {
		return fmt.Errorf("usage: posse agent memory create --agent claude|grok --slug S [--dir D] [--type feedback|project|user|reference] [--desc D]")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cat := memory.Scan(memory.Options{Home: userHome, Dir: resolveAssetDir(*dir)})
	var createdPath string
	switch agent.NormalizeName(*agentName) {
	case "claude":
		if cat.ClaudeMemoryDir == "" {
			return fmt.Errorf("could not resolve Claude memory directory")
		}
		createdPath, err = memory.CreateClaude(cat.ClaudeMemoryDir, strings.TrimSpace(*slug), strings.TrimSpace(*memType), strings.TrimSpace(*desc))
	case "grok":
		if cat.GrokWorkspaceDir == "" {
			return fmt.Errorf("could not resolve Grok memory directory")
		}
		createdPath, err = memory.CreateGrok(filepath.Join(cat.GrokWorkspaceDir, "topics"), strings.TrimSpace(*slug), strings.TrimSpace(*desc))
	default:
		return fmt.Errorf("agent memory create only supports claude or grok, got %q", *agentName)
	}
	if err != nil {
		return err
	}
	return e.emit(map[string]string{"agent": agent.NormalizeName(*agentName), "path": createdPath}, func() {
		fmt.Fprintf(e.out, "created memory %s\n", createdPath)
	})
}

func cmdAgentInstructionsList(e *env, args []string) error {
	fs := flag.NewFlagSet("agent instructions list", flag.ContinueOnError)
	dir := fs.String("dir", "", "workspace directory (defaults to current directory)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse agent instructions list [--dir D]")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cat := instructions.Scan(instructions.Options{Home: userHome, Dir: resolveAssetDir(*dir)})
	type instRow struct {
		Name   string             `json:"name"`
		Scope  instructions.Scope `json:"scope"`
		Path   string             `json:"path"`
		Bytes  int64              `json:"bytes"`
		Lines  int                `json:"lines"`
		Agents map[string]string  `json:"agents"`
	}
	rows := make([]instRow, 0, len(cat.Entries))
	for _, en := range cat.Entries {
		rows = append(rows, instRow{
			Name:   en.Name,
			Scope:  en.Scope,
			Path:   en.Path,
			Bytes:  en.Bytes,
			Lines:  en.Lines,
			Agents: agentStatusMap(en.Agents),
		})
	}
	return e.emit(map[string]any{"entries": rows}, func() {
		if len(rows) == 0 {
			fmt.Fprintln(e.out, "(no instruction files found)")
			return
		}
		for _, r := range rows {
			var ags []string
			for _, a := range skills.Agents {
				if st, ok := r.Agents[a.String()]; ok {
					ags = append(ags, a.String()+"="+st)
				}
			}
			fmt.Fprintf(e.out, "%-8s  %-22s  [%s]  %s\n", r.Scope, r.Name, strings.Join(ags, ","), r.Path)
		}
	})
}

func cmdAgentInstructionsRead(e *env, args []string) error {
	fs := flag.NewFlagSet("agent instructions read", flag.ContinueOnError)
	dir := fs.String("dir", "", "workspace directory (defaults to current directory)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "agent instructions read"); err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cat := instructions.Scan(instructions.Options{Home: userHome, Dir: resolveAssetDir(*dir)})
	sel := pos[0]
	absSel := filepath.Clean(filePath(sel))
	var matched *instructions.Entry
	for i := range cat.Entries {
		en := &cat.Entries[i]
		if en.Path == sel || en.Real == sel || filepath.Clean(en.Path) == absSel || filepath.Clean(en.Real) == absSel || en.Name == sel {
			matched = en
			break
		}
	}
	if matched == nil {
		return fmt.Errorf("instruction file %q not found in scanned catalog", sel)
	}
	b, err := os.ReadFile(matched.Path)
	if err != nil {
		return err
	}
	content := string(b)
	return e.emit(map[string]any{"name": matched.Name, "path": matched.Path, "content": content}, func() {
		fmt.Fprint(e.out, content)
		if !strings.HasSuffix(content, "\n") {
			fmt.Fprintln(e.out)
		}
	})
}

func cmdAgentInstructionsCreate(e *env, args []string) error {
	fs := flag.NewFlagSet("agent instructions create", flag.ContinueOnError)
	kind := fs.String("kind", "", "instruction template kind (e.g. agents_md, claude_md, claude_rule, grok_rule)")
	rule := fs.String("rule", "", "rule filename (for rule templates)")
	dir := fs.String("dir", "", "target project directory (defaults to current directory)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || strings.TrimSpace(*kind) == "" {
		var kinds []string
		for _, tpl := range instructions.Templates() {
			kinds = append(kinds, string(tpl.Kind))
		}
		return fmt.Errorf("usage: posse agent instructions create --kind <%s> [--dir D] [--rule NAME]", strings.Join(kinds, "|"))
	}
	createdPath, err := instructions.Create(resolveAssetDir(*dir), instructions.CreateKind(strings.TrimSpace(*kind)), strings.TrimSpace(*rule))
	if err != nil {
		return err
	}
	return e.emit(map[string]string{"kind": strings.TrimSpace(*kind), "path": createdPath}, func() {
		fmt.Fprintf(e.out, "created instruction file %s\n", createdPath)
	})
}
