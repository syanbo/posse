package files

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
)

// ReadResourceDir 用固定的根句柄枚举目录。软链改向时不交付已经失效的目录项。
func ReadResourceDir(ctx context.Context, root, path string) ([]Entry, Stamp, error) {
	if err := ctx.Err(); err != nil {
		return nil, Stamp{}, err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, Stamp{}, err
	}
	defer r.Close()
	rootInfo, err := r.Stat(".")
	if err != nil {
		return nil, Stamp{}, err
	}
	resolve := func(path string) (string, error) {
		target, err := ResolveResourcePath(root, path)
		if err != nil {
			return "", err
		}
		return filepath.Rel(root, target)
	}
	rel, err := resolve(path)
	if err != nil {
		return nil, Stamp{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, Stamp{}, err
	}
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, Stamp{}, err
	}
	defer f.Close()
	dirInfo, err := f.Stat()
	if err != nil {
		return nil, Stamp{}, err
	}
	// 根内的绝对软链可以展开；越界项只显示链接本身，不查询目标类型。
	stat := func(name string) (os.FileInfo, error) {
		resolved, err := resolve(name)
		if err != nil {
			return nil, err
		}
		return r.Stat(resolved)
	}
	entries, _, err := readDirEntries(ctx, rel, -1, f.ReadDir, stat, r.Readlink)
	if err != nil {
		return nil, Stamp{}, err
	}
	currentRoot, err := os.Stat(root)
	if err != nil || !os.SameFile(rootInfo, currentRoot) {
		return nil, Stamp{}, ErrChanged
	}
	currentRel, err := resolve(path)
	if err != nil || currentRel != rel {
		return nil, Stamp{}, ErrChanged
	}
	currentDir, err := r.Stat(rel)
	if err != nil || !os.SameFile(dirInfo, currentDir) {
		return nil, Stamp{}, ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return nil, Stamp{}, err
	}
	return entries, stampOf(dirInfo), nil
}
