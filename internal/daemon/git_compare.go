package daemon

import (
	"context"
	"encoding/json"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitCompare(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitCompareParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitCompareParams) error {
			return gitInvalid(gitx.ValidCompareQuery(p.Current, p.Other, p.Limit), gitx.ErrCompareQuery)
		},
		nil,
		func(ctx context.Context, p rpc.GitCompareParams, id rpc.GitRepositoryIdentity) (rpc.GitCompareResult, error) {
			r, err := gitx.ReadCompareChecked(ctx, id.Root, p.Current, p.Other, p.Limit)
			return rpc.GitCompareResult{Identity: id, Current: p.Current, Other: p.Other, CompareRead: r}, err
		},
	)
}
