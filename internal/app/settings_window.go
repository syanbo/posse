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
	"github.com/kubai087/kubai-icons/packages/mygo/line"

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
	settingsRouteAbout         = "about"
	settingsRouteGeneral       = "general"
	settingsRouteProfile       = "profile"
	settingsRouteAppearance    = "appearance"
	settingsRouteTerminal      = "terminal"
	settingsRouteAgent         = "agent"
	settingsRouteBuiltinSkills = "builtin-skills"
	settingsRouteKeys          = "keys"
	settingsRoutePlugins       = "plugins"
	settingsRouteMobile        = "mobile"
	settingsRouteNotify        = "notify"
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

	sidebarScroll ui.ScrollState
	bodyScroll    keyedScroll

	confirming   bool
	confirmTitle string
	confirmBody  string
	confirmVerb  string
	confirmDo    func()

	sysMenu sysMenu
}

type settingsNavItem struct {
	id    string
	label func(locales.Messages) string
	icon  *line.Icon
}

// settingsNavItems 是独立设置窗口左侧的分类列表（顶部另有 Posse 服务摘要行，经细线分隔后以统一间距排列）。
var settingsNavItems = []settingsNavItem{
	{settingsRouteGeneral, locales.Messages.SettingsTabGeneral, line.Settings()},
	{settingsRouteAgent, locales.Messages.SettingsTabAgent, line.CPU()},
	{settingsRouteBuiltinSkills, locales.Messages.SettingsTabBuiltinSkills, line.Sparkles()},
	{settingsRouteProfile, locales.Messages.SettingsTabProfile, line.Users()},
	{settingsRouteAppearance, locales.Messages.SettingsTabAppearance, line.Palette()},
	{settingsRouteTerminal, locales.Messages.SettingsTabTerminal, line.Terminal()},
	{settingsRouteKeys, locales.Messages.SettingsTabKeys, line.Keyboard()},
	{settingsRoutePlugins, locales.Messages.SettingsTabPlugins, line.Puzzle()},
	{settingsRouteMobile, locales.Messages.MobileTitle, line.Smartphone()},
	{settingsRouteNotify, locales.Messages.SettingsTabNotify, line.Bell()},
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
	owner.invalidateWin(owner.settings.win)
}

func (a *app) invalidateAllWindows() {
	owner := a.windowOwner()
	owner.invalidateWin(owner.win)
	if owner.settings.win != nil {
		owner.invalidateWin(owner.settings.win)
	}
	if owner.rolesWin.win != nil {
		owner.invalidateWin(owner.rolesWin.win)
	}
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.win != nil {
			owner.invalidateWin(slot.win)
		}
	}
	for _, dw := range owner.deskViewers {
		if dw != nil && dw.win != nil {
			dw.invalidate()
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

func (a *app) stepSettingsHistory(delta int) {
	owner := a.windowOwner()
	s := &owner.settings
	next := s.histIdx + delta
	if next < 0 || next >= len(s.history) {
		return
	}
	s.histIdx = next
	s.route = s.history[s.histIdx]
	s.search = ""
	owner.syncSettingsRouteSideEffects(s.route)
	owner.invalidateWin(owner.settings.win)
}

func (a *app) settingsBack()    { a.stepSettingsHistory(-1) }
func (a *app) settingsForward() { a.stepSettingsHistory(1) }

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
		owner.invalidateWin(s.win)
		owner.invalidateWin(owner.win)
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
		owner.invalidateWin(win)
	})
	win.OnRestore(func() {
		s.open = true
		owner.invalidateWin(win)
	})
	win.OnFocus(func() {
		s.focused = true
		s.blurAt = time.Time{}
		owner.refreshCLIInfo()
		owner.invalidateWin(win)
	})
	win.OnBlur(func() {
		s.focused = false
		s.blurAt = time.Now()
		owner.keyRec = nil
	})
	win.OnClosed(func() {
		owner.resetSettingsWindowState(true)
	})
	if !owner.screenSaverBlocking() {
		s.hiddenBySS = false
		win.Show()
		win.Focus()
	} else {
		s.hiddenBySS = true
	}
	owner.invalidateWin(owner.win)
}

func (a *app) resetSettingsWindowState(closeEditor bool) {
	owner := a.windowOwner()
	s := &owner.settings
	s.win = nil
	s.open = false
	s.focused = false
	s.blurAt = time.Time{}
	s.hiddenBySS = false
	s.confirming = false
	s.confirmDo = nil
	s.sysMenu.close()
	owner.keyRec = nil
	owner.lark.editing = false
	owner.lark.chatEditing = false
	owner.setMobileVisible(false)
	if owner.themePick.open && owner.themePick.host == themePickerHostSettings {
		owner.cancelThemePicker()
	}
	if closeEditor && owner.themeEdit.open {
		owner.closeThemeEditor()
	}
	owner.invalidateWin(owner.win)
}

func (a *app) closeSettingsWindow() {
	owner := a.windowOwner()
	win := owner.settings.win
	owner.resetSettingsWindowState(false)
	if win != nil {
		win.Close()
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
	owner := a.windowOwner()
	s := &owner.settings
	openSig := owner.dialogOpenCondSig(func() bool {
		owner.sigs.settingsSig().Get()
		return s.confirming
	}, func() {
		s.confirming = false
		s.confirmDo = nil
	})
	ui.Dialog(openSig, func(panel ui.Element) {
		panel.Key("settings-confirm")
		owner.reactiveOn((*appSignals).settingsSig, func() {
			if !s.confirming {
				return
			}
			m := L()
			ui.Column().Style(style.Width(sz(380)), style.Gap(12)).Children(func() {
				titleText(s.confirmTitle, fsTitle)
				if s.confirmBody != "" {
					bodyText(s.confirmBody, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
				}
				dialogFooter(m.CommonCancel(), func() {
					s.confirming = false
					s.confirmDo = nil
					openSig.Set(false)
					owner.markSettingsDirty()
				}, func() {
					pressable(accentButton(s.confirmVerb)).OnClick(func() {
						do := s.confirmDo
						s.confirming = false
						s.confirmDo = nil
						openSig.Set(false)
						owner.markDirty()
						if do != nil {
							do()
						}
					})
				})
			})
		})
	})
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
		{settingsRouteGeneral, "worktreedir", m.WorktreeDirTitle(), m.WorktreeDirSettingsNote(),
			kw(en.WorktreeDirTitle(), zh.WorktreeDirTitle(), en.WorktreeDirSettingsNote(), zh.WorktreeDirSettingsNote(), en.ChatChangeFolderButton(), zh.ChatChangeFolderButton(), "worktree worktrees git folder directory")},
		{settingsRouteGeneral, "cli", m.SettingsCLITitle(), m.SettingsCLIUsage("posse"),
			kw(en.SettingsCLITitle(), zh.SettingsCLITitle(), "cli command path")},
		{settingsRouteGeneral, "restore", m.SettingsRestoreTitle(), m.SettingsRestoreNote(),
			kw(en.SettingsSessionBehaviorTitle(), zh.SettingsSessionBehaviorTitle(), en.SettingsRestoreTitle(), zh.SettingsRestoreTitle(), en.SettingsRestoreAll(), zh.SettingsRestoreAll())},
		{settingsRouteGeneral, "close", m.SettingsCloseTitle(), m.SettingsCloseNote(),
			kw(en.SettingsSessionBehaviorTitle(), zh.SettingsSessionBehaviorTitle(), en.SettingsCloseTitle(), zh.SettingsCloseTitle(), en.SettingsCloseConfirm(), zh.SettingsCloseConfirm())},
		{settingsRouteProfile, "profile", m.SettingsProfileTitle(), m.SettingsProfileNote(),
			kw(en.SettingsProfileTitle(), zh.SettingsProfileTitle(), en.SettingsProfileName(), zh.SettingsProfileName(), "avatar")},
		{settingsRouteProfile, "profile-style", m.SettingsStyleTitle(), m.SettingsStyleNote(),
			kw(en.SettingsStyleTitle(), zh.SettingsStyleTitle(), en.SettingsStyleNote(), zh.SettingsStyleNote(), en.SettingsStyleFileLabel(), zh.SettingsStyleFileLabel(), en.SettingsStyleCheckerLabel(), zh.SettingsStyleCheckerLabel(), "chat-style stop-slop tone writing style")},
		{settingsRouteAppearance, "theme", m.SettingsThemeTitle(), m.SettingsThemePresets(),
			kw(en.SettingsThemeTitle(), zh.SettingsThemeTitle(), en.SettingsThemeDark(), zh.SettingsThemeDark(), en.SettingsThemeLight(), zh.SettingsThemeLight(),
				en.SettingsThemePresets(), zh.SettingsThemePresets(), en.SettingsThemeSplitLabel(), zh.SettingsThemeSplitLabel(),
				en.SettingsThemeQuickPreview(), zh.SettingsThemeQuickPreview(), en.KeysSwitchThemeLabel(), zh.KeysSwitchThemeLabel(),
				en.SettingsThemeAlwaysDarkBadge(), zh.SettingsThemeAlwaysDarkBadge(),
				en.SettingsThemeImport(), zh.SettingsThemeImport(), en.SettingsThemeExport(), zh.SettingsThemeExport(), en.SettingsThemeNew(), zh.SettingsThemeNew(), en.SettingsThemeAccentLabel(), zh.SettingsThemeAccentLabel(),
				en.SettingsThemeMaterialLabel(), zh.SettingsThemeMaterialLabel(), en.SettingsThemeMaterialGlass(), zh.SettingsThemeMaterialGlass(),
				en.SettingsThemeSyncClaudeLabel(), zh.SettingsThemeSyncClaudeLabel(), en.ThemeEditorColorsTitle(), zh.ThemeEditorColorsTitle(),
				en.ThemeEditorSaveApply(), zh.ThemeEditorSaveApply(), "vibrancy glass claude ghostty custom editor create")},
		{settingsRouteAppearance, "interface", m.SettingsInterfaceTitle(), "",
			kw(en.SettingsInterfaceTitle(), zh.SettingsInterfaceTitle(), en.SettingsFontSize(), zh.SettingsFontSize(), en.SettingsFontWeight(), zh.SettingsFontWeight(),
				en.SettingsBoldWeight(), zh.SettingsBoldWeight(), en.SettingsUIFont(), zh.SettingsUIFont(), en.SettingsUIFontGeist(), zh.SettingsUIFontGeist(),
				en.SettingsUIFontSystem(), zh.SettingsUIFontSystem(), en.SettingsIconSize(), zh.SettingsIconSize(), en.SettingsFontSmoothing(), zh.SettingsFontSmoothing())},
		{settingsRouteAppearance, "layout", m.SettingsWindowLayoutTitle(), m.SettingsFilesPanel(),
			kw(en.SettingsWindowLayoutTitle(), zh.SettingsWindowLayoutTitle(), en.SettingsFilesPanel(), zh.SettingsFilesPanel(), en.SettingsGitPlace(), zh.SettingsGitPlace(),
				en.SettingsPaneDensityLabel(), zh.SettingsPaneDensityLabel(), en.SettingsInactivePaneDimLabel(), zh.SettingsInactivePaneDimLabel(),
				en.SettingsProjectMeta(), zh.SettingsProjectMeta(), en.SettingsWorkspaceMeta(), zh.SettingsWorkspaceMeta(), "density dim split sidebar branch meta")},
		{settingsRouteTerminal, "termfont", m.SettingsTerminalTitle(), "",
			kw(en.SettingsTerminalTitle(), zh.SettingsTerminalTitle(), en.SettingsTerminalFont(), zh.SettingsTerminalFont(), en.SettingsLineHeight(), zh.SettingsLineHeight())},
		{settingsRouteTerminal, "termlink", m.SettingsTerminalInteractionTitle(), m.SettingsCopyOnSelect(),
			kw(en.SettingsTerminalInteractionTitle(), zh.SettingsTerminalInteractionTitle(), en.SettingsCopyOnSelect(), zh.SettingsCopyOnSelect(),
				en.SettingsTerminalInlineImages(), zh.SettingsTerminalInlineImages(), en.SettingsLinkTitle(), zh.SettingsLinkTitle(),
				en.SettingsLinkClickOpens(), zh.SettingsLinkClickOpens(), en.SettingsLinkSwapSystem(), zh.SettingsLinkSwapSystem(), "kitty image graphics link")},
		{settingsRouteTerminal, "editorfont", m.SettingsEditorTitle(), m.SettingsEditorNote(),
			kw(en.SettingsEditorTitle(), zh.SettingsEditorTitle(), en.SettingsEditorFont(), zh.SettingsEditorFont(), "markdown diff")},
		{settingsRouteTerminal, "autosave", m.SettingsAutoSaveTitle(), m.SettingsAutoSaveEnableNote(),
			kw(en.SettingsAutoSaveTitle(), zh.SettingsAutoSaveTitle(), en.SettingsAutoSaveEnable(), zh.SettingsAutoSaveEnable(), en.SettingsAutoSaveOnBlur(), zh.SettingsAutoSaveOnBlur(), en.SettingsAutoSaveOnIdle(), zh.SettingsAutoSaveOnIdle(), "autosave auto save delay idle")},
		{settingsRouteAgent, "agents", m.SettingsAgentsTitle(), m.SettingsAgentsNote(),
			kw(en.SettingsAgentsTitle(), zh.SettingsAgentsTitle(), "claude codex antigravity grok agy opencode")},
		{settingsRouteAgent, "default-session-view", m.SettingsDefaultSessionViewLabel(), m.SettingsDefaultSessionViewNote(),
			kw(en.SettingsDefaultSessionViewLabel(), zh.SettingsDefaultSessionViewLabel(),
				en.SettingsDefaultSessionViewNote(), zh.SettingsDefaultSessionViewNote(),
				en.CardViewTabTerminal(), zh.CardViewTabTerminal(),
				en.CardViewTabChat(), zh.CardViewTabChat(),
				"default session view chat terminal conversation")},
		{settingsRouteAgent, "permission", m.SettingsPermissionTitle(), m.SettingsPermissionNote(),
			kw(en.SettingsPermissionTitle(), zh.SettingsPermissionTitle(), en.SettingsPermissionAsk(), zh.SettingsPermissionAsk(), en.SettingsPermissionSkip(), zh.SettingsPermissionSkip())},
		{settingsRouteAgent, "history-recall", m.SettingsHistoryRecallTitle(), m.SettingsHistoryRecallNote(),
			kw(en.SettingsHistoryRecallTitle(), zh.SettingsHistoryRecallTitle(), en.SettingsHistoryRecallEnable(), zh.SettingsHistoryRecallEnable(), "history recall memory read brief")},
		{settingsRouteAgent, "usage", m.UsageTitle(), "",
			kw(en.UsageTitle(), zh.UsageTitle(), en.UsageShowLabel(), zh.UsageShowLabel(), en.UsageCompactLabel(), zh.UsageCompactLabel(),
				en.UsageGrokQuery(), zh.UsageGrokQuery(), en.UsageCodexQuery(), zh.UsageCodexQuery(), "plan quota claude grok codex antigravity")},
		{settingsRouteBuiltinSkills, "builtin-skills", m.BuiltinSkillsCoreTitle(), m.BuiltinSkillsCoreNote(),
			kw(en.SettingsTabBuiltinSkills(), zh.SettingsTabBuiltinSkills(), en.BuiltinSkillsCoreTitle(), zh.BuiltinSkillsCoreTitle(),
				en.BuiltinSkillsSyncTitle(), zh.BuiltinSkillsSyncTitle(), en.BuiltinSkillsPluginTitle(), zh.BuiltinSkillsPluginTitle(),
				"skill skills posse-tasks posse-rename posse-cli symlink claude antigravity")},
		{settingsRouteKeys, "keys", m.SettingsTabKeys(), m.KeysDoubleShift(),
			kw(en.SettingsTabKeys(), zh.SettingsTabKeys(), en.KeysDoubleShift(), zh.KeysDoubleShift(), "shortcut keymap")},
		{settingsRoutePlugins, "plugins", m.PluginsInstalledTitle(), m.PluginsInstalledNote(),
			kw(en.SettingsTabPlugins(), zh.SettingsTabPlugins(), en.PluginsInstalledTitle(), zh.PluginsInstalledTitle(), "android ios")},
		{settingsRoutePlugins, "scripts", m.PluginsScriptsTitle(), m.PluginsScriptsNote(),
			kw(en.PluginsScriptsTitle(), zh.PluginsScriptsTitle(), "script shell")},
		{settingsRouteMobile, "mobile-pair", m.MobilePairTitle(), "",
			kw(en.MobileTitle(), zh.MobileTitle(), en.MobilePairTitle(), zh.MobilePairTitle(), en.MobileAddressTitle(), zh.MobileAddressTitle(), "mobile phone qr pair")},
		{settingsRouteMobile, "mobile-direct", m.DirectCardTitle(), m.DirectCardFingerprint(),
			kw(en.MobileTitle(), zh.MobileTitle(), en.DirectCardTitle(), zh.DirectCardTitle(), en.DirectCardFingerprint(), zh.DirectCardFingerprint(),
				en.DirectCardPeersHeading(), zh.DirectCardPeersHeading(), "direct quic mdns ed25519 fingerprint lan mac ssh")},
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
			kw(en.ScreenSaverTitle(), zh.ScreenSaverTitle(), en.ScreenSaverRemoteUnlock(), zh.ScreenSaverRemoteUnlock(),
				en.ScreenSaverRelockOnDisconnect(), zh.ScreenSaverRelockOnDisconnect(), en.ScreenSaverUnlockPassword(), zh.ScreenSaverUnlockPassword(),
				en.ScreenSaverAuto(), zh.ScreenSaverAuto(), en.ScreenSaverIdle(), zh.ScreenSaverIdle(),
				en.ScreenSaverStyle(), zh.ScreenSaverStyle(), en.ScreenSaverStyleBlack(), zh.ScreenSaverStyleBlack(),
				en.ScreenSaverStyleClock(), zh.ScreenSaverStyleClock(), "lock clock black")},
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
	case settingsRouteBuiltinSkills:
		return m.SettingsTabBuiltinSkills()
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
	s := &owner.settings
	c.PresentMenus(s.sysMenu.present)
	applyPosseThemes(c)
	owner.runPending()
	ui.Watch(owner.sigs.settingsSig().Get, func(_, _ uint64) {
		applyPosseThemes(c)
		owner.runPending()
	})
	owner.bindShortcut("editor.find", func() {
		s.focusSearch = true
		owner.markSettingsDirty()
	})
	owner.bindShortcut("switchTheme", func() {
		owner.openThemePicker(themePickerHostSettings)
	})

	syncBg := func() {
		if c.Vibrancy().Get() && normalizeThemeMaterial(owner.state.ThemeMaterial) != themeMaterialSolid {
			c.Root().Style(style.Background(style.Transparent))
		}
	}
	syncBg()
	ui.Watch(owner.sigs.settingsSig().Get, func(_, _ uint64) { syncBg() })

	sideBgFn := func() style.Color {
		owner.sigs.settingsSig().Get()
		c.Vibrancy().Get()
		bg, _, _ := chromeColors(owner.state.ThemeMaterial)
		return bg
	}
	canvasBgFn := func() style.Color {
		owner.sigs.settingsSig().Get()
		c.Vibrancy().Get()
		_, _, bg := chromeColors(owner.state.ThemeMaterial)
		return bg
	}
	lineColorFn := func() style.Color {
		owner.sigs.settingsSig().Get()
		return colors(curTheme()).line
	}

	type settingsSearchKey struct {
		theme  *ui.Theme
		locale string
	}

	// 外层 Row 不铺底色，由左右两栏各自绘制 sideBg / canvasBg，避免开启玻璃材质时双层半透明叠加。
	ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch)).Children(func() {
		// 左侧导航栏（sideBg + 右侧细线）：搜索框持久挂载不随 settingsSig 重建，输入仅刷设置窗不波及主窗。
		ui.Column().Style(style.Width(settingsSidebarWidth()), style.NoShrink(true), style.Background(sideBgFn), style.BorderColor(lineColorFn), style.BorderWidth(0, hairline, 0, 0)).Children(func() {
			// 红绿灯拖拽占位区
			ui.Row().Style(style.Height(titleHeight()), style.NoShrink(true)).DragWindow()

			// 全局设置搜索框
			ui.Column().Style(style.Padding(0, 12, 8, 12), style.NoShrink(true)).Children(func() {
				ui.DynamicOn(func() settingsSearchKey {
					owner.sigs.settingsSig().Get()
					return settingsSearchKey{theme: curTheme(), locale: c.Locale()}
				}, func(settingsSearchKey) {
					_, p := curPalette()
					m := L()
					box := ui.Row().Style(style.Height(sz(30)), style.Padding(0, 4, 0, 8), style.Gap(6), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center))
					fieldBorder(box, false, p.fill, style.Palette.Focus)
					searchSig := ptrSignal(&s.search, owner.markSettingsDirty)
					var in *ui.TextInputElement
					box.Children(func() {
						styledIcon(iconSearch, fsSmall, p.faint)
						in = ui.TextInputBase(searchSig).Placeholder(m.SettingsSearchPlaceholder())
						in.Element.Key("settings-search").Label(m.SettingsSearchPlaceholder()).
							Style(style.FontSize(fsBody), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						if s.focusSearch {
							in.AutoFocus()
							s.focusSearch = false
						}
						ui.Show(func() bool { return searchSig.Get() != "" }, func() {
							iconButtonSized(iconClose, m.FieldClear(), compactBox(), smallIcon()).Style(style.NoShrink(true)).OnClick(func() {
								s.search = ""
								searchSig.Set("")
								s.focusSearch = true
								owner.markSettingsDirty()
							})
						})
					})
					ui.Watch(owner.sigs.settingsSig().Get, func(_, _ uint64) {
						if searchSig.Peek() != s.search {
							searchSig.Set(s.search)
						}
						if s.focusSearch && in != nil {
							s.focusSearch = false
							in.Focus()
						}
					})
				})
			})

			owner.reactiveOn((*appSignals).settingsSig, func() {
				m := L()
				route := owner.settingsRoute()
				topTab := settingsTopTab(route)
				// 侧栏滚动列表：顶部 Posse 服务摘要行 + 细线 + 统一间距的素雅单色分类
				ui.ScrollView().Key("settings-sidebar-scroll").TrackScroll(&s.sidebarScroll).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
					ui.Column().Style(style.Padding(0, 12, 16, 12), style.Gap(8)).Children(func() {
						owner.settingsServiceHeroNav(topTab == settingsRouteAbout && strings.TrimSpace(s.search) == "")
						hline().Style(style.Margin(0, 6))
						ui.Column().Key("settings-nav-list").Style(style.Gap(2)).Children(func() {
							for _, item := range settingsNavItems {
								it := item
								selected := it.id == topTab && strings.TrimSpace(s.search) == ""
								var rowHover bool
								var iconEl ui.Element
								tr := settingsNavTrigger(it.id)
								icon := func() {
									iconEl = kubaiLineNavIcon(it.icon, iconSize, selected, func() bool { return rowHover }, tr)
								}
								row := owner.navRowAt("settings-nav:"+it.id, selected, icon, it.label(m), "", "", nil)
								row.OnHover(func(in bool) {
									rowHover = in
									iconEl.Repaint()
								}).OnPress(func(down bool) {
									if down && tr != nil {
										tr.Fire()
										iconEl.Repaint()
									}
								}).OnClick(func() {
									owner.navigateSettings(it.id)
								})
							}
						})
					})
				})
			})
		})

		// 右侧主内容区：顶栏跟随 settingsSig，正文容器仅在路由/搜索词/语言切换时重建，
		// 使具备独立信号的页面（如插件页 pluginsSig）免受主窗口或无关设置域刷新波及。
		type settingsBodyKey struct {
			route  string
			search string
			locale string
		}
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Background(canvasBgFn)).Children(func() {
			owner.reactiveOn((*appSignals).settingsSig, func() {
				route := owner.settingsRoute()
				owner.setMobileVisible(owner.settingsOpen() && route == settingsRouteMobile && strings.TrimSpace(s.search) == "")
				owner.settingsDetailHeader(route)
			})

			ui.DynamicOn(func() settingsBodyKey {
				owner.sigs.settingsSig().Get()
				return settingsBodyKey{
					route:  owner.settingsRoute(),
					search: strings.TrimSpace(s.search),
					locale: c.Locale(),
				}
			}, func(k settingsBodyKey) {
				bodyKey := "settings-body:" + k.route + ":" + k.search
				ui.ScrollView().Key(bodyKey).TrackScroll(s.bodyScroll.get(bodyKey)).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
					ui.Column().Style(style.Padding(16, 24, 24, 24), style.Align(style.Center)).Children(func() {
						ui.Column().Style(style.Width(style.Percent(100)), style.MaxWidth(settingsContentMaxWidth()), style.Gap(20)).Children(func() {
							if k.search != "" {
								owner.reactiveOn((*appSignals).settingsSig, func() {
									owner.settingsSearchView(k.search)
								})
								return
							}
							if k.route == settingsRoutePlugins {
								owner.pluginSettings()
								return
							}
							if k.route == settingsRouteBuiltinSkills {
								owner.builtinSkillsSettings()
								return
							}
							owner.reactiveOn((*appSignals).settingsSig, func() {
								switch k.route {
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
		})
	})

	// 设置窗口内各模态框直接挂在顶层，由各自 openSig 自响应显隐，避免切 Tab 或输入触发 settingsSig 时销毁整颗 Dialog。
	owner.pluginSettingsDialogs()
	owner.themePickerDialog(themePickerHostSettings)
	owner.themeEditorDialog()
	owner.settingsConfirmDialog()
	owner.sysMenuViewFor(&s.sysMenu)
}

// settingsServiceHeroNav 渲染侧栏顶部的 Posse 服务状态行（App Icon + 实时状态圆点与副标题）。
func (a *app) settingsServiceHeroNav(selected bool) {
	_, p := curPalette()
	m := L()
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
		ui.OnCleanup(afterUI(time.Minute, a.markDirty))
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
			if img := posseAppIconImage(); img != nil {
				ui.Image(func() ui.ImageSource { return img }).Fit(ui.Cover).Style(style.Width(badgeSz), style.Height(badgeSz), style.Radius(badgeRadius))
				imageOutline(badgeRadius)
			} else {
				tile(iconTerminal, badgeSz, p.tint, style.Palette.Accent)
			}
		})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			bodyText(m.SettingsTabService(), style.FontWeight(style.Weight(titleWeight)), style.TextColor(style.Palette.Text), style.MaxLines(1))
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Width(dotSz), style.Height(dotSz), style.Radius(full(dotSz)), style.Background(dotColor), style.NoShrink(true))
				smallText(sub, subColor, style.MaxLines(1), style.Shrink(1))
			})
		})
	})
	row.OnClick(func() {
		a.navigateSettings(settingsRouteAbout)
	})
}

// settingsDetailHeader 渲染右侧顶栏：< | > 历史胶囊、标题/面包屑以及上下文操作按钮。
func (a *app) settingsDetailHeader(route string) {
	_, p := curPalette()
	m := L()
	s := &a.settings

	// 顶栏复用外层 canvasBg，避免在玻璃材质下与右侧主栏叠加第二层半透明底色。
	ui.Row().Style(style.Height(settingsHeaderHeight()), style.NoShrink(true), style.Padding(0, 20), style.Gap(12), style.BorderColor(p.line), style.Align(style.Center), style.BorderWidth(0, 0, hairline, 0)).DragWindow().Children(func() {
		// < | > 历史导航胶囊
		navBtn := func(key string, ic *ui.SVG, label string, enabled bool, onClick func()) {
			fg := style.Palette.Text
			if !enabled {
				fg = p.faint
			}
			b := ui.ButtonBase().Key(key).Style(style.Width(buttonBox()), style.Height(buttonBox()), style.Radius(full(buttonBox())), style.Align(style.Center), style.Justify(style.Center), style.Background(style.Transparent)).Label(label).Tooltip(label).Disabled(!enabled)
			if enabled {
				b.Style(style.Hover(style.Background(p.wash)), hoverColorTransition).OnClick(onClick)
			}
			b.Children(func() { styledIcon(ic, smallIcon(), fg) })
		}
		settingsHistoryPill().Children(func() {
			navBtn("settings-back", iconChevronLeft, m.SettingsBack(), a.settingsCanBack(), a.settingsBack)
			vline().Style(style.Height(smallIcon()))
			navBtn("settings-fwd", iconChevron, m.SettingsForward(), a.settingsCanForward(), a.settingsForward)
		})

		// 标题或二级钻取面包屑
		ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center)).Children(func() {
			if q := strings.TrimSpace(s.search); q != "" {
				titleText(m.SettingsSearchPlaceholder(), fsTitle).Style(style.MaxLines(1))
				return
			}
			if parent, _, isSub := strings.Cut(route, "/"); isSub {
				crumb := ui.ButtonBase().Key("settings-crumb").Style(
					style.Padding(2, 4),
					style.Radius(rSmall),
					style.Background(style.Transparent),
					style.Hover(style.Background(p.wash)),
					hoverColorTransition,
				).Label(settingsRouteTitle(m, parent))
				crumb.Children(func() {
					bodyText(settingsRouteTitle(m, parent), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				})
				crumb.OnClick(func() { a.navigateSettings(parent) })
				styledIcon(iconChevron, fsSmall, p.faint)
				titleText(settingsRouteTitle(m, route), fsTitle).Style(style.MaxLines(1))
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
			if len(a.state.Keys) > 0 {
				pressable(textButton(m.KeysResetAll())).OnClick(func() {
					a.state.Keys = nil
					a.keysVer++
					a.keyRec = nil
					a.saveState()
					a.refreshMenu()
					a.windowOwner().syncGlobalShortcuts()
					a.markDirty()
				})
			}
		case settingsRouteBuiltinSkills:
			pressable(compactButton(m.BuiltinSkillsOpenBoard())).Key("builtin-open-board").OnClick(func() {
				a.openSkillInMainWindow("")
			})
		case settingsRoutePlugins:
			iconButton(iconRefresh, m.PluginsReload()).Key("plugins-reload").Tooltip(m.PluginsReload()).OnClick(func() {
				a.loadPluginsAndThemes()
				a.refreshPluginStatuses()
				a.markPluginsDirty()
			})
			pressable(accentButton(m.PluginsAddBtn())).Key("plugins-add-open").OnClick(func() {
				a.plugins.addDlg = &pluginAddDialog{}
				a.markPluginsDirty()
			})
		}
	})
}

func (a *app) settingsSearchView(q string) {
	_, p := curPalette()
	m := L()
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
			bodyText(m.SettingsSearchEmpty(), style.TextColor(style.Palette.TextMuted))
		})
		return
	}
	settingsSection(m.SettingsSearchMatches(len(hits)), "", nil, func() {
		for i, h := range hits {
			if i > 0 {
				settingsDivider()
			}
			entry := h
			row := ui.Row().Key("search-hit:"+entry.rowID).Style(
				style.MinHeight(settingsRowMinHeight()),
				style.Padding(8, cardPad),
				style.Gap(12),
				style.Align(style.Center),
				style.Background(style.Transparent),
				style.Hover(style.Background(p.wash)),
				hoverColorTransition,
			).Role(ui.RoleButton).Label(entry.title)
			row.Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					bodyText(entry.title, style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1))
					if entry.desc != "" {
						mutedText(entry.desc, style.MaxLines(1))
					}
				})
				ui.Box().Style(style.Padding(2, 8), style.Radius(rSmall), style.Background(p.fill), style.NoShrink(true)).Children(func() {
					mutedText(settingsRouteTitle(m, entry.route), style.SingleLine(true))
				})
				styledIcon(iconChevron, fsSmall, p.faint)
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
		if title != "" || rightAction != nil {
			ui.Row().Style(style.Padding(0, 6), style.Gap(8), style.Align(style.Center)).Children(func() {
				if title != "" {
					bodyText(title, style.FontWeight(style.Weight(fwBold)), style.Grow(1), style.Shrink(1))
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
			mutedText(foot, style.LineHeight(1.5), style.Padding(2, 6, 0, 6))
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
			bodyText(label)
			if desc != "" {
				mutedText(desc, style.LineHeight(1.45))
			}
		})
		if right != nil {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(right)
		}
	})
}

// settingsCompactStepper 用于 4 列排版条中的紧凑步进器（− 值 +，带恢复默认提示）。
func settingsCompactStepper(key, label, value string, isDefault bool, step func(d int), reset func()) {
	_, p := curPalette()
	m := L()
	ui.Column().Key(key).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Padding(8, 12), style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
			mutedText(label, style.Grow(1), style.Shrink(1), style.MaxLines(1))
			if !isDefault && reset != nil {
				rb := ui.ButtonBase().Key("rst").Style(
					style.Padding(0, 4),
					style.Radius(rSmall),
					style.Background(style.Transparent),
					style.Hover(style.Background(p.wash)),
					hoverColorTransition,
				).Label(m.FontsResetWhat(label))
				rb.Children(func() {
					smallText(m.CommonDefault(), style.Palette.Accent, style.SingleLine(true))
				})
				rb.OnClick(reset)
			}
		})
		stepBtn := func(btnKey, glyph, tip string, delta int) {
			b := ui.ButtonBase().Key(btnKey).Style(
				style.Width(sz(26)),
				style.Height(sz(28)),
				style.Radius(rControl),
				style.Align(style.Center),
				style.Justify(style.Center),
				style.Background(style.Transparent),
				style.Hover(style.Background(p.wash)),
				hoverColorTransition,
			).Label(tip)
			b.Children(func() { bodyText(glyph, style.TextColor(style.Palette.TextMuted)) })
			b.OnClick(func() { step(delta) })
		}
		ui.Row().Style(style.Height(sz(28)), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
			stepBtn("dec", "−", m.FontsDecrease(label), -1)
			ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(value).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
			})
			stepBtn("inc", "+", m.FontsIncrease(label), 1)
		})
	})
}

func themeOptionName(zh bool, o pluginThemeOption) string {
	if zh && o.NameZh != "" {
		return o.NameZh
	}
	return cmp.Or(o.Name, o.ID)
}
