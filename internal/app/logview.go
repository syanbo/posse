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
	picked        []string // ⌘、⇧ 多选的多个提交；空时选中的就是 commit
	anchor        string   // ⇧ 点选或 ⇧+↑↓ 区间多选的锚点
	list          *ui.ScrollState
	listEl        ui.Element
	refsOpen      map[string]bool // 左边分支树展开了哪些组："local"、"remote"、"tags"、"remote:<远端>"
	refQuery      string
	refList       *ui.ScrollState
	refListEl     ui.Element
	refCursor     string   // 分支树里键盘停在的行（refItem.key）
	focusList     bool     // 在分支树里按了 Tab：提交列表建出来时拿焦点
	navTrail      []string // 沿提交图 → 跳父提交时记录的来源子提交栈，供 ← 在分叉点原路退回
	scrollPending bool     // jumpToCommit 找到目标行后待列表构建时滚到居中
	scrollTarget  int
	err           string       // 上一次读日志的错误（筛选写错、选中的分支被删了），写在列表里
	notRepo       bool         // 不是 git 仓库：整页报错（d.kind 是 docError）
	hist          *fileHistory // 文件历史（filter.Path 非空）选中的提交和它的 diff
	head          bool         // 下次读日志时先读出当前分支，只看它（打开整个仓库的日志时默认选中当前分支）
	readGen       int          // 最近一次开始读日志时的 gen
}

func (ld *logDoc) ensureList() *ui.ScrollState {
	if ld.list == nil {
		ld.list = ui.NewScrollState()
	}
	return ld.list
}

func (ld *logDoc) ensureRefList() *ui.ScrollState {
	if ld.refList == nil {
		ld.refList = ui.NewScrollState()
	}
	return ld.refList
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
	a.markDirty()
}

// toggleLogPanel 是 ⌘9 和标签栏的日志按钮：开着就隐藏，关着就打开（还没有日志时打开整个仓库的）。
func (a *app) toggleLogPanel(w *workspace) {
	a.closeSnippets()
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
	a.markDirty()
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

// logPanelHost 在主区域浮层容器里持久化驱动 Git 日志面板的 200ms 滑入/滑出动画，
// 动画期间由 LivePose 合成位移，不触发布局重排，也不在普通 markDirty 时打断进度。
func (a *app) logPanelHost(wsID string, body ui.Element, ensureSynced func() uint64) {
	wantOpen := func() bool {
		if a.remoteHost() && !a.targetGitReady() {
			return false
		}
		curW := a.workspace(wsID)
		return curW != nil && a.logPanelOpen() && a.gitBranch(curW) != ""
	}
	logAnim := ui.NewAnimated(boolFloat(wantOpen()), ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut})
	ui.Watch(ensureSynced, func(_, _ uint64) {
		logAnim.Set(boolFloat(wantOpen()))
	})
	ui.Box().Key("log-panel-clip").Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0), style.Overflow(style.Clip)).PassThrough(true).Children(func() {
		ui.Show(func() bool { return logAnim.Get() >= 0.01 }, func() {
			a.reactive(func() {
				a.sigs.gitConsoleSig().Get()
				curW := a.workspace(wsID)
				if curW == nil {
					return
				}
				a.logPanelView(curW, body, logAnim)
			})
		})
	})
}

// logPanel 是从终端那一栏底边滑上来的 Git 日志浮层，照 WebStorm 底部的 Git 工具窗口：盖在终端上面、不改终端尺寸
// （改了里面的程序要按新行数重排），点别处不收，只有隐藏按钮、⌘9 和标签栏的日志按钮开关。
// 顶上一排是日志和文件历史的小标签，拖上边缘调高度。body 是终端那一栏，按它的高度限制浮层高度。
func (a *app) logPanel(w *workspace, body ui.Element) {
	a.logPanelView(w, body, nil)
}

func (a *app) logPanelView(w *workspace, body ui.Element, logAnim *ui.Animated) {
	open := (!a.remoteHost() || a.targetGitReady()) && a.logPanelOpen() && a.gitBranch(w) != ""
	if logAnim == nil && !open {
		return
	}
	v := a.filesFor(w)
	if v.logCur == nil {
		if !open {
			return
		}
		// 仓库还没找完时 openLog 排在 withRepos 后面：已经排了就不再每帧排一个，找完时一次开几十个 git log
		if !v.logOpening {
			a.openLog(w, "", "")
		}
	}
	_, p := curPalette()
	h := a.logPanelHeight(body.Bounds().H)
	heightSig := ui.NewSignal(h)
	panel := elevSheet(ui.Column().Key("log-panel").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(0), style.Height(heightSig.Get), style.Background(p.card), style.Cursor(style.CursorDefault)))
	if logAnim != nil {
		panel.Style(ui.LivePose(func() style.Transform {
			return style.Transform{Y: (1 - logAnim.Get()) * heightSig.Get()}
		}))
		if !open {
			panel.IgnoreInput(true)
		}
	}
	panel.Children(func() {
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
			iconButton(iconMinus, a.withKey(L().LogHide(), "gitLog")).OnClick(func() {
				a.setLogPanel(false)
				a.markDirty()
			})
		})
		d := v.logCur
		if v.remote && a.logPanelOpen() && !v.console && d != nil {
			a.resumeTargetLog(v, d)
		}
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
			mutedText(L().CommonLoading(), style.Padding(16, 16))
		}
		// 拖上边缘调高度，松手才写 ui.json
		vResizeGrip("log-panel-grip", false, &a.resizingLog, func(dy float32) {
			a.state.LogPanelHeight = a.logPanelHeight(body.Bounds().H) - dy
			a.state.LogPanelHeight = a.logPanelHeight(body.Bounds().H)
			heightSig.Set(a.state.LogPanelHeight)
		}, a.saveState).Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(-3), style.Height(6))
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
		styledIcon(iconGitLog, fsBody, style.Palette.Accent)
		tabText(ui.Text(label).Style(style.FontSize(fsSmall), style.NoShrink(true)), active)
		if d.log.filter.Path == "" {
			ui.Box().Style(style.Width(4))
			return
		}
		x := ui.Box().Key("close").Style(
			style.Width(miniBox()),
			style.Height(miniBox()),
			style.Radius(rSmall),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.NoShrink(true),
			style.Background(style.Transparent),
			style.Hover(style.Background(style.Palette.SurfacePressed)),
			hoverColorTransition,
		).Label(L().LogCloseTab(label))
		x.Children(func() { styledIcon(iconClose, fsSmall, style.Palette.TextMuted) })
		x.OnClick(func() {
			a.closeLog(v, d)
			a.markDirty()
		})
	})
	row.OnClick(func() {
		if v.remote && v.logCur != nil && v.logCur != d {
			v.logCur.log.cancelTargetLog()
		}
		v.logCur, v.console = d, false
		a.markDirty()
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
				if ld.commit != nil {
					ld.commit.read.stop()
				}
				ld.err, ld.commits, ld.graph, ld.more = errtext.Text(err), nil, nil, false
				ld.commit, ld.picked, ld.anchor = nil, nil, ""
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
			if ld.commit != nil && len(ld.commit.commits) > 1 {
				a.reconcileMultiSelection(ld.root, ld.commits, &ld.picked, &ld.anchor, &ld.commit)
			}
			if follow {
				a.followLogTip(v, d, prevTip)
			}
			if ld.commit != nil && len(ld.commit.commits) <= 1 && !containsCommit(ld.commits, ld.commit.info.Hash) {
				ld.commit.read.stop()
				ld.commit, ld.picked, ld.anchor = nil, nil, ""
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
	if ld.commit != nil && len(ld.commit.commits) <= 1 && ld.commit.info.Hash == prev {
		ld.picked, ld.anchor = nil, next.Hash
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

// paneWidthSig 为可拖动分栏返回绑定在 app 实例上的列宽信号，避免包级 map 常驻泄漏 *app，
// 且宽度变化时复用既有信号，避免既有订阅者失联。
func (a *app) paneWidthSig(width *float32, p pane) *ui.Signal[float32] {
	cur := paneWidth(*width, p)
	if a.paneWidthSigs == nil {
		a.paneWidthSigs = map[*float32]*ui.Signal[float32]{}
	}
	sig := a.paneWidthSigs[width]
	if sig == nil {
		sig = ui.NewSignal(cur)
		a.paneWidthSigs[width] = sig
	} else if sig.Peek() != cur && ui.InWindow() {
		ui.Current().Post(func() { sig.Set(cur) })
	}
	return sig
}

// paneDivider 是两栏之间的分栏线，左右拖调宽 width 那一栏，松手才写 ui.json。
// dir 是那一栏在线的哪边：1 是左边（往右拖变宽），-1 是右边。
func (a *app) paneDivider(key string, width *float32, p pane, dir float32) {
	sig := a.paneWidthSig(width, p)
	vline().Children(func() {
		resizeGrip(key, func(dx float32) {
			w := min(max(paneWidth(*width, p)+dir*dx, p.lo), p.hi)
			*width = w
			sig.Set(w)
		}, a.saveState)
	})
}

// logView 是日志标签页：左边分支树，右边筛选栏、提交列表和选中提交的详情。
func (a *app) logView(w *workspace, v *filesView, d *fileDoc) {
	if d.log.filter.Path != "" {
		a.fileHistoryView(w, v, d)
		return
	}
	_, p := curPalette()
	refsW := a.paneWidthSig(&a.state.LogRefsWidth, logRefsPane)
	ui.Row().Style(style.Grow(1), style.Align(style.Stretch)).Children(func() {
		ui.Column().Style(style.Width(refsW.Get), style.NoShrink(true), style.Background(p.band)).Children(func() { a.logRefs(v, d) })
		a.paneDivider("log-refs-grip", &a.state.LogRefsWidth, logRefsPane, 1)
		ui.Column().Style(style.Grow(1), style.Shrink(1)).Children(func() {
			a.logFilterBar(v, d)
			hline()
			a.logList(w, v, d)
		})
	})
}

type logListItem struct {
	more   bool
	commit gitx.CommitInfo
}

// logList 是提交列表和右边选中提交的详情。
func (a *app) logList(w *workspace, v *filesView, d *fileDoc) {
	ld := d.log
	ui.Row().Style(style.Grow(1), style.Align(style.Stretch)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1)).Children(func() {
			if ld.err != "" && len(ld.commits) > 0 {
				smallText(ld.err, style.Palette.Danger, style.Padding(6, 16))
			}
			if len(ld.commits) == 0 {
				msg, col := L().LogNoMatch(), style.Palette.TextMuted
				switch {
				case ld.loading:
					msg = L().CommonLoading()
				case ld.err != "":
					msg, col = ld.err, style.Palette.Danger
				}
				ui.Column().Style(style.Padding(12, 16), style.Gap(8)).Children(func() {
					smallText(msg, col, style.LineHeight(1.4))
					if !ld.loading && ld.filtered() {
						pressable(textButton(L().LogClearFilter())).OnClick(func() {
							a.clearLogFilter(v, d)
							a.markDirty()
						})
					}
				})
				return
			}
			commits := ld.commits
			items := make([]logListItem, 0, len(commits)+1)
			for _, ci := range commits {
				items = append(items, logListItem{commit: ci})
			}
			if ld.more {
				items = append(items, logListItem{more: true})
			}
			list := ui.List(items, func(it logListItem) string {
				if it.more {
					return "more"
				}
				return it.commit.Hash
			}, func(it logListItem, r ui.ListRow) {
				if it.more {
					more := ui.Row().Key("more").Style(style.Height(logRowH()), style.Padding(0, 16), style.Gap(6), style.Align(style.Center)).Role(ui.RoleButton).Label(L().LogLoadEarlier())
					more.Children(func() {
						if ld.loading {
							hexSpinner(fsSmall, style.Palette.Accent, L().CommonLoading())
							smallText(L().CommonLoading(), style.Palette.TextMuted)
						} else {
							smallText(L().LogLoadEarlier(), style.Palette.Accent)
						}
					})
					more.OnClick(func() {
						if !ld.loading {
							a.loadLog(v, d, true)
							a.markDirty()
						}
					})
					return
				}
				a.logRow(w, v, d, it.commit, r.Index())
			}).RowHeight(logRowH()).NearEnd(12).EndReached(func(int) {
				if ld.more && !ld.loading {
					a.loadLog(v, d, true)
					a.markDirty()
				}
			}).Style(style.Grow(1))
			list.Focusable()
			list.TrackScroll(ld.ensureList())
			ld.listEl = list.Element
			if ld.scrollPending {
				list.ScrollTo(ld.scrollTarget, style.Center)
				ld.scrollPending = false
			}
			if ld.focusList {
				list.Focus()
				ld.focusList = false
			}
			// 焦点在列表里（点过一行）时 ↑↓ 单选换提交，⇧+↑↓ 扩展/收缩多选，→/← 沿父子提交跳转，Tab/⇧Tab 在三栏间切焦点
			a.commitListKeys(ld.root, list.Element, func(j int) { list.ScrollTo(j, 0) }, commits, &ld.commit, &ld.picked, &ld.anchor, &ld.navTrail, func(parentHash string) bool {
				if !ld.more {
					return false
				}
				a.jumpToCommit(v, d, parentHash)
				return true
			})
			list.OnShortcut(ui.Shift, ui.KeyTab, func() {
				ld.refListEl.Focus()
				a.markDirty()
			})
		})
		if ld.commit != nil {
			detailW := a.paneWidthSig(&a.state.LogDetailWidth, logDetailPane)
			a.paneDivider("log-detail-grip", &a.state.LogDetailWidth, logDetailPane, -1)
			ui.Column().Style(style.Width(detailW.Get), style.NoShrink(true)).Children(func() {
				a.commitDetail(w, v, ld.commit, true, func() { ld.listEl.Focus() })
			})
		}
	})
}

// selected 返回日志里当前选中的提交哈希列表：多选时为 picked，否则为单选的 commit。
func (ld *logDoc) selected() []string {
	if len(ld.picked) > 0 {
		return ld.picked
	}
	if ld.commit != nil {
		return []string{ld.commit.info.Hash}
	}
	return nil
}

// clickLogCommit 按 WebStorm Git 日志交互处理提交点选：单击单选，⌘ 加减选，⇧ 区间多选。
func (a *app) clickLogCommit(ld *logDoc, ci gitx.CommitInfo, mods ui.Modifiers) {
	ld.navTrail = nil
	curFocus := ""
	if ld.commit != nil {
		curFocus = ld.commit.info.Hash
	}
	picked, anchor, ordered, focus := applyCommitSelection(ld.commits, ld.commits, ld.selected(), curFocus, ld.anchor, ci, mods)
	ld.picked, ld.anchor = picked, anchor
	switch len(ordered) {
	case 0:
		if ld.commit != nil {
			ld.commit.read.stop()
			ld.commit = nil
		}
	case 1:
		a.selectCommit(ld.root, &ld.commit, ordered[0])
	default:
		a.selectCommits(ld.root, &ld.commit, ordered, focus)
	}
}

// pushNavTrail 记录沿 → 跳去父提交前的来源子提交，供 ← 在分支分叉点原路退回。
func pushNavTrail(trail *[]string, hash string) {
	if trail == nil || hash == "" {
		return
	}
	if n := len(*trail); n > 0 && (*trail)[n-1] == hash {
		return
	}
	*trail = append(*trail, hash)
	if len(*trail) > 128 {
		*trail = (*trail)[len(*trail)-128:]
	}
}

// commitParentTarget 沿提交血缘找当前提交在列表中可见的第一个父提交下标（照 WebStorm Vcs.Log.GoToParent）。
func commitParentTarget(commits []gitx.CommitInfo, cur int) int {
	if cur < 0 || cur >= len(commits) {
		return -1
	}
	for _, p := range commits[cur].Parents {
		if j := slices.IndexFunc(commits, func(x gitx.CommitInfo) bool { return x.Hash == p }); j >= 0 {
			return j
		}
	}
	return -1
}

// commitChildTarget 沿提交血缘找当前提交的子提交下标（照 WebStorm Vcs.Log.GoToChild）：
// 优先退回 trail 栈顶记录的来源子提交，否则在列表中找最近的主线子提交（再回退到任意合并子提交）。
func commitChildTarget(commits []gitx.CommitInfo, cur int, trail *[]string) int {
	if cur < 0 || cur >= len(commits) {
		return -1
	}
	h := commits[cur].Hash
	if trail != nil && len(*trail) > 0 {
		prev := (*trail)[len(*trail)-1]
		if j := slices.IndexFunc(commits, func(x gitx.CommitInfo) bool { return x.Hash == prev }); j >= 0 && slices.Contains(commits[j].Parents, h) {
			*trail = (*trail)[:len(*trail)-1]
			return j
		}
		*trail = nil
	}
	fallback := -1
	for j := cur - 1; j >= 0; j-- {
		ps := commits[j].Parents
		if len(ps) > 0 && ps[0] == h {
			return j
		}
		if fallback < 0 && slices.Contains(ps, h) {
			fallback = j
		}
	}
	if fallback >= 0 {
		return fallback
	}
	for j := cur + 1; j < len(commits); j++ {
		if slices.Contains(commits[j].Parents, h) {
			return j
		}
	}
	return -1
}

// commitListKeys 是提交列表的方向键：↑↓ 单选换提交，⇧+↑↓ 扩展/收缩区间多选，
// →/← 沿父子提交血缘跳转（照 WebStorm），Tab 显式切焦点到右边文件树（方向键不跨栏）。
func (a *app) commitListKeys(root string, list ui.Element, scrollTo func(int), commits []gitx.CommitInfo, holder **commitView, picked *[]string, anchor *string, trail *[]string, onMissingParent func(string) bool) {
	curIdx := func() int {
		cv := *holder
		if cv == nil {
			return -1
		}
		return slices.IndexFunc(commits, func(ci gitx.CommitInfo) bool { return ci.Hash == cv.info.Hash })
	}
	selectSingle := func(j int) {
		if picked != nil {
			*picked = nil
		}
		if anchor != nil {
			*anchor = commits[j].Hash
		}
		a.selectCommit(root, holder, commits[j])
		if scrollTo != nil {
			scrollTo(j)
		}
		a.markDirty()
	}
	step := func(delta int, mods ui.Modifiers) {
		cv := *holder
		i := curIdx()
		if j := i + delta; j >= 0 && j < len(commits) {
			if trail != nil {
				*trail = nil
			}
			if mods&ui.Shift != 0 && picked != nil && anchor != nil {
				curSel := *picked
				curFocus := ""
				if cv != nil {
					curFocus = cv.info.Hash
					if len(curSel) == 0 {
						curSel = []string{cv.info.Hash}
					}
				}
				nextPicked, nextAnchor, ordered, focus := applyCommitSelection(commits, commits, curSel, curFocus, *anchor, commits[j], ui.Shift)
				*picked, *anchor = nextPicked, nextAnchor
				switch len(ordered) {
				case 0:
					if cv != nil {
						cv.read.stop()
						*holder = nil
					}
				case 1:
					a.selectCommit(root, holder, ordered[0])
				default:
					a.selectCommits(root, holder, ordered, focus)
				}
				if scrollTo != nil {
					scrollTo(j)
				}
				a.markDirty()
			} else {
				selectSingle(j)
			}
		}
	}
	list.OnShortcut(0, ui.KeyDown, func() { step(1, 0) })
	list.OnShortcut(0, ui.KeyUp, func() { step(-1, 0) })
	list.OnShortcut(ui.Shift, ui.KeyDown, func() { step(1, ui.Shift) })
	list.OnShortcut(ui.Shift, ui.KeyUp, func() { step(-1, ui.Shift) })
	list.OnShortcut(0, ui.KeyRight, func() {
		cur := curIdx()
		if cur < 0 {
			return
		}
		if j := commitParentTarget(commits, cur); j >= 0 {
			pushNavTrail(trail, commits[cur].Hash)
			selectSingle(j)
			return
		}
		if onMissingParent != nil && len(commits[cur].Parents) > 0 && onMissingParent(commits[cur].Parents[0]) {
			pushNavTrail(trail, commits[cur].Hash)
			a.markDirty()
		}
	})
	list.OnShortcut(0, ui.KeyLeft, func() {
		cur := curIdx()
		if cur < 0 {
			return
		}
		if j := commitChildTarget(commits, cur, trail); j >= 0 {
			selectSingle(j)
		}
	})
	list.OnKey(func(k ui.KeyEvent) bool {
		if k.Mods != 0 || k.Key != ui.KeyTab {
			return false
		}
		if cv := *holder; cv != nil && cv.err == "" && len(cv.files) > 0 {
			cv.focus = true
			a.markDirty()
			return true
		}
		return false
	})
}

// logFilterBar 是日志上方的筛选：文字或哈希、分支、作者；文件历史时显示路径。
func (a *app) logFilterBar(v *filesView, d *fileDoc) {
	_, p := curPalette()
	ld := d.log
	ui.Row().Style(style.Height(sz(40)), style.NoShrink(true), style.Padding(0, 12, 0, 12), style.Gap(8), style.Align(style.Center)).Children(func() {
		text := fieldInputSized(&ld.text, L().LogMessageHash(), 220, 120)
		text.Element.Key("log-text-filter").Label(L().LogMessageFilter())
		text.OnChange(func() { a.applyLogFilter(v, d) }).OnSubmit(func() { a.applyLogFilter(v, d) })
		author := fieldInputSized(&ld.author, L().LogAuthor(), 120, 80)
		author.Element.Key("log-author-filter").Label(L().LogAuthorFilter())
		author.OnChange(func() { a.applyLogFilter(v, d) }).OnSubmit(func() { a.applyLogFilter(v, d) })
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
			styledIcon(iconBranch, fsSmall, style.Palette.TextMuted)
			ui.Text(branch).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.MaxWidth(160))
			styledIcon(iconDown, fsSmall, style.Palette.TextMuted)
		})
		menuButton(filter, func(m *popMenu) {
			if m.Item(L().LogAllBranches()).Checked(len(ld.filter.Branches) == 0).Chosen() {
				ld.filter.Branches, ld.head = nil, false
				a.loadLog(v, d, false)
				a.markDirty()
			}
			g := v.repoOrGone(ld.root)
			if g.branches.list == nil {
				a.loadBranches(g)
			}
			m.Separator()
			for _, b := range g.branches.list {
				ref := branchRef(b)
				checked := slices.Contains(ld.filter.Branches, ref)
				if a.branchHidden(g, b) && !checked {
					continue
				}
				if m.Item(b.Name).Checked(checked).Chosen() {
					ld.filter.Branches, ld.head = []string{ref}, false
					a.loadLog(v, d, false)
					a.markDirty()
				}
			}
		})
		if v.multiRepo() {
			g := v.repoOrGone(ld.root)
			ui.Row().Key("log-repo").Style(style.Gap(4), style.Align(style.Center), style.Shrink(1)).Tooltip(v.shownPath(ld.root)).Children(func() {
				styledIcon(iconFolder, fsSmall, style.Palette.TextMuted)
				mutedText(v.repoName(g), style.Font(monoFont), style.SingleLine(true), style.MaxWidth(160), style.Shrink(1))
			})
		}
		if ld.filter.Path != "" {
			ui.Row().Style(style.Height(sz(26)), style.Padding(0, 8), style.Gap(4), style.Radius(rRow), style.Align(style.Center), style.Background(p.tint)).Children(func() {
				fileGlyph(ld.filter.Path, fsSmall)
				ui.Text(ld.filter.Path).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.MaxWidth(240))
			})
		}
		ui.Spacer()
		if ld.loading {
			mutedText(L().LogReading())
		}
		pressable(iconButtonSized(iconRefresh, L().LogRefresh(), compactBox(), smallIcon())).OnClick(func() {
			a.loadLog(v, d, false)
			a.markDirty()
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
	ld := d.log
	row := ui.Row().Key(ci.Hash).Style(style.Height(logRowH()), style.Padding(0, 16, 0, 16), style.Gap(8), style.Align(style.Center)).Role(ui.RoleButton).Label(ci.Subject)
	// 底色和左边分支列表的行一样内缩、圆角、上下留缝；行本身不缩，提交图的线才连得上
	bg := selectedColorAnim(row, slices.Contains(ld.selected(), ci.Hash))
	row.Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(ui.Rect{X: r.X + 6, Y: r.Y + 1, W: r.W - 12, H: r.H - 2}, bg.Peek(), rRow)
	})
	row.Children(func() {
		a.graphCell(v, d, i)
		// 标题和引用让位，作者、时间固定宽度、各行对齐，不被挤掉
		// 窗口太窄时标题至少留 56（12 小时制的时间列宽出 PM、「下午」，标题先让）；短标题不撑满，后面的分支标签紧挨着它
		sw, _ := measureText(ci.Subject, style.FontSize(fsBody), 0)
		title := bodyText(ci.Subject, style.SingleLine(true), style.MaxWidth(460), style.Shrink(1), style.MinWidth(min(56, sw)))
		// 合并提交照 WebStorm 用次要色：一眼分出真正改代码的提交
		if len(ci.Parents) > 1 {
			title.Style(style.TextColor(style.Palette.TextMuted))
		}
		refChips(ci.Refs)
		mutedText(ci.Author, style.SingleLine(true), style.Width(authorW), style.NoShrink(true))
		mutedText(commitTime(L(), ci.Time), style.FontFeatures("tnum"), style.Width(commitTimeW()), style.NoShrink(true), style.TextAlign(style.End)).Tooltip(commitStamp(L(), ci.Time))
	})
	row.OnClick(func() {
		a.clickLogCommit(ld, ci, ui.Current().Modifiers())
		// 行是按钮、不拿焦点；焦点给列表，↑↓ 才能接着换
		ld.listEl.Focus()
		a.markDirty()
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
	_, p := curPalette()
	names := refNames(refs)
	box := ui.Row().Key("refs").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(6), style.Align(style.Center), style.Overflow(style.Clip))
	if len(names) == 0 {
		return
	}
	boxSize := box.Size()
	box.Children(func() {
		ui.DynamicOn(func() int {
			return refsFit(names, boxSize.Get().Width)
		}, func(shown int) {
			for _, ref := range names[:shown] {
				bg, fg := style.Palette.Surface, style.Palette.TextMuted
				if ref.head {
					bg, fg = p.tint, style.Palette.Accent
				}
				smallText(ref.name, fg, style.Font(monoFont), style.Padding(2, refPadX), style.Radius(rSmall), style.Background(bg), style.SingleLine(true), style.NoShrink(true), style.MaxWidth(refChipMaxW))
			}
			if shown < len(names) {
				mutedText(fmt.Sprintf("+%d", len(names)-shown), style.NoShrink(true)).Tooltip(refs)
			}
		})
	})
}

const (
	refPadX     = 6
	refChipMaxW = 160
)

// refsFit 是 room 宽里能整个列出几个标签（最多 refChipsMax 个），列不全时还要给 +N 留地方；
// room 为 0 是第一帧还没排过，照最多的列，放不下的被裁掉。
func refsFit(names []refName, room float32) int {
	most := min(len(names), refChipsMax)
	if room <= 0 {
		return most
	}
	plus := func(k int) float32 {
		if k == len(names) {
			return 0
		}
		w, _ := measureText(fmt.Sprintf("+%d", len(names)-k), style.FontSize(fsSmall), 0)
		return w + 6
	}
	used := float32(0)
	for k := 0; k < most; k++ {
		w, _ := measureText(names[k].name, style.Of(style.Font(monoFont), style.FontSize(fsSmall)), 0)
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
	lm := L()
	menuCopyItem(m, lm.LogCopyHash(), ci.Hash)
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
	if m.Item(lm.LogRevertCommit()).Chosen() {
		a.integrateCommits(lm, w, v, g, rpc.GitIntegrateRevert, []string{ci.Hash})
	}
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
	list                  *ui.ScrollState
	epoch                 uint64 // 重读进行中又来一次时，只采用最后一次
	sel                   *commitView
	// 查找栏的命中：每个命中所在的行，按行排；hitQ 是算它们用的搜索词
	hits []int
	hitQ string
}

func (bd *blameDoc) ensureList() *ui.ScrollState {
	if bd.list == nil {
		bd.list = ui.NewScrollState()
	}
	return bd.list
}

// blameText 是 Annotate 里一行显示的文字，查找也按它算。
func blameText(l gitx.BlameLine) string { return strings.ReplaceAll(l.Text, "\t", "    ") }

// findHits 按查找栏的词重算命中（行是按需搭的，不能边搭边数），返回需要滚进视野的行号（-1 为不滚动）。
func (bd *blameDoc) findHits(f *docFind) int {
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
		f.scroll = false
		return bd.hits[f.cur]
	}
	return -1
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
	_, p := curPalette()
	bd := d.blame
	bd.drawn = true
	if v.remote {
		a.resumeTargetBlame(v, d)
		ui.OnCleanup(func() {
			if v.cur != d || d.blame != bd || !a.targetGitReady() || a.selected != w.ID {
				bd.cancelTargetBlame()
			}
		})
	}
	lines := bd.lines
	if v.remote && bd.err != "" && bd.loaded {
		smallText(bd.err, style.Palette.Danger, style.Padding(6, 16))
	}
	switch {
	case (!v.remote || !bd.loaded) && bd.err != "":
		ui.Column().Style(style.Grow(1), style.AlignSelf(style.Stretch), style.Align(style.Center), style.Justify(style.Center), style.Gap(12), style.Padding(16, 24)).Children(func() {
			bodyText(bd.err, style.TextColor(style.Palette.TextMuted))
			pressable(textButton(L().FilesCloseAnnotate())).OnClick(func() {
				d.closeBlame()
				a.markDirty()
			})
		})
		return
	case bd.loading && (!v.remote || !bd.loaded):
		mutedText(L().CommonLoading(), style.Padding(16, 16))
		return
	}
	f := &d.find
	scrollRow := bd.findHits(f)
	root := ui.Row().Style(style.Grow(1), style.Align(style.Stretch)).Focusable().FocusRing(false)
	// 查找快捷键与关闭焦点归还均落在随子树重建释放的 root 上，不向持久外层 scope 链式叠加 OnKey 闭包。
	f.shortcuts(a, root)
	root.Children(func() {
		ui.Box().Style(style.Grow(1)).Children(func() {
			type blameRowItem struct {
				idx  int
				line gitx.BlameLine
			}
			items := make([]blameRowItem, len(lines))
			for i, l := range lines {
				items[i] = blameRowItem{idx: i, line: l}
			}
			list := ui.List(items, func(it blameRowItem) int { return it.idx }, func(it blameRowItem, _ ui.ListRow) {
				i, l := it.idx, it.line
				first := i == 0 || lines[i-1].Hash != l.Hash
				uncommitted := strings.Trim(l.Hash, "0") == ""
				row := ui.Row().Key(i).Style(style.Height(sz(22)), style.Padding(0, 16, 0, 0), style.Gap(8), style.Align(style.Center))
				if !uncommitted && bd.sel != nil && bd.sel.info.Hash == l.Hash {
					row.Style(style.Background(p.tint))
				}
				row.Children(func() {
					who := ui.Row().Key("who").Style(style.Width(190), style.Height(sz(22)), style.Padding(0, 8), style.Gap(6), style.Align(style.Center), style.NoShrink(true), style.Background(p.wash))
					who.Children(func() {
						if !first {
							return
						}
						if uncommitted {
							smallText(L().LogUncommitted(), style.Palette.Accent)
							return
						}
						mutedText(l.Time.Format("2006-01-02"), style.FontFeatures("tnum"), style.NoShrink(true))
						mutedText(l.Author, style.SingleLine(true), style.Shrink(1))
					})
					if !uncommitted {
						who.Tooltip(l.Hash[:10] + "  " + l.Author + "\n" + l.Summary)
						who.OnClick(func() {
							a.selectCommit(bd.root, &bd.sel, gitx.CommitInfo{Hash: l.Hash, Author: l.Author, Time: l.Time, Subject: l.Summary})
							a.markDirty()
						})
					}
					mutedText(fmt.Sprint(i+1), style.Font(monoFont), style.Width(sz(36)), style.NoShrink(true), style.TextAlign(style.End))
					blameLine(bd, f, i).Style(style.FontSize(a.editorSize), style.Font(fontStack(a.editorFamily, editorFontFamily)), style.SingleLine(true), style.Shrink(1))
				})
			}).Style(style.Width(style.Fill), style.Height(style.Fill))
			list.TrackScroll(bd.ensureList())
			if scrollRow >= 0 {
				list.ScrollTo(scrollRow, 0)
			}
			f.bar(a, root)
		})
		if bd.sel != nil {
			detailW := a.paneWidthSig(&a.state.LogDetailWidth, logDetailPane)
			a.paneDivider("log-detail-grip", &a.state.LogDetailWidth, logDetailPane, -1)
			ui.Column().Style(style.Width(detailW.Get), style.NoShrink(true)).Children(func() { a.commitDetail(w, v, bd.sel, false, nil) })
		}
	})
}

// blameLine 是第 i 行的文字，查找的命中铺底色，当前那个深一点。
func blameLine(bd *blameDoc, f *docFind, i int) ui.Element {
	text := blameText(bd.lines[i])
	marks := markRanges(text, f.words())
	if len(marks) == 0 {
		return ui.Text(text)
	}
	_, p := curPalette()
	spans := markSpans(text, marks, ui.Span{}, p.mark)
	// 这一行第一个命中的编号；markSpans 的结果里命中的段在奇数位置
	if k := f.cur - slices.Index(bd.hits, i); k >= 0 && k < len(marks) {
		spans[2*k+1].Style = style.Of(spans[2*k+1].Style, style.Background(p.markOn))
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
