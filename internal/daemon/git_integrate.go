package daemon

import (
	"context"
	"encoding/json"
	"slices"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitIntegrate(ctx context.Context, raw json.RawMessage) (any, error) {
	conflictErr := rpc.Errorf(rpc.CodeConflict, "Git integration inputs changed; refresh the branches and changes")
	return handleGitWrite(d, ctx, raw, gitWriteConfig[rpc.GitIntegrateParams, rpc.GitIntegrateResult]{
		label:       "integration",
		paramsLimit: rpc.GitIntegrateParamsLimit,
		resultLimit: rpc.GitIntegrateResultLimit,
		requireUTF8: true,
		valid:       rpc.ValidGitIntegrateParams,
		target:      func(p rpc.GitIntegrateParams) rpc.GitFetchParams { return p.GitFetchParams },
		apply: func(p rpc.GitIntegrateParams, c rpc.GitFetchResult, res *rpc.GitIntegrateResult) {
			res.Target, res.Status, res.Started, res.Error, res.Logs, res.LogsTruncated = p, c.Status, c.Started, c.Error, c.Logs, c.LogsTruncated
		},
	}, func(ctx, readCtx context.Context, p rpc.GitIntegrateParams, w *gitWriteState, _ *rpc.GitIntegrateResult) error {
		// 所有动作一次取齐仓库路径、common-dir 和项目共享键，锁内再核对工作区登记和身份。
		st, err := gitx.ReadStatusChecked(readCtx, p.Expected.Root)
		if err != nil {
			return err
		}
		if st.Commit != p.Head || st.Head != p.Current {
			return conflictErr
		}
		message := ""
		switch p.Action {
		case rpc.GitIntegrateMerge, rpc.GitIntegrateRebase, rpc.GitIntegrateCheckoutRebase:
			if st.Operation != "" || !p.Remote && p.Branch == p.Current {
				return conflictErr
			}
			ref := "refs/heads/" + p.Branch
			if p.Remote {
				ref = "refs/remotes/" + p.Branch
			}
			if err := resolveCommitMatch(ctx, readCtx, p.Expected.Root, ref, p.BranchOID, conflictErr); err != nil {
				return err
			}
			// 裸名字若被同名标签遮住，就不能执行已经核对过另一引用的命令。
			if err := resolveCommitMatch(ctx, readCtx, p.Expected.Root, p.Branch, p.BranchOID, conflictErr); err != nil {
				return err
			}
			if p.Action == rpc.GitIntegrateCheckoutRebase {
				if p.Current != "" {
					if err := resolveCommitMatch(ctx, readCtx, p.Expected.Root, p.Current, p.Head, conflictErr); err != nil {
						return err
					}
				}
				occupied, err := gitx.BranchOccupied(readCtx, p.Expected.Root, p.Branch, p.Expected.Root)
				if err != nil {
					return err
				}
				if occupied {
					return conflictErr
				}
			}
		case rpc.GitIntegrateCherryPick, rpc.GitIntegrateRevert:
			if st.Operation != "" {
				return conflictErr
			}
			for _, original := range p.OIDs {
				if err := resolveCommitMatch(ctx, readCtx, p.Expected.Root, original, original, conflictErr); err != nil {
					return err
				}
			}
		case rpc.GitIntegrateContinue, rpc.GitIntegrateSkip, rpc.GitIntegrateAbort:
			if st.Operation != p.Operation {
				return conflictErr
			}
			if p.Action == rpc.GitIntegrateSkip && p.Operation != "rebase" && p.Operation != "cherry-pick" {
				return conflictErr
			}
			if p.Action == rpc.GitIntegrateContinue {
				if st.IndexID != p.IndexID || slices.ContainsFunc(st.Entries, func(e gitx.Entry) bool { return e.Conflict }) {
					return conflictErr
				}
				if p.Operation == "merge" {
					message, err = gitx.MergeMessage(p.Expected.GitDir, rpc.GitCommitMessageLimit)
					if err != nil {
						return conflictErr
					}
				}
			}
		}
		if err := gitx.CheckRepositoryIdentity(readCtx, p.Expected.Root, p.Expected); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		w.out.Started = true
		truncated, err := gitx.IntegrateBounded(w.trace(ctx, "integrate"), p.Expected.Root, rpc.GitIntegrateArgs(p), message, p.Action == rpc.GitIntegrateContinue || p.Action == rpc.GitIntegrateSkip)
		w.record(truncated)
		return err
	})
}
