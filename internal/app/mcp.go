package app

import (
	"fmt"
	"slices"
	"strings"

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

func (a *app) mcpProbeButton(c *ui.Context, sv skills.MCPServer) {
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
	m := L(c)
	p := a.skills.mcpProbe
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		button := textButton(c, m.McpAntigravityProbe()).Tooltip(m.McpAntigravityProbeTip())
		if p != nil && p.result == "" {
			button.Disabled(true)
		}
		if pressable(button).Clicked() {
			p = &mcpProbeView{name: sv.Name}
			a.skills.mcpProbe = p
			o := skills.MCPOptions{Home: homeDir}
			go func() {
				result := skills.ProbeAntigravityMCP(a.windowContext(), o, sv.Name, def)
				a.update(func() { p.result = result })
			}()
		}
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
		ui.Text(c, note).FontSize(fsSmall).TextColor(c.Theme().TextMuted).Shrink(1)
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
	listScroll, detailScroll ui.ScrollState
	scrollName               string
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

func (a *app) mcpSidebarList(c *ui.Context) {
	s := &a.skills
	m := L(c)
	a.mcpTotals(c)
	list := s.shownMCP()
	cur := s.currentMCPIndex(list)
	nav := ui.Scroll(c.Key("mcp-services")).Grow(1).MinHeight(0).TrackScroll(&s.mcpBrowse.listScroll).
		Focusable().FocusRing(false).Label(m.McpListLabel())
	nav.Children(func() {
		if len(list) == 0 {
			note := m.McpNoMatch()
			if !s.loaded {
				note = m.CommonScanning()
			}
			ui.Column(c).Padding(4, iconBarPad(), cardPad, trafficLightX).Children(func() { usageNote(c, note) })
			return
		}
		ui.Column(c).Padding(4, navEnd, cardPad, trafficLightX-navPad).Gap(2).Children(func() {
			for i, sv := range list {
				row := a.mcpRow(c, sv, cur == i)
				if s.reveal && cur == i {
					row.ScrollIntoView()
					s.reveal = false
				}
			}
		})
	})
	switch {
	case nav.Shortcut(0, ui.KeyDown) && cur+1 < len(list):
		cur++
	case nav.Shortcut(0, ui.KeyUp) && cur > 0:
		cur--
	default:
		return
	}
	s.selectMCP(list[cur].Name)
	s.reveal = true
}

func (a *app) mcpBody(c *ui.Context) {
	s := &a.skills
	b := &s.mcpBrowse
	if b.issues {
		ui.Scroll(c.Key("mcp-health")).Grow(1).MinHeight(0).Background(colors(c.Theme()).card).Children(func() {
			a.mcpIssues(c)
		})
		return
	}
	if b.scrollName != s.mcpSel {
		b.scrollName, b.detailScroll = s.mcpSel, ui.ScrollState{}
	}
	ui.Scroll(c.Key("mcp-detail:" + s.mcpSel)).Grow(1).MinHeight(0).TrackScroll(&b.detailScroll).
		Background(colors(c.Theme()).card).Children(func() {
		if i := slices.IndexFunc(s.mcp.Servers, func(sv skills.MCPServer) bool { return sv.Name == s.mcpSel }); i >= 0 {
			a.mcpDetail(c, s.mcp.Servers[i])
		} else if !s.loaded {
			usageNote(c, L(c).CommonScanning())
		} else {
			usageNote(c, L(c).McpNoMatch())
		}
	})
}

// mcpTotals 是列表顶上的总计：服务数、各家用得上的数，和体检发现的问题（点开看）。
func (a *app) mcpTotals(c *ui.Context) {
	t := c.Theme()
	m := L(c)
	s := &a.skills
	if !s.loaded {
		return
	}
	var byAgent [skills.NumAgents]int
	for _, sv := range s.mcp.Servers {
		for _, ag := range skills.Agents[:skills.ZCode] {
			if sv.Agents[ag].State == skills.On {
				byAgent[ag]++
			}
		}
	}
	ui.Column(c).Padding(0, iconBarPad(), 8, trafficLightX).Gap(4).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.McpCount(len(s.mcp.Servers))).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Grow(1)
			if s.mcpStats != nil {
				segmentedTight(c, &s.byUse, m.SkillsSortLabel(), m.SkillsSortName(), m.SkillsSortUsage())
			}
		})
		ui.Row(c).Gap(12).Wrap().Children(func() {
			for _, ag := range skills.Agents[:skills.ZCode] {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					agentIcon(c, ag.String(), smallIcon())
					ui.Text(c, fmt.Sprint(byAgent[ag])).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
				}).Tooltip(m.McpAgentCountTip(agentTitle(ag.String())))
			}
		})
	})
	if k := len(s.mcp.Issues); k > 0 {
		row := ui.Row(c.Key("mcp-issues")).Margin(0, navEnd, 4, trafficLightX-navPad).Padding(8, navPad).Gap(8).Radius(rControl).AlignItems(ui.Center).Role(ui.RoleButton).Label(m.McpIssuesLabel())
		selectedBg(c, row, s.mcpBrowse.issues)
		row.Children(func() {
			ui.Icon(c, iconInfo).FontSize(iconSize).TextColor(colors(t).honey).Shrink(0)
			ui.Text(c, m.SkillsIssuesFound(k)).FontSize(fsBody).FontFeatures("tnum").Grow(1)
			ui.Icon(c, iconForward).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
		})
		if row.Clicked() {
			s.mcpBrowse.issues = !s.mcpBrowse.issues
		}
	}
	hline(c).Margin(0, iconBarPad(), 0, trafficLightX)
}

// 服务行只放名称和连接信息，各家的详细状态在主区列出。
func (a *app) mcpRow(c *ui.Context, sv skills.MCPServer, selected bool) ui.Element {
	t := c.Theme()
	row := ui.Column(c.Key("mcp:"+sv.Name)).Padding(8, navPad).Gap(2).Radius(rControl).Role(ui.RoleButton).Label(sv.Name)
	selectedBg(c, row, selected)
	row.Children(func() {
		ui.Text(c, sv.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
		if len(sv.Defs) > 0 {
			launch := mcpLaunch(sv.Defs[0])
			ui.Text(c, launch).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().Tooltip(launch)
		}
	})
	if row.Clicked() {
		a.skills.selectMCP(sv.Name)
	}
	return row
}

func (a *app) mcpDetail(c *ui.Context, sv skills.MCPServer) {
	t := c.Theme()
	m := L(c)
	s := &a.skills
	issues := mcpIssuesOf(s.mcp.Issues, sv.Name)
	ui.Column(c).Padding(cardPad).Gap(4).Shrink(0).Children(func() {
		transport := m.McpTransportStdio()
		if len(sv.Defs) > 0 {
			transport = mcpTransportLabel(m, sv.Defs[0].Transport)
		}
		var count func()
		if len(issues) > 0 {
			count = func() {
				ui.Text(c, m.McpIssueCount(len(issues))).FontSize(fsSmall).TextColor(colors(t).honey)
			}
		}
		metaRow(c, meta(c, transport), meta(c, m.McpConfigCount(len(sv.Defs))), count)
		for _, issue := range issues {
			ui.Text(c, mcpIssueText(m, issue)).FontSize(fsSmall).TextColor(colors(t).honey).LineHeight(1.45)
		}
	})
	if s.mcpStats != nil {
		hline(c)
		skillUseCard(c, s.mcpStats[sv.Name])
	}
	hline(c)
	ui.Column(c).Padding(cardPad).Gap(4).Shrink(0).Children(func() {
		cardTitle(c, m.SkillsAgentStatus())
		for _, ag := range skills.Agents[:skills.ZCode] {
			mcpAgentRow(c, sv, ag)
		}
		a.mcpProbeButton(c, sv)
	})
	hline(c)
	ui.Column(c).Padding(cardPad).Gap(4).Shrink(0).Children(func() {
		cardTitle(c, m.McpConfigTitle())
		ui.Text(c, m.McpConfigNote()).FontSize(fsSmall).TextColor(colors(t).faint)
		for i, d := range sv.Defs {
			if i > 0 {
				hline(c)
			}
			mcpDefRow(c, d)
		}
	})
}

// mcpAgentRow 是一家的状态：用不用，从哪个文件读到它。
func mcpAgentRow(c *ui.Context, sv skills.MCPServer, ag skills.Agent) {
	t := c.Theme()
	m := L(c)
	st := sv.Agents[ag]
	ui.Row(c.Key("mcp-agent-"+ag.String())).Padding(8, 0).Gap(12).AlignItems(ui.Start).Children(func() {
		e := agentIcon(c, ag.String(), iconSize)
		if st.State != skills.On {
			e.Opacity(0.55)
		}
		ui.Column(c).Gap(2).Grow(1).Shrink(1).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, agentTitle(ag.String())).FontSize(fsBody).FontWeight(fwMedium)
				color := t.TextMuted
				if st.State == skills.On {
					color = colors(t).sage
				}
				ui.Text(c, skillStateText(m, st.State)).FontSize(fsSmall).TextColor(color)
				if st.Inferred && st.State != skills.Unseen {
					ui.Text(c, m.SkillsInferred()).FontSize(fsSmall).TextColor(colors(t).faint).Tooltip(mcpInferredTip(m, ag))
				}
			})
			if why := skillWhy(m, st); why != "" {
				ui.Text(c, why).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45)
			}
			if st.Via != "" {
				ui.Text(c, shortPath(st.Via)).FontSize(fsSmall).Font(monoFont).TextColor(colors(t).faint).MaxLines(2)
			}
		})
	})
}

func mcpInferredTip(m locales.Messages, ag skills.Agent) string {
	if ag == skills.Antigravity {
		return m.McpAntigravityInferredTip()
	}
	if ag == skills.Cursor {
		return m.McpCursorInferredTip()
	}
	return m.McpInferredTip()
}

// mcpDefRow 是一份配置：哪家、哪个文件，怎么启动，带了哪些环境变量和请求头。
func mcpDefRow(c *ui.Context, d skills.MCPDef) {
	t := c.Theme()
	m := L(c)
	ui.Column(c).Padding(12, 0).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			agentIcon(c, d.Agent.String(), smallIcon())
			ui.Text(c, shortPath(d.File)).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).MaxLines(1).Shrink(1).Tooltip(d.File)
			if d.Plugin {
				ui.Text(c, m.McpFromPlugin()).FontSize(fsSmall).TextColor(colors(t).faint).Shrink(0)
			}
			if d.Disabled {
				ui.Text(c, m.SkillsStateOff()).FontSize(fsSmall).TextColor(colors(t).faint).Shrink(0)
			}
		})
		ui.Text(c, mcpLaunch(d)).FontSize(fsSmall).Font(monoFont).Padding(8, 12).Radius(rCard).Background(colors(t).code).Selectable()
		if len(d.EnvKeys) > 0 {
			ui.Text(c, m.McpEnvKeys(strings.Join(d.EnvKeys, m.SkillsListSeparator()))).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.6)
		}
		if len(d.HeaderKeys) > 0 {
			ui.Text(c, m.McpHeaderKeys(strings.Join(d.HeaderKeys, m.SkillsListSeparator()))).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.6)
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
func (a *app) mcpIssues(c *ui.Context) {
	t := c.Theme()
	m := L(c)
	s := &a.skills
	ui.Column(c).Padding(cardPad).Gap(8).Shrink(0).Children(func() {
		ui.Text(c, m.McpIssuesNote()).FontSize(fsSmall).TextColor(t.TextMuted)
		ui.Column(c).Gap(2).Children(func() {
			for i, is := range s.mcp.Issues {
				row := ui.Column(c.Key(fmt.Sprint("mcp-issue-", i))).Padding(8, 12).Gap(2).Radius(rControl).Role(ui.RoleButton).Label(is.Name)
				selectedBg(c, row, false)
				row.Children(func() {
					ui.Text(c, is.Name).FontSize(fsBody).FontWeight(fwMedium)
					ui.Text(c, mcpIssueText(m, is)).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45)
				})
				if row.Clicked() {
					if !slices.ContainsFunc(s.shownMCP(), func(sv skills.MCPServer) bool { return sv.Name == is.Name }) {
						s.mcpQuery, s.mcpAgent = "", 0
					}
					s.selectMCP(is.Name)
					s.reveal = true
				}
			}
		})
	})
}
