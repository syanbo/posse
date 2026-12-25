//go:build !unix

package daemon

import "os"

func openRoleFileNoFollow(path string) (*os.File, error) {
	return os.Open(path)
}
