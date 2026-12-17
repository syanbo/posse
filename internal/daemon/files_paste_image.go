package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"posse/internal/files"
	"posse/internal/rpc"
)

func (d *Daemon) filesPasteImage(ctx context.Context, raw json.RawMessage) (any, error) {
	return pasteChecked(d, ctx, raw, "desktop identity required for image paste", "image paste content checksum does not match", files.ErrInvalidPasteImage,
		func(p rpc.FilePasteImageParams) ([]byte, string) { return p.Data, p.Hash },
		func(ctx context.Context, p rpc.FilePasteImageParams) (string, error) {
			return files.PasteImage(ctx, p.Data)
		},
	)
}

func (d *Daemon) filesPasteFile(ctx context.Context, raw json.RawMessage) (any, error) {
	return pasteChecked(d, ctx, raw, "desktop identity required for file saves", "file save content checksum does not match", files.ErrInvalidPasteFile,
		func(p rpc.FilePasteFileParams) ([]byte, string) { return p.Data, p.Hash },
		func(ctx context.Context, p rpc.FilePasteFileParams) (string, error) {
			return files.PasteFile(ctx, p.Name, p.Data)
		},
	)
}

func pasteChecked[P any](
	d *Daemon,
	ctx context.Context,
	raw json.RawMessage,
	authMsg, checksumMsg string,
	invalidErr error,
	extract func(P) ([]byte, string),
	paste func(context.Context, P) (string, error),
) (any, error) {
	if err := requireDesktopWrite(ctx, authMsg); err != nil {
		return nil, err
	}
	if len(raw) > rpc.FileSaveRequestLimit {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "file write request exceeds the maximum size")
	}
	p, err := decodeRPC[P](raw)
	if err != nil {
		return nil, err
	}
	data, hash := extract(p)
	if len(data) > files.MaxSize {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "file exceeds the maximum size of %d bytes", files.MaxSize)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if hash != hex.EncodeToString(sum[:]) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", checksumMsg)
	}
	if len(data) >= 64<<10 {
		if err := d.paceBulkTransfer(ctx, len(data)); err != nil {
			return nil, err
		}
	}
	path, err := paste(ctx, p)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, invalidErr) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", err)
		}
		return nil, fileRPCError(err)
	}
	return rpc.FilePasteImageResult{Path: path}, nil
}
