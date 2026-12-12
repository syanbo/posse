package app

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
)

func (a *app) skillsSidebar() {
	s, m := &a.skills, L()
	ui.Row().Style(style.MinHeight(buttonBox()+20), style.Padding(12, iconBarPad(), 8, trafficLightX), style.Gap(4), style.Wrap(true), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		labels := []string{m.SkillsTitle(), "MCP"}
		labels[s.page] = a.moduleLabel(skillsBoardID, labels[s.page])
		segmentedTight(&s.page, m.SkillsPageLabel(), labels...)
		ui.Spacer()
		ui.Row().Style(style.Gap(4), style.NoShrink(true)).Children(func() {
			if s.page == 1 {
				a.skillsFilterMenu(&s.mcpAgent, skills.Agents[:])
				a.refreshButton()
				return
			}
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			iconButtonSized(iconPlus, m.SkillsInstallEllipsis(), compactBox(), smallIcon()).OnClick(func() {
				a.openSkillInstall(m, a.skillsWorkspace(), true)
			})
			a.skillsFilterMenu(&s.agent, skills.Agents[:])
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			menuButton(iconButtonSized(iconMore, m.SkillsListActions(), compactBox(), smallIcon()), func(menu *popMenu) {
				if menu.Item(m.SkillsRescan()).Icon(iconRefresh).Disabled(s.loading).Chosen() {
					a.scanSkills()
				}
				label := m.SkillsCheckUpdates()
				if s.checking {
					label = m.SkillsChecking()
				}
				if menu.Item(label).Icon(iconFetch).Disabled(s.checking).Chosen() {
					a.checkSkillUpdates()
				}
			})
		})
	})
	query, placeholder := &s.query, m.SkillsSearchSkills()
	if s.page == 1 {
		query, placeholder = &s.mcpQuery, m.SkillsSearchMCP()
	}
	ui.Column().Style(style.Padding(0, iconBarPad(), 8, trafficLightX), style.NoShrink(true)).Children(func() {
		in, _ := clearableField(query, placeholder)
		in.Label(m.SkillsSearchLabel())
		if in.Shortcut(0, ui.KeyEscape) {
			*query = ""
		}
	})
	if s.page == 1 {
		a.mcpSidebarList()
		return
	}
	a.skillTotals()
	a.skillCatalogList()
}

func (a *app) skillsFilterMenu(filter *int, agents []skills.Agent) {
	m := L()
	labels := skillAgentLabels(m, agents)
	tip := m.SkillsAgentFilter()
	if *filter > 0 && *filter < len(labels) {
		tip = labels[*filter]
	}
	b := toggleIconBox("skills-filter", iconFilter, tip, *filter > 0, compactBox(), smallIcon(), rRow)
	menuButton(b, func(menu *popMenu) {
		counts := make([]int, len(labels))
		if a.skills.page == 0 {
			for _, sk := range a.skills.cat.Skills {
				if sk.Scope == skills.ScopeProject {
					continue
				}
				counts[0]++
				for i, ag := range agents {
					if st := sk.Agents[ag].State; st == skills.On || st == skills.Manual {
						counts[i+1]++
					}
				}
			}
		}
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for i, label := range labels {
			item := menu.Item(label).Checked(i == *filter)
			if i > 0 {
				ag := agents[i-1]
				item.Lead(func() { agentIcon(ag.String(), smallIcon()) })
				if a.skills.page == 0 {
					item.Tooltip(m.SkillsAgentCountTip(label))
				}
			}
			if a.skills.page == 0 {
				item.Tail(func() {
					ui.Text(strconv.Itoa(counts[i])).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
				})
			}
			if item.Chosen() {
				*filter = i
			}
		}
	})
}

func (a *app) currentSkill() *skills.Skill {
	s := &a.skills
	if s.onlyUpdates && s.updateCount() == 0 {
		s.onlyUpdates = false
	}
	var sk *skills.Skill
	query := strings.ToLower(strings.TrimSpace(s.query))
	for i := range s.cat.Skills {
		item := &s.cat.Skills[i]
		if item.Dir == s.sel && s.matchesSkill(*item, query) {
			sk = item
			break
		}
	}
	if sk == nil {
		list := s.shownSkills()
		if len(list) == 0 {
			return nil
		}
		sk = &list[0]
	}
	if s.sel != sk.Dir || s.reader.root != sk.Dir {
		issues := s.issues
		a.selectSkillDetail(*sk)
		s.issues = issues
	}
	return sk
}

func (a *app) skillsBoard() {
	c := ui.Current()
	s, m := &a.skills, L()
	var sk *skills.Skill
	if s.page == 0 {
		sk = a.currentSkill()
		if sk != nil && !s.issues && a.pressed("filesPanel") {
			s.tree.panel = !s.tree.panel
		}
	}
	a.band(func() {
		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch {
		case s.page == 1:
			title := s.mcpHeading(m)
			titleText(title, fsBody).Style(style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).Tooltip(title)
			ui.Spacer()
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if s.mcpBrowse.issues && iconButton(iconBack, m.WebBack()).Clicked() {
				s.mcpBrowse.issues = false
			}
		case s.issues:
			titleText(m.SkillsIssuesLabel(), fsBody)
			ui.Spacer()
			// TODO(mygo 1.0): this handler changes s.issues, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			iconButton(iconBack, m.WebBack()).OnClick(func() {
				s.issues = false
			})
		case sk != nil:
			a.skillTabs(*sk)
			ui.Spacer()
			a.skillDocumentModeButton()
			a.skillFilePanelButton()
		default:
			ui.Spacer()
		}
		if s.page == 0 && !s.issues && sk != nil && s.reader.doc != nil {
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			iconButton(iconClose, m.SkillsClosePage()).OnClick(func() {
				a.closeBoard()
			})
		} else {
			a.closeBoardButton()
		}
	})
	// TODO(mygo 1.0): .Background(colors(c.Theme()).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Style(style.Grow(1), style.MinHeight(0), style.MinWidth(0), style.Background(colors(c.Theme()).card)).Children(func() {
		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch {
		case s.page == 1:
			a.mcpBody()
		case s.issues:
			a.skillIssues()
		case sk == nil:
			note := m.SkillsNoMatch()
			if !s.loaded {
				note = m.CommonScanning()
			}
			ui.Box().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center)).Children(func() { usageNote(note) })
		default:
			a.skillFileLayout(*sk, func() {
				if s.reader.doc != nil {
					a.skillDocumentView(*sk)
					return
				}
				ui.ScrollView().Key("skill-info:"+sk.Dir).Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Column().Children(func() { a.skillDetail(*sk) })
				})
			})
		}
	})
}
