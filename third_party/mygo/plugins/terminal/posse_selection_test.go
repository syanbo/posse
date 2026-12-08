package terminal

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/terminal/internal/vt"
)

// Posse: 验证终端选区自动剥离 TUI 公共左边距、保留代码相对缩进，以及视觉选区边界收紧。

func makeVTSelection(t *testing.T, term *vt.Terminal, sx, sy, ex, ey int, rect bool) {
	t.Helper()
	g, err := vt.NewGesture(500_000_000, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Free(term)
	sRef, ok := term.CellAt(sx, sy)
	if !ok {
		t.Fatalf("CellAt(%d, %d) failed", sx, sy)
	}
	eRef, ok := term.CellAt(ex, ey)
	if !ok {
		t.Fatalf("CellAt(%d, %d) failed", ex, ey)
	}
	cols, rows := term.Size()
	geo := vt.Geometry{Columns: cols, CellWidth: 10, Height: rows * 20}
	pressOff, dragOff := 1.0, 9.0
	if sy > ey || (sy == ey && sx > ex) {
		pressOff, dragOff = 9.0, 1.0
	}
	g.Press(term, sRef, float64(sx*10)+pressOff, float64(sy*20+10), 1)
	sel, ok := g.Drag(term, eRef, float64(ex*10)+dragOff, float64(ey*20+10), geo, rect)
	if !ok {
		t.Fatalf("Drag (%d,%d)->(%d,%d) failed", sx, sy, ex, ey)
	}
	term.SetSelection(&sel)
	g.Release(term, &eRef)
}

func TestSelectionTrimsTUIIndent(t *testing.T) {
	if err := Load(); err != nil {
		t.Skip(err)
	}

	t.Run("wrapped indented command from first non-space", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("      ssh -t host 'echo \"a\"\r\n      >> /etc/hosts | grep -iE\r\n      \"HTTP/|REMOTE\"'"))
		makeVTSelection(t, term, 6, 0, 20, 2, false)
		tt := &Terminal{term: term}
		want := "ssh -t host 'echo \"a\"\n>> /etc/hosts | grep -iE\n\"HTTP/|REMOTE\"'"
		if got := tt.Selection(); got != want {
			t.Fatalf("Selection() =\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("start drag slightly inside left indent", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("      line1\r\n      line2\r\n      line3"))
		makeVTSelection(t, term, 2, 0, 10, 2, false)
		tt := &Terminal{term: term}
		if got, want := tt.Selection(), "line1\nline2\nline3"; got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})

	t.Run("reverse drag matches forward drag", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("      alpha\r\n      beta\r\n      gamma"))
		makeVTSelection(t, term, 10, 2, 6, 0, false)
		tt := &Terminal{term: term}
		if got, want := tt.Selection(), "alpha\nbeta\ngamma"; got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})

	t.Run("preserves relative code indentation", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("    func f() {\r\n      return 1\r\n    }"))
		makeVTSelection(t, term, 4, 0, 4, 2, false)
		tt := &Terminal{term: term}
		want := "func f() {\n  return 1\n}"
		if got := tt.Selection(); got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})

	t.Run("inner line to outer closing brace preserves alignment", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("    func f() {\r\n      return 1\r\n    }"))
		makeVTSelection(t, term, 6, 1, 4, 2, false)
		tt := &Terminal{term: term}
		want := "  return 1\n}"
		if got := tt.Selection(); got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})

	t.Run("does not strip when first line has text before selection", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("foo bar\r\n    baz"))
		makeVTSelection(t, term, 4, 0, 6, 1, false)
		tt := &Terminal{term: term}
		if got, want := tt.Selection(), "bar\n    baz"; got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})

	t.Run("does not strip when first line has grapheme cluster before selection", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		// 含 >16 码点的单格组合字素簇落在选区首行左侧前缀内，ScreenPrefixBlank 须返回 false，不得误剥缩进。
		term.Write([]byte("e" + strings.Repeat("\u0301", 18) + "   bar\r\n    baz"))
		makeVTSelection(t, term, 4, 0, 6, 1, false)
		tt := &Terminal{term: term}
		if got, want := tt.Selection(), "bar\n    baz"; got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})

	t.Run("keeps explicit leading spaces on single-line selection", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("    hello"))
		makeVTSelection(t, term, 2, 0, 8, 0, false)
		tt := &Terminal{term: term}
		if got, want := tt.Selection(), "  hello"; got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})

	t.Run("rectangle selection does not dedent", func(t *testing.T) {
		term, err := vt.NewTerminal(80, 10, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("    aaa\r\n    bbb"))
		makeVTSelection(t, term, 2, 0, 6, 1, true)
		tt := &Terminal{term: term}
		if got, want := tt.Selection(), "  aaa\n  bbb"; got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})

	t.Run("selection works after scrolling into scrollback", func(t *testing.T) {
		term, err := vt.NewTerminal(40, 5, vt.Effects{})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Free()
		term.Write([]byte("      cmd1\r\n      cmd2\r\n"))
		term.Write([]byte(strings.Repeat("tail\r\n", 10)))
		term.ScrollToTop()
		makeVTSelection(t, term, 6, 0, 9, 1, false)
		tt := &Terminal{term: term}
		if got, want := tt.Selection(), "cmd1\ncmd2"; got != want {
			t.Fatalf("Selection() = %q, want %q", got, want)
		}
	})
}

func makeCells(s string, cols int) []vt.Cell {
	cells := make([]vt.Cell, cols)
	x := 0
	for _, r := range s {
		if x >= cols {
			break
		}
		if r > 0x2E80 {
			if x+1 >= cols {
				break
			}
			cells[x] = vt.Cell{Codepoint: r, Wide: vt.WideChar}
			cells[x+1] = vt.Cell{Wide: vt.SpacerTail}
			x += 2
			continue
		}
		cells[x] = vt.Cell{Codepoint: r, Wide: vt.Narrow}
		x++
	}
	return cells
}

func TestTrimRowSelectionVisual(t *testing.T) {
	const cols = 30
	vis := selectionVisual{
		active:    true,
		multiLine: true,
		margin:    6,
		startRow:  10,
		endRow:    12,
		topRow:    10,
	}
	wraps := make([]bool, 4) // 均非软换行

	// 首行：右端收紧到最后一个非空字符，不再拖到 cols-1。
	a, b, ok := trimRowSelection(6, cols-1, makeCells("      ssh host", cols), cols, 0, vis, wraps)
	if !ok || a != 6 || b != 13 {
		t.Fatalf("first row = (%d, %d, %v), want (6, 13, true)", a, b, ok)
	}

	// 中间行：左右两端分别收紧到 margin 和最后一个非空字符。
	a, b, ok = trimRowSelection(0, cols-1, makeCells("      >> /etc/hosts", cols), cols, 1, vis, wraps)
	if !ok || a != 6 || b != 18 {
		t.Fatalf("middle row = (%d, %d, %v), want (6, 18, true)", a, b, ok)
	}

	// 末行含中文宽字符：右边界包含宽字符尾格（SpacerTail）。
	a, b, ok = trimRowSelection(0, cols-1, makeCells("      生效", cols), cols, 2, vis, wraps)
	if !ok || a != 6 || b != 9 {
		t.Fatalf("wide char row = (%d, %d, %v), want (6, 9, true)", a, b, ok)
	}

	// 末行鼠标尚在左侧缩进空白内时，不涂亮空白。
	a, b, ok = trimRowSelection(0, 3, makeCells("      end", cols), cols, 2, vis, wraps)
	if ok {
		t.Fatalf("leading blank end row = (%d, %d, %v), want false", a, b, ok)
	}

	// 中间纯空行：收紧为单格提示。
	a, b, ok = trimRowSelection(0, cols-1, makeCells("", cols), cols, 1, vis, wraps)
	if !ok || a != 6 || b != 6 {
		t.Fatalf("blank middle row = (%d, %d, %v), want (6, 6, true)", a, b, ok)
	}

	// 软换行行（含全空格软换行行）不裁剪右侧，续行不裁剪左侧。
	softWraps := []bool{false, true, false, false} // y=0 软换行到 y=1
	a, b, ok = trimRowSelection(6, cols-1, makeCells("      soft", cols), cols, 0, vis, softWraps)
	if !ok || a != 6 || b != cols-1 {
		t.Fatalf("soft-wrapped row = (%d, %d, %v), want (6, %d, true)", a, b, ok, cols-1)
	}
	a, b, ok = trimRowSelection(6, cols-1, makeCells("          ", cols), cols, 0, vis, softWraps)
	if !ok || a != 6 || b != cols-1 {
		t.Fatalf("soft-wrapped all-space row = (%d, %d, %v), want (6, %d, true)", a, b, ok, cols-1)
	}
	a, b, ok = trimRowSelection(0, cols-1, makeCells("      cont", cols), cols, 1, vis, softWraps)
	if !ok || a != 0 || b != 9 {
		t.Fatalf("soft-wrap continuation = (%d, %d, %v), want (0, 9, true)", a, b, ok)
	}

	// 单行三击选中整行：右侧收紧到最后一个非空字符，左侧保持。
	singleVis := selectionVisual{active: true, multiLine: false, startRow: 10, endRow: 10, topRow: 10}
	a, b, ok = trimRowSelection(0, cols-1, makeCells("  hello", cols), cols, 0, singleVis, wraps)
	if !ok || a != 0 || b != 6 {
		t.Fatalf("single line trim = (%d, %d, %v), want (0, 6, true)", a, b, ok)
	}
}
