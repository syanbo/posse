//go:build unix

package daemon

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// openBotFileNoFollow 在 Unix 下用 O_NOFOLLOW 打开机器人档案文件，闭合 Lstat 到 Open 间的符号链接替换窗口。
func openBotFileNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, errors.New("bot file is not a regular file")
	}
	return f, err
}

// writeFileNoFollow 在 Unix 下用 O_NOFOLLOW 写入文件，拒绝覆盖符号链接目标。
func writeFileNoFollow(path string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, mode)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return errors.New("refusing to overwrite symlink asset")
		}
		return err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(mode)
	}
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}
