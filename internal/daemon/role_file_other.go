//go:build !unix

package daemon

import (
	"io/fs"
	"os"
)

func openRoleFileNoFollow(path string) (*os.File, error) {
	return os.Open(path)
}

func writeFileNoFollow(path string, data []byte, mode fs.FileMode) error {
	return os.WriteFile(path, data, mode)
}
