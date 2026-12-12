package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"

	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *Daemon) gitPaths(ctx context.Context, raw json.RawMessage) (any, error) {
	conflictErr := rpc.Errorf(rpc.CodeConflict, "Git path inputs changed; refresh the changes")
	return handleGitWrite(d, ctx, raw, gitWriteConfig[rpc.GitPathsParams, rpc.GitPathsResult]{
		label:       "paths",
		paramsLimit: rpc.GitPathsParamsLimit,
		resultLimit: rpc.GitPathsResultLimit,
		valid:       rpc.ValidGitPathsParams,
		target:      func(p rpc.GitPathsParams) rpc.GitFetchParams { return p.GitFetchParams },
		lockPaths: func(p rpc.GitPathsParams) []string {
			var relative []string
			for _, item := range p.Items() {
				relative = append(relative, item.Entry.Path)
				if item.Entry.Orig != "" {
					relative = append(relative, item.Entry.Orig)
				}
			}
			return relative
		},
		mapErr: func(err error) error {
			if errors.Is(err, files.ErrSaveConflict) || errors.Is(err, files.ErrChanged) {
				return rpc.Errorf(rpc.CodeConflict, "%s", files.ErrSaveConflict)
			}
			return err
		},
		apply: func(p rpc.GitPathsParams, c rpc.GitFetchResult, res *rpc.GitPathsResult) {
			res.Target, res.Status, res.Started, res.Error, res.Logs, res.LogsTruncated = p.Metadata(), c.Status, c.Started, c.Error, c.Logs, c.LogsTruncated
		},
	}, func(ctx, readCtx context.Context, p rpc.GitPathsParams, w *gitWriteState, res *rpc.GitPathsResult) error {
		status, err := gitx.ReadStatus(readCtx, p.Expected.Root)
		if err != nil {
			return err
		}
		if status.Commit != p.Head {
			return conflictErr
		}
		for _, item := range p.Items() {
			e := item.Entry
			idx := slices.IndexFunc(status.Entries, func(now gitx.Entry) bool { return now.Path == e.Path })
			if idx < 0 {
				return conflictErr
			}
			now := status.Entries[idx]
			if rpc.GitPathCategory(now) != rpc.GitPathCategory(e) || now.Orig != e.Orig || now.Submodule != e.Submodule || p.Action == rpc.GitPathsUnstage && now.X == '.' {
				return conflictErr
			}
			if err := verifyGitPathVersions(ctx, p.Expected.Root, item, files.ErrSaveConflict); err != nil {
				return err
			}
		}
		if err := gitx.CheckRepositoryIdentity(readCtx, p.Expected.Root, p.Expected); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p.Action == rpc.GitPathsWrite {
			item := p.Paths[0]
			w.out.Started = true
			version, err := files.WriteFileChecked(ctx, filepath.Join(p.Expected.Root, filepath.FromSlash(item.Entry.Path)), *item.Version, func(dst io.Writer) error { _, err := dst.Write(p.Data); return err })
			if err == nil {
				res.Version = &version
			}
			return err
		}
		commands := rpc.GitPathsCommands(p)
		traceCtx := w.trace(ctx, "paths")
		for i, args := range commands {
			if err := ctx.Err(); err != nil {
				return err
			}
			w.out.Started = true
			truncated, err := gitx.PathsBounded(traceCtx, p.Expected.Root, args)
			w.record(truncated)
			if err != nil {
				return err
			}
			if p.Action == rpc.GitPathsRollback && i >= len(commands)-len(p.Remove) {
				item := p.Remove[i-(len(commands)-len(p.Remove))]
				path := filepath.Join(p.Expected.Root, filepath.FromSlash(item.Entry.Path))
				// Git 成功后才删文件；不递归删除，命令期间外部程序新写的内容也不能删。
				current, err := files.ReadVersion(ctx, path)
				if err != nil {
					return err
				}
				if !current.Same(*item.Version) {
					return files.ErrSaveConflict
				}
				if !current.Stamp.Missing {
					if err := os.Remove(path); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}
