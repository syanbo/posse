package files

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func runSearchOverlay(t *testing.T, text string, q Query) []Hit {
	t.Helper()
	root := t.TempDir()
	const rel = "sample.txt"
	write(t, filepath.Join(root, rel), text)
	l, err := ListFiles(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	var hits []Hit
	if _, err := Search(context.Background(), l, q, nil, func(h []Hit) {
		hits = append(hits, h...)
	}); err != nil {
		t.Fatal(err)
	}
	return hits
}

func TestSearchMultilineAdjacentSpansSameLine(t *testing.T) {
	// 回归：(?s).. 在 "abcdef\n" 上必须返回全部 3 处相邻匹配，不得丢弃 [2 4] 与 [4 6]。
	hits := runSearchOverlay(t, "abcdef\n", Query{Text: `(?s)..`, Regex: true})
	want := [][2]int{{0, 2}, {2, 4}, {4, 6}}
	if len(hits) != 1 || hits[0].Line != 0 || hits[0].Text != "abcdef" || !slices.Equal(hits[0].Spans, want) {
		t.Fatalf("hits = %+v, want line 0 spans %v", hits, want)
	}

	// 行末跨换行匹配（"e\n"）应保留本行可见段 [4 5]。
	hits = runSearchOverlay(t, "abcde\nfg\n", Query{Text: `(?s)..`, Regex: true})
	if len(hits) != 2 ||
		hits[0].Line != 0 || !slices.Equal(hits[0].Spans, [][2]int{{0, 2}, {2, 4}, {4, 5}}) ||
		hits[1].Line != 1 || !slices.Equal(hits[1].Spans, [][2]int{{0, 2}}) {
		t.Fatalf("odd-length multiline hits = %+v", hits)
	}

	// 无末尾换行同样完整收集。
	hits = runSearchOverlay(t, "abcdef", Query{Text: `(?s)..`, Regex: true})
	if len(hits) != 1 || !slices.Equal(hits[0].Spans, want) {
		t.Fatalf("no-trailing-nl hits = %+v, want %v", hits, want)
	}

	// 多字节 UTF-8 字符按字节偏移准确切分。
	hits = runSearchOverlay(t, "中文测试\n", Query{Text: `(?s)..`, Regex: true})
	wantUTF8 := [][2]int{{0, 6}, {6, 12}}
	if len(hits) != 1 || !slices.Equal(hits[0].Spans, wantUTF8) {
		t.Fatalf("utf8 hits = %+v, want %v", hits, wantUTF8)
	}
}

func TestSearchMultilineCrossLineThenAdjacentSameLine(t *testing.T) {
	// 跨行匹配结束于第 1 行中间后，紧邻的同行匹配不得被吞掉，也不得与已消耗跨行尾部重叠。
	hits := runSearchOverlay(t, "foo\nbarcd\n", Query{Text: `foo\nbar|(?s)..`, Regex: true})
	if len(hits) != 2 ||
		hits[0].Line != 0 || hits[0].Text != "foo" || !slices.Equal(hits[0].Spans, [][2]int{{0, 3}}) ||
		hits[1].Line != 1 || hits[1].Text != "barcd" || !slices.Equal(hits[1].Spans, [][2]int{{3, 5}}) {
		t.Fatalf("cross-line then adjacent hits = %+v", hits)
	}

	// 跨行匹配后紧跟多个相邻同行匹配（含行末跨换行段）。
	hits = runSearchOverlay(t, "ab\ncdef\n", Query{Text: `(?s)ab\nc|..`, Regex: true})
	if len(hits) != 2 ||
		hits[0].Line != 0 || !slices.Equal(hits[0].Spans, [][2]int{{0, 2}}) ||
		hits[1].Line != 1 || !slices.Equal(hits[1].Spans, [][2]int{{1, 3}, {3, 4}}) {
		t.Fatalf("cross-line multi-adjacent hits = %+v", hits)
	}

	// 3 字节跨行窗口：第 0 行含两处匹配且第 2 处跨到第 1 行首字节，第 1 行从剩余位置继续匹配。
	hits = runSearchOverlay(t, "abcd\nfghij\n", Query{Text: `(?s)...`, Regex: true})
	if len(hits) != 2 ||
		hits[0].Line != 0 || !slices.Equal(hits[0].Spans, [][2]int{{0, 3}, {3, 4}}) ||
		hits[1].Line != 1 || !slices.Equal(hits[1].Spans, [][2]int{{1, 4}}) {
		t.Fatalf("3-char multiline hits = %+v", hits)
	}
}

func TestSearchMultilineZeroWidthAndLeftContextAssertions(t *testing.T) {
	// 零宽多行正则必须可靠推进、不死循环，并准确找到非空命中。
	hits := runSearchOverlay(t, "abc\ndefz\n", Query{Text: `(?s)z*`, Regex: true})
	if len(hits) != 1 || hits[0].Line != 1 || !slices.Equal(hits[0].Spans, [][2]int{{3, 4}}) {
		t.Fatalf("zero-width z* hits = %+v", hits)
	}

	// 纯零宽多行正则应快速结束且返回空结果。
	hits = runSearchOverlay(t, "abc\ndef\n", Query{Text: `(?s)(?:)|\n?`, Regex: true})
	if len(hits) != 0 {
		t.Fatalf("pure zero-width hits = %+v, want empty", hits)
	}

	// 带左侧断言 ^ 与 \B 时：既要避免切片伪边界误报 ^，又要保留真实相邻匹配。
	hits = runSearchOverlay(t, "xy\ncd\n", Query{Text: `(?s)x.|^cd`, Regex: true})
	if len(hits) != 1 || hits[0].Line != 0 || !slices.Equal(hits[0].Spans, [][2]int{{0, 2}}) {
		t.Fatalf("non-multiline ^ on line 1 should not false-match: %+v", hits)
	}

	hits = runSearchOverlay(t, "abcdef\n", Query{Text: `(?s)^a.|..`, Regex: true})
	if len(hits) != 1 || !slices.Equal(hits[0].Spans, [][2]int{{0, 2}, {2, 4}, {4, 6}}) {
		t.Fatalf("anchored alternation adjacent hits = %+v", hits)
	}

	hits = runSearchOverlay(t, "abcdef\n", Query{Text: `(?s)\B..`, Regex: true})
	if len(hits) != 1 || !slices.Equal(hits[0].Spans, [][2]int{{1, 3}, {3, 5}, {5, 6}}) {
		t.Fatalf("\\B adjacent hits = %+v", hits)
	}

	hits = runSearchOverlay(t, "ab\ncd\nef\n", Query{Text: `(?ms)^..`, Regex: true})
	if len(hits) != 3 ||
		hits[0].Line != 0 || !slices.Equal(hits[0].Spans, [][2]int{{0, 2}}) ||
		hits[1].Line != 1 || !slices.Equal(hits[1].Spans, [][2]int{{0, 2}}) ||
		hits[2].Line != 2 || !slices.Equal(hits[2].Spans, [][2]int{{0, 2}}) {
		t.Fatalf("multiline ^ hits = %+v", hits)
	}

	// 超长单行在多行正则下不应截断后续行。
	longText := strings.Repeat("a", hitTextMax+100) + "\nbcdef\n"
	hits = runSearchOverlay(t, longText, Query{Text: `(?s)..`, Regex: true})
	if len(hits) != 2 || hits[0].Line != 0 || len(hits[0].Text) != hitTextMax ||
		hits[1].Line != 1 || !slices.Equal(hits[1].Spans, [][2]int{{0, 2}, {2, 4}, {4, 5}}) {
		t.Fatalf("long line multiline hits = %+v", hits)
	}
}
