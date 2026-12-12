package terminal

import (
	"fmt"
	"image/png"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

var posseFill = style.Of(style.Width(style.Fill), style.Height(style.Fill))

func newPosseTermTester(term *Terminal, w, h float32, focus bool) *ui.Tester {
	tt := ui.NewTester(func() {
		el := View(term).Style(posseFill)
		if focus {
			el.Focus()
		}
	}, w, h)
	posseTermFrame(tt)
	return tt
}

func posseTermFrame(tt *ui.Tester) {
	tt.Frame()
	tt.Frame()
}

// Posse: 用通道控制握手，不靠休眠猜读协程走到了哪一步。
type viewerTestConn struct {
	net.Conn
	gate            chan struct{}
	reading         chan struct{}
	once            sync.Once
	viewer          bool
	cols, rows      int
	snapshotGate    chan struct{}
	snapshotWaiting chan struct{}
	snapshot        []byte
}

func (c *viewerTestConn) TerminalState() (int, int, bool, error) {
	<-c.gate
	return c.cols, c.rows, c.viewer, nil
}

func (c *viewerTestConn) TerminalSnapshot() ([]byte, error) {
	if c.snapshotGate != nil {
		close(c.snapshotWaiting)
		<-c.snapshotGate
	}
	return c.snapshot, nil
}

func (c *viewerTestConn) Read(p []byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	return c.Conn.Read(p)
}

func viewerTestWait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Minute):
		t.Fatal("terminal event did not arrive")
	}
}

func newViewerTest(t *testing.T, viewer bool, opts Options) (*Terminal, *viewerTestConn, net.Conn, <-chan []byte) {
	t.Helper()
	local, peer := net.Pipe()
	conn := &viewerTestConn{Conn: local, gate: make(chan struct{}), reading: make(chan struct{}), viewer: viewer, cols: 20, rows: 6}
	opts.Conn = conn
	term, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(peer); out <- b }()
	t.Cleanup(func() { term.Close(); peer.Close() })
	return term, conn, peer, out
}

func TestPosseViewerGridAndInput(t *testing.T) {
	var pasted, cleared int
	term, conn, _, out := newViewerTest(t, true, Options{
		OnPaste: func(transfer.Data) bool { pasted++; return true },
		OnClear: func(Clear) bool { cleared++; return true },
	})
	if !term.ReadOnly() {
		t.Fatal("input enabled before handshake")
	}
	term.Send([]byte("before handshake"))
	close(conn.gate)
	viewerTestWait(t, conn.reading)
	if cols, rows := term.Size(); cols != 20 || rows != 6 {
		t.Fatalf("grid = %dx%d", cols, rows)
	}
	term.Feed([]byte("12345678901234567890X"))
	term.mu.Lock()
	row, _ := term.term.RowText(1)
	term.mu.Unlock()
	if !strings.HasPrefix(string(row), "X") {
		t.Fatalf("snapshot wrapped at wrong grid: %q", string(row))
	}

	tt := newPosseTermTester(term, 500, 260, false)
	if cols, rows := term.Size(); cols != 20 || rows != 6 {
		t.Fatalf("view resized viewer to %dx%d", cols, rows)
	}
	for i := range 40 {
		term.Feed([]byte(fmt.Sprintf("\r\nline %02d", i)))
	}
	term.Feed([]byte("\x1b[2J\x1b[Halpha beta\r\ngamma delta\x1b[?1000h\x1b[?1006h\x1b[?1004h"))
	posseTermFrame(tt)
	v := term.v
	x, y := float32(v.ox)+float32(v.cellW)/2, float32(v.oy)+float32(v.cellH)/2
	tt.Press(ui.Point{X: x, Y: y}, 0)
	tt.MoveTo(ui.Point{X: x + float32(9*v.cellW), Y: y})
	tt.Release(ui.Point{X: x + float32(9*v.cellW), Y: y})
	posseTermFrame(tt)
	selection := term.Selection()
	if dir := os.Getenv("POSSE_PREVIEW_DIR"); dir != "" {
		for _, dark := range []bool{false, true} {
			tt.SetDark(dark)
			posseTermFrame(tt)
			f, err := os.Create(filepath.Join(dir, fmt.Sprintf("terminal-viewer-dark-%t.png", dark)))
			if err != nil {
				t.Fatal(err)
			}
			err = png.Encode(f, tt.Image())
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if !strings.Contains(selection, "alpha") {
		t.Fatalf("mouse tracking prevented selection: %q", selection)
	}
	tt.Key(ui.Cmd, ui.KeyC)
	if tt.Clipboard() != selection {
		t.Fatalf("copy = %q, want %q", tt.Clipboard(), selection)
	}
	term.SelectAll()
	selection = term.Selection()
	tt.Type("ignored")
	tt.Key(0, ui.KeyEnter)
	if term.Selection() != selection {
		t.Fatal("ignored input cleared selection")
	}
	tt.SetClipboard("do not paste")
	term.PasteClipboard()
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Key(ui.Cmd, ui.KeyK)
	term.ClearScreen()
	term.ClearScrollback()
	term.PasteData(transfer.New(transfer.NewItem(transfer.Lazy(transfer.Text, func() ([]byte, error) {
		t.Error("viewer read clipboard provider")
		return []byte("secret"), nil
	}))))
	if pasted != 0 || cleared != 0 {
		t.Fatalf("write callbacks: paste=%d clear=%d", pasted, cleared)
	}
	term.Feed([]byte("\x1b[c\x1b[6n\x1b]10;?\x07\x1b]52;c;?\x07\x1b]52;c;c2VjcmV0\x07"))
	posseTermFrame(tt)
	if tt.Clipboard() != "do not paste" {
		t.Fatal("program changed viewer clipboard")
	}
	tt.Scroll(ui.Point{X: x, Y: y}, 0, -100)
	posseTermFrame(tt)
	term.mu.Lock()
	atBottom := term.term.AtBottom()
	term.mu.Unlock()
	if atBottom {
		t.Fatal("viewer wheel did not scroll local history")
	}
	term.Feed([]byte("\x1b[?1049h\x1b[?1007h"))
	tt.Scroll(ui.Point{X: x, Y: y}, 0, 100)
	tt.Resize(300, 160)
	posseTermFrame(tt)
	if cols, rows := term.Size(); cols != 20 || rows != 6 {
		t.Fatalf("resized viewer = %dx%d", cols, rows)
	}
	term.Close()
	if b := <-out; len(b) != 0 {
		t.Fatalf("viewer wrote %q", b)
	}
}

type pinConn struct {
	viewerTestConn
	pinned bool
	mu     sync.Mutex
	got    [][2]int
}

func (c *pinConn) SizePinned() bool { return c.pinned }

func (c *pinConn) Resize(cols, rows int) error {
	c.mu.Lock()
	c.got = append(c.got, [2]int{cols, rows})
	c.mu.Unlock()
	return nil
}

func TestPossePinnedGridKeepsHandshakeSize(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run(fmt.Sprintf("pinned=%t", pinned), func(t *testing.T) {
			local, peer := net.Pipe()
			conn := &pinConn{
				viewerTestConn: viewerTestConn{Conn: local, gate: make(chan struct{}), reading: make(chan struct{}), cols: 30, rows: 10},
				pinned:         pinned,
			}
			term, err := New(Options{Conn: conn})
			if err != nil {
				t.Fatal(err)
			}
			out := make(chan []byte, 1)
			go func() { b, _ := io.ReadAll(peer); out <- b }()
			t.Cleanup(func() {
				term.Close()
				peer.Close()
				<-out
			})
			close(conn.gate)
			viewerTestWait(t, conn.reading)
			newPosseTermTester(term, 900, 400, false)
			cols, rows := term.Size()
			deadline := time.Now().Add(2 * time.Second)
			var got [][2]int
			for {
				conn.mu.Lock()
				got = append([][2]int(nil), conn.got...)
				conn.mu.Unlock()
				if len(got) > 0 || time.Now().After(deadline) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if pinned {
				if cols != 30 || rows != 10 {
					t.Fatalf("pinned grid = %dx%d", cols, rows)
				}
				if len(got) == 0 || got[len(got)-1][0] <= 30 {
					t.Fatalf("window size not reported: %v", got)
				}
				return
			}
			if cols <= 30 {
				t.Fatalf("controller grid = %dx%d, want the view", cols, rows)
			}
		})
	}
}

func TestPosseHandshakeDropsEarlyInput(t *testing.T) {
	term, conn, _, out := newViewerTest(t, false, Options{})
	term.Send([]byte("early"))
	v := &view{t: term}
	v.keyDown(ui.KeyEvent{Key: ui.KeyA})
	close(conn.gate)
	viewerTestWait(t, conn.reading)
	if term.ReadOnly() {
		t.Fatal("controller stayed read-only")
	}
	term.Feed([]byte("\x1b[>3u"))
	v.typed("a")
	v.KeyReleased(ui.KeyEvent{Key: ui.KeyA})
	v.KeyReleased(ui.KeyEvent{Key: ui.KeyB})
	term.Send([]byte("accepted"))
	written := make(chan struct{})
	term.in.pushDone(nil, func() { close(written) })
	viewerTestWait(t, written)
	term.Close()
	if b := <-out; string(b) != "\x1b[98;1:3uaccepted" {
		t.Fatalf("controller wrote %q", b)
	}
}

type passiveQueryConn struct {
	*viewerTestConn
	answerQueries bool
}

func (c *passiveQueryConn) AnswerQueries() bool { return c.answerQueries }

func TestPossePassiveQueriesAllowsInputDropsAutoReply(t *testing.T) {
	local, peer := net.Pipe()
	base := &viewerTestConn{
		Conn:     local,
		cols:     80,
		rows:     24,
		gate:     make(chan struct{}),
		reading:  make(chan struct{}),
		snapshot: []byte("\x1b[c"), // Primary DA 查询：被动端不应自动回复
	}
	conn := &passiveQueryConn{viewerTestConn: base, answerQueries: false}
	term, err := New(Options{Conn: conn})
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(peer); out <- b }()
	t.Cleanup(func() { term.Close(); peer.Close() })

	close(base.gate)
	viewerTestWait(t, base.reading)
	if term.ReadOnly() {
		t.Fatal("passive query writer should not be read-only")
	}
	// 运行期间再收到 DA 查询也不应回复，OSC 52 写剪贴板与读剪贴板均静默忽略，但用户 Send 输入应正常透传
	term.Feed([]byte("\x1b[c\x1b]52;c;aGVsbG8=\x07\x1b]52;c;?\x07"))
	term.Send([]byte("user-typed"))
	written := make(chan struct{})
	term.in.pushDone(nil, func() { close(written) })
	viewerTestWait(t, written)
	term.mu.Lock()
	clipOutN := len(term.clipOut)
	clipReadN := len(term.clipReads)
	term.mu.Unlock()
	if clipOutN != 0 || clipReadN != 0 {
		t.Fatalf("passive query writer queued clipboard actions: out=%d reads=%d", clipOutN, clipReadN)
	}
	term.Close()
	if got := string(<-out); got != "user-typed" {
		t.Fatalf("passive query writer sent %q, want only %q", got, "user-typed")
	}
}

func TestPosseResizeDeferred(t *testing.T) {
	local, peer := net.Pipe()
	conn := &pinConn{
		viewerTestConn: viewerTestConn{Conn: local, gate: make(chan struct{}), reading: make(chan struct{}), cols: 40, rows: 12},
	}
	term, err := New(Options{Conn: conn})
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(peer); out <- b }()
	t.Cleanup(func() {
		term.Close()
		peer.Close()
		<-out
	})
	close(conn.gate)
	viewerTestWait(t, conn.reading)
	tt := newPosseTermTester(term, 400, 300, false)
	baseCols, baseRows := term.Size()
	if baseCols <= 0 || baseRows <= 0 {
		t.Fatalf("initial grid = %dx%d", baseCols, baseRows)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn.mu.Lock()
		n := len(conn.got)
		conn.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	conn.mu.Lock()
	conn.got = nil
	conn.mu.Unlock()

	term.SetResizeDeferred(true)
	tt.Resize(700, 300)
	posseTermFrame(tt)
	tt.Resize(900, 300)
	posseTermFrame(tt)
	if cols, rows := term.Size(); cols != baseCols || rows != baseRows {
		t.Fatalf("grid changed while deferred: %dx%d, want %dx%d", cols, rows, baseCols, baseRows)
	}
	time.Sleep(30 * time.Millisecond)
	conn.mu.Lock()
	mid := len(conn.got)
	conn.mu.Unlock()
	if mid != 0 {
		t.Fatalf("conn resized while deferred: %d times", mid)
	}

	term.SetResizeDeferred(false)
	posseTermFrame(tt)
	if cols, _ := term.Size(); cols <= baseCols {
		t.Fatalf("grid did not commit after un-deferring: %d <= %d", cols, baseCols)
	}
	deadline = time.Now().Add(2 * time.Second)
	var final [][2]int
	for time.Now().Before(deadline) {
		conn.mu.Lock()
		final = append([][2]int(nil), conn.got...)
		conn.mu.Unlock()
		if len(final) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(final) != 1 || final[0][0] <= baseCols {
		t.Fatalf("final conn resizes = %v, want single wider resize", final)
	}
}

func TestPosseCopyKeyForwardsToKittyProgram(t *testing.T) {
	origGOOS := goos
	goos = "darwin"
	t.Cleanup(func() { goos = origGOOS })

	drain := func(t *testing.T, term *Terminal, peer net.Conn) string {
		t.Helper()
		written := make(chan struct{})
		term.in.pushDone(nil, func() { close(written) })
		viewerTestWait(t, written)
		term.Close()
		b, _ := io.ReadAll(peer)
		return string(b)
	}

	t.Run("legacy and modifyOtherKeys send nothing without selection", func(t *testing.T) {
		for _, seq := range []string{"", "\x1b[>4;2m"} {
			term, conn, _, out := newViewerTest(t, false, Options{})
			close(conn.gate)
			viewerTestWait(t, conn.reading)
			if seq != "" {
				term.Feed([]byte(seq))
			}
			tt := newPosseTermTester(term, 500, 260, true)
			tt.Command("copy")
			tt.Key(ui.Cmd, ui.KeyC)
			written := make(chan struct{})
			term.in.pushDone(nil, func() { close(written) })
			viewerTestWait(t, written)
			term.Close()
			if got := string(<-out); got != "" {
				t.Fatalf("mode %q: copy without selection sent %q, want empty", seq, got)
			}
		}
	})

	t.Run("kitty protocol forwards Cmd+C when no native selection", func(t *testing.T) {
		local, peer := net.Pipe()
		conn := &viewerTestConn{Conn: local, gate: make(chan struct{}), reading: make(chan struct{}), cols: 80, rows: 24}
		term, err := New(Options{Conn: conn})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { term.Close(); peer.Close() })
		out := make(chan string, 1)
		go func() { b, _ := io.ReadAll(peer); out <- string(b) }()
		close(conn.gate)
		viewerTestWait(t, conn.reading)
		// 模拟 Codex 开启 Kitty 键盘协议（CSI > 7 u）与鼠标跟踪
		term.Feed([]byte("\x1b[>7u\x1b[?1000h\x1b[?1006h"))
		tt := newPosseTermTester(term, 600, 300, true)
		tt.Command("copy")
		tt.Key(ui.Cmd, ui.KeyC)
		written := make(chan struct{})
		term.in.pushDone(nil, func() { close(written) })
		viewerTestWait(t, written)
		term.Close()
		got := <-out
		// 两次复制（菜单命令 + 快捷键）均应向程序发送 Kitty 协议的 Super+C（CSI 99;9u）
		if got != "\x1b[99;9u\x1b[99;9u" {
			t.Fatalf("kitty Cmd+C forwarded %q, want %q", got, "\x1b[99;9u\x1b[99;9u")
		}
	})

	t.Run("native selection copies locally without forwarding", func(t *testing.T) {
		local, peer := net.Pipe()
		conn := &viewerTestConn{Conn: local, gate: make(chan struct{}), reading: make(chan struct{}), cols: 80, rows: 24}
		term, err := New(Options{Conn: conn})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { term.Close(); peer.Close() })
		close(conn.gate)
		viewerTestWait(t, conn.reading)
		term.Feed([]byte("hello native\x1b[>7u"))
		tt := newPosseTermTester(term, 600, 300, true)
		term.SelectAll()
		tt.Command("copy")
		if got := tt.Clipboard(); !strings.Contains(got, "hello native") {
			t.Fatalf("clipboard = %q, want hello native", got)
		}
		if sent := drain(t, term, peer); sent != "" {
			t.Fatalf("copy with native selection forwarded %q", sent)
		}
	})

	t.Run("read-only viewer never forwards Cmd+C", func(t *testing.T) {
		term, conn, _, out := newViewerTest(t, true, Options{})
		close(conn.gate)
		viewerTestWait(t, conn.reading)
		term.Feed([]byte("\x1b[>7u"))
		tt := newPosseTermTester(term, 600, 300, true)
		tt.Command("copy")
		tt.Key(ui.Cmd, ui.KeyC)
		term.Close()
		if got := string(<-out); got != "" {
			t.Fatalf("read-only viewer forwarded %q", got)
		}
	})

	t.Run("OnForwardCopy host interception and fallback", func(t *testing.T) {
		var gotSeqs []string
		intercept := true
		local, peer := net.Pipe()
		conn := &viewerTestConn{Conn: local, gate: make(chan struct{}), reading: make(chan struct{}), cols: 80, rows: 24}
		term, err := New(Options{
			Conn: conn,
			OnForwardCopy: func(seq []byte) bool {
				gotSeqs = append(gotSeqs, string(seq))
				return intercept
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { term.Close(); peer.Close() })
		out := make(chan string, 1)
		go func() { b, _ := io.ReadAll(peer); out <- string(b) }()
		close(conn.gate)
		viewerTestWait(t, conn.reading)
		term.Feed([]byte("\x1b[>7u"))
		tt := newPosseTermTester(term, 600, 300, true)
		// 宿主接管时不直接写 PTY 流
		tt.Command("copy")
		// 宿主返回 false 时退回直接写 PTY 流
		intercept = false
		tt.Command("copy")
		written := make(chan struct{})
		term.in.pushDone(nil, func() { close(written) })
		viewerTestWait(t, written)
		term.Close()
		if len(gotSeqs) != 2 || gotSeqs[0] != "\x1b[99;9u" || gotSeqs[1] != "\x1b[99;9u" {
			t.Fatalf("OnForwardCopy got %q, want two %q", gotSeqs, "\x1b[99;9u")
		}
		if got := <-out; got != "\x1b[99;9u" {
			t.Fatalf("PTY output = %q, want single fallback %q", got, "\x1b[99;9u")
		}
	})

	t.Run("non-darwin forwards Ctrl+Shift+C only in Kitty mode", func(t *testing.T) {
		goos = "linux"
		t.Cleanup(func() { goos = "darwin" })
		for _, tc := range []struct {
			name string
			mode string
			want string
		}{
			{"legacy never sends Ctrl+C", "", ""},
			{"modifyOtherKeys skipped", "\x1b[>4;2m", ""},
			{"kitty sends Ctrl+Shift+C", "\x1b[>7u", "\x1b[99;6u"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				local, peer := net.Pipe()
				conn := &viewerTestConn{Conn: local, gate: make(chan struct{}), reading: make(chan struct{}), cols: 80, rows: 24}
				term, err := New(Options{Conn: conn})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { term.Close(); peer.Close() })
				out := make(chan string, 1)
				go func() { b, _ := io.ReadAll(peer); out <- string(b) }()
				close(conn.gate)
				viewerTestWait(t, conn.reading)
				if tc.mode != "" {
					term.Feed([]byte(tc.mode))
				}
				tt := newPosseTermTester(term, 600, 300, true)
				tt.Command("copy")
				written := make(chan struct{})
				term.in.pushDone(nil, func() { close(written) })
				viewerTestWait(t, written)
				term.Close()
				if got := <-out; got != tc.want {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
			})
		}
	})
}

func TestPossePassiveQueriesOSC52AfterActiveCopy(t *testing.T) {
	origGOOS := goos
	goos = "darwin"
	t.Cleanup(func() { goos = origGOOS })

	local, peer := net.Pipe()
	base := &viewerTestConn{
		Conn:    local,
		cols:    80,
		rows:    24,
		gate:    make(chan struct{}),
		reading: make(chan struct{}),
	}
	conn := &passiveQueryConn{viewerTestConn: base, answerQueries: false}
	term, err := New(Options{Conn: conn})
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(peer); out <- b }()
	t.Cleanup(func() { term.Close(); peer.Close() })

	close(base.gate)
	viewerTestWait(t, base.reading)
	term.Feed([]byte("\x1b[>7u\x1b[?1000h\x1b[?1003h\x1b[?1006h"))
	tt := newPosseTermTester(term, 600, 300, true)
	tt.SetClipboard("initial")

	// 1. 无主动交互与仅鼠标悬停（1003h）都不放行非主权并发端的 OSC 52。
	tt.MoveTo(ui.Point{X: 40, Y: 40})
	posseTermFrame(tt)
	term.Feed([]byte("\x1b]52;c;cGFzc2l2ZQ==\x07"))
	posseTermFrame(tt)
	if got := tt.Clipboard(); got != "initial" {
		t.Fatalf("passive hover allowed OSC 52 overwrite: %q", got)
	}

	// 2. 用户在本端按 ⌘C 转发给程序后，程序回写的 OSC 52 应写入本机剪贴板；
	//    同时 VT 查询与 OSC 52 读剪贴板仍保持静默拦截。
	tt.Command("copy")
	term.Feed([]byte("\x1b[c\x1b]52;c;?\x07\x1b]52;c;54On5b2V56S65L6L\x07"))
	posseTermFrame(tt)
	if got := tt.Clipboard(); got != "烧录示例" {
		t.Fatalf("clipboard after active Cmd+C = %q, want %q", got, "烧录示例")
	}

	// 3. 交互时间窗过期后，未操作端的 OSC 52 重新被拦截；鼠标按下/松开（Codex 划选）会再次放行。
	term.lastUserInput.Store(time.Now().Add(-passiveClipboardWindow - time.Second).UnixNano())
	term.Feed([]byte("\x1b]52;c;c3RhbGU=\x07"))
	posseTermFrame(tt)
	if got := tt.Clipboard(); got != "烧录示例" {
		t.Fatalf("expired passive window allowed OSC 52 overwrite: %q", got)
	}
	v := term.v
	x, y := float32(v.ox)+float32(v.cellW)/2, float32(v.oy)+float32(v.cellH)/2
	tt.Press(ui.Point{X: x, Y: y}, 0)
	tt.MoveTo(ui.Point{X: x + float32(4*v.cellW), Y: y})
	tt.Release(ui.Point{X: x + float32(4*v.cellW), Y: y})
	term.Feed([]byte("\x1b]52;c;ZHJhZy1jb3B5\x07"))
	posseTermFrame(tt)
	if got := tt.Clipboard(); got != "drag-copy" {
		t.Fatalf("clipboard after mouse select = %q, want %q", got, "drag-copy")
	}

	written := make(chan struct{})
	term.in.pushDone(nil, func() { close(written) })
	viewerTestWait(t, written)
	term.Close()
	sent := string(<-out)
	if !strings.Contains(sent, "\x1b[99;9u") {
		t.Fatalf("expected forwarded Cmd+C in PTY input, got %q", sent)
	}
	if strings.Contains(sent, "\x1b[?") && !strings.Contains(sent, "\x1b[<") {
		t.Fatalf("passive query desktop unexpectedly replied to DA query: %q", sent)
	}
}

func TestPosseContextMenuLinksAndOnText(t *testing.T) {
	var ctxPts [][2]float32
	var hovered []string
	var clicked []struct {
		link string
		mods ui.Modifiers
	}
	var takenText []string

	term, conn, _, out := newViewerTest(t, false, Options{
		ContextMenu: func(x, y float32) { ctxPts = append(ctxPts, [2]float32{x, y}) },
		OnHoverLink: func(link string) { hovered = append(hovered, link) },
		LinkClick: func(link string, mods ui.Modifiers) bool {
			clicked = append(clicked, struct {
				link string
				mods ui.Modifiers
			}{link, mods})
			return true
		},
		OnText: func(text string) bool {
			takenText = append(takenText, text)
			return true
		},
	})
	close(conn.gate)
	viewerTestWait(t, conn.reading)
	term.Feed([]byte("see https://example.com/ok here"))

	tt := ui.NewTester(func() {
		ui.Box().Style(posseFill, style.Padding(50, 0, 0, 100)).Children(func() {
			el := View(term).Style(posseFill)
			el.Focus()
		})
	}, 600, 300)
	posseTermFrame(tt)

	// 1. 自绘右键菜单：传出窗口坐标，不弹出原生或内置菜单。
	tt.RightClickAt(ui.Point{X: 160, Y: 90})
	posseTermFrame(tt)
	if len(ctxPts) != 1 || ctxPts[0] != [2]float32{160, 90} {
		t.Fatalf("ContextMenu pts = %v, want [[160 90]]", ctxPts)
	}
	if len(tt.Menu()) != 0 || tt.SystemMenu() != nil {
		t.Fatalf("built-in menu opened unexpectedly: items=%v sys=%v", tt.Menu(), tt.SystemMenu())
	}

	// 2. 悬停链接无需按 Cmd 即可触发 OnHoverLink 与手型光标；单击与 Cmd+点击均触发 LinkClick。
	v := term.v
	lx := float32(100) + float32(v.ox)/v.scale + float32(8*v.cellW)/v.scale
	ly := float32(50) + float32(v.oy)/v.scale + float32(v.cellH)/v.scale/2
	tt.MoveTo(ui.Point{X: lx, Y: ly})
	posseTermFrame(tt)
	if len(hovered) == 0 || hovered[len(hovered)-1] != "https://example.com/ok" {
		t.Fatalf("hovered = %v, want https://example.com/ok", hovered)
	}
	if tt.Cursor() != style.CursorPointer {
		t.Fatalf("cursor over link = %v, want CursorPointer", tt.Cursor())
	}
	tt.ClickAt(ui.Point{X: lx, Y: ly})
	posseTermFrame(tt)
	tt.Press(ui.Point{X: lx, Y: ly}, ui.Cmd)
	tt.Release(ui.Point{X: lx, Y: ly})
	posseTermFrame(tt)
	if len(clicked) != 2 || clicked[0].link != "https://example.com/ok" || clicked[0].mods != 0 ||
		clicked[1].link != "https://example.com/ok" || clicked[1].mods&ui.Cmd == 0 {
		t.Fatalf("LinkClick = %+v", clicked)
	}

	// 3. OnText 拦截输入后不发往 PTY。
	tt.Type("hello")
	posseTermFrame(tt)
	if strings.Join(takenText, "") != "hello" {
		t.Fatalf("OnText = %v, want hello", takenText)
	}
	written := make(chan struct{})
	term.in.pushDone(nil, func() { close(written) })
	viewerTestWait(t, written)
	term.Close()
	if got := string(<-out); got != "" {
		t.Fatalf("OnText leaked %q to PTY", got)
	}
}
