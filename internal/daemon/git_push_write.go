package daemon

import (
	"context"
	"encoding/json"
	"errors"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitPush(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitWrite(d, ctx, raw, gitWriteConfig[rpc.GitPushParams, rpc.GitPushResult]{
		label:       "push",
		paramsLimit: rpc.GitPushParamsLimit,
		resultLimit: rpc.GitPushResultLimit,
		valid:       rpc.ValidGitPushParams,
		target:      func(p rpc.GitPushParams) rpc.GitFetchParams { return p.GitFetchParams },
		beforeFinish: func(w *gitWriteState, res *rpc.GitPushResult, err error) {
			res.Rejected = w.out.Started && gitx.Rejected(err) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
		},
		apply: func(p rpc.GitPushParams, c rpc.GitFetchResult, res *rpc.GitPushResult) {
			res.Target, res.Status, res.Started, res.Error, res.Logs, res.LogsTruncated = p, c.Status, c.Started, c.Error, c.Logs, c.LogsTruncated
		},
	}, func(ctx, readCtx context.Context, p rpc.GitPushParams, w *gitWriteState, _ *rpc.GitPushResult) error {
		readCtx = gitx.WithPushPreviewRead(readCtx)
		preview, err := gitx.ReadPushPreviewChecked(readCtx, p.Expected.Root, p.Branch, gitx.PushPreviewReadLimit)
		if err == nil {
			err = gitx.CheckRepositoryIdentity(readCtx, p.Expected.Root, p.Expected)
		}
		if err != nil {
			// 预览已无法重建也不能沿用旧计划；取消和预算错误保留各自含义。
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, gitx.ErrReadLimit) {
				err = rpc.Errorf(rpc.CodeConflict, "%s", gitx.ErrPushChanged)
			}
			return err
		}
		if !p.Matches(preview) {
			return rpc.Errorf(rpc.CodeConflict, "%s", gitx.ErrPushChanged)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		w.out.Started = true
		truncated, err := gitx.PushBounded(w.trace(ctx, "push"), p.Expected.Root, preview.Plan, p.Force, p.Tags)
		w.record(truncated)
		return err
	})
}
