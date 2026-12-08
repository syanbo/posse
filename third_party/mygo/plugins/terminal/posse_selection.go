package terminal

import (
	"strings"

	"github.com/egoist/mygo/plugins/terminal/internal/vt"
)

// Posse: 终端选区的智能左边距剥离与视觉选区收紧，避免 TUI 排版缩进与行尾空白污染复制和选区高亮。

// selectionBounds 描述当前选区规范化后的整屏起止坐标与模式。
type selectionBounds struct {
	ok        bool
	rectangle bool
	sx, sy    int
	ex, ey    int
}

// selectionVisual 是绘制帧里缓存的选区裁剪参数；变化时触发重算选中行缓存。
type selectionVisual struct {
	active    bool
	rectangle bool
	multiLine bool
	margin    int
	startRow  int
	endRow    int
	topRow    int
}

// selectionBounds 读取当前选区的规范化整屏坐标；调用方须已持有 t.mu。
func (t *Terminal) selectionBounds() selectionBounds {
	if t.term == nil {
		return selectionBounds{}
	}
	sel, hasSel := t.term.CurrentSelection()
	if !hasSel {
		return selectionBounds{}
	}
	out := selectionBounds{ok: true, rectangle: sel.Rectangle()}
	startRef, endRef := sel.Ends()
	sx, sy, okS := t.term.ScreenPoint(startRef)
	ex, ey, okE := t.term.ScreenPoint(endRef)
	if !okS || !okE {
		return selectionBounds{ok: true, rectangle: out.rectangle}
	}
	if sy > ey || (sy == ey && sx > ex) {
		sx, sy, ex, ey = ex, ey, sx, sy
	}
	out.sx, out.sy, out.ex, out.ey = sx, sy, ex, ey
	return out
}

// selectionMarginEligible 判断当前多行普通选区是否满足计算公共左边距的前置几何条件；调用方须已持有 t.mu。
func (t *Terminal) selectionMarginEligible(b selectionBounds) bool {
	if !b.ok || b.rectangle || b.sy >= b.ey {
		return false
	}
	return !t.term.ScreenRowWrapped(b.sy-1) && t.term.ScreenPrefixBlank(b.sy, b.sx)
}

// selectionText 返回剥离 TUI 公共左边距与行尾空白后的选区文本；调用方须已持有 t.mu。
func (t *Terminal) selectionText() (string, bool) {
	if t.term == nil {
		return "", false
	}
	raw, ok := t.term.SelectionText()
	if !ok || raw == "" || !strings.Contains(raw, "\n") {
		return raw, ok
	}
	b := t.selectionBounds()
	if b.rectangle {
		return raw, true
	}
	margin := 0
	if t.selectionMarginEligible(b) {
		margin = computeSelectionMargin(raw, b.sx)
	}
	return trimSelectionText(raw, b.sx, margin), true
}

// leadingSpaces 返回行首连续 ASCII 空格数。
func leadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

// computeSelectionMargin 结合第一行在终端网格里的起始列，零分配逐行计算多行选区共有的左侧排版空格数；
// 一旦公共边距降为 0 立即提前返回，避免大回滚区无缩进全选时扫完全文。
func computeSelectionMargin(raw string, startCol int) int {
	first, rest, hasNL := strings.Cut(raw, "\n")
	if !hasNL {
		return 0
	}
	margin := -1
	if strings.TrimSpace(first) != "" {
		margin = startCol + leadingSpaces(first)
		if margin == 0 {
			return 0
		}
	}
	for {
		line, next, more := strings.Cut(rest, "\n")
		if strings.TrimSpace(line) != "" {
			ind := leadingSpaces(line)
			if margin < 0 || ind < margin {
				margin = ind
				if margin == 0 {
					return 0
				}
			}
		}
		if !more {
			break
		}
		rest = next
	}
	if margin < 0 {
		return 0
	}
	return margin
}

// trimSelectionText 按公共左边距剥离多行选区的排版缩进，并清理每行尾部空格，保留代码块内部相对缩进。
func trimSelectionText(raw string, startCol, margin int) string {
	lines := strings.Split(raw, "\n")
	if len(lines) < 2 {
		return raw
	}
	for i, line := range lines {
		line = strings.TrimRight(line, " ")
		if line == "" {
			lines[i] = ""
			continue
		}
		if margin > 0 {
			if i == 0 {
				if diff := margin - startCol; diff > 0 {
					drop := min(diff, leadingSpaces(line))
					line = line[drop:]
				} else if diff < 0 {
					line = strings.Repeat(" ", -diff) + line
				}
			} else {
				drop := min(margin, leadingSpaces(line))
				line = line[drop:]
			}
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// captureSelectionVisual 采集当前帧选区视觉裁剪所需的网格信息；调用方须已持有 t.mu。
// 仅在满足多行左边距前置几何条件时才提取选区文本计算 margin，单行选区与矩形选区零 SelectionText 开销。
func (v *view) captureSelectionVisual(rows int) (selectionVisual, []bool) {
	t := v.t
	if t.term == nil || rows <= 0 {
		return selectionVisual{}, nil
	}
	b := t.selectionBounds()
	if !b.ok {
		return selectionVisual{}, nil
	}
	if b.rectangle {
		return selectionVisual{active: true, rectangle: true}, nil
	}
	topRef, okTop := t.term.CellAt(0, 0)
	if !okTop {
		return selectionVisual{}, nil
	}
	topRow, okRow := t.term.ScreenRow(&topRef)
	if !okRow {
		return selectionVisual{}, nil
	}
	margin := 0
	if t.selectionMarginEligible(b) {
		if raw, ok := t.term.SelectionText(); ok && strings.Contains(raw, "\n") {
			margin = computeSelectionMargin(raw, b.sx)
		}
	}
	vis := selectionVisual{
		active:    true,
		rectangle: false,
		multiLine: b.sy < b.ey,
		margin:    margin,
		startRow:  b.sy,
		endRow:    b.ey,
		topRow:    topRow,
	}
	// wraps[0] 对应 topRow-1（视口第 0 行的前一行），wraps[y+1] 对应 topRow+y（视口第 y 行）。
	need := rows + 1
	if cap(v.selWrapBuf) < need {
		v.selWrapBuf = make([]bool, need)
	}
	wraps := v.selWrapBuf[:need]
	wraps[0] = t.term.ScreenRowWrapped(topRow - 1)
	for y := range rows {
		wraps[y+1] = t.term.RowWrapped(y)
	}
	return vis, wraps
}

func isNonBlankCell(c vt.Cell) bool {
	if c.Grapheme {
		return true
	}
	return c.Codepoint != 0 && c.Codepoint != ' ' && c.Codepoint != '\t'
}

// rowSelection 返回视口第 y 行视觉收紧后的选区列范围。
func (v *view) rowSelection(rs *vt.RenderState, cells []vt.Cell, cols, y int) (int, int, bool) {
	a, b, ok := rs.RowSelection()
	if !ok || !v.selVisual.active || v.selVisual.rectangle {
		return a, b, ok
	}
	return trimRowSelection(a, b, cells, cols, y, v.selVisual, v.selWraps)
}

// trimRowSelection 将普通选区的视觉高亮收紧到有效文字边界，避免左右两边空白被大面积涂色。
func trimRowSelection(a, b int, cells []vt.Cell, cols, y int, vis selectionVisual, wraps []bool) (int, int, bool) {
	if cols <= 0 {
		return 0, 0, false
	}
	a = max(0, a)
	b = min(b, cols-1)
	if a > b {
		return 0, 0, false
	}
	screenRow := vis.topRow + y
	prevWrapped := y >= 0 && y < len(wraps) && wraps[y]
	rowWrapped := y+1 >= 0 && y+1 < len(wraps) && wraps[y+1]

	lastCol := -1
	limit := min(len(cells), b+1)
	for x := a; x < limit; x++ {
		c := cells[x]
		if c.Wide == vt.SpacerTail || c.Wide == vt.SpacerHead {
			continue
		}
		if isNonBlankCell(c) {
			end := x
			if c.Wide == vt.WideChar && x+1 <= b && x+1 < cols {
				end = x + 1
			}
			lastCol = end
		}
	}

	if !vis.multiLine {
		// 单行选区只在拖到或三击选中整行末尾空白时收紧右侧。
		if !rowWrapped && b == cols-1 && lastCol >= a {
			b = lastCol
		}
		return a, b, true
	}

	// 跨行普通选区：左侧跳过公共排版边距（仅当该行非软换行续行且前缀全为空白）。
	if vis.margin > 0 && !prevWrapped && a < vis.margin {
		prefixBlank := true
		endCheck := min(vis.margin, min(len(cells), b+1))
		for x := a; x < endCheck; x++ {
			c := cells[x]
			if c.Wide == vt.SpacerTail || c.Wide == vt.SpacerHead {
				continue
			}
			if isNonBlankCell(c) {
				prefixBlank = false
				break
			}
		}
		if prefixBlank {
			if lastCol >= vis.margin {
				a = vis.margin
			} else if lastCol < 0 && screenRow == vis.endRow && b < vis.margin {
				// 末行光标还在左侧缩进空白内，暂不高亮左侧空白区域。
				return 0, 0, false
			}
		}
	}

	// 软换行行的尾部属于连续逻辑行内部（包括全空格的软换行行），保留原右边界。
	if rowWrapped {
		return a, b, true
	}
	if lastCol >= a {
		return a, lastCol, true
	}

	// 选区内的纯空行：用单格高亮表示包含换行，不再涂满整行空白。
	pos := a
	if vis.margin > 0 && !prevWrapped {
		pos = max(a, vis.margin)
	}
	pos = min(pos, cols-1)
	return pos, pos, true
}
