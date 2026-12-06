package app

import (
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
)

// launchPanelSeq 全局单调递增的面板实例号，确保同一工作区多个分栏/入口展开同一 agent 绝不复用旧输入态。
var launchPanelSeq atomic.Uint64

// popMenu 是 Posse 自己画的菜单，代替系统菜单（NSMenu）：系统菜单的悬停高亮是系统强调色、底板是毛玻璃，都改不了。
// 用法照 ui.Menu：build 里 Item(...).Shortcut().Disabled().Checked().Chosen()、Separator、Submenu。
// build 每帧先跑一遍收集菜单项（Chosen 都是 false），画出来；点了某一项后同一帧再跑一遍，那一项的 Chosen 报告 true。
// 所以 build 前后两遍加的项要一样，动作只写在 Chosen 里。
type popMenu struct {
	items  []*menuItem
	seq    *int // 所有层共用的编号，认出选中的是哪一项
	chosen int  // 这一遍要报告选中的项，-1 是收集
}

type menuItem struct {
	m         *popMenu
	seq       int
	label     string
	tip       string
	keys      string
	icon      *ui.SVG
	lead      func() // 自己画最左边（agent 图标），优先于 icon
	tail      func() // 行尾附加信息（如已记住的模型/档位/快速摘要），画在快捷键或箭头前
	panel     func(anchor ui.Element, inst uint64, closePanel, closeMenu func()) (locked, hovered bool)
	panelOnly bool
	sep       bool
	disabled  bool
	spin      bool  // 行首图标换成转圈，行高不变
	keep      bool  // 点了不关菜单，转圈留在这一项上
	danger    bool  // 文字和图标用警示色（关闭这类要确认的操作）
	checked   *bool // 不为 nil 时是可勾选的项
	sub       *popMenu
}

func newPopMenu(seq *int, chosen int) *popMenu { return &popMenu{seq: seq, chosen: chosen} }

func (m *popMenu) add(it *menuItem) *menuItem {
	*m.seq++
	it.m, it.seq = m, *m.seq
	m.items = append(m.items, it)
	return it
}

// Item 加一项。
func (m *popMenu) Item(label string) *menuItem { return m.add(&menuItem{label: label}) }

// Separator 加一条分隔线；开头、结尾和连着的分隔线不画。
func (m *popMenu) Separator() { m.add(&menuItem{sep: true}) }

// Submenu 加一项，指针停上去时在右边展开 build 加的项。
func (m *popMenu) Submenu(label string, build func(m *popMenu)) *menuItem {
	it := m.add(&menuItem{label: label})
	it.sub = newPopMenu(m.seq, m.chosen)
	build(it.sub)
	return it
}

func (it *menuItem) Icon(icon *ui.SVG) *menuItem { it.icon = icon; return it }
func (it *menuItem) Spin(on bool) *menuItem      { it.spin = on; return it }
func (it *menuItem) Keep() *menuItem             { it.keep = true; return it }
func (it *menuItem) Lead(draw func()) *menuItem  { it.lead = draw; return it }
func (it *menuItem) Tail(draw func()) *menuItem  { it.tail = draw; return it }
func (it *menuItem) Panel(draw func(anchor ui.Element, inst uint64, closePanel, closeMenu func()) (locked, hovered bool)) *menuItem {
	it.panel = draw
	return it
}
func (it *menuItem) PanelOnly() *menuItem      { it.panelOnly = true; return it }
func (it *menuItem) Disabled(d bool) *menuItem { it.disabled = d; return it }
func (it *menuItem) Checked(on bool) *menuItem { it.checked = &on; return it }
func (it *menuItem) Danger() *menuItem         { it.danger = true; return it }
func (it *menuItem) Tooltip(tip string) *menuItem {
	it.tip = tip
	return it
}

// Shortcut 只在右边写出快捷键，不绑定：快捷键本身由界面别处处理。
func (it *menuItem) Shortcut(mods ui.Modifiers, key ui.Key) *menuItem {
	it.keys = shortcutText(mods, key)
	return it
}

// Keys 在右边写出快捷键表里一项的键（keyText），没有键时不写。
func (it *menuItem) Keys(text string) *menuItem {
	it.keys = text
	return it
}

// Chosen 报告用户选了这一项（在点下去的那一帧的第二遍）。
func (it *menuItem) Chosen() bool { return it.seq == it.m.chosen && !it.disabled }

// shortcutText 照 macOS 菜单的写法：⌃⌥⇧⌘ 加键名。
func shortcutText(mods ui.Modifiers, key ui.Key) string {
	var b strings.Builder
	for _, m := range []struct {
		mod  ui.Modifiers
		name string
	}{{ui.Ctrl, "⌃"}, {ui.Alt, "⌥"}, {ui.Shift, "⇧"}, {ui.Super, "⌘"}} {
		if mods&m.mod != 0 {
			b.WriteString(m.name)
		}
	}
	switch {
	case key >= ui.KeyA && key <= ui.KeyZ:
		b.WriteRune(rune('A' + key - ui.KeyA))
	case key >= ui.Key0 && key <= ui.Key9:
		b.WriteRune(rune('0' + key - ui.Key0))
	case key >= ui.KeyF1 && key <= ui.KeyF12:
		b.WriteString("F" + strconv.Itoa(int(key-ui.KeyF1)+1))
	case key == ui.KeySpace:
		// 键名跟着界面语言；快捷键提示没有 Context，按 App 的语言
		b.WriteString(appL().KeysSpaceKey())
	default:
		b.WriteString(map[ui.Key]string{
			ui.KeyEnter: "↩", ui.KeyEscape: "⎋", ui.KeyBackspace: "⌫", ui.KeyDelete: "⌦", ui.KeyTab: "⇥",
			ui.KeyEqual: "=", ui.KeyMinus: "-", ui.KeyHome: "↖", ui.KeyEnd: "↘", ui.KeyPageUp: "⇞", ui.KeyPageDown: "⇟",
			ui.KeyUp: "↑", ui.KeyDown: "↓", ui.KeyLeft: "←", ui.KeyRight: "→",
			ui.KeyComma: ",", ui.KeyPeriod: ".", ui.KeySlash: "/", ui.KeySemicolon: ";", ui.KeyQuote: "'",
			ui.KeyBracketLeft: "[", ui.KeyBracketRight: "]", ui.KeyBackslash: "\\", ui.KeyBackquote: "`",
		}[key])
	}
	return b.String()
}

const (
	menuPanelOpenDelay   = 50 * time.Millisecond
	menuPanelSwitchDelay = 60 * time.Millisecond
)

// menuState 是一个菜单开着时的状态，挂在打开它的元素上（ui.Local）。
type menuState struct {
	open           bool
	focused        bool      // 已经把焦点交给菜单：终端开着时方向键要给菜单
	x, y           float32   // 右键菜单弹出的位置（窗口坐标）
	dx, dy         float32   // 相对触发元素左上角的偏移（用于挂在触发元素上，保留外层 Popover 的锚点归属）
	hot            int       // 第一层高亮的项（编号），0 是没有
	ptr            int       // 上一帧指针停着的第一层项，指针换了项才改 hot，免得盖掉方向键
	sub            int       // 展开着子菜单的项
	subHot         int       // 子菜单里高亮的项
	panelSeq       int       // 展开着自定义右栏面板的项（如模型/档位浮层）
	panelInst      uint64    // 每次切换或关闭右栏面板时全局递增，用于隔离重开或同工作区分栏间的临时输入态
	panelLocked    bool      // 右栏面板内输入框聚焦或有内容时锁定当前项，不随左栏悬停切换
	panelHovered   bool      // 指针停在右栏面板里，取消左栏待切换计时
	panelEscaped   bool      // 这一帧由右栏消费了 Esc，外层菜单本帧不关闭
	panelOpenedAt  time.Time // 右栏由悬停打开的时刻，防止刚悬停到「>」随即点击时误关
	hoverSeq       int       // 悬停计时针对的左栏项（-1 表示无面板项待收起）
	hoverSince     time.Time // 悬停开始时刻，配合 c.After 预约重绘
	hoverDismissed int       // 由 Esc 或 ← 手动收起面板的项；指针未离开该项前不再自动悬停重开
}

func menuStateOf(e ui.Element) *menuState {
	return ui.Local(e, "posse-menu", func() menuState { return menuState{} })
}

// menuButton 让按钮点一下在下面弹出菜单（代替 Element.Menu）。
func menuButton(c *ui.Context, b ui.Element, build func(m *popMenu)) {
	st := menuStateOf(b)
	if b.Clicked() {
		st.open = !st.open
		st.reset()
	}
	menuAt(c, b, st, build)
}

// menuAt 把菜单锚定到指定元素并按 st.open 决定显示，不拦截该元素自己的点击。
func menuAt(c *ui.Context, anchor ui.Element, st *menuState, build func(m *popMenu)) ui.Element {
	panel, _ := menuAtEscaped(c, anchor, st, build)
	return panel
}

// menuAtEscaped 与 menuAt 相同，但额外报告本帧菜单是否因按 Escape 关闭，便于外层 ui.Modal 阻止联动关闭。
func menuAtEscaped(c *ui.Context, anchor ui.Element, st *menuState, build func(m *popMenu)) (ui.Element, bool) {
	var panel ui.Element
	escaped := false
	if !st.open {
		return panel, false
	}
	ui.Overlay(c, func() {
		panel = ui.Box(c.Key("posse-menu-pop")).Role(ui.RolePopup).AttachTo(anchor, ui.AnchorBottomStart, ui.AnchorTopStart).Margin(4, 0, 0, 0).Cursor(ui.CursorDefault)
		fresh := !st.focused
		showMenu(c, panel, st, build)
		hitEsc := !st.panelEscaped && (panel.Shortcut(0, ui.KeyEscape) || panel.OverlayShortcut(0, ui.KeyEscape))
		if (!fresh && panel.PressedOutside()) || hitEsc {
			st.open = false
			st.setPanel(0)
			if hitEsc {
				escaped = true
			}
		}
	})
	return panel, escaped
}

// menuAtRight 把菜单锚定到指定元素的右侧弹出（不遮挡左侧导航栏下方磁贴）。
func menuAtRight(c *ui.Context, anchor ui.Element, st *menuState, build func(m *popMenu)) {
	if !st.open {
		return
	}
	ui.Overlay(c, func() {
		panel := ui.Box(c.Key("posse-menu-right")).Role(ui.RolePopup).AttachTo(anchor, ui.AnchorTopLeft, ui.AnchorTopRight).Margin(0, 0, 0, 4).Cursor(ui.CursorDefault)
		fresh := !st.focused
		showMenu(c, panel, st, build)
		if !fresh && panel.PressedOutside() || !st.panelEscaped && (panel.Shortcut(0, ui.KeyEscape) || panel.OverlayShortcut(0, ui.KeyEscape)) {
			st.open = false
			st.setPanel(0)
		}
	})
}

// contextMenu 让元素右键时在指针处弹出菜单（代替 Element.ContextMenu）。
func contextMenu(c *ui.Context, e ui.Element, build func(m *popMenu)) {
	st := menuStateOf(e)
	if x, y, ok := e.ContextMenuAsked(); ok {
		b := e.Bounds()
		st.open, st.x, st.y = true, x, y
		st.dx, st.dy = x-b.X, y-b.Y
		st.reset()
	}
	contextMenuOverlay(c, &e, st, build)
}

// contextMenuAt 在 st 记下的位置画开着的右键菜单：没有元素可挂的地方（终端插件交来的位置）用它。
func contextMenuAt(c *ui.Context, st *menuState, build func(m *popMenu)) {
	contextMenuOverlay(c, nil, st, build)
}

func contextMenuOverlay(c *ui.Context, owner *ui.Element, st *menuState, build func(m *popMenu)) {
	if !st.open {
		return
	}
	ui.Overlay(c, func() {
		// 挂在触发元素上时用 AttachTo(owner) 保持锚点链可回溯到外层 Popover，
		// 避免点击菜单项被外层 Popover 的 PressedOutside 误判为点击外部而提前关闭。
		var anchor ui.Element
		if owner != nil {
			anchor = ui.Box(c.Key("posse-menu-at")).Size(0, 0).AttachTo(*owner, ui.AnchorTopLeft, ui.AnchorTopLeft).Margin(st.dy, 0, 0, st.dx)
		} else {
			anchor = ui.Box(c.Key("posse-menu-at")).Absolute().Left(st.x).Top(st.y).Size(0, 0)
		}
		panel := ui.Box(c.Key("posse-menu")).Role(ui.RolePopup).AttachTo(anchor, ui.AnchorTopLeft, ui.AnchorTopLeft).Cursor(ui.CursorDefault)
		// 弹出菜单的那一下右键也算"在菜单外面按下"，弹出的这一帧不能据此关掉它
		fresh := !st.focused
		showMenu(c, panel, st, build)
		if !fresh && panel.PressedOutside() || !st.panelEscaped && (panel.Shortcut(0, ui.KeyEscape) || panel.OverlayShortcut(0, ui.KeyEscape)) {
			st.open = false
			st.setPanel(0)
		}
	})
}

func (st *menuState) setPanel(seq int) {
	if st.panelSeq != seq {
		st.panelSeq = seq
		st.panelInst = launchPanelSeq.Add(1)
	}
}

func (st *menuState) reset() {
	st.focused, st.hot, st.ptr, st.sub, st.subHot = false, 0, 0, 0, 0
	st.setPanel(0)
	st.panelLocked, st.panelHovered, st.panelEscaped = false, false, false
	st.panelOpenedAt = time.Time{}
	st.hoverSeq, st.hoverSince, st.hoverDismissed = 0, time.Time{}, 0
}

// showMenu 收集菜单项、画在 panel 里、处理键盘，点了哪一项就在这一帧执行它。
func showMenu(c *ui.Context, panel ui.Element, st *menuState, build func(m *popMenu)) {
	st.panelEscaped = false
	seq := 0
	m := newPopMenu(&seq, -1)
	build(m)
	if st.panelSeq != 0 {
		if it := findItem(m.items, st.panelSeq); it == nil || it.panel == nil || it.disabled {
			st.setPanel(0)
			st.panelLocked, st.panelHovered = false, false
		}
	}
	floating(c, panel).Padding(4).MinWidth(200).MaxWidth(360).Role(ui.RoleMenu).Focusable()
	if !st.focused {
		panel.Focus()
		st.focused = true
	}
	picked := menuKeys(panel, st, m)
	hover := 0
	panel.Children(func() {
		if p := drawMenuItems(c, panel, m, st, 0, &hover); p != 0 {
			picked = p
		}
	})
	if hover != st.ptr {
		st.ptr = hover
		if hover != 0 {
			st.hot = hover
		}
	}
	if hover == 0 && !st.panelHovered {
		st.hoverSeq, st.hoverSince = 0, time.Time{}
	}
	if st.hoverDismissed != 0 && hover != st.hoverDismissed {
		st.hoverDismissed = 0
	}
	if picked != 0 {
		seq = 0
		acted := newPopMenu(&seq, picked)
		build(acted)
		if !menuKeepsOpen(acted, picked) {
			st.open = false
			st.setPanel(0)
		}
	}
}

// menuKeepsOpen 报告选中的那一项要求菜单留着（更新时转圈留在「更新」上）。
func menuKeepsOpen(m *popMenu, seq int) bool {
	for _, it := range m.items {
		if it.seq == seq {
			return it.keep
		}
		if it.sub != nil && menuKeepsOpen(it.sub, seq) {
			return true
		}
	}
	return false
}

// menuKeys 处理方向键和回车：↑↓ 在第一层或展开的子菜单里移动，→ 展开子菜单或自定义面板、← 收起，回车选中。返回选中的项。
func menuKeys(panel ui.Element, st *menuState, m *popMenu) int {
	// 左栏持有焦点且右栏展开时，优先消费 Esc 仅收起右栏，避免穿透关掉整张外层菜单
	if st.panelSeq != 0 && panel.Shortcut(0, ui.KeyEscape) {
		prev := st.panelSeq
		st.setPanel(0)
		st.panelLocked, st.panelHovered, st.panelEscaped = false, false, true
		st.hoverSeq, st.hoverSince, st.hoverDismissed = 0, time.Time{}, prev
		panel.Focus()
		return 0
	}
	// 右栏自定义面板聚焦输入框或锁定时，不抢占任何菜单级快捷键（空格、方向键、回车留给输入框）
	if st.panelSeq != 0 && (st.panelLocked || !panel.Focused()) {
		return 0
	}
	items, hot := m.items, &st.hot
	if st.sub != 0 {
		if it := findItem(m.items, st.sub); it != nil && it.sub != nil {
			items, hot = it.sub.items, &st.subHot
		}
	}
	move := func(d int) {
		var on []int
		for _, it := range items {
			if !it.sep && !it.disabled {
				on = append(on, it.seq)
			}
		}
		if len(on) == 0 {
			return
		}
		i := -1
		for k, s := range on {
			if s == *hot {
				i = k
			}
		}
		switch {
		case i < 0 && d > 0:
			i = 0
		case i < 0:
			i = len(on) - 1
		default:
			i = (i + d + len(on)) % len(on)
		}
		*hot = on[i]
	}
	switch {
	case panel.Shortcut(0, ui.KeyDown):
		move(1)
	case panel.Shortcut(0, ui.KeyUp):
		move(-1)
	case panel.Shortcut(0, ui.KeyLeft):
		if st.panelSeq != 0 {
			prev := st.panelSeq
			st.setPanel(0)
			st.panelLocked, st.hoverSeq, st.hoverDismissed = false, 0, prev
		} else {
			st.sub, st.subHot = 0, 0
		}
	case panel.Shortcut(0, ui.KeyRight):
		it := findItem(items, *hot)
		switch {
		case it == nil || it.disabled:
		case it.sub != nil:
			st.sub, st.subHot = it.seq, 0
		case it.panel != nil:
			st.setPanel(it.seq)
			st.hoverSeq, st.hoverDismissed = 0, 0
		}
	case panel.Shortcut(0, ui.KeyEnter), panel.Shortcut(0, ui.KeySpace):
		it := findItem(items, *hot)
		switch {
		case it == nil || it.disabled:
		case it.sub != nil:
			st.sub, st.subHot = it.seq, 0
		case it.panelOnly:
			st.setPanel(it.seq)
			st.hoverSeq, st.hoverDismissed = 0, 0
		default:
			return it.seq
		}
	}
	return 0
}

func findItem(items []*menuItem, seq int) *menuItem {
	for _, it := range items {
		if it.seq == seq {
			return it
		}
	}
	return nil
}

// drawMenuItems 画一层菜单项，返回这一帧点了的项。level 0 是第一层，1 是子菜单。
func drawMenuItems(c *ui.Context, leftPanel ui.Element, m *popMenu, st *menuState, level int, pointed *int) int {
	t := c.Theme()
	p := colors(t)
	// 勾选标记与图标共用行首槽；只有同一项兼有两者时才另外留出勾选列。
	var checks, icons, separateChecks bool
	for _, it := range m.items {
		checks = checks || it.checked != nil
		icons = icons || it.icon != nil || it.lead != nil || it.spin
		separateChecks = separateChecks || it.checked != nil && (it.icon != nil || it.lead != nil)
	}
	hot := st.hot
	if level > 0 {
		hot = st.subHot
	}
	picked := 0
	prevSep := true
	for i, it := range m.items {
		if it.sep {
			// 开头、结尾和连着的分隔线不画
			if !prevSep && i < len(m.items)-1 {
				hline(c.Key(it.seq)).Margin(4, 6)
				prevSep = true
			}
			continue
		}
		prevSep = false
		row := ui.Row(c.Key(it.seq)).Height(sz(28)).Margin(2, 0, 0, 0).Padding(0, 8, 0, 8).Gap(8).Radius(rRow).AlignItems(ui.Center).
			Role(ui.RoleMenuItem).Label(it.label)
		if it.tip != "" {
			row.Tooltip(it.tip)
		}
		if it.disabled {
			row.Cursor(ui.CursorDefault)
		} else if row.Hovered() {
			if level == 0 {
				*pointed = it.seq
				if it.sub != nil {
					st.sub = it.seq
					st.setPanel(0)
				} else if st.sub != 0 {
					st.sub, st.subHot = 0, 0
				}
				if it.panel != nil {
					if st.panelSeq == it.seq {
						st.hoverSeq = 0
					} else if !st.panelLocked && st.hoverDismissed != it.seq {
						// row.Hovered() 与右栏面板 Overlay 命中互斥，此处不必受上一帧残留的 st.panelHovered 阻塞
						delay := menuPanelOpenDelay
						if st.panelSeq != 0 {
							delay = menuPanelSwitchDelay
						}
						if st.hoverSeq != it.seq {
							st.hoverSeq, st.hoverSince = it.seq, time.Now()
							c.After(delay)
						} else if rem := delay - time.Since(st.hoverSince); rem > 0 {
							c.After(rem)
						} else {
							st.setPanel(it.seq)
							st.hoverSeq = 0
						}
					}
				} else if st.panelSeq != 0 && !st.panelLocked {
					if st.hoverSeq != -1 {
						st.hoverSeq, st.hoverSince = -1, time.Now()
						c.After(menuPanelSwitchDelay)
					} else if rem := menuPanelSwitchDelay - time.Since(st.hoverSince); rem > 0 {
						c.After(rem)
					} else {
						st.setPanel(0)
						st.hoverSeq = 0
					}
				}
			} else {
				st.subHot = it.seq
			}
		}
		bg := ui.Transparent
		if !it.disabled {
			switch {
			case it.panel != nil && st.panelSeq == it.seq:
				bg = p.fill
			case it.seq == hot || it.sub != nil && st.sub == it.seq:
				bg = p.wash
			}
		}
		row.Background(row.AnimateColor("bg", bg, hover))
		fg, muted, iconFg := t.Text, p.faint, t.TextMuted
		switch {
		case it.disabled:
			fg, muted, iconFg = p.faint, p.faint, p.faint
		case it.danger:
			fg, iconFg = t.Danger, t.Danger
		}
		chevronClicked := false
		row.Children(func() {
			drawCheck := func() {
				if it.checked != nil && *it.checked {
					color := t.Accent
					if it.disabled {
						color = p.faint
					}
					ui.Icon(c, iconCheck).FontSize(iconSize).TextColor(color)
				}
			}
			if separateChecks {
				ui.Box(c).Width(iconSize).Shrink(0).Center().Children(drawCheck)
			}
			if icons || checks && !separateChecks {
				ui.Box(c).Width(iconSize).Shrink(0).Center().Children(func() {
					switch {
					case it.lead != nil:
						it.lead()
					case it.spin:
						hexSpinner(c, iconSize, c.Theme().Accent, "")
					case it.icon != nil:
						ui.Icon(c, it.icon).FontSize(iconSize).TextColor(iconFg)
					case !separateChecks:
						drawCheck()
					}
				})
			}
			ui.Text(c, it.label).FontSize(fsBody).TextColor(fg).Grow(1).Shrink(1).SingleLine()
			if it.tail != nil {
				it.tail()
			}
			if it.keys != "" {
				ui.Text(c, it.keys).FontSize(fsSmall).TextColor(muted).Shrink(0)
			}
			if it.sub != nil {
				// 与 it.panel 的 miniBox 居中容器同宽，确保同菜单内子菜单箭头与面板箭头严格纵向对齐
				ui.Box(c).Size(miniBox(), miniBox()).Center().Shrink(0).Children(func() {
					ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(muted)
				})
			} else if it.panel != nil {
				ch := ui.Box(c.Key("chev")).Size(miniBox(), miniBox()).Radius(rSmall).Center().Shrink(0)
				if !it.disabled {
					if ch.Hovered() {
						ch.Background(p.fill)
						if !st.panelLocked && st.panelSeq != it.seq && st.hoverDismissed != it.seq {
							st.setPanel(it.seq)
							st.hoverSeq, st.panelOpenedAt = 0, time.Now()
						}
					}
					if ch.Clicked() {
						chevronClicked = true
						if st.panelSeq == it.seq && time.Since(st.panelOpenedAt) >= 400*time.Millisecond {
							st.setPanel(0)
							st.panelLocked, st.hoverSeq, st.hoverDismissed = false, 0, it.seq
						} else {
							st.setPanel(it.seq)
							st.panelLocked, st.hoverSeq, st.hoverDismissed, st.panelOpenedAt = false, 0, 0, time.Time{}
						}
					}
				}
				ch.Children(func() {
					ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(muted)
				})
			}
		})
		if it.sub != nil && st.sub == it.seq {
			ui.Overlay(c, func() {
				panel := ui.Column(c.Key("posse-submenu")).Role(ui.RoleMenu).AttachTo(row, ui.AnchorTopRight, ui.AnchorTopLeft).Margin(-4, 0, 0, 2).Cursor(ui.CursorDefault)
				floating(c, panel).Padding(4).MinWidth(180).MaxWidth(360)
				panel.Children(func() {
					if p := drawMenuItems(c, leftPanel, it.sub, st, 1, pointed); p != 0 {
						picked = p
					}
				})
			})
		}
		if !it.disabled && it.sub == nil && !chevronClicked && row.Clicked() {
			if it.panelOnly {
				st.setPanel(it.seq)
				st.hoverSeq, st.hoverDismissed = 0, 0
			} else {
				picked = it.seq
			}
		}
		if it.panel != nil && st.panelSeq == it.seq && !it.disabled {
			seq := it.seq
			locked, hovered := it.panel(row, st.panelInst, func() {
				st.setPanel(0)
				st.panelLocked, st.panelHovered, st.panelEscaped = false, false, true
				st.hoverSeq, st.hoverSince, st.hoverDismissed = 0, time.Time{}, seq
				leftPanel.Focus()
			}, func() {
				st.open = false
				st.setPanel(0)
			})
			st.panelLocked = locked
			st.panelHovered = hovered
			if hovered {
				st.hoverSeq = 0
			}
		}
	}
	return picked
}

// sysMenu 是 mygo 自己的菜单（文字输入框、可选文字、编辑器的编辑菜单）：经 PresentMenus 交给 Posse，照样自绘。
type sysMenu struct {
	items  []ui.MenuEntry
	choose func(id int)
	st     menuState
}

// presentMenu 是交给 mygo 的菜单呈现器，在主线程、帧外调用。
func (a *app) presentMenu(items []ui.MenuEntry, x, y float32, choose func(id int)) {
	a.sysMenu = sysMenu{items: items, choose: choose, st: menuState{open: true, x: x, y: y}}
}

// sysMenuView 画 mygo 交来的菜单；最后画，压在对话框上面。
func (a *app) sysMenuView(c *ui.Context) {
	sm := &a.sysMenu
	if !sm.st.open {
		return
	}
	choose := sm.choose
	contextMenuAt(c, &sm.st, func(m *popMenu) {
		addEntries(m, sm.items, func(id int) {
			// 交回 mygo 时不能在建界面的过程中
			a.update(func() { choose(id) })
		})
	})
}

func addEntries(m *popMenu, items []ui.MenuEntry, chosen func(id int)) {
	for _, e := range items {
		switch {
		case e.Separator:
			m.Separator()
		case e.Submenu != nil:
			m.Submenu(e.Label, func(sm *popMenu) { addEntries(sm, e.Submenu, chosen) })
		default:
			it := m.Item(e.Label).Disabled(!e.Enabled)
			it.keys = acceleratorText(e.Shortcut)
			if e.Checked {
				it.Checked(true)
			}
			if it.Chosen() {
				chosen(e.ID)
			}
		}
	}
}

// acceleratorText 把 mygo 的快捷键写法（"Super+Shift+Z"）换成 macOS 菜单的写法（⇧⌘Z）。
func acceleratorText(acc string) string {
	if acc == "" {
		return ""
	}
	parts := strings.Split(acc, "+")
	if strings.HasSuffix(acc, "++") {
		parts = append(parts[:len(parts)-2], "+")
	}
	key := parts[len(parts)-1]
	mods := map[string]bool{}
	for _, p := range parts[:len(parts)-1] {
		mods[p] = true
	}
	var b strings.Builder
	for _, m := range []struct{ name, sym string }{{"Ctrl", "⌃"}, {"Alt", "⌥"}, {"Shift", "⇧"}, {"Super", "⌘"}} {
		if mods[m.name] {
			b.WriteString(m.sym)
		}
	}
	if key == "Space" {
		b.WriteString(appL().KeysSpaceKey())
		return b.String()
	}
	if sym, ok := map[string]string{
		"Enter": "↩", "Escape": "⎋", "Backspace": "⌫", "Delete": "⌦", "Tab": "⇥",
		"Up": "↑", "Down": "↓", "Left": "←", "Right": "→", "PageUp": "⇞", "PageDown": "⇟", "Home": "↖", "End": "↘",
	}[key]; ok {
		key = sym
	}
	b.WriteString(strings.ToUpper(key))
	return b.String()
}
