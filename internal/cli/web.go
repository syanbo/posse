package cli

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"posse/internal/rpc"
)

//go:embed web_guide.md
var webGuide string

// codeNoWindow 是 Posse 窗口没开：网页标签在窗口进程里，不替它拉起窗口。
const codeNoWindow = "no_window"

var errNoWindow = &rpc.Error{Code: codeNoWindow, Message: "the Posse window is not open; web tabs live in the window (ask the user to open Posse)"}

// webFlags 是各 web 子命令共用的旗标。
type webFlags struct {
	fs        *flag.FlagSet
	workspace *string
	tab       *int
	timeout   *time.Duration
}

func newWebFlags(name string, timeout time.Duration) *webFlags {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	return &webFlags{
		fs:        fs,
		workspace: fs.String("workspace", "", ""),
		tab:       fs.Int("tab", 0, ""),
		timeout:   fs.Duration("timeout", timeout, ""),
	}
}

// params 是请求的目标：不带 --workspace 时用本终端所在的工作区，不在 Posse 终端里时由窗口取侧栏选中的。
func (f *webFlags) params(extra map[string]any) map[string]any {
	p := map[string]any{}
	ws := *f.workspace
	if ws == "" {
		ws = os.Getenv("POSSE_WORKSPACE_ID")
	}
	if ws != "" {
		p["workspace"] = ws
	}
	if *f.tab != 0 {
		p["tab"] = *f.tab
	}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// callApp 向窗口进程发请求。连不上 socket 就是窗口没开。
func (e *env) callApp(timeout time.Duration, method string, params, out any) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	err := rpc.Call(ctx, rpc.AppCtlSocket(e.home), method, params, out)
	var op *net.OpError
	switch {
	case err == nil:
		return nil
	// 先认超时：拨号时就已经到期的也是 dial 的 OpError，不能报成窗口没开
	case errors.Is(err, context.DeadlineExceeded):
		return rpc.Errorf(rpc.CodeTimeout, "no answer from the web page within %s", timeout)
	case errors.As(err, &op) && op.Op == "dial":
		return errNoWindow
	case errors.Is(err, rpc.ErrNoResponse):
		return &rpc.Error{Code: codeNoWindow, Message: "the Posse window closed before answering"}
	}
	return err
}

// doApp 是 callApp 加输出：--json 原样输出结果，否则调用 human。
func (e *env) doApp(f *webFlags, method string, params, v any, human func()) error {
	var raw json.RawMessage
	if err := e.callApp(*f.timeout, method, params, &raw); err != nil {
		return err
	}
	if v != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, v); err != nil {
			return err
		}
	}
	return e.emit(raw, human)
}

func cmdWeb(e *env, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(e.out, webGuide)
		return nil
	}
	return fmt.Errorf("unknown command %q; see posse web guide", "web "+args[0])
}

func cmdWebGuide(e *env, args []string) error {
	fmt.Fprint(e.out, webGuide)
	return nil
}

type webTab struct {
	Tab     int    `json:"tab"`
	URL     string `json:"url"`
	Title   string `json:"title"`
	Loading bool   `json:"loading"`
	Failed  string `json:"failed"`
	Current bool   `json:"current"`
}

func cmdWebOpen(e *env, args []string) error {
	f := newWebFlags("web open", 30*time.Second)
	reuse := f.fs.Bool("reuse", false, "")
	pos, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "web open"); err != nil {
		return err
	}
	var r webTab
	return e.doApp(f, "web.open", f.params(map[string]any{"url": webArg(pos[0]), "reuse": *reuse}), &r, func() {
		fmt.Fprintf(e.out, "tab %d  %s\n", r.Tab, r.URL)
	})
}

func cmdWebList(e *env, args []string) error {
	f := newWebFlags("web list", 30*time.Second)
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	var r []webTab
	return e.doApp(f, "web.list", f.params(nil), &r, func() {
		if len(r) == 0 {
			fmt.Fprintln(e.out, "no web tabs (posse web open <url>)")
		}
		for _, t := range r {
			mark := " "
			if t.Current {
				mark = "*"
			}
			state := ""
			switch {
			case t.Failed != "":
				state = "  [failed: " + t.Failed + "]"
			case t.Loading:
				state = "  [loading]"
			}
			fmt.Fprintf(e.out, "%s %d  %s  %s%s\n", mark, t.Tab, t.Title, t.URL, state)
		}
	})
}

// webArg 把命令行给的本地文件路径（可以是相对路径）换成绝对路径：窗口进程不知道 CLI 的工作目录。
// 网址和不存在的路径原样交过去，由窗口判断。
func webArg(s string) string {
	if strings.Contains(s, "://") {
		return s
	}
	if _, err := os.Stat(s); err != nil {
		return s
	}
	if abs, err := filepath.Abs(s); err == nil {
		return abs
	}
	return s
}

// webNav 是 goto、reload、back、forward。
func webNav(action string, withURL bool) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		f := newWebFlags("web "+action, 30*time.Second)
		pos, err := parse(f.fs, args)
		if err != nil {
			return err
		}
		extra := map[string]any{"action": action}
		if withURL {
			if err := need(pos, 1, "web "+action); err != nil {
				return err
			}
			extra["url"] = webArg(pos[0])
		}
		return e.doApp(f, "web.nav", f.params(extra), nil, func() { fmt.Fprintln(e.out, "ok") })
	}
}

// webRun 调页面里的一个函数（webctl.js），结果按 JSON 收回。
func (e *env) webRun(f *webFlags, fn string, args []any, out any) error {
	return e.callApp(*f.timeout, "web.run", f.params(map[string]any{"fn": fn, "args": args}), out)
}

func cmdWebWait(e *env, args []string) error {
	f := newWebFlags("web wait", 30*time.Second)
	kind := f.fs.String("for", "load", "")
	pos, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	arg := strings.Join(pos, " ")
	switch *kind {
	case "load":
	case "selector", "text":
		if arg == "" {
			return fmt.Errorf("usage: posse web wait --for %s <%s>", *kind, map[string]string{"selector": "css", "text": "text"}[*kind])
		}
	default:
		return fmt.Errorf("--for must be load, selector or text")
	}
	deadline := time.Now().Add(*f.timeout)
	for {
		// 每次检查单独限时：页面卡住时也按 --timeout 结束
		left := max(time.Until(deadline), time.Millisecond)
		check := *f
		check.timeout = &left
		var ok bool
		err := e.webRun(&check, "check", []any{*kind, arg}, &ok)
		if err == nil && ok {
			return e.emit(map[string]any{"for": *kind}, func() { fmt.Fprintln(e.out, "ok") })
		}
		// 跳转中页面换掉了、脚本跑到一半被打断时 WebKit 报的是原生错误（internal），下一次再查；
		// js_error 是检查本身出错（选择器写错），等下去也不会好
		if err != nil {
			var re *rpc.Error
			if !errors.As(err, &re) || (re.Code != rpc.CodeInternal && re.Code != rpc.CodeTimeout) {
				return err
			}
		}
		if time.Now().After(deadline) {
			return rpc.Errorf(rpc.CodeTimeout, "web page did not reach %s within %s", strings.TrimSpace(*kind+" "+arg), *f.timeout)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func cmdWebSnapshot(e *env, args []string) error {
	f := newWebFlags("web snapshot", 30*time.Second)
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	var r struct {
		URL       string `json:"url"`
		Title     string `json:"title"`
		Tree      string `json:"tree"`
		Count     int    `json:"count"`
		Truncated bool   `json:"truncated"`
	}
	if err := e.webRun(f, "snapshot", nil, &r); err != nil {
		return err
	}
	return e.emit(r, func() {
		fmt.Fprintf(e.out, "%s\n%s\n\n", r.Title, r.URL)
		if r.Tree == "" {
			fmt.Fprintln(e.out, "(no visible interactive elements)")
		} else {
			fmt.Fprintln(e.out, r.Tree)
		}
		if r.Truncated {
			fmt.Fprintf(e.out, "… truncated at %d lines\n", r.Count)
		}
	})
}

// webAct 是 click、fill、press：成功时打印操作后的地址。
func webAct(fn string, n int) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		f := newWebFlags("web "+fn, 30*time.Second)
		target := f.fs.String("on", "", "")
		pos, err := parse(f.fs, args)
		if err != nil {
			return err
		}
		if err := need(pos, n, "web "+fn); err != nil {
			return err
		}
		var a []any
		switch fn {
		case "fill":
			a = []any{pos[0], strings.Join(pos[1:], " ")}
		case "press":
			a = []any{pos[0], *target}
		default:
			a = []any{pos[0]}
		}
		var r struct {
			URL string `json:"url"`
		}
		if err := e.webRun(f, fn, a, &r); err != nil {
			return err
		}
		return e.emit(r, func() { fmt.Fprintln(e.out, "ok", r.URL) })
	}
}

func cmdWebEval(e *env, args []string) error {
	f := newWebFlags("web eval", 30*time.Second)
	pos, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "web eval"); err != nil {
		return err
	}
	js := strings.Join(pos, " ")
	if js == "-" {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		js = string(b)
	}
	var raw json.RawMessage
	if err := e.callApp(*f.timeout, "web.eval", f.params(map[string]any{"js": js}), &raw); err != nil {
		return err
	}
	if len(raw) == 0 {
		raw = json.RawMessage("null")
	}
	return e.emit(raw, func() { fmt.Fprintln(e.out, string(raw)) })
}

func cmdWebScreenshot(e *env, args []string) error {
	f := newWebFlags("web screenshot", 30*time.Second)
	out := f.fs.String("o", "", "")
	selector := f.fs.String("selector", "", "")
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	extra := map[string]any(nil)
	if *selector != "" {
		extra = map[string]any{"selector": *selector}
	}
	var r struct {
		Tab int    `json:"tab"`
		PNG []byte `json:"png"`
	}
	if err := e.callApp(*f.timeout, "web.screenshot", f.params(extra), &r); err != nil {
		return err
	}
	path := *out
	if path == "" {
		path = filepath.Join(os.TempDir(), fmt.Sprintf("posse-web-%d-%s.png", r.Tab, time.Now().Format("150405.000")))
	}
	if err := os.WriteFile(path, r.PNG, 0o644); err != nil {
		return err
	}
	return e.emit(map[string]any{"tab": r.Tab, "path": path}, func() { fmt.Fprintln(e.out, path) })
}

func cmdWebConsole(e *env, args []string) error {
	f := newWebFlags("web console", 30*time.Second)
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	var r []struct {
		Level string `json:"level"`
		Text  string `json:"text"`
		Time  int64  `json:"time"`
	}
	if err := e.webRun(f, "console", nil, &r); err != nil {
		return err
	}
	return e.emit(r, func() {
		if len(r) == 0 {
			fmt.Fprintln(e.out, "(no console output since the page loaded)")
		}
		for _, l := range r {
			fmt.Fprintf(e.out, "%s [%s] %s\n", time.UnixMilli(l.Time).Format("15:04:05"), l.Level, l.Text)
		}
	})
}

func cmdWebDevice(e *env, args []string) error {
	f := newWebFlags("web device", 30*time.Second)
	landscape := f.fs.Bool("landscape", false, "")
	pos, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "web device"); err != nil {
		return err
	}
	var r struct {
		Tab    int     `json:"tab"`
		Device string  `json:"device"`
		Name   string  `json:"name"`
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	}
	return e.doApp(f, "web.device", f.params(map[string]any{"device": pos[0], "landscape": *landscape}), &r, func() {
		if r.Device == "" {
			fmt.Fprintf(e.out, "tab %d: desktop\n", r.Tab)
			return
		}
		fmt.Fprintf(e.out, "tab %d: %s %.0fx%.0f (reloading; run posse web wait)\n", r.Tab, r.Name, r.Width, r.Height)
	})
}

func cmdWebErrors(e *env, args []string) error {
	f := newWebFlags("web errors", 30*time.Second)
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	var r struct {
		Logs []struct {
			Level string `json:"level"`
			Kind  string `json:"kind"`
			Text  string `json:"text"`
			Time  int64  `json:"time"`
		} `json:"logs"`
		FailedNet []struct {
			Kind       string `json:"kind"`
			Method     string `json:"method"`
			URL        string `json:"url"`
			Status     int    `json:"status"`
			DurationMs int    `json:"durationMs"`
			Preview    string `json:"preview"`
			Error      string `json:"error"`
			Time       int64  `json:"time"`
		} `json:"failedNet"`
	}
	if err := e.webRun(f, "errors", nil, &r); err != nil {
		return err
	}
	return e.emit(r, func() {
		if len(r.Logs) == 0 && len(r.FailedNet) == 0 {
			fmt.Fprintln(e.out, "(no console errors or failed requests since the page loaded)")
			return
		}
		for _, l := range r.Logs {
			fmt.Fprintf(e.out, "%s [error] %s\n", time.UnixMilli(l.Time).Format("15:04:05"), l.Text)
		}
		for _, n := range r.FailedNet {
			status := "ERR"
			if n.Status > 0 {
				status = fmt.Sprintf("%d", n.Status)
			}
			fmt.Fprintf(e.out, "%s [%s %s %s] %s", time.UnixMilli(n.Time).Format("15:04:05"), n.Kind, n.Method, status, n.URL)
			if n.Error != "" {
				fmt.Fprintf(e.out, " — %s", n.Error)
			}
			fmt.Fprintln(e.out)
			if n.Preview != "" {
				fmt.Fprintf(e.out, "  %s\n", n.Preview)
			}
		}
	})
}

func cmdWebNetwork(e *env, args []string) error {
	f := newWebFlags("web network", 30*time.Second)
	failed := f.fs.Bool("failed", true, "")
	limit := f.fs.Int("limit", 100, "")
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	if !*failed {
		return fmt.Errorf("posse web network only captures failed requests; use posse web devtools for full traffic")
	}
	var r []struct {
		Kind       string `json:"kind"`
		Method     string `json:"method"`
		URL        string `json:"url"`
		Status     int    `json:"status"`
		DurationMs int    `json:"durationMs"`
		Preview    string `json:"preview"`
		Error      string `json:"error"`
		Time       int64  `json:"time"`
	}
	if err := e.webRun(f, "network", []any{*limit}, &r); err != nil {
		return err
	}
	return e.emit(r, func() {
		if len(r) == 0 {
			fmt.Fprintln(e.out, "(no failed requests since the page loaded)")
			return
		}
		for _, n := range r {
			status := "ERR"
			if n.Status > 0 {
				status = fmt.Sprintf("%d", n.Status)
			}
			fmt.Fprintf(e.out, "%s [%s %s %s] %dms  %s", time.UnixMilli(n.Time).Format("15:04:05"), n.Kind, n.Method, status, n.DurationMs, n.URL)
			if n.Error != "" {
				fmt.Fprintf(e.out, " — %s", n.Error)
			}
			fmt.Fprintln(e.out)
			if n.Preview != "" {
				fmt.Fprintf(e.out, "  %s\n", n.Preview)
			}
		}
	})
}

func cmdWebDevTools(e *env, args []string) error {
	f := newWebFlags("web devtools", 30*time.Second)
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	var r struct {
		Tab    int  `json:"tab"`
		Opened bool `json:"opened"`
	}
	return e.doApp(f, "web.devtools", f.params(nil), &r, func() {
		state := "closed"
		if r.Opened {
			state = "opened"
		}
		fmt.Fprintf(e.out, "tab %d: devtools %s\n", r.Tab, state)
	})
}

func cmdWebClose(e *env, args []string) error {
	f := newWebFlags("web close", 30*time.Second)
	pos, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse web close [--tab N] [--workspace W] [--timeout 30s]")
	}
	var r struct {
		Closed    int    `json:"closed"`
		Workspace string `json:"workspace"`
	}
	return e.doApp(f, "web.close", f.params(nil), &r, func() {
		fmt.Fprintf(e.out, "closed web tab %d\n", r.Closed)
	})
}

func cmdWebFocus(e *env, args []string) error {
	f := newWebFlags("web focus", 30*time.Second)
	pos, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse web focus [--tab N] [--workspace W] [--timeout 30s]")
	}
	var r webTab
	return e.doApp(f, "web.focus", f.params(nil), &r, func() {
		fmt.Fprintf(e.out, "focused web tab %d (%s)\n", r.Tab, r.URL)
	})
}

func cmdAppSelect(e *env, args []string) error {
	fs := flag.NewFlagSet("app select", flag.ContinueOnError)
	ws := fs.String("workspace", "", "workspace ID")
	term := fs.String("terminal", "", "terminal ID (parked terminals are not resumed)")
	disc := fs.String("discussion", "", "discussion key")
	panel := fs.String("panel", "", "right panel: files|changes|diff|close")
	settings := fs.String("settings", "", "settings route: about|general|profile|appearance|terminal|agent|builtin-skills|keys|plugins|mobile|notify|close")
	timeout := fs.Duration("timeout", 10*time.Second, "RPC timeout")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse app select [--workspace W] [--terminal T] [--discussion D] [--panel files|changes|diff|close] [--settings ROUTE|close] [--timeout 10s]")
	}
	if *ws == "" && *term == "" && *disc == "" && *panel == "" && *settings == "" {
		return fmt.Errorf("specify at least one of --workspace, --terminal, --discussion, --panel or --settings")
	}
	var r struct {
		Workspace  string `json:"workspace,omitempty"`
		Terminal   string `json:"terminal,omitempty"`
		Discussion string `json:"discussion,omitempty"`
		Panel      string `json:"panel,omitempty"`
		Settings   string `json:"settings,omitempty"`
	}
	var raw json.RawMessage
	if err := e.callApp(*timeout, "app.select", map[string]any{
		"workspace":  strings.TrimSpace(*ws),
		"terminal":   strings.TrimSpace(*term),
		"discussion": strings.TrimSpace(*disc),
		"panel":      strings.TrimSpace(*panel),
		"settings":   strings.TrimSpace(*settings),
	}, &raw); err != nil {
		return err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
	}
	return e.emit(raw, func() {
		var parts []string
		if r.Workspace != "" {
			parts = append(parts, "workspace="+r.Workspace)
		}
		if r.Terminal != "" {
			parts = append(parts, "terminal="+r.Terminal)
		}
		if r.Discussion != "" {
			parts = append(parts, "discussion="+r.Discussion)
		}
		if r.Panel != "" {
			parts = append(parts, "panel="+r.Panel)
		}
		if r.Settings != "" {
			parts = append(parts, "settings="+r.Settings)
		}
		fmt.Fprintf(e.out, "selected %s\n", strings.Join(parts, " "))
	})
}

func formatMiB(b uint64) string {
	return fmt.Sprintf("%.1f MB", float64(b)/(1024*1024))
}

func cmdAppMemory(e *env, args []string) error {
	fs := flag.NewFlagSet("app memory", flag.ContinueOnError)
	runGC := fs.Bool("gc", false, "trigger runtime.GC and debug.FreeOSMemory before reading stats")
	heapProfile := fs.String("heap-profile", "", "write gzip heap pprof profile to FILE")
	timeout := fs.Duration("timeout", 10*time.Second, "RPC timeout")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse app memory [--gc] [--heap-profile FILE] [--timeout 10s]")
	}
	outPath := strings.TrimSpace(*heapProfile)
	var r struct {
		Pid               int    `json:"pid"`
		FootprintKB       int64  `json:"footprintKB"`
		MemoryLimitBytes  int64  `json:"memoryLimitBytes"`
		HeapAllocBytes    uint64 `json:"heapAllocBytes"`
		HeapInuseBytes    uint64 `json:"heapInuseBytes"`
		HeapIdleBytes     uint64 `json:"heapIdleBytes"`
		HeapReleasedBytes uint64 `json:"heapReleasedBytes"`
		HeapSysBytes      uint64 `json:"heapSysBytes"`
		HeapObjects       uint64 `json:"heapObjects"`
		StackInuseBytes   uint64 `json:"stackInuseBytes"`
		NumGC             uint32 `json:"numGC"`
		Goroutines        int    `json:"goroutines"`
		HeapProfileB64    string `json:"heapProfileB64,omitempty"`
		HeapProfilePath   string `json:"heapProfilePath,omitempty"`
	}
	var raw json.RawMessage
	if err := e.callApp(*timeout, "app.memory", map[string]any{
		"gc":                 *runGC,
		"includeHeapProfile": outPath != "",
	}, &raw); err != nil {
		return err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
	}
	if outPath != "" {
		data, err := base64.StdEncoding.DecodeString(r.HeapProfileB64)
		if err != nil {
			return fmt.Errorf("decode heap profile: %w", err)
		}
		if dir := filepath.Dir(outPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := os.WriteFile(outPath, data, 0o600); err != nil {
			return err
		}
		r.HeapProfileB64 = ""
		r.HeapProfilePath = outPath
	}
	payload := any(raw)
	if outPath != "" {
		payload = r
	}
	return e.emit(payload, func() {
		limitStr := "unlimited"
		if r.MemoryLimitBytes > 0 && r.MemoryLimitBytes < math.MaxInt64 {
			limitStr = formatMiB(uint64(r.MemoryLimitBytes))
		}
		fmt.Fprintf(e.out, "window pid=%d footprint=%s memlimit=%s\n", r.Pid, formatMiB(uint64(max(r.FootprintKB, 0))*1024), limitStr)
		fmt.Fprintf(e.out, "go heap: alloc=%s inuse=%s idle=%s released=%s sys=%s objects=%d\n",
			formatMiB(r.HeapAllocBytes), formatMiB(r.HeapInuseBytes), formatMiB(r.HeapIdleBytes),
			formatMiB(r.HeapReleasedBytes), formatMiB(r.HeapSysBytes), r.HeapObjects)
		fmt.Fprintf(e.out, "runtime: stack=%s gc=%d goroutines=%d\n",
			formatMiB(r.StackInuseBytes), r.NumGC, r.Goroutines)
		if r.HeapProfilePath != "" {
			fmt.Fprintf(e.out, "heap profile: %s\n", r.HeapProfilePath)
		}
	})
}
