package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

var (
	gitReadConflictErrs = []error{
		gitx.ErrRepositoryChanged, gitx.ErrFileUnmerged, gitx.ErrLogChanged,
		gitx.ErrBlameChanged, gitx.ErrCompareChanged, gitx.ErrWorktreeChanged,
		gitx.ErrPushChanged, gitx.ErrDivergenceChanged,
	}
	gitReadBadRequestErrs = []error{
		gitx.ErrReadLimit, gitx.ErrFileQuery, gitx.ErrFileNotBlob,
		gitx.ErrLogQuery, gitx.ErrBlameQuery, gitx.ErrBlameNotText,
		gitx.ErrBlameNoHead, gitx.ErrCompareQuery, gitx.ErrWorktreeQuery,
		gitx.ErrWorktreeLimit, gitx.ErrWorktreeUnsupported, gitx.ErrPushQuery,
		gitx.ErrPushConfig, gitx.ErrDivergenceQuery,
	}
)

func gitReadParams(ctx context.Context, raw json.RawMessage, out any) error {
	request, ok := ctx.Value(desktopCallContext{}).(desktopRequestContext)
	if !ok || !request.readOnly {
		return rpc.Errorf(rpc.CodeReadOnly, "desktop identity required for Git queries")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(raw) > 16<<10 {
		return rpc.Errorf(rpc.CodeBadRequest, "invalid Git query parameters")
	}
	if err := decodeStrictInto(raw, out); err != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "invalid Git query parameters")
	}
	return nil
}

func gitReadError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if slices.ContainsFunc(gitReadConflictErrs, func(target error) bool { return errors.Is(err, target) }) {
		return rpc.Errorf(rpc.CodeConflict, "%s", err.Error())
	}
	if slices.ContainsFunc(gitReadBadRequestErrs, func(target error) bool { return errors.Is(err, target) }) {
		return rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
	}
	return fileRPCError(err)
}

func gitReadResult(ctx context.Context, out any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if len(encoded) > rpc.GitReadLimit {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "Git query exceeds the response limit")
	}
	return out, nil
}

func (d *Daemon) gitDiscover(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRead(ctx, raw, func(p rpc.GitDiscoverParams) error { return filePath(p.Path) }, func(ctx context.Context, p rpc.GitDiscoverParams) (rpc.GitDiscoverResult, error) {
		found, identities, err := gitx.DiscoverChecked(ctx, p.Path, !p.SingleRepo)
		if err != nil {
			return rpc.GitDiscoverResult{}, err
		}
		out := rpc.GitDiscoverResult{RealPath: found.RealPath, Repos: []rpc.GitRepository{}, Partial: found.Partial}
		for _, repo := range found.Repos {
			out.Repos = append(out.Repos, rpc.GitRepository{Root: repo.Root, Real: repo.Real, Aliases: repo.Aliases, Identity: identities[repo.Real]})
		}
		return out, nil
	})
}

func (d *Daemon) gitStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRead(ctx, raw, func(p rpc.GitStatusParams) error { return filePath(p.Path) }, func(ctx context.Context, p rpc.GitStatusParams) (rpc.GitStatusResult, error) {
		id, err := gitx.RepositoryIdentityChecked(ctx, p.Path)
		if err != nil {
			return rpc.GitStatusResult{}, err
		}
		out := rpc.GitStatusResult{Identity: id}
		if out.Status, err = gitx.ReadStatusChecked(ctx, id.Root); err != nil {
			return rpc.GitStatusResult{}, err
		}
		if p.LastMessage && out.Status.Commit != "" {
			if out.LastMessage, err = gitx.LastMessageChecked(ctx, id.Root); err != nil {
				return rpc.GitStatusResult{}, err
			}
			head, err := gitx.ResolveBranchCommit(ctx, id.Root, "HEAD")
			if err != nil {
				return rpc.GitStatusResult{}, err
			}
			if head != out.Status.Commit {
				return rpc.GitStatusResult{}, gitx.ErrLogChanged
			}
		}
		if p.Full {
			if out.Status.Commit == "" {
				// porcelain 明确报告 unborn 才能按空树统计，其他 HEAD 错误不能降级。
				out.Head, err = gitx.NumStat(ctx, id.Root, true)
			} else {
				out.Head, err = gitx.NumStatHEADChecked(ctx, id.Root)
			}
			if err != nil {
				return rpc.GitStatusResult{}, err
			}
			if out.Stashes, err = gitx.Stashes(ctx, id.Root); err != nil {
				return rpc.GitStatusResult{}, err
			}
		}
		if err := gitx.CheckRepositoryIdentity(ctx, p.Path, id); err != nil {
			return rpc.GitStatusResult{}, err
		}
		return out, nil
	})
}

func (d *Daemon) gitBranches(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRead(ctx, raw, func(p rpc.GitBranchesParams) error { return filePath(p.Path) }, func(ctx context.Context, p rpc.GitBranchesParams) (rpc.GitBranchesResult, error) {
		id, err := gitx.RepositoryIdentityChecked(ctx, p.Path)
		if err != nil {
			return rpc.GitBranchesResult{}, err
		}
		out := rpc.GitBranchesResult{Identity: id}
		if out.Branches, err = gitx.Branches(ctx, id.Root); err != nil {
			return rpc.GitBranchesResult{}, err
		}
		if out.Tags, err = gitx.Tags(ctx, id.Root); err != nil {
			return rpc.GitBranchesResult{}, err
		}
		hasHead, err := gitx.HeadExistsChecked(ctx, id.Root)
		if err != nil {
			return rpc.GitBranchesResult{}, err
		}
		if hasHead {
			if out.Recent, err = gitx.RecentBranchesChecked(ctx, id.Root, 6); err != nil {
				return rpc.GitBranchesResult{}, err
			}
		}
		if out.Branches == nil {
			out.Branches = []gitx.Branch{}
		}
		if out.Tags == nil {
			out.Tags = []string{}
		}
		if out.Recent == nil {
			out.Recent = []string{}
		}
		if err := gitx.CheckRepositoryIdentity(ctx, p.Path, id); err != nil {
			return rpc.GitBranchesResult{}, err
		}
		return out, nil
	})
}
