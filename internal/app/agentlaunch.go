package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/locales"
)

// modelReqSeq 全局单调递增的模型目录请求号，避免重连或同代次刷新恢复重置 modelReqGen 后，旧在途回调与新请求序号撞号。
var modelReqSeq atomic.Uint64

// launchPanelState 保存右侧模型与档位配置浮层的临时输入态（按每次展开实例隔离，关闭、换工作区或切换 agent 时清空）。
type launchPanelState struct {
	key    string
	agent  string
	query  string
	prompt string
}

// agentCanConfigureModel 报告某家 agent 是否支持在启动前选择模型、思考深度或快速模式。
func agentCanConfigureModel(ag string) bool {
	n := agent.NormalizeName(ag)
	return n != "" && n != "zcode"
}

func (a *app) syncModelsHostGen() {
	if a.host == nil {
		return
	}
	gen := a.host.snapshot().Generation
	if gen != a.modelsHostGen {
		if a.modelsHostGen != 0 {
			// 只把上一代确实观察过的旧 remoteInfo 标为过期；新代次抢先写进来的快照保留生效。
			a.modelsStaleInfo = a.modelsSeenInfo
		}
		a.modelsHostGen = gen
		a.modelCatalogs = nil
		a.modelLoading = nil
		a.modelReqGen = nil
		a.modelsUnsupported = false
	}
}

// modelsSupported 报告当前目标主机（本机或远端 SSH）是否支持 agent.models 与快速模式。
func (a *app) modelsSupported() bool {
	a.syncModelsHostGen()
	if a.remoteInfo != nil {
		curGen := uint64(0)
		if a.host != nil {
			curGen = a.host.snapshot().Generation
		}
		staleByGen := curGen != 0 && a.remoteInfoGen != 0 && a.remoteInfoGen != curGen
		staleByPtr := a.remoteInfo == a.modelsStaleInfo
		if !staleByGen && !staleByPtr {
			if a.remoteInfo != a.modelsSeenInfo {
				a.modelsSeenInfo = a.remoteInfo
				if slices.Contains(a.remoteInfo.Features, "models.v1") && a.modelsUnsupported {
					// 同连接代次内刷新 daemon.info 且已宣告 models.v1 时，解除早先 CodeUnknown 降级并失效恢复前的在途查询
					a.modelsUnsupported = false
					a.modelCatalogs = nil
					a.modelLoading = nil
					a.modelReqGen = nil
				}
			}
			if !slices.Contains(a.remoteInfo.Features, "models.v1") {
				return false
			}
		}
	}
	if a.modelsUnsupported {
		return false
	}
	return true
}

func (a *app) prewarmAgentModels() {
	if !a.modelsSupported() {
		return
	}
	for _, ag := range a.agentChoices() {
		if agentCanConfigureModel(ag) {
			a.ensureAgentModels(ag, false)
		}
	}
}

func (a *app) ensureAgentModels(ag string, refresh bool) {
	name := agent.NormalizeName(ag)
	if !agentCanConfigureModel(name) || !a.modelsSupported() {
		return
	}
	if a.modelCatalogs == nil {
		a.modelCatalogs = map[string]agent.ModelList{}
	}
	if a.modelLoading == nil {
		a.modelLoading = map[string]bool{}
	}
	if a.modelReqGen == nil {
		a.modelReqGen = map[string]uint64{}
	}
	if a.modelLoading[name] {
		return
	}
	if !refresh {
		if _, ok := a.modelCatalogs[name]; ok {
			return
		}
	}
	r := a.request()
	if r.client == nil {
		return
	}
	reqID := modelReqSeq.Add(1)
	a.modelReqGen[name] = reqID
	a.modelLoading[name] = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
		defer cancel()
		var out agent.ModelList
		// 统一用 r.invoke（不走 r.call），避免连旧远端返回 CodeUnknown 时把错误写进全局 a.err 弹出红条
		err := r.invoke(ctx, "agent.models", map[string]any{"agent": name, "refresh": refresh}, &out)
		r.update(func() {
			if a.modelReqGen == nil || a.modelReqGen[name] != reqID {
				return
			}
			if a.modelLoading != nil {
				a.modelLoading[name] = false
			}
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					a.modelsUnsupported = true
					return
				}
				if a.modelCatalogs == nil {
					a.modelCatalogs = map[string]agent.ModelList{}
				}
				if _, ok := a.modelCatalogs[name]; !ok || refresh {
					a.modelCatalogs[name] = agent.ModelList{Agent: name, Error: err.Error()}
				}
				return
			}
			if a.modelCatalogs == nil {
				a.modelCatalogs = map[string]agent.ModelList{}
			}
			a.modelCatalogs[name] = out
		})
	}()
}

func (a *app) agentPref(ag string) agentLaunchPref {
	name := agent.NormalizeName(ag)
	if name == "" || a.state.AgentLaunch == nil {
		return agentLaunchPref{}
	}
	return a.state.AgentLaunch[name].clone()
}

func (a *app) saveAgentPref(ag string, pref agentLaunchPref) {
	name := agent.NormalizeName(ag)
	if !agentCanConfigureModel(name) {
		return
	}
	if pref.isEmpty() {
		if a.state.AgentLaunch != nil {
			if _, ok := a.state.AgentLaunch[name]; ok {
				delete(a.state.AgentLaunch, name)
				if len(a.state.AgentLaunch) == 0 {
					a.state.AgentLaunch = nil
				}
				a.saveState()
			}
		}
		return
	}
	if a.state.AgentLaunch == nil {
		a.state.AgentLaunch = map[string]agentLaunchPref{}
	}
	a.state.AgentLaunch[name] = pref.clone()
	a.saveState()
}

// effectiveLaunchCap 统一计算当前模型与档位在界面展示与实际启动时的能力边界（与手机端对齐）：
// 模型留「默认」且目录已知 DefaultModel 时，按真实默认模型条目判定可用档位与快速模式。
func effectiveLaunchCap(name string, list agent.ModelList, pref agentLaunchPref) (selOpt, capOpt *agent.ModelOption, efforts []string, canFast bool) {
	selID := strings.TrimSpace(pref.Model)
	selOpt = agent.FindDisplayModel(list, selID)
	var defOpt *agent.ModelOption
	if selID == "" && strings.TrimSpace(list.DefaultModel) != "" {
		defOpt = agent.FindDisplayModel(list, list.DefaultModel)
	}
	capOpt = selOpt
	if capOpt == nil {
		capOpt = defOpt
	}
	if capOpt != nil {
		efforts = capOpt.Efforts
	} else if selID == "" || name != "cursor" {
		efforts = list.Efforts
		if len(efforts) == 0 {
			efforts = agent.DefaultEfforts(name)
		}
	}
	canFast = agent.OptionSupportsFast(list, capOpt, pref.Effort)
	return selOpt, capOpt, efforts, canFast
}

// retainedFastOverride 在切换模型/档位或解析启动参数时决定是否保留已有快速模式覆写：
// 支持快速模式时原样保留；不支持或快速能力未知时，仅对支持独立快速参数的 Claude/Codex 保留显式关闭（false），其余裁为 nil。
func retainedFastOverride(name string, list agent.ModelList, opt *agent.ModelOption, effort string, current *bool) *bool {
	if current == nil {
		return nil
	}
	if agent.OptionSupportsFast(list, opt, effort) {
		v := *current
		return &v
	}
	if !*current && (name == "claude" || name == "codex") {
		v := false
		return &v
	}
	return nil
}

// resolvedPrefModel 将界面记忆或草稿配置解析为传给常驻进程的真实 agent.Model（含默认模型能力裁切与 Cursor 变体精确反查）。
func (a *app) resolvedPrefModel(ag string, pref agentLaunchPref) agent.Model {
	if !agentCanConfigureModel(ag) || !a.modelsSupported() {
		return agent.Model{}
	}
	name := agent.NormalizeName(ag)
	list := a.modelCatalogs[name]
	_, capOpt, efforts, _ := effectiveLaunchCap(name, list, pref)
	eff := strings.TrimSpace(pref.Effort)
	fast := pref.Fast
	catalogLoaded := len(agent.DisplayModels(list)) > 0 || len(list.Efforts) > 0 || capOpt != nil
	if catalogLoaded {
		if eff != "" && !slices.ContainsFunc(efforts, func(e string) bool { return strings.EqualFold(e, eff) }) {
			eff = ""
		}
		fast = retainedFastOverride(name, list, capOpt, eff, fast)
	}
	return agent.ResolveLaunchModel(name, list, pref.Model, eff, fast)
}

func (a *app) startAgentWithPref(workspaceID, ag string) {
	if ag == "" {
		a.startTerminal(workspaceID, "")
		return
	}
	pref := a.agentPref(ag)
	a.startTerminalWith(workspaceID, ag, a.resolvedPrefModel(ag, pref), "")
}

func effortLabel(m locales.Messages, ef string) string {
	switch strings.ToLower(strings.TrimSpace(ef)) {
	case "":
		return m.CommonDefault()
	case "none":
		return m.LaunchEffortNone()
	case "minimal":
		return m.LaunchEffortMinimal()
	case "low":
		return m.LaunchEffortLow()
	case "medium":
		return m.LaunchEffortMedium()
	case "high":
		return m.LaunchEffortHigh()
	case "xhigh":
		return m.LaunchEffortXHigh()
	case "max":
		return m.LaunchEffortMax()
	case "ultra":
		return m.LaunchEffortUltra()
	default:
		return ef
	}
}

func (a *app) prefModelDisplayLabel(ag string, pref agentLaunchPref) string {
	id := strings.TrimSpace(pref.Model)
	if id == "" {
		return ""
	}
	name := agent.NormalizeName(ag)
	if opt := agent.FindDisplayModel(a.modelCatalogs[name], id); opt != nil && opt.Label != "" {
		return opt.Label
	}
	if strings.TrimSpace(pref.ModelLabel) != "" {
		return strings.TrimSpace(pref.ModelLabel)
	}
	return id
}

// drawLaunchSummary 用间距和图标排布已记住的自定义模型、档位与快速模式（遵守 design.md：不用「A · B」中点串与 Emoji）。
func (a *app) drawLaunchSummary(c *ui.Context, ag string, pref agentLaunchPref) {
	if pref.isEmpty() || !a.modelsSupported() {
		return
	}
	t, m := c.Theme(), L(c)
	modelLbl := a.prefModelDisplayLabel(ag, pref)
	ef := strings.TrimSpace(pref.Effort)
	fastOn := pref.Fast != nil && *pref.Fast
	fastOff := pref.Fast != nil && !*pref.Fast
	ui.Row(c).Gap(6).AlignItems(ui.Center).Shrink(1).Children(func() {
		if modelLbl != "" {
			ui.Text(c, modelLbl).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1)
		}
		if ef != "" {
			ui.Text(c, effortLabel(m, ef)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(0)
		}
		if fastOn {
			ui.Icon(c, iconBolt).FontSize(fsSmall).TextColor(t.Accent).Shrink(0)
		} else if fastOff {
			ui.Text(c, m.LaunchFastOff()).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(0)
		}
	})
}

// addAgentMenuItems 往标签栏「+」或侧栏工作区右键菜单添加各家 agent 启动项：
// 点击主区按记住的配置直接启动（A2）；悬停或点右侧「>」展开模型、思考深度、快速模式与提示词浮层。
func (a *app) addAgentMenuItems(c *ui.Context, m *popMenu, w workspace, paneIdx int, withShell bool, writable bool, useStartLabel bool) {
	lm := L(c)
	if writable && a.modelsSupported() {
		a.prewarmAgentModels()
	}
	agents := a.agentChoices()
	for _, ag := range agents {
		ag := ag
		title := agentTitle(ag)
		if useStartLabel {
			title = lm.TermStart(title)
		}
		it := m.Item(title).Lead(func() { agentIcon(c, ag, iconSize) }).Disabled(!writable)
		if agentCanConfigureModel(ag) && a.modelsSupported() {
			pref := a.agentPref(ag)
			if !pref.isEmpty() {
				it.Tail(func() { a.drawLaunchSummary(c, ag, pref) })
			}
			it.Panel(func(anchor ui.Element, inst uint64, closePanel, closeMenu func()) (bool, bool) {
				cur := a.agentPref(ag)
				return a.agentLaunchOverlay(c, anchor, agentLaunchPanelOpts{
					key:        fmt.Sprintf("menu-%s-%s-%d", w.ID, ag, inst),
					agent:      ag,
					pref:       &cur,
					showPrompt: true,
					onChange:   func(next agentLaunchPref) { a.saveAgentPref(ag, next) },
					onLaunch: func(next agentLaunchPref, prompt string) {
						a.saveAgentPref(ag, next)
						if paneIdx >= 0 && paneIdx != a.pane {
							a.focusColumn(&w, paneIdx, false)
						}
						a.startTerminalWith(w.ID, ag, a.resolvedPrefModel(ag, next), prompt)
						closeMenu()
					},
					onEscape: closePanel,
				})
			})
		}
		if it.Chosen() {
			if paneIdx >= 0 && paneIdx != a.pane {
				a.focusColumn(&w, paneIdx, false)
			}
			a.startAgentWithPref(w.ID, ag)
		}
	}
	if withShell {
		if len(agents) > 0 {
			m.Separator()
		}
		label := lm.TermName()
		if useStartLabel {
			label = lm.SidebarOpenTerminal()
		}
		it := m.Item(label).Lead(func() { agentIcon(c, "", iconSize) }).Disabled(!writable)
		if !useStartLabel {
			it.Keys(a.keyText("newTerminal"))
		}
		if it.Chosen() {
			if paneIdx >= 0 && paneIdx != a.pane {
				a.focusColumn(&w, paneIdx, false)
			}
			a.startTerminal(w.ID, "")
		}
	}
}

type agentLaunchPanelOpts struct {
	key            string
	agent          string
	pref           *agentLaunchPref
	showPrompt     bool
	closeOnOutside bool
	fresh          bool
	attach         ui.Anchor // 零值默认右侧展开
	target         ui.Anchor
	onChange       func(agentLaunchPref)
	onLaunch       func(agentLaunchPref, string)
	onEscape       func()
}

// agentLaunchOverlay 以独立 ui.Overlay + AttachTo 画出模型/档位/快速/提示词浮层：
// 不撑宽左栏、维持 PressedOutside 锚点链、率先消费 Esc 防止穿透关外层菜单或 Modal。
func (a *app) agentLaunchOverlay(c *ui.Context, anchor ui.Element, opts agentLaunchPanelOpts) (locked, hovered bool) {
	name := agent.NormalizeName(opts.agent)
	if a.launchPanel.key != opts.key || a.launchPanel.agent != name {
		a.launchPanel = launchPanelState{key: opts.key, agent: name}
	}
	a.ensureAgentModels(name, false)

	from, to := opts.attach, opts.target
	if from == 0 && to == 0 {
		from, to = ui.AnchorTopRight, ui.AnchorTopLeft
	}
	ui.Overlay(c, func() {
		panel := ui.Column(c.Key("launch-panel-"+opts.key)).Role(ui.RolePopup).AttachTo(anchor, from, to).Margin(0, 0, 0, 4).Cursor(ui.CursorDefault)
		floating(c, panel).Width(sz(340)).Padding(launchPanelPad).Gap(6)
		hovered = panel.Hovered()
		if opts.onEscape != nil && (panel.OverlayShortcut(0, ui.KeyEscape) || panel.Shortcut(0, ui.KeyEscape) || opts.closeOnOutside && !opts.fresh && panel.PressedOutside()) {
			a.launchPanel = launchPanelState{}
			opts.onEscape()
			return
		}
		locked = a.drawAgentLaunchContent(c, panel, opts)
	})
	return locked, hovered
}

// drawAgentLaunchContent 绘制配置浮层内部内容，返回当前是否因输入框聚焦或有文本而锁定（阻止左栏悬停切走）。
func (a *app) drawAgentLaunchContent(c *ui.Context, panel ui.Element, opts agentLaunchPanelOpts) (locked bool) {
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	name := agent.NormalizeName(opts.agent)
	list := a.modelCatalogs[name]
	loading := a.modelLoading[name]
	pref := opts.pref.clone()
	models := agent.DisplayModels(list)

	// 兼容已记忆的旧短别名或 Cursor 平铺 ID，匹配对应展示模型
	selOpt := agent.FindDisplayModel(list, pref.Model)
	selID := strings.TrimSpace(pref.Model)
	if selOpt != nil {
		selID = selOpt.ID
	}

	applyChange := func(next agentLaunchPref, targetOpt *agent.ModelOption) {
		// 对 Cursor 聚合模型：无论是显式选组，还是模型留「默认」但对默认组覆写了档位/快速模式，
		// 都持久化实际可直传给 cursor-agent 的真实变体 ID（同时保留 ModelLabel/Effort/Fast 供摘要与回显），
		// 避免冷启动未拉取模型列表时一键直启丢失默认组覆写或传出不存在的合成组 ID。
		if name == "cursor" && targetOpt != nil && len(targetOpt.Variants) > 0 &&
			(strings.TrimSpace(next.Model) != "" || strings.TrimSpace(next.Effort) != "" || next.Fast != nil) {
			if resolved := agent.ResolveLaunchModel(name, list, targetOpt.ID, next.Effort, next.Fast); resolved.Name != "" {
				next.Model = resolved.Name
				if strings.TrimSpace(next.ModelLabel) == "" {
					next.ModelLabel = targetOpt.Label
				}
			}
		}
		*opts.pref = next.clone()
		if opts.onChange != nil {
			opts.onChange(next)
		}
	}

	var searchFocused, searchSubmitted, searchComposing, promptFocused bool
	doLaunch := func() {
		if opts.onLaunch != nil {
			prompt := strings.TrimSpace(a.launchPanel.prompt)
			a.launchPanel = launchPanelState{}
			opts.onLaunch(*opts.pref, prompt)
		}
	}

	panel.Children(func() {
		// 1. 顶部搜索与刷新行
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Grow(1).MinWidth(0).Children(func() {
				in, _ := clearableField(c.Key("model-search-"+name), &a.launchPanel.query, m.LaunchSearchModels(agentTitle(name)))
				searchFocused = in.Focused()
				searchSubmitted = in.Submitted()
				searchComposing = in.Composing()
			})
			if loading {
				ui.Box(c).Size(compactBox(), compactBox()).Center().Shrink(0).Children(func() {
					ui.Spinner(c).Size(smallIcon(), smallIcon())
				})
			} else if pressable(iconButtonSized(c.Key("model-refresh-"+name), iconRefresh, m.CommonRefresh(), compactBox(), smallIcon())).Clicked() {
				a.ensureAgentModels(name, true)
			}
		})

		// 2. 模型列表（首项为「默认」，按可用宽度换行）
		query := strings.TrimSpace(a.launchPanel.query)
		lowQ := strings.ToLower(query)
		exactMatch := false
		var filtered []agent.ModelOption
		for _, opt := range models {
			if lowQ == "" ||
				strings.Contains(strings.ToLower(opt.Label), lowQ) ||
				strings.Contains(strings.ToLower(opt.ID), lowQ) ||
				slices.ContainsFunc(opt.Aliases, func(al string) bool { return strings.Contains(strings.ToLower(al), lowQ) }) {
				filtered = append(filtered, opt)
			}
			if lowQ != "" && (agent.OptionMatchesID(opt, query) || strings.EqualFold(opt.Label, query)) {
				exactMatch = true
			}
		}

		selectOption := func(opt agent.ModelOption) {
			next := pref
			next.Model, next.ModelLabel = opt.ID, opt.Label
			if len(opt.Efforts) == 0 || (next.Effort != "" && !slices.Contains(opt.Efforts, next.Effort)) {
				next.Effort = ""
			}
			next.Fast = retainedFastOverride(name, list, &opt, next.Effort, next.Fast)
			applyChange(next, &opt)
		}
		selectCustom := func(customID string) {
			next := pref
			next.Model, next.ModelLabel = customID, customID
			if name == "cursor" {
				next.Effort, next.Fast = "", nil
			}
			applyChange(next, nil)
		}
		if searchSubmitted && query != "" {
			// 优先精确命中 ID / 别名 / 展示名，再退回首个模糊匹配或自定义 ID
			pickedExact := false
			for _, opt := range filtered {
				if agent.OptionMatchesID(opt, query) || strings.EqualFold(opt.Label, query) {
					selectOption(opt)
					pickedExact = true
					break
				}
			}
			if !pickedExact {
				if len(filtered) > 0 {
					selectOption(filtered[0])
				} else {
					selectCustom(query)
				}
			}
			pref = opts.pref.clone()
			selOpt = agent.FindDisplayModel(list, pref.Model)
			selID = strings.TrimSpace(pref.Model)
			if selOpt != nil {
				selID = selOpt.ID
			}
		}

		defaultHint := ""
		if list.DefaultModel != "" {
			if defOpt := agent.FindDisplayModel(list, list.DefaultModel); defOpt != nil && defOpt.Label != "" {
				defaultHint = defOpt.Label
			} else {
				defaultHint = list.DefaultModel
			}
		}

		// 让滚动区域延伸到浮层右缘，并给覆盖式滚动条留出独立的操作空间。
		ui.Scroll(c.Key("model-scroll-"+name)).MaxHeight(sz(216)).Gap(launchModelGap).
			Margin(0, -launchPanelPad, 0, 0).Padding(0, launchModelScrollGutter, 0, 0).Children(func() {
			ui.Row(c).Gap(launchModelGap).Wrap().Role(ui.RoleRadioGroup).Children(func() {
				if lowQ == "" {
					drawModelChip(c, "default", m.CommonDefault(), defaultHint, selID == "", func() {
						next := pref
						next.Model, next.ModelLabel = "", ""
						if name == "cursor" {
							// 与手机端一致：Cursor 切回「默认」行清空档位与快速覆写，真正交回 Agent 自身默认
							next.Effort, next.Fast = "", nil
						} else {
							_, defCap, defEfforts, _ := effectiveLaunchCap(name, list, next)
							if next.Effort != "" && (len(defEfforts) == 0 || !slices.ContainsFunc(defEfforts, func(e string) bool { return strings.EqualFold(e, next.Effort) })) {
								next.Effort = ""
							}
							next.Fast = retainedFastOverride(name, list, defCap, next.Effort, next.Fast)
						}
						applyChange(next, nil)
					})
				}
				for _, opt := range filtered {
					opt := opt
					selected := selID != "" && strings.EqualFold(selID, opt.ID)
					note := ""
					if opt.Default && defaultHint == "" {
						note = m.CommonDefault()
					}
					drawModelChip(c, "model:"+opt.ID, opt.Label, note, selected, func() {
						selectOption(opt)
					})
				}
				if query != "" && !exactMatch {
					selected := strings.EqualFold(pref.Model, query)
					drawModelChip(c, "custom:"+query, m.LaunchUseCustomModel(query), "", selected, func() {
						selectCustom(query)
					})
				}
			})
			if loading && len(models) == 0 {
				ui.Row(c).Padding(6, 8).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Spinner(c).Size(smallIcon(), smallIcon())
					ui.Text(c, m.CommonLoading()).FontSize(fsSmall).TextColor(t.TextMuted)
				})
			} else if list.Error != "" && len(models) == 0 {
				ui.Row(c).Padding(6, 8).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.LaunchLoadModelsError()).FontSize(fsSmall).TextColor(t.TextMuted).Grow(1).SingleLine()
					if pressable(textButton(c.Key("model-retry-"+name), m.CommonRetry())).Clicked() {
						a.ensureAgentModels(name, true)
					}
				})
			}
		})

		// 3. 档位与快速模式芯片行（模型留「默认」且已知 DefaultModel 时按真实默认模型判定）
		var capOpt *agent.ModelOption
		var efforts []string
		var canFast bool
		selOpt, capOpt, efforts, canFast = effectiveLaunchCap(name, list, pref)
		if len(efforts) > 0 || canFast {
			hline(c)
			defFast := list.DefaultFast
			if name == "cursor" {
				defFast = false
			}
			fastOn := defFast
			if pref.Fast != nil {
				fastOn = *pref.Fast
			}
			drawFast := func() {
				drawChip(c, "fast-toggle", m.LaunchFast(), fastOn, iconBolt, func() {
					// 显式点击快速开关始终保留明确布尔覆写（true/false），nil 仅用于未设置或恢复默认
					next := pref
					v := !fastOn
					next.Fast = &v
					applyChange(next, capOpt)
				})
			}
			ui.Column(c).Gap(6).Children(func() {
				// 标题行左侧放「思考深度」、右侧放快速开关，避免档位多时快速开关落到下一行左侧
				if len(efforts) > 0 {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, m.LaunchEffortLabel()).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Spacer(c)
						if canFast {
							drawFast()
						}
					})
					ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
						drawChip(c, "eff-default", m.CommonDefault(), pref.Effort == "", nil, func() {
							next := pref
							next.Effort = ""
							next.Fast = retainedFastOverride(name, list, capOpt, "", next.Fast)
							applyChange(next, capOpt)
						})
						for _, ef := range efforts {
							ef := ef
							drawChip(c, "eff-"+ef, effortLabel(m, ef), strings.EqualFold(pref.Effort, ef), nil, func() {
								next := pref
								next.Effort = ef
								next.Fast = retainedFastOverride(name, list, capOpt, ef, next.Fast)
								applyChange(next, capOpt)
							})
						}
					})
				} else if canFast {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						drawFast()
					})
				}
			})
		}

		// 4. 可选初始提示词与底部操作栏（仅启动器模式）
		if opts.showPrompt {
			hline(c)
			area := fieldArea(c.Key("launch-prompt-"+name), &a.launchPanel.prompt, m.LaunchPromptPlaceholder(), sz(56))
			promptFocused = area.Focused()
			if promptFocused && a.pressedIn(area, "sendMessage") && !area.Composing() {
				doLaunch()
				return
			}
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if !pref.isEmpty() {
					if pressable(textButton(c.Key("launch-reset-"+name), m.CommonResetToDefault())).Clicked() {
						applyChange(agentLaunchPref{}, nil)
					}
				}
				ui.Spacer(c)
				startBtn := pressable(accentButton(c.Key("launch-go-"+name), m.LaunchStartTerminal())).Tooltip(a.withKey(m.LaunchStartTerminal(), "sendMessage"))
				if startBtn.Clicked() {
					doLaunch()
				}
			})
		} else if !pref.isEmpty() {
			hline(c)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if pressable(textButton(c.Key("picker-reset-"+name), m.CommonResetToDefault())).Clicked() {
					applyChange(agentLaunchPref{}, nil)
				}
			})
		}
	})

	if opts.showPrompt && !promptFocused && !searchComposing && a.pressedIn(panel, "sendMessage") {
		doLaunch()
	}

	_ = p
	return searchFocused || promptFocused || strings.TrimSpace(a.launchPanel.query) != "" || strings.TrimSpace(a.launchPanel.prompt) != ""
}

func drawModelChip(c *ui.Context, key, label, note string, selected bool, onClick func()) {
	t, p := c.Theme(), colors(c.Theme())
	chip := ui.Row(c.Key("m-"+key)).MaxWidthPercent(100).Padding(launchModelPadY, launchModelPadX).
		Gap(launchModelCheckGap).Radius(rRow).AlignItems(ui.Center).Focusable().Role(ui.RoleRadio).Label(label).Checked(selected)
	bg, fg := p.fill, t.Text
	switch {
	case selected:
		bg, fg = p.tint, t.Accent
	case chip.Hovered():
		bg = p.fillHi
	}
	pressable(chip.Background(chip.AnimateColor("bg", bg, hover))).Children(func() {
		var text ui.Element
		if note == "" {
			text = ui.Text(c, label)
		} else {
			text = ui.RichText(c, ui.Span{Text: label}, ui.Span{Text: "  " + note, Size: fsSmall, Color: t.TextMuted})
		}
		text.FontSize(fsBody).TextColor(fg).Wrap().Shrink(1).MinWidth(0)
		// 给对勾预留宽度，切换选中状态时整行不会重新排版。
		check := ui.Icon(c, iconCheck).FontSize(fsSmall).TextColor(t.Accent).Shrink(0)
		if !selected {
			check.Opacity(0)
		}
	})
	if chip.Clicked() {
		onClick()
	}
}

func drawChip(c *ui.Context, key, label string, active bool, icon *ui.SVG, onClick func()) {
	t, p := c.Theme(), colors(c.Theme())
	b := ui.Row(c.Key(key)).Padding(4, 8).Gap(4).Radius(rRow).AlignItems(ui.Center).Focusable().Role(ui.RoleButton).Label(label).Shrink(0)
	bg := p.fill
	switch {
	case active:
		bg = p.tint
	case b.Hovered():
		bg = p.fillHi
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	pressable(b)
	fg := t.TextMuted
	if active {
		fg = t.Accent
	}
	b.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(fsSmall).TextColor(fg).Shrink(0)
		}
		ui.Text(c, label).FontSize(fsSmall).TextColor(fg).SingleLine()
	})
	if b.Clicked() {
		onClick()
	}
}

// dialogModelChip 在新建工作区/派发对话框里画一枚可点开选模型浮层的摘要按钮。
func (a *app) dialogModelChip(c *ui.Context, key, ag string, pref *agentLaunchPref, open *bool) (escaped bool) {
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	b := ui.Row(c.Key(key)).Height(sz(28)).Padding(0, 8).Gap(6).Radius(rControl).AlignItems(ui.Center).Focusable().Role(ui.RoleButton).Label(m.LaunchConfigureAgent(agentTitle(ag)))
	chipInst := ui.Local(b, "launch-chip-inst", func() uint64 { return 0 })
	if b.Hovered() {
		// 悬停到配置按钮时提前预热该 agent 模型目录，不影响未碰按钮的弹窗调用序列
		a.ensureAgentModels(ag, false)
	}
	bg := p.fill
	if *open {
		bg = p.tint
	} else if b.Hovered() {
		bg = p.fillHi
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	pressable(b)
	b.Children(func() {
		if pref.isEmpty() {
			ui.Text(c, m.CommonDefault()).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
		} else {
			a.drawLaunchSummary(c, ag, *pref)
		}
		ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
	})
	wasOpen := *open
	if b.Clicked() {
		*open = !*open
		if *open {
			*chipInst = launchPanelSeq.Add(1)
		}
	}
	if *open {
		a.agentLaunchOverlay(c, b, agentLaunchPanelOpts{
			key:            fmt.Sprintf("%s-%d", key, *chipInst),
			agent:          ag,
			pref:           pref,
			showPrompt:     false,
			closeOnOutside: true,
			fresh:          !wasOpen,
			attach:         ui.AnchorBottomStart,
			target:         ui.AnchorTopStart,
			onEscape: func() {
				*open = false
				escaped = true
			},
		})
	}
	return escaped
}
