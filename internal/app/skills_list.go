package app

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"posse/internal/history"
	"posse/internal/skills"
)

// skillCatalogRow 是技能目录的一行：分组标题（skill 为 -1）或一个技能。
type skillCatalogRow struct {
	scope skills.Scope
	count int
	skill int
}

func (s *skillsView) skillFilterKey() string {
	q := strings.ToLower(strings.TrimSpace(s.query))
	if q == "" && !s.onlyUpdates {
		return ""
	}
	if s.onlyUpdates {
		return "u:" + q
	}
	return "q:" + q
}

func (s *skillsView) isSkillGroupOpen(sc skills.Scope) bool {
	if fk := s.skillFilterKey(); fk != "" {
		if s.filterKey != fk {
			return true
		}
		return !s.filterClosed[sc]
	}
	return !s.groupCollapsed[sc]
}

func (s *skillsView) toggleSkillGroup(sc skills.Scope) {
	if fk := s.skillFilterKey(); fk != "" {
		if s.filterKey != fk {
			s.filterKey, s.filterClosed = fk, nil
		}
		if s.filterClosed == nil {
			s.filterClosed = map[skills.Scope]bool{}
		}
		s.filterClosed[sc] = !s.filterClosed[sc]
		return
	}
	if s.groupCollapsed == nil {
		s.groupCollapsed = map[skills.Scope]bool{}
	}
	s.groupCollapsed[sc] = !s.groupCollapsed[sc]
}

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
	var (
		rows        []skillCatalogRow
		visible     []int
		curRow      = -1
		curVis      = -1
		selGroupRow = -1
	)
	for i := 0; i < len(list); {
		group, j := listScope(list[i]), i
		for j < len(list) && listScope(list[j]) == group {
			j++
		}
		headRow := len(rows)
		rows = append(rows, skillCatalogRow{scope: group, count: j - i, skill: -1})
		open := s.isSkillGroupOpen(group)
		for k := i; k < j; k++ {
			if list[k].Dir == s.sel {
				selGroupRow = headRow
			}
			if !open {
				continue
			}
			if list[k].Dir == s.sel {
				curRow = len(rows)
				curVis = len(visible)
			}
			rows = append(rows, skillCatalogRow{scope: group, skill: k})
			visible = append(visible, k)
		}
		i = j
	}
	s.list.Key = func(i int) any {
		if r := rows[i]; r.skill >= 0 {
			return list[r.skill].Dir
		}
		return "group:" + string(rows[i].scope)
	}
	if s.reveal {
		if curRow >= 0 {
			s.list.ScrollIntoView(curRow)
		} else if selGroupRow >= 0 {
			s.list.ScrollIntoView(selGroupRow)
		}
		s.reveal = false
	}
	ui.List(c.Key("skill-catalog"), &s.list, len(rows), func(i int) {
		r := rows[i]
		if r.skill < 0 {
			if skillGroupHeader(c, r.scope, scopeLabel(m, r.scope), r.count, s.isSkillGroupOpen(r.scope), i > 0) {
				s.toggleSkillGroup(r.scope)
			}
			return
		}
		a.skillRow(c, list[r.skill], curRow == i && !s.issues)
	}).Grow(1).MinHeight(0).Padding(4, navEnd, 8, trafficLightX-navPad).Gap(2).Focusable().FocusRing(false).Label(m.SkillsListLabel())
	if s.issues {
		curVis = -1
	}
	switch {
	case s.list.Shortcut(c, 0, ui.KeyDown) && curVis+1 < len(visible):
		curVis++
	case s.list.Shortcut(c, 0, ui.KeyUp) && curVis > 0:
		curVis--
	case s.list.Shortcut(c, 0, ui.KeyEnter) && curVis >= 0:
	default:
		return
	}
	a.selectSkillDetail(list[visible[curVis]])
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
