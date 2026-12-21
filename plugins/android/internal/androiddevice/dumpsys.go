package androiddevice

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	propKeyRe     = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	digitsOnlyRe  = regexp.MustCompile(`^[0-9]+$`)
	sfLayerNameRe = regexp.MustCompile(`^[A-Za-z0-9_./#$:@()\[\] -]{1,200}$`)
	getpropLineRe = regexp.MustCompile(`^\[([^\]]+)\]: \[(.*)\]$`)
)

type DumpsysOptions struct {
	Grep      string
	Regex     bool
	TailLines int
	MaxBytes  int
}

type DumpsysResult struct {
	Service    string   `json:"service"`
	Args       []string `json:"args,omitempty"`
	Content    string   `json:"content"`
	ShownBytes int      `json:"shownBytes"`
	Truncated  bool     `json:"truncated"`
}

// ValidateDumpsysArgs 按「服务 + 子参数语法」双层白名单校验只读 dumpsys 调用，
// 拒绝 battery set/unplug、gfxinfo reset、SurfaceFlinger --latency-clear、activity service、meminfo --unreachable 等隐式写或侵入参数。
func ValidateDumpsysArgs(service string, args []string) error {
	service = strings.TrimSpace(service)
	if service == "" {
		return errors.New("dumpsys service required (allowed: window, display, input, power, battery, SurfaceFlinger, gfxinfo, activity, meminfo, package)")
	}
	for _, a := range args {
		if strings.ContainsAny(a, "\x00\n\r") {
			return fmt.Errorf("invalid dumpsys argument %q", a)
		}
	}
	switch service {
	case "window":
		if len(args) == 0 {
			return nil
		}
		if len(args) == 1 {
			switch args[0] {
			case "windows", "displays", "policy", "visible":
				return nil
			}
		}
		return fmt.Errorf("dumpsys window only allows no args or one of: windows, displays, policy, visible (got %v)", args)

	case "display", "input", "power", "battery":
		if len(args) == 0 {
			return nil
		}
		return fmt.Errorf("dumpsys %s does not accept sub-arguments in read-only mode (got %v)", service, args)

	case "SurfaceFlinger":
		if len(args) == 0 {
			return nil
		}
		if len(args) == 1 && args[0] == "--list" {
			return nil
		}
		if len(args) == 2 && args[0] == "--latency" && !strings.HasPrefix(args[1], "-") && sfLayerNameRe.MatchString(args[1]) {
			return nil
		}
		return fmt.Errorf("dumpsys SurfaceFlinger only allows no args, --list, or --latency <layer> (got %v)", args)

	case "gfxinfo":
		if len(args) == 1 && packageNameRe.MatchString(args[0]) {
			return nil
		}
		if len(args) == 2 && packageNameRe.MatchString(args[0]) && args[1] == "framestats" {
			return nil
		}
		return fmt.Errorf("dumpsys gfxinfo only allows <package> [framestats] (got %v)", args)

	case "activity":
		if len(args) == 1 {
			switch args[0] {
			case "activities", "top", "processes", "recents", "lastanr", "exit-info":
				return nil
			}
		}
		if len(args) == 2 && args[0] == "exit-info" && packageNameRe.MatchString(args[1]) {
			return nil
		}
		return fmt.Errorf("dumpsys activity only allows activities|top|processes|recents|lastanr|exit-info [pkg] (got %v)", args)

	case "meminfo":
		if len(args) == 0 {
			return nil
		}
		if len(args) == 1 && (packageNameRe.MatchString(args[0]) || digitsOnlyRe.MatchString(args[0])) {
			return nil
		}
		return fmt.Errorf("dumpsys meminfo only allows no args or <package|pid> (got %v)", args)

	case "package":
		if len(args) == 1 && packageNameRe.MatchString(args[0]) {
			return nil
		}
		return fmt.Errorf("dumpsys package only allows <package> (got %v)", args)

	default:
		return fmt.Errorf("unsupported read-only dumpsys service %q (allowed: window, display, input, power, battery, SurfaceFlinger, gfxinfo, activity, meminfo, package)", service)
	}
}

// Dumpsys 执行受控只读 dumpsys 查询，并在设备端完成 grep/tail/截断以控制内存与输出体量。
func (d Device) Dumpsys(ctx context.Context, service string, args []string, opts DumpsysOptions) (DumpsysResult, error) {
	service = strings.TrimSpace(service)
	if err := ValidateDumpsysArgs(service, args); err != nil {
		return DumpsysResult{}, err
	}
	if strings.ContainsAny(opts.Grep, "\x00\n\r") {
		return DumpsysResult{}, errors.New("invalid grep pattern")
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 256 * 1024
	}
	if maxBytes > 1024*1024 {
		maxBytes = 1024 * 1024
	}
	tailN := opts.TailLines
	if tailN < 0 {
		tailN = 0
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}

	var cmdParts []string
	cmdParts = append(cmdParts, "dumpsys", quote(service))
	for _, a := range args {
		cmdParts = append(cmdParts, quote(a))
	}
	dumpCmd := strings.Join(cmdParts, " ")
	limitPlusOne := strconv.Itoa(maxBytes + 1)

	var (
		out string
		err error
	)
	switch {
	case opts.Grep == "" && tailN == 0:
		script := dumpCmd + ` 2>&1 | head -c "$1"`
		out, err = d.run(ctx, "shell", "sh", "-c", quote(script), "_", limitPlusOne)
	case opts.Grep == "" && tailN > 0:
		script := dumpCmd + ` 2>&1 | tail -n "$1" | tail -c "$2"`
		out, err = d.run(ctx, "shell", "sh", "-c", quote(script), "_", strconv.Itoa(tailN), limitPlusOne)
	case opts.Grep != "" && tailN > 0:
		flag := "-F"
		validate := ""
		if opts.Regex {
			flag = "-E"
			validate = `grep -E -- "$1" /dev/null >/dev/null 2>&1; rc=$?; [ "$rc" -le 1 ] || exit "$rc"; `
		}
		script := validate + `(` + dumpCmd + ` 2>&1 | grep ` + flag + ` -- "$1" 2>/dev/null || true) | tail -n "$2" | tail -c "$3"`
		out, err = d.run(ctx, "shell", "sh", "-c", quote(script), "_", quote(opts.Grep), strconv.Itoa(tailN), limitPlusOne)
	default: // opts.Grep != "" && tailN == 0
		flag := "-F"
		validate := ""
		if opts.Regex {
			flag = "-E"
			validate = `grep -E -- "$1" /dev/null >/dev/null 2>&1; rc=$?; [ "$rc" -le 1 ] || exit "$rc"; `
		}
		script := validate + `(` + dumpCmd + ` 2>&1 | grep ` + flag + ` -- "$1" 2>/dev/null || true) | head -c "$2"`
		out, err = d.run(ctx, "shell", "sh", "-c", quote(script), "_", quote(opts.Grep), limitPlusOne)
	}
	if err != nil {
		return DumpsysResult{}, err
	}
	data := []byte(out)
	truncated := false
	if len(data) > maxBytes {
		truncated = true
		if tailN > 0 {
			data = trimLeadingPartialUTF8(data[len(data)-maxBytes:])
		} else {
			data = trimTrailingPartialUTF8(data[:maxBytes])
		}
	}
	return DumpsysResult{
		Service:    service,
		Args:       slices.Clone(args),
		Content:    string(data),
		ShownBytes: len(data),
		Truncated:  truncated,
	}, nil
}

// PropValue 只读查询单个系统属性（getprop <key>）。
func (d Device) PropValue(ctx context.Context, key string) (string, error) {
	key = strings.TrimSpace(key)
	if !propKeyRe.MatchString(key) {
		return "", fmt.Errorf("invalid Android property key %q", key)
	}
	out, err := d.run(ctx, "shell", "getprop", quote(key))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// Props 只读列举系统属性，可按前缀过滤。
func (d Device) Props(ctx context.Context, prefix string) (map[string]string, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix != "" && !propKeyRe.MatchString(prefix) {
		return nil, fmt.Errorf("invalid Android property prefix %q", prefix)
	}
	out, err := d.run(ctx, "shell", "getprop")
	if err != nil {
		return nil, err
	}
	props := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		m := getpropLineRe.FindStringSubmatch(line)
		if len(m) != 3 {
			continue
		}
		k, v := m[1], m[2]
		if prefix != "" && !strings.HasPrefix(k, prefix) {
			continue
		}
		props[k] = v
	}
	return props, nil
}
