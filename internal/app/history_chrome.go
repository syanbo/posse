package app

import (
	"cmp"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/locales"
)

// historyChromeSpec 描述只读历史视图的顶部与底部停靠栏元数据与动作，
// 供全局历史页（融合 40pt 顶栏）、工作区历史标签与休眠固定会话预览三处共用。
type historyChromeSpec struct {
	key             string
	detail          *historyDetail
	session         history.Session
	cwd             string
	parked          bool
	running         bool
	canWrite        bool
	primaryLabel    string
	primaryTip      string
	onPrimary       func()
	destructiveText string
	destructiveIcon *ui.SVG
	onDestructive   func()
	scroll          *ui.ScrollState
	infoOpen        *bool
}

// historyTerminalLive 结合当前内存中的工作区终端表判断历史记录关联终端是否仍在运行。
func (a *app) historyTerminalLive(termID string) bool {
	if termID == "" {
		return false
	}
	if !a.loaded && len(a.workspaces) == 0 {
		return true
	}
	w, t := a.findTerminal(termID)
	return w != nil && t != nil && t.Running && !t.Parked
}

func (a *app) buildHistoryDetailSpec(key string, d *historyDetail, scroll *ui.ScrollState, infoOpen *bool, onSwitchTerminal, onResumed func()) historyChromeSpec {
	m := L()
	s := d.Session
	ide := history.IsCursorIDEChat(s.Path)
	supported := slices.Contains(agent.Known, s.Agent)
	canWrite := a.request().canWrite()
	running := a.historyTerminalLive(d.Terminal)

	spec := historyChromeSpec{
		key:      key,
		detail:   d,
		session:  s,
		cwd:      s.Cwd,
		running:  running,
		canWrite: canWrite,
		scroll:   scroll,
		infoOpen: infoOpen,
	}

	if running {
		spec.primaryLabel = m.HistorySwitchToTerminal()
		spec.onPrimary = func() {
			if w, _ := a.findTerminal(d.Terminal); w != nil {
				if onSwitchTerminal != nil {
					onSwitchTerminal()
				}
				a.openTerminal(w.ID, d.Terminal)
				a.markDirty()
			}
		}
	} else if canWrite && supported && !ide {
		spec.primaryLabel = m.HistoryContinueInPosse()
		spec.primaryTip = m.HistoryDockResumeHint()
		spec.onPrimary = func() {
			a.resumeSessionWith(L(), s, onResumed)
			a.markDirty()
		}
	}

	if canWrite && supported && !running {
		spec.destructiveText = m.CommonMoveToTrash()
		if ide || history.IsOpenCodeChat(s.Path) {
			spec.destructiveText = m.CommonDelete()
		}
		spec.destructiveIcon = iconTrash
		spec.onDestructive = func() {
			a.askTrashSession(L(), d)
			a.markDirty()
		}
	}
	return spec
}

func (a *app) buildParkedPreviewSpec(w *workspace, term terminalInfo, d *historyDetail, cwd string, scroll *ui.ScrollState, infoOpen *bool) historyChromeSpec {
	m := L()
	canWrite := a.request().canWrite() && a.supportsPin()
	s := history.Session{Agent: term.Agent, ID: sessionID(term), Cwd: cwd}
	if d != nil {
		s = d.Session
	}
	spec := historyChromeSpec{
		key:      "parked:" + term.ID,
		detail:   d,
		session:  s,
		cwd:      cwd,
		parked:   true,
		canWrite: canWrite,
		scroll:   scroll,
		infoOpen: infoOpen,
	}
	if canWrite {
		spec.primaryLabel = m.HistoryWakeAndContinue()
		spec.primaryTip = m.HistoryDockParked()
		spec.onPrimary = func() {
			a.openParked(w.ID, term)
			a.markDirty()
		}
		spec.destructiveText = m.TabUnpin()
		spec.destructiveIcon = iconPin
		spec.onDestructive = func() {
			go a.request().pinTerminal(term.ID, false, false)
		}
	}
	return spec
}

func historyContextSummary(m locales.Messages, d *historyDetail) string {
	if d == nil || d.Context == nil || (d.Context.Used <= 0 && d.Context.Window <= 0) {
		return ""
	}
	if d.Context.Window <= 0 {
		return m.HistoryContextTokens(d.Context.Used)
	}
	return m.HistoryContext(d.Context.Percent())
}

// historyInfoContextText 返回 ⓘ 详情浮卡上下文行的纯数值文本（剥掉「上下文 / Context」前缀，避免与左侧标签重复）。
func historyInfoContextText(m locales.Messages, ctx *history.Context) string {
	if ctx == nil || (ctx.Used <= 0 && ctx.Window <= 0) {
		return ""
	}
	if ctx.Window <= 0 {
		return strings.TrimSpace(strings.TrimPrefix(m.HistoryContextTokens(ctx.Used), m.HistoryInfoContext()))
	}
	return strconv.Itoa(ctx.Percent()) + "%"
}

// historyCompactDir 把深层路径压缩成简短目录名供顶栏/微信息行展示（完整路径保留在悬停提示与 ⓘ 详情浮卡里）。
func historyCompactDir(cwd string) string {
	s := shortPath(cwd)
	if len([]rune(s)) <= 28 {
		return s
	}
	base := filepath.Base(strings.TrimRight(cwd, "/\\"))
	if base == "" || base == "." || base == "/" {
		return s
	}
	return "…/" + base
}

func historyBandSummary(m locales.Messages, s history.Session, cwd string) string {
	var parts []string
	if model := sessionModelLabel(m, s); model != "" {
		parts = append(parts, model)
	}
	if cwd != "" {
		parts = append(parts, historyCompactDir(cwd))
	}
	if s.Branch != "" {
		parts = append(parts, s.Branch)
	}
	return strings.Join(parts, " · ")
}

// historyBandContent 渲染全局历史页 C1 融合 40pt 顶栏：左侧图标/标题 + 精简等宽副信息，右侧 ⓘ / 查找 / ··· / 关闭。
func (a *app) historyBandContent(d *historyDetail, scroll *ui.ScrollState, infoOpen *bool) {
	_, p := curPalette()
	m := L()
	s := d.Session
	if len(d.ChatMessages) > 0 && scroll != nil {
		d.ensureChatView(a, scroll)
	}
	spec := a.buildHistoryDetailSpec("global:"+sessionKey(s), d, scroll, infoOpen, nil, nil)
	label := cmp.Or(oneLine(s.Title), s.ID, m.HistoryTitle())

	agentTile(s.Agent, iconSize)
	titleText(label, fsTitle).Style(style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Selectable().Tooltip(label)
	if sub := historyBandSummary(m, s, s.Cwd); sub != "" {
		historyBandSep(p)
		tip := sub
		if s.Cwd != "" {
			tip = strings.Replace(sub, historyCompactDir(s.Cwd), shortPath(s.Cwd), 1)
		}
		smallText(sub, p.faint, style.Font(monoFont), style.SingleLine(true), style.Shrink(3), style.MaxWidth(340), style.MinWidth(0)).Tooltip(tip)
	}
	ui.Spacer()
	a.historyHeaderActions(spec)
	historyBandSep(p)
	a.closeBoardButton()
}

func historyBandSep(p palette) {
	ui.Box().Style(
		style.Width(hairline),
		style.Height(13),
		style.Background(p.line),
		style.Margin(0, 2),
		style.NoShrink(true),
	)
}

// historyMicroHeader 渲染工作区历史标签与休眠固定会话预览顶部的 C1 居中 760px 微信息行：
// 不画通栏横线，仅在消息列表向下滚过 8pt 后在版心底边绘制 1px 轻分割线。
func (a *app) historyMicroHeader(spec historyChromeSpec) {
	_, p := curPalette()
	m := L()
	s := spec.session
	if spec.detail != nil && len(spec.detail.ChatMessages) > 0 && spec.scroll != nil {
		spec.detail.ensureChatView(a, spec.scroll)
	}

	ui.Box().Style(
		style.Width(style.Fill),
		style.Background(p.card),
		style.Padding(6, 0, 2, 0),
		style.NoShrink(true),
	).Children(func() {
		a.transcriptColumn(func() {
			row := ui.Row().Key("hist-micro-hdr-"+spec.key).Style(
				style.Width(style.Fill),
				style.Height(sz(28)),
				style.Gap(8),
				style.Align(style.Center),
			)
			if spec.scroll != nil {
				scroll := spec.scroll
				ui.Watch(func() bool { return scroll.Y() > 8 }, func(_, _ bool) {
					row.Repaint()
				})
				row.DrawOver(func(pr *ui.Painter, r ui.Rect) {
					if scroll.PeekY() <= 8 || r.W <= 0 || r.H <= 0 {
						return
					}
					pr.Fill(ui.Rect{X: r.X, Y: r.Y + r.H - hairline, W: r.W, H: hairline}, pr.Theme().Resolve(p.line), 0)
				})
			}
			row.Children(func() {
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(8), style.Align(style.Center)).Children(func() {
					lead := sessionModelLabel(m, s)
					leadTip := sessionModelTip(m, s)
					if lead == "" {
						lead = agentTitle(s.Agent)
					}
					if lead != "" {
						el := smallText(lead, style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
						el.Tooltip(cmp.Or(leadTip, lead))
					}
					if spec.cwd != "" {
						a.cwdLinkText(spec.cwd, historyCompactDir(spec.cwd))()
					}
					var stats []string
					if msgCount := historyDetailMessageCount(spec.detail, s); spec.detail != nil && msgCount > 0 {
						stats = append(stats, m.HistoryMessageCount(msgCount))
					}
					if ctxText := historyContextSummary(m, spec.detail); ctxText != "" {
						stats = append(stats, ctxText)
					}
					if len(stats) > 0 {
						smallText(strings.Join(stats, " · "), p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true), style.Shrink(2), style.MinWidth(0))
					}
				})
				a.historyHeaderActions(spec)
			})
		})
	})
}

// historyToggleIconButton 绘制带开关态与无障碍 Checked 语义的轻图标按钮；
// 接受显式 pal 以便在 DynamicOn 渲染回调内使用而不产生 UntrackedRead。
func historyToggleIconButton(key string, icon *ui.SVG, label string, on bool, pal palette) ui.Element {
	box := compactBox()
	b := ui.Box().Key(key).Style(
		style.Width(box),
		style.Height(box),
		style.Radius(box/4),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Tooltip(label).Checked(on)
	if on {
		b.Style(style.Background(pal.tint), style.TextColor(style.Palette.Accent))
	} else {
		b.Style(
			style.Background(style.Transparent),
			style.TextColor(style.Palette.TextMuted),
			style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
		)
	}
	pressable(b)
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(smallIcon())) })
	return b
}

// historyHeaderActions 渲染历史头部的轻操作组：ⓘ 会话详情浮卡、🔍 页内查找与 ··· 低频动作菜单。
func (a *app) historyHeaderActions(spec historyChromeSpec) {
	c := ui.Current()
	_, p := curPalette()
	m := L()
	s := spec.session
	ide := history.IsCursorIDEChat(s.Path)
	supported := slices.Contains(agent.Known, s.Agent)
	resumeCmd := ""
	if spec.detail != nil && supported && !ide {
		resumeCmd = resumeCommand(s)
	}

	ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		// 1. ⓘ 会话详情浮卡（浮层体内包一层 a.reactive 追踪主题/语言与目录状态，避免 UntrackedRead）
		if spec.infoOpen != nil {
			openSig := ptrSignal(spec.infoOpen, a.markDirty)
			infoBtn := historyToggleIconButton("hist-info-"+spec.key, iconInfo, m.HistorySessionInfo(), *spec.infoOpen, p)
			infoBtn.OnClick(func() {
				openSig.Set(!*spec.infoOpen)
			})
			ui.Popover(infoBtn, openSig, func(_ ui.Element) {
				a.reactive(func() {
					a.historyInfoPopover(spec)
				})
			})
		}

		// 2. 🔍 页内查找（结构化对话视图可用；tip 含实时快捷键，渲染体不裸读窗口信号）
		if spec.detail != nil && len(spec.detail.ChatMessages) > 0 && spec.detail.chatView != nil {
			cv := spec.detail.chatView
			type findBtnKey struct {
				open  bool
				theme *ui.Theme
				tip   string
			}
			ui.DynamicOn(func() findBtnKey {
				a.sigs.track()
				open := cv.findOpen
				if cv.findOpenSig != nil {
					open = cv.findOpenSig.Get()
				}
				return findBtnKey{
					open:  open,
					theme: currentTheme(c),
					tip:   L().HistoryFindInSession(a.keyText("editor.find")),
				}
			}, func(k findBtnKey) {
				pal := colors(k.theme)
				btn := historyToggleIconButton("hist-find-"+spec.key, iconSearch, k.tip, k.open, pal)
				btn.OnClick(func() {
					if cv.findOpen {
						a.closeChatFind(cv)
					} else {
						a.openChatFind(cv)
					}
				})
			})
		}

		// 3. ··· 溢出菜单（收纳复制恢复命令、复制交接、打开目录、删除/移到废纸篓/取消固定）
		canOpenDir := spec.cwd != "" && !a.remoteHost()
		hasMore := resumeCmd != "" || spec.detail != nil || canOpenDir || (spec.onDestructive != nil && spec.destructiveText != "")
		if hasMore {
			more := iconButtonSized(iconMore, m.HistoryMoreActions(), compactBox(), smallIcon()).Key("hist-more-" + spec.key)
			menuButtonKey(more, "hist-more-menu-"+spec.key, func(pm *popMenu) {
				if resumeCmd != "" {
					if pm.Item(m.HistoryCopyResumeCommand()).Icon(iconCopy).Chosen() {
						c.WriteClipboard(resumeCmd)
					}
				}
				if spec.detail != nil {
					if pm.Item(m.HistoryCopyHandoff()).Icon(iconCopy).Chosen() {
						c.WriteClipboard(handoffText(s))
					}
				}
				if canOpenDir {
					if pm.Item(m.CommonOpenInFinder()).Icon(iconFolder).Chosen() {
						if err := mygo.Shell.OpenPath(spec.cwd); err != nil {
							a.err = errtext.Text(err)
							a.markDirty()
						}
					}
				}
				if spec.onDestructive != nil && spec.destructiveText != "" {
					if len(pm.items) > 0 {
						pm.Separator()
					}
					if pm.Item(spec.destructiveText).Icon(spec.destructiveIcon).Danger().Chosen() {
						spec.onDestructive()
					}
				}
			})
		}
	})
}

func (a *app) historyInfoPopover(spec historyChromeSpec) {
	_, p := curPalette()
	m := L()
	s := spec.session

	ui.Column().Key("hist-info-card-"+spec.key).Style(style.Width(sz(284)), style.Padding(12), style.Gap(8)).Children(func() {
		smallText(m.HistorySessionInfo(), p.faint, style.FontWeight(style.Weight(fwMedium)))
		hline()
		ui.Column().Style(style.Gap(6)).Children(func() {
			if ag := agentTitle(s.Agent); ag != "" {
				historyInfoRow(m.HistoryInfoAgent(), func() {
					smallText(ag, style.Palette.Text, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
				})
			}
			if model := sessionModelLabel(m, s); model != "" {
				historyInfoRow(m.HistoryInfoModel(), func() {
					el := smallText(model, style.Palette.Text, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					el.Tooltip(cmp.Or(sessionModelTip(m, s), model))
				})
			}
			if spec.cwd != "" {
				historyInfoRow(m.HistoryInfoDir(), func() {
					a.cwdLink(spec.cwd)()
				})
			}
			if s.Branch != "" {
				historyInfoRow(m.HistoryInfoBranch(), func() {
					smallText(s.Branch, style.Palette.Text, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(s.Branch)
				})
			}
			if spec.detail != nil {
				historyInfoRow(m.HistoryInfoMessages(), func() {
					smallText(m.HistoryMessageCount(historyDetailMessageCount(spec.detail, s)), style.Palette.Text, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
				})
			}
			if spec.detail != nil && spec.detail.Context != nil {
				if val := historyInfoContextText(m, spec.detail.Context); val != "" {
					ctx := spec.detail.Context
					historyInfoRow(m.HistoryInfoContext(), func() {
						el := smallText(val, style.Palette.Text, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
						if ctx.Window > 0 {
							el.Tooltip(m.HistoryContextTip(ctx.Used, ctx.Window))
						}
					})
				}
			}
			if !s.UpdatedAt.IsZero() {
				historyInfoRow(m.HistoryInfoUpdated(), func() {
					smallText(m.AppDateTime(s.UpdatedAt.Local()), style.Palette.Text, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
				})
			}
		})
	})
}

func historyInfoRow(label string, value func()) {
	_, p := curPalette()
	ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
		smallText(label, p.faint, style.NoShrink(true))
		ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Justify(style.End), style.Align(style.Center), style.Overflow(style.Clip)).Children(value)
	})
}

func (a *app) copyHistoryResumeCmd(c *ui.Context, key, cmd string) {
	if c == nil || cmd == "" {
		return
	}
	c.WriteClipboard(cmd)
	if a.history.copiedSig == nil {
		a.history.copiedSig = ui.NewSignal("")
	}
	if a.history.copiedStop != nil {
		a.history.copiedStop()
		a.history.copiedStop = nil
	}
	a.history.copiedSig.Set(key)
	a.history.copiedStop = c.After(1500*time.Millisecond, func() {
		a.history.copiedStop = nil
		if a.history.copiedSig != nil && a.history.copiedSig.Peek() == key {
			a.history.copiedSig.Set("")
		}
	})
}

func (a *app) cancelHistoryCopiedTimer() {
	if a.history.copiedStop != nil {
		a.history.copiedStop()
		a.history.copiedStop = nil
	}
	if a.history.copiedSig != nil && a.history.copiedSig.Peek() != "" {
		a.history.copiedSig.Set("")
	}
}

// historyResumeDock 渲染底部 760px 居中续聊停靠卡，与活跃会话 B 面 Composer 保持同一表面与圆角语言。
func (a *app) historyResumeDock(spec historyChromeSpec) {
	c := ui.Current()
	_, p := curPalette()
	m := L()
	s := spec.session
	ide := history.IsCursorIDEChat(s.Path)
	supported := slices.Contains(agent.Known, s.Agent)
	resumeCmd := ""
	if spec.detail != nil && supported && !ide {
		resumeCmd = resumeCommand(s)
	}
	if a.history.copiedSig == nil {
		a.history.copiedSig = ui.NewSignal("")
	}

	dotCol := p.faint
	var primaryNote string
	switch {
	case spec.running:
		dotCol = p.sage
		if !s.UpdatedAt.IsZero() {
			primaryNote = m.HistoryDockRunning(m.AppDateTime(s.UpdatedAt.Local()))
		} else {
			primaryNote = m.HistoryDockRunningNoTime()
		}
	case spec.parked:
		dotCol = p.honey
		if spec.canWrite {
			primaryNote = m.HistoryDockParked()
		} else {
			primaryNote = m.HistoryDockParkedReadOnly()
		}
	default:
		if !s.UpdatedAt.IsZero() {
			primaryNote = m.HistoryDockArchived(m.AppDateTime(s.UpdatedAt.Local()))
		} else {
			primaryNote = m.HistoryDockArchivedNoTime()
		}
	}

	var subParts []string
	if spec.detail == nil {
		if ag := agentTitle(s.Agent); ag != "" {
			subParts = append(subParts, ag)
		}
		if spec.cwd != "" {
			subParts = append(subParts, shortPath(spec.cwd))
		}
	} else {
		if spec.parked {
			if model := sessionModelLabel(m, s); model != "" {
				subParts = append(subParts, model)
			}
		}
		if msgCount := historyDetailMessageCount(spec.detail, s); msgCount > 0 {
			subParts = append(subParts, m.HistoryMessageCount(msgCount))
		}
		if ctxText := historyContextSummary(m, spec.detail); ctxText != "" {
			subParts = append(subParts, ctxText)
		}
		if !spec.parked && !spec.running && spec.primaryLabel != "" {
			subParts = append(subParts, m.HistoryDockResumeHint())
		}
	}
	subNote := strings.Join(subParts, " · ")

	ui.Box().Style(
		style.Width(style.Fill),
		style.Background(p.card),
		style.Padding(6, 0, 12, 0),
		style.NoShrink(true),
	).Children(func() {
		a.transcriptColumn(func() {
			card := ui.Row().Key("hist-dock-"+spec.key).Style(
				style.Width(style.Fill),
				style.Padding(8, 12, 8, 16),
				style.Gap(12),
				style.Align(style.Center),
			)
			chatComposerCardSurface(card)
			card.Children(func() {
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Box().Style(
						style.Width(7),
						style.Height(7),
						style.Radius(full(7)),
						style.Background(dotCol),
						style.NoShrink(true),
					)
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(primaryNote).Style(
							style.FontSize(fsBody),
							style.FontWeight(style.Weight(fwMedium)),
							style.TextColor(style.Palette.Text),
							style.SingleLine(true),
						)
						if subNote != "" {
							smallText(subNote, p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true))
						}
					})
				})
				if resumeCmd != "" || (spec.primaryLabel != "" && spec.onPrimary != nil) {
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
						if resumeCmd != "" {
							copyKey := spec.key
							cmdText := resumeCmd
							type copyBtnKey struct {
								copied bool
								theme  *ui.Theme
								label  string
								tip    string
							}
							ui.DynamicOn(func() copyBtnKey {
								copied := a.history.copiedSig.Get() == copyKey
								msg := L()
								lbl := msg.HistoryResumeCmdShort()
								if copied {
									lbl = msg.ChatActionCopied()
								}
								return copyBtnKey{
									copied: copied,
									theme:  currentTheme(c),
									label:  lbl,
									tip:    msg.HistoryCopyResumeCommand() + "\n" + cmdText,
								}
							}, func(k copyBtnKey) {
								pal := colors(k.theme)
								ic, fg := iconCopy, style.Palette.TextMuted
								if k.copied {
									ic, fg = iconCheck, pal.sage
								}
								pressable(historyDockGhostPill(ic, k.label, fg, pal)).
									Key("hist-dock-copy-" + copyKey).
									Tooltip(k.tip).
									OnClick(func() {
										a.copyHistoryResumeCmd(c, copyKey, cmdText)
									})
							})
						}
						if spec.primaryLabel != "" && spec.onPrimary != nil {
							ic := iconPlay
							if spec.running {
								ic = iconTerminal
							}
							btn := pressable(historyDockPrimaryPill(ic, spec.primaryLabel)).Key("hist-dock-primary-" + spec.key)
							if spec.primaryTip != "" {
								btn.Tooltip(spec.primaryTip)
							}
							btn.OnClick(spec.onPrimary)
						}
					})
				}
			})
		})
	})
}

func historyDetailMessageCount(d *historyDetail, s history.Session) int {
	if d != nil && d.MessageCount > 0 {
		return d.MessageCount
	}
	if s.Messages > 0 {
		return s.Messages
	}
	if d != nil {
		return len(d.Messages)
	}
	return 0
}

func historyDockGhostPill(ic *ui.SVG, label string, fg style.Color, p palette) ui.Element {
	h := sz(28)
	return styledButton(label, styledButtonSpec{
		height:    h,
		radius:    full(h),
		fontSize:  fsSmall,
		pad:       style.Padding(0, 12, 0, 8),
		bg:        style.Transparent,
		hoverBg:   p.wash,
		icon:      ic,
		iconGap:   5,
		iconColor: fg,
		textColor: fg,
		extra: []style.Attr{
			style.BorderWidth(hairline),
			style.BorderColor(p.line),
		},
	})
}

func historyDockPrimaryPill(ic *ui.SVG, label string) ui.Element {
	_, p := curPalette()
	h := sz(30)
	return styledButton(label, styledButtonSpec{
		height:    h,
		radius:    full(h),
		fontSize:  fsSmall,
		pad:       style.Padding(0, 16, 0, 12),
		bg:        style.Palette.Accent,
		hoverBg:   style.Palette.AccentHover,
		icon:      ic,
		iconGap:   5,
		iconColor: style.Palette.AccentText,
		textColor: style.Palette.AccentText,
		extra:     accentButtonAttrs(p),
	})
}
