package app

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
)

// historyDoc 是工作区顶部标签栏里打开的历史会话消息标签（挂在 fileDoc 上，属于虚拟文档）。
type historyDoc struct {
	session  history.Session // 未读出详情前用来显示标签名、图标和提示
	req      uint64
	cancel   context.CancelFunc
	loading  bool
	err      string
	detail   *historyDetail
	infoOpen bool
	messages *ui.ScrollState
	placed   bool
	hitSeq   int
	query    string
	gen      uint64 // 最近一次加载对应的 daemon.HistoryGen，索引推进时自动重载
}

func historyDocPath(s history.Session) string { return "history:" + sessionKey(s) }

func newHistoryDoc(path string, s history.Session, hitSeq int, query string, gen uint64, preview bool) *fileDoc {
	return &fileDoc{
		fileDocument: &fileDocument{path: path, started: true},
		hist: &historyDoc{
			session: s,
			loading: true,
			hitSeq:  hitSeq,
			query:   query,
			gen:     gen,
		},
		transient: preview,
		focus:     true,
	}
}

func (hd *historyDoc) currentSession() history.Session {
	if hd.detail != nil {
		return hd.detail.Session
	}
	return hd.session
}

func (hd *historyDoc) name() string {
	s := hd.currentSession()
	return cmp.Or(oneLine(s.Title), s.ID)
}

func (hd *historyDoc) tooltip() string {
	s := hd.currentSession()
	title := hd.name()
	if s.Cwd != "" {
		return title + "\n" + shortPath(s.Cwd)
	}
	return title
}

func closeHistoryDoc(d *fileDoc) {
	if d == nil || d.hist == nil {
		return
	}
	if d.hist.cancel != nil {
		d.hist.cancel()
		d.hist.cancel = nil
	}
	d.hist.req++
	d.hist.infoOpen = false
	if d.hist.detail != nil && d.hist.detail.request.app != nil {
		d.hist.detail.request.app.closeDiscImage()
	}
	d.hist.detail.closeImages()
	d.hist.detail = nil
}

// openHistoryTab 在工作区顶部标签栏里打开历史会话消息；preview 为真时复用焦点格里现有的预览标签，双击可转为常驻。
func (a *app) openHistoryTab(w *workspace, s history.Session, hit *history.Hit, query string, preview bool) {
	if w == nil {
		return
	}
	prev := a.docReturnTarget(w)
	v := a.showFiles(w)
	path := historyDocPath(s)
	seq, q := -1, ""
	if hit != nil {
		if hit.Role != "title" {
			seq = hit.Seq
		}
		q = strings.TrimSpace(query)
	}
	inFocus := func(x *fileDoc) bool {
		return w.ID != a.selected || !a.splitShown() || a.colOf(docKey(x)) == a.pane
	}
	var d *fileDoc
	for _, x := range v.docs {
		if x.path != path {
			continue
		}
		if d == nil {
			d = x
		}
		if inFocus(x) {
			d = x
			break
		}
	}
	replaceable := func(x *fileDoc) bool {
		return x.isPreview() && inFocus(x)
	}
	switch {
	case d != nil:
		a.clearParkedPreviewForKey(w, docKey(d))
		a.activateExistingTabInLayout(w, docKey(d))
		d.transient = d.transient && preview
		a.rememberTabReturn(w, docKey(d), prev)
		if hd := d.hist; hd != nil {
			hd.session = s
			if hit != nil {
				if hd.hitSeq != seq || hd.query != q {
					hd.hitSeq, hd.query, hd.placed = seq, q, false
				}
			} else if hd.hitSeq >= 0 || hd.query != "" {
				hd.hitSeq, hd.query = -1, ""
			}
			needExpandForHit := hit != nil && hd.detail != nil && hd.detail.ChatHasMore && len(hd.detail.ChatMessages) < historyChatSearchHitLimit
			if (hd.detail == nil || needExpandForHit) && !hd.loading {
				a.loadHistoryDoc(d, false)
			}
		}
	case preview && slices.ContainsFunc(v.docs, replaceable):
		i := slices.IndexFunc(v.docs, replaceable)
		oldDoc := v.docs[i]
		oldKey := docKey(oldDoc)
		inherited := oldDoc.returnKey
		a.clearParkedPreviewForKey(w, oldKey)
		oldDoc.releaseView()
		d = newHistoryDoc(path, s, seq, q, a.daemon.HistoryGen, true)
		newKey := docKey(d)
		a.renameColumnKey(w.ID, oldKey, newKey)
		a.renameDiscSubTabKey(w.ID, oldKey, newKey)
		v.docs[i] = d
		a.rewireTabReturn(w, oldKey, newKey)
		if prev == oldKey {
			a.rememberTabReturn(w, newKey, inherited)
		} else {
			a.rememberTabReturn(w, newKey, prev)
		}
		a.loadHistoryDoc(d, false)
	default:
		a.clearParkedPreviewForKey(w, "")
		d = newHistoryDoc(path, s, seq, q, a.daemon.HistoryGen, preview)
		if prev != docKey(d) {
			d.returnKey = prev
		}
		v.insertDoc(d)
		a.loadHistoryDoc(d, false)
	}
	if w.ID == a.selected {
		a.blurVisibleWebView(w, docKey(d))
	}
	v.cur = d
	d.focus = true
	a.attachDocToActiveDisc(w, docKey(d))
}

func (a *app) loadHistoryDoc(d *fileDoc, keepView bool) {
	if d == nil || d.hist == nil {
		return
	}
	hd := d.hist
	if hd.cancel != nil {
		hd.cancel()
		hd.cancel = nil
	}
	hd.req++
	if !keepView {
		hd.loading = true
		hd.err = ""
	}
	s := hd.currentSession()
	req, r, hitSeq := hd.req, a.request(), hd.hitSeq
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	hd.cancel = cancel
	go func() {
		detail, err := r.showHistoryFor(ctx, s, hitSeq)
		cancel()
		a.update(func() {
			if hd.req != req {
				detail.closeImages()
				return
			}
			hd.loading = false
			hd.cancel = nil
			if !r.current() {
				detail.closeImages()
				return
			}
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				if keepView {
					var re *rpc.Error
					if errors.As(err, &re) && re.Code == rpc.CodeNotFound {
						hd.detail.closeImages()
						hd.detail = nil
						hd.err = errtext.Text(err)
					}
					return
				}
				hd.err = errtext.Text(err)
				return
			}
			if keepView && hd.detail != nil {
				if hd.detail.applyReload(&detail) {
					hd.session = hd.detail.Session
					hd.err = ""
					return
				}
				detail.mergeReloadFrom(hd.detail)
			}
			hd.detail.closeImages()
			detail.request, detail.imageReq = r, req
			hd.detail = &detail
			hd.session = detail.Session
			hd.err = ""
			if !keepView {
				hd.placed = false
			}
		})
	}()
}

// historyDocView 在工作区标签内容区渲染历史会话详情，与全局历史页共用头部和消息列表。
func (a *app) historyDocView(w *workspace, v *filesView, d *fileDoc) {
	_, p := curPalette()
	m := L()
	hd := d.hist
	if !hd.loading {
		genChanged := a.daemon.HistoryGen != 0 && hd.gen != a.daemon.HistoryGen
		staleReq := hd.detail != nil && hd.detail.request.app != nil && !hd.detail.request.current()
		needInit := hd.detail == nil && hd.err == ""
		terminalExited := hd.detail != nil && hd.detail.Terminal != "" && !a.historyTerminalLive(hd.detail.Terminal)
		if terminalExited {
			hd.detail.Terminal = ""
		}
		if genChanged || staleReq || needInit || terminalExited {
			hd.gen = a.daemon.HistoryGen
			a.loadHistoryDoc(d, hd.detail != nil)
		}
	}
	if hd.detail == nil {
		pane := ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Background(p.card))
		if hd.loading {
			pane.Style(style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				posseLoader(tileLarge(), style.Palette.Accent, reduceMotion(ui.Current()))
			})
			return
		}
		pane.Children(func() {
			if hd.err != "" {
				a.historyEmpty(hd.err, "")
			} else {
				a.historyEmpty(m.HistoryNoMessages(), m.HistoryNoMessagesBody())
			}
		})
		return
	}
	// 点「继续」或「切到正在运行的终端」后默认关闭该历史标签，想对照时再点一下右侧卡片即可。
	closeTab := func() {
		a.dropDoc(v, d)
	}
	if hd.messages == nil {
		hd.messages = ui.NewScrollState()
	}
	a.renderSessionDetail(hd.detail, hd.messages, &hd.placed, hd.hitSeq, hd.query, hd.req, &hd.infoOpen, closeTab, closeTab)
}

// activeHistoryKey 返回工作区或讨论页当前激活的历史标签对应的会话键，用来同步右侧历史卡片选中态。
func (a *app) activeHistoryKey(w *workspace) string {
	if w == nil {
		return ""
	}
	if roomKey := a.activeDiscKey(); roomKey != "" {
		st := a.disc.tabStates[roomKey]
		sub, ok := a.activeDiscSubTab(st)
		if !ok || sub.wsID != w.ID {
			return ""
		}
		d := a.docByKey(w, sub.key)
		if d == nil || d.hist == nil {
			return ""
		}
		return sessionKey(d.hist.currentSession())
	}
	if a.selected != w.ID {
		return ""
	}
	if a.previewingParked(w) != nil && a.parkedPreviewCol(w) == a.pane {
		return ""
	}
	d := a.docByKey(w, a.currentKey(w))
	if d == nil || d.hist == nil {
		return ""
	}
	return sessionKey(d.hist.currentSession())
}

// closeHistoryDocsByKey 在会话被移到废纸篓后关闭各工作区里打开的该会话标签。
func (a *app) closeHistoryDocsByKey(key string) {
	for _, v := range a.files {
		var doomed []*fileDoc
		for _, d := range v.docs {
			if d.hist != nil && sessionKey(d.hist.currentSession()) == key {
				doomed = append(doomed, d)
			}
		}
		for _, d := range doomed {
			a.dropDoc(v, d)
		}
	}
}

// openSessionInHistoryBoard 切到全局历史页并定位到指定会话（右键菜单入口）。
func (a *app) openSessionInHistoryBoard(s history.Session, seq int) {
	a.selected, a.revealSel = historyBoardID, true
	a.selectSession(s, seq)
}
