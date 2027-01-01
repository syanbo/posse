package app

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/locales"
)

// worktree 工作区相对基准分支（建工作区时分出来的那个）的状态：改动页顶上一行，
// 写基准分支上有几个新提交、这个分支有几个提交待合回去、现在合并会不会冲突，带同步和合并的按钮。
// 冲突照前面讨论的做法放在 worktree 里解决：先把基准分支合并进来（或 rebase 上去），再合回项目目录。

// hasBase 报告工作区是不是记着基准分支的 worktree。
func hasBase(w *workspace) bool { return w.Kind == "worktree" && w.BaseRef != "" }

// pollBase 和传入、传出一起每 10 秒在后台重算，结果记在 tr 上。
func pollBase(ctx context.Context, w *workspace, prev *gitx.Divergence) (gitx.Divergence, bool) {
	if !hasBase(w) {
		return gitx.Divergence{}, false
	}
	d, err := gitx.BaseDivergence(ctx, w.Path, w.BaseRef, prev)
	return d, err == nil
}

// baseTip 是分支按钮悬停提示里相对基准分支的几行。
func baseTip(m locales.Messages, base string, tr *trackInfo) string {
	if !tr.baseOK {
		return ""
	}
	d := tr.base
	var tip string
	if d.Behind > 0 {
		tip += "\n" + m.BranchBaseNew(base, d.Behind)
	}
	if d.Ahead > 0 {
		tip += "\n" + m.BranchBaseAhead(d.Ahead, base)
	}
	if len(d.Conflicts) > 0 {
		tip += "\n" + m.BranchBaseConflicts(len(d.Conflicts))
	}
	if tr.basePrediction == gitx.DivergenceUnavailable {
		tip += "\n" + m.BranchPredictionUnavailable(tr.baseReason)
	}
	if tr.baseErr != "" {
		tip += "\n" + tr.baseErr
	}
	return tip
}

// baseRow 画在改动页的分支行下面；rebase、合并进行中时让给操作横幅。
func (a *app) baseRow(w *workspace, v *filesView) {
	c := ui.Current()
	if !baseRepository(w, v) || v.git.status == nil || v.git.status.Operation != "" {
		return
	}
	tr := a.pollTrack(w)
	if !tr.baseOK && !v.remote {
		return
	}
	t := currentTheme(c)
	m := L()
	d, base := tr.base, w.BaseRef
	// 英文放不下时同步、合并按钮换到下一行、靠右
	ui.Row().Style(s.MinHeight(sz(30)), s.NoShrink(true), s.Padding(0, 6, 0, 16), s.Gap(6), s.Wrap(true), s.Justify(s.End), s.Align(s.Center), s.AlignContent(s.Center)).Children(func() {
		ui.Text(m.BranchRelativeTo(base)).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.NoShrink(true))
		switch {
		case !tr.baseOK:
			if tr.baseErr == "" {
				ui.Text(m.CommonLoading()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			}
		case d.Ahead == 0 && d.Behind == 0:
			ui.Text(m.CompareNoDifference()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		default:
			baseBadge(iconFetch, incomingColor(t), d.Behind, m.BranchBaseNew(base, d.Behind))
			baseBadge(iconPush, colors(t).sage, d.Ahead, m.BranchBaseAhead(d.Ahead, base))
		}
		if len(d.Conflicts) > 0 {
			tip := m.BranchConflictFilesTip(strings.Join(d.Conflicts, "\n"))
			ui.Text(m.BranchConflictCount(len(d.Conflicts))).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.NoShrink(true)).Tooltip(tip)
		}
		if tr.basePrediction == gitx.DivergenceUnavailable {
			ui.Text(m.BranchPredictionUnavailable(tr.baseReason)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
		} else if tr.basePrediction == gitx.DivergenceCompleted && len(d.Conflicts) == 0 {
			ui.Text(m.BranchPredictionClear()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
		}
		if tr.baseErr != "" {
			ui.Text(tr.baseErr).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
		}
		if v.remote {
			pressable(iconButtonSized(iconRefresh, m.BranchRefreshBase(), compactBox(), smallIcon())).Disabled(tr.poll.busy || !a.targetGitReady()).OnClick(func() {
				a.loadTargetBase(w, v, v.git)
				a.markDirty()
			})
		}
		ui.Spacer()
		// 两个按钮放在一起，换行时一起换
		ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true)).Children(func() {
			if a.pathsControls() && d.Behind > 0 {
				sync := pressable(smallButton(m.BranchSync())).Tooltip(m.BranchSyncTip(base))
				menuButton(sync, func(pm *popMenu) {
					if pm.Item(m.BranchMergeFrom(base)).Chosen() {
						a.syncBase(m, w, false)
						a.markDirty()
					}
					if pm.Item(m.BranchRebaseOntoBase(base)).Chosen() {
						a.syncBase(m, w, true)
						a.markDirty()
					}
				})
			}
			if a.pathsControls() && d.Ahead > 0 {
				merge := pressable(smallButton(m.GitMerge()).Tooltip(m.BranchMergeToTip(base)))
				merge.OnClick(func() {
					a.askMergeWorkspace(m, w.ID)
					a.markDirty()
				})
			}
		})
	})
}

// smallButton 是放在 30 高的行里的 textButton。
func smallButton(label string) ui.Element {
	return textButton(label).Style(s.Height(sz(24)), s.Padding(0, 8))
}

// baseBadge 是箭头加数字；数字为 0 不画。
func baseBadge(icon *ui.SVG, color s.Color, n int, tip string) {
	if n == 0 {
		return
	}
	ui.Row().Style(s.Gap(2), s.Align(s.Center), s.NoShrink(true)).Tooltip(tip).Label(tip).Children(func() {
		ui.Icon(icon).Style(s.FontSize(fsSmall), s.TextColor(color), s.NoShrink(true))
		ui.Text(fmt.Sprint(n)).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(color))
	})
}

// syncBase 在 worktree 里把基准分支合并进来或 rebase 上去。停在冲突上时改动页有操作横幅，
// 解决后继续，再合回项目目录就不会冲突了。
func (a *app) syncBase(m locales.Messages, w *workspace, rebase bool) {
	if !a.pathsControls() {
		return
	}
	if a.typedFetch() {
		a.syncTargetBase(m, w, rebase)
		return
	}
	base := w.BaseRef
	what, done := m.BranchMergeFrom(base), m.BranchMerged(base)
	run := gitx.MergeInto
	if rebase {
		what, done, run = m.BranchRebaseToOp(base), m.BranchRebased(base), gitx.Rebase
	}
	// 停在冲突上是这一步预期之内的结果：横幅会说明怎么继续，不再在错误条上报"失败"
	stopped := false
	fn := func(ctx context.Context, root string) error {
		err := run(ctx, root, base)
		if err != nil {
			if st, _ := gitx.ReadStatus(ctx, root); st != nil && st.Operation != "" {
				stopped = true
				return nil
			}
		}
		return err
	}
	a.guardAgent(m, w, what, func() {
		v := a.openFilesPanel(w, sideChanges)
		// 同步的是工作区自己的仓库（worktree 的目录就是它的根目录），不是里面嵌套的
		a.withRepos(v, func() {
			g := v.repoAt(v.root)
			if g == nil {
				// 找完仓库，工作区根目录却不是仓库（没找全、目录换了）：说一声，不默默什么都不做
				a.err = m.GitOperationFailed(what, errtext.Text(errRepoGone))
				return
			}
			a.useRepo(v, g)
			v.ch.tab = 0
			a.gitDoThen(m, g, what, fn, func() {
				if !stopped {
					a.notify(done, "", nil)
				}
			})
		})
	})
}

// askMergeWorkspace 把 worktree 的分支合进项目目录（workspace.merge，冲突时常驻进程会还原）。
// 先现算一次会不会冲突（轮询的结果可能是同步之前的），会就不去试，改问要不要先在工作区里同步；
// 常驻进程合并失败时再算一次，确实是冲突的同样引过去，别的原因（项目目录不在基准分支上等）照常报错。
func (a *app) askMergeWorkspace(m locales.Messages, wsID string) {
	q := a.request()
	if !a.pathsControls() {
		return
	}
	if a.typedFetch() {
		a.askTargetMerge(m, wsID, false)
		return
	}
	w := a.workspace(wsID)
	if w == nil || !hasBase(w) {
		return
	}
	ws := *w
	branch, base := ws.Branch, ws.BaseRef
	conflicts := func() []string {
		d, _ := gitx.BaseDivergence(context.Background(), ws.Path, base, nil)
		return d.Conflicts
	}
	// restored 是常驻进程试过合并、冲突后已经还原了项目目录
	toSync := func(restored bool, files []string) {
		body := m.BranchSyncFirstBody(base, branch, fileList(m, files, 3))
		if restored {
			body = m.BranchSyncFirstBodyRestored(base, branch, fileList(m, files, 3))
		}
		a.confirm(m.BranchMergeConflicts(), body, m.BranchMergeFrom(base), func() {
			q.update(func() {
				if w := a.workspace(wsID); w != nil {
					a.syncBase(m, w, false)
				}
			})
		})
	}
	go func() {
		if files := conflicts(); len(files) > 0 {
			q.update(func() { toSync(false, files) })
			return
		}
		q.update(func() {
			run := func(cleanup bool) func() {
				return func() {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
					defer cancel()
					params := map[string]any{"workspace": wsID}
					if cleanup {
						params["cleanup"] = true
					}
					var out workspaceMergeResult
					err := q.invoke(ctx, "workspace.merge", params, &out)
					var files, untracked []string
					if err != nil {
						files = conflicts()
					} else if !out.Cleaned {
						untracked = untrackedFiles(ctx, ws.Path)
					}
					q.update(func() {
						a.refsChanged(ws.ProjectID)
						switch {
						case err != nil && len(files) > 0:
							toSync(true, files)
						case err != nil:
							a.err = errtext.Text(err)
						case out.Cleaned:
							notice := m.BranchMergedAndCleaned(base)
							if out.Left != "" {
								notice = m.BranchMergedAndCleanedLeft(branch, out.Left)
							}
							a.notify(notice, "", nil)
						default:
							body := mergedBody(m, branch, untracked)
							if out.CleanupError != "" {
								body = m.BranchMergedCleanupSkipped(branch, errtext.Text(errors.New(out.CleanupError)))
							}
							a.confirm(m.BranchMergedTo(base), body, m.BranchDeleteWorkspace(), func() {
								q.call("workspace.rm", map[string]any{"workspace": wsID, "force": true, "deleteBranch": true}, nil, 30*time.Second)
								q.refresh()
							})
						}
					})
					q.refresh()
				}
			}
			a.confirmChoice(m.BranchMergeWorkspaceConfirm(branch, base), m.BranchMergeWorkspaceBody(base), m.GitMerge(), run(false), m.BranchMergeAndClean(), run(true))
		})
	}()
}

// untrackedFiles 是 worktree 里没提交的文件。合并要求已跟踪的文件干净，剩下的只会是未跟踪的；
// 照 WebStorm 删工作区用 worktree remove --force，它们会一起删掉，删之前列出来。
func untrackedFiles(ctx context.Context, dir string) []string {
	st, err := gitx.ReadStatus(ctx, dir)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range st.Entries {
		files = append(files, e.Path)
	}
	return files
}

// mergedBody 是合并成功后问要不要删工作区的说明。
func mergedBody(m locales.Messages, branch string, untracked []string) string {
	if len(untracked) > 0 {
		return m.BranchMergedBodyUntracked(branch, fileList(m, untracked, 3))
	}
	return m.BranchMergedBody(branch)
}

// fileList 列出前 n 个文件，多的写"等 N 个"。
func fileList(m locales.Messages, files []string, n int) string {
	if len(files) <= n {
		return strings.Join(files, m.BranchFileListSeparator())
	}
	return m.BranchFileListMore(strings.Join(files[:n], m.BranchFileListSeparator()), len(files))
}

// askMergeRepos 是多仓库 worktree 工作区的合并：各仓库的分支合回项目里各自的基准分支（workspace.merge），
// 常驻进程先查完所有仓库，有一个不能合就一个都不合；合完问要不要删工作区。
func (a *app) askMergeRepos(m locales.Messages, wsID string) {
	q := a.request()
	if !a.pathsControls() {
		return
	}
	if a.typedFetch() {
		a.askTargetMerge(m, wsID, true)
		return
	}
	w := a.workspace(wsID)
	if w == nil || len(w.Repos) == 0 {
		return
	}
	branch, n, projectID, path, repos := w.Branch, len(w.Repos), w.ProjectID, w.Path, w.Repos
	run := func(cleanup bool) func() {
		return func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			params := map[string]any{"workspace": wsID}
			if cleanup {
				params["cleanup"] = true
			}
			var out workspaceMergeResult
			err := q.invoke(ctx, "workspace.merge", params, &out)
			var untracked []string
			if err == nil && !out.Cleaned {
				untracked = reposUntracked(ctx, path, repos)
			}
			q.update(func() {
				a.refsChanged(projectID)
				if err != nil {
					a.err = errtext.Text(err)
					return
				}
				reposText := strings.Join(out.Repos, m.BranchFileListSeparator())
				if out.Cleaned {
					notice := m.BranchMergedReposAndCleaned(reposText)
					if out.Left != "" {
						notice = m.BranchMergedAndCleanedLeft(branch, out.Left)
					}
					a.notify(notice, "", nil)
					return
				}
				body := mergedBody(m, branch, untracked)
				if out.CleanupError != "" {
					body = m.BranchMergedCleanupSkipped(branch, errtext.Text(errors.New(out.CleanupError)))
				}
				a.confirm(m.BranchMergedRepos(reposText), body, m.BranchDeleteWorkspace(), func() {
					q.call("workspace.rm", map[string]any{"workspace": wsID, "force": true, "deleteBranch": true}, nil, 30*time.Second)
					q.refresh()
				})
			})
			q.refresh()
		}
	}
	a.confirmChoice(m.BranchMergeReposConfirm(branch, n), m.BranchMergeReposBody(), m.GitMerge(), run(false), m.BranchMergeAndClean(), run(true))
}

// reposUntracked 是多仓库工作区里各仓库没提交的文件（工作区里的路径），放在外层里的内层仓库不算：
// 删工作区强制删 worktree，它们会一起删掉，删之前列出来。
func reposUntracked(ctx context.Context, ws string, repos []wsRepo) []string {
	var out []string
	for _, r := range repos {
		for _, f := range untrackedFiles(ctx, filepath.Join(ws, filepath.FromSlash(r.Path))) {
			p := path.Join(r.Path, strings.TrimSuffix(f, "/"))
			if slices.ContainsFunc(repos, func(o wsRepo) bool { return o.Path == p }) {
				continue
			}
			out = append(out, p)
		}
	}
	return out
}
