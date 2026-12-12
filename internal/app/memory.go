package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/procmem"
	"posse/internal/rpc"
)

// 底栏的内存浮窗：posse 自己（常驻进程、窗口）和各工作区终端里跑的程序（shell、agent 和它拉起的子进程）。
// 终端的内存由窗口进程按 pid 统计整棵进程树的 phys_footprint，和活动监视器一致；只在浮窗开着时统计。

type memView struct {
	open                 bool
	expanded             map[string]bool // 展开了进程明细的终端
	poll                 panelPoll
	rows                 []memWorkspace
	terms                int64 // 所有终端合计（KB）
	loadGen              uint64
	cancel               context.CancelFunc
	remoteUnsupported    bool   // 旧远端常驻进程不支持 daemon.memory
	remoteLegacyInstance string // 已确认不支持 daemon.memory 的远端实例 ID，同实例不再每 3 秒重复请求
	remoteTruncated      bool   // 远端进程树查询触发预算截断
	remoteErr            string
}

type memWorkspace struct {
	id, label string
	kb        int64
	terms     []memTerminal
}

type memTerminal struct {
	term  terminalInfo
	kb    int64
	procs []memProc
}

// memProc 是终端里的一个程序：shell、agent 本体，或 agent 拉起的一棵子进程（同名同路径的合在一起）。
type memProc struct {
	name string
	path string
	kb   int64
	n    int
}

// memBreakdown 拆开一个终端的进程树。shell 下面只有一个程序时（agent），再拆一层它拉起的子进程，
// 这样 MCP 服务一个个分开；每个子进程按整棵子树算。
func memBreakdown(shell int) []memProc {
	kb := func(pid int) int64 { return int64(procmem.Footprint(pid) >> 10) }
	tree := func(pid int) int64 { return int64(procmem.TreeFootprint(pid) >> 10) }
	proc := func(pid int, memKB int64) memProc {
		n, p := procmem.Describe(pid)
		if n == "" {
			n = fmt.Sprint("pid ", pid)
		}
		return memProc{name: n, path: p, kb: memKB, n: 1}
	}
	procs := []memProc{proc(shell, kb(shell))}
	kids := procmem.Children(shell)
	if len(kids) == 1 {
		main := kids[0]
		procs = append(procs, proc(main, kb(main)))
		kids = procmem.Children(main)
	}
	for _, k := range kids {
		p := proc(k, tree(k))
		if i := slices.IndexFunc(procs, func(x memProc) bool { return x.name == p.name && x.path == p.path }); i >= 0 {
			procs[i].kb += p.kb
			procs[i].n++
			continue
		}
		procs = append(procs, p)
	}
	slices.SortStableFunc(procs, func(x, y memProc) int { return cmp.Compare(y.kb, x.kb) })
	return procs
}

const memRefresh = 3 * time.Second

// terminalsFootprint 是所有运行中终端的进程树内存之和（KB）。
func terminalsFootprint(ws []workspace) int64 {
	var kb int64
	for _, w := range ws {
		for _, t := range w.Terminals {
			if t.Running && t.Pid > 0 {
				kb += int64(procmem.TreeFootprint(t.Pid) >> 10)
			}
		}
	}
	return kb
}

func (a *app) cancelMemoryLoad() {
	if a.mem.cancel != nil {
		a.mem.cancel()
		a.mem.cancel = nil
	}
	a.mem.loadGen++
	a.mem.poll.done()
}

// loadMemory 在后台统计各终端的进程树；远端主机按需调 daemon.memory。
func (a *app) loadMemory() {
	if a.remoteHost() {
		r := a.request()
		if r.client == nil || a.remoteOffline() {
			a.cancelMemoryLoad()
			return
		}
		inst := r.snapshot.Desktop.InstanceID
		if a.mem.remoteUnsupported && inst != "" && a.mem.remoteLegacyInstance == inst {
			a.mem.poll.done()
			return
		}
		if a.mem.cancel != nil {
			a.mem.cancel()
		}
		ctx, cancel := context.WithCancel(a.windowContext())
		a.mem.cancel = cancel
		a.mem.loadGen++
		gen := a.mem.loadGen
		requested := maps.Clone(a.mem.expanded)
		var expanded []string
		for id, open := range requested {
			if open {
				expanded = append(expanded, id)
			}
		}
		go func() {
			qctx, qcancel := context.WithTimeout(ctx, 4*time.Second)
			defer qcancel()
			res, err := r.client.DaemonMemory(qctx, expanded)
			// 用 a.update 而非 r.update：连接换代时也必须清掉 poll.busy，避免浮窗永久卡在 busy。
			a.update(func() {
				m := &a.mem
				if m.loadGen != gen {
					return
				}
				m.cancel = nil
				m.poll.done()
				if ctx.Err() != nil || !r.current() {
					return
				}
				if err != nil {
					var re *rpc.Error
					if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
						m.remoteUnsupported = true
						m.remoteLegacyInstance = inst
						m.remoteTruncated = false
						m.remoteErr = ""
						m.rows, m.terms = []memWorkspace{}, 0
						return
					}
					m.remoteErr = errtext.Text(err)
					return
				}
				m.remoteUnsupported = false
				m.remoteLegacyInstance = ""
				m.remoteErr = ""
				m.remoteTruncated = res.Truncated
				m.terms = res.TotalKB
				m.rows = remoteMemoryRows(res)
				// 仅在本次请求途中新展开、且尚未出现在 requested 里的终端才立即补查一次；已请求但因预算裁剪为空的保持正常周期。
				for _, row := range m.rows {
					for _, x := range row.terms {
						if m.expanded[x.term.ID] && !requested[x.term.ID] && x.procs == nil {
							m.poll.at = time.Time{}
						}
					}
				}
			})
		}()
		return
	}
	type job struct {
		ws    workspace
		label string
		terms []terminalInfo
	}
	var jobs []job
	l := appL()
	for _, w := range a.workspaces {
		var ts []terminalInfo
		for _, t := range w.Terminals {
			if t.Running && t.Pid > 0 {
				ts = append(ts, t)
			}
		}
		if len(ts) > 0 {
			jobs = append(jobs, job{ws: w, label: a.workspaceTitle(l, &w), terms: ts})
		}
	}
	// 进程明细要逐个读 argv，只给展开了的终端算
	expanded := maps.Clone(a.mem.expanded)
	go func() {
		rows := []memWorkspace{} // 非 nil：nil 表示还没统计完
		var total int64
		for _, j := range jobs {
			r := memWorkspace{id: j.ws.ID, label: j.label}
			for _, t := range j.terms {
				kb := int64(procmem.TreeFootprint(t.Pid) >> 10)
				r.kb += kb
				var procs []memProc
				if expanded[t.ID] {
					procs = memBreakdown(t.Pid)
				}
				r.terms = append(r.terms, memTerminal{t, kb, procs})
			}
			slices.SortFunc(r.terms, func(x, y memTerminal) int { return cmp.Compare(y.kb, x.kb) })
			total += r.kb
			rows = append(rows, r)
		}
		slices.SortFunc(rows, func(x, y memWorkspace) int { return cmp.Compare(y.kb, x.kb) })
		a.update(func() {
			m := &a.mem
			m.poll.done()
			m.rows, m.terms = rows, total
			// 统计途中才展开的终端没有明细，接着再统计一次
			for _, r := range rows {
				for _, x := range r.terms {
					if m.expanded[x.term.ID] && x.procs == nil {
						m.poll.at = time.Time{}
					}
				}
			}
		})
	}()
}

// memoryButton 是底栏右边的终端数和总内存（posse 自己加上终端里的程序），点开看各工作区。
func (a *app) memoryButton() {
	c := ui.Current()
	t := c.Theme()
	m := &a.mem
	total := a.daemon.FootprintKB + a.selfKB + a.termKB
	if a.remoteHost() {
		total = a.daemon.FootprintKB
	}
	n := a.daemon.Running
	b := ui.Row().Key("memory").Style(s.Height(sz(24)), s.Padding(0, chipPad), s.Gap(6), s.Radius(rRow), s.Align(s.Center)).
		Role(ui.RoleButton).Label(L().MemoryButtonLabel(mb(total), n)).Tooltip(L().MemoryTip())
	bg := s.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if m.open || b.Hovered() {
		bg = colors(t).wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Icon(iconMemory).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		ui.Text(mb(total)).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted))
		// TODO(mygo 1.0): .Background(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(s.Width(1), s.Height(12), s.Margin(0, 2), s.Background(colors(t).line))
		ui.Icon(iconTerminal).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		ui.Text(fmt.Sprint(n)).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted))
	})
	// TODO(mygo 1.0): this handler changes m.open, m.poll, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	b.OnClick(func() {
		m.open = !m.open
		if !m.open {
			a.cancelMemoryLoad()
		} else {
			m.poll = panelPoll{}
		}
	})
	wasOpen := m.open
	// TODO(mygo 1.0): ui.Popover takes a signal in 1.0, not a pointer: keep m.open in a *ui.Signal and pass it
	ui.Popover(b, &m.open, func() {
		if m.poll.due(memRefresh) {
			a.loadMemory()
		}
		a.memoryPanel()
	})
	if wasOpen && !m.open {
		a.cancelMemoryLoad()
	}
}

// memLine 是浮窗里的一行：名称和内存。level 0 是小节合计，1 是一项，2 是终端（缩进、次要色），3 是终端里的程序。
func memLine(key string, lead func(), label, value string, level int) ui.Element {
	h, fs, pad := sz(28), fsBody, float32(0)
	switch level {
	case 2:
		h, fs, pad = sz(26), fsSmall, 8
	case 3:
		h, fs, pad = sz(22), fsSmall, 50
	}
	return ui.Row().Key(key).Style(s.Height(h), s.Gap(8), s.Padding(0, 0, 0, pad), s.Align(s.Center)).Children(func() {
		if lead != nil {
			lead()
		}
		l := ui.Text(label).Style(s.FontSize(fs), s.Grow(1), s.Shrink(1), s.SingleLine(true))
		v := ui.Text(value).Style(s.FontSize(fs), s.FontFeatures("tnum"), s.NoShrink(true))
		switch level {
		case 0:
			// TODO(mygo 1.0): .FontWeight is an attribute now: put s.FontWeight(…) in the element's Style, given a signal or a function of the state
			l.FontWeight(fwMedium)
			// TODO(mygo 1.0): .FontWeight is an attribute now: put s.FontWeight(…) in the element's Style, given a signal or a function of the state
			v.FontWeight(fwMedium)
		case 2, 3:
			// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
			l.TextColor(s.Palette.TextMuted)
			// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
			v.TextColor(s.Palette.TextMuted)
		}
		if level == 3 {
			// TODO(mygo 1.0): .Font is an attribute now: put s.Font(…) in the element's Style, given a signal or a function of the state
			l.Font(monoFont)
		}
	})
}

// memSection 是浮窗里一节的小标题。
func memSection(title, value string) {
	ui.Row().Style(s.Gap(8), s.Padding(0, 0, 2, 0), s.Align(s.Center)).Children(func() {
		ui.Text(title).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted), s.Grow(1))
		ui.Text(value).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted))
	})
}

func remoteMemoryRows(res rpc.DaemonMemoryResult) []memWorkspace {
	rows := make([]memWorkspace, 0, len(res.Workspaces))
	for _, ws := range res.Workspaces {
		row := memWorkspace{id: ws.ID, label: ws.Label, kb: ws.KB, terms: make([]memTerminal, 0, len(ws.Terminals))}
		for _, t := range ws.Terminals {
			var procs []memProc
			if len(t.Procs) > 0 {
				procs = make([]memProc, 0, len(t.Procs))
				for _, p := range t.Procs {
					procs = append(procs, memProc{name: p.Name, path: p.Path, kb: p.KB, n: p.Count})
				}
			}
			row.terms = append(row.terms, memTerminal{
				term:  terminalInfo{ID: t.ID, Title: t.Title, Agent: t.Agent, Running: true},
				kb:    t.KB,
				procs: procs,
			})
		}
		rows = append(rows, row)
	}
	return rows
}

func (a *app) memoryPanel() {
	l := L()
	m := &a.mem
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if a.remoteHost() {
		host := a.hostName(l)
		terms := m.terms
		if m.remoteUnsupported {
			terms = 0
		}
		ui.Column().Style(s.Width(320), s.Gap(12), s.Padding(8, 8, 6, 8)).Children(func() {
			ui.Row().Style(s.Align(s.Center)).Children(func() {
				titleText(l.MemoryTitle(), fsTitle).Style(s.Grow(1))
				ui.Text(mb(a.daemon.FootprintKB+terms)).Style(s.FontSize(fsTitle), s.FontWeight(s.Weight(fwMedium)), s.FontFeatures("tnum"))
			})
			ui.Column().Children(func() {
				memSection("POSSE", "")
				memLine("daemon", nil, l.MemoryRemoteDaemon(host), mb(a.daemon.FootprintKB), 1)
				memLine("window", nil, l.MemoryWindow(fmt.Sprint(os.Getpid())), mb(a.windowOwner().selfKB), 1)
			})
			hline()
			if m.remoteUnsupported {
				ui.Text(l.MemoryRemoteNote(host)).
					Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5), s.Padding(2, 0, 0, 0))
				return
			}
			if m.remoteErr != "" {
				ui.Column().Style(s.Gap(6)).Children(func() {
					ui.Text(m.remoteErr).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
					// TODO(mygo 1.0): this handler changes m.remoteErr, m.poll.at, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(l.CommonRetry())).OnClick(func() {
						m.remoteErr = ""
						m.poll.at = time.Time{}
					})
				})
				return
			}
			a.memoryTermRows(m)
			if m.remoteTruncated {
				ui.Text(l.HostResTruncated()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5), s.Padding(2, 0, 0, 0))
			}
		})
		return
	}
	ui.Column().Style(s.Width(320), s.Gap(12), s.Padding(8, 8, 6, 8)).Children(func() {
		ui.Row().Style(s.Align(s.Center)).Children(func() {
			titleText(l.MemoryTitle(), fsTitle).Style(s.Grow(1))
			terms := a.termKB
			if m.rows != nil {
				terms = m.terms
			}
			ui.Text(mb(a.daemon.FootprintKB+a.selfKB+terms)).Style(s.FontSize(fsTitle), s.FontWeight(s.Weight(fwMedium)), s.FontFeatures("tnum"))
		})
		ui.Column().Children(func() {
			memSection("POSSE", mb(a.daemon.FootprintKB+a.selfKB))
			memLine("daemon", nil, l.MemoryDaemon(), mb(a.daemon.FootprintKB), 1)
			memLine("window", nil, l.MemoryWindow(fmt.Sprint(os.Getpid())), mb(a.selfKB), 1)
		})
		hline()
		a.memoryTermRows(m)
		ui.Text(l.MemoryNote()).
			Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5), s.Padding(2, 0, 0, 0))
	})
}

func (a *app) memoryTermRows(m *memView) {
	c := ui.Current()
	t := c.Theme()
	l := L()
	ui.Column().Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if m.rows == nil {
			memSection(l.MemoryTermPrograms(), "")
			ui.Text(l.MemoryCounting()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(6, 0))
			return
		}
		memSection(l.MemoryTermPrograms(), mb(m.terms))
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(m.rows) == 0 {
			ui.Text(l.MemoryNoTerminals()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(6, 0))
			return
		}
		// 滚动区扩到 Popover 外框边缘让滚动条贴边，内容再缩回来对齐标题并与滚动条留出间距
		edge := 8 + t.Space(1)
		// TODO(mygo 1.0): .Margin(-edge) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Margin(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.ScrollView().Style(s.MaxHeight(380), s.Margin(0, -edge)).Children(func() {
			// TODO(mygo 1.0): .Padding(edge) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(s.Gap(8), s.Padding(0, edge)).Children(func() {
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for _, r := range m.rows {
					ui.Column().Key(r.id).Children(func() {
						memLine("ws", func() {
							ui.Icon(iconFolder).Style(s.FontSize(fsBody), s.TextColor(s.Palette.Accent), s.NoShrink(true))
						}, a.workspaceRecordLabel(l, r.id, r.label), mb(r.kb), 0)
						for _, x := range r.terms {
							term := x.term
							_, full := a.findTerminal(x.term.ID)
							if full != nil {
								term = *full
							}
							name, detail := tabLabel(L(), x.term)
							if detail != "" {
								name = detail
							}
							open := m.expanded[x.term.ID]
							row := memLine(x.term.ID, func() {
								chevron := iconChevron
								if open {
									chevron = iconDown
								}
								ui.Icon(chevron).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
								if hasSessionTile(term) {
									a.sessionTerminalTile(term, displayAgent(term), smallIcon(), term.Pinned, term.Parked, term.Lark, colors(t).raised)
								} else {
									ui.Icon(iconTerminal).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
								}
							}, name, mb(x.kb), 2).Role(ui.RoleButton).Style(s.Radius(rRow))
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							if row.Hovered() {
								// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
								row.Background(colors(t).wash)
							}
							// TODO(mygo 1.0): this handler changes m.expanded, m.expanded[x.term.ID], m.poll.at, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
							row.OnClick(func() {
								if m.expanded == nil {
									m.expanded = map[string]bool{}
								}
								m.expanded[x.term.ID] = !open
								if !open && x.procs == nil && !m.poll.busy {
									m.poll.at = time.Time{} // 马上统计这个终端的明细
								}
							})
							if a.request().canWrite() {
								menuTerm := term
								if full == nil {
									menuTerm.Running = true
								}
								contextMenu(row, func(pm *popMenu) {
									if !menuTerm.Parked && a.supportsRestart() {
										if pm.Item(l.TabQuickRestart()).Icon(iconRefresh).Disabled(a.restarting[menuTerm.ID]).Chosen() {
											a.restartTerminal(menuTerm)
										}
										pm.Separator()
									}
									if pm.Item(l.CommonClose()).Icon(iconClose).Danger().Chosen() {
										a.askClose(l, menuTerm)
										if a.confirming {
											m.open = false
											a.cancelMemoryLoad()
										}
									}
								})
							}
							if open && x.procs == nil {
								memLine(x.term.ID+"-loading", nil, l.MemoryCounting(), "", 3)
							}
							if open {
								for i, pr := range x.procs {
									label := pr.name
									if pr.n > 1 {
										label = fmt.Sprintf("%s ×%d", pr.name, pr.n)
									}
									row := memLine(fmt.Sprint(x.term.ID, "-", i), nil, label, mb(pr.kb), 3)
									if pr.path != "" {
										row.Tooltip(pr.path)
									}
								}
							}
						}
					})
				}
			})
		})
	})
}
