package app

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// 分支比较的标签页，照 WebStorm：
//   - 和当前分支比较：两边各自独有的提交，选中提交看它改的文件；
//   - 和工作区比较：工作区（含没提交的改动）和那个分支不同的文件。
// 点文件打开 diff，F7 在同一组文件之间跳。

type compareDoc struct {
	worktree                       *gitx.WorktreeComparison
	read                           gitRead
	request                        appRequest
	repository                     *gitState
	loading, loaded, resume, drawn bool
	err                            string
	otherOID, curOID               string
	moreOther, moreCur             bool
	epoch                          uint64 // 本地重读的代次，旧结果不能盖住后来的 Fetch
	root                           string // 仓库根目录
	other, cur                     string
	files                          bool
	onlyOther                      []gitx.CommitInfo
	onlyCur                        []gitx.CommitInfo
	changes                        []gitx.FileChange
	commit                         *commitView // 右边看着的提交
	picked                         []string    // ⌘、⇧ 点选的多个提交，都在同一边；空时选中的就是 commit
	anchor                         string      // ⇧ 点选范围的起点
	navTrail                       []string    // 沿 → 跳父提交时记录的来源子提交栈，供 ← 原路退回
	queryOther                     string      // 两栏各自的搜索词，只筛这一栏显示的提交
	queryCur                       string
	list                           *ui.ScrollState
	folded                         map[string]bool // 文件树里收起的目录
	cursor                         string          // 和工作区比较时键盘停在的文件
	listOther                      *ui.ScrollState // 只在 other 里的提交
	listOtherEl                    ui.Element
	listCur                        *ui.ScrollState // 只在 cur 里的提交
	listCurEl                      ui.Element
}

// commitView 是选中的一个或多个提交及改动文件；commits 长度 > 1 时为多选聚合视图（按提交先后从早到晚排列）。
type commitView struct {
	diffBase   *string
	read       gitRead
	loading    bool
	root       string // 仓库根目录
	info       gitx.CommitInfo
	commits    []gitx.CommitInfo // 多选时的全部提交（commits[0] 最早、commits[len-1] 最新）；单选为空
	multiSpecs []diffSpec        // 多选时与 files 一一对应的精确 diffSpec
	files      []gitx.FileChange
	err        string
	list       *ui.ScrollState
	folded     map[string]bool // 文件树里收起的目录
	focus      bool            // 在提交列表里按了 Tab：文件列表建出来时拿焦点
	cursor     string          // 键盘停在的行（目录 "dir:<path>" 或文件路径）
}

func compareKey(root, other, cur string, files bool) string {
	if files {
		return "compare:files:" + other + "@" + root
	}
	return "compare:" + other + ".." + cur + "@" + root
}

func (a *app) openCompare(w *workspace, other, cur string, files bool) {
	if a.remoteHost() && !a.targetGitReady() {
		a.targetFileUnsupported("git.compare")
		return
	}
	// 比较要整块地方看上下两栏，底部的日志浮层盖着下半截，先收起
	a.setLogPanel(false)
	prev := a.docReturnTarget(w)
	v := a.showFiles(w)
	key := compareKey(v.git.repo, other, cur, files)
	for _, d := range v.docs {
		if d.path == key {
			a.clearParkedPreviewForKey(w, docKey(d))
			a.activateExistingTabInLayout(w, docKey(d))
			if w.ID == a.selected {
				a.blurVisibleWebView(w, docKey(d))
			}
			v.cur = d
			a.rememberTabReturn(w, docKey(d), prev)
			return
		}
	}
	a.clearParkedPreviewForKey(w, "")
	d := &fileDoc{fileDocument: &fileDocument{path: key, started: true}, comp: &compareDoc{root: v.git.repo, other: other, cur: cur, files: files}}
	if prev != docKey(d) {
		d.returnKey = prev
	}
	if w.ID == a.selected {
		a.blurVisibleWebView(w, docKey(d))
	}
	v.insertDoc(d)
	a.loadCompare(v, d)
}

// refsChanged 在 fetch、拉取、推送等改了引用的操作之后，重读一个项目里所有依赖引用的界面：
// 分支按钮的传入传出、分支弹窗、分支比较、按分支名比较的 diff、日志和文件历史。
// 比较里对着某一端顶端提交打开的 diff 不在这里重读（两边都是哈希），等比较结果回来后跟着新顶端走。
// 同一项目的工作区共用引用，别的工作区里开着的也要重读。
func (a *app) refsChanged(projectID string) {
	for _, w := range a.byProject[projectID] {
		v := a.files[w.ID]
		if v == nil {
			continue
		}
		for _, g := range v.repos.list {
			if tr := a.track[trackKey(&w, g.repo)]; tr != nil {
				tr.resetPoll()
			}
			if g.branches.list != nil {
				a.loadBranches(g)
			}
		}
		for _, d := range v.docs {
			switch {
			case d.comp != nil:
				a.loadCompare(v, d)
			case d.diff != nil && d.kind != docLoading && !d.diff.fixedRevs():
				a.loadDiff(v, d)
			}
		}
		for _, d := range v.logs {
			if d.log == nil {
				continue
			}
			if d.log.loading {
				d.log.again = true
				continue
			}
			a.reloadLog(v, d)
		}
	}
	a.reloadOpenPush(projectID)
}

func (a *app) loadCompare(v *filesView, d *fileDoc) {
	if a.remoteHost() {
		if d.comp.files {
			a.loadTargetWorktreeCompare(v, d)
			return
		}
		a.loadTargetCompare(v, d)
		return
	}
	cd := d.comp
	cd.epoch++
	epoch := cd.epoch
	root := cd.root
	other, cur := cd.other, cd.cur
	go func() {
		ctx := context.Background()
		var onlyOther, onlyCur []gitx.CommitInfo
		var changes []gitx.FileChange
		var err error
		otherOID, curOID := "", ""
		if cd.files {
			changes, err = gitx.DiffWithWorkingTree(ctx, root, other)
		} else if onlyOther, err = gitx.CommitsBetween(ctx, root, cur, other, 1000); err == nil {
			onlyCur, err = gitx.CommitsBetween(ctx, root, other, cur, 1000)
		}
		if err == nil {
			// 顶端提交用来判断开着的 diff 要不要跟着分支走；解析失败就留着上次的
			if oid, e := gitx.ResolveBranchCommit(ctx, root, other); e == nil {
				otherOID = oid
			}
			if oid, e := gitx.ResolveBranchCommit(ctx, root, cur); e == nil {
				curOID = oid
			}
		}
		a.update(func() {
			if cd.epoch != epoch || d.comp != cd || !slices.Contains(v.docs, d) {
				return
			}
			// 读的时候用户点了交换：结果跟着对调
			if cd.other != other {
				onlyOther, onlyCur = onlyCur, onlyOther
				otherOID, curOID = curOID, otherOID
			}
			if err != nil {
				d.kind, d.err = docError, errtext.Text(err)
				return
			}
			prevOther, prevCur := cd.otherOID, cd.curOID
			if otherOID == "" {
				otherOID = prevOther
			}
			if curOID == "" {
				curOID = prevCur
			}
			cd.onlyOther, cd.onlyCur, cd.changes = onlyOther, onlyCur, changes
			cd.otherOID, cd.curOID = otherOID, curOID
			// 刷新后已经不在两边的提交（比如 cherry-pick 过去了）不再算选中
			cd.picked = slices.DeleteFunc(cd.picked, func(h string) bool {
				has := func(x gitx.CommitInfo) bool { return x.Hash == h }
				return !slices.ContainsFunc(onlyOther, has) && !slices.ContainsFunc(onlyCur, has)
			})
			d.kind = docCompare
			a.followCompareDiffs(v, d, prevOther, prevCur)
		})
	}()
}

// followCompareDiffs 在比较重读之后，把开着的 diff 对齐到新的分支顶端。
// 提交哈希的内容不会变，所以 Fetch、更新之后 diff 标签会停在旧顶端；当时看的正是移动前的顶端时，改看新顶端里的同一个文件。
// 更早的提交不动。和工作区比较的 diff 按分支名或新的基线重读。
func (a *app) followCompareDiffs(v *filesView, d *fileDoc, prevOther, prevCur string) {
	cd := d.comp
	if cd == nil {
		return
	}
	if cd.files {
		a.syncCompareFileDiff(v, cd)
		return
	}
	doc, info, prev, ok := compareTipDiff(v, cd, prevOther, prevCur)
	a.followCompareSelection(cd, prevOther, prevCur)
	if !ok {
		return
	}
	if a.remoteHost() {
		a.followTargetCompareDiff(v, d, doc, info, prev)
		return
	}
	w := a.workspace(v.wsID)
	if w == nil {
		return
	}
	rel, root := doc.diff.rel, cd.root
	go func() {
		files, err := gitx.CommitFiles(context.Background(), root, info.Hash)
		a.update(func() {
			if !compareTipCurrent(v, d, cd, doc, prev, rel) {
				return
			}
			if err != nil {
				return
			}
			// 这次读完时顶端又往前了：丢掉这次，按比较里现在的顶端再跟
			if info.Hash != cd.otherOID && info.Hash != cd.curOID {
				a.followCompareDiffs(v, d, prevOther, prevCur)
				return
			}
			specs := commitSpecs(root, info, files)
			for _, s := range specs {
				if s.rel == rel {
					a.reopenDiff(w, v, s, specs, true)
					return
				}
			}
			// 新顶端没改这个文件：改成两边分支上这个文件的差别，之后引用再动还会重读
			spec := diffSpec{root: root, rel: rel, oldRev: cd.cur, newRev: cd.other, label: cd.other}
			if info.Hash == cd.curOID {
				spec.oldRev, spec.newRev, spec.label = cd.other, cd.cur, cd.cur
			}
			a.reopenDiff(w, v, spec, []diffSpec{spec}, true)
		})
	}()
}

// compareTipDiff 找到正显示某一端旧顶端的 diff，以及这一端现在的顶端提交。
func compareTipDiff(v *filesView, cd *compareDoc, prevOther, prevCur string) (*fileDoc, gitx.CommitInfo, string, bool) {
	for _, doc := range v.docs {
		df := doc.diff
		if df == nil || df.root != cd.root || df.newRev == "" {
			continue
		}
		switch {
		case prevOther != "" && df.newRev == prevOther && cd.otherOID != prevOther:
			if info, ok := commitByHash(cd.onlyOther, cd.otherOID); ok {
				return doc, info, prevOther, true
			}
		case prevCur != "" && df.newRev == prevCur && cd.curOID != prevCur:
			if info, ok := commitByHash(cd.onlyCur, cd.curOID); ok {
				return doc, info, prevCur, true
			}
		}
	}
	return nil, gitx.CommitInfo{}, "", false
}

// diffStillOpen 是这个 diff 标签还开着，而且仍显示当时那次提交里的同一个文件。
func diffStillOpen(v *filesView, doc *fileDoc, prev, rel string) bool {
	return v != nil && doc != nil && slices.Contains(v.docs, doc) && doc.diff != nil && doc.diff.newRev == prev && doc.diff.rel == rel
}

// compareTipCurrent 是比较和它要跟着走的 diff 都还在。
func compareTipCurrent(v *filesView, d *fileDoc, cd *compareDoc, doc *fileDoc, prev, rel string) bool {
	return diffStillOpen(v, doc, prev, rel) && slices.Contains(v.docs, d) && d.comp == cd
}

func commitByHash(list []gitx.CommitInfo, hash string) (gitx.CommitInfo, bool) {
	for _, c := range list {
		if hash != "" && c.Hash == hash {
			return c, true
		}
	}
	return gitx.CommitInfo{}, false
}

// followCompareSelection 让比较右边看着的提交跟着顶端走；多选时按刷新后的存活提交重新收敛。
func (a *app) followCompareSelection(cd *compareDoc, prevOther, prevCur string) {
	cv := cd.commit
	if cv == nil {
		return
	}
	if len(cv.commits) > 1 {
		hashes := cd.picked
		if len(hashes) == 0 {
			hashes = make([]string, len(cv.commits))
			for i, c := range cv.commits {
				hashes[i] = c.Hash
			}
		}
		ordered := selectedCommitsInOrder(cd.onlyOther, hashes)
		if len(ordered) == 0 {
			ordered = selectedCommitsInOrder(cd.onlyCur, hashes)
		}
		switch len(ordered) {
		case 0:
			cv.read.stop()
			cd.commit, cd.picked = nil, nil
		case 1:
			cd.picked = nil
			a.selectCommit(cd.root, &cd.commit, ordered[0])
		default:
			cd.picked = make([]string, len(ordered))
			for i, c := range ordered {
				cd.picked[i] = c.Hash
			}
			focus := ordered[len(ordered)-1]
			if cur, ok := commitByHash(ordered, cv.info.Hash); ok {
				focus = cur
			}
			same := len(ordered) == len(cv.commits)
			if same {
				for i := range ordered {
					if ordered[i].Hash != cv.commits[i].Hash {
						same = false
						break
					}
				}
			}
			if !same {
				a.selectCommits(cd.root, &cd.commit, ordered, focus)
			} else {
				cv.info = focus
			}
		}
		return
	}
	var list []gitx.CommitInfo
	var tip string
	switch cv.info.Hash {
	case prevOther:
		if cd.otherOID == prevOther {
			return
		}
		list, tip = cd.onlyOther, cd.otherOID
	case prevCur:
		if cd.curOID == prevCur {
			return
		}
		list, tip = cd.onlyCur, cd.curOID
	default:
		return
	}
	if info, ok := commitByHash(list, tip); ok {
		cd.picked, cd.anchor = nil, info.Hash
		a.selectCommit(cd.root, &cd.commit, info)
		return
	}
	cd.commit, cd.picked, cd.anchor = nil, nil, ""
}

// syncCompareFileDiff 重读「和工作区比较」打开的 diff。分支名会在 refsChanged 里重读；
// 远端把旧提交钉死了，基线变了要按新的比较结果重新打开。
func (a *app) syncCompareFileDiff(v *filesView, cd *compareDoc) {
	w := a.workspace(v.wsID)
	if w == nil {
		return
	}
	for _, doc := range v.docs {
		df := doc.diff
		if df == nil || df.root != cd.root || !df.worktree() {
			continue
		}
		if df.oldRev != cd.other && (df.worktreeBase == nil || df.worktreeBase.revision != cd.other) {
			continue
		}
		specs := compareFileSpecs(cd, df.label)
		df.siblings = specs
		next, ok := specForPath(specs, df.rel)
		if !ok || specSameBase(df.diffSpec, next) {
			continue
		}
		next.label = df.label
		a.reopenDiff(w, v, next, specs, df.first)
	}
}

func compareFileSpecs(cd *compareDoc, label string) []diffSpec {
	if cd.worktree != nil {
		out := make([]diffSpec, len(cd.worktree.Files))
		for i, f := range cd.worktree.Files {
			out[i] = diffSpec{root: cd.root, rel: f.Path, orig: f.Orig, oldRev: cd.worktree.Commit, label: label, worktreeBase: &worktreeBaseline{baseline: cd.worktree.Baseline, revision: cd.other, file: f}}
		}
		return out
	}
	out := make([]diffSpec, len(cd.changes))
	for i, f := range cd.changes {
		out[i] = diffSpec{root: cd.root, rel: f.Path, orig: f.Orig, oldRev: cd.other, label: label}
	}
	return out
}

func specForPath(specs []diffSpec, rel string) (diffSpec, bool) {
	for _, s := range specs {
		if s.rel == rel {
			return s, true
		}
	}
	return diffSpec{}, false
}

func specSameBase(a, b diffSpec) bool {
	if a.oldRev != b.oldRev || a.newRev != b.newRev || a.rel != b.rel || a.orig != b.orig {
		return false
	}
	if (a.worktreeBase == nil) != (b.worktreeBase == nil) {
		return false
	}
	if a.worktreeBase == nil {
		return true
	}
	return a.worktreeBase.baseline == b.worktreeBase.baseline && a.worktreeBase.revision == b.worktreeBase.revision
}

// selectCommit 选中单个提交，在后台读它改的文件。
func (a *app) selectCommit(root string, holder **commitView, c gitx.CommitInfo) {
	if a.remoteHost() || a.push != nil && a.push.remote && holder == &a.push.commit {
		a.selectTargetCommit(root, holder, c)
		return
	}
	if *holder != nil {
		(*holder).read.stop()
	}
	cv := &commitView{info: c, root: root}
	ctx, cancel := context.WithCancel(context.Background())
	cv.read.cancel = cancel
	*holder = cv
	a.markDirty()
	go func() {
		defer cancel()
		files, err := gitx.CommitFiles(ctx, root, c.Hash)
		a.update(func() {
			if *holder != cv {
				return
			}
			if err != nil {
				cv.err = errtext.Text(err)
				return
			}
			if files == nil {
				files = []gitx.FileChange{}
			}
			cv.files = files
		})
	}()
}

// selectCommits 选中多个提交（commits 按提交先后从早到晚排列），聚合读取它们的改动文件与 Diff 范围。
// focus 记录用户最后交互的提交，用于保持列表键盘游标与焦点回退位置。
func (a *app) selectCommits(root string, holder **commitView, commits []gitx.CommitInfo, focus gitx.CommitInfo) {
	if len(commits) == 0 {
		if *holder != nil {
			(*holder).read.stop()
		}
		*holder = nil
		a.markDirty()
		return
	}
	if len(commits) == 1 {
		a.selectCommit(root, holder, commits[0])
		return
	}
	if focus.Hash == "" {
		focus = commits[len(commits)-1]
	}
	if a.remoteHost() || a.push != nil && a.push.remote && holder == &a.push.commit {
		a.selectTargetCommits(root, holder, commits, focus)
		return
	}
	if *holder != nil {
		(*holder).read.stop()
	}
	ordered := slices.Clone(commits)
	cv := &commitView{info: focus, commits: ordered, root: root}
	ctx, cancel := context.WithCancel(context.Background())
	cv.read.cancel = cancel
	*holder = cv
	a.markDirty()
	go func() {
		defer cancel()
		files, specs, err := loadLocalMultiCommitFiles(ctx, root, ordered)
		a.update(func() {
			if *holder != cv {
				return
			}
			if err != nil {
				cv.err = errtext.Text(err)
				return
			}
			if files == nil {
				files = []gitx.FileChange{}
			}
			cv.files = files
			cv.multiSpecs = specs
		})
	}()
}

func shortCommitHash(hash string) string {
	if len(hash) > 7 {
		return hash[:7]
	}
	return hash
}

func firstCommitParent(c gitx.CommitInfo) string {
	if len(c.Parents) > 0 {
		return c.Parents[0]
	}
	return ""
}

// commitsContiguous 报告按时间从早到晚排列的提交是否沿第一父链首尾相连。
func commitsContiguous(commits []gitx.CommitInfo) bool {
	if len(commits) < 2 {
		return false
	}
	for i := 1; i < len(commits); i++ {
		if len(commits[i].Parents) == 0 || commits[i].Parents[0] != commits[i-1].Hash {
			return false
		}
	}
	return true
}

func commitRangeLabel(oldest, newest string) string {
	return shortCommitHash(oldest) + "…" + shortCommitHash(newest)
}

func commitRangeSpecs(root, base string, commits []gitx.CommitInfo, files []gitx.FileChange) []diffSpec {
	newest := commits[len(commits)-1].Hash
	label := commitRangeLabel(commits[0].Hash, newest)
	out := make([]diffSpec, len(files))
	for i, f := range files {
		oldRev := base
		if f.Status == 'A' {
			oldRev = ""
		}
		out[i] = diffSpec{root: root, rel: f.Path, orig: f.Orig, oldRev: oldRev, newRev: newest, label: label}
	}
	return out
}

func loadLocalMultiCommitFiles(ctx context.Context, root string, commits []gitx.CommitInfo) ([]gitx.FileChange, []diffSpec, error) {
	contiguous := commitsContiguous(commits)
	if contiguous {
		if base := firstCommitParent(commits[0]); base != "" {
			files, err := gitx.CommitRangeFiles(ctx, root, base, commits[len(commits)-1].Hash)
			if err != nil {
				return nil, nil, err
			}
			return files, commitRangeSpecs(root, base, commits, files), nil
		}
	}
	perCommit := make([][]gitx.FileChange, len(commits))
	bases := make([]string, len(commits))
	for i, c := range commits {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		files, err := gitx.CommitFiles(ctx, root, c.Hash)
		if err != nil {
			return nil, nil, err
		}
		perCommit[i] = files
		bases[i] = firstCommitParent(c)
	}
	files, specs := mergeMultiCommitFiles(root, commits, perCommit, bases, contiguous)
	return files, specs, nil
}

// mergeMultiCommitFiles 按提交先后（commits[0] 最早 → commits[n-1] 最新）折叠多提交改动为唯一路径集合，
// 并为每个文件生成精确的 diffSpec：连续区间用整段净 Diff，非连续多选对单提交文件仅 Diff 该提交。
func mergeMultiCommitFiles(root string, commits []gitx.CommitInfo, perCommit [][]gitx.FileChange, bases []string, contiguous bool) ([]gitx.FileChange, []diffSpec) {
	type mergedEntry struct {
		path     string
		orig     string
		status   byte
		firstIdx int
		lastIdx  int
		touches  int
		removed  bool
	}
	var entries []*mergedEntry
	byPath := make(map[string]int)

	for ci := range commits {
		for _, f := range perCommit[ci] {
			if f.Status == 'R' && f.Orig != "" {
				if idx, ok := byPath[f.Orig]; ok {
					cur := entries[idx]
					delete(byPath, f.Orig)
					if dupIdx, dup := byPath[f.Path]; dup && dupIdx != idx {
						dupEntry := entries[dupIdx]
						if dupEntry.status == 'D' {
							// 基线原有 target 先被删、随后另一文件重命名覆盖到 target：
							// target 净效果为修改，原来源路径若存在于基线则记为删除（与 git diff --find-renames 一致）。
							dupEntry.status = 'M'
							dupEntry.orig = ""
							dupEntry.firstIdx = min(dupEntry.firstIdx, cur.firstIdx)
							dupEntry.lastIdx = ci
							dupEntry.touches += cur.touches + 1
							switch cur.status {
							case 'A':
								cur.removed = true
							case 'R':
								cur.status = 'D'
								cur.path = cur.orig
								cur.orig = ""
								cur.lastIdx = ci
								cur.touches++
								byPath[cur.path] = idx
							default:
								cur.status = 'D'
								cur.orig = ""
								cur.lastIdx = ci
								cur.touches++
								byPath[cur.path] = idx
							}
							continue
						}
						dupEntry.removed = true
						delete(byPath, f.Path)
					}
					switch cur.status {
					case 'A':
						cur.path = f.Path
						cur.orig = ""
					case 'R':
						if f.Path == cur.orig {
							cur.status = 'M'
							cur.path = f.Path
							cur.orig = ""
						} else {
							cur.path = f.Path
						}
					default:
						cur.status = 'R'
						cur.orig = cur.path
						cur.path = f.Path
					}
					cur.lastIdx = ci
					cur.touches++
					byPath[cur.path] = idx
					continue
				}
			}
			if idx, ok := byPath[f.Path]; ok {
				cur := entries[idx]
				switch {
				case cur.status == 'A' && f.Status == 'D':
					cur.removed = true
					delete(byPath, f.Path)
				case cur.status == 'A':
					cur.lastIdx = ci
					cur.touches++
				case cur.status == 'R' && f.Status == 'D':
					delete(byPath, f.Path)
					origPath := cur.orig
					if existIdx, occupied := byPath[origPath]; occupied && existIdx != idx {
						// 原路径在重命名后又建了新文件，旧文件随后被删：净效果归并为原路径被修改
						exist := entries[existIdx]
						exist.status = 'M'
						exist.orig = ""
						exist.firstIdx = min(exist.firstIdx, cur.firstIdx)
						exist.lastIdx = ci
						exist.touches += cur.touches + 1
						cur.removed = true
					} else {
						cur.status = 'D'
						cur.path = origPath
						cur.orig = ""
						cur.lastIdx = ci
						cur.touches++
						byPath[cur.path] = idx
					}
				case cur.status == 'D' && f.Status != 'D':
					cur.status = 'M'
					cur.orig = ""
					cur.lastIdx = ci
					cur.touches++
				case f.Status == 'D':
					cur.status = 'D'
					cur.orig = ""
					cur.lastIdx = ci
					cur.touches++
				default:
					cur.lastIdx = ci
					cur.touches++
				}
				continue
			}
			idx := len(entries)
			entries = append(entries, &mergedEntry{
				path:     f.Path,
				orig:     f.Orig,
				status:   f.Status,
				firstIdx: ci,
				lastIdx:  ci,
				touches:  1,
			})
			byPath[f.Path] = idx
		}
	}

	active := make([]*mergedEntry, 0, len(entries))
	for _, e := range entries {
		if !e.removed {
			active = append(active, e)
		}
	}
	slices.SortFunc(active, func(a, b *mergedEntry) int {
		return strings.Compare(a.path, b.path)
	})

	files := make([]gitx.FileChange, len(active))
	specs := make([]diffSpec, len(active))
	rangeLabel := commitRangeLabel(commits[0].Hash, commits[len(commits)-1].Hash)
	newestHash := commits[len(commits)-1].Hash
	for i, e := range active {
		fc := gitx.FileChange{Status: e.status, Path: e.path, Orig: e.orig}
		files[i] = fc
		var oldRev, newRev, label string
		if contiguous {
			oldRev = bases[0]
			if fc.Status == 'A' {
				oldRev = ""
			}
			newRev = newestHash
			label = rangeLabel
		} else {
			oldRev = bases[e.firstIdx]
			if fc.Status == 'A' {
				oldRev = ""
			}
			newRev = commits[e.lastIdx].Hash
			if e.touches > 1 {
				label = commitRangeLabel(commits[e.firstIdx].Hash, newRev)
			} else {
				label = shortCommitHash(newRev)
			}
		}
		specs[i] = diffSpec{root: root, rel: fc.Path, orig: fc.Orig, oldRev: oldRev, newRev: newRev, label: label}
	}
	return files, specs
}

// commitSpecs 是一个提交里各文件的 diff：父提交对比这个提交，根提交的旧一边是空的。
func commitSpecs(root string, c gitx.CommitInfo, files []gitx.FileChange) []diffSpec {
	parent := ""
	if len(c.Parents) > 0 {
		parent = c.Parents[0]
	}
	out := make([]diffSpec, len(files))
	for i, f := range files {
		old := parent
		if f.Status == 'A' {
			old = ""
		}
		out[i] = diffSpec{root: root, rel: f.Path, orig: f.Orig, oldRev: old, newRev: c.Hash, label: c.Hash[:7]}
	}
	return out
}

func (a *app) compareView(w *workspace, v *filesView, d *fileDoc) {
	t := curTheme()
	cd := d.comp
	if v.remote {
		cd.drawn = true
		a.resumeTargetCompare(v, d)
		ui.OnCleanup(func() {
			if v.cur != d || d.comp != cd || !a.targetGitReady() || a.selected != w.ID {
				cd.cancelTargetCompare()
			}
		})
		if cd.err != "" {
			smallText(cd.err, style.Palette.Danger, style.Padding(6, 16))
		}
		if cd.loading {
			mutedText(L().CommonLoading(), style.Padding(6, 16))
		}
	}
	if cd.files {
		specs := make([]diffSpec, len(cd.changes))
		for i, f := range cd.changes {
			specs[i] = diffSpec{root: cd.root, rel: f.Path, orig: f.Orig, oldRev: cd.other, label: cd.other + " → " + L().GitWorkspace()}
		}
		if v.remote {
			specs = cd.worktreeSpecs(L())
		}
		ui.Row().Style(style.Height(sz(36)), style.NoShrink(true), style.Padding(0, 16), style.Gap(8), style.Align(style.Center)).Children(func() {
			bodyText(L().CompareWorkspaceFiles(cd.other, len(cd.changes)), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
			ui.Spacer()
			if v.remote {
				pressable(iconButtonSized(iconRefresh, L().CommonRefresh(), compactBox(), smallIcon())).Disabled(cd.loading).OnClick(func() {
					a.loadCompare(v, d)
					a.markDirty()
				})
			}
		})
		if v.remote && !cd.loaded {
			return
		}
		if len(cd.changes) == 0 {
			mutedText(L().CompareNoDifference(), style.Padding(8, 16))
			return
		}
		selected, open := a.tabDiffs(w, v, specs)
		a.fileChangeList(&cd.list, &cd.folded, cd.changes, selected, open, fileListNav{cursor: &cd.cursor})
		return
	}
	ui.Row().Style(style.Grow(1), style.Align(style.Stretch)).Children(func() {
		// 照 WebStorm：上下两栏，各是一边独有的提交
		ui.Column().Style(style.Grow(1), style.Shrink(1)).Children(func() {
			// 照 WebStorm 上下两栏默认各一半，拖中间的分隔条调比例，所有比较共用
			splitSig := ui.NewSignal(clampSplit(a.state.CompareSplit))
			panes := ui.Column().Key("compare-panes").Style(style.Grow(1), style.Shrink(1))
			panes.Children(func() {
				// 两边各一种颜色（照 WebStorm 的分支颜色）：标题里的分支名和提交的圆点同色，一眼分得出是哪边
				ui.Column().Style(style.Height(0), style.Grow(splitSig.Get), style.Shrink(1)).Children(func() {
					a.commitPane(v, cd, &cd.listOther, &cd.listOtherEl, &cd.queryOther, cd.other, cd.cur, cd.onlyOther, laneColor(t, 0), func() { a.compareActions(w, v, d) })
				})
				// 每栏至少留出标题和一行提交
				a.splitRatioGrip("compare-grip", panes, splitSig, &a.state.CompareSplit, &a.resizingCompare, sz(42)+logRowH()+8)
				ui.Column().Style(style.Height(0), style.Grow(func() float32 { return 1 - splitSig.Get() }), style.Shrink(1)).Children(func() {
					a.commitPane(v, cd, &cd.listCur, &cd.listCurEl, &cd.queryCur, cd.cur, cd.other, cd.onlyCur, laneColor(t, 1), nil)
				})
			})
		})
		if cd.commit != nil {
			vline()
			ui.Column().Style(style.Width(340), style.NoShrink(true)).Children(func() {
				// ← 回到选中提交所在的那一栏
				a.commitDetail(w, v, cd.commit, false, func() {
					if slices.ContainsFunc(cd.onlyOther, func(x gitx.CommitInfo) bool { return x.Hash == cd.commit.info.Hash }) {
						cd.listOtherEl.Focus()
					} else {
						cd.listCurEl.Focus()
					}
				})
			})
		}
	})
}

// compareActions 是上一栏标题行右边的操作：Cherry-pick、交换两边、刷新。
func (a *app) compareActions(w *workspace, v *filesView, d *fileDoc) {
	cd := d.comp
	ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		a.comparePick(w, v, cd)
		pressable(iconButtonSized(iconSwap, L().CompareSwap(), compactBox(), smallIcon())).OnClick(func() {
			// 对调后的比较已经开着就切过去，不留两个同样的标签
			if i := slices.IndexFunc(v.docs, func(x *fileDoc) bool { return x.path == compareKey(cd.root, cd.cur, cd.other, false) }); i >= 0 {
				v.cur = v.docs[i]
				a.markDirty()
				return
			}
			if v.remote {
				a.swapTargetCompare(v, d)
			} else {
				cd.other, cd.cur = cd.cur, cd.other
				cd.otherOID, cd.curOID = cd.curOID, cd.otherOID
				cd.onlyOther, cd.onlyCur = cd.onlyCur, cd.onlyOther
				cd.listOther, cd.listCur = cd.listCur, cd.listOther
				cd.listOtherEl, cd.listCurEl = cd.listCurEl, cd.listOtherEl
				cd.queryOther, cd.queryCur = cd.queryCur, cd.queryOther
				d.path = compareKey(cd.root, cd.other, cd.cur, false)
			}
			a.markDirty()
		})
		pressable(iconButtonSized(iconRefresh, L().CommonRefresh(), compactBox(), smallIcon())).OnClick(func() {
			a.loadCompare(v, d)
			a.markDirty()
		})
	})
}

// comparePick 是 Cherry-pick 按钮：把选中的提交按提交先后应用到当前分支。
// cherry-pick 只能落在检出的分支上，所以选中的提交要都来自另一边、另一边又正好是工作区检出的分支才可点。
func (a *app) comparePick(w *workspace, v *filesView, cd *compareDoc) {
	if !a.pathsControls() {
		return
	}
	m := L()
	target, tip := "", m.CompareSelectHint()
	var hashes []string
	if sel := cd.selected(); len(sel) > 0 {
		// 列表从新到旧，倒过来才是 cherry-pick 的先后
		inOrder := func(cs []gitx.CommitInfo) []string {
			var out []string
			for _, ci := range slices.Backward(cs) {
				if slices.Contains(sel, ci.Hash) {
					out = append(out, ci.Hash)
				}
			}
			return out
		}
		switch {
		case len(inOrder(cd.onlyOther)) == len(sel):
			target, hashes = cd.cur, inOrder(cd.onlyOther)
		case len(inOrder(cd.onlyCur)) == len(sel):
			target, hashes = cd.other, inOrder(cd.onlyCur)
		}
		// 比较的可能是工作区里的嵌套仓库：看这个仓库自己检出的分支，不是工作区目录的 w.Branch
		if branch := v.repoBranch(cd.root); target != "" && target != branch {
			tip = m.CompareCherryPickCheckedOut(branch)
			target = ""
		}
	}
	switch {
	case target == "":
	case len(hashes) == 1:
		tip = m.CompareCherryPickOne(hashes[0][:7], target)
	default:
		tip = m.CompareCherryPickMany(len(hashes), target)
	}
	b := quietIconButton(iconCherryPick, m.GitCherryPick(), compactBox(), smallIcon()).Tooltip(m.CompareCherryPickTip(tip))
	if target == "" {
		b.Disabled(true)
		return
	}
	b.OnClick(func() {
		a.integrateCommits(m, w, v, v.repoOrGone(cd.root), rpc.GitIntegrateCherryPick, hashes)
	})
}

// selected 是选中的提交：多选时是点选的那些，否则是右边看着的那个。
func (cd *compareDoc) selected() []string {
	if len(cd.picked) > 0 {
		return cd.picked
	}
	if cd.commit != nil {
		return []string{cd.commit.info.Hash}
	}
	return nil
}

// selectedCommitsInOrder 按提交先后顺序（从早到晚）返回 all 里在 picked 中的提交。
func selectedCommitsInOrder(all []gitx.CommitInfo, picked []string) []gitx.CommitInfo {
	out := make([]gitx.CommitInfo, 0, len(picked))
	for i := len(all) - 1; i >= 0; i-- {
		if slices.Contains(picked, all[i].Hash) {
			out = append(out, all[i])
		}
	}
	return out
}

// applyCommitSelection 按 WebStorm 语义处理提交列表中的单击、⌘ 切换与 ⇧ 区间多选。
// 返回更新后的 picked、anchor、按从早到晚排列的 ordered 以及当前焦点提交 focus。
func applyCommitSelection(all, shown []gitx.CommitInfo, curSel []string, curFocus, curAnchor string, ci gitx.CommitInfo, mods ui.Modifiers) (picked []string, anchor string, ordered []gitx.CommitInfo, focus gitx.CommitInfo) {
	// 按全部提交判断：选中的被搜索藏起来时也还是同一边
	samePane := len(curSel) > 0 && slices.ContainsFunc(all, func(x gitx.CommitInfo) bool { return x.Hash == curSel[0] })
	switch {
	case mods&ui.Cmd != 0 && samePane:
		if i := slices.Index(curSel, ci.Hash); i >= 0 {
			next := slices.Delete(slices.Clone(curSel), i, i+1)
			ordered = selectedCommitsInOrder(all, next)
			switch len(ordered) {
			case 0:
				return nil, "", nil, gitx.CommitInfo{}
			case 1:
				return nil, ordered[0].Hash, ordered, ordered[0]
			default:
				picked = make([]string, len(ordered))
				for k, c := range ordered {
					picked[k] = c.Hash
				}
				focus = ordered[len(ordered)-1]
				if curFocus != "" && curFocus != ci.Hash {
					if cur, ok := commitByHash(ordered, curFocus); ok {
						focus = cur
					}
				}
				anchor = curAnchor
				if _, ok := commitByHash(ordered, anchor); !ok {
					anchor = focus.Hash
				}
				return picked, anchor, ordered, focus
			}
		}
		next := append(slices.Clone(curSel), ci.Hash)
		ordered = selectedCommitsInOrder(all, next)
		if len(ordered) == 1 {
			return nil, ordered[0].Hash, ordered, ordered[0]
		}
		picked = make([]string, len(ordered))
		for k, c := range ordered {
			picked[k] = c.Hash
		}
		return picked, ci.Hash, ordered, ci
	case mods&ui.Shift != 0 && samePane:
		to := slices.IndexFunc(shown, func(x gitx.CommitInfo) bool { return x.Hash == ci.Hash })
		if to < 0 {
			return nil, ci.Hash, []gitx.CommitInfo{ci}, ci
		}
		from := slices.IndexFunc(shown, func(x gitx.CommitInfo) bool { return x.Hash == curAnchor })
		if from < 0 && curFocus != "" {
			from = slices.IndexFunc(shown, func(x gitx.CommitInfo) bool { return x.Hash == curFocus })
		}
		if from < 0 {
			from = to
		}
		anchor = curAnchor
		if anchor == "" || slices.IndexFunc(shown, func(x gitx.CommitInfo) bool { return x.Hash == anchor }) < 0 {
			anchor = shown[from].Hash
		}
		rangeHashes := make([]string, 0, max(from, to)-min(from, to)+1)
		for _, x := range shown[min(from, to) : max(from, to)+1] {
			rangeHashes = append(rangeHashes, x.Hash)
		}
		ordered = selectedCommitsInOrder(all, rangeHashes)
		if len(ordered) == 1 {
			return nil, anchor, ordered, ordered[0]
		}
		picked = make([]string, len(ordered))
		for k, c := range ordered {
			picked[k] = c.Hash
		}
		return picked, anchor, ordered, ci
	default:
		return nil, ci.Hash, []gitx.CommitInfo{ci}, ci
	}
}

// reconcileMultiSelection 在提交列表刷新后按存活提交重新收敛多选集合与右侧 commitView，
// 返回选区是否发生了变化（用于调用方决定是否关闭旧的内嵌 diff）。
func (a *app) reconcileMultiSelection(root string, all []gitx.CommitInfo, picked *[]string, anchor *string, holder **commitView) bool {
	cv := *holder
	if cv == nil || len(cv.commits) <= 1 {
		return false
	}
	hashes := *picked
	if len(hashes) == 0 {
		hashes = make([]string, len(cv.commits))
		for i, c := range cv.commits {
			hashes[i] = c.Hash
		}
	}
	ordered := selectedCommitsInOrder(all, hashes)
	switch len(ordered) {
	case 0:
		cv.read.stop()
		*holder, *picked, *anchor = nil, nil, ""
		return true
	case 1:
		*picked, *anchor = nil, ordered[0].Hash
		a.selectCommit(root, holder, ordered[0])
		return true
	default:
		nextPicked := make([]string, len(ordered))
		for i, c := range ordered {
			nextPicked[i] = c.Hash
		}
		*picked = nextPicked
		focus := ordered[len(ordered)-1]
		if cur, ok := commitByHash(ordered, cv.info.Hash); ok {
			focus = cur
		}
		if _, ok := commitByHash(ordered, *anchor); !ok {
			*anchor = focus.Hash
		}
		same := len(ordered) == len(cv.commits)
		if same {
			for i := range ordered {
				if ordered[i].Hash != cv.commits[i].Hash {
					same = false
					break
				}
			}
		}
		if !same {
			a.selectCommits(root, holder, ordered, focus)
			return true
		}
		cv.info = focus
		return false
	}
}

// clickCommit 照 WebStorm 处理点选：单击只选这一个，⌘ 点加上或去掉，⇧ 点选上从起点到这里的一段。
// 多选只在同一边里，点另一边的提交从头选。all 是这一边全部的提交，shown 是筛选后显示的。
func (a *app) clickCommit(v *filesView, cd *compareDoc, all, shown []gitx.CommitInfo, ci gitx.CommitInfo, mods ui.Modifiers) {
	curFocus := ""
	if cd.commit != nil {
		curFocus = cd.commit.info.Hash
	}
	picked, anchor, ordered, focus := applyCommitSelection(all, shown, cd.selected(), curFocus, cd.anchor, ci, mods)
	cd.picked, cd.anchor = picked, anchor
	switch len(ordered) {
	case 0:
		if cd.commit != nil {
			cd.commit.read.stop()
			cd.commit = nil
		}
	case 1:
		a.selectCommit(cd.root, &cd.commit, ordered[0])
	default:
		a.selectCommits(cd.root, &cd.commit, ordered, focus)
	}
}

// matchCommit 报告提交的信息、作者里有没有 q（不分大小写），或者哈希以 q 开头。q 已经是小写。
func matchCommit(ci gitx.CommitInfo, q string) bool {
	return strings.Contains(strings.ToLower(ci.Subject), q) || strings.HasPrefix(ci.Hash, q) || strings.Contains(strings.ToLower(ci.Author), q)
}

// commitPane 是一边独有的提交：标题说明是哪边，in 这个分支名和下面提交的圆点都是 lane 色。
func (a *app) commitPane(v *filesView, cd *compareDoc, scroll **ui.ScrollState, listEl *ui.Element, query *string, in, notIn string, all []gitx.CommitInfo, lane style.Color, actions func()) {
	_, p := curPalette()
	commits := all
	q := strings.ToLower(strings.TrimSpace(*query))
	if q != "" {
		commits = slices.DeleteFunc(slices.Clone(all), func(ci gitx.CommitInfo) bool { return !matchCommit(ci, q) })
	}
	m := L()
	count := m.CompareCount(len(all))
	if q != "" {
		count = m.CompareFilteredCount(len(commits), len(all))
	}
	more := in == cd.other && cd.moreOther || in == cd.cur && cd.moreCur
	if more {
		count = m.LogMoreCommitCount(len(all))
	}
	// 比较方向单独占一行，打开提交详情后也能辨认两侧分支。
	ui.Row().Style(style.Height(sz(28)), style.NoShrink(true), style.Padding(0, 16), style.Gap(8), style.Align(style.Center), style.Background(p.band)).Children(func() {
		styledIcon(iconBranch, fsBody, lane)
		ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0), style.Overflow(style.Clip)).Tooltip(m.CompareOnlyIn(in, notIn)).Children(func() {
			// 两个分支名换了字体和颜色：整句按语言取出来，在占位处切开，分支名单独画
			for _, part := range strings.Split(m.CompareOnlyIn("\x00in\x00", "\x00notIn\x00"), "\x00") {
				switch part {
				case "":
				case "in":
					// 名称可截断，完整比较方向仍可悬停查看。
					ui.Text(in).Style(style.FontSize(fsCode), style.Font(monoFont), style.FontWeight(style.Weight(fwMedium)), style.TextColor(lane), style.SingleLine(true), style.Shrink(1), style.MinWidth(0), style.MaxWidth(200))
				case "notIn":
					ui.Text(notIn).Style(style.FontSize(fsCode), style.Font(monoFont), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1), style.MinWidth(0), style.MaxWidth(200))
				default:
					bodyText(strings.TrimSpace(part), style.SingleLine(true), style.NoShrink(true))
				}
			}
		})
	})
	ui.Row().Style(style.Height(sz(42)), style.NoShrink(true), style.Padding(0, 16, 0, 8), style.Gap(8), style.Align(style.Center), style.Background(p.band), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
		searchIn := fieldInputSized(query, m.CompareSearch(), 220, 100)
		searchIn.Element.Key("search-" + in).Label(m.CompareSearchLabel(in))
		searchIn.OnChange(a.markDirty)
		ui.Spacer()
		mutedText(count, style.FontFeatures("tnum"), style.NoShrink(true))
		if actions != nil {
			actions()
		}
	})
	if more {
		mutedText(m.CompareLoadedLimit(len(all)), style.Padding(6, 16))
	}
	if v.remote && !cd.loaded {
		return
	}
	if len(all) == 0 {
		mutedText(m.CompareNoneOnly(notIn, in), style.Padding(12, 16))
		return
	}
	if len(commits) == 0 {
		mutedText(L().CompareNoMatch(), style.Padding(12, 16))
		return
	}
	if *scroll == nil {
		*scroll = ui.NewScrollState()
	}
	sel := cd.selected()
	var list *ui.ListElement[gitx.CommitInfo, string]
	list = ui.List(commits, func(ci gitx.CommitInfo) string { return ci.Hash }, func(ci gitx.CommitInfo, r ui.ListRow) {
		i := r.Index()
		row := commitRow(ci, slices.Contains(sel, ci.Hash), i == 0, i == len(commits)-1, lane)
		row.OnClick(func() {
			cd.navTrail = nil
			a.clickCommit(v, cd, all, commits, ci, ui.Current().Modifiers())
			// 行是按钮、不拿焦点；焦点给列表，方向键才能接着用
			list.Focus()
			a.markDirty()
		})
	}).Style(style.Grow(1), style.Padding(4, 0, 8, 0))
	list.Focusable()
	list.TrackScroll(*scroll)
	*listEl = list.Element
	// ↑↓ 单选移动，⇧+↑↓ 扩展/收缩连续多选，→/← 沿父子提交跳转（照 WebStorm），Tab 显式切焦点到右边文件树（方向键不跨栏）
	curIdx := func() int {
		if cd.commit != nil {
			return slices.IndexFunc(commits, func(x gitx.CommitInfo) bool { return x.Hash == cd.commit.info.Hash })
		}
		return -1
	}
	move := func(j int, mods ui.Modifiers, clearTrail bool) {
		cur := curIdx()
		if j >= 0 && j < len(commits) && j != cur {
			if clearTrail {
				cd.navTrail = nil
			}
			a.clickCommit(v, cd, all, commits, commits[j], mods)
			list.ScrollTo(j, 0)
			a.markDirty()
		}
	}
	list.OnShortcut(0, ui.KeyDown, func() { move(curIdx()+1, 0, true) })
	list.OnShortcut(0, ui.KeyUp, func() { move(max(curIdx()-1, 0), 0, true) })
	list.OnShortcut(ui.Shift, ui.KeyDown, func() { move(curIdx()+1, ui.Shift, true) })
	list.OnShortcut(ui.Shift, ui.KeyUp, func() { move(max(curIdx()-1, 0), ui.Shift, true) })
	list.OnShortcut(0, ui.KeyRight, func() {
		cur := curIdx()
		if j := commitParentTarget(commits, cur); j >= 0 {
			pushNavTrail(&cd.navTrail, commits[cur].Hash)
			move(j, 0, false)
		}
	})
	list.OnShortcut(0, ui.KeyLeft, func() {
		if j := commitChildTarget(commits, curIdx(), &cd.navTrail); j >= 0 {
			move(j, 0, false)
		}
	})
	list.OnKey(func(k ui.KeyEvent) bool {
		if k.Mods != 0 || k.Key != ui.KeyTab {
			return false
		}
		if curIdx() >= 0 && cd.commit != nil && cd.commit.err == "" && len(cd.commit.files) > 0 {
			cd.commit.focus = true
			a.markDirty()
			return true
		}
		return false
	})
}

// commitRow 是比较页的一个提交，和 Git 日志一个样子：左边一条线串起圆点，标题、分支和标签、作者、时间。
// first、last 决定线从哪画到哪，lane 是线和圆点的颜色。返回这一行，调用方挂 OnClick。
func commitRow(ci gitx.CommitInfo, selected, first, last bool, lane style.Color) ui.Element {
	row := ui.Row().Key(ci.Hash).Style(style.Height(logRowH()), style.Padding(0, 16, 0, 16), style.Gap(8), style.Align(style.Center)).Role(ui.RoleButton).Label(ci.Subject)
	// 和日志的行一样内缩、圆角、上下留缝；行本身不缩，左边的线才连得上
	bg := selectedColorAnim(row, selected)
	row.Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(ui.Rect{X: r.X + 6, Y: r.Y + 1, W: r.W - 12, H: r.H - 2}, bg.Peek(), rRow)
	})
	row.Children(func() {
		ui.Box().Style(style.Width(12), style.Height(logRowH()), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			top, bot := r.Y, r.Y+r.H
			if first {
				top = cy
			}
			if last {
				bot = cy
			}
			if bot > top {
				p.Fill(ui.Rect{X: cx - 0.8, Y: top, W: 1.6, H: bot - top}, lane, 0)
			}
			p.Fill(ui.Rect{X: cx - 4, Y: cy - 4, W: 8, H: 8}, lane, 4)
		})
		bodyText(ci.Subject, style.SingleLine(true), style.Shrink(1))
		refChips(ci.Refs)
		// 作者按名字本身的宽度紧挨着时间，不占固定的一列，标题多显示一些；时间列靠右对齐，作者也就右对齐
		mutedText(ci.Author, style.SingleLine(true), style.MaxWidth(authorW), style.NoShrink(true))
		mutedText(commitTime(L(), ci.Time), style.FontFeatures("tnum"), style.Width(commitTimeW()), style.TextAlign(style.End), style.NoShrink(true)).Tooltip(commitStamp(L(), ci.Time))
	})
	return row
}

// commitTime 写成"今天 14:26""昨天 17:04""10月3日 09:12"，跨年的只写日期，和 WebStorm 一样看得出先后。
func commitTime(m locales.Messages, at time.Time) string {
	at = at.Local()
	now := time.Now()
	// 按日历日比，不按差几小时：夏令时切换那天两个零点之间不是 24 小时
	sameDay := func(a, b time.Time) bool { return a.Year() == b.Year() && a.YearDay() == b.YearDay() }
	switch {
	case sameDay(at, now):
		return m.AppTodayAt(at)
	case sameDay(at, now.AddDate(0, 0, -1)):
		return m.AppYesterdayAt(at)
	case at.Year() == now.Year():
		return m.AppDateTime(at)
	}
	return at.Format("2006-01-02")
}

// commitTimeW 放得下 commitTime 最长的写法（"12月30日 23:59"、"Yesterday 23:59"）：按这一帧的语言和时制量，
// 12 小时制多出的 PM、「下午」也放得下，至少 96。
func commitTimeW() float32 {
	m := L()
	at := time.Date(2026, 12, 30, 22, 58, 0, 0, time.Local) // 两位数的钟点，12 小时制是 10:58 PM
	w := float32(96)
	for _, s := range []string{m.AppTodayAt(at), m.AppYesterdayAt(at), m.AppDateTime(at)} {
		if tw, _ := measureText(s, style.FontSize(fsSmall), 0); tw+2 > w {
			w = float32(math.Ceil(float64(tw + 2)))
		}
	}
	return w
}

// commitStamp 是悬停时看的完整时间：2026-10-14 17:17:05 周三。
func commitStamp(m locales.Messages, at time.Time) string {
	at = at.Local()
	return m.AppTimestamp(at.Format("2006-01-02"), at)
}

// commitMultiHeader 渲染多选提交时的摘要头部（已选中 N 个提交 + 最多 3 条提交摘要）。
func commitMultiHeader(m locales.Messages, cv *commitView) {
	bodyText(m.CompareSelectedCommits(len(cv.commits)), style.FontWeight(style.Weight(fwMedium)), style.LineHeight(1.35))
	const maxShown = 3
	shown := min(len(cv.commits), maxShown)
	// 按从新到旧列出前几条选中提交摘要，和左侧提交列表视觉顺序一致
	for i := 0; i < shown; i++ {
		c := cv.commits[len(cv.commits)-1-i]
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			mutedText(shortCommitHash(c.Hash), style.Font(monoFont), style.NoShrink(true))
			mutedText(c.Subject, style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
		})
	}
	if extra := len(cv.commits) - shown; extra > 0 {
		mutedText(m.CompareSelectedMore(extra))
	}
}

// commitDetail 是选中提交的说明和它改的文件，点文件看这个提交里的改动。
// live 说明打开的 diff 不挡住这里（日志浮层），↑↓ 才直接打开；back 是在文件列表里按 ← 时回到哪，nil 时不处理。
func (a *app) commitDetail(w *workspace, v *filesView, cv *commitView, live bool, back func()) {
	m := L()
	ui.Column().Style(style.Padding(12, 16, 8, 16), style.Gap(4), style.NoShrink(true)).Children(func() {
		if len(cv.commits) > 1 {
			commitMultiHeader(m, cv)
			return
		}
		ci := cv.info
		bodyText(ci.Subject, style.FontWeight(style.Weight(fwMedium)), style.LineHeight(1.35)).Selectable()
		mutedText(ci.Hash[:min(len(ci.Hash), 10)]+"  "+ci.Author+"  "+m.AppDigitsDateTime(ci.Time.Local().Format("2006-01-02"), ci.Time.Local()), style.Font(monoFont)).Selectable()
		if ci.Refs != "" {
			mutedText(ci.Refs, style.SingleLine(true))
		}
	})
	if cv.err != "" {
		smallText(cv.err, style.Palette.Danger, style.Padding(6, 16))
		if a.remoteHost() && !cv.loading {
			pressable(textButton(m.CommonRefresh())).OnClick(func() {
				for _, d := range v.docs {
					if d.comp != nil && d.comp.commit == cv {
						if len(cv.commits) > 1 {
							a.loadTargetCompareCommits(v, d, cv.commits, cv.info)
						} else {
							a.loadTargetCompareCommit(v, d, cv.info)
						}
						break
					}
					if d.blame != nil && d.blame.sel == cv {
						a.loadTargetBlameCommit(v, d, cv.info)
						break
					}
				}
				for _, d := range v.logs {
					if d.log.commit == cv {
						if len(cv.commits) > 1 {
							a.loadTargetLogCommits(v, d, cv.commits, cv.info)
						} else {
							a.loadTargetCommit(v, d, cv.info)
						}
						break
					}
				}
				a.markDirty()
			})
		}
	}
	if cv.files == nil {
		if cv.err == "" {
			mutedText(m.CommonLoading(), style.Padding(6, 16))
		}
	} else if len(cv.files) == 0 && len(cv.commits) > 1 {
		mutedText(m.CompareNoDifference(), style.Padding(6, 16))
	} else {
		selected, open := a.tabDiffs(w, v, cv.diffSpecs())
		nav := fileListNav{focus: &cv.focus, cursor: &cv.cursor, live: live, back: back}
		a.fileChangeList(&cv.list, &cv.folded, cv.files, selected, open, nav)
	}
}

// tabDiffs 让文件列表点开的 diff 进文档区的 diff 标签，F7 在这组里跳。
func (a *app) tabDiffs(w *workspace, v *filesView, specs []diffSpec) (selected func(int) bool, open func(int)) {
	selected = func(i int) bool { return v.cur != nil && v.cur.path == diffKey(specs[i].abs(), specs[i]) }
	open = func(i int) { a.openDiff(w, specs[i], specs, true) }
	return selected, open
}

// treeChevron 渲染目录或分组行首的展开/收起指示箭头（仅指示，由整行接点击）。
func (a *app) treeChevron(key string, open bool) {
	ui.Box().Style(style.Width(miniBox()), style.Height(miniBox()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		a.chevronIcon(key, open, fsSmall, style.Palette.TextMuted)
	})
}

// fileChangeDirRow 是提交与储藏改动树共用的目录行。
func (a *app) fileChangeDirRow(key, path, name string, depth, count int, open bool, hoverBg bool, onClick func()) ui.Element {
	row := ui.Row().Key(key).Style(style.Height(sz(26)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 4+float32(depth)*treeIndent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(path)
	if hoverBg {
		selectedBg(row, false)
	}
	row.Children(func() {
		a.treeChevron("tree:"+key, open)
		treeDirLabel(name, count, path)
	})
	if onClick != nil {
		row.OnClick(onClick)
	}
	return row
}

// fileChangeRow 是提交与储藏改动树共用的文件行：等宽箭头占位、图标、按状态着色的文件名与重命名来源。
func fileChangeRow(key, name string, depth int, f gitx.FileChange, selected bool) ui.Element {
	lm := L()
	row := ui.Row().Key(key).Style(style.Height(sz(26)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 4+float32(depth)*treeIndent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(f.Path)
	selectedBg(row, selected)
	color := letterColor(f.Status)
	row.Children(func() {
		// 文件没有展开箭头，留出同样的宽度，和上一层目录名对齐
		ui.Box().Style(style.Width(miniBox()), style.NoShrink(true))
		changeGlyph(name, false, f.Status == 'D')
		label := bodyText(name, style.SingleLine(true), style.Shrink(1), style.TextColor(color)).Tooltip(gitStatusTooltip(lm, f.Status, f.Orig, f.Path, true))
		if f.Status == 'D' {
			label.Style(style.Strikethrough(true), style.TextColor(style.Palette.TextMuted))
		}
		if origin := gitRenameOrigin(lm, f.Orig, f.Path); origin != "" {
			mutedText(origin, style.Font(monoFont), style.SingleLine(true), style.MinWidth(sz(48)), style.Shrink(2)).Tooltip(gitRenamePath(f.Orig, f.Path))
		}
	})
	return row
}

// fileChangeList 是一组改了的文件，照 WebStorm 按目录排成树，点文件交给 open 打开它的 diff（参数是 files 的下标）。
// 方向键见 fileListNav。
func (a *app) fileChangeList(scroll **ui.ScrollState, folded *map[string]bool, files []gitx.FileChange, selected func(int) bool, open func(int), nav fileListNav) {
	if *folded == nil {
		*folded = map[string]bool{}
	}
	if *scroll == nil {
		*scroll = ui.NewScrollState()
	}
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	rows := changeTree(paths, *folded)
	var list *ui.ListElement[treeRow, string]
	list = ui.List(rows, func(r treeRow) string { return r.path }, func(r treeRow, _ ui.ListRow) {
		if r.dir {
			dirKey := "dir:" + r.path
			isCursor := nav.cursor != nil && *nav.cursor == dirKey
			row := a.fileChangeDirRow(r.path, r.path, r.name, r.depth, len(r.files), !(*folded)[r.path], false, func() {
				if nav.cursor != nil {
					*nav.cursor = dirKey
				}
				(*folded)[r.path] = !(*folded)[r.path]
				list.Focus()
				a.markDirty()
			})
			selectedFocusBg(row, false, isCursor, list.Element)
			return
		}
		f := files[r.entry]
		pinned := selected(r.entry)
		isCursor := nav.cursor != nil && *nav.cursor == f.Path
		row := fileChangeRow(r.path, r.name, r.depth, f, pinned)
		if !pinned && isCursor {
			selectedFocusBg(row, false, true, list.Element)
		}
		row.OnClick(func() {
			if nav.cursor != nil {
				*nav.cursor = f.Path
			}
			open(r.entry)
			// 行是按钮、不拿焦点；焦点给列表，↑↓ 才能接着换
			list.Focus()
			a.markDirty()
		})
	}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
	list.Focusable()
	list.TrackScroll(*scroll)
	nav.keys(a, list, *folded, rows, files, selected, open)
}

// fileListNav 是文件树的方向键，照 WebStorm 的树交互：
// ↑↓ 在目录与文件间移动，→ 展开目录或进首子项，← 收起目录或回父目录，Enter 展开/收起目录或打开文件 diff；
// 方向键绝不跨栏，⇧Tab 交给 back 返回左侧列表。
type fileListNav struct {
	focus  *bool   // 为 true 时列表拿焦点并定位首行光标，不自动强开 diff
	cursor *string // 当前光标行键：目录为 "dir:<path>"，文件为文件路径
	live   bool    // 为 true 时 ↑↓ 落到文件行即实时预览 diff（日志浮层、推送预览）
	back   func()
}

func (nav fileListNav) keys(a *app, list *ui.ListElement[treeRow, string], folded map[string]bool, rows []treeRow, files []gitx.FileChange, selected func(int) bool, open func(int)) {
	rowKey := func(r treeRow) string {
		if r.dir {
			return "dir:" + r.path
		}
		return files[r.entry].Path
	}
	curRow := func() int {
		if nav.cursor != nil && *nav.cursor != "" {
			for i, r := range rows {
				if rowKey(r) == *nav.cursor {
					return i
				}
			}
		}
		for i, r := range rows {
			if !r.dir && selected(r.entry) {
				return i
			}
		}
		return -1
	}
	moveTo := func(idx int, openIfLive bool) {
		if idx < 0 || idx >= len(rows) {
			return
		}
		r := rows[idx]
		if nav.cursor != nil {
			*nav.cursor = rowKey(r)
		}
		if openIfLive && nav.live && !r.dir {
			open(r.entry)
		}
		list.ScrollTo(idx, 0)
		// 打开 diff 不该把焦点从列表拿走，接着按 ↑↓
		list.Focus()
		a.markDirty()
	}
	if nav.focus != nil && *nav.focus {
		list.Focus()
		*nav.focus = false
		if curRow() < 0 && len(rows) > 0 && nav.cursor != nil {
			*nav.cursor = rowKey(rows[0])
		}
		a.markDirty()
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
			if len(rows) > 0 {
				moveTo(0, true)
			}
			return
		}
		if cur > 0 {
			moveTo(cur-1, true)
		}
	})
	list.OnShortcut(0, ui.KeyRight, func() {
		cur := curRow()
		if cur < 0 || !rows[cur].dir {
			return
		}
		r := rows[cur]
		if folded[r.path] {
			folded[r.path] = false
			a.markDirty()
			return
		}
		if cur+1 < len(rows) && rows[cur+1].depth > r.depth {
			moveTo(cur+1, true)
		}
	})
	list.OnShortcut(0, ui.KeyLeft, func() {
		cur := curRow()
		if cur < 0 {
			return
		}
		r := rows[cur]
		if r.dir && !folded[r.path] {
			folded[r.path] = true
			a.markDirty()
			return
		}
		for p := cur - 1; p >= 0; p-- {
			if rows[p].dir && rows[p].depth < r.depth {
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
		if r.dir {
			folded[r.path] = !folded[r.path]
			a.markDirty()
			return
		}
		open(r.entry)
		list.Focus()
		a.markDirty()
	})
	if nav.back != nil {
		list.OnShortcut(ui.Shift, ui.KeyTab, func() {
			nav.back()
			a.markDirty()
		})
	}
}

// --- Push 对话框

type pushState struct {
	read                                         gitRead
	request                                      appRequest
	repository                                   *gitState
	view                                         *filesView
	preview                                      *gitx.PushPreviewRead
	previewIdentity                              gitx.RepositoryIdentity
	remote, followHead, loading, waiting, resume bool
	ws                                           string
	root                                         string // 推送的仓库
	branch                                       string
	plan                                         gitx.PushPlan
	loaded                                       bool
	err                                          string
	commit                                       *commitView
	picked                                       []string // ⌘、⇧ 或点击分支行多选的多个提交；空时选中的就是 commit
	anchor                                       string   // ⇧ 点选或 ⇧+↑↓ 区间多选的锚点
	navTrail                                     []string // 沿 → 跳父提交时记录的来源子提交栈，供 ← 原路退回
	listEl                                       ui.Element
	detail                                       *fileDoc // 右边看着的文件 diff，不在文档区里（文档区的 diff 会被对话框挡住）
	tags                                         bool
	pushing                                      bool
	reload                                       uint64 // 预览重读进行中又来一次时，只采用最后一次
	followFrom                                   string // 右边还显示着这个旧顶端、换 diff 还没回来
	followGen                                    uint64
	commitsScroll                                *ui.ScrollState
}

// openPush 推送当前分支。
func (a *app) openPush(m locales.Messages, w *workspace) {
	if a.typedFetch() {
		a.openTargetPush(w, "")
		return
	}
	v := a.filesFor(w)
	a.withRepos(v, func() {
		// 直接读 HEAD：文件栏没打开过时没有状态，w.Branch 在游离时是哈希
		branch, detached := gitx.HeadRef(v.git.repo)
		if v.git.repo == "" || branch == "" || detached {
			a.err = m.CompareDetachedPush()
			return
		}
		a.openPushBranch(w, branch)
	})
}

func (a *app) openPushBranch(w *workspace, branch string) {
	if a.typedFetch() {
		a.openTargetPush(w, branch)
		return
	}
	v := a.filesFor(w)
	root := v.git.repo
	ps := &pushState{ws: w.ID, root: root, branch: branch}
	a.push = ps
	a.pushBox.reset()
	a.loadLocalPush(ps)
}

// reloadPushIfOpen 在推送结束、对话框还开着时重读预览。进行中丢掉的那次结果要补回来。
func (a *app) reloadPushIfOpen(ps *pushState) {
	if ps == nil || a.push != ps || ps.pushing {
		return
	}
	if ps.remote {
		a.loadTargetPush(ps)
		return
	}
	a.loadLocalPush(ps)
}

// reloadOpenPush 在 Fetch、更新或推送之后重算开着的推送预览。正在推送时基线已经锁住，不重算。
func (a *app) reloadOpenPush(projectID string) {
	ps := a.push
	if ps == nil || ps.pushing {
		return
	}
	w := a.workspace(ps.ws)
	if w == nil || w.ProjectID != projectID {
		return
	}
	if ps.remote {
		a.loadTargetPush(ps)
		return
	}
	a.loadLocalPush(ps)
}

func (a *app) loadLocalPush(ps *pushState) {
	ps.reload++
	n := ps.reload
	prev := ""
	if len(ps.plan.Commits) > 0 {
		prev = ps.plan.Commits[0].Hash
	}
	root, branch := ps.root, ps.branch
	go func() {
		plan, err := gitx.PushPreview(context.Background(), root, branch)
		a.update(func() {
			if a.push != ps || ps.reload != n || ps.pushing {
				return
			}
			ps.loaded = true
			if err != nil {
				ps.err = errtext.Text(err)
				if ps.commit != nil {
					ps.commit.read.stop()
					ps.commit = nil
				}
				ps.picked, ps.anchor = nil, ""
				ps.clearDetail()
				return
			}
			ps.plan, ps.err = plan, ""
			a.followPushTip(ps, prev)
		})
	}()
}

// selected 返回推送弹窗里当前选中的提交哈希列表：多选时为 picked，否则为单选的 commit。
func (ps *pushState) selected() []string {
	if len(ps.picked) > 0 {
		return ps.picked
	}
	if ps.commit != nil {
		return []string{ps.commit.info.Hash}
	}
	return nil
}

// clickPushCommit 按 WebStorm 推送弹窗交互处理提交点选：单击单选，⌘ 加减选，⇧ 区间多选。
func (a *app) clickPushCommit(ps *pushState, ci gitx.CommitInfo, mods ui.Modifiers) {
	curFocus := ""
	if ps.commit != nil {
		curFocus = ps.commit.info.Hash
	}
	picked, anchor, ordered, focus := applyCommitSelection(ps.plan.Commits, ps.plan.Commits, ps.selected(), curFocus, ps.anchor, ci, mods)
	ps.picked, ps.anchor = picked, anchor
	ps.clearDetail()
	switch len(ordered) {
	case 0:
		if ps.commit != nil {
			ps.commit.read.stop()
			ps.commit = nil
		}
	case 1:
		a.selectCommit(ps.root, &ps.commit, ordered[0])
	default:
		a.selectCommits(ps.root, &ps.commit, ordered, focus)
	}
}

// selectAllPushCommits 照 WebStorm 推送弹窗选中顶部分支行或按 ⌘A：一次选中全部待推送提交以合并查看总改动。
func (a *app) selectAllPushCommits(ps *pushState) {
	commits := ps.plan.Commits
	if len(commits) == 0 {
		return
	}
	ps.clearDetail()
	if len(commits) == 1 {
		ps.picked, ps.anchor = nil, commits[0].Hash
		a.selectCommit(ps.root, &ps.commit, commits[0])
		return
	}
	allHashes := make([]string, len(commits))
	for i, c := range commits {
		allHashes[i] = c.Hash
	}
	ordered := selectedCommitsInOrder(commits, allHashes)
	// 锚点放首行、焦点放末行，使 [anchor..focus] 覆盖完整区间，按 ⇧+↑ 可从末行平滑逐条收缩。
	ps.picked, ps.anchor = allHashes, commits[0].Hash
	a.selectCommits(ps.root, &ps.commit, ordered, commits[len(commits)-1])
}

// followPushTip 把正看着的、将要推送的最新提交对齐到新的最新提交；多选时按存活提交重新收敛。
func (a *app) followPushTip(ps *pushState, prev string) {
	if len(ps.plan.Commits) == 0 {
		if ps.commit != nil {
			ps.commit.read.stop()
			ps.commit = nil
		}
		ps.picked, ps.anchor = nil, ""
		ps.clearDetail()
		return
	}
	if ps.commit != nil && len(ps.commit.commits) > 1 {
		if a.reconcileMultiSelection(ps.root, ps.plan.Commits, &ps.picked, &ps.anchor, &ps.commit) {
			ps.clearDetail()
		}
		return
	}
	if prev == "" {
		return
	}
	next := ps.plan.Commits[0]
	// 上一次换成新顶端的 diff 还没回来时，计划里的「上一个顶端」已经是中间那次。右边实际显示的才是要接着跟的。
	// 右边已经不是那个提交（人点开了别的）就把残留清掉，否则之后再点回这次旧提交会被当成顶端跟走。
	if ps.followFrom != "" && ps.detail != nil && ps.detail.diff != nil && ps.detail.diff.newRev == ps.followFrom {
		prev = ps.followFrom
		if next.Hash == prev {
			ps.followFrom = ""
		}
	} else if ps.followFrom != "" {
		ps.followFrom = ""
	}
	if next.Hash != prev && ps.detail != nil && ps.detail.diff != nil && ps.detail.diff.newRev == prev && ps.detail.diff.rel != "" {
		a.retargetPushDetail(ps, next, ps.detail.diff.rel)
		return
	}
	if next.Hash != prev && ps.commit != nil && ps.commit.info.Hash == prev {
		ps.picked, ps.anchor = nil, next.Hash
		if ps.remote {
			a.loadTargetPushCommit(ps, next)
		} else {
			a.selectCommit(ps.root, &ps.commit, next)
		}
		return
	}
	if ps.commit != nil && !containsCommit(ps.plan.Commits, ps.commit.info.Hash) {
		ps.commit.read.stop()
		ps.commit, ps.picked, ps.anchor = nil, nil, ""
		ps.clearDetail()
	}
}

// retargetPushDetail 把推送对话框右边的 diff 换成新提交里的同一个文件。
func (a *app) retargetPushDetail(ps *pushState, info gitx.CommitInfo, rel string) {
	v := ps.view
	if v == nil {
		v = a.files[ps.ws]
	}
	if v == nil {
		return
	}
	if ps.remote {
		a.retargetTargetPushDetail(ps, v, info, rel)
		return
	}
	prev := ""
	if ps.detail != nil && ps.detail.diff != nil {
		prev = ps.detail.diff.newRev
	}
	ps.followGen++
	gen := ps.followGen
	ps.followFrom = prev
	n := ps.reload
	go func() {
		files, err := gitx.CommitFiles(context.Background(), ps.root, info.Hash)
		a.update(func() {
			if a.push != ps || ps.followGen != gen {
				return
			}
			if ps.pushing || ps.followFrom != prev || ps.detail == nil || ps.detail.diff == nil || ps.detail.diff.rel != rel || ps.detail.diff.newRev != prev || err != nil {
				ps.followFrom = ""
				return
			}
			if ps.reload != n {
				return
			}
			ps.followFrom = ""
			cv := &commitView{info: info, root: ps.root, files: files}
			ps.commit, ps.picked, ps.anchor = cv, nil, info.Hash
			for i, f := range files {
				if f.Path == rel {
					a.pushShow(v, ps, i, true)
					return
				}
			}
			ps.clearDetail()
		})
	}()
}

// pushListPane 是推送对话框里提交列表的宽度。
var pushListPane = pane{380, 240, 560}

func (a *app) pushDialog() {
	c := ui.Current()
	t, p := curPalette()
	ps := a.push
	if ps == nil || a.confirming {
		return
	}
	if ps.remote {
		a.resumeTargetPush(ps)
		ui.OnCleanup(func() {
			if a.push != ps || !a.targetGitReady() {
				ps.cancelTargetPush()
			}
		})
	}
	box := &a.pushBox
	box.min = [2]ui.Rect{{W: 560, H: 300}, {W: 860, H: 420}}
	box.mode = 0
	if ps.detail != nil {
		box.mode = 1
	}
	openSig := ui.NewSignal(true)
	ui.Watch(openSig.Get, func(v, _ bool) {
		if !v {
			if ps.remote || !ps.pushing {
				a.closePush(ps)
				a.markDirty()
			} else {
				openSig.Set(true)
			}
		}
	})
	ui.Dialog(openSig, func(panel ui.Element) {
		panel.Style(style.MaxWidth(func() float32 { return max(c.Size().Get().Width-2*dialogMargin, 560) }))
		box.apply(panel)
		defer box.grips()
		w := a.workspace(ps.ws)
		if w == nil {
			a.closePush(ps)
			return
		}
		v := a.filesFor(w)
		// 看 diff 时对话框加宽加高，最右边是 diff
		width, height := float32(760), float32(320)
		if ps.detail != nil {
			width, height = 1080, 560
		}
		dlg := ui.Column().Style(style.Gap(12))
		if box.sized() {
			dlg.Style(style.Grow(1), style.Shrink(1))
		} else {
			dlg.Style(style.Width(width))
		}
		dlg.Children(func() {
			box.titleBar(L().ComparePushTitle(), func() {
				pressable(iconButtonSized(iconClose, L().CommonClose(), compactBox(), smallIcon())).OnClick(func() {
					a.closePush(ps)
					a.markDirty()
				})
			})
			if ps.remote {
				mutedText(L().PushPreviewNotice(), style.LineHeight(1.4))
				if ps.err != "" {
					smallText(ps.err, style.Palette.Danger, style.LineHeight(1.4))
				}
			}
			body := ui.Row().Style(style.Gap(0), style.Align(style.Stretch))
			if box.sized() {
				body.Style(style.Grow(1), style.Shrink(1))
			} else {
				body.Style(style.Height(height))
			}
			body.Children(func() {
				pushListW := a.paneWidthSig(&a.state.PushListWidth, pushListPane)
				ui.Column().Style(style.Width(pushListW.Get), style.NoShrink(true)).Children(func() {
					plan := ps.plan
					switch {
					case !ps.loaded:
						if ps.err == "" {
							mutedText(L().CommonLoading(), style.Padding(4))
						}
						return
					case ps.err != "" && !ps.remote:
						smallText(ps.err, style.Palette.Danger, style.Padding(4), style.LineHeight(1.4))
						return
					}
					sel := ps.selected()
					branchLine := plan.Branch + " → " + plan.Remote + " : " + plan.RemoteBranch
					allSelected := len(plan.Commits) > 0 && len(sel) == len(plan.Commits)
					branchRow := ui.Row().Key("push-branch-header").Style(style.Gap(6), style.Padding(4, 8), style.Margin(0, 6, 4, 6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(branchLine)
					if len(plan.Commits) > 0 {
						selectedBg(branchRow, allSelected)
						branchRow.OnClick(func() {
							a.selectAllPushCommits(ps)
							ps.listEl.Focus()
							a.markDirty()
						})
					}
					branchRow.Children(func() {
						ui.Text(branchLine).Style(style.FontSize(fsCode), style.Font(monoFont), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
						if plan.NewBranch {
							label := L().CompareNewBranch()
							if ps.remote {
								label = L().PushPreviewMissing()
							}
							smallText(label, p.sage, style.NoShrink(true))
						}
					})
					if ps.preview != nil && ps.preview.More {
						mutedText(L().LogMoreCommitCount(len(plan.Commits)), style.Padding(0, 4, 4, 4))
						mutedText(L().PushPreviewLimit(len(plan.Commits)), style.Padding(0, 4, 8, 4))
					}
					if plan.Gone && !ps.remote {
						mutedText(L().ComparePushGone(plan.Remote, plan.RemoteBranch), style.Padding(0, 4, 8, 4), style.LineHeight(1.4))
					}
					if len(plan.Commits) == 0 {
						label := L().ComparePushEmpty()
						if ps.remote {
							label = L().PushPreviewEmpty()
						}
						mutedText(label, style.Padding(4))
						return
					}
					if ps.commitsScroll == nil {
						ps.commitsScroll = ui.NewScrollState()
					}
					commits := plan.Commits
					var list *ui.ListElement[gitx.CommitInfo, string]
					list = ui.List(commits, func(ci gitx.CommitInfo) string { return ci.Hash }, func(ci gitx.CommitInfo, r ui.ListRow) {
						i := r.Index()
						commitRow(ci, slices.Contains(sel, ci.Hash), i == 0, i == len(commits)-1, laneColor(t, 0)).OnClick(func() {
							ps.navTrail = nil
							a.clickPushCommit(ps, ci, ui.Current().Modifiers())
							list.Focus()
							a.markDirty()
						})
					}).Style(style.Grow(1))
					list.Key("push-commits")
					list.Focusable()
					list.TrackScroll(ps.commitsScroll)
					ps.listEl = list.Element
					curIdx := func() int {
						if ps.commit != nil {
							return slices.IndexFunc(commits, func(x gitx.CommitInfo) bool { return x.Hash == ps.commit.info.Hash })
						}
						return -1
					}
					move := func(j int, mods ui.Modifiers, clearTrail bool) {
						cur := curIdx()
						if j >= 0 && j < len(commits) && j != cur {
							if clearTrail {
								ps.navTrail = nil
							}
							a.clickPushCommit(ps, commits[j], mods)
							list.ScrollTo(j, 0)
							a.markDirty()
						}
					}
					list.OnShortcut(0, ui.KeyDown, func() { move(curIdx()+1, 0, true) })
					list.OnShortcut(0, ui.KeyUp, func() { move(max(curIdx()-1, 0), 0, true) })
					list.OnShortcut(ui.Shift, ui.KeyDown, func() { move(curIdx()+1, ui.Shift, true) })
					list.OnShortcut(ui.Shift, ui.KeyUp, func() { move(max(curIdx()-1, 0), ui.Shift, true) })
					list.OnShortcut(0, ui.KeyRight, func() {
						cur := curIdx()
						if j := commitParentTarget(commits, cur); j >= 0 {
							pushNavTrail(&ps.navTrail, commits[cur].Hash)
							move(j, 0, false)
						}
					})
					list.OnShortcut(0, ui.KeyLeft, func() {
						if j := commitChildTarget(commits, curIdx(), &ps.navTrail); j >= 0 {
							move(j, 0, false)
						}
					})
					list.OnShortcut(ui.Cmd, ui.KeyA, func() {
						a.selectAllPushCommits(ps)
						a.markDirty()
					})
					list.OnKey(func(k ui.KeyEvent) bool {
						if k.Mods != 0 || k.Key != ui.KeyTab {
							return false
						}
						if ps.commit != nil && ps.commit.err == "" && len(ps.commit.files) > 0 {
							ps.commit.focus = true
							a.markDirty()
							return true
						}
						return false
					})
				})
				a.paneDivider("push-list-grip", &a.state.PushListWidth, pushListPane, 1)
				files := ui.Column()
				if ps.detail != nil {
					files.Style(style.Width(240), style.Shrink(0))
				} else {
					files.Style(style.Grow(1))
				}
				files.Children(func() {
					if ps.commit == nil {
						mutedText(L().CompareSelectCommit(), style.Padding(12, 16))
						return
					}
					cv := ps.commit
					ui.Column().Style(style.Padding(4, 16, 6, 16), style.Gap(4), style.NoShrink(true)).Children(func() {
						if len(cv.commits) > 1 {
							commitMultiHeader(L(), cv)
							return
						}
						bodyText(cv.info.Subject, style.FontWeight(style.Weight(fwMedium)))
						mutedText(cv.info.Hash[:min(len(cv.info.Hash), 10)]+"  "+cv.info.Author, style.Font(monoFont))
					})
					if cv.err != "" {
						smallText(cv.err, style.Palette.Danger, style.Padding(6, 16))
						if ps.remote {
							pressable(textButton(L().CommonRefresh())).Disabled(cv.loading).OnClick(func() {
								if len(cv.commits) > 1 {
									a.loadTargetPushCommits(ps, cv.commits, cv.info)
								} else {
									a.loadTargetPushCommit(ps, cv.info)
								}
								a.markDirty()
							})
						}
					}
					if cv.files == nil {
						if cv.err == "" {
							mutedText(L().CommonLoading(), style.Padding(6, 16))
						}
					} else if len(cv.files) == 0 && len(cv.commits) > 1 {
						mutedText(L().CompareNoDifference(), style.Padding(6, 16))
					} else {
						selected := func(i int) bool { return ps.detail != nil && ps.detail.diff.rel == cv.files[i].Path }
						a.fileChangeList(&cv.list, &cv.folded, cv.files, selected, func(i int) { a.pushShow(v, ps, i, true) }, fileListNav{focus: &cv.focus, cursor: &cv.cursor, live: true, back: func() { ps.listEl.Focus() }})
					}
				})
				if ps.detail != nil {
					a.pushDetail(v, ps)
				}
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Checkbox(ptrSignal(&ps.tags, a.markDirty), L().ComparePushTags()).Disabled(ps.pushing)
				if ps.remote {
					pressable(textButton(L().CommonRefresh())).Disabled(ps.loading || ps.waiting).OnClick(func() {
						a.loadTargetPush(ps)
						a.markDirty()
					})
				}
				if ps.remote {
					if s := a.pushFor(ps.repository); s != nil {
						a.pushOperationBar(s)
					}
				}
				ui.Spacer()
				pressable(textButton(L().CommonCancel())).OnClick(func() {
					a.closePush(ps)
					a.markDirty()
				})
				ready := ps.loaded && ps.err == "" && (len(ps.plan.Commits) > 0 || ps.plan.NewBranch) && !ps.pushing
				if ps.remote {
					ready = a.pushWritable(ps)
				}
				force := pressable(textButton(L().CompareForcePushEllipsis())).Tooltip(L().CompareForcePushTip())
				push := pressable(accentButton(L().ComparePush()))
				if !ready {
					force.Disabled(true)
					push.Disabled(true)
				}
				m := L()
				if ready {
					push.OnClick(func() {
						a.doPush(m, v, ps, false)
						a.markDirty()
					})
					force.OnClick(func() {
						if ps.remote {
							a.startPush(m, ps, true)
						} else {
							a.confirm(m.CompareForcePushConfirm(ps.plan.Branch), m.CompareForcePushBody(ps.plan.Remote+"/"+ps.plan.RemoteBranch), m.CompareForcePush(), func() {
								a.update(func() { a.doPush(m, v, ps, true) })
							})
						}
						a.markDirty()
					})
				}
			})
		})
	})
}

// pushShow 在对话框右边打开选中提交里第 i 个文件的 diff；排版和忽略空白沿用上一个，地方窄，默认上下合并。
func (a *app) pushShow(v *filesView, ps *pushState, i int, first bool) {
	cv := ps.commit
	df := &diffDoc{diffSpec: cv.diffSpecs()[i], first: first}
	df.state = editor.DiffState{Layout: editor.DiffUnified, IgnoreWhitespace: true, ExpandUnchanged: a.state.DiffExpandUnchanged}
	if old := ps.detail; old != nil {
		df.state.Layout, df.state.IgnoreWhitespace = old.diff.state.Layout, old.diff.state.IgnoreWhitespace
	}
	ps.clearDetail()
	ps.detail = &fileDoc{fileDocument: &fileDocument{path: diffKey(df.abs(), df.diffSpec), kind: docLoading, started: true}, diff: df}
	a.loadDiff(v, ps.detail)
	a.markDirty()
}

// pushStep 是 diff 里的上一处 / 下一处：到头了换到文件树里的上一个 / 下一个文件。
func (a *app) pushStep(m locales.Messages, v *filesView, ps *pushState, dir int) {
	d, cv := ps.detail, ps.commit
	if d == nil || cv == nil || cv.loading || d.diff.loading || diffStepHunk(d, dir) {
		return
	}
	df := d.diff
	paths := make([]string, len(cv.files))
	for i, f := range cv.files {
		paths[i] = f.Path
	}
	var order []int
	for _, row := range changeTree(paths, nil) {
		if !row.dir {
			order = append(order, row.entry)
		}
	}
	if j := slices.IndexFunc(order, func(i int) bool { return paths[i] == df.rel }) + dir; j >= 0 && j < len(order) {
		a.pushShow(v, ps, order[j], dir > 0)
		return
	}
	diffBoundaryHint(m, df, dir)
}

// pushDetail 是对话框右边的 diff，只读。
func (a *app) pushDetail(v *filesView, ps *pushState) {
	_, p := curPalette()
	d := ps.detail
	df := d.diff
	a.bindShortcut("nextChange", func() { a.pushStep(L(), v, ps, 1) })
	a.bindShortcut("prevChange", func() { a.pushStep(L(), v, ps, -1) })
	ui.Column().Style(style.Grow(1), style.Shrink(1), style.Margin(0, 0, 0, 12), style.Radius(rControl), style.Background(p.fill), style.Overflow(style.Clip)).Children(func() {
		ui.Row().Style(style.Height(sz(36)), style.NoShrink(true), style.Padding(0, 6, 0, 6), style.Gap(4), style.Align(style.Center)).Children(func() {
			pressable(iconButtonSized(iconArrowUp, a.withKey(L().GitPreviousChange(), "prevChange"), buttonBox(), iconSize)).OnClick(func() {
				a.pushStep(L(), v, ps, -1)
				a.markDirty()
			})
			pressable(iconButtonSized(iconArrowDown, a.withKey(L().GitNextChange(), "nextChange"), buttonBox(), iconSize)).OnClick(func() {
				a.pushStep(L(), v, ps, 1)
				a.markDirty()
			})
			if d.kind == docDiff {
				vline().Style(style.Height(smallIcon()), style.Margin(0, 2))
				a.diffCollapseToggle(d)
			}
			mutedText(gitDiffPath(df.orig, df.rel), style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.Padding(0, 4)).Tooltip(gitRenamePath(df.orig, df.rel))
			if d.kind == docDiff {
				diffStatsText(df, false)
			}
			ui.Spacer()
			if d.kind == docDiff {
				a.diffLayoutToggle(d)
			}
			if ps.remote && d.err != "" {
				pressable(iconButtonSized(iconRefresh, L().CommonRefresh(), compactBox(), smallIcon())).Disabled(df.loading).OnClick(func() {
					a.loadDiff(v, d)
					a.markDirty()
				})
			}
			pressable(iconButtonSized(iconClose, L().CompareHideDiff(), compactBox(), smallIcon())).OnClick(func() {
				ps.clearDetail()
				a.markDirty()
			})
		})
		if ps.detail == nil {
			return
		}
		hline()
		ui.Column().Style(style.Grow(1), style.Shrink(1)).Children(func() {
			a.diffContentBody(v, d, L().CompareBinary())
		})
	})
}

func (a *app) doPush(m locales.Messages, v *filesView, ps *pushState, force bool) {
	if ps.remote || v.remote || a.typedFetch() {
		a.startPush(m, ps, force)
		return
	}
	ps.pushing = true
	plan, tags := ps.plan, ps.tags
	a.gitDoKind(m, v.repoOrGone(ps.root), gitPush, "Push", func(ctx context.Context, root string) error {
		err := gitx.Push(ctx, root, plan, force, tags)
		a.update(func() {
			ps.pushing = false
			if err == nil && a.push == ps {
				a.closePush(ps)
			}
		})
		if gitx.Rejected(err) {
			if force {
				return errors.New(m.CompareForceRejected())
			}
			return errors.New(m.ComparePushRejected())
		}
		return err
	}, func() {
		msg := m.ComparePushed(len(plan.Commits), plan.Remote+"/"+plan.RemoteBranch)
		if len(plan.Commits) == 0 {
			msg = m.ComparePushedTo(plan.Remote + "/" + plan.RemoteBranch)
		}
		a.notify(msg, "", nil)
	})
}
