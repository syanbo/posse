package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"posse/internal/spawn"
)

// PosseDev.app（scripts/dev-app.sh 装出的开发包）没设 POSSE_HOME、POSSE_MOBILE_PORT 时用自己的数据目录和端口。
// 双击打开、系统重新拉起、Computer Use 按包 ID 激活都不带环境变量：要是连上 ~/.posse 的日常常驻进程，
// 窗口发现常驻进程的包比自己旧会自动交接（internal/app/upgrade.go），日常的终端就跑到开发包上了，
// 下次重装开发包时被整个换掉。
const (
	devHomeName   = ".posse-dev"
	devMobilePort = 6790
	devBundleID   = "com.dengbo.posse.dev"
)

// isDevBundle 判断可执行文件在不在 PosseDev.app 里（优先认真实 Info.plist 的包 ID，
// 测试或虚拟路径回退路径特征）。
func isDevBundle(exe string) bool {
	if id := spawn.BundleID(exe); id != "" {
		return id == devBundleID
	}
	return strings.Contains(exe, "/PosseDev.app/Contents/MacOS/")
}

// RunningDevBundle 报告这个进程是不是从 PosseDev.app 运行的。
func RunningDevBundle() bool { return runningDevBundle() }

func runningDevBundle() bool {
	exe, err := os.Executable()
	return err == nil && isDevBundle(exe)
}

// ResolveHome 是数据目录：env 是 POSSE_HOME，空时日常用 ~/.posse、开发包用 ~/.posse-dev。
// 开发包连 env 指向 ~/.posse（含大小写别名、相对路径、软链）也换掉：在 Posse 的终端里直接运行开发包的程序会继承终端的 POSSE_HOME。
func ResolveHome(env string) string {
	home, _ := os.UserHomeDir()
	return resolveHome(env, home, runningDevBundle())
}

func resolveHome(env, userHome string, dev bool) string {
	daily := filepath.Join(userHome, ".posse")
	if dev && (env == "" || sameDirPath(env, daily)) {
		return filepath.Join(userHome, devHomeName)
	}
	if env == "" {
		return daily
	}
	return env
}

// canonicalPath 尽量把路径规整为绝对路径并解析已存在父目录的符号链接，
// 让相对路径、软链和大小写别名都能正确对齐到同一目标目录。
func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	} else {
		p = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	// 目标本身可能尚未创建：逐级向上找到最近已存在的父目录解软链再拼回后缀
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(p)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved)
		}
	}
}

// sameDirPath 判断两个目录路径是否指向同一位置（支持软链、相对路径、macOS 大小写不敏感和 os.SameFile）。
func sameDirPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ca, cb := canonicalPath(a), canonicalPath(b)
	if ca == cb {
		return true
	}
	if fiA, errA := os.Stat(ca); errA == nil {
		if fiB, errB := os.Stat(cb); errB == nil {
			return os.SameFile(fiA, fiB)
		}
	}
	if runtime.GOOS == "darwin" && strings.EqualFold(ca, cb) {
		return true
	}
	return false
}

// CheckDailyHomeGuard 在 macOS 桌面构建中拦截非 .app 二进制（如 bin/posse 或 go run）直接对日常 ~/.posse
// 执行会拉起、接管、停止常驻进程或改动自启动的高危命令，防止测试或 Agent 误触日常环境。
// 开发包（PosseDev.app）也不允许通过显式 --home 越界写入日常 ~/.posse。
// 设 POSSE_ALLOW_DAILY=1 可显式放行。
func CheckDailyHomeGuard(cmdName, targetHome string) error {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	userHome, _ := os.UserHomeDir()
	return checkDailyHomeGuard(runtime.GOOS, Edition, exe, userHome, targetHome, cmdName, os.Getenv("POSSE_ALLOW_DAILY") == "1")
}

func checkDailyHomeGuard(goos, edition, exe, userHome, targetHome, cmdName string, allowDaily bool) error {
	if goos != "darwin" || edition != "full" || allowDaily || userHome == "" {
		return nil
	}
	daily := filepath.Join(userHome, ".posse")
	if !sameDirPath(targetHome, daily) {
		return nil
	}
	if isDevBundle(exe) {
		return fmt.Errorf("refusing to run %q against daily home %s from PosseDev.app; use ~/.posse-dev or set POSSE_ALLOW_DAILY=1", cmdName, daily)
	}
	if spawn.BundleOf(exe) != "" {
		return nil
	}
	return fmt.Errorf("refusing to run %q against daily home %s from an unbundled binary; use scripts/dev.sh (PosseDev.app), set a temporary POSSE_HOME, or set POSSE_ALLOW_DAILY=1", cmdName, daily)
}
