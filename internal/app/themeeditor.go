package app

import (
	"context"

	"math"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/plugin"
	"posse/locales"
)

const (
	themeSlotBG = iota
	themeSlotFG
	themeSlotCursor
	themeSlotCursorText
	themeSlotSelection
	themeSlotSelectionText
	themeSlotANSI0
	themeSlotCount = themeSlotANSI0 + 16
)

type themeColorSlot struct {
	hex     string
	color   plugin.RGBA
	invalid bool
}

// themeEditorState 保存可视化自定义主题编辑器弹框的独立草稿状态（仅 windowOwner 持有），
// 实时预览期间不改写 owner.state 与 ui.json，取消或关闭窗口时无痕回滚。
type themeEditorState struct {
	open            bool
	editingPluginID string // 非空表示原地编辑已有的 custom.*/imported.* 插件
	name            string
	dark            bool
	preview         bool
	touched         bool
	saving          bool
	err             string
	notice          string
	focusName       bool

	slots       [themeSlotCount]themeColorSlot
	initial     [themeSlotCount]plugin.RGBA
	initialName string
	initialDark bool

	activeSlot int // -1 表示未展开内嵌 HSV 调色板
	pickH      float64
	pickS      float64
	pickV      float64
	opSeq      uint64 // 单调操作序号，拦截过期异步保存/删除回调覆盖新会话
}

var themeEditorAdjectives = []string{
	"Nordic", "Velvet", "Copper", "Alpine", "Solar", "Coastal", "Cedar", "Misty",
	"Obsidian", "Linen", "Amber", "Slate", "Indigo", "Harbor", "Mineral", "Cinder",
}

var themeEditorNouns = []string{
	"Studio", "Atelier", "Paper", "Dusk", "Forge", "Meadow", "Drift", "Cove",
	"Loom", "Canopy", "Quarry", "Mist", "Prism", "Ember", "Frost", "Tide",
}

func randomThemeEditorName(prev string) string {
	for range 6 {
		adj := themeEditorAdjectives[rand.IntN(len(themeEditorAdjectives))]
		noun := themeEditorNouns[rand.IntN(len(themeEditorNouns))]
		cand := adj + " " + noun
		if cand != prev {
			return cand
		}
	}
	return "Velvet Studio"
}

func themeSlotLabel(m locales.Messages, idx int) string {
	switch idx {
	case themeSlotBG:
		return m.ThemeEditorColorBackground()
	case themeSlotFG:
		return m.ThemeEditorColorText()
	case themeSlotCursor:
		return m.ThemeEditorColorCursor()
	case themeSlotCursorText:
		return m.ThemeEditorColorCursorText()
	case themeSlotSelection:
		return m.ThemeEditorColorSelection()
	case themeSlotSelectionText:
		return m.ThemeEditorColorSelectedText()
	}
	ansi := (idx - themeSlotANSI0) % 8
	switch ansi {
	case 0:
		return m.ThemeEditorColorBlack()
	case 1:
		return m.ThemeEditorColorRed()
	case 2:
		return m.ThemeEditorColorGreen()
	case 3:
		return m.ThemeEditorColorYellow()
	case 4:
		return m.ThemeEditorColorBlue()
	case 5:
		return m.ThemeEditorColorMagenta()
	case 6:
		return m.ThemeEditorColorCyan()
	default:
		return m.ThemeEditorColorWhite()
	}
}

func slotsFromResolvedTheme(res plugin.ResolvedTheme) [themeSlotCount]plugin.RGBA {
	bg := plugin.RGBA{R: res.Terminal.Background.R, G: res.Terminal.Background.G, B: res.Terminal.Background.B, A: 255}
	fg := res.Terminal.Foreground
	if fg.A == 0 {
		fg = res.UI.Text
	}
	fg = fg.Over(bg)
	cur := res.Terminal.Cursor
	if cur.A == 0 {
		cur = res.UI.Accent
	}
	cur = cur.Over(bg)
	curText := res.Terminal.CursorText
	if curText.A == 0 {
		curText = bg
	}
	curText = curText.Over(bg)
	sel := res.Terminal.Selection
	if sel.A == 0 {
		sel = res.UI.Selection
	}
	sel = sel.Over(bg)
	selText := res.Terminal.SelectionText
	if selText.A == 0 {
		selText = fg
	}
	selText = selText.Over(bg)

	var out [themeSlotCount]plugin.RGBA
	out[themeSlotBG] = bg
	out[themeSlotFG] = fg
	out[themeSlotCursor] = cur
	out[themeSlotCursorText] = curText
	out[themeSlotSelection] = sel
	out[themeSlotSelectionText] = selText
	for i := range 16 {
		c := res.Terminal.Palette[i]
		if c.A == 0 {
			c = plugin.DefaultResolvedTheme(res.Dark).Terminal.Palette[i]
		}
		out[themeSlotANSI0+i] = c.Over(bg)
	}
	return out
}

func (te *themeEditorState) loadColors(cols [themeSlotCount]plugin.RGBA) {
	for i := range themeSlotCount {
		c := plugin.RGBA{R: cols[i].R, G: cols[i].G, B: cols[i].B, A: 255}
		te.slots[i] = themeColorSlot{
			hex:   plugin.FormatHex(c),
			color: c,
		}
	}
}

func (te *themeEditorState) buildPaletteInput() plugin.TerminalPaletteInput {
	appearance := "light"
	if te.dark {
		appearance = "dark"
	}
	in := plugin.TerminalPaletteInput{
		Name:       strings.TrimSpace(te.name),
		Appearance: appearance,
		Background: te.slots[themeSlotBG].color,
		Foreground: te.slots[themeSlotFG].color,
		Cursor:     te.slots[themeSlotCursor].color,
		CursorText: te.slots[themeSlotCursorText].color,
		Selection:  te.slots[themeSlotSelection].color,
		SelText:    te.slots[themeSlotSelectionText].color,
	}
	for i := range 16 {
		in.Palette[i] = te.slots[themeSlotANSI0+i].color
	}
	return in
}

func (te *themeEditorState) deriveResolved() plugin.ResolvedTheme {
	return plugin.DeriveThemeFromTerminalColors(te.buildPaletteInput())
}

func (te *themeEditorState) hasInvalidHex() bool {
	for i := range themeSlotCount {
		if te.slots[i].invalid {
			return true
		}
	}
	return false
}

func (te *themeEditorState) isDirty() bool {
	if te.name != te.initialName || te.dark != te.initialDark {
		return true
	}
	for i := range themeSlotCount {
		if te.slots[i].invalid || te.slots[i].color != te.initial[i] {
			return true
		}
	}
	return false
}

// openNewThemeEditor 打开新建自定义主题的可视化编辑器（按 dark 初始化默认色板）。
func (a *app) openNewThemeEditor(m locales.Messages, dark bool) {
	seed := plugin.DefaultResolvedTheme(dark)
	name := m.ThemeEditorUntitledLight()
	if dark {
		name = m.ThemeEditorUntitledDark()
	}
	a.openThemeEditorWithSeed("", name, dark, seed, false)
}

// openEditThemeEditor 打开已有 custom.*/imported.* 主题的原地编辑模式。
func (a *app) openEditThemeEditor(opt pluginThemeOption) {
	a.openThemeEditorWithSeed(opt.PluginID, opt.Name, opt.Appearance == "dark" || opt.Resolved.Dark, opt.Resolved, true)
}

// isSingleThemeCustomPlugin 确认插件是用户可原地编辑/删除的单主题本地自定义或导入插件。
func (a *app) isSingleThemeCustomPlugin(pluginID string) bool {
	if !plugin.IsEditableCustomThemePlugin(pluginID) {
		return false
	}
	owner := a.windowOwner()
	for _, p := range owner.plugins.plugins {
		if p.Manifest.ID == pluginID {
			return len(p.Manifest.Contributes.Themes) == 1
		}
	}
	return false
}

// openDuplicateThemeEditor 基于任意内置或插件主题拷贝出新主题草稿进行微调。
func (a *app) openDuplicateThemeEditor(m locales.Messages, name string, dark bool, base plugin.ResolvedTheme) {
	dupName := strings.TrimSpace(name)
	if dupName == "" {
		dupName = randomThemeEditorName("")
	} else {
		dupName = m.ThemeEditorCopyName(dupName)
	}
	a.openThemeEditorWithSeed("", dupName, dark, base, true)
}

func (a *app) openThemeEditorWithSeed(editingPluginID, name string, dark bool, seed plugin.ResolvedTheme, touched bool) {
	owner := a.windowOwner()
	if owner.themePick.open {
		owner.cancelThemePicker()
	}
	nextSeq := owner.themeEdit.opSeq + 1
	cols := slotsFromResolvedTheme(seed)
	owner.themeEdit = themeEditorState{
		open:            true,
		editingPluginID: editingPluginID,
		name:            name,
		dark:            dark,
		preview:         true,
		touched:         touched,
		focusName:       true,
		initial:         cols,
		initialName:     name,
		initialDark:     dark,
		activeSlot:      -1,
		opSeq:           nextSeq,
	}
	owner.themeEdit.loadColors(cols)
	owner.applyActiveThemes()
	owner.invalidateAllWindows()
}

// closeThemeEditor 关闭可视化主题编辑器并无痕恢复原主题。
func (a *app) closeThemeEditor() {
	owner := a.windowOwner()
	if !owner.themeEdit.open {
		return
	}
	owner.themeEdit.opSeq++
	owner.themeEdit.open = false
	owner.themeEdit.activeSlot = -1
	owner.themeEdit.saving = false
	owner.themeEdit.err = ""
	owner.themeEdit.notice = ""
	owner.applyActiveThemes()
	owner.invalidateAllWindows()
}

func (a *app) themeEditorSetDark(m locales.Messages, dark bool) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	if te.dark == dark {
		return
	}
	te.dark = dark
	if !te.touched && te.editingPluginID == "" {
		// 全新未改动草稿切换浅/深色时自动切换对应起步色板与默认名。
		seed := plugin.DefaultResolvedTheme(dark)
		cols := slotsFromResolvedTheme(seed)
		te.loadColors(cols)
		te.initial = cols
		te.initialDark = dark
		if te.name == m.ThemeEditorUntitledLight() || te.name == m.ThemeEditorUntitledDark() {
			if dark {
				te.name = m.ThemeEditorUntitledDark()
			} else {
				te.name = m.ThemeEditorUntitledLight()
			}
			te.initialName = te.name
		}
		te.activeSlot = -1
	}
	if te.preview {
		owner.applyActiveThemes()
	}
	owner.invalidateAllWindows()
}

func (a *app) themeEditorSeedFromPreset(seed plugin.ResolvedTheme) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	cols := slotsFromResolvedTheme(seed)
	te.dark = seed.Dark
	te.loadColors(cols)
	te.touched = true
	te.err = ""
	te.notice = ""
	if te.activeSlot >= 0 && te.activeSlot < themeSlotCount {
		te.pickH, te.pickS, te.pickV = themeEditorHSVFromRGBA(te.slots[te.activeSlot].color)
	}
	if te.preview {
		owner.applyActiveThemes()
	}
	owner.invalidateAllWindows()
}

func (a *app) themeEditorRevert() {
	owner := a.windowOwner()
	te := &owner.themeEdit
	te.name = te.initialName
	te.dark = te.initialDark
	te.loadColors(te.initial)
	te.touched = te.editingPluginID != ""
	te.err = ""
	te.notice = ""
	te.activeSlot = -1
	if te.preview {
		owner.applyActiveThemes()
	}
	owner.invalidateAllWindows()
}

func (a *app) themeEditorApplySlotColor(idx int, c plugin.RGBA) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	if idx < 0 || idx >= themeSlotCount {
		return
	}
	opaque := plugin.RGBA{R: c.R, G: c.G, B: c.B, A: 255}
	te.slots[idx].color = opaque
	te.slots[idx].hex = plugin.FormatHex(opaque)
	te.slots[idx].invalid = false
	te.touched = true
	te.err = ""
	te.notice = ""
	if te.preview {
		owner.applyActiveThemes()
	}
}

func (a *app) saveThemeEditor(m locales.Messages) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	if te.saving {
		return
	}
	if strings.TrimSpace(te.name) == "" {
		te.err = errtext.Text(errThemeNameRequired)
		return
	}
	if te.hasInvalidHex() {
		te.err = m.ThemeEditorInvalidHex()
		return
	}
	te.saving = true
	te.err = ""
	te.notice = ""
	te.opSeq++
	seq := te.opSeq
	home := owner.home
	existingID := te.editingPluginID
	in := te.buildPaletteInput()
	c := owner.baseClient()
	go func() {
		res, err := plugin.SaveCustomTheme(home, existingID, in)
		if err == nil && c != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = c.Call(ctx, "plugin.reload", map[string]string{"id": res.PluginID}, nil)
			cancel()
		}
		owner.runOnMain(func() {
			owner.finishThemeEditorSave(seq, res, err)
		})
	}()
}

// saveThemeEditorSync 同步落盘并应用自定义主题，供单测直接调用。
func (a *app) saveThemeEditorSync(m locales.Messages) error {
	owner := a.windowOwner()
	te := &owner.themeEdit
	if strings.TrimSpace(te.name) == "" {
		te.err = errtext.Text(errThemeNameRequired)
		return errThemeNameRequired
	}
	if te.hasInvalidHex() {
		te.err = m.ThemeEditorInvalidHex()
		return errThemeInvalidHex
	}
	te.opSeq++
	seq := te.opSeq
	res, err := plugin.SaveCustomTheme(owner.home, te.editingPluginID, te.buildPaletteInput())
	owner.finishThemeEditorSave(seq, res, err)
	return err
}

func (te *themeEditorState) buildExportResolved(m locales.Messages) (plugin.ResolvedTheme, error) {
	if te.hasInvalidHex() {
		return plugin.ResolvedTheme{}, errThemeInvalidHex
	}
	in := te.buildPaletteInput()
	if strings.TrimSpace(in.Name) == "" {
		if te.dark {
			in.Name = m.ThemeEditorUntitledDark()
		} else {
			in.Name = m.ThemeEditorUntitledLight()
		}
	}
	res := plugin.DeriveThemeFromTerminalColors(in)
	res.Name = in.Name
	return res, nil
}

// exportThemeEditor 弹出系统保存框将当前可视化编辑器草稿导出为标准 Posse JSON 主题文件。
func (a *app) exportThemeEditor(m locales.Messages) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	if te.saving {
		return
	}
	res, err := te.buildExportResolved(m)
	if err != nil {
		te.err = m.ThemeEditorInvalidHex()
		te.notice = ""
		return
	}
	te.err = ""
	te.notice = ""
	seq := te.opSeq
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
			owner.runOnMain(func() { owner.finishThemeEditorExport(seq, m, res.Name, "", err) })
			return
		}
		if strings.TrimSpace(dst) == "" {
			return
		}
		if filepath.Ext(dst) == "" {
			dst += ".json"
		}
		err = plugin.ExportThemeFile(dst, res)
		owner.runOnMain(func() { owner.finishThemeEditorExport(seq, m, res.Name, dst, err) })
	}()
}

// exportThemeEditorSync 同步导出当前编辑器草稿到指定路径，供单测直接验收。
func (a *app) exportThemeEditorSync(m locales.Messages, dstPath string) error {
	owner := a.windowOwner()
	te := &owner.themeEdit
	res, err := te.buildExportResolved(m)
	if err != nil {
		te.err = m.ThemeEditorInvalidHex()
		te.notice = ""
		return err
	}
	seq := te.opSeq
	err = plugin.ExportThemeFile(dstPath, res)
	owner.finishThemeEditorExport(seq, m, res.Name, dstPath, err)
	return err
}

func (a *app) finishThemeEditorExport(seq uint64, m locales.Messages, name, dstPath string, err error) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	owner.finishThemeExport(name, dstPath, err)
	if te.opSeq != seq || !te.open {
		return
	}
	if err != nil {
		te.err = errtext.Text(err)
		te.notice = ""
	} else {
		te.err = ""
		te.notice = m.SettingsThemeExportSuccess(name)
	}
	owner.invalidateAllWindows()
}

func (a *app) finishThemeEditorSave(seq uint64, res plugin.ImportedThemeResult, err error) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	if te.opSeq != seq {
		// 会话已关闭或开启了新编辑会话，仅静默刷新插件清单，不篡改当前编辑器与激活主题。
		if err == nil {
			owner.loadPluginsAndThemes()
			owner.invalidateAllWindows()
		}
		return
	}
	te.saving = false
	if err != nil {
		te.err = errtext.Text(err)
		owner.invalidateAllWindows()
		return
	}
	te.open = false
	te.activeSlot = -1
	te.err = ""
	// 原地把深色改为浅色（或反之）时清理另一侧残留的失效旧槽位 ID。
	prefix := res.PluginID + ":"
	if res.Appearance == "light" && strings.HasPrefix(owner.state.ThemeDark, prefix) {
		owner.state.ThemeDark = ""
	} else if res.Appearance == "dark" && strings.HasPrefix(owner.state.ThemeLight, prefix) && owner.state.ThemeSplit {
		owner.state.ThemeLight = ""
	}
	owner.loadPluginsAndThemes()
	if owner.state.ThemeSplit {
		if res.Appearance == "dark" {
			owner.state.ThemeDark = res.ScopedID
			if owner.state.Theme == "light" {
				owner.state.Theme = "dark"
			}
		} else {
			owner.state.ThemeLight = res.ScopedID
			if owner.effectiveThemeDark() {
				owner.state.Theme = "light"
			}
		}
		owner.saveState()
		owner.applyActiveThemes()
	} else {
		selected := false
		for _, fam := range owner.plugins.families {
			if fam.PluginID == res.PluginID {
				owner.selectThemeFamily(fam, false)
				selected = true
				break
			}
		}
		// 点击「保存并应用」保存单变体浅色主题时，若当前有效外观为深色，同步切到浅色外观保证所见即所得。
		if res.Appearance == "light" && owner.effectiveThemeDark() {
			owner.state.Theme = "light"
		}
		owner.saveState()
		if !selected || res.Appearance == "light" {
			owner.applyActiveThemes()
		}
	}
	owner.refreshMenu()
	owner.invalidateAllWindows()
}

// deleteCustomTheme 删除自定义或导入的本地 L0 主题插件，若当前正选中该主题则安全回退内置默认。
func (a *app) deleteCustomTheme(pluginID string) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	var editorSeq uint64
	if te.open && te.editingPluginID == pluginID {
		if te.saving {
			return
		}
		te.saving = true
		te.err = ""
		te.opSeq++
		editorSeq = te.opSeq
		owner.invalidateAllWindows()
	}
	home := owner.home
	c := owner.baseClient()
	go func() {
		err := plugin.DeleteCustomTheme(home, pluginID)
		if err == nil && c != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = c.Call(ctx, "plugin.reload", map[string]string{}, nil)
			cancel()
		}
		owner.runOnMain(func() {
			owner.finishDeleteCustomTheme(pluginID, editorSeq, err)
		})
	}()
}

// deleteCustomThemeSync 同步删除自定义主题，供单测直接调用。
func (a *app) deleteCustomThemeSync(pluginID string) error {
	owner := a.windowOwner()
	err := plugin.DeleteCustomTheme(owner.home, pluginID)
	owner.finishDeleteCustomTheme(pluginID, 0, err)
	return err
}

func (a *app) finishDeleteCustomTheme(pluginID string, editorSeq uint64, err error) {
	owner := a.windowOwner()
	te := &owner.themeEdit
	if err != nil {
		msg := errtext.Text(err)
		if te.open && te.editingPluginID == pluginID && (editorSeq == 0 || te.opSeq == editorSeq) {
			te.saving = false
			te.err = msg
		} else {
			owner.plugins.themeImportErr = msg
		}
		owner.invalidateAllWindows()
		return
	}
	if te.open && te.editingPluginID == pluginID && (editorSeq == 0 || te.opSeq == editorSeq) {
		te.opSeq++
		te.open = false
		te.saving = false
		te.activeSlot = -1
		te.err = ""
	}
	prefix := pluginID + ":"
	changed := false
	if strings.HasPrefix(owner.state.ThemeLight, prefix) {
		owner.state.ThemeLight = ""
		changed = true
	}
	if strings.HasPrefix(owner.state.ThemeDark, prefix) {
		owner.state.ThemeDark = ""
		changed = true
	}
	// 非分离模式下删掉单变体主题后，若剩余单侧槽位不匹配任何家族，一并归回默认避免误跳进 ThemeSplit 双槽。
	if changed && !owner.state.ThemeSplit && (owner.state.ThemeLight != "" || owner.state.ThemeDark != "") {
		matched := false
		for _, fam := range owner.plugins.families {
			if fam.PluginID != pluginID && owner.isThemeFamilySelectedState(fam, owner.state.ThemeLight, owner.state.ThemeDark, false) {
				matched = true
				break
			}
		}
		if !matched {
			owner.state.ThemeLight = ""
			owner.state.ThemeDark = ""
		}
	}
	if changed {
		owner.saveState()
	}
	owner.plugins.themeImportName = ""
	owner.plugins.themeImportErr = ""
	owner.plugins.themeExportName = ""
	owner.plugins.themeExportPath = ""
	owner.plugins.themeExportErr = ""
	owner.loadPluginsAndThemes()
	owner.invalidateAllWindows()
}

// themeEditorDialog 渲染 Rex 风格可视化自定义主题编辑器弹框。
func (a *app) themeEditorDialog() {
	c := ui.Current()
	owner := a.windowOwner()
	te := &owner.themeEdit
	if !te.open {
		return
	}
	open := true
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		t, p, m := c.Theme(), colors(c.Theme()), L()
		zh := isChineseLocale()
		ui.Column().Style(style.Width(themeEditorModalWidth()), style.MaxWidth(style.Percent(100)), style.Shrink(1), style.MinHeight(0), style.Gap(8)).Children(func() {
			// 1. 顶栏（固定不随滚动区卷走）：调色板徽标 + 标题输入框（带随机骰子）+ 浅/深色切换胶囊
			ui.Row().Style(style.Gap(12), style.Align(style.Center), style.Padding(0, 0, 4, 0), style.NoShrink(true)).Children(func() {
				themeEditorBadge()
				nameBg := p.card
				if t.Dark {
					nameBg = p.fill
				}
				// TODO(mygo 1.0): .Background(nameBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				nameBox := ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Height(themeEditorNameHeight()), style.Padding(0, 6, 0, 12), style.Gap(6), style.Radius(rControl), style.Background(nameBg), style.Align(style.Center))
				var nameIn ui.Element
				nameBox.Children(func() {
					// TODO(mygo 1.0): ui.TextInputBase takes a signal in 1.0, not a pointer: keep te.name in a *ui.Signal and pass it
					nameIn = ui.TextInputBase(&te.name).
						Placeholder(m.ThemeEditorNamePlaceholder()).Key("te-name").
						Label(m.ThemeEditorNamePlaceholder()).
						Style(style.FontSize(fsTitle), style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					if te.focusName {
						// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
						nameIn.Focus()
						te.focusName = false
					}
					// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
					if nameIn.Changed() {
						te.err = ""
						te.notice = ""
					}
					// TODO(mygo 1.0): this handler changes te.name, te.err, te.notice, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					iconButtonSized(iconDice, m.ThemeEditorRandomName(), compactBox(), smallIcon()).
						Tooltip(m.ThemeEditorRandomName()).OnClick(func() {
						te.name = randomThemeEditorName(te.name)
						te.err = ""
						te.notice = ""
					})
				})
				themeEditorNameBox(nameBox, nameIn.Focused())

				badgeIcon := iconSun
				badgeLabel := m.ThemeEditorLightBadge()
				if te.dark {
					badgeIcon = iconMoon
					badgeLabel = m.ThemeEditorDarkBadge()
				}
				// TODO(mygo 1.0): themeEditorAppearancePill no longer takes a context: give the key to the element it makes with .Key
				themeEditorAppearancePill(badgeIcon, badgeLabel).OnClick(func() {
					owner.themeEditorSetDark(m, !te.dark)
				})
			})

			// 中间主体放入可滚动容器，确保最小窗口高度或大字号下底栏主操作按钮始终可见可点。
			ui.ScrollView().Key("te-scroll").Style(style.Shrink(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Gap(8)).Children(func() {
					// 2. Colors 标题行：左侧标题 + 基于预设下拉，右侧实时预览开关
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(m.ThemeEditorColorsTitle()).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwBold)))
						// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
						menuButton(compactButton(m.ThemeEditorSeedFrom()), func(pm *popMenu) {
							for _, fam := range owner.plugins.families {
								label := themeFamilyLabel(m, zh, fam)
								if fam.Light != nil && fam.Dark != nil {
									if pm.Item(label + " (" + m.SettingsThemeLight() + ")").Chosen() {
										owner.themeEditorSeedFromPreset(fam.Light.Resolved)
									}
									if pm.Item(label + " (" + m.SettingsThemeDark() + ")").Chosen() {
										owner.themeEditorSeedFromPreset(fam.Dark.Resolved)
									}
								} else if fam.Dark != nil {
									if pm.Item(label).Chosen() {
										owner.themeEditorSeedFromPreset(fam.Dark.Resolved)
									}
								} else if fam.Light != nil {
									if pm.Item(label).Chosen() {
										owner.themeEditorSeedFromPreset(fam.Light.Resolved)
									}
								}
							}
						})
						ui.Spacer()
						ui.Text(m.ThemeEditorLivePreview()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
						prevOn := te.preview
						// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep prevOn in a *ui.Signal and pass it
						// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
						// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if ui.Switch(&prevOn).Key("te-preview").Label(m.ThemeEditorLivePreview()).Changed() {
							te.preview = prevOn
							owner.applyActiveThemes()
							owner.invalidateAllWindows()
						}
					})

					// 3. 三组色卡容器（6 终端基础色 + 8 ANSI 标准色 + 8 ANSI 亮色）
					settingsGroupCard().Style(style.Padding(8, 12), style.Gap(8)).Children(func() {
						owner.themeEditorColorRow(m.ThemeEditorTerminalGroup(), 0, 6, 8)
						owner.themeEditorColorRow(m.ThemeEditorANSIStandard(), themeSlotANSI0, 8, 6)
						owner.themeEditorColorRow(m.ThemeEditorANSIBright(), themeSlotANSI0+8, 8, 6)
					})

					// 4. 点击任一色块时展开的内嵌 HSV 调色板
					if te.activeSlot >= 0 && te.activeSlot < themeSlotCount {
						owner.themeEditorHSVPicker()
					}

					// 5. 校验或保存/导出反馈条
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if te.err != "" {
						ui.Row().Key("te-err").Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, style.Palette.Danger)), style.Align(style.Center)).Children(func() {
							ui.Text(te.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
						})
					} else if te.notice != "" {
						// TODO(mygo 1.0): .Background(soft(t, p.sage)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Row().Key("te-notice").Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, p.sage)), style.Align(style.Center)).Children(func() {
							// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Text(te.notice).Style(style.FontSize(fsSmall), style.TextColor(p.sage))
						})
					}
				})
			})

			// 6. 底栏（固定）：左 还原 + 导出（+ 编辑态柔红删除胶囊），右 取消 + 保存并应用全圆角胶囊
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Padding(4, 0, 0, 0), style.NoShrink(true)).Children(func() {
				dirty := te.isDirty()
				// TODO(mygo 1.0): pillGhostButton no longer takes a context: give the key to the element it makes with .Key
				pressable(pillGhostButton(m.ThemeEditorRevert(), !dirty || te.saving)).OnClick(func() {
					owner.themeEditorRevert()
				})
				// TODO(mygo 1.0): pillButton no longer takes a context: give the key to the element it makes with .Key
				pressable(pillButton(m.ThemeEditorExport())).Disabled(te.saving).OnClick(func() {
					owner.exportThemeEditor(m)
				})
				if te.editingPluginID != "" {
					// TODO(mygo 1.0): pillDangerButton no longer takes a context: give the key to the element it makes with .Key
					pressable(pillDangerButton(m.SettingsThemeDeleteMenu())).Disabled(te.saving).OnClick(func() {
						pid := te.editingPluginID
						delName := te.name
						owner.settingsConfirm(
							m.SettingsThemeDeleteTitle(delName),
							m.SettingsThemeDeleteBody(),
							m.CommonDelete(),
							func() { owner.deleteCustomTheme(pid) },
						)
					})
				}
				ui.Spacer()
				// TODO(mygo 1.0): pillButton no longer takes a context: give the key to the element it makes with .Key
				pressable(pillButton(m.CommonCancel())).Disabled(te.saving).OnClick(func() {
					owner.closeThemeEditor()
				})
				// TODO(mygo 1.0): pillAccentButton no longer takes a context: give the key to the element it makes with .Key
				pressable(pillAccentButton(m.ThemeEditorSaveApply())).Disabled(te.saving).OnClick(func() {
					owner.saveThemeEditor(m)
				})
			})
		})
	}).Key("theme-editor")

	if !open && !te.saving {
		owner.closeThemeEditor()
	}
}

func (a *app) themeEditorColorRow(heading string, start, count int, gap float32) {
	c := ui.Current()
	owner := a.windowOwner()
	te := &owner.themeEdit
	t, p, m := c.Theme(), colors(c.Theme()), L()
	hexBg := p.card
	if t.Dark {
		hexBg = p.canvas
	}
	ui.Column().Key("te-grp:" + heading).Style(style.Gap(6)).Children(func() {
		ui.Text(heading).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwBold)), style.TextColor(style.Palette.Text))
		ui.Row().Style(style.Gap(gap), style.Align(style.Start)).Children(func() {
			for i := 0; i < count; i++ {
				idx := start + i
				slot := &te.slots[idx]
				label := themeSlotLabel(m, idx)
				active := te.activeSlot == idx
				ui.Column().Key(idx).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(4)).Children(func() {
					ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					// TODO(mygo 1.0): .Background(hexBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					card := ui.Column().Style(style.Radius(rRow), style.Background(hexBg), style.Overflow(style.Clip))
					card.Children(func() {
						// TODO(mygo 1.0): .Background(pluginColor(slot.color)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						swBtn := ui.ButtonBase().Key("sw").Style(style.Width(style.Percent(100)), style.Height(themeEditorSwatchTopHeight()), style.Background(pluginColor(slot.color)), style.Cursor(style.CursorPointer)).Label(label)
						// TODO(mygo 1.0): this handler changes te.activeSlot, te.pickH, te.pickS, te.pickV, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						swBtn.OnClick(func() {
							if te.activeSlot == idx {
								te.activeSlot = -1
							} else {
								te.activeSlot = idx
								h, s, v := themeEditorHSVFromRGBA(slot.color)
								// 无彩色（黑/白/灰，S==0）时保留上次色相，微调中性色更顺手。
								if s > 0.001 {
									te.pickH = h
								}
								te.pickS, te.pickV = s, v
							}
						})
						themeEditorSwatchDivider()
						// TODO(mygo 1.0): .Background(hexBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						inRow := ui.Row().Style(style.Height(themeEditorSwatchInputHeight()), style.Padding(0, 2), style.Align(style.Center), style.Background(hexBg))
						inRow.Children(func() {
							// TODO(mygo 1.0): ui.TextInputBase takes a signal in 1.0, not a pointer: keep slot.hex in a *ui.Signal and pass it
							in := ui.TextInputBase(&slot.hex).Key("hex").
								Style(style.Font(monoFont), style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextAlign(style.Center), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Label(label)
							// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
							if in.Changed() {
								raw := strings.TrimSpace(slot.hex)
								if raw != "" && !strings.HasPrefix(raw, "#") {
									raw = "#" + raw
								}
								parsed, err := plugin.ParseColor(raw)
								if err != nil || parsed.A == 0 {
									slot.invalid = true
								} else {
									slot.invalid = false
									slot.color = plugin.RGBA{R: parsed.R, G: parsed.G, B: parsed.B, A: 255}
									te.touched = true
									te.err = ""
									if te.activeSlot == idx {
										te.pickH, te.pickS, te.pickV = themeEditorHSVFromRGBA(slot.color)
									}
									if te.preview {
										owner.applyActiveThemes()
									}
								}
							}
						})
					})
					themeEditorSwatchCard(card, active, slot.invalid)
				})
			}
		})
	})
}

func (a *app) themeEditorHSVPicker() {
	c := ui.Current()
	owner := a.windowOwner()
	te := &owner.themeEdit
	idx := te.activeSlot
	t, p, m := c.Theme(), colors(c.Theme()), L()
	slot := &te.slots[idx]
	thumbR := themeEditorSliderThumbRadius()

	// TODO(mygo 1.0): settingsGroupCard no longer takes a context: give the key to the element it makes with .Key
	settingsGroupCard().Style(style.Padding(8, 12)).Children(func() {
		ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
			// 左侧 2D 饱和度 × 明度选色板
			pad := ui.Box().Key("te-sv-pad").Style(style.Width(themeEditorPickerPadW()), style.Height(themeEditorPickerPadH()), style.NoShrink(true), style.Cursor(style.CursorPointer))
			hue, sat, val := te.pickH, te.pickS, te.pickV
			padBorder := p.line
			pad.Draw(func(pt *ui.Painter, r ui.Rect) {
				paintThemeEditorSVPad(pt, r, hue, sat, val, padBorder)
			})
			// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
			_, _, dragged := pad.Dragged()
			// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
			if pad.Pressed() || dragged {
				// TODO(mygo 1.0): PointerPosition is gone: .OnPointerMove(func(x, y float32) { … }), or X and Y of .OnPointer's ui.PointerEvent
				px, py, _ := pad.PointerPosition()
				b := pad.Bounds()
				if b.W > 0 && b.H > 0 {
					te.pickS = max(0, min(1, float64(px/b.W)))
					te.pickV = max(0, min(1, float64(1-py/b.H)))
					owner.themeEditorApplySlotColor(idx, themeEditorRGBAFromHSV(te.pickH, te.pickS, te.pickV))
				}
			}

			// 右侧三段均衡工作台：顶行色值读数 + 中段色相滑条 + 底段明度滑条，与左侧 2D 面板严丝合缝对齐
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					themeEditorPreviewChip(slot.color)
					ui.Text(themeSlotLabel(m, idx)).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwBold)))
					// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center), style.NoShrink(true)).Children(func() {
						ui.Text(plugin.FormatHex(slot.color)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.FontFeatures("tnum"), style.TextColor(style.Palette.Text))
					})
					ui.Textf("H %d°  S %d%%  B %d%%",
						int(math.Round(te.pickH)),
						int(math.Round(te.pickS*100)),
						int(math.Round(te.pickV*100)),
					).Style(style.FontSize(fsSmall), style.Font(monoFont), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					ui.Spacer()
					// TODO(mygo 1.0): this handler changes te.activeSlot, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).OnClick(func() {
						te.activeSlot = -1
					})
				})

				ui.Column().Style(style.Gap(2)).Children(func() {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(m.ThemeEditorHue()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
						ui.Spacer()
						ui.Textf("%d°", int(math.Round(te.pickH))).Style(style.FontSize(fsSmall), style.Font(monoFont), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
					})
					bar := ui.Box().Key("te-hue-bar").Style(style.Width(style.Percent(100)), style.Height(themeEditorSliderBoxH()), style.Cursor(style.CursorPointer))
					barHue := te.pickH
					barBorder := p.line
					bar.Draw(func(pt *ui.Painter, r ui.Rect) {
						paintThemeEditorHueBar(pt, r, barHue, barBorder)
					})
					_, _, hDrag := bar.Dragged()
					// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
					if bar.Pressed() || hDrag {
						px, _, _ := bar.PointerPosition()
						b := bar.Bounds()
						if span := b.W - 2*thumbR; span > 0 {
							ratio := max(0, min(1, float64((px-thumbR)/span)))
							te.pickH = ratio * 359.9
							owner.themeEditorApplySlotColor(idx, themeEditorRGBAFromHSV(te.pickH, te.pickS, te.pickV))
						}
					}
				})

				ui.Column().Style(style.Gap(2)).Children(func() {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(m.ThemeEditorBrightness()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
						ui.Spacer()
						ui.Textf("%d%%", int(math.Round(te.pickV*100))).Style(style.FontSize(fsSmall), style.Font(monoFont), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
					})
					vBar := ui.Box().Key("te-val-bar").Style(style.Width(style.Percent(100)), style.Height(themeEditorSliderBoxH()), style.Cursor(style.CursorPointer))
					vHue, vSat, vVal := te.pickH, te.pickS, te.pickV
					vBorder := p.line
					vBar.Draw(func(pt *ui.Painter, r ui.Rect) {
						paintThemeEditorBrightnessBar(pt, r, vHue, vSat, vVal, vBorder)
					})
					_, _, vDrag := vBar.Dragged()
					// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
					if vBar.Pressed() || vDrag {
						px, _, _ := vBar.PointerPosition()
						b := vBar.Bounds()
						if span := b.W - 2*thumbR; span > 0 {
							te.pickV = max(0, min(1, float64((px-thumbR)/span)))
							owner.themeEditorApplySlotColor(idx, themeEditorRGBAFromHSV(te.pickH, te.pickS, te.pickV))
						}
					}
				})
			})
		})
	})
}

var (
	errThemeNameRequired = errLiteral("theme name is required")
	errThemeInvalidHex   = errLiteral("invalid hex color")
)

type errLiteral string

func (e errLiteral) Error() string { return string(e) }
