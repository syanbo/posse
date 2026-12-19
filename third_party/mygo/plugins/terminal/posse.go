package terminal

import (
	"regexp"
	"time"

	"github.com/egoist/mygo/plugins/terminal/internal/vt"
)

// Posse: 非主权并发端在发生主动键鼠交互后的短窗口内放行程序 OSC 52 写剪贴板，
// 既支持远端 TUI（如 Codex、tmux、vim）在当前桌面复制，又不让空闲桌面被另一端覆盖剪贴板。
const passiveClipboardWindow = 5 * time.Second

func (t *Terminal) markUserInput() {
	t.lastUserInput.Store(time.Now().UnixNano())
}

func (t *Terminal) recentUserInput() bool {
	ts := t.lastUserInput.Load()
	if ts == 0 {
		return false
	}
	d := time.Since(time.Unix(0, ts))
	return d >= 0 && d <= passiveClipboardWindow
}

// encodeCopyKey 在 t.mu 已持有时编码 Kitty 复制快捷键，非 Kitty 模式返回 nil。
func (v *view) encodeCopyKey() []byte {
	t := v.t
	if t.term == nil {
		return nil
	}
	ev := vt.KeyEvent{
		Action:    vt.KeyPress,
		Key:       vt.KeyC,
		Mods:      vt.ModCtrl | vt.ModShift,
		Unshifted: 'c',
	}
	if goos == "darwin" {
		ev.Mods = vt.ModSuper
		ev.Text = "c"
	}
	if v.keys == nil {
		var err error
		if v.keys, err = vt.NewKeyEncoder(); err != nil {
			return nil
		}
	}
	v.keys.Sync(t.term, t.opts.OptionAsAlt)
	b := v.keys.Encode(ev)
	if len(b) < 2 || b[len(b)-1] != 'u' {
		return nil
	}
	return append([]byte(nil), b...)
}

// canForwardCopyKey 报告当前终端是否可把无原生选区的复制命令转发给启用 Kitty 协议的程序。
func (v *view) canForwardCopyKey() bool {
	t := v.t
	if t.ReadOnly() {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(v.encodeCopyKey()) > 0
}

// Posse: 终端自身无选区时（如 Codex 等全屏 TUI 开启鼠标跟踪并自行维护选区），
// 若程序启用了 Kitty 键盘协议（CSI ... u），将复制快捷键转发给程序（macOS 为 ⌘C / CSI 99;9u，
// 其他平台为 Ctrl+Shift+C / CSI 99;6u），由程序把内部选区写入剪贴板或经 OSC 52 回写；
// 传统模式与 modifyOtherKeys 不发送，避免误发 \x03 或未知控制序列。
func (v *view) forwardCopyKey() bool {
	t := v.t
	if t.ReadOnly() {
		return false
	}
	t.mu.Lock()
	seq := v.encodeCopyKey()
	if len(seq) == 0 {
		t.mu.Unlock()
		return false
	}
	onForward := t.opts.OnForwardCopy
	t.markUserInput()
	t.mu.Unlock()
	if onForward != nil && onForward(seq) {
		return true
	}
	t.in.push(seq)
	return true
}

// Posse: 连接在读输出的协程交出状态，不能让界面线程等 SSH 握手。
type stateConn interface {
	TerminalState() (cols, rows int, readOnly bool, err error)
}

// ReadOnly 在握手期间也返回 true，避免尚未取得控制时的操作迟到执行。Posse。
func (t *Terminal) ReadOnly() bool { return t.readOnly.Load() }

// Posse: 只在启动和首次握手时调用；控制转移由服务端断开连接后重新接入。
func (t *Terminal) setReadOnly(readOnly bool) {
	t.in.mu.Lock()
	t.in.blocked = readOnly
	t.readOnly.Store(readOnly)
	t.in.mu.Unlock()
}

func (t *Terminal) readConnState() bool {
	conn, ok := t.src.(stateConn)
	if !ok {
		return true
	}
	cols, rows, readOnly, err := conn.TerminalState()
	if err != nil {
		return false
	}
	// Posse: 整帧到齐后再在同一把锁里设网格、回放；不能让 paint 插到快照分片之间。
	var snapshot []byte
	if source, ok := t.src.(interface{ TerminalSnapshot() ([]byte, error) }); ok {
		if snapshot, err = source.TerminalSnapshot(); err != nil {
			return false
		}
	}
	t.mu.Lock()
	if t.closed || t.term == nil {
		t.mu.Unlock()
		return false
	}
	if cols > 0 && rows > 0 {
		t.size.cols, t.size.rows = cols, rows
		t.term.Resize(cols, rows, t.size.cellW, t.size.cellH)
	}
	passive := false
	if qa, ok := t.src.(interface{ AnswerQueries() bool }); ok {
		passive = !qa.AnswerQueries()
	}
	t.passiveQueries.Store(passive)
	t.setReadOnly(t.opts.ReadOnly || readOnly)
	t.term.Write(snapshot)
	ev := t.events
	t.events = events{}
	title := ""
	if ev.title {
		title = t.term.Title()
	}
	t.awaitingState = false
	t.mu.Unlock()
	t.fire(ev, title)
	t.redraw()
	return true
}

// SetResizeDeferred 控制是否因外部布局动画暂时冻结终端网格与 PTY Resize。
// 解除冻结时触发重绘，下一帧按最终视口尺寸一次性提交。Posse。
func (t *Terminal) SetResizeDeferred(deferred bool) {
	if t.resizeDeferred.Swap(deferred) && !deferred {
		t.redraw()
	}
}

// sizePinned 报告连接要求本地网格停在握手尺寸上。手机占着终端时，常驻进程不按窗口改 PTY，
// 本地若跟着窗口变宽，之后的输出会对不齐。
func (t *Terminal) sizePinned() bool {
	p, ok := t.src.(interface{ SizePinned() bool })
	return ok && p.SizePinned()
}

// keepPinnedGrid 只更新格子的像素大小，列数行数留在握手回来的尺寸。
// 窗口想要的列数仍告诉连接，手机离开或电脑收回尺寸时按它恢复。t.mu 已持有。
func (t *Terminal) keepPinnedGrid(s gridSize) {
	if t.term == nil {
		return
	}
	if s.cellW != t.size.cellW || s.cellH != t.size.cellH {
		t.size.cellW, t.size.cellH = s.cellW, s.cellH
		t.term.Resize(t.size.cols, t.size.rows, s.cellW, s.cellH)
	}
	if s != t.asked && sizedConn(t.src) {
		t.asked = s
		t.resizeConn(t.src, s)
	}
}

// What Posse adds to the terminal's API, kept in a file of its own so that
// upgrading MyGo merges less. (Posse)

// Selection returns the selected text, "" when nothing is selected, for a
// context menu of the app's own (Options.ContextMenu).
func (t *Terminal) Selection() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return ""
	}
	text, ok := t.selectionText()
	if !ok {
		return ""
	}
	return text
}

// PasteClipboard pastes the clipboard as the Paste item of the terminal's
// menu does, through Options.OnPaste, on the main thread.
func (t *Terminal) PasteClipboard() {
	if t.v != nil {
		t.v.paste()
	}
}

// SelectAll selects the whole scrollback and screen, as the Select All
// item of the terminal's menu does.
func (t *Terminal) SelectAll() {
	if t.v != nil {
		t.v.selectAll()
	}
}

// ScrollToEdge scrolls the scrollback to its top, or to the bottom where
// the screen is, for Command-Up and Command-Down.
func (t *Terminal) ScrollToEdge(top bool) {
	if t.v == nil {
		return
	}
	if top {
		t.v.scrollBack(ActionScrollToTop)
	} else {
		t.v.scrollBack(ActionScrollToBottom)
	}
}

// AltScreen reports whether a full-screen program (vim, less) shows its
// alternate screen: its editing keys leave those programs the keys.
func (t *Terminal) AltScreen() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.term != nil && t.term.AltScreen()
}

// Posse：BracketedPaste 报告当前终端程序是否开启了括号粘贴模式（DECSET 2004）。
func (t *Terminal) BracketedPaste() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.term != nil && t.term.Mode(vt.ModeBracketedPaste)
}

// Posse：SetImageLimit 运行时更新 Kitty 图形存储字节上限（0 表示禁用并清空已存图片），同时触发重绘。
func (t *Terminal) SetImageLimit(bytes uint64) {
	t.mu.Lock()
	if t.term != nil {
		t.term.SetImageLimit(bytes)
	}
	t.mu.Unlock()
	t.redraw()
}

// imageTagPattern is an agent's placeholder for an image pasted into its
// prompt, as Claude Code's "[Image #1]": plain text until the prompt is
// sent, which Options.LinkUsable and LinkClick turn into the image's file.
var imageTagPattern = regexp.MustCompile(`\[Image #\d+\]`)
