package app

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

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
func (a *app) stashGrip(c *ui.Context, total float32) {
	t := c.Theme()
	a.stashGripDrawn = true
	const gripH = 5
	grip := ui.Box(c.Key("stash-grip")).Height(gripH).Shrink(0).Cursor(ui.CursorResizeNS)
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
	if grip.Hovered() || a.resizingStash {
		line, h = t.Accent, 2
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
func (a *app) stashTabView(c *ui.Context, w *workspace, v *filesView, g *gitState, stashes []changeRow) {
	t := c.Theme()
	ch := &v.ch
	if len(stashes) == 0 {
		ch.clearStash()
		ui.Column(c).Grow(1).Children(func() {
			ui.Text(c, L(c).GitNoStashes()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 16)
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
	panes := ui.Column(c.Key("stash-panes")).Grow(1).Shrink(1)
	panes.Children(func() {
		top := ui.Column(c.Key("stash-top")).Shrink(1)
		if sd != nil {
			top.Height(0).Grow(a.stashSplit())
		} else {
			top.Grow(1)
		}
		top.Children(func() {
			ch.stashLst.Key = func(i int) any {
				r := stashes[i]
				return [2]any{r.g.repo, r.stash.Hash + ":" + r.stash.Ref}
			}
			ui.List(c, &ch.stashLst, len(stashes), func(i int) { a.stashRow(c, v, g, stashes[i].stash) }).Grow(1).Padding(0, 0, 8, 0)
			a.stashListKeys(c, w, v, g, stashes)
		})
		if sd != nil {
			a.stashGrip(c, panes.Bounds().H)
			ui.Column(c.Key("stash-detail")).Height(0).Grow(1 - a.stashSplit()).Shrink(1).Children(func() {
				a.stashDetailPane(c, w, v, g, sd)
			})
		}
	})
}

func (a *app) stashListKeys(c *ui.Context, w *workspace, v *filesView, g *gitState, stashes []changeRow) {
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
	case list.Shortcut(c, 0, ui.KeyDown):
		step = 1
	case list.Shortcut(c, 0, ui.KeyUp):
		step = -1
	case list.Shortcut(c, 0, ui.KeyEscape):
		if v.ch.stash != nil {
			v.ch.clearStash()
		}
		return
	case list.Shortcut(c, 0, ui.KeyEnter):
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
		list.Focus(c)
	}
}

func (a *app) stashDetailPane(c *ui.Context, w *workspace, v *filesView, g *gitState, sd *stashDetailView) {
	t := c.Theme()
	lm := L(c)
	specs := sd.diffSpecs()
	trackedDirs, untrackedDirs := stashAllDirs(sd)
	canToggleTree := len(trackedDirs) > 0 || len(untrackedDirs) > 0 || (len(sd.tracked) > 0 && len(sd.untracked) > 0)

	ui.Row(c.Key("stash-detail-bar")).Height(sz(30)).Shrink(0).Padding(0, 6, 0, 12).Gap(4).AlignItems(ui.Center).Children(func() {
		ui.Text(c, stashTitle(sd.stash.Message)).FontSize(fsSmall).FontWeight(fwMedium).SingleLine().Shrink(1).Tooltip(sd.stash.Message)
		if sd.loaded {
			ui.Text(c, fmt.Sprint(sd.totalFiles())).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Shrink(0)
		}
		ui.Spacer(c)
		if sd.loaded && len(specs) > 0 {
			if pressable(iconButtonSized(c.Key("stash-diff"), iconDiff, lm.GitShowDiff(), compactBox(), smallIcon())).Clicked() {
				idx := 0
				if v.cur != nil {
					if i := slices.IndexFunc(specs, func(s diffSpec) bool { return v.cur.path == diffKey(s.abs(), s) }); i >= 0 {
						idx = i
					}
				}
				a.openDiff(w, specs[idx], specs, true)
			}
		}
		if sd.loaded && canToggleTree {
			if pressable(iconButtonSized(c.Key("stash-expand"), iconDown, lm.GitExpandAll(), compactBox(), smallIcon())).Clicked() {
				clear(sd.folded)
				clear(sd.untrackedFolded)
				sd.untrackedClosed = false
			}
			if pressable(iconButtonSized(c.Key("stash-collapse"), iconUp, lm.GitCollapseAll(), compactBox(), smallIcon())).Clicked() {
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
			}
		}
		if pressable(iconButtonSized(c.Key("stash-close"), iconClose, lm.CommonClose(), compactBox(), smallIcon())).Clicked() {
			v.ch.clearStash()
		}
	})

	switch {
	case sd.err != "":
		ui.Column(c).Padding(8, 12).Gap(6).Children(func() {
			ui.Text(c, sd.err).FontSize(fsSmall).TextColor(t.Danger)
			if !sd.loading && pressable(textButton(c, lm.CommonRefresh())).Clicked() {
				sd.err = ""
				a.selectStash(v, g, sd.stash)
			}
		})
		return
	case !sd.loaded:
		ui.Text(c, lm.CommonLoading()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(8, 12)
		return
	case sd.totalFiles() == 0:
		ui.Text(c, lm.GitNoChanges()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(8, 12)
		return
	}

	rows := stashDisplayRows(sd)
	sd.list.Key = func(i int) any {
		r := rows[i]
		return [3]any{r.kind, r.untracked, r.path}
	}
	ui.List(c, &sd.list, len(rows), func(i int) {
		a.stashDetailRow(c, w, v, g, sd, rows[i], specs)
	}).Grow(1).Padding(0, 0, 8, 0)
	if sd.focusFiles && sd.list.Focus(c) {
		sd.focusFiles = false
	}
	a.stashFilesKeys(c, w, v, sd, rows, specs)
}

func (a *app) stashDetailRow(c *ui.Context, w *workspace, v *filesView, g *gitState, sd *stashDetailView, r stashDisplayRow, specs []diffSpec) {
	t := c.Theme()
	lm := L(c)
	switch r.kind {
	case stashRowUntrackedHeader:
		title := lm.GitUnversioned()
		row := ui.Row(c.Key("stash-untracked-head")).Height(sz(26)).Margin(2, 6, 0, 6).Padding(0, 8, 0, 4).Gap(6).Radius(rRow).
			AlignItems(ui.Center).Role(ui.RoleButton).Label(title)
		selectedBg(c, row, false)
		row.Children(func() {
			turn := float32(90)
			if sd.untrackedClosed {
				turn = 0
			}
			ui.Box(c).Size(miniBox(), miniBox()).Center().Shrink(0).Children(func() {
				chev := ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(t.TextMuted)
				chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
			})
			ui.Text(c, title).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).SingleLine().Shrink(1)
			ui.Text(c, fmt.Sprint(r.count)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Shrink(0)
		})
		if row.Clicked() {
			sd.untrackedClosed = !sd.untrackedClosed
		}
		return

	case stashRowDir:
		folded := sd.folded
		if r.untracked {
			folded = sd.untrackedFolded
		}
		row := ui.Row(c.Key(fmt.Sprint("dir:", r.untracked, ":", r.path))).Height(sz(26)).Margin(2, 6, 0, 6).Padding(0, 8, 0, 4+float32(r.depth)*treeIndent).Gap(6).Radius(rRow).
			AlignItems(ui.Center).Role(ui.RoleButton).Label(r.path)
		selectedBg(c, row, false)
		row.Children(func() {
			turn := float32(90)
			if folded[r.path] {
				turn = 0
			}
			ui.Box(c).Size(miniBox(), miniBox()).Center().Shrink(0).Children(func() {
				chev := ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(t.TextMuted)
				chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
			})
			treeDirLabel(c, r.name, r.count, r.path)
		})
		if row.Clicked() {
			folded[r.path] = !folded[r.path]
		}
		return
	}

	f := r.file
	spec := specs[r.specIdx]
	key := diffKey(spec.abs(), spec)
	selected := v.cur != nil && v.cur.path == key
	row := ui.Row(c.Key(fmt.Sprint("file:", r.untracked, ":", f.Path))).Height(sz(26)).Margin(2, 6, 0, 6).Padding(0, 8, 0, 4+float32(r.depth)*treeIndent).Gap(6).Radius(rRow).
		AlignItems(ui.Center).Role(ui.RoleButton).Label(f.Path)
	selectedBg(c, row, selected)
	color := letterColor(c, f.Status)
	row.Children(func() {
		ui.Box(c).Width(miniBox()).Shrink(0)
		changeGlyph(c, r.name, false, f.Status == 'D')
		name := ui.Text(c, r.name).FontSize(fsBody).SingleLine().Shrink(1).Tooltip(gitStatusTooltip(lm, f.Status, f.Orig, f.Path, true)).TextColor(color)
		if f.Status == 'D' {
			name.Strikethrough().TextColor(t.TextMuted)
		}
		if origin := gitRenameOrigin(lm, f.Orig, f.Path); origin != "" {
			ui.Text(c, origin).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().MinWidth(sz(48)).Shrink(2).Tooltip(gitRenamePath(f.Orig, f.Path))
		}
	})
	if row.Clicked() {
		a.openDiff(w, spec, specs, true)
		sd.list.Focus(c)
	}
	contextMenu(c, row, func(m *popMenu) {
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

func (a *app) stashFilesKeys(c *ui.Context, w *workspace, v *filesView, sd *stashDetailView, rows []stashDisplayRow, specs []diffSpec) {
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
	case list.Shortcut(c, 0, ui.KeyDown):
		j := cur + 1
		if cur < 0 {
			j = 0
		}
		if j < len(order) {
			r := rows[order[j]]
			a.openDiff(w, specs[r.specIdx], specs, true)
			list.ScrollIntoView(order[j])
			list.Focus(c)
		}
	case list.Shortcut(c, 0, ui.KeyUp):
		j := cur - 1
		if cur < 0 {
			j = len(order) - 1
		}
		if j >= 0 {
			r := rows[order[j]]
			a.openDiff(w, specs[r.specIdx], specs, true)
			list.ScrollIntoView(order[j])
			list.Focus(c)
		}
	case list.Shortcut(c, 0, ui.KeyLeft):
		v.ch.stashLst.Focus(c)
	}
}
