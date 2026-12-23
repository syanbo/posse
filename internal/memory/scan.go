// Package memory 扫描并管理当前工作区关联的各家 agent 记忆文件：
// Claude Code（读写项目 memory/*.md 与 MEMORY.md 索引）、
// Grok（读写 memory-v2 的 topics/*.md，MEMORY.md 与 observations/_inbox 只读）、
// Codex（只读浏览 memories/ 与版本号最大的 memories_<N>.sqlite）。
package memory

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/BurntSushi/toml"
	_ "modernc.org/sqlite"

	"posse/internal/skills"
)

// Scope 标识记忆作用域：当前工作区项目级，或全局级。
type Scope string

const (
	ScopeProject Scope = "project"
	ScopeGlobal  Scope = "global"
)

// ClaudeType 是 Claude 自动记忆的标准类型。
const (
	TypeFeedback  = "feedback"
	TypeProject   = "project"
	TypeUser      = "user"
	TypeReference = "reference"
)

// ClaudeTypes 按界面顺序列出新建 Claude 记忆可选类型。
var ClaudeTypes = []string{TypeFeedback, TypeProject, TypeUser, TypeReference}

// Entry 是一条记忆记录（文件型或只读数据库型）。
type Entry struct {
	ID          string
	Agent       skills.Agent
	Scope       Scope
	Title       string
	Description string
	Kind        string // index / feedback / project / user / reference / topic / inbox / rollout
	Path        string // 文件型记忆的绝对路径；Codex SQLite 条目为空
	Content     string // 仅非文件型只读条目填充，用于只读预览
	ReadOnly    bool
	IsIndex     bool
	Bytes       int64
	ModTime     time.Time
}

// Target 描述当前工作区可用的一个「新建记忆」落点。
type Target struct {
	Agent skills.Agent
	Scope Scope
	Dir   string
}

// Catalog 是一次记忆扫描的结果。
type Catalog struct {
	Entries          []Entry
	Targets          []Target
	ClaudeMemoryDir  string
	GrokWorkspaceDir string
	GrokEnabled      *bool
}

// Options 是扫描记忆的参数。
type Options struct {
	Home      string
	Dir       string
	CodexHome string
}

var (
	grokRepoCacheMu sync.Mutex
	grokRepoCache   = map[string]grokRepoCacheEntry{}
	codexMemDBRe    = regexp.MustCompile(`^memories_(\d+)\.sqlite$`)
)

type grokRepoCacheEntry struct {
	modUnix int64
	size    int64
	repoKey string
}

// Scan 扫描当前工作区相关的 Claude、Grok 与 Codex 记忆。
func Scan(o Options) Catalog {
	var cat Catalog
	if o.Home == "" {
		return cat
	}

	if o.Dir != "" {
		claudeDirs := claudeMemoryDirs(o.Home, o.Dir)
		if len(claudeDirs) > 0 {
			cat.ClaudeMemoryDir = claudeDirs[0]
			cat.Targets = append(cat.Targets, Target{
				Agent: skills.Claude,
				Scope: ScopeProject,
				Dir:   claudeDirs[0],
			})
		}
		seen := map[string]bool{}
		multiDirs := len(claudeDirs) > 1
		for _, memDir := range claudeDirs {
			if seen[memDir] {
				continue
			}
			seen[memDir] = true
			cat.Entries = append(cat.Entries, scanClaudeDir(memDir, multiDirs)...)
		}
	}

	cat.GrokEnabled = readGrokMemoryEnabled(o.Home)
	grokRoot := filepath.Join(o.Home, ".grok", "memory-v2")
	if o.Dir != "" {
		// 注：仅含远端同步元数据表 memory_v2_server_store 的 Grok 工作区可通过 repo_key 精确匹配，
		// 纯本地无 origin 的工作区安全降级为仅展示全局 Grok 记忆，不猜目录 hash。
		if wsDir := matchGrokWorkspaceDir(grokRoot, o.Dir); wsDir != "" {
			cat.GrokWorkspaceDir = wsDir
			cat.Entries = append(cat.Entries, scanGrokScopeDir(wsDir, ScopeProject)...)
			cat.Targets = append(cat.Targets, Target{
				Agent: skills.Grok,
				Scope: ScopeProject,
				Dir:   filepath.Join(wsDir, "topics"),
			})
		}
	}
	grokGlobal := filepath.Join(grokRoot, "global")
	if fi, err := os.Stat(grokGlobal); err == nil && fi.IsDir() {
		cat.Entries = append(cat.Entries, scanGrokScopeDir(grokGlobal, ScopeGlobal)...)
	}
	if _, err := os.Stat(filepath.Join(o.Home, ".grok")); err == nil {
		cat.Targets = append(cat.Targets, Target{
			Agent: skills.Grok,
			Scope: ScopeGlobal,
			Dir:   filepath.Join(grokGlobal, "topics"),
		})
	}

	codexDir := o.CodexHome
	if codexDir == "" {
		codexDir = codexHomeDir(o.Home)
	}
	cat.Entries = append(cat.Entries, scanCodex(codexDir)...)

	sortEntries(cat.Entries)
	return cat
}

func sortEntries(entries []Entry) {
	slices.SortStableFunc(entries, func(x, y Entry) int {
		if x.Scope != y.Scope {
			if x.Scope == ScopeProject {
				return -1
			}
			return 1
		}
		if x.Agent != y.Agent {
			return int(x.Agent) - int(y.Agent)
		}
		if x.IsIndex != y.IsIndex {
			if x.IsIndex {
				return -1
			}
			return 1
		}
		if !x.ModTime.Equal(y.ModTime) {
			if x.ModTime.After(y.ModTime) {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(x.Title), strings.ToLower(y.Title))
	})
}

// EncodeClaudePath 按 Claude Code（JS/Bun）规则在 UTF-16 码元上编码 ~/.claude/projects/<encoded>：
// 非 ASCII [A-Za-z0-9-] 的每个 UTF-16 码元替换为单个 '-'。
func EncodeClaudePath(dir string) string {
	codes := utf16.Encode([]rune(filepath.Clean(dir)))
	var b strings.Builder
	b.Grow(len(codes))
	for _, u := range codes {
		if (u >= 'a' && u <= 'z') || (u >= 'A' && u <= 'Z') || (u >= '0' && u <= '9') || u == '-' {
			b.WriteByte(byte(u))
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// claudeMemoryDirs 返回当前工作区对应的 Claude memory 目录候选列表：
// 优先返回磁盘上已存在的目录（兼容 worktree 指向主仓根及软链路径），都不存在时返回主编码路径供新建。
func claudeMemoryDirs(home, dir string) []string {
	var paths []string
	add := func(d string) {
		if d == "" {
			return
		}
		enc := EncodeClaudePath(d)
		mem := filepath.Join(home, ".claude", "projects", enc, "memory")
		if !slices.Contains(paths, mem) {
			paths = append(paths, mem)
		}
	}
	add(dir)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		add(real)
	}
	if _, root := gitDirAndMainRoot(dir); root != "" {
		add(root)
		if real, err := filepath.EvalSymlinks(root); err == nil {
			add(real)
		}
	}
	var existing []string
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			existing = append(existing, p)
		}
	}
	if len(existing) > 0 {
		return existing
	}
	if len(paths) > 0 {
		return paths[:1]
	}
	return nil
}

func scanClaudeDir(dir string, multiDirs bool) []Entry {
	items, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Entry
	for _, item := range items {
		name := item.Name()
		if strings.HasPrefix(name, ".") || strings.ToLower(filepath.Ext(name)) != ".md" {
			continue
		}
		p := filepath.Join(dir, name)
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() {
			continue
		}
		isIndex := strings.EqualFold(name, "MEMORY.md")
		title := strings.TrimSuffix(name, filepath.Ext(name))
		desc := ""
		kind := ""
		if isIndex {
			title = "MEMORY.md"
			kind = "index"
			if multiDirs {
				// 主仓与 worktree 同时存在 MEMORY.md 时用所属项目编码目录名做区分
				desc = filepath.Base(filepath.Dir(dir))
			}
		} else if data, err := readHead(p, 8*1024); err == nil {
			fm := parseFrontmatter(data)
			if fm.name != "" {
				title = fm.name
			} else if h := firstHeading(fm.body); h != "" {
				title = h
			}
			desc = fm.description
			kind = fm.memType
		}
		out = append(out, Entry{
			ID:          p,
			Agent:       skills.Claude,
			Scope:       ScopeProject,
			Title:       title,
			Description: desc,
			Kind:        kind,
			Path:        p,
			IsIndex:     isIndex,
			Bytes:       fi.Size(),
			ModTime:     fi.ModTime(),
		})
	}
	return out
}

func scanGrokScopeDir(scopeDir string, scope Scope) []Entry {
	var out []Entry
	// Grok 的 MEMORY.md 是自动生成索引，按官方文档标为只读
	indexPath := filepath.Join(scopeDir, "MEMORY.md")
	if fi, err := os.Stat(indexPath); err == nil && !fi.IsDir() {
		out = append(out, Entry{
			ID:       indexPath,
			Agent:    skills.Grok,
			Scope:    scope,
			Title:    "MEMORY.md",
			Kind:     "index",
			Path:     indexPath,
			ReadOnly: true,
			IsIndex:  true,
			Bytes:    fi.Size(),
			ModTime:  fi.ModTime(),
		})
	}
	scanSub := func(sub, kind string, readOnly bool) {
		dir := filepath.Join(scopeDir, sub)
		items, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, item := range items {
			name := item.Name()
			if strings.HasPrefix(name, ".") || strings.ToLower(filepath.Ext(name)) != ".md" {
				continue
			}
			p := filepath.Join(dir, name)
			fi, err := os.Stat(p)
			if err != nil || fi.IsDir() {
				continue
			}
			title := strings.TrimSuffix(name, filepath.Ext(name))
			desc := ""
			if data, err := readHead(p, 4*1024); err == nil {
				fm := parseFrontmatter(data)
				if fm.name != "" {
					title = fm.name
				} else if h := firstHeading(fm.body); h != "" {
					title = h
				}
				desc = fm.description
				if desc == "" {
					desc = firstSummaryLine(fm.body)
				}
			}
			out = append(out, Entry{
				ID:          p,
				Agent:       skills.Grok,
				Scope:       scope,
				Title:       title,
				Description: desc,
				Kind:        kind,
				Path:        p,
				ReadOnly:    readOnly,
				Bytes:       fi.Size(),
				ModTime:     fi.ModTime(),
			})
		}
	}
	scanSub("topics", "topic", false)
	// observations/_inbox 受 memory_state.sqlite 的 content_hash 追踪，标为只读避免外部改删触发隔离
	scanSub(filepath.Join("observations", "_inbox"), "inbox", true)
	return out
}

func matchGrokWorkspaceDir(grokRoot, dir string) string {
	wsRoot := filepath.Join(grokRoot, "workspaces")
	items, err := os.ReadDir(wsRoot)
	if err != nil {
		return ""
	}
	repoKey := gitOriginRepoKey(dir)
	if repoKey != "" {
		for _, item := range items {
			if !item.IsDir() || strings.HasPrefix(item.Name(), ".") {
				continue
			}
			cand := filepath.Join(wsRoot, item.Name())
			if rk := readGrokRepoKey(filepath.Join(cand, "memory_state.sqlite")); rk != "" && strings.EqualFold(rk, repoKey) {
				return cand
			}
		}
	}
	return ""
}

func readGrokRepoKey(dbPath string) string {
	fi, err := os.Stat(dbPath)
	if err != nil || fi.IsDir() {
		return ""
	}
	modUnix := fi.ModTime().UnixNano()
	size := fi.Size()

	grokRepoCacheMu.Lock()
	if cached, ok := grokRepoCache[dbPath]; ok && cached.modUnix == modUnix && cached.size == size {
		grokRepoCacheMu.Unlock()
		return cached.repoKey
	}
	grokRepoCacheMu.Unlock()

	db, err := openSQLiteRO(dbPath)
	if err != nil {
		return ""
	}
	defer db.Close()
	var repoKey string
	if err := db.QueryRow(`SELECT repo_key FROM memory_v2_server_store LIMIT 1`).Scan(&repoKey); err != nil {
		repoKey = ""
	}
	repoKey = strings.TrimSpace(repoKey)

	grokRepoCacheMu.Lock()
	grokRepoCache[dbPath] = grokRepoCacheEntry{modUnix: modUnix, size: size, repoKey: repoKey}
	grokRepoCacheMu.Unlock()
	return repoKey
}

func readGrokMemoryEnabled(home string) *bool {
	var cfg struct {
		Memory struct {
			Enabled *bool `toml:"enabled"`
		} `toml:"memory"`
		MemoryV2 struct {
			Enabled *bool `toml:"enabled"`
		} `toml:"memory_v2"`
	}
	if _, err := toml.DecodeFile(filepath.Join(home, ".grok", "config.toml"), &cfg); err != nil {
		return nil
	}
	if cfg.MemoryV2.Enabled != nil {
		return cfg.MemoryV2.Enabled
	}
	return cfg.Memory.Enabled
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

// codexMemoryDB 选择版本号最大的 memories_<N>.sqlite。
func codexMemoryDB(codexDir string) string {
	entries, err := os.ReadDir(codexDir)
	if err != nil {
		return ""
	}
	best, bestPath := -1, ""
	for _, e := range entries {
		if m := codexMemDBRe.FindStringSubmatch(e.Name()); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > best {
				best, bestPath = n, filepath.Join(codexDir, e.Name())
			}
		}
	}
	return bestPath
}

func scanCodex(codexDir string) []Entry {
	var out []Entry
	// 1. 静态 Markdown 文件（只读展示）
	memDir := filepath.Join(codexDir, "memories")
	if items, err := os.ReadDir(memDir); err == nil {
		for _, item := range items {
			name := item.Name()
			if strings.HasPrefix(name, ".") || strings.ToLower(filepath.Ext(name)) != ".md" {
				continue
			}
			p := filepath.Join(memDir, name)
			fi, err := os.Stat(p)
			if err != nil || fi.IsDir() {
				continue
			}
			title := strings.TrimSuffix(name, filepath.Ext(name))
			desc := ""
			if data, err := readHead(p, 4*1024); err == nil {
				fm := parseFrontmatter(data)
				if h := firstHeading(fm.body); h != "" {
					title = h
				}
				desc = firstSummaryLine(fm.body)
			}
			out = append(out, Entry{
				ID:          p,
				Agent:       skills.Codex,
				Scope:       ScopeGlobal,
				Title:       title,
				Description: desc,
				Kind:        "topic",
				Path:        p,
				ReadOnly:    true,
				Bytes:       fi.Size(),
				ModTime:     fi.ModTime(),
			})
		}
	}

	// 2. memories_<N>.sqlite 只读查询 stage1_outputs
	dbPath := codexMemoryDB(codexDir)
	if dbPath == "" {
		return out
	}
	db, err := openSQLiteRO(dbPath)
	if err != nil {
		return out
	}
	defer db.Close()

	rows, err := db.Query(`SELECT thread_id, COALESCE(rollout_slug, ''), COALESCE(rollout_summary, ''), COALESCE(raw_memory, ''), generated_at FROM stage1_outputs ORDER BY source_updated_at DESC LIMIT 50`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var threadID, slug, summary, raw string
		var genAt int64
		if err := rows.Scan(&threadID, &slug, &summary, &raw, &genAt); err != nil {
			continue
		}
		body := strings.TrimSpace(raw)
		if body == "" {
			body = strings.TrimSpace(summary)
		}
		if body == "" {
			continue
		}
		title := strings.TrimSpace(slug)
		if title == "" {
			title = threadID
		}
		var mod time.Time
		if genAt > 1e12 {
			mod = time.UnixMilli(genAt)
		} else if genAt > 0 {
			mod = time.Unix(genAt, 0)
		}
		desc := strings.TrimSpace(summary)
		if desc == "" {
			desc = firstSummaryLine(body)
		}
		out = append(out, Entry{
			ID:          "codex:thread:" + threadID,
			Agent:       skills.Codex,
			Scope:       ScopeGlobal,
			Title:       title,
			Description: desc,
			Kind:        "rollout",
			Content:     body,
			ReadOnly:    true,
			Bytes:       int64(len(body)),
			ModTime:     mod,
		})
	}
	return out
}

func openSQLiteRO(path string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(200)")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "temp_store(2)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// gitDirAndMainRoot 返回 dir 对应的真实 git 目录（用于读取 config，兼容 worktree、submodule 与 --separate-git-dir）
// 以及主工作树根路径（worktree 会解开 commondir 回到主仓根）。
func gitDirAndMainRoot(dir string) (gitDir, mainRoot string) {
	dir = filepath.Clean(dir)
	for d := dir; ; {
		dotGit := filepath.Join(d, ".git")
		fi, err := os.Lstat(dotGit)
		if err == nil {
			if fi.IsDir() {
				return dotGit, d
			}
			// worktree / submodule / --separate-git-dir 的 .git 是文本文件：gitdir: <path>
			if b, err := os.ReadFile(dotGit); err == nil {
				line := strings.TrimSpace(string(b))
				if gd, ok := strings.CutPrefix(line, "gitdir:"); ok {
					gd = strings.TrimSpace(gd)
					if !filepath.IsAbs(gd) {
						gd = filepath.Join(d, gd)
					}
					gd = filepath.Clean(gd)
					if common, err := os.ReadFile(filepath.Join(gd, "commondir")); err == nil {
						cd := strings.TrimSpace(string(common))
						if !filepath.IsAbs(cd) {
							cd = filepath.Join(gd, cd)
						}
						cd = filepath.Clean(cd)
						if filepath.Base(cd) == ".git" {
							return cd, filepath.Dir(cd)
						}
						return cd, d
					}
					if filepath.Base(filepath.Dir(gd)) == "worktrees" && filepath.Base(filepath.Dir(filepath.Dir(gd))) == ".git" {
						cd := filepath.Dir(filepath.Dir(gd))
						return cd, filepath.Dir(cd)
					}
					return gd, d
				}
			}
			return "", d
		}
		up := filepath.Dir(d)
		if up == d {
			return "", ""
		}
		d = up
	}
}

// gitOriginRepoKey 从 git 配置读取 origin 远端并归一化为 owner/repo（供匹配 Grok memory-v2 的 repo_key）。
func gitOriginRepoKey(dir string) string {
	gitDir, _ := gitDirAndMainRoot(dir)
	if gitDir == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(gitDir, "config"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	inOrigin := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inOrigin = strings.EqualFold(line, `[remote "origin"]`)
			continue
		}
		if !inOrigin {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && strings.EqualFold(strings.TrimSpace(k), "url") {
			return normalizeRepoKey(strings.TrimSpace(v))
		}
	}
	return ""
}

func normalizeRepoKey(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimRight(raw, "/")
	raw = strings.TrimSuffix(raw, ".git")
	if raw == "" {
		return ""
	}
	// SCP 风格：git@github.com:owner/repo
	if !strings.Contains(raw, "://") {
		if _, rest, ok := strings.Cut(raw, ":"); ok {
			return strings.Trim(rest, "/")
		}
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.Trim(u.Path, "/")
}

type frontmatter struct {
	name        string
	description string
	memType     string
	body        string
}

func parseFrontmatter(src string) frontmatter {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	rest, ok := strings.CutPrefix(src, "---\n")
	if !ok {
		return frontmatter{body: src}
	}
	head, body, ok := strings.Cut(rest, "\n---")
	if !ok {
		return frontmatter{body: src}
	}
	body = strings.TrimPrefix(body, "\n")
	var fm frontmatter
	fm.body = body
	inMeta := false
	for _, rawLine := range strings.Split(head, "\n") {
		if strings.TrimSpace(rawLine) == "" {
			continue
		}
		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " \t"))
		line := strings.TrimSpace(rawLine)
		if indent == 0 {
			inMeta = false
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = trimYAMLQuotes(strings.TrimSpace(v))
		if indent == 0 && k == "metadata" && v == "" {
			inMeta = true
			continue
		}
		switch {
		case indent == 0 && k == "name":
			fm.name = v
		case indent == 0 && k == "description":
			fm.description = v
		case indent == 0 && k == "type":
			fm.memType = v
		case inMeta && k == "type" && fm.memType == "":
			fm.memType = v
		}
	}
	return fm
}

func trimYAMLQuotes(s string) string {
	if len(s) < 2 {
		return s
	}
	if s[0] == '"' && s[len(s)-1] == '"' {
		var unquoted string
		if json.Unmarshal([]byte(s), &unquoted) == nil {
			return unquoted
		}
		return s[1 : len(s)-1]
	}
	if s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	return s
}

func firstHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if h, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(h)
		}
	}
	return ""
}

func firstSummaryLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "---") {
			continue
		}
		line = strings.TrimPrefix(line, "- ")
		line = strings.TrimPrefix(line, "* ")
		return strings.TrimSpace(line)
	}
	return ""
}

func readHead(path string, maxBytes int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, maxBytes)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return "", err
	}
	return string(buf[:n]), nil
}
