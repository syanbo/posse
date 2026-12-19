package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/aibrands"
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
	return slices.Contains(agent.Known, agent.NormalizeName(ag))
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
	a.modelCatalogRev++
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
			a.modelCatalogRev++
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
	} else if name != "opencode" {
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

// resolvedPrefModel 将界面记忆或草稿配置解析为传给常驻进程的真实 agent.Model（含默认模型能力裁切）。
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

// drawLaunchSummary 用间距和图标排布已记住的自定义模型、档位与快速模式（遵守 design.md：不用「A · B」中点串与 Emoji）。
func drawLaunchSummary(pref agentLaunchPref) {
	m := L()
	modelLbl := strings.TrimSpace(pref.Model)
	if saved := strings.TrimSpace(pref.ModelLabel); modelLbl != "" && saved != "" {
		modelLbl = saved
	}
	ef := strings.TrimSpace(pref.Effort)
	ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Shrink(1)).Children(func() {
		if modelLbl != "" {
			mutedText(modelLbl, s.SingleLine(true), s.Shrink(1))
		}
		if ef != "" {
			mutedText(effortLabel(m, ef), s.SingleLine(true), s.NoShrink(true))
		}
		if pref.Fast != nil && *pref.Fast {
			styledIcon(iconBolt, fsSmall, s.Palette.Accent)
		} else if pref.Fast != nil && !*pref.Fast {
			mutedText(m.LaunchFastOff(), s.SingleLine(true), s.NoShrink(true))
		}
	})
}

func drawLaunchSummaryValue(m locales.Messages, pref agentLaunchPref, canInh, modelInh, effortInh bool) {
	switch {
	case canInh && modelInh && effortInh:
		mutedText(m.LarkInherit(), s.SingleLine(true))
	case canInh && !modelInh && !effortInh && pref.isEmpty():
		mutedText(m.LarkModelAgentDefault(), s.SingleLine(true))
	case canInh:
		sum := pref.clone()
		if modelInh {
			sum.Model, sum.ModelLabel = m.LarkInherit(), m.LarkInherit()
		} else if strings.TrimSpace(sum.Model) == "" {
			sum.Model, sum.ModelLabel = m.LarkModelAgentDefault(), m.LarkModelAgentDefault()
		}
		if effortInh {
			sum.Effort = m.LarkInherit()
		}
		drawLaunchSummary(sum)
	case pref.isEmpty():
		mutedText(m.CommonDefault(), s.SingleLine(true))
	default:
		drawLaunchSummary(pref)
	}
}

func parentModelLookup(name, raw string) string {
	lookup := strings.TrimSpace(raw)
	if lookup == "" {
		return ""
	}
	switch name {
	case "antigravity":
		if base, _, ok := agent.SplitAntigravityModelEffort(lookup); ok {
			return base
		}
	case "opencode":
		if base, _, ok := agent.SplitOpenCodeModelVariant(lookup); ok {
			return base
		}
	}
	return lookup
}

// addAgentMenuItems 往标签栏「+」或侧栏工作区右键菜单添加各家 agent 启动项：
// 点击主区按记住的配置直接启动（A2）；悬停或点右侧「>」展开模型、思考深度、快速模式与提示词浮层。
func (a *app) addAgentMenuItems(m *popMenu, w workspace, paneIdx int, withShell bool, writable bool, useStartLabel bool) {
	lm := L()
	models := a.modelsSupported()
	if writable && models {
		a.prewarmAgentModels()
	}
	focusPane := func() {
		if paneIdx >= 0 && paneIdx != a.pane {
			a.focusColumn(&w, paneIdx, false)
		}
	}
	agents := a.agentChoices()
	for _, ag := range agents {
		ag := ag
		title := agentTitle(ag)
		if useStartLabel {
			title = lm.TermStart(title)
		}
		configurable := models && agentCanConfigureModel(ag)
		var pref agentLaunchPref
		if configurable {
			pref = a.agentPref(ag)
		}
		it := agentMenuItem(m, ag, title, pref).Disabled(!writable)
		if configurable {
			it.Panel(func(h menuPanelHost) {
				a.agentLaunchOverlay(h.anchor, agentLaunchPanelOpts{
					key:        fmt.Sprintf("menu-%s-%s-%d", w.ID, ag, h.inst),
					agent:      ag,
					pref:       agentMenuDraft(h.st, ag, pref),
					showPrompt: true,
					noAnimate:  h.noAnimate,
					onHover:    h.setHovered,
					onLock:     h.setLocked,
					onLaunch: func(next agentLaunchPref, prompt string) {
						a.saveAgentPref(ag, next)
						focusPane()
						a.startTerminalWith(w.ID, ag, a.resolvedPrefModel(ag, next), prompt)
						h.closeMenu()
					},
					onEscape: h.closePanel,
				})
			})
		}
		if it.Chosen() {
			focusPane()
			a.startAgentWithPref(w.ID, ag)
		}
	}
	hasRolesItem := false
	if !a.remoteHost() {
		a.ensureRolesLoaded()
		if roles := a.availableGlobalRoles(); len(roles) > 0 {
			hasRolesItem = true
			if len(agents) > 0 {
				m.Separator()
			}
			m.Submenu(lm.BotsLaunchMenu(), func(sm *popMenu) {
				for _, r := range roles {
					r := r
					it := sm.Item(r.Name).Lead(func() {
						a.roleAvatar(r, iconSize)
					}).Tail(func() {
						roleMenuTail(lm, r)
					}).Disabled(!writable)
					if it.Chosen() {
						focusPane()
						a.startRoleTerminal(w.ID, r.ID)
					}
				}
				sm.Separator()
				if sm.Item(lm.BotsManageMenu()).Icon(iconRole).Chosen() {
					a.openRolesWindow()
				}
			}).Icon(iconRole).Disabled(!writable)
		}
	}
	if withShell {
		if len(agents) > 0 && !hasRolesItem {
			m.Separator()
		}
		label := lm.TermName()
		if useStartLabel {
			label = lm.SidebarOpenTerminal()
		}
		it := m.Item(label).Lead(func() { agentIcon("", iconSize) }).Disabled(!writable)
		if !useStartLabel {
			it.Keys(a.keyText("newTerminal"))
		}
		if it.Chosen() {
			focusPane()
			a.startTerminal(w.ID, "")
		}
	}
}

func agentMenuItem(m *popMenu, ag, title string, pref agentLaunchPref) *menuItem {
	it := m.Item(title).Lead(func() { agentIcon(ag, iconSize) })
	if !pref.isEmpty() {
		it.Tail(func() { drawLaunchSummary(pref) })
	}
	return it
}

type launchLocalKey struct {
	el  ui.Element
	key string
}

var (
	launchLocalMu sync.Mutex
	launchLocals  = map[launchLocalKey]any{}
)

// launchLocalOf 为挂载在 el 上的局部状态提供与组件生命周期一致的存储，卸载时自动回收。
func launchLocalOf[T any](el ui.Element, key string, init func() T) *T {
	if el == (ui.Element{}) {
		v := init()
		return &v
	}
	k := launchLocalKey{el: el, key: key}
	launchLocalMu.Lock()
	if cur, ok := launchLocals[k]; ok {
		launchLocalMu.Unlock()
		return cur.(*T)
	}
	v := init()
	ptr := &v
	launchLocals[k] = ptr
	launchLocalMu.Unlock()
	ui.OnCleanup(func() {
		launchLocalMu.Lock()
		delete(launchLocals, k)
		launchLocalMu.Unlock()
	})
	return ptr
}

// 草稿随整张菜单存活，悬停切换后还能回来继续编辑，整张菜单关闭时丢弃。
func agentMenuDraft(st *menuState, ag string, saved agentLaunchPref) *agentLaunchPref {
	return menuDraftOf(st, "launch-draft-"+ag, saved.clone)
}

type agentLaunchPanelOpts struct {
	key            string
	agent          string
	pref           *agentLaunchPref
	submitLabel    string
	showPrompt     bool
	hideFast       bool
	allowInherit   bool
	modelInherit   *bool
	effortInherit  *bool
	parentModel    string
	parentEffort   string
	onChange       func(modelChanged, effortChanged bool)
	onHover        func(bool)
	onLock         func(bool)
	closeOnOutside bool
	fresh          bool
	noAnimate      bool
	place          ui.Placement // 零值默认右侧展开
	onLaunch       func(agentLaunchPref, string)
	onEscape       func()
}

type modelChipOpts struct {
	hideFast      bool
	allowInherit  bool
	modelInherit  *bool
	effortInherit *bool
	parentModel   string
	parentEffort  string
	onChange      func(modelChanged, effortChanged bool)
}

// agentLaunchOverlay 以独立 ui.AttachTo 画出模型/档位/快速/提示词浮层：
// 不撑宽左栏、维持 OnPressOutside 锚点链、率先消费 Esc 防止穿透关外层菜单或 Dialog。
func (a *app) agentLaunchOverlay(anchor ui.Element, opts agentLaunchPanelOpts) (locked, hovered bool) {
	name := agent.NormalizeName(opts.agent)
	if a.launchPanel.key != opts.key || a.launchPanel.agent != name {
		a.launchPanel = launchPanelState{key: opts.key, agent: name}
	}
	a.ensureAgentModels(name, false)

	place := opts.place
	if place == (ui.Placement{}) {
		place = ui.Placement{Side: ui.SideRight, Align: s.Start, Offset: 4}
	}
	ui.AttachTo(anchor, place, func(panel ui.Element) {
		panel.Key("launch-panel-" + opts.key).Role(ui.RolePopup).Style(s.Cursor(s.CursorDefault))
		if opts.noAnimate {
			floatingStatic(panel).Style(s.Width(sz(340)), s.Padding(launchPanelPad), s.Gap(6))
		} else {
			floating(panel).Style(s.Width(sz(340)), s.Padding(launchPanelPad), s.Gap(6))
		}
		if opts.onHover != nil {
			panel.OnHover(func(in bool) {
				hovered = in
				opts.onHover(in)
			})
		}
		if opts.onEscape != nil {
			dismiss := func() {
				a.launchPanel = launchPanelState{}
				opts.onEscape()
			}
			panel.OverlayShortcut(0, ui.KeyEscape, dismiss)
			panel.OnShortcut(0, ui.KeyEscape, dismiss)
			if opts.closeOnOutside {
				panel.OnPressOutside(dismiss)
			}
		}
		locked = a.drawAgentLaunchContent(panel, opts)
	})
	return locked, hovered
}

// drawAgentLaunchContent 绘制配置浮层内部内容，返回当前是否因输入框聚焦或有文本而锁定（阻止左栏悬停切走）。
func (a *app) drawAgentLaunchContent(panel ui.Element, opts agentLaunchPanelOpts) (locked bool) {
	m := L()
	name := agent.NormalizeName(opts.agent)
	curList := func() agent.ModelList { return a.modelCatalogs[name] }
	curPref := func() agentLaunchPref { return opts.pref.clone() }
	isModelInheriting := func() bool { return opts.allowInherit && opts.modelInherit != nil && *opts.modelInherit }
	isEffortInheriting := func() bool { return opts.allowInherit && opts.effortInherit != nil && *opts.effortInherit }

	type launchSyncSnap struct {
		catalogRev   uint64
		loading      bool
		listLen      int
		listDef      string
		listErr      string
		model        string
		modelLabel   string
		effort       string
		fastState    int8 // 0=nil, 1=false, 2=true
		modelInh     bool
		effortInh    bool
		query        string
		theme        *ui.Theme
		reduceMotion bool
	}
	curSnap := func() launchSyncSnap {
		list := curList()
		pref := curPref()
		fastState := int8(0)
		if pref.Fast != nil {
			if *pref.Fast {
				fastState = 2
			} else {
				fastState = 1
			}
		}
		var th *ui.Theme
		var rm bool
		if ui.InWindow() {
			c := ui.Current()
			th = currentTheme(c)
			rm = reduceMotion(c)
		}
		return launchSyncSnap{
			catalogRev:   a.modelCatalogRev,
			loading:      a.modelLoading[name],
			listLen:      len(list.Models),
			listDef:      list.DefaultModel,
			listErr:      list.Error,
			model:        pref.Model,
			modelLabel:   pref.ModelLabel,
			effort:       pref.Effort,
			fastState:    fastState,
			modelInh:     isModelInheriting(),
			effortInh:    isEffortInheriting(),
			query:        a.launchPanel.query,
			theme:        th,
			reduceMotion: rm,
		}
	}
	panelRev := ui.NewSignal(uint64(0)).OwnedWrite()
	lastSnap := ui.Untrack(curSnap)
	bumpPanel := func() {
		lastSnap = ui.Untrack(curSnap)
		panelRev.Update(func(n uint64) uint64 { return n + 1 })
	}
	// 仅在模型目录、当前配置、搜索词或主题确实变化时刷新浮层芯片，避免无关全局 markDirty 销毁按下中的芯片。
	ui.Watch(func() launchSyncSnap {
		a.sigs.track()
		return curSnap()
	}, func(now, _ launchSyncSnap) {
		if now != lastSnap {
			lastSnap = now
			panelRev.Update(func(n uint64) uint64 { return n + 1 })
		}
	})

	applyChange := func(next agentLaunchPref) {
		if opts.hideFast {
			next.Fast = nil
		}
		*opts.pref = next.clone()
	}
	notifyChange := func(modelChanged, effortChanged bool) {
		if opts.onChange != nil && (modelChanged || effortChanged) {
			opts.onChange(modelChanged, effortChanged)
		}
		bumpPanel()
	}

	var searchIn *ui.TextInputElement
	var promptArea *ui.TextAreaElement
	var searchFocused, promptFocused bool
	updateLocked := func() bool {
		v := searchFocused || promptFocused || strings.TrimSpace(a.launchPanel.query) != "" || strings.TrimSpace(a.launchPanel.prompt) != ""
		if opts.onLock != nil {
			opts.onLock(v)
		}
		return v
	}

	doLaunch := func() {
		if opts.onLaunch != nil {
			prompt := strings.TrimSpace(a.launchPanel.prompt)
			a.launchPanel = launchPanelState{}
			opts.onLaunch(*opts.pref, prompt)
			a.markDirty()
		}
	}

	filterModels := func(list agent.ModelList, rawQuery string) (query string, filtered []agent.ModelOption, exactMatch bool) {
		query = strings.TrimSpace(rawQuery)
		lowQ := strings.ToLower(query)
		for _, opt := range agent.DisplayModels(list) {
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
		return query, filtered, exactMatch
	}

	selectOption := func(opt agent.ModelOption) {
		list := curList()
		next := curPref()
		next.Model, next.ModelLabel = opt.ID, opt.Label
		effortChanged := false
		if opts.modelInherit != nil {
			*opts.modelInherit = false
		}
		if isEffortInheriting() {
			if pe := strings.TrimSpace(opts.parentEffort); pe != "" && len(opt.Efforts) > 0 && !slices.ContainsFunc(opt.Efforts, func(e string) bool { return strings.EqualFold(e, pe) }) {
				*opts.effortInherit = false
				next.Effort = ""
				effortChanged = true
			}
		} else if len(opt.Efforts) == 0 || (next.Effort != "" && !slices.ContainsFunc(opt.Efforts, func(e string) bool { return strings.EqualFold(e, next.Effort) })) {
			if next.Effort != "" {
				next.Effort = ""
				effortChanged = true
			}
		}
		next.Fast = retainedFastOverride(name, list, &opt, next.Effort, next.Fast)
		applyChange(next)
		notifyChange(true, effortChanged)
	}
	selectCustom := func(customID string) {
		next := curPref()
		next.Model, next.ModelLabel = customID, customID
		if opts.modelInherit != nil {
			*opts.modelInherit = false
		}
		applyChange(next)
		notifyChange(true, false)
	}

	syncField := func(ptr *string, onEdit func()) *ui.Signal[string] {
		sig := ui.NewSignal(*ptr).OwnedWrite()
		ui.Watch(sig.Get, func(v, _ string) {
			if *ptr != v {
				*ptr = v
			}
			if onEdit != nil {
				onEdit()
			}
			updateLocked()
		})
		ui.Watch(a.sigs.track, func(_, _ uint64) {
			if sig.Peek() != *ptr {
				sig.Set(*ptr)
			}
		})
		return sig
	}
	querySig := syncField(&a.launchPanel.query, bumpPanel)

	panel.Children(func() {
		// 1. 顶部搜索与刷新行（搜索框保持稳定节点，不随选项切换重建导致丢焦点）
		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
				searchIn = fieldBox(querySig, &a.launchPanel.query, m.LaunchSearchModels(agentTitle(name)), 0, 0, true, nil, func() {
					bumpPanel()
					updateLocked()
				})
				searchIn.Element.OnFocus(func(f bool) {
					searchFocused = f
					if f && querySig.Peek() != a.launchPanel.query {
						querySig.Set(a.launchPanel.query)
					}
					updateLocked()
				})
				searchIn.OnSubmit(func() {
					list := curList()
					q, filtered, _ := filterModels(list, a.launchPanel.query)
					if q == "" {
						return
					}
					// 优先精确命中 ID / 别名 / 展示名，再退回首个模糊匹配或自定义 ID
					for _, opt := range filtered {
						if agent.OptionMatchesID(opt, q) || strings.EqualFold(opt.Label, q) {
							selectOption(opt)
							return
						}
					}
					if len(filtered) > 0 {
						selectOption(filtered[0])
					} else {
						selectCustom(q)
					}
				})
			})
			ui.Dynamic(func() {
				panelRev.Get()
				if a.modelLoading[name] {
					ui.Box().Style(s.Width(compactBox()), s.Height(compactBox()), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
						hexSpinner(smallIcon(), s.Palette.TextMuted, "")
					})
				} else {
					pressable(iconButtonSized(iconRefresh, m.CommonRefresh(), compactBox(), smallIcon())).OnClick(func() {
						a.ensureAgentModels(name, true)
						bumpPanel()
					})
				}
			})
		})

		// 2. 模型列表（ScrollView 保持稳定，选中切换不重置滚动位置）
		ui.ScrollView().Key("model-scroll-"+name).Style(s.MaxHeight(sz(216)), s.Gap(launchModelGap), s.Margin(0, -launchPanelPad, 0, 0), s.Padding(0, launchModelScrollGutter, 0, 0)).Children(func() {
			ui.Dynamic(func() {
				panelRev.Get()
				list := curList()
				loading := a.modelLoading[name]
				pref := curPref()
				models := agent.DisplayModels(list)
				modelInheriting := isModelInheriting()
				selOpt := agent.FindDisplayModel(list, pref.Model)
				selID := strings.TrimSpace(pref.Model)
				if selOpt != nil {
					selID = selOpt.ID
				}
				query, filtered, exactMatch := filterModels(list, a.launchPanel.query)
				lowQ := strings.ToLower(query)

				defaultHint := ""
				if list.DefaultModel != "" {
					if defOpt := agent.FindDisplayModel(list, list.DefaultModel); defOpt != nil && defOpt.Label != "" {
						defaultHint = defOpt.Label
					} else {
						defaultHint = list.DefaultModel
					}
				}

				ui.Row().Style(s.Gap(launchModelGap), s.Wrap(true)).Role(ui.RoleRadioGroup).Children(func() {
					if lowQ == "" {
						if opts.allowInherit && opts.modelInherit != nil {
							parentHint := ""
							if lookup := parentModelLookup(name, opts.parentModel); lookup != "" {
								if po := agent.FindDisplayModel(list, lookup); po != nil && po.Label != "" {
									parentHint = po.Label
								} else {
									parentHint = strings.TrimSpace(opts.parentModel)
								}
							}
							drawModelChip("inherit", m.LarkInherit(), parentHint, "", modelInheriting, func() {
								*opts.modelInherit = true
								next := curPref()
								next.Model, next.ModelLabel = "", ""
								effortChanged := false
								if !isEffortInheriting() && next.Effort != "" {
									if lookup := parentModelLookup(name, opts.parentModel); lookup != "" {
										if po := agent.FindDisplayModel(curList(), lookup); po != nil && len(po.Efforts) > 0 &&
											!slices.ContainsFunc(po.Efforts, func(e string) bool { return strings.EqualFold(e, next.Effort) }) {
											next.Effort = ""
											effortChanged = true
										}
									}
								}
								applyChange(next)
								notifyChange(true, effortChanged)
							})
						}
						defLabel := m.CommonDefault()
						if opts.allowInherit {
							defLabel = m.LarkModelAgentDefault()
						}
						drawModelChip("default", defLabel, defaultHint, "", !modelInheriting && selID == "", func() {
							if opts.modelInherit != nil {
								*opts.modelInherit = false
							}
							curL := curList()
							next := curPref()
							next.Model, next.ModelLabel = "", ""
							effortChanged := false
							if !isEffortInheriting() {
								_, defCap, defEfforts, _ := effectiveLaunchCap(name, curL, next)
								if next.Effort != "" && (len(defEfforts) == 0 || !slices.ContainsFunc(defEfforts, func(e string) bool { return strings.EqualFold(e, next.Effort) })) {
									next.Effort = ""
									effortChanged = true
								}
								next.Fast = retainedFastOverride(name, curL, defCap, next.Effort, next.Fast)
							}
							applyChange(next)
							notifyChange(true, effortChanged)
						})
					}
					for _, opt := range filtered {
						opt := opt
						selected := !modelInheriting && selID != "" && strings.EqualFold(selID, opt.ID)
						note := ""
						if opt.Default && defaultHint == "" {
							note = m.CommonDefault()
						}
						brand, _ := aibrands.MatchModel(name, opt.ID, opt.Label)
						drawModelChip("model:"+opt.ID, opt.Label, note, brand.Slug, selected, func() {
							selectOption(opt)
						})
					}
					if query != "" && !exactMatch {
						selected := !modelInheriting && strings.EqualFold(pref.Model, query)
						qCopy := query
						brand, _ := aibrands.MatchModel(name, qCopy, "")
						drawModelChip("custom:"+qCopy, m.LaunchUseCustomModel(qCopy), "", brand.Slug, selected, func() {
							selectCustom(qCopy)
						})
					}
				})
				if loading && len(models) == 0 {
					ui.Row().Style(s.Padding(6, 8), s.Gap(6), s.Align(s.Center)).Children(func() {
						hexSpinner(smallIcon(), s.Palette.Accent, "")
						mutedText(m.CommonLoading())
					})
				} else if list.Error != "" && len(models) == 0 {
					ui.Row().Style(s.Padding(6, 8), s.Gap(6), s.Align(s.Center)).Children(func() {
						mutedText(m.LaunchLoadModelsError(), s.Grow(1), s.SingleLine(true))
						pressable(textButton(m.CommonRetry())).OnClick(func() {
							a.ensureAgentModels(name, true)
							bumpPanel()
						})
					})
				}
			})
		})

		// 3. 档位与快速模式芯片行（模型留「默认」且已知 DefaultModel 时按真实默认模型判定；
		//    继承父级模型时按父级模型判定可用档位，避免父级用 Carbon 时误提供 xhigh）
		resolveCap := func(list agent.ModelList, pref agentLaunchPref) (*agent.ModelOption, []string, bool) {
			capPref := pref
			if isModelInheriting() {
				if lookup := parentModelLookup(name, opts.parentModel); lookup != "" {
					capPref.Model = lookup
				}
			}
			_, capOpt, efforts, canFast := effectiveLaunchCap(name, list, capPref)
			if opts.hideFast {
				canFast = false
			}
			return capOpt, efforts, canFast
		}

		ui.Dynamic(func() {
			panelRev.Get()
			list := curList()
			pref := curPref()
			effortInheriting := isEffortInheriting()
			_, efforts, canFast := resolveCap(list, pref)
			if len(efforts) == 0 && !canFast {
				return
			}
			hline()
			fastOn := list.DefaultFast
			if pref.Fast != nil {
				fastOn = *pref.Fast
			}
			drawFast := func() {
				drawChip("fast-toggle", m.LaunchFast(), fastOn, iconBolt, func() {
					// 显式点击快速开关始终保留明确布尔覆写（true/false），nil 仅用于未设置或恢复默认
					curL := curList()
					next := curPref()
					curFast := curL.DefaultFast
					if next.Fast != nil {
						curFast = *next.Fast
					}
					v := !curFast
					next.Fast = &v
					applyChange(next)
					bumpPanel()
				})
			}
			selectEffort := func(ef string) {
				if opts.effortInherit != nil {
					*opts.effortInherit = false
				}
				curL := curList()
				next := curPref()
				capOpt, _, _ := resolveCap(curL, next)
				next.Effort = ef
				next.Fast = retainedFastOverride(name, curL, capOpt, ef, next.Fast)
				applyChange(next)
				notifyChange(false, true)
			}
			ui.Column().Style(s.Gap(6)).Children(func() {
				// 标题行左侧放「思考深度」、右侧放快速开关，避免档位多时快速开关落到下一行左侧
				if len(efforts) > 0 {
					ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
						mutedText(m.LaunchEffortLabel(), s.NoShrink(true))
						ui.Spacer()
						if canFast {
							drawFast()
						}
					})
					ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
						if opts.allowInherit && opts.effortInherit != nil {
							drawChip("eff-inherit", m.LarkInherit(), effortInheriting, nil, func() {
								*opts.effortInherit = true
								next := curPref()
								next.Effort = ""
								applyChange(next)
								notifyChange(false, true)
							})
						}
						drawChip("eff-default", m.CommonDefault(), !effortInheriting && pref.Effort == "", nil, func() {
							selectEffort("")
						})
						for _, ef := range efforts {
							ef := ef
							drawChip("eff-"+ef, effortLabel(m, ef), !effortInheriting && strings.EqualFold(pref.Effort, ef), nil, func() {
								selectEffort(ef)
							})
						}
					})
				} else if canFast {
					ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
						drawFast()
					})
				}
			})
		})

		// 4. 可选初始提示词（保持稳定节点不随点选重建）与底部操作栏
		if opts.showPrompt {
			hline()
			promptSig := syncField(&a.launchPanel.prompt, nil)
			promptArea = fieldAreaSig(promptSig, m.LaunchPromptPlaceholder(), sz(56))
			promptArea.Element.OnFocus(func(f bool) {
				promptFocused = f
				updateLocked()
			})
			if opts.onLaunch != nil {
				a.bindShortcutIn(promptArea.Element, "sendMessage", func() {
					if !promptArea.Composing() {
						doLaunch()
					}
				})
			}
		}
		ui.Dynamic(func() {
			panelRev.Get()
			pref := curPref()
			canReset := !pref.isEmpty() || (opts.allowInherit && (!isModelInheriting() || !isEffortInheriting()))
			if opts.onLaunch == nil && !canReset {
				return
			}
			if !opts.showPrompt {
				hline()
			}
			ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Justify(s.End)).Children(func() {
				if canReset {
					pressable(textButton(m.CommonResetToDefault())).OnClick(func() {
						if opts.allowInherit {
							if opts.modelInherit != nil {
								*opts.modelInherit = true
							}
							if opts.effortInherit != nil {
								*opts.effortInherit = true
							}
						}
						applyChange(agentLaunchPref{})
						notifyChange(true, true)
					})
				}
				if opts.onLaunch != nil {
					ui.Spacer()
					label := opts.submitLabel
					if label == "" {
						label = m.LaunchStartTerminal()
					}
					pressable(accentButton(label)).Tooltip(a.withKey(label, "sendMessage")).OnClick(func() {
						doLaunch()
					})
				}
			})
		})
	})

	if opts.onLaunch != nil {
		a.bindShortcutIn(panel, "sendMessage", func() {
			if searchIn != nil && searchIn.Composing() {
				return
			}
			if promptArea != nil && promptArea.Focused() {
				return
			}
			doLaunch()
		})
	}

	return updateLocked()
}

func drawModelChip(key, label, note, brandSlug string, selected bool, onClick func()) {
	_, p := curPalette()
	chip := ui.Row().Key("m-"+key).Style(
		s.MaxWidth(s.Percent(100)), s.Padding(launchModelPadY, launchModelPadX), s.Gap(launchModelCheckGap), s.Radius(rRow), s.Align(s.Center),
		hoverColorTransition,
	).Focusable().Role(ui.RoleRadio).Label(label).Checked(selected)
	fg := s.Palette.Text
	if selected {
		fg = s.Palette.Accent
		chip.Style(s.Background(p.tint))
	} else {
		chip.Style(s.Background(p.fill), s.Hover(s.Background(p.fillHi)))
	}
	pressable(chip).Children(func() {
		if brandSlug != "" {
			drawAIBrandModelIcon(brandSlug, fsSmall, fg)
		}
		var text ui.Element
		if note == "" {
			text = ui.Text(label)
		} else {
			text = ui.RichText(func() {
				ui.Text(label)
				mutedText("  " + note)
			})
		}
		text.Style(s.FontSize(fsBody), s.TextColor(fg), s.Wrap(true), s.Shrink(1), s.MinWidth(0))
		// 给对勾预留宽度，切换选中状态时整行不会重新排版。
		check := styledIcon(iconCheck, fsSmall, s.Palette.Accent)
		if !selected {
			check.Style(ui.LiveOpacity(float32(0)))
		}
	})
	chip.OnClick(onClick)
}

func drawChip(key, label string, active bool, icon *ui.SVG, onClick func()) {
	_, p := curPalette()
	b := ui.Row().Key(key).Style(
		s.Padding(4, 8), s.Gap(4), s.Radius(rRow), s.Align(s.Center), s.NoShrink(true),
		hoverColorTransition,
	).Focusable().Role(ui.RoleButton).Label(label)
	fg := s.Palette.TextMuted
	if active {
		fg = s.Palette.Accent
		b.Style(s.Background(p.tint))
	} else {
		b.Style(s.Background(p.fill), s.Hover(s.Background(p.fillHi)))
	}
	pressable(b).Children(func() {
		if icon != nil {
			styledIcon(icon, fsSmall, fg)
		}
		smallText(label, fg, s.SingleLine(true))
	})
	b.OnClick(onClick)
}

// dialogModelChip 在新建工作区对话框里画一枚可点开选模型浮层的摘要按钮。
func (a *app) dialogModelChip(key, ag string, pref *agentLaunchPref, open *bool) (escaped bool) {
	return a.dialogModelChipWith(key, ag, pref, open, modelChipOpts{})
}

// dialogModelChipWith 是桌面端统一的表单模型选择基础组件（供新建工作区、讨论成员与飞书配置共用）。
func (a *app) dialogModelChipWith(key, ag string, pref *agentLaunchPref, open *bool, opts modelChipOpts) (escaped bool) {
	m := L()
	name := agent.NormalizeName(ag)
	b := ui.Row().Key(key).Style(
		s.Height(sz(28)), s.Padding(0, 8), s.Gap(6), s.Radius(rControl), s.Align(s.Center),
		hoverColorTransition,
	).Focusable().Role(ui.RoleButton).Label(m.LaunchConfigureAgent(agentTitle(ag)))
	chipInst := launchLocalOf(b, "launch-chip-inst", func() uint64 { return 0 })
	summary := launchLocalOf(b, "launch-chip-summary", pref.clone)
	sumInh := launchLocalOf(b, "launch-chip-inherit", func() [2]bool { return [2]bool{} })
	openSig := ui.NewSignal(*open).OwnedWrite()
	summaryRev := ui.NewSignal(uint64(0)).OwnedWrite()
	syncSummary := func() {
		*summary = pref.clone()
		if summary.Model != "" && summary.ModelLabel == "" {
			if opt := agent.FindDisplayModel(a.modelCatalogs[name], summary.Model); opt != nil && opt.Label != "" {
				summary.ModelLabel = opt.Label
			}
		}
		*sumInh = [2]bool{
			opts.allowInherit && opts.modelInherit != nil && *opts.modelInherit,
			opts.allowInherit && opts.effortInherit != nil && *opts.effortInherit,
		}
		summaryRev.Update(func(n uint64) uint64 { return n + 1 })
	}
	if !*open {
		syncSummary()
	}
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		if openSig.Peek() != *open {
			openSig.Set(*open)
		}
		if !*open {
			syncSummary()
		}
	})
	hoveredSig := ui.NewSignal(false).OwnedWrite()
	b.OnHover(func(in bool) {
		hoveredSig.Set(in)
		if in {
			// 悬停到配置按钮时提前预热该 agent 模型目录，不影响未碰按钮的弹窗调用序列
			a.ensureAgentModels(ag, false)
		}
	})
	b.Style(
		s.Background(func() s.Color {
			_, p := curPalette()
			if openSig.Get() {
				return p.tint
			}
			if hoveredSig.Get() {
				return p.fillHi
			}
			return p.fill
		}),
	)
	pressable(b)
	b.Children(func() {
		ui.Dynamic(func() {
			summaryRev.Get()
			drawLaunchSummaryValue(m, *summary, opts.allowInherit, sumInh[0], sumInh[1])
		})
		ui.Icon(iconChevron).Style(s.FontSize(fsSmall), s.TextColor(func() s.Color { _, p := curPalette(); return p.faint }), s.NoShrink(true))
	})
	b.OnClick(func() {
		*open = !*open
		if *open {
			*chipInst = launchPanelSeq.Add(1)
		} else {
			syncSummary()
		}
		openSig.Set(*open)
	})
	ui.Show(openSig.Get, func() {
		a.agentLaunchOverlay(b, agentLaunchPanelOpts{
			key:            fmt.Sprintf("%s-%d", key, *chipInst),
			agent:          ag,
			pref:           pref,
			showPrompt:     false,
			hideFast:       opts.hideFast,
			allowInherit:   opts.allowInherit,
			modelInherit:   opts.modelInherit,
			effortInherit:  opts.effortInherit,
			parentModel:    opts.parentModel,
			parentEffort:   opts.parentEffort,
			onChange:       opts.onChange,
			closeOnOutside: true,
			place:          ui.Placement{Side: ui.SideBottom, Align: s.Start, Offset: 4},
			onEscape: func() {
				*open = false
				escaped = true
				syncSummary()
				openSig.Set(false)
				a.markDirty()
			},
		})
	})
	return escaped
}

type agentModelPickerOpts struct {
	key           string
	label         string
	choices       []string
	curAgent      string // 空表示继承默认（仅 allowInherit 时）
	curPref       agentLaunchPref
	fullWidth     bool
	hideFast      bool
	allowInherit  bool
	modelInherit  bool
	effortInherit bool
	parentAgent   string
	parentModel   string
	parentEffort  string
	disabled      bool
	onDirty       func() // 可选局部刷新回调（如独立角色窗用 markRolesDirty），默认回退到 a.markDirty
	onSelect      func(agentName string, pref agentLaunchPref, modelInh, effortInh, modelChanged, effortChanged bool)
}

// agentModelPicker 是合并「Agent + 模型 + 思考深度」的统一选择组件（用于讨论成员弹窗与飞书机器人/群分身编辑）：
// 收起时展示当前 Agent 图标、名称与模型/档位摘要；点开后复用与「+」菜单一致的左栏 Agent 列表 + 右侧模型浮层。
// 返回本帧是否打开或刚由 Esc 关闭（供外层 Dialog 防止 Esc 穿透关闭整个弹窗）。
func (a *app) agentModelPicker(opts agentModelPickerOpts) (consumedEsc bool) {
	m := L()
	normCur := agent.NormalizeName(opts.curAgent)
	label := opts.label
	if label == "" {
		label = m.LaunchModelOption()
	}
	b := ui.Row().Key(opts.key).Style(
		s.Height(sz(32)), s.Padding(0, 12, 0, 12), s.Gap(8), s.Radius(rControl), s.Align(s.Center),
		s.BorderWidth(hairline),
		hoverColorTransition,
	).Focusable().Role(ui.RoleButton).Label(label).Disabled(opts.disabled)
	if opts.fullWidth {
		b.Style(s.Width(s.Fill))
	}
	st := menuStateByKey(b, opts.key)
	wasOpen := st.open
	hoveredSig := ui.NewSignal(false).OwnedWrite()
	b.Style(
		s.Background(func() s.Color {
			_, pal := curPalette()
			if st.openGenSig.Get() != 0 {
				return pal.tint
			}
			if !opts.disabled && hoveredSig.Get() {
				return pal.fillHi
			}
			return pal.fill
		}),
		s.BorderColor(func() s.Color {
			t, pal := curPalette()
			if st.openGenSig.Get() != 0 {
				return t.Accent
			}
			return pal.line
		}),
	)
	pressable(b)
	b.OnHover(func(in bool) {
		hoveredSig.Set(in)
		if in && !opts.disabled {
			a.prewarmAgentModels()
		}
	})

	dispPref := opts.curPref.clone()
	if dispPref.Model != "" && normCur != "" {
		if opt := agent.FindDisplayModel(a.modelCatalogs[normCur], dispPref.Model); opt != nil {
			if dispPref.ModelLabel == "" && opt.Label != "" {
				dispPref.ModelLabel = opt.Label
			}
		}
	}

	b.Children(func() {
		if opts.allowInherit && normCur == "" {
			bodyText(m.LarkInherit(), s.TextColor(s.Palette.Text), s.SingleLine(true))
		} else if normCur != "" {
			agentIcon(normCur, smallIcon())
			bodyText(agentTitle(normCur), s.TextColor(s.Palette.Text), s.SingleLine(true), s.NoShrink(true))
		} else {
			bodyText(m.CommonDefault(), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
		}
		if opts.fullWidth {
			ui.Spacer()
		}
		if normCur != "" && agentCanConfigureModel(normCur) && a.modelsSupported() {
			canInh := opts.allowInherit && normCur == agent.NormalizeName(opts.parentAgent)
			drawLaunchSummaryValue(m, dispPref, canInh, canInh && opts.modelInherit, canInh && opts.effortInherit)
		}
		styledIcon(iconDown, fsSmall, s.Palette.TextMuted)
	})

	dirty := opts.onDirty
	if dirty == nil {
		dirty = a.markDirty
	}

	b.OnClick(func() {
		if opts.disabled {
			return
		}
		st.open = !st.open
		if st.open {
			st.reset()
			if a.modelsSupported() {
				a.prewarmAgentModels()
			}
		} else {
			st.close(false)
		}
	})
	if opts.disabled {
		st.open = false
		return false
	}

	models := a.modelsSupported()
	if st.open && models {
		a.prewarmAgentModels()
	}
	menuAt(b, st, func(pm *popMenu) {
		if opts.allowInherit {
			it := pm.Item(m.LarkInherit()).Checked(normCur == "")
			if it.Chosen() && opts.onSelect != nil && normCur != "" {
				opts.onSelect("", agentLaunchPref{}, true, true, true, true)
				dirty()
			}
			if len(opts.choices) > 0 {
				pm.Separator()
			}
		}
		for _, ag := range opts.choices {
			ag := ag
			normAg := agent.NormalizeName(ag)
			isCur := normAg == normCur
			canInh := opts.allowInherit && normAg == agent.NormalizeName(opts.parentAgent)
			itemPref := agentLaunchPref{}
			itemModelInh, itemEffortInh := canInh, canInh
			if isCur {
				itemPref = dispPref.clone()
				itemModelInh, itemEffortInh = canInh && opts.modelInherit, canInh && opts.effortInherit
			}
			configurable := models && agentCanConfigureModel(ag)
			it := agentMenuItem(pm, ag, agentTitle(ag), itemPref).Checked(isCur)
			if configurable {
				it.Panel(func(h menuPanelHost) {
					draft := agentMenuDraft(h.st, ag, itemPref)
					inhDraft := menuDraftOf(h.st, "launch-inh-"+ag, func() [2]bool { return [2]bool{itemModelInh, itemEffortInh} })
					pmModel, pmEffort := "", ""
					if canInh {
						pmModel, pmEffort = opts.parentModel, opts.parentEffort
					}
					a.agentLaunchOverlay(h.anchor, agentLaunchPanelOpts{
						key:           fmt.Sprintf("picker-%s-%s-%d", opts.key, ag, h.inst),
						agent:         ag,
						pref:          draft,
						showPrompt:    false,
						hideFast:      opts.hideFast,
						allowInherit:  canInh,
						modelInherit:  &inhDraft[0],
						effortInherit: &inhDraft[1],
						parentModel:   pmModel,
						parentEffort:  pmEffort,
						noAnimate:     h.noAnimate,
						onHover:       h.setHovered,
						onLock:        h.setLocked,
						onChange: func(mc, ec bool) {
							if opts.onSelect != nil {
								if !isCur {
									mc, ec = true, true
								}
								opts.onSelect(ag, draft.clone(), inhDraft[0], inhDraft[1], mc, ec)
							}
						},
						onEscape: h.closePanel,
					})
				})
			}
			if it.Chosen() && opts.onSelect != nil && !isCur {
				opts.onSelect(ag, itemPref, itemModelInh, itemEffortInh, true, true)
				dirty()
			}
		}
	})
	return wasOpen && (!st.open || st.panelEscaped)
}
