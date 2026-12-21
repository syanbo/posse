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
	focusFiles      bool   // Tab / 回车后在下栏列表本帧建好时再交焦点
	cursor          string // 当前光标行键（stashRowKey）
	list            *ui.ScrollState
	listEl          ui.Element
}

func (sd *stashDetailView) ensureList() *ui.ScrollState {
	if sd.list == nil {
		sd.list = ui.NewScrollState()
	}
	return sd.list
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

func stashDirsOf(files []gitx.FileChange) []string {
	if len(files) == 0 {
		return nil
	}
	var dirs []string
	for _, t := range changeTree(stashTreePaths(files), nil) {
		if t.dir {
			dirs = append(dirs, t.path)
		}
	}
	return dirs
}

func stashAllDirs(sd *stashDetailView) (trackedDirs, untrackedDirs []string) {
	return stashDirsOf(sd.tracked), stashDirsOf(sd.untracked)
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

// stashGrip 是储藏列表与下方改动面板之间的分隔条，上下拖调比例，松手写 ui.json。
func (a *app) stashGrip(panes ui.Element, splitSig *ui.Signal[float32]) {
	a.stashGripDrawn = true
	a.splitRatioGrip("stash-grip", panes, splitSig, &a.state.StashSplit, &a.resizingStash, sz(30)+sz(28)+8)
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
			mutedText(L().GitNoStashes(), style.Padding(12, 16))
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
	splitSig := ui.NewSignal(clampSplit(a.state.StashSplit))
	panes := ui.Column().Key("stash-panes").Style(style.Grow(1), style.Shrink(1))
	panes.Children(func() {
		top := ui.Column().Key("stash-top").Style(style.Shrink(1))
		if sd != nil {
			top.Style(style.Height(0), style.Grow(splitSig.Get))
		} else {
			top.Style(style.Grow(1))
		}
		top.Children(func() {
			menuHold := activeMenuHold()
			list := ui.List(stashes, func(r changeRow) [2]string {
				return [2]string{r.g.repo, r.stash.Hash + ":" + r.stash.Ref}
			}, func(r changeRow, _ ui.ListRow) {
				withMenuHold(menuHold, func() {
					a.stashRow(v, g, r.stash)
				})
			}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
			list.Focusable()
			list.TrackScroll(ch.ensureStashLst())
			ch.stashLstEl = list.Element
			a.stashListKeys(w, v, g, list, stashes)
		})
		if sd != nil {
			a.stashGrip(panes, splitSig)
			ui.Column().Key("stash-detail").Style(style.Height(0), style.Grow(func() float32 { return 1 - splitSig.Get() }), style.Shrink(1)).Children(func() {
				a.stashDetailPane(w, v, g, sd)
			})
		}
	})
}

func (a *app) stashListKeys(w *workspace, v *filesView, g *gitState, list *ui.ListElement[changeRow, [2]string], stashes []changeRow) {
	if len(stashes) == 0 {
		return
	}
	curIdx := func() int {
		if v.ch.stash != nil {
			if idx, ok := matchSelectedStash(stashes, v.ch.stash.stash); ok {
				return idx
			}
		}
		return -1
	}
	step := func(delta int) {
		cur := curIdx()
		j := cur + delta
		if cur < 0 {
			j = 0
		}
		if j >= 0 && j < len(stashes) {
			a.selectStash(v, g, stashes[j].stash)
			list.ScrollTo(j, 0)
			list.Focus()
			a.markFilesUIDirty(v)
		}
	}
	list.OnShortcut(0, ui.KeyDown, func() { step(1) })
	list.OnShortcut(0, ui.KeyUp, func() { step(-1) })
	list.OnKey(func(k ui.KeyEvent) bool {
		if k.Mods != 0 || k.Key != ui.KeyTab {
			return false
		}
		if sd := v.ch.stash; sd != nil && sd.loaded && sd.err == "" && sd.totalFiles() > 0 {
			sd.focusFiles = true
			a.markDirty()
			return true
		}
		return false
	})
	list.OnShortcut(0, ui.KeyEscape, func() {
		if v.ch.stash != nil {
			v.ch.clearStash()
			a.markFilesUIDirty(v)
		}
	})
	list.OnShortcut(0, ui.KeyEnter, func() {
		if sd := v.ch.stash; sd != nil && sd.loaded {
			if specs := sd.diffSpecs(); len(specs) > 0 {
				a.openDiff(w, specs[0], specs, true)
				// 下方文件列表在本帧后面才构建，清空旧光标让其对齐到首文件，并延到建完后消费焦点请求
				sd.cursor = ""
				sd.focusFiles = true
				a.markDirty()
			}
		} else if cur := curIdx(); cur >= 0 {
			a.selectStash(v, g, stashes[cur].stash)
			a.markFilesUIDirty(v)
		}
	})
}

func (a *app) stashDetailPane(w *workspace, v *filesView, g *gitState, sd *stashDetailView) {
	lm := L()
	specs := sd.diffSpecs()
	trackedDirs, untrackedDirs := stashAllDirs(sd)
	canToggleTree := len(trackedDirs) > 0 || len(untrackedDirs) > 0 || (len(sd.tracked) > 0 && len(sd.untracked) > 0)

	ui.Row().Key("stash-detail-bar").Style(style.Height(sz(30)), style.NoShrink(true), style.Padding(0, 6, 0, 12), style.Gap(4), style.Align(style.Center)).Children(func() {
		ui.Text(stashTitle(sd.stash.Message)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1)).Tooltip(sd.stash.Message)
		if sd.loaded {
			mutedText(fmt.Sprint(sd.totalFiles()), style.FontFeatures("tnum"), style.NoShrink(true))
		}
		ui.Spacer()
		if sd.loaded && len(specs) > 0 {
			pressable(iconButtonSized(iconDiff, lm.GitShowDiff(), compactBox(), smallIcon())).Key("stash-diff").OnClick(func() {
				idx := 0
				if v.cur != nil {
					if i := slices.IndexFunc(specs, func(s diffSpec) bool { return v.cur.path == diffKey(s.abs(), s) }); i >= 0 {
						idx = i
					}
				}
				a.openDiff(w, specs[idx], specs, true)
				a.markDirty()
			})
		}
		if sd.loaded && canToggleTree {
			pressable(iconButtonSized(iconDown, lm.GitExpandAll(), compactBox(), smallIcon())).Key("stash-expand").OnClick(func() {
				clear(sd.folded)
				clear(sd.untrackedFolded)
				sd.untrackedClosed = false
				a.markFilesUIDirty(v)
			})
			pressable(iconButtonSized(iconUp, lm.GitCollapseAll(), compactBox(), smallIcon())).Key("stash-collapse").OnClick(func() {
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
				a.markFilesUIDirty(v)
			})
		}
		pressable(iconButtonSized(iconClose, lm.CommonClose(), compactBox(), smallIcon())).Key("stash-close").OnClick(func() {
			v.ch.clearStash()
			a.markFilesUIDirty(v)
		})
	})

	switch {
	case sd.err != "":
		ui.Column().Style(style.Padding(8, 12), style.Gap(6)).Children(func() {
			smallText(sd.err, style.Palette.Danger)
			if !sd.loading {
				pressable(textButton(lm.CommonRefresh())).OnClick(func() {
					sd.err = ""
					a.selectStash(v, g, sd.stash)
					a.markFilesUIDirty(v)
				})
			}
		})
		return
	case !sd.loaded:
		mutedText(lm.CommonLoading(), style.Padding(8, 12))
		return
	case sd.totalFiles() == 0:
		mutedText(lm.GitNoChanges(), style.Padding(8, 12))
		return
	}

	rows := stashDisplayRows(sd)
	menuHold := activeMenuHold()
	var list *ui.ListElement[stashDisplayRow, [3]any]
	list = ui.List(rows, func(r stashDisplayRow) [3]any {
		return [3]any{r.kind, r.untracked, r.path}
	}, func(r stashDisplayRow, _ ui.ListRow) {
		withMenuHold(menuHold, func() {
			a.stashDetailRow(w, v, g, sd, list, r, specs)
		})
	}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
	list.Focusable()
	list.TrackScroll(sd.ensureList())
	sd.listEl = list.Element
	a.stashFilesKeys(w, v, sd, list, rows, specs)
}

func stashRowKey(r stashDisplayRow) string {
	return fmt.Sprintf("%d:%t:%s", r.kind, r.untracked, r.path)
}

func (a *app) stashDetailRow(w *workspace, v *filesView, g *gitState, sd *stashDetailView, list *ui.ListElement[stashDisplayRow, [3]any], r stashDisplayRow, specs []diffSpec) {
	lm := L()
	rk := stashRowKey(r)
	isCursor := sd.cursor == rk
	switch r.kind {
	case stashRowUntrackedHeader:
		title := lm.GitUnversioned()
		row := ui.Row().Key("stash-untracked-head").Style(style.Height(sz(26)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 4), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(title)
		selectedFocusBg(row, false, isCursor, list.Element)
		row.Children(func() {
			a.treeChevron("stash-untracked", !sd.untrackedClosed)
			mutedText(title, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
			mutedText(fmt.Sprint(r.count), style.FontFeatures("tnum"), style.NoShrink(true))
		})
		row.OnClick(func() {
			sd.cursor = rk
			sd.untrackedClosed = !sd.untrackedClosed
			list.Focus()
			a.markFilesUIDirty(v)
		})
		return

	case stashRowDir:
		folded := sd.folded
		if r.untracked {
			folded = sd.untrackedFolded
		}
		row := a.fileChangeDirRow(fmt.Sprint("dir:", r.untracked, ":", r.path), r.path, r.name, r.depth, r.count, !folded[r.path], false, func() {
			sd.cursor = rk
			folded[r.path] = !folded[r.path]
			list.Focus()
			a.markFilesUIDirty(v)
		})
		selectedFocusBg(row, false, isCursor, list.Element)
		return
	}

	f := r.file
	spec := specs[r.specIdx]
	pinned := v.cur != nil && v.cur.path == diffKey(spec.abs(), spec)
	row := fileChangeRow(fmt.Sprint("file:", r.untracked, ":", f.Path), r.name, r.depth, f, pinned)
	if !pinned && isCursor {
		selectedFocusBg(row, false, true, list.Element)
	}
	row.OnClick(func() {
		sd.cursor = rk
		a.openDiff(w, spec, specs, true)
		sd.listEl.Focus()
		a.markDirty()
	})
	contextMenu(row, func(m *popMenu) {
		if m.Item(lm.GitShowDiff()).Chosen() {
			a.openDiff(w, spec, specs, true)
			a.markDirty()
		}
		if !r.untracked && f.Status != 'D' && m.Item(lm.GitOpenFile()).Chosen() {
			a.openFile(w, g.absPath(f.Path), 0, [2]int{})
			a.markDirty()
		}
		m.Separator()
		menuCopyItem(m, lm.CommonCopyPath(), g.absPath(f.Path))
	})
}

// stashFilesKeys 是储藏改动树的键盘导航（照 WebStorm）：
// ↑↓ 在分组头、目录与文件间移动，→ 展开或进首子项，← 收起或回父目录，Enter 切换展开或开 diff，⇧Tab 回到储藏列表。
func (a *app) stashFilesKeys(w *workspace, v *filesView, sd *stashDetailView, list *ui.ListElement[stashDisplayRow, [3]any], rows []stashDisplayRow, specs []diffSpec) {
	if len(rows) == 0 {
		return
	}
	curRow := func() int {
		if sd.cursor != "" {
			for i, r := range rows {
				if stashRowKey(r) == sd.cursor {
					return i
				}
			}
		}
		for i, r := range rows {
			if r.kind != stashRowFile {
				continue
			}
			spec := specs[r.specIdx]
			if v.cur != nil && v.cur.path == diffKey(spec.abs(), spec) {
				return i
			}
		}
		return -1
	}
	moveTo := func(idx int, openFile bool) {
		if idx < 0 || idx >= len(rows) {
			return
		}
		r := rows[idx]
		sd.cursor = stashRowKey(r)
		if openFile && r.kind == stashRowFile {
			a.openDiff(w, specs[r.specIdx], specs, true)
		}
		list.ScrollTo(idx, 0)
		list.Focus()
		a.markDirty()
	}
	if sd.focusFiles {
		list.Focus()
		sd.focusFiles = false
		if curRow() < 0 {
			sd.cursor = stashRowKey(rows[0])
		}
		a.markDirty()
	}
	dirFolded := func(r stashDisplayRow) map[string]bool {
		if r.untracked {
			return sd.untrackedFolded
		}
		return sd.folded
	}
	list.OnShortcut(0, ui.KeyDown, func() {
		cur := curRow()
		if cur < 0 {
			moveTo(0, true)
			return
		}
		if cur+1 < len(rows) {
			moveTo(cur+1, true)
		}
	})
	list.OnShortcut(0, ui.KeyUp, func() {
		cur := curRow()
		if cur < 0 {
			moveTo(len(rows)-1, true)
			return
		}
		if cur > 0 {
			moveTo(cur-1, true)
		}
	})
	list.OnShortcut(0, ui.KeyRight, func() {
		cur := curRow()
		if cur < 0 {
			return
		}
		r := rows[cur]
		switch r.kind {
		case stashRowUntrackedHeader:
			if sd.untrackedClosed {
				sd.untrackedClosed = false
				a.markFilesUIDirty(v)
				return
			}
			if cur+1 < len(rows) && rows[cur+1].untracked && rows[cur+1].depth > r.depth {
				moveTo(cur+1, true)
			}
		case stashRowDir:
			folded := dirFolded(r)
			if folded[r.path] {
				folded[r.path] = false
				a.markFilesUIDirty(v)
				return
			}
			if cur+1 < len(rows) && rows[cur+1].untracked == r.untracked && rows[cur+1].depth > r.depth {
				moveTo(cur+1, true)
			}
		}
	})
	list.OnShortcut(0, ui.KeyLeft, func() {
		cur := curRow()
		if cur < 0 {
			return
		}
		r := rows[cur]
		switch r.kind {
		case stashRowUntrackedHeader:
			if !sd.untrackedClosed {
				sd.untrackedClosed = true
				a.markFilesUIDirty(v)
			}
			return
		case stashRowDir:
			folded := dirFolded(r)
			if !folded[r.path] {
				folded[r.path] = true
				a.markFilesUIDirty(v)
				return
			}
		}
		for p := cur - 1; p >= 0; p-- {
			if rows[p].kind != stashRowFile && rows[p].untracked == r.untracked && rows[p].depth < r.depth {
				moveTo(p, false)
				return
			}
		}
	})
	list.OnShortcut(0, ui.KeyEnter, func() {
		cur := curRow()
		if cur < 0 {
			return
		}
		r := rows[cur]
		switch r.kind {
		case stashRowUntrackedHeader:
			sd.untrackedClosed = !sd.untrackedClosed
			a.markFilesUIDirty(v)
		case stashRowDir:
			folded := dirFolded(r)
			folded[r.path] = !folded[r.path]
			a.markFilesUIDirty(v)
		case stashRowFile:
			a.openDiff(w, specs[r.specIdx], specs, true)
			list.Focus()
			a.markDirty()
		}
	})
	list.OnShortcut(ui.Shift, ui.KeyTab, func() {
		v.ch.stashLstEl.Focus()
		a.markDirty()
	})
}
