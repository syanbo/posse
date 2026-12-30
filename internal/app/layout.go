package app

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/locales"
)

// 分栏：一个工作区的主区域可以左右、上下任意分成几格（最多 maxColumns），是一棵分割树；同方向连着分的摊平成一层。
// 每格有自己的标签栏，标签是终端或打开的文件，每个标签只在一格里。标签的先后仍按工作区的终端顺序（termOrder）
// 和打开的文件顺序，分栏只记每个标签在哪一格，侧栏会话的顺序不受影响。
// 选中的标签（activeTerm，文件时加上 filesView.cur）就是焦点格选中的那个：选中别格里的标签，焦点跟着过去；
// 选中还不在任何一格的标签（新开的终端、新打开的文件）放进焦点格。每格只接入它选中的那个终端。

// maxColumns 是最多几格：再多每格只剩几十列、十几行，agent 的界面就挤坏了。
const maxColumns = 4

// paneNode 是分割树的一个节点：Split 为空时是一格（Tabs、Active、ID），否则按 Split 把 Kids 左右（h）或上下（v）排开。
// 终端不在列表里了也不从 Tabs 删：常驻进程交接时可能有一次轮询的列表不全，删了就回不到原来那格。
type paneNode struct {
	ID     string     `json:"id,omitempty"`
	Split  string     `json:"split,omitempty"`
	Kids   []paneNode `json:"kids,omitempty"`
	Share  float32    `json:"share,omitempty"` // 在上一层里占的比例（同层相对，0 当 1）
	Tabs   []string   `json:"tabs,omitempty"`
	Active string     `json:"active,omitempty"`
}

// layoutState 是一个工作区的分栏，存在 ui.json 的 panes 里；只有一格时没有记录。
type layoutState struct {
	Root  paneNode `json:"root"`
	Focus string   `json:"focus,omitempty"` // 焦点格的 ID
}

const (
	splitH = "h" // 左右排
	splitV = "v" // 上下排
)

func (n paneNode) weight() float32 {
	if n.Share <= 0 {
		return 1
	}
	return n.Share
}

func (n paneNode) clone() paneNode {
	n.Tabs = slices.Clone(n.Tabs)
	n.Kids = slices.Clone(n.Kids)
	for i := range n.Kids {
		n.Kids[i] = n.Kids[i].clone()
	}
	return n
}

func (s layoutState) clone() layoutState {
	s.Root = s.Root.clone()
	return s
}

// leaves 按从左上到右下的顺序列出各格。
func (n *paneNode) leaves(out []*paneNode) []*paneNode {
	if n.Split == "" {
		return append(out, n)
	}
	for i := range n.Kids {
		out = n.Kids[i].leaves(out)
	}
	return out
}

func (s *layoutState) leaf(id string) *paneNode {
	for _, l := range s.Root.leaves(nil) {
		if l.ID == id {
			return l
		}
	}
	return nil
}

// newID 是一格没用过的编号。
func (s *layoutState) newID() string {
	n := 0
	for _, l := range s.Root.leaves(nil) {
		if v, err := strconv.Atoi(strings.TrimPrefix(l.ID, "p")); err == nil && v > n {
			n = v
		}
	}
	return "p" + strconv.Itoa(n+1)
}

// colView 是这一帧显示的一格（空格不显示），按从左上到右下的顺序排在 a.cols 里。
type colView struct {
	id     string   // 格的 ID；没分栏时为空
	tabs   []string // 这一格的标签，按标签栏的顺序
	active string   // 选中的标签；文件标签里没有打开的文件时为 filesTabID，什么都没选时为空
	// 这一格贴着主区域的哪几边：贴顶的标签栏在标题栏的位置，贴右的盖着右侧面板
	top, left, right bool
}

// nodeView 是这一帧显示的分割树：空格去掉，只剩一个的层收掉。
type nodeView struct {
	cell   int // 是一格时它在 a.cols 里的下标，否则为 -1
	split  string
	kids   []*nodeView
	weight []float32 // 各子节点占的比例，加起来是 1
	path   []int     // 在 layoutState.Root 里的位置，改比例时用
	at     []int     // 各子节点在保存的 Kids 里的下标
	key    string    // 元素的键：取第一格的 ID，结构变了元素也认得出
}

// 文件标签在分栏里的键：路径加前缀，和终端 ID（t_ 开头）、filesTabID 都不会冲突。
const docKeyPrefix = "doc:"

func docKey(d *fileDoc) string {
	if d.viewID != 0 {
		return docKeyPrefix + "view:" + strconv.Itoa(d.viewID)
	}
	return docKeyPrefix + d.path
}

func isDocKey(k string) bool { return strings.HasPrefix(k, docKeyPrefix) }

// isTermKey 报告标签键是终端。
func isTermKey(k string) bool { return k != "" && k != filesTabID && !isDocKey(k) && !isDiscKey(k) }

// tabKeys 是工作区所有打开的标签，按标签栏的顺序：先是未休眠的终端，再是打开的文件。
func (a *app) tabKeys(w *workspace) []string {
	keys := make([]string, 0, len(w.Terminals))
	for _, t := range w.Terminals {
		if a.isOpenTab(t) {
			keys = append(keys, t.ID)
		}
	}
	if v := a.files[w.ID]; v != nil {
		for _, d := range v.docs {
			keys = append(keys, docKey(d))
		}
	}
	return keys
}

// hasTabKey 报告标签键 key 当前是否仍在工作区 w 的打开标签列表里。
func (a *app) hasTabKey(w *workspace, key string) bool {
	return w != nil && key != "" && slices.Contains(a.tabKeys(w), key)
}

// docByKey 是标签键对应的打开的文件，没有时为 nil。
func (a *app) docByKey(w *workspace, key string) *fileDoc {
	v := a.files[w.ID]
	if v == nil || !isDocKey(key) {
		return nil
	}
	for _, d := range v.docs {
		if docKey(d) == key {
			return d
		}
	}
	return nil
}

// currentKey 是选中的标签：选中的终端，或文件标签里当前的文件。选的已经不在了时为空。
func (a *app) currentKey(w *workspace) string {
	id := a.activeTerm[w.ID]
	if id == filesTabID {
		if v := a.files[w.ID]; v != nil && v.cur != nil && slices.Contains(v.docs, v.cur) {
			return docKey(v.cur)
		}
		return ""
	}
	if slices.ContainsFunc(w.Terminals, func(t terminalInfo) bool { return t.ID == id && a.isOpenTab(t) }) {
		return id
	}
	return ""
}

// selectKey 选中一个标签。focus 表示把键盘焦点也给它（点标签、切换格），只是跟着焦点格换时不给。
func (a *app) selectKey(w *workspace, key string, focus bool) {
	if w != nil {
		if curKey := a.currentKey(w); isDocKey(curKey) && curKey != key {
			if prevDoc := a.docByKey(w, curKey); prevDoc != nil {
				a.autoSaveDocOnBlur(prevDoc)
			}
		}
	}
	// 键盘焦点只给看得见的工作区：在侧栏关掉别的工作区的会话时不把焦点拉到当前终端上
	focus = focus && w.ID == a.selected
	if focus {
		a.blurVisibleWebView(w, key)
	}
	switch {
	case isDocKey(key):
		d := a.docByKey(w, key)
		if d == nil {
			return
		}
		v := a.showFiles(w)
		if v.cur != d {
			v.cur = d
			a.saveFilesState(v)
		}
		if focus {
			d.focus = true
		}
	case key == filesTabID:
		a.showFiles(w)
	case key != "":
		a.activeTerm[w.ID] = key
		if focus {
			a.focusTerm = true
		}
	}
}

// layoutOf 是工作区记下的分栏。
func (a *app) layoutOf(wsID string) (layoutState, bool) {
	st, ok := a.state.Panes[wsID]
	return st, ok
}

// activateExistingTabInLayout 在显式打开或切到已存在于分栏布局某格的标签时，
// 同步将该格的 Active 与 Focus 写回 layoutState，避免焦点格为空休眠预览格时被 syncColumns 挡住。
func (a *app) activateExistingTabInLayout(w *workspace, key string) {
	if w == nil || key == "" {
		return
	}
	st, ok := a.layoutOf(w.ID)
	if !ok {
		return
	}
	for _, l := range st.Root.leaves(nil) {
		if slices.Contains(l.Tabs, key) {
			if l.Active != key || st.Focus != l.ID {
				st = st.clone()
				if nl := st.leaf(l.ID); nl != nil {
					nl.Active = key
					st.Focus = nl.ID
					a.setLayoutState(w.ID, st, false)
				}
			}
			return
		}
	}
}

// setLayout 记下分栏，不到两格就删掉记录（回到一格）。焦点格不在了换成第一格。
func (a *app) setLayout(wsID string, st layoutState) {
	a.setLayoutState(wsID, st, true)
}

func (a *app) setLayoutState(wsID string, st layoutState, save bool) {
	ls := st.Root.leaves(nil)
	if len(ls) < 2 {
		a.dropLayout(wsID)
		return
	}
	if st.leaf(st.Focus) == nil {
		st.Focus = ls[0].ID
	}
	if a.state.Panes == nil {
		a.state.Panes = map[string]layoutState{}
	}
	a.state.Panes[wsID] = st
	if save {
		a.saveState()
	}
}

func (a *app) dropLayout(wsID string) {
	if _, ok := a.state.Panes[wsID]; !ok {
		return
	}
	delete(a.state.Panes, wsID)
	a.saveState()
}

// paneGoneAfter 是分栏里的终端从列表里消失多久才拿掉：交接时终端会从列表里短暂消失，回来还要回到原来那格。
const paneGoneAfter = 30 * time.Second

// prunePanes 清理分栏记录：工作区删了的整份删掉；格里的终端不在列表里超过 paneGoneAfter 的拿掉
// （别处关掉、自己退出的终端），不然 ui.json 和每帧的查找随历史终端数一直增长。
func (a *app) prunePanes(now time.Time) bool {
	if len(a.state.Panes) == 0 {
		a.paneGone = nil
		a.paneDue.Store(false)
		return false
	}
	seen := map[string]bool{}
	changed := false
	for wsID, saved := range a.state.Panes {
		w := a.workspace(wsID)
		if w == nil {
			delete(a.state.Panes, wsID)
			changed = true
			continue
		}
		st := saved.clone()
		drop := false
		for _, leaf := range st.Root.leaves(nil) {
			leaf.Tabs = slices.DeleteFunc(leaf.Tabs, func(k string) bool {
				if isDiscKey(k) {
					// 清理旧版本 ui.json 分栏里遗留的群聊 Tab 键
					drop = true
					return true
				}
				if !isTermKey(k) || slices.ContainsFunc(w.Terminals, func(t terminalInfo) bool { return t.ID == k && a.isOpenTab(t) }) {
					return false
				}
				if a.paneGone == nil {
					a.paneGone = map[string]time.Time{}
				}
				at, ok := a.paneGone[k]
				if !ok {
					a.paneGone[k], seen[k] = now, true
					return false
				}
				if now.Sub(at) < paneGoneAfter {
					seen[k] = true
					return false
				}
				// 拿掉了就不用再记（下面按 seen 清掉）
				drop = true
				return true
			})
			if leaf.Active != "" && !slices.Contains(leaf.Tabs, leaf.Active) && len(leaf.Tabs) > 0 {
				leaf.Active = leaf.Tabs[0]
			}
		}
		if drop {
			previewPane := a.parkedPreviewPaneID(w)
			prune(&st, func(l *paneNode) bool { return len(l.Tabs) > 0 || (previewPane != "" && l.ID == previewPane) })
			a.setLayout(wsID, st)
			changed = true
		}
	}
	for k := range a.paneGone {
		if !seen[k] {
			delete(a.paneGone, k)
		}
	}
	a.paneDue.Store(len(a.paneGone) > 0)
	if changed {
		a.saveState()
	}
	return changed
}

// renameColumnKey 把格里的标签键 from 原地换成 to（预览标签被下一次单击换掉时），不挪格。
func (a *app) renameColumnKey(wsID, from, to string) {
	saved, ok := a.layoutOf(wsID)
	if !ok {
		return
	}
	st := saved.clone()
	for _, l := range st.Root.leaves(nil) {
		if j := slices.Index(l.Tabs, from); j >= 0 {
			l.Tabs[j] = to
			if l.Active == from {
				l.Active = to
			}
			a.setLayout(wsID, st)
			return
		}
	}
}

// prune 收起 keep 说不要的格，只剩一个子节点的层收掉（它占上一层的比例给剩下的那个），
// 同方向套着的层摊平。焦点格收起了，焦点给原来排在它前面的格（最前的给后面的）。
func prune(st *layoutState, keep func(*paneNode) bool) {
	order := st.Root.leaves(nil)
	ids := make([]string, len(order))
	for i, l := range order {
		ids[i] = l.ID
	}
	root, ok := pruneNode(st.Root, keep)
	if !ok {
		root = paneNode{ID: "p1"}
	}
	st.Root = root
	if st.leaf(st.Focus) != nil {
		return
	}
	at := slices.Index(ids, st.Focus)
	for d := 1; at >= 0 && d < len(ids); d++ {
		for _, j := range []int{at - d, at + d} {
			if j >= 0 && j < len(ids) && st.leaf(ids[j]) != nil {
				st.Focus = ids[j]
				return
			}
		}
	}
	if ls := st.Root.leaves(nil); len(ls) > 0 {
		st.Focus = ls[0].ID
	}
}

func pruneNode(n paneNode, keep func(*paneNode) bool) (paneNode, bool) {
	if n.Split == "" {
		return n, keep(&n)
	}
	var kids []paneNode
	for _, k := range n.Kids {
		k, ok := pruneNode(k, keep)
		if !ok {
			continue
		}
		// 同方向的子层摊平：它的子节点按它占的比例分到这一层
		if k.Split == n.Split {
			sum := float32(0)
			for _, g := range k.Kids {
				sum += g.weight()
			}
			for _, g := range k.Kids {
				g.Share = k.weight() * g.weight() / sum
				kids = append(kids, g)
			}
			continue
		}
		kids = append(kids, k)
	}
	switch len(kids) {
	case 0:
		return n, false
	case 1:
		kids[0].Share = n.Share
		return kids[0], true
	}
	n.Kids = kids
	return n, true
}

// syncColumns 定下这一帧显示哪几格（a.cols、a.tree）、焦点在哪格（a.pane）：新标签放进焦点格，
// 选中的标签在哪格焦点就在哪格，选中的不在了就换成焦点格选中的那个。
func (a *app) syncColumns(w *workspace) {
	a.cols, a.tree, a.pane, a.split, a.focusHidden = a.cols[:0], nil, 0, false, false
	saved, ok := a.layoutOf(w.ID)
	// 刚打开窗口、第一次选这个工作区时打开的文件或网页还没恢复：仅恢复标签元数据，不提前拉起目录树读取
	if a.files[w.ID] == nil {
		if a.savedFilesView(w) == nil && ok && slices.ContainsFunc(saved.Root.leaves(nil), func(l *paneNode) bool { return slices.ContainsFunc(l.Tabs, isDocKey) }) {
			a.initFilesView(w, false)
		}
	}
	keys := a.tabKeys(w)
	single := func() {
		active := a.currentKey(w)
		if active == "" && a.filesActive(w) {
			active = filesTabID
		}
		a.cols = append(a.cols[:0], colView{tabs: keys, active: active, top: true, left: true, right: true})
		a.tree = &nodeView{cell: 0}
		a.pane = 0
	}
	if !ok {
		single()
		return
	}
	st := saved.clone()
	changed := false
	previewPane := a.parkedPreviewPaneID(w)
	keepLeaf := func(l *paneNode) bool { return len(l.Tabs) > 0 || (previewPane != "" && l.ID == previewPane) }
	// 关掉、被预览替换掉的文件不留在格里（打开的文件就在窗口进程里，不会像终端列表那样一时不全）；
	// 格里什么都不剩了（且没有休眠预览撑着）就收起
	files := a.files[w.ID] != nil
	for _, l := range st.Root.leaves(nil) {
		n := len(l.Tabs)
		l.Tabs = slices.DeleteFunc(l.Tabs, func(k string) bool {
			if isDiscKey(k) {
				return true
			}
			return files && isDocKey(k) && !slices.Contains(keys, k)
		})
		changed = changed || len(l.Tabs) != n || !keepLeaf(l)
	}
	if changed {
		prune(&st, keepLeaf)
	}
	ls := st.Root.leaves(nil)
	if len(ls) < 2 {
		a.setLayout(w.ID, st)
		single()
		return
	}
	where := map[string]*paneNode{}
	for _, l := range ls {
		for _, k := range l.Tabs {
			where[k] = l
		}
	}
	focus := st.leaf(st.Focus)
	if focus == nil {
		focus, changed = ls[0], true
	}
	cur := a.currentKey(w)
	if l, ok := where[cur]; ok && l != focus && !(previewPane != "" && focus.ID == previewPane && len(focus.Tabs) == 0) {
		focus, changed = l, true
	}
	for _, k := range keys {
		if _, ok := where[k]; !ok {
			focus.Tabs = append(focus.Tabs, k)
			where[k] = focus
			changed = true
		}
	}
	if cur != "" && slices.Contains(focus.Tabs, cur) && focus.Active != cur {
		focus.Active, changed = cur, true
	}
	if st.Focus != focus.ID {
		st.Focus, changed = focus.ID, true
	}
	if changed {
		a.setLayout(w.ID, st)
	}
	present := map[string]bool{}
	for _, k := range keys {
		present[k] = true
	}
	a.tree = a.buildView(&st.Root, nil, keys, present, previewPane, true, true, true)
	if len(a.cols) == 0 {
		single()
		return
	}
	a.pane = slices.IndexFunc(a.cols, func(c colView) bool { return c.id == st.Focus })
	a.split = len(a.cols) > 1
	// 焦点格还在、只是它的终端一时不在列表里（交接）：选中和焦点都不动，画面上先把第一格当焦点格，
	// 免得焦点永久跳到别格
	if a.pane < 0 {
		a.pane, a.focusHidden = 0, true
		return
	}
	// 选中的不在了（关掉、刚打开窗口）：换成焦点格选中的那个
	if active := a.cols[a.pane].active; active != "" && a.currentKey(w) != active {
		a.selectKey(w, active, false)
	}
	// 跨工作区或单格转分屏进入休眠预览时，在目标布局同步后绑定真实焦点格 ID。
	if a.previewingParked(w) != nil && a.parkedPreview.paneID == "" && a.cols[a.pane].id != "" {
		a.parkedPreview.paneID = a.cols[a.pane].id
	}
}

// buildView 把保存的树 n 变成这一帧显示的树，顺带按顺序把各格放进 a.cols。没有一个标签还在且未被休眠预览占用的格不显示。
func (a *app) buildView(n *paneNode, path []int, keys []string, present map[string]bool, previewPane string, top, left, right bool) *nodeView {
	if n.Split == "" {
		var tabs []string
		for _, k := range keys {
			if slices.Contains(n.Tabs, k) {
				tabs = append(tabs, k)
			}
		}
		if len(tabs) == 0 && (previewPane == "" || n.ID != previewPane) {
			return nil
		}
		active := n.Active
		if len(tabs) == 0 {
			active = ""
		} else if !slices.Contains(tabs, active) {
			active = tabs[0]
		}
		a.cols = append(a.cols, colView{id: n.ID, tabs: tabs, active: active, top: top, left: left, right: right})
		return &nodeView{cell: len(a.cols) - 1, path: path, key: n.ID}
	}
	v := &nodeView{cell: -1, split: n.Split, path: path}
	// 先看哪些子节点还显示，才知道谁是第一个、最后一个
	var shown []int
	for i := range n.Kids {
		if hasPresent(&n.Kids[i], present, previewPane) {
			shown = append(shown, i)
		}
	}
	total := float32(0)
	for j, i := range shown {
		first, last := j == 0, j == len(shown)-1
		kt, kl, kr := top, left, right
		if n.Split == splitH {
			kl, kr = left && first, right && last
		} else {
			kt = top && first
		}
		kid := a.buildView(&n.Kids[i], append(slices.Clone(path), i), keys, present, previewPane, kt, kl, kr)
		if kid == nil {
			continue
		}
		v.kids = append(v.kids, kid)
		v.at = append(v.at, i)
		v.weight = append(v.weight, n.Kids[i].weight())
		total += n.Kids[i].weight()
	}
	switch len(v.kids) {
	case 0:
		return nil
	case 1:
		return v.kids[0]
	}
	for i := range v.weight {
		v.weight[i] /= total
	}
	v.key = v.kids[0].key
	return v
}

func hasPresent(n *paneNode, present map[string]bool, previewPane string) bool {
	for _, l := range n.leaves(nil) {
		if previewPane != "" && l.ID == previewPane {
			return true
		}
		if slices.ContainsFunc(l.Tabs, func(k string) bool { return present[k] }) {
			return true
		}
	}
	return false
}

// paneIDs 是每格该接入的终端：选中的是终端的格。
func (a *app) paneIDs(cur *terminalInfo) [maxColumns]string {
	var ids [maxColumns]string
	for i := range a.cols {
		col := &a.cols[i]
		// 没分栏时选中的终端可能刚由 currentTerminal 定下（还没选过、选的没了）
		if col.id == "" && cur != nil && !isDocKey(col.active) && col.active != filesTabID {
			col.active = cur.ID
		}
		if isTermKey(col.active) && i < maxColumns {
			ids[i] = col.active
		}
	}
	return ids
}

// splitShown 报告主区域这一帧分成了几格。
func (a *app) splitShown() bool { return a.split }

// colOf 是标签在这一帧的哪一格（a.cols 的下标），不在时为 -1。
func (a *app) colOf(key string) int {
	for i, col := range a.cols {
		if slices.Contains(col.tabs, key) {
			return i
		}
	}
	return -1
}

// splitFocusTerm 是焦点格选中的终端：选中的终端还没定下来（刚打开窗口、从文件标签回来时原来的终端没了）时选它，
// 免得选成第一个终端、把焦点换到它那格。
func (a *app) splitFocusTerm(w *workspace) string {
	st, ok := a.layoutOf(w.ID)
	if !ok {
		return ""
	}
	l := st.leaf(st.Focus)
	if l == nil {
		return ""
	}
	if id := l.Active; isTermKey(id) && slices.ContainsFunc(w.Terminals, func(t terminalInfo) bool { return t.ID == id && a.isOpenTab(t) }) {
		return id
	}
	return ""
}

// removeKey 把标签从它所在的格拿掉：它是那格选中的就换成同一格里挨着的（先后再前）。返回那一格，不在任何一格时为 nil。
func (a *app) removeKey(w *workspace, st *layoutState, key string) *paneNode {
	var from *paneNode
	for _, l := range st.Root.leaves(nil) {
		if j := slices.Index(l.Tabs, key); j >= 0 {
			l.Tabs = slices.Delete(l.Tabs, j, j+1)
			from = l
		}
	}
	if from == nil {
		return nil
	}
	// 同一格里还在的标签，按标签栏的顺序
	var rest []string
	at := -1
	for _, k := range a.tabKeys(w) {
		if k == key {
			at = len(rest)
		} else if slices.Contains(from.Tabs, k) {
			rest = append(rest, k)
		}
	}
	if from.Active == key || !slices.Contains(rest, from.Active) {
		from.Active = ""
		if len(rest) > 0 {
			from.Active = rest[min(max(at, 0), len(rest)-1)]
		}
	}
	return from
}

// presentKeep 是 prune 的条件：格里还有标签在（不算不在列表里的终端）。
func (a *app) presentKeep(w *workspace) func(*paneNode) bool {
	present := map[string]bool{}
	for _, k := range a.tabKeys(w) {
		present[k] = true
	}
	return func(l *paneNode) bool { return slices.ContainsFunc(l.Tabs, func(k string) bool { return present[k] }) }
}

// 标签放到一格上的位置：移进这一格，或在它的哪一边拆出新的一格。
type dropSide uint8

const (
	sideNone dropSide = iota
	sideIn
	sideLeft
	sideRight
	sideTop
	sideBottom
)

func (s dropSide) axis() string {
	if s == sideTop || s == sideBottom {
		return splitV
	}
	return splitH
}

func (s dropSide) before() bool { return s == sideLeft || s == sideTop }

// insertBeside 在格 id 的 side 那边放上 leaf：上一层就是这个方向时插在它旁边、平分它占的比例，否则把它换成两格的一层。
func insertBeside(n *paneNode, id string, side dropSide, leaf paneNode) bool {
	if n.Split == "" {
		if n.ID != id {
			return false
		}
		old := *n
		old.Share = 0
		leaf.Share = 0
		kids := []paneNode{old, leaf}
		if side.before() {
			kids[0], kids[1] = leaf, old
		}
		*n = paneNode{Split: side.axis(), Share: n.Share, Kids: kids}
		return true
	}
	for i := range n.Kids {
		k := &n.Kids[i]
		if k.Split == "" && k.ID == id && n.Split == side.axis() {
			half := k.weight() / 2
			k.Share, leaf.Share = half, half
			at := i + 1
			if side.before() {
				at = i
			}
			n.Kids = slices.Insert(n.Kids, at, leaf)
			return true
		}
		if insertBeside(k, id, side, leaf) {
			return true
		}
	}
	return false
}

// moveTab 把标签移到第 target 格（a.cols 的下标）：side 为 sideIn 时移进去，否则在它那一边拆出新的一格放它。
// 原来那格空了就收起；标签选中、焦点给它。
func (a *app) moveTab(w *workspace, key string, target int, side dropSide) {
	if target < 0 || target >= len(a.cols) || side == sideNone {
		return
	}
	d := a.docByKey(w, key)
	if side == sideIn {
		if _, ok := a.layoutOf(w.ID); !ok || a.cols[target].id == "" {
			return
		}
		for _, k := range a.cols[target].tabs {
			if other := a.docByKey(w, k); d != nil && other != nil && other != d && other.fileDocument == d.fileDocument {
				a.dropDoc(a.files[w.ID], d)
				a.selectKey(w, k, true)
				return
			}
		}
	}
	st, id := a.layoutForPane(w, target)
	a.removeKey(w, &st, key)
	// 跨格移动的文件转成常驻：预览标签换格后还被下一次单击换掉，就像被关掉了
	if d != nil {
		d.transient = false
	}
	dest := id
	if side == sideIn {
		l := st.leaf(id)
		l.Tabs = append(l.Tabs, key)
		l.Active = key
	} else {
		dest = st.newID()
		insertBeside(&st.Root, id, side, paneNode{ID: dest, Tabs: []string{key}, Active: key})
	}
	st.Focus = dest
	prune(&st, a.presentKeep(w))
	a.setLayout(w.ID, st)
	a.selectKey(w, key, true)
}

func (a *app) layoutForPane(w *workspace, i int) (layoutState, string) {
	id := a.cols[i].id
	saved, ok := a.layoutOf(w.ID)
	if ok && id != "" {
		return saved.clone(), id
	}
	return layoutState{Root: paneNode{ID: "p1", Tabs: a.tabKeys(w), Active: a.currentKey(w)}}, "p1"
}

func (a *app) splitFileTab(w *workspace, d *fileDoc, i int, side dropSide) {
	if !a.canSplitFile(i, side) {
		return
	}
	v := a.files[w.ID]
	at := slices.Index(v.docs, d)
	if at < 0 || d.virtual() || !slices.Contains(a.cols[i].tabs, docKey(d)) {
		return
	}
	st, id := a.layoutForPane(w, i)
	dest := st.newID()
	v.nextDocView++
	view := d.addView(v.nextDocView)
	view.returnKey = docKey(d)
	d.transient = false
	v.docs = slices.Insert(v.docs, at+1, view)
	st.leaf(id).Active = docKey(d)
	key := docKey(view)
	insertBeside(&st.Root, id, side, paneNode{ID: dest, Tabs: []string{key}, Active: key})
	st.Focus = dest
	prune(&st, a.presentKeep(w))
	a.setLayout(w.ID, st)
	a.selectKey(w, key, true)
}

// 一格最窄多宽、最矮多高：拖分隔线拖不过它，拆不出比它小的格。
func colMinWidth() float32  { return sz(240) }
func rowMinHeight() float32 { return sz(140) }

func (a *app) paneFitsSplit(i int, side dropSide) bool {
	if i < 0 || i >= len(a.cols) {
		return false
	}
	size := a.cellSize[i]
	return size == (ui.Point{}) ||
		(side.axis() == splitH && size.X >= 2*colMinWidth()) ||
		(side.axis() == splitV && size.Y >= 2*rowMinHeight())
}

func (a *app) canSplitFile(i int, side dropSide) bool {
	return len(a.cols) < maxColumns && a.paneFitsSplit(i, side)
}

// canSplitWith 报告把 key 拖到第 i 格 side 那一边能不能拆出新的一格：不超过 maxColumns（它原来那格会空掉、收起的不算），
// 拆开后两半都不小于最小尺寸；它是第 i 格唯一的标签时不行（拿出来再放回去还是这样）；
// 它所在的格正好就挨在第 i 格那一边、只有它一个标签时也不行（放下去还是原样，只改了比例）。
func (a *app) canSplitWith(key string, i int, side dropSide) bool {
	if !a.paneFitsSplit(i, side) {
		return false
	}
	from := a.colOf(key)
	alone := from >= 0 && len(a.cols[from].tabs) == 1
	if from == i && alone {
		return false
	}
	if len(a.cols) >= maxColumns && !(alone && from != i) {
		return false
	}
	if alone && from >= 0 {
		if st, ok := a.layoutOf(a.selected); ok && adjacent(&st.Root, a.cols[i].id, a.cols[from].id, side) {
			return false
		}
	}
	return true
}

// adjacent 报告格 other 是不是和格 id 同在一层、按 side 的方向紧挨在它那一边。
func adjacent(n *paneNode, id, other string, side dropSide) bool {
	for i := range n.Kids {
		k := &n.Kids[i]
		if k.Split == "" && k.ID == id && n.Split == side.axis() {
			j := i + 1
			if side.before() {
				j = i - 1
			}
			return j >= 0 && j < len(n.Kids) && n.Kids[j].Split == "" && n.Kids[j].ID == other
		}
		if adjacent(k, id, other, side) {
			return true
		}
	}
	return false
}

// dropColumnKey 在用户关掉标签时把它从分栏里拿掉：焦点格选中的是它就换成同一格挨着的，那格空了焦点给旁边的格。
func (a *app) dropColumnKey(w *workspace, key string) {
	a.dropColumnKeysWithReturn(w, map[string]bool{key: true}, key, "")
}

func (a *app) dropColumnKeysWithReturn(w *workspace, deadKeys map[string]bool, origKey, returnKey string) bool {
	saved, ok := a.layoutOf(w.ID)
	if !ok || len(deadKeys) == 0 {
		return false
	}
	st := saved.clone()
	tabOrder := a.tabKeys(w)
	focusID := st.Focus
	wasCurrent := deadKeys[a.currentKey(w)]
	var foundAny, closedActiveInFocus bool
	var focusLeaf *paneNode
	for _, l := range st.Root.leaves(nil) {
		if l.ID == focusID {
			focusLeaf = l
		}
		if !slices.ContainsFunc(l.Tabs, func(k string) bool { return deadKeys[k] }) {
			continue
		}
		foundAny = true
		prevActive := l.Active
		activeClosed := deadKeys[prevActive]
		if l.ID == focusID && activeClosed {
			closedActiveInFocus = true
		}
		l.Tabs = slices.DeleteFunc(l.Tabs, func(k string) bool { return deadKeys[k] })
		// 同一格里还在的标签，按标签栏的顺序
		var rest []string
		at := -1
		for _, k := range tabOrder {
			if k == prevActive {
				at = len(rest)
			} else if slices.Contains(l.Tabs, k) {
				rest = append(rest, k)
			}
		}
		if activeClosed || !slices.Contains(rest, l.Active) {
			l.Active = ""
			paneReturn := ""
			if activeClosed {
				if prevActive == origKey && returnKey != "" {
					paneReturn = returnKey
				} else if isDocKey(prevActive) {
					paneReturn = a.resolveClosingReturn(w, prevActive, deadKeys)
				}
			}
			switch {
			case paneReturn != "" && slices.Contains(rest, paneReturn):
				l.Active = paneReturn
			case len(rest) > 0:
				l.Active = rest[min(max(at, 0), len(rest)-1)]
			}
		}
	}
	if !foundAny {
		return false
	}
	previewPane := a.parkedPreviewPaneID(w)
	// 只收起这样空掉且未被休眠预览占用的格：别的格里一时不在列表里的终端（交接）还要回到原来那格
	prune(&st, func(l *paneNode) bool { return len(l.Tabs) > 0 || (previewPane != "" && l.ID == previewPane) })
	prunedFocused := focusLeaf != nil && st.leaf(focusID) == nil
	// 网页单独成格关闭后若它所在的格被收起，优先把焦点切回来源会话所在的格。
	returnedToPane := ""
	if prunedFocused && returnKey != "" && !deadKeys[returnKey] && a.hasTabKey(w, returnKey) {
		for _, l := range st.Root.leaves(nil) {
			if slices.Contains(l.Tabs, returnKey) {
				st.Focus = l.ID
				l.Active = returnKey
				returnedToPane = l.ID
				break
			}
		}
	}
	next := ""
	if l := st.leaf(st.Focus); l != nil {
		next = l.Active
	}
	a.setLayoutState(w.ID, st, false)
	// 休眠预览格刚关掉最后一个底层标签时，保留预览与当前焦点格，不把选中切走。
	if previewPane != "" && focusID == previewPane && focusLeaf != nil && len(focusLeaf.Tabs) == 0 && st.Focus == previewPane {
		a.saveState()
		return true
	}
	// 仅在关掉了焦点格当前标签、当前全局标签或焦点格被收起时交接焦点，关同格后台标签不打断地址栏/查找框输入。
	if closedActiveInFocus || wasCurrent || prunedFocused {
		if returnedToPane != "" && returnedToPane == previewPane {
			a.clearParkedPreview()
		} else if prunedFocused && previewPane != "" && st.Focus == previewPane && next == "" {
			a.parkedPreview.focus = true
		}
		a.selectKey(w, next, true)
	}
	a.saveState()
	return true
}

// focusColumn 把焦点换到第 i 格：选中那格选中的标签。focus 表示把键盘焦点也给它（切换格的快捷键），
// 点进那格时已经有了。
func (a *app) focusColumn(w *workspace, i int, focus bool) {
	if i < 0 || i >= len(a.cols) {
		return
	}
	prev := a.currentKey(w)
	col := a.cols[i]
	a.pane = i
	layoutChanged := false
	if st, ok := a.layoutOf(w.ID); ok && col.id != "" && st.Focus != col.id {
		st.Focus = col.id
		// 先更新内存布局、暂不触发 saveState，等下方 selectKey 同步当前标签后再统一保存，
		// 避免同步触发 syncColumns 时看到旧的 currentKey 把焦点拉回原格。
		a.setLayoutState(w.ID, st, false)
		layoutChanged = true
	}
	finish := func() {
		if layoutChanged {
			a.saveState()
		} else {
			a.markDirty()
		}
	}
	if i == a.parkedPreviewCol(w) {
		if focus {
			a.blurVisibleWebView(w, "")
			a.parkedPreview.focus = true
		}
		// 同步底层选择保证 syncColumns 维持该格焦点，但不把键盘焦点给被预览覆盖的终端或文件。
		if col.active != "" {
			a.selectKey(w, col.active, false)
		}
		finish()
		return
	}
	a.selectKey(w, col.active, focus)
	a.rememberTabReturn(w, col.active, prev)
	finish()
}

// splitNew 是「向右分栏」「向下分栏」：在焦点格那一边拆出一格，放一个新 shell。
func (a *app) splitNew(m locales.Messages, w *workspace, side dropSide) {
	if w == nil {
		return
	}
	if w.ID == chatVirtualID {
		a.withRealWorkspace(m, w, func(cw *workspace) {
			a.syncColumns(cw)
			a.splitNew(m, cw, side)
		})
		return
	}
	if len(a.cols) >= maxColumns {
		a.warn(m.TabSplitMax(), "")
		return
	}
	if size := a.cellSize[a.pane]; size != (ui.Point{}) && (side.axis() == splitH && size.X < 2*colMinWidth() || side.axis() == splitV && size.Y < 2*rowMinHeight()) {
		a.warn(m.TabSplitTooSmall(), "")
		return
	}
	// 连按 ⌘D 时终端还没建好：只建一个
	if a.splitPending[w.ID] {
		return
	}
	if a.splitPending == nil {
		a.splitPending = map[string]bool{}
	}
	a.splitPending[w.ID] = true
	wsID := w.ID
	r := a.request()
	go func() {
		var t terminalInfo
		err := r.call("terminal.create", map[string]any{"workspace": wsID}, &t, 10*time.Second)
		// 先刷新让新终端进列表：列表里还没有它时 moveTab 找不到它所在的格
		r.refresh()
		a.update(func() {
			delete(a.splitPending, wsID)
			if !r.current() {
				return
			}
			w := a.workspace(wsID)
			if err != nil || w == nil || a.selected != wsID {
				return
			}
			// 新终端这时可能已经被放进焦点格（新标签都放进焦点格），moveTab 把它拿出来。
			// 等终端的时候可能已经拖满了四格：那就留在焦点格
			a.syncColumns(w)
			if !a.canSplitWith(t.ID, a.pane, side) {
				a.selectKey(w, t.ID, true)
				title := m.TabSplitTooSmall()
				if len(a.cols) >= maxColumns {
					title = m.TabSplitMax()
				}
				a.warn(title, m.TabSplitPlacedHere())
				return
			}
			a.moveTab(w, t.ID, a.pane, side)
		})
	}()
}

// mergeColumns 是「合并所有分栏」：同一文件留一份视图，优先保留选中的。
func (a *app) mergeColumns(w *workspace) {
	a.dropLayout(w.ID)
	if v := a.files[w.ID]; v != nil {
		keep := make(map[*fileDocument]*fileDoc)
		if v.cur != nil {
			keep[v.cur.fileDocument] = v.cur
		}
		for _, d := range slices.Clone(v.docs) {
			if other := keep[d.fileDocument]; other != nil && other != d {
				a.dropDoc(v, d)
			} else {
				keep[d.fileDocument] = d
			}
		}
	}
	a.selectKey(w, a.currentKey(w), true)
}

// switchColumn 是「切换分栏」：焦点按从左上到右下的顺序换到下一格（dir 为 1）或上一格，到头了绕回来。
func (a *app) switchColumn(w *workspace, dir int) {
	if !a.splitShown() {
		return
	}
	a.focusColumn(w, (a.pane+dir+len(a.cols))%len(a.cols), true)
}

// splitKey 处理终端里按的分栏快捷键（scopeTerminal：编辑器里 ⌘D、⌘] 另有用处）。
func (a *app) splitKey(v *termView, mods ui.Modifiers, key ui.Key) bool {
	w, _ := a.findTerminal(v.id)
	if w == nil {
		return false
	}
	// 刚点进另一格、界面还没重建时，焦点格还记着原来那格：按键是哪格收到的就以哪格为准。
	// 界面正要把焦点移到焦点格（刚切换格）时不算：这时按键还落在原来那格
	if !a.focusTerm {
		a.focusPaneOf(w, v)
	}
	switch {
	case a.keyIs("splitRight", mods, key):
		a.splitNew(appL(), w, sideRight)
	case a.keyIs("splitDown", mods, key):
		a.splitNew(appL(), w, sideBottom)
	case a.keyIs("closeSplit", mods, key):
		if !a.splitShown() {
			return false
		}
		a.mergeColumns(w)
	case a.keyIs("switchPane", mods, key):
		if !a.splitShown() {
			return false
		}
		dir := 1
		if key == ui.KeyBracketLeft {
			dir = -1
		}
		a.switchColumn(w, dir)
	default:
		return false
	}
	return true
}

// focusPaneOf 让 v 所在的格成为焦点格（分栏时）。
func (a *app) focusPaneOf(w *workspace, v *termView) {
	if i := slices.Index(a.panes[:], v); i >= 0 && i != a.pane && a.splitShown() {
		a.focusColumn(w, i, false)
	}
}

// splitFrom 是终端右键菜单的分栏：从右键的那一格分出去，不管焦点在哪一格。
func (a *app) splitFrom(w *workspace, v *termView, side dropSide) {
	a.focusPaneOf(w, v)
	a.splitNew(appL(), w, side)
}

// columnMenu 是标签右键菜单里分栏的几项。
func (a *app) columnMenu(lm locales.Messages, m *popMenu, w *workspace, key string) {
	i := a.colOf(key)
	if i < 0 {
		return
	}
	d := a.docByKey(w, key)
	canCopy := d != nil && !d.virtual()
	right, down := lm.TabMoveRight(), lm.TabMoveDown()
	rightMoveIcon, downMoveIcon := iconSplitRight, iconSplitDown
	if canCopy {
		if m.Item(lm.TabSplitRight()).Icon(iconSplitRight).Disabled(!a.canSplitFile(i, sideRight)).Chosen() {
			a.splitFileTab(w, d, i, sideRight)
		}
		right, down = lm.TabSplitMoveRight(), lm.TabSplitMoveDown()
		rightMoveIcon, downMoveIcon = nil, nil
	}
	if m.Item(right).Icon(rightMoveIcon).Disabled(!a.canSplitWith(key, i, sideRight)).Chosen() {
		a.moveTab(w, key, i, sideRight)
	}
	if canCopy && m.Item(lm.TabSplitDown()).Icon(iconSplitDown).Disabled(!a.canSplitFile(i, sideBottom)).Chosen() {
		a.splitFileTab(w, d, i, sideBottom)
	}
	if m.Item(down).Icon(downMoveIcon).Disabled(!a.canSplitWith(key, i, sideBottom)).Chosen() {
		a.moveTab(w, key, i, sideBottom)
	}
	if a.splitShown() && m.Item(lm.TabMergePanes()).Icon(iconPane).Keys(a.keyText("closeSplit")).Chosen() {
		a.mergeColumns(w)
	}
}

// zoneAtPoint 按窗口坐标 at 在第 i 格内容上的位置算落点：靠哪条边（那一边长度的四分之一，最多 140）就在那一边拆出新的一格，
// 几条边都够近时取最近的；中间是移进这格。
func (a *app) zoneAtPoint(e ui.Element, at ui.Point, i int, key string) dropSide {
	b := e.Bounds()
	if b.W <= 0 || b.H <= 0 {
		return sideNone
	}
	x, y := at.X-b.X, at.Y-b.Y
	ex, ey := min(b.W/4, 140), min(b.H/4, 140)
	best, dist := sideNone, float32(0)
	for _, c := range []struct {
		side  dropSide
		d, at float32
	}{{sideLeft, x, ex}, {sideRight, b.W - x, ex}, {sideTop, y, ey}, {sideBottom, b.H - y, ey}} {
		if c.d < c.at && (best == sideNone || c.d/c.at < dist) && a.canSplitWith(key, i, c.side) {
			best, dist = c.side, c.d/c.at
		}
	}
	if best != sideNone {
		return best
	}
	if a.colOf(key) != i && i < len(a.cols) && a.cols[i].id != "" {
		return sideIn
	}
	return sideNone
}

// columnDrop 让一格的内容接住拖来的标签：拖着时盖一层强调色的淡底标出落点（拆出新的一格时是那半边），松手移过去。
func (a *app) columnDrop(w *workspace, e ui.Element, i int) {
	zoneSig := ui.NewSignal(sideNone)
	accent := style.Palette.Accent
	fill := soft(curTheme(), accent)
	e.OnDragOver(func(g tabDrag, over bool) {
		if !over || g.ws != w.ID {
			if zoneSig.Peek() != sideNone {
				zoneSig.Set(sideNone)
				e.Repaint()
			}
		}
	})
	e.OnDragMove(func(g tabDrag, at ui.Point) {
		if g.ws != w.ID {
			return
		}
		z := a.zoneAtPoint(e, at, i, g.key)
		if zoneSig.Peek() != z {
			zoneSig.Set(z)
			e.Repaint()
		}
	})
	e.DrawOver(func(p *ui.Painter, r ui.Rect) {
		zone := zoneSig.Peek()
		if zone == sideNone {
			return
		}
		switch zone {
		case sideLeft:
			r.W /= 2
		case sideRight:
			r.X += r.W / 2
			r.W /= 2
		case sideTop:
			r.H /= 2
		case sideBottom:
			r.Y += r.H / 2
			r.H /= 2
		}
		r = ui.Rect{X: r.X + 4, Y: r.Y + 4, W: r.W - 8, H: r.H - 8}
		p.Fill(r, fill, rCard)
		p.Border(r, accent, hairline, rCard)
	})
	e.OnDrop(func(g tabDrag, at ui.Point) {
		zoneSig.Set(sideNone)
		e.Repaint()
		if g.ws == w.ID {
			a.moveTab(w, g.key, i, a.zoneAtPoint(e, at, i, g.key))
			a.markDirty()
		}
	})
}

// splitGripWidth 是分栏分隔线的透明拖拽热区宽度（围绕 hairline 居中对称分布）。
const splitGripWidth float32 = 9

// gripKey 是分割树里一条分隔线的键：含工作区 ID、层路径和两侧可见子节点的键，避免切工作区或中间格隐藏时串用拖拽态。
func gripKey(wsID string, n *nodeView, i int) string {
	var b strings.Builder
	b.WriteString("split:")
	b.WriteString(wsID)
	for _, p := range n.path {
		b.WriteString("/" + strconv.Itoa(p))
	}
	b.WriteString(":" + strconv.Itoa(i))
	if i >= 0 && i+1 < len(n.kids) {
		b.WriteString(":" + n.kids[i].key + "|" + n.kids[i+1].key)
	}
	return b.String()
}

// gripShift 是把 n 层第 i 条分隔线拖动 d 之后实际挪的距离：两边都不小于最小尺寸。size 是这一层去掉分隔线后的长度。
func gripShift(n *nodeView, i int, d, size float32) float32 {
	if i+1 >= len(n.kids) || size <= 0 {
		return 0
	}
	least := colMinWidth()
	if n.split == splitV {
		least = rowMinHeight()
	}
	l, r := n.weight[i]*size, n.weight[i+1]*size
	lo, hi := -(l - min(least, l)), r-min(least, r)
	return min(max(d, lo), hi)
}

// layoutNode 找到保存的树里 path 那一层。
func layoutNode(st *layoutState, path []int) *paneNode {
	n := &st.Root
	for _, i := range path {
		if n.Split == "" || i >= len(n.Kids) {
			return nil
		}
		n = &n.Kids[i]
	}
	return n
}

// applySplitResize 按拖动的距离 d 调整 n 层第 i、i+1 个子节点的比例，返回比例是否发生变化。
// 拖动过程中 save 为 false（只改内存、实时重排），松手时再统一写 ui.json。
func (a *app) applySplitResize(w *workspace, n *nodeView, i int, d, size float32, save bool) bool {
	st, ok := a.layoutOf(w.ID)
	if !ok || i+1 >= len(n.kids) || size <= 0 {
		return false
	}
	shift := gripShift(n, i, d, size) / size
	if shift == 0 {
		return false
	}
	st = st.clone()
	node := layoutNode(&st, n.path)
	if node == nil || node.Split == "" {
		return false
	}
	sum := float32(0)
	for _, j := range n.at {
		sum += node.Kids[j].weight()
	}
	for k, j := range n.at {
		wt := n.weight[k]
		switch k {
		case i:
			wt += shift
		case i + 1:
			wt -= shift
		}
		n.weight[k] = wt
		node.Kids[j].Share = wt * sum
	}
	a.setLayoutState(w.ID, st, save)
	return true
}

// equalizeSplit 把 n 层显示着的子节点平分。
func (a *app) equalizeSplit(w *workspace, n *nodeView) {
	st, ok := a.layoutOf(w.ID)
	if !ok {
		return
	}
	st = st.clone()
	node := layoutNode(&st, n.path)
	if node == nil || node.Split == "" {
		return
	}
	sum := float32(0)
	for _, j := range n.at {
		sum += node.Kids[j].weight()
	}
	share := sum / float32(len(n.at))
	wt := float32(1) / float32(len(n.at))
	for k, j := range n.at {
		node.Kids[j].Share = share
		if k < len(n.weight) {
			n.weight[k] = wt
		}
	}
	a.setLayout(w.ID, st)
}

// columnsView 画主区域的分割树：每格是标签栏和下面的内容。
func (a *app) columnsView(w *workspace) {
	ui.Column().Key("cols:"+w.ID).Style(style.Grow(1), style.MinHeight(0)).Children(func() { a.nodeView(w, a.tree) })
}

// nodeAt 按路径在最新 a.tree 里找到对应的分割节点，供保留式分栏在权重变化时原地更新比例与把手位置。
func (a *app) nodeAt(path []int) *nodeView {
	n := a.tree
	for _, want := range path {
		if n == nil || n.cell >= 0 {
			return nil
		}
		idx := slices.Index(n.at, want)
		if idx < 0 || idx >= len(n.kids) {
			return nil
		}
		n = n.kids[idx]
	}
	return n
}

func splitFlexBox(horizontal bool, key string) ui.Element {
	if horizontal {
		return ui.Row().Key(key)
	}
	return ui.Column().Key(key)
}

// nodeView 画分割树的一层：子节点按比例左右或上下排开，中间是可以拖的分隔线。
// 拖分隔线时实时调整比例（不写盘，松手才写 ui.json），拖拽热区放在各格之后，避免被右/下侧分栏遮挡半边。
func (a *app) nodeView(w *workspace, n *nodeView) {
	if n.cell >= 0 {
		a.cellView(w, n.cell)
		return
	}
	c := ui.Current()
	h := n.split == splitH
	path := slices.Clone(n.path)
	wsID := w.ID
	box := splitFlexBox(h, "n-"+n.key)
	box.Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0), style.Align(style.Stretch))
	// 舒展模式下窗格已有 8pt 外留白与独立圆角细框，省去窗格间长分隔线避免三线并列（拖拽把手仍居中保留）。
	comfortable := normalizePaneDensity(a.windowOwner().state.PaneDensity) == paneDensityComfortable
	sep := float32(hairline)
	if comfortable {
		sep = 0
	}
	nKids := len(n.kids)
	axisSize := func(r ui.Rect) float32 {
		cur := r.W
		if !h {
			cur = r.H
		}
		return max(cur-sep*float32(nKids-1), 0)
	}
	sizeSig := ui.NewSignal(axisSize(box.Bounds()))
	box.DrawOver(func(_ *ui.Painter, r ui.Rect) {
		cur := axisSize(r)
		if cur > 0 && absDiff(cur, sizeSig.Peek()) > 0.5 && c != nil {
			c.Post(func() { sizeSig.Set(cur) })
		}
	})
	box.Children(func() {
		for i, kid := range n.kids {
			if i > 0 && sep > 0 {
				if h {
					vline()
				} else {
					hline()
				}
			}
			idx := i
			initW := n.weight[i]
			splitFlexBox(h, "k-"+kid.key).Style(
				style.Grow(func() float32 {
					a.sigs.track()
					a.sigs.layoutSig().Get()
					if cur := a.nodeAt(path); cur != nil && idx < len(cur.weight) {
						return cur.weight[idx]
					}
					return initW
				}),
				style.Shrink(1),
				style.Basis(0),
				style.MinWidth(0),
				style.MinHeight(0),
				style.Align(style.Stretch),
			).Children(func() {
				a.nodeView(w, kid)
			})
		}
		// 拖拽把手放在所有子格之后，盖在相邻两格上方，确保两侧热区对称可点
		for i := 0; i < nKids-1; i++ {
			a.splitGrip(wsID, box, path, n, i, sep, sizeSig)
		}
	})
}

func absDiff(a, b float32) float32 {
	if a > b {
		return a - b
	}
	return b - a
}

// splitGrip 是 n 层第 i 和第 i+1 个子节点之间的分隔线把手：实时拖动调比例、双击平分这一层。
// KeepFocus 避免按住分隔线拖完后清空终端或编辑器的键盘焦点。
func (a *app) splitGrip(wsID string, box ui.Element, path []int, fallback *nodeView, i int, sep float32, sizeSig *ui.Signal[float32]) {
	key := gripKey(wsID, fallback, i)
	h := fallback.split == splitH
	calcAt := func(curSize float32) float32 {
		curN := a.nodeAt(path)
		if curN == nil {
			curN = fallback
		}
		at := float32(0)
		for j := 0; j <= i && j < len(curN.weight); j++ {
			at += curN.weight[j] * max(curSize, 0)
			if j < i {
				at += sep
			}
		}
		return at
	}
	gripOffset := func() float32 {
		a.sigs.track()
		a.sigs.layoutSig().Get()
		return calcAt(sizeSig.Get()) + hairline/2 - splitGripWidth/2
	}
	grip := ui.Box().Key(key).KeepFocus().Style(style.Position(style.Absolute))
	if h {
		grip.Style(style.Top(0), style.Bottom(0), style.Left(gripOffset), style.Width(splitGripWidth), style.Cursor(style.CursorResizeEW))
	} else {
		grip.Style(style.Left(0), style.Right(0), style.Top(gripOffset), style.Height(splitGripWidth), style.Cursor(style.CursorResizeNS))
	}
	hl := newGripHighlight(grip, a.resizingSplit == key)
	endResize := func() bool {
		if a.resizingSplit != key {
			return false
		}
		a.resizingSplit, a.splitGrab = "", 0
		hl.setDragging(false)
		if a.splitDirty {
			a.splitDirty = false
			a.saveState()
		}
		return true
	}
	var lastPressAt time.Time
	var lastPressPos float32
	grip.OnHover(hl.setHovered)
	grip.OnPointer(func(ev ui.PointerEvent) {
		curW := a.workspace(wsID)
		curN := a.nodeAt(path)
		if curW == nil || curN == nil {
			return
		}
		c := ui.Current()
		bb := box.Bounds()
		curSize, pos := bb.W, ev.Window.X-bb.X
		if !h {
			curSize, pos = bb.H, ev.Window.Y-bb.Y
		}
		curSize -= sep * float32(len(curN.kids)-1)
		at := calcAt(curSize)
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			now := c.Now()
			if ev.Clicks == 2 || (!lastPressAt.IsZero() && now.Sub(lastPressAt) < 400*time.Millisecond && absDiff(pos, lastPressPos) <= 6) {
				lastPressAt = time.Time{}
				a.resizingSplit, a.splitGrab, a.splitDirty = "", 0, false
				a.splitDbl = key
				a.gripDrawn = true
				hl.setDragging(false)
				a.equalizeSplit(curW, curN)
				a.markLayoutDirty()
				return
			}
			lastPressAt, lastPressPos = now, pos
			if a.splitDbl != key {
				a.resizingSplit = key
				a.splitGrab = pos - at
				a.gripDrawn = true
				hl.setDragging(true)
			}
		case ui.PointerMove:
			if a.resizingSplit == key && a.splitDbl != key && curSize > 0 {
				delta := (pos - a.splitGrab) - at
				if absDiff(delta, 0) > 0.01 && a.applySplitResize(curW, curN, i, delta, curSize, false) {
					a.splitDirty = true
					a.gripDrawn = true
					a.markLayoutDirty()
				}
			}
		case ui.PointerRelease, ui.PointerCancel:
			if a.splitDbl == key {
				a.splitDbl = ""
			}
			if endResize() {
				a.markLayoutDirty()
			}
		}
	})
	markGrip := func() {
		if a.resizingSplit == key || a.splitDbl == key {
			a.gripDrawn = true
		}
	}
	markGrip()
	ui.Watch(a.sigs.track, func(_, _ uint64) { markGrip() })
	ui.OnCleanup(func() {
		endResize()
		if a.splitDbl == key {
			a.splitDbl = ""
		}
	})
	grip.Draw(func(pt *ui.Painter, r ui.Rect) {
		hl.paint(pt, r, h, 0)
	})
}

// cellView 画一格：标签栏和下面的内容。内容接住拖来的标签，按下时换焦点格。
func (a *app) cellView(w *workspace, i int) {
	c := ui.Current()
	wsID := w.ID
	col := a.cols[i]
	owner := a.windowOwner()
	comfortable := normalizePaneDensity(owner.state.PaneDensity) == paneDensityComfortable
	ui.Column().Key("cell-"+col.id).Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0)).Children(func() {
		stripHoldSig := ui.NewSignal(uint64(0))
		stripHold := &dragHoldState{bump: func() {
			stripHoldSig.Update(func(n uint64) uint64 { return n + 1 })
		}}
		var lastStripKey chromeKey
		var hasStripRev bool
		ui.DynamicOn(func() chromeKey {
			rev := a.sigs.track()
			stripHoldSig.Get()
			// 标签按下、拖放排序或标签栏菜单打开期间暂缓重建标签栏，避免后台刷脏销毁拖拽源或重启浮层（主题切换仍即时生效）。
			if hasStripRev && stripHold.active() && lastStripKey.theme == curTheme() {
				return lastStripKey
			}
			lastStripKey = chromeKey{rev, curTheme()}
			hasStripRev = true
			return lastStripKey
		}, func(chromeKey) {
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			curW := a.workspace(wsID)
			if curW == nil || i >= len(a.cols) {
				return
			}
			withMenuHold(stripHold, func() {
				a.columnStripWithHold(curW, i, stripHold)
			})
			curCol := a.cols[i]
			// 目录不在了：提示条在第一格的标签栏下面；空工作区页自己有这些按钮
			if curW.Missing && i == 0 && (a.splitShown() || curCol.active == filesTabID || isDocKey(curCol.active) || a.panes[0] != nil || a.parkedPreviewCol(curW) == 0) {
				a.missingBar(curW)
			}
		})
		canvasBg := func() style.Color {
			a.sigs.track()
			_, _, bg := chromeColors(a.windowOwner().state.ThemeMaterial)
			return bg
		}
		var body ui.Element
		mountBody := func(dimRadius float32, extra ...style.Attr) {
			body = ui.Column().Key("body").Style(style.Grow(1), style.MinHeight(0))
			if len(extra) > 0 {
				body.Style(extra...)
			}
			if i < maxColumns {
				body.Ref(&a.paneRef[i])
			}
			body.Children(func() { a.columnBody(w, i) })
			body.DrawOver(func(pt *ui.Painter, r ui.Rect) {
				if i < maxColumns {
					a.cellSize[i] = ui.Point{X: r.W, Y: r.H}
				}
				if a.windowOwner().state.InactivePaneDim && a.splitShown() && i != a.pane {
					pt.Fill(r, inactivePaneDimColor(c.Theme()), dimRadius)
				}
			})
			a.columnDrop(w, body, i)
		}
		if comfortable {
			ui.Column().Key("body-pad").Style(style.Grow(1), style.MinHeight(0), style.Padding(8), style.Background(canvasBg)).Children(func() {
				mountBody(rCard,
					style.Radius(rCard),
					style.Overflow(style.Clip),
					style.BorderWidth(hairline),
					style.BorderColor(func() style.Color {
						a.sigs.track()
						t := c.Theme()
						if a.splitShown() && i == a.pane {
							return activePaneBorderColor(t)
						}
						return colors(t).line
					}),
				)
			})
		} else {
			mountBody(0, style.Background(canvasBg))
		}
		ui.Watch(a.sigs.track, func(_, _ uint64) {
			body.Repaint()
		})
		body.OnPressInside(func() {
			if curW := a.workspace(wsID); curW != nil && len(a.cols) >= 2 && i != a.pane {
				a.focusColumn(curW, i, false)
				a.markDirty()
			}
		})
	})
}

// columnBody 画第 i 格的内容：休眠历史预览、选中的终端、文件，或空工作区。
func (a *app) columnBody(w *workspace, i int) {
	wsID := w.ID
	if pt := a.previewingParked(w); pt != nil && i == a.parkedPreviewCol(w) {
		a.reactive(func() {
			if curW := a.workspace(wsID); curW != nil {
				if live := a.previewingParked(curW); live != nil {
					a.parkedSessionPreview(curW, *live)
				}
			}
		})
		return
	}
	col := a.cols[i]
	switch {
	case col.active == filesTabID:
		a.reactive(func() { a.filesEmpty() })
	case isDocKey(col.active):
		activeKey := col.active
		// 能拿焦点：Markdown 预览、图片这些没有编辑器的，选中时（d.focus）也把键盘焦点从别格的终端拿过来
		box := ui.Column().Key(activeKey).Style(style.Grow(1), style.Shrink(1), style.MinHeight(0), style.Background(style.Palette.Background)).Focusable()
		box.Children(func() {
			a.docPaneView(wsID, activeKey, box, func() bool { return i == a.pane }, func() *workspace { return a.workspace(wsID) })
		})
	default:
		_, term := a.findTerminal(col.active)
		if term == nil || i >= maxColumns || a.panes[i] == nil {
			a.reactive(func() {
				curW := a.workspace(wsID)
				if curW == nil {
					return
				}
				if a.remoteOffline() {
					ui.Column().Key("pane-remote-offline").Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(24)).Children(func() {
						a.remoteStatusCard(nil)
					})
					return
				}
				if !a.splitShown() {
					a.emptyWorkspace(curW)
					return
				}
				// 接入失败，下一拍再试；这一格先空着，别的格照常
				ui.Box().Key("pane-empty").Style(style.Grow(1), style.Background(style.Palette.Background))
			})
			return
		}
		termID := term.ID
		a.reactive(func() {
			curW := a.workspace(wsID)
			if curW == nil {
				return
			}
			_, liveTerm := a.findTerminal(termID)
			if liveTerm == nil {
				return
			}
			if kind, label, held := a.terminalSizeHeld(i, liveTerm); held {
				a.sizeHeldBar(liveTerm.ID, kind, label)
			}
			if liveTerm.DiscussionID != "" {
				a.discTerminalBar(curW, *liveTerm)
			}
		})
		ui.DynamicOn(func() bool {
			a.sigs.track()
			a.sigs.cardModeSig().Get()
			return a.isCardMode(termID)
		}, func(cardOn bool) {
			if cardOn {
				a.sessionCardPane(wsID, i, termID)
				return
			}
			_, liveTerm := a.findTerminal(termID)
			if liveTerm == nil {
				liveTerm = term
			}
			a.termPane(i, liveTerm)
		})
	}
}

// columnStrip 是第 i 格的标签栏：这格的标签、新建终端的"+"；贴着顶边的在标题栏的位置（能拖窗口），
// 右上角那一格右边还有分支、面板这些按钮。
// 标签一段按内容宽度，放不下时收窄、左右滚动（切到哪个就滚到哪个）；"+"在滚动区外面，没放满时跟在最后一个标签后面，
// 放满了停在右边。横向滚动区通过 Scrollbars(false) 隐藏滚动条、仅保留左右边缘渐隐，触控板和滚轮照常能滚。
func (a *app) columnStrip(w *workspace, i int) {
	a.columnStripWithHold(w, i, nil)
}

func (a *app) columnStripWithHold(w *workspace, i int, stripHold *dragHoldState) {
	_, p := curPalette()
	_, bandBg, _ := chromeColors(a.windowOwner().state.ThemeMaterial)
	col := a.cols[i]
	corner := col.top && col.right
	baseLeft, right := float32(8), float32(4)
	if corner {
		right = iconBarPad()
	}
	seg := ui.Row().Key("strip").Style(
		style.Height(titleHeight()),
		style.NoShrink(true),
		style.Dynamic(func() style.Attr {
			left := baseLeft
			if col.top && col.left {
				left += a.barInset()
			}
			return style.Padding(0, right, 0, left)
		}),
		style.Gap(2), style.Align(style.Center), style.Background(bandBg), style.BorderColor(p.line), style.Overflow(style.Clip), style.BorderWidth(0, 0, hairline, 0),
	)
	if col.top {
		seg.DragWindow()
	}
	segSize := seg.Size()
	a.tabFileDrop(seg, w, i)
	seg.Children(func() {
		scroll := a.tabScrollState(w.ID + ":" + col.id)
		strip := fadeHorizontalEdges(
			ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Shrink(1), style.MinWidth(sz(72)), style.Height(titleHeight()), style.AlignSelf(style.Start), style.Align(style.Start)).Key("tabs").TrackScroll(scroll).Scrollbars(false),
			scroll, bandBg,
		)
		// 文件栏滑进来、窗口变窄之后，当前标签可能被挤到外面：监听真实布局宽度变化后直接滚回视野。
		stripSize := strip.Size()
		ui.Watch(stripSize.Get, func(sz, _ ui.Size) {
			if i >= maxColumns || sz.Width <= 0 || sz.Width == a.tabStripW[i] {
				return
			}
			prev := a.tabStripW[i]
			a.tabStripW[i] = sz.Width
			if prev > 0 {
				a.shownTab[i] = ""
				if el := a.activeTabRef[i]; el.Valid() {
					el.ScrollIntoView(ui.ScrollIntoViewOptions{})
				}
			}
		})
		focused := i == a.pane
		terms := map[string]terminalInfo{}
		for _, t := range w.Terminals {
			if a.isOpenTab(t) {
				terms[t.ID] = t
			}
		}
		docs := map[string]*fileDoc{}
		names := map[string]int{} // 同名文件的个数：同名的标签后面带上级目录名
		if v := a.files[w.ID]; v != nil {
			seen := make(map[*fileDocument]bool)
			for _, d := range v.docs {
				docs[docKey(d)] = d
				if !seen[d.fileDocument] {
					names[d.name(L())]++
					seen[d.fileDocument] = true
				}
			}
		}
		pt := a.previewingParked(w)
		previewing := pt != nil && i == a.parkedPreviewCol(w)
		strip.Children(func() {
			ui.Row().Style(style.Height(titleHeight()), style.Gap(2), style.Align(style.Center)).Children(func() {
				// 拖动排序会在这次遍历里重排终端和文件：遍历副本
				for _, key := range slices.Clone(col.tabs) {
					active := !previewing && key == col.active
					if d := docs[key]; d != nil {
						row := a.docTab(w, a.filesFor(w), d, docDetail(L(), d, names), i, active, focused)
						bindTabDragHold(row, stripHold)
					} else if term, ok := terms[key]; ok {
						a.tab(w, term, i, active, focused)
					}
				}
				if previewing {
					a.parkedTab(w, *pt, i, true, focused)
				}
			})
		})
		if !a.remoteOffline() {
			ui.Row().Style(style.NoShrink(true), style.Height(titleHeight()), style.Align(style.Center)).Children(func() { a.newTerminalButton(w, i) })
		}
		// 标签后面的空处也接住拖来的标签：移进这一格
		tail := ui.Box().Key("strip-tail").Style(style.Grow(1), style.AlignSelf(style.Stretch))
		tailOver := ui.NewSignal(false)
		tail.OnDragOver(func(g tabDrag, over bool) {
			tailOver.Set(over && g.ws == w.ID && a.colOf(g.key) != i && col.id != "")
			tail.Repaint()
		})
		accent := style.Palette.Accent
		tail.DrawOver(func(p *ui.Painter, r ui.Rect) {
			if !tailOver.Peek() {
				return
			}
			p.Fill(ui.Rect{X: r.X, Y: r.Y + 8, W: dropMarkWidth, H: r.H - 16}, accent, full(dropMarkWidth))
		})
		tail.OnDrop(func(g tabDrag, _ ui.Point) {
			tailOver.Set(false)
			tail.Repaint()
			if g.ws == w.ID && a.colOf(g.key) != i {
				a.moveTab(w, g.key, i, sideIn)
				a.markDirty()
			}
		})
		if !previewing && isTermKey(col.active) {
			if term, ok := terms[col.active]; ok && canFlipCardMode(&term) {
				termID := term.ID
				ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Margin(0, 4, 0, 0)).Children(func() {
					// 订阅顶栏实际布局宽度，拖窄窗口或分栏分隔线时立即切换紧凑图标态。
					ui.DynamicOn(func() bool {
						w := segSize.Get().Width
						if w <= 0 && i < maxColumns {
							w = a.cellSize[i].X
						}
						return w > 0 && (w < 460 || (corner && w < 560))
					}, func(compactToggle bool) {
						a.paneCardModeToggle(termID, compactToggle)
					})
				})
			}
		}
		if corner {
			ui.Row().Style(style.NoShrink(true), style.Align(style.Center)).Children(func() { a.tabBarButtons(w) })
		}
	})
}

// tabScrollState 返回指定工作区分栏标签栏的横向滚动状态，按工作区与分栏 ID 隔离，切工作区不串位。
func (a *app) tabScrollState(key string) *ui.ScrollState {
	if a.tabScroll == nil {
		a.tabScroll = map[string]*ui.ScrollState{}
	}
	s := a.tabScroll[key]
	if s == nil {
		s = ui.NewScrollState()
		a.tabScroll[key] = s
	}
	return s
}

// tabMark 在分栏时给焦点格选中的标签底下画一道强调色的短线，看得出键盘在哪格。
func tabMark(e ui.Element) {
	accent := style.Palette.Accent
	e.DrawOver(func(p *ui.Painter, r ui.Rect) {
		p.Fill(ui.Rect{X: r.X + 8, Y: r.Y + r.H - 2, W: r.W - 16, H: 2}, accent, 1)
	})
}

// bindTabDragHold 在标签按下与拖拽排序期间保活标签栏节点，同时保留拖拽时的半透明反馈（OnDragging 为单回调）。
func bindTabDragHold(e ui.Element, h *dragHoldState) {
	if h == nil {
		return
	}
	draggingSig := ui.NewSignal(false)
	e.Style(style.Opacity(func() float32 {
		if draggingSig.Get() {
			return 0.4
		}
		return 1
	}))
	var pressed, dragging bool
	release := func(flag *bool, count *int, bump bool) {
		if !*flag {
			return
		}
		*flag = false
		if *count > 0 {
			*count--
		}
		if bump && !h.active() && h.bump != nil {
			h.bump()
		}
	}
	e.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 && !pressed {
				pressed = true
				h.press++
			}
		case ui.PointerRelease:
			release(&pressed, &h.press, true)
		case ui.PointerCancel:
			release(&pressed, &h.press, false)
		}
	})
	e.OnDragging(func(on bool) {
		draggingSig.Set(on)
		if on {
			if !dragging {
				dragging = true
				h.drag++
			}
		} else {
			release(&dragging, &h.drag, true)
		}
	})
	ui.OnCleanup(func() {
		release(&pressed, &h.press, false)
		release(&dragging, &h.drag, false)
	})
}
