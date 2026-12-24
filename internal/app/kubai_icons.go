package app

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/kubai087/kubai-icons/packages/mygo/kubai"
	"github.com/kubai087/kubai-icons/packages/mygo/line"
)

// kubaiEmptyIcon 渲染 20px 以上空状态页使用的拟物分层图标（自动跟随 Posse 主题色衍生渐变与投影，
// 悬停播放原生微动效，动画结束后自动清理中间帧以保护 phys_footprint）。
func kubaiEmptyIcon(ic *kubai.Icon, size float32, col style.Color) ui.Element {
	if ic == nil {
		return ui.Box()
	}
	return ic.View(kubai.Options{
		Size:  size,
		Color: col,
	})
}

// kubaiLineNavIcon 渲染设置页与左侧窄导航轨使用的双色线性图标（LineDuo 1.6px 描边）。
// 传 tr 时仅在点击/按压触发单次动效（跨重建无缝续播），悬停仅做安静提亮；tr 为 nil 时按悬停驱动动效。
func kubaiLineNavIcon(ic *line.Icon, size float32, selected bool, hoveredFn func() bool, tr *line.Trigger) ui.Element {
	col := style.Palette.TextMuted
	hoverCol := style.Palette.Text
	if selected {
		col = style.Palette.Accent
		hoverCol = style.Color{}
	}
	return ic.View(line.Options{
		Size:        size,
		Color:       col,
		HoverColor:  hoverCol,
		Variant:     line.LineDuo,
		StrokeWidth: 1.6,
		Still:       true,
		HoveredFunc: hoveredFn,
		Trigger:     tr,
	})
}

// 固定枚举的点击动效触发器表，按导航项稳定复用且不随任意键动态增长。
var (
	railNavTriggers = map[string]*line.Trigger{
		workspacesBoardID: {},
		historyBoardID:    {},
		taskBoardID:       {},
		skillsBoardID:     {},
		rolesBoardID:      {},
		"navigation-new":  {},
		settingsBoardID:   {},
	}
	settingsNavTriggers = map[string]*line.Trigger{
		settingsRouteGeneral:       {},
		settingsRouteAgent:         {},
		settingsRouteBuiltinSkills: {},
		settingsRouteProfile:       {},
		settingsRouteAppearance:    {},
		settingsRouteTerminal:      {},
		settingsRouteKeys:          {},
		settingsRoutePlugins:       {},
		settingsRouteMobile:        {},
		settingsRouteNotify:        {},
	}
)

func railNavTrigger(key string) *line.Trigger    { return railNavTriggers[key] }
func settingsNavTrigger(id string) *line.Trigger { return settingsNavTriggers[id] }

// navigationRailIconSize 返回左侧窄导航轨的图标尺寸：底部「新建」「设置」用较轻的 iconSize，
// 抵消 line.Plus / line.Settings 满幅几何带来的视觉偏大，与上方一级模块保持体量均衡。
func navigationRailIconSize(key string) float32 {
	switch key {
	case "navigation-new", settingsBoardID:
		return iconSize
	default:
		return navigationIcon()
	}
}

// navigationRailLineIcon 返回左侧窄导航轨固定入口对应的 LineDuo 图标；未命中时返回 nil 回退原 SVG。
func navigationRailLineIcon(key string) *line.Icon {
	switch key {
	case workspacesBoardID:
		return line.Laptop()
	case historyBoardID:
		return line.History()
	case taskBoardID:
		return line.CalendarCheck()
	case skillsBoardID:
		return line.Sparkles()
	case rolesBoardID:
		return line.Bot()
	case "navigation-new":
		return line.Plus()
	case settingsBoardID:
		return line.Settings()
	default:
		return nil
	}
}

// wsKubaiIcon 为空工作区头部大图标返回对应的拟物分层图标（草稿、worktree 分支、主目录）。
func (a *app) wsKubaiIcon(w *workspace) *kubai.Icon {
	if w != nil && (w.ID == chatVirtualID || a.isChat(w.ID)) {
		return kubai.NotebookPen()
	}
	if a.isWorktree(w) {
		return kubai.GitBranch()
	}
	return kubai.FolderOpen()
}
