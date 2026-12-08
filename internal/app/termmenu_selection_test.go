package app

import (
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

func TestJoinSelectionSingleLine(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "wrapped ssh command",
			in: "ssh -t -i ~/.ssh/id_laoyuegou lygpacker@172.31.10.9 'sudo sh -c \"echo \\\"172.31.10.6 zealot\\\"\"\n" +
				"      >> /etc/hosts && curl -sI https://zealot.corp.laoyuegou.com/api/health | grep -iE\n" +
				"      \"HTTP/|REMOTE|x-server\"'",
			want: "ssh -t -i ~/.ssh/id_laoyuegou lygpacker@172.31.10.9 'sudo sh -c \"echo \\\"172.31.10.6 zealot\\\"\" >> /etc/hosts && curl -sI https://zealot.corp.laoyuegou.com/api/health | grep -iE \"HTTP/|REMOTE|x-server\"'",
		},
		{
			name: "wrapped https url joins directly",
			in:   "https://example.com/very/long/\n  path/to/resource?a=1\n  &b=2",
			want: "https://example.com/very/long/path/to/resource?a=1&b=2",
		},
		{
			name: "wrapped url with dashed path segment after slash joins directly",
			in:   "https://example.com/api/\n  -v2/health",
			want: "https://example.com/api/-v2/health",
		},
		{
			name: "two separate urls join with space",
			in:   "https://example.com/a\nhttps://example.com/b",
			want: "https://example.com/a https://example.com/b",
		},
		{
			name: "url followed by cli flags or pipe joins with space",
			in:   "https://example.com/api/health\n--max-time=5\n-H\n|jq",
			want: "https://example.com/api/health --max-time=5 -H |jq",
		},
		{
			name: "wrapped path joins directly",
			in:   "/Users/dengbo/Desktop/AI/\n  Apps/posse/internal/\n  app/termmenu.go",
			want: "/Users/dengbo/Desktop/AI/Apps/posse/internal/app/termmenu.go",
		},
		{
			name: "relative wrapped path joins directly",
			in:   "./internal/app/\n  termmenu.go",
			want: "./internal/app/termmenu.go",
		},
		{
			name: "directory listing joins with space",
			in:   "cmd/\ninternal/\nlocales/",
			want: "cmd/ internal/ locales/",
		},
		{
			name: "two absolute paths join with space",
			in:   "/tmp/a/\n/var/log/b",
			want: "/tmp/a/ /var/log/b",
		},
		{
			name: "path followed by short flag joins with space",
			in:   "/tmp/a/\n-rf",
			want: "/tmp/a/ -rf",
		},
		{
			name: "explicit backslash continuation with space and tab",
			in:   "curl -sI \\\n  -H 'Accept: application/json'\t\\\n  https://example.com",
			want: "curl -sI -H 'Accept: application/json' https://example.com",
		},
		{
			name: "odd consecutive backslashes trim only continuation slash",
			in:   "echo \\\\\\\n  next",
			want: "echo \\\\ next",
		},
		{
			name: "even consecutive backslashes preserved",
			in:   "echo \\\\\n  next",
			want: "echo \\\\ next",
		},
		{
			name: "two plain words join with space",
			in:   "alpha\nbeta",
			want: "alpha beta",
		},
		{
			name: "ignores blank lines",
			in:   "\n  echo hi  \n\n  echo bye \n",
			want: "echo hi echo bye",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := joinSelectionSingleLine(tc.in); got != tc.want {
				t.Fatalf("joinSelectionSingleLine() =\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}
}

func TestTermCopySingleLineShortcut(t *testing.T) {
	a := previewApp(t)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	conn := &recordConn{nopConn: nopConn{done}}
	term, err := terminal.New(terminal.Options{Conn: conn, Font: a.termFont()})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	tv := &termView{id: "t1", term: term}
	a.panes[0] = tv
	term.Feed([]byte("      ssh host 'cmd1\r\n      && cmd2'"))
	tt := newPreviewTester(a, true)
	tt.Frame()

	var copied []string
	origWrite := writeTextClipboard
	writeTextClipboard = func(s string) { copied = append(copied, s) }
	t.Cleanup(func() { writeTextClipboard = origWrite })

	// 无选区时不拦截按键。
	if a.termKey(tv, "t1", ui.Cmd|ui.Shift, ui.KeyC) {
		t.Fatal("expected termCopySingleLine to return false with empty selection")
	}
	if len(copied) != 0 {
		t.Fatalf("unexpected clipboard write: %v", copied)
	}

	// 选中全部两行后，按 ⇧⌘C 合并成单行写入剪贴板并递增 copySeq。
	term.SelectAll()
	tt.Frame()
	if got := term.Selection(); got != "ssh host 'cmd1\n&& cmd2'" {
		t.Fatalf("Selection() = %q, want %q", got, "ssh host 'cmd1\n&& cmd2'")
	}
	seqBefore := tv.copySeq.Load()
	if !a.termKey(tv, "t1", ui.Cmd|ui.Shift, ui.KeyC) {
		t.Fatal("expected termCopySingleLine to handle ⇧⌘C when selection exists")
	}
	if tv.copySeq.Load() != seqBefore+1 {
		t.Fatalf("copySeq = %d, want %d", tv.copySeq.Load(), seqBefore+1)
	}
	if len(copied) != 1 || copied[0] != "ssh host 'cmd1 && cmd2'" {
		t.Fatalf("copied = %q, want %q", copied, "ssh host 'cmd1 && cmd2'")
	}
}

func TestTermMenuSnapshotSingleLineCopyAndStability(t *testing.T) {
	a := previewApp(t)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	conn := &recordConn{nopConn: nopConn{done}}
	term, err := terminal.New(terminal.Options{Conn: conn, Font: a.termFont()})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	tv := &termView{id: "t1", term: term}
	lm := appL()

	// 单行选区不显示“合并为单行复制”。
	singleSeq := 0
	singleMenu := newPopMenu(&singleSeq, -1)
	a.termMenuSnapshot(lm, singleMenu, tv, "t1", false, "single line")
	for _, it := range singleMenu.items {
		if it.label == lm.TermCopySingleLine() {
			t.Fatalf("single-line selection should not show %q", lm.TermCopySingleLine())
		}
	}

	// 多行选区显示“合并为单行复制”，且以同一快照执行第二遍点击不会因终端并发变化错位触发粘贴。
	var copied []string
	origWrite := writeTextClipboard
	writeTextClipboard = func(s string) { copied = append(copied, s) }
	t.Cleanup(func() { writeTextClipboard = origWrite })

	const multi = "ssh host 'echo 1\n&& echo 2'"
	pass1Seq := 0
	pass1 := newPopMenu(&pass1Seq, -1)
	a.termMenuSnapshot(lm, pass1, tv, "t1", false, multi)
	targetSeq := 0
	for _, it := range pass1.items {
		if it.label == lm.TermCopySingleLine() {
			targetSeq = it.seq
			break
		}
	}
	if targetSeq == 0 {
		t.Fatalf("multi-line selection missing %q menu item", lm.TermCopySingleLine())
	}

	// 模拟第二遍执行前底层终端选区已被并发输出清空，使用同帧快照仍精确命中单行复制而非粘贴。
	seqBefore := tv.copySeq.Load()
	pass2Seq := 0
	pass2 := newPopMenu(&pass2Seq, targetSeq)
	a.termMenuSnapshot(lm, pass2, tv, "t1", false, multi)
	if tv.copySeq.Load() != seqBefore+1 {
		t.Fatalf("copySeq = %d, want %d", tv.copySeq.Load(), seqBefore+1)
	}
	if len(copied) != 1 || copied[0] != "ssh host 'echo 1 && echo 2'" {
		t.Fatalf("copied = %q, want %q", copied, "ssh host 'echo 1 && echo 2'")
	}
}
