package app

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/store"
)

// discMaxTargets 是一条消息最多同时 @ 的成员数，和 store.MaxTargets 一致。
const discMaxTargets = 8

type discTargetRef struct {
	ID, Name, Execution string
}

type discProgress struct {
	Phase          string `json:"phase,omitempty"`
	Tool           string `json:"tool,omitempty"`
	ToolInput      string `json:"toolInput,omitempty"`
	Subagents      int    `json:"subagents,omitempty"`
	Events         int    `json:"events,omitempty"`
	Draft          string `json:"draft,omitempty"`
	Waiting        bool   `json:"waiting,omitempty"`
	WaitingMessage string `json:"waitingMessage,omitempty"`
}

type discExecTraceEvent struct {
	At     time.Time `json:"at,omitzero"`
	Kind   string    `json:"kind"`
	Name   string    `json:"name"`
	Detail string    `json:"detail,omitempty"`
	Count  int       `json:"count,omitempty"`
	Failed bool      `json:"failed,omitempty"`
}

type discExecTraceSummary struct {
	Tools    int                   `json:"tools,omitempty"`
	Commands int                   `json:"commands,omitempty"`
	Skills   int                   `json:"skills,omitempty"`
	MCP      int                   `json:"mcp,omitempty"`
	Web      int                   `json:"web,omitempty"`
	Failed   int                   `json:"failed,omitempty"`
	Events   []discExecTraceEvent  `json:"events,omitempty"`
	Files    []store.ExecTraceFile `json:"files,omitempty"`
	Tests    []store.ExecTraceTest `json:"tests,omitempty"`
}

type discExecTrace struct {
	ExecID     string               `json:"execId"`
	Agent      string               `json:"agent,omitempty"`
	SessionID  string               `json:"sessionId,omitempty"`
	Summary    discExecTraceSummary `json:"summary"`
	EventCount int                  `json:"eventCount"`
	Finalized  bool                 `json:"finalized"`
	UpdatedAt  time.Time            `json:"updatedAt,omitzero"`
}

const discTraceRefreshInterval = 2 * time.Second

func execDurationRunning(x discExec) bool {
	return x.StartedAt != nil && x.EndedAt == nil && (x.State == "starting" || x.State == "running" || x.State == "waiting")
}

// execDurationText 把一轮执行的耗时格式化成紧凑等宽文字（如 18s、2m 15s、1h 05m）。
// 若传入 onTick，则为进行中轮次绑定可随卸载自动取消的 1s 定时器。
func execDurationText(x discExec, onTick ...func()) string {
	c := ui.Current()
	if x.StartedAt == nil {
		return ""
	}
	var dur time.Duration
	if x.EndedAt != nil {
		dur = x.EndedAt.Sub(*x.StartedAt)
	} else if x.State == "starting" || x.State == "running" || x.State == "waiting" {
		dur = time.Since(*x.StartedAt)
		if len(onTick) > 0 && onTick[0] != nil && c != nil {
			ui.OnCleanup(c.After(time.Second, onTick[0]))
		}
	} else {
		return ""
	}
	if dur < 0 {
		dur = 0
	}
	sec := int(dur.Seconds())
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm %02ds", sec/60, sec%60)
	default:
		return fmt.Sprintf("%dh %02dm", sec/3600, (sec%3600)/60)
	}
}

// execDurationView 渲染单轮执行耗时：进行中轮次由局部 1s 信号驱动文本更新并随卸载清理定时器，
// 零定时器泄漏且不触发讨论页或整窗重建。
func execDurationView(x discExec, attrs ...s.Attr) {
	initial := execDurationText(x)
	if initial == "" {
		return
	}
	if !execDurationRunning(x) {
		ui.Text(initial).Style(attrs...)
		return
	}
	c := ui.Current()
	tick := ui.NewSignal(uint64(0))
	if c != nil {
		stopped := false
		var cancel func()
		var schedule func()
		schedule = func() {
			if stopped {
				return
			}
			cancel = c.After(time.Second, func() {
				if stopped {
					return
				}
				tick.Update(func(n uint64) uint64 { return n + 1 })
				schedule()
			})
		}
		schedule()
		ui.OnCleanup(func() {
			stopped = true
			if cancel != nil {
				cancel()
			}
		})
	}
	ui.Text(func() string {
		tick.Get()
		return execDurationText(x)
	}).Style(attrs...)
}

// discProgressLine 画进行中执行卡片里的单行实时活动摘要（工具名与参数、屏幕状态行、后台子代理数）。
func (a *app) discProgressLine(p discProgress) {
	c := ui.Current()
	if p.Tool == "" && p.Phase == "" && p.Subagents == 0 {
		return
	}
	t, m := currentTheme(c), L()
	ui.Row().Style(s.Gap(6), s.Align(s.Center), s.MinWidth(0)).Children(func() {
		if p.Tool != "" {
			ui.Icon(iconTerminal).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
			ui.Text(p.Tool).Style(s.FontSize(fsSmall), s.Font(monoFont), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.Text), s.NoShrink(true))
			if p.ToolInput != "" {
				ui.Text(p.ToolInput).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.MaxLines(1), s.Shrink(1))
			}
		} else if p.Phase != "" {
			ui.Text(p.Phase).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.MaxLines(1), s.Shrink(1))
		}
		if p.Subagents > 0 {
			ui.Text(m.DiscSubagents(p.Subagents)).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.Accent), s.Padding(2, 6), s.Radius(rSmall), s.Background(colors(t).tint), s.NoShrink(true))
		}
	})
}

// discLiveDraftBlock 在进行中的原生机器人执行卡内以 Markdown 原位渲染实时流式回复草稿，
// 超长草稿按自然换行/段落边界折叠前段，避免突兀截断和定稿后的版式跳动。
func (a *app) discLiveDraftBlock(execID, draft string) {
	c := ui.Current()
	text := strings.TrimSpace(draft)
	if text == "" {
		return
	}
	const maxDraftRunes = 4000
	truncated := false
	if r := []rune(text); len(r) > maxDraftRunes {
		truncated = true
		tail := string(r[len(r)-maxDraftRunes:])
		if idx := strings.Index(tail, "\n\n"); idx >= 0 && idx < len(tail)/2 {
			tail = strings.TrimSpace(tail[idx+2:])
		} else if idx := strings.IndexByte(tail, '\n'); idx >= 0 && idx < len(tail)/3 {
			tail = strings.TrimSpace(tail[idx+1:])
		}
		text = tail
	}
	t, m := currentTheme(c), L()
	p := colors(t)
	blocks := parseMarkdown(text)
	ui.Column().Key("draft-"+execID).Style(s.Gap(6), s.Padding(8, 12), s.Radius(rSmall), s.Background(p.card), s.BorderWidth(hairline), s.BorderColor(p.line), s.MinWidth(0)).Children(func() {
		if truncated {
			ui.Text(m.DiscDraftTruncated()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
		}
		ui.Column().Key("draft-md-" + execID).Selectable().Children(func() {
			mdView{size: a.mdSize()}.page(blocks)
		})
	})
}

// canShowTrace 报告这条执行是否允许展示可折叠过程按钮：仅本机拥有的轮次，且进行中或已有固化记录。
func canShowTrace(x discExec, mine bool, cached *discExecTrace) bool {
	if !mine {
		return false
	}
	if x.State == "running" || x.State == "waiting" {
		return true
	}
	if x.TraceCount > 0 {
		return true
	}
	return cached != nil && cached.EventCount > 0
}

// discTraceToggle 画可折叠的「过程 / 过程 (N)」切换按钮（请求行使用默认 key）。
func (a *app) discTraceToggle(x discExec, open bool) {
	a.discTraceToggleAt(x, x.ID, open)
}

// discTraceToggleAt 允许请求行与回复尾注各自独立记录展开态，避免展开回复处过程时同时撑开上方请求行。
func (a *app) discTraceToggleAt(x discExec, openKey string, open bool) {
	c := ui.Current()
	t, m := currentTheme(c), L()
	b := &a.disc
	count := x.TraceCount
	if tr, ok := b.traceData[x.ID]; ok && tr.EventCount > count {
		count = tr.EventCount
	}
	label := m.DiscTrace()
	if count > 0 {
		label = m.DiscTraceCount(count)
	}
	arrow := iconChevron
	if open {
		arrow = iconDown
	}
	btn := ui.Row().Key("trace-btn-"+openKey).Style(
		s.Gap(2),
		s.Padding(2, 6),
		s.Radius(rSmall),
		s.Align(s.Center),
		s.NoShrink(true),
		s.Background(s.Transparent),
		s.Hover(s.Background(colors(t).wash)),
		hoverColorTransition,
	).Role(ui.RoleButton)
	pressable(btn)
	btn.Children(func() {
		ui.Text(label).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.Accent), s.NoShrink(true))
		ui.Icon(arrow).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent), s.NoShrink(true))
	})
	btn.OnClick(func() {
		if b.d != nil {
			// 展开或收起过程面板时保持当前位置不动，避免吸底把被点的行顶离鼠标。
			b.d.holdPlace()
		}
		if b.traceOpen == nil {
			b.traceOpen = map[string]bool{}
		}
		if open {
			delete(b.traceOpen, openKey)
		} else {
			b.traceOpen[openKey] = true
			a.loadDiscTrace(x.ID, true)
		}
		a.markDirty()
	})
}

// discTracePanel 展开展示这一轮的工具/命令/技能/网页调用时间线（左侧细线缩进，不另画闭合框）。
func (a *app) discTracePanel(d *discDetail, x discExec) {
	c := ui.Current()
	t, m := currentTheme(c), L()
	p := colors(t)
	b := &a.disc
	tr, has := b.traceData[x.ID]
	active := x.State == "running" || x.State == "waiting"
	// 进行中且已展开时每 2 秒自动刷新一次；已结束但缓存还没固化时补拉一次
	if active || !has || !tr.Finalized {
		if !b.traceBusy[x.ID] && time.Since(b.traceAt[x.ID]) >= discTraceRefreshInterval {
			a.loadDiscTrace(x.ID, false)
		}
		if active {
			ui.OnCleanup(c.After(discTraceRefreshInterval, a.markDiscDirty))
		}
	}
	ui.Row().Key("trace-panel-"+x.ID).Style(s.Gap(8), s.Padding(4, 0), s.MinWidth(0)).Children(func() {
		ui.Box().Style(s.Width(2), s.AlignSelf(s.Stretch), s.Radius(full(2)), s.Background(p.line), s.NoShrink(true))
		ui.Column().Style(s.Gap(6), s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() {
			if !has && b.traceBusy[x.ID] {
				ui.Text(m.DiscTraceLoading()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				return
			}
			// 汇总头：工具数、命令数、失败数与终端入口
			if tr.Summary.Tools > 0 || tr.Summary.Commands > 0 || tr.Summary.Failed > 0 || (d != nil && d.alive(x)) {
				ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
					if tr.Summary.Tools > 0 {
						discTag(m.DiscTraceStatsTools(tr.Summary.Tools), p.wash, s.Palette.TextMuted, s.FontFeatures("tnum"))
					}
					if tr.Summary.Commands > 0 {
						discTag(m.DiscTraceStatsCmds(tr.Summary.Commands), p.wash, s.Palette.TextMuted, s.FontFeatures("tnum"))
					}
					if tr.Summary.Failed > 0 {
						discTag(m.DiscTraceFailedCount(tr.Summary.Failed), soft(t, s.Palette.Danger), s.Palette.Danger, s.FontFeatures("tnum"))
					}
					if d != nil && d.alive(x) {
						btn := ui.Row().Key("trace-term-"+x.ID).Style(
							s.Gap(4), s.Padding(2, 6), s.Radius(rSmall), s.Align(s.Center),
							s.Background(s.Transparent), s.Hover(s.Background(p.wash)), hoverColorTransition,
						).Role(ui.RoleButton).Label(m.DiscOpenTerminal())
						pressable(btn)
						btn.Children(func() {
							ui.Icon(iconTerminal).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent))
							ui.Text(m.DiscOpenTerminal()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent), s.SingleLine(true))
						})
						btn.OnClick(func() {
							a.openDiscWorkerTerminal(x.WorkspaceID, x.Worker)
							a.markDirty()
						})
					}
				})
			}
			if len(tr.Summary.Events) == 0 {
				ui.Text(m.DiscTraceEmpty()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				return
			}
			events := tr.Summary.Events
			totalEvents := max(tr.EventCount, len(events))
			// 卡片里最多展最近 20 条，超限时明确提示已截断并可打开终端查看完整过程
			if len(events) > 20 {
				events = events[len(events)-20:]
			}
			if totalEvents > len(events) {
				ui.Text(m.DiscTraceTruncated(len(events), totalEvents)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			}
			for i, ev := range events {
				a.discTraceEventRow(x.ID, i, ev)
			}
		})
	})
}

func (a *app) discTraceEventRow(execID string, i int, ev discExecTraceEvent) {
	ui.Row().Key(fmt.Sprint("tev-", execID, "-", i)).Style(s.Gap(6), s.Align(s.Center), s.MinWidth(0)).Children(func() {
		ic := iconCode
		switch ev.Kind {
		case "cli":
			ic = iconTerminal
		case "skill":
			ic = iconSkill
		case "web":
			ic = iconGlobe
		case "search":
			ic = iconSearch
		}
		icColor := s.Palette.TextMuted
		if ev.Failed {
			icColor = s.Palette.Danger
		}
		ui.Icon(ic).Style(s.FontSize(fsSmall), s.TextColor(icColor), s.NoShrink(true))
		nameColor := s.Palette.Text
		if ev.Failed {
			nameColor = s.Palette.Danger
		}
		ui.Text(ev.Name).Style(s.FontSize(fsSmall), s.Font(monoFont), s.FontWeight(s.Weight(fwMedium)), s.TextColor(nameColor), s.NoShrink(true))
		if ev.Detail != "" {
			ui.Text(ev.Detail).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.MaxLines(1), s.Shrink(1))
		}
		if ev.Count > 1 {
			ui.Textf("x%d", ev.Count).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		}
	})
}

// loadDiscTrace 异步向本机常驻进程拉取该轮的过程摘要。
func (a *app) loadDiscTrace(execID string, force bool) {
	a = a.windowOwner()
	b := &a.disc
	if b.traceBusy == nil {
		b.traceBusy = map[string]bool{}
	}
	if b.traceAt == nil {
		b.traceAt = map[string]time.Time{}
	}
	if b.traceData == nil {
		b.traceData = map[string]discExecTrace{}
	}
	if b.traceBusy[execID] {
		return
	}
	if !force {
		if tr, ok := b.traceData[execID]; ok && tr.Finalized {
			return
		}
	}
	b.traceBusy[execID] = true
	b.traceAt[execID] = time.Now()
	q := a.discussionRequest()
	go func() {
		var tr discExecTrace
		err := q.call("discussion.execution.trace", map[string]any{"execution": execID}, &tr, 10*time.Second)
		a.update(func() {
			delete(a.disc.traceBusy, execID)
			if err == nil {
				if a.disc.traceData == nil {
					a.disc.traceData = map[string]discExecTrace{}
				}
				a.disc.traceData[execID] = tr
			}
		})
	}()
}

// quoteDiscMessage 引用某条消息：若被引用的是可用的成员消息且当前输入框还没选接收者，自动预选该成员。
func (a *app) quoteDiscMessage(d *discDetail, msg discMessage) {
	b := &a.disc
	b.quote = msg.ID
	if len(b.targets) == 0 && b.mention == "" && msg.AuthorMember != "" &&
		(msg.Kind == "reply" || msg.Kind == "question" || msg.Kind == "delegate") {
		if mem := d.member(msg.AuthorMember); mem != nil && mem.RemovedAt == nil && d.canUse(*mem) {
			b.targets = []string{mem.ID}
			b.autoTarget = mem.ID
		}
	}
	a.markDirty()
}

// clearDiscQuote 取消引用：若当前接收者仍是引用时自动预选的成员且未手动改过，一并恢复。
func (a *app) clearDiscQuote() {
	b := &a.disc
	b.quote = ""
	if b.autoTarget != "" && len(b.targets) == 1 && b.targets[0] == b.autoTarget {
		b.targets = nil
	}
	b.autoTarget = ""
	a.markDirty()
}

// discShouldStackChoices 复刻飞书卡片 2.0 单选选项的自适应排布策略：
// 选项超过 3 个、任一项较长或总宽度偏大时改为纵向全宽列表，避免横向乱折行。
func discShouldStackChoices(choices []string) bool {
	if len(choices) > 3 {
		return true
	}
	total := 0
	for _, ch := range choices {
		w := 0
		for _, r := range ch {
			if r <= 0x7f {
				w++
			} else {
				w += 2
			}
		}
		if w > 16 {
			return true
		}
		total += w
	}
	return total > 30
}

// discExecModelLabel 按飞书卡片 2.0 规则格式化模型与思考档位（不重复拼接末尾档位括号）。
func discExecModelLabel(x discExec) string {
	if strings.TrimSpace(x.Model) == "" && strings.TrimSpace(x.Effort) == "" {
		return ""
	}
	return lark.FormatModelLabel(x.Agent, x.Model, x.Effort)
}

// discLiveWaitingCard 在执行卡内嵌展示底层终端的等待交互提示（如 Grok 原生提问、确认或非挂起审批），
// 当会话未进入 permissionHub 时提供明确反馈与一键切回终端入口。
func (a *app) discLiveWaitingCard(d *discDetail, x discExec, waitingMsg string) {
	c := ui.Current()
	t, m := currentTheme(c), L()
	p := colors(t)
	msg := strings.TrimSpace(waitingMsg)
	if msg == "" {
		msg = m.CardWaitingNotice()
	}
	ui.Row().Key("live-wait-"+x.ID).Style(
		s.Gap(8), s.Padding(8, 12), s.Radius(rControl),
		s.Background(p.card), s.BorderWidth(hairline), s.BorderColor(p.line),
		s.Align(s.Center), s.MinWidth(0),
	).Children(func() {
		ui.Icon(iconHexAlert).Style(s.FontSize(fsSmall), s.TextColor(p.honey), s.NoShrink(true))
		ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Text), s.LineHeight(1.4), s.Grow(1), s.Shrink(1), s.MinWidth(0)).Selectable()
		if d.writable() && d.alive(x) {
			pressable(compactAccentButton(m.CardHandleInTerminal()).Key("live-wait-open-" + x.ID)).OnClick(func() {
				a.openDiscWorkerTerminal(x.WorkspaceID, x.Worker)
				a.markDirty()
			})
		}
	})
}

// discPermCard 在执行卡内嵌展示待裁决的工具权限审批：
// 展示目录、工具、可展开的完整命令、明确单次/本会话同类/拒绝范围，防重提交并在失败时保留卡片可恢复。
func (a *app) discPermCard(perm discPerm) {
	c := ui.Current()
	a = a.windowOwner()
	t, m := currentTheme(c), L()
	p := colors(t)
	b := &a.disc
	busy := b.permBusy[perm.ID]
	fullText := strings.TrimSpace(perm.FullCommand)
	if fullText == "" {
		fullText = strings.TrimSpace(perm.Summary)
	}
	expanded := b.permExpanded[perm.ID]
	needsExpand := strings.Count(fullText, "\n") >= 4 || len([]rune(fullText)) > 220
	errMsg := b.permErr[perm.ID]

	ui.Column().Key("perm-"+perm.ID).Style(s.Gap(6), s.Padding(8, 12), s.Radius(rControl), s.Background(p.card), s.BorderWidth(hairline), s.BorderColor(p.line), s.MinWidth(0)).Children(func() {
		ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
			ui.Icon(iconHexAlert).Style(s.FontSize(fsSmall), s.TextColor(p.honey), s.NoShrink(true))
			ui.Text(m.DiscPermRequired()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(p.honey), s.NoShrink(true))
			if perm.Tool != "" {
				ui.Text(perm.Tool).Style(s.FontSize(fsSmall), s.Font(monoFont), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.Text), s.Padding(2, 6), s.Radius(rSmall), s.Background(p.wash), s.SingleLine(true), s.NoShrink(true))
			}
		})
		if strings.TrimSpace(perm.Workspace) != "" {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Text(m.DiscPermWorkspaceLabel()+":").Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
				ui.Text(perm.Workspace).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.Text), s.MaxLines(1), s.Shrink(1), s.MinWidth(0)).Tooltip(perm.Workspace).Selectable()
			})
		}
		if fullText != "" {
			ui.Column().Style(s.Gap(4), s.Padding(6, 8), s.Radius(rSmall), s.Background(p.code)).Children(func() {
				txt := ui.Text(fullText).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.Text), s.LineHeight(1.4)).Selectable()
				if needsExpand && !expanded {
					txt.Style(s.MaxLines(5))
				}
				if needsExpand {
					lbl := m.DiscPermFullCommand()
					if expanded {
						lbl = m.DiscPermHideCommand()
					}
					btn := ui.Row().Key("perm-exp-"+perm.ID).Style(
						s.Padding(2, 4), s.Radius(rSmall), s.Background(s.Transparent), s.Hover(s.Background(p.wash)), hoverColorTransition,
					).Role(ui.RoleButton).Label(lbl)
					pressable(btn)
					btn.Children(func() { ui.Text(lbl).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent)) })
					btn.OnClick(func() {
						if b.permExpanded == nil {
							b.permExpanded = map[string]bool{}
						}
						b.permExpanded[perm.ID] = !expanded
						a.markDirty()
					})
				}
			})
		}
		if perm.RuleLabel != "" {
			ui.Text(m.DiscPermScopeSession(perm.RuleLabel)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.35))
		}
		if errMsg != "" {
			ui.Text(m.DiscPermErrorRetry(errMsg)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.LineHeight(1.35))
		}
		ui.Row().Style(s.Gap(6), s.Wrap(true)).Children(func() {
			decide := func(behavior string) {
				if b.permBusy[perm.ID] {
					return
				}
				if b.permBusy == nil {
					b.permBusy = map[string]bool{}
				}
				b.permBusy[perm.ID] = true
				delete(b.permErr, perm.ID)
				a.markDirty()
				q := a.discussionRequest()
				go func() {
					err := q.call("discussion.permission.decide", map[string]any{"permId": perm.ID, "behavior": behavior}, nil, 10*time.Second)
					a.update(func() {
						delete(a.disc.permBusy, perm.ID)
						if err != nil {
							if a.disc.permErr == nil {
								a.disc.permErr = map[string]string{}
							}
							a.disc.permErr[perm.ID] = errtext.Text(err)
						} else {
							delete(a.disc.permErr, perm.ID)
						}
					})
					q.refresh()
				}()
			}
			pressable(compactAccentButton(m.DiscPermAllow()).Disabled(busy)).OnClick(func() {
				if !busy {
					decide("allow")
				}
			})
			if perm.RuleLabel != "" {
				btn := compactButton(m.DiscPermAllowSession()).Disabled(busy).Tooltip(perm.RuleLabel)
				pressable(btn).OnClick(func() {
					if !busy {
						decide("allow_session")
					}
				})
			}
			pressable(compactDangerButton(m.DiscPermDeny()).Disabled(busy)).OnClick(func() {
				if !busy {
					decide("deny")
				}
			})
		})
	})
}

// discReplyFooter 在回复正文下方以克制轻灰尾注展示模型、工作区、耗时与可原地展开的过程时间线。
func (a *app) discReplyFooter(d *discDetail, msg discMessage) {
	c := ui.Current()
	if msg.Execution == "" {
		return
	}
	x, ok := d.execs[msg.Execution]
	if !ok {
		return
	}
	t, m := currentTheme(c), L()
	p := colors(t)
	b := &a.disc
	mine := d.mine(x.Owner)
	var cached *discExecTrace
	if tr, has := b.traceData[x.ID]; has {
		cached = &tr
	}
	traceable := canShowTrace(x, mine, cached)
	openKey := "reply-" + x.ID
	traceOpen := traceable && b.traceOpen[openKey]
	modelLabel := discExecModelLabel(x)
	wsLabel := ""
	if mine && x.WorkspaceLabel != "" {
		wsLabel = a.workspaceRecordLabel(m, x.WorkspaceID, x.WorkspaceLabel)
	}
	dur := execDurationText(x)
	canOpenTerm := mine && d.alive(x)
	hasDeliv := x.Deliverable != nil && (len(x.Deliverable.Files) > 0 || len(x.Deliverable.Tests) > 0)
	if modelLabel == "" && wsLabel == "" && dur == "" && !traceable && !canOpenTerm && !hasDeliv {
		return
	}
	ui.Column().Key("reply-meta-"+msg.ID).Style(
		s.Gap(4), s.MinWidth(0), s.Padding(8, 0, 0, 0),
		s.BorderWidth(hairline, 0, 0, 0), s.BorderColor(p.line),
	).Children(func() {
		a.discDeliverableBar(d, x)
		if modelLabel != "" || wsLabel != "" || dur != "" || traceable || canOpenTerm {
			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
				wrote := false
				sep := func() {
					if wrote {
						ui.Text("·").Style(s.FontSize(fsSmall), s.TextColor(p.faint), s.NoShrink(true))
					}
					wrote = true
				}
				if modelLabel != "" {
					sep()
					ui.Text(modelLabel).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.NoShrink(true))
				}
				if wsLabel != "" {
					sep()
					ui.Row().Style(s.Gap(4), s.Align(s.Center), s.Shrink(1), s.MinWidth(0)).Children(func() {
						ui.Icon(iconBranch).Style(s.FontSize(fsSmall), s.TextColor(p.faint), s.NoShrink(true))
						ui.Text(wsLabel).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.MaxLines(1), s.Shrink(1), s.MinWidth(0))
					})
				}
				if dur != "" {
					sep()
					execDurationView(x, s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
				}
				if traceable {
					a.discTraceToggleAt(x, openKey, traceOpen)
				}
				if canOpenTerm {
					label := m.DiscOpenTerminal()
					l := ui.Row().Key("open-reply-"+x.ID).Style(
						s.Padding(2, 6), s.Radius(rSmall), s.Align(s.Center), s.NoShrink(true),
						s.Background(s.Transparent), s.Hover(s.Background(p.wash)), hoverColorTransition,
					).Role(ui.RoleButton).Label(label)
					pressable(l)
					l.Children(func() { smallText(label, s.Palette.Accent, s.SingleLine(true)) })
					l.OnClick(func() { a.openDiscWorkerTerminal(x.WorkspaceID, x.Worker); a.markDirty() })
				}
			})
		}
		if traceOpen {
			a.discTracePanel(d, x)
		}
	})
}
