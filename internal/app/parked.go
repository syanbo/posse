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
	messages *ui.ScrollState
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
	p.messages = ui.NewScrollState()
	p.req++
	sid := sessionID(term)
	if sid == "" {
		p.loading = false
		a.markDirty()
		return
	}
	p.loading = true
	a.markDirty()
	req, r := p.req, a.request()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	p.cancel = cancel
	go func() {
		var d historyDetail
		err := r.invoke(ctx, "history.show", map[string]any{
			"session":   sid,
			"context":   true,
			"chat":      true,
			"chatLimit": historyChatInitialLimit,
		}, &d)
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
	p.messages = ui.NewScrollState()
	// 预览曾撑住一个空的分屏格时，退出预览后收起该空格并把焦点交给剩余格。
	if wsID != "" && paneID != "" {
		if saved, ok := a.layoutOf(wsID); ok {
			st := saved.clone()
			if l := st.leaf(paneID); l != nil && len(l.Tabs) == 0 {
				focused := st.Focus == paneID
				prune(&st, func(n *paneNode) bool { return len(n.Tabs) > 0 })
				a.setLayoutState(wsID, st, false)
				if focused {
					if w := a.workspace(wsID); w != nil {
						next := ""
						if fl := st.leaf(st.Focus); fl != nil {
							next = fl.Active
						}
						a.selectKey(w, next, false)
					}
				}
				a.saveState()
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
	a.markDirty()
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
// 若该会话正由当前窗口的 openParked 唤醒中，暂缓自动退出，交给唤醒回调核对现场后统一收口并切到目标标签。
func (a *app) previewingParked(w *workspace) *terminalInfo {
	p := &a.parkedPreview
	if p.termID == "" || w == nil || p.wsID != w.ID {
		return nil
	}
	for i := range w.Terminals {
		if w.Terminals[i].ID == p.termID {
			if !w.Terminals[i].Parked && !a.isResumingParked(p.termID) {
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
	_, pal := curPalette()
	m := L()
	title := a.parkedPreviewTitle(m, term)
	tip := cmp.Or(tabTooltipWith(m, term, a.defaultTaskTitle(term)), title)
	// 不用 RoleButton 包裹整行，避免 macOS 无障碍树折叠内部的关闭按钮与重命名输入框（同 tab）。
	row := ui.Row().Key("parked-tab:"+term.ID).Style(style.Height(sz(28)), style.Padding(0, 4, 0, 8), style.Gap(6), style.Radius(rControl), style.NoShrink(true), style.Align(style.Center)).Tooltip(tip)
	hoveredSig := ui.NewSignal(false)
	closed := false
	row.OnHover(func(in bool) { hoveredSig.Set(in) })
	if active {
		row.Style(style.Background(style.Palette.SurfacePressed), hoverColorTransition)
	} else {
		row.Style(style.Background(style.Transparent), style.Hover(style.Background(pal.wash)), hoverColorTransition)
	}
	renaming := a.renaming == term.ID
	if renaming && !active {
		a.finishRename(m, term)
		renaming = false
	}
	if renaming {
		row.Style(style.BorderWidth(focusRing), style.BorderColor(style.Palette.Focus))
	}
	row.Children(func() {
		ringBg := pal.band
		if active {
			ringBg = style.Palette.SurfacePressed
		}
		a.sessionTerminalTile(term, term.Agent, smallIcon(), true, true, term.Lark, ringBg)
		if renaming {
			a.renameInput(term)
			return
		}
		tabText(ui.Text(title).Style(style.FontSize(fsSmall), style.SingleLine(true), style.MaxWidth(180)), active)
		btn := ui.Box().Key("close-parked-preview").Style(
			style.Width(miniBox()),
			style.Height(miniBox()),
			style.Radius(rSmall),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.NoShrink(true),
			style.Background(style.Transparent),
			style.Hover(style.Background(style.Palette.SurfacePressed)),
		).Role(ui.RoleButton).Label(a.withKey(m.CommonClose(), "closeTab")).Tooltip(a.withKey(m.CommonClose(), "closeTab"))
		btn.Children(func() {
			ui.Show(func() bool { return active || hoveredSig.Get() }, func() {
				ui.Icon(iconClose).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			})
		})
		btn.OnClick(func() {
			if active || hoveredSig.Peek() {
				closed = true
				a.clearParkedPreview()
				a.markDirty()
			}
		})
	})
	a.revealTab(row, i, "parked:"+term.ID, active)
	if active && focused && a.splitShown() {
		tabMark(row)
	}
	row.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind != ui.PointerPress {
			return
		}
		if ev.Button == 2 {
			a.clearParkedPreview()
			a.markDirty()
			return
		}
		if ev.Button == 0 && ev.Clicks == 2 && !renaming && a.request().canWrite() {
			a.startRename(m, term)
			a.markDirty()
		}
	})
	row.OnClick(func() {
		if !closed && !renaming && !focused {
			a.focusColumn(w, i, true)
			a.markDirty()
		}
	})
	contextMenu(row, func(pm *popMenu) { a.sessionMenu(m, pm, term, nil) })
}

// parkedSessionPreview 在工作区主区域渲染休眠固定会话的历史详情，主按钮原地恢复该固定终端。
func (a *app) parkedSessionPreview(w *workspace, term terminalInfo) {
	c := ui.Current()
	_, pal := curPalette()
	m := L()
	p := &a.parkedPreview
	d := p.detail
	cwd := cmp.Or(term.Dir, w.Path)
	if d != nil && d.Session.Cwd != "" {
		cwd = d.Session.Cwd
	}
	box := ui.Column().Key("parked-preview").Style(style.Grow(1), style.MinHeight(0)).Focusable().FocusRing(false)
	box.Children(func() {
		ui.Column().Style(style.Background(pal.card), style.Padding(12, cardPad), style.Gap(8), style.NoShrink(true)).Children(func() {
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
					btn := pressable(accentButton(m.HistoryContinueInPosse()))
					if d != nil {
						if resumeTip := resumeCommand(d.Session); resumeTip != "" {
							btn.Tooltip(resumeTip)
						}
					}
					btn.OnClick(func() {
						a.openParked(w.ID, term)
						a.markDirty()
					})
				}
				if d != nil {
					s := d.Session
					if !history.IsCursorIDEChat(s.Path) {
						pressable(textButton(m.HistoryCopyResumeCommand())).Tooltip(resumeCommand(s)).OnClick(func() {
							c.WriteClipboard(resumeCommand(s))
						})
					}
					pressable(textButton(m.HistoryCopyHandoff())).Tooltip(handoffText(s)).OnClick(func() {
						c.WriteClipboard(handoffText(s))
					})
				}
				if canWrite {
					pressable(textButton(m.TabUnpin())).OnClick(func() {
						go a.request().pinTerminal(term.ID, false, false)
					})
				}
				if d != nil {
					ui.Row().Style(style.Grow(1), style.Justify(style.End)).Children(func() {
						ui.Checkbox(ptrSignal(&p.tools, a.markDirty), m.HistoryShowToolCalls())
					})
				}
			})
		})
		hline()
		pane := ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Background(pal.card))
		if p.loading {
			pane.Style(style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				posseLoader(tileLarge(), style.Palette.Accent, reduceMotion(c))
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
		if p.messages == nil {
			p.messages = ui.NewScrollState()
		}
		a.renderTranscript(pane, d, p.tools, p.messages, &p.placed, -1, "", p.req)
	})
	if p.focus && a.parkedPreviewFocused(w) {
		p.focus = false
		box.Focus()
	}
}
