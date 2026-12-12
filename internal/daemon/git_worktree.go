package daemon

import (
	"context"
	"encoding/json"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitWorktreeCompare(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitWorktreeCompareParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitWorktreeCompareParams) error {
			return gitInvalid(gitx.ValidWorktreeQuery(p.Revision, p.Baseline), gitx.ErrWorktreeQuery)
		},
		nil,
		func(ctx context.Context, p rpc.GitWorktreeCompareParams, id rpc.GitRepositoryIdentity) (rpc.GitWorktreeCompareResult, error) {
			r, err := gitx.ReadWorktreeComparison(ctx, id, p.Revision, p.Baseline)
			return rpc.GitWorktreeCompareResult{Identity: id, Revision: p.Revision, WorktreeComparison: r}, err
		},
	)
}
