package app

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// launchPanelSeq 全局单调递增的面板实例号，确保同一工作区多个分栏/入口展开同一 agent 绝不复用旧输入态。
var launchPanelSeq atomic.Uint64

// popMenu 是 Posse 自己画的菜单，代替系统菜单（NSMenu）：系统菜单的悬停高亮是系统强调色、底板是毛玻璃，都改不了。
// build 里可用 Item(...).Shortcut().Disabled().Checked().Chosen()、Separator、Submenu。
// 打开时先跑一遍收集菜单项（Chosen 都是 false）画出列表；用户选中某一项后以 chosen = seq 再跑一遍，那一项的 Chosen 报告 true。
// 所以 build 前后两遍加的项要一致，动作写在 Chosen 里。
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
	panel     func(host menuPanelHost)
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
func (it *menuItem) Panel(draw func(host menuPanelHost)) *menuItem {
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

// Chosen 报告用户选了这一项（在点击/回车触发的第二遍中为 true）。
func (it *menuItem) Chosen() bool { return it.seq == it.m.chosen && !it.disabled }

// menuCopyItem 添加带复制图标的菜单项，选中时将 text 写入当前窗口或系统剪贴板。
func menuCopyItem(m *popMenu, label, text string) {
	if m.Item(label).Icon(iconCopy).Chosen() {
		if ui.InWindow() {
			ui.Current().WriteClipboard(text)
		} else {
			mygo.Clipboard.WriteText(text)
		}
	}
}

// menuRevealItem 添加「在访达中显示」菜单项，选中时在文件管理器中定位 path。
func menuRevealItem(m *popMenu, path string) {
	if m.Item(L().CommonRevealInFinder()).Icon(iconFolder).Chosen() {
		mygo.Shell.ShowItemInFolder(path)
	}
}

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

// menuMaxHeight 限制单层自绘菜单的最大高度，超长菜单在浮层内滚动而不撑满整窗或溢出外框。
func menuMaxHeight() float32 { return sz(440) }

// menuState 是一个菜单开着时的状态，由组件局部信号驱动，同时保留普通字段以兼容过渡期调用方。
type menuState struct {
	open           bool
	focused        bool      // 已经把焦点交给菜单：终端开着时方向键要给菜单
	x, y           float32   // 右键菜单弹出的位置（窗口坐标）
	dx, dy         float32   // 相对触发元素左上角的偏移（用于跟随触发元素定位）
	hot            int       // 第一层高亮的项（编号），0 是没有
	ptr            int       // 当前指针停着的第一层项，指针换了项才改 hot，免得盖掉方向键
	sub            int       // 展开着子菜单的项
	subHot         int       // 子菜单里高亮的项
	panelSeq       int       // 展开着自定义右栏面板的项（如模型/档位浮层）
	panelInst      uint64    // 每次切换或关闭右栏面板时全局递增，用于隔离重开或同工作区分栏间的临时输入态
	panelLocked    bool      // 右栏面板内输入框聚焦或有内容时锁定当前项，不随左栏悬停切换
	panelHovered   bool      // 指针停在右栏面板里，取消左栏待切换计时
	panelEscaped   bool      // 右栏刚消费过 Esc
	panelOpenedAt  time.Time // 右栏由悬停打开的时刻，防止刚悬停到「>」随即点击时误关
	hoverSeq       int       // 悬停计时针对的左栏项（-1 表示无面板项待收起）
	hoverSince     time.Time // 悬停开始时刻
	hoverDismissed int       // 由 Esc 或 ← 手动收起面板的项；指针未离开该项前不再自动悬停重开

	// 1.0 响应式信号与定时器控制（惰性初始化，兼容零值与字面量构造 menuState{open: true, x: x, y: y}）
	openGen      uint64
	openGenSig   *ui.Signal[uint64] // 0 表示关闭，>0 表示本次打开的代次（屏蔽重开瞬间的旧 OnPressOutside）
	posSig       *ui.Signal[ui.Point]
	hotSig       *ui.Signal[int]
	subSig       *ui.Signal[int]
	subHotSig    *ui.Signal[int]
	panelSeqSig  *ui.Signal[int]
	itemsRev     *ui.Signal[uint64] // Keep() 项执行后递增，原地刷新菜单项而不重建面板
	hoverCancel  func()
	escaped      bool
	drafts       map[string]any // 右栏面板草稿，随整张菜单存活，关闭/重开时丢弃
	onClose      func()
	anchor       ui.Element
	panelEl      ui.Element
	subPanelEl   ui.Element
	mountKey     menuMountKey
	ambiguous    bool // 无显式 key 且同一调用点在单次构建中挂载了多个锚点（列表循环），禁止跨行猜接管
	animatedGen  uint64
	animatedInst uint64
	revealedGen  uint64             // 已自动滚动展示初始勾选项的打开代次
	rows         map[int]ui.Element // level 0 菜单项行元素，供键盘导航与初始勾选定位滚动
	subRows      map[int]ui.Element // level 1 子菜单项行元素
}

type menuPanelHost struct {
	anchor     ui.Element
	st         *menuState
	inst       uint64
	noAnimate  bool
	closePanel func()
	closeMenu  func()
}

func (h menuPanelHost) setLocked(v bool) {
	if h.st != nil {
		h.st.panelLocked = v
	}
}

func (h menuPanelHost) setHovered(v bool) {
	if h.st == nil {
		return
	}
	h.st.panelHovered = v
	if v {
		h.st.cancelHoverTimer()
	}
}

func menuDraftOf[T any](st *menuState, key string, init func() T) *T {
	if st == nil {
		v := init()
		return &v
	}
	if st.drafts == nil {
		st.drafts = map[string]any{}
	}
	if cur, ok := st.drafts[key]; ok {
		return cur.(*T)
	}
	v := init()
	ptr := &v
	st.drafts[key] = ptr
	return ptr
}

type menuMountKey struct {
	root ui.Element
	site uintptr
	key  string
}

var (
	menuStatesMu sync.Mutex
	menuStates   = map[ui.Element]*menuState{}
	menuBuilt    = map[menuMountKey][]*menuState{}
	menuHolds    = map[ui.Element][]*dragHoldState{}
)

// withMenuHold 在构建子树期间登记外层暂缓重建锁，使该子树内挂载的所有菜单在打开期间阻止外层整体重建。
func withMenuHold(h *dragHoldState, fn func()) {
	if h == nil || !ui.InWindow() {
		fn()
		return
	}
	root := ui.Current().Root()
	if root == (ui.Element{}) {
		fn()
		return
	}
	menuStatesMu.Lock()
	menuHolds[root] = append(menuHolds[root], h)
	menuStatesMu.Unlock()
	defer func() {
		menuStatesMu.Lock()
		stack := menuHolds[root]
		if n := len(stack); n > 1 {
			menuHolds[root] = stack[:n-1]
		} else {
			delete(menuHolds, root)
		}
		menuStatesMu.Unlock()
	}()
	fn()
}

func currentMenuHold(root ui.Element) *dragHoldState {
	if root == (ui.Element{}) {
		return nil
	}
	menuStatesMu.Lock()
	stack := menuHolds[root]
	var h *dragHoldState
	if len(stack) > 0 {
		h = stack[len(stack)-1]
	}
	menuStatesMu.Unlock()
	return h
}

// activeMenuHold 捕获当前窗口构建上下文的暂缓重建锁，供 ui.List 等延迟行构建器在排版阶段续接菜单保护。
func activeMenuHold() *dragHoldState {
	if !ui.InWindow() {
		return nil
	}
	return currentMenuHold(ui.Current().Root())
}

// menuStateOf 返回挂在元素 e 上的菜单状态；组件卸载时自动取消定时器并回收条目。
func menuStateOf(e ui.Element) *menuState {
	return menuStateFor(e, 2, "")
}

// menuStateByKey 返回按显式 key 识别跨重建身份的菜单状态。
func menuStateByKey(e ui.Element, key string) *menuState {
	return menuStateFor(e, 2, key)
}

func menuStateFor(e ui.Element, skip int, explicitKey string) *menuState {
	if e == (ui.Element{}) {
		st := &menuState{}
		st.ensure()
		return st
	}
	var root ui.Element
	if ui.InWindow() {
		root = ui.Current().Root()
	}
	var pc uintptr
	if explicitKey == "" {
		pc, _, _, _ = runtime.Caller(skip)
	}
	mk := menuMountKey{root: root, site: pc, key: explicitKey}

	menuStatesMu.Lock()
	if st, ok := menuStates[e]; ok {
		menuStatesMu.Unlock()
		return st
	}
	st := &menuState{anchor: e, mountKey: mk}
	st.ensure()
	menuStates[e] = st
	if root != (ui.Element{}) {
		// 清理同一位置已完成布局的旧构建记录，只保留本次同步重建中尚未布局的候选锚点。
		prev := menuBuilt[mk]
		kept := prev[:0]
		for _, s := range prev {
			b := s.anchor.Bounds()
			if b.W == 0 && b.H == 0 {
				kept = append(kept, s)
			}
		}
		menuBuilt[mk] = append(kept, st)
	}
	menuStatesMu.Unlock()
	ui.OnCleanup(func() {
		st.cancelHoverTimer()
		var target *menuState
		menuStatesMu.Lock()
		delete(menuStates, e)
		if root != (ui.Element{}) {
			list := menuBuilt[mk]
			out := list[:0]
			for _, cand := range list {
				if cand == st {
					continue
				}
				b := cand.anchor.Bounds()
				if b.W == 0 && b.H == 0 {
					out = append(out, cand)
				}
			}
			// 无显式 key 时仅在打开瞬间无同调用点多活兄弟且新构建候选唯一时接管，
			// 既不误伤布局前多次重建的单元素，又杜绝把循环第 N 行菜单劫持到第 0 行。
			if st.open && (explicitKey != "" || (!st.ambiguous && len(out) == 1)) {
				for i, cand := range out {
					if !cand.open {
						target = cand
						out = append(out[:i], out[i+1:]...)
						break
					}
				}
			}
			if len(out) == 0 {
				delete(menuBuilt, mk)
			} else {
				menuBuilt[mk] = out
			}
		}
		menuStatesMu.Unlock()
		if target != nil {
			target.adoptFrom(st)
		}
	})
	if h := currentMenuHold(root); h != nil {
		h.bindMenu(st)
	}
	return st
}

// adoptFrom 在外层 reactive 重建锚点按钮时接管旧菜单的打开与右栏编辑状态，避免刷新打断菜单交互。
func (st *menuState) adoptFrom(old *menuState) {
	if old == nil || !old.open {
		return
	}
	st.ensure()
	st.open = old.open
	st.focused = old.focused
	st.x, st.y = old.x, old.y
	st.dx, st.dy = old.dx, old.dy
	st.hot, st.ptr = old.hot, old.ptr
	st.sub, st.subHot = old.sub, old.subHot
	st.panelSeq, st.panelInst = old.panelSeq, old.panelInst
	st.panelLocked, st.panelHovered, st.panelEscaped = old.panelLocked, old.panelHovered, old.panelEscaped
	st.panelOpenedAt = old.panelOpenedAt
	st.hoverDismissed = old.hoverDismissed
	st.openGen = old.openGen
	st.drafts = old.drafts
	st.escaped = old.escaped
	st.animatedGen = old.animatedGen
	st.animatedInst = old.animatedInst
	st.revealedGen = old.revealedGen
	st.posSig.Set(ui.Point{X: st.x, Y: st.y})
	st.hotSig.Set(st.hot)
	st.subSig.Set(st.sub)
	st.subHotSig.Set(st.subHot)
	st.panelSeqSig.Set(st.panelSeq)
	st.openGenSig.Set(st.openGen)
}

func (st *menuState) ensure() {
	if st.openGenSig != nil {
		return
	}
	initGen := uint64(0)
	if st.open {
		if st.openGen == 0 {
			st.openGen = 1
		}
		initGen = st.openGen
	}
	st.openGenSig = ui.NewSignal(initGen).OwnedWrite()
	st.posSig = ui.NewSignal(ui.Point{X: st.x, Y: st.y}).OwnedWrite()
	st.hotSig = ui.NewSignal(st.hot).OwnedWrite()
	st.subSig = ui.NewSignal(st.sub).OwnedWrite()
	st.subHotSig = ui.NewSignal(st.subHot).OwnedWrite()
	st.panelSeqSig = ui.NewSignal(st.panelSeq).OwnedWrite()
	st.itemsRev = ui.NewSignal(uint64(0)).OwnedWrite()
}

// syncOpen 把外部直接写入的 st.open / st.x / st.y 同步到内部信号，供过渡期调用方无缝工作。
func (st *menuState) syncOpen() {
	st.ensure()
	if st.open {
		if st.openGenSig.Peek() == 0 {
			st.openGen++
			st.openGenSig.Set(st.openGen)
		}
	} else if st.openGenSig.Peek() != 0 {
		st.cancelHoverTimer()
		st.openGenSig.Set(0)
	}
	pos := ui.Point{X: st.x, Y: st.y}
	if st.posSig.Peek() != pos {
		st.posSig.Set(pos)
	}
}

func (st *menuState) setHot(seq int) {
	st.ensure()
	st.hot = seq
	st.hotSig.Set(seq)
}

func (st *menuState) setSub(seq int) {
	st.ensure()
	st.sub = seq
	st.subSig.Set(seq)
	if seq == 0 {
		st.setSubHot(0)
	}
}

func (st *menuState) setSubHot(seq int) {
	st.ensure()
	st.subHot = seq
	st.subHotSig.Set(seq)
}

func (st *menuState) setPanel(seq int) {
	st.ensure()
	if st.panelSeq != seq {
		st.panelSeq = seq
		st.panelInst = launchPanelSeq.Add(1)
		st.panelLocked, st.panelHovered = false, false
	}
	st.panelSeqSig.Set(seq)
}

func (st *menuState) cancelHoverTimer() {
	if st.hoverCancel != nil {
		st.hoverCancel()
		st.hoverCancel = nil
	}
	st.hoverSeq, st.hoverSince = 0, time.Time{}
}

func (st *menuState) scheduleHover(seq int, d time.Duration, fn func()) {
	st.cancelHoverTimer()
	st.hoverSeq, st.hoverSince = seq, time.Now()
	st.hoverCancel = afterUI(d, func() {
		st.hoverCancel = nil
		st.hoverSeq, st.hoverSince = 0, time.Time{}
		fn()
	})
}

func (st *menuState) closePanel(prev int, leftPanel ui.Element) {
	st.cancelHoverTimer()
	st.setPanel(0)
	st.panelLocked, st.panelHovered, st.panelEscaped = false, false, true
	st.hoverDismissed = prev
	leftPanel.Focus()
}

func (st *menuState) clearTransient() {
	st.ensure()
	st.cancelHoverTimer()
	st.drafts = nil
	st.rows = nil
	st.subRows = nil
	st.subPanelEl = ui.Element{}
	st.animatedGen, st.animatedInst, st.revealedGen = 0, 0, 0
	st.panelLocked, st.panelHovered, st.panelEscaped = false, false, false
	st.setHot(0)
	st.setSub(0)
	st.setSubHot(0)
	st.setPanel(0)
}

func (st *menuState) revealItem(level, seq int) {
	if seq == 0 {
		return
	}
	rows := st.rows
	if level > 0 {
		rows = st.subRows
	}
	if row, ok := rows[seq]; ok {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{NearestContainer: true})
	}
}

func (st *menuState) close(escaped bool) {
	st.clearTransient()
	wasOpen := st.open
	st.open = false
	st.escaped = escaped
	st.openGenSig.Set(0)
	if wasOpen && st.onClose != nil {
		st.onClose()
	}
}

func (st *menuState) reset() {
	st.clearTransient()
	st.focused, st.ptr = false, 0
	st.escaped = false
	st.panelOpenedAt = time.Time{}
	st.hoverDismissed = 0
	st.posSig.Set(ui.Point{X: st.x, Y: st.y})
	if st.open {
		st.openGen++
		st.openGenSig.Set(st.openGen)
	} else {
		st.openGenSig.Set(0)
	}
}

// menuButton 让按钮点一下在下面弹出菜单（代替原生菜单按钮）。
func menuButton(b ui.Element, build func(m *popMenu)) {
	menuButtonWith(b, 3, "", build)
}

// menuButtonKey 与 menuButton 相同，但用显式稳定 key 绑定跨重建身份并返回菜单状态（供外层暂缓重建）。
func menuButtonKey(b ui.Element, key string, build func(m *popMenu)) *menuState {
	return menuButtonWith(b, 3, key, build)
}

func menuButtonWith(b ui.Element, skip int, explicitKey string, build func(m *popMenu)) *menuState {
	st := menuStateFor(b, skip, explicitKey)
	b.OnClick(func() {
		st.open = !st.open
		st.reset()
	})
	menuAt(b, st, build)
	return st
}

// menuAt 把菜单锚定到指定元素并按 st.open 决定显示，不拦截该元素自己的点击。
func menuAt(anchor ui.Element, st *menuState, build func(m *popMenu)) ui.Element {
	panel, _ := menuAtEscaped(anchor, st, build)
	return panel
}

func menuAttach(anchor ui.Element, st *menuState, side ui.Side, key string, build func(m *popMenu)) ui.Element {
	st.syncOpen()
	var panel ui.Element
	ui.DynamicOn(st.openGenSig.Get, func(gen uint64) {
		if gen == 0 {
			return
		}
		ui.AttachTo(anchor, ui.Placement{Side: side, Align: style.Start, Offset: 4}, func(p ui.Element) {
			p.Key(key).Role(ui.RolePopup).Style(style.Cursor(style.CursorDefault))
			panel = p
			mountMenuPanel(p, st, build, gen)
		})
	})
	return panel
}

// menuAtEscaped 与 menuAt 相同，但额外报告菜单是否刚因按 Escape 关闭，便于外层弹窗阻止联动关闭。
func menuAtEscaped(anchor ui.Element, st *menuState, build func(m *popMenu)) (ui.Element, bool) {
	escaped := st.escaped
	st.escaped = false
	return menuAttach(anchor, st, ui.SideBottom, "posse-menu-pop", build), escaped
}

// menuAtRight 把菜单锚定到指定元素的右侧弹出（不遮挡左侧导航栏下方磁贴）。
func menuAtRight(anchor ui.Element, st *menuState, build func(m *popMenu)) {
	menuAttach(anchor, st, ui.SideRight, "posse-menu-right", build)
}

// contextMenu 让元素右键（或 macOS 下 Control+左键）时在指针处弹出菜单（代替原生右键菜单）。
func contextMenu(e ui.Element, build func(m *popMenu)) {
	contextMenuWith(e, 3, "", build)
}

// contextMenuKey 与 contextMenu 相同，但用显式稳定 key 绑定跨重建身份，供列表行在刷新时原位续接右键菜单。
func contextMenuKey(e ui.Element, key string, build func(m *popMenu)) {
	contextMenuWith(e, 3, key, build)
}

func contextMenuWith(e ui.Element, skip int, explicitKey string, build func(m *popMenu)) {
	e.NoContextMenu()
	st := menuStateFor(e, skip, explicitKey)
	e.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind != ui.PointerPress {
			return
		}
		secondary := ev.Button == 1 || (ev.Button == 0 && ev.Mods&ui.Ctrl != 0 && runtime.GOOS == "darwin")
		if !secondary {
			return
		}
		if explicitKey == "" && st.mountKey.root != (ui.Element{}) {
			// 打开瞬间统计同一调用点同时存活的锚点数：多于 1 个说明来自列表循环，重建时不得靠 pc 猜接管目标。
			menuStatesMu.Lock()
			siblings := 0
			for _, other := range menuStates {
				if other.mountKey == st.mountKey {
					siblings++
					if siblings > 1 {
						break
					}
				}
			}
			menuStatesMu.Unlock()
			st.ambiguous = siblings > 1
		}
		b := e.Bounds()
		st.open, st.x, st.y = true, ev.Window.X, ev.Window.Y
		st.dx, st.dy = ev.Window.X-b.X, ev.Window.Y-b.Y
		st.reset()
	})
	contextMenuOverlay(&e, st, build)
}

// contextMenuAt 在 st 记下的位置画开着的右键菜单：没有元素可挂的地方（终端插件交来的位置）用它。
func contextMenuAt(st *menuState, build func(m *popMenu)) {
	contextMenuOverlay(nil, st, build)
}

func contextAnchorPos(owner *ui.Element, st *menuState) ui.Point {
	p := st.posSig.Get()
	if owner != nil {
		b := owner.Bounds()
		if b.W > 0 || b.H > 0 || b.X != 0 || b.Y != 0 {
			return ui.Point{X: b.X + st.dx, Y: b.Y + st.dy}
		}
	}
	return p
}

func contextMenuOverlay(owner *ui.Element, st *menuState, build func(m *popMenu)) {
	st.syncOpen()
	ui.DynamicOn(st.openGenSig.Get, func(gen uint64) {
		if gen == 0 {
			return
		}
		// 在窗口级 Overlay 内放置 0×0 绝对锚点并用 AttachTo 挂出菜单：
		// 既保留 Overlay.from 回溯到外层 Popover 的锚点链，又由 AttachTo 自动翻转并贴边避让。
		ui.Overlay(func() {
			anchor := ui.Box().Key("posse-menu-at").Style(
				style.Position(style.Absolute),
				style.Left(func() float32 { return contextAnchorPos(owner, st).X }),
				style.Top(func() float32 { return contextAnchorPos(owner, st).Y }),
				style.Width(0),
				style.Height(0),
			).PassThrough(true)
			ui.AttachTo(anchor, ui.Placement{Side: ui.SideBottom, Align: style.Start}, func(panel ui.Element) {
				panel.Key("posse-menu").Role(ui.RolePopup).Style(style.Cursor(style.CursorDefault))
				mountMenuPanel(panel, st, build, gen)
			})
		})
	})
}

// mountMenuPanel 挂载菜单浮层：配置样式、焦点、外部点击、键盘导航，并在信号驱动下渲染菜单项。
func mountMenuPanel(panel ui.Element, st *menuState, build func(m *popMenu), gen uint64) {
	st.panelEl = panel
	if st.animatedGen == gen {
		floatingStatic(panel)
	} else {
		st.animatedGen = gen
		floating(panel)
	}
	panel.Style(
		style.Padding(4),
		style.MinWidth(200),
		style.MaxWidth(360),
		style.MaxHeight(menuMaxHeight()),
		style.Overflow(style.Scroll),
	).Role(ui.RoleMenu).Focusable().AutoFocus()

	var current *popMenu
	pick := func(picked int) {
		if picked == 0 {
			return
		}
		keep := current != nil && menuKeepsOpen(current, picked)
		if !keep {
			st.close(false)
		}
		seq := 0
		build(newPopMenu(&seq, picked))
		if keep {
			st.itemsRev.Update(func(n uint64) uint64 { return n + 1 })
		} else if st.open {
			st.close(false)
		}
	}

	panel.OnPressOutside(func() {
		if st.openGenSig.Peek() != gen {
			return
		}
		st.close(false)
	})
	panel.OverlayShortcut(0, ui.KeyEscape, func() {
		if st.openGenSig.Peek() != gen {
			return
		}
		if st.panelSeq != 0 {
			st.closePanel(st.panelSeq, panel)
			return
		}
		st.close(true)
	})
	bindMenuKeys(panel, st, func() *popMenu { return current }, pick)
	ui.OnCleanup(func() {
		st.cancelHoverTimer()
	})

	ui.Dynamic(func() {
		st.itemsRev.Get()
		seq := 0
		m := newPopMenu(&seq, -1)
		build(m)
		current = m
		st.focused = true
		if pseq := st.panelSeqSig.Peek(); pseq != 0 {
			if it := findItem(m.items, pseq); it == nil || it.panel == nil || it.disabled {
				st.setPanel(0)
				st.panelLocked, st.panelHovered = false, false
			}
		}
		drawMenuItems(panel, m, st, 0, pick)
	})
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

// bindMenuKeys 处理方向键、回车、空格和 Esc：↑↓ 在第一层或展开的子菜单里移动，→ 展开子菜单或自定义面板、← 收起，回车/空格选中。
func bindMenuKeys(panel ui.Element, st *menuState, getMenu func() *popMenu, pick func(seq int)) {
	panel.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods != 0 {
			return false
		}
		if ev.Key == ui.KeyEscape {
			if st.panelSeq != 0 {
				// 左栏持有焦点且右栏展开时，优先消费 Esc 仅收起右栏，避免穿透关掉整张外层菜单
				st.closePanel(st.panelSeq, panel)
				return true
			}
			st.close(true)
			return true
		}
		// 右栏自定义面板聚焦输入框或锁定时，不抢占任何菜单级快捷键（空格、方向键、回车留给输入框）
		if st.panelSeq != 0 && (st.panelLocked || !panel.Focused()) {
			return false
		}
		m := getMenu()
		if m == nil {
			return false
		}
		items := m.items
		level := 0
		getHot := func() int { return st.hot }
		setHot := st.setHot
		if st.sub != 0 {
			if it := findItem(m.items, st.sub); it != nil && it.sub != nil {
				items = it.sub.items
				level = 1
				getHot = func() int { return st.subHot }
				setHot = st.setSubHot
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
			cur := getHot()
			i := -1
			for k, s := range on {
				if s == cur {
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
			setHot(on[i])
			st.revealItem(level, on[i])
		}
		switch ev.Key {
		case ui.KeyDown:
			move(1)
			return true
		case ui.KeyUp:
			move(-1)
			return true
		case ui.KeyLeft:
			if st.panelSeq != 0 {
				prev := st.panelSeq
				st.cancelHoverTimer()
				st.setPanel(0)
				st.panelLocked, st.hoverDismissed = false, prev
			} else {
				st.setSub(0)
			}
			return true
		case ui.KeyRight:
			it := findItem(items, getHot())
			switch {
			case it == nil || it.disabled:
			case it.sub != nil:
				st.setSub(it.seq)
				st.setSubHot(0)
			case it.panel != nil:
				st.cancelHoverTimer()
				st.setPanel(it.seq)
				st.hoverDismissed = 0
			}
			return true
		case ui.KeyEnter, ui.KeySpace:
			it := findItem(items, getHot())
			switch {
			case it == nil || it.disabled:
			case it.sub != nil:
				st.setSub(it.seq)
				st.setSubHot(0)
			case it.panelOnly:
				st.cancelHoverTimer()
				st.setPanel(it.seq)
				st.hoverDismissed = 0
			default:
				pick(it.seq)
			}
			return true
		default:
			return false
		}
	})
}

func findItem(items []*menuItem, seq int) *menuItem {
	for _, it := range items {
		if it.seq == seq {
			return it
		}
	}
	return nil
}

// drawMenuItems 画一层菜单项。level 0 是第一层，1 是子菜单。
func drawMenuItems(leftPanel ui.Element, m *popMenu, st *menuState, level int, pick func(seq int)) {
	// 勾选标记与图标共用行首槽；只有同一项兼有两者时才另外留出勾选列。
	var checks, icons, separateChecks bool
	for _, it := range m.items {
		checks = checks || it.checked != nil
		icons = icons || it.icon != nil || it.lead != nil || it.spin
		separateChecks = separateChecks || it.checked != nil && (it.icon != nil || it.lead != nil)
	}
	faintColor := func() style.Color { return colors(ui.Current().Theme()).faint }

	rowMap := make(map[int]ui.Element, len(m.items))
	if level == 0 {
		st.rows = rowMap
	} else {
		st.subRows = rowMap
	}
	var firstChecked ui.Element
	firstRow := true

	prevSep := true
	for i, it := range m.items {
		if it.sep {
			// 开头、结尾和连着的分隔线不画
			if !prevSep && i < len(m.items)-1 {
				hline().Key(it.seq).Style(style.Margin(4, 6))
				prevSep = true
			}
			continue
		}
		prevSep = false
		item := it
		itemSeq := item.seq
		hasSub := item.sub != nil
		hasPanel := item.panel != nil

		topMargin := float32(2)
		if firstRow {
			topMargin = 0
			firstRow = false
		}
		row := ui.Row().Key(itemSeq).Style(
			style.Height(sz(28)),
			style.NoShrink(true),
			style.Margin(topMargin, 0, 0, 0),
			style.Padding(0, 8, 0, 8),
			style.Gap(8),
			style.Radius(rRow),
			style.Align(style.Center),
		).Role(ui.RoleMenuItem).Label(item.label)
		rowMap[itemSeq] = row
		if firstChecked == (ui.Element{}) && item.checked != nil && *item.checked {
			firstChecked = row
		}
		if item.tip != "" {
			row.Tooltip(item.tip)
		}
		if item.disabled {
			row.Style(style.Cursor(style.CursorDefault))
		} else {
			row.Style(
				hoverColorTransition,
				style.Background(func() style.Color {
					pal := colors(ui.Current().Theme())
					hot := st.hotSig.Get()
					if level > 0 {
						hot = st.subHotSig.Get()
					}
					if hasPanel && st.panelSeqSig.Get() == itemSeq {
						return pal.fill
					}
					if itemSeq == hot || (hasSub && st.subSig.Get() == itemSeq) {
						return pal.wash
					}
					return style.Transparent
				}),
			)
			row.OnHover(func(in bool) {
				if level > 0 {
					if in {
						st.setSubHot(itemSeq)
					}
					return
				}
				if !in {
					if st.ptr == itemSeq {
						st.ptr = 0
					}
					if st.hoverSeq == itemSeq || st.hoverSeq == -1 {
						st.cancelHoverTimer()
					}
					if st.hoverDismissed == itemSeq {
						st.hoverDismissed = 0
					}
					return
				}
				st.ptr = itemSeq
				st.setHot(itemSeq)
				if st.hoverDismissed != 0 && st.hoverDismissed != itemSeq {
					st.hoverDismissed = 0
				}
				if hasSub {
					st.setSub(itemSeq)
					st.cancelHoverTimer()
					st.setPanel(0)
				} else if st.sub != 0 {
					st.setSub(0)
				}
				if hasPanel {
					if st.panelSeq == itemSeq {
						st.cancelHoverTimer()
					} else if !st.panelLocked && st.hoverDismissed != itemSeq {
						delay := menuPanelOpenDelay
						if st.panelSeq != 0 {
							delay = menuPanelSwitchDelay
						}
						st.scheduleHover(itemSeq, delay, func() {
							if st.open && st.ptr == itemSeq && !st.panelLocked && st.hoverDismissed != itemSeq {
								st.setPanel(itemSeq)
								st.panelOpenedAt = time.Now()
							}
						})
					}
				} else if st.panelSeq != 0 && !st.panelLocked {
					st.scheduleHover(-1, menuPanelSwitchDelay, func() {
						if st.open && st.ptr == itemSeq && !st.panelLocked && !st.panelHovered {
							st.setPanel(0)
						}
					})
				}
			})
			if hasSub {
				row.OnClick(func() {
					st.cancelHoverTimer()
					st.setPanel(0)
					st.setSub(itemSeq)
				})
			} else {
				panelOnly := item.panelOnly
				row.OnClick(func() {
					if panelOnly {
						st.cancelHoverTimer()
						st.setPanel(itemSeq)
						st.hoverDismissed = 0
					} else {
						pick(itemSeq)
					}
				})
			}
		}

		var fgAttr, iconAttr, checkAttr style.Attr
		switch {
		case item.disabled:
			fgAttr = style.TextColor(faintColor)
			iconAttr = style.TextColor(faintColor)
			checkAttr = style.TextColor(faintColor)
		case item.danger:
			fgAttr = style.TextColor(style.Palette.Danger)
			iconAttr = style.TextColor(style.Palette.Danger)
			checkAttr = style.TextColor(style.Palette.Accent)
		default:
			fgAttr = style.TextColor(style.Palette.Text)
			iconAttr = style.TextColor(style.Palette.TextMuted)
			checkAttr = style.TextColor(style.Palette.Accent)
		}
		mutedAttr := style.TextColor(faintColor)

		row.Children(func() {
			drawCheck := func() {
				if item.checked != nil && *item.checked {
					ui.Icon(iconCheck).Style(style.FontSize(iconSize), checkAttr)
				}
			}
			if separateChecks {
				ui.Box().Style(style.Width(iconSize), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(drawCheck)
			}
			if icons || checks && !separateChecks {
				ui.Box().Style(style.Width(iconSize), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					switch {
					case item.lead != nil:
						item.lead()
					case item.spin:
						hexSpinner(iconSize, style.Palette.Accent, "")
					case item.icon != nil:
						ui.Icon(item.icon).Style(style.FontSize(iconSize), iconAttr)
					case !separateChecks:
						drawCheck()
					}
				})
			}
			ui.Text(item.label).Style(style.FontSize(fsBody), fgAttr, style.Grow(1), style.Shrink(1), style.SingleLine(true))
			if item.tail != nil {
				item.tail()
			}
			if item.keys != "" {
				ui.Text(item.keys).Style(style.FontSize(fsSmall), mutedAttr, style.NoShrink(true))
			}
			if hasSub {
				// 与 item.panel 的 miniBox 居中容器同宽，确保同菜单内子菜单箭头与面板箭头严格纵向对齐
				ui.Box().Style(style.Width(miniBox()), style.Height(miniBox()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
					ui.Icon(iconChevron).Style(style.FontSize(fsSmall), mutedAttr)
				})
			} else if hasPanel {
				ch := ui.Box().Key("chev").Style(style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true))
				if !item.disabled {
					_, p := curPalette()
					ch.Style(hoverColorTransition, style.Hover(style.Background(p.fill)))
					ch.OnHover(func(in bool) {
						if in && !st.panelLocked && st.panelSeq != itemSeq && st.hoverDismissed != itemSeq {
							st.cancelHoverTimer()
							st.setPanel(itemSeq)
							st.panelOpenedAt = time.Now()
						}
					})
					ch.OnClick(func() {
						st.cancelHoverTimer()
						if st.panelSeq == itemSeq && time.Since(st.panelOpenedAt) >= 400*time.Millisecond {
							st.setPanel(0)
							st.panelLocked, st.hoverDismissed = false, itemSeq
						} else {
							st.setPanel(itemSeq)
							st.panelLocked, st.hoverDismissed, st.panelOpenedAt = false, 0, time.Time{}
						}
					})
				}
				ch.Children(func() {
					ui.Icon(iconChevron).Style(style.FontSize(fsSmall), mutedAttr)
				})
			}
		})

		if hasSub && !item.disabled {
			subMenu := item.sub
			ui.Show(func() bool { return st.subSig.Get() == itemSeq }, func() {
				ui.AttachTo(row, ui.Placement{Side: ui.SideRight, Align: style.Start, Offset: 2}, func(subPanel ui.Element) {
					st.subPanelEl = subPanel
					subPanel.Key("posse-submenu").Role(ui.RoleMenu).Style(style.Cursor(style.CursorDefault))
					floating(subPanel).Style(
						style.Padding(4),
						style.MinWidth(180),
						style.MaxWidth(360),
						style.MaxHeight(menuMaxHeight()),
						style.Overflow(style.Scroll),
					)
					drawMenuItems(leftPanel, subMenu, st, 1, pick)
				})
			})
		}

		if hasPanel && !item.disabled {
			panelDraw := item.panel
			ui.Show(func() bool { return st.panelSeqSig.Get() == itemSeq }, func() {
				noAnim := st.animatedInst == st.panelInst
				if !noAnim {
					st.animatedInst = st.panelInst
				}
				panelDraw(menuPanelHost{
					anchor:    row,
					st:        st,
					inst:      st.panelInst,
					noAnimate: noAnim,
					closePanel: func() {
						st.closePanel(itemSeq, leftPanel)
					},
					closeMenu: func() {
						st.close(false)
					},
				})
			})
		}
	}
	if firstChecked != (ui.Element{}) {
		opts := ui.ScrollIntoViewOptions{Align: style.Center, NearestContainer: true}
		if level > 0 {
			firstChecked.ScrollIntoView(opts)
		} else if st.revealedGen != st.openGen {
			st.revealedGen = st.openGen
			firstChecked.ScrollIntoView(opts)
		}
	}
}

// sysMenu 是 mygo 自己的菜单（文字输入框、可选文字、编辑器的编辑菜单）：经 PresentMenus 交给 Posse，照样自绘。
// 每个原生窗口各自持有一份 sysMenu 与独立 rev 信号，互不串窗。
type sysMenu struct {
	items    []ui.MenuEntry
	choose   func(id int)
	st       menuState
	rev      *ui.Signal[uint64]
	choseRev uint64 // 最近一次点击菜单项触发回调时的单调序号，用于 filesPanel 仅在当拍保留选区
}

func (sm *sysMenu) ensureRev() *ui.Signal[uint64] {
	if sm.rev == nil {
		sm.rev = ui.NewSignal(uint64(0))
	}
	return sm.rev
}

func (sm *sysMenu) present(items []ui.MenuEntry, x, y float32, choose func(id int)) {
	rev := sm.ensureRev()
	sm.items = items
	sm.choose = choose
	sm.st = menuState{open: true, x: x, y: y}
	rev.Update(func(n uint64) uint64 { return n + 1 })
}

func (sm *sysMenu) close() {
	sm.items = nil
	sm.choose = nil
	sm.st = menuState{}
	if sm.rev != nil {
		sm.rev.Update(func(n uint64) uint64 { return n + 1 })
	}
}

// presentMenu 是交给主窗口 mygo 的菜单呈现器，在主线程、帧外调用。
func (a *app) presentMenu(items []ui.MenuEntry, x, y float32, choose func(id int)) {
	a.sysMenu.present(items, x, y, choose)
}

// sysMenuView 画主窗口 mygo 交来的菜单；最后画，压在对话框上面。
func (a *app) sysMenuView() {
	a.sysMenuViewFor(&a.sysMenu)
}

// sysMenuViewFor 渲染指定窗口的独立系统编辑菜单，只订阅该窗口自己的 sysMenu.rev。
func (a *app) sysMenuViewFor(sm *sysMenu) {
	rev := sm.ensureRev()
	ui.DynamicOn(rev.Get, func(_ uint64) {
		if !sm.st.open {
			return
		}
		choose := sm.choose
		items := sm.items
		contextMenuAt(&sm.st, func(m *popMenu) {
			addEntries(m, items, func(id int) {
				// 交回 mygo 时不能在建界面的过程中
				a.update(func() {
					sm.choseRev++
					choose(id)
				})
			})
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
