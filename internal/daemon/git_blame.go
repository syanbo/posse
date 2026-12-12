package daemon

import (
	"context"
	"encoding/json"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitBlame(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitBlameParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitBlameParams) error { return gitInvalid(gitx.ValidBlameFile(p.File), gitx.ErrBlameQuery) },
		nil,
		func(ctx context.Context, p rpc.GitBlameParams, id rpc.GitRepositoryIdentity) (rpc.GitBlameResult, error) {
			r, err := gitx.ReadBlameChecked(ctx, id, p.File)
			return rpc.GitBlameResult{Identity: id, File: p.File, Head: r.Head, Version: r.Version, Lines: r.Lines}, err
		},
	)
}
