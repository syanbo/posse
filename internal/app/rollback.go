package app

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/gitx"
	"posse/locales"
)

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
// rollbackDlg 是改动页的批量回滚，照 WebStorm 提交窗口的 Rollback：列出改动的文件，默认勾上提交时勾着的
// （已跟踪的改动），新文件默认不勾。新文件（未跟踪的、刚加入 Git 的）只有勾了"删除新文件"才删磁盘上的，
// 否则刚加入 Git 的移出暂存区、未跟踪的不动。
// 点文件名在上面另开一个 diff 浮窗（照 WebStorm 在回滚对话框里 ⌘D 看 diff），可以只回滚其中几处。
// 单个文件的回滚（编辑器顶栏、diff 栏、右键）也打开它，只勾这个文件，照 WebStorm。
type rollbackDlg struct {
	open      bool
	v         *filesView
	g         *gitState // 回滚的仓库
	entries   []gitx.Entry
	on        map[string]bool
	delNew    bool
	list      ui.ListState
	folded    map[string]bool                  // 收起的目录，按 treeRow.path
	statusFor *gitx.Status                     // entries 取自哪一次状态：状态变了（逐处回滚之后）跟着更新
	detail    *fileDoc                         // diff 浮窗里看着的文件，不在文档区里
	then      func(restored, removed []string) // 整个文件回滚成功后在界面线程上调用，参数是恢复和删掉的路径
}

// treeRow 是改动文件树的一行：目录行的 files 是它下面所有文件在 paths 里的下标。
type treeRow struct {
	dir   bool
	path  string // 目录是相对仓库根目录的路径，文件是它自己的路径
	name  string // 只有一个子目录、没有文件的中间层并进来，如 internal/app
	depth int
	entry int
	files []int
}

type treeNode struct {
	dirs  map[string]*treeNode
	files []int
}

func rollbackTree(entries []gitx.Entry, folded map[string]bool) []treeRow {
	paths := make([]string, len(entries))
	for i, e := range entries {
		paths[i] = e.Path
	}
	return changeTree(paths, folded)
}

// changeTree 照 WebStorm 的改动树按目录排：目录在前、文件在后，各按名字排；
// 只有一个子目录、没有文件的目录和子目录并成一行。收起的目录不列出下面的行。
func changeTree(paths []string, folded map[string]bool) []treeRow {
	root := &treeNode{}
	for i, p := range paths {
		n := root
		// 嵌套仓库报成带斜杠的路径（nested/），它自己是一项，不是 nested 目录里的一项
		if dir := filepath.Dir(strings.TrimSuffix(p, "/")); dir != "." {
			for _, part := range strings.Split(filepath.ToSlash(dir), "/") {
				if n.dirs == nil {
					n.dirs = map[string]*treeNode{}
				}
				if n.dirs[part] == nil {
					n.dirs[part] = &treeNode{}
				}
				n = n.dirs[part]
			}
		}
		n.files = append(n.files, i)
	}
	var rows []treeRow
	var walk func(n *treeNode, prefix string, depth int)
	walk = func(n *treeNode, prefix string, depth int) {
		for _, name := range slices.Sorted(maps.Keys(n.dirs)) {
			sub, label := n.dirs[name], name
			for len(sub.files) == 0 && len(sub.dirs) == 1 {
				for next, d := range sub.dirs {
					label, sub = label+"/"+next, d
				}
			}
			path := label
			if prefix != "" {
				path = prefix + "/" + label
			}
			row := treeRow{dir: true, path: path, name: label, depth: depth, entry: -1}
			collectFiles(sub, &row.files)
			rows = append(rows, row)
			if !folded[path] {
				walk(sub, path, depth+1)
			}
		}
		files := slices.Clone(n.files)
		slices.SortFunc(files, func(x, y int) int { return strings.Compare(paths[x], paths[y]) })
		for _, i := range files {
			rows = append(rows, treeRow{path: paths[i], name: filepath.Base(paths[i]), depth: depth, entry: i})
		}
	}
	walk(root, "", 0)
	return rows
}

func collectFiles(n *treeNode, out *[]int) {
	*out = append(*out, n.files...)
	for _, d := range n.dirs {
		collectFiles(d, out)
	}
}

// pickState 是一组文件的勾选状态。
func (r *rollbackDlg) pickState(files []int) int {
	on := 0
	for _, i := range files {
		if r.on[r.entries[i].Path] {
			on++
		}
	}
	return pickStateOf(on, len(files))
}

func (r *rollbackDlg) setPicked(files []int, on bool) {
	for _, i := range files {
		r.on[r.entries[i].Path] = on
	}
}

// openRollback 是改动页顶上的回滚和 ⌥⌘Z：对着当前仓库，它没有改动时对着第一个有改动的仓库。
func (a *app) openRollback(v *filesView) {
	if !a.pathsControls() {
		return
	}
	if g := v.rollbackRepo(); g != nil {
		a.openRollbackFor(g, nil, nil)
	}
}

// openRollbackFor 打开回滚对话框，pick 非空时只勾这几个文件；勾的有新文件就默认勾上"删除新文件"，
// 从这个文件发起回滚就是要它回到没有的样子。
func (a *app) openRollbackFor(g *gitState, pick []string, then func(restored, removed []string)) {
	if !a.pathsControls() {
		return
	}
	v := g.v
	if g.status == nil {
		return
	}
	r := rollbackDlg{open: true, v: v, g: g, on: map[string]bool{}, folded: map[string]bool{}, then: then}
	if len(pick) > 0 {
		for _, e := range g.status.Entries {
			r.on[e.Path] = slices.Contains(pick, e.Path)
			if r.on[e.Path] && isNewEntry(e) {
				r.delNew = true
			}
		}
	}
	r.sync(g)
	if len(r.entries) == 0 {
		return
	}
	a.rollback = r
	a.rollbackBox.reset()
}

// sync 按最新的状态列文件：已经列着的保留勾选，新出现的按提交时的勾选，没有改动了的去掉。
func (r *rollbackDlg) sync(g *gitState) {
	r.statusFor = g.status
	r.entries = r.entries[:0]
	seen := map[string]bool{}
	for _, e := range g.status.Entries {
		if e.Conflict {
			continue
		}
		r.entries = append(r.entries, e)
		seen[e.Path] = true
		if _, ok := r.on[e.Path]; !ok {
			r.on[e.Path] = g.picked(e)
		}
	}
	for p := range r.on {
		if !seen[p] {
			delete(r.on, p)
		}
	}
}

// entry 返回列表里路径为 path 的文件。
func (r *rollbackDlg) entry(path string) (gitx.Entry, bool) {
	i := slices.IndexFunc(r.entries, func(e gitx.Entry) bool { return e.Path == path })
	if i < 0 {
		return gitx.Entry{}, false
	}
	return r.entries[i], true
}

// rollbackShow 在 diff 浮窗里打开文件的 diff；排版和忽略空白沿用上一个。
func (a *app) rollbackShow(e gitx.Entry, first bool) {
	r := &a.rollback
	df := &diffDoc{diffSpec: changeSpec(r.g.repo, e), first: first}
	df.state = editor.DiffState{Layout: editor.DiffSplit, IgnoreWhitespace: true}
	if old := r.detail; old != nil {
		df.state.Layout, df.state.IgnoreWhitespace = old.diff.state.Layout, old.diff.state.IgnoreWhitespace
	} else {
		a.rollbackDiffBox.reset()
	}
	r.detail = &fileDoc{fileDocument: &fileDocument{path: diffKey(df.abs(), df.diffSpec), kind: docLoading, started: true}, diff: df}
	a.loadDiff(r.v, r.detail)
}

// rollbackStep 是详情里的上一处 / 下一处：到头了换到树里的上一个 / 下一个文件。
func (a *app) rollbackStep(m locales.Messages, dir int) {
	r := &a.rollback
	d := r.detail
	if d == nil {
		return
	}
	df := d.diff
	if next := df.hunk + dir; d.kind == docDiff && next >= 0 && next < len(df.state.Hunks()) {
		df.hunk = next
		df.state.GoToHunk(next)
		df.state.Current = next + 1
		return
	}
	var files []string
	for _, row := range rollbackTree(r.entries, nil) {
		if !row.dir {
			files = append(files, row.path)
		}
	}
	if j := slices.Index(files, df.rel) + dir; j >= 0 && j < len(files) && slices.Contains(files, df.rel) {
		e, _ := r.entry(files[j])
		a.rollbackShow(e, dir > 0)
		return
	}
	msg := m.GitLastChange()
	if dir < 0 {
		msg = m.GitFirstChange()
	}
	df.hint, df.hintAt = msg, time.Now()
}

func isNewEntry(e gitx.Entry) bool { return e.Untracked || e.X == 'A' }

// rollbackPaths 把勾上的文件分成要恢复成 HEAD 的、要删除的和只移出暂存区的；n 是真正会动的文件数，
// 勾了但没勾"删除新文件"的未跟踪文件不算。
func (r *rollbackDlg) rollbackPaths() (restore, remove, unstage []string, n int) {
	for _, e := range r.entries {
		if !r.on[e.Path] {
			continue
		}
		switch {
		case isNewEntry(e) && r.delNew:
			remove = append(remove, e.Path)
		case e.X == 'A':
			unstage = append(unstage, e.Path)
		case e.Untracked:
			continue
		default:
			restore = append(restore, e.Path)
			if e.Orig != "" {
				restore = append(restore, e.Orig)
			}
		}
		n++
	}
	return restore, remove, unstage, n
}

func (a *app) rollbackDialog() {
	c := ui.Current()
	r := &a.rollback
	if !r.open || !a.pathsControls() {
		return
	}
	t := c.Theme()
	g := r.g
	if g.status != nil && g.status != r.statusFor {
		r.sync(g)
		if d := r.detail; d != nil && d.kind != docLoading {
			a.reloadDiff(r.v, d)
		}
	}
	box := &a.rollbackBox
	box.min[0] = ui.Rect{W: 420, H: 300}
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep r.open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	panel := ui.Modal(&r.open, func() {
		defer box.grips()
		a.rollbackMain(t, g)
	})
	box.apply(panel)
	if r.open && r.detail != nil {
		a.rollbackDiffDialog()
	}
}

func (a *app) rollbackMain(t *ui.Theme, g *gitState) {
	r := &a.rollback
	col := ui.Column().Style(style.Gap(8))
	if !a.rollbackBox.sized() {
		// TODO(mygo 1.0): .Width is an attribute now: put s.Width(…) in the element's Style, given a signal or a function of the state
		col.Width(560)
	} else {
		// TODO(mygo 1.0): .Shrink is an attribute now: put s.Shrink(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
		col.Grow(1).Shrink(1)
	}
	col.Children(func() {
		a.rollbackBox.title(L().RollbackTitle())
		// TODO(mygo 1.0): .TextColor(t.TextMuted) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Text(L().RollbackNote()).Style(style.FontSize(fsBody), style.TextColor(t.TextMuted), style.LineHeight(1.45))
		all := make([]int, len(r.entries))
		for i := range all {
			all[i] = i
		}
		rows := rollbackTree(r.entries, r.folded)
		ui.Row().Style(style.Height(sz(26)), style.Padding(0, 4, 0, 8), style.Gap(8), style.Align(style.Center)).Children(func() {
			state := r.pickState(all)
			if pickBox("all", L().CommonAll(), state) {
				r.setPicked(all, state != pickAll)
			}
			// TODO(mygo 1.0): .TextColor(t.TextMuted) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(L().RollbackFileCount(len(r.entries))).Style(style.FontSize(fsSmall), style.TextColor(t.TextMuted))
			ui.Spacer()
			var dirs []string
			for _, row := range rollbackTree(r.entries, nil) {
				if row.dir {
					dirs = append(dirs, row.path)
				}
			}
			if len(dirs) > 0 {
				pressable(iconButtonSized(iconDown, L().GitExpandAll(), compactBox(), smallIcon())).OnClick(func() {
					clear(r.folded)
				})
				// TODO(mygo 1.0): this handler changes r.folded[d], which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(iconButtonSized(iconUp, L().GitCollapseAll(), compactBox(), smallIcon())).OnClick(func() {
					for _, d := range dirs {
						r.folded[d] = true
					}
				})
			}
		})
		// TODO(mygo 1.0): .Background(colors(t).fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		box := ui.Column().Style(style.Radius(rControl), style.Background(colors(t).fill))
		if !a.rollbackBox.sized() {
			// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
			box.Height(min(max(float32(len(rows))*(sz(28)+2)+8, 300), 420)) // 文件少时也留出一块，不显得局促
		} else {
			// TODO(mygo 1.0): .Shrink is an attribute now: put s.Shrink(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
			box.Grow(1).Shrink(1)
		}
		box.Children(func() {
			r.list.Key = func(i int) any { return rows[i].path }
			// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
			ui.List(&r.list, len(rows), func(i int) {
				a.rollbackRowView(g, rows[i])
			}).Style(style.Grow(1), style.Padding(4, 0))
		})
		// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep r.delNew in a *ui.Signal and pass it
		ui.Checkbox(&r.delNew, L().RollbackDeleteNew())
		restore, remove, unstage, n := r.rollbackPaths()
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
			// TODO(mygo 1.0): this handler changes r.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			pressable(textButton(L().CommonCancel())).OnClick(func() {
				r.open = false
			})
			verb := L().RollbackFilesButton(n)
			btn := pressable(accentButton(verb))
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if n == 0 {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				btn.Style(ui.LiveOpacity(0.5))
			} else if btn.Clicked() {
				r.open = false
				var done func()
				if then := r.then; then != nil {
					done = func() { then(restore, remove) }
				}
				if a.typedFetch() {
					a.targetRollback(L(), *r, done)
					return
				}
				a.gitDoThen(L(), r.g, L().GitRollback(), func(ctx context.Context, root string) error {
					if len(restore) > 0 {
						if err := gitx.Rollback(ctx, root, restore...); err != nil {
							return err
						}
					}
					if len(unstage) > 0 {
						if err := gitx.Unstage(ctx, root, unstage...); err != nil {
							return err
						}
					}
					if len(remove) > 0 {
						return gitx.RemoveNew(ctx, root, remove...)
					}
					return nil
				}, done)
			}
		})
	})
}

// rollbackDiffDialog 是回滚对话框上面的 diff 浮窗，照 WebStorm 另开一个窗口：可以拖动、拉伸，
// 每处改动旁边有回滚（立刻写回磁盘，列表跟着状态更新），"包含在回滚中"就是文件树里的勾选。
func (a *app) rollbackDiffDialog() {
	c := ui.Current()
	r := &a.rollback
	d := r.detail
	t := c.Theme()
	df := d.diff
	_, listed := r.entry(df.rel)
	box := &a.rollbackDiffBox
	box.min[0] = ui.Rect{W: 600, H: 360}
	open := true
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	panel := ui.Modal(&open, func() {
		defer box.grips()
		switch {
		case a.pressed("nextChange"):
			a.rollbackStep(L(), 1)
		case a.pressed("prevChange"):
			a.rollbackStep(L(), -1)
		case a.pressed("rollback") && d.kind == docDiff && listed:
			if hunks := df.state.Hunks(); df.hunk < len(hunks) {
				a.revertHunk(L(), r.v, d, df.hunk)
			}
		}
		col := ui.Column().Style(style.Gap(8))
		if box.sized() {
			// TODO(mygo 1.0): .Shrink is an attribute now: put s.Shrink(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
			col.Grow(1).Shrink(1)
		} else {
			// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Width is an attribute now: put s.Width(…) in the element's Style, given a signal or a function of the state
			col.Width(1080).Height(640)
		}
		col.Children(func() {
			box.titleTooltip(gitDiffPath(df.orig, df.rel), gitRenamePath(df.orig, df.rel))
			ui.Row().Style(style.Height(sz(28)), style.NoShrink(true), style.Gap(4), style.Align(style.Center)).Children(func() {
				pressable(iconButtonSized(iconArrowUp, a.withKey(L().GitPreviousChange(), "prevChange"), buttonBox(), iconSize)).OnClick(func() {
					a.rollbackStep(L(), -1)
				})
				pressable(iconButtonSized(iconArrowDown, a.withKey(L().GitNextChange(), "nextChange"), buttonBox(), iconSize)).OnClick(func() {
					a.rollbackStep(L(), 1)
				})
				if d.kind == docDiff {
					split := df.state.Layout == editor.DiffSplit
					if toggleChip(L().GitSideBySide(), L().GitSideBySideTip(), split) {
						if split {
							df.state.Layout = editor.DiffUnified
						} else {
							df.state.Layout = editor.DiffSplit
						}
					}
					if toggleChip(L().GitIgnoreWhitespace(), L().GitIgnoreWhitespaceTip(), df.state.IgnoreWhitespace) {
						a.toggleIgnoreSpace(d)
					}
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if listed {
					on := r.on[df.rel]
					// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep on in a *ui.Signal and pass it
					// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
					if ui.Checkbox(&on, L().RollbackInclude()).Key("include").Style(style.Padding(0, 6)).Changed() {
						r.on[df.rel] = !r.on[df.rel]
					}
				}
				ui.Spacer()
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if d.kind == docDiff && listed {
					if n := len(df.state.Hunks()); n > 0 {
						added, deleted := df.state.Stats()
						ui.Text(L().GitChangeStats(min(df.hunk+1, n), n, added, deleted)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
					} else if df.orig != "" && df.orig != df.rel {
						ui.Text(gitDiffZeroMsg(L(), df)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
					}
					// 每处旁边的 >> 要找到那一处才点得到，这里常驻一个，作用在 F7 走到的那一处
					if df.hunk < len(df.state.Hunks()) {
						pressable(textButton(L().GitRollbackHunk())).Tooltip(a.withKey(L().RollbackHunkTip(), "rollback")).OnClick(func() {
							a.revertHunk(L(), r.v, d, df.hunk)
						})
					}
				}
			})
			// TODO(mygo 1.0): .Background(colors(t).fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.Radius(rControl), style.Background(colors(t).fill), style.Overflow(style.Clip)).Children(func() {
				muted := func(msg string) {
					ui.Text(msg).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.Padding(16))
				}
				// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				switch {
				case !listed:
					muted(L().RollbackFileClean())
				case d.kind == docLoading:
					muted(diffLoadingText(L(), df))
				case d.kind == docError:
					ui.Text(d.err).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Danger), style.Padding(16))
				case d.kind == docImageDiff:
					imageDiffView(d)
				case d.kind == docBinary:
					muted(L().RollbackBinary())
				case d.kind == docTooLarge:
					a.tooLargeDiffView(r.v, d)
				default:
					a.diffView(r.v, d)
				}
				diffHint(df)
			})
		})
	})
	box.apply(panel)
	if !open {
		r.detail = nil
	}
}

// rollbackRowView 复用改动列表的目录/文件行基础组件（changeTreeDirRow / changeTreeFileRow）：
// 目录行整行点击展开收起，文件行点击在 diff 浮窗里看改动。
func (a *app) rollbackRowView(g *gitState, row treeRow) {
	r := &a.rollback
	// 行自身有 MarginLeft(6)，加 2 对齐上方全选栏的 PaddingLeft(8)
	indent := 2 + float32(row.depth)*treeIndent
	if row.dir {
		state := r.pickState(row.files)
		changeTreeDirRow(changeDirRowOpts{
			key:       "dir:" + row.path,
			path:      row.path,
			name:      row.name,
			count:     len(row.files),
			indent:    indent,
			folded:    r.folded,
			showPick:  true,
			pickState: state,
			onPick:    func() { r.setPicked(row.files, state != pickAll) },
		})
		return
	}
	e := r.entries[row.entry]
	state := pickNone
	if r.on[e.Path] {
		state = pickAll
	}
	var stat *gitx.LineStats
	if s, ok := g.head[e.Path]; ok && !e.Untracked {
		stat = &s
	}
	line := changeTreeFileRow(changeFileRowOpts{
		key:       row.path,
		label:     L().RollbackViewFile(row.path),
		entry:     e,
		name:      row.name,
		indent:    indent,
		tree:      true,
		selected:  r.detail != nil && r.detail.diff.rel == row.path,
		showPick:  true,
		pickKey:   "file",
		pickState: state,
		onPick:    func() { r.on[e.Path] = state != pickAll },
		stat:      stat,
	})
	line.OnClick(func() {
		if e, ok := r.entry(row.path); ok && (r.detail == nil || r.detail.diff.rel != row.path) {
			a.rollbackShow(e, true)
		}
	})
}
