package errtext

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"posse/internal/rpc"
)

// 译文表里每条原文都要还在代码里：改了报错的英文而没改译文表，这条就静默失效了。
func TestFormatsStillInSource(t *testing.T) {
	var src strings.Builder
	for _, dir := range []string{"..", "../../plugins"} {
		filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			// 本包只有 errtext.go 算源文本，译文表本身不算
			if filepath.Base(filepath.Dir(p)) == "errtext" && filepath.Base(p) != "errtext.go" {
				return nil
			}
			b, _ := os.ReadFile(p)
			src.Write(b)
			return nil
		})
	}
	all := src.String()
	for lang, c := range catalogs {
		for _, e := range c.entries {
			if !strings.Contains(all, strconv.Quote(e.format)) {
				t.Errorf("%s: %q is no longer in the source", lang, e.format)
			}
		}
	}
}

// 译文里的 {n} 不能超过原文的参数个数（对人没意义的参数，如媒体 ID，可以不用）；同时不能误写 printf 动词。
func TestPlaceholders(t *testing.T) {
	ph := regexp.MustCompile(`\{(\d+)\}`)
	printfVerb := regexp.MustCompile(`%[sdqv]`)
	for lang, c := range catalogs {
		for _, e := range c.entries {
			for _, m := range ph.FindAllStringSubmatch(e.text, -1) {
				n, _ := strconv.Atoi(m[1])
				if n < 1 || n > len(e.verbs) {
					t.Errorf("%s: %q uses {%d}, the source has %d arguments", lang, e.text, n, len(e.verbs))
				}
			}
			if len(e.verbs) > 0 && printfVerb.MatchString(e.text) {
				t.Errorf("%s: %q uses printf verb instead of {n} placeholder", lang, e.text)
			}
		}
	}
}

// TestNoDuplicateCatalogFormats 译文表里同一英文格式串不能重复登记，避免前一条静默遮蔽后一条。
func TestNoDuplicateCatalogFormats(t *testing.T) {
	for lang, c := range catalogs {
		seen := map[string]int{}
		for i, e := range c.entries {
			if prev, ok := seen[e.format]; ok {
				t.Errorf("%s entries[%d] duplicates entries[%d]: %q", lang, i, prev, e.format)
			}
			seen[e.format] = i
		}
	}
}

// TestUnsupportedPrintfVerbs 译文表格式串只允许 errtext.compile 支持的占位动词（%s/%q/%v/%d/%w）。
func TestUnsupportedPrintfVerbs(t *testing.T) {
	anyVerb := regexp.MustCompile(`%(?:[#+\- 0]*\d*(?:\.\d+)?[a-zA-Z%])`)
	for lang, c := range catalogs {
		for _, e := range c.entries {
			for _, tok := range anyVerb.FindAllString(e.format, -1) {
				switch tok {
				case "%s", "%q", "%v", "%d", "%w", "%%":
				default:
					t.Errorf("%s: %q contains unsupported printf verb %s (errtext only matches %%s/%%q/%%v/%%d/%%w)", lang, e.format, tok)
				}
			}
		}
	}
}

func TestMessage(t *testing.T) {
	cases := []struct{ in, want string }{
		{`workspace "foo" not found`, "找不到工作区 foo"},
		{`workspace "a" has 2 running terminals; pass force to close them`, "工作区 a 还有 2 个终端在运行"},
		{"workspace posse/x already exists", "工作区 posse/x 已经有了"},
		{"merge failed and was rolled back: terminal has exited", "合并失败，已经回滚：终端已经退出了"},
		{"binary_file", "这是二进制文件，没法当文本打开"},
		{"git worktree add: fatal: invalid reference", "git worktree add: fatal: invalid reference"},
		// 几个仓库各一行：逐行翻译，单行的格式串不把几行吞成一个参数
		{"nothing merged:\nworktree b has uncommitted changes; commit them first\nrepository a is on branch dev, not main; switch it before merging",
			"一个仓库都没有合并：\nworktree b 有未提交的改动，先提交\n仓库 a 在分支 dev 上，不是 main，先切过去再合并"},
		{"a: worktree removed but branch not found\nb: git failed", "a：worktree 删掉了，但是branch not found\nb: git failed"},
		{"device recording target changed; recording saved to /tmp/demo.mov", "录屏目标文件有改动，本次录屏已另存到 /tmp/demo.mov"},
		{"device movie writer error 3", "设备录屏文件写入出错（3）"},
		{"device movie encoder error -12903", "设备录屏编码器出错（-12903）"},
	}
	for _, c := range cases {
		if got := MessageIn(ZH, c.in); got != c.want {
			t.Errorf("MessageIn(zh, %q) = %q, want %q", c.in, got, c.want)
		}
		if got := MessageIn(EN, c.in); got != capitalize(c.in) {
			t.Errorf("MessageIn(en, %q) = %q, want the source with a capital", c.in, got)
		}
	}
}

func TestText(t *testing.T) {
	cases := []struct {
		err    error
		zh, en string
	}{
		{rpc.Errorf(rpc.CodeNotFound, "project %q not found", "demo"), "找不到项目 demo", `Project "demo" not found`},
		// 服务端透传已有业务错误文本时仍按译文表翻译
		{rpc.Errorf(rpc.CodeConflict, "%s", "role name is too long"), "角色名称过长", "Role name is too long"},
		{rpc.Errorf(rpc.CodeConflict, "something new"), "something new", "Something new"},
		{rpc.Errorf(rpc.CodeUnknown, "unknown method x"), "常驻进程是旧版，不认识这个操作：到设置 › 关于 更新常驻进程，终端不会断开", capitalize(srcOldDaemon)},
		{fmt.Errorf("call: %w", context.DeadlineExceeded), "常驻进程没有及时回应，稍后再试", capitalize(srcTimeout)},
		{fmt.Errorf("download plugin archive: %w", &url.Error{Op: "Get", URL: "https://github.com/a/b", Err: context.DeadlineExceeded}), "网络请求超时，请检查网络或系统代理设置", capitalize(srcNetTimeout)},
		{fmt.Errorf("fetch plugin manifest: %w", &url.Error{Op: "Get", URL: "https://github.com/a/b", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}), "无法连接远程服务，请检查网络或系统代理设置", capitalize(srcNetFailed)},
		{fmt.Errorf("download plugin archive: %w", &url.Error{Op: "Get", URL: "https://github.com/a/b", Err: io.ErrUnexpectedEOF}), "无法连接远程服务，请检查网络或系统代理设置", capitalize(srcNetFailed)},
		{&url.Error{Op: "Get", URL: "https://github.com/a/b", Err: context.Canceled}, "操作已取消", capitalize(srcCanceled)},
		// url.Parse 语法错误（如非法 posse:// 深链）与 CheckRedirect 业务校验错误不得被误译为网络故障。
		{fmt.Errorf("invalid open URL: %w", &url.Error{Op: "parse", URL: "posse://open?path=%zz", Err: url.EscapeError("%zz")}), `打开链接格式无效：parse "posse://open?path=%zz": invalid URL escape "%zz"`, `Invalid open URL: parse "posse://open?path=%zz": invalid URL escape "%zz"`},
		{&url.Error{Op: "Get", URL: "https://example.com/a", Err: errors.New("manifest redirect must target a JSON document")}, `Get "https://example.com/a": manifest redirect must target a JSON document`, `Get "https://example.com/a": manifest redirect must target a JSON document`},
		{&net.OpError{Op: "dial", Net: "unix", Err: errors.New("no such file or directory")}, "连不上常驻进程，稍后再试", capitalize(srcDial)},
		{&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, "无法连接远程服务，请检查网络或系统代理设置", capitalize(srcNetFailed)},
		{&net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, "网络请求超时，请检查网络或系统代理设置", capitalize(srcNetTimeout)},
		{&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}, "无法连接远程服务，请检查网络或系统代理设置", capitalize(srcNetFailed)},
		{errors.New("codex: blocked by Cloudflare; check your network or proxy"), "Codex 用量请求被 Cloudflare 拦截，请检查网络或代理节点", "Codex: blocked by Cloudflare; check your network or proxy"},
		{fmt.Errorf("fetch plugin manifest: http %d", 502), "获取插件清单失败（HTTP 502）", "Fetch plugin manifest: http 502"},
		{fmt.Errorf("download plugin archive: http %d", 404), "下载插件安装包失败（HTTP 404）", "Download plugin archive: http 404"},
		{&fs.PathError{Op: "open", Path: "/x/y", Err: fs.ErrPermission}, "没有权限访问 /x/y", "No permission to access /x/y"},
		{&fs.PathError{Op: "open", Path: "/x/y", Err: errors.New("odd")}, "/x/y：odd", "/x/y: odd"},
		{errors.New("not an image"), "这不是图片", "Not an image"},
	}
	for _, c := range cases {
		if got := TextIn(ZH, c.err); got != c.zh {
			t.Errorf("TextIn(zh, %v) = %q, want %q", c.err, got, c.zh)
		}
		if got := TextIn(EN, c.err); got != c.en {
			t.Errorf("TextIn(en, %v) = %q, want %q", c.err, got, c.en)
		}
	}
	if got := TextIn(EN, errors.New("this repository has no remote")); got != "This repository has no remote" {
		t.Errorf("TextIn(en, no remote) = %q", got)
	}
	if _, err := os.Open("/nonexistent/posse"); TextIn(ZH, err) != "找不到 /nonexistent/posse" {
		t.Errorf("TextIn(zh, ENOENT) = %q", TextIn(ZH, err))
	}
}

// 英文显示时首字母大写，只动开头那个全小写的单词。
func TestCapitalize(t *testing.T) {
	cases := []struct{ in, want string }{
		{"this repository has no remote", "This repository has no remote"},
		{"fatal: no upstream", "Fatal: no upstream"},
		{"macOS is too old", "macOS is too old"},
		{"iPhone disconnected", "iPhone disconnected"},
		{"binary_file", "binary_file"},
		{"/x/y: odd", "/x/y: odd"},
		{"2 terminals", "2 terminals"},
		{"Already capital", "Already capital"},
		{"canceled", "Canceled"},
		{"", ""},
	}
	for _, c := range cases {
		if got := capitalize(c.in); got != c.want {
			t.Errorf("capitalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// 中文的路径不经 display：译文原样，没有译文的英文原文也不改
	if got := MessageIn(ZH, "something new"); got != "something new" {
		t.Errorf("MessageIn(zh, unknown) = %q", got)
	}
}

func TestPTYExhaustedENXIO(t *testing.T) {
	wantZH := "系统伪终端（PTY）数量已达上限，请关闭闲置终端或调高 kern.tty.ptmx_max"
	wantEN := "System pseudo-terminal (PTY) limit reached; close unused terminals or raise kern.tty.ptmx_max"

	errs := []error{
		syscall.ENXIO,
		fmt.Errorf("start terminal: %w", syscall.ENXIO),
		&fs.PathError{Op: "open", Path: "/dev/ptmx", Err: syscall.ENXIO},
		rpc.Errorf(rpc.CodeInternal, "open /dev/ptmx: device not configured"),
		rpc.Errorf(rpc.CodeInternal, "cannot restart session: open /dev/ptmx: device not configured"),
		rpc.Errorf(rpc.CodeInternal, "pty allocation failed: ENXIO"),
		errors.New("out of pty devices"),
		errors.New("open /dev/ptmx: no such device or address"),
	}
	for _, err := range errs {
		gotZH := TextIn(ZH, err)
		if gotZH != wantZH {
			t.Errorf("TextIn(ZH, %v) = %q, want %q", err, gotZH, wantZH)
		}
		if strings.Contains(strings.ToLower(gotZH), "device not configured") || strings.Contains(gotZH, "/dev/ptmx") {
			t.Errorf("TextIn(ZH, %v) leaked raw error: %q", err, gotZH)
		}
		gotEN := TextIn(EN, err)
		if gotEN != wantEN {
			t.Errorf("TextIn(EN, %v) = %q, want %q", err, gotEN, wantEN)
		}
		if strings.Contains(strings.ToLower(gotEN), "device not configured") || strings.Contains(gotEN, "/dev/ptmx") {
			t.Errorf("TextIn(EN, %v) leaked raw error: %q", err, gotEN)
		}
	}

	// 直接走 MessageIn 也必须返回可读的中英文提示
	if got := MessageIn(ZH, "open /dev/ptmx: device not configured"); got != wantZH {
		t.Errorf("MessageIn(ZH, ptmx ENXIO) = %q, want %q", got, wantZH)
	}
	if got := MessageIn(EN, "open /dev/ptmx: device not configured"); got != wantEN {
		t.Errorf("MessageIn(EN, ptmx ENXIO) = %q, want %q", got, wantEN)
	}

	// 不相关错误不得被误判为 PTY 耗尽
	if got := TextIn(ZH, errors.New("enxiofoo")); got != "enxiofoo" {
		t.Errorf("unrelated word wrongly translated as ENXIO: %q", got)
	}
}
