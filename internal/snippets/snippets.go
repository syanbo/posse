package snippets

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"posse/locales"
)

const (
	FileName       = "snippets.json"
	BackupFileName = "snippets.json.bak"
	CurrentVersion = 2
)

var (
	ErrEmptyText = errors.New("snippet text is required")
	ErrNotFound  = errors.New("snippet not found")
)

// Item 是一条可复用的常用提示词片段。
type Item struct {
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Text   string `json:"text"`
	Pinned bool   `json:"pinned,omitempty"`
}

// File 是 snippets.json 的磁盘存储结构（兼容 version 1 读取，写盘统一 version 2）。
type File struct {
	Version int    `json:"version"`
	Rev     int64  `json:"rev,omitempty"`
	Items   []Item `json:"items"`
}

// ListResult 是查询常用片段时的完整状态快照。
type ListResult struct {
	Rev         int64  `json:"rev"`
	Items       []Item `json:"items"`
	FromDefault bool   `json:"fromDefault,omitempty"`
	Corrupt     bool   `json:"corrupt,omitempty"`
	LoadErr     string `json:"loadErr,omitempty"`
}

// MutateResult 是保存、删除或排序后的权威列表结果。
type MutateResult struct {
	Rev   int64  `json:"rev"`
	Item  *Item  `json:"item,omitempty"`
	Items []Item `json:"items"`
}

// NewID 生成形如 sn_<12hex> 的唯一片段 ID。
func NewID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return "sn_" + hex.EncodeToString(buf[:])
}

// DefaultItems 返回按语言本地化的 3 条默认预置片段。
func DefaultItems(l locales.Messages) []Item {
	return []Item{
		{
			ID:    "default_review",
			Title: l.SnippetsDefaultReviewTitle(),
			Text:  l.SnippetsDefaultReviewText(),
		},
		{
			ID:    "default_restate",
			Title: l.SnippetsDefaultRestateTitle(),
			Text:  l.SnippetsDefaultRestateText(),
		},
		{
			ID:    "default_summary",
			Title: l.SnippetsDefaultSummaryTitle(),
			Text:  l.SnippetsDefaultSummaryText(),
		},
	}
}

// MessagesFor 按 locale 字符串解析本地化文案，空值默认回退中文。
func MessagesFor(locale string) locales.Messages {
	loc := strings.TrimSpace(locale)
	if loc == "" {
		loc = "zh-Hans"
	}
	return locales.In(loc)
}

func Path(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, FileName)
}

func BackupPath(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, BackupFileName)
}

// NormalizeOrder 保持置顶项在普通项之前，组内维持原有相对顺序。
func NormalizeOrder(items []Item) []Item {
	if len(items) == 0 {
		return []Item{}
	}
	out := make([]Item, 0, len(items))
	for _, it := range items {
		if it.Pinned {
			out = append(out, it)
		}
	}
	for _, it := range items {
		if !it.Pinned {
			out = append(out, it)
		}
	}
	return out
}

// LoadDetail 从 home/snippets.json 读取片段列表；文件不存在时返回本地化默认片段（fromDefault=true）且不落盘。
func LoadDetail(home string, l locales.Messages) (items []Item, rev int64, fromDefault bool, err error) {
	path := Path(home)
	if path == "" {
		return DefaultItems(l), 0, true, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultItems(l), 0, true, nil
		}
		return nil, 0, false, err
	}
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, 0, false, err
	}
	out := make([]Item, 0, len(f.Items))
	seen := make(map[string]bool, len(f.Items))
	for _, it := range f.Items {
		text := strings.TrimSpace(it.Text)
		if text == "" {
			continue
		}
		id := strings.TrimSpace(it.ID)
		if id == "" || seen[id] {
			id = NewID()
		}
		seen[id] = true
		out = append(out, Item{
			ID:     id,
			Title:  strings.TrimSpace(it.Title),
			Text:   text,
			Pinned: it.Pinned,
		})
	}
	rev = f.Rev
	if rev <= 0 {
		rev = 1
	}
	return NormalizeOrder(out), rev, false, nil
}

// WriteAtomic0600 以 0600 权限同目录原子写入文件。
func WriteAtomic0600(path string, data []byte) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// BackupCorrupt 将损坏的 snippets.json 原子备份为 snippets.json.bak。
func BackupCorrupt(home string) error {
	src := Path(home)
	dst := BackupPath(home)
	if src == "" || dst == "" {
		return nil
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return WriteAtomic0600(dst, raw)
}

// Save 规范化顺序后以 version 2 原子写入 snippets.json。
func Save(home string, rev int64, items []Item) error {
	path := Path(home)
	if path == "" {
		return nil
	}
	if rev <= 0 {
		rev = 1
	}
	norm := NormalizeOrder(items)
	data, err := json.MarshalIndent(File{
		Version: CurrentVersion,
		Rev:     rev,
		Items:   norm,
	}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return WriteAtomic0600(path, data)
}

// Upsert 新建或更新单条片段。
// 已落盘状态下按非空 id 更新但列表无此 id 时返回 ErrNotFound，防止多端并发复活已删片段。
func Upsert(items []Item, fromDefault bool, id, title, text string, pinned bool) ([]Item, Item, error) {
	cleanText := strings.TrimSpace(text)
	if cleanText == "" {
		return nil, Item{}, ErrEmptyText
	}
	cleanTitle := strings.TrimSpace(title)
	cleanID := strings.TrimSpace(id)
	cur := NormalizeOrder(slices.Clone(items))

	if cleanID == "" {
		item := Item{
			ID:     NewID(),
			Title:  cleanTitle,
			Text:   cleanText,
			Pinned: pinned,
		}
		next := insertAtGroupHead(cur, item)
		return next, item, nil
	}

	idx := -1
	for i := range cur {
		if cur[i].ID == cleanID {
			idx = i
			break
		}
	}
	if idx < 0 {
		if !fromDefault {
			return nil, Item{}, ErrNotFound
		}
		item := Item{
			ID:     cleanID,
			Title:  cleanTitle,
			Text:   cleanText,
			Pinned: pinned,
		}
		next := insertAtGroupHead(cur, item)
		return next, item, nil
	}

	prevPinned := cur[idx].Pinned
	updated := Item{
		ID:     cleanID,
		Title:  cleanTitle,
		Text:   cleanText,
		Pinned: pinned,
	}
	if prevPinned == pinned {
		cur[idx] = updated
		return NormalizeOrder(cur), updated, nil
	}
	cur = append(cur[:idx], cur[idx+1:]...)
	next := insertAtGroupHead(cur, updated)
	return next, updated, nil
}

func insertAtGroupHead(items []Item, item Item) []Item {
	var pinned, normal []Item
	for _, it := range items {
		if it.Pinned {
			pinned = append(pinned, it)
		} else {
			normal = append(normal, it)
		}
	}
	if item.Pinned {
		pinned = append([]Item{item}, pinned...)
	} else {
		normal = append([]Item{item}, normal...)
	}
	out := make([]Item, 0, len(pinned)+len(normal))
	out = append(out, pinned...)
	out = append(out, normal...)
	return out
}

// Delete 按 ID 删除片段。
func Delete(items []Item, id string) ([]Item, bool) {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return NormalizeOrder(slices.Clone(items)), false
	}
	out := make([]Item, 0, len(items))
	removed := false
	for _, it := range items {
		if it.ID == cleanID {
			removed = true
			continue
		}
		out = append(out, it)
	}
	return NormalizeOrder(out), removed
}

// Reorder 按 ids 重排片段顺序；可选 pinnedIDs 非 nil 时同步更新各条目置顶态（用于跨组拖拽）。
// 未出现在 ids 中的并发新增条目保留在对应分组首位，避免被旧快照拖拽挤到末尾。
func Reorder(items []Item, ids []string, pinnedIDs []string, hasPinned bool) []Item {
	byID := make(map[string]Item, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	var pinSet map[string]bool
	if hasPinned {
		pinSet = make(map[string]bool, len(pinnedIDs))
		for _, pid := range pinnedIDs {
			pinSet[strings.TrimSpace(pid)] = true
		}
	}

	seen := make(map[string]bool, len(ids))
	ordered := make([]Item, 0, len(items))
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		it, ok := byID[id]
		if !ok {
			continue
		}
		seen[id] = true
		if hasPinned {
			it.Pinned = pinSet[id]
		}
		ordered = append(ordered, it)
	}

	// 并发新增条目未在本次 ids 中出现，放到对应分组首位并维持其相对顺序。
	var extra []Item
	for _, it := range items {
		if !seen[it.ID] {
			extra = append(extra, it)
		}
	}
	combined := make([]Item, 0, len(extra)+len(ordered))
	combined = append(combined, extra...)
	combined = append(combined, ordered...)
	return NormalizeOrder(combined)
}

// Move 在所属分组（置顶组或普通组）内将 id 移动 delta 位（-1 上移，+1 下移）。
func Move(items []Item, id string, delta int) ([]Item, bool) {
	if delta == 0 {
		return NormalizeOrder(slices.Clone(items)), false
	}
	cur := NormalizeOrder(slices.Clone(items))
	idx := -1
	for i := range cur {
		if cur[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return cur, false
	}
	target := idx + delta
	if target < 0 || target >= len(cur) || cur[target].Pinned != cur[idx].Pinned {
		return cur, false
	}
	cur[idx], cur[target] = cur[target], cur[idx]
	return cur, true
}
