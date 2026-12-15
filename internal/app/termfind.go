package app

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// termFind 是终端的查找栏，搜索交给终端插件（libghostty 的 find）：窗口这份内核的屏幕和回滚区，
// 和常驻进程的一样大。只认原文，ASCII 字母不分大小写；程序还在输出时命中跟着变。
// 状态跟着终端视图走，切到别的终端就没了；被常驻进程断开、重新接入时由 ensureView 带到新视图上。
type termFind struct {
	open  bool
	query string
	// focus：查找栏搭出来时把焦点给输入框。⌘F 和紧跟着按的键常在同一批事件里、在搭界面之前就派给了终端，
	// 这期间的字由 termFindText、回车退格这些键由 termFindKey 接住，不发给程序
	focus bool
	// healed：这次搜索已经替插件选回过一次命中（见 termFindBar），之后选中的命中再没了就不管，免得把视口拽走
	healed bool
}

// search 从头搜 query。
func (f *termFind) search(v *termView) {
	f.healed = false
	v.term.Search(f.query)
}

// openTermFind 是终端里的 ⌘F：打开查找栏；有选中的文字就拿它当搜索词（只取单行的）。
func (a *app) openTermFind(v *termView) {
	f := &v.find
	if sel := v.term.Selection(); sel != "" && !strings.Contains(sel, "\n") {
		f.query = sel
	}
	// 关掉再打开时接着搜上次的词
	if f.query != "" {
		f.search(v)
	}
	f.open, f.focus = true, true
	// 延后到下一帧挂载查找栏并聚焦输入框，同一批事件里紧跟 ⌘F 的按键由 termFindText/termFindKey 接住。
	notify := a.markDirty
	if v != nil && a.disc.termViews[v.id] == v {
		notify = a.markDiscDirty
	}
	if c := a.sigs.postCtx.Load(); c != nil {
		c.Post(notify)
	} else {
		notify()
	}
}

// termFindText 是终端的 OnText：查找栏刚打开、输入框还没拿到焦点时，打的字接到搜索词后面，不发给程序。
func (a *app) termFindText(v *termView, text string) bool {
	f := &v.find
	if !a.live(v) || !f.open || !f.focus {
		return false
	}
	f.query += text
	f.search(v)
	return true
}

// termFindKey 和 termFindText 管同一段时间里不出字的键：照输入框的意思处理回车、⇧回车、退格和 Esc，
// 方向键、Tab 和带 Control 的键吞掉，都不发给程序（回车会提交 Claude 输入框里的内容，⌃C 会打断它）。
// 带 Command 的照常交给快捷键；出字的键返回假，字随后经 OnText 进来。
func (a *app) termFindKey(v *termView, mods ui.Modifiers, key ui.Key) bool {
	f := &v.find
	if !a.live(v) || !f.open || !f.focus || mods&ui.Super != 0 {
		return false
	}
	switch key {
	case ui.KeyEnter:
		if mods&ui.Shift != 0 {
			v.term.SearchPrevious()
		} else {
			v.term.SearchNext()
		}
	case ui.KeyBackspace:
		if _, n := utf8.DecodeLastRuneInString(f.query); n > 0 {
			f.query = f.query[:len(f.query)-n]
			f.search(v)
		}
	case ui.KeyEscape:
		a.closeTermFind(v)
	case ui.KeyTab, ui.KeyDelete, ui.KeyUp, ui.KeyDown, ui.KeyLeft, ui.KeyRight,
		ui.KeyHome, ui.KeyEnd, ui.KeyPageUp, ui.KeyPageDown:
	default:
		return mods&ui.Ctrl != 0
	}
	return true
}

func (a *app) closeTermFind(v *termView) {
	v.find = termFind{query: v.find.query}
	v.term.EndSearch()
	if v != nil && a.disc.termViews[v.id] == v {
		a.disc.focusTermID = v.id
		a.markDiscDirty()
		return
	}
	a.focusTerm = true
	a.markDirty()
}

// focusedFindingTerm 返回当前键盘焦点所在、且查找栏开着的终端视图（含 Tab 切到非焦点格的情况）。
func (a *app) focusedFindingTerm() *termView {
	for i := range min(len(a.cols), maxColumns) {
		if v := a.panes[i]; v != nil && v.find.open && a.termAreaRef[i].FocusWithin() {
			return v
		}
	}
	for _, v := range a.disc.termViews {
		if v != nil && v.find.open && v.area.FocusWithin() {
			return v
		}
	}
	return nil
}

// termFinding 报告有终端的查找栏开着且键盘焦点在它的区域里（终端或查找栏），这时 ⌘G、⇧⌘G 归它。
func (a *app) termFinding() bool {
	return a.focusedFindingTerm() != nil
}

// termFindKeys 在查找栏开着时绑定跳转快捷键：⌘G 往上（更早的输出），⇧⌘G 往下。按键跟着编辑器的查找下一个、上一个。
// 窗口的快捷键先于焦点拿到按键，焦点在终端里或输入框里都认。
func (a *app) termFindKeys() {
	a.bindShortcut("editor.findNext", func() {
		if v := a.focusedFindingTerm(); v != nil {
			v.term.SearchNext()
			a.markDirty()
		}
	})
	a.bindShortcut("editor.findPrevious", func() {
		if v := a.focusedFindingTerm(); v != nil {
			v.term.SearchPrevious()
			a.markDirty()
		}
	})
}

// termFindBar 画浮在终端右上角的查找栏（独立于外层 reactive 稳定挂载，输入时不重建输入框丢失焦点）。
// agent 终端多一个"在历史里搜"：Claude 重画时连回滚区一起清掉、Codex 在备用屏幕上，终端里只搜得到眼前这一屏。
func (a *app) termFindBar(v *termView, fallbackCur *terminalInfo) {
	ui.Show(func() bool {
		a.sigs.track()
		if a.disc.termViews[v.id] == v {
			a.sigs.discSig().Get()
		}
		return v.find.open
	}, func() {
		f := &v.find
		c := ui.Current()
		liveCur := func() *terminalInfo {
			if _, live := a.findTerminal(v.id); live != nil {
				return live
			}
			return fallbackCur
		}
		querySig := ui.NewSignal(f.query)
		statusSig := ui.NewSignal(v.term.SearchStatus())

		var pollCancel func()
		stopPoll := func() {
			if pollCancel != nil {
				pollCancel()
				pollCancel = nil
			}
		}
		ui.OnCleanup(stopPoll)

		var syncSearch func()
		syncSearch = func() {
			st := v.term.SearchStatus()
			switch {
			case f.query != "" && st.Text != f.query:
				// 重新接入后的新终端还没在搜
				f.search(v)
				st = v.term.SearchStatus()
			case !f.healed && st.Total > 0 && st.Selected == 0 && !st.Searching:
				// 搜索刚开始时终端改了尺寸，插件就丢了选中的命中、也不再选：选回最新的那个，每次搜索只补一次
				f.healed = true
				v.term.SearchNext()
				st = v.term.SearchStatus()
			}
			if statusSig.Peek() != st {
				statusSig.Set(st)
			}
			// 搜索还在终端后台推进时按帧节拍回查进度，完成后自动停表。
			if st.Searching && c != nil {
				if pollCancel == nil {
					pollCancel = c.After(16*time.Millisecond, func() {
						pollCancel = nil
						syncSearch()
					})
				}
			} else {
				stopPoll()
			}
		}
		syncSearch()

		m := L()
		panel := floating(ui.Column().Key("term-find").Style(
			s.Position(s.Absolute),
			s.Top(8),
			s.Right(func() float32 {
				a.sigs.track()
				cur := liveCur()
				right := float32(findBarRight)
				if cur != nil && (cur.Agent != "" || a.taskByWorker(cur.ID) != nil) && !a.state.SessionButtonsHidden {
					right += sessionColWidth() // 让开右上角那一列会话按钮
				}
				return right
			}),
			s.Padding(4),
			s.Gap(2),
		)).Role(ui.RoleToolbar).Label(m.TermFindLabel()).Style(s.Cursor(s.CursorDefault))

		var in *ui.TextInputElement
		panel.Children(func() {
			ui.Row().Style(s.Gap(2), s.Align(s.Center)).Children(func() {
				in = fieldBox(querySig, &f.query, m.TermFindLabel(), 220, 220, false, nil)
				ui.Watch(querySig.Get, func(val, _ string) {
					f.query = val
				})
				if f.focus {
					in.Focus()
					f.focus = false
				}
				in.OnChange(func() {
					f.query = querySig.Peek()
					f.search(v)
					syncSearch()
				})
				in.OnShortcut(ui.Shift, ui.KeyEnter, func() {
					v.term.SearchPrevious()
					syncSearch()
				})
				in.OnSubmit(func() {
					v.term.SearchNext()
					syncSearch()
				})
				in.OnShortcut(0, ui.KeyEscape, func() {
					a.closeTermFind(v)
				})
				ui.Text(func() string {
					st := statusSig.Get()
					q := querySig.Get()
					switch {
					case q == "":
						return ""
					case st.Total == 0 && st.Searching:
						return m.TermFindSearching()
					case st.Total == 0:
						return m.TermFindNoResults()
					case st.Selected == 0:
						return fmt.Sprint(st.Total)
					}
					return fmt.Sprintf("%d/%d", st.Selected, st.Total)
				}).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.MinWidth(sz(56)), s.TextAlign(s.Center)).Role(ui.RoleStatus)
				iconButtonSized(iconArrowUp, a.withKey(m.TermFindUpTip(), "editor.findNext"), compactBox(), smallIcon()).OnClick(func() {
					v.term.SearchNext()
					syncSearch()
				})
				iconButtonSized(iconArrowDown, a.withKey(m.TermFindDownTip(), "editor.findPrevious"), compactBox(), smallIcon()).OnClick(func() {
					v.term.SearchPrevious()
					syncSearch()
				})
				if cur := liveCur(); cur != nil && cur.Agent != "" {
					iconButtonSized(iconHistory, m.TermFindInHistory(), compactBox(), smallIcon()).OnClick(func() {
						a.searchInHistory(f.query, cur.Agent)
						a.markDirty()
					})
				}
				iconButtonSized(iconClose, L().FilesFindClose(), compactBox(), smallIcon()).OnClick(func() {
					a.closeTermFind(v)
				})
			})
			ui.Show(func() bool {
				cur := liveCur()
				st := statusSig.Get()
				q := querySig.Get()
				return cur != nil && cur.Agent != "" && q != "" && st.Total == 0 && !st.Searching
			}, func() {
				// 搜不到时把话说明白，免得以为查找坏了
				ui.Row().Style(s.Padding(4, 8, 2, 8), s.Gap(6), s.Align(s.Center)).Children(func() {
					ui.Text(m.TermFindHistoryHint()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Shrink(1))
					ui.Spacer()
					pressable(textButton(m.TermFindInHistory())).OnClick(func() {
						if cur := liveCur(); cur != nil {
							a.searchInHistory(f.query, cur.Agent)
							a.markDirty()
						}
					})
				})
			})
		})
		ui.Watch(func() [2]uint64 {
			disc := uint64(0)
			if a.disc.termViews[v.id] == v {
				disc = a.sigs.discSig().Get()
			}
			return [2]uint64{a.sigs.track(), disc}
		}, func(_, _ [2]uint64) {
			if !f.open {
				return
			}
			if querySig.Peek() != f.query {
				querySig.Set(f.query)
			}
			if f.focus && in != nil {
				in.Focus()
				f.focus = false
			}
			syncSearch()
		})
	})
}

// searchInHistory 跳到历史页，按 agent 筛选、搜 query。
func (a *app) searchInHistory(query, agent string) {
	h := &a.history
	h.query = query
	if i := slices.Index(historyAgents, agent); i >= 0 {
		h.agent = i
	}
	// 历史页出现时（setHistoryVisible）按这个词查
	a.selected, a.revealSel = historyBoardID, true
}
