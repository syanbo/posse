//go:build !darwin

package androiddevice

import "os"

func moveNewDownload(src, dst string) error {
	return os.Link(src, dst)
}
