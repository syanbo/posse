package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"posse/plugins/ios/internal/iosdevice"
)

type crashCLIOptions struct {
	UDID           string
	Process        string
	Since          time.Duration
	Limit          int
	Frames         int
	Latest         bool
	AllThreads     bool
	IncludeRetired bool
	Raw            bool
	Target         string
}

func parseCrashArgs(args []string) (crashCLIOptions, error) {
	var opts crashCLIOptions
	var pos []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-u", "--udid":
			if i+1 >= len(args) {
				return opts, errors.New("--udid requires a value")
			}
			i++
			opts.UDID = args[i]
		case "-p", "--process":
			if i+1 >= len(args) {
				return opts, errors.New("--process requires a value")
			}
			i++
			opts.Process = args[i]
		case "--since":
			if i+1 >= len(args) {
				return opts, errors.New("--since requires a duration (e.g. 30m, 2h, 7d)")
			}
			i++
			d, err := parseCrashDuration(args[i])
			if err != nil {
				return opts, fmt.Errorf("invalid --since %q: %w", args[i], err)
			}
			opts.Since = d
		case "--limit":
			if i+1 >= len(args) {
				return opts, errors.New("--limit requires an integer")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n <= 0 {
				return opts, fmt.Errorf("invalid --limit %q", args[i])
			}
			opts.Limit = n
		case "--frames":
			if i+1 >= len(args) {
				return opts, errors.New("--frames requires an integer")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil {
				return opts, fmt.Errorf("invalid --frames %q", args[i])
			}
			opts.Frames = n
		case "--latest":
			opts.Latest = true
		case "--all-threads":
			opts.AllThreads = true
		case "--include-retired":
			opts.IncludeRetired = true
		case "--raw":
			opts.Raw = true
		default:
			if strings.HasPrefix(args[i], "-") {
				return opts, fmt.Errorf("unknown crashes flag %q", args[i])
			}
			pos = append(pos, args[i])
		}
	}

	// 兼容旧式位置参数 `posse ios crashes <udid> [subDir|target]`。
	if opts.UDID == "" && len(pos) > 0 && looksLikeUDID(pos[0]) {
		opts.UDID = pos[0]
		pos = pos[1:]
	}
	if len(pos) > 0 {
		opts.Target = pos[0]
	}
	return opts, nil
}

func parseCrashDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return 0, errors.New("empty duration")
	}
	if strings.HasSuffix(s, "d") {
		days, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("invalid day duration %q", raw)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration %q", raw)
	}
	return d, nil
}

func isCrashFileTarget(target string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(target)))
	return ext == ".ips" || ext == ".crash"
}

func pickLatestPhysicalCrash(files []iosdevice.FileEntry, procFilter string) (string, error) {
	needle := strings.ToLower(strings.TrimSpace(procFilter))
	var cands []iosdevice.FileEntry
	for _, f := range files {
		if f.IsDir || !isCrashFileTarget(f.Name) {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(f.Name), needle) && !strings.Contains(strings.ToLower(f.Path), needle) {
			continue
		}
		cands = append(cands, f)
	}
	if len(cands) == 0 {
		if needle != "" {
			return "", fmt.Errorf("no physical device crash logs matching %q", procFilter)
		}
		return "", errors.New("no physical device crash logs found")
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].ModTime != cands[j].ModTime {
			return cands[i].ModTime > cands[j].ModTime
		}
		return cands[i].Name > cands[j].Name
	})
	return cands[0].Path, nil
}

func copyLocalFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}
