package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"posse/internal/files"
	"posse/internal/rpc"
	"posse/internal/trash"
)

func fileOperationError(ctx context.Context, err error) error {
	// 先检查上下文取消，避免搜索/符号等操作在取消后带部分结果返回 nil 错误。
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err == nil {
		return nil
	}
	return fileRPCError(err)
}

func (d *Daemon) filesEntry(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[rpc.FileVersionParams](raw)
	if err != nil {
		return nil, err
	}
	if err := filePath(p.Path); err != nil {
		return nil, err
	}
	version, err := files.ReadEntryVersion(ctx, p.Path)
	return version, fileOperationError(ctx, err)
}

func (d *Daemon) filesTrash(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.trashFileEntry(ctx, raw, trash.Move)
}

func (d *Daemon) trashFileEntry(ctx context.Context, raw json.RawMessage, move func(string) (string, error)) (any, error) {
	if err := requireDesktopWrite(ctx, "desktop identity required for file trash"); err != nil {
		return nil, err
	}
	p, err := decodeRPC[rpc.FileTrashParams](raw)
	if err != nil {
		return nil, err
	}
	if err := filePath(p.Path); err != nil {
		return nil, err
	}
	if err := filePath(p.Expected.Path); err != nil {
		return nil, err
	}
	if p.Expected.Stamp.Missing {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid file trash baseline")
	}
	entry, err := files.ReadEntryVersion(ctx, p.Path)
	if err != nil {
		return nil, fileOperationError(ctx, err)
	}
	if !entry.Same(p.Expected) {
		return nil, fileRPCError(files.ErrEntryChanged)
	}
	// 最后一级链接只锁所在目录；保留原始父路径，才能同时保护途经的目录链接。
	parent, _ := filepath.Split(strings.TrimRight(p.Path, string(filepath.Separator)))
	paths := []string{parent}
	if entry.Stamp.Mode&os.ModeSymlink == 0 {
		paths = append(paths, entry.Path)
	}
	release, err := d.lockWritePaths(ctx, paths)
	if err != nil {
		return nil, fileOperationError(ctx, err)
	}
	defer release()
	destination, err := files.TrashEntryChecked(ctx, p.Path, p.Expected, move)
	if err != nil {
		return nil, fileOperationError(ctx, err)
	}
	return rpc.FileTrashResult{Destination: destination}, nil
}
