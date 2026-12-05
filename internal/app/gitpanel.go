package app

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// changesView 是文件栏的"改动"：分支和同步状态、改动列表（含储藏），底部是提交框。
// 工作区里有几个仓库时改动列表按仓库分组（只列有改动的），提交框对所有仓库；储藏分页看当前仓库的。
func (a *app) changesView(c *ui.Context, w *workspace, v *filesView) {
	t := c.Theme()
	g := v.git
	ch := &v.ch
	switch {
	case !v.repos.scanned:
		if v.remote && v.repos.err != "" {
			ui.Column(c).Padding(12, 16).Gap(6).Children(func() {
				ui.Text(c, v.repos.err).FontSize(fsSmall).TextColor(t.Danger)
				if pressable(textButton(c, L(c).CommonRefresh())).Disabled(v.repos.scanning || !a.targetGitReady()).Clicked() {
					a.scanTargetRepos(v)
				}
			})
			return
		}
		ui.Text(c, L(c).CommonLoading()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 16)
		return
	case g.repo == "":
		ui.Text(c, L(c).GitNotRepo()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 16)
		return
	case g.status == nil && !v.multiRepo():
		msg := L(c).CommonLoading()
		if g.err != "" {
			msg = g.err
		}
		ui.Text(c, msg).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 16)
		return
	}
	a.changesHeader(c, w, v)
	if v.repos.partial {
		ui.Text(c, L(c).GitReposPartial()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(0, 16, 6, 16)
	}
	a.baseRow(c, w, v)
	for _, r := range v.repos.list {
		if r.status != nil {
			a.operationBanner(c, w, v, r)
			a.autostashBanner(c, v, r)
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
	ui.Row(c).Gap(4).Padding(2, 12, 6, 12).AlignItems(ui.Center).Children(func() {
		changesTab(c, &ch.tab, 0, L(c).GitCommitButton(), v.changeCount())
		changesTab(c, &ch.tab, 1, L(c).GitStash(), len(stashes))
		if ch.tab == 0 {
			ui.Spacer(c)
			if toggleIconButton(c, "by-dir", iconFolder, L(c).GitGroupByDirectory(), a.state.ChangesByDir) {
				a.state.ChangesByDir = !a.state.ChangesByDir
				a.saveState()
			}
		}
	})
	if ch.tab == 1 {
		a.stashTabView(c, w, v, g, stashes)
	} else if len(files) == 0 {
		ui.Column(c).Grow(1).Children(func() {
			ui.Text(c, L(c).GitNoChanges()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 16)
		})
	} else {
		ch.list.Key = func(i int) any {
			r := files[i]
			return [6]any{r.g.repo, r.repo, r.group, r.header, r.dir, r.entry.Path + r.stash.Ref + r.path}
		}
		ui.List(c, &ch.list, len(files), func(i int) { a.changeRow(c, w, v, files[i]) }).Grow(1).Padding(0, 0, 8, 0)
		a.changesKeys(c, w, v, files)
	}
	// ⌘K 时在储藏分页上：切回提交分页，提交框才在
	if ch.focusMsg {
		ch.tab = 0
	}
	if ch.tab == 0 {
		a.commitBox(c, v)
	}
}

// changesKeys 是改动列表的键盘操作，照 WebStorm 的 Commit 工具窗口：焦点在列表里（点过一行）时
// ↑↓ 换文件并在 diff 标签里预览，空格勾选、取消勾选，回车打开文件。冲突文件点开是编辑器，不在 ↑↓ 之列。
// 多个仓库时 ↑↓ 跨仓库走。
func (a *app) changesKeys(c *ui.Context, w *workspace, v *filesView, rows []changeRow) {
	list := &v.ch.list
	var files []int
	cur := -1
	for i, r := range rows {
		if r.header || r.dir || r.entry.Conflict {
			continue
		}
		if v.cur != nil && v.cur.path == diffKey(r.g.absPath(r.entry.Path), changeSpec(r.g.repo, r.entry)) {
			cur = len(files)
		}
		files = append(files, i)
	}
	if len(files) == 0 {
		return
	}
	step := 0
	switch {
	case list.Shortcut(c, 0, ui.KeyDown):
		step = 1
	case list.Shortcut(c, 0, ui.KeyUp):
		step = -1
	}
	if step != 0 {
		j := cur + step
		if cur < 0 {
			j = 0
		}
		if j >= 0 && j < len(files) {
			r := rows[files[j]]
			a.openDiff(w, changeSpec(r.g.repo, r.entry), nil, true)
			list.ScrollIntoView(files[j])
			// 打开 diff 不该把焦点从列表拿走，接着按 ↑↓
			list.Focus(c)
		}
		return
	}
	if cur < 0 {
		return
	}
	r := rows[files[cur]]
	e := r.entry
	switch {
	case a.pathsControls() && list.Shortcut(c, 0, ui.KeySpace):
		r.g.setPicked(e, !r.g.picked(e))
	case list.Shortcut(c, 0, ui.KeyEnter):
		if statusLetter(e) != 'D' {
			a.openFile(w, r.g.absPath(e.Path), 0, [2]int{})
		}
	}
}

// changesTab 是改动页的一个分页：文字加个数，选中的垫一层填充底。
func changesTab(c *ui.Context, sel *int, i int, label string, n int) {
	t := c.Theme()
	active := *sel == i
	row := ui.Row(c.Key(label)).Height(sz(26)).Padding(0, 12).Gap(4).Radius(rRow).AlignItems(ui.Center).
		Role(ui.RoleTab).Label(label).Checked(active)
	bg := ui.Transparent
	switch {
	case active:
		bg = colors(t).fill
	case row.Hovered():
		bg = colors(t).wash
	}
	row.Background(row.AnimateColor("bg", bg, hover))
	row.Children(func() {
		text := ui.Text(c, label).FontSize(fsBody)
		if active {
			text.FontWeight(fwMedium)
		} else {
			text.TextColor(t.TextMuted)
		}
		if n > 0 {
			ui.Text(c, strconv.Itoa(n)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
		}
	})
	if row.Clicked() {
		*sel = i
	}
}

// changesHeader 是改动列表上方一行：当前仓库（多个仓库时可以换）、分支、领先和落后的提交数，以及刷新、储藏。
// 日志、储藏和储藏分页对着当前仓库。
func (a *app) changesHeader(c *ui.Context, w *workspace, v *filesView) {
	t := c.Theme()
	g := v.git
	st := g.status
	pad := float32(16)
	if v.multiRepo() {
		pad = 8
	}
	ui.Row(c).Height(sz(30)).Shrink(0).Padding(0, 6, 0, pad).Gap(4).AlignItems(ui.Center).Children(func() {
		a.repoPicker(c, v)
		if st == nil {
			// 多个仓库时当前仓库还没读出状态（或读失败）：只这一处写，别的仓库的改动照常列
			msg := L(c).CommonLoading()
			if g.err != "" {
				msg = g.err
			}
			ui.Text(c, msg).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).Tooltip(msg)
		} else {
			head := st.Head
			if head == "" {
				head = L(c).GitDetachedHead()
			}
			ui.Icon(c, iconBranch).FontSize(fsBody).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, head).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().Shrink(1)
			trackBadge(c, st.Ahead, st.Behind, true)
		}
		ui.Spacer(c)
		if g.busy != "" {
			busyLine(c, g)
		}
		if pressable(iconButtonSized(c, iconGitLog, L(c).GitLogTitle(), buttonBox(), iconSize)).Clicked() {
			a.openLog(w, "", "")
		}
		if pressable(iconButtonSized(c, iconRefresh, L(c).CommonRefresh(), buttonBox(), iconSize)).Clicked() {
			a.rescanRepos(v)
		}
		if a.pathsControls() && v.changeCount() > 0 && pressable(iconButtonSized(c, iconRollback, a.withKey(L(c).GitRollbackEllipsis(), "rollback"), buttonBox(), iconSize)).Clicked() {
			a.openRollback(v)
		}
		if a.pathsControls() && g.changeCount() > 0 && pressable(iconButtonSized(c, iconShelve, L(c).GitStashTip(), buttonBox(), iconSize)).Clicked() {
			a.stashPush(L(c), v, g)
		}
	})
}

// letterColor 是按状态字母给文件名的颜色，照 WebStorm：修改（含重命名）蓝、新增绿、删除灰，未跟踪和冲突红
// （WebStorm 两者也是相近的红，靠所在分组和悬停说明区分；琥珀色只给待处理）。文件树、改动、提交里的文件都用它。
func letterColor(c *ui.Context, letter byte) ui.Color {
	t := c.Theme()
	switch letter {
	case 'A':
		return colors(t).sage
	case 'D':
		return t.TextMuted
	case '?':
		return colors(t).gitUntracked
	case 'U':
		return t.Danger
	}
	return colors(t).sky
}

func statusLetter(e gitx.Entry) byte {
	return gitx.StatusLetter(e)
}

// changeRow 画改动列表的一行。
func (a *app) changeRow(c *ui.Context, w *workspace, v *filesView, r changeRow) {
	t := c.Theme()
	g := r.g
	if r.repo {
		a.repoHeaderRow(c, w, v, r)
		return
	}
	if r.header {
		open := g.groupOpen(r.group)
		head := ui.Row(c).Height(sz(26)).Padding(6, 16, 0, groupHeadPad+repoIndent(v)).Gap(6).AlignItems(ui.Center)
		head.Children(func() {
			// 箭头在最左边，点它或组名展开收起
			title := groupTitles[r.group](L(c))
			disclosure(c, open, L(c).GitExpandGroup(title), L(c).GitCollapseGroup(title))
			// 改动和未跟踪的组标题能一键全选、全不选
			if a.pathsControls() && (r.group == groupChanged || r.group == groupUntracked) {
				var in []gitx.Entry
				for _, e := range g.status.Entries {
					if !e.Conflict && e.Untracked == (r.group == groupUntracked) {
						in = append(in, e)
					}
				}
				state := g.pickState(in)
				if pickBox(c, fmt.Sprint("group-", r.group), title, state) {
					g.setPickedAll(in, state != pickAll)
				}
			}
			row := ui.Row(c.Key("title")).Gap(6).AlignItems(ui.Center).Role(ui.RoleButton).Label(title)
			row.Children(func() {
				ui.Text(c, title).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				ui.Text(c, fmt.Sprint(r.count)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
			})
			if row.Clicked() {
				*open = !*open
			}
		})
		return
	}
	if r.group == groupStash {
		a.stashRow(c, v, g, r.stash)
		return
	}
	if r.dir {
		a.changeDirRow(c, v, r)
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
	row := changeTreeFileRow(c, changeFileRowOpts{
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
		onPick:    func() { g.setPicked(e, state != pickAll) },
		stat:      stat,
	})
	if letter != 'D' {
		if !a.remoteHost() {
			a.dragPath(row, g.absPath(e.Path))
		}
	}
	if row.Clicked() {
		if e.Conflict {
			a.openFile(w, g.absPath(e.Path), 0, [2]int{})
		} else {
			a.openDiff(w, spec, nil, true)
			// 行是按钮、不拿焦点；焦点给列表，↑↓ 才能接着换
			v.ch.list.Focus(c)
		}
	}
	contextMenu(c, row, func(m *popMenu) {
		if letter != 'D' && m.Item(L(c).GitOpenFile()).Chosen() {
			a.openFile(w, g.absPath(e.Path), 0, [2]int{})
		}
		m.Separator()
		if a.pathsControls() {
			switch {
			case e.Untracked:
				if m.Item(L(c).GitAdd()).Chosen() {
					a.pathAction(L(c), g, L(c).GitAdd(), rpc.GitPathsStage, e, false)
				}
			case e.Conflict:
				ours, theirs := sideNames(L(c), g.status.Operation, g.autostash != "" && g.autostashConflicts)
				if m.Item(L(c).GitAcceptSide(ours)).Chosen() {
					a.pathAction(L(c), g, L(c).GitResolve(), rpc.GitPathsTake, e, true)
				}
				if m.Item(L(c).GitAcceptSide(theirs)).Chosen() {
					a.pathAction(L(c), g, L(c).GitResolve(), rpc.GitPathsTake, e, false)
				}
				if m.Item(L(c).GitMarkResolvedLabel()).Chosen() {
					a.pathAction(L(c), g, L(c).GitMarkResolved(), rpc.GitPathsResolve, e, false)
				}
			}
			if !e.Conflict {
				label := L(c).GitRollbackEllipsis()
				if e.Untracked {
					label = L(c).CommonDeleteEllipsis()
				}
				if m.Item(label).Keys(a.keyText("rollback")).Chosen() {
					a.openRollbackFor(g, []string{e.Path}, nil)
				}
			}
		}
		m.Separator()
		abs := g.absPath(e.Path)
		if !a.remoteHost() && letter != 'D' && m.Item(L(c).CommonRevealInFinder()).Icon(iconFolder).Chosen() {
			mygo.Shell.ShowItemInFolder(abs)
		}
		if m.Item(L(c).CommonCopyPath()).Chosen() {
			c.WriteClipboard(abs)
		}
	})
}

// changeDirRow 画按目录分组时的目录行：展开箭头、整个目录的勾选、目录名和文件数；点行展开收起。
func (a *app) changeDirRow(c *ui.Context, v *filesView, r changeRow) {
	g := r.g
	folds := g.dirFolds(r.group)
	showPick := a.pathsControls() && r.group != groupConflict
	state := pickNone
	if showPick {
		state = g.pickState(r.files)
	}
	row := changeTreeDirRow(c, changeDirRowOpts{
		key:       "dir:" + r.path,
		path:      r.path,
		name:      r.name,
		count:     len(r.files),
		indent:    groupTreeIndent() + repoIndent(v) + float32(r.depth)*treeIndent,
		folded:    folds,
		showPick:  showPick,
		pickState: state,
		onPick:    func() { g.setPickedAll(r.files, state != pickAll) },
	})
	contextMenu(c, row, func(m *popMenu) {
		if a.pathsControls() && r.group != groupConflict {
			label := L(c).GitRollbackEllipsis()
			if r.group == groupUntracked {
				label = L(c).CommonDeleteEllipsis()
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
		if !a.remoteHost() && exists && m.Item(L(c).CommonRevealInFinder()).Icon(iconFolder).Chosen() {
			mygo.Shell.ShowItemInFolder(abs)
		}
		if m.Item(L(c).CommonCopyPath()).Chosen() {
			c.WriteClipboard(abs)
		}
	})
}

func (a *app) stashRow(c *ui.Context, v *filesView, g *gitState, s gitx.Stash) {
	t := c.Theme()
	lm := L(c)
	// 储藏是整个仓库共用的：别的 worktree 里存的也列在这里，标出分支，取回前先确认
	other := ""
	if head := g.status.Head; s.Branch != "" && head != "" && s.Branch != head {
		other = s.Branch
	}
	selected := v.ch.stash != nil && v.ch.stash.repo == g.repo && v.ch.stash.stash.Hash == s.Hash && v.ch.stash.stash.Ref == s.Ref
	row := ui.Row(c.Key("stash:"+g.repo+":"+s.Hash+":"+s.Ref)).Height(sz(28)).Margin(2, 6, 0, 6).Padding(0, 8, 0, 12).Gap(6).Radius(rRow).
		AlignItems(ui.Center).Role(ui.RoleButton).Label(s.Message)
	selectedBg(c, row, selected)
	row.Children(func() {
		ui.Icon(c, iconShelve).FontSize(fsBody).TextColor(t.TextMuted).Shrink(0)
		ui.Text(c, stashTitle(s.Message)).FontSize(fsBody).SingleLine().Shrink(1).Grow(1).Tooltip(s.Message)
		if other != "" {
			ui.Text(c, other).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().Shrink(2).Tooltip(lm.GitStashOnBranch(other))
		}
		ui.Text(c, ago(L(c), s.When)).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
	})
	if row.Clicked() {
		a.selectStash(v, g, s)
		v.ch.stashLst.Focus(c)
	}
	if !a.pathsControls() {
		return
	}
	owner := a.stashOwner(v, other)
	contextMenu(c, row, func(m *popMenu) {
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
func (a *app) operationBanner(c *ui.Context, w *workspace, v *filesView, g *gitState) {
	op := g.status.Operation
	if op == "" {
		return
	}
	t := c.Theme()
	m := L(c)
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
	ui.Column(c.Key("op:"+g.repo)).Shrink(0).Margin(2, 12, 8, 12).Padding(12, 12).Gap(8).Radius(rControl).Background(t.Surface).Children(func() {
		bannerRepo(c, v, g)
		ui.Text(c, msg).FontSize(fsSmall).LineHeight(1.45)
		if !a.pathsControls() {
			return
		}
		ui.Row(c).Gap(6).Children(func() {
			cont := pressable(accentButton(c, m.CommonContinue()))
			if conflicts > 0 {
				cont.Disabled(true)
			} else if cont.Clicked() {
				a.integrateProgress(m, w, v, g, rpc.GitIntegrateContinue, op)
			}
			if (op == "rebase" || op == "cherry-pick") && pressable(textButton(c, m.GitSkipCommit())).Clicked() {
				a.integrateProgress(m, w, v, g, rpc.GitIntegrateSkip, op)
			}
			if pressable(textButton(c, m.GitAbort())).Clicked() {
				a.integrateProgress(m, w, v, g, rpc.GitIntegrateAbort, op)
			}
		})
	})
}

// autostashBanner 照 WebStorm 的 "Local changes were restored with conflicts"：这个工作区的更新、改写提交前
// 自动储藏的本地改动没干净地取回，git 把它们留在储藏里。有冲突时引去解决；解决完了 WebStorm 让你自己去删
// 那条储藏，这里给一个按钮；根本没取回时引去储藏页手动应用。
func (a *app) autostashBanner(c *ui.Context, v *filesView, g *gitState) {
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
	t := c.Theme()
	m := L(c)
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
	ui.Column(c.Key("autostash:"+g.repo)).Shrink(0).Margin(2, 12, 8, 12).Padding(12, 6, 12, 12).Gap(8).Radius(rControl).Background(t.Surface).Children(func() {
		bannerRepo(c, v, g)
		ui.Row(c).Gap(6).AlignItems(ui.Start).Children(func() {
			ui.Text(c, msg).FontSize(fsSmall).LineHeight(1.45).Grow(1).Shrink(1)
			if iconButtonSized(c, iconClose, L(c).GitDismissHint(), compactBox(), smallIcon()).Clicked() {
				g.autostash = ""
			}
		})
		ui.Row(c).Gap(6).Children(func() {
			if a.pathsControls() && g.autostashConflicts && conflicts == 0 {
				drop := pressable(accentButton(c, L(c).GitStashDeleteEllipsis()))
				if g.busy != "" && !(a.typedFetch() && a.stashWritable(v, g)) {
					drop.Disabled(true)
				}
				if drop.Clicked() {
					a.stashDrop(m, v, g, gitx.Stash{Hash: hash}, true)
				}
			}
			if pressable(textButton(c, L(c).GitViewStash())).Clicked() {
				a.useRepo(v, g)
				v.ch.tab = 1
				if idx := slices.IndexFunc(g.stashes, func(s gitx.Stash) bool { return s.Hash == hash }); idx >= 0 {
					a.selectStash(v, g, g.stashes[idx])
				}
			}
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
func bannerRepo(c *ui.Context, v *filesView, g *gitState) {
	if v.multiRepo() {
		ui.Text(c, v.repoName(g)).FontSize(fsSmall).FontWeight(fwMedium).SingleLine()
	}
}

// repoHeaderRow 是多个仓库时改动列表里一个仓库的标题：展开箭头、整个仓库的勾选、仓库名、分支和传入传出、文件数。
// 右键回滚、看日志、在访达中显示。
func (a *app) repoHeaderRow(c *ui.Context, w *workspace, v *filesView, r changeRow) {
	t := c.Theme()
	g := r.g
	name := v.repoName(g)
	head := ui.Row(c).Height(sz(28)).Padding(6, 12, 0, groupHeadPad).Gap(6).AlignItems(ui.Center)
	head.Children(func() {
		open := !g.closed
		disclosure(c, &open, L(c).GitExpandGroup(name), L(c).GitCollapseGroup(name))
		g.closed = !open
		var in []gitx.Entry
		for _, e := range g.status.Entries {
			if !e.Conflict {
				in = append(in, e)
			}
		}
		if !a.remoteHost() && len(in) > 0 {
			state := g.pickState(in)
			if pickBox(c, "repo:"+g.repo, name, state) {
				g.setPickedAll(in, state != pickAll)
			}
		}
		row := ui.Row(c.Key("title")).Gap(6).AlignItems(ui.Center).Shrink(1).Role(ui.RoleButton).Label(name)
		row.Children(func() {
			ui.Text(c, name).FontSize(fsSmall).FontWeight(fwMedium).SingleLine().Shrink(1)
			ui.Text(c, fmt.Sprint(r.count)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Shrink(0)
		})
		if row.Clicked() {
			g.closed = !g.closed
		}
		ui.Spacer(c)
		head := g.status.Head
		if head == "" {
			head = L(c).GitDetachedHead()
		}
		ui.Text(c, head).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().Shrink(2)
		trackBadge(c, g.status.Ahead, g.status.Behind, true)
	})
	contextMenu(c, head, func(m *popMenu) {
		if a.pathsControls() && m.Item(L(c).GitRollbackEllipsis()).Chosen() {
			a.openRollbackFor(g, nil, nil)
		}
		if a.remoteHost() {
			if m.Item(L(c).CommonCopyPath()).Chosen() {
				c.WriteClipboard(g.repo)
			}
			return
		}
		if m.Item(L(c).GitLogTitle()).Chosen() {
			a.useRepo(v, g)
			a.openLog(w, "", "")
		}
		m.Separator()
		if m.Item(L(c).CommonRevealInFinder()).Icon(iconFolder).Chosen() {
			mygo.Shell.ShowItemInFolder(g.repo)
		}
		if m.Item(L(c).CommonCopyPath()).Chosen() {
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
func (a *app) commitBox(c *ui.Context, v *filesView) {
	if !a.pathsControls() {
		return
	}
	ch := &v.ch
	m := L(c)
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
	hline(c)
	ui.Column(c).Shrink(0).Padding(12).Gap(8).Children(func() {
		msg := fieldArea(c, &ch.message, L(c).GitCommitMessage(), 58).FontSize(fsBody)
		if ch.focusMsg {
			msg.Focus()
			ch.focusMsg = false
		}
		// 英文的勾选项和按钮都长，一行放不下时按钮换到下一行、靠右
		ui.Row(c).Gap(8).Wrap().Justify(ui.End).AlignItems(ui.Center).Children(func() {
			amend := ch.amend
			box := ui.Checkbox(c, &amend, L(c).GitAmend())
			// 上一次提交是一个仓库的：勾了几个仓库的文件时不能改
			if !oneRepo && !ch.amend {
				box.Disabled(true).Tooltip(m.GitAmendOneRepo())
			} else if box.Changed() {
				a.setAmend(v, amend)
			}
			ui.Spacer(c)
			btn := pressable(accentButton(c, label)).Tooltip(tip)
			if strings.TrimSpace(ch.message) == "" {
				btn.Tooltip(L(c).GitMessageRequired())
			}
			if busy || len(targets) == 0 || strings.TrimSpace(ch.message) == "" || ch.amend && !oneRepo {
				btn.Disabled(true)
			} else if btn.Clicked() || a.pressedIn(msg, "sendMessage") {
				a.commit(m, v)
			}
		})
	})
}

// --- diff 标签页

func (a *app) diffView(c *ui.Context, v *filesView, d *fileDoc) {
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
		df.state.RenderHunkMark = func(c *ui.Context, btn ui.Element, act *editor.DiffHunkActions) {
			t := c.Theme()
			btn.Width(24).Radius(rSmall).AlignItems(ui.Center).Justify(ui.Center).Label(L(c).GitRollbackChange()).Tooltip(L(c).GitRollbackChange())
			if btn.Hovered() {
				btn.Background(colors(t).wash)
			}
			btn.Children(func() { ui.Icon(c, iconRevertHunk).FontSize(iconSize).TextColor(t.TextMuted) })
			if btn.Clicked() {
				a.revertHunk(L(c), v, d, act.Index)
			}
		}
	}
	if writable {
		df.state.RenderHunkActions = func(c *ui.Context, bar ui.Element, act *editor.DiffHunkActions) {
			t := c.Theme()
			bar.Row().Gap(4)
			bar.Children(func() {
				btn := ui.ButtonBase(c.Key("revert")).Padding(0, 8).Height(sz(20)).Radius(rSmall).Background(t.Surface).Label(L(c).GitRollbackChange())
				btn.Children(func() { ui.Text(c, L(c).GitRollback()).FontSize(fsSmall) })
				if btn.Clicked() {
					a.revertHunk(L(c), v, d, act.Index)
				}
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
	editor.DiffView(c.Key(d.path), &df.state).Grow(1)
	if s := df.state.Split; !df.state.SplitDragging && s != 0 && s != a.state.DiffSplit {
		a.state.DiffSplit = s
		a.saveState()
	}
	d.shown++
	if !df.jumped {
		// 第一帧还没有尺寸，跳到改动要等排过版
		if d.shown < 2 {
			c.AnimationFrame()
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
func diffSeparator(c *ui.Context, sep ui.Element, s *editor.DiffSeparator) {
	t := c.Theme()
	sep.Padding(4)
	sep.Children(func() {
		ui.Row(c).Grow(1).AlignSelf(ui.Stretch).AlignItems(ui.Center).Gap(2).Padding(0, 6).Radius(rRow).Background(colors(t).wash).Children(func() {
			if s.Lines == 0 {
				ui.Text(c, s.Header).Font(monoFont).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1)
				return
			}
			if !s.First && pressable(iconButtonSized(c.Key("down"), iconDown, L(c).GitExpandDown(), miniBox(), fsSmall)).Clicked() {
				s.ExpandDown()
			}
			if !s.Last && pressable(iconButtonSized(c.Key("up"), iconUp, L(c).GitExpandUp(), miniBox(), fsSmall)).Clicked() {
				s.ExpandUp()
			}
			b := ui.Box(c.Key("all")).Padding(2, 6).Radius(rSmall).Role(ui.RoleButton).Label(L(c).GitExpandAll())
			b.Children(func() { ui.Text(c, L(c).GitUnchangedLines(s.Lines)).FontSize(fsSmall).TextColor(t.TextMuted) })
			if b.Clicked() {
				s.ExpandAll()
			}
		})
	})
}

// diffBar 是 diff 上方的一行：路径、第几处改动、上一处 / 下一处、排版和忽略空白、在编辑器里打开。
func (a *app) diffBar(c *ui.Context, w *workspace, v *filesView, d *fileDoc) {
	t := c.Theme()
	df := d.diff
	ui.Row(c).Height(sz(36)).Shrink(0).Padding(0, 8, 0, 8).Gap(4).AlignItems(ui.Center).Children(func() {
		// 上一处、下一处放在最左边（照 WebStorm 的 diff 工具栏），到头了换到同一组的上一个、下一个文件
		if pressable(iconButtonSized(c, iconArrowUp, a.withKey(L(c).GitPreviousChange(), "prevChange"), buttonBox(), iconSize)).Clicked() {
			a.stepDiff(L(c), w, v, d, -1)
		}
		if pressable(iconButtonSized(c, iconArrowDown, a.withKey(L(c).GitNextChange(), "nextChange"), buttonBox(), iconSize)).Clicked() {
			a.stepDiff(L(c), w, v, d, 1)
		}
		// 点路径弹出同一组的文件，在这个标签里换着看
		group := diffGroup(v, df)
		pathTip := L(c).GitSwitchFileTip(a.keyText("nextChange"), a.keyText("prevChange"))
		if df.orig != "" && df.orig != df.rel {
			pathTip = gitRenamePath(df.orig, df.rel) + "\n" + pathTip
		}
		path := ui.Row(c.Key("diff-file")).Gap(4).Padding(2, 6).Radius(rSmall).AlignItems(ui.Center).Shrink(1).
			Role(ui.RoleButton).Label(L(c).GitSwitchFile()).Tooltip(pathTip)
		if path.Hovered() && len(group) > 1 {
			path.Background(t.SurfaceHover)
		}
		path.Children(func() {
			ui.Text(c, gitDiffPath(df.orig, df.rel)).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().Shrink(1)
			if len(group) > 1 {
				ui.Icon(c, iconDown).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
			}
		})
		if len(group) > 1 {
			relCount := map[string]int{}
			for _, s := range group {
				relCount[s.rel]++
			}
			lm := L(c)
			menuButton(c, path, func(m *popMenu) {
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
					}
				}
			})
		}
		if !df.plainChanges() {
			ui.Text(c, df.tabLabel(L(c))).FontSize(fsSmall).TextColor(t.TextMuted).Padding(2, 6).Radius(rSmall).Background(t.Surface).Shrink(0)
		}
		if base := df.worktreeBase; base != nil && base.file.Kind == "gitlink" && base.file.Dirty {
			ui.Text(c, L(c).LogUncommitted()).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
		}
		if d.kind == docDiff {
			n := len(df.state.Hunks())
			var msg string
			if n > 0 {
				added, deleted := df.state.Stats()
				msg = L(c).GitChangeStats(min(df.hunk+1, n), n, added, deleted)
			} else {
				msg = gitDiffZeroMsg(L(c), df)
			}
			ui.Text(c, msg).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine().Shrink(1).Padding(0, 0, 0, 8)
		}
		ui.Spacer(c)
		// 排版和忽略空白只对文字的 diff 有用
		if d.kind != docImageDiff {
			split := df.state.Layout == editor.DiffSplit
			if toggleChip(c, L(c).GitSideBySide(), L(c).GitSideBySideTip(), split) {
				if split {
					df.state.Layout = editor.DiffUnified
				} else {
					df.state.Layout = editor.DiffSplit
				}
			}
			if toggleChip(c, L(c).GitIgnoreWhitespace(), L(c).GitIgnoreWhitespaceTip(), df.state.IgnoreWhitespace) {
				a.toggleIgnoreSpace(d)
			}
		}
		if df.worktreeBase != nil && pressable(iconButtonSized(c, iconRefresh, L(c).CompareRefresh(), compactBox(), smallIcon())).Clicked() {
			a.refreshWorktreeDiff(w, v, d)
		}
		if df.worktree() && a.pathsControls() && pressable(iconButtonSized(c, iconRollback, L(c).GitRollbackFile(), compactBox(), smallIcon())).Clicked() {
			a.rollbackDiffFile(w, v, d)
		}
		canOpen := df.worktreeBase == nil || df.worktreeBase.file.Kind == "file"
		if pressable(iconButtonSized(c, iconOpen, a.withKey(L(c).GitOpenInEditor(), "diffOpenFile"), compactBox(), smallIcon())).Disabled(!canOpen).Clicked() {
			a.diffToEditor(w, v, d)
		}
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
func (a *app) gitShortcuts(c *ui.Context, w *workspace, v *filesView) {
	d := v.cur
	if d != nil && d.diff != nil {
		switch {
		case a.pressed(c, "nextChange"):
			a.stepDiff(L(c), w, v, d, 1)
		case a.pressed(c, "prevChange"):
			a.stepDiff(L(c), w, v, d, -1)
		case a.pressed(c, "diffOpenFile"):
			a.diffToEditor(w, v, d)
		case a.pressed(c, "rollback") && d.diff.worktree() && d.kind == docDiff:
			if hunks := d.diff.state.Hunks(); d.diff.hunk < len(hunks) {
				a.revertHunk(L(c), v, d, d.diff.hunk)
			}
		}
	}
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
func treeDirLabel(c *ui.Context, name string, n int, tip string) {
	t := c.Theme()
	dirGlyph(c, name, iconSize)
	label := ui.Text(c, name).FontSize(fsBody).SingleLine().Shrink(1)
	if tip != "" {
		label.Tooltip(tip)
	}
	ui.Text(c, fmt.Sprint(n)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Shrink(0)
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
}

// changeTreeDirRow 是改动列表与回滚对话框共用的目录行：整行悬停高亮、点击展开收起，
// 左侧展开箭头与可选勾选框各自接住点击不误触整行。
func changeTreeDirRow(c *ui.Context, o changeDirRowOpts) ui.Element {
	row := ui.Row(c.Key(o.key)).Height(sz(28)).Margin(2, 6, 0, 6).Padding(0, 8, 0, o.indent).
		Gap(6).Radius(rRow).AlignItems(ui.Center).Role(ui.RoleButton).Label(o.path)
	selectedBg(c, row, false)
	row.Children(func() {
		open := !o.folded[o.path]
		disclosure(c, &open, L(c).GitExpandPath(o.path), L(c).GitCollapsePath(o.path))
		if open == o.folded[o.path] {
			o.folded[o.path] = !open
		}
		if o.showPick {
			if pickBox(c, "dir:"+o.path, o.path, o.pickState) && o.onPick != nil {
				o.onPick()
			}
		}
		treeDirLabel(c, o.name, o.count, "")
	})
	if row.Clicked() {
		o.folded[o.path] = !o.folded[o.path]
	}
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
func changeTreeFileRow(c *ui.Context, o changeFileRowOpts) ui.Element {
	t, p := c.Theme(), colors(c.Theme())
	e := o.entry
	letter := statusLetter(e)
	color := letterColor(c, letter)
	row := ui.Row(c.Key(o.key)).Height(sz(28)).Margin(2, 6, 0, 6).Padding(0, 8, 0, o.indent).Gap(6).Radius(rRow).
		AlignItems(ui.Center).Role(ui.RoleButton).Label(o.label)
	selectedBg(c, row, o.selected)
	row.Children(func() {
		if o.tree {
			// 文件没有展开箭头，留出同样的宽度，勾选框和同一层的目录对齐
			ui.Box(c).Width(miniBox()).Shrink(0)
		}
		if o.showPick {
			if pickBox(c, o.pickKey, e.Path, o.pickState) && o.onPick != nil {
				o.onPick()
			}
		}
		changeGlyph(c, e.Path, e.IsDir(), letter == 'D')
		name := ui.Text(c, o.name).FontSize(fsBody).SingleLine().Shrink(1).TextColor(color).Tooltip(gitStatusTooltip(L(c), letter, e.Orig, e.Path, false))
		if letter == 'D' {
			name.Strikethrough().TextColor(t.TextMuted)
		}
		if dir := filepath.Dir(strings.TrimSuffix(e.Path, "/")); dir != "." && !o.tree {
			ui.Text(c, dir).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().Shrink(2)
		}
		if origin := gitRenameOrigin(L(c), e.Orig, e.Path); origin != "" {
			ui.Text(c, origin).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().MinWidth(sz(48)).Shrink(2).Tooltip(gitRenamePath(e.Orig, e.Path))
		}
		ui.Spacer(c)
		if o.stat != nil && !o.stat.Binary {
			if o.stat.Added > 0 {
				ui.Text(c, fmt.Sprintf("+%d", o.stat.Added)).FontSize(fsSmall).FontFeatures("tnum").TextColor(p.sage).Shrink(0)
			}
			if o.stat.Deleted > 0 {
				ui.Text(c, fmt.Sprintf("−%d", o.stat.Deleted)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.Danger).Shrink(0)
			}
		}
	})
	return row
}

// pickBox 是改动列表里的勾选框：空框、勾上（强调色加对勾）、部分勾上（强调色加横线）。返回这一帧是否点了它。
func pickBox(c *ui.Context, key, name string, state int) bool {
	t := c.Theme()
	on := state == pickAll
	box := ui.CheckboxBase(c.Key("pick:"+key), &on).Size(14, 14).Radius(rSmall).Label(L(c).GitPickLabel(name))
	if state == pickSome {
		box.Mixed()
	}
	accent, fg, line := t.Accent, t.AccentText, colors(t).faint
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		if state == pickNone {
			p.Stroke(r, line, 4, 1.2)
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
	return box.Changed()
}

// imageDiffView 是图片的 diff：左右两张图对照（照 WebStorm），各自标出版本、尺寸和文件大小；
// 透明的地方垫棋盘格，看得出哪里是透明的。
func imageDiffView(c *ui.Context, d *fileDoc) {
	t := c.Theme()
	df := d.diff
	m := L(c)
	newLabel := m.GitImageCurrent()
	if !df.worktree() {
		newLabel = m.GitImageNow(shortRev(m, df.newRev))
	}
	oldLabel := m.GitImageBefore()
	if df.oldRev != "" {
		oldLabel = m.GitImageBeforeRev(shortRev(m, df.oldRev))
	}
	ui.Row(c).Grow(1).AlignItems(ui.Stretch).Children(func() {
		for i, side := range df.images {
			if i == 1 {
				vline(c)
			}
			label := oldLabel
			if i == 1 {
				label = newLabel
			}
			ui.Column(c.Key(fmt.Sprint("img-", i))).Grow(1).Shrink(1).Basis(0).Padding(12, 16).Gap(8).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, label).FontSize(fsBody).FontWeight(fwMedium)
					switch {
					case side.size < 0 && i == 0:
						ui.Text(c, L(c).GitNewFile()).FontSize(fsSmall).TextColor(colors(t).sage)
					case side.size < 0:
						ui.Text(c, L(c).GitDeleted()).FontSize(fsSmall).TextColor(t.Danger)
					case side.img != nil:
						ui.Text(c, fmt.Sprintf("%d×%d", side.w, side.h)).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted)
						ui.Text(c, byteSize(side.size)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
						if side.anim != nil {
							ui.Text(c, m.GitFrameCount(len(side.anim.delays))).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
						}
					}
				})
				ui.Box(c).Grow(1).Center().Children(func() {
					switch {
					case side.err != "":
						ui.Text(c, m.GitImageUnreadable(side.err)).FontSize(fsSmall).TextColor(t.TextMuted)
					case side.img != nil:
						// 位图按 2 倍屏解码，按一半的尺寸显示才是原大
						w, h := side.img.Size()
						on := colors(t).fillHi
						anim, ck := side.anim, &df.checkers[i]
						ui.Box(c).Shrink(1).Draw(func(p *ui.Painter, r ui.Rect) {
							// 先换帧，下面的图片元素画的就是这一帧
							animate(p, anim)
							cols, rows := int(r.W/checkerTile)+1, int(r.H/checkerTile)+1
							p.Clip(r, 0, func() {
								p.ImageRegion(ck.get(cols, rows, on), ui.Rect{}, ui.Rect{X: r.X, Y: r.Y, W: float32(cols * checkerTile), H: float32(rows * checkerTile)}, ui.ImageOptions{})
							})
						}).Children(func() {
							ui.Image(c, side.img).Fit(ui.Contain).MaxWidth(float32(w) / 2).MaxHeight(float32(h) / 2).Shrink(1)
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
