package app

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// Git 日志标签页，照 WebStorm 的 Log：左边是分支树（logrefs.go），中间是提交图和筛选栏（文字或哈希、分支、作者，文件历史时是路径），
// 右边是选中提交的说明和改的文件。提交的右键菜单有 cherry-pick、reset、revert、改提交信息、
// 和上一个提交合并、删除提交。

const (
	logPage = 300
)

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
type logDoc struct {
	read          gitRead
	repository    *gitState
	baseline      string
	nextSkip      int
	loadedFilter  gitx.LogFilter
	resume        bool
	filterPending bool
	root          string // 仓库根目录；整个仓库的日志跟着当前仓库换（useRepo），文件历史一直是文件所在的仓库
	filter        gitx.LogFilter
	text          string // 输入框里的文字，停顿后才应用到 filter
	author        string
	commits       []gitx.CommitInfo
	graph         *commitGraph // 提交图；按作者、文字筛选时为 nil，只画点
	jump          string       // 点了提交图的箭头、要跳去的提交还没读出来：往下读到它为止
	more          bool         // 还有更早的提交
	loading       bool
	again         bool // 这次读取期间引用变了：读完丢掉这次结果，再从头读并跟随
	gen           int
	filterGen     int // 筛选输入的防抖计数（applyLogFilter）
	commit        *commitView
	list          ui.ListState
	refsOpen      map[string]bool // 左边分支树展开了哪些组："local"、"remote"、"tags"、"remote:<远端>"
	refQuery      string
	refList       ui.ListState
	refCursor     string       // 分支树里键盘停在的行（refItem.key）
	focusList     bool         // 在分支树里按了 →：提交列表建出来时拿焦点
	err           string       // 上一次读日志的错误（筛选写错、选中的分支被删了），写在列表里
	notRepo       bool         // 不是 git 仓库：整页报错（d.kind 是 docError）
	hist          *fileHistory // 文件历史（filter.Path 非空）选中的提交和它的 diff
	head          bool         // 下次读日志时先读出当前分支，只看它（打开整个仓库的日志时默认选中当前分支）
	readGen       int          // 最近一次开始读日志时的 gen
}

func logKey(root string, f gitx.LogFilter) string {
	if f.Path != "" {
		return "log:path:" + filepath.Join(root, f.Path)
	}
	return "log:"
}

// openLog 在底部浮层里打开日志；path 非空时是这个文件的历史，branch 非空时只看这个分支，
// 整个仓库的日志不给 branch 时只看当前分支。
func (a *app) openLog(w *workspace, branch, path string) {
	if a.remoteHost() && !a.targetGitReady() && a.targetFileUnsupported("git.log") {
		return
	}
	v := a.filesFor(w)
	if v.remote && !a.targetGitSession(v) {
		return
	}
	v.logOpening = true
	request := a.request()
	a.withRepos(v, func() {
		if v.remote && (!v.logOpening || !a.targetGitCurrent(request, v)) {
			return
		}
		v.logOpening = false
		a.openLogIn(w, v.git, branch, path)
	})
}

// openLogIn 打开仓库 g 的日志（path 为空）或其中一个文件的历史（path 相对 g 的根目录）。
// 整个仓库的日志只有一个，对着当前仓库：g 不是当前仓库时先换过去。
func (a *app) openLogIn(w *workspace, g *gitState, branch, path string) {
	if a.remoteHost() && !a.targetGitReady() && a.targetFileUnsupported("git.log") {
		return
	}
	v := a.filesFor(w)
	if path == "" {
		a.useRepo(v, g)
	}
	f := gitx.LogFilter{Path: path}
	if branch != "" {
		f.Branches = []string{branch}
	}
	head := branch == "" && path == ""
	key := logKey(g.repo, f)
	a.setLogPanel(true)
	v.console = false
	for _, d := range v.logs {
		if d.path == key {
			if v.remote && v.logCur != nil && v.logCur != d {
				v.logCur.log.cancelTargetLog()
			}
			v.logCur = d
			if head || !slices.Equal(d.log.filter.Branches, f.Branches) {
				d.log.filter.Branches, d.log.head = f.Branches, head
				a.loadLog(v, d, false)
			}
			return
		}
	}
	d := &fileDoc{fileDocument: &fileDocument{path: key, started: true}, log: &logDoc{root: g.repo, filter: f, head: head}}
	// 整个仓库的日志排在最前面，文件历史按打开的先后排在后面
	if path == "" {
		v.logs = slices.Insert(v.logs, 0, d)
	} else {
		v.logs = append(v.logs, d)
	}
	if v.remote && v.logCur != nil {
		v.logCur.log.cancelTargetLog()
	}
	v.logCur = d
	a.loadLog(v, d, false)
}

// logPanelOpen 报告选中的工作区所在项目开着日志浮层。
func (a *app) logPanelOpen() bool { return a.state.LogPanels[a.panelProject()] }

func (a *app) setLogPanel(open bool) {
	if !open && a.remoteHost() {
		for _, v := range a.files {
			v.cancelTargetLogs()
		}
	}
	a.setProjectPanel(&a.state.LogPanels, a.panelProject(), open)
}

// toggleLogPanel 是 ⌘9 和标签栏的日志按钮：开着就隐藏，关着就打开（还没有日志时打开整个仓库的）。
func (a *app) toggleLogPanel(w *workspace) {
	if a.remoteHost() && !a.targetGitReady() && a.targetFileUnsupported("git.log") {
		return
	}
	if a.logPanelOpen() {
		a.setLogPanel(false)
		return
	}
	if v := a.filesFor(w); v.logCur == nil {
		a.openLog(w, "", "")
		return
	}
	a.setLogPanel(true)
}

// closeLog 关掉浮层里的一个文件历史；整个仓库的日志不关，只能隐藏浮层。
func (a *app) closeLog(v *filesView, d *fileDoc) {
	i := slices.Index(v.logs, d)
	if i < 0 {
		return
	}
	if v.remote {
		d.log.cancelTargetLog()
	}
	v.logs = slices.Delete(v.logs, i, i+1)
	if v.logCur == d {
		v.logCur = nil
		if len(v.logs) > 0 {
			v.logCur = v.logs[max(i-1, 0)]
		}
	}
}

// Git 日志浮层的高度，拖上边缘调整；上限还要给终端留出几行。
const (
	logPanelDefault = 340
	logPanelMin     = 180
	logPanelRoom    = 120
)

// logRowH 是提交列表一行的高度，跟着界面字号缩放。
func logRowH() float32 { return sz(32) }

func (a *app) logPanelHeight(avail float32) float32 {
	h := a.state.LogPanelHeight
	if h == 0 {
		h = logPanelDefault
	}
	if avail > 0 {
		h = min(h, avail-logPanelRoom)
	}
	return max(h, logPanelMin)
}

// logPanel 是从终端那一栏底边滑上来的 Git 日志浮层，照 WebStorm 底部的 Git 工具窗口：盖在终端上面、不改终端尺寸
// （改了里面的程序要按新行数重排），点别处不收，只有隐藏按钮、⌘9 和标签栏的日志按钮开关。
// 顶上一排是日志和文件历史的小标签，拖上边缘调高度。body 是终端那一栏，按它的高度限制浮层高度。
func (a *app) logPanel(w *workspace, body ui.Element) {
	c := ui.Current()
	if a.remoteHost() && !a.targetGitReady() {
		return
	}
	open := float32(0)
	if a.logPanelOpen() && a.gitBranch(w) != "" {
		open = 1
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	shown := body.AnimateTo("log-panel", open, ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut})
	if shown < 0.01 {
		return
	}
	v := a.filesFor(w)
	if v.logCur == nil {
		if open == 0 {
			return
		}
		// 仓库还没找完时 openLog 排在 withRepos 后面：已经排了就不再每帧排一个，找完时一次开几十个 git log
		if !v.logOpening {
			a.openLog(w, "", "")
		}
	}
	t := c.Theme()
	p := colors(t)
	h := a.logPanelHeight(body.Bounds().H)
	// TODO(mygo 1.0): .Bottom(-(1 - shown) * h) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Bottom(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Height(h) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Background(p.card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	panel := elevSheet(ui.Column().Key("log-panel").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(-(1-shown)*h), style.Height(h), style.Background(p.card)))
	panel.Children(func() {
		// TODO(mygo 1.0): .Background(p.band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(style.Height(sz(34)), style.NoShrink(true), style.Padding(0, 12, 0, 8), style.Gap(2), style.Align(style.Center), style.Background(p.band), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
			// 点 × 会在这次遍历里关掉文件历史：遍历副本
			for i, d := range slices.Clone(v.logs) {
				a.logTab(v, d)
				// 操作记录排在整个仓库的提交日志后面、文件历史前面
				if i == 0 {
					a.consoleTab(w, v)
				}
			}
			ui.Spacer()
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			iconButton(iconMinus, a.withKey(L().LogHide(), "gitLog")).OnClick(func() {
				a.setLogPanel(false)
			})
		})
		d := v.logCur
		if v.remote && a.logPanelOpen() && !v.console && d != nil {
			a.resumeTargetLog(v, d)
		}
		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch {
		case v.console:
			a.gitConsole(w, v)
		case d == nil:
		case d.kind == docLog:
			a.logView(w, v, d)
		case d.kind == docError && d.log != nil && d.log.notRepo:
			a.docMessage(v, d, L().GitNotRepo())
		case d.kind == docError:
			a.docMessage(v, d, d.err)
		default:
			ui.Text(L().CommonLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(16, 16))
		}
		// 拖上边缘调高度，松手才写 ui.json
		grip := ui.Box().Key("log-panel-grip").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(-3), style.Height(6), style.Cursor(style.CursorResizeNS))
		// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
		if _, dy, held := grip.Dragged(); held {
			a.state.LogPanelHeight = a.logPanelHeight(body.Bounds().H) - dy
			a.state.LogPanelHeight = a.logPanelHeight(body.Bounds().H)
			a.resizingLog = true
		} else if a.resizingLog {
			a.resizingLog = false
			a.saveState()
		}
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if grip.Hovered() || a.resizingLog {
			accent := style.Palette.Accent
			grip.Draw(func(pt *ui.Painter, r ui.Rect) {
				pt.Fill(ui.Rect{X: r.X, Y: r.Y + r.H/2 - 1, W: r.W, H: 2}, accent, 0)
			})
		}
	})
}

// logTab 是浮层顶上的一个小标签：整个仓库的日志写"提交日志"，文件历史写"历史"加文件名、可以关掉。
func (a *app) logTab(v *filesView, d *fileDoc) {
	active := v.logCur == d && !v.console
	label := L().LogCommitsTitle()
	if f := d.log.filter; f.Path != "" {
		label = L().LogHistoryTab(path.Base(f.Path))
	}
	row := ui.Row().Key(d.path).Style(style.Height(sz(26)), style.Margin(2, 0, 0, 0), style.Padding(0, 6, 0, 12), style.Gap(6), style.Radius(rRow), style.Align(style.Center), style.NoShrink(true)).
		Label(label).Role(ui.RoleButton)
	selectedBg(row, active)
	row.Children(func() {
		ui.Icon(iconGitLog).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Accent), style.NoShrink(true))
		tabText(ui.Text(label).Style(style.FontSize(fsSmall), style.NoShrink(true)), active)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.log.filter.Path == "" {
			ui.Box().Style(style.Width(4))
			return
		}
		x := ui.Box().Key("close").Style(style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Label(L().LogCloseTab(label))
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if x.Hovered() {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			x.Background(style.Palette.SurfacePressed)
		}
		x.Children(func() { ui.Icon(iconClose).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted)) })
		x.OnClick(func() {
			a.closeLog(v, d)
		})
	})
	// TODO(mygo 1.0): this handler changes v.logCur, v.console, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	row.OnClick(func() {
		if v.remote && v.logCur != nil && v.logCur != d {
			v.logCur.log.cancelTargetLog()
		}
		v.logCur, v.console = d, false
	})
}

// loadLog 读日志：more 为真时接着往后读一页。
func (a *app) loadLog(v *filesView, d *fileDoc, more bool) {
	a.readLog(v, d, more, logPage, false)
}

// reloadLog 引用变了之后从头重读，已经往后翻过的页数一起读回来，列表不缩回第一页。
func (a *app) reloadLog(v *filesView, d *fileDoc) {
	a.readLog(v, d, false, max(logPage, len(d.log.commits)), true)
}

// logCatchUp 这次读取期间引用变过。丢掉这次结果，从头再读并跟随。
func (a *app) logCatchUp(v *filesView, d *fileDoc) bool {
	ld := d.log
	if ld == nil || !ld.again {
		return false
	}
	ld.again = false
	a.reloadLog(v, d)
	return true
}

func (a *app) readLog(v *filesView, d *fileDoc, more bool, limit int, follow bool) {
	if a.remoteHost() {
		a.readTargetLog(v, d, more, limit, follow)
		return
	}
	if a.remoteHost() && !a.targetGitReady() && a.targetFileUnsupported("git.log") {
		return
	}
	ld := d.log
	ld.gen++
	gen := ld.gen
	ld.loading = true
	skip := 0
	if more {
		skip = len(ld.commits)
	}
	f, root := ld.filter, ld.root
	head := ld.head
	ld.readGen = gen
	go func() {
		ctx := context.Background()
		if head && root != "" {
			// 分离的 HEAD 时 git 给 "HEAD"，就选分支树里的 HEAD 一行
			if name, err := gitx.CurrentBranch(ctx, root); err == nil && name != "HEAD" {
				f.Branches = []string{"refs/heads/" + name}
			} else if err == nil {
				f.Branches = []string{"HEAD"}
			}
		}
		var list []gitx.CommitInfo
		var err error
		if root != "" {
			list, err = gitx.Log(ctx, root, f, skip, limit)
		}
		a.update(func() {
			if ld.gen != gen {
				return
			}
			ld.loading = false
			if a.logCatchUp(v, d) {
				return
			}
			if head {
				ld.filter.Branches = f.Branches
				ld.head = false
			}
			// 出错时筛选栏和分支树照样画，错误写在列表里，改了筛选再读；不是 git 仓库才整页报错
			if root == "" {
				d.kind, ld.notRepo = docError, true
				return
			}
			ld.err = ""
			if err != nil {
				ld.err, ld.commits, ld.graph, ld.more = errtext.Text(err), nil, nil, false
				d.kind = docLog
				return
			}
			prevTip := ""
			if !more && len(ld.commits) > 0 {
				prevTip = ld.commits[0].Hash
			}
			if more {
				ld.commits = append(ld.commits, list...)
			} else {
				ld.commits = list
			}
			ld.more = len(list) == limit
			// 按作者、文字筛出来的提交父提交多半不在结果里，画出来每个都是一条新线；这时只画点
			ld.graph = nil
			// 文件历史另有界面（filehistory.go），不画提交图
			if f.Author == "" && strings.TrimSpace(f.Text) == "" && f.Path == "" {
				ld.graph = buildGraph(ld.commits)
			}
			// 往下读是为了找箭头要跳的提交时接着找；从头重读（换了筛选、刷新）就作罢
			if ld.jump != "" && more {
				a.jumpToCommit(v, d, ld.jump)
			} else {
				ld.jump = ""
			}
			if follow {
				a.followLogTip(v, d, prevTip)
			}
			d.kind = docLog
		})
	}()
}

// followLogTip 在引用重读之后，把正看着的最新一次提交对齐到新的最新一次。
// 更早的提交保持不动；换筛选重读不走这里。
func (a *app) followLogTip(v *filesView, d *fileDoc, prev string) {
	ld := d.log
	if ld == nil || prev == "" || len(ld.commits) == 0 || ld.commits[0].Hash == prev {
		return
	}
	next := ld.commits[0]
	if ld.hist != nil && ld.hist.sel == prev {
		a.selectHistory(v, d, next)
	}
	if ld.commit != nil && ld.commit.info.Hash == prev {
		a.selectCommit(ld.root, &ld.commit, next)
	}
	if w := a.workspace(v.wsID); w != nil {
		a.followDiffTip(w, v, d, prev, next)
	}
}

// followDiffTip 把开着的、正显示这次旧顶端提交的 diff 标签改到新提交里的同一个文件。
// 新提交没改这个文件就留着原来的 diff。只复查发起这次跟随的那份日志：
// 同仓库另一份日志的顶端可以不同，拿它来再跟会两边来回启动 git。
func (a *app) followDiffTip(w *workspace, v *filesView, d *fileDoc, prev string, info gitx.CommitInfo) {
	if d == nil || d.log == nil {
		return
	}
	root := d.log.root
	var doc *fileDoc
	for _, item := range v.docs {
		if item.diff != nil && item.diff.root == root && item.diff.newRev == prev && item.diff.rel != "" {
			doc = item
			break
		}
	}
	if doc == nil {
		return
	}
	if a.remoteHost() {
		a.followTargetDiffTip(v, d, doc, info, prev)
		return
	}
	rel := doc.diff.rel
	go func() {
		files, err := gitx.CommitFiles(context.Background(), root, info.Hash)
		a.update(func() {
			if !diffStillOpen(v, doc, prev, rel) || err != nil || d.log == nil {
				return
			}
			if slices.Contains(v.logs, d) && len(d.log.commits) > 0 && d.log.commits[0].Hash != info.Hash {
				a.followLogTip(v, d, prev)
				return
			}
			specs := commitSpecs(root, info, files)
			for _, s := range specs {
				if s.rel == rel {
					a.reopenDiff(w, v, s, specs, true)
					return
				}
			}
		})
	}()
}

// --- 日志界面

// pane 是能拖分栏线调宽的一栏：默认宽度和上下限。
type pane struct{ def, lo, hi float32 }

var (
	logRefsPane   = pane{220, 160, 480}
	logDetailPane = pane{340, 260, 640}
)

func paneWidth(w float32, p pane) float32 {
	if w == 0 {
		w = p.def
	}
	return min(max(w, p.lo), p.hi)
}

// paneDivider 是两栏之间的分栏线，左右拖调宽 width 那一栏，松手才写 ui.json。
// dir 是那一栏在线的哪边：1 是左边（往右拖变宽），-1 是右边。
func (a *app) paneDivider(key string, width *float32, p pane, dir float32) {
	vline().Children(func() {
		grip := ui.Box().Key(key).Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(-3), style.Width(7), style.Cursor(style.CursorResizeEW))
		// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
		if dx, _, held := grip.Dragged(); held {
			*width = min(max(paneWidth(*width, p)+dir*dx, p.lo), p.hi)
			a.resizingSplit = key
		} else if a.resizingSplit == key {
			a.resizingSplit = ""
			a.saveState()
		}
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if grip.Hovered() || a.resizingSplit == key {
			accent := style.Palette.Accent
			grip.Draw(func(pt *ui.Painter, r ui.Rect) {
				pt.Fill(ui.Rect{X: r.X + r.W/2 - 1, Y: r.Y, W: 2, H: r.H}, accent, 0)
			})
		}
	})
}

// logView 是日志标签页：左边分支树，右边筛选栏、提交列表和选中提交的详情。
func (a *app) logView(w *workspace, v *filesView, d *fileDoc) {
	c := ui.Current()
	if d.log.filter.Path != "" {
		a.fileHistoryView(w, v, d)
		return
	}
	p := colors(c.Theme())
	ui.Row().Style(style.Grow(1), style.Align(style.Stretch)).Children(func() {
		// TODO(mygo 1.0): .Width(paneWidth(a.state.LogRefsWidth, logRefsPane)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Background(p.band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Style(style.Width(paneWidth(a.state.LogRefsWidth, logRefsPane)), style.NoShrink(true), style.Background(p.band)).Children(func() { a.logRefs(v, d) })
		a.paneDivider("log-refs-grip", &a.state.LogRefsWidth, logRefsPane, 1)
		ui.Column().Style(style.Grow(1), style.Shrink(1)).Children(func() {
			a.logFilterBar(v, d)
			hline()
			a.logList(w, v, d)
		})
	})
}

// logList 是提交列表和右边选中提交的详情。
func (a *app) logList(w *workspace, v *filesView, d *fileDoc) {
	ld := d.log
	ui.Row().Style(style.Grow(1), style.Align(style.Stretch)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1)).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ld.err != "" && len(ld.commits) > 0 {
				ui.Text(ld.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.Padding(6, 16))
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if len(ld.commits) == 0 {
				msg, col := L().LogNoMatch(), style.Palette.TextMuted
				switch {
				case ld.loading:
					msg = L().CommonLoading()
				case ld.err != "":
					msg, col = ld.err, style.Palette.Danger
				}
				ui.Column().Style(style.Padding(12, 16), style.Gap(8)).Children(func() {
					ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(col), style.LineHeight(1.4))
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if !ld.loading && ld.filtered() && pressable(textButton(L().LogClearFilter())).Clicked() {
						a.clearLogFilter(v, d)
					}
				})
				return
			}
			commits := ld.commits
			n := len(commits)
			if ld.more {
				n++
			}
			ld.list.Key = func(i int) any {
				if i == len(commits) {
					return "more"
				}
				return commits[i].Hash
			}
			// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
			ui.List(&ld.list, n, func(i int) {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if i == len(commits) {
					// TODO(mygo 1.0): .Height(logRowH()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					more := ui.Row().Key("more").Style(style.Height(logRowH()), style.Padding(0, 16), style.Align(style.Center)).Role(ui.RoleButton)
					more.Children(func() {
						ui.Text(L().LogLoadEarlier()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent))
					})
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if more.Clicked() && !ld.loading {
						a.loadLog(v, d, true)
					}
					return
				}
				a.logRow(w, v, d, commits[i], i)
			}).Style(style.Grow(1))
			if ld.focusList && ld.list.Focus() {
				ld.focusList = false
			}
			// 焦点在列表里（点过一行）时 ↑↓ 换选中的提交，→ 到右边它改的文件，← 回左边的分支树，照 WebStorm 的日志
			a.commitListKeys(ld.root, &ld.list, commits, &ld.commit)
			if ld.list.Shortcut(0, ui.KeyLeft) {
				ld.refList.Focus()
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ld.commit != nil {
			a.paneDivider("log-detail-grip", &a.state.LogDetailWidth, logDetailPane, -1)
			// TODO(mygo 1.0): .Width(paneWidth(a.state.LogDetailWidth, logDetailPane)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(style.Width(paneWidth(a.state.LogDetailWidth, logDetailPane)), style.NoShrink(true)).Children(func() {
				a.commitDetail(w, v, ld.commit, true, func() { ld.list.Focus() })
			})
		}
	})
}

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
// commitListKeys 是提交列表的方向键：↑↓ 换选中的提交，→ 让右边的文件列表拿焦点。
func (a *app) commitListKeys(root string, list *ui.ListState, commits []gitx.CommitInfo, holder **commitView) {
	cv := *holder
	step := 0
	switch {
	case list.Shortcut(0, ui.KeyDown):
		step = 1
	case list.Shortcut(0, ui.KeyUp):
		step = -1
	case cv != nil && list.Shortcut(0, ui.KeyRight):
		cv.focus = true
	}
	if step == 0 {
		return
	}
	i := -1
	if cv != nil {
		i = slices.IndexFunc(commits, func(ci gitx.CommitInfo) bool { return ci.Hash == cv.info.Hash })
	}
	if j := i + step; j >= 0 && j < len(commits) {
		a.selectCommit(root, holder, commits[j])
		list.ScrollIntoView(j)
	}
}

// logFilterBar 是日志上方的筛选：文字或哈希、分支、作者；文件历史时显示路径。
func (a *app) logFilterBar(v *filesView, d *fileDoc) {
	c := ui.Current()
	t := c.Theme()
	ld := d.log
	ui.Row().Style(style.Height(sz(40)), style.NoShrink(true), style.Padding(0, 12, 0, 12), style.Gap(8), style.Align(style.Center)).Children(func() {
		text := fieldInputSized(&ld.text, L().LogMessageHash(), 220, 120).Label(L().LogMessageFilter())
		// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
		// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
		if text.Changed() || text.Submitted() {
			a.applyLogFilter(v, d)
		}
		// TODO(mygo 1.0): fieldInputSized no longer takes a context: give the key to the element it makes with .Key
		author := fieldInputSized(&ld.author, L().LogAuthor(), 120, 80).Label(L().LogAuthorFilter())
		// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
		// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
		if author.Changed() || author.Submitted() {
			a.applyLogFilter(v, d)
		}
		branch := L().LogAllBranches()
		switch n := len(ld.filter.Branches); {
		case n == 1:
			branch = refShort(ld.filter.Branches[0])
		case n > 1:
			branch = L().LogBranchCount(n)
		}
		// 分支芯片不缩：窄的时候让两个输入框让出宽度
		filter := ui.Row().Key("branch-filter").Style(style.Height(sz(26)), style.NoShrink(true), style.Padding(0, 8), style.Gap(4), style.Radius(rRow), style.Align(style.Center), style.Background(style.Palette.Surface)).
			Role(ui.RoleButton).Label(L().LogBranchFilter()).Children(func() {
			ui.Icon(iconBranch).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			ui.Text(branch).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.MaxWidth(160))
			ui.Icon(iconDown).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		})
		menuButton(filter, func(m *popMenu) {
			if m.Item(L().LogAllBranches()).Checked(len(ld.filter.Branches) == 0).Chosen() {
				ld.filter.Branches, ld.head = nil, false
				a.loadLog(v, d, false)
			}
			g := v.repoOrGone(ld.root)
			if g.branches.list == nil {
				a.loadBranches(g)
			}
			m.Separator()
			for _, b := range g.branches.list {
				if m.Item(b.Name).Checked(slices.Contains(ld.filter.Branches, branchRef(b))).Chosen() {
					ld.filter.Branches, ld.head = []string{branchRef(b)}, false
					a.loadLog(v, d, false)
				}
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if v.multiRepo() {
			g := v.repoOrGone(ld.root)
			ui.Row().Key("log-repo").Style(style.Gap(4), style.Align(style.Center), style.Shrink(1)).Tooltip(v.shownPath(ld.root)).Children(func() {
				ui.Icon(iconFolder).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				ui.Text(v.repoName(g)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.MaxWidth(160), style.Shrink(1))
			})
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ld.filter.Path != "" {
			// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Style(style.Height(sz(26)), style.Padding(0, 8), style.Gap(4), style.Radius(rRow), style.Align(style.Center), style.Background(colors(t).tint)).Children(func() {
				fileGlyph(ld.filter.Path, fsSmall)
				ui.Text(ld.filter.Path).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.MaxWidth(240))
			})
		}
		ui.Spacer()
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ld.loading {
			ui.Text(L().LogReading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		}
		pressable(iconButtonSized(iconRefresh, L().LogRefresh(), compactBox(), smallIcon())).OnClick(func() {
			a.loadLog(v, d, false)
		})
	})
}

// filtered 报告日志有没有按文字、作者或分支筛选（文件历史的路径不算）。
func (ld *logDoc) filtered() bool {
	return len(ld.filter.Branches) > 0 || ld.filter.Author != "" || strings.TrimSpace(ld.filter.Text) != ""
}

// clearLogFilter 清掉文字、作者和分支的筛选，读全部分支。
func (a *app) clearLogFilter(v *filesView, d *fileDoc) {
	ld := d.log
	ld.text, ld.author = "", ""
	ld.filter.Text, ld.filter.Author, ld.filter.Branches, ld.head = "", "", nil, false
	a.loadLog(v, d, false)
}

// applyLogFilter 在输入停顿 300ms 后按新的文字和作者重读。
func (a *app) applyLogFilter(v *filesView, d *fileDoc) {
	ld := d.log
	// gen 加一让在途的读作废；防抖用自己的计数：停顿期间有 git 操作结束（reloadLog 也加 gen）时筛选照样生效
	ld.gen++
	if v.remote {
		ld.filterPending = true
		ld.read.stop()
		ld.loading = false
	}
	ld.filterGen++
	gen := ld.filterGen
	request := a.request()
	time.AfterFunc(300*time.Millisecond, func() {
		a.update(func() {
			if ld.filterGen != gen || v.remote && (!a.targetGitCurrent(request, v) || !slices.Contains(v.logs, d)) {
				return
			}
			ld.filterPending = false
			ld.filter.Text, ld.filter.Author = ld.text, ld.author
			a.loadLog(v, d, false)
		})
	})
}

// logRow 是日志的一行：提交图、标题、分支和标签、作者、时间；右键是提交的操作。
func (a *app) logRow(w *workspace, v *filesView, d *fileDoc, ci gitx.CommitInfo, i int) {
	c := ui.Current()
	t := c.Theme()
	ld := d.log
	// TODO(mygo 1.0): .Height(logRowH()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	row := ui.Row().Key(ci.Hash).Style(style.Height(logRowH()), style.Padding(0, 16, 0, 16), style.Gap(8), style.Align(style.Center)).Role(ui.RoleButton).Label(ci.Subject)
	bg := style.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case ld.commit != nil && ld.commit.info.Hash == ci.Hash:
		bg = colors(t).tint
	case row.Hovered():
		bg = colors(t).wash
	}
	// 底色和左边分支列表的行一样内缩、圆角、上下留缝；行本身不缩，提交图的线才连得上
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	bg = row.AnimateColor("bg", bg, hover)
	row.Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(ui.Rect{X: r.X + 6, Y: r.Y + 1, W: r.W - 12, H: r.H - 2}, bg, rRow)
	})
	row.Children(func() {
		a.graphCell(v, d, i)
		// 标题和引用让位，作者、时间固定宽度、各行对齐，不被挤掉
		// 窗口太窄时标题至少留 56（12 小时制的时间列宽出 PM、「下午」，标题先让）；短标题不撑满，后面的分支标签紧挨着它
		// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
		sw, _ := c.MeasureText(0, ui.Span{Text: ci.Subject, Style: style.FontSize(fsBody)})
		// TODO(mygo 1.0): .MinWidth(min(56, sw)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.MinWidth(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		title := ui.Text(ci.Subject).Style(style.FontSize(fsBody), style.SingleLine(true), style.MaxWidth(460), style.Shrink(1), style.MinWidth(min(56, sw)))
		// 合并提交照 WebStorm 用次要色：一眼分出真正改代码的提交
		if len(ci.Parents) > 1 {
			// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
			title.TextColor(style.Palette.TextMuted)
		}
		refChips(ci.Refs)
		ui.Text(ci.Author).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Width(authorW), style.NoShrink(true))
		ui.Text(commitTime(L(), ci.Time)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.Width(commitTimeW()), style.NoShrink(true), style.TextAlign(style.End)).Tooltip(commitStamp(L(), ci.Time))
	})
	row.OnClick(func() {
		a.selectCommit(ld.root, &ld.commit, ci)
		// 行是按钮、不拿焦点；焦点给列表，↑↓ 才能接着换
		ld.list.Focus()
	})
	contextMenu(row, func(m *popMenu) { a.commitMenu(m, w, v, d, ci) })
}

// authorW 是日志和比较里作者一列的宽度。
const authorW = 64

// refChipsMax 是一行最多列几个分支和标签，其余写成 +N（选中后详情里有全部）。
const refChipsMax = 2

// refChips 画提交上的分支和标签：当前分支是强调色淡底。它占标题后面剩下的地方（代替 Spacer），
// 标题不为它让位；按上一帧分到的宽度只列整个放得下的，其余写成 +N，不切掉半个、也不缩成"…"。
func refChips(refs string) {
	c := ui.Current()
	t := c.Theme()
	names := refNames(refs)
	box := ui.Row().Key("refs").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(6), style.Align(style.Center), style.Overflow(style.Clip))
	if len(names) == 0 {
		return
	}
	shown := refsFit(names, box.Bounds().W)
	box.Children(func() {
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, ref := range names[:shown] {
			bg, fg := style.Palette.Surface, style.Palette.TextMuted
			if ref.head {
				bg, fg = colors(t).tint, style.Palette.Accent
			}
			ui.Text(ref.name).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(fg), style.Padding(2, refPadX), style.Radius(rSmall), style.Background(bg), style.SingleLine(true), style.NoShrink(true), style.MaxWidth(refChipMaxW))
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if shown < len(names) {
			ui.Textf("+%d", len(names)-shown).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true)).Tooltip(refs)
		}
	})
}

const (
	refPadX     = 6
	refChipMaxW = 160
)

// refsFit 是 room 宽里能整个列出几个标签（最多 refChipsMax 个），列不全时还要给 +N 留地方；
// room 为 0 是第一帧还没排过，照最多的列，放不下的被裁掉。
func refsFit(names []refName, room float32) int {
	c := ui.Current()
	most := min(len(names), refChipsMax)
	if room <= 0 {
		return most
	}
	plus := func(k int) float32 {
		if k == len(names) {
			return 0
		}
		// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
		w, _ := c.MeasureText(0, ui.Span{Text: fmt.Sprintf("+%d", len(names)-k), Style: style.FontSize(fsSmall)})
		return w + 6
	}
	used := float32(0)
	for k := 0; k < most; k++ {
		w, _ := c.MeasureText(0, ui.Span{Text: names[k].name, Style: style.Of(style.Font(monoFont), style.FontSize(fsSmall))})
		used += min(w+2*refPadX, refChipMaxW)
		if k > 0 {
			used += 6
		}
		if used+plus(k+1) > room {
			return k
		}
	}
	return most
}

type refName struct {
	name string
	head bool // 当前检出的分支
}

// refNames 拆开 %D："HEAD -> main, origin/main, tag: v1"。
func refNames(d string) []refName {
	var out []refName
	for _, part := range strings.Split(d, ", ") {
		part = strings.TrimSpace(part)
		switch {
		case part == "":
		case strings.HasPrefix(part, "HEAD -> "):
			out = append(out, refName{name: strings.TrimPrefix(part, "HEAD -> "), head: true})
		case part == "HEAD":
		case strings.HasPrefix(part, "tag: "):
			out = append(out, refName{name: strings.TrimPrefix(part, "tag: ")})
		default:
			out = append(out, refName{name: part})
		}
	}
	return out
}

// commitMenu 是日志里一个提交的操作；改写历史的几项只对当前分支上的提交有效（gitx 会检查）。
func (a *app) commitMenu(m *popMenu, w *workspace, v *filesView, d *fileDoc, ci gitx.CommitInfo) {
	c := ui.Current()
	lm := L()
	if m.Item(lm.LogCopyHash()).Chosen() {
		c.WriteClipboard(ci.Hash)
	}
	if !a.branchControls() && a.remoteHost() {
		return
	}
	m.Separator()
	if a.branchControls() && m.Item(lm.LogCheckoutCommit()).Chosen() {
		a.checkoutCommit(lm, w, v, v.repoOrGone(d.log.root), ci.Hash)
	}
	if a.branchControls() && m.Item(lm.LogNewBranch()).Chosen() {
		a.askNewBranch(lm, w, v, ci.Hash)
	}
	m.Separator()
	if a.pathsControls() && m.Item(lm.GitCherryPick()).Icon(iconCherryPick).Chosen() {
		a.integrateCommits(lm, w, v, v.repoOrGone(d.log.root), rpc.GitIntegrateCherryPick, []string{ci.Hash})
	}
	revertItem := func() {
		if a.pathsControls() && m.Item(lm.LogRevertCommit()).Chosen() {
			a.integrateCommits(lm, w, v, v.repoOrGone(d.log.root), rpc.GitIntegrateRevert, []string{ci.Hash})
		}
	}

	if !a.pathsControls() {
		return
	}
	g := v.repoOrGone(d.log.root)
	m.Submenu(lm.LogResetHere(), func(sm *popMenu) {
		if sm.Item(lm.LogSoftReset()).Chosen() {
			a.historyAction(lm, w, v, g, ci, rpc.GitHistoryReset, "soft")
		}
		if sm.Item(lm.LogMixedReset()).Chosen() {
			a.historyAction(lm, w, v, g, ci, rpc.GitHistoryReset, "mixed")
		}
		if sm.Item(lm.LogHardResetEllipsis()).Chosen() {
			a.historyAction(lm, w, v, g, ci, rpc.GitHistoryReset, "hard")
		}
	})
	revertItem()
	m.Separator()
	if m.Item(lm.LogRewordEllipsis()).Chosen() {
		a.historyAction(lm, w, v, g, ci, rpc.GitHistoryReword, "")
	}
	if len(ci.Parents) == 1 && m.Item(lm.LogSquashEllipsis()).Chosen() {
		a.historyAction(lm, w, v, g, ci, rpc.GitHistorySquash, "")
	}
	if m.Item(lm.LogDropEllipsis()).Chosen() {
		a.historyAction(lm, w, v, g, ci, rpc.GitHistoryDrop, "")
	}

}

// guardPushed 在改写从 oldest 开始的历史之前查它推送过没有：推送过的先说明之后要强制推送，确认了再继续。
func (a *app) guardPushed(m locales.Messages, root, oldest string, then func()) {
	if a.typedFetch() {
		return
	}
	go func() {
		remotes := gitx.RemotesContaining(context.Background(), root, oldest)
		a.update(func() {
			if len(remotes) == 0 {
				then()
				return
			}
			where := remotes[0]
			if len(remotes) > 1 {
				where = m.LogRemotesMore(remotes[0], len(remotes))
			}
			a.confirm(m.LogPushedTitle(), m.LogPushedBody(where), m.LogRewriteAnyway(), func() {
				a.update(then)
			})
		})
	}()
}

// askMessage 读出提交信息（两个提交时拼在一起）填进输入框，让用户改完再执行。
func (a *app) askMessage(m locales.Messages, root, title, hash, second string, do func(string)) {
	if a.typedFetch() {
		return
	}
	go func() {
		ctx := context.Background()
		msg := gitx.FullMessage(ctx, root, hash)
		if second != "" {
			msg += "\n\n" + gitx.FullMessage(ctx, root, second)
		}
		a.update(func() {
			a.prompt(promptReq{title: title, initial: msg, verb: m.LogMessageConfirm(), multiline: true, do: func(s string, _ bool) { do(s) }})
		})
	}()
}

// --- Annotate

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
// blameDoc 是文件标签里开着的 Annotate：每行最后改它的提交，同一个提交的连续几行只在第一行写作者和日期。
// 和 WebStorm 一样在同一个标签里开关，不另开标签。
type blameDoc struct {
	read                  gitRead
	request               appRequest
	repository            *gitState
	loaded, resume, drawn bool
	path                  string
	root                  string // 仓库根目录
	rel                   string
	lines                 []gitx.BlameLine
	loading               bool
	err                   string
	list                  ui.ListState
	epoch                 uint64 // 重读进行中又来一次时，只采用最后一次
	sel                   *commitView
	// 查找栏的命中：每个命中所在的行，按行排；hitQ 是算它们用的搜索词
	hits []int
	hitQ string
}

// blameText 是 Annotate 里一行显示的文字，查找也按它算。
func blameText(l gitx.BlameLine) string { return strings.ReplaceAll(l.Text, "\t", "    ") }

// findHits 按查找栏的词重算命中（行是按需搭的，不能边搭边数），要滚动时把当前命中的行滚进视野。
func (bd *blameDoc) findHits(f *docFind) {
	q := ""
	if w := f.words(); w != nil {
		q = w[0]
	}
	if q != bd.hitQ {
		bd.hitQ, bd.hits = q, nil
		if q != "" {
			for i, l := range bd.lines {
				for range markRanges(blameText(l), []string{q}) {
					bd.hits = append(bd.hits, i)
				}
			}
		}
	}
	f.begin()
	f.total = len(bd.hits)
	f.end()
	if f.scroll && f.n > 0 {
		bd.list.ScrollIntoView(bd.hits[f.cur])
		f.scroll = false
	}
}

// openBlame 在这个文件的标签里打开 Annotate（文件没开着就先打开）。
func (a *app) openBlame(m locales.Messages, w *workspace, v *filesView, abs string) {
	if a.remoteHost() && !a.targetGitReady() && a.targetFileUnsupported("git.blame") {
		return
	}
	g, rel := v.relIn(abs)
	if g == nil {
		a.err = m.LogFileNotRepo()
		return
	}
	a.openFile(w, abs, 0, [2]int{})
	v = a.filesFor(w)
	d := v.cur
	if d == nil || d.path != filepath.Clean(abs) {
		return
	}
	root := g.repo
	d.closeBlame()
	bd := &blameDoc{root: root, rel: rel, path: d.path, loading: true}
	d.blame = bd
	if v.remote {
		a.loadTargetBlame(v, d)
		return
	}
	bd.epoch++
	epoch := bd.epoch
	go func() {
		lines, err := gitx.Blame(context.Background(), root, rel)
		a.update(func() {
			if d.blame != bd || bd.epoch != epoch {
				return
			}
			bd.loading = false
			if err != nil {
				bd.err = errtext.Text(err)
				return
			}
			bd.lines = lines
		})
	}()
}

// reloadBlame 在 HEAD 前进之后重读开着的 Annotate。本地不亮加载态，避免把已经画出的行闪掉。
func (a *app) reloadBlame(v *filesView, d *fileDoc) {
	if d.blame == nil {
		return
	}
	if v.remote {
		a.loadTargetBlame(v, d)
		return
	}
	bd := d.blame
	bd.epoch++
	epoch := bd.epoch
	root, rel := bd.root, bd.rel
	go func() {
		lines, err := gitx.Blame(context.Background(), root, rel)
		a.update(func() {
			if d.blame != bd || bd.epoch != epoch {
				return
			}
			bd.loading = false
			if err != nil {
				bd.err = errtext.Text(err)
				return
			}
			bd.err = ""
			bd.lines = lines
			bd.hits, bd.hitQ = nil, ""
			if bd.sel != nil && !slices.ContainsFunc(lines, func(l gitx.BlameLine) bool { return l.Hash == bd.sel.info.Hash }) {
				bd.sel.read.stop()
				bd.sel = nil
			}
		})
	}()
}

func (a *app) blameView(w *workspace, v *filesView, d *fileDoc, scope ui.Element) {
	c := ui.Current()
	t := c.Theme()
	bd := d.blame
	bd.drawn = true
	if v.remote {
		a.resumeTargetBlame(v, d)
	}
	lines := bd.lines
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if v.remote && bd.err != "" {
		ui.Text(bd.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.Padding(6, 16))
	}
	// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	switch {
	case !v.remote && bd.err != "":
		a.docMessage(v, d, bd.err)
		return
	case bd.loading && (!v.remote || !bd.loaded):
		ui.Text(L().CommonLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(16, 16))
		return
	}
	f := &d.find
	f.shortcuts(a, scope)
	bd.findHits(f)
	ui.Row().Style(style.Grow(1), style.Align(style.Stretch)).Children(func() {
		bd.list.Key = func(i int) any { return i }
		ui.Box().Style(style.Grow(1)).Children(func() {
			// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
			ui.List(&bd.list, len(lines), func(i int) {
				l := lines[i]
				first := i == 0 || lines[i-1].Hash != l.Hash
				uncommitted := strings.Trim(l.Hash, "0") == ""
				row := ui.Row().Key(i).Style(style.Height(sz(22)), style.Gap(8), style.Align(style.Center))
				if !uncommitted && bd.sel != nil && bd.sel.info.Hash == l.Hash {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					row.Background(colors(t).tint)
				}
				row.Children(func() {
					// TODO(mygo 1.0): .Background(colors(t).wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					who := ui.Row().Key("who").Style(style.Width(190), style.Height(sz(22)), style.Padding(0, 8), style.Gap(6), style.Align(style.Center), style.NoShrink(true), style.Background(colors(t).wash))
					who.Children(func() {
						if !first {
							return
						}
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if uncommitted {
							ui.Text(L().LogUncommitted()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent))
							return
						}
						ui.Text(l.Time.Format("2006-01-02")).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
						ui.Text(l.Author).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
					})
					if !uncommitted {
						who.Tooltip(l.Hash[:10] + "  " + l.Author + "\n" + l.Summary)
						who.OnClick(func() {
							a.selectCommit(bd.root, &bd.sel, gitx.CommitInfo{Hash: l.Hash, Author: l.Author, Time: l.Time, Subject: l.Summary})
						})
					}
					ui.Text(fmt.Sprint(i+1)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.Width(sz(36)), style.NoShrink(true), style.TextAlign(style.End))
					// TODO(mygo 1.0): .FontSize(a.editorSize) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .Font(fontStack(a.editorFamily, editorFontFamily)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Font(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					blameLine(bd, f, i).Style(style.FontSize(a.editorSize), style.Font(fontStack(a.editorFamily, editorFontFamily)), style.SingleLine(true), style.Shrink(1))
				})
			}).Style(style.Width(style.Fill), style.Height(style.Fill))
			f.bar(a, scope)
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if bd.sel != nil {
			a.paneDivider("log-detail-grip", &a.state.LogDetailWidth, logDetailPane, -1)
			// TODO(mygo 1.0): .Width(paneWidth(a.state.LogDetailWidth, logDetailPane)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(style.Width(paneWidth(a.state.LogDetailWidth, logDetailPane)), style.NoShrink(true)).Children(func() { a.commitDetail(w, v, bd.sel, false, nil) })
		}
	})
}

// blameLine 是第 i 行的文字，查找的命中铺底色，当前那个深一点。
func blameLine(bd *blameDoc, f *docFind, i int) ui.Element {
	c := ui.Current()
	text := blameText(bd.lines[i])
	marks := markRanges(text, f.words())
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(marks) == 0 {
		return ui.Text(text)
	}
	p := colors(c.Theme())
	spans := markSpans(text, marks, ui.Span{}, p.mark)
	// 这一行第一个命中的编号；markSpans 的结果里命中的段在奇数位置
	if k := f.cur - slices.Index(bd.hits, i); k >= 0 && k < len(marks) {
		spans[2*k+1].Background = p.markOn
	}
	return ui.Spans(spans)
}

// gitFileMenu 是文件在 Git 下的操作：文件历史、Annotate。用在文件树和打开的文件上。
func (a *app) gitFileMenu(lm locales.Messages, m *popMenu, w *workspace, v *filesView, abs string) {
	g, rel := v.relIn(abs)
	if g == nil {
		return
	}
	m.Separator()
	if m.Item(lm.LogFileHistory()).Chosen() {
		a.openLogIn(w, g, "", rel)
	}
	if m.Item(lm.LogAnnotate()).Chosen() {
		a.openBlame(lm, w, v, abs)
	}
}
