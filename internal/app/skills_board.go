package app

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
	"posse/locales"
)

// skillsReactive 转调 a.reactive，供技能页及同包其它子视图共用。
func (a *app) skillsReactive(fn func()) { a.reactive(fn) }

func (a *app) skillsSidebar() {
	s := &a.skills
	a.skillsReactive(func() {
		m := L()
		ui.Row().Style(style.MinHeight(buttonBox()+20), style.Padding(12, iconBarPad(), 8, trafficLightX), style.Gap(4), style.Wrap(true), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			labels := []string{m.SkillsTitle(), "MCP"}
			labels[s.page] = a.moduleLabel(skillsBoardID, labels[s.page])
			segmentedTight(&s.page, m.SkillsPageLabel(), labels...).OnChange(a.markDirty)
			ui.Spacer()
			ui.Row().Style(style.Gap(4), style.NoShrink(true)).Children(func() {
				if s.page == 1 {
					a.skillsFilterMenu(&s.mcpAgent, skills.Agents[:])
					a.refreshButton()
					return
				}
				iconButtonSized(iconPlus, m.SkillsInstallEllipsis(), compactBox(), smallIcon()).Key("skills-install-btn").OnClick(func() {
					a.openSkillInstall(m, a.skillsWorkspace(), true)
				})
				a.skillsFilterMenu(&s.agent, skills.Agents[:])
				menuButton(iconButtonSized(iconMore, m.SkillsListActions(), compactBox(), smallIcon()).Key("skills-more-btn"), func(menu *popMenu) {
					if menu.Item(m.SkillsRescan()).Icon(iconRefresh).Disabled(s.loading).Chosen() {
						a.scanSkills()
						a.markDirty()
					}
					label := m.SkillsCheckUpdates()
					if s.checking {
						label = m.SkillsChecking()
					}
					if menu.Item(label).Icon(iconFetch).Disabled(s.checking).Chosen() {
						a.checkSkillUpdates()
						a.markDirty()
					}
				})
			})
		})
	})
	ui.DynamicOn(func() int {
		a.sigs.track()
		return s.page
	}, func(page int) {
		m := L()
		query, placeholder := &s.query, m.SkillsSearchSkills()
		if page == 1 {
			query, placeholder = &s.mcpQuery, m.SkillsSearchMCP()
		}
		ui.Column().Style(style.Padding(0, iconBarPad(), 8, trafficLightX), style.NoShrink(true)).Children(func() {
			sig := ui.NewSignal(*query)
			ui.Watch(func() string {
				a.sigs.track()
				return *query
			}, func(v, _ string) {
				if sig.Peek() != v {
					sig.Set(v)
				}
			})
			in := fieldBox(sig, query, placeholder, 0, 0, true, nil, a.markDirty)
			in.OnChange(a.markDirty)
			in.Label(m.SkillsSearchLabel())
			in.OnShortcut(0, ui.KeyEscape, func() {
				if *query != "" {
					*query = ""
					sig.Set("")
					a.markDirty()
				}
			})
		})
	})
	a.skillsReactive(func() {
		if s.page == 1 {
			a.mcpSidebarList()
			return
		}
		a.skillTotals()
		a.skillCatalogList()
	})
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
				item.Tail(func() { mutedText(strconv.Itoa(counts[i]), style.FontFeatures("tnum")) })
			}
			if item.Chosen() {
				*filter = i
				a.markDirty()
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
	s := &a.skills
	a.bindShortcut("filesPanel", func() {
		if s.page == 0 && !s.issues && a.currentSkill() != nil {
			s.tree.panel = !s.tree.panel
		}
	})
	// 顶栏标签与按钮放在独立 reactive 槽，正文按技能/阅读器结构键用 DynamicOn 隔离，
	// 避免全局 markDirty 整棵卸载重建 skillFileLayout 与 skillDocumentView（Markdown 预览/代码编辑器）。
	a.skillsReactive(func() {
		m := L()
		var sk *skills.Skill
		if s.page == 0 {
			sk = a.currentSkill()
		}
		a.band(func() {
			switch {
			case s.page == 1:
				title := s.mcpHeading(m)
				titleText(title, fsBody).Style(style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).Tooltip(title)
				ui.Spacer()
				if s.mcpBrowse.issues {
					iconButton(iconBack, m.WebBack()).Key("mcp-issues-back").OnClick(func() {
						s.mcpBrowse.issues = false
						a.markDirty()
					})
				}
			case s.issues:
				titleText(m.SkillsIssuesLabel(), fsBody)
				ui.Spacer()
				iconButton(iconBack, m.WebBack()).Key("skills-issues-back").OnClick(func() {
					s.issues = false
					a.markDirty()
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
				iconButton(iconClose, m.SkillsClosePage()).Key("skills-close-page").OnClick(func() {
					a.closeBoard()
					a.markDirty()
				})
			} else {
				a.closeBoardButton()
			}
		})
	})
	type skillsBodyKey struct {
		page         int
		issues       bool
		skillDir     string
		hasReaderDoc bool
		theme        *ui.Theme
		locale       string
	}
	ui.DynamicOn(func() skillsBodyKey {
		a.sigs.track()
		k := skillsBodyKey{
			page:   s.page,
			issues: s.issues,
			theme:  curTheme(),
			locale: c.Locale(),
		}
		if s.page == 0 && !s.issues {
			if sk := a.currentSkill(); sk != nil {
				k.skillDir = sk.Dir
				k.hasReaderDoc = s.reader.doc != nil
			}
		}
		return k
	}, func(k skillsBodyKey) {
		p := colors(k.theme)
		ui.Column().Style(style.Grow(1), style.MinHeight(0), style.MinWidth(0), style.Background(p.card)).Children(func() {
			switch {
			case k.page == 1:
				a.skillsReactive(func() { a.mcpBody() })
			case k.issues:
				a.skillsReactive(func() { a.skillIssues() })
			case k.skillDir == "":
				a.skillsReactive(func() {
					m := L()
					note := m.SkillsNoMatch()
					if !s.loaded {
						note = m.CommonScanning()
					}
					ui.Box().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center)).Children(func() { usageNote(note) })
				})
			default:
				sk := a.currentSkill()
				if sk == nil {
					return
				}
				curSk := *sk
				a.skillFileLayoutWith(curSk, k.theme, locales.In(k.locale), func() {
					if k.hasReaderDoc {
						a.skillDocumentView(curSk)
						return
					}
					a.skillsReactive(func() {
						live := a.currentSkill()
						if live == nil {
							return
						}
						ui.ScrollView().Key("skill-info:"+live.Dir).TrackScroll(a.scrollSlot("skill-info", live.Dir)).Style(style.Grow(1), style.MinWidth(0)).Children(func() {
							ui.Column().Children(func() { a.skillDetail(*live) })
						})
					})
				})
			}
		})
	})
}
