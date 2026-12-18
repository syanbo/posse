//go:build darwin && !ios

package darwin

import (
	"testing"
	"unicode/utf16"

	"github.com/egoist/mygo/internal/platform"
)

type stubTextClient struct {
	text   string
	got    platform.TextRange
	marked *platform.TextRange
}

func (c *stubTextClient) TextForRange(r platform.TextRange) (string, platform.TextRange) {
	c.got = r
	u := len(utf16.Encode([]rune(c.text)))
	return c.text, platform.TextRange{Start: 0, End: u}
}

func (c *stubTextClient) Selection() platform.TextSelection { return platform.TextSelection{} }
func (c *stubTextClient) MarkedRange() (platform.TextRange, bool) {
	if c.marked != nil {
		return *c.marked, true
	}
	return platform.TextRange{}, false
}
func (c *stubTextClient) ReplaceText(*platform.TextRange, string) { c.marked = nil }
func (c *stubTextClient) SetMarkedText(_ *platform.TextRange, s string, _ platform.TextRange) {
	if s == "" {
		c.marked = nil
		return
	}
	r := platform.TextRange{Start: 0, End: len(utf16.Encode([]rune(s)))}
	c.marked = &r
}
func (c *stubTextClient) UnmarkText() { c.marked = nil }
func (c *stubTextClient) BoundsForRange(platform.TextRange) (platform.RectF, platform.TextRange, bool) {
	return platform.RectF{}, platform.TextRange{}, false
}
func (c *stubTextClient) IndexForPoint(float64, float64) (int, bool) { return 0, false }

func TestPosseNSStringInvalidUTF8(t *testing.T) {
	load()
	withPool(func() {
		// 模拟 GBK/GB18030 CSV 原始字节（不含 NUL，按文本打开但非合法 UTF-8）。
		gbk := string([]byte{0xD3, 0xC3, 0xBB, 0xA7, 'I', 'D', ',', '1', '2', '3'})
		for _, tc := range []struct {
			name string
			in   string
			want string
		}{
			{name: "empty", in: "", want: ""},
			{name: "utf8", in: "用户ID,123\n", want: "用户ID,123\n"},
			{name: "utf8_bom", in: "\xef\xbb\xbfid,name", want: "id,name"},
			{name: "embedded_nul", in: "a\x00b", want: "a\x00b"},
			{name: "gbk_invalid_utf8", in: gbk, want: string([]rune(gbk))},
			{name: "truncated_utf8", in: "ok,\xe4\xb8", want: "ok,\uFFFD\uFFFD"},
			{name: "emoji", in: "a😀b", want: "a😀b"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ns := nsString(tc.in)
				if ns == 0 {
					t.Fatalf("nsString(%q) returned nil", tc.in)
				}
				if got := goString(ns); got != tc.want {
					t.Fatalf("goString(nsString(%q)) = %q, want %q", tc.in, got, tc.want)
				}
			})
		}
	})
}

func TestPosseSurfaceSubstringInvalidUTF8AndOverflowRange(t *testing.T) {
	load()
	withPool(func() {
		// 复现 macOS 输入法在聚焦非 UTF-8 编辑器时调用 attributedSubstringForProposedRange:actualRange:。
		gbk := string([]byte{0xD3, 0xC3, 0xBB, 0xA7, ',', 'a', 'b', 'c'})
		client := &stubTextClient{text: gbk}
		s := &surface{input: platform.TextInputState{Active: true, Client: client}}

		wantUnits := uint(len(utf16.Encode([]rune(gbk))))
		var actual nsRange
		as := s.substring(nsRange{Location: 0, Length: wantUnits}, &actual)
		if as == 0 {
			t.Fatal("substring returned nil NSAttributedString")
		}
		gotLen := sendInt(send(as, "string"), "length")
		if actual.Location != 0 || actual.Length != wantUnits {
			t.Fatalf("actual = %+v, want {Location:0 Length:%d}", actual, wantUnits)
		}
		if gotLen != int(actual.Length) {
			t.Fatalf("NSAttributedString UTF-16 length = %d, want %d", gotLen, actual.Length)
		}

		// 大范围溢出不回绕成 Start > End。
		_ = s.substring(nsRange{Location: ^uint(0) - 5, Length: 100}, nil)
		if client.got.Start != 1<<31 || client.got.End != 1<<31 {
			t.Fatalf("overflow range = %+v, want {Start:%d End:%d}", client.got, 1<<31, 1<<31)
		}
		cr := clientRange(nsRange{Location: ^uint(0) - 5, Length: 100})
		if cr == nil || cr.Start != 1<<31 || cr.End != 1<<31 {
			t.Fatalf("clientRange overflow = %+v", cr)
		}

		// 非 client 分支的 textRange、substring 和辅助功能 attributedAccessString 遇到回绕长度时不越界 panic。
		plain := &surface{input: platform.TextInputState{Active: true, Text: "abcdef"}}
		if from, to := plain.textRange(nsRange{Location: 1, Length: ^uint(0)}); from != 1 || to != 6 {
			t.Fatalf("textRange overflow = (%d, %d), want (1, 6)", from, to)
		}
		var plainActual nsRange
		plainAS := plain.substring(nsRange{Location: 1, Length: ^uint(0)}, &plainActual)
		if plainAS == 0 || plainActual.Location != 1 || plainActual.Length != 5 {
			t.Fatalf("plain substring overflow = (0x%x, %+v)", plainAS, plainActual)
		}
		if got := goString(send(plainAS, "string")); got != "bcdef" {
			t.Fatalf("plain substring text = %q, want %q", got, "bcdef")
		}
		node := platform.AccessNode{Value: "abcdef"}
		accAS := attributedAccessString(&node, nsRange{Location: 1, Length: ^uint(0)})
		if accAS == 0 {
			t.Fatal("attributedAccessString overflow returned nil")
		}
		if got := goString(send(accAS, "string")); got != "bcdef" {
			t.Fatalf("attributedAccessString text = %q, want %q", got, "bcdef")
		}
	})
}

func TestPosseDarwinClientMarkedDiscard(t *testing.T) {
	discards := 0
	origDiscard := discardMarkedText
	discardMarkedText = func(id) { discards++ }
	t.Cleanup(func() { discardMarkedText = origDiscard })

	client := &stubTextClient{text: "hello"}
	state := platform.TextInputState{Active: true, Client: client}
	s := &surface{input: state}

	// Start OS-driven IME composition on client.
	s.setMarkedText("ni", nsRange{Location: 2}, nsRange{Location: nsNotFound})
	if !s.clientMarked {
		t.Fatal("expected clientMarked=true after setMarkedText")
	}
	// While client still reports an active marked range, SetTextInput must not discard.
	s.SetTextInput(state)
	if discards != 0 || !s.clientMarked {
		t.Fatalf("unexpected discard while marked range still active: discards=%d clientMarked=%v", discards, s.clientMarked)
	}

	// Client clears its marked range internally (e.g. pointer click or undo).
	client.UnmarkText()
	s.SetTextInput(state)
	if discards != 1 || s.clientMarked {
		t.Fatalf("SetTextInput did not discard OS IME after internal unmark: discards=%d clientMarked=%v", discards, s.clientMarked)
	}

	// Also verify synchronous syncClientMarked (used on PointerDown / KeyPressed).
	s.setMarkedText("hao", nsRange{Location: 3}, nsRange{Location: nsNotFound})
	if !s.clientMarked {
		t.Fatal("expected clientMarked=true on second composition")
	}
	client.UnmarkText()
	s.syncClientMarked()
	if discards != 2 || s.clientMarked {
		t.Fatalf("syncClientMarked did not discard OS IME immediately: discards=%d clientMarked=%v", discards, s.clientMarked)
	}
}
