package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/procmem"
	"posse/internal/rpc"
)

const (
	portsRefresh        = 3 * time.Second
	localPortsBudget    = 2048
	maxInlinePortBadges = 3
	// turnDoneMinMs 过滤不足 1 秒的瞬间状态切换，避免侧栏行尾闪烁 0s 噪点。
	turnDoneMinMs = 1000
)

// formatTurnElapsed 将单轮耗时格式化为紧凑易读的等宽短串（如 12s、1m24s、1h05m）。
func formatTurnElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int64(d / time.Second)
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	remSec := secs % 60
	if mins < 60 {
		return fmt.Sprintf("%dm%02ds", mins, remSec)
	}
	hours := mins / 60
	remMin := mins % 60
	return fmt.Sprintf("%dh%02dm", hours, remMin)
}

func hasActiveTurnTimer(ws []workspace) bool {
	for _, w := range ws {
		for _, t := range w.Terminals {
			if t.AgentState == nil || t.TurnStartedAt == nil {
				continue
			}
			if t.AgentState.Status == agent.StatusWorking || t.AgentState.Status == agent.StatusWaiting {
				return true
			}
		}
	}
	return false
}

// sessionHasTurnTimer 判断该会话行尾是否需要展示单轮耗时（活跃中实时计时，或刚完成 >= 1s 的静态耗时）。
func sessionHasTurnTimer(term terminalInfo, status string) bool {
	if term.Parked || term.Lost || term.AgentState == nil {
		return false
	}
	if (status == agent.StatusWorking || status == agent.StatusWaiting) && term.TurnStartedAt != nil {
		return true
	}
	return term.AgentState.Status == agent.StatusIdle && term.TurnDurationMs >= turnDoneMinMs
}

// sessionTurnTrailing 绘制会话行尾的单轮耗时：
// 活跃态仅订阅 turnTickSig 独立刷新本文本槽，避免每秒重建侧栏；已完成态静态展示本轮总耗时。
func (a *app) sessionTurnTrailing(term terminalInfo, status string) {
	if !sessionHasTurnTimer(term, status) {
		return
	}
	if (status == agent.StatusWorking || status == agent.StatusWaiting) && term.TurnStartedAt != nil {
		started := *term.TurnStartedAt
		if ui.InWindow() && a.sigs.postCtx.Load() == nil {
			a.bindWindowCtx(ui.Current())
		}
		ui.Dynamic(func() {
			a.sigs.turnTickSig().Get()
			if ui.InWindow() {
				_ = currentTheme(ui.Current())
			}
			txt := formatTurnElapsed(time.Since(started))
			mutedText(txt, style.FontFeatures("tnum"), style.NoShrink(true)).
				Tooltip(L().SidebarTurnRunningTip(txt))
		})
		return
	}
	txt := formatTurnElapsed(time.Duration(term.TurnDurationMs) * time.Millisecond)
	mutedText(txt, style.FontFeatures("tnum"), style.NoShrink(true)).
		Tooltip(L().SidebarTurnDoneTip(txt))
}

func collectLocalWorkspacePorts(ctx context.Context, ws []workspace) map[string][]rpc.ListeningPort {
	budget := localPortsBudget
	out := make(map[string][]rpc.ListeningPort)
	for _, w := range ws {
		if ctx.Err() != nil || budget <= 0 {
			break
		}
		byPort := make(map[uint16]rpc.ListeningPort)
		for _, t := range w.Terminals {
			if !t.Running || t.Pid <= 0 {
				continue
			}
			if ctx.Err() != nil || budget <= 0 {
				break
			}
			ports, _ := procmem.TreeListeningPortsBounded(ctx, t.Pid, &budget)
			for _, p := range ports {
				if procmem.IsInternalAgentPort(p) {
					continue
				}
				if _, exists := byPort[p.Port]; !exists {
					byPort[p.Port] = rpc.ListeningPort{
						Port:       p.Port,
						PID:        p.PID,
						Addr:       p.Addr,
						ProcName:   p.ProcName,
						TerminalID: t.ID,
					}
				}
			}
		}
		if len(byPort) == 0 {
			continue
		}
		list := make([]rpc.ListeningPort, 0, len(byPort))
		for _, p := range byPort {
			list = append(list, p)
		}
		slices.SortFunc(list, func(a, b rpc.ListeningPort) int {
			if c := cmp.Compare(a.Port, b.Port); c != 0 {
				return c
			}
			return cmp.Compare(a.PID, b.PID)
		})
		out[w.ID] = list
	}
	return out
}

func sameWorkspacePorts(x, y map[string][]rpc.ListeningPort) bool {
	if len(x) != len(y) {
		return false
	}
	for k, xv := range x {
		yv, ok := y[k]
		if !ok || !slices.Equal(xv, yv) {
			return false
		}
	}
	return true
}

func (a *app) workspacePorts(wsID string) []rpc.ListeningPort {
	a.portsMu.RLock()
	defer a.portsMu.RUnlock()
	if len(a.portsByWS) == 0 {
		return nil
	}
	return a.portsByWS[wsID]
}

func (a *app) clearWorkspacePorts(q appRequest) {
	a.portsMu.Lock()
	had := len(a.portsByWS) > 0
	a.portsByWS = nil
	a.portsUnsupHost = ""
	a.portsMu.Unlock()
	if had {
		q.updateScoped(a.markPortsDirty, func() {})
	}
}

func (a *app) refreshWorkspacePorts(ctx context.Context, q appRequest, ws []workspace) {
	var next map[string][]rpc.ListeningPort
	if !q.client.Remote {
		next = collectLocalWorkspacePorts(ctx, ws)
	} else {
		inst := q.snapshot.Desktop.InstanceID
		if inst != "" && a.portsUnsupHost == inst {
			return
		}
		var res rpc.DaemonPortsResult
		if err := q.invoke(ctx, "daemon.ports", nil, &res); err != nil {
			var re *rpc.Error
			if errors.As(err, &re) && re.Code == rpc.CodeUnknown && inst != "" {
				a.portsUnsupHost = inst
			}
			return
		}
		next = make(map[string][]rpc.ListeningPort, len(res.Workspaces))
		for _, wp := range res.Workspaces {
			if len(wp.Ports) > 0 {
				next[wp.WorkspaceID] = wp.Ports
			}
		}
	}

	a.portsMu.Lock()
	if sameWorkspacePorts(a.portsByWS, next) {
		a.portsMu.Unlock()
		return
	}
	a.portsByWS = maps.Clone(next)
	a.portsMu.Unlock()
	q.updateScoped(a.markPortsDirty, func() {})
}

func localPortURL(port uint16) string {
	return fmt.Sprintf("http://localhost:%d", port)
}

func (a *app) killListeningPort(p rpc.ListeningPort) {
	q := a.request()
	if !q.canWrite() || p.TerminalID == "" || p.PID <= 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 5*time.Second)
		defer cancel()
		var res rpc.TerminalKillPortResult
		err := q.invoke(ctx, "terminal.killPort", rpc.TerminalKillPortParams{
			Terminal: p.TerminalID,
			PID:      p.PID,
			Port:     p.Port,
		}, &res)
		if err != nil {
			msg := errtext.Text(err)
			q.update(func() { a.err = msg })
			return
		}
		// 立即重置端口扫描节流并唤醒轮询，让胶囊在停止后即刻消失。
		a.portsAt = time.Time{}
		a.wakePoll()
	}()
}

// workspacePortsBar 在工作区行下方按需绘制紧凑的本地监听端口胶囊；无监听端口时不占任何高度。
func (a *app) workspacePortsBar(w workspace, nested bool) {
	if ui.InWindow() && a.sigs.postCtx.Load() == nil {
		a.bindWindowCtx(ui.Current())
	}
	ui.Dynamic(func() {
		a.sigs.portsSig().Get()
		if ui.InWindow() {
			_ = currentTheme(ui.Current())
		}
		ports := a.workspacePorts(w.ID)
		if len(ports) == 0 {
			return
		}
		leftPad := float32(navIndent + navPad)
		if nested {
			leftPad = float32(navPad)
		}
		ui.Row().Key("ports-"+w.ID).Style(
			style.Padding(2, navPad, 4, leftPad),
			style.Gap(4),
			style.Align(style.Center),
			style.NoShrink(true),
		).Children(func() {
			shown := min(len(ports), maxInlinePortBadges)
			for _, p := range ports[:shown] {
				a.portCapsule(w, p)
			}
			if extra := len(ports) - shown; extra > 0 {
				a.portOverflowCapsule(w, ports[shown:])
			}
		})
	})
}

func (a *app) portCapsule(w workspace, p rpc.ListeningPort) {
	_, pal := curPalette()
	remote := a.remoteHost()
	proc := cmp.Or(p.ProcName, "server")
	addr := cmp.Or(p.Addr, "127.0.0.1")
	portText := fmt.Sprint(p.Port)
	tip := L().SidebarPortTip(proc, addr, portText)
	if remote {
		tip = L().SidebarPortRemoteTip(proc, addr, portText)
	}
	url := localPortURL(p.Port)
	dotCol := pal.sage

	chip := ui.Row().Key(fmt.Sprintf("port-%s-%d", w.ID, p.Port)).Style(
		style.Height(sz(20)),
		style.Padding(0, 6),
		style.Gap(4),
		style.Radius(rControl),
		style.Align(style.Center),
		style.NoShrink(true),
		style.Background(pal.fill),
		style.Hover(style.Background(pal.fillHi)),
	).Label(fmt.Sprintf(":%d", p.Port)).Role(ui.RoleButton).Tooltip(tip)

	chip.Children(func() {
		// 6px 实时运行圆点，不用描边，与 Posse 单闭合边框规范一致
		ui.Box().Style(style.Width(6), style.Height(6), style.NoShrink(true)).Draw(func(pt *ui.Painter, r ui.Rect) {
			pt.Fill(r, dotCol, r.W/2)
		})
		ui.Text(fmt.Sprintf(":%d", p.Port)).Style(
			style.FontSize(fsSmall),
			style.Font(monoFont),
			style.FontFeatures("tnum"),
			style.TextColor(style.Palette.TextMuted),
			style.SingleLine(true),
		)
	})

	wc := w
	pc := p
	chip.OnClick(func() {
		if !a.remoteHost() {
			a.selected = wc.ID
			a.openWebTab(&wc, url, true)
			a.markDirty()
			return
		}
		mygo.Clipboard.WriteText(url)
	})

	contextMenuKey(chip, fmt.Sprintf("port:%s:%d", w.ID, p.Port), func(m *popMenu) {
		a.portContextMenu(m, wc, pc)
	})
}

func (a *app) portOverflowCapsule(w workspace, rest []rpc.ListeningPort) {
	_, pal := curPalette()
	chip := ui.Row().Key("port-more-"+w.ID).Style(
		style.Height(sz(20)),
		style.Padding(0, 6),
		style.Radius(rControl),
		style.Align(style.Center),
		style.NoShrink(true),
		style.Background(pal.fill),
		style.Hover(style.Background(pal.fillHi)),
	).Label(fmt.Sprintf("+%d", len(rest))).Role(ui.RoleButton).Tooltip(L().SidebarPortMore(len(rest)))

	chip.Children(func() {
		mutedText(fmt.Sprintf("+%d", len(rest)), style.Font(monoFont), style.FontFeatures("tnum"))
	})

	wc := w
	portsCopy := slices.Clone(rest)
	openMenu := func(m *popMenu) {
		l := L()
		canWrite := a.request().canWrite()
		for i, p := range portsCopy {
			if i > 0 {
				m.Separator()
			}
			label := fmt.Sprintf(":%d · %s", p.Port, cmp.Or(p.ProcName, "server"))
			url := localPortURL(p.Port)
			if !a.remoteHost() {
				if m.Item(label).Icon(iconGlobe).Chosen() {
					a.selected = wc.ID
					a.openWebTab(&wc, url, true)
					a.markDirty()
				}
			} else {
				if m.Item(label).Icon(iconCopy).Chosen() {
					mygo.Clipboard.WriteText(url)
				}
			}
			if canWrite {
				if m.Item(l.SidebarPortStop(fmt.Sprint(p.PID))).Icon(iconClose).Danger().Chosen() {
					a.killListeningPort(p)
				}
			}
		}
	}
	menuButtonKey(chip, "port-more:"+w.ID, openMenu)
}

func (a *app) portContextMenu(m *popMenu, w workspace, p rpc.ListeningPort) {
	l := L()
	url := localPortURL(p.Port)
	if !a.remoteHost() {
		if m.Item(l.SidebarPortOpenWeb()).Icon(iconGlobe).Chosen() {
			a.selected = w.ID
			a.openWebTab(&w, url, true)
			a.markDirty()
		}
		if m.Item(l.SidebarPortOpenBrowser()).Icon(iconOpen).Chosen() {
			_ = mygo.Shell.OpenExternal(url)
		}
	}
	if m.Item(l.SidebarPortCopyURL()).Icon(iconCopy).Chosen() {
		mygo.Clipboard.WriteText(url)
	}
	if a.request().canWrite() {
		m.Separator()
		if m.Item(l.SidebarPortStop(fmt.Sprint(p.PID))).Icon(iconClose).Danger().Chosen() {
			a.killListeningPort(p)
		}
	}
}
