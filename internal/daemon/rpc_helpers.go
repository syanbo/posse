package daemon

import (
	"context"
	"encoding/json"

	"posse/internal/rpc"
)

func decodeRPC[P any](raw json.RawMessage) (P, error) {
	var p P
	if err := rpc.Decode(raw, &p); err != nil {
		var zero P
		return zero, err
	}
	return p, nil
}

func isDesktopReadOnlyRequest(ctx context.Context) bool {
	p, ok := ctx.Value(desktopCallContext{}).(desktopRequestContext)
	return ok && p.readOnly
}

func requireDesktopWrite(ctx context.Context, msg string) error {
	if !isDesktopWriteRequest(ctx) {
		return rpc.Errorf(rpc.CodeReadOnly, "%s", msg)
	}
	return nil
}

func requireDesktopRead(ctx context.Context, msg string) error {
	if !isDesktopReadOnlyRequest(ctx) {
		return rpc.Errorf(rpc.CodeReadOnly, "%s", msg)
	}
	return nil
}

func withWorkspaceOp[R any](d *Daemon, ctx context.Context, fn func(context.Context) (R, error)) (R, error) {
	opCtx, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		var zero R
		return zero, err
	}
	defer finish()
	return fn(opCtx)
}

func workspaceRPCOp[P any](d *Daemon, ctx context.Context, raw json.RawMessage, fn func(context.Context, P) (any, error)) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		p, err := decodeRPC[P](raw)
		if err != nil {
			return nil, err
		}
		return fn(opCtx, p)
	})
}
