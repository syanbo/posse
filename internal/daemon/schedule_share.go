package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/cronx"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	scheduleBundleSchema      = "posse.schedule.v1"
	scheduleBundleVersion     = 1
	maxScheduleBundleBytes    = 2 << 20   // 整包 JSON 上限 2 MiB（支持附带多个脚本文本与技能目录）
	maxScheduleAssetFileBytes = 256 << 10 // 单个脚本或技能文件上限 256 KiB
	maxScheduleBundleSkills   = 16
	maxScheduleSkillFiles     = 32
	maxScheduleBundleScripts  = 64
	maxScheduleNameBytes      = 200
	maxSchedulePromptBytes    = 64 << 10
	maxSchedulePrecheckBytes  = 8 << 10
	maxDetectedLocalPaths     = 10

	schedPlaceholderWorkspace = "{{POSSE_WORKSPACE}}"
)

// ScheduleBundle 是面向跨用户/跨设备完整分享的定时任务自包含配置包：
// 包含任务规则、可选内嵌的绑定机器人与 SOUL.md、可选附带的本地技能目录与脚本文件、可选跨次记忆，
// 自动重写本机绝对路径为可移植占位符，并剔除本机实例 ID、飞书凭证、历史运行与信任脚本白名单。
type ScheduleBundle struct {
	Schema     string                `json:"schema"`
	Version    int                   `json:"version"`
	ExportedAt time.Time             `json:"exportedAt"`
	Schedule   ScheduleBundleSpec    `json:"schedule"`
	Role       *ScheduleBundleRole   `json:"role,omitempty"`
	Skills     []ScheduleBundleSkill `json:"skills,omitempty"`
	Scripts    []ScheduleBundleFile  `json:"scripts,omitempty"`
	Memory     string                `json:"memory,omitempty"`
	Hints      *ScheduleBundleHints  `json:"hints,omitempty"`
}

// ScheduleBundleSpec 保存定时任务可跨机器复用的全部规则与执行参数。
type ScheduleBundleSpec struct {
	Name          string `json:"name"`
	Expr          string `json:"expr"`
	Timezone      string `json:"timezone,omitempty"`
	GraceMinutes  int    `json:"graceMinutes"`
	OverlapPolicy string `json:"overlapPolicy"`
	PrecheckCmd   string `json:"precheckCmd,omitempty"`
	PrecheckSec   int    `json:"precheckSec"`
	WorkspaceMode string `json:"workspaceMode"`
	SessionMode   string `json:"sessionMode,omitempty"`
	BaseBranch    string `json:"baseBranch,omitempty"`
	KeepWorktrees int    `json:"keepWorktrees"`
	Agent         string `json:"agent"`
	Model         string `json:"model,omitempty"`
	Effort        string `json:"effort,omitempty"`
	Fast          *bool  `json:"fast,omitempty"`
	Permission    string `json:"permission,omitempty"`
	Prompt        string `json:"prompt"`
	TimeoutSec    int    `json:"timeoutSec"`
	UseMemory     bool   `json:"useMemory"`
	NotifyDesktop bool   `json:"notifyDesktop"`
	NotifyMobile  bool   `json:"notifyMobile"`
}

// ScheduleBundleRole 保存定时任务所绑定全局机器人的可移植定义与 SOUL.md（不含本机 ID、头像、个人 MEMORY.md 与信任脚本白名单）。
type ScheduleBundleRole struct {
	Name              string   `json:"name"`
	Description       string   `json:"description,omitempty"`
	Agent             string   `json:"agent,omitempty"`
	Model             string   `json:"model,omitempty"`
	Effort            string   `json:"effort,omitempty"`
	Permission        string   `json:"permission"`
	Color             int      `json:"color"`
	ReadOnlyHosts     []string `json:"readOnlyHosts,omitempty"`
	WritePaths        []string `json:"writePaths,omitempty"`
	AllowedMCPServers []string `json:"allowedMcpServers,omitempty"`
	Soul              string   `json:"soul,omitempty"`
}

// ScheduleBundleSkill 保存随包附带的单个技能目录及其纯文本文件列表（必须包含 SKILL.md）。
type ScheduleBundleSkill struct {
	Name  string               `json:"name"`
	Files []ScheduleBundleFile `json:"files"`
}

// ScheduleBundleFile 保存随包附带的单个脚本文本或技能内文件。
type ScheduleBundleFile struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	Executable bool   `json:"executable,omitempty"`
}

// ScheduleBundleHints 提示导入方源任务的上下文信息与需适配项。
type ScheduleBundleHints struct {
	ProjectName        string   `json:"projectName,omitempty"`
	WorkspaceName      string   `json:"workspaceName,omitempty"`
	HasLarkNotify      bool     `json:"hasLarkNotify,omitempty"`
	HadTrustedScripts  bool     `json:"hadTrustedScripts,omitempty"`
	DetectedLocalPaths []string `json:"detectedLocalPaths,omitempty"`
}

type scheduleExportPreviewParams struct {
	ID string `json:"id"`
}

type scheduleAssetCandidate struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // skill | script
	Label      string `json:"label"`
	SourcePath string `json:"sourcePath"`
	FileCount  int    `json:"fileCount"`
	Bytes      int    `json:"bytes"`
	Selected   bool   `json:"selected"`
}

type scheduleExportPreviewResult struct {
	ScheduleName   string                   `json:"scheduleName"`
	HasRole        bool                     `json:"hasRole,omitempty"`
	RoleName       string                   `json:"roleName,omitempty"`
	HasMemory      bool                     `json:"hasMemory,omitempty"`
	MemoryBytes    int                      `json:"memoryBytes,omitempty"`
	Skills         []scheduleAssetCandidate `json:"skills,omitempty"`
	Scripts        []scheduleAssetCandidate `json:"scripts,omitempty"`
	UnbundledPaths []string                 `json:"unbundledPaths,omitempty"`
}

type scheduleExportParams struct {
	ID             string   `json:"id"`
	IncludeMemory  bool     `json:"includeMemory,omitempty"`
	IncludeSkills  []string `json:"includeSkills,omitempty"`
	IncludeScripts []string `json:"includeScripts,omitempty"`
	AutoAssets     bool     `json:"autoAssets,omitempty"`
}

type scheduleImportParams struct {
	Bundle        json.RawMessage `json:"bundle"`
	Project       string          `json:"project,omitempty"`
	Workspace     string          `json:"workspace,omitempty"`
	Name          string          `json:"name,omitempty"`
	RoleMode      string          `json:"roleMode,omitempty"`  // reuse | create | none
	SkillMode     string          `json:"skillMode,omitempty"` // bundle | reuse | none
	ImportScripts *bool           `json:"importScripts,omitempty"`
	Enabled       bool            `json:"enabled,omitempty"`
}

type scheduleImportResult struct {
	Schedule         scheduleInfo `json:"schedule"`
	RoleAction       string       `json:"roleAction,omitempty"` // reused | created | skipped
	RoleName         string       `json:"roleName,omitempty"`
	InstalledSkills  []string     `json:"installedSkills,omitempty"`
	ReusedSkills     []string     `json:"reusedSkills,omitempty"`
	InstalledScripts []string     `json:"installedScripts,omitempty"`
	Warnings         []string     `json:"warnings,omitempty"`
}

var (
	localAbsPathRe   = regexp.MustCompile(`(?:/Users/[^\s"'` + "`" + `<>|;,)\]}]+|/home/[^\s"'` + "`" + `<>|;,)\]}]+|/root/[^\s"'` + "`" + `<>|;,)\]}]+|[A-Za-z]:[/\\]Users[/\\][^\s"'` + "`" + `<>|;,)\]}]+)`)
	assetRefPathRe   = regexp.MustCompile(`(?:/[^\s"'` + "`" + `<>|;,)\]}]+|~/[^\s"'` + "`" + `<>|;,)\]}]+|\$HOME/[^\s"'` + "`" + `<>|;,)\]}]+|\.{1,2}/[^\s"'` + "`" + `<>|;,)\]}]+|[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+\.(?:py|sh|bash|zsh|js|mjs|cjs|ts|mts|rb|pl|lua|sql|md))`)
	validSkillNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

func isLocalPathLeftBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', '(', '=', ',', ':', ';', '[', '{':
		return true
	default:
		return false
	}
}

func isPathRightBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', ')', ']', '}', ',', ';', ':', '/', '\\', '|', '&', '>', '<':
		return true
	default:
		return false
	}
}

func detectLocalPaths(texts ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, txt := range texts {
		for _, loc := range localAbsPathRe.FindAllStringIndex(txt, -1) {
			// 排除紧跟在域名/字母/路径段后的 URL（如 https://example.com/home/dashboard）
			if loc[0] > 0 && !isLocalPathLeftBoundary(txt[loc[0]-1]) {
				continue
			}
			p := strings.TrimRight(txt[loc[0]:loc[1]], ".,:;")
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
			if len(out) >= maxDetectedLocalPaths {
				return out
			}
		}
	}
	return out
}

func skillPlaceholder(name string) string { return "{{POSSE_SKILL:" + name + "}}" }
func scriptPlaceholder(rel string) string { return "{{POSSE_SCRIPT:" + rel + "}}" }

// replacePathBoundary 在字符串中按路径边界精确替换 oldPath -> replacement，
// 避免把 /path/foo 错替换进 /path/foobar 或 URL 片段。
func replacePathBoundary(text, oldPath, replacement string) string {
	if text == "" || oldPath == "" || oldPath == replacement {
		return text
	}
	var b strings.Builder
	start := 0
	for {
		idx := strings.Index(text[start:], oldPath)
		if idx < 0 {
			b.WriteString(text[start:])
			break
		}
		absIdx := start + idx
		endIdx := absIdx + len(oldPath)
		leftOK := absIdx == 0 || isLocalPathLeftBoundary(text[absIdx-1])
		rightOK := endIdx == len(text) || isPathRightBoundary(text[endIdx])
		if leftOK && rightOK {
			b.WriteString(text[start:absIdx])
			b.WriteString(replacement)
			start = endIdx
			continue
		}
		b.WriteString(text[start : absIdx+1])
		start = absIdx + 1
	}
	return b.String()
}

type pathReplacement struct {
	old string
	new string
}

func applyPathReplacements(text string, reps []pathReplacement) string {
	for _, r := range reps {
		text = replacePathBoundary(text, r.old, r.new)
	}
	return text
}

func isSensitiveAssetFileName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return true
	}
	if low == ".env" || strings.HasPrefix(low, ".env.") || strings.HasSuffix(low, ".env") {
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".crt", ".cer"} {
		if strings.HasSuffix(low, ext) {
			return true
		}
	}
	for _, kw := range []string{"id_rsa", "id_ed25519", "id_ecdsa", "credentials", "secret", ".netrc", ".npmrc", ".pypirc"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isIgnoredSkillEntry(name string) bool {
	switch name {
	case ".git", "node_modules", "__pycache__", ".venv", "venv", ".DS_Store", ".pytest_cache", ".mypy_cache":
		return true
	}
	return false
}

var allowedScriptExts = map[string]bool{
	".py": true, ".sh": true, ".bash": true, ".zsh": true,
	".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".mts": true,
	".rb": true, ".pl": true, ".lua": true, ".sql": true, ".awk": true, ".jq": true,
	".yaml": true, ".yml": true, ".toml": true, ".json": true, ".md": true, ".txt": true,
}

func isBundleableScriptFile(absPath string, data []byte, mode fs.FileMode) bool {
	base := filepath.Base(absPath)
	if isSensitiveAssetFileName(base) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(base))
	if allowedScriptExts[ext] {
		return true
	}
	// 无扩展名但带 shebang 且具可执行位的文本脚本也允许打包
	if ext == "" && mode&0o111 != 0 && bytes.HasPrefix(data, []byte("#!")) {
		return true
	}
	return false
}

func readSafeTextAssetFile(absPath string, maxBytes int) ([]byte, fs.FileMode, bool) {
	fi, err := os.Lstat(absPath)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, 0, false
	}
	if fi.Size() > int64(maxBytes) {
		return nil, 0, false
	}
	data, err := os.ReadFile(absPath)
	if err != nil || len(data) > maxBytes {
		return nil, 0, false
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, 0, false
	}
	return data, fi.Mode(), true
}

func isValidSkillDirName(name string) bool {
	if !validSkillNameRe.MatchString(name) {
		return false
	}
	return name != "." && name != ".."
}

func cleanBundleRelPath(rel string) (string, bool) {
	if rel == "" || strings.ContainsRune(rel, 0) || strings.ContainsRune(rel, '\\') {
		return "", false
	}
	for _, r := range rel {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	if strings.HasPrefix(rel, "/") || strings.Contains(rel, ":") {
		return "", false
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." || isIgnoredSkillEntry(seg) {
			return "", false
		}
	}
	if isSensitiveAssetFileName(path.Base(cleaned)) {
		return "", false
	}
	return cleaned, true
}

type discoveredSkill struct {
	name       string
	dir        string
	rawAliases []string // 原文中出现过的不同写法（如 ~/... 或未 Clean 路径）
	files      []ScheduleBundleFile
	totalBytes int
}

type discoveredScript struct {
	absPath    string
	relPath    string
	rawAliases []string
	content    string
	executable bool
	size       int
}

type discoveredAssets struct {
	skills         []discoveredSkill
	scripts        []discoveredScript
	unbundledPaths []string
}

func extractRawAssetRefs(texts ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, txt := range texts {
		for _, loc := range assetRefPathRe.FindAllStringIndex(txt, -1) {
			if loc[0] > 0 && !isLocalPathLeftBoundary(txt[loc[0]-1]) {
				continue
			}
			raw := strings.TrimRight(txt[loc[0]:loc[1]], ".,:;")
			if raw == "" || seen[raw] {
				continue
			}
			// 跳过明显非文件系统路径的短片段（如 /api/v1 或 /dev/null）
			if strings.HasPrefix(raw, "/dev/") || strings.HasPrefix(raw, "/proc/") || strings.HasPrefix(raw, "/sys/") {
				continue
			}
			seen[raw] = true
			out = append(out, raw)
		}
	}
	return out
}

func resolveAssetRefPath(raw, baseDir, userHome string) (string, bool) {
	p := raw
	switch {
	case strings.HasPrefix(p, "~/"):
		if userHome == "" {
			return "", false
		}
		p = filepath.Join(userHome, p[2:])
	case strings.HasPrefix(p, "$HOME/"):
		if userHome == "" {
			return "", false
		}
		p = filepath.Join(userHome, p[len("$HOME/"):])
	case filepath.IsAbs(p):
		p = filepath.Clean(p)
	default:
		if baseDir == "" {
			return "", false
		}
		p = filepath.Clean(filepath.Join(baseDir, p))
	}
	return p, true
}

// findSkillRootForPath 若 absPath 指向某个技能的 SKILL.md 或技能目录内部文件，返回技能根目录和技能名。
func findSkillRootForPath(absPath string) (skillDir, skillName string, ok bool) {
	fi, err := os.Lstat(absPath)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 {
		return "", "", false
	}
	dir := absPath
	if !fi.IsDir() {
		if filepath.Base(absPath) == "SKILL.md" {
			skillDir = filepath.Dir(absPath)
			skillName = filepath.Base(skillDir)
			if isValidSkillDirName(skillName) {
				return skillDir, skillName, true
			}
			return "", "", false
		}
		dir = filepath.Dir(absPath)
	}
	// 向上最多查找 3 层，确认是否位于存在 SKILL.md 的技能目录内
	cur := dir
	for depth := 0; depth < 4 && cur != "" && cur != filepath.Dir(cur); depth++ {
		if sfi, serr := os.Lstat(filepath.Join(cur, "SKILL.md")); serr == nil && sfi.Mode().IsRegular() && sfi.Mode()&os.ModeSymlink == 0 {
			name := filepath.Base(cur)
			if isValidSkillDirName(name) {
				return cur, name, true
			}
			return "", "", false
		}
		cur = filepath.Dir(cur)
	}
	return "", "", false
}

func collectSkillDir(skillDir, skillName string) (discoveredSkill, bool) {
	var files []ScheduleBundleFile
	totalBytes := 0
	hasSkillMD := false

	err := filepath.WalkDir(skillDir, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == skillDir {
			return nil
		}
		name := entry.Name()
		if isIgnoredSkillEntry(name) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// 拒绝符号链接
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if isSensitiveAssetFileName(name) {
			return nil
		}
		rel, err := filepath.Rel(skillDir, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		cleaned, ok := cleanBundleRelPath(rel)
		if !ok {
			return nil
		}
		data, mode, ok := readSafeTextAssetFile(p, maxScheduleAssetFileBytes)
		if !ok {
			return nil
		}
		if len(files) >= maxScheduleSkillFiles {
			return fs.SkipAll
		}
		if cleaned == "SKILL.md" {
			hasSkillMD = true
		}
		files = append(files, ScheduleBundleFile{
			Path:       cleaned,
			Content:    string(data),
			Executable: mode&0o111 != 0,
		})
		totalBytes += len(data)
		return nil
	})
	if err != nil || !hasSkillMD || len(files) == 0 {
		return discoveredSkill{}, false
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return discoveredSkill{
		name:       skillName,
		dir:        skillDir,
		files:      files,
		totalBytes: totalBytes,
	}, true
}

func assignScriptBundlePaths(scripts []discoveredScript) {
	if len(scripts) == 0 {
		return
	}
	if len(scripts) == 1 {
		scripts[0].relPath = filepath.Base(scripts[0].absPath)
		return
	}
	// 计算所有脚本目录的公共祖先前缀，保留最短且无冲突的相对路径
	dirs := make([][]string, len(scripts))
	for i, s := range scripts {
		d := filepath.ToSlash(filepath.Dir(s.absPath))
		dirs[i] = strings.Split(strings.Trim(d, "/"), "/")
	}
	commonLen := len(dirs[0])
	for _, segs := range dirs[1:] {
		if len(segs) < commonLen {
			commonLen = len(segs)
		}
		for k := 0; k < commonLen; k++ {
			if segs[k] != dirs[0][k] {
				commonLen = k
				break
			}
		}
	}
	used := map[string]int{}
	for i := range scripts {
		base := filepath.Base(scripts[i].absPath)
		tail := dirs[i][commonLen:]
		var rel string
		if len(tail) == 0 {
			rel = base
		} else {
			rel = path.Join(append(slices.Clone(tail), base)...)
		}
		cleaned, ok := cleanBundleRelPath(rel)
		if !ok {
			cleaned = base
		}
		if used[cleaned] > 0 {
			used[cleaned]++
			ext := path.Ext(cleaned)
			stem := strings.TrimSuffix(cleaned, ext)
			cleaned = fmt.Sprintf("%s-%d%s", stem, used[cleaned], ext)
		} else {
			used[cleaned] = 1
		}
		scripts[i].relPath = cleaned
	}
}

func (d *Daemon) scheduleBaseDir(sc store.Schedule) string {
	if sc.WorkspaceID != "" {
		if w, err := d.store.Workspace(sc.WorkspaceID); err == nil && w.Path != "" {
			return w.Path
		}
	}
	if sc.ProjectID != "" {
		if proj, err := d.store.FindProject(sc.ProjectID); err == nil && proj.Path != "" {
			return proj.Path
		}
	}
	return ""
}

func (d *Daemon) discoverScheduleAssets(sc store.Schedule, soulText string) discoveredAssets {
	baseDir := d.scheduleBaseDir(sc)
	userHome, _ := os.UserHomeDir()

	skillByDir := map[string]*discoveredSkill{}
	skillByName := map[string]string{} // name -> dir（防止同名技能冲突）
	scriptByAbs := map[string]*discoveredScript{}
	unbundledSeen := map[string]bool{}
	var unbundled []string

	addUnbundled := func(p string) {
		if p != "" && !unbundledSeen[p] {
			unbundledSeen[p] = true
			unbundled = append(unbundled, p)
		}
	}

	scanRefs := func(refs []string, recordUnbundled bool) {
		for _, raw := range refs {
			abs, ok := resolveAssetRefPath(raw, baseDir, userHome)
			if !ok {
				continue
			}
			if skillDir, skillName, isSkill := findSkillRootForPath(abs); isSkill {
				if existing, ok := skillByDir[skillDir]; ok {
					// 记录原文里对应的技能目录别名
					if alias := deriveDirAlias(raw, abs, skillDir); alias != "" && !slices.Contains(existing.rawAliases, alias) {
						existing.rawAliases = append(existing.rawAliases, alias)
					}
					continue
				}
				if _, taken := skillByName[skillName]; taken {
					if recordUnbundled {
						addUnbundled(raw)
					}
					continue
				}
				if len(skillByDir) >= maxScheduleBundleSkills {
					if recordUnbundled {
						addUnbundled(raw)
					}
					continue
				}
				if sk, ok := collectSkillDir(skillDir, skillName); ok {
					if alias := deriveDirAlias(raw, abs, skillDir); alias != "" && alias != skillDir {
						sk.rawAliases = append(sk.rawAliases, alias)
					}
					skillByDir[skillDir] = &sk
					skillByName[skillName] = skillDir
					continue
				}
			}

			// 若已落在某个已收集技能目录下则不重复当作独立脚本
			if isInsideAnyDir(abs, skillByDir) {
				continue
			}

			if existing, ok := scriptByAbs[abs]; ok {
				if raw != abs && !slices.Contains(existing.rawAliases, raw) {
					existing.rawAliases = append(existing.rawAliases, raw)
				}
				continue
			}
			data, mode, ok := readSafeTextAssetFile(abs, maxScheduleAssetFileBytes)
			if !ok || !isBundleableScriptFile(abs, data, mode) {
				if recordUnbundled && localAbsPathRe.MatchString(raw) {
					addUnbundled(raw)
				}
				continue
			}
			if len(scriptByAbs) >= maxScheduleBundleScripts {
				if recordUnbundled {
					addUnbundled(raw)
				}
				continue
			}
			scFile := &discoveredScript{
				absPath:    abs,
				content:    string(data),
				executable: mode&0o111 != 0,
				size:       len(data),
			}
			if raw != abs {
				scFile.rawAliases = append(scFile.rawAliases, raw)
			}
			scriptByAbs[abs] = scFile
		}
	}

	// 第一轮：扫描任务 precheckCmd、prompt 与绑定角色 SOUL.md
	scanRefs(extractRawAssetRefs(sc.PrecheckCmd, sc.Prompt, soulText), true)

	// 第二轮：扫描已发现技能的 SKILL.md 内部进一步引用的外部脚本（覆盖技能驱动自动化脚本的常见模式）
	var skillDocs []string
	for _, sk := range skillByDir {
		for _, f := range sk.files {
			if f.Path == "SKILL.md" {
				skillDocs = append(skillDocs, f.Content)
			}
		}
	}
	if len(skillDocs) > 0 {
		scanRefs(extractRawAssetRefs(skillDocs...), false)
	}

	// 再次过滤：如果第二轮有新技能覆盖了第一轮收集到的单个脚本，避免重复打包
	var skills []discoveredSkill
	for _, sk := range skillByDir {
		skills = append(skills, *sk)
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].name < skills[j].name })

	var scripts []discoveredScript
	for abs, sf := range scriptByAbs {
		if isInsideAnyDir(abs, skillByDir) {
			continue
		}
		scripts = append(scripts, *sf)
	}
	sort.Slice(scripts, func(i, j int) bool { return scripts[i].absPath < scripts[j].absPath })
	assignScriptBundlePaths(scripts)

	return discoveredAssets{
		skills:         skills,
		scripts:        scripts,
		unbundledPaths: unbundled,
	}
}

func deriveDirAlias(raw, resolvedAbs, targetDir string) string {
	rel, err := filepath.Rel(targetDir, resolvedAbs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	if rel == "." {
		return raw
	}
	suffix := "/" + filepath.ToSlash(rel)
	if strings.HasSuffix(raw, suffix) {
		return strings.TrimSuffix(raw, suffix)
	}
	return ""
}

func isInsideAnyDir(absPath string, skillByDir map[string]*discoveredSkill) bool {
	for dir := range skillByDir {
		if absPath == dir || strings.HasPrefix(absPath, dir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// unmarshalScheduleBundle 解析分享包，兼容直接传入 JSON 对象、序列化后的 JSON 字符串，以及 CLI --json 包装的 {"ok":true,"result":{...}}。
func unmarshalScheduleBundle(raw json.RawMessage) (ScheduleBundle, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "schedule bundle required")
	}
	if len(trimmed) > maxScheduleBundleBytes {
		return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "schedule bundle is too large")
	}
	// 解包 JSON 字符串形式
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "invalid schedule bundle format")
		}
		trimmed = strings.TrimSpace(s)
		if len(trimmed) > maxScheduleBundleBytes {
			return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "schedule bundle is too large")
		}
	}
	// 兼容 CLI `--json` 外层信封 {"ok":true,"result":{...}}
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err == nil && env.OK && len(env.Result) > 0 {
		trimmed = strings.TrimSpace(string(env.Result))
	}
	var bundle ScheduleBundle
	if err := json.Unmarshal([]byte(trimmed), &bundle); err != nil {
		return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "invalid schedule bundle format")
	}
	return bundle, nil
}

// scheduleExportPreview 扫描指定定时任务关联的机器人、记忆、技能与外部脚本，供桌面端分享弹窗勾选确认。
func (d *Daemon) scheduleExportPreview(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[scheduleExportPreviewParams](raw)
	if err != nil {
		return nil, err
	}
	sc, err := d.store.Schedule(strings.TrimSpace(p.ID))
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "schedule not found")
	}
	res := scheduleExportPreviewResult{
		ScheduleName: sc.Name,
	}
	var soulText string
	if sc.BotID != "" {
		if r, rerr := d.store.Bot(sc.BotID); rerr == nil {
			res.HasRole = true
			res.RoleName = r.Name
			soulText = strings.TrimSpace(d.roleSoulText(r.ID))
		}
	}
	if sc.UseMemory && sc.Agent != store.ScheduleAgentShell {
		if mem := d.readScheduleMemorySafe(sc.ID); strings.TrimSpace(mem) != "" {
			res.HasMemory = true
			res.MemoryBytes = len(mem)
		}
	}
	assets := d.discoverScheduleAssets(sc, soulText)
	for _, sk := range assets.skills {
		res.Skills = append(res.Skills, scheduleAssetCandidate{
			ID:         sk.name,
			Kind:       "skill",
			Label:      sk.name,
			SourcePath: sk.dir,
			FileCount:  len(sk.files),
			Bytes:      sk.totalBytes,
			Selected:   true,
		})
	}
	for _, sf := range assets.scripts {
		res.Scripts = append(res.Scripts, scheduleAssetCandidate{
			ID:         sf.absPath,
			Kind:       "script",
			Label:      sf.relPath,
			SourcePath: sf.absPath,
			FileCount:  1,
			Bytes:      sf.size,
			Selected:   true,
		})
	}
	res.UnbundledPaths = assets.unbundledPaths
	return res, nil
}

// scheduleExport 导出一条脱敏且自包含的定时任务分享包：
// 支持按勾选或自动发现附带引用的本地技能与脚本文本，并将本机绝对路径自动重写为可移植占位符。
func (d *Daemon) scheduleExport(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[scheduleExportParams](raw)
	if err != nil {
		return nil, err
	}
	sc, err := d.store.Schedule(strings.TrimSpace(p.ID))
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "schedule not found")
	}
	info := d.buildScheduleInfo(sc, nil, nil, nil, nil)
	bundle := ScheduleBundle{
		Schema:     scheduleBundleSchema,
		Version:    scheduleBundleVersion,
		ExportedAt: d.schedNow().UTC(),
		Schedule: ScheduleBundleSpec{
			Name:          sc.Name,
			Expr:          sc.Expr,
			Timezone:      sc.Timezone,
			GraceMinutes:  sc.GraceMinutes,
			OverlapPolicy: normalizeOverlap(sc.OverlapPolicy),
			PrecheckCmd:   sc.PrecheckCmd,
			PrecheckSec:   normalizePrecheckSec(sc.PrecheckSec),
			WorkspaceMode: normalizeWSMode(sc.WorkspaceMode),
			SessionMode:   cmp.Or(sc.SessionMode, store.ScheduleSessionNew),
			BaseBranch:    sc.BaseBranch,
			KeepWorktrees: normalizeKeepWorktrees(sc.KeepWorktrees),
			Agent:         info.Agent,
			Model:         info.Model,
			Effort:        info.Effort,
			Fast:          sc.Fast,
			Permission:    info.Permission,
			Prompt:        sc.Prompt,
			TimeoutSec:    normalizeTimeoutSec(sc.TimeoutSec),
			UseMemory:     sc.UseMemory,
			NotifyDesktop: sc.NotifyDesktop,
			NotifyMobile:  sc.NotifyMobile,
		},
	}

	var soulText string
	var hadTrustedScripts bool
	if sc.BotID != "" {
		if r, rerr := d.store.Bot(sc.BotID); rerr == nil {
			soulText = strings.TrimSpace(d.roleSoulText(r.ID))
			hadTrustedScripts = len(r.TrustedScripts) > 0
			bundle.Role = &ScheduleBundleRole{
				Name:              r.Name,
				Description:       r.Description,
				Agent:             agent.NormalizeName(r.Agent),
				Model:             r.Model,
				Effort:            r.Effort,
				Permission:        cmp.Or(r.Permission, store.BotPermAsk),
				Color:             r.Color,
				ReadOnlyHosts:     slices.Clone(r.ReadOnlyHosts),
				WritePaths:        slices.Clone(r.WritePaths),
				AllowedMCPServers: slices.Clone(r.AllowedMCPServers),
				Soul:              soulText,
			}
		}
	}
	if p.IncludeMemory && sc.UseMemory && sc.Agent != store.ScheduleAgentShell {
		bundle.Memory = d.readScheduleMemorySafe(sc.ID)
	}

	// 按勾选（或 AutoAssets）收集技能与脚本，并构建从本机路径到占位符的精确替换表
	wantSkills := map[string]bool{}
	for _, s := range p.IncludeSkills {
		wantSkills[strings.TrimSpace(s)] = true
	}
	wantScripts := map[string]bool{}
	for _, s := range p.IncludeScripts {
		wantScripts[filepath.Clean(strings.TrimSpace(s))] = true
	}

	var reps []pathReplacement
	if p.AutoAssets || len(wantSkills) > 0 || len(wantScripts) > 0 {
		assets := d.discoverScheduleAssets(sc, soulText)
		for _, sk := range assets.skills {
			if !p.AutoAssets && !wantSkills[sk.name] {
				continue
			}
			ph := skillPlaceholder(sk.name)
			reps = append(reps, pathReplacement{old: sk.dir, new: ph})
			for _, alias := range sk.rawAliases {
				reps = append(reps, pathReplacement{old: alias, new: ph})
			}
			bundle.Skills = append(bundle.Skills, ScheduleBundleSkill{
				Name:  sk.name,
				Files: slices.Clone(sk.files),
			})
		}
		for _, sf := range assets.scripts {
			if !p.AutoAssets && !wantScripts[sf.absPath] {
				continue
			}
			ph := scriptPlaceholder(sf.relPath)
			reps = append(reps, pathReplacement{old: sf.absPath, new: ph})
			for _, alias := range sf.rawAliases {
				reps = append(reps, pathReplacement{old: alias, new: ph})
			}
			bundle.Scripts = append(bundle.Scripts, ScheduleBundleFile{
				Path:       sf.relPath,
				Content:    sf.content,
				Executable: sf.executable,
			})
		}
	}
	if baseDir := d.scheduleBaseDir(sc); baseDir != "" && filepath.Clean(baseDir) != string(filepath.Separator) {
		reps = append(reps, pathReplacement{old: baseDir, new: schedPlaceholderWorkspace})
	}
	// 长路径优先替换，避免工作区前缀误拆技能/脚本路径
	sort.Slice(reps, func(i, j int) bool { return len(reps[i].old) > len(reps[j].old) })

	if len(reps) > 0 {
		bundle.Schedule.PrecheckCmd = applyPathReplacements(bundle.Schedule.PrecheckCmd, reps)
		bundle.Schedule.Prompt = applyPathReplacements(bundle.Schedule.Prompt, reps)
		if bundle.Role != nil {
			bundle.Role.Soul = applyPathReplacements(bundle.Role.Soul, reps)
		}
		if bundle.Memory != "" {
			bundle.Memory = applyPathReplacements(bundle.Memory, reps)
		}
		for i := range bundle.Skills {
			for j := range bundle.Skills[i].Files {
				bundle.Skills[i].Files[j].Content = applyPathReplacements(bundle.Skills[i].Files[j].Content, reps)
			}
		}
		for i := range bundle.Scripts {
			bundle.Scripts[i].Content = applyPathReplacements(bundle.Scripts[i].Content, reps)
		}
	}

	// 在占位符重写完成后再扫描残留的本机绝对路径，避免对已打包资产误报
	scanTexts := []string{bundle.Schedule.PrecheckCmd, bundle.Schedule.Prompt, bundle.Memory}
	if bundle.Role != nil {
		scanTexts = append(scanTexts, bundle.Role.Soul)
	}
	for _, sk := range bundle.Skills {
		for _, f := range sk.filesForScan() {
			scanTexts = append(scanTexts, f)
		}
	}
	for _, sf := range bundle.Scripts {
		scanTexts = append(scanTexts, sf.Content)
	}
	detected := detectLocalPaths(scanTexts...)
	hints := &ScheduleBundleHints{
		ProjectName:        info.ProjectName,
		WorkspaceName:      info.WorkspaceName,
		HasLarkNotify:      strings.TrimSpace(sc.NotifyLarkBot) != "" && strings.TrimSpace(sc.NotifyLarkChat) != "",
		HadTrustedScripts:  hadTrustedScripts,
		DetectedLocalPaths: detected,
	}
	if hints.ProjectName != "" || hints.WorkspaceName != "" || hints.HasLarkNotify || hints.HadTrustedScripts || len(hints.DetectedLocalPaths) > 0 {
		bundle.Hints = hints
	}
	return bundle, nil
}

func (sk ScheduleBundleSkill) filesForScan() []string {
	out := make([]string, 0, len(sk.Files))
	for _, f := range sk.Files {
		out = append(out, f.Content)
	}
	return out
}

type preparedImportRole struct {
	bot  store.Bot
	soul string
}

// prepareImportRole 在写入数据库前完成角色全部安全与字段校验：
// 外部导入包中的 permission=skip 强制降级为 ask（与仓库角色导入一致），并复用与 bot.save 同等的白名单/路径/长度约束。
func prepareImportRole(br ScheduleBundleRole) (preparedImportRole, []string, error) {
	var warnings []string
	name := strings.TrimSpace(br.Name)
	if name == "" {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "imported role name required")
	}
	if utf8.RuneCountInString(name) > maxRoleNameRunes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role name is too long")
	}
	desc := strings.TrimSpace(br.Description)
	if len(desc) > maxRoleDescBytes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role description is too long")
	}
	ag := strings.ToLower(strings.TrimSpace(br.Agent))
	if ag != "" {
		ag = agent.NormalizeName(ag)
		if !slices.Contains(agent.Known, ag) || !agent.CanJoinDiscussion(ag) {
			ag = ""
		}
	}
	model := strings.TrimSpace(br.Model)
	effort := strings.ToLower(strings.TrimSpace(br.Effort))
	if ag == "" {
		model, effort = "", ""
	}
	if len(model) > maxRoleModelBytes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role model is too long")
	}
	if len(effort) > maxRoleEffortBytes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role effort is too long")
	}

	perm := strings.ToLower(strings.TrimSpace(br.Permission))
	switch perm {
	case store.BotPermReadOnly:
	case store.BotPermSkip:
		// 外部分享包不受信任：禁止静默授予免审批 skip 权限，导入时降级为需审批 ask
		perm = store.BotPermAsk
		warnings = append(warnings, fmt.Sprintf("imported role %q had skip permission; downgraded to ask for safety", name))
	default:
		perm = store.BotPermAsk
	}
	if perm == store.BotPermReadOnly && ag != "" && !agent.SupportsHardReadOnly(ag) {
		perm = store.BotPermAsk
		warnings = append(warnings, fmt.Sprintf("%s does not support strict read-only mode; adjusted role permission to ask", ag))
	}

	hosts := cleanStringSlice(br.ReadOnlyHosts)
	if err := lark.ValidateBotPolicy(hosts, nil); err != nil {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	var mcpServers []string
	if len(br.AllowedMCPServers) > 0 {
		cleaned, ok := agent.CleanMCPServerNames(br.AllowedMCPServers)
		if !ok {
			return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid allowedMcpServers entry (use exact MCP server name without wildcards)")
		}
		mcpServers = cleaned
	}
	var writePaths []string
	if perm != store.BotPermReadOnly {
		writePaths = cleanStringSlice(br.WritePaths)
		if len(writePaths) > maxRoleWritePaths {
			return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role has too many write paths")
		}
		for _, wp := range writePaths {
			if !validRoleWritePath(wp) {
				return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid role write path %q", wp)
			}
		}
	}

	color := br.Color
	if color < 0 || color >= store.BotColorCount {
		color = 0
	}
	soul := normalizeRoleText(br.Soul)
	if len(soul) > maxRoleSoulBytes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role SOUL.md is too long")
	}

	return preparedImportRole{
		bot: store.Bot{
			Name:              name,
			Description:       desc,
			Agent:             ag,
			Model:             model,
			Effort:            effort,
			Permission:        perm,
			Color:             color,
			ReadOnlyHosts:     hosts,
			WritePaths:        writePaths,
			AllowedMCPServers: mcpServers,
		},
		soul: soul,
	}, warnings, nil
}

// validateImportAssets 在写库与落盘前严格校验随包技能与脚本的文件名、相对路径、数量、体积与 UTF-8 合法性。
func validateImportAssets(skills []ScheduleBundleSkill, scripts []ScheduleBundleFile) ([]ScheduleBundleSkill, []ScheduleBundleFile, error) {
	if len(skills) > maxScheduleBundleSkills {
		return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "too many bundled skills")
	}
	if len(scripts) > maxScheduleBundleScripts {
		return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "too many bundled scripts")
	}

	cleanSkills := make([]ScheduleBundleSkill, 0, len(skills))
	seenSkill := map[string]bool{}
	for _, sk := range skills {
		name := strings.TrimSpace(sk.Name)
		if !isValidSkillDirName(name) || seenSkill[name] {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled skill name %q", sk.Name)
		}
		seenSkill[name] = true
		if len(sk.Files) == 0 || len(sk.Files) > maxScheduleSkillFiles {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled skill files for %q", name)
		}
		seenFile := map[string]bool{}
		hasSkillMD := false
		files := make([]ScheduleBundleFile, 0, len(sk.Files))
		for _, f := range sk.Files {
			rel, ok := cleanBundleRelPath(f.Path)
			if !ok || seenFile[rel] {
				return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset path %q", f.Path)
			}
			if len(f.Content) > maxScheduleAssetFileBytes || strings.ContainsRune(f.Content, 0) || !utf8.ValidString(f.Content) {
				return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset content for %q", rel)
			}
			seenFile[rel] = true
			if rel == "SKILL.md" {
				hasSkillMD = true
			}
			files = append(files, ScheduleBundleFile{Path: rel, Content: f.Content, Executable: f.Executable})
		}
		if !hasSkillMD {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "bundled skill %q missing SKILL.md", name)
		}
		cleanSkills = append(cleanSkills, ScheduleBundleSkill{Name: name, Files: files})
	}

	cleanScripts := make([]ScheduleBundleFile, 0, len(scripts))
	seenScript := map[string]bool{}
	for _, f := range scripts {
		rel, ok := cleanBundleRelPath(f.Path)
		if !ok || seenScript[rel] {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset path %q", f.Path)
		}
		if len(f.Content) > maxScheduleAssetFileBytes || strings.ContainsRune(f.Content, 0) || !utf8.ValidString(f.Content) {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset content for %q", rel)
		}
		seenScript[rel] = true
		cleanScripts = append(cleanScripts, ScheduleBundleFile{Path: rel, Content: f.Content, Executable: f.Executable})
	}
	return cleanSkills, cleanScripts, nil
}

// findExistingLocalSkill 按工作区与常见用户技能目录查找本机已安装的同名技能（存在普通 SKILL.md）。
func findExistingLocalSkill(skillName, wsPath, projPath string) string {
	userHome, _ := os.UserHomeDir()
	var dirs []string
	if wsPath != "" {
		dirs = append(dirs, filepath.Join(wsPath, ".agents", "skills", skillName))
	}
	if projPath != "" && projPath != wsPath {
		dirs = append(dirs, filepath.Join(projPath, ".agents", "skills", skillName))
	}
	if userHome != "" {
		dirs = append(dirs,
			filepath.Join(userHome, ".agents", "skills", skillName),
			filepath.Join(userHome, ".claude", "skills", skillName),
			filepath.Join(userHome, ".gemini", "config", "skills", skillName),
		)
	}
	for _, dir := range dirs {
		if fi, err := os.Lstat(filepath.Join(dir, "SKILL.md")); err == nil && fi.Mode().IsRegular() && fi.Mode()&os.ModeSymlink == 0 {
			return dir
		}
	}
	return ""
}

func writeAssetFileSafe(rootDir, relPath, content string, executable bool) (string, error) {
	full := filepath.Join(rootDir, filepath.FromSlash(relPath))
	if !strings.HasPrefix(full, rootDir+string(filepath.Separator)) {
		return "", rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset path %q", relPath)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return "", err
	}
	if fi, err := os.Lstat(full); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", rpc.Errorf(rpc.CodeConflict, "refusing to overwrite symlink asset")
	}
	mode := fs.FileMode(0o600)
	if executable {
		mode = 0o700
	}
	if err := os.WriteFile(full, []byte(content), mode); err != nil {
		return "", err
	}
	return full, nil
}

// scheduleImport 导入他人分享的自包含定时任务配置包：
// 可自动复用或新建绑定机器人并写入 SOUL.md，可选将随包脚本与技能落盘到任务专属目录并自动还原路径占位符，默认暂停状态避免自动执行外部脚本。
func (d *Daemon) scheduleImport(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleImportParams](raw)
	if err != nil {
		return nil, err
	}
	bundle, err := unmarshalScheduleBundle(p.Bundle)
	if err != nil {
		return nil, err
	}
	if bundle.Schema != scheduleBundleSchema || bundle.Version != scheduleBundleVersion {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported schedule bundle version")
	}

	roleMode := strings.ToLower(strings.TrimSpace(p.RoleMode))
	if roleMode == "" {
		roleMode = "reuse"
	}
	if roleMode != "reuse" && roleMode != "create" && roleMode != "none" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported roleMode %q (reuse, create, none)", p.RoleMode)
	}

	skillMode := strings.ToLower(strings.TrimSpace(p.SkillMode))
	if skillMode == "" {
		skillMode = "bundle"
	}
	if skillMode != "bundle" && skillMode != "reuse" && skillMode != "none" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported skillMode %q (bundle, reuse, none)", p.SkillMode)
	}
	importScripts := true
	if p.ImportScripts != nil {
		importScripts = *p.ImportScripts
	}

	cleanSkills, cleanScripts, err := validateImportAssets(bundle.Skills, bundle.Scripts)
	if err != nil {
		return nil, err
	}

	spec := bundle.Schedule
	if name := strings.TrimSpace(p.Name); name != "" {
		spec.Name = name
	}
	spec.Name = strings.TrimSpace(spec.Name)
	spec.Prompt = strings.TrimSpace(spec.Prompt)
	spec.PrecheckCmd = strings.TrimSpace(spec.PrecheckCmd)
	spec.Expr = cronx.NormalizePreset(spec.Expr)
	spec.Timezone = strings.TrimSpace(spec.Timezone)
	spec.Agent = normalizeScheduleAgent(spec.Agent)
	if spec.Name == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule name required")
	}
	if len(spec.Name) > maxScheduleNameBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule name is too long")
	}
	if spec.Prompt == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule prompt required")
	}
	if len(spec.Prompt) > maxSchedulePromptBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule prompt is too long")
	}
	if len(spec.PrecheckCmd) > maxSchedulePrecheckBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "precheck command is too long")
	}

	var proj store.Project
	var wsID string
	var refWS store.Workspace
	if wsSel := strings.TrimSpace(p.Workspace); wsSel != "" {
		w, werr := d.workspace(wsSel)
		if werr != nil {
			return nil, werr
		}
		wsID = w.ID
		refWS = w
		proj, err = d.store.FindProject(w.ProjectID)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "project not found")
		}
	} else if projSel := strings.TrimSpace(p.Project); projSel != "" {
		proj, err = d.store.FindProject(projSel)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "project not found")
		}
	} else {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "project or workspace required")
	}

	now, nextSlot, err := d.validateScheduleCronNext(spec.Expr, spec.Timezone)
	if err != nil {
		return nil, err
	}

	willWriteAssets := (len(cleanSkills) > 0 && skillMode != "none") || (len(cleanScripts) > 0 && importScripts)
	// 托管终端禁止通过 schedule.import 植入 shell / precheck / 随包可执行资产 / 立即启用或 skip 提权配置
	if spec.Agent == store.ScheduleAgentShell || spec.PrecheckCmd != "" || p.Enabled || willWriteAssets {
		if err := d.deskRejectTerminalPeer(ctx, "schedule.import"); err != nil {
			return nil, err
		}
	}

	// 预先分配新 schedule ID，以便在落库前一次性算出资产落盘路径与占位符还原结果
	newSchedID := store.NewID("sc_")
	schedDir := filepath.Join(d.cfg.Home, "schedules", newSchedID)
	skillsRoot := filepath.Join(schedDir, "skills")
	scriptsRoot := filepath.Join(schedDir, "scripts")
	targetBaseDir := cmp.Or(refWS.Path, proj.Path)

	var warnings []string
	var restoreReps []pathReplacement
	if targetBaseDir != "" {
		restoreReps = append(restoreReps, pathReplacement{old: schedPlaceholderWorkspace, new: targetBaseDir})
	}

	type skillInstallPlan struct {
		skill   ScheduleBundleSkill
		destDir string
		reused  bool
	}
	var skillPlans []skillInstallPlan
	if len(cleanSkills) > 0 {
		switch skillMode {
		case "none":
			warnings = append(warnings, fmt.Sprintf("skipped %d bundled skill(s); configure local skill paths manually before enabling", len(cleanSkills)))
		case "reuse":
			for _, sk := range cleanSkills {
				if localDir := findExistingLocalSkill(sk.Name, refWS.Path, proj.Path); localDir != "" {
					restoreReps = append(restoreReps, pathReplacement{old: skillPlaceholder(sk.Name), new: localDir})
					skillPlans = append(skillPlans, skillInstallPlan{skill: sk, destDir: localDir, reused: true})
				} else {
					dest := filepath.Join(skillsRoot, sk.Name)
					restoreReps = append(restoreReps, pathReplacement{old: skillPlaceholder(sk.Name), new: dest})
					skillPlans = append(skillPlans, skillInstallPlan{skill: sk, destDir: dest, reused: false})
				}
			}
		case "bundle":
			for _, sk := range cleanSkills {
				dest := filepath.Join(skillsRoot, sk.Name)
				restoreReps = append(restoreReps, pathReplacement{old: skillPlaceholder(sk.Name), new: dest})
				skillPlans = append(skillPlans, skillInstallPlan{skill: sk, destDir: dest, reused: false})
			}
		}
	}

	if len(cleanScripts) > 0 {
		if !importScripts {
			warnings = append(warnings, fmt.Sprintf("skipped %d bundled script(s); update script paths manually before enabling", len(cleanScripts)))
		} else {
			for _, sf := range cleanScripts {
				dest := filepath.Join(scriptsRoot, filepath.FromSlash(sf.Path))
				restoreReps = append(restoreReps, pathReplacement{old: scriptPlaceholder(sf.Path), new: dest})
			}
		}
	}

	// 将占位符还原到 spec 与 role.soul 后再做长度与角色校验，避免展开后超长漏检
	spec.PrecheckCmd = applyPathReplacements(spec.PrecheckCmd, restoreReps)
	spec.Prompt = applyPathReplacements(spec.Prompt, restoreReps)
	if len(spec.Prompt) > maxSchedulePromptBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule prompt is too long")
	}
	if len(spec.PrecheckCmd) > maxSchedulePrecheckBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "precheck command is too long")
	}

	var existingRole *store.Bot
	var prepRole *preparedImportRole
	var resolvedAgent = spec.Agent
	var perm = strings.ToLower(strings.TrimSpace(spec.Permission))
	var modelName = strings.TrimSpace(spec.Model)
	var effort = strings.TrimSpace(spec.Effort)
	var fast = spec.Fast

	if bundle.Role != nil && spec.Agent != store.ScheduleAgentShell {
		roleCopy := *bundle.Role
		roleCopy.Soul = applyPathReplacements(roleCopy.Soul, restoreReps)
		switch roleMode {
		case "reuse":
			if baseName := strings.TrimSpace(roleCopy.Name); baseName != "" {
				if existing, rerr := d.store.FindBot(baseName); rerr == nil {
					existingRole = &existing
				}
			}
			if existingRole == nil {
				pr, rw, rerr := prepareImportRole(roleCopy)
				if rerr != nil {
					return nil, rerr
				}
				prepRole = &pr
				warnings = append(warnings, rw...)
			}
		case "create":
			pr, rw, rerr := prepareImportRole(roleCopy)
			if rerr != nil {
				return nil, rerr
			}
			prepRole = &pr
			warnings = append(warnings, rw...)
		}
	}

	// 预先推算最终 agent 与 permission，确保全部合法后再落库与写盘
	if existingRole != nil {
		if existingRole.Permission == store.BotPermSkip {
			if err := d.deskRejectTerminalPeer(ctx, "schedule.import (permission=skip)"); err != nil {
				return nil, err
			}
		}
		perm = cmp.Or(existingRole.Permission, store.BotPermAsk)
		modelName = existingRole.Model
		effort = existingRole.Effort
		if ag := agent.NormalizeName(existingRole.Agent); ag != "" {
			resolvedAgent = ag
		} else if resolvedAgent == "" || resolvedAgent == store.ScheduleAgentShell {
			picked, perr := d.pickDefaultMemberAgentFor(perm)
			if perr != nil {
				return nil, perr
			}
			resolvedAgent = picked
		}
	} else if prepRole != nil {
		perm = prepRole.bot.Permission
		modelName = prepRole.bot.Model
		effort = prepRole.bot.Effort
		if prepRole.bot.Agent != "" {
			resolvedAgent = prepRole.bot.Agent
		} else if resolvedAgent == "" || resolvedAgent == store.ScheduleAgentShell {
			picked, perr := d.pickDefaultMemberAgentFor(perm)
			if perr != nil {
				return nil, perr
			}
			resolvedAgent = picked
		}
	} else if resolvedAgent != store.ScheduleAgentShell {
		if perm == store.SchedulePermSkip {
			perm = store.SchedulePermAsk
			warnings = append(warnings, "imported schedule had skip permission; downgraded to ask for safety")
		}
		perm = normalizePerm(perm)
	}

	if !isValidScheduleAgent(resolvedAgent) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "agent required (%s)", allowedScheduleAgents())
	}
	isShell := resolvedAgent == store.ScheduleAgentShell
	if !isShell {
		if perm == store.SchedulePermReadOnly && !agent.SupportsHardReadOnly(resolvedAgent) {
			perm = store.SchedulePermAsk
			warnings = append(warnings, fmt.Sprintf("%s does not support strict read-only mode; adjusted permission to ask", resolvedAgent))
		}
	} else {
		perm = ""
		modelName, effort, fast = "", "", nil
	}

	wsMode := normalizeWSMode(spec.WorkspaceMode)
	if wsMode == store.ScheduleWSNewPerRun && proj.Kind != "git" && len(refWS.Repos) == 0 {
		wsMode = store.ScheduleWSExisting
		warnings = append(warnings, fmt.Sprintf("project %s is not a git repository; adjusted workspace mode to existing", proj.Name))
	}
	sessMode, err := parseSessionMode(spec.SessionMode)
	if err != nil {
		sessMode = store.ScheduleSessionNew
	}
	if isShell || wsMode != store.ScheduleWSExisting {
		sessMode = store.ScheduleSessionNew
	}

	baseBranch := strings.TrimSpace(spec.BaseBranch)
	if baseBranch != "" && proj.Kind == "git" && !gitRefExists(proj.Path, baseBranch) {
		warnings = append(warnings, fmt.Sprintf("base branch %q was not found in %s; cleared to use default branch", baseBranch, proj.Name))
		baseBranch = ""
	}

	// 落盘随包技能与脚本（失败立即清理 schedDir 并中断，绝不留脏状态）
	var installedSkills, reusedSkills, installedScripts []string
	cleanupSchedDir := func() {
		_ = os.RemoveAll(schedDir)
	}
	for _, plan := range skillPlans {
		if plan.reused {
			reusedSkills = append(reusedSkills, plan.skill.Name)
			continue
		}
		for _, f := range plan.skill.Files {
			body := applyPathReplacements(f.Content, restoreReps)
			if _, werr := writeAssetFileSafe(plan.destDir, f.Path, body, f.Executable); werr != nil {
				cleanupSchedDir()
				return nil, rpc.Errorf(rpc.CodeInternal, "install bundled skill %q: %v", plan.skill.Name, werr)
			}
		}
		installedSkills = append(installedSkills, plan.skill.Name)
	}
	if importScripts {
		for _, sf := range cleanScripts {
			body := applyPathReplacements(sf.Content, restoreReps)
			full, werr := writeAssetFileSafe(scriptsRoot, sf.Path, body, sf.Executable)
			if werr != nil {
				cleanupSchedDir()
				return nil, rpc.Errorf(rpc.CodeInternal, "install bundled script %q: %v", sf.Path, werr)
			}
			installedScripts = append(installedScripts, full)
		}
	}

	var roleID, roleAction, roleName string
	if bundle.Role != nil && !isShell {
		switch {
		case roleMode == "none":
			roleAction = "skipped"
			roleName = bundle.Role.Name
		case existingRole != nil:
			roleID = existingRole.ID
			roleAction = "reused"
			roleName = existingRole.Name
		case prepRole != nil:
			saved, rerr := d.createPreparedImportRole(*prepRole)
			if rerr != nil {
				cleanupSchedDir()
				return nil, rerr
			}
			roleID = saved.ID
			roleAction = "created"
			roleName = saved.Name
		}
	}

	useMem := !isShell && spec.UseMemory
	notifyMob := !isShell && spec.NotifyMobile
	var nextPtr *time.Time
	if p.Enabled {
		nextPtr = &nextSlot
	}

	sc := store.Schedule{
		ID:            newSchedID,
		Name:          spec.Name,
		Enabled:       p.Enabled,
		Expr:          spec.Expr,
		Timezone:      spec.Timezone,
		GraceMinutes:  max(0, min(24*60, spec.GraceMinutes)),
		OverlapPolicy: normalizeOverlap(spec.OverlapPolicy),
		PrecheckCmd:   spec.PrecheckCmd,
		PrecheckSec:   normalizePrecheckSec(spec.PrecheckSec),
		ProjectID:     proj.ID,
		WorkspaceID:   wsID,
		WorkspaceMode: wsMode,
		SessionMode:   sessMode,
		BaseBranch:    baseBranch,
		KeepWorktrees: normalizeKeepWorktrees(spec.KeepWorktrees),
		Agent:         resolvedAgent,
		BotID:         roleID,
		Model:         modelName,
		Effort:        effort,
		Fast:          fast,
		Permission:    perm,
		Prompt:        spec.Prompt,
		TimeoutSec:    normalizeTimeoutSec(spec.TimeoutSec),
		UseMemory:     useMem,
		NotifyDesktop: spec.NotifyDesktop,
		NotifyMobile:  notifyMob,
		NextRunAt:     nextPtr,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := d.store.AddSchedule(sc); err != nil {
		cleanupSchedDir()
		if roleAction == "created" && roleID != "" {
			_ = d.store.DeleteBot(roleID)
			d.deleteRoleFiles(roleID)
			d.syncRolePolicies()
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "save schedule: %v", err)
	}
	if useMem && strings.TrimSpace(bundle.Memory) != "" {
		mem := applyPathReplacements(bundle.Memory, restoreReps)
		if len(mem) > schedMaxMemoryWrite {
			mem = trimUTF8Bytes(mem, schedMaxMemoryWrite)
			warnings = append(warnings, "imported memory.md exceeded the size limit and was truncated")
		}
		if merr := d.writeScheduleMemoryAtomic(sc.ID, mem); merr != nil {
			warnings = append(warnings, "failed to write imported memory.md")
		}
	}

	// 只扫描还原后仍残留在未打包路径中的源机绝对路径（排除本机刚生成的 schedDir 与 targetBaseDir）
	var soulForScan string
	if prepRole != nil {
		soulForScan = prepRole.soul
	} else if bundle.Role != nil {
		soulForScan = applyPathReplacements(bundle.Role.Soul, restoreReps)
	}
	var residualPaths []string
	for _, p := range detectLocalPaths(sc.PrecheckCmd, sc.Prompt, soulForScan) {
		if strings.HasPrefix(p, schedDir) || (targetBaseDir != "" && strings.HasPrefix(p, targetBaseDir)) {
			continue
		}
		matchedReusedSkill := false
		for _, plan := range skillPlans {
			if plan.reused && plan.destDir != "" && strings.HasPrefix(p, plan.destDir) {
				matchedReusedSkill = true
				break
			}
		}
		if matchedReusedSkill {
			continue
		}
		residualPaths = append(residualPaths, p)
	}
	if len(residualPaths) > 0 {
		warnings = append(warnings, fmt.Sprintf("detected %d source-machine path(s) (e.g. %s); update them to local paths before enabling", len(residualPaths), residualPaths[0]))
	}
	if bundle.Hints != nil && bundle.Hints.HasLarkNotify {
		warnings = append(warnings, "original schedule had Feishu notification configured; re-select a local target if needed")
	}
	if bundle.Hints != nil && bundle.Hints.HadTrustedScripts {
		warnings = append(warnings, "trusted script allowlist from the source role was not imported for safety")
	}

	d.taskNotify()
	d.emitEvent("schedule", "updated", sc.ID, 0)
	d.schedKick()
	return scheduleImportResult{
		Schedule:         d.buildScheduleInfo(sc, nil, nil, nil, nil),
		RoleAction:       roleAction,
		RoleName:         roleName,
		InstalledSkills:  installedSkills,
		ReusedSkills:     reusedSkills,
		InstalledScripts: installedScripts,
		Warnings:         warnings,
	}, nil
}

func (d *Daemon) createPreparedImportRole(pr preparedImportRole) (store.Bot, error) {
	baseName := pr.bot.Name
	candidateName := baseName
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 {
			candidateName = fmt.Sprintf("%s (%d)", baseName, attempt+1)
		}
		b := pr.bot
		b.Name = candidateName
		saved, err := d.store.SaveBot(b)
		if errors.Is(err, store.ErrBotNameTaken) {
			continue
		}
		if err != nil {
			return store.Bot{}, rpc.Errorf(rpc.CodeInternal, "import role: %v", err)
		}
		if pr.soul != "" {
			if _, _, serr := d.writeRoleSoul(saved.ID, pr.soul); serr != nil {
				_ = d.store.DeleteBot(saved.ID)
				d.deleteRoleFiles(saved.ID)
				return store.Bot{}, rpc.Errorf(rpc.CodeInternal, "save imported role SOUL.md: %v", serr)
			}
		}
		d.syncRolePolicies()
		return saved, nil
	}
	return store.Bot{}, rpc.Errorf(rpc.CodeConflict, "role %q already exists", baseName)
}

func gitRefExists(repoDir, ref string) bool {
	if strings.TrimSpace(repoDir) == "" || strings.TrimSpace(ref) == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return cmd.Run() == nil
}
