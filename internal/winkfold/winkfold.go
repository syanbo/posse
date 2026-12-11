// Package winkfold 内置 @winkfold/avatars (v2.1.0, MIT) 全部 6 套共 118 个静态 SVG 头像，
// 提供统一的 wf:<pack>/<slug> 引用解析、按 ID 确定性分配与随机挑选，供桌面端、服务端与 CLI 共用。
package winkfold

import (
	"embed"
	"math/rand/v2"
	"strings"
)

//go:embed assets/*/*.svg
var assetsFS embed.FS

// RefPrefix 是内置 Winkfold 头像在存储与协议中的统一前缀（形如 wf:blocks/cheeky-bleb）。
const RefPrefix = "wf:"

// Pack 是 Winkfold 风格套系标识。
type Pack string

const (
	PackDoodles  Pack = "doodles"
	PackBlocks   Pack = "blocks"
	PackProfiles Pack = "profiles"
	PackBloom    Pack = "bloom"
	PackStamps   Pack = "stamps"
	PackPixels   Pack = "pixels"
)

// Packs 按界面展示顺序返回全部 6 套风格。
var Packs = []Pack{
	PackDoodles,
	PackBlocks,
	PackProfiles,
	PackBloom,
	PackStamps,
	PackPixels,
}

// 各对象类型的默认套系：未自定义头像时按对象 ID 确定性映射到对应套系。
const (
	DefaultPackBot     = PackBlocks
	DefaultPackPerson  = PackProfiles
	DefaultPackHost    = PackStamps
	DefaultPackProject = PackDoodles
)

// Item 描述一个内置 Winkfold 头像条目。
type Item struct {
	ID        string // 例如 "blocks/cheeky-bleb"
	Pack      Pack
	Slug      string
	Name      string
	DefaultBg string
}

// Ref 返回可持久化存储的引用字符串（如 "wf:blocks/cheeky-bleb"）。
func (it Item) Ref() string {
	if it.ID == "" {
		return ""
	}
	return RefPrefix + it.ID
}

var (
	byID   map[string]Item
	byPack map[Pack][]Item
)

func init() {
	byID = make(map[string]Item, len(catalog))
	byPack = make(map[Pack][]Item, len(Packs))
	for _, it := range catalog {
		byID[it.ID] = it
		byPack[it.Pack] = append(byPack[it.Pack], it)
	}
}

// All 返回全部 118 个内置头像（返回副本切片，防止调用方误改）。
func All() []Item {
	out := make([]Item, len(catalog))
	copy(out, catalog)
	return out
}

// InPack 返回指定套系的全部内置头像。
func InPack(p Pack) []Item {
	src := byPack[p]
	out := make([]Item, len(src))
	copy(out, src)
	return out
}

// Lookup 按裸 ID（如 "blocks/cheeky-bleb"）查找条目。
func Lookup(id string) (Item, bool) {
	it, ok := byID[strings.TrimSpace(id)]
	return it, ok
}

// ParseRef 解析 "wf:<pack>/<slug>" 引用，合法时返回对应条目。
func ParseRef(ref string) (Item, bool) {
	id, ok := strings.CutPrefix(strings.TrimSpace(ref), RefPrefix)
	if !ok {
		return Item{}, false
	}
	return Lookup(id)
}

// ValidRef 判断字符串是否为合法的内置 Winkfold 头像引用。
func ValidRef(ref string) bool {
	_, ok := ParseRef(ref)
	return ok
}

// Default 按确定性 FNV-1a 32-bit 哈希把 seed 映射到指定套系中的固定头像。
// 算法与手机端 Dart 实现严格一致，确保同一 ID 在双端展示同一个默认头像。
func Default(p Pack, seed string) Item {
	items := byPack[p]
	if len(items) == 0 {
		items = catalog
	}
	idx := fnv1a32(strings.TrimSpace(seed)) % uint32(len(items))
	return items[idx]
}

// Resolve 优先解析 ref（wf:...），不合法或为空时按 (pack, seed) 返回确定性默认头像。
func Resolve(ref string, p Pack, seed string) Item {
	if it, ok := ParseRef(ref); ok {
		return it
	}
	return Default(p, seed)
}

// Random 从指定套系（为空则从全部 118 个）随机返回一个不等于 excludeRef 的头像。
func Random(p Pack, excludeRef string) Item {
	items := byPack[p]
	if len(items) == 0 {
		items = catalog
	}
	if len(items) == 1 {
		return items[0]
	}
	excludeID, _ := strings.CutPrefix(strings.TrimSpace(excludeRef), RefPrefix)
	idx := rand.IntN(len(items))
	if items[idx].ID == excludeID {
		idx = (idx + 1 + rand.IntN(len(items)-1)) % len(items)
	}
	return items[idx]
}

// SVGBytes 读取指定条目（支持裸 ID 或 wf:... 引用）的静态 SVG 字节。
func SVGBytes(idOrRef string) ([]byte, bool) {
	id := strings.TrimSpace(idOrRef)
	if stripped, ok := strings.CutPrefix(id, RefPrefix); ok {
		id = stripped
	}
	it, ok := byID[id]
	if !ok {
		return nil, false
	}
	b, err := assetsFS.ReadFile("assets/" + string(it.Pack) + "/" + it.Slug + ".svg")
	if err != nil {
		return nil, false
	}
	return b, true
}

// fnv1a32 是与 Dart 端逐字节一致的 32 位 FNV-1a 哈希。
func fnv1a32(s string) uint32 {
	const (
		offset32 uint32 = 2166136261
		prime32  uint32 = 16777619
	)
	h := offset32
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= prime32
	}
	return h
}
