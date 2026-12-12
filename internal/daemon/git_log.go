package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitLog(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitLogParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitLogParams) error {
			return gitInvalid(gitx.ValidLogQuery(p.Filter, p.Skip, p.Limit, p.Baseline), gitx.ErrLogQuery)
		},
		nil,
		func(ctx context.Context, p rpc.GitLogParams, id rpc.GitRepositoryIdentity) (rpc.GitLogResult, error) {
			page, err := gitx.ReadLogChecked(ctx, id.Root, p.Filter, p.Skip, p.Limit, p.Baseline)
			return rpc.GitLogResult{Identity: id, Commits: page.Commits, Baseline: page.Baseline, HasMore: page.HasMore, NextSkip: page.NextSkip}, err
		},
	)
}

func (d *Daemon) gitCommitFiles(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitCommitFilesParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitCommitFilesParams) error { return gitInvalid(gitx.ValidBlobOID(p.Hash), gitx.ErrLogQuery) },
		nil,
		func(ctx context.Context, p rpc.GitCommitFilesParams, id rpc.GitRepositoryIdentity) (rpc.GitCommitFilesResult, error) {
			detail, err := gitx.ReadCommitDetailsChecked(ctx, id.Root, p.Hash)
			message := ""
			if err == nil && p.FullMessage {
				message, err = gitx.FullMessageChecked(ctx, id.Root, p.Hash)
				if err == nil && (len(message) > rpc.GitCommitMessageLimit || !utf8.ValidString(message) || strings.ContainsRune(message, 0)) {
					err = gitx.ErrLogOutput
				}
			}
			return rpc.GitCommitFilesResult{FullMessage: message, Identity: id, Commit: detail.Commit, Files: detail.Files, DiffBase: detail.DiffBase, Shallow: detail.Shallow}, err
		},
	)
}
