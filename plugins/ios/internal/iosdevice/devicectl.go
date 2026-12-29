package iosdevice

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxIPAEntries    = 50000
	maxIPATotalBytes = 4 << 30 // 4 GiB 解压上限，防范 Zip Bomb
)

// DefaultDevicectlPath 指向系统 CoreDevice 自带的 devicectl（避免依赖特定 Xcode 路径）。
const DefaultDevicectlPath = "/Library/Developer/PrivateFrameworks/CoreDevice.framework/Versions/A/Resources/bin/devicectl"

// Device 表示一台经 USB 连接的 iOS 物理真机。
type Device struct {
	UDID                string `json:"udid"`
	CoreDeviceID        string `json:"coreDeviceId,omitempty"`
	Name                string `json:"name"`
	MarketingName       string `json:"marketingName,omitempty"`
	ProductType         string `json:"productType,omitempty"`
	OSVersion           string `json:"osVersion,omitempty"`
	Transport           string `json:"transport,omitempty"`
	PairingState        string `json:"pairingState,omitempty"`
	DeveloperModeStatus string `json:"developerModeStatus,omitempty"`
	DDIAvailable        bool   `json:"ddiAvailable,omitempty"`
	BootState           string `json:"bootState,omitempty"`
}

func (d Device) DisplayName() string {
	if d.MarketingName != "" && d.Name != "" && !strings.EqualFold(d.MarketingName, d.Name) {
		return d.Name + " (" + d.MarketingName + ")"
	}
	return cmp.Or(d.Name, d.MarketingName, d.UDID)
}

// AppInfo 描述物理 iPhone 上已安装的应用及其沙盒可访问性。
type AppInfo struct {
	BundleID            string `json:"bundleId"`
	Name                string `json:"name,omitempty"`
	Version             string `json:"version,omitempty"`
	System              bool   `json:"system,omitempty"`
	BuiltByDeveloper    bool   `json:"builtByDeveloper,omitempty"`
	ContainerAccessible bool   `json:"containerAccessible,omitempty"`
	Removable           bool   `json:"removable,omitempty"`
	URL                 string `json:"url,omitempty"`
}

// FileEntry 表示真机系统崩溃日志或开发签名应用沙盒内的单个文件/目录。
type FileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
}

// LockState 表示真机只读锁屏状态。
type LockState struct {
	PasscodeRequired  bool `json:"passcodeRequired"`
	UnlockedSinceBoot bool `json:"unlockedSinceBoot"`
}

// Client 封装系统 devicectl 的真机管理命令。
type Client struct {
	DevicectlPath string
}

func NewClient(devicectlPath string) Client {
	p := strings.TrimSpace(devicectlPath)
	if p == "" {
		if _, err := os.Stat(DefaultDevicectlPath); err == nil {
			p = DefaultDevicectlPath
		}
	}
	return Client{DevicectlPath: p}
}

func (c Client) runJSON(ctx context.Context, args ...string) ([]byte, error) {
	bin := c.DevicectlPath
	if bin == "" {
		if _, err := os.Stat(DefaultDevicectlPath); err == nil {
			bin = DefaultDevicectlPath
		}
	}
	var cmd *exec.Cmd
	tmpFile, err := os.CreateTemp("", "posse-devicectl-*.json")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	fullArgs := buildDevicectlArgs(args, tmpPath)
	if bin != "" {
		cmd = exec.CommandContext(ctx, bin, fullArgs...)
	} else {
		cmd = exec.CommandContext(ctx, "xcrun", append([]string{"devicectl"}, fullArgs...)...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	data, _ := os.ReadFile(tmpPath)
	if runErr != nil {
		if msg := parseDevicectlError(data); msg != "" {
			return data, errors.New(msg)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return data, fmt.Errorf("devicectl %s: %s", strings.Join(args[:min(len(args), 3)], " "), msg)
		}
		return data, fmt.Errorf("devicectl %s: %w", strings.Join(args[:min(len(args), 3)], " "), runErr)
	}
	return data, nil
}

func parseDevicectlError(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var env struct {
		Error struct {
			Domain   string `json:"domain"`
			Code     int    `json:"code"`
			UserInfo struct {
				NSLocalizedDescription struct {
					String string `json:"string"`
				} `json:"NSLocalizedDescription"`
				NSLocalizedFailureReason struct {
					String string `json:"string"`
				} `json:"NSLocalizedFailureReason"`
			} `json:"userInfo"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return ""
	}
	if s := strings.TrimSpace(env.Error.UserInfo.NSLocalizedDescription.String); s != "" {
		return s
	}
	if s := strings.TrimSpace(env.Error.UserInfo.NSLocalizedFailureReason.String); s != "" {
		return s
	}
	return ""
}

// ListUSBDevices 返回当前通过 USB 有线连接的物理 iOS 设备（过滤模拟器、Wi-Fi 与离线历史记录）。
func (c Client) ListUSBDevices(ctx context.Context) ([]Device, error) {
	raw, err := c.runJSON(ctx, "list", "devices")
	if err != nil {
		return nil, err
	}
	return parseDevicectlUSBDevices(raw)
}

func parseDevicectlUSBDevices(raw []byte) ([]Device, error) {
	var payload struct {
		Result struct {
			Devices []struct {
				Identifier           string `json:"identifier"`
				ConnectionProperties struct {
					TransportType string `json:"transportType"`
					PairingState  string `json:"pairingState"`
				} `json:"connectionProperties"`
				DeviceProperties struct {
					Name                string `json:"name"`
					OSVersionNumber     string `json:"osVersionNumber"`
					DeveloperModeStatus string `json:"developerModeStatus"`
					DDIServices         bool   `json:"ddiServicesAvailable"`
					BootState           string `json:"bootState"`
					Provider            string `json:"provider"`
				} `json:"deviceProperties"`
				HardwareProperties struct {
					UDID          string `json:"udid"`
					MarketingName string `json:"marketingName"`
					ProductType   string `json:"productType"`
					Platform      string `json:"platform"`
				} `json:"hardwareProperties"`
			} `json:"devices"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse devicectl devices: %w", err)
	}
	var out []Device
	for _, d := range payload.Result.Devices {
		if !strings.EqualFold(d.HardwareProperties.Platform, "iOS") {
			continue
		}
		if d.DeviceProperties.Provider != "" {
			continue // CoreSimulator 等虚拟设备由 iossim 负责
		}
		if !strings.EqualFold(d.ConnectionProperties.TransportType, "wired") {
			continue // M2 专注 USB 有线真机
		}
		udid := strings.TrimSpace(d.HardwareProperties.UDID)
		if udid == "" {
			continue
		}
		out = append(out, Device{
			UDID:                udid,
			CoreDeviceID:        d.Identifier,
			Name:                d.DeviceProperties.Name,
			MarketingName:       d.HardwareProperties.MarketingName,
			ProductType:         d.HardwareProperties.ProductType,
			OSVersion:           d.DeviceProperties.OSVersionNumber,
			Transport:           d.ConnectionProperties.TransportType,
			PairingState:        d.ConnectionProperties.PairingState,
			DeveloperModeStatus: d.DeviceProperties.DeveloperModeStatus,
			DDIAvailable:        d.DeviceProperties.DDIServices,
			BootState:           d.DeviceProperties.BootState,
		})
	}
	slices.SortStableFunc(out, func(a, b Device) int {
		if c := cmp.Compare(a.DisplayName(), b.DisplayName()); c != 0 {
			return c
		}
		return cmp.Compare(a.UDID, b.UDID)
	})
	return out, nil
}

// ListApps 列出物理 iPhone 上已安装的应用。
func (c Client) ListApps(ctx context.Context, udid string) ([]AppInfo, error) {
	raw, err := c.runJSON(ctx, "device", "info", "apps", "--device", udid)
	if err != nil {
		return nil, err
	}
	return parseDevicectlPhysicalApps(raw)
}

func parseDevicectlPhysicalApps(raw []byte) ([]AppInfo, error) {
	var payload struct {
		Result struct {
			Apps []struct {
				BundleIdentifier    string `json:"bundleIdentifier"`
				Name                string `json:"name"`
				Version             string `json:"version"`
				Hidden              bool   `json:"hidden"`
				InternalApp         bool   `json:"internalApp"`
				DefaultApp          bool   `json:"defaultApp"`
				BuiltByDeveloper    bool   `json:"builtByDeveloper"`
				ContainerAccessible bool   `json:"containerAccessible"`
				Removable           bool   `json:"removable"`
				URL                 string `json:"url"`
			} `json:"apps"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse devicectl apps: %w", err)
	}
	out := make([]AppInfo, 0, len(payload.Result.Apps))
	for _, a := range payload.Result.Apps {
		if a.BundleIdentifier == "" || a.Hidden {
			continue
		}
		out = append(out, AppInfo{
			BundleID:            a.BundleIdentifier,
			Name:                a.Name,
			Version:             a.Version,
			System:              a.InternalApp || a.DefaultApp,
			BuiltByDeveloper:    a.BuiltByDeveloper,
			ContainerAccessible: a.ContainerAccessible,
			Removable:           a.Removable,
			URL:                 a.URL,
		})
	}
	slices.SortStableFunc(out, func(a, b AppInfo) int {
		if a.System != b.System {
			if !a.System {
				return -1
			}
			return 1
		}
		if a.BuiltByDeveloper != b.BuiltByDeveloper {
			if a.BuiltByDeveloper {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.BundleID, b.BundleID)
	})
	return out, nil
}

// InstallApp 安装 .app 目录包或 .ipa 归档包（自动安全解压 Payload/*.app 到临时目录后安装）。
func (c Client) InstallApp(ctx context.Context, udid, pkgPath string) error {
	if err := validateNoLeadingDash("udid", udid); err != nil {
		return err
	}
	if err := validateNoLeadingDash("package path", pkgPath); err != nil {
		return err
	}
	installPath := pkgPath
	if strings.EqualFold(filepath.Ext(pkgPath), ".ipa") {
		appDir, cleanup, err := extractIPA(pkgPath)
		if err != nil {
			return err
		}
		defer cleanup()
		installPath = appDir
	}
	_, err := c.runJSON(ctx, "device", "install", "app", "--device", udid, installPath)
	return err
}

func validateNoLeadingDash(field, val string) error {
	v := strings.TrimSpace(val)
	if v == "" {
		return fmt.Errorf("%s is required", field)
	}
	if strings.HasPrefix(v, "-") {
		return fmt.Errorf("invalid %s %q: must not start with '-'", field, val)
	}
	return nil
}

// buildDevicectlArgs 将 -q 与 -j <tmpPath> 始终放置在 "--" 分隔符之前，确保应用启动参数不会被 devicectl 解析。
func buildDevicectlArgs(args []string, jsonOutPath string) []string {
	sep := slices.Index(args, "--")
	full := make([]string, 0, len(args)+3)
	full = append(full, "-q")
	if sep >= 0 {
		full = append(full, args[:sep]...)
		full = append(full, "-j", jsonOutPath)
		full = append(full, args[sep:]...)
		return full
	}
	full = append(full, args...)
	full = append(full, "-j", jsonOutPath)
	return full
}

func isWithinDir(target, dir string) bool {
	cleanDir := filepath.Clean(dir)
	cleanTarget := filepath.Clean(target)
	if cleanTarget == cleanDir {
		return true
	}
	return strings.HasPrefix(cleanTarget, cleanDir+string(os.PathSeparator))
}

func verifyAncestorRealPath(target, realRoot string) error {
	cur := filepath.Clean(target)
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				return rerr
			}
			if !isWithinDir(resolved, realRoot) {
				return fmt.Errorf("path %q resolves outside extraction root", target)
			}
			return nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return fmt.Errorf("cannot resolve ancestor for %q", target)
		}
		cur = parent
	}
}

func extractIPA(ipaPath string) (appPath string, cleanup func(), err error) {
	zr, err := zip.OpenReader(ipaPath)
	if err != nil {
		return "", nil, fmt.Errorf("open ipa: %w", err)
	}
	defer zr.Close()
	if len(zr.File) > maxIPAEntries {
		return "", nil, fmt.Errorf("ipa archive contains too many entries (%d > %d)", len(zr.File), maxIPAEntries)
	}

	tmpDir, err := os.MkdirTemp("", "posse-ipa-*")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { _ = os.RemoveAll(tmpDir) }
	cleanRoot := filepath.Clean(tmpDir)
	realRoot, err := filepath.EvalSymlinks(tmpDir)
	if err != nil {
		cleanup()
		return "", nil, err
	}

	var foundApp string
	var totalBytes int64
	for _, f := range zr.File {
		rel := filepath.Clean(f.Name)
		if rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			cleanup()
			return "", nil, fmt.Errorf("unsafe ipa entry path %q", f.Name)
		}
		dst := filepath.Join(cleanRoot, rel)
		if !isWithinDir(dst, cleanRoot) || dst == cleanRoot {
			cleanup()
			return "", nil, fmt.Errorf("unsafe ipa target %q", f.Name)
		}
		if err := verifyAncestorRealPath(dst, realRoot); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("unsafe ipa target %q: %w", f.Name, err)
		}
		if foundApp == "" {
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) >= 2 && parts[0] == "Payload" && strings.HasSuffix(strings.ToLower(parts[1]), ".app") &&
				(len(parts) > 2 || (f.FileInfo().IsDir() && f.Mode()&os.ModeSymlink == 0)) {
				foundApp = filepath.Join(cleanRoot, "Payload", parts[1])
			}
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				cleanup()
				return "", nil, err
			}
			if resolved, rerr := filepath.EvalSymlinks(dst); rerr != nil || !isWithinDir(resolved, realRoot) {
				cleanup()
				return "", nil, fmt.Errorf("unsafe ipa directory %q", f.Name)
			}
			continue
		}
		parentDir := filepath.Dir(dst)
		if err := os.MkdirAll(parentDir, 0o755); err != nil {
			cleanup()
			return "", nil, err
		}
		resolvedParent, rerr := filepath.EvalSymlinks(parentDir)
		if rerr != nil || !isWithinDir(resolvedParent, realRoot) {
			cleanup()
			return "", nil, fmt.Errorf("unsafe ipa parent directory %q", f.Name)
		}
		if info, lerr := os.Lstat(dst); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			cleanup()
			return "", nil, fmt.Errorf("refusing to overwrite symlink %q", f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			rc, err := f.Open()
			if err != nil {
				cleanup()
				return "", nil, err
			}
			linkBytes, rerr := io.ReadAll(io.LimitReader(rc, maxIPASymlinkBytes+1))
			_ = rc.Close()
			if rerr != nil {
				cleanup()
				return "", nil, rerr
			}
			if len(linkBytes) > maxIPASymlinkBytes {
				cleanup()
				return "", nil, fmt.Errorf("ipa symlink %q target exceeds %d bytes", f.Name, maxIPASymlinkBytes)
			}
			target := string(linkBytes)
			if err := resolveIPASymlinkInsideRoot(realRoot, resolvedParent, target, f.Name); err != nil {
				cleanup()
				return "", nil, err
			}
			if err := os.Symlink(target, dst); err != nil {
				cleanup()
				return "", nil, err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			cleanup()
			return "", nil, err
		}
		mode := fs.FileMode(0o644)
		if f.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			cleanup()
			return "", nil, err
		}
		remaining := maxIPATotalBytes - totalBytes
		n, cerr := io.Copy(out, io.LimitReader(rc, remaining+1))
		_ = rc.Close()
		if werr := out.Close(); cerr == nil {
			cerr = werr
		}
		if cerr != nil {
			cleanup()
			return "", nil, cerr
		}
		if n > remaining {
			cleanup()
			return "", nil, fmt.Errorf("ipa archive exceeds maximum extracted size (%d bytes)", maxIPATotalBytes)
		}
		totalBytes += n
	}
	if foundApp == "" {
		cleanup()
		return "", nil, errors.New("ipa archive does not contain Payload/*.app")
	}
	payloadDir := filepath.Join(cleanRoot, "Payload")
	if info, lerr := os.Lstat(payloadDir); lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		cleanup()
		return "", nil, errors.New("ipa Payload entry must be a real directory")
	}
	if info, lerr := os.Lstat(foundApp); lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		cleanup()
		return "", nil, errors.New("ipa Payload/*.app entry must be a real directory")
	}
	realApp, err := filepath.EvalSymlinks(foundApp)
	if err != nil || realApp != filepath.Join(realRoot, "Payload", filepath.Base(foundApp)) {
		cleanup()
		return "", nil, errors.New("ipa Payload/*.app resolved outside Payload")
	}
	if err := verifyExtractedIPASymlinks(realRoot); err != nil {
		cleanup()
		return "", nil, err
	}
	if err := verifyExtractedIPASymlinks(realApp); err != nil {
		cleanup()
		return "", nil, err
	}
	return foundApp, cleanup, nil
}

const maxIPASymlinkBytes = 4096

func isUnsafeIPASymlinkTarget(s string) bool {
	return s == "" || strings.ContainsRune(s, 0) || filepath.IsAbs(s) || filepath.VolumeName(s) != "" ||
		strings.HasPrefix(s, "/") || strings.HasPrefix(s, "\\")
}

// resolveIPASymlinkInsideRoot 按 POSIX 逐段解析 IPA 内相对符号链接目标，防止 up/.. 词法折叠与多层链式逃逸。
func resolveIPASymlinkInsideRoot(realRoot, startDir, target, rawName string) error {
	if isUnsafeIPASymlinkTarget(target) {
		return fmt.Errorf("unsafe ipa symlink target %q in %q", target, rawName)
	}
	if !isWithinDir(startDir, realRoot) {
		return fmt.Errorf("unsafe ipa symlink escape %q -> %q", rawName, target)
	}
	const maxSymlinkHops = 40
	cur := startDir
	hops := 0
	queue := strings.Split(filepath.ToSlash(target), "/")
	for len(queue) > 0 {
		seg := queue[0]
		queue = queue[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if cur == realRoot {
				return fmt.Errorf("unsafe ipa symlink escape %q -> %q", rawName, target)
			}
			cur = filepath.Dir(cur)
			if !isWithinDir(cur, realRoot) {
				return fmt.Errorf("unsafe ipa symlink escape %q -> %q", rawName, target)
			}
			continue
		}
		next := filepath.Join(cur, seg)
		fi, err := os.Lstat(next)
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return fmt.Errorf("unsafe ipa symlink chain in %q", rawName)
			}
			subTarget, rerr := os.Readlink(next)
			if rerr != nil || isUnsafeIPASymlinkTarget(subTarget) {
				return fmt.Errorf("unsafe ipa symlink reference in %q", rawName)
			}
			subSegs := strings.Split(filepath.ToSlash(subTarget), "/")
			nextQueue := make([]string, 0, len(subSegs)+len(queue))
			nextQueue = append(nextQueue, subSegs...)
			nextQueue = append(nextQueue, queue...)
			queue = nextQueue
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("unsafe ipa symlink %q: %w", rawName, err)
		}
		cur = next
	}
	if !isWithinDir(cur, realRoot) {
		return fmt.Errorf("unsafe ipa symlink escape %q -> %q", rawName, target)
	}
	return nil
}

// verifyExtractedIPASymlinks 在 IPA 解压完成后全树复核符号链接，拦截倒序前向引用逃逸。
func verifyExtractedIPASymlinks(realRoot string) error {
	return filepath.WalkDir(realRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		target, rerr := os.Readlink(path)
		if rerr != nil {
			return rerr
		}
		rel, _ := filepath.Rel(realRoot, path)
		return resolveIPASymlinkInsideRoot(realRoot, filepath.Dir(path), target, rel)
	})
}

func (c Client) UninstallApp(ctx context.Context, udid, bundleID string) error {
	if err := validateNoLeadingDash("udid", udid); err != nil {
		return err
	}
	if err := validateNoLeadingDash("bundle id", bundleID); err != nil {
		return err
	}
	_, err := c.runJSON(ctx, "device", "uninstall", "app", "--device", udid, bundleID)
	return err
}

// LaunchOptions 控制真机应用启动时的进程重启与环境变量注入。
type LaunchOptions struct {
	Args      []string
	Env       map[string]string
	Terminate bool // 对应 devicectl device process launch --terminate-existing
}

func buildDevicectlLaunchArgs(udid, bundleID string, opts LaunchOptions) ([]string, error) {
	if err := validateNoLeadingDash("udid", udid); err != nil {
		return nil, err
	}
	if err := validateNoLeadingDash("bundle id", bundleID); err != nil {
		return nil, err
	}
	cmdArgs := []string{"device", "process", "launch", "--device", udid}
	if opts.Terminate {
		cmdArgs = append(cmdArgs, "--terminate-existing")
	}
	if len(opts.Env) > 0 {
		for k, v := range opts.Env {
			if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
				return nil, fmt.Errorf("invalid environment variable %q", k)
			}
		}
		rawEnv, err := json.Marshal(opts.Env)
		if err != nil {
			return nil, fmt.Errorf("encode launch environment variables: %w", err)
		}
		cmdArgs = append(cmdArgs, "--environment-variables", string(rawEnv))
	}
	cmdArgs = append(cmdArgs, bundleID)
	if len(opts.Args) > 0 {
		cmdArgs = append(cmdArgs, "--")
		cmdArgs = append(cmdArgs, opts.Args...)
	}
	return cmdArgs, nil
}

func (c Client) LaunchApp(ctx context.Context, udid, bundleID string, args ...string) (string, error) {
	return c.LaunchAppWithOptions(ctx, udid, bundleID, LaunchOptions{Args: args})
}

func (c Client) LaunchAppWithOptions(ctx context.Context, udid, bundleID string, opts LaunchOptions) (string, error) {
	cmdArgs, err := buildDevicectlLaunchArgs(udid, bundleID, opts)
	if err != nil {
		return "", err
	}
	raw, err := c.runJSON(ctx, cmdArgs...)
	if err != nil {
		return "", err
	}
	var payload struct {
		Result struct {
			Process struct {
				ProcessIdentifier int `json:"processIdentifier"`
			} `json:"process"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &payload) == nil && payload.Result.Process.ProcessIdentifier > 0 {
		return strconv.Itoa(payload.Result.Process.ProcessIdentifier), nil
	}
	return "", nil
}

func normalizeDeviceFileURL(raw string) string {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "file://")
	if unescaped, err := url.PathUnescape(s); err == nil {
		s = unescaped
	}
	s = strings.TrimSuffix(s, "/")
	if strings.HasPrefix(s, "/private/var/") {
		s = strings.TrimPrefix(s, "/private")
	}
	return s
}

// TerminateApp 查找目标 BundleID 对应的运行中进程 PID 并通过 devicectl terminate 停止。
func (c Client) TerminateApp(ctx context.Context, udid, bundleID string) error {
	if err := validateNoLeadingDash("udid", udid); err != nil {
		return err
	}
	if err := validateNoLeadingDash("bundle id", bundleID); err != nil {
		return err
	}
	apps, err := c.ListApps(ctx, udid)
	if err != nil {
		return err
	}
	var appURL string
	for _, a := range apps {
		if a.BundleID == bundleID {
			appURL = normalizeDeviceFileURL(a.URL)
			break
		}
	}
	if appURL == "" {
		return fmt.Errorf("process for %s is not running", bundleID)
	}
	raw, err := c.runJSON(ctx, "device", "info", "processes", "--device", udid)
	if err != nil {
		return err
	}
	var payload struct {
		Result struct {
			RunningProcesses []struct {
				ProcessIdentifier int    `json:"processIdentifier"`
				Executable        string `json:"executable"`
			} `json:"runningProcesses"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("parse devicectl processes: %w", err)
	}
	var pids []int
	for _, p := range payload.Result.RunningProcesses {
		exe := normalizeDeviceFileURL(p.Executable)
		if exe == appURL || strings.HasPrefix(exe, appURL+"/") {
			pids = append(pids, p.ProcessIdentifier)
		}
	}
	if len(pids) == 0 {
		return fmt.Errorf("process for %s is not running", bundleID)
	}
	var lastErr error
	for _, pid := range pids {
		if _, err := c.runJSON(ctx, "device", "process", "terminate", "--device", udid, "--pid", strconv.Itoa(pid), "--kill"); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

// QueryLockState 读取设备锁屏状态（只读）。
func (c Client) QueryLockState(ctx context.Context, udid string) (LockState, error) {
	raw, err := c.runJSON(ctx, "device", "info", "lockState", "--device", udid)
	if err != nil {
		return LockState{}, err
	}
	var payload struct {
		Result struct {
			PasscodeRequired  bool `json:"passcodeRequired"`
			UnlockedSinceBoot bool `json:"unlockedSinceBoot"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return LockState{}, fmt.Errorf("parse devicectl lockState: %w", err)
	}
	return LockState{
		PasscodeRequired:  payload.Result.PasscodeRequired,
		UnlockedSinceBoot: payload.Result.UnlockedSinceBoot,
	}, nil
}

// ListDomainFiles 列出 systemCrashLogs 或 appDataContainer 指定子目录下的直接子项。
func (c Client) ListDomainFiles(ctx context.Context, udid, domainType, domainID, subDir string) ([]FileEntry, error) {
	args := []string{"device", "info", "files", "--device", udid, "--domain-type", domainType}
	if domainID != "" {
		args = append(args, "--domain-identifier", domainID)
	}
	cleanSub := strings.Trim(path.Clean("/"+subDir), "/")
	if cleanSub != "" {
		args = append(args, "--subdirectory", cleanSub)
	}
	raw, err := c.runJSON(ctx, args...)
	if err != nil {
		return nil, err
	}
	return parseDevicectlFiles(raw, cleanSub)
}

func parseDevicectlFiles(raw []byte, subDir string) ([]FileEntry, error) {
	var payload struct {
		Result struct {
			Files []struct {
				Name         string `json:"name"`
				RelativePath string `json:"relativePath"`
				Metadata     struct {
					Size        int64  `json:"size"`
					LastModDate string `json:"lastModDate"`
				} `json:"metadata"`
				Resources struct {
					IsDirectory bool `json:"isDirectory"`
					IsHidden    bool `json:"isHidden"`
				} `json:"resources"`
			} `json:"files"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse devicectl files: %w", err)
	}
	prefix := ""
	if subDir != "" {
		prefix = subDir + "/"
	}
	var out []FileEntry
	seen := map[string]bool{}
	for _, f := range payload.Result.Files {
		rel := strings.Trim(strings.TrimPrefix(f.RelativePath, "./"), "/")
		if rel == "" || rel == subDir {
			continue
		}
		rest := rel
		if prefix != "" {
			if !strings.HasPrefix(rel, prefix) {
				continue
			}
			rest = strings.TrimPrefix(rel, prefix)
		}
		// 仅保留当前目录的直接子项，避免递归列表铺平混乱。
		if strings.Contains(rest, "/") {
			continue
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		var modUnix int64
		if f.Metadata.LastModDate != "" {
			if tm, err := time.Parse(time.RFC3339, f.Metadata.LastModDate); err == nil {
				modUnix = tm.Unix()
			}
		}
		out = append(out, FileEntry{
			Name:    cmp.Or(f.Name, rest),
			Path:    rel,
			IsDir:   f.Resources.IsDirectory,
			Size:    f.Metadata.Size,
			ModTime: modUnix,
		})
	}
	slices.SortStableFunc(out, func(a, b FileEntry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		if a.ModTime != b.ModTime {
			return cmp.Compare(b.ModTime, a.ModTime)
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out, nil
}

// sanitizeDomainSourcePath 清洗设备域内相对路径，拒绝空路径与任意 ".." 目录穿越。
func sanitizeDomainSourcePath(sourceRelPath string) (string, error) {
	raw := strings.TrimSpace(sourceRelPath)
	if raw == "" {
		return "", errors.New("source path is required")
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("unsafe source path %q", sourceRelPath)
		}
	}
	clean := strings.TrimLeft(path.Clean("/"+normalized), "/")
	if clean == "" {
		return "", errors.New("source path is required")
	}
	return clean, nil
}

// CopyFromDomain 从 systemCrashLogs 或 appDataContainer 拷贝文件到本机目录或文件。
func (c Client) CopyFromDomain(ctx context.Context, udid, domainType, domainID, sourceRelPath, destPath string) error {
	if err := validateNoLeadingDash("udid", udid); err != nil {
		return err
	}
	if err := validateNoLeadingDash("destination path", destPath); err != nil {
		return err
	}
	cleanSrc, err := sanitizeDomainSourcePath(sourceRelPath)
	if err != nil {
		return err
	}
	args := []string{"device", "copy", "from", "--device", udid, "--domain-type", domainType}
	if domainID != "" {
		args = append(args, "--domain-identifier", domainID)
	}
	args = append(args, "--source", cleanSrc, "--destination", destPath)
	_, err = c.runJSON(ctx, args...)
	return err
}
