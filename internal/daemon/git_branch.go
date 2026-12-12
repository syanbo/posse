package daemon

import (
	"context"
	"encoding/json"
	"slices"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitBranch(ctx context.Context, raw json.RawMessage) (any, error) {
	conflictErr := rpc.Errorf(rpc.CodeConflict, "%s", gitx.ErrBranchChanged)
	return handleGitWrite(d, ctx, raw, gitWriteConfig[rpc.GitBranchParams, rpc.GitBranchResult]{
		label:           "branch",
		paramsLimit:     rpc.GitBranchParamsLimit,
		resultLimit:     rpc.GitBranchResultLimit,
		valid:           rpc.ValidGitBranchParams,
		invalidConflict: conflictErr,
		target:          func(p rpc.GitBranchParams) rpc.GitFetchParams { return p.GitFetchParams },
		apply: func(p rpc.GitBranchParams, c rpc.GitFetchResult, res *rpc.GitBranchResult) {
			res.Target, res.Status, res.Started, res.Error, res.Logs, res.LogsTruncated = p, c.Status, c.Started, c.Error, c.Logs, c.LogsTruncated
		},
	}, func(ctx, readCtx context.Context, p rpc.GitBranchParams, w *gitWriteState, res *rpc.GitBranchResult) error {
		branches, err := gitx.Branches(readCtx, p.Expected.Root)
		if err != nil {
			return err
		}
		find := func(name string, remote bool) (gitx.Branch, bool) {
			i := slices.IndexFunc(branches, func(b gitx.Branch) bool { return b.Name == name && b.Remote == remote })
			if i < 0 {
				return gitx.Branch{}, false
			}
			return branches[i], true
		}
		oid, noop := "", false
		switch p.Action {
		case rpc.GitBranchCheckout, rpc.GitBranchDelete:
			b, exists := find(p.Branch, p.Remote)
			if !exists || b.OID != p.BranchOID {
				return conflictErr
			}
			oid = b.OID
			if p.Action == rpc.GitBranchCheckout {
				if p.Remote {
					local, exists := find(gitx.LocalOf(p.Branch), false)
					if exists != (p.LocalOID != "") || exists && local.OID != p.LocalOID {
						return conflictErr
					}
					if exists {
						b, oid = local, local.OID
					}
				}
				if !b.Remote {
					occupied, err := gitx.BranchOccupied(readCtx, p.Expected.Root, b.Name, p.Expected.Root)
					if err != nil {
						return err
					}
					if occupied || !b.Current && b.Worktree != "" {
						return conflictErr
					}
					noop = b.Current
				}
			} else if !p.Remote {
				occupied, err := gitx.BranchOccupied(readCtx, p.Expected.Root, b.Name, "")
				if err != nil {
					return err
				}
				if b.Current || b.Worktree != "" || occupied {
					return conflictErr
				}
			}
		case rpc.GitBranchCreate:
			if _, exists := find(p.Branch, false); exists {
				return conflictErr
			}
			oid, err = gitx.ResolveBranchCommit(readCtx, p.Expected.Root, p.FromOID)
			if err != nil || oid != p.FromOID {
				return conflictErr
			}
		case rpc.GitBranchRename:
			b, exists := find(p.Branch, false)
			if !exists || b.OID != p.BranchOID {
				return conflictErr
			}
			if _, exists := find(p.NewBranch, false); exists {
				return conflictErr
			}
			occupied, err := gitx.BranchOccupied(readCtx, p.Expected.Root, b.Name, p.Expected.Root)
			if err != nil {
				return err
			}
			if occupied || !b.Current && b.Worktree != "" {
				return conflictErr
			}
			oid = b.OID
		case rpc.GitBranchRevision:
			oid, err = gitx.ResolveBranchCommit(readCtx, p.Expected.Root, p.Revision)
			if err != nil || p.RevisionOID != "" && oid != p.RevisionOID {
				return conflictErr
			}
		}
		if err := gitx.CheckRepositoryIdentity(readCtx, p.Expected.Root, p.Expected); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if noop {
			res.OID = oid
			return nil
		}
		w.out.Started = true
		truncated, err := gitx.BranchBounded(w.trace(ctx, "branch"), p.Expected.Root, rpc.GitBranchArgs(p, oid))
		w.record(truncated)
		if p.Action == rpc.GitBranchDelete && !p.Remote && !p.Force && gitx.NotMerged(err) {
			current, readErr := gitx.ResolveBranchCommit(readCtx, p.Expected.Root, "refs/heads/"+p.Branch)
			if readErr == nil && current == p.BranchOID {
				// -d 没有改变引用：保留命令记录，但界面继续走原来的未合并确认。
				res.Unmerged, w.out.Started = true, false
				return nil
			}
		}
		if err == nil {
			res.OID = oid
		}
		return err
	})
}
