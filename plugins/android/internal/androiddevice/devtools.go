package androiddevice

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	packageNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.]*$`)
	activityRefRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9_]*(?:\.[A-Za-z0-9_]+)+)/([A-Za-z0-9_.$]+)`)
	logcatTagRe   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)
)

const maxLogcatBytes = 512 * 1024

type TopInfo struct {
	Package  string `json:"package"`
	Activity string `json:"activity"`
}

type LogcatOptions struct {
	Package string
	Level   string // V, D, I, W, E, F
	Tag     string
	Lines   int
	Since   time.Duration
	Clear   bool
}

// LaunchTarget 启动完整组件名（pkg/activity）或仅包名（自动解析主入口 Activity）。
func (d Device) LaunchTarget(ctx context.Context, target string) error {
	return d.LaunchTargetWithOptions(ctx, target, false)
}

// LaunchTargetWithOptions 启动指定包名或组件；noWait 为 true 时异步返回不等待首帧。
func (d Device) LaunchTargetWithOptions(ctx context.Context, target string, noWait bool) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New("specify an Android package or activity")
	}
	if strings.Contains(target, "/") {
		return d.LaunchWithOptions(ctx, target, noWait)
	}
	if !packageNameRe.MatchString(target) {
		return errors.New("invalid Android package name")
	}
	out, err := d.run(ctx, "shell", "cmd", "package", "resolve-activity", "--brief", "--user", "current", "-a", "android.intent.action.MAIN", "-c", "android.intent.category.LAUNCHER", quote(target))
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			item := strings.TrimSpace(line)
			if component.MatchString(item) {
				return d.LaunchWithOptions(ctx, item, noWait)
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// 部分系统精简了 resolve-activity，退回到 launcher 列表查询对应组件。
	activities, aerr := d.activities(ctx)
	if aerr == nil {
		prefix := target + "/"
		for _, act := range activities {
			if strings.HasPrefix(act, prefix) {
				return d.LaunchWithOptions(ctx, act, noWait)
			}
		}
	}
	return fmt.Errorf("no launcher activity found for %s", target)
}

func (d Device) StopApp(ctx context.Context, pkg string) error {
	pkg = strings.TrimSpace(pkg)
	if !packageNameRe.MatchString(pkg) {
		return errors.New("invalid Android package name")
	}
	_, err := d.run(ctx, "shell", "am", "force-stop", "--user", "current", quote(pkg))
	return err
}

func (d Device) OpenURL(ctx context.Context, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00 \t") {
		return errors.New("invalid URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return errors.New("URL must include a scheme")
	}
	return startResult(d.run(ctx, "shell", "am", "start", "-W", "--user", "current", "-a", "android.intent.action.VIEW", "-d", quote(raw)))
}

func (d Device) TopActivity(ctx context.Context) (TopInfo, error) {
	// 两段 grep 均追加 || true，避免第二段无匹配时整条命令返回 exit 1 丢弃第一段已抓到的 Activity。
	out, err := d.run(ctx, "shell", "(dumpsys activity activities 2>/dev/null | grep -E 'topResumedActivity|mResumedActivity|ResumedActivity' || true); (dumpsys window displays 2>/dev/null | grep -E 'mCurrentFocus|mFocusedApp' || true)")
	if err != nil {
		return TopInfo{}, err
	}
	info, ok := parseTopActivity(out)
	if !ok {
		return TopInfo{}, errors.New("unable to determine foreground Android activity")
	}
	return info, nil
}

func parseTopActivity(out string) (TopInfo, bool) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "null") {
			continue
		}
		m := activityRefRe.FindStringSubmatch(line)
		if len(m) == 3 {
			pkg, cls := m[1], m[2]
			if strings.HasPrefix(cls, ".") {
				cls = pkg + cls
			}
			return TopInfo{Package: pkg, Activity: pkg + "/" + cls}, true
		}
	}
	return TopInfo{}, false
}

func (d Device) Logcat(ctx context.Context, opts LogcatOptions) (string, error) {
	if opts.Clear {
		if _, err := d.run(ctx, "shell", "logcat", "-c"); err != nil {
			return "", err
		}
		return "", nil
	}
	args := []string{"shell", "logcat", "-d", "-v", "time"}
	if opts.Package != "" {
		pkg := strings.TrimSpace(opts.Package)
		if !packageNameRe.MatchString(pkg) {
			return "", errors.New("invalid Android package name")
		}
		// 经 shell 尾随 || true 区分“设备断连报错”与“进程未运行（空输出）”。
		pidOut, err := d.run(ctx, "shell", "pidof -s "+quote(pkg)+" 2>/dev/null || true")
		if err != nil {
			return "", err
		}
		pid := strings.TrimSpace(pidOut)
		if pid == "" {
			return "", fmt.Errorf("Android app %s is not running", pkg)
		}
		if _, err := strconv.Atoi(pid); err != nil {
			return "", fmt.Errorf("unexpected pid %q for %s", pid, pkg)
		}
		args = append(args, "--pid="+pid)
	}
	lines := opts.Lines
	if lines <= 0 {
		lines = 100
	}
	if lines > 2000 {
		lines = 2000
	}
	if opts.Since > 0 {
		// 使用设备本地时钟计算起点，失败时明确报错而非无限制拉回全量日志。
		epochOut, err := d.run(ctx, "shell", "date", "+%s")
		if err != nil {
			return "", err
		}
		sec, perr := strconv.ParseInt(strings.TrimSpace(epochOut), 10, 64)
		if perr != nil || sec <= 0 {
			return "", errors.New("failed to read Android device clock for --since")
		}
		sinceSec := sec - int64(opts.Since.Seconds())
		if sinceSec < 0 {
			sinceSec = 0
		}
		args = append(args, "-T", quote(strconv.FormatInt(sinceSec, 10)+".000"))
	} else {
		args = append(args, "-t", strconv.Itoa(lines))
	}

	level := strings.ToUpper(strings.TrimSpace(opts.Level))
	if level != "" {
		switch level {
		case "V", "D", "I", "W", "E", "F":
		default:
			return "", fmt.Errorf("invalid logcat level %q (use V, D, I, W, E, or F)", opts.Level)
		}
	}
	tag := strings.TrimSpace(opts.Tag)
	if tag != "" {
		if !logcatTagRe.MatchString(tag) {
			return "", errors.New("invalid logcat tag")
		}
		if level == "" {
			level = "V"
		}
		args = append(args, "-s", "--", quote(tag+":"+level))
	} else if level != "" {
		args = append(args, "--", quote("*:"+level))
	}

	out, err := d.run(ctx, args...)
	if err != nil {
		return "", err
	}
	if opts.Since > 0 {
		// -T 模式按时间截取，若条目仍超过 lines 上限则保留末尾 lines 行。
		split := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if len(split) > lines {
			out = strings.Join(split[len(split)-lines:], "\n") + "\n"
		}
	}
	if len(out) > maxLogcatBytes {
		out = out[len(out)-maxLogcatBytes:]
		if nl := strings.IndexByte(out, '\n'); nl >= 0 {
			out = out[nl+1:]
		}
	}
	return out, nil
}
