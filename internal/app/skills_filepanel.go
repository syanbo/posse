package app

import (
	"cmp"

	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
)

func (a *app) skillFilePanelButton(c *ui.Context) {
	m := L(c)
	open := &a.skills.tree.panel
	label := a.withKey(m.KeysFilesPanelLabel(), "filesPanel")
	b := ui.Row(c.Key("skill-file-toggle")).Height(buttonBox()).AlignItems(ui.Center).Gap(4).Padding(0, 6).
		Radius(rRow).Shrink(0).Role(ui.RoleButton).Label(label).Tooltip(label).Checked(*open)
	selectedBg(c, b, *open)
	fg := c.Theme().TextMuted
	if *open || b.Hovered() {
		fg = c.Theme().Text
	}
	b.Children(func() {
		ui.Icon(c, iconPanelRight).FontSize(iconSize).TextColor(fg)
		ui.Text(c, m.FilesPanelFilesTab()).FontSize(fsBody).TextColor(fg).SingleLine()
	})
	if b.Clicked() {
		*open = !*open
	}
}

func (a *app) skillFileLayout(c *ui.Context, sk skills.Skill, content func(*ui.Context)) {
	p := colors(c.Theme())
	row := ui.Row(c.Key("skill-file-layout")).Grow(1).MinHeight(0).MinWidth(0).AlignItems(ui.Stretch).Background(p.card).Clip()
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
	raw := row.AnimateTo("files", target, panelSlideAnim)
	shown := panelSlideProgress(raw)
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
		main := ui.Column(c.Key("skill-content")).Grow(1).Shrink(1).Basis(0).MinWidth(0).Clip().IgnoreInput(visible && compact)
		if visible && !compact && w > 0 {
			main.Margin(0, slotW, 0, 0)
		}
		main.Children(func() { content(c) })
		if !visible {
			return
		}
		if w <= 0 {
			// 新挂载时还没有上一帧的宽度，布局完成后再决定并排还是覆盖。
			c.AnimationFrame()
			return
		}
		outer := ui.Box(c.Key("skill-files-pane")).Absolute().Top(0).Bottom(0).Clip().Background(p.band).IgnoreInput(!open)
		if compact {
			outer.Right(-(1 - shown) * width).Width(width)
		} else {
			outer.Right(0).Width(slotW)
		}
		if !compact || shown < 1 {
			outer.BorderWidth(0, 0, 0, hairline).BorderColor(p.line)
		}
		outer.Children(func() {
			inner := ui.Column(c).Absolute().Top(0).Bottom(0).Left(0).Width(width)
			if shown < 1 {
				inner.Opacity(shown)
			}
			inner.Children(func() {
				ui.Row(c).Shrink(0).Padding(8, cardPad).Children(func() {
					titleText(c, L(c).FilesPanelFilesTab(), fsBody)
				})
				a.skillFilesList(c, sk, compact)
			})
		})
		if resizable {
			a.rightPanelGrip(c.Key("skill-panel-grip"), drag, width, maxWidth, &a.state.SkillPanelWidth)
		}
	})
}
