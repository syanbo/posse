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
	open     bool
	query    string
	cur      int  // 当前是第几个命中
	n        int  // 上一帧数到的命中数，跳转按它算
	total    int  // 这一帧正在数的命中数
	focus    bool // 下一帧把焦点给输入框
	scroll   bool // 把当前命中滚进视野
	animated bool // 本次打开已播过入场动画，输入检索词重建不再重播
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
	bind := func(id string, fn func()) {
		if scope != (ui.Element{}) {
			a.bindShortcutIn(scope, id, fn)
		}
		if a.docFocusPane {
			a.bindShortcut(id, func() {
				if !a.focusInOtherPane() {
					fn()
				}
			})
		}
	}
	bind("editor.find", func() {
		f.open, f.focus, f.scroll = true, true, true
	})
	if !f.open {
		return
	}
	bind("editor.findNext", func() {
		f.step(1)
	})
	bind("editor.findPrevious", func() {
		f.step(-1)
	})
}

// focusInOtherPane 报告键盘焦点是否在非焦点格的内容区中（例如用 Tab 移到另一格终端或编辑器时）。
func (a *app) focusInOtherPane() bool {
	for i := range min(len(a.cols), maxColumns) {
		if i != a.pane && a.paneRef[i].FocusWithin() {
			return true
		}
	}
	return false
}

// paneFindActive 报告当前是否应把 ⇧⌘G 让给任意可见分栏格的编辑器、查找栏或 B 面/历史查找栏，不触发开关改动页。
func (a *app) paneFindActive(w *workspace) bool {
	if a.termFinding() {
		return true
	}
	if a.previewingParked(w) != nil && a.parkedPreview.detail != nil &&
		a.parkedPreview.detail.chatView != nil && a.parkedPreview.detail.chatView.findOpen {
		pi := a.parkedPreviewCol(w)
		if pi < 0 || (pi == a.pane && !a.focusInOtherPane()) || (pi < maxColumns && a.paneRef[pi].FocusWithin()) {
			return true
		}
	}
	for i, col := range a.cols {
		if i >= maxColumns {
			break
		}
		if isTermKey(col.active) {
			if cv := a.cardViews[col.active]; cv != nil && cv.findOpen && a.isCardMode(col.active) {
				if i == a.pane && !a.focusInOtherPane() || a.paneRef[i].FocusWithin() {
					return true
				}
			}
		}
		d := a.docByKey(w, col.active)
		if d == nil {
			continue
		}
		if d.edRef.FocusWithin() {
			return true
		}
		if d.finding() && (i == a.pane && !a.focusInOtherPane() || a.paneRef[i].FocusWithin()) {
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
		el.ScrollIntoView(ui.ScrollIntoViewOptions{})
		f.scroll = false
	}
	return el
}

// bar 画浮在视图右上角的查找栏，放在视图最外层的容器里、内容之后。
// 关闭时把键盘焦点还给所属文档容器 scope，避免焦点归零后再次按 ⌘F 或方向键失效。
func (f *docFind) bar(a *app, scope ui.Element) {
	if !f.open {
		f.animated = false
		return
	}
	a.findBar(findBarSpec{
		key: "doc-find", label: L().FilesFind(), right: findBarRight,
		query: &f.query, focus: &f.focus, animated: &f.animated,
		changed: func() { f.cur, f.scroll = 0, true },
		submit:  func() { f.step(1) }, submitBack: func() { f.step(-1) },
		up: func() { f.step(-1) }, down: func() { f.step(1) },
		upTip: a.withKey(L().FilesFindPrevious(), "editor.findPrevious"), downTip: a.withKey(L().FilesFindNext(), "editor.findNext"),
		close: func() {
			f.open, f.animated = false, false
			if scope != (ui.Element{}) {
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
	animated   *bool // 本次打开是否已播过入场动画
	// changed 在输入框改了之后调用；submit、submitBack 是回车、⇧回车；up、down 是两个箭头按钮
	changed, submit, submitBack, up, down, close func()
	upTip, downTip                               string
	status                                       func() string // 输入框处理完再取：第几个 / 共几个
	extra                                        func()        // 关闭按钮前面多放的按钮
	below                                        func()        // 输入框那一行下面
}

// syncFieldBox 委托 style.go 中的 fieldBox（已同步写回 *value 并跨重建继承选区）。
func syncFieldBox(value *string, placeholder string, width float32, clearable bool, trailing func(), onClear ...func()) *ui.TextInputElement {
	return fieldBox(ptrSignal(value, nil), value, placeholder, width, width, clearable, trailing, onClear...)
}

// findBar 画浮在视图右上角的查找栏。
func (a *app) findBar(s findBarSpec) {
	panel := floatingOnce(ui.Column().Key(s.key).Style(style.Position(style.Absolute), style.Top(8), style.Right(s.right), style.Padding(4), style.Gap(2)), s.animated).
		Role(ui.RoleToolbar).Label(s.label)
	panel.Children(func() {
		ui.Row().Style(style.Gap(2), style.Align(style.Center)).Children(func() {
			in := syncFieldBox(s.query, s.label, 220, false, nil)
			if *s.focus {
				in.Focus()
				*s.focus = false
			}
			in.OnChange(func() {
				// 重建查找栏后立刻恢复输入框焦点，保证连续输入不丢字符
				*s.focus = true
				s.changed()
				a.markDirty()
			})
			in.OnShortcut(ui.Shift, ui.KeyEnter, func() {
				s.submitBack()
				a.markDirty()
			})
			in.OnSubmit(func() {
				s.submit()
				a.markDirty()
			})
			in.OnShortcut(0, ui.KeyEscape, func() {
				s.close()
				a.markDirty()
			})
			ui.Text(s.status()).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.MinWidth(sz(56)), style.TextAlign(style.Center)).Role(ui.RoleStatus)
			iconButtonSized(iconArrowUp, s.upTip, compactBox(), smallIcon()).OnClick(func() {
				s.up()
				a.markDirty()
			})
			iconButtonSized(iconArrowDown, s.downTip, compactBox(), smallIcon()).OnClick(func() {
				s.down()
				a.markDirty()
			})
			if s.extra != nil {
				s.extra()
			}
			iconButtonSized(iconClose, L().FilesFindClose(), compactBox(), smallIcon()).OnClick(func() {
				s.close()
				a.markDirty()
			})
		})
		if s.below != nil {
			s.below()
		}
	})
}
