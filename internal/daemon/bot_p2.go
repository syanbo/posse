package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	maxRoleMemoryBytes         = 16 << 10 // 角色长期记忆单文件上限 16 KiB
	maxRoleMemoryInjectBytes   = 4000     // 注入提示词的记忆上限，避免挤占上下文
	maxRoleSoulBytes           = 16 << 10 // 角色 SOUL.md 单文件上限 16 KiB
	maxRoleSoulInjectBytes     = 4000     // 注入提示词的 SOUL.md 上限
	maxRoleReadOnlyAppendBytes = 1024     // 只读会话单次追加记忆上限，降低间接提示词注入面
	maxSquadNameRunes          = 40
	maxSquadDescBytes          = 1000
	maxSquadRoles              = 8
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
	ID        string    `json:"id"`
	Content   string    `json:"content"`
	Bytes     int       `json:"bytes"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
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
	path, ok := d.roleMemoryPath(roleID)
	if !ok {
		return "", time.Time{}, nil
	}
	content, mod, exists, err := readBoundedRoleFile(path, maxRoleMemoryBytes)
	if err != nil || exists {
		return content, mod, err
	}
	if legacyDir, ok := d.legacyRoleDirPath(roleID); ok {
		content, mod, exists, err = readBoundedRoleFile(filepath.Join(legacyDir, "MEMORY.md"), maxRoleMemoryBytes)
		if err != nil || exists {
			return content, mod, err
		}
	}
	legacy, ok := d.legacyRoleMemoryPath(roleID)
	if !ok {
		return "", time.Time{}, nil
	}
	content, mod, _, err = readBoundedRoleFile(legacy, maxRoleMemoryBytes)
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
	cur, mod, err := d.readRoleMemoryLocked(roleID)
	if err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "read role memory: %v", err)
	}
	if !strings.HasPrefix(note, "- ") && !strings.HasPrefix(note, "* ") && !strings.HasPrefix(note, "#") {
		note = "- " + note
	}
	// 精确条目去重：已存在完全相同的非空行时幂等返回，避免重复复盘撑爆配额
	if cur != "" {
		existing := map[string]bool{}
		for _, line := range strings.Split(cur, "\n") {
			if t := strings.TrimSpace(line); t != "" {
				existing[t] = true
			}
		}
		if existing[strings.TrimSpace(note)] {
			return cur, mod, nil
		}
	}
	next := note
	if cur != "" {
		next = cur + "\n" + note
	}
	return d.writeRoleMemoryLocked(roleID, next)
}

func (d *Daemon) readRoleSoul(roleID string) (string, time.Time, error) {
	path, ok := d.roleSoulPath(roleID)
	if !ok {
		return "", time.Time{}, nil
	}
	d.roleFileMu.Lock()
	defer d.roleFileMu.Unlock()
	content, mod, exists, err := readBoundedRoleFile(path, maxRoleSoulBytes)
	if err != nil || exists {
		return content, mod, err
	}
	if legacyDir, ok := d.legacyRoleDirPath(roleID); ok {
		content, mod, _, err = readBoundedRoleFile(filepath.Join(legacyDir, "SOUL.md"), maxRoleSoulBytes)
		return content, mod, err
	}
	return content, mod, err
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

// roleMemorySection 读取角色长期记忆并裁剪到安全提示长度，供独立角色终端、群聊、任务与定时共用。
func (d *Daemon) roleMemorySection(roleID string) string {
	if roleID == "" {
		return ""
	}
	content, _, err := d.readRoleMemory(roleID)
	if err != nil || content == "" {
		return ""
	}
	if len(content) > maxRoleMemoryInjectBytes {
		content = trimUTF8Bytes(content, maxRoleMemoryInjectBytes)
	}
	return "Role Long-Term Memory (accumulated conventions & lessons for this role):\n" + content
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

func (d *Daemon) roleMemoryGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p roleMemoryParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	r, _, err := d.resolveRoleForSelfOrParams(ctx, p.ID, cmp.Or(p.Bot, p.Role), p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	content, updatedAt, err := d.readRoleMemory(r.ID)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "read role memory: %v", err)
	}
	return roleMemoryResult{
		ID:        r.ID,
		Content:   content,
		Bytes:     len(content),
		UpdatedAt: updatedAt,
	}, nil
}

func (d *Daemon) roleMemorySet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p roleMemoryParams
	if err := rpc.Decode(raw, &p); err != nil {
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
	return roleMemoryResult{
		ID:        r.ID,
		Content:   content,
		Bytes:     len(content),
		UpdatedAt: updatedAt,
	}, nil
}

func (d *Daemon) roleSoulGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p roleMemoryParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	r, _, err := d.resolveRoleForSelfOrParams(ctx, p.ID, cmp.Or(p.Bot, p.Role), p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	content, updatedAt, err := d.readRoleSoul(r.ID)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "read role soul: %v", err)
	}
	return roleMemoryResult{
		ID:        r.ID,
		Content:   content,
		Bytes:     len(content),
		UpdatedAt: updatedAt,
	}, nil
}

func (d *Daemon) roleSoulSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p roleMemoryParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	r, _, err := d.resolveRoleForSelfOrParams(ctx, p.ID, cmp.Or(p.Bot, p.Role), p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	content, updatedAt, err := d.writeRoleSoul(r.ID, p.Content)
	if err != nil {
		return nil, err
	}
	return roleMemoryResult{
		ID:        r.ID,
		Content:   content,
		Bytes:     len(content),
		UpdatedAt: updatedAt,
	}, nil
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
	Squads          []store.BotSquadUsage      `json:"squads"`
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
		Squads:      []store.BotSquadUsage{},
		Schedules:   []roleScheduleUsage{},
		LarkBots:    []roleLarkUsage{},
		Terminals:   []roleTerminalUsage{},
	}
	if d.store != nil {
		if discs, err := d.store.DiscussionsReferencingBot(roleID); err == nil && len(discs) > 0 {
			out.Discussions = discs
		}
		if squads, err := d.store.SquadsReferencingBot(roleID); err == nil && len(squads) > 0 {
			out.Squads = squads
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

func (d *Daemon) roleUsage(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID   string `json:"id,omitempty"`
		Bot  string `json:"bot,omitempty"`
		Role string `json:"role,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	r, err := d.resolveRoleByParams(p.ID, cmp.Or(p.Bot, p.Role))
	if err != nil {
		return nil, err
	}
	return d.collectRoleUsage(r.ID)
}

func (d *Daemon) roleDetail(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID   string `json:"id,omitempty"`
		Bot  string `json:"bot,omitempty"`
		Role string `json:"role,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	r, err := d.resolveRoleByParams(p.ID, cmp.Or(p.Bot, p.Role))
	if err != nil {
		return nil, err
	}
	soul, soulAt, err := d.readRoleSoul(r.ID)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "read role soul: %v", err)
	}
	mem, memAt, err := d.readRoleMemory(r.ID)
	if err != nil {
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

// --- 小队模板（Squad Templates）

type squadSaveParams struct {
	ID          string   `json:"id,omitempty"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Mode        string   `json:"mode,omitempty"` // free | pipeline | parallel
	BotIDs      []string `json:"roleIds"`
	LeadBotID   string   `json:"leadRoleId,omitempty"`
	AutoHandoff bool     `json:"autoHandoff,omitempty"`
	Caller      string   `json:"caller,omitempty"`
}

func (d *Daemon) squadList(ctx context.Context, _ json.RawMessage) (any, error) {
	squads, err := d.store.SquadsContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list squads: %v", err)
	}
	return map[string]any{"squads": squads}, nil
}

func (d *Daemon) normalizeSquadParams(p squadSaveParams) (store.Squad, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad name is required")
	}
	if utf8.RuneCountInString(name) > maxSquadNameRunes {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad name is too long")
	}
	desc := strings.TrimSpace(p.Description)
	if len(desc) > maxSquadDescBytes {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad description is too long")
	}
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode == "" {
		mode = store.SquadModeFree
	}
	switch mode {
	case store.SquadModeFree, store.SquadModePipeline, store.SquadModeParallel:
	default:
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "invalid squad mode %q", p.Mode)
	}
	roleIDs := cleanStringSlice(p.BotIDs)
	if len(roleIDs) == 0 {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad requires at least one role")
	}
	if len(roleIDs) > maxSquadRoles {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad has too many roles")
	}
	resolved := make([]string, 0, len(roleIDs))
	for _, sel := range roleIDs {
		r, err := d.store.FindBot(sel)
		if errors.Is(err, store.ErrNotFound) {
			return store.Squad{}, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
		}
		if err != nil {
			return store.Squad{}, rpc.Errorf(rpc.CodeInternal, "get role: %v", err)
		}
		if !slices.Contains(resolved, r.ID) {
			resolved = append(resolved, r.ID)
		}
	}
	leadBotID := ""
	if sel := strings.TrimSpace(p.LeadBotID); sel != "" {
		lr, err := d.store.FindBot(sel)
		if errors.Is(err, store.ErrNotFound) {
			return store.Squad{}, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
		}
		if err != nil {
			return store.Squad{}, rpc.Errorf(rpc.CodeInternal, "get role: %v", err)
		}
		if !slices.Contains(resolved, lr.ID) {
			return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "lead role must be a member of the squad")
		}
		leadBotID = lr.ID
	}
	autoHandoff := p.AutoHandoff && mode == store.SquadModePipeline
	return store.Squad{
		ID:          strings.TrimSpace(p.ID),
		Name:        name,
		Description: desc,
		Mode:        mode,
		BotIDs:      resolved,
		LeadBotID:   leadBotID,
		AutoHandoff: autoHandoff,
	}, nil
}

func (d *Daemon) squadSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var p squadSaveParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	sq, err := d.normalizeSquadParams(p)
	if err != nil {
		return nil, err
	}
	saved, err := d.store.SaveSquad(sq)
	if errors.Is(err, store.ErrSquadNameTaken) {
		return nil, rpc.Errorf(rpc.CodeConflict, "squad %q already exists", sq.Name)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "squad %q not found", sq.ID)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save squad: %v", err)
	}
	return saved, nil
}

func (d *Daemon) squadDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Squad  string `json:"squad"`
		ID     string `json:"id"`
		Caller string `json:"caller,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := strings.TrimSpace(p.Squad)
	var (
		found store.Squad
		err   error
	)
	switch {
	case id != "":
		found, err = d.store.Squad(id)
		sel = id
	case sel != "":
		found, err = d.store.FindSquad(sel)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "squad is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "squad %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find squad: %v", err)
	}
	if err := d.store.DeleteSquad(found.ID); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "delete squad: %v", err)
	}
	return map[string]any{"deleted": found.ID}, nil
}

type squadPresetSeed struct {
	nameEN, descEN string
	mode           string
}

var starterSquadPresets = []squadPresetSeed{
	{
		nameEN: "Delivery Pipeline",
		descEN: "Break down requirements, implement changes, and audit before landing.",
		mode:   store.SquadModePipeline,
	},
	{
		nameEN: "Cross-Review Squad",
		descEN: "Two roles independently review designs or diffs and cross-check blind spots.",
		mode:   store.SquadModeParallel,
	},
}

func squadPresetAliases(name string) []string {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, s := range starterSquadPresets {
		zh := errtext.MessageIn(errtext.ZH, s.nameEN)
		if low == strings.ToLower(s.nameEN) || (zh != "" && low == strings.ToLower(zh)) {
			if zh != "" && !strings.EqualFold(zh, s.nameEN) {
				return []string{s.nameEN, zh}
			}
			return []string{s.nameEN}
		}
	}
	return nil
}

func matchPresetRole(roles []store.Bot, presetEN string) string {
	aliases := presetAliases(presetEN)
	for _, r := range roles {
		low := strings.ToLower(strings.TrimSpace(r.Name))
		for _, a := range aliases {
			if low == strings.ToLower(a) {
				return r.ID
			}
		}
	}
	return ""
}

func (d *Daemon) squadPresets(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Squads []squadSaveParams `json:"squads,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	roles, err := d.store.Bots()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	if len(roles) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "create roles before importing squad presets")
	}

	templates := p.Squads
	if len(templates) == 0 {
		lang := errtext.SystemLang()
		templates = make([]squadSaveParams, 0, len(starterSquadPresets))
		for _, s := range starterSquadPresets {
			templates = append(templates, squadSaveParams{
				Name:        errtext.MessageIn(lang, s.nameEN),
				Description: errtext.MessageIn(lang, s.descEN),
				Mode:        s.mode,
			})
		}
	}

	// 自动匹配当前角色库里最贴合的成员组合（即使角色改过名也能优雅回退到可用角色）
	pickPipelineRoles := func() []string {
		var ids []string
		for _, en := range []string{"Architect", "Backend", "Frontend", "Reviewer"} {
			if id := matchPresetRole(roles, en); id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
				if len(ids) >= 3 {
					break
				}
			}
		}
		for _, r := range roles {
			if len(ids) >= 3 {
				break
			}
			if !slices.Contains(ids, r.ID) {
				ids = append(ids, r.ID)
			}
		}
		return ids
	}
	pickReviewRoles := func() []string {
		var ids []string
		for _, en := range []string{"Architect", "Reviewer"} {
			if id := matchPresetRole(roles, en); id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) < 2 {
			for _, r := range roles {
				if r.Permission == store.BotPermReadOnly && !slices.Contains(ids, r.ID) {
					ids = append(ids, r.ID)
					if len(ids) >= 2 {
						break
					}
				}
			}
		}
		for _, r := range roles {
			if len(ids) >= 2 {
				break
			}
			if !slices.Contains(ids, r.ID) {
				ids = append(ids, r.ID)
			}
		}
		return ids
	}

	for i := range templates {
		if len(templates[i].BotIDs) == 0 {
			if templates[i].Mode == store.SquadModeParallel {
				templates[i].BotIDs = pickReviewRoles()
			} else {
				templates[i].BotIDs = pickPipelineRoles()
			}
		}
	}

	normalized := make([]store.Squad, 0, len(templates))
	for _, tpl := range templates {
		sq, err := d.normalizeSquadParams(tpl)
		if err != nil {
			return nil, err
		}
		sq.ID = ""
		normalized = append(normalized, sq)
	}

	existing, err := d.store.Squads()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list squads: %v", err)
	}
	existingNames := make(map[string]bool, len(existing))
	for _, sq := range existing {
		existingNames[strings.ToLower(strings.TrimSpace(sq.Name))] = true
	}

	added := make([]store.Squad, 0, len(normalized))
	for _, sq := range normalized {
		dup := existingNames[strings.ToLower(strings.TrimSpace(sq.Name))]
		if !dup {
			for _, alias := range squadPresetAliases(sq.Name) {
				if existingNames[strings.ToLower(alias)] {
					dup = true
					break
				}
			}
		}
		if dup {
			continue
		}
		saved, err := d.store.SaveSquad(sq)
		if errors.Is(err, store.ErrSquadNameTaken) {
			continue
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "save preset squad: %v", err)
		}
		existingNames[strings.ToLower(strings.TrimSpace(saved.Name))] = true
		added = append(added, saved)
	}
	squads, err := d.store.Squads()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list squads: %v", err)
	}
	return map[string]any{"added": added, "squads": squads}, nil
}

type squadLaunchParams struct {
	ID               string `json:"id,omitempty"`
	Squad            string `json:"squad,omitempty"`
	Workspace        string `json:"workspace"`
	Title            string `json:"title,omitempty"`
	IsolateWorktrees bool   `json:"isolateWorktrees,omitempty"`
}

type squadLaunchResult struct {
	Discussion store.Discussion `json:"discussion"`
	Members    []store.Member   `json:"members"`
}

func (d *Daemon) squadLaunch(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p squadLaunchParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := strings.TrimSpace(p.Squad)
	var (
		sq  store.Squad
		err error
	)
	switch {
	case id != "":
		sq, err = d.store.Squad(id)
		sel = id
	case sel != "":
		sq, err = d.store.FindSquad(sel)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "squad is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "squad %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find squad: %v", err)
	}

	wsSel := strings.TrimSpace(p.Workspace)
	if wsSel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "workspace is required")
	}
	ws, err := d.workspace(wsSel)
	if err != nil {
		return nil, err
	}

	var roles []store.Bot
	for _, rid := range sq.BotIDs {
		r, rerr := d.store.Bot(rid)
		if rerr != nil {
			continue
		}
		roles = append(roles, r)
	}
	if len(roles) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "squad has no available roles")
	}

	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = sq.Name
	}
	desc := buildSquadDiscussionDesc(sq, roles)

	createRaw, _ := json.Marshal(discCreateParams{
		Workspace:   ws.ID,
		Title:       title,
		Description: desc,
	})
	discAny, err := d.discCreate(ctx, createRaw)
	if err != nil {
		return nil, err
	}
	disc := discAny.(store.Discussion)

	canIsolate := false
	if p.IsolateWorktrees {
		if proj, perr := d.store.FindProject(ws.ProjectID); perr == nil && (proj.Kind == "git" || len(ws.Repos) > 0) {
			canIsolate = true
		}
	}
	suffix := store.NewID("")
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}

	members := make([]store.Member, 0, len(roles))
	pipelineOrder := make([]string, 0, len(roles))
	leadMemberID := ""
	for i, r := range roles {
		mp := discMemberParams{
			Discussion: disc.Key,
			BotID:      r.ID,
		}
		// 仅对非只读角色在 Git 项目中创建独立 worktree；只读角色受硬隔离保护可直接共享主工作区
		if canIsolate && r.Permission != store.BotPermReadOnly {
			mp.Worktree = squadMemberWorktreeName(r.Name, i, suffix)
			if ws.Kind == "worktree" && ws.Branch != "" {
				mp.Base = ws.Branch
			}
		} else {
			mp.Workspace = ws.ID
		}
		mRaw, _ := json.Marshal(mp)
		mAny, merr := d.discMemberAdd(ctx, mRaw)
		if merr != nil && mp.Worktree != "" {
			// worktree 创建失败时回退到原工作区，避免整队建群失败
			log.Printf("squad %s launch: isolate worktree for role %s failed (%v); falling back to workspace %s", sq.ID, r.ID, merr, ws.ID)
			mp.Worktree, mp.Base, mp.Workspace = "", "", ws.ID
			mRaw, _ = json.Marshal(mp)
			mAny, merr = d.discMemberAdd(ctx, mRaw)
		}
		if merr != nil {
			log.Printf("squad %s launch: add role %s failed: %v", sq.ID, r.ID, merr)
			continue
		}
		if mb, ok := mAny.(store.Member); ok {
			members = append(members, mb)
			pipelineOrder = append(pipelineOrder, mb.ID)
			if sq.LeadBotID != "" && r.ID == sq.LeadBotID {
				leadMemberID = mb.ID
			}
		}
	}
	if len(members) == 0 {
		return nil, rpc.Errorf(rpc.CodeInternal, "launch squad: failed to add any role members")
	}
	if err := d.store.SetDiscussionSquadMeta(disc.Key, sq.Mode, pipelineOrder, leadMemberID, sq.AutoHandoff); err != nil {
		log.Printf("squad %s launch: save squad meta: %v", sq.ID, err)
	} else if updated, derr := d.store.Discussion(disc.Key); derr == nil {
		disc = updated
	}
	return squadLaunchResult{Discussion: disc, Members: members}, nil
}

func squadMemberWorktreeName(roleName string, idx int, suffix string) string {
	slug := scheduleSlug(roleName)
	if slug == "job" {
		slug = fmt.Sprintf("m%d", idx+1)
	}
	return fmt.Sprintf("sq-%s-%d-%s", slug, idx+1, suffix)
}

func buildSquadDiscussionDesc(sq store.Squad, roles []store.Bot) string {
	var parts []string
	if d := strings.TrimSpace(sq.Description); d != "" {
		parts = append(parts, d)
	}
	names := make([]string, 0, len(roles))
	leadName := ""
	for _, r := range roles {
		names = append(names, r.Name)
		if sq.LeadBotID != "" && r.ID == sq.LeadBotID {
			leadName = r.Name
		}
	}
	switch sq.Mode {
	case store.SquadModePipeline:
		parts = append(parts, fmt.Sprintf("Squad mode: Pipeline (%s). Hand off work sequentially in this order.", strings.Join(names, " -> ")))
	case store.SquadModeParallel:
		parts = append(parts, fmt.Sprintf("Squad mode: Parallel cross-check (%s). Analyze independently and compare findings.", strings.Join(names, ", ")))
	}
	if leadName != "" {
		parts = append(parts, fmt.Sprintf("Lead role: %s (coordinate members via posse discussion mention, heavy subtasks via posse task start --role, and milestones via posse discussion summarize).", leadName))
	}
	return strings.Join(parts, "\n")
}
