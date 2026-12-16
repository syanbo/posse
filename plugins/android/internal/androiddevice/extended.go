package androiddevice

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// VolumeState 描述设备媒体音量的当前值与范围。
type VolumeState struct {
	Current int `json:"current"`
	Min     int `json:"min"`
	Max     int `json:"max"`
}

// DeviceDetails 描述设备基础硬件、系统与电量信息。
type DeviceDetails struct {
	Serial         string `json:"serial"`
	HardwareSerial string `json:"hardwareSerial,omitempty"`
	Manufacturer   string `json:"manufacturer,omitempty"`
	Model          string `json:"model,omitempty"`
	MarketName     string `json:"marketName,omitempty"`
	OSVersion      string `json:"osVersion,omitempty"`
	SDKVersion     string `json:"sdkVersion,omitempty"`
	ABI            string `json:"abi,omitempty"`
	ScreenWidth    int    `json:"screenWidth,omitempty"`
	ScreenHeight   int    `json:"screenHeight,omitempty"`
	BatteryLevel   int    `json:"batteryLevel,omitempty"`
	BatteryStatus  string `json:"batteryStatus,omitempty"`
}

// NetworkInfo 描述设备当前无线网络和代理摘要。
type NetworkInfo struct {
	SSID      string `json:"ssid,omitempty"`
	IPv4      string `json:"ipv4,omitempty"`
	ProxyHost string `json:"proxyHost,omitempty"`
	ProxyPort string `json:"proxyPort,omitempty"`
	Airplane  bool   `json:"airplane,omitempty"`
}

// FileEntryRich 包含完整元数据（大小与修改时间）的设备文件项。
type FileEntryRich struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Directory bool   `json:"isDir"`
	Size      int64  `json:"size"`
	ModTime   int64  `json:"modTime"`
}

// ConflictPolicy 定义文件上传同名冲突策略。
type ConflictPolicy string

const (
	ConflictError     ConflictPolicy = "error"
	ConflictSkip      ConflictPolicy = "skip"
	ConflictOverwrite ConflictPolicy = "overwrite"
	ConflictKeepBoth  ConflictPolicy = "keep_both"
)

var (
	reVolCurrent = regexp.MustCompile(`volume is (\d+)`)
	reVolRange   = regexp.MustCompile(`range \[(\d+)\.\.(\d+)\]`)
)

// MediaVolume 读取设备媒体音频流（stream 3）的当前音量与范围。
func (d Device) MediaVolume(ctx context.Context) (VolumeState, error) {
	out, err := d.run(ctx, "shell", "cmd", "media_session", "volume", "--stream", "3", "--get")
	if err != nil {
		out, err = d.run(ctx, "shell", "media", "volume", "--stream", "3", "--get")
		if err != nil {
			return VolumeState{}, err
		}
	}
	return parseMediaVolume(out)
}

func parseMediaVolume(out string) (VolumeState, error) {
	mc := reVolCurrent.FindStringSubmatch(out)
	mr := reVolRange.FindStringSubmatch(out)
	if len(mc) < 2 || len(mr) < 3 {
		return VolumeState{}, errors.New("could not read Android media volume")
	}
	cur, err1 := strconv.Atoi(mc[1])
	lo, err2 := strconv.Atoi(mr[1])
	hi, err3 := strconv.Atoi(mr[2])
	if err1 != nil || err2 != nil || err3 != nil || hi <= 0 {
		return VolumeState{}, errors.New("invalid Android media volume range")
	}
	return VolumeState{Current: cur, Min: lo, Max: hi}, nil
}

// SetMediaVolume 设置设备媒体音频流音量（范围会被钳制到 [0, max]）。
func (d Device) SetMediaVolume(ctx context.Context, level int) (VolumeState, error) {
	if level < 0 {
		level = 0
	}
	if _, err := d.run(ctx, "shell", "cmd", "media_session", "volume", "--stream", "3", "--set", strconv.Itoa(level)); err != nil {
		if _, err2 := d.run(ctx, "shell", "media", "volume", "--stream", "3", "--set", strconv.Itoa(level)); err2 != nil {
			return VolumeState{}, err
		}
	}
	return d.MediaVolume(ctx)
}

// HardwareSerial 读取稳定的设备硬件序列号（用于归并同一物理设备的 USB 与 Wi-Fi 通道）。
func (d Device) HardwareSerial(ctx context.Context) (string, error) {
	out, err := d.run(ctx, "shell", "getprop", "ro.serialno")
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(out)
	if s == "" || strings.EqualFold(s, "unknown") {
		out2, err2 := d.run(ctx, "shell", "settings", "get", "secure", "android_id")
		if err2 == nil {
			s = strings.TrimSpace(out2)
		}
	}
	if s == "" || strings.EqualFold(s, "null") || strings.EqualFold(s, "unknown") {
		return "", errors.New("stable Android device serial unavailable")
	}
	return s, nil
}

// Details 读取设备系统属性、分辨率和电量摘要。
func (d Device) Details(ctx context.Context) (DeviceDetails, error) {
	const script = `printf 'sn=%s\nmf=%s\nmd=%s\nmk=%s\nmk2=%s\nver=%s\nsdk=%s\nabi=%s\n' "$(getprop ro.serialno)" "$(getprop ro.product.manufacturer)" "$(getprop ro.product.model)" "$(getprop ro.product.marketname)" "$(getprop ro.config.marketing_name)" "$(getprop ro.build.version.release)" "$(getprop ro.build.version.sdk)" "$(getprop ro.product.cpu.abi)"`
	out, err := d.run(ctx, "shell", "sh", "-c", quote(script))
	if err != nil {
		return DeviceDetails{}, err
	}
	info := DeviceDetails{Serial: d.Serial, BatteryLevel: -1}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "sn":
			if !strings.EqualFold(v, "unknown") {
				info.HardwareSerial = v
			}
		case "mf":
			info.Manufacturer = v
		case "md":
			info.Model = v
		case "mk", "mk2":
			if info.MarketName == "" && v != "" {
				info.MarketName = v
			}
		case "ver":
			info.OSVersion = v
		case "sdk":
			info.SDKVersion = v
		case "abi":
			info.ABI = v
		}
	}
	if w, h, err := d.DisplaySize(ctx); err == nil {
		info.ScreenWidth, info.ScreenHeight = w, h
	}
	if bat, err := d.run(ctx, "shell", "dumpsys", "battery"); err == nil {
		for _, line := range strings.Split(bat, "\n") {
			s := strings.TrimSpace(line)
			if v, ok := strings.CutPrefix(s, "level:"); ok {
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
					info.BatteryLevel = n
				}
			} else if v, ok := strings.CutPrefix(s, "status:"); ok {
				switch strings.TrimSpace(v) {
				case "2":
					info.BatteryStatus = "charging"
				case "3":
					info.BatteryStatus = "discharging"
				case "5":
					info.BatteryStatus = "full"
				}
			}
		}
	}
	return info, nil
}

// NetworkStatus 读取设备当前 Wi-Fi SSID、IPv4 地址、飞行模式及 Wi-Fi 代理状态。
func (d Device) NetworkStatus(ctx context.Context) (NetworkInfo, error) {
	info := NetworkInfo{}
	if wp, err := d.Proxy(ctx); err == nil {
		info.SSID = wp.SSID
		info.ProxyHost = wp.Host
		info.ProxyPort = wp.Port
	}
	if out, err := d.run(ctx, "shell", "ip", "-4", "-o", "addr", "show", "wlan0"); err == nil {
		for _, f := range strings.Fields(out) {
			if ip, _, ok := strings.Cut(f, "/"); ok && strings.Count(ip, ".") == 3 {
				info.IPv4 = ip
				break
			}
		}
	}
	if out, err := d.run(ctx, "shell", "settings", "get", "global", "airplane_mode_on"); err == nil {
		info.Airplane = strings.TrimSpace(out) == "1"
	}
	return info, nil
}

// Crashes 读取最近的 Android 崩溃缓冲区日志。
func (d Device) Crashes(ctx context.Context, lines int) (string, error) {
	if lines <= 0 || lines > 500 {
		lines = 120
	}
	return d.run(ctx, "shell", "logcat", "-b", "crash", "-d", "-v", "threadtime", "-t", strconv.Itoa(lines))
}

// ClearAppData 清除应用数据与缓存（pm clear）。
func (d Device) ClearAppData(ctx context.Context, pkg string) error {
	pkg = strings.TrimSpace(pkg)
	if !validPackageName(pkg) {
		return errors.New("invalid Android package name")
	}
	out, err := d.run(ctx, "shell", "pm", "clear", pkg)
	if err != nil {
		return err
	}
	if !strings.Contains(strings.ToLower(out), "success") {
		return fmt.Errorf("clear app data failed: %s", strings.TrimSpace(out))
	}
	return nil
}

// UninstallApp 卸载指定包名的第三方应用。
func (d Device) UninstallApp(ctx context.Context, pkg string) error {
	pkg = strings.TrimSpace(pkg)
	if !validPackageName(pkg) {
		return errors.New("invalid Android package name")
	}
	out, err := d.run(ctx, "uninstall", pkg)
	if err != nil {
		return err
	}
	if !strings.Contains(strings.ToLower(out), "success") {
		return fmt.Errorf("uninstall failed: %s", strings.TrimSpace(out))
	}
	return nil
}

func validPackageName(pkg string) bool {
	if pkg == "" || len(pkg) > 200 || !strings.Contains(pkg, ".") {
		return false
	}
	for _, r := range pkg {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// FilesRich 返回包含文件大小和修改时间的单层目录列表。
func (d Device) FilesRich(ctx context.Context, dir string) ([]FileEntryRich, error) {
	if !validPath(dir) {
		return nil, errors.New("invalid Android file path")
	}
	const list = `cd "$1" && [ -r . ] || exit 1; count=0; for f in ./* ./.[!.]* ./..?*; do if [ -d "$f" ]; then t=d; elif [ -f "$f" ]; then t=f; else continue; fi; count=$((count+1)); [ "$count" -le 10000 ] || exit 2; sz=$(stat -c '%s' "$f" 2>/dev/null || echo 0); mt=$(stat -c '%Y' "$f" 2>/dev/null || echo 0); printf '%s\t%s\t%s\t%s\000' "$t" "$sz" "$mt" "${f#./}"; done`
	out, err := d.run(ctx, "shell", "sh", "-c", quote(list), "_", quote(dir))
	if err != nil {
		// 部分极老 ROM 没有 stat 时退化到基础 Files()
		basic, ferr := d.Files(ctx, dir)
		if ferr != nil {
			return nil, err
		}
		res := make([]FileEntryRich, 0, len(basic))
		for _, e := range basic {
			res = append(res, FileEntryRich{
				Name:      e.Name,
				Path:      joinRemote(dir, e.Name),
				Directory: e.Directory,
			})
		}
		return res, nil
	}
	var entries []FileEntryRich
	for _, rec := range strings.Split(out, "\x00") {
		if rec == "" || !utf8.ValidString(rec) {
			continue
		}
		parts := strings.SplitN(rec, "\t", 4)
		if len(parts) != 4 || (parts[0] != "d" && parts[0] != "f") {
			continue
		}
		name := parts[3]
		if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			continue
		}
		sz, _ := strconv.ParseInt(parts[1], 10, 64)
		mt, _ := strconv.ParseInt(parts[2], 10, 64)
		entries = append(entries, FileEntryRich{
			Name:      name,
			Path:      joinRemote(dir, name),
			Directory: parts[0] == "d",
			Size:      sz,
			ModTime:   mt,
		})
	}
	slices.SortFunc(entries, func(a, b FileEntryRich) int {
		if a.Directory != b.Directory {
			if a.Directory {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return entries, nil
}

func joinRemote(dir, name string) string {
	if dir == "/" {
		return "/" + name
	}
	return strings.TrimRight(dir, "/") + "/" + name
}

// Mkdir 在设备上创建目录。
func (d Device) Mkdir(ctx context.Context, dir string) error {
	return d.EnsureDir(ctx, dir)
}

// RemovePath 删除设备上的文件或目录（禁止删根目录及系统保护根路径）。
func (d Device) RemovePath(ctx context.Context, target string) error {
	switch target {
	case "/", "/sdcard", "/storage", "/storage/emulated", "/storage/emulated/0",
		"/storage/self", "/storage/self/primary", "/mnt/sdcard":
		return errors.New("refusing to delete protected Android path")
	}
	if !validPath(target) {
		return errors.New("refusing to delete protected Android path")
	}
	_, err := d.run(ctx, "shell", "rm", "-rf", quote(target))
	return err
}

// RenamePath 重命名或移动同一设备上的文件/目录。
func (d Device) RenamePath(ctx context.Context, src, dst string) error {
	if !validPath(src) || !validPath(dst) || src == "/" || dst == "/" {
		return errors.New("invalid Android rename path")
	}
	const script = `if [ -e "$2" ]; then echo exists; exit 0; fi; mv "$1" "$2" && echo ok`
	out, err := d.run(ctx, "shell", "sh", "-c", quote(script), "_", quote(src), quote(dst))
	if err != nil {
		return err
	}
	switch strings.TrimSpace(out) {
	case "ok":
		return nil
	case "exists":
		return errors.New("destination path already exists on Android")
	default:
		return errors.New("Android rename failed")
	}
}

// CopyPath 在设备内部复制文件或目录。
func (d Device) CopyPath(ctx context.Context, src, dst string) error {
	if !validPath(src) || !validPath(dst) || src == "/" || dst == "/" {
		return errors.New("invalid Android copy path")
	}
	const script = `if [ -e "$2" ]; then echo exists; exit 0; fi; cp -r "$1" "$2" && echo ok`
	out, err := d.run(ctx, "shell", "sh", "-c", quote(script), "_", quote(src), quote(dst))
	if err != nil {
		return err
	}
	switch strings.TrimSpace(out) {
	case "ok":
		return nil
	case "exists":
		return errors.New("destination path already exists on Android")
	default:
		return errors.New("Android copy failed")
	}
}

// ReadFileHead 读取设备文本文件开头片段（上限 256 KiB），用于诊断/预览。
func (d Device) ReadFileHead(ctx context.Context, remote string, maxBytes int) ([]byte, error) {
	if !validPath(remote) || remote == "/" {
		return nil, errors.New("invalid Android file path")
	}
	if maxBytes <= 0 || maxBytes > 256*1024 {
		maxBytes = 64 * 1024
	}
	out, err := d.run(ctx, "shell", "head", "-c", strconv.Itoa(maxBytes), quote(remote))
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// FindFiles 按名称关键字在设备目录中查找文件（最多返回 200 条）。
func (d Device) FindFiles(ctx context.Context, root, query string) ([]string, error) {
	if !validPath(root) {
		return nil, errors.New("invalid Android search root")
	}
	query = strings.TrimSpace(query)
	if query == "" || strings.ContainsAny(query, "\x00\n\r") {
		return nil, errors.New("invalid file search query")
	}
	const script = `find "$1" -maxdepth 6 -iname "*$2*" 2>/dev/null | head -n 200`
	out, err := d.run(ctx, "shell", "sh", "-c", quote(script), "_", quote(root), quote(query))
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && validPath(line) {
			paths = append(paths, line)
		}
	}
	return paths, nil
}

// UploadWithPolicy 上传单个本地文件或递归上传本地目录，支持冲突策略与逐文件进度回调；
// 单文件上传时返回设备上的实际落盘路径（如 keep_both 自动重命名后的路径）。
func (d Device) UploadWithPolicy(ctx context.Context, source, dir string, policy ConflictPolicy, onProgress func(done, total int, name string)) (string, error) {
	info, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(source) || !validPath(dir) {
		return "", errors.New("invalid Android upload path")
	}
	if policy == "" {
		policy = ConflictKeepBoth
	}
	if info.Mode().IsRegular() {
		if onProgress != nil {
			onProgress(0, 1, filepath.Base(source))
		}
		finalPath, err := d.uploadSinglePolicy(ctx, source, dir, policy)
		if err != nil {
			return "", err
		}
		if onProgress != nil {
			onProgress(1, 1, filepath.Base(source))
		}
		return finalPath, nil
	}
	if !info.IsDir() {
		return "", errors.New("unsupported local upload entry")
	}
	type item struct {
		localPath string
		remoteDir string
		relName   string
	}
	rootName := filepath.Base(source)
	var files []item
	err = filepath.WalkDir(source, func(p string, de fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if de.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(source, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		targetDir := path.Join(dir, rootName, path.Dir(relSlash))
		files = append(files, item{localPath: p, remoteDir: targetDir, relName: relSlash})
		return nil
	})
	if err != nil {
		return "", err
	}
	rootTarget := joinRemote(dir, rootName)
	if len(files) == 0 {
		return rootTarget, d.EnsureDir(ctx, rootTarget)
	}
	madeDirs := map[string]bool{}
	for i, it := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !madeDirs[it.remoteDir] {
			if err := d.EnsureDir(ctx, it.remoteDir); err != nil {
				return "", err
			}
			madeDirs[it.remoteDir] = true
		}
		if onProgress != nil {
			onProgress(i, len(files), it.relName)
		}
		if _, err := d.uploadSinglePolicy(ctx, it.localPath, it.remoteDir, policy); err != nil {
			return "", err
		}
	}
	if onProgress != nil {
		onProgress(len(files), len(files), rootName)
	}
	return rootTarget, nil
}

func (d Device) uploadSinglePolicy(ctx context.Context, source, dir string, policy ConflictPolicy) (string, error) {
	base := filepath.Base(source)
	target := joinRemote(dir, base)
	if policy == ConflictError {
		return target, d.Upload(ctx, source, dir)
	}
	if !validPath(target) {
		return "", errors.New("invalid Android upload path")
	}
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	tmp := joinRemote(dir, fmt.Sprintf(".posse-%x.part", id))
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = d.run(clean, "shell", "rm", "-f", quote(tmp))
	}()
	if _, err := d.run(ctx, "push", source, tmp); err != nil {
		return "", err
	}
	switch policy {
	case ConflictOverwrite:
		_, err := d.run(ctx, "shell", "mv", "-f", quote(tmp), quote(target))
		return target, err
	case ConflictSkip:
		const finish = `if [ -e "$2" ] || [ -L "$2" ]; then rm -f "$1"; echo skipped; else mv "$1" "$2" && echo moved; fi`
		out, err := d.run(ctx, "shell", "sh", "-c", quote(finish), "_", quote(tmp), quote(target))
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(out) != "moved" && strings.TrimSpace(out) != "skipped" {
			return "", errors.New("Android did not confirm upload")
		}
		return target, nil
	default: // ConflictKeepBoth
		ext := path.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		const finish = `t="$2"; if [ -e "$t" ] || [ -L "$t" ]; then i=1; while [ -e "$3/$4 ($i)$5" ] || [ -L "$3/$4 ($i)$5" ]; do i=$((i+1)); [ "$i" -le 999 ] || exit 1; done; t="$3/$4 ($i)$5"; fi; mv "$1" "$t" && printf 'moved\n%s\n' "$t"`
		out, err := d.run(ctx, "shell", "sh", "-c", quote(finish), "_", quote(tmp), quote(target), quote(dir), quote(stem), quote(ext))
		if err != nil {
			return "", err
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) < 2 || strings.TrimSpace(lines[0]) != "moved" {
			return "", errors.New("Android did not confirm upload")
		}
		finalTarget := strings.TrimSpace(lines[1])
		if !validPath(finalTarget) {
			return target, nil
		}
		return finalTarget, nil
	}
}
