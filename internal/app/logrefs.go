package app

import (
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/gitx"
)

// Git 日志左边的分支树，照 WebStorm：HEAD（当前分支）、本地、远程（按远端分组）、标签。
// 点一项只看它的提交，再点一次回到全部分支。

func (a *app) logRefs(v *filesView, d *fileDoc) {
	ld := d.log
	g := v.repoOrGone(ld.root)
	if g.branches.list == nil && !g.branches.loading {
		a.loadBranches(g)
	}
	if ld.refsOpen == nil {
		ld.refsOpen = map[string]bool{"local": true, "repos": true}
	}
	ui.Box().Style(style.Height(sz(40)), style.NoShrink(true), style.Padding(0, 8), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		fieldInput(&ld.refQuery, L().LogFilterRefs())
	})
	query := strings.ToLower(strings.TrimSpace(ld.refQuery))
	match := func(name string) bool { return query == "" || strings.Contains(strings.ToLower(name), query) }
	// 筛选时各组都展开，只列出对得上的
	open := func(key string) bool { return query != "" || ld.refsOpen[key] }
	// 单击只看这一个（再点一次回到全部），⌘ 单击照 WebStorm 加进或移出已选的几个
	pick := func(ref string, add bool) {
		sel := ld.filter.Branches
		switch {
		case add && slices.Contains(sel, ref):
			sel = slices.DeleteFunc(slices.Clone(sel), func(s string) bool { return s == ref })
		case add:
			sel = append(slices.Clone(sel), ref)
		case len(sel) == 1 && sel[0] == ref:
			sel = nil
		default:
			sel = []string{ref}
		}
		ld.filter.Branches, ld.head = sel, false
		a.loadLog(v, d, false)
	}
	picked := func(ref string) bool { return slices.Contains(ld.filter.Branches, ref) }
	var local, remote []gitx.Branch
	for _, b := range g.branches.list {
		if !match(b.Name) {
			continue
		}
		if b.Remote {
			remote = append(remote, b)
		} else {
			local = append(local, b)
		}
	}
	var tags []string
	for _, tag := range g.branches.tags {
		if match(tag) {
			tags = append(tags, tag)
		}
	}
	// 先排成一列行，再交给列表：列表能拿焦点，方向键才有地方收
	var items []refItem
	group := func(key, label string, n, indent, parent int) (int, bool) {
		items = append(items, refItem{key: "g:" + key, group: key, label: label, n: n, indent: indent, parent: parent, open: open(key), fixed: query != ""})
		return len(items) - 1, open(key)
	}
	ref := func(key, label, name string, indent, parent int, r string, mark func()) {
		items = append(items, refItem{key: key, label: label, name: name, indent: indent, parent: parent, ref: r, mark: mark})
	}
	// 多个仓库：最上面一组选仓库，一次看一个仓库的日志。文件历史对着文件所在的仓库，不能换
	if v.multiRepo() && ld.filter.Path == "" {
		var repos []*gitState
		for _, r := range v.repos.list {
			if match(v.repoName(r)) {
				repos = append(repos, r)
			}
		}
		if gi, ok := group("repos", L().LogRepos(), len(repos), 0, -1); ok {
			for _, r := range repos {
				name := v.repoName(r)
				items = append(items, refItem{key: "repo:" + r.repo, label: name, name: L().LogRepo(name), indent: 1, parent: gi, repo: r})
			}
		}
	}
	if query == "" {
		label := L().LogHead()
		if cur, ok := currentBranch(g.branches.list); ok {
			label = L().LogHeadBranch(cur.Name)
		}
		ref("HEAD", label, label, 0, -1, "HEAD", nil)
	}
	if gi, ok := group("local", L().BranchLocal(), len(local), 0, -1); ok {
		for _, b := range local {
			ref("l:"+b.Name, b.Name, L().LogLocalBranch(b.Name), 1, gi, branchRef(b), refMark(b))
		}
	}
	if gi, ok := group("remote", L().BranchRemote(), len(remote), 0, -1); ok {
		// 按远端分组：origin/main 放在 origin 下面
		var remotes []string
		for _, b := range remote {
			r, _, _ := strings.Cut(b.Name, "/")
			if !slices.Contains(remotes, r) {
				remotes = append(remotes, r)
			}
		}
		for _, r := range remotes {
			ri, ok := group("remote:"+r, r, -1, 1, gi)
			if !ok {
				continue
			}
			for _, b := range remote {
				if rest, ok := strings.CutPrefix(b.Name, r+"/"); ok {
					ref("r:"+b.Name, rest, L().LogRemoteBranch(b.Name), 2, ri, branchRef(b), nil)
				}
			}
		}
	}
	if gi, ok := group("tags", L().LogTags(), len(tags), 0, -1); ok {
		for _, tag := range tags {
			ref("t:"+tag, tag, L().LogTag(tag), 1, gi, "refs/tags/"+tag, nil)
		}
	}
	list := &ld.refList
	list.Key = func(i int) any { return items[i].key }
	ui.List(list, len(items), func(i int) {
		it := items[i]
		cursor := it.key == ld.refCursor && list.FocusWithin()
		if it.group != "" {
			if a.refGroupAt(it, cursor) {
				ld.toggleGroup(it)
				ld.refCursor = it.key
				list.Focus()
			}
			return
		}
		if it.repo != nil {
			if ok, _ := a.refRow(it, it.repo.repo == ld.root, cursor); ok {
				a.useRepo(v, it.repo)
				ld.refCursor = it.key
				list.Focus()
			}
			return
		}
		if ok, add := a.refRow(it, picked(it.ref), cursor); ok {
			pick(it.ref, add)
			ld.refCursor = it.key
			// 行是按钮、不拿焦点；焦点给列表，方向键才能接着用
			list.Focus()
		}
	}).Style(style.Grow(1), style.Padding(0, 6, 12, 6))
	a.refKeys(v, d, items)
}

// refItem 是分支树的一行：组（group 非空）或一个分支、标签。
type refItem struct {
	key    string // 列表里的键：组是 g:<组>，分支和标签带种类前缀
	group  string // 组的键（refsOpen 里的），分支和标签是空的
	label  string
	name   string // 读屏念的名字
	n      int    // 组里有几项，-1 不显示
	indent int
	parent int // 上一层组所在的行，-1 是顶层
	open   bool
	fixed  bool      // 筛选时各组都展开、收不起来：点击、←、回车都不改 refsOpen，清掉筛选后还是原来的样子
	ref    string    // 日志按它筛选的引用名
	repo   *gitState // "仓库"组里的一个仓库：点了换成看它的日志
	mark   func()
}

// toggleGroup 展开或收起一组；筛选时不动（见 refItem.fixed）。点击、←、回车都走这里。
func (ld *logDoc) toggleGroup(it refItem) {
	if !it.fixed {
		ld.refsOpen[it.group] = !it.open
	}
}

// refKeys 是分支树的方向键，照 WebStorm 的树：↑↓ 换行，停在分支、标签上就只看它的提交；
// → 展开组、在展开的组上进到第一项、在分支上到右边的提交列表；← 收起组、回到上一层组；回车在组上展开或收起，在分支上和单击一样：只看它，已经只看它时回到全部分支。
func (a *app) refKeys(v *filesView, d *fileDoc, items []refItem) {
	ld := d.log
	list := &ld.refList
	cur := slices.IndexFunc(items, func(it refItem) bool { return it.key == ld.refCursor })
	if cur < 0 && len(ld.filter.Branches) > 0 {
		// 还没用键盘走过（比如从提交列表按 ← 过来）：从正在看的那个分支起步
		cur = slices.IndexFunc(items, func(it refItem) bool { return it.ref == ld.filter.Branches[0] })
	}
	move := func(j int) {
		if j < 0 || j >= len(items) {
			return
		}
		it := items[j]
		ld.refCursor = it.key
		list.ScrollIntoView(j)
		// 和分支一样，走到仓库上就换过去
		if it.repo != nil && it.repo.repo != ld.root {
			a.useRepo(v, it.repo)
			return
		}
		if it.ref != "" && !(len(ld.filter.Branches) == 1 && ld.filter.Branches[0] == it.ref) {
			ld.filter.Branches, ld.head = []string{it.ref}, false
			a.loadLog(v, d, false)
		}
	}
	switch {
	case list.Shortcut(0, ui.KeyDown):
		move(cur + 1)
	case list.Shortcut(0, ui.KeyUp):
		move(max(cur-1, 0))
	case cur >= 0 && list.Shortcut(0, ui.KeyRight):
		it := items[cur]
		switch {
		case it.group != "" && !it.open:
			ld.refsOpen[it.group] = true
		case it.group != "":
			if cur+1 < len(items) && items[cur+1].parent == cur {
				move(cur + 1)
			}
		default:
			ld.focusList = true
		}
	case cur >= 0 && list.Shortcut(0, ui.KeyLeft):
		it := items[cur]
		switch {
		// 筛选时各组都展开、收不起来，只回到上一层
		case it.group != "" && it.open && !it.fixed:
			ld.toggleGroup(it)
		case it.parent >= 0:
			ld.refCursor = items[it.parent].key
			list.ScrollIntoView(it.parent)
		}
	// 收不起来的组上回车什么也不做，不接这个键
	case cur >= 0 && !items[cur].fixed && list.Shortcut(0, ui.KeyEnter):
		it := items[cur]
		if it.group != "" {
			ld.toggleGroup(it)
			break
		}
		ld.refCursor = it.key
		if it.repo != nil {
			a.useRepo(v, it.repo)
			break
		}
		if len(ld.filter.Branches) == 1 && ld.filter.Branches[0] == it.ref {
			ld.filter.Branches, ld.head = nil, false
		} else {
			ld.filter.Branches, ld.head = []string{it.ref}, false
		}
		a.loadLog(v, d, false)
	}
}

// branchRef 是日志按分支筛选用的完整引用名：分支和标签同名时 git 会取标签。
func branchRef(b gitx.Branch) string {
	if b.Remote {
		return "refs/remotes/" + b.Name
	}
	return "refs/heads/" + b.Name
}

// refShort 是筛选栏上显示的名字。
func refShort(ref string) string {
	for _, p := range []string{"refs/heads/", "refs/remotes/", "refs/tags/"} {
		if s, ok := strings.CutPrefix(ref, p); ok {
			return s
		}
	}
	return ref
}

// refMark 是本地分支名后面的小字：当前分支。
func refMark(b gitx.Branch) func() {
	if !b.Current {
		return nil
	}
	return func() {
		ui.Text(L().LogCurrent()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
	}
}

// refGroupAt 是可以展开的一组，返回这一帧是否点了它；cursor 是键盘停在这一行。
func (a *app) refGroupAt(it refItem, cursor bool) bool {
	// TODO(mygo 1.0): .Padding(4 + float32(it.indent)*treeIndent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	row := ui.Row().Key(it.key).Style(style.Height(sz(26)), style.Margin(2, 0, 0, 0), style.Padding(0, 8, 0, 4+float32(it.indent)*treeIndent), style.Gap(4), style.Radius(rRow), style.Align(style.Center)).
		Role(ui.RoleButton).Label(it.label)
	selectedBg(row, cursor)
	row.Children(func() {
		chevron := iconChevron
		if it.open {
			chevron = iconDown
		}
		ui.Icon(chevron).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		ui.Text(it.label).Style(style.FontSize(fsBody), style.SingleLine(true), style.Shrink(1))
		if it.n >= 0 {
			ui.Text(strconv.Itoa(it.n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		}
	})
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	return row.Clicked()
}

// refRow 是一个分支或标签，返回这一帧是否点了它；it.name 是读屏念的名字，带上种类免得和别处同名。
func (a *app) refRow(it refItem, selected, cursor bool) (clicked, add bool) {
	// TODO(mygo 1.0): .Padding(20 + float32(it.indent)*treeIndent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	row := ui.Row().Key(it.key).Style(style.Height(sz(26)), style.Margin(2, 0, 0, 0), style.Padding(0, 8, 0, 20+float32(it.indent)*treeIndent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).
		Role(ui.RoleButton).Label(it.name).Tooltip(it.label)
	selectedBg(row, selected || cursor)
	row.Children(func() {
		ui.Text(it.label).Style(style.FontSize(fsCode), style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.Grow(1))
		if it.mark != nil {
			it.mark()
		}
	})
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	if !row.Clicked() {
		return false, false
	}
	// TODO(mygo 1.0): ClickModifiers is gone: in the element's .OnClick, ui.Current().Modifiers() returns the keys its click was made with
	return true, row.ClickModifiers()&ui.Cmd != 0
}
