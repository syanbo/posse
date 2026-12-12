package daemon

import (
	"context"
	"encoding/json"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitPushPreview(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitPushPreviewParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitPushPreviewParams) error {
			return gitInvalid(gitx.ValidPushPreviewQuery(p.Branch, p.Limit), gitx.ErrPushQuery)
		},
		func(ctx context.Context) (context.Context, context.CancelFunc) {
			return gitx.WithPushPreviewRead(gitx.WithReadLimit(ctx, rpc.GitReadLimit)), nil
		},
		func(ctx context.Context, p rpc.GitPushPreviewParams, id rpc.GitRepositoryIdentity) (rpc.GitPushPreviewResult, error) {
			r, err := gitx.ReadPushPreviewChecked(ctx, id.Root, p.Branch, p.Limit)
			return rpc.GitPushPreviewResult{Identity: id, PushPreviewRead: r}, err
		},
	)
}
