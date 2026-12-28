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
	rev  *ui.Signal[uint64]
}

func (s *winkfoldPickerState) ensureRev() *ui.Signal[uint64] {
	if s.rev == nil {
		s.rev = ui.NewSignal(uint64(0))
	}
	return s.rev
}

func (s *winkfoldPickerState) bump() {
	if s == nil {
		return
	}
	s.ensureRev().Update(func(n uint64) uint64 { return n + 1 })
}

func (s *winkfoldPickerState) track() {
	if s == nil {
		return
	}
	s.ensureRev().Get()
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
	s.bump()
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
	p := colors(currentTheme(c))
	szBox := buttonBox()
	fg := style.Palette.TextMuted
	hoverFg := style.Palette.Text
	if danger {
		fg = style.Palette.Danger
		hoverFg = style.Palette.Danger
	}
	btn := ui.Box().Key(key).Style(
		style.Width(szBox), style.Height(szBox), style.Radius(rControl), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		style.Background(p.fill), style.TextColor(fg),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(tip).Tooltip(tip).Focusable().Disabled(disabled)
	if !disabled {
		btn.Style(style.Hover(style.Background(p.fillHi), style.TextColor(hoverFg)))
	}
	btn.Children(func() {
		ui.Icon(ic).Style(style.FontSize(smallIcon()))
	})
	return pressable(btn)
}

func winkfoldActionBar(opts winkfoldActionOpts) {
	draw := func() {
		c := ui.Current()
		p, m := colors(c.Theme()), L()
		ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
			// 内置头像主切换按钮：展开时以强调色淡底 + 描边呼应下方选择面板
			open := opts.picker != nil && opts.picker.open
			presetLabel := m.AvatarPresetChoose()
			preset := ui.Row().Key(opts.key+"-preset").Style(
				style.Height(buttonBox()), style.Padding(0, 12), style.Gap(6), style.Radius(rControl), style.Align(style.Center),
				style.BorderWidth(hairline),
				hoverColorTransition,
			).Role(ui.RoleButton).Label(presetLabel).Focusable().Disabled(opts.disabled)
			fg := style.Palette.Text
			if open {
				fg = style.Palette.Accent
				preset.Style(style.Background(p.tint), style.BorderColor(style.Palette.Accent))
			} else {
				preset.Style(style.Background(p.fill), style.BorderColor(style.Transparent))
				if !opts.disabled {
					preset.Style(style.Hover(style.Background(p.fillHi)))
				}
			}
			preset.Children(func() {
				ui.Icon(iconPalette).Style(style.FontSize(smallIcon()), style.TextColor(fg))
				ui.Text(presetLabel).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.TextColor(fg), style.SingleLine(true))
			})
			pressable(preset).OnClick(func() {
				if !opts.disabled && opts.picker != nil {
					opts.picker.toggle(opts.currentRef, opts.defaultPack)
				}
			})

			winkfoldIconAction(opts.key+"-random", iconRefresh, m.AvatarPresetRandom(), false, opts.disabled).OnClick(func() {
				if opts.disabled {
					return
				}
				pack := opts.defaultPack
				if opts.picker != nil {
					pack = opts.picker.activePack(opts.currentRef, opts.defaultPack)
				}
				if opts.onRandom != nil {
					opts.onRandom(winkfold.Random(pack, opts.currentRef).Ref())
				}
				opts.picker.bump()
			})

			winkfoldIconAction(opts.key+"-pick", iconImage, opts.pickLabel, false, opts.disabled || opts.picking).OnClick(func() {
				if opts.disabled || opts.picking {
					return
				}
				if opts.picker != nil {
					opts.picker.open = false
					opts.picker.bump()
				}
				if opts.onPickImage != nil {
					opts.onPickImage()
				}
			})

			if opts.hasCustom {
				winkfoldIconAction(opts.key+"-reset", iconTrash, opts.resetLabel, opts.dangerReset, opts.disabled).OnClick(func() {
					if opts.disabled {
						return
					}
					if opts.onReset != nil {
						opts.onReset()
					}
					opts.picker.bump()
				})
			}
		})
	}
	if opts.picker != nil {
		ui.Dynamic(func() {
			opts.picker.track()
			draw()
		})
		return
	}
	draw()
}

// winkfoldClickablePreview 包裹头像预览，点击预览本身即可直接展开/收起内置头像选择面板。
func winkfoldClickablePreview(key string, radius float32, tip string, disabled bool, onClick func(), content func()) {
	box := ui.Box().Key(key).Style(style.Radius(radius), style.NoShrink(true)).Role(ui.RoleButton).Label(tip).Tooltip(tip).Disabled(disabled)
	box.Children(content)
	pressable(box).OnClick(func() {
		if !disabled && onClick != nil {
			onClick()
		}
	})
}

// winkfoldPickerPanel 渲染可复用的内置 Winkfold 头像选择面板：
// 顶部切换全部 6 套风格，下方固定高度可滚动网格直接点选，切换风格不重建顶部分类条也不引起外层弹窗跳高。
func winkfoldPickerPanel(key string, st *winkfoldPickerState, currentRef string, defaultPack winkfold.Pack, round bool, onPick func(ref string)) {
	if st == nil {
		return
	}
	type wfKey struct {
		open   bool
		theme  *ui.Theme
		locale string
	}
	c := ui.Current()
	ui.DynamicOn(func() wfKey {
		st.track()
		if !st.open {
			return wfKey{}
		}
		return wfKey{open: true, theme: curTheme(), locale: c.Locale()}
	}, func(k wfKey) {
		if !k.open {
			return
		}
		p, m := colors(k.theme), L()
		packSig := ui.NewSignal(st.activePack(currentRef, defaultPack))
		st.pack = packSig.Peek()
		ui.Watch(func() winkfold.Pack {
			st.track()
			if !st.open {
				return packSig.Peek()
			}
			return st.activePack(currentRef, defaultPack)
		}, func(cur, _ winkfold.Pack) {
			if packSig.Peek() != cur {
				packSig.Set(cur)
			}
		})

		ui.Column().Key(key+"-panel").Style(style.Padding(12, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.BorderWidth(hairline), style.BorderColor(p.line)).Label(m.AvatarPresetTitle()).
			Children(func() {
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					for _, pk := range winkfold.Packs {
						pk := pk
						lbl := winkfoldPackLabel(m, pk)
						pill := ui.Row().Key(key+"-pack-"+string(pk)).Checked(func() bool { return packSig.Get() == pk }).Style(
							style.Height(sz(24)), style.Padding(0, 8), style.Radius(rControl), style.Align(style.Center),
							style.BorderWidth(hairline),
							style.Background(style.Transparent),
							style.TextColor(style.Palette.TextMuted),
							style.BorderColor(style.Transparent),
							style.Hover(style.Background(p.wash), style.TextColor(style.Palette.Text)),
							style.Checked(style.Background(p.tint), style.TextColor(style.Palette.Accent), style.BorderColor(style.Palette.Accent)),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(lbl)
						pill.Children(func() {
							ui.Text(lbl).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
						})
						pressable(pill).OnClick(func() {
							st.pack = pk
							packSig.Set(pk)
							st.bump()
						})
					}
				})

				ui.Dynamic(func() {
					st.track()
					pack := packSig.Get()
					selectedItem, hasSelected := winkfold.ParseRef(currentRef)
					items := winkfold.InPack(pack)
					cellSize := sz(38)
					imgSize := sz(30)
					var imgRadius float32 = rSmall
					if round {
						imgRadius = full(imgSize)
					}
					ui.ScrollView().Key(key+"-scroll-"+string(pack)).Style(style.Height(sz(168)), style.Margin(0, -12)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Wrap(true), style.Padding(2, 12)).Children(func() {
							for _, it := range items {
								it := it
								selected := hasSelected && selectedItem.ID == it.ID
								cell := ui.Box().Key(key+"-item-"+it.ID).Style(
									style.Width(cellSize), style.Height(cellSize), style.Radius(rControl), style.Align(style.Center), style.Justify(style.Center),
									style.BorderWidth(1.5),
									hoverColorTransition,
								).Role(ui.RoleButton).Label(it.Name).Tooltip(it.Name)
								if selected {
									cell.Style(style.Background(p.tint), style.BorderColor(style.Palette.Accent))
								} else {
									cell.Style(style.Background(style.Transparent), style.BorderColor(style.Transparent), style.Hover(style.Background(p.wash)))
								}
								cell.Children(func() {
									winkfoldAvatarImage(it, imgSize, imgRadius)
								})
								pressable(cell).OnClick(func() {
									if onPick != nil {
										onPick(it.Ref())
									}
									st.bump()
								})
							}
						})
					})
				})
			})
	})
}
