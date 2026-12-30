package procmem

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFootprint(t *testing.T) {
	if fp := Footprint(os.Getpid()); fp < 1<<20 || fp > 1<<34 {
		t.Fatalf("implausible footprint %d", fp)
	}
}

func TestResidentMatchesPS(t *testing.T) {
	rss := Resident(os.Getpid()) >> 10
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Skip("ps unavailable:", err)
	}
	kb, _ := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	// 两次读取之间内存会有小幅变化
	if rss < kb/2 || rss > kb*2 {
		t.Fatalf("Resident %d KB, ps %d KB", rss, kb)
	}
}

// 子进程的内存算进进程树。
func TestTreeFootprint(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "sleep 30 & wait")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	var kids []int
	for range 50 {
		if kids = Children(cmd.Process.Pid); len(kids) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(kids) == 0 {
		t.Fatal("child of sh not listed")
	}
	self, tree := Footprint(cmd.Process.Pid), TreeFootprint(cmd.Process.Pid)
	if self == 0 || tree <= self {
		t.Fatalf("tree %d should exceed sh alone %d", tree, self)
	}
	for _, k := range kids {
		exec.Command("kill", strconv.Itoa(k)).Run()
	}
}

func TestOpenFiles(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "held.lock")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Stdin = f
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if files := OpenFiles(cmd.Process.Pid); !slices.Contains(files, path) {
		t.Fatalf("%s not in %q", path, files)
	}
	if files := OpenFiles(-1); files != nil {
		t.Fatalf("invalid pid: %q", files)
	}
}

func TestArgsAndName(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if args := Args(cmd.Process.Pid); len(args) != 2 || args[1] != "30" {
		t.Fatalf("args %q", args)
	}
	for in, want := range map[string]string{
		"npm exec @sentry/mcp-server@0.42.0":                        "@sentry/mcp-server",
		"node /Users/x/.npm/_npx/3d5/node_modules/.bin/sentry-mcp":  "sentry-mcp",
		"/usr/bin/python3 -I /Users/x/.local/bin/codex-cu-mcp":      "codex-cu-mcp",
		"/Applications/iPhoneUse.app/Contents/MacOS/iphone-use-mcp": "iphone-use-mcp",
		"claude --settings /x/hooks.json":                           "claude",
	} {
		if got := Name(strings.Fields(in)); got != want {
			t.Errorf("Name(%q) = %q, want %q", in, got, want)
		}
	}
	// 改写过的进程标题：整条命令是一个参数
	if got := Name([]string{"npm exec @mobilenext/mobile-mcp@latest", "", "", ""}); got != "@mobilenext/mobile-mcp" {
		t.Errorf("retitled npm: %q", got)
	}
}

func TestNameAndPathAndDescribe(t *testing.T) {
	cases := []struct {
		exe      string
		args     []string
		cwd      string
		wantName string
		wantPath string
	}{
		{
			exe:      "/Users/x/.local/bin/agy",
			args:     []string{"agy", "--model", "gemini"},
			wantName: "agy",
			wantPath: "/Users/x/.local/bin/agy",
		},
		{
			exe:      "/bin/zsh",
			args:     []string{"-zsh"},
			wantName: "-zsh",
			wantPath: "/bin/zsh",
		},
		{
			exe:      "/Users/x/.nvm/versions/node/v22/bin/node",
			args:     []string{"node", "/Users/x/.npm/_npx/3d5/node_modules/.bin/sentry-mcp"},
			wantName: "sentry-mcp",
			wantPath: "/Users/x/.npm/_npx/3d5/node_modules/.bin/sentry-mcp",
		},
		{
			exe:      "/usr/bin/python3",
			args:     []string{"/usr/bin/python3", "-I", "/Users/x/.local/bin/codex-cu-mcp"},
			wantName: "codex-cu-mcp",
			wantPath: "/Users/x/.local/bin/codex-cu-mcp",
		},
		{
			exe:      "/opt/homebrew/bin/node",
			args:     []string{"node", "dist/index.js"},
			cwd:      "/Users/x/work/app",
			wantName: "index",
			wantPath: "/Users/x/work/app/dist/index.js",
		},
		{
			exe:      "/opt/homebrew/bin/node",
			args:     []string{"node", "cli.js"},
			cwd:      "/Users/x/work/app",
			wantName: "cli",
			wantPath: "/Users/x/work/app/cli.js",
		},
		{
			exe:      "/opt/homebrew/bin/node",
			args:     []string{"node", "-e", "console.log('/a/b')"},
			cwd:      "/Users/x/work/app",
			wantName: "b')",
			wantPath: "/opt/homebrew/bin/node",
		},
		{
			exe:      "/Users/x/.nvm/versions/node/v22/bin/node",
			args:     []string{"npm exec @sentry/mcp-server@0.42.0", "", ""},
			wantName: "@sentry/mcp-server",
			wantPath: "/Users/x/.nvm/versions/node/v22/bin/node",
		},
		{
			exe:      "./bin/posse",
			args:     []string{"./bin/posse", "daemon"},
			cwd:      "/Users/x/posse",
			wantName: "posse",
			wantPath: "/Users/x/posse/bin/posse",
		},
		{
			exe:      "/Applications/DroidMirror.app/Contents/MacOS/mcp-server",
			args:     []string{"/Applications/DroidMirror.app/Contents/MacOS/mcp-server"},
			wantName: "mcp-server",
			wantPath: "/Applications/DroidMirror.app/Contents/MacOS/mcp-server",
		},
		{
			exe:      "/Applications/My App/Contents/MacOS/tool",
			args:     []string{"/Applications/My App/Contents/MacOS/tool"},
			wantName: "tool",
			wantPath: "/Applications/My App/Contents/MacOS/tool",
		},
	}
	for _, tc := range cases {
		gotName, gotPath := NameAndPath(tc.exe, tc.args, tc.cwd)
		if gotName != tc.wantName || gotPath != tc.wantPath {
			t.Errorf("NameAndPath(%q, %q, %q) = (%q, %q), want (%q, %q)",
				tc.exe, tc.args, tc.cwd, gotName, gotPath, tc.wantName, tc.wantPath)
		}
	}

	if got := SafeExePath(" /usr/local/bin/../bin/node "); got != "/usr/local/bin/node" {
		t.Fatalf("SafeExePath = %q, want /usr/local/bin/node", got)
	}
	if got := SafeExePath("bad\npath"); got != "" {
		t.Fatalf("SafeExePath newline = %q, want empty", got)
	}

	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	name, path := Describe(cmd.Process.Pid)
	if name != "sleep" || !strings.HasSuffix(path, "/bin/sleep") {
		t.Fatalf("Describe(sleep) = (%q, %q), want sleep and /bin/sleep", name, path)
	}
	pids := FindByComm(func(c string) bool { return c == "sleep" })
	if !slices.Contains(pids, cmd.Process.Pid) {
		t.Fatalf("FindByComm(sleep) = %v, missing pid %d", pids, cmd.Process.Pid)
	}
}
