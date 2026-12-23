package app

import (
	"cmp"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
	"posse/locales"
)

func (a *app) skillFilePanelButton() {
	m := L()
	open := &a.skills.tree.panel
	label := a.withKey(m.KeysFilesPanelLabel(), "filesPanel")
	b := ui.Row().Key("skill-file-toggle").Style(
		s.Height(buttonBox()),
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(0, 6),
		s.Radius(rRow),
		s.NoShrink(true),
		s.TextColor(s.Palette.TextMuted),
		s.Hover(s.TextColor(s.Palette.Text)),
	).Role(ui.RoleButton).Label(label).Tooltip(label).Checked(*open)
	if *open {
		b.Style(s.TextColor(s.Palette.Text))
	}
	selectedBg(b, *open)
	b.Children(func() {
		ui.Icon(iconPanelRight).Style(s.FontSize(iconSize))
		ui.Text(m.FilesPanelFilesTab()).Style(s.FontSize(fsBody), s.SingleLine(true))
	})
	b.OnClick(func() {
		a.closeSnippets()
		*open = !*open
		a.markDirty()
	})
}

func (a *app) skillFileLayout(sk skills.Skill, content func()) {
	a.skillFileLayoutWith(sk, currentTheme(ui.Current()), L(), content)
}

func (a *app) skillFileLayoutWith(sk skills.Skill, t *ui.Theme, m locales.Messages, content func()) {
	p := colors(t)
	tv := &a.skills.tree
	target := boolFloat(tv.panel)
	if !tv.panelAnimInit || tv.panelAnimKey != sk.Dir {
		tv.panelAnimInit, tv.panelAnimKey = true, sk.Dir
		tv.panelAnimVal, tv.panelAnimVel = target, 0
	}
	slide := ui.NewAnimated(tv.panelAnimVal, panelSlideAnim)
	if tv.panelAnimVal != target || tv.panelAnimVel != 0 {
		anim := panelSlideAnim
		anim.Spring.Velocity = tv.panelAnimVel
		slide.Animate(target, anim)
	}
	// 兼容外层未重建的场景：panel 变化时同样驱动当前 Animated 滑移。
	ui.Watch(func() float32 {
		a.sigs.track()
		return boolFloat(tv.panel)
	}, func(v, _ float32) {
		slide.Set(v)
	})
	ui.Watch(slide.Get, func(v, _ float32) { tv.panelAnimVal, tv.panelAnimVel = v, slide.Velocity() })
	ui.OnCleanup(func() { tv.panelAnimVal, tv.panelAnimVel = slide.Peek(), slide.Velocity() })

	row := ui.Row().Key("skill-file-layout").Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Stretch), s.Background(p.card), s.Overflow(s.Clip))
	rowSize := row.Size()
	ui.Watch(rowSize.Get, func(sz, _ ui.Size) {
		if sz.Width > 0 {
			tv.rowW = sz.Width
		}
	})
	drag := &rightPanelDrag{}
	metrics := func() (w, maxWidth, width, slotW, shown float32, open, compact, visible, resizable bool) {
		a.sigs.track()
		a.sigs.layoutSig().Get()
		w = cmp.Or(rowSize.Get().Width, tv.rowW)
		maxWidth = float32(filesPanelMax)
		if w > 0 {
			maxWidth = min(maxWidth, w-sz(340))
		}
		compact = maxWidth < filesPanelMin
		open = a.skills.tree.panel
		shown = panelSlideProgress(slide.Get())
		resizable = open && shown >= 0.99 && !compact && w > 0
		if !resizable {
			*drag = rightPanelDrag{}
		}
		width = w
		if !compact {
			width = min(max(cmp.Or(drag.width, a.state.SkillPanelWidth, float32(filesPanelDefault)), filesPanelMin), maxWidth)
		}
		slotW = panelSlotWidth(width, shown)
		visible = open || slotW > 0
		return
	}
	row.Children(func() {
		main := ui.Column().Key("skill-content").Style(
			s.Grow(1),
			s.Shrink(1),
			s.Basis(0),
			s.MinWidth(0),
			s.Overflow(s.Clip),
			s.MarginRight(func() float32 {
				_, _, _, slotW, _, _, compact, visible, _ := metrics()
				if visible && !compact {
					return slotW
				}
				return 0
			}),
		).IgnoreInput(func() bool {
			_, _, _, _, _, _, compact, visible, _ := metrics()
			return visible && compact
		})
		main.Children(func() { content() })

		ui.Show(func() bool {
			_, _, _, _, _, _, _, visible, _ := metrics()
			return visible
		}, func() {
			outer := ui.Box().Key("skill-files-pane").Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Overflow(s.Clip),
				s.Background(p.band),
				s.Right(func() float32 {
					_, _, width, _, shown, _, compact, _, _ := metrics()
					if compact {
						return -(1 - shown) * width
					}
					return 0
				}),
				s.Width(func() float32 {
					_, _, width, slotW, _, _, compact, _, _ := metrics()
					if compact {
						return width
					}
					return slotW
				}),
				s.Dynamic(func() s.Attr {
					_, _, _, _, shown, _, compact, _, _ := metrics()
					if !compact || shown < 1 {
						return s.Of(s.BorderWidth(0, 0, 0, hairline), s.BorderColor(p.line))
					}
					return s.Attr{}
				}),
			).IgnoreInput(func() bool {
				a.sigs.track()
				return !a.skills.tree.panel
			})
			outer.Children(func() {
				inner := ui.Column().Style(
					s.Position(s.Absolute),
					s.Top(0),
					s.Bottom(0),
					s.Left(0),
					s.Width(func() float32 {
						_, _, width, _, _, _, _, _, _ := metrics()
						return width
					}),
					ui.LiveOpacity(func() float32 {
						_, _, _, _, shown, _, _, _, _ := metrics()
						return shown
					}),
				)
				inner.Children(func() {
					ui.Row().Style(s.NoShrink(true), s.Padding(8, cardPad)).Children(func() {
						titleText(m.FilesPanelFilesTab(), fsBody)
					})
					ui.DynamicOn(func() bool {
						_, _, _, _, _, _, compact, _, _ := metrics()
						return compact
					}, func(compact bool) {
						a.skillFilesList(sk, compact)
					})
				})
			})
			ui.Show(func() bool {
				_, _, _, _, _, _, _, _, resizable := metrics()
				return resizable
			}, func() {
				a.rightPanelGrip(
					drag,
					func() float32 {
						_, _, width, _, _, _, _, _, _ := metrics()
						return width
					},
					func() float32 {
						_, maxWidth, _, _, _, _, _, _, _ := metrics()
						return maxWidth
					},
					&a.state.SkillPanelWidth,
				)
			})
		})
	})
}
