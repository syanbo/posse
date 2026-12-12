package app

import (
	"context"
	"errors"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/locales"
)

// relayView 是手机页「外网中转」一栏：手机不在同一个 Wi-Fi 时经中转连回这台电脑。
// 界面不显示中转地址，只显示能不能用；地址和密钥都在邀请码里。
type relayView struct {
	st       relayStatus
	loaded   bool
	loading  bool
	loadedAt time.Time
	old      bool   // 常驻进程不认 relay.status（旧版）：不显示中转卡片，也不再问
	busy     bool   // 正在使用邀请码或生成邀请码
	code     string // 正在粘贴的邀请码
	err      string
	name     string // 管理员正在输入的被邀请人名字
	invite   string // 刚生成的邀请码
}

type relayStatus struct {
	Configured bool   `json:"configured"`
	Admin      bool   `json:"admin"`
	Name       string `json:"name"`
	State      string `json:"state"`
}

// relayPoll 是手机页开着时重新检查中转的间隔。
const relayPoll = 30 * time.Second

// relayRetry 是手机页刚打开时问中转状态失败后多久再问。
const relayRetry = 5 * time.Second

func (a *app) loadRelay() {
	r := &a.mobile.relay
	if r.loading || a.c == nil {
		return
	}
	r.loading = true
	go func() {
		var st relayStatus
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := a.c.Call(ctx, "relay.status", nil, &st)
		a.update(func() {
			r := &a.mobile.relay
			r.loading, r.loadedAt = false, time.Now()
			if err != nil {
				// 只有常驻进程不认这个方法才当旧版；一时取不到（常驻进程正在交接、超时）的过一会儿再问
				var re *rpc.Error
				r.old = errors.As(err, &re) && re.Code == rpc.CodeUnknown
				return
			}
			r.st, r.loaded = st, true
		})
	}()
}

func (a *app) pollRelay() {
	c := ui.Current()
	r := &a.mobile.relay
	if r.loading || r.busy {
		return
	}
	if wait := relayPoll - time.Since(r.loadedAt); wait > 0 {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(wait)
		return
	}
	a.loadRelay()
}

// useRelayCode 用邀请码（或服务器给的管理员码），出错显示在这一栏里。
func (a *app) useRelayCode(m locales.Messages, code string) {
	r := &a.mobile.relay
	if code == "" || r.busy {
		return
	}
	r.busy, r.err = true, ""
	go func() {
		var st relayStatus
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := a.c.Call(ctx, "relay.set", map[string]any{"code": code}, &st)
		a.update(func() {
			r := &a.mobile.relay
			r.busy = false
			if err != nil {
				r.err = relayErrText(m, err)
				return
			}
			r.st, r.loaded, r.loadedAt, r.code = st, true, time.Now(), ""
		})
	}()
}

func (a *app) removeRelay(m locales.Messages) {
	body := m.RelayRemoveBody()
	if a.mobile.relay.st.Admin {
		body = m.RelayRemoveBodyAdmin()
	}
	a.settingsConfirm(m.RelayRemoveConfirm(), body, m.CommonRemove(), func() {
		go func() {
			var st relayStatus
			if a.call("relay.clear", nil, &st, 10*time.Second) != nil {
				return
			}
			a.update(func() {
				r := &a.mobile.relay
				r.st, r.loadedAt, r.invite, r.err = st, time.Now(), "", ""
			})
		}()
	})
}

func (a *app) makeInvite(m locales.Messages, name string) {
	r := &a.mobile.relay
	if name == "" || r.busy {
		return
	}
	r.busy, r.err, r.invite = true, "", ""
	go func() {
		var out struct {
			Code string `json:"code"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := a.c.Call(ctx, "relay.invite", map[string]any{"name": name}, &out)
		a.update(func() {
			r := &a.mobile.relay
			r.busy = false
			if err != nil {
				r.err = relayErrText(m, err)
				return
			}
			r.invite, r.name = out.Code, ""
		})
	}()
}

// relayStates 是每种状态的标题后缀和说明。
var relayStates = map[string]struct{ label, note func(locales.Messages) string }{
	"ready":       {locales.Messages.RelayReady, locales.Messages.RelayReadyNote},
	"denied":      {locales.Messages.RelayDenied, locales.Messages.RelayDeniedNote},
	"revoked":     {locales.Messages.RelayRevoked, locales.Messages.RelayRevokedNote},
	"clock":       {locales.Messages.RelayClock, locales.Messages.RelayClockNote},
	"unreachable": {locales.Messages.RelayUnreachable, locales.Messages.RelayUnreachableNote},
}

// mobileRelayCard 是「外网中转」：没配时贴邀请码，配了显示能不能用；管理员还能给别人生成邀请码。
// 常驻进程是旧版、问不到状态时不显示。
func (a *app) mobileRelayCard() {
	c := ui.Current()
	r := &a.mobile.relay
	if !r.loaded {
		if !r.old && !r.loading {
			if wait := relayRetry - time.Since(r.loadedAt); wait > 0 {
				// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
				c.After(wait)
			} else {
				a.loadRelay()
			}
		}
		return
	}
	a.pollRelay()

	st := r.st
	state, known := relayStates[st.State]
	card().Style(s.Padding(20)).Children(func() {
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				title := L().RelayTitle()
				if st.Configured && known {
					title = L().RelayTitleState(state.label(L()))
				}
				cardTitle(title)
				ui.Spacer()
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if st.Configured && pressable(textButton(L().CommonRemove())).Tooltip(L().RelayRemoveTip()).Clicked() {
					a.removeRelay(L())
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if !st.Configured {
				ui.Text(L().RelayNote()).
					Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Box().Style(s.Grow(1), s.Shrink(1)).Children(func() {
						fieldInput(&r.code, L().RelayCodePlaceholder()).OnSubmit(func() {
							a.useRelayCode(L(), r.code)
						})
					})
					pressable(textButton(L().MobileUse())).OnClick(func() {
						a.useRelayCode(L(), r.code)
					})
				})
			} else if known {
				ui.Text(state.note(L())).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if r.err != "" {
				ui.Text(r.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.LineHeight(1.45))
			}
			if st.Admin {
				a.relayInviteRow()
			}
		})
	})
}

// relayInviteRow 是管理员给别人生成邀请码：填名字（在服务器上停用某个人时用），生成后复制发给对方。
func (a *app) relayInviteRow() {
	c := ui.Current()
	r := &a.mobile.relay
	hline()
	ui.Column().Style(s.Gap(6)).Children(func() {
		ui.Text(L().RelayInviteTitle()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Shrink(1)).Children(func() {
				fieldInput(&r.name, L().RelayInviteNamePlaceholder()).OnSubmit(func() {
					a.makeInvite(L(), r.name)
				})
			})
			pressable(textButton(L().RelayInviteCreate())).OnClick(func() {
				a.makeInvite(L(), r.name)
			})
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if r.invite != "" {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(r.invite).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Grow(1), s.Shrink(1))
				pressable(textButton(L().CommonCopy())).OnClick(func() {
					c.WriteClipboard(r.invite)
				})
			})
		}
		ui.Text(L().RelayInviteNote()).
			Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45))
	})
}

// relayErrText 是显示在这一栏里的报错：常驻进程的报错只取说明，不带错误码。
func relayErrText(m locales.Messages, err error) string {
	var re *rpc.Error
	switch {
	case errors.As(err, &re) && re.Code == rpc.CodeUnknown:
		return m.RelayOldDaemon()
	case errors.As(err, &re):
		return errtext.Message(re.Message)
	}
	return errtext.Text(err)
}
