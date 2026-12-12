package app

import (
	"cmp"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
)

func (a *app) skillFilePanelButton() {
	m := L()
	open := &a.skills.tree.panel
	label := a.withKey(m.KeysFilesPanelLabel(), "filesPanel")
	b := ui.Row().Key("skill-file-toggle").Style(s.Height(buttonBox()), s.Align(s.Center), s.Gap(4), s.Padding(0, 6), s.Radius(rRow), s.NoShrink(true)).Role(ui.RoleButton).Label(label).Tooltip(label).Checked(*open)
	selectedBg(b, *open)
	fg := s.Palette.TextMuted
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if *open || b.Hovered() {
		fg = s.Palette.Text
	}
	b.Children(func() {
		ui.Icon(iconPanelRight).Style(s.FontSize(iconSize), s.TextColor(fg))
		ui.Text(m.FilesPanelFilesTab()).Style(s.FontSize(fsBody), s.TextColor(fg), s.SingleLine(true))
	})
	// TODO(mygo 1.0): this handler changes *open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	b.OnClick(func() {
		*open = !*open
	})
}

func (a *app) skillFileLayout(sk skills.Skill, content func()) {
	c := ui.Current()
	p := colors(c.Theme())
	// TODO(mygo 1.0): .Background(p.card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	row := ui.Row().Key("skill-file-layout").Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Stretch), s.Background(p.card), s.Overflow(s.Clip))
	w := row.LayoutBounds().W
	maxWidth := float32(filesPanelMax)
	if w > 0 {
		maxWidth = min(maxWidth, w-sz(340))
	}
	compact := maxWidth < filesPanelMin
	open := a.skills.tree.panel
	target := float32(0)
	if open {
		target = 1
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	raw := row.AnimateTo("files", target, panelSlideAnim)
	shown := panelSlideProgress(raw)
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	drag := ui.Local(row, "resize", func() rightPanelDrag { return rightPanelDrag{} })
	resizable := open && shown >= 0.99 && !compact && w > 0
	if !resizable {
		*drag = rightPanelDrag{}
	}
	row.Children(func() {
		width := w
		if !compact {
			width = min(max(cmp.Or(drag.width, a.state.SkillPanelWidth, float32(filesPanelDefault)), filesPanelMin), maxWidth)
		}
		slotW := panelSlotWidth(width, shown)
		visible := open || slotW > 0
		main := ui.Column().Key("skill-content").Style(s.Grow(1), s.Shrink(1), s.Basis(0), s.MinWidth(0), s.Overflow(s.Clip)).IgnoreInput(visible && compact)
		if visible && !compact && w > 0 {
			// TODO(mygo 1.0): .Margin is an attribute now: put s.Margin(…) in the element's Style, given a signal or a function of the state
			main.Margin(0, slotW, 0, 0)
		}
		main.Children(func() { content() })
		if !visible {
			return
		}
		if w <= 0 {
			// 新挂载时还没有上一帧的宽度，布局完成后再决定并排还是覆盖。
			// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
			c.AnimationFrame()
			return
		}
		// TODO(mygo 1.0): .Background(p.band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		outer := ui.Box().Key("skill-files-pane").Style(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Overflow(s.Clip), s.Background(p.band)).IgnoreInput(!open)
		if compact {
			// TODO(mygo 1.0): .Width is an attribute now: put s.Width(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Right is an attribute now: put s.Right(…) in the element's Style, given a signal or a function of the state
			outer.Right(-(1 - shown) * width).Width(width)
		} else {
			// TODO(mygo 1.0): .Width is an attribute now: put s.Width(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Right is an attribute now: put s.Right(…) in the element's Style, given a signal or a function of the state
			outer.Right(0).Width(slotW)
		}
		if !compact || shown < 1 {
			// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
			outer.BorderWidth(0, 0, 0, hairline).BorderColor(p.line)
		}
		outer.Children(func() {
			// TODO(mygo 1.0): .Width(width) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			inner := ui.Column().Style(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Left(0), s.Width(width))
			if shown < 1 {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				inner.Style(ui.LiveOpacity(shown))
			}
			inner.Children(func() {
				ui.Row().Style(s.NoShrink(true), s.Padding(8, cardPad)).Children(func() {
					titleText(L().FilesPanelFilesTab(), fsBody)
				})
				a.skillFilesList(sk, compact)
			})
		})
		if resizable {
			// TODO(mygo 1.0): rightPanelGrip no longer takes a context: give the key to the element it makes with .Key
			a.rightPanelGrip(drag, width, maxWidth, &a.state.SkillPanelWidth)
		}
	})
}
