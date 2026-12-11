package app

import (
	"sync"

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
func winkfoldAvatarImage(c *ui.Context, it winkfold.Item, size, radius float32) ui.Element {
	svg := winkfoldSVG(it.ID)
	if svg == nil {
		return ui.Box(c).Size(size, size).Radius(radius).Shrink(0)
	}
	return ui.Image(c, svg).Size(size, size).Fit(ui.Contain).Radius(radius).Shrink(0)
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

// winkfoldPickerPanel 渲染可复用的内置 Winkfold 头像选择面板：
// 顶部切换全部 6 套风格并附带随机按钮，下方可滚动网格直接点选。
func winkfoldPickerPanel(c *ui.Context, key string, st *winkfoldPickerState, currentRef string, defaultPack winkfold.Pack, round bool, onPick func(ref string)) {
	if st == nil || !st.open {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	pack := st.activePack(currentRef, defaultPack)
	st.pack = pack
	selectedItem, hasSelected := winkfold.ParseRef(currentRef)

	ui.Column(c.Key(key+"-panel")).Padding(12, 12).Gap(8).Radius(rControl).Label(m.AvatarPresetTitle()).
		Background(p.fill).BorderWidth(hairline).BorderColor(p.line).Children(func() {
		ui.Row(c).Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
			for _, pk := range winkfold.Packs {
				active := pk == pack
				lbl := winkfoldPackLabel(m, pk)
				pill := ui.Row(c.Key(key+"-pack-"+string(pk))).Height(sz(24)).Padding(0, 8).Radius(rControl).
					AlignItems(ui.Center).Role(ui.RoleButton).Label(lbl)
				bg := ui.Transparent
				fg := t.TextMuted
				if active {
					bg = p.tint
					fg = t.Accent
				} else if pill.Hovered() {
					bg = p.wash
					fg = t.Text
				}
				pill.Background(pill.AnimateColor("bg", bg, hover)).Children(func() {
					ui.Text(c, lbl).FontSize(fsSmall).FontWeight(fwMedium).TextColor(fg).SingleLine()
				})
				if active {
					pill.BorderWidth(hairline).BorderColor(t.Accent)
				}
				if pressable(pill).Clicked() {
					st.pack = pk
				}
			}
		})

		items := winkfold.InPack(pack)
		cellSize := sz(38)
		imgSize := sz(30)
		var imgRadius float32 = rSmall
		if round {
			imgRadius = full(imgSize)
		}
		ui.Scroll(c.Key(key + "-scroll-" + string(pack))).MaxHeight(sz(168)).Children(func() {
			ui.Row(c).Gap(6).Wrap().Padding(2, 2).Children(func() {
				for _, it := range items {
					selected := hasSelected && selectedItem.ID == it.ID
					cell := ui.Box(c.Key(key+"-item-"+it.ID)).Size(cellSize, cellSize).Radius(rControl).
						Center().Role(ui.RoleButton).Label(it.Name).Tooltip(it.Name)
					bg := ui.Transparent
					if selected {
						bg = p.tint
					} else if cell.Hovered() {
						bg = p.wash
					}
					cell.Background(cell.AnimateColor("bg", bg, hover))
					if selected {
						cell.BorderWidth(1.5).BorderColor(t.Accent)
					}
					cell.Children(func() {
						winkfoldAvatarImage(c, it, imgSize, imgRadius)
					})
					if pressable(cell).Clicked() {
						if onPick != nil {
							onPick(it.Ref())
						}
					}
				}
			})
		})
	})
}
