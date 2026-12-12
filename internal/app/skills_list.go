package app

import (
	"strings"

	"github.com/egoist/mygo/style"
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

func (a *app) skillCatalogList() {
	s, m := &a.skills, L()
	a.currentSkill()
	list := s.shownSkills()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(list) == 0 {
		message := m.SkillsNoMatch()
		if !s.loaded {
			message = m.CommonScanning()
		}
		ui.Column().Style(style.Padding(4, iconBarPad(), cardPad, trafficLightX)).Children(func() { usageNote(message) })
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
	// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
	ui.List(&s.list, len(rows), func(i int) {
		r := rows[i]
		if r.skill < 0 {
			if skillGroupHeader(r.scope, scopeLabel(m, r.scope), r.count, s.isSkillGroupOpen(r.scope), i > 0) {
				s.toggleSkillGroup(r.scope)
			}
			return
		}
		a.skillRow(list[r.skill], curRow == i && !s.issues)
	}).Key("skill-catalog").
		Style(style.Grow(1), style.MinHeight(0), style.Padding(4, navEnd, 8, trafficLightX-navPad), style.Gap(2)).Focusable().FocusRing(false).Label(m.SkillsListLabel())
	if s.issues {
		curVis = -1
	}
	switch {
	case s.list.Shortcut(0, ui.KeyDown) && curVis+1 < len(visible):
		curVis++
	case s.list.Shortcut(0, ui.KeyUp) && curVis > 0:
		curVis--
	case s.list.Shortcut(0, ui.KeyEnter) && curVis >= 0:
	default:
		return
	}
	a.selectSkillDetail(list[visible[curVis]])
	s.reveal = true
}

func (a *app) skillRow(sk skills.Skill, selected bool) {
	row := ui.Column().Key(sk.Dir).Style(style.Padding(8, navPad), style.Gap(2), style.Radius(rControl)).Role(ui.RoleButton).Label(sk.Name)
	selectedBg(row, selected)
	row.Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(sk.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.MinWidth(0), style.Grow(1)).Tooltip(sk.Name)
			skillMarks(sk, nil)
		})
		if sk.Description != "" {
			ui.Text(oneLine(sk.Description)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.35))
		}
		manual := sk.Meta.ModelOff || sk.Meta.UserHidden
		update := a.skills.updates.HasUpdate(sk)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if a.skills.stats != nil || manual || update {
			ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
				if update {
					ui.Text(L().SkillsHasUpdate()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent))
				}
				if manual {
					skillTrigger(sk.Meta)
				}
				if a.skills.stats != nil {
					skillUseLine(a.skills.stats[sk.Name])
				}
			})
		}
	})
	row.OnClick(func() {
		a.selectSkillDetail(sk)
	})
}

func skillUseLine(st *history.SkillStat) {
	c := ui.Current()
	t, m := c.Theme(), L()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if st == nil || st.Count == 0 {
		// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Text(m.SkillsNeverUsed()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint))
		return
	}
	ui.Text(m.SkillsUsedTimes(st.Count)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
	ui.Text(ago(m, st.Last)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted)).Tooltip(m.SkillsLastUsed(m.AppDateTime(st.Last.Local())))
}
