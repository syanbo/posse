package app

import (
	"time"

	"posse/locales"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// awakeStatus 是常驻进程的防休眠状态（internal/daemon/awake.go）：档位 off、auto、display，
// 此刻是否托着不让睡，以及正在工作的 agent 数（不决定托不托住）。
type awakeStatus struct {
	Mode    string `json:"mode"`
	Active  bool   `json:"active"`
	Working int    `json:"working"`
}

// short 是底栏按钮上的字，item 是菜单项，seg 是设置页分段按钮上的字（菜单项太长放不下）。
var awakeModes = []struct {
	mode             string
	short, item, seg func(locales.Messages) string
}{
	{"off", locales.Messages.AwakeOff, locales.Messages.AwakeOff, locales.Messages.AwakeOff},
	{"auto", locales.Messages.AwakeRunningShort, locales.Messages.AwakeRunning, locales.Messages.AwakeRunning},
	{"display", locales.Messages.AwakeDisplayShort, locales.Messages.AwakeDisplayItem, locales.Messages.AwakeDisplay},
}

// awakeTip 是按钮的悬停说明。
func awakeTip(m locales.Messages, st *awakeStatus) string {
	switch {
	case st == nil:
		return m.AwakeRestartTip()
	case st.Mode == "off":
		return m.AwakeOffTip()
	case st.Mode == "display" && st.Active:
		return m.AwakeDisplayActiveTip()
	case st.Mode == "display":
		return m.AwakeDisplayTip()
	case st.Active:
		return m.AwakeActiveTip()
	}
	return m.AwakeRunningTip()
}

func (a *app) targetPlatform() string {
	if a.host != nil {
		if c := a.host.snapshot().Client; c != nil && c.Platform != "" {
			return c.Platform
		}
	}
	if a.platform != "" {
		return a.platform
	}
	if a.c != nil {
		return a.c.Platform
	}
	return ""
}

// awakeButton 在主区域状态栏最右边：咖啡杯图标加档位，托着不让睡时图标是强调色。点开选档位。
// Linux 等非 macOS 远端不支持 caffeinate 防休眠，直接隐藏。
func (a *app) awakeButton() {
	c := ui.Current()
	if p := a.targetPlatform(); p != "" && p != "darwin" {
		return
	}
	t := c.Theme()
	st := a.daemon.Awake
	short := L().AwakeUnavailable()
	if st != nil {
		for _, m := range awakeModes {
			if m.mode == st.Mode {
				short = m.short(L())
			}
		}
	}
	tip := awakeTip(L(), st)
	b := ui.Row().Key("awake").Style(s.Height(sz(24)), s.Padding(0, chipPad), s.Gap(6), s.Radius(rRow), s.Align(s.Center)).
		Role(ui.RoleButton).Label(L().AwakeStatus(short)).Tooltip(tip)
	bg := s.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() && st != nil {
		bg = colors(t).wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	iconColor, textColor := s.Palette.TextMuted, s.Palette.TextMuted
	if st != nil && st.Active {
		iconColor = s.Palette.Accent
	}
	if st == nil {
		iconColor, textColor = colors(t).faint, colors(t).faint
	}
	b.Children(func() {
		ui.Icon(iconCoffee).Style(s.FontSize(fsBody), s.TextColor(iconColor), s.NoShrink(true))
		ui.Text(short).Style(s.FontSize(fsSmall), s.TextColor(textColor))
	})
	if st == nil || !a.request().canWrite() {
		return
	}
	menuButton(b, func(m *popMenu) {
		for _, o := range awakeModes {
			if m.Item(o.item(L())).Checked(o.mode == st.Mode).Chosen() {
				a.setAwake(o.mode)
			}
		}
		if !a.remoteHost() && a.windowOwner().ssIsDarwin() {
			m.Separator()
			if m.Item(L().ScreenSaverStart()).Icon(iconLock).Keys(a.windowOwner().keyText("screenSaver")).Chosen() {
				a.windowOwner().startScreenSaver()
			}
		}
	})
}

func (a *app) setAwake(mode string) {
	r := a.request()
	if !r.canWrite() {
		return
	}
	go func() {
		if r.call("awake.set", map[string]any{"mode": mode}, nil, 5*time.Second) == nil {
			r.refresh()
		}
	}()
}
