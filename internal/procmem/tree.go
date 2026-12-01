package procmem

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// TreeFootprint 是 pid 和它所有子孙进程的 phys_footprint 之和（字节）。
func TreeFootprint(pid int) uint64 {
	var sum uint64
	seen := map[int]bool{}
	stack := []int{pid}
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		sum += Footprint(p)
		stack = append(stack, Children(p)...)
	}
	return sum
}

// TreeFootprintBounded 在 ctx 与全局进程访问预算内累加 pid 及其子孙进程内存（字节）。
// 预算耗尽或 ctx 取消时提前停止并返回 truncated=true，避免深进程树拖慢常驻进程。
func TreeFootprintBounded(ctx context.Context, pid int, budget *int) (sum uint64, truncated bool) {
	if pid <= 0 {
		return 0, false
	}
	seen := map[int]bool{}
	stack := []int{pid}
	for len(stack) > 0 {
		if ctx != nil && ctx.Err() != nil {
			return sum, true
		}
		if budget != nil && *budget <= 0 {
			return sum, true
		}
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		if budget != nil {
			*budget--
		}
		sum += Footprint(p)
		stack = append(stack, Children(p)...)
	}
	return sum, false
}

// TruncateName 清理无效 UTF-8 后，按字符边界把短名裁到不超过 maxBytes 字节。
func TruncateName(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	s = strings.ToValidUTF8(s, "")
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// SafeExePath 规范化内核可执行文件完整路径，不读取任何启动参数，用于远端只读 RPC 防参数/凭据泄露。
func SafeExePath(exe string) string {
	exe = strings.TrimSpace(strings.ToValidUTF8(exe, ""))
	if exe == "" || strings.ContainsAny(exe, "\x00\r\n") {
		return ""
	}
	return filepath.Clean(exe)
}

// SafeExeName 只从内核可执行路径提取短名，不解析任何启动参数，用于远端只读 RPC 防参数/凭据泄露。
func SafeExeName(exe string) string {
	exe = SafeExePath(exe)
	if exe == "" {
		return ""
	}
	base := filepath.Base(exe)
	if base == "" || base == "." || base == "/" {
		return ""
	}
	return base
}

// SafeName 返回 pid 对应内核可执行文件的 basename，绝不读取 argv[1:]，避免向只读查看端泄露命令参数或内联脚本。
func SafeName(pid int) string {
	exe, _ := ExeArgs(pid)
	return SafeExeName(exe)
}

// launchers 是只负责启动别的程序的命令：起名时跳过它们，用后面真正运行的包或脚本。
var launchers = map[string]bool{
	"npm": true, "npx": true, "node": true, "bun": true, "bunx": true, "deno": true, "uv": true, "uvx": true,
	"pnpm": true, "yarn": true, "env": true, "exec": true, "run": true, "-c": true,
}

func isFilePathArg(a string) bool {
	if a == "" || strings.ContainsAny(a, "\x00\r\n") {
		return false
	}
	if strings.HasPrefix(a, "/") || strings.HasPrefix(a, "./") || strings.HasPrefix(a, "../") {
		return true
	}
	return strings.Contains(a, "/") && !strings.ContainsAny(a, " \t'\"()[]{};=&|<>") && !strings.Contains(a, "://")
}

func isScriptFileArg(a string) bool {
	if a == "" || strings.ContainsAny(a, "/\x00\r\n \t'\"()[]{};=&|<>") {
		return false
	}
	switch strings.ToLower(filepath.Ext(a)) {
	case ".js", ".mjs", ".cjs", ".ts", ".mts", ".cts", ".py":
		return true
	}
	return false
}

// Name 给进程起个短名字：argv 里第一个不是启动器、解释器或选项的参数，取最后一段路径，去掉版本号。
func Name(args []string) string {
	name, _ := nameAndPath("", args, nil)
	return name
}

// NameAndPath 同时返回进程的短名字与完整路径：经启动器或解释器拉起的脚本优先返回脚本路径，其余返回可执行文件路径。
// 命中相对路径且 cwd 为绝对路径时拼出完整路径。
func NameAndPath(exe string, args []string, cwd string) (name, path string) {
	return nameAndPath(exe, args, func() string { return cwd })
}

// Describe 返回进程的短名字与完整路径；仅在需要补全相对路径时才查询进程当前目录。
func Describe(pid int) (name, path string) {
	exe, args := ExeArgs(pid)
	return nameAndPath(exe, args, func() string { return Cwd(pid) })
}

func nameAndPath(exe string, args []string, getCwd func() string) (name, path string) {
	exe = SafeExePath(exe)
	var (
		cwdLoaded bool
		cwdVal    string
	)
	cwd := func() string {
		if !cwdLoaded {
			cwdLoaded = true
			if getCwd != nil {
				cwdVal = SafeExePath(getCwd())
			}
		}
		return cwdVal
	}
	resolve := func(p string) string {
		p = SafeExePath(p)
		if p == "" {
			return ""
		}
		if !filepath.IsAbs(p) {
			if dir := cwd(); dir != "" && filepath.IsAbs(dir) {
				return filepath.Join(dir, p)
			}
		}
		return p
	}
	fallbackPath := func(rawArgs []string) string {
		if exe != "" {
			return resolve(exe)
		}
		if len(rawArgs) > 0 && isFilePathArg(rawArgs[0]) {
			return resolve(rawArgs[0])
		}
		return ""
	}

	// npm 这类程序会改写进程标题：整条命令挤在第一个参数里，后面的参数清成空串
	clean := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "" })
	retitled := false
	if len(clean) == 1 && strings.Contains(clean[0], " ") && !strings.HasPrefix(clean[0], "/") {
		clean = strings.Fields(clean[0])
		retitled = true
	}
	for i, a := range clean {
		base := filepath.Base(a)
		if strings.HasPrefix(a, "-") || launchers[base] || strings.HasPrefix(base, "python") || strings.HasPrefix(base, "Python") {
			continue
		}
		if strings.HasPrefix(a, "@") {
			// npm 包名：@scope/name@1.2.3
			if at := strings.LastIndex(a, "@"); at > 0 {
				a = a[:at]
			}
			return a, fallbackPath(clean)
		}
		if i == 0 || strings.Contains(a, "/") || !strings.Contains(a, " ") {
			name = strings.TrimSuffix(strings.TrimSuffix(base, ".js"), ".py")
			if i > 0 && !retitled {
				if isFilePathArg(a) {
					return name, resolve(a)
				}
				if isScriptFileArg(a) {
					if dir := cwd(); dir != "" && filepath.IsAbs(dir) {
						return name, filepath.Join(dir, a)
					}
				}
			}
			return name, fallbackPath(clean)
		}
	}
	if len(clean) > 0 {
		return filepath.Base(clean[0]), fallbackPath(clean)
	}
	return SafeExeName(exe), fallbackPath(nil)
}
