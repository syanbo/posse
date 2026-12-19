package vt

import (
	"bytes"
	"fmt"
	"image"
	"slices"
	"strconv"
	"unicode/utf8"
	"unsafe"
)

// DifferentTextColors compares the foreground styles of two viewport cells.
func (t *Terminal) DifferentTextColors(a, b image.Point) bool {
	colorAt := func(p image.Point) (styleColor, bool) {
		ref, found := t.CellAt(p.X, p.Y)
		if !found {
			return styleColor{}, false
		}
		s := style{size: unsafe.Sizeof(style{})}
		if !ok(call(fnGridRefStyle, uintptr(unsafe.Pointer(&ref)), uintptr(unsafe.Pointer(&s)))) {
			return styleColor{}, false
		}
		return s.fg, true
	}
	first, firstOK := colorAt(a)
	second, secondOK := colorAt(b)
	return firstOK && secondOK && first != second
}

// Snapshot 返回能在同尺寸终端里还原当前状态的 VT 序列。
//
// 模式、滚动区域、光标等状态沿用 libghostty 格式化输出的前后两段，中间的格子内容由这里逐格生成。
// 格式化输出的内容部分有两处缺陷：省略末尾空行（光标按绝对坐标恢复，回滚区非空时内容整体错位），
// 以及用空格填补被跳过的格子时沿用前一格的样式（例如 Claude Code 图标旁出现黑块）。
func (t *Terminal) Snapshot() []byte {
	body, suffix := t.SnapshotParts(0)
	return append(body, suffix...)
}

// SnapshotParts 把快照分成两段：内容（连同前面的状态）和后面的状态，后一段里有按绝对坐标恢复光标的序列
// （`ESC[行;列H`，光标在行尾待换行时后面还重打了最后一个字）。skip 是屏幕底部不写进内容的行数，
// 把行数变多时留在底部的空行去掉，回滚区的内容就顶上来了；调用方据此改写后一段里光标的行号。
// 分不开时后一段为空。
func (t *Terminal) SnapshotParts(skip int) (body, suffix []byte) {
	full := t.VT()
	// 完整输出是"状态 + 内容 + 状态"，各项状态在内容前后的位置不固定，所以直接定位内容段替换；
	// 内容很短又出现多次时无法确定位置，退回原输出。内容段只用来定位，直接在库的缓冲里比较，不复制
	i, n := -1, 0
	t.format(formatterOptions{emit: formatVT}, func(content []byte) {
		n = len(content)
		i = bytes.Index(full, content)
		if i >= 0 && n < 16 && bytes.Count(full, content) > 1 {
			i = -1
		}
	})
	if i < 0 {
		var out bytes.Buffer
		out.Write(full)
		t.writeImagesFallback(&out)
		return out.Bytes(), nil
	}
	var out bytes.Buffer
	out.Grow(len(full) + len(full)/4)
	out.Write(full[:i])
	byRow := t.writeImagesAndCollect(&out, skip)
	t.writeCells(&out, skip, byRow)
	return out.Bytes(), full[i+n:]
}

// RowBlank 报告活动屏幕第 y 行没有任何会写进快照的格子：没有文字、背景色、样式、链接和普通图片放置。
func (t *Terminal) RowBlank(y int) bool {
	cols, rows := t.Size()
	row, found := t.refAt(0, int(t.Scrollbar().Total)-rows+y)
	if !found {
		return true
	}
	for x := 0; x < cols; x++ {
		c, ok := t.cellAt(row, x)
		if !ok {
			break
		}
		if c.writable {
			return false
		}
	}
	hasImage := false
	t.Placements(func(pl Placement) {
		if hasImage || pl.Virtual || !pl.Visible {
			return
		}
		h := max(pl.Rows, 1)
		if pl.Row <= y && y < pl.Row+h {
			hasImage = true
		}
	})
	return !hasImage
}

const pointTagScreen = 2

// rowDataWrap 是 GHOSTTY_ROW_DATA_WRAP：该行软换行到下一行。
const rowDataWrap = 1

func (t *Terminal) refAt(x, y int) (GridRef, bool) {
	ref := GridRef{size: unsafe.Sizeof(GridRef{})}
	p := point{tag: pointTagScreen, x: uint16(x), y: uint32(y)}
	return ref, terminalGridRef(t.h, p, &ref) == 0
}

type snapCell struct {
	ref      GridRef
	tag      uint64
	cp       rune
	styleID  uint64
	wide     Wide
	link     bool
	bg       styleColor // 只有背景色的格子的颜色
	hasText  bool
	bgOnly   bool
	styled   bool // 没有文字但有样式
	writable bool
}

// cellAt 读取 row 所在行第 x 列的格子；同一行的格子在同一页里，只需改引用的列号。
func (t *Terminal) cellAt(row GridRef, x int) (snapCell, bool) {
	ref := row
	ref.x = uint16(x)
	var raw uint64
	if !ok(call(fnGridRefCell, uintptr(unsafe.Pointer(&ref)), uintptr(unsafe.Pointer(&raw)))) {
		return snapCell{}, false
	}
	c := snapCell{
		ref: ref, tag: cell.tag.of(raw), styleID: cell.styleID.of(raw),
		wide: Wide(cell.wide.of(raw)), link: cell.hyperlink.of(raw) != 0,
	}
	switch c.tag {
	case 0, 1:
		c.cp = rune(cell.codepoint.of(raw))
		c.hasText = c.cp != 0
	case 2:
		c.bgOnly = true
		c.bg = styleColor{tag: colorPalette}
		c.bg.value[0] = uint8(cell.paletteIndex.of(raw))
	case 3:
		c.bgOnly = true
		c.bg = styleColor{tag: colorRGB}
		c.bg.value[0], c.bg.value[1], c.bg.value[2] = uint8(cell.r.of(raw)), uint8(cell.g.of(raw)), uint8(cell.b.of(raw))
	}
	c.styled = !c.hasText && !c.bgOnly && c.styleID != 0
	c.writable = c.hasText || c.bgOnly || c.styled || c.link
	return c, true
}

func (t *Terminal) rowWrapped(ref GridRef) bool {
	var row uint64
	if !ok(call(fnGridRefRow, uintptr(unsafe.Pointer(&ref)), uintptr(unsafe.Pointer(&row)))) {
		return false
	}
	var wrapped bool
	call(fnRowDataGet, uintptr(row), rowDataWrap, uintptr(unsafe.Pointer(&wrapped)))
	return wrapped
}

// styleKey 标识一种样式：样式号只在所属页内有效。
type styleKey struct {
	node uintptr
	id   uint64
}

func (t *Terminal) cellStyle(c *snapCell, cache map[styleKey]style) style {
	if c.styleID == 0 {
		return style{size: unsafe.Sizeof(style{})}
	}
	k := styleKey{c.ref.node, c.styleID}
	if s, ok := cache[k]; ok {
		return s
	}
	s := style{size: unsafe.Sizeof(style{})}
	call(fnGridRefStyle, uintptr(unsafe.Pointer(&c.ref)), uintptr(unsafe.Pointer(&s)))
	cache[k] = s
	return s
}

func (t *Terminal) cellText(c *snapCell, buf []uint32, out []byte) []byte {
	if c.tag == 1 {
		var n uintptr
		if ok(call(fnGridRefGraphemes, uintptr(unsafe.Pointer(&c.ref)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&n)))) && n > 0 {
			for _, r := range buf[:n] {
				out = utf8.AppendRune(out, rune(r))
			}
			return out
		}
	}
	return utf8.AppendRune(out, c.cp)
}

// writeCells 逐行写出回滚区和屏幕的全部行（含末尾空行，屏幕最底下 skip 行除外），使还原后回滚行数与屏幕布局一致。
// 行内被跳过的空格子用光标右移越过而不写入，只有背景色的格子用带背景色的擦除还原。
func (t *Terminal) writeCells(b *bytes.Buffer, skip int, placementsByRow map[int][]Placement) {
	cols, _ := t.Size()
	total := int(t.Scrollbar().Total) - max(skip, 0)
	if total <= 0 {
		return
	}
	if !t.Mode(ModeAutoWrap) {
		// 程序可以先折行再关闭自动换行，重放时仍要还原已存在的软换行。
		b.WriteString("\x1b[?7h")
		defer b.WriteString("\x1b[?7l")
	}
	var cur style // 当前已输出的样式（零值为默认）
	curSet := false
	link := ""
	var gbuf [16]uint32
	var text []byte
	styles := map[styleKey]style{}

	setStyle := func(s style) {
		if curSet && styleEqual(cur, s) {
			return
		}
		b.WriteString(sgr(s))
		cur, curSet = s, true
	}
	setLink := func(uri string) {
		if uri == link {
			return
		}
		b.WriteString("\x1b]8;;")
		b.WriteString(uri)
		b.WriteString("\x1b\\")
		link = uri
	}
	moveRight := func(n int) {
		b.WriteString("\x1b[")
		b.WriteString(strconv.Itoa(n))
		b.WriteByte('C')
	}

	for y := range total {
		row, found := t.refAt(0, y)
		if !found {
			break
		}
		if pls := placementsByRow[y]; len(pls) > 0 {
			for _, pl := range pls {
				if pl.Col > 0 {
					fmt.Fprintf(b, "\x1b[%dG", pl.Col+1)
				} else {
					b.WriteByte('\r')
				}
				writeNormalPlacement(b, pl)
			}
			b.WriteByte('\r')
		}
		col := 0 // 还原时光标所在列
		for x := 0; x < cols; x++ {
			c, ok := t.cellAt(row, x)
			if !ok {
				break
			}
			if c.wide == SpacerTail || c.wide == SpacerHead || !c.writable {
				continue
			}
			if x > col {
				moveRight(x - col)
				col = x
			}
			uri := ""
			if c.link {
				uri = t.Hyperlink(c.ref)
			}
			setLink(uri)
			if c.bgOnly {
				// 连续同色背景格合并成一次擦除
				n := 1
				for x+n < cols {
					next, ok := t.cellAt(row, x+n)
					if !ok || !next.bgOnly || next.bg != c.bg || next.link != c.link {
						break
					}
					n++
				}
				setStyle(style{size: unsafe.Sizeof(style{}), bg: c.bg})
				b.WriteString("\x1b[")
				b.WriteString(strconv.Itoa(n))
				b.WriteByte('X')
				x += n - 1
				continue // 擦除不移动光标，下一个可写格子前会右移
			}
			setStyle(t.cellStyle(&c, styles))
			if c.hasText {
				text = t.cellText(&c, gbuf[:], text[:0])
				b.Write(text)
			} else {
				b.WriteByte(' ')
			}
			col = x + 1
			if c.wide == WideChar {
				col++
			}
		}
		if y == total-1 {
			break
		}
		if t.rowWrapped(row) {
			if nextRow, found := t.refAt(0, y+1); found {
				if next, ok := t.cellAt(nextRow, 0); ok {
					last, _ := t.cellAt(row, cols-1)
					switch {
					case cols > 1 && col < cols:
						// 在末列重打宽字符，或用临时宽字符触发折行。擦整行保留前一行的宽字符占位，
						// 擦前两格则把占位也还原成普通空格。
						if col < cols-1 {
							moveRight(cols - 1 - col)
						}
						if last.wide == SpacerHead && next.wide == WideChar && next.hasText && len(placementsByRow[y+1]) == 0 {
							continue
						}
						setLink("")
						setStyle(style{size: unsafe.Sizeof(style{})})
						b.WriteRune('\u754c')
						if last.wide == SpacerHead {
							b.WriteString("\r\x1b[K")
						} else {
							b.WriteString("\r\x1b[2X")
						}
						continue
					case col >= cols:
						if !next.hasText || len(placementsByRow[y+1]) > 0 {
							// 续行首格被擦掉，或续行行首带有普通图片放置（CR/CHA 会清掉待折行态）：先用临时字符触发折行，再擦回首格。
							setLink("")
							setStyle(style{size: unsafe.Sizeof(style{})})
							b.WriteString(" \r\x1b[X")
						}
						continue
					}
				}
			}
		}
		// 换行可能滚屏，新行按当前背景色填充（BCE），所以先清掉背景色
		if curSet && cur.bg.tag != 0 {
			setStyle(style{size: unsafe.Sizeof(style{})})
		}
		b.WriteString("\r\n")
	}
	setLink("")
	if curSet {
		b.WriteString("\x1b[0m")
	}
}

func styleEqual(a, b style) bool {
	a.size, b.size = 0, 0
	return a == b
}

// sgr 生成把画笔设为 s 的完整 SGR 序列（先重置）。
func sgr(s style) string {
	p := []byte("\x1b[0")
	add := func(v string) { p = append(p, ';'); p = append(p, v...) }
	if s.bold {
		add("1")
	}
	if s.faint {
		add("2")
	}
	if s.italic {
		add("3")
	}
	switch s.underline {
	case 0:
	case 1:
		add("4")
	default:
		add("4:" + strconv.Itoa(int(s.underline)))
	}
	if s.blink {
		add("5")
	}
	if s.inverse {
		add("7")
	}
	if s.invisible {
		add("8")
	}
	if s.strikethrough {
		add("9")
	}
	if s.overline {
		add("53")
	}
	add2 := func(c styleColor, base int) {
		switch c.tag {
		case colorPalette:
			add(strconv.Itoa(base+8) + ";5;" + strconv.Itoa(int(c.value[0])))
		case colorRGB:
			add(strconv.Itoa(base+8) + ";2;" + strconv.Itoa(int(c.value[0])) + ";" + strconv.Itoa(int(c.value[1])) + ";" + strconv.Itoa(int(c.value[2])))
		}
	}
	add2(s.fg, 30)
	add2(s.bg, 40)
	add2(s.underlineColor, 50)
	return string(append(p, 'm'))
}

// format 把格式化输出交给 use，失败时给 nil。b 是库持有的内存，只在 use 期间有效。
func (t *Terminal) format(opts formatterOptions, use func(b []byte)) {
	opts.size = unsafe.Sizeof(formatterOptions{})
	opts.extra.size = unsafe.Sizeof(opts.extra)
	opts.extra.screen.size = unsafe.Sizeof(opts.extra.screen)
	var f uintptr
	if formatterTerminalNew(0, &f, t.h, opts) != 0 {
		use(nil)
		return
	}
	defer call(fnFormatterFree, f)
	var p, n uintptr
	if !ok(call(fnFormatterFormatAlloc, f, 0, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n)))) {
		use(nil)
		return
	}
	if p == 0 {
		use([]byte{})
		return
	}
	defer call(fnFree, 0, p, n)
	use(unsafe.Slice((*byte)(mem(p)), n))
}

// maxSnapshotImageBytes 限制单次快照内 PNG+Base64 图片序列总字节数，
// 留出充足余量确保叠加 4 MiB 回滚文本后不会突破 rpc.maxFrame（64 MiB）。
const maxSnapshotImageBytes = 36 << 20

const kittyPlaceholderCP = 0x10eeee

// referencedPlaceholderImageIDs 扫描 [0, total) 行中仍存活的 U+10EEEE 占位格，
// 按前景色（低 24 位）+ 第 3 个组合变音符（高 8 位）提取被引用的虚拟图片 ID 集合。
func (t *Terminal) referencedPlaceholderImageIDs(cols, total int) map[uint32]bool {
	var refs map[uint32]bool
	styles := map[styleKey]style{}
	var gbuf [16]uint32
	for y := range total {
		row, found := t.refAt(0, y)
		if !found {
			break
		}
		for x := range cols {
			c, hasCell := t.cellAt(row, x)
			if !hasCell {
				break
			}
			if !c.hasText || c.cp != kittyPlaceholderCP {
				continue
			}
			s := t.cellStyle(&c, styles)
			id := styleColorID(s.fg)
			if c.tag == 1 {
				var n uintptr
				if ok(call(fnGridRefGraphemes, uintptr(unsafe.Pointer(&c.ref)), uintptr(unsafe.Pointer(&gbuf[0])), uintptr(len(gbuf)), uintptr(unsafe.Pointer(&n)))) && n > 3 {
					if high := kittyDiacriticIndex(rune(gbuf[3])); high >= 0 && high < 256 {
						id |= uint32(high) << 24
					}
				}
			}
			if id == 0 {
				continue
			}
			if refs == nil {
				refs = map[uint32]bool{}
			}
			refs[id] = true
		}
	}
	return refs
}

func styleColorID(c styleColor) uint32 {
	switch c.tag {
	case colorPalette:
		return uint32(c.value[0])
	case colorRGB:
		return uint32(c.value[0])<<16 | uint32(c.value[1])<<8 | uint32(c.value[2])
	}
	return 0
}

func kittyDiacriticIndex(r rune) int {
	i, found := slices.BinarySearch(kittyDiacritics, r)
	if !found {
		return -1
	}
	return i
}

// kittyDiacritics 是 Kitty rowcolumn-diacritics.txt 表（升序），用于解码 U+10EEEE 的高 8 位图片 ID。
var kittyDiacritics = []rune{
	0x0305, 0x030d, 0x030e, 0x0310, 0x0312, 0x033d, 0x033e, 0x033f, 0x0346, 0x034a,
	0x034b, 0x034c, 0x0350, 0x0351, 0x0352, 0x0357, 0x035b, 0x0363, 0x0364, 0x0365,
	0x0366, 0x0367, 0x0368, 0x0369, 0x036a, 0x036b, 0x036c, 0x036d, 0x036e, 0x036f,
	0x0483, 0x0484, 0x0485, 0x0486, 0x0487, 0x0592, 0x0593, 0x0594, 0x0595, 0x0597,
	0x0598, 0x0599, 0x059c, 0x059d, 0x059e, 0x059f, 0x05a0, 0x05a1, 0x05a8, 0x05a9,
	0x05ab, 0x05ac, 0x05af, 0x05c4, 0x0610, 0x0611, 0x0612, 0x0613, 0x0614, 0x0615,
	0x0616, 0x0617, 0x0657, 0x0658, 0x0659, 0x065a, 0x065b, 0x065d, 0x065e, 0x06d6,
	0x06d7, 0x06d8, 0x06d9, 0x06da, 0x06db, 0x06dc, 0x06df, 0x06e0, 0x06e1, 0x06e2,
	0x06e4, 0x06e7, 0x06e8, 0x06eb, 0x06ec, 0x0730, 0x0732, 0x0733, 0x0735, 0x0736,
	0x073a, 0x073d, 0x073f, 0x0740, 0x0741, 0x0743, 0x0745, 0x0747, 0x0749, 0x074a,
	0x07eb, 0x07ec, 0x07ed, 0x07ee, 0x07ef, 0x07f0, 0x07f1, 0x07f3, 0x0816, 0x0817,
	0x0818, 0x0819, 0x081b, 0x081c, 0x081d, 0x081e, 0x081f, 0x0820, 0x0821, 0x0822,
	0x0823, 0x0825, 0x0826, 0x0827, 0x0829, 0x082a, 0x082b, 0x082c, 0x082d, 0x0951,
	0x0953, 0x0954, 0x0f82, 0x0f83, 0x0f86, 0x0f87, 0x135d, 0x135e, 0x135f, 0x17dd,
	0x193a, 0x1a17, 0x1a75, 0x1a76, 0x1a77, 0x1a78, 0x1a79, 0x1a7a, 0x1a7b, 0x1a7c,
	0x1b6b, 0x1b6d, 0x1b6e, 0x1b6f, 0x1b70, 0x1b71, 0x1b72, 0x1b73, 0x1cd0, 0x1cd1,
	0x1cd2, 0x1cda, 0x1cdb, 0x1ce0, 0x1dc0, 0x1dc1, 0x1dc3, 0x1dc4, 0x1dc5, 0x1dc6,
	0x1dc7, 0x1dc8, 0x1dc9, 0x1dcb, 0x1dcc, 0x1dd1, 0x1dd2, 0x1dd3, 0x1dd4, 0x1dd5,
	0x1dd6, 0x1dd7, 0x1dd8, 0x1dd9, 0x1dda, 0x1ddb, 0x1ddc, 0x1ddd, 0x1dde, 0x1ddf,
	0x1de0, 0x1de1, 0x1de2, 0x1de3, 0x1de4, 0x1de5, 0x1de6, 0x1dfe, 0x20d0, 0x20d1,
	0x20d4, 0x20d5, 0x20d6, 0x20d7, 0x20db, 0x20dc, 0x20e1, 0x20e7, 0x20e9, 0x20f0,
	0x2cef, 0x2cf0, 0x2cf1, 0x2de0, 0x2de1, 0x2de2, 0x2de3, 0x2de4, 0x2de5, 0x2de6,
	0x2de7, 0x2de8, 0x2de9, 0x2dea, 0x2deb, 0x2dec, 0x2ded, 0x2dee, 0x2def, 0x2df0,
	0x2df1, 0x2df2, 0x2df3, 0x2df4, 0x2df5, 0x2df6, 0x2df7, 0x2df8, 0x2df9, 0x2dfa,
	0x2dfb, 0x2dfc, 0x2dfd, 0x2dfe, 0x2dff, 0xa66f, 0xa67c, 0xa67d, 0xa6f0, 0xa6f1,
	0xa8e0, 0xa8e1, 0xa8e2, 0xa8e3, 0xa8e4, 0xa8e5, 0xa8e6, 0xa8e7, 0xa8e8, 0xa8e9,
	0xa8ea, 0xa8eb, 0xa8ec, 0xa8ed, 0xa8ee, 0xa8ef, 0xa8f0, 0xa8f1, 0xaab0, 0xaab2,
	0xaab3, 0xaab7, 0xaab8, 0xaabe, 0xaabf, 0xaac1, 0xfe20, 0xfe21, 0xfe22, 0xfe23,
	0xfe24, 0xfe25, 0xfe26, 0x10a0f, 0x10a38, 0x1d185, 0x1d186, 0x1d187, 0x1d188, 0x1d189,
	0x1d1aa, 0x1d1ab, 0x1d1ac, 0x1d1ad, 0x1d242, 0x1d243, 0x1d244,
}

// writeImagesAndCollect 将活动屏引用的 Kitty 图片数据与虚拟放置（U=1）写入快照，
// 并返回按绝对行号（含回滚区）分组的普通放置，供 writeCells 在对应行行首放置。
func (t *Terminal) writeImagesAndCollect(out *bytes.Buffer, skip int) map[int][]Placement {
	cols, rows := t.Size()
	sb := t.Scrollbar()
	top := int(sb.Total) - rows
	total := int(sb.Total) - max(skip, 0)
	if total <= 0 {
		return nil
	}

	var allVirtuals []Placement
	var byRow map[int][]Placement
	priority := map[uint32]int{} // 数值越大越优先（视口/被引用 > 回滚区新行 > 旧行）

	markPriority := func(id uint32, prio int) {
		if cur, ok := priority[id]; !ok || prio > cur {
			priority[id] = prio
		}
	}

	t.Placements(func(pl Placement) {
		if pl.ImageID == 0 {
			return
		}
		if pl.Virtual {
			allVirtuals = append(allVirtuals, pl)
			return
		}
		if pl.Col < 0 || pl.Col >= cols {
			return
		}
		absRow := top + pl.Row
		if absRow < 0 || absRow >= total {
			return
		}
		if byRow == nil {
			byRow = map[int][]Placement{}
		}
		byRow[absRow] = append(byRow[absRow], pl)
		if pl.Visible {
			markPriority(pl.ImageID, total+1000+absRow)
		} else {
			markPriority(pl.ImageID, absRow)
		}
	})

	var virtuals []Placement
	if len(allVirtuals) > 0 {
		// 仅保留仍被 [0, total) 网格内 U+10EEEE 引用的虚拟放置，避免已滚出回滚区或清屏残留的死图反复编入快照。
		refs := t.referencedPlaceholderImageIDs(cols, total)
		for _, pl := range allVirtuals {
			if refs[pl.ImageID] {
				virtuals = append(virtuals, pl)
				markPriority(pl.ImageID, total+2000)
			}
		}
	}
	if len(priority) == 0 {
		return nil
	}

	written := t.writeNeededImages(out, priority)
	if len(written) == 0 {
		return nil
	}
	slices.SortFunc(virtuals, comparePlacement)
	for _, pl := range virtuals {
		if written[pl.ImageID] {
			writeVirtualPlacement(out, pl)
		}
	}
	for y, pls := range byRow {
		filtered := pls[:0]
		for _, pl := range pls {
			if written[pl.ImageID] {
				filtered = append(filtered, pl)
			}
		}
		if len(filtered) == 0 {
			delete(byRow, y)
			continue
		}
		slices.SortFunc(filtered, comparePlacement)
		byRow[y] = filtered
	}
	return byRow
}

// writeImagesFallback 在快照无法拆分内容段（如整屏仅有图片、无文字）时追加图片与放置，并恢复光标位置。
func (t *Terminal) writeImagesFallback(out *bytes.Buffer) {
	cols, rows := t.Size()
	var allVirtuals, normals []Placement
	priority := map[uint32]int{}
	t.Placements(func(pl Placement) {
		if pl.ImageID == 0 {
			return
		}
		if pl.Virtual {
			allVirtuals = append(allVirtuals, pl)
			return
		}
		if !pl.Visible || pl.Row < 0 || pl.Row >= rows || pl.Col < 0 || pl.Col >= cols {
			return
		}
		normals = append(normals, pl)
		priority[pl.ImageID] = 1000 + pl.Row
	})
	var virtuals []Placement
	if len(allVirtuals) > 0 {
		total := int(t.Scrollbar().Total)
		refs := t.referencedPlaceholderImageIDs(cols, total)
		for _, pl := range allVirtuals {
			if refs[pl.ImageID] {
				virtuals = append(virtuals, pl)
				priority[pl.ImageID] = 2000
			}
		}
	}
	if len(priority) == 0 {
		return
	}
	written := t.writeNeededImages(out, priority)
	if len(written) == 0 {
		return
	}
	slices.SortFunc(virtuals, comparePlacement)
	for _, pl := range virtuals {
		if written[pl.ImageID] {
			writeVirtualPlacement(out, pl)
		}
	}
	if len(normals) == 0 {
		return
	}
	slices.SortFunc(normals, comparePlacement)
	out.WriteString("\x1b7")
	for _, pl := range normals {
		if !written[pl.ImageID] {
			continue
		}
		fmt.Fprintf(out, "\x1b[%d;%dH", pl.Row+1, pl.Col+1)
		writeNormalPlacement(out, pl)
	}
	out.WriteString("\x1b8")
}

func (t *Terminal) writeNeededImages(out *bytes.Buffer, priority map[uint32]int) map[uint32]bool {
	ids := make([]uint32, 0, len(priority))
	for id := range priority {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b uint32) int {
		if pa, pb := priority[a], priority[b]; pa != pb {
			return pb - pa
		}
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})
	remaining := maxSnapshotImageBytes
	written := make(map[uint32]bool, len(ids))
	for _, id := range ids {
		img, ok := t.Image(id)
		if !ok {
			continue
		}
		n := writeImagePNG(out, img, remaining)
		if n > 0 {
			remaining -= n
			written[id] = true
		}
	}
	return written
}

func comparePlacement(a, b Placement) int {
	if a.Z != b.Z {
		if a.Z < b.Z {
			return -1
		}
		return 1
	}
	if a.ImageID != b.ImageID {
		if a.ImageID < b.ImageID {
			return -1
		}
		return 1
	}
	if a.ID < b.ID {
		return -1
	}
	if a.ID > b.ID {
		return 1
	}
	return 0
}

func writeVirtualPlacement(out *bytes.Buffer, pl Placement) {
	fmt.Fprintf(out, "\x1b_Ga=p,U=1,i=%d", pl.ImageID)
	if pl.ID != 0 {
		fmt.Fprintf(out, ",p=%d", pl.ID)
	}
	if pl.ParamSrcX != 0 {
		fmt.Fprintf(out, ",x=%d", pl.ParamSrcX)
	}
	if pl.ParamSrcY != 0 {
		fmt.Fprintf(out, ",y=%d", pl.ParamSrcY)
	}
	if pl.ParamSrcW != 0 {
		fmt.Fprintf(out, ",w=%d", pl.ParamSrcW)
	}
	if pl.ParamSrcH != 0 {
		fmt.Fprintf(out, ",h=%d", pl.ParamSrcH)
	}
	if pl.ParamCols != 0 {
		fmt.Fprintf(out, ",c=%d", pl.ParamCols)
	}
	if pl.ParamRows != 0 {
		fmt.Fprintf(out, ",r=%d", pl.ParamRows)
	}
	fmt.Fprintf(out, ",z=%d,q=2\x1b\\", pl.Z)
}

func writeNormalPlacement(out *bytes.Buffer, pl Placement) {
	fmt.Fprintf(out, "\x1b_Ga=p,i=%d", pl.ImageID)
	if pl.ID != 0 {
		fmt.Fprintf(out, ",p=%d", pl.ID)
	}
	fmt.Fprintf(out, ",X=%d,Y=%d,x=%d,y=%d,w=%d,h=%d,c=%d,r=%d,z=%d,C=1,q=2\x1b\\",
		pl.XOffset, pl.YOffset, pl.ParamSrcX, pl.ParamSrcY, pl.ParamSrcW, pl.ParamSrcH,
		pl.ParamCols, pl.ParamRows, pl.Z)
}
