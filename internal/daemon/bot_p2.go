package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	maxBotMemoryBytes         = 16 << 10 // 机器人长期记忆单文件上限 16 KiB
	maxBotMemoryInjectBytes   = 4000     // 注入提示词的记忆上限，避免挤占上下文
	maxBotSoulBytes           = 16 << 10 // 机器人 SOUL.md 单文件上限 16 KiB
	maxBotSoulInjectBytes     = 4000     // 注入提示词的 SOUL.md 上限
	maxBotReadOnlyAppendBytes = 1024     // 只读会话单次追加记忆上限，降低间接提示词注入面
)

// --- 机器人双文件档案（$POSSE_HOME/bots/<id>/{SOUL.md, MEMORY.md}）

type botMemoryParams struct {
	ID      string `json:"id,omitempty"`
	Bot     string `json:"bot,omitempty"`
	Self    bool   `json:"self,omitempty"`
	Caller  string `json:"caller,omitempty"`
	Mode    string `json:"mode,omitempty"` // "" | "set" | "append"
	Content string `json:"content,omitempty"`
}

type botMemoryResult struct {
	ID               string    `json:"id"`
	Content          string    `json:"content"`
	Bytes            int       `json:"bytes"`
	InjectLimitBytes int       `json:"injectLimitBytes,omitempty"`
	InjectTruncated  bool      `json:"injectTruncated,omitempty"`
	UpdatedAt        time.Time `json:"updatedAt,omitempty"`
}

// trimBotMemoryTailForInject 在超出提示词注入上限时优先保留末尾新追加的完整行，避免 append 的最新经验被头部截断静默丢弃。
func trimBotMemoryTailForInject(content string, maxBytes int) string {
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

func newBotMemoryResult(id, content string, updatedAt time.Time, isMemory bool) botMemoryResult {
	limit := maxBotSoulInjectBytes
	if isMemory {
		limit = maxBotMemoryInjectBytes
	}
	return botMemoryResult{
		ID:               id,
		Content:          content,
		Bytes:            len(content),
		InjectLimitBytes: limit,
		InjectTruncated:  len(content) > limit,
		UpdatedAt:        updatedAt,
	}
}

func validBotMemoryID(id string) bool {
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

func (d *Daemon) botDirPath(botID string) (string, bool) {
	if d.cfg.Home == "" || !validBotMemoryID(botID) {
		return "", false
	}
	return filepath.Join(d.cfg.Home, "bots", botID), true
}

func (d *Daemon) botSoulPath(botID string) (string, bool) {
	dir, ok := d.botDirPath(botID)
	if !ok {
		return "", false
	}
	return filepath.Join(dir, "SOUL.md"), true
}

func (d *Daemon) botMemoryPath(botID string) (string, bool) {
	dir, ok := d.botDirPath(botID)
	if !ok {
		return "", false
	}
	return filepath.Join(dir, "MEMORY.md"), true
}

func normalizeBotText(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func normalizeBotMemoryContent(raw string) string {
	return normalizeBotText(raw)
}

var errBotFileTooLarge = errors.New("bot file is too long")

// readBoundedBotFileStrict 供编辑读取与 append 路径使用：文件不存在返回 exists=false；
// 若文件存在但不可读、为符号链接/非普通文件或超过大小上限，明确返回错误。
func readBoundedBotFileStrict(path string, maxBytes int64) (string, time.Time, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, true, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", time.Time{}, true, errors.New("bot file is not a regular file")
	}
	f, err := openBotFileNoFollow(path)
	if err != nil {
		return "", time.Time{}, true, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", time.Time{}, true, err
	}
	if !fi.Mode().IsRegular() {
		return "", time.Time{}, true, errors.New("bot file is not a regular file")
	}
	if fi.Size() > maxBytes {
		return "", time.Time{}, true, errBotFileTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", time.Time{}, true, err
	}
	if int64(len(raw)) > maxBytes {
		return "", time.Time{}, true, errBotFileTooLarge
	}
	return normalizeBotText(string(raw)), fi.ModTime(), true, nil
}

func readBoundedBotFile(path string, maxBytes int64) (string, time.Time, bool, error) {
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
	return normalizeBotText(string(raw)), info.ModTime(), true, nil
}

func writeAtomicBotFile(path, tmpPattern, content string) (time.Time, error) {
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

func (d *Daemon) readBotMemoryWithReaderLocked(botID string, reader func(string, int64) (string, time.Time, bool, error)) (string, time.Time, error) {
	path, ok := d.botMemoryPath(botID)
	if !ok {
		return "", time.Time{}, nil
	}
	content, mod, _, err := reader(path, maxBotMemoryBytes)
	return content, mod, err
}

func (d *Daemon) readBotMemory(botID string) (string, time.Time, error) {
	if d.cfg.Home == "" || !validBotMemoryID(botID) {
		return "", time.Time{}, nil
	}
	d.botFileMu.Lock()
	defer d.botFileMu.Unlock()
	return d.readBotMemoryWithReaderLocked(botID, readBoundedBotFile)
}

func (d *Daemon) readBotMemoryStrict(botID string) (string, time.Time, error) {
	if d.cfg.Home == "" || !validBotMemoryID(botID) {
		return "", time.Time{}, nil
	}
	d.botFileMu.Lock()
	defer d.botFileMu.Unlock()
	return d.readBotMemoryWithReaderLocked(botID, readBoundedBotFileStrict)
}

func (d *Daemon) writeBotMemoryLocked(botID, content string) (string, time.Time, error) {
	if len(content) > maxBotMemoryBytes {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "bot memory is too long")
	}
	path, ok := d.botMemoryPath(botID)
	if !ok {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid bot id")
	}
	mod, err := writeAtomicBotFile(path, ".mem-*", content)
	if err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save bot memory: %v", err)
	}
	return content, mod, nil
}

func (d *Daemon) writeBotMemory(botID, raw string) (string, time.Time, error) {
	content := normalizeBotText(raw)
	if len(content) > maxBotMemoryBytes {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "bot memory is too long")
	}
	if !validBotMemoryID(botID) || d.cfg.Home == "" {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid bot id")
	}
	d.botFileMu.Lock()
	defer d.botFileMu.Unlock()
	return d.writeBotMemoryLocked(botID, content)
}

// appendBotMemory 在同一把 d.botFileMu 内完成「读取 → 列表归一与精确行去重 → 原子写盘」。
func (d *Daemon) appendBotMemory(botID, raw string) (string, time.Time, error) {
	note := normalizeBotText(raw)
	if note == "" {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "append text is required")
	}
	if !validBotMemoryID(botID) || d.cfg.Home == "" {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid bot id")
	}
	d.botFileMu.Lock()
	defer d.botFileMu.Unlock()
	cur, mod, err := d.readBotMemoryWithReaderLocked(botID, readBoundedBotFileStrict)
	if err != nil {
		if errors.Is(err, errBotFileTooLarge) {
			return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "bot memory is too long")
		}
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "read bot memory: %v", err)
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
	return d.writeBotMemoryLocked(botID, next)
}

func (d *Daemon) readBotSoulWithReaderLocked(botID string, reader func(string, int64) (string, time.Time, bool, error)) (string, time.Time, error) {
	path, ok := d.botSoulPath(botID)
	if !ok {
		return "", time.Time{}, nil
	}
	content, mod, _, err := reader(path, maxBotSoulBytes)
	return content, mod, err
}

func (d *Daemon) readBotSoul(botID string) (string, time.Time, error) {
	if d.cfg.Home == "" || !validBotMemoryID(botID) {
		return "", time.Time{}, nil
	}
	d.botFileMu.Lock()
	defer d.botFileMu.Unlock()
	return d.readBotSoulWithReaderLocked(botID, readBoundedBotFile)
}

func (d *Daemon) readBotSoulStrict(botID string) (string, time.Time, error) {
	if d.cfg.Home == "" || !validBotMemoryID(botID) {
		return "", time.Time{}, nil
	}
	d.botFileMu.Lock()
	defer d.botFileMu.Unlock()
	return d.readBotSoulWithReaderLocked(botID, readBoundedBotFileStrict)
}

func (d *Daemon) writeBotSoul(botID, raw string) (string, time.Time, error) {
	content := normalizeBotText(raw)
	if len(content) > maxBotSoulBytes {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "bot soul is too long")
	}
	path, ok := d.botSoulPath(botID)
	if !ok {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid bot id")
	}
	d.botFileMu.Lock()
	defer d.botFileMu.Unlock()
	mod, err := writeAtomicBotFile(path, ".soul-*", content)
	if err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save bot soul: %v", err)
	}
	return content, mod, nil
}

// deleteBotFiles 删除机器人对应的 bots/<id>/ 目录。
func (d *Daemon) deleteBotFiles(botID string) {
	if !validBotMemoryID(botID) || d.cfg.Home == "" {
		return
	}
	dir, ok := d.botDirPath(botID)
	d.botFileMu.Lock()
	if ok {
		_ = os.RemoveAll(dir)
	}
	d.botFileMu.Unlock()
}

// botSoulText 读取并裁剪机器人 SOUL.md 到安全注入长度；出错或为空时返回空串。
func (d *Daemon) botSoulText(botID string) string {
	if botID == "" {
		return ""
	}
	content, _, err := d.readBotSoul(botID)
	if err != nil || content == "" {
		return ""
	}
	if len(content) > maxBotSoulInjectBytes {
		content = trimUTF8Bytes(content, maxBotSoulInjectBytes)
	}
	return content
}

// botMemorySection 读取机器人长期记忆并按尾部优先裁剪到安全提示长度，供独立机器人终端、群聊、任务与定时共用。
func (d *Daemon) botMemorySection(botID string) string {
	if botID == "" {
		return ""
	}
	content, _, err := d.readBotMemory(botID)
	if err != nil || content == "" {
		return ""
	}
	if len(content) > maxBotMemoryInjectBytes {
		content = trimBotMemoryTailForInject(content, maxBotMemoryInjectBytes)
	}
	return "Bot Long-Term Memory (accumulated conventions & lessons for this bot):\n" + content
}

func (d *Daemon) resolveBotByParams(id, sel string) (store.Bot, error) {
	id = strings.TrimSpace(id)
	sel = strings.TrimSpace(sel)
	var (
		b   store.Bot
		err error
	)
	switch {
	case id != "":
		b, err = d.store.Bot(id)
		sel = id
	case sel != "":
		b, err = d.store.FindBot(sel)
	default:
		return store.Bot{}, rpc.Errorf(rpc.CodeBadRequest, "bot is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return store.Bot{}, rpc.Errorf(rpc.CodeNotFound, "bot %q not found", sel)
	}
	if err != nil {
		return store.Bot{}, rpc.Errorf(rpc.CodeInternal, "get bot: %v", err)
	}
	return b, nil
}

func (d *Daemon) botDocGet(ctx context.Context, raw json.RawMessage, label string, read func(string) (string, time.Time, error)) (any, error) {
	p, err := decodeRPC[botMemoryParams](raw)
	if err != nil {
		return nil, err
	}
	r, info, err := d.resolveBotForSelfOrParams(ctx, p.ID, p.Bot, p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	if info.Trust == store.TrustExternal && r.ID != info.BotID {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external session cannot read another bot's %s", label)
	}
	content, updatedAt, err := read(r.ID)
	if err != nil {
		if errors.Is(err, errBotFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "bot %s is too long", label)
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read bot %s: %v", label, err)
	}
	return newBotMemoryResult(r.ID, content, updatedAt, label == "memory"), nil
}

func (d *Daemon) botMemoryGet(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.botDocGet(ctx, raw, "memory", d.readBotMemoryStrict)
}

func (d *Daemon) botMemorySet(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[botMemoryParams](raw)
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
	r, callerInfo, err := d.resolveBotForSelfOrParams(ctx, p.ID, p.Bot, p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	if err := d.authorizeBotMemoryWrite(callerInfo, p.Self, r, mode, p.Content); err != nil {
		return nil, err
	}
	var (
		content   string
		updatedAt time.Time
	)
	if mode == "append" {
		content, updatedAt, err = d.appendBotMemory(r.ID, p.Content)
	} else {
		content, updatedAt, err = d.writeBotMemory(r.ID, p.Content)
	}
	if err != nil {
		return nil, err
	}
	return newBotMemoryResult(r.ID, content, updatedAt, true), nil
}

func (d *Daemon) botSoulGet(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.botDocGet(ctx, raw, "soul", d.readBotSoulStrict)
}

func (d *Daemon) botSoulSet(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[botMemoryParams](raw)
	if err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyBotMutation(ctx, p.Caller); err != nil {
		return nil, err
	}
	r, info, err := d.resolveBotForSelfOrParams(ctx, p.ID, p.Bot, p.Self, p.Caller)
	if err != nil {
		return nil, err
	}
	if info.Trust == store.TrustExternal {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external session cannot modify bot soul")
	}
	content, updatedAt, err := d.writeBotSoul(r.ID, p.Content)
	if err != nil {
		return nil, err
	}
	return newBotMemoryResult(r.ID, content, updatedAt, false), nil
}

// --- 机器人引用反查（bot.usage）与详情聚合（bot.detail）

type botScheduleUsage struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Expr    string `json:"expr,omitempty"`
	Enabled bool   `json:"enabled"`
}

type botLarkUsage struct {
	BotID    string `json:"botId,omitempty"`
	BotName  string `json:"botName"`
	ChatID   string `json:"chatId,omitempty"`
	ChatName string `json:"chatName,omitempty"`
	Label    string `json:"label"`
}

type botTerminalUsage struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Title       string `json:"title,omitempty"`
}

type botUsageResult struct {
	BotID           string                     `json:"botId"`
	Discussions     []store.BotDiscussionUsage `json:"discussions"`
	Schedules       []botScheduleUsage         `json:"schedules"`
	LarkBots        []botLarkUsage             `json:"larkBots"`
	Terminals       []botTerminalUsage         `json:"terminals"`
	DeleteBlockedBy []string                   `json:"deleteBlockedBy,omitempty"`
}

type botDetailResult struct {
	Bot             store.Bot      `json:"bot"`
	Soul            string         `json:"soul"`
	SoulBytes       int            `json:"soulBytes"`
	SoulUpdatedAt   time.Time      `json:"soulUpdatedAt,omitempty"`
	Memory          string         `json:"memory"`
	MemoryBytes     int            `json:"memoryBytes"`
	MemoryUpdatedAt time.Time      `json:"memoryUpdatedAt,omitempty"`
	Usage           botUsageResult `json:"usage"`
}

func (d *Daemon) collectBotUsage(botID string) (botUsageResult, error) {
	out := botUsageResult{
		BotID:       botID,
		Discussions: []store.BotDiscussionUsage{},
		Schedules:   []botScheduleUsage{},
		LarkBots:    []botLarkUsage{},
		Terminals:   []botTerminalUsage{},
	}
	if d.store != nil {
		if discs, err := d.store.DiscussionsReferencingBot(botID); err == nil && len(discs) > 0 {
			out.Discussions = discs
		}
		if scheds, err := d.store.SchedulesReferencingBot(botID); err == nil && len(scheds) > 0 {
			out.Schedules = make([]botScheduleUsage, 0, len(scheds))
			for _, sc := range scheds {
				name := cmp.Or(strings.TrimSpace(sc.Name), sc.ID)
				out.Schedules = append(out.Schedules, botScheduleUsage{
					ID:      sc.ID,
					Name:    name,
					Expr:    sc.Expr,
					Enabled: sc.Enabled,
				})
				out.DeleteBlockedBy = append(out.DeleteBlockedBy, "schedule:"+name)
			}
		}
	}
	if bots := d.larkBotUsages(botID); len(bots) > 0 {
		out.LarkBots = bots
		for _, b := range bots {
			out.DeleteBlockedBy = append(out.DeleteBlockedBy, "lark:"+b.Label)
		}
	}
	for _, s := range d.sessionsIn("") {
		if s == nil || !s.Running() || s.BotID != botID {
			continue
		}
		out.Terminals = append(out.Terminals, botTerminalUsage{
			ID:          s.ID,
			WorkspaceID: s.WorkspaceID,
			Title:       s.Title(),
		})
	}
	return out, nil
}

func (d *Daemon) decodeBotRef(raw json.RawMessage) (store.Bot, error) {
	var p struct {
		ID  string `json:"id,omitempty"`
		Bot string `json:"bot,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return store.Bot{}, err
	}
	return d.resolveBotByParams(p.ID, p.Bot)
}

func (d *Daemon) botUsage(_ context.Context, raw json.RawMessage) (any, error) {
	r, err := d.decodeBotRef(raw)
	if err != nil {
		return nil, err
	}
	return d.collectBotUsage(r.ID)
}

func (d *Daemon) botDetail(_ context.Context, raw json.RawMessage) (any, error) {
	r, err := d.decodeBotRef(raw)
	if err != nil {
		return nil, err
	}
	soul, soulAt, err := d.readBotSoulStrict(r.ID)
	if err != nil {
		if errors.Is(err, errBotFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "bot soul is too long")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read bot soul: %v", err)
	}
	mem, memAt, err := d.readBotMemoryStrict(r.ID)
	if err != nil {
		if errors.Is(err, errBotFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "bot memory is too long")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read bot memory: %v", err)
	}
	usage, err := d.collectBotUsage(r.ID)
	if err != nil {
		return nil, err
	}
	return botDetailResult{
		Bot:             r,
		Soul:            soul,
		SoulBytes:       len(soul),
		SoulUpdatedAt:   soulAt,
		Memory:          mem,
		MemoryBytes:     len(mem),
		MemoryUpdatedAt: memAt,
		Usage:           usage,
	}, nil
}
