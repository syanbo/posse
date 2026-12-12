package app

import (
	"fmt"
	"math"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/locales"
)

// 网页标签的手机预览：Mac 上的 WebKit 没有设备模拟，也不认 <meta viewport>，排版宽度就是视图宽度。
// 所以把网页放进一块手机尺寸的视图里居中，换上手机浏览器的 UA；窗口放不下时连视图带页面一起缩小
// （页面缩放让 CSS 宽度保持机型的宽度），排版不变。触摸事件、安全区、设备像素比模拟不了。

// webDevice 是手机预览模拟的机型，尺寸是竖屏的 CSS 像素。
type webDevice struct {
	id   string
	name string
	w, h float32
	ua   string
}

const (
	uaIPhone  = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"
	uaIPad    = "Mozilla/5.0 (iPad; CPU OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"
	uaAndroid = "Mozilla/5.0 (Linux; Android 15; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"
)

var webDevices = []webDevice{
	{"iphone", "iPhone 15/16", 393, 852, uaIPhone},
	{"se", "iPhone SE", 375, 667, uaIPhone},
	{"pixel", "Pixel 8", 412, 915, uaAndroid},
	{"ipad", "iPad mini", 768, 1024, uaIPad},
}

func deviceByID(id string) (webDevice, bool) {
	for _, d := range webDevices {
		if d.id == id {
			return d, true
		}
	}
	return webDevice{}, false
}

// size 是这台机型按 landscape 摆放时的宽高。
func (d webDevice) size(landscape bool) (float32, float32) {
	if landscape {
		return d.h, d.w
	}
	return d.w, d.h
}

// deviceZoom 是机型在 availW×availH 里放得下的缩放，不放大；还不知道可用空间时是 1。
// 缩放取到 1% 免得窗口每变一点就重设一次页面缩放、页面跟着重排。
func deviceZoom(w, h, availW, availH float32) float64 {
	if availW <= 0 || availH <= 0 {
		return 1
	}
	z := min(1, availW/w, availH/h)
	return math.Floor(float64(z)*100) / 100
}

// setWebDevice 开关手机预览、换机型或横竖屏：换 UA 后重新载入一次，按 UA 判断设备的网站也认成手机。
// id 为空是关掉，回到电脑的 UA 和原来的大小。
func (a *app) setWebDevice(wd *webDoc, id string, landscape bool) {
	if id != "" {
		if _, ok := deviceByID(id); !ok {
			return
		}
	}
	uaChanged := devUA(wd.device) != devUA(id)
	wd.device, wd.landscape = id, landscape && id != ""
	if id != "" && a.state.WebDevice != id {
		a.state.WebDevice = id
		a.saveState()
	}
	if wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	p := wd.view.Page()
	if id == "" && wd.zoom != 0 {
		p.SetZoomFactor(wd.desiredPageZoom())
	}
	if id == "" {
		wd.zoom = 0
	}
	if uaChanged {
		p.SetUserAgent(devUA(id))
		a.reloadWeb(wd)
	}
}

// devUA 是机型的 UA，关掉手机预览时返回标准桌面 Safari UA，避免回到缺 Safari/ 的默认 UA。
func devUA(id string) string {
	if d, ok := deviceByID(id); ok {
		return d.ua
	}
	return desktopWebUA()
}

// toggleWebDevice 是 ⇧⌘M：开着就关，关着就用上次选的机型打开。
func (a *app) toggleWebDevice(wd *webDoc) {
	if wd.device != "" {
		a.setWebDevice(wd, "", false)
		return
	}
	id := a.state.WebDevice
	if _, ok := deviceByID(id); !ok {
		id = webDevices[0].id
	}
	a.setWebDevice(wd, id, false)
}

// deviceMenu 是工具栏上手机按钮的菜单：电脑、各机型和横屏。
func (a *app) deviceMenu(msg locales.Messages, m *popMenu, wd *webDoc) {
	if m.Item(msg.WebDesktop()).Checked(wd.device == "").Chosen() {
		a.setWebDevice(wd, "", false)
	}
	for _, d := range webDevices {
		label := fmt.Sprintf("%s  %.0f×%.0f", d.name, d.w, d.h)
		if m.Item(label).Checked(wd.device == d.id).Chosen() {
			a.setWebDevice(wd, d.id, wd.landscape)
		}
	}
	m.Separator()
	if m.Item(msg.WebLandscape()).Checked(wd.landscape).Disabled(wd.device == "").Chosen() {
		a.setWebDevice(wd, wd.device, !wd.landscape)
	}
}

// deviceStage 画手机预览：一块机型大小的网页居中放在底色上，上面一行写机型、尺寸和缩放。
func (a *app) deviceStage(d *fileDoc) {
	c := ui.Current()
	wd := d.web
	t := currentTheme(c)
	dev, ok := deviceByID(wd.device)
	if !ok {
		return
	}
	w, h := dev.size(wd.landscape)
	const pad, caption = 16, 28
	// TODO(mygo 1.0): .Background(colors(t).band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	stage := ui.Column().Key("web-stage").Style(s.Grow(1), s.Align(s.Center), s.Padding(pad), s.Gap(8), s.Background(colors(t).band), s.BorderColor(colors(t).line), s.BorderWidth(hairline, 0, 0, 0))
	b := stage.Bounds()
	vw, vh, zoom := deviceView(w, h, deviceZoom(w, h, b.W-2*pad, b.H-2*pad-caption))
	if zoom != wd.zoom {
		wd.zoom = zoom
		wd.view.Page().SetZoomFactor(zoom)
	}
	stage.Children(func() {
		info := fmt.Sprintf("%s · %.0f×%.0f", dev.name, w, h)
		if zoom < 1 {
			info += fmt.Sprintf(" · %.0f%%", zoom*100)
		}
		ui.Text(info).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		// 边框画在外面一层：画在网页视图上会占掉里面的宽度，页面就比机型窄两三个像素
		// TODO(mygo 1.0): .Background(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(s.NoShrink(true), s.Padding(hairline), s.Background(colors(t).line)).Children(func() {
			// TODO(mygo 1.0): .Width(vw) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .Height(vh) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Key("web-device-inner").Style(s.Width(vw), s.Height(vh)).Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if wd.view != nil {
					ui.WebView(wd.view).Key("web:"+d.path).Style(s.Width(s.Fill), s.Height(s.Fill))
				}
				if wd.dev.picking && wd.failed == "" && !wd.crashed {
					a.webInspectOverlay(wd)
				}
			})
		})
	})
}

// currentWebDoc 是选中的工作区当前显示的网页标签，没有时为 nil。View 菜单的网页命令作用于它。
func (a *app) currentWebDoc() *webDoc {
	w := a.workspace(a.selected)
	if w == nil || !a.filesActive(w) {
		return nil
	}
	v := a.files[w.ID]
	if v == nil || v.cur == nil || v.cur.web == nil || v.cur.web.view == nil || v.cur.web.view.IsDestroyed() {
		return nil
	}
	return v.cur.web
}

// currentHTMLPage 是选中的工作区当前显示的网页预览，没有时为 nil。
func (a *app) currentHTMLPage() *htmlPage {
	w := a.workspace(a.selected)
	if w == nil || !a.filesActive(w) {
		return nil
	}
	v := a.files[w.ID]
	if v == nil || v.cur == nil || !v.cur.htmlPreview() || v.cur.page == nil || v.cur.page.view == nil || v.cur.page.view.IsDestroyed() {
		return nil
	}
	return v.cur.page
}

// blurWebView 在测试里可替换，用于观测可见原生 WebView 是否按预期失焦。
var blurWebView = func(wv *mygo.WebView) {
	if wv != nil && !wv.IsDestroyed() {
		wv.Blur()
	}
}

// blurVisibleWebView 在焦点离开可见网页标签或本地 HTML 预览时，主动失焦当前工作区其余所有原生 WebView
// （含远端 HTML 重载中的 pending 视图），避免分栏下仍可见的页面继续吞掉键盘输入。
func (a *app) blurVisibleWebView(w *workspace, nextKey string) {
	sw := a.workspace(a.selected)
	if sw == nil {
		return
	}
	v := a.files[sw.ID]
	if v == nil {
		return
	}
	var keep *fileDoc
	if w != nil && w.ID == sw.ID && nextKey != "" {
		keep = a.docByKey(w, nextKey)
	}
	for _, d := range v.docs {
		if d == keep {
			continue
		}
		if d.web != nil && d.web.view != nil {
			blurWebView(d.web.view)
		}
		if d.page != nil {
			if d.page.view != nil {
				blurWebView(d.page.view)
			}
			if d.page.pending != nil {
				blurWebView(d.page.pending)
			}
		}
	}
}

// menuWeb 是 View 菜单的网页命令：当前不是网页标签、网页预览时什么也不做。
func (a *app) menuWeb(action string) {
	if owner := a.windowOwner(); owner != nil && owner.webModalOpen {
		return
	}
	wd := a.currentWebDoc()
	if wd == nil {
		// 网页预览只有重新载入
		if pg := a.currentHTMLPage(); pg != nil {
			switch action {
			case "reload":
				pg.view.Page().Reload()
			case "hardReload":
				pg.view.Page().ReloadIgnoringCache()
			}
		}
		return
	}
	switch action {
	case "reload":
		a.reloadWeb(wd)
	case "hardReload":
		if wd.url == "" {
			return
		}
		if wd.firstURL != "" || wd.failed != "" || wd.crashed {
			a.reloadWeb(wd)
			return
		}
		wd.view.Page().ReloadIgnoringCache()
	case "mobile":
		a.toggleWebDevice(wd)
	case "devtools":
		a.toggleWebDevTools(wd)
	case "find":
		a.openWebFind(wd)
	case "inspect":
		a.toggleWebInspect(wd)
	}
}

// deviceView 是缩放 z 时网页视图的整像素宽高，和设给页面的缩放：视图宽度要取整，
// 缩放跟着改成"整数宽度 ÷ 机型宽度"，页面的 CSS 宽度才正好是机型的宽度，不多不少 1 像素。
func deviceView(w, h float32, z float64) (vw, vh float32, zoom float64) {
	vw = float32(math.Round(float64(w) * z))
	zoom = float64(vw) / float64(w)
	vh = float32(math.Round(float64(h) * zoom))
	return vw, vh, zoom
}
