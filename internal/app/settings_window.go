package app

import (
	"cmp"
	_ "embed"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/daemon"
	"posse/internal/lark"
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
	settingsRouteLark       = "lark"
	settingsRouteLarkBot    = "lark/bot"
	settingsRouteLarkChat   = "lark/chat"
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
	{settingsRouteLark, locales.Messages.SettingsTabLark, iconDiscussion},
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
		owner.settings.win.Invalidate()
	}
}

func (a *app) invalidateAllWindows() {
	owner := a.windowOwner()
	if owner.win != nil {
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
	switch route {
	case settingsRouteLarkBot:
		owner.lark.editing = true
		owner.lark.chatEditing = false
	case settingsRouteLarkChat:
		owner.lark.editing = false
		botExists := owner.lark.chatBotID != "" && slices.ContainsFunc(owner.lark.bots, func(b lark.BotConfig) bool { return b.ID == owner.lark.chatBotID })
		if botExists {
			owner.lark.chatEditing = true
		} else {
			owner.lark.chatEditing = false
			// 关联机器人已不存在时，纠正失效的子页历史项回到飞书主页，避免顶栏面包屑与列表页分裂
			s.route = settingsRouteLark
			if s.histIdx >= 0 && s.histIdx < len(s.history) {
				s.history[s.histIdx] = settingsRouteLark
			}
			route = settingsRouteLark
		}
	default:
		owner.lark.editing = false
		owner.lark.chatEditing = false
	}
	owner.settingsTab = settingsTopTab(route)
}

// leaveSettingsSubpage 在取消或保存子页表单后退出当前子页回到父页，并移除该条临时子页历史，
// 防止点击「返回 / 前进」再次掉进已取消或已提交的空表单。
func (a *app) leaveSettingsSubpage(subRoute, parentRoute string) {
	owner := a.windowOwner()
	s := &owner.settings
	if s.route != subRoute {
		return
	}
	if s.histIdx >= 0 && s.histIdx < len(s.history) {
		s.history = slices.Delete(s.history, s.histIdx, len(s.history))
		s.histIdx--
	}
	if s.histIdx < 0 || s.histIdx >= len(s.history) {
		s.history = []string{parentRoute}
		s.histIdx = 0
	} else if s.history[s.histIdx] != parentRoute {
		s.history = append(s.history, parentRoute)
		s.histIdx = len(s.history) - 1
	}
	s.route = s.history[s.histIdx]
	s.search = ""
	owner.syncSettingsRouteSideEffects(s.route)
	owner.invalidateAllWindows()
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

func (a *app) settingsConfirmDialog(c *ui.Context) {
	owner := a.windowOwner()
	s := &owner.settings
	if !s.confirming {
		return
	}
	open := true
	ui.Modal(c.Key("settings-confirm"), &open, func() {
		t, m := c.Theme(), L(c)
		ui.Column(c).Width(sz(380)).Gap(12).Children(func() {
			titleText(c, s.confirmTitle, fsTitle)
			if s.confirmBody != "" {
				ui.Text(c, s.confirmBody).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5).Wrap()
			}
			ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
				if pressable(textButton(c.Key("sc-cancel"), m.CommonCancel())).Clicked() {
					s.confirming = false
					s.confirmDo = nil
				}
				if pressable(accentButton(c.Key("sc-ok"), s.confirmVerb)).Clicked() {
					do := s.confirmDo
					s.confirming = false
					s.confirmDo = nil
					if do != nil {
						do()
					}
				}
			})
		})
	})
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
		{settingsRouteGeneral, "language", m.SettingsLanguageTitle(), m.SettingsLanguageNote(),
			kw(en.SettingsLanguageTitle(), zh.SettingsLanguageTitle(), en.SettingsLanguageSystem(), zh.SettingsLanguageSystem(), "locale")},
		{settingsRouteGeneral, "chatdir", m.ChatTitle(), m.ChatSettingsNote(),
			kw(en.ChatTitle(), zh.ChatTitle(), en.ChatChangeFolderButton(), zh.ChatChangeFolderButton(), "draft folder")},
		{settingsRouteGeneral, "cli", m.SettingsCLITitle(), m.SettingsCLINote(),
			kw(en.SettingsCLITitle(), zh.SettingsCLITitle(), "cli command path")},
		{settingsRouteGeneral, "restore", m.SettingsRestoreTitle(), m.SettingsRestoreNote(),
			kw(en.SettingsRestoreTitle(), zh.SettingsRestoreTitle(), en.SettingsRestoreAll(), zh.SettingsRestoreAll())},
		{settingsRouteGeneral, "close", m.SettingsCloseTitle(), m.SettingsCloseNote(),
			kw(en.SettingsCloseTitle(), zh.SettingsCloseTitle(), en.SettingsCloseConfirm(), zh.SettingsCloseConfirm())},
		{settingsRouteProfile, "profile", m.SettingsProfileTitle(), m.SettingsProfileNote(),
			kw(en.SettingsProfileTitle(), zh.SettingsProfileTitle(), en.SettingsProfileName(), zh.SettingsProfileName(), "avatar")},
		{settingsRouteAppearance, "theme", m.SettingsThemeTitle(), m.SettingsThemeNote(),
			kw(en.SettingsThemeTitle(), zh.SettingsThemeTitle(), en.SettingsThemeDark(), zh.SettingsThemeDark(), en.SettingsThemeLight(), zh.SettingsThemeLight(),
				en.SettingsThemePresets(), zh.SettingsThemePresets(), en.SettingsThemeSplitLabel(), zh.SettingsThemeSplitLabel(),
				en.SettingsThemeQuickPreview(), zh.SettingsThemeQuickPreview(), en.KeysSwitchThemeLabel(), zh.KeysSwitchThemeLabel(),
				en.SettingsThemeAlwaysDarkBadge(), zh.SettingsThemeAlwaysDarkBadge(),
				en.SettingsThemeImport(), zh.SettingsThemeImport(), en.SettingsThemeExport(), zh.SettingsThemeExport(), en.SettingsThemeNew(), zh.SettingsThemeNew(), en.SettingsThemeAccentLabel(), zh.SettingsThemeAccentLabel(),
				en.SettingsThemeMaterialLabel(), zh.SettingsThemeMaterialLabel(), en.SettingsThemeMaterialGlass(), zh.SettingsThemeMaterialGlass(),
				en.SettingsThemeSyncClaudeLabel(), zh.SettingsThemeSyncClaudeLabel(), en.ThemeEditorColorsTitle(), zh.ThemeEditorColorsTitle(),
				en.ThemeEditorSaveApply(), zh.ThemeEditorSaveApply(), "vibrancy glass claude custom editor create")},
		{settingsRouteAppearance, "interface", m.SettingsInterfaceTitle(), m.SettingsInterfaceNote(),
			kw(en.SettingsInterfaceTitle(), zh.SettingsInterfaceTitle(), en.SettingsFontSize(), zh.SettingsFontSize(), en.SettingsFontWeight(), zh.SettingsFontWeight(), en.SettingsIconSize(), zh.SettingsIconSize(), en.SettingsFontSmoothing(), zh.SettingsFontSmoothing())},
		{settingsRouteAppearance, "layout", m.SettingsWindowLayoutTitle(), m.SettingsFilesPanel(),
			kw(en.SettingsWindowLayoutTitle(), zh.SettingsWindowLayoutTitle(), en.SettingsFilesPanel(), zh.SettingsFilesPanel(), en.SettingsGitPlace(), zh.SettingsGitPlace(),
				en.SettingsPaneDensityLabel(), zh.SettingsPaneDensityLabel(), en.SettingsInactivePaneDimLabel(), zh.SettingsInactivePaneDimLabel(), "density dim split")},
		{settingsRouteTerminal, "termfont", m.SettingsTerminalTitle(), m.SettingsTerminalNote(),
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
		{settingsRouteLark, "lark", m.LarkTitle(), m.LarkNote(),
			kw(en.SettingsTabLark(), zh.SettingsTabLark(), en.LarkTitle(), zh.LarkTitle(), "lark feishu bot")},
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
		{settingsRouteNotify, "awake", m.SettingsAwakeTitle(), m.SettingsAwakeNote(),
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
	case settingsRouteLark:
		return m.SettingsTabLark()
	case settingsRouteLarkBot:
		return m.LarkEditBot()
	case settingsRouteLarkChat:
		return m.LarkEditChat()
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
func (a *app) settingsWindowView(c *ui.Context) {
	owner := a.windowOwner()
	owner.runPending()
	c.SetTheme(posseTheme(c.Theme().Dark))
	if c.Vibrancy() && normalizeThemeMaterial(owner.state.ThemeMaterial) != themeMaterialSolid {
		c.Root().Background(ui.Transparent)
	}
	c.PresentMenus(owner.presentMenu)

	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	sideBg, _, canvasBg := chromeColors(c, owner.state.ThemeMaterial)
	s := &owner.settings
	route := owner.settingsRoute()
	topTab := settingsTopTab(route)
	owner.setMobileVisible(route == settingsRouteMobile && strings.TrimSpace(s.search) == "")

	if owner.pressed(c, "editor.find") {
		s.focusSearch = true
	}
	if owner.pressed(c, "switchTheme") {
		owner.openThemePicker(themePickerHostSettings)
	}

	// 外层 Row 不铺底色，由左右两栏各自绘制 sideBg / canvasBg，避免开启玻璃材质时双层半透明叠加。
	ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
		// 左侧导航栏（sideBg + 右侧细线）
		ui.Column(c).Width(settingsSidebarWidth()).Shrink(0).Background(sideBg).
			BorderWidth(0, hairline, 0, 0).BorderColor(p.line).Children(func() {
			// 红绿灯拖拽占位区
			ui.Row(c).Height(titleHeight(c)).Shrink(0).DragWindow()

			// 全局设置搜索框
			ui.Column(c).Padding(0, 12, 8, 12).Shrink(0).Children(func() {
				box := ui.Row(c).Height(sz(30)).Padding(0, 4, 0, 8).Gap(6).Radius(rControl).Background(p.fill).AlignItems(ui.Center)
				var in ui.Element
				box.Children(func() {
					ui.Icon(c, iconSearch).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
					in = ui.TextInputBase(c.Key("settings-search"), &s.search).
						Placeholder(m.SettingsSearchPlaceholder()).Label(m.SettingsSearchPlaceholder()).
						FontSize(fsBody).Grow(1).Shrink(1).MinWidth(0)
					if s.focusSearch {
						in.Focus()
						s.focusSearch = false
					}
					if s.search != "" && iconButtonSized(c.Key("settings-search-clear"), iconClose, m.FieldClear(), compactBox(), smallIcon()).Shrink(0).Clicked() {
						s.search = ""
						in.Focus()
					}
				})
				fieldBorder(box, in.Focused(), p.fill, t.Focus)
			})

			// 侧栏滚动列表：顶部 Posse 服务摘要行 + 细线 + 统一间距的素雅单色分类
			ui.Scroll(c.Key("settings-sidebar-scroll")).Grow(1).MinHeight(0).Children(func() {
				ui.Column(c).Padding(0, 12, 16, 12).Gap(8).Children(func() {
					owner.settingsServiceHeroNav(c, topTab == settingsRouteAbout && strings.TrimSpace(s.search) == "")
					hline(c).Margin(0, 6)
					ui.Column(c.Key("settings-nav-list")).Gap(2).Children(func() {
						for _, item := range settingsNavItems {
							selected := item.id == topTab && strings.TrimSpace(s.search) == ""
							icon := func() { ui.Icon(c, item.icon).FontSize(iconSize).TextColor(t.Accent).Shrink(0) }
							if owner.navRowAt(c, "settings-nav:"+item.id, selected, icon, item.label(m), "", "", nil).Clicked() {
								owner.navigateSettings(item.id)
							}
						}
					})
				})
			})
		})

		// 右侧主内容区
		ui.Column(c).Grow(1).Shrink(1).Basis(0).MinWidth(0).Background(canvasBg).Children(func() {
			owner.settingsDetailHeader(c, route)

			ui.Scroll(c.Key("settings-body:" + route + ":" + strings.TrimSpace(s.search))).Grow(1).MinHeight(0).Children(func() {
				ui.Column(c).Padding(16, 24, 24, 24).AlignItems(ui.Center).Children(func() {
					ui.Column(c).WidthPercent(100).MaxWidth(settingsContentMaxWidth()).Gap(20).Children(func() {
						if q := strings.TrimSpace(s.search); q != "" {
							owner.settingsSearchView(c, q)
							return
						}
						switch route {
						case settingsRouteAbout:
							owner.settingsServicePage(c)
						case settingsRouteGeneral:
							owner.settingsGeneralPage(c)
						case settingsRouteProfile:
							owner.settingsProfilePage(c)
						case settingsRouteAppearance:
							owner.settingsAppearancePage(c)
						case settingsRouteTerminal:
							owner.settingsTerminalPage(c)
						case settingsRouteAgent:
							owner.settingsAgentPage(c)
						case settingsRouteKeys:
							owner.keySettings(c)
						case settingsRoutePlugins:
							owner.pluginSettings(c)
						case settingsRouteLark:
							owner.larkSettings(c)
						case settingsRouteLarkBot:
							owner.larkBotSubpage(c)
						case settingsRouteLarkChat:
							owner.larkChatSubpage(c)
						case settingsRouteMobile:
							owner.settingsMobilePage(c)
						case settingsRouteNotify:
							owner.settingsNotifyPage(c)
						default:
							owner.settingsGeneralPage(c)
						}
					})
				})
			})
		})
	})

	owner.pluginSettingsDialogs(c)
	owner.themePickerDialog(c, themePickerHostSettings)
	owner.themeEditorDialog(c)
	owner.settingsConfirmDialog(c)
	owner.sysMenuView(c)
}

// settingsServiceHeroNav 渲染侧栏顶部的 Posse 服务状态行（App Icon + 实时状态圆点与副标题）。
func (a *app) settingsServiceHeroNav(c *ui.Context, selected bool) {
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	v := a.upd.view()
	d := a.daemon
	stale := d.Pid != 0 && d.Build != daemon.Build

	subColor := settingsServiceSubColor(c, selected)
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
		c.After(time.Minute)
		dotColor = p.sage
		sub = m.SettingsServiceRunning(agoInline(m, d.StartedAt))
	}

	row := ui.Row(c.Key("settings-nav:about")).Padding(8, 8).Gap(8).Radius(rControl).
		AlignItems(ui.Center).Role(ui.RoleTab).Checked(selected).AccessSelected(selected).Label(m.SettingsTabService())
	settingsServiceHeroRow(c, row, selected)
	titleWeight := fwMedium
	if selected {
		titleWeight = fwBold
	}
	dotSz := settingsServiceDotSize()
	row.Children(func() {
		badgeSz := settingsHeroBadgeSize()
		badgeRadius := badgeSz * 0.24
		ui.Box(c).Size(badgeSz, badgeSz).Shrink(0).Children(func() {
			if img := posseAppIconImage(); img != nil {
				ui.Image(c, img).Size(badgeSz, badgeSz).Fit(ui.Cover).Radius(badgeRadius)
				imageOutline(c, badgeRadius)
			} else {
				tile(c, iconTerminal, badgeSz, p.tint, t.Accent)
			}
		})
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, m.SettingsTabService()).FontSize(fsBody).FontWeight(titleWeight).TextColor(t.Text).MaxLines(1)
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Size(dotSz, dotSz).Radius(full(dotSz)).Background(dotColor).Shrink(0)
				ui.Text(c, sub).FontSize(fsSmall).TextColor(subColor).MaxLines(1).Shrink(1)
			})
		})
	})
	if row.Clicked() {
		a.navigateSettings(settingsRouteAbout)
	}
}

// settingsDetailHeader 渲染右侧顶栏：< | > 历史胶囊、标题/面包屑以及上下文操作按钮。
func (a *app) settingsDetailHeader(c *ui.Context, route string) {
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	s := &a.settings

	// 顶栏复用外层 canvasBg，避免在玻璃材质下与右侧主栏叠加第二层半透明底色。
	ui.Row(c).Height(settingsHeaderHeight()).Shrink(0).Padding(0, 20).Gap(12).
		BorderWidth(0, 0, hairline, 0).BorderColor(p.line).
		AlignItems(ui.Center).DragWindow().Children(func() {
		// < | > 历史导航胶囊
		settingsHistoryPill(c).Children(func() {
			canBack := a.settingsCanBack()
			backColor := t.Text
			if !canBack {
				backColor = p.faint
			}
			backBtn := ui.ButtonBase(c.Key("settings-back")).Size(buttonBox(), buttonBox()).
				Radius(full(buttonBox())).Center().Label(m.SettingsBack()).Tooltip(m.SettingsBack()).Disabled(!canBack)
			if canBack && backBtn.Hovered() {
				backBtn.Background(p.wash)
			}
			backBtn.Children(func() { ui.Icon(c, iconChevronLeft).FontSize(smallIcon()).TextColor(backColor) })
			if backBtn.Clicked() && canBack {
				a.settingsBack()
			}

			vline(c).Height(smallIcon())

			canFwd := a.settingsCanForward()
			fwdColor := t.Text
			if !canFwd {
				fwdColor = p.faint
			}
			fwdBtn := ui.ButtonBase(c.Key("settings-fwd")).Size(buttonBox(), buttonBox()).
				Radius(full(buttonBox())).Center().Label(m.SettingsForward()).Tooltip(m.SettingsForward()).Disabled(!canFwd)
			if canFwd && fwdBtn.Hovered() {
				fwdBtn.Background(p.wash)
			}
			fwdBtn.Children(func() { ui.Icon(c, iconChevron).FontSize(smallIcon()).TextColor(fwdColor) })
			if fwdBtn.Clicked() && canFwd {
				a.settingsForward()
			}
		})

		// 标题或二级钻取面包屑
		ui.Row(c).Grow(1).Shrink(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			if q := strings.TrimSpace(s.search); q != "" {
				titleText(c, m.SettingsSearchPlaceholder(), fsTitle).MaxLines(1)
				return
			}
			if parent, _, isSub := strings.Cut(route, "/"); isSub {
				crumb := ui.ButtonBase(c.Key("settings-crumb")).Padding(2, 4).Radius(rSmall).Label(settingsRouteTitle(m, parent))
				if crumb.Hovered() {
					crumb.Background(p.wash)
				}
				crumb.Children(func() {
					ui.Text(c, settingsRouteTitle(m, parent)).FontSize(fsBody).TextColor(t.TextMuted).SingleLine()
				})
				if crumb.Clicked() {
					a.navigateSettings(parent)
				}
				ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
				subTitle := settingsRouteTitle(m, route)
				if route == settingsRouteLarkBot && strings.TrimSpace(a.lark.draft.Name) != "" {
					subTitle = a.lark.draft.Name
				} else if route == settingsRouteLarkChat && strings.TrimSpace(a.lark.chatDraft.Name) != "" {
					subTitle = a.lark.chatDraft.Name
				}
				titleText(c, subTitle, fsTitle).MaxLines(1)
				return
			}
			titleText(c, settingsRouteTitle(m, route), fsTitle).MaxLines(1)
		})

		// 上下文右侧动作
		if strings.TrimSpace(s.search) != "" {
			return
		}
		switch route {
		case settingsRouteKeys:
			if len(a.state.Keys) > 0 && pressable(textButton(c.Key("hdr-keys-reset"), m.KeysResetAll())).Clicked() {
				a.state.Keys = nil
				a.keysVer++
				a.keyRec = nil
				a.saveState()
				a.refreshMenu()
				a.windowOwner().syncGlobalShortcuts()
			}
		case settingsRoutePlugins:
			if iconButton(c.Key("hdr-plug-reload"), iconRefresh, m.PluginsReload()).Tooltip(m.PluginsReload()).Clicked() {
				a.loadPluginsAndThemes()
				a.refreshPluginStatuses()
			}
			if pressable(accentButton(c.Key("hdr-plug-add"), m.PluginsAddBtn())).Clicked() {
				a.plugins.addDlg = &pluginAddDialog{}
			}
		case settingsRouteLark:
			if iconButton(c.Key("hdr-lark-refresh"), iconRefresh, m.LarkRefresh()).Tooltip(m.LarkRefresh()).Clicked() {
				a.loadLark()
			}
			if pressable(accentButton(c.Key("hdr-lark-add"), m.LarkAddBot())).Clicked() {
				a.startNewLarkBot()
			}
		}
	})
}

func (a *app) startNewLarkBot() {
	l := &a.lark
	defProfile := ""
	if len(l.profiles) > 0 {
		defProfile = l.profiles[0].Name
	}
	defWS := ""
	if len(a.workspaces) > 0 {
		defWS = a.workspaces[0].ID
	}
	a.openLarkBotEditor(lark.BotConfig{
		Profile:        defProfile,
		Name:           defProfile,
		WorkspaceID:    defWS,
		Agent:          "antigravity",
		PermissionMode: lark.PermAsk,
		TriggerPolicy:  lark.TriggerSelf,
		Enabled:        true,
	})
}

func (a *app) settingsSearchView(c *ui.Context, q string) {
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	lq := strings.ToLower(q)
	var hits []settingsSearchEntry
	for _, item := range settingsSearchCatalog(m) {
		hay := strings.ToLower(item.title + " " + item.desc + " " + item.kw + " " + settingsRouteTitle(m, item.route))
		if strings.Contains(hay, lq) {
			hits = append(hits, item)
		}
	}
	if len(hits) == 0 {
		settingsGroupCard(c).Padding(24).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.SettingsSearchEmpty()).FontSize(fsBody).TextColor(t.TextMuted)
		})
		return
	}
	settingsSection(c, m.SettingsSearchMatches(len(hits)), "", nil, func() {
		for i, h := range hits {
			if i > 0 {
				settingsDivider(c)
			}
			entry := h
			row := ui.Row(c.Key("search-hit:"+entry.rowID)).MinHeight(settingsRowMinHeight()).Padding(8, cardPad).Gap(12).
				AlignItems(ui.Center).Role(ui.RoleButton).Label(entry.title)
			if row.Hovered() {
				row.Background(p.wash)
			}
			row.Children(func() {
				ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, entry.title).FontSize(fsBody).FontWeight(fwMedium).MaxLines(1)
					if entry.desc != "" {
						ui.Text(c, entry.desc).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1)
					}
				})
				ui.Box(c).Padding(2, 8).Radius(rSmall).Background(p.fill).Shrink(0).Children(func() {
					ui.Text(c, settingsRouteTitle(m, entry.route)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
				})
				ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
			})
			if row.Clicked() {
				a.navigateSettings(entry.route)
			}
		}
	})
}

// settingsSection 渲染 Rex 风格 Grouped Form：卡片外侧上方标题、圆角卡片容器与卡片外侧下方脚注。
func settingsSection(c *ui.Context, title, foot string, rightAction func(), body func()) {
	t := c.Theme()
	ui.Column(c).Gap(6).Children(func() {
		if title != "" || rightAction != nil {
			ui.Row(c).Padding(0, 6).Gap(8).AlignItems(ui.Center).Children(func() {
				if title != "" {
					ui.Text(c, title).FontSize(fsBody).FontWeight(fwBold).Grow(1).Shrink(1)
				} else {
					ui.Spacer(c)
				}
				if rightAction != nil {
					rightAction()
				}
			})
		}
		settingsGroupCard(c).Children(body)
		if foot != "" {
			ui.Text(c, foot).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5).Padding(2, 6, 0, 6).Wrap()
		}
	})
}

// settingsDivider 是 Grouped Form 卡片内两行之间的缩进细线。
func settingsDivider(c *ui.Context) {
	hline(c).Margin(0, cardPad)
}

// settingsFormRow 是 Grouped Form 里的标准一行（左侧标题+可选副标题，右侧控件）。
func settingsFormRow(c *ui.Context, label, desc string, right func()) {
	t := c.Theme()
	ui.Row(c).MinHeight(settingsRowMinHeight()).Padding(8, cardPad).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, label).FontSize(fsBody).Wrap()
			if desc != "" {
				ui.Text(c, desc).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45).Wrap()
			}
		})
		if right != nil {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(right)
		}
	})
}

// settingsCompactStepper 用于 4 列排版条中的紧凑步进器（− 值 +，带恢复默认提示）。
func settingsCompactStepper(c *ui.Context, key, label, value string, isDefault bool, step func(d int), reset func()) {
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	ui.Column(c.Key(key)).Grow(1).Shrink(1).Basis(0).MinWidth(0).Padding(8, 12).Gap(6).Children(func() {
		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Text(c, label).FontSize(fsSmall).TextColor(t.TextMuted).Grow(1).Shrink(1).MaxLines(1)
			if !isDefault && reset != nil {
				rb := ui.ButtonBase(c.Key("rst")).Padding(0, 4).Radius(rSmall).Label(m.FontsResetWhat(label))
				if rb.Hovered() {
					rb.Background(p.wash)
				}
				rb.Children(func() { ui.Text(c, m.CommonDefault()).FontSize(fsSmall).TextColor(t.Accent).SingleLine() })
				if rb.Clicked() {
					reset()
				}
			}
		})
		ui.Row(c).Height(sz(28)).Radius(rControl).Background(p.fill).AlignItems(ui.Center).Children(func() {
			dec := ui.ButtonBase(c.Key("dec")).Size(sz(26), sz(28)).Radius(rControl).Center().Label(m.FontsDecrease(label))
			if dec.Hovered() {
				dec.Background(p.wash)
			}
			dec.Children(func() { ui.Text(c, "−").FontSize(fsBody).TextColor(t.TextMuted) })
			if dec.Clicked() {
				step(-1)
			}

			ui.Box(c).Grow(1).Shrink(1).MinWidth(0).Center().Children(func() {
				ui.Text(c, value).FontSize(fsSmall).FontWeight(fwMedium).FontFeatures("tnum").SingleLine()
			})

			inc := ui.ButtonBase(c.Key("inc")).Size(sz(26), sz(28)).Radius(rControl).Center().Label(m.FontsIncrease(label))
			if inc.Hovered() {
				inc.Background(p.wash)
			}
			inc.Children(func() { ui.Text(c, "+").FontSize(fsBody).TextColor(t.TextMuted) })
			if inc.Clicked() {
				step(1)
			}
		})
	})
}

func themeOptionName(zh bool, o pluginThemeOption) string {
	if zh && o.NameZh != "" {
		return o.NameZh
	}
	return cmp.Or(o.Name, o.ID)
}
