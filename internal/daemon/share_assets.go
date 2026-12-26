package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/rpc"
)

const (
	maxShareBundleBytes    = 2 << 20   // 分享包整包 JSON/Markdown 上限 2 MiB
	maxShareAssetFileBytes = 256 << 10 // 单个脚本或技能文件上限 256 KiB
	maxShareBundleSkills   = 16
	maxShareSkillFiles     = 32
	maxShareBundleScripts  = 64
	maxDetectedLocalPaths  = 10

	sharePlaceholderWorkspace = "{{POSSE_WORKSPACE}}"
)

// ShareBundleSkill 保存随分享包附带的单个技能目录及其纯文本文件列表（必须包含 SKILL.md）。
type ShareBundleSkill struct {
	Name  string            `json:"name"`
	Files []ShareBundleFile `json:"files"`
}

func (sk ShareBundleSkill) filesForScan() []string {
	out := make([]string, 0, len(sk.Files))
	for _, f := range sk.Files {
		out = append(out, f.Content)
	}
	return out
}

// ShareBundleFile 保存随分享包附带的单个脚本文本或技能内文件。
type ShareBundleFile struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	Executable bool   `json:"executable,omitempty"`
}

type shareAssetCandidate struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // skill | script
	Label      string `json:"label"`
	SourcePath string `json:"sourcePath"`
	FileCount  int    `json:"fileCount"`
	Bytes      int    `json:"bytes"`
	Selected   bool   `json:"selected"`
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

// workspacePathReplacements 生成工作区绝对路径及其 ~/、$HOME/ 别名到占位符的替换规则。
func workspacePathReplacements(baseDir string) []pathReplacement {
	clean := filepath.Clean(strings.TrimSpace(baseDir))
	if clean == "" || clean == "." || clean == string(filepath.Separator) {
		return nil
	}
	reps := []pathReplacement{{old: clean, new: sharePlaceholderWorkspace}}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cleanHome := filepath.Clean(home)
		if rel, rerr := filepath.Rel(cleanHome, clean); rerr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			slashRel := filepath.ToSlash(rel)
			reps = append(reps,
				pathReplacement{old: "~/" + slashRel, new: sharePlaceholderWorkspace},
				pathReplacement{old: "$HOME/" + slashRel, new: sharePlaceholderWorkspace},
			)
		}
	}
	return reps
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
	files      []ShareBundleFile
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
			// 跳过明显非文件系统路径的短片段（如 /dev/null）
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
	if agent.IsSensitiveReadPathInDir(skillDir, "", agent.ScratchRoots{}) {
		return discoveredSkill{}, false
	}
	var files []ShareBundleFile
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
		if isSensitiveAssetFileName(name) || agent.IsSensitiveReadPathInDir(p, skillDir, agent.ScratchRoots{}) {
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
		data, mode, ok := readSafeTextAssetFile(p, maxShareAssetFileBytes)
		if !ok {
			return nil
		}
		if len(files) >= maxShareSkillFiles {
			return fs.SkipAll
		}
		if cleaned == "SKILL.md" {
			hasSkillMD = true
		}
		files = append(files, ShareBundleFile{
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

// discoverTextAssets 从一组主文本中发现引用的本地技能目录与文本脚本，并对敏感凭据路径强制拦截。
func discoverTextAssets(baseDir string, primaryTexts ...string) discoveredAssets {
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
			// 统一接入 agent.IsSensitiveReadPathInDir，阻止读取 ~/.codex/auth.json、~/.posse/lark-bots.json 等高敏凭据
			if agent.IsSensitiveReadPathInDir(abs, baseDir, agent.ScratchRoots{}) {
				if recordUnbundled && localAbsPathRe.MatchString(raw) {
					addUnbundled(raw)
				}
				continue
			}
			if skillDir, skillName, isSkill := findSkillRootForPath(abs); isSkill {
				if existing, ok := skillByDir[skillDir]; ok {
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
				if len(skillByDir) >= maxShareBundleSkills {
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
			data, mode, ok := readSafeTextAssetFile(abs, maxShareAssetFileBytes)
			if !ok || !isBundleableScriptFile(abs, data, mode) {
				if recordUnbundled && localAbsPathRe.MatchString(raw) {
					addUnbundled(raw)
				}
				continue
			}
			if len(scriptByAbs) >= maxShareBundleScripts {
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

	// 第一轮：扫描主文本
	scanRefs(extractRawAssetRefs(primaryTexts...), true)

	// 第二轮：扫描已发现技能的 SKILL.md 内部进一步引用的外部脚本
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

// validateImportAssets 在写库与落盘前严格校验随包技能与脚本的文件名、相对路径、数量、体积与 UTF-8 合法性。
func validateImportAssets(skills []ShareBundleSkill, scripts []ShareBundleFile) ([]ShareBundleSkill, []ShareBundleFile, error) {
	if len(skills) > maxShareBundleSkills {
		return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "too many bundled skills")
	}
	if len(scripts) > maxShareBundleScripts {
		return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "too many bundled scripts")
	}

	cleanSkills := make([]ShareBundleSkill, 0, len(skills))
	seenSkill := map[string]bool{}
	for _, sk := range skills {
		name := strings.TrimSpace(sk.Name)
		if !isValidSkillDirName(name) || seenSkill[name] {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled skill name %q", sk.Name)
		}
		seenSkill[name] = true
		if len(sk.Files) == 0 || len(sk.Files) > maxShareSkillFiles {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled skill files for %q", name)
		}
		seenFile := map[string]bool{}
		hasSkillMD := false
		files := make([]ShareBundleFile, 0, len(sk.Files))
		for _, f := range sk.Files {
			rel, ok := cleanBundleRelPath(f.Path)
			if !ok || seenFile[rel] {
				return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset path %q", f.Path)
			}
			if len(f.Content) > maxShareAssetFileBytes || strings.ContainsRune(f.Content, 0) || !utf8.ValidString(f.Content) {
				return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset content for %q", rel)
			}
			seenFile[rel] = true
			if rel == "SKILL.md" {
				hasSkillMD = true
			}
			files = append(files, ShareBundleFile{Path: rel, Content: f.Content, Executable: f.Executable})
		}
		if !hasSkillMD {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "bundled skill %q missing SKILL.md", name)
		}
		cleanSkills = append(cleanSkills, ShareBundleSkill{Name: name, Files: files})
	}

	cleanScripts := make([]ShareBundleFile, 0, len(scripts))
	seenScript := map[string]bool{}
	for _, f := range scripts {
		rel, ok := cleanBundleRelPath(f.Path)
		if !ok || seenScript[rel] {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset path %q", f.Path)
		}
		if len(f.Content) > maxShareAssetFileBytes || strings.ContainsRune(f.Content, 0) || !utf8.ValidString(f.Content) {
			return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset content for %q", rel)
		}
		seenScript[rel] = true
		cleanScripts = append(cleanScripts, ShareBundleFile{Path: rel, Content: f.Content, Executable: f.Executable})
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
			filepath.Join(userHome, ".codex", "skills", skillName),
			filepath.Join(userHome, ".gemini", "config", "skills", skillName),
			filepath.Join(userHome, ".gemini", "antigravity-cli", "skills", skillName),
		)
	}
	for _, dir := range dirs {
		if fi, err := os.Lstat(filepath.Join(dir, "SKILL.md")); err == nil && fi.Mode().IsRegular() && fi.Mode()&os.ModeSymlink == 0 {
			return dir
		}
	}
	return ""
}

// evalAssetPathPrefix 解析路径中已存在前缀的真实路径（含符号链接，兼容 macOS /var -> /private/var）并拼回尚未创建的尾段。
func evalAssetPathPrefix(p string) (string, error) {
	probe := filepath.Clean(p)
	var tail []string
	for {
		realProbe, err := filepath.EvalSymlinks(probe)
		if err == nil {
			out := realProbe
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return out, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return filepath.Clean(p), nil
		}
		tail = append(tail, filepath.Base(probe))
		probe = parent
	}
}

// writeAssetFileSafe 将随包文本安全写入 rootDir 下的 relPath：
// 写盘前按真实父路径校验边界，创建目录后复核父目录，并以 O_NOFOLLOW 拒绝符号链接覆写。
func writeAssetFileSafe(rootDir, relPath, content string, executable bool) (string, error) {
	cleanRoot := filepath.Clean(rootDir)
	full := filepath.Join(cleanRoot, filepath.FromSlash(relPath))
	if !strings.HasPrefix(full, cleanRoot+string(filepath.Separator)) {
		return "", rpc.Errorf(rpc.CodeBadRequest, "invalid bundled asset path %q", relPath)
	}
	realRoot, err := evalAssetPathPrefix(cleanRoot)
	if err != nil {
		return "", err
	}
	realFull, err := evalAssetPathPrefix(full)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(realFull, realRoot+string(filepath.Separator)) {
		return "", rpc.Errorf(rpc.CodeBadRequest, "bundled asset path %q escapes target directory", relPath)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return "", err
	}
	realParent, err := evalAssetPathPrefix(filepath.Dir(full))
	if err != nil {
		return "", err
	}
	if realParent != realRoot && !strings.HasPrefix(realParent, realRoot+string(filepath.Separator)) {
		return "", rpc.Errorf(rpc.CodeConflict, "refusing to write through symlink directory")
	}
	if fi, err := os.Lstat(full); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", rpc.Errorf(rpc.CodeConflict, "refusing to overwrite symlink asset")
	}
	mode := fs.FileMode(0o600)
	if executable {
		mode = 0o700
	}
	if err := writeFileNoFollow(full, []byte(content), mode); err != nil {
		if strings.Contains(err.Error(), "symlink") {
			return "", rpc.Errorf(rpc.CodeConflict, "%v", err)
		}
		return "", err
	}
	return full, nil
}

// renameBotWithSuffix 生成同名冲突时的候选机器人名（"Name (2)" 等），先按上限截断基名防止超过 maxRoleNameRunes 锁死后续编辑。
func renameBotWithSuffix(baseName string, attempt int) string {
	baseName = trimRunes(strings.TrimSpace(baseName), maxRoleNameRunes)
	if attempt <= 0 {
		return baseName
	}
	suffix := fmt.Sprintf(" (%d)", attempt+1)
	keep := maxRoleNameRunes - utf8.RuneCountInString(suffix)
	if keep < 1 {
		keep = 1
	}
	return strings.TrimSpace(trimRunes(baseName, keep)) + suffix
}
