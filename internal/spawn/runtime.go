package spawn

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// 常驻进程不直接从 Posse.app 运行，而是从它的一份副本（APFS 克隆）运行。
// 终端里的进程对系统授权的负责进程是拉起它们的常驻进程，tccd 按那个常驻进程的程序路径核实身份：
// 常驻进程还活着时包被换掉（重新打包、自动更新），运行中的代码和路径上的文件对不上，访问桌面等目录直接 EPERM，
// 而且这个拒绝会一直留着，交接到新进程也恢复不了；路径上的文件被删掉同样 EPERM。
// 副本按构建区分目录、永不原地改写，只在它拉起的终端全部退出后才删，终端就一直认得出自己的负责进程。
//
// 目录结构（根目录是 ~/Library/Application Support/Posse/runtime）：
//
//	<包ID>/.lock                 创建、登记、回收副本时持有的文件锁
//	<包ID>/<版本>-<构建>/Posse.app 副本
//	<包ID>/<版本>-<构建>/source    克隆来源的原始可执行文件路径（不放进 .app 以免破坏签名）
//	<包ID>/<版本>-<构建>/refs/<home 的哈希>  这个 POSSE_HOME 还在用它（内容是 home 路径），不能放进 .app 里：会破坏签名
//
// 一个 home 不再用某份副本（不是自己的常驻进程、也没有它拉起的终端还活着）时去掉自己的登记，
// 所有 home 都去掉了、也没有进程从里面运行时删掉。

// refGrace 内刚登记的副本不去登记：调用方先准备副本、再拉起或交接常驻进程，中间那一下常驻进程还不知道它。
const refGrace = time.Minute

// RefGrace 导出给 daemon 安排宽限期满后的兜底回收。
const RefGrace = refGrace

// ServerManagedMarker 标记该目录由 Posse 无头安装器受管创建，防止回收误删陌生目录。
const ServerManagedMarker = ".posse-server-managed"

const (
	sourceFileName = "source"
	prodBundleID   = "com.dengbo.posse"
)

// RuntimeRoot 是副本的根目录。
func RuntimeRoot() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "Posse", "runtime")
}

// Runtime 把 exe 所在的 .app 克隆一份（已有就复用），登记给 home，返回副本里的可执行文件。
// 不在 .app 里运行（go build 的 bin/posse）时原样返回 exe；已经是副本时只登记。
// 出错时返回原来的 exe 和错误，调用方照常从原包拉起，只是不受这层保护。
func Runtime(exe, home string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	root := RuntimeRoot()
	if root == "" || BundleOf(exe) == "" {
		return exe, nil
	}
	path, err := prepare(root, exe, home)
	if err != nil {
		return exe, err
	}
	return path, nil
}

// BundleOf 从可执行文件路径取它所在的 .app：…/Posse.app/Contents/MacOS/Posse，不在 .app 里时为空。
func BundleOf(exe string) string {
	macos := filepath.Dir(exe)
	contents := filepath.Dir(macos)
	app := filepath.Dir(contents)
	if filepath.Base(macos) != "MacOS" || filepath.Base(contents) != "Contents" || !strings.HasSuffix(app, ".app") {
		return ""
	}
	return app
}

// BundleID 是 exe 所在 .app 的包 ID（副本和原包相同），不在 .app 里或读不出时为空。
func BundleID(exe string) string {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	app := BundleOf(exe)
	if app == "" {
		return ""
	}
	id, _, err := bundleInfo(app)
	if err != nil {
		return ""
	}
	return id
}

// RuntimeDir 是 exe 所在 .app 副本目录（<根>/<包ID>/<版本>-<构建>），不是副本时为空。
func RuntimeDir(exe string) string {
	return runtimeDir(RuntimeRoot(), exe)
}

// RuntimeDirFor 返回 exe 所在的受管目录：优先认 .app 副本，仅当 edition=="headless" 且位于
// <realHome>/server/versions/<合法tag>/posse 且带受管标记文件时才认作无头版本目录。
func RuntimeDirFor(exe, home, edition string) string {
	if dir := runtimeDir(RuntimeRoot(), exe); dir != "" {
		return dir
	}
	if edition == "headless" {
		return serverVersionDir(exe, home)
	}
	return ""
}

// ServerVersionTag 仅当 exe 严格位于 <realHome>/server/versions/<tag>/posse 且含受管标记时返回 tag，
// 绝不认领 APFS .app 运行副本目录或外部独立二进制。
func ServerVersionTag(exe, home string) string {
	dir := serverVersionDir(exe, home)
	if dir == "" {
		return ""
	}
	return filepath.Base(dir)
}

// validServerTag 限制无头版本目录名，防止路径穿越和隐藏/临时目录名。
func validServerTag(tag string) bool {
	if tag == "" || tag == "." || tag == ".." || strings.HasPrefix(tag, ".") || len(tag) > 128 {
		return false
	}
	for _, r := range tag {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// serverVersionDir 严格校验 exe 是否属于 home 的受管无头版本目录：
// 必须位于 <realHome>/server/versions/<tag>/posse，且版本目录内存在普通文件 .posse-server-managed。
func serverVersionDir(exe, home string) string {
	if exe == "" || home == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if filepath.Base(exe) != "posse" {
		return ""
	}
	realHome := filepath.Clean(home)
	if resolved, err := filepath.EvalSymlinks(realHome); err == nil {
		realHome = resolved
	}
	verDir := filepath.Dir(exe)
	versionsDir := filepath.Dir(verDir)
	wantVersions := filepath.Join(realHome, "server", "versions")
	if filepath.Clean(versionsDir) != wantVersions {
		return ""
	}
	if !validServerTag(filepath.Base(verDir)) {
		return ""
	}
	if !hasManagedMarker(verDir) {
		return ""
	}
	return verDir
}

func hasManagedMarker(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, ServerManagedMarker))
	return err == nil && info.Mode().IsRegular()
}

func isServerVersionsBase(base string) bool {
	return filepath.Base(base) == "versions" && filepath.Base(filepath.Dir(base)) == "server"
}

func runtimeDir(root, exe string) string {
	if root == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if resolvedRoot, err := filepath.EvalSymlinks(root); err == nil {
		root = resolvedRoot
	}
	app := BundleOf(exe)
	rel, err := filepath.Rel(root, app)
	if app == "" || err != nil {
		return ""
	}
	// <包ID>/<版本>-<构建>/X.app
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 3 || parts[0] == ".." || strings.HasPrefix(parts[1], ".") {
		return ""
	}
	return filepath.Join(root, parts[0], parts[1])
}

func prepare(root, exe, home string) (string, error) {
	if dir := runtimeDir(root, exe); dir != "" {
		unlock, err := lockDir(filepath.Dir(dir))
		if err != nil {
			return "", err
		}
		defer unlock()
		if _, err := os.Stat(exe); err != nil {
			return "", err
		}
		return exe, addRef(dir, home)
	}
	app := BundleOf(exe)
	id, version, err := bundleInfo(app)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(exe)
	if err != nil {
		return "", err
	}
	base := filepath.Join(root, id)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	unlock, err := lockDir(base)
	if err != nil {
		return "", err
	}
	defer unlock()
	dir := filepath.Join(base, version+"-"+buildTag(st))
	rel, _ := filepath.Rel(app, exe)
	copied := filepath.Join(dir, filepath.Base(app), rel)
	if _, err := os.Stat(copied); errors.Is(err, os.ErrNotExist) {
		// 先克隆到临时目录再改名：中途失败或被杀，留下的不会被当成完整的副本
		tmp := filepath.Join(base, fmt.Sprintf(".tmp-%d-%s", os.Getpid(), filepath.Base(dir)))
		os.RemoveAll(tmp)
		if err := os.MkdirAll(tmp, 0o700); err != nil {
			return "", err
		}
		if err := cloneTree(app, filepath.Join(tmp, filepath.Base(app))); err != nil {
			os.RemoveAll(tmp)
			return "", fmt.Errorf("copy %s: %w", app, err)
		}
		_ = writeSource(tmp, exe)
		os.RemoveAll(dir)
		if err := os.Rename(tmp, dir); err != nil {
			os.RemoveAll(tmp)
			return "", err
		}
	} else if err != nil {
		return "", err
	} else {
		_ = writeSource(dir, exe)
	}
	return copied, addRef(dir, home)
}

func writeSource(dir, exe string) error {
	if !filepath.IsAbs(exe) {
		return nil
	}
	want := filepath.Clean(exe)
	if readSource(dir) == want {
		return nil
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".source-%d", os.Getpid()))
	if err := os.WriteFile(tmp, []byte(want+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, sourceFileName)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// OriginExecutable 返回 exe 对应的原始安装 .app 可执行文件路径；不在 runtime 副本中、
// 找不到原包或原包与当前副本并非完全同一份二进制时原样返回 exe。
// 供 desk helper 等短生命周期子进程复用固定安装路径，避免 macOS replayd 按版本副本路径重复弹屏录审批。
func OriginExecutable(exe string) string {
	var fallbacks []string
	if BundleID(exe) == prodBundleID {
		fallbacks = append(fallbacks, "/Applications/Posse.app/Contents/MacOS/Posse")
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			fallbacks = append(fallbacks, filepath.Join(home, "Applications", "Posse.app", "Contents", "MacOS", "Posse"))
		}
	}
	return originExecutable(RuntimeRoot(), exe, fallbacks)
}

func originExecutable(root, exe string, fallbacks []string) string {
	resolved := exe
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		resolved = r
	}
	if root == "" {
		return exe
	}
	dir := runtimeDir(root, resolved)
	if dir == "" {
		return exe
	}

	var candidates []string
	if src := readSource(dir); src != "" {
		candidates = append(candidates, src)
	}
	candidates = append(candidates, fallbacks...)

	seen := map[string]bool{}
	for _, cand := range candidates {
		cand = filepath.Clean(cand)
		if !filepath.IsAbs(cand) || seen[cand] {
			continue
		}
		seen[cand] = true
		if matched, ok := matchBundleExecutable(root, resolved, cand); ok {
			return matched
		}
	}
	return exe
}

func readSource(dir string) string {
	p := filepath.Join(dir, sourceFileName)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 4096 {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// matchBundleExecutable 校验候选原包路径指向的是非 runtime 副本的 .app，且与当前副本同包 ID、同版本、主可执行文件逐字节一致。
func matchBundleExecutable(root, curExe, candExe string) (string, bool) {
	resolvedCand, err := filepath.EvalSymlinks(candExe)
	if err != nil {
		return "", false
	}
	if resolvedCand == curExe || runtimeDir(root, resolvedCand) != "" {
		return "", false
	}
	curApp, candApp := BundleOf(curExe), BundleOf(resolvedCand)
	if curApp == "" || candApp == "" {
		return "", false
	}
	curID, curVer, err := bundleInfo(curApp)
	if err != nil {
		return "", false
	}
	candID, candVer, err := bundleInfo(candApp)
	if err != nil || candID != curID || candVer != curVer {
		return "", false
	}
	if !sameFileContent(curExe, resolvedCand) {
		return "", false
	}
	return resolvedCand, true
}

func sameFileContent(a, b string) bool {
	fiA, err := os.Stat(a)
	if err != nil || !fiA.Mode().IsRegular() {
		return false
	}
	fiB, err := os.Stat(b)
	if err != nil || !fiB.Mode().IsRegular() || fiA.Size() != fiB.Size() {
		return false
	}
	hashA, err := fileSHA256(a)
	if err != nil {
		return false
	}
	hashB, err := fileSHA256(b)
	if err != nil {
		return false
	}
	return hashA == hashB
}

func fileSHA256(path string) ([32]byte, error) {
	var zero [32]byte
	f, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, err
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// buildTag 区分同一版本的不同构建：每次打包、安装都换掉整个 .app，可执行文件的 inode 和修改时间一定会变。
func buildTag(st os.FileInfo) string {
	var dev, ino uint64
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		dev, ino = uint64(sys.Dev), sys.Ino
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%d:%d", dev, ino, st.ModTime().UnixNano(), st.Size()))
	return st.ModTime().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(sum[:4])
}

// bundleInfo 从 Info.plist（XML）读包 ID 和版本。
func bundleInfo(app string) (id, version string, err error) {
	b, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if err != nil {
		return "", "", err
	}
	vals := map[string]string{}
	dec := xml.NewDecoder(bytes.NewReader(b))
	var key string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", fmt.Errorf("Info.plist: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		var text string
		switch se.Name.Local {
		case "key", "string":
			if err := dec.DecodeElement(&text, &se); err != nil {
				return "", "", fmt.Errorf("Info.plist: %w", err)
			}
		}
		if se.Name.Local == "key" {
			key = text
		} else if se.Name.Local == "string" && key != "" {
			vals[key], key = text, ""
		} else {
			key = ""
		}
	}
	id, version = vals["CFBundleIdentifier"], vals["CFBundleShortVersionString"]
	if id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
		return "", "", fmt.Errorf("Info.plist: bad CFBundleIdentifier %q", id)
	}
	if version == "" || strings.Contains(version, "/") {
		version = "0"
	}
	return id, version, nil
}

func refName(home string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(home)))
	return hex.EncodeToString(sum[:8])
}

// addRef 登记 home 在用 dir，重写一遍好更新时间（refGrace 从这时算）。
func addRef(dir, home string) error {
	refs := filepath.Join(dir, "refs")
	if err := os.MkdirAll(refs, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(refs, refName(home)), []byte(filepath.Clean(home)+"\n"), 0o600)
}

// Retain 登记 home 在用 exe 所在的受管副本或无头版本目录（常驻进程启动时调用）。
func Retain(exe, home string) error {
	dir := RuntimeDir(exe)
	if dir == "" {
		dir = serverVersionDir(exe, home)
	}
	if dir == "" {
		return nil
	}
	unlock, err := lockDir(filepath.Dir(dir))
	if err != nil {
		return err
	}
	defer unlock()
	return addRef(dir, home)
}

// Collect 回收 own（常驻进程自己的副本目录，RuntimeDir 的结果）所在包 ID 下的副本：
// home 不在 keep 里的副本去掉 home 的登记，没有任何登记、也没有进程从里面运行的删掉。
// own 为空（不在副本里运行）时不做事。返回删掉的目录。
func Collect(own, home string, keep []string) ([]string, error) {
	if own == "" {
		return nil, nil
	}
	return collect(filepath.Dir(own), home, append(keep, own), runningIn, time.Now())
}

// PruneHome 在调用方已确认 home 的常驻进程及终端全部停止后，注销 home 在 bundleID 下已过宽限期的副本登记，
// 并回收没有任何其他 home 登记、也没有进程正在运行的副本。
func PruneHome(bundleID, home string) ([]string, error) {
	if bundleID == "" || bundleID == "." || bundleID == ".." || strings.Contains(bundleID, "/") {
		return nil, fmt.Errorf("invalid bundle id %q", bundleID)
	}
	root := RuntimeRoot()
	if root == "" {
		return nil, nil
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	base := filepath.Join(root, bundleID)
	fi, err := os.Lstat(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("runtime base %s is not a real directory", base)
	}
	return collect(base, home, nil, runningIn, time.Now())
}

func collect(base, home string, keep []string, running func(dirs []string) map[string]bool, now time.Time) ([]string, error) {
	unlock, err := lockDir(base)
	if err != nil {
		return nil, err
	}
	defer unlock()
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	kept := map[string]bool{}
	for _, k := range keep {
		if k != "" {
			kept[filepath.Clean(k)] = true
		}
	}
	// 无头服务端版本目录永远保留 current 符号链接指向的版本，避免安装/交接空档被误删
	serverVersions := isServerVersionsBase(base)
	if serverVersions {
		link := filepath.Join(filepath.Dir(base), "current")
		if info, err := os.Lstat(link); err == nil && info.Mode()&os.ModeSymlink != 0 {
			if cur, err := filepath.EvalSymlinks(link); err == nil && cur != "" {
				kept[filepath.Clean(cur)] = true
			}
		}
	}
	var idle []string
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(base, name)
		// 持锁时不会有人正在克隆或删除，留下的是中途被杀的
		if strings.HasPrefix(name, ".tmp-") || strings.HasPrefix(name, ".trash-") {
			os.RemoveAll(path)
			continue
		}
		if !e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		// 无头版本根下只允许回收带受管标记文件的版本目录，跳过任何陌生目录
		if serverVersions && (!validServerTag(name) || !hasManagedMarker(path)) {
			continue
		}
		if kept[path] {
			// 还要用的补上登记：登记丢了（被手动删、或在别处被去掉）时，别的 home 回收会把它当成没人用
			addRef(path, home)
			continue
		}
		refsDir := filepath.Join(path, "refs")
		if rfi, err := os.Lstat(refsDir); err == nil {
			// refs 不是普通真实目录（例如意外变成软链）时跳过，防止删到目录外
			if !rfi.IsDir() || rfi.Mode()&os.ModeSymlink != 0 {
				continue
			}
			ownRef := filepath.Join(refsDir, refName(home))
			if fi, err := os.Lstat(ownRef); err == nil && fi.Mode().IsRegular() && now.Sub(fi.ModTime()) >= refGrace {
				if err := os.Remove(ownRef); err != nil && !errors.Is(err, os.ErrNotExist) {
					continue
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			continue
		}
		// 删除后重新读取 refs 目录：仍有其他 home 登记、或无法确认时一律保留
		refs, err := os.ReadDir(refsDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) || len(refs) > 0 {
			continue
		}
		idle = append(idle, path)
	}
	if len(idle) == 0 {
		return nil, nil
	}
	busy := running(idle)
	var removed []string
	for _, path := range idle {
		if busy[path] {
			continue
		}
		// 先改名再删：删到一半失败，剩下的也不会被当成完整的副本复用
		trash := filepath.Join(base, fmt.Sprintf(".trash-%d-%s", os.Getpid(), filepath.Base(path)))
		if err := os.Rename(path, trash); err != nil {
			continue
		}
		os.RemoveAll(trash)
		removed = append(removed, path)
	}
	return removed, nil
}

func lockDir(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
