package iossim

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Device 表示一台本机 iOS 模拟器。
type Device struct {
	UDID        string `json:"udid"`
	Name        string `json:"name"`
	Runtime     string `json:"runtime"`
	RuntimeID   string `json:"runtimeId,omitempty"`
	State       string `json:"state"`
	DeviceType  string `json:"deviceType,omitempty"`
	IsAvailable bool   `json:"isAvailable"`
}

func (d Device) Booted() bool {
	return strings.EqualFold(d.State, "Booted")
}

func (d Device) DisplayName() string {
	if d.Name != "" {
		return d.Name
	}
	return d.UDID
}

// DisplayInfo 描述模拟器的单块屏幕状态（支持 iPhone Duo 双屏与旋转）。
type DisplayInfo struct {
	DisplayID         uint32  `json:"displayId"`
	UniqueID          string  `json:"uniqueId"`
	Name              string  `json:"name"`
	Width             int     `json:"width"`
	Height            int     `json:"height"`
	Scale             float64 `json:"scale"`
	Primary           bool    `json:"primary"`
	Active            bool    `json:"active"`
	ReportedActive    bool    `json:"-"`
	BacklightOn       bool    `json:"backlightOn,omitempty"`
	BacklightOff      bool    `json:"-"`
	Type              string  `json:"type,omitempty"`
	Orientation       string  `json:"orientation"`
	DeviceOrientation string  `json:"deviceOrientation,omitempty"`
}

func deviceOrientationToRot(orient string) string {
	switch strings.ToLower(strings.TrimSpace(orient)) {
	case "portrait":
		return "rot0"
	case "landscaperight":
		return "rot90"
	case "portraitupsidedown":
		return "rot180"
	case "landscapeleft":
		return "rot270"
	default:
		return ""
	}
}

// RenderOrientation 返回画面渲染与投屏窗口触控应遵循的旋转角度。
// 优先采用物理设备方向（与 Apple Simulator.app 一致，保证 Home 屏等锁竖屏界面点击旋转也有即时视觉反馈），
// 无物理方向信息或非主屏自带硬件旋转时回退到单屏 currentOrientation。
func (d DisplayInfo) RenderOrientation() string {
	if rot := deviceOrientationToRot(d.DeviceOrientation); rot != "" {
		if rot == "rot0" && !d.Primary && d.Orientation != "" && d.Orientation != "rot0" {
			return d.Orientation
		}
		return rot
	}
	return d.Orientation
}

func (d DisplayInfo) IsRotated90() bool {
	o := strings.ToLower(strings.TrimSpace(d.Orientation))
	return o == "rot90" || o == "rot270"
}

func (d DisplayInfo) OrientedWidth() int {
	if d.IsRotated90() {
		return d.Height
	}
	return d.Width
}

func (d DisplayInfo) OrientedHeight() int {
	if d.IsRotated90() {
		return d.Width
	}
	return d.Height
}

func (d DisplayInfo) LogicalWidth() float64 {
	if d.Scale <= 0 {
		return float64(d.Width)
	}
	return float64(d.Width) / d.Scale
}

func (d DisplayInfo) LogicalHeight() float64 {
	if d.Scale <= 0 {
		return float64(d.Height)
	}
	return float64(d.Height) / d.Scale
}

func (d DisplayInfo) OrientedLogicalWidth() float64 {
	if d.Scale <= 0 {
		return float64(d.OrientedWidth())
	}
	return float64(d.OrientedWidth()) / d.Scale
}

func (d DisplayInfo) OrientedLogicalHeight() float64 {
	if d.Scale <= 0 {
		return float64(d.OrientedHeight())
	}
	return float64(d.OrientedHeight()) / d.Scale
}

// AppInfo 描述模拟器上已安装的应用。
type AppInfo struct {
	BundleID string `json:"bundleId"`
	Name     string `json:"name,omitempty"`
	Type     string `json:"type,omitempty"`
	Path     string `json:"path,omitempty"`
}

func (tc Toolchain) runSimctl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return tc.runSimctlWithEnv(ctx, stdin, nil, args...)
}

func (tc Toolchain) runSimctlWithEnv(ctx context.Context, stdin []byte, extraEnv []string, args ...string) ([]byte, error) {
	var cmd *exec.Cmd
	if tc.SimctlPath != "" {
		cmd = exec.CommandContext(ctx, tc.SimctlPath, args...)
	} else {
		cmd = exec.CommandContext(ctx, "xcrun", append([]string{"simctl"}, args...)...)
	}
	configureCommandGroup(cmd)
	env := tc.envWithDeveloperDir()
	if len(extraEnv) > 0 {
		env = append(env, extraEnv...)
	}
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return stdout.Bytes(), fmt.Errorf("simctl %s: %w", strings.Join(args[:min(len(args), 2)], " "), ctxErr)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("simctl %s: %s", strings.Join(args[:min(len(args), 2)], " "), msg)
		}
		return stdout.Bytes(), fmt.Errorf("simctl %s: %w", strings.Join(args[:min(len(args), 2)], " "), err)
	}
	return stdout.Bytes(), nil
}

func (tc Toolchain) runDevicectl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	if tc.DevicectlPath == "" {
		return nil, errors.New("devicectl is unavailable")
	}
	cmd := exec.CommandContext(ctx, tc.DevicectlPath, args...)
	configureCommandGroup(cmd)
	cmd.Env = tc.envWithDeveloperDir()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return stdout.Bytes(), fmt.Errorf("devicectl %s: %w", strings.Join(args[:min(len(args), 3)], " "), ctxErr)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("devicectl %s: %s", strings.Join(args[:min(len(args), 3)], " "), msg)
		}
		return stdout.Bytes(), fmt.Errorf("devicectl %s: %w", strings.Join(args[:min(len(args), 3)], " "), err)
	}
	return stdout.Bytes(), nil
}

// ListDevices 列出所有可用的 iOS 模拟器（Booted 优先，按运行时版本降序与名称升序排列）。
func (tc Toolchain) ListDevices(ctx context.Context) ([]Device, error) {
	out, err := tc.runSimctl(ctx, nil, "list", "devices", "available", "-j")
	if err != nil {
		return nil, err
	}
	return parseSimctlDevices(out)
}

func parseSimctlDevices(raw []byte) ([]Device, error) {
	var payload struct {
		Devices map[string][]struct {
			UDID                 string `json:"udid"`
			Name                 string `json:"name"`
			State                string `json:"state"`
			IsAvailable          bool   `json:"isAvailable"`
			DeviceTypeIdentifier string `json:"deviceTypeIdentifier"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse simctl device list: %w", err)
	}
	var out []Device
	for runtimeID, list := range payload.Devices {
		rt := formatRuntimeName(runtimeID)
		if !strings.HasPrefix(rt, "iOS ") {
			continue
		}
		for _, item := range list {
			if !item.IsAvailable || item.UDID == "" {
				continue
			}
			out = append(out, Device{
				UDID:        item.UDID,
				Name:        item.Name,
				Runtime:     rt,
				RuntimeID:   runtimeID,
				State:       item.State,
				DeviceType:  item.DeviceTypeIdentifier,
				IsAvailable: item.IsAvailable,
			})
		}
	}
	slices.SortStableFunc(out, func(a, b Device) int {
		if a.Booted() != b.Booted() {
			if a.Booted() {
				return -1
			}
			return 1
		}
		if c := compareVersionNums(parseVersionNums(b.Runtime), parseVersionNums(a.Runtime)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.UDID, b.UDID)
	})
	return out, nil
}

func formatRuntimeName(runtimeID string) string {
	rest := strings.TrimPrefix(runtimeID, "com.apple.CoreSimulator.SimRuntime.")
	parts := strings.Split(rest, "-")
	if len(parts) < 2 {
		return rest
	}
	return parts[0] + " " + strings.Join(parts[1:], ".")
}

// ListDisplays 通过系统路径 devicectl 查询模拟器所有屏幕及其 active/primary/方向信息。
func (tc Toolchain) ListDisplays(ctx context.Context, udid string) ([]DisplayInfo, error) {
	out, err := tc.runDevicectl(ctx, nil, "device", "info", "displays", "-d", udid, "-j", "-")
	if err != nil {
		return nil, err
	}
	return parseDevicectlDisplays(out)
}

func parseDevicectlDisplays(raw []byte) ([]DisplayInfo, error) {
	// devicectl -j - 在 stdout 输出 JSON；部分版本可能带前导文本，定位首 '{'。
	if idx := bytes.IndexByte(raw, '{'); idx > 0 {
		raw = raw[idx:]
	}
	var payload struct {
		Result struct {
			Displays []struct {
				DisplayID          uint32          `json:"displayId"`
				UniqueID           string          `json:"uniqueId"`
				Name               string          `json:"name"`
				Type               json.RawMessage `json:"type"`
				Primary            bool            `json:"primary"`
				Active             bool            `json:"active"`
				BacklightState     string          `json:"backlightState"`
				PointScale         float64         `json:"pointScale"`
				CurrentOrientation string          `json:"currentOrientation"`
				NativeSize         json.RawMessage `json:"nativeSize"`
				Bounds             json.RawMessage `json:"bounds"`
			} `json:"displays"`
			Orientation struct {
				CurrentDeviceOrientation        string `json:"currentDeviceOrientation"`
				CurrentDeviceNonFlatOrientation string `json:"currentDeviceNonFlatOrientation"`
			} `json:"orientation"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse devicectl displays: %w", err)
	}
	devOrient := strings.TrimSpace(payload.Result.Orientation.CurrentDeviceOrientation)
	if deviceOrientationToRot(devOrient) == "" {
		devOrient = strings.TrimSpace(payload.Result.Orientation.CurrentDeviceNonFlatOrientation)
	}
	out := make([]DisplayInfo, 0, len(payload.Result.Displays))
	for _, d := range payload.Result.Displays {
		w, h := parseJSONSize(d.NativeSize)
		if w <= 0 || h <= 0 {
			w, h = parseJSONBoundsSize(d.Bounds)
		}
		scale := d.PointScale
		if scale <= 0 {
			scale = 3
		}
		backlightOn := strings.EqualFold(d.BacklightState, "activeOn")
		backlightOff := strings.EqualFold(d.BacklightState, "off")
		out = append(out, DisplayInfo{
			DisplayID:         d.DisplayID,
			UniqueID:          d.UniqueID,
			Name:              d.Name,
			Type:              parseDevicectlDisplayType(d.Type),
			Width:             w,
			Height:            h,
			Scale:             scale,
			Primary:           d.Primary,
			Active:            d.Active || backlightOn,
			ReportedActive:    d.Active,
			BacklightOn:       backlightOn,
			BacklightOff:      backlightOff,
			Orientation:       d.CurrentOrientation,
			DeviceOrientation: devOrient,
		})
	}
	return out, nil
}

func parseDevicectlDisplayType(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	// Xcode 27+ devicectl 将 Swift DisplayType 枚举编码为单键对象（如 {"integrated": {}}）。
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err == nil {
		for k := range obj {
			return strings.TrimSpace(k)
		}
	}
	return ""
}

func parseJSONSize(raw json.RawMessage) (int, int) {
	if len(raw) == 0 {
		return 0, 0
	}
	var arr []float64
	if err := json.Unmarshal(raw, &arr); err == nil && len(arr) >= 2 {
		return int(arr[0]), int(arr[1])
	}
	var obj struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		return int(obj.Width), int(obj.Height)
	}
	return 0, 0
}

func parseJSONBoundsSize(raw json.RawMessage) (int, int) {
	if len(raw) == 0 {
		return 0, 0
	}
	var nested [][]float64
	if err := json.Unmarshal(raw, &nested); err == nil && len(nested) >= 2 && len(nested[1]) >= 2 {
		return int(nested[1][0]), int(nested[1][1])
	}
	var obj struct {
		Size struct {
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		} `json:"size"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		return int(obj.Size.Width), int(obj.Size.Height)
	}
	return 0, 0
}

// ActiveDisplay 从显示器列表中挑选当前亮屏活跃屏：
// 折叠屏切屏过渡期 devicectl 可能同时上报外屏 active=true/backlight=off 与内屏 active=false/backlight=activeOn，
// 因此按「显式 active 且亮屏 > 亮屏 > active 且未明确息屏 > active > primary」优先排序。
func ActiveDisplay(displays []DisplayInfo) (DisplayInfo, bool) {
	for _, d := range displays {
		if d.ReportedActive && d.BacklightOn {
			return d, true
		}
	}
	for _, d := range displays {
		if d.BacklightOn {
			return d, true
		}
	}
	for _, d := range displays {
		if d.Active && !d.BacklightOff {
			return d, true
		}
	}
	for _, d := range displays {
		if d.Active {
			return d, true
		}
	}
	for _, d := range displays {
		if d.Primary {
			return d, true
		}
	}
	if len(displays) > 0 {
		return displays[0], true
	}
	return DisplayInfo{}, false
}

// IsFoldableDisplays 判断模拟器是否具备折叠多屏形态（至少 2 块集成屏幕，如 iPhone Duo 的 LCD 与 LCD-1）。
func IsFoldableDisplays(displays []DisplayInfo) bool {
	integrated := 0
	for _, d := range displays {
		if d.Type == "" || strings.EqualFold(d.Type, "integrated") {
			integrated++
		}
	}
	return integrated >= 2
}

func (tc Toolchain) Boot(ctx context.Context, udid string) error {
	_, err := tc.runSimctl(ctx, nil, "boot", udid)
	if err != nil && strings.Contains(err.Error(), "Unable to boot device in current state: Booted") {
		return nil
	}
	return err
}

func (tc Toolchain) Shutdown(ctx context.Context, udid string) error {
	_, err := tc.runSimctl(ctx, nil, "shutdown", udid)
	if err != nil && strings.Contains(err.Error(), "Unable to shutdown device in current state: Shutdown") {
		return nil
	}
	return err
}

func (tc Toolchain) Erase(ctx context.Context, udid string) error {
	_, err := tc.runSimctl(ctx, nil, "erase", udid)
	return err
}

func (tc Toolchain) Install(ctx context.Context, udid, appPath string) error {
	_, err := tc.runSimctl(ctx, nil, "install", udid, appPath)
	return err
}

func (tc Toolchain) Uninstall(ctx context.Context, udid, bundleID string) error {
	_, err := tc.runSimctl(ctx, nil, "uninstall", udid, bundleID)
	return err
}

// LaunchOptions 控制模拟器应用启动时的进程重启与环境变量注入。
type LaunchOptions struct {
	Args      []string
	Env       map[string]string
	Terminate bool // 对应 simctl launch --terminate-running-process
}

func buildSimctlLaunchCmd(udid, bundleID string, opts LaunchOptions) (cmdArgs []string, extraEnv []string, err error) {
	cmdArgs = []string{"launch"}
	if opts.Terminate {
		cmdArgs = append(cmdArgs, "--terminate-running-process")
	}
	cmdArgs = append(cmdArgs, udid, bundleID)
	cmdArgs = append(cmdArgs, opts.Args...)

	if len(opts.Env) > 0 {
		keys := make([]string, 0, len(opts.Env))
		for k := range opts.Env {
			if k == "" || strings.ContainsAny(k, "=\x00") {
				return nil, nil, fmt.Errorf("invalid environment variable name %q", k)
			}
			keys = append(keys, k)
		}
		slices.Sort(keys)
		extraEnv = make([]string, 0, len(keys))
		for _, k := range keys {
			v := opts.Env[k]
			if strings.ContainsRune(v, 0) {
				return nil, nil, fmt.Errorf("invalid NUL byte in environment variable %q", k)
			}
			extraEnv = append(extraEnv, "SIMCTL_CHILD_"+k+"="+v)
		}
	}
	return cmdArgs, extraEnv, nil
}

func (tc Toolchain) Launch(ctx context.Context, udid, bundleID string, args ...string) (string, error) {
	return tc.LaunchWithOptions(ctx, udid, bundleID, LaunchOptions{Args: args})
}

func (tc Toolchain) LaunchWithOptions(ctx context.Context, udid, bundleID string, opts LaunchOptions) (string, error) {
	cmdArgs, extraEnv, err := buildSimctlLaunchCmd(udid, bundleID, opts)
	if err != nil {
		return "", err
	}
	out, err := tc.runSimctlWithEnv(ctx, nil, extraEnv, cmdArgs...)
	return strings.TrimSpace(string(out)), err
}

func (tc Toolchain) Terminate(ctx context.Context, udid, bundleID string) error {
	_, err := tc.runSimctl(ctx, nil, "terminate", udid, bundleID)
	return err
}

func (tc Toolchain) OpenURL(ctx context.Context, udid, uri string) error {
	_, err := tc.runSimctl(ctx, nil, "openurl", udid, uri)
	return err
}

func (tc Toolchain) AppContainer(ctx context.Context, udid, bundleID, container string) (string, error) {
	args := []string{"get_app_container", udid, bundleID}
	if container != "" {
		args = append(args, container)
	}
	out, err := tc.runSimctl(ctx, nil, args...)
	return strings.TrimSpace(string(out)), err
}

func (tc Toolchain) SetAppearance(ctx context.Context, udid, mode string) error {
	_, err := tc.runSimctl(ctx, nil, "ui", udid, "appearance", mode)
	return err
}

func (tc Toolchain) GetAppearance(ctx context.Context, udid string) (string, error) {
	out, err := tc.runSimctl(ctx, nil, "ui", udid, "appearance")
	if err != nil {
		return "", err
	}
	mode := strings.ToLower(strings.TrimSpace(string(out)))
	if mode != "dark" && mode != "light" {
		return "light", nil
	}
	return mode, nil
}

// AddMedia 将照片、视频或联系人导入模拟器相册/通讯录。
func (tc Toolchain) AddMedia(ctx context.Context, udid string, paths ...string) error {
	if len(paths) == 0 {
		return nil
	}
	args := append([]string{"addmedia", udid}, paths...)
	_, err := tc.runSimctl(ctx, nil, args...)
	return err
}

// AddRootCert 将自签或抓包工具根证书安装进模拟器受信任根证书库。
func (tc Toolchain) AddRootCert(ctx context.Context, udid, certPath string) error {
	_, err := tc.runSimctl(ctx, nil, "keychain", udid, "add-root-cert", certPath)
	return err
}

// BiometricsEnroll 切换模拟器生物识别（Face ID / Touch ID）录入状态。
func (tc Toolchain) BiometricsEnroll(ctx context.Context, udid string, enrolled bool) error {
	val := "0"
	if enrolled {
		val = "1"
	}
	if _, err := tc.runSimctl(ctx, nil, "spawn", udid, "notifyutil", "-s", "com.apple.BiometricKit.enrollmentChanged", val); err != nil {
		return err
	}
	_, err := tc.runSimctl(ctx, nil, "spawn", udid, "notifyutil", "-p", "com.apple.BiometricKit.enrollmentChanged")
	return err
}

func (tc Toolchain) SetLocation(ctx context.Context, udid string, lat, lon float64) error {
	_, err := tc.runSimctl(ctx, nil, "location", udid, "set", fmt.Sprintf("%.6f,%.6f", lat, lon))
	return err
}

func (tc Toolchain) ClearLocation(ctx context.Context, udid string) error {
	_, err := tc.runSimctl(ctx, nil, "location", udid, "clear")
	return err
}

func (tc Toolchain) Privacy(ctx context.Context, udid, action, service, bundleID string) error {
	args := []string{"privacy", udid, action, service}
	if bundleID != "" {
		args = append(args, bundleID)
	}
	_, err := tc.runSimctl(ctx, nil, args...)
	return err
}

func (tc Toolchain) StatusBarOverride(ctx context.Context, udid string, args ...string) error {
	cmdArgs := append([]string{"status_bar", udid, "override"}, args...)
	_, err := tc.runSimctl(ctx, nil, cmdArgs...)
	return err
}

func (tc Toolchain) StatusBarClear(ctx context.Context, udid string) error {
	_, err := tc.runSimctl(ctx, nil, "status_bar", udid, "clear")
	return err
}

// CopyPasteboard 将 UTF-8 文本写入模拟器剪贴板。优先用系统 devicectl（Xcode 27 + DeviceHub 下稳定），失败回退 simctl pbcopy。
func (tc Toolchain) CopyPasteboard(ctx context.Context, udid, text string) error {
	if tc.DevicectlPath != "" {
		if _, err := tc.runDevicectl(ctx, []byte(text), "device", "pasteboard", "copy", "-d", udid, "--type", "public.utf8-plain-text"); err == nil {
			return nil
		}
	}
	_, err := tc.runSimctl(ctx, []byte(text), "pbcopy", udid)
	return err
}

func (tc Toolchain) ReadPasteboard(ctx context.Context, udid string) (string, error) {
	if tc.DevicectlPath != "" {
		if out, err := tc.runDevicectl(ctx, nil, "device", "pasteboard", "paste", "-d", udid); err == nil {
			return string(out), nil
		}
	}
	out, err := tc.runSimctl(ctx, nil, "pbpaste", udid)
	return string(out), err
}

// Rotate 相对当前方向旋转模拟器（left / right）。
func (tc Toolchain) Rotate(ctx context.Context, udid, dir string) error {
	d := strings.ToLower(strings.TrimSpace(dir))
	switch d {
	case "left", "l":
		d = "left"
	case "right", "r":
		d = "right"
	default:
		return fmt.Errorf("invalid rotation direction %q (use left or right)", dir)
	}
	_, err := tc.runDevicectl(ctx, nil, "device", "orientation", "rotate", "-d", udid, d)
	return err
}

// SetOrientation 将模拟器旋转到指定方向（portrait / landscapeLeft / landscapeRight / portraitUpsideDown）。
func (tc Toolchain) SetOrientation(ctx context.Context, udid, orient string) error {
	o := strings.TrimSpace(orient)
	switch strings.ToLower(o) {
	case "portrait", "p":
		o = "portrait"
	case "landscapeleft", "landscape-left", "ll":
		o = "landscapeLeft"
	case "landscaperight", "landscape-right", "lr":
		o = "landscapeRight"
	case "portraitupsidedown", "upside-down", "pu":
		o = "portraitUpsideDown"
	default:
		return fmt.Errorf("invalid orientation %q", orient)
	}
	_, err := tc.runDevicectl(ctx, nil, "device", "orientation", "set", "-d", udid, o)
	return err
}

// Biometrics 模拟生物识别验证（Face ID / Touch ID 通过或失败）。
func (tc Toolchain) Biometrics(ctx context.Context, udid string, match bool) error {
	flag := "--failure"
	if match {
		flag = "--success"
	}
	_, err := tc.runDevicectl(ctx, nil, "device", "simulate", "biometrics", "-d", udid, flag)
	return err
}

// Shake 向模拟器发送摇一摇手势（常用于触发 React Native / Flutter 调试菜单与系统撤销弹窗）。
func (tc Toolchain) Shake(ctx context.Context, udid string) error {
	_, err := tc.runSimctl(ctx, nil, "spawn", udid, "notifyutil", "-p", "com.apple.UIKit.SimulatorShake")
	return err
}

// Screenshot 通过 simctl io 截取活跃屏到指定文件（根据扩展名自动匹配 jpeg/png）。
// simctl 直接向 ~/Desktop 等 TCC 受保护目录写入时可能卡死在 MDItemCreate；统一先写入 os.TempDir() 唯一临时文件，再由本进程落盘到目标路径。
func (tc Toolchain) Screenshot(ctx context.Context, udid, outPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	args := []string{"io", udid, "screenshot"}
	lower := strings.ToLower(outPath)
	ext := ".png"
	if strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") {
		args = append(args, "--type=jpeg")
		ext = ".jpg"
	}
	if displays, err := tc.ListDisplays(ctx, udid); err == nil {
		if act, ok := ActiveDisplay(displays); ok && act.DisplayID > 0 {
			args = append(args, fmt.Sprintf("--display=%d", act.DisplayID))
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(os.TempDir(), "posse-simctl-shot-*")
	if err != nil {
		return fmt.Errorf("create temp screenshot dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	tmpPath := filepath.Join(tmpDir, "screenshot"+ext)
	args = append(args, tmpPath)
	if _, err := tc.runSimctl(ctx, nil, args...); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return fmt.Errorf("read temp screenshot: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(outPath, data, 0o644)
}

// ListApps 列出模拟器已安装应用（通过 devicectl JSON 优先，支持用户和系统应用过滤）。
func (tc Toolchain) ListApps(ctx context.Context, udid string) ([]AppInfo, error) {
	out, err := tc.runDevicectl(ctx, nil, "device", "info", "apps", "-d", udid, "-j", "-")
	if err != nil {
		return nil, err
	}
	return parseDevicectlApps(out)
}

func parseDevicectlApps(raw []byte) ([]AppInfo, error) {
	if idx := bytes.IndexByte(raw, '{'); idx > 0 {
		raw = raw[idx:]
	}
	var payload struct {
		Result struct {
			Apps []struct {
				BundleIdentifier string `json:"bundleIdentifier"`
				Name             string `json:"name"`
				AppClip          bool   `json:"appClip"`
				Hidden           bool   `json:"hidden"`
				Internal         bool   `json:"internal"`
				URL              string `json:"url"`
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
		typ := "user"
		if a.Internal {
			typ = "system"
		}
		out = append(out, AppInfo{
			BundleID: a.BundleIdentifier,
			Name:     a.Name,
			Type:     typ,
			Path:     a.URL,
		})
	}
	slices.SortStableFunc(out, func(a, b AppInfo) int {
		if a.Type != b.Type {
			if a.Type == "user" {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.BundleID, b.BundleID)
	})
	return out, nil
}

// ListRuntimes 通过 simctl list runtimes -j 列出本机已安装的 Simulator Runtime 映射（按平台与版本降序排列）。
func (tc Toolchain) ListRuntimes(ctx context.Context) ([]RuntimeInfo, error) {
	out, err := tc.runSimctl(ctx, nil, "list", "runtimes", "-j")
	if err != nil {
		return nil, err
	}
	return parseSimctlRuntimes(out)
}

func parseSimctlRuntimes(raw []byte) ([]RuntimeInfo, error) {
	var payload struct {
		Runtimes []struct {
			Identifier   string `json:"identifier"`
			Name         string `json:"name"`
			Version      string `json:"version"`
			BuildVersion string `json:"buildversion"`
			Platform     string `json:"platform"`
			IsAvailable  bool   `json:"isAvailable"`
		} `json:"runtimes"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse simctl runtimes: %w", err)
	}
	out := make([]RuntimeInfo, 0, len(payload.Runtimes))
	for _, r := range payload.Runtimes {
		if r.Identifier == "" && r.Name == "" {
			continue
		}
		out = append(out, RuntimeInfo{
			Identifier:   r.Identifier,
			Name:         r.Name,
			Version:      r.Version,
			BuildVersion: r.BuildVersion,
			Platform:     r.Platform,
			Available:    r.IsAvailable,
		})
	}
	slices.SortStableFunc(out, func(a, b RuntimeInfo) int {
		if a.Available != b.Available {
			if a.Available {
				return -1
			}
			return 1
		}
		aIOS := strings.EqualFold(a.Platform, "iOS") || strings.HasPrefix(strings.ToLower(a.Name), "ios")
		bIOS := strings.EqualFold(b.Platform, "iOS") || strings.HasPrefix(strings.ToLower(b.Name), "ios")
		if aIOS != bIOS {
			if aIOS {
				return -1
			}
			return 1
		}
		if c := compareVersionNums(parseVersionNums(b.Version), parseVersionNums(a.Version)); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out, nil
}

// ReadLogs 读取模拟器最近日志（通过 simctl spawn log show）。
func (tc Toolchain) ReadLogs(ctx context.Context, udid, last, predicate string, maxLines int) (string, error) {
	if last == "" {
		last = "30s"
	}
	args := []string{"spawn", udid, "log", "show", "--style", "compact", "--last", last}
	if strings.TrimSpace(predicate) != "" {
		args = append(args, "--predicate", predicate)
	}
	out, err := tc.runSimctl(ctx, nil, args...)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n"), nil
}
