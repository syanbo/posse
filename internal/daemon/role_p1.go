package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	maxRoleSkills       = 32
	maxRoleSkillBytes   = 80
	maxRoleWritePaths   = 32
	maxRoleWritePathLen = 200
	maxRoleDiscoverFile = 64 << 10 // 单个仓库角色定义文件上限 64 KiB
	maxRoleDiscoverCnt  = 64
	maxRoleGenPrompt    = 1000
	roleGenTimeout      = 45 * time.Second
)

// DiscoveredRole 表示从项目仓库里扫描到的项目级角色定义（.claude/agents、.cursor/agents、.posse/roles）。
type DiscoveredRole struct {
	SourceKind string     `json:"sourceKind"` // claude | cursor | posse
	SourcePath string     `json:"sourcePath"` // 相对工作区根目录的路径（斜杠分隔）
	Role       store.Role `json:"role"`
}

type roleDiscoverParams struct {
	Workspace string `json:"workspace,omitempty"`
	Dir       string `json:"dir,omitempty"`
}

type roleDiscoverResult struct {
	Dir   string           `json:"dir"`
	Roles []DiscoveredRole `json:"roles"`
}

func (d *Daemon) roleDiscover(_ context.Context, raw json.RawMessage) (any, error) {
	var p roleDiscoverParams
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	dir := strings.TrimSpace(p.Dir)
	if ws := strings.TrimSpace(p.Workspace); ws != "" {
		w, err := d.workspace(ws)
		if err != nil {
			return nil, err
		}
		dir = w.Path
	}
	if dir == "" {
		return roleDiscoverResult{Roles: []DiscoveredRole{}}, nil
	}
	roles := discoverRepoRoles(dir)
	if roles == nil {
		roles = []DiscoveredRole{}
	}
	return roleDiscoverResult{Dir: dir, Roles: roles}, nil
}

// discoverRepoRoles 扫描目录内的 .posse/roles、.claude/agents、.cursor/agents Markdown 角色定义。
func discoverRepoRoles(root string) []DiscoveredRole {
	sources := []struct {
		kind string
		rel  string
	}{
		{"posse", filepath.Join(".posse", "roles")},
		{"claude", filepath.Join(".claude", "agents")},
		{"cursor", filepath.Join(".cursor", "agents")},
	}
	var out []DiscoveredRole
	for _, src := range sources {
		dir := filepath.Join(root, src.rel)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if len(out) >= maxRoleDiscoverCnt {
				return out
			}
			if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
				continue
			}
			full := filepath.Join(dir, ent.Name())
			info, err := os.Stat(full)
			if err != nil || !info.Mode().IsRegular() || info.Size() > maxRoleDiscoverFile {
				continue
			}
			raw, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			relPath := filepath.ToSlash(filepath.Join(src.rel, ent.Name()))
			role := parseRepoRoleFile(src.kind, ent.Name(), string(raw))
			out = append(out, DiscoveredRole{
				SourceKind: src.kind,
				SourcePath: relPath,
				Role:       role,
			})
		}
	}
	return out
}

func parseRepoRoleFile(kind, fileName, content string) store.Role {
	fields, lists, body := parseRoleFrontmatter(content)
	stem := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	name := strings.TrimSpace(fields["name"])
	if name == "" {
		name = stem
	}
	name = trimRunes(name, maxRoleNameRunes)

	desc := strings.TrimSpace(fields["description"])
	body = strings.TrimSpace(body)
	if desc != "" && body != "" && !strings.Contains(body, desc) {
		desc = desc + "\n\n" + body
	} else if desc == "" {
		desc = body
	}
	if len(desc) > maxRoleDescBytes {
		desc = trimUTF8Bytes(desc, maxRoleDescBytes)
	}

	ag := agent.NormalizeName(strings.TrimSpace(fields["agent"]))
	if ag != "" && !agent.CanJoinDiscussion(ag) {
		ag = ""
	}
	if ag == "" && kind == "claude" {
		ag = "claude"
	}

	model := strings.TrimSpace(fields["model"])
	if strings.EqualFold(model, "inherit") || len(model) > maxRoleModelBytes {
		model = ""
	}
	effort := strings.ToLower(strings.TrimSpace(fields["effort"]))
	if len(effort) > maxRoleEffortBytes {
		effort = ""
	}
	if ag == "" {
		model, effort = "", ""
	}

	perm := strings.ToLower(strings.TrimSpace(fields["permission"]))
	switch perm {
	case store.RolePermReadOnly, store.RolePermAsk, store.RolePermSkip:
	default:
		perm = inferRepoRolePermission(fields, lists)
	}

	skillsList := cleanStringSlice(collectFrontmatterList(fields, lists, "skills"))
	if len(skillsList) > maxRoleSkills {
		skillsList = skillsList[:maxRoleSkills]
	}
	writePaths := cleanStringSlice(collectFrontmatterList(fields, lists, "writePaths", "write_paths"))
	if len(writePaths) > maxRoleWritePaths {
		writePaths = writePaths[:maxRoleWritePaths]
	}
	hosts := cleanStringSlice(collectFrontmatterList(fields, lists, "readOnlyHosts", "readonly_hosts"))
	scripts := cleanStringSlice(collectFrontmatterList(fields, lists, "trustedScripts", "trusted_scripts"))

	return store.Role{
		Name:           name,
		Description:    desc,
		Agent:          ag,
		Model:          model,
		Effort:         effort,
		Permission:     perm,
		Color:          hashRoleColor(name),
		Skills:         skillsList,
		WritePaths:     writePaths,
		ReadOnlyHosts:  hosts,
		TrustedScripts: scripts,
	}
}

func inferRepoRolePermission(fields map[string]string, lists map[string][]string) string {
	disallowed := collectFrontmatterList(fields, lists, "disallowedTools", "disallowed_tools")
	for _, t := range disallowed {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "edit", "write", "multiedit", "notebookedit":
			return store.RolePermReadOnly
		}
	}
	tools := collectFrontmatterList(fields, lists, "tools")
	if len(tools) > 0 {
		allReadOnly := true
		for _, t := range tools {
			switch strings.ToLower(strings.TrimSpace(t)) {
			case "read", "grep", "glob", "ls", "list", "webfetch", "websearch", "find", "search":
			default:
				allReadOnly = false
			}
		}
		if allReadOnly {
			return store.RolePermReadOnly
		}
	}
	return store.RolePermAsk
}

func collectFrontmatterList(fields map[string]string, lists map[string][]string, keys ...string) []string {
	var out []string
	for _, k := range keys {
		if items := lists[k]; len(items) > 0 {
			out = append(out, items...)
		}
		if raw := strings.TrimSpace(fields[k]); raw != "" {
			raw = strings.TrimPrefix(raw, "[")
			raw = strings.TrimSuffix(raw, "]")
			for _, part := range strings.Split(raw, ",") {
				if v := unquoteYAML(strings.TrimSpace(part)); v != "" {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

// parseRoleFrontmatter 解析 Markdown 开头的 YAML frontmatter（支持标量、多行块与列表）并返回正文。
func parseRoleFrontmatter(src string) (map[string]string, map[string][]string, string) {
	fields := map[string]string{}
	lists := map[string][]string{}
	src = strings.TrimPrefix(src, "\ufeff")
	rest, ok := strings.CutPrefix(src, "---\n")
	if !ok {
		rest, ok = strings.CutPrefix(src, "---\r\n")
	}
	if !ok {
		return fields, lists, src
	}
	lines := strings.Split(rest, "\n")
	endIdx := -1
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		if line == "---" || line == "..." {
			endIdx = i
			break
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		key, val, kv := strings.Cut(line, ":")
		if !kv || key == "" || strings.ContainsAny(key, " \t\"'") {
			continue
		}
		val = strings.TrimSpace(val)
		var cont []string
		for i+1 < len(lines) {
			next := strings.TrimRight(lines[i+1], "\r")
			if next == "---" || next == "..." {
				break
			}
			if next != "" && next[0] != ' ' && next[0] != '\t' {
				break
			}
			cont = append(cont, next)
			i++
		}
		if val == "" && len(cont) > 0 {
			var listItems []string
			for _, cl := range cont {
				ct := strings.TrimSpace(cl)
				if item, ok := strings.CutPrefix(ct, "- "); ok {
					if v := unquoteYAML(strings.TrimSpace(item)); v != "" {
						listItems = append(listItems, v)
					}
				}
			}
			if len(listItems) > 0 {
				lists[key] = listItems
				continue
			}
		}
		fields[key] = joinYAMLValue(val, cont)
	}
	if endIdx < 0 {
		return map[string]string{}, map[string][]string{}, src
	}
	body := strings.Join(lines[endIdx+1:], "\n")
	return fields, lists, body
}

func joinYAMLValue(head string, cont []string) string {
	if strings.HasPrefix(head, "|") || strings.HasPrefix(head, ">") {
		keep := head[0] == '|'
		var out []string
		for _, l := range cont {
			out = append(out, strings.TrimSpace(l))
		}
		sep := " "
		if keep {
			sep = "\n"
		}
		return strings.TrimSpace(strings.Join(out, sep))
	}
	parts := []string{head}
	for _, l := range cont {
		if t := strings.TrimSpace(l); t != "" {
			parts = append(parts, t)
		}
	}
	return unquoteYAML(strings.TrimSpace(strings.Join(parts, " ")))
}

func unquoteYAML(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
		return v[1 : len(v)-1]
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

func hashRoleColor(name string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(name))))
	return store.NormalizeRoleColor(int(h.Sum32()))
}

func trimRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return string(r[:maxRunes])
}

func trimUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	b := []byte(s[:maxBytes])
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b)
}

// --- role.generate：一句话 AI 生成角色草稿

type roleGenerateParams struct {
	Prompt          string   `json:"prompt"`
	AvailableSkills []string `json:"availableSkills,omitempty"`
	Locale          string   `json:"locale,omitempty"`
}

type roleGenerateResult struct {
	Role      store.Role `json:"role"`
	Generator string     `json:"generator"`
}

type roleGenerateDraft struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Agent       string   `json:"agent"`
	Permission  string   `json:"permission"`
	Color       int      `json:"color"`
	Skills      []string `json:"skills"`
	WritePaths  []string `json:"writePaths"`
}

func (d *Daemon) roleGenerate(ctx context.Context, raw json.RawMessage) (any, error) {
	var p roleGenerateParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	prompt := strings.TrimSpace(p.Prompt)
	if prompt == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "role prompt is required")
	}
	if len(prompt) > maxRoleGenPrompt {
		prompt = trimUTF8Bytes(prompt, maxRoleGenPrompt)
	}
	enabled := d.enabledAgents()
	if enabled == nil {
		enabled = agent.WithoutDisabled(d.cfg.Home, agent.Known)
	}
	genAgent := d.pickRoleGenerator(enabled)
	if genAgent == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "no enabled agent available to generate role")
	}

	availSkills := cleanStringSlice(p.AvailableSkills)
	if len(availSkills) > 80 {
		availSkills = availSkills[:80]
	}
	fullPrompt := buildRoleGeneratePrompt(prompt, enabled, availSkills, strings.TrimSpace(p.Locale))

	runCtx, cancel := context.WithTimeout(ctx, roleGenTimeout)
	defer cancel()
	var (
		out string
		err error
	)
	if d.roleGenRunner != nil {
		out, err = d.roleGenRunner(runCtx, genAgent, fullPrompt)
	} else {
		out, err = runRoleGenCLI(runCtx, genAgent, fullPrompt)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "generate role: %v", err)
	}

	draft, err := parseRoleGenerateJSON(out)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "invalid generated role: %v", err)
	}

	role := sanitizeGeneratedRole(draft, enabled, availSkills)
	if role.Name == "" {
		return nil, rpc.Errorf(rpc.CodeInternal, "invalid generated role: empty name")
	}
	return roleGenerateResult{Role: role, Generator: genAgent}, nil
}

func (d *Daemon) pickRoleGenerator(enabled []string) string {
	// 优先选择非交互输出最快、最稳定的本地 CLI；测试注入 roleGenRunner 时不检查本机 PATH。
	order := []string{"claude", "antigravity", "codex", "grok"}
	for _, ag := range order {
		if !slices.Contains(enabled, ag) {
			continue
		}
		if d.roleGenRunner != nil {
			return ag
		}
		bin := ag
		if ag == "antigravity" {
			bin = "agy"
		}
		if _, err := exec.LookPath(bin); err == nil {
			return ag
		}
	}
	return ""
}

func buildRoleGeneratePrompt(userPrompt string, enabled, availSkills []string, locale string) string {
	langHint := "Match the language of the user's request."
	if strings.HasPrefix(strings.ToLower(locale), "zh") {
		langHint = "Write name and description in Simplified Chinese unless the user explicitly wrote in English."
	} else if strings.HasPrefix(strings.ToLower(locale), "en") {
		langHint = "Write name and description in English unless the user explicitly wrote in another language."
	}
	var b strings.Builder
	b.WriteString("You generate a structured Posse AI coding agent role configuration.\n")
	b.WriteString("Return ONLY a single raw JSON object (no markdown fences, no commentary) with these exact keys:\n")
	b.WriteString(`{"name":"short role name (<=20 chars)","description":"clear responsibilities, workflow, and hard constraints (2-4 concise sentences)","agent":"one of enabled agents or empty string","permission":"readonly | ask | skip","color":0,"skills":[],"writePaths":[]}` + "\n")
	fmt.Fprintf(&b, "Rules:\n- %s\n", langHint)
	fmt.Fprintf(&b, "- Enabled agents: %s\n", strings.Join(enabled, ", "))
	b.WriteString("- Use permission=\"readonly\" for reviewers, architects, auditors, triage/ops helpers that should not edit files; use \"ask\" for implementers; rarely use \"skip\".\n")
	b.WriteString("- color is an integer 0..5.\n")
	if len(availSkills) > 0 {
		fmt.Fprintf(&b, "- Pick 0 to 4 strictly matching skill names from this installed list (do not invent names): %s\n", strings.Join(availSkills, ", "))
	} else {
		b.WriteString("- Leave skills as [].\n")
	}
	b.WriteString("- Only fill writePaths (glob patterns like \"internal/app/**\", \"docs/**\") when permission != \"readonly\" and the request clearly scopes editable paths; otherwise [].\n")
	fmt.Fprintf(&b, "\nUser request: %s\n", userPrompt)
	return b.String()
}

func runRoleGenCLI(ctx context.Context, agentName, prompt string) (string, error) {
	var cmd *exec.Cmd
	switch agentName {
	case "claude":
		cmd = exec.CommandContext(ctx, "claude", "-p", "--output-format", "text", "--no-session-persistence", "--tools", "")
		cmd.Stdin = strings.NewReader(prompt)
	case "antigravity":
		cmd = exec.CommandContext(ctx, "agy", "-p", "--disable-slash-commands", "--output-format", "text", prompt)
	case "codex":
		cmd = exec.CommandContext(ctx, "codex", "exec", "--skip-git-repo-check", "-")
		cmd.Stdin = strings.NewReader(prompt)
	case "grok":
		cmd = exec.CommandContext(ctx, "grok", "-p", prompt)
	default:
		return "", fmt.Errorf("unsupported generator %q", agentName)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return "", errors.New(msg)
	}
	return stdout.String(), nil
}

func parseRoleGenerateJSON(raw string) (roleGenerateDraft, error) {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '{'); idx >= 0 {
		s = s[idx:]
	}
	if idx := strings.LastIndexByte(s, '}'); idx >= 0 {
		s = s[:idx+1]
	}
	var draft roleGenerateDraft
	if err := json.Unmarshal([]byte(s), &draft); err != nil {
		return roleGenerateDraft{}, err
	}
	return draft, nil
}

func sanitizeGeneratedRole(d roleGenerateDraft, enabled, availSkills []string) store.Role {
	name := trimRunes(strings.TrimSpace(d.Name), maxRoleNameRunes)
	desc := strings.TrimSpace(d.Description)
	if len(desc) > maxRoleDescBytes {
		desc = trimUTF8Bytes(desc, maxRoleDescBytes)
	}
	ag := agent.NormalizeName(strings.TrimSpace(d.Agent))
	if ag != "" && (!agent.CanJoinDiscussion(ag) || !slices.Contains(enabled, ag)) {
		ag = ""
	}
	perm := strings.ToLower(strings.TrimSpace(d.Permission))
	switch perm {
	case store.RolePermReadOnly, store.RolePermAsk, store.RolePermSkip:
	default:
		perm = store.RolePermAsk
	}
	var skillsOut []string
	if len(availSkills) > 0 {
		allowed := map[string]string{}
		for _, s := range availSkills {
			allowed[strings.ToLower(s)] = s
		}
		for _, s := range cleanStringSlice(d.Skills) {
			if exact, ok := allowed[strings.ToLower(s)]; ok && !slices.Contains(skillsOut, exact) {
				skillsOut = append(skillsOut, exact)
			}
		}
	}
	var writePaths []string
	if perm != store.RolePermReadOnly {
		for _, p := range cleanStringSlice(d.WritePaths) {
			if !strings.ContainsAny(p, "\r\n") && len(p) <= maxRoleWritePathLen {
				writePaths = append(writePaths, p)
			}
		}
		if len(writePaths) > maxRoleWritePaths {
			writePaths = writePaths[:maxRoleWritePaths]
		}
	}
	return store.Role{
		Name:        name,
		Description: desc,
		Agent:       ag,
		Permission:  perm,
		Color:       store.NormalizeRoleColor(d.Color),
		Skills:      skillsOut,
		WritePaths:  writePaths,
	}
}
