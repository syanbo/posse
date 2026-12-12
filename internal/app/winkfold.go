package app

import (
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/winkfold"
	"posse/locales"
)

var winkfoldSVGCache sync.Map // map[string]*ui.SVG，按裸 ID 懒解析并常驻缓存

func winkfoldSVG(idOrRef string) *ui.SVG {
	it, ok := winkfold.ParseRef(idOrRef)
	if !ok {
		it, ok = winkfold.Lookup(idOrRef)
	}
	if !ok {
		return nil
	}
	if cached, hit := winkfoldSVGCache.Load(it.ID); hit {
		svg, _ := cached.(*ui.SVG)
		return svg
	}
	raw, ok := winkfold.SVGBytes(it.ID)
	if !ok {
		return nil
	}
	svg, err := ui.ParseSVG(raw)
	if err != nil {
		return nil
	}
	actual, _ := winkfoldSVGCache.LoadOrStore(it.ID, svg)
	res, _ := actual.(*ui.SVG)
	return res
}

// winkfoldAvatarImage 绘制内置 Winkfold 静态 SVG 头像；圆形传 full(size)，圆角方块传 rSmall / rControl。
func winkfoldAvatarImage(it winkfold.Item, size, radius float32) ui.Element {
	svg := winkfoldSVG(it.ID)
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if svg == nil {
		return ui.Box().Style(style.Width(size), style.Height(size), style.Radius(radius), style.NoShrink(true))
	}
	return ui.Image(svg).Fit(ui.Contain).Style(style.Width(size), style.Height(size), style.Radius(radius), style.NoShrink(true))
}

func winkfoldPackLabel(m locales.Messages, p winkfold.Pack) string {
	switch p {
	case winkfold.PackDoodles:
		return m.AvatarPackDoodles()
	case winkfold.PackBlocks:
		return m.AvatarPackBlocks()
	case winkfold.PackProfiles:
		return m.AvatarPackProfiles()
	case winkfold.PackBloom:
		return m.AvatarPackBloom()
	case winkfold.PackStamps:
		return m.AvatarPackStamps()
	case winkfold.PackPixels:
		return m.AvatarPackPixels()
	default:
		return string(p)
	}
}

type winkfoldPickerState struct {
	open bool
	pack winkfold.Pack
}

func (s *winkfoldPickerState) toggle(currentRef string, defaultPack winkfold.Pack) {
	s.open = !s.open
	if s.open {
		if it, ok := winkfold.ParseRef(currentRef); ok {
			s.pack = it.Pack
		} else if s.pack == "" {
			s.pack = defaultPack
		}
	}
}

func (s *winkfoldPickerState) activePack(currentRef string, defaultPack winkfold.Pack) winkfold.Pack {
	if s.pack != "" {
		return s.pack
	}
	if it, ok := winkfold.ParseRef(currentRef); ok {
		return it.Pack
	}
	return defaultPack
}

// winkfoldActionOpts 配置桌面端四处共用的头像操作条（内置头像展开切换 + 随机/上传/移除图标按钮），
// 以图标和激活态替代成排纯文字按钮，保持与手机端一致的克制视觉语言。
type winkfoldActionOpts struct {
	key         string
	picker      *winkfoldPickerState
	currentRef  string
	defaultPack winkfold.Pack
	pickLabel   string
	picking     bool
	disabled    bool
	hasCustom   bool
	resetLabel  string
	dangerReset bool
	onRandom    func(ref string)
	onPickImage func()
	onReset     func()
}

func winkfoldIconAction(key string, ic *ui.SVG, tip string, danger, disabled bool) ui.Element {
	c := ui.Current()
	t, p := c.Theme(), colors(c.Theme())
	szBox := buttonBox()
	btn := ui.Box().Key(key).Style(style.Width(szBox), style.Height(szBox), style.Radius(rControl), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Role(ui.RoleButton).Label(tip).Tooltip(tip).Focusable().Disabled(disabled)
	bg := p.fill
	fg := style.Palette.TextMuted
	if danger {
		fg = style.Palette.Danger
	}
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if !disabled && btn.Hovered() {
		bg = p.fillHi
		if !danger {
			fg = style.Palette.Text
		}
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	btn.Background(btn.AnimateColor("bg", bg, hover)).Children(func() {
		ui.Icon(ic).Style(style.FontSize(smallIcon()), style.TextColor(fg))
	})
	return pressable(btn)
}

func winkfoldActionBar(opts winkfoldActionOpts) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
		// 内置头像主切换按钮：展开时以强调色淡底 + 描边呼应下方选择面板
		open := opts.picker != nil && opts.picker.open
		presetLabel := m.AvatarPresetChoose()
		preset := ui.Row().Key(opts.key+"-preset").Style(style.Height(buttonBox()), style.Padding(0, 12), style.Gap(6), style.Radius(rControl), style.Align(style.Center)).Role(ui.RoleButton).Label(presetLabel).Focusable().Disabled(opts.disabled)
		bg, fg, border := p.fill, style.Palette.Text, style.Transparent
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if open {
			bg, fg, border = p.tint, style.Palette.Accent, style.Palette.Accent
		} else if !opts.disabled && preset.Hovered() {
			bg = p.fillHi
		}
		// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
		preset.Background(preset.AnimateColor("bg", bg, hover)).BorderWidth(hairline).BorderColor(border).Children(func() {
			ui.Icon(iconPalette).Style(style.FontSize(smallIcon()), style.TextColor(fg))
			ui.Text(presetLabel).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.TextColor(fg), style.SingleLine(true))
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if pressable(preset).Clicked() && !opts.disabled && opts.picker != nil {
			opts.picker.toggle(opts.currentRef, opts.defaultPack)
		}

		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if winkfoldIconAction(opts.key+"-random", iconRefresh, m.AvatarPresetRandom(), false, opts.disabled).Clicked() && !opts.disabled {
			pack := opts.defaultPack
			if opts.picker != nil {
				pack = opts.picker.activePack(opts.currentRef, opts.defaultPack)
			}
			if opts.onRandom != nil {
				opts.onRandom(winkfold.Random(pack, opts.currentRef).Ref())
			}
		}

		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if winkfoldIconAction(opts.key+"-pick", iconImage, opts.pickLabel, false, opts.disabled || opts.picking).Clicked() && !opts.disabled && !opts.picking {
			if opts.picker != nil {
				opts.picker.open = false
			}
			if opts.onPickImage != nil {
				opts.onPickImage()
			}
		}

		if opts.hasCustom {
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if winkfoldIconAction(opts.key+"-reset", iconTrash, opts.resetLabel, opts.dangerReset, opts.disabled).Clicked() && !opts.disabled {
				if opts.onReset != nil {
					opts.onReset()
				}
			}
		}
	})
}

// winkfoldClickablePreview 包裹头像预览，点击预览本身即可直接展开/收起内置头像选择面板。
func winkfoldClickablePreview(key string, radius float32, tip string, disabled bool, onClick func(), content func()) {
	box := ui.Box().Key(key).Style(style.Radius(radius), style.NoShrink(true)).Role(ui.RoleButton).Label(tip).Tooltip(tip).Disabled(disabled)
	box.Children(content)
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	if pressable(box).Clicked() && !disabled && onClick != nil {
		onClick()
	}
}

// winkfoldPickerPanel 渲染可复用的内置 Winkfold 头像选择面板：
// 顶部切换全部 6 套风格，下方可滚动网格直接点选。
func winkfoldPickerPanel(key string, st *winkfoldPickerState, currentRef string, defaultPack winkfold.Pack, round bool, onPick func(ref string)) {
	c := ui.Current()
	if st == nil || !st.open {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L()
	pack := st.activePack(currentRef, defaultPack)
	st.pack = pack
	selectedItem, hasSelected := winkfold.ParseRef(currentRef)

	// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key(key+"-panel").Style(style.Padding(12, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.BorderWidth(hairline), style.BorderColor(p.line)).Label(m.AvatarPresetTitle()).
		Children(func() {
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
				for _, pk := range winkfold.Packs {
					active := pk == pack
					lbl := winkfoldPackLabel(m, pk)
					pill := ui.Row().Key(key+"-pack-"+string(pk)).Style(style.Height(sz(24)), style.Padding(0, 8), style.Radius(rControl), style.Align(style.Center)).Role(ui.RoleButton).Label(lbl)
					bg := style.Transparent
					fg := style.Palette.TextMuted
					border := style.Transparent
					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					if active {
						bg = p.tint
						fg = style.Palette.Accent
						border = style.Palette.Accent
					} else if pill.Hovered() {
						bg = p.wash
						fg = style.Palette.Text
					}
					// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
					pill.Background(pill.AnimateColor("bg", bg, hover)).BorderWidth(hairline).BorderColor(border).Children(func() {
						ui.Text(lbl).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(fg), style.SingleLine(true))
					})
					// TODO(mygo 1.0): this handler changes st.pack, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					pressable(pill).OnClick(func() {
						st.pack = pk
					})
				}
			})

			items := winkfold.InPack(pack)
			cellSize := sz(38)
			imgSize := sz(30)
			var imgRadius float32 = rSmall
			if round {
				imgRadius = full(imgSize)
			}
			ui.ScrollView().Key(key + "-scroll-" + string(pack)).Style(style.MaxHeight(sz(168))).Children(func() {
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Padding(2, 2)).Children(func() {
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for _, it := range items {
						selected := hasSelected && selectedItem.ID == it.ID
						cell := ui.Box().Key(key+"-item-"+it.ID).Style(style.Width(cellSize), style.Height(cellSize), style.Radius(rControl), style.Align(style.Center), style.Justify(style.Center)).Role(ui.RoleButton).Label(it.Name).Tooltip(it.Name)
						bg := style.Transparent
						border := style.Transparent
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if selected {
							bg = p.tint
							border = style.Palette.Accent
						} else if cell.Hovered() {
							bg = p.wash
						}
						// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
						// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						cell.Background(cell.AnimateColor("bg", bg, hover)).BorderWidth(1.5).BorderColor(border)
						cell.Children(func() {
							winkfoldAvatarImage(it, imgSize, imgRadius)
						})
						pressable(cell).OnClick(func() {
							if onPick != nil {
								onPick(it.Ref())
							}
						})
					}
				})
			})
		})
}
