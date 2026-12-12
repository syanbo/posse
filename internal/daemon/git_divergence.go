package daemon

import (
	"context"
	"encoding/json"
	"time"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitDivergence(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitDivergenceParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitDivergenceParams) error {
			return gitInvalid(gitx.ValidDivergenceQuery(p.BaseRef, p.PreviousBaseline), gitx.ErrDivergenceQuery)
		},
		func(ctx context.Context) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			return gitx.WithReadLimit(ctx, rpc.GitDivergenceReadLimit), cancel
		},
		func(ctx context.Context, p rpc.GitDivergenceParams, id rpc.GitRepositoryIdentity) (rpc.GitDivergenceResult, error) {
			r, err := gitx.ReadDivergenceChecked(ctx, id, p.BaseRef, p.PreviousBaseline)
			if err != nil {
				return rpc.GitDivergenceResult{}, err
			}
			out := rpc.GitDivergenceResult{Identity: id, BaseRef: p.BaseRef, DivergenceRead: r}
			// 读取份额比回复上限大，冲突列表放不进回复时按超出预测范围处理。
			if encoded, err := json.Marshal(out); err == nil && len(encoded) > rpc.GitReadLimit {
				out.Prediction, out.Reason, out.Conflicts = gitx.DivergenceUnavailable, gitx.DivergenceLimit, []string{}
			}
			return out, nil
		},
	)
}
