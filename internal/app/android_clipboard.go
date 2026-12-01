package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"posse/internal/androidassets"
	"posse/internal/androiddevice"
	"posse/internal/androidmirror"
	"posse/internal/errtext"
	"posse/locales"
)

type androidClipMode uint8

const (
	clipOff androidClipMode = iota
	clipBoth
	clipToAndroid
	clipToMac
)

func (m androidClipMode) sends() bool    { return m == clipBoth || m == clipToAndroid }
func (m androidClipMode) receives() bool { return m == clipBoth || m == clipToMac }

type androidClipboardSync struct {
	mode     androidClipMode
	serial   uint64
	cancel   context.CancelFunc
	ctx      context.Context
	revision int64
	checked  time.Time
	sending  bool
	echo     [32]byte
}

func (cs *androidClipboardSync) stop() {
	if cs.cancel != nil {
		cs.cancel()
	}
	*cs = androidClipboardSync{serial: cs.serial + 1}
}

var errAndroidClipboardImageSize = errors.New("Android clipboard images must be 20 MiB or smaller")

func (a *app) androidClipboardModes(m *popMenu, s *androidMirrorStream, l locales.Messages, enabled bool) {
	for _, opt := range []struct {
		mode  androidClipMode
		label string
	}{
		{clipBoth, l.AndroidClipBoth()}, {clipToAndroid, l.AndroidClipToAndroid()}, {clipToMac, l.AndroidClipToMac()}, {clipOff, l.AndroidClipOff()},
	} {
		if m.Item(opt.label).Checked(s.clipSync.mode == opt.mode).Disabled(!enabled).Chosen() {
			a.setAndroidClipboardMode(s, opt.mode)
		}
	}
	m.Separator()
}

func (a *app) setAndroidClipboardMode(s *androidMirrorStream, mode androidClipMode) {
	if !a.canUseDeviceTools(s) || s.clipSync.mode == mode {
		return
	}
	cs := &s.clipSync
	cs.stop()
	if mode == clipOff {
		return
	}
	adb, server, err := androidassets.Paths()
	if err != nil {
		a.err = errtext.Text(err)
		return
	}
	ctx, cancel := context.WithCancel(a.windowContext())
	cs.mode, cs.ctx, cs.cancel = mode, ctx, cancel
	if mode.sends() {
		cs.revision = androidMacClipboardRevision()
	}
	go func() {
		select {
		case <-s.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	if !mode.receives() {
		return
	}
	serial, id := cs.serial, s.deviceID
	go func() {
		monitor, err := (androidmirror.Client{ADBPath: adb, ServerPath: server}).OpenClipboardMonitor(ctx, id)
		if err == nil {
			defer monitor.Close()
			for ctx.Err() == nil {
				var text string
				text, err = monitor.NextClipboardText()
				if err != nil {
					break
				}
				// 串行等候界面消费，不在繁忙的窗口消息队列积压剪贴板历史。
				ack := make(chan struct{})
				a.updateAndroid(s, func() {
					defer close(ack)
					if serial == cs.serial && a.canUseDeviceTools(s) && ctx.Err() == nil {
						a.acceptAndroidClipboard(cs, text)
					}
				})
				select {
				case <-ctx.Done():
					return
				case <-ack:
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			a.updateAndroid(s, func() {
				if serial == cs.serial {
					cs.stop()
					a.err = errtext.Text(err)
				}
			})
		}
	}()
}

func (cs *androidClipboardSync) noteSentText(text string) {
	if cs.mode.receives() {
		cs.echo = sha256.Sum256([]byte(text))
	}
}

func (cs *androidClipboardSync) clearSentText(text string) {
	if cs.echo == sha256.Sum256([]byte(text)) {
		cs.echo = [32]byte{}
	}
}

func (cs *androidClipboardSync) noteLocalWrite() {
	if cs.mode.sends() {
		cs.revision = androidMacClipboardRevision()
	}
}

func (a *app) acceptAndroidClipboard(cs *androidClipboardSync, text string) {
	if cs.echo == sha256.Sum256([]byte(text)) {
		cs.echo = [32]byte{}
		return
	}
	if cs.mode.sends() && cs.revision != androidMacClipboardRevision() {
		return
	}
	if err := mygo.Clipboard.Write(transfer.TextData(text)); err != nil {
		a.err = errtext.Text(err)
		return
	}
	if cs.mode.sends() {
		cs.revision = androidMacClipboardRevision()
	}
}

func (a *app) syncAndroidClipboard(c *ui.Context, s *androidMirrorStream) {
	cs := &s.clipSync
	if cs.mode == clipOff {
		return
	}
	if !a.canUseDeviceTools(s) || cs.ctx.Err() != nil {
		cs.stop()
		return
	}
	if !cs.mode.sends() {
		return
	}
	const poll = 400 * time.Millisecond
	c.After(poll)
	if cs.sending || c.Now().Sub(cs.checked) < poll {
		return
	}
	cs.checked = c.Now()
	rev := androidMacClipboardRevision()
	if cs.revision == rev {
		return
	}
	cs.revision = rev
	dev := s.deviceSession.Load()
	if dev == nil {
		return
	}
	formats := mygo.Clipboard.Formats()
	var text string
	var png []byte
	var err error
	if slices.ContainsFunc(formats, func(f transfer.Format) bool { return strings.HasPrefix(string(f), "image/") }) {
		png, err = androidMacClipboardImage()
		if len(png) == 0 && err == nil {
			err = errors.New("cannot convert the Mac clipboard image to PNG")
		}
		if err != nil {
			a.err = errtext.Text(err)
			return
		}
	}
	if len(png) == 0 && slices.Contains(formats, transfer.Text) {
		text = mygo.Clipboard.ReadText()
	}
	if (text == "" && len(png) == 0) || androidMacClipboardRevision() != rev {
		return
	}
	if text != "" {
		cs.echo = sha256.Sum256([]byte(text))
	} else {
		cs.echo = [32]byte{}
	}
	cs.sending = true
	serial, ctx, id := cs.serial, cs.ctx, s.deviceID
	go func() {
		var err error
		if ctx.Err() != nil {
			return
		}
		if len(png) > 0 {
			var adb string
			adb, _, err = androidassets.Paths()
			if err == nil {
				d := androiddevice.Device{Bridge: androidmirror.Client{ADBPath: adb}, Serial: id}
				err = d.SetClipboardImage(ctx, png)
			}
		} else {
			err = dev.SetClipboard(ctx, text)
		}
		a.updateAndroid(s, func() {
			if serial == cs.serial && a.canUseDeviceTools(s) {
				cs.sending = false
				if err != nil {
					cs.echo = [32]byte{}
					a.err = errtext.Text(err)
				}
			}
		})
	}()
}
