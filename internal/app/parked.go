package app

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
)

// parkedPreviewView 是在当前工作区主区域只读预览侧栏固定休眠会话的状态。
type parkedPreviewView struct {
	wsID     string
	termID   string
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
	a.selected = wsID
	if same && (p.loading || p.detail != nil || (p.err == "" && sessionID(term) == "")) {
		return
	}
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.detail.closeImages()
	p.wsID, p.termID = wsID, term.ID
	p.detail, p.err, p.placed = nil, "", false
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
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.req++
	p.detail.closeImages()
	p.wsID, p.termID = "", ""
	p.loading, p.err, p.detail, p.placed = false, "", nil, false
	p.messages = ui.ListState{}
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

// parkedSessionPreview 在工作区主区域渲染休眠固定会话的历史详情，主按钮原地恢复该固定终端。
func (a *app) parkedSessionPreview(c *ui.Context, w *workspace, term terminalInfo) {
	t, m := c.Theme(), L(c)
	p := &a.parkedPreview
	d := p.detail
	name, detail := a.terminalDisplay(m, term)
	heading := cmp.Or(detail, name)
	if d != nil && heading == "" {
		heading = oneLine(d.Session.Title)
	}
	cwd := cmp.Or(term.Dir, w.Path)
	if d != nil && d.Session.Cwd != "" {
		cwd = d.Session.Cwd
	}
	ui.Column(c.Key("parked-preview")).Grow(1).MinHeight(0).Padding(pageGap).Gap(pageGap).Children(func() {
		card(c).Padding(cardPad).Gap(12).Shrink(0).Children(func() {
			ui.Row(c).Gap(12).AlignItems(ui.Start).Children(func() {
				pinnedAgentTile(c, term.Agent, tileLarge(), true, true, colors(t).card)
				ui.Column(c).Gap(8).Grow(1).Shrink(1).Children(func() {
					titleText(c, oneLine(heading), fsPage).LineHeight(1.3).MaxLines(2).Selectable()
					var cwdEl, branchEl, updatedEl, msgEl, ctxEl func()
					if cwd != "" {
						cwdEl = a.cwdLink(c, cwd)
					}
					if d != nil {
						s := d.Session
						if s.Branch != "" {
							branchEl = metaMono(c, iconBranch, s.Branch, "")
						}
						if !s.UpdatedAt.IsZero() {
							updatedEl = meta(c, m.AppDateTime(s.UpdatedAt.Local()))
						}
						msgEl = meta(c, m.HistoryMessageCount(s.Messages))
						ctxEl = contextMeta(c, d)
					}
					metaRow(c, meta(c, agentTitle(term.Agent)), cwdEl, branchEl, updatedEl, msgEl, ctxEl)
				})
			})
			canWrite := a.request().canWrite() && a.supportsPin()
			ui.Row(c).Gap(8).Wrap().Children(func() {
				if canWrite {
					resumeTip := ""
					if d != nil {
						resumeTip = resumeCommand(d.Session)
					}
					btn := pressable(accentButton(c, m.HistoryContinueInPosse()))
					if resumeTip != "" {
						btn.Tooltip(resumeTip)
					}
					if btn.Clicked() {
						a.openParked(w.ID, term)
					}
				}
				if d != nil {
					s := d.Session
					ide := history.IsCursorIDEChat(s.Path)
					if !ide && pressable(textButton(c, m.HistoryCopyResumeCommand())).Tooltip(resumeCommand(s)).Clicked() {
						c.WriteClipboard(resumeCommand(s))
					}
					if pressable(textButton(c, m.HistoryCopyHandoff())).Tooltip(handoffText(s)).Clicked() {
						c.WriteClipboard(handoffText(s))
					}
				}
				if canWrite && pressable(textButton(c, m.TabUnpin())).Clicked() {
					go a.request().pinTerminal(term.ID, false, false)
				}
				if d != nil {
					ui.Row(c).Grow(1).Justify(ui.End).Children(func() {
						ui.Checkbox(c, &p.tools, m.HistoryShowToolCalls())
					})
				}
			})
		})
		if p.loading {
			card(c).Grow(1).Center().Children(func() {
				posseLoader(c, tileLarge(), t.Accent, c.Preferences().ReduceMotion)
			})
			return
		}
		if d == nil {
			card(c).Children(func() {
				if p.err != "" {
					a.historyEmpty(c, p.err, "")
				} else {
					a.historyEmpty(c, m.HistoryNoMessages(), m.HistoryNoMessagesBody())
				}
			})
			return
		}
		a.renderTranscript(c, card(c), d, p.tools, &p.messages, &p.placed, -1, "", p.req)
	})
}
