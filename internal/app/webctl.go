package app

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"posse/internal/rpc"
)

// posse web 的窗口一侧：网页标签在窗口进程里，常驻进程看不到，CLI 直接连窗口进程的 app.sock。

//go:embed webctl.js
var webctlJS string

// CtlSocket 是窗口进程接 posse web 请求的 socket。
func CtlSocket(home string) string { return rpc.AppCtlSocket(home) }

// errCtlBusy 是同一 home 已有窗口进程在接 posse web 的请求。
var errCtlBusy = errors.New("another Posse window already serves app.sock")

// listenCtl 监听窗口的 socket：有人应答就不接管，没人应答的残留文件删掉重建。
func listenCtl(path string) (net.Listener, error) {
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return nil, errCtlBusy
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// 和常驻进程的 socket 同一信任边界：只有同一用户能连
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// serveCtl 在 ln 上起 app.sock 的服务，返回的函数停掉它并删掉 socket。
func (a *app) serveCtl(ln net.Listener) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.ctlServer().Serve(ctx, ln)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (a *app) ctlServer() *rpc.Server {
	s := rpc.NewServer()
	s.Handle("app.focus", a.ctlFocus)
	s.Handle("app.open", a.ctlOpen)
	s.Handle("app.select", a.ctlSelect)
	s.Handle("app.memory", a.ctlMemory)
	s.Handle("theme.reload", a.ctlThemeReload)
	s.Handle("config.reload", a.ctlConfigReload)
	s.Handle("web.list", a.webList)
	s.Handle("web.open", a.webOpen)
	s.Handle("web.close", a.webClose)
	s.Handle("web.focus", a.webFocus)
	s.Handle("web.nav", a.webNav)
	s.Handle("web.run", a.webRun)
	s.Handle("web.eval", a.webEval)
	s.Handle("web.screenshot", a.webScreenshot)
	s.Handle("web.device", a.webDeviceSet)
	s.Handle("web.devtools", a.webDevToolsToggle)
	return s
}

// ctlFocus 把窗口叫到前面：同一 home 再开窗口时，新进程调它后退出。
func (a *app) ctlFocus(ctx context.Context, _ json.RawMessage) (any, error) {
	return nil, a.onMain(ctx, func() {
		if a.screenSaverBlocking() {
			return
		}
		a.win.Show()
		a.win.Focus()
	})
}

// ctlThemeReload 在 CLI 修改 ui.json 主题配置或导入主题后，把磁盘上的主题 5 字段热同步到运行中的窗口，
// 避免桌面端后续 saveState 覆盖 CLI 的修改。
func (a *app) ctlThemeReload(ctx context.Context, _ json.RawMessage) (any, error) {
	return nil, a.onMain(ctx, func() {
		a.windowOwner().reloadThemeFromDisk()
	})
}

// ctlConfigReload 在 CLI 修改 agents.json 或 ui.json 偏好设置后，热同步磁盘配置到运行中的桌面窗口，
// 避免桌面端后续 saveState 写回旧内存值覆盖 CLI 的修改。
func (a *app) ctlConfigReload(ctx context.Context, _ json.RawMessage) (any, error) {
	return nil, a.onMain(ctx, func() {
		a.windowOwner().reloadConfigFromDisk()
	})
}

// onMain 在主线程上跑 fn 并等它跑完；请求先结束就不等了。
func (a *app) onMain(ctx context.Context, fn func()) error {
	done := make(chan struct{})
	update := a.mainUpdate
	if update == nil {
		update = a.win.Update
	}
	update(func() {
		defer close(done)
		// 请求已经结束（超时、CLI 断开）就不做了：CLI 已经报了失败，再开标签、跳转会让它重试时做两遍
		if ctx.Err() == nil {
			fn()
		}
	})
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// webTarget 是请求指定的网页标签：workspace 为空时用侧栏选中的工作区，tab 为 0 时用最近看过的那个。
type webTarget struct {
	Workspace string `json:"workspace,omitempty"`
	Tab       int    `json:"tab,omitempty"`
}

// webTab 是 web.list 的一项。
type webTab struct {
	Tab     int    `json:"tab"`
	URL     string `json:"url"`
	Title   string `json:"title"`
	Loading bool   `json:"loading"`
	Failed  string `json:"failed,omitempty"`
	// Current 是不带 --tab 时操作的那个
	Current bool `json:"current"`
}

// webWorkspace 找请求的工作区。只在主线程调。
func (a *app) webWorkspace(id string) (*workspace, error) {
	if id == "" {
		id = a.selected
	}
	if w := a.workspace(id); w != nil {
		return w, nil
	}
	if id == "" {
		return nil, rpc.Errorf(rpc.CodeNotFound, "no workspace selected in the Posse window; pass --workspace")
	}
	return nil, rpc.Errorf(rpc.CodeNotFound, "workspace %s not found in the Posse window", id)
}

// webDocs 是工作区里的网页标签，按标签栏的顺序。只在主线程调。
func (a *app) webDocs(w *workspace) []*webDoc {
	var out []*webDoc
	if v := a.savedFilesView(w); v != nil {
		for _, d := range v.docs {
			if d.isWebTab() {
				out = append(out, d.web)
			}
		}
	}
	return out
}

// currentWeb 是不指定编号时操作的网页标签：最近显示过的，都没显示过就是最后开的。
func currentWeb(docs []*webDoc) *webDoc {
	var cur *webDoc
	for _, wd := range docs {
		if cur == nil || wd.used.After(cur.used) || (wd.used.Equal(cur.used) && wd.id > cur.id) {
			cur = wd
		}
	}
	return cur
}

// findWeb 按请求找网页标签；若命中从 ui.json 恢复的休眠标签，立即挂载其 WebView。只在主线程调。
func (a *app) findWeb(t webTarget) (*webDoc, bool, error) {
	w, err := a.webWorkspace(t.Workspace)
	if err != nil {
		return nil, false, err
	}
	docs := a.webDocs(w)
	if len(docs) == 0 {
		return nil, false, rpc.Errorf(rpc.CodeNotFound, "workspace %s has no web tab; open one with posse web open <url>", w.Label)
	}
	var wd *webDoc
	if t.Tab == 0 {
		wd = currentWeb(docs)
	} else {
		for _, item := range docs {
			if item.id == t.Tab {
				wd = item
				break
			}
		}
	}
	if wd == nil {
		return nil, false, missingWebTab(w, t.Tab)
	}
	woke := false
	if wd.dormant {
		woke = true
		if v := a.files[w.ID]; v != nil {
			for _, d := range v.docs {
				if d.web == wd {
					if err := a.mountWebView(w, d, true); err != nil {
						return nil, false, rpc.Errorf(rpc.CodeInternal, "%s", err)
					}
					break
				}
			}
		}
	}
	if wd.view == nil || wd.view.IsDestroyed() {
		return nil, false, rpc.Errorf(rpc.CodeInternal, "web tab %d view unavailable", wd.id)
	}
	return wd, woke, nil
}

func missingWebTab(w *workspace, id int) error {
	return rpc.Errorf(rpc.CodeNotFound, "no web tab %d in workspace %s; see posse web list", id, w.Label)
}

// webHandle 是交给后台用的网页标签：view 在主线程上取出，标签关掉时 webDoc.view 会被清掉。
type webHandle struct {
	id                  int
	view                *mygo.WebView
	waitingForPlacement bool
	empty               bool
}

func webTabFailed(wd *webDoc) string {
	if wd.failed != "" {
		return wd.failed
	}
	if wd.crashed {
		return "web content process crashed"
	}
	return ""
}

func webTargetError(wd *webDoc) error {
	switch {
	case wd.crashed:
		return rpc.Errorf(rpc.CodeConflict, "tab %d web content process crashed; run posse web reload to recover", wd.id)
	case wd.failed != "":
		return rpc.Errorf(rpc.CodeConflict, "tab %d failed to load %s: %s", wd.id, wd.url, wd.failed)
	default:
		return nil
	}
}

// target 在主线程上找网页标签，交回它的页面供后台调用（Eval、截图会等页面，不能占着主线程）。
func (a *app) target(ctx context.Context, t webTarget) (webHandle, error) {
	var h webHandle
	var woke bool
	var ferr error
	err := a.onMain(ctx, func() {
		wd, didWake, err := a.findWeb(t)
		switch {
		case err != nil:
			ferr = err
		default:
			if terr := webTargetError(wd); terr != nil {
				ferr = terr
				return
			}
			woke = didWake
			h = webHandle{id: wd.id, view: wd.view, waitingForPlacement: wd.firstURL != "", empty: wd.url == "" && !wd.loading}
		}
	})
	if err != nil {
		return h, err
	}
	if ferr != nil {
		return h, ferr
	}
	if woke && h.view != nil {
		if err := a.waitForWebWake(ctx, t, h); err != nil {
			return h, err
		}
	}
	return h, nil
}

// waitForWebWake 在 CLI 首次唤醒休眠网页后等待本次导航提交或结束，避免首条 eval/snapshot/screenshot 落到空白页。
func (a *app) waitForWebWake(ctx context.Context, t webTarget, h webHandle) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if h.view.IsDestroyed() {
			return rpc.Errorf(rpc.CodeNotFound, "web tab %d was closed", h.id)
		}
		_, pending, loading := h.view.NavigationState()
		var done bool
		var terr error
		if err := a.onMain(ctx, func() {
			wd, _, err := a.findWeb(t)
			if err != nil {
				terr = err
				return
			}
			if e := webTargetError(wd); e != nil {
				terr = e
				return
			}
			done = (wd.hasCommittedOnce && !pending && !loading) || (!wd.loading && !pending && !loading)
		}); err != nil {
			return err
		}
		if terr != nil {
			return terr
		}
		if done || time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
}

// closedErr 把页面已销毁时的报错换成标签已关。
func (h webHandle) closedErr(err error) error {
	if err != nil && h.view.IsDestroyed() {
		return rpc.Errorf(rpc.CodeNotFound, "web tab %d was closed", h.id)
	}
	return err
}

func (a *app) webList(ctx context.Context, params json.RawMessage) (any, error) {
	var p webTarget
	if err := rpc.Decode(params, &p); err != nil {
		return nil, err
	}
	var out []webTab
	var ferr error
	err := a.onMain(ctx, func() {
		w, err := a.webWorkspace(p.Workspace)
		if err != nil {
			ferr = err
			return
		}
		docs := a.webDocs(w)
		cur := currentWeb(docs)
		out = []webTab{}
		for _, wd := range docs {
			a.syncWeb(wd)
			out = append(out, webTab{Tab: wd.id, URL: wd.url, Title: wd.title, Loading: wd.loading, Failed: webTabFailed(wd), Current: wd == cur})
		}
	})
	if err != nil {
		return nil, err
	}
	return out, ferr
}

func (a *app) webOpen(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		webTarget
		URL   string `json:"url"`
		Reuse bool   `json:"reuse,omitempty"`
	}
	if err := rpc.Decode(params, &p); err != nil {
		return nil, err
	}
	link := webAddress(p.URL)
	if link == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "not a web address: %q", p.URL)
	}
	var tab webTab
	var ferr error
	err := a.onMain(ctx, func() {
		w, err := a.webWorkspace(p.Workspace)
		if err != nil {
			ferr = err
			return
		}
		var d *fileDoc
		if p.Reuse {
			d = a.reusableWebTab(w, p.Tab)
			if d == nil && p.Tab != 0 {
				ferr = missingWebTab(w, p.Tab)
				return
			}
		}
		// 不抢键盘：用户可能正在别的地方打字
		if d == nil {
			_, d = a.openWebTab(w, link, false)
			if d.err != "" {
				ferr = rpc.Errorf(rpc.CodeInternal, "%s", d.err)
				return
			}
			d.web.used = time.Now()
		} else {
			if err := a.reuseWebTab(w, d, link, false); err != nil {
				ferr = rpc.Errorf(rpc.CodeInternal, "%s", err)
				return
			}
		}
		tab = webTab{Tab: d.web.id, URL: link, Loading: d.web.loading, Failed: d.web.failed, Current: true}
	})
	if err != nil {
		return nil, err
	}
	return tab, ferr
}

func (a *app) webNav(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		webTarget
		Action string `json:"action"` // goto、reload、back、forward
		URL    string `json:"url,omitempty"`
	}
	if err := rpc.Decode(params, &p); err != nil {
		return nil, err
	}
	link := ""
	if p.Action == "goto" {
		if link = webAddress(p.URL); link == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "not a web address: %q", p.URL)
		}
	}
	var ferr error
	err := a.onMain(ctx, func() {
		wd, _, err := a.findWeb(p.webTarget)
		if err != nil {
			ferr = err
			return
		}
		pg := wd.view.Page()
		switch p.Action {
		case "goto":
			a.loadWeb(wd, link)
		case "reload":
			a.reloadWeb(wd)
		case "back":
			if !pg.CanGoBack() {
				ferr = rpc.Errorf(rpc.CodeConflict, "no page to go back to")
				return
			}
			pg.GoBack()
		case "forward":
			if !pg.CanGoForward() {
				ferr = rpc.Errorf(rpc.CodeConflict, "no page to go forward to")
				return
			}
			pg.GoForward()
		default:
			ferr = rpc.Errorf(rpc.CodeBadRequest, "unknown action %q", p.Action)
		}
	})
	if err != nil {
		return nil, err
	}
	return nil, ferr
}

// webRun 调页面里 webctl.js 的一个函数：snapshot、click、fill、press、check、console。
func (a *app) webRun(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		webTarget
		Fn   string `json:"fn"`
		Args []any  `json:"args,omitempty"`
	}
	if err := rpc.Decode(params, &p); err != nil {
		return nil, err
	}
	switch p.Fn {
	case "snapshot", "click", "fill", "press", "check", "console", "errors", "network":
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown function %q", p.Fn)
	}
	args, err := json.Marshal(p.Args)
	if err != nil {
		return nil, err
	}
	if p.Args == nil {
		args = []byte("[]")
	}
	// 包成一个表达式：mygo 先按表达式编译，编译不过再当函数体跑，那次 SyntaxError 会进页面的 error 事件
	js := fmt.Sprintf("(() => {\n%s\nreturn window.__posse.%s(...%s)\n})()", webctlJS, p.Fn, args)
	if p.Fn == "check" {
		waitForLoad := len(p.Args) > 0 && p.Args[0] == "load"
		return a.checkWeb(ctx, p.webTarget, js, waitForLoad)
	}
	return a.eval(ctx, p.webTarget, js)
}

func (a *app) webEval(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		webTarget
		JS string `json:"js"`
	}
	if err := rpc.Decode(params, &p); err != nil {
		return nil, err
	}
	return a.eval(ctx, p.webTarget, p.JS)
}

func (a *app) eval(ctx context.Context, t webTarget, js string) (any, error) {
	h, err := a.target(ctx, t)
	if err != nil {
		return nil, err
	}
	return h.eval(ctx, js)
}

func (a *app) checkWeb(ctx context.Context, t webTarget, js string, waitForLoad bool) (any, error) {
	h, err := a.target(ctx, t)
	if err != nil {
		return nil, err
	}
	if h.waitingForPlacement {
		return false, nil
	}
	revision, pending, loading := h.view.NavigationState()
	if pending || (waitForLoad && loading) {
		return false, nil
	}
	v, err := h.eval(ctx, js)
	if matched, _ := v.(bool); err == nil && matched {
		// 求值期间也可能开始了下一次跳转，旧页面的匹配不算。
		after, pending, loading := h.view.NavigationState()
		if after != revision || pending || (waitForLoad && loading) {
			return false, nil
		}
	}
	return v, err
}

func (h webHandle) eval(ctx context.Context, js string) (any, error) {
	v, err := h.view.Page().EvalContext(ctx, js)
	if je := (*mygo.EvalError)(nil); errors.As(err, &je) {
		return nil, rpc.Errorf("js_error", "%s", je.Message)
	}
	return v, h.closedErr(err)
}

func (a *app) webScreenshot(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		webTarget
		Selector string `json:"selector,omitempty"`
	}
	if err := rpc.Decode(params, &p); err != nil {
		return nil, err
	}
	h, err := a.target(ctx, p.webTarget)
	if err != nil {
		return nil, err
	}
	if h.empty {
		return nil, rpc.Errorf(rpc.CodeConflict, "tab %d is empty; navigate to a URL before taking a screenshot", h.id)
	}
	var cropBox *struct {
		Rect   webRect `json:"rect"`
		VW     float64 `json:"vw"`
		VH     float64 `json:"vh"`
		VScale float64 `json:"vScale"`
		VLeft  float64 `json:"vLeft"`
		VTop   float64 `json:"vTop"`
	}
	if p.Selector != "" {
		argSel, _ := json.Marshal(p.Selector)
		js := fmt.Sprintf("(() => {\n%s\nreturn window.__posse.rectOf(%s)\n})()", webctlJS, string(argSel))
		v, err := h.eval(ctx, js)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		cropBox = &struct {
			Rect   webRect `json:"rect"`
			VW     float64 `json:"vw"`
			VH     float64 `json:"vh"`
			VScale float64 `json:"vScale"`
			VLeft  float64 `json:"vLeft"`
			VTop   float64 `json:"vTop"`
		}{}
		if err := json.Unmarshal(raw, cropBox); err != nil {
			return nil, err
		}
	}
	pngBytes, err := h.view.CapturePage()
	if err = h.closedErr(err); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) {
			return nil, err
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "capture page: %v", err)
	}
	// 从没显示过的页面没有尺寸，WebKit 交回空图：工作区在窗口里没选中过时就是这样
	if len(pngBytes) == 0 {
		return nil, rpc.Errorf(rpc.CodeConflict, "tab %d has never been on screen, so there is nothing to capture; it shows once its workspace is selected in the Posse window (snapshot works without it)", h.id)
	}
	if cropBox != nil {
		cropped := cropElementPNG(pngBytes, cropBox.Rect, cropBox.VW, cropBox.VH, cropBox.VScale, cropBox.VLeft, cropBox.VTop)
		if len(cropped) == 0 {
			return nil, rpc.Errorf(rpc.CodeConflict, "element %q is empty or outside the visible viewport", p.Selector)
		}
		pngBytes = cropped
	}
	return struct {
		Tab int    `json:"tab"`
		PNG []byte `json:"png"`
	}{h.id, pngBytes}, nil
}

func (a *app) webDevToolsToggle(ctx context.Context, params json.RawMessage) (any, error) {
	var p webTarget
	if err := rpc.Decode(params, &p); err != nil {
		return nil, err
	}
	var tab int
	var opened bool
	var ferr error
	err := a.onMain(ctx, func() {
		wd, _, err := a.findWeb(p)
		if err != nil {
			ferr = err
			return
		}
		opened = a.toggleWebDevTools(wd)
		tab = wd.id
	})
	if err != nil {
		return nil, err
	}
	if ferr != nil {
		return nil, ferr
	}
	return map[string]any{"tab": tab, "opened": opened}, nil
}

// webDeviceSet 开关手机预览（webdevice.go）：device 是机型 ID，off 或空是关掉。
func (a *app) webDeviceSet(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		webTarget
		Device    string `json:"device"`
		Landscape bool   `json:"landscape,omitempty"`
	}
	if err := rpc.Decode(params, &p); err != nil {
		return nil, err
	}
	if p.Device == "off" {
		p.Device = ""
	}
	dev, ok := deviceByID(p.Device)
	if p.Device != "" && !ok {
		ids := make([]string, 0, len(webDevices))
		for _, d := range webDevices {
			ids = append(ids, d.id)
		}
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown device %q; use one of %s or off", p.Device, strings.Join(ids, ", "))
	}
	var tab int
	var ferr error
	err := a.onMain(ctx, func() {
		wd, _, err := a.findWeb(p.webTarget)
		if err != nil {
			ferr = err
			return
		}
		a.setWebDevice(wd, p.Device, p.Landscape)
		tab = wd.id
	})
	if err != nil {
		return nil, err
	}
	if ferr != nil {
		return nil, ferr
	}
	out := map[string]any{"tab": tab, "device": p.Device}
	if ok {
		w, h := dev.size(p.Landscape)
		out["name"], out["width"], out["height"] = dev.name, w, h
	}
	return out, nil
}

// webClose 关闭指定网页标签；休眠标签直接走 closeDoc 关闭，不为其挂载 WebView。
func (a *app) webClose(ctx context.Context, params json.RawMessage) (any, error) {
	var p webTarget
	if len(params) > 0 {
		if err := rpc.Decode(params, &p); err != nil {
			return nil, err
		}
	}
	var closedID int
	var wsID string
	var ferr error
	err := a.onMain(ctx, func() {
		w, err := a.webWorkspace(p.Workspace)
		if err != nil {
			ferr = err
			return
		}
		v := a.savedFilesView(w)
		docs := a.webDocs(w)
		if v == nil || len(docs) == 0 {
			ferr = rpc.Errorf(rpc.CodeNotFound, "workspace %s has no web tab", w.Label)
			return
		}
		var wd *webDoc
		if p.Tab == 0 {
			wd = currentWeb(docs)
		} else {
			for _, item := range docs {
				if item.id == p.Tab {
					wd = item
					break
				}
			}
		}
		if wd == nil {
			ferr = missingWebTab(w, p.Tab)
			return
		}
		var targetDoc *fileDoc
		for _, d := range v.docs {
			if d.web == wd {
				targetDoc = d
				break
			}
		}
		if targetDoc == nil {
			ferr = missingWebTab(w, wd.id)
			return
		}
		closedID = wd.id
		wsID = w.ID
		a.closeDoc(v, targetDoc)
	})
	if err != nil {
		return nil, err
	}
	if ferr != nil {
		return nil, ferr
	}
	return map[string]any{"closed": closedID, "workspace": wsID}, nil
}

// webFocus 切换到指定网页标签并将其置为激活状态；屏保锁屏时拒绝打扰当前界面。
func (a *app) webFocus(ctx context.Context, params json.RawMessage) (any, error) {
	var p webTarget
	if len(params) > 0 {
		if err := rpc.Decode(params, &p); err != nil {
			return nil, err
		}
	}
	var tab webTab
	var ferr error
	err := a.onMain(ctx, func() {
		if a.screenSaverBlocking() {
			ferr = rpc.Errorf(rpc.CodePermissionDenied, "screen saver is active")
			return
		}
		w, err := a.webWorkspace(p.Workspace)
		if err != nil {
			ferr = err
			return
		}
		wd, _, err := a.findWeb(p)
		if err != nil {
			ferr = err
			return
		}
		v := a.savedFilesView(w)
		if v == nil {
			ferr = missingWebTab(w, wd.id)
			return
		}
		var targetDoc *fileDoc
		for _, d := range v.docs {
			if d.web == wd {
				targetDoc = d
				break
			}
		}
		if targetDoc == nil {
			ferr = missingWebTab(w, wd.id)
			return
		}
		a.selected = w.ID
		a.revealSel = true
		v.cur = targetDoc
		wd.used = time.Now()
		a.activateExistingTabInLayout(w, docKey(targetDoc))
		a.markDirty()
		if a.win != nil {
			a.win.Show()
			a.win.Focus()
		}
		a.syncWeb(wd)
		tab = webTab{Tab: wd.id, URL: wd.url, Title: wd.title, Loading: wd.loading, Failed: webTabFailed(wd), Current: true}
	})
	if err != nil {
		return nil, err
	}
	if ferr != nil {
		return nil, ferr
	}
	return tab, nil
}

type appSelectParams struct {
	Workspace  string `json:"workspace,omitempty"`
	Terminal   string `json:"terminal,omitempty"`
	Discussion string `json:"discussion,omitempty"`
	Panel      string `json:"panel,omitempty"`    // files | changes | diff | close
	Settings   string `json:"settings,omitempty"` // about | general | profile | appearance | terminal | agent | builtin-skills | keys | plugins | mobile | notify | close
}

type appSelectResult struct {
	Workspace  string `json:"workspace,omitempty"`
	Terminal   string `json:"terminal,omitempty"`
	Discussion string `json:"discussion,omitempty"`
	Panel      string `json:"panel,omitempty"`
	Settings   string `json:"settings,omitempty"`
}

func validAppSelectSettingsRoute(route string) bool {
	switch route {
	case settingsRouteAbout, settingsRouteGeneral, settingsRouteProfile, settingsRouteAppearance,
		settingsRouteTerminal, settingsRouteAgent, settingsRouteBuiltinSkills, settingsRouteKeys,
		settingsRoutePlugins, settingsRouteMobile, settingsRouteNotify, "close":
		return true
	default:
		return false
	}
}

// ctlSelect 在本机窗口按 ID 切换工作区、终端、讨论、右侧文件/变更面板或独立设置页；
// 屏保生效时拒绝，已休眠（parked）终端绝不隐式唤醒。
func (a *app) ctlSelect(ctx context.Context, params json.RawMessage) (any, error) {
	var p appSelectParams
	if len(params) > 0 {
		if err := rpc.Decode(params, &p); err != nil {
			return nil, err
		}
	}
	p.Workspace = strings.TrimSpace(p.Workspace)
	p.Terminal = strings.TrimSpace(p.Terminal)
	p.Discussion = strings.TrimSpace(p.Discussion)
	p.Panel = strings.ToLower(strings.TrimSpace(p.Panel))
	p.Settings = strings.ToLower(strings.TrimSpace(p.Settings))
	if p.Workspace == "" && p.Terminal == "" && p.Discussion == "" && p.Panel == "" && p.Settings == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "specify at least one of workspace, terminal, discussion, panel or settings")
	}
	if p.Panel != "" && p.Panel != "files" && p.Panel != "changes" && p.Panel != "diff" && p.Panel != "close" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "panel must be files, changes, diff or close")
	}
	if p.Settings != "" && !validAppSelectSettingsRoute(p.Settings) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "settings must be about, general, profile, appearance, terminal, agent, builtin-skills, keys, plugins, mobile, notify or close")
	}

	local := a.windowOwner()
	var blocked, needSwitchLocal bool
	if err := local.onMain(ctx, func() {
		if local.screenSaverBlocking() {
			blocked = true
			return
		}
		if local.views != nil && (local.views.active.Load() != local || local.views.target != local) {
			needSwitchLocal = true
			if local.host != nil {
				local.host.prepareLocalReturn()
			}
			local.resetOpenReady()
			local.views.activate(localHostID)
			local.wakePoll()
		}
	}); err != nil {
		return nil, err
	}
	if blocked {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "screen saver is active")
	}
	if needSwitchLocal {
		if err := local.waitOpenReady(ctx); err != nil {
			return nil, err
		}
	}

	var res appSelectResult
	var ferr error
	err := local.onMain(ctx, func() {
		if local.screenSaverBlocking() {
			ferr = rpc.Errorf(rpc.CodePermissionDenied, "screen saver is active")
			return
		}
		var targetWS *workspace
		switch {
		case p.Discussion != "":
			found := local.disc.sel == p.Discussion || local.disc.details[p.Discussion] != nil
			if !found {
				for _, item := range local.disc.list {
					if item.Key == p.Discussion {
						found = true
						break
					}
				}
			}
			if !found {
				ferr = rpc.Errorf(rpc.CodeNotFound, "discussion %q not found in the Posse window", p.Discussion)
				return
			}
			local.openDiscussion(p.Discussion)
			res.Discussion = p.Discussion
		case p.Terminal != "":
			w, term := local.findTerminal(p.Terminal)
			if w == nil || term == nil {
				ferr = rpc.Errorf(rpc.CodeNotFound, "terminal %q not found in the Posse window", p.Terminal)
				return
			}
			if term.Parked {
				ferr = rpc.Errorf(rpc.CodeConflict, "terminal %s is parked; wake it explicitly with posse terminal resume", term.ID)
				return
			}
			local.openTerminal(w.ID, term.ID)
			targetWS = w
			res.Workspace = w.ID
			res.Terminal = term.ID
		case p.Workspace != "":
			w := local.workspace(p.Workspace)
			if w == nil {
				ferr = rpc.Errorf(rpc.CodeNotFound, "workspace %q not found in the Posse window", p.Workspace)
				return
			}
			local.selected = w.ID
			local.revealSel = true
			targetWS = w
			res.Workspace = w.ID
		}

		if p.Panel != "" {
			if targetWS == nil {
				targetWS = local.workspace(local.selected)
			}
			if targetWS == nil {
				ferr = rpc.Errorf(rpc.CodeNotFound, "no workspace selected in the Posse window; pass --workspace")
				return
			}
			res.Workspace = targetWS.ID
			switch p.Panel {
			case "files":
				local.openFilesPanel(targetWS, sideFiles)
				res.Panel = "files"
			case "changes", "diff":
				local.openFilesPanel(targetWS, sideChanges)
				res.Panel = "changes"
			case "close":
				local.setFilesPanel(targetWS.ProjectID, false)
				res.Panel = "close"
			}
		}
		if p.Settings != "" {
			if p.Settings == "close" {
				local.closeSettingsWindow()
			} else {
				local.openSettingsRoute(p.Settings)
			}
			res.Settings = p.Settings
		}
		local.markDirty()
	})
	if err != nil {
		return nil, err
	}
	if ferr != nil {
		return nil, ferr
	}
	return res, nil
}
