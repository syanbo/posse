package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/locales"
)

// skillRunView 是技能的安装、更新、删除对话框：写明要跑的命令，确认后在对话框里嵌一个终端跑（照 Orca 的技能设置面板），
// 跑完按退出码给结果，成功了重扫。终端是常驻进程里的普通终端，只是窗口不把它放进标签栏和侧栏（hiddenTerms）；
// 跑着时关掉对话框不杀命令，转成普通终端标签接着跑。
type skillRunView struct {
	open    bool
	title   string
	about   string
	line    string // 要跑的 shell 命令
	ws      string
	anyWS   bool // 全局技能命令不绑定特定工作区，原工作区失效时重试可切换
	request appRequest

	id         string             // 跑起来后的终端
	term       *terminal.Terminal // 接入它的视图
	starting   bool
	gen        int    // 每次开跑加一：等终端建好时认得出是不是这一次
	err        string // 建终端失败的原因：错误条被对话框挡着，在框里也写一遍
	errUnknown bool   // 建终端回包丢失，结果未知：禁止直接重跑或并发复制
	exit       *int   // 命令退出码，还在跑时为空

	// posse 是在装 Posse 自带的技能：失败了可以改成直接复制 posseNames（posseClaude 为真时给 Claude 建链接）
	posse       bool
	posseNames  []string
	posseClaude bool
}

// askSkillCommand 弹框写明命令，确认后在框里的终端跑；start 为真时直接跑（安装对话框里已经确认过命令）。
func (a *app) askSkillCommand(m locales.Messages, title, about, line string, w *workspace, start bool) {
	if w == nil {
		a.err = m.SkillsNeedProject()
		return
	}
	a.closeSkillRun()
	gen := a.skillRun.gen
	a.skillRun = skillRunView{open: true, title: title, about: about, line: line, ws: w.ID, gen: gen, request: a.request()}
	if start {
		a.startSkillRun(m)
	}
}

// startSkillRun 建终端跑命令。命令跑完 shell 就退出，终端的退出码就是命令的。
func (a *app) startSkillRun(m locales.Messages) {
	r := &a.skillRun
	if r.starting || r.errUnknown {
		return
	}
	if r.anyWS && !a.skillsWorkspaceUsable(a.workspace(r.ws)) {
		if w := a.skillsWorkspace(); w != nil {
			r.ws = w.ID
		} else {
			if r.posse {
				names, claude := r.posseNames, r.posseClaude
				r.open = false
				a.copyPosseSkills(names, claude)
				return
			}
			r.err = m.SkillsRunOpenError(m.SkillsNeedProject())
			return
		}
	}
	r.gen++
	r.starting, r.err, r.errUnknown = true, "", false
	ws, line, gen := r.ws, r.line, r.gen
	q := r.request
	if q.app == nil {
		q = a.request()
		r.request = q
	}
	go func() {
		var t terminalInfo
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// 命令是 POSIX sh 的写法：fish、csh 用户的 shell 读不懂，经 agent.ShellCommand 交给 /bin/sh
		err := q.invoke(ctx, "terminal.create", map[string]any{"workspace": ws, "command": agent.ShellCommand(line)}, &t)
		a.update(func() {
			if r.gen != gen {
				// 等终端建好时对话框已经关了或换了一次：命令照跑，留在标签栏里
				return
			}
			r.starting = false
			if !q.current() {
				r.err = errtext.Text(rpc.Errorf(rpc.CodeReadOnly, "desktop control is no longer held"))
				return
			}
			if err != nil {
				var re *rpc.Error
				r.errUnknown = errors.As(err, &re) && re.Code == rpc.CodeOutcomeUnknown
				r.err = m.SkillsRunOpenError(errtext.Text(err))
				return
			}
			light, dark := terminalThemes()
			conn := q.client.Attach(t.ID)
			term, err := terminal.New(terminal.Options{Conn: conn, Font: a.termFont(), Theme: light, DarkTheme: dark, NoWheelZoom: true})
			if err != nil {
				// 没藏起来：命令照跑，留在标签栏里
				conn.Close()
				a.err = errtext.Text(err)
				return
			}
			if a.hiddenTerms == nil {
				a.hiddenTerms = map[string]bool{}
			}
			a.hiddenTerms[t.ID] = true
			r.id, r.term, r.exit = t.ID, term, nil
		})
	}()
}

// skillRunExited 由轮询交来藏起来的终端的状态：命令跑完了记下退出码，成功了重扫技能。
func (a *app) skillRunExited(t terminalInfo) {
	r := &a.skillRun
	if t.ID != r.id || r.exit != nil || t.Running || t.ExitCode == nil {
		return
	}
	code := *t.ExitCode
	r.exit = &code
	a.readPosseSkills()
	if code == 0 {
		if a.skills.visible {
			a.scanSkills()
		}
		a.skillsTab.poll.at = time.Time{}
	}
}

// closeSkillRun 收起对话框：命令跑完了就关掉它的终端；还在跑的交回标签栏接着跑。
func (a *app) closeSkillRun() {
	r := &a.skillRun
	if r.term != nil {
		r.term.Close()
	}
	if r.id != "" {
		delete(a.hiddenTerms, r.id)
		if r.exit != nil {
			id := r.id
			go a.request().closeTerminal(id)
		} else {
			a.pollForce.Store(true)
			go a.refresh()
		}
	}
	*r = skillRunView{gen: r.gen + 1}
}

// detachSkillRun 只放掉显示与隐藏标记，切主机或控制身份失效不能结束已经接受的命令。
func (a *app) detachSkillRun() {
	r := &a.skillRun
	if r.term != nil {
		r.term.Close()
	}
	delete(a.hiddenTerms, r.id)
	*r = skillRunView{gen: r.gen + 1}
	a.pollForce.Store(true)
}

// showSkillRun 把还在跑或失败了的命令转到终端标签里看。
func (a *app) showSkillRun() {
	r := &a.skillRun
	ws, id := r.ws, r.id
	q := a.request()
	r.exit = nil // 留着终端，不随对话框关掉
	a.closeSkillRun()
	// 先刷新让它回到列表再选中：列表里还没有它时 currentTerminal 会把选中换回第一个
	go func() {
		q.refresh()
		q.update(func() { a.openTerminal(ws, id) })
	}()
}

func (a *app) skillRunDialog() {
	c := ui.Current()
	t := c.Theme()
	m := L()
	r := &a.skillRun
	if r.request.app != nil && !r.request.current() {
		a.detachSkillRun()
	}
	if !r.open && r.title == "" {
		return
	}
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep r.open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&r.open, func() {
		ui.Column().Style(s.Width(560), s.Gap(12)).Children(func() {
			titleText(r.title, fsTitle)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if r.about != "" {
				ui.Text(r.about).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45)).Selectable()
			}
			// TODO(mygo 1.0): .Background(colors(t).code) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(r.line).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.Padding(8, 12), s.Radius(rCard), s.Background(colors(t).code)).Selectable()
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if r.term != nil {
				// 留一点内边距，文字不贴边；底色和终端一致
				ui.Box().Style(s.Height(sz(280)), s.Radius(rCard), s.Overflow(s.Clip), s.Background(s.Palette.Background), s.Padding(6, 4, 2, 12)).Children(func() {
					terminal.View(r.term).Key(r.id).Style(s.Width(s.Fill), s.Height(s.Fill)).AutoFocus()
				})
			}
			// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			switch {
			case r.err != "":
				ui.Text(r.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.LineHeight(1.45)).Selectable()
			case r.starting:
				ui.Text(m.SkillsRunOpening()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			case r.exit != nil && *r.exit == 0:
				// TODO(mygo 1.0): .TextColor(colors(t).sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.SkillsRunDone()).Style(s.FontSize(fsSmall), s.TextColor(colors(t).sage))
			case r.exit != nil:
				ui.Text(m.SkillsRunExit(fmt.Sprint(*r.exit))).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
			case r.term != nil:
				ui.Text(m.SkillsRunRunning()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45))
			}
			ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(8, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				switch {
				case r.term == nil:
					// TODO(mygo 1.0): this handler changes r.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					pressable(textButton(m.CommonCancel())).OnClick(func() {
						r.open = false
					})
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if r.posse && r.err != "" && !r.errUnknown && !r.starting && pressable(textButton(m.SkillsRunCopyInstead())).Clicked() {
						names, claude := r.posseNames, r.posseClaude
						r.open = false
						a.copyPosseSkills(names, claude)
					}
					run := ui.Box().Style(s.NoShrink(true))
					if r.starting || r.errUnknown {
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						run.Disabled(true).Style(ui.LiveOpacity(0.5))
					}
					run.Children(func() {
						pressable(accentButton(m.SkillsRunButton())).OnClick(func() {
							a.startSkillRun(m)
						})
					})
				case r.exit == nil:
					pressable(textButton(m.SkillsRunToTab())).OnClick(func() {
						a.showSkillRun()
					})
				case *r.exit == 0:
					pressable(accentButton(m.SkillsRunFinish())).OnClick(func() {
						r.open = false
					})
				default:
					pressable(textButton(m.SkillsRunOpenInTab())).OnClick(func() {
						a.showSkillRun()
					})
					pressable(textButton(m.CommonClose())).OnClick(func() {
						r.open = false
					})
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if r.posse && pressable(textButton(m.SkillsRunCopyInstead())).Clicked() {
						names, claude := r.posseNames, r.posseClaude
						r.open = false
						a.copyPosseSkills(names, claude)
					}
					// TODO(mygo 1.0): this handler changes r.err, a.skillRun.anyWS, a.skillRun.posse, a.skillRun.posseNames, a.skillRun.posseClaude, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					pressable(accentButton(m.CommonRetry())).OnClick(func() {
						title, about, line, ws := r.title, r.about, r.line, a.workspace(r.ws)
						anyWS, posse, names, claude := r.anyWS, r.posse, r.posseNames, r.posseClaude
						if anyWS && !a.skillsWorkspaceUsable(ws) {
							ws = a.skillsWorkspace()
						}
						if ws == nil {
							if posse {
								r.open = false
								a.copyPosseSkills(names, claude)
							} else {
								r.err = m.SkillsRunOpenError(m.SkillsNeedProject())
							}
						} else {
							a.askSkillCommand(m, title, about, line, ws, false)
							a.skillRun.anyWS = anyWS
							a.skillRun.posse, a.skillRun.posseNames, a.skillRun.posseClaude = posse, names, claude
							a.startSkillRun(m)
						}
					})
				}
			})
		})
	})
	// 点了框外、按了 Esc 或按钮关掉
	if !r.open && r.title != "" {
		a.closeSkillRun()
	}
}

// installNodeLine 是用 Homebrew 装 Node.js 的命令。
func installNodeLine(brew string) string { return agent.Quote(brew) + " install node" }
