package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/skills"
	"posse/internal/store"
	"posse/internal/term"
)

const (
	maxRoleSkills       = 32
	maxRoleSkillBytes   = 80
	maxRoleWritePaths   = 32
	maxRoleWritePathLen = 200
	maxRoleDiscoverFile = 64 << 10 // 单个仓库角色定义文件上限 64 KiB
	maxRoleDiscoverCnt  = 64
	maxRoleGenPrompt    = 1000
	maxRoleGenStdout    = 256 << 10
	maxRoleGenStderr    = 32 << 10
	roleGenTimeout      = 90 * time.Second
	roleGenPerAttempt   = 35 * time.Second
)

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validRoleSkill(s string) bool {
	return s != "" && len(s) <= maxRoleSkillBytes && !hasControlChar(s)
}

// validRoleWritePath 限制文件可写范围为工作区内的相对路径/glob，拒绝控制字符、绝对路径与上级目录穿越。
func validRoleWritePath(s string) bool {
	if s == "" || len(s) > maxRoleWritePathLen || hasControlChar(s) {
		return false
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, `\`) || strings.HasPrefix(s, "~") {
		return false
	}
	if len(s) >= 2 && s[1] == ':' {
		return false
	}
	norm := strings.ReplaceAll(s, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

// DiscoveredRole 表示从项目仓库里扫描到的项目级角色定义（.claude/agents、.cursor/agents、.posse/roles）。
type DiscoveredRole struct {
	SourceKind string    `json:"sourceKind"` // claude | cursor | posse
	SourcePath string    `json:"sourcePath"` // 相对工作区根目录的路径（斜杠分隔）
	Role       store.Bot `json:"role"`
	Soul       string    `json:"soul,omitempty"` // 仓库角色 Markdown 正文（导入时写入 SOUL.md）
}

type roleDiscoverParams struct {
	Workspace string `json:"workspace,omitempty"`
	Dir       string `json:"dir,omitempty"`
}

type roleDiscoverResult struct {
	Dir   string           `json:"dir"`
	Bots  []DiscoveredRole `json:"bots"`
	Roles []DiscoveredRole `json:"roles"`
}

func (d *Daemon) roleDiscover(_ context.Context, raw json.RawMessage) (any, error) {
	var p roleDiscoverParams
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	var dir string
	if ws := strings.TrimSpace(p.Workspace); ws != "" {
		w, err := d.workspace(ws)
		if err != nil {
			return nil, err
		}
		dir = w.Path
	} else if reqDir := strings.TrimSpace(p.Dir); reqDir != "" {
		// 仅允许扫描已登记工作区，防止任意路径探测或读取宿主机文件
		wsList, err := d.store.Workspaces("")
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "list workspaces: %v", err)
		}
		for _, w := range wsList {
			if samePath(w.Path, reqDir) {
				dir = w.Path
				break
			}
		}
		if dir == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "workspace is required")
		}
	}
	if dir == "" {
		return roleDiscoverResult{Bots: []DiscoveredRole{}, Roles: []DiscoveredRole{}}, nil
	}
	roles := discoverRepoRoles(dir)
	if roles == nil {
		roles = []DiscoveredRole{}
	}
	return roleDiscoverResult{Dir: dir, Bots: roles, Roles: roles}, nil
}

// discoverRepoRoles 扫描目录内的 .posse/bots、.posse/roles、.claude/agents、.cursor/agents Markdown 机器人定义。
// 严格拒绝符号链接目录与文件，防止恶意仓库借软链读取工作区外文件。
func discoverRepoRoles(root string) []DiscoveredRole {
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil
	}
	rootReal = filepath.Clean(rootReal)
	sources := []struct {
		kind  string
		parts []string
	}{
		{"posse", []string{".posse", "bots"}},
		{"posse", []string{".posse", "roles"}},
		{"claude", []string{".claude", "agents"}},
		{"cursor", []string{".cursor", "agents"}},
		{"opencode", []string{".opencode", "agents"}},
	}
	var out []DiscoveredRole
	for _, src := range sources {
		dir, ok := safeJoinNoSymlinkDirs(rootReal, src.parts...)
		if !ok {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if len(out) >= maxRoleDiscoverCnt {
				return out
			}
			if !ent.Type().IsRegular() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
				continue
			}
			full := filepath.Join(dir, ent.Name())
			realFile, err := filepath.EvalSymlinks(full)
			if err != nil || !isSubpath(rootReal, realFile) {
				continue
			}
			raw, ok := readBoundedRegularFile(full, maxRoleDiscoverFile)
			if !ok {
				continue
			}
			relPath := filepath.ToSlash(filepath.Join(append(append([]string(nil), src.parts...), ent.Name())...))
			role, soul := parseRepoRoleFile(src.kind, ent.Name(), string(raw))
			out = append(out, DiscoveredRole{
				SourceKind: src.kind,
				SourcePath: relPath,
				Role:       role,
				Soul:       soul,
			})
		}
	}
	return out
}

func safeJoinNoSymlinkDirs(root string, parts ...string) (string, bool) {
	cur := root
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", false
		}
	}
	return cur, true
}

func isSubpath(root, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(raw)) > maxBytes {
		return nil, false
	}
	return raw, true
}

func firstRoleSummaryLine(body string) string {
	for _, line := range strings.Split(normalizeRoleText(body), "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line != "" {
			return trimUTF8Bytes(line, 240)
		}
	}
	return ""
}

func parseRepoRoleFile(kind, fileName, content string) (store.Bot, string) {
	fields, lists, body := parseRoleFrontmatter(content)
	stem := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	name := strings.TrimSpace(fields["name"])
	if name == "" {
		name = stem
	}
	name = trimRunes(name, maxRoleNameRunes)

	desc := strings.TrimSpace(fields["description"])
	soul := normalizeRoleText(body)
	if len(soul) > maxRoleSoulBytes {
		soul = trimUTF8Bytes(soul, maxRoleSoulBytes)
	}
	if desc == "" && soul != "" {
		desc = firstRoleSummaryLine(soul)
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
	case store.BotPermReadOnly, store.BotPermAsk:
	case store.BotPermSkip:
		// 仓库中的未受信任角色定义不得自动授予 skip 权限，导入时降级为需审批
		perm = store.BotPermAsk
	default:
		perm = inferRepoRolePermission(fields, lists)
	}

	var skillsList []string
	for _, sk := range cleanStringSlice(collectFrontmatterList(fields, lists, "skills")) {
		if validRoleSkill(sk) {
			skillsList = append(skillsList, sk)
			if len(skillsList) >= maxRoleSkills {
				break
			}
		}
	}
	if ag != "" && !agent.SupportsHardReadOnly(ag) && perm == store.BotPermReadOnly {
		perm = store.BotPermAsk
	}
	var writePaths []string
	if perm != store.BotPermReadOnly {
		for _, wp := range cleanStringSlice(collectFrontmatterList(fields, lists, "writePaths", "write_paths")) {
			if validRoleWritePath(wp) {
				writePaths = append(writePaths, wp)
				if len(writePaths) >= maxRoleWritePaths {
					break
				}
			}
		}
	}

	// 仓库文件不受信任：不自动导入 readOnlyHosts 与 trustedScripts 白名单，需用户转存后按需手动配置
	return store.Bot{
		Name:        name,
		Description: desc,
		Agent:       ag,
		Model:       model,
		Effort:      effort,
		Permission:  perm,
		Color:       hashRoleColor(name),
		Skills:      skillsList,
		WritePaths:  writePaths,
	}, soul
}

func inferRepoRolePermission(fields map[string]string, lists map[string][]string) string {
	disallowed := collectFrontmatterList(fields, lists, "disallowedTools", "disallowed_tools")
	for _, t := range disallowed {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "edit", "write", "multiedit", "notebookedit":
			return store.BotPermReadOnly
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
			return store.BotPermReadOnly
		}
	}
	return store.BotPermAsk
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
	return store.NormalizeBotColor(int(h.Sum32()))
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
	Role      store.Bot `json:"role"`
	Soul      string    `json:"soul,omitempty"`
	Generator string    `json:"generator"`
}

type roleGenerateDraft struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Soul        string   `json:"soul"`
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
	cands := d.pickRoleGenerators(enabled)
	if len(cands) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "no enabled agent available to generate role")
	}

	availSkills := cleanStringSlice(p.AvailableSkills)
	if len(availSkills) == 0 && d.roleGenRunner == nil {
		// 界面首帧异步扫描尚未完成时，常驻进程侧兜底扫描本机已安装技能
		availSkills = d.scanInstalledSkillNames()
	}
	if len(availSkills) > 80 {
		availSkills = availSkills[:80]
	}
	fullPrompt := buildRoleGeneratePrompt(prompt, enabled, availSkills, strings.TrimSpace(p.Locale))

	runCtx, cancel := context.WithTimeout(ctx, roleGenTimeout)
	defer cancel()

	var (
		lastErr    error
		lastParsed bool
	)
	for i, cand := range cands {
		if runCtx.Err() != nil {
			lastErr = runCtx.Err()
			break
		}
		attemptCtx := runCtx
		var attemptCancel context.CancelFunc
		if len(cands) > 1 && i < len(cands)-1 {
			attemptCtx, attemptCancel = context.WithTimeout(runCtx, roleGenPerAttempt)
		}
		var (
			out string
			err error
		)
		if d.roleGenRunner != nil {
			out, err = d.roleGenRunner(attemptCtx, cand.agent, fullPrompt)
		} else {
			out, err = runRoleGenCLI(attemptCtx, cand.agent, cand.exe, cand.path, d.agentDataHome(), fullPrompt)
		}
		if attemptCancel != nil {
			attemptCancel()
		}
		if err != nil {
			log.Printf("role.generate via %s failed: %v", cand.agent, err)
			lastErr = err
			lastParsed = false
			continue
		}
		draft, perr := parseRoleGenerateJSON(out)
		if perr != nil {
			log.Printf("role.generate via %s returned invalid json: %v", cand.agent, perr)
			lastErr = perr
			lastParsed = true
			continue
		}
		role, soul := sanitizeGeneratedRole(draft, enabled, availSkills)
		if role.Name == "" {
			log.Printf("role.generate via %s returned empty name", cand.agent)
			lastErr = errors.New("empty name")
			lastParsed = true
			continue
		}
		return roleGenerateResult{Role: role, Soul: soul, Generator: cand.agent}, nil
	}
	if lastParsed {
		if lastErr != nil && lastErr.Error() == "empty name" {
			return nil, rpc.Errorf(rpc.CodeInternal, "invalid generated role: empty name")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "invalid generated role: %v", lastErr)
	}
	return nil, rpc.Errorf(rpc.CodeInternal, "generate role: %v", lastErr)
}

type roleGenCandidate struct {
	agent string
	exe   string
	path  string
}

func (d *Daemon) scanInstalledSkillNames() []string {
	home := d.agentDataHome()
	if home == "" {
		return nil
	}
	cat := skills.Scan(skills.Options{Home: home})
	seen := map[string]bool{}
	out := make([]string, 0, len(cat.Skills))
	for _, sk := range cat.Skills {
		name := strings.TrimSpace(sk.Name)
		if !validRoleSkill(name) {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Compare(strings.ToLower(a), strings.ToLower(b))
	})
	return out
}

func (d *Daemon) pickRoleGenerators(enabled []string) []roleGenCandidate {
	// 按稳定性与响应速度排定候选顺序，前一个认证失效或报错时自动回退下一个可用 CLI；测试注入 roleGenRunner 时不查本机 PATH。
	d.agents.mu.Lock()
	path := d.agents.path
	d.agents.mu.Unlock()
	if path == "" {
		path = os.Getenv("PATH")
	}
	shimDir := agent.ShimDir(d.cfg.Home)
	order := agent.SortByOrder(d.cfg.Home, agent.Known)
	var out []roleGenCandidate
	for _, ag := range order {
		if !slices.Contains(enabled, ag) {
			continue
		}
		if d.roleGenRunner != nil {
			out = append(out, roleGenCandidate{agent: ag, path: path})
			continue
		}
		cmdName := agent.Command[ag]
		if cmdName == "" {
			continue
		}
		if found := agent.LookPathAfter(cmdName, path, shimDir); found != "" {
			out = append(out, roleGenCandidate{agent: ag, exe: found, path: path})
		}
	}
	return out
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
	b.WriteString(`{"name":"short role name (<=20 chars)","description":"one-line summary for list/picker display","soul":"concise Markdown persona, communication style, principles, and workflow (SOUL.md)","agent":"one of enabled agents or empty string","permission":"readonly | ask | skip","color":0,"skills":[],"writePaths":[]}` + "\n")
	fmt.Fprintf(&b, "Rules:\n- %s\n", langHint)
	fmt.Fprintf(&b, "- Enabled agents: %s\n", strings.Join(enabled, ", "))
	b.WriteString("- Use permission=\"readonly\" for reviewers, architects, auditors, triage/ops helpers that should not edit files (never pair grok with readonly; use ask for grok); use \"ask\" for implementers; rarely use \"skip\".\n")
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

func runRoleGenCLI(ctx context.Context, agentName, exe, path, home, prompt string) (string, error) {
	var (
		args  []string
		stdin string
	)
	switch agentName {
	case "claude":
		// 仅加载 user 级配置以保留登录态与模型供应商设置，同时屏蔽不可信项目/本地配置
		args = []string{"-p", "--output-format", "text", "--no-session-persistence", "--tools", "", "--setting-sources", "user"}
		stdin = prompt
	case "antigravity":
		args = []string{"--disable-slash-commands", "--sandbox", "--effort", "low", "--output-format", "text", "-p=" + prompt}
	case "codex":
		args = []string{"exec", "--ephemeral", "-s", "read-only", "--skip-git-repo-check", "-"}
		stdin = prompt
	case "grok":
		args = []string{"-p", "--disable-web-search", prompt}
	case "opencode":
		args = []string{"run", "--standalone", "--archived", prompt}
	default:
		return "", fmt.Errorf("unsupported generator %q", agentName)
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
	env := term.Environ(nil)
	if path != "" {
		env = setEnvVar(env, "PATH", path)
	}
	if home != "" {
		env = setEnvVar(env, "HOME", home)
	}
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	stdout := &limitedBuffer{limit: maxRoleGenStdout}
	stderr := &limitedBuffer{limit: maxRoleGenStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if cmd.Process != nil && (ctx.Err() != nil || err != nil) {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		msg := compactCLIError(stderr.buf.String(), stdout.buf.String(), err)
		msg = trimUTF8Bytes(msg, 200)
		return "", errors.New(msg)
	}
	return stdout.buf.String(), nil
}

func parseRoleGenerateJSON(raw string) (roleGenerateDraft, error) {
	s := strings.TrimSpace(raw)
	var lastErr error
	for offset := 0; offset < len(s); {
		rel := strings.IndexByte(s[offset:], '{')
		if rel < 0 {
			break
		}
		start := offset + rel
		var draft roleGenerateDraft
		dec := json.NewDecoder(strings.NewReader(s[start:]))
		if err := dec.Decode(&draft); err == nil {
			return draft, nil
		} else {
			lastErr = err
		}
		offset = start + 1
	}
	if lastErr != nil {
		return roleGenerateDraft{}, lastErr
	}
	return roleGenerateDraft{}, errors.New("no JSON object found in output")
}

func sanitizeGeneratedRole(d roleGenerateDraft, enabled, availSkills []string) (store.Bot, string) {
	name := trimRunes(strings.TrimSpace(d.Name), maxRoleNameRunes)
	desc := strings.TrimSpace(d.Description)
	if len(desc) > maxRoleDescBytes {
		desc = trimUTF8Bytes(desc, maxRoleDescBytes)
	}
	soul := normalizeRoleText(d.Soul)
	if len(soul) > maxRoleSoulBytes {
		soul = trimUTF8Bytes(soul, maxRoleSoulBytes)
	}
	ag := agent.NormalizeName(strings.TrimSpace(d.Agent))
	if ag != "" && (!agent.CanJoinDiscussion(ag) || !slices.Contains(enabled, ag)) {
		ag = ""
	}
	perm := strings.ToLower(strings.TrimSpace(d.Permission))
	switch perm {
	case store.BotPermReadOnly, store.BotPermAsk, store.BotPermSkip:
	default:
		perm = store.BotPermAsk
	}
	if ag != "" && !agent.SupportsHardReadOnly(ag) && perm == store.BotPermReadOnly {
		perm = store.BotPermAsk
	}
	var skillsOut []string
	if len(availSkills) > 0 {
		allowed := map[string]string{}
		for _, s := range availSkills {
			allowed[strings.ToLower(s)] = s
		}
		for _, s := range cleanStringSlice(d.Skills) {
			if exact, ok := allowed[strings.ToLower(s)]; ok && validRoleSkill(exact) && !slices.Contains(skillsOut, exact) {
				skillsOut = append(skillsOut, exact)
			}
		}
	}
	var writePaths []string
	if perm != store.BotPermReadOnly {
		for _, p := range cleanStringSlice(d.WritePaths) {
			if validRoleWritePath(p) {
				writePaths = append(writePaths, p)
			}
		}
		if len(writePaths) > maxRoleWritePaths {
			writePaths = writePaths[:maxRoleWritePaths]
		}
	}
	return store.Bot{
		Name:        name,
		Description: desc,
		Agent:       ag,
		Permission:  perm,
		Color:       store.NormalizeBotColor(d.Color),
		Skills:      skillsOut,
		WritePaths:  writePaths,
	}, soul
}
