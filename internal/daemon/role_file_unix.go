//go:build unix

package daemon

import (
	"errors"
	"os"
	"syscall"
)

// openRoleFileNoFollow 在 Unix 下用 O_NOFOLLOW 打开角色文件，闭合 Lstat 到 Open 间的符号链接替换窗口。
func openRoleFileNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, errors.New("role file is not a regular file")
	}
	return f, err
}
