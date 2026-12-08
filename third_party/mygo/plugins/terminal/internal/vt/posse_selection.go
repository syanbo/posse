package vt

import "unsafe"

// CurrentSelection 返回当前终端选区；无选区时 ok 为 false。（Posse）
func (t *Terminal) CurrentSelection() (Selection, bool) {
	s := Selection{size: unsafe.Sizeof(Selection{})}
	if t.get(31, unsafe.Pointer(&s)) != nil {
		return Selection{}, false
	}
	return s, true
}

// Rectangle 报告选区是否为矩形（框选）模式。（Posse）
func (s *Selection) Rectangle() bool { return s.rectangle }

// ScreenPoint 返回单元格在整屏（含回滚区，0 为最老行）中的列与行。（Posse）
func (t *Terminal) ScreenPoint(ref *GridRef) (x, y int, found bool) {
	return t.pointOf(ref, pointScreen)
}

// ScreenCellAt 返回整屏（含回滚区）第 y 行第 x 列的单元格引用。（Posse）
func (t *Terminal) ScreenCellAt(x, y int) (GridRef, bool) {
	if x < 0 || y < 0 {
		return GridRef{}, false
	}
	ref := GridRef{size: unsafe.Sizeof(GridRef{})}
	p := point{tag: pointScreen, x: uint16(min(x, 0xFFFF)), y: uint32(y)}
	return ref, terminalGridRef(t.h, p, &ref) == 0
}

// ScreenRowWrapped 报告整屏第 y 行是否软换行到下一行。（Posse）
func (t *Terminal) ScreenRowWrapped(y int) bool {
	if y < 0 {
		return false
	}
	ref, found := t.ScreenCellAt(0, y)
	if !found {
		return false
	}
	var raw uint64
	if !ok(call(fnGridRefRow, uintptr(unsafe.Pointer(&ref)), uintptr(unsafe.Pointer(&raw)))) {
		return false
	}
	var v bool
	return ok(call(fnRowData, uintptr(raw), rowDataWrap, uintptr(unsafe.Pointer(&v)))) && v
}

// ScreenPrefixBlank 报告整屏第 y 行 [0, endCol) 列是否全为空白（空单元格、纯背景格、空格或制表符）。（Posse）
func (t *Terminal) ScreenPrefixBlank(y, endCol int) bool {
	if y < 0 || endCol <= 0 {
		return true
	}
	for x := range endCol {
		ref, found := t.ScreenCellAt(x, y)
		if !found {
			return false
		}
		var raw uint64
		if !ok(call(fnGridRefCell, uintptr(unsafe.Pointer(&ref)), uintptr(unsafe.Pointer(&raw)))) {
			return false
		}
		if w := Wide(cell.wide.of(raw)); w == SpacerTail || w == SpacerHead {
			continue
		}
		switch cell.tag.of(raw) {
		case 0:
			cp := rune(cell.codepoint.of(raw))
			if cp != 0 && cp != ' ' && cp != '\t' {
				return false
			}
		case 1:
			// 多码点字素簇均视为非空白，同时避免固定缓冲区的 OutOfSpace 误判。
			return false
		case 2, 3:
			// 纯背景颜色格无文本内容。
			continue
		}
	}
	return true
}
