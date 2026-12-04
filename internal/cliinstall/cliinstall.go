// Package cliinstall 管理 Posse 命令行软链的安装/卸载/检测，以及外部打开 URL 与路径行号的解析。
package cliinstall

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"posse/internal/daemon"
	"posse/internal/spawn"
)

// State 描述目标命令行软链的当前安装状态。
type State int

const (
	StateNotInstalled State = iota
	StateInstalled          // 已安装且指向当前目标可执行文件
	StateOutdated           // 已由 Posse 安装但指向另一路径或悬空
	StateConflict           // 存在非 Posse 管理的同名文件或软链
)

// Info 是目标 CLI 命令的安装与 PATH 检测快照。
type Info struct {
	State       State
	Command     string // "posse" 或开发包 "posse-dev"
	LinkPath    string // 目标软链路径（~/.local/bin/posse 或 ~/.posse-dev/bin/posse-dev）
	TargetPath  string // 将要链接到的可执行文件路径
	CurrentLink string // 当前软链指向（仅当 LinkPath 是软链时非空）
	DirInPATH   bool   // LinkPath 所在目录是否已在 PATH 中
	OtherInPATH string // PATH 中其他位置的同名可执行文件（如 Homebrew）
	DevIsolated bool   // 是否因 PosseDev.app 隔离到 ~/.posse-dev/bin
}

// Options 允许测试注入家目录、可执行文件与环境变量。
type Options struct {
	UserHome string
	ExePath  string
	PATH     string
	LinkPath string // 非空时覆盖默认安装路径（单测用）
	Dev      *bool  // 非 nil 时覆盖 daemon.RunningDevBundle()
}

// OpenItem 是从 CLI 参数或 posse:// URL 解析出的单个打开目标。
type OpenItem struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Col  int    `json:"col,omitempty"`
}

// LaunchTarget 描述冷启动拉起 Posse.app 时传给 /usr/bin/open 的目标。
type LaunchTarget struct {
	Bundle   string // .app 包路径（用于 open -a <Bundle>）
	BundleID string // 找不到包路径时的回退包 ID（用于 open -b <BundleID>）
}

// DefaultCommand 返回当前构建对应的 CLI 命令名。
func DefaultCommand(dev bool) string {
	if dev {
		return "posse-dev"
	}
	return "posse"
}

// DefaultLink 返回默认 CLI 软链路径：正式包写入 ~/.local/bin/posse，开发包隔离写入 ~/.posse-dev/bin/posse-dev。
func DefaultLink(userHome string, dev bool) string {
	if dev {
		return filepath.Join(userHome, ".posse-dev", "bin", "posse-dev")
	}
	return filepath.Join(userHome, ".local", "bin", "posse")
}

func (o Options) resolve() (userHome, linkPath, targetExe, pathEnv string, dev bool, err error) {
	userHome = o.UserHome
	if userHome == "" {
		userHome, err = os.UserHomeDir()
		if err != nil {
			return "", "", "", "", false, fmt.Errorf("cannot locate home directory: %w", err)
		}
	}
	if o.Dev != nil {
		dev = *o.Dev
	} else {
		dev = daemon.RunningDevBundle()
	}
	linkPath = o.LinkPath
	if linkPath == "" {
		linkPath = DefaultLink(userHome, dev)
	}
	targetExe = o.ExePath
	if targetExe == "" {
		targetExe, err = os.Executable()
		if err != nil {
			return "", "", "", "", false, fmt.Errorf("cannot locate Posse executable: %w", err)
		}
	}
	targetExe = resolveInstallTarget(targetExe, userHome)
	pathEnv = o.PATH
	if pathEnv == "" && o.UserHome == "" && o.LinkPath == "" {
		pathEnv = os.Getenv("PATH")
	}
	return userHome, linkPath, targetExe, pathEnv, dev, nil
}

// resolveInstallTarget 规整被链接的可执行文件路径，避免指向会被回收的 APFS runtime 副本。
func resolveInstallTarget(exe, userHome string) string {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	exe = filepath.Clean(exe)
	if spawn.RuntimeDir(exe) == "" {
		return exe
	}
	for _, cand := range fallbackAppBundles(userHome) {
		p := filepath.Join(cand, "Contents", "MacOS", "Posse")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return exe
}

func fallbackAppBundles(userHome string) []string {
	out := []string{"/Applications/Posse.app"}
	if userHome != "" {
		out = append(out, filepath.Join(userHome, "Applications", "Posse.app"))
	}
	return out
}

// Inspect 检查当前 CLI 软链状态和 PATH 环境，不修改磁盘。
func Inspect(opts Options) Info {
	_, linkPath, targetExe, pathEnv, dev, err := opts.resolve()
	if err != nil {
		return Info{Command: DefaultCommand(dev), DevIsolated: dev}
	}
	cmd := DefaultCommand(dev)
	if opts.LinkPath != "" {
		cmd = filepath.Base(linkPath)
	}
	info := Info{
		Command:     cmd,
		LinkPath:    linkPath,
		TargetPath:  targetExe,
		DirInPATH:   dirInPATH(filepath.Dir(linkPath), pathEnv),
		OtherInPATH: findOtherInPATH(cmd, linkPath, pathEnv),
		DevIsolated: dev && opts.LinkPath == "",
	}
	fi, err := os.Lstat(linkPath)
	if err != nil {
		if os.IsNotExist(err) {
			info.State = StateNotInstalled
			return info
		}
		info.State = StateConflict
		return info
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		info.State = StateConflict
		return info
	}
	rawTarget, err := os.Readlink(linkPath)
	if err != nil {
		info.State = StateConflict
		return info
	}
	info.CurrentLink = rawTarget
	absTarget := rawTarget
	if !filepath.IsAbs(absTarget) {
		absTarget = filepath.Clean(filepath.Join(filepath.Dir(linkPath), rawTarget))
	}
	if !isManagedTarget(absTarget) {
		info.State = StateConflict
		return info
	}
	if sameFilePath(absTarget, targetExe) {
		if _, err := os.Stat(linkPath); err == nil {
			info.State = StateInstalled
			return info
		}
	}
	info.State = StateOutdated
	return info
}

// Install 原子安装或更新指向当前 Posse 可执行文件的软链；遇到非 Posse 管理的文件时拒绝覆盖。
func Install(opts Options) (Info, error) {
	_, linkPath, targetExe, _, _, err := opts.resolve()
	if err != nil {
		return Info{}, err
	}
	if targetExe == "" {
		return Info{}, errors.New("Posse executable path is empty")
	}
	if fi, err := os.Stat(targetExe); err != nil || fi.IsDir() {
		return Info{}, fmt.Errorf("Posse executable not found at %s", targetExe)
	}
	cur := Inspect(opts)
	if cur.State == StateConflict {
		return cur, fmt.Errorf("existing file at %s is not managed by Posse", linkPath)
	}
	dir := filepath.Dir(linkPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return cur, fmt.Errorf("cannot create %s: %w", dir, err)
	}
	tmp := fmt.Sprintf("%s.%d.tmp", linkPath, os.Getpid())
	_ = os.Remove(tmp)
	if err := os.Symlink(targetExe, tmp); err != nil {
		return cur, fmt.Errorf("cannot create symlink at %s: %w", linkPath, err)
	}
	if err := os.Rename(tmp, linkPath); err != nil {
		_ = os.Remove(tmp)
		return cur, fmt.Errorf("cannot install symlink at %s: %w", linkPath, err)
	}
	return Inspect(opts), nil
}

// Uninstall 移除受 Posse 管理的命令行软链；不存在时幂等成功，非受管文件报错拒绝。
func Uninstall(opts Options) error {
	_, linkPath, _, _, _, err := opts.resolve()
	if err != nil {
		return err
	}
	cur := Inspect(opts)
	switch cur.State {
	case StateNotInstalled:
		return nil
	case StateConflict:
		return fmt.Errorf("existing file at %s is not managed by Posse", linkPath)
	default:
		if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("cannot remove %s: %w", linkPath, err)
		}
		return nil
	}
}

// isManagedTarget 严格校验软链目标是否属于 Posse，防止误覆盖或误删用户的同名脚本。
func isManagedTarget(absTarget string) bool {
	clean := filepath.ToSlash(filepath.Clean(absTarget))
	lower := strings.ToLower(clean)
	if strings.Contains(lower, ".app/contents/macos/posse") && strings.HasSuffix(lower, "/contents/macos/posse") {
		return true
	}
	if strings.HasSuffix(lower, "/.posse/bin/posse") || strings.HasSuffix(lower, "/.posse-dev/bin/posse") {
		return true
	}
	return false
}

func sameFilePath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	if runtime.GOOS == "darwin" && strings.EqualFold(ca, cb) {
		return true
	}
	return false
}

func dirInPATH(dir, pathEnv string) bool {
	if dir == "" || pathEnv == "" {
		return false
	}
	want := canonicalDir(dir)
	for _, entry := range filepath.SplitList(pathEnv) {
		if entry == "" {
			continue
		}
		if sameFilePath(canonicalDir(entry), want) {
			return true
		}
	}
	return false
}

func findOtherInPATH(cmd, linkPath, pathEnv string) string {
	if cmd == "" || pathEnv == "" {
		return ""
	}
	want := canonicalDir(filepath.Dir(linkPath))
	for _, entry := range filepath.SplitList(pathEnv) {
		if entry == "" {
			continue
		}
		if sameFilePath(canonicalDir(entry), want) {
			continue
		}
		cand := filepath.Join(entry, cmd)
		fi, err := os.Stat(cand)
		if err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return cand
		}
	}
	return ""
}

func canonicalDir(dir string) string {
	dir = filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Clean(resolved)
	}
	return dir
}

// ResolveLaunchTarget 为冷启动定位对应的 .app 包（先解符号链接，区分日常包与 PosseDev 副本）。
func ResolveLaunchTarget(exe, userHome string) LaunchTarget {
	if exe != "" {
		resolved := exe
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			resolved = r
		}
		if bundle := spawn.BundleOf(resolved); bundle != "" {
			if spawn.RuntimeDir(resolved) == "" {
				return LaunchTarget{Bundle: bundle}
			}
			// 从 APFS runtime 副本执行时，按包 ID 区分开发包与正式包，防止开发包回退拉起正式包。
			if id := spawn.BundleID(resolved); id == "com.dengbo.posse.dev" {
				return LaunchTarget{BundleID: id}
			}
		}
	}
	for _, cand := range fallbackAppBundles(userHome) {
		if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
			return LaunchTarget{Bundle: cand}
		}
	}
	return LaunchTarget{BundleID: "com.dengbo.posse"}
}

// IsOpenURL 报告 s 是否为 posse:// 或 posse-dev:// 深链接。
func IsOpenURL(s string) bool {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok || rest == "" {
		return false
	}
	return strings.EqualFold(scheme, "posse") || strings.EqualFold(scheme, "posse-dev")
}

// ParseOpenURL 解析 posse://open?path=... 与 posse://file/<abs-path> 链接。
func ParseOpenURL(raw, userHome string) ([]OpenItem, error) {
	if strings.ContainsRune(raw, 0) {
		return nil, errors.New("invalid open URL: contains NUL byte")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid open URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "posse") && !strings.EqualFold(u.Scheme, "posse-dev") {
		return nil, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	action := strings.ToLower(u.Host)
	q := u.Query()
	queryLine, err := parseOptionalPosInt(q.Get("line"), "line")
	if err != nil {
		return nil, err
	}
	queryCol, err := parseOptionalPosInt(q.Get("col"), "col")
	if err != nil {
		return nil, err
	}

	switch action {
	case "open":
		paths := q["path"]
		if len(paths) == 0 {
			return nil, errors.New("posse://open requires a path query parameter")
		}
		items := make([]OpenItem, 0, len(paths))
		for i, rawPath := range paths {
			item, err := parseURLPathItem(rawPath, userHome)
			if err != nil {
				return nil, err
			}
			// 独立 line/col 查询参数在单 path 或首个未自带行号的 path 上生效。
			if i == 0 && item.Line == 0 && queryLine > 0 {
				item.Line, item.Col = queryLine, queryCol
			}
			items = append(items, item)
		}
		return items, nil
	case "file":
		if u.Path == "" {
			return nil, errors.New("posse://file requires an absolute path")
		}
		item, err := parseURLPathItem(u.Path, userHome)
		if err != nil {
			return nil, err
		}
		if item.Line == 0 && queryLine > 0 {
			item.Line, item.Col = queryLine, queryCol
		}
		return []OpenItem{item}, nil
	default:
		return nil, fmt.Errorf("unsupported URL action %q", u.Host)
	}
}

func parseOptionalPosInt(s, name string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid %s parameter %q", name, s)
	}
	return n, nil
}

func parseURLPathItem(rawPath, userHome string) (OpenItem, error) {
	if rawPath == "" || strings.ContainsRune(rawPath, 0) {
		return OpenItem{}, errors.New("invalid path in open URL")
	}
	p, line, col := rawPath, 0, 0
	if base, l, c, ok := SplitPathLocation(rawPath); ok {
		// 仅当原路径本身不存在时才剥离 :line[:col]，避免合法带冒号文件名被误拆。
		if norm, err := normalizeURLPath(rawPath, userHome); err != nil || !pathExists(norm) {
			p, line, col = base, l, c
		}
	}
	clean, err := normalizeURLPath(p, userHome)
	if err != nil {
		return OpenItem{}, err
	}
	return OpenItem{Path: clean, Line: line, Col: col}, nil
}

func normalizeURLPath(p, userHome string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", errors.New("invalid path in open URL")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if userHome == "" {
			var err error
			userHome, err = os.UserHomeDir()
			if err != nil || userHome == "" {
				return "", errors.New("cannot expand ~ in open URL")
			}
		}
		rel := strings.TrimPrefix(p, "~")
		rel = strings.TrimPrefix(rel, "/")
		cleanedRel := filepath.Clean(rel)
		if cleanedRel == ".." || strings.HasPrefix(cleanedRel, ".."+string(filepath.Separator)) {
			return "", errors.New("open URL path escapes home directory")
		}
		if cleanedRel == "." {
			return filepath.Clean(userHome), nil
		}
		return filepath.Join(filepath.Clean(userHome), cleanedRel), nil
	}
	// 兼容 posse://file//abs/path 与 posse://file/abs/path。
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("open URL path must be absolute: %q", p)
	}
	return clean, nil
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// SplitPathLocation 尝试剥离路径末尾的 :line 或 :line:col 后缀（行、列均须为正整数）。
func SplitPathLocation(raw string) (path string, line, col int, ok bool) {
	i := strings.LastIndexByte(raw, ':')
	if i <= 0 || i == len(raw)-1 {
		return "", 0, 0, false
	}
	last, err := strconv.Atoi(raw[i+1:])
	if err != nil || last <= 0 {
		return "", 0, 0, false
	}
	prefix := raw[:i]
	if j := strings.LastIndexByte(prefix, ':'); j > 0 && j < len(prefix)-1 {
		if prev, err := strconv.Atoi(prefix[j+1:]); err == nil && prev > 0 {
			return prefix[:j], prev, last, true
		}
	}
	return prefix, last, 0, true
}
