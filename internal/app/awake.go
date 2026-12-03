package app

import (
	"time"

	"posse/locales"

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
func (a *app) awakeButton(c *ui.Context) {
	if p := a.targetPlatform(); p != "" && p != "darwin" {
		return
	}
	t := c.Theme()
	st := a.daemon.Awake
	short := L(c).AwakeUnavailable()
	if st != nil {
		for _, m := range awakeModes {
			if m.mode == st.Mode {
				short = m.short(L(c))
			}
		}
	}
	tip := awakeTip(L(c), st)
	b := ui.Row(c.Key("awake")).Height(sz(24)).Padding(0, chipPad).Gap(6).Radius(rRow).AlignItems(ui.Center).
		Role(ui.RoleButton).Label(L(c).AwakeStatus(short)).Tooltip(tip)
	bg := ui.Transparent
	if b.Hovered() && st != nil {
		bg = colors(t).wash
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	iconColor, textColor := t.TextMuted, t.TextMuted
	if st != nil && st.Active {
		iconColor = t.Accent
	}
	if st == nil {
		iconColor, textColor = colors(t).faint, colors(t).faint
	}
	b.Children(func() {
		ui.Icon(c, iconCoffee).FontSize(fsBody).TextColor(iconColor).Shrink(0)
		ui.Text(c, short).FontSize(fsSmall).TextColor(textColor)
	})
	if st == nil || !a.request().canWrite() {
		return
	}
	menuButton(c, b, func(m *popMenu) {
		for _, o := range awakeModes {
			if m.Item(o.item(L(c))).Checked(o.mode == st.Mode).Chosen() {
				a.setAwake(o.mode)
			}
		}
		if !a.remoteHost() && a.windowOwner().ssIsDarwin() {
			m.Separator()
			if m.Item(L(c).ScreenSaverStart()).Icon(iconLock).Keys(a.windowOwner().keyText("screenSaver")).Chosen() {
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
