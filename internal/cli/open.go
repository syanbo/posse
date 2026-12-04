package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"posse/internal/cliinstall"
	"posse/internal/daemon"
	"posse/internal/rpc"
)

type appOpenParams struct {
	Items []cliinstall.OpenItem `json:"items"`
	Focus bool                  `json:"focus"`
}

type appOpenItemResult struct {
	Path        string `json:"path"`
	Kind        string `json:"kind"` // "project", "workspace", "file", "preview"
	ProjectID   string `json:"projectId,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Created     bool   `json:"created,omitempty"`
}

type appOpenResult struct {
	Results []appOpenItemResult `json:"results"`
}

// launchAppWindow 在冷启动时拉起 Posse 窗口（单测可替换）。
var launchAppWindow = defaultLaunchAppWindow

func lookupOpenCommand() *command {
	for i := range commands {
		if commands[i].name == "open" {
			return &commands[i]
		}
	}
	return nil
}

// hasBuiltinPrefix 报告 word 是否为任意内置一级或多词命令的首词，防止敲错子命令时误把同名目录当项目打开。
func hasBuiltinPrefix(word string) bool {
	for _, c := range commands {
		if c.name == word || strings.HasPrefix(c.name, word+" ") {
			return true
		}
	}
	return false
}

// implicitOpenArgs 识别显式路径（.、..、./、../、/、~/）、-- 开头或 posse:// URL 的快捷打开语法。
func implicitOpenArgs(rest []string) ([]string, bool) {
	if len(rest) == 0 {
		return nil, false
	}
	if rest[0] == "--" {
		if len(rest) > 1 {
			return rest, true
		}
		return nil, false
	}
	if isExplicitOpenToken(rest[0]) {
		return rest, true
	}
	return nil, false
}

func isExplicitOpenToken(s string) bool {
	if cliinstall.IsOpenURL(s) {
		return true
	}
	if s == "." || s == ".." || s == "~" {
		return true
	}
	if strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~/") {
		return true
	}
	return false
}

// existingPathOpenArgs 兜底识别当前目录下实际存在的相对路径或 file:line[:col]（仅在未命中内置前缀与插件命令后调用）。
func existingPathOpenArgs(rest []string) ([]string, bool) {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return nil, false
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, false
	}
	first := rest[0]
	cand := filepath.Join(cwd, first)
	if _, err := os.Stat(cand); err == nil {
		return rest, true
	}
	if base, _, _, ok := cliinstall.SplitPathLocation(first); ok {
		if fi, err := os.Stat(filepath.Join(cwd, base)); err == nil && !fi.IsDir() {
			return rest, true
		}
	}
	return nil, false
}

func cmdOpen(e *env, args []string) error {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	line := fs.Int("line", 0, "")
	timeout := fs.Duration("timeout", 15*time.Second, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "open"); err != nil {
		return err
	}
	if *line < 0 {
		return fmt.Errorf("invalid --line %d", *line)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	userHome, _ := os.UserHomeDir()
	items := make([]cliinstall.OpenItem, 0, len(pos))
	for _, raw := range pos {
		parsed, err := resolveOpenArg(raw, cwd, userHome)
		if err != nil {
			return err
		}
		items = append(items, parsed...)
	}
	if *line > 0 && len(items) > 0 && items[0].Line == 0 {
		items[0].Line = *line
	}
	return e.sendAppOpen(items, *timeout)
}

func resolveOpenArg(raw, cwd, userHome string) ([]cliinstall.OpenItem, error) {
	if cliinstall.IsOpenURL(raw) {
		items, err := cliinstall.ParseOpenURL(raw, userHome)
		if err != nil {
			return nil, err
		}
		for i := range items {
			if err := validateOpenPath(items[i].Path, items[i].Line > 0); err != nil {
				return nil, err
			}
		}
		return items, nil
	}
	if raw == "" || strings.ContainsRune(raw, 0) {
		return nil, errors.New("path cannot be empty or contain NUL")
	}
	abs, err := resolveLocalArgPath(raw, cwd, userHome)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(abs); err == nil {
		if err := validateOpenStat(abs, fi, false); err != nil {
			return nil, err
		}
		return []cliinstall.OpenItem{{Path: abs}}, nil
	}
	// 原路径不存在时，尝试拆分末尾 :line 或 :line:col。
	if base, line, col, ok := cliinstall.SplitPathLocation(raw); ok {
		absBase, err := resolveLocalArgPath(base, cwd, userHome)
		if err == nil {
			if fi, err := os.Stat(absBase); err == nil {
				if err := validateOpenStat(absBase, fi, true); err != nil {
					return nil, err
				}
				return []cliinstall.OpenItem{{Path: absBase, Line: line, Col: col}}, nil
			}
		}
	}
	return nil, fmt.Errorf("path not found: %s", raw)
}

func resolveLocalArgPath(p, cwd, userHome string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if userHome == "" {
			return "", errors.New("cannot locate home directory")
		}
		if p == "~" {
			return filepath.Clean(userHome), nil
		}
		return filepath.Clean(filepath.Join(userHome, strings.TrimPrefix(p, "~/"))), nil
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), nil
	}
	return filepath.Clean(filepath.Join(cwd, p)), nil
}

func validateOpenPath(path string, needRegular bool) error {
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("path not found: %s", path)
		}
		return err
	}
	return validateOpenStat(path, fi, needRegular)
}

func validateOpenStat(path string, fi os.FileInfo, needRegular bool) error {
	if fi.IsDir() {
		if needRegular {
			return fmt.Errorf("line number is only valid for regular files: %s", path)
		}
		return nil
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("unsupported file type (must be a folder or regular file): %s", path)
	}
	return nil
}

func (e *env) sendAppOpen(items []cliinstall.OpenItem, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	req := appOpenParams{Items: items, Focus: true}
	var raw json.RawMessage
	err := e.callApp(timeout, "app.open", req, &raw)
	if isNoWindowErr(err) {
		if launchErr := launchAppWindow(e.home); launchErr != nil {
			return launchErr
		}
		raw, err = e.waitAndCallAppOpen(req, timeout)
	}
	if err != nil {
		return err
	}
	var res appOpenResult
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &res); err != nil {
			return err
		}
	}
	return e.emit(raw, func() {
		for _, r := range res.Results {
			fmt.Fprintf(e.out, "%s\t%s\n", r.Kind, r.Path)
		}
	})
}

func isNoWindowErr(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == codeNoWindow
}

func (e *env) waitAndCallAppOpen(req appOpenParams, timeout time.Duration) (json.RawMessage, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	waitBudget := min(timeout, 10*time.Second)
	deadline := time.Now().Add(waitBudget)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return nil, rpc.Errorf(rpc.CodeTimeout, "timed out waiting for the Posse window to start")
		}
		var raw json.RawMessage
		err := e.callApp(timeout, "app.open", req, &raw)
		if err == nil {
			return raw, nil
		}
		if !isNoWindowErr(err) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func defaultLaunchAppWindow(home string) error {
	if runtime.GOOS != "darwin" {
		return errors.New("opening the Posse window from CLI is only supported on macOS")
	}
	exe, _ := os.Executable()
	userHome, _ := os.UserHomeDir()
	target := cliinstall.ResolveLaunchTarget(exe, userHome)
	args := buildOpenCommandArgs(target, home, daemon.ResolveHome(""))
	cmd := exec.Command("/usr/bin/open", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("failed to launch Posse: %s", msg)
		}
		return fmt.Errorf("failed to launch Posse: %w", err)
	}
	return nil
}

// buildOpenCommandArgs 构造 /usr/bin/open 参数：默认 home 不传 -n（复用单实例消解并发冷启动竞态）；
// 显式使用非默认 POSSE_HOME 时传 -n 与 --env POSSE_HOME=<home>（只透传必要的隔离变量，不继承终端上下文）。
func buildOpenCommandArgs(target cliinstall.LaunchTarget, home, defaultHome string) []string {
	var args []string
	customHome := home != "" && defaultHome != "" && !sameCleanPath(home, defaultHome)
	if customHome {
		args = append(args, "-n", "--env", "POSSE_HOME="+home)
		for _, key := range []string{"POSSE_MOBILE_PORT", "POSSE_ALLOW_DAILY"} {
			if val := os.Getenv(key); val != "" {
				args = append(args, "--env", key+"="+val)
			}
		}
	}
	if target.Bundle != "" {
		args = append(args, "-a", target.Bundle)
	} else if target.BundleID != "" {
		args = append(args, "-b", target.BundleID)
	}
	return args
}

func sameCleanPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ra, err := filepath.EvalSymlinks(ca); err == nil {
		ca = filepath.Clean(ra)
	}
	if rb, err := filepath.EvalSymlinks(cb); err == nil {
		cb = filepath.Clean(rb)
	}
	if ca == cb {
		return true
	}
	return runtime.GOOS == "darwin" && strings.EqualFold(ca, cb)
}
