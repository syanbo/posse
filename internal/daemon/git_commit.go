package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitCommit(ctx context.Context, raw json.RawMessage) (any, error) {
	conflictErr := rpc.Errorf(rpc.CodeConflict, "Git commit inputs changed; refresh the changes")
	return handleGitWrite(d, ctx, raw, gitWriteConfig[rpc.GitCommitParams, rpc.GitCommitResult]{
		label:       "commit",
		paramsLimit: rpc.GitCommitParamsLimit,
		resultLimit: rpc.GitCommitResultLimit,
		valid:       rpc.ValidGitCommitParams,
		target:      func(p rpc.GitCommitParams) rpc.GitFetchParams { return p.GitFetchParams },
		// 仓库、common-dir、项目和所有文件一次取齐，文件保存不能插进版本核验与 Git 读取之间。
		lockPaths: func(p rpc.GitCommitParams) []string { return p.WorktreePaths() },
		apply: func(p rpc.GitCommitParams, c rpc.GitFetchResult, res *rpc.GitCommitResult) {
			res.Target, res.Status, res.Started, res.Error, res.Logs, res.LogsTruncated = p.Metadata(), c.Status, c.Started, c.Error, c.Logs, c.LogsTruncated
		},
	}, func(ctx, readCtx context.Context, p rpc.GitCommitParams, w *gitWriteState, _ *rpc.GitCommitResult) error {
		status, err := gitx.ReadStatusChecked(readCtx, p.Expected.Root)
		if err != nil {
			return err
		}
		if status.Commit != p.Head || status.IndexID != p.IndexID {
			return conflictErr
		}
		whole := slices.Contains([]string{"merge", "cherry-pick", "revert"}, status.Operation)
		if p.Action == rpc.GitCommitWhole && !whole || p.Action == rpc.GitCommitPaths && whole {
			return conflictErr
		}
		if p.Action == rpc.GitCommitChange && status.Operation != "" {
			return errors.New("cannot commit a change while a Git operation is in progress")
		}
		for _, item := range p.Paths {
			e := item.Entry
			i := slices.IndexFunc(status.Entries, func(now gitx.Entry) bool { return now.Path == e.Path })
			if i < 0 || rpc.GitPathCategory(status.Entries[i]) != rpc.GitPathCategory(e) || status.Entries[i].Orig != e.Orig || status.Entries[i].Submodule != e.Submodule {
				return conflictErr
			}
			if err := verifyGitPathVersions(ctx, p.Expected.Root, item, conflictErr); err != nil {
				return err
			}
		}
		if err := gitx.CheckRepositoryIdentity(readCtx, p.Expected.Root, p.Expected); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		traceCtx := w.trace(ctx, "commit")
		if p.Action == rpc.GitCommitChange {
			truncated, err := gitx.CommitChangeBounded(traceCtx, p.Expected.Root, p.Path, p.Data, p.Message, func() { w.out.Started = true })
			w.record(truncated)
			return err
		}
		for _, args := range rpc.GitCommitCommands(p) {
			if err := ctx.Err(); err != nil {
				return err
			}
			w.out.Started = true
			truncated, err := gitx.CommitBounded(traceCtx, p.Expected.Root, args, p.Message)
			w.record(truncated)
			if err != nil {
				return err
			}
		}
		return nil
	})
}
