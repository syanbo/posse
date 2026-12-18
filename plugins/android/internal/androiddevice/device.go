package androiddevice

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type Bridge interface {
	DeviceCommand(context.Context, string, ...string) (string, error)
}

type Device struct {
	Bridge Bridge
	Serial string
}

func (d Device) run(ctx context.Context, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if d.Serial == "" || d.Bridge == nil {
		return "", errors.New("select an Android device")
	}
	return d.Bridge.DeviceCommand(ctx, d.Serial, args...)
}

// adb shell 会用空格重组本机的 argv，动态值必须按手机 shell 的语法转义。
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

var component = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.]*/[A-Za-z0-9_.$]+$`)

func (d Device) activities(ctx context.Context) ([]string, error) {
	out, err := d.run(ctx, "shell", "cmd", "package", "query-activities", "--components", "--user", "current", "-a", "android.intent.action.MAIN", "-c", "android.intent.category.LAUNCHER")
	if err != nil {
		return nil, err
	}
	var apps []string
	for _, line := range strings.Split(out, "\n") {
		item := strings.TrimSpace(line)
		if component.MatchString(item) {
			apps = append(apps, item)
		}
	}
	if len(apps) == 0 && strings.TrimSpace(out) != "" && !strings.Contains(out, "No activities found") {
		return nil, errors.New("Android did not return a launcher activity list")
	}
	slices.Sort(apps)
	return slices.Compact(apps), nil
}

func startResult(out string, err error) error {
	return startResultMode(out, err, false)
}

func startResultMode(out string, err error, noWait bool) error {
	if err != nil {
		return err
	}
	confirmed := false
	for _, line := range strings.Split(out, "\n") {
		s := strings.TrimSpace(line)
		if s == "Status: ok" {
			confirmed = true
			continue
		}
		if strings.HasPrefix(s, "Starting:") {
			if noWait {
				confirmed = true
			}
			continue
		}
		if strings.HasPrefix(s, "Activity:") ||
			strings.HasPrefix(s, "ThisTime:") || strings.HasPrefix(s, "TotalTime:") ||
			strings.HasPrefix(s, "WaitTime:") || strings.HasPrefix(s, "LaunchState:") {
			continue
		}
		if strings.HasPrefix(s, "Error") || strings.Contains(s, "Exception") || strings.HasPrefix(s, "Status: timeout") {
			return fmt.Errorf("Android activity: %s", s)
		}
	}
	if !confirmed {
		return errors.New("Android did not confirm the activity launch")
	}
	return nil
}

func (d Device) Launch(ctx context.Context, activity string) error {
	return d.LaunchWithOptions(ctx, activity, false)
}

// LaunchWithOptions 启动指定组件；noWait 为 true 时不传 -W，便于测试冷启动竞态。
func (d Device) LaunchWithOptions(ctx context.Context, activity string, noWait bool) error {
	if !component.MatchString(activity) {
		return errors.New("invalid Android launcher activity")
	}
	args := []string{"shell", "am", "start"}
	if !noWait {
		args = append(args, "-W")
	}
	args = append(args, "--user", "current", "-a", "android.intent.action.MAIN", "-c", "android.intent.category.LAUNCHER", "-n", quote(activity))
	out, err := d.run(ctx, args...)
	return startResultMode(out, err, noWait)
}

func (d Device) Hotspot(ctx context.Context) error {
	return startResult(d.run(ctx, "shell", "am", "start", "-W", "--user", "current", "-a", "android.settings.TETHER_SETTINGS"))
}

func (d Device) Reboot(ctx context.Context) error {
	_, err := d.run(ctx, "reboot")
	return err
}

func (d Device) Touches(ctx context.Context) (bool, error) {
	out, err := d.run(ctx, "shell", "settings", "--user", "current", "get", "system", "show_touches")
	switch strings.TrimSpace(out) {
	case "0", "null":
		return false, err
	case "1":
		return true, err
	}
	if err != nil {
		return false, err
	}
	return false, errors.New("Android did not return the touch feedback setting")
}

func (d Device) SetTouches(ctx context.Context, on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	if _, err := d.run(ctx, "shell", "settings", "--user", "current", "put", "system", "show_touches", v); err != nil {
		return err
	}
	got, err := d.Touches(ctx)
	if err == nil && got != on {
		return errors.New("Android did not apply the touch feedback setting")
	}
	return err
}

type Entry struct {
	Name      string
	Directory bool
}

func validPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && utf8.ValidString(p) && !strings.ContainsRune(p, 0)
}

func (d Device) Files(ctx context.Context, dir string) ([]Entry, error) {
	if !validPath(dir) {
		return nil, errors.New("invalid Android file path")
	}
	// NUL 分隔保留空格、换行和以减号开头的文件名。将目录枚举限制为一层。
	const list = `cd "$1" && [ -r . ] || exit 1; count=0; for f in ./* ./.[!.]* ./..?*; do if [ -d "$f" ]; then t=d; elif [ -f "$f" ]; then t=f; else continue; fi; count=$((count+1)); [ "$count" -le 10000 ] || exit 2; printf '%s%s\000' "$t" "${f#./}"; done`
	out, err := d.run(ctx, "shell", "sh", "-c", quote(list), "_", quote(dir))
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, v := range strings.Split(out, "\x00") {
		if len(v) < 2 || !utf8.ValidString(v) || (v[0] != 'd' && v[0] != 'f') || strings.Contains(v[1:], "/") || v[1:] == "." || v[1:] == ".." {
			continue
		}
		entries = append(entries, Entry{v[1:], v[0] == 'd'})
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		if a.Directory != b.Directory {
			if a.Directory {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return entries, nil
}

type DisplayPowerState int

const (
	DisplayUnknown DisplayPowerState = iota
	DisplayOn
	DisplayOff
)

// PowerWakefulness 仅读取 dumpsys power 的 mWakefulness 休眠状态，不回退到物理主屏显示电源状态。
// 息屏控制期间物理主屏已由 scrcpy 熄灭，需用本接口区分系统真实休眠与深色界面。
func (d Device) PowerWakefulness(ctx context.Context) (DisplayPowerState, error) {
	out, err := d.run(ctx, "shell", "dumpsys", "power")
	if err != nil {
		return DisplayUnknown, err
	}
	return parsePowerWakefulness(out), nil
}

// DisplayPower 优先解析 dumpsys power 的 mWakefulness，失败时回退 dumpsys display 主屏状态。
func (d Device) DisplayPower(ctx context.Context) (DisplayPowerState, error) {
	if st, err := d.PowerWakefulness(ctx); err == nil {
		if st != DisplayUnknown {
			return st, nil
		}
	} else if ctx.Err() != nil {
		return DisplayUnknown, ctx.Err()
	}
	out, err := d.run(ctx, "shell", "dumpsys", "display")
	if err != nil {
		return DisplayUnknown, err
	}
	return parseDisplayState(out), nil
}

func parsePowerWakefulness(out string) DisplayPowerState {
	for _, line := range strings.Split(out, "\n") {
		idx := strings.Index(line, "mWakefulness=")
		if idx < 0 {
			continue
		}
		val := strings.TrimSpace(line[idx+len("mWakefulness="):])
		if cut := strings.IndexAny(val, " \t\r,;"); cut >= 0 {
			val = val[:cut]
		}
		switch strings.ToUpper(val) {
		case "ASLEEP", "DOZING", "GOINGTOSLEEP":
			return DisplayOff
		case "AWAKE", "DREAMING":
			return DisplayOn
		}
	}
	return DisplayUnknown
}

func parseDisplayState(out string) DisplayPowerState {
	inPrimary := false
	for _, line := range strings.Split(out, "\n") {
		s := strings.TrimSpace(line)
		if strings.Contains(s, "Display Id=0") || strings.Contains(s, "mDisplayId=0") {
			inPrimary = true
		} else if strings.Contains(s, "Display Id=") || strings.Contains(s, "mDisplayId=") {
			inPrimary = false
		}
		if !inPrimary {
			continue
		}
		for _, prefix := range []string{"Display State=", "mState="} {
			if idx := strings.Index(s, prefix); idx >= 0 {
				val := strings.TrimSpace(s[idx+len(prefix):])
				if cut := strings.IndexAny(val, " \t\r,;"); cut >= 0 {
					val = val[:cut]
				}
				switch strings.ToUpper(val) {
				case "OFF", "DOZE", "DOZE_SUSPEND":
					return DisplayOff
				case "ON", "ON_SUSPEND":
					return DisplayOn
				}
			}
		}
	}
	return DisplayUnknown
}

// ScreenProtected 检测当前黑帧是否来自安全键盘或 FLAG_SECURE 防截屏页面。
func (d Device) ScreenProtected(ctx context.Context) (bool, error) {
	if out, err := d.run(ctx, "shell", "settings", "get", "global", "secure_input_status"); err == nil && strings.TrimSpace(out) == "1" {
		return true, nil
	} else if ctx.Err() != nil {
		return false, ctx.Err()
	}
	out, err := d.run(ctx, "exec-out", "screencap", "-p")
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, nil
	}
	// 受 FLAG_SECURE 保护时，screencap -p 返回空字节流（正常 PNG 至少含 8 字节签名）。
	return len(out) == 0, nil
}

// EnsureDir 确保设备上的目标目录存在。
func (d Device) EnsureDir(ctx context.Context, dir string) error {
	if !validPath(dir) {
		return errors.New("invalid Android file path")
	}
	_, err := d.run(ctx, "shell", "mkdir", "-p", quote(dir))
	return err
}

// ScanMedia 触发 Android MediaStore 扫描指定文件，让上传的媒体在相册立即可见。
func (d Device) ScanMedia(ctx context.Context, remotePath string) error {
	if !validPath(remotePath) {
		return errors.New("invalid Android file path")
	}
	_, err := d.run(ctx, "shell", "content", "call", "--uri", "content://media", "--method", "scan_file", "--arg", quote(remotePath))
	return err
}
