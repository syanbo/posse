package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/internal/usage"
	"posse/locales"
)

// planStatus 是常驻进程记下的各家套餐用量（internal/daemon/usage.go），随 daemon.status 来；
// 旧常驻进程没有这个字段时为空。
type planStatus struct {
	Usages             []usage.Usage `json:"usages"`
	Off                bool          `json:"off"` // 设置里整个关掉了：状态栏不显示，常驻进程也不读
	CursorOff          bool          `json:"cursorOff"`
	CodexOff           bool          `json:"codexOff"`
	CodexError         string        `json:"codexError,omitempty"`
	CodexReading       bool          `json:"codexReading,omitempty"`
	AntigravityReading bool          `json:"antigravityReading,omitempty"`
}

// 用量到这里用红色：快要被限流了。
const planUrgent = 80

// windowLabel 按窗口长度写名字：Claude、Codex 的 5 小时和每周，Grok 的每周，Cursor 的计费周期（约一个月）。
func windowLabel(m locales.Messages, minutes int) string {
	const day = 24 * 60
	switch windowKindOf(minutes) {
	case windowPeriod:
		return m.UsageWindowPeriod()
	case window5h:
		return m.UsageWindowFiveHours()
	case windowDay:
		return m.UsageWindowDay()
	case windowWeek:
		return m.UsageWindowWeek()
	case windowMonth:
		return m.UsageWindowMonth()
	}
	if minutes >= day {
		return m.UsageWindowDays((minutes + day/2) / day)
	}
	return m.UsageWindowHours((minutes + 30) / 60)
}

// windowKind 是套餐窗口的类别，逻辑按它判断，不比较显示的文字。
type windowKind int

const (
	windowOther  windowKind = iota
	windowPeriod            // 不知道长度：本期
	window5h
	windowDay
	windowWeek
	windowMonth
)

// windowKindOf 按窗口的分钟数认出类别，各家报的长度有几分钟的出入。
func windowKindOf(minutes int) windowKind {
	const day = 24 * 60
	switch {
	case minutes == 0:
		return windowPeriod
	case minutes >= 295 && minutes <= 305:
		return window5h
	case minutes >= day-10 && minutes <= day+10:
		return windowDay
	case minutes >= 7*day-10 && minutes <= 7*day+10:
		return windowWeek
	case minutes >= 27*day && minutes <= 32*day:
		return windowMonth
	}
	return windowOther
}

// resetText 是"2 小时 15 分钟后重置"；超过一天写日期。
func resetText(l locales.Messages, at int64, now time.Time) string {
	if at == 0 {
		return ""
	}
	t := time.UnixMilli(at)
	d := t.Sub(now)
	switch {
	case d <= 0:
		return l.UsageResetDone()
	case d < time.Hour:
		return l.UsageResetInMinutes(int(d.Minutes()) + 1)
	case d < 24*time.Hour:
		h, m := int(d.Hours()), int(d.Minutes())%60
		if m == 0 {
			return l.UsageResetInHours(h)
		}
		return l.UsageResetInHoursMinutes(h, m)
	}
	return l.UsageResetAt(t.Local())
}

func percentText(p float64) string {
	return fmt.Sprintf("%.0f%%", p)
}

// shown 是界面上写的数：已用，或者切到"剩余"时的 100 减已用。快用完的判断不随切换变。
func (a *app) shown(w usage.Window) float64 {
	if a.state.UsageRemaining {
		return 100 - w.Percent
	}
	return w.Percent
}

func (a *app) shownWord(m locales.Messages) string {
	if a.state.UsageRemaining {
		return m.UsageRemaining()
	}
	return m.UsageUsed()
}

// chipPad 是状态栏里文字按钮（用量、内存、防休眠）的左右内边距。
const chipPad = 8

func (a *app) statusBarWorkspace() *workspace {
	if !a.isMainWorkspaceSelected() {
		return nil
	}
	if w := a.workspace(a.selected); w != nil && !(a.remoteHost() && a.remoteOffline()) {
		return w
	}
	return nil
}

// statusBarView 是保留式常驻底栏外壳：各区按自身最小键隔离刷新，用量/防休眠/内存变化不重建整条底栏。
func (a *app) statusBarView() {
	c := ui.Current()
	row := ui.Row().Style(
		s.Height(footHeight),
		s.Padding(0, trafficLightX-chipPad),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Overflow(s.Clip),
		s.Background(func() s.Color {
			a.sigs.track()
			_, bandBg, _ := chromeColors(a.windowOwner().state.ThemeMaterial)
			return bandBg
		}),
		s.BorderColor(func() s.Color {
			return colors(currentTheme(c)).line
		}),
		s.BorderWidth(hairline, 0, 0, 0),
	).KeepFocus()
	row.Children(func() {
		// 最左侧常用片段入口：不依赖 Git 状态，固定位于分支按钮之前，内部按信号原地响应开关/主题/语言变化。
		a.snippetsButton()

		// 左侧 Git 区（分支、日志、改动计数）：仅在工作区/分支/改动数/弹窗开关变化时重建，不被用量与内存刷脏打扰。
		type statusGitKey struct {
			wsID       string
			offline    bool
			inBar      bool
			branch     string
			branchRepo string
			baseRef    string
			ahead      int
			behind     int
			track      gitTrackKey
			logOpen    bool
			popOpen    bool
			chgTotal   int
			chgConf    int
			chgAdd     int
			chgMod     int
			chgDel     int
			chgRepos   int
			panelOpen  bool
			theme      *ui.Theme
			locale     string
		}
		ui.DynamicOn(func() statusGitKey {
			// markDirty / markFilesDirty / markStatusDirty 均会推进 statusSig，单订阅避免重复求值。
			a.sigs.statusSig().Get()
			w := a.statusBarWorkspace()
			offline := a.remoteOffline()
			inBar := !a.state.GitInTabBar
			k := statusGitKey{
				offline: offline,
				inBar:   inBar,
				theme:   currentTheme(c),
				locale:  c.Locale(),
			}
			if offline || w == nil {
				a.branchPop = nil
				return k
			}
			branch := a.gitBranch(w)
			if branch == "" {
				// 远端工作区刚切换/重扫出仓库时 git.status 尚在途，不误关已打开的分支弹窗。
				if v := a.files[w.ID]; !a.remoteHost() || v == nil || v.repos.err != "" || (v.repos.scanned && v.git.repo == "") {
					a.branchPop = nil
				}
				return k
			}
			k.wsID = w.ID
			k.branch = branch
			k.baseRef = w.BaseRef
			if !inBar {
				return k
			}
			k.logOpen = a.logPanelOpen()
			k.popOpen = a.branchPop != nil && a.branchPop.ws == w.ID
			if v := a.files[w.ID]; v != nil {
				cs := v.changesSummary()
				k.chgTotal, k.chgConf, k.chgAdd, k.chgMod, k.chgDel, k.chgRepos = cs.total, cs.conflicts, cs.added, cs.modified, cs.deleted, len(cs.repos)
				k.panelOpen = a.filesPanelOpen() && a.state.FilesPanelTab == "" && v.side == sideChanges
				if v.multiRepo() && !v.sameBranch(branch) {
					k.branchRepo = v.repoName(v.git)
				}
				if g := v.git; g != nil {
					if g.status != nil {
						k.ahead, k.behind = g.status.Ahead, g.status.Behind
					}
					k.track = a.gitTrackKeyFor(w, g)
				}
			}
			return k
		}, func(k statusGitKey) {
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			a.overBranchButton = false
			if k.offline || k.wsID == "" || !k.inBar || k.branch == "" {
				return
			}
			w := a.workspace(k.wsID)
			if w == nil {
				return
			}
			a.branchButton(w)
			toggleIconButtonSized("git-log", iconGitLog, a.withKey(L().GitLogTitle(), "gitLog"), a.logPanelOpen(), sz(24), fsBody, rRow).OnClick(func() {
				a.toggleLogPanel(w)
				a.markDirty()
			})
			a.changesButton(w)
		})

		// 中间套餐用量区：仅在展示的 agent/窗口拓扑或弹窗开关变更时重建，百分比/文案原地响应式更新。
		plan := ui.Row().Style(
			s.Grow(1),
			s.Shrink(1),
			s.MinWidth(0),
			s.Overflow(s.Clip),
			s.Align(s.Center),
			s.Dynamic(func() s.Attr {
				a.sigs.track()
				if !a.state.GitInTabBar {
					return s.Justify(s.End)
				}
				return s.Justify(s.Start)
			}),
		)
		plan.Children(func() {
			a.planButtonReactive()
		})

		// 右侧主机/手机芯片随全局结构信号更新；设备插件芯片独立订阅 deviceSig，避免 device.changed 触发整窗 markDirty。
		type statusChipsKey struct {
			rev    uint64
			theme  *ui.Theme
			locale string
		}
		ui.DynamicOn(func() statusChipsKey {
			return statusChipsKey{rev: a.sigs.track(), theme: currentTheme(c), locale: c.Locale()}
		}, func(statusChipsKey) {
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			a.hostChip()
		})
		type deviceChipShellKey struct {
			show   bool
			theme  *ui.Theme
			locale string
		}
		ui.DynamicOn(func() deviceChipShellKey {
			a.sigs.track()
			return deviceChipShellKey{
				show:   !a.remoteHost() && !a.remoteOffline() && a.hasDeviceProviderPlugin(),
				theme:  currentTheme(c),
				locale: c.Locale(),
			}
		}, func(k deviceChipShellKey) {
			if !k.show {
				a.windowOwner().pluginDev.popOpen = false
				return
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			a.pluginDeviceChip(a.statusBarWorkspace())
		})
		ui.DynamicOn(func() statusChipsKey {
			return statusChipsKey{rev: a.sigs.track(), theme: currentTheme(c), locale: c.Locale()}
		}, func(statusChipsKey) {
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			if a.loaded && !a.remoteOffline() {
				a.mobileStatusChip()
			} else {
				a.mobile.statusPopOpen = false
			}
		})

		// 内存与运行终端按钮：内部已订阅 memSig，外壳仅在可见性/浮窗开关/主题/语言变化时重建。
		type statusMemKey struct {
			show   bool
			open   bool
			theme  *ui.Theme
			locale string
		}
		ui.DynamicOn(func() statusMemKey {
			a.sigs.track()
			return statusMemKey{
				show:   a.loaded && !a.remoteOffline(),
				open:   a.mem.open,
				theme:  currentTheme(c),
				locale: c.Locale(),
			}
		}, func(k statusMemKey) {
			if !k.show {
				return
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			a.memoryButton()
		})

		// 防休眠按钮：文案与高亮色内部订阅 statusSig 原地更新，外壳仅在能力/主题/语言变化时重建。
		type statusAwakeKey struct {
			show     bool
			platform string
			has      bool
			canWrite bool
			theme    *ui.Theme
			locale   string
		}
		ui.DynamicOn(func() statusAwakeKey {
			a.sigs.statusSig().Get()
			return statusAwakeKey{
				show:     a.loaded && !a.remoteOffline(),
				platform: a.targetPlatform(),
				has:      a.daemon.Awake != nil,
				canWrite: a.request().canWrite(),
				theme:    currentTheme(c),
				locale:   c.Locale(),
			}
		}, func(k statusAwakeKey) {
			if !k.show {
				return
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			a.awakeButton()
		})
	})
}

// statusBar 保留兼容入口（供单测直接挂载指定工作区的底栏）。
func (a *app) statusBar(w *workspace) {
	c := ui.Current()
	t := currentTheme(c)
	p := colors(t)
	_, bandBg, _ := chromeColors(a.windowOwner().state.ThemeMaterial)
	st := a.daemon.Usage
	// 两头的按钮自带 chipPad 的左右内边距，文字离边 trafficLightX，和上面顶栏的图标对齐
	ui.Row().Style(s.Height(footHeight), s.Padding(0, trafficLightX-chipPad), s.NoShrink(true), s.Align(s.Center), s.Overflow(s.Clip), s.Background(bandBg), s.BorderColor(p.line), s.BorderWidth(hairline, 0, 0, 0)).KeepFocus().
		Children(func() {
			a.overBranchButton = false
			a.snippetsButton()
			offline := a.remoteOffline()
			inBar := !a.state.GitInTabBar
			switch {
			case offline || w == nil || a.gitBranch(w) == "":
				// 切到别的页面或远端断开时弹窗画不出来、也收不到点外面，不收掉的话回来又自己弹出；
				// 远端仓库已发现但首帧 git.status 仍在途时保留弹窗。
				if offline || w == nil {
					a.branchPop = nil
				} else if v := a.files[w.ID]; !a.remoteHost() || v == nil || v.repos.err != "" || (v.repos.scanned && v.git.repo == "") {
					a.branchPop = nil
				}
			case inBar:
				a.branchButton(w)
				// Git 日志浮层从终端底边滑上来，开关挨着分支
				toggleIconButtonSized("git-log", iconGitLog, a.withKey(L().GitLogTitle(), "gitLog"), a.logPanelOpen(), sz(24), fsBody, rRow).OnClick(func() {
					a.toggleLogPanel(w)
					a.markDirty()
				})
				a.changesButton(w)
			}
			// 分支在这里时用量靠右、挨着内存，否则照旧在左端；窗口窄时裁掉用量，右边的按钮不被挤出去
			plan := ui.Row().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Overflow(s.Clip), s.Align(s.Center))
			if inBar {
				plan.Style(s.Justify(s.End))
			}
			if !offline {
				plan.Children(func() { a.planButton(st) })
			}
			a.hostChip()
			a.pluginDeviceChip(w)
			if a.loaded && !offline {
				a.mobileStatusChip()
				// 终端数和内存放在一个按钮里：点开的浮窗按工作区列的就是这些终端占的内存
				a.memoryButton()
				a.awakeButton()
			} else {
				a.mobile.statusPopOpen = false
			}
		})
}

func (a *app) planShownUsages(st *planStatus) (shown []usage.Usage, hide bool) {
	if st == nil || st.Off {
		return nil, true
	}
	for _, u := range st.Usages {
		if len(u.Windows) > 0 || u.AICredits != nil || (u.Agent == "antigravity" && st.AntigravityReading && u.Account != "") {
			shown = append(shown, u)
		}
	}
	// 目标主机未安装任何 agent CLI 且无已有用量读数时，隐藏底部用量区域，不显示空的「Codex 尚未登录」或「暂无用量」。
	if a.daemon.Agents != nil && len(a.daemon.Agents) == 0 && len(shown) == 0 {
		return nil, true
	}
	codexAvailable := a.daemon.Agents == nil || slices.Contains(a.daemon.Agents, "codex")
	if codexAvailable && (st.CodexError != "" || st.CodexReading) && !slices.ContainsFunc(shown, func(u usage.Usage) bool { return u.Agent == "codex" }) {
		shown = append(shown, usage.Usage{Agent: "codex"})
	}
	if len(shown) == 0 {
		return nil, false
	}
	return sortUsages(shown, a.state.UsageOrder), false
}

func (a *app) planShapeHash(st *planStatus) (hash uint64, hide bool) {
	if st == nil || st.Off {
		return 0, true
	}
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	mixU64 := func(v uint64) {
		h ^= v
		h *= prime64
	}
	mixStr := func(s string) {
		mixU64(uint64(len(s)))
		for i := 0; i < len(s); i++ {
			h ^= uint64(s[i])
			h *= prime64
		}
	}
	count := 0
	hasCodex := false
	for i := range st.Usages {
		u := &st.Usages[i]
		if len(u.Windows) > 0 || u.AICredits != nil || (u.Agent == "antigravity" && st.AntigravityReading && u.Account != "") {
			count++
			if u.Agent == "codex" {
				hasCodex = true
			}
		}
	}
	if a.daemon.Agents != nil && len(a.daemon.Agents) == 0 && count == 0 {
		return 0, true
	}
	codexAvailable := a.daemon.Agents == nil || slices.Contains(a.daemon.Agents, "codex")
	addCodexStub := codexAvailable && (st.CodexError != "" || st.CodexReading) && !hasCodex
	if addCodexStub {
		count++
	}
	if count == 0 {
		return 1, false
	}
	mixU64(uint64(len(a.state.UsageOrder)))
	for _, ord := range a.state.UsageOrder {
		mixStr(ord)
	}
	mixU64(uint64(count))
	for i := range st.Usages {
		u := &st.Usages[i]
		if !(len(u.Windows) > 0 || u.AICredits != nil || (u.Agent == "antigravity" && st.AntigravityReading && u.Account != "")) {
			continue
		}
		mixStr(u.Agent)
		ws := headWindows(*u)
		if len(ws) == 0 && u.AICredits != nil {
			mixU64(100)
		} else {
			n := len(ws)
			if n == 0 {
				n = 1
			}
			mixU64(uint64(n))
		}
	}
	if addCodexStub {
		mixStr("codex")
		mixU64(1)
	}
	if h == 0 {
		h = 1
	}
	return h, false
}

// planButtonReactive 按用量拓扑键稳定挂载按钮结构，各窗口百分比与警示色由 statusSig 原地响应式更新。
func (a *app) planButtonReactive() {
	c := ui.Current()
	type planKey struct {
		offline bool
		hide    bool
		shape   uint64
		open    bool
		compact bool
		theme   *ui.Theme
		locale  string
	}
	ui.DynamicOn(func() planKey {
		a.sigs.statusSig().Get()
		offline := a.remoteOffline()
		if offline {
			return planKey{offline: true, hide: true, theme: currentTheme(c), locale: c.Locale()}
		}
		shape, hide := a.planShapeHash(a.daemon.Usage)
		if hide {
			a.planOpen = false
		}
		return planKey{
			hide:    hide,
			shape:   shape,
			open:    a.planOpen,
			compact: a.state.UsageCompact,
			theme:   currentTheme(c),
			locale:  c.Locale(),
		}
	}, func(k planKey) {
		if k.offline || k.hide {
			return
		}
		a.sigs.inBuild++
		defer func() { a.sigs.inBuild-- }()
		a.planButton(a.daemon.Usage)
	})
}

// lookupUsage 零分配按 agent 名直接查找最新用量快照。
func (a *app) lookupUsage(agentName string) (usage.Usage, bool) {
	st := a.daemon.Usage
	if st == nil {
		return usage.Usage{}, false
	}
	for i := range st.Usages {
		if st.Usages[i].Agent == agentName {
			return st.Usages[i], true
		}
	}
	return usage.Usage{}, false
}

// planButton 是状态栏左边的套餐用量按钮，没有读数时是一行说明。
func (a *app) planButton(st *planStatus) {
	c := ui.Current()
	t := currentTheme(c)
	p := colors(t)
	shown, hide := a.planShownUsages(st)
	if hide {
		a.planOpen = false
		return
	}
	if len(shown) == 0 {
		ui.Text(L().UsageEmpty()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(0, chipPad), s.SingleLine(true))
		return
	}
	compact := a.state.UsageCompact
	gap := float32(12)
	if compact {
		gap = 10
	}
	bg := s.Transparent
	if a.planOpen {
		bg = p.wash
	}
	b := ui.Row().Key("plan").Style(
		s.Height(sz(26)),
		s.Padding(0, chipPad),
		s.Gap(gap),
		s.Radius(rRow),
		s.Align(s.Center),
		s.NoShrink(true),
		s.Background(bg),
		s.Hover(s.Background(p.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(L().UsageTitle())
	b.Children(func() {
		for _, u := range shown {
			agentName := u.Agent
			ws := headWindows(u)
			item := ui.Row().Key(agentName).Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true))
			item.Children(func() {
				agentIcon(agentName, smallIcon())
				if len(ws) == 0 && u.AICredits != nil {
					fallbackCredits := int(u.AICredits.Remaining)
					creditsMemo := ui.NewMemo(func() int {
						a.sigs.statusSig().Get()
						if cur, ok := a.lookupUsage(agentName); ok && cur.AICredits != nil {
							return int(cur.AICredits.Remaining)
						}
						return fallbackCredits
					})
					ui.Text(func() string {
						return L().UsageAICreditBalance(creditsMemo.Get(), "")
					}).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.SingleLine(true))
					return
				}
				if len(ws) == 0 {
					ws = []usage.Window{{Unknown: true}}
				}
				type winSnap struct {
					short   string
					percent string
					compact string
					urgent  bool
				}
				type agentWinsSnap struct {
					n    int
					wins [2]winSnap
					tip  string
				}
				initWins := ws
				// 每家 agent 单一 Memo 一次性计算其展示窗口，多窗口共享同一结果，未变时跳过全部文本更新。
				agentMemo := ui.NewMemo(func() agentWinsSnap {
					a.sigs.statusSig().Get()
					cws := initWins
					if cur, ok := a.lookupUsage(agentName); ok {
						cws = headWindows(cur)
						if len(cws) == 0 {
							cws = []usage.Window{{Unknown: true}}
						}
					}
					var out agentWinsSnap
					out.n = min(len(cws), len(out.wins))
					var tipParts []string
					for j := 0; j < out.n; j++ {
						w := cws[j]
						short := windowChipShort(L(), w)
						pct := planPercent(L(), a, w)
						compactTxt := pct
						if out.n >= 2 && j == 0 && !cws[0].Unknown && !cws[1].Unknown {
							compactTxt = strings.TrimSuffix(pct, "%")
						}
						out.wins[j] = winSnap{
							short:   short,
							percent: pct,
							compact: compactTxt,
							urgent:  !w.Unknown && w.Percent >= planUrgent,
						}
						if compact {
							if short != "" {
								tipParts = append(tipParts, short+" "+pct)
							} else {
								tipParts = append(tipParts, pct)
							}
						}
					}
					if compact && len(tipParts) > 0 {
						out.tip = agentTitle(agentName) + " · " + strings.Join(tipParts, " · ")
					}
					return out
				})
				if compact {
					item.Tooltip(func() string { return agentMemo.Get().tip })
					ui.Row().Key("compact-wins").Style(s.Gap(2), s.Align(s.Center), s.NoShrink(true)).Children(func() {
						for i := range ws {
							winIdx := i
							if i > 0 {
								ui.Text("/").Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
							}
							ui.Text(func() string {
								cur := agentMemo.Get()
								if winIdx < cur.n {
									return cur.wins[winIdx].compact
								}
								return ""
							}).Style(
								s.FontSize(fsSmall),
								s.FontFeatures("tnum"),
								s.TextColor(func() s.Color {
									cur := agentMemo.Get()
									if winIdx < cur.n && cur.wins[winIdx].urgent {
										return s.Palette.Danger
									}
									return s.Palette.Text
								}),
								s.SingleLine(true),
							)
						}
					})
					return
				}
				for i := range ws {
					winIdx := i
					cell := ui.Row().Key(fmt.Sprint("w-", i)).Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true))
					if i > 0 {
						cell.Style(s.Margin(0, 0, 0, 4))
					}
					cell.Children(func() {
						ui.Text(func() string {
							cur := agentMemo.Get()
							if winIdx < cur.n {
								return cur.wins[winIdx].short
							}
							return ""
						}).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
						ui.Text(func() string {
							cur := agentMemo.Get()
							if winIdx < cur.n {
								return cur.wins[winIdx].percent
							}
							return ""
						}).Style(
							s.FontSize(fsSmall),
							s.FontFeatures("tnum"),
							s.TextColor(func() s.Color {
								cur := agentMemo.Get()
								if winIdx < cur.n && cur.wins[winIdx].urgent {
									return s.Palette.Danger
								}
								return s.Palette.Text
							}),
							s.SingleLine(true),
						)
					})
				}
			})
		}
	})
	openSig := ptrSignal(&a.planOpen, func() {
		if a.planOpen {
			a.planScroll = ui.ScrollState{}
		}
		a.markDirty()
	})
	b.OnClick(func() {
		openSig.Set(!a.planOpen)
	})
	ui.Popover(b, openSig, func(panel ui.Element) {
		a.reactiveOn((*appSignals).statusSig, func() {
			curShown, _ := a.planShownUsages(a.daemon.Usage)
			a.planPanel(curShown)
		})
	})
}

// planWindows 是这一家要显示的窗口。Cursor 有分池时照它的控制台和 Magpie 只列两池：
// 总的 totalPercentUsed 按 Auto 池折算，远低于两池，和它们并排看着像算错了。
func planWindows(u usage.Usage) []usage.Window {
	if u.Agent == "codex" || u.Agent == "antigravity" {
		ws := slices.Clone(u.Windows)
		for i, w := range ws {
			if w.ResetsAt > 0 && w.ResetsAt <= time.Now().UnixMilli() {
				ws[i].Unknown = true
			}
		}
		return ws
	}
	if u.Agent != "grok" {
		return u.Windows
	}
	var pools []usage.Window
	for _, w := range u.Windows {
		if w.Name != "" {
			pools = append(pools, w)
		}
	}
	if len(pools) == 0 {
		return u.Windows
	}
	return pools
}

// headWindow 是状态栏里代表这一家的窗口：总额度里有 5 小时就是它；
// Cursor 优先展示自家的 Auto 池（Cursor 模型），没有时再回退到其余池；
// 其余只有分池时取用得最多的一池，否则是第一个。
// Claude 的套餐都有 5 小时窗口，读数里没有就是这个窗口里还没用过，照样写 5 小时，不换成每周。
func headWindow(u usage.Usage) usage.Window {
	ws := planWindows(u)
	for _, w := range ws {
		if w.Name == "" && windowKindOf(w.Minutes) == window5h {
			return w
		}
	}
	if u.Agent == "claude" {
		return usage.Window{Minutes: 300}
	}
	if len(ws) == 0 {
		return usage.Window{Unknown: true}
	}
	if u.Agent == "grok" {
		for _, w := range ws {
			if w.Name == "Auto" {
				return w
			}
		}
	}
	head := ws[0]
	if head.Name != "" {
		for _, w := range ws {
			if w.Percent > head.Percent {
				head = w
			}
		}
	}
	return head
}

// shortLongWindows 从同一组窗口里按「短期（天/5h）在前、长期（周/月）在后」挑出最多两个窗口。
func shortLongWindows(ws []usage.Window) []usage.Window {
	var shortW, longW *usage.Window
	for i := range ws {
		w := &ws[i]
		switch windowKindOf(w.Minutes) {
		case windowDay:
			// 天和 5h 同属短期槽，若同时存在优先展示天
			if shortW == nil || windowKindOf(shortW.Minutes) != windowDay {
				shortW = w
			}
		case window5h:
			if shortW == nil {
				shortW = w
			}
		case windowWeek:
			if longW == nil || windowKindOf(longW.Minutes) != windowWeek {
				longW = w
			}
		case windowMonth:
			if longW == nil {
				longW = w
			}
		}
	}
	var out []usage.Window
	if shortW != nil {
		out = append(out, *shortW)
	}
	if longW != nil {
		out = append(out, *longW)
	}
	return out
}

// grokPoolWindows 从 Grok（cursor.com 账号）分池里按「Grok 模型（Auto）在前、其他模型（API）在后」挑出两档。
func grokPoolWindows(ws []usage.Window) []usage.Window {
	var autoW, apiW *usage.Window
	for i := range ws {
		w := &ws[i]
		switch w.Name {
		case "Auto":
			if autoW == nil {
				autoW = w
			}
		case "API":
			if apiW == nil {
				apiW = w
			}
		}
	}
	var out []usage.Window
	if autoW != nil {
		out = append(out, *autoW)
	}
	if apiW != nil {
		out = append(out, *apiW)
	}
	return out
}

// headWindows 是状态栏里代表这一家的窗口列表：
//   - Antigravity 只取主力模型池，按「短期（天/5h）在前、长期（周/月）在后」并排展示最多两个窗口，不展示三方额外池；
//   - Codex、Claude 取总额度（不含命名分池），同样按「短期在前、长期在后」并排展示，避免 5h 为 0% 时掩盖已满的周额度；
//   - Grok（cursor.com 账号）有分池时并排展示 Grok 模型（Auto）和其他模型（API）两档，无分池时维持单窗；
//   - 其余 agent 维持单窗。
func headWindows(u usage.Usage) []usage.Window {
	switch u.Agent {
	case "antigravity":
		primary := antigravityPrimaryWindows(planWindows(u))
		if len(primary) == 0 {
			return nil
		}
		if out := shortLongWindows(primary); len(out) > 0 {
			return out
		}
		return []usage.Window{primary[0]}
	case "codex", "claude":
		var total []usage.Window
		for _, w := range planWindows(u) {
			if w.Name == "" {
				total = append(total, w)
			}
		}
		out := shortLongWindows(total)
		if u.Agent == "claude" {
			hasShort := len(out) > 0 && (windowKindOf(out[0].Minutes) == window5h || windowKindOf(out[0].Minutes) == windowDay)
			if !hasShort {
				// Claude 的套餐都有 5 小时窗口，读数里未返回时仍补上 5h 0%，与周额度并排展示。
				out = append([]usage.Window{{Minutes: 300}}, out...)
			}
		}
		if len(out) > 0 {
			return out
		}
		return []usage.Window{headWindow(u)}
	case "grok":
		if pools := grokPoolWindows(planWindows(u)); len(pools) > 0 {
			return pools
		}
		return []usage.Window{headWindow(u)}
	default:
		if len(u.Windows) == 0 && u.AICredits != nil {
			return nil
		}
		return []usage.Window{headWindow(u)}
	}
}

// antigravityPrimaryWindows 从 Antigravity 的多个模型组里挑出主力组（Gemini Models），排除三方额外池（3p-* / Claude & GPT）。
func antigravityPrimaryWindows(ws []usage.Window) []usage.Window {
	var byID []usage.Window
	for _, w := range ws {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(w.QuotaID)), "gemini") {
			byID = append(byID, w)
		}
	}
	if len(byID) > 0 {
		return byID
	}
	var byName []usage.Window
	for _, w := range ws {
		if strings.Contains(strings.ToLower(w.Name), "gemini") && !isAntigravityExtraWindow(w) {
			byName = append(byName, w)
		}
	}
	if len(byName) > 0 {
		return byName
	}
	for _, g := range groupAntigravityWindows(ws) {
		var keep []usage.Window
		for _, w := range g.windows {
			if !isAntigravityExtraWindow(w) {
				keep = append(keep, w)
			}
		}
		if len(keep) > 0 {
			return keep
		}
	}
	return nil
}

func isAntigravityExtraWindow(w usage.Window) bool {
	id := strings.ToLower(strings.TrimSpace(w.QuotaID))
	if strings.HasPrefix(id, "3p") {
		return true
	}
	name := strings.ToLower(w.Name)
	return strings.Contains(name, "claude") || strings.Contains(name, "gpt")
}

// grokPools 是 Grok（cursor.com 账号）两池的叫法：Auto 池含 Grok/Composer/Auto，API 池是其余模型。
var grokPools = map[string]func(locales.Messages) string{"Auto": locales.Messages.UsageGrokModels, "API": locales.Messages.UsageOtherModels}

// grokPoolsShort 是状态栏摘要里 Grok 两池的紧凑简称。
var grokPoolsShort = map[string]func(locales.Messages) string{"Auto": locales.Messages.UsageGrokModelsShort, "API": locales.Messages.UsageOtherModelsShort}

// windowName 是详情里窗口的名字：分池带上池名，"Fable 每周"；Cursor 的两池只写池名，重置时间在同一行。
func windowName(m locales.Messages, w usage.Window) string {
	if w.Name == "" {
		return windowLabel(m, w.Minutes)
	}
	if n, ok := grokPools[w.Name]; ok {
		return n(m)
	}
	return m.UsageNamedWindow(w.Name, windowLabel(m, w.Minutes))
}

// money 把美分写成 $12.34。
func money(cents float64) string {
	return fmt.Sprintf("$%.2f", cents/100)
}

// planFacts 是详情里窗口下面的几行：用量金额、用量分布、重置卡和积分。
// 和整家的读数不是同一份的，后面写上是多久前的。
func planFacts(m locales.Messages, u usage.Usage) []string {
	stale := func(at int64) string {
		if at > 0 && u.UpdatedAt-at > int64(10*time.Minute/time.Millisecond) {
			return m.UsageStaleReading(agoInline(m, time.UnixMilli(at)))
		}
		return ""
	}
	var out []string
	if od := u.OnDemand; od != nil {
		line := m.UsageOnDemand(money(od.Used), stale(od.At))
		if od.Limit > 0 {
			line = m.UsageOnDemandLimited(money(od.Used), money(od.Limit), stale(od.At))
		}
		out = append(out, line)
	}
	if sh := u.Shares; sh != nil && len(sh.Items) > 0 {
		var parts []string
		for _, it := range sh.Items {
			parts = append(parts, fmt.Sprintf("%s %.0f%%", it.Name, it.Percent))
		}
		out = append(out, m.UsageShares(strings.Join(parts, m.UsageListSeparator()), stale(sh.At)))
	}
	if rs := u.Resets; rs != nil {
		line := m.UsageResetCards(rs.Count, stale(rs.At))
		if rs.Count > 0 && rs.ExpiresAt > 0 {
			line = m.UsageResetCardsExpiring(rs.Count, m.AppDate(time.UnixMilli(rs.ExpiresAt).Local()), stale(rs.At))
		}
		out = append(out, line)
	}
	if credits := u.AICredits; credits != nil {
		out = append(out, m.UsageAICreditBalance(int(credits.Remaining), stale(credits.At)))
	}
	return out
}

// windowChipShort 是状态栏摘要里单个窗口的简称：Grok 分池写池简称，其余写窗口时长简称。
func windowChipShort(m locales.Messages, w usage.Window) string {
	if n, ok := grokPoolsShort[w.Name]; ok {
		return n(m)
	}
	return windowShort(m, w.Minutes)
}

// windowShort 是状态栏里的窗口名，比 windowLabel 短。
func windowShort(m locales.Messages, minutes int) string {
	switch windowKindOf(minutes) {
	case window5h:
		return "5h"
	case windowDay:
		return m.UsageWindowDayShort()
	case windowWeek:
		return m.UsageWindowWeekShort()
	case windowMonth:
		return m.UsageWindowMonthShort()
	}
	return windowLabel(m, minutes)
}

// planBar 是进度条：画已用或剩余的那一段，快用完时是红色。
func (a *app) planBar(w usage.Window) {
	c := ui.Current()
	const height = 5
	t := currentTheme(c)
	fill := s.Palette.Accent
	if !w.Unknown && w.Percent >= planUrgent {
		fill = s.Palette.Danger
	}
	v := a.shown(w)
	if w.Unknown {
		v = 0
	}
	bar := ui.Box().Style(s.Height(height), s.Radius(full(height)), s.Background(colors(t).fill), s.NoShrink(true), s.Grow(1))
	bar.Children(func() {
		if v > 0 {
			ui.Box().Style(s.Height(height), s.Radius(full(height)), s.Width(s.Percent(float32(max(v, 3)))), s.Background(fill))
		}
	})
}

type usageDrag struct{ agent string }

// sortUsages 按用户记住的顺序排列各家用量；没在列表里的新 agent 保持原有顺序排在后面。
func sortUsages(us []usage.Usage, order []string) []usage.Usage {
	out := slices.Clone(us)
	if len(order) == 0 || len(out) < 2 {
		return out
	}
	rank := func(ag string) int {
		if i := slices.Index(order, ag); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(out, func(a, b usage.Usage) int { return rank(a.Agent) - rank(b.Agent) })
	return out
}

func usageIndex(us []usage.Usage, agent string) int {
	return slices.IndexFunc(us, func(u usage.Usage) bool { return u.Agent == agent })
}

func moveUsage(existing []string, us []usage.Usage, from, to string) []string {
	// 以现有完整顺序为底，再补齐当前可见的 agent，避免在部分可见（远端主机或禁用部分 agent）时拖动丢失其余 agent 的排序。
	order := slices.Clone(existing)
	for _, u := range us {
		if !slices.Contains(order, u.Agent) {
			order = append(order, u.Agent)
		}
	}
	return moveID(order, from, to)
}

func (a *app) reorderableUsage(e ui.Element, us []usage.Usage, agent string) {
	dragging := ui.NewSignal(false)
	e.Drag(usageDrag{agent}).OnDragging(func(on bool) { dragging.Set(on) })
	e.Style(ui.LiveOpacity(func() float32 {
		if dragging.Get() {
			return 0.4
		}
		return 1
	}))
	var dropOver, dropAfter bool
	e.OnDragOver(func(d usageDrag, over bool) {
		if d.agent == agent {
			return
		}
		dropOver = over
		dropAfter = usageIndex(us, d.agent) < usageIndex(us, agent)
		e.Repaint()
	})
	accent := s.Palette.Accent
	e.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if !dropOver {
			return
		}
		y := r.Y
		if dropAfter {
			y = r.Y + r.H - dropMarkWidth
		}
		p.Fill(ui.Rect{X: r.X, Y: y, W: r.W, H: dropMarkWidth}, accent, full(dropMarkWidth))
	})
	e.OnDrop(func(d usageDrag, _ ui.Point) {
		dropOver = false
		if d.agent != agent {
			a.state.UsageOrder = moveUsage(a.state.UsageOrder, us, d.agent, agent)
			a.saveState()
			a.markStatusDirty()
		}
	})
}

// planPanel 是点开状态栏的详情：各家的套餐、所有窗口的进度和重置时间、读数时间，顶上切换已用还是剩余。
func (a *app) planPanel(us []usage.Usage) {
	c := ui.Current()
	t := currentTheme(c)
	now := time.Now()
	us = sortUsages(us, a.state.UsageOrder)
	// 打开的浮层也补查，不能靠后台更新恰好触发重建；失败时同样等一分钟再试。
	ui.OnCleanup(c.After(time.Minute, a.markStatusDirty))
	if st := a.daemon.Usage; a.c != nil && a.request().canWrite() && st != nil && !st.CodexOff && !slices.Contains(a.disabled, "codex") && (a.daemon.Agents == nil || slices.Contains(a.daemon.Agents, "codex")) && !a.planBusy && time.Since(a.planAutoAt) >= time.Minute {
		a.planAutoAt = now
		a.refreshPlanQuery(L(), map[string]any{"agent": "codex", "force": false})
	}
	// 浮窗至少和底下整排一样宽，面板跟着撑满
	ui.Column().Style(s.MinWidth(420), s.Grow(1), s.AlignSelf(s.Stretch), s.Gap(12), s.Padding(8, usagePanelPadH, 6, usagePanelPadH)).Children(func() {
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			titleText(L().UsageTitle(), fsTitle).Style(s.Grow(1))
			pressable(toggleIconButtonSized("plan-compact", iconCompact, L().UsageCompactLabel(), a.state.UsageCompact, buttonBox(), iconSize, rControl)).OnClick(func() {
				a.state.UsageCompact = !a.state.UsageCompact
				a.saveState()
				a.markStatusDirty()
			})
			// 查询进行中按钮换成转圈
			if a.planBusy {
				ui.Row().Key("plan-refreshing").Style(s.Width(buttonBox()), s.Height(buttonBox()), s.NoShrink(true), s.Justify(s.Center), s.Align(s.Center)).
					Tooltip(L().UsageRefreshing()).Children(func() { hexSpinner(iconSize, s.Palette.TextMuted, L().UsageRefreshing()) })
			} else if a.request().canWrite() {
				pressable(iconButtonSized(iconRefresh, L().UsageRefreshTip(), buttonBox(), iconSize)).OnClick(func() {
					a.refreshPlan(L())
					a.markStatusDirty()
				})
			}
			sel := 0
			if a.state.UsageRemaining {
				sel = 1
			}
			segmented(&sel, L().UsageDisplayLabel(), L().UsageUsed(), L().UsageRemaining()).OnChange(func() {
				a.state.UsageRemaining = sel == 1
				a.saveState()
				a.markStatusDirty()
			})
		})
		// 百分比一列按最长的写法定宽（英文的 Remaining 比中文长），各行的进度条一样长
		pctText := func(pct float64) string { return L().UsageShownPercent(a.shownWord(L()), percentText(pct)) }
		pctW, _ := measureSpans(0, ui.Span{Text: pctText(100), Style: s.FontSize(fsSmall)})
		pctW = max(sz(64), pctW+2)
		// 滚动区扩到 Popover 外框边缘让滚动条贴边，内部再缩回对齐顶栏并给滚动条留出间距；
		// 分组间留白归进各自内边距，消除拖动经过分隔线时的空白死区，也让落点线正好落在分隔线上。
		edge := usagePanelPadH + t.Space(1)
		ui.ScrollView().TrackScroll(&a.planScroll).Style(s.MaxHeight(planScrollMaxHeight()), s.Margin(-4, -edge, -4, -edge)).Children(func() {
			ui.Column().Style(s.Padding(0, edge)).Children(func() {
				for i, u := range us {
					if i > 0 {
						hline()
					}
					topPad, bottomPad := float32(12), float32(12)
					if i == 0 {
						topPad = 4
					}
					if i == len(us)-1 {
						bottomPad = 4
					}
					sec := ui.Column().Key(u.Agent).Style(s.Padding(topPad, 0, bottomPad, 0), s.Gap(8))
					sec.Children(func() {
						ui.Column().Style(s.Gap(2)).Children(func() {
							ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								agentTile(u.Agent, smallIcon())
								ui.Text(agentTitle(u.Agent)).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)), s.NoShrink(true))
								if u.Plan != "" {
									ui.Text(strings.Replace(u.Plan, "/mo", L().UsagePerMonth(), 1)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1))
								}
								ui.Spacer()
								// 刷新状态占用读数时间的位置，避免临时加行使底部浮层上下跳动。
								if (u.Agent == "codex" && a.daemon.Usage != nil && a.daemon.Usage.CodexReading) ||
									(u.Agent == "antigravity" && a.daemon.Usage != nil && a.daemon.Usage.AntigravityReading) {
									ui.Text(L().UsageRefreshing()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
								} else if u.UpdatedAt > 0 {
									ui.Text(planReadingAge(L(), u, now)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true)).
										Tooltip(L().UsageReadAt(L().AppDateTime(time.UnixMilli(u.UpdatedAt).Local())))
								}
							})
							if u.Account != "" {
								ui.Text(u.Account).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true)).Tooltip(u.Account)
							}
						})
						if u.Agent == "codex" {
							if st := a.daemon.Usage; st != nil {
								switch {
								case st.CodexError != "":
									ui.Text(L().UsageQueryFailed(errtext.Message(st.CodexError))).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
								case st.CodexOff:
									ui.Text(L().UsageQueryDisabled()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
								}
							}
						}
						renderWindow := func(key string, w usage.Window, name string) {
							color := s.Palette.Text
							if !w.Unknown && w.Percent >= planUrgent {
								color = s.Palette.Danger
							}
							// 一个窗口一行：名称、进度条、百分比、重置时间
							ui.Row().Key(key).Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.Text(name).Style(s.FontSize(fsSmall), s.Width(planNameWidth()), s.NoShrink(true), s.SingleLine(true)).Tooltip(name)
								a.planBar(w)
								ui.Text(planWindowPercent(L(), a, w)).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(color), s.Width(pctW), s.NoShrink(true), s.TextAlign(s.End), s.SingleLine(true))
								ui.Text(planResetText(L(), w, now)).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.Width(sz(138)), s.NoShrink(true), s.TextAlign(s.End), s.SingleLine(true))
							})
							// 分池和总额度不是同一份读数（Claude 的 Fable 只在用户看 /usage 时更新）
							if w.At > 0 && u.UpdatedAt-w.At > int64(10*time.Minute/time.Millisecond) {
								ui.Text(L().UsageReadingAge(agoInline(L(), time.UnixMilli(w.At)))).Key(key+"-at").
									Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Margin(-4, 0, 0, planNameWidth()+8)) // 和上一行的名称列之后对齐
							}
						}
						ws := planWindows(u)
						if u.Agent == "antigravity" {
							// Antigravity 的池名较长且同一模型组含每周、5 小时等多个窗口，按组单列小标题，窗口行对齐到公共名称列。
							for gi, g := range groupAntigravityWindows(ws) {
								col := ui.Column().Key(fmt.Sprint("group-", gi)).Style(s.Gap(usageGroupGap))
								if gi > 0 {
									col.Style(s.Margin(usageGroupTopMargin, 0, 0, 0))
								}
								col.Children(func() {
									if g.name != "" {
										ui.Text(g.name).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted), s.SingleLine(true)).Tooltip(g.name)
									}
									for j, w := range g.windows {
										renderWindow(fmt.Sprint(gi, "-", j), w, windowLabel(L(), w.Minutes))
									}
								})
							}
						} else {
							for j, w := range ws {
								renderWindow(fmt.Sprint(j), w, windowName(L(), w))
							}
						}
						facts := planFacts(L(), u)
						if u.Agent == "antigravity" {
							if len(facts) > 1 {
								for _, f := range facts[:len(facts)-1] {
									ui.Text(f).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted))
								}
							}
							ui.Row().Key("credit-activity").Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								if len(facts) > 0 {
									ui.Text(facts[len(facts)-1]).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1))
									ui.Spacer()
								}
								link := ui.ButtonBase().Key("credit-activity-link").Style(
									s.Gap(usageLinkGap),
									s.Padding(usageLinkPadV, usageLinkPadH),
									s.Radius(rSmall),
									s.Align(s.Center),
									s.NoShrink(true),
									s.Background(s.Transparent),
									s.Hover(s.Background(colors(t).wash)),
									hoverColorTransition,
								).Label(L().UsageAICreditActivity())
								if len(facts) > 0 {
									link.Style(s.Margin(0, -usageLinkPadH, 0, 0))
								} else {
									link.Style(s.Margin(0, 0, 0, -usageLinkPadH))
								}
								link.Children(func() {
									ui.Text(L().UsageAICreditActivity()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent), s.SingleLine(true))
									ui.Icon(iconOpen).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent))
								})
								pressable(link).OnClick(func() {
									c.OpenURL("https://one.google.com/ai/activity")
								})
							})
						} else {
							for _, f := range facts {
								ui.Text(f).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted))
							}
						}
					})
					a.reorderableUsage(sec, us, u.Agent)
				}
			})
		})
		ui.Text(L().UsageRefreshNote()).
			Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5), s.Padding(2, 0, 0, 0))
	})
}

// refreshPlan 让常驻进程马上向各家取一次用量，做完才回（Codex、Cursor 要联网，最长半分钟）。
func (a *app) refreshPlan(m locales.Messages) {
	a.planAutoAt = time.Now()
	a.refreshPlanQuery(m, nil)
}

func (a *app) refreshPlanQuery(m locales.Messages, params map[string]any) {
	r := a.request()
	if a.planBusy || !r.canWrite() {
		return
	}
	a.planBusy = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		var st planStatus
		var err error
		if r.client != nil && r.client.Desktop != nil {
			err = r.client.Call(ctx, "usage.refresh", params, &st)
		} else {
			err = a.c.Call(ctx, "usage.refresh", params, &st)
		}
		mark := a.markStatusDirty
		if err != nil {
			mark = a.markDirty
		}
		a.updateScoped(mark, func() {
			a.planBusy = false
			if !r.current() {
				return
			}
			var re *rpc.Error
			switch {
			case errors.As(err, &re) && re.Code == rpc.CodeUnknown:
				a.err = m.UsageOldDaemonError()
			case err != nil:
				a.err = m.UsageRefreshError(errtext.Text(err))
			default:
				a.daemon.Usage = &st
			}
		})
	}()
}

// planSettings 控制 Cursor 用量和 Codex 在线额度查询，本地会话读数仍可更新。
func (a *app) planSettings() {
	st := a.daemon.Usage
	settingsCard(L().UsageTitle(), "", func() {
		if st == nil {
			ui.Text(L().UsageDaemonRequired()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted))
			return
		}
		onSig := ui.NewSignal(!st.Off)
		settingsRow(L().UsageShowLabel(), func() {
			ui.Switch(onSig, "").Key("usage-show").Label(L().UsageShowLabel()).OnChange(func() {
				a.setUsageQuery("off", onSig.Peek())
			})
		})
		if st.Off {
			return
		}
		compactSig := ui.NewSignal(a.state.UsageCompact)
		settingsRow(L().UsageCompactLabel(), func() {
			ui.Switch(compactSig, "").Key("usage-compact").Label(L().UsageCompactLabel()).OnChange(func() {
				a.state.UsageCompact = compactSig.Peek()
				a.saveState()
				a.markStatusDirty()
			})
		})
		// 上面关掉的 agent 常驻进程不查，它的查询开关也不列
		grokSig, codexSig := ui.NewSignal(!st.CursorOff), ui.NewSignal(!st.CodexOff)
		if !slices.Contains(a.disabled, "grok") {
			settingsRow(L().UsageGrokQuery(), func() {
				ui.Switch(grokSig, "").Key("usage-grok").Label(L().UsageGrokQuery()).OnChange(func() {
					a.setUsageQuery("cursorOff", grokSig.Peek())
				})
			})
		}
		if !slices.Contains(a.disabled, "codex") {
			settingsRow(L().UsageCodexQuery(), func() {
				ui.Switch(codexSig, "").Key("usage-codex").Label(L().UsageCodexQuery()).OnChange(func() {
					a.setUsageQuery("codexOff", codexSig.Peek())
				})
			})
		}
	})
}

func (a *app) setUsageQuery(key string, on bool) {
	go func() {
		if a.call("usage.set", map[string]any{key: !on}, nil, 5*time.Second) == nil {
			a.refresh()
		}
	}()
}

// planWindowGroup 是 Antigravity 详情里按模型池合并的一组窗口。
type planWindowGroup struct {
	name    string
	windows []usage.Window
}

func groupAntigravityWindows(ws []usage.Window) []planWindowGroup {
	var groups []planWindowGroup
	index := map[string]int{}
	for _, w := range ws {
		if w.Name != "" {
			if i, ok := index[w.Name]; ok {
				groups[i].windows = append(groups[i].windows, w)
				continue
			}
			index[w.Name] = len(groups)
		}
		groups = append(groups, planWindowGroup{name: w.Name, windows: []usage.Window{w}})
	}
	return groups
}

// planNameWidth 是用量窗口一行里名称列的宽度。
func planNameWidth() float32 { return sz(84) }

// planPercent 在过期窗口不再暗示剩余或已用百分比，状态栏用紧凑的占位。
func planPercent(m locales.Messages, a *app, w usage.Window) string {
	if w.Unknown {
		return m.UsageUnknownShort()
	}
	return percentText(a.shown(w))
}

func planWindowPercent(m locales.Messages, a *app, w usage.Window) string {
	if w.Unknown {
		return m.UsageAwaitingUpdate()
	}
	return m.UsageShownPercent(a.shownWord(m), percentText(a.shown(w)))
}

func planResetText(m locales.Messages, w usage.Window, now time.Time) string {
	if w.Unknown {
		return ""
	}
	return resetText(m, w.ResetsAt, now)
}

func planReadingAge(m locales.Messages, u usage.Usage, now time.Time) string {
	if u.UpdatedAt == 0 {
		return ""
	}
	age := ago(m, time.UnixMilli(u.UpdatedAt))
	if u.Agent == "codex" && now.Sub(time.UnixMilli(u.UpdatedAt)) > 5*time.Minute {
		return m.UsageOutdated(age)
	}
	return age
}
