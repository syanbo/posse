package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/locales"
)

// 网页标签：在文件标签里用系统的 WebKit（mygo 的 WebView）打开网址，和 diff、比较一样不对应磁盘文件。
// 网页跑在系统的 WebContent 进程里，切到别的标签时页面留着，关掉标签才销毁。

// webDoc 是网页标签的状态。跳转、载入、标题由页面事件更新；单页应用用 pushState 换地址不发事件，
// 看得见时每画一帧对一次（syncWeb），webPoll 保证至少每秒画一帧。
type webDoc struct {
	id               int // posse web 里的标签编号，窗口进程内不重复
	view             *mygo.WebView
	dormant          bool   // 从 ui.json 恢复后尚未挂载 WebView，点开可见时再按需创建并载入
	url              string // 当前地址
	title            string
	addr             string // 地址栏里的文字，编辑中和 url 不同
	addrFocus        bool   // 新建空白网页标签时下一帧自动聚焦地址栏
	editing          bool   // 地址栏有焦点：页面跳转不覆盖正在输入的文字
	loading          bool
	back             bool
	forward          bool
	progress         float64 // 主文档加载进度（0.0 到 1.0）
	hasCommittedOnce bool    // 首次提交文档前用主题色占位，避免深色模式闪白且不关 drawsBackground
	failed           string  // 载入失败的原因，页面位置显示它；重新跳转时清掉
	failedCode       int     // WebKit 加载失败码（用于区分证书错误）
	crashed          bool    // WebContent 进程意外终止
	firstURL         string  // 首次布局前还没交给 WebKit 的地址
	// used 是最近一次显示的时间，posse web 不带 --tab 时操作最近显示过的那个
	used     time.Time
	lastSync time.Time
	// device 是手机预览的机型（webdevice.go），空是电脑；zoom 是手机预览缩放；pageZoom 是桌面页面缩放
	device    string
	landscape bool
	zoom      float64
	pageZoom  float64
	// 证书、权限、下载与环回自动重试状态
	certHandlerOn  bool
	certRetryOnce  bool
	failedCert     *rejectedCert
	subCert        *rejectedCert
	pendingPerm    *pendingWebPerm
	downloadNote   string
	downloadPath   string
	downloadFailed bool
	downloadAt     time.Time
	lastRetryProbe time.Time
	retryProbing   bool
	// 页内查找条（⌘F，走 webctl.js 的 TreeWalker + CSS.highlights）
	findOpen      bool
	findFocus     bool
	findQuery     string
	findLastQuery string
	findMatchCase bool
	findMatches   int
	findActive    int
	findTimer     *time.Timer
	// 开发者抽屉与元素拾取状态（web_dev.go）
	dev webDevState
	// 空白网页主页（最近页面与星标）筛选与键盘选择状态（homeSel 为 1-based，0 表示未显式选中）
	homeFilter    int
	homeSel       int
	homeLastQuery string
	homeMoved     bool
	// onClose 在 closeWeb 销毁标签时连带回收关联弹窗与定时器
	onClose func()
}

var webSeq int

// persistableWebURL 返回适合写入 ui.json 的网址；仅保留可重新打开的 http/https/file 协议，
// 过滤空白页、about:blank、blob:、data: 等临时地址。
func persistableWebURL(raw string) string {
	link := strings.TrimSpace(raw)
	if link == "" {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" {
			return ""
		}
		return link
	case "file":
		if u.Path == "" {
			return ""
		}
		return link
	default:
		return ""
	}
}

// reserveSavedWebIDs 启动读取 ui.json 时预留所有工作区已持久化的 web:<n> 编号，
// 避免在其他工作区先开新网页时与尚未访问工作区的恢复标签撞号。
func reserveSavedWebIDs(all map[string]filesState) {
	for _, st := range all {
		for _, t := range st.Tabs {
			if persistableWebURL(t.WebURL) == "" {
				continue
			}
			if id, ok := parseWebDocID(t.Path); ok && id > webSeq {
				webSeq = id
			}
		}
	}
}

// parseWebDocID 从 "web:<n>" 解析正整数标签编号。
func parseWebDocID(path string) (int, bool) {
	raw, ok := strings.CutPrefix(path, "web:")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// newDormantWebDoc 从 ui.json 恢复一个休眠态网页标签：先不建 WebView，保留原编号与标题。
func newDormantWebDoc(path, link, title string) *fileDoc {
	id, ok := parseWebDocID(path)
	if !ok {
		webSeq++
		id = webSeq
		path = "web:" + strconv.Itoa(id)
	} else if id > webSeq {
		webSeq = id
	}
	wd := &webDoc{id: id, dormant: true, url: link, addr: link, title: title, pageZoom: 1}
	return &fileDoc{fileDocument: &fileDocument{path: path, started: true}, web: wd}
}

func (wd *webDoc) desiredPageZoom() float64 {
	if wd == nil || wd.pageZoom <= 0 {
		return 1
	}
	return wd.pageZoom
}

func (wd *webDoc) effectiveZoom() float64 {
	if wd == nil {
		return 1
	}
	if wd.device != "" && wd.zoom > 0 {
		return wd.zoom
	}
	return wd.desiredPageZoom()
}

// isWebURL 报告链接是不是 http、https 网址。
func isWebURL(link string) bool {
	u, err := url.Parse(link)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// isFileURL 报告链接是不是本地文件的 file:// 网址。
func isFileURL(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "file" && u.Path != ""
}

// webOpenable 报告链接能不能在网页标签里打开：http、https 和本地文件。
func webOpenable(link string) bool { return isWebURL(link) || isFileURL(link) }

// fileURL 是本地路径的 file:// 网址。
func fileURL(path string) string { return (&url.URL{Scheme: "file", Path: path}).String() }

// loadPage 让页面载入 link。WebKit 用 loadRequest 打不开 file://，要经 LoadFile，
// 它允许页面读文件所在的目录（同目录和子目录里的样式、脚本、图片），上级目录读不到。
func loadPage(p *mygo.Page, link string) error {
	if isFileURL(link) {
		u, _ := url.Parse(link)
		return p.LoadFile(u.Path)
	}
	return p.LoadURL(link)
}

// openWeb 在工作区的文件标签里新开一个网页标签，键盘交给页面。
func (a *app) openWeb(w *workspace, link string) { a.openWebTabFrom(w, link, "", true) }

// openWebFrom 在工作区的文件标签里新开一个网页标签并显式记录发起方标签键（如链接所在的终端或父网页）。
func (a *app) openWebFrom(w *workspace, link, sourceKey string) {
	a.openWebTabFrom(w, link, sourceKey, true)
}

// openNewWeb 主动新开空白网页标签并自动聚焦地址栏，供标签栏「+」菜单、文件菜单与快捷键调用。
func (a *app) openNewWeb(w *workspace) {
	if w == nil {
		return
	}
	if w.ID == chatVirtualID {
		a.withRealWorkspace(appL(), w, func(cw *workspace) {
			a.openNewWeb(cw)
		})
		return
	}
	a.blurVisibleWebView(w, "")
	wd, _ := a.openWebTab(w, "", false)
	if wd != nil {
		wd.addrFocus = true
	}
}

// openWebTab 新开网页标签并切过去；focus 为 false 时键盘留在原处（posse web open 或新建空白页）。
func (a *app) openWebTab(w *workspace, link string, focus bool) (*webDoc, *fileDoc) {
	return a.openWebTabFrom(w, link, "", focus)
}

func (a *app) openWebTabFrom(w *workspace, link, sourceKey string, focus bool) (*webDoc, *fileDoc) {
	prev := a.resolveDocSource(w, sourceKey)
	a.clearParkedPreviewForKey(w, "")
	v := a.showFiles(w)
	webSeq++
	wd := &webDoc{id: webSeq, url: link, addr: link, loading: link != "", pageZoom: 1}
	d := &fileDoc{fileDocument: &fileDocument{path: "web:" + strconv.Itoa(webSeq), started: true}, web: wd, focus: focus, returnKey: prev}
	if focus && w != nil && w.ID == a.selected {
		a.blurVisibleWebView(w, docKey(d))
	}
	v.insertDoc(d)
	_ = a.mountWebView(w, d, false)
	if persistableWebURL(link) != "" {
		a.saveFilesState(v)
	}
	return wd, d
}

// mountWebView 为新建或从 ui.json 恢复的休眠网页标签挂载 WKWebView 并开始载入当前网址。
// immediate 为真时（如 CLI 唤醒后台休眠标签）立即发起载入，不等待首帧布局。
func (a *app) mountWebView(w *workspace, d *fileDoc, immediate bool) error {
	if d == nil || d.web == nil {
		return nil
	}
	wd := d.web
	if wd.view != nil && !wd.view.IsDestroyed() {
		wd.dormant = false
		return nil
	}
	wd.dormant = false
	link := wd.url
	wd.loading = link != ""
	var fallback *time.Timer
	wd.onClose = func() {
		if fallback != nil {
			fallback.Stop()
			fallback = nil
		}
		if wd.findTimer != nil {
			wd.findTimer.Stop()
			wd.findTimer = nil
		}
		a.closePopupsFor(wd)
	}
	if a.win == nil {
		d.kind, d.errMsg = docError, locales.Messages.WebUnavailable
		wd.loading = false
		return fmt.Errorf("web view unavailable")
	}
	// posse web 的脚本先注入一次，console 与失败请求从页面脚本运行前就开始记。
	// 网址在下面挂好事件后再载入：本地文件要经 LoadFile，不能交给 WebViewOptions.URL。
	firstLoad := func() {
		if fallback != nil {
			fallback.Stop()
			fallback = nil
		}
		if wd.firstURL != "" && wd.view != nil && !wd.view.IsDestroyed() {
			link := wd.firstURL
			wd.firstURL = ""
			a.loadWeb(wd, link)
			if wd.failed != "" {
				// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
				a.win.Invalidate()
			}
		}
	}
	throttling := mygo.ThrottlingOn
	if link == "" || shouldDisableThrottling(link) {
		throttling = mygo.ThrottlingOff
	}
	// 始终带预估 InitialSize：前台挂载首帧 PlaceWebViews 会覆盖为真实尺寸，后台或窗口遮挡时可避免 0×0 排版塌缩。
	szInit := a.lastWebSize
	if szInit.Width <= 0 || szInit.Height <= 0 {
		szInit = mygo.Size{Width: 1280, Height: 800}
	}
	opts := mygo.WebViewOptions{
		Page: mygo.PageOptions{
			PreloadScript:        webctlJS,
			NoBridge:             true,
			DevTools:             mygo.DevToolsEnabled,
			UserAgent:            desktopWebUA(),
			BackgroundThrottling: throttling,
			SwipeNavigation:      true,
			PinchZoom:            true,
		},
		OnFirstPlacement: firstLoad,
		InitialSize:      szInit,
	}
	wv, err := a.win.NewWebView(opts)
	if err != nil {
		d.kind, d.err = docError, errtext.Text(err)
		wd.loading = false
		return err
	}
	wd.view = wv
	p := wv.Page()
	// 页面事件不一定在主线程上来，统一经 Update 回到界面。
	p.OnDidNavigate(func(string) {
		a.win.Update(func() {
			// 新页面可能没有 <title>，不留上一页的标题。
			hadTitle := wd.title != ""
			prevURL := wd.url
			wd.hasCommittedOnce = true
			wd.certRetryOnce = false
			wd.title, wd.failed, wd.failedCode, wd.crashed = "", "", 0, false
			wd.failedCert, wd.subCert, wd.pendingPerm = nil, nil, nil
			wd.dev.resetForNavigation()
			if wd.findOpen {
				wd.findMatches, wd.findActive, wd.findLastQuery = 0, 0, ""
			}
			a.syncWeb(wd)
			if persistableWebURL(wd.url) != "" {
				a.recordWebHistoryVisit(wd.url, wd.title, a.workspaceForWebDoc(wd))
			}
			// 地址未变但标题被新导航清空时同步落盘，避免重开残留上一页标题
			if hadTitle && wd.title == "" && persistableWebURL(wd.url) == persistableWebURL(prevURL) && persistableWebURL(wd.url) != "" {
				a.saveWebDocState(wd)
			}
		})
	})
	p.OnDidFinishLoad(func() {
		a.win.Update(func() {
			wd.hasCommittedOnce = true
			wd.progress = 1
			a.syncWeb(wd)
			if wd.findOpen && wd.findQuery != "" {
				a.runWebFind(wd, false, false)
			}
		})
	})
	p.OnProgressChanged(func(prog float64) {
		a.win.Update(func() { wd.progress = prog })
	})
	p.OnRenderProcessGone(func(string) {
		a.win.Update(func() {
			wd.crashed = true
			wd.loading = false
			wd.progress = 0
		})
	})
	p.OnDidFailLoad(func(e *mygo.LoadError) {
		a.win.Update(func() {
			a.syncWeb(wd)
			// -999 是被新的跳转打断，不算失败
			if e.Code != -999 {
				// 页内点击跳转到本地自签名 HTTPS 时尚未挂证书处理器：自动补挂并重载一次以拿到证书指纹。
				if isCertErrorCode(e.Code) && !wd.certHandlerOn && !wd.certRetryOnce && shouldMountLocalCertHandler(e.URL) {
					wd.certRetryOnce = true
					a.ensureLocalCertHandler(wd, e.URL)
					a.reloadWeb(wd)
					return
				}
				wd.failed = e.Description
				wd.failedCode = e.Code
				wd.progress = 0
				if e.URL != "" {
					prev := wd.url
					wd.url = e.URL
					if !wd.editing {
						wd.addr = wd.url
					}
					if persistableWebURL(wd.url) != persistableWebURL(prev) {
						a.saveWebDocState(wd)
					}
				}
				// 主文档发生跨主机/跨端口重定向至本地自签名证书时，回调阶段 wd.url 尚未更新，这里把被拒证书提升为主文档证书。
				if isCertErrorCode(e.Code) && wd.failedCert == nil && wd.subCert != nil {
					wd.failedCert = wd.subCert
					wd.subCert = nil
				}
			}
		})
	})
	p.OnPageTitleUpdated(func(e *mygo.TitleEvent) {
		e.PreventDefault()
		title := e.Title
		a.win.Update(func() {
			if wd.title == title {
				return
			}
			wd.title = title
			if persistableWebURL(wd.url) != "" {
				a.saveWebDocState(wd)
				a.updateWebHistoryTitle(wd.url, wd.title, a.workspaceForWebDoc(wd))
			}
		})
	})
	p.SetPermissionHandler(func(req mygo.PermissionRequest) bool {
		return a.handleWebPermission(wd, req)
	})
	p.OnDownloadDone(func(dl *mygo.Download) {
		a.win.Update(func() {
			wd.downloadAt = time.Now()
			if dl.Err != nil {
				wd.downloadFailed = true
				wd.downloadPath = ""
				wd.downloadNote = appL().WebDownloadFailed(errtext.Text(dl.Err))
				return
			}
			wd.downloadFailed = false
			wd.downloadPath = dl.Path
			wd.downloadNote = appL().WebDownloadSaved(filepath.Base(dl.Path))
		})
	})
	// 区分普通新标签链接与 OAuth 等脚本弹窗：后者弹紧凑原生子窗口保留 window.opener。
	wsID, openerKey := "", docKey(d)
	if w != nil {
		wsID = w.ID
	}
	p.SetWindowOpenHandler(func(req mygo.WindowOpenRequest) *mygo.WindowOptions {
		switch classifyWindowOpen(req) {
		case windowOpenPopup:
			if a.webPopups != nil {
				a.webPopups.mu.Lock()
				a.webPopups.pending = wd
				a.webPopups.mu.Unlock()
			}
			return a.popupWindowOptions(req)
		case windowOpenTab:
			link := req.URL
			a.win.Update(func() {
				if w := a.workspace(wsID); w != nil {
					a.openWebFrom(w, link, openerKey)
				} else {
					mygo.Shell.OpenExternal(link)
				}
			})
		}
		return nil
	})
	if link != "" {
		if !immediate && w != nil && w.ID == a.selected {
			wd.firstURL = link
			// 遮挡或切走时没有布局，后台的 posse web 仍要能载入。
			fallback = time.AfterFunc(100*time.Millisecond, func() { a.win.Update(firstLoad) })
		} else {
			a.loadWeb(wd, link)
		}
	}
	return nil
}

func (a *app) saveWebDocState(wd *webDoc) {
	if wd == nil {
		return
	}
	for _, v := range a.files {
		for _, d := range v.docs {
			if d.web == wd {
				a.saveFilesState(v)
				return
			}
		}
	}
}

// ensureLocalCertHandler 仅在访问环回/局域网（含 http 页调本地 https API）时懒挂证书处理器，避免给普通公网 TLS 增加主线程校验开销。
func (a *app) ensureLocalCertHandler(wd *webDoc, link string) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() || wd.certHandlerOn {
		return
	}
	if !shouldMountLocalCertHandler(link) {
		return
	}
	wd.certHandlerOn = true
	wd.view.Page().SetCertificateErrorHandler(func(e mygo.CertificateError) bool {
		fp := certFingerprint(e.Certificate)
		port := 443
		if eu, pErr := url.Parse(e.URL); pErr == nil {
			if pNum := urlPort(eu); pNum > 0 {
				port = pNum
			}
		}
		if isCertTrusted(e.Host, port, fp) {
			return true
		}
		loop := isLoopbackHost(e.Host)
		loc := isLocalNetworkHost(e.Host)
		if !loop && !loc {
			// 公网证书绝不提供一键放行。
			return false
		}
		rc := &rejectedCert{
			host:        e.Host,
			port:        port,
			fingerprint: fp,
			reason:      e.Error,
			loopback:    loop,
			localNet:    loc,
		}
		if a.win != nil {
			a.win.Update(func() {
				if isMainDocCert(wd.url, e.Host, port) {
					wd.failedCert = rc
				} else {
					wd.subCert = rc
				}
			})
		}
		return false
	})
}

// trustCertAndReload 信任本地自签名证书并重载页面：环回一键信任，局域网/.local 先弹二次确认核对完整指纹。
func (a *app) trustCertAndReload(wd *webDoc, rc *rejectedCert, clearSub bool) {
	if wd == nil || rc == nil {
		return
	}
	apply := func() {
		trustCert(rc.host, rc.port, rc.fingerprint)
		if clearSub {
			wd.subCert = nil
		}
		a.reloadWeb(wd)
	}
	if rc.localNet && !rc.loopback {
		m := appL()
		hostPort := net.JoinHostPort(rc.host, strconv.Itoa(rc.port))
		a.confirm(m.WebCertTrustReload(), hostPort+"\n"+m.WebCertLocalHint(rc.fingerprint), m.WebCertTrustReload(), apply)
		return
	}
	apply()
}

// reuseWebTab 在同一工作区内切到指定的网页标签并跳转。focus 跟新开标签的规则一致。
func (a *app) reuseWebTab(w *workspace, d *fileDoc, link string, focus bool) error {
	return a.reuseWebTabFrom(w, d, link, "", focus)
}

func (a *app) reuseWebTabFrom(w *workspace, d *fileDoc, link, sourceKey string, focus bool) error {
	// 后台 CLI 复用（focus=false 且无显式发起方）且网页位于非焦点分栏格时，仅更新该格内活动标签并加载，不抢走当前焦点格。
	if !focus && sourceKey == "" && w != nil && d != nil {
		if st, ok := a.layoutOf(w.ID); ok {
			key := docKey(d)
			var leafD *paneNode
			for _, l := range st.Root.leaves(nil) {
				if slices.Contains(l.Tabs, key) {
					leafD = l
					break
				}
			}
			if leafD != nil && leafD.ID != st.Focus {
				a.clearParkedPreviewForKey(w, key)
				if leafD.Active != key {
					st = st.clone()
					if l := st.leaf(leafD.ID); l != nil {
						l.Active = key
						a.setLayout(w.ID, st)
					}
				}
				if d.web.dormant {
					d.web.url, d.web.addr, d.web.title = link, link, ""
					if err := a.mountWebView(w, d, true); err != nil {
						return err
					}
					a.saveWebDocState(d.web)
				} else {
					a.loadWeb(d.web, link)
				}
				d.web.used = time.Now()
				return nil
			}
		}
	}
	prev := a.resolveDocSource(w, sourceKey)
	a.clearParkedPreviewForKey(w, docKey(d))
	a.activateExistingTabInLayout(w, docKey(d))
	if focus && w != nil && w.ID == a.selected {
		a.blurVisibleWebView(w, docKey(d))
	}
	v := a.showFiles(w)
	v.cur = d
	d.focus = focus
	a.rememberTabReturn(w, docKey(d), prev)
	if d.web.dormant {
		d.web.url, d.web.addr, d.web.title = link, link, ""
		if err := a.mountWebView(w, d, !focus); err != nil {
			return err
		}
		a.saveWebDocState(d.web)
	} else {
		a.loadWeb(d.web, link)
	}
	d.web.used = time.Now()
	return nil
}

func (a *app) reusableWebTab(w *workspace, id int) *fileDoc {
	v := a.savedFilesView(w)
	if v == nil {
		return nil
	}
	if id == 0 {
		if v.cur.isWebTab() {
			return v.cur
		}
		wd := currentWeb(a.webDocs(w))
		if wd == nil {
			return nil
		}
		id = wd.id
	}
	for _, d := range v.docs {
		if d.isWebTab() && d.web.id == id {
			return d
		}
	}
	return nil
}

func (d *fileDoc) isLiveWebTab() bool {
	return d != nil && d.web != nil && d.web.view != nil && !d.web.view.IsDestroyed()
}

func (d *fileDoc) isWebTab() bool {
	return d != nil && d.web != nil && (d.web.dormant || (d.web.view != nil && !d.web.view.IsDestroyed()))
}

// syncWeb 从 WebKit 读回地址和导航状态。只在主线程调。
func (a *app) syncWeb(wd *webDoc) {
	if wd.firstURL != "" || wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	wd.lastSync = time.Now()
	p := wd.view.Page()
	wd.loading, wd.back, wd.forward = p.IsLoading(), p.CanGoBack(), p.CanGoForward()
	if wd.loading {
		if pr := p.EstimatedProgress(); pr > wd.progress {
			wd.progress = pr
		}
	}
	// 载入失败时没有提交过页面，WebKit 给的地址是空的，留着原来的
	urlChanged := false
	if u := p.URL(); u != "" && wd.failed == "" {
		urlChanged = persistableWebURL(u) != persistableWebURL(wd.url)
		wd.url = u
	}
	if !wd.editing {
		wd.addr = wd.url
	}
	if urlChanged {
		a.saveWebDocState(wd)
		if wd.hasCommittedOnce && wd.failed == "" {
			a.recordWebHistoryVisit(wd.url, wd.title, a.workspaceForWebDoc(wd))
		}
	}
}

// loadWeb 在网页标签里跳到新网址：地址栏回车和 posse web goto 共用。只在主线程调。
func (a *app) loadWeb(wd *webDoc, link string) {
	prevURL := wd.url
	urlChanged := persistableWebURL(link) != persistableWebURL(prevURL)
	wd.failed, wd.failedCode, wd.crashed, wd.loading = "", 0, false, true
	wd.failedCert, wd.subCert, wd.certRetryOnce = nil, nil, false
	wd.progress = 0.08
	if urlChanged {
		wd.title = ""
	}
	if !wd.editing {
		wd.addr = link
	}
	if wd.firstURL != "" {
		wd.firstURL, wd.url = link, link
		if urlChanged {
			a.saveWebDocState(wd)
		}
		return
	}
	wd.url = link
	if urlChanged {
		a.saveWebDocState(wd)
	}
	if wd.view == nil || wd.view.IsDestroyed() {
		wd.loading, wd.progress = false, 0
		return
	}
	a.ensureLocalCertHandler(wd, link)
	if err := loadPage(wd.view.Page(), link); err != nil {
		wd.url, wd.loading, wd.progress, wd.failed = link, false, 0, errtext.Text(err)
	}
}

// reloadWeb 重新载入。载入失败或崩溃的页面没有提交过，Reload 不知道载入什么，按原地址重新载入。
func (a *app) reloadWeb(wd *webDoc) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() || wd.url == "" {
		return
	}
	p := wd.view.Page()
	if wd.firstURL != "" || wd.failed != "" || wd.crashed {
		a.loadWeb(wd, wd.url)
		return
	}
	wd.progress = 0.08
	a.ensureLocalCertHandler(wd, wd.url)
	p.Reload()
}

func (a *app) toggleWebDevTools(wd *webDoc) bool {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() {
		return false
	}
	p := wd.view.Page()
	if p.IsDevToolsOpened() {
		p.CloseDevTools()
		return false
	}
	p.OpenDevTools()
	return true
}

// stepWebZoom 调整桌面模式网页缩放（step > 0 放大 10%，step < 0 缩小 10%，step == 0 重置 100%）。
func (a *app) stepWebZoom(wd *webDoc, step float32) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() || wd.device != "" {
		return
	}
	cur := wd.desiredPageZoom()
	next := 1.0
	if step != 0 {
		next = math.Round((cur+float64(step)*0.1)*10) / 10
		next = min(max(next, 0.5), 3.0)
	}
	wd.pageZoom = next
	wd.view.Page().SetZoomFactor(next)
}

func (a *app) openWebFind(wd *webDoc) {
	if wd == nil {
		return
	}
	wd.findOpen = true
	wd.findFocus = true
	if wd.view != nil && !wd.view.IsDestroyed() {
		wd.view.Blur()
	}
}

func (a *app) closeWebFind(wd *webDoc) {
	if wd == nil {
		return
	}
	wd.findOpen = false
	wd.findFocus = false
	wd.findMatches, wd.findActive, wd.findLastQuery = 0, 0, ""
	if wd.findTimer != nil {
		wd.findTimer.Stop()
		wd.findTimer = nil
	}
	if wd.view != nil && !wd.view.IsDestroyed() {
		wv := wd.view
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _ = wv.Page().EvalContext(ctx, "window.__posse && window.__posse.stopFind()")
		}()
		wd.view.Focus()
	}
}

func (a *app) scheduleWebFind(wd *webDoc) {
	if wd.findTimer != nil {
		wd.findTimer.Stop()
	}
	q := wd.findQuery
	mc := wd.findMatchCase
	wd.findTimer = time.AfterFunc(150*time.Millisecond, func() {
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			if wd.findOpen && wd.findQuery == q && wd.findMatchCase == mc {
				a.runWebFind(wd, false, false)
			}
		})
	})
}

func cssRGBA(col style.Color) string {
	return fmt.Sprintf("rgba(%d,%d,%d,%.3f)", col.R, col.G, col.B, float64(col.A)/255)
}

func (a *app) runWebFind(wd *webDoc, backward, next bool) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	q := wd.findQuery
	mc := wd.findMatchCase
	wd.findLastQuery = q
	wv := wd.view
	pal := colors(posseTheme(a.lastDark))
	markBg, _ := json.Marshal(cssRGBA(pal.mark))
	markOnBg, _ := json.Marshal(cssRGBA(pal.markOn))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		argQ, _ := json.Marshal(q)
		expr := fmt.Sprintf("(() => {\n%s\nreturn window.__posse.find(%s, {matchCase:%t, backward:%t, next:%t, markBg:%s, markOnBg:%s})\n})()",
			webctlJS, string(argQ), mc, backward, next, string(markBg), string(markOnBg))
		v, err := wv.Page().EvalContext(ctx, expr)
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			if err != nil || !wd.findOpen || wd.findQuery != q {
				return
			}
			if m, ok := v.(map[string]any); ok {
				wd.findMatches = jsonInt(m["matches"])
				wd.findActive = jsonInt(m["active"])
			}
		})
	}()
}

// webPoll 是看得见时最多隔多久再画一帧、对一次导航状态：pushState、hash 跳转不发页面事件，停止载入有时也不发。
const webPoll = time.Second

// closeWeb 销毁网页标签、网页预览的页面及视频播放会话。
func closeWeb(d *fileDoc) {
	d.cancelLoad()
	closeVideo(d)
	// 文档不要了：预览里还在排队的远程图片不再下载
	if d.mdImgs != nil {
		d.mdImgs.close()
	}
	if d.web != nil {
		if d.web.onClose != nil {
			d.web.onClose()
			d.web.onClose = nil
		}
		if d.web.view != nil {
			d.web.view.Destroy()
			d.web.view = nil
		}
	}
	closeHTMLPage(d)
}

func closeHTMLPage(d *fileDoc) {
	if d.page != nil {
		d.page.destroy()
		d.page = nil
	}
}

// name 是网页标签上的名字：页面标题，还没有时是主机名，本地文件是文件名。
func (wd *webDoc) name(m locales.Messages) string {
	if wd.title != "" {
		return wd.title
	}
	if u, err := url.Parse(wd.url); err == nil && u.Host != "" {
		return u.Host
	} else if err == nil && u.Scheme == "file" && u.Path != "" {
		return filepath.Base(u.Path)
	}
	return m.WebTabName()
}

// webView 画网页标签：精简导航栏 + 细进度条 + 按需横幅/查找条 + 页面 + 底部开发者抽屉。
func (a *app) webView(w *workspace, d *fileDoc) {
	c := ui.Current()
	wd := d.web
	t := c.Theme()
	a.lastDark = t.Dark
	m := L()
	var p *mygo.Page
	if wd.view != nil && !wd.view.IsDestroyed() {
		p = wd.view.Page()
	}
	if wd.loading || wd.lastSync.IsZero() || time.Since(wd.lastSync) >= time.Second {
		a.syncWeb(wd)
	}
	wd.used = time.Now()
	a.maybeProbeLoopbackRetry(wd)
	a.pollWebDev(wd)
	if wd.dev.open || wd.dev.picking {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(250 * time.Millisecond)
	} else {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(webPoll)
	}

	isStartPage := wd.url == "" && !wd.loading
	var homeStarred, homeRecent, homeFlat []webHistoryEntry
	homeActiveIdx := -1
	if isStartPage {
		homeStarred, homeRecent, homeFlat, homeActiveIdx = a.webHomeItems(wd)
	}

	// 工具栏（常驻 6 项：后退、前进、刷新、地址栏[内嵌缩放芯片与星标]、手机、抽屉[带红点] + ⋯ 溢出菜单）。
	// TODO(mygo 1.0): .Background(colors(t).band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	toolbar := ui.Column().Key("web-toolbar").Style(style.NoShrink(true), style.Background(colors(t).band))
	toolbar.Children(func() {
		ui.Row().Style(style.Height(sz(36)), style.NoShrink(true), style.Padding(0, 8), style.Gap(2), style.Align(style.Center)).Children(func() {
			navButton := func(key string, icon *ui.SVG, label string, on bool) bool {
				// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
				b := iconButton(icon, label)
				if !on {
					// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
					b.Style(ui.LiveOpacity(0.35))
				}
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				return on && b.Clicked()
			}
			if navButton("web-back", iconBack, m.WebBack(), wd.back) && p != nil {
				p.GoBack()
			}
			if navButton("web-forward", iconForward, m.WebForward(), wd.forward) && p != nil {
				p.GoForward()
			}
			if wd.loading {
				if navButton("web-stop", iconClose, m.WebStop(), true) {
					// 页面已经显示出来、只差子资源时停下，WebKit 不一定再发载入结束的事件
					if p != nil {
						p.Stop()
					}
					wd.firstURL = ""
					wd.loading = false
					wd.progress = 0
				}
			} else if navButton("web-reload", iconRefresh, m.WebReload(), wd.url != "") && p != nil {
				a.reloadWeb(wd)
			}
			ui.Box().Style(style.Width(4))
			var in ui.Element
			addrPlaceholder := m.WebAddressPlaceholder()
			if isStartPage && len(a.webHistory().entries) > 0 {
				addrPlaceholder = m.WebAddressOrSearchPlaceholder()
			}
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.Align(style.Center), style.Gap(4)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1)).Children(func() {
					in = fieldInput(&wd.addr, addrPlaceholder)
				})
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if wd.device == "" && math.Abs(wd.desiredPageZoom()-1) > 0.01 {
					pct := int(math.Round(wd.desiredPageZoom() * 100))
					// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					chip := ui.Box().Key("web-zoom-chip").Style(style.Height(sz(22)), style.Padding(0, 6), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Background(colors(t).tint)).Role(ui.RoleButton).Tooltip(m.WebZoomReset(pct))
					chip.Children(func() {
						ui.Text(strconv.Itoa(pct)+"%").Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.Accent))
					})
					chip.OnClick(func() {
						a.stepWebZoom(wd, 0)
					})
				}
				if persistableWebURL(wd.url) != "" {
					starred := a.isWebURLStarred(wd.url)
					tip := m.WebHistoryStar()
					if starred {
						tip = m.WebHistoryUnstar()
					}
					if starIconButton("web-star", starred, tip) {
						a.toggleWebURLStar(wd.url, wd.title, w)
					}
				}
			})
			canFocus := !a.splitShown() || a.docFocusPane
			if canFocus && d.focus && wd.url == "" && !wd.loading {
				d.focus = false
				wd.addrFocus = true
			}
			if canFocus && wd.addrFocus {
				wd.addrFocus = false
				// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
				in.Focus()
			}
			wd.editing = in.Focused()
			if isStartPage {
				a.handleWebHomeKeys(w, d, in, homeFlat, &homeActiveIdx)
			} else {
				// TODO(mygo 1.0): this handler changes wd.editing, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				in.OnSubmit(func() {
					if link := webAddress(wd.addr); link != "" {
						wd.editing = false
						a.loadWeb(wd, link)
						if wd.view != nil {
							wd.view.Focus()
						}
					}
				})
				// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
				if in.Shortcut(0, ui.KeyEscape) {
					wd.addr = wd.url
					if wd.url != "" && wd.view != nil {
						wd.view.Focus()
					}
				}
			}
			ui.Box().Style(style.Width(4))
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			phone := iconButton(iconPhone, a.withKey(m.WebMobilePreview(), "webMobile"))
			if wd.device != "" {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				phone.Background(soft(t, style.Palette.Accent))
			}
			menuButton(phone, func(pm *popMenu) { a.deviceMenu(m, pm, wd) })
			// 开发者抽屉按钮（含未清错误计数小红点）。
			drawerBox := ui.Box().Key("web-drawer-wrap").Style(style.NoShrink(true))
			drawerBox.Children(func() {
				// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
				db := iconButton(iconCode, m.WebDrawerToggle())
				if wd.dev.open {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					db.Background(soft(t, style.Palette.Accent))
				}
				db.OnClick(func() {
					a.toggleWebDrawer(wd)
				})
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if wd.dev.errCount > 0 {
					dot := ui.Box().Key("web-err-dot").Style(style.Position(style.Absolute), style.Top(2), style.Right(2), style.Width(sz(6)), style.Height(sz(6)), style.Radius(full(sz(6))), style.Background(style.Palette.
						Danger))
					_ = dot
				}
			})
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			more := iconButton(iconMore, m.WebMore())
			menuButton(more, func(pm *popMenu) {
				if pm.Item(m.WebDevTools()).Icon(iconSliders).Keys(a.keyText("webDevTools")).Chosen() {
					a.toggleWebDevTools(wd)
				}
				if pm.Item(m.MenuWebFind()).Icon(iconSearch).Keys(a.keyText("webFind")).Chosen() {
					a.openWebFind(wd)
				}
				canInspect := wd.hasCommittedOnce && wd.failed == "" && !wd.crashed
				if pm.Item(m.WebInspectPick()).Icon(iconLocate).Keys(a.keyText("webInspect")).Disabled(!canInspect).Chosen() {
					a.toggleWebInspect(wd)
				}
				pm.Separator()
				if pm.Item(m.LinksCopyLink()).Icon(iconCopy).Disabled(wd.url == "").Chosen() {
					c.WriteClipboard(wd.url)
				}
				if pm.Item(m.LinksOpenInBrowser()).Icon(iconOpen).Disabled(wd.url == "").Chosen() {
					c.OpenURL(wd.url)
				}
			})
		})
		// 工具栏底边：载入中替换为细进度条，否则画普通细线。
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if wd.loading && wd.progress > 0 && wd.progress < 1 {
			prog := float32(min(max(wd.progress, 0.05), 1))
			accent := style.Palette.Accent
			lineColor := colors(t).line
			bar := ui.Box().Key("web-progress").Style(style.Height(webProgressBarHeight()), style.NoShrink(true))
			bar.Draw(func(pt *ui.Painter, r ui.Rect) {
				pt.Fill(ui.Rect{X: r.X, Y: r.Y + r.H - hairline, W: r.W, H: hairline}, lineColor, 0)
				pt.Fill(ui.Rect{X: r.X, Y: r.Y, W: r.W * prog, H: r.H}, accent, 0)
			})
		} else {
			// TODO(mygo 1.0): .Background(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Height(hairline), style.NoShrink(true), style.Background(colors(t).line))
		}
	})

	// 顶部按需横幅：子资源证书拦截 / 权限询问 / 下载完成提示 / 页内查找条。
	a.webBanners(wd)
	if wd.findOpen {
		a.webFindBar(wd)
	}

	canFocus := !a.splitShown() || a.docFocusPane
	if canFocus && d.focus && wd.dev.picking && wd.failed == "" && !wd.crashed && wd.hasCommittedOnce {
		d.focus = false
		wd.dev.focusOverlay = true
	}

	// 主体区域（页面 + 可选底部开发者抽屉）。
	body := ui.Column().Key("web-body").Style(style.Grow(1), style.Shrink(1))
	bodyH := body.Bounds().H
	body.Children(func() {
		stage := ui.Column().Key("web-viewport").Style(style.Grow(1), style.Shrink(1))
		sb := stage.Bounds()
		if sb.W > 100 && sb.H > 100 {
			a.lastWebSize = mygo.Size{Width: int(sb.W), Height: int(sb.H)}
		}
		stage.Children(func() {
			// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			switch {
			case wd.crashed:
				ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(8), style.Padding(24)).Children(func() {
					titleText(m.WebCrashedTitle(), fsTitle)
					ui.Text(m.WebCrashedDesc()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
					pressable(textButton(m.WebReload())).OnClick(func() {
						a.reloadWeb(wd)
					})
				})
			case wd.failed != "":
				// 不建 WebView 就不显示它，页面留着；重新载入或跳转后再显示。
				ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(8), style.Padding(24)).Children(func() {
					titleText(m.WebLoadFailed(wd.url), fsTitle)
					ui.Text(wd.failed).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted)).Selectable()
					if wd.failedCert != nil && (wd.failedCert.loopback || wd.failedCert.localNet) {
						hint := m.WebCertLocalHint(wd.failedCert.fingerprint)
						if wd.failedCert.loopback {
							hint = m.WebCertLoopbackHint(wd.failedCert.fingerprint)
						}
						// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(hint).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(colors(t).honey)).Selectable()
						pressable(accentButton(m.WebCertTrustReload())).OnClick(func() {
							a.trustCertAndReload(wd, wd.failedCert, false)
						})
					} else if addr, ok := loopbackDialAddr(wd.url); ok && !isCertErrorCode(wd.failedCode) {
						ui.Text(m.WebAutoRetry(addr)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					}
					pressable(textButton(m.WebReload())).OnClick(func() {
						a.reloadWeb(wd)
					})
				})
			case wd.url == "" && !wd.loading:
				activeKey := ""
				if homeActiveIdx >= 0 && homeActiveIdx < len(homeFlat) {
					activeKey = homeFlat[homeActiveIdx].Key
				}
				a.webStartView(w, d, homeStarred, homeRecent, activeKey)
			case !wd.hasCommittedOnce:
				// 首次文档提交前（含中途停止加载）画主题底色占位，消除深色主题首屏闪白且不关闭 WebKit drawsBackground。
				// TODO(mygo 1.0): .Background(colors(t).canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Key("web-placeholder").Style(style.Grow(1), style.Background(colors(t).canvas))
			case wd.device != "":
				a.deviceStage(d)
			default:
				ui.WebView(wd.view).Key("web:" + d.path).Style(style.Grow(1))
			}
			// 拾取模式下用 MyGo 原生透明遮罩覆盖在 WebView 上方接管指针事件；手机预览模式改放在 deviceStage 内部与 WebView 对齐。
			if wd.device == "" && wd.dev.picking && wd.failed == "" && !wd.crashed && wd.hasCommittedOnce {
				a.webInspectOverlay(wd)
			}
		})
		if wd.dev.open {
			a.webDevDrawer(w, wd, bodyH)
		}
	})
	if canFocus && d.focus {
		d.focus = false
		if wd.view != nil && !wd.view.IsDestroyed() {
			wd.view.Focus()
		}
	}
}

func (a *app) webBanners(wd *webDoc) {
	c := ui.Current()
	t := c.Theme()
	a.lastDark = t.Dark
	m := L()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if rc := wd.subCert; rc != nil {
		// TODO(mygo 1.0): .Background(colors(t).band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("web-subcert-bar").Style(style.NoShrink(true), style.Padding(6, 12), style.Gap(8), style.Align(style.Center), style.Background(colors(t).band), style.BorderColor(colors(t).line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
			hostPort := net.JoinHostPort(rc.host, strconv.Itoa(rc.port))
			// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.WebCertSubresourceHint(hostPort, rc.fingerprint)).Style(style.FontSize(fsSmall), style.TextColor(colors(t).honey), style.Grow(1), style.Shrink(1))
			pressable(textButton(m.WebCertTrustReload())).OnClick(func() {
				a.trustCertAndReload(wd, rc, true)
			})
			// TODO(mygo 1.0): this handler changes wd.subCert, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			iconButton(iconClose, m.CommonClose()).OnClick(func() {
				wd.subCert = nil
			})
		})
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if pm := wd.pendingPerm; pm != nil {
		permName := string(pm.kind)
		switch pm.kind {
		case mygo.PermissionGeolocation:
			permName = m.WebPermGeolocation()
		case mygo.PermissionNotifications:
			permName = m.WebPermNotifications()
		}
		// TODO(mygo 1.0): .Background(colors(t).band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("web-perm-bar").Style(style.NoShrink(true), style.Padding(6, 12), style.Gap(8), style.Align(style.Center), style.Background(colors(t).band), style.BorderColor(colors(t).line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
			ui.Text(m.WebPermPrompt(pm.origin, permName)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1))
			// TODO(mygo 1.0): this handler changes wd.pendingPerm, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			pressable(accentButton(m.WebPermAllow())).OnClick(func() {
				grantWebPerm(pm.origin, pm.kind)
				wd.pendingPerm = nil
				a.reloadWeb(wd)
			})
			pressable(textButton(m.WebPermDeny())).OnClick(func() {
				wd.pendingPerm = nil
			})
		})
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if wd.downloadNote != "" && time.Since(wd.downloadAt) < 10*time.Second {
		fg := style.Palette.Text
		if wd.downloadFailed {
			fg = style.Palette.Danger
		}
		// TODO(mygo 1.0): .Background(colors(t).band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("web-dl-bar").Style(style.NoShrink(true), style.Padding(6, 12), style.Gap(8), style.Align(style.Center), style.Background(colors(t).band), style.BorderColor(colors(t).line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
			ui.Text(wd.downloadNote).Style(style.FontSize(fsSmall), style.TextColor(fg), style.Grow(1), style.Shrink(1))
			if wd.downloadPath != "" {
				pressable(textButton(m.WebDownloadReveal())).OnClick(func() {
					mygo.Shell.ShowItemInFolder(wd.downloadPath)
				})
			}
			// TODO(mygo 1.0): this handler changes wd.downloadNote, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			iconButton(iconClose, m.CommonClose()).OnClick(func() {
				wd.downloadNote = ""
			})
		})
	}
}

func (a *app) webFindBar(wd *webDoc) {
	c := ui.Current()
	t := c.Theme()
	a.lastDark = t.Dark
	m := L()
	// TODO(mygo 1.0): .Background(colors(t).band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key("web-find-bar").Style(style.NoShrink(true), style.Padding(4, 12), style.Gap(6), style.Align(style.Center), style.Background(colors(t).band), style.BorderColor(colors(t).line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
		var in ui.Element
		ui.Column().Style(style.Width(webFindInputWidth()), style.Shrink(1)).Children(func() {
			in = fieldInput(&wd.findQuery, m.WebFindPlaceholder())
		})
		if wd.findFocus {
			wd.findFocus = false
			// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
			in.Focus()
		}
		if wd.findQuery != wd.findLastQuery {
			a.scheduleWebFind(wd)
		}
		in.OnSubmit(func() {
			a.runWebFind(wd, false, true)
		})
		// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
		if in.Shortcut(ui.Shift, ui.KeyEnter) {
			a.runWebFind(wd, true, true)
		}
		if in.Shortcut(0, ui.KeyEscape) {
			a.closeWebFind(wd)
			return
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if wd.findQuery != "" {
			cnt := m.WebFindNoMatches()
			if wd.findMatches > 0 {
				cnt = m.WebFindCount(wd.findActive, wd.findMatches)
			}
			ui.Text(cnt).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		}
		if toggleChip("Aa", m.WebFindMatchCase(), wd.findMatchCase) {
			wd.findMatchCase = !wd.findMatchCase
			a.runWebFind(wd, false, false)
		}
		// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
		iconButton(iconUp, m.WebFindPrev()).OnClick(func() {
			a.runWebFind(wd, true, true)
		})
		// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
		iconButton(iconDown, m.WebFindNext()).OnClick(func() {
			a.runWebFind(wd, false, true)
		})
		ui.Box().Style(style.Grow(1))
		// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
		iconButton(iconClose, m.CommonClose()).OnClick(func() {
			a.closeWebFind(wd)
		})
	})
}

// webAddress 把地址栏里的文字变成网址：没写协议的补 https://，本机、局域网地址和 .local 补 http://
// （开发服务器一般没有证书），file:// 网址和绝对路径是本地文件，不像网址的返回空。
func webAddress(s string) string {
	s = strings.TrimSpace(s)
	if filepath.IsAbs(s) {
		return fileURL(filepath.Clean(s))
	}
	if isFileURL(s) {
		return s
	}
	if s == "" || strings.ContainsAny(s, " \t") {
		return ""
	}
	if !strings.Contains(s, "://") {
		u, err := url.Parse("http://" + s)
		if err != nil || u.Host == "" {
			return ""
		}
		host := u.Hostname()
		switch {
		case plainHTTP(host):
			s = "http://" + s
		case strings.Contains(host, "."):
			s = "https://" + s
		default:
			return ""
		}
	}
	if !isWebURL(s) {
		return ""
	}
	return s
}

// plainHTTP 报告主机是不是本机或局域网：localhost、IP 地址（v4、v6）、.local 的 mDNS 名字。
func plainHTTP(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return true
	}
	return net.ParseIP(host) != nil
}
