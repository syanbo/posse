package daemon

import (
	"context"
	"encoding/json"

	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func gitFileIdentity(ctx context.Context, path string, expected rpc.GitRepositoryIdentity) (rpc.GitRepositoryIdentity, error) {
	if err := filePath(path); err != nil {
		return rpc.GitRepositoryIdentity{}, err
	}
	if expected.Root == "" || expected.RootInode == 0 || expected.GitInode == 0 || expected.CommonInode == 0 {
		return rpc.GitRepositoryIdentity{}, rpc.Errorf(rpc.CodeBadRequest, "invalid Git repository identity")
	}
	id, err := gitx.RepositoryIdentityChecked(ctx, path)
	if err != nil {
		return id, gitReadError(ctx, err)
	}
	if id != expected {
		return id, gitReadError(ctx, gitx.ErrRepositoryChanged)
	}
	return id, nil
}

func (d *Daemon) gitFile(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitFileParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitFileParams) error {
			return gitInvalid(gitx.ValidFileQuery(p.Source, p.Revision, p.File), rpc.Errorf(rpc.CodeBadRequest, "invalid Git file query"))
		},
		nil,
		func(ctx context.Context, p rpc.GitFileParams, id rpc.GitRepositoryIdentity) (rpc.GitFileResult, error) {
			v, err := gitx.ResolveFile(ctx, id.Root, p.Source, p.Revision, p.File)
			return rpc.GitFileResult{Identity: id, File: v}, err
		},
	)
}

func (d *Daemon) gitBlobRange(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitBlobRangeParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitBlobRangeParams) error {
			return gitInvalid(gitx.ValidBlobOID(p.OID) && p.Offset >= 0 && p.Limit >= 1 && p.Limit <= files.RangeLimit, rpc.Errorf(rpc.CodeBadRequest, "invalid Git file query"))
		},
		nil,
		func(ctx context.Context, p rpc.GitBlobRangeParams, id rpc.GitRepositoryIdentity) (rpc.GitBlobRangeResult, error) {
			size, err := gitx.BlobSize(ctx, id.Root, p.OID)
			if err != nil {
				return rpc.GitBlobRangeResult{}, err
			}
			data, err := gitx.ReadBlobRange(ctx, id.Root, p.OID, size, p.Offset, p.Limit)
			return rpc.GitBlobRangeResult{Identity: id, OID: p.OID, Size: size, Offset: p.Offset, Data: data, EOF: p.Offset+int64(len(data)) == size}, err
		},
	)
}
