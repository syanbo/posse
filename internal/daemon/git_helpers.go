package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"unicode/utf8"

	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func decodeStrictInto(raw json.RawMessage, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func decodeStrictJSON[P any](raw json.RawMessage) (P, bool) {
	var p P
	return p, decodeStrictInto(raw, &p) == nil
}

func gitInvalid(ok bool, err error) error {
	if !ok {
		return err
	}
	return nil
}

func handleGitRead[P, R any](ctx context.Context, raw json.RawMessage, validate func(P) error, run func(context.Context, P) (R, error)) (any, error) {
	var p P
	if err := gitReadParams(ctx, raw, &p); err != nil {
		return nil, err
	}
	if validate != nil {
		if err := validate(p); err != nil {
			return nil, gitReadError(ctx, err)
		}
	}
	ctx = gitx.WithReadLimit(ctx, rpc.GitReadLimit)
	out, err := run(ctx, p)
	if err != nil {
		return nil, gitReadError(ctx, err)
	}
	return gitReadResult(ctx, out)
}

func handleGitRepoRead[P, R any](ctx context.Context, raw json.RawMessage, target func(P) (string, rpc.GitRepositoryIdentity), validate func(P) error, prep func(context.Context) (context.Context, context.CancelFunc), run func(context.Context, P, rpc.GitRepositoryIdentity) (R, error)) (any, error) {
	var p P
	if err := gitReadParams(ctx, raw, &p); err != nil {
		return nil, err
	}
	if validate != nil {
		if err := validate(p); err != nil {
			return nil, gitReadError(ctx, err)
		}
	}
	if prep != nil {
		var cancel context.CancelFunc
		ctx, cancel = prep(ctx)
		if cancel != nil {
			defer cancel()
		}
	} else {
		ctx = gitx.WithReadLimit(ctx, rpc.GitReadLimit)
	}
	path, expected := target(p)
	id, err := gitFileIdentity(ctx, path, expected)
	if err != nil {
		return nil, err
	}
	out, readErr := run(ctx, p, id)
	if err := gitx.CheckRepositoryIdentity(ctx, path, id); err != nil {
		return nil, gitReadError(ctx, err)
	}
	if readErr != nil {
		return nil, gitReadError(ctx, readErr)
	}
	return gitReadResult(ctx, out)
}

type gitWriteState struct{ out rpc.GitFetchResult }

func (s *gitWriteState) trace(ctx context.Context, op string) context.Context {
	return gitWriteTrace(ctx, &s.out, op)
}
func (s *gitWriteState) record(truncated bool) {
	s.out.LogsTruncated = s.out.LogsTruncated || truncated
}

type gitWriteConfig[P, R any] struct {
	label           string
	paramsLimit     int
	resultLimit     int
	requireUTF8     bool
	valid           func(P) bool
	invalidConflict error
	target          func(P) rpc.GitFetchParams
	lockPaths       func(P) []string
	mapErr          func(error) error
	beforeFinish    func(*gitWriteState, *R, error)
	afterFinish     func(P, *rpc.GitFetchResult)
	apply           func(P, rpc.GitFetchResult, *R)
}

// gitWriteReadOnlyErr 保留字面量以满足 errtext 的源码字面量守卫测试与中文映射。
var gitWriteReadOnlyErr = map[string]string{
	"branch":      "accepted desktop write required for Git branch",
	"commit":      "accepted desktop write required for Git commit",
	"fetch":       "accepted desktop write required for Git fetch",
	"history":     "accepted desktop write required for Git history",
	"integration": "accepted desktop write required for Git integration",
	"paths":       "accepted desktop write required for Git paths",
	"push":        "accepted desktop write required for Git push",
	"stash":       "accepted desktop write required for Git stash",
	"update":      "accepted desktop write required for Git update",
}

func handleGitWrite[P, R any](d *Daemon, ctx context.Context, raw json.RawMessage, cfg gitWriteConfig[P, R], run func(ctx, readCtx context.Context, p P, w *gitWriteState, res *R) error) (any, error) {
	request, ok := ctx.Value(desktopCallContext{}).(desktopRequestContext)
	if !ok || request.readOnly {
		if msg, ok := gitWriteReadOnlyErr[cfg.label]; ok {
			return nil, rpc.Errorf(rpc.CodeReadOnly, "%s", msg)
		}
		return nil, rpc.Errorf(rpc.CodeReadOnly, "accepted desktop write required for Git %s", cfg.label)
	}
	if len(raw) > cfg.paramsLimit || (cfg.requireUTF8 && !utf8.Valid(raw)) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid Git %s parameters", cfg.label)
	}
	p, decoded := decodeStrictJSON[P](raw)
	valid := decoded && cfg.valid(p)
	if !valid && cfg.invalidConflict == nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid Git %s parameters", cfg.label)
	}
	target := cfg.target(p)
	state := gitWriteState{out: rpc.GitFetchResult{Target: target, Logs: []gitx.Run{}}}
	var res R
	finish := func(err error) R {
		if cfg.mapErr != nil {
			err = cfg.mapErr(err)
		}
		if cfg.beforeFinish != nil {
			cfg.beforeFinish(&state, &res, err)
		}
		common := finishFetch(state.out, err)
		if cfg.afterFinish != nil {
			cfg.afterFinish(p, &common)
		}
		cfg.apply(p, common, &res)
		if cfg.resultLimit > 0 {
			if b, _ := json.Marshal(res); len(b) > cfg.resultLimit {
				common.Logs, common.LogsTruncated = []gitx.Run{}, true
				cfg.apply(p, common, &res)
			}
		}
		return res
	}
	if !valid {
		return finish(cfg.invalidConflict), nil
	}
	ctx = gitx.WithTrace(ctx, nil)
	var extra []string
	if cfg.lockPaths != nil {
		extra = cfg.lockPaths(p)
	}
	release, err := d.lockFetchTarget(ctx, target, extra...)
	if err != nil {
		return finish(err), nil
	}
	defer release()
	return finish(run(ctx, gitx.WithReadLimit(ctx, rpc.GitReadLimit), p, &state, &res)), nil
}

func verifyGitPathVersions(ctx context.Context, root string, item rpc.GitPath, conflictErr error) error {
	for _, pair := range [2]struct {
		path     string
		expected *files.Version
	}{{item.Entry.Path, item.Version}, {item.Entry.Orig, item.OrigVersion}} {
		if pair.expected == nil {
			continue
		}
		absolute := filepath.Join(root, filepath.FromSlash(pair.path))
		stamp, err := files.Stat(absolute)
		if err != nil {
			return err
		}
		if !stamp.Same(pair.expected.Stamp) || stamp.Mode != pair.expected.Stamp.Mode {
			return conflictErr
		}
		current, err := files.ReadVersion(ctx, absolute)
		if errors.Is(err, files.ErrChanged) {
			return conflictErr
		}
		if err != nil {
			return err
		}
		if !current.Same(*pair.expected) {
			return conflictErr
		}
	}
	return nil
}

func resolveCommitMatch(ctx, readCtx context.Context, root, ref, want string, conflictErr error) error {
	oid, err := gitx.ResolveBranchCommit(readCtx, root, ref)
	if err != nil || oid != want {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return conflictErr
	}
	return nil
}
