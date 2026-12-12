package app

import (
	"context"
	"image"
	"image/color"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"rsc.io/qr"

	"posse/internal/errtext"
	"posse/internal/mobile"
	"posse/locales"
)

// mobileBoardID 保留为历史 ui.json 清理与兼容 ID；手机页已迁入独立设置窗口（settingsRouteMobile）。
const mobileBoardID = "mobile"

// mobileView 是设置窗口里的「手机」页与底栏在线浮窗状态。
type mobileView struct {
	shown         bool
	statusPopOpen bool
	url           string
	code          string
	endpoint      string
	qr            *ui.Bitmap
	devices       []mobileDevice
	// othersOpen 展开没报过身份的配对，不记进 ui.json
	othersOpen         bool
	loading            bool
	pairRefreshPending bool      // 内置 Tailscale 状态变化时若正在取码，等本轮结束后补刷一次
	pairRefreshNotify  bool      // 补刷是否需要把错误显露给用户（如选中的内置地址失效回退自动时）
	seq                int       // 每次取码加一，只认最后一次的结果
	loadedAt           time.Time // 上次取码完成的时间，到点了再取一次
	err                string
	errAddr            string   // err 是用哪个地址取码时出的错
	custom             string   // 正在输入的自定义地址
	locals             []string // 本机检测到的 Tailscale、局域网地址，取码时顺便刷新
	relay              relayView
	tailscale          tailscaleView
}

// mobilePoll 是手机页开着时重取配对码和设备列表的间隔：手机扫码连上后旧码就作废了，
// 要换上新码，列表里也要出现这台手机。
const mobilePoll = 3 * time.Second

type mobileDevice struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Phone    string    `json:"phone"`
	PairedAt time.Time `json:"pairedAt"`
	LastSeen time.Time `json:"lastSeen"`
	Links    int       `json:"links"`
	Online   bool      `json:"online"`
}

func (a *app) openMobile() {
	a.openSettingsRoute(settingsRouteMobile)
}

// setMobileVisible 每次进入这一页都重新取配对码和设备列表，之前的码可能已经被手机用掉。
// 离开时放掉二维码位图；再进来先用上次的内容重画，新的取回来再换。
func (a *app) setMobileVisible(on bool) {
	m := &a.mobile
	if m.shown == on {
		return
	}
	m.shown = on
	if !on {
		m.qr = nil
		return
	}
	if m.url != "" && m.qr == nil {
		if img, err := qrImage(m.url); err == nil {
			m.qr = ui.NewBitmap(img)
		}
	}
	a.startMobile(false, a.state.MobileAddress, a.state.MobileAddressBuiltIn, false)
	a.loadTailscale()
	a.loadRelay()
}

// startMobile 在界面线程里发起一次取码。builtIn 表示 addr 来自内置 Tailscale 节点，
// poll 是手机页的定时刷新：出错不显示，也不改选中的地址。
func (a *app) startMobile(rotate bool, addr string, builtIn bool, poll bool) {
	if a.c == nil {
		return
	}
	m := &a.mobile
	m.seq++
	m.loading = true
	if !poll {
		m.err = ""
	}
	go a.loadMobile(m.seq, rotate, addr, builtIn, poll)
}

// pollMobile 在手机页开着、没有正在取码时，每隔 mobilePoll 取一次。
func (a *app) pollMobile() {
	c := ui.Current()
	m := &a.mobile
	if m.loading || a.c == nil {
		return
	}
	if wait := mobilePoll - time.Since(m.loadedAt); wait > 0 {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(wait)
		return
	}
	a.startMobile(false, a.state.MobileAddress, a.state.MobileAddressBuiltIn, true)
}

// loadMobile 按 addr 取配对码并画成二维码；rotate 时换一个新码，旧码作废。
// 成功后 addr 才成为选中的地址，自定义的记进 ui.json：填错的地址不留下。
func (a *app) loadMobile(seq int, rotate bool, addr string, builtIn bool, poll bool) {
	var info struct {
		URL      string   `json:"url"`
		Code     string   `json:"code"`
		Endpoint string   `json:"endpoint"`
		Locals   []string `json:"locals"`
	}
	var devices []mobileDevice
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// 出错显示在这一页上，不走错误条
	err := a.c.Call(ctx, "mobile.pair", map[string]any{"rotate": rotate, "address": addr}, &info)
	if err == nil {
		err = a.c.Call(ctx, "mobile.devices", nil, &devices)
	}
	var img *image.RGBA
	if err == nil {
		img, err = qrImage(info.URL)
	}
	locals := info.Locals
	if len(locals) == 0 {
		locals = mobile.LocalEndpoints()
	}
	a.update(func() {
		m := &a.mobile
		if seq != m.seq {
			return
		}
		m.locals = locals
		m.loading, m.loadedAt = false, time.Now()
		// 若本次请求使用的是内置 Tailscale 地址，且回包时内置状态已确认变更、下线或降级为旧版常驻进程，
		// 不得把失效旧 IP 写回配置或展示过期二维码，清空旧码后立即按最新地址补刷。
		if builtIn && addr != "" && (m.tailscale.loaded || m.tailscale.old) && m.tailscale.runningIP() != addr {
			m.url, m.code, m.endpoint, m.qr = "", "", "", nil
			m.pairRefreshPending = true
			m.pairRefreshNotify = true
			a.flushPendingPairRefresh()
			return
		}
		if err != nil {
			if !poll {
				m.err, m.errAddr = errtext.Text(err), addr
			}
			a.flushPendingPairRefresh()
			return
		}
		if m.url != info.URL || m.qr == nil {
			m.qr = nil
			if m.shown {
				m.qr = ui.NewBitmap(img)
			}
		}
		m.url, m.code, m.endpoint, m.devices = info.URL, info.Code, info.Endpoint, devices
		if poll {
			// 定时刷新用的是选中的地址：之前用它出的错（比如断网）这时已经好了，填错的自定义地址的报错还留着
			if m.errAddr == addr {
				m.err = ""
			}
			a.flushPendingPairRefresh()
			return
		}
		m.err = ""
		if addr == m.custom {
			m.custom = ""
		}
		a.setMobileAddress(addr, builtIn)
		a.flushPendingPairRefresh()
	})
}

func (a *app) requestMobilePairRefresh(notify bool) {
	m := &a.mobile
	if !m.shown || a.c == nil {
		return
	}
	if m.loading {
		m.pairRefreshPending = true
		if notify {
			m.pairRefreshNotify = true
		}
		return
	}
	a.startMobile(false, a.state.MobileAddress, a.state.MobileAddressBuiltIn, !notify)
}

func (a *app) flushPendingPairRefresh() {
	m := &a.mobile
	if !m.pairRefreshPending {
		return
	}
	notify := m.pairRefreshNotify
	m.pairRefreshPending = false
	m.pairRefreshNotify = false
	if m.shown && !m.loading && a.c != nil {
		a.startMobile(false, a.state.MobileAddress, a.state.MobileAddressBuiltIn, !notify)
	}
}

func (a *app) setMobileAddress(addr string, builtIn bool) {
	st := &a.state
	builtIn = builtIn && addr != ""
	if addr == st.MobileAddress && builtIn == st.MobileAddressBuiltIn &&
		(addr == "" || builtIn || slices.Contains(st.MobileAddresses, addr) || slices.Contains(a.mobile.locals, addr)) {
		return
	}
	st.MobileAddress = addr
	st.MobileAddressBuiltIn = builtIn
	// 检测到的本机地址和内置 Tailscale 地址每次都列在下拉里，不记进自定义的列表；
	// 手工输入的自定义地址（builtIn=false）照常保留，即使碰巧与内置 IP 相同也不混淆来源。
	if !builtIn && addr != "" && !slices.Contains(st.MobileAddresses, addr) && !slices.Contains(a.mobile.locals, addr) {
		st.MobileAddresses = append(st.MobileAddresses, addr)
	}
	a.saveState()
}

// useMobileAddress 换配对码里的地址。地址不对时报错，二维码和下拉都还是原来的。
func (a *app) useMobileAddress(addr string, builtIn bool) {
	a.startMobile(false, addr, builtIn, false)
}

func (a *app) removeMobileAddress(addr string) {
	st := &a.state
	st.MobileAddresses = slices.DeleteFunc(st.MobileAddresses, func(s string) bool { return s == addr })
	if st.MobileAddress == addr {
		st.MobileAddress = ""
		st.MobileAddressBuiltIn = false
		a.useMobileAddress("", false)
	}
	a.saveState()
}

// qrImage 把内容画成黑白二维码位图，四周留白；每个模块 8 像素，放大显示也清楚。
func qrImage(text string) (*image.RGBA, error) {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return nil, err
	}
	const scale, quiet = 8, 3
	n := (code.Size + 2*quiet) * scale
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	for y := range n {
		for x := range n {
			mx, my := x/scale-quiet, y/scale-quiet
			c := color.RGBA{255, 255, 255, 255}
			if mx >= 0 && my >= 0 && mx < code.Size && my < code.Size && code.Black(mx, my) {
				c = color.RGBA{0, 0, 0, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img, nil
}

func (a *app) removeDevice(m locales.Messages, d mobileDevice) {
	a.settingsConfirm(m.MobileRemoveConfirm(d.Name), m.MobileRemoveBody(), m.CommonRemove(), func() {
		go a.dropDevices([]mobileDevice{d})
	})
}

func (a *app) removeDevices(m locales.Messages, ds []mobileDevice) {
	a.settingsConfirm(m.MobileRemoveOthersConfirm(len(ds)), m.MobileRemoveOthersBody(), m.MobileRemoveAll(), func() {
		go a.dropDevices(ds)
	})
}

// dropDevices 在后台逐个移除，再重读列表。
func (a *app) dropDevices(ds []mobileDevice) {
	for _, d := range ds {
		if a.call("mobile.rm", map[string]any{"device": d.ID}, nil, 10*time.Second) != nil {
			break
		}
	}
	var devices []mobileDevice
	a.call("mobile.devices", nil, &devices, 10*time.Second)
	a.update(func() { a.mobile.devices = devices })
}

// mobileStatusChip 是底部状态栏里的手机按需状态入口：
// 平时无手机在线且无人看桌面时隐藏不占位；有手机在线时以绿点 + 文字呈现（不重复画手机图标，
// 避免与插件投屏设备图标混淆）；有人正在看桌面时升级为高亮提示。
func (a *app) mobileStatusChip() {
	c := ui.Current()
	online := a.daemon.MobileOnline
	viewer := a.daemon.DeskViewer
	if len(online) == 0 && viewer == "" {
		a.mobile.statusPopOpen = false
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L()
	dotColor := p.sage
	textColor := style.Palette.TextMuted
	var label, tip string
	switch {
	case viewer != "":
		dotColor = style.Palette.Accent
		textColor = style.Palette.Text
		label = m.MobileStatusDeskViewing(viewer)
		tip = m.MobileDeskViewing(viewer)
	case len(online) == 1:
		label = online[0]
		tip = m.MobileOnlineTip(online[0])
	default:
		label = m.MobileOnlineCount(len(online))
		tip = m.MobileOnlineTip(strings.Join(online, m.MobileListSeparator()))
	}

	b := ui.Row().Key("mobile-status-chip").Style(style.Height(sz(24)), style.Padding(0, chipPad), style.Gap(6), style.Radius(rRow), style.Align(style.Center), style.NoShrink(true)).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	bg := style.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if a.mobile.statusPopOpen || b.Hovered() {
		bg = p.wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover)).Children(func() {
		// TODO(mygo 1.0): .Background(dotColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(style.Width(7), style.Height(7), style.Radius(full(7)), style.Background(dotColor), style.NoShrink(true))
		txt := ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(textColor), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(hostChipNameMax()))
		if viewer == "" && len(online) > 1 {
			// TODO(mygo 1.0): .FontFeatures() is gone: s.Columns(…) or s.Rows(…) in the element's Style make it a grid
			txt.FontFeatures("tnum")
		}
	})
	// TODO(mygo 1.0): this handler changes a.mobile.statusPopOpen, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	b.OnClick(func() {
		a.mobile.statusPopOpen = !a.mobile.statusPopOpen
	})
	// TODO(mygo 1.0): ui.Popover takes a signal in 1.0, not a pointer: keep a.mobile.statusPopOpen in a *ui.Signal and pass it
	ui.Popover(b, &a.mobile.statusPopOpen, func() {
		a.mobileStatusPopover()
	})
}

func (a *app) mobileStatusPopover() {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	online := a.daemon.MobileOnline
	viewer := a.daemon.DeskViewer
	ui.Column().Style(style.Width(sz(260)), style.Gap(8), style.Padding(12)).Children(func() {
		titleText(m.MobileTitle(), fsTitle)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if viewer != "" {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Width(7), style.Height(7), style.Radius(full(7)), style.Background(style.Palette.Accent), style.NoShrink(true))
				ui.Text(m.MobileDeskViewing(viewer)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1))
				canStop := !a.remoteHost() || a.request().canWrite()
				if canStop {
					// TODO(mygo 1.0): this handler changes a.mobile.statusPopOpen, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(m.MobileDeskStop())).Tooltip(m.MobileDeskStopTip()).OnClick(func() {
						a.mobile.statusPopOpen = false
						if a.remoteHost() {
							r := a.request()
							go r.call("desk.stop", nil, nil, 10*time.Second)
						} else {
							go a.call("desk.stop", nil, nil, 10*time.Second)
						}
					})
				}
			})
			if len(online) > 0 {
				hline()
			}
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(online) > 0 {
			ui.Column().Style(style.Gap(6)).Children(func() {
				for i, name := range online {
					ui.Row().Key("mobile-online-"+strconv.Itoa(i)).Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						// TODO(mygo 1.0): .Background(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Box().Style(style.Width(7), style.Height(7), style.Radius(full(7)), style.Background(p.sage), style.NoShrink(true))
						ui.Text(name).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						ui.Text(m.MobileConnected()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					})
				}
			})
		}
		hline()
		manage := ui.Row().Key("mobile-pop-manage").Style(style.Padding(6, 6), style.Gap(6), style.Radius(rControl), style.Align(style.Center)).
			Role(ui.RoleButton).Label(m.MobileManageAction())
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if manage.Hovered() {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			manage.Background(p.wash)
		}
		manage.Children(func() {
			ui.Text(m.MobileManageAction()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.Grow(1))
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … }) (left as it is: the if has an init, an else, or leaves the function)
		if manage.Clicked() {
			a.mobile.statusPopOpen = false
			if a.remoteHost() {
				if h, ok := a.findSavedHost(a.viewID); ok {
					a.openHostDialogTab(h, hostTabMobile)
					return
				}
			}
			a.openMobile()
		}
	})
}

// settingsMobilePage 是独立设置窗口里的「手机」页，按设置页单栏卡片流排布：
// 看桌面授权/状态、配对新手机、内置 Tailscale、外网中转、已配对的手机。
func (a *app) settingsMobilePage() {
	a.pollMobile()
	a.mobileDeskCard()
	a.mobilePairCard()
	a.mobileTailscaleCard()
	a.mobileRelayCard()
	a.mobileDevices()
}

// deskPrivacy 是看桌面要的两项系统授权在系统设置里的页面。
// note 是还没授权时的说明。
var deskPrivacy = []struct {
	key  string
	note func(locales.Messages) string
	pane string
}{
	{"screen", locales.Messages.MobileNoScreenRecording, "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"},
	{"accessibility", locales.Messages.MobileNoAccessibility, "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"},
}

// mobileDeskCard 是手机看桌面的情况：谁在看（可以停掉），以及缺哪项系统授权。都没有时不显示。
func (a *app) mobileDeskCard() {
	c := ui.Current()
	viewer, missing := a.daemon.DeskViewer, a.daemon.DeskMissing
	if viewer == "" && len(missing) == 0 {
		return
	}
	t := c.Theme()
	card().Style(style.Padding(20)).Children(func() {
		ui.Column().Style(style.Gap(12)).Children(func() {
			cardTitle(L().MobileDeskTitle())
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if viewer != "" {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					// TODO(mygo 1.0): .Background(colors(t).sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(full(7)), style.Background(colors(t).sage))
					ui.Text(L().MobileDeskViewing(viewer)).Style(style.FontSize(fsBody), style.Grow(1))
					pressable(textButton(L().MobileDeskStop())).Tooltip(L().MobileDeskStopTip()).OnClick(func() {
						go a.call("desk.stop", nil, nil, 10*time.Second)
					})
				})
			}
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, p := range deskPrivacy {
				if !slices.Contains(missing, p.key) {
					continue
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(p.note(L())).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.Grow(1))
					pressable(textButton(L().MobileOpenSystemSettings())).Tooltip(L().MobileOpenSystemSettingsTip()).OnClick(func() {
						go exec.Command("open", p.pane).Run()
					})
				})
			}
		})
	})
}

// mobilePairCard 左边二维码，右边说明、按钮和地址。
func (a *app) mobilePairCard() {
	c := ui.Current()
	m := &a.mobile
	card().Style(style.Padding(20)).Children(func() {
		ui.Row().Style(style.Gap(24), style.Align(style.Start)).Children(func() {
			box := ui.Box().Style(style.Width(208), style.Height(208), style.NoShrink(true), style.Radius(rCard), style.Background(white), style.Align(style.Center), style.Justify(style.Center))
			box.Children(func() {
				// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				switch {
				case m.qr != nil:
					ui.Image(m.qr).Style(style.Width(196), style.Height(196))
				case m.loading:
					ui.Text(L().MobileGenerating()).Style(style.FontSize(fsSmall), style.TextColor(qrMuted)) // 二维码总是白底
				}
			})
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(12)).Children(func() {
				ui.Column().Style(style.Gap(4)).Children(func() {
					cardTitle(L().MobilePairTitle())
					ui.Text(L().MobilePairNote()).
						Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
				})
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if m.err != "" {
					ui.Text(m.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.LineHeight(1.45))
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if m.endpoint != "" {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						pressable(textButton(L().MobileCopyCode())).Tooltip(L().MobileCopyCodeTip()).OnClick(func() {
							c.WriteClipboard(m.code)
						})
						// TODO(mygo 1.0): this handler changes m.qr, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						pressable(textButton(L().MobileNewCode())).Tooltip(L().MobileNewCodeTip()).OnClick(func() {
							m.qr = nil
							a.startMobile(true, a.state.MobileAddress, a.state.MobileAddressBuiltIn, false)
						})
					})
				}
				hline()
				a.mobileAddressPicker()
			})
		})
	})
}

// mobileDevices 列出配对过的手机。Posse Mobile 报过身份的一台一行；没报过的（旧版 App，
// 或重新扫码后手机已经不用的码）收成一行"其他配对"，展开才逐个列出。
func (a *app) mobileDevices() {
	c := ui.Current()
	t := c.Theme()
	m := &a.mobile
	var phones, others []mobileDevice
	for _, d := range m.devices {
		if d.Phone != "" {
			phones = append(phones, d)
		} else {
			others = append(others, d)
		}
	}
	byRecent := func(x, y mobileDevice) int { return y.LastSeen.Compare(x.LastSeen) }
	slices.SortStableFunc(phones, byRecent)
	slices.SortStableFunc(others, byRecent)
	card().Style(style.Padding(20, 12, 12, 12), style.Gap(4)).Children(func() {
		ui.Row().Style(style.Padding(0, 8, 6, 8), style.Align(style.Center)).Children(func() {
			cardTitle(L().MobilePairedTitle()).Style(style.Grow(1))
			if len(phones) > 0 {
				// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(strconv.Itoa(len(phones))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(colors(t).faint))
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(m.devices) == 0 {
			ui.Text(L().MobileNoDevices()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.Padding(4, 8, 8, 8))
			return
		}
		for _, d := range phones {
			a.mobileDeviceRow(d)
		}
		if len(others) == 0 {
			return
		}
		if len(phones) > 0 {
			hline().Style(style.Margin(4, 6))
		}
		online := 0
		for _, d := range others {
			if d.Online {
				online++
			}
		}
		row := ui.Row().Style(style.Padding(8, 8), style.Gap(12), style.Radius(rControl), style.Align(style.Center))
		selectedBg(row, false)
		// TODO(mygo 1.0): this handler changes m.othersOpen, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		row.OnClick(func() {
			m.othersOpen = !m.othersOpen
		})
		row.Children(func() {
			tile(iconPhone, 32, colors(t).fill, style.Palette.TextMuted)
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(2)).Children(func() {
				ui.Text(L().MobileOthers(len(others))).Style(style.FontSize(fsBody))
				note := L().MobileOthersNote()
				if online > 0 {
					note = L().MobileOthersNoteOnline(online)
				}
				ui.Text(note).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			})
			label := L().MobileExpand()
			if m.othersOpen {
				label = L().MobileCollapse()
			}
			ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			pressable(textButton(L().MobileRemoveAll())).OnClick(func() {
				a.removeDevices(L(), others)
			})
		})
		if m.othersOpen {
			for _, d := range others {
				a.mobileDeviceRow(d)
			}
		}
	})
}

// mobileDeviceRow 是一台手机：名字，下面是配对时间和存了几个配对码；右边在线或上次连接、移除。
func (a *app) mobileDeviceRow(d mobileDevice) {
	c := ui.Current()
	t := c.Theme()
	row := ui.Row().Style(style.Padding(8, 8), style.Gap(12), style.Radius(rControl), style.Align(style.Center))
	selectedBg(row, false)
	row.Children(func() {
		fg := style.Palette.TextMuted
		if d.Online {
			fg = style.Palette.Accent
		}
		tile(iconPhone, 32, colors(t).fill, fg)
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(2)).Children(func() {
			ui.Text(d.Name).Style(style.FontSize(fsBody), style.SingleLine(true))
			date := L().AppDate(d.PairedAt.Local())
			sub := L().MobilePairedOn(date)
			if d.Links > 1 {
				sub = L().MobilePairedOnLinks(date, d.Links)
			}
			ui.Text(sub).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		})
		if d.Online {
			ui.Text(L().MobileConnected()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.NoShrink(true))
		} else {
			ui.Text(L().MobileLastSeen(agoInline(L(), d.LastSeen))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		}
		pressable(textButton(L().CommonRemove())).OnClick(func() {
			a.removeDevice(L(), d)
		})
	})
}

// mobileAddressPicker 选配对码里写的地址：自动，或自定义的主机、主机:端口、完整 URL
// （如隧道的 https://example.com/路径），手机要能连到它。
func (a *app) mobileAddressPicker() {
	m := &a.mobile
	st := &a.state
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Text(L().MobileAddressTitle()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			// 下拉：自动、检测到的 Tailscale 和局域网地址、用过的自定义地址；选了具体地址，配对码里只有它
			labels := []string{L().MobileAddressAuto()}
			addrs := []string{""}
			builtIns := []bool{false}
			for _, ip := range m.locals {
				label := L().MobileAddressLAN(ip)
				if mobile.IsTailscale(ip) {
					label = L().MobileAddressTailscale(ip)
				}
				labels, addrs, builtIns = append(labels, label), append(addrs, ip), append(builtIns, false)
			}
			if ip := m.tailscale.runningIP(); ip != "" && !slices.Contains(addrs, ip) {
				labels, addrs, builtIns = append(labels, L().MobileAddressTailscale(ip)), append(addrs, ip), append(builtIns, true)
			}
			for _, s := range st.MobileAddresses {
				if !slices.Contains(addrs, s) {
					labels, addrs, builtIns = append(labels, s), append(addrs, s), append(builtIns, false)
				}
			}
			if i := slices.Index(addrs, st.MobileAddress); i < 0 {
				labels, addrs, builtIns = append(labels, st.MobileAddress), append(addrs, st.MobileAddress), append(builtIns, st.MobileAddressBuiltIn)
			}
			cur := labels[slices.Index(addrs, st.MobileAddress)]
			sel := cur
			ui.Box().Style(style.Grow(1), style.Shrink(1)).Children(func() {
				// TODO(mygo 1.0): ui.Select takes a signal in 1.0, not a pointer: keep sel in a *ui.Signal and pass it
				// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if ui.Select(&sel, labels).Changed() && sel != cur {
					idx := slices.Index(labels, sel)
					a.useMobileAddress(addrs[idx], builtIns[idx])
				}
			})
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if slices.Contains(st.MobileAddresses, st.MobileAddress) && pressable(textButton(L().CommonRemove())).Tooltip(L().MobileAddressRemoveTip()).Clicked() {
				a.removeMobileAddress(st.MobileAddress)
			}
		})
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Grow(1), style.Shrink(1)).Children(func() {
				in := fieldInput(&m.custom, L().MobileAddressCustom())
				// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
				if in.Submitted() && m.custom != "" {
					a.useMobileAddress(m.custom, false)
				}
			})
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if pressable(textButton(L().MobileUse())).Clicked() && m.custom != "" {
				a.useMobileAddress(m.custom, false)
			}
		})
		ui.Text(L().MobileAddressNote()).
			Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
	})
}
