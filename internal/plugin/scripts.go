package plugin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Script 表示 $POSSE_HOME/scripts/ 下的单个可执行用户脚本（L1 零配置脚本命令）。
type Script struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Mode        string `json:"mode"` // "silent", "output", "toast"
	Path        string `json:"path"`
}

// DiscoverScripts 扫描 $POSSE_HOME/scripts/ 下所有具备可执行权限的普通文件并解析前 20 行注释元数据。
func DiscoverScripts(home string) ([]Script, error) {
	dir := ScriptsDir(home)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read scripts directory: %w", err)
	}
	var out []Script
	for _, de := range entries {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		fi, err := os.Stat(full)
		if err != nil || fi.IsDir() {
			continue
		}
		// 仅承诺具备可执行权限（chmod +x + shebang）的脚本零配置运行
		if fi.Mode()&0o111 == 0 {
			continue
		}
		sc := parseScriptHeader(full, name)
		out = append(out, sc)
	}
	slices.SortFunc(out, func(a, b Script) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// FindScript 按脚本名（不含扩展名或完整文件名）查找用户脚本。
func FindScript(home, name string) (Script, bool, error) {
	list, err := DiscoverScripts(home)
	if err != nil {
		return Script{}, false, err
	}
	for _, s := range list {
		if s.Name == name || filepath.Base(s.Path) == name {
			return s, true, nil
		}
	}
	return Script{}, false, nil
}

func parseScriptHeader(path, filename string) Script {
	base := strings.TrimSuffix(filename, filepath.Ext(filename))
	sc := Script{
		Name:  base,
		Title: base,
		Mode:  "output",
		Path:  path,
	}
	f, err := os.Open(path)
	if err != nil {
		return sc
	}
	defer f.Close()

	r := bufio.NewReader(f)
	for i := 0; i < 20; i++ {
		line, err := r.ReadString('\n')
		line = strings.TrimSpace(line)
		if meta, ok := extractPosseTag(line); ok {
			key, val, hasVal := strings.Cut(meta, " ")
			key = strings.TrimSuffix(key, ":")
			val = strings.TrimSpace(val)
			if hasVal && val != "" {
				switch key {
				case "title":
					sc.Title = val
				case "description":
					sc.Description = val
				case "mode":
					switch val {
					case "silent", "output", "toast":
						sc.Mode = val
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	return sc
}

func extractPosseTag(line string) (string, bool) {
	// 兼容 #、//、-- 注释前缀，读取 @posse.<key> <value>
	for _, prefix := range []string{"#", "//", "--"} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			rest = strings.TrimSpace(rest)
			if tag, ok := strings.CutPrefix(rest, "@posse."); ok {
				return strings.TrimSpace(tag), true
			}
		}
	}
	return "", false
}

// ScriptRunOptions 描述脚本执行上下文。
type ScriptRunOptions struct {
	Home        string
	Socket      string
	WorkspaceID string
	TerminalID  string
	Dir         string
	Args        []string
	UseLoginSh  bool // 从桌面窗口触发时开启，补齐 Finder 启动缺失的 Homebrew/用户 PATH
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
}

// RunScript 执行单文件用户脚本，透传参数和标准 POSSE_* 环境变量。
func RunScript(ctx context.Context, sc Script, opts ScriptRunOptions) error {
	var cmd *exec.Cmd
	if opts.UseLoginSh {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/zsh"
		}
		// 通过登录 shell 调用目标脚本并按位置参数传递 args，避免 shell 注入
		shArgs := append([]string{"-lc", `exec "$1" "${@:2}"`, "_", sc.Path}, opts.Args...)
		cmd = exec.CommandContext(ctx, shell, shArgs...)
	} else {
		cmd = exec.CommandContext(ctx, sc.Path, opts.Args...)
	}
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	env := append([]string{}, os.Environ()...)
	if opts.Home != "" {
		env = setEnv(env, "POSSE_HOME", opts.Home)
	}
	if opts.Socket != "" {
		env = setEnv(env, "POSSE_SOCKET", opts.Socket)
	}
	if opts.WorkspaceID != "" {
		env = setEnv(env, "POSSE_WORKSPACE_ID", opts.WorkspaceID)
	}
	if opts.TerminalID != "" {
		env = setEnv(env, "POSSE_TERMINAL_ID", opts.TerminalID)
	}
	env = setEnv(env, "POSSE_SCRIPT_NAME", sc.Name)
	cmd.Env = env
	cmd.Stdin = opts.Stdin
	cmd.Stdout = opts.Stdout
	cmd.Stderr = opts.Stderr
	return cmd.Run()
}

func setEnv(env []string, key, val string) []string {
	prefix := key + "="
	for i, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			env[i] = prefix + val
			return env
		}
	}
	return append(env, prefix+val)
}
