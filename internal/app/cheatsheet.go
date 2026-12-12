package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/skills"
	"posse/locales"
)

// cheatView 是右侧"命令速查"面板的状态：当前会话这家 agent 的内置命令、按键、输入前缀，
// 和它在这个工作区用得上的技能。内置的部分是 Posse 带的表，技能和本机版本打开时在后台读。
type cheatView struct {
	term           string // 查的是哪个终端
	agent          string // 和终端里的哪家 agent：同一个终端里可能退出一家、又启动另一家
	query          string
	version        string // 终端里正在运行的 agent 的版本，认不出时为空
	skills         []cheatsheet.Skill
	loaded         bool // 读过一次技能和版本
	poll           panelPoll
	agyDir         string
	agyDirs        []string
	viewGeneration uint64
}

// 面板的页签，顺序就是界面上的顺序；选的哪个记在 ui.json 的 cheatTab，所有会话共用。
const (
	cheatBuiltinSkills = iota
	cheatSkills
	cheatCommands
	cheatKeys
)

var cheatTabs = []func(locales.Messages) string{
	locales.Messages.CheatsheetTabBuiltin, locales.Messages.CheatsheetSkills,
	locales.Messages.CheatsheetCommands, locales.Messages.CheatsheetKeys,
}

// cheatRefresh 是面板开着时多久重新认一次版本、扫一次技能：会话里可能换了 agent 版本、装了技能。
// 还没认出版本时 cheatRetry 后再认：刚开的终端要先跑完登录 shell 的配置，agent 进程还没起来。
const (
	cheatRefresh = 30 * time.Second
	cheatRetry   = 3 * time.Second
)

// pollCheat 在主线程调用：换了终端就重来，到点了在后台认版本、扫技能。
func (a *app) pollCheat(cur *terminalInfo) {
	v := &a.cheat
	generation := a.viewGeneration.Load()
	if v.term != cur.ID || v.agent != cur.Agent || v.agyDir != cur.AntigravityDir || !slices.Equal(v.agyDirs, cur.AntigravityDirs) || v.viewGeneration != generation {
		*v = cheatView{term: cur.ID, agent: cur.Agent, agyDir: cur.AntigravityDir, agyDirs: cur.AntigravityDirs, viewGeneration: generation}
	}
	remote := a.remoteHost()
	every := cheatRefresh
	if !remote && v.loaded && v.version == "" && cur.Running {
		every = cheatRetry
	}
	if !v.poll.due(every) {
		return
	}
	id, agentName, pid, dir := cur.ID, cur.Agent, cur.Pid, cur.Dir
	if w := a.workspace(cur.WorkspaceID); w != nil {
		dir = w.Path
	}
	o := skills.Options{Home: homeDir, Dir: dir, AntigravityDir: v.agyDir, AntigravityDirs: v.agyDirs}
	apply := func(info cheatsheet.TerminalInfo) {
		v := &a.cheat
		if v.term != id || v.agent != agentName || v.agyDir != o.AntigravityDir || !slices.Equal(v.agyDirs, o.AntigravityDirs) || v.viewGeneration != generation {
			return
		}
		v.poll.done()
		v.version, v.skills, v.loaded = info.Version, info.Skills, true
	}
	if remote {
		r := a.request()
		go func() {
			ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
			defer cancel()
			var info cheatsheet.TerminalInfo
			if err := r.invoke(ctx, "terminal.cheatsheet", map[string]string{"terminal": id, "agent": agentName}, &info); err != nil {
				info = cheatsheet.TerminalInfo{}
			}
			r.update(func() { apply(info) })
		}()
		return
	}
	go func() {
		info := cheatsheet.TerminalInfo{
			Version: cheatsheet.Running(pid, agentName),
			Skills:  cheatsheet.AvailableSkills(o, agentName),
		}
		a.update(func() { apply(info) })
	}()
}

// cheatPanel 是终端右侧的面板：上面是搜索框、版本和页签，下面按组列出当前页签的条目；
// 搜索时不分页签，各页签里匹配的都列出来。命令、前缀和技能点一下贴进输入框。
func (a *app) cheatPanel(cur *terminalInfo) ui.Element {
	c := ui.Current()
	a.pollCheat(cur)
	v := &a.cheat
	sheet, ok := cheatsheet.For(cur.Agent, c.Locale())
	m := L()
	return a.rightPanel(m.CheatsheetTitle(), func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if !ok {
			ui.Column().Style(style.Padding(0, 12, 16, 12)).Children(func() {
				usageNote(m.CheatsheetNoSheet(agentTitle(cur.Agent)))
			})
			return
		}
		q := strings.ToLower(strings.TrimSpace(v.query))
		tab := min(max(a.state.CheatTab, 0), len(cheatTabs)-1)
		ui.Column().Style(style.Padding(0, 12, 8, 12), style.Gap(8)).Children(func() {
			fieldInputSized(&v.query, m.CheatsheetSearchPlaceholder(), 0, 0).Label(m.CheatsheetSearch())
			a.cheatVersion(cur, sheet)
			// 直接放在列里：被拉到和搜索框一样宽，各段平分
			labels := make([]string, len(cheatTabs))
			for i, f := range cheatTabs {
				labels[i] = f(m)
			}
			if q == "" && segmentedTight(&tab, m.CheatsheetCategory(), labels...) {
				a.state.CheatTab = tab
				a.saveState()
			}
		})
		ui.ScrollView().Style(style.Grow(1)).Children(func() {
			ui.Column().Style(style.Padding(4, 12, 16, 12), style.Gap(16)).Children(func() {
				shown := 0
				for i := range cheatTabs {
					if q == "" && i != tab {
						continue
					}
					shown += a.cheatTab(cur, sheet, i, q)
				}
				if shown == 0 {
					switch {
					case q != "":
						usageNote(m.CheatsheetNoMatches(v.query))
					case !v.loaded && (tab == cheatBuiltinSkills || tab == cheatSkills):
						usageNote(m.CommonLoading())
					case tab == cheatBuiltinSkills:
						usageNote(m.CheatsheetNoBuiltinSkills(agentTitle(cur.Agent)))
					case tab == cheatSkills:
						usageNote(m.CheatsheetNoSkills(agentTitle(cur.Agent)))
					}
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if sheet.Docs != "" && q == "" && tab == cheatCommands {
					ui.Row().Style(style.Padding(0, 4)).Children(func() {
						pressable(textButton(m.CheatsheetDocs())).OnClick(func() {
							c.OpenURL(sheet.Docs)
						})
					})
				}
			})
		})
	})
}

// cheatTab 画一个页签里匹配 q 的各组，返回画了几条。内置技能是表里编在程序里的那些加上扫到的系统自带的；
// 内置命令带上输入前缀；技能只有扫到的。
func (a *app) cheatTab(cur *terminalInfo, sheet cheatsheet.Sheet, tab int, q string) int {
	shown := 0
	for i, sec := range sheet.Sections {
		want := cheatCommands
		switch sec.Kind {
		case cheatsheet.KindSkill:
			want = cheatBuiltinSkills
		case cheatsheet.KindKey:
			want = cheatKeys
		}
		if want != tab {
			continue
		}
		items := slices.DeleteFunc(slices.Clone(sec.Items), func(it cheatsheet.Item) bool { return !cheatMatch(q, it.Name, it.Desc) })
		if len(items) == 0 {
			continue
		}
		shown += len(items)
		// 表里的内置技能只有一组，就是这个页签本身，不再写组名
		a.cheatSection(fmt.Sprint("sec-", i), cheatGroupTitle(sec.Title, sec.Kind == cheatsheet.KindSkill, q), func() {
			for j, it := range items {
				a.cheatRow(cur, sec.Kind, it, cheatsheet.Insert(sec.Kind, it), j)
			}
		})
	}
	if tab != cheatBuiltinSkills && tab != cheatSkills {
		return shown
	}
	var sk []cheatsheet.Skill
	for _, s := range a.cheat.skills {
		if s.Builtin == (tab == cheatBuiltinSkills) && cheatMatch(q, s.Name, s.Description) {
			sk = append(sk, s)
		}
	}
	if len(sk) == 0 {
		return shown
	}
	m := L()
	title, same := m.CheatsheetSkills(), true
	if tab == cheatBuiltinSkills {
		// 和上面编在程序里的那组分开：这些装在 agent 自己的目录里，随它升级更新
		title = m.CheatsheetBuiltinSkills()
		if shown > 0 {
			title, same = m.CheatsheetBundled(), false
		}
	}
	a.cheatSection(fmt.Sprint("skills-", tab), cheatGroupTitle(title, same, q), func() {
		for j, s := range sk {
			it := cheatsheet.Item{Name: sheet.SkillPrefix + s.Name, Desc: s.Description}
			a.cheatRow(cur, cheatsheet.KindSkill, it, it.Name+" ", j)
		}
	})
	return shown + len(sk)
}

// cheatMatch 报告条目是否匹配搜索词（已转成小写）：名字或说明里包含就算。
func cheatMatch(q, name, desc string) bool {
	return q == "" || strings.Contains(strings.ToLower(name), q) || strings.Contains(strings.ToLower(desc), q)
}

// cheatVersion 是搜索框下面的一行：本机在跑的版本和表对照的版本；本机更新时提示可能有新命令，给更新记录的链接。
func (a *app) cheatVersion(cur *terminalInfo, sheet cheatsheet.Sheet) {
	c := ui.Current()
	t := c.Theme()
	v := &a.cheat
	text := agentTitle(cur.Agent) + " " + sheet.Version
	color := style.Palette.TextMuted
	newer := false
	switch {
	case !v.loaded, v.version == "":
		text = L().CheatsheetSheetFor(text)
	case cheatsheet.Compare(v.version, sheet.Version) > 0:
		text = L().CheatsheetNewer(v.version, sheet.Version)
		color, newer = colors(t).honey, true
	case cheatsheet.Compare(v.version, sheet.Version) < 0:
		text = L().CheatsheetOlder(v.version, sheet.Version)
		color = colors(t).honey
	default:
		text = agentTitle(cur.Agent) + " " + v.version
	}
	ui.Column().Style(style.Gap(8), style.Padding(0, 4)).Children(func() {
		ui.Text(text).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(color), style.LineHeight(1.4))
		if newer && sheet.Changelog != "" {
			ui.Row().Children(func() {
				pressable(textButton(L().CheatsheetChangelog())).OnClick(func() {
					c.OpenURL(sheet.Changelog)
				})
			})
		}
	})
}

// cheatGroupTitle 是一组的标题：不搜索时就是所在页签本身的（same）不再写一遍（空串）；搜索时各页签混在一起，照写。
func cheatGroupTitle(title string, same bool, q string) string {
	if q == "" && same {
		return ""
	}
	return title
}

func (a *app) cheatSection(key any, title string, body func()) {
	ui.Column().Key(key).Style(style.Gap(2)).Children(func() {
		if title == "" {
			body()
			return
		}
		ui.Text(title).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Padding(0, 4, 4, 4))
		body()
	})
}

// cheatRow 是一条：名字（等宽）和参数提示，下一行是说明。命令、前缀和技能能点，点了贴进输入框；
// text 为空的（按键）只看，名字画成键帽。会丢掉对话的命令名字用警示色。
func (a *app) cheatRow(cur *terminalInfo, kind cheatsheet.Kind, it cheatsheet.Item, text string, i int) {
	c := ui.Current()
	t := c.Theme()
	// 细线隔开相邻两条，和条目文字同宽（两头让开行的内边距）
	if i > 0 {
		hline().Style(style.Margin(0, 6))
	}
	row := ui.Column().Key(i).Style(style.Gap(4), style.Padding(8, 6), style.Radius(rRow))
	if text != "" {
		row.Role(ui.RoleButton).Label(L().CheatsheetInsertLabel(it.Name))
		bg := style.Transparent
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if row.Hovered() {
			bg = colors(t).wash
		}
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
		row.Background(row.AnimateColor("bg", bg, hover))
	} else {
		// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
		row.Cursor(style.CursorDefault)
	}
	row.Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			if kind == cheatsheet.KindKey {
				// 不用 keyChip：它的底是 Surface，和面板几乎同色，深色下看不出是键帽
				// TODO(mygo 1.0): .Background(colors(t).fillHi) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(2, 8), style.Radius(rSmall), style.Background(colors(t).fillHi), style.NoShrink(true)).Children(func() {
					ui.Text(it.Name).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"))
				})
				return
			}
			color := style.Palette.Text
			if it.Warn {
				color = style.Palette.Danger
			}
			ui.Text(it.Name).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(color), style.SingleLine(true), style.Shrink(1))
			if it.Args != "" {
				// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(it.Args).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(colors(t).faint), style.SingleLine(true), style.Shrink(1))
			}
		})
		if it.Desc != "" {
			ui.Text(it.Desc).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.4), style.MaxLines(2))
		}
	})
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	if text != "" && row.Clicked() {
		a.insertIntoTerminal(L(), cur, text)
	}
}

// insertIntoTerminal 把文字当键入发进终端（不回车），收起面板、把焦点还给这个终端：
// 斜杠命令照键入发，agent 才会弹出它的补全，用户确认参数后自己回车。
// agent 停在审批、选择菜单上时不发：那里单个字母就是选项（Codex 的 a 是"批准且不再问"）。
func (a *app) insertIntoTerminal(m locales.Messages, cur *terminalInfo, text string) {
	if cur.AgentState != nil && cur.AgentState.Status == agent.StatusWaiting {
		a.err = m.CheatsheetAgentWaiting(agentTitle(cur.Agent))
		return
	}
	for i, v := range a.panes {
		if v != nil && v.id == cur.ID {
			v.term.Send([]byte(text))
			if w := a.workspace(cur.WorkspaceID); w != nil && a.splitShown() {
				a.focusColumn(w, i, false)
			}
			a.focusTerm = true
			a.state.RightPanel = ""
			a.saveState()
			return
		}
	}
}
