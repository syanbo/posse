package app

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// docFind 是不用编辑器显示文件内容的视图（Markdown 预览、Annotate）的查找栏，样子和按键照编辑器自带的：
// ⌘F 打开，回车、⌘G 下一个，⇧回车、⇧⌘G 上一个，Esc 关闭；不分大小写。
// 命中由视图自己数：Markdown 预览在搭界面时按顺序数（total），Annotate 的行是按需搭的，预先算好。
type docFind struct {
	open   bool
	query  string
	cur    int  // 当前是第几个命中
	n      int  // 上一帧数到的命中数，跳转按它算
	total  int  // 这一帧正在数的命中数
	focus  bool // 下一帧把焦点给输入框
	scroll bool // 把当前命中滚进视野
}

// words 是交给 markRanges 的搜索词；栏关着或没输入时为空。
func (f *docFind) words() []string {
	if !f.open || f.query == "" {
		return nil
	}
	return []string{strings.ToLower(f.query)}
}

// shortcuts 在视图搭内容之前调用：⌘F 打开，栏开着时 ⌘G、⇧⌘G 跳。按键跟着编辑器的查找（快捷键表里的 editor.find 等）。
// 分栏时只有焦点格（且键盘焦点不在其它格里）才注册窗口级快捷键，其余格只绑定在自身容器 scope 上，避免抢走终端或编辑器的 ⌘F。
func (f *docFind) shortcuts(a *app, scope ui.Element) {
	if a.docFindPressed(scope, "editor.find") {
		f.open, f.focus, f.scroll = true, true, true
	}
	if !f.open {
		return
	}
	switch {
	case a.docFindPressed(scope, "editor.findNext"):
		f.step(1)
	case a.docFindPressed(scope, "editor.findPrevious"):
		f.step(-1)
	}
}

func (a *app) docFindPressed(scope ui.Element, id string) bool {
	// 始终先注册元素级快捷键：焦点在当前文档格或查找栏内时优先命中自身，
	// 避免另一格已打开查找栏的代码编辑器抢走窗口级 ⌘G / ⇧⌘G。
	inScope := scope != (ui.Element{}) && a.pressedIn(scope, id)
	if a.docFocusPane && !a.focusInOtherPane() {
		win := a.pressed(id)
		return inScope || win
	}
	return inScope
}

// focusInOtherPane 报告键盘焦点是否在非焦点格的内容区中（例如用 Tab 移到另一格终端或编辑器时）。
func (a *app) focusInOtherPane() bool {
	c := ui.Current()
	for i := range min(len(a.cols), maxColumns) {
		// TODO(mygo 1.0): c.FocusWithin(h) is gone: el.FocusWithin() in a binding, on the ui.Element itself
		if i != a.pane && c.FocusWithin(a.paneRef[i]) {
			return true
		}
	}
	return false
}

// paneFindActive 报告当前是否应把 ⇧⌘G 让给任意可见分栏格的编辑器或查找栏，不触发开关改动页。
func (a *app) paneFindActive(w *workspace) bool {
	c := ui.Current()
	if a.termFinding() {
		return true
	}
	for i, col := range a.cols {
		if i >= maxColumns {
			break
		}
		d := a.docByKey(w, col.active)
		if d == nil {
			continue
		}
		// TODO(mygo 1.0): c.FocusWithin(h) is gone: el.FocusWithin() in a binding, on the ui.Element itself
		if c.FocusWithin(d.edRef) {
			return true
		}
		if d.finding() && (i == a.pane && !a.focusInOtherPane() || c.FocusWithin(a.paneRef[i])) {
			return true
		}
	}
	return false
}

func (f *docFind) step(d int) {
	if f.n == 0 {
		return
	}
	f.cur = ((f.cur+d)%f.n + f.n) % f.n
	f.scroll = true
}

// begin、end 包住一帧的计数；内容改了命中变少时当前项退到最后一个。
func (f *docFind) begin() { f.total = 0 }

func (f *docFind) end() {
	f.n = f.total
	if f.cur >= f.n {
		f.cur = max(f.n-1, 0)
	}
	if f.n == 0 {
		f.scroll = false
	}
}

// reveal 在 el 里含有当前命中（编号从 from 到 total）且要滚动时把它滚进视野，返回 el。
func (f *docFind) reveal(el ui.Element, from int) ui.Element {
	if f.scroll && from <= f.cur && f.cur < f.total {
		// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
		el.ScrollIntoView()
		f.scroll = false
	}
	return el
}

// bar 画浮在视图右上角的查找栏，放在视图最外层的容器里、内容之后。
// 关闭时把键盘焦点还给所属文档容器 scope，避免焦点归零后再次按 ⌘F 或方向键失效。
func (f *docFind) bar(a *app, scope ui.Element) {
	if !f.open {
		return
	}
	a.findBar(findBarSpec{
		key: "doc-find", label: L().FilesFind(), right: findBarRight,
		query: &f.query, focus: &f.focus,
		changed: func() { f.cur, f.scroll = 0, true },
		submit:  func() { f.step(1) }, submitBack: func() { f.step(-1) },
		up: func() { f.step(-1) }, down: func() { f.step(1) },
		upTip: a.withKey(L().FilesFindPrevious(), "editor.findPrevious"), downTip: a.withKey(L().FilesFindNext(), "editor.findNext"),
		close: func() {
			f.open = false
			if scope != (ui.Element{}) {
				// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
				scope.Focus()
			}
		},
		status: func() string {
			switch {
			case f.query == "":
				return ""
			case f.n == 0:
				return L().FilesFindNoResults()
			}
			return fmt.Sprintf("%d/%d", f.cur+1, f.n)
		},
	})
}

// findBarRight 是查找栏离视图右边的距离。
const findBarRight = 20

// findBarSpec 是一个查找栏：搜什么、按键和按钮各做什么。预览、Annotate 和终端的查找栏样子、按键都一样。
type findBarSpec struct {
	key, label string
	right      float32
	query      *string
	focus      *bool // 为真时这一帧把焦点给输入框
	// changed 在输入框改了之后调用；submit、submitBack 是回车、⇧回车；up、down 是两个箭头按钮
	changed, submit, submitBack, up, down, close func()
	upTip, downTip                               string
	status                                       func() string // 输入框处理完再取：第几个 / 共几个
	extra                                        func()        // 关闭按钮前面多放的按钮
	below                                        func()        // 输入框那一行下面
}

// findBar 画浮在视图右上角的查找栏。
func (a *app) findBar(s findBarSpec) {
	// TODO(mygo 1.0): .Right(s.right) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Right(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	panel := floating(ui.Column().Key(s.key).Style(style.Position(style.Absolute), style.Top(8), style.Right(s.right), style.Padding(4), style.Gap(2))).
		Role(ui.RoleToolbar).Label(s.label).Style(style.Cursor(style.CursorDefault))
	panel.Children(func() {
		ui.Row().Style(style.Gap(2), style.Align(style.Center)).Children(func() {
			in := fieldInputWidth(s.query, s.label, 220)
			if *s.focus {
				// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
				in.Focus()
				*s.focus = false
			}
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
			// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
			switch {
			case in.Changed():
				s.changed()
			case in.Shortcut(ui.Shift, ui.KeyEnter):
				s.submitBack()
			case in.Submitted():
				s.submit()
			case in.Shortcut(0, ui.KeyEscape):
				s.close()
			}
			ui.Text(s.status()).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.MinWidth(sz(56)), style.TextAlign(style.Center)).Role(ui.RoleStatus)
			iconButtonSized(iconArrowUp, s.upTip, compactBox(), smallIcon()).OnClick(func() {
				s.up()
			})
			iconButtonSized(iconArrowDown, s.downTip, compactBox(), smallIcon()).OnClick(func() {
				s.down()
			})
			if s.extra != nil {
				s.extra()
			}
			iconButtonSized(iconClose, L().FilesFindClose(), compactBox(), smallIcon()).OnClick(func() {
				s.close()
			})
		})
		if s.below != nil {
			s.below()
		}
	})
}
