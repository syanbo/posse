package app

import (
	"github.com/egoist/mygo/ui"

	"posse/internal/history"
	"posse/internal/skills"
)

func (a *app) skillCatalogList(c *ui.Context) {
	s, m := &a.skills, L(c)
	a.currentSkill()
	list := s.shownSkills()
	if len(list) == 0 {
		message := m.SkillsNoMatch()
		if !s.loaded {
			message = m.CommonScanning()
		}
		ui.Column(c).Padding(4, iconBarPad(), cardPad, trafficLightX).Children(func() { usageNote(c, message) })
		return
	}
	counts := make(map[skills.Scope]int)
	cur := -1
	for i, sk := range list {
		counts[listScope(sk)]++
		if sk.Dir == s.sel {
			cur = i
		}
	}
	s.list.Key = func(i int) any { return list[i].Dir }
	if s.reveal && cur >= 0 {
		s.list.ScrollIntoView(cur)
		s.reveal = false
	}
	ui.List(c.Key("skill-catalog"), &s.list, len(list), func(i int) {
		sk := list[i]
		group := listScope(sk)
		ui.Column(c).Padding(0, navEnd, 2, trafficLightX-navPad).Children(func() {
			if i == 0 || group != listScope(list[i-1]) {
				skillGroupHeader(c, scopeLabel(m, group), counts[group])
			}
			a.skillRow(c, sk, cur == i && !s.issues)
		})
	}).Grow(1).MinHeight(0).Focusable().FocusRing(false).Label(m.SkillsListLabel())
	if s.issues {
		cur = -1
	}
	switch {
	case s.list.Shortcut(c, 0, ui.KeyDown) && cur+1 < len(list):
		cur++
	case s.list.Shortcut(c, 0, ui.KeyUp) && cur > 0:
		cur--
	case s.list.Shortcut(c, 0, ui.KeyEnter) && cur >= 0:
	default:
		return
	}
	a.selectSkillDetail(list[cur])
	s.reveal = true
}

func (a *app) skillRow(c *ui.Context, sk skills.Skill, selected bool) {
	t := c.Theme()
	row := ui.Column(c.Key(sk.Dir)).Padding(8, navPad).Gap(2).Radius(rControl).Role(ui.RoleButton).Label(sk.Name)
	selectedBg(c, row, selected)
	row.Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, sk.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine().MinWidth(0).Grow(1).Tooltip(sk.Name)
			skillMarks(c, sk, nil)
		})
		if sk.Description != "" {
			ui.Text(c, oneLine(sk.Description)).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(2).LineHeight(1.35)
		}
		manual := sk.Meta.ModelOff || sk.Meta.UserHidden
		update := a.skills.updates.HasUpdate(sk)
		if a.skills.stats != nil || manual || update {
			ui.Row(c).Gap(8).Wrap().Children(func() {
				if update {
					ui.Text(c, L(c).SkillsHasUpdate()).FontSize(fsSmall).TextColor(t.Accent)
				}
				if manual {
					skillTrigger(c, sk.Meta)
				}
				if a.skills.stats != nil {
					skillUseLine(c, a.skills.stats[sk.Name])
				}
			})
		}
	})
	if row.Clicked() {
		a.selectSkillDetail(sk)
	}
}

func skillUseLine(c *ui.Context, st *history.SkillStat) {
	t, m := c.Theme(), L(c)
	if st == nil || st.Count == 0 {
		ui.Text(c, m.SkillsNeverUsed()).FontSize(fsSmall).TextColor(colors(t).faint)
		return
	}
	ui.Text(c, m.SkillsUsedTimes(st.Count)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
	ui.Text(c, ago(m, st.Last)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Tooltip(m.SkillsLastUsed(m.AppDateTime(st.Last.Local())))
}
