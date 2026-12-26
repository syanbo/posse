package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	maxRoleMemoryBytes         = 16 << 10 // 角色长期记忆单文件上限 16 KiB
	maxRoleMemoryInjectBytes   = 4000     // 注入提示词的记忆上限，避免挤占上下文
	maxRoleSoulBytes           = 16 << 10 // 角色 SOUL.md 单文件上限 16 KiB
	maxRoleSoulInjectBytes     = 4000     // 注入提示词的 SOUL.md 上限
	maxRoleReadOnlyAppendBytes = 1024     // 只读会话单次追加记忆上限，降低间接提示词注入面
)

// --- 角色双文件档案（$POSSE_HOME/roles/<id>/{SOUL.md, MEMORY.md}，兼容读取旧 role-memory/<id>.md）

type roleMemoryParams struct {
	ID      string `json:"id,omitempty"`
	Bot     string `json:"bot,omitempty"`
	Role    string `json:"role,omitempty"`
	Self    bool   `json:"self,omitempty"`
	Caller  string `json:"caller,omitempty"`
	Mode    string `json:"mode,omitempty"` // "" | "set" | "append"
	Content string `json:"content,omitempty"`
}

type roleMemoryResult struct {
	ID                string    `json:"id"`
	Content           string    `json:"content"`
	Bytes             int       `json:"bytes"`
	InjectLimitBytes  int       `json:"injectLimitBytes,omitempty"`
	InjectTruncated   bool      `json:"injectTruncated,omitempty"`
	Entries           int       `json:"entries,omitempty"`
	AnchoredEntries   int       `json:"anchoredEntries,omitempty"`
	UnanchoredEntries int       `json:"unanchoredEntries,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt,omitempty"`
}

var (
	reRoleNumberedBullet = regexp.MustCompile(`^\d+[.)]\s+\S`)
	reRoleExplicitRef    = regexp.MustCompile(`(?i)(?:\(\s*ref\s*:|\[\s*ref\s*:|\bref:\s*\S)`)
	reRoleFileRef        = regexp.MustCompile(`\b[\w./-]+\.(?:go|dart|ts|tsx|js|jsx|py|rs|c|h|cc|cpp|m|mm|swift|kt|java|rb|sh|zsh|sql|json|yaml|yml|toml|arb|md|html|css)(?::\d+(?:-\d+)?)?\b`)
	reRoleCommitWord     = regexp.MustCompile(`(?i)\bcommit\s+[0-9a-f]{7,40}\b`)
	reRoleHexToken       = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	reRoleTestSymbol     = regexp.MustCompile(`\bTest[A-Z][A-Za-z0-9_]*\b`)
	reRoleSessionKeyword = regexp.MustCompile(`(?i)\b(?:session|conv|task)\s*[:#]?\s*([a-z0-9_-]{6,}(?:#\d+)?)\b`)
	reRoleSessionIDToken = regexp.MustCompile(`(?i)(?:\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(?:#\d+)?\b|\bk_[0-9a-f]{6,}\b|\bpostmortems?[ /#-]*\d{3}\b)`)
)

// hasRoleMemoryProvenanceAnchor 判断单条角色记忆是否携带可回查的 L2 溯源锚点（文件路径、同时含数字与 a-f 的 Git SHA、单测名或会话/任务 ID）。
func hasRoleMemoryProvenanceAnchor(line string) bool {
	if reRoleExplicitRef.MatchString(line) || reRoleFileRef.MatchString(line) ||
		reRoleCommitWord.MatchString(line) || reRoleTestSymbol.MatchString(line) ||
		reRoleSessionIDToken.MatchString(line) {
		return true
	}
	for _, m := range reRoleSessionKeyword.FindAllStringSubmatch(line, -1) {
		if len(m) > 1 && hasIDIndicatorChar(m[1]) {
			return true
		}
	}
	for _, tok := range reRoleHexToken.FindAllString(line, -1) {
		hasDigit, hasHexAlpha := false, false
		for i := 0; i < len(tok); i++ {
			switch {
			case tok[i] >= '0' && tok[i] <= '9':
				hasDigit = true
			case tok[i] >= 'a' && tok[i] <= 'f':
				hasHexAlpha = true
			}
		}
		if hasDigit && hasHexAlpha {
			return true
		}
	}
	return false
}

func hasIDIndicatorChar(tok string) bool {
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '#' {
			return true
		}
	}
	return false
}

// AnalyzeRoleMemory 统计角色 MEMORY.md 中的条目总数与携带 L2 溯源锚点的条目数。
func AnalyzeRoleMemory(content string) (entries, anchored int) {
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		isBullet := strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") || reRoleNumberedBullet.MatchString(line)
		if !isBullet {
			continue
		}
		entries++
		if hasRoleMemoryProvenanceAnchor(line) {
			anchored++
		}
	}
	return entries, anchored
}

// trimRoleMemoryTailForInject 在超出提示词注入上限时优先保留末尾新追加的完整行，避免 append 的最新经验被头部截断静默丢弃。
func trimRoleMemoryTailForInject(content string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(content) <= maxBytes {
		return content
	}
	content = strings.TrimRight(content, "\r\n")
	if len(content) <= maxBytes {
		return content
	}
	lines := strings.Split(content, "\n")
	var kept []string
	used := 0
	for i := len(lines) - 1; i >= 0; i-- {
		need := len(lines[i])
		if len(kept) > 0 {
			need++ // '\n'
		}
		if used+need > maxBytes {
			break
		}
		kept = append(kept, lines[i])
		used += need
	}
	if len(kept) == 0 {
		last := lines[len(lines)-1]
		if len(last) <= maxBytes {
			return last
		}
		cut := len(last) - maxBytes
		for cut < len(last) && !utf8.RuneStart(last[cut]) {
			cut++
		}
		return last[cut:]
	}
	for l, r := 0, len(kept)-1; l < r; l, r = l+1, r-1 {
		kept[l], kept[r] = kept[r], kept[l]
	}
	return strings.Join(kept, "\n")
}

func newRoleMemoryResult(id, content string, updatedAt time.Time, isMemory bool) roleMemoryResult {
	limit := maxRoleSoulInjectBytes
	if isMemory {
		limit = maxRoleMemoryInjectBytes
	}
	res := roleMemoryResult{
		ID:               id,
		Content:          content,
		Bytes:            len(content),
		InjectLimitBytes: limit,
		InjectTruncated:  len(content) > limit,
		UpdatedAt:        updatedAt,
	}
	if isMemory && content != "" {
		entries, anchored := AnalyzeRoleMemory(content)
		res.Entries = entries
		res.AnchoredEntries = anchored
		res.UnanchoredEntries = entries - anchored
	}
	return res
}

func validRoleMemoryID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func (d *Daemon) roleDirPath(botID string) (string, bool) {
	if d.cfg.Home == "" || !validRoleMemoryID(botID) {
		return "", false
	}
	return filepath.Join(d.cfg.Home, "bots", botID), true
}

func (d *Daemon) legacyRoleDirPath(botID string) (string, bool) {
	if d.cfg.Home == "" || !validRoleMemoryID(botID) {
		return "", false
	}
	return filepath.Join(d.cfg.Home, "roles", botID), true
}

// migrateLegacyBotFiles 启动时将旧版 $POSSE_HOME/roles/<id>/ 平滑迁移至 $POSSE_HOME/bots/<id>/，并清理空旧目录。
func (d *Daemon) migrateLegacyBotFiles() {
	if strings.TrimSpace(d.cfg.Home) == "" {
		return
	}
	legacyMem := filepath.Join(d.cfg.Home, "role-memory")
	if memEntries, err := os.ReadDir(legacyMem); err == nil && len(memEntries) == 0 {
		_ = os.Remove(legacyMem)
	}
	legacyRoot := filepath.Join(d.cfg.Home, "roles")
	entries, err := os.ReadDir(legacyRoot)
	if err != nil {
		return
	}
	if len(entries) == 0 {
		_ = os.Remove(legacyRoot)
		return
	}
	newRoot := filepath.Join(d.cfg.Home, "bots")
	if err := os.MkdirAll(newRoot, 0o700); err != nil {
		return
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	for _, e := range entries {
		if !e.IsDir() || !validRoleMemoryID(e.Name()) {
			continue
		}
		src := filepath.Join(legacyRoot, e.Name())
		dst := filepath.Join(newRoot, e.Name())
		if _, err := os.Stat(dst); errors.Is(err, os.ErrNotExist) {
			if os.Rename(src, dst) == nil {
				continue
			}
		}
		// 若新目录已存在，逐文件补迁缺失的 SOUL.md / MEMORY.md
		_ = os.MkdirAll(dst, 0o700)
		for _, fn := range []string{"SOUL.md", "MEMORY.md"} {
			sf := filepath.Join(src, fn)
			df := filepath.Join(dst, fn)
			if _, err := os.Stat(df); errors.Is(err, os.ErrNotExist) {
				_ = os.Rename(sf, df)
			}
		}
		if left, err := os.ReadDir(src); err == nil && len(left) == 0 {
			_ = os.Remove(src)
		}
	}
	if left, err := os.ReadDir(legacyRoot); err == nil && len(left) == 0 {
		_ = os.Remove(legacyRoot)
	}
}

func (d *Daemon) roleSoulPath(roleID string) (string, bool) {
	dir, ok := d.roleDirPath(roleID)
	if !ok {
		return "", false
	}
	return filepath.Join(dir, "SOUL.md"), true
}

func (d *Daemon) roleMemoryPath(roleID string) (string, bool) {
	dir, ok := d.roleDirPath(roleID)
	if !ok {
		return "", false
	}
	return filepath.Join(dir, "MEMORY.md"), true
}

func (d *Daemon) legacyRoleMemoryPath(roleID string) (string, bool) {
	if d.cfg.Home == "" || !validRoleMemoryID(roleID) {
		return "", false
	}
	return filepath.Join(d.cfg.Home, "role-memory", roleID+".md"), true
}

func normalizeRoleText(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func normalizeRoleMemoryContent(raw string) string {
	return normalizeRoleText(raw)
}

var errRoleFileTooLarge = errors.New("role file is too long")

// readBoundedRoleFileStrict 供编辑读取与 append 路径使用：文件不存在返回 exists=false；
// 若文件存在但不可读、为符号链接/非普通文件或超过大小上限，明确返回错误，避免静默返回空串或穿透回退旧目录。
func readBoundedRoleFileStrict(path string, maxBytes int64) (string, time.Time, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, true, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", time.Time{}, true, errors.New("role file is not a regular file")
	}
	f, err := openRoleFileNoFollow(path)
	if err != nil {
		return "", time.Time{}, true, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", time.Time{}, true, err
	}
	if !fi.Mode().IsRegular() {
		return "", time.Time{}, true, errors.New("role file is not a regular file")
	}
	if fi.Size() > maxBytes {
		return "", time.Time{}, true, errRoleFileTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", time.Time{}, true, err
	}
	if int64(len(raw)) > maxBytes {
		return "", time.Time{}, true, errRoleFileTooLarge
	}
	return normalizeRoleText(string(raw)), fi.ModTime(), true, nil
}

func readBoundedRoleFile(path string, maxBytes int64) (string, time.Time, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", time.Time{}, false, nil
	}
	raw, ok := readBoundedRegularFile(path, maxBytes)
	if !ok {
		return "", time.Time{}, false, nil
	}
	return normalizeRoleText(string(raw)), info.ModTime(), true, nil
}

func writeAtomicRoleFile(path, tmpPattern, content string) (time.Time, error) {
	if content == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return time.Time{}, err
		}
		return time.Time{}, nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return time.Time{}, err
	}
	tmp, err := os.CreateTemp(dir, tmpPattern)
	if err != nil {
		return time.Time{}, err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.WriteString(content + "\n"); err != nil {
		_ = tmp.Close()
		return time.Time{}, err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return time.Time{}, err
	}
	if err := tmp.Close(); err != nil {
		return time.Time{}, err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return time.Time{}, err
	}
	cleanup = false
	var mod time.Time
	if info, err := os.Stat(path); err == nil {
		mod = info.ModTime()
	}
	return mod, nil
}

// readRoleMemoryLocked 在调用方已持有 d.roleFileMu 时读取机器人记忆，优先 bots/<id>/ 并平滑回退旧 roles/<id>/ 与 role-memory/<id>.md。
func (d *Daemon) readRoleMemoryLocked(roleID string) (string, time.Time, error) {
	return d.readRoleMemoryWithReaderLocked(roleID, readBoundedRoleFile)
}

func (d *Daemon) readRoleMemoryWithReaderLocked(roleID string, reader func(string, int64) (string, time.Time, bool, error)) (string, time.Time, error) {
	path, ok := d.roleMemoryPath(roleID)
	if !ok {
		return "", time.Time{}, nil
	}
	content, mod, exists, err := reader(path, maxRoleMemoryBytes)
	if err != nil || exists {
		return content, mod, err
	}
	if legacyDir, ok := d.legacyRoleDirPath(roleID); ok {
		content, mod, exists, err = reader(filepath.Join(legacyDir, "MEMORY.md"), maxRoleMemoryBytes)
		if err != nil || exists {
			return content, mod, err
		}
	}
	legacy, ok := d.legacyRoleMemoryPath(roleID)
	if !ok {
		return "", time.Time{}, nil
	}
	content, mod, _, err = reader(legacy, maxRoleMemoryBytes)
	return content, mod, err
}

func (d *Daemon) readRoleMemory(roleID string) (string, time.Time, error) {
	if d.cfg.Home == "" || !validRoleMemoryID(roleID) {
		return "", time.Time{}, nil
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	return d.readRoleMemoryLocked(roleID)
}

func (d *Daemon) readRoleMemoryStrict(roleID string) (string, time.Time, error) {
	if d.cfg.Home == "" || !validRoleMemoryID(roleID) {
		return "", time.Time{}, nil
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	return d.readRoleMemoryWithReaderLocked(roleID, readBoundedRoleFileStrict)
}

func (d *Daemon) writeRoleMemoryLocked(roleID, content string) (string, time.Time, error) {
	if len(content) > maxRoleMemoryBytes {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
	}
	path, ok := d.roleMemoryPath(roleID)
	if !ok {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid role id")
	}
	mod, err := writeAtomicRoleFile(path, ".mem-*", content)
	if err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role memory: %v", err)
	}
	// 新路径写入或清空成功后，顺手清理遗留的旧 roles/<id>/MEMORY.md 与 role-memory/<id>.md，完成无痛迁移
	if legacyDir, ok := d.legacyRoleDirPath(roleID); ok {
		_ = os.Remove(filepath.Join(legacyDir, "MEMORY.md"))
		if left, lerr := os.ReadDir(legacyDir); lerr == nil && len(left) == 0 {
			_ = os.Remove(legacyDir)
		}
	}
	if legacy, ok := d.legacyRoleMemoryPath(roleID); ok {
		_ = os.Remove(legacy)
	}
	return content, mod, nil
}

func (d *Daemon) writeRoleMemory(roleID, raw string) (string, time.Time, error) {
	content := normalizeRoleText(raw)
	if len(content) > maxRoleMemoryBytes {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
	}
	if !validRoleMemoryID(roleID) || d.cfg.Home == "" {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid role id")
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	return d.writeRoleMemoryLocked(roleID, content)
}

// appendRoleMemory 在同一把 d.roleFileMu 内完成「含旧路径回退读取 → 列表归一与精确行去重 → 原子写新路径 → 删旧路径」。
func (d *Daemon) appendRoleMemory(roleID, raw string) (string, time.Time, error) {
	note := normalizeRoleText(raw)
	if note == "" {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "append text is required")
	}
	if !validRoleMemoryID(roleID) || d.cfg.Home == "" {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid role id")
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	cur, mod, err := d.readRoleMemoryWithReaderLocked(roleID, readBoundedRoleFileStrict)
	if err != nil {
		if errors.Is(err, errRoleFileTooLarge) {
			return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
		}
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "read role memory: %v", err)
	}
	// 按行切分逐行规范化并精确去重：既防止多行文本重复追加漏去重，也防止单次入参内含重复行。
	existing := map[string]bool{}
	if cur != "" {
		for _, line := range strings.Split(cur, "\n") {
			if t := strings.TrimSpace(line); t != "" {
				existing[t] = true
			}
		}
	}
	var added []string
	for _, rawLine := range strings.Split(note, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "* ") && !strings.HasPrefix(line, "#") {
			line = "- " + line
		}
		if existing[line] {
			continue
		}
		existing[line] = true
		added = append(added, line)
	}
	if len(added) == 0 {
		return cur, mod, nil
	}
	next := strings.Join(added, "\n")
	if cur != "" {
		next = cur + "\n" + next
	}
	return d.writeRoleMemoryLocked(roleID, next)
}

func (d *Daemon) readRoleSoulWithReaderLocked(roleID string, reader func(string, int64) (string, time.Time, bool, error)) (string, time.Time, error) {
	path, ok := d.roleSoulPath(roleID)
	if !ok {
		return "", time.Time{}, nil
	}
	content, mod, exists, err := reader(path, maxRoleSoulBytes)
	if err != nil || exists {
		return content, mod, err
	}
	if legacyDir, ok := d.legacyRoleDirPath(roleID); ok {
		content, mod, _, err = reader(filepath.Join(legacyDir, "SOUL.md"), maxRoleSoulBytes)
		return content, mod, err
	}
	return "", time.Time{}, nil
}

func (d *Daemon) readRoleSoul(roleID string) (string, time.Time, error) {
	if d.cfg.Home == "" || !validRoleMemoryID(roleID) {
		return "", time.Time{}, nil
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	return d.readRoleSoulWithReaderLocked(roleID, readBoundedRoleFile)
}

func (d *Daemon) readRoleSoulStrict(roleID string) (string, time.Time, error) {
	if d.cfg.Home == "" || !validRoleMemoryID(roleID) {
		return "", time.Time{}, nil
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	return d.readRoleSoulWithReaderLocked(roleID, readBoundedRoleFileStrict)
}

func (d *Daemon) writeRoleSoul(roleID, raw string) (string, time.Time, error) {
	content := normalizeRoleText(raw)
	if len(content) > maxRoleSoulBytes {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "role soul is too long")
	}
	path, ok := d.roleSoulPath(roleID)
	if !ok {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid role id")
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	mod, err := writeAtomicRoleFile(path, ".soul-*", content)
	if err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role soul: %v", err)
	}
	if legacyDir, ok := d.legacyRoleDirPath(roleID); ok {
		_ = os.Remove(filepath.Join(legacyDir, "SOUL.md"))
		if left, lerr := os.ReadDir(legacyDir); lerr == nil && len(left) == 0 {
			_ = os.Remove(legacyDir)
		}
	}
	return content, mod, nil
}

// deleteRoleFiles 删除机器人对应的 bots/<id>/、旧 roles/<id>/ 目录及可能残留的旧 role-memory/<id>.md。
func (d *Daemon) deleteRoleFiles(roleID string) {
	if !validRoleMemoryID(roleID) || d.cfg.Home == "" {
		return
	}
	dir, ok := d.roleDirPath(roleID)
	legacyDir, hasLegacyDir := d.legacyRoleDirPath(roleID)
	legacy, hasLegacy := d.legacyRoleMemoryPath(roleID)
	d.roleFileMu.Lock()
	if ok {
		_ = os.RemoveAll(dir)
	}
	if hasLegacyDir {
		_ = os.RemoveAll(legacyDir)
	}
	if hasLegacy {
		_ = os.Remove(legacy)
	}
	d.roleFileMu.Unlock()
}

// roleSoulText 读取并裁剪角色 SOUL.md 到安全注入长度；出错或为空时返回空串。
func (d *Daemon) roleSoulText(roleID string) string {
	if roleID == "" {
		return ""
	}
	content, _, err := d.readRoleSoul(roleID)
	if err != nil || content == "" {
		return ""
	}
	if len(content) > maxRoleSoulInjectBytes {
		content = trimUTF8Bytes(content, maxRoleSoulInjectBytes)
	}
	return content
}

// roleMemorySection 读取角色长期记忆并按尾部优先裁剪到安全提示长度，供独立角色终端、群聊、任务与定时共用。
func (d *Daemon) roleMemorySection(roleID string) string {
	if roleID == "" {
		return ""
	}
	content, _, err := d.readRoleMemory(roleID)
	if err != nil || content == "" {
		return ""
	}
	if len(content) > maxRoleMemoryInjectBytes {
		content = trimRoleMemoryTailForInject(content, maxRoleMemoryInjectBytes)
	}
	return "Role Long-Term Memory (accumulated conventions & lessons for this role; verify (ref: ...) anchors against current code if refactored):\n" + content
}

func (d *Daemon) resolveRoleByParams(id, sel string) (store.Bot, error) {
	id = strings.TrimSpace(id)
	sel = strings.TrimSpace(sel)
	var (
		r   store.Bot
		err error
	)
	switch {
	case id != "":
		r, err = d.store.Bot(id)
		sel = id
	case sel != "":
		r, err = d.store.FindBot(sel)
	default:
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return store.Bot{}, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
	}
	if err != nil {
		return store.Bot{}, rpc.Errorf(rpc.CodeInternal, "get role: %v", err)
	}
	return r, nil
}

func (d *Daemon) roleDocGet(ctx context.Context, raw json.RawMessage, label string, read func(string) (string, time.Time, error)) (any, error) {
	p, err := decodeRPC[roleMemoryParams](raw)
	if err != nil {
		return nil, err
	}
	r, info, err := d.resolveRoleForSelfOrParams(ctx, p.ID, cmp.Or(p.Bot, p.Role), p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	if info.Trust == store.TrustExternal && r.ID != info.BotID {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external session cannot read another role's %s", label)
	}
	content, updatedAt, err := read(r.ID)
	if err != nil {
		if errors.Is(err, errRoleFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "role %s is too long", label)
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read role %s: %v", label, err)
	}
	return newRoleMemoryResult(r.ID, content, updatedAt, label == "memory"), nil
}

func (d *Daemon) roleMemoryGet(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.roleDocGet(ctx, raw, "memory", d.readRoleMemoryStrict)
}

func (d *Daemon) roleMemorySet(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[roleMemoryParams](raw)
	if err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode == "" {
		mode = "set"
	}
	if mode != "set" && mode != "append" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid memory write mode %q", p.Mode)
	}
	r, callerInfo, err := d.resolveRoleForSelfOrParams(ctx, p.ID, cmp.Or(p.Bot, p.Role), p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	if err := d.authorizeRoleMemoryWrite(callerInfo, p.Self, r, mode, p.Content); err != nil {
		return nil, err
	}
	var (
		content   string
		updatedAt time.Time
	)
	if mode == "append" {
		content, updatedAt, err = d.appendRoleMemory(r.ID, p.Content)
	} else {
		content, updatedAt, err = d.writeRoleMemory(r.ID, p.Content)
	}
	if err != nil {
		return nil, err
	}
	return newRoleMemoryResult(r.ID, content, updatedAt, true), nil
}

func (d *Daemon) roleSoulGet(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.roleDocGet(ctx, raw, "soul", d.readRoleSoulStrict)
}

func (d *Daemon) roleSoulSet(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[roleMemoryParams](raw)
	if err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	r, info, err := d.resolveRoleForSelfOrParams(ctx, p.ID, cmp.Or(p.Bot, p.Role), p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	if info.Trust == store.TrustExternal {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external session cannot modify role soul")
	}
	content, updatedAt, err := d.writeRoleSoul(r.ID, p.Content)
	if err != nil {
		return nil, err
	}
	return newRoleMemoryResult(r.ID, content, updatedAt, false), nil
}

// --- 角色引用反查（role.usage）与详情聚合（role.detail）

type roleScheduleUsage struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Expr    string `json:"expr,omitempty"`
	Enabled bool   `json:"enabled"`
}

type roleLarkUsage struct {
	BotID    string `json:"botId,omitempty"`
	BotName  string `json:"botName"`
	ChatID   string `json:"chatId,omitempty"`
	ChatName string `json:"chatName,omitempty"`
	Label    string `json:"label"`
}

type roleTerminalUsage struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Title       string `json:"title,omitempty"`
}

type roleUsageResult struct {
	BotID           string                     `json:"botId"`
	Discussions     []store.BotDiscussionUsage `json:"discussions"`
	Schedules       []roleScheduleUsage        `json:"schedules"`
	LarkBots        []roleLarkUsage            `json:"larkBots"`
	Terminals       []roleTerminalUsage        `json:"terminals"`
	DeleteBlockedBy []string                   `json:"deleteBlockedBy,omitempty"`
}

type roleDetailResult struct {
	Role            store.Bot       `json:"role"`
	Soul            string          `json:"soul"`
	SoulBytes       int             `json:"soulBytes"`
	SoulUpdatedAt   time.Time       `json:"soulUpdatedAt,omitempty"`
	Memory          string          `json:"memory"`
	MemoryBytes     int             `json:"memoryBytes"`
	MemoryUpdatedAt time.Time       `json:"memoryUpdatedAt,omitempty"`
	Usage           roleUsageResult `json:"usage"`
}

func (d *Daemon) collectRoleUsage(roleID string) (roleUsageResult, error) {
	out := roleUsageResult{
		BotID:       roleID,
		Discussions: []store.BotDiscussionUsage{},
		Schedules:   []roleScheduleUsage{},
		LarkBots:    []roleLarkUsage{},
		Terminals:   []roleTerminalUsage{},
	}
	if d.store != nil {
		if discs, err := d.store.DiscussionsReferencingBot(roleID); err == nil && len(discs) > 0 {
			out.Discussions = discs
		}
		if scheds, err := d.store.SchedulesReferencingBot(roleID); err == nil && len(scheds) > 0 {
			out.Schedules = make([]roleScheduleUsage, 0, len(scheds))
			for _, sc := range scheds {
				name := cmp.Or(strings.TrimSpace(sc.Name), sc.ID)
				out.Schedules = append(out.Schedules, roleScheduleUsage{
					ID:      sc.ID,
					Name:    name,
					Expr:    sc.Expr,
					Enabled: sc.Enabled,
				})
				out.DeleteBlockedBy = append(out.DeleteBlockedBy, "schedule:"+name)
			}
		}
	}
	if bots := d.larkRoleUsages(roleID); len(bots) > 0 {
		out.LarkBots = bots
		for _, b := range bots {
			out.DeleteBlockedBy = append(out.DeleteBlockedBy, "lark:"+b.Label)
		}
	}
	for _, s := range d.sessionsIn("") {
		if s == nil || !s.Running() || s.BotID != roleID {
			continue
		}
		out.Terminals = append(out.Terminals, roleTerminalUsage{
			ID:          s.ID,
			WorkspaceID: s.WorkspaceID,
			Title:       s.Title(),
		})
	}
	return out, nil
}

func (d *Daemon) decodeRoleRef(raw json.RawMessage) (store.Bot, error) {
	var p struct {
		ID   string `json:"id,omitempty"`
		Bot  string `json:"bot,omitempty"`
		Role string `json:"role,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return store.Bot{}, err
	}
	return d.resolveRoleByParams(p.ID, cmp.Or(p.Bot, p.Role))
}

func (d *Daemon) roleUsage(_ context.Context, raw json.RawMessage) (any, error) {
	r, err := d.decodeRoleRef(raw)
	if err != nil {
		return nil, err
	}
	return d.collectRoleUsage(r.ID)
}

func (d *Daemon) roleDetail(_ context.Context, raw json.RawMessage) (any, error) {
	r, err := d.decodeRoleRef(raw)
	if err != nil {
		return nil, err
	}
	soul, soulAt, err := d.readRoleSoulStrict(r.ID)
	if err != nil {
		if errors.Is(err, errRoleFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "role soul is too long")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read role soul: %v", err)
	}
	mem, memAt, err := d.readRoleMemoryStrict(r.ID)
	if err != nil {
		if errors.Is(err, errRoleFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read role memory: %v", err)
	}
	usage, err := d.collectRoleUsage(r.ID)
	if err != nil {
		return nil, err
	}
	return roleDetailResult{
		Role:            r,
		Soul:            soul,
		SoulBytes:       len(soul),
		SoulUpdatedAt:   soulAt,
		Memory:          mem,
		MemoryBytes:     len(mem),
		MemoryUpdatedAt: memAt,
		Usage:           usage,
	}, nil
}
