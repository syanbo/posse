package desk

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"
)

// DisplayModeSpec 描述一块显示器的逻辑/像素分辨率与刷新率，用于模式匹配与断连安全还原。
type DisplayModeSpec struct {
	ID          int32   `json:"id"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	PixelWidth  int     `json:"pixelWidth"`
	PixelHeight int     `json:"pixelHeight"`
	RefreshRate float64 `json:"refreshRate"`
	Usable      bool    `json:"-"`
}

// Matches 判断两个显示模式是否在逻辑分辨率、像素分辨率与刷新率上一致。
func (m DisplayModeSpec) Matches(other DisplayModeSpec) bool {
	return m.Width == other.Width &&
		m.Height == other.Height &&
		m.PixelWidth == other.PixelWidth &&
		m.PixelHeight == other.PixelHeight &&
		math.Abs(m.RefreshRate-other.RefreshRate) < 0.05
}

// VirtualDisplaySpec 指定要创建或调整的原生虚拟显示器参数。
// Width/Height 为 0 表示销毁虚拟显示器。
type VirtualDisplaySpec struct {
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	HiDPI       bool    `json:"hiDPI"`
	RefreshRate float64 `json:"refreshRate,omitempty"`
	Primary     bool    `json:"primary,omitempty"`
}

// NormalizedRefreshRate 返回规范化后的虚拟屏刷新率（默认 60Hz，支持最高 120Hz）。
func (v VirtualDisplaySpec) NormalizedRefreshRate() float64 {
	if v.RefreshRate <= 0 {
		return 60.0
	}
	if v.RefreshRate < 30 {
		return 30.0
	}
	if v.RefreshRate > 120 {
		return 120.0
	}
	return v.RefreshRate
}

// Validate 检查虚拟显示器尺寸与刷新率是否在 macOS CoreGraphics 合法范围内。
func (v VirtualDisplaySpec) Validate() error {
	if v.Width == 0 && v.Height == 0 {
		return nil
	}
	limit := 8192
	if v.HiDPI {
		limit = 4096
	}
	if v.Width < 320 || v.Height < 200 || v.Width > limit || v.Height > limit {
		return errors.New("desk: virtual display dimensions out of range")
	}
	if v.RefreshRate != 0 && (v.RefreshRate < 30 || v.RefreshRate > 120 || math.IsNaN(v.RefreshRate) || math.IsInf(v.RefreshRate, 0)) {
		return errors.New("desk: virtual display refresh rate out of range")
	}
	return nil
}

// DisplayOrigin 记录一台物理显示器在临时提升虚拟屏为主屏前的原始全局坐标与逻辑宽度，
// 供旋转重算无重叠平移量与关闭/退出时精确还原多屏排布。
type DisplayOrigin struct {
	ID    uint32
	X     int32
	Y     int32
	Width int32
}

// ComputePrimaryShiftOrigins 计算将虚拟屏设为 (0,0) 主屏后，全部物理屏保持相对位置且不与虚拟屏重叠的新坐标。
func ComputePrimaryShiftOrigins(virtualWidth int, orig []DisplayOrigin) []DisplayOrigin {
	if len(orig) == 0 {
		return nil
	}
	minX := orig[0].X
	for _, d := range orig[1:] {
		if d.X < minX {
			minX = d.X
		}
	}
	shift := int32(virtualWidth)
	if shift < 320 {
		shift = 320
	}
	out := make([]DisplayOrigin, len(orig))
	for i, d := range orig {
		out[i] = DisplayOrigin{
			ID:    d.ID,
			X:     d.X - minX + shift,
			Y:     d.Y,
			Width: d.Width,
		}
	}
	return out
}

// ComputeNonPrimaryVirtualX 计算取消主屏、恢复物理屏原始坐标后，将虚拟屏摆放在全部物理屏最右侧的 X 坐标。
func ComputeNonPrimaryVirtualX(orig []DisplayOrigin) int32 {
	if len(orig) == 0 {
		return 1920
	}
	maxRight := orig[0].X + orig[0].Width
	for _, d := range orig[1:] {
		if r := d.X + d.Width; r > maxRight {
			maxRight = r
		}
	}
	return maxRight
}

// ComputeMovedWindowFrame 计算将窗口移入目标虚拟屏后的合适位置与尺寸（保留顶部菜单栏与内边距，超宽超高自动收窄）。
func ComputeMovedWindowFrame(dispX, dispY, dispW, dispH, winW, winH float64) (x, y, w, h float64) {
	const (
		menuBarTop = 28.0
		inset      = 12.0
	)
	availW := math.Max(200, dispW-inset*2)
	availH := math.Max(160, dispH-menuBarTop-inset*2)
	w = winW
	h = winH
	if w <= 0 || w > availW {
		w = availW
	}
	if h <= 0 || h > availH {
		h = availH
	}
	x = dispX + math.Max(inset, (dispW-w)/2)
	y = dispY + menuBarTop + math.Max(inset, (dispH-menuBarTop-h)/2)
	return x, y, w, h
}

// MatchModeRequest 将指定物理屏或虚拟屏切换到目标逻辑分辨率与 HiDPI 比例。
type MatchModeRequest struct {
	Display uint32 `json:"display"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	HiDPI   bool   `json:"hiDPI"`
}

// RestoreModeRequest 还原指定显示器（0 表示全部已修改物理屏）的原始分辨率。
type RestoreModeRequest struct {
	Display         uint32 `json:"display"`
	OnlyIfUnchanged bool   `json:"onlyIfUnchanged"`
}

// SelectMatchingDisplayMode 从显示器可用模式中选出最匹配目标逻辑分辨率与 HiDPI 比例的模式。
func SelectMatchingDisplayMode(candidates []DisplayModeSpec, width, height int, hiDPI bool, currentRate float64) (DisplayModeSpec, bool) {
	if width <= 0 || height <= 0 {
		return DisplayModeSpec{}, false
	}
	scale := 1
	if hiDPI {
		scale = 2
	}
	var matched []DisplayModeSpec
	for _, c := range candidates {
		if !c.Usable {
			continue
		}
		if c.Width == width && c.Height == height &&
			c.PixelWidth == width*scale && c.PixelHeight == height*scale {
			matched = append(matched, c)
		}
	}
	if len(matched) == 0 {
		return DisplayModeSpec{}, false
	}
	// 优先精确匹配当前刷新率，否则取与偏好刷新率（至少 60Hz）最接近者。
	for _, c := range matched {
		if currentRate > 0 && math.Abs(c.RefreshRate-currentRate) < 0.1 {
			return c, true
		}
	}
	pref := currentRate
	if pref <= 0 {
		pref = 60
	}
	best := matched[0]
	bestDiff := math.Abs(best.RefreshRate - pref)
	for _, c := range matched[1:] {
		diff := math.Abs(c.RefreshRate - pref)
		if diff < bestDiff {
			best = c
			bestDiff = diff
		}
	}
	return best, true
}

// ShouldRestore 判断是否应把显示器从 current 还原回 original。
// 当 onlyIfUnchanged 为 true 且用户期间在系统设置里把模式改成了其他值（current != applied）时，绝不覆盖。
func ShouldRestore(current, original, applied DisplayModeSpec, onlyIfUnchanged bool) bool {
	if original.Matches(current) {
		return false
	}
	if onlyIfUnchanged && applied.Width > 0 && !applied.Matches(current) {
		return false
	}
	return true
}

type displayRestoreEntry struct {
	Original DisplayModeSpec `json:"original"`
	Applied  DisplayModeSpec `json:"applied"`
}

type displayRestoreFile struct {
	Version int                            `json:"version"`
	Modes   map[string]displayRestoreEntry `json:"modes"`
}

// DisplayRestoreStore 将 Match Screen 改动前的原始分辨率持久化到 $POSSE_HOME/desk-display-restore.json，
// 保障采集子进程异常重启或断连后仍可安全还原物理屏模式。
type DisplayRestoreStore struct {
	mu   sync.Mutex
	path string
}

func NewDisplayRestoreStore(home string) *DisplayRestoreStore {
	if home == "" {
		return &DisplayRestoreStore{}
	}
	return &DisplayRestoreStore{path: filepath.Join(home, "desk-display-restore.json")}
}

func (s *DisplayRestoreStore) loadLocked() displayRestoreFile {
	f := displayRestoreFile{Version: 1, Modes: map[string]displayRestoreEntry{}}
	if s.path == "" {
		return f
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return f
	}
	var loaded displayRestoreFile
	if json.Unmarshal(b, &loaded) == nil && loaded.Modes != nil {
		f.Modes = loaded.Modes
	}
	return f
}

func (s *DisplayRestoreStore) saveLocked(f displayRestoreFile) error {
	if s.path == "" {
		return nil
	}
	if len(f.Modes) == 0 {
		err := os.Remove(s.path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".desk-display-restore-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, s.path)
}

// Record 保存某台显示器的原始模式与本次应用模式；连续多次 Match 保留最早的 Original 不被覆盖。
func (s *DisplayRestoreStore) Record(key string, original, applied DisplayModeSpec) error {
	if key == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.loadLocked()
	entry := f.Modes[key]
	if entry.Original.Width == 0 {
		entry.Original = original
	}
	entry.Applied = applied
	f.Modes[key] = entry
	return s.saveLocked(f)
}

func (s *DisplayRestoreStore) Get(key string) (original, applied DisplayModeSpec, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.loadLocked()
	entry, ok := f.Modes[key]
	return entry.Original, entry.Applied, ok
}

func (s *DisplayRestoreStore) All() map[string]displayRestoreEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.loadLocked()
	out := make(map[string]displayRestoreEntry, len(f.Modes))
	for k, v := range f.Modes {
		out[k] = v
	}
	return out
}

func (s *DisplayRestoreStore) Clear(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.loadLocked()
	delete(f.Modes, key)
	return s.saveLocked(f)
}
