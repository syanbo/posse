package app

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// changesView 是文件栏的"改动"：分支和同步状态、改动列表（含储藏），底部是提交框。
// 工作区里有几个仓库时改动列表按仓库分组（只列有改动的），提交框对所有仓库；储藏分页看当前仓库的。
func (a *app) changesView(w *workspace, v *filesView) {
	g := v.git
	ch := &v.ch
	switch {
	case !v.repos.scanned:
		if v.remote && v.repos.err != "" {
			ui.Column().Style(style.Padding(12, 16), style.Gap(6)).Children(func() {
				ui.Text(v.repos.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				pressable(textButton(L().CommonRefresh())).Disabled(v.repos.scanning || !a.targetGitReady()).OnClick(func() {
					a.scanTargetRepos(v)
					a.markDirty()
				})
			})
			return
		}
		ui.Text(L().CommonLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16))
		return
	case g.repo == "":
		ui.Text(L().GitNotRepo()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16))
		return
	case g.status == nil && !v.multiRepo():
		msg := L().CommonLoading()
		if g.err != "" {
			msg = g.err
		}
		ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16))
		return
	}
	a.changesHeader(w, v)
	if v.repos.partial {
		ui.Text(L().GitReposPartial()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(0, 16, 6, 16))
	}
	a.baseRow(w, v)
	for _, r := range v.repos.list {
		if r.status != nil {
			a.operationBanner(w, v, r)
			a.autostashBanner(v, r)
		}
	}
	// autostashBanner 里的“查看储藏”可能切换了当前仓库，这里重新对齐 v.git。
	g = v.git
	// 分页：提交看文件改动和提交框，储藏看 stash（照 WebStorm 的"储藏"标签）
	var files, stashes []changeRow
	for _, r := range g.rows {
		if r.group == groupStash && !r.header {
			stashes = append(stashes, r)
		}
	}
	multi := v.multiRepo()
	for _, rg := range v.repos.list {
		if !multi && rg != g {
			continue
		}
		if multi {
			if rg.changeCount() == 0 {
				continue
			}
			files = append(files, changeRow{g: rg, repo: true, header: true, count: rg.changeCount()})
			if rg.closed {
				continue
			}
		}
		// 收起的组只留标题；F7 等仍按全部的 g.rows 走
		for _, r := range rg.rows {
			if r.group != groupStash && (r.header || *rg.groupOpen(r.group)) {
				files = append(files, r)
			}
		}
	}
	if a.state.ChangesByDir {
		files = byDirRows(files)
	}
	ui.Row().Style(style.Gap(4), style.Padding(2, 12, 6, 12), style.Align(style.Center)).Children(func() {
		a.changesTab(&ch.tab, 0, L().GitCommitButton(), v.changeCount())
		a.changesTab(&ch.tab, 1, L().GitStash(), len(stashes))
		if ch.tab == 0 {
			ui.Spacer()
			gitToggleIconButton("by-dir", iconFolder, L().GitGroupByDirectory(), a.state.ChangesByDir, func() {
				a.state.ChangesByDir = !a.state.ChangesByDir
				a.saveState()
				a.markDirty()
			})
		}
	})
	if ch.tab == 1 {
		a.stashTabView(w, v, g, stashes)
	} else if len(files) == 0 {
		ui.Column().Style(style.Grow(1)).Children(func() {
			ui.Text(L().GitNoChanges()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16))
		})
	} else {
		list := ui.List(files, func(r changeRow) [6]any {
			return [6]any{r.g.repo, r.repo, r.group, r.header, r.dir, r.entry.Path + r.stash.Ref + r.path}
		}, func(r changeRow, _ ui.ListRow) {
			a.changeRow(w, v, r)
		}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
		list.Focusable()
		list.TrackScroll(ch.ensureList())
		ch.listEl = list.Element
		a.changesKeys(w, v, list, files)
	}
	// ⌘K 时在储藏分页上：切回提交分页，提交框才在
	if ch.focusMsg {
		ch.tab = 0
	}
	if ch.tab == 0 {
		a.commitBox(v)
	}
}

// changesKeys 是改动列表的键盘操作，照 WebStorm 的 Commit 工具窗口：焦点在列表里（点过一行）时
// ↑↓ 换文件并在 diff 标签里预览，空格勾选、取消勾选，回车打开文件。冲突文件点开是编辑器，不在 ↑↓ 之列。
// 多个仓库时 ↑↓ 跨仓库走。
func (a *app) changesKeys(w *workspace, v *filesView, list *ui.ListElement[changeRow, [6]any], rows []changeRow) {
	var files []int
	for i, r := range rows {
		if r.header || r.dir || r.entry.Conflict {
			continue
		}
		files = append(files, i)
	}
	if len(files) == 0 {
		return
	}
	curIdx := func() int {
		for idx, i := range files {
			r := rows[i]
			if v.cur != nil && v.cur.path == diffKey(r.g.absPath(r.entry.Path), changeSpec(r.g.repo, r.entry)) {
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
		if j >= 0 && j < len(files) {
			r := rows[files[j]]
			a.openDiff(w, changeSpec(r.g.repo, r.entry), nil, true)
			list.ScrollTo(files[j], 0)
			// 打开 diff 不该把焦点从列表拿走，接着按 ↑↓
			list.Focus()
			a.markDirty()
		}
	}
	list.OnShortcut(0, ui.KeyDown, func() { step(1) })
	list.OnShortcut(0, ui.KeyUp, func() { step(-1) })
	list.OnShortcut(0, ui.KeySpace, func() {
		if !a.pathsControls() {
			return
		}
		if cur := curIdx(); cur >= 0 {
			r := rows[files[cur]]
			r.g.setPicked(r.entry, !r.g.picked(r.entry))
			a.markDirty()
		}
	})
	list.OnShortcut(0, ui.KeyEnter, func() {
		if cur := curIdx(); cur >= 0 {
			r := rows[files[cur]]
			if statusLetter(r.entry) != 'D' {
				a.openFile(w, r.g.absPath(r.entry.Path), 0, [2]int{})
				a.markDirty()
			}
		}
	})
}

// changesTab 是改动页的一个分页：文字加个数，选中的垫一层填充底。
func (a *app) changesTab(sel *int, i int, label string, n int) {
	c := ui.Current()
	t := currentTheme(c)
	active := *sel == i
	row := ui.Row().Key(label).Style(style.Height(sz(26)), style.Padding(0, 12), style.Gap(4), style.Radius(rRow), style.Align(style.Center)).
		Role(ui.RoleTab).Label(label).Checked(active)
	if active {
		row.Style(style.Background(colors(t).fill), hoverColorTransition)
	} else {
		row.Style(style.Background(style.Transparent), style.Hover(style.Background(colors(t).wash)), hoverColorTransition)
	}
	row.Children(func() {
		text := ui.Text(label).Style(style.FontSize(fsBody))
		if active {
			text.Style(style.FontWeight(style.Weight(fwMedium)))
		} else {
			text.Style(style.TextColor(style.Palette.TextMuted))
		}
		if n > 0 {
			ui.Text(strconv.Itoa(n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
		}
	})
	row.OnClick(func() {
		*sel = i
		a.markDirty()
	})
}

// changesHeader 是改动列表上方一行：当前仓库（多个仓库时可以换）、分支、领先和落后的提交数，以及刷新、储藏。
// 日志、储藏和储藏分页对着当前仓库。
func (a *app) changesHeader(w *workspace, v *filesView) {
	g := v.git
	st := g.status
	pad := float32(16)
	if v.multiRepo() {
		pad = 8
	}
	ui.Row().Style(style.Height(sz(30)), style.NoShrink(true), style.Padding(0, 6, 0, pad), style.Gap(4), style.Align(style.Center)).Children(func() {
		a.repoPicker(v)
		if st == nil {
			// 多个仓库时当前仓库还没读出状态（或读失败）：只这一处写，别的仓库的改动照常列
			msg := L().CommonLoading()
			if g.err != "" {
				msg = g.err
			}
			ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1)).Tooltip(msg)
		} else {
			head := st.Head
			if head == "" {
				head = L().GitDetachedHead()
			}
			ui.Icon(iconBranch).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			ui.Text(head).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
			trackBadge(st.Ahead, st.Behind, true)
		}
		ui.Spacer()
		if g.busy != "" {
			busyLine(g)
		}
		pressable(iconButtonSized(iconGitLog, L().GitLogTitle(), buttonBox(), iconSize)).OnClick(func() {
			a.openLog(w, "", "")
			a.markDirty()
		})
		pressable(iconButtonSized(iconRefresh, L().CommonRefresh(), buttonBox(), iconSize)).OnClick(func() {
			a.rescanRepos(v)
			a.markDirty()
		})
		if a.pathsControls() && v.changeCount() > 0 {
			pressable(iconButtonSized(iconRollback, a.withKey(L().GitRollbackEllipsis(), "rollback"), buttonBox(), iconSize)).OnClick(func() {
				a.openRollback(v)
				a.markDirty()
			})
		}
		if a.pathsControls() && g.changeCount() > 0 {
			pressable(iconButtonSized(iconShelve, L().GitStashTip(), buttonBox(), iconSize)).OnClick(func() {
				a.stashPush(L(), v, g)
				a.markDirty()
			})
		}
	})
}

// letterColor 是按状态字母给文件名的颜色，照 WebStorm：修改（含重命名）蓝、新增绿、删除灰，未跟踪和冲突红
// （WebStorm 两者也是相近的红，靠所在分组和悬停说明区分；琥珀色只给待处理）。文件树、改动、提交里的文件都用它。
func letterColor(letter byte) style.Color {
	c := ui.Current()
	t := c.Theme()
	switch letter {
	case 'A':
		return colors(t).sage
	case 'D':
		return style.Palette.TextMuted
	case '?':
		return colors(t).gitUntracked
	case 'U':
		return style.Palette.Danger
	}
	return colors(t).sky
}

func statusLetter(e gitx.Entry) byte {
	return gitx.StatusLetter(e)
}

// changeRow 画改动列表的一行。
func (a *app) changeRow(w *workspace, v *filesView, r changeRow) {
	c := ui.Current()
	g := r.g
	if r.repo {
		a.repoHeaderRow(w, v, r)
		return
	}
	if r.header {
		open := g.groupOpen(r.group)
		head := ui.Row().Style(style.Height(sz(26)), style.Padding(6, 16, 0, groupHeadPad+repoIndent(v)), style.Gap(6), style.Align(style.Center))
		head.Children(func() {
			// 箭头在最左边，点它或组名展开收起
			title := groupTitles[r.group](L())
			gitDisclosure(*open, L().GitExpandGroup(title), L().GitCollapseGroup(title), func() {
				*open = !*open
				a.markDirty()
			})
			// 改动和未跟踪的组标题能一键全选、全不选
			if a.pathsControls() && (r.group == groupChanged || r.group == groupUntracked) {
				var in []gitx.Entry
				for _, e := range g.status.Entries {
					if !e.Conflict && e.Untracked == (r.group == groupUntracked) {
						in = append(in, e)
					}
				}
				state := g.pickState(in)
				pickBox(fmt.Sprint("group-", r.group), title, state, func() {
					g.setPickedAll(in, state != pickAll)
					a.markDirty()
				})
			}
			row := ui.Row().Key("title").Style(style.Gap(6), style.Align(style.Center)).Role(ui.RoleButton).Label(title)
			row.Children(func() {
				ui.Text(title).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				ui.Text(fmt.Sprint(r.count)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
			})
			row.OnClick(func() {
				*open = !*open
				a.markDirty()
			})
		})
		return
	}
	if r.group == groupStash {
		a.stashRow(v, g, r.stash)
		return
	}
	if r.dir {
		a.changeDirRow(v, r)
		return
	}
	e := r.entry
	spec := changeSpec(g.repo, e)
	key := diffKey(g.absPath(e.Path), spec)
	// 平铺时勾选框和组名的文字对齐；按目录分组时按层统一缩进 treeIndent
	indent := groupTextIndent() + repoIndent(v)
	if r.tree {
		indent = groupTreeIndent() + repoIndent(v) + float32(r.depth)*treeIndent
	}
	letter := statusLetter(e)
	state := pickNone
	if g.picked(e) {
		state = pickAll
	}
	var stat *gitx.LineStats
	if s, ok := g.head[e.Path]; ok && r.group != groupUntracked {
		stat = &s
	}
	row := changeTreeFileRow(changeFileRowOpts{
		key:       key,
		label:     e.Path,
		entry:     e,
		name:      filepath.Base(e.Path),
		indent:    indent,
		tree:      r.tree,
		selected:  v.cur != nil && v.cur.path == key,
		showPick:  a.pathsControls() && !e.Conflict,
		pickKey:   "pick",
		pickState: state,
		onPick:    func() { g.setPicked(e, state != pickAll); a.markDirty() },
		stat:      stat,
	})
	if letter != 'D' {
		if !a.remoteHost() {
			a.dragPath(row, g.absPath(e.Path))
		}
	}
	row.OnClick(func() {
		if e.Conflict {
			a.openFile(w, g.absPath(e.Path), 0, [2]int{})
		} else {
			a.openDiff(w, spec, nil, true)
			// 行是按钮、不拿焦点；焦点给列表，↑↓ 才能接着换
			v.ch.listEl.Focus()
		}
		a.markDirty()
	})
	contextMenu(row, func(m *popMenu) {
		if letter != 'D' && m.Item(L().GitOpenFile()).Chosen() {
			a.openFile(w, g.absPath(e.Path), 0, [2]int{})
		}
		m.Separator()
		if a.pathsControls() {
			switch {
			case e.Untracked:
				if m.Item(L().GitAdd()).Chosen() {
					a.pathAction(L(), g, L().GitAdd(), rpc.GitPathsStage, e, false)
				}
			case e.Conflict:
				ours, theirs := sideNames(L(), g.status.Operation, g.autostash != "" && g.autostashConflicts)
				if m.Item(L().GitAcceptSide(ours)).Chosen() {
					a.pathAction(L(), g, L().GitResolve(), rpc.GitPathsTake, e, true)
				}
				if m.Item(L().GitAcceptSide(theirs)).Chosen() {
					a.pathAction(L(), g, L().GitResolve(), rpc.GitPathsTake, e, false)
				}
				if m.Item(L().GitMarkResolvedLabel()).Chosen() {
					a.pathAction(L(), g, L().GitMarkResolved(), rpc.GitPathsResolve, e, false)
				}
			}
			if !e.Conflict {
				label := L().GitRollbackEllipsis()
				if e.Untracked {
					label = L().CommonDeleteEllipsis()
				}
				if m.Item(label).Keys(a.keyText("rollback")).Chosen() {
					a.openRollbackFor(g, []string{e.Path}, nil)
				}
			}
		}
		m.Separator()
		abs := g.absPath(e.Path)
		if !a.remoteHost() && letter != 'D' && m.Item(L().CommonRevealInFinder()).Icon(iconFolder).Chosen() {
			mygo.Shell.ShowItemInFolder(abs)
		}
		if m.Item(L().CommonCopyPath()).Chosen() {
			c.WriteClipboard(abs)
		}
	})
}

// changeDirRow 画按目录分组时的目录行：展开箭头、整个目录的勾选、目录名和文件数；点行展开收起。
func (a *app) changeDirRow(v *filesView, r changeRow) {
	c := ui.Current()
	g := r.g
	folds := g.dirFolds(r.group)
	showPick := a.pathsControls() && r.group != groupConflict
	state := pickNone
	if showPick {
		state = g.pickState(r.files)
	}
	row := changeTreeDirRow(changeDirRowOpts{
		key:       "dir:" + r.path,
		path:      r.path,
		name:      r.name,
		count:     len(r.files),
		indent:    groupTreeIndent() + repoIndent(v) + float32(r.depth)*treeIndent,
		folded:    folds,
		showPick:  showPick,
		pickState: state,
		onPick:    func() { g.setPickedAll(r.files, state != pickAll); a.markDirty() },
		onToggle:  a.markDirty,
	})
	contextMenu(row, func(m *popMenu) {
		if a.pathsControls() && r.group != groupConflict {
			label := L().GitRollbackEllipsis()
			if r.group == groupUntracked {
				label = L().CommonDeleteEllipsis()
			}
			if m.Item(label).Chosen() {
				paths := make([]string, len(r.files))
				for i, e := range r.files {
					paths[i] = e.Path
				}
				a.openRollbackFor(g, paths, nil)
			}
			m.Separator()
		}
		abs := g.absPath(r.path)
		// 里面的文件全删了时目录可能已经不在
		exists := slices.ContainsFunc(r.files, func(e gitx.Entry) bool { return statusLetter(e) != 'D' })
		if !a.remoteHost() && exists && m.Item(L().CommonRevealInFinder()).Icon(iconFolder).Chosen() {
			mygo.Shell.ShowItemInFolder(abs)
		}
		if m.Item(L().CommonCopyPath()).Chosen() {
			c.WriteClipboard(abs)
		}
	})
}

func (a *app) stashRow(v *filesView, g *gitState, s gitx.Stash) {
	lm := L()
	// 储藏是整个仓库共用的：别的 worktree 里存的也列在这里，标出分支，取回前先确认
	other := ""
	if head := g.status.Head; s.Branch != "" && head != "" && s.Branch != head {
		other = s.Branch
	}
	selected := v.ch.stash != nil && v.ch.stash.repo == g.repo && v.ch.stash.stash.Hash == s.Hash && v.ch.stash.stash.Ref == s.Ref
	row := ui.Row().Key("stash:"+g.repo+":"+s.Hash+":"+s.Ref).Style(style.Height(sz(28)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 12), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(s.Message)
	selectedBg(row, selected)
	row.Children(func() {
		ui.Icon(iconShelve).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		ui.Text(stashTitle(s.Message)).Style(style.FontSize(fsBody), style.SingleLine(true), style.Shrink(1), style.Grow(1)).Tooltip(s.Message)
		if other != "" {
			ui.Text(other).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(2)).Tooltip(lm.GitStashOnBranch(other))
		}
		ui.Text(ago(L(), s.When)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
	})
	row.OnClick(func() {
		a.selectStash(v, g, s)
		v.ch.stashLstEl.Focus()
		a.markDirty()
	})
	if !a.pathsControls() {
		return
	}
	owner := a.stashOwner(v, other)
	contextMenu(row, func(m *popMenu) {
		if owner != nil && m.Item(lm.GitSwitchToWorkspace(a.workspaceTitle(lm, owner))).Chosen() {
			a.selected, a.revealSel = owner.ID, true
			a.openFilesPanel(owner, sideChanges).ch.tab = 1
		}
		// 照 IDEA / WebStorm 储藏标签的右键：弹出（取回并删掉）、应用（储藏留着）、删除
		if m.Item(lm.GitStashPop()).Chosen() {
			a.stashTake(lm, v, g, s, rpc.GitStashPop, lm.GitStashPopOperation(), other, owner)
		}
		if m.Item(lm.GitStashApply()).Chosen() {
			a.stashTake(lm, v, g, s, rpc.GitStashApply, lm.GitStashApplyOperation(), other, owner)
		}
		m.Separator()
		if m.Item(lm.CommonDeleteEllipsis()).Chosen() {
			a.stashDrop(lm, v, g, s, false)
		}
	})
}

// stashOwner 找同一项目里当前检出 branch 的工作区；没有（分支没人检出、不是同一项目）为 nil。
func (a *app) stashOwner(v *filesView, branch string) *workspace {
	cur := a.workspace(v.wsID)
	if branch == "" || cur == nil || v.remote != a.remoteHost() {
		return nil
	}
	for _, w := range a.byProject[cur.ProjectID] {
		if w.ID != cur.ID && w.Branch == branch {
			return a.workspace(w.ID)
		}
	}
	return nil
}

// opName 是进行到一半的操作在横幅、确认里的名字。
func opName(m locales.Messages, op string) string {
	switch op {
	case "rebase":
		return m.GitOpRebase()
	case "merge":
		return m.GitMerge()
	case "cherry-pick":
		return m.GitOpCherryPick()
	case "revert":
		return m.GitOpRevert()
	}
	return op
}

// sideNames 是冲突两边在这个操作里各是什么：rebase 时 ours 是要 rebase 到的分支，theirs 是你正在重放的提交。
func sideNames(m locales.Messages, op string, autostash bool) (ours, theirs string) {
	// 这个工作区的更新取回本地改动时冲突：ours 是更新后的 HEAD，theirs 是储藏里的本地改动
	if op == "" && autostash {
		return m.GitUpdatedVersion(), m.GitLocalChanges()
	}
	if op == "rebase" {
		return m.GitRebaseOurs(), m.GitRebaseTheirs()
	}
	return m.GitMergeOurs(), m.GitMergeTheirs()
}

// operationBanner 是 rebase、合并等操作进行到一半时的横幅：冲突数，继续、跳过、中止。
// 多个仓库时每个停在操作中的仓库各一条，开头写仓库名。
func (a *app) operationBanner(w *workspace, v *filesView, g *gitState) {
	op := g.status.Operation
	if op == "" {
		return
	}

	m := L()
	name := opName(m, op)
	conflicts := 0
	for _, e := range g.status.Entries {
		if e.Conflict {
			conflicts++
		}
	}
	msg := m.GitOperationReady(name)
	if conflicts > 0 {
		msg = m.GitOperationConflicts(name, conflicts)
	}
	ui.Column().Key("op:"+g.repo).Style(style.NoShrink(true), style.Margin(2, 12, 8, 12), style.Padding(12, 12), style.Gap(8), style.Radius(rControl), style.Background(style.Palette.Surface)).Children(func() {
		bannerRepo(v, g)
		ui.Text(msg).Style(style.FontSize(fsSmall), style.LineHeight(1.45))
		if !a.pathsControls() {
			return
		}
		ui.Row().Style(style.Gap(6)).Children(func() {
			cont := pressable(accentButton(m.CommonContinue()))
			if conflicts > 0 {
				cont.Disabled(true)
			} else {
				cont.OnClick(func() {
					a.integrateProgress(m, w, v, g, rpc.GitIntegrateContinue, op)
					a.markDirty()
				})
			}
			if op == "rebase" || op == "cherry-pick" {
				pressable(textButton(m.GitSkipCommit())).OnClick(func() {
					a.integrateProgress(m, w, v, g, rpc.GitIntegrateSkip, op)
					a.markDirty()
				})
			}
			pressable(textButton(m.GitAbort())).OnClick(func() {
				a.integrateProgress(m, w, v, g, rpc.GitIntegrateAbort, op)
				a.markDirty()
			})
		})
	})
}

// autostashBanner 照 WebStorm 的 "Local changes were restored with conflicts"：这个工作区的更新、改写提交前
// 自动储藏的本地改动没干净地取回，git 把它们留在储藏里。有冲突时引去解决；解决完了 WebStorm 让你自己去删
// 那条储藏，这里给一个按钮；根本没取回时引去储藏页手动应用。
func (a *app) autostashBanner(v *filesView, g *gitState) {
	hash := g.autostash
	if hash == "" || g.status.Operation != "" {
		return
	}
	// 储藏在别处被删、被弹出了。刚结束时列表还是操作前读的，读到过一次才算数
	if slices.ContainsFunc(g.stashes, func(s gitx.Stash) bool { return s.Hash == hash }) {
		g.autostashSeen = true
	} else if g.autostashSeen {
		// 已接受的删除由原连接的成功结果清横幅，迟到的列表不能替它确认完成。
		s := a.stashFor(g)
		if !a.typedFetch() || s == nil || s.params.OID != hash {
			g.autostash = ""
			return
		}
	}

	m := L()
	conflicts := 0
	for _, e := range g.status.Entries {
		if e.Conflict {
			conflicts++
		}
	}
	var msg string
	switch {
	case !g.autostashConflicts:
		msg = m.GitAutostashUnrestored()
	case conflicts > 0:
		msg = m.GitAutostashConflicts(conflicts)
	default:
		msg = m.GitAutostashResolved()
	}
	ui.Column().Key("autostash:"+g.repo).Style(style.NoShrink(true), style.Margin(2, 12, 8, 12), style.Padding(12, 6, 12, 12), style.Gap(8), style.Radius(rControl), style.Background(style.Palette.Surface)).Children(func() {
		bannerRepo(v, g)
		ui.Row().Style(style.Gap(6), style.Align(style.Start)).Children(func() {
			ui.Text(msg).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1))
			iconButtonSized(iconClose, L().GitDismissHint(), compactBox(), smallIcon()).OnClick(func() {
				g.autostash = ""
				a.markDirty()
			})
		})
		ui.Row().Style(style.Gap(6)).Children(func() {
			if a.pathsControls() && g.autostashConflicts && conflicts == 0 {
				drop := pressable(accentButton(L().GitStashDeleteEllipsis()))
				if g.busy != "" && !(a.typedFetch() && a.stashWritable(v, g)) {
					drop.Disabled(true)
				}
				drop.OnClick(func() {
					a.stashDrop(m, v, g, gitx.Stash{Hash: hash}, true)
					a.markDirty()
				})
			}
			pressable(textButton(L().GitViewStash())).OnClick(func() {
				a.useRepo(v, g)
				v.ch.tab = 1
				if idx := slices.IndexFunc(g.stashes, func(s gitx.Stash) bool { return s.Hash == hash }); idx >= 0 {
					a.selectStash(v, g, g.stashes[idx])
				}
				a.markDirty()
			})
		})
	})
}

// repoIndent 是多个仓库时仓库标题下面的行多缩进的一层。
func repoIndent(v *filesView) float32 {
	if v.multiRepo() {
		return treeIndent
	}
	return 0
}

// bannerRepo 是多个仓库时横幅开头的仓库名。
func bannerRepo(v *filesView, g *gitState) {
	if v.multiRepo() {
		ui.Text(v.repoName(g)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
	}
}

// repoHeaderRow 是多个仓库时改动列表里一个仓库的标题：展开箭头、整个仓库的勾选、仓库名、分支和传入传出、文件数。
// 右键回滚、看日志、在访达中显示。
func (a *app) repoHeaderRow(w *workspace, v *filesView, r changeRow) {
	c := ui.Current()
	g := r.g
	name := v.repoName(g)
	head := ui.Row().Style(style.Height(sz(28)), style.Padding(6, 12, 0, groupHeadPad), style.Gap(6), style.Align(style.Center))
	head.Children(func() {
		gitDisclosure(!g.closed, L().GitExpandGroup(name), L().GitCollapseGroup(name), func() {
			g.closed = !g.closed
			a.markDirty()
		})
		var in []gitx.Entry
		for _, e := range g.status.Entries {
			if !e.Conflict {
				in = append(in, e)
			}
		}
		if !a.remoteHost() && len(in) > 0 {
			state := g.pickState(in)
			pickBox("repo:"+g.repo, name, state, func() {
				g.setPickedAll(in, state != pickAll)
				a.markDirty()
			})
		}
		row := ui.Row().Key("title").Style(style.Gap(6), style.Align(style.Center), style.Shrink(1)).Role(ui.RoleButton).Label(name)
		row.Children(func() {
			ui.Text(name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
			ui.Text(fmt.Sprint(r.count)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		})
		row.OnClick(func() {
			g.closed = !g.closed
			a.markDirty()
		})
		ui.Spacer()
		head := g.status.Head
		if head == "" {
			head = L().GitDetachedHead()
		}
		ui.Text(head).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(2))
		trackBadge(g.status.Ahead, g.status.Behind, true)
	})
	contextMenu(head, func(m *popMenu) {
		if a.pathsControls() && m.Item(L().GitRollbackEllipsis()).Chosen() {
			a.openRollbackFor(g, nil, nil)
		}
		if a.remoteHost() {
			if m.Item(L().CommonCopyPath()).Chosen() {
				c.WriteClipboard(g.repo)
			}
			return
		}
		if m.Item(L().GitLogTitle()).Chosen() {
			a.useRepo(v, g)
			a.openLog(w, "", "")
		}
		m.Separator()
		if m.Item(L().CommonRevealInFinder()).Icon(iconFolder).Chosen() {
			mygo.Shell.ShowItemInFolder(g.repo)
		}
		if m.Item(L().CommonCopyPath()).Chosen() {
			c.WriteClipboard(g.repo)
		}
	})
}

// stashTitle 去掉 git 加在储藏说明前面的 "On <分支>: " 或 "WIP on <分支>: "。
func stashTitle(msg string) string {
	for _, p := range []string{"WIP on ", "On "} {
		if rest, ok := strings.CutPrefix(msg, p); ok {
			if _, after, ok := strings.Cut(rest, ": "); ok {
				return after
			}
		}
	}
	return msg
}

// commitBox 是左栏底部的提交框：提交信息、修改上一次提交、提交按钮。勾了几个仓库的文件时在各仓库分别提交。
func (a *app) commitBox(v *filesView) {
	if !a.pathsControls() {
		return
	}
	ch := &v.ch
	m := L()
	targets, picked := v.commitTargets()
	label := m.GitCommitFiles(picked)
	tip := a.withKey(m.GitCommitSelectedTip(), "sendMessage")
	whole := ""
	if len(targets) == 1 {
		whole = targets[0].g.wholeCommit()
	}
	switch whole {
	case "merge":
		label = m.GitCommitMergeResult()
		tip = a.withKey(m.GitWholeCommitTip(m.GitMerge()), "sendMessage")
	case "cherry-pick":
		label = m.GitCommitPickResult()
		tip = a.withKey(m.GitWholeCommitTip(m.GitCherryPick()), "sendMessage")
	case "revert":
		label = m.GitCommitRevertResult()
		tip = a.withKey(m.GitWholeCommitTip(m.GitRevert()), "sendMessage")
	}
	if len(targets) > 1 {
		label = m.GitCommitFilesInRepos(picked, len(targets))
	}
	if whole == "" && picked == 0 && ch.amend {
		label = m.GitRewordOnly()
	}
	busy := false
	for _, t := range targets {
		// 自动 Fetch 期间也能点，提交排在它后面
		if (t.g.busy != "" && t.g.busyKind != gitFetch || t.g.pending(gitCommit)) && !(a.typedFetch() && a.commitWritable(v, t.g)) {
			busy = true
		}
	}
	oneRepo := v.amendRepo() != nil
	hline()
	ui.Column().Style(style.NoShrink(true), style.Padding(12), style.Gap(8)).Children(func() {
		msgSig := ptrSignal(&ch.message, nil)
		msg := fieldAreaSig(msgSig, L().GitCommitMessage(), 58)
		msg.Element.Key("commit-msg").Style(style.FontSize(fsBody))
		if ch.focusMsg {
			if v.cur != nil {
				v.cur.focus = false
			}
			msg.AutoFocus()
			ch.focusMsg = false
		}
		canCommit := func() bool {
			return !busy && len(targets) > 0 && strings.TrimSpace(msgSig.Get()) != "" && (!ch.amend || oneRepo)
		}
		a.bindShortcutIn(msg.Element, "sendMessage", func() {
			if !busy && len(targets) > 0 && strings.TrimSpace(ch.message) != "" && (!ch.amend || oneRepo) {
				a.commit(m, v)
			}
		})
		// 英文的勾选项和按钮都长，一行放不下时按钮换到下一行、靠右
		ui.Row().Style(style.Gap(8), style.Wrap(true), style.Justify(style.End), style.Align(style.Center)).Children(func() {
			amendSig := ui.NewSignal(ch.amend)
			box := ui.Checkbox(amendSig, L().GitAmend())
			// 上一次提交是一个仓库的：勾了几个仓库的文件时不能改
			if !oneRepo && !ch.amend {
				box.Disabled(true).Tooltip(m.GitAmendOneRepo())
			} else {
				box.OnChange(func() {
					a.setAmend(v, amendSig.Peek())
					a.markDirty()
				})
			}
			ui.Spacer()
			btn := pressable(accentButton(label)).Tooltip(func() string {
				if strings.TrimSpace(msgSig.Get()) == "" {
					return L().GitMessageRequired()
				}
				return tip
			}).Disabled(func() bool { return !canCommit() })
			btn.OnClick(func() {
				if !busy && len(targets) > 0 && strings.TrimSpace(ch.message) != "" && (!ch.amend || oneRepo) {
					a.commit(m, v)
					a.markDirty()
				}
			})
		})
	})
}

// --- diff 标签页

func (a *app) diffView(v *filesView, d *fileDoc) {
	c := ui.Current()
	df := d.diff
	df.state.Font, df.state.LineHeight, df.state.BoldWeight = a.editorFont(), a.state.EditorLineHeight, a.editorBoldWeight()
	df.state.Theme = editorTheme(c.Theme().Dark)
	df.state.Bindings = a.editorBindings()
	// 左右对照时照 WebStorm 在中间分隔线旁给每处改动放 >>，上下合并时只有悬停的那处有"回滚"
	split := df.state.Layout == editor.DiffSplit
	writable := df.worktree() && a.pathsControls()
	df.state.HunkActions = writable && !split
	df.state.RenderHunkActions = nil
	df.state.RenderHunkMark = nil
	df.state.OldNumbersRight = true
	if writable && split {
		df.state.RenderHunkMark = func(btn ui.Element, act *editor.DiffHunkActions) {
			c := ui.Current()
			t := c.Theme()
			btn.Style(
				style.Width(24),
				style.Radius(rSmall),
				style.Align(style.Center),
				style.Justify(style.Center),
				style.Background(style.Transparent),
				style.Hover(style.Background(colors(t).wash)),
				hoverColorTransition,
			).Label(L().GitRollbackChange()).Tooltip(L().GitRollbackChange())
			btn.Children(func() {
				ui.Icon(iconRevertHunk).Style(style.FontSize(iconSize), style.TextColor(style.Palette.TextMuted))
			})
			btn.OnClick(func() {
				a.revertHunk(L(), v, d, act.Index)
				a.markDirty()
			})
		}
	}
	if writable {
		df.state.RenderHunkActions = func(bar ui.Element, act *editor.DiffHunkActions) {
			bar.Style(style.Direction(style.Horizontal), style.Gap(4))
			bar.Children(func() {
				btn := ui.ButtonBase().Key("revert").Style(style.Padding(0, 8), style.Height(sz(20)), style.Radius(rSmall), style.Background(style.Palette.Surface)).Label(L().GitRollbackChange())
				btn.Children(func() { ui.Text(L().GitRollback()).Style(style.FontSize(fsSmall)) })
				btn.OnClick(func() {
					a.revertHunk(L(), v, d, act.Index)
					a.markDirty()
				})
			})
		}
	}
	df.state.RenderSeparator = diffSeparator
	// 切换忽略空白也会让改动数变
	clampHunk(df)
	// 左右对照的分界线位置所有 diff 共用，拖完松手才写 ui.json
	if df.state.Split == 0 {
		df.state.Split = a.state.DiffSplit
	}
	df.state.Refresh()
	editor.DiffView(&df.state).Key(d.path).Style(style.Grow(1))
	if s := df.state.Split; !df.state.SplitDragging && s != 0 && s != a.state.DiffSplit {
		a.state.DiffSplit = s
		a.saveState()
	}
	d.shown++
	if !df.jumped {
		// 第一帧还没有尺寸，跳到改动要等排过版
		if d.shown < 2 {
			cancel := afterUI(16*time.Millisecond, func() {
				if !df.jumped {
					diffJump(df)
					a.markDirty()
				}
			})
			ui.OnCleanup(cancel)
		} else {
			diffJump(df)
		}
	}
}

// 组标题左边留 groupHeadPad，依次是展开箭头（miniBox）、勾选框（14）和组名，间隔 6；
// groupTextIndent 让平铺文件行（外边距 6）的勾选框和组名的文字对齐；
// groupTreeIndent 让按目录分组时的首层目录/文件（外边距 6，行首有展开箭头或等宽占位）比组标题统一缩进 treeIndent。
const groupHeadPad = 12

func groupTextIndent() float32 { return groupHeadPad + miniBox() + 6 + 14 + 6 - 6 }
func groupTreeIndent() float32 { return groupHeadPad - 6 + treeIndent }

// diffSeparator 是 diff 里折叠的未改动行：展开按钮和"N 行未改动"，点文字全部展开。
// 折叠行高 32（mygo 的 diffSeparatorHeight），减去内边距只剩 24：展开按钮用 miniBox，图标调大也放得下。
func diffSeparator(sep ui.Element, s *editor.DiffSeparator) {
	c := ui.Current()
	t := c.Theme()
	sep.Style(style.Padding(4))
	sep.Children(func() {
		ui.Row().Style(style.Grow(1), style.AlignSelf(style.Stretch), style.Align(style.Center), style.Gap(2), style.Padding(0, 6), style.Radius(rRow), style.Background(colors(t).wash)).Children(func() {
			if s.Lines == 0 {
				ui.Text(s.Header).Style(style.Font(monoFont), style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
				return
			}
			if !s.First {
				pressable(iconButtonSized(iconDown, L().GitExpandDown(), miniBox(), fsSmall)).Key("exp-down").OnClick(func() {
					s.ExpandDown()
				})
			}
			if !s.Last {
				pressable(iconButtonSized(iconUp, L().GitExpandUp(), miniBox(), fsSmall)).Key("exp-up").OnClick(func() {
					s.ExpandUp()
				})
			}
			b := ui.Box().Key("all").Style(style.Padding(2, 6), style.Radius(rSmall)).Role(ui.RoleButton).Label(L().GitExpandAll())
			b.Children(func() {
				ui.Text(L().GitUnchangedLines(s.Lines)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			})
			b.OnClick(func() {
				s.ExpandAll()
			})
		})
	})
}

// diffBar 是 diff 上方的一行：路径、第几处改动、上一处 / 下一处、排版和忽略空白、在编辑器里打开。
func (a *app) diffBar(w *workspace, v *filesView, d *fileDoc) {
	df := d.diff
	if v.remote && df.worktreeBase != nil {
		ui.OnCleanup(func() {
			if v.cur != d || d.diff != df || !a.targetGitReady() || a.selected != w.ID {
				df.cancelWorktreeDiff()
			}
		})
	}
	ui.Row().Style(style.Height(sz(36)), style.NoShrink(true), style.Padding(0, 8, 0, 8), style.Gap(4), style.Align(style.Center)).Children(func() {
		// 上一处、下一处放在最左边（照 WebStorm 的 diff 工具栏），到头了换到同一组的上一个、下一个文件
		pressable(iconButtonSized(iconArrowUp, a.withKey(L().GitPreviousChange(), "prevChange"), buttonBox(), iconSize)).OnClick(func() {
			a.stepDiff(L(), w, v, d, -1)
			a.markDirty()
		})
		pressable(iconButtonSized(iconArrowDown, a.withKey(L().GitNextChange(), "nextChange"), buttonBox(), iconSize)).OnClick(func() {
			a.stepDiff(L(), w, v, d, 1)
			a.markDirty()
		})
		// 点路径弹出同一组的文件，在这个标签里换着看
		group := diffGroup(v, df)
		pathTip := L().GitSwitchFileTip(a.keyText("nextChange"), a.keyText("prevChange"))
		if df.orig != "" && df.orig != df.rel {
			pathTip = gitRenamePath(df.orig, df.rel) + "\n" + pathTip
		}
		path := ui.Row().Key("diff-file").Style(style.Gap(4), style.Padding(2, 6), style.Radius(rSmall), style.Align(style.Center), style.Shrink(1)).
			Role(ui.RoleButton).Label(L().GitSwitchFile()).Tooltip(pathTip)
		if len(group) > 1 {
			path.Style(style.Background(style.Transparent), style.Hover(style.Background(style.Palette.SurfaceHover)), hoverColorTransition)
		}
		path.Children(func() {
			ui.Text(gitDiffPath(df.orig, df.rel)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
			if len(group) > 1 {
				ui.Icon(iconDown).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			}
		})
		if len(group) > 1 {
			relCount := map[string]int{}
			for _, s := range group {
				relCount[s.rel]++
			}
			lm := L()
			menuButton(path, func(m *popMenu) {
				for _, s := range group {
					label := gitDiffPath(s.orig, s.rel)
					if relCount[s.rel] > 1 {
						switch {
						case s.newMissing:
							label += " (" + lm.GitDeleted() + ")"
						case s.stashHash != "" && s.oldRev == "" && s.newRev != s.stashHash:
							label += " (" + lm.GitUnversioned() + ")"
						case s.oldRev == "":
							label += " (" + lm.GitNewFile() + ")"
						}
					}
					if s.rel == df.rel && s.oldRev == df.oldRev && s.newRev == df.newRev && s.newMissing == df.newMissing && s.stashHash == df.stashHash {
						label = "✓ " + label
					}
					it := m.Item(label)
					if s.orig != "" && s.orig != s.rel {
						it.Tooltip(gitRenamePath(s.orig, s.rel))
					}
					if it.Chosen() {
						a.openDiff(w, s, df.siblings, true)
						a.markDirty()
					}
				}
			})
		}
		if !df.plainChanges() {
			ui.Text(df.tabLabel(L())).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(2, 6), style.Radius(rSmall), style.Background(style.Palette.Surface), style.NoShrink(true))
		}
		if base := df.worktreeBase; base != nil && base.file.Kind == "gitlink" && base.file.Dirty {
			ui.Text(L().LogUncommitted()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		}
		if d.kind == docDiff {
			n := len(df.state.Hunks())
			var msg string
			if n > 0 {
				added, deleted := df.state.Stats()
				msg = L().GitChangeStats(min(df.hunk+1, n), n, added, deleted)
			} else {
				msg = gitDiffZeroMsg(L(), df)
			}
			ui.Text(msg).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1), style.Padding(0, 0, 0, 8))
		}
		ui.Spacer()
		// 排版和忽略空白只对文字的 diff 有用
		if d.kind != docImageDiff {
			split := df.state.Layout == editor.DiffSplit
			gitToggleChip(L().GitSideBySide(), L().GitSideBySideTip(), split, func() {
				if df.state.Layout == editor.DiffSplit {
					df.state.Layout = editor.DiffUnified
				} else {
					df.state.Layout = editor.DiffSplit
				}
				df.state.Refresh()
				a.markDirty()
			})
			gitToggleChip(L().GitIgnoreWhitespace(), L().GitIgnoreWhitespaceTip(), df.state.IgnoreWhitespace, func() {
				a.toggleIgnoreSpace(d)
				a.markDirty()
			})
		}
		if df.worktreeBase != nil {
			pressable(iconButtonSized(iconRefresh, L().CompareRefresh(), compactBox(), smallIcon())).OnClick(func() {
				a.refreshWorktreeDiff(w, v, d)
				a.markDirty()
			})
		}
		if df.worktree() && a.pathsControls() {
			pressable(iconButtonSized(iconRollback, L().GitRollbackFile(), compactBox(), smallIcon())).OnClick(func() {
				a.rollbackDiffFile(w, v, d)
				a.markDirty()
			})
		}
		canOpen := df.worktreeBase == nil || df.worktreeBase.file.Kind == "file"
		pressable(iconButtonSized(iconOpen, a.withKey(L().GitOpenInEditor(), "diffOpenFile"), compactBox(), smallIcon())).Disabled(!canOpen).OnClick(func() {
			a.diffToEditor(w, v, d)
			a.markDirty()
		})
	})
}

// diffToEditor 是 F4：在编辑器里打开文件，停在当前改动的那一行。
func (a *app) diffToEditor(w *workspace, v *filesView, d *fileDoc) {
	df := d.diff
	if df.worktreeBase != nil && df.worktreeBase.file.Kind != "file" {
		return
	}
	line := 1
	if hunks := df.state.Hunks(); df.hunk >= 0 && df.hunk < len(hunks) {
		line = hunks[df.hunk].NewStart + 1
	}
	a.openFile(w, df.abs(), line, [2]int{})
}

// gitShortcuts 是文件标签里的 Git 快捷键，照 WebStorm：F7 / ⇧F7 跳改动，F4 打开文件，⌘K 提交，⌥⌘Z 回滚。
func (a *app) gitShortcuts(w *workspace, v *filesView) {
	d := v.cur
	if d != nil && d.diff != nil {
		a.bindShortcut("nextChange", func() { a.stepDiff(L(), w, v, d, 1) })
		a.bindShortcut("prevChange", func() { a.stepDiff(L(), w, v, d, -1) })
		a.bindShortcut("diffOpenFile", func() { a.diffToEditor(w, v, d) })
		if d.diff.worktree() && d.kind == docDiff {
			a.bindShortcut("rollback", func() {
				if hunks := d.diff.state.Hunks(); d.diff.hunk < len(hunks) {
					a.revertHunk(L(), v, d, d.diff.hunk)
				}
			})
		}
	}
}

// gitToggleChip 是 diff 工具栏里的小开关按钮（左右对照、忽略空白），开着时垫强调色淡底。
func gitToggleChip(label, tip string, on bool, onClick func()) ui.Element {
	c := ui.Current()
	t := currentTheme(c)
	b := ui.Box().Key("chip-"+label).Style(
		style.Height(sz(22)),
		style.Padding(0, 8),
		style.Radius(rSmall),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(tip).Tooltip(tip).Checked(on)
	if on {
		b.Style(style.Background(colors(t).tint), style.TextColor(style.Palette.Accent))
	} else {
		b.Style(style.Background(style.Transparent), style.TextColor(style.Palette.TextMuted), style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)))
	}
	b.Children(func() { ui.Text(label).Style(style.FontSize(fsSmall)) })
	if onClick != nil {
		b.OnClick(onClick)
	}
	return b
}

// gitToggleIconButton 是改动页的工具栏图标开关按钮，开着时垫强调色淡底。
func gitToggleIconButton(key string, icon *ui.SVG, label string, on bool, onClick func()) ui.Element {
	c := ui.Current()
	t := currentTheme(c)
	b := ui.Box().Key(key).Style(
		style.Width(compactBox()),
		style.Height(compactBox()),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Tooltip(label).Checked(on)
	if on {
		b.Style(style.Background(colors(t).tint), style.TextColor(style.Palette.Accent))
	} else {
		b.Style(style.Background(style.Transparent), style.TextColor(style.Palette.TextMuted), style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)))
	}
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(fsBody)) })
	if onClick != nil {
		b.OnClick(onClick)
	}
	return b
}

// gitDisclosure 是分组与目录行首的展开/收起箭头按钮。
func gitDisclosure(open bool, expand, collapse string, onToggle func()) ui.Element {
	label, turn := expand, float32(0)
	if open {
		label, turn = collapse, 90
	}
	b := ui.Box().Style(
		style.Width(miniBox()),
		style.Height(miniBox()),
		style.Radius(rSmall),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(style.Transparent),
		style.TextColor(style.Palette.TextMuted),
		style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Tooltip(label)
	b.Children(func() {
		ui.Icon(iconChevron).Style(
			style.FontSize(fsSmall),
			style.Rotate(turn),
			ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}, Pose: true}),
		)
	})
	if onToggle != nil {
		b.OnClick(onToggle)
	}
	return b
}

const (
	pickNone = iota
	pickAll
	pickSome
)

// pickStateOf 是 n 个文件里勾了 on 个时的勾选状态。
func pickStateOf(on, n int) int {
	switch on {
	case 0:
		return pickNone
	case n:
		return pickAll
	}
	return pickSome
}

// treeDirLabel 是改动文件树目录行的文件夹图标、目录名和文件数，回滚对话框、改动页、提交和比较的文件列表共用；tip 非空时悬停目录名显示它。
func treeDirLabel(name string, n int, tip string) {
	dirGlyph(name, iconSize)
	label := ui.Text(name).Style(style.FontSize(fsBody), style.SingleLine(true), style.Shrink(1))
	if tip != "" {
		label.Tooltip(tip)
	}
	ui.Text(fmt.Sprint(n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
}

type changeDirRowOpts struct {
	key       string
	path      string
	name      string
	count     int
	indent    float32
	folded    map[string]bool
	showPick  bool
	pickState int
	onPick    func()
	onToggle  func()
}

// changeTreeDirRow 是改动列表与回滚对话框共用的目录行：整行悬停高亮、点击展开收起，
// 左侧展开箭头与可选勾选框各自接住点击不误触整行。
func changeTreeDirRow(o changeDirRowOpts) ui.Element {
	row := ui.Row().Key(o.key).Style(style.Height(sz(28)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, o.indent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(o.path)
	selectedBg(row, false)
	toggle := func() {
		o.folded[o.path] = !o.folded[o.path]
		if o.onToggle != nil {
			o.onToggle()
		}
	}
	row.Children(func() {
		gitDisclosure(!o.folded[o.path], L().GitExpandPath(o.path), L().GitCollapsePath(o.path), toggle)
		if o.showPick {
			pickBox("dir:"+o.path, o.path, o.pickState, o.onPick)
		}
		treeDirLabel(o.name, o.count, "")
	})
	row.OnClick(toggle)
	return row
}

type changeFileRowOpts struct {
	key       string
	label     string
	entry     gitx.Entry
	name      string
	indent    float32
	tree      bool
	selected  bool
	showPick  bool
	pickKey   string
	pickState int
	onPick    func()
	stat      *gitx.LineStats
}

// changeTreeFileRow 是改动列表与回滚对话框共用的文件行：可选缩进占位与勾选框、状态图标、
// 按状态着色的文件名、平铺目录路径、重命名来源与增删行数。
func changeTreeFileRow(o changeFileRowOpts) ui.Element {
	c := ui.Current()
	p := colors(currentTheme(c))
	e := o.entry
	letter := statusLetter(e)
	color := letterColor(letter)
	row := ui.Row().Key(o.key).Style(style.Height(sz(28)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, o.indent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(o.label)
	selectedBg(row, o.selected)
	row.Children(func() {
		if o.tree {
			// 文件没有展开箭头，留出同样的宽度，勾选框和同一层的目录对齐
			ui.Box().Style(style.Width(miniBox()), style.NoShrink(true))
		}
		if o.showPick {
			pickBox(o.pickKey, e.Path, o.pickState, o.onPick)
		}
		changeGlyph(e.Path, e.IsDir(), letter == 'D')
		name := ui.Text(o.name).Style(style.FontSize(fsBody), style.SingleLine(true), style.Shrink(1), style.TextColor(color)).Tooltip(gitStatusTooltip(L(), letter, e.Orig, e.Path, false))
		if letter == 'D' {
			name.Style(style.Strikethrough(true), style.TextColor(style.Palette.TextMuted))
		}
		if dir := filepath.Dir(strings.TrimSuffix(e.Path, "/")); dir != "." && !o.tree {
			ui.Text(dir).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(2))
		}
		if origin := gitRenameOrigin(L(), e.Orig, e.Path); origin != "" {
			ui.Text(origin).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.MinWidth(sz(48)), style.Shrink(2)).Tooltip(gitRenamePath(e.Orig, e.Path))
		}
		ui.Spacer()
		if o.stat != nil && !o.stat.Binary {
			if o.stat.Added > 0 {
				ui.Textf("+%d", o.stat.Added).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(p.sage), style.NoShrink(true))
			}
			if o.stat.Deleted > 0 {
				ui.Textf("−%d", o.stat.Deleted).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.Danger), style.NoShrink(true))
			}
		}
	})
	return row
}

// pickBox 是改动列表里的勾选框：空框、勾上（强调色加对勾）、部分勾上（强调色加横线）。
func pickBox(key, name string, state int, onToggle func()) {
	checkState := ui.CheckOff
	switch state {
	case pickAll:
		checkState = ui.CheckOn
	case pickSome:
		checkState = ui.CheckMixed
	}
	sig := ui.NewSignal(checkState)
	box := ui.CheckboxStateBase(sig).Key("pick:"+key).Style(style.Width(14), style.Height(14), style.Radius(rSmall)).Label(L().GitPickLabel(name))
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		pt := p.Theme()
		accent, fg, line := pt.Accent, pt.AccentText, colors(pt).faint
		if state == pickNone {
			p.Border(r, line, 1.2, 4)
			return
		}
		p.Fill(r, accent, 4)
		if state == pickSome {
			p.Fill(ui.Rect{X: r.X + 3.5, Y: r.Y + r.H/2 - 0.8, W: r.W - 7, H: 1.6}, fg, 1)
			return
		}
		var path ui.Path
		path.MoveTo(r.X+3.5, r.Y+7.2).LineTo(r.X+6, r.Y+9.6).LineTo(r.X+10.5, r.Y+4.6)
		p.StrokePath(&path, 1.6, fg)
	})
	box.OnChange(func() {
		if onToggle != nil {
			onToggle()
		}
	})
}

// imageDiffView 是图片的 diff：左右两张图对照（照 WebStorm），各自标出版本、尺寸和文件大小；
// 透明的地方垫棋盘格，看得出哪里是透明的。
func imageDiffView(d *fileDoc) {
	c := ui.Current()
	t := c.Theme()
	df := d.diff
	m := L()
	newLabel := m.GitImageCurrent()
	if !df.worktree() {
		newLabel = m.GitImageNow(shortRev(m, df.newRev))
	}
	oldLabel := m.GitImageBefore()
	if df.oldRev != "" {
		oldLabel = m.GitImageBeforeRev(shortRev(m, df.oldRev))
	}
	ui.Row().Style(style.Grow(1), style.Align(style.Stretch)).Children(func() {
		for i, side := range df.images {
			if i == 1 {
				vline()
			}
			label := oldLabel
			if i == 1 {
				label = newLabel
			}
			ui.Column().Key(fmt.Sprint("img-", i)).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.Padding(12, 16), style.Gap(8)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(label).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
					switch {
					case side.size < 0 && i == 0:
						ui.Text(L().GitNewFile()).Style(style.FontSize(fsSmall), style.TextColor(colors(t).sage))
					case side.size < 0:
						ui.Text(L().GitDeleted()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
					case side.img != nil:
						ui.Textf("%d×%d", side.w, side.h).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
						ui.Text(byteSize(side.size)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
						if side.anim != nil {
							ui.Text(m.GitFrameCount(len(side.anim.delays))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
						}
					}
				})
				ui.Box().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					switch {
					case side.err != "":
						ui.Text(m.GitImageUnreadable(side.err)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					case side.img != nil:
						// 位图按 2 倍屏解码，按一半的尺寸显示才是原大
						w, h := side.img.Size()
						on := colors(t).fillHi
						anim, ck := side.anim, &df.checkers[i]
						ui.Box().Style(style.Shrink(1)).Draw(func(p *ui.Painter, r ui.Rect) {
							// 先换帧，下面的图片元素画的就是这一帧
							animate(p, anim)
							cols, rows := int(r.W/checkerTile)+1, int(r.H/checkerTile)+1
							p.Clip(r, 0, func() {
								p.ImageRegion(ck.get(cols, rows, on), ui.Rect{}, ui.Rect{X: r.X, Y: r.Y, W: float32(cols * checkerTile), H: float32(rows * checkerTile)}, ui.ImageOptions{})
							})
						}).Children(func() {
							ui.Image(side.img).Fit(ui.Contain).Style(style.MaxWidth(float32(w)/2), style.MaxHeight(float32(h)/2), style.Shrink(1))
						})
					}
				})
			})
		}
	})
}

// byteSize 把字节数写成 B、KB、MB。
func byteSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}
