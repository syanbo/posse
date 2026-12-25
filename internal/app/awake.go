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
	t := currentTheme(c)
	type awakeSnap struct {
		has    bool
		active bool
		mode   string
		short  string
		tip    string
	}
	snap := ui.NewMemo(func() awakeSnap {
		a.sigs.statusSig().Get()
		st := a.daemon.Awake
		short := L().AwakeUnavailable()
		mode := ""
		active := false
		if st != nil {
			mode, active = st.Mode, st.Active
			for _, m := range awakeModes {
				if m.mode == st.Mode {
					short = m.short(L())
				}
			}
		}
		return awakeSnap{
			has:    st != nil,
			active: active,
			mode:   mode,
			short:  short,
			tip:    awakeTip(L(), st),
		}
	})
	initHas := snap.Peek().has
	b := ui.Row().Key("awake").Style(s.Height(sz(24)), s.Padding(0, chipPad), s.Gap(6), s.Radius(rRow), s.Align(s.Center), s.Background(s.Transparent)).
		Role(ui.RoleButton).
		Label(func() string { return L().AwakeStatus(snap.Get().short) }).
		Tooltip(func() string { return snap.Get().tip })
	if initHas {
		b.Style(s.Hover(s.Background(colors(t).wash)), hoverColorTransition)
	}
	faint := colors(t).faint
	iconColor := func() s.Color {
		cur := snap.Get()
		if !cur.has {
			return faint
		}
		if cur.active {
			return s.Palette.Accent
		}
		return s.Palette.TextMuted
	}
	textColor := func() s.Color {
		if !snap.Get().has {
			return faint
		}
		return s.Palette.TextMuted
	}
	b.Children(func() {
		ui.Icon(iconCoffee).Style(s.FontSize(fsBody), s.TextColor(iconColor), s.NoShrink(true))
		ui.Text(func() string { return snap.Get().short }).Style(s.FontSize(fsSmall), s.TextColor(textColor))
	})
	if !initHas || !a.request().canWrite() {
		return
	}
	menuButton(b, func(m *popMenu) {
		curMode := ""
		if a.daemon.Awake != nil {
			curMode = a.daemon.Awake.Mode
		}
		for _, o := range awakeModes {
			if m.Item(o.item(L())).Checked(o.mode == curMode).Chosen() {
				a.setAwake(o.mode)
			}
		}
		if !a.remoteHost() && a.windowOwner().ssIsDarwin() {
			m.Separator()
			if m.Item(L().ScreenSaverStart()).Icon(iconLock).Keys(a.windowOwner().keyText("screenSaver")).Chosen() {
				a.windowOwner().startScreenSaverFromUser()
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
