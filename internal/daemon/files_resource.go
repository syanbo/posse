package daemon

import (
	"context"
	"encoding/json"
	"errors"

	"posse/internal/files"
	"posse/internal/rpc"
)

func resourceReadError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, files.ErrResourcePath) {
		return rpc.Errorf(rpc.CodeBadRequest, "%s", err)
	}
	if err != nil {
		return fileRPCError(err)
	}
	return nil
}

func (d *Daemon) filesResourceVersion(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := requireDesktopRead(ctx, "desktop identity required for resource reads"); err != nil {
		return nil, err
	}
	p, err := decodeRPC[rpc.FileResourceVersionParams](raw)
	if err != nil {
		return nil, err
	}
	if err := filePath(p.Root); err != nil {
		return nil, err
	}
	version, err := files.ReadResourceVersion(ctx, p.Root, p.Path)
	if err := resourceReadError(ctx, err); err != nil {
		return nil, err
	}
	return version, nil
}

func (d *Daemon) filesResourceRange(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := requireDesktopRead(ctx, "desktop identity required for resource reads"); err != nil {
		return nil, err
	}
	p, err := decodeRPC[rpc.FileResourceRangeParams](raw)
	if err != nil {
		return nil, err
	}
	if err := filePath(p.Root); err != nil {
		return nil, err
	}
	if p.Offset < 0 || p.Limit < 1 || p.Limit > files.RangeLimit {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid file range; maximum length is %d bytes", files.RangeLimit)
	}
	r, err := files.ReadResourceRange(ctx, p.Root, p.Path, p.Offset, p.Limit, p.Expected)
	if err := resourceReadError(ctx, err); err != nil {
		return nil, err
	}
	return rpc.FileRangeResult{Data: r.Data, Stamp: r.Stamp, EOF: r.EOF}, nil
}
