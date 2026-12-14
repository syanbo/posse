package app

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/skills"
	"posse/locales"
)

type mcpProbeView struct {
	name   string
	result skills.MCPProbeResult
}

func (a *app) mcpProbeButton(sv skills.MCPServer) {
	if a.remoteHost() || sv.Agents[skills.Antigravity].State != skills.On {
		return
	}
	var def skills.MCPDef
	for _, d := range sv.Defs {
		if d.Agent == skills.Antigravity && d.File == sv.Agents[skills.Antigravity].Via && !d.Disabled {
			def = d
		}
	}
	if def.File == "" {
		return
	}
	m := L()
	p := a.skills.mcpProbe
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		button := textButton(m.McpAntigravityProbe()).Tooltip(m.McpAntigravityProbeTip())
		if p != nil && p.result == "" {
			button.Disabled(true)
		}
		pressable(button).OnClick(func() {
			p = &mcpProbeView{name: sv.Name}
			a.skills.mcpProbe = p
			a.markDirty()
			o := skills.MCPOptions{Home: homeDir}
			go func() {
				result := skills.ProbeAntigravityMCP(a.windowContext(), o, sv.Name, def)
				a.update(func() { p.result = result })
			}()
		})
		if p == nil || p.name != sv.Name {
			return
		}
		var note string
		switch p.result {
		case "":
			note = m.CommonScanning()
		case skills.MCPProbeReady:
			note = m.McpAntigravityProbeReady()
		case skills.MCPProbeAuth:
			note = m.McpAntigravityProbeAuth()
		case skills.MCPProbeTimeout:
			note = m.McpAntigravityProbeTimeout()
		case skills.MCPProbeChanged:
			note = m.McpAntigravityProbeChanged()
		default:
			note = m.McpAntigravityProbeFailed()
		}
		ui.Text(note).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Shrink(1))
	})
}

// MCP 配置的环境变量和请求头只展示名字，值里常有密钥。扫描见 skills.ScanMCP。

// shownMCP 是按搜索和 agent 筛过、排好序的服务。
func (s *skillsView) shownMCP() []skills.MCPServer {
	q := strings.ToLower(strings.TrimSpace(s.mcpQuery))
	var out []skills.MCPServer
	for _, sv := range s.mcp.Servers {
		if s.mcpAgent > 0 && sv.Agents[skills.Agents[s.mcpAgent-1]].State == skills.Unseen {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(sv.Name), q) && !slices.ContainsFunc(sv.Defs, func(d skills.MCPDef) bool {
			return strings.Contains(strings.ToLower(mcpLaunch(d)), q)
		}) {
			continue
		}
		out = append(out, sv)
	}
	if s.byUse == 1 && s.mcpStats != nil {
		uses := func(name string) int {
			if st := s.mcpStats[name]; st != nil {
				return st.Count
			}
			return 0
		}
		slices.SortStableFunc(out, func(x, y skills.MCPServer) int { return uses(y.Name) - uses(x.Name) })
	}
	return out
}

// mcpLaunch 是一份配置怎么连：远程的是网址，本地的是启动命令。
func mcpLaunch(d skills.MCPDef) string {
	if d.URL != "" {
		return d.URL
	}
	parts := []string{shellWord(d.Command)}
	for _, a := range d.Args {
		parts = append(parts, shellWord(a))
	}
	return strings.Join(parts, " ")
}

// shellWord 只给有空格、引号这类字符的参数加引号，路径照原样显示。
func shellWord(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t'\"$`\\;&|<>(){}*?!#~") {
		return s
	}
	return agent.Quote(s)
}

func mcpTransportLabel(m locales.Messages, t string) string {
	switch t {
	case "http", "streamable-http":
		return m.McpTransportHTTP()
	case "sse":
		return m.McpTransportSSE()
	}
	return m.McpTransportStdio()
}

type mcpBrowseView struct {
	issues                   bool
	listScroll, detailScroll *ui.ScrollState
	scrollName               string
}

func (b *mcpBrowseView) ensureScrolls() {
	if b.listScroll == nil {
		b.listScroll = ui.NewScrollState()
	}
	if b.detailScroll == nil {
		b.detailScroll = ui.NewScrollState()
	}
}

func (s *skillsView) selectMCP(name string) {
	s.mcpSel, s.mcpBrowse.issues = name, false
}

func (s *skillsView) currentMCPIndex(list []skills.MCPServer) int {
	if len(s.mcp.Issues) == 0 {
		s.mcpBrowse.issues = false
	}
	if s.mcpBrowse.issues {
		return -1
	}
	if i := slices.IndexFunc(list, func(sv skills.MCPServer) bool { return sv.Name == s.mcpSel }); i >= 0 {
		return i
	}
	if len(list) == 0 {
		s.mcpSel = ""
		return -1
	}
	s.mcpSel = list[0].Name
	return 0
}

func (s *skillsView) mcpHeading(m locales.Messages) string {
	s.currentMCPIndex(s.shownMCP())
	if s.mcpBrowse.issues {
		return m.McpIssuesLabel()
	}
	return s.mcpSel
}

func (a *app) mcpSidebarList() {
	s := &a.skills
	s.mcpBrowse.ensureScrolls()
	m := L()
	a.mcpTotals()
	list := s.shownMCP()
	cur := s.currentMCPIndex(list)
	nav := ui.ScrollView().Key("mcp-services").Style(style.Grow(1), style.MinHeight(0)).TrackScroll(s.mcpBrowse.listScroll).
		Focusable().FocusRing(false).Label(m.McpListLabel())
	nav.Children(func() {
		if len(list) == 0 {
			note := m.McpNoMatch()
			if !s.loaded {
				note = m.CommonScanning()
			}
			ui.Column().Style(style.Padding(4, iconBarPad(), cardPad, trafficLightX)).Children(func() { usageNote(note) })
			return
		}
		ui.Column().Style(style.Padding(4, navEnd, cardPad, trafficLightX-navPad), style.Gap(2)).Children(func() {
			for i, sv := range list {
				row := a.mcpRow(sv, cur == i)
				if s.reveal && cur == i {
					row.ScrollIntoView(ui.ScrollIntoViewOptions{})
					s.reveal = false
				}
			}
		})
	})
	nav.OnShortcut(0, ui.KeyDown, func() {
		items := s.shownMCP()
		idx := s.currentMCPIndex(items)
		if idx+1 < len(items) {
			s.selectMCP(items[idx+1].Name)
			s.reveal = true
			a.markDirty()
		}
	})
	nav.OnShortcut(0, ui.KeyUp, func() {
		items := s.shownMCP()
		idx := s.currentMCPIndex(items)
		if idx > 0 {
			s.selectMCP(items[idx-1].Name)
			s.reveal = true
			a.markDirty()
		}
	})
}

func (a *app) mcpBody() {
	c := ui.Current()
	s := &a.skills
	b := &s.mcpBrowse
	b.ensureScrolls()
	if b.issues {
		ui.ScrollView().Key("mcp-health").TrackScroll(a.scrollSlot("mcp-health", "issues")).Style(style.Grow(1), style.MinHeight(0), style.Background(colors(currentTheme(c)).card)).Children(func() {
			a.mcpIssues()
		})
		return
	}
	if b.scrollName != s.mcpSel {
		b.scrollName, b.detailScroll = s.mcpSel, ui.NewScrollState()
	}
	ui.ScrollView().Key("mcp-detail:"+s.mcpSel).Style(style.Grow(1), style.MinHeight(0), style.Background(colors(currentTheme(c)).card)).TrackScroll(b.detailScroll).
		Children(func() {
			if i := slices.IndexFunc(s.mcp.Servers, func(sv skills.MCPServer) bool { return sv.Name == s.mcpSel }); i >= 0 {
				a.mcpDetail(s.mcp.Servers[i])
			} else if !s.loaded {
				usageNote(L().CommonScanning())
			} else {
				usageNote(L().McpNoMatch())
			}
		})
}

// mcpTotals 是列表顶上的总计：服务数、各家用得上的数，和体检发现的问题（点开看）。
func (a *app) mcpTotals() {
	c := ui.Current()
	t := c.Theme()
	m := L()
	s := &a.skills
	if !s.loaded {
		return
	}
	var byAgent [skills.NumAgents]int
	for _, sv := range s.mcp.Servers {
		for _, ag := range skills.Agents {
			if sv.Agents[ag].State == skills.On {
				byAgent[ag]++
			}
		}
	}
	ui.Column().Style(style.Padding(0, iconBarPad(), 8, trafficLightX), style.Gap(4)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(m.McpCount(len(s.mcp.Servers))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.Grow(1))
			if s.mcpStats != nil {
				segmentedTight(&s.byUse, m.SkillsSortLabel(), m.SkillsSortName(), m.SkillsSortUsage()).OnChange(a.markDirty)
			}
		})
		ui.Row().Style(style.Gap(12), style.Wrap(true)).Children(func() {
			for _, ag := range skills.Agents {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					agentIcon(ag.String(), smallIcon())
					ui.Text(fmt.Sprint(byAgent[ag])).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
				}).Tooltip(m.McpAgentCountTip(agentTitle(ag.String())))
			}
		})
	})
	if k := len(s.mcp.Issues); k > 0 {
		row := ui.Row().Key("mcp-issues").Style(style.Margin(0, navEnd, 4, trafficLightX-navPad), style.Padding(8, navPad), style.Gap(8), style.Radius(rControl), style.Align(style.Center)).Role(ui.RoleButton).Label(m.McpIssuesLabel())
		selectedBg(row, s.mcpBrowse.issues)
		row.Children(func() {
			ui.Icon(iconInfo).Style(style.FontSize(iconSize), style.TextColor(colors(t).honey), style.NoShrink(true))
			ui.Text(m.SkillsIssuesFound(k)).Style(style.FontSize(fsBody), style.FontFeatures("tnum"), style.Grow(1))
			ui.Icon(iconForward).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		})
		row.OnClick(func() {
			s.mcpBrowse.issues = !s.mcpBrowse.issues
			a.markDirty()
		})
	}
	hline().Style(style.Margin(0, iconBarPad(), 0, trafficLightX))
}

// 服务行只放名称和连接信息，各家的详细状态在主区列出。
func (a *app) mcpRow(sv skills.MCPServer, selected bool) ui.Element {
	row := ui.Column().Key("mcp:"+sv.Name).Style(style.Padding(8, navPad), style.Gap(2), style.Radius(rControl)).Role(ui.RoleButton).Label(sv.Name)
	selectedBg(row, selected)
	row.Children(func() {
		ui.Text(sv.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
		if len(sv.Defs) > 0 {
			launch := mcpLaunch(sv.Defs[0])
			ui.Text(launch).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true)).Tooltip(launch)
		}
	})
	row.OnClick(func() {
		a.skills.selectMCP(sv.Name)
		a.markDirty()
	})
	return row
}

func (a *app) mcpDetail(sv skills.MCPServer) {
	c := ui.Current()
	t := currentTheme(c)
	m := L()
	s := &a.skills
	issues := mcpIssuesOf(s.mcp.Issues, sv.Name)
	ui.Column().Style(style.Padding(cardPad), style.Gap(4), style.NoShrink(true)).Children(func() {
		transport := m.McpTransportStdio()
		if len(sv.Defs) > 0 {
			transport = mcpTransportLabel(m, sv.Defs[0].Transport)
		}
		var count func()
		if len(issues) > 0 {
			count = func() {
				ui.Text(m.McpIssueCount(len(issues))).Style(style.FontSize(fsSmall), style.TextColor(colors(t).honey))
			}
		}
		metaRow(meta(transport), meta(m.McpConfigCount(len(sv.Defs))), count)
		for _, issue := range issues {
			ui.Text(mcpIssueText(m, issue)).Style(style.FontSize(fsSmall), style.TextColor(colors(t).honey), style.LineHeight(1.45))
		}
	})
	if s.mcpStats != nil {
		hline()
		skillUseCard(s.mcpStats[sv.Name])
	}
	hline()
	ui.Column().Style(style.Padding(cardPad), style.Gap(4), style.NoShrink(true)).Children(func() {
		cardTitle(m.SkillsAgentStatus())
		for _, ag := range skills.Agents {
			mcpAgentRow(sv, ag)
		}
		a.mcpProbeButton(sv)
	})
	hline()
	ui.Column().Style(style.Padding(cardPad), style.Gap(4), style.NoShrink(true)).Children(func() {
		cardTitle(m.McpConfigTitle())
		ui.Text(m.McpConfigNote()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint))
		for i, d := range sv.Defs {
			if i > 0 {
				hline()
			}
			mcpDefRow(d)
		}
	})
}

// mcpAgentRow 是一家的状态：用不用，从哪个文件读到它。
func mcpAgentRow(sv skills.MCPServer, ag skills.Agent) {
	c := ui.Current()
	t := currentTheme(c)
	m := L()
	st := sv.Agents[ag]
	ui.Row().Key("mcp-agent-"+ag.String()).Style(style.Padding(8, 0), style.Gap(12), style.Align(style.Start)).Children(func() {
		e := agentIcon(ag.String(), iconSize)
		if st.State != skills.On {
			e.Style(ui.LiveOpacity(0.55))
		}
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(agentTitle(ag.String())).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
				color := style.Palette.TextMuted
				if st.State == skills.On {
					color = colors(t).sage
				}
				ui.Text(skillStateText(m, st.State)).Style(style.FontSize(fsSmall), style.TextColor(color))
				if st.Inferred && st.State != skills.Unseen {
					ui.Text(m.SkillsInferred()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint)).Tooltip(mcpInferredTip(m, ag))
				}
			})
			if why := skillWhy(m, st); why != "" {
				ui.Text(why).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			}
			if st.Via != "" {
				ui.Text(shortPath(st.Via)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(colors(t).faint), style.MaxLines(2))
			}
		})
	})
}

func mcpInferredTip(m locales.Messages, ag skills.Agent) string {
	if ag == skills.Antigravity {
		return m.McpAntigravityInferredTip()
	}
	return m.McpInferredTip()
}

// mcpDefRow 是一份配置：哪家、哪个文件，怎么启动，带了哪些环境变量和请求头。
func mcpDefRow(d skills.MCPDef) {
	c := ui.Current()
	t := currentTheme(c)
	m := L()
	ui.Column().Style(style.Padding(12, 0), style.Gap(8)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			agentIcon(d.Agent.String(), smallIcon())
			ui.Text(shortPath(d.File)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.MaxLines(1), style.Shrink(1)).Tooltip(d.File)
			if d.Plugin {
				ui.Text(m.McpFromPlugin()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint), style.NoShrink(true))
			}
			if d.Disabled {
				ui.Text(m.SkillsStateOff()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint), style.NoShrink(true))
			}
		})
		ui.Text(mcpLaunch(d)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.Padding(8, 12), style.Radius(rCard), style.Background(colors(t).code)).Selectable()
		if len(d.EnvKeys) > 0 {
			ui.Text(m.McpEnvKeys(strings.Join(d.EnvKeys, m.SkillsListSeparator()))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.6))
		}
		if len(d.HeaderKeys) > 0 {
			ui.Text(m.McpHeaderKeys(strings.Join(d.HeaderKeys, m.SkillsListSeparator()))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.6))
		}
	})
}

func mcpIssuesOf(all []skills.MCPIssue, name string) []skills.MCPIssue {
	var out []skills.MCPIssue
	for _, is := range all {
		if is.Name == name {
			out = append(out, is)
		}
	}
	return out
}

func mcpIssueText(m locales.Messages, is skills.MCPIssue) string {
	switch is.Kind {
	case skills.MCPMissingCommand:
		return m.McpMissingCommand(shortPath(is.Detail))
	case skills.MCPMismatch:
		return m.McpMismatch(errtext.Message(is.Detail))
	}
	return is.Detail
}

// mcpIssues 是体检的结果，每条点一下跳到那个服务。
func (a *app) mcpIssues() {
	m := L()
	s := &a.skills
	ui.Column().Style(style.Padding(cardPad), style.Gap(8), style.NoShrink(true)).Children(func() {
		ui.Text(m.McpIssuesNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		ui.Column().Style(style.Gap(2)).Children(func() {
			for i, is := range s.mcp.Issues {
				row := ui.Column().Key(fmt.Sprint("mcp-issue-", i)).Style(style.Padding(8, 12), style.Gap(2), style.Radius(rControl)).Role(ui.RoleButton).Label(is.Name)
				selectedBg(row, false)
				row.Children(func() {
					ui.Text(is.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
					ui.Text(mcpIssueText(m, is)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
				})
				row.OnClick(func() {
					if !slices.ContainsFunc(s.shownMCP(), func(sv skills.MCPServer) bool { return sv.Name == is.Name }) {
						s.mcpQuery, s.mcpAgent = "", 0
					}
					s.selectMCP(is.Name)
					s.reveal = true
					a.markDirty()
				})
			}
		})
	})
}
