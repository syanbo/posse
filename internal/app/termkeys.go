package app

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/locales"
)

// 终端里的常用快捷键，照 macOS 上 Ghostty、iTerm 和 Orca 的默认：
// 终端视图把带 Command 的键都交给 app，Option 也不当 Meta，所以这些键要在 OnKey 里自己处理。

// termEditKeys 是按行、按词移动和删除，发 readline 认的控制字符：zsh、bash 和 Claude、Codex 的输入框都认。
// 键在快捷键表里（keymap.go）。
var termEditKeys = []struct{ id, seq string }{
	{"termLineStart", "\x01"},    // 行首（Ctrl+A）
	{"termLineEnd", "\x05"},      // 行尾（Ctrl+E）
	{"termKillLine", "\x15"},     // 删到行首（Ctrl+U）
	{"termWordLeft", "\x1bb"},    // 上一个词（Meta+B）
	{"termWordRight", "\x1bf"},   // 下一个词（Meta+F）
	{"termKillWord", "\x1b\x7f"}, // 删前一个词（Meta+退格）
}

// termKey 是终端的 OnKey：报告这个键是不是 Posse 处理掉了。
func (a *app) termKey(v *termView, id string, mods ui.Modifiers, key ui.Key) bool {
	// 链接卡片不拿焦点，Esc 先到这里：关卡片，不发给终端里的程序（Claude、Codex 收到 Esc 会中断这一轮）
	if card := a.linkCard; card != nil && mods == 0 && key == ui.KeyEscape && (card.term == "" || card.term == id) {
		a.linkCard = nil
		return true
	}
	t := v.term
	if t == nil {
		return false
	}
	// ⌘A 不在这里：Edit 菜单的"全选"已经交给终端视图
	if a.keyRec != nil {
		return false
	}
	if a.termFindKey(v, mods, key) {
		return true
	}
	// 全屏程序里也能查：查的是它这一屏
	if a.keyIs("termFind", mods, key) && a.live(v) {
		a.openTermFind(v)
		return true
	}
	if a.splitKey(v, mods, key) {
		return true
	}
	if a.keyIs("toggleCardView", mods, key) {
		if a.screenSaverBlocking() {
			return true
		}
		if w, term := a.findTerminal(id); w != nil && canFlipCardMode(term) {
			if !a.focusTerm {
				a.focusPaneOf(w, v)
			}
			a.toggleCardMode(id)
			return true
		}
		return false
	}
	if a.keyIs("termCopySingleLine", mods, key) {
		if sel := t.Selection(); sel != "" {
			writeTextClipboard(joinSelectionSingleLine(sel))
			v.copySeq.Add(1)
			return true
		}
		return false
	}
	if a.keyIs("termClear", mods, key) {
		a.clearTerminal(appL(), v, id)
		return true
	}
	// 全屏程序（vim、less）有自己的按键，下面这些原样交给它
	if t.AltScreen() {
		return false
	}
	switch {
	case a.keyIs("termTop", mods, key):
		t.ScrollToEdge(true)
		return true
	case a.keyIs("termBottom", mods, key):
		t.ScrollToEdge(false)
		return true
	case a.keyIs("termNewline", mods, key):
		// Claude、Codex 的输入框里 Ctrl+J 是换行不发送；Shift+Enter 默认编出来和回车一样，会直接发送
		if _, ti := a.findTerminal(id); ti != nil && (ti.Agent == "claude" || ti.Agent == "codex") {
			t.Send([]byte{'\n'})
			return true
		}
		return false
	}
	for _, e := range termEditKeys {
		if a.keyIs(e.id, mods, key) {
			t.Send([]byte(e.seq))
			return true
		}
	}
	return false
}

// termClearSeq 和常驻进程清屏时用的一样：清屏、清回滚区、光标回左上角。
const termClearSeq = "\x1b[H\x1b[2J\x1b[3J"

// clearTerminal 是 ⌘K：由常驻进程清屏并清空回滚区（之后重新接入也是空的），再给程序发 Ctrl+L 重画提示符。
func (a *app) clearTerminal(m locales.Messages, v *termView, id string) {
	if v == nil || v.term == nil || v.term.ReadOnly() {
		return
	}
	r := a.request()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := r.invoke(ctx, "terminal.clear", map[string]any{"terminal": id, "redraw": true}, nil)
		var re *rpc.Error
		switch {
		case errors.As(err, &re) && re.Code == rpc.CodeUnknown:
			// 常驻进程还是没有这个接口的旧版本：只清界面这边，切走再接入时回滚区会回来
			r.update(func() {
				if a.live(v) && v.term != nil {
					v.term.Feed([]byte(termClearSeq))
					v.term.Send([]byte{0x0c})
				}
			})
		case err != nil:
			r.update(func() { a.err = m.TermClearError(errtext.Text(err)) })
		}
	}()
}

// forwardRemoteCopyKey 在连接远端 macOS 主机时，将无终端原生选区的 Kitty 复制键交给远端 daemon 执行：
// 远端 macOS 程序（如 Codex）可能直接写远端 NSPasteboard 而不发 OSC 52，
// daemon 仅在版本号递增时回传新文本并写回本机剪贴板；旧版远端 daemon 自动退回直接写 PTY 流。
func (a *app) forwardRemoteCopyKey(v *termView, id string, seq []byte) bool {
	if !a.remoteHost() || a.targetPlatform() != "darwin" || v == nil || v.term == nil || v.term.ReadOnly() || len(seq) == 0 {
		return false
	}
	r := a.request()
	if !r.canWrite() {
		return false
	}
	data := string(seq)
	copyGen := v.copySeq.Add(1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var res struct {
			Changed bool   `json:"changed"`
			Text    string `json:"text"`
		}
		err := r.invoke(ctx, "terminal.copyKey", map[string]any{
			"terminal": id,
			"data":     data,
		}, &res)
		var re *rpc.Error
		switch {
		case errors.As(err, &re) && re.Code == rpc.CodeUnknown:
			// 旧版远端常驻进程尚未提供 terminal.copyKey：退回把复制键直接写进 PTY 流。
			r.update(func() {
				if a.live(v) && v.term != nil && !v.term.ReadOnly() {
					v.term.Send([]byte(data))
				}
			})
		case err == nil && res.Changed && res.Text != "":
			r.update(func() {
				if a.live(v) && v.copySeq.Load() == copyGen {
					writeTextClipboard(res.Text)
				}
			})
		}
	}()
	return true
}

// stepTab 是 ⌘⇧] / ⌘⇧[（和 ⌃Tab / ⌃⇧Tab）：按侧栏从上到下的顺序切到下一个 / 上一个标签，侧栏的高亮只往一个方向走。
// 一个工作区里先是不在侧栏里的终端（已退出的、等着恢复的 shell）和文件（侧栏里高亮工作区那一行），再是侧栏里列在它下面的会话（agent 和 shell）。
// 到头了切到下一个 / 上一个有标签的工作区（跨项目），停在它的第一个 / 最后一个标签；只有这一个工作区有标签时在它里面绕回来。
func (a *app) stepTab(w *workspace, dir int) {
	// 侧栏跟着滚到切过去的那一行，收着的项目、worker 展开
	a.revealSel = true
	tabs := a.tabOrder(w)
	// 按画面上显示的标签找：还没选过时显示的是标签栏的第一个终端，不一定是这个顺序的第一个
	cur := 0
	curKey := a.currentKey(w)
	if curKey == "" {
		if t := a.currentTerminal(w); t != nil {
			curKey = t.ID
		}
	}
	if curKey != "" {
		cur = max(slices.IndexFunc(tabs, func(t tabStop) bool { return t.key() == curKey }), 0)
	}
	if i := cur + dir; i >= 0 && i < len(tabs) {
		a.selectTab(w, tabs[i])
		return
	}
	if next := a.stepWorkspace(w, dir); next != nil {
		a.autoSaveActiveDoc(w)
		tabs := a.tabOrder(next)
		i := 0
		if dir < 0 {
			i = len(tabs) - 1
		}
		a.selected = next.ID
		a.selectTab(next, tabs[i])
		return
	}
	if len(tabs) > 1 {
		a.selectTab(w, tabs[(cur+dir+len(tabs))%len(tabs)])
	} else if len(tabs) == 1 && a.parkedPreviewFocused(w) {
		a.selectTab(w, tabs[0])
	}
}

// tabStop 是标签栏里的一个标签：终端或打开的文件。
type tabStop struct {
	term string
	doc  *fileDoc
}

func (t tabStop) key() string {
	if t.doc != nil {
		return docKey(t.doc)
	}
	return t.term
}

// tabOrder 是工作区的标签按侧栏的顺序：不在侧栏里的终端和文件按标签栏的先后，再是侧栏里的会话按侧栏的先后
// （worker 跟在派发它的会话后面，和 sessionRows 一样）。
func (a *app) tabOrder(w *workspace) []tabStop {
	var tabs []tabStop
	open := a.openTerminals(w)
	sessions := sidebarSessions(open)
	for _, t := range open {
		if !slices.ContainsFunc(sessions, func(s terminalInfo) bool { return s.ID == t.ID }) {
			tabs = append(tabs, tabStop{term: t.ID})
		}
	}
	if v := a.files[w.ID]; v != nil {
		for _, d := range v.docs {
			tabs = append(tabs, tabStop{doc: d})
		}
	}
	top, children := a.sessionTree(sessions)
	// 和 sessionRows 一样多留一层余量，防止数据成环时无限递归
	var walk func(list []sessionNode, depth int)
	walk = func(list []sessionNode, depth int) {
		for _, n := range list {
			tabs = append(tabs, tabStop{term: n.term.ID})
			if depth < 4 {
				walk(children[n.term.ID], depth+1)
			}
		}
	}
	walk(top, 0)
	return tabs
}

func (a *app) selectTab(w *workspace, t tabStop) {
	key := t.key()
	prev := a.currentKey(w)
	if w != nil && w.ID == a.selected {
		targetCol := a.colOf(key)
		if targetCol < 0 {
			targetCol = a.pane
		}
		if a.parkedPreviewFocused(w) || a.parkedPreviewCol(w) == targetCol || (a.parkedPreview.wsID != "" && a.parkedPreview.wsID != w.ID) {
			a.clearParkedPreview()
		}
	}
	a.selectKey(w, key, true)
	a.rememberTabReturn(w, key, prev)
}

// stepWorkspace 按侧栏的顺序（置顶草稿，再是各项目及其工作区）找 w 之后 / 之前第一个有标签的工作区，到头了绕回来；
// 没有别的就返回 nil。
func (a *app) stepWorkspace(w *workspace, dir int) *workspace {
	var order []*workspace
	at := -1
	add := func(item *workspace) {
		if item.ID == w.ID {
			at = len(order)
		}
		order = append(order, item)
	}
	if cw := a.chatWorkspace(); cw != nil && a.chatOnly(a.byProject[cw.ProjectID]) {
		add(cw)
	}
	for _, p := range a.projects {
		ws := a.byProject[p.ID]
		if a.chatOnly(ws) {
			continue
		}
		for i := range ws {
			add(&ws[i])
		}
	}
	if at < 0 {
		return nil
	}
	n := len(order)
	for k := 1; k < n; k++ {
		if x := order[((at+dir*k)%n+n)%n]; len(a.tabOrder(x)) > 0 {
			return x
		}
	}
	return nil
}
