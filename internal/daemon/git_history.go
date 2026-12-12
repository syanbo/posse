package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func redactHistoryMessage(message string, common *rpc.GitFetchResult) {
	// Git 的成功摘要和钩子可能回显说明；结果只保留摘要标识，不保留正文。
	pairs, longPrefixes := []string{}, []string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(message, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !seen[line] {
			seen[line] = true
			pairs = append(pairs, line, "[message omitted]")
			// 输出预算可能已截断长说明；只留下前缀也不能进入回执。
			if len(line) > 128 {
				longPrefixes = append(longPrefixes, line[:128])
			}
		}
	}
	replacer := strings.NewReplacer(pairs...)
	redact := func(text string) string {
		for _, prefix := range longPrefixes {
			if strings.Contains(text, prefix) {
				return "[message omitted]"
			}
		}
		text = replacer.Replace(text)
		clean := gitx.SanitizeFetchText(text)
		common.LogsTruncated = common.LogsTruncated || common.Started && clean != text
		return clean
	}
	for i := range common.Logs {
		common.Logs[i].Out = redact(common.Logs[i].Out)
		common.Logs[i].Err = redact(common.Logs[i].Err)
	}
	if common.Error != nil {
		common.Error.Message = redact(common.Error.Message)
	}
}

func (d *Daemon) gitHistory(ctx context.Context, raw json.RawMessage) (any, error) {
	conflictErr := rpc.Errorf(rpc.CodeConflict, "Git history inputs changed; refresh the log and changes")
	return handleGitWrite(d, ctx, raw, gitWriteConfig[rpc.GitHistoryParams, rpc.GitHistoryResult]{
		label:       "history",
		paramsLimit: rpc.GitHistoryParamsLimit,
		resultLimit: rpc.GitHistoryResultLimit,
		requireUTF8: true,
		valid:       rpc.ValidGitHistoryParams,
		target:      func(p rpc.GitHistoryParams) rpc.GitFetchParams { return p.GitFetchParams },
		afterFinish: func(p rpc.GitHistoryParams, common *rpc.GitFetchResult) { redactHistoryMessage(p.Message, common) },
		apply: func(p rpc.GitHistoryParams, c rpc.GitFetchResult, res *rpc.GitHistoryResult) {
			res.Target, res.Status, res.Started, res.Error, res.Logs, res.LogsTruncated = p.Metadata(), c.Status, c.Started, c.Error, c.Logs, c.LogsTruncated
		},
	}, func(ctx, readCtx context.Context, p rpc.GitHistoryParams, w *gitWriteState, res *rpc.GitHistoryResult) error {
		st, err := gitx.ReadStatusChecked(readCtx, p.Expected.Root)
		if err != nil {
			return err
		}
		if st.Commit != p.Head || st.Head != p.Current || st.Operation != "" {
			return conflictErr
		}
		if err := resolveCommitMatch(ctx, readCtx, p.Expected.Root, p.OID, p.OID, conflictErr); err != nil {
			return err
		}
		base, oldest, err := gitx.HistoryBase(readCtx, p.Expected.Root, p.OID, p.Action)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return rpc.Errorf(rpc.CodeConflict, "%s", err)
		}
		remotes, err := gitx.RemotesContainingChecked(readCtx, p.Expected.Root, oldest)
		if err != nil {
			return err
		}
		if !slices.Equal(remotes, p.Remotes) || len(remotes) > 0 && !p.Confirmed {
			return conflictErr
		}
		if err := gitx.CheckRepositoryIdentity(readCtx, p.Expected.Root, p.Expected); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		truncated, err := gitx.HistoryBounded(w.trace(ctx, "history"), p.Expected.Root, p.Action, p.OID, p.Head, p.Mode, base, p.Message, func() { w.out.Started = true })
		w.record(truncated)
		var left *gitx.AutostashLeft
		if errors.As(err, &left) {
			res.Autostash, err = left, nil
		}
		return err
	})
}

func (d *Daemon) gitRemotesContaining(ctx context.Context, raw json.RawMessage) (any, error) {
	return handleGitRepoRead(ctx, raw,
		func(p rpc.GitRemotesContainingParams) (string, rpc.GitRepositoryIdentity) { return p.Path, p.Expected },
		func(p rpc.GitRemotesContainingParams) error {
			return gitInvalid(rpc.ValidGitBranchOID(p.OID), gitx.ErrLogQuery)
		},
		nil,
		func(ctx context.Context, p rpc.GitRemotesContainingParams, id rpc.GitRepositoryIdentity) (rpc.GitRemotesContainingResult, error) {
			oid, err := gitx.ResolveBranchCommit(ctx, id.Root, p.OID)
			if err != nil || oid != p.OID {
				return rpc.GitRemotesContainingResult{}, gitx.ErrLogQuery
			}
			names, err := gitx.RemotesContainingChecked(ctx, id.Root, p.OID)
			return rpc.GitRemotesContainingResult{Identity: id, OID: p.OID, Remotes: names}, err
		},
	)
}
