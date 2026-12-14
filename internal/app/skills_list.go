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
	key   string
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
	if s.listScroll == nil {
		s.listScroll = ui.NewScrollState()
	}
	a.currentSkill()
	list := s.shownSkills()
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
		rows = append(rows, skillCatalogRow{key: "group:" + string(group), scope: group, count: j - i, skill: -1})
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
			rows = append(rows, skillCatalogRow{key: list[k].Dir, scope: group, skill: k})
			visible = append(visible, k)
		}
		i = j
	}
	lst := ui.List(rows, func(r skillCatalogRow) string { return r.key }, func(r skillCatalogRow, rh ui.ListRow) {
		i := rh.Index()
		if r.skill < 0 {
			a.skillGroupHeader(r.scope, scopeLabel(m, r.scope), r.count, s.isSkillGroupOpen(r.scope), i > 0).OnClick(func() {
				s.toggleSkillGroup(r.scope)
				a.markDirty()
			})
			return
		}
		a.skillRow(list[r.skill], curRow == i && !s.issues)
	})
	lst.Style(style.Grow(1), style.MinHeight(0), style.Padding(4, navEnd, 8, trafficLightX-navPad), style.Gap(2)).Label(m.SkillsListLabel())
	lst.Element.Key("skill-catalog").TrackScroll(s.listScroll).Focusable().FocusRing(false)
	s.list = lst
	if s.reveal {
		if curRow >= 0 {
			lst.ScrollTo(curRow, style.Alignment(0))
		} else if selGroupRow >= 0 {
			lst.ScrollTo(selGroupRow, style.Alignment(0))
		}
		s.reveal = false
	}
	if s.issues {
		curVis = -1
	}
	lst.Element.OnShortcut(0, ui.KeyDown, func() {
		if curVis+1 < len(visible) {
			a.selectSkillDetail(list[visible[curVis+1]])
			s.reveal = true
			a.markDirty()
		}
	})
	lst.Element.OnShortcut(0, ui.KeyUp, func() {
		if curVis > 0 {
			a.selectSkillDetail(list[visible[curVis-1]])
			s.reveal = true
			a.markDirty()
		}
	})
	lst.Element.OnShortcut(0, ui.KeyEnter, func() {
		if curVis >= 0 && curVis < len(visible) {
			a.selectSkillDetail(list[visible[curVis]])
			s.reveal = true
			a.markDirty()
		}
	})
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
		a.markDirty()
	})
}

func skillUseLine(st *history.SkillStat) {
	c := ui.Current()
	t, m := currentTheme(c), L()
	if st == nil || st.Count == 0 {
		ui.Text(m.SkillsNeverUsed()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint))
		return
	}
	ui.Text(m.SkillsUsedTimes(st.Count)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
	ui.Text(ago(m, st.Last)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted)).Tooltip(m.SkillsLastUsed(m.AppDateTime(st.Last.Local())))
}
