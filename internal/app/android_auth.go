package app

import (
	"cmp"
	"context"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/rpc"
)

type androidAuthDecision uint8

const (
	androidAuthDeny androidAuthDecision = iota
	androidAuthAllowOnce
	androidAuthAllowSession
)

type androidAuthPrompt struct {
	id           uint64
	workspace    string
	terminal     string
	terminalName string
	deviceID     string
	deviceName   string
	summary      string
	decision     chan androidAuthDecision
}

var androidAuthSeq atomic.Uint64

// requestAndroidControl 在窗口底部弹出轻授权条，等待用户选择“允许本次 / 本会话允许 / 拒绝”。
func (a *app) requestAndroidControl(ctx context.Context, wsID, termID, deviceID, summary string) (androidAuthDecision, error) {
	prompt := &androidAuthPrompt{
		id:        androidAuthSeq.Add(1),
		workspace: wsID,
		terminal:  termID,
		deviceID:  deviceID,
		summary:   summary,
		decision:  make(chan androidAuthDecision, 1),
	}
	var busy bool
	err := a.onMain(ctx, func() {
		owner := a.windowOwner()
		if owner.androidAuth != nil {
			busy = true
			return
		}
		m := appL()
		if _, t := owner.findTerminal(termID); t != nil {
			prompt.terminalName = androidTerminalName(m, *t)
		} else {
			prompt.terminalName = m.AndroidMirrorTitle()
		}
		if dev, ok := owner.findTrackedAndroidDevice(deviceID); ok {
			prompt.deviceName = cmp.Or(dev.Name, dev.ID)
		} else if s := owner.findAndroidStreamByDevice(deviceID); s != nil {
			prompt.deviceName = cmp.Or(s.deviceName, s.deviceID)
		}
		if prompt.deviceName == "" {
			prompt.deviceName = cmp.Or(deviceID, m.AndroidMirrorTitle())
		}
		owner.androidAuth = prompt
		if owner.win != nil {
			owner.win.Invalidate()
		}
	})
	if err != nil {
		return androidAuthDeny, err
	}
	if busy {
		return androidAuthDeny, rpc.Errorf(rpc.CodeConflict, "another Android control request is awaiting approval")
	}
	defer func() {
		cleanCtx, cancelClean := context.WithTimeout(a.windowOwner().windowContext(), time.Second)
		defer cancelClean()
		_ = a.onMain(cleanCtx, func() {
			owner := a.windowOwner()
			if owner.androidAuth != nil && owner.androidAuth.id == prompt.id {
				owner.androidAuth = nil
				if owner.win != nil {
					owner.win.Invalidate()
				}
			}
		})
	}()

	select {
	case d := <-prompt.decision:
		return d, nil
	case <-ctx.Done():
		return androidAuthDeny, ctx.Err()
	}
}

func (a *app) resolveAndroidAuth(d androidAuthDecision) {
	owner := a.windowOwner()
	p := owner.androidAuth
	if p == nil {
		return
	}
	owner.androidAuth = nil
	select {
	case p.decision <- d:
	default:
	}
	if owner.win != nil {
		owner.win.Invalidate()
	}
}

func (a *app) androidAuthBanner(c *ui.Context) {
	owner := a.windowOwner()
	p := owner.androidAuth
	if p == nil {
		return
	}
	t := c.Theme()
	pal := colors(t)
	m := L(c)
	ui.Row(c.Key("android-auth-wrap")).Absolute().Left(0).Right(0).Bottom(footHeight + pageGap).Justify(ui.Center).Children(func() {
		card := ui.Row(c.Key("android-auth-card")).AlignItems(ui.Center).Gap(pageGap).Padding(cardPad/2, cardPad).
			Background(pal.raised).Radius(rCard).BorderWidth(hairline).BorderColor(pal.line)
		elevFloat(c, card)
		card.Children(func() {
			ui.Icon(c, iconPhone).FontSize(fsBody).TextColor(t.Accent).Shrink(0)
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, m.AndroidAuthTitle(p.terminalName, p.deviceName)).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
				if p.summary != "" {
					ui.Text(c, p.summary).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
				}
			})
			ui.Row(c).Gap(6).AlignItems(ui.Center).Shrink(0).Children(func() {
				if textButton(c.Key("android-auth-deny"), m.AndroidAuthDeny()).Clicked() {
					owner.resolveAndroidAuth(androidAuthDeny)
				}
				if textButton(c.Key("android-auth-once"), m.AndroidAuthAllowOnce()).Clicked() {
					owner.resolveAndroidAuth(androidAuthAllowOnce)
				}
				if accentButton(c.Key("android-auth-session"), m.AndroidAuthAllowSession()).Clicked() {
					owner.resolveAndroidAuth(androidAuthAllowSession)
				}
			})
		})
	})
}
