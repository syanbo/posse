package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/skills"
	"posse/locales"
)

// 技能管理：侧栏的「技能」页管全局（用户级、账号同步、插件、系统技能和体检），文件栏的「技能」页签只管当前工作区的项目级技能。
// 扫描和各家的读取规则在 internal/skills，方案见 docs/plans/skills.md。

// skillsBoardID 是侧栏里「技能」一项的 ID；工作区 ID 都以 w_ 开头，不会冲突。
const skillsBoardID = "skills"

// dialogOpenSig 把过渡期的 bool 开关字段双向桥接到 1.0 的 *ui.Signal[bool]，
// 供 ui.Dialog / ui.Popover 响应外部修改与点击遮罩/Esc 关闭。
func (a *app) dialogOpenSig(ptr *bool, onClose ...func()) *ui.Signal[bool] {
	openSig := ui.NewSignal(*ptr)
	ui.Watch(func() bool {
		a.sigs.track()
		return *ptr
	}, func(on, _ bool) {
		if openSig.Peek() != on {
			openSig.Set(on)
		}
	})
	ui.Watch(openSig.Get, func(on, _ bool) {
		if *ptr != on {
			*ptr = on
			if !on {
				for _, fn := range onClose {
					if fn != nil {
						fn()
					}
				}
			}
			a.markDirty()
		}
	})
	return openSig
}

// dialogOpenCondSig 为基于条件判断（如指针非 nil）的过渡期弹窗提供 1.0 *ui.Signal[bool] 桥接。
func (a *app) dialogOpenCondSig(isOpen func() bool, onClose func()) *ui.Signal[bool] {
	openSig := ui.NewSignal(isOpen())
	ui.Watch(func() bool {
		a.sigs.track()
		return isOpen()
	}, func(on, _ bool) {
		if openSig.Peek() != on {
			openSig.Set(on)
		}
	})
	ui.Watch(openSig.Get, func(on, _ bool) {
		if !on && isOpen() {
			if onClose != nil {
				onClose()
			}
			a.markDirty()
		}
	})
	return openSig
}

// skillsView 是技能页的状态。
type skillsView struct {
	visible    bool
	loading    bool
	req        int // 每次扫描加一，过时的结果不要
	cat        skills.Catalog
	loaded     bool
	sel        string // 选中技能的真实目录
	reveal     bool   // 方向键换了选中：下一帧把它滚进视野
	list       *ui.ListElement[skillCatalogRow, string]
	listScroll *ui.ScrollState
	query      string
	agent      int // 0 全部，其余是 skills.Agents[agent-1] 用得上的
	byUse      int // 列表排序：0 按名字，1 按用量（多的在前）
	page       int // 0 技能，1 MCP

	reader         skillReaderView
	tree           skillTreeView
	issues         bool
	groupCollapsed map[skills.Scope]bool // 手动收起的技能分组；空时全部展开
	filterKey      string                // 搜索或只看更新期间的临时折叠键，条件变化时重置
	filterClosed   map[skills.Scope]bool // 搜索或只看更新期间临时收起的分组

	mcpQuery  string
	mcpAgent  int
	mcpBrowse mcpBrowseView
	mcp       skills.MCPCatalog
	mcpProbe  *mcpProbeView
	mcpSel    string // 选中的 MCP 服务名

	// 检查更新：点了才查（要联网），结果一直留着，更新后锁文件里的版本对上了标记自然消失
	updates     *skills.Updates
	checking    bool
	checkReq    int
	onlyUpdates bool // 只看有新版本的

	// 跨会话的用量，单独在后台算：第一次要把各家的会话文件都读一遍（几十秒），之后按文件缓存
	stats    map[string]*history.SkillStat
	mcpStats map[string]*history.SkillStat // MCP 服务的用量，和技能同一遍算
	// 关掉技能页时在算的那一遍接着算，不另起：头一次要读完所有会话文件（几十秒），
	// 关了又开再起一遍就是两遍同时读。算完时页面关着就不留结果，再开时读缓存很快
	statsLoading bool
	statsDone    int
	statsTotal   int
}

// skillsPanelView 是文件栏「技能」页签的状态：当前工作区的项目级技能。
type skillsPanelView struct {
	key     string // 工作区目录，变了就重扫
	agyDir  string
	agyDirs []string
	real    string // 解开链接后的工作区目录（/tmp 是 /private/tmp 的链接），技能目录是解开的，按它算相对路径
	cat     skills.Catalog
	poll    panelPoll
}

// findCodex、findGrok 找 codex、grok 可执行文件，测试里换掉免得拉起真的。
var (
	findCodex = skills.FindCodex
	findGrok  = skills.FindGrok
	// skillStats 是算技能用量的函数，测试里换掉
	skillStats = history.SkillStats
	// skillsWork 记着技能页起的后台扫描、统计：测试换回 homeDir、findCodex 这些之前等它们读完
	skillsWork sync.WaitGroup
)

// skillsRefresh 是文件栏的技能页签开着时多久重扫一次：只是 stat 几个目录。
const skillsRefresh = 3 * time.Second

func (a *app) setSkillsVisible(v bool) {
	s := &a.skills
	opened := v && !s.visible
	s.visible = v
	if opened {
		a.scanSkills()
	}
}

// scanSkills 在后台扫全局的技能，Codex 的状态问它的 app-server（插件技能只有它算得准），问不到按文件推算。
func (a *app) scanSkills() {
	s := &a.skills
	s.req++
	s.loading = true
	s.mcpProbe = nil
	req := s.req
	skillsWork.Add(1)
	go func() {
		defer skillsWork.Done()
		codex := findCodex(homeDir)
		// MCP 另起一路扫、扫完自己交给界面：grok 慢时不拖着技能列表
		skillsWork.Add(1)
		go func() {
			defer skillsWork.Done()
			mcp := skills.ScanMCP(context.Background(), skills.MCPOptions{Home: homeDir, Codex: codex, Grok: findGrok(homeDir)})
			a.update(func() {
				if s.req == req {
					s.mcp = mcp
				}
			})
		}()
		var list []skills.CodexSkill
		if codex != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			list, _ = skills.CodexList(ctx, codex, homeDir)
			cancel()
		}
		cat := skills.Scan(skills.Options{Home: homeDir, Codex: list})
		a.update(func() {
			if s.req != req {
				return
			}
			s.cat, s.loaded, s.loading = cat, true, false
			s.tree.rescan(cat.Skills)
			a.rescanSkillDocuments(cat.Skills)
			if len(cat.Issues) == 0 {
				s.issues = false
			}
		})
		a.update(a.readPosseSkills)
	}()
	if !s.statsLoading {
		s.statsLoading = true
		cache := ""
		if a.home != "" {
			cache = filepath.Join(a.home, "skill-usage.json")
		}
		skillsWork.Add(1)
		go func() {
			defer skillsWork.Done()
			stats, _ := skillStats(context.Background(), history.Roots{Home: homeDir}, cache, func(done, total int) {
				a.update(func() { s.statsDone, s.statsTotal = done, total })
			})
			a.update(func() {
				s.statsLoading = false
				if s.visible && stats != nil {
					s.stats, s.mcpStats = stats.Skills, stats.MCP
				}
			})
		}()
	}
}

// checkSkillUpdates 在后台查 npx skills 装的技能有没有新版本。
func (a *app) checkSkillUpdates() {
	s := &a.skills
	s.checkReq++
	req := s.checkReq
	s.checking = true
	go func() {
		u := skills.CheckUpdates(context.Background(), homeDir)
		a.update(func() {
			if s.checkReq != req {
				return
			}
			s.updates, s.checking = &u, false
		})
	}()
}

// updateCount 是有新版本的技能数。
func (s *skillsView) updateCount() int {
	n := 0
	for _, sk := range s.cat.Skills {
		if s.updates.HasUpdate(sk) {
			n++
		}
	}
	return n
}

func (a *app) releaseSkills() {
	s := &a.skills
	s.req++
	s.reader.close()
	s.tree.release()
	*s = skillsView{req: s.req, query: s.query, agent: s.agent, byUse: s.byUse, page: s.page,
		groupCollapsed: s.groupCollapsed, mcpQuery: s.mcpQuery, mcpAgent: s.mcpAgent,
		updates: s.updates, checking: s.checking, checkReq: s.checkReq, onlyUpdates: s.onlyUpdates,
		statsLoading: s.statsLoading, statsDone: s.statsDone, statsTotal: s.statsTotal}
}

func (a *app) skillsSidebarItem() ui.Element {
	item := a.navTile(skillsBoardID, iconSkill, L().SkillsTitle(), nil)
	if a.revealSel && a.selected == skillsBoardID {
		item.ScrollIntoView(ui.ScrollIntoViewOptions{})
		a.revealSel = false
	}
	return item
}

// skillAgentLabels 是技能页按 agent 筛选的分段。
func skillAgentLabels(m locales.Messages, agents []skills.Agent) []string {
	labels := []string{m.CommonAll()}
	for _, ag := range agents {
		labels = append(labels, agentTitle(ag.String()))
	}
	return labels
}

// scopePosse 是列表里 Posse 自带技能的一组：它们装在用户目录里，扫描算作用户级，界面上单列出来。
const scopePosse skills.Scope = "posse"

// listScope 是技能在列表里归哪一组。
func listScope(sk skills.Skill) skills.Scope {
	if sk.Meta.Posse && sk.Scope == skills.ScopeUser {
		return scopePosse
	}
	return sk.Scope
}

// scopeLabels 是技能来源的写法和列表里分组的顺序。
var scopeLabels = []struct {
	scope skills.Scope
	label func(locales.Messages) string
}{
	{scopePosse, locales.Messages.SkillsScopePosse},
	{skills.ScopeUser, locales.Messages.SkillsScopeUser},
	{skills.ScopeSynced, locales.Messages.SkillsScopeSynced},
	{skills.ScopePlugin, locales.Messages.SkillsScopePlugin},
	{skills.ScopeSystem, locales.Messages.SkillsScopeSystem},
	{skills.ScopeProject, locales.Messages.SkillsScopeProject},
}

func scopeLabel(m locales.Messages, sc skills.Scope) string {
	for _, s := range scopeLabels {
		if s.scope == sc {
			return s.label(m)
		}
	}
	return string(sc)
}

func (s *skillsView) matchesSkill(sk skills.Skill, query string) bool {
	if sk.Scope == skills.ScopeProject || s.onlyUpdates && !s.updates.HasUpdate(sk) {
		return false
	}
	if s.agent > 0 && sk.Agents[skills.Agents[s.agent-1]].State == skills.Unseen {
		return false
	}
	return query == "" || strings.Contains(strings.ToLower(sk.Name), query) || strings.Contains(strings.ToLower(sk.Description), query)
}

// shownSkills 是技能页列出的技能：不含项目级（文件栏里看），按搜索词和 agent 筛过。
func (s *skillsView) shownSkills() []skills.Skill {
	q := strings.ToLower(strings.TrimSpace(s.query))
	var out []skills.Skill
	for _, sk := range s.cat.Skills {
		if s.matchesSkill(sk, q) {
			out = append(out, sk)
		}
	}
	order := func(sc skills.Scope) int {
		return slices.IndexFunc(scopeLabels, func(x struct {
			scope skills.Scope
			label func(locales.Messages) string
		}) bool {
			return x.scope == sc
		})
	}
	slices.SortStableFunc(out, func(x, y skills.Skill) int {
		if d := order(listScope(x)) - order(listScope(y)); d != 0 {
			return d
		}
		if s.byUse == 1 && s.stats != nil {
			if d := s.uses(y.Name) - s.uses(x.Name); d != 0 {
				return d
			}
		}
		return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	})
	return out
}

// refreshButton 是顶栏的重新扫描：技能和 MCP 一起扫。
func (a *app) refreshButton() {
	s := &a.skills
	refresh := ui.Box().Style(style.NoShrink(true))
	if s.loading {
		refresh.Disabled(true).Style(ui.LiveOpacity(0.5))
	}
	refresh.Children(func() {
		iconButtonSized(iconRefresh, L().SkillsRescan(), compactBox(), smallIcon()).Key("skills-refresh").OnClick(func() {
			a.scanSkills()
			a.markDirty()
		})
	})
}

// uses 是技能在所有会话里用过的次数。
func (s *skillsView) uses(name string) int {
	if st := s.stats[name]; st != nil {
		return st.Count
	}
	return 0
}

// skillUpdatesLine 是检查更新的结果：有新版本时点一下只看它们（再点回到全部），都是最新的写一句，
// 有查不了的来源一并写上，悬停看原因。
func (a *app) skillUpdatesLine() {
	m := L()
	s := &a.skills
	u := s.updates
	if u == nil {
		return
	}
	n := s.updateCount()
	var problems []string
	if len(u.Failed) > 0 {
		problems = append(problems, m.SkillsSourcesFailed(len(u.Failed)))
	}
	var gone []string
	for _, sk := range s.cat.Skills {
		if u.IsGone(sk) {
			gone = append(gone, m.SkillsGoneLine(sk.Name))
		}
	}
	if len(gone) > 0 {
		problems = append(problems, m.SkillsGoneCount(len(gone)))
	}
	failed := strings.Join(problems, m.SkillsClauseSeparator())
	var lines []string
	for _, f := range u.Failed {
		lines = append(lines, m.SkillsSourceFailedLine(f.Source, errtext.Message(f.Err)))
	}
	why := strings.Join(append(lines, gone...), "\n")
	if n == 0 {
		text := m.SkillsUpToDate()
		if failed != "" {
			text = m.SkillsUpToDateWith(failed)
		}
		e := ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Margin(0, iconBarPad(), 8, trafficLightX))
		if failed != "" {
			e.Tooltip(why)
		}
		return
	}
	row := ui.Column().Key("skill-updates").Style(style.Margin(0, navEnd, 4, trafficLightX-navPad), style.Padding(6, navPad), style.Gap(2), style.Radius(rControl)).Role(ui.RoleButton).Label(m.SkillsUpdatesLabel())
	selectedBg(row, s.onlyUpdates)
	row.Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Icon(iconFetch).Style(style.FontSize(iconSize), style.TextColor(style.Palette.Accent), style.NoShrink(true))
			ui.Text(m.SkillsUpdatesCount(n)).Style(style.FontSize(fsBody), style.FontFeatures("tnum"))
		})
		if failed != "" {
			ui.Text(failed).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted)).Tooltip(why)
		}
	})
	if s.onlyUpdates {
		row.Tooltip(m.SkillsShowAllTip())
	} else {
		row.Tooltip(m.SkillsShowUpdatesTip())
	}
	row.OnClick(func() {
		s.onlyUpdates = !s.onlyUpdates
		a.markDirty()
	})
}

// skillTotals 在目录上方显示总数、排序、更新和体检结果。
func (a *app) skillTotals() {
	c := ui.Current()
	t := c.Theme()
	m := L()
	s := &a.skills
	if !s.loaded {
		return
	}
	n := 0
	for _, sk := range s.cat.Skills {
		if sk.Scope != skills.ScopeProject {
			n++
		}
	}
	ui.Column().Style(style.Padding(0, iconBarPad(), 8, trafficLightX), style.Gap(4)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(m.SkillsCount(n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.Grow(1))
			segmentedTight(&s.byUse, m.SkillsSortLabel(), m.SkillsSortName(), m.SkillsSortUsage()).OnChange(a.markDirty)
		})
		if s.statsLoading && s.stats == nil {
			note := m.SkillsCountingUsage()
			if s.statsTotal > 0 {
				note = m.SkillsCountingUsageProgress(s.statsDone, s.statsTotal)
			}
			ui.Text(note).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		}
	})
	a.skillUpdatesLine()
	a.posseSkillsLine()
	if k := len(s.cat.Issues); k > 0 {
		row := ui.Row().Key("skill-issues").Style(style.Margin(0, navEnd, 4, trafficLightX-navPad), style.Padding(8, navPad), style.Gap(8), style.Radius(rControl), style.Align(style.Center)).Role(ui.RoleButton).Label(m.SkillsIssuesLabel())
		selectedBg(row, s.issues)
		row.Children(func() {
			ui.Icon(iconInfo).Style(style.FontSize(iconSize), style.TextColor(colors(t).honey), style.NoShrink(true))
			ui.Text(m.SkillsIssuesFound(k)).Style(style.FontSize(fsBody), style.FontFeatures("tnum"), style.Grow(1))
			ui.Icon(iconForward).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		})
		row.OnClick(func() {
			s.issues = !s.issues
			a.markDirty()
		})
	}
	hline().Style(style.Margin(0, iconBarPad(), 0, trafficLightX))
}

func skillGroupHeader(scope skills.Scope, label string, n int, open, topGap bool) ui.Element {
	c := ui.Current()
	t := currentTheme(c)
	head := ui.Row().Key("skill-group:"+string(scope)).Style(
		style.Padding(6, navPad),
		style.Gap(4),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Background(style.Transparent),
		style.Hover(style.Background(colors(t).wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label)
	if topGap {
		head.Style(style.Margin(6, 0, 0, 0))
	}
	head.Children(func() {
		turn := float32(0)
		if open {
			turn = 90
		}
		ui.Icon(iconChevron).Style(
			style.FontSize(fsSmall),
			style.TextColor(style.Palette.TextMuted),
			style.NoShrink(true),
			style.Rotate(turn),
			ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}, Pose: true}),
		)
		ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		ui.Text(fmt.Sprint(n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(colors(t).faint), style.NoShrink(true))
	})
	return head
}

// skillMarks 是一行末尾四家的状态：用得上的是 agent 的色块，只能手动调用的淡一些，关了的更淡，
// 读不到的是同形的淡底空块（不用淡图标，免得和关了混淆），四家对齐成列。悬停看原因。toggle 不为空时能开关的那几家点一下切换（先弹框确认）。
func skillMarks(sk skills.Skill, toggle func(ag skills.Agent, enable bool)) {
	agentMarks(skills.Agents[:], sk.Agents, func(ag skills.Agent) bool { return toggle != nil && skills.CanToggle(ag, sk) }, toggle)
}

// agentMarks 是技能和 MCP 共用的状态标记；can 说哪几家点一下能切换，toggle 为空时都不能。
func agentMarks(agents []skills.Agent, sts [skills.NumAgents]skills.Status, can func(skills.Agent) bool, toggle func(ag skills.Agent, enable bool)) {
	c := ui.Current()
	ui.Row().Style(style.Gap(4), style.NoShrink(true)).Children(func() {
		for _, ag := range agents {
			st := sts[ag]
			size := smallIcon()
			tip := skillStateTip(L(), ag, st)
			if st.State == skills.Unseen {
				ui.Box().Style(style.Width(size), style.Height(size), style.Radius(size*0.26), style.Background(colors(currentTheme(c)).fill), style.NoShrink(true)).Tooltip(tip)
				continue
			}
			can := toggle != nil && can(ag)
			if can {
				if st.State == skills.Off {
					tip += "\n" + L().SkillsClickToEnable()
				} else {
					tip += "\n" + L().SkillsClickToDisable()
				}
			}
			e := agentIcon(ag.String(), size).Tooltip(tip)
			switch st.State {
			case skills.Manual:
				e.Style(ui.LiveOpacity(0.55))
			case skills.Off, skills.Shadowed:
				e.Style(ui.LiveOpacity(0.2))
			}
			if can {
				e.Role(ui.RoleButton).Label(agentTitle(ag.String()))
				pressable(e).OnClick(func() {
					toggle(ag, st.State == skills.Off)
				})
			}
		}
	})
}

func skillStateText(m locales.Messages, st skills.State) string {
	switch st {
	case skills.On:
		return m.SkillsStateOn()
	case skills.Manual:
		return m.SkillsStateManual()
	case skills.Off:
		return m.SkillsStateOff()
	case skills.Shadowed:
		return m.SkillsStateShadowed()
	}
	return m.SkillsStateUnseen()
}

// skillWhy 是这家对技能是这个状态的原因，按界面语言写。
func skillWhy(m locales.Messages, st skills.Status) string {
	if st.NotRead != "" {
		if len(st.Reads) == 0 {
			return m.SkillsNotRead(st.NotRead)
		}
		return m.SkillsNotReadReads(st.NotRead, strings.Join(st.Reads, m.SkillsListSeparator()))
	}
	return errtext.Message(st.Why)
}

func skillStateTip(m locales.Messages, ag skills.Agent, st skills.Status) string {
	tip := m.SkillsStateTip(agentTitle(ag.String()), skillStateText(m, st.State))
	if why := skillWhy(m, st); why != "" {
		tip += "\n" + why
	}
	if st.Inferred && st.State != skills.Unseen {
		tip += "\n" + m.SkillsInferredNote()
	}
	return tip
}

// skillDetail 是右边的详情：来源和位置、完整说明、操作、用量和各家状态（技能名称显示在顶栏首个标签上）。
func (a *app) skillDetail(sk skills.Skill) {
	c := ui.Current()
	t := currentTheme(c)
	m := L()
	ui.Column().Style(style.Padding(cardPad), style.Gap(8), style.NoShrink(true)).Children(func() {
		var source func()
		if sk.Source != "" {
			source = metaMono(nil, sk.Source, m.SkillsSourceTip())
		}
		metaRow(meta(scopeLabel(m, listScope(sk))), source, metaMono(iconFolder, shortPath(sk.Dir), sk.Dir))
		if a.skills.updates.IsGone(sk) {
			ui.Text(m.SkillsGoneNote()).
				Style(style.FontSize(fsSmall), style.TextColor(colors(t).honey), style.LineHeight(1.45))
		}
		if sk.Description != "" {
			ui.Text(sk.Description).Style(style.FontSize(fsBody), style.LineHeight(1.55)).Selectable()
		}
		a.skillDetailActions(sk)
	})
	if a.skills.stats != nil {
		hline()
		skillUseCard(a.skills.stats[sk.Name])
	}
	hline()
	ui.Column().Style(style.Padding(cardPad), style.Gap(4), style.NoShrink(true)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Margin(0, 0, 4, 0)).Children(func() {
			cardTitle(m.SkillsAgentStatus())
			skillTrigger(sk.Meta)
		})
		for i, ag := range skills.Agents {
			if i > 0 {
				hline()
			}
			a.skillAgentRow(sk, ag, skills.Options{Home: homeDir})
		}
	})
}

func (a *app) skillDetailActions(sk skills.Skill) {
	c := ui.Current()
	m := L()
	ui.Row().Key("skill-actions").Style(style.Wrap(true), style.Gap(8), style.Align(style.Center)).Role(ui.RoleGroup).Label(m.SkillsFileActions()).Children(func() {
		skillDetailButton(iconFolder, m.CommonRevealInFinder(), style.Palette.Text).Key("skill-act-reveal").OnClick(func() {
			mygo.Shell.ShowItemInFolder(sk.Dir)
		})
		if sk.SourceURL != "" {
			skillDetailButton(iconOpen, m.SkillsOpenSourcePage(), style.Palette.Text).Key("skill-act-source").OnClick(func() {
				c.OpenURL(sk.SourceURL)
			})
		}
		bundled := listScope(sk) == scopePosse
		if bundled {
			if slices.Contains(a.posseSkills.st.Outdated, sk.Name) {
				skillDetailButton(iconFetch, m.SkillsUpdate(), style.Palette.Accent).Key("skill-act-posse-update").OnClick(func() {
					a.installPosseSkills(m)
					a.markDirty()
				})
			}
		} else if sk.Source != "" {
			color := style.Palette.Text
			if a.skills.updates.HasUpdate(sk) {
				color = style.Palette.Accent
			}
			skillDetailButton(iconFetch, m.SkillsUpdate(), color).Key("skill-act-update").OnClick(func() {
				args, err := skills.UpdateArgs([]string{sk.Name}, true)
				if err != nil {
					a.err = errtext.Text(err)
					a.markDirty()
				} else {
					a.askSkillCommand(m, m.SkillsUpdateConfirm(sk.Name), m.SkillsUpdateBody(sk.Source), skills.ShellLine(args), a.skillsWorkspace(), false)
					if a.skillRun.open {
						a.skillRun.anyWS = true
					}
					a.markDirty()
				}
			})
		}
		if sk.Source != "" {
			skillDetailButton(iconTrash, m.CommonDelete(), style.Palette.Danger).Key("skill-act-remove").OnClick(func() {
				a.askSkillRemove(m, sk, a.skillsWorkspace(), true)
				a.markDirty()
			})
		} else if sk.Scope == skills.ScopeUser {
			skillDetailButton(iconTrash, m.CommonMoveToTrash(), style.Palette.Danger).Key("skill-act-trash").OnClick(func() {
				a.askTrashSkill(m, sk)
				a.markDirty()
			})
		}
	})
}

func skillDetailButton(icon *ui.SVG, label string, fg style.Color) ui.Element {
	c := ui.Current()
	p := colors(currentTheme(c))
	b := ui.ButtonBase().Style(
		style.Height(buttonBox()),
		style.Padding(0, 8),
		style.Gap(4),
		style.Radius(rControl),
		style.Background(p.fill),
		style.Hover(style.Background(p.fillHi)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label)
	b.Children(func() {
		ui.Icon(icon).Style(style.FontSize(smallIcon()), style.TextColor(fg))
		ui.Text(label).Style(style.FontSize(fsBody), style.TextColor(fg), style.SingleLine(true))
	})
	return pressable(b)
}

// skillAgentRow 是详情里一家的状态：色块、名字、状态，下面一行是原因和读到它的路径；能开关的行尾有开关。
func (a *app) skillAgentRow(sk skills.Skill, ag skills.Agent, o skills.Options) {
	c := ui.Current()
	t := currentTheme(c)
	m := L()
	st := sk.Agents[ag]
	ui.Row().Key("agent-"+ag.String()).Style(style.Padding(6, 0), style.Gap(12), style.Align(style.Start)).Children(func() {
		e := agentIcon(ag.String(), iconSize)
		if st.State != skills.On {
			e.Style(ui.LiveOpacity(0.55))
		}
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(agentTitle(ag.String())).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
				color := style.Palette.TextMuted
				switch st.State {
				case skills.On:
					color = colors(t).sage
				case skills.Shadowed:
					color = colors(t).honey
				}
				ui.Text(skillStateText(m, st.State)).Style(style.FontSize(fsSmall), style.TextColor(color))
				if st.Inferred && st.State != skills.Unseen {
					ui.Text(m.SkillsInferred()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint)).Tooltip(m.McpInferredTip())
				}
			})
			if why := skillWhy(m, st); why != "" {
				ui.Text(why).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			}
			if st.Via != "" {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(shortPath(st.Via)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(colors(t).faint), style.MaxLines(2), style.Shrink(1))
					// Codex 报的是 SKILL.md 的路径
					// 只看这条路径本身是不是链接：上级目录是链接（如 ~/.claude 链到 dotfiles）时它照样不是软链
					if fi, err := os.Lstat(strings.TrimSuffix(st.Via, string(filepath.Separator)+"SKILL.md")); err == nil && fi.Mode()&os.ModeSymlink != 0 {
						ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Tooltip(m.SkillsSymlinkTip(shortPath(sk.Dir))).Children(func() {
							ui.Icon(iconFolderLink).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint))
							ui.Text(m.SkillsSymlink()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint))
						})
					}
				})
			}
		})
		if skills.CanToggle(ag, sk) {
			initOn := st.State != skills.Off
			onSig := ui.NewSignal(initOn)
			ui.Switch(onSig, "").Label(m.SkillsEnableIn(agentTitle(ag.String()))).OnChange(func() {
				next := onSig.Peek()
				onSig.Set(initOn)
				a.planSkillToggle(m, o, sk, ag, next)
			})
		} else if link, ok := skills.LinkFor(o, sk, ag); ok {
			// 读不到的：打开就在这家读的目录里建一条链接
			onSig := ui.NewSignal(false)
			ui.Switch(onSig, "").Label(m.SkillsLinkLabel(agentTitle(ag.String()))).Tooltip(m.SkillsLinkTip(shortPath(filepath.Dir(link)))).OnChange(func() {
				onSig.Set(false)
				a.askLinkSkill(m, sk, ag, link)
				a.markDirty()
			})
		}
	})
}

// issueKinds 是体检里各类问题的顺序、标题和说明。
var issueKinds = []struct {
	kind         skills.IssueKind
	title, about func(locales.Messages) string
}{
	{skills.BrokenLink, locales.Messages.SkillsIssueBrokenLink, locales.Messages.SkillsIssueBrokenLinkNote},
	{skills.Duplicate, locales.Messages.SkillsIssueDuplicate, locales.Messages.SkillsIssueDuplicateNote},
	{skills.LockMissing, locales.Messages.SkillsIssueLockMissing, locales.Messages.SkillsIssueLockMissingNote},
	{skills.RedundantLink, locales.Messages.SkillsIssueRedundantLink, locales.Messages.SkillsIssueRedundantLinkNote},
}

// skillIssues 是体检结果，按类分组。
func (a *app) skillIssues() {
	m := L()
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Children(func() {
			for _, k := range issueKinds {
				var items []skills.Issue
				for _, is := range a.skills.cat.Issues {
					if is.Kind == k.kind {
						items = append(items, is)
					}
				}
				if len(items) == 0 {
					continue
				}
				ui.Column().Style(style.Padding(cardPad), style.Gap(8), style.NoShrink(true)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						cardTitle(k.title(m))
						ui.Text(fmt.Sprint(len(items))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
					})
					ui.Text(k.about(m)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
					if k.kind == skills.RedundantLink && len(items) > 1 {
						pressable(textButton(m.SkillsTrashAllLinks(len(items)))).OnClick(func() {
							a.askTrashLinks(m, items)
						})
					}
					ui.Column().Style(style.Gap(2)).Children(func() {
						for _, is := range items {
							a.issueRow(is)
						}
					})
				})
			}
		})
	})
}

func (a *app) issueRow(is skills.Issue) {
	m := L()
	ui.Column().Key(string(is.Kind)+is.Path+is.Other).Style(style.Padding(6, 0), style.Gap(2)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(is.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
			for _, ag := range is.Agents {
				agentTile(ag.String(), smallIcon())
			}
			ui.Spacer()
			switch is.Kind {
			case skills.BrokenLink, skills.RedundantLink:
				pressable(iconButtonSized(iconTrash, m.SkillsTrashLinkTip(), compactBox(), smallIcon())).OnClick(func() {
					a.askTrashLinks(m, []skills.Issue{is})
				})
			case skills.Duplicate:
				pressable(iconButtonSized(iconFolder, m.SkillsRevealInactive(), compactBox(), smallIcon()).Key("issue-reveal")).OnClick(func() {
					mygo.Shell.ShowItemInFolder(is.Path)
				})
				pressable(iconButtonSized(iconFolderLink, m.SkillsMergeTip(), compactBox(), smallIcon()).Key("issue-merge")).OnClick(func() {
					a.askMergeDuplicate(m, is)
					a.markDirty()
				})
			case skills.LockMissing:
				pressable(iconButtonSized(iconTrash, m.SkillsRemoveFromLock(), compactBox(), smallIcon()).Key("issue-rmlock")).OnClick(func() {
					if args, err := skills.RemoveArgs(is.Name, true); err != nil {
						a.err = errtext.Text(err)
						a.markDirty()
					} else {
						a.askSkillCommand(m, m.SkillsRemoveFromLockConfirm(is.Name), m.SkillsRemoveFromLockBody(), skills.ShellLine(args), a.skillsWorkspace(), false)
						if a.skillRun.open {
							a.skillRun.anyWS = true
						}
						a.markDirty()
					}
				})
			}
		})
		var line string
		switch is.Kind {
		case skills.BrokenLink:
			line = shortPath(is.Path) + " → " + shortPath(is.Other)
		case skills.Duplicate:
			line = m.SkillsShadowedDiff(shortPath(is.Path), shortPath(is.Other))
			if is.Same {
				line = m.SkillsShadowedSame(shortPath(is.Path), shortPath(is.Other))
			}
		case skills.LockMissing:
			line = m.SkillsMissingDir(shortPath(is.Other))
		case skills.RedundantLink:
			line = shortPath(is.Path) + " → " + shortPath(is.Other)
		}
		ui.Text(line).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.MaxLines(3))
	})
}

// --- 文件栏的「技能」页签

// pollSkillsPanel 在主线程调用：换了工作区就重扫，开着时定时重扫（项目里的技能常是 agent 刚写的）。
func (a *app) pollSkillsPanel(w *workspace) {
	p := &a.skillsTab
	var agyDir string
	var agyDirs []string
	if !a.remoteHost() {
		t := a.currentTerminal(w)
		if v := a.files[w.ID]; t == nil && v != nil && a.filesActive(w) {
			if i := slices.IndexFunc(w.Terminals, func(t terminalInfo) bool { return t.ID == v.prevTerm }); i >= 0 {
				t = &w.Terminals[i]
			}
		}
		if t != nil && t.Agent == "antigravity" {
			agyDir, agyDirs = t.AntigravityDir, t.AntigravityDirs
		}
	}
	if p.key != w.Path || p.agyDir != agyDir || !slices.Equal(p.agyDirs, agyDirs) {
		*p = skillsPanelView{key: w.Path, agyDir: agyDir, agyDirs: agyDirs}
	}
	if !p.poll.due(skillsRefresh) {
		return
	}
	key := w.Path
	if a.remoteHost() {
		r := a.request()
		if !r.current() || r.client == nil || r.client.Desktop == nil {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
			defer cancel()
			cat, ok := scanRemoteProjectSkills(ctx, r, key)
			r.update(func() {
				if p.key != key || !ok {
					p.poll.busy = false
					return
				}
				p.poll.done()
				p.cat, p.real = cat, key
			})
		}()
		return
	}
	go func() {
		cat := skills.Scan(skills.Options{Home: homeDir, Dir: key, AntigravityDir: agyDir, AntigravityDirs: agyDirs})
		real, err := filepath.EvalSymlinks(key)
		if err != nil {
			real = key
		}
		a.update(func() {
			if p.key != key || p.agyDir != agyDir || !slices.Equal(p.agyDirs, agyDirs) {
				return
			}
			p.poll.done()
			p.cat, p.real = cat, real
		})
	}()
}

func scanRemoteProjectSkills(ctx context.Context, r appRequest, wsPath string) (skills.Catalog, bool) {
	roots := []string{
		filepath.Join(wsPath, ".grok", "skills"),
		filepath.Join(wsPath, ".agents", "skills"),
		filepath.Join(wsPath, ".claude", "skills"),
		filepath.Join(wsPath, ".cursor", "skills"),
	}
	dirs, err := r.client.ReadDirectories(ctx, roots)
	if err != nil {
		return skills.Catalog{}, false
	}
	var found []skills.Skill
	seen := map[string]bool{}
	for _, d := range dirs {
		if d.Error != nil {
			continue
		}
		for _, e := range d.Entries {
			if !e.Dir || strings.HasPrefix(e.Name, ".") {
				continue
			}
			dir := filepath.Join(d.Path, e.Name)
			file := filepath.Join(dir, "SKILL.md")
			content, _, err := r.client.ReadFile(ctx, file)
			if err != nil || content.Text == "" {
				continue
			}
			meta := skills.ParseMeta(content.Text)
			name := meta.Name
			if name == "" {
				name = e.Name
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			found = append(found, skills.Skill{
				Name:        name,
				Description: meta.Description,
				Dir:         dir,
				File:        file,
				Scope:       skills.ScopeProject,
			})
		}
	}
	return skills.Catalog{Skills: found}, true
}

// skillsPanel 是文件栏的「技能」页签：当前工作区的项目级技能（工作区和它往上到仓库根的各级目录里的），点一个打开 SKILL.md。
func (a *app) skillsPanel(w *workspace) {
	c := ui.Current()
	t := currentTheme(c)
	m := L()
	a.pollSkillsPanel(w)
	p := &a.skillsTab
	var list []skills.Skill
	for _, sk := range p.cat.Skills {
		if sk.Scope == skills.ScopeProject {
			list = append(list, sk)
		}
	}
	slices.SortFunc(list, func(x, y skills.Skill) int { return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)) })
	if a.remoteHost() {
		ui.Text(m.SkillsRemoteHint(a.hostName(m))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45), style.Padding(8, 12, 4, 12))
	} else {
		ui.Row().Style(style.NoShrink(true), style.Padding(8, 12, 4, 12), style.Gap(8)).Children(func() {
			pressable(textButton(m.SkillsNewEllipsis())).OnClick(func() {
				a.skillNew = skillNewView{open: true, ws: w.ID}
				a.markDirty()
			})
			pressable(textButton(m.SkillsInstallEllipsis())).OnClick(func() {
				a.openSkillInstall(m, w, false)
			})
		})
	}
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(8, 8, 16, 8), style.Gap(2)).Children(func() {
			switch {
			case p.poll.at.IsZero():
				usageNote(m.CommonScanning())
			case len(list) == 0:
				usageNote(m.SkillsPanelEmpty())
			}
			for _, sk := range list {
				row := ui.Column().Key(sk.Dir).Style(style.Padding(8, 8), style.Gap(2), style.Radius(rControl)).Role(ui.RoleButton).Label(sk.Name)
				selectedBg(row, false)
				row.Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(sk.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1))
						if !a.remoteHost() {
							skillMarks(sk, func(ag skills.Agent, enable bool) {
								a.planSkillToggle(m, skills.Options{Home: homeDir, Dir: w.Path}, sk, ag, enable)
							})
						}
					})
					if sk.Description != "" {
						ui.Text(oneLine(sk.Description)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.35))
					}
					rel := sk.Dir
					if r, err := filepath.Rel(p.real, sk.Dir); err == nil && !strings.HasPrefix(r, "..") {
						rel = r
					}
					ui.Text(rel).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(colors(t).faint), style.SingleLine(true))
				})
				row.OnClick(func() {
					a.openFile(w, sk.File, 0, [2]int{})
					a.markDirty()
				})
			}
		})
	})
}

// --- 开关：先算好要改的文件和内容，弹框给用户看 diff，确认后写

// skillChangeView 是开关技能的确认框。
type skillChangeView struct {
	open bool
	ch   skills.Change
}

// planSkillToggle 算出改动并弹框确认；算不出来（配置认不出、不用改）时报在错误条上。
func (a *app) planSkillToggle(m locales.Messages, o skills.Options, sk skills.Skill, ag skills.Agent, enable bool) {
	ch, err := skills.PlanToggle(o, sk, ag, enable)
	if err != nil {
		a.err = m.SkillsToggleError(agentTitle(ag.String()), errtext.Text(err))
		a.markDirty()
		return
	}
	a.skillChange = skillChangeView{open: true, ch: ch}
	a.markDirty()
}

// applySkillChange 写入确认过的改动，写完重扫技能页和文件栏的技能页签。
func (a *app) applySkillChange(m locales.Messages, ch skills.Change) {
	go func() {
		err := ch.Apply()
		a.update(func() {
			if err != nil {
				a.err = m.SkillsChangeError(shortPath(ch.File), errtext.Text(err))
			}
			if a.skills.visible {
				a.scanSkills()
			}
			a.skillsTab.poll.at = time.Time{}
		})
	}()
}

// skillChangeDialog 是开关技能的确认框：改哪个文件、diff，确认才写。
func (a *app) skillChangeDialog() {
	v := &a.skillChange
	openSig := a.dialogOpenSig(&v.open)
	ui.Dialog(openSig, func(_ ui.Element) {
		a.reactive(func() {
			c := ui.Current()
			t := c.Theme()
			m := L()
			p := colors(t)
			ch := v.ch
			title := m.SkillsDisableTitle(agentTitle(ch.Agent.String()), ch.Skill)
			if ch.Enable {
				title = m.SkillsEnableTitle(agentTitle(ch.Agent.String()), ch.Skill)
			}
			ui.Column().Style(style.Width(520), style.Gap(12)).Children(func() {
				titleText(title, fsTitle)
				ui.Column().Style(style.Gap(4)).Children(func() {
					what := m.SkillsWillModify()
					if ch.Before == "" {
						what = m.SkillsWillCreate()
					}
					ui.Text(what).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
					ui.Text(shortPath(ch.File)).Style(style.FontSize(fsSmall), style.Font(monoFont)).Selectable()
				})
				ui.ScrollView().Style(style.MaxHeight(sz(260))).Children(func() {
					ui.Column().Style(style.Padding(8, 0), style.Radius(rCard), style.Background(p.code)).Children(func() {
						for _, l := range skills.Diff(ch.Before, ch.After, 3) {
							row := ui.Row().Style(style.Padding(0, 12))
							fg := style.Palette.Text
							text := string(l.Kind) + " " + l.Text
							switch l.Kind {
							case '+':
								row.Style(style.Background(soft(t, p.sage)))
							case '-':
								row.Style(style.Background(soft(t, t.Danger)))
							case 0:
								fg, text = style.Palette.TextMuted, "⋯"
							default:
								fg = style.Palette.TextMuted
							}
							row.Children(func() {
								ui.Text(text).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(fg), style.LineHeight(1.5))
							})
						}
					})
				})
				ui.Text(m.SkillsReopenNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
					pressable(textButton(m.CommonCancel())).OnClick(func() {
						v.open = false
						a.markDirty()
					})
					pressable(accentButton(m.SkillsConfirmChange())).OnClick(func() {
						v.open = false
						a.markDirty()
						a.applySkillChange(m, ch)
					})
				})
			})
		})
	})
}

// --- 装、删、更新：拼好 npx skills 的命令，确认后在工作区里开一个终端跑，输出和它的提问都看得见

// skillsWorkspace 是技能页跑命令、打开文件用的工作区：优先上次看的那个，目录已丢失时退到第一个可用的工作区。
func (a *app) skillsWorkspace() *workspace {
	if w := a.workspace(a.lastWS); a.skillsWorkspaceUsable(w) {
		return w
	}
	for i := range a.workspaces {
		if a.skillsWorkspaceUsable(&a.workspaces[i]) {
			return &a.workspaces[i]
		}
	}
	return nil
}

func (a *app) skillsWorkspaceUsable(w *workspace) bool {
	if w == nil || w.Missing {
		return false
	}
	// 真实本机窗口现查一次磁盘，避免目录刚被删、还没轮询标成 Missing 时仍拿它起终端。
	if (a.c != nil || a.host != nil) && !a.remoteHost() && w.Path != "" {
		info, err := os.Stat(w.Path)
		return err == nil && info.IsDir()
	}
	return true
}

// askSkillRemove 确认后用 npx skills 删掉它装的技能，连同各家的链接。
func (a *app) askSkillRemove(m locales.Messages, sk skills.Skill, w *workspace, global bool) {
	var list []string
	for _, p := range sk.Paths {
		list = append(list, shortPath(p))
	}
	args, err := skills.RemoveArgs(sk.Name, global)
	if err != nil {
		a.err = errtext.Text(err)
		return
	}
	a.askSkillCommand(m, m.SkillsDeleteConfirm(sk.Name), m.SkillsDeleteBody(strings.Join(list, "\n")), skills.ShellLine(args), w, false)
	if a.skillRun.open {
		a.skillRun.anyWS = global
	}
}

// askTrashSkill 确认后把指向技能的链接和技能目录移到废纸篓（先移链接：中途失败也不留下断链）。
func (a *app) askTrashSkill(m locales.Messages, sk skills.Skill) {
	var paths []string
	for _, p := range sk.Paths {
		if p != sk.Dir {
			paths = append(paths, p)
		}
	}
	paths = append(paths, sk.Dir)
	var list []string
	for _, p := range paths {
		list = append(list, shortPath(p))
	}
	a.confirm(m.SkillsTrashConfirm(sk.Name), m.SkillsTrashBody(strings.Join(list, "\n")), m.CommonMoveToTrash(), func() {
		a.trashPaths(m, paths)
	})
}

// askTrashLinks 确认后把体检找到的断链、多余的链接移到废纸篓（只是链接，它指向的目录不动）。
func (a *app) askTrashLinks(m locales.Messages, items []skills.Issue) {
	var paths, list []string
	for _, is := range items {
		paths = append(paths, is.Path)
		if len(list) < 8 {
			list = append(list, shortPath(is.Path))
		}
	}
	if len(items) > len(list) {
		list = append(list, m.SkillsMoreLinks(len(items)))
	}
	title := m.SkillsTrashLinkConfirm()
	if len(items) > 1 {
		title = m.SkillsTrashLinksConfirm(len(items))
	}
	a.confirm(title, m.SkillsTrashLinksBody(strings.Join(list, "\n")), m.CommonMoveToTrash(), func() {
		a.trashPaths(m, paths)
	})
}

// askMergeDuplicate 确认后把没生效的那份移到废纸篓，原处换成指向生效那份的链接：
// 原来读它的那几家（如 Claude 只读自己的目录）照样读得到，读两份的不再冲突。
func (a *app) askMergeDuplicate(m locales.Messages, is skills.Issue) {
	body := m.SkillsMergeSameBody(shortPath(is.Path), shortPath(is.Other))
	if !is.Same {
		body = m.SkillsMergeDiffBody(shortPath(is.Path), shortPath(is.Other))
	}
	a.confirm(m.SkillsMergeConfirm(is.Name), body, m.SkillsMergeButton(), func() {
		err := mergeDuplicate(is.Path, is.Other)
		a.update(func() {
			if err != nil {
				a.err = m.SkillsMergeError(is.Name, errtext.Text(err))
			}
			if a.skills.visible {
				a.scanSkills()
			}
			a.skillsTab.poll.at = time.Time{}
		})
	})
}

// mergeDuplicate 把 path 移到废纸篓，在原处建指向 winner 真实目录的相对链接（和 npx skills 建的链接一样）。
func mergeDuplicate(path, winner string) error {
	if _, err := filepath.EvalSymlinks(winner); err != nil {
		return err
	}
	if err := mygo.Shell.TrashItem(path); err != nil {
		return err
	}
	return skills.MakeLink(path, winner)
}

// askLinkSkill 确认后在 ag 读的目录里建一条指向 sk 的链接，让读不到它的这家读到。
func (a *app) askLinkSkill(m locales.Messages, sk skills.Skill, ag skills.Agent, link string) {
	name := agentTitle(ag.String())
	body := m.SkillsLinkBody(name, shortPath(link), shortPath(sk.Dir))
	a.confirm(m.SkillsLinkConfirm(name, sk.Name), body, m.SkillsLinkButton(), func() {
		err := skills.MakeLink(link, sk.Dir)
		a.update(func() {
			if err != nil {
				a.err = m.SkillsLinkError(errtext.Text(err))
			}
			if a.skills.visible {
				a.scanSkills()
			}
			a.skillsTab.poll.at = time.Time{}
		})
	})
}

func (a *app) trashPaths(m locales.Messages, paths []string) {
	for _, p := range paths {
		if err := mygo.Shell.TrashItem(p); err != nil {
			a.update(func() { a.err = m.TrashMoveError(errtext.Text(err)) })
			break
		}
	}
	a.update(func() {
		if a.skills.visible {
			a.scanSkills()
		}
		a.skillsTab.poll.at = time.Time{}
	})
}

// skillInstallView 是安装对话框：填好来源先列出里面的技能（npx skills add --list）再勾选，列不出来时退回手填名字。
type skillInstallView struct {
	open   bool
	ws     string
	global bool
	source string
	names  string // 列不出来时手填的名字
	claude bool

	listing   bool
	listReq   int
	listSrc   string // 列出下面这些时的来源，来源改了就作废
	listed    []skills.Listed
	picked    []bool
	installed []bool
	listErr   string
	noNPX     bool // 读不了是因为没装 Node.js：提示去装，手填名字也装不了
}

func (a *app) openSkillInstall(m locales.Messages, w *workspace, global bool) {
	if w == nil {
		a.err = m.SkillsNeedProject()
		a.markDirty()
		return
	}
	// listReq 接着数：上一次没读完的结果回来时对不上号
	a.skillInstall = skillInstallView{open: true, ws: w.ID, global: global, claude: true, listReq: a.skillInstall.listReq}
	a.markDirty()
}

func (v *skillInstallView) current() bool {
	return v.listSrc != "" && v.listSrc == strings.TrimSpace(v.source)
}
func (v *skillInstallView) listedNow() bool { return v.current() && v.listed != nil }
func (v *skillInstallView) failedNow() bool { return v.current() && v.listErr != "" }

func (v *skillInstallView) install() skills.Install {
	in := skills.Install{Source: v.source, Claude: v.claude, Global: v.global}
	if !v.listedNow() {
		in.Skills = strings.Fields(v.names)
	} else if slices.Contains(v.picked, false) {
		for i, l := range v.listed {
			if v.picked[i] {
				in.Skills = append(in.Skills, l.Name)
			}
		}
	}
	return in
}

// listInstallSource 在后台列出来源里的技能，并看哪些已经装在要装去的 .agents/skills 里。
func (a *app) listInstallSource(w *workspace) {
	v := &a.skillInstall
	src := strings.TrimSpace(v.source)
	v.listReq++
	req := v.listReq
	v.listing, v.listSrc, v.listed, v.picked, v.installed, v.listErr, v.noNPX = true, src, nil, nil, nil, "", false
	a.markDirty()
	root := w.Path
	if v.global {
		root = homeDir
	}
	go func() {
		list, err := skills.ListSource(context.Background(), agent.ShellCommand, w.Path, src)
		installed := make([]bool, len(list))
		for i, l := range list {
			_, serr := os.Stat(filepath.Join(root, ".agents", "skills", l.Name))
			installed[i] = serr == nil
		}
		a.update(func() {
			if v.listReq != req {
				return
			}
			v.listing = false
			if err != nil {
				v.listErr, v.noNPX = errtext.Text(err), errors.Is(err, skills.ErrNoNPX)
				return
			}
			v.listed, v.installed = list, installed
			v.picked = make([]bool, len(list))
			for i := range v.picked {
				v.picked[i] = true
			}
		})
	}()
}

// skillInstallDialog 收来源、要装的技能和给不给 Claude 用，下面实时显示要跑的命令。
func (a *app) skillInstallDialog() {
	v := &a.skillInstall
	openSig := a.dialogOpenSig(&v.open)
	ui.Dialog(openSig, func(_ ui.Element) {
		c := ui.Current()
		m := L()
		w := a.workspace(v.ws)
		canList := func() bool {
			return strings.TrimSpace(v.source) != "" && !v.listing && w != nil && v.install().Check() == nil
		}
		isReady := func() bool {
			ready := (v.listedNow() && slices.Contains(v.picked, true)) || (v.failedNow() && !v.noNPX)
			if err := v.install().Check(); ready && err != nil {
				return false
			}
			return ready
		}
		runList := func() {
			if canList() {
				a.listInstallSource(w)
			}
		}
		runInstall := func() {
			if isReady() && w != nil {
				v.open = false
				a.askSkillCommand(m, m.SkillsInstallTitle(), "", skills.ShellLine(v.install().Args()), w, false)
				a.skillRun.anyWS = v.global
				a.startSkillRun(m)
			}
		}
		runInstallNode := func() {
			if brew := skills.FindBrew(); brew != "" && w != nil {
				// 两个对话框不叠着：装好后再点「安装…」
				v.open = false
				a.askSkillCommand(m, m.SkillsInstallNode(), m.SkillsInstallNodeBody(), installNodeLine(brew), w, false)
				a.skillRun.anyWS = true
				a.startSkillRun(m)
			} else {
				c.OpenURL("https://nodejs.org/")
			}
		}
		ui.Column().Style(style.Width(480), style.Gap(12)).Children(func() {
			title := m.SkillsInstallTitle()
			where := m.SkillsInstallGlobalNote()
			if !v.global && w != nil {
				title = m.SkillsInstallProjectTitle()
				where = m.SkillsInstallProjectNote(a.workspaceTitle(m, w))
			}
			titleText(title, fsTitle)
			ui.Text(where).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			srcIn := fieldInput(&v.source, m.SkillsSourcePlaceholder())
			srcIn.Key("skill-install-source").AutoFocus()
			srcIn.OnChange(a.markDirty)
			srcIn.OnSubmit(func() {
				if v.listedNow() || (v.failedNow() && !v.noNPX) {
					runInstall()
				} else {
					runList()
				}
			})
			a.reactive(func() {
				switch {
				case v.listing:
					ui.Text(m.SkillsListing()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				case v.listedNow():
					a.skillInstallPicker()
				case v.failedNow() && v.noNPX:
					text := m.SkillsNoNPXDownload()
					if skills.FindBrew() != "" {
						text = m.SkillsNoNPXBrew()
					}
					ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.LineHeight(1.45))
				case v.failedNow():
					ui.Text(m.SkillsListError(v.listErr)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.LineHeight(1.45)).Selectable()
				default:
					ui.Text(m.SkillsSourceHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				}
			})
			ui.Show(func() bool {
				a.sigs.track()
				return !v.listing && !v.listedNow() && v.failedNow() && !v.noNPX
			}, func() {
				namesIn := fieldInput(&v.names, m.SkillsNamesPlaceholder())
				namesIn.Key("skill-install-names")
				namesIn.OnChange(a.markDirty)
				namesIn.OnSubmit(runInstall)
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Switch(ptrSignal(&v.claude, a.markDirty), "").Label(m.SkillsAlsoClaude())
				ui.Text(m.SkillsAlsoClaude()).Style(style.FontSize(fsBody))
			})
			ui.Text(m.SkillsClaudeNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			a.reactive(func() {
				t := ui.Current().Theme()
				// 列出来了按勾选装；列不出来也能照手填的名字装，npx 在终端里会报出具体原因
				ready := (v.listedNow() && slices.Contains(v.picked, true)) || (v.failedNow() && !v.noNPX)
				if err := v.install().Check(); ready && err != nil {
					ready = false
					ui.Text(errtext.Text(err)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				}
				if ready {
					ui.Text(skills.ShellLine(v.install().Args())).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.Padding(8, 12), style.Radius(rCard), style.Background(colors(t).code)).Selectable()
				}
				ui.Text(m.SkillsScriptWarning()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
					pressable(textButton(m.CommonCancel())).OnClick(func() {
						v.open = false
						a.markDirty()
					})
					if v.failedNow() {
						pressable(textButton(m.SkillsReload())).OnClick(runList)
					}
					// 主按钮做的事（action）和文字分开定：按文字判断，换了语言就认不出了
					const (
						doInstall = iota
						doList
						doInstallNode
					)
					label, action := m.SkillsInstall(), doInstall
					enabled := ready
					switch {
					case v.failedNow() && v.noNPX:
						label, action, enabled = m.SkillsOpenNodejs(), doInstallNode, true
						if skills.FindBrew() != "" {
							label = m.SkillsInstallNode()
						}
					case !v.listedNow() && !v.failedNow():
						label, action, enabled = m.SkillsList(), doList, canList()
					}
					run := ui.Box().Style(style.NoShrink(true))
					if !enabled {
						run.Disabled(true).Style(ui.LiveOpacity(0.5))
					}
					run.Children(func() {
						pressable(accentButton(label)).OnClick(func() {
							switch action {
							case doList:
								runList()
							case doInstallNode:
								runInstallNode()
							default:
								runInstall()
							}
						})
					})
				})
			})
		})
	})
}

// skillInstallPicker 是来源里的技能：只有一个时直接列出，多个时逐个勾选，默认全选，按来源给的组分开。
func (a *app) skillInstallPicker() {
	c := ui.Current()
	t := c.Theme()
	v := &a.skillInstall
	item := func(i int, l skills.Listed, check bool) {
		ui.Column().Key("skill:" + l.Name).Style(style.Gap(2)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				if check {
					ui.Checkbox(ptrSignal(&v.picked[i], a.markDirty), l.Name)
				} else {
					ui.Text(l.Name).Style(style.FontSize(fsBody), style.Font(monoFont))
				}
				if v.installed[i] {
					ui.Text(L().SkillsInstalled()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint))
				}
			})
			if l.Description != "" {
				d := ui.Text(l.Description).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45), style.MaxLines(2))
				if check {
					// 和勾选框的文字对齐：mygo 的勾选框是 Space(4) 的框加 Space(2) 的间距
					d.Style(style.Padding(0, 0, 0, t.Space(6)))
				}
			}
		})
	}
	if len(v.listed) == 1 {
		ui.Column().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(colors(t).fill)).Children(func() {
			item(0, v.listed[0], false)
		})
		return
	}
	ui.ScrollView().Style(style.MaxHeight(280)).Children(func() {
		ui.Column().Style(style.Gap(12)).Children(func() {
			ui.CheckboxGroup(L().SkillsPickAll(len(v.listed)), func() {
				group := ""
				for i, l := range v.listed {
					if l.Group != group {
						group = l.Group
						ui.Text(group).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint), style.Padding(6, 0, 0, 0))
					}
					item(i, l, true)
				}
			})
		})
	})
}

// --- 新建项目技能

// skillNewView 是新建项目技能的对话框。
type skillNewView struct {
	open bool
	ws   string
	name string
}

// skillNameRe 是技能名的写法（各家一致）：小写字母、数字和连字符，首尾是字母或数字。
var skillNameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)

// createProjectSkill 在工作区的 .agents/skills 里建技能（Codex、Grok、Cursor 读这里），
// 再在 .claude/skills 里建一条相对链接给 Claude（和 npx skills 的做法一样），返回 SKILL.md 的路径。
// SKILL.md 的模板按界面语言 m 写。
func createProjectSkill(m locales.Messages, root, name string) (string, error) {
	dir := filepath.Join(root, ".agents", "skills", name)
	file := filepath.Join(dir, "SKILL.md")
	if _, err := os.Lstat(dir); err == nil {
		return "", existsError(dir)
	}
	link := filepath.Join(root, ".claude", "skills", name)
	if _, err := os.Lstat(link); err == nil {
		return "", existsError(link)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	body := "---\nname: " + name + "\ndescription: " + m.SkillsNewTemplateDescription() + "\n---\n\n# " + name + "\n\n" + m.SkillsNewTemplateSteps() + "\n\n1. \n"
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return "", err
	}
	if err := os.Symlink(filepath.Join("..", "..", ".agents", "skills", name), link); err != nil {
		return "", err
	}
	return file, nil
}

// existsError 是新建技能时目录或链接已经有了：界面按语言写这句，不经 errtext。
type existsError string

func (e existsError) Error() string { return shortPath(string(e)) + " already exists" }

func (a *app) skillNewDialog() {
	v := &a.skillNew
	openSig := a.dialogOpenSig(&v.open)
	ui.Dialog(openSig, func(_ ui.Element) {
		m := L()
		w := a.workspace(v.ws)
		submit := func() {
			name := strings.TrimSpace(v.name)
			if !skillNameRe.MatchString(name) || w == nil {
				return
			}
			file, err := createProjectSkill(m, w.Path, name)
			if err != nil {
				reason := errtext.Text(err)
				var ex existsError
				if errors.As(err, &ex) {
					reason = m.SkillsNewExists(shortPath(string(ex)))
				}
				a.err = m.SkillsNewError(reason)
				a.markDirty()
				return
			}
			v.open = false
			a.skillsTab.poll.at = time.Time{}
			a.openFile(w, file, 0, [2]int{})
			a.markDirty()
		}
		ui.Column().Style(style.Width(420), style.Gap(12)).Children(func() {
			titleText(m.SkillsNewTitle(), fsTitle)
			if w != nil {
				ui.Text(m.SkillsNewNote(a.workspaceTitle(m, w))).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			}
			in := fieldInput(&v.name, m.SkillsNewPlaceholder())
			in.Key("skill-new-name").AutoFocus()
			in.OnChange(a.markDirty)
			in.OnSubmit(submit)
			a.reactive(func() {
				name := strings.TrimSpace(v.name)
				valid := skillNameRe.MatchString(name)
				if name != "" && !valid {
					ui.Text(m.SkillsNewNameRule()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				}
				ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
					pressable(textButton(m.CommonCancel())).OnClick(func() {
						v.open = false
						a.markDirty()
					})
					create := ui.Box().Style(style.NoShrink(true))
					if !valid {
						create.Disabled(true).Style(ui.LiveOpacity(0.5))
					}
					create.Children(func() {
						pressable(accentButton(m.CommonNew())).OnClick(submit)
					})
				})
			})
		})
	})
}

// --- 跨会话的用量

// skillTriggerText 是技能怎么被调起来：SKILL.md 头部的 disable-model-invocation、user-invocable。
func skillTriggerText(l locales.Messages, m skills.Meta) (text, tip string) {
	switch {
	case m.ModelOff:
		return l.SkillsTriggerManual(), l.SkillsTriggerManualTip()
	case m.UserHidden:
		return l.SkillsTriggerAutoOnly(), l.SkillsTriggerAutoOnlyTip()
	}
	return l.SkillsTriggerAuto(), l.SkillsTriggerAutoTip()
}

// skillTrigger 是触发方式的小标签：手动的用强调色，和默认的自动区分开。
func skillTrigger(m skills.Meta) {
	c := ui.Current()
	t := currentTheme(c)
	text, tip := skillTriggerText(L(), m)
	color := style.Palette.TextMuted
	if m.ModelOff {
		color = colors(t).honey
	}
	ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(color)).Tooltip(tip)
}

// skillUseCard 是详情里的用量：次数、会话数、最后一次，和各家各用了几次。
func skillUseCard(st *history.SkillStat) {
	m := L()
	ui.Column().Style(style.Padding(cardPad), style.Gap(8), style.NoShrink(true)).Children(func() {
		cardTitle(m.SkillsUsageTitle())
		if st == nil || st.Count == 0 {
			ui.Text(m.SkillsNeverUsedNote()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
			return
		}
		metaRow(meta(m.SkillsUsedTimes(st.Count)), meta(m.SkillsSessions(st.Sessions)),
			meta(m.SkillsLastUsed(m.AppDateTime(st.Last.Local()))))
		ui.Row().Style(style.Gap(12), style.Wrap(true)).Children(func() {
			for _, ag := range skills.Agents {
				n := st.ByAgent[ag.String()]
				if n == 0 {
					continue
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					agentIcon(ag.String(), smallIcon())
					ui.Text(fmt.Sprint(n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
				}).Tooltip(m.SkillsAgentUsedTimes(agentTitle(ag.String()), n))
			}
		})
	})
}
