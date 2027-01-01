package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// 分支弹窗：点标签栏的分支名打开，结构照 WebStorm 的 Git 分支弹窗（见 docs/features/git.md）。

type branchPopup struct {
	ws       string
	query    string
	querySig *ui.Signal[string]
	// 搜索框里 ↑↓ 选中的分支（在 rows 里的位置，-1 是没选），回车检出；搜索时默认选第一个
	hl       int
	rows     []gitx.Branch // 上一帧列出来的分支，按显示顺序
	scroll   bool          // 下一帧把选中的分支滚进视野
	animated bool          // 本次打开已播过入场动画，搜索或刷脏重建不再重播
}

func (bp *branchPopup) ensureQuerySig() *ui.Signal[string] {
	if bp.querySig == nil || bp.querySig.Peek() != bp.query {
		bp.querySig = ui.NewSignal(bp.query)
	}
	return bp.querySig
}

// branchInfo 是分支弹窗要的数据，打开弹窗、Fetch、操作之后在后台重读。
type branchInfo struct {
	at      time.Time
	list    []gitx.Branch
	recent  []string
	tags    []string // Git 日志左边的"标签"
	loading bool
	again   bool // 读的期间又要求重读（期间做了操作），读完再读一次
}

// openBranches 打开工作区的分支弹窗，并在后台读分支。
func (a *app) openBranches(w *workspace) {
	a.closeSnippets()
	v := a.filesFor(w)
	a.branchPop = &branchPopup{ws: w.ID, hl: -1}
	a.withRepos(v, func() { a.loadBranches(v.git) })
	a.markDirty()
}

// loadBranches 在后台读仓库 g 的分支、最近检出的分支和标签。
func (a *app) loadBranches(g *gitState) {
	if a.remoteHost() {
		a.loadTargetBranches(g)
		return
	}
	if g.branches.loading {
		g.branches.again = true
		return
	}
	g.branches.loading = true
	root := g.repo
	go func() {
		ctx := context.Background()
		var list []gitx.Branch
		var recent, tags []string
		if root != "" {
			list, _ = gitx.Branches(ctx, root)
			recent = gitx.RecentBranches(ctx, root, 6)
			tags, _ = gitx.Tags(ctx, root)
		}
		a.update(func() {
			again := g.branches.again
			if list == nil {
				// nil 表示还没读过；没有分支（刚 init 的仓库）也算读过，否则每帧重读
				list = []gitx.Branch{}
			}
			g.branches = branchInfo{list: list, recent: recent, tags: tags}
			if again {
				a.loadBranches(g)
			}
		})
	}()
}

// trackInfo 是当前分支相对跟踪的远端分支的传入、传出提交数。
type trackInfo struct {
	ahead, behind                       int
	base                                gitx.Divergence // worktree 相对基准分支，见 worktreebase.go
	baseOK                              bool
	basePrediction, baseReason, baseErr string
	poll                                panelPoll
	seq                                 uint64
	afterCancel                         func()
	afterAt                             time.Time
}

// resetPoll 取消旧定时并递增代号，使在途的旧 AheadBehind 协程回写时被丢弃。
func (tr *trackInfo) resetPoll() {
	tr.seq++
	tr.poll.done()
	tr.poll.at = time.Time{}
}

func (tr *trackInfo) scheduleAfter(c *ui.Context, d time.Duration, fn func()) {
	if c == nil {
		return
	}
	at := time.Now().Add(d)
	if tr.afterCancel != nil && !at.Before(tr.afterAt) {
		return
	}
	if tr.afterCancel != nil {
		tr.afterCancel()
	}
	tr.afterAt = at
	tr.afterCancel = c.After(d, func() {
		tr.afterCancel = nil
		tr.afterAt = time.Time{}
		fn()
	})
}

// trackRefresh 是分支按钮多久重算一次传入、传出；只用本地已有的远端引用，几毫秒。
const trackRefresh = 10 * time.Second

// gitTrackKey 是底栏 statusGitKey 与顶栏 tabGitKey 共用的分支跟踪状态快照，
// 同时覆盖本机 a.track 与远端 g.baseTrack.track 以及 baseTip 所需的冲突与预测字段。
type gitTrackKey struct {
	ahead          int
	behind         int
	baseOK         bool
	baseAhead      int
	baseBehind     int
	baseConflicts  int
	basePrediction string
	baseReason     string
	baseErr        string
}

func (a *app) gitTrackKeyFor(w *workspace, g *gitState) gitTrackKey {
	if w == nil || g == nil {
		return gitTrackKey{}
	}
	var tr *trackInfo
	if a.remoteHost() {
		if g.baseTrack != nil {
			tr = &g.baseTrack.track
		}
	} else {
		tr = a.track[trackKey(w, g.repo)]
	}
	if tr == nil {
		return gitTrackKey{}
	}
	return gitTrackKey{
		ahead:          tr.ahead,
		behind:         tr.behind,
		baseOK:         tr.baseOK,
		baseAhead:      tr.base.Ahead,
		baseBehind:     tr.base.Behind,
		baseConflicts:  len(tr.base.Conflicts),
		basePrediction: tr.basePrediction,
		baseReason:     tr.baseReason,
		baseErr:        tr.baseErr,
	}
}

// pollTrack 在分支按钮画出来时调用，到点了在后台重算当前仓库的。
func (a *app) pollTrack(w *workspace) *trackInfo {
	if a.remoteHost() {
		return a.pollTargetTrack(w)
	}
	if a.track == nil {
		a.track = map[string]*trackInfo{}
	}
	dir := a.filesFor(w).git.repo
	key := trackKey(w, dir)
	tr := a.track[key]
	if tr == nil {
		tr = &trackInfo{}
		a.track[key] = tr
	}
	if dir == "" {
		return tr
	}
	a.autoFetch(w, dir, tr)
	ctxUI := a.uiContext()
	wsID := w.ID
	onDue := func() {
		if curW, active, _ := a.activeWorkspacePoll(wsID); active {
			a.pollTrack(curW)
		}
	}
	if tr.poll.dueCallback(ctxUI, trackRefresh, onDue) {
		seq := tr.seq
		ws, prev := *w, tr.base
		// 基准分支是工作区自己那个仓库的：当前仓库是里面嵌套的仓库时不算
		own := filepath.Clean(dir) == filepath.Clean(w.Path)
		go func() {
			ahead, behind, _ := gitx.AheadBehind(context.Background(), dir)
			var base gitx.Divergence
			var baseOK bool
			if own {
				base, baseOK = pollBase(context.Background(), &ws, &prev)
			}
			a.updateScoped(func() {}, func() {
				if tr.seq != seq {
					return
				}
				changed := tr.ahead != ahead || tr.behind != behind || tr.baseOK != baseOK || !sameDivergence(tr.base, base)
				tr.ahead, tr.behind = ahead, behind
				tr.base, tr.baseOK = base, baseOK
				tr.poll.done()
				if !changed {
					if _, active, _ := a.activeWorkspacePoll(ws.ID); active {
						if ctxUI == nil {
							ctxUI = a.sigs.postCtx.Load()
						}
						tr.poll.schedule(ctxUI, trackRefresh, onDue)
					}
					return
				}
				if a.branchPop != nil && a.branchPop.ws == ws.ID {
					a.markDirty()
				} else {
					a.markFilesDirty()
				}
			})
		}()
	}
	return tr
}

func sameDivergence(a, b gitx.Divergence) bool {
	return a.Head == b.Head && a.Base == b.Base && a.Ahead == b.Ahead && a.Behind == b.Behind && slices.Equal(a.Conflicts, b.Conflicts)
}

// trackKey 是 a.track 的键：工作区和它的当前仓库。
func trackKey(w *workspace, repo string) string { return w.ID + "\x00" + repo }

// autoFetchEvery 是多久自动 fetch 一次。只拉看得见的工作区的当前仓库，同一项目的 worktree 共用远端引用，
// 按项目里仓库的位置计时（工作区自己的仓库就是项目，嵌套的仓库按它相对工作区的路径）。
const (
	autoFetchEvery = 5 * time.Minute
	// 交接通常一两秒结束，不必等满一个周期。
	autoFetchBusyRetry = 5 * time.Second
)

// fetchKey 是 a.fetchAt 的键，见 autoFetchEvery；rel 是仓库相对工作区的路径，工作区自己的仓库为空。
func fetchKey(project, rel string) string {
	if rel == "" || rel == "." {
		return project
	}
	return project + "\x00" + rel
}

func fetchRel(w *workspace, dir string) string {
	rel, err := filepath.Rel(filepath.Clean(w.Path), dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return dir
	}
	return rel
}

// autoFetch 到点了在后台 fetch 仓库 dir，失败不报错，下次再试。进行中占着这个仓库的 busy（分支弹窗的按钮转圈），
// 免得和用户手动的 git 操作同时改引用。
func (a *app) autoFetch(w *workspace, dir string, tr *trackInfo) {
	c := a.uiContext()
	r := a.request()
	if c == nil || w == nil || dir == "" || !r.current() || r.host != nil && !r.snapshot.Controlled {
		return
	}
	current, active, _ := a.activeWorkspacePoll(w.ID)
	v := a.files[w.ID]
	if !active || v == nil || v.git.repo != dir || current == nil || current.Path != w.Path {
		return
	}
	wsID := w.ID
	retry := func() {
		if curW, ok, _ := a.activeWorkspacePoll(wsID); ok {
			if cv := a.files[wsID]; cv != nil && cv.git.repo == dir {
				a.autoFetch(curW, dir, tr)
			}
		}
	}
	rel := fetchRel(w, dir)
	key := fetchKey(w.ProjectID, rel)
	if wait := time.Until(a.fetchRetry[key]); wait > 0 {
		tr.scheduleAfter(c, wait, retry)
		return
	}
	if a.fetchRetry == nil {
		a.fetchRetry = map[string]time.Time{}
	}
	// 未知结果继续占住原操作；查询到 running 后仍按原 ref 查询，不另开 Fetch。
	if s := a.fetchFor(v.git); s != nil && s.pending() {
		if s.automatic {
			a.holdAutoFetch(s, a.fetchRepos(w.ProjectID, rel))
			if s.unknown || !s.queryAt.IsZero() || s.cancelRequested {
				a.queryFetch(L(), s)
			}
		}
		a.fetchRetry[key] = time.Now().Add(trackRefresh)
		tr.scheduleAfter(c, trackRefresh, retry)
		return
	}
	last, ok := a.fetchAt[key]
	if wait := autoFetchEvery - time.Since(last); ok && wait > 0 {
		tr.scheduleAfter(c, wait, retry)
		return
	}
	// After 只约定时回调，不会阻止其他原因触发的帧；单独记重试时间，避免每帧准备操作。
	a.fetchRetry[key] = time.Now().Add(time.Second)
	tr.scheduleAfter(c, time.Second, retry)
	repos := a.fetchRepos(w.ProjectID, rel)
	for _, g := range repos {
		if g.busy != "" {
			return
		}
	}
	if a.typedFetch() {
		if !a.fetchWritable(v) {
			return
		}
		s := a.startTargetFetch(L(), a.gitTarget(w, v, v.git), true)
		if s == nil {
			return
		}
		s.autoKey = key
		a.holdAutoFetch(s, repos)
		if a.fetchAt == nil {
			a.fetchAt = map[string]time.Time{}
		}
		a.fetchAt[key] = s.at
		return
	}
	if a.fetchAt == nil {
		a.fetchAt = map[string]time.Time{}
	}
	delete(a.fetchRetry, key)
	a.fetchAt[key] = time.Now()
	ctx, cancel := context.WithCancel(gitx.WithOp(context.Background(), L().BranchAutoFetch()))
	for _, g := range repos {
		g.busy, g.busyKind, g.cancel = "Fetch", gitFetch, cancel
	}
	project := w.ProjectID
	go func() {
		gitx.Fetch(ctx, dir)
		cancel()
		a.updateScoped(func() {}, func() {
			tr.resetPoll()
			a.refsChanged(project)
			for _, g := range repos {
				if g.busyKind == gitFetch {
					g.busy, g.busyKind, g.cancel = "", "", nil
					a.gitNext(g)
				}
			}
			sameProject := func(ow *workspace) bool {
				return ow != nil && (ow.ID == wsID || project != "" && ow.ProjectID == project)
			}
			// 同一项目的 worktree 共用远端引用：按当前激活工作区是否属于该项目决定是否立即重算。
			if curW, _ := a.activePollWorkspace(); sameProject(curW) {
				a.pollTrack(curW)
			}
			branchPopSameProject := a.branchPop != nil && sameProject(a.workspace(a.branchPop.ws))
			if branchPopSameProject {
				a.markDirty()
			} else {
				a.markFilesDirty()
			}
		})
	}()
}

func (a *app) fetchRepos(project, rel string) []*gitState {
	// 同一项目的 worktree 共用远端引用：fetch 期间把它们开着的同一个仓库都占住，那边手动的 git 操作排队，不同时改引用
	var repos []*gitState
	for i := range a.workspaces {
		ow := &a.workspaces[i]
		if ow.ProjectID != project {
			continue
		}
		v := a.files[ow.ID]
		if v == nil {
			continue
		}
		g := v.repoAt(filepath.Join(v.root, rel))
		if filepath.IsAbs(rel) {
			g = v.repoAt(rel)
		}
		if g == nil {
			continue
		}
		repos = append(repos, g)
	}
	return repos
}

func (a *app) holdAutoFetch(s *targetFetch, repos []*gitState) {
	for _, g := range repos {
		if g.busy == "" && !slices.Contains(s.repos, g) {
			g.busy, g.busyKind = "Fetch", gitFetch
			g.cancel = func() { a.cancelFetch(appL(), s) }
			s.repos = append(s.repos, g)
		}
	}
}

func (a *app) releaseAutoFetch(s *targetFetch) {
	for _, g := range s.repos {
		g.busy, g.busyKind, g.cancel = "", "", nil
		a.gitNext(g)
	}
	s.repos = nil
}

// trackTip 是分支按钮的悬停提示：分支名和传入、传出的提交数。
func trackTip(m locales.Messages, branch string, tr *trackInfo) string {
	tip := m.BranchTrackTip(branch)
	if tr.behind > 0 {
		tip += "\n" + m.BranchIncoming(tr.behind)
	}
	if tr.ahead > 0 {
		tip += "\n" + m.BranchOutgoing(tr.ahead)
	}
	return tip
}

// incomingColor 是传入提交的蓝色（sky），传出用 sage 绿，和 WebStorm 一样分开。
func incomingColor(t *ui.Theme) style.Color { return colors(t).sky }

// trackBadge 是传入（↙ 蓝）、传出（↗ 绿）的箭头和数字；showCount 为假时只画箭头（标签栏的分支按钮）。
func trackBadge(ahead, behind int, showCount bool) {
	t, p := curPalette()
	item := func(icon *ui.SVG, color style.Color, n int, tip string) {
		ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Tooltip(tip).Label(tip).Children(func() {
			styledIcon(icon, fsSmall, color)
			if showCount {
				smallText(strconv.Itoa(n), color, style.FontFeatures("tnum"))
			}
		})
	}
	if behind > 0 {
		item(iconFetch, incomingColor(t), behind, L().BranchIncoming(behind))
	}
	if ahead > 0 {
		item(iconPush, p.sage, ahead, L().BranchOutgoing(ahead))
	}
}

// branchButton 是状态栏左端（设置里可改到标签栏右端）的分支名，点开分支弹窗；有传入、传出提交时名字后面带箭头。
func (a *app) branchButton(w *workspace) {
	_, p := curPalette()
	tr := a.pollTrack(w)
	if v := a.files[w.ID]; v != nil && v.remote {
		g := v.git
		if s := g.baseTrack; s != nil {
			ui.OnCleanup(func() {
				if a.selected != w.ID || !a.targetGitReady() || w.BaseRef != s.ref || v.git != g {
					g.cancelTargetBase()
				}
			})
		}
	}
	branch := a.gitBranch(w)
	// 多个仓库、不都在这个分支上时写上是哪个仓库的分支
	label := branch
	if v := a.files[w.ID]; v != nil && v.multiRepo() && !v.sameBranch(branch) {
		label = L().BranchRepoBranch(v.repoName(v.git), branch)
	}
	b := ui.Row().Key("branch").Style(style.Height(sz(24)), style.Padding(0, 6, 0, chipPad), style.Gap(4), style.Radius(rRow), style.Align(style.Center), style.Shrink(1), style.MinWidth(0))
	if a.state.GitInTabBar {
		// 和标签栏的图标按钮同高
		b.Style(style.Height(sz(26)), style.Padding(0, 6, 0, 8))
	}
	b.Role(ui.RoleButton).Label(L().BranchButtonLabel(branch)).Tooltip(trackTip(L(), branch, tr) + baseTip(L(), w.BaseRef, tr))
	open := a.branchPop != nil && a.branchPop.ws == w.ID
	if open {
		b.Style(style.Background(p.tint), hoverColorTransition)
	} else {
		b.Style(style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition)
	}
	b.OnHover(func(in bool) {
		a.overBranchButton = in
		a.overPanelButton = in
	})
	b.Children(func() {
		styledIcon(iconBranch, fsBody, style.Palette.TextMuted)
		mutedText(label, style.Font(monoFont), style.SingleLine(true), style.Shrink(1))
		trackBadge(tr.ahead, tr.behind, false)
		styledIcon(iconDown, fsSmall, style.Palette.TextMuted)
	})
	b.OnClick(func() {
		if open {
			a.branchPop = nil
		} else {
			a.closeSnippets()
			// 和右侧面板互斥：面板开着时这一下先被它当成点了外面收起，这里再确保关掉
			if a.state.RightPanel != "" {
				a.state.RightPanel = ""
				a.saveState()
			}
			a.openBranches(w)
		}
		a.markDirty()
	})
}

type changesSummary struct {
	total     int
	conflicts int
	added     int
	modified  int
	deleted   int
	repos     []repoChangeCount
}

type repoChangeCount struct {
	name  string
	count int
}

func (v *filesView) changesSummary() changesSummary {
	var s changesSummary
	if v == nil {
		return s
	}
	multi := v.multiRepo()
	for _, g := range v.repos.list {
		if g.status == nil || len(g.status.Entries) == 0 {
			continue
		}
		n := len(g.status.Entries)
		s.total += n
		for _, e := range g.status.Entries {
			switch {
			case e.Conflict:
				s.conflicts++
			case e.Untracked:
				s.added++
			default:
				letter := gitx.StatusLetter(e)
				switch {
				case letter == 'D':
					s.deleted++
				case e.X == 'A' || letter == 'A':
					// 暂存新增后又在工作区编辑（AM）相对 HEAD 仍属新增文件，AD 已在上面归入删除。
					s.added++
				default:
					s.modified++
				}
			}
		}
		if multi {
			s.repos = append(s.repos, repoChangeCount{name: v.repoName(g), count: n})
		}
	}
	return s
}

func (a *app) changesBadgeTip(m locales.Messages, v *filesView, s changesSummary) string {
	lines := []string{a.withKey(m.GitChangesBadgeTitle(s.total), "changes")}
	if v.multiRepo() {
		if s.conflicts > 0 {
			lines = append(lines, m.GitChangesBadgeConflicts(s.conflicts))
		}
		const maxRepos = 8
		shown := min(len(s.repos), maxRepos)
		for _, rc := range s.repos[:shown] {
			lines = append(lines, m.GitChangesBadgeRepo(rc.name, rc.count))
		}
		if more := len(s.repos) - shown; more > 0 {
			lines = append(lines, m.GitChangesBadgeMoreRepos(more))
		}
	} else {
		var parts []string
		if s.conflicts > 0 {
			parts = append(parts, m.GitChangesBadgeConflicts(s.conflicts))
		}
		if s.added > 0 {
			parts = append(parts, m.GitChangesBadgeAdded(s.added))
		}
		if s.modified > 0 {
			parts = append(parts, m.GitChangesBadgeModified(s.modified))
		}
		if s.deleted > 0 {
			parts = append(parts, m.GitChangesBadgeDeleted(s.deleted))
		}
		if len(parts) > 0 {
			lines = append(lines, strings.Join(parts, m.GitChangesBadgeSeparator()))
		}
	}
	if v.repos.partial {
		lines = append(lines, m.GitReposPartial())
	}
	return strings.Join(lines, "\n")
}

// changesButton 是状态栏（或标签栏）里紧挨 Git 日志的改动文件数芯片，0 改动时隐藏；点击开关文件栏"改动"页。
func (a *app) changesButton(w *workspace) {
	v := a.files[w.ID]
	if v == nil {
		return
	}
	s := v.changesSummary()
	if s.total == 0 {
		return
	}
	_, p := curPalette()
	b := ui.Row().Key("git-changes").Style(style.Height(sz(24)), style.Padding(0, chipPad), style.Gap(4), style.Radius(rRow), style.Align(style.Center), style.NoShrink(true))
	if a.state.GitInTabBar {
		b.Style(style.Height(sz(26)), style.Padding(0, chipPad))
	}
	b.Role(ui.RoleButton).Label(L().GitChangesBadgeTitle(s.total)).Tooltip(a.changesBadgeTip(L(), v, s))
	open := a.filesPanelOpen() && a.state.FilesPanelTab == "" && v.side == sideChanges
	hovered := ui.NewSignal(false)
	b.OnHover(hovered.Set)
	if open {
		b.Style(style.Background(p.tint), hoverColorTransition)
	} else {
		b.Style(style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition)
	}
	iconColor := func() style.Color {
		if s.conflicts > 0 {
			return style.Palette.Danger
		}
		if open || hovered.Get() {
			return style.Palette.Text
		}
		return style.Palette.TextMuted
	}
	b.Children(func() {
		ui.Icon(iconChanges).Style(style.FontSize(fsBody), style.TextColor(iconColor), style.NoShrink(true))
		stat := func(text string, color style.Color) {
			smallText(text, color, style.FontFeatures("tnum"), style.SingleLine(true))
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			if s.conflicts > 0 {
				stat("!"+strconv.Itoa(s.conflicts), style.Palette.Danger)
			}
			if s.added > 0 {
				stat("+"+strconv.Itoa(s.added), p.sage)
			}
			if s.modified > 0 {
				stat("~"+strconv.Itoa(s.modified), p.sky)
			}
			if s.deleted > 0 {
				stat("-"+strconv.Itoa(s.deleted), style.Palette.TextMuted)
			}
		})
	})
	b.OnClick(func() {
		a.toggleFilesPanel(w, sideChanges)
		a.markDirty()
	})
}

// branchPopupView 画分支弹窗，浮在主区域左下角、分支按钮上面（分支在标签栏时浮在右上角、按钮下面），点外面或 Esc 关闭。
func (a *app) branchPopupView(w *workspace) {
	c := ui.Current()
	bp := a.branchPop
	if bp == nil || bp.ws != w.ID {
		return
	}
	v := a.filesFor(w)
	g := v.git
	// 弹窗里换了仓库：读新仓库的分支
	if g.repo != "" && !g.branches.loading && (g.branches.list == nil || a.remoteHost() && time.Since(g.branches.at) >= trackRefresh) && (!a.remoteHost() || time.Since(g.branches.at) >= gitPollEvery) {
		a.loadBranches(g)
	}
	if a.remoteHost() {
		ui.OnCleanup(c.After(gitPollEvery, a.markDirty))
	}
	// 贴着底边往上长（在标签栏时贴着顶边往下），窗口矮时由外层限高、不顶出主区域（仓库和搜索框在最上面）
	var panel ui.Element
	widthSig := ui.NewSignal(a.branchPopWidth())
	slot := ui.Column().Style(style.Position(style.Absolute), style.Top(6), style.Bottom(6)).PassThrough(true)
	if a.state.GitInTabBar {
		slot.Style(style.Right(8), style.Justify(style.Start))
	} else {
		slot.Style(style.Left(trafficLightX-chipPad), style.Justify(style.End))
	}
	slot.Children(func() {
		panel = floatingOnce(ui.Column().Style(style.Width(widthSig.Get), style.MaxHeight(600), style.Shrink(1), style.MinHeight(0), style.Padding(6), style.Gap(2)), &bp.animated)
		panel.Children(func() {
			// 多个仓库：最上面选仓库，下面的分支和操作都是它的
			if v.multiRepo() {
				ui.Row().Style(style.Padding(0, 2, 4, 2), style.Align(style.Center)).Children(func() { a.repoPicker(v) })
			}
			ui.Row().Style(style.Gap(4), style.Padding(2, 2, 6, 2), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1)).Children(func() {
					qSig := bp.ensureQuerySig()
					in := fieldInputSig(qSig, L().BranchSearch())
					in.AutoFocus()
					in.Key("branch-search")
					in.OnChange(func() {
						bp.query = qSig.Peek()
						bp.hl = -1
						if strings.TrimSpace(bp.query) != "" {
							bp.hl = 0
						}
						a.markDirty()
					})
					in.OnShortcut(0, ui.KeyDown, func() {
						bp.hl, bp.scroll = min(bp.hl+1, len(bp.rows)-1), true
						a.markDirty()
					})
					in.OnShortcut(0, ui.KeyUp, func() {
						bp.hl, bp.scroll = max(bp.hl-1, 0), true
						a.markDirty()
					})
					in.OnShortcut(0, ui.KeyEscape, func() {
						a.branchPop = nil
						a.markDirty()
					})
					in.OnSubmit(func() {
						if bp.hl >= 0 && bp.hl < len(bp.rows) {
							a.checkoutBranch(L(), w, v, bp.rows[bp.hl])
							a.markDirty()
						}
					})
				})
				a.fetchButton(w, v)
			})
			a.fetchStatus(v)
			// 更新的转圈留在「更新」上，这里再插一行会把下面的列表顶下去
			if g.busy != "" && g.busyKind != gitUpdate && !a.hideFetchBusy(g) {
				ui.Row().Style(style.Padding(0, 12, 4, 12)).Children(func() { busyLine(g) })
			}
			query := strings.ToLower(strings.TrimSpace(bp.query))
			bp.rows = bp.rows[:0]
			// 调宽把手在左（GitInTabBar）时滚动区扩到浮层右缘贴边；把手在右时保留右侧 6px 把手热区，
			// 两种布局都在内容右侧留 12px 避开滚动条轨道，避免压住行底色与行尾文字。
			scroll := ui.ScrollView().TrackScroll(a.scrollSlot("branch-pop", w.ID+":"+query)).Style(style.Grow(1), style.Shrink(1), style.MinHeight(0))
			if a.state.GitInTabBar {
				scroll.Style(style.Margin(0, -6, 0, 0))
			}
			scroll.Children(func() {
				ui.Column().Style(style.Gap(2), style.Padding(0, 12, 0, 0)).Children(func() {
					if query == "" {
						a.branchActions(w, v)
						hline().Style(style.Margin(4, 6))
					}
					a.branchGroups(w, v, query)
				})
			})
			a.branchPopGrip(widthSig)
		})
	})
	panel.OnPressOutside(func() {
		if !a.overPanelButton && !a.overBranchButton && !a.confirming && a.promptDlg == nil && a.push == nil && !a.rollback.open {
			a.branchPop = nil
			a.markDirty()
		}
	})
	panel.OnShortcut(0, ui.KeyEscape, func() {
		a.branchPop = nil
		a.markDirty()
	})
}

const (
	branchPopDefault = 420
	branchPopMin     = 360
	branchPopMax     = 800
)

func (a *app) branchPopWidth() float32 {
	if w := a.state.BranchPopWidth; w > 0 {
		return min(max(w, branchPopMin), branchPopMax)
	}
	return branchPopDefault
}

// branchPopGrip 是分支弹窗离按钮远的那一边调宽的把手：弹窗贴着左边时在右边缘、往右拖变宽，贴着右边（分支在标签栏）时在左边缘、往左拖变宽，
// 长分支名和远端名看得全；松手才写 ui.json。
func (a *app) branchPopGrip(widthSig *ui.Signal[float32]) {
	// 热区覆盖整个弹窗高度（Top(0)/Bottom(0)），仅视觉强调条上下内缩 12pt 以避开弹窗圆角；
	// 拖拽时只更新 widthSig 而不调 markDirty，避免中途重建销毁把手。
	grip := ui.Box().Key("branch-pop-grip").Style(
		style.Position(style.Absolute),
		style.Top(0),
		style.Bottom(0),
		style.Width(6),
		style.Cursor(style.CursorResizeEW),
	)
	if a.state.GitInTabBar {
		grip.Style(style.Left(0))
	} else {
		grip.Style(style.Right(0))
	}
	hl := newGripHighlight(grip, false)
	var held bool
	var lastX float32
	grip.OnHover(hl.setHovered)
	grip.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				held = true
				lastX = ev.Window.X
				hl.setDragging(true)
			}
		case ui.PointerMove:
			if held {
				dx := ev.Window.X - lastX
				lastX = ev.Window.X
				if dx != 0 {
					if a.state.GitInTabBar {
						dx = -dx
					}
					w := min(max(a.branchPopWidth()+dx, branchPopMin), branchPopMax)
					a.state.BranchPopWidth = w
					widthSig.Set(w)
				}
			}
		case ui.PointerRelease, ui.PointerCancel:
			if held {
				held = false
				a.saveState()
				hl.setDragging(false)
			}
		}
	})
	grip.Draw(func(pt *ui.Painter, r ui.Rect) {
		hl.paint(pt, r, true, 12)
	})
}

// popupItem 是弹窗里的一行操作。
func popupItem(icon *ui.SVG, label, keys string, onClick func()) {
	popupRow(icon, label, keys, false, onClick)
}

// popupRow 同 popupItem。spin 时行首图标换成转圈，行高不变，点一下仍然触发 onClick（用来取消）。
func popupRow(icon *ui.SVG, label, keys string, spin bool, onClick func()) {
	_, p := curPalette()
	row := ui.Row().Key(label).Style(
		style.Height(sz(28)),
		style.Padding(0, 12),
		style.Gap(8),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Background(style.Transparent),
		style.Hover(style.Background(p.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label)
	row.Children(func() {
		switch {
		case spin:
			hexSpinner(iconSize, style.Palette.Accent, "")
		case icon != nil:
			styledIcon(icon, fsBody, style.Palette.TextMuted)
		default:
			ui.Box().Style(style.Width(14), style.NoShrink(true))
		}
		bodyText(label, style.Grow(1))
		if keys != "" {
			mutedText(keys, style.NoShrink(true))
		}
	})
	if onClick != nil {
		row.OnClick(onClick)
	}
}

func (a *app) branchActions(w *workspace, v *filesView) {
	g := v.git
	m := L()
	cur, _ := currentBranch(g.branches.list)
	// 更新、删除的结果就在弹窗里看得到（传入数、分支消失），不关弹窗。更新的转圈在这一行，不另插一行。
	updating := g.updating(cur.Name)
	cancel := ""
	if updating && g.busyKind == gitUpdate && g.updateBranch == cur.Name && g.cancel != nil {
		cancel = m.CommonCancel()
	}
	popupRow(iconFetch, m.BranchUpdateProject(), cancel, updating, func() {
		switch {
		case cancel != "":
			g.cancel()
		case updating:
		case cur.Upstream == "" || cur.Gone:
			a.err = m.BranchNoUpstream()
		default:
			a.updateBranch(m, v, m.BranchUpdateProject(), cur)
		}
		a.markDirty()
	})
	if !a.remoteHost() {
		popupItem(iconCommit, m.BranchCommit(), a.keyText("commit"), func() {
			a.branchPop = nil
			a.openFilesPanel(w, sideChanges).ch.focusMsg = true
			a.markDirty()
		})
	}
	pushLabel := "Push…"
	if a.remoteHost() {
		pushLabel = m.PushPreviewTitle()
	}
	popupItem(iconPush, pushLabel, a.keyText("push"), func() {
		a.branchPop = nil
		a.openPush(m, w)
		a.markDirty()
	})
	if !a.branchControls() {
		return
	}
	hline().Style(style.Margin(4, 6))
	popupItem(iconPlus, m.BranchNewEllipsis(), a.keyText("newBranch"), func() {
		a.branchPop = nil
		a.askNewBranch(m, w, v, "")
		a.markDirty()
	})
	popupItem(nil, m.BranchCheckoutRevisionEllipsis(), "", func() {
		a.branchPop = nil
		a.askCheckoutRevision(m, w, v)
		a.markDirty()
	})
}

func currentBranch(list []gitx.Branch) (gitx.Branch, bool) {
	i := slices.IndexFunc(list, func(b gitx.Branch) bool { return b.Current })
	if i < 0 {
		return gitx.Branch{}, false
	}
	return list[i], true
}

// branchOtherWorktree 报告分支 b 是否正检出在别的 worktree 里。
func (a *app) branchOtherWorktree(g *gitState, b gitx.Branch) (string, bool) {
	if a.remoteHost() {
		return b.Worktree, b.Worktree != "" && b.Worktree != g.repo && b.Worktree != g.real
	}
	return gitx.WorktreeOf(b, g.repo)
}

// branchHidden 报告本地分支 b 是否因远端已删除且未在任何工作区检出，应从分支列表中隐藏。
// 当前分支与在别的 worktree 检出着的分支保留，避免隐藏正在使用的分支。
func (a *app) branchHidden(g *gitState, b gitx.Branch) bool {
	if b.Remote || !b.Gone || b.Current {
		return false
	}
	_, inOther := a.branchOtherWorktree(g, b)
	return !inOther
}

// branchGroups 画最近、本地、远端三组分支；远端按远端名分组。query 非空时只列名字含它的。
func (a *app) branchGroups(w *workspace, v *filesView, query string) {
	_, p := curPalette()
	g := v.git
	list := g.branches.list
	if list == nil {
		mutedText(L().BranchReading(), style.Padding(6, 12))
		return
	}
	match := func(b gitx.Branch) bool { return query == "" || strings.Contains(strings.ToLower(b.Name), query) }
	// header 是一组的标题，点了折叠或展开；最近和本地默认展开，远端默认收起，搜索时全部展开
	header := func(key, title string, n int) bool {
		open, set := a.branchFolds[key]
		if !set {
			open = !strings.HasPrefix(key, "remote:")
		}
		row := ui.Row().Key("fold:"+key).Style(
			style.Height(sz(24)),
			style.Margin(2, 0, 0, 0),
			style.Padding(0, 12, 0, 8),
			style.Gap(4),
			style.Radius(rRow),
			style.Align(style.Center),
			style.Background(style.Transparent),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
		).Role(ui.RoleButton).Label(title)
		row.Children(func() {
			chevron := iconChevron
			if open || query != "" {
				chevron = iconDown
			}
			styledIcon(chevron, fsSmall, style.Palette.TextMuted)
			mutedText(title, style.FontWeight(style.Weight(fwMedium)))
			mutedText(strconv.Itoa(n), style.FontFeatures("tnum"))
		})
		row.OnClick(func() {
			if query == "" {
				if a.branchFolds == nil {
					a.branchFolds = map[string]bool{}
				}
				a.branchFolds[key] = !open
				a.markDirty()
			}
		})
		return open || query != ""
	}
	var recent []gitx.Branch
	if query == "" {
		for _, name := range g.branches.recent {
			if i := slices.IndexFunc(list, func(b gitx.Branch) bool { return !b.Remote && b.Name == name }); i >= 0 && !a.branchHidden(g, list[i]) {
				recent = append(recent, list[i])
			}
		}
	}
	if len(recent) > 0 && header("recent", L().BranchRecent(), len(recent)) {
		for _, b := range recent {
			a.branchRow(w, v, b, "recent")
		}
	}
	var local []gitx.Branch
	remotes := map[string][]gitx.Branch{}
	var remoteNames []string
	for _, b := range list {
		if a.branchHidden(g, b) || !match(b) {
			continue
		}
		if !b.Remote {
			local = append(local, b)
			continue
		}
		r, _, _ := strings.Cut(b.Name, "/")
		if remotes[r] == nil {
			remoteNames = append(remoteNames, r)
		}
		remotes[r] = append(remotes[r], b)
	}
	if len(local) > 0 && header("local", L().BranchLocal(), len(local)) {
		for _, b := range local {
			a.branchRow(w, v, b, "local")
		}
	}
	for _, r := range remoteNames {
		if !header("remote:"+r, L().BranchRemoteGroup(r), len(remotes[r])) {
			continue
		}
		for _, b := range remotes[r] {
			a.branchRow(w, v, b, "remote")
		}
	}
	var tags []string
	if a.remoteHost() {
		for _, tag := range g.branches.tags {
			if query == "" || strings.Contains(strings.ToLower(tag), query) {
				tags = append(tags, tag)
			}
		}
		if len(tags) > 0 && header("tags", L().LogTags(), len(tags)) {
			for _, tag := range tags {
				ui.Text(tag).Style(style.FontSize(fsCode), style.Font(monoFont), style.Padding(6, 12, 6, 24))
			}
		}
	}
	if query != "" && len(local) == 0 && len(remoteNames) == 0 && len(tags) == 0 {
		mutedText(L().BranchNoMatch(query), style.Padding(6, 12))
	}
}

// branchRow 是弹窗里的一个分支：当前分支加粗，后面是待推送 / 待拉取的提交数，右侧是跟踪的远端分支，
// 或者它检出在哪个工作区。点开是操作菜单，顺序照 WebStorm。
func (a *app) branchRow(w *workspace, v *filesView, b gitx.Branch, group string) {
	_, p := curPalette()
	g := v.git
	cur, _ := currentBranch(g.branches.list)
	other, inOther := a.branchOtherWorktree(g, b)
	otherWs := a.workspaceAt(other)
	// 左边多缩进一些，分支图标和组标题的文字对齐，一眼看出属于哪一组
	row := ui.Row().Key(group+":"+b.Name).Style(style.Height(sz(28)), style.Padding(0, 12, 0, 24), style.Gap(8), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(b.Name)
	bp := a.branchPop
	keyed := bp != nil && bp.hl == len(bp.rows)
	if bp != nil {
		bp.rows = append(bp.rows, b)
	}
	if keyed && bp.scroll {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
		bp.scroll = false
	}
	if keyed {
		row.Style(style.Background(p.wash), hoverColorTransition)
	} else {
		row.Style(style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition)
	}
	row.Children(func() {
		color := style.Palette.TextMuted
		if b.Current {
			color = style.Palette.Accent
		}
		styledIcon(iconBranch, fsBody, color)
		name := ui.Text(b.Name).Style(style.FontSize(fsCode), style.Font(monoFont), style.SingleLine(true), style.Shrink(1))
		if b.Current {
			name.Style(style.FontWeight(style.Weight(fwMedium)))
		}
		trackBadge(b.Ahead, b.Behind, true)
		ui.Spacer()
		switch {
		case inOther && otherWs != nil:
			mutedText(L().BranchInWorkspace(a.workspaceTitle(L(), otherWs)), style.SingleLine(true), style.Shrink(1))
		case inOther:
			// 不是 posse 建的 worktree（别的工具或命令行建的）：报目录名，悬停看完整路径
			mutedText("worktree · "+filepath.Base(other), style.SingleLine(true), style.Shrink(1)).Tooltip(other)
		case b.Gone:
			mutedText(L().BranchRemoteDeleted(), style.NoShrink(true))
		case b.Upstream != "":
			mutedText(b.Upstream, style.Font(monoFont), style.SingleLine(true), style.Shrink(1))
		}
	})
	st := menuStateByKey(row, "branch:"+group+":"+b.Name)
	row.OnClick(func() {
		st.open = !st.open
		st.reset()
	})
	menuAt(row, st, func(m *popMenu) {
		a.branchMenu(m, w, v, b, cur, other, otherWs, inOther)
		if m.chosen > 0 {
			a.markDirty()
		}
	})
}

// checkoutBranch 是分支弹窗里回车或菜单"检出"：在别的工作区检出着的切到那个工作区，当前分支什么也不做。
func (a *app) checkoutBranch(m locales.Messages, w *workspace, v *filesView, b gitx.Branch) {
	if !a.branchControls() {
		return
	}
	g := v.git
	a.branchPop = nil
	if b.Current {
		return
	}
	other, inOther := "", false
	check := b
	if a.typedFetch() && b.Remote {
		for _, local := range g.branches.list {
			if !local.Remote && local.Name == gitx.LocalOf(b.Name) {
				check = local
			}
		}
	}
	if a.remoteHost() {
		other = check.Worktree
		inOther = other != "" && other != g.identity.Root && other != g.repo
	} else {
		other, inOther = gitx.WorktreeOf(check, g.repo)
	}
	if inOther {
		if ws := a.workspaceAt(other); ws != nil {
			a.selected, a.revealSel = ws.ID, true
		} else {
			a.attachWorktree(m, w, other)
		}
		return
	}
	if a.typedFetch() {
		target := a.gitTarget(w, v, g)
		a.startTargetBranch(m, target, m.BranchCheckout(), branchParams(target, b, rpc.GitBranchCheckout), nil)
		return
	}
	a.guardAgent(m, w, m.BranchCheckout(), func() {
		a.gitDo(m, g, m.BranchCheckout(), func(ctx context.Context, root string) error { return gitx.Checkout(ctx, root, b) })
	})
}

// branchMenu 是一个分支的操作，顺序照 WebStorm。更新、删除的结果在弹窗里看得到，不关弹窗。
func (a *app) branchMenu(m *popMenu, w *workspace, v *filesView, b, cur gitx.Branch, other string, otherWs *workspace, inOther bool) {
	c := ui.Current()
	if a.remoteHost() {
		if a.branchControls() {
			if !b.Current {
				switch {
				case inOther && otherWs != nil:
					if m.Item(L().BranchSwitchToWorkspace(a.workspaceTitle(L(), otherWs))).Chosen() {
						a.checkoutBranch(L(), w, v, b)
					}
				case inOther:
					if m.Item(L().BranchOpenPosse()).Chosen() {
						a.branchPop = nil
						a.attachWorktree(L(), w, other)
					}
				default:
					if m.Item(L().BranchCheckout()).Chosen() {
						a.checkoutBranch(L(), w, v, b)
					}
				}
			}
			if m.Item(L().BranchNewFrom(b.Name)).Icon(iconPlus).Chosen() {
				a.branchPop = nil
				a.askNewBranch(L(), w, v, b.Name, b)
			}
			if !b.Remote && !inOther && m.Item(L().BranchRenameEllipsis()).Chosen() {
				a.branchPop = nil
				a.askRenameBranch(L(), w, v, b)
			}
			del := L().CommonDelete()
			if b.Remote {
				del = L().CommonDeleteEllipsis()
			}
			if !b.Current && !inOther && m.Item(del).Chosen() {
				a.askDeleteBranch(L(), v, b)
			}
		}

		curName := cur.Name
		if curName == "" {
			curName = "HEAD"
		}
		if a.pathsControls() && !b.Current {
			if !b.Remote && !inOther && m.Item(L().BranchCheckoutRebaseOnto(curName)).Chosen() {
				a.integrateBranch(L(), w, v, b, cur, rpc.GitIntegrateCheckoutRebase)
			}
			if m.Item(L().BranchRebaseOnto(curName, b.Name)).Chosen() {
				a.integrateBranch(L(), w, v, b, cur, rpc.GitIntegrateRebase)
			}
			if m.Item(L().BranchMergeInto(b.Name, curName)).Chosen() {
				a.integrateBranch(L(), w, v, b, cur, rpc.GitIntegrateMerge)
			}
		}
		if a.branchControls() && m.Item(L().BranchNewWorkspaceFrom(b.Name)).Chosen() {
			a.branchPop = nil
			a.askWorktreeFrom(L(), w, b.Name)
		}
		if !b.Current && m.Item(L().BranchCompareWith(curName)).Icon(iconDiff).Chosen() {
			a.branchPop = nil
			a.openCompare(w, b.Name, curName, false)
		}
		if m.Item(L().BranchCompareWorkspace()).Chosen() {
			a.branchPop = nil
			a.openCompare(w, b.Name, curName, true)
		}
		if m.Item(L().BranchShowInLog()).Icon(iconGitLog).Chosen() {
			a.branchPop = nil
			a.openLog(w, branchRef(b), "")
		}
		if a.branchControls() && !b.Remote && b.Upstream != "" && !b.Gone && !inOther {
			if act, cancel := branchUpdateItem(m, L(), v.git, b); act {
				if cancel {
					v.git.cancel()
				} else {
					a.updateBranch(L(), v, L().BranchUpdateNamed(b.Name), b)
				}
			}
		}
		if !b.Remote && m.Item(L().PushPreviewTitle()).Icon(iconPush).Chosen() {
			a.branchPop = nil
			a.openPushBranch(w, b.Name)
		}
		return
	}
	lm := L()
	done := func() { a.branchPop = nil }
	curName := cur.Name
	if curName == "" {
		curName = "HEAD"
	}
	if a.branchControls() && !b.Current {
		switch {
		case inOther && otherWs != nil:
			if m.Item(lm.BranchSwitchToWorkspace(a.workspaceTitle(lm, otherWs))).Chosen() {
				done()
				a.selected, a.revealSel = otherWs.ID, true
			}
		case inOther:
			if m.Item(lm.BranchOpenPosse()).Chosen() {
				done()
				a.attachWorktree(L(), w, other)
			}
			if m.Item(lm.BranchRevealWorktree()).Icon(iconFolder).Chosen() {
				done()
				mygo.Shell.ShowItemInFolder(other)
			}
			if m.Item(lm.BranchCopyWorktreePath()).Chosen() {
				done()
				c.WriteClipboard(other)
			}
		default:
			if m.Item(lm.BranchCheckout()).Chosen() {
				a.checkoutBranch(lm, w, v, b)
			}
		}
	}
	if a.branchControls() && m.Item(lm.BranchNewFrom(b.Name)).Icon(iconPlus).Chosen() {
		done()
		a.askNewBranch(lm, w, v, b.Name, b)
	}
	if a.pathsControls() && !b.Current && !b.Remote && !inOther && m.Item(lm.BranchCheckoutRebaseOnto(curName)).Chosen() {
		a.integrateBranch(lm, w, v, b, cur, rpc.GitIntegrateCheckoutRebase)
	}

	if !b.Current {
		m.Separator()
		if m.Item(lm.BranchCompareWith(curName)).Icon(iconDiff).Chosen() {
			done()
			a.openCompare(w, b.Name, curName, false)
		}
		if m.Item(lm.BranchCompareWorkspace()).Chosen() {
			done()
			a.openCompare(w, b.Name, curName, true)
		}
		m.Separator()
		if a.pathsControls() && m.Item(lm.BranchRebaseOnto(curName, b.Name)).Chosen() {
			a.integrateBranch(lm, w, v, b, cur, rpc.GitIntegrateRebase)
		}
		if a.pathsControls() && m.Item(lm.BranchMergeInto(b.Name, curName)).Chosen() {
			a.integrateBranch(lm, w, v, b, cur, rpc.GitIntegrateMerge)
		}
	}
	m.Separator()
	if a.branchControls() && m.Item(lm.BranchNewWorkspaceFrom(b.Name)).Chosen() {
		done()
		a.askWorktreeFrom(lm, w, b.Name)
	}
	m.Separator()
	if m.Item(lm.BranchShowInLog()).Icon(iconGitLog).Chosen() {
		done()
		a.openLog(w, branchRef(b), "")
	}
	if a.branchControls() && !b.Remote && b.Upstream != "" && !b.Gone && !inOther {
		if act, cancel := branchUpdateItem(m, lm, v.git, b); act {
			switch {
			case cancel:
				v.git.cancel()
			case b.Current:
				a.updateBranch(lm, v, lm.BranchUpdate(), b)
			default:
				a.updateBranch(lm, v, lm.BranchUpdateNamed(b.Name), b)
			}
		}
	}
	if !b.Remote && m.Item("Push…").Icon(iconPush).Chosen() {
		done()
		a.openPushBranch(w, b.Name)
	}
	m.Separator()
	if a.branchControls() && !b.Remote && !inOther && m.Item(lm.BranchRenameEllipsis()).Chosen() {
		done()
		a.askRenameBranch(lm, w, v, b)
	}
	// 本地分支直接删、可以恢复，不再弹确认；远端分支要确认
	del := lm.CommonDelete()
	if b.Remote {
		del = lm.CommonDeleteEllipsis()
	}
	if a.branchControls() && !b.Current && !inOther && m.Item(del).Chosen() {
		a.askDeleteBranch(lm, v, b)
	}
}

// branchUpdateItem 是分支菜单里的「更新」。进行中时行首转圈、菜单不关；点正在跑的这一次是取消。
func branchUpdateItem(m *popMenu, l locales.Messages, g *gitState, b gitx.Branch) (act, cancel bool) {
	updating := g.updating(b.Name)
	canCancel := updating && g.busyKind == gitUpdate && g.updateBranch == b.Name && g.cancel != nil
	it := m.Item(l.BranchUpdate()).Icon(iconFetch).Spin(updating).Keep()
	if canCancel {
		it.Keys(l.CommonCancel())
	}
	if !it.Chosen() {
		return false, false
	}
	if updating {
		return canCancel, canCancel
	}
	return true, false
}

// updateBranch 用远端更新分支，做完提示拉到了几个提交。
func (a *app) updateBranch(m locales.Messages, v *filesView, what string, b gitx.Branch) {
	if a.typedFetch() {
		if w := a.workspace(v.wsID); w != nil {
			a.startTargetUpdate(m, w, v, what, b)
		}
		return
	}
	// 回调（确认框、提示、恢复）晚些才执行，那时当前仓库可能已经换了：固定成现在这个
	g := v.git
	run := func() {
		var n int
		a.gitStart(g, gitOp{
			m: m, kind: gitUpdate, what: what, branch: b.Name,
			fn: func(ctx context.Context, root string) error {
				before := gitx.Tip(ctx, root, "refs/heads/"+b.Name)
				err := gitx.Update(ctx, root, b)
				var left *gitx.AutostashLeft
				if err == nil || errors.As(err, &left) {
					n = gitx.Incoming(ctx, root, before, "refs/remotes/"+b.Upstream)
				}
				return err
			},
			done: func() {
				if n == 0 {
					a.notify(m.BranchUpToDate(b.Name), "", nil)
				} else {
					a.notify(m.BranchPulled(b.Name, n), "", nil)
				}
			},
		})
	}
	if w := a.workspace(v.wsID); b.Current && w != nil {
		a.guardAgent(m, w, what, run)
	} else {
		run()
	}
}

// askDeleteBranch 删除分支，照 WebStorm：已经合并的本地分支直接删，提示里可以恢复；没合并的先问一次是否强制删除。
// 远端分支删的是远端上的，别人也拉不到了，先确认。
func (a *app) askDeleteBranch(m locales.Messages, v *filesView, b gitx.Branch) {
	if a.typedFetch() {
		a.deleteTargetBranch(m, v, b)
		return
	}
	// 回调（确认框、提示、恢复）晚些才执行，那时当前仓库可能已经换了：固定成现在这个
	g := v.git
	if b.Remote {
		a.confirm(m.BranchDeleteRemoteConfirm(b.Name), m.BranchDeleteRemoteBody(), m.CommonDelete(), func() {
			a.update(func() {
				a.gitDo(m, g, m.BranchDeleteRemote(), func(ctx context.Context, root string) error { return gitx.DeleteRemoteBranch(ctx, root, b.Name) })
			})
		})
		return
	}
	var tip string
	deleted := func() {
		a.notify(m.BranchDeleted(b.Name), m.CommonRestore(), func() {
			a.gitDo(m, g, m.BranchRestore(), func(ctx context.Context, root string) error { return gitx.CreateBranch(ctx, root, b.Name, tip, false) })
		})
	}
	var unmerged bool
	a.gitDoThen(m, g, m.BranchDelete(), func(ctx context.Context, root string) error {
		tip = gitx.Tip(ctx, root, "refs/heads/"+b.Name)
		err := gitx.DeleteLocalBranch(ctx, root, b.Name, false)
		if gitx.NotMerged(err) {
			unmerged = true
			return nil
		}
		return err
	}, func() {
		if !unmerged {
			deleted()
			return
		}
		a.confirm(m.BranchUnmergedTitle(b.Name), m.BranchUnmergedBody(), m.BranchForceDelete(), func() {
			a.update(func() {
				a.gitDoThen(m, g, m.BranchForceDeleteOperation(), func(ctx context.Context, root string) error { return gitx.DeleteLocalBranch(ctx, root, b.Name, true) }, deleted)
			})
		})
	})
}

func (a *app) askNewBranch(m locales.Messages, w *workspace, v *filesView, from string, source ...gitx.Branch) {
	if a.typedFetch() {
		a.askTargetNewBranch(m, w, v, from, source...)
		return
	}
	// 回调（确认框、提示、恢复）晚些才执行，那时当前仓库可能已经换了：固定成现在这个
	g := v.git
	title := m.BranchNew()
	if from != "" {
		title = m.BranchNewFromTitle(from)
	}
	a.prompt(promptReq{title: title, placeholder: m.BranchName(), verb: m.CommonNew(), check: m.BranchCheckoutNew(), checked: true, do: func(name string, checkout bool) {
		run := func() {
			a.gitDo(m, g, m.BranchNew(), func(ctx context.Context, root string) error {
				return gitx.CreateBranch(ctx, root, name, from, checkout)
			})
		}
		if checkout {
			a.guardAgent(m, w, m.BranchSwitch(), run)
		} else {
			run()
		}
	}})
}

// askWorktreeFrom 是 WebStorm 的 New Worktree：在 posse 里新建一个 worktree 工作区，分支从 base 分出去。
func (a *app) askWorktreeFrom(m locales.Messages, w *workspace, base string) {
	if !a.branchControls() {
		return
	}
	r := a.request()
	if !r.canWrite() {
		return
	}
	params := map[string]any{"project": w.Project, "mode": "worktree", "base": base}
	// 分支是当前仓库的：不是项目目录那个仓库时（多仓库目录、嵌套仓库），只给这一个仓库建 worktree
	if v := a.files[w.ID]; v != nil && v.git.repo != v.root && (v.realRoot == "" || v.git.repo != v.realRoot) {
		if rel, ok := repoRel(v, v.git); ok {
			params["repos"] = []string{rel}
		}
	}
	a.prompt(promptReq{title: m.BranchNewWorkspaceTitle(base), placeholder: m.BranchWorkspaceName(), verb: m.CommonNew(), do: func(name string, _ bool) {
		if !r.canWrite() {
			return
		}
		params["name"] = name
		go r.createWorkspace(m, params)
	}})
}

// attachWorktree 把不是 posse 建的 worktree 加成项目的工作区并切过去，名字取目录名。
// 常驻进程把它记成 folder：删工作区只删记录，不碰别人建的目录和分支。
func (a *app) attachWorktree(m locales.Messages, w *workspace, dir string) {
	if !a.branchControls() {
		return
	}
	r := a.request()
	if !r.canWrite() {
		return
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|~^`, r) {
			return '-'
		}
		return r
	}, filepath.Base(dir))
	name = strings.TrimLeft(name, "-.")
	if name == "" || name == "main" {
		name = "worktree"
	}
	taken := map[string]bool{}
	for _, x := range a.byProject[w.ProjectID] {
		taken[x.Name] = true
	}
	for i, base := 2, name; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	go r.createWorkspace(m, map[string]any{"project": w.Project, "name": name, "mode": "attach", "path": dir})
}

// workspaceAt 找目录正好是 dir 的工作区（比较时解析符号链接）。
func (a *app) workspaceAt(dir string) *workspace {
	if dir == "" {
		return nil
	}
	if a.remoteHost() {
		for i := range a.workspaces {
			w := &a.workspaces[i]
			if filepath.Clean(w.Path) == dir {
				return w
			}
			if v := a.files[w.ID]; v != nil && v.realRoot == dir {
				return w
			}
		}
		return nil
	}
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	want := real(dir)
	for i := range a.workspaces {
		if real(a.workspaces[i].Path) == want {
			return &a.workspaces[i]
		}
	}
	return nil
}

// guardAgent 在会改动工作目录的操作之前，看工作区里有没有 agent 正在工作，有就先问。
func (a *app) guardAgent(m locales.Messages, w *workspace, what string, fn func()) {
	for _, t := range w.Terminals {
		if t.Running && t.AgentState != nil && t.AgentState.Status == agent.StatusWorking {
			a.confirm(m.BranchAgentWorkingTitle(agentTitle(t.Agent)), m.BranchAgentWorkingBody(what), m.GitOperationAnyway(what), func() {
				a.update(fn)
			})
			return
		}
	}
	fn()
}

// --- 输入框对话框

type promptReq struct {
	title, body, placeholder, initial, verb string
	check                                   string // 非空时多一个勾选项
	checked                                 bool
	multiline                               bool // 多行输入（提交信息）
	optional                                bool // 可以留空（储藏的说明）
	do                                      func(value string, checked bool)
}

type promptState struct {
	promptReq
	value string
}

func (a *app) prompt(r promptReq) {
	a.promptDlg = &promptState{promptReq: r, value: r.initial}
}

func (a *app) promptDialog() {
	p := a.promptDlg
	if p == nil {
		return
	}
	openSig := ui.NewSignal(true)
	ui.Watch(openSig.Get, func(v, _ bool) {
		if !v && a.promptDlg == p {
			a.promptDlg = nil
			a.markDirty()
		}
	})
	submit := func() {
		if v := strings.TrimSpace(p.value); v != "" || p.optional {
			a.promptDlg = nil
			a.markDirty()
			p.do(v, p.checked)
		}
	}
	ui.Dialog(openSig, func(_ ui.Element) {
		ui.Column().Style(style.Width(360), style.Gap(12)).Children(func() {
			titleText(p.title, fsTitle)
			if p.body != "" {
				bodyText(p.body, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			}
			if p.multiline {
				in := fieldArea(&p.value, p.placeholder, 106)
				in.AutoFocus()
				in.Label(p.title).Style(style.FontSize(fsBody))
			} else {
				in := fieldInput(&p.value, p.placeholder)
				in.AutoFocus()
				in.OnSubmit(submit)
			}
			if p.check != "" {
				ui.Checkbox(ptrSignal(&p.checked, a.markDirty), p.check)
			}
			dialogFooter(L().CommonCancel(), func() {
				a.promptDlg = nil
				a.markDirty()
			}, func() {
				pressable(accentButton(p.verb)).OnClick(submit)
			})
		})
	})
}
