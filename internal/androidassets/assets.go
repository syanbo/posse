package androidassets

import (
	"errors"
	"os"
	"path/filepath"

	"posse/internal/spawn"
)

var errAssets = errors.New("bundled Android tools are unavailable; open or reinstall the Posse desktop app")

func Paths() (adbPath, serverPath string, err error) {
	exe, err := os.Executable()
	if err != nil {
		return "", "", errAssets
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", "", errAssets
	}
	bundle := spawn.BundleOf(exe)
	if bundle == "" {
		return "", "", errAssets
	}
	dir := filepath.Join(bundle, "Contents", "Resources", "android")
	adbPath = filepath.Join(dir, "adb")
	serverPath = filepath.Join(dir, "scrcpy-server")
	adb, err := os.Stat(adbPath)
	if err != nil || !adb.Mode().IsRegular() || adb.Mode().Perm()&0o111 == 0 {
		return "", "", errAssets
	}
	server, err := os.Stat(serverPath)
	if err != nil || !server.Mode().IsRegular() || server.Size() == 0 {
		return "", "", errAssets
	}
	return adbPath, serverPath, nil
}
