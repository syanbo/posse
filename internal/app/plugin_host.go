package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/errtext"
	"posse/internal/plugin"
	"posse/locales"
)

type pluginThemeOption struct {
	ID         string // 宿主页签与 ui.json 唯一 ID（内置为裸 ID，插件为 "<pluginID>:<rawID>"）
	RawID      string // 插件 manifest 声明的原始主题 ID（用于兼容旧版 ui.json 裸 ID）
	Family     string
	PluginID   string
	Name       string
	NameZh     string
	Desc       string
	DescZh     string
	Appearance string
	AlwaysDark bool
	Builtin    bool
	Resolved   plugin.ResolvedTheme
}

// themeFamilyOption 将同家族的浅/深色主题聚合为一张可一键套用的预设项，
// AlwaysDark 家族只含深色变体，浅色外观下仍保持深色氛围。
type themeFamilyOption struct {
	ID         string
	PluginID   string
	Name       string
	NameZh     string
	Desc       string
	DescZh     string
	Builtin    bool
	AlwaysDark bool
	Light      *pluginThemeOption
	Dark       *pluginThemeOption
}

type pluginAddDialog struct {
	tab      int // 0: local, 1: url, 2: template
	url      string
	tmplID   string
	tmplKind int // 0: theme, 1: cli
	busy     bool
	err      string
}

type pluginNewScriptDialog struct {
	name  string
	title string
	body  string
	busy  bool
	err   string
}

type pluginHostState struct {
	loaded            bool
	busyID            string
	stoppingID        string
	err               string
	itemErr           map[string]string
	updateNotice      string
	updateNoticeErr   bool
	runningScript     string
	scriptNotice      string
	scriptNoticeErr   bool
	plugins           []plugin.Installed
	statuses          map[string]plugin.RuntimeStatus
	statusFetching    bool
	statusPending     bool
	updates           map[string]plugin.ReleaseManifest
	checkingUpdates   bool
	manualCheckBusy   bool
	updatesChecked    bool
	scripts           []plugin.Script
	lightList         []pluginThemeOption
	darkList          []pluginThemeOption
	families          []themeFamilyOption
	themeImportName   string
	themeImportErr    string
	themeExportName   string
	themeExportPath   string
	themeExportErr    string
	ghosttyChecked    bool
	ghosttyName       string
	ghosttyPath       string
	winVib            mygo.Vibrancy
	winTint           string
	settingsVib       mygo.Vibrancy
	settingsTint      string
	rolesVib          mygo.Vibrancy
	rolesTint         string
	claudeSyncStatus  string
	claudeSyncCurrent string
	claudeSyncErr     string
	claudeSyncMu      sync.Mutex
	claudeSyncSeq     atomic.Uint64
	subCancel         context.CancelFunc
	addDlg            *pluginAddDialog
	scriptDlg         *pluginNewScriptDialog
}

// loadPluginsAndThemes 从本机 $POSSE_HOME/plugins 与 scripts 加载插件目录与 L0 主题并立即生效。
func (a *app) loadPluginsAndThemes() {
	owner := a.windowOwner()
	ph := &owner.plugins
	reg, err := plugin.NewRegistry(owner.home)
	if err != nil {
		ph.err = errtext.Text(err)
	} else {
		ph.err = ""
	}
	if reg != nil {
		ph.plugins = reg.List()
	} else {
		ph.plugins = nil
	}
	scripts, _ := plugin.DiscoverScripts(owner.home)
	ph.scripts = scripts

	var lights, darks []pluginThemeOption
	var families []themeFamilyOption
	seenLight := map[string]bool{}
	seenDark := map[string]bool{}

	// 先载入 8 套官方内置主题家族（Posse 默认 + 7 套精选），保证开箱即用。
	for _, bf := range plugin.BuiltinThemeFamilies() {
		fam := themeFamilyOption{
			ID:         bf.ID,
			Name:       bf.Name,
			Desc:       bf.Desc,
			Builtin:    true,
			AlwaysDark: bf.AlwaysDark,
		}
		if bf.Light != nil {
			opt := pluginThemeOption{
				ID: bf.Light.ID, RawID: bf.Light.ID, Family: bf.ID, Name: bf.Light.Name, NameZh: bf.Light.NameZh,
				Desc: bf.Light.Desc, DescZh: bf.Light.DescZh,
				Appearance: "light", Builtin: true, Resolved: *bf.Light,
			}
			fam.Light = &opt
			if opt.ID != "" {
				lights = append(lights, opt)
				seenLight[opt.ID] = true
			}
		}
		if bf.Dark != nil {
			opt := pluginThemeOption{
				ID: bf.Dark.ID, RawID: bf.Dark.ID, Family: bf.ID, Name: bf.Dark.Name, NameZh: bf.Dark.NameZh,
				Desc: bf.Dark.Desc, DescZh: bf.Dark.DescZh,
				Appearance: "dark", AlwaysDark: bf.AlwaysDark, Builtin: true, Resolved: *bf.Dark,
			}
			fam.Dark = &opt
			if opt.ID != "" {
				darks = append(darks, opt)
				seenDark[opt.ID] = true
			}
		}
		families = append(families, fam)
	}

	// 再载入已启用的 L0 插件主题：使用 "<pluginID>:<rawID>" 命名空间彻底隔离内置与跨插件 ID 冲突。
	plugFamIdx := map[string]int{}
	plugFamCount := map[string]int{}
	for _, p := range ph.plugins {
		if !p.Active() {
			continue
		}
		for _, tc := range p.Manifest.Contributes.Themes {
			res, _, err := plugin.LoadThemeContribution(p.Dir, tc)
			if err != nil {
				continue
			}
			res.PluginID = p.Manifest.ID
			scopedID := p.Manifest.ID + ":" + res.ID
			opt := pluginThemeOption{
				ID:         scopedID,
				RawID:      res.ID,
				Family:     res.Family,
				PluginID:   p.Manifest.ID,
				Name:       res.Name,
				NameZh:     res.NameZh,
				Desc:       res.Desc,
				DescZh:     res.DescZh,
				Appearance: tc.Appearance,
				AlwaysDark: res.AlwaysDark,
				Resolved:   res,
			}
			if tc.Appearance == "dark" {
				if !seenDark[opt.ID] {
					darks = append(darks, opt)
					seenDark[opt.ID] = true
				}
			} else {
				if !seenLight[opt.ID] {
					lights = append(lights, opt)
					seenLight[opt.ID] = true
				}
			}
			famKey := p.Manifest.ID + ":" + res.Family
			idx, ok := plugFamIdx[famKey]
			if !ok {
				idx = len(families)
				plugFamIdx[famKey] = idx
				plugFamCount[p.Manifest.ID]++
				families = append(families, themeFamilyOption{
					ID:       "plugin:" + famKey,
					PluginID: p.Manifest.ID,
					Name:     res.Name,
					NameZh:   res.NameZh,
					Desc:     res.Desc,
					DescZh:   res.DescZh,
				})
			}
			optCopy := opt
			if tc.Appearance == "dark" {
				families[idx].Dark = &optCopy
				if res.AlwaysDark {
					families[idx].AlwaysDark = true
				}
			} else {
				families[idx].Light = &optCopy
			}
		}
	}
	// 插件单家族若同时有浅/深变体，优先采用插件 Manifest 名称作为家族名，避免用「xxx（深色）」指代整套家族；
	// 仅含深色变体的插件家族推导为 AlwaysDark，并同步回写 darkList 以便浅色外观下生效。
	plugByID := map[string]plugin.Installed{}
	for _, p := range ph.plugins {
		plugByID[p.Manifest.ID] = p
	}
	for i := range families {
		f := &families[i]
		if f.Builtin {
			continue
		}
		if f.Light != nil && f.Dark != nil && plugFamCount[f.PluginID] == 1 {
			if p, ok := plugByID[f.PluginID]; ok {
				if p.Manifest.Name != "" {
					f.Name = p.Manifest.Name
				}
				if p.Manifest.NameZh != "" {
					f.NameZh = p.Manifest.NameZh
				}
			}
		}
		if f.Light == nil && f.Dark != nil {
			f.AlwaysDark = true
			f.Dark.AlwaysDark = true
			f.Dark.Resolved.AlwaysDark = true
			for j := range darks {
				if darks[j].ID == f.Dark.ID {
					darks[j].AlwaysDark = true
					darks[j].Resolved.AlwaysDark = true
				}
			}
		}
	}
	ph.lightList = lights
	ph.darkList = darks
	ph.families = families
	ph.loaded = true

	// 兼容旧版 ui.json 升级：若未开启 ThemeSplit 但当前浅/深组合不属于任何单一家族，自动切为独立双槽模式；
	// 若旧内置预设已被替换或卸载导致双槽均失效，则归回默认展示家族网格，不误切入独立双槽。
	if !owner.state.ThemeSplit && (owner.state.ThemeLight != "" || owner.state.ThemeDark != "") {
		lightValid := owner.state.ThemeLight == "" || findThemeOption(lights, owner.state.ThemeLight) != nil
		darkValid := owner.state.ThemeDark == "" || findThemeOption(darks, owner.state.ThemeDark) != nil
		if !lightValid && !darkValid {
			owner.state.ThemeLight = ""
			owner.state.ThemeDark = ""
		} else {
			matched := false
			for _, fam := range families {
				if owner.isThemeFamilySelectedState(fam, owner.state.ThemeLight, owner.state.ThemeDark, false) {
					matched = true
					break
				}
			}
			if !matched {
				owner.state.ThemeSplit = true
			}
		}
	}
	owner.applyActiveThemes()
}

// findThemeOption 先按完整 ID 精确查找；对不含 ":" 的旧版裸插件 ID 回退按 RawID 匹配以向后兼容。
func findThemeOption(list []pluginThemeOption, id string) *pluginThemeOption {
	if id == "" {
		return nil
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	if !strings.Contains(id, ":") {
		for i := range list {
			if !list[i].Builtin && list[i].RawID == id {
				return &list[i]
			}
		}
	}
	return nil
}

// effectiveThemeSelection 返回当前应渲染的主题状态：快捷预览面板打开期间读独立预览字段，不污染 owner.state。
func (a *app) effectiveThemeSelection() (theme, lightID, darkID string, split bool) {
	owner := a.windowOwner()
	if owner.themePick.open {
		tp := &owner.themePick
		return tp.previewTheme, tp.previewLight, tp.previewDark, tp.previewSplit
	}
	return owner.state.Theme, owner.state.ThemeLight, owner.state.ThemeDark, owner.state.ThemeSplit
}

// activeThemeAlwaysDark 判断当前生效主题是否处于「始终深色」状态：
// 非分离模式下，若浅/深双槽同指向一个纯深色主题，浅色外观也保持该深色氛围。
func (a *app) activeThemeAlwaysDark() (*plugin.ResolvedTheme, bool) {
	owner := a.windowOwner()
	_, lid, did, split := owner.effectiveThemeSelection()
	if split || did == "" || lid != did {
		return nil, false
	}
	if opt := findThemeOption(owner.plugins.darkList, did); opt != nil && opt.AlwaysDark {
		cp := opt.Resolved
		return &cp, true
	}
	if bt, ok := plugin.BuiltinThemeByID(did); ok && bt.AlwaysDark {
		return &bt, true
	}
	return nil, false
}

// themePreviewing 报告当前是否处于不落盘的实时预览状态（快捷主题面板或可视化主题编辑器预览）。
func (a *app) themePreviewing() bool {
	owner := a.windowOwner()
	return owner.themePick.open || (owner.themeEdit.open && owner.themeEdit.preview)
}

// syncThemeSource 将有效的外观模式同步给 mygo 窗口（幂等跳过无变化的调用）：
// 若当前激活 AlwaysDark 主题或可视化编辑器正在实时预览，临时切为目标外观以保持系统标题栏一致，同时保留用户原本的 Theme 偏好。
func (a *app) syncThemeSource() {
	owner := a.windowOwner()
	if owner.win == nil {
		return
	}
	if owner.themeEdit.open && owner.themeEdit.preview {
		target := mygo.ThemeLight
		if owner.themeEdit.dark {
			target = mygo.ThemeDark
		}
		if mygo.Theme.Source() != target {
			mygo.Theme.SetSource(target)
		}
		return
	}
	theme, _, _, _ := owner.effectiveThemeSelection()
	target := themeSource(theme)
	if _, forceDark := owner.activeThemeAlwaysDark(); forceDark {
		target = mygo.ThemeDark
	}
	if mygo.Theme.Source() != target {
		mygo.Theme.SetSource(target)
	}
}

// applyActiveThemes 根据当前生效主题（持久化配置或快捷/编辑器实时预览态）原子更新全局主题快照，
// 并刷新所有已打开的终端与窗口。
func (a *app) applyActiveThemes() {
	owner := a.windowOwner()
	ph := &owner.plugins
	_, lid, did, _ := owner.effectiveThemeSelection()
	var lightTheme, darkTheme *plugin.ResolvedTheme
	if forced, ok := owner.activeThemeAlwaysDark(); ok {
		cpL, cpD := *forced, *forced
		lightTheme, darkTheme = &cpL, &cpD
	} else {
		if lid != "" {
			if opt := findThemeOption(ph.lightList, lid); opt != nil {
				cp := opt.Resolved
				lightTheme = &cp
			} else if bt, ok := plugin.BuiltinThemeByID(lid); ok && !bt.Dark {
				lightTheme = &bt
			}
		}
		if did != "" {
			if opt := findThemeOption(ph.darkList, did); opt != nil {
				cp := opt.Resolved
				darkTheme = &cp
			} else if bt, ok := plugin.BuiltinThemeByID(did); ok && bt.Dark {
				darkTheme = &bt
			}
		}
	}
	accent := owner.state.ThemeAccent
	if owner.themeEdit.open && owner.themeEdit.preview {
		draft := owner.themeEdit.deriveResolved()
		if owner.themeEdit.dark {
			darkTheme = &draft
		} else {
			lightTheme = &draft
		}
		// 编辑主题自身配色时预览原生强调色，不被外部 accentOverride 掩盖。
		accent = ""
	}
	set := applyPluginThemeSet(lightTheme, darkTheme, accent)
	owner.syncThemeSource()
	owner.syncWindowMaterial()
	owner.syncTerminalThemes(set.termLight, set.termDark)
	if !owner.themePreviewing() {
		owner.propagateWindowPrefs()
		if owner.state.ThemeSyncClaude {
			owner.syncClaudeThemeAsync(false)
		}
	}
}

// propagateWindowPrefs 将本机 windowOwner 的外观/材质/布局偏好同步给所有已挂载远端主机视图。
func (a *app) propagateWindowPrefs() {
	owner := a.windowOwner()
	if owner.views == nil {
		return
	}
	for _, h := range owner.views.all {
		if h != nil && h != owner {
			copyWindowPreferences(&h.state, owner.state)
		}
	}
}

// effectiveThemeDark 判断当前生效的窗口与终端是否处于深色外观（考虑 AlwaysDark、手动外观与系统深浅）。
func (a *app) effectiveThemeDark() bool {
	owner := a.windowOwner()
	if owner.themeEdit.open && owner.themeEdit.preview {
		return owner.themeEdit.dark
	}
	if _, forceDark := owner.activeThemeAlwaysDark(); forceDark {
		return true
	}
	theme, _, _, _ := owner.effectiveThemeSelection()
	switch theme {
	case "dark":
		return true
	case "light":
		return false
	}
	switch owner.shade.Load() {
	case 2:
		return true
	case 1:
		return false
	}
	return mygo.Theme.IsDark()
}

// syncWindowMaterial 幂等同步主窗口与独立设置窗口的 MyGo Vibrancy（液态玻璃 / 系统毛玻璃 / 纯色）与着色。
func (a *app) syncWindowMaterial() {
	owner := a.windowOwner()
	ph := &owner.plugins
	mat := normalizeThemeMaterial(owner.state.ThemeMaterial)
	var vib mygo.Vibrancy
	var tint string
	switch mat {
	case themeMaterialGlass:
		vib = mygo.VibrancyGlass
		tint = vibrancyTintHex(owner.effectiveThemeDark())
	case themeMaterialNative:
		vib = mygo.VibrancySidebar
	default:
		vib = mygo.VibrancyNone
	}
	syncWin := func(w *mygo.Window, curVib *mygo.Vibrancy, curTint *string, resetNil bool) {
		if w == nil {
			if resetNil {
				*curVib, *curTint = mygo.VibrancyNone, ""
			}
			return
		}
		if *curVib != vib {
			w.SetVibrancy(vib)
			*curVib = vib
		}
		if *curTint != tint {
			_ = w.SetVibrancyTint(tint)
			*curTint = tint
		}
	}
	syncWin(owner.win, &ph.winVib, &ph.winTint, false)
	syncWin(owner.settings.win, &ph.settingsVib, &ph.settingsTint, true)
	syncWin(owner.rolesWin.win, &ph.rolesVib, &ph.rolesTint, true)
}

// setThemeMaterial 切换窗口背景材质（"" / "glass" / "native"）并立即刷新全部窗口。
func (a *app) setThemeMaterial(mat string) {
	owner := a.windowOwner()
	norm := normalizeThemeMaterial(mat)
	if normalizeThemeMaterial(owner.state.ThemeMaterial) == norm && owner.state.ThemeMaterial == norm {
		return
	}
	owner.state.ThemeMaterial = norm
	owner.propagateWindowPrefs()
	owner.saveState()
	owner.syncWindowMaterial()
	owner.invalidateAllWindows()
}

// setPaneDensity 切换终端与分栏密度（"" 紧凑 / "comfortable" 舒展）。
func (a *app) setPaneDensity(density string) {
	owner := a.windowOwner()
	norm := normalizePaneDensity(density)
	if normalizePaneDensity(owner.state.PaneDensity) == norm && owner.state.PaneDensity == norm {
		return
	}
	owner.state.PaneDensity = norm
	owner.propagateWindowPrefs()
	owner.saveState()
	owner.invalidateAllWindows()
}

// setInactivePaneDim 开关分栏非聚焦窗格柔和压暗效果。
func (a *app) setInactivePaneDim(on bool) {
	owner := a.windowOwner()
	if owner.state.InactivePaneDim == on {
		return
	}
	owner.state.InactivePaneDim = on
	owner.propagateWindowPrefs()
	owner.saveState()
	owner.invalidateAllWindows()
}

// setThemeSyncClaude 开关 Claude Code CLI 主题自动同步；开启时立即同步，关闭时安全还原原始配置。
func (a *app) setThemeSyncClaude(on bool) {
	owner := a.windowOwner()
	if owner.state.ThemeSyncClaude == on {
		return
	}
	owner.state.ThemeSyncClaude = on
	owner.propagateWindowPrefs()
	owner.saveState()
	if on {
		owner.syncClaudeThemeAsync(false)
	} else {
		owner.restoreClaudeThemeAsync()
	}
	owner.invalidateAllWindows()
}

// forceSyncClaudeTheme 在检测到用户手动改动冲突后，按用户显式确认强制覆盖同步。
func (a *app) forceSyncClaudeTheme() {
	owner := a.windowOwner()
	if !owner.state.ThemeSyncClaude {
		return
	}
	owner.syncClaudeThemeAsync(true)
}

func (a *app) syncClaudeThemeAsync(force bool) {
	owner := a.windowOwner()
	if owner.home == "" || owner.themePreviewing() {
		return
	}
	ph := &owner.plugins
	seq := ph.claudeSyncSeq.Add(1)
	home := owner.home
	dark := owner.effectiveThemeDark()
	uiSaveWG.Add(1)
	go func() {
		defer uiSaveWG.Done()
		ph.claudeSyncMu.Lock()
		// 仅执行最新代次的同步，避免连续切主题时旧协程后拿到锁反向覆盖磁盘配置。
		if ph.claudeSyncSeq.Load() != seq {
			ph.claudeSyncMu.Unlock()
			return
		}
		var (
			res agent.ClaudeThemeSyncResult
			err error
		)
		if force {
			res, err = agent.ForceSyncClaudeTheme(home, dark)
		} else {
			res, err = agent.SyncClaudeTheme(home, dark)
		}
		ph.claudeSyncMu.Unlock()
		owner.runOnMain(func() {
			if ph.claudeSyncSeq.Load() != seq {
				return
			}
			if err != nil {
				ph.claudeSyncStatus = ""
				ph.claudeSyncCurrent = ""
				ph.claudeSyncErr = errtext.Text(err)
			} else {
				ph.claudeSyncStatus = res.Status
				ph.claudeSyncCurrent = res.Current
				ph.claudeSyncErr = ""
			}
			owner.invalidateAllWindows()
		})
	}()
}

func (a *app) restoreClaudeThemeAsync() {
	owner := a.windowOwner()
	ph := &owner.plugins
	seq := ph.claudeSyncSeq.Add(1)
	if owner.home == "" {
		ph.claudeSyncStatus = ""
		ph.claudeSyncCurrent = ""
		ph.claudeSyncErr = ""
		return
	}
	home := owner.home
	uiSaveWG.Add(1)
	go func() {
		defer uiSaveWG.Done()
		ph.claudeSyncMu.Lock()
		if ph.claudeSyncSeq.Load() != seq {
			ph.claudeSyncMu.Unlock()
			return
		}
		_, err := agent.RestoreClaudeTheme(home)
		ph.claudeSyncMu.Unlock()
		owner.runOnMain(func() {
			if ph.claudeSyncSeq.Load() != seq {
				return
			}
			ph.claudeSyncStatus = ""
			ph.claudeSyncCurrent = ""
			if err != nil {
				ph.claudeSyncErr = errtext.Text(err)
			} else {
				ph.claudeSyncErr = ""
			}
			owner.invalidateAllWindows()
		})
	}()
}

// setThemeAccent 设置可选的强调色覆盖（空字符串恢复跟随主题默认），立即热切全部窗口与终端光标。
func (a *app) setThemeAccent(hex string) {
	owner := a.windowOwner()
	hex = strings.TrimSpace(hex)
	if strings.EqualFold(owner.state.ThemeAccent, hex) {
		return
	}
	owner.state.ThemeAccent = hex
	owner.saveState()
	owner.applyActiveThemes()
	owner.invalidateAllWindows()
}

// ensureGhosttyThemeDetected 惰性探测本机 Ghostty 配置里的主题文件，供设置页提供一键导入入口。
func (a *app) ensureGhosttyThemeDetected() {
	owner := a.windowOwner()
	ph := &owner.plugins
	if ph.ghosttyChecked {
		return
	}
	ph.ghosttyChecked = true
	if name, path, ok := plugin.DetectGhosttyTheme(""); ok {
		ph.ghosttyName = name
		ph.ghosttyPath = path
	}
}

// reloadThemeFromDisk 从磁盘 ui.json 仅同步主题、材质与布局相关字段（供 CLI theme.reload RPC 热同步，不覆盖其他内存态）。
func (a *app) reloadThemeFromDisk() {
	owner := a.windowOwner()
	if owner.themePick.open {
		owner.cancelThemePicker()
	}
	if owner.themeEdit.open {
		owner.closeThemeEditor()
	}
	prevSyncClaude := owner.state.ThemeSyncClaude
	disk := loadUIState(owner.home)
	owner.state.Theme = disk.Theme
	owner.state.ThemeLight = disk.ThemeLight
	owner.state.ThemeDark = disk.ThemeDark
	owner.state.ThemeSplit = disk.ThemeSplit
	owner.state.ThemeAccent = disk.ThemeAccent
	owner.state.ThemeMaterial = normalizeThemeMaterial(disk.ThemeMaterial)
	owner.state.PaneDensity = normalizePaneDensity(disk.PaneDensity)
	owner.state.InactivePaneDim = disk.InactivePaneDim
	owner.state.ThemeSyncClaude = disk.ThemeSyncClaude
	owner.propagateWindowPrefs()
	owner.loadPluginsAndThemes()
	if prevSyncClaude && !owner.state.ThemeSyncClaude {
		owner.restoreClaudeThemeAsync()
	}
	owner.refreshMenu()
	owner.invalidateAllWindows()
}

// reloadConfigFromDisk 在 CLI 修改 agents.json 或 ui.json 通用偏好后，仅把对应偏好字段热同步到主窗口与所有主机视图，
// 保留运行期分栏、打开文件、选中态等实时窗口状态不被回滚。
func (a *app) reloadConfigFromDisk() {
	owner := a.windowOwner()
	if owner.home != "" {
		owner.permission = agent.PermissionMode(owner.home)
		owner.disabled = agent.Disabled(owner.home)
		owner.agentOrder = agent.Order(owner.home)
		owner.restoreAll = agent.RestoreAll(owner.home)
		owner.historyRecall = agent.HistoryRecall(owner.home)
		owner.chatDir = agent.ChatDir(owner.home)
		owner.worktreeDir = agent.WorktreeDir(owner.home)
	}
	prevDefaultView := owner.state.DefaultSessionView
	disk := loadUIState(owner.home)
	owner.state.DefaultSessionView = disk.DefaultSessionView
	owner.state.CloseNoConfirm = disk.CloseNoConfirm
	owner.state.NotifyOff = disk.NotifyOff
	owner.state.BadgeOff = disk.BadgeOff
	owner.state.AutoSave = disk.AutoSave
	owner.state.AutoSaveBlurOff = disk.AutoSaveBlurOff
	owner.state.AutoSaveIdleOff = disk.AutoSaveIdleOff
	owner.state.AutoSaveIdleSec = disk.AutoSaveIdleSec
	owner.state.TermCopyOnSelect = disk.TermCopyOnSelect
	owner.state.TermInlineImagesOff = disk.TermInlineImagesOff
	owner.state.LinkClickOpens = disk.LinkClickOpens
	owner.state.LinkSwapSystem = disk.LinkSwapSystem
	owner.state.ProjectMetaHidden = disk.ProjectMetaHidden
	owner.state.WorkspaceMetaHidden = disk.WorkspaceMetaHidden
	owner.state.FilesPanelShared = disk.FilesPanelShared
	owner.state.GitInTabBar = disk.GitInTabBar
	owner.state.DoubleShift = disk.DoubleShift
	owner.branchPop = nil
	owner.propagateWindowPrefs()
	owner.applyCopyOnSelect()
	owner.applyInlineImages()
	owner.syncAutoSaveTimers()
	owner.updateBadge()
	if owner.state.DefaultSessionView != prevDefaultView {
		owner.markCardModeDirty()
	}
	owner.refreshMenu()
	owner.invalidateAllWindows()
}

// importThemeFromPath 在后台协程导入 Ghostty / iTerm2 / VS Code / Posse 主题文件、通知常驻进程重载插件并选中生效。
func (a *app) importThemeFromPath(srcPath string) {
	owner := a.windowOwner()
	home := owner.home
	c := owner.baseClient()
	go func() {
		res, err := plugin.ImportThemeFile(home, srcPath, "")
		if err == nil && c != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = c.Call(ctx, "plugin.reload", map[string]string{"id": res.PluginID}, nil)
			cancel()
		}
		owner.runOnMain(func() {
			owner.finishThemeImport(res, err)
		})
	}()
}

// importThemeFromPathSync 同步执行导入并应用结果，供单测直接验收。
func (a *app) importThemeFromPathSync(srcPath string) {
	owner := a.windowOwner()
	res, err := plugin.ImportThemeFile(owner.home, srcPath, "")
	owner.finishThemeImport(res, err)
}

func (ph *pluginHostState) clearThemeIOStatus() {
	ph.themeImportErr, ph.themeImportName = "", ""
	ph.themeExportErr, ph.themeExportName, ph.themeExportPath = "", "", ""
}

func (a *app) finishThemeImport(res plugin.ImportedThemeResult, err error) {
	owner := a.windowOwner()
	ph := &owner.plugins
	ph.clearThemeIOStatus()
	if err != nil {
		ph.themeImportErr = errtext.Text(err)
		owner.invalidateAllWindows()
		return
	}
	owner.loadPluginsAndThemes()
	for _, fam := range owner.plugins.families {
		if fam.PluginID == res.PluginID {
			owner.selectThemeFamily(fam, true)
			break
		}
	}
	ph.themeImportName = res.Name
	owner.invalidateAllWindows()
}

// activeResolvedTheme 返回当前生效的完整主题色表（按 dark 槽位，含 AlwaysDark 与强调色覆盖）。
func (a *app) activeResolvedTheme(dark bool) plugin.ResolvedTheme {
	owner := a.windowOwner()
	ph := &owner.plugins
	var res plugin.ResolvedTheme
	if forced, ok := owner.activeThemeAlwaysDark(); ok {
		res = *forced
	} else {
		_, lid, did, _ := owner.effectiveThemeSelection()
		id := lid
		list := ph.lightList
		if dark {
			id = did
			list = ph.darkList
		}
		if id != "" {
			if opt := findThemeOption(list, id); opt != nil {
				res = opt.Resolved
			} else if bt, ok := plugin.BuiltinThemeByID(id); ok {
				res = bt
			} else {
				res = plugin.DefaultResolvedTheme(dark)
			}
		} else {
			res = plugin.DefaultResolvedTheme(dark)
		}
	}
	if accent := strings.TrimSpace(owner.state.ThemeAccent); accent != "" {
		plugin.ApplyAccentOverride(&res, accent)
	}
	return res
}

// promptExportTheme 弹出系统保存框并将指定主题导出为标准 Posse JSON 文件。
func (a *app) promptExportTheme(m locales.Messages, res plugin.ResolvedTheme) {
	owner := a.windowOwner()
	title := m.SettingsThemeExportTitle()
	filterName := m.SettingsThemeExportFilter()
	defName := plugin.ExportThemeFilename(res.Name, res.ID)
	go func() {
		dst, err := saveDialog(mygo.SaveDialogOptions{
			Parent:            owner.settingsDialogParent(),
			Title:             title,
			DefaultPath:       defName,
			Filters:           []mygo.FileFilter{{Name: filterName, Extensions: []string{"json"}}},
			CreateDirectories: true,
		})
		if err != nil {
			owner.runOnMain(func() { owner.finishThemeExport(res.Name, "", err) })
			return
		}
		if strings.TrimSpace(dst) == "" {
			return
		}
		if filepath.Ext(dst) == "" {
			dst += ".json"
		}
		err = plugin.ExportThemeFile(dst, res)
		owner.runOnMain(func() { owner.finishThemeExport(res.Name, dst, err) })
	}()
}

// exportThemeToPathSync 同步导出主题到指定路径并更新提示状态，供单测直接验收。
func (a *app) exportThemeToPathSync(dstPath string, res plugin.ResolvedTheme) error {
	owner := a.windowOwner()
	err := plugin.ExportThemeFile(dstPath, res)
	owner.finishThemeExport(res.Name, dstPath, err)
	return err
}

func (a *app) finishThemeExport(name, dstPath string, err error) {
	owner := a.windowOwner()
	ph := &owner.plugins
	ph.clearThemeIOStatus()
	if err != nil {
		ph.themeExportErr = errtext.Text(err)
		owner.invalidateAllWindows()
		return
	}
	ph.themeExportName = name
	ph.themeExportPath = dstPath
	owner.invalidateAllWindows()
}

// themeFamilySlots 计算套用某个主题家族后的目标 (lightID, darkID, split) 槽位。
func themeFamilySlots(fam themeFamilyOption, curLight, curDark string, curSplit bool) (lightID, darkID string, split bool) {
	switch {
	case fam.AlwaysDark && fam.Dark != nil:
		return fam.Dark.ID, fam.Dark.ID, false
	case fam.Light != nil && fam.Dark != nil:
		return fam.Light.ID, fam.Dark.ID, curSplit
	case fam.Dark != nil:
		return curLight, fam.Dark.ID, curSplit
	case fam.Light != nil:
		return fam.Light.ID, curDark, curSplit
	default:
		return curLight, curDark, curSplit
	}
}

// selectThemeFamily 套用一整套主题家族并落盘生效。
func (a *app) selectThemeFamily(fam themeFamilyOption, persist bool) {
	owner := a.windowOwner()
	owner.plugins.themeImportName = ""
	owner.plugins.themeImportErr = ""
	owner.state.ThemeLight, owner.state.ThemeDark, owner.state.ThemeSplit = themeFamilySlots(
		fam, owner.state.ThemeLight, owner.state.ThemeDark, owner.state.ThemeSplit,
	)
	if persist {
		owner.saveState()
	}
	owner.applyActiveThemes()
}

// setAppearanceMode 从菜单或设置页切换窗口外观模式（"" / "light" / "dark"）并立即刷新全部窗口。
func (a *app) setAppearanceMode(mode string) {
	owner := a.windowOwner()
	if owner.themePick.open {
		owner.cancelThemePicker()
	}
	if owner.state.Theme == mode {
		return
	}
	owner.state.Theme = mode
	owner.saveState()
	owner.applyActiveThemes()
	owner.refreshMenu()
	owner.invalidateAllWindows()
}

// alignThemeSplit 在设置页开关「分别指定浅色与深色主题」时做双向状态归一。
func (a *app) alignThemeSplit(split, currentDark bool) {
	owner := a.windowOwner()
	ph := &owner.plugins
	owner.state.ThemeSplit = split
	if split {
		// 切到独立双槽时，若浅色槽之前跟着 AlwaysDark 主题或不在浅色列表中，重置回默认浅色
		if owner.state.ThemeLight != "" && findThemeOption(ph.lightList, owner.state.ThemeLight) == nil {
			owner.state.ThemeLight = ""
		}
	} else {
		// 切回家族模式时，以当前外观那一侧的主题为准找到所属家族并补齐另一侧
		targetID := owner.state.ThemeLight
		if currentDark {
			targetID = owner.state.ThemeDark
		}
		matched := false
		for _, fam := range ph.families {
			if (currentDark && fam.Dark != nil && (fam.Dark.ID == targetID || (!fam.Builtin && fam.Dark.RawID == targetID))) ||
				(!currentDark && fam.Light != nil && (fam.Light.ID == targetID || (!fam.Builtin && fam.Light.RawID == targetID))) {
				owner.state.ThemeLight, owner.state.ThemeDark, _ = themeFamilySlots(fam, owner.state.ThemeLight, owner.state.ThemeDark, false)
				matched = true
				break
			}
		}
		if !matched {
			owner.state.ThemeLight, owner.state.ThemeDark = "", ""
		}
	}
	owner.saveState()
	owner.applyActiveThemes()
	owner.invalidateAllWindows()
}

func (a *app) isThemeFamilySelectedState(fam themeFamilyOption, lightID, darkID string, split bool) bool {
	matchOpt := func(opt *pluginThemeOption, id string) bool {
		if opt == nil {
			return false
		}
		if opt.ID == id {
			return true
		}
		return !opt.Builtin && !strings.Contains(id, ":") && opt.RawID == id
	}
	if fam.AlwaysDark && fam.Dark != nil {
		return !split && matchOpt(fam.Dark, darkID) && matchOpt(fam.Dark, lightID)
	}
	if fam.Light != nil && fam.Dark != nil {
		return matchOpt(fam.Light, lightID) && matchOpt(fam.Dark, darkID)
	}
	if fam.Dark != nil {
		return matchOpt(fam.Dark, darkID)
	}
	if fam.Light != nil {
		return matchOpt(fam.Light, lightID)
	}
	return false
}

// isThemeFamilySelected 判断当前生效状态是否正选中该主题家族。
func (a *app) isThemeFamilySelected(fam themeFamilyOption) bool {
	owner := a.windowOwner()
	_, lid, did, split := owner.effectiveThemeSelection()
	return owner.isThemeFamilySelectedState(fam, lid, did, split)
}

func (a *app) syncTerminalThemes(light, dark interface{}) {
	// 同时遍历主窗口及所有已挂载主机视图中的活跃终端标签
	applyOne := func(v *app) {
		if v == nil {
			return
		}
		for _, pane := range v.panes {
			if pane != nil && pane.term != nil {
				lt, dt := terminalThemes()
				pane.term.SetTheme(lt, dt)
			}
		}
		if v.skillRun.term != nil {
			lt, dt := terminalThemes()
			v.skillRun.term.SetTheme(lt, dt)
		}
	}
	owner := a.windowOwner()
	applyOne(owner)
	if owner.views != nil {
		for _, h := range owner.views.all {
			if h != owner {
				applyOne(h)
			}
		}
	}
	owner.invalidateAllWindows()
}

// refreshPluginStatuses 异步向本机 possed 拉取运行中插件的实时 PID、内存与待审批列表；
// 合并并发重复请求，并在快照未变化时跳过 UI 刷新以防页面抖动。
func (a *app) refreshPluginStatuses() {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote {
		return
	}
	ph := &owner.plugins
	if ph.statusFetching {
		ph.statusPending = true
		return
	}
	ph.statusFetching = true
	ph.statusPending = false
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var listRes struct {
			Plugins []struct {
				ID     string               `json:"id"`
				Status plugin.RuntimeStatus `json:"status"`
			} `json:"plugins"`
		}
		err := c.Call(ctx, "plugin.list", nil, &listRes)
		var stMap map[string]plugin.RuntimeStatus
		if err == nil {
			stMap = make(map[string]plugin.RuntimeStatus, len(listRes.Plugins))
			for _, it := range listRes.Plugins {
				stMap[it.ID] = it.Status
			}
		}
		owner.runOnMainQuiet(func() {
			owner.plugins.statusFetching = false
			if err == nil && !maps.Equal(owner.plugins.statuses, stMap) {
				owner.plugins.statuses = stMap
				owner.markPluginsDirty()
			}
			if owner.plugins.statusPending {
				owner.plugins.statusPending = false
				owner.refreshPluginStatuses()
			}
		})
	}()
}

// startPluginSubscription 建立到本机 possed 的 plugin.subscribe 长连接，接收插件热重载与审批通知。
func (a *app) startPluginSubscription() {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote {
		return
	}
	ph := &owner.plugins
	if ph.subCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	ph.subCancel = cancel
	go func() {
		backoff := 500 * time.Millisecond
		for ctx.Err() == nil {
			c := owner.baseClient()
			var ack struct {
				Subscribed bool `json:"subscribed"`
			}
			conn, r, err := c.Open(ctx, "plugin.subscribe", nil, &ack)
			if err != nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
					backoff = min(backoff*2, 5*time.Second)
					continue
				}
			}
			backoff = 500 * time.Millisecond
			owner.runOnMainQuiet(owner.refreshPluginDevicesOnDaemonReady)
			owner.readPluginEvents(ctx, conn, r)
			_ = conn.Close()
		}
	}()
}

func (a *app) stopPluginSubscription() {
	owner := a.windowOwner()
	if owner.plugins.subCancel != nil {
		owner.plugins.subCancel()
		owner.plugins.subCancel = nil
	}
}

func (a *app) readPluginEvents(ctx context.Context, conn interface{ Close() error }, r *bufio.Reader) {
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var ev struct {
			PluginID string          `json:"pluginId"`
			Event    string          `json:"event"`
			Params   json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		switch ev.Event {
		case "plugin.reloaded", "plugin.stateChanged", "plugin.configChanged":
			a.runOnMainQuiet(func() {
				a.loadPluginsAndThemes()
				a.refreshPluginStatuses()
				a.refreshPluginDevices()
				a.markPluginsDirty()
				a.markDeviceDirty()
			})
		case "device.changed":
			a.runOnMain(func() {
				a.refreshPluginDevices()
			})
		case "surface.frame":
			var sig plugin.FrameSignal
			if json.Unmarshal(ev.Params, &sig) == nil && sig.SessionID != "" {
				a.onPluginSurfaceFrame(sig)
			}
		case "surface.state":
			var st plugin.SurfaceState
			if json.Unmarshal(ev.Params, &st) == nil && st.SessionID != "" {
				a.onPluginSurfaceState(st)
			}
		case "surface.cursor":
			var cur plugin.SurfaceCursor
			if json.Unmarshal(ev.Params, &cur) == nil && cur.SessionID != "" {
				a.onPluginSurfaceCursor(cur)
			}
		case "surface.present":
			var req plugin.SurfacePresentEvent
			if json.Unmarshal(ev.Params, &req) == nil && req.DeviceID != "" {
				a.onPluginSurfacePresent(ev.PluginID, req)
			}
		case "plugin.holdChanged":
			var h pluginHoldEvent
			if json.Unmarshal(ev.Params, &h) == nil && h.PluginID != "" && h.DeviceID != "" {
				a.onPluginHoldChanged(h)
			}
		}
	}
}

func (a *app) baseClient() *clientRef {
	owner := a.windowOwner()
	return &clientRef{a: owner}
}

type clientRef struct{ a *app }

func (cr *clientRef) rawClient() *client.Client {
	req := cr.a.request()
	if req.client != nil {
		return req.client
	}
	return cr.a.c
}

func (cr *clientRef) Call(ctx context.Context, method string, params, out any) error {
	c := cr.rawClient()
	if c == nil {
		return errors.New("daemon is still starting; try again in a moment")
	}
	return c.Call(ctx, method, params, out)
}

func (cr *clientRef) Open(ctx context.Context, method string, params, out any) (net.Conn, *bufio.Reader, error) {
	c := cr.rawClient()
	if c == nil {
		return nil, nil, errors.New("daemon is still starting; try again in a moment")
	}
	return c.Open(ctx, method, params, out)
}

func (a *app) hasDeviceProviderPlugin() bool {
	owner := a.windowOwner()
	for _, p := range owner.plugins.plugins {
		if p.Active() && p.Manifest.Contributes.DeviceProvider != nil {
			return true
		}
	}
	return false
}

func (a *app) runOnMain(fn func()) {
	owner := a.windowOwner()
	if owner.mainUpdate != nil {
		owner.mainUpdate(func() {
			fn()
			owner.markDirty()
		})
		return
	}
	// 无窗口时经 owner.update 入队 pending（有 postCtx 时同步 Post 唤醒主线程），
	// 严禁在后台 goroutine 直接执行 fn() 造成 UI 状态数据竞争。
	owner.update(fn)
}

// runOnMainQuiet 仅切回主线程执行 fn，不自动触发全局 markDirty；供高频画面帧等局部重绘路径使用。
func (a *app) runOnMainQuiet(fn func()) {
	owner := a.windowOwner()
	if owner.mainUpdate != nil {
		owner.mainUpdate(fn)
		return
	}
	owner.updateScoped(func() {}, fn)
}

func (ph *pluginHostState) setItemErr(id, msg string) {
	if ph.itemErr == nil {
		ph.itemErr = map[string]string{}
	}
	ph.itemErr[id] = msg
}

func (ph *pluginHostState) clearItemErr(id string) {
	if ph.itemErr != nil {
		delete(ph.itemErr, id)
	}
}

func pluginUpdatesEqual(a, b map[string]plugin.ReleaseManifest) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va.Version != vb.Version || va.ID != vb.ID {
			return false
		}
	}
	return true
}

func (a *app) runPluginBusyOp(id string, timeout time.Duration, clearNotice, reloadOnErr bool, work func(ctx context.Context, c *clientRef, home string) error) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if ph.busyID != "" {
		return
	}
	ph.busyID = id
	ph.clearItemErr(id)
	if clearNotice {
		ph.updateNotice = ""
		ph.updateNoticeErr = false
	}
	owner.markPluginsDirty()
	home := owner.home
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := work(ctx, c, home)
		owner.runOnMainQuiet(func() {
			owner.plugins.busyID = ""
			if err != nil {
				owner.plugins.setItemErr(id, errtext.Text(err))
			} else {
				owner.plugins.clearItemErr(id)
			}
			if err == nil || reloadOnErr {
				owner.loadPluginsAndThemes()
				owner.refreshPluginStatuses()
				owner.markDeviceDirty()
			}
			owner.markPluginsDirty()
		})
	}()
}

func (a *app) checkOfficialPluginUpdates(manual bool) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if ph.checkingUpdates {
		// 后台静默检查尚未返回时用户主动点击，直接复用本次在途请求并在完成后展示内联结果。
		if manual && !ph.manualCheckBusy {
			ph.manualCheckBusy = true
			ph.updateNotice = ""
			ph.updateNoticeErr = false
			owner.markPluginsDirty()
		}
		return
	}
	installed := make([]plugin.Installed, len(ph.plugins))
	copy(installed, ph.plugins)
	hasCheckable := false
	for _, p := range installed {
		if plugin.IsOfficialID(p.Manifest.ID) && p.State.Source != "link" && !p.IsSymlink {
			hasCheckable = true
			break
		}
	}
	if !hasCheckable {
		ph.updatesChecked = true
		if manual {
			ph.updateNotice = L().PluginsUpToDate()
			ph.updateNoticeErr = false
			owner.markPluginsDirty()
		}
		return
	}
	ph.checkingUpdates = true
	ph.updatesChecked = true
	if manual {
		ph.manualCheckBusy = true
		ph.updateNotice = ""
		ph.updateNoticeErr = false
		owner.markPluginsDirty()
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		found, err := plugin.CheckOfficialUpdates(ctx, installed, plugin.OfficialCatalog(), "", nil)
		owner.runOnMainQuiet(func() {
			wasManual := owner.plugins.manualCheckBusy
			owner.plugins.checkingUpdates = false
			owner.plugins.manualCheckBusy = false
			changed := false
			if len(found) > 0 {
				if !pluginUpdatesEqual(owner.plugins.updates, found) {
					owner.plugins.updates = found
					changed = true
				}
			} else if err == nil && len(owner.plugins.updates) > 0 {
				owner.plugins.updates = nil
				changed = true
			}
			if manual || wasManual {
				if err != nil {
					owner.plugins.updateNotice = errtext.Text(err)
					owner.plugins.updateNoticeErr = true
				} else if len(found) == 0 {
					owner.plugins.updateNotice = L().PluginsUpToDate()
					owner.plugins.updateNoticeErr = false
				} else {
					owner.plugins.updateNotice = L().PluginsUpdatesFound(len(found))
					owner.plugins.updateNoticeErr = false
				}
				owner.markPluginsDirty()
				return
			}
			if changed {
				if len(found) > 0 {
					owner.plugins.updateNotice = L().PluginsUpdatesFound(len(found))
					owner.plugins.updateNoticeErr = false
				}
				owner.markPluginsDirty()
			}
		})
	}()
}

func (a *app) installOfficialPlugin(entry plugin.OfficialEntry) {
	a.installOrUpdateOfficialPlugin(entry, false)
}

func (a *app) updateOfficialPlugin(entry plugin.OfficialEntry) {
	a.installOrUpdateOfficialPlugin(entry, true)
}

func (a *app) installOrUpdateOfficialPlugin(entry plugin.OfficialEntry, isUpdate bool) {
	owner := a.windowOwner()
	var installed plugin.Installed
	// manifest 有 20s 子超时，大包流式下载另有 30s 停滞保护，外层放宽至 5 分钟以免慢网速被提前截断。
	a.runPluginBusyOp(entry.ID, 5*time.Minute, true, false, func(ctx context.Context, c *clientRef, home string) error {
		reg, err := plugin.NewRegistry(home)
		if err == nil {
			installed, err = plugin.InstallOfficial(ctx, reg, entry, "", nil, func(id string) error {
				return c.Call(ctx, "plugin.stop", map[string]string{"id": id}, nil)
			})
		}
		if err == nil && len(installed.Manifest.Contributes.Skills) > 0 {
			_ = plugin.SyncPluginSkills("", installed)
		}
		if err == nil {
			_ = c.Call(ctx, "plugin.reload", map[string]string{"id": entry.ID}, nil)
			owner.runOnMainQuiet(func() {
				delete(owner.plugins.updates, entry.ID)
				if isUpdate && installed.Manifest.Version != "" {
					owner.plugins.updateNotice = L().PluginsUpdatedNotice(installed.Manifest.DisplayName(isChineseLocale()), installed.Manifest.Version)
					owner.plugins.updateNoticeErr = false
				}
				owner.markPluginsDirty()
			})
		}
		return err
	})
}

func (a *app) setPluginEnabled(id string, enabled bool) {
	method := "plugin.disable"
	if enabled {
		method = "plugin.enable"
	}
	a.runPluginBusyOp(id, 10*time.Second, false, true, func(ctx context.Context, c *clientRef, _ string) error {
		return c.Call(ctx, method, map[string]string{"id": id}, nil)
	})
}

func (a *app) stopPluginProcess(id string) {
	owner := a.windowOwner()
	if owner.plugins.stoppingID == id {
		return
	}
	owner.plugins.stoppingID = id
	owner.markPluginsDirty()
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := c.Call(ctx, "plugin.stop", map[string]string{"id": id}, nil)
		owner.runOnMainQuiet(func() {
			if owner.plugins.stoppingID == id {
				owner.plugins.stoppingID = ""
			}
			if err != nil {
				owner.plugins.setItemErr(id, errtext.Text(err))
			}
			owner.refreshPluginStatuses()
			owner.markPluginsDirty()
		})
	}()
}

func (a *app) removePluginByID(id string) {
	owner := a.windowOwner()
	a.runPluginBusyOp(id, 10*time.Second, false, true, func(ctx context.Context, c *clientRef, home string) error {
		_ = c.Call(ctx, "plugin.stop", map[string]string{"id": id}, nil)
		reg, err := plugin.NewRegistry(home)
		if err == nil {
			if inst, ok := reg.Get(id); ok {
				if len(inst.Manifest.Contributes.Skills) > 0 {
					_ = plugin.RemovePluginSkills("", inst)
				}
				err = os.RemoveAll(inst.Dir)
				if err == nil {
					err = reg.RemoveEntry(id)
				}
			}
		}
		_ = c.Call(ctx, "plugin.reload", map[string]string{"id": id}, nil)
		if err == nil {
			owner.runOnMainQuiet(func() {
				delete(owner.plugins.updates, id)
				owner.plugins.clearItemErr(id)
				owner.markPluginsDirty()
			})
		}
		return err
	})
}

func (a *app) runUserScript(sc plugin.Script) {
	owner := a.windowOwner()
	if owner.plugins.runningScript != "" {
		return
	}
	owner.plugins.runningScript = sc.Name
	owner.plugins.scriptNotice = ""
	owner.plugins.scriptNoticeErr = false
	owner.markPluginsDirty()
	home := owner.home
	sock := owner.c.Socket
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		var outBuf strings.Builder
		err := plugin.RunScript(ctx, sc, plugin.ScriptRunOptions{
			Home:       home,
			Socket:     sock,
			UseLoginSh: true,
			Stdout:     &outBuf,
			Stderr:     &outBuf,
		})
		owner.runOnMainQuiet(func() {
			owner.plugins.runningScript = ""
			if err != nil {
				owner.plugins.scriptNotice = errtext.Text(err)
				owner.plugins.scriptNoticeErr = true
			} else if msg := strings.TrimSpace(outBuf.String()); msg != "" {
				owner.plugins.scriptNotice = msg
				owner.plugins.scriptNoticeErr = false
			}
			owner.markPluginsDirty()
		})
	}()
}

func (a *app) openLocalDir(dir string) {
	_ = os.MkdirAll(dir, 0o700)
	_ = mygo.Shell.OpenPath(filepath.Clean(dir))
}

func (a *app) finishPluginAdd(dlg *pluginAddDialog, err error, onSuccess func()) {
	a.runOnMainQuiet(func() {
		if a.plugins.addDlg == dlg {
			dlg.busy = false
			if err != nil {
				dlg.err = errtext.Text(err)
				a.markPluginsDirty()
				return
			}
			a.plugins.addDlg = nil
		}
		a.plugins.err = ""
		a.loadPluginsAndThemes()
		a.refreshPluginStatuses()
		a.markPluginsDirty()
		a.markDeviceDirty()
		if onSuccess != nil {
			onSuccess()
		}
	})
}

func (a *app) runPluginAddInstall(install func(ctx context.Context, reg *plugin.Registry, stopFn func(string) error) (plugin.Installed, error)) {
	owner := a.windowOwner()
	dlg := owner.plugins.addDlg
	if dlg == nil || dlg.busy {
		return
	}
	dlg.busy = true
	dlg.err = ""
	home := owner.home
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		reg, err := plugin.NewRegistry(home)
		var inst plugin.Installed
		stopFn := func(id string) error {
			if c != nil {
				_ = c.Call(ctx, "plugin.stop", map[string]string{"id": id}, nil)
			}
			return nil
		}
		if err == nil {
			inst, err = install(ctx, reg, stopFn)
		}
		if err == nil && len(inst.Manifest.Contributes.Skills) > 0 {
			_ = plugin.SyncPluginSkills("", inst)
		}
		if err == nil && c != nil {
			_ = c.Call(ctx, "plugin.reload", map[string]string{"id": inst.Manifest.ID}, nil)
		}
		owner.finishPluginAdd(dlg, err, nil)
	}()
}

func (a *app) installLocalPluginPath(srcPath string, isDir bool) {
	if srcPath == "" {
		return
	}
	a.runPluginAddInstall(func(_ context.Context, reg *plugin.Registry, stopFn func(string) error) (plugin.Installed, error) {
		if isDir {
			return plugin.InstallFromDir(reg, srcPath, "local", stopFn)
		}
		return plugin.InstallFromArchive(reg, srcPath, "", "local", stopFn)
	})
}

func (a *app) installPluginURL() {
	owner := a.windowOwner()
	dlg := owner.plugins.addDlg
	if dlg == nil || dlg.busy {
		return
	}
	rawURL := strings.TrimSpace(dlg.url)
	if rawURL == "" {
		return
	}
	a.runPluginAddInstall(func(ctx context.Context, reg *plugin.Registry, stopFn func(string) error) (plugin.Installed, error) {
		return plugin.InstallFromURL(ctx, reg, rawURL, nil, stopFn)
	})
}

func (a *app) createPluginTemplate() {
	owner := a.windowOwner()
	dlg := owner.plugins.addDlg
	if dlg == nil || dlg.busy {
		return
	}
	id := strings.TrimSpace(dlg.tmplID)
	if id == "" {
		return
	}
	tmpl := "theme"
	if dlg.tmplKind == 1 {
		tmpl = "cli"
	}
	dlg.busy = true
	dlg.err = ""
	home := owner.home
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		createdDir := filepath.Join(plugin.PluginsDir(home), id)
		var err error
		if !plugin.ValidID(id) {
			err = fmt.Errorf("invalid plugin id %q", id)
		} else if _, statErr := os.Stat(createdDir); statErr == nil {
			err = fmt.Errorf("plugin %q already exists", id)
		} else {
			err = plugin.InitTemplate(createdDir, id, tmpl)
		}
		if err == nil {
			if reg, rerr := plugin.NewRegistry(home); rerr == nil {
				_ = reg.UpdateEntry(id, func(es *plugin.EntryState) {
					es.Enabled = true
					es.Source = "local"
					es.InstalledAt = time.Now().UTC()
				})
			}
			if c != nil {
				_ = c.Call(ctx, "plugin.reload", map[string]string{"id": id}, nil)
			}
		}
		owner.finishPluginAdd(dlg, err, func() {
			if createdDir != "" && owner.win != nil {
				owner.openLocalDir(createdDir)
			}
		})
	}()
}

func (a *app) submitNewUserScript() {
	owner := a.windowOwner()
	dlg := owner.plugins.scriptDlg
	if dlg == nil || dlg.busy {
		return
	}
	name := strings.TrimSpace(dlg.name)
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		dlg.err = errtext.Text(errors.New("invalid script name"))
		return
	}
	if !strings.Contains(name, ".") {
		name += ".sh"
	}
	body := strings.TrimSpace(dlg.body)
	shebang := "#!/usr/bin/env bash"
	rest := body
	if strings.HasPrefix(body, "#!") {
		if nl := strings.IndexByte(body, '\n'); nl >= 0 {
			shebang = strings.TrimRight(body[:nl], "\r")
			rest = strings.TrimLeft(body[nl+1:], "\r\n")
		} else {
			shebang = body
			rest = ""
		}
	}
	var sb strings.Builder
	sb.WriteString(shebang + "\n")
	if t := strings.TrimSpace(dlg.title); t != "" && !strings.Contains(rest, "@posse.title") {
		sb.WriteString("# @posse.title " + t + "\n")
	}
	if rest == "" {
		sb.WriteString("set -euo pipefail\necho \"ok\"\n")
	} else {
		sb.WriteString(rest + "\n")
	}
	dir := plugin.ScriptsDir(owner.home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		dlg.err = errtext.Text(err)
		return
	}
	target := filepath.Join(dir, name)
	if err := os.WriteFile(target, []byte(sb.String()), 0o755); err != nil {
		dlg.err = errtext.Text(err)
		return
	}
	owner.plugins.scriptDlg = nil
	owner.loadPluginsAndThemes()
}

func formatPluginMemory(kb uint64) string {
	if kb >= 1024 {
		return fmt.Sprintf("%.1f MB", float64(kb)/1024.0)
	}
	return fmt.Sprintf("%d KB", kb)
}

func isChineseLocale() bool {
	return strings.HasPrefix(strings.ToLower(string(errtext.Current())), "zh")
}
