// Package vt binds libghostty-vt, the terminal emulator of Ghostty, which
// it loads at run time through purego: no cgo. It mirrors the structs of
// the C API it passes, checks them against the layouts the library
// describes (ghostty_type_json) as it loads, and reads packed cells by the
// bit positions the library reports, so that a library of another version
// fails to load instead of corrupting memory.
//
// Nothing here is safe for concurrent use: callers serialize the calls on a
// Terminal and on what is made from it.
package vt

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

var lib struct {
	mu     sync.Mutex
	loaded bool
	err    error
}

// Symbols called with integer and pointer arguments only, through call.
var (
	fnTerminalNew, fnTerminalFree, fnTerminalResize, fnTerminalSet, fnTerminalGet,
	fnTerminalVTWrite, fnTerminalCompress, fnTerminalCompressionActivity uintptr

	fnFree uintptr

	fnGridRefHyperlinkURI, fnGridRefGraphemes, fnGridRefCell, fnTypeJSON, fnFormatterFormatAlloc, fnFormatterFree uintptr

	// posse 的快照序列化另外用到的（snapshot.go）
	fnGridRefStyle, fnGridRefRow, fnRowDataGet uintptr

	// Kitty 图形协议与 PNG 解码回调（images.go）
	fnKittyGet, fnKittyImage, fnKittyImageGet, fnPlacementIteratorNew, fnPlacementIteratorFree,
	fnPlacementNext, fnPlacementGet, fnPlacementRenderInfo, fnSysSet, fnAlloc uintptr

	// Bound with registerFunc below: they take structs or floats.
	fnTerminalGridRef, fnFormatterTerminalNew uintptr
)

// Functions taking structs or floats by value, which purego passes as the
// platform's C ABI does.
var (
	terminalGridRef      func(t uintptr, p point, out *GridRef) int32
	formatterTerminalNew func(alloc uintptr, out *uintptr, t uintptr, opts formatterOptions) int32
)

var symbols = []struct {
	name string
	addr *uintptr
}{
	{"ghostty_terminal_new", &fnTerminalNew},
	{"ghostty_terminal_free", &fnTerminalFree},
	{"ghostty_terminal_resize", &fnTerminalResize},
	{"ghostty_terminal_set", &fnTerminalSet},
	{"ghostty_terminal_get", &fnTerminalGet},
	{"ghostty_terminal_vt_write", &fnTerminalVTWrite},
	{"ghostty_terminal_compress", &fnTerminalCompress},
	{"ghostty_terminal_compression_activity", &fnTerminalCompressionActivity},
	{"ghostty_terminal_grid_ref", &fnTerminalGridRef},
	{"ghostty_free", &fnFree},
	{"ghostty_grid_ref_hyperlink_uri", &fnGridRefHyperlinkURI},
	{"ghostty_grid_ref_graphemes", &fnGridRefGraphemes},
	{"ghostty_grid_ref_cell", &fnGridRefCell},
	{"ghostty_grid_ref_style", &fnGridRefStyle},
	{"ghostty_grid_ref_row", &fnGridRefRow},
	{"ghostty_row_get", &fnRowDataGet},
	{"ghostty_type_json", &fnTypeJSON},
	{"ghostty_formatter_terminal_new", &fnFormatterTerminalNew},
	{"ghostty_formatter_format_alloc", &fnFormatterFormatAlloc},
	{"ghostty_formatter_free", &fnFormatterFree},
	{"ghostty_kitty_graphics_get", &fnKittyGet},
	{"ghostty_kitty_graphics_image", &fnKittyImage},
	{"ghostty_kitty_graphics_image_get", &fnKittyImageGet},
	{"ghostty_kitty_graphics_placement_iterator_new", &fnPlacementIteratorNew},
	{"ghostty_kitty_graphics_placement_iterator_free", &fnPlacementIteratorFree},
	{"ghostty_kitty_graphics_placement_next", &fnPlacementNext},
	{"ghostty_kitty_graphics_placement_get", &fnPlacementGet},
	{"ghostty_kitty_graphics_placement_render_info", &fnPlacementRenderInfo},
	{"ghostty_sys_set", &fnSysSet},
	{"ghostty_alloc", &fnAlloc},
}

// Load loads the library at path. Only the first call loads one: later
// calls report how it went, whatever their path.
func Load(path string) error {
	lib.mu.Lock()
	defer lib.mu.Unlock()
	if lib.loaded || lib.err != nil {
		return lib.err
	}
	lib.err = load(path)
	lib.loaded = lib.err == nil
	return lib.err
}

func load(path string) error {
	h, err := open(path)
	if err != nil {
		return fmt.Errorf("loading %s: %w", path, err)
	}
	for _, s := range symbols {
		if *s.addr, err = sym(h, s.name); err != nil {
			return fmt.Errorf("%s is not a libghostty-vt this package binds: %w", path, err)
		}
	}
	if err := checkLayouts(); err != nil {
		return fmt.Errorf("%s is not a libghostty-vt this package binds: %w", path, err)
	}
	registerFunc(&terminalGridRef, fnTerminalGridRef)
	registerFunc(&formatterTerminalNew, fnFormatterTerminalNew)
	makeCallbacks()
	decodePNG()
	return nil
}

// Loaded reports whether Load succeeded.
func Loaded() bool {
	lib.mu.Lock()
	defer lib.mu.Unlock()
	return lib.loaded
}

// Result is a GhosttyResult other than GHOSTTY_SUCCESS.
type Result int32

const (
	success     Result = 0
	OutOfMemory Result = -1
	Invalid     Result = -2
	OutOfSpace  Result = -3
	NoValue     Result = -4
	IOError     Result = -5
	Exceeded    Result = -6
	Rejected    Result = -7
)

func (r Result) Error() string {
	switch r {
	case OutOfMemory:
		return "libghostty-vt: out of memory"
	case Invalid:
		return "libghostty-vt: invalid value"
	case OutOfSpace:
		return "libghostty-vt: out of space"
	case NoValue:
		return "libghostty-vt: no value"
	case IOError:
		return "libghostty-vt: I/O error"
	case Exceeded:
		return "libghostty-vt: limit exceeded"
	case Rejected:
		return "libghostty-vt: rejected"
	}
	return fmt.Sprintf("libghostty-vt: error %d", int32(r))
}

// result converts what a function returning GhosttyResult returned.
func result(r uintptr) error {
	if v := Result(int32(r)); v != success {
		return v
	}
	return nil
}

// ok reports whether a function returning GhosttyResult succeeded.
func ok(r uintptr) bool { return int32(r) == 0 }

// cbool reads a C bool returned in a register, whose upper bits are
// undefined.
func cbool(r uintptr) bool { return byte(r) != 0 }

// mem converts an address the library gave into a pointer.
func mem(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

// goString copies a string the library owns.
func goString(p, n uintptr) string {
	if p == 0 || n == 0 {
		return ""
	}
	return string(unsafe.Slice((*byte)(mem(p)), n))
}

// cStringAt copies a NUL-terminated string the library owns.
func cStringAt(p uintptr) string {
	n := uintptr(0)
	for *(*byte)(unsafe.Add(mem(p), n)) != 0 {
		n++
	}
	return goString(p, n)
}

// cell is the layout of the packed GhosttyCell, from the manifest.
var cell struct {
	tag, codepoint, styleID, wide, hyperlink bitField
	// paletteIndex, r, g and b are the content of cells holding only a
	// background color.
	paletteIndex, r, g, b bitField
}

type bitField struct{ lsb, width uint }

func (f bitField) of(v uint64) uint64 { return v >> f.lsb & (1<<f.width - 1) }

// manifest is what ghostty_type_json describes.
type manifest struct {
	ABI struct {
		PointerSize int `json:"pointer_size"`
	} `json:"abi"`
	Types map[string]typeInfo `json:"types"`
}

type typeInfo struct {
	Kind   string               `json:"kind"`
	Size   uintptr              `json:"size"`
	Fields map[string]fieldInfo `json:"fields"`
	Bits   map[string]bitInfo   `json:"bits"`
	Values map[string]int64     `json:"values"`
}

// enums are values of enums this package hardcodes, which the manifest
// must agree with.
var enums = []struct {
	typ, name string
	value     int64
}{
	{"GhosttyTerminalData", "KITTY_GRAPHICS", dataKittyGraphics},
	{"GhosttyKittyGraphicsPlacementData", "Z", placementZ},
	{"GhosttyKittyGraphicsImageData", "GENERATION", imageGeneration},
	{"GhosttyKittyImageFormat", "GRAY", int64(ImageGray)},
	{"GhosttySysOption", "DECODE_PNG", sysDecodePNG},
	{"GhosttyCellWide", "SPACER_HEAD", int64(SpacerHead)},
	{"GhosttyStyleColorTag", "RGB", colorRGB},
	// 快照的 sgr 直接把下划线样式值写成 SGR 4:n 的参数
	{"GhosttySgrUnderline", "DASHED", 5},
	{"GhosttyPointTag", "VIEWPORT", 1},
	// 剪贴板写入一律回「拒绝」（terminal.go 的 cbClipboardWrite）
	{"GhosttyClipboardWriteResult", "DENIED", 1},
}

type fieldInfo struct {
	Offset uintptr `json:"offset"`
}

type bitInfo struct {
	LSB   uint                `json:"lsb"`
	Width uint                `json:"width"`
	Arms  map[string]*bitArms `json:"arms"`
}

type bitArms struct {
	Bits map[string]bitInfo `json:"bits"`
}

// layout is a struct this package mirrors: its size and the offsets of
// its fields as Go lays them out.
type layout struct {
	size   uintptr
	fields map[string]uintptr
}

// checkLayouts compares the structs of this package with the layouts the
// library reports, and reads the bit positions of packed cells.
func checkLayouts() error {
	p := call(fnTypeJSON)
	if p == 0 {
		return errors.New("no type manifest")
	}
	var m manifest
	if err := json.Unmarshal([]byte(cStringAt(p)), &m); err != nil {
		return fmt.Errorf("type manifest: %w", err)
	}
	return m.check()
}

func (m *manifest) check() error {
	if m.ABI.PointerSize != int(unsafe.Sizeof(uintptr(0))) {
		return fmt.Errorf("built for %d-byte pointers", m.ABI.PointerSize)
	}
	for name, want := range layouts() {
		t, ok := m.Types[name]
		if !ok {
			return fmt.Errorf("no type %s", name)
		}
		if t.Size != want.size {
			return fmt.Errorf("%s is %d bytes, not %d", name, t.Size, want.size)
		}
		for field, off := range want.fields {
			f, ok := t.Fields[field]
			if !ok {
				return fmt.Errorf("%s has no field %s", name, field)
			}
			if f.Offset != off {
				return fmt.Errorf("%s.%s is at %d, not %d", name, field, f.Offset, off)
			}
		}
	}
	for _, e := range enums {
		if v, ok := m.Types[e.typ].Values[e.name]; !ok || v != e.value {
			return fmt.Errorf("%s %s is not %d", e.typ, e.name, e.value)
		}
	}
	c, ok := m.Types["GhosttyCell"]
	if !ok || c.Kind != "packed" || c.Size != 8 {
		return errors.New("GhosttyCell is not a packed 64-bit value")
	}
	var errs []error
	field := func(dst *bitField, name string) {
		b, ok := c.Bits[name]
		if !ok {
			errs = append(errs, fmt.Errorf("GhosttyCell has no %s", name))
		}
		*dst = bitField{b.LSB, b.Width}
	}
	arm := func(dst *bitField, tag, name string) {
		content := c.Bits["content"]
		a := content.Arms[tag]
		if a == nil {
			errs = append(errs, fmt.Errorf("GhosttyCell content has no %s", tag))
			return
		}
		b, ok := a.Bits[name]
		if !ok {
			errs = append(errs, fmt.Errorf("GhosttyCell content has no %s.%s", tag, name))
		}
		*dst = bitField{content.LSB + b.LSB, b.Width}
	}
	field(&cell.tag, "content_tag")
	field(&cell.styleID, "style_id")
	field(&cell.wide, "wide")
	field(&cell.hyperlink, "hyperlink")
	arm(&cell.codepoint, "CODEPOINT", "codepoint")
	arm(&cell.paletteIndex, "BG_COLOR_PALETTE", "index")
	arm(&cell.r, "BG_COLOR_RGB", "r")
	arm(&cell.g, "BG_COLOR_RGB", "g")
	arm(&cell.b, "BG_COLOR_RGB", "b")
	return errors.Join(errs...)
}
