package app

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/history"
	"posse/locales"
)

// usageView 是右侧"技能与工具"面板的状态：当前终端的会话用到了哪些技能、MCP 工具、命令行程序和网址。
// 会话文件在窗口进程里增量解析。
type usageView struct {
	source  terminalUsageSource
	version uint64
	scanner *history.UsageScanner
	data    history.Usage
	found   bool // 找到了会话文件
	err     string
	poll    panelPoll
}

type terminalUsageSource struct{ terminal, agent, session, transcript string }

func usageSource(t *terminalInfo) terminalUsageSource {
	s := terminalUsageSource{terminal: t.ID, agent: t.Agent}
	if t.AgentState != nil {
		s.session, s.transcript = t.AgentState.SessionID, t.AgentState.TranscriptPath
	}
	return s
}

// usageRefresh 是面板开着时多久增量读一次会话文件。
const usageRefresh = 3 * time.Second

// usageSupported 报告能不能统计这个 agent 的会话。
func usageSupported(agent string) bool {
	return agent == "claude" || agent == "codex" || agent == "grok" || agent == "antigravity"
}

// pollUsage 在主线程调用：换了终端就重来，到点了就在后台读会话文件的新内容。
func (a *app) pollUsage(cur *terminalInfo) {
	u := &a.usage
	source := usageSource(cur)
	if u.source != source {
		*u = usageView{source: source, version: u.version + 1}
	}
	if !usageSupported(cur.Agent) || !u.poll.due(usageRefresh) {
		return
	}
	version, scanner := u.version, u.scanner
	go func() {
		var data history.Usage
		var found bool
		var err error
		// 会话文件要等 agent 写下第一条记录才出现，找不到就下次再找
		if scanner == nil {
			if path := history.TranscriptPath(source.agent, source.session, source.transcript); path != "" {
				scanner = history.NewUsageScanner(source.agent, path)
			}
		}
		if scanner != nil {
			found = true
			data, err = scanner.Scan()
		}
		a.win.Update(func() {
			u := &a.usage
			if u.version != version {
				return
			}
			u.poll.done()
			u.scanner, u.found = scanner, found
			u.err = ""
			if err != nil {
				u.err = errtext.Text(err)
			} else {
				u.data = data
			}
		})
	}()
}

// usagePanel 是终端右侧的面板。
func (a *app) usagePanel(cur *terminalInfo) ui.Element {
	a.pollUsage(cur)
	u := &a.usage
	m := L()
	return a.rightPanel(m.UsageToolsTitle(), func() {
		ui.ScrollView().Style(style.Grow(1)).Children(func() {
			ui.Column().Style(style.Padding(0, 12, 16, 12), style.Gap(12)).Children(func() {
				switch {
				case cur.Agent == "":
					usageNote(m.UsageToolsPlainTerminal())
				case !usageSupported(cur.Agent):
					usageNote(m.UsageToolsUnsupported(agentTitle(cur.Agent)))
				case u.err != "":
					usageNote(m.UsageToolsReadError(u.err))
				case !u.found && u.poll.at.IsZero():
					usageNote(m.CommonLoading())
				case !u.found:
					usageNote(m.UsageToolsNoFile())
				case len(u.data.Skills) == 0 && len(u.data.MCP) == 0 && len(u.data.CLI) == 0 && len(u.data.Web) == 0 && u.data.Searches == 0:
					usageNote(m.UsageToolsNone())
				default:
					a.usageFilter()
					mode := a.usageMode()
					switch {
					case mode == usageSkills && len(u.data.Skills) == 0 && len(u.data.MCP) == 0:
						usageNote(m.UsageToolsNoSkills())
						return
					case mode == usageWeb && len(u.data.Web) == 0 && u.data.Searches == 0:
						usageNote(m.UsageToolsNoWeb())
						return
					}
					a.usageSummary(u.data, mode)
					a.usageTimeline(cur, u.data.Events, mode)
				}
			})
		})
	})
}

// usageMode 是面板的筛选：全部、只看技能和 MCP、只看网址。
type usageMode int

const (
	usageAll usageMode = iota
	usageSkills
	usageWeb
)

// usageMode 读 ui.json 里的筛选：usageSkillsOnly、usageWebOnly 最多一个为真。
func (a *app) usageMode() usageMode {
	switch {
	case a.state.UsageSkillsOnly:
		return usageSkills
	case a.state.UsageWebOnly:
		return usageWeb
	}
	return usageAll
}

// usageFilter 是面板顶上的筛选：全部、只看技能和 MCP（命令行程序常是几十个 git、adb，把技能挤得看不见）、
// 只看网址。记在 ui.json 的 usageSkillsOnly、usageWebOnly，所有会话共用。
func (a *app) usageFilter() {
	sel := int(a.usageMode())
	m := L()
	ui.Row().Style(style.Padding(0, 4)).Children(func() {
		if segmented(&sel, m.UsageToolsFilter(), m.CommonAll(), m.UsageToolsSkillsMCP(), m.UsageToolsWeb()) {
			a.state.UsageSkillsOnly, a.state.UsageWebOnly = sel == int(usageSkills), sel == int(usageWeb)
			a.saveState()
		}
	})
}

func usageNote(text string) {
	ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5), style.Padding(0, 4))
}

// copyName 把技能、MCP 服务或工具的名字复制到剪贴板：常要拿去搜配置、写进提示里。
func (a *app) copyName(name string) {
	c := ui.Current()
	c.WriteClipboard(name)
	a.notify(L().UsageToolsCopied(name), "", nil)
}

// cliSources 是命令行程序分组的顺序和名字。
var cliSources = []struct {
	source string
	label  func(locales.Messages) string
}{
	{history.SourceHomebrew, func(locales.Messages) string { return "Homebrew" }},
	{history.SourceOther, locales.Messages.UsageToolsCLIOther},
	{history.SourceSystem, locales.Messages.UsageToolsCLISystem},
}

func cliSourceLabel(m locales.Messages, source string) string {
	for _, s := range cliSources {
		if s.source == source {
			return s.label(m)
		}
	}
	return ""
}

// usageSummary 是面板顶上的汇总：每个技能、每个 MCP 服务一个小标签，带次数；命令行程序按来源分组，
// 网址按域名一组（各自按筛选列）。点标签复制名字。
func (a *app) usageSummary(u history.Usage, mode usageMode) {
	c := ui.Current()
	if mode != usageWeb && (len(u.Skills) > 0 || len(u.MCP) > 0) {
		ui.Row().Style(style.Wrap(true), style.Gap(6), style.Padding(0, 4)).Children(func() {
			for _, sk := range u.Skills {
				a.usageChip("skill-"+sk.Name, iconSkill, colors(c.Theme()).honey, sk.Name, sk.Count)
			}
			for _, m := range u.MCP {
				a.usageChip("mcp-"+m.Server, iconExtensions, mcpColor(), m.Server, m.Count)
			}
		})
	}
	if mode == usageSkills {
		return
	}
	if mode == usageAll {
		a.usageCLI(u)
	}
	if len(u.Web) > 0 || u.Searches > 0 {
		ui.Column().Style(style.Gap(6), style.Padding(0, 4)).Children(func() {
			ui.Row().Style(style.Gap(6)).Children(func() {
				ui.Text(L().UsageToolsWeb()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				if u.Searches > 0 {
					ui.Text(L().UsageToolsSearches(u.Searches)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
				}
			})
			ui.Row().Style(style.Wrap(true), style.Gap(6)).Children(func() {
				for _, it := range u.Web {
					a.usageChip("web-"+it.Host, iconGlobe, webColor(), it.Host, it.Count)
				}
			})
		})
	}
}

// usageCLI 是命令行程序的汇总，按来源分组。
func (a *app) usageCLI(u history.Usage) {
	// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	for _, g := range cliSources {
		var items []history.CLIUsage
		for _, it := range u.CLI {
			if it.Source == g.source {
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			continue
		}
		ui.Column().Style(style.Gap(6), style.Padding(0, 4)).Children(func() {
			ui.Text(g.label(L())).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
			ui.Row().Style(style.Wrap(true), style.Gap(6)).Children(func() {
				for _, it := range items {
					a.usageChip("cli-"+it.Name, iconTerminal, cliColor(), it.Name, it.Count)
				}
			})
		})
	}
}

func (a *app) usageChip(key string, icon *ui.SVG, color style.Color, name string, n int) {
	c := ui.Current()
	t := c.Theme()
	b := ui.Row().Key(key).Style(style.Height(sz(22)), style.Padding(0, 8, 0, 6), style.Gap(4), style.Radius(full(sz(22))), style.Align(style.Center)).
		Role(ui.RoleButton).Label(L().UsageToolsCopyLabel(name))
	bg := colors(t).fill
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		bg = colors(t).wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Icon(icon).Style(style.FontSize(fsSmall), style.TextColor(color), style.NoShrink(true))
		ui.Text(name).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.MaxWidth(150))
		ui.Textf("×%d", n).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
	})
	b.OnClick(func() {
		a.copyName(name)
	})
}

func mcpColor() style.Color { c := ui.Current(); return colors(c.Theme()).sky }

// cliColor 是命令行程序的颜色：数据色里的绿。
func cliColor() style.Color { c := ui.Current(); return dataColor(c.Theme(), 2) }

// webColor 是网址的颜色：数据色里的紫。
func webColor() style.Color { c := ui.Current(); return dataColor(c.Theme(), 3) }

// webSite 把网址拆成显示用的域名（去掉 www.）和其余部分。
func webSite(raw string) (host, rest string) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw, ""
	}
	host = strings.TrimPrefix(u.Hostname(), "www.")
	rest = u.EscapedPath()
	if u.RawQuery != "" {
		rest += "?" + u.RawQuery
	}
	if rest == "/" {
		rest = ""
	}
	return host, rest
}

// webVia 是网址的来源说明：用户发的写"你发的"，其余是工具名或程序名。
func webVia(m locales.Messages, via string) string {
	if via == history.ViaUser {
		return m.UsageToolsViaUser()
	}
	return via
}

// usageStep 是时间线上的一项：连着几次调用同一个工具（或同一个技能）合成一项。
type usageStep struct {
	ev    history.UsageEvent
	first time.Time // 这几次里最早的
	n     int
}

// usageSteps 把逐次记录合并成时间线，新的在前；按筛选跳过别的类别。
func usageSteps(events []history.UsageEvent, mode usageMode) []usageStep {
	var steps []usageStep
	for _, e := range events {
		web := e.URL != "" || e.Query != ""
		if mode == usageSkills && (e.CLI != "" || web) || mode == usageWeb && !web {
			continue
		}
		if k := len(steps) - 1; k >= 0 && steps[k].ev.Skill == e.Skill && steps[k].ev.Server == e.Server && steps[k].ev.Tool == e.Tool && steps[k].ev.CLI == e.CLI &&
			steps[k].ev.URL == e.URL && steps[k].ev.Query == e.Query && steps[k].ev.Via == e.Via && steps[k].ev.Failed == e.Failed {
			steps[k].ev.At, steps[k].ev.Command = e.At, e.Command
			steps[k].n++
			continue
		}
		steps = append(steps, usageStep{ev: e, first: e.At, n: 1})
	}
	slices.Reverse(steps)
	return steps
}

// usageTimeline 画时间线：左边一条竖线串起圆点，技能是琥珀色、MCP 是蓝色、命令行程序是绿色、网址是紫色；
// 右边是名字、所属服务（命令行程序是来源，网址是来源和路径）和时间。点名字复制，悬停马上出提示（命令行程序是最近一次的完整命令，其余是完整名字）；
// 用户发的网址整条显示；网址复制完整网址，悬停看完整网址，⌘ 点击在网页标签里打开、⇧⌘ 点击用浏览器打开（设置里互换了就反过来）。
func (a *app) usageTimeline(cur *terminalInfo, events []history.UsageEvent, mode usageMode) {
	c := ui.Current()
	t := c.Theme()
	m := L()
	p := colors(t)
	steps := usageSteps(events, mode)
	if len(steps) == 0 {
		return
	}
	ui.Column().Style(style.Gap(0), style.Padding(6, 4, 0, 4)).Children(func() {
		ui.Text(m.UsageToolsTimeline()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Padding(0, 0, 8, 0))
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for i, st := range steps {
			color, kind, name := mcpColor(), st.ev.Server, st.ev.Tool
			if st.ev.Failed {
				kind += " · " + m.CommonFailed() // 出错或被拒的 MCP 调用，没算进次数
			}
			copied, tip := "", st.ev.Command
			switch {
			case st.ev.Skill != "":
				color, kind, name = p.honey, m.UsageToolsSkill(), st.ev.Skill
			case st.ev.CLI != "":
				color, kind, name = cliColor(), cliSourceLabel(m, st.ev.Source), st.ev.CLI
			case st.ev.URL != "":
				host, rest := webSite(st.ev.URL)
				color, kind, name, copied = webColor(), webVia(m, st.ev.Via), host, st.ev.URL
				if st.ev.Via == history.ViaUser {
					name = st.ev.URL
				} else if rest != "" {
					kind += " · " + rest
				}
				tip = m.UsageToolsURLTip(st.ev.URL)
				if a.state.LinkSwapSystem {
					tip = m.UsageToolsURLTipSwapped(st.ev.URL)
				}
			case st.ev.Query != "":
				color, kind, name = webColor(), m.UsageToolsSearchVia(webVia(m, st.ev.Via)), st.ev.Query
			}
			if copied == "" {
				copied = name
			}
			if tip == "" {
				tip = name // 名字一行放不下会截断
			}
			last := i == len(steps)-1
			ui.Row().Key(fmt.Sprint("step-", i)).Style(style.Gap(8), style.Align(style.Stretch)).Children(func() {
				// 圆点和连到下一项的线
				rail := ui.Box().Style(style.Width(12), style.NoShrink(true))
				line := p.line
				rail.Draw(func(pt *ui.Painter, r ui.Rect) {
					cx := r.X + r.W/2
					if !last {
						pt.Fill(ui.Rect{X: cx - 0.75, Y: r.Y + 14, W: 1.5, H: r.H - 14}, line, 0)
					}
					pt.Fill(ui.Rect{X: cx - 4, Y: r.Y + 5, W: 8, H: 8}, color, 4)
				})
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(2), style.Padding(0, 0, 16, 0)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						nt := ui.Text(name).Style(style.FontSize(fsCode), style.Font(monoFont), style.SingleLine(true), style.Shrink(1)).
							Role(ui.RoleButton).Label(m.UsageToolsCopyLabel(copied))
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if nt.Hovered() {
							// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
							nt.TextColor(style.Palette.Accent)
						}
						instantTip(nt, tip)
						nt.OnClick(func() {
							// TODO(mygo 1.0): ClickModifiers is gone: in the element's .OnClick, ui.Current().Modifiers() returns the keys its click was made with
							if st.ev.URL == "" || !a.openUsageURL(cur, st.ev.URL, nt.ClickModifiers()) {
								a.copyName(copied)
							}
						})
						if st.n > 1 {
							ui.Textf("×%d", st.n).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
						}
						ui.Spacer()
						if !st.ev.At.IsZero() {
							at := ui.Text(m.AppTime(st.ev.At.Local())).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
							instantTip(at, m.UsageToolsSince(m.AppDateTimeSeconds(st.first.Local())))
						}
					})
					ui.Text(kind).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				})
			})
		}
	})
}

// instantTip 是指针一到就出的提示，样子照 mygo 的 Tooltip（深底上不加投影）：时间线上逐项扫过去看，等 0.6 秒的停留太慢。
func instantTip(e ui.Element, s string) {
	if s == "" {
		return
	}
	e.Description(s)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if !e.Hovered() {
		return
	}

	fill, text := style.Palette.Inverse, style.Palette.InverseText
	if fill == style.Transparent {
		fill = style.Palette.Text
	}
	if text == style.Transparent {
		text = style.Palette.Background
	}
	ui.Overlay(func() {
		// TODO(mygo 1.0): .AttachTo is not in 1.0: see docs/ui/migration.md
		ui.Box().Style(style.Position(style.Absolute), style.Margin(0, 0, 6, 0), style.MaxWidth(320), style.Padding(4, 8), style.Radius(rRow), style.Background(fill), style.TextColor(text), style.FontSize(fsSmall)).PassThrough(true).Role(ui.RoleTooltip).AttachTo(e, style.AnchorTop, style.AnchorBottom).
			Children(func() { ui.Text(s) })
	})
}

// openUsageURL 按点击的修饰键打开时间线里的网址：⌘ 在终端所在工作区的网页标签里打开，⇧⌘ 用浏览器打开
// （设置里互换了直接打开和交给系统的按法就反过来）。没按修饰键返回 false，照常复制。
func (a *app) openUsageURL(cur *terminalInfo, link string, mods ui.Modifiers) bool {
	c := ui.Current()
	if mods&ui.Cmd == 0 {
		return false
	}
	system := mods&ui.Shift != 0
	if a.state.LinkSwapSystem {
		system = !system
	}
	w := a.workspace(cur.WorkspaceID)
	if system || w == nil {
		c.OpenURL(link)
	} else {
		a.openWebFrom(w, link, cur.ID)
	}
	return true
}
