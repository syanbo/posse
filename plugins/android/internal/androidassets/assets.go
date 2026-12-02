package androidassets

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"posse/internal/spawn"
)

var errAssets = errors.New("bundled Android tools are unavailable; reinstall the posse.android plugin")

func Paths() (adbPath, serverPath string, err error) {
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		if realExe, err := filepath.EvalSymlinks(exe); err == nil {
			exe = realExe
		}
		if bundle := spawn.BundleOf(exe); bundle != "" {
			candidates = append(candidates, filepath.Join(bundle, "Contents", "Resources", "android"))
		}
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "assets"))
	}
	if pdir := os.Getenv("POSSE_PLUGIN_DIR"); pdir != "" {
		candidates = append(candidates,
			filepath.Join(pdir, "assets"),
			filepath.Join(pdir, "resources", runtime.GOOS+"-"+runtime.GOARCH, "android"),
		)
	}
	for _, dir := range candidates {
		adb := filepath.Join(dir, "adb")
		srv := filepath.Join(dir, "scrcpy-server")
		if validPair(adb, srv) {
			return adb, srv, nil
		}
	}
	// 开发态回退：adb 与 scrcpy-server 分放不同目录
	if pdir := os.Getenv("POSSE_PLUGIN_DIR"); pdir != "" {
		adb := filepath.Join(pdir, "resources", runtime.GOOS+"-"+runtime.GOARCH, "android", "adb")
		srv := filepath.Join(pdir, "resources", runtime.GOOS, "android", "scrcpy-server")
		if validPair(adb, srv) {
			return adb, srv, nil
		}
	}
	return "", "", errAssets
}

func validPair(adbPath, serverPath string) bool {
	adb, err := os.Stat(adbPath)
	if err != nil || !adb.Mode().IsRegular() || adb.Mode().Perm()&0o111 == 0 {
		return false
	}
	server, err := os.Stat(serverPath)
	return err == nil && server.Mode().IsRegular() && server.Size() > 0
}
