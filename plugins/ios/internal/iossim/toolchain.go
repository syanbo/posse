package iossim

import (
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// SystemDevicectlPath 直接指向系统级 CoreDevice 二进制，避免旧 Xcode 包装脚本反复触发 xcodebuild -runFirstLaunch。
	SystemDevicectlPath    = "/Library/Developer/PrivateFrameworks/CoreDevice.framework/Versions/A/Resources/bin/devicectl"
	CoreSimulatorPath      = "/Library/Developer/PrivateFrameworks/CoreSimulator.framework/CoreSimulator"
	CoreSimulatorPlistPath = "/Library/Developer/PrivateFrameworks/CoreSimulator.framework/Resources/Info.plist"
	CoreSimDeviceIOPath    = "/Library/Developer/PrivateFrameworks/CoreSimulator.framework/Frameworks/CoreSimDeviceIO.framework/CoreSimDeviceIO"
	AXPFrameworkPath       = "/System/Library/PrivateFrameworks/AccessibilityPlatformTranslation.framework/AccessibilityPlatformTranslation"
)

var (
	ErrUnavailable = errors.New("iOS simulator toolchain is unavailable on this machine")
	ErrNoDevice    = errors.New("no booted iOS simulator found")
)

// Toolchain 描述选中的 Xcode 开发者目录与各核心工具/框架路径。
type Toolchain struct {
	DeveloperDir         string `json:"developerDir"`
	XcodeApp             string `json:"xcodeApp,omitempty"`
	XcodeVersion         string `json:"xcodeVersion,omitempty"`
	CoreSimulatorVersion string `json:"coreSimulatorVersion,omitempty"`
	SimulatorKitPath     string `json:"simulatorKitPath,omitempty"`
	DevicectlPath        string `json:"devicectlPath,omitempty"`
	SimctlPath           string `json:"simctlPath,omitempty"`
}

// XcodeInfo 描述本机单个已安装 Xcode 实例的版本与激活状态。
type XcodeInfo struct {
	AppPath      string `json:"appPath"`
	DeveloperDir string `json:"developerDir"`
	Version      string `json:"version,omitempty"`
	Selected     bool   `json:"selected,omitempty"` // xcode-select 当前指向
	Active       bool   `json:"active,omitempty"`   // Posse 实际选用
}

// RuntimeInfo 描述本机已安装的 Simulator Runtime（如 iOS 27.2 / iOS 26.4.1）。
type RuntimeInfo struct {
	Identifier   string `json:"identifier"`
	Name         string `json:"name"`
	Version      string `json:"version"`
	BuildVersion string `json:"buildVersion,omitempty"`
	Platform     string `json:"platform,omitempty"`
	Available    bool   `json:"available"`
}

// ToolchainSummary 汇总本机激活 Xcode、DEVELOPER_DIR 与已安装 Simulator Runtime，便于排查多 Xcode 编译错配。
type ToolchainSummary struct {
	DeveloperDir         string        `json:"developerDir,omitempty"`
	XcodeSelectDir       string        `json:"xcodeSelectDir,omitempty"`
	EnvDeveloperDir      string        `json:"envDeveloperDir,omitempty"`
	XcodeApp             string        `json:"xcodeApp,omitempty"`
	XcodeVersion         string        `json:"xcodeVersion,omitempty"`
	CoreSimulatorVersion string        `json:"coreSimulatorVersion,omitempty"`
	InstalledXcodes      []XcodeInfo   `json:"installedXcodes,omitempty"`
	Runtimes             []RuntimeInfo `json:"runtimes,omitempty"`
}

type xcodeCandidate struct {
	appPath      string
	developerDir string
	simKitPath   string
	version      string
	verNums      []int
}

// DiscoverToolchain 自动发现本机 Xcode 工具链；按 preferredDeveloperDir > POSSE_XCODE_DIR > DEVELOPER_DIR 优先选用，
// 否则扫描 /Applications/Xcode*.app 并优先选用版本号最高的 Xcode（如 Xcode 27），不修改系统 xcode-select。
func DiscoverToolchain(preferredDeveloperDir string) (Toolchain, error) {
	for _, pref := range []string{
		strings.TrimSpace(preferredDeveloperDir),
		strings.TrimSpace(os.Getenv("POSSE_XCODE_DIR")),
		strings.TrimSpace(os.Getenv("DEVELOPER_DIR")),
	} {
		if pref == "" {
			continue
		}
		devDir := normalizeDeveloperDir(pref)
		if cand, ok := inspectXcode(devDir); ok {
			return buildToolchain(cand), nil
		}
	}

	var cands []xcodeCandidate
	seen := map[string]bool{}
	add := func(devDir string) {
		devDir = normalizeDeveloperDir(devDir)
		if devDir == "" || seen[devDir] {
			return
		}
		if cand, ok := inspectXcode(devDir); ok {
			seen[devDir] = true
			cands = append(cands, cand)
		}
	}

	if matches, err := filepath.Glob("/Applications/Xcode*.app"); err == nil {
		for _, app := range matches {
			add(filepath.Join(app, "Contents", "Developer"))
		}
	}
	if dir := readXcodeSelectDir(); dir != "" {
		add(dir)
	}
	if len(cands) == 0 {
		return Toolchain{}, ErrUnavailable
	}
	slices.SortStableFunc(cands, func(a, b xcodeCandidate) int {
		if c := compareVersionNums(b.verNums, a.verNums); c != 0 {
			return c
		}
		return cmp.Compare(b.appPath, a.appPath)
	})
	return buildToolchain(cands[0]), nil
}

func buildToolchain(c xcodeCandidate) Toolchain {
	devicectl := ""
	if isExecutable(SystemDevicectlPath) {
		devicectl = SystemDevicectlPath
	} else if fallback := filepath.Join(c.developerDir, "usr", "bin", "devicectl"); isExecutable(fallback) {
		devicectl = fallback
	}
	simctl := filepath.Join(c.developerDir, "usr", "bin", "simctl")
	if !isExecutable(simctl) {
		simctl = ""
	}
	return Toolchain{
		DeveloperDir:         c.developerDir,
		XcodeApp:             c.appPath,
		XcodeVersion:         c.version,
		CoreSimulatorVersion: readCoreSimulatorVersion(),
		SimulatorKitPath:     c.simKitPath,
		DevicectlPath:        devicectl,
		SimctlPath:           simctl,
	}
}

func readCoreSimulatorVersion() string {
	data, err := os.ReadFile(CoreSimulatorPlistPath)
	if err != nil {
		return ""
	}
	if v := extractPlistString(string(data), "CFBundleVersion"); v != "" {
		return v
	}
	return extractPlistString(string(data), "CFBundleShortVersionString")
}

func normalizeDeveloperDir(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	if strings.HasSuffix(p, ".app") {
		p = filepath.Join(p, "Contents", "Developer")
	}
	return p
}

func inspectXcode(devDir string) (xcodeCandidate, bool) {
	if _, err := os.Stat(devDir); err != nil {
		return xcodeCandidate{}, false
	}
	contentsDir := filepath.Dir(devDir)
	appPath := filepath.Dir(contentsDir)
	simKit := findSimulatorKit(devDir, contentsDir)
	simctl := filepath.Join(devDir, "usr", "bin", "simctl")
	if simKit == "" && !isExecutable(simctl) {
		return xcodeCandidate{}, false
	}
	ver := readXcodeVersion(contentsDir, appPath)
	return xcodeCandidate{
		appPath:      appPath,
		developerDir: devDir,
		simKitPath:   simKit,
		version:      ver,
		verNums:      parseVersionNums(ver),
	}, true
}

func findSimulatorKit(devDir, contentsDir string) string {
	candidates := []string{
		// Xcode 27+: Contents/SharedFrameworks/SimulatorKit.framework/SimulatorKit
		filepath.Join(contentsDir, "SharedFrameworks", "SimulatorKit.framework", "SimulatorKit"),
		// Xcode 26 及更早: Contents/Developer/Library/PrivateFrameworks/SimulatorKit.framework/SimulatorKit
		filepath.Join(devDir, "Library", "PrivateFrameworks", "SimulatorKit.framework", "SimulatorKit"),
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func readXcodeVersion(contentsDir, appPath string) string {
	plistPath := filepath.Join(contentsDir, "version.plist")
	if data, err := os.ReadFile(plistPath); err == nil {
		if v := extractPlistString(string(data), "CFBundleShortVersionString"); v != "" {
			return v
		}
	}
	base := filepath.Base(appPath)
	base = strings.TrimSuffix(base, ".app")
	if rest, ok := strings.CutPrefix(base, "Xcode-"); ok {
		return rest
	}
	if rest, ok := strings.CutPrefix(base, "Xcode_"); ok {
		return rest
	}
	return ""
}

func extractPlistString(xmlText, key string) string {
	needle := "<key>" + key + "</key>"
	i := strings.Index(xmlText, needle)
	if i < 0 {
		return ""
	}
	rest := xmlText[i+len(needle):]
	s := strings.Index(rest, "<string>")
	if s < 0 {
		return ""
	}
	rest = rest[s+len("<string>"):]
	e := strings.Index(rest, "</string>")
	if e < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:e])
}

func parseVersionNums(v string) []int {
	if v == "" {
		return nil
	}
	parts := strings.FieldsFunc(v, func(r rune) bool { return r < '0' || r > '9' })
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		if n, err := strconv.Atoi(p); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func compareVersionNums(a, b []int) int {
	n := max(len(a), len(b))
	for i := range n {
		var va, vb int
		if i < len(a) {
			va = a[i]
		}
		if i < len(b) {
			vb = b[i]
		}
		if va != vb {
			return cmp.Compare(va, vb)
		}
	}
	return 0
}

func readXcodeSelectDir() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "xcode-select", "-p")
	// 剥离 DEVELOPER_DIR 环境变量，避免 xcode-select -p 回显进程 env 从而污染系统实际 xcode-select 指向。
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "DEVELOPER_DIR=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// SelectedDeveloperDir 返回系统当前 xcode-select -p 指向的 DEVELOPER_DIR。
func SelectedDeveloperDir() string {
	return normalizeDeveloperDir(readXcodeSelectDir())
}

// ListInstalledXcodes 扫描本机全部已安装 Xcode（含 /Applications/Xcode*.app 与 xcode-select 指向），按版本降序返回。
func ListInstalledXcodes(activeDeveloperDir string) []XcodeInfo {
	return listInstalledXcodesWithSelected(activeDeveloperDir, SelectedDeveloperDir())
}

func listInstalledXcodesWithSelected(activeDeveloperDir, selDir string) []XcodeInfo {
	actDir := normalizeDeveloperDir(activeDeveloperDir)
	var cands []xcodeCandidate
	seen := map[string]bool{}
	add := func(devDir string) {
		devDir = normalizeDeveloperDir(devDir)
		if devDir == "" || seen[devDir] {
			return
		}
		if cand, ok := inspectXcode(devDir); ok {
			seen[devDir] = true
			cands = append(cands, cand)
		}
	}
	if matches, err := filepath.Glob("/Applications/Xcode*.app"); err == nil {
		for _, app := range matches {
			add(filepath.Join(app, "Contents", "Developer"))
		}
	}
	if selDir != "" {
		add(selDir)
	}
	if actDir != "" {
		add(actDir)
	}
	slices.SortStableFunc(cands, func(a, b xcodeCandidate) int {
		if c := compareVersionNums(b.verNums, a.verNums); c != 0 {
			return c
		}
		return cmp.Compare(b.appPath, a.appPath)
	})
	out := make([]XcodeInfo, 0, len(cands))
	for _, c := range cands {
		out = append(out, XcodeInfo{
			AppPath:      c.appPath,
			DeveloperDir: c.developerDir,
			Version:      c.version,
			Selected:     selDir != "" && c.developerDir == selDir,
			Active:       actDir != "" && c.developerDir == actDir,
		})
	}
	return out
}

// InspectSummary 采集当前激活的 Xcode、DEVELOPER_DIR、全部已装 Xcode 与可用 Simulator Runtime 映射。
func (tc Toolchain) InspectSummary(ctx context.Context) ToolchainSummary {
	selDir := SelectedDeveloperDir()
	sum := ToolchainSummary{
		DeveloperDir:         tc.DeveloperDir,
		XcodeSelectDir:       selDir,
		EnvDeveloperDir:      strings.TrimSpace(os.Getenv("DEVELOPER_DIR")),
		XcodeApp:             tc.XcodeApp,
		XcodeVersion:         tc.XcodeVersion,
		CoreSimulatorVersion: tc.CoreSimulatorVersion,
		InstalledXcodes:      listInstalledXcodesWithSelected(tc.DeveloperDir, selDir),
	}
	if rts, err := tc.ListRuntimes(ctx); err == nil {
		sum.Runtimes = rts
	}
	return sum
}

func isExecutable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

func (tc Toolchain) envWithDeveloperDir() []string {
	base := os.Environ()
	if tc.DeveloperDir == "" {
		return base
	}
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, "DEVELOPER_DIR=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "DEVELOPER_DIR="+tc.DeveloperDir)
}
