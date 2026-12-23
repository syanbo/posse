// Package instructions 扫描各家 agent 在当前工作区和全局会读取的指令与规则文件，
// 按真实文件去重合并软链，并标出 5 家 agent 各自的读取状态。
package instructions

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"posse/internal/skills"
)

// Scope 标识指令文件的作用域：当前工作区项目级，或本机用户全局级。
type Scope string

const (
	ScopeProject Scope = "project"
	ScopeGlobal  Scope = "global"
)

// LargeBytes 是单条指令文件体量偏大的提醒阈值（对齐 Antigravity 24 KB 单文件上限）。
const LargeBytes = 24 * 1024

// Entry 是一份去重后的指令或规则文件。指向同一真实文件的软链合为一条。
type Entry struct {
	Name   string
	Path   string // 首选展示路径（项目级优先项目内路径，全局优先真实路径）
	Real   string // EvalSymlinks 解开后的真实路径
	Scope  Scope
	Depth  int // 项目级距工作区目录的层级（0 表示当前目录，越大越靠近仓库根）
	Bytes  int64
	Lines  int
	Large  bool
	Paths  []string
	Agents [skills.NumAgents]skills.Status
}

// Catalog 是一次指令扫描的结果。
type Catalog struct {
	Entries []Entry
}

// Options 是扫描指令的参数。
type Options struct {
	Home              string
	Dir               string
	CodexHome         string
	OpenCodeConfigDir string
}

type grokRuleConfig struct {
	extraDirs    []string
	claudeAgents bool
	claudeRules  bool
	cursorAgents bool
	cursorRules  bool
}

type candidate struct {
	path        string
	scope       Scope
	depth       int
	agents      []skills.Agent
	codexShadow bool // 同目录存在 AGENTS.override.md，Codex 优先读 override
}

// Scan 扫描全局与当前工作区（向上至仓库根）的指令和规则文件。
func Scan(o Options) Catalog {
	if o.Home == "" && o.Dir == "" {
		return Catalog{}
	}
	gcfg := readGrokRuleConfig(o.Home)
	var cands []candidate
	var repoTopReal string

	if o.Dir != "" {
		dirs := upToRepo(o.Dir)
		top := dirs[len(dirs)-1]
		if realTop, err := filepath.EvalSymlinks(top); err == nil {
			repoTopReal = filepath.Clean(realTop)
		} else {
			repoTopReal = filepath.Clean(top)
		}
		for depth, d := range dirs {
			cands = append(cands, projectCandidates(d, depth, depth == len(dirs)-1, gcfg)...)
			for _, p := range readOpenCodeInstructions(d, o.Home) {
				cands = append(cands, candidate{path: p, scope: ScopeProject, depth: depth, agents: []skills.Agent{skills.OpenCode}})
			}
		}
	}
	if o.Home != "" {
		cands = append(cands, globalCandidates(o, gcfg)...)
	}

	type bucket struct {
		entry Entry
		fi    os.FileInfo
		order int
	}
	var buckets []*bucket
	byReal := map[string]*bucket{}

	findBucket := func(real string, fi os.FileInfo) *bucket {
		if b, ok := byReal[real]; ok {
			return b
		}
		// 大小写不敏感文件系统（APFS）下同文件的不同大小写路径靠 os.SameFile 兜底合并。
		for _, b := range buckets {
			if os.SameFile(b.fi, fi) {
				return b
			}
		}
		return nil
	}

	for _, c := range cands {
		fi, err := os.Stat(c.path)
		if err != nil || fi.IsDir() {
			continue
		}
		real, err := filepath.EvalSymlinks(c.path)
		if err != nil {
			real = filepath.Clean(c.path)
		} else {
			real = filepath.Clean(real)
		}
		cleanPath := filepath.Clean(c.path)
		// 项目配置（如 opencode.json 引用 ~/.agents/AGENTS.md）若指向仓库之外的真实文件，
		// 保留全局作用域，避免吞并「全局」分组。
		effectiveScope := c.scope
		if effectiveScope == ScopeProject && repoTopReal != "" && !isUnderDir(real, repoTopReal) && !isUnderDir(cleanPath, repoTopReal) {
			effectiveScope = ScopeGlobal
		}

		b := findBucket(real, fi)
		if b == nil {
			lines := countLines(real, fi.Size())
			display := real
			if effectiveScope == ScopeProject {
				display = cleanPath
			}
			b = &bucket{
				entry: Entry{
					Name:  filepath.Base(display),
					Path:  display,
					Real:  real,
					Scope: effectiveScope,
					Depth: c.depth,
					Bytes: fi.Size(),
					Lines: lines,
					Large: fi.Size() > LargeBytes,
					Paths: []string{cleanPath},
				},
				fi:    fi,
				order: len(buckets),
			}
			buckets = append(buckets, b)
			byReal[real] = b
		} else {
			if !slices.Contains(b.entry.Paths, cleanPath) {
				b.entry.Paths = append(b.entry.Paths, cleanPath)
			}
			if effectiveScope == ScopeProject && b.entry.Scope == ScopeGlobal {
				b.entry.Scope = ScopeProject
				b.entry.Depth = c.depth
				b.entry.Path = cleanPath
				b.entry.Name = filepath.Base(cleanPath)
			} else if effectiveScope == ScopeProject && c.depth < b.entry.Depth {
				b.entry.Depth = c.depth
			}
		}
		for _, ag := range c.agents {
			if ag == skills.Codex && c.codexShadow {
				if b.entry.Agents[ag].State == skills.Unseen {
					b.entry.Agents[ag] = skills.Status{State: skills.Shadowed, Via: cleanPath, Why: "overridden by AGENTS.override.md"}
				}
				continue
			}
			if b.entry.Agents[ag].State == skills.Unseen || b.entry.Agents[ag].State == skills.Shadowed {
				b.entry.Agents[ag] = skills.Status{State: skills.On, Via: cleanPath}
			}
		}
	}

	out := make([]Entry, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, b.entry)
	}
	slices.SortStableFunc(out, func(x, y Entry) int {
		if x.Scope != y.Scope {
			if x.Scope == ScopeProject {
				return -1
			}
			return 1
		}
		if x.Scope == ScopeProject && x.Depth != y.Depth {
			return x.Depth - y.Depth
		}
		return strings.Compare(strings.ToLower(x.Path), strings.ToLower(y.Path))
	})
	return Catalog{Entries: out}
}

func isUnderDir(p, root string) bool {
	p = filepath.Clean(p)
	root = filepath.Clean(root)
	if p == root {
		return true
	}
	return strings.HasPrefix(p, root+string(filepath.Separator))
}

func fileExistsRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func projectCandidates(dir string, depth int, isTop bool, gcfg grokRuleConfig) []candidate {
	var out []candidate
	hasOverride := fileExistsRegular(filepath.Join(dir, "AGENTS.override.md"))
	add := func(rel string, ags ...skills.Agent) {
		if len(ags) == 0 {
			return
		}
		out = append(out, candidate{path: filepath.Join(dir, rel), scope: ScopeProject, depth: depth, agents: ags})
	}
	out = append(out, candidate{
		path:        filepath.Join(dir, "AGENTS.md"),
		scope:       ScopeProject,
		depth:       depth,
		agents:      []skills.Agent{skills.Codex, skills.Grok, skills.Antigravity, skills.OpenCode},
		codexShadow: hasOverride,
	})
	add("AGENTS.override.md", skills.Codex)
	// Grok 文档（12-project-rules.md）：顶层 CLAUDE.md / CLAUDE.local.md 始终被 Grok 识别，不受 compat.claude.agents 影响。
	add("CLAUDE.md", skills.Claude, skills.Grok, skills.OpenCode)
	add("CLAUDE.local.md", skills.Claude, skills.Grok)
	add("GEMINI.md", skills.Antigravity)

	claudeDirAgents := []skills.Agent{skills.Claude}
	if gcfg.claudeAgents {
		claudeDirAgents = append(claudeDirAgents, skills.Grok)
	}
	add(filepath.Join(".claude", "CLAUDE.md"), claudeDirAgents...)
	add(filepath.Join(".claude", "CLAUDE.local.md"), claudeDirAgents...)

	if isTop && gcfg.cursorRules {
		add(".cursorrules", skills.Grok)
	}

	claudeRuleAgents := []skills.Agent{skills.Claude}
	if gcfg.claudeRules {
		claudeRuleAgents = append(claudeRuleAgents, skills.Grok)
	}
	for _, p := range listRuleFiles(filepath.Join(dir, ".claude", "rules"), false, 4) {
		out = append(out, candidate{path: p, scope: ScopeProject, depth: depth, agents: claudeRuleAgents})
	}
	for _, p := range listRuleFiles(filepath.Join(dir, ".grok", "rules"), false, 4) {
		out = append(out, candidate{path: p, scope: ScopeProject, depth: depth, agents: []skills.Agent{skills.Grok}})
	}
	for _, sub := range []string{".agents", ".agent", "_agents", "_agent"} {
		for _, p := range listRuleFiles(filepath.Join(dir, sub, "rules"), false, 4) {
			out = append(out, candidate{path: p, scope: ScopeProject, depth: depth, agents: []skills.Agent{skills.Antigravity}})
		}
	}
	if gcfg.cursorRules {
		for _, p := range listRuleFiles(filepath.Join(dir, ".cursor", "rules"), true, 1) {
			out = append(out, candidate{path: p, scope: ScopeProject, depth: depth, agents: []skills.Agent{skills.Grok}})
		}
	}
	return out
}

func globalCandidates(o Options, gcfg grokRuleConfig) []candidate {
	h := o.Home
	var out []candidate
	add := func(p string, ags ...skills.Agent) {
		if len(ags) == 0 {
			return
		}
		out = append(out, candidate{path: p, scope: ScopeGlobal, agents: ags})
	}

	claudeHome := filepath.Join(h, ".claude")
	claudeAgents := []skills.Agent{skills.Claude}
	if gcfg.claudeAgents {
		claudeAgents = append(claudeAgents, skills.Grok)
	}
	add(filepath.Join(claudeHome, "CLAUDE.md"), claudeAgents...)
	if gcfg.claudeAgents {
		add(filepath.Join(claudeHome, "AGENTS.md"), skills.Grok)
	}
	claudeRuleAgents := []skills.Agent{skills.Claude}
	if gcfg.claudeRules {
		claudeRuleAgents = append(claudeRuleAgents, skills.Grok)
	}
	for _, p := range listRuleFiles(filepath.Join(claudeHome, "rules"), false, 4) {
		add(p, claudeRuleAgents...)
	}

	codexDir := o.CodexHome
	if codexDir == "" {
		codexDir = codexHomeDir(h)
	}
	hasGlobalOverride := fileExistsRegular(filepath.Join(codexDir, "AGENTS.override.md"))
	add(filepath.Join(codexDir, "AGENTS.override.md"), skills.Codex)
	out = append(out, candidate{
		path:        filepath.Join(codexDir, "AGENTS.md"),
		scope:       ScopeGlobal,
		agents:      []skills.Agent{skills.Codex},
		codexShadow: hasGlobalOverride,
	})

	grokHome := filepath.Join(h, ".grok")
	add(filepath.Join(grokHome, "AGENTS.md"), skills.Grok)
	add(filepath.Join(grokHome, "CLAUDE.md"), skills.Grok)
	for _, p := range listRuleFiles(filepath.Join(grokHome, "rules"), false, 4) {
		add(p, skills.Grok)
	}
	for _, dir := range gcfg.extraDirs {
		for _, p := range listRuleFiles(dir, false, 1) {
			add(p, skills.Grok)
		}
	}
	if gcfg.cursorAgents {
		add(filepath.Join(h, ".cursor", "AGENTS.md"), skills.Grok)
		add(filepath.Join(h, ".cursor", "CLAUDE.md"), skills.Grok)
	}
	if gcfg.cursorRules {
		for _, p := range listRuleFiles(filepath.Join(h, ".cursor", "rules"), true, 1) {
			add(p, skills.Grok)
		}
	}

	agyConfig := filepath.Join(h, ".gemini", "config")
	add(filepath.Join(agyConfig, "AGENTS.md"), skills.Antigravity)
	add(filepath.Join(agyConfig, "GEMINI.md"), skills.Antigravity)
	for _, p := range listRuleFiles(filepath.Join(agyConfig, "rules"), false, 4) {
		add(p, skills.Antigravity)
	}

	ocDir := o.OpenCodeConfigDir
	if ocDir == "" {
		ocDir = opencodeConfigDir(h)
	}
	add(filepath.Join(ocDir, "AGENTS.md"), skills.OpenCode)
	for _, p := range readOpenCodeInstructions(ocDir, h) {
		add(p, skills.OpenCode)
	}

	return out
}

// listRuleFiles 在 maxDepth 层深度内收集 .md（及可选 .mdc）规则文件；不递归隐藏目录和目录软链。
func listRuleFiles(dir string, allowMDC bool, maxDepth int) []string {
	if maxDepth < 1 {
		maxDepth = 1
	}
	var out []string
	var walk func(cur string, depth int)
	walk = func(cur string, depth int) {
		entries, err := os.ReadDir(cur)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			p := filepath.Join(cur, name)
			if e.Type()&fs.ModeSymlink != 0 {
				fi, err := os.Stat(p)
				if err != nil || fi.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(name))
				if ext == ".md" || (allowMDC && ext == ".mdc") {
					out = append(out, p)
				}
				continue
			}
			if e.IsDir() {
				if depth < maxDepth {
					walk(p, depth+1)
				}
				continue
			}
			ext := strings.ToLower(filepath.Ext(name))
			if ext == ".md" || (allowMDC && ext == ".mdc") {
				out = append(out, p)
			}
		}
	}
	walk(dir, 1)
	slices.Sort(out)
	return out
}

func readGrokRuleConfig(home string) grokRuleConfig {
	g := grokRuleConfig{
		claudeAgents: true,
		claudeRules:  true,
		cursorAgents: true,
		cursorRules:  true,
	}
	if home == "" {
		return g
	}
	var f struct {
		Paths struct {
			ExtraRuleDirs []string `toml:"extra_rule_dirs"`
		} `toml:"paths"`
		Compat struct {
			Claude struct {
				Agents *bool `toml:"agents"`
				Rules  *bool `toml:"rules"`
			} `toml:"claude"`
			Cursor struct {
				Agents *bool `toml:"agents"`
				Rules  *bool `toml:"rules"`
			} `toml:"cursor"`
		} `toml:"compat"`
	}
	if _, err := toml.DecodeFile(filepath.Join(home, ".grok", "config.toml"), &f); err == nil {
		for _, p := range f.Paths.ExtraRuleDirs {
			if expanded := expandTilde(home, p); filepath.IsAbs(expanded) {
				g.extraDirs = append(g.extraDirs, expanded)
			}
		}
		if f.Compat.Claude.Agents != nil {
			g.claudeAgents = *f.Compat.Claude.Agents
		}
		if f.Compat.Claude.Rules != nil {
			g.claudeRules = *f.Compat.Claude.Rules
		}
		if f.Compat.Cursor.Agents != nil {
			g.cursorAgents = *f.Compat.Cursor.Agents
		}
		if f.Compat.Cursor.Rules != nil {
			g.cursorRules = *f.Compat.Cursor.Rules
		}
	}
	return g
}

func sameAsUserHome(home string) bool {
	if home == "" {
		return true
	}
	userHome, err := os.UserHomeDir()
	if err != nil || userHome == "" {
		return false
	}
	return filepath.Clean(home) == filepath.Clean(userHome)
}

func codexHomeDir(home string) string {
	if env := strings.TrimSpace(os.Getenv("CODEX_HOME")); env != "" && sameAsUserHome(home) {
		return env
	}
	return filepath.Join(home, ".codex")
}

func opencodeConfigDir(home string) string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" && sameAsUserHome(home) {
		return filepath.Join(xdg, "opencode")
	}
	return filepath.Join(home, ".config", "opencode")
}

func readOpenCodeInstructions(baseDir, home string) []string {
	var out []string
	names := []string{
		"opencode.json",
		"opencode.jsonc",
		filepath.Join(".opencode", "opencode.json"),
		filepath.Join(".opencode", "opencode.jsonc"),
	}
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(baseDir, name))
		if err != nil {
			continue
		}
		var doc struct {
			Instructions []string `json:"instructions"`
		}
		if json.Unmarshal(stripJSONC(b), &doc) != nil {
			continue
		}
		for _, item := range doc.Instructions {
			item = strings.TrimSpace(item)
			if item == "" || strings.HasPrefix(item, "http://") || strings.HasPrefix(item, "https://") {
				continue
			}
			p := expandTilde(home, item)
			if !filepath.IsAbs(p) {
				p = filepath.Join(baseDir, p)
			}
			if strings.Contains(p, "**") {
				out = append(out, expandDoubleStar(p)...)
				continue
			}
			if strings.ContainsAny(p, "*?[") {
				if matches, err := filepath.Glob(p); err == nil {
					slices.Sort(matches)
					out = append(out, matches...)
				}
				continue
			}
			out = append(out, p)
		}
	}
	return out
}

// expandDoubleStar 展开形如 /base/docs/**/*.md 的递归通配模式（上限 6 层防扫全盘）。
func expandDoubleStar(pattern string) []string {
	slash := filepath.ToSlash(pattern)
	before, after, ok := strings.Cut(slash, "**")
	if !ok {
		return nil
	}
	baseDir := filepath.FromSlash(strings.TrimSuffix(before, "/"))
	if baseDir == "" {
		baseDir = string(filepath.Separator)
	}
	tail := strings.TrimPrefix(after, "/")
	var out []string
	baseDepth := strings.Count(filepath.Clean(baseDir), string(filepath.Separator))
	_ = filepath.WalkDir(baseDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if p != baseDir && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if strings.Count(filepath.Clean(p), string(filepath.Separator))-baseDepth >= 6 {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(baseDir, p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if matchTail(tail, relSlash) {
			out = append(out, p)
		}
		return nil
	})
	slices.Sort(out)
	return out
}

func matchTail(tail, relSlash string) bool {
	if tail == "" {
		return true
	}
	// 尝试匹配整段或任意后缀路径，满足 ** 匹配零层或多层目录
	parts := strings.Split(relSlash, "/")
	for i := range parts {
		cand := strings.Join(parts[i:], "/")
		if ok, _ := filepath.Match(tail, cand); ok {
			return true
		}
	}
	return false
}

func stripJSONC(src []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(src))
	inStr, esc := false, false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inStr {
			out.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				i += 2
				for i < len(src) && src[i] != '\n' {
					i++
				}
				if i < len(src) {
					out.WriteByte('\n')
				}
				continue
			}
			if src[i+1] == '*' {
				i += 2
				for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		out.WriteByte(c)
	}
	cleaned := out.Bytes()
	var final bytes.Buffer
	final.Grow(len(cleaned))
	inStr, esc = false, false
	for i := 0; i < len(cleaned); i++ {
		c := cleaned[i]
		if inStr {
			final.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			final.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(cleaned) && (cleaned[j] == ' ' || cleaned[j] == '\t' || cleaned[j] == '\n' || cleaned[j] == '\r') {
				j++
			}
			if j < len(cleaned) && (cleaned[j] == '}' || cleaned[j] == ']') {
				continue
			}
		}
		final.WriteByte(c)
	}
	return final.Bytes()
}

func expandTilde(home, p string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}

// upToRepo 返回 dir 及其向上直到仓库根（含 .git）的各级目录；不在仓库内时仅返回 dir。
func upToRepo(dir string) []string {
	dir = filepath.Clean(dir)
	var out []string
	for d := dir; ; {
		out = append(out, d)
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return out
		}
		up := filepath.Dir(d)
		if up == d {
			return []string{dir}
		}
		d = up
	}
}

// countLines 统计文件行数，单次最多读取 256 KiB 避免异常大文件拖慢扫描。
func countLines(path string, size int64) int {
	if size <= 0 {
		return 0
	}
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	const maxRead = 256 * 1024
	data, err := io.ReadAll(io.LimitReader(f, maxRead))
	if err != nil || len(data) == 0 {
		return 0
	}
	n := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}
