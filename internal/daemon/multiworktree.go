package daemon

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/internal/store"
)

// 多仓库目录上的 worktree 工作区：项目目录下有几个仓库（gitx.Discover 找到的），
// 给选中的每个仓库在工作区里同样的相对位置建一个 worktree，各仓库用同一个分支名、
// 从各自当时所在的分支开出来。工作区里只有这些仓库，项目目录里别的文件不带过来。

// addRepoWorktrees 给 w 建选中的仓库的 worktree，填上 w.Repos；中途失败时撤掉已经建好的。
// 返回的 undo 撤掉这次建的全部（worktree、这次新开的分支、目录），记录写不进数据库时用。
func (d *Daemon) addRepoWorktrees(ctx context.Context, proj store.Project, w *store.Workspace, names []string, base string) (undo func(), err error) {
	found := gitx.Discover(ctx, proj.Path, !proj.SingleRepo)
	byRel := map[string]string{}
	for _, r := range found.Repos {
		rel, err := filepath.Rel(proj.Path, r.Root)
		if err != nil || upward(rel) {
			continue
		}
		byRel[filepath.ToSlash(rel)] = r.Real
	}
	var repos []store.WorkspaceRepo
	for _, n := range names {
		rel := filepath.ToSlash(filepath.Clean(n))
		src, ok := byRel[rel]
		if !ok {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not a git repository in project %s", n, proj.Name)
		}
		if slices.ContainsFunc(repos, func(r store.WorkspaceRepo) bool { return r.Path == rel }) {
			continue
		}
		b := gitx.ResolveBaseRef(ctx, src, base)
		repos = append(repos, store.WorkspaceRepo{Path: rel, Source: src, Base: b})
	}
	if len(repos) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "no repositories selected")
	}
	// 外层仓库先建：嵌套仓库的 worktree 放在外层的 worktree 里面
	slices.SortFunc(repos, func(a, b store.WorkspaceRepo) int { return strings.Compare(repoSortKey(a.Path), repoSortKey(b.Path)) })
	if _, err := os.Stat(w.Path); err == nil {
		return nil, rpc.Errorf(rpc.CodeConflict, "%s already exists", w.Path)
	}
	type made struct {
		repo      store.WorkspaceRepo
		newBranch bool
	}
	var done []made
	undo = func() {
		ctx := context.WithoutCancel(ctx)
		for i := len(done) - 1; i >= 0; i-- {
			r := done[i].repo
			gitx.RemoveWorktree(ctx, r.Source, repoDir(w.Path, r.Path), true)
			if done[i].newBranch {
				gitx.DeleteBranch(ctx, r.Source, w.Branch, true)
			}
		}
		os.RemoveAll(w.Path)
	}
	for _, r := range repos {
		dir := repoDir(w.Path, r.Path)
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			undo()
			return nil, err
		}
		// 外层仓库跟踪着这个位置：软链（指向这个仓库）检出成了软链，子模块检出成空目录。
		// 软链换成这个仓库的 worktree；外层看到的这处改动由 repoDirty 略过
		if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			os.Remove(dir)
		}
		existed := gitx.BranchExists(ctx, r.Source, w.Branch)
		if err := gitx.AddWorktree(ctx, r.Source, dir, w.Branch, r.Base); err != nil {
			undo()
			return nil, rpc.Errorf(rpc.CodeConflict, "%s: %v", r.Path, err)
		}
		done = append(done, made{r, !existed})
	}
	w.Repos = repos
	return undo, nil
}

// repoSortKey 让 "." 排最前，父目录排在子目录前面。
func repoSortKey(rel string) string {
	if rel == "." {
		return ""
	}
	return rel
}

func repoDir(ws, rel string) string {
	return filepath.Join(ws, filepath.FromSlash(rel))
}

// upward 报告相对路径 rel 走到了上级目录（..foo 这种目录名不算）。
func upward(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// nestedIn 是 repos 里放在 rel 这个仓库里面的仓库，相对 rel 的路径。
func nestedIn(repos []store.WorkspaceRepo, rel string) []string {
	var out []string
	for _, r := range repos {
		if r.Path == rel {
			continue
		}
		switch {
		case rel == ".":
			out = append(out, r.Path)
		case strings.HasPrefix(r.Path, rel+"/"):
			out = append(out, strings.TrimPrefix(r.Path, rel+"/"))
		}
	}
	return out
}

// repoDirtyEntries 返回 worktree 里未提交的改动条目（-z 原始路径，不受非 ASCII/空格引号转义或前导空格裁剪影响），
// 放在它里面的另一个仓库的 worktree 不算：未跟踪的嵌套仓库（?? inner/），以及外层跟踪着的子模块、软链。
func repoDirtyEntries(ctx context.Context, w store.Workspace, r store.WorkspaceRepo) ([]gitx.DirtyEntry, error) {
	entries, err := gitx.DirtyEntries(ctx, repoDir(w.Path, r.Path))
	if err != nil || len(entries) == 0 {
		return entries, err
	}
	inner := nestedIn(w.Repos, r.Path)
	if len(inner) == 0 {
		return entries, nil
	}
	isNested := func(p string) bool {
		return slices.ContainsFunc(inner, func(n string) bool {
			return p == n+"/" || p == n || strings.HasPrefix(p, n+"/")
		})
	}
	var keep []gitx.DirtyEntry
	for _, e := range entries {
		// 嵌套子仓只会产生未跟踪目录（??）或仅工作区差异（" M"/" T"/" D"），
		// 若外层索引已有暂存改动（e.Code[0] 非空格且非 '?'）或涉及重命名/复制，则一律保留防止丢失用户暂存区修改。
		if e.OrigPath == "" && (e.Code == "??" || e.Code[0] == ' ') && isNested(e.Path) {
			continue
		}
		keep = append(keep, e)
	}
	return keep, nil
}

// repoDirty 是 worktree 里未提交的改动文本（剔除嵌套子仓 worktree 后），干净时为空。
func repoDirty(ctx context.Context, w store.Workspace, r store.WorkspaceRepo) (string, error) {
	entries, err := repoDirtyEntries(ctx, w, r)
	if err != nil || len(entries) == 0 {
		return "", err
	}
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = e.Format()
	}
	return strings.Join(lines, "\n"), nil
}

// reposDirty 报告多仓库工作区里有没有哪个仓库有未提交的改动。
func reposDirty(ctx context.Context, w store.Workspace) bool {
	for _, r := range w.Repos {
		if out, err := repoDirty(ctx, w, r); err == nil && out != "" {
			return true
		}
	}
	return false
}

// removeRepoWorktrees 删多仓库 worktree 工作区：先查所有仓库都没有未提交的改动，再从里往外逐个删，
// 最后删掉工作区目录（只剩建 worktree 时补的空目录；force 时连同别的文件）。left 是没删掉的工作区目录（里面还有别的文件）。
func (d *Daemon) removeRepoWorktrees(ctx context.Context, w store.Workspace, force, deleteBranch, discard bool) (left string, repoGone bool, err error) {
	// 仓库已经没了（项目目录被删或挪走、磁盘没挂载）的：git 删不了它的 worktree，force 时跳过；留下的目录要 discard 才删
	var gone []string
	for _, r := range w.Repos {
		if isRepoGone(r.Source) {
			gone = append(gone, r.Source)
		}
	}
	if len(gone) > 0 && !force {
		return "", false, rpc.Errorf(rpc.CodeConflict, "repository %s no longer exists; pass force to remove the workspace anyway", strings.Join(gone, ", "))
	}
	if !force {
		var dirty []string
		for _, r := range w.Repos {
			if _, err := os.Stat(repoDir(w.Path, r.Path)); err != nil {
				continue
			}
			if out, err := repoDirty(ctx, w, r); err == nil && out != "" {
				dirty = append(dirty, r.Path+":\n"+out)
			}
		}
		if len(dirty) > 0 {
			return "", false, rpc.Errorf(rpc.CodeConflict, "worktree has uncommitted changes; pass force to discard:\n%s", strings.Join(dirty, "\n"))
		}
	}
	if deleteBranch && w.Branch != "" {
		var branchErrs []string
		for _, r := range w.Repos {
			if slices.Contains(gone, r.Source) {
				continue
			}
			if err := gitx.CanDeleteBranch(ctx, r.Source, w.Branch, repoDir(w.Path, r.Path), force); err != nil {
				branchErrs = append(branchErrs, fmt.Sprintf("%s: %v", r.Path, err))
			}
		}
		if len(branchErrs) > 0 {
			return "", false, rpc.Errorf(rpc.CodeConflict, "%s", strings.Join(branchErrs, "\n"))
		}
	}
	d.closeWorkspaceTerminals(w.ID)
	var removeErrs, branchErrs []string
	for i := len(w.Repos) - 1; i >= 0; i-- {
		r := w.Repos[i]
		dir := repoDir(w.Path, r.Path)
		if slices.Contains(gone, r.Source) {
			continue
		}
		if _, err := os.Stat(dir); err == nil {
			// 里面放过别的仓库的 worktree：它刚被删掉，外层看到的是删掉的子模块、软链或空目录，
			// 前面已经查过没有别的改动，强制删
			if err := gitx.RemoveWorktree(ctx, r.Source, dir, force || len(nestedIn(w.Repos, r.Path)) > 0); err != nil {
				removeErrs = append(removeErrs, fmt.Sprintf("%s: %v", r.Path, err))
				continue
			}
		} else {
			// 目录已经被删掉了：清掉仓库里的 worktree 记录
			gitx.PruneWorktrees(ctx, r.Source)
		}
		if deleteBranch && w.Branch != "" && gitx.BranchExists(ctx, r.Source, w.Branch) {
			if err := gitx.DeleteBranch(ctx, r.Source, w.Branch, force); err != nil {
				branchErrs = append(branchErrs, fmt.Sprintf("%s: worktree removed but %v", r.Path, err))
			}
		}
	}
	if len(removeErrs) > 0 {
		return "", false, rpc.Errorf(rpc.CodeConflict, "%s", strings.Join(append(removeErrs, branchErrs...), "\n"))
	}
	if len(branchErrs) > 0 {
		// 所有存活仓库的 worktree 已移除，先尊重失联仓库的 discard 保护再清理数据库记录防止僵尸工作区。
		if len(gone) > 0 {
			d.removeLeftover(w.Path, discard)
		} else if force {
			os.RemoveAll(w.Path)
		} else {
			removeEmptyDirs(w.Path)
		}
		d.store.DeleteEndedTerminals(w.ID)
		if delErr := d.store.DeleteWorkspace(w.ID); delErr != nil {
			branchErrs = append(branchErrs, fmt.Sprintf("delete workspace failed: %v", delErr))
		}
		return "", false, rpc.Errorf(rpc.CodeConflict, "%s", strings.Join(branchErrs, "\n"))
	}
	if len(gone) > 0 {
		return d.removeLeftover(w.Path, discard), true, nil
	}
	if force {
		os.RemoveAll(w.Path)
	} else {
		removeEmptyDirs(w.Path)
	}
	if _, err := os.Stat(w.Path); err == nil {
		left = w.Path
	}
	return left, false, nil
}

// removeEmptyDirs 从下往上删掉 dir 里的空目录（含 dir 本身），有文件的留着。
func removeEmptyDirs(dir string) {
	var dirs []string
	filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		os.Remove(dirs[i])
	}
}

// repoChanges 是多仓库 worktree 工作区里一个仓库相对它的基准分支的改动。
type repoChanges struct {
	Path string `json:"path"`
	Base string `json:"base"`
	gitx.Changes
	Error string `json:"error,omitempty"`
}

// repoDiff 是一个仓库相对基准分支的改动；未跟踪文件不算放在它里面的另一个仓库的 worktree。
func repoDiff(ctx context.Context, w store.Workspace, r store.WorkspaceRepo) (gitx.Changes, error) {
	c, err := gitx.DiffSummary(ctx, repoDir(w.Path, r.Path), r.Base)
	if err != nil || len(nestedIn(w.Repos, r.Path)) == 0 {
		return c, err
	}
	c.Untracked, c.Dirty = 0, false
	if entries, err := repoDirtyEntries(ctx, w, r); err == nil {
		for _, e := range entries {
			if e.Code == "??" {
				c.Untracked++
			} else {
				c.Dirty = true
			}
		}
	}
	return c, nil
}

// diffRepos 统计各仓库的改动，返回各仓库的和合计。
func diffRepos(ctx context.Context, w store.Workspace) ([]repoChanges, gitx.Changes) {
	var out []repoChanges
	var sum gitx.Changes
	for _, r := range w.Repos {
		rc := repoChanges{Path: r.Path, Base: r.Base}
		c, err := repoDiff(ctx, w, r)
		if err != nil {
			rc.Error = err.Error()
		} else {
			rc.Changes = c
			sum.Commits += c.Commits
			sum.Files += c.Files
			sum.Insertions += c.Insertions
			sum.Deletions += c.Deletions
			sum.Untracked += c.Untracked
			sum.Dirty = sum.Dirty || c.Dirty
		}
		out = append(out, rc)
	}
	return out, sum
}

// targetDirDirtyTracked 检查合入目标目录是否存在已跟踪文件的未提交改动；
// 当目标目录是另一个多仓 worktree 的外层仓库时，剔除其嵌套子仓的纯工作区差异（如软链替换、子模块提交推进）。
func (d *Daemon) targetDirDirtyTracked(ctx context.Context, dir string) (bool, error) {
	if d != nil && d.store != nil {
		if ws, err := d.store.Workspaces(""); err == nil {
			for _, tw := range ws {
				if len(tw.Repos) == 0 {
					continue
				}
				for _, tr := range tw.Repos {
					if len(nestedIn(tw.Repos, tr.Path)) == 0 {
						continue
					}
					if samePath(repoDir(tw.Path, tr.Path), dir) {
						entries, rerr := repoDirtyEntries(ctx, tw, tr)
						if rerr != nil {
							return true, rerr
						}
						for _, e := range entries {
							if e.Code != "??" {
								return true, nil
							}
						}
						return false, nil
					}
				}
			}
		}
	}
	out, err := gitx.DirtyTracked(ctx, dir)
	return out != "", err
}

// mergeRepos 把各仓库的分支合回各自的基准分支：合进检出了基准分支的那个 worktree
// （一般是项目里的仓库；从多仓库 worktree 派出去的 worker，基准是派发方的分支，合进派发方的 worktree）。
// 先查完所有仓库再动手：有一个不能合（没提交的改动、没有哪里检出了基准分支）就一个都不合；没有新提交的仓库跳过。
func (d *Daemon) mergeRepos(ctx context.Context, w store.Workspace) (workspaceMergeResult, error) {
	type target struct {
		repo store.WorkspaceRepo
		dir  string
	}
	var todo []target
	var problems []string
	untracked := 0
	for _, r := range w.Repos {
		c, err := repoDiff(ctx, w, r)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s: %v", r.Path, err))
			continue
		case c.Dirty:
			problems = append(problems, fmt.Sprintf("worktree %s has uncommitted changes; commit them first", r.Path))
			continue
		case c.Commits == 0:
			untracked += c.Untracked
			continue
		}
		dir := gitx.CheckedOutAt(ctx, r.Source, r.Base)
		if dir == "" {
			if cur, ok := gitx.HeadMatchesRef(ctx, r.Source, r.Base); ok {
				dir = r.Source
			} else {
				problems = append(problems, fmt.Sprintf("repository %s is on branch %s, not %s; switch it before merging", r.Path, cur, r.Base))
				continue
			}
		}
		if dirty, err := d.targetDirDirtyTracked(ctx, dir); err != nil || dirty {
			problems = append(problems, fmt.Sprintf("repository %s has uncommitted changes in %s; commit or stash them first", r.Path, dir))
			continue
		}
		// 合并会冲突的先挡掉：一个仓库合了、下一个才冲突，就成了只合了一半
		// 查不了（git 太旧、命令失败）也挡住：不知道会不会冲突就不动手
		// 按目标目录实际合入基线 HEAD 预测冲突，避免 detached HEAD 前移后漏检冲突。
		if files, err := gitx.MergeConflicts(ctx, dir, "HEAD", w.Branch); err != nil {
			problems = append(problems, fmt.Sprintf("repository %s: %v", r.Path, err))
			continue
		} else if len(files) > 0 {
			problems = append(problems, fmt.Sprintf("repository %s would conflict when merging into %s: %s", r.Path, r.Base, strings.Join(files, ", ")))
			continue
		}
		todo = append(todo, target{r, dir})
	}
	if len(problems) > 0 {
		return workspaceMergeResult{}, rpc.Errorf(rpc.CodeConflict, "nothing merged:\n%v", strings.Join(problems, "\n"))
	}
	if len(todo) == 0 {
		if untracked > 0 {
			return workspaceMergeResult{}, rpc.Errorf(rpc.CodeConflict, "nothing to merge: %s has no commits in any repository (%d untracked files are not committed)", w.Branch, untracked)
		}
		return workspaceMergeResult{}, rpc.Errorf(rpc.CodeConflict, "nothing to merge: %s has no commits in any repository", w.Branch)
	}
	var merged []string
	for _, t := range todo {
		if err := gitx.Merge(ctx, t.dir, w.Branch); err != nil {
			if len(merged) > 0 {
				return workspaceMergeResult{}, rpc.Errorf(rpc.CodeConflict, "merge into %s failed and was rolled back (already merged: %s): %v", t.repo.Path, strings.Join(merged, ", "), err)
			}
			return workspaceMergeResult{}, rpc.Errorf(rpc.CodeConflict, "merge into %s failed and was rolled back: %v", t.repo.Path, err)
		}
		merged = append(merged, t.repo.Path)
	}
	return workspaceMergeResult{Merged: w.Branch, Repos: merged}, nil
}
