//go:build darwin

package androiddevice

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func moveNewDownload(src, dst string) error {
	err := unix.RenameatxNp(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) {
		return os.Link(src, dst)
	}
	return err
}
