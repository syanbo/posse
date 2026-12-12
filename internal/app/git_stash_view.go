package app

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
// stashDetailView 是储藏分页下方展开的选中储藏改动清单（照 IDEA Stash 面板）：
// 列出该储藏里的已跟踪改动和未跟踪文件（stash^3），点文件在 diff 标签对比。
type stashDetailView struct {
	repo            string
	stash           gitx.Stash
	read            gitRead
	loading         bool
	loaded          bool
	err             string
	base            string // stash^1
	untrackedRev    string // stash^3（含未跟踪文件时非空）
	tracked         []gitx.FileChange
	untracked       []gitx.FileChange
	folded          map[string]bool
	untrackedFolded map[string]bool
	untrackedClosed bool
	focusFiles      bool // 回车后在下栏列表本帧建好时再交焦点
	list            ui.ListState
}

func (sd *stashDetailView) totalFiles() int {
	return len(sd.tracked) + len(sd.untracked)
}

func (sd *stashDetailView) diffLabel() string {
	if sd.stash.Ref != "" {
		return sd.stash.Ref
	}
	return sd.stash.Hash[:min(7, len(sd.stash.Hash))]
}

func (sd *stashDetailView) diffSpecs() []diffSpec {
	label := sd.diffLabel()
	specs := make([]diffSpec, 0, sd.totalFiles())
	for _, f := range sd.tracked {
		old := sd.base
		if f.Status == 'A' {
			old = ""
		}
		specs = append(specs, diffSpec{
			root:       sd.repo,
			rel:        f.Path,
			orig:       f.Orig,
			oldRev:     old,
			newRev:     sd.stash.Hash,
			newMissing: f.Status == 'D',
			stashHash:  sd.stash.Hash,
			label:      label,
		})
	}
	for _, f := range sd.untracked {
		specs = append(specs, diffSpec{
			root:      sd.repo,
			rel:       f.Path,
			oldRev:    "",
			newRev:    sd.untrackedRev,
			stashHash: sd.stash.Hash,
			label:     label,
		})
	}
	return specs
}

const (
	stashRowDir uint8 = iota
	stashRowFile
	stashRowUntrackedHeader
)

type stashDisplayRow struct {
	kind      uint8
	untracked bool
	path      string
	name      string
	depth     int
	count     int
	file      gitx.FileChange
	specIdx   int
}

func stashTreePaths(files []gitx.FileChange) []string {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	return paths
}

func stashDisplayRows(sd *stashDetailView) []stashDisplayRow {
	if sd.folded == nil {
		sd.folded = map[string]bool{}
	}
	if sd.untrackedFolded == nil {
		sd.untrackedFolded = map[string]bool{}
	}
	var rows []stashDisplayRow
	if len(sd.tracked) > 0 {
		for _, t := range changeTree(stashTreePaths(sd.tracked), sd.folded) {
			if t.dir {
				rows = append(rows, stashDisplayRow{kind: stashRowDir, path: t.path, name: t.name, depth: t.depth, count: len(t.files)})
			} else {
				rows = append(rows, stashDisplayRow{kind: stashRowFile, path: t.path, name: t.name, depth: t.depth, file: sd.tracked[t.entry], specIdx: t.entry})
			}
		}
	}
	if len(sd.untracked) > 0 {
		rows = append(rows, stashDisplayRow{kind: stashRowUntrackedHeader, untracked: true, path: ":untracked:", count: len(sd.untracked)})
		if !sd.untrackedClosed {
			baseIdx := len(sd.tracked)
			for _, t := range changeTree(stashTreePaths(sd.untracked), sd.untrackedFolded) {
				if t.dir {
					rows = append(rows, stashDisplayRow{kind: stashRowDir, untracked: true, path: t.path, name: t.name, depth: t.depth + 1, count: len(t.files)})
				} else {
					rows = append(rows, stashDisplayRow{kind: stashRowFile, untracked: true, path: t.path, name: t.name, depth: t.depth + 1, file: sd.untracked[t.entry], specIdx: baseIdx + t.entry})
				}
			}
		}
	}
	return rows
}

func stashAllDirs(sd *stashDetailView) (trackedDirs, untrackedDirs []string) {
	if len(sd.tracked) > 0 {
		for _, t := range changeTree(stashTreePaths(sd.tracked), nil) {
			if t.dir {
				trackedDirs = append(trackedDirs, t.path)
			}
		}
	}
	if len(sd.untracked) > 0 {
		for _, t := range changeTree(stashTreePaths(sd.untracked), nil) {
			if t.dir {
				untrackedDirs = append(untrackedDirs, t.path)
			}
		}
	}
	return trackedDirs, untrackedDirs
}

// stashUseTarget 报告当前储藏详情与 diff 读取是否经目标 daemon（远端，或已有桌面身份的本机窗口）。
func (a *app) stashUseTarget(v *filesView, g *gitState) bool {
	if a.remoteHost() {
		return true
	}
	return a.targetGitReady() && v != nil && g != nil && g.identity.Root != ""
}

// selectStash 选中一条储藏并在下方加载它的改动文件列表；同一 OID 已加载时复用内容、仅刷新行身份。
func (a *app) selectStash(v *filesView, g *gitState, s gitx.Stash) {
	if cur := v.ch.stash; cur != nil && cur.repo == g.repo && cur.stash.Hash == s.Hash {
		cur.stash = s
		if cur.loaded || cur.loading {
			return
		}
	}
	if a.stashUseTarget(v, g) {
		a.loadTargetStashDetail(v, g, s)
		return
	}
	v.ch.clearStash()
	sd := &stashDetailView{
		repo:            g.repo,
		stash:           s,
		loading:         true,
		folded:          map[string]bool{},
		untrackedFolded: map[string]bool{},
	}
	v.ch.stash = sd
	sd.read.stop()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	sd.read.cancel = cancel
	seq := sd.read.seq
	root, hash := g.repo, s.Hash
	go func() {
		defer cancel()
		detail, err := gitx.StashFiles(ctx, root, hash)
		a.update(func() {
			if sd.read.seq != seq || v.ch.stash != sd || v.git != g {
				return
			}
			sd.loading = false
			if err != nil {
				sd.err = errtext.Text(err)
				return
			}
			sd.loaded = true
			sd.base = detail.Base
			sd.untrackedRev = detail.UntrackedRev
			sd.tracked = detail.Tracked
			sd.untracked = detail.Untracked
		})
	}()
}

// loadTargetStashDetail 经目标 daemon 的 git.commitFiles 读储藏的已跟踪和未跟踪改动（stash^3）。
func (a *app) loadTargetStashDetail(v *filesView, g *gitState, s gitx.Stash) {
	if a.remoteHost() {
		if !a.targetGitSession(v) {
			return
		}
	} else if !a.targetGitReady() || a.files[v.wsID] != v {
		return
	}
	if v.repoAt(g.repo) != g || g.repo == "" {
		return
	}
	v.ch.clearStash()
	sd := &stashDetailView{
		repo:            g.repo,
		stash:           s,
		loading:         true,
		folded:          map[string]bool{},
		untrackedFolded: map[string]bool{},
	}
	v.ch.stash = sd
	r, root, identity, hash := a.request(), g.repo, g.identity, s.Hash
	ctx, seq := sd.read.start(r)
	cancel := sd.read.cancel
	go func() {
		defer cancel()
		out, err := r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: root, Expected: identity, Hash: hash})
		var untrackedRev string
		var untracked []gitx.FileChange
		var out3 rpc.GitCommitFilesResult
		if err == nil && len(out.Commit.Parents) >= 3 {
			untrackedRev = out.Commit.Parents[2]
			out3, err = r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: root, Expected: identity, Hash: untrackedRev})
			if err == nil {
				untracked = out3.Files
			}
		}
		a.update(func() {
			if sd.read.seq != seq {
				return
			}
			sd.loading = false
			if !a.targetGitCurrent(r, v) || v.repoAt(root) != g || v.git != g || g.identity != identity || v.ch.stash != sd {
				return
			}
			if err != nil {
				sd.err = errtext.Text(err)
				return
			}
			if !a.targetGitIdentity(g, out.Identity) {
				return
			}
			if untrackedRev != "" && !a.targetGitIdentity(g, out3.Identity) {
				return
			}
			sd.loaded = true
			sd.base = out.DiffBase
			sd.untrackedRev = untrackedRev
			sd.tracked = out.Files
			sd.untracked = untracked
		})
	}()
}

// stashSplit 是储藏分页上方列表占上下两栏的比例。
func (a *app) stashSplit() float32 {
	if s := a.state.StashSplit; s > 0 && s < 1 {
		return s
	}
	return 0.5
}

// stashGrip 是储藏列表与下方改动面板之间的分隔条，上下拖调比例，松手写 ui.json。
func (a *app) stashGrip(total float32) {
	c := ui.Current()
	t := c.Theme()
	a.stashGripDrawn = true
	const gripH = 5
	grip := ui.Box().Key("stash-grip").Style(style.Height(gripH), style.NoShrink(true), style.Cursor(style.CursorResizeNS))
	// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
	if _, dy, held := grip.Dragged(); held && total > gripH {
		room := total - gripH
		least := min((sz(30)+sz(28)+8)/room, 0.5)
		a.state.StashSplit = min(max(a.stashSplit()+dy/room, least), 1-least)
		a.resizingStash = true
	} else if a.resizingStash && !held {
		a.resizingStash = false
		a.saveState()
	}
	line, h := colors(t).line, float32(hairline)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if grip.Hovered() || a.resizingStash {
		line, h = style.Palette.Accent, 2
	}
	grip.Draw(func(pt *ui.Painter, r ui.Rect) {
		pt.Fill(ui.Rect{X: r.X, Y: r.Y + (r.H-h)/2, W: r.W, H: h}, line, 0)
	})
}

// matchSelectedStash 在最新储藏列表里找当前选中的条目：先精确匹配 Hash+Ref（区分 git stash store 产生的同 OID 条目），
// 未命中且该 Hash 在列表里唯一时跟踪其顺移后的新 Ref。
func matchSelectedStash(stashes []changeRow, sel gitx.Stash) (int, bool) {
	if idx := slices.IndexFunc(stashes, func(r changeRow) bool {
		return r.stash.Hash == sel.Hash && r.stash.Ref == sel.Ref
	}); idx >= 0 {
		return idx, true
	}
	match, count := -1, 0
	for i, r := range stashes {
		if r.stash.Hash == sel.Hash {
			match = i
			count++
		}
	}
	if count == 1 {
		return match, true
	}
	return -1, false
}

// stashTabView 画储藏分页：上面是储藏列表，选中一条时下面分栏显示这条储藏改的文件。
func (a *app) stashTabView(w *workspace, v *filesView, g *gitState, stashes []changeRow) {
	ch := &v.ch
	if len(stashes) == 0 {
		ch.clearStash()
		ui.Column().Style(style.Grow(1)).Children(func() {
			ui.Text(L().GitNoStashes()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16))
		})
		return
	}
	// 仓库切换或选中的储藏被弹出/删除后收起下方改动面板；Ref 唯一顺移时保持跟踪。
	if ch.stash != nil {
		if ch.stash.repo != g.repo {
			ch.clearStash()
		} else if idx, ok := matchSelectedStash(stashes, ch.stash.stash); !ok {
			ch.clearStash()
		} else {
			ch.stash.stash = stashes[idx].stash
		}
	}
	sd := ch.stash
	panes := ui.Column().Key("stash-panes").Style(style.Grow(1), style.Shrink(1))
	panes.Children(func() {
		top := ui.Column().Key("stash-top").Style(style.Shrink(1))
		if sd != nil {
			// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
			top.Height(0).Grow(a.stashSplit())
		} else {
			// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
			top.Grow(1)
		}
		top.Children(func() {
			ch.stashLst.Key = func(i int) any {
				r := stashes[i]
				return [2]any{r.g.repo, r.stash.Hash + ":" + r.stash.Ref}
			}
			// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
			ui.List(&ch.stashLst, len(stashes), func(i int) { a.stashRow(v, g, stashes[i].stash) }).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
			a.stashListKeys(w, v, g, stashes)
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if sd != nil {
			a.stashGrip(panes.Bounds().H)
			// TODO(mygo 1.0): .Grow(1 - a.stashSplit()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Grow(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Key("stash-detail").Style(style.Height(0), style.Grow(1-a.stashSplit()), style.Shrink(1)).Children(func() {
				a.stashDetailPane(w, v, g, sd)
			})
		}
	})
}

func (a *app) stashListKeys(w *workspace, v *filesView, g *gitState, stashes []changeRow) {
	list := &v.ch.stashLst
	if len(stashes) == 0 {
		return
	}
	cur := -1
	if v.ch.stash != nil {
		if idx, ok := matchSelectedStash(stashes, v.ch.stash.stash); ok {
			cur = idx
		}
	}
	step := 0
	switch {
	case list.Shortcut(0, ui.KeyDown):
		step = 1
	case list.Shortcut(0, ui.KeyUp):
		step = -1
	case list.Shortcut(0, ui.KeyEscape):
		if v.ch.stash != nil {
			v.ch.clearStash()
		}
		return
	case list.Shortcut(0, ui.KeyEnter):
		if sd := v.ch.stash; sd != nil && sd.loaded {
			if specs := sd.diffSpecs(); len(specs) > 0 {
				a.openDiff(w, specs[0], specs, true)
				// 下方文件列表在本帧后面才构建，延到建完后消费焦点请求
				sd.focusFiles = true
			}
		} else if cur >= 0 {
			a.selectStash(v, g, stashes[cur].stash)
		}
		return
	}
	if step == 0 {
		return
	}
	j := cur + step
	if cur < 0 {
		j = 0
	}
	if j >= 0 && j < len(stashes) {
		a.selectStash(v, g, stashes[j].stash)
		list.ScrollIntoView(j)
		list.Focus()
	}
}

func (a *app) stashDetailPane(w *workspace, v *filesView, g *gitState, sd *stashDetailView) {
	lm := L()
	specs := sd.diffSpecs()
	trackedDirs, untrackedDirs := stashAllDirs(sd)
	canToggleTree := len(trackedDirs) > 0 || len(untrackedDirs) > 0 || (len(sd.tracked) > 0 && len(sd.untracked) > 0)

	ui.Row().Key("stash-detail-bar").Style(style.Height(sz(30)), style.NoShrink(true), style.Padding(0, 6, 0, 12), style.Gap(4), style.Align(style.Center)).Children(func() {
		ui.Text(stashTitle(sd.stash.Message)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1)).Tooltip(sd.stash.Message)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if sd.loaded {
			ui.Text(fmt.Sprint(sd.totalFiles())).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		}
		ui.Spacer()
		if sd.loaded && len(specs) > 0 {
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			pressable(iconButtonSized(iconDiff, lm.GitShowDiff(), compactBox(), smallIcon())).OnClick(func() {
				idx := 0
				if v.cur != nil {
					if i := slices.IndexFunc(specs, func(s diffSpec) bool { return v.cur.path == diffKey(s.abs(), s) }); i >= 0 {
						idx = i
					}
				}
				a.openDiff(w, specs[idx], specs, true)
			})
		}
		if sd.loaded && canToggleTree {
			// TODO(mygo 1.0): this handler changes sd.untrackedClosed, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			pressable(iconButtonSized(iconDown, lm.GitExpandAll(), compactBox(), smallIcon())).OnClick(func() {
				clear(sd.folded)
				clear(sd.untrackedFolded)
				sd.untrackedClosed = false
			})
			// TODO(mygo 1.0): this handler changes sd.folded, sd.untrackedFolded, sd.folded[d], sd.untrackedFolded[d], which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			pressable(iconButtonSized(iconUp, lm.GitCollapseAll(), compactBox(), smallIcon())).OnClick(func() {
				if sd.folded == nil {
					sd.folded = map[string]bool{}
				}
				if sd.untrackedFolded == nil {
					sd.untrackedFolded = map[string]bool{}
				}
				for _, d := range trackedDirs {
					sd.folded[d] = true
				}
				for _, d := range untrackedDirs {
					sd.untrackedFolded[d] = true
				}
				if len(sd.tracked) > 0 && len(sd.untracked) > 0 {
					sd.untrackedClosed = true
				}
			})
		}
		// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
		pressable(iconButtonSized(iconClose, lm.CommonClose(), compactBox(), smallIcon())).OnClick(func() {
			v.ch.clearStash()
		})
	})

	// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	switch {
	case sd.err != "":
		ui.Column().Style(style.Padding(8, 12), style.Gap(6)).Children(func() {
			ui.Text(sd.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if !sd.loading && pressable(textButton(lm.CommonRefresh())).Clicked() {
				sd.err = ""
				a.selectStash(v, g, sd.stash)
			}
		})
		return
	case !sd.loaded:
		ui.Text(lm.CommonLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(8, 12))
		return
	case sd.totalFiles() == 0:
		ui.Text(lm.GitNoChanges()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(8, 12))
		return
	}

	rows := stashDisplayRows(sd)
	sd.list.Key = func(i int) any {
		r := rows[i]
		return [3]any{r.kind, r.untracked, r.path}
	}
	// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
	ui.List(&sd.list, len(rows), func(i int) {
		a.stashDetailRow(w, v, g, sd, rows[i], specs)
	}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
	if sd.focusFiles && sd.list.Focus() {
		sd.focusFiles = false
	}
	a.stashFilesKeys(w, v, sd, rows, specs)
}

func (a *app) stashDetailRow(w *workspace, v *filesView, g *gitState, sd *stashDetailView, r stashDisplayRow, specs []diffSpec) {
	c := ui.Current()
	lm := L()
	switch r.kind {
	case stashRowUntrackedHeader:
		title := lm.GitUnversioned()
		row := ui.Row().Key("stash-untracked-head").Style(style.Height(sz(26)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 4), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(title)
		selectedBg(row, false)
		row.Children(func() {
			turn := float32(90)
			if sd.untrackedClosed {
				turn = 0
			}
			ui.Box().Style(style.Width(miniBox()), style.Height(miniBox()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				chev := ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
				// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.NewAnimated) or animate the element's style with ui.Animate(…) (see docs/ui/migration.md#animation)
				chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
			})
			ui.Text(title).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
			ui.Text(fmt.Sprint(r.count)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		})
		// TODO(mygo 1.0): this handler changes sd.untrackedClosed, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		row.OnClick(func() {
			sd.untrackedClosed = !sd.untrackedClosed
		})
		return

	case stashRowDir:
		folded := sd.folded
		if r.untracked {
			folded = sd.untrackedFolded
		}
		// TODO(mygo 1.0): .Padding(4 + float32(r.depth)*treeIndent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		row := ui.Row().Key(fmt.Sprint("dir:", r.untracked, ":", r.path)).Style(style.Height(sz(26)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 4+float32(r.depth)*treeIndent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(r.path)
		selectedBg(row, false)
		row.Children(func() {
			turn := float32(90)
			if folded[r.path] {
				turn = 0
			}
			ui.Box().Style(style.Width(miniBox()), style.Height(miniBox()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				chev := ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
			})
			treeDirLabel(r.name, r.count, r.path)
		})
		// TODO(mygo 1.0): this handler changes folded[r.path], which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		row.OnClick(func() {
			folded[r.path] = !folded[r.path]
		})
		return
	}

	f := r.file
	spec := specs[r.specIdx]
	key := diffKey(spec.abs(), spec)
	selected := v.cur != nil && v.cur.path == key
	// TODO(mygo 1.0): .Padding(4 + float32(r.depth)*treeIndent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	row := ui.Row().Key(fmt.Sprint("file:", r.untracked, ":", f.Path)).Style(style.Height(sz(26)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 4+float32(r.depth)*treeIndent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(f.Path)
	selectedBg(row, selected)
	color := letterColor(f.Status)
	row.Children(func() {
		ui.Box().Style(style.Width(miniBox()), style.NoShrink(true))
		changeGlyph(r.name, false, f.Status == 'D')
		// TODO(mygo 1.0): .TextColor(color) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		name := ui.Text(r.name).Style(style.FontSize(fsBody), style.SingleLine(true), style.Shrink(1), style.TextColor(color)).Tooltip(gitStatusTooltip(lm, f.Status, f.Orig, f.Path, true))
		if f.Status == 'D' {
			// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Strikethrough is an attribute now: put s.Strikethrough(true) in the element's Style, given a signal or a function of the state
			name.Strikethrough().TextColor(style.Palette.TextMuted)
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if origin := gitRenameOrigin(lm, f.Orig, f.Path); origin != "" {
			ui.Text(origin).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.MinWidth(sz(48)), style.Shrink(2)).Tooltip(gitRenamePath(f.Orig, f.Path))
		}
	})
	row.OnClick(func() {
		a.openDiff(w, spec, specs, true)
		sd.list.Focus()
	})
	contextMenu(row, func(m *popMenu) {
		if m.Item(lm.GitShowDiff()).Chosen() {
			a.openDiff(w, spec, specs, true)
		}
		if !r.untracked && f.Status != 'D' && m.Item(lm.GitOpenFile()).Chosen() {
			a.openFile(w, g.absPath(f.Path), 0, [2]int{})
		}
		m.Separator()
		if m.Item(lm.CommonCopyPath()).Chosen() {
			c.WriteClipboard(g.absPath(f.Path))
		}
	})
}

func (a *app) stashFilesKeys(w *workspace, v *filesView, sd *stashDetailView, rows []stashDisplayRow, specs []diffSpec) {
	list := &sd.list
	var order []int
	cur := -1
	for i, r := range rows {
		if r.kind != stashRowFile {
			continue
		}
		spec := specs[r.specIdx]
		if v.cur != nil && v.cur.path == diffKey(spec.abs(), spec) {
			cur = len(order)
		}
		order = append(order, i)
	}
	if len(order) == 0 {
		return
	}
	switch {
	case list.Shortcut(0, ui.KeyDown):
		j := cur + 1
		if cur < 0 {
			j = 0
		}
		if j < len(order) {
			r := rows[order[j]]
			a.openDiff(w, specs[r.specIdx], specs, true)
			list.ScrollIntoView(order[j])
			list.Focus()
		}
	case list.Shortcut(0, ui.KeyUp):
		j := cur - 1
		if cur < 0 {
			j = len(order) - 1
		}
		if j >= 0 {
			r := rows[order[j]]
			a.openDiff(w, specs[r.specIdx], specs, true)
			list.ScrollIntoView(order[j])
			list.Focus()
		}
	case list.Shortcut(0, ui.KeyLeft):
		v.ch.stashLst.Focus()
	}
}
