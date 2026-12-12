package daemon

import (
	"context"
	"encoding/json"
	"slices"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitStash(ctx context.Context, raw json.RawMessage) (any, error) {
	conflictErr := rpc.Errorf(rpc.CodeConflict, "Git stash inputs changed; refresh the stashes and changes")
	return handleGitWrite(d, ctx, raw, gitWriteConfig[rpc.GitStashParams, rpc.GitStashResult]{
		label:       "stash",
		paramsLimit: rpc.GitStashParamsLimit,
		resultLimit: rpc.GitStashResultLimit,
		requireUTF8: true,
		valid:       rpc.ValidGitStashParams,
		target:      func(p rpc.GitStashParams) rpc.GitFetchParams { return p.GitFetchParams },
		apply: func(p rpc.GitStashParams, c rpc.GitFetchResult, res *rpc.GitStashResult) {
			res.Target, res.Status, res.Started, res.Error, res.Logs, res.LogsTruncated = p.Metadata(), c.Status, c.Started, c.Error, c.Logs, c.LogsTruncated
		},
	}, func(ctx, readCtx context.Context, p rpc.GitStashParams, w *gitWriteState, res *rpc.GitStashResult) error {
		// 储藏 reflog 属于 common-dir；一次持有仓库路径和项目共享键，不逐文件取锁。
		if p.Action != rpc.GitStashDrop {
			status, err := gitx.ReadStatusChecked(readCtx, p.Expected.Root)
			if err != nil {
				return err
			}
			if status.Commit != p.Head || status.IndexID != p.IndexID || p.Action == rpc.GitStashPush && !slices.Equal(status.Entries, p.Entries) {
				return conflictErr
			}
		}
		if err := gitx.CheckRepositoryIdentity(readCtx, p.Expected.Root, p.Expected); err != nil {
			return err
		}
		before, err := gitx.Stashes(readCtx, p.Expected.Root)
		if err != nil {
			return err
		}
		value := p.Message
		if p.Action != rpc.GitStashPush {
			ref, count := "", 0
			for _, s := range before {
				if s.Hash == p.OID {
					ref, count = s.Ref, count+1
				}
			}
			if count != 1 || !rpc.ValidGitStashRef(ref) {
				return conflictErr
			}
			resolved, err := gitx.StashRefOID(readCtx, p.Expected.Root, ref)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return conflictErr
			}
			if resolved != p.OID {
				return conflictErr
			}
			value = ref
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		w.out.Started = true
		truncated, err := gitx.StashBounded(w.trace(ctx, "stash"), p.Expected.Root, p.Action, value)
		w.record(truncated)
		if err != nil {
			return err
		}
		if p.Action == rpc.GitStashPush {
			after, err := gitx.Stashes(readCtx, p.Expected.Root)
			if err != nil {
				return err
			}
			counts := map[string]int{}
			for _, s := range before {
				counts[s.Hash]++
			}
			added := []string{}
			for _, s := range after {
				if counts[s.Hash] > 0 {
					counts[s.Hash]--
				} else {
					added = append(added, s.Hash)
				}
			}
			if len(added) == 1 && rpc.ValidGitBranchOID(added[0]) {
				res.OID = added[0]
			}
		}
		return nil
	})
}
