package app

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
// parkedPreviewView 是在当前工作区主区域只读预览侧栏固定休眠会话的状态。
type parkedPreviewView struct {
	wsID     string
	termID   string
	paneID   string
	focus    bool
	req      uint64
	cancel   context.CancelFunc
	loading  bool
	err      string
	detail   *historyDetail
	tools    bool
	messages ui.ListState
	placed   bool
}

// previewParked 在当前工作区主区域打开一个休眠固定会话的只读历史详情，不拉起进程。
func (a *app) previewParked(wsID string, term terminalInfo) {
	p := &a.parkedPreview
	same := p.wsID == wsID && p.termID == term.ID
	sameWS := a.selected == wsID
	a.selected = wsID
	if same && (p.loading || p.detail != nil || (p.err == "" && sessionID(term) == "")) {
		if w := a.workspace(wsID); w != nil {
			if pi := a.parkedPreviewCol(w); pi >= 0 && pi != a.pane {
				a.focusColumn(w, pi, true)
			}
		}
		return
	}
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.detail.closeImages()
	p.wsID, p.termID = wsID, term.ID
	p.paneID, p.focus = "", true
	// 仅在目标工作区就是当前工作区时立即绑定当前焦点格；跨工作区时等 syncColumns 同步目标布局后再绑定。
	if sameWS && a.pane >= 0 && a.pane < len(a.cols) && a.cols[a.pane].id != "" {
		p.paneID = a.cols[a.pane].id
	}
	p.detail, p.err, p.placed = nil, "", false
	// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
	p.messages = ui.ListState{}
	p.req++
	sid := sessionID(term)
	if sid == "" {
		p.loading = false
		return
	}
	p.loading = true
	req, r := p.req, a.request()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	p.cancel = cancel
	go func() {
		var d historyDetail
		err := r.invoke(ctx, "history.show", map[string]any{"session": sid, "context": true}, &d)
		cancel()
		if err == nil && d.Context == nil && r.client != nil && !r.client.Remote {
			value, _ := history.ReadContext(d.Session.Agent, d.Session.Path, d.Session.Model)
			d.Context = &value
		}
		r.update(func() {
			if p.termID != term.ID || p.req != req {
				return
			}
			p.loading = false
			p.cancel = nil
			if err != nil {
				var re *rpc.Error
				if !errors.Is(err, context.Canceled) && (!errors.As(err, &re) || re.Code != rpc.CodeNotFound) {
					p.err = errtext.Text(err)
				}
				return
			}
			p.detail.closeImages()
			d.request, d.imageReq = r, req
			p.detail = &d
		})
	}()
}

// clearParkedPreview 退出休眠固定会话的只读预览、取消在途加载并释放图片资源。
func (a *app) clearParkedPreview() {
	p := &a.parkedPreview
	if p.termID == "" && p.detail == nil && p.cancel == nil && p.err == "" {
		return
	}
	wsID, paneID := p.wsID, p.paneID
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.req++
	p.detail.closeImages()
	p.wsID, p.termID, p.paneID, p.focus = "", "", "", false
	p.loading, p.err, p.detail, p.placed = false, "", nil, false
	// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
	p.messages = ui.ListState{}
	// 预览曾撑住一个空的分屏格时，退出预览后收起该空格并把焦点交给剩余格。
	if wsID != "" && paneID != "" {
		if saved, ok := a.layoutOf(wsID); ok {
			st := saved.clone()
			if l := st.leaf(paneID); l != nil && len(l.Tabs) == 0 {
				focused := st.Focus == paneID
				prune(&st, func(n *paneNode) bool { return len(n.Tabs) > 0 })
				a.setLayout(wsID, st)
				if focused {
					if w := a.workspace(wsID); w != nil {
						next := ""
						if fl := st.leaf(st.Focus); fl != nil {
							next = fl.Active
						}
						a.selectKey(w, next, false)
					}
				}
			}
		}
	}
	// 预览期间底层文档已被全部关闭且收起回单栏时，退出预览后不再停留在空文件页。
	if wsID != "" {
		if w := a.workspace(wsID); w != nil && a.filesActive(w) {
			if v := a.files[w.ID]; v == nil || len(v.docs) == 0 {
				a.leaveFiles(w)
			}
		}
	}
}

// parkedPreviewPaneID 返回当前工作区休眠预览锚定的分屏格 ID；未预览或未锚定时为空。
func (a *app) parkedPreviewPaneID(w *workspace) string {
	if a.previewingParked(w) == nil {
		return ""
	}
	return a.parkedPreview.paneID
}

// parkedPreviewCol 返回休眠预览标签所在分屏格的下标；未在当前工作区预览时返回 -1。
func (a *app) parkedPreviewCol(w *workspace) int {
	if a.previewingParked(w) == nil || len(a.cols) == 0 {
		return -1
	}
	if id := a.parkedPreview.paneID; id != "" {
		for i, col := range a.cols {
			if col.id == id {
				return i
			}
		}
	}
	if a.pane >= 0 && a.pane < len(a.cols) {
		return a.pane
	}
	return 0
}

// parkedPreviewFocused 报告当前工作区的焦点格是否正停留在休眠预览标签上。
func (a *app) parkedPreviewFocused(w *workspace) bool {
	if a.previewingParked(w) == nil {
		return false
	}
	if len(a.cols) == 0 {
		return true
	}
	return a.parkedPreviewCol(w) == a.pane
}

// previewingParked 返回当前工作区正在预览的休眠固定会话；已恢复或不存在时自动退出预览。
func (a *app) previewingParked(w *workspace) *terminalInfo {
	p := &a.parkedPreview
	if p.termID == "" || w == nil || p.wsID != w.ID {
		return nil
	}
	for i := range w.Terminals {
		if w.Terminals[i].ID == p.termID {
			if !w.Terminals[i].Parked {
				a.clearParkedPreview()
				return nil
			}
			return &w.Terminals[i]
		}
	}
	a.clearParkedPreview()
	return nil
}

// parkedPreviewTitle 返回休眠固定会话在预览顶栏显示的标题。
func (a *app) parkedPreviewTitle(m locales.Messages, term terminalInfo) string {
	name, detail := a.terminalDisplay(m, term)
	if title := oneLine(cmp.Or(detail, name)); title != "" {
		return title
	}
	if d := a.parkedPreview.detail; d != nil {
		return cmp.Or(oneLine(d.Session.Title), d.Session.ID)
	}
	return ""
}

// parkedTab 渲染第 i 格标签栏中的休眠固定会话历史预览标签，关闭或中键仅退出预览，不取消固定。
func (a *app) parkedTab(w *workspace, term terminalInfo, i int, active, focused bool) {
	c := ui.Current()
	t, m := c.Theme(), L()
	title := a.parkedPreviewTitle(m, term)
	tip := tabTooltipWith(m, term, a.defaultTaskTitle(term))
	if tip == "" {
		tip = title
	}
	// 不用 RoleButton 包裹整行，避免 macOS 无障碍树折叠内部的关闭按钮与重命名输入框（同 tab）。
	row := ui.Row().Key("parked-tab:"+term.ID).Style(style.Height(sz(28)), style.Padding(0, 4, 0, 8), style.Gap(6), style.Radius(rControl), style.NoShrink(true), style.Align(style.Center)).Tooltip(tip)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered, closed := row.Hovered(), false
	bg := style.Transparent
	switch {
	case active:
		bg = style.Palette.SurfacePressed
	case hovered:
		bg = colors(t).wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	row.Background(row.AnimateColor("bg", bg, hover))
	renaming := a.renaming == term.ID
	if renaming && !active {
		a.finishRename(m, term)
		renaming = false
	}
	if renaming {
		// TODO(mygo 1.0): .Border is an attribute now: put s.BorderWidth(…), s.BorderColor(…) in the element's Style, given a signal or a function of the state
		row.Border(focusRing, style.Palette.Focus)
	}
	row.Children(func() {
		ringBg := colors(t).band
		if active {
			ringBg = style.Palette.SurfacePressed
		}
		a.sessionTerminalTile(term, term.Agent, smallIcon(), true, true, term.Lark, ringBg)
		if renaming {
			a.renameInput(term)
			return
		}
		tabText(ui.Text(title).Style(style.FontSize(fsSmall), style.SingleLine(true), style.MaxWidth(180)), active)
		btn := ui.Box().Key("close-parked-preview").Style(style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
			Role(ui.RoleButton).Label(a.withKey(m.CommonClose(), "closeTab")).Tooltip(a.withKey(m.CommonClose(), "closeTab"))
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if btn.Hovered() {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			btn.Background(style.Palette.SurfacePressed)
		}
		btn.Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if active || hovered {
				ui.Icon(iconClose).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			}
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if (active || hovered) && btn.Clicked() {
			closed = true
		}
	})
	a.revealTab(row, i, "parked:"+term.ID, active)
	if active && focused && a.splitShown() {
		tabMark(row)
	}
	// TODO(mygo 1.0): .MiddleClicked is not in 1.0: see docs/ui/migration.md
	if closed || row.MiddleClicked() {
		a.clearParkedPreview()
		return
	}
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	if row.Clicked() && !renaming && !focused {
		a.focusColumn(w, i, true)
	}
	// TODO(mygo 1.0): DoubleClicked() is gone: use .OnPointer and the event's click count
	if row.DoubleClicked() && !renaming && a.request().canWrite() {
		a.startRename(m, term)
	}
	contextMenu(row, func(pm *popMenu) { a.sessionMenu(m, pm, term, nil) })
}

// parkedSessionPreview 在工作区主区域渲染休眠固定会话的历史详情，主按钮原地恢复该固定终端。
func (a *app) parkedSessionPreview(w *workspace, term terminalInfo) {
	c := ui.Current()
	t, m := c.Theme(), L()
	p := &a.parkedPreview
	d := p.detail
	cwd := cmp.Or(term.Dir, w.Path)
	if d != nil && d.Session.Cwd != "" {
		cwd = d.Session.Cwd
	}
	box := ui.Column().Key("parked-preview").Style(style.Grow(1), style.MinHeight(0)).Focusable().FocusRing(false)
	box.Children(func() {
		// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Style(style.Background(colors(t).card), style.Padding(12, cardPad), style.Gap(8), style.NoShrink(true)).Children(func() {
			var modelEl, cwdEl, branchEl, updatedEl, msgEl, ctxEl func()
			if cwd != "" {
				cwdEl = a.cwdLink(cwd)
			}
			if d != nil {
				s := d.Session
				if label := sessionModelLabel(m, s); label != "" {
					modelEl = metaMono(nil, label, sessionModelTip(m, s))
				}
				if s.Branch != "" {
					branchEl = metaMono(iconBranch, s.Branch, s.Branch)
				}
				if !s.UpdatedAt.IsZero() {
					updatedEl = meta(m.AppDateTime(s.UpdatedAt.Local()))
				}
				msgEl = meta(m.HistoryMessageCount(s.Messages))
				ctxEl = contextMeta(d)
			}
			metaRow(meta(agentTitle(term.Agent)), modelEl, cwdEl, branchEl, updatedEl, msgEl, ctxEl)
			canWrite := a.request().canWrite() && a.supportsPin()
			ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
				if canWrite {
					resumeTip := ""
					if d != nil {
						resumeTip = resumeCommand(d.Session)
					}
					btn := pressable(accentButton(m.HistoryContinueInPosse()))
					if resumeTip != "" {
						btn.Tooltip(resumeTip)
					}
					btn.OnClick(func() {
						a.openParked(w.ID, term)
					})
				}
				if d != nil {
					s := d.Session
					ide := history.IsCursorIDEChat(s.Path)
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if !ide && pressable(textButton(m.HistoryCopyResumeCommand())).Tooltip(resumeCommand(s)).Clicked() {
						c.WriteClipboard(resumeCommand(s))
					}
					pressable(textButton(m.HistoryCopyHandoff())).Tooltip(handoffText(s)).OnClick(func() {
						c.WriteClipboard(handoffText(s))
					})
				}
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if canWrite && pressable(textButton(m.TabUnpin())).Clicked() {
					go a.request().pinTerminal(term.ID, false, false)
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if d != nil {
					ui.Row().Style(style.Grow(1), style.Justify(style.End)).Children(func() {
						// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep p.tools in a *ui.Signal and pass it
						ui.Checkbox(&p.tools, m.HistoryShowToolCalls())
					})
				}
			})
		})
		hline()
		// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		pane := ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Background(colors(t).card))
		if p.loading {
			// TODO(mygo 1.0): .Center is an attribute now: put s.Align(s.Center), s.Justify(s.Center) in the element's Style, given a signal or a function of the state
			pane.Center().Children(func() {
				posseLoader(tileLarge(), style.Palette.Accent, c.Preferences().ReduceMotion)
			})
			return
		}
		if d == nil {
			pane.Children(func() {
				if p.err != "" {
					a.historyEmpty(p.err, "")
				} else {
					a.historyEmpty(m.HistoryNoMessages(), m.HistoryNoMessagesBody())
				}
			})
			return
		}
		a.renderTranscript(pane, d, p.tools, &p.messages, &p.placed, -1, "", p.req)
	})
	if p.focus && a.parkedPreviewFocused(w) {
		p.focus = false
		// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
		box.Focus()
	}
}
