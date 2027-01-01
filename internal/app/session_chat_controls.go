package app

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/aibrands"
	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/locales"
)

type chatFooterPopKind uint8

const (
	chatPopNone chatFooterPopKind = iota
	chatPopModel
	chatPopEffort
	chatPopPerm
	chatPopContext
)

const chatModelOptimisticTTL = 15 * time.Second

func (cv *sessionCardView) ensureFooterSignals() {
	if cv.comp.popSig == nil {
		cv.comp.popSig = ui.NewSignal(chatPopNone)
	}
	if cv.comp.ctxSig == nil {
		cv.comp.ctxSig = ui.NewSignal(uint64(1))
	}
	if cv.comp.modelQuerySig == nil {
		cv.comp.modelQuerySig = ui.NewSignal("")
	}
}

func (cv *sessionCardView) setFooterPop(kind chatFooterPopKind) {
	cv.ensureFooterSignals()
	if cv.comp.openPop == kind {
		return
	}
	cv.comp.openPop = kind
	cv.comp.popAnimated = false
	if kind != chatPopModel {
		cv.comp.modelQuery = ""
		cv.comp.modelQuerySig.Set("")
	}
	cv.comp.popSig.Set(kind)
	cv.bumpComp()
}

func (cv *sessionCardView) closeFooterPop() {
	cv.setFooterPop(chatPopNone)
}

// dismissFooterPopOutside 处理点击浮层外部收起：记录被收起的种类与时间，
// 防止点击同一锚点按钮时 PointerPress 先触发 OnPressOutside、紧随的 OnClick 又把它立刻重开。
func (cv *sessionCardView) dismissFooterPopOutside(kind chatFooterPopKind) {
	if cv.comp.openPop != kind {
		return
	}
	cv.comp.popDismissedKind = kind
	cv.comp.popDismissedAt = time.Now()
	cv.closeFooterPop()
}

// toggleFooterPop 在点击底栏锚点按钮时切换对应浮层：同锚点二次点击收起，跨锚点一次点击直接切换。
func (cv *sessionCardView) toggleFooterPop(kind chatFooterPopKind) (opened bool) {
	if cv.comp.openPop == kind {
		cv.comp.popDismissedKind = chatPopNone
		cv.closeFooterPop()
		return false
	}
	if cv.comp.popDismissedKind == kind && time.Since(cv.comp.popDismissedAt) < 250*time.Millisecond {
		cv.comp.popDismissedKind = chatPopNone
		return false
	}
	cv.comp.popDismissedKind = chatPopNone
	cv.setFooterPop(kind)
	return true
}

func (cv *sessionCardView) bumpCtx() {
	cv.ensureFooterSignals()
	cv.comp.ctxSig.Update(func(n uint64) uint64 { return n + 1 })
}

func (cv *sessionCardView) cancelPendingModelTimer() {
	if cv.comp.pendingStop != nil {
		cv.comp.pendingStop()
		cv.comp.pendingStop = nil
	}
}

func (a *app) setChatPendingModel(cv *sessionCardView, model, effort string) {
	if cv == nil {
		return
	}
	cv.cancelPendingModelTimer()
	if model != "" {
		cv.comp.pendingModel = model
	}
	if effort != "" {
		cv.comp.pendingEffort = effort
	}
	cv.comp.pendingUntil = time.Now().Add(chatModelOptimisticTTL)
	cv.bumpComp()
	if c := a.uiContext(); c != nil {
		cv.comp.pendingStop = c.After(chatModelOptimisticTTL, func() {
			cv.comp.pendingStop = nil
			cv.comp.pendingModel = ""
			cv.comp.pendingEffort = ""
			cv.comp.pendingUntil = time.Time{}
			cv.bumpComp()
		})
	}
}

func (a *app) chatSessionAgent(termID string, cv *sessionCardView) string {
	if cv != nil && cv.usingChatStore() {
		if st := cv.store.State(); st.Agent != "" {
			return agent.NormalizeName(st.Agent)
		} else if st.Meta != nil && st.Meta.Agent != "" {
			return agent.NormalizeName(st.Meta.Agent)
		}
	}
	if _, t := a.findTerminal(termID); t != nil && t.Agent != "" {
		return agent.NormalizeName(t.Agent)
	}
	return ""
}

// resolveChatModelAndEffort 合并实时 Meta、15s 乐观切换态与启动默认，返回当前生效的模型 ID、展示名、思考深度与可用档位列表。
func (a *app) resolveChatModelAndEffort(termID string, cv *sessionCardView) (ag, modelID, modelLabel, effort string, list agent.ModelList, efforts []string) {
	ag = a.chatSessionAgent(termID, cv)
	if ag == "" {
		return
	}
	if a.modelCatalogs != nil {
		list = a.modelCatalogs[ag]
	}
	if cv != nil && cv.usingChatStore() {
		if meta := cv.store.State().Meta; meta != nil {
			modelID = strings.TrimSpace(meta.Model)
			effort = strings.ToLower(strings.TrimSpace(meta.Effort))
		}
	}
	if modelID == "" {
		if pref, ok := a.state.AgentLaunch[ag]; ok && pref.Model != "" {
			modelID = strings.TrimSpace(pref.Model)
			if effort == "" {
				effort = strings.ToLower(strings.TrimSpace(pref.Effort))
			}
		}
	}
	if modelID == "" && list.DefaultModel != "" {
		modelID = list.DefaultModel
	}
	if effort == "" && list.DefaultEffort != "" {
		effort = list.DefaultEffort
	}

	// 应用 15s 乐观切换态，远端实际同步后自动消除。
	if cv != nil && !cv.comp.pendingUntil.IsZero() && time.Now().Before(cv.comp.pendingUntil) {
		if pm := cv.comp.pendingModel; pm != "" {
			if modelID != "" && chatModelMatches(list, modelID, pm) {
				cv.comp.pendingModel = ""
			} else {
				modelID = pm
			}
		}
		if pe := cv.comp.pendingEffort; pe != "" {
			if strings.EqualFold(effort, pe) {
				cv.comp.pendingEffort = ""
			} else {
				effort = pe
			}
		}
	} else if cv != nil && (cv.comp.pendingModel != "" || cv.comp.pendingEffort != "") {
		cv.comp.pendingModel = ""
		cv.comp.pendingEffort = ""
		cv.comp.pendingUntil = time.Time{}
	}

	if opt := agent.FindDisplayModel(list, modelID); opt != nil {
		modelID = opt.ID
		modelLabel = cmp.Or(opt.Label, opt.ID)
		if len(opt.Efforts) > 0 {
			efforts = slices.Clone(opt.Efforts)
		}
	} else if modelID != "" {
		modelLabel = modelID
	}
	if spec, ok := agent.SwitchSpecFor(ag); ok && spec.SupportsEffort {
		if len(efforts) == 0 {
			if len(list.Efforts) > 0 {
				efforts = slices.Clone(list.Efforts)
			} else {
				efforts = slices.Clone(spec.DefaultEfforts)
			}
		}
		if ag == "claude" && !slices.Contains(efforts, "auto") {
			efforts = append(efforts, "auto")
		}
	}
	return ag, modelID, modelLabel, effort, list, efforts
}

func chatModelMatches(list agent.ModelList, cur, pending string) bool {
	if strings.EqualFold(strings.TrimSpace(cur), strings.TrimSpace(pending)) {
		return true
	}
	optCur := agent.FindDisplayModel(list, cur)
	optPend := agent.FindDisplayModel(list, pending)
	return optCur != nil && optPend != nil && strings.EqualFold(optCur.ID, optPend.ID)
}

func chatEffortDisplay(m locales.Messages, ef string) string {
	switch strings.ToLower(strings.TrimSpace(ef)) {
	case "auto":
		return m.ChatEffortAuto()
	default:
		return effortLabel(m, ef)
	}
}

// sendChatSlashControl 向活跃对话终端发送单行控制斜杠命令（/model、/effort、/compact），不产生普通用户气泡。
func (a *app) sendChatSlashControl(termID string, cv *sessionCardView, cmd string, onSuccess func(), onDone func()) {
	if cv == nil || !cv.usingChatStore() || strings.TrimSpace(cmd) == "" {
		if onDone != nil {
			onDone()
		}
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		if onDone != nil {
			onDone()
		}
		return
	}
	cv.dismissEndedBGTasks(a)
	expectedSID := cv.store.State().SessionID
	if expectedSID == "" {
		if _, t := a.findTerminal(termID); t != nil {
			expectedSID = sessionID(*t)
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 15*time.Second)
		defer cancel()
		_, err := r.client.SessionChatSend(ctx, rpc.SessionChatSendParams{
			Terminal:          termID,
			Text:              cmd,
			Enter:             true,
			ExpectedSessionID: expectedSID,
		})
		a.updateScoped(nil, func() {
			if onDone != nil {
				onDone()
			}
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			if err != nil {
				cv.comp.err = errtext.Text(err)
				cv.bumpComp()
				return
			}
			cv.comp.err = ""
			if onSuccess != nil {
				onSuccess()
			}
			cv.bumpComp()
		})
	}()
}

// --- 1. 模型选择器芯片与可搜索浮层

// chatAnchoredFooterPop 用稳定外层行承接浮层锚点，避免芯片因流式状态或 token 变化重建时销毁已展开浮层。
func chatAnchoredFooterPop(visible func() bool, anchorAttr style.Attr, chip func(), open func() bool, mount func(ui.Element)) {
	ui.Show(visible, func() {
		anchor := ui.Row().Style(anchorAttr)
		anchor.Children(chip)
		ui.DynamicOn(open, func(on bool) {
			if on {
				mount(anchor)
			}
		})
	})
}

func (a *app) chatModelPicker(c *ui.Context, termID string, cv *sessionCardView) {
	cv.ensureFooterSignals()
	anchor := ui.Row().Style(style.Shrink(1), style.MinWidth(0))
	anchor.Children(func() { a.chatModelChip(c, termID, cv) })
	type popKey struct {
		open   bool
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() popKey {
		return popKey{cv.comp.popSig.Get() == chatPopModel, currentTheme(c), c.Locale()}
	}, func(k popKey) {
		if k.open {
			a.mountChatModelPopover(c, anchor, termID, cv, k.theme, locales.In(k.locale))
		}
	})
}

func (a *app) chatModelChip(c *ui.Context, termID string, cv *sessionCardView) {
	type modelChipKey struct {
		ag         string
		modelID    string
		modelLabel string
		canWrite   bool
		busy       bool
		sending    bool
		open       bool
		theme      *ui.Theme
		locale     string
	}
	ui.DynamicOn(func() modelChipKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		ag, mid, mlbl, _, _, _ := a.resolveChatModelAndEffort(termID, cv)
		return modelChipKey{
			ag:         ag,
			modelID:    mid,
			modelLabel: mlbl,
			canWrite:   a.request().canWrite(),
			busy:       a.chatTerminalTurnActive(termID),
			sending:    cv.comp.sending,
			open:       cv.comp.popSig.Get() == chatPopModel,
			theme:      currentTheme(c),
			locale:     c.Locale(),
		}
	}, func(k modelChipKey) {
		p := colors(k.theme)
		m := locales.In(k.locale)
		label := cmp.Or(k.modelLabel, m.ChatModelChipUnknown())
		disabled := !k.canWrite || k.busy || k.sending

		bg := style.Transparent
		if k.open {
			bg = p.wash
		}
		btn := ui.Row().Key("chat-model-chip").Style(
			style.Gap(4),
			style.Height(compactBox()),
			style.Padding(0, 6),
			style.Radius(rRow),
			style.Align(style.Center),
			style.Background(bg),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
			style.Shrink(1),
			style.MinWidth(0),
		).Role(ui.RoleButton).Label(label)
		if disabled {
			if k.busy {
				btn.Tooltip(m.ChatModelBusyHint())
			} else if !k.canWrite {
				btn.Tooltip(m.ChatComposerReadOnly())
			}
		} else if k.modelID != "" {
			btn.Tooltip(k.modelID)
		}
		pressable(btn)
		btn.Children(func() {
			fg := style.Palette.TextMuted
			if k.open {
				fg = style.Palette.Text
			} else if disabled {
				fg = p.faint
			}
			smallText(label, fg, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
			styledIcon(iconDown, fsSmall, p.faint)
		})
		btn.OnClick(func() {
			if cv.toggleFooterPop(chatPopModel) {
				a.closeSnippets()
				if k.ag != "" {
					a.ensureAgentModels(k.ag, false)
				}
			}
		})
	})
}

func (a *app) mountChatModelPopover(c *ui.Context, anchor ui.Element, termID string, cv *sessionCardView, th *ui.Theme, m locales.Messages) {
	ui.AttachTo(anchor, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: 4}, func(panel ui.Element) {
		panel.Key("chat-model-popover").Role(ui.RolePopup).Style(style.Cursor(style.CursorDefault))
		floatingOnceReactive(panel, &cv.comp.popAnimated).Style(
			style.Width(chatModelPopoverWidth()),
			style.Padding(6),
			style.Gap(6),
		)
		dismiss := func() {
			if cv.comp.openPop == chatPopModel {
				cv.closeFooterPop()
			}
		}
		panel.OnPressOutside(func() { cv.dismissFooterPopOutside(chatPopModel) })
		panel.OverlayShortcut(0, ui.KeyEscape, dismiss)
		panel.OnShortcut(0, ui.KeyEscape, dismiss)

		ag := a.chatSessionAgent(termID, cv)
		spec, _ := agent.SwitchSpecFor(ag)
		p := colors(th)

		pickModel := func(optID, optLabel string) {
			if optID == "" || !spec.SupportsModel || spec.ModelCommand == nil {
				return
			}
			if !a.request().canWrite() || a.chatTerminalTurnActive(termID) || cv.comp.sending {
				return
			}
			_, _, _, curEffort, _, _ := a.resolveChatModelAndEffort(termID, cv)
			cmd := spec.ModelCommand(optID, curEffort)
			if cmd == "" {
				return
			}
			cv.closeFooterPop()
			a.sendChatSlashControl(termID, cv, cmd, func() {
				a.setChatPendingModel(cv, optID, "")
			}, nil)
		}

		panel.Children(func() {
			// 1. 顶部标题 / 搜索行（非 TerminalOnly 引擎提供即时过滤与刷新）
			if spec.SupportsModel {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
						in := fieldBox(cv.comp.modelQuerySig, &cv.comp.modelQuery, m.LaunchSearchModels(agentTitle(ag)), 0, 0, true, nil, nil)
						in.OnSubmit(func() {
							q := strings.TrimSpace(cv.comp.modelQuery)
							if q == "" {
								return
							}
							list := a.modelCatalogs[ag]
							filtered, _ := filterChatModels(list, q)
							for _, opt := range filtered {
								if agent.OptionMatchesID(opt, q) || strings.EqualFold(opt.Label, q) {
									pickModel(opt.ID, opt.Label)
									return
								}
							}
							if len(filtered) > 0 {
								pickModel(filtered[0].ID, filtered[0].Label)
							} else {
								pickModel(q, q)
							}
						})
					})
					ui.Dynamic(func() {
						a.sigs.track()
						if a.modelLoading[ag] {
							ui.Box().Style(style.Width(compactBox()), style.Height(compactBox()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
								hexSpinner(smallIcon(), style.Palette.TextMuted, "")
							})
						} else {
							pressable(iconButtonSized(iconRefresh, m.CommonRefresh(), compactBox(), smallIcon())).Key("chat-model-refresh").OnClick(func() {
								a.ensureAgentModels(ag, true)
							})
						}
					})
				})
			} else {
				ui.Column().Style(style.Padding(4, 6), style.Gap(4)).Children(func() {
					smallText(m.ChatModelSection(), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)))
					smallText(m.ChatModelTerminalOnlyHint(), style.Palette.TextMuted)
				})
			}

			// 2. 模型滚动列表
			if spec.SupportsModel {
				ui.ScrollView().Key("chat-model-scroll").Style(style.MaxHeight(chatModelListMaxH())).Children(func() {
					ui.Dynamic(func() {
						a.sigs.track()
						a.sigs.cardViewSig().Get()
						cv.compSig.Get()
						q := strings.TrimSpace(cv.comp.modelQuerySig.Get())
						_, curID, _, _, list, _ := a.resolveChatModelAndEffort(termID, cv)
						loading := a.modelLoading[ag]
						disabled := !a.request().canWrite() || a.chatTerminalTurnActive(termID) || cv.comp.sending
						filtered, exactMatch := filterChatModels(list, q)
						_, p := curPalette()
						ml := L()

						ui.Column().Style(style.Gap(2)).Children(func() {
							if disabled && a.chatTerminalTurnActive(termID) {
								ui.Row().Style(style.Padding(4, 6)).Children(func() {
									smallText(ml.ChatModelBusyHint(), p.honey)
								})
							}
							for _, opt := range filtered {
								opt := opt
								selected := curID != "" && agent.OptionMatchesID(opt, curID)
								brand, _ := aibrands.MatchModel(ag, opt.ID, opt.Label)
								rowBg := style.Transparent
								if selected {
									rowBg = p.tint
								}
								row := ui.Row().Key("chat-model-opt-"+opt.ID).Style(
									style.Padding(6, 8),
									style.Gap(8),
									style.Radius(rRow),
									style.Align(style.Center),
									style.Background(rowBg),
									style.Hover(style.Background(p.wash)),
									hoverColorTransition,
								).Role(ui.RoleButton).Label(cmp.Or(opt.Label, opt.ID))
								if disabled {
									row.Disabled(true)
								} else {
									row.OnClick(func() { pickModel(opt.ID, opt.Label) })
								}
								row.Children(func() {
									if brand.Slug != "" {
										drawAIBrandModelIcon(brand.Slug, fsSmall, style.Palette.TextMuted)
									}
									ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
										fg := style.Palette.Text
										if selected {
											fg = style.Palette.Accent
										}
										smallText(cmp.Or(opt.Label, opt.ID), fg, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
										if opt.Description != "" {
											smallText(opt.Description, p.faint, style.SingleLine(true))
										}
									})
									if selected {
										styledIcon(iconCheck, fsSmall, style.Palette.Accent)
									}
								})
							}
							if q != "" && !exactMatch {
								qCopy := q
								row := ui.Row().Key("chat-model-custom").Style(
									style.Padding(6, 8),
									style.Gap(8),
									style.Radius(rRow),
									style.Align(style.Center),
									style.Hover(style.Background(p.wash)),
									hoverColorTransition,
								).Role(ui.RoleButton).Label(ml.LaunchUseCustomModel(qCopy))
								if disabled {
									row.Disabled(true)
								} else {
									row.OnClick(func() { pickModel(qCopy, qCopy) })
								}
								row.Children(func() {
									smallText(ml.LaunchUseCustomModel(qCopy), style.Palette.Text, style.SingleLine(true), style.Grow(1))
								})
							}
							if loading && len(filtered) == 0 {
								ui.Row().Style(style.Padding(8, 8), style.Gap(6), style.Align(style.Center)).Children(func() {
									hexSpinner(smallIcon(), style.Palette.Accent, "")
									smallText(ml.CommonLoading(), style.Palette.TextMuted)
								})
							} else if list.Error != "" && len(filtered) == 0 {
								ui.Row().Style(style.Padding(6, 8), style.Gap(6), style.Align(style.Center)).Children(func() {
									smallText(ml.LaunchLoadModelsError(), style.Palette.TextMuted, style.Grow(1), style.SingleLine(true))
									pressable(textButton(ml.CommonRetry())).OnClick(func() {
										a.ensureAgentModels(ag, true)
									})
								})
							}
						})
					})
				})
			}

			// 3. 底部快捷入口：切回终端自行切换
			hline()
			termBtn := ui.Row().Key("chat-model-open-term").Style(
				style.Padding(6, 8),
				style.Gap(6),
				style.Radius(rRow),
				style.Align(style.Center),
				style.Hover(style.Background(p.wash)),
				hoverColorTransition,
			).Role(ui.RoleButton).Label(m.ChatSwitchModelInTerminal())
			termBtn.Children(func() {
				styledIcon(iconTerminal, fsSmall, style.Palette.TextMuted)
				smallText(m.ChatSwitchModelInTerminal(), style.Palette.TextMuted, style.Grow(1), style.SingleLine(true))
			})
			termBtn.OnClick(func() {
				cv.closeFooterPop()
				a.setCardMode(termID, false)
			})
		})
	})
}

func filterChatModels(list agent.ModelList, rawQuery string) (filtered []agent.ModelOption, exactMatch bool) {
	q := strings.TrimSpace(rawQuery)
	lowQ := strings.ToLower(q)
	for _, opt := range agent.DisplayModels(list) {
		if lowQ == "" ||
			strings.Contains(strings.ToLower(opt.Label), lowQ) ||
			strings.Contains(strings.ToLower(opt.ID), lowQ) ||
			slices.ContainsFunc(opt.Aliases, func(al string) bool { return strings.Contains(strings.ToLower(al), lowQ) }) {
			filtered = append(filtered, opt)
		}
		if lowQ != "" && (agent.OptionMatchesID(opt, q) || strings.EqualFold(opt.Label, q)) {
			exactMatch = true
		}
	}
	return filtered, exactMatch
}

// --- 2. 思考深度选择器芯片与浮层

func (a *app) chatEffortPicker(c *ui.Context, termID string, cv *sessionCardView) {
	cv.ensureFooterSignals()
	chatAnchoredFooterPop(func() bool {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		ag, mid, _, _, _, efforts := a.resolveChatModelAndEffort(termID, cv)
		spec, ok := agent.SwitchSpecFor(ag)
		return ok && spec.SupportsEffort && len(efforts) > 0 && (!spec.CombinedEffort || mid != "")
	}, style.NoShrink(true), func() { a.chatEffortChip(c, termID, cv) }, func() bool {
		return cv.comp.popSig.Get() == chatPopEffort
	}, func(anchor ui.Element) { a.mountChatEffortPopover(anchor, termID, cv) })
}

func (a *app) chatEffortChip(c *ui.Context, termID string, cv *sessionCardView) {
	type effortKey struct {
		ag       string
		modelID  string
		effort   string
		hasOpts  bool
		canWrite bool
		busy     bool
		sending  bool
		open     bool
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() effortKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		ag, mid, _, ef, _, efforts := a.resolveChatModelAndEffort(termID, cv)
		spec, ok := agent.SwitchSpecFor(ag)
		has := ok && spec.SupportsEffort && len(efforts) > 0 && (!spec.CombinedEffort || mid != "")
		return effortKey{
			ag:       ag,
			modelID:  mid,
			effort:   ef,
			hasOpts:  has,
			canWrite: a.request().canWrite(),
			busy:     a.chatTerminalTurnActive(termID),
			sending:  cv.comp.sending,
			open:     cv.comp.popSig.Get() == chatPopEffort,
			theme:    currentTheme(c),
			locale:   c.Locale(),
		}
	}, func(k effortKey) {
		if !k.hasOpts {
			return
		}
		p := colors(k.theme)
		m := locales.In(k.locale)
		label := chatEffortDisplay(m, k.effort)
		disabled := !k.canWrite || k.busy || k.sending

		bg := style.Transparent
		if k.open {
			bg = p.wash
		}
		btn := ui.Row().Key("chat-effort-chip").Style(
			style.Gap(4),
			style.Height(compactBox()),
			style.Padding(0, 6),
			style.Radius(rRow),
			style.Align(style.Center),
			style.Background(bg),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
			style.NoShrink(true),
		).Role(ui.RoleButton).Label(m.ChatEffortSection() + ": " + label)
		if k.busy {
			btn.Tooltip(m.ChatEffortBusyHint())
		} else {
			btn.Tooltip(m.ChatEffortSection())
		}
		pressable(btn)
		btn.Children(func() {
			fg := style.Palette.TextMuted
			if k.open {
				fg = style.Palette.Text
			} else if disabled {
				fg = p.faint
			}
			smallText(label, fg, style.SingleLine(true))
			styledIcon(iconDown, fsSmall, p.faint)
		})
		btn.OnClick(func() {
			if cv.toggleFooterPop(chatPopEffort) {
				a.closeSnippets()
			}
		})
	})
}

func (a *app) mountChatEffortPopover(anchor ui.Element, termID string, cv *sessionCardView) {
	ui.AttachTo(anchor, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: 4}, func(panel ui.Element) {
		panel.Key("chat-effort-popover").Role(ui.RolePopup).Style(style.Cursor(style.CursorDefault))
		floatingOnceReactive(panel, &cv.comp.popAnimated).Style(
			style.Width(chatEffortPopoverWidth()),
			style.Padding(6),
			style.Gap(2),
		)
		dismiss := func() {
			if cv.comp.openPop == chatPopEffort {
				cv.closeFooterPop()
			}
		}
		panel.OnPressOutside(func() { cv.dismissFooterPopOutside(chatPopEffort) })
		panel.OverlayShortcut(0, ui.KeyEscape, dismiss)
		panel.OnShortcut(0, ui.KeyEscape, dismiss)

		panel.Children(func() {
			ui.Dynamic(func() {
				a.sigs.track()
				a.sigs.cardViewSig().Get()
				cv.compSig.Get()
				ag, mid, _, curEf, _, efforts := a.resolveChatModelAndEffort(termID, cv)
				spec, _ := agent.SwitchSpecFor(ag)
				disabled := !a.request().canWrite() || a.chatTerminalTurnActive(termID) || cv.comp.sending
				_, p := curPalette()
				m := L()

				ui.Column().Style(style.Gap(2)).Children(func() {
					ui.Row().Style(style.Padding(4, 8)).Children(func() {
						smallText(m.ChatEffortSection(), p.faint, style.FontWeight(style.Weight(fwMedium)))
					})
					if disabled && a.chatTerminalTurnActive(termID) {
						ui.Row().Style(style.Padding(2, 8, 4, 8)).Children(func() {
							smallText(m.ChatEffortBusyHint(), p.honey)
						})
					}
					for _, lv := range efforts {
						lv := lv
						selected := strings.EqualFold(curEf, lv)
						rowBg := style.Transparent
						if selected {
							rowBg = p.tint
						}
						lbl := chatEffortDisplay(m, lv)
						row := ui.Row().Key("chat-effort-opt-"+lv).Style(
							style.Padding(6, 8),
							style.Gap(8),
							style.Radius(rRow),
							style.Align(style.Center),
							style.Background(rowBg),
							style.Hover(style.Background(p.wash)),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(lbl)
						if disabled || spec.EffortCommand == nil {
							row.Disabled(true)
						} else {
							row.OnClick(func() {
								cmd := spec.EffortCommand(mid, lv)
								if cmd == "" {
									return
								}
								cv.closeFooterPop()
								a.sendChatSlashControl(termID, cv, cmd, func() {
									a.setChatPendingModel(cv, "", lv)
								}, nil)
							})
						}
						row.Children(func() {
							fg := style.Palette.Text
							if selected {
								fg = style.Palette.Accent
							}
							smallText(lbl, fg, style.Grow(1), style.SingleLine(true))
							if selected {
								styledIcon(iconCheck, fsSmall, style.Palette.Accent)
							}
						})
					}
				})
			})
		})
	})
}

// --- 3. 权限模式芯片与原地切换浮层

func chatPermIcon(mode string, locked bool) *ui.SVG {
	if mode == agent.PermissionReadOnly {
		return iconShieldLock
	}
	switch mode {
	case agent.PermissionSkip:
		return iconShieldOff
	case "auto":
		return iconShieldHalf
	default:
		if locked {
			return iconShieldLock
		}
		return iconShieldCheck
	}
}

func chatPermShortLabel(m locales.Messages, mode string) string {
	switch mode {
	case agent.PermissionSkip:
		return m.ChatPermSkip()
	case agent.PermissionReadOnly:
		return m.ChatPermReadOnly()
	case "auto":
		return m.ChatPermAuto()
	case "plan":
		return m.ChatPermPlan()
	case "acceptEdits":
		return m.ChatPermAcceptEdits()
	case "dontAsk":
		return m.ChatPermDontAsk()
	default:
		return m.ChatPermAsk()
	}
}

func chatPermLockNote(m locales.Messages, reason string) string {
	switch reason {
	case "bot":
		return m.ChatPermLockedBot()
	case "schedule":
		return m.ChatPermLockedSchedule()
	case "task", "discussion":
		return m.ChatPermLockedTask()
	default:
		return m.ChatPermLockedReadOnly()
	}
}

func (a *app) chatPermissionChip(c *ui.Context, termID string, cv *sessionCardView) {
	cv.ensureFooterSignals()
	chatAnchoredFooterPop(func() bool {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		if a.chatSessionAgent(termID, cv) == "" || !cv.usingChatStore() {
			return false
		}
		meta := cv.store.State().Meta
		return meta != nil && meta.Permission != ""
	}, style.NoShrink(true), func() { a.chatPermChipButton(c, termID, cv) }, func() bool {
		return cv.comp.popSig.Get() == chatPopPerm
	}, func(anchor ui.Element) { a.mountChatPermPopover(anchor, termID, cv) })
}

func (a *app) chatPermChipButton(c *ui.Context, termID string, cv *sessionCardView) {
	type permKey struct {
		ag         string
		perm       string
		observed   string
		locked     bool
		lockReason string
		switching  bool
		canWrite   bool
		busy       bool
		open       bool
		theme      *ui.Theme
		locale     string
	}
	ui.DynamicOn(func() permKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		k := permKey{
			ag:        a.chatSessionAgent(termID, cv),
			switching: cv.comp.permSwitching,
			canWrite:  a.request().canWrite(),
			busy:      a.chatTerminalTurnActive(termID),
			open:      cv.comp.popSig.Get() == chatPopPerm,
			theme:     currentTheme(c),
			locale:    c.Locale(),
		}
		if cv.usingChatStore() {
			if meta := cv.store.State().Meta; meta != nil {
				k.perm = meta.Permission
				k.observed = meta.ObservedPermission
				k.locked = meta.PermissionLocked
				k.lockReason = meta.PermissionLockReason
			}
		}
		return k
	}, func(k permKey) {
		if k.ag == "" || k.perm == "" {
			return
		}
		p := colors(k.theme)
		m := locales.In(k.locale)
		displayMode := k.perm
		if k.perm == agent.PermissionAsk && strings.EqualFold(k.observed, "auto") {
			displayMode = "auto"
		}
		label := chatPermShortLabel(m, displayMode)
		ink := permChipInk(p, displayMode, k.open)

		bg := style.Transparent
		if k.open {
			bg = p.wash
		}
		btn := ui.Row().Key("chat-perm-chip").Style(
			style.Gap(4),
			style.Height(compactBox()),
			style.Padding(0, 6),
			style.Radius(rRow),
			style.Align(style.Center),
			style.Background(bg),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
			style.NoShrink(true),
		).Role(ui.RoleButton).Label(m.ChatPermTip(label))
		if k.busy {
			btn.Tooltip(m.ChatPermBusyHint())
		} else {
			btn.Tooltip(m.ChatPermTip(label))
		}
		pressable(btn)
		btn.Children(func() {
			if k.switching {
				hexSpinner(fsSmall, style.Palette.TextMuted, "")
			} else {
				styledIcon(chatPermIcon(displayMode, k.locked), fsSmall, ink)
			}
			smallText(label, ink, style.SingleLine(true))
		})
		btn.OnClick(func() {
			if k.switching {
				return
			}
			if cv.toggleFooterPop(chatPopPerm) {
				a.closeSnippets()
			}
		})
	})
}

func (a *app) mountChatPermPopover(anchor ui.Element, termID string, cv *sessionCardView) {
	ui.AttachTo(anchor, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: 4}, func(panel ui.Element) {
		panel.Key("chat-perm-popover").Role(ui.RolePopup).Style(style.Cursor(style.CursorDefault))
		floatingOnceReactive(panel, &cv.comp.popAnimated).Style(
			style.Width(chatPermPopoverWidth()),
			style.Padding(8),
			style.Gap(6),
		)
		dismiss := func() {
			if cv.comp.openPop == chatPopPerm {
				cv.closeFooterPop()
			}
		}
		panel.OnPressOutside(func() { cv.dismissFooterPopOutside(chatPopPerm) })
		panel.OverlayShortcut(0, ui.KeyEscape, dismiss)
		panel.OnShortcut(0, ui.KeyEscape, dismiss)

		panel.Children(func() {
			ui.Dynamic(func() {
				a.sigs.track()
				a.sigs.cardViewSig().Get()
				cv.compSig.Get()
				_, p := curPalette()
				m := L()
				ag := a.chatSessionAgent(termID, cv)
				var perm, observed, lockReason string
				var locked, canDetach bool
				if cv.usingChatStore() {
					if meta := cv.store.State().Meta; meta != nil {
						perm = meta.Permission
						observed = meta.ObservedPermission
						locked = meta.PermissionLocked
						lockReason = meta.PermissionLockReason
						canDetach = meta.CanDetachToWritable
					}
				}
				busy := a.chatTerminalTurnActive(termID)
				canWrite := a.request().canWrite()
				disabled := !canWrite || busy || cv.comp.permSwitching

				ui.Column().Style(style.Gap(4)).Children(func() {
					smallText(m.ChatPermModeTitle(), p.faint, style.FontWeight(style.Weight(fwMedium)), style.Padding(0, 4))

					if locked {
						ui.Column().Style(style.Padding(6, 8), style.Gap(4), style.Radius(rRow), style.Background(p.fill)).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								styledIcon(chatPermIcon(perm, true), fsSmall, permChipInk(p, perm, true))
								smallText(chatPermShortLabel(m, perm), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)))
							})
							if perm == agent.PermissionReadOnly {
								smallText(m.ChatPermReadOnlyDetail(), style.Palette.TextMuted)
							}
							smallText(chatPermLockNote(m, lockReason), p.faint)
						})
						if canDetach && canWrite {
							hline()
							detachRow := ui.Row().Key("chat-perm-detach").Style(
								style.Padding(6, 8),
								style.Gap(6),
								style.Radius(rRow),
								style.Align(style.Center),
								style.Background(style.Transparent),
								style.Hover(style.Background(p.wash)),
								hoverColorTransition,
							).Role(ui.RoleButton).Label(m.ChatPermDetachAction())
							if disabled {
								detachRow.Disabled(true)
							} else {
								detachRow.OnClick(func() {
									cv.closeFooterPop()
									a.confirm(
										m.ChatPermDetachConfirmTitle(),
										m.ChatPermDetachConfirmBody(agentTitle(ag)),
										m.ChatPermDetachAction(),
										func() {
											a.runOnMain(func() { a.switchChatPermissionWith(termID, cv, agent.PermissionAsk, true) })
										},
									)
									a.markDirty()
								})
							}
							detachRow.Children(func() {
								styledIcon(iconShieldHalf, fsSmall, style.Palette.Accent)
								smallText(m.ChatPermDetachAction(), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.SingleLine(true))
							})
							if busy {
								smallText(m.ChatPermBusyHint(), p.honey, style.Padding(2, 4))
							}
						}
						return
					}

					isAuto := perm == agent.PermissionAsk && strings.EqualFold(observed, "auto")
					if isAuto {
						ui.Column().Style(style.Padding(6, 8), style.Gap(2), style.Radius(rRow), style.Background(p.tint)).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								styledIcon(iconShieldHalf, fsSmall, p.sky)
								smallText(m.ChatPermAuto(), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.Grow(1))
								styledIcon(iconCheck, fsSmall, p.sky)
							})
							smallText(m.ChatPermAutoDetail(), style.Palette.TextMuted, style.Padding(0, 0, 0, 20))
						})
						hline()
					}

					type permOpt struct {
						mode   string
						title  string
						detail string
					}
					opts := []permOpt{
						{mode: agent.PermissionAsk, title: m.ChatPermAskLong(), detail: m.ChatPermAskDetail()},
						{mode: agent.PermissionSkip, title: m.ChatPermSkipLong(), detail: m.ChatPermSkipDetail()},
					}
					for _, opt := range opts {
						opt := opt
						selected := !isAuto && perm == opt.mode
						rowBg := style.Transparent
						if selected {
							rowBg = p.tint
						}
						row := ui.Column().Key("chat-perm-opt-"+opt.mode).Style(
							style.Padding(6, 8),
							style.Gap(2),
							style.Radius(rRow),
							style.Background(rowBg),
							style.Hover(style.Background(p.wash)),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(opt.title)
						if disabled {
							row.Disabled(true)
						} else {
							row.OnClick(func() {
								cv.closeFooterPop()
								if opt.mode == perm && !isAuto {
									return
								}
								a.switchChatPermission(termID, cv, opt.mode)
							})
						}
						row.Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								styledIcon(chatPermIcon(opt.mode, false), fsSmall, permChipInk(p, opt.mode, true))
								smallText(opt.title, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.SingleLine(true))
								if selected {
									styledIcon(iconCheck, fsSmall, style.Palette.Accent)
								}
							})
							smallText(opt.detail, style.Palette.TextMuted, style.Padding(0, 0, 0, 20))
						})
					}

					hline()
					note := m.ChatPermRestartNote(agentTitle(ag))
					noteCol := p.faint
					if busy {
						note = m.ChatPermBusyHint()
						noteCol = p.honey
					}
					smallText(note, noteCol, style.Padding(2, 4))
				})
			})
		})
	})
}

func (a *app) switchChatPermission(termID string, cv *sessionCardView, mode string) {
	a.switchChatPermissionWith(termID, cv, mode, false)
}

func (a *app) switchChatPermissionWith(termID string, cv *sessionCardView, mode string, detach bool) {
	if cv == nil || cv.comp.permSwitching {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	cv.comp.permSwitching = true
	cv.comp.err = ""
	cv.bumpComp()
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
		defer cancel()
		_, err := r.client.SessionChatPermission(ctx, rpc.SessionChatPermissionParams{
			Terminal:   termID,
			Permission: mode,
			Detach:     detach,
		})
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			cv.comp.permSwitching = false
			if err != nil {
				cv.comp.err = errtext.Text(err)
			} else {
				// 权限切换原地重启后清掉上下文缓存并刷新终端列表。
				cv.comp.ctxData = nil
				cv.bumpCtx()
				a.refresh()
			}
			cv.bumpComp()
		})
	}()
}

// --- 4. 交互式上下文用量芯片与多段明细浮层（对齐目标上下文浮层设计）

func formatTokenUpper(n int) string {
	switch {
	case n >= 10_000_000:
		return fmt.Sprintf("%dM", (n+500_000)/1_000_000)
	case n >= 1_000_000:
		// 1M–10M 保留最多两位有效小数，区分 1,048,576（1.05M）与 1,027,272（1.03M），整百万仍为 1M。
		return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", float64(n)/1_000_000), "0"), ".") + "M"
	case n >= 100_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1_000), ".0") + "K"
	case n >= 1_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1_000), ".0") + "K"
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatContextPct(pct float64) string {
	v := math.Round(pct*10) / 10
	return fmt.Sprintf("%.1f%%", v)
}

func chatContextCategoryLabel(m locales.Messages, cat rpc.SessionChatContextCategory) string {
	switch cat.ID {
	case "messages":
		return m.ChatContextCatMessages()
	case "system_tools":
		return m.ChatContextCatSystemTools()
	case "system_prompt":
		return m.ChatContextCatSystemPrompt()
	case "mcp_tools":
		return m.ChatContextCatMCPTools()
	case "skills":
		return m.ChatContextCatSkills()
	case "mcp_instructions":
		return m.ChatContextCatMCPInstructions()
	case "memory_files":
		return m.ChatContextCatMemoryFiles()
	case "custom_agents":
		return m.ChatContextCatCustomAgents()
	case "slash_commands":
		return m.ChatContextCatSlashCommands()
	case "autocompact_buffer":
		return m.ChatContextCatAutoCompactBuf()
	case "free_space":
		return m.ChatContextCatFreeSpace()
	case "mcp_tools_deferred":
		return m.ChatContextCatMCPToolsDeferred()
	case "system_tools_deferred":
		return m.ChatContextCatSystemToolsDeferred()
	case "cached_input":
		return m.ChatContextCatCachedInput()
	case "cache_write":
		return m.ChatContextCatCacheWrite()
	case "new_input":
		return m.ChatContextCatNewInput()
	case "output":
		return m.ChatContextCatOutput()
	case "reasoning":
		return m.ChatContextCatReasoning()
	case "rules":
		return m.ChatContextCatRules()
	case "summarized_conversation":
		return m.ChatContextCatSummarized()
	default:
		return cmp.Or(cat.Name, cat.ID)
	}
}

func chatContextSectionLabel(m locales.Messages, sec rpc.SessionChatContextSection) string {
	switch sec.ID {
	case "mcp_tools":
		return m.ChatContextCatMCPTools()
	case "mcp_servers":
		return m.ChatContextSecMCPServers()
	case "memory_files":
		return m.ChatContextCatMemoryFiles()
	case "skills":
		return m.ChatContextCatSkills()
	case "mcp_tools_deferred":
		return m.ChatContextCatMCPToolsDeferred()
	case "system_tools_deferred":
		return m.ChatContextCatSystemToolsDeferred()
	default:
		return cmp.Or(sec.Name, sec.ID)
	}
}

func (a *app) fetchChatContextBreakdown(termID string, cv *sessionCardView, refresh bool) {
	if cv == nil {
		return
	}
	r := a.request()
	if r.client == nil {
		return
	}
	cv.ensureFooterSignals()
	cv.comp.ctxReqSeq++
	seq := cv.comp.ctxReqSeq
	cv.comp.ctxLoading = true
	cv.comp.ctxErr = ""
	cv.bumpCtx()

	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
		defer cancel()
		res, err := r.client.SessionChatContext(ctx, rpc.SessionChatContextParams{
			Terminal: termID,
			Refresh:  refresh,
		})
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv || cv.comp.ctxReqSeq != seq {
				return
			}
			cv.comp.ctxLoading = false
			if err != nil {
				cv.comp.ctxErr = errtext.Text(err)
			} else {
				cp := res
				cv.comp.ctxData = &cp
				cv.comp.ctxErr = ""
			}
			cv.bumpCtx()
		})
	}()
}

func (a *app) chatContextChip(c *ui.Context, termID string, cv *sessionCardView) {
	type ctxChipKey struct {
		ag       string
		ctxKnown bool
		ctxUsed  int
		ctxWin   int
		ctxPct   int
		hasPct   bool
		canWrite bool
		open     bool
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() ctxChipKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		k := ctxChipKey{
			ag:       a.chatSessionAgent(termID, cv),
			canWrite: a.request().canWrite(),
			open:     cv.comp.popSig.Get() == chatPopContext,
			theme:    currentTheme(c),
			locale:   clockLocale(c.Locale(), c.Region().Get().HourCycle),
		}
		if cv.usingChatStore() {
			if meta := cv.store.State().Meta; meta != nil && meta.Context != nil && meta.Context.Known {
				k.ctxKnown = true
				k.ctxUsed = meta.Context.Used
				k.ctxWin = meta.Context.Window
				if meta.Context.Percent != nil {
					k.ctxPct = *meta.Context.Percent
					k.hasPct = true
				} else if meta.Context.Window > 0 {
					k.ctxPct = meta.Context.Used * 100 / meta.Context.Window
					k.hasPct = true
				}
			}
		}
		return k
	}, func(k ctxChipKey) {
		spec, hasSpec := agent.SwitchSpecFor(k.ag)
		if !k.ctxKnown && (!hasSpec || !spec.SupportsCompact) {
			return
		}
		m := locales.In(k.locale)
		chatContextGaugeControl(chatContextGaugeConfig{
			Known:  k.ctxKnown,
			Used:   k.ctxUsed,
			Window: k.ctxWin,
			Pct:    k.ctxPct,
			HasPct: k.hasPct,
			Open:   k.open,
			Theme:  k.theme,
			Msg:    &m,
			OnToggle: func() {
				if cv.toggleFooterPop(chatPopContext) {
					a.closeSnippets()
					a.fetchChatContextBreakdown(termID, cv, false)
				}
			},
		})
	})
}

func (a *app) chatContextControl(c *ui.Context, termID string, cv *sessionCardView) {
	cv.ensureFooterSignals()
	chatAnchoredFooterPop(func() bool {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		if cv.usingChatStore() {
			if meta := cv.store.State().Meta; meta != nil && meta.Context != nil && meta.Context.Known {
				return true
			}
		}
		spec, ok := agent.SwitchSpecFor(a.chatSessionAgent(termID, cv))
		return ok && spec.SupportsCompact
	}, style.Align(style.Center), func() {
		a.chatContextChip(c, termID, cv)
	}, func() bool {
		return cv.comp.popSig.Get() == chatPopContext
	}, func(anchor ui.Element) {
		chatContextBreakdownPopover(anchor, chatContextGaugeConfig{
			Animated: &cv.comp.popAnimated,
			OnDismiss: func() {
				if cv.comp.openPop == chatPopContext {
					cv.closeFooterPop()
				}
			},
			OnPressOutside: func() {
				cv.dismissFooterPopOutside(chatPopContext)
			},
			ReadBreakdown: func() chatContextBreakdownState {
				return a.readChatContextBreakdown(termID, cv)
			},
			OnRefresh: func() {
				a.fetchChatContextBreakdown(termID, cv, true)
			},
			OnToggleSection: func(secID string) {
				if cv.comp.ctxExpanded == nil {
					cv.comp.ctxExpanded = map[string]bool{}
				}
				cv.comp.ctxExpanded[secID] = !cv.comp.ctxExpanded[secID]
				cv.bumpCtx()
			},
			OnCompact: func() {
				cv.comp.ctxCompacting = true
				cv.bumpCtx()
				a.sendChatSlashControl(termID, cv, "/compact", func() {
					cv.comp.ctxData = nil
					cv.closeFooterPop()
				}, func() {
					cv.comp.ctxCompacting = false
					cv.bumpCtx()
				})
			},
		})
	})
}

// chatContextGaugeIcon 基于 iconGauge（228.5° 开环表盘）按真实百分比自绘实时指针与极淡扫影，
// 常态低饱和不抢眼，≥75% 转 honey、≥90% 转 danger，与 ctxUsageInk 阈值保持同源。
func chatContextGaugeIcon(size float32, pct int, hasPct, active bool, pal palette) ui.Element {
	const (
		gaugeStartDeg = 155.75
		gaugeSweepDeg = 228.5
		gaugeCenterY  = 13.0
		gaugePivotY   = 13.5
		gaugeOffsetY  = 1.4
		gaugeRadius   = 8.5
		gaugeNeedleR  = 5.7
		gaugePivotR   = 1.55
	)
	return ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		k := min(r.W, r.H) / 24
		if k <= 0 {
			return
		}
		cx := r.X + r.W/2
		cy := r.Y + (gaugeCenterY+gaugeOffsetY)*k
		pivotY := r.Y + (gaugePivotY+gaugeOffsetY)*k
		rad := gaugeRadius * k
		strokeW := 1.75 * k

		th := p.Theme()
		trackCol, sweepCol, wedgeCol, needleCol := ctxGaugeColors(th, pal, pct, hasPct, active)

		if !hasPct {
			// 无窗口百分比时退回静止中性表盘（指针停在右上 45°），不画扫影进度弧。
			var track ui.Path
			appendCircularArc(&track, cx, cy, rad, gaugeStartDeg, gaugeStartDeg+gaugeSweepDeg, false)
			track.Cap(ui.RoundCap)
			p.StrokePath(&track, strokeW, trackCol)

			ang := -45.0 * math.Pi / 180.0
			var needle ui.Path
			needle.MoveTo(cx, pivotY)
			needle.LineTo(cx+float32(math.Cos(ang))*gaugeNeedleR*k, pivotY+float32(math.Sin(ang))*gaugeNeedleR*k)
			needle.Cap(ui.RoundCap)
			p.StrokePath(&needle, strokeW, needleCol)

			var dot ui.Path
			dot.Circle(cx, pivotY, gaugePivotR*k)
			p.FillPath(&dot, needleCol)
			return
		}

		clamped := min(max(pct, 0), 100)
		endDeg := gaugeStartDeg + gaugeSweepDeg*float64(clamped)/100.0

		// 1. 极淡内侧扇面扫影（方案 B）
		if clamped > 1 {
			var wedge ui.Path
			wedge.MoveTo(cx, pivotY)
			appendCircularArc(&wedge, cx, cy, (gaugeRadius-0.8)*k, gaugeStartDeg, endDeg, true)
			wedge.Close()
			p.FillPath(&wedge, wedgeCol)
		}

		// 2. 底轨全弧
		var track ui.Path
		appendCircularArc(&track, cx, cy, rad, gaugeStartDeg, gaugeStartDeg+gaugeSweepDeg, false)
		track.Cap(ui.RoundCap)
		p.StrokePath(&track, strokeW, trackCol)

		// 3. 指针经过的微色进度弧
		if clamped > 0 {
			var swept ui.Path
			appendCircularArc(&swept, cx, cy, rad, gaugeStartDeg, endDeg, false)
			swept.Cap(ui.RoundCap)
			p.StrokePath(&swept, (1.75+0.15)*k, sweepCol)
		}

		// 4. 实时百分比指针与中心轴点
		endRad := endDeg * math.Pi / 180.0
		var needle ui.Path
		needle.MoveTo(cx, pivotY)
		needle.LineTo(cx+float32(math.Cos(endRad))*gaugeNeedleR*k, pivotY+float32(math.Sin(endRad))*gaugeNeedleR*k)
		needle.Cap(ui.RoundCap)
		p.StrokePath(&needle, strokeW, needleCol)

		var dot ui.Path
		dot.Circle(cx, pivotY, gaugePivotR*k)
		p.FillPath(&dot, needleCol)
	})
}

// appendCircularArc 用分段三次贝塞尔曲线把 [startDeg, endDeg]（屏幕坐标顺时针）圆弧写入 path。
func appendCircularArc(path *ui.Path, cx, cy, r float32, startDeg, endDeg float64, lineToStart bool) {
	sweep := endDeg - startDeg
	if math.Abs(sweep) <= 0.01 || r <= 0 {
		return
	}
	segs := max(1, int(math.Ceil(math.Abs(sweep)/60.0)))
	step := (sweep * math.Pi / 180.0) / float64(segs)
	a0 := startDeg * math.Pi / 180.0
	sx := cx + r*float32(math.Cos(a0))
	sy := cy + r*float32(math.Sin(a0))
	if lineToStart {
		path.LineTo(sx, sy)
	} else {
		path.MoveTo(sx, sy)
	}
	for i := range segs {
		t0 := a0 + float64(i)*step
		t1 := t0 + step
		kappa := (4.0 / 3.0) * math.Tan(step/4.0)
		sin0, cos0 := math.Sin(t0), math.Cos(t0)
		sin1, cos1 := math.Sin(t1), math.Cos(t1)
		x0, y0 := float64(cx)+float64(r)*cos0, float64(cy)+float64(r)*sin0
		x1, y1 := float64(cx)+float64(r)*cos1, float64(cy)+float64(r)*sin1
		c1x, c1y := x0-kappa*float64(r)*sin0, y0+kappa*float64(r)*cos0
		c2x, c2y := x1+kappa*float64(r)*sin1, y1-kappa*float64(r)*cos1
		path.CubeTo(float32(c1x), float32(c1y), float32(c2x), float32(c2y), float32(x1), float32(y1))
	}
}

func (a *app) readChatContextBreakdown(termID string, cv *sessionCardView) chatContextBreakdownState {
	a.sigs.track()
	a.sigs.cardViewSig().Get()
	cv.comp.ctxSig.Get()
	cv.compSig.Get()

	m := L()
	ag := a.chatSessionAgent(termID, cv)
	spec, _ := agent.SwitchSpecFor(ag)
	canWrite := a.request().canWrite()
	busy := a.chatTerminalTurnActive(termID)

	curSID := ""
	if cv.usingChatStore() {
		curSID = cv.store.State().SessionID
	}
	data := cv.comp.ctxData
	if data != nil && curSID != "" && data.SessionID != "" && data.SessionID != curSID {
		data = nil
	}

	out := chatContextBreakdownState{
		Loading:         cv.comp.ctxLoading,
		Error:           cv.comp.ctxErr,
		AgentTitle:      agentTitle(ag),
		HasData:         data != nil,
		SupportsCompact: spec.SupportsCompact,
		Compacting:      cv.comp.ctxCompacting,
		CompactDisabled: !canWrite || busy || cv.comp.sending || cv.comp.ctxCompacting,
	}
	if out.CompactDisabled {
		if busy {
			out.CompactDisabledTip = m.ChatContextCompactBusyHint()
		} else if !canWrite {
			out.CompactDisabledTip = m.ChatComposerReadOnly()
		}
	}
	if data != nil && data.Known {
		out.Known = true
		out.Used = data.TotalTokens
		out.MaxTokens = data.MaxTokens
		if data.Percent != nil {
			out.Percent = *data.Percent
			out.HasPercent = true
		} else if out.MaxTokens > 0 {
			out.Percent = min(100, (out.Used*100+out.MaxTokens/2)/out.MaxTokens)
			out.HasPercent = true
		}
	} else if cv.usingChatStore() {
		if meta := cv.store.State().Meta; meta != nil && meta.Context != nil && meta.Context.Known {
			out.Known = true
			out.Used = meta.Context.Used
			out.MaxTokens = meta.Context.Window
			if meta.Context.Percent != nil {
				out.Percent = *meta.Context.Percent
				out.HasPercent = true
			} else if out.MaxTokens > 0 {
				out.Percent = min(100, (out.Used*100+out.MaxTokens/2)/out.MaxTokens)
				out.HasPercent = true
			}
		}
	}
	if data != nil {
		out.Detailed = data.Detailed
		out.Categories = data.Categories
		out.Sections = data.Sections
		out.ExpandedSections = cv.comp.ctxExpanded
		out.AutoCompactEnabled = data.AutoCompactEnabled
		out.AutoCompactThreshold = data.AutoCompactThreshold
		out.AutoCompactRemaining = data.AutoCompactRemaining
	}
	return out
}
