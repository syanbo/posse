package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitWrite(d, ctx, raw, gitWriteConfig[rpc.GitUpdateParams, rpc.GitUpdateResult]{
		label:       "update",
		paramsLimit: rpc.GitUpdateParamsLimit,
		resultLimit: rpc.GitUpdateResultLimit,
		valid:       rpc.ValidGitUpdateParams,
		target:      func(p rpc.GitUpdateParams) rpc.GitFetchParams { return p.GitFetchParams },
		apply: func(p rpc.GitUpdateParams, c rpc.GitFetchResult, res *rpc.GitUpdateResult) {
			res.Target, res.Status, res.Started, res.Error, res.Logs, res.LogsTruncated = p, c.Status, c.Started, c.Error, c.Logs, c.LogsTruncated
		},
	}, func(ctx, readCtx context.Context, p rpc.GitUpdateParams, w *gitWriteState, res *rpc.GitUpdateResult) error {
		branches, err := gitx.Branches(readCtx, p.Expected.Root)
		if err == nil {
			err = gitx.CheckRepositoryIdentity(readCtx, p.Expected.Root, p.Expected)
		}
		if err != nil {
			return err
		}
		i := slices.IndexFunc(branches, func(b gitx.Branch) bool { return !b.Remote && b.Name == p.Branch })
		if i < 0 || branches[i].OID != p.BranchOID || branches[i].Upstream != p.Upstream || branches[i].Current != p.Current || !p.Current && branches[i].Worktree != "" {
			return rpc.Errorf(rpc.CodeConflict, "%s", gitx.ErrUpdateChanged)
		}
		if p.Upstream == "" {
			return gitx.ErrNoUpstream
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		w.out.Started = true
		truncated, err := gitx.UpdateBounded(w.trace(ctx, "update"), p.Expected.Root, branches[i])
		w.record(truncated)
		var left *gitx.AutostashLeft
		if errors.As(err, &left) {
			res.Autostash, err = left, nil
		}
		if err == nil {
			res.Incoming = gitx.Incoming(readCtx, p.Expected.Root, p.BranchOID, "refs/remotes/"+p.Upstream)
		}
		return err
	})
}
