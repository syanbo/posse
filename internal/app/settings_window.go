package app

import (
	"cmp"
	_ "embed"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/daemon"
	"posse/locales"
)

//go:embed posse_app_icon.png
var posseAppIconPNG []byte

var posseAppIconImage = sync.OnceValue(func() ui.ImageSource {
	img, err := ui.DecodeBitmap(posseAppIconPNG)
	if err != nil {
		return nil
	}
	return img
})

// settingsBoardID 保留为设置入口 ID（导航栏齿轮按钮、历史 ui.json 清理与兼容）。
const settingsBoardID = "settings"

const (
	settingsRouteAbout      = "about"
	settingsRouteGeneral    = "general"
	settingsRouteProfile    = "profile"
	settingsRouteAppearance = "appearance"
	settingsRouteTerminal   = "terminal"
	settingsRouteAgent      = "agent"
	settingsRouteKeys       = "keys"
	settingsRoutePlugins    = "plugins"
	settingsRouteMobile     = "mobile"
	settingsRouteNotify     = "notify"
)

// settingsWindowState 保存独立设置窗口的句柄、导航历史栈、全局搜索与窗口内确认框状态。
// 仅挂在本机 windowOwner 上，多主机浏览远端时打开设置不切走主窗口的远端工作区。
type settingsWindowState struct {
	win         *mygo.Window
	open        bool
	focused     bool
	blurAt      time.Time
	hiddenBySS  bool
	route       string
	history     []string
	histIdx     int
	search      string
	focusSearch bool

	confirming   bool
	confirmTitle string
	confirmBody  string
	confirmVerb  string
	confirmDo    func()
}

type settingsNavItem struct {
	id    string
	label func(locales.Messages) string
	icon  *ui.SVG
}

// settingsNavItems 是独立设置窗口左侧的分类列表（顶部另有 Posse 服务摘要行，经细线分隔后以统一间距排列）。
var settingsNavItems = []settingsNavItem{
	{settingsRouteGeneral, locales.Messages.SettingsTabGeneral, iconSettings},
	{settingsRouteAgent, locales.Messages.SettingsTabAgent, iconSkill},
	{settingsRouteProfile, locales.Messages.SettingsTabProfile, iconPeople},
	{settingsRouteAppearance, locales.Messages.SettingsTabAppearance, iconAppearance},
	{settingsRouteTerminal, locales.Messages.SettingsTabTerminal, iconTerminal},
	{settingsRouteKeys, locales.Messages.SettingsTabKeys, iconKeyboard},
	{settingsRoutePlugins, locales.Messages.SettingsTabPlugins, iconExtensions},
	{settingsRouteMobile, locales.Messages.MobileTitle, iconPhone},
	{settingsRouteNotify, locales.Messages.SettingsTabNotify, iconBellOutline},
}

func settingsTopTab(route string) string {
	if route == "" {
		return settingsRouteAbout
	}
	top, _, _ := strings.Cut(route, "/")
	return top
}

func (a *app) settingsOpen() bool {
	owner := a.windowOwner()
	return owner.settings.open || owner.settings.win != nil
}

func (a *app) isSettingsWindow(w *mygo.Window) bool {
	owner := a.windowOwner()
	return w != nil && owner.settings.win == w
}

func (a *app) settingsDialogParent() *mygo.Window {
	owner := a.windowOwner()
	if owner.settings.win != nil {
		return owner.settings.win
	}
	return owner.win
}

func (a *app) invalidateSettingsWindow() {
	owner := a.windowOwner()
	if owner.settings.win != nil {
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		owner.settings.win.Invalidate()
	}
}

func (a *app) invalidateAllWindows() {
	owner := a.windowOwner()
	if owner.win != nil {
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		owner.win.Invalidate()
	}
	if owner.settings.win != nil {
		owner.settings.win.Invalidate()
	}
	if owner.rolesWin.win != nil {
		owner.rolesWin.win.Invalidate()
	}
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.win != nil {
			slot.win.Invalidate()
		}
	}
}

func (a *app) settingsRoute() string {
	owner := a.windowOwner()
	s := &owner.settings
	// 兼容外部或测试直接写 a.settingsTab 的情况。
	if owner.settingsTab != "" && settingsTopTab(s.route) != owner.settingsTab {
		s.route = owner.settingsTab
		s.history = []string{s.route}
		s.histIdx = 0
	}
	if s.route == "" {
		s.route = settingsRouteAbout
		owner.settingsTab = settingsRouteAbout
		s.history = []string{s.route}
		s.histIdx = 0
	}
	return s.route
}

func (a *app) navigateSettings(route string) {
	owner := a.windowOwner()
	s := &owner.settings
	if route == "" {
		route = settingsRouteAbout
	}
	cur := owner.settingsRoute()
	s.search = ""
	if cur != route {
		if len(s.history) == 0 {
			s.history = []string{cur}
			s.histIdx = 0
		}
		if s.histIdx < len(s.history)-1 {
			s.history = s.history[:s.histIdx+1]
		}
		s.history = append(s.history, route)
		s.histIdx = len(s.history) - 1
		s.route = route
	}
	owner.syncSettingsRouteSideEffects(route)
	owner.invalidateAllWindows()
}

func (a *app) syncSettingsRouteSideEffects(route string) {
	owner := a.windowOwner()
	s := &owner.settings
	if route != settingsRouteKeys {
		owner.keyRec = nil
	}
	if route != settingsRouteMobile {
		owner.setMobileVisible(false)
	} else if owner.settingsOpen() && strings.TrimSpace(s.search) == "" {
		owner.setMobileVisible(true)
	}
	owner.settingsTab = settingsTopTab(route)
}

func (a *app) settingsCanBack() bool {
	s := &a.windowOwner().settings
	return s.histIdx > 0 && len(s.history) > 1
}

func (a *app) settingsCanForward() bool {
	s := &a.windowOwner().settings
	return s.histIdx >= 0 && s.histIdx < len(s.history)-1
}

func (a *app) settingsBack() {
	owner := a.windowOwner()
	s := &owner.settings
	if !owner.settingsCanBack() {
		return
	}
	s.histIdx--
	s.route = s.history[s.histIdx]
	s.search = ""
	owner.syncSettingsRouteSideEffects(s.route)
	owner.invalidateAllWindows()
}

func (a *app) settingsForward() {
	owner := a.windowOwner()
	s := &owner.settings
	if !owner.settingsCanForward() {
		return
	}
	s.histIdx++
	s.route = s.history[s.histIdx]
	s.search = ""
	owner.syncSettingsRouteSideEffects(s.route)
	owner.invalidateAllWindows()
}

func (a *app) openSettings() {
	owner := a.windowOwner()
	if owner.settingsRoute() == "" {
		owner.navigateSettings(settingsRouteAbout)
	}
	owner.showSettingsWindow()
}

// toggleSettings 供主窗口左侧栏设置按钮调用：若设置窗口此刻正位于前台（含刚因点主窗口按钮而失焦），
// 直接收起以避免主窗口先抬起再拉回设置窗口导致闪一下；若设置窗口已在后台则拉回前台。
func (a *app) toggleSettings() {
	owner := a.windowOwner()
	s := &owner.settings
	if owner.settingsOpen() && (owner.win == nil || s.focused || (!s.blurAt.IsZero() && time.Since(s.blurAt) < 500*time.Millisecond)) {
		owner.closeSettingsWindow()
		return
	}
	owner.openSettings()
}

func (a *app) openSettingsRoute(route string) {
	owner := a.windowOwner()
	owner.navigateSettings(route)
	owner.showSettingsWindow()
}

func (a *app) showSettingsWindow() {
	owner := a.windowOwner()
	s := &owner.settings
	s.open = true
	owner.refreshCLIInfo()
	if owner.settingsRoute() == settingsRouteMobile && strings.TrimSpace(s.search) == "" {
		owner.setMobileVisible(true)
	}

	if owner.win == nil {
		// 无界面单测与离屏预览不创建系统窗口，只更新打开状态。
		return
	}
	if s.win != nil {
		if !owner.screenSaverBlocking() {
			s.hiddenBySS = false
			if s.win.IsVisible() {
				if !s.focused {
					s.win.Focus()
				}
			} else {
				s.win.Show()
				s.win.Focus()
			}
		} else if !s.win.IsVisible() || s.win.IsMinimized() {
			s.hiddenBySS = true
		}
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		s.win.Invalidate()
		owner.win.Invalidate()
		return
	}
	win := mygo.NewWindow(mygo.WindowOptions{
		Title:                appL().SettingsTitle(),
		Width:                settingsWindowWidth,
		Height:               settingsWindowHeight,
		MinWidth:             settingsWindowMinWidth,
		MinHeight:            settingsWindowMinHeight,
		Hidden:               true,
		StateKey:             "settings",
		TitleBarStyle:        mygo.TitleBarHidden,
		TrafficLightPosition: &mygo.Point{X: trafficLightX, Y: 14},
		Content:              ui.View(owner.settingsWindowView),
	})
	s.win = win
	owner.plugins.settingsVib = mygo.VibrancyNone
	owner.plugins.settingsTint = ""
	owner.syncWindowMaterial()
	win.OnShow(func() {
		s.open = true
		win.Invalidate()
	})
	win.OnRestore(func() {
		s.open = true
		win.Invalidate()
	})
	win.OnFocus(func() {
		s.focused = true
		s.blurAt = time.Time{}
		owner.refreshCLIInfo()
		win.Invalidate()
	})
	win.OnBlur(func() {
		s.focused = false
		s.blurAt = time.Now()
		owner.keyRec = nil
	})
	win.OnClosed(func() {
		s.win = nil
		s.open = false
		s.focused = false
		s.blurAt = time.Time{}
		s.hiddenBySS = false
		s.confirming = false
		s.confirmDo = nil
		owner.keyRec = nil
		owner.lark.editing = false
		owner.lark.chatEditing = false
		owner.setMobileVisible(false)
		if owner.themePick.open && owner.themePick.host == themePickerHostSettings {
			owner.cancelThemePicker()
		}
		if owner.themeEdit.open {
			owner.closeThemeEditor()
		}
		if owner.win != nil {
			owner.win.Invalidate()
		}
	})
	if !owner.screenSaverBlocking() {
		s.hiddenBySS = false
		win.Show()
		win.Focus()
	} else {
		s.hiddenBySS = true
	}
	owner.win.Invalidate()
}

func (a *app) closeSettingsWindow() {
	owner := a.windowOwner()
	s := &owner.settings
	win := s.win
	s.win = nil
	s.open = false
	s.focused = false
	s.blurAt = time.Time{}
	s.hiddenBySS = false
	s.confirming = false
	s.confirmDo = nil
	owner.keyRec = nil
	owner.lark.editing = false
	owner.lark.chatEditing = false
	owner.setMobileVisible(false)
	if owner.themePick.open && owner.themePick.host == themePickerHostSettings {
		owner.cancelThemePicker()
	}
	if win != nil {
		win.Close()
	}
	if owner.win != nil {
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		owner.win.Invalidate()
	}
}

func (a *app) settingsConfirm(title, body, verb string, do func()) {
	owner := a.windowOwner()
	s := &owner.settings
	s.confirming = true
	s.confirmTitle = title
	s.confirmBody = body
	s.confirmVerb = verb
	s.confirmDo = do
	owner.invalidateSettingsWindow()
}

func (a *app) settingsConfirmDialog() {
	c := ui.Current()
	owner := a.windowOwner()
	s := &owner.settings
	if !s.confirming {
		return
	}
	open := true
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		t, m := c.Theme(), L()
		ui.Column().Style(style.Width(sz(380)), style.Gap(12)).Children(func() {
			titleText(s.confirmTitle, fsTitle)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if s.confirmBody != "" {
				ui.Text(s.confirmBody).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
			}
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes s.confirming, s.confirmDo, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					s.confirming = false
					s.confirmDo = nil
				})
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				pressable(accentButton(s.confirmVerb)).OnClick(func() {
					do := s.confirmDo
					s.confirming = false
					s.confirmDo = nil
					if do != nil {
						do()
					}
				})
			})
		})
	}).Key("settings-confirm")

	if !open {
		s.confirming = false
		s.confirmDo = nil
	}
}

type settingsSearchEntry struct {
	route string
	rowID string
	title string
	desc  string
	kw    string
}

func settingsSearchCatalog(m locales.Messages) []settingsSearchEntry {
	en := locales.In("en")
	zh := locales.In("zh-Hans")
	kw := func(parts ...string) string { return strings.Join(parts, " ") }
	return []settingsSearchEntry{
		{settingsRouteAbout, "update", m.UpdateTitle(), m.UpdateUninterruptedNote(),
			kw(en.UpdateTitle(), zh.UpdateTitle(), en.SettingsTabService(), zh.SettingsTabService(), "update version upgrade")},
		{settingsRouteAbout, "daemon", m.SettingsAboutDaemon(), m.SettingsDiagnosticsTitle(),
			kw(en.SettingsAboutDaemon(), zh.SettingsAboutDaemon(), en.SettingsAboutTitle(), zh.SettingsAboutTitle(), en.SettingsOpenLog(), zh.SettingsOpenLog(), en.SettingsOpenDataDir(), zh.SettingsOpenDataDir(), en.SettingsRestartDaemon(), zh.SettingsRestartDaemon(), "daemon pid")},
		{settingsRouteGeneral, "language", m.SettingsLanguageTitle(), "",
			kw(en.SettingsLanguageTitle(), zh.SettingsLanguageTitle(), en.SettingsLanguageSystem(), zh.SettingsLanguageSystem(), "locale")},
		{settingsRouteGeneral, "chatdir", m.ChatTitle(), m.ChatSettingsNote(),
			kw(en.ChatTitle(), zh.ChatTitle(), en.ChatChangeFolderButton(), zh.ChatChangeFolderButton(), "draft folder")},
		{settingsRouteGeneral, "cli", m.SettingsCLITitle(), m.SettingsCLIUsage("posse"),
			kw(en.SettingsCLITitle(), zh.SettingsCLITitle(), "cli command path")},
		{settingsRouteGeneral, "restore", m.SettingsRestoreTitle(), m.SettingsRestoreNote(),
			kw(en.SettingsRestoreTitle(), zh.SettingsRestoreTitle(), en.SettingsRestoreAll(), zh.SettingsRestoreAll())},
		{settingsRouteGeneral, "close", m.SettingsCloseTitle(), m.SettingsCloseNote(),
			kw(en.SettingsCloseTitle(), zh.SettingsCloseTitle(), en.SettingsCloseConfirm(), zh.SettingsCloseConfirm())},
		{settingsRouteProfile, "profile", m.SettingsProfileTitle(), m.SettingsProfileNote(),
			kw(en.SettingsProfileTitle(), zh.SettingsProfileTitle(), en.SettingsProfileName(), zh.SettingsProfileName(), "avatar")},
		{settingsRouteAppearance, "theme", m.SettingsThemeTitle(), m.SettingsThemePresets(),
			kw(en.SettingsThemeTitle(), zh.SettingsThemeTitle(), en.SettingsThemeDark(), zh.SettingsThemeDark(), en.SettingsThemeLight(), zh.SettingsThemeLight(),
				en.SettingsThemePresets(), zh.SettingsThemePresets(), en.SettingsThemeSplitLabel(), zh.SettingsThemeSplitLabel(),
				en.SettingsThemeQuickPreview(), zh.SettingsThemeQuickPreview(), en.KeysSwitchThemeLabel(), zh.KeysSwitchThemeLabel(),
				en.SettingsThemeAlwaysDarkBadge(), zh.SettingsThemeAlwaysDarkBadge(),
				en.SettingsThemeImport(), zh.SettingsThemeImport(), en.SettingsThemeExport(), zh.SettingsThemeExport(), en.SettingsThemeNew(), zh.SettingsThemeNew(), en.SettingsThemeAccentLabel(), zh.SettingsThemeAccentLabel(),
				en.SettingsThemeMaterialLabel(), zh.SettingsThemeMaterialLabel(), en.SettingsThemeMaterialGlass(), zh.SettingsThemeMaterialGlass(),
				en.SettingsThemeSyncClaudeLabel(), zh.SettingsThemeSyncClaudeLabel(), en.ThemeEditorColorsTitle(), zh.ThemeEditorColorsTitle(),
				en.ThemeEditorSaveApply(), zh.ThemeEditorSaveApply(), "vibrancy glass claude custom editor create")},
		{settingsRouteAppearance, "interface", m.SettingsInterfaceTitle(), "",
			kw(en.SettingsInterfaceTitle(), zh.SettingsInterfaceTitle(), en.SettingsFontSize(), zh.SettingsFontSize(), en.SettingsFontWeight(), zh.SettingsFontWeight(), en.SettingsIconSize(), zh.SettingsIconSize(), en.SettingsFontSmoothing(), zh.SettingsFontSmoothing())},
		{settingsRouteAppearance, "layout", m.SettingsWindowLayoutTitle(), m.SettingsFilesPanel(),
			kw(en.SettingsWindowLayoutTitle(), zh.SettingsWindowLayoutTitle(), en.SettingsFilesPanel(), zh.SettingsFilesPanel(), en.SettingsGitPlace(), zh.SettingsGitPlace(),
				en.SettingsPaneDensityLabel(), zh.SettingsPaneDensityLabel(), en.SettingsInactivePaneDimLabel(), zh.SettingsInactivePaneDimLabel(), "density dim split")},
		{settingsRouteTerminal, "termfont", m.SettingsTerminalTitle(), "",
			kw(en.SettingsTerminalTitle(), zh.SettingsTerminalTitle(), en.SettingsTerminalFont(), zh.SettingsTerminalFont(), en.SettingsLineHeight(), zh.SettingsLineHeight())},
		{settingsRouteTerminal, "termlink", m.SettingsTerminalInteractionTitle(), m.SettingsCopyOnSelect(),
			kw(en.SettingsTerminalInteractionTitle(), zh.SettingsTerminalInteractionTitle(), en.SettingsCopyOnSelect(), zh.SettingsCopyOnSelect(), en.SettingsLinkTitle(), zh.SettingsLinkTitle())},
		{settingsRouteTerminal, "editorfont", m.SettingsEditorTitle(), m.SettingsEditorNote(),
			kw(en.SettingsEditorTitle(), zh.SettingsEditorTitle(), en.SettingsEditorFont(), zh.SettingsEditorFont(), "markdown diff")},
		{settingsRouteAgent, "agents", m.SettingsAgentsTitle(), m.SettingsAgentsNote(),
			kw(en.SettingsAgentsTitle(), zh.SettingsAgentsTitle(), "claude codex antigravity grok agy")},
		{settingsRouteAgent, "permission", m.SettingsPermissionTitle(), m.SettingsPermissionNote(),
			kw(en.SettingsPermissionTitle(), zh.SettingsPermissionTitle(), en.SettingsPermissionAsk(), zh.SettingsPermissionAsk(), en.SettingsPermissionSkip(), zh.SettingsPermissionSkip())},
		{settingsRouteAgent, "usage", m.UsageTitle(), m.UsageSettingsNote(),
			kw(en.UsageTitle(), zh.UsageTitle(), "plan quota grok codex")},
		{settingsRouteKeys, "keys", m.SettingsTabKeys(), m.KeysDoubleShift(),
			kw(en.SettingsTabKeys(), zh.SettingsTabKeys(), en.KeysDoubleShift(), zh.KeysDoubleShift(), "shortcut keymap")},
		{settingsRoutePlugins, "plugins", m.PluginsInstalledTitle(), m.PluginsInstalledNote(),
			kw(en.SettingsTabPlugins(), zh.SettingsTabPlugins(), en.PluginsInstalledTitle(), zh.PluginsInstalledTitle(), "android ios")},
		{settingsRoutePlugins, "scripts", m.PluginsScriptsTitle(), m.PluginsScriptsNote(),
			kw(en.PluginsScriptsTitle(), zh.PluginsScriptsTitle(), "script shell")},
		{settingsRouteMobile, "mobile-pair", m.MobilePairTitle(), m.MobilePairNote(),
			kw(en.MobileTitle(), zh.MobileTitle(), en.MobilePairTitle(), zh.MobilePairTitle(), en.MobileAddressTitle(), zh.MobileAddressTitle(), "mobile phone qr pair")},
		{settingsRouteMobile, "mobile-tailscale", m.TailscaleTitle(), m.TailscaleNote(),
			kw(en.MobileTitle(), zh.MobileTitle(), en.TailscaleTitle(), zh.TailscaleTitle(), "tailscale vpn remote")},
		{settingsRouteMobile, "mobile-relay", m.RelayTitle(), m.RelayNote(),
			kw(en.MobileTitle(), zh.MobileTitle(), en.RelayTitle(), zh.RelayTitle(), "relay invite")},
		{settingsRouteMobile, "mobile-devices", m.MobilePairedTitle(), m.MobileDeskTitle(),
			kw(en.MobileTitle(), zh.MobileTitle(), en.MobilePairedTitle(), zh.MobilePairedTitle(), en.MobileDeskTitle(), zh.MobileDeskTitle(), "paired devices remote desktop")},
		{settingsRouteNotify, "notify", m.SettingsNotifyTitle(), m.SettingsNotifyNote(),
			kw(en.SettingsNotifyTitle(), zh.SettingsNotifyTitle(), en.SettingsNotifyBadge(), zh.SettingsNotifyBadge(), "dock")},
		{settingsRouteNotify, "awake", m.SettingsAwakeTitle(), m.AwakeRunningTip(),
			kw(en.SettingsAwakeTitle(), zh.SettingsAwakeTitle(), "sleep display coffee")},
		{settingsRouteNotify, "screensaver", m.ScreenSaverTitle(), m.ScreenSaverNote(),
			kw(en.ScreenSaverTitle(), zh.ScreenSaverTitle(), en.ScreenSaverRemoteUnlock(), zh.ScreenSaverRemoteUnlock(), en.ScreenSaverRelockOnDisconnect(), zh.ScreenSaverRelockOnDisconnect(), en.ScreenSaverUnlock(), zh.ScreenSaverUnlock(), en.ScreenSaverUnlockPassword(), zh.ScreenSaverUnlockPassword())},
	}
}

func settingsRouteTitle(m locales.Messages, route string) string {
	switch route {
	case settingsRouteAbout:
		return m.SettingsTabService()
	case settingsRouteGeneral:
		return m.SettingsTabGeneral()
	case settingsRouteProfile:
		return m.SettingsTabProfile()
	case settingsRouteAppearance:
		return m.SettingsTabAppearance()
	case settingsRouteTerminal:
		return m.SettingsTabTerminal()
	case settingsRouteAgent:
		return m.SettingsTabAgent()
	case settingsRouteKeys:
		return m.SettingsTabKeys()
	case settingsRoutePlugins:
		return m.SettingsTabPlugins()
	case settingsRouteMobile:
		return m.MobileTitle()
	case settingsRouteNotify:
		return m.SettingsTabNotify()
	default:
		return m.SettingsTitle()
	}
}

// settingsWindowView 渲染独立设置窗口：参考 Rex 的双栏分屏、全局搜索、顶部 Posse 服务行、
// 素雅单色分类导航、顶部 < | > 历史栈与 Grouped Form 内容区。
func (a *app) settingsWindowView() {
	c := ui.Current()
	owner := a.windowOwner()
	owner.runPending()
	c.SetTheme(posseTheme(c.Theme().Dark))
	// TODO(mygo 1.0): c.Vibrancy() returns a ui.Reader[bool] in 1.0: read it with Get in a binding to follow it
	if c.Vibrancy() && normalizeThemeMaterial(owner.state.ThemeMaterial) != themeMaterialSolid {
		c.Root().Style(style.Background(style.Transparent))
	}
	// TODO(mygo 1.0): c.PresentMenus is not in 1.0's *ui.Context
	c.PresentMenus(owner.presentMenu)

	t, p, m := c.Theme(), colors(c.Theme()), L()
	sideBg, _, canvasBg := chromeColors(owner.state.ThemeMaterial)
	s := &owner.settings
	route := owner.settingsRoute()
	topTab := settingsTopTab(route)
	owner.setMobileVisible(route == settingsRouteMobile && strings.TrimSpace(s.search) == "")

	if owner.pressed("editor.find") {
		s.focusSearch = true
	}
	if owner.pressed("switchTheme") {
		owner.openThemePicker(themePickerHostSettings)
	}

	// 外层 Row 不铺底色，由左右两栏各自绘制 sideBg / canvasBg，避免开启玻璃材质时双层半透明叠加。
	ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch)).Children(func() {
		// 左侧导航栏（sideBg + 右侧细线）
		// TODO(mygo 1.0): .Background(sideBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Style(style.Width(settingsSidebarWidth()), style.NoShrink(true), style.Background(sideBg), style.BorderColor(p.line), style.BorderWidth(0, hairline, 0, 0)).Children(func() {
			// 红绿灯拖拽占位区
			ui.Row().Style(style.Height(titleHeight()), style.NoShrink(true)).DragWindow()

			// 全局设置搜索框
			ui.Column().Style(style.Padding(0, 12, 8, 12), style.NoShrink(true)).Children(func() {
				// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				box := ui.Row().Style(style.Height(sz(30)), style.Padding(0, 4, 0, 8), style.Gap(6), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center))
				var in ui.Element
				box.Children(func() {
					// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Icon(iconSearch).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
					// TODO(mygo 1.0): ui.TextInputBase takes a signal in 1.0, not a pointer: keep s.search in a *ui.Signal and pass it
					in = ui.TextInputBase(&s.search).
						Placeholder(m.SettingsSearchPlaceholder()).Key("settings-search").
						Label(m.SettingsSearchPlaceholder()).
						Style(style.FontSize(fsBody), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					if s.focusSearch {
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						in.Focus()
						s.focusSearch = false
					}
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if s.search != "" && iconButtonSized(iconClose, m.FieldClear(), compactBox(), smallIcon()).Style(style.NoShrink(true)).Clicked() {
						s.search = ""
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						in.Focus()
					}
				})
				fieldBorder(box, in.Focused(), p.fill, style.Palette.Focus)
			})

			// 侧栏滚动列表：顶部 Posse 服务摘要行 + 细线 + 统一间距的素雅单色分类
			ui.ScrollView().Key("settings-sidebar-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Padding(0, 12, 16, 12), style.Gap(8)).Children(func() {
					owner.settingsServiceHeroNav(topTab == settingsRouteAbout && strings.TrimSpace(s.search) == "")
					hline().Style(style.Margin(0, 6))
					ui.Column().Key("settings-nav-list").Style(style.Gap(2)).Children(func() {
						// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						for _, item := range settingsNavItems {
							selected := item.id == topTab && strings.TrimSpace(s.search) == ""
							icon := func() {
								ui.Icon(item.icon).Style(style.FontSize(iconSize), style.TextColor(style.Palette.Accent), style.NoShrink(true))
							}
							owner.navRowAt("settings-nav:"+item.id, selected, icon, item.label(m), "", "", nil).OnClick(func() {
								owner.navigateSettings(item.id)
							})
						}
					})
				})
			})
		})

		// 右侧主内容区
		// TODO(mygo 1.0): .Background(canvasBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Background(canvasBg)).Children(func() {
			owner.settingsDetailHeader(route)

			ui.ScrollView().Key("settings-body:"+route+":"+strings.TrimSpace(s.search)).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Padding(16, 24, 24, 24), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Width(style.Percent(100)), style.MaxWidth(settingsContentMaxWidth()), style.Gap(20)).Children(func() {
						if q := strings.TrimSpace(s.search); q != "" {
							owner.settingsSearchView(q)
							return
						}
						switch route {
						case settingsRouteAbout:
							owner.settingsServicePage()
						case settingsRouteGeneral:
							owner.settingsGeneralPage()
						case settingsRouteProfile:
							owner.settingsProfilePage()
						case settingsRouteAppearance:
							owner.settingsAppearancePage()
						case settingsRouteTerminal:
							owner.settingsTerminalPage()
						case settingsRouteAgent:
							owner.settingsAgentPage()
						case settingsRouteKeys:
							owner.keySettings()
						case settingsRoutePlugins:
							owner.pluginSettings()
						case settingsRouteMobile:
							owner.settingsMobilePage()
						case settingsRouteNotify:
							owner.settingsNotifyPage()
						default:
							owner.settingsGeneralPage()
						}
					})
				})
			})
		})
	})

	owner.pluginSettingsDialogs()
	owner.themePickerDialog(themePickerHostSettings)
	owner.themeEditorDialog()
	owner.settingsConfirmDialog()
	owner.sysMenuView()
}

// settingsServiceHeroNav 渲染侧栏顶部的 Posse 服务状态行（App Icon + 实时状态圆点与副标题）。
func (a *app) settingsServiceHeroNav(selected bool) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	v := a.upd.view()
	d := a.daemon
	stale := d.Pid != 0 && d.Build != daemon.Build

	subColor := settingsServiceSubColor(selected)
	dotColor := p.faint
	sub := m.SettingsDaemonNotConnected()
	switch {
	case v.phase == updateReady:
		subColor = p.honey
		dotColor = p.honey
		sub = m.SettingsServiceUpdateReady(v.version)
	case stale:
		subColor = p.honey
		dotColor = p.honey
		sub = m.SettingsServiceStale()
	case d.Pid != 0:
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(time.Minute)
		dotColor = p.sage
		sub = m.SettingsServiceRunning(agoInline(m, d.StartedAt))
	}

	row := ui.Row().Key("settings-nav:about").Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center)).Role(ui.RoleTab).Checked(selected).AccessSelected(selected).Label(m.SettingsTabService())
	settingsServiceHeroRow(row, selected)
	titleWeight := fwMedium
	if selected {
		titleWeight = fwBold
	}
	dotSz := settingsServiceDotSize()
	row.Children(func() {
		badgeSz := settingsHeroBadgeSize()
		badgeRadius := badgeSz * 0.24
		ui.Box().Style(style.Width(badgeSz), style.Height(badgeSz), style.NoShrink(true)).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if img := posseAppIconImage(); img != nil {
				ui.Image(img).Fit(ui.Cover).Style(style.Width(badgeSz), style.Height(badgeSz), style.Radius(badgeRadius))
				imageOutline(badgeRadius)
			} else {
				tile(iconTerminal, badgeSz, p.tint, style.Palette.Accent)
			}
		})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(m.SettingsTabService()).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(titleWeight)), style.TextColor(style.Palette.Text), style.MaxLines(1))
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): .Background(dotColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Width(dotSz), style.Height(dotSz), style.Radius(full(dotSz)), style.Background(dotColor), style.NoShrink(true))
				ui.Text(sub).Style(style.FontSize(fsSmall), style.TextColor(subColor), style.MaxLines(1), style.Shrink(1))
			})
		})
	})
	row.OnClick(func() {
		a.navigateSettings(settingsRouteAbout)
	})
}

// settingsDetailHeader 渲染右侧顶栏：< | > 历史胶囊、标题/面包屑以及上下文操作按钮。
func (a *app) settingsDetailHeader(route string) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	s := &a.settings

	// 顶栏复用外层 canvasBg，避免在玻璃材质下与右侧主栏叠加第二层半透明底色。
	// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Style(style.Height(settingsHeaderHeight()), style.NoShrink(true), style.Padding(0, 20), style.Gap(12), style.BorderColor(p.line), style.Align(style.Center), style.BorderWidth(0, 0, hairline, 0)).DragWindow().Children(func() {
		// < | > 历史导航胶囊
		settingsHistoryPill().Children(func() {
			canBack := a.settingsCanBack()
			backColor := style.Palette.Text
			if !canBack {
				backColor = p.faint
			}
			backBtn := ui.ButtonBase().Key("settings-back").Style(style.Width(buttonBox()), style.Height(buttonBox()), style.Radius(full(buttonBox())), style.Align(style.Center), style.Justify(style.Center)).Label(m.SettingsBack()).Tooltip(m.SettingsBack()).Disabled(!canBack)
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if canBack && backBtn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				backBtn.Background(p.wash)
			}
			backBtn.Children(func() { ui.Icon(iconChevronLeft).Style(style.FontSize(smallIcon()), style.TextColor(backColor)) })
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if backBtn.Clicked() && canBack {
				a.settingsBack()
			}

			vline().Style(style.Height(smallIcon()))

			canFwd := a.settingsCanForward()
			fwdColor := style.Palette.Text
			if !canFwd {
				fwdColor = p.faint
			}
			fwdBtn := ui.ButtonBase().Key("settings-fwd").Style(style.Width(buttonBox()), style.Height(buttonBox()), style.Radius(full(buttonBox())), style.Align(style.Center), style.Justify(style.Center)).Label(m.SettingsForward()).Tooltip(m.SettingsForward()).Disabled(!canFwd)
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if canFwd && fwdBtn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				fwdBtn.Background(p.wash)
			}
			fwdBtn.Children(func() { ui.Icon(iconChevron).Style(style.FontSize(smallIcon()), style.TextColor(fwdColor)) })
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if fwdBtn.Clicked() && canFwd {
				a.settingsForward()
			}
		})

		// 标题或二级钻取面包屑
		ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center)).Children(func() {
			if q := strings.TrimSpace(s.search); q != "" {
				titleText(m.SettingsSearchPlaceholder(), fsTitle).Style(style.MaxLines(1))
				return
			}
			if parent, _, isSub := strings.Cut(route, "/"); isSub {
				crumb := ui.ButtonBase().Key("settings-crumb").Style(style.Padding(2, 4), style.Radius(rSmall)).Label(settingsRouteTitle(m, parent))
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if crumb.Hovered() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					crumb.Background(p.wash)
				}
				crumb.Children(func() {
					ui.Text(settingsRouteTitle(m, parent)).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				})
				crumb.OnClick(func() {
					a.navigateSettings(parent)
				})
				// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
				subTitle := settingsRouteTitle(m, route)
				titleText(subTitle, fsTitle).Style(style.MaxLines(1))
				return
			}
			titleText(settingsRouteTitle(m, route), fsTitle).Style(style.MaxLines(1))
		})

		// 上下文右侧动作
		if strings.TrimSpace(s.search) != "" {
			return
		}
		switch route {
		case settingsRouteKeys:
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if len(a.state.Keys) > 0 && pressable(textButton(m.KeysResetAll())).Clicked() {
				a.state.Keys = nil
				a.keysVer++
				a.keyRec = nil
				a.saveState()
				a.refreshMenu()
				a.windowOwner().syncGlobalShortcuts()
			}
		case settingsRoutePlugins:
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			iconButton(iconRefresh, m.PluginsReload()).Tooltip(m.PluginsReload()).OnClick(func() {
				a.loadPluginsAndThemes()
				a.refreshPluginStatuses()
			})
			// TODO(mygo 1.0): this handler changes a.plugins.addDlg, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(m.PluginsAddBtn())).OnClick(func() {
				a.plugins.addDlg = &pluginAddDialog{}
			})
		}
	})
}

func (a *app) settingsSearchView(q string) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	lq := strings.ToLower(q)
	var hits []settingsSearchEntry
	for _, item := range settingsSearchCatalog(m) {
		hay := strings.ToLower(item.title + " " + item.desc + " " + item.kw + " " + settingsRouteTitle(m, item.route))
		if strings.Contains(hay, lq) {
			hits = append(hits, item)
		}
	}
	if len(hits) == 0 {
		settingsGroupCard().Style(style.Padding(24), style.Align(style.Center)).Children(func() {
			ui.Text(m.SettingsSearchEmpty()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
		})
		return
	}
	settingsSection(m.SettingsSearchMatches(len(hits)), "", nil, func() {
		for i, h := range hits {
			if i > 0 {
				settingsDivider()
			}
			entry := h
			row := ui.Row().Key("search-hit:"+entry.rowID).Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center)).Role(ui.RoleButton).Label(entry.title)
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if row.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				row.Background(p.wash)
			}
			row.Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(entry.title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1))
					if entry.desc != "" {
						ui.Text(entry.desc).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(1))
					}
				})
				// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(2, 8), style.Radius(rSmall), style.Background(p.fill), style.NoShrink(true)).Children(func() {
					ui.Text(settingsRouteTitle(m, entry.route)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				})
				// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
			})
			row.OnClick(func() {
				a.navigateSettings(entry.route)
			})
		}
	})
}

// settingsSection 渲染 Rex 风格 Grouped Form：卡片外侧上方标题、圆角卡片容器与卡片外侧下方脚注。
func settingsSection(title, foot string, rightAction func(), body func()) {
	ui.Column().Style(style.Gap(6)).Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if title != "" || rightAction != nil {
			ui.Row().Style(style.Padding(0, 6), style.Gap(8), style.Align(style.Center)).Children(func() {
				if title != "" {
					ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwBold)), style.Grow(1), style.Shrink(1))
				} else {
					ui.Spacer()
				}
				if rightAction != nil {
					rightAction()
				}
			})
		}
		settingsGroupCard().Children(body)
		if foot != "" {
			ui.Text(foot).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5), style.Padding(2, 6, 0, 6))
		}
	})
}

// settingsDivider 是 Grouped Form 卡片内两行之间的缩进细线。
func settingsDivider() {
	hline().Style(style.Margin(0, cardPad))
}

// settingsFormRow 是 Grouped Form 里的标准一行（左侧标题+可选副标题，右侧控件）。
func settingsFormRow(label, desc string, right func()) {
	ui.Row().Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(label).Style(style.FontSize(fsBody))
			if desc != "" {
				ui.Text(desc).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if right != nil {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(right)
		}
	})
}

// settingsCompactStepper 用于 4 列排版条中的紧凑步进器（− 值 +，带恢复默认提示）。
func settingsCompactStepper(key, label, value string, isDefault bool, step func(d int), reset func()) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	ui.Column().Key(key).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Padding(8, 12), style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
			ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1), style.Shrink(1), style.MaxLines(1))
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if !isDefault && reset != nil {
				rb := ui.ButtonBase().Key("rst").Style(style.Padding(0, 4), style.Radius(rSmall)).Label(m.FontsResetWhat(label))
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if rb.Hovered() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					rb.Background(p.wash)
				}
				rb.Children(func() {
					ui.Text(m.CommonDefault()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.SingleLine(true))
				})
				rb.OnClick(func() {
					reset()
				})
			}
		})
		// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(style.Height(sz(28)), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
			dec := ui.ButtonBase().Key("dec").Style(style.Width(sz(26)), style.Height(sz(28)), style.Radius(rControl), style.Align(style.Center), style.Justify(style.Center)).Label(m.FontsDecrease(label))
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if dec.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				dec.Background(p.wash)
			}
			dec.Children(func() { ui.Text("−").Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted)) })
			dec.OnClick(func() {
				step(-1)
			})

			ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(value).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
			})

			inc := ui.ButtonBase().Key("inc").Style(style.Width(sz(26)), style.Height(sz(28)), style.Radius(rControl), style.Align(style.Center), style.Justify(style.Center)).Label(m.FontsIncrease(label))
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if inc.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				inc.Background(p.wash)
			}
			inc.Children(func() { ui.Text("+").Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted)) })
			inc.OnClick(func() {
				step(1)
			})
		})
	})
}

func themeOptionName(zh bool, o pluginThemeOption) string {
	if zh && o.NameZh != "" {
		return o.NameZh
	}
	return cmp.Or(o.Name, o.ID)
}
