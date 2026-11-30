package app

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
)

func (a *app) skillsSidebar(c *ui.Context) {
	s, m := &a.skills, L(c)
	ui.Row(c).MinHeight(buttonBox()+20).Padding(12, iconBarPad(), 8, trafficLightX).Gap(4).Wrap().AlignItems(ui.Center).Shrink(0).Children(func() {
		labels := []string{m.SkillsTitle(), "MCP"}
		labels[s.page] = a.moduleLabel(c, skillsBoardID, labels[s.page])
		segmentedTight(c, &s.page, m.SkillsPageLabel(), labels...)
		ui.Spacer(c)
		ui.Row(c).Gap(4).Shrink(0).Children(func() {
			if s.page == 1 {
				a.skillsFilterMenu(c, &s.mcpAgent, skills.Agents[:skills.ZCode])
				a.refreshButton(c)
				return
			}
			if iconButtonSized(c.Key("skill-install"), iconPlus, m.SkillsInstallEllipsis(), compactBox(), smallIcon()).Clicked() {
				a.openSkillInstall(m, a.skillsWorkspace(), true)
			}
			a.skillsFilterMenu(c, &s.agent, skills.Agents[:])
			menuButton(c, iconButtonSized(c.Key("skill-list-more"), iconMore, m.SkillsListActions(), compactBox(), smallIcon()), func(menu *popMenu) {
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
	ui.Column(c).Padding(0, iconBarPad(), 8, trafficLightX).Shrink(0).Children(func() {
		in, _ := clearableField(c, query, placeholder)
		in.Label(m.SkillsSearchLabel())
		if in.Shortcut(0, ui.KeyEscape) {
			*query = ""
		}
	})
	if s.page == 1 {
		a.mcpSidebarList(c)
		return
	}
	a.skillTotals(c)
	a.skillCatalogList(c)
}

func (a *app) skillsFilterMenu(c *ui.Context, filter *int, agents []skills.Agent) {
	m := L(c)
	labels := skillAgentLabels(m, agents)
	tip := m.SkillsAgentFilter()
	if *filter > 0 && *filter < len(labels) {
		tip = labels[*filter]
	}
	b := toggleIconBox(c, "skills-filter", iconFilter, tip, *filter > 0, compactBox(), smallIcon(), rRow)
	menuButton(c, b, func(menu *popMenu) {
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
		for i, label := range labels {
			item := menu.Item(label).Checked(i == *filter)
			if i > 0 {
				ag := agents[i-1]
				item.Lead(func() { agentIcon(c, ag.String(), smallIcon()) })
				if a.skills.page == 0 {
					item.Tooltip(m.SkillsAgentCountTip(label))
				}
			}
			if a.skills.page == 0 {
				item.Tail(func() {
					ui.Text(c, strconv.Itoa(counts[i])).FontSize(fsSmall).FontFeatures("tnum").TextColor(c.Theme().TextMuted)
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

func (a *app) skillsBoard(c *ui.Context) {
	s, m := &a.skills, L(c)
	var sk *skills.Skill
	if s.page == 0 {
		sk = a.currentSkill()
		if sk != nil && !s.issues && a.pressed(c, "filesPanel") {
			s.tree.panel = !s.tree.panel
		}
	}
	a.band(c, func() {
		switch {
		case s.page == 1:
			title := s.mcpHeading(m)
			titleText(c, title, fsBody).MinWidth(0).Shrink(1).SingleLine().Tooltip(title)
			ui.Spacer(c)
			if s.mcpBrowse.issues && iconButton(c.Key("mcp-issues-back"), iconBack, m.WebBack()).Clicked() {
				s.mcpBrowse.issues = false
			}
		case s.issues:
			titleText(c, m.SkillsIssuesLabel(), fsBody)
			ui.Spacer(c)
			if iconButton(c.Key("skill-issues-back"), iconBack, m.WebBack()).Clicked() {
				s.issues = false
			}
		case sk != nil:
			a.skillTabs(c, *sk)
			ui.Spacer(c)
			a.skillDocumentModeButton(c)
			a.skillFilePanelButton(c)
		default:
			ui.Spacer(c)
		}
		if s.page == 0 && !s.issues && sk != nil && s.reader.doc != nil {
			if iconButton(c.Key("close-board"), iconClose, m.SkillsClosePage()).Clicked() {
				a.closeBoard()
			}
		} else {
			a.closeBoardButton(c)
		}
	})
	ui.Column(c).Grow(1).MinHeight(0).MinWidth(0).Background(colors(c.Theme()).card).Children(func() {
		switch {
		case s.page == 1:
			a.mcpBody(c)
		case s.issues:
			a.skillIssues(c)
		case sk == nil:
			note := m.SkillsNoMatch()
			if !s.loaded {
				note = m.CommonScanning()
			}
			ui.Box(c).Grow(1).Center().Children(func() { usageNote(c, note) })
		default:
			a.skillFileLayout(c, *sk, func(c *ui.Context) {
				if s.reader.doc != nil {
					a.skillDocumentView(c, *sk)
					return
				}
				ui.Scroll(c.Key("skill-info:" + sk.Dir)).Grow(1).MinWidth(0).Children(func() {
					ui.Column(c).Children(func() { a.skillDetail(c, *sk) })
				})
			})
		}
	})
}
