package app

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/locales"
)

// 设置页「快捷键」：按快捷键表（keymap.go）分组列出，可以搜索；点一组键录新的，行尾的 + 再加一组，
// 改过的行有"恢复默认"。录的时候窗口快捷键一律不认（pressed），按键都交给录制框。

// keyRecording 是正在录的一项：idx 是换掉第几组键，-1 是新加一组。
type keyRecording struct {
	id    string
	idx   int
	focus bool   // 下一帧把焦点给录制框
	hint  string // 按了不能用的键时的说明
}

func (a *app) keySettings() {
	q := strings.ToLower(strings.TrimSpace(a.keyQuery))
	ui.Column().Style(s.Gap(6)).Children(func() {
		clearableField(&a.keyQuery, L().KeysSearch(), a.markDirty).OnChange(func() {
			a.markDirty()
		})
		ui.Text(L().KeysNote()).
			Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5), s.Padding(0, 6))
	})
	var groups []keyGroup
	byGroup := map[keyGroup][]*keyAction{}
	for i := range allKeyActions {
		ka := &allKeyActions[i]
		if q != "" && !keyMatches(L(), a, ka, q) {
			continue
		}
		if byGroup[ka.group] == nil {
			groups = append(groups, ka.group)
		}
		byGroup[ka.group] = append(byGroup[ka.group], ka)
	}
	if len(groups) == 0 {
		ui.Text(L().KeysEmpty()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.Padding(12, 0))
	}
	for _, g := range groups {
		settingsSection(byGroup[g][0].groupLabel(L()), "", nil, func() {
			ui.Column().Style(s.Padding(6, 8), s.Gap(2)).Children(func() {
				for _, ka := range byGroup[g] {
					a.keyRow(ka)
				}
				// 双击 ⇧ 不是一组键，录不进上面的表，单独一个开关；默认关：用 ⇧ 切中英文的输入法会撞上
				if g == keyGroupFiles {
					hline().Style(s.Margin(4, 8))
					ui.Row().Style(s.MinHeight(sz(32)), s.Padding(4, 4, 4, 8), s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text(L().KeysDoubleShift()).Style(s.FontSize(fsBody), s.Grow(1), s.Shrink(1))
						sel := 0
						if a.state.DoubleShift {
							sel = 1
						}
						segmented(&sel, L().KeysDoubleShift(), L().CommonOff(), L().CommonOn()).OnChange(func() {
							a.state.DoubleShift = sel == 1
							a.saveState()
							a.markDirty()
						})
					})
				}
			})
		})
	}
}

// keyMatches 报告 q 出现在名称、分组或按键的写法里。
func keyMatches(m locales.Messages, a *app, ka *keyAction, q string) bool {
	if strings.Contains(strings.ToLower(ka.label(m)), q) || strings.Contains(strings.ToLower(ka.groupLabel(m)), q) {
		return true
	}
	for _, kc := range a.keysFor(ka.id) {
		if strings.Contains(strings.ToLower(kc.String()), q) {
			return true
		}
	}
	return false
}

func (a *app) keyRow(ka *keyAction) {
	c := ui.Current()
	t := currentTheme(c)
	keys := a.keysFor(ka.id)
	_, changed := a.state.Keys[ka.id]
	rowHov := ui.NewSignal(false)
	row := ui.Row().Key("key:"+ka.id).Style(
		s.MinHeight(sz(32)),
		s.Padding(4, 4, 4, 8),
		s.Gap(6),
		s.Radius(rRow),
		s.Align(s.Center),
		s.Background(s.Transparent),
		s.Hover(s.Background(colors(t).wash)),
		hoverColorTransition,
	).OnHover(func(in bool) { rowHov.Set(in) })
	row.Children(func() {
		label := ui.Text(ka.label(L())).Style(s.FontSize(fsBody), s.Grow(1), s.Shrink(1))
		if ka.note != nil {
			label.Tooltip(ka.note(L()))
		}
		if changed && !ka.fixed {
			pressable(compactButton(L().CommonResetToDefault())).OnClick(func() {
				a.setKeys(ka.id, ka.def)
				a.keyRec = nil
				a.markDirty()
			})
		}
		rec := a.keyRec
		for i, kc := range keys {
			if rec != nil && rec.id == ka.id && rec.idx == i {
				a.keyRecorder(ka)
				continue
			}
			text := kc.String()
			if ka.text != "" {
				text = ka.text
			}
			chip := keyChip(text, ka.fixed)
			if ka.fixed {
				chip.Tooltip(keyFixedNote(L(), ka.note))
			} else {
				idx := i
				chip.OnClick(func() {
					a.keyRec = &keyRecording{id: ka.id, idx: idx, focus: true}
					a.markDirty()
				})
			}
		}
		if len(keys) == 0 && !(rec != nil && rec.id == ka.id) {
			ui.Text(L().KeysNone()).Style(s.FontSize(fsSmall), s.TextColor(colors(t).faint), s.Padding(2, 6))
		}
		if rec != nil && rec.id == ka.id && rec.idx < 0 {
			a.keyRecorder(ka)
		}
		if ka.fixed {
			// 和能改的行的 + 占一样宽，按键对齐
			ui.Box().Style(s.Width(compactBox()), s.Height(compactBox()), s.NoShrink(true))
			return
		}
		add := quietIconButton(iconPlus, L().KeysAdd(), compactBox(), smallIcon()).Tooltip(L().KeysAdd())
		add.Style(ui.LiveOpacity(func() float32 {
			if rowHov.Get() {
				return 1
			}
			return 0
		}))
		add.OnClick(func() {
			a.keyRec = &keyRecording{id: ka.id, idx: -1, focus: true}
			a.markDirty()
		})
	})
}

func keyFixedNote(m locales.Messages, note func(locales.Messages) string) string {
	if note != nil {
		return m.KeysFixedNote(note(m))
	}
	return m.KeysFixedTip()
}

// keyChip 是一组键的小块：能改的可以点，固定的淡一些。
func keyChip(text string, fixed bool) ui.Element {
	c := ui.Current()
	t := currentTheme(c)
	chip := ui.Box().Style(s.Padding(2, 8), s.Radius(rSmall), s.Background(s.Palette.Surface), s.NoShrink(true))
	color := s.Palette.Text
	if fixed {
		color = s.Palette.TextMuted
	} else {
		chip.Role(ui.RoleButton).Label(L().KeysEditShortcut(text)).Style(
			s.Hover(s.Background(colors(t).fillHi)),
			hoverColorTransition,
		)
	}
	chip.Children(func() { ui.Text(text).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(color)) })
	return chip
}

// keyRecorder 是录制中的那一块：拿着焦点收按键，点别处或 Esc 取消。
func (a *app) keyRecorder(ka *keyAction) {
	c := ui.Current()
	t := currentTheme(c)
	rec := a.keyRec
	box := ui.Box().Key("recorder").Style(s.Padding(2, 8), s.Radius(rSmall), s.Background(soft(t, s.Palette.Accent)), s.NoShrink(true)).
		Focusable().FocusRing(false).Label(L().KeysRecordLabel())
	fieldBorder(box, true, soft(t, s.Palette.Accent), s.Palette.Focus)
	if rec.focus {
		box.AutoFocus()
		rec.focus = false
	}
	box.OnKey(func(ev ui.KeyEvent) bool {
		a.recordKey(L(), ka, ev.Mods, ev.Key)
		a.markDirty()
		return true
	})
	text := L().KeysRecording()
	if rec.hint != "" {
		text = rec.hint
	}
	box.Children(func() { ui.Text(text).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent)) })
	box.OnPressOutside(func() {
		a.keyRec = nil
		a.markDirty()
	})
}

// recordKey 处理录制框收到的一个键。
func (a *app) recordKey(m locales.Messages, ka *keyAction, mods ui.Modifiers, key ui.Key) {
	rec := a.keyRec
	if rec == nil {
		return
	}
	keys := append([]keyCombo(nil), a.keysFor(ka.id)...)
	switch {
	case mods == 0 && key == ui.KeyEscape:
		a.keyRec = nil
		return
	case mods == 0 && (key == ui.KeyBackspace || key == ui.KeyDelete):
		if rec.idx >= 0 && rec.idx < len(keys) {
			keys = append(keys[:rec.idx], keys[rec.idx+1:]...)
			a.setKeys(ka.id, keys)
		}
		a.keyRec = nil
		return
	}
	if _, ok := keyNames[key]; !ok {
		// 只按了修饰键，或键盘上没有名字的键：接着等
		return
	}
	fkey := key >= ui.KeyF1 && key <= ui.KeyF12
	if mods == 0 && !fkey || printable(key) && mods&^ui.Shift == 0 {
		rec.hint = m.KeysModifierRequired()
		return
	}
	kc := keyCombo{mods: mods, key: key}
	if other := a.keyConflict(ka.id, kc); other != nil {
		rest := a.keysFor(other.id)
		var kept []keyCombo
		for _, o := range rest {
			if o != kc {
				kept = append(kept, o)
			}
		}
		a.setKeys(other.id, kept)
		a.notify(m.KeysConflictRemoved(other.label(m), kc.String()), "", nil)
	}
	switch {
	case rec.idx >= 0 && rec.idx < len(keys):
		keys[rec.idx] = kc
	default:
		keys = append(keys, kc)
	}
	// 同一项里不留两组一样的
	var out []keyCombo
	for _, o := range keys {
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	a.setKeys(ka.id, out)
	a.keyRec = nil
}

// printable 是会打出字的键：不带 ⌘ ⌃ ⌥ 时当快捷键会挡住打字。
func printable(key ui.Key) bool {
	switch {
	case key >= ui.KeyA && key <= ui.KeyZ, key >= ui.Key0 && key <= ui.Key9:
		return true
	}
	switch key {
	case ui.KeySpace, ui.KeyMinus, ui.KeyEqual, ui.KeyComma, ui.KeyPeriod, ui.KeySlash, ui.KeySemicolon,
		ui.KeyQuote, ui.KeyBracketLeft, ui.KeyBracketRight, ui.KeyBackslash, ui.KeyBackquote:
		return true
	}
	return false
}
