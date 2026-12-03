package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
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

func (a *app) skillRunDialog(c *ui.Context) {
	t := c.Theme()
	m := L(c)
	r := &a.skillRun
	if r.request.app != nil && !r.request.current() {
		a.detachSkillRun()
	}
	if !r.open && r.title == "" {
		return
	}
	ui.Modal(c, &r.open, func() {
		ui.Column(c).Width(560).Gap(12).Children(func() {
			titleText(c, r.title, fsTitle)
			if r.about != "" {
				ui.Text(c, r.about).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.45).Selectable()
			}
			ui.Text(c, r.line).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).Padding(8, 12).Radius(rCard).Background(colors(t).code).Selectable()
			if r.term != nil {
				// 留一点内边距，文字不贴边；底色和终端一致
				ui.Box(c).Height(sz(280)).Radius(rCard).Clip().Background(t.Background).Padding(6, 4, 2, 12).Children(func() {
					terminal.View(c.Key(r.id), r.term).Fill().AutoFocus()
				})
			}
			switch {
			case r.err != "":
				ui.Text(c, r.err).FontSize(fsSmall).TextColor(t.Danger).LineHeight(1.45).Selectable()
			case r.starting:
				ui.Text(c, m.SkillsRunOpening()).FontSize(fsSmall).TextColor(t.TextMuted)
			case r.exit != nil && *r.exit == 0:
				ui.Text(c, m.SkillsRunDone()).FontSize(fsSmall).TextColor(colors(t).sage)
			case r.exit != nil:
				ui.Text(c, m.SkillsRunExit(fmt.Sprint(*r.exit))).FontSize(fsSmall).TextColor(t.Danger)
			case r.term != nil:
				ui.Text(c, m.SkillsRunRunning()).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Padding(8, 0, 0, 0).Children(func() {
				switch {
				case r.term == nil:
					if pressable(textButton(c, m.CommonCancel())).Clicked() {
						r.open = false
					}
					if r.posse && r.err != "" && !r.errUnknown && !r.starting && pressable(textButton(c, m.SkillsRunCopyInstead())).Clicked() {
						names, claude := r.posseNames, r.posseClaude
						r.open = false
						a.copyPosseSkills(names, claude)
					}
					run := ui.Box(c).Shrink(0)
					if r.starting || r.errUnknown {
						run.Disabled(true).Opacity(0.5)
					}
					run.Children(func() {
						if pressable(accentButton(c, m.SkillsRunButton())).Clicked() {
							a.startSkillRun(m)
						}
					})
				case r.exit == nil:
					if pressable(textButton(c, m.SkillsRunToTab())).Clicked() {
						a.showSkillRun()
					}
				case *r.exit == 0:
					if pressable(accentButton(c, m.SkillsRunFinish())).Clicked() {
						r.open = false
					}
				default:
					if pressable(textButton(c, m.SkillsRunOpenInTab())).Clicked() {
						a.showSkillRun()
					}
					if pressable(textButton(c, m.CommonClose())).Clicked() {
						r.open = false
					}
					if r.posse && pressable(textButton(c, m.SkillsRunCopyInstead())).Clicked() {
						names, claude := r.posseNames, r.posseClaude
						r.open = false
						a.copyPosseSkills(names, claude)
					}
					if pressable(accentButton(c, m.CommonRetry())).Clicked() {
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
					}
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
